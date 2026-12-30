package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var ErrPublicationDraining = errors.New("credential publication is draining")

const (
	MaxPublishLeases      = 4096
	fastPathWriteMax      = 5 * time.Second
	fastPathLeaseTTL      = 18 * time.Second
	fastPathSafetyMargin  = 7 * time.Second
	fastPathRenewInterval = 5 * time.Second
)

type localPublishGuard struct {
	mu                 sync.Mutex
	active             map[string]int
	activeTotal        int
	draining           map[string]int
	drainTokens        map[string]string
	rotating           map[string]int
	notify             chan struct{}
	fastPathValidUntil time.Time
	fastPathTestMode   int32 // 0=auto, 1=force_on, -1=force_off (tests only)
}

func deduplicatePublishScopes(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) == 1 {
		if raw[0] == "" {
			return nil
		}
		return raw
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, sc := range raw {
		if sc == "" {
			continue
		}
		if _, ok := seen[sc]; !ok {
			seen[sc] = struct{}{}
			out = append(out, sc)
		}
	}
	return out
}

func hasScopeOverlapLocked(counts map[string]int, total int, scopes []string) bool {
	if total <= 0 && len(counts) == 0 {
		return false
	}
	if counts["*"] > 0 {
		return true
	}
	for _, sc := range scopes {
		if sc == "*" {
			if total > 0 || len(counts) > 0 {
				return true
			}
			continue
		}
		if counts[sc] > 0 {
			return true
		}
	}
	return false
}

func (g *localPublishGuard) isFastPathActiveLocked(shared *sharedMailboxEpoch, now, deadline time.Time) bool {
	if !deadline.IsZero() && (!deadline.After(now) || deadline.Sub(now) > fastPathWriteMax) {
		return false
	}
	if g.fastPathTestMode < 0 {
		return false
	}
	if g.fastPathTestMode > 0 {
		return true
	}
	if shared == nil || !shared.isListening() {
		return false
	}
	return !g.fastPathValidUntil.IsZero() && now.Before(g.fastPathValidUntil)
}

func (g *localPublishGuard) isFastPathActive(shared *sharedMailboxEpoch, now, deadline time.Time) bool {
	g.mu.Lock()
	ok := g.isFastPathActiveLocked(shared, now, deadline)
	g.mu.Unlock()
	return ok
}

func (g *localPublishGuard) clearFastPath() {
	g.mu.Lock()
	g.fastPathValidUntil = time.Time{}
	g.mu.Unlock()
}

func (g *localPublishGuard) grantFastPathIfEpochMatches(shared *sharedMailboxEpoch, epoch *atomic.Uint64, expected uint64, validUntil time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if shared == nil || !shared.isListening() || epoch.Load() != expected {
		g.fastPathValidUntil = time.Time{}
		return false
	}
	g.fastPathValidUntil = validUntil
	return true
}

func (g *localPublishGuard) setTestMode(mode int32) {
	g.mu.Lock()
	g.fastPathTestMode = mode
	if mode <= 0 {
		g.fastPathValidUntil = time.Time{}
	}
	g.mu.Unlock()
}

func (g *localPublishGuard) tryAcquire(shared *sharedMailboxEpoch, scopes []string, now, deadline time.Time) (func(), bool, bool) {
	unique := deduplicatePublishScopes(scopes)
	if len(unique) == 0 {
		return nil, false, false
	}
	g.mu.Lock()
	if hasScopeOverlapLocked(g.draining, len(g.draining), unique) {
		g.mu.Unlock()
		return nil, false, true
	}
	if !g.isFastPathActiveLocked(shared, now, deadline) {
		g.mu.Unlock()
		return nil, false, false
	}
	if hasScopeOverlapLocked(g.rotating, len(g.rotating), unique) {
		g.mu.Unlock()
		return nil, false, false
	}
	if g.active == nil {
		g.active = make(map[string]int)
	}
	for _, sc := range unique {
		g.active[sc]++
	}
	g.activeTotal++
	g.mu.Unlock()
	return sync.OnceFunc(func() {
		g.mu.Lock()
		shouldNotify := false
		for _, sc := range unique {
			g.active[sc]--
			if g.active[sc] <= 0 {
				delete(g.active, sc)
				shouldNotify = true
			}
		}
		if g.activeTotal > 0 {
			g.activeTotal--
		}
		if g.activeTotal == 0 {
			shouldNotify = true
		}
		if shouldNotify && g.notify != nil {
			close(g.notify)
			g.notify = nil
		}
		g.mu.Unlock()
	}), true, false
}

func (g *localPublishGuard) lockForMutation(scopes []string) (func(), string) {
	unique := deduplicatePublishScopes(scopes)
	if len(unique) == 0 {
		return func() {}, ""
	}
	g.mu.Lock()
	if g.activeTotal > 0 {
		if g.active["*"] > 0 {
			g.mu.Unlock()
			return nil, "*"
		}
		for _, sc := range unique {
			if sc == "*" || g.active[sc] > 0 {
				g.mu.Unlock()
				return nil, sc
			}
		}
	}
	if g.rotating == nil {
		g.rotating = make(map[string]int)
	}
	for _, sc := range unique {
		g.rotating[sc]++
	}
	g.mu.Unlock()
	return sync.OnceFunc(func() {
		g.mu.Lock()
		for _, sc := range unique {
			g.rotating[sc]--
			if g.rotating[sc] <= 0 {
				delete(g.rotating, sc)
			}
		}
		g.mu.Unlock()
	}), ""
}

func (g *localPublishGuard) lockAvailableForMutation(scopeGroups [][]string) ([]bool, func()) {
	accepted := make([]bool, len(scopeGroups))
	if len(scopeGroups) == 0 {
		return accepted, func() {}
	}
	g.mu.Lock()
	if g.activeTotal > 0 && g.active["*"] > 0 {
		g.mu.Unlock()
		return accepted, func() {}
	}
	var locked []string
	for i, grp := range scopeGroups {
		unique := deduplicatePublishScopes(grp)
		if len(unique) == 0 {
			accepted[i] = true
			continue
		}
		busy := false
		if g.activeTotal > 0 {
			for _, sc := range unique {
				if sc == "*" || g.active[sc] > 0 {
					busy = true
					break
				}
			}
		}
		if busy {
			continue
		}
		accepted[i] = true
		if g.rotating == nil {
			g.rotating = make(map[string]int)
		}
		for _, sc := range unique {
			g.rotating[sc]++
			locked = append(locked, sc)
		}
	}
	g.mu.Unlock()
	if len(locked) == 0 {
		return accepted, func() {}
	}
	return accepted, sync.OnceFunc(func() {
		g.mu.Lock()
		for _, sc := range locked {
			g.rotating[sc]--
			if g.rotating[sc] <= 0 {
				delete(g.rotating, sc)
			}
		}
		g.mu.Unlock()
	})
}

func (g *localPublishGuard) beginDrain(scopes []string) func() {
	unique := deduplicatePublishScopes(scopes)
	if len(unique) == 0 {
		return func() {}
	}
	g.mu.Lock()
	if g.draining == nil {
		g.draining = make(map[string]int)
	}
	for _, sc := range unique {
		g.draining[sc]++
	}
	g.mu.Unlock()
	return sync.OnceFunc(func() {
		g.mu.Lock()
		for _, sc := range unique {
			g.draining[sc]--
			if g.draining[sc] <= 0 {
				delete(g.draining, sc)
			}
		}
		g.mu.Unlock()
	})
}

func (g *localPublishGuard) beginDrainToken(token, scope string) {
	if token == "" || scope == "" {
		return
	}
	g.mu.Lock()
	if g.draining == nil {
		g.draining = make(map[string]int)
	}
	if g.drainTokens == nil {
		g.drainTokens = make(map[string]string)
	}
	g.drainTokens[token] = scope
	g.draining[scope]++
	g.mu.Unlock()
}

func (g *localPublishGuard) endDrainToken(token string) {
	if token == "" {
		return
	}
	g.mu.Lock()
	if scope, ok := g.drainTokens[token]; ok {
		delete(g.drainTokens, token)
		g.draining[scope]--
		if g.draining[scope] <= 0 {
			delete(g.draining, scope)
		}
	}
	g.mu.Unlock()
}

func (g *localPublishGuard) waitDrain(ctx context.Context, scopes []string) error {
	unique := deduplicatePublishScopes(scopes)
	if len(unique) == 0 {
		return nil
	}
	for {
		g.mu.Lock()
		if !hasScopeOverlapLocked(g.active, g.activeTotal, unique) {
			g.mu.Unlock()
			return nil
		}
		if g.notify == nil {
			g.notify = make(chan struct{})
		}
		ch := g.notify
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Store) hasRuntimeHeartbeat() bool {
	return s != nil && s.runtimeHeartbeatStarted.Load()
}

func (s *Store) fastPathSelfHeld() bool {
	if s == nil {
		return false
	}
	return s.localPublish.isFastPathActive(s.mailboxCache.shared, time.Now(), time.Time{})
}

func (s *Store) invalidateLocalFastPath() {
	if s == nil {
		return
	}
	s.fastPathEpoch.Add(1)
	s.localPublish.clearFastPath()
}

// TryAcquireLocalPublishLease enters the zero-PG-write local fast path when
// this store exclusively holds a valid monotonic single-instance lease and no
// local drain or credential rotation overlaps scopes.
func (s *Store) TryAcquireLocalPublishLease(scopes []string, deadline time.Time) (release func(), acquired bool, draining bool) {
	if s == nil {
		return nil, false, false
	}
	return s.localPublish.tryAcquire(s.mailboxCache.shared, scopes, time.Now(), deadline)
}

// LockLocalPublishScopesForMutation atomically checks for overlapping in-flight
// local read publications and blocks new local fast-path publications for scopes
// until the returned unlock callback runs (after transaction Commit + cache invalidation).
func (s *Store) LockLocalPublishScopesForMutation(scopes []string) (unlock func(), busyScope string) {
	if s == nil {
		return func() {}, ""
	}
	return s.localPublish.lockForMutation(scopes)
}

// LockAvailableLocalPublishScopesForMutation accepts every scope group that has
// no active local publication overlap and marks accepted groups as rotating.
func (s *Store) LockAvailableLocalPublishScopesForMutation(scopeGroups [][]string) (accepted []bool, unlock func()) {
	if s == nil {
		res := make([]bool, len(scopeGroups))
		for i := range res {
			res[i] = true
		}
		return res, func() {}
	}
	return s.localPublish.lockAvailableForMutation(scopeGroups)
}

// BeginLocalPublishDrain marks scopes as draining locally so new local
// fast-path read publications are rejected immediately.
func (s *Store) BeginLocalPublishDrain(scopes []string) func() {
	if s == nil {
		return func() {}
	}
	return s.localPublish.beginDrain(scopes)
}

// WaitLocalPublishDrain waits until all in-flight local read publications
// overlapping scopes have completed.
func (s *Store) WaitLocalPublishDrain(ctx context.Context, scopes []string) error {
	if s == nil {
		return nil
	}
	return s.localPublish.waitDrain(ctx, scopes)
}

// SetLocalPublishFastPathForTest overrides single-instance fast-path admission
// for deterministic unit tests.
func (s *Store) SetLocalPublishFastPathForTest(enabled bool) {
	if s == nil {
		return
	}
	if enabled {
		s.localPublish.setTestMode(1)
	} else {
		s.localPublish.setTestMode(-1)
	}
}

// ResetLocalPublishFastPathForTest restores production fast-path lease checks.
func (s *Store) ResetLocalPublishFastPathForTest() {
	if s == nil {
		return
	}
	s.localPublish.setTestMode(0)
}

func (s *Store) revokeForeignFastPathLease(ctx context.Context, holderID string) {
	if s == nil || s.db == nil || holderID == "" || holderID == s.runtimeInstanceID {
		return
	}
	_, _ = s.db.ExecContext(WithScopedMailboxInvalidation(ctx),
		`UPDATE credential_publish_fastpath_lease
		SET revoked = TRUE
		WHERE id = 1 AND holder_id = $1 AND lease_until > clock_timestamp() AND NOT revoked`,
		holderID)
}

func (s *Store) revokeForeignFastPathLeaseAsync(holderID string) {
	if s == nil || s.db == nil || holderID == "" || holderID == s.runtimeInstanceID {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s.revokeForeignFastPathLease(ctx, holderID)
	}()
}

// checkForeignFastPathLeaseTx locks the single-row fast-path lease FOR SHARE
// when this process does not itself hold an active single-instance lease.
// Holding FOR SHARE prevents any peer from acquiring a fresh fast-path lease
// until the caller's rotation transaction commits or rolls back, while
// permitting concurrent rotations across peers without blocking each other.
func (s *Store) checkForeignFastPathLeaseTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	if !s.hasRuntimeHeartbeat() || s.fastPathSelfHeld() {
		return false, nil
	}
	var holderID string
	var active bool
	err := s.txQueryRowContext(ctx, tx,
		`SELECT holder_id, lease_until > clock_timestamp()
		FROM credential_publish_fastpath_lease
		WHERE id = 1 FOR SHARE`).Scan(&holderID, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if active && holderID != "" && holderID != s.runtimeInstanceID {
		s.revokeForeignFastPathLeaseAsync(holderID)
		return true, nil
	}
	return false, nil
}

func (s *Store) migratePublishCoordination(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS credential_publish_lock (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO credential_publish_lock(id,revision) VALUES(1,1) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS credential_publication_generation (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO credential_publication_generation(id,revision) VALUES(1,1) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS credential_publish_drains (scope TEXT PRIMARY KEY, token TEXT NOT NULL, expires_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS credential_publish_leases (token TEXT NOT NULL, scope TEXT NOT NULL, expires_at BIGINT NOT NULL, PRIMARY KEY(token,scope))`,
		`CREATE INDEX IF NOT EXISTS credential_publish_lease_scope ON credential_publish_leases(scope,expires_at)`,
		`CREATE TABLE IF NOT EXISTS credential_publish_fastpath_lease (id INTEGER PRIMARY KEY CHECK(id=1), holder_id TEXT NOT NULL DEFAULT '', lease_until TIMESTAMPTZ NOT NULL DEFAULT to_timestamp(0), revoked BOOLEAN NOT NULL DEFAULT FALSE) WITH (fillfactor = 50)`,
		`INSERT INTO credential_publish_fastpath_lease(id,holder_id,lease_until,revoked) VALUES(1,'',to_timestamp(0),FALSE) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS pool_binding_sequence (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO pool_binding_sequence(id,revision) VALUES(1,1) ON CONFLICT(id) DO NOTHING`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return err
		}
	}
	_, err := s.txExecContext(ctx, tx, `ALTER TABLE pool_project_aliases ADD COLUMN IF NOT EXISTS binding_revision BIGINT NOT NULL DEFAULT 1`)
	return err
}

func publicationToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

const credPublishGlobalKey = 7301944805

// Older callers that cannot name their affected aliases take the exclusive gate.
func (s *Store) lockCredentialPublishTx(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock($1::bigint)`, credPublishGlobalKey)
	return err
}

// Every publisher takes the gate before its sorted scopes. Client/admin readers
// can overlap, while a drain takes the exclusive side of the same scope.
func (s *Store) lockPublishScopesTx(ctx context.Context, tx *sql.Tx, scopes []string, drain bool) error {
	if slices.Contains(scopes, "*") {
		return s.lockCredentialPublishTx(ctx, tx)
	}
	_, err := s.txExecContext(ctx, tx, `WITH gate AS MATERIALIZED (
		SELECT pg_advisory_xact_lock_shared($1::bigint)
	), keys AS MATERIALIZED (
		SELECT DISTINCT CASE WHEN scope ~ '^alias:[0-9]+$'
			THEN -substring(scope FROM 7)::bigint
			ELSE (hashtextextended(scope, 17) & 4611686018427387903) | 4611686018427387904 END AS k
		FROM unnest($2::text[]) AS t(scope)
	)
	SELECT CASE WHEN $3::boolean THEN pg_advisory_xact_lock(k)
		ELSE pg_advisory_xact_lock_shared(k) END
	FROM gate CROSS JOIN keys ORDER BY k`, credPublishGlobalKey, scopes, drain)
	return err
}

// AcquirePublishLease registers before callers re-read authorization. A drain
// cannot commit new credentials until this lease ends, including that re-read.
func (s *Store) AcquirePublishLease(ctx context.Context, scopes []string, deadline time.Time) (string, error) {
	if len(scopes) == 0 || !deadline.After(time.Now()) {
		return "", ErrPublicationDraining
	}
	token, err := publicationToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = s.lockPublishScopesTx(ctx, tx, scopes, false); err != nil {
		return "", err
	}
	now := time.Now()
	if !deadline.After(now) {
		return "", ErrPublicationDraining
	}
	res, err := s.txExecContext(ctx, tx, `WITH expired AS (
		DELETE FROM credential_publish_leases WHERE (token,scope) IN (
			SELECT token,scope FROM credential_publish_leases WHERE expires_at<=$1
			ORDER BY token,scope LIMIT 64 FOR UPDATE SKIP LOCKED
		)
	)
	INSERT INTO credential_publish_leases(token,scope,expires_at)
	SELECT DISTINCT $2::text, sc, $3::bigint FROM unnest($4::text[]) AS t(sc)
	WHERE NOT EXISTS (SELECT 1 FROM credential_publish_drains
		WHERE expires_at>$1 AND (scope='*' OR scope=ANY($4) OR '*'=ANY($4)))
	AND (SELECT count(*) FROM (
		SELECT DISTINCT token FROM credential_publish_leases WHERE expires_at>$1 LIMIT $5
	) active_tokens) < $5`,
		now.UnixNano(), token, deadline.UnixNano(), scopes, MaxPublishLeases)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 || !deadline.After(time.Now()) {
		return "", ErrPublicationDraining
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) ReleasePublishLease(ctx context.Context, token string) error {
	_, err := s.execContext(ctx, `DELETE FROM credential_publish_leases WHERE token=?`, token)
	return err
}

func (s *Store) BeginPublicationDrain(ctx context.Context, scope string, deadline time.Time) (string, error) {
	token, err := publicationToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = s.lockPublishScopesTx(ctx, tx, []string{scope}, true); err != nil {
		return "", err
	}
	committed := false
	s.localPublish.beginDrainToken(token, scope)
	defer func() {
		if !committed {
			s.localPublish.endDrainToken(token)
		}
	}()
	now := time.Now().UnixNano()
	if deadline.UnixNano() <= now {
		return "", ErrPublicationDraining
	}
	if _, err = s.txExecContext(ctx, tx, `DELETE FROM credential_publish_drains WHERE expires_at<=? AND scope=?`, now, scope); err != nil {
		return "", err
	}
	var overlap bool
	if scope == "*" {
		err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM credential_publish_drains WHERE expires_at>?)`, now).Scan(&overlap)
	} else {
		err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM credential_publish_drains WHERE expires_at>? AND scope IN ('*', ?))`, now, scope).Scan(&overlap)
	}
	if err != nil {
		return "", err
	}
	if overlap {
		return "", ErrPublicationDraining
	}
	if scope == "*" {
		if _, err = s.txExecContext(ctx, tx, `UPDATE credential_publication_generation SET revision=revision+1 WHERE id=1`); err != nil {
			return "", err
		}
	}
	if _, err = s.txExecContext(ctx, tx, `INSERT INTO credential_publish_drains(scope,token,expires_at) VALUES(?,?,?)`, scope, token, deadline.UnixNano()); err != nil {
		return "", err
	}
	if s.hasRuntimeHeartbeat() {
		// Unconditionally lock the single fast-path lease row FOR UPDATE so
		// BeginPublicationDrain and any peer's syncFastPath serialize strictly:
		// any peer acquiring the row after this commit sees the inserted drain.
		var holderID string
		var active, revoked bool
		fpErr := s.txQueryRowContext(ctx, tx,
			`SELECT holder_id, lease_until > clock_timestamp(), revoked
			FROM credential_publish_fastpath_lease
			WHERE id = 1 FOR UPDATE`).Scan(&holderID, &active, &revoked)
		if fpErr != nil && !errors.Is(fpErr, sql.ErrNoRows) {
			return "", fpErr
		}
		if fpErr == nil && active && holderID != "" && holderID != s.runtimeInstanceID && !revoked {
			if _, err = s.txExecContext(ctx, tx,
				`UPDATE credential_publish_fastpath_lease SET revoked = TRUE WHERE id = 1`); err != nil {
				return "", err
			}
		}
	}
	if scope == "*" {
		s.invalidateAllMailboxCache()
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	committed = true
	if scope == "*" {
		s.invalidateAllMailboxCache()
	}
	return token, nil
}

type pubGenCall struct {
	epoch uint64
	done  chan struct{}
	rev   int64
	err   error
}

func (s *Store) PublicationGeneration(ctx context.Context) (int64, error) {
	var revision int64
	err := s.queryRowContext(ctx, `SELECT revision FROM credential_publication_generation WHERE id=1`).Scan(&revision)
	return revision, err
}

// PublicationGenerationCached reads the global publication generation from the
// epoch-invalidated hot cache, coalescing concurrent misses into a single DB
// query so unauthenticated public traffic cannot amplify PostgreSQL reads.
func (s *Store) PublicationGenerationCached(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	key := mailboxCacheKey{kind: mailboxPubGenKey}
	cached, token := s.cachedMailbox(key)
	if cached != nil {
		return cached.(int64), nil
	}
	s.pubGenFlightMu.Lock()
	if shared := s.mailboxCache.shared; shared != nil && !token.valid {
		token.epoch = shared.epoch.Load()
	}
	call := s.pubGenFlight
	leader := call == nil || call.epoch != token.epoch
	if leader {
		call = &pubGenCall{epoch: token.epoch, done: make(chan struct{})}
		s.pubGenFlight = call
	}
	s.pubGenFlightMu.Unlock()

	if leader {
		queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		rev, err := s.PublicationGeneration(queryCtx)
		cancel()
		if err == nil && token.valid {
			s.mailboxCache.put(key, token, rev)
		}
		call.rev, call.err = rev, err
		s.pubGenFlightMu.Lock()
		if s.pubGenFlight == call {
			s.pubGenFlight = nil
		}
		s.pubGenFlightMu.Unlock()
		close(call.done)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, err
		}
		return rev, nil
	}
	select {
	case <-call.done:
		if call.err == nil && s.mailboxCache.shared != nil && s.mailboxCache.shared.epoch.Load() != call.epoch {
			return s.PublicationGeneration(ctx)
		}
		return call.rev, call.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (s *Store) WaitPublicationDrain(ctx context.Context, scope string) error {
	if err := s.WaitLocalPublishDrain(ctx, []string{scope}); err != nil {
		return err
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pending bool
		var err error
		if scope == "*" {
			err = s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credential_publish_leases WHERE expires_at>?)`, time.Now().UnixNano()).Scan(&pending)
		} else {
			err = s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credential_publish_leases WHERE expires_at>? AND scope IN ('*', ?))`, time.Now().UnixNano(), scope).Scan(&pending)
		}
		if err != nil {
			return err
		}
		if !pending && s.hasRuntimeHeartbeat() {
			var holderID string
			var foreignActive, foreignRevoked bool
			fpErr := s.queryRowContext(ctx,
				`SELECT holder_id, lease_until > clock_timestamp(), revoked
				FROM credential_publish_fastpath_lease
				WHERE id = 1`).Scan(&holderID, &foreignActive, &foreignRevoked)
			if fpErr != nil && !errors.Is(fpErr, sql.ErrNoRows) {
				return fpErr
			}
			if fpErr == nil && foreignActive && holderID != "" && holderID != s.runtimeInstanceID {
				pending = true
				if !foreignRevoked {
					s.revokeForeignFastPathLease(ctx, holderID)
				}
			}
		}
		if !pending {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Store) EndPublicationDrain(ctx context.Context, token string) error {
	defer s.localPublish.endDrainToken(token)
	_, err := s.execContext(ctx, `DELETE FROM credential_publish_drains WHERE token=?`, token)
	return err
}

// PoolProjectPublicationIdentity includes the persistent link generation and
// project key, so unlink/relink and key changes invalidate a waiting response.
func (s *Store) PoolProjectPublicationIdentity(ctx context.Context, clientID string, aliasID int64) (string, int64, error) {
	var key string
	var revision int64
	err := s.queryRowContext(ctx, `SELECT c.token_hash,
		GREATEST(COALESCE(p.binding_revision,0), CASE WHEN EXISTS(SELECT 1 FROM pool_leases l WHERE l.client_id=c.id AND l.alias_id=? AND l.state='used') THEN 1 ELSE 0 END)
		FROM pool_clients c LEFT JOIN pool_project_aliases p ON p.client_id=c.id AND p.alias_id=? WHERE c.id=? AND c.enabled=TRUE`, aliasID, aliasID, clientID).Scan(&key, &revision)
	return key, revision, err
}
