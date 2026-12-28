package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

// Session writers take the account row first, even when no risk row exists yet.
func (s *Store) checkSessionWriteTx(ctx context.Context, tx *sql.Tx, id int64) error {
	var locked bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM account_risk_states WHERE account_id=? AND state=?)`, id, domain.RiskStateFrozenLocked).Scan(&locked); err != nil {
		return err
	}
	if locked {
		return ErrNativeAccountChanged
	}
	return nil
}

// isAccountLockedTx returns true when account_risk_states holds a frozen_locked
// row for id. Using SELECT 1 avoids failing lightweight stub tests that return
// empty result sets for unmocked queries.
func (s *Store) isAccountLockedTx(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	var one int
	err := s.txQueryRowContext(ctx, tx, `SELECT 1 FROM account_risk_states WHERE account_id=? AND state=?`, id, domain.RiskStateFrozenLocked).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) LockAccountAndSyncSessions(ctx context.Context, state domain.AccountRiskState) (bool, error) {
	return s.syncAccountLock(ctx, state.AccountID, &state)
}

func (s *Store) ReconcileLockedAccountSessions(ctx context.Context) ([]int64, error) {
	rows, err := s.queryContext(ctx, `SELECT account_id FROM account_risk_states WHERE state=? ORDER BY account_id`, domain.RiskStateFrozenLocked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	done := ids[:0]
	for _, id := range ids {
		ok, err := s.syncAccountLock(ctx, id, nil)
		if err != nil {
			return done, err
		}
		if ok {
			done = append(done, id)
		}
	}
	return done, nil
}

func (s *Store) syncAccountLock(ctx context.Context, id int64, input *domain.AccountRiskState) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var state domain.AccountRiskState
	var until sql.NullTime
	if input != nil {
		if _, err = s.lockAccountVersionForUpdate(ctx, tx, id); err != nil {
			return false, err
		}
		if err = s.writeRiskState(ctx, tx, *input); err != nil {
			return false, err
		}
		err = s.txQueryRowContext(ctx, tx, `SELECT state,reason_code,reason_detail,frozen_until FROM account_risk_states WHERE account_id=? FOR UPDATE`, id).Scan(&state.State, &state.ReasonCode, &state.ReasonDetail, &until)
	} else {
		err = s.txQueryRowContext(ctx, tx, `SELECT state,frozen_until FROM account_risk_states WHERE account_id=? FOR UPDATE SKIP LOCKED`, id).Scan(&state.State, &until)
	}
	if errors.Is(err, sql.ErrNoRows) || err == nil && state.State != domain.RiskStateFrozenLocked {
		return false, tx.Commit()
	}
	if err != nil {
		return false, err
	}
	if until.Valid {
		state.FrozenUntil = &until.Time
	}
	parked, jobs, err := s.syncLockedAccountSessionsTx(ctx, tx, id, AccountRiskResumeAt(state), s.now().UTC())
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	if parked {
		s.NotifyAliasCreationSchedules()
	}
	if jobs {
		s.notifyAccountJobs()
	}
	return true, nil
}

const revokeWebSession = ` SET authenticated=FALSE,refresh_state='revoked',next_refresh_at=NULL,updated_at=?,projection_source_updated_at=?
 WHERE account_id=? AND (authenticated OR refresh_state IS DISTINCT FROM 'revoked' OR next_refresh_at IS NOT NULL OR projection_source_updated_at IS DISTINCT FROM updated_at)`

func (s *Store) syncLockedAccountSessionsTx(ctx context.Context, tx *sql.Tx, id int64, parkedAt, now time.Time) (bool, bool, error) {
	ns, ms := timestamp(now), deviceFirstMillis(now)
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`UPDATE apple_native_sessions SET status='locked',has_mme_token=FALSE,has_family_token=FALSE,last_error_code='APPLE_ACCOUNT_LOCKED',updated_at=?
    WHERE account_id=? AND (status<>'locked' OR has_mme_token OR has_family_token OR last_error_code<>'APPLE_ACCOUNT_LOCKED')`, []any{ns, id}},
		{`UPDATE apple_account_sessions` + revokeWebSession, []any{ns, ns, id}},
		{`UPDATE apple_web_sessions` + revokeWebSession, []any{ns, ns, id}},
		{`UPDATE apple_aps_devices SET enabled=FALSE,device_registered=FALSE,rotation_reregister_pending=FALSE,connection_state='disconnected',last_error_message='APPLE_ACCOUNT_LOCKED',updated_at=?
    WHERE account_id=? AND (enabled OR device_registered OR rotation_reregister_pending OR connection_state<>'disconnected' OR last_error_message<>'APPLE_ACCOUNT_LOCKED')`, []any{ns, id}},
		{`UPDATE apple_store_sessions SET status='error',last_error_code='APPLE_ACCOUNT_LOCKED',updated_at=? WHERE account_id=? AND (status<>'error' OR last_error_code<>'APPLE_ACCOUNT_LOCKED')`, []any{ns, id}},
		{`UPDATE capability_sessions SET status='revoked',last_error_code='APPLE_ACCOUNT_LOCKED',last_error_message='Apple 账号已被封禁或锁定',next_retry_at=NULL,updated_at=?
    WHERE account_id=? AND (status<>'revoked' OR last_error_code<>'APPLE_ACCOUNT_LOCKED' OR last_error_message<>'Apple 账号已被封禁或锁定' OR next_retry_at IS NOT NULL)`, []any{ms, id}},
		{`UPDATE account_auto_login_states SET status='needs_action',last_error_code='APPLE_ACCOUNT_LOCKED',demanded_at=NULL,next_attempt_at=NULL
    WHERE account_id=? AND (status<>'needs_action' OR last_error_code<>'APPLE_ACCOUNT_LOCKED' OR demanded_at IS NOT NULL OR next_attempt_at IS NOT NULL)`, []any{id}},
		{`UPDATE account_self_heal SET state='manual_required',last_error_code='APPLE_ACCOUNT_LOCKED',next_probe_at=0,probe_token='',probe_started_at=0,updated_at=?
    WHERE account_id=? AND (state<>'manual_required' OR last_error_code<>'APPLE_ACCOUNT_LOCKED' OR next_probe_at<>0 OR probe_token<>'' OR probe_started_at<>0)`, []any{ns, id}},
		{`UPDATE auth_challenges SET status='failed',resolved_at=? WHERE account_id=? AND status='pending'`, []any{ms, id}},
	} {
		if _, err := s.txExecContext(ctx, tx, stmt.q, stmt.args...); err != nil {
			return false, false, err
		}
	}
	res, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='cancelled',last_error_code='APPLE_ACCOUNT_LOCKED',updated_at=?
		WHERE account_id=? AND (status='pending' OR (status='failed' AND (dedupe_key LIKE 'runtime:%' OR dedupe_key LIKE 'runtime-restore:%')))`, ms, id)
	if err != nil {
		return false, false, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return false, false, err
	}
	var raw string
	var next sql.NullInt64
	err = s.txQueryRowContext(ctx, tx, `SELECT planned_at_json,next_run_at FROM alias_creation_schedules WHERE account_id=? AND enabled=TRUE FOR UPDATE`, id).Scan(&raw, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return false, count > 0, nil
	}
	if err != nil {
		return false, false, err
	}
	if strings.TrimSpace(raw) == "" {
		raw = "[]"
	}
	plan, err := decodePlannedAliasCreationTimes(raw)
	if err != nil {
		return false, false, err
	}
	if len(plan) > 0 && !plan[0].Equal(parkedAt) {
		delta := parkedAt.Sub(plan[0])
		for i := range plan {
			plan[i] = plan[i].Add(delta)
		}
		raw, err = encodePlannedAliasCreationTimes(plan)
		if err != nil {
			return false, false, err
		}
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE alias_creation_schedules SET planned_at_json=?,next_run_at=?,last_error='APPLE_ACCOUNT_LOCKED',updated_at=?
   WHERE account_id=? AND enabled=TRUE AND (next_run_at IS DISTINCT FROM ? OR planned_at_json<>? OR last_error<>'APPLE_ACCOUNT_LOCKED')`, raw, timestamp(parkedAt), ns, id, timestamp(parkedAt), raw)
	return !next.Valid || next.Int64 != timestamp(parkedAt), count > 0, err
}
