package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const appleWebSessionColumns = `account_id, session_ciphertext, apple_id, region, authenticated, last_validated_at, created_at, updated_at`
const appleSessionProjectionColumns = appleWebSessionColumns + `, next_refresh_at, refresh_state, projection_source_updated_at`
const appleWebSessionTable = "apple_web_sessions"
const appleAccountSessionTable = "apple_account_sessions"

// The two channels share metadata shape, but their persisted sessions are independent.
func (s *Store) upsertAppleSession(ctx context.Context, v domain.AppleWebSession, table string) (domain.AppleWebSession, error) {
	if v.AccountID < 1 {
		return domain.AppleWebSession{}, fmt.Errorf("upsert apple session: account id must be positive")
	}
	if strings.TrimSpace(v.Ciphertext) == "" {
		return domain.AppleWebSession{}, fmt.Errorf("upsert apple session: ciphertext is empty")
	}
	appleID := strings.TrimSpace(sanitizePostgresText(v.AppleID))
	if appleID == "" {
		return domain.AppleWebSession{}, fmt.Errorf("upsert apple session: apple id is empty")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("begin apple session upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, v.AccountID); err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("lock account for apple session upsert: %w", err)
	}
	if err = s.checkSessionWriteTx(ctx, tx, v.AccountID); err != nil {
		return domain.AppleWebSession{}, err
	}
	state, err := s.readAccountMailboxStateTx(ctx, tx, v.AccountID)
	if err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("read account for apple session upsert: %w", err)
	}
	if state.MailboxType != domain.MailboxTypeICloud {
		return domain.AppleWebSession{}, ErrICloudMailboxRequired
	}
	var identity domain.Account
	if err := s.txQueryRowContext(ctx, tx, `SELECT email,apple_login_id FROM accounts WHERE id=?`, v.AccountID).
		Scan(&identity.Email, &identity.AppleLoginID); err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("read Apple login identity for session upsert: %w", err)
	}
	if domain.NormalizeEmail(appleID) != identity.LoginID() {
		return domain.AppleWebSession{}, ErrNativeAccountChanged
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, v.Ciphertext); err != nil {
		return domain.AppleWebSession{}, err
	}
	now := s.now()
	q := fmt.Sprintf(`INSERT INTO %s(
		account_id, session_ciphertext, apple_id, region, authenticated,
		last_validated_at, created_at, updated_at,
		next_refresh_at, refresh_state, projection_source_updated_at
	) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(account_id) DO UPDATE SET
		session_ciphertext = excluded.session_ciphertext,
		apple_id = excluded.apple_id,
		region = excluded.region,
		authenticated = excluded.authenticated,
		last_validated_at = excluded.last_validated_at,
		updated_at = excluded.updated_at,
		next_refresh_at = excluded.next_refresh_at,
		refresh_state = excluded.refresh_state,
		projection_source_updated_at = excluded.projection_source_updated_at`, table)
	if _, err = s.txExecContext(ctx, tx, q, v.AccountID, v.Ciphertext, appleID, strings.TrimSpace(sanitizePostgresText(v.Region)), v.Authenticated, nullableTimestamp(v.LastValidatedAt), timestamp(now), timestamp(now), nullableTimestamp(v.NextRefreshAt), sanitizePostgresText(v.RefreshState), timestamp(now)); err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("upsert apple session: %w", err)
	}
	saved, err := scanAppleSessionProjection(s.txQueryRowContext(ctx, tx, fmt.Sprintf("SELECT %s FROM %s WHERE account_id = ?", appleSessionProjectionColumns, table), v.AccountID))
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	if err = tx.Commit(); err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("commit apple session upsert: %w", err)
	}
	return saved, nil
}
func (s *Store) UpsertAppleWebSession(c context.Context, v domain.AppleWebSession) (domain.AppleWebSession, error) {
	return s.upsertAppleSession(c, v, appleWebSessionTable)
}
func (s *Store) UpsertAppleAccountSession(c context.Context, v domain.AppleWebSession) (domain.AppleWebSession, error) {
	return s.upsertAppleSession(c, v, appleAccountSessionTable)
}
func (s *Store) getAppleSession(c context.Context, id int64, t string) (domain.AppleWebSession, error) {
	return scanAppleSessionProjection(s.queryRowContext(c, fmt.Sprintf("SELECT %s FROM %s WHERE account_id = ?", appleSessionProjectionColumns, t), id))
}
func (s *Store) GetAppleWebSession(c context.Context, id int64) (domain.AppleWebSession, error) {
	return s.getAppleSession(c, id, appleWebSessionTable)
}
func (s *Store) GetAppleAccountSession(c context.Context, id int64) (domain.AppleWebSession, error) {
	return s.getAppleSession(c, id, appleAccountSessionTable)
}
func (s *Store) deleteAppleSession(c context.Context, id int64, t, l string) error {
	r, e := s.execContext(c, fmt.Sprintf("DELETE FROM %s WHERE account_id = ?", t), id)
	if e != nil {
		return fmt.Errorf("delete %s: %w", l, e)
	}
	return requireAffected(r, l)
}
func (s *Store) DeleteAppleWebSession(c context.Context, id int64) error {
	return s.deleteAppleSession(c, id, appleWebSessionTable, "apple web session")
}
func (s *Store) DeleteAppleAccountSession(c context.Context, id int64) error {
	return s.deleteAppleSession(c, id, appleAccountSessionTable, "apple account session")
}
func scanAppleSessionProjection(x rowScanner) (domain.AppleWebSession, error) {
	return scanAppleSession(x, true)
}

func scanAppleSession(x rowScanner, projection bool) (domain.AppleWebSession, error) {
	var v domain.AppleWebSession
	var a bool
	var lv, next sql.NullInt64
	var cr, up, source int64
	fields := []any{&v.AccountID, &v.Ciphertext, &v.AppleID, &v.Region, &a, &lv, &cr, &up}
	if projection {
		fields = append(fields, &next, &v.RefreshState, &source)
	}
	if e := x.Scan(fields...); e != nil {
		if e == sql.ErrNoRows {
			return v, ErrNotFound
		}
		return v, fmt.Errorf("scan apple web session: %w", e)
	}
	v.Authenticated = a
	v.LastValidatedAt = timePtr(lv)
	v.CreatedAt = timeFromTimestamp(cr)
	v.UpdatedAt = timeFromTimestamp(up)
	v.NextRefreshAt = timePtr(next)
	if source != 0 {
		v.ProjectionSourceUpdatedAt = timeFromTimestamp(source)
	}
	return v, nil
}

func appleSessionTableForChannel(channel string) (string, error) {
	switch channel {
	case "account_web":
		return appleAccountSessionTable, nil
	case "icloud_web":
		return appleWebSessionTable, nil
	default:
		return "", fmt.Errorf("unknown Apple session channel %q", channel)
	}
}

// ListAppleSessionProjectionCandidates returns a bounded batch of stale or
// incomplete local projections without opening any encrypted envelope.
func (s *Store) ListAppleSessionProjectionCandidates(ctx context.Context, channel string, limit int, afterAccountID int64) ([]domain.AppleWebSession, error) {
	table, err := appleSessionTableForChannel(channel)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 32 {
		limit = 32
	}
	rows, err := s.queryContext(ctx, `SELECT `+appleSessionProjectionColumns+` FROM `+table+`
		WHERE EXISTS (SELECT 1 FROM accounts a WHERE a.id=`+table+`.account_id AND a.enabled=TRUE)
		AND account_id > ? AND (projection_source_updated_at != updated_at OR refresh_state = '')
		ORDER BY account_id LIMIT ?`, afterAccountID, limit)
	if err != nil {
		return nil, fmt.Errorf("list Apple session projection candidates: %w", err)
	}
	defer rows.Close()
	result := make([]domain.AppleWebSession, 0, limit)
	for rows.Next() {
		value, err := scanAppleSessionProjection(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

// UpdateAppleSessionProjectionIfCurrent leaves the original checkpoint fields
// intact and discards work derived from a replaced encrypted envelope.
func (s *Store) UpdateAppleSessionProjectionIfCurrent(ctx context.Context, channel string, expected domain.AppleWebSession, next *time.Time, state string) (bool, error) {
	table, err := appleSessionTableForChannel(channel)
	if err != nil {
		return false, err
	}
	result, err := s.execContext(ctx, `UPDATE `+table+` SET next_refresh_at=?, refresh_state=?, projection_source_updated_at=?
		WHERE account_id=? AND updated_at=? AND session_ciphertext=?
		  AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=`+table+`.account_id AND rs.state='frozen_locked')`,
		nullableTimestamp(next), sanitizePostgresText(state), timestamp(expected.UpdatedAt), expected.AccountID, timestamp(expected.UpdatedAt), expected.Ciphertext)
	if err != nil {
		return false, fmt.Errorf("update Apple session projection: %w", err)
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
