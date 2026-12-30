package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"icloud-api/internal/domain"
)

func listenMailboxTestStore(s *Store) *mailboxNotifyHub {
	e := &sharedMailboxEpoch{}
	h := &mailboxNotifyHub{schemas: map[string][]*sharedMailboxEpoch{"public": {e}}}
	h.ready.Store(true)
	e.hub.Store(h)
	s.mailboxCache.shared = e
	return h
}

func TestMailboxColdFillDoubleBump(t *testing.T) {
	s := &Store{}
	listenMailboxTestStore(s)
	var wg sync.WaitGroup
	var stale atomic.Int64
	for worker := range 20 {
		id := int64(worker + 1)
		hash := []byte{0x12, byte(id)}
		key := mailboxCacheKey{kind: mailboxIdentityKey, hash: string(hash)}
		var binding any = domain.MailboxBinding{Alias: domain.Alias{ID: id}, Account: domain.Account{ID: id}}
		commit, committed := make(chan struct{}), make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range commit {
				s.InvalidateRotatedAliases([]int64{id}, []int64{id}, [][]byte{hash}, nil)
				committed <- struct{}{}
			}
		}()
		go func() {
			defer wg.Done()
			defer close(commit)
			for range 5000 {
				_, before := s.cachedMailbox(key)
				s.InvalidateRotatedAliases([]int64{id}, []int64{id}, [][]byte{hash}, nil)
				_, during := s.cachedMailbox(key)
				commit <- struct{}{}
				s.mailboxCache.put(key, during, binding)
				<-committed
				s.mailboxCache.put(key, before, binding)
				s.mailboxCache.put(key, during, binding)
				if got, _ := s.cachedMailbox(key); got != nil {
					stale.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if n := stale.Load(); n != 0 {
		t.Fatalf("%d stale fills after rotation", n)
	}
}

func TestMailboxNotificationsAndDisconnect(t *testing.T) {
	s := &Store{}
	h := listenMailboxTestStore(s)
	e := s.mailboxCache.shared
	h.bumpSchema("ac:public:2,3")
	h.bumpSchema("k:public:258,65535|7,8")
	h.bumpSchema("m:public:7")
	h.bumpSchema("pc:public:client")
	h.bumpSchema("pl:public:lease")
	h.bumpSchema("g:other")
	g, a, b, ok := s.MailboxScopeVersion(7, 2)
	if !ok || g != 0 || a != 2 || b != 1 || e.aliasSlotEpoch[8].Load() != 1 || e.accountSlotEpoch[3].Load() != 1 ||
		e.keySlotEpoch[keySlotIndex([]byte{1, 2})].Load() != 1 || e.keySlotEpoch[65535].Load() != 1 ||
		e.poolClientSlotEpoch[poolSlot("client")&4095].Load() != 1 || e.poolLeaseSlotEpoch[poolSlot("lease")&16383].Load() != 1 {
		t.Fatal("scoped notification missed or advanced unrelated slots")
	}
	for i, payload := range []string{"g:public", "k:public:1,2|" + strings.Repeat("1,", 256) + "2", "pc:public:" + strings.Repeat("x", 7490), "k:public:bad|1"} {
		h.bumpSchema(payload)
		if e.epoch.Load() != uint64(i+1) {
			t.Fatalf("missing global fallback #%d", i)
		}
	}
	for _, kind := range []int{mailboxIdentityKey, mailboxBindingKey, mailboxPoolClientKey, mailboxPoolLeaseKey} {
		key := mailboxCacheKey{kind: kind, hash: "key"}
		_, stamp := s.cachedMailbox(key)
		s.mailboxCache.put(key, stamp, "hit")
		if v, _ := s.cachedMailbox(key); v != "hit" {
			t.Fatal("expected warm cache")
		}
		h.ready.Store(false)
		if v, token := s.cachedMailbox(key); v != nil || token.valid {
			t.Fatal("disconnected listener allowed cache access")
		}
		h.bumpAll()
		h.ready.Store(true)
		s.mailboxCache.put(key, stamp, "stale")
		if v, _ := s.cachedMailbox(key); v != nil {
			t.Fatal("stale entry after reconnect")
		}
	}
}

func TestMailboxPoolCacheRotationAndExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(100, 0).UTC()
	expires := now.Add(time.Minute)
	digest := poolTokenHash("original")
	var authReads, leaseReads int
	row := func(v ...driver.Value) driver.Rows {
		return &stubRows{cols: make([]string, len(v)), data: [][]driver.Value{v}}
	}
	conn := &archiveTestConn{}
	conn.queryFn = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM pool_leases l"):
			leaseReads++
			if args[1].Value != "client" {
				return &stubRows{}, nil
			}
			state := "leased"
			if !now.Before(expires) {
				state = "expired"
			}
			return row("lease", int64(8), "address", "client", "project", "req", state, "exclusive", timestamp(now), timestamp(expires), timestamp(now)), nil
		case strings.Contains(q, "FOR UPDATE"):
			return row("exclusive", "", "", digest), nil
		case strings.Contains(q, "WHERE token_hash"):
			authReads++
			if args[0].Value != digest {
				return &stubRows{}, nil
			}
			return row("client", "project", "exclusive", true, "", "", timestamp(expires), 0, 0, 0, 0, false, "", "", timestamp(now)), nil
		}
		return nil, fmt.Errorf("unexpected query %s", q)
	}
	conn.execFn = func(q string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(q, "UPDATE pool_clients") {
			digest = args[4].Value.(string)
		}
		return driver.RowsAffected(1), nil
	}
	s := newArchiveTestStore(conn, now)
	defer s.Close()
	s.now = func() time.Time { return now }
	listenMailboxTestStore(s)
	for range 3 {
		v, err := s.AuthenticatePoolClient(ctx, "original")
		if err != nil || v.ExpiresAt == nil || !v.ExpiresAt.Equal(expires) {
			t.Fatalf("client expiry: %v %v", v.ExpiresAt, err)
		}
		*v.ExpiresAt = now
	}
	if authReads != 1 {
		t.Fatalf("auth queries: %d", authReads)
	}
	next, err := s.UpdatePoolClient(ctx, "client", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AuthenticatePoolClient(ctx, "original"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token after rotation: %v", err)
	}
	if _, err = s.AuthenticatePoolClient(ctx, next); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		v, err := s.GetPoolLease(ctx, "lease", "client")
		if err != nil || v.State != "leased" {
			t.Fatalf("lease: %s %v", v.State, err)
		}
	}
	if leaseReads != 1 {
		t.Fatalf("lease queries: %d", leaseReads)
	}
	if _, err = s.GetPoolLease(ctx, "lease", "other"); !errors.Is(err, ErrNotFound) {
		t.Fatal("lease shared across clients")
	}
	s.InvalidatePoolLeaseScope("lease", 8)
	if _, err = s.GetPoolLease(ctx, "lease", "client"); err != nil || leaseReads != 3 {
		t.Fatalf("lease not refreshed: %v", err)
	}
	now = expires
	if _, err = s.AuthenticatePoolClient(ctx, next); !errors.Is(err, ErrPoolClientExpired) || authReads != 3 {
		t.Fatalf("expired client: %v, queries %d", err, authReads)
	}
	if v, err := s.GetPoolLease(ctx, "lease", "client"); err != nil || v.State != "expired" || leaseReads != 4 {
		t.Fatalf("expired lease: %s %v", v.State, err)
	}
}

func TestMailboxScopedTracer(t *testing.T) {
	e := &sharedMailboxEpoch{}
	tracer := newMailboxWriteTracer(e)
	conn := &pgx.Conn{}
	trace := func(ctx context.Context, q, tag string, args ...any) {
		ctx = tracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: q, Args: args})
		tracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag(tag)})
	}
	ctx := context.Background()
	trace(WithScopedMailboxInvalidation(ctx), "UPDATE aliases SET enabled = false", "UPDATE 1")
	for _, tbl := range []string{"pool_leases", "latest_messages", "alias_messages", "archived_messages", "alias_receive_revisions"} {
		if mailboxCoreWriteSQL("DELETE FROM " + tbl) {
			t.Fatal(tbl)
		}
	}
	trace(ctx, "UPDATE pool_clients SET expires_at = $1, webhook_policy_version = $8 WHERE id = $9", "UPDATE 1", 0, 0, 0, 0, 0, 0, 0, 1, "client")
	trace(ctx, "COMMIT", "COMMIT")
	if e.epoch.Load() != 0 || e.poolClientSlotEpoch[poolSlot("client")&4095].Load() != 2 {
		t.Fatal("scoped transaction lost client scope")
	}
	trace(ctx, "UPDATE accounts SET enabled = false", "UPDATE 1")
	trace(WithScopedMailboxInvalidation(ctx), "COMMIT", "COMMIT")
	if e.epoch.Load() != 1 {
		t.Fatal("unknown write did not invalidate globally")
	}
}

func TestMailboxTouchAliasCloseFlush(t *testing.T) {
	now := time.Unix(100, 0)
	var writes [][]int64
	conn := &archiveTestConn{execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
		if !strings.Contains(q, "GREATEST(aliases.last_accessed_at, v.ts)") || !strings.Contains(q, "FROM (VALUES") {
			return nil, fmt.Errorf("unexpected write: %s", q)
		}
		var values []int64
		for _, arg := range args {
			values = append(values, arg.Value.(int64))
		}
		writes = append(writes, values)
		return driver.RowsAffected(len(args) / 2), nil
	}}
	s := newArchiveTestStore(conn, now)
	defer s.Close()
	listenMailboxTestStore(s)
	touch := func(id int64, offset time.Duration) {
		t.Helper()
		if err := s.TouchAliasAccess(context.Background(), id, now.Add(offset)); err != nil {
			t.Fatal(err)
		}
	}
	touch(9, 0)
	touch(3, 0)
	touch(9, time.Second)
	if err := s.flushAliasAccess(); err != nil {
		t.Fatal(err)
	}
	touch(3, 59*time.Second)
	touch(9, time.Minute+time.Second)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 2 || !slices.Equal(writes[0], []int64{3, timestamp(now), 9, timestamp(now.Add(time.Second))}) ||
		!slices.Equal(writes[1], []int64{9, timestamp(now.Add(time.Minute + time.Second))}) || s.mailboxCache.shared.epoch.Load() != 0 {
		t.Fatalf("unexpected batches: %v", writes)
	}
	if err := s.TouchAliasAccess(context.Background(), 3, now); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("touch after close: %v", err)
	}
}

func TestMailboxCoreWriteSQLJoinNoFalsePositive(t *testing.T) {
	noMatch := []string{
		`UPDATE account_runtime_leases l SET lease_until = $1 FROM accounts a WHERE a.id = l.account_id`,
		`INSERT INTO account_pacing_events(account_id) SELECT id FROM accounts WHERE enabled = TRUE`,
		`DELETE FROM pool_leases l USING aliases a WHERE a.id = l.alias_id`,
		`-- UPDATE accounts SET enabled = false` + "\nSELECT * FROM accounts",
		`/* /* UPDATE accounts */ UPDATE aliases */ SELECT 1`,
		`SELECT $fn$UPDATE accounts SET enabled = false$fn$`,
	}
	for _, q := range noMatch {
		if mailboxCoreWriteSQL(q) {
			t.Fatalf("false positive mailboxCoreWriteSQL for: %s", q)
		}
	}
	mustMatch := []string{
		`UPDATE accounts SET enabled = false WHERE id = $1`,
		`UPDATE ONLY public."accounts" SET enabled = false`,
		`WITH cte AS (SELECT id FROM pool_members) UPDATE aliases SET enabled = false FROM cte WHERE aliases.id = cte.id`,
		`DELETE FROM public.pool_clients WHERE id = $1`,
		`INSERT INTO aliases(account_id) VALUES($1)`,
	}
	for _, q := range mustMatch {
		if !mailboxCoreWriteSQL(q) {
			t.Fatalf("missed core write in mailboxCoreWriteSQL for: %s", q)
		}
	}
}

func TestMailboxNotificationBatchAndRuntimeMembership(t *testing.T) {
	s := &Store{}
	h := listenMailboxTestStore(s)
	e := s.mailboxCache.shared
	wake := make(chan struct{}, 1)
	e.runtimeWatchers.Store(s, wake)
	if !s.localPublish.grantFastPathIfEpochMatches(e, &s.fastPathEpoch, s.fastPathEpoch.Load(), time.Now().Add(10*time.Second)) {
		t.Fatal("failed to grant fast-path lease")
	}
	if !s.IsSingleRuntimeInstance() {
		t.Fatal("expected IsSingleRuntimeInstance=true when listening and monotonic lease valid")
	}

	// 64-alias batch claim notification must stay scoped without bumping global epoch.
	var slots, ids []string
	for i := 1; i <= 64; i++ {
		slots = append(slots, fmt.Sprintf("%d", i))
		ids = append(ids, fmt.Sprintf("%d", i+100))
	}
	h.bumpSchema("k:public:" + strings.Join(slots, ",") + "|" + strings.Join(ids, ","))
	if e.epoch.Load() != 0 {
		t.Fatalf("64-alias batch notification triggered global epoch=%d", e.epoch.Load())
	}
	if e.aliasSlotEpoch[164].Load() != 1 || e.keySlotEpoch[64].Load() != 1 {
		t.Fatal("64-alias batch notification missed slot updates")
	}

	// rt: notification resets single-instance flag immediately and signals watcher without bumping global epoch.
	h.bumpSchema("rt:public:changed")
	if e.epoch.Load() != 0 {
		t.Fatalf("rt notification must not bump global epoch, got %d", e.epoch.Load())
	}
	if s.IsSingleRuntimeInstance() {
		t.Fatal("rt notification failed to clear local fast-path lease")
	}
	select {
	case <-wake:
	default:
		t.Fatal("rt notification failed to signal runtime watcher")
	}

	// fp: revocation notification also clears fast-path immediately without global epoch bump.
	if !s.localPublish.grantFastPathIfEpochMatches(e, &s.fastPathEpoch, s.fastPathEpoch.Load(), time.Now().Add(10*time.Second)) {
		t.Fatal("failed to re-grant fast-path lease")
	}
	h.bumpSchema("fp:public:peer-1:1")
	if e.epoch.Load() != 0 {
		t.Fatalf("fp notification must not bump global epoch, got %d", e.epoch.Load())
	}
	if s.IsSingleRuntimeInstance() {
		t.Fatal("fp notification failed to clear local fast-path lease")
	}
	select {
	case <-wake:
	default:
		t.Fatal("fp notification failed to signal runtime watcher")
	}
}

func TestLocalPublishGuardLeaseBoundsAndMutationExclusion(t *testing.T) {
	s := &Store{}
	listenMailboxTestStore(s)
	e := s.mailboxCache.shared
	now := time.Now()

	// Without monotonic lease grant, local fast path is rejected (falls back to PG lease).
	if _, acquired, draining := s.TryAcquireLocalPublishLease([]string{"alias:42"}, now.Add(3*time.Second)); acquired || draining {
		t.Fatalf("expected fallback before lease grant, got acquired=%v draining=%v", acquired, draining)
	}

	// Grant monotonic lease with valid window.
	gen := s.fastPathEpoch.Load()
	if !s.localPublish.grantFastPathIfEpochMatches(e, &s.fastPathEpoch, gen, now.Add(11*time.Second)) {
		t.Fatal("expected monotonic lease grant to succeed")
	}

	// Stale epoch grant must be refused (simulates rt:/fp: arriving mid-renewal).
	s.fastPathEpoch.Add(1)
	if s.localPublish.grantFastPathIfEpochMatches(e, &s.fastPathEpoch, gen, now.Add(11*time.Second)) {
		t.Fatal("stale epoch must not grant local fast path")
	}
	if s.IsSingleRuntimeInstance() {
		t.Fatal("stale grant must leave fast path disabled")
	}

	// Re-grant cleanly and check deadline > fastPathWriteMax (5s) is rejected.
	if !s.localPublish.grantFastPathIfEpochMatches(e, &s.fastPathEpoch, s.fastPathEpoch.Load(), now.Add(11*time.Second)) {
		t.Fatal("re-grant failed")
	}
	if _, acquired, draining := s.TryAcquireLocalPublishLease([]string{"alias:42"}, time.Now().Add(fastPathWriteMax+time.Second)); acquired || draining {
		t.Fatalf("deadline exceeding fastPathWriteMax must fall back to PG lease, got acquired=%v draining=%v", acquired, draining)
	}

	// Active local read blocks rotation on overlapping scope (ClaimPool / ActPoolLease / UnlinkPoolProjectAlias).
	relRead, acquired, draining := s.TryAcquireLocalPublishLease([]string{"alias:42", "client:c1"}, time.Now().Add(4*time.Second))
	if !acquired || draining {
		t.Fatalf("expected local read acquisition, got acquired=%v draining=%v", acquired, draining)
	}
	if _, busy := s.LockLocalPublishScopesForMutation([]string{"alias:42"}); busy != "alias:42" {
		t.Fatalf("expected busyScope=alias:42 while local read active, got %q", busy)
	}
	if _, busy := s.LockLocalPublishScopesForMutation([]string{"*"}); busy != "*" {
		t.Fatalf("expected wildcard mutation busy while local read active, got %q", busy)
	}

	// Batch selective locking skips active lease group while reserving non-overlapping groups.
	accepted, unlockBatch := s.LockAvailableLocalPublishScopesForMutation([][]string{
		{"alias:42", "client:c1"},
		{"alias:99", "client:c2"},
	})
	if accepted[0] || !accepted[1] {
		t.Fatalf("expected accepted=[false true], got %v", accepted)
	}
	// Reserved rotating alias:99 forces new local read to fall back to PG lease (draining=false).
	if _, acq99, drain99 := s.TryAcquireLocalPublishLease([]string{"alias:99"}, time.Now().Add(4*time.Second)); acq99 || drain99 {
		t.Fatalf("expected rotating alias:99 to fall back to PG lease, got acquired=%v draining=%v", acq99, drain99)
	}
	unlockBatch()

	// After batch unlock, alias:99 can use local fast path again.
	rel99, acq99, drain99 := s.TryAcquireLocalPublishLease([]string{"alias:99"}, time.Now().Add(4*time.Second))
	if !acq99 || drain99 {
		t.Fatalf("expected alias:99 fast path restored after unlock, got acquired=%v draining=%v", acq99, drain99)
	}
	rel99()

	// Once active alias:42 read completes, mutation lock succeeds and blocks new local reads until unlocked.
	relRead()
	unlockMut, busy := s.LockLocalPublishScopesForMutation([]string{"alias:42"})
	if busy != "" {
		t.Fatalf("expected mutation lock after read release, got busy=%q", busy)
	}
	if _, acq42, drain42 := s.TryAcquireLocalPublishLease([]string{"alias:42"}, time.Now().Add(4*time.Second)); acq42 || drain42 {
		t.Fatalf("expected rotating alias:42 to fall back to PG lease, got acquired=%v draining=%v", acq42, drain42)
	}
	unlockMut()

	// Expired monotonic lease automatically rejects local fast path without waiting for PG.
	s.localPublish.mu.Lock()
	s.localPublish.fastPathValidUntil = time.Now().Add(-time.Millisecond)
	s.localPublish.mu.Unlock()
	if _, acqExp, _ := s.TryAcquireLocalPublishLease([]string{"alias:42"}, time.Now().Add(2*time.Second)); acqExp {
		t.Fatal("expired monotonic lease must reject local fast path")
	}
}

func TestLoadMailboxColdLeaderPanicAndNotFoundReuse(t *testing.T) {
	s := &Store{}
	listenMailboxTestStore(s)
	e := s.mailboxCache.shared
	key := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: 77}

	started := make(chan struct{})
	release := make(chan struct{})
	followerDone := make(chan struct {
		val domain.Alias
		err error
	}, 1)

	var calls int
	// Leader panics while follower is waiting; follower must NOT panic and must recover by loading.
	go func() {
		defer func() { _ = recover() }()
		_, _ = loadMailboxCold(context.Background(), s, key, func() (domain.Alias, error) {
			calls++
			close(started)
			<-release
			panic("simulated leader panic")
		}, func(v domain.Alias) domain.Alias { return v })
	}()
	<-started
	go func() {
		v, err := loadMailboxCold(context.Background(), s, key, func() (domain.Alias, error) {
			return domain.Alias{ID: 77, AccountID: 3, Address: "ok@icloud.com"}, nil
		}, func(v domain.Alias) domain.Alias { return v })
		followerDone <- struct {
			val domain.Alias
			err error
		}{val: v, err: err}
	}()
	time.Sleep(15 * time.Millisecond)
	close(release)

	res := <-followerDone
	if res.err != nil || res.val.ID != 77 {
		t.Fatalf("follower failed after leader panic: val=%+v err=%v", res.val, res.err)
	}

	// ErrNotFound leader result is reused by follower even when an unrelated alias bumps ownerFence.
	missKey := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: 88}
	missStarted := make(chan struct{})
	missRelease := make(chan struct{})
	var missLoads int
	leaderErrCh := make(chan error, 1)
	followerErrCh := make(chan error, 1)

	go func() {
		_, err := loadMailboxCold(context.Background(), s, missKey, func() (domain.Alias, error) {
			missLoads++
			close(missStarted)
			<-missRelease
			return domain.Alias{}, ErrNotFound
		}, func(v domain.Alias) domain.Alias { return v })
		leaderErrCh <- err
	}()
	<-missStarted
	go func() {
		_, err := loadMailboxCold(context.Background(), s, missKey, func() (domain.Alias, error) {
			missLoads++
			return domain.Alias{}, ErrNotFound
		}, func(v domain.Alias) domain.Alias { return v })
		followerErrCh <- err
	}()
	time.Sleep(15 * time.Millisecond)
	e.bumpAlias(9999) // bumps ownerFence for unrelated alias
	close(missRelease)

	if err := <-leaderErrCh; !errors.Is(err, ErrNotFound) {
		t.Fatalf("leader err=%v", err)
	}
	if err := <-followerErrCh; !errors.Is(err, ErrNotFound) {
		t.Fatalf("follower err=%v", err)
	}
	if missLoads != 1 {
		t.Fatalf("expected follower to coalesce ErrNotFound across unrelated ownerFence bump, loads=%d", missLoads)
	}
}

func TestMailboxHotCacheOwnerFenceAndShardByteBudget(t *testing.T) {
	s := &Store{}
	listenMailboxTestStore(s)
	e := s.mailboxCache.shared

	// Unrelated alias mutation while filling alias 10 must NOT reject alias 10's cold fill.
	keyA := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: 10}
	_, tokA := s.cachedMailbox(keyA)
	e.bumpAlias(999)
	s.mailboxCache.put(keyA, tokA, domain.Alias{ID: 10, AccountID: 2})
	if got, _ := s.cachedMailbox(keyA); got == nil {
		t.Fatal("unrelated alias mutation rejected valid cold fill for alias 10")
	}

	// Same-owner mutation while filling alias 11 MUST reject stale cold fill.
	keyB := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: 11}
	_, tokB := s.cachedMailbox(keyB)
	e.bumpAlias(11)
	s.mailboxCache.put(keyB, tokB, domain.Alias{ID: 11, AccountID: 2})
	if got, _ := s.cachedMailbox(keyB); got != nil {
		t.Fatal("same-alias mutation allowed stale cold fill")
	}

	// Shard byte budget evicts stale entries first and caps shard memory <= mailboxShardMaxBytes.
	largeBody := strings.Repeat("a", 512<<10)
	staleKey := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: 1001}
	_, staleTok := s.cachedMailbox(staleKey)
	s.mailboxCache.put(staleKey, staleTok, domain.Alias{ID: 1001, AccountID: 5, Address: largeBody})
	e.bumpAlias(1001) // now stale

	shard := s.mailboxCache.shard(staleKey)
	for i, added := int64(2000), 0; added < 5 && i < 20000; i++ {
		k := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: i}
		if s.mailboxCache.shard(k) != shard {
			continue
		}
		_, tok := s.cachedMailbox(k)
		s.mailboxCache.put(k, tok, domain.Alias{ID: i, AccountID: 6, Address: largeBody})
		added++
	}
	shard.mu.RLock()
	used := shard.bytes
	_, staleStillPresent := shard.entries[staleKey]
	shard.mu.RUnlock()
	if used > mailboxShardMaxBytes {
		t.Fatalf("shard bytes %d exceeded budget %d", used, mailboxShardMaxBytes)
	}
	if staleStillPresent {
		t.Fatal("expected stale entry to be evicted when shard reached budget")
	}
}

func TestApplyMailboxSyncScopedInvalidationNoGlobalBump(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	expectedVersion := now.Add(-time.Minute)
	conn := &archiveTestConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts a LEFT JOIN mail_receivers r"):
				return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
			case strings.Contains(q, "SELECT updated_at FROM accounts WHERE id ="):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
			case strings.Contains(q, "SELECT EXISTS(") && strings.Contains(q, "FROM aliases"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM aliases") && strings.Contains(q, "enabled = TRUE"):
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(11)}}}, nil
			case strings.Contains(q, "FROM imap_sync_states st"):
				return &stubRows{
					cols: []string{"uid_validity", "last_uid", "updated_at", "has_window"},
					data: [][]driver.Value{{int64(1), int64(5), timestamp(expectedVersion), false}},
				}, nil
			case strings.Contains(q, "FROM account_self_heal h"):
				return &stubRows{
					cols: []string{"account_id", "state", "c", "p", "np", "lp", "ec", "u", "pt", "ps", "em"},
					data: [][]driver.Value{{int64(7), "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(now), "", int64(0), "a@icloud.com"}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(1), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.Close()
	listenMailboxTestStore(s)
	e := s.mailboxCache.shared
	alias := domain.Alias{ID: 11, AccountID: 7, Address: "a@icloud.com", Enabled: true}
	emptyResult := domain.MailboxSyncResult{
		State: domain.IMAPSyncState{AccountID: 7, UIDValidity: 1, LastUID: 6, UpdatedAt: now},
	}
	if err := s.ApplyMailboxSync(context.Background(), 7, expectedVersion, []domain.Alias{alias}, emptyResult, now); err != nil {
		t.Fatalf("ApplyMailboxSync failed: %v", err)
	}
	if e.epoch.Load() != 0 {
		t.Fatalf("ApplyMailboxSync bumped global epoch=%d", e.epoch.Load())
	}
	if e.accountSlotEpoch[7].Load() == 0 {
		t.Fatal("ApplyMailboxSync did not bump account slot epoch")
	}
	if err := s.RecordMailboxSyncFailure(context.Background(), 7, expectedVersion, "imap timeout", now); err != nil {
		t.Fatalf("RecordMailboxSyncFailure failed: %v", err)
	}
	if e.epoch.Load() != 0 {
		t.Fatalf("RecordMailboxSyncFailure bumped global epoch=%d", e.epoch.Load())
	}
}

func TestSyncFastPathDisconnectedNoSpinAndExpiredSelfRespectsDrain(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	const selfID = "inst-self"

	var (
		mu           sync.Mutex
		prevHolder   = ""
		prevActive   = false
		prevRevoked  = false
		activeCount  = int64(1)
		selfAlive    = true
		hasDrain     = false
		selectCalls  = 0
		renewCalls   = 0
		releaseCalls = 0
	)
	conn := &archiveTestConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(q, "FROM credential_publish_fastpath_lease") && strings.Contains(q, "FOR UPDATE"):
				selectCalls++
				return &stubRows{
					cols: []string{"holder_id", "active", "revoked"},
					data: [][]driver.Value{{prevHolder, prevActive, prevRevoked}},
				}, nil
			case strings.Contains(q, "FROM runtime_instances") && strings.Contains(q, "credential_publish_drains"):
				return &stubRows{
					cols: []string{"cnt", "self_alive", "has_drain"},
					data: [][]driver.Value{{activeCount, selfAlive, hasDrain}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(q, "UPDATE credential_publish_fastpath_lease") && strings.Contains(q, "lease_until = clock_timestamp()"):
				renewCalls++
				prevHolder = selfID
				prevActive = true
				prevRevoked = false
				return driver.RowsAffected(1), nil
			case strings.Contains(q, "UPDATE credential_publish_fastpath_lease") && strings.Contains(q, "holder_id = ''"):
				releaseCalls++
				if prevHolder == selfID {
					prevHolder = ""
					prevActive = false
					prevRevoked = false
				}
				return driver.RowsAffected(1), nil
			default:
				return driver.RowsAffected(1), nil
			}
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.Close()
	s.runtimeInstanceID = selfID
	hub := listenMailboxTestStore(s)
	wake := make(chan struct{}, 4)

	// Case A: LISTEN disconnected and no PG lease held -> zero DB queries/writes, no wake spin.
	hub.ready.Store(false)
	s.fastPathHeldInPG.Store(false)
	s.syncFastPathOnce(context.Background(), wake)
	if selectCalls != 0 || renewCalls != 0 || releaseCalls != 0 {
		t.Fatalf("disconnected unheld touched DB: select=%d renew=%d release=%d", selectCalls, renewCalls, releaseCalls)
	}
	if len(wake) != 0 {
		t.Fatalf("disconnected unheld enqueued wake spin: %d", len(wake))
	}

	// Case B: LISTEN disconnected while PG lease was held -> release once, second call touches nothing.
	prevHolder = selfID
	prevActive = true
	s.fastPathHeldInPG.Store(true)
	s.syncFastPathOnce(context.Background(), wake)
	if selectCalls != 0 || renewCalls != 0 || releaseCalls != 1 {
		t.Fatalf("disconnected held should release once without renew: select=%d renew=%d release=%d", selectCalls, renewCalls, releaseCalls)
	}
	if s.fastPathHeldInPG.Load() {
		t.Fatal("fastPathHeldInPG must clear after disconnect release")
	}
	s.syncFastPathOnce(context.Background(), wake)
	if selectCalls != 0 || renewCalls != 0 || releaseCalls != 1 || len(wake) != 0 {
		t.Fatalf("second disconnected call must be a no-op: select=%d renew=%d release=%d wake=%d", selectCalls, renewCalls, releaseCalls, len(wake))
	}

	// Case C: Expired self-held lease MUST obey !hasDrain (cannot renew through active drain).
	hub.ready.Store(true)
	prevHolder = selfID
	prevActive = false
	prevRevoked = false
	hasDrain = true
	s.syncFastPathOnce(context.Background(), wake)
	if renewCalls != 0 {
		t.Fatalf("expired self-held lease bypassed active drain and renewed (%d times)", renewCalls)
	}
	if releaseCalls != 2 {
		t.Fatalf("expired self-held lease under drain should release PG row once, got releaseCalls=%d", releaseCalls)
	}
	if s.IsSingleRuntimeInstance() {
		t.Fatal("expired self-held lease under drain must keep local fast path off")
	}

	// Case D: Unexpired unrevoked self-held lease renews normally; revoked self-held lease drains & releases.
	prevHolder = selfID
	prevActive = true
	prevRevoked = false
	hasDrain = false
	s.syncFastPathOnce(context.Background(), wake)
	if renewCalls != 1 || !s.IsSingleRuntimeInstance() || !s.fastPathHeldInPG.Load() {
		t.Fatalf("valid self renew failed: renew=%d active=%v heldInPG=%v", renewCalls, s.IsSingleRuntimeInstance(), s.fastPathHeldInPG.Load())
	}

	prevRevoked = true
	s.syncFastPathOnce(context.Background(), wake)
	if renewCalls != 1 || releaseCalls != 3 || s.IsSingleRuntimeInstance() {
		t.Fatalf("revoked self lease must drain and release without renewing: renew=%d release=%d active=%v", renewCalls, releaseCalls, s.IsSingleRuntimeInstance())
	}
}

func mockAliasStubRow(aliasID, accountID int64, addr string, now time.Time) *stubRows {
	cols := make([]string, 29)
	for i := range cols {
		cols[i] = fmt.Sprintf("c%d", i)
	}
	ts := timestamp(now)
	return &stubRows{
		cols: cols,
		data: [][]driver.Value{{
			aliasID, accountID, "owner@icloud.com", addr, "lbl",
			nil, "",
			[]byte("old-hash"), "pfx", "static", "ct",
			[]byte("imap-hash"), "cid", []byte("rt-hash"),
			int64(1), int64(1), int64(1),
			true, "ok",
			"", nil, nil,
			ts, ts, nil, false,
			int64(1),
			"imap", int64(0),
		}},
	}
}

func TestActPoolLeaseTxErrorUnlocksLocalPublishScope(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 5, 0, 0, time.UTC)
	expiredAt := now.Add(-time.Minute)
	conn := &archiveTestConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_leases l JOIN pool_clients c"):
				return &stubRows{
					cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
					data: [][]driver.Value{{"lease-1", int64(42), "a42@icloud.com", "c1", "proj", "req-1", "leased", "exclusive", timestamp(now.Add(-2 * time.Minute)), timestamp(expiredAt), timestamp(now.Add(-2 * time.Minute))}},
				}, nil
			case strings.Contains(q, "SELECT account_id FROM aliases WHERE id="):
				return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(7)}}}, nil
			case strings.Contains(q, "SELECT enabled FROM accounts WHERE id="):
				return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "FROM aliases al"):
				return mockAliasStubRow(42, 7, "a42@icloud.com", now), nil
			case strings.Contains(q, "FROM pool_project_aliases WHERE alias_id="):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM credential_publish_leases"):
				// Trigger an error AFTER LockLocalPublishScopesForMutation succeeded.
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(1), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.Close()
	listenMailboxTestStore(s)
	if !s.localPublish.grantFastPathIfEpochMatches(s.mailboxCache.shared, &s.fastPathEpoch, s.fastPathEpoch.Load(), time.Now().Add(10*time.Second)) {
		t.Fatal("grant fast path failed")
	}

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer tx.Rollback()

	res, err := s.actPoolLeaseTx(context.Background(), tx, "lease-1", "c1", "expire", 0)
	var busyErr *PoolAliasPublishBusyError
	if !errors.As(err, &busyErr) {
		t.Fatalf("expected PoolAliasPublishBusyError, got %v", err)
	}
	if res.unlockLocalPublish != nil {
		t.Fatal("actPoolLeaseTx must clear unlockLocalPublish on error return")
	}
	// Rotating count must be released so local fast-path reads work immediately.
	rel, acq, draining := s.TryAcquireLocalPublishLease([]string{"alias:42", "client:c1"}, time.Now().Add(3*time.Second))
	if !acq || draining {
		t.Fatalf("rotating scope leaked after actPoolLeaseTx error: acquired=%v draining=%v", acq, draining)
	}
	rel()
}

func TestResolvePoolIntentReleasesLocalPublishScopeWithoutGlobalEpochBump(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 10, 0, 0, time.UTC)
	expiredAt := now.Add(-time.Minute)
	conn := &archiveTestConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_intents"):
				return &stubRows{
					cols: []string{"id", "client_id", "lease_id", "service", "address", "options_json", "status", "otp_code", "message_summary", "auto_released", "created_at", "expires_at"},
					data: [][]driver.Value{{"intent-1", "c1", "lease-1", "svc", "a42@icloud.com", "{}", "waiting", "", "", false, timestamp(now.Add(-2 * time.Minute)), timestamp(expiredAt)}},
				}, nil
			case strings.Contains(q, "FROM pool_clients c LEFT JOIN pool_leases l"):
				return &stubRows{
					cols: []string{"enabled", "expires_at", "alias_id"},
					data: [][]driver.Value{{true, int64(0), int64(42)}},
				}, nil
			case strings.Contains(q, "FROM pool_leases l JOIN pool_clients c"):
				return &stubRows{
					cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
					data: [][]driver.Value{{"lease-1", int64(42), "a42@icloud.com", "c1", "proj", "req-1", "leased", "exclusive", timestamp(now.Add(-2 * time.Minute)), timestamp(expiredAt), timestamp(now.Add(-2 * time.Minute))}},
				}, nil
			case strings.Contains(q, "SELECT enabled,expires_at FROM pool_clients"):
				return &stubRows{
					cols: []string{"enabled", "expires_at"},
					data: [][]driver.Value{{true, int64(0)}},
				}, nil
			case strings.Contains(q, "SELECT account_id FROM aliases WHERE id="):
				return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(7)}}}, nil
			case strings.Contains(q, "SELECT enabled FROM accounts WHERE id="):
				return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "FROM aliases al"):
				return mockAliasStubRow(42, 7, "a42@icloud.com", now), nil
			case strings.Contains(q, "FROM pool_project_aliases WHERE alias_id="):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM credential_publish_leases"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM pool_consumed_addresses"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "to_regclass"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(1), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.Close()
	s.credentialFactory = func(aliasID int64, version int64) (domain.AliasCredentialMaterial, error) {
		hash32 := func(b byte) []byte {
			out := make([]byte, 32)
			for i := range out {
				out[i] = b
			}
			return out
		}
		return domain.AliasCredentialMaterial{
			Ciphertext:       "new-ct",
			APIKeyHash:       hash32(0x11),
			APIKeyPrefix:     "icm_12345678",
			IMAPPasswordHash: hash32(0x22),
			OAuthClientID:    "new-cid",
			RefreshTokenHash: hash32(0x33),
			Version:          version,
		}, nil
	}
	listenMailboxTestStore(s)
	e := s.mailboxCache.shared
	if !s.localPublish.grantFastPathIfEpochMatches(e, &s.fastPathEpoch, s.fastPathEpoch.Load(), time.Now().Add(10*time.Second)) {
		t.Fatal("grant fast path failed")
	}

	intent, err := s.ResolvePoolIntent(context.Background(), "c1", "intent-1")
	if err != nil {
		t.Fatalf("ResolvePoolIntent failed: %v", err)
	}
	if intent.Status != "expired" {
		t.Fatalf("expected status=expired, got %q", intent.Status)
	}
	// Rotating count must be released after ResolvePoolIntent returns.
	rel, acq, draining := s.TryAcquireLocalPublishLease([]string{"alias:42", "client:c1"}, time.Now().Add(3*time.Second))
	if !acq || draining {
		t.Fatalf("rotating scope leaked after ResolvePoolIntent: acquired=%v draining=%v", acq, draining)
	}
	rel()
	// Scoped invalidation must NOT bump global epoch, only affected alias/account/lease slots.
	if e.epoch.Load() != 0 {
		t.Fatalf("ResolvePoolIntent bumped global epoch=%d", e.epoch.Load())
	}
	if e.aliasSlotEpoch[42].Load() == 0 {
		t.Fatal("ResolvePoolIntent did not invalidate rotated alias slot")
	}
}

func TestParseMailboxEpochPayloadColonSchemaAndV2Protocol(t *testing.T) {
	tests := []struct {
		name       string
		payload    string
		wantKind   string
		wantSchema string
		wantData   string
		wantOK     bool
	}{
		{
			name:       "v2_global_colon_schema",
			payload:    "g:8:tenant:a",
			wantKind:   "g",
			wantSchema: "tenant:a",
			wantData:   "",
			wantOK:     true,
		},
		{
			name:       "v2_scoped_colon_schema",
			payload:    "m:8:tenant:a:101,102",
			wantKind:   "m",
			wantSchema: "tenant:a",
			wantData:   "101,102",
			wantOK:     true,
		},
		{
			name:       "v2_key_slot_colon_schema",
			payload:    "k:11:org:eu:west:12,34|56",
			wantKind:   "k",
			wantSchema: "org:eu:west",
			wantData:   "12,34|56",
			wantOK:     true,
		},
		{
			name:       "v2_fastpath_colon_schema",
			payload:    "fp:8:tenant:a:holder-1:1",
			wantKind:   "fp",
			wantSchema: "tenant:a",
			wantData:   "holder-1:1",
			wantOK:     true,
		},
		{
			name:       "legacy_bare_schema",
			payload:    "public",
			wantKind:   "g",
			wantSchema: "public",
			wantData:   "",
			wantOK:     true,
		},
		{
			name:       "legacy_bare_colon_schema",
			payload:    "tenant:a",
			wantKind:   "g",
			wantSchema: "tenant:a",
			wantData:   "",
			wantOK:     true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kind, schema, data, ok := parseMailboxEpochPayload(tc.payload)
			if ok != tc.wantOK || kind != tc.wantKind || schema != tc.wantSchema || data != tc.wantData {
				t.Fatalf("parseMailboxEpochPayload(%q) = (%q,%q,%q,%v), want (%q,%q,%q,%v)",
					tc.payload, kind, schema, data, ok, tc.wantKind, tc.wantSchema, tc.wantData, tc.wantOK)
			}
		})
	}

	// Verify bumpSchema routes colon-containing schema notifications to the exact subscriber
	// and increments aliasCountEpoch on scoped alias/account updates without bumping global epoch.
	targetEpoch := &sharedMailboxEpoch{}
	otherEpoch := &sharedMailboxEpoch{}
	hub := &mailboxNotifyHub{
		schemas: map[string][]*sharedMailboxEpoch{
			"tenant:a": {targetEpoch},
			"tenant":   {otherEpoch},
		},
	}
	hub.bumpSchema("k:8:tenant:a:513|42")
	if targetEpoch.epoch.Load() != 0 {
		t.Fatalf("scoped v2 notification unexpectedly bumped global epoch: %d", targetEpoch.epoch.Load())
	}
	if targetEpoch.aliasSlotEpoch[42].Load() != 1 || targetEpoch.keySlotEpoch[513].Load() != 1 || targetEpoch.aliasCountEpoch.Load() != 1 {
		t.Fatalf("target colon schema did not apply scoped invalidation: alias=%d key=%d count=%d",
			targetEpoch.aliasSlotEpoch[42].Load(), targetEpoch.keySlotEpoch[513].Load(), targetEpoch.aliasCountEpoch.Load())
	}
	if otherEpoch.aliasSlotEpoch[42].Load() != 0 || otherEpoch.aliasCountEpoch.Load() != 0 {
		t.Fatalf("unrelated schema 'tenant' was wrongly invalidated by 'tenant:a'")
	}
}

func TestSharedMailboxEpochRefCountCleanup(t *testing.T) {
	key := sharedMailboxEpochKey{host: "test-refcount", database: "db1", schema: "s1", port: 5432}
	e1, rel1 := acquireSharedMailboxEpoch(key)
	e2, rel2 := acquireSharedMailboxEpoch(key)
	if e1 != e2 {
		t.Fatal("expected identical sharedMailboxEpoch for same key")
	}
	rel1()
	rel1() // idempotent
	sharedMailboxEpochsMu.Lock()
	refAfterFirst := sharedMailboxEpochs[key]
	sharedMailboxEpochsMu.Unlock()
	if refAfterFirst == nil || refAfterFirst.refs != 1 {
		t.Fatalf("expected ref count 1 after first release, got %+v", refAfterFirst)
	}
	rel2()
	sharedMailboxEpochsMu.Lock()
	_, stillPresent := sharedMailboxEpochs[key]
	sharedMailboxEpochsMu.Unlock()
	if stillPresent {
		t.Fatal("expected sharedMailboxEpochs entry to be deleted after final release")
	}
}

func TestPoolMembersTriggerFunctionsUseTableSchema(t *testing.T) {
	if !strings.Contains(poolMembersSyncAccountIDSQL, "TG_TABLE_SCHEMA") || !strings.Contains(poolMembersSyncAccountIDSQL, "%I.aliases") {
		t.Fatalf("poolMembersSyncAccountIDSQL must qualify aliases with TG_TABLE_SCHEMA: %s", poolMembersSyncAccountIDSQL)
	}
	if !strings.Contains(aliasesCascadePoolMembersAccountIDSQL, "TG_TABLE_SCHEMA") || !strings.Contains(aliasesCascadePoolMembersAccountIDSQL, "%I.pool_members") {
		t.Fatalf("aliasesCascadePoolMembersAccountIDSQL must qualify pool_members with TG_TABLE_SCHEMA: %s", aliasesCascadePoolMembersAccountIDSQL)
	}
}

func TestPublicationGenerationCachedSeparatesEpochs(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	conn := &archiveTestConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(query, "credential_publication_generation") {
				return nil, fmt.Errorf("unexpected query: %s", query)
			}
			n := calls.Add(1)
			if n == 1 {
				close(started)
				<-release
			}
			return &stubRows{cols: []string{"revision"}, data: [][]driver.Value{{int64(n)}}}, nil
		},
	}
	s := newArchiveTestStore(conn, time.Now().UTC())
	defer s.Close()
	listenMailboxTestStore(s)

	type revResult struct {
		rev int64
		err error
	}
	firstRes := make(chan revResult, 1)
	go func() {
		rev, err := s.PublicationGenerationCached(context.Background())
		firstRes <- revResult{rev: rev, err: err}
	}()
	<-started
	// Advance epoch while flight 1 is still executing; a new caller must NOT join flight 1.
	s.mailboxCache.shared.bumpGlobal()
	rev2, err := s.PublicationGenerationCached(context.Background())
	if err != nil {
		t.Fatalf("second PublicationGenerationCached failed: %v", err)
	}
	if rev2 != 2 {
		t.Fatalf("expected post-epoch caller to read fresh revision=2, got %d", rev2)
	}
	close(release)
	res1 := <-firstRes
	if res1.err != nil {
		t.Fatalf("first PublicationGenerationCached failed: %v", res1.err)
	}
	if res1.rev != 1 {
		t.Fatalf("expected initial caller revision=1, got %d", res1.rev)
	}
}

func TestClaimPoolRejectsRotatedTokenHashInTx(t *testing.T) {
	conn := &archiveTestConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(query, "FROM pool_clients WHERE id=$1 FOR SHARE") {
				return &stubRows{
					cols: []string{"enabled", "expires_at", "project", "mode", "token_hash"},
					data: [][]driver.Value{{true, int64(0), "proj-a", "exclusive", "new-hash-after-rotation"}},
				}, nil
			}
			return nil, fmt.Errorf("unexpected query: %s", query)
		},
	}
	s := newArchiveTestStore(conn, time.Now().UTC())
	defer s.Close()
	listenMailboxTestStore(s)
	e := s.mailboxCache.shared

	before := e.poolClientSlotEpoch[poolSlot("client-rot")&4095].Load()
	_, err := s.ClaimPool(context.Background(), "client-rot", PoolClaim{
		RequestID:  "req-rotate-001",
		Count:      1,
		TTLSeconds: 600,
		TokenHash:  "stale-hash-before-rotation",
	})
	if !errors.Is(err, ErrPoolClientUnauthorized) {
		t.Fatalf("expected ErrPoolClientUnauthorized, got %v", err)
	}
	if after := e.poolClientSlotEpoch[poolSlot("client-rot")&4095].Load(); after <= before {
		t.Fatalf("expected stale pool client cache slot to be invalidated on token_hash mismatch")
	}
}
