package hmesync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	codeAutoLoginChanged     = "AUTO_LOGIN_CONFIG_CHANGED"
	codeAutoLoginCredentials = "AUTO_LOGIN_CREDENTIALS_UNAVAILABLE"
	codeAutoLoginCodeService = "AUTO_LOGIN_CODE_SERVICE_UNAVAILABLE"
	codeAutoLoginCodeTimeout = "AUTO_LOGIN_NEW_CODE_TIMEOUT"
	codeAutoLoginSuperseded  = "AUTO_LOGIN_SUPERSEDED"
	codeAutoLoginCodeURL     = "AUTO_LOGIN_CODE_URL_INVALID"
)

type automaticLoginAttempt struct {
	config             domain.AccountAutoLoginConfig
	account            domain.Account
	channel            string
	appleID            string
	stamp              string
	started            time.Time
	credentials        secure.AccountAutoLoginCredentials
	web                apple.Session
	managed            apple.AccountSession
	verify             bool
	state              domain.AccountAutoLoginState
	generation         uint64
	appleCtx           context.Context
	localCode          bool
	fallbackCode       bool
	previousState      domain.AccountAutoLoginState
	remoteStarted      bool
	proactive          bool
	manual             bool
	signInWindowActive bool
	routeKey           string
}

func (s *Service) runAutomaticLoginChannel(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, logger *slog.Logger) {
	key := keepAliveRecoveryKey{accountID: config.AccountID, channel: channel}
	done, owner := s.automaticLoginFlight(key, true)
	if !owner {
		return
	}
	defer s.finishAutomaticLoginFlight(key, done)
	s.executeAutomaticLoginFlight(ctx, config, channel, logger, func() bool {
		return s.markLoginFlightStarted(key, done)
	})
}

func classifyAutoLoginRiskError(err error) (error, bool) {
	if err == nil {
		return nil, false
	}
	switch {
	case errors.Is(err, applenative.ErrAccountLocked),
		errors.Is(err, apple.ErrAccountLocked),
		Code(err) == CodeAccountLocked:
		if errors.Is(err, applenative.ErrAccountLocked) {
			return err, true
		}
		return errors.Join(applenative.ErrAccountLocked, err), true
	case isSignInRestricted(err),
		Code(err) == CodeSignInRestricted:
		if errors.Is(err, applenative.ErrSignInRestricted) {
			return err, true
		}
		return errors.Join(applenative.ErrSignInRestricted, err), true
	case applenative.AccountRiskEvidence(err) != nil:
		return errors.Join(applenative.AccountRiskEvidence(err), err), true
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) && upstream != nil {
		code := strings.TrimSpace(upstream.ServiceCode)
		switch {
		case code == "-20283":
			return errors.Join(applenative.ErrSignInRestricted, err), true
		case code == "-22421", code == "-22410":
			return errors.Join(applenative.ErrRiskBlocked, err), true
		case code == "-20209", code == "-20210", code == "-20755":
			return errors.Join(applenative.ErrAccountLocked, err), true
		}
	}
	return nil, false
}

func (s *Service) strictAutoLoginProxy(ctx context.Context, account domain.Account) (context.Context, error) {
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return nil, err
	}
	if account.Proxy != nil && account.Proxy.Enabled {
		proxy, ok := apple.ProxyConfigFromContext(appleCtx)
		if !ok || strings.TrimSpace(proxy.Endpoint) == "" {
			return nil, errors.New("DEDICATED_PROXY_REQUIRED")
		}
	}
	return appleCtx, nil
}

func (s *Service) executeAutomaticLoginFlight(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, logger *slog.Logger, ready func() bool) {
	_ = s.executeLoginChannel(ctx, config, channel, logger, false, ready)
}

func (s *Service) backgroundAutoLoginRouteKey(ctx context.Context, accountID int64) string {
	if s == nil || s.repo == nil || accountID <= 0 {
		return "direct"
	}
	key, err := s.BackgroundEgressRoute(ctx, accountID)
	if err != nil {
		return "direct"
	}
	return normalizeBgAutoLoginRouteKey(key)
}

func (s *Service) automaticAttemptRouteKey(ctx context.Context, attempt *automaticLoginAttempt) string {
	if attempt == nil {
		return "direct"
	}
	if attempt.appleCtx != nil {
		cfg, _ := apple.ProxyConfigFromContext(attempt.appleCtx)
		if key, err := netproxy.EgressRouteKey(cfg); err == nil {
			return normalizeBgAutoLoginRouteKey(key)
		}
		return "direct"
	}
	if attempt.routeKey != "" {
		return normalizeBgAutoLoginRouteKey(attempt.routeKey)
	}
	if s != nil && attempt.account.Proxy != nil && attempt.account.Proxy.Enabled {
		if proxyCtx, err := s.accountProxyForAccount(ctx, attempt.account); err == nil {
			cfg, _ := apple.ProxyConfigFromContext(proxyCtx)
			if key, keyErr := netproxy.EgressRouteKey(cfg); keyErr == nil {
				return normalizeBgAutoLoginRouteKey(key)
			}
		}
		return "direct"
	}
	return s.backgroundAutoLoginRouteKey(ctx, attempt.account.ID)
}

func (s *Service) executeLoginChannel(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, logger *slog.Logger, manual bool, ready func() bool) error {
	if manual {
		ctx = netproxy.WithManualEgress(ctx)
	}
	ctx, finish, flowErr := s.beginRuntimeFlow(ctx, config.AccountID)
	if flowErr != nil {
		return flowErr
	}
	defer finish()
	routeKey := ""
	manualPriority := manual || netproxy.ManualEgress(ctx)
	if !manual {
		if s.isPanicStopActive(ctx) || s.isAccountRiskFrozen(ctx, config.AccountID) || !s.automaticChannelDue(ctx, config, channel) {
			return nil
		}
		if !manualPriority && s.consumeManualAutoLoginPriority(config.AccountID, channel) {
			manualPriority = true
		}
		if !manualPriority {
			routeKey = s.backgroundAutoLoginRouteKey(ctx, config.AccountID)
			releaseBgPermit, promotedToManual, permitErr := s.acquireBackgroundAutoLoginPermitForChannel(ctx, config.AccountID, channel, routeKey)
			if errors.Is(permitErr, errBackgroundAutoLoginYielded) {
				// Another channel on this same account now has manual priority;
				// yield immediately so this worker loop moves to the target
				// channel without waiting out background spacing/cooldown.
				return nil
			}
			if permitErr != nil {
				return permitErr
			}
			if releaseBgPermit != nil {
				defer releaseBgPermit()
			}
			if promotedToManual {
				manualPriority = true
			}
			if s.isPanicStopActive(ctx) || s.isAccountRiskFrozen(ctx, config.AccountID) || !s.automaticChannelDue(ctx, config, channel) {
				return nil
			}
		}
		if ready != nil && !ready() {
			return nil
		}
	}
	if manualPriority {
		ctx = netproxy.WithManualEgress(ctx)
	}
	var attempt *automaticLoginAttempt
	err := s.WithAutoLoginSettingsLock(ctx, config.AccountID, func() error {
		var err error
		attempt, err = s.prepareLogin(ctx, config, channel, manual)
		return err
	})
	if err != nil {
		return err
	}
	if attempt == nil {
		if manual {
			return wrapError(CodeLoginRequired, ErrLoginRequired, nil)
		}
		return nil
	}
	attempt.routeKey = routeKey
	defer func() { attempt.credentials = secure.AccountAutoLoginCredentials{} }()
	err = s.withCodePermit(ctx, attempt.account.ID, func(permitCtx context.Context) error {
		if manualPriority && !netproxy.ManualEgress(permitCtx) {
			permitCtx = netproxy.WithManualEgress(permitCtx)
		}
		if err := s.WithAutoLoginSettingsLock(permitCtx, attempt.account.ID, func() error {
			if err := s.automaticAttemptCurrent(permitCtx, attempt); err != nil {
				return err
			}
			return s.refreshAutomaticCodeProvider(permitCtx, attempt)
		}); err != nil {
			return err
		}
		if attempt.localCode {
			return s.runPermittedLocalAutomaticLogin(permitCtx, attempt)
		}
		var err error
		attempt.appleCtx, err = s.strictAutoLoginProxy(permitCtx, attempt.account)
		if err != nil {
			return err
		}
		if err := s.prepareFallbackContext(attempt); err != nil {
			return err
		}
		return s.runExternalAutomaticLogin(permitCtx, attempt)
	})
	if !manual {
		s.finishAutomaticLogin(ctx, attempt, err, logger)
	} else {
		risk, isRisk := classifyAutoLoginRiskError(err)
		if isRisk {
			s.recordAntiBanRisk(ctx, attempt.account, attempt.config.Region, risk)
		}
		if !isUnknownSignInAuthRejection(err, isRisk) {
			s.clearUnknownAuthRejection(attempt.account.ID, attempt.channel)
		}
	}
	return err
}

func (s *Service) runExternalAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt) error {
	fetcher := s.autoLoginCodeFetcher
	if fetcher == nil {
		tempClient := autologincode.NewClient()
		defer tempClient.Close()
		fetcher = tempClient
	}
	codeCtx := ctx
	if attempt.appleCtx != nil {
		if proxy, ok := apple.ProxyConfigFromContext(attempt.appleCtx); ok {
			codeCtx = autologincode.WithProxy(ctx, proxy)
		}
	}
	// Snapshot before triggering a challenge. Providers with no timestamp must
	// produce a different code; a previous cached SMS is never submitted.
	baseline, baselineErr := fetcher.Fetch(codeCtx, attempt.credentials.CodeURL)
	if errors.Is(baselineErr, autologincode.ErrInvalidURL) {
		return wrapError(codeAutoLoginCodeURL, ErrAccountActionRequired, nil)
	}
	err := s.WithAutoLoginSettingsLock(ctx, attempt.account.ID, func() error {
		if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
			return err
		}
		return s.startAutomaticLogin(ctx, attempt)
	})
	attempt.credentials.Password = ""
	if err == nil && attempt.verify {
		if baselineErr != nil && !errors.Is(baselineErr, autologincode.ErrNoCode) {
			err = wrapError(codeAutoLoginCodeService, ErrUpstream, nil)
		} else {
			attempt.state.Status = "waiting_code"
			if !attempt.manual {
				err = s.repo.(automaticLoginRepository).SaveAccountAutoLoginState(ctx, attempt.state)
			}
			if err == nil {
				var code string
				code, err = s.waitForAutomaticLoginCode(codeCtx, fetcher, attempt, baseline)
				if err == nil {
					err = s.WithAutoLoginSettingsLock(ctx, attempt.account.ID, func() error {
						if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
							return err
						}
						return s.verifyAutomaticLogin(ctx, attempt, code)
					})
					code = ""
				}
			}
		}
	}
	return err
}

func (s *Service) prepareLogin(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, manual bool) (*automaticLoginAttempt, error) {
	if manual && !netproxy.ManualEgress(ctx) {
		ctx = netproxy.WithManualEgress(ctx)
	}
	repo := s.repo.(automaticLoginRepository)
	current, err := repo.GetAccountAutoLoginConfig(ctx, config.AccountID)
	if err != nil || !current.Enabled || current.Revision != config.Revision {
		return nil, err
	}
	account, err := s.repo.GetAccount(ctx, config.AccountID)
	if err != nil || !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return nil, err
	}
	if guardErr := s.checkAntiBanGuard(ctx, account, true); guardErr != nil {
		return nil, guardErr
	}
	if (!manual && !s.automaticChannelDue(ctx, current, channel)) || s.hasInteractiveLogin(config.AccountID) {
		return nil, nil
	}
	if err := s.requireAutomaticFirstLoginReady(ctx, account.ID, channel); err != nil {
		return nil, err
	}
	state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	credentials, err := s.decryptAccountAutoLogin(account, current.CredentialsCiphertext)
	if err != nil {
		return nil, wrapError(codeAutoLoginCredentials, ErrCredentialsInvalid, nil)
	}
	defer func() { credentials = secure.AccountAutoLoginCredentials{} }()
	local, err := s.chooseAutomaticCodeProvider(ctx, account, current, channel, credentials)
	if err != nil {
		if !manual && Code(err) == codeAutoLoginNoProvider {
			if saveErr := s.pauseAutomaticLoginForProvider(ctx, current, channel); saveErr != nil {
				return nil, saveErr
			}
		}
		return nil, err
	}
	info, infoErr := s.automaticChannelSession(ctx, account.ID, channel)
	proactive := infoErr == nil && info.Status == StatusAuthenticated
	if proactive && !local && !manual {
		return nil, nil
	}
	previousState := state
	now := s.now()
	next := now.Add(automaticLoginDelay(state.Failures + 1))
	state.AccountID, state.Channel, state.ConfigRevision = config.AccountID, channel, current.Revision
	if !manual {
		state.Status, state.LastErrorCode, state.LastAttemptAt, state.NextAttemptAt = "logging_in", "", &now, &next
		state.Failures++
		if err := repo.SaveAccountAutoLoginState(ctx, state); err != nil {
			return nil, err
		}
	}
	appleCtx, err := s.strictAutoLoginProxy(ctx, account)
	if err != nil {
		if !manual {
			failedAttempt := &automaticLoginAttempt{
				config:        current,
				account:       account,
				channel:       channel,
				started:       now,
				state:         state,
				previousState: previousState,
			}
			s.finishAutomaticLogin(ctx, failedAttempt, err, nil)
		}
		return nil, err
	}
	account.Proxy = cloneAccountProxy(account.Proxy)
	attempt := &automaticLoginAttempt{config: current, account: account, channel: channel, started: now, state: state, previousState: previousState, generation: s.automaticAuthGeneration(account.ID), appleCtx: appleCtx, credentials: credentials, localCode: local}
	attempt.proactive = proactive
	attempt.manual = manual
	if !local && domain.NormalizeAutoLoginCodeSource(current.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal {
		attempt.fallbackCode = true
		attempt.credentials.CodeURL = credentials.FallbackCodeURL
	}
	attempt.appleID, err = s.automaticLoginIdentity(ctx, account)
	if err != nil {
		if !manual {
			s.finishAutomaticLogin(ctx, attempt, err, nil)
		}
		return nil, err
	}
	attempt.stamp, err = s.automaticSessionStamp(ctx, account.ID, channel)
	if err != nil {
		if !manual {
			s.finishAutomaticLogin(ctx, attempt, err, nil)
		}
		return nil, err
	}
	return attempt, nil
}

func (s *Service) hasInteractiveLogin(id int64) bool {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if flow, ok := s.accountAuthChallenges[id]; ok && flow.expires.After(s.now()) {
		return true
	}
	if key, ok := s.accountFlows[id]; ok {
		if flow, exists := s.challenges[key]; exists && flow.expiresAt.After(s.now()) {
			return true
		}
	}
	return false
}

type authGenerationState struct {
	value        uint64
	refs         int
	pendingUntil time.Time
}

func (s *Service) retainAuthGeneration(id int64) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	state := s.ensureAuthGenerationLocked(id)
	if state == nil {
		return
	}
	state.refs++
}

func (s *Service) ensureAuthGenerationLocked(id int64) *authGenerationState {
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	if state := s.authGenerations[id]; state != nil {
		if state.refs > 0 || state.pendingUntil.After(now) {
			return state
		}
		delete(s.authGenerations, id)
	}
	if s.authGenerations == nil {
		s.authGenerations = make(map[int64]*authGenerationState)
	}
	if len(s.authGenerations) >= 1024 {
		for accountID, state := range s.authGenerations {
			if state.refs == 0 && !state.pendingUntil.After(now) {
				delete(s.authGenerations, accountID)
			}
		}
	}
	if len(s.authGenerations) >= 4096 {
		var oldestID int64
		var oldest *authGenerationState
		for accountID, state := range s.authGenerations {
			if state.refs == 0 && (oldest == nil || state.pendingUntil.Before(oldest.pendingUntil)) {
				oldestID, oldest = accountID, state
			}
		}
		if oldest == nil {
			return nil
		}
		delete(s.authGenerations, oldestID)
	}
	s.authGenerationSequence++
	state := &authGenerationState{value: s.authGenerationSequence}
	s.authGenerations[id] = state
	return state
}

func (s *Service) reachableAuthGeneration(id int64) uint64 {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	state := s.ensureAuthGenerationLocked(id)
	if state == nil {
		return 0
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	state.pendingUntil = now.Add(max(s.challengeTTL, defaultChallengeTTL))
	return state.value
}

func (s *Service) releaseAuthGeneration(id int64) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if state := s.authGenerations[id]; state != nil {
		state.refs--
		now := time.Now()
		if s.now != nil {
			now = s.now()
		}
		if state.refs == 0 && !state.pendingUntil.After(now) {
			delete(s.authGenerations, id)
		}
	}
}

func (s *Service) invalidateAutomaticLogin(id int64) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	s.authGenerationSequence++
	if state := s.authGenerations[id]; state != nil {
		state.value = s.authGenerationSequence
	}
}

func (s *Service) automaticAuthGeneration(id int64) uint64 {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if state := s.authGenerations[id]; state != nil {
		return state.value
	}
	return 0
}

func (s *Service) automaticLoginIdentity(ctx context.Context, account domain.Account) (string, error) {
	if account.AppleLoginID != "" {
		return account.LoginID(), nil
	}
	identity := ""
	web, err := s.repo.GetAppleWebSession(ctx, account.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if err == nil {
		identity = web.AppleID
	}
	if repo, ok := s.repo.(accountSessionRepository); ok {
		managed, err := repo.GetAppleAccountSession(ctx, account.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		if err == nil && managed.AppleID != "" {
			if identity != "" && !sameEmail(identity, managed.AppleID) {
				return "", wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
			}
			identity = managed.AppleID
		}
	}
	if identity == "" {
		identity = account.LoginID()
	}
	return identity, nil
}

func (s *Service) automaticSessionStamp(ctx context.Context, id int64, channel string) (string, error) {
	var value string
	if channel == "apple_account" {
		managed, err := s.readAccountManagementSession(ctx, id)
		if errors.Is(err, store.ErrNotFound) || Code(err) == CodeAccountSessionExpired {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(managed)
		if err != nil {
			return "", err
		}
		value = string(data)
	} else {
		record, err := s.repo.GetAppleWebSession(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		value = record.Ciphertext
	}
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:]), nil
}

func (s *Service) automaticAttemptCurrent(ctx context.Context, attempt *automaticLoginAttempt) error {
	config, err := s.repo.(automaticLoginRepository).GetAccountAutoLoginConfig(ctx, attempt.account.ID)
	if err != nil || !config.Enabled || config.Revision != attempt.config.Revision {
		return wrapError(codeAutoLoginChanged, ErrAccountChanged, nil)
	}
	account, err := s.repo.GetAccount(ctx, attempt.account.ID)
	if err != nil || !account.Enabled || account.MailboxConfigVersion != attempt.account.MailboxConfigVersion ||
		!sameIdentity(identityOf(account), identityOf(attempt.account)) {
		return wrapError(codeAutoLoginChanged, ErrAccountChanged, nil)
	}
	if !sameAccountProxy(account.Proxy, attempt.account.Proxy) {
		return wrapError(codeAutoLoginChanged, ErrAccountChanged, nil)
	}
	stamp, err := s.automaticSessionStamp(ctx, account.ID, attempt.channel)
	if err != nil {
		return err
	}
	if stamp != attempt.stamp || s.hasInteractiveLogin(account.ID) || s.automaticAuthGeneration(account.ID) != attempt.generation {
		return wrapError(codeAutoLoginSuperseded, ErrAccountChanged, nil)
	}
	return nil
}

func (s *Service) startAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt) error {
	if !attempt.manual {
		if enabled, err := s.automaticWebChannelEnabled(ctx, attempt.account, attempt.config, attempt.channel); err != nil {
			return err
		} else if !enabled {
			return wrapError(codeAutoLoginSuperseded, ErrAccountChanged, nil)
		}
	}
	var err error
	region := apple.Region(attempt.config.Region)
	if attempt.channel == "apple_account" {
		client, ok := s.client.(accountClient)
		if !ok {
			return wrapError(CodeUpstreamError, ErrUpstream, nil)
		}
		// 优先尝试免密刷新本地根会话，避免短生命周期 caw-at 到期或瞬时网络中断触发全量 SRP+2FA 风暴。
		if refresher, ok := s.client.(interface {
			RefreshAccountSession(context.Context, apple.AccountSession) (apple.AccountSession, error)
		}); ok {
			if existing, readErr := s.readAccountManagementSession(ctx, attempt.account.ID); readErr == nil && existing != nil &&
				!existing.RefreshRejected && strings.TrimSpace(existing.SCNT) != "" && strings.TrimSpace(existing.APIKey) != "" &&
				sameEmail(existing.AppleID, attempt.appleID) {
				actual, regionErr := normalizeRegion(existing.Region)
				if regionErr == nil && (region == "" || actual == region) {
					attempt.remoteStarted = true
					refreshed, refreshErr := refresher.RefreshAccountSession(attempt.appleCtx, *existing)
					if refreshErr == nil && sameEmail(refreshed.AppleID, attempt.appleID) &&
						strings.TrimSpace(refreshed.APIKey) != "" && !refreshed.AuthenticatedAt.IsZero() {
						attempt.managed = refreshed
						attempt.verify = false
						return s.publishAutomaticLogin(ctx, attempt)
					}
					if refreshErr != nil {
						if errors.Is(ctx.Err(), context.Canceled) || errors.Is(refreshErr, context.Canceled) {
							return refreshErr
						}
						rejected := explicitWebFailure(refreshErr, apple.ErrInvalidSession) || errors.Is(refreshErr, ErrLoginRequired)
						failed := *existing
						if refreshed.UpdatedAt.After(existing.UpdatedAt) {
							failed = refreshed
						}
						failed.RefreshFailures = min(failed.RefreshFailures+1, 6)
						delay := min(time.Minute*time.Duration(1<<failed.RefreshFailures), 30*time.Minute)
						failed.RefreshAfter = s.now().Add(max(delay, apple.RetryDelay(refreshErr)))
						failed.RefreshRejected = rejected
						failed.UpdatedAt = s.now()
						persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
						persistErr := s.persistAccountManagementSession(persistCtx, attempt.account.ID, identityOf(attempt.account), failed)
						cancelPersist()
						if !rejected {
							return mapAppleError(refreshErr, false)
						}
						// 即将降级走完整 SRP+2FA；上面刚由本 attempt 落盘了 RefreshRejected 检查点，
						// 同步刷新 attempt.stamp，避免稍后 publishAutomaticLogin 误判为 AUTO_LOGIN_SUPERSEDED。
						if persistErr == nil {
							if refreshedStamp, stampErr := s.automaticSessionStamp(ctx, attempt.account.ID, attempt.channel); stampErr == nil {
								attempt.stamp = refreshedStamp
							}
						}
					}
				}
			}
		}
		previous, _ := s.readAccountManagementSessionForSignIn(ctx, attempt.account.ID, attempt.appleID)
		if previous != nil {
			actual, regionErr := normalizeRegion(previous.Region)
			if regionErr != nil || !sameEmail(previous.AppleID, attempt.appleID) {
				previous = nil
			} else if region != "" && actual != region {
				previous = nil
			} else {
				if region == "" {
					region = actual
				}
				previous.Region = region
			}
		}
		// Recheck after permit/lock waits and reads of the previous session.
		if err := s.requireAutomaticFirstLoginReady(ctx, attempt.account.ID, attempt.channel); err != nil {
			return err
		}
		if attempt.localCode {
			if err := s.recheckAutomaticLocal(ctx, attempt); err != nil {
				return err
			}
		}
		if attempt.fallbackCode {
			if err := s.recheckAutomaticFallback(ctx, attempt); err != nil {
				return err
			}
		}
		if !attempt.signInWindowActive {
			endWindow := s.beginLocalSignInWindow(attempt.account.ID, attempt.localCode)
			defer endWindow()
		}
		attempt.remoteStarted = true
		attempt.managed, attempt.verify, err = client.SignInAccount(attempt.appleCtx, attempt.appleID, attempt.credentials.Password, region, previous)
		if err == nil && !sameEmail(attempt.managed.AppleID, attempt.appleID) {
			return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		if err == nil {
			if selectionErr := s.selectFallbackSMS(attempt); selectionErr != nil {
				return selectionErr
			}
		}
		if err == nil && attempt.verify && attempt.deviceVerificationOnly() {
			attempt.managed.Verification = deviceVerification(attempt.managed.Verification)
		} else if err == nil && attempt.verify && attempt.managed.Verification != nil {
			if attempt.managed.Verification.Method == "" {
				return wrapError(CodePhoneSelectionRequired, ErrAccountActionRequired, nil)
			}
			if attempt.managed.Verification.DeliveryFailed {
				return mapAppleError(&apple.Error{Op: "read Account two-factor options", Kind: apple.ErrService, StatusCode: attempt.managed.Verification.DiscoveryStatus}, false)
			}
		}
	} else {
		previous := s.previousSession(ctx, attempt.account.ID, attempt.appleID, region)
		if previous != nil {
			if region != "" && previous.Region != "" && previous.Region != region {
				previous = nil
			} else if region == "" && previous.Region != "" {
				region = previous.Region
			}
		}
		if err := s.requireAutomaticFirstLoginReady(ctx, attempt.account.ID, attempt.channel); err != nil {
			return err
		}
		if attempt.localCode {
			if err := s.recheckAutomaticLocal(ctx, attempt); err != nil {
				return err
			}
		}
		if attempt.fallbackCode {
			if err := s.recheckAutomaticFallback(ctx, attempt); err != nil {
				return err
			}
		}
		if !attempt.signInWindowActive {
			endWindow := s.beginLocalSignInWindow(attempt.account.ID, attempt.localCode)
			defer endWindow()
		}
		attempt.remoteStarted = true
		attempt.web, attempt.verify, err = s.client.SignIn(attempt.appleCtx, attempt.appleID, attempt.credentials.Password, region, previous)
		// 后台自动登录严禁静默代签 Apple 新条款，遇到条款变更原样透传给人工处理（needs_action）。
		if err != nil {
			_ = s.preserveFailedWebTrust(ctx, attempt.account.ID, identityOf(attempt.account), attempt.appleID, region, attempt.web)
		}
		normalizeSession(&attempt.web, attempt.appleID, region, s.now())
		if err == nil && !sameEmail(attempt.web.AppleID, attempt.appleID) {
			return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		if err == nil {
			if selectionErr := s.selectFallbackSMS(attempt); selectionErr != nil {
				return selectionErr
			}
		}
		if err == nil && attempt.verify && attempt.deviceVerificationOnly() {
			attempt.web.WebVerification = deviceVerification(attempt.web.WebVerification)
		}
		if err == nil && attempt.verify && !attempt.deviceVerificationOnly() && attempt.web.WebVerification != nil && attempt.web.WebVerification.Method == "" {
			return wrapError(CodePhoneSelectionRequired, ErrAccountActionRequired, nil)
		}
		if err == nil && attempt.verify && !attempt.deviceVerificationOnly() && attempt.web.WebVerification != nil && attempt.web.WebVerification.DeliveryFailed {
			return mapAppleError(&apple.Error{Op: "request " + attempt.web.WebVerification.Method + " two-factor code", Kind: apple.ErrService, StatusCode: attempt.web.WebVerification.DeliveryStatus}, false)
		}
	}
	if err != nil {
		return mapAppleError(err, false)
	}
	if attempt.verify {
		return nil
	}
	return s.publishAutomaticLogin(ctx, attempt)
}

func (s *Service) verifyAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt, code string) error {
	if err := s.recordSubmittedCode(ctx, attempt.account.ID, code); err != nil {
		return err
	}
	var err error
	if attempt.channel == "apple_account" {
		if attempt.deviceVerificationOnly() {
			attempt.managed.Verification = deviceVerification(attempt.managed.Verification)
		}
		attempt.managed, err = s.client.(accountClient).VerifyAccountCode(attempt.appleCtx, attempt.managed, code)
	} else {
		if attempt.deviceVerificationOnly() {
			attempt.web.WebVerification = deviceVerification(attempt.web.WebVerification)
		}
		attempt.web, err = s.client.VerifyCode(attempt.appleCtx, attempt.web, code)
		// 后台自动登录严禁静默代签 Apple 新条款，遇到条款变更原样透传给人工处理（needs_action）。
		if err != nil {
			_ = s.preserveFailedWebTrust(ctx, attempt.account.ID, identityOf(attempt.account), attempt.appleID, apple.Region(attempt.config.Region), attempt.web)
		}
	}
	if err != nil {
		return mapAppleError(err, true)
	}
	return s.publishAutomaticLogin(ctx, attempt)
}

func (s *Service) publishAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt) error {
	if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
		return err
	}
	if attempt.channel == "apple_account" {
		managed := attempt.managed
		actual, regionErr := normalizeRegion(managed.Region)
		if regionErr != nil || !sameEmail(managed.AppleID, attempt.appleID) || managed.APIKey == "" || managed.AuthenticatedAt.IsZero() {
			return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		managed.Region = actual
		managed.RefreshRejected, managed.RefreshFailures, managed.RefreshAfter = false, 0, time.Time{}
		return s.persistAccountManagementSession(ctx, attempt.account.ID, identityOf(attempt.account), managed)
	}
	actual, regionErr := normalizeRegion(attempt.web.Region)
	if regionErr != nil || !sameEmail(attempt.web.AppleID, attempt.appleID) || attempt.web.SessionToken == "" {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	attempt.web.Region = actual
	attempt.web.AuthenticatedAt = s.now().UTC()
	if err := s.attachManagementForWebLogin(ctx, attempt.account.ID, &attempt.web); err != nil {
		return err
	}
	_, err := s.persistSession(ctx, attempt.account.ID, identityOf(attempt.account), attempt.web)
	if err == nil {
		s.resetSelfHealOnWebAuth(ctx, attempt.account, attempt.channel, "auto_login_web_recovered")
	}
	return err
}

func (s *Service) waitForAutomaticLoginCode(ctx context.Context, fetcher AutomaticLoginCodeFetcher, attempt *automaticLoginAttempt, baseline autologincode.Result) (string, error) {
	failures := 0
	for i := 0; i < 18; i++ {
		if err := s.waitAutomaticLogin(ctx, 5*time.Second); err != nil {
			return "", err
		}
		if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
			return "", err
		}
		result, err := fetcher.Fetch(ctx, attempt.credentials.CodeURL)
		if err != nil && !errors.Is(err, autologincode.ErrNoCode) {
			failures++
			if failures >= 3 {
				return "", wrapError(codeAutoLoginCodeService, ErrUpstream, nil)
			}
			continue
		}
		failures = 0
		if err == nil && automaticCodeFresh(result, baseline, attempt.started, s.now()) {
			return result.Code, nil
		}
	}
	return "", wrapError(codeAutoLoginCodeTimeout, ErrUpstream, nil)
}

func automaticCodeFresh(result, baseline autologincode.Result, started, now time.Time) bool {
	if len(result.Code) != 6 {
		return false
	}
	for _, digit := range result.Code {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	if result.ReceivedAt != nil && result.ReceivedAt.Before(started.Add(-30*time.Second)) {
		return false
	}
	if result.ReceivedAt != nil && result.ReceivedAt.After(now.Add(30*time.Second)) {
		return false
	}
	if result.ReceivedAt != nil && baseline.ReceivedAt != nil && !result.ReceivedAt.After(*baseline.ReceivedAt) {
		return false
	}
	if baseline.Code != "" && result.Code == baseline.Code {
		return false
	}
	return true
}

func shouldDeferTransientBadCredentials(attempt automaticLoginAttempt, state domain.AccountAutoLoginState, result error, isRiskError bool) bool {
	if isRiskError || result == nil {
		return false
	}
	if !errors.Is(result, ErrCredentialsInvalid) {
		return false
	}
	if errors.Is(result, apple.ErrAccountLocked) ||
		errors.Is(result, applenative.ErrAccountLocked) ||
		errors.Is(result, apple.ErrSignInRestricted) ||
		errors.Is(result, applenative.ErrSignInRestricted) ||
		isSignInRestricted(result) ||
		errors.Is(result, apple.ErrSecurityQuestionsPaused) ||
		errors.Is(result, ErrAccountActionRequired) ||
		errors.Is(result, ErrAccountMismatch) ||
		errors.Is(result, apple.ErrTermsRequired) ||
		errors.Is(result, applenative.ErrGSALoginReview) {
		return false
	}
	var upstream *apple.Error
	if !errors.As(result, &upstream) || upstream == nil || strings.TrimSpace(upstream.ServiceCode) != "-20101" {
		return false
	}
	if attempt.previousState.ConfigRevision != attempt.config.Revision ||
		attempt.previousState.LastSuccessAt == nil ||
		attempt.previousState.LastSuccessAt.IsZero() {
		return false
	}
	return state.Failures == 1
}

func isSignInCompleteAuthRejectionOp(op string) bool {
	trimmed := strings.TrimSpace(op)
	if trimmed == "" {
		return false
	}
	return trimmed == "complete SRP sign in" ||
		trimmed == "account API" ||
		strings.Contains(trimmed, "/signin/complete")
}

func isUnknownSignInAuthRejection(err error, isRiskError bool) bool {
	if err == nil || isRiskError {
		return false
	}
	var upstream *apple.Error
	return errors.As(err, &upstream) && upstream != nil &&
		errors.Is(upstream, apple.ErrService) &&
		(upstream.StatusCode == http.StatusUnauthorized || upstream.StatusCode == http.StatusForbidden) &&
		isSignInCompleteAuthRejectionOp(upstream.Op) &&
		apple.ClassifyServiceCode(upstream.ServiceCode) == apple.ServiceCodeUnknown
}

func (s *Service) recordUnknownAuthRejection(accountID int64, channel string, revision int64) int {
	if s == nil || accountID <= 0 || channel == "" {
		return 1
	}
	key := unknownAuthRejectKey{accountID: accountID, channel: channel}
	s.unknownAuthRejectMu.Lock()
	defer s.unknownAuthRejectMu.Unlock()
	if s.unknownAuthRejections == nil {
		s.unknownAuthRejections = make(map[unknownAuthRejectKey]unknownAuthRejectStreak)
	}
	cur := s.unknownAuthRejections[key]
	if cur.revision != revision {
		cur = unknownAuthRejectStreak{revision: revision, count: 0}
	}
	cur.count++
	s.unknownAuthRejections[key] = cur
	return cur.count
}

func (s *Service) clearUnknownAuthRejection(accountID int64, channel string) {
	if s == nil || accountID <= 0 || channel == "" {
		return
	}
	key := unknownAuthRejectKey{accountID: accountID, channel: channel}
	s.unknownAuthRejectMu.Lock()
	delete(s.unknownAuthRejections, key)
	s.unknownAuthRejectMu.Unlock()
}

func (s *Service) finishAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt, result error, logger *slog.Logger) {
	if ctx.Err() != nil {
		return // The reserved retry deadline remains durable after interruption.
	}
	repo := s.repo.(automaticLoginRepository)
	state := attempt.state
	saveGuarded := func(nextState domain.AccountAutoLoginState, updateSibling bool) error {
		return s.WithAutoLoginSettingsLock(ctx, attempt.account.ID, func() error {
			currentCfg, cfgErr := repo.GetAccountAutoLoginConfig(ctx, attempt.account.ID)
			if cfgErr != nil {
				return cfgErr
			}
			if !currentCfg.Enabled || currentCfg.Revision != attempt.config.Revision {
				return nil
			}
			currentState, curErr := repo.GetAccountAutoLoginState(ctx, attempt.account.ID, attempt.channel)
			if curErr != nil && !errors.Is(curErr, store.ErrNotFound) {
				return curErr
			}
			if curErr == nil {
				if currentState.ConfigRevision > nextState.ConfigRevision {
					return nil
				}
				if currentState.ConfigRevision == nextState.ConfigRevision && nextState.LastErrorCode != CodeAccountLocked {
					// 已有更新一轮 attempt 启动，禁止陈旧回调覆盖。
					if !attempt.started.IsZero() && currentState.LastAttemptAt != nil && currentState.LastAttemptAt.After(attempt.started) {
						return nil
					}
					// 当前通道已由更新的成功登录建立会话，禁止陈旧失败回写破坏。
					if result != nil && currentState.Status == "authenticated" && currentState.LastSuccessAt != nil &&
						(attempt.started.IsZero() || !currentState.LastSuccessAt.Before(attempt.started)) {
						return nil
					}
					if result == nil && currentState.Status == "authenticated" && currentState.LastSuccessAt != nil &&
						nextState.LastSuccessAt != nil && currentState.LastSuccessAt.After(*nextState.LastSuccessAt) {
						return nil
					}
					// 保留锁期间到达的更新 demand，避免吞掉新触发的重连请求。
					if currentState.DemandedAt != nil {
						if result != nil {
							if nextState.DemandedAt == nil || currentState.DemandedAt.After(*nextState.DemandedAt) {
								ts := *currentState.DemandedAt
								nextState.DemandedAt = &ts
							}
						} else if nextState.LastSuccessAt != nil && currentState.DemandedAt.After(*nextState.LastSuccessAt) {
							ts := *currentState.DemandedAt
							nextState.DemandedAt = &ts
						}
					}
				}
			}
			if err := repo.SaveAccountAutoLoginState(ctx, nextState); err != nil {
				return err
			}
			if !updateSibling {
				return nil
			}
			if nextState.LastErrorCode == apple.ErrSecurityQuestionsPaused.Error() ||
				nextState.LastErrorCode == applenative.ErrGSALoginReview.Error() {
				sibling := domain.AutoLoginChannelICloudWeb
				if attempt.channel == domain.AutoLoginChannelICloudWeb {
					sibling = domain.AutoLoginChannelAppleAccount
				}
				siblingState, sibErr := repo.GetAccountAutoLoginState(ctx, attempt.account.ID, sibling)
				if errors.Is(sibErr, store.ErrNotFound) {
					siblingState = domain.AccountAutoLoginState{
						AccountID:      attempt.account.ID,
						Channel:        sibling,
						ConfigRevision: attempt.config.Revision,
						Status:         "needs_action",
						Failures:       1,
						LastErrorCode:  nextState.LastErrorCode,
					}
					_ = repo.SaveAccountAutoLoginState(ctx, siblingState)
				} else if sibErr == nil && siblingState.ConfigRevision == attempt.config.Revision &&
					siblingState.Status != "logging_in" && siblingState.Status != "waiting_code" &&
					!(siblingState.Status == "needs_action" && siblingState.LastErrorCode == CodeAccountLocked) {
					siblingState.Status = "needs_action"
					siblingState.LastErrorCode = nextState.LastErrorCode
					siblingState.NextAttemptAt = nil
					_ = repo.SaveAccountAutoLoginState(ctx, siblingState)
				}
			}
			return nil
		})
	}
	if !attempt.remoteStarted && Code(result) == codeAutoLoginNoProvider {
		s.clearUnknownAuthRejection(attempt.account.ID, attempt.channel)
		state = attempt.previousState
		state.AccountID, state.Channel, state.ConfigRevision = attempt.account.ID, attempt.channel, attempt.config.Revision
		state.Status, state.LastErrorCode, state.NextAttemptAt = "needs_action", codeAutoLoginNoProvider, nil
		_ = saveGuarded(state, false)
		return
	}
	if result == nil {
		now := s.now()
		state.Status, state.Failures, state.LastErrorCode, state.LastSuccessAt, state.NextAttemptAt = "authenticated", 0, "", &now, nil
		state.DemandedAt = nil
		s.clearUnknownAuthRejection(attempt.account.ID, attempt.channel)
	} else {
		var rateErr *apple.Error
		if errors.As(result, &rateErr) && rateErr.StatusCode == 429 {
			routeKey := s.automaticAttemptRouteKey(ctx, attempt)
			s.deferBackgroundAutoLogin(routeKey, 60*time.Second)
		}
		state.Status, state.LastErrorCode = "retry_wait", Code(result)
		var accountAction *apple.Error
		if errors.As(result, &accountAction) && accountAction.AccountAction != nil {
			switch accountAction.AccountAction.Reason {
			case "terms_update":
				state.LastErrorCode = "APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED"
			case "account_repair":
				state.LastErrorCode = "APPLE_ACCOUNT_REPAIR_REQUIRED"
			}
		}
		if errors.Is(result, apple.ErrTermsRequired) {
			state.LastErrorCode = "APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED"
		}
		if state.LastErrorCode == "" {
			state.LastErrorCode = CodeUpstreamError
		}
		delay := max(automaticLoginDelay(state.Failures), apple.RetryDelay(result))
		var transportFailure *apple.Error
		if errors.As(result, &transportFailure) && errors.Is(transportFailure, apple.ErrService) {
			isTransientTransport := transportFailure.StatusCode == 0 && transportFailure.Err != nil
			isServerError := transportFailure.StatusCode >= 500
			isWebExchangeOp := transportFailure.Op == "exchange Apple session token" || transportFailure.Op == "validate Apple session"
			if isWebExchangeOp && (isTransientTransport || isServerError) {
				state.LastErrorCode = "AUTO_LOGIN_WEB_EXCHANGE_UNAVAILABLE"
				delay = max(automaticLoginTransientDelay(state.Failures), apple.RetryDelay(result))
				if state.Failures >= 4 {
					state.Status = "needs_action"
				} else {
					state.Status = "retry_wait"
				}
			} else if isTransientTransport || isServerError {
				delay = max(automaticLoginTransientDelay(state.Failures), apple.RetryDelay(result))
			}
		}
		// Protect Apple accounts from unbounded 2FA/SMS loops if verification
		// codes repeatedly fail or time out across consecutive attempts.
		if state.Failures >= 5 && (errors.Is(result, ErrVerificationInvalid) || state.LastErrorCode == codeAutoLoginCodeTimeout) {
			delay = max(delay, 6*time.Hour)
		}
		next := s.now().Add(delay)
		state.NextAttemptAt = &next
		if state.Status == "needs_action" {
			state.NextAttemptAt = nil
		}
		riskNormalized, isRiskError := classifyAutoLoginRiskError(result)
		if shouldDeferTransientBadCredentials(*attempt, state, result, isRiskError) {
			state.Status = "retry_wait"
			state.LastErrorCode = CodeCredentialsInvalid
			deferNext := s.now().Add(max(delay, 15*time.Minute))
			state.NextAttemptAt = &deferNext
		} else if errors.Is(result, ErrCredentialsInvalid) || errors.Is(result, ErrAccountActionRequired) || errors.Is(result, ErrAccountMismatch) ||
			errors.Is(result, apple.ErrTermsRequired) ||
			(state.Failures >= 8 && errors.Is(result, ErrVerificationInvalid)) {
			state.Status, state.NextAttemptAt = "needs_action", nil
		}
		if errors.Is(result, applenative.ErrGSALoginReview) {
			state.Status, state.NextAttemptAt = "needs_action", nil
			state.LastErrorCode = applenative.ErrGSALoginReview.Error()
		}
		if isRiskError {
			region := attempt.config.Region
			if attempt.channel == domain.AutoLoginChannelICloudWeb && attempt.web.Region != "" {
				region = string(attempt.web.Region)
			} else if attempt.channel == domain.AutoLoginChannelAppleAccount && attempt.managed.Region != "" {
				region = string(attempt.managed.Region)
			}
			s.recordAntiBanRisk(ctx, attempt.account, region, riskNormalized)
			deadline, permanent, riskErr := s.accountRiskSchedule(ctx, attempt.account.ID)
			if permanent {
				state.Status, state.LastErrorCode, state.NextAttemptAt, state.DemandedAt = "needs_action", CodeAccountLocked, nil, nil
			} else if riskErr == nil && !deadline.IsZero() {
				state.Status, state.NextAttemptAt = "retry_wait", nil
				state.LastErrorCode = "ACCOUNT_RISK_FROZEN"
			}
		}
		if isUnknownSignInAuthRejection(result, isRiskError) {
			streak := s.recordUnknownAuthRejection(attempt.account.ID, attempt.channel, attempt.config.Revision)
			if state.Status != "needs_action" && streak >= 3 {
				state.Status, state.NextAttemptAt = "needs_action", nil
			}
		} else {
			s.clearUnknownAuthRejection(attempt.account.ID, attempt.channel)
		}
		if !isRiskError && state.Status != "needs_action" {
			var conflictErr *apple.Error
			if errors.As(result, &conflictErr) && conflictErr != nil && apple.IsSessionConflictServiceCode(conflictErr.ServiceCode) && state.Failures >= 4 {
				state.Status, state.NextAttemptAt = "needs_action", nil
			}
		}
	}
	if err := saveGuarded(state, true); err != nil {
		return
	}
	if logger != nil {
		message := "Apple 通道自动重新登录暂未完成"
		if result == nil {
			message = "Apple 通道已自动重新登录"
		}
		region := attempt.config.Region
		if attempt.channel == domain.AutoLoginChannelICloudWeb && attempt.web.Region != "" {
			region = string(attempt.web.Region)
		} else if attempt.channel == domain.AutoLoginChannelAppleAccount && attempt.managed.Region != "" {
			region = string(attempt.managed.Region)
		}
		attrs := []any{"operation", "apple_auto_login", "account_id", attempt.account.ID,
			"channel", attempt.channel, "region", region, "status", state.Status,
			"failures", state.Failures, "error_code", state.LastErrorCode}
		if state.NextAttemptAt != nil {
			attrs = append(attrs, "next_attempt_at", state.NextAttemptAt.UTC().Format(time.RFC3339))
		}
		var upstream *apple.Error
		if errors.As(result, &upstream) {
			attrs = append(attrs, "upstream_operation", upstream.Op, "http_status", upstream.StatusCode,
				"service_code", upstream.ServiceCode)
		}
		benign := result == nil || errors.Is(result, context.Canceled) ||
			Code(result) == codeAutoLoginSuperseded || Code(result) == codeAutoLoginChanged
		if benign {
			logger.Info(message, attrs...)
		} else {
			logger.Error(message, attrs...)
		}
	}
}
