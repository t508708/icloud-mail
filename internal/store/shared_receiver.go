package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

var ErrSharedWebmailOwnerRequired = errors.New("shared webmail requires an explicit enabled owner with an authenticated session")

func (s *Store) ensureSharedReceiverColumn(ctx context.Context, tx *sql.Tx) error {
	exists, err := s.hasSourceColumnTx(ctx, tx, "mail_receivers", "shared")
	if err != nil || exists {
		return err
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE mail_receivers ADD COLUMN shared BOOLEAN NOT NULL DEFAULT FALSE`)
	return err
}

// MigrateSharedReceivers upgrades an existing receiver schema in one transaction.
func (s *Store) MigrateSharedReceivers(ctx context.Context) error {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.migrateSharedReceivers(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrateSharedReceivers(ctx context.Context, tx *sql.Tx) error {
	if err := s.ensureSharedReceiverColumn(ctx, tx); err != nil {
		return err
	}
	queries := []string{
		`DROP INDEX IF EXISTS accounts_one_receiver`,
		`CREATE INDEX IF NOT EXISTS accounts_receiver ON accounts(receiver_id) WHERE receiver_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS mail_receivers_shared_enabled ON mail_receivers(shared,enabled,id)`,
	}
	queries = append(queries,
		`CREATE OR REPLACE FUNCTION enforce_private_receiver_binding() RETURNS trigger AS $$
		DECLARE is_shared BOOLEAN;
		BEGIN
		  IF NEW.receiver_id IS NULL THEN RETURN NEW; END IF;
		  SELECT shared INTO is_shared FROM mail_receivers WHERE id=NEW.receiver_id FOR UPDATE;
		  IF is_shared=FALSE AND EXISTS(SELECT 1 FROM accounts WHERE receiver_id=NEW.receiver_id AND id<>NEW.id) THEN
		    RAISE EXCEPTION 'mail receiver is already bound' USING ERRCODE='23505';
		  END IF;
		  RETURN NEW;
		END; $$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS accounts_private_receiver ON accounts`,
		`CREATE TRIGGER accounts_private_receiver BEFORE INSERT OR UPDATE OF receiver_id ON accounts FOR EACH ROW EXECUTE FUNCTION enforce_private_receiver_binding()`,
		`CREATE OR REPLACE FUNCTION enforce_private_receiver_mode() RETURNS trigger AS $$
		BEGIN
		  IF NEW.shared=FALSE AND (SELECT COUNT(*) FROM accounts WHERE receiver_id=NEW.id)>1 THEN
		    RAISE EXCEPTION 'mail receiver is already bound' USING ERRCODE='23505';
		  END IF;
		  RETURN NEW;
		END; $$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS mail_receivers_private_mode ON mail_receivers`,
		`CREATE TRIGGER mail_receivers_private_mode BEFORE UPDATE OF shared ON mail_receivers FOR EACH ROW EXECUTE FUNCTION enforce_private_receiver_mode()`,
	)
	for _, query := range queries {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	return nil
}

// ListAccountsByReceiver includes disabled accounts so permission decisions see
// every attached account. Drain-only accounts remain in forward_routes.
func (s *Store) ListAccountsByReceiver(ctx context.Context, receiverID int64) ([]domain.Account, error) {
	rows, err := s.queryContext(ctx, `SELECT `+accountColumns+accountJoins+` WHERE a.receiver_id=? ORDER BY a.id`, receiverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.Account, 0)
	for rows.Next() {
		item, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListEnabledAliasesByReceiver returns aliases of enabled attached accounts.
func (s *Store) ListEnabledAliasesByReceiver(ctx context.Context, receiverID int64) ([]domain.Alias, error) {
	rows, err := s.queryContext(ctx, `SELECT `+aliasColumns+aliasJoins+` WHERE ac.receiver_id=? AND ac.enabled=TRUE AND al.enabled=TRUE ORDER BY al.id`, receiverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.Alias, 0)
	for rows.Next() {
		item, err := scanAlias(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) checkSharedWebmailOwnerTx(ctx context.Context, tx *sql.Tx, r MailReceiver) error {
	if !r.Shared || r.ReceiverType != domain.ReceiveModeWebmail {
		return nil
	}
	if r.OwnerAccountID == nil || *r.OwnerAccountID < 1 {
		return ErrSharedWebmailOwnerRequired
	}
	var email, login, sessionIdentity string
	var enabled, authenticated bool
	var ciphertext, mailboxType string
	err := s.txQueryRowContext(ctx, tx, `SELECT a.email,a.apple_login_id,a.enabled,w.apple_id,w.authenticated,w.session_ciphertext,
		COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id=a.id),'icloud')
		FROM accounts a JOIN apple_web_sessions w ON w.account_id=a.id WHERE a.id=?`, *r.OwnerAccountID).
		Scan(&email, &login, &enabled, &sessionIdentity, &authenticated, &ciphertext, &mailboxType)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSharedWebmailOwnerRequired
	}
	if err != nil {
		return err
	}
	owner := domain.Account{Email: email, AppleLoginID: login}
	if !enabled || !authenticated || strings.TrimSpace(ciphertext) == "" || mailboxType != domain.MailboxTypeICloud || domain.NormalizeEmail(sessionIdentity) != owner.LoginID() {
		return ErrSharedWebmailOwnerRequired
	}
	// Validate receiver identities against the owner, never an arbitrary member.
	private := r
	private.Shared = false
	return s.checkWebmailReceiverOwnerTx(ctx, tx, *r.OwnerAccountID, private)
}

// GetSharedWebmailReceiverOwner resolves the explicit session owner, which may
// differ from every attached account. Callers retain the member's alias owner
// when assigning messages and use this account only for the upstream session.
func (s *Store) GetSharedWebmailReceiverOwner(ctx context.Context, receiverID int64) (domain.Account, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return domain.Account{}, err
	}
	defer tx.Rollback()
	r, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, receiverID))
	if err != nil {
		return domain.Account{}, err
	}
	if !r.Shared || r.ReceiverType != domain.ReceiveModeWebmail {
		return domain.Account{}, ErrInvalidReceiveMode
	}
	if !r.Enabled {
		return domain.Account{}, ErrReceiverDisabled
	}
	if err := s.checkSharedWebmailOwnerTx(ctx, tx, r); err != nil {
		return domain.Account{}, err
	}
	owner, err := scanAccount(s.txQueryRowContext(ctx, tx, `SELECT `+accountColumns+accountJoins+` WHERE a.id=?`, *r.OwnerAccountID))
	if err != nil {
		return domain.Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Account{}, err
	}
	return owner, nil
}

func (s *Store) checkSharedReceiverPrivateTx(ctx context.Context, tx *sql.Tx, r MailReceiver) error {
	if r.Shared {
		return nil
	}
	var count int
	var foreign bool
	var ownerID int64
	if r.OwnerAccountID != nil {
		ownerID = *r.OwnerAccountID
	}
	err := s.txQueryRowContext(ctx, tx, `SELECT COUNT(*),COALESCE(MAX(CASE WHEN CAST(? AS BIGINT)<>0 AND id<>? THEN 1 ELSE 0 END),0)>0 FROM
		(SELECT id FROM accounts WHERE receiver_id=? UNION SELECT account_id FROM forward_routes WHERE receiver_id=? AND state IN ('switching','active','draining')) attached`, ownerID, ownerID, r.ID, r.ID).Scan(&count, &foreign)
	if err != nil {
		return err
	}
	if count > 1 || foreign {
		return ErrReceiverInUse
	}
	return nil
}

func (s *Store) bindSharedAccountReceiver(ctx context.Context, accountID, receiverID int64) (domain.Account, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return domain.Account{}, err
	}
	defer tx.Rollback()
	if err := s.prepareForwardReceiverSwitchTx(ctx, tx, accountID, receiverID); err != nil {
		return domain.Account{}, err
	}
	if err := s.bindReceiverTx(ctx, tx, accountID, receiverID); err != nil {
		return domain.Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Account{}, err
	}
	return s.GetAccount(ctx, accountID)
}

func (s *Store) updateSharedMailReceiver(ctx context.Context, r MailReceiver) (MailReceiver, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	old, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, r.ID))
	if err != nil {
		return r, err
	}
	if !r.UpdatedAt.IsZero() && !r.UpdatedAt.Equal(old.UpdatedAt) {
		return r, ErrReceiverInUse
	}
	rows, err := s.txQueryContext(ctx, tx, `SELECT id FROM accounts WHERE receiver_id=? ORDER BY id`, r.ID)
	if err != nil {
		return r, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return r, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	sourceChanged := old.ReceiverType != r.ReceiverType || old.IMAPHost != r.IMAPHost || old.IMAPPort != r.IMAPPort || old.IMAPUsername != r.IMAPUsername
	if sourceChanged {
		for _, id := range ids {
			if err := s.prepareForwardReceiverSwitchTx(ctx, tx, id, 0); err != nil {
				return r, err
			}
		}
	}
	r, err = s.updateMailReceiverRowTx(ctx, tx, r)
	if err != nil {
		return r, err
	}
	for _, id := range ids {
		version, err := s.lockAccountVersionForUpdate(ctx, tx, id)
		if err != nil {
			return r, err
		}
		var existingAccountPwd string
		if err := s.txQueryRowContext(ctx, tx, `SELECT password_ciphertext FROM accounts WHERE id=?`, id).Scan(&existingAccountPwd); err != nil {
			return r, err
		}
		accountPwd, err := s.rewrapReceiverToAccountPassword(r.ID, id, r.PasswordCiphertext, existingAccountPwd)
		if err != nil {
			return r, err
		}
		next, err := s.nextAccountVersion(version)
		if err != nil {
			return r, err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receive_mode=?,imap_host=?,imap_port=?,imap_username=?,password_ciphertext=?,updated_at=? WHERE id=?`, r.ReceiverType, r.IMAPHost, r.IMAPPort, r.IMAPUsername, accountPwd, next, id); err != nil {
			return r, err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE account_mailbox_settings SET updated_at=? WHERE account_id=?`, next, id); err != nil {
			return r, err
		}
		if err := s.saveAccountReceiveModeTx(ctx, tx, id, r.ReceiverType, next); err != nil {
			return r, err
		}
	}
	if err := tx.Commit(); err != nil {
		return r, err
	}
	return s.GetMailReceiver(ctx, r.ID)
}

// ListReceiverPermissionAccountIDs includes retained route users and the owner.
func (s *Store) ListReceiverPermissionAccountIDs(ctx context.Context, receiverID int64) ([]int64, error) {
	rows, err := s.queryContext(ctx, `SELECT id FROM accounts WHERE receiver_id=?
		UNION SELECT account_id FROM forward_routes WHERE receiver_id=? AND state IN ('switching','active','draining')
		UNION SELECT owner_account_id FROM mail_receivers WHERE id=? AND owner_account_id IS NOT NULL ORDER BY 1`, receiverID, receiverID, receiverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
