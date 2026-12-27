package applefamily

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
)

func newMockAppleProvisionTransport() http.RoundTripper {
	const lookupPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>urls</key>
  <dict>
    <key>midStartProvisioning</key>
    <string>https://gsa.apple.com/grandslam/GsService2/midStartProvisioning</string>
    <key>midFinishProvisioning</key>
    <string>https://gsa.apple.com/grandslam/GsService2/midFinishProvisioning</string>
  </dict>
</dict>
</plist>`
	const startPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Response</key>
  <dict>
    <key>spim</key>
    <string>mock-spim-token</string>
  </dict>
</dict>
</plist>`
	const finishPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Response</key>
  <dict>
    <key>ptm</key>
    <string>mock-ptm-token</string>
    <key>tk</key>
    <string>mock-tk-token</string>
  </dict>
</dict>
</plist>`

	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "lookup"):
			body = lookupPlist
		case strings.Contains(req.URL.Path, "midStartProvisioning"):
			body = startPlist
		case strings.Contains(req.URL.Path, "midFinishProvisioning"):
			body = finishPlist
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("not found")),
				Request:    req,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/x-xml-plist"}},
			Body:       io.NopCloser(bytes.NewBufferString(body)),
			Request:    req,
		}, nil
	})
}

func newMockWorkingAnisetteServer(t *testing.T, adiBlob string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	adiB64 := base64.StdEncoding.EncodeToString([]byte(adiBlob))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		switch r.URL.Path {
		case "/v3/client_info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0"}`))
		case "/v3/provisioning_session":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			ctx := r.Context()
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"result":"GiveIdentifier"}`)); err != nil {
				return
			}
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"result":"ProvisioningSuccess","adi_pb":"`+adiB64+`"}`)); err != nil {
				return
			}
		case "/v3/get_headers":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":"Headers","X-Apple-I-MD":"md-ok","X-Apple-I-MD-M":"mdm-ok","X-Apple-I-MD-RINFO":"17106176"}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func newBlankNativeIdentity(t *testing.T, server string) domain.NativeDeviceSecrets {
	t.Helper()
	rawID := make([]byte, 16)
	if _, err := rand.Read(rawID); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return domain.NativeDeviceSecrets{
		IdentifierB64:  base64.StdEncoding.EncodeToString(rawID),
		AdiPBB64:       "",
		AnisetteServer: server,
		SerialNumber:   "C02FIRST123",
	}
}

func TestRemoteAnisetteFirstProvisionRateLimitAndAudit(t *testing.T) {
	var serverHits atomic.Int32
	srv := newMockWorkingAnisetteServer(t, "fresh-adi-pb", &serverHits)
	defer srv.Close()

	cur := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	hdrs := NewRemoteAnisetteHeaders([]string{srv.URL}, 3*time.Second)
	hdrs.now = func() time.Time { return cur }
	hdrs.SetReprovisionPolicy(2, 24*time.Hour)
	defer hdrs.Close()

	var events []AnisetteReprovisionEvent
	hdrs.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(_ context.Context, ev AnisetteReprovisionEvent) {
		events = append(events, ev)
	}))

	appleRT := newMockAppleProvisionTransport()
	identity := newBlankNativeIdentity(t, "")
	ctx := WithAnisetteAccountID(context.Background(), 71)

	// 第 1 次首次 provisioning：成功，产生 Allowed=true Reason="first_provision" 事件
	updated1, gotHdrs1, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil })
	if err != nil {
		t.Fatalf("first provision #1 failed: %v", err)
	}
	if updated1.AdiPBB64 == "" || gotHdrs1["X-Apple-I-MD"] != "md-ok" {
		t.Fatalf("unexpected first provision #1 result: adi=%q hdrs=%v", updated1.AdiPBB64, gotHdrs1)
	}

	// 第 2 次首次 provisioning：仍在 24h 上限 2 次内，正常通过
	cur = cur.Add(30 * time.Minute)
	_, _, err = hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil })
	if err != nil {
		t.Fatalf("first provision #2 failed: %v", err)
	}

	// 第 3 次：超出 24h 内 2 次上限，直接返回 ErrAnisetteReprovisionRateLimited 且不打远端 server
	cur = cur.Add(30 * time.Minute)
	hitsBeforeBlock := serverHits.Load()
	_, _, err = hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil })
	if !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("first provision #3 must be rate limited, got %v", err)
	}
	if serverHits.Load() != hitsBeforeBlock {
		t.Fatalf("rate-limited first provision must not hit anisette server: before=%d after=%d", hitsBeforeBlock, serverHits.Load())
	}

	if len(events) != 3 {
		t.Fatalf("expected 3 audit events, got %d: %+v", len(events), events)
	}
	for i := 0; i < 2; i++ {
		if !events[i].Allowed || events[i].Reason != "first_provision" || events[i].Err != nil || events[i].AccountID != 71 || events[i].Endpoint != srv.URL {
			t.Fatalf("unexpected allowed event[%d]: %+v", i, events[i])
		}
	}
	if events[2].Allowed || events[2].Reason != "first_provision" || !errors.Is(events[2].Err, ErrAnisetteReprovisionRateLimited) || events[2].AccountID != 71 || events[2].Endpoint != srv.URL {
		t.Fatalf("unexpected blocked event[2]: %+v", events[2])
	}

	// 超过 24h 滑动窗口后恢复配额
	cur = cur.Add(24 * time.Hour)
	if _, _, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil }); err != nil {
		t.Fatalf("first provision after 24h window should succeed, got %v", err)
	}
}

func TestRemoteAnisetteFirstProvisionFailoverSingleQuota(t *testing.T) {
	t.Run("primary fails backup succeeds consumes single quota and emits single event", func(t *testing.T) {
		var primaryHits, backupHits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			http.Error(w, "primary unavailable", http.StatusBadGateway)
		}))
		defer primarySrv.Close()

		backupSrv := newMockWorkingAnisetteServer(t, "backup-adi-pb", &backupHits)
		defer backupSrv.Close()

		cur := time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC)
		hdrs := NewRemoteAnisetteHeaders([]string{primarySrv.URL, backupSrv.URL}, 3*time.Second)
		hdrs.now = func() time.Time { return cur }
		hdrs.SetReprovisionPolicy(2, 24*time.Hour)
		defer hdrs.Close()

		var events []AnisetteReprovisionEvent
		hdrs.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(_ context.Context, ev AnisetteReprovisionEvent) {
			events = append(events, ev)
		}))

		appleRT := newMockAppleProvisionTransport()
		identity := newBlankNativeIdentity(t, "")
		ctx := WithAnisetteAccountID(context.Background(), 72)

		updated, gotHdrs, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil })
		if err != nil {
			t.Fatalf("failover first provision failed: %v", err)
		}
		if updated.AnisetteServer != backupSrv.URL || gotHdrs["X-Apple-I-MD"] != "md-ok" {
			t.Fatalf("expected backup server result, got server=%q hdrs=%v", updated.AnisetteServer, gotHdrs)
		}
		if primaryHits.Load() == 0 || backupHits.Load() == 0 {
			t.Fatalf("expected failover from primary to backup, hits primary=%d backup=%d", primaryHits.Load(), backupHits.Load())
		}
		if len(events) != 1 {
			t.Fatalf("expected exactly 1 audit event for multi-server failover, got %d: %+v", len(events), events)
		}
		if !events[0].Allowed || events[0].Reason != "first_provision" || events[0].Err != nil || events[0].Endpoint != backupSrv.URL {
			t.Fatalf("unexpected failover audit event: %+v", events[0])
		}

		// 验证刚才只消费了 1 个配额：在 limit=2 下紧接着第 2 次仍可通过，第 3 次才被限流
		cur = cur.Add(1 * time.Minute)
		if _, _, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil }); err != nil {
			t.Fatalf("second attempt under limit=2 should still pass, got %v", err)
		}
		cur = cur.Add(1 * time.Minute)
		if _, _, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil }); !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
			t.Fatalf("third attempt under limit=2 must be rate limited, got %v", err)
		}
	})

	t.Run("all servers fail consumes single quota and emits single Allowed=true error event", func(t *testing.T) {
		srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "down 1", http.StatusBadGateway)
		}))
		defer srv1.Close()
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "down 2", http.StatusServiceUnavailable)
		}))
		defer srv2.Close()

		cur := time.Date(2026, 12, 27, 11, 30, 0, 0, time.UTC)
		hdrs := NewRemoteAnisetteHeaders([]string{srv1.URL, srv2.URL}, 3*time.Second)
		hdrs.now = func() time.Time { return cur }
		hdrs.SetReprovisionPolicy(2, 24*time.Hour)
		defer hdrs.Close()

		var events []AnisetteReprovisionEvent
		hdrs.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(_ context.Context, ev AnisetteReprovisionEvent) {
			events = append(events, ev)
		}))

		identity := newBlankNativeIdentity(t, "")
		ctx := WithAnisetteAccountID(context.Background(), 73)

		_, _, err := hdrs.ensure(ctx, identity, newMockAppleProvisionTransport(), func(domain.NativeDeviceSecrets) error { return nil })
		if !errors.Is(err, applenative.ErrAnisetteFailed) {
			t.Fatalf("expected ErrAnisetteFailed when all servers fail, got %v", err)
		}
		if len(events) != 1 || !events[0].Allowed || events[0].Reason != "first_provision" || !errors.Is(events[0].Err, applenative.ErrAnisetteFailed) || events[0].Endpoint != srv2.URL {
			t.Fatalf("expected exactly 1 Allowed=true failure event, got %+v", events)
		}

		// 验证只占用了 1 个配额：第 2 次仍会尝试远端失败，第 3 次才被限流
		_, _, err2 := hdrs.ensure(ctx, identity, newMockAppleProvisionTransport(), func(domain.NativeDeviceSecrets) error { return nil })
		if !errors.Is(err2, applenative.ErrAnisetteFailed) {
			t.Fatalf("expected second all-fail attempt still allowed, got %v", err2)
		}
		_, _, err3 := hdrs.ensure(ctx, identity, newMockAppleProvisionTransport(), func(domain.NativeDeviceSecrets) error { return nil })
		if !errors.Is(err3, ErrAnisetteReprovisionRateLimited) {
			t.Fatalf("expected third attempt rate limited after 2 quotas, got %v", err3)
		}
	})

	t.Run("context canceled mid-failover still observes once and clears in-flight slot", func(t *testing.T) {
		ctx, cancel := context.WithCancel(WithAnisetteAccountID(context.Background(), 74))
		srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cancel()
			http.Error(w, "slow failure", http.StatusBadGateway)
		}))
		defer srv1.Close()
		var srv2Hits atomic.Int32
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			srv2Hits.Add(1)
			http.Error(w, "should not be reached", http.StatusBadGateway)
		}))
		defer srv2.Close()

		now := time.Date(2026, 12, 27, 11, 45, 0, 0, time.UTC)
		repo := newFakePhase2Repo()
		remote := NewRemoteAnisetteHeaders([]string{srv1.URL, srv2.URL}, 3*time.Second)
		remote.now = func() time.Time { return now }
		defer remote.Close()

		svc := New(repo, nil, config.Config{AnisetteServers: []string{srv1.URL, srv2.URL}, NativeTimeout: 3 * time.Second}, remote)
		svc.now = func() time.Time { return now }
		defer svc.Close()

		_, _, err := remote.ensure(ctx, newBlankNativeIdentity(t, ""), newMockAppleProvisionTransport(), func(domain.NativeDeviceSecrets) error { return nil })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if srv2Hits.Load() != 0 {
			t.Fatalf("canceled context must not attempt second server, got %d hits", srv2Hits.Load())
		}
		svc.antiBan.reprovisionMu.Lock()
		inFlight := len(svc.antiBan.reprovisionInFlight[74])
		svc.antiBan.reprovisionMu.Unlock()
		if inFlight != 0 {
			t.Fatalf("reprovisionInFlight leaked after mid-loop cancel: %d", inFlight)
		}
		count, _ := repo.CountAccountAntiBanEventsSince(context.Background(), 74, domain.AntiBanEventKindReprovision, now.Add(-24*time.Hour))
		if count != 1 {
			t.Fatalf("expected 1 persisted event after mid-loop cancel, got %d", count)
		}
	})
}

func TestRemoteAnisetteFirstProvisionSaveFailureBackoffAndPersistence(t *testing.T) {
	var primaryHits, backupHits atomic.Int32
	primarySrv := newMockWorkingAnisetteServer(t, "primary-adi-pb", &primaryHits)
	defer primarySrv.Close()
	backupSrv := newMockWorkingAnisetteServer(t, "backup-adi-pb", &backupHits)
	defer backupSrv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	repo := newFakePhase2Repo()
	pol := domain.DefaultAntiBanPolicy()
	pol.ReprovisionDailyLimit = 3
	_ = repo.SaveAntiBanPolicy(context.Background(), pol, "test")

	remote := NewRemoteAnisetteHeaders([]string{primarySrv.URL, backupSrv.URL}, 3*time.Second)
	remote.now = getNow
	defer remote.Close()

	svc := New(repo, nil, config.Config{
		AnisetteServers: []string{primarySrv.URL, backupSrv.URL},
		NativeTimeout:   3 * time.Second,
	}, remote)
	svc.now = getNow
	defer svc.Close()

	appleRT := newMockAppleProvisionTransport()
	identity := newBlankNativeIdentity(t, "")
	acctID := int64(81)
	ctx := WithAnisetteAccountID(context.Background(), acctID)
	saveBoom := errors.New("sqlite database is locked")

	checkInFlightZero := func(stage string) {
		t.Helper()
		svc.antiBan.reprovisionMu.Lock()
		got := len(svc.antiBan.reprovisionInFlight[acctID])
		svc.antiBan.reprovisionMu.Unlock()
		if got != 0 {
			t.Fatalf("%s: reprovisionInFlight leaked: got %d want 0", stage, got)
		}
	}

	// 1) 首次 provisioning 在 save() 失败：立刻返回 saveErr，不遍历备服，落库 1 条事件且不泄漏槽位
	_, _, err := remote.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error {
		return saveBoom
	})
	if !errors.Is(err, saveBoom) {
		t.Fatalf("expected save error, got %v", err)
	}
	if backupHits.Load() != 0 {
		t.Fatalf("save failure must stop immediately without failover to backup server, got %d hits", backupHits.Load())
	}
	checkInFlightZero("after save fail #1")

	repo.mu.Lock()
	evCount := len(repo.events)
	var firstEv domain.AccountAntiBanEvent
	if evCount > 0 {
		firstEv = repo.events[0]
	}
	repo.mu.Unlock()
	if evCount != 1 || firstEv.Kind != domain.AntiBanEventKindReprovision || firstEv.Reason != "first_provision" || !strings.Contains(firstEv.Detail, saveBoom.Error()) {
		t.Fatalf("unexpected persisted event after save fail #1: count=%d ev=%+v", evCount, firstEv)
	}

	// 2) 在 30s 退避期内（+10s）立即重试：直接返回 ErrAnisetteReprovisionRateLimited，不发上游 HTTP 请求，不消耗每日配额
	advance(10 * time.Second)
	hitsBeforeBackoff := primaryHits.Load()
	_, _, err = remote.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error {
		return saveBoom
	})
	if !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("retry during 30s save-fail backoff must be rate limited, got %v", err)
	}
	var ra interface{ RetryAfter() time.Duration }
	if !errors.As(err, &ra) || ra.RetryAfter() != 20*time.Second {
		t.Fatalf("expected remaining backoff RetryAfter=20s, got err=%v", err)
	}
	if primaryHits.Load() != hitsBeforeBackoff || backupHits.Load() != 0 {
		t.Fatalf("backoff rejection must not send upstream HTTP requests: primary=%d->%d backup=%d", hitsBeforeBackoff, primaryHits.Load(), backupHits.Load())
	}
	checkInFlightZero("during backoff #1")
	if c, _ := repo.CountAccountAntiBanEventsSince(ctx, acctID, domain.AntiBanEventKindReprovision, getNow().Add(-24*time.Hour)); c != 1 {
		t.Fatalf("backoff rejection must not consume daily quota, got db count=%d", c)
	}

	// 3) 时间推进超过 30s 退避（再 +21s，总 +31s），再次尝试且 save 仍失败：放行重试，退避指数翻倍到 60s
	advance(21 * time.Second)
	_, _, err = remote.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error {
		return saveBoom
	})
	if !errors.Is(err, saveBoom) {
		t.Fatalf("retry after 30s backoff should attempt provision and return save error, got %v", err)
	}
	checkInFlightZero("after save fail #2")
	if c, _ := repo.CountAccountAntiBanEventsSince(ctx, acctID, domain.AntiBanEventKindReprovision, getNow().Add(-24*time.Hour)); c != 2 {
		t.Fatalf("expected db count=2 after second failed save, got %d", c)
	}

	// 校验第 2 次 save 失败后退避为 60s（+45s 时仍被阻断，剩余 15s）
	advance(45 * time.Second)
	hitsBeforeBackoff2 := primaryHits.Load()
	_, _, err = remote.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error {
		return nil
	})
	if !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("retry during 60s exponential backoff must be rate limited, got %v", err)
	}
	if !errors.As(err, &ra) || ra.RetryAfter() != 15*time.Second {
		t.Fatalf("expected remaining exponential backoff RetryAfter=15s, got err=%v", err)
	}
	if primaryHits.Load() != hitsBeforeBackoff2 {
		t.Fatalf("exponential backoff rejection must not hit upstream")
	}

	// 4) 时间推进超过 60s 退避（再 +16s，总 +61s），本次 save 成功：允许重试、成功返回、落库第 3 条、清零退避状态
	advance(16 * time.Second)
	updated, hdrs, err := remote.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error {
		return nil
	})
	if err != nil || updated.AdiPBB64 == "" || hdrs["X-Apple-I-MD"] != "md-ok" {
		t.Fatalf("retry after backoff with healthy save should succeed: err=%v adi=%q hdrs=%v", err, updated.AdiPBB64, hdrs)
	}
	checkInFlightZero("after save success")
	remote.mu.Lock()
	_, stillInBackoffMap := remote.saveFailStates[remote.reprovisionScopeKey(acctID, applenative.DeriveDeviceProfileKey(mustDecodeB64(t, identity.IdentifierB64)))]
	remote.mu.Unlock()
	if stillInBackoffMap {
		t.Fatal("saveFailStates entry must be cleared after successful save")
	}

	// 5) 此时持久化计数已达 ReprovisionDailyLimit=3：即使已无 save 退避，下一次重试仍被持久化计数阻断且不发上游请求
	hitsBeforeDailyLimit := primaryHits.Load()
	_, _, err = remote.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error {
		return nil
	})
	if !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("attempt after reaching ReprovisionDailyLimit=3 must be blocked by persisted count, got %v", err)
	}
	if primaryHits.Load() != hitsBeforeDailyLimit {
		t.Fatalf("persisted daily limit block must not hit upstream")
	}
	checkInFlightZero("after persisted daily limit block")

	// 6) 另测新账号：连续 save 失败直接触及 ReprovisionDailyLimit 后（即使退避已过）同样被持久化计数阻断
	acct2 := int64(82)
	ctx2 := WithAnisetteAccountID(context.Background(), acct2)
	id2 := newBlankNativeIdentity(t, "")
	for i := 0; i < 3; i++ {
		if i > 0 {
			advance(11 * time.Minute)
		}
		_, _, err := remote.ensure(ctx2, id2, appleRT, func(domain.NativeDeviceSecrets) error {
			return saveBoom
		})
		if !errors.Is(err, saveBoom) {
			t.Fatalf("acct2 save fail attempt #%d expected saveBoom, got %v", i+1, err)
		}
	}
	// 推进超过最大退避(10m)，确认阻断来自持久化每日限流而非短退避
	advance(15 * time.Minute)
	hitsBeforeAcct2Limit := primaryHits.Load()
	_, _, err = remote.ensure(ctx2, id2, appleRT, func(domain.NativeDeviceSecrets) error {
		return nil
	})
	if !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("acct2 must be blocked by persisted ReprovisionDailyLimit after 3 save failures, got %v", err)
	}
	if primaryHits.Load() != hitsBeforeAcct2Limit {
		t.Fatalf("acct2 persisted limit block must not hit upstream")
	}
}

func TestRemoteAnisetteReprovision45061SaveFailureBackoff(t *testing.T) {
	var wsHits atomic.Int32
	adiB64 := base64.StdEncoding.EncodeToString([]byte("reprovisioned-adi"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/client_info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0"}`))
		case "/v3/get_headers":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(string(body), adiB64) {
				_, _ = w.Write([]byte(`{"result":"Headers","X-Apple-I-MD":"md-new","X-Apple-I-MD-M":"mdm-new","X-Apple-I-MD-RINFO":"17106176"}`))
				return
			}
			_, _ = w.Write([]byte(`{"result":"Error","message":"ADI error -45061"}`))
		case "/v3/provisioning_session":
			wsHits.Add(1)
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"result":"ProvisioningSuccess","adi_pb":"`+adiB64+`"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cur := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	hdrs := NewRemoteAnisetteHeaders([]string{srv.URL}, 3*time.Second)
	hdrs.now = func() time.Time { return cur }
	hdrs.SetReprovisionPolicy(2, 24*time.Hour)
	defer hdrs.Close()

	var events []AnisetteReprovisionEvent
	hdrs.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(_ context.Context, ev AnisetteReprovisionEvent) {
		events = append(events, ev)
	}))

	identity := newBlankNativeIdentity(t, srv.URL)
	identity.AdiPBB64 = base64.StdEncoding.EncodeToString([]byte("stale-adi"))
	ctx := WithAnisetteAccountID(context.Background(), 89)
	appleRT := newMockAppleProvisionTransport()
	saveErr := errors.New("disk full")

	// 第 1 次 -45061 reprovision 时 save 失败
	_, _, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return saveErr })
	if !errors.Is(err, saveErr) {
		t.Fatalf("expected saveErr, got %v", err)
	}
	if wsHits.Load() != 1 {
		t.Fatalf("expected 1 websocket provision attempt, got %d", wsHits.Load())
	}

	// 退避期内（+5s）重试：返回限流、发 Allowed=false 事件、不扣每日配额且不打远端 websocket
	cur = cur.Add(5 * time.Second)
	_, _, err = hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil })
	if !errors.Is(err, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("expected save-fail backoff rejection on 45061 path, got %v", err)
	}
	if wsHits.Load() != 1 {
		t.Fatalf("backoff must not dial remote provisioning websocket, got %d", wsHits.Load())
	}
	if len(events) != 2 || events[1].Allowed || events[1].Reason != "unprovisioned_45061" {
		t.Fatalf("unexpected events during 45061 backoff: %+v", events)
	}

	// 退避过期（+30s）后重试成功（证明退避期未扣除每日第 2 个配额）并清零退避状态
	cur = cur.Add(30 * time.Second)
	updated, gotHdrs, err := hdrs.ensure(ctx, identity, appleRT, func(domain.NativeDeviceSecrets) error { return nil })
	if err != nil || updated.AdiPBB64 != adiB64 || gotHdrs["X-Apple-I-MD"] != "md-new" {
		t.Fatalf("45061 reprovision after backoff should succeed: err=%v adi=%q hdrs=%v", err, updated.AdiPBB64, gotHdrs)
	}
	if wsHits.Load() != 2 {
		t.Fatalf("expected 2nd websocket provision attempt after backoff, got %d", wsHits.Load())
	}
}

func TestRiskGraphFirstProvisionNoFalsePositiveButAlertsOnRetryOrError(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	repo := newFakePhase2Repo()
	pol := domain.DefaultAntiBanPolicy()
	pol.ReprovisionDailyLimit = 1
	_ = repo.SaveAntiBanPolicy(context.Background(), pol, "test")

	repo.accounts[1] = domain.Account{ID: 1, Email: "new-ok@icloud.com", Enabled: true}
	repo.accounts[2] = domain.Account{ID: 2, Email: "first-err@icloud.com", Enabled: true}
	repo.accounts[3] = domain.Account{ID: 3, Email: "first-twice@icloud.com", Enabled: true}
	repo.accounts[4] = domain.Account{ID: 4, Email: "reprov-45061@icloud.com", Enabled: true}

	repo.events = append(repo.events,
		// 账号 1：单次无错误 first_provision -> dailyLimit=1 时不得误报
		domain.AccountAntiBanEvent{
			AccountID: 1,
			Kind:      domain.AntiBanEventKindReprovision,
			Reason:    "first_provision",
			Detail:    "",
			CreatedAt: now.Add(-1 * time.Hour),
		},
		// 账号 2：单次失败的 first_provision -> 必须产生 Critical 告警
		domain.AccountAntiBanEvent{
			AccountID: 2,
			Kind:      domain.AntiBanEventKindReprovision,
			Reason:    "first_provision",
			Detail:    "sqlite database is locked",
			CreatedAt: now.Add(-1 * time.Hour),
		},
		// 账号 3：两次无错误 first_provision -> 必须产生 Critical 告警
		domain.AccountAntiBanEvent{
			AccountID: 3,
			Kind:      domain.AntiBanEventKindReprovision,
			Reason:    "first_provision",
			Detail:    "",
			CreatedAt: now.Add(-2 * time.Hour),
		},
		domain.AccountAntiBanEvent{
			AccountID: 3,
			Kind:      domain.AntiBanEventKindReprovision,
			Reason:    "first_provision",
			Detail:    "",
			CreatedAt: now.Add(-30 * time.Minute),
		},
		// 账号 4：单次 unprovisioned_45061 -> 必须产生 Critical 告警
		domain.AccountAntiBanEvent{
			AccountID: 4,
			Kind:      domain.AntiBanEventKindReprovision,
			Reason:    "unprovisioned_45061",
			Detail:    "",
			CreatedAt: now.Add(-45 * time.Minute),
		},
	)

	svc := New(repo, nil, config.Config{NativeTimeout: 3 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	ov, err := svc.AntiBanOverview(context.Background())
	if err != nil {
		t.Fatalf("AntiBanOverview: %v", err)
	}

	alertsByAcct := make(map[int64]domain.ReprovisionAlert, len(ov.RiskGraph.ReprovisionAlerts))
	for _, al := range ov.RiskGraph.ReprovisionAlerts {
		alertsByAcct[al.AccountID] = al
	}

	if _, found := alertsByAcct[1]; found {
		t.Fatalf("single successful first_provision under dailyLimit=1 must not alert: %+v", alertsByAcct[1])
	}
	if al, found := alertsByAcct[2]; !found || al.Severity != domain.RiskSeverityCritical || al.Count7d != 1 {
		t.Fatalf("failed first_provision must trigger critical alert, got found=%v alert=%+v", found, al)
	}
	if al, found := alertsByAcct[3]; !found || al.Severity != domain.RiskSeverityCritical || al.Count7d != 2 || al.Count24h != 2 {
		t.Fatalf("repeated first_provision must trigger critical alert, got found=%v alert=%+v", found, al)
	}
	if al, found := alertsByAcct[4]; !found || al.Severity != domain.RiskSeverityCritical || al.LastReason != "unprovisioned_45061" {
		t.Fatalf("unprovisioned_45061 under dailyLimit=1 must trigger critical alert, got found=%v alert=%+v", found, al)
	}
}

func TestRemoteAnisetteFirstProvisionSaveSuccessThenHeaders502StopsFailover(t *testing.T) {
	var primaryProvisionHits, primaryHeadersHits, backupHits atomic.Int32
	adiB64 := base64.StdEncoding.EncodeToString([]byte("primary-persisted-adi"))
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/client_info":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0 CFNetwork/1498.700.2 Darwin/23.6.0"}`))
		case "/v3/provisioning_session":
			primaryProvisionHits.Add(1)
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			ctx := r.Context()
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"result":"GiveIdentifier"}`)); err != nil {
				return
			}
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"result":"ProvisioningSuccess","adi_pb":"`+adiB64+`"}`))
		case "/v3/get_headers":
			if primaryHeadersHits.Add(1) == 1 {
				http.Error(w, "upstream 502", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":"Headers","X-Apple-I-MD":"md-recovered","X-Apple-I-MD-M":"mdm-recovered","X-Apple-I-MD-RINFO":"17106176"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer primarySrv.Close()

	backupSrv := newMockWorkingAnisetteServer(t, "backup-should-not-overwrite", &backupHits)
	defer backupSrv.Close()

	cur := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	hdrs := NewRemoteAnisetteHeaders([]string{primarySrv.URL, backupSrv.URL}, 3*time.Second)
	hdrs.now = func() time.Time { return cur }
	hdrs.SetReprovisionPolicy(2, 24*time.Hour)
	defer hdrs.Close()

	var events []AnisetteReprovisionEvent
	hdrs.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(_ context.Context, ev AnisetteReprovisionEvent) {
		events = append(events, ev)
	}))

	var saveCalls int
	var savedIdentity domain.NativeDeviceSecrets
	appleRT := newMockAppleProvisionTransport()
	identity := newBlankNativeIdentity(t, "")
	ctx := WithAnisetteAccountID(context.Background(), 79)

	// 首次 Provision 成功落库，随后同节点 get_headers 502：
	// 必须立即停止切服、保留新身份、透传错误且记录 Err!=nil 审计事件。
	updated, gotHdrs, err := hdrs.ensure(ctx, identity, appleRT, func(next domain.NativeDeviceSecrets) error {
		saveCalls++
		savedIdentity = next
		return nil
	})
	if err == nil {
		t.Fatal("expected error when get_headers returns 502 after save")
	}
	if gotHdrs != nil {
		t.Fatalf("expected nil headers on 502, got %v", gotHdrs)
	}
	if saveCalls != 1 {
		t.Fatalf("save must be called exactly once, got %d", saveCalls)
	}
	if backupHits.Load() != 0 {
		t.Fatalf("must not failover to backup server after identity saved, backupHits=%d", backupHits.Load())
	}
	if primaryProvisionHits.Load() != 1 {
		t.Fatalf("expected 1 primary provision call, got %d", primaryProvisionHits.Load())
	}
	if updated.AdiPBB64 != adiB64 || updated.AnisetteServer != primarySrv.URL || savedIdentity.AdiPBB64 != adiB64 {
		t.Fatalf("saved primary identity must be preserved, got updated=%+v saved=%+v", updated, savedIdentity)
	}
	if len(events) != 1 || !events[0].Allowed || events[0].Err == nil || events[0].Endpoint != primarySrv.URL {
		t.Fatalf("expected 1 failed first_provision audit event on primary, got %+v", events)
	}

	// 后续复用已保存的身份重试，应直接请求 Headers 成功，不再重新 Provision。
	cur = cur.Add(5 * time.Second)
	updated2, gotHdrs2, err := hdrs.ensure(ctx, updated, appleRT, func(domain.NativeDeviceSecrets) error {
		saveCalls++
		return nil
	})
	if err != nil {
		t.Fatalf("retry with persisted identity failed: %v", err)
	}
	if gotHdrs2["X-Apple-I-MD"] != "md-recovered" || updated2.AdiPBB64 != adiB64 {
		t.Fatalf("unexpected retry result: hdrs=%v id=%+v", gotHdrs2, updated2)
	}
	if saveCalls != 1 || primaryProvisionHits.Load() != 1 || backupHits.Load() != 0 {
		t.Fatalf("retry must reuse saved identity without reprovision: saveCalls=%d primaryProv=%d backupHits=%d", saveCalls, primaryProvisionHits.Load(), backupHits.Load())
	}
}

func TestRemoteAnisetteSaveFailStatesPeriodicPrune(t *testing.T) {
	cur := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	hdrs := NewRemoteAnisetteHeaders([]string{"http://127.0.0.1:6969"}, 3*time.Second)
	hdrs.now = func() time.Time { return cur }
	defer hdrs.Close()

	// 记录若干将被删除账号的保存失败状态
	hdrs.recordSaveFail("acct:9001", cur)
	hdrs.recordSaveFail("acct:9002", cur)
	hdrs.recordSaveFail("acct:9003", cur)

	// 推进超过 24h 窗口后再访问其他账号，应自动清理全部过期孤儿条目
	cur = cur.Add(defaultAnisetteReprovisionWindow + time.Minute)
	if err := hdrs.checkSaveFailBackoff("acct:9999", cur); err != nil {
		t.Fatalf("checkSaveFailBackoff for unrelated account failed: %v", err)
	}

	hdrs.mu.Lock()
	remaining := len(hdrs.saveFailStates)
	hdrs.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected expired saveFailStates entries to be pruned, got %d remaining", remaining)
	}

	// 超过阈值（>64 条活跃未过期记录）连续访问时，须受最短清理间隔保护，避免 O(N^2) 锁内反复全表扫描。
	for i := 0; i < anisetteSaveFailPruneThreshold+10; i++ {
		hdrs.recordSaveFail("acct:burst-"+string(rune('a'+i%26))+"-"+time.Duration(i).String(), cur)
	}
	hdrs.mu.Lock()
	firstPruneAt := hdrs.lastSaveFailPrune
	hdrs.mu.Unlock()
	if firstPruneAt.IsZero() {
		t.Fatal("expected lastSaveFailPrune to be set")
	}

	// 在最短清理间隔（1m）内连续记录与检查，不应再次触发全表扫描（lastSaveFailPrune 保持不变）
	cur = cur.Add(10 * time.Second)
	for i := 0; i < 10; i++ {
		_ = hdrs.checkSaveFailBackoff("acct:other", cur)
		hdrs.recordSaveFail("acct:burst-extra-"+time.Duration(i).String(), cur)
	}
	hdrs.mu.Lock()
	secondPruneAt := hdrs.lastSaveFailPrune
	hdrs.mu.Unlock()
	if !secondPruneAt.Equal(firstPruneAt) {
		t.Fatalf("expected prune throttled within fast interval, first=%v second=%v", firstPruneAt, secondPruneAt)
	}

	// 超过 24h（同时 > 1m 最短间隔）后，再次访问应一次性回收全部过期条目
	cur = cur.Add(defaultAnisetteReprovisionWindow + time.Minute)
	if err := hdrs.checkSaveFailBackoff("acct:after-burst", cur); err != nil {
		t.Fatalf("checkSaveFailBackoff after burst expiry failed: %v", err)
	}
	hdrs.mu.Lock()
	finalRemaining := len(hdrs.saveFailStates)
	finalPruneAt := hdrs.lastSaveFailPrune
	hdrs.mu.Unlock()
	if finalRemaining != 0 || !finalPruneAt.Equal(cur) {
		t.Fatalf("expected burst entries pruned after expiry, remaining=%d lastPrune=%v want=%v", finalRemaining, finalPruneAt, cur)
	}
}

func mustDecodeB64(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	return raw
}
