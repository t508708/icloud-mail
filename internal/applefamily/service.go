package applefamily

import (
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

var (
	ErrAccountUnavailable         = errors.New("NATIVE_ACCOUNT_UNAVAILABLE")
	ErrAuthRequired               = domain.ErrNativeAuthRequired
	ErrAnisetteNotConfigured      = errors.New("ANISETTE_NOT_CONFIGURED")
	ErrFamilyStorageOrganizer     = errors.New("FAMILY_STORAGE_ORGANIZER_FIXED")
	ErrFamilyStorageSourceInvalid = errors.New("FAMILY_STORAGE_SOURCE_INVALID")
)

// HeadersProvider renews the account-bound Anisette headers immediately before
// a native FamilyKit request. The provider is independent of web sessions.
type HeadersProvider interface {
	Headers(context.Context, int64, domain.NativeDeviceSecrets, http.RoundTripper) (map[string]string, error)
}

type deviceInitializer interface {
	ensure(context.Context, domain.NativeDeviceSecrets, http.RoundTripper, func(domain.NativeDeviceSecrets) error) (domain.NativeDeviceSecrets, map[string]string, error)
}

type Repository interface {
	GetAccount(context.Context, int64) (domain.Account, error)
	GetNativeDevice(context.Context, int64) (domain.NativeDevice, error)
	SaveNativeDeviceForAccount(context.Context, domain.NativeDevice, string, int64) error
	ClearNativeDeviceAPS(context.Context, int64, string, string) error
	GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	SaveNativeSessionForAccount(context.Context, domain.NativeSession, int64) error
	DeleteNativeSession(context.Context, int64) error
	GetFamilySnapshot(context.Context, int64) (domain.FamilySnapshot, error)
	SaveFamilySnapshotForIdentity(context.Context, domain.FamilySnapshot, string) error
	ListFamilyOverview(context.Context, string, string, int, int) ([]store.FamilyOverviewRow, int, error)
	FamilyOverviewCounts(context.Context, time.Time) (store.FamilyOverviewCounts, error)
	ExpireFamilyInvitations(context.Context, time.Time) error
	SaveFamilyInvitation(context.Context, store.FamilyInvitation, string, time.Time) error
	ListPendingFamilyInvitations(context.Context, int64, int64, time.Time) ([]store.FamilyInvitation, error)
	ConsumeFamilyInvitation(context.Context, string, int64, int64, string, time.Time) (store.FamilyInvitation, string, error)
	MarkFamilyInvitationAccepted(context.Context, string) error
	GetAppleStoreSession(context.Context, int64) (store.AppleStoreSession, error)
	SaveAppleStoreSession(context.Context, store.AppleStoreSession, int64) error
	ExpireAppleStoreSession(context.Context, store.AppleStoreSession) error
	DeleteAppleStoreSession(context.Context, int64) error
	ReserveApplePurchase(context.Context, store.ApplePurchaseAttempt, int64) (store.ApplePurchaseAttempt, bool, error)
	FinishApplePurchase(context.Context, store.ApplePurchaseAttempt) (store.ApplePurchaseAttempt, error)
	GetUnresolvedApplePurchase(context.Context, int64, string) (store.ApplePurchaseAttempt, error)
	ReconcileApplePurchase(context.Context, store.ApplePurchaseAttempt, string, int64) error
	ListApplePurchases(context.Context, int64, int64, string) ([]store.ApplePurchaseAttempt, error)
	ResolveApplePurchase(context.Context, int64, int64, string, string, string) (store.ApplePurchaseAttempt, error)
	GetAppleAPSDevice(context.Context, int64) (store.AppleAPSDevice, error)
	SaveAppleAPSDevice(context.Context, store.AppleAPSDevice, string, int64) error
	UpdateAppleAPSConnection(context.Context, store.AppleAPSDevice, string, string, int64) error
	UpdateAppleAPSRegistration(context.Context, int64, string, time.Time, string, bool, string, int64) error
	DeleteAppleAPSDevice(context.Context, int64) error
	GetAppleDeviceListSnapshot(context.Context, int64) (domain.AppleDeviceListSnapshot, error)
	SaveAppleDeviceListSnapshot(context.Context, domain.AppleDeviceListSnapshot, string, int64) error
}

type Service struct {
	repo                    Repository
	cipher                  *secure.Cipher
	cfg                     config.Config
	headers                 HeadersProvider
	sidecar                 *applenative.DeviceSidecarClient
	sidecarPool             *applenative.DeviceSidecarPool
	breaker                 *EgressBreaker
	rotationMu              sync.Mutex
	rotationCancel          context.CancelFunc
	rotationDone            chan struct{}
	now                     func() time.Time
	lockMu                  sync.Mutex
	autoLoginNotifier       func(int64)
	locks                   map[int64]*accountLock
	lifecycle               lifecycleRWMutex
	closeMu                 closeMutex
	closed                  bool
	challengeMu             sync.Mutex
	bgCtx                   context.Context
	bgCancel                context.CancelFunc
	challenges              challengeRegistry[*nativeChallenge]
	addChallenges           challengeRegistry[*memberAddChallenge]
	storeChallenges         challengeRegistry[*storeChallenge]
	storeAutoMu             sync.Mutex
	storeAuto               map[int64]*storeAutoAttempt
	plusRefresh             plusRefreshGroup
	familyOperations        familyOperationGroup
	familyBagCache          *applenative.FamilyBagCache
	directAddChecks         directAddCheckCache
	nativeAuthOperations    familyOperationGroup
	nativeRecoveryMu        sync.Mutex
	nativeRecovery          map[int64]nativeRecoveryAttempt
	recoveryMailboxMu       sync.Mutex
	recoveryMailboxClosed   bool
	recoveryMailboxTasks    map[int64]*recoveryMailboxTask
	recoveryMailboxWG       sync.WaitGroup
	apsMu                   sync.Mutex
	apsWorkers              map[int64]*apsWorker
	apsStartSeq             map[int64]uint64
	apsLifecycleGeneration  uint64
	apsListen               apsListener
	apsRespondMu            sync.Mutex
	apsResponding           map[int64]chan struct{}
	circleMu                sync.Mutex
	circleRequesters        map[string]*circleRequester
	circleResponders        map[string]*circleResponder
	circlePending           int
	coordinator             *challengeCoordinator
	runtime                 *runtimeState
	forwarding              ForwardingBackend
	forwardFlows            map[int64]*forwardingFlow
	antiBan                 antiBanGuardState
	familyTransportMu       sync.Mutex
	familyTransports        map[string]*list.Element
	familyTransportOrder    *list.List
	familyTransportSet      map[*http.Transport]bool
	familyAppleRTs          map[*http.Transport]http.RoundTripper
	familyTransportH1       map[*http.Transport]func() http.RoundTripper
	familyTransportClosed   bool
	deviceCodeMu            sync.Mutex
	deviceCodeReservations  map[int64]deviceCodeReservation
	deviceCodeRetryInterval time.Duration
	deviceCodeWindow        time.Duration
	deviceOpMu              sync.Mutex
	deviceOps               map[int64]*codePermit
}

type deviceOpPermitContextKey struct{}
type deviceOpPermitContext struct {
	service   *Service
	accountID int64
	active    *atomic.Bool
}

// withDeviceOpPermit serializes upstream Apple trusted-device registration and
// unregistration per account so a stale background RegisterDevice cannot race
// past a foreground RemoveTrustedDevices and re-register an unbound device.
func (s *Service) withDeviceOpPermit(ctx context.Context, accountID int64, operation func(context.Context) error) error {
	if held, ok := ctx.Value(deviceOpPermitContextKey{}).(deviceOpPermitContext); ok &&
		held.service == s && held.accountID == accountID && held.active != nil && held.active.Load() {
		return operation(ctx)
	}
	s.deviceOpMu.Lock()
	if s.deviceOps == nil {
		s.deviceOps = make(map[int64]*codePermit)
	}
	p := s.deviceOps[accountID]
	if p == nil {
		p = &codePermit{token: make(chan struct{}, 1)}
		s.deviceOps[accountID] = p
	}
	p.users++
	s.deviceOpMu.Unlock()
	defer func() {
		s.deviceOpMu.Lock()
		p.users--
		if p.users == 0 {
			delete(s.deviceOps, accountID)
		}
		s.deviceOpMu.Unlock()
	}()
	select {
	case p.token <- struct{}{}:
		defer func() { <-p.token }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var active atomic.Bool
	active.Store(true)
	defer active.Store(false)
	return operation(context.WithValue(ctx, deviceOpPermitContextKey{}, deviceOpPermitContext{
		service:   s,
		accountID: accountID,
		active:    &active,
	}))
}

type deviceCodeReservation struct {
	code      string
	expiresAt time.Time
}

type lifecycleContextKey struct{}
type lifecyclePermit struct {
	service *Service
	active  *atomic.Bool
}

type accountLock struct {
	token chan struct{}
	users int
}

func newService(repo Repository, cipher *secure.Cipher, cfg config.Config, headers HeadersProvider) *Service {
	var sidecar *applenative.DeviceSidecarClient
	if cfg.DeviceSidecarURL != "" {
		sidecar = applenative.NewDeviceSidecarClient(cfg.DeviceSidecarURL, cfg.DeviceSidecarToken, nil, max(cfg.NativeTimeout, 60*time.Second))
	}
	nodes := make(map[string]string, len(cfg.DeviceSidecarNodes)+1)
	for name, address := range cfg.DeviceSidecarNodes {
		nodes[name] = address
	}
	if _, ok := nodes["default"]; !ok && cfg.DeviceSidecarURL != "" {
		nodes["default"] = cfg.DeviceSidecarURL
	}
	var pool *applenative.DeviceSidecarPool
	if len(nodes) > 0 {
		pool, _ = applenative.NewDeviceSidecarPool(nodes, cfg.DeviceSidecarToken, max(cfg.NativeTimeout, 60*time.Second))
		if sidecar == nil && pool != nil {
			sidecar, _ = pool.Node("default")
		}
		// Presence is used by older provider checks; requests select their node below.
		if sidecar == nil && pool != nil {
			for name := range nodes {
				sidecar, _ = pool.Node(name)
				break
			}
		}
	}
	return &Service{repo: repo, cipher: cipher, cfg: cfg, headers: headers, sidecar: sidecar, sidecarPool: pool,
		breaker: NewEgressBreakerWithOptions(nil, EgressBreakerOptions{
			FailureThreshold: cfg.NativeBreakerThreshold,
			FailureWindow:    cfg.NativeBreakerWindow,
		}),
		coordinator:    newChallengeCoordinator(),
		familyBagCache: applenative.NewFamilyBagCache(0),
		now:            func() time.Time { return time.Now().UTC() }, locks: make(map[int64]*accountLock),
		challenges: make(map[int64]*nativeChallenge), addChallenges: make(map[int64]*memberAddChallenge),
		storeChallenges: make(map[int64]*storeChallenge), apsWorkers: make(map[int64]*apsWorker),
		apsListen:        applenative.ListenAPS,
		circleRequesters: make(map[string]*circleRequester),
		circleResponders: make(map[string]*circleResponder)}
}

func New(repo Repository, cipher *secure.Cipher, cfg config.Config, headers HeadersProvider) *Service {
	svc := newService(repo, cipher, cfg, headers)
	initCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	svc.ensureAntiBanPersistenceWired(initCtx)
	cancel()
	return svc
}

// NewReadOnly constructs a Service without wiring background persistence or
// startup session reconciliation, intended for strictly read-only CLI probes.
func NewReadOnly(repo Repository, cipher *secure.Cipher, cfg config.Config, headers HeadersProvider) *Service {
	return newService(repo, cipher, cfg, headers)
}

type NativeStatus struct {
	AccountLocked     bool       `json:"account_locked"`
	RiskState         string     `json:"risk_state,omitempty"`
	RiskReasonCode    string     `json:"risk_reason_code,omitempty"`
	RiskReasonDetail  string     `json:"risk_reason_detail,omitempty"`
	Configured        bool       `json:"configured"`
	AnisetteReady     bool       `json:"anisette_ready"`
	Provider          string     `json:"provider"`
	Status            string     `json:"status"`
	DeviceProvisioned bool       `json:"device_provisioned"`
	DeviceIDHash      string     `json:"device_id_hash"`
	HasAPSCredential  bool       `json:"has_aps_credential"`
	HasMMEToken       bool       `json:"has_mme_token"`
	HasFamilyToken    bool       `json:"has_family_token"`
	HasDeviceToken    bool       `json:"has_device_token"`
	HasSavedPassword  bool       `json:"has_saved_password"`
	DelegateProfile   string     `json:"delegate_profile"`
	LastErrorCode     string     `json:"last_error_code"`
	AuthenticatedAt   *time.Time `json:"authenticated_at"`
	LastValidatedAt   *time.Time `json:"last_validated_at"`
}

type Snapshot struct {
	*domain.FamilySnapshot
	Stale bool `json:"stale"`
}

type FamilyStatus struct {
	AccountID    int64               `json:"account_id"`
	NativeStatus string              `json:"native_status"`
	Snapshot     *Snapshot           `json:"snapshot"`
	AccountRole  string              `json:"account_role,omitempty"`
	Capabilities *FamilyCapabilities `json:"capabilities,omitempty"`
}

func (s *Service) SetFamilyStorageSource(ctx context.Context, accountID int64, source string) (FamilyStatus, error) {
	if source != store.FamilyStorageSourceShared && source != store.FamilyStorageSourcePersonal {
		return FamilyStatus{}, ErrFamilyStorageSourceInvalid
	}
	if _, err := s.repo.GetAccount(ctx, accountID); err != nil {
		return FamilyStatus{}, err
	}
	if snapshot, err := s.repo.GetFamilySnapshot(ctx, accountID); err == nil {
		if snapshot.Organizer && source == store.FamilyStorageSourcePersonal {
			return FamilyStatus{}, ErrFamilyStorageOrganizer
		}
		if !snapshot.Member && !snapshot.Organizer {
			return FamilyStatus{}, ErrFamilyStorageSourceInvalid
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return FamilyStatus{}, err
	}
	if source == store.FamilyStorageSourceShared {
		return s.JoinSharedStorage(ctx, accountID)
	}
	return s.LeaveSharedStorage(ctx, accountID)
}

func (s *Service) nativeProviderConfigured() bool {
	return s.sidecar != nil || s.sidecarPool != nil || len(s.cfg.AnisetteServers) > 0
}

// NativeProviderConfigured reports whether a usable Apple native auth backend
// (device-sidecar or configured Anisette header service) is enabled.
func (s *Service) NativeProviderConfigured() bool {
	return s != nil && s.nativeProviderConfigured() && (s.headers != nil || s.sidecar != nil)
}

func nativeSessionHasDeviceCredentials(secrets domain.NativeSessionSecrets) bool {
	if secrets.GSAAppSession != nil &&
		strings.TrimSpace(secrets.GSAAppSession.IdentityToken) != "" &&
		len(secrets.GSAAppSession.SessionKey) == 32 &&
		len(secrets.GSAAppSession.Ticket) > 0 {
		return true
	}
	return strings.TrimSpace(secrets.GSTokens[applenative.TokenAppleIDAuth]) != "" &&
		strings.TrimSpace(secrets.GSTokens[applenative.TokenHeartbeat]) != ""
}

func (s *Service) GetAccountNativeStatus(ctx context.Context, accountID int64) (NativeStatus, error) {
	risk, err := s.AccountRiskState(ctx, accountID)
	if err != nil {
		return NativeStatus{}, err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return NativeStatus{}, err
	}
	configured := s.nativeProviderConfigured()
	defaultProvider := "remote_v3"
	if s.sidecar != nil && len(s.cfg.AnisetteServers) == 0 {
		defaultProvider = "sidecar_adi"
	}
	status := NativeStatus{
		RiskState: risk.State, RiskReasonCode: risk.ReasonCode, RiskReasonDetail: risk.ReasonDetail,
		Configured:    configured,
		AnisetteReady: configured && (s.headers != nil || s.sidecar != nil),
		Status:        "login_required",
		Provider:      defaultProvider,
	}
	if risk.State == domain.RiskStateFrozenLocked {
		status.Status = "locked"
		status.AccountLocked = true
		status.LastErrorCode = "APPLE_ACCOUNT_LOCKED"
		return status, nil
	}
	status.HasSavedPassword = s.hasInteractiveSavedPassword(ctx, account)
	if device, err := s.repo.GetNativeDevice(ctx, accountID); err == nil {
		status.Provider = device.Provider
		status.DeviceIDHash = device.DeviceIDHash
		status.DeviceProvisioned = device.Provisioned
		status.HasAPSCredential = device.HasAPSCredential
	} else if !errors.Is(err, sql.ErrNoRows) {
		return NativeStatus{}, err
	}
	aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if err == nil {
		status.HasAPSCredential = aps.CertNotAfter.After(s.now())
	} else if !errors.Is(err, sql.ErrNoRows) {
		return NativeStatus{}, err
	}
	if session, err := s.repo.GetNativeSession(ctx, accountID); err == nil {
		status.Status = session.Status
		status.HasMMEToken = session.HasMMEToken
		status.HasFamilyToken = session.HasFamilyToken
		status.DelegateProfile = session.DelegateProfile
		status.LastErrorCode = session.LastErrorCode
		status.AuthenticatedAt = session.AuthenticatedAt
		status.LastValidatedAt = session.LastValidatedAt
		if session.Status == "authenticated" && s.cipher != nil && session.SessionCiphertext != "" {
			if secrets, decErr := s.cipher.DecryptNativeSession(accountID, session.SessionCiphertext, accountAppleLoginID(account)); decErr == nil {
				status.HasDeviceToken = nativeSessionHasDeviceCredentials(secrets)
				if secrets.GSAAppSession != nil {
					secrets.GSAAppSession.Clear()
				}
				clear(secrets.GSTokens)
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return NativeStatus{}, err
	}
	return status, nil
}

func (s *Service) LogoutNative(ctx context.Context, accountID int64) error {
	return s.withAccountLock(ctx, accountID, func() error {
		if _, err := s.repo.GetAccount(ctx, accountID); err != nil {
			return err
		}
		s.removeChallenge(accountID)
		s.cancelMemberAdds(accountID)
		s.cancelRecoveryMailboxBootstrap(accountID)
		return s.repo.DeleteNativeSession(ctx, accountID)
	})
}

func (s *Service) GetFamilyStatus(ctx context.Context, accountID int64) (FamilyStatus, error) {
	status, err := s.GetAccountNativeStatus(ctx, accountID)
	if err != nil {
		return FamilyStatus{}, err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return FamilyStatus{}, err
	}
	plus, err := s.savedCapabilityPlus(ctx, account)
	if err != nil {
		return FamilyStatus{}, err
	}
	capacity, err := s.organizerCapacitySummary(ctx)
	if err != nil {
		return FamilyStatus{}, err
	}
	result := FamilyStatus{AccountID: accountID, NativeStatus: status.Status, AccountRole: savedFamilyRole(account.AccountRole)}
	snapshot, err := s.repo.GetFamilySnapshot(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		result.Capabilities = calculateFamilyCapabilitiesWithCapacity(account, status.Status, nil, plus, capacity)
		return result, nil
	}
	if err != nil {
		return FamilyStatus{}, err
	}
	ttl := s.cfg.FamilyCacheTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	snapshot = s.familyResponse(ctx, snapshot, accountAppleLoginID(account))
	result.Snapshot = &Snapshot{FamilySnapshot: &snapshot, Stale: s.now().Sub(snapshot.CheckedAt) > ttl}
	result.Capabilities = calculateFamilyCapabilitiesWithCapacity(account, status.Status, &snapshot, plus, capacity)
	return result, nil
}

func (s *Service) withAccountLock(ctx context.Context, accountID int64, operation func() error) error {
	return s.withFamilyAccounts(ctx, accountID, 0, operation)
}

func (s *Service) withFamilyAccounts(ctx context.Context, first, second int64, operation func() error) error {
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return err
	}
	defer releaseLifecycle()
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return ErrAccountUnavailable
	}
	if second == 0 || first == second {
		return s.lockFamilyAccount(ctx, first, operation)
	}
	if first > second {
		first, second = second, first
	}
	return s.lockFamilyAccount(ctx, first, func() error {
		return s.lockFamilyAccount(ctx, second, operation)
	})
}

func (s *Service) enterLifecycleContext(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if held, ok := ctx.Value(lifecycleContextKey{}).(lifecyclePermit); ok && held.service == s && held.active != nil && held.active.Load() {
		return ctx, func() {}, nil
	}
	if err := s.lifecycle.RLockContext(ctx); err != nil {
		return ctx, func() {}, err
	}
	var active atomic.Bool
	active.Store(true)
	nextCtx := context.WithValue(ctx, lifecycleContextKey{}, lifecyclePermit{service: s, active: &active})
	var once sync.Once
	return nextCtx, func() {
		once.Do(func() {
			active.Store(false)
			s.lifecycle.RUnlock()
		})
	}, nil
}

func (s *Service) enterLifecycle(ctx context.Context) error {
	return s.lifecycle.RLockContext(ctx)
}

func (s *Service) lockFamilyAccount(ctx context.Context, accountID int64, operation func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.lockMu.Lock()
	if s.locks == nil {
		s.locks = make(map[int64]*accountLock)
	}
	entry := s.locks[accountID]
	if entry == nil {
		entry = &accountLock{token: make(chan struct{}, 1)}
		entry.token <- struct{}{}
		s.locks[accountID] = entry
	}
	entry.users++
	s.lockMu.Unlock()
	release := func() {
		s.lockMu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(s.locks, accountID)
		}
		s.lockMu.Unlock()
	}
	select {
	case <-ctx.Done():
		release()
		return ctx.Err()
	case <-entry.token:
	}
	defer func() {
		entry.token <- struct{}{}
		release()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	return operation()
}

func deviceIdentifier(raw string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(data) != 16 {
		return "", ErrAuthRequired
	}
	encoded := hex.EncodeToString(data)
	return strings.Join([]string{encoded[:8], encoded[8:12], encoded[12:16], encoded[16:20], encoded[20:]}, "-"), nil
}

func (s *Service) accountProxy(account domain.Account) (netproxy.Config, error) {
	if account.Proxy == nil || !account.Proxy.Enabled {
		return netproxy.DefaultEgress(), nil
	}
	if s.cipher == nil {
		return netproxy.Config{}, ErrAccountUnavailable
	}
	ownerID := account.Proxy.AccountID
	if ownerID <= 0 {
		ownerID = account.ID
	}
	var (
		endpoint string
		err      error
	)
	if ownerID > 0 {
		endpoint, err = s.cipher.DecryptAccountProxyValue(ownerID, "endpoint", account.Proxy.EndpointCiphertext)
	} else {
		endpoint, err = s.cipher.Decrypt(account.Proxy.EndpointCiphertext)
	}
	if err != nil || strings.TrimSpace(endpoint) == "" {
		return netproxy.Config{}, ErrAccountUnavailable
	}
	upstream := ""
	if account.Proxy.UpstreamCiphertext != "" {
		if ownerID > 0 {
			upstream, err = s.cipher.DecryptAccountProxyValue(ownerID, "upstream", account.Proxy.UpstreamCiphertext)
		} else {
			upstream, err = s.cipher.Decrypt(account.Proxy.UpstreamCiphertext)
		}
		if err != nil {
			return netproxy.Config{}, ErrAccountUnavailable
		}
	}
	return netproxy.Config{Endpoint: endpoint, Upstream: upstream}, nil
}

// resolveAccountEgress 解析账号出站代理；当严格独立代理策略生效时，强制要求账号
// 显式启用非空独立代理，严禁回落全局默认代理或无代理直连。
func (s *Service) resolveAccountEgress(ctx context.Context, account domain.Account) (netproxy.Config, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hasDedicated := account.Proxy != nil && account.Proxy.Enabled
	if s.AntiBanPolicy(ctx).RequireDedicatedProxy {
		if !hasDedicated {
			return netproxy.Config{}, true, ErrDedicatedProxyRequired
		}
		proxy, err := s.accountProxy(account)
		if err != nil {
			return netproxy.Config{}, true, err
		}
		if strings.TrimSpace(proxy.Endpoint) == "" {
			return netproxy.Config{}, true, ErrDedicatedProxyRequired
		}
		return proxy, true, nil
	}
	proxy, err := s.accountProxy(account)
	if err != nil {
		return netproxy.Config{}, hasDedicated, err
	}
	requireProxy := hasDedicated || strings.TrimSpace(proxy.Endpoint) != ""
	if requireProxy && strings.TrimSpace(proxy.Endpoint) == "" {
		return netproxy.Config{}, true, ErrAccountUnavailable
	}
	return proxy, requireProxy, nil
}

const familyTransportPoolLimit = 256

type pooledFamilyTransport struct {
	key       string
	accountID int64
	routeKey  string
	http1Only bool
	transport *http.Transport
	appleRT   http.RoundTripper
}

// familyTLSConfigKey 对 TLS 配置做内容摘要作为连接池 key，避免使用指针地址
// 造成克隆即失配(池碎片)或地址复用后误命中。含不可比较的回调函数时才退回指针地址，保证不误复用。
func familyTLSConfigKey(cfg *tls.Config) string {
	if cfg == nil {
		return "default"
	}
	h := sha256.New()
	fmt.Fprintf(h, "min=%d|max=%d|sni=%s|insecure=%t|alpn=%s|", cfg.MinVersion, cfg.MaxVersion, cfg.ServerName, cfg.InsecureSkipVerify, strings.Join(cfg.NextProtos, ","))
	if cfg.RootCAs != nil {
		subjects := cfg.RootCAs.Subjects() //nolint:staticcheck // 仅用于池 key 内容摘要
		fmt.Fprintf(h, "roots=%d|", len(subjects))
		for _, subject := range subjects {
			h.Write(subject)
			h.Write([]byte{0})
		}
	}
	for _, cert := range cfg.Certificates {
		for _, der := range cert.Certificate {
			sum := sha256.Sum256(der)
			h.Write(sum[:])
		}
	}
	if cfg.VerifyPeerCertificate != nil || cfg.VerifyConnection != nil || cfg.GetCertificate != nil ||
		cfg.GetClientCertificate != nil || cfg.GetConfigForClient != nil || cfg.Rand != nil || cfg.Time != nil {
		fmt.Fprintf(h, "funcs=%p", cfg)
	}
	return fmt.Sprintf("custom:%x", h.Sum(nil))
}

func normalizeFamilyProxyRoute(account domain.Account, proxy netproxy.Config) (string, string, string, error) {
	endpointKey := "direct"
	upstreamKey := ""
	if strings.TrimSpace(proxy.Endpoint) != "" {
		ep, err := netproxy.Parse(proxy.Endpoint)
		if err != nil {
			return "", "", "", ErrAccountUnavailable
		}
		endpointKey = ep.URL().String()
	}
	if strings.TrimSpace(proxy.Upstream) != "" {
		up, err := netproxy.Parse(proxy.Upstream)
		if err != nil {
			return "", "", "", ErrAccountUnavailable
		}
		upstreamKey = up.URL().String()
	}
	tlsKey := familyTLSConfigKey(proxy.TLSConfig)
	routeRaw := fmt.Sprintf("%d\x00rev=%d\x00%s\x00%s\x00tls=%s", account.ID, proxyRevision(account), endpointKey, upstreamKey, tlsKey)
	routeSum := sha256.Sum256([]byte(routeRaw))
	return fmt.Sprintf("%x", routeSum), endpointKey, upstreamKey, nil
}

func familyTransportCacheKey(account domain.Account, proxy netproxy.Config, http1Only bool) (cacheKey string, routeKey string, err error) {
	routeKey, endpointKey, upstreamKey, err := normalizeFamilyProxyRoute(account, proxy)
	if err != nil {
		return "", "", err
	}
	tlsKey := familyTLSConfigKey(proxy.TLSConfig)
	raw := fmt.Sprintf("%d\x00rev=%d\x00%s\x00%s\x00h1=%t\x00tls=%s", account.ID, proxyRevision(account), endpointKey, upstreamKey, http1Only, tlsKey)
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("acct:%d:%x", account.ID, sum), routeKey, nil
}

func buildFamilyTransport(proxy netproxy.Config, http1Only bool) (*http.Transport, error) {
	var transport *http.Transport
	if proxy.Endpoint == "" {
		transport = http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
	} else {
		var err error
		transport, err = proxy.HTTPTransport()
		if err != nil {
			return nil, ErrAccountUnavailable
		}
	}
	transport.DisableKeepAlives = false
	transport.MaxIdleConns = 16
	transport.MaxIdleConnsPerHost = 8
	transport.IdleConnTimeout = 60 * time.Second
	if transport.TLSHandshakeTimeout == 0 || transport.TLSHandshakeTimeout <= 10*time.Second {
		transport.TLSHandshakeTimeout = 20 * time.Second
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		if transport.TLSClientConfig.MinVersion < tls.VersionTLS12 {
			transport.TLSClientConfig.MinVersion = tls.VersionTLS12
		}
	}
	// 按账号独占的 Transport 启用独立 TLS 会话缓存（严禁跨账号共享，零指纹关联）。
	transport.TLSClientConfig.SessionTicketsDisabled = false
	transport.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(16)
	if transport.TLSClientConfig.RootCAs == nil {
		transport.TLSClientConfig.RootCAs = applenative.AppleRootCertPool()
	}
	if http1Only {
		transport.DisableCompression = true
		transport.ForceAttemptHTTP2 = false
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		transport.Protocols = new(http.Protocols)
		transport.Protocols.SetHTTP1(true)
		transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
	} else if transport.HTTP2 == nil {
		transport.HTTP2 = &http.HTTP2Config{
			SendPingTimeout: 30 * time.Second,
			PingTimeout:     10 * time.Second,
		}
	}
	return transport, nil
}

func (s *Service) familyTransportForMode(account domain.Account, http1Only bool) (*http.Transport, error) {
	proxy, _, err := s.resolveAccountEgress(context.Background(), account)
	if err != nil {
		return nil, err
	}
	if account.ID < 1 {
		return buildFamilyTransport(proxy, http1Only)
	}
	cacheKey, routeKey, err := familyTransportCacheKey(account, proxy, http1Only)
	if err != nil {
		return nil, err
	}
	s.familyTransportMu.Lock()
	if s.familyTransportClosed {
		s.familyTransportMu.Unlock()
		return buildFamilyTransport(proxy, http1Only)
	}
	if s.familyTransports == nil {
		s.familyTransports = make(map[string]*list.Element)
		s.familyTransportOrder = list.New()
		s.familyTransportSet = make(map[*http.Transport]bool)
		s.familyAppleRTs = make(map[*http.Transport]http.RoundTripper)
		s.familyTransportH1 = make(map[*http.Transport]func() http.RoundTripper)
	}
	if elem := s.familyTransports[cacheKey]; elem != nil {
		s.familyTransportOrder.MoveToFront(elem)
		tr := elem.Value.(pooledFamilyTransport).transport
		s.familyTransportMu.Unlock()
		return tr, nil
	}
	s.familyTransportMu.Unlock()

	transport, err := buildFamilyTransport(proxy, http1Only)
	if err != nil {
		return nil, err
	}

	var retired *http.Transport
	var retiredAppleRT http.RoundTripper
	s.familyTransportMu.Lock()
	if s.familyTransportClosed {
		s.familyTransportMu.Unlock()
		return transport, nil
	}
	if elem := s.familyTransports[cacheKey]; elem != nil {
		s.familyTransportOrder.MoveToFront(elem)
		existing := elem.Value.(pooledFamilyTransport).transport
		s.familyTransportMu.Unlock()
		transport.CloseIdleConnections()
		return existing, nil
	}
	var appleRT http.RoundTripper
	if transport.DialTLSContext == nil {
		if http1Only {
			appleRT = netproxy.WrapAppleTransportHTTP1Only(transport, transport.DialContext)
		} else {
			appleRT = netproxy.WrapAppleTransport(transport, transport.DialContext)
		}
	}
	entry := pooledFamilyTransport{
		key:       cacheKey,
		accountID: account.ID,
		routeKey:  routeKey,
		http1Only: http1Only,
		transport: transport,
		appleRT:   appleRT,
	}
	s.familyTransports[cacheKey] = s.familyTransportOrder.PushFront(entry)
	s.familyTransportSet[transport] = http1Only
	if appleRT != nil {
		if s.familyAppleRTs == nil {
			s.familyAppleRTs = make(map[*http.Transport]http.RoundTripper)
		}
		s.familyAppleRTs[transport] = appleRT
	}
	if !http1Only {
		if s.familyTransportH1 == nil {
			s.familyTransportH1 = make(map[*http.Transport]func() http.RoundTripper)
		}
		acctCopy := account
		s.familyTransportH1[transport] = func() http.RoundTripper {
			h1, hErr := s.familyTransportHTTP1(acctCopy)
			if hErr != nil {
				return nil
			}
			return s.familyHTTPTransport(h1)
		}
	}
	if len(s.familyTransports) > familyTransportPoolLimit {
		retired, retiredAppleRT = s.removeFamilyTransportLocked(s.familyTransportOrder.Back())
	}
	s.familyTransportMu.Unlock()
	closeIdleRoundTripper(retiredAppleRT)
	if retired != nil {
		retired.CloseIdleConnections()
	}
	return transport, nil
}

func closeIdleRoundTripper(rt http.RoundTripper) {
	if closer, ok := rt.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (s *Service) removeFamilyTransportLocked(elem *list.Element) (*http.Transport, http.RoundTripper) {
	if elem == nil {
		return nil, nil
	}
	entry := s.familyTransportOrder.Remove(elem).(pooledFamilyTransport)
	delete(s.familyTransports, entry.key)
	delete(s.familyTransportSet, entry.transport)
	delete(s.familyAppleRTs, entry.transport)
	delete(s.familyTransportH1, entry.transport)
	return entry.transport, entry.appleRT
}

func (s *Service) familyTransportKind(transport *http.Transport) (http1Only bool, pooled bool) {
	if s == nil || transport == nil {
		return false, false
	}
	s.familyTransportMu.Lock()
	http1Only, pooled = s.familyTransportSet[transport]
	s.familyTransportMu.Unlock()
	return http1Only, pooled
}

func (s *Service) isPooledFamilyTransport(transport *http.Transport) bool {
	_, pooled := s.familyTransportKind(transport)
	return pooled
}

func (s *Service) evictFamilyTransportsForAccount(accountID int64, latest domain.Account, lookupErr error) {
	if s == nil || accountID < 1 {
		return
	}
	notFound := errors.Is(lookupErr, store.ErrNotFound)
	if !notFound && lookupErr != nil {
		return
	}
	evictAll := notFound || !latest.Enabled || domain.NormalizeMailboxType(latest.MailboxType) != domain.MailboxTypeICloud
	keepRouteKey := ""
	if !evictAll {
		proxy, err := s.accountProxy(latest)
		if err != nil {
			evictAll = true
		} else if rk, _, _, rkErr := normalizeFamilyProxyRoute(latest, proxy); rkErr != nil {
			evictAll = true
		} else {
			keepRouteKey = rk
		}
	}
	var retired []*http.Transport
	var retiredAppleRTs []http.RoundTripper
	s.familyTransportMu.Lock()
	for _, elem := range s.familyTransports {
		entry := elem.Value.(pooledFamilyTransport)
		if entry.accountID != accountID {
			continue
		}
		if evictAll || entry.routeKey != keepRouteKey {
			retired = append(retired, entry.transport)
			if entry.appleRT != nil {
				retiredAppleRTs = append(retiredAppleRTs, entry.appleRT)
			}
		}
	}
	if len(retired) > 0 {
		retiredSet := make(map[*http.Transport]struct{}, len(retired))
		for _, tr := range retired {
			retiredSet[tr] = struct{}{}
		}
		for _, elem := range s.familyTransports {
			entry := elem.Value.(pooledFamilyTransport)
			if _, drop := retiredSet[entry.transport]; drop {
				s.removeFamilyTransportLocked(elem)
			}
		}
	}
	s.familyTransportMu.Unlock()
	for _, rt := range retiredAppleRTs {
		closeIdleRoundTripper(rt)
	}
	for _, tr := range retired {
		tr.CloseIdleConnections()
	}
}

func (s *Service) closeFamilyTransports() {
	if s == nil {
		return
	}
	s.familyTransportMu.Lock()
	s.familyTransportClosed = true
	retired := make([]*http.Transport, 0, len(s.familyTransportSet))
	for tr := range s.familyTransportSet {
		retired = append(retired, tr)
	}
	retiredAppleRTs := make([]http.RoundTripper, 0, len(s.familyAppleRTs))
	for _, rt := range s.familyAppleRTs {
		retiredAppleRTs = append(retiredAppleRTs, rt)
	}
	s.familyTransports = nil
	s.familyTransportOrder = nil
	s.familyTransportSet = nil
	s.familyAppleRTs = nil
	s.familyTransportH1 = nil
	s.familyTransportMu.Unlock()
	for _, rt := range retiredAppleRTs {
		closeIdleRoundTripper(rt)
	}
	for _, tr := range retired {
		tr.CloseIdleConnections()
	}
}

// EvictDefaultEgressTransports evicts cached HTTP transports and active APS
// workers for accounts that do not enable a dedicated per-account proxy, so a
// hot update to the global fallback proxy takes effect without restarting.
func (s *Service) EvictDefaultEgressTransports(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	evictCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	noDedicatedProxy := make(map[int64]bool)
	hasList := false
	if s.repo != nil {
		if lister, ok := s.repo.(interface {
			ListAccounts(context.Context) ([]domain.Account, error)
		}); ok {
			if accounts, err := lister.ListAccounts(evictCtx); err == nil {
				hasList = true
				for _, acc := range accounts {
					if acc.Proxy == nil || !acc.Proxy.Enabled {
						noDedicatedProxy[acc.ID] = true
					}
				}
			}
		}
	}

	var retired []*http.Transport
	var retiredAppleRTs []http.RoundTripper
	var retiredElems []*list.Element
	s.familyTransportMu.Lock()
	for _, elem := range s.familyTransports {
		entry := elem.Value.(pooledFamilyTransport)
		if !hasList || noDedicatedProxy[entry.accountID] {
			retiredElems = append(retiredElems, elem)
			retired = append(retired, entry.transport)
			if entry.appleRT != nil {
				retiredAppleRTs = append(retiredAppleRTs, entry.appleRT)
			}
		}
	}
	for _, elem := range retiredElems {
		s.removeFamilyTransportLocked(elem)
	}
	s.familyTransportMu.Unlock()
	for _, rt := range retiredAppleRTs {
		closeIdleRoundTripper(rt)
	}
	for _, tr := range retired {
		tr.CloseIdleConnections()
	}

	if !hasList {
		return
	}
	var stoppedWorkers []*apsWorker
	s.apsMu.Lock()
	for accountID := range noDedicatedProxy {
		worker := s.apsWorkers[accountID]
		if worker == nil {
			continue
		}
		if s.apsStartSeq == nil {
			s.apsStartSeq = make(map[int64]uint64)
		}
		s.apsStartSeq[accountID]++
		worker.cancel()
		delete(s.apsWorkers, accountID)
		stoppedWorkers = append(stoppedWorkers, worker)
	}
	s.apsMu.Unlock()

	for _, worker := range stoppedWorkers {
		select {
		case <-worker.done:
		case <-evictCtx.Done():
		}
		s.expireWorkerApprovals(worker, "worker_stopped")
	}
}

func (s *Service) familyTransport(account domain.Account) (*http.Transport, error) {
	return s.familyTransportForMode(account, false)
}

func (s *Service) familyTransportHTTP1(account domain.Account) (*http.Transport, error) {
	return s.familyTransportForMode(account, true)
}

func (s *Service) RefreshFamilyStatus(ctx context.Context, accountID int64) (FamilyStatus, error) {
	var refreshed FamilyStatus
	if !s.nativeProviderConfigured() || (s.headers == nil && s.sidecar == nil) {
		return refreshed, ErrAnisetteNotConfigured
	}
	err := s.WithNativeSessionRecovery(ctx, accountID, func() error {
		ctx = withEgressObservation(ctx)
		ctx, finish, err := s.guardAccountReadOnlyEgress(ctx, accountID)
		if err != nil {
			return err
		}
		var upstreamErr error
		defer func() { finish(upstreamErr) }()
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			upstreamErr = err
			return err
		}
		defer connection.close()
		generation, err := s.familySnapshotGeneration(ctx, accountID)
		if err != nil {
			return err
		}
		var snapshot domain.FamilySnapshot
		snapshot, err = connection.client.FetchFamily(ctx, connection.creds)
		upstreamErr = err
		if err != nil {
			return s.familyConnectionError(ctx, connection, err)
		}
		return s.withAccountLock(ctx, accountID, func() error {
			if err := s.checkFamilyAccount(ctx, connection.account); err != nil {
				return err
			}
			current, err := s.repo.GetNativeSession(ctx, accountID)
			if err != nil {
				return err
			}
			if current.Status != "authenticated" || current.SessionCiphertext != connection.session.SessionCiphertext {
				return store.ErrNativeAccountChanged
			}
			refreshed, err = s.saveFamilySnapshot(ctx, connection.account, snapshot, generation)
			return err
		})
	})
	if err == nil {
		s.clearNativeHMEUnavailableFlag(ctx, accountID)
	}
	return refreshed, err
}

type familyConnection struct {
	peerAccountID    int64
	account          domain.Account
	session          domain.NativeSession
	deviceCiphertext string
	device           domain.NativeDeviceSecrets
	transport        *http.Transport
	pooledTransport  bool
	rootCheckpoint   bool
	client           *applenative.FamilyClient
	creds            applenative.FamilyCredentials
	secrets          domain.NativeSessionSecrets
}

func isHTTP1OnlyTransport(tr *http.Transport) bool {
	if tr == nil {
		return false
	}
	if tr.Protocols != nil && tr.Protocols.HTTP1() && !tr.Protocols.HTTP2() && !tr.Protocols.UnencryptedHTTP2() {
		return true
	}
	return !tr.ForceAttemptHTTP2 && tr.TLSClientConfig != nil &&
		len(tr.TLSClientConfig.NextProtos) == 1 && tr.TLSClientConfig.NextProtos[0] == "http/1.1"
}

func (s *Service) familyHTTPTransport(transport *http.Transport) http.RoundTripper {
	if http1Only, pooled := s.familyTransportKind(transport); pooled {
		s.familyTransportMu.Lock()
		appleRT := s.familyAppleRTs[transport]
		h1Pool := s.familyTransportH1[transport]
		s.familyTransportMu.Unlock()
		if appleRT != nil {
			return egressObservedTransport{base: appleRT, pooled: true, http1Only: http1Only, http1Pool: h1Pool}
		}
		if transport != nil && transport.DialTLSContext == nil {
			if http1Only {
				return egressObservedTransport{base: netproxy.WrapAppleTransportHTTP1Only(transport, transport.DialContext), pooled: true, http1Only: true}
			}
			return egressObservedTransport{base: netproxy.WrapAppleTransport(transport, transport.DialContext), pooled: true, http1Pool: h1Pool}
		}
		if http1Only {
			return egressObservedTransport{base: pooledRoundTripper{transport: transport}, pooled: true, http1Only: true}
		}
		return egressObservedTransport{base: transport, pooled: true, http1Pool: h1Pool}
	}
	if transport != nil && transport.DialTLSContext == nil {
		if isHTTP1OnlyTransport(transport) {
			return egressObservedTransport{base: netproxy.WrapAppleTransportHTTP1Only(transport, transport.DialContext), http1Only: true}
		}
		return observeEgressTransport(netproxy.WrapAppleTransport(transport, transport.DialContext))
	}
	return observeEgressTransport(transport)
}

func (c *familyConnection) close() {
	c.client.Close()
	if !c.pooledTransport && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	clear(c.creds.APSToken)
	if c.secrets.GSAAppSession != nil {
		c.secrets.GSAAppSession.Clear()
	}
	clear(c.secrets.GSTokens)
	c.secrets.DeviceIdentityToken = ""
}

func (s *Service) openFamily(ctx context.Context, accountID int64) (*familyConnection, error) {
	return s.openFamilyWithOptions(ctx, accountID, false)
}

func (s *Service) openFamilyWithOptions(ctx context.Context, accountID int64, allowRootCheckpoint bool) (*familyConnection, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !sameNativeAccount(account, account) {
		return nil, ErrAccountUnavailable
	}
	if !s.nativeProviderConfigured() || (s.headers == nil && s.sidecar == nil) {
		return nil, ErrAnisetteNotConfigured
	}
	session, err := s.repo.GetNativeSession(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAuthRequired
	}
	if err != nil {
		return nil, err
	}
	if s.cipher == nil {
		return nil, ErrAuthRequired
	}
	loginID := accountAppleLoginID(account)
	var (
		credentials    domain.NativeSessionSecrets
		rootCheckpoint bool
	)
	switch {
	case (session.Status == "authenticated" || session.Status == "expired") && strings.EqualFold(session.AppleID, loginID):
		if session.Status == "expired" && session.SessionCiphertext == "" {
			return nil, applenative.ErrNativeSessionExpired
		}
		credentials, err = s.cipher.DecryptNativeSession(accountID, session.SessionCiphertext, loginID)
		if err != nil || !strings.EqualFold(credentials.AppleID, loginID) {
			return nil, ErrAuthRequired
		}
	case allowRootCheckpoint &&
		session.Status == "delegate_failed" &&
		session.LastErrorCode == "ROOT_CHECKPOINT_PENDING" &&
		strings.EqualFold(session.AppleID, loginID) &&
		session.SessionCiphertext != "":
		credentials, err = s.cipher.DecryptNativeCheckpoint(accountID, session.SessionCiphertext, loginID)
		if err != nil || !strings.EqualFold(credentials.AppleID, loginID) {
			return nil, ErrAuthRequired
		}
		rootCheckpoint = true
	default:
		return nil, ErrAuthRequired
	}
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAuthRequired
	}
	if err != nil {
		return nil, err
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return nil, ErrAuthRequired
	}
	identifier, err := deviceIdentifier(identity.IdentifierB64)
	if err != nil {
		return nil, err
	}
	transport, err := s.familyTransport(account)
	if err != nil {
		return nil, err
	}
	pooled := s.isPooledFamilyTransport(transport)
	pushToken, err := s.apsPushToken(ctx, accountID, identity.APSTokenB64)
	if err != nil {
		if !pooled {
			transport.CloseIdleConnections()
		}
		return nil, err
	}
	headers, err := s.resolveAnisetteHeaders(ctx, accountID, identity, pushToken, transport)
	if err != nil {
		clear(pushToken)
		if !pooled {
			transport.CloseIdleConnections()
		}
		return nil, err
	}
	// 权威分区由已确认的服务主机决定；CHN/CN 注册国不等于贵州 cn 分区。
	nativeRegion := s.authoritativeRegionHint(ctx, accountID, credentials)
	if nativeRegion != "" {
		ctx = context.WithValue(ctx, nativeRegionContextKey{}, nativeRegion)
	}
	headers = s.accountDeviceHeaders(ctx, accountID, identity, headers)
	familyTimeout := s.cfg.NativeTimeout
	if familyTimeout < 30*time.Second {
		familyTimeout = 30 * time.Second
	}
	familyHTTP1Transport, err := s.familyTransportHTTP1(account)
	if err != nil {
		clear(pushToken)
		if !pooled {
			transport.CloseIdleConnections()
		}
		return nil, err
	}
	client := applenative.NewFamilyClient(s.familyHTTPTransport(familyHTTP1Transport), familyTimeout)
	if s.familyBagCache != nil {
		client.BagCache = s.familyBagCache
	}
	client.RefreshAnisette = func(callCtx context.Context) (map[string]string, error) {
		if nativeRegion != "" {
			callCtx = context.WithValue(callCtx, nativeRegionContextKey{}, nativeRegion)
		}
		pt, ptErr := s.apsPushToken(callCtx, accountID, identity.APSTokenB64)
		if ptErr != nil {
			return nil, ptErr
		}
		defer clear(pt)
		fresh, hErr := s.resolveAnisetteHeaders(callCtx, accountID, identity, pt, transport)
		if hErr != nil {
			return nil, hErr
		}
		return s.accountDeviceHeaders(callCtx, accountID, identity, fresh), nil
	}
	client.SeedAnisetteCache(headers, s.now())
	return &familyConnection{
		account: account, session: session, deviceCiphertext: device.DeviceCiphertext, device: identity, transport: transport, pooledTransport: pooled, rootCheckpoint: rootCheckpoint, secrets: credentials,
		client: client,
		creds: applenative.FamilyCredentials{
			AppleID: credentials.AppleID, ADSID: credentials.ADSID, DSID: credentials.DSID,
			MMEAuthToken: credentials.MMEAuthToken, ICloudToken: credentials.GSTokens[applenative.TokenICloud],
			FamilyToken: credentials.GSTokens[applenative.TokenFamily], DeviceID: identifier,
			AnisetteHeaders: headers, APSToken: pushToken,
		},
	}, nil
}

func (s *Service) refreshFamilyConnectionHeaders(ctx context.Context, conn *familyConnection) {
	if conn == nil || conn.client == nil || conn.client.RefreshAnisette == nil {
		return
	}
	if fresh, err := conn.client.RefreshAnisetteCached(ctx, false); err == nil && len(fresh) > 0 {
		conn.creds.AnisetteHeaders = fresh
	}
}

func (s *Service) familyConnectionError(ctx context.Context, conn *familyConnection, err error) error {
	// Never overwrite a live root GSA native session to status="expired" with
	// HasMMEToken=false/HasFamilyToken=false merely because a downstream Family
	// or HME sub-endpoint rejected the request. Root session expiration is only
	// persisted when GSA root recovery explicitly confirms root credentials are
	// invalid or require interactive action.
	return err
}

type familySnapshotGenerationRepository interface {
	GetApplePlusSnapshotGeneration(context.Context, int64) (int64, error)
	SaveFamilySnapshotForGeneration(context.Context, domain.FamilySnapshot, string, int64) error
}

type accountRoleSyncRepository interface {
	UpdateAccountRoleIfChanged(context.Context, int64, string) (bool, error)
}

func desiredAccountRoleFromSnapshot(snapshot domain.FamilySnapshot) string {
	switch {
	case snapshot.Organizer:
		return domain.AccountRolePrimary
	case snapshot.Member:
		return domain.AccountRoleMember
	default:
		// 非家庭成员时仅在库内当前为 member 时恢复为 primary（UpdateAccountRoleIfChanged 保证 primary 无变更）。
		return domain.AccountRolePrimary
	}
}

func (s *Service) familySnapshotGeneration(ctx context.Context, accountID int64) (int64, error) {
	if repo, ok := s.repo.(familySnapshotGenerationRepository); ok {
		return repo.GetApplePlusSnapshotGeneration(ctx, accountID)
	}
	return 0, nil
}

func (s *Service) saveFamilySnapshot(ctx context.Context, account domain.Account, snapshot domain.FamilySnapshot, generation int64) (FamilyStatus, error) {
	snapshot = s.enrichFamilyMembers(ctx, snapshot)
	snapshot.AccountID = account.ID
	var err error
	if repo, ok := s.repo.(familySnapshotGenerationRepository); ok {
		err = repo.SaveFamilySnapshotForGeneration(ctx, snapshot, accountAppleLoginID(account), generation)
	} else {
		err = s.repo.SaveFamilySnapshotForIdentity(ctx, snapshot, accountAppleLoginID(account))
	}
	if err != nil {
		return FamilyStatus{}, err
	}
	s.notifyRuntimePlanChanged(account.ID)
	if snapshot.StorageKnown && !snapshot.Organizer {
		synced := store.FamilyStorageSourcePersonal
		if snapshot.Member && snapshot.StorageParticipating && snapshot.StorageEnabled {
			synced = store.FamilyStorageSourceShared
		}
		s.syncStorageSourcePreference(ctx, account.ID, synced)
	}
	if roleRepo, ok := s.repo.(accountRoleSyncRepository); ok {
		targetRole := desiredAccountRoleFromSnapshot(snapshot)
		if changed, roleErr := roleRepo.UpdateAccountRoleIfChanged(ctx, account.ID, targetRole); roleErr != nil {
			slog.WarnContext(ctx, "family_account_role_sync_failed",
				"account_id", account.ID, "target_role", targetRole, "error", roleErr)
		} else if changed {
			slog.InfoContext(ctx, "family_account_role_synced",
				"account_id", account.ID, "target_role", targetRole,
				"member", snapshot.Member, "organizer", snapshot.Organizer)
		}
	}
	return s.GetFamilyStatus(ctx, account.ID)
}

type OverviewItem struct {
	Capabilities             *FamilyCapabilities `json:"capabilities,omitempty"`
	FamilyGroupKey           string              `json:"family_group_key"`
	FamilyOrganizerAccountID int64               `json:"family_organizer_account_id,omitempty"`
	FamilyOrganizerEmail     string              `json:"family_organizer_email,omitempty"`
	FamilyMembersCount       int                 `json:"family_members_count,omitempty"`
	StorageTotalBytes        int64               `json:"storage_total_bytes"`
	StorageUsedBytes         *int64              `json:"storage_used_bytes"`
	StorageSource            string              `json:"storage_source,omitempty"`
	StorageSourceLabel       string              `json:"storage_source_label,omitempty"`
	StorageSourceLabelEN     string              `json:"storage_source_label_en,omitempty"`
	CanSwitchStorageSource   bool                `json:"can_switch_storage_source"`
	MembershipStatus         string              `json:"membership_status"`
	AccountRole              string              `json:"account_role"`
	AccountID                int64               `json:"account_id"`
	Name                     string              `json:"name"`
	Email                    string              `json:"email"`
	Enabled                  bool                `json:"enabled"`
	ProxyEnabled             bool                `json:"proxy_enabled"`
	NativeStatus             string              `json:"native_status"`
	StoreCurrency            string              `json:"store_currency,omitempty"`
	StoreFrontPrefix         string              `json:"store_front_prefix,omitempty"`
	MarketCode               string              `json:"market_code,omitempty"`
	MarketLabel              string              `json:"market_label,omitempty"`
	Region                   string              `json:"region,omitempty"`
	RegionLabel              string              `json:"region_label,omitempty"`
	Snapshot                 *Snapshot           `json:"snapshot"`
}

type Overview struct {
	Summary store.FamilyOverviewCounts `json:"summary"`
	Items   []OverviewItem             `json:"items"`
	Total   int                        `json:"total"`
	Limit   int                        `json:"limit"`
	Offset  int                        `json:"offset"`
}

func (s *Service) overviewMemberLinks(ctx context.Context, accounts []store.FamilyOverviewRow) (map[string]domain.FamilyMember, error) {
	repo, ok := s.repo.(interface {
		FamilyMemberLinks(context.Context, []string) (map[string]domain.FamilyMember, error)
	})
	if !ok {
		return nil, nil
	}
	var logins []string
	seen := make(map[string]struct{})
	for _, row := range accounts {
		if row.Snapshot != nil {
			for _, member := range row.Snapshot.Members {
				login := domain.NormalizeEmail(member.AppleID)
				if login == "" {
					continue
				}
				if _, exists := seen[login]; exists {
					continue
				}
				seen[login] = struct{}{}
				logins = append(logins, login)
			}
		}
	}
	if len(logins) == 0 {
		return nil, nil
	}
	return repo.FamilyMemberLinks(ctx, logins)
}

func (s *Service) ListFamilyOverview(ctx context.Context, q, role string, limit, offset int) (Overview, error) {
	if limit <= 0 || limit > 1000 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	accounts, total, err := s.repo.ListFamilyOverview(ctx, q, role, limit, offset)
	if err != nil {
		return Overview{}, err
	}
	ttl := s.cfg.FamilyCacheTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	summary, err := s.repo.FamilyOverviewCounts(ctx, s.now().Add(-ttl))
	if err != nil {
		return Overview{}, err
	}
	organizerIndex, err := s.buildLocalOrganizerIndex(ctx, nil)
	if err != nil {
		return Overview{}, err
	}
	ids := make([]int64, 0, len(accounts))
	for _, row := range accounts {
		ids = append(ids, row.AccountID)
	}
	reader, err := s.marketReaderFor(ctx, ids)
	if err != nil {
		return Overview{}, err
	}
	links, err := s.overviewMemberLinks(ctx, accounts)
	if err != nil {
		return Overview{}, err
	}
	allowed, _ := ctx.Value(familyIdentityVisibilityKey{}).(func(int64) bool)
	result := Overview{Summary: summary, Items: make([]OverviewItem, 0, len(accounts)), Total: total, Limit: limit, Offset: offset}
	for _, account := range accounts {
		current := domain.Account{ID: account.AccountID, AccountRole: account.AccountRole, Enabled: account.Enabled}
		var plus PlusOverview
		plus.StoreSession.Status = account.StoreStatus
		if account.CurrentPlusJSON != "" {
			var compact compactPlusSnapshot
			if json.Unmarshal([]byte(account.CurrentPlusJSON), &compact) == nil {
				plus.Storage, plus.Subscription = compact.Storage, compact.Subscription
			}
		}
		market := s.resolveMarketFrom(ctx, account.AccountID, &account, reader)
		regionInfo := verifiedFamilyRegion{Partition: market.Partition}
		item := OverviewItem{AccountID: account.AccountID, Name: account.Name, Email: account.Email, Enabled: account.Enabled,
			AccountRole:      savedFamilyRole(current.AccountRole),
			ProxyEnabled:     account.ProxyEnabled,
			NativeStatus:     account.NativeStatus,
			StoreCurrency:    market.Currency,
			StoreFrontPrefix: market.StoreFrontPrefix,
			MarketCode:       market.CountryCode,
			MarketLabel:      market.MarketLabel(),
			Region:           regionInfo.Partition,
			RegionLabel:      regionInfo.ShortLabel()}
		item.MembershipStatus = "not_joined"
		if account.Snapshot != nil {
			rawSnap := account.Snapshot
			snapshot := *rawSnap
			if links == nil {
				snapshot = s.enrichFamilyMembers(ctx, snapshot)
			} else {
				snapshot.Members = domain.NormalizeFamilyMembers(snapshot.Members)
				for i := range snapshot.Members {
					member := &snapshot.Members[i]
					link := links[member.AppleID]
					member.LocalAccountID, member.LocalRole = link.LocalAccountID, link.LocalRole
				}
			}
			snapshot.FamilyGroupKey = familyGroupKey(snapshot, account.LoginID)
			snapshot = familySnapshotForViewer(snapshot, allowed)
			if snapshot.Member || snapshot.Organizer {
				item.MembershipStatus = snapshot.MembershipStatus
				item.FamilyGroupKey = snapshot.FamilyGroupKey
				item.FamilyMembersCount = max(snapshot.MembersCount, len(snapshot.Members))
				item.StorageTotalBytes = max(account.StorageTotalBytes, snapshot.StorageTotalBytes)
				item.StorageUsedBytes = snapshot.StorageUsedBytes
				item.StorageSource = snapshot.StorageSource
				item.StorageSourceLabel = snapshot.StorageSourceLabel
				item.StorageSourceLabelEN = snapshot.StorageSourceLabelEN
				item.CanSwitchStorageSource = snapshot.CanSwitchStorageSource
				if snapshot.Member && !snapshot.Organizer {
					if org, ok := organizerIndex.matchOrganizerForEmails(item.FamilyGroupKey, account.Email, account.LoginID); ok && org.accountID != account.AccountID {
						if item.FamilyGroupKey == "" {
							item.FamilyGroupKey = org.groupKey
						}
						if item.FamilyMembersCount == 0 {
							item.FamilyMembersCount = org.membersCount
						}
						item.FamilyOrganizerAccountID, item.FamilyOrganizerEmail = applyOrganizerVisibility(org.accountID, org.email, allowed)
					} else if extEmail := externalOrganizerEmail(rawSnap); extEmail != "" {
						item.FamilyOrganizerAccountID, item.FamilyOrganizerEmail = applyOrganizerVisibility(0, extEmail, allowed)
					}
				}
			}
			item.Snapshot = &Snapshot{FamilySnapshot: &snapshot, Stale: s.now().Sub(snapshot.CheckedAt) > ttl}
		}
		if item.MembershipStatus == "not_joined" {
			if org, ok := organizerIndex.matchOrganizerForEmails("", account.Email, account.LoginID); ok && org.accountID != account.AccountID && canFallbackToOrganizerMember(account.Snapshot, org.checkedAt) {
				item.MembershipStatus = "member"
				item.FamilyGroupKey = org.groupKey
				item.FamilyMembersCount = org.membersCount
				item.FamilyOrganizerAccountID, item.FamilyOrganizerEmail = applyOrganizerVisibility(org.accountID, org.email, allowed)
			}
		}
		var family *domain.FamilySnapshot
		if item.Snapshot != nil {
			family = item.Snapshot.FamilySnapshot
		}
		item.Capabilities = calculateFamilyCapabilitiesWithCapacity(current, item.NativeStatus, family, plus, organizerIndex.capacity)
		result.Items = append(result.Items, item)
	}
	return result, nil
}
