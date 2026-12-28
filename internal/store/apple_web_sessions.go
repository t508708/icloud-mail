package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type WebKeepaliveSummary struct {
	ActiveCount     int64
	TotalCount      int64
	PendingAccounts []WebKeepalivePendingAccount
}

type WebKeepalivePendingAccount struct {
	AccountID       int64      `json:"account_id"`
	Name            string     `json:"name"`
	Email           string     `json:"email"`
	Authenticated   bool       `json:"authenticated"`
	RefreshState    string     `json:"refresh_state"`
	NextRefreshAt   *time.Time `json:"next_refresh_at"`
	LastValidatedAt *time.Time `json:"last_validated_at"`
	Reason          string     `json:"reason"`
}

func (s *Store) WebKeepaliveSummary(ctx context.Context, now time.Time) (WebKeepaliveSummary, error) {
	result := WebKeepaliveSummary{PendingAccounts: []WebKeepalivePendingAccount{}}
	rows, err := s.queryContext(ctx, `SELECT a.id,a.name,a.email,w.authenticated,w.refresh_state,w.next_refresh_at,w.last_validated_at FROM apple_web_sessions w JOIN accounts a ON a.id=w.account_id WHERE a.enabled=TRUE ORDER BY a.id`)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var item WebKeepalivePendingAccount
		var next, last sql.NullInt64
		if err := rows.Scan(&item.AccountID, &item.Name, &item.Email, &item.Authenticated, &item.RefreshState, &next, &last); err != nil {
			return result, err
		}
		item.NextRefreshAt, item.LastValidatedAt = timePtr(next), timePtr(last)
		result.TotalCount++
		switch item.RefreshState {
		case "retry_wait", "degraded", "login_required", "decrypt_error", "revoked", "rejected", "refresh_rejected":
			item.Reason = item.RefreshState
		default:
			if !item.Authenticated {
				item.Reason = "unauthenticated"
			} else if item.NextRefreshAt != nil && !item.NextRefreshAt.After(now) {
				item.Reason = "refresh_due"
			}
		}
		if item.Reason == "" {
			result.ActiveCount++
		} else {
			result.PendingAccounts = append(result.PendingAccounts, item)
		}
	}
	return result, rows.Err()
}

// SaveAppleWebSessionIfCurrent updates an existing checkpoint atomically. It
// never recreates a deleted session or replaces a newer writer's checkpoint.
func (s *Store) SaveAppleWebSessionIfCurrent(ctx context.Context, account domain.Account, expected, next domain.AppleWebSession) (domain.AppleWebSession, error) {
	if account.ID < 1 || expected.AccountID != account.ID || next.AccountID != account.ID || !expected.Authenticated || !next.Authenticated || strings.TrimSpace(next.Ciphertext) == "" || !strings.EqualFold(next.AppleID, expected.AppleID) {
		return domain.AppleWebSession{}, ErrNativeAccountChanged
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	defer func() { _ = tx.Rollback() }()
	version, err := s.lockAccountVersionForUpdate(ctx, tx, account.ID)
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	if err = s.checkSessionWriteTx(ctx, tx, account.ID); err != nil {
		return domain.AppleWebSession{}, err
	}
	if version != timestamp(account.UpdatedAt) {
		return domain.AppleWebSession{}, ErrNativeAccountChanged
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, next.Ciphertext); err != nil {
		return domain.AppleWebSession{}, err
	}
	var current domain.Account
	if err = s.txQueryRowContext(ctx, tx, `SELECT email,apple_login_id,imap_username,enabled FROM accounts WHERE id=?`, account.ID).Scan(&current.Email, &current.AppleLoginID, &current.IMAPUsername, &current.Enabled); err != nil {
		return domain.AppleWebSession{}, err
	}
	state, err := s.readAccountMailboxStateTx(ctx, tx, account.ID)
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	current.MailboxType = state.MailboxType
	if !current.Enabled || domain.NormalizeMailboxType(current.MailboxType) != domain.MailboxTypeICloud || domain.NormalizeEmail(current.Email) != domain.NormalizeEmail(account.Email) || current.LoginID() != account.LoginID() || current.LoginID() != domain.NormalizeEmail(next.AppleID) || current.IMAPUsername != account.IMAPUsername {
		return domain.AppleWebSession{}, ErrNativeAccountChanged
	}
	now := timestamp(s.now())
	result, err := s.txExecContext(ctx, tx, `UPDATE apple_web_sessions SET session_ciphertext=?,apple_id=?,region=?,authenticated=?,last_validated_at=?,updated_at=?,next_refresh_at=?,refresh_state=?,projection_source_updated_at=? WHERE account_id=? AND session_ciphertext=? AND apple_id=? AND region=? AND authenticated=? AND created_at=? AND updated_at=? AND (last_validated_at=? OR (last_validated_at IS NULL AND ?))`, next.Ciphertext, sanitizePostgresText(next.AppleID), sanitizePostgresText(next.Region), next.Authenticated, nullableTimestamp(next.LastValidatedAt), now, nullableTimestamp(next.NextRefreshAt), sanitizePostgresText(next.RefreshState), now, account.ID, expected.Ciphertext, expected.AppleID, expected.Region, expected.Authenticated, timestamp(expected.CreatedAt), timestamp(expected.UpdatedAt), nullableTimestamp(expected.LastValidatedAt), expected.LastValidatedAt == nil)
	if err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("update current Apple Web session: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	if n != 1 {
		return domain.AppleWebSession{}, ErrNativeAccountChanged
	}
	saved, err := scanAppleSessionProjection(s.txQueryRowContext(ctx, tx, `SELECT `+appleSessionProjectionColumns+` FROM apple_web_sessions WHERE account_id=?`, account.ID))
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	if err = tx.Commit(); err != nil {
		return domain.AppleWebSession{}, err
	}
	return saved, nil
}

// ExpireAppleWebSessionIfCurrent atomically transitions an authenticated Web session
// to unauthenticated (preserving its TrustToken envelope) only if the stored row still
// matches every field of expected. Returns changed=false without modifying the row if a
// concurrent login or checkpoint write has already replaced it.
func (s *Store) ExpireAppleWebSessionIfCurrent(ctx context.Context, expected, next domain.AppleWebSession) (bool, error) {
	if expected.AccountID < 1 || next.AccountID != expected.AccountID || !expected.Authenticated || next.Authenticated || strings.TrimSpace(next.Ciphertext) == "" {
		return false, nil
	}
	now := timestamp(s.now())
	result, err := s.execContext(ctx,
		`UPDATE apple_web_sessions SET session_ciphertext=?,apple_id=?,region=?,authenticated=?,last_validated_at=?,updated_at=?,next_refresh_at=?,refresh_state=?,projection_source_updated_at=? WHERE account_id=? AND session_ciphertext=? AND apple_id=? AND region=? AND authenticated=? AND created_at=? AND updated_at=? AND (last_validated_at=? OR (last_validated_at IS NULL AND ?))`,
		next.Ciphertext, sanitizePostgresText(next.AppleID), sanitizePostgresText(next.Region), false, nullableTimestamp(next.LastValidatedAt), now, nullableTimestamp(next.NextRefreshAt), sanitizePostgresText(next.RefreshState), now,
		expected.AccountID, expected.Ciphertext, expected.AppleID, expected.Region, expected.Authenticated, timestamp(expected.CreatedAt), timestamp(expected.UpdatedAt), nullableTimestamp(expected.LastValidatedAt), expected.LastValidatedAt == nil,
	)
	if err != nil {
		return false, fmt.Errorf("expire current Apple Web session: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// DeleteAppleWebSessionIfCurrent atomically deletes an authenticated Web session
// (when no TrustToken is present) only if the stored row still matches expected.
func (s *Store) DeleteAppleWebSessionIfCurrent(ctx context.Context, expected domain.AppleWebSession) (bool, error) {
	if expected.AccountID < 1 || !expected.Authenticated || strings.TrimSpace(expected.Ciphertext) == "" {
		return false, nil
	}
	result, err := s.execContext(ctx,
		`DELETE FROM apple_web_sessions WHERE account_id=? AND session_ciphertext=? AND apple_id=? AND region=? AND authenticated=? AND created_at=? AND updated_at=? AND (last_validated_at=? OR (last_validated_at IS NULL AND ?))`,
		expected.AccountID, expected.Ciphertext, expected.AppleID, expected.Region, expected.Authenticated, timestamp(expected.CreatedAt), timestamp(expected.UpdatedAt), nullableTimestamp(expected.LastValidatedAt), expected.LastValidatedAt == nil,
	)
	if err != nil {
		return false, fmt.Errorf("delete current Apple Web session: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
