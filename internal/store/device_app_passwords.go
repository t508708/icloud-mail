package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

var ErrAppPasswordInput = errors.New("invalid application password")

type DeviceAppPassword struct {
	ID                 int64
	AccountID          int64
	Label              string
	MaskedHint         string
	Status             string
	PasswordCiphertext string
	LastVerifiedAt     *time.Time
	CreatedAt          time.Time
	RevokedAt          *time.Time
	KeyID              string
}

func (s *Store) migrateDeviceAppPasswords(ctx context.Context, tx *sql.Tx) error {
	id := "BIGSERIAL PRIMARY KEY"
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS device_app_passwords (
			id ` + id + `, account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			label TEXT NOT NULL, password_ciphertext TEXT NOT NULL, masked_hint TEXT NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('active','revoked')),
			last_verified_at BIGINT, created_at BIGINT NOT NULL, revoked_at BIGINT)`,
		`CREATE INDEX IF NOT EXISTS device_app_passwords_account_status ON device_app_passwords(account_id,status,id)`,
	} {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return err
		}
	}
	return nil
}

func appPasswordHint(secret string) string {
	chars := []rune(strings.TrimSpace(secret))
	if len(chars) <= 4 {
		return "****"
	}
	return "****" + string(chars[len(chars)-4:])
}

func scanDeviceAppPassword(row interface{ Scan(...any) error }) (DeviceAppPassword, error) {
	var item DeviceAppPassword
	var last, created, revoked sql.NullInt64
	if err := row.Scan(&item.ID, &item.AccountID, &item.Label, &item.PasswordCiphertext, &item.MaskedHint, &item.Status, &last, &created, &revoked); err != nil {
		return DeviceAppPassword{}, err
	}
	if last.Valid {
		v := timeFromTimestamp(last.Int64)
		item.LastVerifiedAt = &v
	}
	item.CreatedAt = timeFromTimestamp(created.Int64)
	if revoked.Valid {
		v := timeFromTimestamp(revoked.Int64)
		item.RevokedAt = &v
	}
	if item.PasswordCiphertext != "" {
		if info, err := secure.InspectCiphertextEnvelope(item.PasswordCiphertext); err == nil {
			item.KeyID = info.KeyID
		}
	}
	return item, nil
}

const deviceAppPasswordColumns = `id,account_id,label,password_ciphertext,masked_hint,status,last_verified_at,created_at,revoked_at`

func (s *Store) ListDeviceAppPasswords(ctx context.Context, accountID int64) ([]DeviceAppPassword, error) {
	rows, err := s.queryContext(ctx, `SELECT `+deviceAppPasswordColumns+` FROM device_app_passwords WHERE account_id=? ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]DeviceAppPassword, 0)
	for rows.Next() {
		item, err := scanDeviceAppPassword(rows)
		if err != nil {
			return nil, err
		}
		item.PasswordCiphertext = ""
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) CreateDeviceAppPassword(ctx context.Context, accountID int64, label, secret string, bindIMAP bool) (DeviceAppPassword, error) {
	label, secret = strings.TrimSpace(label), strings.TrimSpace(secret)
	if accountID < 1 || label == "" || !utf8.ValidString(label+secret) || utf8.RuneCountInString(label) > 120 || utf8.RuneCountInString(secret) < 8 || utf8.RuneCountInString(secret) > 128 || strings.ContainsRune(label+secret, 0) || s.rowCipher == nil {
		return DeviceAppPassword{}, ErrAppPasswordInput
	}
	ciphertext, err := s.rowCipher.EncryptAppPassword(accountID, secret)
	if err != nil {
		return DeviceAppPassword{}, err
	}
	now := s.now()
	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return DeviceAppPassword{}, err
	}
	defer tx.Rollback()
	if err := s.lockPoolTx(ctx, tx); err != nil {
		return DeviceAppPassword{}, err
	}
	version, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return DeviceAppPassword{}, err
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, ciphertext); err != nil {
		return DeviceAppPassword{}, err
	}
	state, err := s.readAccountMailboxStateTx(ctx, tx, accountID)
	if err != nil {
		return DeviceAppPassword{}, err
	}
	if state.MailboxType != domain.MailboxTypeICloud {
		return DeviceAppPassword{}, ErrICloudMailboxRequired
	}
	if !state.Enabled {
		return DeviceAppPassword{}, ErrAccountDisabled
	}
	item := DeviceAppPassword{AccountID: accountID, Label: label, Status: "active", MaskedHint: appPasswordHint(secret), CreatedAt: now}
	if err := s.txQueryRowContext(ctx, tx, `INSERT INTO device_app_passwords(account_id,label,password_ciphertext,masked_hint,status,created_at) VALUES(?,?,?,?,?,?) RETURNING id`, accountID, label, ciphertext, item.MaskedHint, item.Status, timestamp(now)).Scan(&item.ID); err != nil {
		return DeviceAppPassword{}, err
	}
	if bindIMAP {
		accountCiphertext, err := s.rowCipher.EncryptAccountPassword(accountID, secret)
		if err != nil {
			return DeviceAppPassword{}, err
		}
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, accountCiphertext); err != nil {
			return DeviceAppPassword{}, err
		}
		if err := s.setDeviceAppPasswordIMAPTx(ctx, tx, accountID, version, accountCiphertext); err != nil {
			return DeviceAppPassword{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return DeviceAppPassword{}, err
	}
	item.PasswordCiphertext = ""
	item.CreatedAt = now
	item.MaskedHint = appPasswordHint(secret)
	if info, err := secure.InspectCiphertextEnvelope(ciphertext); err == nil {
		item.KeyID = info.KeyID
	}
	return item, nil
}

func (s *Store) RevokeDeviceAppPassword(ctx context.Context, accountID, passwordID int64) error {
	if accountID < 1 || passwordID < 1 || s.rowCipher == nil {
		return ErrAppPasswordInput
	}
	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockPoolTx(ctx, tx); err != nil {
		return err
	}
	version, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return err
	}
	var ciphertext string
	if err := s.txQueryRowContext(ctx, tx, `SELECT password_ciphertext FROM device_app_passwords WHERE id=? AND account_id=? AND status='active'`, passwordID, accountID).Scan(&ciphertext); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	now := s.now()
	if _, err := s.txExecContext(ctx, tx, `UPDATE device_app_passwords SET status='revoked',revoked_at=? WHERE id=? AND account_id=? AND status='active'`, timestamp(now), passwordID, accountID); err != nil {
		return err
	}
	var current string
	if err := s.txQueryRowContext(ctx, tx, `SELECT password_ciphertext FROM accounts WHERE id=?`, accountID).Scan(&current); err != nil {
		return err
	}
	bound := false
	if current != "" && s.rowCipher != nil {
		appSecret, appErr := s.rowCipher.DecryptAppPassword(accountID, ciphertext)
		accountSecret, accountErr := s.rowCipher.DecryptAccountPassword(accountID, current)
		if appErr != nil {
			return appErr
		}
		if accountErr != nil {
			return accountErr
		}
		bound = subtle.ConstantTimeCompare([]byte(appSecret), []byte(accountSecret)) == 1
	}
	if bound {
		if err := s.setDeviceAppPasswordIMAPTx(ctx, tx, accountID, version, ""); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Follow the account writer's lock order and invalidate stale sync writers in
// the same transaction as the credential and receiver projections.
func (s *Store) setDeviceAppPasswordIMAPTx(ctx context.Context, tx *sql.Tx, accountID, version int64, ciphertext string) error {
	state, err := s.readAccountMailboxStateTx(ctx, tx, accountID)
	if err != nil {
		return err
	}
	var host string
	var port int
	var receiverID sql.NullInt64
	if err := s.txQueryRowContext(ctx, tx, `SELECT imap_host,imap_port,receiver_id FROM accounts WHERE id=?`, accountID).Scan(&host, &port, &receiverID); err != nil {
		return err
	}
	if host == "" {
		host = domain.DefaultIMAPHost
	}
	if port == 0 {
		port = domain.DefaultIMAPPort
	}
	username := state.IMAPUsername
	if username == "" {
		username = state.Email
	}
	if ciphertext != "" && (state.MailboxType != domain.MailboxTypeICloud || domain.UsesForwardedICloudIMAP(domain.Account{Email: state.Email, IMAPHost: host, IMAPPort: port, IMAPUsername: username, MailboxType: state.MailboxType})) {
		return ErrICloudMailboxRequired
	}
	if receiverID.Valid {
		if err := s.receiverAvailableTx(ctx, tx, accountID, receiverID.Int64); err != nil {
			return err
		}
		var shared bool
		var owner sql.NullInt64
		if err := s.txQueryRowContext(ctx, tx, `SELECT shared,owner_account_id FROM mail_receivers WHERE id=?`, receiverID.Int64).Scan(&shared, &owner); err != nil {
			return err
		}
		if shared || owner.Valid && owner.Int64 != accountID {
			return ErrReceiverInUse
		}
	}
	next, err := s.nextAccountVersion(version)
	if err != nil {
		return err
	}
	mode := domain.ReceiveModeIMAP
	if ciphertext == "" {
		mode = domain.ReceiveModeNone
		if receiverID.Valid {
			if _, err := s.txExecContext(ctx, tx, `UPDATE mail_receivers SET password_ciphertext='',enabled=FALSE,updated_at=? WHERE id=?`, next, receiverID.Int64); err != nil {
				return err
			}
		}
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM imap_sync_states WHERE account_id=?`, accountID); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM alias_imap_sync_states WHERE alias_id IN (SELECT id FROM aliases WHERE account_id=?)`, accountID); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `
		UPDATE aliases
		SET last_sync_status=?, last_sync_error='', last_synced_at=NULL, updated_at=?
		WHERE account_id=?
		  AND NOT (enabled = FALSE AND last_sync_error = ?)`,
		domain.SyncStatusPending, next, accountID, domain.AppleAliasConfirmationPending); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET password_ciphertext=?,receive_mode=?,imap_host=?,imap_port=?,imap_username=?,updated_at=?,last_sync_status=?,last_sync_error='',last_synced_at=NULL WHERE id=?`, ciphertext, mode, host, port, username, next, domain.SyncStatusPending, accountID); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_mailbox_settings SET updated_at=? WHERE account_id=?`, next, accountID); err != nil {
		return err
	}
	if err := s.saveAccountReceiveModeTx(ctx, tx, accountID, mode, next); err != nil {
		return err
	}
	if err := s.syncAccountReceiverTx(ctx, tx, accountID, mode, host, port, username, ciphertext, nil); err != nil {
		return err
	}
	if ciphertext != "" {
		if err := s.resetSelfHealTx(ctx, tx, accountID, "app_password_bound", s.now().UTC()); err != nil {
			return err
		}
	}
	return nil
}
