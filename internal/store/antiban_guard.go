package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

func (s *Store) migrateAccountRiskStates(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS account_risk_states (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		state TEXT NOT NULL DEFAULT 'healthy',
		reason_code TEXT NOT NULL DEFAULT '',
		reason_detail TEXT NOT NULL DEFAULT '',
		egress_fingerprint TEXT NOT NULL DEFAULT '',
		region TEXT NOT NULL DEFAULT '',
		risk_score INT NOT NULL DEFAULT 0,
		frozen_until TIMESTAMPTZ,
		auto_disabled BOOLEAN NOT NULL DEFAULT FALSE,
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	if err != nil {
		return fmt.Errorf("create account risk states: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS idx_account_risk_states_state_until ON account_risk_states (state, frozen_until)`); err != nil {
		return fmt.Errorf("create account risk states index: %w", err)
	}
	return nil
}

func (s *Store) GetAntiBanPolicy(ctx context.Context) (domain.AntiBanPolicy, error) {
	var raw string
	err := s.queryRowContext(ctx, `SELECT value_json FROM system_settings WHERE setting_key = ?`, domain.SystemSettingKeyAntiBanPolicy).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.DefaultAntiBanPolicy(), nil
	}
	if err != nil {
		return domain.DefaultAntiBanPolicy(), err
	}
	policy := domain.DefaultAntiBanPolicy()
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return domain.DefaultAntiBanPolicy(), err
	}
	return policy.Normalize(), nil
}

func (s *Store) SaveAntiBanPolicy(ctx context.Context, policy domain.AntiBanPolicy, updatedBy string) error {
	normalized := policy.Normalize()
	raw, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	var adminID int64
	if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(updatedBy), 10, 64); parseErr == nil && parsed > 0 {
		adminID = parsed
	}
	_, err = s.execContext(ctx, `INSERT INTO system_settings(setting_key, value_json, updated_by, updated_at)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(setting_key) DO UPDATE SET value_json = excluded.value_json,
		updated_by = excluded.updated_by,
		updated_at = excluded.updated_at`,
		domain.SystemSettingKeyAntiBanPolicy, string(raw), adminID, s.now().UTC())
	return err
}

func (s *Store) GetAccountRiskState(ctx context.Context, accountID int64) (domain.AccountRiskState, error) {
	state := domain.AccountRiskState{
		AccountID: accountID,
		State:     domain.RiskStateHealthy,
	}
	var frozenUntil sql.NullTime
	err := s.queryRowContext(ctx, `SELECT account_id, state, reason_code, reason_detail, egress_fingerprint, region, risk_score, frozen_until, auto_disabled, updated_at
		FROM account_risk_states WHERE account_id = ?`, accountID).
		Scan(&state.AccountID, &state.State, &state.ReasonCode, &state.ReasonDetail, &state.EgressFingerprint, &state.Region, &state.RiskScore, &frozenUntil, &state.AutoDisabled, &state.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AccountRiskState{
			AccountID: accountID,
			State:     domain.RiskStateHealthy,
		}, nil
	}
	if err != nil {
		return domain.AccountRiskState{}, err
	}
	if frozenUntil.Valid {
		t := frozenUntil.Time.UTC()
		state.FrozenUntil = &t
	}
	state.UpdatedAt = state.UpdatedAt.UTC()
	if state.State == "" {
		state.State = domain.RiskStateHealthy
	}
	return state, nil
}

func (s *Store) UpsertAccountRiskState(ctx context.Context, state domain.AccountRiskState) error {
	if state.State == domain.RiskStateFrozenLocked {
		_, err := s.LockAccountAndSyncSessions(ctx, state)
		return err
	}
	return s.writeRiskState(ctx, nil, state)
}

func (s *Store) writeRiskState(ctx context.Context, tx *sql.Tx, state domain.AccountRiskState) error {
	if strings.TrimSpace(state.State) == "" {
		state.State = domain.RiskStateHealthy
	}
	updatedAt := state.UpdatedAt.UTC()
	if state.UpdatedAt.IsZero() {
		updatedAt = s.now().UTC()
	}
	var frozenUntil any
	if state.FrozenUntil != nil {
		frozenUntil = state.FrozenUntil.UTC()
	}
	exec := s.execContext
	if tx != nil {
		exec = func(ctx context.Context, q string, args ...any) (sql.Result, error) {
			return s.txExecContext(ctx, tx, q, args...)
		}
	}
	_, err := exec(ctx, `INSERT INTO account_risk_states(
			account_id, state, reason_code, reason_detail, egress_fingerprint, region, risk_score, frozen_until, auto_disabled, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			state = excluded.state,
			reason_code = excluded.reason_code,
			reason_detail = excluded.reason_detail,
			egress_fingerprint = excluded.egress_fingerprint,
			region = excluded.region,
			risk_score = excluded.risk_score,
			frozen_until = CASE WHEN excluded.frozen_until IS NULL THEN NULL
				WHEN account_risk_states.frozen_until IS NOT NULL AND account_risk_states.frozen_until > excluded.frozen_until
				THEN account_risk_states.frozen_until ELSE excluded.frozen_until END,
			auto_disabled = excluded.auto_disabled,
			updated_at = CASE WHEN account_risk_states.updated_at > excluded.updated_at
				THEN account_risk_states.updated_at ELSE excluded.updated_at END
		WHERE ((account_risk_states.state = 'healthy' OR account_risk_states.state = '') AND account_risk_states.updated_at <= excluded.updated_at)
			OR (account_risk_states.state NOT IN ('healthy', '') AND (
				account_risk_states.frozen_until <= excluded.updated_at
				OR (account_risk_states.frozen_until IS NOT NULL AND excluded.frozen_until IS NULL AND excluded.risk_score >= account_risk_states.risk_score)
				OR (account_risk_states.frozen_until IS NOT NULL AND excluded.frozen_until IS NOT NULL AND excluded.risk_score >= account_risk_states.risk_score)
				OR (account_risk_states.frozen_until IS NULL AND excluded.frozen_until IS NULL AND excluded.risk_score > account_risk_states.risk_score)
			))`,
		state.AccountID, state.State, state.ReasonCode, state.ReasonDetail, state.EgressFingerprint, state.Region, state.RiskScore, frozenUntil, state.AutoDisabled, updatedAt)
	return err
}

// AccountRiskResumeAt returns the persisted deadline or a parking date for a
// permanent lock. Explicit unfreeze wakes work parked at that date.
func AccountRiskResumeAt(state domain.AccountRiskState) time.Time {
	if state.FrozenUntil != nil {
		return state.FrozenUntil.UTC()
	}
	return time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
}

// UnfreezeAccountAndResume moves only work parked by account risk.
const unfreezeLockedSessionRestoreJobsSQL = `UPDATE account_jobs j SET status='pending',attempts=0,last_error_code='',last_error_message='',
   next_run_at=CASE
     WHEN j.dedupe_key LIKE 'runtime-restore:%' THEN ?::bigint
     WHEN EXISTS (
       SELECT 1 FROM account_jobs b
       WHERE b.account_id=? AND b.job_type='session_restore'
         AND b.dedupe_key LIKE 'runtime-restore:%'
         AND (b.status IN ('pending','running') OR (b.status='cancelled' AND b.last_error_code='APPLE_ACCOUNT_LOCKED'))
     ) THEN ?::bigint
     ELSE ?::bigint
   END,
   updated_at=?
   WHERE j.account_id=? AND j.job_type='session_restore' AND j.status='cancelled' AND j.last_error_code='APPLE_ACCOUNT_LOCKED'
     AND EXISTS (SELECT 1 FROM accounts WHERE id=? AND enabled=TRUE)`

func (s *Store) UnfreezeAccountAndResume(ctx context.Context, accountID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var state domain.AccountRiskState
	var until sql.NullTime
	err = s.txQueryRowContext(ctx, tx, `SELECT state, frozen_until FROM account_risk_states
		WHERE account_id = ? FOR UPDATE`, accountID).Scan(&state.State, &until)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (state.State == "" || state.State == domain.RiskStateHealthy) {
		return nil
	}
	if err != nil {
		return err
	}
	if until.Valid {
		state.FrozenUntil = &until.Time
	}
	now := s.now().UTC()
	if _, err = s.txExecContext(ctx, tx, `UPDATE account_risk_states
		SET state = ?, reason_code = '', reason_detail = '', egress_fingerprint = '', region = '',
			risk_score = 0, frozen_until = NULL, auto_disabled = FALSE,
			updated_at = CASE WHEN updated_at >= ? THEN updated_at + INTERVAL '1 microsecond' ELSE ? END
		WHERE account_id = ?`, domain.RiskStateHealthy, now, now, accountID); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at = ?, updated_at = ?, attempts = 0
		WHERE account_id = ? AND status = 'pending' AND last_error_code = 'ACCOUNT_RISK_FROZEN' AND next_run_at > ?`,
		deviceFirstMillis(now), deviceFirstMillis(now), accountID, deviceFirstMillis(now)); err != nil {
		return err
	}
	if state.State == domain.RiskStateFrozenLocked {
		if _, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_states SET status='idle', last_error_code=''
   WHERE account_id=? AND status='needs_action' AND last_error_code='APPLE_ACCOUNT_LOCKED'`, accountID); err != nil {
			return err
		}
		if _, err = s.txExecContext(ctx, tx, `UPDATE account_self_heal SET state='healthy',last_error_code='',next_probe_at=0,updated_at=?
   WHERE account_id=? AND state='manual_required' AND last_error_code='APPLE_ACCOUNT_LOCKED'`, timestamp(now), accountID); err != nil {
			return err
		}
		if _, err = s.txExecContext(ctx, tx, unfreezeLockedSessionRestoreJobsSQL,
			deviceFirstMillis(now), accountID, deviceFirstMillis(now.Add(time.Hour)), deviceFirstMillis(now), deviceFirstMillis(now), accountID, accountID); err != nil {
			return err
		}
	}
	rescheduled := false
	parkedAt := AccountRiskResumeAt(state)
	if parkedAt.After(now) {
		var planJSON string
		err := s.txQueryRowContext(ctx, tx, `SELECT planned_at_json FROM alias_creation_schedules
			WHERE account_id = ? AND enabled = TRUE AND next_run_at = ? FOR UPDATE`,
			accountID, timestamp(parkedAt)).Scan(&planJSON)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			plan, err := decodePlannedAliasCreationTimes(planJSON)
			if err != nil {
				return err
			}
			if len(plan) == 0 || plan[0].Equal(parkedAt) {
				shift := now.Sub(parkedAt)
				for index := range plan {
					plan[index] = plan[index].Add(shift)
				}
				raw, err := encodePlannedAliasCreationTimes(plan)
				if err != nil {
					return err
				}
				if _, err = s.txExecContext(ctx, tx, `UPDATE alias_creation_schedules SET planned_at_json = ?, next_run_at = ?, updated_at = ?,
     last_error=CASE WHEN last_error='APPLE_ACCOUNT_LOCKED' THEN '' ELSE last_error END
					WHERE account_id = ? AND enabled = TRUE AND next_run_at = ?`,
					raw, timestamp(now), timestamp(now), accountID, timestamp(parkedAt)); err != nil {
					return err
				}
				rescheduled = true
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if rescheduled {
		s.NotifyAliasCreationSchedules()
	}
	return nil
}

func (s *Store) ClearAccountRiskState(ctx context.Context, accountID int64) error {
	now := s.now().UTC()
	_, err := s.execContext(ctx, `UPDATE account_risk_states
		SET state = ?, reason_code = '', reason_detail = '', egress_fingerprint = '', region = '',
			risk_score = 0, frozen_until = NULL, auto_disabled = FALSE,
			updated_at = CASE WHEN updated_at >= ? THEN updated_at + INTERVAL '1 microsecond' ELSE ? END
		WHERE account_id = ?`,
		domain.RiskStateHealthy, now, now, accountID)
	return err
}

// ClearUnsupportedDeviceRiskStates clears historical 72h freezes caused solely by
// DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE without touching genuine lock/risk freezes.
func (s *Store) ClearUnsupportedDeviceRiskStates(ctx context.Context) (int64, error) {
	now := s.now().UTC()
	res, err := s.execContext(ctx, `UPDATE account_risk_states
		SET state = ?, reason_code = '', reason_detail = '', egress_fingerprint = '', region = '',
			risk_score = 0, frozen_until = NULL, auto_disabled = FALSE, updated_at = ?
		WHERE state = ?`,
		domain.RiskStateHealthy, now, domain.RiskStateFrozenUnsupportedDevice)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return affected, nil
}

func (s *Store) ListFrozenAccountRiskStates(ctx context.Context, now time.Time) ([]domain.AccountRiskState, error) {
	items := []domain.AccountRiskState{}
	rows, err := s.queryContext(ctx, `SELECT account_id, state, reason_code, reason_detail, egress_fingerprint, region, risk_score, frozen_until, auto_disabled, updated_at
		FROM account_risk_states
		WHERE state <> '' AND state <> ? AND (frozen_until IS NULL OR frozen_until > ?)
		ORDER BY updated_at DESC`,
		domain.RiskStateHealthy, now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.AccountRiskState
		var frozenUntil sql.NullTime
		if err := rows.Scan(&item.AccountID, &item.State, &item.ReasonCode, &item.ReasonDetail, &item.EgressFingerprint, &item.Region, &item.RiskScore, &frozenUntil, &item.AutoDisabled, &item.UpdatedAt); err != nil {
			return nil, err
		}
		if frozenUntil.Valid {
			t := frozenUntil.Time.UTC()
			item.FrozenUntil = &t
		}
		item.UpdatedAt = item.UpdatedAt.UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListHealthyAccountRiskUpdatedAt returns the persisted monotonic updated_at
// timestamp for accounts currently marked healthy in account_risk_states so
// lease-holding runtime nodes detect cross-instance unfreezes and reseed plans.
func (s *Store) ListHealthyAccountRiskUpdatedAt(ctx context.Context, accountIDs []int64) (map[int64]time.Time, error) {
	if len(accountIDs) == 0 {
		return nil, nil
	}
	rows, err := s.queryContext(ctx, `SELECT account_id, updated_at
		FROM account_risk_states
		WHERE account_id = ANY($1::bigint[]) AND state = 'healthy'`, accountIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[int64]time.Time)
	for rows.Next() {
		var (
			id        int64
			updatedAt time.Time
		)
		if err := rows.Scan(&id, &updatedAt); err != nil {
			return nil, err
		}
		result[id] = updatedAt.UTC()
	}
	return result, rows.Err()
}

func (s *Store) CountDirectSharedAccounts(ctx context.Context) (int, error) {
	var count int
	err := s.queryRowContext(ctx, `SELECT COUNT(*)
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id
		LEFT JOIN account_proxy_configs ap ON ap.account_id = a.id
		WHERE COALESCE(NULLIF(LOWER(TRIM(ams.mailbox_type)), ''), 'icloud') = 'icloud'
		  AND (ap.account_id IS NULL OR ap.enabled = FALSE OR ap.endpoint_ciphertext = '')`).Scan(&count)
	return count, err
}
