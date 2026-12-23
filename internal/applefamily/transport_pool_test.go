package applefamily

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func testAccountWithProxy(t *testing.T, id int64, cipher *secure.Cipher, endpoint, upstream string, rev int64) domain.Account {
	t.Helper()
	acct := domain.Account{
		ID:          id,
		Name:        fmt.Sprintf("acct-%d", id),
		Email:       fmt.Sprintf("u%d@icloud.com", id),
		MailboxType: domain.MailboxTypeICloud,
		Enabled:     true,
	}
	if endpoint != "" {
		encEP, err := cipher.EncryptAccountProxyValue(id, "endpoint", endpoint)
		if err != nil {
			t.Fatalf("encrypt proxy endpoint: %v", err)
		}
		var encUP string
		if upstream != "" {
			encUP, err = cipher.EncryptAccountProxyValue(id, "upstream", upstream)
			if err != nil {
				t.Fatalf("encrypt proxy upstream: %v", err)
			}
		}
		acct.Proxy = &domain.AccountProxyConfig{
			AccountID:          id,
			Enabled:            true,
			EndpointCiphertext: encEP,
			UpstreamCiphertext: encUP,
			Revision:           rev,
		}
	}
	return acct
}

func TestFamilyTransportPoolReuseAndIsolation(t *testing.T) {
	cipher, err := secure.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	svc := New(newFakeAntiBanRepo(), cipher, config.Config{NativeTimeout: 10 * time.Second}, nil)
	defer svc.Close()

	acct1Direct := testAccountWithProxy(t, 1, cipher, "", "", 0)
	acct2Direct := testAccountWithProxy(t, 2, cipher, "", "", 0)
	acct1ProxyA := testAccountWithProxy(t, 1, cipher, "http://user1:pass1@127.0.0.1:8080", "", 1)
	acct1ProxyB := testAccountWithProxy(t, 1, cipher, "http://user2:pass2@127.0.0.1:8080", "", 1)
	acct1ProxyChain := testAccountWithProxy(t, 1, cipher, "http://user1:pass1@127.0.0.1:8080", "socks5://127.0.0.1:1080", 1)
	acct1ProxyARev2 := testAccountWithProxy(t, 1, cipher, "http://user1:pass1@127.0.0.1:8080", "", 2)
	acct2ProxyA := testAccountWithProxy(t, 2, cipher, "http://user1:pass1@127.0.0.1:8080", "", 1)

	tr1a, err := svc.familyTransport(acct1Direct)
	if err != nil {
		t.Fatalf("familyTransport acct1 direct: %v", err)
	}
	tr1b, err := svc.familyTransport(acct1Direct)
	if err != nil {
		t.Fatalf("familyTransport acct1 direct second: %v", err)
	}
	if tr1a != tr1b {
		t.Fatal("expected same account+direct to reuse identical *http.Transport")
	}
	if tr1a.DisableKeepAlives || tr1a.MaxIdleConns != 16 || tr1a.MaxIdleConnsPerHost != 8 || tr1a.IdleConnTimeout != 60*time.Second {
		t.Fatalf("unexpected pool transport tuning: DisableKeepAlives=%v MaxIdleConns=%d MaxIdleConnsPerHost=%d IdleConnTimeout=%v",
			tr1a.DisableKeepAlives, tr1a.MaxIdleConns, tr1a.MaxIdleConnsPerHost, tr1a.IdleConnTimeout)
	}
	if tr1a.TLSClientConfig == nil || tr1a.TLSClientConfig.RootCAs == nil || tr1a.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		t.Fatal("expected pooled transport to have hardened TLSClientConfig with Apple RootCAs")
	}

	// HTTP/1.1 pool must be isolated from HTTP/2 pool while reusing within itself.
	h1a, err := svc.familyTransportHTTP1(acct1Direct)
	if err != nil {
		t.Fatalf("familyTransportHTTP1 acct1 direct: %v", err)
	}
	h1b, err := svc.familyTransportHTTP1(acct1Direct)
	if err != nil {
		t.Fatalf("familyTransportHTTP1 acct1 direct second: %v", err)
	}
	if h1a != h1b {
		t.Fatal("expected same account+direct HTTP/1.1 to reuse identical *http.Transport")
	}
	if h1a == tr1a {
		t.Fatal("expected HTTP/1.1 and HTTP/2 transports to be strictly isolated")
	}
	if h1a.ForceAttemptHTTP2 || len(h1a.TLSClientConfig.NextProtos) != 1 || h1a.TLSClientConfig.NextProtos[0] != "http/1.1" {
		t.Fatalf("expected HTTP/1.1 transport config, got ForceAttemptHTTP2=%v NextProtos=%v", h1a.ForceAttemptHTTP2, h1a.TLSClientConfig.NextProtos)
	}

	tr2Direct, err := svc.familyTransport(acct2Direct)
	if err != nil {
		t.Fatalf("familyTransport acct2 direct: %v", err)
	}
	if tr2Direct == tr1a {
		t.Fatal("different accounts must never share a transport")
	}

	tr1PA, err := svc.familyTransport(acct1ProxyA)
	if err != nil {
		t.Fatalf("familyTransport acct1 proxy A: %v", err)
	}
	tr1PB, err := svc.familyTransport(acct1ProxyB)
	if err != nil {
		t.Fatalf("familyTransport acct1 proxy B: %v", err)
	}
	tr1Chain, err := svc.familyTransport(acct1ProxyChain)
	if err != nil {
		t.Fatalf("familyTransport acct1 proxy chain: %v", err)
	}
	tr1Rev2, err := svc.familyTransport(acct1ProxyARev2)
	if err != nil {
		t.Fatalf("familyTransport acct1 proxy A rev2: %v", err)
	}
	tr2PA, err := svc.familyTransport(acct2ProxyA)
	if err != nil {
		t.Fatalf("familyTransport acct2 proxy A: %v", err)
	}

	all := []*http.Transport{tr1a, h1a, tr2Direct, tr1PA, tr1PB, tr1Chain, tr1Rev2, tr2PA}
	seen := make(map[*http.Transport]int, len(all))
	for idx, tr := range all {
		if prev, dup := seen[tr]; dup {
			t.Fatalf("transport collision between slot %d and slot %d", prev, idx)
		}
		seen[tr] = idx
	}

	// Ensure unpooled single-use wrapper detaches from the pooled transport.
	observedH1 := svc.familyHTTPTransport(h1a)
	singleUse := observeEgressTransport(observedH1, true)
	obs, ok := singleUse.(egressObservedTransport)
	if !ok || obs.pooled {
		t.Fatalf("expected unpooled single-use transport, got %#v", singleUse)
	}

	// ForceHTTP1Transport must keep the pooled HTTP/1.1 wrapper intact (no Clone).
	kept := applenative.ForceHTTP1Transport(observedH1, false)
	keptObs, ok := kept.(egressObservedTransport)
	if !ok || !keptObs.pooled {
		t.Fatalf("expected ForceHTTP1Transport to preserve pooled HTTP/1.1 transport, got %#v", kept)
	}

	// RequireDedicatedProxy must reject even when a direct transport is already cached.
	if _, err := svc.UpdateAntiBanPolicy(context.Background(), domain.AntiBanPolicy{RequireDedicatedProxy: true}, "1"); err != nil {
		t.Fatalf("update anti-ban policy: %v", err)
	}
	if _, err := svc.familyTransport(acct1Direct); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("expected ErrDedicatedProxyRequired on cached direct transport, got %v", err)
	}
}

func TestFamilyTransportKeepAliveNotClosedByFamilyConnectionClose(t *testing.T) {
	var acceptedConns atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			acceptedConns.Add(1)
		}
	}
	server.Start()
	defer server.Close()

	svc := New(nil, nil, config.Config{NativeTimeout: 10 * time.Second}, nil)
	defer svc.Close()

	acct := domain.Account{ID: 77, Email: "keepalive@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	h1Tr, err := svc.familyTransportHTTP1(acct)
	if err != nil {
		t.Fatalf("familyTransportHTTP1: %v", err)
	}
	pooled := svc.isPooledFamilyTransport(h1Tr)
	if !pooled {
		t.Fatal("expected h1Tr to be pooled")
	}

	for i := 0; i < 3; i++ {
		rt := svc.familyHTTPTransport(h1Tr)
		fc := applenative.NewFamilyClient(rt, 5*time.Second)
		conn := &familyConnection{
			account:         acct,
			transport:       h1Tr,
			pooledTransport: pooled,
			client:          fc,
		}
		httpClient := &http.Client{Transport: rt, Timeout: 5 * time.Second}
		resp, reqErr := httpClient.Get(server.URL)
		if reqErr != nil {
			t.Fatalf("request %d failed: %v", i, reqErr)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		conn.close()
	}

	if got := acceptedConns.Load(); got != 1 {
		t.Fatalf("expected exactly 1 TCP connection reused across 3 close() cycles, got %d", got)
	}
}

func TestFamilyTransportPoolLRUAndEviction(t *testing.T) {
	cipher, err := secure.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	svc := New(nil, cipher, config.Config{NativeTimeout: 10 * time.Second}, nil)
	defer svc.Close()

	firstAcct := domain.Account{ID: 1, Email: "a1@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	secondAcct := domain.Account{ID: 2, Email: "a2@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}

	tr1, err := svc.familyTransport(firstAcct)
	if err != nil {
		t.Fatalf("acct 1: %v", err)
	}
	tr2, err := svc.familyTransport(secondAcct)
	if err != nil {
		t.Fatalf("acct 2: %v", err)
	}

	for id := int64(3); id <= familyTransportPoolLimit; id++ {
		acct := domain.Account{ID: id, Email: fmt.Sprintf("a%d@icloud.com", id), MailboxType: domain.MailboxTypeICloud, Enabled: true}
		if _, err := svc.familyTransport(acct); err != nil {
			t.Fatalf("acct %d: %v", id, err)
		}
	}
	// Touch acct 1 so acct 2 becomes the least recently used entry.
	tr1Again, err := svc.familyTransport(firstAcct)
	if err != nil || tr1Again != tr1 {
		t.Fatalf("expected acct 1 to remain cached before eviction")
	}
	extraAcct := domain.Account{ID: familyTransportPoolLimit + 1, Email: "extra@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	if _, err := svc.familyTransport(extraAcct); err != nil {
		t.Fatalf("extra acct: %v", err)
	}

	svc.familyTransportMu.Lock()
	poolSize := len(svc.familyTransports)
	setSize := len(svc.familyTransportSet)
	svc.familyTransportMu.Unlock()
	if poolSize != familyTransportPoolLimit || setSize != familyTransportPoolLimit {
		t.Fatalf("expected pool capped at %d, got map=%d set=%d", familyTransportPoolLimit, poolSize, setSize)
	}
	if svc.isPooledFamilyTransport(tr2) {
		t.Fatal("expected least recently used acct 2 transport to be evicted")
	}
	if !svc.isPooledFamilyTransport(tr1) {
		t.Fatal("expected recently touched acct 1 transport to remain pooled")
	}

	// Proxy change eviction drops old route transports for that account.
	changedAcct := testAccountWithProxy(t, 1, cipher, "http://127.0.0.1:9090", "", 1)
	svc.evictFamilyTransportsForAccount(1, changedAcct, nil)
	if svc.isPooledFamilyTransport(tr1) {
		t.Fatal("expected acct 1 old direct transport to be evicted on proxy change")
	}

	// Service.Close() tears down the entire pool.
	svc.Close()
	svc.familyTransportMu.Lock()
	remaining := len(svc.familyTransportSet)
	svc.familyTransportMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected pool cleared after Service.Close(), got %d", remaining)
	}
}

func TestAnisetteHeadersNeverReplayOTP(t *testing.T) {
	defer func() {
		invalidateAnisetteHeadersCache("pk-test-ttl")
		invalidateAnisetteHeadersCache("pk-test-sf")
		invalidateAnisetteHeadersCache("pk-test-inv")
		invalidateAnisetteHeadersCache("pk-test-err")
		invalidateAnisetteHeadersCache("pk-test-race")
	}()

	// 1. 连续两次请求绝不命中缓存重放，每次均必须铸造新鲜递增 OTP，且外部修改返回 map 不影响下次调用。
	var calls atomic.Int64
	fetchTTL := func() (map[string]string, error) {
		n := calls.Add(1)
		return map[string]string{
			"X-Apple-I-MD":   fmt.Sprintf("md-%d", n),
			"X-Apple-I-MD-M": "mdm-1",
		}, nil
	}
	h1, err := loadAnisetteHeadersCached(context.Background(), "pk-test-ttl", 10, "pk-test-ttl\x00k1", true, fetchTTL)
	if err != nil || h1["X-Apple-I-MD"] != "md-1" {
		t.Fatalf("first fetch unexpected: h=%v err=%v", h1, err)
	}
	h1["X-Apple-I-MD"] = "mutated"
	h2, err := loadAnisetteHeadersCached(context.Background(), "pk-test-ttl", 10, "pk-test-ttl\x00k1", true, fetchTTL)
	if err != nil || h2["X-Apple-I-MD"] != "md-2" || calls.Load() != 2 {
		t.Fatalf("expected fresh OTP without cache replay, got h=%v calls=%d err=%v", h2, calls.Load(), err)
	}
	h3, err := loadAnisetteHeadersCached(context.Background(), "pk-test-ttl", 10, "pk-test-ttl\x00k1", true, fetchTTL)
	if err != nil || h3["X-Apple-I-MD"] != "md-3" || calls.Load() != 3 {
		t.Fatalf("expected fresh OTP on third call, got h=%v calls=%d err=%v", h3, calls.Load(), err)
	}

	// 2. 并发请求同样各自铸造独立一次性 OTP，绝不跨请求共享同一 X-Apple-I-MD。
	var sfCalls atomic.Int64
	gate := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			h, fErr := loadAnisetteHeadersCached(context.Background(), "pk-test-sf", 11, "pk-test-sf\x00k", true, func() (map[string]string, error) {
				<-gate
				n := sfCalls.Add(1)
				return map[string]string{"X-Apple-I-MD": fmt.Sprintf("sf-%d", n), "X-Apple-I-MD-M": "m"}, nil
			})
			if fErr != nil {
				t.Errorf("goroutine %d error: %v", idx, fErr)
				return
			}
			results[idx] = h["X-Apple-I-MD"]
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	if sfCalls.Load() != 8 {
		t.Fatalf("expected each concurrent request to mint its own OTP (8 calls), got %d", sfCalls.Load())
	}
	seen := make(map[string]struct{}, 8)
	for i, val := range results {
		if val == "" {
			t.Fatalf("goroutine %d got empty OTP", i)
		}
		if _, dup := seen[val]; dup {
			t.Fatalf("goroutine %d received replayed OTP %q", i, val)
		}
		seen[val] = struct{}{}
	}

	// 3. 失效纪元仍正确递增，供账号登出/换新/换代理感知。
	beforeEpoch := anisetteAccountEpoch(12)
	invalidateAnisetteHeadersCacheByAccount(12)
	if afterEpoch := anisetteAccountEpoch(12); afterEpoch != beforeEpoch+1 {
		t.Fatalf("expected account epoch increment %d -> %d, got %d", beforeEpoch, beforeEpoch+1, afterEpoch)
	}

	// 4. 错误与已取消上下文不污染后续调用。
	var errCalls atomic.Int64
	_, err = loadAnisetteHeadersCached(context.Background(), "pk-test-err", 13, "pk-test-err\x00k", true, func() (map[string]string, error) {
		errCalls.Add(1)
		return nil, errors.New("boom")
	})
	if err == nil {
		t.Fatal("expected error")
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := loadAnisetteHeadersCached(cctx, "pk-test-err", 13, "pk-test-err\x00k", true, func() (map[string]string, error) {
		errCalls.Add(1)
		return map[string]string{"X-Apple-I-MD": "never"}, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	hOK, err := loadAnisetteHeadersCached(context.Background(), "pk-test-err", 13, "pk-test-err\x00k", true, func() (map[string]string, error) {
		errCalls.Add(1)
		return map[string]string{"X-Apple-I-MD": "ok", "X-Apple-I-MD-M": "m"}, nil
	})
	if err != nil || hOK["X-Apple-I-MD"] != "ok" || errCalls.Load() != 2 {
		t.Fatalf("expected clean retry after error/cancel, got h=%v calls=%d err=%v", hOK, errCalls.Load(), err)
	}
}

type fakeTransportPoolRepo struct {
	Repository
	accounts map[int64]domain.Account
	devices  map[int64]domain.NativeDevice
	sessions map[int64]domain.NativeSession
	aps      map[int64]store.AppleAPSDevice
	mu       sync.Mutex
	saved    int
}

func (r *fakeTransportPoolRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acct, ok := r.accounts[id]; ok {
		return acct, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *fakeTransportPoolRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dev, ok := r.devices[id]; ok {
		return dev, nil
	}
	return domain.NativeDevice{}, sql.ErrNoRows
}

func (r *fakeTransportPoolRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess, ok := r.sessions[id]; ok {
		return sess, nil
	}
	return domain.NativeSession{}, sql.ErrNoRows
}

func (r *fakeTransportPoolRepo) GetAppleAPSDevice(_ context.Context, id int64) (store.AppleAPSDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if aps, ok := r.aps[id]; ok {
		return aps, nil
	}
	return store.AppleAPSDevice{}, sql.ErrNoRows
}

func (r *fakeTransportPoolRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, sql.ErrNoRows
}

func (r *fakeTransportPoolRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, sql.ErrNoRows
}

func (r *fakeTransportPoolRepo) SaveAppleDeviceListSnapshot(_ context.Context, _ domain.AppleDeviceListSnapshot, _ string, _ int64) error {
	r.mu.Lock()
	r.saved++
	r.mu.Unlock()
	return nil
}

func TestResolveAnisetteHeadersSidecarNeverReplaysOTP(t *testing.T) {
	var hits atomic.Int64
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/headers") {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"headers": map[string]string{
					"X-Apple-I-MD":   fmt.Sprintf("sidecar-md-%d", n),
					"X-Apple-I-MD-M": "sidecar-mdm",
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
	profileKey := applenative.DeriveDeviceProfileKey(rawID)
	defer invalidateAnisetteHeadersCache(profileKey)

	repo := &fakeTransportPoolRepo{
		accounts: map[int64]domain.Account{
			1: {ID: 1, Email: "sc@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true},
		},
		devices: map[int64]domain.NativeDevice{
			1: {AccountID: 1, Provider: "sidecar_adi", Provisioned: true, HasAPSCredential: true},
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

	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02TEST1234",
		APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
	}
	h1, err := svc.resolveAnisetteHeaders(context.Background(), 1, identity, pushToken, nil)
	if err != nil {
		t.Fatalf("first resolveAnisetteHeaders: %v", err)
	}
	h2, err := svc.resolveAnisetteHeaders(context.Background(), 1, identity, pushToken, nil)
	if err != nil {
		t.Fatalf("second resolveAnisetteHeaders: %v", err)
	}
	if hits.Load() != 2 || h1["X-Apple-I-MD"] == h2["X-Apple-I-MD"] {
		t.Fatalf("expected fresh sidecar OTP on every call, hits=%d h1=%q h2=%q", hits.Load(), h1["X-Apple-I-MD"], h2["X-Apple-I-MD"])
	}

	h3, err := svc.resolveAnisetteHeaders(context.Background(), 1, identity, pushToken, nil)
	if err != nil {
		t.Fatalf("third resolveAnisetteHeaders: %v", err)
	}
	if hits.Load() != 3 || h3["X-Apple-I-MD"] == h2["X-Apple-I-MD"] {
		t.Fatalf("expected fresh sidecar OTP on third call, hits=%d h2=%q h3=%q", hits.Load(), h2["X-Apple-I-MD"], h3["X-Apple-I-MD"])
	}
}

func TestRemoveTrustedDevicesDoesNotHoldAccountLockDuringNetworkIO(t *testing.T) {
	// 该测试将请求重定向至自签名 httptest.NewTLSServer（InsecureSkipVerify=true），
	// 需使用 stdlib profile 避免 Safari uTLS 强制证书链校验拒绝本地自签证书。
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileStdlib))
	cipher, err := secure.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("new cipher: %v", err)
	}
	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	pushToken := make([]byte, 32)
	_, _ = rand.Read(pushToken)
	profileKey := applenative.DeriveDeviceProfileKey(rawID)
	defer invalidateAnisetteHeadersCache(profileKey)

	acct := domain.Account{ID: 42, Email: "dev@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02LOCK1234",
		APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
	}
	devCipher, err := cipher.EncryptNativeDevice(42, identity, acct.Email)
	if err != nil {
		t.Fatalf("encrypt device: %v", err)
	}
	sess := domain.NativeSessionSecrets{
		AppleID:             acct.Email,
		ADSID:               "0001-ADSID",
		DSID:                "123456",
		MMEAuthToken:        "mme-token",
		DeviceIdentityToken: "id-token",
		GSTokens:            map[string]string{applenative.TokenAppleIDAuth: "id-token"},
	}
	sessCipher, err := cipher.EncryptNativeSession(42, sess, acct.Email)
	if err != nil {
		t.Fatalf("encrypt session: %v", err)
	}

	enteredList := make(chan struct{})
	releaseList := make(chan struct{})
	var listOnce sync.Once

	// Intercept GSA list/remove via a loopback sidecar and HTTP roundtripper replacement.
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/headers") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"headers": map[string]string{
					"X-Apple-I-MD":   "lock-md",
					"X-Apple-I-MD-M": "lock-mdm",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer sidecarSrv.Close()

	repo := &fakeTransportPoolRepo{
		accounts: map[int64]domain.Account{42: acct},
		devices:  map[int64]domain.NativeDevice{42: {AccountID: 42, Provider: "sidecar_adi", DeviceCiphertext: devCipher, Provisioned: true, HasAPSCredential: true}},
		sessions: map[int64]domain.NativeSession{42: {AccountID: 42, AppleID: acct.Email, Status: "authenticated", SessionCiphertext: sessCipher}},
		aps:      map[int64]store.AppleAPSDevice{},
	}
	svc := New(repo, cipher, config.Config{
		NativeTimeout:      10 * time.Second,
		DeviceSidecarURL:   sidecarSrv.URL,
		DeviceSidecarToken: "0123456789abcdef0123456789abcdef",
	}, nil)
	svc.sidecarPool = nil
	defer svc.Close()

	// Replace the pooled HTTP/2 transport's RoundTrip with a blocking handler via proxy DialContext.
	blockSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listOnce.Do(func() {
			close(enteredList)
			<-releaseList
		})
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer blockSrv.Close()

	// Pre-populate account 42's pooled transport pointing to blockSrv so no external network is touched.
	cacheKey, routeKey, err := familyTransportCacheKey(acct, netproxy.Config{}, false)
	if err != nil {
		t.Fatalf("cache key: %v", err)
	}
	mockTr := blockSrv.Client().Transport.(*http.Transport).Clone()
	mockTr.DialTLSContext = func(_ context.Context, network, _ string) (net.Conn, error) {
		return tls.Dial(network, strings.TrimPrefix(blockSrv.URL, "https://"), &tls.Config{InsecureSkipVerify: true})
	}
	mockTr.DialContext = func(_ context.Context, network, _ string) (net.Conn, error) {
		return net.Dial(network, strings.TrimPrefix(blockSrv.URL, "https://"))
	}
	mockTr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	svc.familyTransportMu.Lock()
	svc.familyTransports = make(map[string]*list.Element)
	svc.familyTransportOrder = list.New()
	svc.familyTransportSet = map[*http.Transport]bool{mockTr: false}
	svc.familyTransports[cacheKey] = svc.familyTransportOrder.PushFront(pooledFamilyTransport{
		key:       cacheKey,
		accountID: acct.ID,
		routeKey:  routeKey,
		http1Only: false,
		transport: mockTr,
	})
	svc.familyTransportMu.Unlock()

	h1Key, h1RouteKey, err := familyTransportCacheKey(acct, netproxy.Config{}, true)
	if err != nil {
		t.Fatalf("h1 cache key: %v", err)
	}
	mockH1Tr := mockTr.Clone()
	svc.familyTransportMu.Lock()
	svc.familyTransportSet[mockH1Tr] = true
	svc.familyTransports[h1Key] = svc.familyTransportOrder.PushFront(pooledFamilyTransport{
		key:       h1Key,
		accountID: acct.ID,
		routeKey:  h1RouteKey,
		http1Only: true,
		transport: mockH1Tr,
	})
	svc.familyTransportMu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, rmErr := svc.removeTrustedDevicesOnce(context.Background(), acct.ID, []string{"dev-1"}, false)
		done <- rmErr
	}()

	select {
	case <-enteredList:
	case <-time.After(5 * time.Second):
		close(releaseList)
		t.Fatalf("removeTrustedDevicesOnce never entered network call; err=%v", <-done)
	}

	// While removeTrustedDevicesOnce is blocked in network I/O, account lock must be immediately acquirable.
	lockCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	lockAcquired := false
	if lockErr := svc.withAccountLock(lockCtx, acct.ID, func() error {
		lockAcquired = true
		return nil
	}); lockErr != nil {
		close(releaseList)
		<-done
		t.Fatalf("withAccountLock was blocked during removeTrustedDevicesOnce network I/O: %v", lockErr)
	}
	if !lockAcquired {
		close(releaseList)
		<-done
		t.Fatal("expected withAccountLock to execute immediately")
	}

	close(releaseList)
	<-done
}

func TestSidecarIdleTTLDefaultIs900(t *testing.T) {
	cmd := exec.Command("python3", "-c", `
import re, pathlib
text = pathlib.Path("../../sidecar/apple-device/server.py").read_text()
m = re.search(r'IDLE_TTL_SECONDS\s*=\s*max\(30,\s*int\(os\.environ\.get\("SIDECAR_IDLE_TTL_SECONDS",\s*"(\d+)"\)\)\)', text)
assert m and m.group(1) == "900", f"unexpected IDLE_TTL_SECONDS: {m.group(0) if m else 'missing'}"
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sidecar IDLE_TTL_SECONDS check failed: %v (%s)", err, string(out))
	}
}

func TestFamilyHTTPTransportHTTP1UsesUTLSAndPooledOrUnpooled(t *testing.T) {
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileSafari))
	svc := New(nil, nil, config.Config{NativeTimeout: 10 * time.Second}, nil)
	defer svc.Close()

	pooledAcct := domain.Account{ID: 88, Email: "h1pooled@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	h1Pooled, err := svc.familyTransportHTTP1(pooledAcct)
	if err != nil {
		t.Fatalf("familyTransportHTTP1 pooled: %v", err)
	}
	rtPooled := svc.familyHTTPTransport(h1Pooled).(egressObservedTransport)
	if _, ok := rtPooled.base.(pooledRoundTripper); ok {
		t.Fatal("pooled HTTP/1.1 transport must be wrapped with Safari uTLS HTTP/1.1, not raw pooledRoundTripper")
	}
	if _, ok := rtPooled.base.(interface{ NewSingleUseTransport() http.RoundTripper }); !ok {
		t.Fatalf("expected uTLS single-use-capable transport for pooled HTTP/1.1, got %T", rtPooled.base)
	}

	unpooledAcct := domain.Account{ID: 0, Email: "h1unpooled@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	h1Unpooled, err := svc.familyTransportHTTP1(unpooledAcct)
	if err != nil {
		t.Fatalf("familyTransportHTTP1 unpooled: %v", err)
	}
	rtUnpooled := svc.familyHTTPTransport(h1Unpooled).(egressObservedTransport)
	if _, ok := rtUnpooled.base.(interface{ NewSingleUseTransport() http.RoundTripper }); !ok {
		t.Fatalf("expected uTLS HTTP/1.1 transport for unpooled HTTP/1.1, got %T", rtUnpooled.base)
	}
}

func TestNewObservedStoreClient_DefaultsGoUTLSAndExplicitSidecarFallback(t *testing.T) {
	cipher, err := secure.NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	repo := newFakePhase2Repo()
	acct := testAccountWithProxy(t, 501, cipher, "http://u:p@198.51.100.10:8080", "socks5://198.51.100.11:1080", 1)
	repo.accounts[acct.ID] = acct

	sidecar := applenative.NewDeviceSidecarClient("http://127.0.0.1:9999", "tok", nil, 5*time.Second)

	for _, mode := range []string{"", "auto", "go"} {
		svc := New(repo, cipher, config.Config{
			NativeTimeout:      10 * time.Second,
			DeviceSidecarToken: "tok",
			StoreHTTPTransport: mode,
		}, nil)
		svc.sidecar = sidecar
		client, err := svc.newObservedStoreClient(context.Background(), acct)
		if err != nil {
			svc.Close()
			t.Fatalf("mode=%q newObservedStoreClient failed: %v", mode, err)
		}
		if client.TransportName != "go_http1" || !client.PurchaseWriteTracing {
			client.Close()
			svc.Close()
			t.Fatalf("mode=%q want go_http1 with write tracing, got name=%q tracing=%v", mode, client.TransportName, client.PurchaseWriteTracing)
		}
		client.Close()
		svc.Close()
	}

	svcSidecar := New(repo, cipher, config.Config{
		NativeTimeout:      10 * time.Second,
		DeviceSidecarToken: "tok",
		StoreHTTPTransport: "sidecar",
	}, nil)
	svcSidecar.sidecar = sidecar
	sc, err := svcSidecar.newObservedStoreClient(context.Background(), acct)
	if err != nil {
		svcSidecar.Close()
		t.Fatalf("mode=sidecar failed: %v", err)
	}
	if sc.TransportName != "sidecar_openssl" || sc.PurchaseWriteTracing {
		sc.Close()
		svcSidecar.Close()
		t.Fatalf("mode=sidecar got name=%q tracing=%v", sc.TransportName, sc.PurchaseWriteTracing)
	}
	sc.Close()
	svcSidecar.Close()

	svcMissing := New(repo, cipher, config.Config{
		NativeTimeout:      10 * time.Second,
		StoreHTTPTransport: "sidecar",
	}, nil)
	defer svcMissing.Close()
	if _, err := svcMissing.newObservedStoreClient(context.Background(), acct); !errors.Is(err, applenative.ErrSidecarNotConfigured) {
		t.Fatalf("mode=sidecar without sidecar want ErrSidecarNotConfigured, got %v", err)
	}
}

func TestEgressObservedTransport_NewSingleUseTransportIsolatesAppleUTLS(t *testing.T) {
	appleRT := netproxy.WrapAppleTransport(&http.Transport{DisableCompression: true}, nil)
	observed := egressObservedTransport{base: appleRT, pooled: true}
	single := observed.NewSingleUseTransport().(egressObservedTransport)
	if single.pooled {
		t.Fatal("single-use transport must not remain marked pooled")
	}
	if _, ok := single.base.(interface{ NewSingleUseTransport() http.RoundTripper }); !ok {
		t.Fatalf("expected isolated apple uTLS transport, got %T", single.base)
	}
	if fmt.Sprintf("%p", single.base) == fmt.Sprintf("%p", observed.base) {
		t.Fatal("expected NewSingleUseTransport to return a distinct underlying uTLS instance")
	}
	single.CloseIdleConnections()
}
