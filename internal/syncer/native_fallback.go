package syncer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
)

type nativeMailAttemptKey struct{}

func (m *Manager) nativeMailAttempt(ctx context.Context, account domain.Account) context.Context {
	if domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeNative {
		if identity, err := nativeMailIdentity(ctx, m.repo, m.cipher, account); err == nil {
			return context.WithValue(ctx, nativeMailAttemptKey{}, identity)
		}
	}
	return ctx
}

func nativeMailIdentity(ctx context.Context, repo, cipher any, account domain.Account) ([32]byte, error) {
	identity, _, err := nativeMailCapability(ctx, repo, cipher, account)
	return identity, err
}

// Only credential changes invalidate a denial; refreshing service URLs does not.
func nativeMailCapability(ctx context.Context, repo, cipher any, account domain.Account) ([32]byte, bool, error) {
	identity := mailboxWatchIdentity(account)
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
		return identity, false, nil
	}
	if sessions, ok := repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	}); ok {
		session, err := sessions.GetNativeSession(ctx, account.ID)
		if err != nil {
			return identity, false, err
		}
		if decryptor, ok := cipher.(interface {
			DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error)
		}); ok {
			secrets, err := decryptor.DecryptNativeSession(account.ID, session.SessionCiphertext, account.LoginID())
			if err != nil {
				return identity, false, err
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
			denied := session.Status == "authenticated" && domain.NormalizeEmail(session.AppleID) == account.LoginID() &&
				domain.NormalizeEmail(secrets.AppleID) == account.LoginID() && secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] == digest
			return identity, denied, nil
		}
	}
	return identity, false, nil
}

func (m *Manager) NativeMailFallback(ctx context.Context, account domain.Account) bool {
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
		return false
	}
	identity, denied, err := nativeMailCapability(ctx, m.repo, m.cipher, account)
	if err != nil {
		return false
	}
	if denied {
		m.rememberNativeMailFallback(account.ID, identity)
		return true
	}
	m.nativeMailMu.Lock()
	previous, exists := m.nativeMailUnavailable[account.ID]
	if exists && previous != identity {
		delete(m.nativeMailUnavailable, account.ID)
		exists = false
	}
	m.nativeMailMu.Unlock()
	return exists
}

func (m *Manager) rememberNativeMailFallback(id int64, identity [32]byte) {
	m.nativeMailMu.Lock()
	defer m.nativeMailMu.Unlock()
	if m.nativeMailUnavailable == nil {
		m.nativeMailUnavailable = make(map[int64][32]byte)
	}
	if _, exists := m.nativeMailUnavailable[id]; !exists && len(m.nativeMailUnavailable) >= 4096 {
		for other := range m.nativeMailUnavailable {
			delete(m.nativeMailUnavailable, other)
			break
		}
	}
	m.nativeMailUnavailable[id] = identity
}

func (m *Manager) useNativeMailFallback(ctx context.Context, account domain.Account, cause error) bool {
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative || !mailfetch.IsNativeMailUnavailable(cause) || ctx.Err() != nil {
		return false
	}
	identity, denied, err := nativeMailCapability(ctx, m.repo, m.cipher, account)
	if err == nil {
		// A rejection from an in-flight old login must not disable a newer
		// session that was published while the IMAP request was running.
		if attempted, ok := ctx.Value(nativeMailAttemptKey{}).([32]byte); ok && attempted != identity && !denied {
			return true
		}
		m.rememberNativeMailFallback(account.ID, identity)
	}
	return true
}

// WrapMailboxWatch shares the ATOKEN capability learned by reads and IDLE.
// Managed-gateway accounts stop notification reconnects for this session.
func (m *Manager) WrapMailboxWatch(watch MailboxWatchFunc) MailboxWatchFunc {
	return func(ctx context.Context, account domain.Account, password string, notify func()) error {
		if m.isSelfHealIsolated(ctx, account.ID) {
			m.evictMailConnection(account.ID)
			return ErrAccountQuarantined
		}
		if m.NativeMailFallback(ctx, account) {
			return domain.ErrNativeMailUnavailable
		}
		ctx = m.nativeMailAttempt(ctx, account)
		err := watch(ctx, account, password, notify)
		if m.useNativeMailFallback(ctx, account, err) {
			return domain.ErrNativeMailUnavailable
		}
		return err
	}
}

func (m *Manager) fetchNativeGatewayAlias(ctx context.Context, account domain.Account, alias domain.Alias, known []domain.Alias) (domain.MailboxSyncResult, error) {
	if m.webMailFetcher == nil {
		return domain.MailboxSyncResult{}, domain.ErrNativeMailUnavailable
	}
	return m.webMailFetcher(ctx, account, alias, known)
}

func (m *Manager) syncNativeGatewayAccount(ctx context.Context, account domain.Account, aliases []domain.Alias) error {
	if err := m.prepareWebMailSession(ctx, account.ID); err != nil {
		return err
	}
	if m.accountWebMailFetcher != nil {
		result, err := m.accountWebMailFetcher(ctx, account, aliases)
		if err != nil {
			return err
		}
		repo, ok := m.repo.(interface {
			ApplyAccountWebMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error
		})
		if !ok {
			return errors.New("managed account mail persistence unavailable")
		}
		if err := repo.ApplyAccountWebMailboxSync(ctx, account, aliases, result, time.Now().UTC()); err != nil {
			return err
		}
		if result.AfterPublish != nil {
			if err := result.AfterPublish(ctx); err != nil {
				return err
			}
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
		now := time.Now().UTC()
		if observed, ok := m.repo.(interface {
			ApplyObservedAliasMailboxSync(context.Context, domain.Account, domain.Alias, domain.MailboxSyncResult, time.Time, bool) error
		}); ok {
			err = observed.ApplyObservedAliasMailboxSync(ctx, account, alias, result, now, true)
		} else if repo, ok := m.repo.(webMailRepository); ok {
			err = repo.ApplyAliasWebMailboxSync(ctx, account.UpdatedAt, alias, result, now)
		} else {
			err = errors.New("managed native mail persistence unavailable")
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if result.AfterPublish != nil {
			if err := result.AfterPublish(ctx); err != nil {
				errs = append(errs, err)
				continue
			}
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
