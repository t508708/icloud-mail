package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var ErrWebMailLoginRequired = errors.New("WEB_MAIL_AUTH_REQUIRED: 网页收件登录待恢复，请重新登录 iCloud Web 目录连接")

type webMailReader interface {
	ReadAliasMail(context.Context, apple.Session, string) (apple.WebMailResult, apple.Session, error)
}

type webMailOptionsReader interface {
	ReadMailboxMailWithOptions(context.Context, apple.Session, apple.WebMailReadOptions) (apple.WebMailResult, apple.Session, error)
}

type archivedUIDByValidityLister interface {
	ListArchivedUIDsByValidity(context.Context, int64, int64) (map[uint32]map[uint32]struct{}, error)
}

type accountIMAPStateReader interface {
	GetIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error)
}

func (s *Service) ReadAccountWebMailLocked(ctx context.Context, account domain.Account) (apple.WebMailResult, error) {
	if !account.Enabled {
		return apple.WebMailResult{}, store.ErrAccountDisabled
	}
	return s.readWebMailLocked(ctx, account, "", false)
}

// ReadAliasWebMailLocked is called with the sync manager's account lock held.
// It never starts a password login, refreshes a directory, or takes that lock again.
func (s *Service) ReadAliasWebMailLocked(ctx context.Context, account domain.Account, alias domain.Alias) (apple.WebMailResult, error) {
	if !account.Enabled || !alias.Enabled || alias.AccountID != account.ID {
		return apple.WebMailResult{}, store.ErrAccountDisabled
	}
	return s.readWebMailSourceWithAliasLocked(ctx, account, account, alias.ID, alias.Address, false)
}

// ReadSharedReceiverWebMailLocked uses only the explicit session owner and
// returns the complete bounded INBOX response for source-level dispatch.
func (s *Service) ReadSharedReceiverWebMailLocked(ctx context.Context, receiver domain.MailReceiver, owner domain.Account) (apple.WebMailResult, error) {
	if !receiver.Shared || !receiver.Enabled || receiver.ReceiverType != domain.ReceiveModeWebmail || receiver.OwnerAccountID == nil || *receiver.OwnerAccountID != owner.ID || !owner.Enabled {
		return apple.WebMailResult{}, store.ErrICloudMailboxRequired
	}
	if receiver.Email != "" && !sameEmail(receiver.Email, owner.Email) && !sameEmail(receiver.Email, owner.LoginID()) {
		return apple.WebMailResult{}, ErrAccountMismatch
	}
	return s.readWebMailLocked(ctx, owner, "", true)
}

func (s *Service) readWebMailLocked(ctx context.Context, account domain.Account, address string, shared bool) (apple.WebMailResult, error) {
	return s.readWebMailSourceLocked(ctx, account, account, address, shared)
}

func (s *Service) readWebMailSourceLocked(ctx context.Context, account, expected domain.Account, address string, shared bool) (apple.WebMailResult, error) {
	return s.readWebMailSourceWithAliasLocked(ctx, account, expected, 0, address, shared)
}

func (s *Service) readWebMailSourceWithAliasLocked(ctx context.Context, account, expected domain.Account, aliasID int64, address string, shared bool) (apple.WebMailResult, error) {
	if !shared && domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeNone {
		return apple.WebMailResult{}, domain.ErrReceiveModeUnconfigured
	}
	ctx, finish, flowErr := s.beginRuntimeFlow(ctx, account.ID)
	if flowErr != nil {
		return apple.WebMailResult{}, flowErr
	}
	defer finish()
	var release func()
	if shared {
		var err error
		release, err = s.acquireOperation(ctx, account.ID)
		if err != nil {
			return apple.WebMailResult{}, err
		}
		defer func() {
			if release != nil {
				release()
			}
		}()
		current, err := s.repo.GetAccount(ctx, account.ID)
		if err != nil {
			return apple.WebMailResult{}, err
		}
		if !current.Enabled || !sameIdentity(identityOf(current), identityOf(expected)) {
			return apple.WebMailResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		expected = current
		account = current
		account.ReceiveMode = domain.ReceiveModeWebmail
		account.IMAPHost, account.IMAPPort = domain.DefaultIMAPHost, domain.DefaultIMAPPort
		account.IMAPUsername = account.Email
	}
	if err := s.checkAntiBanGuard(ctx, account, false); err != nil {
		return apple.WebMailResult{}, err
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return apple.WebMailResult{}, err
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud || domain.UsesForwardedICloudIMAP(account) {
		return apple.WebMailResult{}, store.ErrICloudMailboxRequired
	}
	record, session, err := s.loadSession(ctx, account.ID)
	if err != nil {
		if errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrSessionExpired) {
			return apple.WebMailResult{}, ErrWebMailLoginRequired
		}
		return apple.WebMailResult{}, err
	}
	// A failed mail authentication pauses mail requests until a later trusted
	// Web login/validation. Keep the independently usable HME/Account sessions.
	if strings.HasPrefix(account.LastSyncError, "WEB_MAIL_AUTH_REQUIRED") && account.LastSyncedAt != nil &&
		(record.LastValidatedAt == nil || !record.LastValidatedAt.After(*account.LastSyncedAt)) {
		return apple.WebMailResult{}, ErrWebMailLoginRequired
	}
	var result apple.WebMailResult
	var updated apple.Session
	headOnly := address != "" && !shared
	if optReader, ok := s.client.(webMailOptionsReader); ok {
		opts := apple.WebMailReadOptions{
			AliasAddress: address,
			HeadOnly:     headOnly,
		}
		if shared {
			opts.AliasAddress = ""
		}
		if !shared && sameIdentity(identityOf(account), identityOf(expected)) && sameAccountReceiver(account, expected) {
			if aliasID > 0 {
				if lister, ok := s.repo.(archivedUIDByValidityLister); ok {
					if known, kErr := lister.ListArchivedUIDsByValidity(ctx, account.ID, aliasID); kErr == nil {
						opts.KnownUIDsByValidity = known
					}
				}
			} else if account.ReceiverID == nil {
				if stateReader, ok := s.repo.(accountIMAPStateReader); ok {
					if imapState, sErr := stateReader.GetIMAPSyncState(ctx, account.ID); sErr == nil && imapState.UIDValidity > 0 && imapState.LastUID > 0 {
						opts.MaxDispatchedUIDByValidity = map[uint32]uint32{imapState.UIDValidity: imapState.LastUID}
					} else if errors.Is(sErr, store.ErrNotFound) {
						opts.MaxDispatchedUIDByValidity = map[uint32]uint32{}
					}
				}
			}
		}
		result, updated, err = optReader.ReadMailboxMailWithOptions(appleCtx, session, opts)
	} else if shared || address == "" {
		reader, ok := s.client.(interface {
			ReadSharedReceiverMail(context.Context, apple.Session) (apple.WebMailResult, apple.Session, error)
		})
		if !ok {
			return apple.WebMailResult{}, errors.New("shared webmail reader unavailable")
		}
		result, updated, err = reader.ReadSharedReceiverMail(appleCtx, session)
	} else {
		reader, ok := s.client.(webMailReader)
		if !ok {
			return apple.WebMailResult{}, errors.New("web mail reader unavailable")
		}
		result, updated, err = reader.ReadAliasMail(appleCtx, session, address)
	}
	if err != nil {
		if errors.Is(err, apple.ErrWebMailAuthentication) {
			// Release operation lock before calling lock-acquiring session invalidation and demand helpers.
			if release != nil {
				release()
				release = nil
			}
			recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = s.expireWebSessionPreservingTrustIfCurrent(recoverCtx, account.ID, record)
			_, _ = s.requestHMEConnection(recoverCtx, 0, account.ID, domain.HMEIntentWebmail, domain.AutoLoginChannelICloudWeb, hmeOperationDemand)
			return apple.WebMailResult{}, ErrWebMailLoginRequired
		}
		return apple.WebMailResult{}, fmt.Errorf("网页按需收件未完成: %w", err)
	}
	if err := validateSessionDSID(session.DSID, updated); err != nil {
		return apple.WebMailResult{}, err
	}
	if !sameEmail(updated.AppleID, record.AppleID) {
		return apple.WebMailResult{}, ErrAccountMismatch
	}
	var saved domain.AppleWebSession
	priorCursor := session.WebMailCursor
	priorState := session.WebMailState
	// 归档发布前仅落盘刷新后的会话/认证态，保留读信前的游标与同步态，防止崩溃丢信。
	prePublish := updated
	prePublish.WebMailCursor = priorCursor
	prePublish.WebMailState = priorState
	publish := func() error {
		if shared {
			current, err := s.repo.GetAccount(ctx, account.ID)
			if err != nil {
				return err
			}
			if !current.Enabled || !current.UpdatedAt.Equal(expected.UpdatedAt) || !sameIdentity(identityOf(current), identityOf(expected)) || !sameAccountProxy(current.Proxy, expected.Proxy) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			latest, err := s.repo.GetAppleWebSession(ctx, account.ID)
			if err != nil {
				return err
			}
			if !latest.Authenticated || latest.Ciphertext != record.Ciphertext || !latest.CreatedAt.Equal(record.CreatedAt) || !latest.UpdatedAt.Equal(record.UpdatedAt) || latest.AppleID != record.AppleID || latest.Region != record.Region {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
		}
		var saveErr error
		saved, saveErr = s.saveWebSessionIfCurrent(ctx, expected, record, prePublish)
		return saveErr
	}
	if shared {
		// 遵守全仓唯一锁序（AccountLock -> operationLock）：释放 operation 槽位后再获取 AccountLock，
		// 避免与常规同步路径（持 AccountLock 等 operationLock）构成 AB-BA 死锁。
		if release != nil {
			release()
			release = nil
		}
		err = s.locker.WithAccountLock(ctx, account.ID, publish)
	} else {
		err = publish()
	}
	if err != nil {
		return apple.WebMailResult{}, err
	}
	var publishMu sync.Mutex
	published := false
	nextCursor := result.NextCursor
	nextState := result.NextState
	result.AfterPublish = func(publishCtx context.Context) error {
		publishMu.Lock()
		defer publishMu.Unlock()
		if published {
			return nil
		}
		commit := func() error {
			current, err := s.repo.GetAccount(publishCtx, account.ID)
			if err != nil {
				return err
			}
			// Archive publication changes sync timestamps. Configuration and identity
			// still have to match the account that produced this page.
			if !current.Enabled || current.MailboxConfigVersion != expected.MailboxConfigVersion || current.MailTransportVersion != expected.MailTransportVersion || !sameIdentity(identityOf(current), identityOf(expected)) || !sameAccountProxy(current.Proxy, expected.Proxy) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			nextSession := updated
			if headOnly {
				nextSession.WebMailCursor = priorCursor
			} else {
				nextSession.WebMailCursor = nextCursor
			}
			if nextState != nil {
				nextSession.WebMailState = nextState
			}
			newSaved, err := s.saveWebSessionIfCurrent(publishCtx, current, saved, nextSession)
			if err != nil {
				return err
			}
			saved = newSaved
			updated = nextSession
			return nil
		}
		var err error
		if shared {
			err = s.locker.WithAccountLock(publishCtx, account.ID, commit)
		} else {
			err = commit()
		}
		if err == nil {
			published = true
		}
		return err
	}
	result.DeliveryEmails = domain.MergeDirectDeliveryEmails(
		result.DeliveryEmails,
		updated.PrimaryEmail,
		updated.ICloudAppleIDAlias,
		session.PrimaryEmail,
		session.ICloudAppleIDAlias,
	)
	return result, nil
}

func (s *Service) saveWebSessionIfCurrent(ctx context.Context, account domain.Account, expected domain.AppleWebSession, session apple.Session) (domain.AppleWebSession, error) {
	repo, ok := s.repo.(interface {
		SaveAppleWebSessionIfCurrent(context.Context, domain.Account, domain.AppleWebSession, domain.AppleWebSession) (domain.AppleWebSession, error)
	})
	if !ok {
		return domain.AppleWebSession{}, errors.New("atomic Web session persistence unavailable")
	}
	payload, err := json.Marshal(session)
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	ciphertext, err := s.encryptAppleSessionPayload(ctx, account.ID, LocalCodePurposeICloudWeb, string(payload))
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	validatedAt := session.ValidatedAt
	if validatedAt.IsZero() {
		validatedAt = s.now().UTC()
	}
	saved, err := repo.SaveAppleWebSessionIfCurrent(ctx, account, expected, withSessionRefreshProjection(domain.AppleWebSession{AccountID: account.ID, Ciphertext: ciphertext, AppleID: strings.TrimSpace(session.AppleID), Region: publicRegion(string(session.Region)), Authenticated: true, LastValidatedAt: &validatedAt}, session))
	if errors.Is(err, store.ErrNativeAccountChanged) || errors.Is(err, store.ErrNotFound) {
		return domain.AppleWebSession{}, wrapError(CodeAccountChanged, ErrAccountChanged, err)
	}
	if err == nil {
		s.NotifyAutomaticLogin(account.ID)
	}
	return saved, err
}

func sameAccountReceiver(a, b domain.Account) bool {
	if a.ReceiverID == nil && b.ReceiverID == nil {
		return true
	}
	return a.ReceiverID != nil && b.ReceiverID != nil && *a.ReceiverID == *b.ReceiverID
}
