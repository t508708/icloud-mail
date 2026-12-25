package hmesync

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	defaultChallengeTTL         = 10 * time.Minute
	defaultVerificationAttempts = 5
	autoCreatePersistTimeout    = 5 * time.Second
	autoCreateRecoveryTimeout   = 10 * time.Second
	aliasDeletePersistTimeout   = 5 * time.Second
)

var defaultAutoCreateConfirmationDelays = [...]time.Duration{
	500 * time.Millisecond,
	1500 * time.Millisecond,
	3 * time.Second,
}

const (
	autoCreatePreparingPercent              = 5
	autoCreateCheckingAccountPercent        = 10
	autoCreateCheckingCapacityPercent       = 15
	autoCreateLoadingSessionPercent         = 25
	autoCreateValidatingSessionPercent      = 35
	autoCreateCheckingForwardingPercent     = 45
	autoCreateInitializingForwardingPercent = 50
	autoCreatePreparingKeyPercent           = 55
	autoCreateReservingPercent              = 65
	autoCreateSavingCandidatePercent        = 75
	autoCreateConfirmingPercent             = 85
	autoCreateReconcilingPercent            = 85
	autoCreateSavingResultPercent           = 95
)

type AntiBanGuard interface {
	IsPanicStopActive(context.Context) bool
	IsAccountRiskFrozen(context.Context, int64) bool
	CheckAntiBanGuard(context.Context, domain.Account, bool) error
	RecordAccountRiskOutcome(context.Context, domain.Account, string, error)
}

func WithAntiBanGuard(guard AntiBanGuard) Option {
	return func(service *Service) {
		service.SetAntiBanGuard(guard)
	}
}

func (s *Service) SetAntiBanGuard(guard AntiBanGuard) {
	if s == nil {
		return
	}
	s.antiBanMu.Lock()
	s.antiBanGuard = guard
	s.antiBanMu.Unlock()
}

func (s *Service) antiBan() AntiBanGuard {
	if s == nil {
		return nil
	}
	s.antiBanMu.RLock()
	guard := s.antiBanGuard
	s.antiBanMu.RUnlock()
	return guard
}

func (s *Service) isPanicStopActive(ctx context.Context) bool {
	guard := s.antiBan()
	return guard != nil && guard.IsPanicStopActive(ctx)
}

func (s *Service) isAccountRiskFrozen(ctx context.Context, accountID int64) bool {
	guard := s.antiBan()
	return guard != nil && guard.IsAccountRiskFrozen(ctx, accountID)
}

func (s *Service) accountRiskSchedule(ctx context.Context, id int64) (time.Time, bool, error) {
	guard := s.antiBan()
	reader, ok := guard.(interface {
		AccountRiskState(context.Context, int64) (domain.AccountRiskState, error)
	})
	if !ok {
		if guard != nil && guard.IsAccountRiskFrozen(ctx, id) {
			return time.Time{}, true, nil
		}
		return time.Time{}, false, nil
	}
	state, err := reader.AccountRiskState(ctx, id)
	if err != nil || !state.IsFrozen(s.now()) {
		return time.Time{}, false, err
	}
	return store.AccountRiskResumeAt(state), state.FrozenUntil == nil, nil
}

func (s *Service) BackgroundEgressRoute(ctx context.Context, id int64) (string, error) {
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return "", err
	}
	proxyCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return "", err
	}
	cfg, _ := apple.ProxyConfigFromContext(proxyCtx)
	return netproxy.EgressRouteKey(cfg)
}

const CodeSelfHealIsolated = "ACCOUNT_SELF_HEAL_ISOLATED"

var ErrSelfHealIsolated = errors.New("account self-heal isolated")

func isScheduledAutoCreation(ctx context.Context, probe bool) bool {
	return !probe && !netproxy.ManualEgress(ctx) && domain.ScheduledCreationChannel(ctx) != ""
}

func (s *Service) checkScheduledSelfHealIsolation(ctx context.Context, accountID int64, probe bool) error {
	if !isScheduledAutoCreation(ctx, probe) {
		return nil
	}
	reader, ok := s.repo.(interface {
		GetAccountSelfHealState(context.Context, int64) (string, error)
	})
	if !ok {
		return nil
	}
	check := func() error {
		state, err := reader.GetAccountSelfHealState(ctx, accountID)
		if err != nil {
			return err
		}
		switch state {
		case "quarantined", "probing", "manual_required":
			return wrapError(CodeSelfHealIsolated, ErrSelfHealIsolated, nil)
		default:
			return nil
		}
	}
	if s.locker != nil {
		return s.locker.WithAccountLock(ctx, accountID, check)
	}
	return check()
}

func (s *Service) checkAntiBanGuard(ctx context.Context, account domain.Account, writeOp bool) error {
	guard := s.antiBan()
	if guard == nil {
		return nil
	}
	if err := guard.CheckAntiBanGuard(ctx, account, writeOp); err != nil {
		return err
	}
	if egressGuard, ok := guard.(interface{ IsAccountEgressOpen(domain.Account) bool }); ok && egressGuard.IsAccountEgressOpen(account) {
		return wrapError(CodeEgressCircuitOpen, ErrEgressCircuitOpen, nil)
	}
	return nil
}

func (s *Service) recordAntiBanRisk(ctx context.Context, account domain.Account, region string, err error) {
	if err == nil {
		return
	}
	guard := s.antiBan()
	if guard == nil {
		return
	}
	guard.RecordAccountRiskOutcome(ctx, account, region, err)
}

func (s *Service) isDefinitelyUnstartedNativeCreateError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrAccountDisabled) || errors.Is(err, store.ErrAccountDisabled) ||
		errors.Is(err, store.ErrAliasLimit) || errors.Is(err, ErrAliasCapacity) ||
		errors.Is(err, ErrForwardingTargetMissing) || errors.Is(err, ErrSessionExpired) ||
		errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrCredentialsInvalid) ||
		errors.Is(err, ErrSelfHealIsolated) || errors.Is(err, ErrEgressCircuitOpen) {
		return true
	}
	switch Code(err) {
	case CodeAccountDisabled, CodeAccountChanged, CodeMailboxAuthenticationPaused,
		CodeForwardingTargetMissing, CodeSessionExpired, CodeLoginRequired,
		CodeCredentialsInvalid, CodeAliasCapacity, CodeSelfHealIsolated,
		CodeEgressCircuitOpen:
		return true
	default:
		return false
	}
}

type Option func(*Service)

func WithChallengeTTL(ttl time.Duration) Option {
	return func(service *Service) {
		if ttl > 0 {
			service.challengeTTL = ttl
		}
	}
}

type challenge struct {
	id                  string
	ownerAdminID        int64
	accountID           int64
	identity            accountIdentity
	proxy               *domain.AccountProxyConfig
	appleID             string
	region              apple.Region
	session             apple.Session
	expiresAt           time.Time
	attempts            int
	localCode           bool
	lastCodeRequestedAt time.Time
	codeRequestCount    int
}

type accountIdentity struct {
	email        string
	loginID      string
	imapUsername string
	mailboxType  string
}

type operationLock struct {
	token chan struct{}
	refs  int
}

type Service struct {
	repo                 Repository
	cipher               SessionCipher
	client               AppleClient
	nativeHME            NativeHMEBackend
	nativeHMEUnavailable sync.Map
	forwardingInFlight   sync.Map
	locker               AccountLocker
	now                  func() time.Time
	bootAt               time.Time

	challengeTTL                 time.Duration
	maxAttempts                  int
	autoCreateConfirmationDelays []time.Duration
	challengeMu                  sync.Mutex
	challenges                   map[string]challenge
	accountFlows                 map[int64]string
	operationMu                  sync.Mutex
	operationLock                map[int64]*operationLock
	accountAuthChallenges        map[int64]accountAuthChallenge
	creationCooldowns            map[int64]map[string]time.Time
	creationCooldownOverflow     map[string]time.Time
	retirementReadCooldowns      map[int64]time.Time
	retirementCooldownOverflow   time.Time
	autoLoginCodeFetcher         AutomaticLoginCodeFetcher
	localCodeCoordinator         LocalCodeCoordinator
	trustedDeviceCodeContext     func(context.Context) context.Context
	autoLoginWait                func(context.Context, time.Duration) error
	autoLoginEventMu             sync.Mutex
	autoLoginEvents              map[int64]struct{}
	autoLoginWake                chan struct{}
	authGenerations              map[int64]*authGenerationState
	authGenerationSequence       uint64
	runtimeFlowMu                sync.Mutex
	runtimeFlows                 map[int64]*runtimeAccountFlows
	keepAliveRecoveryMu          sync.Mutex
	keepAliveRecoveries          map[keepAliveRecoveryKey]chan struct{}
	keepAliveRecoveryStarted     map[chan struct{}]bool
	postPre2FASRPRetryWait       time.Duration
	fgAuthActive                 atomic.Int32
	bgAutoLoginGateMu            sync.Mutex
	bgAutoLoginSem               chan struct{}
	bgAutoLoginLastAt            time.Time
	bgAutoLoginRouteCooldowns    map[string]time.Time
	bgAutoLoginMinSpacing        time.Duration
	antiBanMu                    sync.RWMutex
	antiBanGuard                 AntiBanGuard
	explicitManageDemandMu       sync.Mutex
	explicitManageDemandUntil    map[int64]time.Time
}

type keepAliveRecoveryKey struct {
	accountID int64
	channel   string
}

func New(repo Repository, cipher SessionCipher, client AppleClient, locker AccountLocker, options ...Option) (*Service, error) {
	if repo == nil {
		return nil, errors.New("HME sync repository is required")
	}
	if cipher == nil {
		return nil, errors.New("HME sync session cipher is required")
	}
	if client == nil {
		return nil, errors.New("Apple client is required")
	}
	if locker == nil {
		return nil, errors.New("account locker is required")
	}
	service := &Service{
		repo:                     repo,
		cipher:                   cipher,
		client:                   client,
		locker:                   locker,
		now:                      func() time.Time { return time.Now().UTC() },
		challengeTTL:             defaultChallengeTTL,
		maxAttempts:              defaultVerificationAttempts,
		trustedDeviceCodeContext: apple.WithTrustedDeviceVerification,
		autoCreateConfirmationDelays: append(
			[]time.Duration(nil),
			defaultAutoCreateConfirmationDelays[:]...,
		),
		challenges:                make(map[string]challenge),
		accountFlows:              make(map[int64]string),
		operationLock:             make(map[int64]*operationLock),
		bgAutoLoginSem:            make(chan struct{}, 1),
		bgAutoLoginRouteCooldowns: make(map[string]time.Time),
		bgAutoLoginMinSpacing:     30 * time.Second,
	}
	for _, option := range options {
		if option != nil {
			option(service)
		}
	}
	service.bootAt = service.now().UTC()
	return service, nil
}

func (s *Service) StartAuth(
	ctx context.Context,
	ownerAdminID, accountID int64,
	appleID, password string,
	region apple.Region,
) (AuthResult, error) {
	return s.StartAuthWithOptions(ctx, ownerAdminID, accountID, appleID, password, region, false)
}

// BeginForegroundAuth marks an interactive or device-onboarding authentication
// window so background standby auto-login yields until the returned release
// callback runs.
func (s *Service) BeginForegroundAuth() func() {
	if s == nil {
		return func() {}
	}
	return s.beginForegroundAuth()
}

func (s *Service) beginForegroundAuth() func() {
	s.fgAuthActive.Add(1)
	return func() {
		s.fgAuthActive.Add(-1)
	}
}

const maxBgAutoLoginRouteCooldowns = 1024

func normalizeBgAutoLoginRouteKey(routeKey string) string {
	routeKey = strings.TrimSpace(routeKey)
	if routeKey == "" {
		return "direct"
	}
	return routeKey
}

func (s *Service) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

func (s *Service) pruneBgAutoLoginRouteCooldownsLocked(now time.Time) {
	for k, until := range s.bgAutoLoginRouteCooldowns {
		if !until.After(now) {
			delete(s.bgAutoLoginRouteCooldowns, k)
		}
	}
}

func (s *Service) deferBackgroundAutoLogin(routeKey string, cooldown time.Duration) {
	if s == nil || cooldown <= 0 {
		return
	}
	routeKey = normalizeBgAutoLoginRouteKey(routeKey)
	now := s.currentTime()
	until := now.Add(cooldown)
	s.bgAutoLoginGateMu.Lock()
	defer s.bgAutoLoginGateMu.Unlock()
	if s.bgAutoLoginRouteCooldowns == nil {
		s.bgAutoLoginRouteCooldowns = make(map[string]time.Time)
	}
	s.pruneBgAutoLoginRouteCooldownsLocked(now)
	if existing, ok := s.bgAutoLoginRouteCooldowns[routeKey]; ok {
		if until.After(existing) {
			s.bgAutoLoginRouteCooldowns[routeKey] = until
		}
		return
	}
	for len(s.bgAutoLoginRouteCooldowns) >= maxBgAutoLoginRouteCooldowns {
		var (
			evictKey   string
			evictUntil time.Time
			hasEvict   bool
		)
		for k, u := range s.bgAutoLoginRouteCooldowns {
			if !hasEvict || u.Before(evictUntil) || (u.Equal(evictUntil) && k < evictKey) {
				evictKey = k
				evictUntil = u
				hasEvict = true
			}
		}
		if !hasEvict {
			break
		}
		delete(s.bgAutoLoginRouteCooldowns, evictKey)
	}
	s.bgAutoLoginRouteCooldowns[routeKey] = until
}

func (s *Service) backgroundAutoLoginWaitLocked(routeKey string, now time.Time) time.Duration {
	s.pruneBgAutoLoginRouteCooldownsLocked(now)
	var earliest time.Time
	if until, ok := s.bgAutoLoginRouteCooldowns[routeKey]; ok && until.After(now) {
		earliest = until
	}
	if s.autoLoginWait == nil && s.bgAutoLoginMinSpacing > 0 && !s.bgAutoLoginLastAt.IsZero() {
		spacingUntil := s.bgAutoLoginLastAt.Add(s.bgAutoLoginMinSpacing)
		if spacingUntil.After(earliest) {
			earliest = spacingUntil
		}
	}
	if earliest.After(now) {
		return earliest.Sub(now)
	}
	return 0
}

func (s *Service) waitBackgroundSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if s.autoLoginWait != nil {
		return s.autoLoginWait(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Service) acquireBackgroundAutoLoginPermit(ctx context.Context, routeKey string) (func(), error) {
	routeKey = normalizeBgAutoLoginRouteKey(routeKey)
	s.bgAutoLoginGateMu.Lock()
	if s.bgAutoLoginSem == nil {
		s.bgAutoLoginSem = make(chan struct{}, 1)
	}
	sem := s.bgAutoLoginSem
	s.bgAutoLoginGateMu.Unlock()

	for {
		// Wait for foreground auth and per-route cooldown/spacing before acquiring
		// sem so one rate-limited egress route never holds the slot while sleeping.
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if s.fgAuthActive.Load() > 0 {
				if err := s.waitBackgroundSleep(ctx, 1500*time.Millisecond); err != nil {
					return nil, err
				}
				continue
			}
			now := s.currentTime()
			s.bgAutoLoginGateMu.Lock()
			wait := s.backgroundAutoLoginWaitLocked(routeKey, now)
			s.bgAutoLoginGateMu.Unlock()
			if wait > 0 {
				if err := s.waitBackgroundSleep(ctx, wait); err != nil {
					return nil, err
				}
				continue
			}
			break
		}

		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		// Re-check after acquiring sem; if foreground auth started or cooldown was
		// recorded while waiting on sem, release sem immediately before sleeping.
		if s.fgAuthActive.Load() > 0 {
			<-sem
			if err := s.waitBackgroundSleep(ctx, 1500*time.Millisecond); err != nil {
				return nil, err
			}
			continue
		}
		now := s.currentTime()
		s.bgAutoLoginGateMu.Lock()
		wait := s.backgroundAutoLoginWaitLocked(routeKey, now)
		s.bgAutoLoginGateMu.Unlock()
		if wait > 0 {
			<-sem
			if err := s.waitBackgroundSleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}

		var releaseOnce sync.Once
		releaseSem := func() {
			releaseOnce.Do(func() {
				s.bgAutoLoginGateMu.Lock()
				s.bgAutoLoginLastAt = s.currentTime()
				s.bgAutoLoginGateMu.Unlock()
				<-sem
			})
		}
		return releaseSem, nil
	}
}

func (s *Service) StartAuthWithOptions(ctx context.Context, ownerAdminID, accountID int64, appleID, password string, region apple.Region, useLocalDeviceCode bool) (AuthResult, error) {
	defer s.beginForegroundAuth()()
	var result AuthResult
	err := s.withCodePermit(ctx, accountID, func(ctx context.Context) error {
		var (
			binding   LocalCodeBinding
			localCode bool
			endWindow func()
			err       error
		)
		result, binding, localCode, endWindow, err = s.startAuth(ctx, ownerAdminID, accountID, appleID, password, region, useLocalDeviceCode)
		if endWindow != nil {
			defer endWindow()
		}
		if err != nil {
			return err
		}
		if localCode && result.Status == StatusVerificationRequired && binding.ChallengeID != "" {
			result, err = s.tryCompleteInteractiveLocalCode(ctx, ownerAdminID, accountID, LocalCodePurposeICloudWeb, result, binding)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return result, err
}

func (s *Service) startAuth(ctx context.Context, ownerAdminID, accountID int64, appleID, password string, region apple.Region, useLocalDeviceCode bool) (AuthResult, LocalCodeBinding, bool, func(), error) {
	if ownerAdminID < 1 || accountID < 1 {
		return AuthResult{}, LocalCodeBinding{}, false, nil, errors.New("owner and account IDs must be positive")
	}
	appleID = strings.TrimSpace(appleID)
	if appleID == "" || password == "" {
		return AuthResult{}, LocalCodeBinding{}, false, nil, errors.New("Apple ID and password are required")
	}
	region, err := normalizeRegion(region)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	defer release()
	s.invalidateAutomaticLogin(accountID)
	defer func() { password = "" }()

	account, err := s.repo.GetAccount(ctx, accountID)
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
	s.deleteAccountChallenge(accountID)
	previous := s.previousSession(ctx, accountID, appleID, region)
	endWindow := s.beginLocalSignInWindow(accountID, localCode)
	keepWindow := false
	defer func() {
		if !keepWindow && endWindow != nil {
			endWindow()
		}
	}()
	configRevision, err := s.interactiveAutoLoginRevision(ctx, accountID)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	session, needsVerification, err := s.client.SignIn(appleCtx, appleID, password, region, previous)
	password = ""
	if err != nil {
		mapped := mapAppleError(err, false)
		if checkpointErr := s.preserveFailedWebTrust(ctx, accountID, identityOf(account), appleID, region, session); checkpointErr != nil {
			mapped = errors.Join(mapped, fmt.Errorf("save Apple browser trust checkpoint: %w", checkpointErr))
		}
		mapped = errors.Join(mapped, s.recordInteractiveAuth(ctx, accountID, configRevision, domain.AutoLoginChannelICloudWeb, mapped))
		return AuthResult{}, LocalCodeBinding{}, false, nil, mapped
	}
	normalizeSession(&session, appleID, region, s.now())
	if !sameEmail(session.AppleID, appleID) {
		return AuthResult{}, LocalCodeBinding{}, false, nil, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if localCode && needsVerification {
		session.WebVerification = deviceVerification(session.WebVerification)
	}

	if needsVerification {
		// 进入 2FA 挑战阶段时不提前销毁既有可用 Web 会话，避免用户在挑战阶段
		// 放弃或验证失败时连带打断正在运行的旧会话；仅在新会话验证成功后覆盖。
		flow, err := s.newChallenge(ownerAdminID, account, appleID, region, session)
		if err != nil {
			return AuthResult{}, LocalCodeBinding{}, false, nil, fmt.Errorf("create Apple verification challenge: %w", err)
		}
		flow.localCode = localCode
		s.challengeMu.Lock()
		s.challenges[flow.id] = flow
		s.challengeMu.Unlock()
		info := sessionInfoFromSession(session, StatusVerificationRequired, nil, &flow.expiresAt)
		binding, err := s.registerInteractiveChallenge(ctx, account, ownerAdminID, flow.id, LocalCodePurposeICloudWeb, flow.expiresAt)
		if err != nil {
			s.deleteChallenge(flow.id)
			return AuthResult{}, LocalCodeBinding{}, false, nil, err
		}
		keepWindow = localCode
		return AuthResult{Status: StatusVerificationRequired, ChallengeID: flow.id, Session: info, Verification: webVerificationInfo(session)}, binding, localCode, endWindow, nil
	}

	session.AuthenticatedAt = s.now().UTC()
	if err := s.attachManagementForWebLogin(ctx, accountID, &session); err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	record, err := s.persistSession(ctx, accountID, identityOf(account), session)
	if err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	if err := s.recordInteractiveAuth(ctx, accountID, configRevision, domain.AutoLoginChannelICloudWeb, nil); err != nil {
		return AuthResult{}, LocalCodeBinding{}, false, nil, err
	}
	s.resetSelfHealOnWebAuth(ctx, account, domain.AutoLoginChannelICloudWeb, "web_session_authenticated")
	info := sessionInfoFromRecord(record, session, StatusAuthenticated)
	return AuthResult{Status: StatusAuthenticated, Session: info}, LocalCodeBinding{}, localCode, nil, nil
}

func (s *Service) VerifyAuth(
	ctx context.Context,
	ownerAdminID, accountID int64,
	challengeID, code string,
) (AuthResult, error) {
	return s.verifyAuth(ctx, ownerAdminID, accountID, challengeID, code, "", 0)
}

func (s *Service) VerifyAuthWithMethod(ctx context.Context, ownerAdminID, accountID int64, challengeID, code, method string, phoneID int64) (AuthResult, error) {
	return s.verifyAuth(ctx, ownerAdminID, accountID, challengeID, code, method, phoneID)
}

func (s *Service) verifyAuth(ctx context.Context, ownerAdminID, accountID int64, challengeID, code, method string, phoneID int64) (AuthResult, error) {
	defer s.beginForegroundAuth()()
	var result AuthResult
	err := s.withCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		result, err = s.verifyAuthCode(ctx, ownerAdminID, accountID, challengeID, code, method, phoneID)
		return err
	})
	return result, err
}

func (s *Service) verifyAuthCode(ctx context.Context, ownerAdminID, accountID int64, challengeID, code, method string, phoneID int64) (AuthResult, error) {
	method = normalizeWebCodeMethod(method)
	if ownerAdminID < 1 || accountID < 1 {
		return AuthResult{}, errors.New("owner and account IDs must be positive")
	}
	challengeID = strings.TrimSpace(challengeID)
	code = strings.TrimSpace(code)
	if challengeID == "" || code == "" {
		return AuthResult{}, wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return AuthResult{}, err
	}
	defer release()
	s.invalidateAutomaticLogin(accountID)
	defer func() { code = "" }()

	flow, ok := s.readChallenge(challengeID, ownerAdminID, accountID)
	if !ok {
		return AuthResult{}, wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		s.deleteChallenge(challengeID)
		return AuthResult{}, err
	}
	if !sameIdentity(identityOf(account), flow.identity) || !sameAccountProxy(account.Proxy, flow.proxy) {
		s.deleteChallenge(challengeID)
		return AuthResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return AuthResult{}, err
	}
	appleCtx, method, err = s.webChallengeVerificationContext(appleCtx, flow.localCode, method, flow.session.WebVerification)
	if err != nil {
		return AuthResult{}, err
	}
	if method == "device" {
		phoneID = 0
	}

	verificationSession := flow.session
	if method != "" {
		if method != "sms" && method != "device" {
			return AuthResult{}, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
		}
		v := flow.session.WebVerification
		if method == "device" && v == nil {
			v = deviceVerification(nil)
		}
		if v == nil {
			return AuthResult{}, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
		}
		copy := *v
		if method == "sms" {
			found := false
			for _, phone := range v.Phones {
				found = found || phone.ID == phoneID
			}
			if !found {
				return AuthResult{}, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
			}
		}
		copy.Method, copy.PhoneID = method, phoneID
		verificationSession.WebVerification = &copy
	}
	if err := s.recordSubmittedCode(ctx, accountID, code); err != nil {
		return AuthResult{}, err
	}
	configRevision, err := s.interactiveAutoLoginRevision(ctx, accountID)
	if err != nil {
		return AuthResult{}, err
	}
	session, err := s.client.VerifyCode(appleCtx, verificationSession, code)
	code = ""
	if err != nil {
		mapped := mapAppleError(err, true)
		if errors.Is(mapped, ErrVerificationInvalid) {
			s.recordFailedAttempt(flow, session)
		} else {
			s.deleteChallenge(challengeID)
		}
		if checkpointErr := s.preserveFailedWebTrust(ctx, accountID, flow.identity, flow.appleID, flow.region, session); checkpointErr != nil {
			mapped = errors.Join(mapped, fmt.Errorf("save Apple browser trust checkpoint: %w", checkpointErr))
		}
		mapped = errors.Join(mapped, s.recordInteractiveAuth(ctx, accountID, configRevision, domain.AutoLoginChannelICloudWeb, mapped))
		return AuthResult{}, mapped
	}
	normalizeSession(&session, flow.appleID, flow.region, s.now())
	session.AuthenticatedAt = s.now().UTC()
	if err := s.attachManagementForWebLogin(ctx, accountID, &session); err != nil {
		return AuthResult{}, err
	}
	record, err := s.persistSession(ctx, accountID, flow.identity, session)
	if err != nil {
		s.deleteChallenge(challengeID)
		return AuthResult{}, err
	}
	s.deleteChallenge(challengeID)
	s.resolveLocalChallenge(ctx, accountID, challengeID, "consumed")
	if err := s.recordInteractiveAuth(ctx, accountID, configRevision, domain.AutoLoginChannelICloudWeb, nil); err != nil {
		return AuthResult{}, err
	}
	s.resetSelfHealOnWebAuth(ctx, account, domain.AutoLoginChannelICloudWeb, "web_session_authenticated")
	info := sessionInfoFromRecord(record, session, StatusAuthenticated)
	return AuthResult{Status: StatusAuthenticated, Session: info}, nil
}

func (s *Service) GetSession(ctx context.Context, accountID int64) (SessionInfo, error) {
	if accountID < 1 {
		return SessionInfo{}, errors.New("account ID must be positive")
	}
	record, err := s.repo.GetAppleWebSession(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return SessionInfo{Status: StatusLoginRequired}, nil
	}
	if err != nil {
		return SessionInfo{}, err
	}
	session, err := s.decryptSessionForChannel(ctx, record, LocalCodePurposeICloudWeb)
	if err != nil || !record.Authenticated {
		return SessionInfo{
			Status:  StatusExpired,
			AppleID: record.AppleID,
			Region:  publicRegion(record.Region),
		}, nil
	}
	info := sessionInfoFromRecord(record, session, StatusAuthenticated)
	if repo, ok := s.repo.(automaticLoginRepository); ok {
		state, err := repo.GetAccountAutoLoginState(ctx, accountID, domain.AutoLoginChannelICloudWeb)
		if err == nil && session.AuthenticatedAt.IsZero() && state.LastSuccessAt != nil && state.LastSuccessAt.After(*info.AuthenticatedAt) {
			info.AuthenticatedAt = cloneTime(state.LastSuccessAt)
		}
	}
	if info.ExpiresAt != nil && !info.ExpiresAt.After(s.now()) {
		info.Status = StatusExpired
	}
	return info, nil
}

func (s *Service) ClearAuth(ctx context.Context, accountID int64) error {
	if accountID < 1 {
		return errors.New("account ID must be positive")
	}
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return err
	}
	defer release()
	s.invalidateAutomaticLogin(accountID)
	s.deleteAccountChallenge(accountID)
	return s.locker.WithAccountLock(ctx, accountID, func() error {
		err := s.deleteWebSessionPreservingAccount(ctx, accountID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	})
}

func (s *Service) SyncAliases(ctx context.Context, accountID int64) (SyncResult, error) {
	result, err := s.syncAliasesOnce(ctx, accountID)
	fallbackTriggered := errors.Is(err, errNativeHMEFallback)
	if fallbackTriggered {
		result, err = s.syncAliasesOnce(ctx, accountID)
	}
	if err != nil {
		err = s.coalesceNativeHMEOmittedError(ctx, accountID, fallbackTriggered, err)
	}
	return result, err
}

func (s *Service) syncAliasesOnce(ctx context.Context, accountID int64) (SyncResult, error) {
	if err := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentSync, ""); err != nil {
		return SyncResult{}, err
	}
	ctx, finish, flowErr := s.beginRuntimeFlow(ctx, accountID)
	if flowErr != nil {
		return SyncResult{}, flowErr
	}
	defer finish()
	if accountID < 1 {
		return SyncResult{}, errors.New("account ID must be positive")
	}
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return SyncResult{}, err
	}
	defer release()
	startedAt := s.now()

	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return SyncResult{}, err
	}
	directory, err := s.readSyncDirectory(ctx, account)
	if err != nil {
		return SyncResult{}, err
	}
	_, _, err = directory.filterAliases(account.Email)
	if err != nil {
		return SyncResult{}, err
	}
	directory, reconcileReady, reconcileErr := s.directoryForReconciliation(ctx, account, startedAt, directory)
	list, updated := directory.list, directory.web
	filtered, inactive, err := directory.filterAliases(account.Email)
	if err != nil {
		return SyncResult{}, err
	}
	candidates := make([]domain.AliasImportCandidate, 0, len(filtered))
	rawKeys := make(map[string]string, len(filtered))
	for _, remote := range filtered {
		raw, hash, prefix, err := secure.NewAPIKey()
		if err != nil {
			return SyncResult{}, fmt.Errorf("generate imported alias API key: %w", err)
		}
		address := domain.NormalizeEmail(remote.HME)
		rawKeys[address] = raw
		candidates = append(candidates, domain.AliasImportCandidate{
			Address:      address,
			Label:        strings.TrimSpace(remote.Label),
			APIKeyHash:   hash,
			APIKeyPrefix: prefix,
			Active:       remote.IsActive,
		})
	}

	var imported domain.AliasImportResult
	var issued []domain.AliasImportCredential
	var saved domain.AppleWebSession
	var webInfo SessionInfo
	var directoryWarning string
	var reviewedCount int
	var removedCount int
	if reconcileErr != nil {
		directoryWarning = "APPLE_DIRECTORY_RECONCILIATION_PENDING"
	}
	err = s.locker.WithAccountLock(ctx, accountID, func() error {
		current, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !sameIdentity(identityOf(current), identityOf(account)) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		if directory.fromNative {
			webInfo, err = s.GetSession(ctx, accountID)
		} else if directory.fromAccount {
			webInfo, err = s.GetSession(ctx, accountID)
		} else {
			saved, err = s.saveSession(ctx, accountID, updated)
			webInfo = sessionInfoFromRecord(saved, updated, StatusAuthenticated)
		}
		if err != nil {
			return err
		}
		if credentialRepo, ok := s.repo.(CredentialImportRepository); ok {
			imported, issued, err = credentialRepo.ImportAliasesWithCredentials(ctx, accountID, candidates)
		} else {
			imported, err = s.repo.ImportAliases(ctx, accountID, candidates)
		}
		if errors.Is(err, store.ErrAliasOwnershipConflict) {
			return wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, err)
		}
		if errors.Is(err, store.ErrICloudMailboxRequired) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, err)
		}
		if err == nil {
			if snapshotErr := s.saveSyncForwardingSnapshot(ctx, account, directory); snapshotErr != nil && directoryWarning == "" {
				directoryWarning = "HME_FORWARDING_SNAPSHOT_PENDING"
			}
			var reviewErr error
			reviewedCount, reviewErr = s.confirmReviewedDirectoryAliases(ctx, accountID, filtered)
			if reviewErr != nil {
				directoryWarning = "APPLE_CANDIDATE_REVIEW_PENDING"
			}
			if repo, ok := s.repo.(directoryReconcileRepository); ok && reconcileReady {
				addresses := make([]string, 0, len(list.Aliases))
				for _, remote := range list.Aliases {
					addresses = append(addresses, remote.HME)
				}
				var cleanupErr error
				removedCount, cleanupErr = repo.ReconcileAppleDirectory(ctx, account, startedAt, addresses)
				if cleanupErr != nil {
					directoryWarning = "APPLE_DIRECTORY_RECONCILIATION_PENDING"
				}
			}
			// Clear stale unaddressed orphan creation intents once the authoritative
			// directory confirms the intent's label never materialized remotely.
			if intentRepo, ok := s.repo.(creationIntentRepository); ok && reconcileReady {
				intent, intentErr := intentRepo.GetHMECreationIntent(ctx, accountID)
				if intentErr == nil && strings.TrimSpace(intent.Address) == "" && !intent.LeaseUntil.After(startedAt) &&
					(strings.TrimSpace(intent.RemoteID) == "" || !intent.CreatedAt.Add(10*time.Minute).After(startedAt)) {
					if _, found := findCreationIntentAlias(list.Aliases, &intent); !found {
						intentErr = s.deleteOrphanCreationIntentLocked(ctx, &intent)
					}
				}
				if intentErr != nil && !errors.Is(intentErr, store.ErrNotFound) {
					directoryWarning = "APPLE_DIRECTORY_RECONCILIATION_PENDING"
				}
			}
		}
		return err
	})
	if err != nil {
		return SyncResult{}, err
	}

	created := make([]CreatedAlias, 0, len(imported.Created))
	issuedByAddress := make(map[string]string, len(issued))
	for _, credential := range issued {
		issuedByAddress[domain.NormalizeEmail(credential.Alias.Address)] = credential.APIKey
	}
	for _, alias := range imported.Created {
		apiKey := issuedByAddress[domain.NormalizeEmail(alias.Address)]
		if apiKey == "" {
			// Repositories that implement only the original ImportAliases
			// contract persisted this caller-issued key unchanged.
			apiKey = rawKeys[domain.NormalizeEmail(alias.Address)]
		}
		created = append(created, CreatedAlias{
			Alias:  alias,
			APIKey: apiKey,
		})
	}
	return SyncResult{
		DirectorySource: func() string {
			if directory.fromNative {
				return "apple_native"
			}
			if directory.fromAccount {
				return "apple_account"
			}
			return "icloud_web"
		}(),
		Summary: SyncSummary{
			DirectorySource: func() string {
				if directory.fromNative {
					return "apple_native"
				}
				if directory.fromAccount {
					return "apple_account"
				}
				return "icloud_web"
			}(),
			Total:                 len(filtered),
			CreatedCount:          len(imported.Created),
			ExistingCount:         len(imported.Existing),
			InactiveCount:         inactive,
			ImportedDisabledCount: imported.ImportedDisabledCount,
			ConflictCount:         len(imported.Conflicts),
			FilteredOutCount:      len(list.Aliases) - len(filtered),
			DirectoryWarning:      directoryWarning,
			ReviewedCount:         reviewedCount,
			RemovedCount:          removedCount,
		},
		Created: created,
		Session: webInfo,
	}, nil
}

// DeleteAlias permanently removes an Apple Hide My Email address before
// deleting its local record. Ambiguous remote results are reconciled only by
// reading Apple's authoritative directory.
func (s *Service) DeleteAlias(ctx context.Context, aliasID int64) error {
	if aliasID < 1 {
		return errors.New("alias ID must be positive")
	}
	deleteRepo, ok := s.repo.(AliasDeletionRepository)
	if !ok {
		return errors.New("alias deletion persistence is unavailable")
	}
	initial, err := deleteRepo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	if initial.AccountID < 1 {
		return errors.New("alias account ID must be positive")
	}
	if native, err := s.nativeHMEForOperation(ctx, initial.AccountID); err != nil {
		return err
	} else if native {
		err := s.deleteNativeAlias(ctx, aliasID)
		if !s.rememberNativeHMEUnavailable(ctx, initial.AccountID, err) {
			return err
		}
		if err := s.ensureHMEOperation(ctx, initial.AccountID, domain.HMEIntentManage, ""); err != nil {
			return err
		}
	}
	deleteClient, ok := s.client.(AliasDeletionClient)
	if !ok {
		return errors.New("Apple alias deletion client is unavailable")
	}

	return s.withAliasDeletionAccount(ctx, initial.AccountID, nil, func(_ func(context.Context, time.Duration) error) error {
		batch := aliasDeletionBatch{s: s, repo: deleteRepo, client: deleteClient, accountID: initial.AccountID}
		return batch.delete(ctx, aliasID)
	})
}

func (s *Service) prepareAliasDeletionSession(
	record domain.AppleWebSession,
	returned, fallback apple.Session,
) (apple.Session, error) {
	if !hasAppleSessionState(returned) {
		returned = fallback
	}
	if strings.TrimSpace(returned.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(returned.AppleID), strings.TrimSpace(record.AppleID)) {
		return apple.Session{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	normalizeSession(&returned, record.AppleID, fallback.Region, s.now())
	region, err := normalizeRegion(returned.Region)
	if err != nil {
		return apple.Session{}, err
	}
	returned.Region = region
	return returned, nil
}

func (s *Service) checkpointAliasDeletionSession(ctx context.Context, accountID int64, session apple.Session) error {
	persistContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), aliasDeletePersistTimeout)
	defer cancel()
	_, err := s.saveSession(persistContext, accountID, session)
	return err
}

func (s *Service) expireAliasDeletionSession(ctx context.Context, accountID int64, sessionErr error) error {
	persistContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), aliasDeletePersistTimeout)
	defer cancel()
	err := s.expireWebSessionPreservingTrust(persistContext, accountID)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	if err == nil {
		return sessionErr
	}
	return wrapError(CodeSessionExpired, ErrSessionExpired, errors.Join(
		sessionErr,
		fmt.Errorf("delete expired Apple session: %w", err),
	))
}

func (s *Service) deleteLocalAliasAfterApple(ctx context.Context, repo AliasDeletionRepository, aliasID int64) error {
	persistContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), aliasDeletePersistTimeout)
	defer cancel()
	if finalizer := aliasDeletionFinalizerFromContext(ctx); finalizer != nil {
		return finalizer(persistContext, aliasID)
	}
	return repo.DeleteAlias(persistContext, aliasID)
}

// CreateAutoAlias reserves exactly one Hide My Email address and publishes it
// locally with a complete persistent credential bundle. The method never
// retries reserve because repeating that remote side effect could create
// duplicates; only the read-only directory confirmation is retried.
func (s *Service) CreateAutoAlias(ctx context.Context, accountID int64) (createdAlias domain.Alias, resultErr error) {
	return s.CreateAliasWithChannel(ctx, accountID, "auto")
}

// CreateAliasWithChannel shares the same publication and reconciliation path
// for both Apple creation APIs. Only the remote reservation step differs.
func (s *Service) CreateAliasWithChannel(ctx context.Context, accountID int64, channel string) (createdAlias domain.Alias, resultErr error) {
	if channel == domain.ReceiveModeNative {
		channel = "auto"
	}
	if channel != "auto" && channel != "apple_account" && channel != "icloud_web" {
		return domain.Alias{}, errors.New("invalid alias creation channel")
	}
	if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, false); isoErr != nil {
		return domain.Alias{}, isoErr
	}
	if err := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentCreate, channel); err != nil {
		return domain.Alias{}, err
	}
	return s.createAliasWithChannel(ctx, accountID, channel, false)
}

// ProbeAliasWithChannel runs one user-triggered attempt without consuming any
// local creation quota or adding a local delay. Apple responses still control
// whether that individual request completes.
func (s *Service) ProbeAliasWithChannel(ctx context.Context, accountID int64, channel string) (domain.Alias, error) {
	ctx = netproxy.WithManualEgress(ctx)
	if channel == domain.ReceiveModeNative {
		channel = "auto"
	}
	if channel != "auto" && channel != "apple_account" && channel != "icloud_web" {
		return domain.Alias{}, errors.New("invalid alias creation channel")
	}
	return s.createAliasWithChannel(ctx, accountID, channel, true)
}

func (s *Service) createAliasWithChannel(ctx context.Context, accountID int64, channel string, probe bool) (createdAlias domain.Alias, resultErr error) {
	afterCreate := s.pendingFirstAliasForwarding(ctx, accountID)
	createdAlias, resultErr = s.createAliasOnChannel(ctx, accountID, channel, probe)
	// Creation and forwarding acquire the same operation and account locks.
	if resultErr == nil && afterCreate != nil {
		afterCreate(createdAlias)
	}
	return createdAlias, resultErr
}

func (s *Service) createAliasOnChannel(ctx context.Context, accountID int64, channel string, probe bool) (createdAlias domain.Alias, resultErr error) {
	var riskRegion string
	var riskRecorded bool
	defer func() {
		if riskRecorded {
			return
		}
		if risk, ok := classifyAutoLoginRiskError(resultErr); ok {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			defer cancel()
			if account, err := s.repo.GetAccount(recordCtx, accountID); err == nil {
				s.recordAntiBanRisk(recordCtx, account, riskRegion, risk)
			}
		}
	}()
	if channel == domain.ReceiveModeNative {
		channel = "auto"
	}
	var existingIntent *store.HMECreationIntent
	if repo, ok := s.repo.(creationIntentRepository); ok {
		intent, err := repo.GetHMECreationIntent(ctx, accountID)
		if err == nil {
			existingIntent = &intent
			if intent.Channel == domain.ReceiveModeNative {
				if s.nativeHME == nil {
					return domain.Alias{}, markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending,
						errors.New("native creation intent awaits its original directory backend")))
				}
				return s.createNativeAlias(ctx, accountID, domain.ReceiveModeNative, probe)
			}
			channel = intent.Channel
		} else if !errors.Is(err, store.ErrNotFound) {
			return domain.Alias{}, err
		}
	}
	attempt := &nativeCreationAttempt{}
	ctx = context.WithValue(ctx, nativeCreationAttemptKey{}, attempt)
	if existingIntent == nil {
		if native, err := s.nativeHMEForOperation(ctx, accountID); err != nil {
			return domain.Alias{}, err
		} else if native {
			nativeAccount, accErr := s.repo.GetAccount(ctx, accountID)
			if accErr != nil {
				return domain.Alias{}, accErr
			}
			if !nativeAccount.Enabled {
				return domain.Alias{}, wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
			}
			if guardErr := s.checkAntiBanGuard(ctx, nativeAccount, true); guardErr != nil {
				return domain.Alias{}, guardErr
			}
			created, err := s.createNativeAlias(ctx, accountID, channel, probe)
			fallbackToLegacy := s.rememberNativeHMEUnavailable(ctx, accountID, err)
			if !fallbackToLegacy {
				return created, err
			}
			if !probe {
				if err := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentCreate, channel); err != nil {
					return domain.Alias{}, err
				}
			}
		}
		if created, handled, err := s.reconcileNativeCandidateLegacy(ctx, accountID, probe); handled || err != nil {
			return created, err
		}
	}
	ctx, finish, flowErr := s.beginRuntimeFlow(ctx, accountID)
	if flowErr != nil {
		return domain.Alias{}, flowErr
	}
	defer finish()
	if channel != "auto" && channel != "apple_account" && channel != "icloud_web" {
		return domain.Alias{}, errors.New("invalid alias creation channel")
	}
	requestedChannel := channel
	currentPercent := autoCreatePreparingPercent
	pendingConfirmationTracked := false
	var claimedBackgroundBudget appleCreationBudgetRepository
	claimedCreationSlot := attempt.claimed
	var claimedAt time.Time
	var remoteCreationStarted bool
	if attempt.claimed {
		claimedBackgroundBudget, _ = s.repo.(appleCreationBudgetRepository)
	}
	reportProgress := func(phase domain.AliasCreationPhase, percent, attempt int) {
		if percent < 0 {
			percent = 0
		} else if percent > 100 {
			percent = 100
		}
		currentPercent = percent
		domain.ReportAliasCreationProgress(ctx, phase, percent, attempt)
	}
	reportProgress(domain.AliasCreationPhasePreparing, currentPercent, 0)
	defer func() {
		if resultErr != nil && pendingConfirmationTracked {
			resultErr = markPendingConfirmation(resultErr)
		}
		switch {
		case resultErr == nil:
			reportProgress(domain.AliasCreationPhaseCompleted, 100, 0)
		case Code(resultErr) == CodeAliasConfirmationPending:
			reportProgress(domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 0)
		case ctx.Err() != nil && contextOnlyError(resultErr):
			reportProgress(domain.AliasCreationPhaseCancelled, currentPercent, 0)
		default:
			reportProgress(domain.AliasCreationPhaseFailed, currentPercent, 0)
		}
	}()
	defer func() {
		if resultErr != nil && claimedCreationSlot && !remoteCreationStarted && !claimedAt.IsZero() {
			if releaser, ok := s.repo.(interface {
				ReleaseAppleCreationAttempt(context.Context, int64, time.Time) error
			}); ok {
				releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
				_ = releaser.ReleaseAppleCreationAttempt(releaseCtx, accountID, claimedAt)
				cancel()
			}
		}
	}()
	defer func() {
		if claimedBackgroundBudget == nil || (!errors.Is(resultErr, ErrRateLimited) && !apple.IsRateLimited(resultErr)) {
			return
		}
		var scoped interface{ CreationChannelScoped() bool }
		if errors.As(resultErr, &scoped) && scoped.CreationChannelScoped() {
			return
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		until := s.now().Add(max(domain.AppleCreationRateLimitCooldown, apple.RetryDelay(resultErr)))
		if err := claimedBackgroundBudget.PauseAppleCreation(persistCtx, accountID, until); err != nil {
			resultErr = errors.Join(resultErr, wrapPersistenceError(err))
		}
	}()

	if accountID < 1 {
		return domain.Alias{}, errors.New("account ID must be positive")
	}
	// Accept both the original repository contract and the short-lived richer
	// adapter shape used by early v2 integrations. The former preserves pending
	// key delivery; the latter remains usable for embedders that have not yet
	// added that optional field to their persistence layer.
	var countEnabled func(context.Context, int64) (int, error)
	var getPending func(context.Context, int64) (domain.PendingAliasAPIKey, error)
	var createAlias func(context.Context, domain.AppleWebSession, domain.Alias, string) (domain.Alias, domain.AppleWebSession, error)
	var confirmPending func(context.Context, domain.AppleWebSession, int64) (domain.Alias, domain.AppleWebSession, error)
	if autoRepo, ok := s.repo.(AutoCreateRepository); ok {
		countEnabled = autoRepo.CountEnabledAliasesByAccount
		getPending = autoRepo.GetPendingAutoAliasConfirmation
		createAlias = autoRepo.CreateAliasWithPendingAPIKey
		confirmPending = autoRepo.ConfirmPendingAutoAlias
	} else if modernRepo, ok := s.repo.(ModernAutoCreateRepository); ok {
		countEnabled = modernRepo.CountEnabledAliasesByAccount
		getPending = func(ctx context.Context, accountID int64) (domain.PendingAliasAPIKey, error) {
			alias, err := modernRepo.GetPendingAutoAliasConfirmation(ctx, accountID)
			if err != nil {
				return domain.PendingAliasAPIKey{}, err
			}
			return domain.PendingAliasAPIKey{Alias: alias}, nil
		}
		createAlias = func(ctx context.Context, session domain.AppleWebSession, alias domain.Alias, _ string) (domain.Alias, domain.AppleWebSession, error) {
			return modernRepo.CreateAutoAliasCandidate(ctx, session, alias)
		}
		confirmPending = modernRepo.ConfirmPendingAutoAlias
	} else {
		return domain.Alias{}, errors.New("automatic alias creation persistence is unavailable")
	}
	if occupancy, ok := s.repo.(interface {
		CountAliasCreationOccupancy(context.Context, int64) (int, error)
	}); ok {
		countEnabled = occupancy.CountAliasCreationOccupancy
	}
	if preferred := domain.ScheduledCreationChannel(ctx); !probe && channel == "auto" && preferred != "" {
		if repo, ok := s.repo.(channelPendingRepository); ok {
			getPending = func(ctx context.Context, id int64) (domain.PendingAliasAPIKey, error) {
				return repo.GetPendingAutoAliasConfirmationForChannel(ctx, id, preferred)
			}
		}
	}
	autoClient, ok := s.client.(AutoAliasClient)
	if !ok {
		return domain.Alias{}, errors.New("automatic alias creation client is unavailable")
	}
	if !s.hasPendingAPIKeyCipher() {
		return domain.Alias{}, errors.New("automatic alias key encryption is unavailable")
	}
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return domain.Alias{}, err
	}
	defer release()

	// Durable creation intents hold capacity while remote requests execute.
	// Account locks are used only around persistence and identity reads.
	var accountOnly bool
	var creationIdentity accountIdentity
	expireAutoSession := func(sessionErr error) error {
		cleanupContext, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancelCleanup()
		if accountOnly {
			managed, readErr := s.readAccountManagementSession(cleanupContext, accountID)
			if readErr == nil {
				managed.RefreshRejected, managed.UpdatedAt = true, s.now()
				readErr = s.persistAccountManagementSession(cleanupContext, accountID, creationIdentity, *managed)
			}
			s.markAutomaticChannelDemandedOnExpiry(cleanupContext, accountID, domain.AutoLoginChannelAppleAccount)
			s.NotifyAutomaticLogin(accountID)
			return wrapError(CodeAccountSessionExpired, ErrSessionExpired, errors.Join(sessionErr, readErr))
		}
		deleteErr := s.locker.WithAccountLock(cleanupContext, accountID, func() error {
			err := s.expireWebSessionPreservingTrust(cleanupContext, accountID)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		})
		s.markAutomaticChannelDemandedOnExpiry(cleanupContext, accountID, domain.AutoLoginChannelICloudWeb)
		s.NotifyAutomaticLogin(accountID)
		if errors.Is(deleteErr, store.ErrNotFound) {
			deleteErr = nil
		}
		if deleteErr == nil {
			return sessionErr
		}
		return wrapError(CodeSessionExpired, ErrSessionExpired, errors.Join(
			sessionErr,
			fmt.Errorf("delete expired Apple session: %w", deleteErr),
		))
	}

	reportProgress(domain.AliasCreationPhaseCheckingAccount, autoCreateCheckingAccountPercent, 0)
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return domain.Alias{}, err
	}
	creationIdentity = identityOf(account)
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return domain.Alias{}, err
	}
	if !account.Enabled {
		return domain.Alias{}, wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	if guardErr := s.checkAntiBanGuard(ctx, account, true); guardErr != nil {
		return domain.Alias{}, guardErr
	}
	if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, probe); isoErr != nil {
		return domain.Alias{}, isoErr
	}
	if domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
		return domain.Alias{}, wrapError(CodeMailboxAuthenticationPaused, domain.ErrIMAPAuthenticationPaused, nil)
	}
	reportProgress(domain.AliasCreationPhaseCheckingCapacity, autoCreateCheckingCapacityPercent, 0)
	pendingConfirmation, pendingErr := getPending(ctx, accountID)
	hasPendingConfirmation := pendingErr == nil
	pendingConfirmationTracked = hasPendingConfirmation
	if pendingErr != nil && !errors.Is(pendingErr, store.ErrNotFound) {
		return domain.Alias{}, pendingErr
	}
	hasIntent, err := s.hasCreationIntent(ctx, accountID)
	if err != nil {
		return domain.Alias{}, err
	}
	if !hasPendingConfirmation && !hasIntent {
		count, err := countEnabled(ctx, accountID)
		if err != nil {
			return domain.Alias{}, err
		}
		if count >= domain.MaxEnabledAliasesPerAccount {
			return domain.Alias{}, store.ErrAliasLimit
		}
	}
	claimCreationSlot := func() error {
		if probe || claimedCreationSlot {
			return nil
		}
		budget, ok := s.repo.(appleCreationBudgetRepository)
		if !ok {
			return nil
		}
		now := s.now()
		if err := s.claimBackgroundCreationBudget(ctx, budget, accountID, now, probe); err != nil {
			return err
		}
		claimedBackgroundBudget = budget
		claimedCreationSlot = true
		claimedAt = now
		return nil
	}

	reportProgress(domain.AliasCreationPhaseLoadingSession, autoCreateLoadingSessionPercent, 0)
	prepared, err := s.prepareAliasCreation(ctx, account, channel)
	if err != nil {
		return domain.Alias{}, err
	}
	accountOnly = prepared.AccountOnly
	record, session := prepared.Record, prepared.Session
	if accountOnly {
		originalCreateAlias, originalConfirmPending := createAlias, confirmPending
		channel = "apple_account"
		repo := s.repo.(channelAutoCreateRepository)
		createAlias = func(ctx context.Context, record domain.AppleWebSession, alias domain.Alias, key string) (domain.Alias, domain.AppleWebSession, error) {
			if !accountOnly {
				return originalCreateAlias(ctx, record, alias, key)
			}
			return repo.CreateAliasWithPendingAPIKeyForChannel(ctx, "apple_account", record, alias, key)
		}
		confirmPending = func(ctx context.Context, record domain.AppleWebSession, id int64) (domain.Alias, domain.AppleWebSession, error) {
			if !accountOnly {
				return originalConfirmPending(ctx, record, id)
			}
			return repo.ConfirmPendingAutoAliasForChannel(ctx, "apple_account", record, id)
		}
	} else {
		record, session, err = s.loadSession(ctx, accountID)
	}
	if err != nil {
		if errors.Is(err, ErrSessionExpired) {
			err = expireAutoSession(err)
		}
		return domain.Alias{}, err
	}
	trustedDSID := strings.TrimSpace(session.DSID)
	if trustedDSID == "" && !accountOnly {
		return domain.Alias{}, expireAutoSession(wrapError(CodeSessionExpired, ErrSessionExpired,
			errors.New("stored Apple session omitted the account identifier")))
	}
	// Interactive and unscheduled callers must use the same pending scope as
	// the channel they will actually select. An expired ACC candidate must not
	// block an independent Web attempt; unknown provenance still gates both.
	if repo, ok := s.repo.(channelPendingRepository); ok && hasPendingConfirmation {
		selected := channel
		if selected == "auto" {
			selected = ""
			if !probe {
				selected = domain.ScheduledCreationChannel(ctx)
			}
			if selected == "" {
				selected = "icloud_web"
				if accountCreationSessionUsable(session.Account, s.now()) && !domain.WebOnlyCreation(ctx) {
					selected = "apple_account"
				}
			}
		}
		pendingConfirmation, pendingErr = repo.GetPendingAutoAliasConfirmationForChannel(ctx, accountID, selected)
		if pendingErr != nil && !errors.Is(pendingErr, store.ErrNotFound) {
			return domain.Alias{}, pendingErr
		}
		hasPendingConfirmation = pendingErr == nil
		pendingConfirmationTracked = hasPendingConfirmation
		if !hasPendingConfirmation && !hasIntent {
			count, err := countEnabled(ctx, accountID)
			if err != nil {
				return domain.Alias{}, err
			}
			if count >= domain.MaxEnabledAliasesPerAccount {
				return domain.Alias{}, store.ErrAliasLimit
			}
		}
	}
	// A fresh address consumes a creation slot before any Apple request. A
	// pre-existing candidate follows the reconciliation path below without
	// claiming another slot.
	if !hasPendingConfirmation && !hasIntent {
		if err := claimCreationSlot(); err != nil {
			return domain.Alias{}, err
		}
	}
	reportProgress(domain.AliasCreationPhaseValidatingSession, autoCreateValidatingSessionPercent, 0)
	validated := session
	if !accountOnly {
		validated, err = s.client.Validate(appleCtx, session)
	}
	if err != nil {
		mapped := mapAppleError(err, false)
		if errors.Is(mapped, ErrSessionExpired) {
			mapped = expireAutoSession(mapped)
		}
		if hasPendingConfirmation &&
			(errors.Is(mapped, ErrUpstream) || errors.Is(mapped, ErrRateLimited)) {
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, mapped)
		}
		return domain.Alias{}, mapped
	}
	if strings.TrimSpace(validated.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(validated.AppleID), strings.TrimSpace(record.AppleID)) {
		return domain.Alias{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if identityErr := validateSessionDSID(trustedDSID, validated); !accountOnly && identityErr != nil {
		if errors.Is(identityErr, ErrSessionExpired) {
			identityErr = expireAutoSession(identityErr)
		}
		return domain.Alias{}, identityErr
	}
	normalizeSession(&validated, record.AppleID, session.Region, s.now())
	if validated.Region != "" {
		riskRegion = string(validated.Region)
	}

	// Apple reserve uses the account-wide selectedForwardTo setting and does
	// not accept a per-request forwarding address. Confirm that target before
	// the irreversible reserve call. The reserve response may omit
	// forwardToEmail, so checking only after creation both misclassifies a valid
	// response and can leave an untracked remote alias.
	if hasPendingConfirmation {
		// With a staged alias, this directory read is reconciliation rather
		// than a forwarding preflight. Report the real operation before the
		// network call so failures retain the correct stage.
		reportProgress(domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 1)
	} else {
		reportProgress(domain.AliasCreationPhaseCheckingForwarding, autoCreateCheckingForwardingPercent, 0)
	}
	listAliases := s.client.ListAliases
	if accountOnly {
		listAliases = func(ctx context.Context, session apple.Session) (apple.ListResult, apple.Session, error) {
			if !accountOnly {
				return s.client.ListAliases(ctx, session)
			}
			list, returned, err := s.listCreationAccountAliases(ctx, session)
			if !probe {
				err = s.scopeCreationThrottle(ctx, accountID, "apple_account", err)
			}
			return list, returned, err
		}
	}
	listedAt := s.now()
	settings, listedSession, err := listAliases(appleCtx, validated)
	if err != nil {
		if accountOnly && listedSession.Account != nil {
			if explicitWebFailure(err, apple.ErrInvalidSession) {
				return domain.Alias{}, expireAutoSession(mapAppleError(err, false))
			}
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			persistErr := s.persistAccountManagementSession(persistCtx, accountID, creationIdentity, *listedSession.Account)
			cancel()
			return domain.Alias{}, errors.Join(mapAppleError(err, false), persistErr)
		}
		mapped := mapAppleError(err, false)
		if errors.Is(err, apple.ErrHMEAuthentication) {
			if checkpointErr := s.preserveValidatedDirectorySession(ctx, account, record, session, validated, false); checkpointErr != nil {
				return domain.Alias{}, errors.Join(wrapPersistenceError(checkpointErr), mapped)
			}
		}
		if errors.Is(mapped, ErrSessionExpired) {
			mapped = expireAutoSession(mapped)
		}
		if hasPendingConfirmation &&
			(errors.Is(mapped, ErrUpstream) || errors.Is(mapped, ErrRateLimited)) {
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, mapped)
		}
		return domain.Alias{}, mapped
	}
	if strings.TrimSpace(listedSession.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(listedSession.AppleID), strings.TrimSpace(record.AppleID)) {
		return domain.Alias{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if identityErr := validateSessionDSID(trustedDSID, listedSession); !accountOnly && identityErr != nil {
		if errors.Is(identityErr, ErrSessionExpired) {
			identityErr = expireAutoSession(identityErr)
		}
		return domain.Alias{}, identityErr
	}
	normalizeSession(&listedSession, record.AppleID, validated.Region, s.now())
	listedRegion, err := normalizeRegion(listedSession.Region)
	if err != nil {
		return domain.Alias{}, err
	}
	listedSession.Region = listedRegion
	if listedRegion != "" {
		riskRegion = string(listedRegion)
	}
	// Keep an explicit Apple selection, including a newly added reachable email.
	forwardTarget := account.Email
	if selected := domain.NormalizeEmail(settings.SelectedForwardTo); selected != "" &&
		containsForwardingCandidate(settings.ForwardToEmails, selected) {
		forwardTarget = selected
	}
	checkpointSession := func(operationContext context.Context, session apple.Session) error {
		if accountOnly {
			if session.Account == nil || !sameEmail(session.Account.AppleID, account.LoginID()) {
				return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
			}
			return s.persistAccountManagementSession(operationContext, accountID, identityOf(account), *session.Account)
		}
		_, err := s.persistSession(operationContext, accountID, identityOf(account), session)
		return err
	}
	checkpointReturnedSession := func(operationContext context.Context, returned *apple.Session, fallbackRegion apple.Region) error {
		if strings.TrimSpace(returned.AppleID) != "" &&
			!strings.EqualFold(strings.TrimSpace(returned.AppleID), strings.TrimSpace(record.AppleID)) {
			return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		if identityErr := validateSessionDSID(trustedDSID, *returned); !accountOnly && identityErr != nil {
			return identityErr
		}
		normalizeSession(returned, record.AppleID, fallbackRegion, s.now())
		region, err := normalizeRegion(returned.Region)
		if err != nil {
			return err
		}
		returned.Region = region
		return checkpointSession(operationContext, *returned)
	}
	creationSessionRecord := func(operationContext context.Context, returned apple.Session) (domain.AppleWebSession, error) {
		if accountOnly {
			return s.accountCreationSessionRecord(operationContext, accountID, record.AppleID, returned)
		}
		return s.autoCreateSessionRecord(operationContext, accountID, record.AppleID, trustedDSID, validated.Region, returned)
	}
	publishAlias := func(
		operationContext context.Context,
		sessionRecord domain.AppleWebSession,
		alias domain.Alias,
		apiKeyCiphertext string,
	) (domain.Alias, error) {
		var saved domain.Alias
		publish := func() error {
			current, err := s.repo.GetAccount(operationContext, accountID)
			if err != nil {
				return err
			}
			if !current.Enabled {
				return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
			}
			if !sameIdentity(identityOf(current), identityOf(account)) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			var saveErr error
			saved, _, saveErr = createAlias(
				operationContext, sessionRecord, alias, apiKeyCiphertext,
			)
			return saveErr
		}
		publishErr := s.locker.WithAccountLock(operationContext, accountID, publish)
		if errors.Is(publishErr, store.ErrAliasOwnershipConflict) {
			return domain.Alias{}, wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, publishErr)
		}
		if errors.Is(publishErr, store.ErrICloudMailboxRequired) {
			return domain.Alias{}, wrapError(CodeAccountChanged, ErrAccountChanged, publishErr)
		}
		return saved, publishErr
	}
	confirmPendingAlias := func(
		operationContext context.Context,
		pending domain.Alias,
		confirmed apple.Alias,
		returned apple.Session,
		attempt int,
	) (domain.Alias, error) {
		reportProgress(domain.AliasCreationPhaseConfirming, autoCreateConfirmingPercent, attempt)
		address, err := normalizeAutoAliasAddress(confirmed.HME)
		if err != nil {
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, err)
		}
		if address != domain.NormalizeEmail(pending.Address) {
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending,
				errors.New("Apple returned a different pending alias address"))
		}
		if !confirmed.IsActive {
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending,
				errors.New("Apple returned an inactive pending alias"))
		}
		if !sameEmail(confirmed.ForwardToEmail, forwardTarget) {
			return domain.Alias{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		sessionRecord, err := creationSessionRecord(operationContext, returned)
		if err != nil {
			if Code(err) != "" {
				return domain.Alias{}, err
			}
			return domain.Alias{}, wrapPersistenceError(err)
		}
		reportProgress(domain.AliasCreationPhaseSavingResult, autoCreateSavingResultPercent, attempt)
		var saved domain.Alias
		confirm := func() error {
			current, err := s.repo.GetAccount(operationContext, accountID)
			if err != nil {
				return err
			}
			if !current.Enabled {
				return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
			}
			if !sameIdentity(identityOf(current), identityOf(account)) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			var confirmErr error
			saved, _, confirmErr = confirmPending(operationContext, sessionRecord, pending.ID)
			return confirmErr
		}
		confirmErr := s.locker.WithAccountLock(operationContext, accountID, confirm)
		if confirmErr != nil {
			if errors.Is(confirmErr, store.ErrICloudMailboxRequired) {
				confirmErr = wrapError(CodeAccountChanged, ErrAccountChanged, confirmErr)
			} else {
				confirmErr = wrapPersistenceError(confirmErr)
			}
		}
		return saved, confirmErr
	}
	confirmAccountDetail := func(candidate apple.Alias, session apple.Session) (apple.Alias, apple.Session, error) {
		reader, ok := s.client.(accountAliasReader)
		if !ok || session.Account == nil || candidate.AnonymousID == "" {
			return candidate, session, nil
		}
		confirmed, managed, readErr := reader.GetAccountAlias(appleCtx, *session.Account, candidate)
		session.Account = &managed
		if !probe {
			readErr = s.scopeCreationThrottle(ctx, accountID, "apple_account", readErr)
		}
		if err := checkpointSession(ctx, session); err != nil {
			return candidate, session, errors.Join(wrapPersistenceError(err), readErr)
		}
		if readErr != nil {
			return candidate, session, mapAppleError(readErr, false)
		}
		return confirmed, session, nil
	}
	// ListAliases may rotate cookies even when the forwarding preflight rejects
	// the operation. Preserve that valid checkpoint so a corrected setting does
	// not force an otherwise unnecessary Apple login.
	if err := checkpointSession(ctx, listedSession); err != nil {
		return domain.Alias{}, wrapPersistenceError(err)
	}
	if hasPendingConfirmation {
		persistManaged := func(opCtx context.Context, managed apple.AccountSession) error {
			return s.persistAccountManagementSession(opCtx, accountID, identityOf(account), managed)
		}
		reviewed, positive, returned, reviewErr := s.reviewOldAccountCandidate(appleCtx, account, pendingConfirmation, settings, listedSession, persistManaged)
		if reviewErr != nil {
			return domain.Alias{}, reviewErr
		}
		listedSession = returned
		if positive != nil {
			return confirmPendingAlias(ctx, pendingConfirmation.Alias, *positive, listedSession, 1)
		}
		if reviewed {
			hasPendingConfirmation, pendingConfirmationTracked = false, false
			count, err := countEnabled(ctx, accountID)
			if err != nil {
				return domain.Alias{}, err
			}
			if count >= domain.MaxEnabledAliasesPerAccount {
				return domain.Alias{}, store.ErrAliasLimit
			}
		}
	}
	if hasPendingConfirmation {
		confirmed, found := findAppleAlias(settings.Aliases, pendingConfirmation.Alias.Address)
		if found {
			return confirmPendingAlias(ctx, pendingConfirmation.Alias, confirmed, listedSession, 1)
		}
		_, hasCompleter := s.client.(accountAliasCompleter)
		canResumeAccountAlias := hasCompleter &&
			pendingConfirmation.CreationChannel == "apple_account" &&
			pendingConfirmation.CreationRemoteID == "" &&
			listedSession.Account != nil &&
			listedSession.Account.APIKey != "" &&
			!listedSession.Account.RefreshRejected &&
			sameEmail(listedSession.Account.AppleID, record.AppleID)
		if accountOnly && pendingConfirmation.CreationChannel == "apple_account" && pendingConfirmation.CreationRemoteID == "" && !canResumeAccountAlias {
			// A single Account directory cannot resolve an uncertain reservation
			// when idempotent completion is unavailable. Keep it pending until a
			// positive observation or 24h stale candidate review clears it.
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
		}

		pendingCreatedAt := pendingConfirmation.CreatedAt
		if pendingCreatedAt.IsZero() {
			pendingCreatedAt = pendingConfirmation.Alias.CreatedAt
		}
		staleBefore := s.now().Add(-stalePendingAliasConfirmationAge)
		var resumeCause error
		completionAcknowledged := false
		if pendingConfirmation.CreationChannel == "apple_account" && pendingConfirmation.CreationRemoteID != "" {
			if !probe {
				until, err := s.creationChannelPausedUntil(ctx, accountID, "apple_account")
				if err != nil {
					return domain.Alias{}, wrapPersistenceError(err)
				}
				if until.After(s.now()) {
					return domain.Alias{}, creationCooldownError(until, s.now())
				}
			}
			candidate := apple.Alias{HME: pendingConfirmation.Address, AnonymousID: pendingConfirmation.CreationRemoteID}
			confirmed, returned, detailErr := confirmAccountDetail(candidate, listedSession)
			if detailErr == nil && confirmed.ForwardToEmail != "" {
				return confirmPendingAlias(ctx, pendingConfirmation.Alias, confirmed, returned, 2)
			}
			return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, detailErr)
		}
		{
			// A generated address can survive a temporary failure while Apple is
			// completing it. Resume that idempotent second step before treating
			// the candidate as directory-propagation pending.
			if completer, ok := s.client.(accountAliasCompleter); ok && pendingConfirmation.CreationChannel != "icloud_web" && listedSession.Account != nil &&
				listedSession.Account.APIKey != "" && !listedSession.Account.RefreshRejected && sameEmail(listedSession.Account.AppleID, record.AppleID) {
				if !probe {
					until, err := s.creationChannelPausedUntil(ctx, accountID, "apple_account")
					if err != nil {
						return domain.Alias{}, wrapPersistenceError(err)
					}
					if until.After(s.now()) {
						return domain.Alias{}, creationCooldownError(until, s.now())
					}
				}
				if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, probe); isoErr != nil {
					pendingConfirmationTracked = false
					return domain.Alias{}, isoErr
				}
				resumed, managed, resumeErr := completer.CompleteAccountAlias(
					appleCtx, *listedSession.Account, pendingConfirmation.Alias.Address, pendingConfirmation.Alias.Label, "",
				)
				listedSession.Account = &managed
				if !probe {
					resumeErr = s.scopeCreationThrottle(ctx, accountID, "apple_account", resumeErr)
				}
				if err := checkpointSession(ctx, listedSession); err != nil {
					return domain.Alias{}, errors.Join(wrapPersistenceError(err), resumeErr)
				}
				completionAcknowledged = resumeErr == nil && resumed.AnonymousID != ""
				if completionAcknowledged {
					if !sameEmail(resumed.HME, pendingConfirmation.Address) {
						return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, errors.New("completed candidate address mismatch"))
					}
					if repo, ok := s.repo.(candidateDetailRepository); ok {
						persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
						err := repo.SaveAliasCreationCandidateDetail(persistCtx, accountID, pendingConfirmation.ID, "apple_account", resumed.AnonymousID)
						cancel()
						if err != nil {
							return domain.Alias{}, wrapPersistenceError(err)
						}
					}
					var detailErr error
					resumed, listedSession, detailErr = confirmAccountDetail(resumed, listedSession)
					if detailErr == nil && resumed.ForwardToEmail != "" {
						return confirmPendingAlias(ctx, pendingConfirmation.Alias, resumed, listedSession, 2)
					}
					resumeErr = detailErr
				}
				resumeCause = resumeErr
				if strings.TrimSpace(resumed.HME) != "" {
					resumedSettings, resumedSession, listErr := listAliases(appleCtx, listedSession)
					if hasAppleSessionState(resumedSession) {
						listedSession = resumedSession
					}
					if err := checkpointSession(ctx, listedSession); err != nil {
						return domain.Alias{}, wrapPersistenceError(err)
					}
					if listErr == nil {
						if confirmed, found := findAppleAlias(resumedSettings.Aliases, pendingConfirmation.Alias.Address); found {
							return confirmPendingAlias(ctx, pendingConfirmation.Alias, confirmed, listedSession, 2)
						}
					}
				}
				if resumeErr != nil && (errors.Is(resumeErr, apple.ErrInvalidSession) ||
					apple.IsRateLimited(resumeErr) ||
					errors.Is(resumeErr, apple.ErrCreationNotAllowed) ||
					errors.Is(resumeErr, apple.ErrTermsRequired)) {
					return domain.Alias{}, mapAppleError(resumeErr, false)
				}
			}
		}
		if resumeCause != nil || completionAcknowledged || pendingConfirmation.CreationChannel != "" || pendingCreatedAt.IsZero() || pendingCreatedAt.After(staleBefore) {
			return domain.Alias{}, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				errors.Join(errors.New("Apple list omitted the pending reserved alias"), resumeCause),
			)
		}
		discarder, ok := s.repo.(StalePendingAutoAliasRepository)
		if !ok {
			return domain.Alias{}, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				errors.New("Apple list omitted a stale pending reserved alias"),
			)
		}
		if err := discarder.DiscardStalePendingAutoAlias(ctx, accountID, pendingConfirmation.Alias.ID, staleBefore); err != nil {
			if errors.Is(err, store.ErrAliasConfirmationPending) || errors.Is(err, store.ErrNotFound) {
				return domain.Alias{}, wrapError(
					CodeAliasConfirmationPending,
					ErrAliasConfirmationPending,
					errors.New("pending reserved alias changed before stale recovery"),
				)
			}
			return domain.Alias{}, wrapPersistenceError(err)
		}
		// The full directory has remained authoritative and omitted this address
		// beyond the confirmation window. Its local key bundle was never issued,
		// so resume from the regular capacity and forwarding preflight.
		hasPendingConfirmation = false
		pendingConfirmationTracked = false
		count, err := countEnabled(ctx, accountID)
		if err != nil {
			return domain.Alias{}, err
		}
		if count >= domain.MaxEnabledAliasesPerAccount {
			return domain.Alias{}, store.ErrAliasLimit
		}
	}
	forwardingErr := validateAutoCreateForwardingTarget(settings, forwardTarget)
	if errors.Is(forwardingErr, ErrForwardingTargetMissing) {
		if accountOnly {
			return domain.Alias{}, forwardingErr
		}
		updater, canUpdate := s.client.(ForwardingTargetUpdater)
		initTarget := ""
		if canUpdate && len(settings.Aliases) == 0 {
			initTarget = s.selectInitialForwardingTarget(ctx, account, settings.ForwardToEmails)
		}
		if initTarget == "" {
			return domain.Alias{}, forwardingErr
		}

		if err := ctx.Err(); err != nil {
			return domain.Alias{}, err
		}
		if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, probe); isoErr != nil {
			return domain.Alias{}, isoErr
		}
		forwardTarget = initTarget
		reportProgress(domain.AliasCreationPhaseInitializingForwarding, autoCreateInitializingForwardingPercent, 0)
		updatedForwardingSession, updateErr := updater.UpdateForwardTo(appleCtx, listedSession, initTarget)
		if !hasAppleSessionState(updatedForwardingSession) {
			updatedForwardingSession = listedSession
		}
		var mappedUpdateErr error
		if updateErr != nil {
			mappedUpdateErr = mapAppleError(updateErr, false)
			if errors.Is(mappedUpdateErr, ErrSessionExpired) {
				return domain.Alias{}, expireAutoSession(mappedUpdateErr)
			}
		}
		checkpointContext, cancelCheckpoint := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		checkpointErr := checkpointReturnedSession(checkpointContext, &updatedForwardingSession, listedSession.Region)
		cancelCheckpoint()
		if checkpointErr != nil {
			checkpointErr = wrapPersistenceError(checkpointErr)
			if mappedUpdateErr != nil {
				return domain.Alias{}, errors.Join(checkpointErr, mappedUpdateErr)
			}
			return domain.Alias{}, checkpointErr
		}
		if mappedUpdateErr != nil && !errors.Is(mappedUpdateErr, ErrUpstream) &&
			!errors.Is(mappedUpdateErr, context.Canceled) &&
			!errors.Is(mappedUpdateErr, context.DeadlineExceeded) {
			return domain.Alias{}, mappedUpdateErr
		}

		verifyContext, cancelVerify := context.WithTimeout(context.WithoutCancel(appleCtx), autoCreateRecoveryTimeout)
		verifiedSettings, verifiedSession, verifyErr := s.client.ListAliases(verifyContext, updatedForwardingSession)
		cancelVerify()
		if !hasAppleSessionState(verifiedSession) {
			verifiedSession = updatedForwardingSession
		}
		var mappedVerifyErr error
		if verifyErr != nil {
			mappedVerifyErr = mapAppleError(verifyErr, false)
			if errors.Is(mappedVerifyErr, ErrSessionExpired) {
				mappedVerifyErr = expireAutoSession(mappedVerifyErr)
				if mappedUpdateErr != nil {
					return domain.Alias{}, errors.Join(mappedVerifyErr, mappedUpdateErr)
				}
				return domain.Alias{}, mappedVerifyErr
			}
		}
		verifyCheckpointContext, cancelVerifyCheckpoint := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		checkpointErr = checkpointReturnedSession(verifyCheckpointContext, &verifiedSession, updatedForwardingSession.Region)
		cancelVerifyCheckpoint()
		if checkpointErr != nil {
			checkpointErr = wrapPersistenceError(checkpointErr)
			if mappedVerifyErr != nil {
				checkpointErr = errors.Join(checkpointErr, mappedVerifyErr)
			}
			if mappedUpdateErr != nil {
				return domain.Alias{}, errors.Join(checkpointErr, mappedUpdateErr)
			}
			return domain.Alias{}, checkpointErr
		}
		if mappedVerifyErr != nil {
			if callerErr := ctx.Err(); callerErr != nil {
				return domain.Alias{}, callerErr
			}
			if mappedUpdateErr != nil {
				return domain.Alias{}, errors.Join(mappedVerifyErr, mappedUpdateErr)
			}
			return domain.Alias{}, mappedVerifyErr
		}
		settings = verifiedSettings
		listedSession = verifiedSession
		// Apple's /v2/hme/list can still report empty selectedForwardTo on a
		// zero-alias account even after UpdateForwardTo returns HTTP 200.
		if mappedUpdateErr == nil && len(settings.Aliases) == 0 && domain.NormalizeEmail(settings.SelectedForwardTo) == "" {
			settings.SelectedForwardTo = initTarget
		}
		forwardingErr = validateAutoCreateForwardingTarget(settings, forwardTarget)
		if callerErr := ctx.Err(); callerErr != nil {
			return domain.Alias{}, callerErr
		}
		if forwardingErr != nil && mappedUpdateErr != nil {
			return domain.Alias{}, errors.Join(forwardingErr, mappedUpdateErr)
		}
	}
	if forwardingErr != nil {
		return domain.Alias{}, forwardingErr
	}

	// A stale candidate was removed after the authoritative directory omitted
	// it; a new generated address now needs its normal creation slot.
	if !hasIntent {
		if err := claimCreationSlot(); err != nil {
			return domain.Alias{}, err
		}
	}

	// Prepare the one-time API key before reserve. The store later reuses this
	// exact key for the v2 bundle, so the legacy delivery queue and every v2
	// authenticator agree on one credential.
	reportProgress(domain.AliasCreationPhasePreparingKey, autoCreatePreparingKeyPercent, 0)
	rawKey, hash, prefix, err := secure.NewAPIKey()
	if err != nil {
		return domain.Alias{}, wrapCryptoError(fmt.Errorf("generate automatic alias API key: %w", err))
	}
	apiKeyCiphertext, err := s.encryptHMEIntentAPIKey(account.ID, rawKey)
	rawKey = ""
	if err != nil {
		return domain.Alias{}, wrapCryptoError(fmt.Errorf("encrypt automatic alias API key: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return domain.Alias{}, err
	}
	intentLabel, intentNote, err := newAliasCreationMetadata()
	if err != nil {
		return domain.Alias{}, wrapCryptoError(err)
	}
	recovery, err := s.reconcileCreationIntent(ctx, account, store.HMECreationIntent{
		AccountID: accountID, Channel: channel, Label: intentLabel, Note: intentNote,
		APIKeyHash: hash, APIKeyPrefix: prefix, APIKeyCiphertext: apiKeyCiphertext,
	}, settings.Aliases, listedAt)
	if err != nil {
		return domain.Alias{}, err
	}
	intent := recovery.intent
	if intent != nil {
		hash, prefix, apiKeyCiphertext = intent.APIKeyHash, intent.APIKeyPrefix, intent.APIKeyCiphertext
		ctx, appleCtx = creationIntentContext(ctx, intent), creationIntentContext(appleCtx, intent)
	}
	created, updated := recovery.alias, listedSession
	var createErr error
	if recovery.resumed {
		pendingConfirmationTracked = true
		if accountOnly || intent.Channel == "apple_account" {
			created.Origin = "APPLE_ACCOUNT"
		}
	} else {
		reportProgress(domain.AliasCreationPhaseReserving, autoCreateReservingPercent, 0)
		if err := claimCreationSlot(); err != nil {
			_ = s.releaseCreationIntent(ctx, intent)
			return domain.Alias{}, err
		}
		if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, probe); isoErr != nil {
			_ = s.releaseCreationIntent(ctx, intent)
			return domain.Alias{}, isoErr
		}
		if err := s.checkpointCreationIntent(ctx, intent, "", "", true); err != nil {
			return domain.Alias{}, markPendingConfirmation(wrapPersistenceError(err))
		}
		pendingConfirmationTracked = intent != nil
		remoteCtx, cancelRemote := creationIntentRemoteContext(appleCtx, intent)
		created, updated, createErr = s.createRemoteAliasWithModeContext(ctx, remoteCtx, accountID, listedSession, autoClient, channel, probe)
		cancelRemote()
		var notStarted *remoteCreationNotStartedError
		if createErr == nil || !errors.As(createErr, &notStarted) {
			remoteCreationStarted = true
		}
	}
	// A definite Account throttle can use a real Web checkpoint. Web preparation
	// happens only here, after Account has failed without returning a candidate.
	var uncertain interface{ RemoteSideEffectPossible() bool }
	if accountOnly && requestedChannel == "auto" && !probe && created.HME == "" && apple.IsRateLimited(createErr) &&
		!(errors.As(createErr, &uncertain) && uncertain.RemoteSideEffectPossible()) {
		if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, probe); isoErr != nil {
			createErr = isoErr
		} else if fallback, list, fallbackErr := s.prepareWebCreationFallback(appleCtx, account, forwardTarget, false); fallbackErr == nil {
			if updated.Account != nil {
				if err := checkpointSession(ctx, updated); err != nil {
					return domain.Alias{}, errors.Join(wrapPersistenceError(err), createErr)
				}
			}
			accountOnly = false
			record, listedSession = fallback.Record, fallback.Session
			validated, trustedDSID = listedSession, listedSession.DSID
			settings = list
			if err := checkpointSession(ctx, listedSession); err != nil {
				return domain.Alias{}, wrapPersistenceError(err)
			}
			if isoErr := s.checkScheduledSelfHealIsolation(ctx, accountID, probe); isoErr != nil {
				updated = apple.Session{}
				createErr = isoErr
			} else {
				remoteCtx, cancelRemote := creationIntentRemoteContext(appleCtx, intent)
				created, updated, createErr = s.createRemoteAliasWithModeContext(ctx, remoteCtx, accountID, listedSession, autoClient, "icloud_web", false)
				cancelRemote()
				var notStarted *remoteCreationNotStartedError
				if createErr == nil || !errors.As(createErr, &notStarted) {
					remoteCreationStarted = true
				}
			}
		}
	}
	var mappedCreateErr error
	if createErr != nil {
		if normalized, matched := classifyAutoLoginRiskError(createErr); matched {
			regionForRisk := string(listedSession.Region)
			if regionForRisk == "" {
				regionForRisk = riskRegion
			}
			s.recordAntiBanRisk(ctx, account, regionForRisk, normalized)
			riskRecorded = true
		}
		mappedCreateErr = createErr
		var localBudget *store.AppleCreationBudgetError
		if Code(createErr) == "" && !errors.As(createErr, &localBudget) {
			mappedCreateErr = mapAppleError(createErr, false)
		}
	}

	// Once reserve may have reached Apple, a valid generated HME is the durable
	// idempotency marker. Persist it before any session checkpoint, response
	// validation, or use of the caller's potentially canceled context.
	if strings.TrimSpace(created.HME) == "" {
		if remoteCreationDefinitelyFailed(createErr) {
			if releaseErr := s.releaseCreationIntent(ctx, intent); releaseErr != nil {
				return domain.Alias{}, errors.Join(markPendingConfirmation(wrapPersistenceError(releaseErr)), mappedCreateErr)
			}
			pendingConfirmationTracked = false
		}
		if mappedCreateErr != nil {
			if !errors.Is(mappedCreateErr, context.Canceled) &&
				!errors.Is(mappedCreateErr, context.DeadlineExceeded) &&
				hasAppleSessionState(updated) {
				if checkpointErr := checkpointReturnedSession(ctx, &updated, listedSession.Region); checkpointErr != nil {
					return domain.Alias{}, errors.Join(wrapPersistenceError(checkpointErr), mappedCreateErr)
				}
			}
			if errors.Is(mappedCreateErr, ErrSessionExpired) {
				mappedCreateErr = expireAutoSession(mappedCreateErr)
			}
			return domain.Alias{}, mappedCreateErr
		}
		return domain.Alias{}, wrapError(CodeUpstreamError, ErrUpstream,
			errors.New("Apple reserve response omitted the generated alias address"))
	}

	// PUT /add/complete 返回 HTTP 412 (ErrCreationNotAllowed) 且无 AnonymousID 时，
	// 远端已明确拒绝提交该候选地址，绝不落 AnonymousID=="" 的 pending 记录，
	// 立即释放 intent 并将 CodeCreationNotAllowed 直接透传给上层。
	if strings.TrimSpace(created.AnonymousID) == "" &&
		(errors.Is(createErr, apple.ErrCreationNotAllowed) || errors.Is(mappedCreateErr, ErrCreationNotAllowed)) {
		if releaseErr := s.releaseCreationIntent(ctx, intent); releaseErr != nil {
			return domain.Alias{}, errors.Join(markPendingConfirmation(wrapPersistenceError(releaseErr)), mappedCreateErr)
		}
		pendingConfirmationTracked = false
		if !errors.Is(mappedCreateErr, context.Canceled) &&
			!errors.Is(mappedCreateErr, context.DeadlineExceeded) &&
			hasAppleSessionState(updated) {
			if checkpointErr := checkpointReturnedSession(ctx, &updated, listedSession.Region); checkpointErr != nil {
				return domain.Alias{}, errors.Join(wrapPersistenceError(checkpointErr), mappedCreateErr)
			}
		}
		return domain.Alias{}, mappedCreateErr
	}

	address, addressErr := normalizeAutoAliasAddress(created.HME)
	if addressErr != nil {
		addressErr = markRemoteSideEffectPossible(addressErr)
		if mappedCreateErr != nil {
			return domain.Alias{}, errors.Join(mappedCreateErr, addressErr)
		}
		return domain.Alias{}, addressErr
	}
	if err := s.checkpointCreationIntent(ctx, intent, address, created.AnonymousID, true); err != nil {
		return domain.Alias{}, markPendingConfirmation(wrapPersistenceError(err))
	}
	label := strings.TrimSpace(created.Label)
	if label == "" {
		label = strings.TrimSpace(address)
		if at := strings.LastIndexByte(label, '@'); at >= 0 {
			label = label[:at]
		}
	}
	sessionForConfirmation := updated
	if !hasAppleSessionState(sessionForConfirmation) {
		sessionForConfirmation = listedSession
	}
	sessionRecord, sessionRecordErr := creationSessionRecord(ctx, sessionForConfirmation)
	if sessionRecordErr != nil {
		// Reserve already returned an address, so keep the last valid session and
		// publish the candidate before returning any account or crypto diagnostic.
		sessionRecord = record
	}
	reportProgress(domain.AliasCreationPhaseSavingCandidate, autoCreateSavingCandidatePercent, 0)
	persistContext, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	provisional, persistErr := publishAlias(persistContext, sessionRecord, domain.Alias{
		CreationChannel: func() string {
			if created.Origin == "APPLE_ACCOUNT" {
				return "apple_account"
			}
			return "icloud_web"
		}(),
		CreationRemoteID: created.AnonymousID,
		AccountID:        accountID,
		AccountEmail:     account.Email,
		Address:          address,
		Label:            label,
		APIKeyHash:       hash,
		APIKeyPrefix:     prefix,
		Enabled:          false,
		LastSyncStatus:   domain.SyncStatusPending,
		LastSyncError:    domain.AppleAliasConfirmationPending,
	}, apiKeyCiphertext)
	cancelPersist()
	if persistErr != nil {
		persistErr = markRemoteSideEffectPossible(wrapPersistenceError(persistErr))
		if sessionRecordErr != nil {
			persistErr = errors.Join(persistErr, wrapPersistenceError(sessionRecordErr))
		}
		if mappedCreateErr != nil {
			return domain.Alias{}, errors.Join(persistErr, mappedCreateErr)
		}
		return domain.Alias{}, persistErr
	}
	pendingConfirmationTracked = true
	if sessionRecordErr != nil {
		sessionPersistenceErr := sessionRecordErr
		if Code(sessionPersistenceErr) == "" {
			sessionPersistenceErr = wrapPersistenceError(sessionPersistenceErr)
		}
		if mappedCreateErr != nil &&
			!errors.Is(mappedCreateErr, context.Canceled) &&
			!errors.Is(mappedCreateErr, context.DeadlineExceeded) {
			return domain.Alias{}, errors.Join(sessionPersistenceErr, mappedCreateErr)
		}
		return domain.Alias{}, sessionPersistenceErr
	}
	if provisional.Enabled {
		return provisional, nil
	}
	if recovery.missing || provisional.LastSyncError != domain.AppleAliasConfirmationPending {
		return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
	}
	if mappedCreateErr != nil && (errors.Is(mappedCreateErr, context.Canceled) ||
		errors.Is(mappedCreateErr, context.DeadlineExceeded)) {
		return domain.Alias{}, mappedCreateErr
	}
	if mappedCreateErr != nil && errors.Is(mappedCreateErr, ErrSessionExpired) {
		return domain.Alias{}, expireAutoSession(mappedCreateErr)
	}
	if mappedCreateErr == nil && created.Origin == "APPLE_ACCOUNT" && created.ForwardToEmail == "" {
		created, sessionForConfirmation, mappedCreateErr = confirmAccountDetail(created, sessionForConfirmation)
	}

	// A complete, internally consistent reserve response can publish the staged
	// alias immediately. Use a detached short context because the remote side
	// effect and its durable marker already exist even if the request timed out.
	if mappedCreateErr == nil && strings.TrimSpace(created.ForwardToEmail) != "" {
		if !created.IsActive {
			reportProgress(domain.AliasCreationPhaseConfirming, autoCreateConfirmingPercent, 1)
			return domain.Alias{}, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				errors.New("Apple returned an inactive reserved alias"),
			)
		}
		if !sameEmail(created.ForwardToEmail, forwardTarget) {
			reportProgress(domain.AliasCreationPhaseConfirming, autoCreateConfirmingPercent, 1)
			return domain.Alias{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		confirmContext, cancelConfirm := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		saved, confirmErr := confirmPendingAlias(confirmContext, provisional, created, sessionForConfirmation, 1)
		cancelConfirm()
		return saved, confirmErr
	}

	// Minimal or ambiguous reserve results are reconciled only through bounded,
	// read-only directory requests. The pending row prevents every later plan
	// from issuing another reserve while Apple directory visibility catches up.
	confirmationSession := sessionForConfirmation
	confirmationCause := mappedCreateErr
	for attemptIndex := 0; ; attemptIndex++ {
		attempt := attemptIndex + 1
		reportProgress(domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, attempt)
		confirmed, returnedSession, listErr := listAliases(appleCtx, confirmationSession)
		var confirmationErr error
		requiresAccountAction := false
		if listErr != nil {
			confirmationErr = mapAppleError(listErr, false)
			if apple.IsRateLimited(listErr) {
				// The shared directory is required by both channels. Its throttle
				// takes precedence over an earlier channel-scoped detail failure.
				return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, confirmationErr)
			}
			if errors.Is(confirmationErr, ErrSessionExpired) {
				expiredErr := expireAutoSession(confirmationErr)
				if confirmationCause != nil {
					return domain.Alias{}, errors.Join(expiredErr, confirmationCause)
				}
				return domain.Alias{}, expiredErr
			}
			if errors.Is(confirmationErr, context.Canceled) ||
				errors.Is(confirmationErr, context.DeadlineExceeded) {
				return domain.Alias{}, confirmationErr
			}
			// These responses require an account/session action and will not be
			// fixed by waiting for directory propagation. Preserve their stable
			// Apple diagnostic code instead of relabeling them as pending.
			if errors.Is(confirmationErr, ErrAccountActionRequired) ||
				errors.Is(confirmationErr, ErrAccountMismatch) ||
				errors.Is(confirmationErr, ErrCredentialsInvalid) ||
				errors.Is(confirmationErr, ErrLoginRequired) {
				requiresAccountAction = true
			}
		}
		if hasAppleSessionState(returnedSession) {
			if err := checkpointReturnedSession(ctx, &returnedSession, confirmationSession.Region); err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					return domain.Alias{}, errors.Join(
						wrapPersistenceError(err),
						confirmationErr,
						confirmationCause,
					)
				}
				return domain.Alias{}, err
			}
			confirmationSession = returnedSession
		}
		if requiresAccountAction {
			return domain.Alias{}, errors.Join(confirmationErr, confirmationCause)
		}

		if listErr == nil {
			confirmedAlias, found := findAppleAlias(confirmed.Aliases, address)
			if found {
				saved, confirmErr := confirmPendingAlias(ctx, provisional, confirmedAlias, confirmationSession, attempt)
				if confirmErr != nil && confirmationCause != nil &&
					!errors.Is(confirmErr, context.Canceled) &&
					!errors.Is(confirmErr, context.DeadlineExceeded) {
					return domain.Alias{}, errors.Join(confirmErr, confirmationCause)
				}
				return saved, confirmErr
			}
			confirmationErr = wrapError(CodeUpstreamError, ErrUpstream,
				errors.New("Apple list omitted the newly reserved alias"))
		}

		// Keep the latest read-only confirmation failure first so errors.As
		// exposes its HTTP operation/status; the reserve cause remains useful
		// context for diagnosing the original ambiguous side effect.
		combinedErr := errors.Join(confirmationErr, confirmationCause)
		if !shouldRetryAutoCreateConfirmation(confirmationErr) ||
			attemptIndex >= len(s.autoCreateConfirmationDelays) {
			if errors.Is(confirmationCause, ErrCreationNotAllowed) || errors.Is(confirmationCause, apple.ErrCreationNotAllowed) {
				return domain.Alias{}, confirmationCause
			}
			return domain.Alias{}, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				combinedErr,
			)
		}
		if err := waitForAutoCreateConfirmation(ctx, s.autoCreateConfirmationDelays[attemptIndex]); err != nil {
			return domain.Alias{}, err
		}
	}
}

const stalePendingAliasConfirmationAge = 30 * time.Minute

func findAppleAlias(aliases []apple.Alias, address string) (apple.Alias, bool) {
	wanted := domain.NormalizeEmail(address)
	for _, alias := range aliases {
		if domain.NormalizeEmail(alias.HME) == wanted {
			return alias, true
		}
	}
	return apple.Alias{}, false
}

func normalizeAutoAliasAddress(value string) (string, error) {
	address := domain.NormalizeEmail(value)
	parsed, err := mail.ParseAddress(address)
	if address == "" || err != nil || parsed.Name != "" || domain.NormalizeEmail(parsed.Address) != address {
		return "", wrapError(CodeUpstreamError, ErrUpstream,
			errors.New("Apple returned an invalid alias address"))
	}
	return address, nil
}

func (s *Service) autoCreateSessionRecord(
	ctx context.Context,
	accountID int64,
	expectedAppleID string,
	expectedDSID string,
	fallbackRegion apple.Region,
	session apple.Session,
) (domain.AppleWebSession, error) {
	if strings.TrimSpace(session.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(session.AppleID), strings.TrimSpace(expectedAppleID)) {
		return domain.AppleWebSession{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if err := validateSessionDSID(expectedDSID, session); err != nil {
		return domain.AppleWebSession{}, err
	}
	normalizeSession(&session, expectedAppleID, fallbackRegion, s.now())
	region, err := normalizeRegion(session.Region)
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	session.Region = region
	payload, err := json.Marshal(session)
	if err != nil {
		return domain.AppleWebSession{}, wrapCryptoError(fmt.Errorf("encode rotated Apple session: %w", err))
	}
	ciphertext, err := s.encryptAppleSessionPayload(ctx, accountID, LocalCodePurposeICloudWeb, string(payload))
	if err != nil {
		return domain.AppleWebSession{}, wrapCryptoError(fmt.Errorf("encrypt rotated Apple session: %w", err))
	}
	validatedAt := session.ValidatedAt
	if validatedAt.IsZero() {
		validatedAt = s.now().UTC()
	}
	return withSessionRefreshProjection(domain.AppleWebSession{
		AccountID:       accountID,
		Ciphertext:      ciphertext,
		AppleID:         strings.TrimSpace(session.AppleID),
		Region:          publicRegion(string(session.Region)),
		Authenticated:   true,
		LastValidatedAt: &validatedAt,
	}, session), nil
}

func shouldRetryAutoCreateConfirmation(err error) bool {
	if err == nil {
		return false
	}
	// errors.As returns the first matching branch of errors.Join. A failed
	// reserve/read pair can contain a non-retryable Apple error followed by a
	// retryable directory error, so inspect every branch before deciding.
	foundApple := false
	retryableApple := false
	var visit func(error)
	visit = func(current error) {
		if current == nil || retryableApple {
			return
		}
		if upstream, ok := current.(*apple.Error); ok {
			if upstream == nil {
				return
			}
			foundApple = true
			if upstream.Retryable {
				retryableApple = true
			}
			// Continue into the wrapped cause only when the typed error itself
			// was not retryable; a nested Apple error may carry the decision.
			if !upstream.Retryable {
				visit(upstream.Err)
				if upstream.Err == nil {
					visit(upstream.Kind)
				}
			}
			return
		}
		switch unwrapped := current.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range unwrapped.Unwrap() {
				visit(child)
				if retryableApple {
					return
				}
			}
		case interface{ Unwrap() error }:
			visit(unwrapped.Unwrap())
		}
	}
	visit(err)
	if retryableApple {
		return true
	}
	// A mapped non-Apple upstream marker has no typed retry metadata. Preserve
	// the historical retry behavior for that case, but do not let it override
	// an explicitly non-retryable typed Apple response.
	return !foundApple && (errors.Is(err, ErrUpstream) || errors.Is(err, ErrRateLimited))
}

func waitForAutoCreateConfirmation(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func hasAppleSessionState(session apple.Session) bool {
	return strings.TrimSpace(session.AppleID) != "" ||
		strings.TrimSpace(session.DSID) != "" ||
		strings.TrimSpace(session.PremiumMailSettingsURL) != "" ||
		strings.TrimSpace(session.SessionToken) != "" ||
		len(session.Cookies) > 0
}

// CreateAlias is a convenience alias for callers that treat one background
// slot as a normal single-alias operation.
func (s *Service) CreateAlias(ctx context.Context, accountID int64) (domain.Alias, error) {
	return s.CreateAutoAlias(ctx, accountID)
}

func (s *Service) persistSession(ctx context.Context, accountID int64, expected accountIdentity, session apple.Session) (domain.AppleWebSession, error) {
	var saved domain.AppleWebSession
	err := s.locker.WithAccountLock(ctx, accountID, func() error {
		current, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !sameIdentity(identityOf(current), expected) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		saved, err = s.saveSession(ctx, accountID, session)
		if errors.Is(err, store.ErrICloudMailboxRequired) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, err)
		}
		return err
	})
	return saved, err
}

// Keep only the successfully validated checkpoint, not the directory failure's
// headers. A directory authorization failure is independent of account login.
func (s *Service) preserveValidatedDirectorySession(ctx context.Context, account domain.Account, record domain.AppleWebSession, previous, validated apple.Session, accountLocked bool) error {
	if !sameEmail(validated.AppleID, record.AppleID) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if err := validateSessionDSID(previous.DSID, validated); err != nil {
		return err
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	if accountLocked {
		_, err := s.saveSession(persistCtx, account.ID, validated)
		return err
	}
	_, err := s.persistSession(persistCtx, account.ID, identityOf(account), validated)
	return err
}

func (s *Service) removeSessionForIdentity(ctx context.Context, accountID int64, expected accountIdentity) error {
	return s.locker.WithAccountLock(ctx, accountID, func() error {
		current, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !sameIdentity(identityOf(current), expected) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		err = s.expireWebSessionPreservingTrust(ctx, accountID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	})
}

func (s *Service) saveSession(ctx context.Context, accountID int64, session apple.Session) (domain.AppleWebSession, error) {
	payload, err := json.Marshal(session)
	if err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("encode Apple session: %w", err)
	}
	ciphertext, err := s.encryptAppleSessionPayload(ctx, accountID, LocalCodePurposeICloudWeb, string(payload))
	if err != nil {
		return domain.AppleWebSession{}, fmt.Errorf("encrypt Apple session: %w", err)
	}
	validatedAt := session.ValidatedAt
	if validatedAt.IsZero() {
		validatedAt = s.now().UTC()
	}
	saved, err := s.repo.UpsertAppleWebSession(ctx, withSessionRefreshProjection(domain.AppleWebSession{
		AccountID:       accountID,
		Ciphertext:      ciphertext,
		AppleID:         strings.TrimSpace(session.AppleID),
		Region:          publicRegion(string(session.Region)),
		Authenticated:   true,
		LastValidatedAt: &validatedAt,
	}, session))
	if errors.Is(err, store.ErrICloudMailboxRequired) {
		return domain.AppleWebSession{}, wrapError(CodeAccountChanged, ErrAccountChanged, err)
	}
	if err == nil {
		if HMEWebReady(saved, session, s.now()) {
			s.markWebCapabilityReady(ctx, accountID, LocalCodePurposeICloudWeb, validatedAt)
		}
		s.syncAuthoritativeAutoLoginRegion(ctx, accountID, saved.Region)
		s.NotifyAutomaticLogin(accountID)
	}
	return saved, err
}

func (s *Service) syncAuthoritativeAutoLoginRegion(ctx context.Context, accountID int64, region string) {
	norm := domain.NormalizeAuthoritativeRegion(region)
	if accountID <= 0 || norm == "" {
		return
	}
	if syncer, ok := s.repo.(interface {
		SyncAccountAutoLoginRegion(context.Context, int64, string) error
	}); ok {
		_ = syncer.SyncAccountAutoLoginRegion(ctx, accountID, norm)
	}
}

func (s *Service) loadSession(ctx context.Context, accountID int64) (domain.AppleWebSession, apple.Session, error) {
	record, err := s.repo.GetAppleWebSession(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.AppleWebSession{}, apple.Session{}, wrapError(CodeLoginRequired, ErrLoginRequired, err)
	}
	if err != nil {
		return domain.AppleWebSession{}, apple.Session{}, err
	}
	if !record.Authenticated {
		return record, apple.Session{}, wrapError(CodeLoginRequired, ErrLoginRequired, nil)
	}
	session, err := s.decryptSessionForChannel(ctx, record, LocalCodePurposeICloudWeb)
	if err != nil {
		return record, apple.Session{}, wrapError(CodeSessionExpired, ErrSessionExpired, err)
	}
	managed, managedErr := s.readAccountManagementSession(ctx, accountID)
	if managedErr != nil && !errors.Is(managedErr, store.ErrNotFound) && Code(managedErr) != CodeAccountSessionExpired {
		return record, apple.Session{}, managedErr
	}
	if managedErr == nil && sameEmail(managed.AppleID, session.AppleID) {
		session.Account = managed
	}
	return record, session, nil
}

func (s *Service) decryptSessionForChannel(ctx context.Context, record domain.AppleWebSession, channel string) (apple.Session, error) {
	if err := ctx.Err(); err != nil {
		return apple.Session{}, err
	}
	account, err := s.repo.GetAccount(ctx, record.AccountID)
	if err != nil {
		return apple.Session{}, err
	}
	payload, err := s.decryptAppleSessionPayloadForAccount(record.AccountID, account, channel, record.Ciphertext)
	if err != nil {
		return apple.Session{}, &sessionContentError{fmt.Errorf("decrypt Apple session: %w", err)}
	}
	var session apple.Session
	if err := json.Unmarshal([]byte(payload), &session); err != nil {
		return apple.Session{}, &sessionContentError{fmt.Errorf("decode Apple session: %w", err)}
	}
	if err := ctx.Err(); err != nil {
		return apple.Session{}, err
	}
	if !sameEmail(session.AppleID, account.LoginID()) ||
		session.Account != nil && !sameEmail(session.Account.AppleID, account.LoginID()) {
		return apple.Session{}, &sessionContentError{wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)}
	}
	region, err := normalizeRegion(session.Region)
	recordRegion, recordRegionErr := normalizeRegion(apple.Region(record.Region))
	if err != nil || recordRegionErr != nil ||
		!strings.EqualFold(strings.TrimSpace(record.AppleID), strings.TrimSpace(session.AppleID)) ||
		recordRegion != region {
		return apple.Session{}, &sessionContentError{errors.New("stored Apple session metadata mismatch")}
	}
	session.Region = region
	return session, nil
}

func (s *Service) previousSession(ctx context.Context, accountID int64, appleID string, region apple.Region) *apple.Session {
	record, err := s.repo.GetAppleWebSession(ctx, accountID)
	if err == nil && strings.EqualFold(strings.TrimSpace(record.AppleID), appleID) {
		session, decErr := s.decryptSessionForChannel(ctx, record, LocalCodePurposeICloudWeb)
		if decErr == nil {
			if session.Region == "" && strings.TrimSpace(record.Region) != "" {
				if storedRegion, regionErr := normalizeRegion(apple.Region(record.Region)); regionErr == nil {
					session.Region = storedRegion
				}
			}
			if strings.TrimSpace(session.TrustToken) == "" {
				if trust, country, fallbackRegion := s.fallbackSignInTrustToken(ctx, accountID, appleID); trust != "" {
					session.TrustToken = trust
					if session.CountryCode == "" {
						session.CountryCode = country
					}
					if session.Region == "" {
						session.Region = fallbackRegion
					}
				}
			}
			if setupRegion, ok := apple.SetupServiceRegion(session.SetupServiceURL); ok {
				session.Region = setupRegion
			} else if session.Region == "" {
				if actual, known := apple.RegionForCountry(session.CountryCode); known {
					session.Region = actual
				}
			}
			return &session
		}
	}
	if trust, country, fallbackRegion := s.fallbackSignInTrustToken(ctx, accountID, appleID); trust != "" {
		effectiveRegion := region
		if effectiveRegion == "" {
			effectiveRegion = fallbackRegion
		}
		if effectiveRegion == "" {
			if actual, known := apple.RegionForCountry(country); known {
				effectiveRegion = actual
			}
		}
		return &apple.Session{
			AppleID:     appleID,
			Region:      effectiveRegion,
			CountryCode: country,
			TrustToken:  trust,
		}
	}
	return nil
}

func (s *Service) expireSession(ctx context.Context, accountID int64) {
	_ = s.locker.WithAccountLock(ctx, accountID, func() error {
		err := s.expireWebSessionPreservingTrust(ctx, accountID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	})
}

func filterAliases(result apple.ListResult, accountEmail string) ([]apple.Alias, int, error) {
	accountEmail = domain.NormalizeEmail(accountEmail)
	belongs := sameEmail(result.SelectedForwardTo, accountEmail)
	for _, address := range result.ForwardToEmails {
		belongs = belongs || sameEmail(address, accountEmail)
	}
	aliases, err := normalizeDirectoryAliases(result.Aliases)
	if err != nil {
		return nil, 0, err
	}
	filtered := make([]apple.Alias, 0, len(aliases))
	inactive := 0
	for _, remote := range aliases {
		if sameEmail(remote.ForwardToEmail, accountEmail) {
			belongs = true
			filtered = append(filtered, remote)
			if !remote.IsActive {
				inactive++
			}
		}
	}
	if !belongs {
		return nil, 0, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	return filtered, inactive, nil
}

func normalizeDirectoryAliases(aliases []apple.Alias) ([]apple.Alias, error) {
	seenAddresses := make(map[string]struct{}, len(aliases))
	seenRemoteIDs := make(map[string]struct{}, len(aliases))
	normalized := make([]apple.Alias, 0, len(aliases))
	for index, remote := range aliases {
		address := domain.NormalizeEmail(remote.HME)
		parsed, err := mail.ParseAddress(address)
		if address == "" || err != nil || domain.NormalizeEmail(parsed.Address) != address {
			return nil, wrapError(CodeUpstreamError, ErrUpstream,
				fmt.Errorf("Apple alias %d has invalid address", index))
		}
		if _, exists := seenAddresses[address]; exists {
			return nil, wrapError(CodeUpstreamError, ErrUpstream,
				fmt.Errorf("Apple directory contains duplicate address"))
		}
		seenAddresses[address] = struct{}{}
		remoteID := strings.TrimSpace(remote.AnonymousID)
		if remoteID != "" {
			if _, exists := seenRemoteIDs[remoteID]; exists {
				return nil, wrapError(CodeUpstreamError, ErrUpstream,
					fmt.Errorf("Apple directory contains duplicate remote ID"))
			}
			seenRemoteIDs[remoteID] = struct{}{}
		}
		remote.HME = address
		normalized = append(normalized, remote)
	}
	return normalized, nil
}

// validateAutoCreateForwardingTarget requires Apple's explicit default because
// reserve does not accept a per-request forwarding target. Candidate and
// alias-level addresses cannot safely replace selectedForwardTo.
func validateAutoCreateForwardingTarget(result apple.ListResult, accountEmail string) error {
	selected := domain.NormalizeEmail(result.SelectedForwardTo)
	if selected == "" {
		return wrapError(CodeForwardingTargetMissing, ErrForwardingTargetMissing, nil)
	}
	if !sameEmail(selected, accountEmail) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	return nil
}

func containsForwardingCandidate(candidates []string, accountEmail string) bool {
	for _, candidate := range candidates {
		if sameEmail(candidate, accountEmail) {
			return true
		}
	}
	return false
}

func validateSessionDSID(expected string, returned apple.Session) error {
	expected = strings.TrimSpace(expected)
	actual := strings.TrimSpace(returned.DSID)
	if expected == "" || actual == "" {
		return wrapError(CodeSessionExpired, ErrSessionExpired, nil)
	}
	if expected != actual {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	return nil
}

func normalizeRegion(region apple.Region) (apple.Region, error) {
	switch strings.ToLower(strings.TrimSpace(string(region))) {
	case "", RegionGlobal:
		return apple.RegionGlobal, nil
	case RegionChina, "china":
		return apple.RegionChina, nil
	default:
		return "", errors.New("unknown Apple service region")
	}
}

func normalizeSession(session *apple.Session, appleID string, region apple.Region, now time.Time) {
	if strings.TrimSpace(session.AppleID) == "" {
		session.AppleID = strings.TrimSpace(appleID)
	}
	if session.Region == "" {
		session.Region = region
	}
	if session.ValidatedAt.IsZero() {
		session.ValidatedAt = now.UTC()
	}
}

func publicRegion(region string) string {
	if strings.EqualFold(strings.TrimSpace(region), string(apple.RegionChina)) ||
		strings.EqualFold(strings.TrimSpace(region), "china") {
		return RegionChina
	}
	return RegionGlobal
}

func sameEmail(left, right string) bool {
	left = domain.NormalizeEmail(left)
	right = domain.NormalizeEmail(right)
	return left != "" && left == right
}

func identityOf(account domain.Account) accountIdentity {
	return accountIdentity{
		email:        domain.NormalizeEmail(account.Email),
		loginID:      account.LoginID(),
		imapUsername: strings.TrimSpace(account.IMAPUsername),
		mailboxType:  domain.NormalizeMailboxType(account.MailboxType),
	}
}

func sameIdentity(left, right accountIdentity) bool {
	return left.mailboxType == domain.MailboxTypeICloud &&
		right.mailboxType == domain.MailboxTypeICloud &&
		left.email != "" && left.email == right.email && left.loginID == right.loginID && left.imapUsername == right.imapUsername
}

func sessionInfoFromSession(session apple.Session, status string, authenticatedAt, expiresAt *time.Time) SessionInfo {
	return SessionInfo{
		Status:          status,
		AppleID:         strings.TrimSpace(session.AppleID),
		Region:          publicRegion(string(session.Region)),
		AuthenticatedAt: cloneTime(authenticatedAt),
		ExpiresAt:       cloneTime(expiresAt),
	}
}

func sessionInfoFromRecord(record domain.AppleWebSession, session apple.Session, status string) SessionInfo {
	authenticatedAt := record.CreatedAt
	if !session.AuthenticatedAt.IsZero() {
		authenticatedAt = session.AuthenticatedAt
	}
	var expiresAt *time.Time
	for _, cookie := range session.Cookies {
		if !strings.EqualFold(cookie.Name, "X-APPLE-WEBAUTH-TOKEN") || cookie.Expires.IsZero() {
			continue
		}
		expires := cookie.Expires.UTC()
		if expiresAt == nil || expires.Before(*expiresAt) {
			expiresAt = &expires
		}
	}
	return sessionInfoFromSession(session, status, &authenticatedAt, expiresAt)
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	cloned := value.UTC()
	return &cloned
}

func (s *Service) newChallenge(ownerAdminID int64, account domain.Account, appleID string, region apple.Region, session apple.Session) (challenge, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return challenge{}, err
	}
	flow := challenge{
		id:           base64.RawURLEncoding.EncodeToString(bytes),
		ownerAdminID: ownerAdminID,
		accountID:    account.ID,
		identity:     identityOf(account),
		proxy:        cloneAccountProxy(account.Proxy),
		appleID:      appleID,
		region:       region,
		session:      session,
		expiresAt:    s.now().UTC().Add(s.challengeTTL),
	}
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	s.cleanupChallengesLocked()
	if existing := s.accountFlows[account.ID]; existing != "" {
		delete(s.challenges, existing)
	}
	s.challenges[flow.id] = flow
	s.accountFlows[account.ID] = flow.id
	return flow, nil
}

func (s *Service) readChallenge(id string, ownerAdminID, accountID int64) (challenge, bool) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	s.cleanupChallengesLocked()
	flow, ok := s.challenges[id]
	if !ok || flow.ownerAdminID != ownerAdminID || flow.accountID != accountID ||
		flow.attempts >= s.maxAttempts {
		return challenge{}, false
	}
	return flow, true
}

func (s *Service) recordFailedAttempt(flow challenge, session apple.Session) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	current, ok := s.challenges[flow.id]
	if !ok || current.ownerAdminID != flow.ownerAdminID || current.accountID != flow.accountID {
		return
	}
	current.attempts++
	if current.attempts >= s.maxAttempts {
		delete(s.challenges, current.id)
		if s.accountFlows[current.accountID] == current.id {
			delete(s.accountFlows, current.accountID)
		}
		return
	}
	current.session = session
	s.challenges[current.id] = current
}

func (s *Service) deleteChallenge(id string) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	flow, ok := s.challenges[id]
	if !ok {
		return
	}
	delete(s.challenges, id)
	if s.accountFlows[flow.accountID] == id {
		delete(s.accountFlows, flow.accountID)
	}
}

func (s *Service) deleteAccountChallenge(accountID int64) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if id := s.accountFlows[accountID]; id != "" {
		delete(s.challenges, id)
		delete(s.accountFlows, accountID)
	}
}

func (s *Service) cleanupChallengesLocked() {
	now := s.now()
	for id, flow := range s.challenges {
		if now.Before(flow.expiresAt) {
			continue
		}
		delete(s.challenges, id)
		if s.accountFlows[flow.accountID] == id {
			delete(s.accountFlows, flow.accountID)
		}
	}
}

func (s *Service) acquireOperation(ctx context.Context, accountID int64) (func(), error) {
	s.operationMu.Lock()
	lock := s.operationLock[accountID]
	if lock == nil {
		lock = &operationLock{token: make(chan struct{}, 1)}
		s.operationLock[accountID] = lock
	}
	lock.refs++
	s.operationMu.Unlock()
	select {
	case lock.token <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-lock.token
				s.operationMu.Lock()
				lock.refs--
				if lock.refs == 0 && s.operationLock[accountID] == lock {
					delete(s.operationLock, accountID)
				}
				s.operationMu.Unlock()
			})
		}, nil
	case <-ctx.Done():
		s.operationMu.Lock()
		lock.refs--
		if lock.refs == 0 && s.operationLock[accountID] == lock {
			delete(s.operationLock, accountID)
		}
		s.operationMu.Unlock()
		return nil, ctx.Err()
	}
}
