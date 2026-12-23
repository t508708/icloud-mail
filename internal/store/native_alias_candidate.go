package store

import (
	"context"
	"database/sql"
	"fmt"

	"icloud-api/internal/domain"
)

func validAliasCreationChannel(channel string) bool {
	_, valid := appleCreationChannelLimit(channel)
	return valid || channel == domain.ReceiveModeNative
}

// Native candidates share credentials and capacity accounting with other
// candidates, while their device session remains in apple_native_sessions.
func (s *Store) CreateNativeAliasCandidate(ctx context.Context, account domain.Account, alias domain.Alias, key string) (domain.Alias, error) {
	if len(alias.APIKeyHash) == 0 || alias.APIKeyPrefix == "" || key == "" {
		return domain.Alias{}, fmt.Errorf("native candidate credential is incomplete")
	}
	alias.CreationChannel = domain.ReceiveModeNative
	alias.Enabled = false
	saved, _, err := s.createAutoAliasCandidate(ctx, domain.ReceiveModeNative, "", domain.AppleWebSession{}, alias, key, &account)
	return saved, err
}

func (s *Store) ConfirmNativeAliasCandidate(ctx context.Context, account domain.Account, aliasID int64) (domain.Alias, error) {
	saved, _, err := s.confirmPendingAutoAlias(ctx, domain.ReceiveModeNative, "", domain.AppleWebSession{}, aliasID, &account)
	return saved, err
}

func (s *Store) requireNativeCandidateIdentityTx(ctx context.Context, tx *sql.Tx, expected domain.Account) error {
	var current domain.Account
	if err := s.txQueryRowContext(ctx, tx, `SELECT a.email,a.apple_login_id,a.imap_username,
		COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id=a.id),'icloud') FROM accounts a WHERE a.id=?`, expected.ID).
		Scan(&current.Email, &current.AppleLoginID, &current.IMAPUsername, &current.MailboxType); err != nil {
		return err
	}
	if domain.NormalizeEmail(current.Email) != domain.NormalizeEmail(expected.Email) || current.LoginID() != expected.LoginID() ||
		current.IMAPUsername != expected.IMAPUsername || current.MailboxType != domain.NormalizeMailboxType(expected.MailboxType) {
		return ErrNativeAccountChanged
	}
	mode, err := s.defaultUnboundReceiveModeTx(ctx, tx, expected.ID)
	if err != nil {
		return err
	}
	if mode != domain.ReceiveModeNative {
		return ErrNativeAccountChanged
	}
	return nil
}
