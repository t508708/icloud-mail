package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"icloud-api/internal/domain"
)

const (
	MailTransportIMAP    = "imap"
	MailTransportWebmail = "webmail"
	MailTransportNone    = "none"
	MailTransportNative  = domain.ReceiveModeNative
)

var ErrInvalidMailTransport = errors.New("invalid mail transport")
var ErrInvalidReceiveMode = errors.New("invalid receive mode")
var ErrReceiveModeUnconfigured = domain.ErrReceiveModeUnconfigured

func migrateMailTransport(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS account_mail_transports (
  account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  transport TEXT NOT NULL CHECK(transport IN ('imap', 'webmail', 'apple_native')),
  updated_at BIGINT NOT NULL
)`)
	return err
}

func (s *Store) GetAccountMailTransport(ctx context.Context, accountID int64) (string, error) {
	var transport string
	err := s.queryRowContext(ctx, `SELECT receive_mode FROM accounts WHERE id = ?`, accountID).Scan(&transport)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	return transport, err
}

func (s *Store) saveAccountReceiveModeTx(ctx context.Context, tx *sql.Tx, accountID int64, mode string, version int64) error {
	if mode == domain.ReceiveModeNone {
		_, err := s.txExecContext(ctx, tx, `DELETE FROM account_mail_transports WHERE account_id = ?`, accountID)
		return err
	}
	_, err := s.txExecContext(ctx, tx, `INSERT INTO account_mail_transports(account_id, transport, updated_at) VALUES(?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET transport = excluded.transport, updated_at = excluded.updated_at
		WHERE account_mail_transports.transport <> excluded.transport`, accountID, mode, version)
	return err
}

func expectedAccountProxyRevision(account domain.Account) int64 {
	if account.Proxy != nil {
		return account.Proxy.Revision
	}
	return 0
}

func (s *Store) SetAccountMailTransport(ctx context.Context, accountID int64, transport string) error {
	return s.setAccountMailTransport(ctx, accountID, transport, nil, false)
}

// SetAccountMailTransportForAccount updates the account's mail transport inside
// a single row-locked transaction only after verifying the persisted account
// identity still matches expected (and, when onlyIfNeedsNative is true, only if
// the row-locked account still lacks a configured receive mode/password).
func (s *Store) SetAccountMailTransportForAccount(ctx context.Context, expected domain.Account, transport string, onlyIfNeedsNative bool) error {
	if expected.ID < 1 {
		return ErrNativeAccountChanged
	}
	return s.setAccountMailTransport(ctx, expected.ID, transport, &expected, onlyIfNeedsNative)
}

func (s *Store) setAccountMailTransport(ctx context.Context, accountID int64, transport string, expected *domain.Account, onlyIfNeedsNative bool) error {
	if domain.NormalizeReceiveMode(transport) == "" || transport == "" {
		return ErrInvalidMailTransport
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin mail transport update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	version, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if expected != nil {
		rev := expectedAccountProxyRevision(*expected)
		if err := s.checkNativeAccountTx(ctx, tx, accountID, expected.LoginID(), &rev, expected.Email); err != nil {
			return err
		}
	}
	state, err := s.readAccountMailboxStateTx(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if !state.Enabled {
		return ErrAccountDisabled
	}
	if onlyIfNeedsNative {
		var (
			curMode       string
			curPassword   string
			curHost       string
			curPort       int
			curReceiverID sql.NullInt64
		)
		if err := s.txQueryRowContext(ctx, tx, `SELECT receive_mode, password_ciphertext, imap_host, imap_port, receiver_id FROM accounts WHERE id = ?`, accountID).
			Scan(&curMode, &curPassword, &curHost, &curPort, &curReceiverID); err != nil {
			return err
		}
		txAcct := domain.Account{
			ID:                 accountID,
			Email:              state.Email,
			IMAPHost:           curHost,
			IMAPPort:           curPort,
			IMAPUsername:       state.IMAPUsername,
			MailboxType:        state.MailboxType,
			ReceiveMode:        curMode,
			PasswordCiphertext: curPassword,
		}
		if curReceiverID.Valid || domain.UsesForwardedICloudIMAP(txAcct) ||
			!(curMode == domain.ReceiveModeNone || (curMode == domain.ReceiveModeIMAP && strings.TrimSpace(curPassword) == "")) {
			return nil
		}
	}
	identity, err := s.hmeForwardingIdentityTx(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if transport == MailTransportWebmail || transport == MailTransportNative {
		var host string
		var port int
		if err := s.txQueryRowContext(ctx, tx, `SELECT imap_host, imap_port FROM accounts WHERE id = ?`, accountID).Scan(&host, &port); err != nil {
			return err
		}
		account := domain.Account{ID: accountID, Email: state.Email, IMAPHost: host, IMAPPort: port, IMAPUsername: state.IMAPUsername, MailboxType: state.MailboxType}
		if state.MailboxType != domain.MailboxTypeICloud || domain.UsesForwardedICloudIMAP(account) {
			return ErrICloudMailboxRequired
		}
	}
	var previousMode string
	if err := s.txQueryRowContext(ctx, tx, `SELECT receive_mode FROM accounts WHERE id = ?`, accountID).Scan(&previousMode); err != nil {
		return err
	}
	next, err := s.bumpAccountVersionTx(ctx, tx, accountID, version)
	if err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receive_mode = ? WHERE id = ?`, transport, accountID); err != nil {
		return err
	}
	if domain.NormalizeReceiveMode(previousMode) != domain.NormalizeReceiveMode(transport) || transport == MailTransportNone {
		if _, err := s.txExecContext(ctx, tx, `
			UPDATE accounts
			SET last_sync_status = CASE WHEN last_sync_status = 'error' THEN 'pending' ELSE last_sync_status END,
			    last_sync_error = ''
			WHERE id = ? AND (last_sync_status = 'error' OR last_sync_error <> '')`, accountID); err != nil {
			return err
		}
		if err := s.resetSelfHealTx(ctx, tx, accountID, "receive_mode_changed", s.now().UTC()); err != nil {
			return err
		}
	}
	if err := s.saveAccountReceiveModeTx(ctx, tx, accountID, transport, next); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_mail_transports SET updated_at = ? WHERE account_id = ?`, next, accountID); err != nil {
		return err
	}
	var host, username string
	var port int
	if err := s.txQueryRowContext(ctx, tx, `SELECT imap_host,imap_port,imap_username FROM accounts WHERE id=?`, accountID).Scan(&host, &port, &username); err != nil {
		return err
	}
	if err := s.syncAccountReceiverTx(ctx, tx, accountID, transport, host, port, username, "", nil); err != nil {
		return err
	}
	if err := s.retainHMEForwardingSnapshotTx(ctx, tx, identity); err != nil {
		return err
	}
	return tx.Commit()
}
