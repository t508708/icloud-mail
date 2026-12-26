package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"icloud-api/internal/domain"
)

type MailReceiver = domain.MailReceiver
type ForwardRoute = domain.ForwardRoute

var ErrReceiverInUse = errors.New("mail receiver is already bound")
var ErrReceiverDisabled = errors.New("mail receiver is disabled")
var ErrForwardRouteState = errors.New("invalid forward route state")

func (s *Store) migrateMailReceivers(ctx context.Context, tx *sql.Tx) error {
	id := "BIGSERIAL PRIMARY KEY"
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS mail_receivers (
		id ` + id + `, name TEXT NOT NULL DEFAULT '', email TEXT NOT NULL DEFAULT '',
		receiver_type TEXT NOT NULL CHECK(receiver_type IN ('imap','webmail')),
		source_version BIGINT NOT NULL DEFAULT 1 CHECK(source_version > 0),
		owner_account_id BIGINT REFERENCES accounts(id) ON DELETE SET NULL,
		health_status TEXT NOT NULL DEFAULT 'idle', last_error_message TEXT NOT NULL DEFAULT '',
		imap_host TEXT NOT NULL DEFAULT '', imap_port INTEGER NOT NULL DEFAULT 993 CHECK(imap_port BETWEEN 1 AND 65535),
		imap_username TEXT NOT NULL DEFAULT '', password_ciphertext TEXT NOT NULL DEFAULT '',
		enabled BOOLEAN NOT NULL DEFAULT TRUE, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS mail_receivers_owner ON mail_receivers(owner_account_id)`,
		`CREATE INDEX IF NOT EXISTS mail_receivers_type_enabled ON mail_receivers(receiver_type,enabled)`,
		`CREATE TABLE IF NOT EXISTS forward_routes (
		id ` + id + `, account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		target_email TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'draft'
		CHECK(state IN ('draft','verifying','verified','switching','active','draining','retired','failed')),
		previous_target_email TEXT NOT NULL DEFAULT '', receiver_id BIGINT REFERENCES mail_receivers(id) ON DELETE SET NULL,
		verified_at BIGINT, activated_at BIGINT, drain_until BIGINT, last_error_message TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS forward_routes_one_active ON forward_routes(account_id) WHERE state = 'active'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS forward_routes_one_switching ON forward_routes(account_id) WHERE state = 'switching'`,
		`CREATE INDEX IF NOT EXISTS forward_routes_account ON forward_routes(account_id,id)`,
		`CREATE INDEX IF NOT EXISTS forward_routes_account_updated ON forward_routes(account_id,updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS forward_routes_account_state_updated ON forward_routes(account_id,state,updated_at)`,
		`CREATE TABLE IF NOT EXISTS receiver_imap_sync_states (
		receiver_id BIGINT NOT NULL REFERENCES mail_receivers(id) ON DELETE CASCADE,
		source_version BIGINT NOT NULL, account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL, last_uid BIGINT NOT NULL, updated_at BIGINT NOT NULL,
		active_window_since BIGINT NOT NULL DEFAULT 0, PRIMARY KEY(receiver_id,source_version))`,
		`CREATE TABLE IF NOT EXISTS forward_drain_sync_states (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		receiver_id BIGINT NOT NULL REFERENCES mail_receivers(id) ON DELETE CASCADE,
		source_version BIGINT NOT NULL,
		uid_validity BIGINT NOT NULL, last_uid BIGINT NOT NULL, updated_at BIGINT NOT NULL,
		active_window_since BIGINT NOT NULL DEFAULT 0, PRIMARY KEY(account_id,receiver_id,source_version))`,
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	return s.ensureSharedReceiverColumn(ctx, tx)
}

// MigrateLegacyAccountReceivers copies settings without invoking account edits.
// Existing mailbox positions and public mailbox generations remain untouched.
func (s *Store) MigrateLegacyAccountReceivers(ctx context.Context) error {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.migrateLegacyAccountReceiversTx(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrateLegacyAccountReceiversTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := s.txQueryContext(ctx, tx, `SELECT id,name,email,receive_mode,imap_host,imap_port,imap_username,password_ciphertext,enabled,created_at,updated_at FROM accounts WHERE receiver_migrated=FALSE ORDER BY id`)
	if err != nil {
		return err
	}
	type legacy struct {
		accountID int64
		receiver  MailReceiver
	}
	var items []legacy
	for rows.Next() {
		var item legacy
		var created, updated int64
		r := &item.receiver
		if err := rows.Scan(&item.accountID, &r.Name, &r.Email, &r.ReceiveMode, &r.IMAPHost, &r.IMAPPort, &r.IMAPUsername, &r.PasswordCiphertext, &r.Enabled, &created, &updated); err != nil {
			rows.Close()
			return err
		}
		r.CreatedAt, r.UpdatedAt = timeFromTimestamp(created), timeFromTimestamp(updated)
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range items {
		var existing sql.NullInt64
		if err := s.txQueryRowContext(ctx, tx, `SELECT receiver_id FROM accounts WHERE id=?`, item.accountID).Scan(&existing); err != nil {
			return err
		}
		if !existing.Valid && item.receiver.ReceiveMode != domain.ReceiveModeNone && item.receiver.ReceiveMode != domain.ReceiveModeNative {
			item.receiver.OwnerAccountID = &item.accountID
			r, err := s.createMailReceiverTx(ctx, tx, item.receiver)
			if err != nil {
				return err
			}
			existing = sql.NullInt64{Int64: r.ID, Valid: true}
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=?,receiver_migrated=TRUE WHERE id=?`, existing, item.accountID); err != nil {
			return err
		}
	}
	return nil
}

const receiverColumns = `id,name,email,receiver_type,source_version,owner_account_id,health_status,last_error_message,shared,
	(SELECT COUNT(*) FROM accounts WHERE receiver_id=mail_receivers.id),
	imap_host,imap_port,imap_username,password_ciphertext,enabled,created_at,updated_at`

func scanMailReceiver(row rowScanner) (MailReceiver, error) {
	var r MailReceiver
	var created, updated int64
	err := row.Scan(&r.ID, &r.Name, &r.Email, &r.ReceiverType, &r.SourceVersion, &r.OwnerAccountID, &r.HealthStatus, &r.LastErrorMessage, &r.Shared, &r.BoundAccountCount, &r.IMAPHost, &r.IMAPPort, &r.IMAPUsername, &r.PasswordCiphertext, &r.Enabled, &created, &updated)
	r.ReceiveMode = r.ReceiverType
	r.CreatedAt, r.UpdatedAt = timeFromTimestamp(created), timeFromTimestamp(updated)
	return r, err
}

func normalizeMailReceiver(r MailReceiver) (MailReceiver, error) {
	if r.ReceiverType == "" {
		r.ReceiverType = r.ReceiveMode
	}
	if r.ReceiverType == "" {
		r.ReceiverType = domain.ReceiveModeIMAP
	}
	if r.ReceiverType != domain.ReceiveModeIMAP && r.ReceiverType != domain.ReceiveModeWebmail {
		return r, ErrInvalidReceiveMode
	}
	r.ReceiveMode = r.ReceiverType
	r.Name = strings.TrimSpace(sanitizePostgresText(r.Name))
	r.Email = domain.NormalizeEmail(sanitizePostgresText(r.Email))
	r.IMAPHost = strings.TrimSpace(sanitizePostgresText(r.IMAPHost))
	r.IMAPUsername = strings.TrimSpace(sanitizePostgresText(r.IMAPUsername))
	if r.IMAPPort == 0 {
		r.IMAPPort = 993
	}
	if r.IMAPPort < 1 || r.IMAPPort > 65535 {
		return r, fmt.Errorf("invalid IMAP port")
	}
	if r.SourceVersion == 0 {
		r.SourceVersion = 1
	}
	if r.SourceVersion < 1 {
		return r, fmt.Errorf("invalid source version")
	}
	if r.HealthStatus == "" {
		r.HealthStatus = "idle"
	}
	return r, nil
}

func (s *Store) GetMailReceiver(ctx context.Context, id int64) (MailReceiver, error) {
	return scanMailReceiver(s.queryRowContext(ctx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, id))
}

func (s *Store) ListMailReceivers(ctx context.Context) ([]MailReceiver, error) {
	rows, err := s.queryContext(ctx, `SELECT `+receiverColumns+` FROM mail_receivers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]MailReceiver, 0)
	for rows.Next() {
		r, err := scanMailReceiver(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (s *Store) createMailReceiverTx(ctx context.Context, tx *sql.Tx, r MailReceiver) (MailReceiver, error) {
	r, err := normalizeMailReceiver(r)
	if err != nil {
		return r, err
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	if err := s.checkSharedWebmailOwnerTx(ctx, tx, r); err != nil {
		return r, err
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, r.PasswordCiphertext); err != nil {
		return r, err
	}
	err = s.txQueryRowContext(ctx, tx, `INSERT INTO mail_receivers(name,email,receiver_type,source_version,owner_account_id,health_status,last_error_message,shared,imap_host,imap_port,imap_username,password_ciphertext,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id`, r.Name, r.Email, r.ReceiverType, r.SourceVersion, r.OwnerAccountID, r.HealthStatus, r.LastErrorMessage, r.Shared, r.IMAPHost, r.IMAPPort, r.IMAPUsername, r.PasswordCiphertext, r.Enabled, timestamp(r.CreatedAt), timestamp(r.UpdatedAt)).Scan(&r.ID)
	if err != nil {
		return r, err
	}
	if upgradedPwd, upgraded, upgradeErr := s.upgradeReceiverPasswordOnCreate(r.ID, r.OwnerAccountID, r.PasswordCiphertext); upgradeErr != nil {
		return r, upgradeErr
	} else if upgraded {
		if _, err := s.txExecContext(ctx, tx, `UPDATE mail_receivers SET password_ciphertext=? WHERE id=?`, upgradedPwd, r.ID); err != nil {
			return r, err
		}
		r.PasswordCiphertext = upgradedPwd
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, r.PasswordCiphertext); err != nil {
		return r, err
	}
	return r, nil
}

func (s *Store) CreateMailReceiver(ctx context.Context, r MailReceiver) (MailReceiver, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	r, err = s.createMailReceiverTx(ctx, tx, r)
	if err != nil {
		return r, err
	}
	err = tx.Commit()
	return r, err
}

func (s *Store) DeleteMailReceiver(ctx context.Context, id int64) error {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var used bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE receiver_id=? UNION ALL SELECT 1 FROM forward_routes WHERE receiver_id=? AND state IN ('switching','active','draining'))`, id, id).Scan(&used); err != nil {
		return err
	}
	if used {
		return ErrReceiverInUse
	}
	result, err := s.txExecContext(ctx, tx, `DELETE FROM mail_receivers WHERE id=?`, id)
	if err != nil {
		return err
	}
	if err = requireAffected(result, "mail receiver"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) receiverAvailableTx(ctx context.Context, tx *sql.Tx, accountID, receiverID int64) error {
	var shared bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT shared FROM mail_receivers WHERE id=?`, receiverID).Scan(&shared); err != nil {
		return err
	}
	if shared {
		return nil
	}
	var used bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE receiver_id=? AND id<>?
		UNION ALL SELECT 1 FROM forward_routes WHERE receiver_id=? AND account_id<>? AND state IN ('switching','active','draining'))`, receiverID, accountID, receiverID, accountID).Scan(&used); err != nil {
		return err
	}
	if used {
		return ErrReceiverInUse
	}
	return nil
}

// bindReceiverTx changes the compatibility projection without discarding the
// old source. Route drains retain their previous source's persisted mail.
func (s *Store) bindReceiverTx(ctx context.Context, tx *sql.Tx, accountID, receiverID int64) error {
	if err := s.receiverAvailableTx(ctx, tx, accountID, receiverID); err != nil {
		return err
	}
	r, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, receiverID))
	if err != nil {
		return err
	}
	if !r.Shared && r.OwnerAccountID != nil && *r.OwnerAccountID != accountID {
		return ErrReceiverInUse
	}
	if !r.Enabled {
		return ErrReceiverDisabled
	}
	if err := s.checkWebmailReceiverOwnerTx(ctx, tx, accountID, r); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE mail_receivers SET owner_account_id=? WHERE id=? AND shared=FALSE AND (owner_account_id IS NULL OR owner_account_id=?)`, accountID, receiverID, accountID); err != nil {
		return err
	}
	version, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return err
	}
	var existingAccountPwd string
	if err := s.txQueryRowContext(ctx, tx, `SELECT password_ciphertext FROM accounts WHERE id=?`, accountID).Scan(&existingAccountPwd); err != nil {
		return err
	}
	accountPwd, err := s.rewrapReceiverToAccountPassword(r.ID, accountID, r.PasswordCiphertext, existingAccountPwd)
	if err != nil {
		return err
	}
	next, err := s.nextAccountVersion(version)
	if err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=?,receiver_migrated=TRUE,receive_mode=?,imap_host=?,imap_port=?,imap_username=?,password_ciphertext=?,updated_at=? WHERE id=?`, r.ID, r.ReceiveMode, r.IMAPHost, r.IMAPPort, r.IMAPUsername, accountPwd, next, accountID); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE account_mailbox_settings SET updated_at=? WHERE account_id=?`, next, accountID); err != nil {
		return err
	}
	return s.saveAccountReceiveModeTx(ctx, tx, accountID, r.ReceiveMode, next)
}

func (s *Store) BindAccountReceiver(ctx context.Context, accountID, receiverID int64) (domain.Account, error) {
	if receiverID == 0 {
		return s.UnbindAccountReceiver(ctx, accountID)
	}
	a, err := s.GetAccount(ctx, accountID)
	if err != nil {
		return a, err
	}
	r, err := s.GetMailReceiver(ctx, receiverID)
	if err != nil {
		return a, err
	}
	if !r.Enabled {
		return a, ErrReceiverDisabled
	}
	if r.Shared {
		return s.bindSharedAccountReceiver(ctx, accountID, receiverID)
	}
	a.ReceiveMode = r.ReceiverType
	a.IMAPHost = r.IMAPHost
	a.IMAPPort = r.IMAPPort
	a.IMAPUsername = r.IMAPUsername
	a.PasswordCiphertext = r.PasswordCiphertext
	return s.updateAccountWithReceiver(ctx, a, &r)
}

func (s *Store) syncAccountReceiverTx(ctx context.Context, tx *sql.Tx, accountID int64, mode, host string, port int, username, password string, requested *MailReceiver) error {
	var id sql.NullInt64
	if err := s.txQueryRowContext(ctx, tx, `SELECT receiver_id FROM accounts WHERE id=?`, accountID).Scan(&id); err != nil {
		return err
	}
	if mode == domain.ReceiveModeNone || mode == domain.ReceiveModeNative {
		_, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=NULL,receiver_migrated=TRUE WHERE id=?`, accountID)
		return err
	}
	var r MailReceiver
	var err error
	if requested != nil {
		r, err = scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, requested.ID))
		if err != nil {
			return err
		}
		if !requested.UpdatedAt.IsZero() && !r.UpdatedAt.Equal(requested.UpdatedAt) {
			return fmt.Errorf("mail receiver changed during update")
		}
		if err = s.receiverAvailableTx(ctx, tx, accountID, r.ID); err != nil {
			return err
		}
		if !r.Shared && r.OwnerAccountID != nil && *r.OwnerAccountID != accountID {
			return ErrReceiverInUse
		}
		r = *requested
	} else if id.Valid {
		r, err = scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, id.Int64))
		if err != nil {
			return err
		}
	} else {
		r = MailReceiver{Enabled: true, OwnerAccountID: &accountID}
	}
	if r.Shared {
		if mode != r.ReceiverType || host != r.IMAPHost || port != r.IMAPPort || username != r.IMAPUsername || password != "" && !s.sameAccountAndReceiverPassword(accountID, r.ID, password, r.PasswordCiphertext) {
			return ErrReceiverInUse
		}
		if err := s.checkSharedWebmailOwnerTx(ctx, tx, r); err != nil {
			return err
		}
		_, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=?,receiver_migrated=TRUE WHERE id=?`, r.ID, accountID)
		return err
	}
	existingReceiverPwd := r.PasswordCiphertext
	r.ReceiverType = mode
	r.ReceiveMode = mode
	r.IMAPHost = host
	r.IMAPPort = port
	r.IMAPUsername = username
	if password != "" && r.ID > 0 {
		rewrappedPwd, rewrapErr := s.rewrapAccountToReceiverPassword(accountID, r.ID, password, existingReceiverPwd)
		if rewrapErr != nil {
			return rewrapErr
		}
		r.PasswordCiphertext = rewrappedPwd
	} else {
		r.PasswordCiphertext = password
	}
	if r.OwnerAccountID == nil {
		r.OwnerAccountID = &accountID
	}
	if err := s.checkWebmailReceiverOwnerTx(ctx, tx, accountID, r); err != nil {
		return err
	}
	if r.ID == 0 {
		r, err = s.createMailReceiverTx(ctx, tx, r)
	} else {
		r, err = s.updateMailReceiverRowTx(ctx, tx, r)
	}
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=?,receiver_migrated=TRUE WHERE id=?`, r.ID, accountID)
	return err
}

func (s *Store) checkWebmailReceiverOwnerTx(ctx context.Context, tx *sql.Tx, accountID int64, r MailReceiver) error {
	if r.Shared {
		return s.checkSharedWebmailOwnerTx(ctx, tx, r)
	}
	if r.ReceiverType != domain.ReceiveModeWebmail {
		return nil
	}
	var email, login, mailboxType string
	if err := s.txQueryRowContext(ctx, tx, `SELECT email,apple_login_id,COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id=accounts.id),'icloud') FROM accounts WHERE id=?`, accountID).Scan(&email, &login, &mailboxType); err != nil {
		return err
	}
	if mailboxType != domain.MailboxTypeICloud {
		return ErrICloudMailboxRequired
	}
	owner := domain.Account{Email: email, AppleLoginID: login}
	for _, identity := range []string{r.Email, r.IMAPUsername} {
		identity = domain.NormalizeEmail(identity)
		if identity != "" && identity != domain.NormalizeEmail(email) && identity != owner.LoginID() {
			return ErrICloudMailboxRequired
		}
	}
	return nil
}

func (s *Store) updateMailReceiverRowTx(ctx context.Context, tx *sql.Tx, r MailReceiver) (MailReceiver, error) {
	r, err := normalizeMailReceiver(r)
	if err != nil {
		return r, err
	}
	old, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, r.ID))
	if err != nil {
		return r, err
	}
	if r.PasswordCiphertext == "" {
		r.PasswordCiphertext = old.PasswordCiphertext
	} else {
		ownerForUpgrade := r.OwnerAccountID
		if old.OwnerAccountID != nil {
			ownerForUpgrade = old.OwnerAccountID
		}
		upgradedPwd, _, upgradeErr := s.upgradeReceiverPasswordOnCreate(r.ID, ownerForUpgrade, r.PasswordCiphertext)
		if upgradeErr != nil {
			return r, upgradeErr
		}
		r.PasswordCiphertext = upgradedPwd
	}
	sourceChanged := r.ReceiverType != old.ReceiverType || r.IMAPHost != old.IMAPHost || r.IMAPPort != old.IMAPPort || r.IMAPUsername != old.IMAPUsername
	if sourceChanged || r.PasswordCiphertext != old.PasswordCiphertext || r.Enabled != old.Enabled {
		var draining bool
		if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM forward_routes WHERE receiver_id=? AND state='draining' AND (drain_until IS NULL OR drain_until>?))`, r.ID, timestamp(s.now())).Scan(&draining); err != nil {
			return r, err
		}
		if draining {
			return r, ErrReceiverInUse
		}
	}
	if old.OwnerAccountID != nil {
		if r.OwnerAccountID != nil && *r.OwnerAccountID != *old.OwnerAccountID {
			return r, ErrReceiverInUse
		}
		r.OwnerAccountID = old.OwnerAccountID
	}
	if err := s.checkSharedReceiverPrivateTx(ctx, tx, r); err != nil {
		return r, err
	}
	if err := s.checkSharedWebmailOwnerTx(ctx, tx, r); err != nil {
		return r, err
	}
	r.SourceVersion = old.SourceVersion
	if sourceChanged {
		if old.SourceVersion == int64(^uint64(0)>>1) {
			return r, fmt.Errorf("source version exhausted")
		}
		r.SourceVersion++
	}
	next, err := s.nextAccountVersion(timestamp(old.UpdatedAt))
	if err != nil {
		return r, err
	}
	r.CreatedAt = old.CreatedAt
	r.UpdatedAt = timeFromTimestamp(next)
	_, err = s.txExecContext(ctx, tx, `UPDATE mail_receivers SET name=?,email=?,receiver_type=?,source_version=?,owner_account_id=?,health_status=?,last_error_message=?,shared=?,imap_host=?,imap_port=?,imap_username=?,password_ciphertext=?,enabled=?,updated_at=? WHERE id=?`, r.Name, r.Email, r.ReceiverType, r.SourceVersion, r.OwnerAccountID, r.HealthStatus, r.LastErrorMessage, r.Shared, r.IMAPHost, r.IMAPPort, r.IMAPUsername, r.PasswordCiphertext, r.Enabled, next, r.ID)
	return r, err
}

// UpdateMailReceiver delegates source edits to the established account path.
// The account path writes its bound receiver in that same transaction.
func (s *Store) UpdateMailReceiver(ctx context.Context, r MailReceiver) (MailReceiver, error) {
	r, err := normalizeMailReceiver(r)
	if err != nil {
		return r, err
	}
	old, err := s.GetMailReceiver(ctx, r.ID)
	if err != nil {
		return r, err
	}
	if old.Shared || r.Shared {
		return s.updateSharedMailReceiver(ctx, r)
	}
	var accountID int64
	err = s.queryRowContext(ctx, `SELECT id FROM accounts WHERE receiver_id=?`, r.ID).Scan(&accountID)
	if err == nil {
		a, err := s.GetAccount(ctx, accountID)
		if err != nil {
			return r, err
		}
		a.ReceiveMode = r.ReceiveMode
		a.IMAPHost = r.IMAPHost
		a.IMAPPort = r.IMAPPort
		a.IMAPUsername = r.IMAPUsername
		a.PasswordCiphertext = r.PasswordCiphertext
		_, err = s.updateAccountWithReceiver(ctx, a, &r)
		if err != nil {
			return r, err
		}
		return s.GetMailReceiver(ctx, r.ID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	// A bind may have committed while waiting for the namespace lock.
	var bound bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE receiver_id=?)`, r.ID).Scan(&bound); err != nil {
		return r, err
	}
	if bound {
		return r, ErrReceiverInUse
	}
	r, err = s.updateMailReceiverRowTx(ctx, tx, r)
	if err != nil {
		return r, err
	}
	err = tx.Commit()
	return r, err
}

func (s *Store) UnbindAccountReceiver(ctx context.Context, accountID int64) (domain.Account, error) {
	return s.UnbindAccountReceiverWithMode(ctx, accountID, "")
}

func (s *Store) UnbindAccountReceiverWithMode(ctx context.Context, accountID int64, receiveMode string) (domain.Account, error) {
	if receiveMode != "" && receiveMode != domain.ReceiveModeNative && receiveMode != domain.ReceiveModeNone {
		return domain.Account{}, ErrInvalidReceiveMode
	}
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return domain.Account{}, err
	}
	defer tx.Rollback()
	version, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return domain.Account{}, err
	}
	identity, err := s.hmeForwardingIdentityTx(ctx, tx, accountID)
	if err != nil {
		return domain.Account{}, err
	}
	next, err := s.nextAccountVersion(version)
	if err != nil {
		return domain.Account{}, err
	}
	mode := receiveMode
	if mode == "" {
		mode, err = s.defaultUnboundReceiveModeTx(ctx, tx, accountID)
		if err != nil {
			return domain.Account{}, err
		}
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=NULL,receiver_migrated=TRUE,receive_mode=?,updated_at=? WHERE id=? AND updated_at=?`, mode, next, accountID, version); err != nil {
		return domain.Account{}, err
	}
	if mode == domain.ReceiveModeNative {
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET imap_host=?,imap_port=?,imap_username=email WHERE id=?`, domain.DefaultIMAPHost, domain.DefaultIMAPPort, accountID); err != nil {
			return domain.Account{}, err
		}
	}
	if err = s.saveAccountReceiveModeTx(ctx, tx, accountID, mode, next); err != nil {
		return domain.Account{}, err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE account_mailbox_settings SET updated_at=? WHERE account_id=?`, next, accountID); err != nil {
		return domain.Account{}, err
	}
	if err := s.retainHMEForwardingSnapshotTx(ctx, tx, identity); err != nil {
		return domain.Account{}, err
	}
	if err = tx.Commit(); err != nil {
		return domain.Account{}, err
	}
	return s.GetAccount(ctx, accountID)
}
