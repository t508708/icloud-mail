package syncer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"icloud-api/internal/domain"
)

func (m *Manager) nativeMailAttempt(ctx context.Context, _ domain.Account) context.Context {
	return ctx
}

func nativeMailIdentity(ctx context.Context, repo, cipher any, account domain.Account) ([32]byte, error) {
	identity := mailboxWatchIdentity(account)
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
		return identity, nil
	}
	if sessions, ok := repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	}); ok {
		session, err := sessions.GetNativeSession(ctx, account.ID)
		if err != nil {
			return identity, err
		}
		if decryptor, ok := cipher.(interface {
			DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error)
		}); ok {
			secrets, err := decryptor.DecryptNativeSession(account.ID, session.SessionCiphertext, account.LoginID())
			if err != nil {
				return identity, err
			}
			defer func() {
				if secrets.GSAAppSession != nil {
					secrets.GSAAppSession.Clear()
				}
				clear(secrets.GSTokens)
				clear(secrets.ServiceDataURLs)
			}()
			digest := domain.NativeMailCredentialDigest(account.LoginID(), secrets)
			identity = sha256.Sum256([]byte(fmt.Sprintf("%x\x00%s\x00%s", identity, session.Status, digest)))
			return identity, nil
		}
	}
	return identity, nil
}

// NativeMailFallback always returns false under the Native-First contract:
// native ATOKEN accounts keep their explicit native failure state instead of
// silently waking legacy Webmail sessions. Only accounts explicitly configured
// with receive_mode=webmail use Webmail.
func (m *Manager) NativeMailFallback(_ context.Context, _ domain.Account) bool {
	return false
}

func (m *Manager) useNativeMailFallback(_ context.Context, _ domain.Account, _ error) bool {
	return false
}

// WrapMailboxWatch enforces self-heal quarantine checks and passes through
// native errors directly without silently falling back to legacy Webmail.
func (m *Manager) WrapMailboxWatch(watch MailboxWatchFunc) MailboxWatchFunc {
	return func(ctx context.Context, account domain.Account, password string, notify func()) error {
		if m.isSelfHealIsolated(ctx, account.ID) {
			m.evictMailConnection(account.ID)
			return ErrAccountQuarantined
		}
		return watch(ctx, account, password, notify)
	}
}

func (m *Manager) fetchNativeGatewayAlias(ctx context.Context, account domain.Account, alias domain.Alias, known []domain.Alias) (domain.MailboxSyncResult, error) {
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
		return domain.MailboxSyncResult{}, domain.ErrNativeMailUnavailable
	}
	if m.webMailFetcher == nil {
		return domain.MailboxSyncResult{}, domain.ErrNativeMailUnavailable
	}
	return m.webMailFetcher(ctx, account, alias, known)
}

func (m *Manager) syncNativeGatewayAccount(ctx context.Context, account domain.Account, aliases []domain.Alias) error {
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
		return domain.ErrNativeMailUnavailable
	}
	if err := m.prepareWebMailSession(ctx, account.ID); err != nil {
		return err
	}
	if m.accountWebMailFetcher != nil {
		result, err := m.accountWebMailFetcher(ctx, account, aliases)
		if err != nil {
			return err
		}
		if err := m.publishWebMailAccountResult(ctx, account, aliases, result, false); err != nil {
			return err
		}
		if result.HasMore {
			return ErrSyncPending
		}
		return nil
	}
	var anyHasMore bool
	var errs []error
	for _, alias := range aliases {
		if err := ctx.Err(); err != nil {
			return err
		}
		result, err := m.fetchNativeGatewayAlias(ctx, account, alias, aliases)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := m.publishWebMailAliasResult(ctx, account, alias, result, false); err != nil {
			errs = append(errs, err)
			continue
		}
		if result.HasMore {
			anyHasMore = true
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if anyHasMore {
		return ErrSyncPending
	}
	return nil
}

type AccountWebMailFetcher func(context.Context, domain.Account, []domain.Alias) (domain.MailboxSyncResult, error)

func (m *Manager) SetAccountWebMailFetcher(fetch AccountWebMailFetcher) {
	m.accountWebMailFetcher = fetch
}
