package applefamily

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

var (
	ErrCrossRegionSensitiveBlocked = errors.New("CROSS_REGION_SENSITIVE_BLOCKED")
	ErrDatacenterSensitiveBlocked  = errors.New("DATACENTER_SENSITIVE_BLOCKED")
	ErrProxyGeoNotReady            = errors.New("PROXY_GEO_NOT_READY")
)

const (
	proxyGeoProbeTimeout   = 6 * time.Second
	proxyDNSProbeTimeout   = 2500 * time.Millisecond
	proxyGeoMaxBodyBytes   = 64 << 10
	proxyGeoDefaultPrimary = "https://ipwho.is/"
	proxyGeoDefaultBackup  = "https://ipinfo.io/json"
	proxyDNSProbeEndpoint  = "https://edns.ip-api.com/json"
	proxyGeoSweepInterval  = 6 * time.Hour
	proxyGeoProfileMaxAge  = 12 * time.Hour
	proxyGeoAccountTimeout = 10 * time.Second
)

type proxyEgressProfileRepository interface {
	UpsertAccountProxyEgressProfile(ctx context.Context, profile domain.ProxyEgressProfile) error
	GetAccountProxyEgressProfile(ctx context.Context, accountID int64) (domain.ProxyEgressProfile, error)
	ListAccountProxyEgressProfiles(ctx context.Context) ([]domain.ProxyEgressProfile, error)
}

type proxyEgressProfileDeleteRepository interface {
	DeleteAccountProxyEgressProfile(ctx context.Context, accountID int64) error
}

type conditionalProxyEgressProfileRepository interface {
	UpsertAccountProxyEgressProfileIfProxyUnchanged(ctx context.Context, profile domain.ProxyEgressProfile, guard domain.ProxyEgressProfileGuard) (bool, error)
}

type proxyGeoFetcher func(ctx context.Context, proxy netproxy.Config, endpoint string) (int, []byte, error)

func proxyGeoConfigRevision(account domain.Account, proxy netproxy.Config) string {
	h := sha256.New()
	fmt.Fprintf(h, "proxy-geo/v1\x00%d\x00%s\x00%d\x00", account.ID, account.LoginID(), proxyRevision(account))
	if account.Proxy != nil {
		fmt.Fprintf(h, "%t\x00%s\x00%s\x00", account.Proxy.Enabled, account.Proxy.EndpointCiphertext, account.Proxy.UpstreamCiphertext)
	}
	// Endpoint and Upstream include proxy authentication data. The digest is
	// process-local comparison material and is never persisted or logged.
	fmt.Fprintf(h, "%s\x00%s", strings.TrimSpace(proxy.Endpoint), strings.TrimSpace(proxy.Upstream))
	return fmt.Sprintf("%x", h.Sum(nil))
}

func sameProxyGeoConfig(a, b netproxy.Config) bool {
	return strings.TrimSpace(a.Endpoint) == strings.TrimSpace(b.Endpoint) &&
		strings.TrimSpace(a.Upstream) == strings.TrimSpace(b.Upstream)
}

func (s *Service) proxyGeoPersistenceRevision(account domain.Account, proxy netproxy.Config) (string, bool) {
	if account.ID <= 0 {
		return "", false
	}
	if strings.TrimSpace(proxy.Endpoint) == "" {
		if account.Proxy != nil && account.Proxy.Enabled {
			return "", false
		}
		if strings.TrimSpace(netproxy.DefaultEgress().Endpoint) != "" {
			return "", false
		}
		return proxyGeoConfigRevision(account, proxy), true
	}
	if account.Proxy == nil || !account.Proxy.Enabled || strings.TrimSpace(account.Proxy.EndpointCiphertext) == "" {
		defaultEgress := netproxy.DefaultEgress()
		if (account.Proxy != nil && account.Proxy.Enabled) ||
			strings.TrimSpace(defaultEgress.Endpoint) == "" ||
			!sameProxyGeoConfig(defaultEgress, proxy) {
			return "", false
		}
		return proxyGeoConfigRevision(account, proxy), true
	}
	if s != nil && s.cipher != nil {
		configured, err := s.accountProxy(account)
		if err != nil || !sameProxyGeoConfig(configured, proxy) {
			return "", false
		}
	}
	return proxyGeoConfigRevision(account, proxy), true
}

func (s *Service) proxyGeoGeneration(accountID int64) uint64 {
	if s == nil || accountID <= 0 {
		return 0
	}
	s.antiBan.mu.Lock()
	defer s.antiBan.mu.Unlock()
	return s.antiBan.proxyGeoGen[accountID]
}

func (s *Service) bumpProxyGeoGeneration(accountID int64) uint64 {
	if s == nil || accountID <= 0 {
		return 0
	}
	s.antiBan.mu.Lock()
	defer s.antiBan.mu.Unlock()
	if s.antiBan.proxyGeoGen == nil {
		s.antiBan.proxyGeoGen = make(map[int64]uint64)
	}
	next := s.antiBan.proxyGeoGen[accountID] + 1
	s.antiBan.proxyGeoGen[accountID] = next
	delete(s.antiBan.proxyGeoInFlight, accountID)
	return next
}

func (s *Service) claimProxyGeoProbe(accountID int64) (uint64, bool) {
	s.antiBan.mu.Lock()
	defer s.antiBan.mu.Unlock()
	gen := s.antiBan.proxyGeoGen[accountID]
	if inFlightGen, running := s.antiBan.proxyGeoInFlight[accountID]; running && inFlightGen == gen {
		return 0, false
	}
	if s.antiBan.proxyGeoInFlight == nil {
		s.antiBan.proxyGeoInFlight = make(map[int64]uint64)
	}
	s.antiBan.proxyGeoInFlight[accountID] = gen
	return gen, true
}

func (s *Service) releaseProxyGeoProbe(accountID int64, gen uint64) {
	s.antiBan.mu.Lock()
	if cur, ok := s.antiBan.proxyGeoInFlight[accountID]; ok && cur == gen {
		delete(s.antiBan.proxyGeoInFlight, accountID)
	}
	s.antiBan.mu.Unlock()
}

func (s *Service) ProbeAccountProxyEgressAsync(accountID int64) {
	if s == nil || s.repo == nil || accountID <= 0 {
		return
	}
	gen, ok := s.claimProxyGeoProbe(accountID)
	if !ok {
		return
	}
	go s.probeClaimedProxyEgress(context.Background(), accountID, gen, false)
}

func (s *Service) probeClaimedProxyEgress(parent context.Context, accountID int64, gen uint64, staleOnly bool) {
	defer s.releaseProxyGeoProbe(accountID, gen)
	ctx, cancel := context.WithTimeout(parent, proxyGeoAccountTimeout)
	defer cancel()
	if ctx.Err() != nil || s.IsPanicStopActive(ctx) {
		return
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil || account.ID != accountID || !proxyGeoEligible(account) {
		return
	}
	if staleOnly {
		if profile, ok := s.getCurrentProxyEgressProfileForAccount(ctx, account); ok && !s.proxyGeoProfileStale(account, profile) {
			return
		}
	}
	proxy, err := s.accountProxy(account)
	if err != nil || strings.TrimSpace(proxy.Endpoint) == "" || ctx.Err() != nil || s.IsPanicStopActive(ctx) {
		return
	}
	ctx = context.WithValue(ctx, backgroundProxyGeoProbeKey{}, true)
	if _, err := s.ProbeProxyEgressProfile(ctx, account, proxy); err != nil && ctx.Err() == nil {
		slog.DebugContext(ctx, "proxy_egress_background_probe_failed", "account_id", accountID)
	}
}

func proxyGeoEligible(account domain.Account) bool {
	return account.Enabled && ((account.Proxy != nil && account.Proxy.Enabled) || strings.TrimSpace(netproxy.DefaultEgress().Endpoint) != "")
}

type backgroundProxyGeoProbeKey struct{}

const (
	proxyGeoBatchLimit    = 512
	proxyGeoBatchGroupGap = 350 * time.Millisecond
)

type proxyGeoBatchItem struct {
	id  int64
	gen uint64
}

type proxyGeoBatchQueue struct {
	ctx     context.Context
	cancel  context.CancelFunc
	pending []proxyGeoBatchItem
	active  int
}

// Only live workers are registered. Queue removal and enqueue share a lock so
// a submission racing the last drain cannot be left without a worker.
var proxyGeoBatches = struct {
	sync.Mutex
	queues map[*Service]*proxyGeoBatchQueue
}{queues: make(map[*Service]*proxyGeoBatchQueue)}

func (s *Service) ScheduleProxyEgressProbes(accountIDs []int64) {
	if s == nil || s.repo == nil || len(accountIDs) == 0 {
		return
	}
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return
	}
	proxyGeoBatches.Lock()
	defer proxyGeoBatches.Unlock()
	s.challengeMu.Lock()
	closed = s.closed
	s.challengeMu.Unlock()
	if closed {
		return
	}
	q := proxyGeoBatches.queues[s]
	if q != nil && q.ctx != nil && q.ctx.Err() != nil {
		delete(proxyGeoBatches.queues, s)
		q = nil
	}
	for _, id := range accountIDs {
		if q != nil && q.active+len(q.pending) >= proxyGeoBatchLimit {
			break
		}
		if id <= 0 {
			continue
		}
		gen, ok := s.claimProxyGeoProbe(id)
		if !ok {
			continue
		}
		if q == nil {
			ctx, cancel := context.WithCancel(context.Background())
			q = &proxyGeoBatchQueue{ctx: ctx, cancel: cancel}
			proxyGeoBatches.queues[s] = q
			go s.runProxyGeoBatch(ctx, q)
		}
		q.pending = append(q.pending, proxyGeoBatchItem{id, gen})
	}
}

func (s *Service) stopProxyGeoBatch() {
	proxyGeoBatches.Lock()
	defer proxyGeoBatches.Unlock()
	if q := proxyGeoBatches.queues[s]; q != nil {
		q.cancel()
		delete(proxyGeoBatches.queues, s)
	}
}

func (s *Service) runProxyGeoBatch(ctx context.Context, q *proxyGeoBatchQueue) {
	defer q.cancel()
	ctx = context.WithValue(ctx, backgroundProxyGeoProbeKey{}, true)
	for {
		proxyGeoBatches.Lock()
		items := q.pending
		if len(items) == 0 || ctx.Err() != nil {
			if proxyGeoBatches.queues[s] == q {
				delete(proxyGeoBatches.queues, s)
			}
			proxyGeoBatches.Unlock()
			for _, item := range items {
				s.releaseProxyGeoProbe(item.id, item.gen)
			}
			return
		}
		q.active, q.pending = len(items), nil
		proxyGeoBatches.Unlock()
		s.probeProxyGeoGroups(ctx, items)
		for _, item := range items {
			s.releaseProxyGeoProbe(item.id, item.gen)
		}
		proxyGeoBatches.Lock()
		q.active = 0
		proxyGeoBatches.Unlock()
	}
}

func (s *Service) probeProxyGeoGroups(ctx context.Context, items []proxyGeoBatchItem) {
	type member struct {
		account  domain.Account
		gen      uint64
		revision string
	}
	type route struct{ endpoint, upstream string }
	type group struct {
		proxy   netproxy.Config
		members []member
	}
	groups := make(map[route]*group)
	var ordered []*group
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if s.proxyGeoGeneration(item.id) != item.gen {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, proxyGeoAccountTimeout)
		account, err := s.repo.GetAccount(readCtx, item.id)
		cancel()
		if err != nil || account.ID != item.id || !proxyGeoEligible(account) {
			continue
		}
		proxy, err := s.accountProxy(account)
		if err != nil || strings.TrimSpace(proxy.Endpoint) == "" {
			continue
		}
		key := route{strings.TrimSpace(proxy.Endpoint), strings.TrimSpace(proxy.Upstream)}
		g := groups[key]
		if g == nil {
			g = &group{proxy: proxy}
			ordered = append(ordered, g)
			groups[key] = g
		}
		g.members = append(g.members, member{account, item.gen, proxyGeoConfigRevision(account, proxy)})
	}
	for _, g := range ordered {
		if ctx.Err() != nil || s.IsPanicStopActive(ctx) {
			return
		}
		profile, dns, err := s.probeProxyGeoRoute(ctx, g.proxy)
		if err == nil {
			for _, m := range g.members {
				if ctx.Err() != nil {
					return
				}
				if s.proxyGeoGeneration(m.account.ID) != m.gen {
					continue
				}
				writeCtx, cancel := context.WithTimeout(ctx, proxyGeoAccountTimeout)
				s.applyProxyGeoRoute(writeCtx, m.account, g.proxy, profile, dns, m.gen, m.revision, true)
				cancel()
			}
		}
		// Include the gap between consecutive drains of the same queue.
		if !sleepWithContext(ctx, proxyGeoBatchGroupGap) {
			return
		}
	}
}

func (s *Service) proxyGeoProfileStale(account domain.Account, profile domain.ProxyEgressProfile) bool {
	return profile.ProbedAt.IsZero() || s.clock().Sub(profile.ProbedAt) > proxyGeoProfileMaxAge || !s.isProxyEgressProfileCurrent(account, profile)
}

const proxyGeoProbeUserAgent = "icloud-mail-egress-probe/1.0"

func proxyEgressProbeIntervalWithJitter(interval time.Duration) time.Duration {
	if interval <= 0 {
		interval = proxyGeoSweepInterval
	}
	jitter := time.Duration(float64(interval) * (rand.Float64()*0.3 - 0.15))
	return interval + jitter
}

func (s *Service) RunProxyEgressProbeLoop(ctx context.Context, interval time.Duration) {
	if s == nil || s.repo == nil {
		return
	}
	defer s.stopProxyGeoBatch()
	if interval <= 0 {
		interval = proxyGeoSweepInterval
	}
	for {
		if !sleepWithContext(ctx, proxyEgressProbeIntervalWithJitter(interval)) {
			return
		}
		s.runProxyEgressProbeSweep(ctx, func() time.Duration {
			return 2*time.Second + rand.N(3*time.Second+1)
		})
	}
}

func (s *Service) runProxyEgressProbeSweep(ctx context.Context, delay func() time.Duration) {
	accountsRepo, accountsOK := s.repo.(riskGraphAccountListRepository)
	profilesRepo, profilesOK := s.repo.(proxyEgressProfileRepository)
	if !accountsOK || !profilesOK || ctx.Err() != nil || s.IsPanicStopActive(ctx) {
		return
	}
	accounts, err := accountsRepo.ListAccounts(ctx)
	if err != nil {
		return
	}
	profiles, err := profilesRepo.ListAccountProxyEgressProfiles(ctx)
	if err != nil {
		return
	}
	profileByID := make(map[int64]domain.ProxyEgressProfile, len(profiles))
	for _, profile := range profiles {
		profileByID[profile.AccountID] = profile
	}
	started := false
	for _, account := range accounts {
		if ctx.Err() != nil || s.IsPanicStopActive(ctx) {
			return
		}
		if !proxyGeoEligible(account) || !s.proxyGeoProfileStale(account, profileByID[account.ID]) {
			continue
		}
		if started && !sleepWithContext(ctx, delay()) {
			return
		}
		if gen, ok := s.claimProxyGeoProbe(account.ID); ok {
			started = true
			s.probeClaimedProxyEgress(ctx, account.ID, gen, true)
		}
	}
}

// SetProxyGeoProbeHooks 允许测试或调用方注入自定义 GeoIP 探针端点与抓取函数。
func (s *Service) SetProxyGeoProbeHooks(endpoints []string, fetcher func(ctx context.Context, proxy netproxy.Config, endpoint string) (int, []byte, error)) {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	if len(endpoints) > 0 {
		s.antiBan.proxyGeoEndpoints = append([]string(nil), endpoints...)
	} else {
		s.antiBan.proxyGeoEndpoints = nil
	}
	s.antiBan.proxyGeoFetcher = fetcher
	s.antiBan.mu.Unlock()
}

// SetProxyDNSProbeHook 允许测试或调用方独立注入 DNS 出口观测抓取函数，
// 避免仅模拟 GeoIP 探针的调用方被额外回调或触发外网请求。
func (s *Service) SetProxyDNSProbeHook(fetcher func(ctx context.Context, proxy netproxy.Config, endpoint string) (int, []byte, error)) {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	s.antiBan.proxyDNSFetcher = fetcher
	s.antiBan.mu.Unlock()
}

// DeleteAccountProxyEgressProfile 删除已持久化的账号代理出口五维画像（例如代理变更或关闭后立即失效）。
func (s *Service) DeleteAccountProxyEgressProfile(ctx context.Context, accountID int64) error {
	if s == nil || accountID <= 0 {
		return nil
	}
	s.bumpProxyGeoGeneration(accountID)
	if s.repo == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	repo, ok := s.repo.(proxyEgressProfileDeleteRepository)
	if !ok {
		return nil
	}
	return repo.DeleteAccountProxyEgressProfile(ctx, accountID)
}

// isProxyEgressProfileCurrent 判断已持久化画像是否仍匹配账号当前的有效出口配置（防草稿/旧代理残留）。
func (s *Service) isProxyEgressProfileCurrent(account domain.Account, profile domain.ProxyEgressProfile) bool {
	fp := strings.TrimSpace(profile.RouteFingerprint)
	accountProxyEnabled := account.Proxy != nil && account.Proxy.Enabled && strings.TrimSpace(account.Proxy.EndpointCiphertext) != ""
	defaultEgress := netproxy.DefaultEgress()
	usingDefaultEgress := (account.Proxy == nil || !account.Proxy.Enabled) && strings.TrimSpace(defaultEgress.Endpoint) != ""
	if !accountProxyEnabled && !usingDefaultEgress {
		// 账号当前未启用独立代理也未配置全局默认兜底代理：若持久化画像显式绑定了代理路由指纹（egress:...），视为陈旧代理残留。
		return !strings.HasPrefix(fp, "egress:")
	}
	if fp == "direct" {
		return false
	}
	if fp == "" {
		return true
	}
	if usingDefaultEgress {
		identity, err := accountEgressIdentity(defaultEgress)
		if err != nil {
			return false
		}
		return fp == identity.Fingerprint()
	}
	if s != nil && s.cipher != nil {
		identity, err := s.egressIdentityForAccount(account)
		if err != nil {
			return false
		}
		return fp == identity.Fingerprint()
	}
	return true
}

func (s *Service) getCurrentProxyEgressProfileForAccount(ctx context.Context, account domain.Account) (domain.ProxyEgressProfile, bool) {
	if s == nil || s.repo == nil || account.ID <= 0 {
		return domain.ProxyEgressProfile{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	repo, ok := s.repo.(proxyEgressProfileRepository)
	if !ok {
		return domain.ProxyEgressProfile{}, false
	}
	profile, err := repo.GetAccountProxyEgressProfile(ctx, account.ID)
	if err != nil {
		return domain.ProxyEgressProfile{}, false
	}
	if !s.isProxyEgressProfileCurrent(account, profile) {
		return domain.ProxyEgressProfile{}, false
	}
	return profile, true
}

// GetAccountProxyEgressProfile 读取已持久化且与当前账号出口配置一致的代理出口五维画像。
func (s *Service) GetAccountProxyEgressProfile(ctx context.Context, accountID int64) (domain.ProxyEgressProfile, error) {
	if s == nil || s.repo == nil || accountID <= 0 {
		return domain.ProxyEgressProfile{}, ErrAccountUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	repo, ok := s.repo.(proxyEgressProfileRepository)
	if !ok {
		return domain.ProxyEgressProfile{}, ErrAccountUnavailable
	}
	profile, err := repo.GetAccountProxyEgressProfile(ctx, accountID)
	if err != nil {
		return domain.ProxyEgressProfile{}, err
	}
	if acc, accErr := s.repo.GetAccount(ctx, accountID); accErr == nil && acc.ID == accountID {
		if !s.isProxyEgressProfileCurrent(acc, profile) {
			return domain.ProxyEgressProfile{}, ErrAccountUnavailable
		}
	}
	return profile, nil
}

// ProbeProxyEgressProfile 严格经由 proxy.HTTPTransport() 探测代理出口五维画像，
// 并结合账号权威国别/分区执行五维对账；若 account.ID > 0 则异步/同步落库持久化。
func (s *Service) ProbeProxyEgressProfile(ctx context.Context, account domain.Account, proxy netproxy.Config) (domain.ProxyEgressProfile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	startGen := s.proxyGeoGeneration(account.ID)
	persistRevision, persistCandidate := s.proxyGeoPersistenceRevision(account, proxy)
	profile, dns, err := s.probeProxyGeoRoute(ctx, proxy)
	if err != nil {
		return domain.ProxyEgressProfile{}, err
	}
	return s.applyProxyGeoRoute(ctx, account, proxy, profile, dns, startGen, persistRevision, persistCandidate), nil
}

func (s *Service) probeProxyGeoRoute(ctx context.Context, proxy netproxy.Config) (domain.ProxyEgressProfile, string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, proxyGeoProbeTimeout)
	defer cancel()

	var (
		endpoints  []string
		fetcher    proxyGeoFetcher
		dnsFetcher proxyGeoFetcher
	)
	if s != nil {
		s.antiBan.mu.Lock()
		endpoints = append([]string(nil), s.antiBan.proxyGeoEndpoints...)
		fetcher = s.antiBan.proxyGeoFetcher
		dnsFetcher = s.antiBan.proxyDNSFetcher
		s.antiBan.mu.Unlock()
	}
	if len(endpoints) == 0 {
		endpoints = []string{proxyGeoDefaultPrimary, proxyGeoDefaultBackup}
	}
	if fetcher == nil {
		fetcher = defaultProxyGeoFetch
		if dnsFetcher == nil {
			dnsFetcher = defaultProxyGeoFetch
		}
	}
	dnsObservation, stopDNSObservation := startProxyDNSObservation(ctx, proxy, dnsFetcher)
	defer stopDNSObservation()

	var (
		parsed  parsedProxyGeo
		probed  bool
		lastErr error
	)
	for _, endpoint := range endpoints {
		if err := probeCtx.Err(); err != nil {
			lastErr = err
			break
		}
		status, body, err := fetcher(probeCtx, proxy, endpoint)
		if err != nil {
			lastErr = err
			continue
		}
		if status < 200 || status >= 300 {
			lastErr = fmt.Errorf("geo probe %s returned HTTP %d", endpoint, status)
			continue
		}
		candidate, parseErr := parseProxyGeoPayload(body)
		if parseErr != nil {
			lastErr = parseErr
			continue
		}
		parsed = candidate
		probed = true
		break
	}
	if !probed {
		if lastErr == nil {
			lastErr = errors.New("proxy geo probe failed")
		}
		return domain.ProxyEgressProfile{}, "", lastErr
	}

	now := s.clock()
	routeFP := "direct"
	if identity, err := accountEgressIdentity(proxy); err == nil {
		routeFP = identity.Fingerprint()
	}
	profile := domain.ProxyEgressProfile{
		RouteFingerprint: routeFP,
		ExitIP:           parsed.ExitIP,
		ExitSubnet24:     deriveIPv4Subnet24(parsed.ExitIP),
		CountryCode:      apple.NormalizeCountryCode(parsed.CountryCode),
		RegionName:       strings.TrimSpace(parsed.RegionName),
		City:             strings.TrimSpace(parsed.City),
		Timezone:         normalizeValidIANATimezone(parsed.Timezone),
		ASN:              normalizeASN(parsed.ASN),
		ASOrg:            strings.TrimSpace(parsed.ASOrg),
		IPType:           classifyProxyIPType(parsed.ASOrg, parsed.ISP, parsed.RawType),
		ProbedAt:         now,
		UpdatedAt:        now,
	}

	return profile, <-dnsObservation, nil
}

func (s *Service) applyProxyGeoRoute(ctx context.Context, account domain.Account, proxy netproxy.Config, profile domain.ProxyEgressProfile, dns string, startGen uint64, persistRevision string, persistCandidate bool) domain.ProxyEgressProfile {
	profile.AccountID = account.ID
	var accountRegion, accountCountry string
	if s != nil && account.ID > 0 {
		accountRegion = s.resolveAccountNativeRegion(ctx, account.ID)
		accountCountry = s.resolveAccountCountryCode(ctx, account.ID, accountRegion)
	}
	profile.MatchStatus, profile.MatchDetail = reconcileProxyEgressProfile(profile, accountRegion, accountCountry)
	profile.MatchDetail = appendProxyDNSObservation(profile.MatchDetail, dns)

	if s != nil && account.ID > 0 && persistCandidate && s.proxyGeoGeneration(account.ID) == startGen {
		isBackground := ctx.Value(backgroundProxyGeoProbeKey{}) == true
		current, err := s.repo.GetAccount(ctx, account.ID)
		currentRevision, currentCandidate := s.proxyGeoPersistenceRevision(current, proxy)
		shouldPersist := err == nil && ctx.Err() == nil && currentCandidate && currentRevision == persistRevision &&
			s.proxyGeoGeneration(account.ID) == startGen &&
			s.isProxyEgressProfileCurrent(current, profile) && !s.IsPanicStopActive(ctx)
		if isBackground {
			shouldPersist = shouldPersist && proxyGeoEligible(current)
		}
		if shouldPersist {
			if condRepo, ok := s.repo.(conditionalProxyEgressProfileRepository); ok {
				guard := domain.ProxyEgressProfileGuard{RequireAccountEnabled: isBackground}
				if account.Proxy != nil {
					guard.ProxyEnabled = account.Proxy.Enabled
					guard.ProxyRevision = account.Proxy.Revision
					guard.EndpointCiphertext = account.Proxy.EndpointCiphertext
					guard.UpstreamCiphertext = account.Proxy.UpstreamCiphertext
				}
				if _, err := condRepo.UpsertAccountProxyEgressProfileIfProxyUnchanged(ctx, profile, guard); err != nil {
					slog.WarnContext(ctx, "proxy_egress_profile_persist_failed",
						slog.Int64("account_id", account.ID),
						slog.String("error", err.Error()))
				}
			} else if repo, ok := s.repo.(proxyEgressProfileRepository); ok {
				if err := repo.UpsertAccountProxyEgressProfile(ctx, profile); err != nil {
					slog.WarnContext(ctx, "proxy_egress_profile_persist_failed",
						slog.Int64("account_id", account.ID),
						slog.String("error", err.Error()))
				}
			}
		}
	}
	return profile
}

func startProxyDNSObservation(ctx context.Context, proxy netproxy.Config, fetcher proxyGeoFetcher) (<-chan string, context.CancelFunc) {
	observation := make(chan string, 1)
	if fetcher == nil {
		observation <- "unknown"
		return observation, func() {}
	}
	dnsCtx, cancel := context.WithTimeout(ctx, proxyDNSProbeTimeout)
	go func() {
		status, body, err := fetcher(dnsCtx, proxy, proxyDNSProbeEndpoint)
		if err != nil || status < 200 || status >= 300 {
			observation <- "unknown"
			return
		}
		value := parseProxyDNSObservation(body)
		if value == "" {
			value = "unknown"
		}
		observation <- value
	}()
	return observation, cancel
}

func parseProxyDNSObservation(body []byte) string {
	var raw map[string]any
	if json.Unmarshal(body, &raw) != nil {
		return ""
	}
	candidates := []string{
		jsonStringField(raw, "resolver_ip"),
		jsonStringField(raw, "resolver"),
		jsonStringField(raw, "ip"),
	}
	if dns, ok := raw["dns"].(map[string]any); ok {
		candidates = append([]string{jsonStringField(dns, "ip"), jsonStringField(dns, "resolver")}, candidates...)
	}
	for _, candidate := range candidates {
		if ip := normalizeIPString(candidate); ip != "" {
			return ip
		}
	}
	return ""
}

func appendProxyDNSObservation(detail, observation string) string {
	observation = strings.TrimSpace(observation)
	if observation == "" {
		observation = "unknown"
	}
	note := "dns_egress=" + observation
	if strings.TrimSpace(detail) == "" {
		return note
	}
	return strings.TrimSpace(detail) + "；" + note
}

const (
	proxyGeoTransportPoolLimit   = 128
	proxyGeoTransportIdleTimeout = 45 * time.Second
)

type proxyGeoTransportEntry struct {
	key       string
	transport *http.Transport
}

type proxyGeoTransportPool struct {
	mu      sync.Mutex
	limit   int
	entries map[string]*list.Element
	order   *list.List
}

func newProxyGeoTransportPool(limit int) *proxyGeoTransportPool {
	if limit <= 0 {
		limit = proxyGeoTransportPoolLimit
	}
	return &proxyGeoTransportPool{
		limit:   limit,
		entries: make(map[string]*list.Element),
		order:   list.New(),
	}
}

var defaultProxyGeoTransports = newProxyGeoTransportPool(proxyGeoTransportPoolLimit)

func proxyGeoTransportKey(proxy netproxy.Config) (string, error) {
	endpointKey := "direct"
	upstreamKey := ""
	if strings.TrimSpace(proxy.Endpoint) != "" {
		ep, err := netproxy.Parse(proxy.Endpoint)
		if err != nil {
			return "", err
		}
		endpointKey = ep.URL().String()
	}
	if strings.TrimSpace(proxy.Upstream) != "" {
		up, err := netproxy.Parse(proxy.Upstream)
		if err != nil {
			return "", err
		}
		upstreamKey = up.URL().String()
	}
	raw := fmt.Sprintf("geo\x00%s\x00%s\x00tls=%s", endpointKey, upstreamKey, familyTLSConfigKey(proxy.TLSConfig))
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("%x", sum), nil
}

func buildProxyGeoTransport(proxy netproxy.Config) (*http.Transport, error) {
	var (
		tr  *http.Transport
		err error
	)
	if strings.TrimSpace(proxy.Endpoint) != "" {
		tr, err = proxy.HTTPTransport()
		if err != nil {
			return nil, err
		}
	} else {
		tr = http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
	}
	tr.DisableKeepAlives = false
	tr.MaxIdleConns = 16
	tr.MaxIdleConnsPerHost = 4
	tr.IdleConnTimeout = proxyGeoTransportIdleTimeout
	return tr, nil
}

func (p *proxyGeoTransportPool) get(proxy netproxy.Config) (*http.Transport, error) {
	key, err := proxyGeoTransportKey(proxy)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if elem := p.entries[key]; elem != nil {
		p.order.MoveToFront(elem)
		tr := elem.Value.(proxyGeoTransportEntry).transport
		p.mu.Unlock()
		return tr, nil
	}
	p.mu.Unlock()

	tr, err := buildProxyGeoTransport(proxy)
	if err != nil {
		return nil, err
	}

	var retired *http.Transport
	p.mu.Lock()
	if elem := p.entries[key]; elem != nil {
		p.order.MoveToFront(elem)
		existing := elem.Value.(proxyGeoTransportEntry).transport
		p.mu.Unlock()
		tr.CloseIdleConnections()
		return existing, nil
	}
	p.entries[key] = p.order.PushFront(proxyGeoTransportEntry{key: key, transport: tr})
	if len(p.entries) > p.limit {
		back := p.order.Back()
		if back != nil {
			entry := p.order.Remove(back).(proxyGeoTransportEntry)
			delete(p.entries, entry.key)
			retired = entry.transport
		}
	}
	p.mu.Unlock()
	if retired != nil {
		retired.CloseIdleConnections()
	}
	return tr, nil
}

func defaultProxyGeoFetch(ctx context.Context, proxy netproxy.Config, endpoint string) (int, []byte, error) {
	tr, err := defaultProxyGeoTransports.get(proxy)
	if err != nil {
		return 0, nil, err
	}

	client := &http.Client{
		Transport: tr,
		Timeout:   proxyGeoProbeTimeout,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", proxyGeoProbeUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, proxyGeoMaxBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

type parsedProxyGeo struct {
	ExitIP      string
	CountryCode string
	RegionName  string
	City        string
	Timezone    string
	ASN         string
	ASOrg       string
	ISP         string
	RawType     string
}

func parseProxyGeoPayload(body []byte) (parsedProxyGeo, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return parsedProxyGeo{}, fmt.Errorf("invalid geo json: %w", err)
	}
	if okVal, hasSuccess := raw["success"].(bool); hasSuccess && !okVal {
		msg, _ := raw["message"].(string)
		if msg == "" {
			msg = "geo lookup unsuccessful"
		}
		return parsedProxyGeo{}, errors.New(msg)
	}

	out := parsedProxyGeo{
		ExitIP:      normalizeIPString(jsonStringField(raw, "ip")),
		CountryCode: jsonStringField(raw, "country_code"),
		RegionName:  jsonStringField(raw, "region"),
		City:        jsonStringField(raw, "city"),
		RawType:     jsonStringField(raw, "type"),
	}
	if out.CountryCode == "" {
		out.CountryCode = jsonStringField(raw, "country")
	}

	// timezone 可能是字符串（ipinfo.io）或对象 {"id":"America/Los_Angeles"}（ipwho.is）
	switch tz := raw["timezone"].(type) {
	case string:
		out.Timezone = strings.TrimSpace(tz)
	case map[string]any:
		out.Timezone = jsonStringField(tz, "id")
	}

	// connection 对象（ipwho.is）
	if conn, ok := raw["connection"].(map[string]any); ok {
		if asnNum, ok := conn["asn"].(float64); ok && asnNum > 0 {
			out.ASN = fmt.Sprintf("AS%.0f", asnNum)
		} else if asnStr := jsonStringField(conn, "asn"); asnStr != "" {
			out.ASN = asnStr
		}
		out.ASOrg = jsonStringField(conn, "org")
		out.ISP = jsonStringField(conn, "isp")
		if out.ASOrg == "" {
			out.ASOrg = out.ISP
		}
	}

	// ipinfo.io 顶层 org 形如 "AS15169 Google LLC"
	if topOrg := jsonStringField(raw, "org"); topOrg != "" {
		asn, orgName := splitASNAndOrg(topOrg)
		if out.ASN == "" {
			out.ASN = asn
		}
		if out.ASOrg == "" {
			out.ASOrg = orgName
		}
		if out.ASOrg == "" {
			out.ASOrg = topOrg
		}
	}

	if out.ExitIP == "" && out.CountryCode == "" {
		return parsedProxyGeo{}, errors.New("geo payload missing ip and country")
	}
	return out, nil
}

func jsonStringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	val, ok := m[key]
	if !ok || val == nil {
		return ""
	}
	s, ok := val.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func normalizeIPString(raw string) string {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return ""
	}
	return ip.String()
}

func deriveIPv4Subnet24(rawIP string) string {
	ip := net.ParseIP(strings.TrimSpace(rawIP))
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.%d.0/24", v4[0], v4[1], v4[2])
	}
	if v6 := ip.To16(); v6 != nil {
		if masked := v6.Mask(net.CIDRMask(64, 128)); masked != nil {
			return masked.String() + "/64"
		}
	}
	return ""
}

func splitASNAndOrg(raw string) (asn string, org string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	upper := strings.ToUpper(raw)
	if strings.HasPrefix(upper, "AS") {
		parts := strings.SplitN(raw, " ", 2)
		asn = normalizeASN(parts[0])
		if len(parts) == 2 {
			org = strings.TrimSpace(parts[1])
		}
		return asn, org
	}
	return "", raw
}

func normalizeASN(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "AS") {
		digits := strings.TrimPrefix(s, "AS")
		if digits != "" && isAllDigits(digits) {
			return "AS" + digits
		}
		return s
	}
	if isAllDigits(s) {
		return "AS" + s
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

var datacenterOrgKeywords = []string{
	"amazon", "aws", "google cloud", "google llc", "gcp", "microsoft", "azure",
	"digitalocean", "vultr", "linode", "akamai", "ovh", "hetzner", "choopa",
	"contabo", "oracle", "alibaba", "aliyun", "tencent", "huawei cloud",
	"cloudflare", "fastly", "leaseweb", "datacamp", "m247", "hosting",
	"cloud", "vps", "datacenter", "data center", "colocation",
	"dedicated", "server", "cdn", "proxy", "vpn", "psychz", "zenlayer",
	"ucloud", "racknerd", "hostinger", "kamatera", "scaleway", "upcloud",
	"ionos", "dreamhost", "godaddy", "softlayer", "ibm cloud", "equinix",
	"quadranet", "frantech", "buyvm", "stark industries", "aeza", "b2 net",
	"colocrossing", "it7", "bandwagon", "dmit", "multacom", "cogent", "hurricane electric", "clawcloud",
}

var residentialISPKeywords = []string{
	"residential", "broadband", "telecom", "telekom", "comcast", "xfinity",
	"verizon", "at&t", "charter", "spectrum", "cox communications", "t-mobile",
	"vodafone", "orange", "telefonica", "ntt", "kddi", "softbank",
	"china telecom", "china unicom", "china mobile", "chinatelecom",
	"chinaunicom", "chinamobile", "british telecom", "virgin media", "sky uk",
	"rogers", "bell canada", "telus", "optus", "telstra", "cable", "fiber",
	"dsl", "mobile", "wireless", "isp", "ftth", "home net",
}

func classifyProxyIPType(asOrg, isp, rawType string) string {
	combined := strings.ToLower(strings.TrimSpace(asOrg + " " + isp + " " + rawType))
	if combined == "" {
		return domain.ProxyIPTypeUnknown
	}
	for _, kw := range datacenterOrgKeywords {
		if strings.Contains(combined, kw) {
			return domain.ProxyIPTypeDatacenter
		}
	}
	if strings.Contains(combined, "residential") {
		return domain.ProxyIPTypeResidential
	}
	for _, kw := range residentialISPKeywords {
		if strings.Contains(combined, kw) {
			return domain.ProxyIPTypeISP
		}
	}
	return domain.ProxyIPTypeUnknown
}

func reconcileProxyEgressProfile(profile domain.ProxyEgressProfile, accountRegion, accountCountry string) (status string, detail string) {
	exitCC := apple.NormalizeCountryCode(profile.CountryCode)
	acctRegion := domain.NormalizeAuthoritativeRegion(accountRegion)
	acctCC := apple.NormalizeCountryCode(accountCountry)
	if acctCC == "" && acctRegion == "cn" {
		acctCC = "CN"
	}

	if exitCC == "" {
		return domain.GeoMatchStatusUnknown, "出口国家未知"
	}

	accountIsCN := acctRegion == "cn" || (acctRegion == "" && acctCC == "CN")
	accountIsGlobal := acctRegion == "global"
	exitIsCN := exitCC == "CN"

	if accountIsCN && !exitIsCN {
		return domain.GeoMatchStatusRegionMismatch,
			fmt.Sprintf("国区账号经非国区出口 (%s)", exitCC)
	}
	if accountIsGlobal && exitIsCN {
		return domain.GeoMatchStatusRegionMismatch,
			"国际区账号经中国大陆出口"
	}
	if acctCC != "" && !strings.EqualFold(acctCC, exitCC) {
		return domain.GeoMatchStatusRegionMismatch,
			fmt.Sprintf("账号归属 %s 与出口 %s 不一致", acctCC, exitCC)
	}

	if profile.IPType == domain.ProxyIPTypeDatacenter {
		label := strings.TrimSpace(profile.ASOrg)
		if label == "" {
			label = profile.ASN
		}
		if label == "" {
			label = exitCC
		}
		return domain.GeoMatchStatusDatacenterRisk,
			fmt.Sprintf("机房段出口 (%s)", label)
	}

	if acctCC != "" || acctRegion != "" {
		return domain.GeoMatchStatusMatched,
			fmt.Sprintf("出口 %s (%s) 与账号一致", exitCC, profile.IPType)
	}
	return domain.GeoMatchStatusUnknown,
		fmt.Sprintf("出口 %s (%s)，账号归属未绑定", exitCC, profile.IPType)
}
