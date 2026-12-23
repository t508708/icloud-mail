package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

// HMEForwardingSnapshot stores only the forwarding values needed by local views.
type HMEForwardingSnapshot struct {
	AccountID         int64
	IdentityDigest    string
	Known             bool
	Complete          bool
	Source            string
	SelectedForwardTo string
	ForwardToEmails   []string
	RefreshedAt       time.Time
	UpdatedAt         time.Time
}

// HMEForwardingIdentityDigest binds the snapshot to the stable account identity.
// Authentication token rotations do not invalidate it.
func HMEForwardingIdentityDigest(account domain.Account) string {
	value := strings.Join([]string{
		fmt.Sprintf("%d", account.ID),
		domain.NormalizeEmail(account.Email),
		account.LoginID(),
		fmt.Sprintf("%d", account.MailboxConfigVersion),
	}, "\x00")
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *Store) hmeForwardingIdentityTx(ctx context.Context, tx *sql.Tx, accountID int64) (domain.Account, error) {
	account := domain.Account{ID: accountID}
	err := s.txQueryRowContext(ctx, tx, `SELECT a.email,a.apple_login_id,COALESCE(ams.updated_at,0)
		FROM accounts a LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id WHERE a.id=?`, accountID).
		Scan(&account.Email, &account.AppleLoginID, &account.MailboxConfigVersion)
	return account, err
}

// Receive-mode changes retain directory knowledge only when its old identity was current.
func (s *Store) retainHMEForwardingSnapshotTx(ctx context.Context, tx *sql.Tx, before domain.Account) error {
	after, err := s.hmeForwardingIdentityTx(ctx, tx, before.ID)
	if err != nil {
		return err
	}
	if domain.NormalizeEmail(before.Email) != domain.NormalizeEmail(after.Email) || before.LoginID() != after.LoginID() {
		return nil
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE hme_forwarding_snapshots SET identity_digest=? WHERE account_id=? AND identity_digest=?`,
		HMEForwardingIdentityDigest(after), before.ID, HMEForwardingIdentityDigest(before))
	return err
}

func (s *Store) GetHMEForwardingSnapshot(ctx context.Context, accountID int64, identityDigest string) (HMEForwardingSnapshot, error) {
	var snapshot HMEForwardingSnapshot
	var refreshedAt, updatedAt int64
	var targetsJSON string
	var current domain.Account
	current.ID = accountID
	err := s.queryRowContext(ctx, `SELECT h.account_id,h.identity_digest,h.known,h.complete,h.source,h.selected_forward_to,h.forward_to_emails_json,h.refreshed_at,h.updated_at,
		a.email,a.apple_login_id,COALESCE(ams.updated_at,0)
		FROM hme_forwarding_snapshots h JOIN accounts a ON a.id=h.account_id
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		WHERE h.account_id=? AND h.identity_digest=?`, accountID, identityDigest).
		Scan(&snapshot.AccountID, &snapshot.IdentityDigest, &snapshot.Known, &snapshot.Complete, &snapshot.Source,
			&snapshot.SelectedForwardTo, &targetsJSON, &refreshedAt, &updatedAt, &current.Email, &current.AppleLoginID, &current.MailboxConfigVersion)
	if err != nil {
		return HMEForwardingSnapshot{}, err
	}
	if HMEForwardingIdentityDigest(current) != identityDigest {
		return HMEForwardingSnapshot{}, ErrNotFound
	}
	if err := json.Unmarshal([]byte(targetsJSON), &snapshot.ForwardToEmails); err != nil {
		return HMEForwardingSnapshot{}, fmt.Errorf("decode HME forwarding snapshot: %w", err)
	}
	if snapshot.ForwardToEmails == nil {
		snapshot.ForwardToEmails = []string{}
	}
	snapshot.RefreshedAt, snapshot.UpdatedAt = timeFromTimestamp(refreshedAt), timeFromTimestamp(updatedAt)
	return snapshot, nil
}

func (s *Store) SaveHMEForwardingSnapshot(ctx context.Context, snapshot HMEForwardingSnapshot) error {
	if snapshot.AccountID < 1 || len(snapshot.IdentityDigest) != 64 || !snapshot.Known || snapshot.Source != "apple_account" && snapshot.Source != "icloud_web" && snapshot.Source != "apple_native" || snapshot.RefreshedAt.IsZero() {
		return errors.New("invalid HME forwarding snapshot")
	}
	if snapshot.Source == "apple_account" && snapshot.Complete {
		return errors.New("Apple Account forwarding snapshot cannot be complete")
	}
	targetsJSON, err := json.Marshal(snapshot.ForwardToEmails)
	if err != nil {
		return fmt.Errorf("encode HME forwarding targets: %w", err)
	}
	if snapshot.ForwardToEmails == nil {
		targetsJSON = []byte("[]")
	}
	if snapshot.UpdatedAt.IsZero() {
		snapshot.UpdatedAt = s.now()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, snapshot.AccountID); err != nil {
		return err
	}
	var email, appleLoginID string
	var configVersion int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT a.email,a.apple_login_id,COALESCE(ams.updated_at,0)
		FROM accounts a LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id WHERE a.id=?`, snapshot.AccountID).
		Scan(&email, &appleLoginID, &configVersion); err != nil {
		return err
	}
	current := domain.Account{ID: snapshot.AccountID, Email: email, AppleLoginID: appleLoginID, MailboxConfigVersion: configVersion}
	if HMEForwardingIdentityDigest(current) != snapshot.IdentityDigest {
		return ErrCredentialsChanged
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO hme_forwarding_snapshots
		(account_id,identity_digest,known,complete,source,selected_forward_to,forward_to_emails_json,refreshed_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
		identity_digest=excluded.identity_digest,known=excluded.known,complete=excluded.complete,source=excluded.source,
		selected_forward_to=excluded.selected_forward_to,forward_to_emails_json=excluded.forward_to_emails_json,
		refreshed_at=excluded.refreshed_at,updated_at=excluded.updated_at`, snapshot.AccountID, snapshot.IdentityDigest,
		snapshot.Known, snapshot.Complete, snapshot.Source, snapshot.SelectedForwardTo, string(targetsJSON),
		timestamp(snapshot.RefreshedAt), timestamp(snapshot.UpdatedAt))
	if err != nil {
		return err
	}
	return tx.Commit()
}

var _ interface {
	GetHMEForwardingSnapshot(context.Context, int64, string) (HMEForwardingSnapshot, error)
	SaveHMEForwardingSnapshot(context.Context, HMEForwardingSnapshot) error
} = (*Store)(nil)
