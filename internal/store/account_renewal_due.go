package store

import (
	"context"
	"time"
)

// ListDueAppleAccountSessionIDs reads only persisted deadlines; the caller
// opens encrypted material after taking the individual account operation lock.
func (s *Store) ListDueAppleAccountSessionIDs(ctx context.Context, now time.Time, limit int, after int64) ([]int64, error) {
	if limit <= 0 || limit > 128 {
		limit = 128
	}
	rows, err := s.queryContext(ctx, `SELECT DISTINCT due.account_id FROM (
		SELECT account_id FROM apple_account_sessions WHERE next_refresh_at IS NOT NULL AND next_refresh_at<=?
		AND projection_source_updated_at=updated_at AND authenticated=TRUE AND refresh_state IN ('healthy','retry_wait')
		UNION ALL
		SELECT account_id FROM apple_web_sessions WHERE next_refresh_at IS NOT NULL AND next_refresh_at<=?
		AND projection_source_updated_at=updated_at AND refresh_state IN ('healthy','retry_wait')
		AND NOT EXISTS(SELECT 1 FROM apple_account_sessions current_account WHERE current_account.account_id=apple_web_sessions.account_id)
	) due JOIN accounts a ON a.id=due.account_id
	LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
	WHERE a.enabled=TRUE AND COALESCE(ams.mailbox_type,'icloud')='icloud'
	AND due.account_id>? ORDER BY due.account_id LIMIT ?`, timestamp(now), timestamp(now), after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListDueICloudWebKeepAliveIDs returns enabled iCloud accounts whose
// authenticated iCloud Web session has not been validated since staleBefore.
func (s *Store) ListDueICloudWebKeepAliveIDs(ctx context.Context, staleBefore time.Time, limit int, after int64) ([]int64, error) {
	if limit <= 0 || limit > 128 {
		limit = 128
	}
	rows, err := s.queryContext(ctx, `SELECT w.account_id
		FROM apple_web_sessions w
		JOIN accounts a ON a.id=w.account_id
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN alias_creation_schedules acs ON acs.account_id=a.id
		WHERE a.enabled=TRUE AND COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND w.authenticated=TRUE
		AND COALESCE(w.last_validated_at, w.updated_at)<=?
		AND (
			LOWER(TRIM(COALESCE(a.receive_mode,'')))='webmail'
			OR COALESCE(acs.enabled, FALSE)=TRUE
			OR EXISTS (
				SELECT 1 FROM account_auto_login_states als
				JOIN account_auto_login_configs alc ON alc.account_id=als.account_id AND alc.revision=als.config_revision
				WHERE als.account_id=a.id AND als.channel='icloud_web' AND alc.enabled=TRUE AND als.demanded_at IS NOT NULL
			)
		)
		AND w.account_id>?
		ORDER BY w.account_id LIMIT ?`, timestamp(staleBefore), after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListStandbyWebHealCandidateIDs finds enabled iCloud accounts with an
// available automatic-login source and a healthy native session whose standby Web
// channels (account_web / icloud_web) are unauthenticated, stale (>= 48h),
// or degraded in capability_sessions, excluding channels currently in flight,
// in retry backoff, or paused in terminal needs_action.
func (s *Store) ListStandbyWebHealCandidateIDs(ctx context.Context, now, staleBefore time.Time, limit int, after int64) ([]int64, error) {
	if limit <= 0 || limit > 64 {
		limit = 16
	}
	nowNs := timestamp(now)
	staleNs := timestamp(staleBefore)
	staleMs := deviceFirstMillis(staleBefore)
	rows, err := s.queryContext(ctx, `SELECT a.id
		FROM accounts a
		JOIN account_auto_login_configs c ON c.account_id=a.id
		JOIN apple_native_sessions ns ON ns.account_id=a.id
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN alias_creation_schedules acs ON acs.account_id=a.id
		LEFT JOIN apple_account_sessions m ON m.account_id=a.id
		LEFT JOIN apple_web_sessions w ON w.account_id=a.id
		LEFT JOIN capability_sessions cs_acc ON cs_acc.account_id=a.id AND cs_acc.capability='account_web'
		LEFT JOIN capability_sessions cs_web ON cs_web.account_id=a.id AND cs_web.capability='icloud_web'
		LEFT JOIN account_auto_login_states als_acc ON als_acc.account_id=a.id AND als_acc.channel='apple_account' AND als_acc.config_revision=c.revision
		LEFT JOIN account_auto_login_states als_web ON als_web.account_id=a.id AND als_web.channel='icloud_web' AND als_web.config_revision=c.revision
		WHERE a.enabled=TRUE
		AND COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND (LOWER(TRIM(COALESCE(a.receive_mode,'')))='webmail' OR COALESCE(acs.enabled, FALSE)=TRUE)
		AND c.enabled=TRUE
		AND c.code_source IN ('trusted_device_local','external_url')
		AND c.credentials_ciphertext<>''
		AND ns.status='authenticated'
		AND a.id>?
		AND (
			(
				(m.account_id IS NULL OR m.authenticated=FALSE OR COALESCE(m.last_validated_at, m.updated_at)<=?
				 OR (cs_acc.account_id IS NOT NULL AND (cs_acc.status IN ('standby','action_required','revoked','backoff') OR COALESCE(cs_acc.last_success_at,0)<=?)))
				AND (als_acc.account_id IS NULL OR (
					als_acc.status NOT IN ('logging_in','waiting_code')
					AND (als_acc.status<>'needs_action' OR als_acc.last_error_code NOT IN ('ACCOUNT_LOCKED','INVALID_CREDENTIALS','AUTH_REQUIRED'))
					AND (als_acc.next_attempt_at IS NULL OR als_acc.next_attempt_at<=?)
				))
			)
			OR (
				(w.account_id IS NULL OR w.authenticated=FALSE OR COALESCE(w.last_validated_at, w.updated_at)<=?
				 OR (cs_web.account_id IS NOT NULL AND (cs_web.status IN ('standby','action_required','revoked','backoff') OR COALESCE(cs_web.last_success_at,0)<=?)))
				AND (als_web.account_id IS NULL OR (
					als_web.status NOT IN ('logging_in','waiting_code')
					AND (als_web.status<>'needs_action' OR als_web.last_error_code NOT IN ('ACCOUNT_LOCKED','INVALID_CREDENTIALS','AUTH_REQUIRED'))
					AND (als_web.next_attempt_at IS NULL OR als_web.next_attempt_at<=?)
				))
			)
		)
		ORDER BY a.id LIMIT ?`,
		after,
		staleNs, staleMs, nowNs,
		staleNs, staleMs, nowNs,
		limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
