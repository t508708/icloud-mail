package hmesync

import (
	"context"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// ReadReceiverWebMailLocked reads a retained Webmail source during a route drain.
// The account lock is held by the caller; its current receiver may already differ.
func (s *Service) ReadReceiverWebMailLocked(ctx context.Context, receiver domain.MailReceiver, account domain.Account, alias domain.Alias) (apple.WebMailResult, error) {
	if !alias.Enabled || alias.AccountID != account.ID {
		return apple.WebMailResult{}, store.ErrAccountDisabled
	}
	projected, err := retainedWebmailAccount(receiver, account)
	if err != nil {
		return apple.WebMailResult{}, err
	}
	return s.readWebMailSourceLocked(ctx, projected, account, alias.Address, false)
}

// ReadReceiverAccountWebMailLocked reads the retained owner's INBOX once and
// leaves recipient dispatch to the archive projection.
func (s *Service) ReadReceiverAccountWebMailLocked(ctx context.Context, receiver domain.MailReceiver, account domain.Account) (apple.WebMailResult, error) {
	projected, err := retainedWebmailAccount(receiver, account)
	if err != nil {
		return apple.WebMailResult{}, err
	}
	return s.readWebMailSourceLocked(ctx, projected, account, "", false)
}

func retainedWebmailAccount(receiver domain.MailReceiver, account domain.Account) (domain.Account, error) {
	if !account.Enabled {
		return domain.Account{}, store.ErrAccountDisabled
	}
	if !receiver.Enabled || receiver.ReceiverType != domain.ReceiveModeWebmail ||
		receiver.OwnerAccountID == nil || *receiver.OwnerAccountID != account.ID {
		return domain.Account{}, store.ErrICloudMailboxRequired
	}
	if receiver.Email != "" && !sameEmail(receiver.Email, account.Email) && !sameEmail(receiver.Email, account.LoginID()) {
		return domain.Account{}, ErrAccountMismatch
	}
	account.ReceiverID = &receiver.ID
	account.ReceiveMode = domain.ReceiveModeWebmail
	account.IMAPHost, account.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
	account.IMAPUsername = receiver.IMAPUsername
	account.PasswordCiphertext = ""
	return account, nil
}
