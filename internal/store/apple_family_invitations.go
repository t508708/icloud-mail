package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type FamilyInvitation struct {
	ID                 string
	OwnerAdminID       int64
	OrganizerAccountID int64
	TargetAccountID    int64
	TargetEmailHash    string
	TargetEmail        string
	OrganizerEmail     string
	Status             string
	CreatedAt          time.Time
	ExpiresAt          time.Time
}

func (s *Store) ExpireFamilyInvitations(ctx context.Context, now time.Time) error {
	_, err := s.execContext(ctx, `UPDATE apple_family_invitations
		SET status='expired', encrypted_invite_code='' WHERE status='pending' AND expires_at<=?`, timestamp(now))
	return err
}

func (s *Store) SaveFamilyInvitation(ctx context.Context, row FamilyInvitation, ciphertext string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, ciphertext); err != nil {
		return err
	}
	if err := s.lockFamilyInvitationAccounts(ctx, tx, row.OrganizerAccountID, row.TargetAccountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrNativeAccountChanged
		}
		return err
	}
	result, err := s.txExecContext(ctx, tx, `INSERT INTO apple_family_invitations
		(id, owner_admin_id, organizer_account_id, target_account_id, target_email_hash,
		 encrypted_invite_code, status, created_at, expires_at)
		SELECT ?, ?, a.id, b.id, ?, ?, 'pending', ?, ?
		FROM accounts a JOIN accounts b ON b.id=? AND LOWER(b.email)=LOWER(?) AND b.enabled=TRUE
		WHERE a.id=? AND LOWER(a.email)=LOWER(?) AND a.enabled=TRUE`,
		row.ID, row.OwnerAdminID, row.TargetEmailHash, ciphertext, timestamp(now), timestamp(row.ExpiresAt),
		row.TargetAccountID, row.TargetEmail, row.OrganizerAccountID, row.OrganizerEmail)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return ErrNativeAccountChanged
	}
	return tx.Commit()
}

func (s *Store) lockFamilyInvitationAccounts(ctx context.Context, tx *sql.Tx, first, second int64) error {
	if first > second {
		first, second = second, first
	}
	// Lock account rows before invitation rows, matching account identity edits.
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, first); err != nil {
		return err
	}
	if second != first {
		if _, err := s.lockAccountVersionForUpdate(ctx, tx, second); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ListPendingFamilyInvitations(ctx context.Context, accountID, adminID int64, now time.Time) ([]FamilyInvitation, error) {
	rows, err := s.queryContext(ctx, `SELECT i.id,i.organizer_account_id,i.target_account_id,a.email,b.email,i.created_at,i.expires_at
		FROM apple_family_invitations i
		JOIN accounts a ON a.id=i.organizer_account_id AND a.enabled=TRUE
		JOIN accounts b ON b.id=i.target_account_id AND b.enabled=TRUE
		WHERE (i.organizer_account_id=? OR i.target_account_id=?) AND i.owner_admin_id=?
		AND i.status='pending' AND i.consumed_at IS NULL AND i.expires_at>? ORDER BY i.created_at DESC, i.id`, accountID, accountID, adminID, timestamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []FamilyInvitation{}
	for rows.Next() {
		var row FamilyInvitation
		var createdAt, expiresAt int64
		if err := rows.Scan(&row.ID, &row.OrganizerAccountID, &row.TargetAccountID, &row.OrganizerEmail, &row.TargetEmail, &createdAt, &expiresAt); err != nil {
			return nil, err
		}
		row.CreatedAt = timeFromTimestamp(createdAt)
		row.Status, row.ExpiresAt = "pending", timeFromTimestamp(expiresAt)
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) ConsumeFamilyInvitation(ctx context.Context, id string, accountID, adminID int64, emailHash string, now time.Time) (FamilyInvitation, string, error) {
	var organizerID int64
	// Discover the account lock set without holding an invitation row lock.
	// The write predicate binds this organizer again after the account locks.
	err := s.queryRowContext(ctx, `SELECT organizer_account_id FROM apple_family_invitations
		WHERE id=? AND target_account_id=? AND owner_admin_id=? AND target_email_hash=?`,
		id, accountID, adminID, emailHash).Scan(&organizerID)
	if errors.Is(err, sql.ErrNoRows) {
		return FamilyInvitation{}, "", ErrNotFound
	}
	if err != nil {
		return FamilyInvitation{}, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FamilyInvitation{}, "", err
	}
	defer tx.Rollback()
	if err := s.lockFamilyInvitationAccounts(ctx, tx, organizerID, accountID); err != nil {
		return FamilyInvitation{}, "", err
	}
	const predicate = `id=? AND target_account_id=? AND owner_admin_id=?
		AND target_email_hash=? AND expires_at>? AND organizer_account_id=? AND status='pending' AND consumed_at IS NULL AND encrypted_invite_code<>''
		AND EXISTS (SELECT 1 FROM accounts WHERE accounts.id=apple_family_invitations.organizer_account_id AND enabled=TRUE)
		AND EXISTS (SELECT 1 FROM accounts WHERE accounts.id=apple_family_invitations.target_account_id AND enabled=TRUE)`
	row := FamilyInvitation{ID: id, TargetAccountID: accountID, OwnerAdminID: adminID, TargetEmailHash: emailHash}
	var ciphertext string
	var createdAt, expiresAt int64
	err = s.txQueryRowContext(ctx, tx, `UPDATE apple_family_invitations SET consumed_at=? WHERE `+predicate+
		` RETURNING organizer_account_id,encrypted_invite_code,created_at,expires_at`, timestamp(now), id, accountID, adminID, emailHash, timestamp(now), organizerID).
		Scan(&row.OrganizerAccountID, &ciphertext, &createdAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return FamilyInvitation{}, "", ErrNotFound
	}
	if err != nil {
		return FamilyInvitation{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return FamilyInvitation{}, "", err
	}
	row.CreatedAt, row.ExpiresAt = timeFromTimestamp(createdAt), timeFromTimestamp(expiresAt)
	return row, ciphertext, nil
}

// ReleaseFamilyInvitationClaim makes a failed remote acceptance retryable while
// retaining the invitation ciphertext until the final accepted transition.
func (s *Store) ReleaseFamilyInvitationClaim(ctx context.Context, id string) error {
	_, err := s.execContext(ctx, `UPDATE apple_family_invitations
		SET consumed_at=NULL WHERE id=? AND status='pending' AND consumed_at IS NOT NULL AND expires_at>?`, id, timestamp(s.now()))
	return err
}

func (s *Store) MarkFamilyInvitationAccepted(ctx context.Context, id string) error {
	_, err := s.execContext(ctx, `UPDATE apple_family_invitations SET status='accepted',encrypted_invite_code=''
		WHERE id=? AND consumed_at IS NOT NULL AND status IN ('pending','failed')`, id)
	return err
}
