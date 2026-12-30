package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

var ErrPacingMode = errors.New("invalid account pacing mode")

// RecordAccountPacingThrottle also records unavailable (503) responses that do
// not activate Apple's explicit creation cooldown policy.
func (s *Store) RecordAccountPacingThrottle(ctx context.Context, id int64, at time.Time) error {
	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, id); err != nil {
		return err
	}
	if err = s.recordPacingEventTx(ctx, tx, id, "throttle", at); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrateAccountPacing(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS account_pacing_state (
		 account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		 mode TEXT NOT NULL DEFAULT 'auto' CHECK (mode IN ('auto','pinned_cautious')),
		 window_started_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS account_pacing_events (
		 account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		 kind TEXT NOT NULL CHECK (kind IN ('throttle','challenge','sync_success','sync_failure')),
		 observed_at BIGINT NOT NULL, event_count BIGINT NOT NULL DEFAULT 1,
		 PRIMARY KEY (account_id, kind, observed_at))`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return err
		}
	}
	return nil
}

// Events share the source transaction, excluding stale or failed publications.
// No credentials or upstream error strings are retained.
func (s *Store) recordPacingEventTx(ctx context.Context, tx *sql.Tx, id int64, kind string, at time.Time) error {
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM account_pacing_events WHERE account_id=? AND observed_at<?`, id, timestamp(at.Add(-7*24*time.Hour))); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `INSERT INTO account_pacing_events(account_id,kind,observed_at,event_count)
	 VALUES(?,?,?,1) ON CONFLICT(account_id,kind,observed_at) DO UPDATE SET event_count=account_pacing_events.event_count+1`, id, kind, timestamp(at))
	return err
}

// Preferences never clear attempt ledgers, cooldowns or creation opt-in.
func (s *Store) SetAccountPacing(ctx context.Context, id int64, mode string, now time.Time, audit domain.AuditLog) error {
	if mode != "auto" && mode != "pinned_cautious" && mode != "reset_window" {
		return ErrPacingMode
	}
	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, id); err != nil {
		return err
	}
	reset := int64(0)
	if mode == "reset_window" {
		reset, mode = timestamp(now), "auto"
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO account_pacing_state(account_id,mode,window_started_at,updated_at)
	 VALUES(?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET mode=excluded.mode,
	 window_started_at=CASE WHEN excluded.window_started_at>0 THEN excluded.window_started_at ELSE account_pacing_state.window_started_at END,
	 updated_at=excluded.updated_at`, id, mode, reset, timestamp(now))
	if err != nil {
		return err
	}
	if audit.Action != "" {
		if _, err = s.createAuditLogTx(ctx, tx, audit); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListAccountPacing(ctx context.Context, now time.Time) ([]domain.AccountPacing, error) {
	return s.listAccountPacing(ctx, 0, now)
}

func (s *Store) GetAccountPacing(ctx context.Context, id int64, now time.Time) (domain.AccountPacing, error) {
	if id < 1 {
		return domain.AccountPacing{}, ErrNotFound
	}
	items, err := s.listAccountPacing(ctx, id, now)
	if err != nil {
		return domain.AccountPacing{}, err
	}
	if len(items) == 0 {
		return domain.AccountPacing{}, ErrNotFound
	}
	return items[0], nil
}

// Both windows are grouped in one query, including accounts without history.
// Challenge publication uses milliseconds, pacing uses nanoseconds. Older
// publications read the clock twice. Require a unique match in both directions
// within that millisecond or the next, otherwise keep the observation.
func buildAccountPacingQuery(id int64, now time.Time) (string, []any) {
	week, day, end := timestamp(now.Add(-7*24*time.Hour)), timestamp(now.Add(-24*time.Hour)), timestamp(now)
	ms := deviceFirstMillis(now)
	var challengeFilter, accountFilter, resultFilter string
	args := []any{week, end}
	if id > 0 {
		challengeFilter, accountFilter, resultFilter = " AND e.account_id = ?", " AND account_id = ?", " WHERE a.id = ?"
		args = append(args, id)
	}
	args = append(args, ms, ms, ms)
	for range 2 { // creation and pacing observations
		args = append(args, week, end)
		if id > 0 {
			args = append(args, id)
		}
	}
	args = append(args, day, day, day, day, day)
	if id > 0 {
		args = append(args, id)
	}
	return `WITH challenge_matches AS (
	 SELECT e.observed_at,c.account_id,c.device_generation,c.owner_epoch,c.initiator_admin_id,
	        c.purpose,c.channel,c.status,c.created_at,c.resolved_at,c.expires_at,
	        COUNT(*) OVER (PARTITION BY c.challenge_id) AS events_for_challenge,
	        COUNT(*) OVER (PARTITION BY e.account_id,e.observed_at) AS challenges_for_event
	 FROM account_pacing_events e JOIN auth_challenges c ON c.account_id=e.account_id
	   AND c.created_at BETWEEN e.observed_at/1000000-1 AND e.observed_at/1000000
	 WHERE e.kind='challenge' AND e.event_count=1 AND e.observed_at>? AND e.observed_at<=?` + challengeFilter + `
	), completed_renewals AS (
	 SELECT account_id,observed_at FROM challenge_matches c
	 WHERE events_for_challenge=1 AND challenges_for_event=1 AND (
	    initiator_admin_id<>0
	    OR channel='aps'
	    OR purpose IN ('aps_approval','family_member_add','device_onboard','store_login')
	    OR (initiator_admin_id=0 AND purpose IN ('account_web','icloud_web') AND channel='device'
	        AND ((status IN ('consumed','failed','expired') AND resolved_at IS NOT NULL AND resolved_at<=?)
	          OR (status IN ('pending','expired') AND expires_at<=?)))
	    OR (initiator_admin_id=0 AND EXISTS (
	        SELECT 1 FROM auth_challenges w WHERE w.account_id=c.account_id
	         AND w.purpose=c.purpose AND w.status='consumed'
	         AND w.resolved_at IS NOT NULL AND w.resolved_at>=c.created_at AND w.resolved_at<=?))
	 )
	), observations AS (
	 SELECT account_id,'creation' AS kind,created_at AS observed_at,1 AS event_count FROM apple_alias_creation_events
	 WHERE created_at>? AND created_at<=?` + accountFilter + `
	 UNION ALL SELECT account_id,kind,observed_at,event_count FROM account_pacing_events p
	 WHERE observed_at>? AND observed_at<=?` + accountFilter + `
	   AND (kind<>'challenge' OR NOT EXISTS (SELECT 1 FROM completed_renewals r
	     WHERE r.account_id=p.account_id AND r.observed_at=p.observed_at))
	), counts AS (
	 SELECT e.account_id,
	 SUM(CASE WHEN kind='creation' AND observed_at>? THEN event_count ELSE 0 END) AS creations_day,
	 SUM(CASE WHEN kind='creation' THEN event_count ELSE 0 END) AS creations_week,
	 SUM(CASE WHEN kind='throttle' AND observed_at>? THEN event_count ELSE 0 END) AS throttles_day,
	 SUM(CASE WHEN kind='throttle' THEN event_count ELSE 0 END) AS throttles_week,
	 SUM(CASE WHEN kind='challenge' AND observed_at>? THEN event_count ELSE 0 END) AS challenges_day,
	 SUM(CASE WHEN kind='challenge' THEN event_count ELSE 0 END) AS challenges_week,
	 SUM(CASE WHEN kind='sync_success' AND observed_at>? THEN event_count ELSE 0 END) AS sync_ok_day,
	 SUM(CASE WHEN kind='sync_success' THEN event_count ELSE 0 END) AS sync_ok_week,
	 SUM(CASE WHEN kind='sync_failure' AND observed_at>? THEN event_count ELSE 0 END) AS sync_fail_day,
	 SUM(CASE WHEN kind='sync_failure' THEN event_count ELSE 0 END) AS sync_fail_week
	 FROM observations e LEFT JOIN account_pacing_state p ON p.account_id=e.account_id
	 WHERE e.observed_at>COALESCE(p.window_started_at,0) GROUP BY e.account_id
	)
	 SELECT a.id,a.email,COALESCE(p.mode,'auto'),COALESCE(p.window_started_at,0),COALESCE(d.until_at,0),
	 COALESCE(c.creations_day,0),COALESCE(c.creations_week,0),COALESCE(c.throttles_day,0),COALESCE(c.throttles_week,0),
	 COALESCE(c.challenges_day,0),COALESCE(c.challenges_week,0),COALESCE(c.sync_ok_day,0),COALESCE(c.sync_ok_week,0),COALESCE(c.sync_fail_day,0),COALESCE(c.sync_fail_week,0)
	 FROM accounts a LEFT JOIN account_pacing_state p ON p.account_id=a.id
	 LEFT JOIN counts c ON c.account_id=a.id LEFT JOIN apple_creation_cooldowns d ON d.account_id=a.id
	` + resultFilter + ` ORDER BY a.id`, args
}

func (s *Store) listAccountPacing(ctx context.Context, id int64, now time.Time) ([]domain.AccountPacing, error) {
	query, args := buildAccountPacingQuery(id, now)
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanAccountPacingRows(rows, now)
}

func scanAccountPacingRows(rows *sql.Rows, now time.Time) ([]domain.AccountPacing, error) {
	defer rows.Close()
	items := make([]domain.AccountPacing, 0)
	for rows.Next() {
		var p domain.AccountPacing
		var reset, cooldown int64
		if err := rows.Scan(&p.AccountID, &p.AccountEmail, &p.Mode, &reset, &cooldown,
			&p.Last24h.SuccessCount, &p.Last7d.SuccessCount, &p.Last24h.ThrottleCount, &p.Last7d.ThrottleCount,
			&p.Last24h.ChallengeCount, &p.Last7d.ChallengeCount, &p.Last24h.SyncSuccessCount, &p.Last7d.SyncSuccessCount, &p.Last24h.SyncFailureCount, &p.Last7d.SyncFailureCount); err != nil {
			return nil, err
		}
		if reset > 0 {
			at := timeFromTimestamp(reset)
			p.WindowStartedAt = &at
		}
		if cooldown > 0 {
			at := timeFromTimestamp(cooldown)
			p.CooldownUntil = &at
		}
		items = append(items, domain.EvaluatePacing(p, now))
	}
	return items, rows.Err()
}

// AccountPacingInterval is optional on scheduler repositories.
func (s *Store) AccountPacingInterval(ctx context.Context, id int64, base time.Duration, now time.Time) (time.Duration, *time.Time, error) {
	p, err := s.GetAccountPacing(ctx, id, now)
	if err != nil {
		return 0, nil, err
	}
	return domain.PacingInterval(base, s.policyPacingMultiplier(ctx, p, now)), p.CooldownUntil, nil
}

func isSingleThrottleWaiverCandidate(p domain.AccountPacing, now time.Time) bool {
	return p.Mode == "auto" && p.PacingTier == "cautious" && p.ReasonCode == "apple_throttle" &&
		p.Last24h.ThrottleCount == 1 && p.Last24h.ChallengeCount == 0 && p.HealthScore >= 70 &&
		(p.CooldownUntil == nil || !p.CooldownUntil.After(now))
}

func (s *Store) shouldWaiveSingleThrottleSlowdown(ctx context.Context, p domain.AccountPacing, now time.Time) bool {
	if !isSingleThrottleWaiverCandidate(p, now) {
		return false
	}
	policy, ok := s.configuredCandidatePolicy(p.AccountID)
	if !ok || policy.HourlyLimit() <= domain.AppleCreationHourlyLimit {
		return false
	}
	// Recent throttling already selected the conservative budget; keep that observation window intact.
	allowed, err := s.checkCreationMaturity(ctx, s.queryRowContext, p.AccountID, now)
	return err == nil && allowed
}

func (s *Store) policyPacingMultiplier(ctx context.Context, p domain.AccountPacing, now time.Time) float64 {
	if s.shouldWaiveSingleThrottleSlowdown(ctx, p, now) {
		return 1
	}
	return domain.EffectivePacingMultiplier(p)
}

func applyPolicyPacingProjection(p domain.AccountPacing, policy domain.CreationCadencePolicy, waiveSingleThrottle bool) domain.AccountPacing {
	mult := domain.EffectivePacingMultiplier(p)
	if waiveSingleThrottle {
		mult = 1
		p.IntervalMultiplier = 1
	}
	base := time.Hour / time.Duration(policy.HourlyLimit())
	p.RecommendedIntervalSeconds = int(math.Ceil(max(float64(policy.EffectiveMinInterval()), float64(base)*mult) / float64(time.Second)))
	return p
}

// EnrichAccountPacingForPolicy reuses the evaluated pacing row rather than reloading its event history.
func (s *Store) EnrichAccountPacingForPolicy(ctx context.Context, p domain.AccountPacing, now time.Time) domain.AccountPacing {
	candidate, ok := s.configuredCandidatePolicy(p.AccountID)
	if !ok {
		return p
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}
	policy := domain.DefaultCreationCadencePolicy()
	if isNormalCreationPacing(p) {
		if allowed, err := s.checkCreationCanaryGuards(ctx, s.queryRowContext, p.AccountID, now); err == nil && allowed {
			policy = candidate
		}
	}
	return applyPolicyPacingProjection(p, policy, s.shouldWaiveSingleThrottleSlowdown(ctx, p, now))
}

// EnrichAccountPacingBatch projects effective creation policy intervals for a
// slice of pacing rows in O(1) batched SQL queries (avoiding per-account N+1).
func (s *Store) EnrichAccountPacingBatch(ctx context.Context, rows []domain.AccountPacing, now time.Time) []domain.AccountPacing {
	if len(rows) == 0 {
		return rows
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}
	out := make([]domain.AccountPacing, len(rows))
	copy(out, rows)

	candidates := make(map[int64]domain.CreationCadencePolicy, len(out))
	needMaturityIDs := make([]int64, 0, len(out))
	seenMaturity := make(map[int64]struct{}, len(out))
	for _, row := range out {
		candidate, ok := s.configuredCandidatePolicy(row.AccountID)
		if !ok {
			continue
		}
		candidates[row.AccountID] = candidate
		if isNormalCreationPacing(row) || (candidate.HourlyLimit() > domain.AppleCreationHourlyLimit && isSingleThrottleWaiverCandidate(row, now)) {
			if _, dup := seenMaturity[row.AccountID]; !dup {
				seenMaturity[row.AccountID] = struct{}{}
				needMaturityIDs = append(needMaturityIDs, row.AccountID)
			}
		}
	}
	if len(candidates) == 0 {
		return out
	}

	mature := s.batchCheckCreationMaturity(ctx, needMaturityIDs, now)
	needCooldownIDs := make([]int64, 0, len(mature))
	seenCooldown := make(map[int64]struct{}, len(mature))
	for _, row := range out {
		if isNormalCreationPacing(row) && mature[row.AccountID] {
			if _, dup := seenCooldown[row.AccountID]; !dup {
				seenCooldown[row.AccountID] = struct{}{}
				needCooldownIDs = append(needCooldownIDs, row.AccountID)
			}
		}
	}
	cooldownBlocked := s.batchCheckCreationCooldownBlocked(ctx, needCooldownIDs, now)

	def := domain.DefaultCreationCadencePolicy()
	for i, row := range out {
		candidate, ok := candidates[row.AccountID]
		if !ok {
			continue
		}
		policy := def
		if isNormalCreationPacing(row) && mature[row.AccountID] && !cooldownBlocked[row.AccountID] {
			policy = candidate
		}
		waive := candidate.HourlyLimit() > domain.AppleCreationHourlyLimit &&
			isSingleThrottleWaiverCandidate(row, now) && mature[row.AccountID]
		out[i] = applyPolicyPacingProjection(row, policy, waive)
	}
	return out
}

func (s *Store) batchCheckCreationMaturity(ctx context.Context, ids []int64, now time.Time) map[int64]bool {
	eligible := make(map[int64]bool, len(ids))
	if len(ids) == 0 {
		return eligible
	}
	acctRows, err := s.queryContext(ctx,
		`SELECT a.id, a.enabled, a.created_at, COALESCE(we.exempt, FALSE) FROM accounts a LEFT JOIN account_warmup_exemptions we ON we.account_id = a.id WHERE a.id = ANY($1::bigint[])`,
		ids,
	)
	if err != nil {
		return map[int64]bool{}
	}
	for acctRows.Next() {
		var id, createdAtNS int64
		var enabled, warmupExempt bool
		if scanErr := acctRows.Scan(&id, &enabled, &createdAtNS, &warmupExempt); scanErr != nil {
			_ = acctRows.Close()
			return map[int64]bool{}
		}
		if enabled && createdAtNS > 0 && (now.Sub(timeFromTimestamp(createdAtNS)) >= domain.MinCanaryAccountAge || warmupExempt) {
			eligible[id] = true
		}
	}
	if err := acctRows.Err(); err != nil {
		_ = acctRows.Close()
		return map[int64]bool{}
	}
	_ = acctRows.Close()
	if len(eligible) == 0 {
		return eligible
	}

	riskRows, err := s.queryContext(ctx, `SELECT account_id, state, frozen_until, auto_disabled FROM account_risk_states WHERE account_id = ANY($1::bigint[])`, ids)
	if err != nil {
		return map[int64]bool{}
	}
	for riskRows.Next() {
		var id int64
		var riskState string
		var frozenUntil sql.NullTime
		var autoDisabled bool
		if scanErr := riskRows.Scan(&id, &riskState, &frozenUntil, &autoDisabled); scanErr != nil {
			_ = riskRows.Close()
			return map[int64]bool{}
		}
		state := strings.TrimSpace(riskState)
		if (state != domain.RiskStateHealthy && state != "normal") || autoDisabled || (frozenUntil.Valid && frozenUntil.Time.UTC().After(now)) {
			delete(eligible, id)
		}
	}
	if err := riskRows.Err(); err != nil {
		_ = riskRows.Close()
		return map[int64]bool{}
	}
	_ = riskRows.Close()
	if len(eligible) == 0 {
		return eligible
	}

	healRows, err := s.queryContext(ctx, `SELECT account_id, state FROM account_self_heal WHERE account_id = ANY($1::bigint[])`, ids)
	if err != nil {
		return map[int64]bool{}
	}
	for healRows.Next() {
		var id int64
		var healState string
		if scanErr := healRows.Scan(&id, &healState); scanErr != nil {
			_ = healRows.Close()
			return map[int64]bool{}
		}
		if strings.TrimSpace(healState) != "healthy" {
			delete(eligible, id)
		}
	}
	if err := healRows.Err(); err != nil {
		_ = healRows.Close()
		return map[int64]bool{}
	}
	_ = healRows.Close()
	return eligible
}

func (s *Store) batchCheckCreationCooldownBlocked(ctx context.Context, ids []int64, now time.Time) map[int64]bool {
	blocked := make(map[int64]bool)
	if len(ids) == 0 {
		return blocked
	}
	failAll := func() map[int64]bool {
		all := make(map[int64]bool, len(ids))
		for _, id := range ids {
			all[id] = true
		}
		return all
	}
	nowNS := timestamp(now)
	dayAgoNS := timestamp(now.Add(-appleCreationDayWindow))
	rows, err := s.queryContext(ctx,
		`SELECT account_id FROM apple_creation_cooldowns WHERE account_id = ANY($1::bigint[]) AND (until_at > $2 OR last_throttled_at > $3 OR last_observed_at > $3 OR (last_throttled_at = 0 AND last_observed_at = 0 AND until_at > $3))
		 UNION
		 SELECT account_id FROM apple_creation_channel_cooldowns WHERE account_id = ANY($1::bigint[]) AND (until_at > $2 OR last_throttled_at > $3 OR last_observed_at > $3 OR (last_throttled_at = 0 AND last_observed_at = 0 AND until_at > $3))`,
		ids, nowNS, dayAgoNS,
	)
	if err != nil {
		return failAll()
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return failAll()
		}
		blocked[id] = true
	}
	if err := rows.Err(); err != nil {
		return failAll()
	}
	return blocked
}
