package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type StaleCapabilityCandidate struct {
	AccountID      int64
	LatestSourceNs int64
}

const capabilitySessionColumns = `account_id,capability,status,session_revision,device_generation,last_success_at,last_error_code,last_error_message,next_retry_at,created_at,updated_at`

func scanCapabilitySession(row deviceFirstScanner) (CapabilitySession, error) {
	var c CapabilitySession
	var created, updated int64
	var success, retry sql.NullInt64
	err := row.Scan(&c.AccountID, &c.Capability, &c.Status, &c.SessionRevision, &c.DeviceGeneration, &success, &c.LastErrorCode, &c.LastErrorMessage, &retry, &created, &updated)
	c.LastSuccessAt, c.NextRetryAt, c.CreatedAt, c.UpdatedAt = deviceFirstNullTime(success), deviceFirstNullTime(retry), deviceFirstTime(created), deviceFirstTime(updated)
	return c, err
}

func (s *Store) GetCapabilitySession(ctx context.Context, accountID int64, capability string) (CapabilitySession, error) {
	return scanCapabilitySession(s.queryRowContext(ctx, `SELECT `+capabilitySessionColumns+` FROM capability_sessions WHERE account_id=? AND capability=?`, accountID, capability))
}

func (s *Store) ListCapabilitySessions(ctx context.Context, accountID int64) ([]CapabilitySession, error) {
	rows, err := s.queryContext(ctx, `SELECT `+capabilitySessionColumns+` FROM capability_sessions WHERE account_id=? ORDER BY capability`, accountID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []CapabilitySession{}
	for rows.Next() {
		c, err := scanCapabilitySession(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func (s *Store) ListAllCapabilitySessions(ctx context.Context) (map[int64]map[string]CapabilitySession, error) {
	rows, err := s.queryContext(ctx, `SELECT `+capabilitySessionColumns+` FROM capability_sessions`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := make(map[int64]map[string]CapabilitySession)
	for rows.Next() {
		c, err := scanCapabilitySession(rows)
		if err != nil {
			return nil, err
		}
		if result[c.AccountID] == nil {
			result[c.AccountID] = make(map[string]CapabilitySession, 8)
		}
		result[c.AccountID][c.Capability] = c
	}
	return result, rows.Err()
}

const capabilityReconcileInterval = time.Minute

func (s *Store) ListStaleCapabilityAccountIDs(ctx context.Context, now time.Time) ([]StaleCapabilityCandidate, error) {
	if now.IsZero() {
		now = s.now()
	}
	rows, err := s.queryContext(ctx, `SELECT a.id, COALESCE(ams.mailbox_type,'icloud'), COALESCE(a.updated_at,0),
		COALESCE(w.updated_at,0), COALESCE(w.last_validated_at,0), COALESCE(w.next_refresh_at,0),
		COALESCE(m.updated_at,0), COALESCE(m.last_validated_at,0), COALESCE(m.next_refresh_at,0),
		COALESCE(n.updated_at,0), COALESCE(d.updated_at,0), COALESCE(st.updated_at,0),
		COALESCE(p.updated_at,0), COALESCE(p.cert_not_after,0), COALESCE(f.updated_at,0),
		COALESCE((SELECT MAX(cs.updated_at) FROM capability_sessions cs WHERE cs.account_id=a.id), 0),
		COALESCE((SELECT MIN(cs.updated_at) FROM capability_sessions cs WHERE cs.account_id=a.id AND
			(cs.status IN ('ready','refreshing','backoff') OR cs.capability IN ('account_web','icloud_web') AND cs.status IN ('action_required','standby'))), 0),
		(SELECT COUNT(1) FROM capability_sessions cs WHERE cs.account_id=a.id)
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN apple_web_sessions w ON w.account_id=a.id
		LEFT JOIN apple_account_sessions m ON m.account_id=a.id
		LEFT JOIN apple_native_sessions n ON n.account_id=a.id
		LEFT JOIN apple_native_devices d ON d.account_id=a.id
		LEFT JOIN apple_store_sessions st ON st.account_id=a.id
		LEFT JOIN apple_aps_devices p ON p.account_id=a.id
		LEFT JOIN apple_family_snapshots f ON f.account_id=a.id
		WHERE a.enabled=TRUE
		ORDER BY a.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StaleCapabilityCandidate
	for rows.Next() {
		var id, acctUpdated, webUpdated, webValidated, webNextRefresh int64
		var accSessUpdated, accSessValidated, accSessNextRefresh int64
		var nativeUpdated, devUpdated, storeUpdated, apsUpdated, apsCertNotAfter, familyUpdated int64
		var maxCapUpdatedMs, minActiveCapUpdatedMs, capCount int64
		var mailboxType string
		if err := rows.Scan(
			&id, &mailboxType, &acctUpdated,
			&webUpdated, &webValidated, &webNextRefresh,
			&accSessUpdated, &accSessValidated, &accSessNextRefresh,
			&nativeUpdated, &devUpdated, &storeUpdated,
			&apsUpdated, &apsCertNotAfter, &familyUpdated,
			&maxCapUpdatedMs, &minActiveCapUpdatedMs, &capCount,
		); err != nil {
			return nil, err
		}
		if strings.EqualFold(strings.TrimSpace(mailboxType), "custom") {
			continue
		}
		latestChannelNs := max(webUpdated, webValidated, accSessUpdated, accSessValidated, nativeUpdated, devUpdated, storeUpdated, apsUpdated, familyUpdated)
		if latestChannelNs <= 0 && capCount == 0 {
			continue
		}
		latestSourceNs := max(latestChannelNs, acctUpdated)
		deadlineCrossed := false
		for _, deadlineNs := range []int64{webNextRefresh, accSessNextRefresh, apsCertNotAfter} {
			if deadlineNs <= 0 {
				continue
			}
			deadlineAt := timeFromTimestamp(deadlineNs)
			if !deadlineAt.After(now) && (maxCapUpdatedMs <= 0 || !deviceFirstTime(maxCapUpdatedMs).After(deadlineAt)) {
				deadlineCrossed = true
				latestSourceNs = max(latestSourceNs, deadlineNs)
			}
		}
		periodicDue := minActiveCapUpdatedMs > 0 && !now.Before(deviceFirstTime(minActiveCapUpdatedMs).Add(capabilityReconcileInterval))
		if capCount < 8 || maxCapUpdatedMs <= 0 || deadlineCrossed || periodicDue ||
			timeFromTimestamp(latestSourceNs).Truncate(time.Millisecond).After(deviceFirstTime(maxCapUpdatedMs)) {
			out = append(out, StaleCapabilityCandidate{AccountID: id, LatestSourceNs: latestSourceNs})
		}
	}
	return out, rows.Err()
}

func (s *Store) SaveCapabilitySession(ctx context.Context, session CapabilitySession) error {
	tx, err := s.beginDeviceFirstTx(ctx, session.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.saveCapabilitySessionTx(ctx, tx, session); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpsertCapabilitySession(ctx context.Context, lease AccountRuntimeLease, session CapabilitySession) error {
	if session.AccountID != lease.AccountID {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, session.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	if err := s.saveCapabilitySessionTx(ctx, tx, session); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) saveCapabilitySessionTx(ctx context.Context, tx *sql.Tx, c CapabilitySession) error {
	if strings.TrimSpace(c.Capability) == "" || strings.TrimSpace(c.Status) == "" || c.SessionRevision < 0 || c.DeviceGeneration < 0 {
		return ErrDeviceFirstInput
	}
	if c.DeviceGeneration > 0 {
		var valid bool
		if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations WHERE account_id=? AND generation_no=? AND status IN ('candidate','active'))`, c.AccountID, c.DeviceGeneration).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrNotFound
		}
	}
	now := deviceFirstMillis(s.now())
	result, err := s.txExecContext(ctx, tx, `INSERT INTO capability_sessions (`+capabilitySessionColumns+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id,capability) DO UPDATE SET
		status=excluded.status,session_revision=excluded.session_revision,device_generation=excluded.device_generation,
		last_success_at=excluded.last_success_at,last_error_code=excluded.last_error_code,last_error_message=excluded.last_error_message,
		next_retry_at=excluded.next_retry_at,updated_at=excluded.updated_at
		WHERE capability_sessions.session_revision<=excluded.session_revision
		AND capability_sessions.device_generation<=excluded.device_generation`,
		c.AccountID, c.Capability, c.Status, c.SessionRevision, c.DeviceGeneration, deviceFirstNullable(c.LastSuccessAt), c.LastErrorCode, c.LastErrorMessage, deviceFirstNullable(c.NextRetryAt), now, now)
	return deviceFirstAffected(result, err, ErrNotFound)
}
