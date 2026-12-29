package hmesync

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	5 * time.Second,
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

func (s *Service) isAccountPermanentlyLocked(ctx context.Context, id int64) bool {
	reader, ok := s.antiBan().(interface {
		AccountRiskState(context.Context, int64) (domain.AccountRiskState, error)
	})
	if !ok {
		return false
	}
	state, err := reader.AccountRiskState(ctx, id)
	return err == nil && state.State == domain.RiskStateFrozenLocked
}

func (s *Service) reportAccountLock(ctx context.Context, id int64, err error) {
	if err == nil || s.antiBan() == nil {
		return
	}
	risk, ok := classifyAutoLoginRiskError(err)
	if !ok || !errors.Is(risk, applenative.ErrAccountLocked) {
		return
	}
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if s.isAccountPermanentlyLocked(reportCtx, id) {
		return
	}
	account, getErr := s.repo.GetAccount(reportCtx, id)
	if getErr != nil {
		account = domain.Account{ID: id}
	}
	s.recordAntiBanRisk(reportCtx, account, "", risk)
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
	if !netproxy.ManualEgress(ctx) {
		if egressGuard, ok := guard.(interface{ IsAccountEgressOpen(domain.Account) bool }); ok && egressGuard.IsAccountEgressOpen(account) {
			return wrapError(CodeEgressCircuitOpen, ErrEgressCircuitOpen, nil)
		}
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

type unknownAuthRejectKey struct {
	accountID int64
	channel   string
}

type unknownAuthRejectStreak struct {
	revision int64
	count    int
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
	manualAutoLoginPriority      map[keepAliveRecoveryKey]time.Time
	manualAutoLoginWake          map[int64]*bgAutoLoginWake
	unknownAuthRejectMu          sync.Mutex
	unknownAuthRejections        map[unknownAuthRejectKey]unknownAuthRejectStreak
	antiBanMu                    sync.RWMutex
	antiBanGuard                 AntiBanGuard
	explicitManageDemandMu       sync.Mutex
	explicitManageDemandUntil    map[int64]time.Time
}

type keepAliveRecoveryKey struct {
	accountID int64
	channel   string
}

type bgAutoLoginWake struct {
	ch   chan struct{}
	refs int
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
	if service.autoLoginCodeFetcher == nil {
		service.autoLoginCodeFetcher = autologincode.NewClient()
	}
	service.bootAt = service.now().UTC()
	return service, nil
}

// WithAutomaticLoginCodeFetcher overrides the shared external login-code HTTP
// client used during automatic login attempts.
func WithAutomaticLoginCodeFetcher(fetcher AutomaticLoginCodeFetcher) Option {
	return func(service *Service) {
		if service != nil && fetcher != nil {
			service.autoLoginCodeFetcher = fetcher
		}
	}
}

// Close releases pooled idle HTTP transports owned by the HME sync service.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if closer, ok := s.autoLoginCodeFetcher.(interface{ Close() }); ok {
		closer.Close()
	}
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

const (
	maxBgAutoLoginRouteCooldowns = 1024
	manualAutoLoginPriorityTTL   = 3 * time.Minute
)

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

func (s *Service) pruneManualAutoLoginPriorityLocked(now time.Time) {
	for k, until := range s.manualAutoLoginPriority {
		if !until.After(now) {
			delete(s.manualAutoLoginPriority, k)
		}
	}
}

func (s *Service) markManualAutoLoginPriority(accountID int64, channels []string) {
	if s == nil || accountID <= 0 || len(channels) == 0 {
		return
	}
	now := s.currentTime()
	until := now.Add(manualAutoLoginPriorityTTL)
	s.bgAutoLoginGateMu.Lock()
	defer s.bgAutoLoginGateMu.Unlock()
	if s.manualAutoLoginPriority == nil {
		s.manualAutoLoginPriority = make(map[keepAliveRecoveryKey]time.Time)
	}
	s.pruneManualAutoLoginPriorityLocked(now)
	added := false
	for _, ch := range channels {
		ch = strings.TrimSpace(ch)
		if ch == "" {
			continue
		}
		key := keepAliveRecoveryKey{accountID: accountID, channel: ch}
		if existing, ok := s.manualAutoLoginPriority[key]; ok {
			if until.After(existing) {
				s.manualAutoLoginPriority[key] = until
			}
			added = true
			continue
		}
		for len(s.manualAutoLoginPriority) >= maxBgAutoLoginRouteCooldowns {
			var (
				evictKey   keepAliveRecoveryKey
				evictUntil time.Time
				hasEvict   bool
			)
			for k, u := range s.manualAutoLoginPriority {
				if !hasEvict || u.Before(evictUntil) || (u.Equal(evictUntil) && (k.accountID < evictKey.accountID || (k.accountID == evictKey.accountID && k.channel < evictKey.channel))) {
					evictKey = k
					evictUntil = u
					hasEvict = true
				}
			}
			if !hasEvict {
				break
			}
			delete(s.manualAutoLoginPriority, evictKey)
		}
		s.manualAutoLoginPriority[key] = until
		added = true
	}
	if added {
		if wake := s.manualAutoLoginWake[accountID]; wake != nil {
			close(wake.ch)
			delete(s.manualAutoLoginWake, accountID)
		}
	}
}

func (s *Service) consumeManualAutoLoginPriorityLocked(accountID int64, channel string, now time.Time) bool {
	if accountID <= 0 || strings.TrimSpace(channel) == "" || len(s.manualAutoLoginPriority) == 0 {
		return false
	}
	s.pruneManualAutoLoginPriorityLocked(now)
	key := keepAliveRecoveryKey{accountID: accountID, channel: strings.TrimSpace(channel)}
	if until, ok := s.manualAutoLoginPriority[key]; ok && until.After(now) {
		delete(s.manualAutoLoginPriority, key)
		return true
	}
	return false
}

func (s *Service) consumeManualAutoLoginPriority(accountID int64, channel string) bool {
	if s == nil || accountID <= 0 || strings.TrimSpace(channel) == "" {
		return false
	}
	now := s.currentTime()
	s.bgAutoLoginGateMu.Lock()
	defer s.bgAutoLoginGateMu.Unlock()
	return s.consumeManualAutoLoginPriorityLocked(accountID, channel, now)
}

func (s *Service) hasOtherManualAutoLoginPriorityLocked(accountID int64, channel string, now time.Time) bool {
	if accountID <= 0 || len(s.manualAutoLoginPriority) == 0 {
		return false
	}
	s.pruneManualAutoLoginPriorityLocked(now)
	channel = strings.TrimSpace(channel)
	for k, until := range s.manualAutoLoginPriority {
		if k.accountID == accountID && k.channel != channel && until.After(now) {
			return true
		}
	}
	return false
}

func (s *Service) orderedAutomaticLoginChannels(accountID int64) []string {
	defaultOrder := []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb}
	if s == nil || accountID <= 0 {
		return defaultOrder
	}
	now := s.currentTime()
	s.bgAutoLoginGateMu.Lock()
	defer s.bgAutoLoginGateMu.Unlock()
	s.pruneManualAutoLoginPriorityLocked(now)
	webUntil := s.manualAutoLoginPriority[keepAliveRecoveryKey{accountID: accountID, channel: domain.AutoLoginChannelICloudWeb}]
	accUntil := s.manualAutoLoginPriority[keepAliveRecoveryKey{accountID: accountID, channel: domain.AutoLoginChannelAppleAccount}]
	if webUntil.After(now) && !accUntil.After(now) {
		return []string{domain.AutoLoginChannelICloudWeb, domain.AutoLoginChannelAppleAccount}
	}
	return defaultOrder
}

var errBackgroundAutoLoginYielded = errors.New("background auto-login yielded to manual priority channel")

func (s *Service) waitBackgroundSleep(ctx context.Context, d time.Duration) error {
	_, err := s.waitBackgroundSleepOrWake(ctx, d, nil)
	return err
}

func (s *Service) waitBackgroundSleepOrWake(ctx context.Context, d time.Duration, wake <-chan struct{}) (bool, error) {
	if d <= 0 {
		return false, nil
	}
	if wake != nil {
		select {
		case <-wake:
			return true, nil
		default:
		}
	}
	if s.autoLoginWait != nil {
		if err := s.autoLoginWait(ctx, d); err != nil {
			return false, err
		}
		if wake != nil {
			select {
			case <-wake:
				return true, nil
			default:
			}
		}
		return false, nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-wake:
		return true, nil
	case <-timer.C:
		return false, nil
	}
}

func (s *Service) acquireBackgroundAutoLoginPermit(ctx context.Context, routeKey string) (func(), error) {
	release, _, err := s.acquireBackgroundAutoLoginPermitForChannel(ctx, 0, "", routeKey)
	return release, err
}

func (s *Service) acquireBackgroundAutoLoginPermitForChannel(ctx context.Context, accountID int64, channel, routeKey string) (func(), bool, error) {
	routeKey = normalizeBgAutoLoginRouteKey(routeKey)
	s.bgAutoLoginGateMu.Lock()
	if s.bgAutoLoginSem == nil {
		s.bgAutoLoginSem = make(chan struct{}, 1)
	}
	sem := s.bgAutoLoginSem
	s.bgAutoLoginGateMu.Unlock()

	var wakeEntry *bgAutoLoginWake
	releaseWakeLocked := func() {
		if wakeEntry == nil {
			return
		}
		wakeEntry.refs--
		if wakeEntry.refs == 0 && s.manualAutoLoginWake[accountID] == wakeEntry {
			delete(s.manualAutoLoginWake, accountID)
		}
		wakeEntry = nil
	}
	defer func() {
		s.bgAutoLoginGateMu.Lock()
		releaseWakeLocked()
		s.bgAutoLoginGateMu.Unlock()
	}()

	checkPriorityAndWake := func(now time.Time) (promoted bool, yielded bool, wakeCh <-chan struct{}, wait time.Duration) {
		s.bgAutoLoginGateMu.Lock()
		defer s.bgAutoLoginGateMu.Unlock()
		if s.consumeManualAutoLoginPriorityLocked(accountID, channel, now) {
			releaseWakeLocked()
			return true, false, nil, 0
		}
		if s.hasOtherManualAutoLoginPriorityLocked(accountID, channel, now) {
			releaseWakeLocked()
			return false, true, nil, 0
		}
		if accountID > 0 {
			if wakeEntry != nil && s.manualAutoLoginWake[accountID] != wakeEntry {
				wakeEntry.refs--
				wakeEntry = nil
			}
			if wakeEntry == nil {
				if s.manualAutoLoginWake == nil {
					s.manualAutoLoginWake = make(map[int64]*bgAutoLoginWake)
				}
				entry := s.manualAutoLoginWake[accountID]
				if entry == nil {
					entry = &bgAutoLoginWake{ch: make(chan struct{})}
					s.manualAutoLoginWake[accountID] = entry
				}
				entry.refs++
				wakeEntry = entry
			}
			wakeCh = wakeEntry.ch
		}
		wait = s.backgroundAutoLoginWaitLocked(routeKey, now)
		return false, false, wakeCh, wait
	}

	for {
		var wakeCh <-chan struct{}
		// Wait for foreground auth and per-route cooldown/spacing before acquiring
		// sem so one rate-limited egress route never holds the slot while sleeping.
		for {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			now := s.currentTime()
			promoted, yielded, currentWake, wait := checkPriorityAndWake(now)
			if promoted {
				return nil, true, nil
			}
			if yielded {
				return nil, false, errBackgroundAutoLoginYielded
			}
			wakeCh = currentWake
			if s.fgAuthActive.Load() > 0 {
				if _, err := s.waitBackgroundSleepOrWake(ctx, 1500*time.Millisecond, wakeCh); err != nil {
					return nil, false, err
				}
				continue
			}
			if wait > 0 {
				if _, err := s.waitBackgroundSleepOrWake(ctx, wait, wakeCh); err != nil {
					return nil, false, err
				}
				continue
			}
			break
		}

		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		select {
		case sem <- struct{}{}:
		case <-wakeCh:
			continue
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}

		// Re-check after acquiring sem; if promoted to manual priority, yielded
		// to another manually requested channel on the same account, or if
		// foreground auth started or cooldown was recorded while waiting on sem,
		// release sem immediately before sleeping or bypassing.
		now := s.currentTime()
		promoted, yielded, currentWake, wait := checkPriorityAndWake(now)
		if promoted {
			<-sem
			return nil, true, nil
		}
		if yielded {
			<-sem
			return nil, false, errBackgroundAutoLoginYielded
		}
		wakeCh = currentWake
		if s.fgAuthActive.Load() > 0 {
			<-sem
			if _, err := s.waitBackgroundSleepOrWake(ctx, 1500*time.Millisecond, wakeCh); err != nil {
				return nil, false, err
			}
			continue
		}
		if wait > 0 {
			<-sem
			if _, err := s.waitBackgroundSleepOrWake(ctx, wait, wakeCh); err != nil {
				return nil, false, err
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
		return releaseSem, false, nil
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
	s.reportAccountLock(ctx, accountID, err)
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
	s.reportAccountLock(ctx, accountID, err)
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
	if s.isAccountPermanentlyLocked(ctx, accountID) {
		return SessionInfo{Status: "locked", Health: "locked"}, nil
	}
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

type directoryCreationIntentConfirmRepository interface {
	ConfirmHMECreationIntentFromDirectory(context.Context, domain.Account, string, string, string) (domain.Alias, error)
}

type timedOutDirectoryReconcileRepository interface {
	ReconcileTimedOutPendingAliases(context.Context, domain.Account, time.Time) (int, error)
}

// Reserve a matched address for its original credentials until the intent can be confirmed.
func (s *Service) confirmDirectoryCreationIntent(ctx context.Context, account domain.Account, directory syncDirectory, filtered []apple.Alias) (confirmed *domain.Alias, skipAddress string, err error) {
	intents, ok := s.repo.(creationIntentRepository)
	confirmation, canConfirm := s.repo.(directoryCreationIntentConfirmRepository)
	if !ok || !canConfirm {
		return nil, "", nil
	}
	intent, err := intents.GetHMECreationIntent(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	matched, status := matchCreationIntentAlias(directory.list.Aliases, &intent)
	if status != creationIntentMatchFound {
		return nil, "", nil
	}
	address := domain.NormalizeEmail(matched.HME)
	remote, present := findAppleAlias(filtered, address)
	if !present || !directoryAliasForwardMatches(directory, account.Email, remote) {
		return nil, address, nil
	}
	alias, err := confirmation.ConfirmHMECreationIntentFromDirectory(ctx, account, intent.ID, remote.HME, remote.Label)
	switch {
	case err == nil:
		return &alias, "", nil
	case errors.Is(err, store.ErrAliasOwnershipConflict):
		return nil, "", wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, err)
	case errors.Is(err, store.ErrNotFound):
		return nil, "", nil
	case errors.Is(err, store.ErrAliasConfirmationPending):
		return nil, address, nil
	default:
		return nil, address, err
	}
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
	s.reportAccountLock(ctx, accountID, err)
	return result, err
}

func (s *Service) syncAliasesOnce(ctx context.Context, accountID int64) (SyncResult, error) {
	if err := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentSync, ""); err != nil {
		return SyncResult{}, err
	}
	afterCreate := s.pendingFirstAliasForwarding(ctx, accountID)
	var firstConfirmed *domain.Alias
	// Forwarding re-enters the operation and account locks. Run it after both release.
	defer func() {
		if afterCreate != nil && firstConfirmed != nil {
			afterCreate(*firstConfirmed)
		}
	}()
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
	var confirmedAliases []domain.Alias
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
		confirmed, skipIntentAddress, intentErr := s.confirmDirectoryCreationIntent(ctx, account, directory, filtered)
		if errors.Is(intentErr, ErrAliasOwnershipConflict) {
			return intentErr
		}
		if intentErr != nil && directoryWarning == "" {
			directoryWarning = "APPLE_DIRECTORY_RECONCILIATION_PENDING"
		}
		if confirmed != nil {
			reviewedCount++
			confirmedAliases = append(confirmedAliases, *confirmed)
			if firstConfirmed == nil {
				alias := *confirmed
				firstConfirmed = &alias
			}
		}
		confirmedCount, moreConfirmed, reviewErr := s.confirmReviewedDirectoryAliases(ctx, account, directory, filtered, skipIntentAddress)
		reviewedCount += confirmedCount
		confirmedAliases = append(confirmedAliases, moreConfirmed...)
		if firstConfirmed == nil && len(confirmedAliases) > 0 {
			alias := confirmedAliases[0]
			firstConfirmed = &alias
		}
		if reviewErr != nil {
			directoryWarning = "APPLE_CANDIDATE_REVIEW_PENDING"
		}

		importCandidates := candidates
		if skipIntentAddress != "" {
			importCandidates = slices.DeleteFunc(slices.Clone(candidates), func(candidate domain.AliasImportCandidate) bool {
				return candidate.Address == skipIntentAddress
			})
		}
		if credentialRepo, ok := s.repo.(CredentialImportRepository); ok {
			imported, issued, err = credentialRepo.ImportAliasesWithCredentials(ctx, accountID, importCandidates)
		} else {
			imported, err = s.repo.ImportAliases(ctx, accountID, importCandidates)
		}
		if errors.Is(err, store.ErrAliasOwnershipConflict) {
			return wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, err)
		}
		if errors.Is(err, store.ErrICloudMailboxRequired) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, err)
		}
		if err != nil {
			return err
		}
		if snapshotErr := s.saveSyncForwardingSnapshot(ctx, account, directory); snapshotErr != nil && directoryWarning == "" {
			directoryWarning = "HME_FORWARDING_SNAPSHOT_PENDING"
		}
		if !reconcileReady {
			return nil
		}
		var cleanupErr error
		if len(list.Aliases) == 0 {
			if !directory.fromAccount {
				if repo, ok := s.repo.(timedOutDirectoryReconcileRepository); ok {
					removedCount, cleanupErr = repo.ReconcileTimedOutPendingAliases(ctx, account, startedAt)
				}
			}
		} else if repo, ok := s.repo.(directoryReconcileRepository); ok {
			addresses := make([]string, 0, len(list.Aliases))
			for _, remote := range list.Aliases {
				addresses = append(addresses, remote.HME)
			}
			removedCount, cleanupErr = repo.ReconcileAppleDirectory(ctx, account, startedAt, addresses)
		}
		if cleanupErr != nil {
			directoryWarning = "APPLE_DIRECTORY_RECONCILIATION_PENDING"
		}
		if !directory.fromAccount {
			if intentRepo, ok := s.repo.(creationIntentRepository); ok {
				intent, intentErr := intentRepo.GetHMECreationIntent(ctx, accountID)
				if intentErr == nil && strings.TrimSpace(intent.Address) == "" && !intent.LeaseUntil.After(startedAt) &&
					(strings.TrimSpace(intent.RemoteID) == "" || !intent.CreatedAt.Add(10*time.Minute).After(startedAt)) {
					if _, status := matchCreationIntentAlias(list.Aliases, &intent); status == creationIntentMatchMissing {
						intentErr = s.deleteOrphanCreationIntentLocked(ctx, &intent)
					}
				}
				if intentErr != nil && !errors.Is(intentErr, store.ErrNotFound) {
					directoryWarning = "APPLE_DIRECTORY_RECONCILIATION_PENDING"
				}
			}
		}
		return nil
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
func (s *Service) DeleteAlias(ctx context.Context, aliasID int64) (resultErr error) {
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
	defer func() { s.reportAccountLock(ctx, initial.AccountID, resultErr) }()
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
	run := &aliasCreationRun{
		s:              s,
		accountID:      accountID,
		probe:          probe,
		currentPercent: autoCreatePreparingPercent,
	}
	defer func() {
		if run.riskRecorded {
			return
		}
		if risk, ok := classifyAutoLoginRiskError(resultErr); ok {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			defer cancel()
			if account, err := s.repo.GetAccount(recordCtx, accountID); err == nil {
				s.recordAntiBanRisk(recordCtx, account, run.riskRegion, risk)
			}
		}
	}()
	if channel == domain.ReceiveModeNative {
		channel = "auto"
	}
	if alias, handled, effectiveChannel, attempt, err := s.tryNativeAliasCreationPath(ctx, accountID, channel, probe); handled {
		return alias, err
	} else {
		channel = effectiveChannel
		if attempt != nil && attempt.claimed {
			run.claimedCreationSlot = true
			run.claimedBackgroundBudget, _ = s.repo.(appleCreationBudgetRepository)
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
	run.channel = channel
	run.requestedChannel = channel
	run.reportProgress(ctx, domain.AliasCreationPhasePreparing, run.currentPercent, 0)
	defer func() {
		if resultErr != nil && run.pendingConfirmationTracked {
			resultErr = markPendingConfirmation(resultErr)
		}
		switch {
		case resultErr == nil:
			run.reportProgress(ctx, domain.AliasCreationPhaseCompleted, 100, 0)
		case Code(resultErr) == CodeAliasConfirmationPending:
			run.reportProgress(ctx, domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 0)
		case ctx.Err() != nil && contextOnlyError(resultErr):
			run.reportProgress(ctx, domain.AliasCreationPhaseCancelled, run.currentPercent, 0)
		default:
			run.reportProgress(ctx, domain.AliasCreationPhaseFailed, run.currentPercent, 0)
		}
	}()
	defer func() {
		if resultErr != nil && run.claimedCreationSlot && !run.remoteCreationStarted {
			s.releaseCreationAttemptDetached(ctx, accountID, run.claimedAt)
		}
	}()
	defer func() {
		resultErr = s.pauseCreationOnRateLimit(ctx, run.claimedBackgroundBudget, accountID, resultErr)
	}()

	if accountID < 1 {
		return domain.Alias{}, errors.New("account ID must be positive")
	}
	ops, err := s.resolveAutoCreateOps(ctx, channel, probe)
	if err != nil {
		return domain.Alias{}, err
	}
	autoClient, ok := s.client.(AutoAliasClient)
	if !ok {
		return domain.Alias{}, errors.New("automatic alias creation client is unavailable")
	}
	if !s.hasPendingAPIKeyCipher() {
		return domain.Alias{}, errors.New("automatic alias key encryption is unavailable")
	}
	run.ops = ops
	run.client = autoClient

	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return domain.Alias{}, err
	}
	defer release()

	if err := run.loadAndValidateSession(ctx); err != nil {
		return domain.Alias{}, err
	}
	if alias, done, err := run.reconcilePendingCandidate(ctx); done {
		return alias, err
	}
	if err := run.ensureInitialForwarding(ctx); err != nil {
		return domain.Alias{}, err
	}
	return run.reserveAndConfirmAlias(ctx)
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
	if s.isAccountPermanentlyLocked(ctx, accountID) {
		return nil
	}
	record, err := s.repo.GetAppleWebSession(ctx, accountID)
	if err == nil && record.RefreshState != "revoked" && strings.EqualFold(strings.TrimSpace(record.AppleID), appleID) {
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

func validForwardingTarget(value string) bool {
	parsed, err := mail.ParseAddress(value)
	return err == nil && value != "" && parsed.Name == "" && domain.NormalizeEmail(parsed.Address) == value
}

func collectKnownForwardingTargets(result apple.ListResult, accountEmail string) (map[string]bool, string, error) {
	known := make(map[string]bool, len(result.ForwardToEmails)+2)
	if email := domain.NormalizeEmail(accountEmail); email != "" {
		known[email] = true
	}
	for _, target := range result.ForwardToEmails {
		target = domain.NormalizeEmail(target)
		if !validForwardingTarget(target) {
			return nil, "", wrapError(CodeUpstreamError, ErrUpstream, errors.New("Apple directory has an invalid forwarding target"))
		}
		known[target] = true
	}
	selected := domain.NormalizeEmail(result.SelectedForwardTo)
	if selected != "" {
		if !validForwardingTarget(selected) || len(result.ForwardToEmails) > 0 && !known[selected] {
			return nil, "", wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		known[selected] = true
	}
	return known, selected, nil
}

// Web and Account sessions are bound to account.LoginID() on load and refresh.
// Allow aliases forwarding to any verified target declared by that account's
// directory (SelectedForwardTo / ForwardToEmails / accountEmail), while safely
// skipping aliases with unknown or legacy forwarding targets instead of failing
// the entire directory sync.
func filterAliases(result apple.ListResult, accountEmail string) ([]apple.Alias, int, error) {
	aliases, err := normalizeDirectoryAliases(result.Aliases)
	if err != nil {
		return nil, 0, err
	}
	known, selected, err := collectKnownForwardingTargets(result, accountEmail)
	if err != nil {
		return nil, 0, err
	}
	filtered := make([]apple.Alias, 0, len(aliases))
	inactive := 0
	for _, remote := range aliases {
		forward := domain.NormalizeEmail(remote.ForwardToEmail)
		if forward == "" || !known[forward] {
			continue
		}
		remote.ForwardToEmail = forward
		filtered = append(filtered, remote)
		if !remote.IsActive {
			inactive++
		}
	}
	if len(result.ForwardToEmails) == 0 && selected == "" && len(aliases) > 0 && len(filtered) == 0 {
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
