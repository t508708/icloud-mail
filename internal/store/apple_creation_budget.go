package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"icloud-api/internal/domain"
)

const (
	AppleCreationHourlyLimit = domain.AppleCreationHourlyLimit
	AppleCreationDailyLimit  = domain.AppleCreationDailyLimit
	AppleCreationMinInterval = domain.AppleCreationMinInterval

	appleCreationHourWindow          = time.Hour
	appleCreationDayWindow           = 24 * time.Hour
	appleCreationThrottleDedupWindow = 5 * time.Minute
)

const appleCreationBudgetDiagnosticCode = "APPLE_CREATION_BUDGET_WAIT"

// AppleCreationBudgetError reports the earliest time at which a shared Apple
// alias-creation budget may be claimed again.
type AppleCreationBudgetError struct {
	Until time.Time
	Now   time.Time
}

func (e *AppleCreationBudgetError) Error() string { return appleCreationBudgetDiagnosticCode }

func (e *AppleCreationBudgetError) DiagnosticCode() string {
	return appleCreationBudgetDiagnosticCode
}

func (e *AppleCreationBudgetError) RetryDelay() time.Duration {
	if e == nil {
		return time.Second
	}
	delay := e.Until.Sub(e.Now)
	if delay < time.Second {
		return time.Second
	}
	return delay
}

func (s *Store) migrateAppleCreationBudget(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS apple_creation_probe_attempts (
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			attempted_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, attempted_at))`,
		`CREATE TABLE IF NOT EXISTS apple_creation_attempts (
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			attempted_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, attempted_at))`,
		`CREATE TABLE IF NOT EXISTS apple_creation_cooldowns (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			until_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS apple_creation_budget_migrations (
			version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)`,
	} {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("migrate Apple creation budget: %w", err)
		}
	}
	// Seed once: later successes already have an attempt recorded at a different
	// timestamp, so reseeding after a restart would double-charge that activity.
	marker, err := s.txExecContext(ctx, tx, `INSERT INTO apple_creation_budget_migrations(version, applied_at)
		VALUES (1, ?) ON CONFLICT(version) DO NOTHING`, timestamp(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("mark Apple creation budget migration: %w", err)
	}
	inserted, err := marker.RowsAffected()
	if err != nil {
		return err
	}
	if inserted == 0 {
		return nil
	}
	_, err = s.txExecContext(ctx, tx, `
		INSERT INTO apple_creation_attempts(account_id, attempted_at)
		SELECT DISTINCT account_id, created_at
		FROM apple_alias_creation_events
		WHERE created_at > ?
		ON CONFLICT (account_id, attempted_at) DO NOTHING`, timestamp(time.Now().UTC().Add(-appleCreationDayWindow)))
	if err != nil {
		return fmt.Errorf("seed Apple creation budget: %w", err)
	}
	return nil
}

// ClaimAppleCreationAttempt atomically checks and consumes one account's
// shared Apple alias-creation budget. Failed upstream attempts remain charged.
func (s *Store) ClaimAppleCreationAttempt(ctx context.Context, accountID int64, now time.Time) error {
	return s.claimAppleCreationAttempt(ctx, accountID, now, false, false)
}

// ClaimScheduledAppleCreationAttempt atomically checks that the account is
// enabled and not self-heal isolated under the account row lock before
// consuming one background alias-creation budget slot.
func (s *Store) ClaimScheduledAppleCreationAttempt(ctx context.Context, accountID int64, now time.Time) error {
	return s.claimAppleCreationAttempt(ctx, accountID, now, false, true)
}

// Manual probes have their own attempt ledger and do not consume, clear or
// extend the background creation budget and Apple cooldown.
func (s *Store) ClaimAppleCreationProbe(ctx context.Context, accountID int64, now time.Time) error {
	return s.claimAppleCreationAttempt(ctx, accountID, now, true, false)
}

func (s *Store) beginAppleCreationBudgetTx(ctx context.Context) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (s *Store) claimAppleCreationAttempt(ctx context.Context, accountID int64, now time.Time, probe, requireHealthySelfHeal bool) error {
	if accountID < 1 || now.IsZero() {
		return errors.New("claim Apple creation attempt: account ID and time are required")
	}
	now = now.UTC()
	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return fmt.Errorf("begin Apple creation budget claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return fmt.Errorf("lock account for Apple creation budget: %w", err)
	}
	var enabled bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT enabled FROM accounts WHERE id = ?`, accountID).Scan(&enabled); err != nil {
		return fmt.Errorf("read account for Apple creation budget: %w", err)
	}
	if !enabled {
		return ErrAccountDisabled
	}
	if requireHealthySelfHeal {
		var selfHealState string
		err := s.txQueryRowContext(ctx, tx, `SELECT state FROM account_self_heal WHERE account_id = ?`, accountID).Scan(&selfHealState)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("read account self-heal state for Apple creation budget: %w", err)
		}
		switch selfHealState {
		case "quarantined", "probing", "manual_required":
			return ErrSelfHealIsolated
		}
	}
	policy := domain.DefaultCreationCadencePolicy()
	if !probe {
		resolved, err := s.resolveEffectiveCreationPolicyTx(ctx, tx, accountID, now)
		if err != nil {
			return fmt.Errorf("resolve Apple creation policy: %w", err)
		}
		policy = resolved
	}

	// Table names are fixed internal identifiers, never request input.
	attemptTable := "apple_creation_attempts"
	hourlyLimit, dailyLimit := policy.HourlyLimit(), policy.EffectiveDailyLimit()
	minInterval := policy.EffectiveMinInterval()
	var cooldownUntil int64
	if probe {
		attemptTable = "apple_creation_probe_attempts"
		hourlyLimit, dailyLimit = domain.AppleCreationProbeHourlyLimit, domain.AppleCreationProbeDailyLimit
		minInterval = AppleCreationMinInterval
	} else {
		err = s.txQueryRowContext(ctx, tx,
			`SELECT until_at FROM apple_creation_cooldowns WHERE account_id = ?`, accountID,
		).Scan(&cooldownUntil)
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("read Apple creation cooldown: %w", err)
		}
	}
	hourWindow := appleCreationHourWindow
	var hourlyCount, dailyCount int
	var oldestHourly, oldestDaily, latestAttempt sql.NullInt64
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT COUNT(*), MIN(attempted_at), MAX(attempted_at)
		FROM (SELECT attempted_at FROM `+attemptTable+`
		WHERE account_id = ? AND attempted_at > ?
		ORDER BY attempted_at DESC LIMIT ?) budget_window`,
		accountID, timestamp(now.Add(-hourWindow)), hourlyLimit,
	).Scan(&hourlyCount, &oldestHourly, &latestAttempt); err != nil {
		return fmt.Errorf("count hourly Apple creation attempts: %w", err)
	}
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT COUNT(*), MIN(attempted_at)
		FROM (SELECT attempted_at FROM `+attemptTable+`
		WHERE account_id = ? AND attempted_at > ?
		ORDER BY attempted_at DESC LIMIT ?) budget_window`,
		accountID, timestamp(now.Add(-appleCreationDayWindow)), dailyLimit,
	).Scan(&dailyCount, &oldestDaily); err != nil {
		return fmt.Errorf("count daily Apple creation attempts: %w", err)
	}

	var waitUntil time.Time
	if cooldownUntil > timestamp(now) {
		waitUntil = timeFromTimestamp(cooldownUntil)
	}
	if hourlyCount >= hourlyLimit && oldestHourly.Valid {
		waitUntil = laterTime(waitUntil, timeFromTimestamp(oldestHourly.Int64).Add(hourWindow))
	}
	if dailyCount >= dailyLimit && oldestDaily.Valid {
		waitUntil = laterTime(waitUntil, timeFromTimestamp(oldestDaily.Int64).Add(appleCreationDayWindow))
	}
	if latestAttempt.Valid {
		waitUntil = laterTime(waitUntil, timeFromTimestamp(latestAttempt.Int64).Add(minInterval))
	}
	if waitUntil.After(now) {
		// Commit the lock-only transaction: rejected attempts must not consume
		// quota or erase an existing cooldown.
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit rejected Apple creation budget claim: %w", err)
		}
		return &AppleCreationBudgetError{Until: waitUntil, Now: now}
	}

	if _, err := s.txExecContext(ctx, tx,
		`DELETE FROM `+attemptTable+` WHERE account_id = ? AND attempted_at <= ?`,
		accountID, timestamp(now.Add(-appleCreationDayWindow)),
	); err != nil {
		return fmt.Errorf("expire Apple creation attempts: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO `+attemptTable+`(account_id, attempted_at) VALUES (?, ?)`,
		accountID, timestamp(now)); err != nil {
		return fmt.Errorf("record Apple creation attempt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Apple creation budget claim: %w", err)
	}
	return nil
}

// NextAppleCreationBudgetReadyAt performs a lock-free read-only precheck to
// determine the earliest time an automatic background alias creation slot can
// pass the local global and channel rolling-window budgets.
//
// It returns a zero time when the slot may proceed immediately, or when the
// account has an in-flight creation intent or unconfirmed pending alias so
// directory confirmation is never delayed.
func (s *Store) NextAppleCreationBudgetReadyAt(
	ctx context.Context,
	accountID int64,
	channels domain.CreationChannelAvailability,
	preferredChannel string,
	webOnly bool,
	now time.Time,
) (time.Time, error) {
	if accountID < 1 {
		return time.Time{}, nil
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}
	// Never delay in-flight creation intent reconciliation or pending alias
	// confirmation, which do not claim a fresh creation budget slot.
	var hasPending int
	err := s.queryRowContext(ctx, `SELECT 1 FROM hme_creation_intents WHERE account_id = ? LIMIT 1`, accountID).Scan(&hasPending)
	if err == nil {
		return time.Time{}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("check creation intent before budget precheck: %w", err)
	}
	// Match the exact confirmation scope of the path that will execute:
	// - Native path confirms only apple_native / unknown-provenance candidates
	//   (native_hme.go:619), never unrelated legacy candidates.
	// - Legacy path calls reconcileNativeCandidateLegacy first
	//   (create_alias_stages.go:255), then confirms candidates for its active
	//   channel (or unknown provenance).
	var pendingChannels []string
	if channels.AppleNative {
		pendingChannels = []string{domain.ReceiveModeNative}
	} else {
		activeChannel := appleAccountCreationChannel
		if webOnly || !channels.AppleAccount || preferredChannel == icloudWebCreationChannel {
			activeChannel = icloudWebCreationChannel
		}
		pendingChannels = []string{activeChannel, domain.ReceiveModeNative}
	}
	pendingExists, err := s.hasPendingAutoAliasForChannels(ctx, accountID, pendingChannels...)
	if err != nil {
		return time.Time{}, fmt.Errorf("check pending alias before budget precheck: %w", err)
	}
	if pendingExists {
		return time.Time{}, nil
	}

	policy, err := s.ResolveEffectiveCreationPolicy(ctx, accountID, now)
	if err != nil {
		return time.Time{}, fmt.Errorf("resolve Apple creation policy for budget precheck: %w", err)
	}
	globalReady, err := s.readGlobalCreationBudgetReadyAt(ctx, accountID, policy, now)
	if err != nil {
		return time.Time{}, err
	}
	if channels.AppleNative {
		if globalReady.After(now) {
			return globalReady, nil
		}
		return time.Time{}, nil
	}

	var channelReady time.Time
	switch {
	case webOnly || !channels.AppleAccount:
		if !channels.ICloudWeb {
			return time.Time{}, nil
		}
		webReady, _, err := s.readChannelCreationBudgetReadyAt(ctx, accountID, icloudWebCreationChannel, policy, true, now)
		if err != nil {
			return time.Time{}, err
		}
		channelReady = webReady
	case preferredChannel == icloudWebCreationChannel && channels.ICloudWeb:
		webReady, webCooldown, err := s.readChannelCreationBudgetReadyAt(ctx, accountID, icloudWebCreationChannel, policy, false, now)
		if err != nil {
			return time.Time{}, err
		}
		channelReady = webReady
		// When icloud_web is under an explicit upstream cooldown, let the
		// creator fall back to apple_account as soon as apple_account is ready
		// — unless apple_account already has an unconfirmed pending candidate,
		// in which case account_channel.go:896 would skip apple_account too.
		if webCooldown {
			accPending, err := s.hasPendingAutoAliasForChannels(ctx, accountID, appleAccountCreationChannel)
			if err != nil {
				return time.Time{}, fmt.Errorf("check fallback account pending alias before budget precheck: %w", err)
			}
			if !accPending {
				accReady, _, err := s.readChannelCreationBudgetReadyAt(ctx, accountID, appleAccountCreationChannel, policy, false, now)
				if err != nil {
					return time.Time{}, err
				}
				if !accReady.After(now) {
					channelReady = time.Time{}
				} else if accReady.Before(channelReady) {
					channelReady = accReady
				}
			}
		}
	default:
		// Note: when apple_account is in an explicit upstream cooldown,
		// CreationChannelAvailability (account_channel.go:205-213) already
		// sets channels.AppleAccount=false so the scheduler routes to the
		// webOnly branch above. If we reach here with channels.AppleAccount=true,
		// prepareAliasCreation locks r.activeChannel="apple_account" (no web
		// fallback on budget/429 errors), so waiting on accReady matches the
		// exact backend execution path.
		accReady, _, err := s.readChannelCreationBudgetReadyAt(ctx, accountID, appleAccountCreationChannel, policy, false, now)
		if err != nil {
			return time.Time{}, err
		}
		channelReady = accReady
	}

	readyAt := laterTime(globalReady, channelReady)
	if !readyAt.After(now) {
		return time.Time{}, nil
	}
	return readyAt, nil
}

func (s *Store) hasPendingAutoAliasForChannels(ctx context.Context, accountID int64, channels ...string) (bool, error) {
	if accountID < 1 || len(channels) == 0 {
		return false, nil
	}
	first := channels[0]
	second := first
	if len(channels) > 1 {
		second = channels[1]
	}
	var hit int
	err := s.queryRowContext(ctx, `
		SELECT 1
		FROM aliases al
		JOIN pending_alias_api_keys p ON p.alias_id = al.id
		LEFT JOIN apple_alias_creation_candidates c ON c.alias_id = al.id
		WHERE al.account_id = ?
		  AND al.enabled = FALSE
		  AND al.last_sync_error = ?
		  AND NOT EXISTS (SELECT 1 FROM apple_alias_candidate_reviews r WHERE r.alias_id = al.id)
		  AND (c.channel IS NULL OR c.channel = ? OR c.channel = ?)
		LIMIT 1`,
		accountID, domain.AppleAliasConfirmationPending, first, second,
	).Scan(&hit)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, err
}

func (s *Store) readGlobalCreationBudgetReadyAt(
	ctx context.Context,
	accountID int64,
	policy domain.CreationCadencePolicy,
	now time.Time,
) (time.Time, error) {
	hourlyLimit, dailyLimit := policy.HourlyLimit(), policy.EffectiveDailyLimit()
	minInterval := policy.EffectiveMinInterval()
	var cooldownUntil int64
	err := s.queryRowContext(ctx,
		`SELECT until_at FROM apple_creation_cooldowns WHERE account_id = ?`, accountID,
	).Scan(&cooldownUntil)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read Apple creation cooldown: %w", err)
	}
	var hourlyCount, dailyCount int
	var oldestHourly, oldestDaily, latestAttempt sql.NullInt64
	if err := s.queryRowContext(ctx, `
		SELECT COUNT(*), MIN(attempted_at), MAX(attempted_at)
		FROM (SELECT attempted_at FROM apple_creation_attempts
		WHERE account_id = ? AND attempted_at > ?
		ORDER BY attempted_at DESC LIMIT ?) budget_window`,
		accountID, timestamp(now.Add(-appleCreationHourWindow)), hourlyLimit,
	).Scan(&hourlyCount, &oldestHourly, &latestAttempt); err != nil {
		return time.Time{}, fmt.Errorf("count hourly Apple creation attempts: %w", err)
	}
	if err := s.queryRowContext(ctx, `
		SELECT COUNT(*), MIN(attempted_at)
		FROM (SELECT attempted_at FROM apple_creation_attempts
		WHERE account_id = ? AND attempted_at > ?
		ORDER BY attempted_at DESC LIMIT ?) budget_window`,
		accountID, timestamp(now.Add(-appleCreationDayWindow)), dailyLimit,
	).Scan(&dailyCount, &oldestDaily); err != nil {
		return time.Time{}, fmt.Errorf("count daily Apple creation attempts: %w", err)
	}
	var waitUntil time.Time
	if cooldownUntil > timestamp(now) {
		waitUntil = timeFromTimestamp(cooldownUntil)
	}
	if hourlyCount >= hourlyLimit && oldestHourly.Valid {
		waitUntil = laterTime(waitUntil, timeFromTimestamp(oldestHourly.Int64).Add(appleCreationHourWindow))
	}
	if dailyCount >= dailyLimit && oldestDaily.Valid {
		waitUntil = laterTime(waitUntil, timeFromTimestamp(oldestDaily.Int64).Add(appleCreationDayWindow))
	}
	if latestAttempt.Valid {
		waitUntil = laterTime(waitUntil, timeFromTimestamp(latestAttempt.Int64).Add(minInterval))
	}
	return waitUntil, nil
}

// ReleaseAppleCreationAttempt deletes a previously claimed local budget slot when
// creation was stopped locally before any remote Apple creation request was sent.
func (s *Store) ReleaseAppleCreationAttempt(ctx context.Context, accountID int64, attemptedAt time.Time) error {
	if accountID < 1 || attemptedAt.IsZero() {
		return nil
	}
	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return fmt.Errorf("begin Apple creation budget release: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.txExecContext(ctx, tx,
		`DELETE FROM apple_creation_attempts WHERE account_id = ? AND attempted_at = ?`,
		accountID, timestamp(attemptedAt.UTC()),
	); err != nil {
		return fmt.Errorf("release Apple creation attempt: %w", err)
	}
	return tx.Commit()
}

// ObserveAppleCreationAttempt records an externally-triggered or manual
// creation attempt into the shared budget ledger without checking limits,
// clearing cooldowns, or blocking on row locks.
func (s *Store) ObserveAppleCreationAttempt(ctx context.Context, accountID int64, now time.Time) error {
	if accountID < 1 || now.IsZero() {
		return nil
	}
	if _, err := s.execContext(ctx,
		`INSERT INTO apple_creation_attempts(account_id, attempted_at) VALUES (?, ?) ON CONFLICT (account_id, attempted_at) DO NOTHING`,
		accountID, timestamp(now.UTC()),
	); err != nil {
		return fmt.Errorf("observe Apple creation attempt: %w", err)
	}
	return nil
}

// PauseAppleCreation stores the maximum cooldown deadline for an account with
// 24h deduplicated exponential backoff (1h -> 3h -> 6h) while preserving
// cumulative throttle_count for AccountROI.
func (s *Store) PauseAppleCreation(ctx context.Context, accountID int64, until time.Time) error {
	if accountID < 1 || until.IsZero() {
		return errors.New("pause Apple creation: account ID and deadline are required")
	}
	now := s.now().UTC()
	nowNS := timestamp(now)
	until = until.UTC()

	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return fmt.Errorf("begin Apple creation pause: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return fmt.Errorf("lock account for Apple creation pause: %w", err)
	}

	var currentUntil, lastThrottledAt int64
	err = s.txQueryRowContext(ctx, tx,
		`SELECT until_at, last_throttled_at FROM apple_creation_cooldowns WHERE account_id = ?`,
		accountID,
	).Scan(&currentUntil, &lastThrottledAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read Apple creation pause state: %w", err)
	}

	duplicate := lastThrottledAt > 0 && (currentUntil > nowNS || lastThrottledAt > nowNS-int64(appleCreationThrottleDedupWindow))
	if duplicate {
		if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO apple_creation_cooldowns(account_id, until_at, throttle_count, last_throttled_at) VALUES (?, ?, 0, 0)
			ON CONFLICT (account_id) DO UPDATE SET until_at =
			CASE WHEN excluded.until_at > apple_creation_cooldowns.until_at
			THEN excluded.until_at ELSE apple_creation_cooldowns.until_at END`,
			accountID, timestamp(until),
		); err != nil {
			return fmt.Errorf("extend Apple creation pause: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit Apple creation pause extension: %w", err)
		}
		return nil
	}

	recentThrottles, err := s.recentThrottleEventsTx(ctx, tx, accountID, now)
	if err != nil {
		return err
	}
	effectiveUntil := laterTime(until, now.Add(throttleBackoffDuration(recentThrottles+1)))
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO apple_creation_cooldowns(account_id, until_at, throttle_count, last_throttled_at) VALUES (?, ?, 1, ?)
		ON CONFLICT (account_id) DO UPDATE SET until_at =
		CASE WHEN excluded.until_at > apple_creation_cooldowns.until_at
		THEN excluded.until_at ELSE apple_creation_cooldowns.until_at END,
		throttle_count = apple_creation_cooldowns.throttle_count + 1,
		last_throttled_at = excluded.last_throttled_at`,
		accountID, timestamp(effectiveUntil), nowNS,
	); err != nil {
		return fmt.Errorf("store Apple creation pause: %w", err)
	}
	if err := s.recordPacingEventTx(ctx, tx, accountID, "throttle", now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Apple creation pause: %w", err)
	}
	return nil
}

func (s *Store) recentThrottleEventsTx(ctx context.Context, tx *sql.Tx, accountID int64, now time.Time) (int64, error) {
	var recent int64
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT CAST(COALESCE(SUM(event_count), 0) AS BIGINT)
		FROM account_pacing_events
		WHERE account_id = ? AND kind = 'throttle' AND observed_at > ? AND observed_at <= ?`,
		accountID, timestamp(now.Add(-appleCreationDayWindow)), timestamp(now),
	).Scan(&recent); err != nil {
		return 0, fmt.Errorf("count recent throttle events: %w", err)
	}
	return recent, nil
}

func throttleBackoffDuration(occurrence int64) time.Duration {
	switch {
	case occurrence >= 3:
		return 6 * time.Hour
	case occurrence == 2:
		return 3 * time.Hour
	default:
		return time.Hour
	}
}

func laterTime(left, right time.Time) time.Time {
	if right.After(left) {
		return right
	}
	return left
}
