package hmesync

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

var aliasLabelPrefixes = [...]string{"晨光收件", "星河收件", "清风收件", "远山收件", "微澜收件"}

func newAliasCreationMetadata() (label, note string, err error) {
	randomBytes := make([]byte, 5)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", "", err
	}
	prefix := aliasLabelPrefixes[int(randomBytes[0])%len(aliasLabelPrefixes)]
	return prefix + "-" + strings.ToUpper(hex.EncodeToString(randomBytes[1:])), "", nil
}

const (
	CodeAccountLoginRequired  = "APPLE_ACCOUNT_LOGIN_REQUIRED"
	CodeAccountSessionExpired = "APPLE_ACCOUNT_SESSION_EXPIRED"
)

type accountClient interface {
	SignInAccount(context.Context, string, string, apple.Region, *apple.AccountSession) (apple.AccountSession, bool, error)
	VerifyAccountCode(context.Context, apple.AccountSession, string) (apple.AccountSession, error)
	CreateAccountAlias(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error)
}

type accountAliasCompleter interface {
	CompleteAccountAlias(context.Context, apple.AccountSession, string, string, string) (apple.Alias, apple.AccountSession, error)
}

type accountAliasReader interface {
	GetAccountAlias(context.Context, apple.AccountSession, apple.Alias) (apple.Alias, apple.AccountSession, error)
}

type accountAuthChallenge struct {
	id                  string
	owner               int64
	identity            accountIdentity
	proxy               *domain.AccountProxyConfig
	session             apple.AccountSession
	expires             time.Time
	attempts            int
	localCode           bool
	lastCodeRequestedAt time.Time
	codeRequestCount    int
}

func newChallengeID() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func accountSessionInfo(session *apple.AccountSession) SessionInfo {
	if session == nil || session.APIKey == "" || session.AuthenticatedAt.IsZero() {
		return SessionInfo{Status: StatusLoginRequired, Health: "login_required"}
	}
	info := SessionInfo{
		Status: StatusAuthenticated, AppleID: session.AppleID, Region: publicRegion(string(session.Region)),
		AuthenticatedAt: &session.AuthenticatedAt, ExpiresAt: &session.ExpiresAt,
		Health: "healthy", RefreshFailures: session.RefreshFailures,
	}
	if !session.RefreshedAt.IsZero() {
		info.LastRefreshedAt = &session.RefreshedAt
	}
	if session.RefreshRejected {
		info.Health = "login_required"
	} else {
		next := session.NextRefreshAt()
		if !next.IsZero() {
			info.NextRefreshAt = &next
		}
		if session.RefreshFailures > 0 {
			info.Health = "retry_wait"
			if !session.RefreshAfter.IsZero() {
				info.NextRetryAt = &session.RefreshAfter
			}
		}
	}
	return info
}

const accountRootSessionLifetime = 8 * time.Hour

// accountRootSessionRefreshable reports whether the saved apple_account session
// still carries a root credential (non-expired cookies or session token) that
// can renew the short-lived (~15m) caw-at access token via RefreshAccountSession
// without triggering a full SRP + 2FA login.
func accountRootSessionRefreshable(session *apple.AccountSession, now time.Time) bool {
	if session == nil || session.RefreshRejected || strings.TrimSpace(session.APIKey) == "" || strings.TrimSpace(session.SCNT) == "" {
		return false
	}
	hasRootCredential := strings.TrimSpace(session.SessionToken) != ""
	if !hasRootCredential && len(session.Cookies) > 0 {
		for _, cookie := range session.Cookies {
			if strings.TrimSpace(cookie.Name) == "" || strings.TrimSpace(cookie.Value) == "" {
				continue
			}
			if cookie.Expires.IsZero() || cookie.Expires.After(now) {
				hasRootCredential = true
				break
			}
		}
	}
	if !hasRootCredential {
		return false
	}
	anchor := session.RefreshedAt
	if anchor.IsZero() {
		anchor = session.AuthenticatedAt
	}
	if anchor.IsZero() {
		return false
	}
	return now.Before(anchor.Add(accountRootSessionLifetime))
}

func (s *Service) GetAccountSession(ctx context.Context, id int64) (SessionInfo, error) {
	if s.isAccountPermanentlyLocked(ctx, id) {
		return SessionInfo{}, store.ErrNotFound
	}
	session, err := s.readAccountManagementSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return SessionInfo{Status: StatusLoginRequired, Health: "login_required"}, nil
	}
	if err != nil {
		return SessionInfo{}, err
	}
	now := s.now()
	info := accountSessionInfo(session)
	if _, directory := s.client.(accountDirectoryLister); directory && session.SCNT == "" {
		info.Status, info.Health = StatusExpired, "login_required"
	}
	if session.RefreshRejected {
		info.Status = StatusExpired
		if info.Health != "retry_wait" {
			info.Health = "login_required"
		}
	} else if info.ExpiresAt != nil && !info.ExpiresAt.IsZero() && !info.ExpiresAt.After(now) {
		// 短生命周期 caw-at（约 15 分钟）到期但根会话凭证仍有效时，保留可免密刷新态，
		// 仅当根会话凭证缺失或已超出根会话周期才判为 StatusExpired。
		if !accountRootSessionRefreshable(session, now) {
			info.Status = StatusExpired
			if info.Health != "retry_wait" {
				info.Health = "login_required"
			}
		}
	}
	return info, nil
}

func accountCreationSessionUsable(session *apple.AccountSession, now time.Time) bool {
	return session != nil && session.APIKey != "" && !session.RefreshRejected &&
		(session.ExpiresAt.IsZero() || session.ExpiresAt.After(now) || accountRootSessionRefreshable(session, now))
}

// Scheduler availability reads local native or browser session material.
func (s *Service) CreationChannelAvailability(ctx context.Context, id int64) (domain.CreationChannelAvailability, error) {
	return s.creationChannelAvailability(ctx, id, false)
}

func (s *Service) creationChannelAvailability(ctx context.Context, id int64, manual bool) (domain.CreationChannelAvailability, error) {
	var result domain.CreationChannelAvailability
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil || !account.Enabled {
		return result, err
	}
	if result.AppleNative, err = s.nativeHMEForOperation(ctx, id); err != nil || result.AppleNative {
		return result, err
	}
	web, err := s.GetSession(ctx, id)
	if err != nil {
		return result, err
	}
	result.ICloudWeb = web.Status == StatusAuthenticated
	if !s.supportsAccountHMEOperation(domain.HMEIntentCreate) {
		return result, nil
	}
	managed, err := s.readAccountManagementSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) || Code(err) == CodeAccountSessionExpired {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.AppleAccount = accountCreationSessionUsable(managed, s.now()) && managed.SCNT != "" && sameEmail(managed.AppleID, account.LoginID()) &&
		(manual || managed.RefreshFailures == 0 || !managed.RefreshAfter.After(s.now()))
	if result.AppleAccount && !manual {
		pausedUntil, pauseErr := s.creationChannelPausedUntil(ctx, id, "apple_account")
		if pauseErr != nil {
			return result, pauseErr
		}
		if s.now().Before(pausedUntil) {
			result.AppleAccount = false
		}
	}
	return result, nil
}

// DemandScheduledCreationRecovery wakes background automatic login when an
// active automatic alias schedule has fallen back from native HME (or has no
// native HME) and a creation channel is genuinely expired/unavailable on a
// skipped slot. It never wakes channels that are merely paused by 429 cooldown,
// healthy but temporarily backing off, in a terminal needs_action dead-letter
// state, or already demanded within channelDemandTTL.
func (s *Service) DemandScheduledCreationRecovery(ctx context.Context, id int64, channels domain.CreationChannelAvailability) {
	if s == nil || id < 1 || channels.AppleNative || (channels.AppleAccount && channels.ICloudWeb) {
		return
	}
	if s.isPanicStopActive(ctx) || s.isAccountRiskFrozen(ctx, id) {
		return
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil || !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if err != nil || !config.Enabled {
		return
	}

	targetChannel := ""
	if !channels.AppleAccount && s.scheduledRecoveryAccountCandidate(ctx, account, config) {
		targetChannel = domain.AutoLoginChannelAppleAccount
	} else if !channels.ICloudWeb && s.scheduledRecoveryWebCandidate(ctx, account, config) {
		targetChannel = domain.AutoLoginChannelICloudWeb
	}
	if targetChannel == "" {
		return
	}

	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	demanded := false
	_ = s.WithAutoLoginSettingsLock(persistCtx, id, func() error {
		if s.isPanicStopActive(persistCtx) || s.isAccountRiskFrozen(persistCtx, id) {
			return nil
		}
		latestAccount, accErr := s.repo.GetAccount(persistCtx, id)
		if accErr != nil || !latestAccount.Enabled || domain.NormalizeMailboxType(latestAccount.MailboxType) != domain.MailboxTypeICloud {
			return accErr
		}
		current, cfgErr := repo.GetAccountAutoLoginConfig(persistCtx, id)
		if cfgErr != nil || !current.Enabled {
			return cfgErr
		}
		// Re-verify channel expiry, cooldown, terminal state, and pending demand
		// under the settings lock so a concurrent manual login is never clobbered.
		lockedTarget := ""
		if !channels.AppleAccount && s.scheduledRecoveryAccountCandidate(persistCtx, latestAccount, current) {
			lockedTarget = domain.AutoLoginChannelAppleAccount
		} else if !channels.ICloudWeb && s.scheduledRecoveryWebCandidate(persistCtx, latestAccount, current) {
			lockedTarget = domain.AutoLoginChannelICloudWeb
		}
		if lockedTarget == "" {
			return nil
		}
		demanded = s.saveAutomaticChannelDemand(persistCtx, current, lockedTarget, false)
		return nil
	})
	if demanded {
		s.NotifyAutomaticLogin(id)
	}
}

func (s *Service) scheduledRecoveryAccountCandidate(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig) bool {
	if !s.supportsAccountHMEOperation(domain.HMEIntentCreate) {
		return false
	}
	if pausedUntil, err := s.creationChannelPausedUntil(ctx, account.ID, domain.AutoLoginChannelAppleAccount); err != nil || s.now().Before(pausedUntil) {
		return false
	}
	if !s.scheduledRecoveryStateEligible(ctx, config, domain.AutoLoginChannelAppleAccount) {
		return false
	}
	expired, err := s.hasExpiredAccountCreationSession(ctx, account)
	return err == nil && expired
}

func (s *Service) scheduledRecoveryWebCandidate(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig) bool {
	if pausedUntil, err := s.creationChannelPausedUntil(ctx, account.ID, domain.AutoLoginChannelICloudWeb); err != nil || s.now().Before(pausedUntil) {
		return false
	}
	if !s.scheduledRecoveryStateEligible(ctx, config, domain.AutoLoginChannelICloudWeb) {
		return false
	}
	web, err := s.GetSession(ctx, account.ID)
	if err != nil || web.Status == StatusAuthenticated {
		return false
	}
	if row, rowErr := s.repo.GetAppleWebSession(ctx, account.ID); rowErr == nil && !row.Authenticated {
		return true
	}
	if hasHistory, histErr := s.automaticChannelHasLoginHistory(ctx, account.ID, domain.AutoLoginChannelICloudWeb); histErr == nil && hasHistory {
		return true
	}
	return false
}

func (s *Service) scheduledRecoveryStateEligible(ctx context.Context, config domain.AccountAutoLoginConfig, channel string) bool {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return false
	}
	state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	if state.ConfigRevision != config.Revision {
		return true
	}
	if isTerminalAutoLoginAction(state) {
		return false
	}
	if s.channelDemandPending(ctx, config, channel, state, nil) {
		return false
	}
	return true
}

// Refresh under the same account lock as creation, so waiting batches retain
// management cookies without overwriting concurrent Web-session changes.
func (s *Service) KeepAliveAccountSession(ctx context.Context, id int64) error {
	s.MarkExplicitManagementDemand(id)
	return s.keepAliveAccountSessionWithPolicy(ctx, id, false, false, nil)
}

func (s *Service) KeepAliveWebSessionManual(ctx context.Context, id int64) error {
	result := s.KeepAliveWebSessionsManual(ctx, id)
	return errors.Join(result.AppleAccount, result.ICloudWeb)
}

type ManualWebKeepAliveResult struct {
	AppleAccount error
	ICloudWeb    error
}

func (s *Service) KeepAliveWebSessionsManual(ctx context.Context, id int64) ManualWebKeepAliveResult {
	s.MarkExplicitManagementDemand(id)
	ctx = netproxy.WithManualEgress(ctx)
	var result ManualWebKeepAliveResult
	accountCtx, cancel := context.WithTimeout(ctx, keepAliveBackgroundRecoveryTimeout)
	accountErr, rejected, missing := s.keepAliveAccountSessionAttempt(accountCtx, id, false, nil)
	if rejected || missing || errors.Is(accountErr, ErrSessionExpired) {
		accountErr = s.manualKeepAliveRecovery(accountCtx, id, domain.AutoLoginChannelAppleAccount)
	}
	result.AppleAccount = accountErr
	cancel()

	webCtx, cancel := context.WithTimeout(ctx, keepAliveBackgroundRecoveryTimeout)
	defer cancel()
	result.ICloudWeb = s.keepAliveICloudWebSession(webCtx, id, nil)
	if errors.Is(result.ICloudWeb, ErrSessionExpired) || errors.Is(result.ICloudWeb, ErrLoginRequired) {
		result.ICloudWeb = s.manualKeepAliveRecovery(webCtx, id, domain.AutoLoginChannelICloudWeb)
	}
	return result
}

func automaticSessionReady(info SessionInfo, region string) bool {
	return info.Status == StatusAuthenticated && (info.Region == "" || region == "" || strings.EqualFold(info.Region, region))
}

func (s *Service) keepAliveAccountSession(ctx context.Context, id int64, onlyDue bool, logger *slog.Logger) error {
	return s.keepAliveAccountSessionWithPolicy(ctx, id, onlyDue, false, logger)
}

func (s *Service) keepAliveAccountSessionWithPolicy(ctx context.Context, id int64, onlyDue bool, manualForce bool, logger *slog.Logger) error {
	if manualForce {
		return s.KeepAliveWebSessionManual(ctx, id)
	}
	if onlyDue && !netproxy.ManualEgress(ctx) && s.isSilentOnDemandWebOnlyAccountByID(ctx, id) {
		return nil
	}
	{
		if native, err := s.nativeAccountSupersedesWebSession(ctx, id); err != nil {
			return err
		} else if native {
			demanded, err := s.accountChannelDemanded(ctx, id)
			if err != nil {
				return err
			}
			if !demanded {
				assisted, assistErr := s.nativeDeviceAssistedWebKeepalive(ctx, id, domain.AutoLoginChannelAppleAccount)
				if assistErr != nil || !assisted {
					return assistErr
				}
			}
		}
	}

	refreshErr, refreshRejected, _ := s.keepAliveAccountSessionAttempt(ctx, id, onlyDue, logger)

	if refreshRejected {
		superseded, _ := s.nativeAccountSupersedesWebSession(ctx, id)
		demanded, _ := s.accountChannelDemanded(ctx, id)
		assisted, _ := s.nativeDeviceAssistedWebKeepalive(ctx, id, domain.AutoLoginChannelAppleAccount)
		if !superseded || demanded || assisted {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			_ = s.WithAutoLoginSettingsLock(persistCtx, id, func() error {
				s.markAutomaticChannelDemandedOnExpiry(persistCtx, id, domain.AutoLoginChannelAppleAccount)
				return nil
			})
			cancel()
			defer s.NotifyAutomaticLogin(id)
			if _, hasDeadline := ctx.Deadline(); hasDeadline && ctx.Err() == nil {
				if s.trySyncKeepAliveRecovery(ctx, id, domain.AutoLoginChannelAppleAccount, logger) {
					return nil
				}
			}
		}
	}
	return refreshErr
}

func (s *Service) keepAliveAccountSessionAttempt(ctx context.Context, id int64, onlyDue bool, logger *slog.Logger) (err error, refreshRejected bool, missingSession bool) {
	ctx, finish, flowErr := s.beginRuntimeFlow(ctx, id)
	if flowErr != nil {
		return flowErr, false, false
	}
	defer finish()
	client, ok := s.client.(interface {
		RefreshAccountSession(context.Context, apple.AccountSession) (apple.AccountSession, error)
	})
	if !ok {
		if netproxy.ManualEgress(ctx) {
			return wrapError(CodeUpstreamError, ErrUpstream, nil), false, false
		}
		return nil, false, false
	}
	notifyAutoLogin := false
	defer func() {
		if notifyAutoLogin {
			s.NotifyAutomaticLogin(id)
		}
	}()
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return err, false, false
	}
	defer release()
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return err, false, false
	}
	if !account.Enabled {
		return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil), false, false
	}
	if err := s.checkAntiBanGuard(ctx, account, false); err != nil {
		return err, false, false
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return err, false, false
	}
	managedSession, err := s.readAccountManagementSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, true
	}
	if err != nil {
		return err, false, false
	}
	if accountSessionInfo(managedSession).Status != StatusAuthenticated {
		return nil, false, true
	}
	if onlyDue && !managedSession.NeedsRefresh(s.now()) {
		return nil, false, false
	}
	managed, err := client.RefreshAccountSession(appleCtx, *managedSession)
	if err != nil {
		if risk, ok := classifyAutoLoginRiskError(err); ok {
			s.recordAntiBanRisk(ctx, account, string(managedSession.Region), risk)
		}
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
			return err, false, false
		}
		// Retain the last accepted credentials. Persist retry state so a
		// restart does not turn an upstream outage into a request burst.
		failed := *managedSession
		// RefreshAccountSession returns its working checkpoint on an error. Keep
		// accepted cookie/SCNT rotation from an earlier step, while preserving
		// the last known-good API key and credentials when nothing was accepted.
		if managed.UpdatedAt.After(managedSession.UpdatedAt) {
			failed = managed
		}
		failed.RefreshFailures = min(failed.RefreshFailures+1, 6)
		delay := min(time.Minute*time.Duration(1<<failed.RefreshFailures), 30*time.Minute)
		failed.RefreshAfter = s.now().Add(max(delay, apple.RetryDelay(err)))
		failed.RefreshRejected = explicitWebFailure(err, apple.ErrInvalidSession)
		failed.UpdatedAt = s.now()
		if netproxy.ManualEgress(ctx) {
			failed.RefreshAfter, failed.RefreshFailures = managedSession.RefreshAfter, managedSession.RefreshFailures
		}
		var mappedErr error
		if failed.RefreshRejected {
			mappedErr = wrapError(CodeAccountSessionExpired, ErrSessionExpired, err)
		} else {
			mappedErr = mapAppleError(err, false)
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		if persistErr := s.persistAccountManagementSession(persistCtx, id, identityOf(account), failed); persistErr != nil {
			// The old checkpoint still looks authenticated, so it cannot prove recovery.
			return errors.Join(mappedErr, wrapPersistenceError(persistErr)), false, false
		}
		if !netproxy.ManualEgress(ctx) && failed.RefreshRejected {
			active, _ := s.activeLegacyCreationWorkRequired(persistCtx, id)
			if active || domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
				s.markAutomaticChannelDemandedOnExpiry(persistCtx, id, domain.AutoLoginChannelAppleAccount)
				notifyAutoLogin = true
			}
		}
		if logger != nil {
			logger.Debug("Apple Account 续期状态已保存", "account_id", id, "operation", "apple_account_session_checkpoint",
				"authenticated_at", failed.AuthenticatedAt, "last_renewed_at", failed.RefreshedAt,
				"expires_at", failed.ExpiresAt, "retry_after", failed.RefreshAfter,
				"refresh_rejected", failed.RefreshRejected,
				"session_age_seconds", max(int64(s.now().Sub(failed.AuthenticatedAt).Seconds()), 0))
		}
		return mappedErr, failed.RefreshRejected, false
	}
	if !sameEmail(managed.AppleID, managedSession.AppleID) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil), false, false
	}
	managed.RefreshedAt, managed.UpdatedAt = s.now(), s.now()
	managed.RefreshAfter, managed.RefreshFailures, managed.RefreshRejected = time.Time{}, 0, false
	if err := s.persistAccountManagementSession(ctx, id, identityOf(account), managed); err != nil {
		return err, false, false
	}
	if logger != nil {
		logger.Info("Apple Account 会话已续期", "account_id", id, "operation", "apple_account_session_renew",
			"authenticated_at", managed.AuthenticatedAt, "expires_at", managed.ExpiresAt,
			"next_renew_at", managed.NextRefreshAt(),
			"session_age_seconds", max(int64(s.now().Sub(managed.AuthenticatedAt).Seconds()), 0))
	}
	return nil, false, false
}

func (s *Service) StartAccountAuth(ctx context.Context, owner, id int64, appleID, password string, region apple.Region) (AuthResult, error) {
	return s.StartAccountAuthWithOptions(ctx, owner, id, appleID, password, region, false)
}

func (s *Service) StartAccountAuthWithOptions(ctx context.Context, owner, id int64, appleID, password string, region apple.Region, useLocalDeviceCode bool) (AuthResult, error) {
	defer s.beginForegroundAuth()()
	var result AuthResult
	err := s.withCodePermit(ctx, id, func(ctx context.Context) error {
		var (
			binding   LocalCodeBinding
			localCode bool
			endWindow func()
			err       error
		)
		result, binding, localCode, endWindow, err = s.startAccountAuth(ctx, owner, id, appleID, password, region, useLocalDeviceCode)
		if endWindow != nil {
			defer endWindow()
		}
		if err != nil {
			return err
		}
		if localCode && result.Status == StatusVerificationRequired && binding.ChallengeID != "" {
			result, err = s.tryCompleteInteractiveLocalCode(ctx, owner, id, LocalCodePurposeAccountWeb, result, binding)
			if err != nil {
				return err
			}
		}
		return nil
	})
	s.reportAccountLock(ctx, id, err)
	return result, err
}

func (s *Service) startAccountAuth(ctx context.Context, owner, id int64, appleID, password string, region apple.Region, useLocalDeviceCode bool) (AuthResult, LocalCodeBinding, bool, func(), error) {
	client, ok := s.client.(accountClient)
	if !ok {
		return AuthResult{}, LocalCodeBinding{}, false, nil, wrapError(CodeUpstreamError, ErrUpstream, nil)
	}
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	defer release()
	s.invalidateAutomaticLogin(id)
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	if account.AppleLoginID != "" {
		if !sameEmail(appleID, account.LoginID()) {
			return AuthResult{}, LocalCodeBinding{}, false, nil, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		appleID = account.LoginID()
	}
	appleCtx, localCode, err := s.interactiveAppleContextWithOptions(ctx, account, useLocalDeviceCode)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	webRecord, webErr := s.repo.GetAppleWebSession(ctx, id)
	if webErr != nil && !errors.Is(webErr, store.ErrNotFound) {
		return AuthResult{}, LocalCodeBinding{}, false, nil, webErr
	}
	previous, err := s.readAccountManagementSessionForSignIn(ctx, id, appleID)
	if err != nil && !errors.Is(err, store.ErrNotFound) && Code(err) != CodeAccountSessionExpired {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	if owner < 1 || webErr == nil && !sameEmail(appleID, webRecord.AppleID) {
		return AuthResult{}, LocalCodeBinding{}, false, nil, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	region, err = normalizeRegion(region)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	endWindow := s.beginLocalSignInWindow(id, localCode)
	keepWindow := false
	defer func() {
		if !keepWindow && endWindow != nil {
			endWindow()
		}
	}()
	configRevision, err := s.interactiveAutoLoginRevision(ctx, id)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	managed, verify, err := client.SignInAccount(appleCtx, appleID, password, region, previous)
	password = ""
	if err != nil {
		mapped := mapAppleError(err, false)
		mapped = errors.Join(mapped, s.recordInteractiveAuth(ctx, id, configRevision, domain.AutoLoginChannelAppleAccount, mapped))
		return AuthResult{}, LocalCodeBinding{}, false, nil, mapped
	}
	if !sameEmail(managed.AppleID, appleID) {
		return AuthResult{}, LocalCodeBinding{}, false, nil, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	s.challengeMu.Lock()
	if s.accountAuthChallenges == nil {
		s.accountAuthChallenges = make(map[int64]accountAuthChallenge)
	}
	now := s.now()
	for acctID, existing := range s.accountAuthChallenges {
		if !now.Before(existing.expires) || existing.attempts >= s.maxAttempts {
			delete(s.accountAuthChallenges, acctID)
		}
	}
	delete(s.accountAuthChallenges, id)
	s.challengeMu.Unlock()
	if verify {
		if localCode {
			managed.Verification = deviceVerification(managed.Verification)
		}
		// Reuse the random challenge generator, but keep this flow separate so
		// a new management login never removes the working iCloud Web session.
		flowID, err := newChallengeID()
		if err != nil {
			return AuthResult{}, LocalCodeBinding{}, false, nil, err
		}
		flow := accountAuthChallenge{id: flowID, owner: owner, identity: identityOf(account), proxy: cloneAccountProxy(account.Proxy), session: managed, expires: s.now().Add(s.challengeTTL), localCode: localCode}
		s.challengeMu.Lock()
		s.accountAuthChallenges[id] = flow
		s.challengeMu.Unlock()
		binding, err := s.registerInteractiveChallenge(ctx, account, owner, flowID, LocalCodePurposeAccountWeb, flow.expires)
		if err != nil {
			s.challengeMu.Lock()
			delete(s.accountAuthChallenges, id)
			s.challengeMu.Unlock()
			return AuthResult{}, LocalCodeBinding{}, false, nil, err
		}
		keepWindow = localCode
		return AuthResult{Status: StatusVerificationRequired, ChallengeID: flowID, Verification: verificationInfo(managed.Verification), Session: SessionInfo{Status: StatusVerificationRequired, AppleID: appleID, Region: string(region), ExpiresAt: &flow.expires}}, binding, localCode, endWindow, nil
	}
	if managed.APIKey == "" || managed.AuthenticatedAt.IsZero() {
		return AuthResult{}, LocalCodeBinding{}, false, nil, wrapError(CodeAccountSessionExpired, ErrSessionExpired, nil)
	}
	if err := s.persistAccountManagementSession(ctx, id, identityOf(account), managed); err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	if err := s.recordInteractiveAuth(ctx, id, configRevision, domain.AutoLoginChannelAppleAccount, nil); err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	return AuthResult{Status: StatusAuthenticated, Session: accountSessionInfo(&managed)}, LocalCodeBinding{}, localCode, nil, nil
}

func (s *Service) VerifyAccountAuth(ctx context.Context, owner, id int64, challengeID, code string) (AuthResult, error) {
	return s.verifyAccountAuth(ctx, owner, id, challengeID, code, "", 0)
}

func (s *Service) VerifyAccountAuthWithMethod(ctx context.Context, owner, id int64, challengeID, code, method string, phoneID int64) (AuthResult, error) {
	return s.verifyAccountAuth(ctx, owner, id, challengeID, code, method, phoneID)
}

func (s *Service) verifyAccountAuth(ctx context.Context, owner, id int64, challengeID, code, method string, phoneID int64) (AuthResult, error) {
	defer s.beginForegroundAuth()()
	var result AuthResult
	err := s.withCodePermit(ctx, id, func(ctx context.Context) error {
		var err error
		result, err = s.verifyAccountAuthCode(ctx, owner, id, challengeID, code, method, phoneID)
		return err
	})
	s.reportAccountLock(ctx, id, err)
	return result, err
}

func (s *Service) verifyAccountAuthCode(ctx context.Context, owner, id int64, challengeID, code, method string, phoneID int64) (AuthResult, error) {
	defer func() { code = "" }()
	method = normalizeWebCodeMethod(method)
	client, ok := s.client.(accountClient)
	if !ok {
		return AuthResult{}, wrapError(CodeUpstreamError, ErrUpstream, nil)
	}
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return AuthResult{}, err
	}
	defer release()
	s.invalidateAutomaticLogin(id)
	s.challengeMu.Lock()
	flow, exists := s.accountAuthChallenges[id]
	if !exists || flow.owner != owner || flow.id != challengeID || !s.now().Before(flow.expires) || flow.attempts >= s.maxAttempts {
		s.challengeMu.Unlock()
		return AuthResult{}, wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	s.challengeMu.Unlock()
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return AuthResult{}, err
	}
	if !sameIdentity(flow.identity, identityOf(account)) || !sameAccountProxy(account.Proxy, flow.proxy) {
		return AuthResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return AuthResult{}, err
	}
	appleCtx, method, err = s.webChallengeVerificationContext(appleCtx, flow.localCode, method, flow.session.Verification)
	if err != nil {
		return AuthResult{}, err
	}
	if method == "device" {
		phoneID = 0
	}
	webRecord, webErr := s.repo.GetAppleWebSession(ctx, id)
	if webErr != nil && !errors.Is(webErr, store.ErrNotFound) {
		return AuthResult{}, webErr
	}
	if webErr == nil && !sameEmail(webRecord.AppleID, flow.session.AppleID) {
		return AuthResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	if method != "" {
		updated, selectErr := selectVerification(flow.session.Verification, method, phoneID)
		if selectErr != nil {
			return AuthResult{}, selectErr
		}
		flow.session.Verification = updated
	}
	if err := s.recordSubmittedCode(ctx, id, code); err != nil {
		return AuthResult{}, err
	}
	flow.attempts++
	s.challengeMu.Lock()
	s.accountAuthChallenges[id] = flow
	s.challengeMu.Unlock()
	configRevision, err := s.interactiveAutoLoginRevision(ctx, id)
	if err != nil {
		return AuthResult{}, err
	}
	managed, err := client.VerifyAccountCode(appleCtx, flow.session, code)
	if err != nil {
		flow.session = managed
		s.challengeMu.Lock()
		s.accountAuthChallenges[id] = flow
		s.challengeMu.Unlock()
		mapped := mapAppleError(err, true)
		mapped = errors.Join(mapped, s.recordInteractiveAuth(ctx, id, configRevision, domain.AutoLoginChannelAppleAccount, mapped))
		return AuthResult{}, mapped
	}
	if !sameEmail(managed.AppleID, flow.session.AppleID) || managed.APIKey == "" || managed.AuthenticatedAt.IsZero() {
		return AuthResult{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if err := s.persistAccountManagementSession(ctx, id, identityOf(account), managed); err != nil {
		return AuthResult{}, err
	}
	s.challengeMu.Lock()
	delete(s.accountAuthChallenges, id)
	s.challengeMu.Unlock()
	s.resolveLocalChallenge(ctx, id, challengeID, "consumed")
	if err := s.recordInteractiveAuth(ctx, id, configRevision, domain.AutoLoginChannelAppleAccount, nil); err != nil {
		return AuthResult{}, err
	}
	return AuthResult{Status: StatusAuthenticated, Session: accountSessionInfo(&managed)}, nil
}

func (s *Service) ClearAccountAuth(ctx context.Context, id int64) error {
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	s.invalidateAutomaticLogin(id)
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	s.challengeMu.Lock()
	delete(s.accountAuthChallenges, id)
	s.challengeMu.Unlock()
	if repo, ok := s.repo.(accountSessionRepository); ok {
		if err := repo.DeleteAppleAccountSession(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		s.NotifyAutomaticLogin(id)
	}
	_, web, err := s.loadSession(ctx, id)
	if errors.Is(err, ErrLoginRequired) || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	web.Account = nil
	_, err = s.persistSession(ctx, id, identityOf(account), web)
	return err
}

// Called under the account operation lock. Channel limits are independent;
// an uncertain result or a returned candidate never triggers another create.
func (s *Service) createRemoteAliasWithMode(ctx context.Context, id int64, web apple.Session, legacy AutoAliasClient, channel string, probe bool) (apple.Alias, apple.Session, error) {
	return s.createRemoteAliasWithModeContext(ctx, ctx, id, web, legacy, channel, probe)
}

func (s *Service) createRemoteAliasWithModeContext(ctx, appleCtx context.Context, id int64, web apple.Session, legacy AutoAliasClient, channel string, probe bool) (apple.Alias, apple.Session, error) {
	originCtx := ctx
	label, note, err := newAliasCreationMetadata()
	if err != nil {
		return apple.Alias{}, web, wrapCryptoError(fmt.Errorf("generate alias creation metadata: %w", err))
	}
	if metadata, ok := ctx.Value(creationIntentMetadataKey{}).(creationIntentMetadata); ok {
		label, note = metadata.label, metadata.note
	}
	channels := []string{channel}
	if channel == "auto" {
		channels = []string{"icloud_web"}
		acctReady := accountCreationSessionUsable(web.Account, s.now()) && !domain.WebOnlyCreation(ctx)
		if acctReady && !probe {
			if pausedUntil, pauseErr := s.creationChannelPausedUntil(ctx, id, "apple_account"); pauseErr == nil && s.now().Before(pausedUntil) {
				acctReady = false
			}
		}
		if acctReady {
			channels = []string{"apple_account", "icloud_web"}
			if domain.ScheduledCreationChannel(ctx) == "icloud_web" && !probe {
				channels = []string{"icloud_web", "apple_account"}
			}
		} else if !probe {
			ctx = domain.WithWebOnlyCreation(ctx)
			appleCtx = domain.WithWebOnlyCreation(appleCtx)
		}
	}
	var earliest time.Time
	var waitErr error
	remoteStarted := false
	rememberWait := func(until time.Time, err error) {
		if earliest.IsZero() || until.Before(earliest) {
			earliest, waitErr = until, err
		}
	}
	for _, selected := range channels {
		if isoErr := s.checkScheduledSelfHealIsolation(originCtx, id, probe); isoErr != nil {
			if !remoteStarted {
				return apple.Alias{}, web, &remoteCreationNotStartedError{cause: isoErr}
			}
			return apple.Alias{}, web, isoErr
		}
		if repo, ok := s.repo.(channelPendingRepository); ok && !probe {
			if _, err := repo.GetPendingAutoAliasConfirmationForChannel(ctx, id, selected); err == nil {
				rememberWait(s.now().Add(domain.AppleCreationMinInterval), wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil))
				continue
			} else if !errors.Is(err, store.ErrNotFound) {
				return apple.Alias{}, web, err
			}
		}
		s.operationMu.Lock()
		until := s.creationChannelCooldownLocked(id, selected)
		s.operationMu.Unlock()
		if !probe && s.now().Before(until) {
			rememberWait(until, &apple.Error{Op: "creation channel cooling down", Kind: apple.ErrService, StatusCode: http.StatusTooManyRequests, RetryAfter: until.Sub(s.now())})
			continue
		}
		budget, hasBudget := s.repo.(appleChannelCreationBudgetRepository)
		if !probe && hasBudget {
			if err := budget.ClaimAppleChannelCreationAttempt(ctx, id, selected, s.now()); err != nil {
				var limit *store.AppleCreationBudgetError
				if !errors.As(err, &limit) {
					return apple.Alias{}, web, err
				}
				rememberWait(limit.Until, err)
				continue
			}
		}
		var alias apple.Alias
		var err error
		if err := s.selectCreationIntentChannel(ctx, selected); err != nil {
			return alias, web, &remoteCreationNotStartedError{cause: err}
		}
		if selected == "apple_account" {
			client, ok := s.client.(accountClient)
			if !ok || !accountCreationSessionUsable(web.Account, s.now()) {
				return alias, web, &remoteCreationNotStartedError{cause: wrapError(CodeAccountLoginRequired, ErrLoginRequired, nil)}
			}
			if !sameEmail(web.Account.AppleID, web.AppleID) {
				return alias, web, &remoteCreationNotStartedError{cause: wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)}
			}
			previous := *web.Account
			var managed apple.AccountSession
			remoteStarted = true
			if probe {
				observedAt := s.now()
				s.observeManualCreationAttempt(ctx, id, observedAt)
				s.observeManualChannelCreationAttempt(ctx, id, selected, observedAt)
			}
			alias, managed, err = client.CreateAccountAlias(appleCtx, *web.Account, label, note)
			web.Account = &managed
			if explicitWebFailure(err, apple.ErrInvalidSession) {
				// Keep Web authentication available for synchronization and OTP.
				if managed.APIKey == "" {
					managed = previous
				}
				if !sameEmail(managed.AppleID, previous.AppleID) {
					return alias, web, wrapError(CodeAccountMismatch, ErrAccountMismatch, err)
				}
				managed.RefreshRejected = true
				managed.UpdatedAt = s.now()
				web.Account = &managed
				persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
				persistErr := s.saveAccountManagementSession(persistCtx, id, managed)
				demanded := false
				if persistErr == nil && !probe && (channel == domain.AutoLoginChannelAppleAccount || channel == "auto") {
					demanded = s.markAutomaticChannelDemandedOnExpiry(persistCtx, id, domain.AutoLoginChannelAppleAccount)
				}
				cancel()
				if persistErr != nil {
					return alias, web, errors.Join(wrapPersistenceError(persistErr), err)
				}
				if demanded {
					s.NotifyAutomaticLogin(id)
				}
				err = wrapError(CodeAccountSessionExpired, ErrUpstream, err)
			}
		} else {
			remoteStarted = true
			if probe {
				observedAt := s.now()
				s.observeManualCreationAttempt(ctx, id, observedAt)
				s.observeManualChannelCreationAttempt(ctx, id, selected, observedAt)
			}
			alias, web, err = legacy.CreateAlias(appleCtx, web, label, note)
		}
		err = s.observePacing503(ctx, id, err, probe)
		if strings.TrimSpace(alias.HME) != "" && strings.TrimSpace(alias.Label) == "" {
			alias.Label = label
		}
		if strings.TrimSpace(alias.HME) != "" {
			if selected == "apple_account" {
				alias.Origin = "APPLE_ACCOUNT"
			} else {
				alias.Origin = "ICLOUD_WEB"
			}
			if !probe && apple.IsRateLimited(err) {
				err = s.scopeCreationThrottle(ctx, id, selected, err)
			}
		}
		if probe {
			if err != nil && strings.TrimSpace(alias.HME) == "" && apple.IsRateLimited(err) {
				s.recordObservedManualChannelCooldown(ctx, id, selected, err)
			}
			return alias, web, err
		}
		if err == nil || strings.TrimSpace(alias.HME) != "" || !apple.IsRateLimited(err) {
			return alias, web, err
		}
		var possible interface{ RemoteSideEffectPossible() bool }
		if errors.As(err, &possible) && possible.RemoteSideEffectPossible() {
			return alias, web, err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return alias, web, err
		}
		until = s.now().Add(max(domain.AppleCreationRateLimitCooldown, apple.RetryDelay(err)))
		s.operationMu.Lock()
		s.rememberCreationCooldownLocked(id, selected, until)
		s.operationMu.Unlock()
		if hasBudget {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			persistErr := budget.PauseAppleChannelCreation(persistCtx, id, selected, until)
			cancel()
			if persistErr != nil {
				return alias, web, &creationChannelWaitError{cause: errors.Join(wrapPersistenceError(persistErr), err)}
			}
		}
		rememberWait(until, &apple.Error{Op: "creation channel cooling down", Kind: apple.ErrService, StatusCode: http.StatusTooManyRequests, RetryAfter: until.Sub(s.now()), Err: err})
		if ctx.Err() != nil {
			return alias, web, &creationChannelWaitError{cause: waitErr}
		}
	}
	var resultErr error = &creationChannelWaitError{cause: waitErr}
	if !remoteStarted {
		resultErr = &remoteCreationNotStartedError{cause: resultErr}
	}
	return apple.Alias{}, web, resultErr
}
