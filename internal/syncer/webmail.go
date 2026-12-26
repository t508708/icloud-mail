package syncer

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var ErrReceiveModeUnconfigured = domain.ErrReceiveModeUnconfigured

type WebMailFetcher func(context.Context, domain.Account, domain.Alias, []domain.Alias) (domain.MailboxSyncResult, error)

type mailTransportRepository interface {
	GetAccountMailTransport(context.Context, int64) (string, error)
}

type webMailRepository interface {
	ApplyAliasWebMailboxSync(context.Context, time.Time, domain.Alias, domain.MailboxSyncResult, time.Time) error
}

// SetWebMailFetcher installs the alternative receiver before workers start.
func (m *Manager) SetWebMailFetcher(fetch WebMailFetcher) { m.webMailFetcher = fetch }

func accountMailTransport(ctx context.Context, repo any, accountID int64) (string, error) {
	if r, ok := repo.(interface {
		GetAccount(context.Context, int64) (domain.Account, error)
	}); ok {
		account, err := r.GetAccount(ctx, accountID)
		if err != nil {
			return "", err
		}
		if account.ReceiverID != nil {
			if receivers, ok := repo.(interface {
				GetMailReceiver(context.Context, int64) (store.MailReceiver, error)
			}); ok {
				receiver, err := receivers.GetMailReceiver(ctx, *account.ReceiverID)
				if err != nil {
					return "", err
				}
				if !receiver.Enabled {
					return domain.ReceiveModeNone, ErrReceiveModeUnconfigured
				}
			}
		}
		if account.ReceiveMode != "" {
			return configuredReceiveMode(account.ReceiveMode)
		}
	}
	if r, ok := repo.(mailTransportRepository); ok {
		mode, err := r.GetAccountMailTransport(ctx, accountID)
		if err != nil {
			return "", err
		}
		return configuredReceiveMode(mode)
	}
	return "imap", nil
}

func configuredReceiveMode(mode string) (string, error) {
	mode = domain.NormalizeReceiveMode(mode)
	switch mode {
	case domain.ReceiveModeNone:
		return mode, ErrReceiveModeUnconfigured
	case "":
		return "", store.ErrInvalidReceiveMode
	case domain.ReceiveModeNative:
		return domain.ReceiveModeIMAP, nil
	default:
		return mode, nil
	}
}

func isIMAPReceiveMode(mode string) bool {
	mode = domain.NormalizeReceiveMode(mode)
	return mode == domain.ReceiveModeIMAP || mode == domain.ReceiveModeNative
}

// SetDecryptAccountPassword installs the v2 row-bound account password decryptor.
func (m *Manager) SetDecryptAccountPassword(decrypt func(accountID int64, ct string) (string, error)) {
	m.DecryptAccountPassword = decrypt
}

// SetDecryptReceiverPassword installs the v2 row-bound receiver password decryptor.
func (m *Manager) SetDecryptReceiverPassword(decrypt func(receiverID int64, ct string) (string, error)) {
	m.DecryptReceiverPassword = decrypt
}

func (m *Manager) decryptAccountPassword(account domain.Account) (string, error) {
	return decryptAccountPasswordWith(m.cipher, m.DecryptAccountPassword, account)
}

func (m *Manager) decryptReceiverPassword(receiver domain.MailReceiver) (string, error) {
	return decryptReceiverPasswordWith(m.cipher, m.DecryptReceiverPassword, receiver)
}

func decryptAccountPasswordWith(
	cipher CredentialCipher,
	custom func(accountID int64, ct string) (string, error),
	account domain.Account,
) (string, error) {
	if domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeNative {
		return "", nil
	}
	if custom != nil {
		return custom(account.ID, account.PasswordCiphertext)
	}
	if cipher == nil {
		return "", errors.New("mail credential cipher is unavailable")
	}
	if account.ID > 0 {
		if bound, ok := cipher.(interface {
			DecryptAccountPassword(int64, string) (string, error)
		}); ok {
			return bound.DecryptAccountPassword(account.ID, account.PasswordCiphertext)
		}
	}
	return cipher.Decrypt(account.PasswordCiphertext)
}

func decryptReceiverPasswordWith(
	cipher CredentialCipher,
	custom func(receiverID int64, ct string) (string, error),
	receiver domain.MailReceiver,
) (string, error) {
	mode := receiver.ReceiverType
	if mode == "" {
		mode = receiver.ReceiveMode
	}
	if domain.NormalizeReceiveMode(mode) == domain.ReceiveModeNative {
		return "", nil
	}
	if custom != nil {
		return custom(receiver.ID, receiver.PasswordCiphertext)
	}
	if cipher == nil {
		return "", errors.New("mail credential cipher is unavailable")
	}
	if receiver.ID > 0 {
		if bound, ok := cipher.(interface {
			DecryptReceiverPassword(int64, string) (string, error)
		}); ok {
			return bound.DecryptReceiverPassword(receiver.ID, receiver.PasswordCiphertext)
		}
	}
	return cipher.Decrypt(receiver.PasswordCiphertext)
}

func nativeReceiverOwnerAccount(ctx context.Context, repo interface {
	GetAccount(context.Context, int64) (domain.Account, error)
}, receiver domain.MailReceiver, account domain.Account) (domain.Account, error) {
	if receiver.ReceiverType != domain.ReceiveModeNative {
		return account, nil
	}
	if receiver.OwnerAccountID == nil || *receiver.OwnerAccountID < 1 {
		return account, errors.New("native receiver owner is unavailable")
	}
	owner, err := repo.GetAccount(ctx, *receiver.OwnerAccountID)
	if err != nil {
		return account, errors.New("native receiver owner is unavailable")
	}
	if owner.ID != *receiver.OwnerAccountID || !owner.Enabled || owner.LoginID() == "" || domain.NormalizeMailboxType(owner.MailboxType) != domain.MailboxTypeICloud {
		return account, errors.New("native receiver owner is unavailable")
	}
	account.AppleLoginID = owner.LoginID()
	account.Proxy = nil
	if owner.Proxy != nil {
		proxyCopy := *owner.Proxy
		proxyCopy.AccountID = owner.ID
		account.Proxy = &proxyCopy
	}
	return account, nil
}

// pinSharedReceiverAccount binds a shared receiver's egress proxy to a single
// deterministic account (receiver owner first, else the lowest-ID enabled bound
// member, else direct/default egress) so a shared physical IMAP connection does
// not drift across triggering member proxies.
func pinSharedReceiverAccount(ctx context.Context, repo any, receiver domain.MailReceiver, fallback domain.Account) (domain.Account, error) {
	if receiver.ReceiverType == domain.ReceiveModeNative {
		getter, ok := repo.(interface {
			GetAccount(context.Context, int64) (domain.Account, error)
		})
		if !ok {
			return fallback, errors.New("native receiver owner is unavailable")
		}
		return nativeReceiverOwnerAccount(ctx, getter, receiver, fallback)
	}
	if !receiver.Shared {
		return fallback, nil
	}
	pinned := fallback
	// Use -receiver.ID as the shared physical connection carrier ID (mirroring
	// mailbox_events.go) so a proxy owned by another member passes ownership
	// checks, decrypts with proxy.AccountID as AAD, and pools stably by receiver.
	if receiver.ID > 0 {
		pinned.ID = -receiver.ID
	}
	pinned.Proxy = nil
	assignProxy := func(owner domain.Account) {
		if owner.Proxy != nil && owner.Proxy.Enabled {
			proxyCopy := *owner.Proxy
			if proxyCopy.AccountID == 0 {
				proxyCopy.AccountID = owner.ID
			}
			pinned.Proxy = &proxyCopy
		}
	}
	if receiver.OwnerAccountID != nil && *receiver.OwnerAccountID > 0 {
		if getter, ok := repo.(interface {
			GetAccount(context.Context, int64) (domain.Account, error)
		}); ok {
			if owner, err := getter.GetAccount(ctx, *receiver.OwnerAccountID); err == nil && owner.ID == *receiver.OwnerAccountID && owner.Enabled {
				assignProxy(owner)
			}
		}
		return pinned, nil
	}
	if lister, ok := repo.(interface {
		ListAccountsByReceiver(context.Context, int64) ([]domain.Account, error)
	}); ok {
		if members, err := lister.ListAccountsByReceiver(ctx, receiver.ID); err == nil {
			var anchor *domain.Account
			for i := range members {
				member := members[i]
				if !member.Enabled || member.ID < 1 {
					continue
				}
				if anchor == nil || member.ID < anchor.ID {
					copyMember := member
					anchor = &copyMember
				}
			}
			if anchor != nil {
				assignProxy(*anchor)
			}
		}
	}
	return pinned, nil
}
