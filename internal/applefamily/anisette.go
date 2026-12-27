package applefamily

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
)

const (
	maxPooledAnisetteClients           = 64
	anisetteClientInfoTTL              = time.Hour
	defaultAnisetteReprovisionWindow   = 24 * time.Hour
	defaultAnisetteReprovisionLimit    = 2
	defaultAnisetteSaveFailBaseBackoff = 30 * time.Second
	maxAnisetteSaveFailBackoff         = 10 * time.Minute
	anisetteSaveFailPruneInterval      = time.Hour
	anisetteSaveFailFastPruneInterval  = time.Minute
	anisetteSaveFailPruneThreshold     = 64
)

var ErrAnisetteReprovisionRateLimited = errors.New("ANISETTE_REPROVISION_RATE_LIMITED")

type anisetteAccountIDContextKey struct{}

// WithAnisetteAccountID 在上下文中附加账号 ID，供远程 Anisette Re-Provision 频控与观测钩子识别归属账号。
func WithAnisetteAccountID(ctx context.Context, accountID int64) context.Context {
	if ctx == nil || accountID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, anisetteAccountIDContextKey{}, accountID)
}

func anisetteAccountIDFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	if id, ok := ctx.Value(anisetteAccountIDContextKey{}).(int64); ok && id > 0 {
		return id
	}
	return 0
}

// AnisetteReprovisionEvent 描述一次远程 Anisette Re-Provision 决策与执行结果。
type AnisetteReprovisionEvent struct {
	AccountID int64
	DeviceKey string
	Endpoint  string
	Reason    string
	Allowed   bool
	Err       error
	At        time.Time
}

// AnisetteReprovisionLimiter 为账号级/设备级 Re-Provision 频控守卫的可选注入接口（如对接持久化表）。
type AnisetteReprovisionLimiter interface {
	AllowReprovision(ctx context.Context, accountID int64, deviceKey string, reason string, now time.Time) error
}

// AnisetteReprovisionObserver 为 Re-Provision 行为审计/持久化的可选观测钩子。
type AnisetteReprovisionObserver interface {
	ObserveReprovision(ctx context.Context, event AnisetteReprovisionEvent)
}

type anisetteReprovisionLimiterFunc func(ctx context.Context, accountID int64, deviceKey string, reason string, now time.Time) error

func (f anisetteReprovisionLimiterFunc) AllowReprovision(ctx context.Context, accountID int64, deviceKey string, reason string, now time.Time) error {
	return f(ctx, accountID, deviceKey, reason, now)
}

type anisetteReprovisionObserverFunc func(ctx context.Context, event AnisetteReprovisionEvent)

func (f anisetteReprovisionObserverFunc) ObserveReprovision(ctx context.Context, event AnisetteReprovisionEvent) {
	f(ctx, event)
}

type anisetteClientKey struct {
	server    string
	transport any
}

type anisettePooledClient struct {
	client   *applenative.AnisetteClient
	lastUsed time.Time
}

type cachedAnisetteInfo struct {
	info      string
	userAgent string
	expires   time.Time
}

type anisetteSaveFailState struct {
	failures   int
	retryUntil time.Time
}

type RemoteAnisetteHeaders struct {
	servers             []string
	timeout             time.Duration
	mu                  sync.Mutex
	now                 func() time.Time
	clients             map[anisetteClientKey]*anisettePooledClient
	clientInfo          map[string]cachedAnisetteInfo
	reprovisionLimit    int
	reprovisionWindow   time.Duration
	reprovisionHistory  map[string][]time.Time
	saveFailStates      map[string]anisetteSaveFailState
	lastSaveFailPrune   time.Time
	reprovisionLimiter  AnisetteReprovisionLimiter
	reprovisionObserver AnisetteReprovisionObserver
}

func NewRemoteAnisetteHeaders(servers []string, timeout time.Duration) *RemoteAnisetteHeaders {
	return &RemoteAnisetteHeaders{
		servers:            slices.Clone(servers),
		timeout:            timeout,
		now:                time.Now,
		clients:            make(map[anisetteClientKey]*anisettePooledClient),
		clientInfo:         make(map[string]cachedAnisetteInfo),
		reprovisionLimit:   defaultAnisetteReprovisionLimit,
		reprovisionWindow:  defaultAnisetteReprovisionWindow,
		reprovisionHistory: make(map[string][]time.Time),
		saveFailStates:     make(map[string]anisetteSaveFailState),
	}
}

// SetReprovisionLimiter 注入外部持久化的 Re-Provision 频控守卫（传 nil 时回退内置 24h/2次内存守卫）。
func (p *RemoteAnisetteHeaders) SetReprovisionLimiter(limiter AnisetteReprovisionLimiter) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.reprovisionLimiter = limiter
	p.mu.Unlock()
}

// SetReprovisionObserver 注入 Re-Provision 审计观测钩子。
func (p *RemoteAnisetteHeaders) SetReprovisionObserver(observer AnisetteReprovisionObserver) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.reprovisionObserver = observer
	p.mu.Unlock()
}

// SetReprovisionPolicy 配置内置 Re-Provision 冷却窗口与次数上限（默认 24h 内 2 次）。
func (p *RemoteAnisetteHeaders) SetReprovisionPolicy(limit int, window time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if limit > 0 {
		p.reprovisionLimit = limit
	} else {
		p.reprovisionLimit = defaultAnisetteReprovisionLimit
	}
	if window > 0 {
		p.reprovisionWindow = window
	} else {
		p.reprovisionWindow = defaultAnisetteReprovisionWindow
	}
	p.mu.Unlock()
}

func isConfirmedAnisetteUnprovisioned(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, applenative.ErrAnisetteUnprovisioned) {
		return true
	}
	return strings.Contains(err.Error(), "-45061")
}

func (p *RemoteAnisetteHeaders) reprovisionScopeKey(accountID int64, deviceKey string) string {
	if accountID > 0 {
		return "acct:" + strconv.FormatInt(accountID, 10)
	}
	return "dev:" + deviceKey
}

func (p *RemoteAnisetteHeaders) pruneSaveFailStatesLocked(now time.Time, excludeKey string) {
	if len(p.saveFailStates) == 0 {
		return
	}
	interval := anisetteSaveFailPruneInterval
	if len(p.saveFailStates) > anisetteSaveFailPruneThreshold {
		interval = anisetteSaveFailFastPruneInterval
	}
	if !p.lastSaveFailPrune.IsZero() && now.Sub(p.lastSaveFailPrune) < interval {
		return
	}
	for k, existing := range p.saveFailStates {
		if k == excludeKey {
			continue
		}
		if existing.retryUntil.IsZero() || now.Sub(existing.retryUntil) >= defaultAnisetteReprovisionWindow {
			delete(p.saveFailStates, k)
		}
	}
	p.lastSaveFailPrune = now
}

func (p *RemoteAnisetteHeaders) checkSaveFailBackoff(scopeKey string, now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneSaveFailStatesLocked(now, scopeKey)
	st, ok := p.saveFailStates[scopeKey]
	if !ok {
		return nil
	}
	if !st.retryUntil.IsZero() && now.Before(st.retryUntil) {
		return wrapRetryAfterSentinel(ErrAnisetteReprovisionRateLimited, st.retryUntil.Sub(now))
	}
	// 超过 24h 窗口的陈旧退避记录顺手回收，短期退避保留 failures 计数以便连续失败指数退避。
	if st.retryUntil.IsZero() || now.Sub(st.retryUntil) >= defaultAnisetteReprovisionWindow {
		delete(p.saveFailStates, scopeKey)
	}
	return nil
}

func (p *RemoteAnisetteHeaders) recordSaveFail(scopeKey string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.saveFailStates == nil {
		p.saveFailStates = make(map[string]anisetteSaveFailState)
	}
	p.pruneSaveFailStatesLocked(now, scopeKey)
	st := p.saveFailStates[scopeKey]
	st.failures++
	backoff := defaultAnisetteSaveFailBaseBackoff
	if shift := st.failures - 1; shift > 0 {
		if shift > 6 {
			backoff = maxAnisetteSaveFailBackoff
		} else {
			backoff = defaultAnisetteSaveFailBaseBackoff << shift
			if backoff <= 0 || backoff > maxAnisetteSaveFailBackoff {
				backoff = maxAnisetteSaveFailBackoff
			}
		}
	}
	st.retryUntil = now.Add(backoff)
	p.saveFailStates[scopeKey] = st
}

func (p *RemoteAnisetteHeaders) clearSaveFail(scopeKey string) {
	p.mu.Lock()
	delete(p.saveFailStates, scopeKey)
	p.mu.Unlock()
}

func (p *RemoteAnisetteHeaders) allowReprovisionMemory(accountID int64, deviceKey string, limit int, window time.Duration, now time.Time) error {
	if limit <= 0 {
		limit = defaultAnisetteReprovisionLimit
	}
	if window <= 0 {
		window = defaultAnisetteReprovisionWindow
	}
	scopeKey := p.reprovisionScopeKey(accountID, deviceKey)
	cutoff := now.Add(-window)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reprovisionHistory == nil {
		p.reprovisionHistory = make(map[string][]time.Time)
	}
	history := p.reprovisionHistory[scopeKey]
	filtered := history[:0]
	for _, ts := range history {
		if ts.After(cutoff) {
			filtered = append(filtered, ts)
		}
	}
	if len(filtered) >= limit {
		p.reprovisionHistory[scopeKey] = append([]time.Time(nil), filtered...)
		retryAfter := reprovisionRetryAfter(filtered, limit, window, now)
		return wrapRetryAfterSentinel(ErrAnisetteReprovisionRateLimited, retryAfter)
	}
	filtered = append(filtered, now)
	p.reprovisionHistory[scopeKey] = append([]time.Time(nil), filtered...)
	return nil
}

func (p *RemoteAnisetteHeaders) allowReprovision(ctx context.Context, accountID int64, deviceKey, reason string) error {
	now := p.clock()
	p.mu.Lock()
	limiter := p.reprovisionLimiter
	limit := p.reprovisionLimit
	window := p.reprovisionWindow
	p.mu.Unlock()

	if limiter != nil {
		return limiter.AllowReprovision(ctx, accountID, deviceKey, reason, now)
	}
	return p.allowReprovisionMemory(accountID, deviceKey, limit, window, now)
}

func (p *RemoteAnisetteHeaders) observeReprovision(ctx context.Context, event AnisetteReprovisionEvent) {
	if p == nil {
		return
	}
	p.mu.Lock()
	observer := p.reprovisionObserver
	p.mu.Unlock()
	if observer != nil {
		observer.ObserveReprovision(ctx, event)
	}
}

func (p *RemoteAnisetteHeaders) clock() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

// Close releases pooled HTTP connections retained across Headers requests.
func (p *RemoteAnisetteHeaders) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	clients := p.clients
	p.clients = make(map[anisetteClientKey]*anisettePooledClient)
	p.clientInfo = make(map[string]cachedAnisetteInfo)
	p.mu.Unlock()
	for _, entry := range clients {
		entry.client.Close()
	}
}

func anisetteServerTransport(server string, transport http.RoundTripper) http.RoundTripper {
	if config.IsPrivateAnisetteHost(server) {
		return nil
	}
	return transport
}

func (p *RemoteAnisetteHeaders) open(server string, transport http.RoundTripper) (*applenative.AnisetteClient, error) {
	return applenative.NewAnisetteClient(server, anisetteServerTransport(server, transport), transport, p.timeout)
}

func (p *RemoteAnisetteHeaders) acquireHeaderClient(server string, transport http.RoundTripper) (*applenative.AnisetteClient, error) {
	st := anisetteServerTransport(server, transport)
	if st != nil && !reflect.TypeOf(st).Comparable() {
		return applenative.NewAnisetteClient(server, st, nil, p.timeout)
	}
	key := anisetteClientKey{server: server, transport: st}
	now := p.clock()
	p.mu.Lock()
	if p.clients == nil {
		p.clients = make(map[anisetteClientKey]*anisettePooledClient)
	}
	if entry, ok := p.clients[key]; ok {
		entry.lastUsed = now
		p.mu.Unlock()
		return entry.client, nil
	}
	p.mu.Unlock()

	created, err := applenative.NewAnisetteClient(server, st, nil, p.timeout)
	if err != nil {
		return nil, err
	}
	var evicted *applenative.AnisetteClient
	p.mu.Lock()
	if existing, ok := p.clients[key]; ok {
		existing.lastUsed = now
		p.mu.Unlock()
		created.Close()
		return existing.client, nil
	}
	if len(p.clients) >= maxPooledAnisetteClients {
		var oldestKey anisetteClientKey
		var oldestTime time.Time
		first := true
		for k, v := range p.clients {
			if first || v.lastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.lastUsed
				first = false
			}
		}
		if !first {
			evicted = p.clients[oldestKey].client
			delete(p.clients, oldestKey)
		}
	}
	p.clients[key] = &anisettePooledClient{client: created, lastUsed: now}
	p.mu.Unlock()
	if evicted != nil {
		evicted.Close()
	}
	return created, nil
}

func (p *RemoteAnisetteHeaders) initClient(ctx context.Context, server string, client *applenative.AnisetteClient) error {
	now := p.clock()
	p.mu.Lock()
	if p.clientInfo == nil {
		p.clientInfo = make(map[string]cachedAnisetteInfo)
	}
	cached, ok := p.clientInfo[server]
	if ok && !now.Before(cached.expires) {
		delete(p.clientInfo, server)
		ok = false
	}
	p.mu.Unlock()
	if ok && cached.info != "" {
		client.SetCachedClientInfo(cached.info, cached.userAgent, time.Now().Add(anisetteClientInfoTTL))
		return nil
	}
	// Clear any stale client-local cache if RemoteAnisetteHeaders clock advanced past TTL.
	if info, _, _ := client.CachedClientInfo(); info != "" {
		client.SetCachedClientInfo(info, "", time.Unix(1, 0))
	}
	if err := client.Init(ctx); err != nil {
		return err
	}
	info, ua, _ := client.CachedClientInfo()
	if info != "" {
		p.mu.Lock()
		p.clientInfo[server] = cachedAnisetteInfo{
			info:      info,
			userAgent: ua,
			expires:   p.clock().Add(anisetteClientInfoTTL),
		}
		p.mu.Unlock()
	}
	return nil
}

func anisetteDevice(identity domain.NativeDeviceSecrets) (applenative.AnisetteDevice, error) {
	identifier, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	if err != nil || len(identifier) != 16 {
		return applenative.AnisetteDevice{}, ErrAuthRequired
	}
	adi, err := base64.StdEncoding.DecodeString(identity.AdiPBB64)
	if err != nil {
		return applenative.AnisetteDevice{}, ErrAuthRequired
	}
	return applenative.AnisetteDevice{Identifier: identifier, AdiPB: adi, SerialNumber: identity.SerialNumber}, nil
}

func (p *RemoteAnisetteHeaders) Headers(ctx context.Context, accountID int64, identity domain.NativeDeviceSecrets, transport http.RoundTripper) (map[string]string, error) {
	if accountID > 0 {
		ctx = WithAnisetteAccountID(ctx, accountID)
	}
	if !slices.Contains(p.servers, identity.AnisetteServer) {
		return nil, ErrAnisetteNotConfigured
	}
	device, err := anisetteDevice(identity)
	if err != nil {
		return nil, err
	}
	client, err := p.acquireHeaderClient(identity.AnisetteServer, transport)
	if err != nil {
		return nil, ErrAnisetteNotConfigured
	}
	if err := p.initClient(ctx, identity.AnisetteServer, client); err != nil {
		return nil, err
	}
	return client.Headers(ctx, device)
}

func (p *RemoteAnisetteHeaders) ensure(ctx context.Context, identity domain.NativeDeviceSecrets, transport http.RoundTripper, save func(domain.NativeDeviceSecrets) error) (domain.NativeDeviceSecrets, map[string]string, error) {
	if len(p.servers) == 0 {
		return identity, nil, ErrAnisetteNotConfigured
	}
	if identity.IdentifierB64 == "" {
		// Service.ensureDevice supplies an identity published through peer checks.
		return identity, nil, ErrAuthRequired
	}
	device, err := anisetteDevice(identity)
	if err != nil {
		return identity, nil, err
	}
	accountID := anisetteAccountIDFromContext(ctx)
	deviceKey := applenative.DeriveDeviceProfileKey(device.Identifier)

	// 已有 AdiPB 时严禁因网络超时、502/503、连接异常或切服而清空 AdiPB 触发静默 Re-Provision。
	// 仅在绑定服务器明确返回 ErrAnisetteUnprovisioned / -45061 且通过频控守卫时才允许重置。
	if len(device.AdiPB) > 0 {
		if err := ctx.Err(); err != nil {
			return identity, nil, err
		}
		endpoint := identity.AnisetteServer
		if endpoint == "" {
			endpoint = p.servers[0]
		} else if !slices.Contains(p.servers, endpoint) {
			return identity, nil, ErrAnisetteNotConfigured
		}

		pooled, openErr := p.acquireHeaderClient(endpoint, transport)
		if openErr != nil {
			return identity, nil, openErr
		}
		if initErr := p.initClient(ctx, endpoint, pooled); initErr != nil {
			return identity, nil, initErr
		}
		headers, hdrErr := pooled.Headers(ctx, device)
		if hdrErr == nil {
			return identity, headers, nil
		}
		if !isConfirmedAnisetteUnprovisioned(hdrErr) {
			return identity, nil, hdrErr
		}

		scopeKey := p.reprovisionScopeKey(accountID, deviceKey)
		reason := "unprovisioned_45061"
		if backoffErr := p.checkSaveFailBackoff(scopeKey, p.clock()); backoffErr != nil {
			p.observeReprovision(ctx, AnisetteReprovisionEvent{
				AccountID: accountID,
				DeviceKey: deviceKey,
				Endpoint:  endpoint,
				Reason:    reason,
				Allowed:   false,
				Err:       backoffErr,
				At:        p.clock(),
			})
			return identity, nil, backoffErr
		}
		if limitErr := p.allowReprovision(ctx, accountID, deviceKey, reason); limitErr != nil {
			p.observeReprovision(ctx, AnisetteReprovisionEvent{
				AccountID: accountID,
				DeviceKey: deviceKey,
				Endpoint:  endpoint,
				Reason:    reason,
				Allowed:   false,
				Err:       limitErr,
				At:        p.clock(),
			})
			return identity, nil, limitErr
		}

		client, err := p.open(endpoint, transport)
		if err != nil {
			p.observeReprovision(ctx, AnisetteReprovisionEvent{
				AccountID: accountID,
				DeviceKey: deviceKey,
				Endpoint:  endpoint,
				Reason:    reason,
				Allowed:   true,
				Err:       err,
				At:        p.clock(),
			})
			return identity, nil, err
		}
		defer client.Close()

		var saveErr error
		var savedIdentity bool
		headers, reprovErr := p.reprovisionWithClient(ctx, client, endpoint, identity, device, func(updated domain.NativeDeviceSecrets) error {
			if err := save(updated); err != nil {
				saveErr = err
				return err
			}
			savedIdentity = true
			identity = updated
			device, err = anisetteDevice(updated)
			if err != nil {
				saveErr = err
			}
			return err
		})
		if saveErr != nil {
			p.recordSaveFail(scopeKey, p.clock())
		} else if savedIdentity || reprovErr == nil {
			p.clearSaveFail(scopeKey)
		}
		finalErr := saveErr
		if finalErr == nil {
			finalErr = reprovErr
		}
		p.observeReprovision(ctx, AnisetteReprovisionEvent{
			AccountID: accountID,
			DeviceKey: deviceKey,
			Endpoint:  endpoint,
			Reason:    reason,
			Allowed:   true,
			Err:       finalErr,
			At:        p.clock(),
		})
		if finalErr != nil {
			return identity, nil, finalErr
		}
		return identity, headers, nil
	}

	if err := ctx.Err(); err != nil {
		return identity, nil, err
	}
	servers := slices.Clone(p.servers)
	if i := slices.Index(servers, identity.AnisetteServer); i > 0 {
		servers[0], servers[i] = servers[i], servers[0]
	}
	scopeKey := p.reprovisionScopeKey(accountID, deviceKey)
	reason := "first_provision"
	initialEndpoint := servers[0]

	if backoffErr := p.checkSaveFailBackoff(scopeKey, p.clock()); backoffErr != nil {
		p.observeReprovision(ctx, AnisetteReprovisionEvent{
			AccountID: accountID,
			DeviceKey: deviceKey,
			Endpoint:  initialEndpoint,
			Reason:    reason,
			Allowed:   false,
			Err:       backoffErr,
			At:        p.clock(),
		})
		return identity, nil, backoffErr
	}
	if limitErr := p.allowReprovision(ctx, accountID, deviceKey, reason); limitErr != nil {
		p.observeReprovision(ctx, AnisetteReprovisionEvent{
			AccountID: accountID,
			DeviceKey: deviceKey,
			Endpoint:  initialEndpoint,
			Reason:    reason,
			Allowed:   false,
			Err:       limitErr,
			At:        p.clock(),
		})
		return identity, nil, limitErr
	}

	attemptedEndpoint := initialEndpoint
	var finalErr error
	defer func() {
		p.observeReprovision(ctx, AnisetteReprovisionEvent{
			AccountID: accountID,
			DeviceKey: deviceKey,
			Endpoint:  attemptedEndpoint,
			Reason:    reason,
			Allowed:   true,
			Err:       finalErr,
			At:        p.clock(),
		})
	}()

	var lastErr error
	for _, endpoint := range servers {
		if err := ctx.Err(); err != nil {
			finalErr = err
			return identity, nil, err
		}
		attemptedEndpoint = endpoint
		client, err := p.open(endpoint, transport)
		if err != nil {
			lastErr = err
			continue
		}
		var saveErr error
		var savedIdentity bool
		headers, fetchErr := p.reprovisionWithClient(ctx, client, endpoint, identity, device, func(updated domain.NativeDeviceSecrets) error {
			if err := save(updated); err != nil {
				saveErr = err
				return err
			}
			savedIdentity = true
			identity = updated
			device, err = anisetteDevice(updated)
			if err != nil {
				saveErr = err
			}
			return err
		})
		client.Close()
		if saveErr != nil {
			p.recordSaveFail(scopeKey, p.clock())
			finalErr = saveErr
			return identity, nil, saveErr
		}
		if fetchErr == nil {
			p.clearSaveFail(scopeKey)
			finalErr = nil
			return identity, headers, nil
		}
		if savedIdentity {
			// Provision 已成功落库并推进 CAS 版本，禁止切备用节点再次 Provision 覆盖新身份；
			// 立即终止切服，保留已落库身份并透传取头错误。
			p.clearSaveFail(scopeKey)
			finalErr = fetchErr
			return identity, nil, fetchErr
		}
		lastErr = fetchErr
	}
	if errors.Is(lastErr, applenative.ErrAnisetteEnvMismatch) {
		finalErr = lastErr
		return identity, nil, lastErr
	}
	finalErr = applenative.ErrAnisetteFailed
	return identity, nil, applenative.ErrAnisetteFailed
}

func (p *RemoteAnisetteHeaders) reprovisionWithClient(ctx context.Context, client *applenative.AnisetteClient, endpoint string, identity domain.NativeDeviceSecrets, device applenative.AnisetteDevice, save func(domain.NativeDeviceSecrets) error) (map[string]string, error) {
	if err := p.initClient(ctx, endpoint, client); err != nil {
		return nil, err
	}
	device.AdiPB = nil
	adi, err := client.Provision(ctx, device)
	if err != nil {
		return nil, err
	}
	identity.AdiPBB64 = base64.StdEncoding.EncodeToString(adi)
	identity.AnisetteServer = endpoint
	if err := save(identity); err != nil {
		return nil, err
	}
	device.AdiPB = adi
	return client.Headers(ctx, device)
}
