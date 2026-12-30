package applefamily

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type fakePhase2Repo struct {
	*fakeAntiBanRepo
	mu            sync.Mutex
	accounts      map[int64]domain.Account
	autoLoginCfg  map[int64]domain.AccountAutoLoginConfig
	storeSess     map[int64]store.AppleStoreSession
	breakerStates map[string]domain.EgressBreakerPersistedState
	deletedKeys   []string
	profiles      map[int64]domain.ProxyEgressProfile
	events        []domain.AccountAntiBanEvent
	exemptions    map[int64]domain.AccountWarmupExemption
	trustedSince  map[int64]time.Time
	familyRows    []store.FamilyOverviewRow
}

func newFakePhase2Repo() *fakePhase2Repo {
	return &fakePhase2Repo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		accounts:        make(map[int64]domain.Account),
		autoLoginCfg:    make(map[int64]domain.AccountAutoLoginConfig),
		storeSess:       make(map[int64]store.AppleStoreSession),
		breakerStates:   make(map[string]domain.EgressBreakerPersistedState),
		profiles:        make(map[int64]domain.ProxyEgressProfile),
		exemptions:      make(map[int64]domain.AccountWarmupExemption),
		trustedSince:    make(map[int64]time.Time),
	}
}

type fakePhase2PolicyRepo struct {
	*fakePhase2Repo
	policies map[int64]domain.CreationCadencePolicy
}

func (r *fakePhase2PolicyRepo) ResolveEffectiveCreationPolicy(_ context.Context, accountID int64, _ time.Time) (domain.CreationCadencePolicy, error) {
	if p, ok := r.policies[accountID]; ok {
		return p, nil
	}
	return domain.DefaultCreationCadencePolicy(), nil
}

func TestWarmupStatusTracksEffectiveCreationPolicyLimit(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	base := newFakePhase2Repo()
	base.trustedSince[1] = now.Add(-10 * time.Hour)  // stage0
	base.trustedSince[2] = now.Add(-36 * time.Hour)  // stage1
	base.trustedSince[3] = now.Add(-105 * time.Hour) // steady
	base.trustedSince[4] = now.Add(-20 * time.Hour)  // exempt young
	base.exemptions[4] = domain.AccountWarmupExemption{AccountID: 4, Exempt: true, Reason: "aged account"}

	mature := domain.DefaultMatureCreationCadencePolicy()
	repo := &fakePhase2PolicyRepo{
		fakePhase2Repo: base,
		policies: map[int64]domain.CreationCadencePolicy{
			1: mature,
			2: mature,
			3: mature,
			4: mature,
		},
	}
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	st0, err := svc.AccountWarmupStatus(context.Background(), 1)
	if err != nil || st0.Stage != 0 || st0.HourlyLimit != 4 {
		t.Fatalf("stage0 expected 4/h, got %+v err=%v", st0, err)
	}
	st1, err := svc.AccountWarmupStatus(context.Background(), 2)
	if err != nil || st1.Stage != 1 || st1.HourlyLimit != 12 {
		t.Fatalf("stage1 expected 12/h, got %+v err=%v", st1, err)
	}
	st2, err := svc.AccountWarmupStatus(context.Background(), 3)
	if err != nil || st2.Stage != 2 || st2.HourlyLimit != 30 {
		t.Fatalf("steady mature account expected 30/h, got %+v err=%v", st2, err)
	}
	stEx, err := svc.AccountWarmupStatus(context.Background(), 4)
	if err != nil || !stEx.Exempt || stEx.HourlyLimit != 30 {
		t.Fatalf("exempt mature account expected 30/h, got %+v err=%v", stEx, err)
	}
}

func (r *fakePhase2Repo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc, ok := r.accounts[id]; ok {
		return acc, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *fakePhase2Repo) ListAccounts(_ context.Context) ([]domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		out = append(out, acc)
	}
	return out, nil
}

func (r *fakePhase2Repo) GetNativeDevice(_ context.Context, _ int64) (domain.NativeDevice, error) {
	return domain.NativeDevice{}, sql.ErrNoRows
}

func (r *fakePhase2Repo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, sql.ErrNoRows
}

func (r *fakePhase2Repo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, sql.ErrNoRows
}

func (r *fakePhase2Repo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, sql.ErrNoRows
}

func (r *fakePhase2Repo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cfg, ok := r.autoLoginCfg[id]; ok {
		return cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *fakePhase2Repo) GetAppleStoreSession(_ context.Context, id int64) (store.AppleStoreSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess, ok := r.storeSess[id]; ok {
		return sess, nil
	}
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *fakePhase2Repo) ListFamilyOverview(_ context.Context, _, _ string, _, _ int) ([]store.FamilyOverviewRow, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]store.FamilyOverviewRow(nil), r.familyRows...), len(r.familyRows), nil
}

func (r *fakePhase2Repo) SaveEgressBreakerState(_ context.Context, state domain.EgressBreakerPersistedState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.breakerStates[state.EgressKey] = state
	return nil
}

func (r *fakePhase2Repo) DeleteEgressBreakerState(_ context.Context, egressKey string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.breakerStates, egressKey)
	r.deletedKeys = append(r.deletedKeys, egressKey)
	return nil
}

func (r *fakePhase2Repo) ListEgressBreakerStates(_ context.Context) ([]domain.EgressBreakerPersistedState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.EgressBreakerPersistedState, 0, len(r.breakerStates))
	for _, st := range r.breakerStates {
		out = append(out, st)
	}
	return out, nil
}

func (r *fakePhase2Repo) UpsertAccountProxyEgressProfile(_ context.Context, profile domain.ProxyEgressProfile) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.profiles[profile.AccountID] = profile
	return nil
}

func (r *fakePhase2Repo) GetAccountProxyEgressProfile(_ context.Context, accountID int64) (domain.ProxyEgressProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.profiles[accountID]; ok {
		return p, nil
	}
	return domain.ProxyEgressProfile{}, store.ErrNotFound
}

func (r *fakePhase2Repo) ListAccountProxyEgressProfiles(_ context.Context) ([]domain.ProxyEgressProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.ProxyEgressProfile, 0, len(r.profiles))
	for _, p := range r.profiles {
		out = append(out, p)
	}
	return out, nil
}

func (r *fakePhase2Repo) RecordAccountAntiBanEvent(_ context.Context, event domain.AccountAntiBanEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	event.ID = int64(len(r.events) + 1)
	r.events = append(r.events, event)
	return nil
}

func (r *fakePhase2Repo) CountAccountAntiBanEventsSince(_ context.Context, accountID int64, kind string, since time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, ev := range r.events {
		if ev.AccountID == accountID && ev.Kind == kind && !ev.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (r *fakePhase2Repo) ListAccountAntiBanEventsSince(_ context.Context, kind string, since time.Time) ([]domain.AccountAntiBanEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.AccountAntiBanEvent
	for _, ev := range r.events {
		if (kind == "" || ev.Kind == kind) && !ev.CreatedAt.Before(since) {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (r *fakePhase2Repo) SetAccountWarmupExemption(_ context.Context, exemption domain.AccountWarmupExemption) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.exemptions[exemption.AccountID] = exemption
	return nil
}

func (r *fakePhase2Repo) GetAccountWarmupExemption(_ context.Context, accountID int64) (domain.AccountWarmupExemption, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ex, ok := r.exemptions[accountID]; ok {
		return ex, nil
	}
	return domain.AccountWarmupExemption{AccountID: accountID}, nil
}

func (r *fakePhase2Repo) ListAccountWarmupExemptions(_ context.Context) (map[int64]domain.AccountWarmupExemption, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]domain.AccountWarmupExemption, len(r.exemptions))
	for k, v := range r.exemptions {
		out[k] = v
	}
	return out, nil
}

func (r *fakePhase2Repo) GetAccountTrustedSince(_ context.Context, accountID int64) (*time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ts, ok := r.trustedSince[accountID]; ok {
		cp := ts
		return &cp, nil
	}
	return nil, nil
}

func (r *fakePhase2Repo) ListAccountTrustedSinceMap(_ context.Context) (map[int64]time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]time.Time, len(r.trustedSince))
	for k, v := range r.trustedSince {
		out[k] = v
	}
	return out, nil
}

func TestServiceEgressBreakerPersistenceAndRestore(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	repo := newFakePhase2Repo()

	svc1 := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc1.now = func() time.Time { return now }
	svc1.breaker.now = func() time.Time { return now }
	defer svc1.Close()

	id1 := EgressIdentity{Endpoint: "http://proxy-persist:8080", AccountID: 1}
	id2 := EgressIdentity{Endpoint: "http://proxy-persist:8080", AccountID: 2}
	peer := EgressIdentity{Endpoint: "http://proxy-persist:8080", AccountID: 3}
	svc1.breaker.RecordRiskEvent(id1, applenative.ErrAccountLocked)
	svc1.breaker.RecordRiskEvent(id2, applenative.ErrSignInRestricted)

	// 等待异步回调写回持久化表
	deadline := time.Now().Add(2 * time.Second)
	for {
		repo.mu.Lock()
		_, hasShared := repo.breakerStates[id1.Fingerprint()]
		repo.mu.Unlock()
		if hasShared {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for async egress breaker persistence")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 模拟重启新建 Service：初始化自动恢复熔断态
	svc2 := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc2.now = func() time.Time { return now }
	svc2.breaker.now = func() time.Time { return now }
	defer svc2.Close()
	if _, err := svc2.RestoreEgressBreakerStates(context.Background()); err != nil {
		t.Fatalf("RestoreEgressBreakerStates: %v", err)
	}
	if !svc2.breaker.IsOpen(peer) {
		t.Fatal("expected restored service breaker to remain open for peer account")
	}

	// Reset 后触发异步删除持久化记录
	fp := id1.Fingerprint()
	svc2.ResetEgressBreaker(fp, false)
	deadline = time.Now().Add(2 * time.Second)
	for {
		repo.mu.Lock()
		_, stillExists := repo.breakerStates[fp]
		repo.mu.Unlock()
		if !stillExists {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for deleted egress key %q", fp)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestServiceReprovisionPersistenceAndDynamicLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/client_info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0"}`))
		case "/v3/get_headers":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":"Error","message":"ADI error -45061"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	repo := newFakePhase2Repo()
	p := domain.DefaultAntiBanPolicy()
	p.ReprovisionDailyLimit = 1
	_ = repo.SaveAntiBanPolicy(context.Background(), p, "test")

	remote := NewRemoteAnisetteHeaders([]string{srv.URL}, 3*time.Second)
	remote.now = func() time.Time { return now }
	defer remote.Close()

	svc := New(repo, nil, config.Config{AnisetteServers: []string{srv.URL}, NativeTimeout: 3 * time.Second}, remote)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:  base64.StdEncoding.EncodeToString(rawID),
		AdiPBB64:       base64.StdEncoding.EncodeToString([]byte("old-adi")),
		AnisetteServer: srv.URL,
		SerialNumber:   "C02REPR1234",
	}
	failRT := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("blocked external lookup")
	})

	ctx := WithAnisetteAccountID(context.Background(), 55)
	// 第 1 次允许，且 Observer 落库 1 条 reprovision 事件
	_, _, err1 := remote.ensure(ctx, identity, failRT, func(domain.NativeDeviceSecrets) error { return nil })
	if errors.Is(err1, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("first reprovision must be allowed under limit=1, got %v", err1)
	}
	count, _ := repo.CountAccountAntiBanEventsSince(ctx, 55, domain.AntiBanEventKindReprovision, now.Add(-24*time.Hour))
	if count != 1 {
		t.Fatalf("expected 1 persisted reprovision event, got %d", count)
	}
	// 第 2 次读 DB 计数=1 >= ReprovisionDailyLimit(1)，立刻被阻断
	_, _, err2 := remote.ensure(ctx, identity, failRT, func(domain.NativeDeviceSecrets) error { return nil })
	if !errors.Is(err2, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("second reprovision must be rate limited by persisted count, got %v", err2)
	}
}

func TestProbeProxyEgressProfileReconcilePersonaAndGuardBlocking(t *testing.T) {
	now := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
	repo := newFakePhase2Repo()
	repo.accounts[1] = domain.Account{
		ID: 1, Email: "us@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 1, Enabled: true, EndpointCiphertext: "enc-proxy-1"},
	}
	repo.storeSess[1] = store.AppleStoreSession{AccountID: 1, StoreFront: "143441-1,29"} // US
	repo.accounts[2] = domain.Account{
		ID: 2, Email: "cn@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 2, Enabled: true, EndpointCiphertext: "enc-proxy-2"},
	}
	repo.autoLoginCfg[2] = domain.AccountAutoLoginConfig{AccountID: 2, Region: "cn"}

	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	// 1) 主端点失败，自动切到备端点（ipinfo.io 格式），识别住宅/ISP 且与 US 账号匹配
	var calls atomic.Int32
	svc.SetProxyGeoProbeHooks([]string{"https://primary.test/", "https://backup.test/"}, func(_ context.Context, _ netproxy.Config, ep string) (int, []byte, error) {
		if ep == proxyDNSProbeEndpoint {
			return 200, []byte(`{"dns":{"ip":"8.8.8.8"}}`), nil
		}
		calls.Add(1)
		if ep == "https://primary.test/" {
			return 502, nil, nil
		}
		return 200, []byte(`{"ip":"73.162.45.19","country":"US","region":"California","city":"San Jose","timezone":"America/Los_Angeles","org":"AS7922 Comcast Cable Communications, LLC"}`), nil
	})
	prof1, err := svc.ProbeProxyEgressProfile(context.Background(), repo.accounts[1], netproxy.Config{Endpoint: "http://127.0.0.1:8080"})
	if err != nil {
		t.Fatalf("ProbeProxyEgressProfile acct 1: %v", err)
	}
	if calls.Load() != 2 || prof1.ExitSubnet24 != "73.162.45.0/24" || prof1.ASN != "AS7922" || prof1.IPType != domain.ProxyIPTypeISP || prof1.MatchStatus != domain.GeoMatchStatusMatched {
		t.Fatalf("unexpected US ISP profile: %+v", prof1)
	}
	// Persona 优先采用已落库的代理真实 IANA 时区
	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	identity := domain.NativeDeviceSecrets{IdentifierB64: base64.StdEncoding.EncodeToString(rawID), SerialNumber: "C02GEO12345"}
	hdrs1 := svc.accountDeviceHeadersMode(context.Background(), 1, identity, map[string]string{"X-Apple-I-TimeZone": "UTC"}, false)
	if hdrs1["X-Apple-I-TimeZone"] != "America/Los_Angeles" {
		t.Fatalf("expected persisted proxy timezone America/Los_Angeles, got %q", hdrs1["X-Apple-I-TimeZone"])
	}

	// 2) CN 账号走日本机房出口 -> 判定 region_mismatch；开启跨区/机房阻断后 CheckAntiBanGuard 拦截写操作
	svc.SetProxyGeoProbeHooks([]string{"https://ipwho.test/"}, func(_ context.Context, _ netproxy.Config, _ string) (int, []byte, error) {
		return 200, []byte(`{"success":true,"ip":"45.76.12.34","country_code":"JP","region":"Tokyo","city":"Tokyo","timezone":{"id":"Asia/Tokyo"},"connection":{"asn":20473,"org":"The Constant Company, LLC (Vultr Cloud)","isp":"Vultr Holdings"}}`), nil
	})
	prof2, err := svc.ProbeProxyEgressProfile(context.Background(), repo.accounts[2], netproxy.Config{Endpoint: "http://127.0.0.1:8081"})
	if err != nil {
		t.Fatalf("ProbeProxyEgressProfile acct 2: %v", err)
	}
	if prof1.MatchStatus != domain.GeoMatchStatusMatched || strings.Contains(prof1.MatchDetail, " / ") {
		t.Fatalf("expected clean Chinese MatchDetail without bilingual slash, got %q", prof1.MatchDetail)
	}
	if prof2.MatchStatus != domain.GeoMatchStatusRegionMismatch || prof2.IPType != domain.ProxyIPTypeDatacenter || strings.Contains(prof2.MatchDetail, " / ") {
		t.Fatalf("expected region_mismatch + datacenter + clean Chinese detail, got %+v", prof2)
	}
	// region_mismatch 时绝不把错配代理时区(Asia/Tokyo)强行注入 CN 账号 Persona
	hdrs2 := svc.accountDeviceHeadersMode(context.Background(), 2, identity, map[string]string{"X-Apple-I-TimeZone": "UTC"}, false)
	if hdrs2["X-Apple-I-TimeZone"] != "Asia/Shanghai" {
		t.Fatalf("mismatched proxy timezone must not override CN account timezone, got %q", hdrs2["X-Apple-I-TimeZone"])
	}

	// 默认开关关闭：不阻断
	if err := svc.CheckAntiBanGuard(context.Background(), repo.accounts[2], true); err != nil {
		t.Fatalf("default policy must not block cross-region/datacenter, got %v", err)
	}
	// 开启 BlockCrossRegionSensitive -> 返回 ErrCrossRegionSensitiveBlocked
	pol := domain.DefaultAntiBanPolicy()
	pol.BlockCrossRegionSensitive = true
	_, _ = svc.UpdateAntiBanPolicy(context.Background(), pol, "admin")
	if err := svc.CheckAntiBanGuard(context.Background(), repo.accounts[2], true); !errors.Is(err, ErrCrossRegionSensitiveBlocked) {
		t.Fatalf("expected ErrCrossRegionSensitiveBlocked, got %v", err)
	}
	// 只读操作不受写操作跨区阻断影响
	if err := svc.CheckAntiBanGuard(context.Background(), repo.accounts[2], false); err != nil {
		t.Fatalf("read op should not be blocked by cross-region write guard, got %v", err)
	}
	// 切到仅 BlockDatacenterSensitive -> 返回 ErrDatacenterSensitiveBlocked
	pol.BlockCrossRegionSensitive = false
	pol.BlockDatacenterSensitive = true
	_, _ = svc.UpdateAntiBanPolicy(context.Background(), pol, "admin")
	if err := svc.CheckAntiBanGuard(context.Background(), repo.accounts[2], true); !errors.Is(err, ErrDatacenterSensitiveBlocked) {
		t.Fatalf("expected ErrDatacenterSensitiveBlocked, got %v", err)
	}
}

func TestWarmupStatusAndRiskGraphAndOverview(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	repo := newFakePhase2Repo()
	repo.accounts[1] = domain.Account{ID: 1, Email: "stage0@icloud.com", Enabled: true}
	repo.accounts[2] = domain.Account{ID: 2, Email: "stage1@icloud.com", Enabled: true}
	repo.accounts[3] = domain.Account{ID: 3, Email: "stage2@icloud.com", Enabled: true}
	repo.accounts[4] = domain.Account{ID: 4, Email: "exempt@icloud.com", Enabled: true}

	repo.trustedSince[1] = now.Add(-6 * time.Hour)
	repo.trustedSince[2] = now.Add(-40 * time.Hour)
	repo.trustedSince[3] = now.Add(-120 * time.Hour)
	repo.trustedSince[4] = now.Add(-2 * time.Hour)

	// 同出口 & 同 /24 聚类 + GeoMismatch
	repo.profiles[1] = domain.ProxyEgressProfile{AccountID: 1, ExitIP: "45.76.12.10", ExitSubnet24: "45.76.12.0/24", CountryCode: "US", IPType: domain.ProxyIPTypeDatacenter, MatchStatus: domain.GeoMatchStatusDatacenterRisk}
	repo.profiles[2] = domain.ProxyEgressProfile{AccountID: 2, ExitIP: "45.76.12.10", ExitSubnet24: "45.76.12.0/24", CountryCode: "JP", IPType: domain.ProxyIPTypeDatacenter, MatchStatus: domain.GeoMatchStatusRegionMismatch}
	repo.profiles[3] = domain.ProxyEgressProfile{AccountID: 3, ExitIP: "45.76.12.22", ExitSubnet24: "45.76.12.0/24", CountryCode: "US", IPType: domain.ProxyIPTypeISP, MatchStatus: domain.GeoMatchStatusMatched}

	// Reprovision 告警（acct 1 近 24h 2次）+ Velocity 告警（acct 2 近 24h 5次 sensitive_op）
	repo.events = append(repo.events,
		domain.AccountAntiBanEvent{AccountID: 1, Kind: domain.AntiBanEventKindReprovision, Reason: "unprovisioned_45061", CreatedAt: now.Add(-2 * time.Hour)},
		domain.AccountAntiBanEvent{AccountID: 1, Kind: domain.AntiBanEventKindReprovision, Reason: "unprovisioned_45061", CreatedAt: now.Add(-1 * time.Hour)},
	)
	for i := 0; i < 5; i++ {
		repo.events = append(repo.events, domain.AccountAntiBanEvent{
			AccountID: 2, Kind: domain.AntiBanEventKindSensitiveOp, Reason: "sensitive_op_pace", CreatedAt: now.Add(-time.Duration(i+1) * time.Minute),
		})
	}

	// 家庭组连坐半径：acct 3(组织者) + acct 2(已冻结)
	_ = repo.UpsertAccountRiskState(context.Background(), domain.AccountRiskState{
		AccountID: 2, State: domain.RiskStateFrozenLocked, ReasonCode: "APPLE_ACCOUNT_LOCKED", UpdatedAt: now,
	})
	repo.familyRows = []store.FamilyOverviewRow{
		{AccountID: 3, Email: "stage2@icloud.com", Snapshot: &domain.FamilySnapshot{FamilyGroupKey: "fam-1", Organizer: true, MembersCount: 4}},
		{AccountID: 2, Email: "stage1@icloud.com", Snapshot: &domain.FamilySnapshot{FamilyGroupKey: "fam-1", Member: true, MembersCount: 4}},
	}

	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	// Warmup 评估 + 豁免
	st0, err := svc.AccountWarmupStatus(context.Background(), 1)
	if err != nil || st0.Stage != 0 || st0.StageLabel != domain.WarmupStageLabelColdStart || st0.HourlyLimit != 4 {
		t.Fatalf("unexpected stage0 warmup: %+v err=%v", st0, err)
	}
	st1, err := svc.AccountWarmupStatus(context.Background(), 2)
	if err != nil || st1.Stage != 1 || st1.StageLabel != domain.WarmupStageLabelRamping || st1.HourlyLimit != 12 {
		t.Fatalf("unexpected stage1 warmup: %+v err=%v", st1, err)
	}
	st2, err := svc.AccountWarmupStatus(context.Background(), 3)
	if err != nil || st2.Stage != 2 || st2.StageLabel != domain.WarmupStageLabelSteady || st2.HourlyLimit != 23 {
		t.Fatalf("unexpected stage2 warmup: %+v err=%v", st2, err)
	}
	stEx, err := svc.SetAccountWarmupExemption(context.Background(), 4, true, "vip old account", "admin1")
	if err != nil || !stEx.Exempt || stEx.StageLabel != domain.WarmupStageLabelExempt || stEx.HourlyLimit != 23 {
		t.Fatalf("unexpected exempt warmup: %+v err=%v", stEx, err)
	}

	// Overview + RiskGraph + 全部 8 个新增 Protections + TLSProfile
	ov, err := svc.AntiBanOverview(context.Background())
	if err != nil {
		t.Fatalf("AntiBanOverview: %v", err)
	}
	if ov.TLSProfile != string(netproxy.EffectiveAppleTLSProfile()) {
		t.Fatalf("unexpected TLSProfile %q", ov.TLSProfile)
	}
	for _, key := range []string{
		"otp_no_replay",
		"egress_breaker_persisted",
		"risk_lookup_fail_closed",
		"cross_account_egress_pacing",
		"geo_consistency_check",
		"account_warmup_curve",
		"apple_tls_fingerprint",
		"sidecar_chain_proxy",
	} {
		if _, ok := ov.Protections[key]; !ok {
			t.Fatalf("missing protection key %q in AntiBanOverview", key)
		}
	}
	if !ov.Protections["egress_breaker_persisted"] || !ov.Protections["otp_no_replay"] || !ov.Protections["sidecar_chain_proxy"] {
		t.Fatalf("unexpected protection flags: %+v", ov.Protections)
	}

	g := ov.RiskGraph
	if len(g.EgressClusters) != 1 || g.EgressClusters[0].AccountCount != 2 {
		t.Fatalf("unexpected EgressClusters: %+v", g.EgressClusters)
	}
	if len(g.SubnetClusters) != 1 || g.SubnetClusters[0].AccountCount != 3 {
		t.Fatalf("unexpected SubnetClusters: %+v", g.SubnetClusters)
	}
	if len(g.GeoMismatches) != 2 || g.GeoMismatches[0].MatchStatus != domain.GeoMatchStatusRegionMismatch {
		t.Fatalf("unexpected GeoMismatches: %+v", g.GeoMismatches)
	}
	if len(g.ReprovisionAlerts) != 1 || g.ReprovisionAlerts[0].AccountID != 1 || g.ReprovisionAlerts[0].Severity != domain.RiskSeverityCritical {
		t.Fatalf("unexpected ReprovisionAlerts: %+v", g.ReprovisionAlerts)
	}
	if len(g.FamilyContagion) != 1 || g.FamilyContagion[0].OrganizerID != 3 || g.FamilyContagion[0].BlastRadiusCount != 4 {
		t.Fatalf("unexpected FamilyContagion: %+v", g.FamilyContagion)
	}
	if len(g.VelocityAlerts) != 1 || g.VelocityAlerts[0].AccountID != 2 || g.VelocityAlerts[0].Count24h != 5 {
		t.Fatalf("unexpected VelocityAlerts: %+v", g.VelocityAlerts)
	}
	if g.WarmupSummary.Stage0Count != 1 || g.WarmupSummary.Stage1Count != 1 || g.WarmupSummary.Stage2Count != 1 || g.WarmupSummary.ExemptCount != 1 {
		t.Fatalf("unexpected WarmupSummary: %+v", g.WarmupSummary)
	}
}

func TestAccountSidecarChainProxyPassesUpstreamAndPersona(t *testing.T) {
	var seen map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&seen)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"m1","X-Apple-I-MD-M":"mm1"}}`))
	}))
	defer srv.Close()

	sidecar := applenative.NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second)
	svc, repo, cipher := newTestDeviceService(t, sidecar)
	epCT, _ := cipher.EncryptAccountProxyValue(9, "endpoint", "socks5://127.0.0.1:1080")
	upCT, _ := cipher.EncryptAccountProxyValue(9, "upstream", "http://127.0.0.1:8080")
	acc := domain.Account{
		ID: 9, Email: "chain9@icloud.com", AppleLoginID: "chain9@icloud.com",
		Proxy: &domain.AccountProxyConfig{AccountID: 9, Enabled: true, EndpointCiphertext: epCT, UpstreamCiphertext: upCT},
	}
	repo.accounts[9] = acc

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	pushToken := make([]byte, 32)
	_, _ = rand.Read(pushToken)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:   base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:    "C02CHAIN999",
		IdentityVersion: 3,
		ProfileVersion:  3,
	}

	sc, err := svc.accountSidecar(context.Background(), acc, identity)
	if err != nil {
		t.Fatalf("accountSidecar with chained proxy must succeed, got %v", err)
	}
	if _, err := sc.GetHeaders(context.Background(), rawID, identity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(identity)); err != nil {
		t.Fatalf("GetHeaders via chained sidecar: %v", err)
	}
	if seen["proxy_url"] != "socks5://127.0.0.1:1080" || seen["upstream_proxy_url"] != "http://127.0.0.1:8080" || seen["user_agent"] == "" || seen["os_version"] == "" {
		t.Fatalf("chained proxy or persona fields missing in sidecar payload: %+v", seen)
	}
}

func TestWaitSensitiveOpPaceForAccountUsesPolicySpacingAndRecordsEvent(t *testing.T) {
	now := time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	repo := newFakePhase2Repo()
	pol := domain.DefaultAntiBanPolicy()
	pol.EgressCrossAccountSpacingMs = 6000
	_ = repo.SaveAntiBanPolicy(context.Background(), pol, "test")

	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	svc.antiBan.randIntn = func(int) int { return 0 }
	defer svc.Close()

	acct1 := domain.Account{ID: 101, Email: "a101@icloud.com", Enabled: true}
	acct2 := domain.Account{ID: 102, Email: "a102@icloud.com", Enabled: true}

	if err := svc.WaitSensitiveOpPaceForAccount(context.Background(), acct1); err != nil {
		t.Fatalf("acct1 pace: %v", err)
	}
	// 等待异步 sensitive_op 事件落库
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, _ := repo.CountAccountAntiBanEventsSince(context.Background(), 101, domain.AntiBanEventKindSensitiveOp, now.Add(-time.Hour))
		if c >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for async sensitive_op event persistence")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 同出口(direct)第二个账号应按 policy.EgressCrossAccountSpacingMs(6000ms) 阻塞（剩余 100ms > 15ms 超时），且取消时不占坑
	clockMu.Lock()
	now = now.Add(5900 * time.Millisecond)
	clockMu.Unlock()
	shortCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if err := svc.WaitSensitiveOpPaceForAccount(shortCtx, acct2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected acct2 blocked at +5900ms (<6000ms), got %v", err)
	}
	svc.antiBan.mu.Lock()
	schedAfterCancel := svc.antiBan.lastSensitiveOp[102]
	svc.antiBan.mu.Unlock()
	if !schedAfterCancel.IsZero() {
		t.Fatalf("canceled waiter must not reserve future slot, got %v", schedAfterCancel)
	}
	// 满 6000ms 时立即放行
	clockMu.Lock()
	now = now.Add(100 * time.Millisecond)
	targetAt := now
	clockMu.Unlock()
	if err := svc.WaitSensitiveOpPaceForAccount(context.Background(), acct2); err != nil {
		t.Fatalf("expected acct2 admitted at +6000ms, got %v", err)
	}
	svc.antiBan.mu.Lock()
	sched := svc.antiBan.lastSensitiveOp[102]
	svc.antiBan.mu.Unlock()
	if !sched.Equal(targetAt) {
		t.Fatalf("expected policy EgressCrossAccountSpacingMs=6000ms admission at %v, got %v", targetAt, sched)
	}
}

type orderedBreakerPersistRepo struct {
	*fakePhase2Repo
	targetKey       string
	blockFirstSave  chan struct{}
	firstSaveSeen   chan struct{}
	targetSaveCalls atomic.Int32
	deleteCalls     atomic.Int32
}

func (r *orderedBreakerPersistRepo) SaveEgressBreakerState(ctx context.Context, state domain.EgressBreakerPersistedState) error {
	if state.EgressKey == r.targetKey && r.targetSaveCalls.Add(1) == 1 {
		close(r.firstSaveSeen)
		<-r.blockFirstSave
	}
	return r.fakePhase2Repo.SaveEgressBreakerState(ctx, state)
}

func (r *orderedBreakerPersistRepo) DeleteEgressBreakerState(ctx context.Context, egressKey string) error {
	if egressKey == r.targetKey {
		r.deleteCalls.Add(1)
	}
	return r.fakePhase2Repo.DeleteEgressBreakerState(ctx, egressKey)
}

func TestEgressBreakerAsyncPersistOrderingPreventsStaleOverwrite(t *testing.T) {
	now := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	base := newFakePhase2Repo()
	id := EgressIdentity{Endpoint: "http://proxy-order:8080", AccountID: 1}
	fp := id.Fingerprint()
	repo := &orderedBreakerPersistRepo{
		fakePhase2Repo: base,
		targetKey:      fp,
		blockFirstSave: make(chan struct{}),
		firstSaveSeen:  make(chan struct{}),
	}
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	svc.breaker.now = func() time.Time { return now }
	defer svc.Close()

	// 1. 先触发锁定熔断（第一次写被阻塞在 SaveEgressBreakerState）
	svc.breaker.RecordRiskEvent(id, applenative.ErrAccountLocked)
	select {
	case <-repo.firstSaveSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first breaker save")
	}

	// 2. 在第一次写尚未完成时，连续再触发一次事件后立刻 Reset
	svc.breaker.RecordRiskEvent(id, applenative.ErrRiskBlocked)
	svc.ResetEgressBreaker(fp, false)

	// 3. 放行第一次慢写，后续按 key 串行锁排队的过期中间写必须被跳过，最终以 Reset 删除落盘
	close(repo.blockFirstSave)

	deadline := time.Now().Add(2 * time.Second)
	for {
		base.mu.Lock()
		_, exists := base.breakerStates[fp]
		base.mu.Unlock()
		if repo.deleteCalls.Load() >= 1 && !exists {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected final persisted state deleted after reset; exists=%v targetSaves=%d deletes=%d", exists, repo.targetSaveCalls.Load(), repo.deleteCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 同 key 仅执行第 1 次阻塞写 + 最终 Reset 删除，中间过期的第 2 次 Save 必被单调序列号跳过
	if got := repo.targetSaveCalls.Load(); got != 1 {
		t.Fatalf("expected stale intermediate save skipped by monotonic seq, got targetSaveCalls=%d", got)
	}
}
