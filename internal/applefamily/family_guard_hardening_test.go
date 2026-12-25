package applefamily

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func TestFamilyConnectionHeaderSourceNeverReplaysOTP(t *testing.T) {
	var hits atomic.Int64
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/headers") {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"headers": map[string]string{
					"X-Apple-I-MD":   fmt.Sprintf("conn-md-%d", n),
					"X-Apple-I-MD-M": "conn-mdm",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer sidecarSrv.Close()

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	pushToken := make([]byte, 32)
	_, _ = rand.Read(pushToken)
	repo := &fakeTransportPoolRepo{
		accounts: map[int64]domain.Account{
			5: {ID: 5, Email: "conn@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true},
		},
		devices: map[int64]domain.NativeDevice{
			5: {AccountID: 5, Provider: "sidecar_adi", Provisioned: true, HasAPSCredential: true},
		},
		aps: map[int64]store.AppleAPSDevice{},
	}
	svc := New(repo, nil, config.Config{
		NativeTimeout:      10 * time.Second,
		DeviceSidecarURL:   sidecarSrv.URL,
		DeviceSidecarToken: "0123456789abcdef0123456789abcdef",
	}, nil)
	svc.sidecarPool = nil
	defer svc.Close()

	conn := &familyConnection{
		account: repo.accounts[5],
		device: domain.NativeDeviceSecrets{
			IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
			SerialNumber:  "C02CONN1234",
			APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
		},
		creds: applenative.FamilyCredentials{
			APSToken: pushToken,
			AnisetteHeaders: map[string]string{
				"X-Apple-I-MD":   "stale-initial-md",
				"X-Apple-I-MD-M": "stale-initial-mdm",
			},
		},
	}

	source := svc.familyConnectionHeaderSource(conn)
	h1, err := source(context.Background())
	if err != nil {
		t.Fatalf("first source call: %v", err)
	}
	h2, err := source(context.Background())
	if err != nil {
		t.Fatalf("second source call: %v", err)
	}
	if h1["X-Apple-I-MD"] == "stale-initial-md" || h1["X-Apple-I-MD"] == h2["X-Apple-I-MD"] || hits.Load() != 2 {
		t.Fatalf("expected fresh OTP per call without 3s local cache replay: hits=%d h1=%q h2=%q", hits.Load(), h1["X-Apple-I-MD"], h2["X-Apple-I-MD"])
	}
}

func TestRemoteAnisetteTransientErrorsNeverClearAdiPB(t *testing.T) {
	var primaryMode atomic.Int32 // 1=502, 2=503
	var backupProvisionHits atomic.Int64

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/client_info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0"}`))
		case "/v3/get_headers":
			if primaryMode.Load() == 2 {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			http.Error(w, "bad gateway", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupProvisionHits.Add(1)
		http.Error(w, "should never failover and reprovision", http.StatusInternalServerError)
	}))
	defer backupSrv.Close()

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	originalAdi := base64.StdEncoding.EncodeToString([]byte("existing-valid-adi-pb"))
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:  base64.StdEncoding.EncodeToString(rawID),
		AdiPBB64:       originalAdi,
		AnisetteServer: primarySrv.URL,
		SerialNumber:   "C02ANIS1234",
	}

	hdrs := NewRemoteAnisetteHeaders([]string{primarySrv.URL, backupSrv.URL}, 5*time.Second)
	defer hdrs.Close()

	var saveCalls atomic.Int64
	save := func(updated domain.NativeDeviceSecrets) error {
		saveCalls.Add(1)
		return nil
	}

	// 502 瞬态错误绝不清空 AdiPB 或切换备用服静默 Re-Provision
	primaryMode.Store(1)
	gotID, _, err := hdrs.ensure(context.Background(), identity, nil, save)
	if err == nil {
		t.Fatal("expected error on 502 from primary anisette server")
	}
	if gotID.AdiPBB64 != originalAdi || saveCalls.Load() != 0 || backupProvisionHits.Load() != 0 {
		t.Fatalf("502 must not clear AdiPB or failover: adi=%q saves=%d backupHits=%d", gotID.AdiPBB64, saveCalls.Load(), backupProvisionHits.Load())
	}

	// 503 瞬态错误同样绝不清空 AdiPB
	primaryMode.Store(2)
	gotID, _, err = hdrs.ensure(context.Background(), identity, nil, save)
	if err == nil {
		t.Fatal("expected error on 503 from primary anisette server")
	}
	if gotID.AdiPBB64 != originalAdi || saveCalls.Load() != 0 || backupProvisionHits.Load() != 0 {
		t.Fatalf("503 must not clear AdiPB or failover: adi=%q saves=%d backupHits=%d", gotID.AdiPBB64, saveCalls.Load(), backupProvisionHits.Load())
	}
}

func TestRemoteAnisetteReprovisionOnlyOn45061AndRateLimited(t *testing.T) {
	if !isConfirmedAnisetteUnprovisioned(applenative.ErrAnisetteUnprovisioned) {
		t.Fatal("ErrAnisetteUnprovisioned must be recognized")
	}
	if !isConfirmedAnisetteUnprovisioned(errors.New("apple error -45061")) {
		t.Fatal("-45061 error must be recognized")
	}
	if isConfirmedAnisetteUnprovisioned(errors.New("502 Bad Gateway")) || isConfirmedAnisetteUnprovisioned(context.DeadlineExceeded) {
		t.Fatal("transient errors must never be classified as unprovisioned")
	}

	var getHeadersHits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/client_info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0"}`))
		case "/v3/get_headers":
			getHeadersHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":"Error","message":"ADI error -45061"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 阻止真实外网请求（Provision 阶段会访问 Apple gsaLookupURL，测试中用拦截 transport 立即返回可控错误）
	failProvisionRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("blocked external lookup in unit test")
	})

	cur := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	hdrs := NewRemoteAnisetteHeaders([]string{srv.URL}, 3*time.Second)
	hdrs.now = func() time.Time { return cur }
	defer hdrs.Close()

	var events []AnisetteReprovisionEvent
	hdrs.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(_ context.Context, ev AnisetteReprovisionEvent) {
		events = append(events, ev)
	}))

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:  base64.StdEncoding.EncodeToString(rawID),
		AdiPBB64:       base64.StdEncoding.EncodeToString([]byte("stale-adi")),
		AnisetteServer: srv.URL,
		SerialNumber:   "C02RATE1234",
	}
	ctx := WithAnisetteAccountID(context.Background(), 88)

	// 第 1 次 -45061：允许进入 Re-Provision（观察到 Allowed=true）
	_, _, err1 := hdrs.ensure(ctx, identity, failProvisionRT, func(domain.NativeDeviceSecrets) error { return nil })
	if errors.Is(err1, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("first reprovision should be allowed, got %v", err1)
	}
	// 第 2 次 -45061：仍在 24h 上限 2 次内，允许进入 Re-Provision
	cur = cur.Add(1 * time.Hour)
	_, _, err2 := hdrs.ensure(ctx, identity, failProvisionRT, func(domain.NativeDeviceSecrets) error { return nil })
	if errors.Is(err2, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("second reprovision should be allowed, got %v", err2)
	}
	// 第 3 次 -45061：超出 24h 内 2 次上限，直接返回 ErrAnisetteReprovisionRateLimited 阻断
	cur = cur.Add(1 * time.Hour)
	_, _, err3 := hdrs.ensure(ctx, identity, failProvisionRT, func(domain.NativeDeviceSecrets) error { return nil })
	if !errors.Is(err3, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("third reprovision within 24h must be rate limited, got %v", err3)
	}

	if len(events) != 3 || !events[0].Allowed || !events[1].Allowed || events[2].Allowed || events[2].AccountID != 88 {
		t.Fatalf("unexpected reprovision observer events: %+v", events)
	}

	// 超过 24h 滑动窗口后恢复配额
	cur = cur.Add(24 * time.Hour)
	_, _, err4 := hdrs.ensure(ctx, identity, failProvisionRT, func(domain.NativeDeviceSecrets) error { return nil })
	if errors.Is(err4, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("reprovision after 24h window should be allowed again, got %v", err4)
	}

	// 外部自定义 Limiter 注入优先级高于内置内存限流
	customErr := ErrAnisetteReprovisionRateLimited
	hdrs.SetReprovisionLimiter(anisetteReprovisionLimiterFunc(func(_ context.Context, accountID int64, deviceKey, reason string, _ time.Time) error {
		if accountID != 88 || deviceKey == "" || reason == "" {
			t.Errorf("unexpected limiter args: accountID=%d deviceKey=%q reason=%q", accountID, deviceKey, reason)
		}
		return customErr
	}))
	_, _, err5 := hdrs.ensure(ctx, identity, failProvisionRT, func(domain.NativeDeviceSecrets) error { return nil })
	if !errors.Is(err5, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("expected custom limiter rejection, got %v", err5)
	}
}

type fakePersonaRepo struct {
	fakeTransportPoolRepo
	autoLoginCfg map[int64]domain.AccountAutoLoginConfig
	storeSess    map[int64]store.AppleStoreSession
	proxyTZ      map[int64]string
}

func (r *fakePersonaRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	if cfg, ok := r.autoLoginCfg[id]; ok {
		return cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *fakePersonaRepo) GetAppleStoreSession(_ context.Context, id int64) (store.AppleStoreSession, error) {
	if sess, ok := r.storeSess[id]; ok {
		return sess, nil
	}
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *fakePersonaRepo) GetAccountProxyTimezone(_ context.Context, id int64) (string, error) {
	if tz, ok := r.proxyTZ[id]; ok {
		return tz, nil
	}
	return "", store.ErrNotFound
}

func TestDevicePersonaOverridesDefaultEnUSAndRespectsProxyTimezone(t *testing.T) {
	repo := &fakePersonaRepo{
		fakeTransportPoolRepo: fakeTransportPoolRepo{
			accounts: map[int64]domain.Account{
				1: {ID: 1, Email: "jp@icloud.com"},
				2: {ID: 2, Email: "cn@icloud.com"},
				3: {ID: 3, Email: "us@icloud.com"},
			},
			devices: map[int64]domain.NativeDevice{},
			aps:     map[int64]store.AppleAPSDevice{},
		},
		autoLoginCfg: map[int64]domain.AccountAutoLoginConfig{
			2: {AccountID: 2, Region: "cn"},
			3: {AccountID: 3, Region: "global"},
		},
		storeSess: map[int64]store.AppleStoreSession{
			1: {AccountID: 1, StoreFront: "143462-9,29"}, // JP
			3: {AccountID: 3, StoreFront: "143441-1,29"}, // US
		},
		proxyTZ: map[int64]string{
			3: "America/Chicago",
		},
	}
	svc := &Service{repo: repo, now: time.Now}
	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02PERS1234",
	}

	// 1. 非 US 账号（JP）：即使上游 ClearADI 填了 en_US 与 UTC，也必须用权威 JP LocaleProfile 覆写。
	upstreamDefault := map[string]string{
		"Accept-Language":    "en-US",
		"X-Apple-Locale":     "en_US",
		"X-Apple-I-Locale":   "en_US",
		"X-Apple-I-TimeZone": "UTC",
	}
	jpHeaders := svc.accountDeviceHeadersMode(context.Background(), 1, identity, upstreamDefault, false)
	if jpHeaders["Accept-Language"] != "ja-JP" || jpHeaders["X-Apple-Locale"] != "ja_JP" || jpHeaders["X-Apple-I-Locale"] != "ja_JP" {
		t.Fatalf("JP locale not overridden: lang=%q locale=%q i-locale=%q", jpHeaders["Accept-Language"], jpHeaders["X-Apple-Locale"], jpHeaders["X-Apple-I-Locale"])
	}
	if jpHeaders["X-Apple-I-TimeZone"] != "Asia/Tokyo" {
		t.Fatalf("JP timezone expected Asia/Tokyo, got %q", jpHeaders["X-Apple-I-TimeZone"])
	}

	// 2. CN 分区账号：上游 en_US 也必须被覆写为 zh-CN / zh_CN / Asia/Shanghai（含 preserveRemotePersona=true）。
	remoteUpstream := map[string]string{
		"X-Mme-Client-Info":  "<MacBookPro16,2> <macOS;14.6.1;23G93> <com.apple.akd/1.0>",
		"User-Agent":         "akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0",
		"Accept-Language":    "en-US",
		"X-Apple-Locale":     "en_US",
		"X-Apple-I-Locale":   "en_US",
		"X-Apple-I-TimeZone": "UTC",
	}
	cnHeaders := svc.accountDeviceHeadersMode(context.Background(), 2, identity, remoteUpstream, true)
	if cnHeaders["Accept-Language"] != "zh-CN" || cnHeaders["X-Apple-Locale"] != "zh_CN" || cnHeaders["X-Apple-I-Locale"] != "zh_CN" || cnHeaders["X-Apple-I-TimeZone"] != "Asia/Shanghai" {
		t.Fatalf("CN remote persona not overridden: %+v", cnHeaders)
	}

	// 3. 代理真实 IANA 时区优先于随机/确定性美区时区及上游 UTC：repo 级注入。
	usHeaders := svc.accountDeviceHeadersMode(context.Background(), 3, identity, upstreamDefault, false)
	if usHeaders["X-Apple-I-TimeZone"] != "America/Chicago" || usHeaders["X-Mme-Timezone"] != "America/Chicago" {
		t.Fatalf("expected repo proxy timezone America/Chicago, got %q / %q", usHeaders["X-Apple-I-TimeZone"], usHeaders["X-Mme-Timezone"])
	}

	// 4. Context 注入的代理时区优先级最高；回调注入次之。
	svc.SetProxyTimezoneResolver(func(context.Context, int64) string { return "America/Denver" })
	usResolver := svc.accountDeviceHeadersMode(context.Background(), 3, identity, upstreamDefault, false)
	if usResolver["X-Apple-I-TimeZone"] != "America/Denver" {
		t.Fatalf("expected resolver proxy timezone America/Denver, got %q", usResolver["X-Apple-I-TimeZone"])
	}
	usCtx := svc.accountDeviceHeadersMode(WithProxyTimezone(context.Background(), "America/Los_Angeles"), 3, identity, upstreamDefault, false)
	if usCtx["X-Apple-I-TimeZone"] != "America/Los_Angeles" {
		t.Fatalf("expected context proxy timezone America/Los_Angeles, got %q", usCtx["X-Apple-I-TimeZone"])
	}
	// 非法时区忽略，安全回退到 resolver
	usInvalidCtx := svc.accountDeviceHeadersMode(WithProxyTimezone(context.Background(), "Mars/Olympus"), 3, identity, upstreamDefault, false)
	if usInvalidCtx["X-Apple-I-TimeZone"] != "America/Denver" {
		t.Fatalf("invalid context timezone must fall back to valid resolver, got %q", usInvalidCtx["X-Apple-I-TimeZone"])
	}
}

func TestAPSKeepaliveAndReconnectJitterHardening(t *testing.T) {
	if apsKeepaliveInterval != 12*time.Hour {
		t.Fatalf("expected apsKeepaliveInterval=12h, got %v", apsKeepaliveInterval)
	}
	minD := apsKeepaliveJitterInterval(apsKeepaliveInterval, func() float64 { return 0.0 })
	midD := apsKeepaliveJitterInterval(apsKeepaliveInterval, func() float64 { return 0.5 })
	maxD := apsKeepaliveJitterInterval(apsKeepaliveInterval, func() float64 { return 1.0 })
	if minD != time.Duration(float64(12*time.Hour)*0.8) || midD != 12*time.Hour || maxD != time.Duration(float64(12*time.Hour)*1.2) {
		t.Fatalf("unexpected keepalive jitter range: min=%v mid=%v max=%v", minD, midD, maxD)
	}

	// 验证 APS 重连退避阶梯与最大连续失败熔断
	backoff := apsReconnectInitialBackoff
	for fail := 1; fail < apsReconnectMaxConsecutive; fail++ {
		next, tripped := apsNextReconnectBackoff(fail, backoff)
		if tripped {
			t.Fatalf("unexpected breaker trip at failure %d", fail)
		}
		if fail < apsReconnectBreakerThreshold && next > apsReconnectNormalMaxBackoff {
			t.Fatalf("normal phase backoff exceeded 48s at fail %d: %v", fail, next)
		}
		if fail >= apsReconnectBreakerThreshold && (next <= apsReconnectNormalMaxBackoff || next > apsReconnectBreakerMaxBackoff) {
			t.Fatalf("breaker phase backoff out of range at fail %d: %v", fail, next)
		}
		backoff = next
	}
	if _, tripped := apsNextReconnectBackoff(apsReconnectMaxConsecutive, backoff); !tripped {
		t.Fatalf("expected reconnect breaker trip at %d consecutive failures", apsReconnectMaxConsecutive)
	}

	// 验证自动审批重试延迟不再是固定 800ms，具备指数退避与抖动
	d1Low := apsAutoApproveRetryDelay(1, func() float64 { return 0.0 })
	d1High := apsAutoApproveRetryDelay(1, func() float64 { return 1.0 })
	d2Low := apsAutoApproveRetryDelay(2, func() float64 { return 0.0 })
	if d1Low >= d1High || d1Low < 500*time.Millisecond || d1High > 1200*time.Millisecond {
		t.Fatalf("unexpected attempt 1 jitter bounds: low=%v high=%v", d1Low, d1High)
	}
	if d2Low <= d1Low {
		t.Fatalf("expected exponential growth on attempt 2: d1Low=%v d2Low=%v", d1Low, d2Low)
	}
}

type failingRiskAntiBanRepo struct {
	*fakeAntiBanRepo
	lookupErr error
}

func (r *failingRiskAntiBanRepo) GetAccountRiskState(ctx context.Context, accountID int64) (domain.AccountRiskState, error) {
	if r.lookupErr != nil {
		return domain.AccountRiskState{}, r.lookupErr
	}
	return r.fakeAntiBanRepo.GetAccountRiskState(ctx, accountID)
}

func TestIsAccountRiskFrozenFailClosedOnDBError(t *testing.T) {
	base := newFakeAntiBanRepo()
	repo := &failingRiskAntiBanRepo{
		fakeAntiBanRepo: base,
		lookupErr:       errors.New("sqlite busy: database locked"),
	}
	svc := &Service{
		repo: repo,
		now:  time.Now,
	}
	if !svc.IsAccountRiskFrozen(context.Background(), 42) {
		t.Fatal("IsAccountRiskFrozen must fail-closed (return true) when DB lookup fails")
	}
	if err := svc.CheckAntiBanGuard(context.Background(), domain.Account{ID: 42}, false); !errors.Is(err, ErrAccountRiskFrozen) {
		t.Fatalf("CheckAntiBanGuard must reject account when DB lookup fails, got %v", err)
	}

	// 恢复正常查询后返回健康
	repo.lookupErr = nil
	if svc.IsAccountRiskFrozen(context.Background(), 42) {
		t.Fatal("healthy account should not be frozen once DB recovers")
	}
}

func TestWaitSensitiveOpPaceUnboundedAndCrossAccountEgress(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	cipher, err := secure.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	repo := newFakeAntiBanRepo()
	pol := domain.DefaultAntiBanPolicy()
	pol.SensitiveOpMinSpacingMs = 3000
	_ = repo.SaveAntiBanPolicy(context.Background(), pol, "test")
	svc := &Service{
		repo:   repo,
		cipher: cipher,
		now:    clock,
	}
	// 1. 同账号策略超过 1500ms（如 3000ms）时不再被截断在 1400ms
	svc.antiBan.mu.Lock()
	svc.antiBan.policy = pol
	svc.antiBan.policyCached = true
	svc.antiBan.policyLoadedAt = now
	svc.antiBan.randIntn = func(n int) int { return n - 1 } // 取最大抖动
	svc.antiBan.mu.Unlock()

	if err := svc.WaitSensitiveOpPace(context.Background(), 100); err != nil {
		t.Fatalf("first pace failed: %v", err)
	}
	// 1a. 在 3600ms (3000ms + 20% 抖动) 到达前，取消等待不应提前放行，也不得占坑 lastSensitiveOp
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := svc.WaitSensitiveOpPace(cctx, 100); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded before 3600ms pacing, got %v", err)
	}
	svc.antiBan.mu.Lock()
	afterCancel := svc.antiBan.lastSensitiveOp[100]
	svc.antiBan.mu.Unlock()
	if !afterCancel.Equal(now) {
		t.Fatalf("canceled waiter must not reserve future slot, got %v want %v", afterCancel, now)
	}
	// 1b. 时钟推进到 3500ms 仍阻塞（剩余 100ms > 15ms 超时），推进到 3600ms 立即放行（证明 >1500ms 未被截断）
	mu.Lock()
	now = now.Add(3500 * time.Millisecond)
	mu.Unlock()
	nearCtx, nearCancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer nearCancel()
	if err := svc.WaitSensitiveOpPace(nearCtx, 100); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected wait at +3500ms (<3600ms), got %v", err)
	}
	mu.Lock()
	now = now.Add(100 * time.Millisecond)
	targetAt := now
	mu.Unlock()
	if err := svc.WaitSensitiveOpPace(context.Background(), 100); err != nil {
		t.Fatalf("expected immediate admission at +3600ms, got %v", err)
	}
	svc.antiBan.mu.Lock()
	admittedAt := svc.antiBan.lastSensitiveOp[100]
	svc.antiBan.mu.Unlock()
	if !admittedAt.Equal(targetAt) {
		t.Fatalf("expected admitted timestamp %v, got %v", targetAt, admittedAt)
	}

	// 2. 同出口 IP 跨账号强制错开随机间隔（默认 4000ms + 0..2500ms；测试中可配小间距验证真实等待）
	acct1 := testAccountWithProxy(t, 1, cipher, "http://127.0.0.1:8888", "", 1)
	acct2 := testAccountWithProxy(t, 2, cipher, "http://127.0.0.1:8888", "", 1)
	acct3OtherIP := testAccountWithProxy(t, 3, cipher, "http://127.0.0.1:9999", "", 1)

	mu.Lock()
	now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mu.Unlock()
	svc2 := &Service{
		repo:   newFakeAntiBanRepo(),
		cipher: cipher,
		now:    clock,
	}
	svc2.antiBan.randIntn = func(n int) int { return 500 } // 跨账号默认 4000 + 500 = 4500ms
	if err := svc2.WaitSensitiveOpPaceForAccount(context.Background(), acct1); err != nil {
		t.Fatalf("acct1 pace: %v", err)
	}
	// 不同出口 IP 的 acct3 不应受 acct1 阻塞
	if err := svc2.WaitSensitiveOpPaceForAccount(context.Background(), acct3OtherIP); err != nil {
		t.Fatalf("acct3 other egress should not block: %v", err)
	}
	// 同出口 IP 的 acct2 在 4400ms 前应被阻塞（剩余 100ms > 15ms 超时）且取消后不占坑，在 4500ms 放行
	mu.Lock()
	now = now.Add(4400 * time.Millisecond)
	mu.Unlock()
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer shortCancel()
	if err := svc2.WaitSensitiveOpPaceForAccount(shortCtx, acct2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected acct2 blocked at +4400ms (<4500ms), got %v", err)
	}
	svc2.antiBan.mu.Lock()
	acct2AfterCancel := svc2.antiBan.lastSensitiveOp[2]
	svc2.antiBan.mu.Unlock()
	if !acct2AfterCancel.IsZero() {
		t.Fatalf("canceled cross-account waiter must not reserve slot, got %v", acct2AfterCancel)
	}
	mu.Lock()
	now = now.Add(100 * time.Millisecond)
	crossTargetAt := now
	mu.Unlock()
	if err := svc2.WaitSensitiveOpPaceForAccount(context.Background(), acct2); err != nil {
		t.Fatalf("expected acct2 admitted at +4500ms, got %v", err)
	}
	svc2.antiBan.mu.Lock()
	acct2Sched := svc2.antiBan.lastSensitiveOp[2]
	svc2.antiBan.mu.Unlock()
	if !acct2Sched.Equal(crossTargetAt) {
		t.Fatalf("expected cross-account same-egress admitted at %v, got %v", crossTargetAt, acct2Sched)
	}

	// 验证小间距配置下真实阻塞行为
	svc3 := &Service{repo: newFakeAntiBanRepo(), cipher: cipher, now: time.Now}
	svc3.ConfigureSensitiveOpEgressPace(80*time.Millisecond, 0)
	start := time.Now()
	if err := svc3.WaitSensitiveOpPaceForAccount(context.Background(), acct1); err != nil {
		t.Fatalf("svc3 acct1: %v", err)
	}
	if err := svc3.WaitSensitiveOpPaceForAccount(context.Background(), acct2); err != nil {
		t.Fatalf("svc3 acct2: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 70*time.Millisecond {
		t.Fatalf("expected cross-account egress pace wait >=70ms, got %v", elapsed)
	}
}

func TestRecordAccountRiskOutcomeTriggersFamilyObservation(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	repo := newFakeAntiBanRepo()
	svc := &Service{
		repo:    repo,
		breaker: NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{}),
		now:     func() time.Time { return now },
	}
	svc.SetFamilyGroupResolver(func(_ context.Context, accountID int64) (string, []int64, error) {
		if accountID == 10 {
			return "fam-alpha", []int64{10, 11, 12}, nil
		}
		return "", nil, nil
	})
	var gotObs []FamilyRiskObservation
	svc.SetFamilyRiskCooldownObserver(func(_ context.Context, obs FamilyRiskObservation) {
		gotObs = append(gotObs, obs)
	})

	svc.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 10}, "us", applenative.ErrAccountLocked)

	// 触发者自身被冻结，原有逻辑不变
	if !svc.IsAccountRiskFrozen(context.Background(), 10) {
		t.Fatal("trigger account 10 must be frozen")
	}
	// 同家庭组其他成员进入观察冷却标记，但不被误冻结
	if svc.IsAccountRiskFrozen(context.Background(), 11) || svc.IsAccountRiskFrozen(context.Background(), 12) {
		t.Fatal("family peers should be marked for observation cooldown, not frozen")
	}
	obs11, ok := svc.FamilyRiskObservationForAccount(11)
	if !ok || obs11.FamilyID != "fam-alpha" || obs11.TriggerAccountID != 10 || obs11.ReasonCode != "APPLE_ACCOUNT_LOCKED" {
		t.Fatalf("unexpected peer 11 observation: ok=%v obs=%+v", ok, obs11)
	}
	if _, ok := svc.FamilyRiskObservationForAccount(12); !ok {
		t.Fatal("expected peer 12 to have active family risk observation")
	}
	if len(gotObs) != 1 || len(gotObs[0].MemberAccountIDs) != 2 {
		t.Fatalf("expected observer called once with 2 peers, got %+v", gotObs)
	}

	// 观察冷却过期后自动清除
	now = now.Add(antiBanFamilyObserveCooldownDur + time.Minute)
	if _, ok := svc.FamilyRiskObservationForAccount(11); ok {
		t.Fatal("expected family observation to expire after cooldown window")
	}
}

func TestEgressBreakerPersistExportRestoreAndOnStateChange(t *testing.T) {
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	b1 := NewEgressBreakerWithOptions(clock, EgressBreakerOptions{})
	b1.ConfigureRiskPolicy(2, 30*time.Minute, 30*time.Minute)

	var cbMu sync.Mutex
	var cbKeys []string
	b1.SetOnStateChange(func(_ context.Context, key string, stateJSON string, openUntil *time.Time, trippedByRisk bool, affectedCount int) {
		// 验证回调在锁外执行：回调内部调用 Snapshots() 绝不死锁
		_ = b1.Snapshots()
		if stateJSON == "" {
			t.Errorf("empty stateJSON in OnStateChange for key %q", key)
		}
		cbMu.Lock()
		cbKeys = append(cbKeys, key)
		cbMu.Unlock()
	})

	// 场景 A：已熔断的出口（双号锁定触发共享级联熔断；单号只隔离自身不连坐）
	lockedID1 := EgressIdentity{Endpoint: "http://proxy-a:8080", AccountID: 1}
	lockedID2 := EgressIdentity{Endpoint: "http://proxy-a:8080", AccountID: 2}
	lockedPeer := EgressIdentity{Endpoint: "http://proxy-a:8080", AccountID: 3}
	b1.RecordRiskEvent(lockedID1, applenative.ErrAccountLocked)
	if b1.IsOpen(lockedPeer) {
		t.Fatal("single account lock must not trip shared egress for peer")
	}
	b1.RecordRiskEvent(lockedID2, applenative.ErrAccountLocked)
	if !b1.IsOpen(lockedPeer) {
		t.Fatal("two distinct locked accounts must trip shared risk_cascade")
	}

	// 场景 B：尚未熔断但已有 1 个账号风险事件的级联窗口
	cascadeID1 := EgressIdentity{Endpoint: "http://proxy-b:8080", AccountID: 10}
	cascadeID2 := EgressIdentity{Endpoint: "http://proxy-b:8080", AccountID: 20}
	cascadePeer := EgressIdentity{Endpoint: "http://proxy-b:8080", AccountID: 30}
	b1.RecordRiskEvent(cascadeID1, applenative.ErrRiskBlocked)
	if b1.IsOpen(cascadePeer) {
		t.Fatal("single non-lock risk should not trip shared egress yet")
	}

	cbMu.Lock()
	gotCBCount := len(cbKeys)
	cbMu.Unlock()
	if gotCBCount < 2 {
		t.Fatalf("expected OnStateChange called for risk events, got %d", gotCBCount)
	}

	exported := b1.ExportPersistedStates()
	if len(exported) == 0 {
		t.Fatal("expected non-empty ExportPersistedStates")
	}

	// 模拟容器重启：新建 EgressBreaker 并恢复状态
	b2 := NewEgressBreakerWithOptions(clock, EgressBreakerOptions{})
	b2.ConfigureRiskPolicy(2, 30*time.Minute, 30*time.Minute)
	var restoreCBHits atomic.Int64
	b2.SetOnStateChange(func(context.Context, string, string, *time.Time, bool, int) {
		restoreCBHits.Add(1)
	})
	n := b2.RestorePersistedStates(exported)
	if n != len(exported) {
		t.Fatalf("expected %d restored circuits, got %d", len(exported), n)
	}
	if restoreCBHits.Load() != 0 {
		t.Fatalf("RestorePersistedStates must not trigger OnStateChange, got %d", restoreCBHits.Load())
	}

	// 验证场景 A：活跃熔断在重启后保持打开
	if !b2.IsOpen(lockedPeer) {
		t.Fatal("active lock-cascade egress breaker must remain open after restart restore")
	}

	// 验证场景 B：级联窗口计数在重启后保留，第 2 个账号触发风控立即熔断共享出口
	if b2.IsOpen(cascadePeer) {
		t.Fatal("proxy-b should not be open before second distinct account risk")
	}
	b2.RecordRiskEvent(cascadeID2, applenative.ErrSignInRestricted)
	if !b2.IsOpen(cascadePeer) {
		t.Fatal("second distinct account risk after restart must immediately trip restored cascade window")
	}

	// Reset 也触发 OnStateChange
	beforeReset := restoreCBHits.Load()
	if !b2.Reset(lockedID1.Fingerprint()) {
		t.Fatal("expected Reset to succeed")
	}
	if restoreCBHits.Load() <= beforeReset {
		t.Fatal("expected Reset to notify OnStateChange")
	}
}
