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
	appleAccountCreationChannel = "apple_account"
	icloudWebCreationChannel    = "icloud_web"
	appleCreationHalfHourWindow = 30 * time.Minute
)

func (s *Store) migrateAppleCreationChannelBudget(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS apple_creation_channel_attempts (
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			channel TEXT NOT NULL CHECK(channel IN ('apple_account','icloud_web')), attempted_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, channel, attempted_at))`,
		`CREATE TABLE IF NOT EXISTS apple_creation_channel_cooldowns (
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			channel TEXT NOT NULL CHECK(channel IN ('apple_account','icloud_web')), until_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, channel))`,
	} {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("migrate Apple creation channel budget: %w", err)
		}
	}
	marker, err := s.txExecContext(ctx, tx, `INSERT INTO apple_creation_budget_migrations(version, applied_at)
		VALUES (2, ?) ON CONFLICT(version) DO NOTHING`, timestamp(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("mark Apple creation channel migration: %w", err)
	}
	inserted, err := marker.RowsAffected()
	if err != nil {
		return err
	}
	if inserted == 0 {
		return nil
	}
	cutoff := timestamp(time.Now().UTC().Add(-time.Hour))
	for _, channel := range []string{appleAccountCreationChannel, icloudWebCreationChannel} {
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO apple_creation_channel_attempts(account_id, channel, attempted_at)
			SELECT account_id, ?, attempted_at FROM apple_creation_attempts WHERE attempted_at > ?
			ON CONFLICT (account_id, channel, attempted_at) DO NOTHING`, channel, cutoff); err != nil {
			return fmt.Errorf("seed Apple creation channel budget: %w", err)
		}
	}
	return nil
}

func appleCreationChannelLimit(channel string) (int, bool) {
	switch channel {
	case appleAccountCreationChannel:
		return domain.AppleAccountCreationHourlyLimit, true
	case icloudWebCreationChannel:
		return domain.ICloudWebCreationHourlyLimit, true
	default:
		return 0, false
	}
}

// Reading a completion cooldown must not consume another creation slot.
func (s *Store) AppleCreationChannelPausedUntil(ctx context.Context, accountID int64, channel string) (time.Time, error) {
	if _, ok := appleCreationChannelLimit(channel); !ok || accountID < 1 {
		return time.Time{}, errors.New("invalid creation cooldown identity")
	}
	var until int64
	err := s.queryRowContext(ctx, `SELECT until_at FROM apple_creation_channel_cooldowns WHERE account_id = ? AND channel = ?`, accountID, channel).Scan(&until)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read creation channel cooldown: %w", err)
	}
	return timeFromTimestamp(until), nil
}

func channelLimitsForPolicy(ctx context.Context, channel string, policy domain.CreationCadencePolicy) (hourLimit, halfHourLimit int) {
	switch channel {
	case appleAccountCreationChannel:
		hourLimit = policy.AccountHourly
		halfHourLimit = policy.AccountHalfHour
	case icloudWebCreationChannel:
		if domain.WebOnlyCreation(ctx) {
			hourLimit = policy.EffectiveWebOnlyHourlyLimit()
			if policy.Canary {
				halfHourLimit = policy.WebHalfHour
			}
		} else {
			hourLimit = policy.WebHourly
			halfHourLimit = policy.WebHalfHour
		}
	default:
		return 0, 0
	}
	if hourLimit <= 0 {
		if fallback, ok := appleCreationChannelLimit(channel); ok {
			hourLimit = fallback
		}
	}
	return hourLimit, halfHourLimit
}

func (s *Store) readChannelCreationBudgetReadyAt(
	ctx context.Context,
	accountID int64,
	channel string,
	policy domain.CreationCadencePolicy,
	webOnly bool,
	now time.Time,
) (readyAt time.Time, explicitCooldown bool, err error) {
	if _, ok := appleCreationChannelLimit(channel); accountID < 1 || !ok {
		return time.Time{}, false, nil
	}
	limitCtx := ctx
	if webOnly {
		limitCtx = domain.WithWebOnlyCreation(ctx)
	}
	hourLimit, halfHourLimit := channelLimitsForPolicy(limitCtx, channel, policy)

	var cooldown, oldest, latest sql.NullInt64
	err = s.queryRowContext(ctx,
		`SELECT until_at FROM apple_creation_channel_cooldowns WHERE account_id = ? AND channel = ?`,
		accountID, channel,
	).Scan(&cooldown)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, fmt.Errorf("read Apple channel cooldown: %w", err)
	}
	var count int
	if err := s.queryRowContext(ctx,
		`SELECT COUNT(*), MIN(attempted_at), MAX(attempted_at) FROM (SELECT attempted_at FROM apple_creation_channel_attempts WHERE account_id = ? AND channel = ? AND attempted_at > ? ORDER BY attempted_at DESC LIMIT ?) q`,
		accountID, channel, timestamp(now.Add(-appleCreationHourWindow)), hourLimit,
	).Scan(&count, &oldest, &latest); err != nil {
		return time.Time{}, false, fmt.Errorf("count Apple channel attempts: %w", err)
	}
	var wait time.Time
	if cooldown.Valid {
		cooldownAt := timeFromTimestamp(cooldown.Int64)
		if cooldownAt.After(now) {
			explicitCooldown = true
			wait = cooldownAt
		}
	}
	if count >= hourLimit && oldest.Valid {
		wait = laterTime(wait, timeFromTimestamp(oldest.Int64).Add(appleCreationHourWindow))
	}
	if halfHourLimit > 0 {
		var count30 int
		var oldest30 sql.NullInt64
		if err := s.queryRowContext(ctx,
			`SELECT COUNT(*), MIN(attempted_at) FROM (SELECT attempted_at FROM apple_creation_channel_attempts WHERE account_id = ? AND channel = ? AND attempted_at > ? ORDER BY attempted_at DESC LIMIT ?) q30`,
			accountID, channel, timestamp(now.Add(-appleCreationHalfHourWindow)), halfHourLimit,
		).Scan(&count30, &oldest30); err != nil {
			return time.Time{}, false, fmt.Errorf("count half-hour Apple channel attempts: %w", err)
		}
		if count30 >= halfHourLimit && oldest30.Valid {
			wait = laterTime(wait, timeFromTimestamp(oldest30.Int64).Add(appleCreationHalfHourWindow))
		}
	}
	if policy.ChannelMinGap > 0 && latest.Valid {
		wait = laterTime(wait, timeFromTimestamp(latest.Int64).Add(policy.ChannelMinGap))
	}
	return wait, explicitCooldown, nil
}

// ClaimAppleChannelCreationAttempt consumes one channel's rolling hourly
// (and optional half-hour / per-channel min-gap) budget.
func (s *Store) ClaimAppleChannelCreationAttempt(ctx context.Context, accountID int64, channel string, now time.Time) error {
	if _, ok := appleCreationChannelLimit(channel); accountID < 1 || now.IsZero() || !ok {
		return errors.New("claim Apple channel creation attempt: invalid account or channel")
	}
	now = now.UTC()
	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return fmt.Errorf("begin Apple channel budget claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return fmt.Errorf("lock account for Apple channel budget: %w", err)
	}
	var enabled bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT enabled FROM accounts WHERE id = ?`, accountID).Scan(&enabled); err != nil {
		return fmt.Errorf("read account for Apple channel budget: %w", err)
	}
	if !enabled {
		return ErrAccountDisabled
	}
	policy, err := s.resolveEffectiveCreationPolicyTx(ctx, tx, accountID, now)
	if err != nil {
		return fmt.Errorf("resolve Apple channel creation policy: %w", err)
	}
	hourLimit, halfHourLimit := channelLimitsForPolicy(ctx, channel, policy)

	var cooldown, oldest, latest sql.NullInt64
	err = s.txQueryRowContext(ctx, tx, `SELECT until_at FROM apple_creation_channel_cooldowns WHERE account_id = ? AND channel = ?`, accountID, channel).Scan(&cooldown)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("read Apple channel cooldown: %w", err)
	}
	hourWindow := appleCreationHourWindow
	var count int
	if err := s.txQueryRowContext(ctx, tx,
		`SELECT COUNT(*), MIN(attempted_at), MAX(attempted_at) FROM (SELECT attempted_at FROM apple_creation_channel_attempts WHERE account_id = ? AND channel = ? AND attempted_at > ? ORDER BY attempted_at DESC LIMIT ?) q`,
		accountID, channel, timestamp(now.Add(-hourWindow)), hourLimit,
	).Scan(&count, &oldest, &latest); err != nil {
		return fmt.Errorf("count Apple channel attempts: %w", err)
	}
	var wait time.Time
	if cooldown.Valid {
		wait = timeFromTimestamp(cooldown.Int64)
	}
	if count >= hourLimit && oldest.Valid {
		wait = laterTime(wait, timeFromTimestamp(oldest.Int64).Add(hourWindow))
	}
	if halfHourLimit > 0 {
		var count30 int
		var oldest30 sql.NullInt64
		if err := s.txQueryRowContext(ctx, tx,
			`SELECT COUNT(*), MIN(attempted_at) FROM (SELECT attempted_at FROM apple_creation_channel_attempts WHERE account_id = ? AND channel = ? AND attempted_at > ? ORDER BY attempted_at DESC LIMIT ?) q30`,
			accountID, channel, timestamp(now.Add(-appleCreationHalfHourWindow)), halfHourLimit,
		).Scan(&count30, &oldest30); err != nil {
			return fmt.Errorf("count half-hour Apple channel attempts: %w", err)
		}
		if count30 >= halfHourLimit && oldest30.Valid {
			wait = laterTime(wait, timeFromTimestamp(oldest30.Int64).Add(appleCreationHalfHourWindow))
		}
	}
	if policy.ChannelMinGap > 0 && latest.Valid {
		wait = laterTime(wait, timeFromTimestamp(latest.Int64).Add(policy.ChannelMinGap))
	}
	if wait.After(now) {
		if err := tx.Commit(); err != nil {
			return err
		}
		return &AppleCreationBudgetError{Until: wait, Now: now}
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_creation_channel_attempts WHERE account_id = ? AND channel = ? AND attempted_at <= ?`, accountID, channel, timestamp(now.Add(-hourWindow))); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO apple_creation_channel_attempts(account_id, channel, attempted_at) VALUES (?, ?, ?)`, accountID, channel, timestamp(now)); err != nil {
		return err
	}
	return tx.Commit()
}

// ObserveAppleChannelCreationAttempt records a non-blocking attempt into a
// channel's budget ledger without checking quotas or modifying cooldowns.
func (s *Store) ObserveAppleChannelCreationAttempt(ctx context.Context, accountID int64, channel string, now time.Time) error {
	if _, ok := appleCreationChannelLimit(channel); accountID < 1 || now.IsZero() || !ok {
		return nil
	}
	if _, err := s.execContext(ctx,
		`INSERT INTO apple_creation_channel_attempts(account_id, channel, attempted_at) VALUES (?, ?, ?) ON CONFLICT (account_id, channel, attempted_at) DO NOTHING`,
		accountID, channel, timestamp(now.UTC()),
	); err != nil {
		return fmt.Errorf("observe Apple channel creation attempt: %w", err)
	}
	return nil
}

// RecordObservedAppleChannelCooldown advances only until_at on the channel
// cooldown table without recording pacing throttle events or mutating
// throttle_count / last_throttled_at.
func (s *Store) RecordObservedAppleChannelCooldown(ctx context.Context, accountID int64, channel string, until time.Time) error {
	if accountID < 1 || until.IsZero() {
		return errors.New("record observed Apple channel cooldown: account ID and deadline are required")
	}
	if _, ok := appleCreationChannelLimit(channel); !ok {
		return errors.New("record observed Apple channel cooldown: invalid channel")
	}
	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return fmt.Errorf("begin observed Apple channel cooldown: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return fmt.Errorf("lock account for observed Apple channel cooldown: %w", err)
	}
	observedAt := timestamp(s.now().UTC())
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO apple_creation_channel_cooldowns(account_id, channel, until_at, throttle_count, last_throttled_at, last_observed_at)
		VALUES (?, ?, ?, 0, 0, ?)
		ON CONFLICT (account_id, channel) DO UPDATE SET
		until_at = CASE WHEN excluded.until_at > apple_creation_channel_cooldowns.until_at
			THEN excluded.until_at ELSE apple_creation_channel_cooldowns.until_at END,
		last_observed_at = CASE WHEN excluded.last_observed_at > apple_creation_channel_cooldowns.last_observed_at
			THEN excluded.last_observed_at ELSE apple_creation_channel_cooldowns.last_observed_at END`,
		accountID, channel, timestamp(until.UTC()), observedAt,
	); err != nil {
		return fmt.Errorf("store observed Apple channel cooldown: %w", err)
	}
	return tx.Commit()
}

// PauseAppleChannelCreation stores the maximum channel cooldown deadline with
// 24h deduplicated exponential backoff (1h -> 3h -> 6h) while preserving
// cumulative throttle_count for AccountROI.
func (s *Store) PauseAppleChannelCreation(ctx context.Context, accountID int64, channel string, until time.Time) error {
	if accountID < 1 || until.IsZero() {
		return errors.New("pause Apple channel creation: account ID and deadline are required")
	}
	if _, ok := appleCreationChannelLimit(channel); !ok {
		return errors.New("pause Apple channel creation: invalid channel")
	}
	now := s.now().UTC()
	nowNS := timestamp(now)
	until = until.UTC()

	tx, err := s.beginAppleCreationBudgetTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	var currentUntil, lastThrottledAt int64
	err = s.txQueryRowContext(ctx, tx,
		`SELECT until_at, last_throttled_at FROM apple_creation_channel_cooldowns WHERE account_id = ? AND channel = ?`,
		accountID, channel,
	).Scan(&currentUntil, &lastThrottledAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read Apple channel pause state: %w", err)
	}

	duplicate := lastThrottledAt > 0 && (currentUntil > nowNS || lastThrottledAt > nowNS-int64(appleCreationThrottleDedupWindow))
	if duplicate {
		if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO apple_creation_channel_cooldowns(account_id, channel, until_at, throttle_count, last_throttled_at)
			VALUES (?, ?, ?, 0, 0)
			ON CONFLICT (account_id, channel) DO UPDATE SET until_at =
			CASE WHEN excluded.until_at > apple_creation_channel_cooldowns.until_at
			THEN excluded.until_at ELSE apple_creation_channel_cooldowns.until_at END`,
			accountID, channel, timestamp(until),
		); err != nil {
			return err
		}
		return tx.Commit()
	}

	recentThrottles, err := s.recentThrottleEventsTx(ctx, tx, accountID, now)
	if err != nil {
		return err
	}
	effectiveUntil := laterTime(until, now.Add(throttleBackoffDuration(recentThrottles+1)))
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO apple_creation_channel_cooldowns(account_id, channel, until_at, throttle_count, last_throttled_at)
		VALUES (?, ?, ?, 1, ?)
		ON CONFLICT (account_id, channel) DO UPDATE SET until_at =
		CASE WHEN excluded.until_at > apple_creation_channel_cooldowns.until_at
		THEN excluded.until_at ELSE apple_creation_channel_cooldowns.until_at END,
		throttle_count = apple_creation_channel_cooldowns.throttle_count + 1,
		last_throttled_at = excluded.last_throttled_at`,
		accountID, channel, timestamp(effectiveUntil), nowNS,
	); err != nil {
		return err
	}
	if err := s.recordPacingEventTx(ctx, tx, accountID, "throttle", now); err != nil {
		return err
	}
	return tx.Commit()
}
