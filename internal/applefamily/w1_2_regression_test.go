package applefamily

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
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
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type w12TestRepo struct {
	Repository
	mu          sync.Mutex
	accounts    map[int64]domain.Account
	apsDevices  map[int64]store.AppleAPSDevice
	devices     map[int64]domain.NativeDevice
	sessions    map[int64]domain.NativeSession
	policy      domain.AntiBanPolicy
	hasPolicy   bool
	riskStates  map[int64]domain.AccountRiskState
	onGetSess   func(ctx context.Context, accountID int64) (domain.NativeSession, error)
	onGetFamily func(ctx context.Context, accountID int64) (domain.FamilySnapshot, error)
}

func newW12TestRepo() *w12TestRepo {
	return &w12TestRepo{
		accounts:   make(map[int64]domain.Account),
		apsDevices: make(map[int64]store.AppleAPSDevice),
		devices:    make(map[int64]domain.NativeDevice),
		sessions:   make(map[int64]domain.NativeSession),
		riskStates: make(map[int64]domain.AccountRiskState),
	}
}

func (r *w12TestRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc, ok := r.accounts[id]; ok {
		return acc, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *w12TestRepo) GetAppleAPSDevice(_ context.Context, id int64) (store.AppleAPSDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dev, ok := r.apsDevices[id]; ok {
		return dev, nil
	}
	return store.AppleAPSDevice{}, store.ErrNotFound
}

func (r *w12TestRepo) UpdateAppleAPSConnection(_ context.Context, dev store.AppleAPSDevice, _, _ string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.apsDevices[dev.AccountID] = dev
	return nil
}

func (r *w12TestRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dev, ok := r.devices[id]; ok {
		return dev, nil
	}
	return domain.NativeDevice{}, store.ErrNotFound
}

func (r *w12TestRepo) GetNativeSession(ctx context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	fn := r.onGetSess
	sess, ok := r.sessions[id]
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	if ok {
		return sess, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *w12TestRepo) GetFamilySnapshot(ctx context.Context, id int64) (domain.FamilySnapshot, error) {
	r.mu.Lock()
	fn := r.onGetFamily
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func (r *w12TestRepo) GetAntiBanPolicy(context.Context) (domain.AntiBanPolicy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.hasPolicy {
		return domain.DefaultAntiBanPolicy(), nil
	}
	return r.policy, nil
}

func (r *w12TestRepo) SaveAntiBanPolicy(_ context.Context, p domain.AntiBanPolicy, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = p.Normalize()
	r.hasPolicy = true
	return nil
}

func (r *w12TestRepo) GetAccountRiskState(_ context.Context, id int64) (domain.AccountRiskState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.riskStates[id]; ok {
		return st, nil
	}
	return domain.AccountRiskState{AccountID: id, State: domain.RiskStateHealthy}, nil
}

func (r *w12TestRepo) UpsertAccountRiskState(_ context.Context, st domain.AccountRiskState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.riskStates[st.AccountID] = st
	return nil
}

func (r *w12TestRepo) ClearAccountRiskState(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.riskStates, id)
	return nil
}

func (r *w12TestRepo) ListFrozenAccountRiskStates(_ context.Context, now time.Time) ([]domain.AccountRiskState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.AccountRiskState
	for _, st := range r.riskStates {
		if st.IsFrozen(now) {
			out = append(out, st)
		}
	}
	return out, nil
}

func mustTestAPSSecrets(t *testing.T, now time.Time) secure.AppleAPSSecrets {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-aps-device"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create test cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return secure.AppleAPSSecrets{
		CertificatePEM: string(certPEM),
		PrivateKeyPEM:  string(keyPEM),
		PushTokenHex:   strings.Repeat("ab", 32),
	}
}

// [P1-2] 严格独立代理模式下严禁回落全局默认代理；代理密文损坏时 NAC 必须 fail-closed 绝不直连。
func TestW1_2_DedicatedProxyFailClosedAndNoDefaultFallback(t *testing.T) {
	prevEgress := netproxy.DefaultEgress()
	t.Cleanup(func() { netproxy.SetDefaultEgress(prevEgress) })
	netproxy.SetDefaultEgress(netproxy.Config{Endpoint: "http://127.0.0.1:18080"})

	var sidecarCalls atomic.Int32
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sidecarCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"attestation_b64":"AQID"}`))
	}))
	defer sidecarSrv.Close()

	cipher, err := secure.NewCipher(bytes.Repeat([]byte("a"), 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	repo := newW12TestRepo()
	strictPolicy := domain.DefaultAntiBanPolicy()
	strictPolicy.RequireDedicatedProxy = true
	repo.policy = strictPolicy
	repo.hasPolicy = true

	accNoProxy := domain.Account{
		ID:           101,
		Email:        "noproxy@example.com",
		AppleLoginID: "noproxy@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}
	repo.accounts[accNoProxy.ID] = accNoProxy

	apsSecrets := mustTestAPSSecrets(t, now)
	apsBox, err := cipher.EncryptAppleAPS(accNoProxy.ID, apsSecrets)
	if err != nil {
		t.Fatalf("EncryptAppleAPS: %v", err)
	}
	repo.apsDevices[accNoProxy.ID] = store.AppleAPSDevice{
		AccountID:    accNoProxy.ID,
		Enabled:      true,
		CertNotAfter: now.Add(24 * time.Hour),
		Ciphertext:   apsBox,
	}

	svc := New(repo, cipher, config.Config{
		NativeTimeout:      5 * time.Second,
		DeviceSidecarURL:   sidecarSrv.URL,
		DeviceSidecarToken: strings.Repeat("t", 32),
	}, fakeHeaderProvider{})
	svc.sidecarPool = nil
	svc.now = func() time.Time { return now }
	defer svc.Close()

	ctx := context.Background()

	// 1. resolveAccountEgress 不得回落全局 DefaultEgress
	if _, _, err := svc.resolveAccountEgress(ctx, accNoProxy); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("resolveAccountEgress expected ErrDedicatedProxyRequired, got %v", err)
	}
	// 2. familyTransportForMode (H2 & H1) 拒绝
	if _, err := svc.familyTransportForMode(accNoProxy, false); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("familyTransportForMode(h2) expected ErrDedicatedProxyRequired, got %v", err)
	}
	if _, err := svc.familyTransportForMode(accNoProxy, true); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("familyTransportForMode(h1) expected ErrDedicatedProxyRequired, got %v", err)
	}
	// 3. apsAvailability 明确返回 DEDICATED_PROXY_REQUIRED
	if code, _, err := svc.apsAvailability(ctx, accNoProxy); err != nil || code != "DEDICATED_PROXY_REQUIRED" {
		t.Fatalf("apsAvailability expected DEDICATED_PROXY_REQUIRED, got code=%q err=%v", code, err)
	}
	// 4. accountSidecar 拒绝
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:   base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
		IdentityVersion: 3,
		SerialNumber:    "C02W12PROXY",
	}
	if _, err := svc.accountSidecar(ctx, accNoProxy, identity); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("accountSidecar expected ErrDedicatedProxyRequired, got %v", err)
	}
	// 5. optionalAccountNACAttestationWithDiag 拒绝且不触碰 sidecar
	if att, reason := svc.optionalAccountNACAttestationWithDiag(ctx, accNoProxy.ID); att != nil || reason != "nac_sidecar_proxy_required" {
		t.Fatalf("optionalAccountNACAttestationWithDiag expected nac_sidecar_proxy_required, got att=%v reason=%q", att, reason)
	}

	// 6. 即使关闭 RequireDedicatedProxy，只要账号启用了代理但密文损坏(pErr != nil)，NAC 必须 fail-closed 绝不直连！
	relaxed := domain.DefaultAntiBanPolicy()
	relaxed.RequireDedicatedProxy = false
	if _, err := svc.UpdateAntiBanPolicy(ctx, relaxed, "tester"); err != nil {
		t.Fatalf("UpdateAntiBanPolicy(relaxed): %v", err)
	}

	accBrokenProxy := domain.Account{
		ID:           102,
		Email:        "brokenproxy@example.com",
		AppleLoginID: "brokenproxy@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          102,
			Enabled:            true,
			EndpointCiphertext: "corrupted-non-decryptable-ciphertext",
		},
	}
	repo.mu.Lock()
	repo.accounts[accBrokenProxy.ID] = accBrokenProxy
	repo.mu.Unlock()

	if att, reason := svc.optionalAccountNACAttestationWithDiag(ctx, accBrokenProxy.ID); att != nil || reason != "nac_sidecar_proxy_required" {
		t.Fatalf("broken proxy NAC must fail-closed with nac_sidecar_proxy_required, got att=%v reason=%q", att, reason)
	}
	if calls := sidecarCalls.Load(); calls != 0 {
		t.Fatalf("NAC fail-closed must never dial sidecar directly, got %d HTTP calls", calls)
	}
}

// [P1-3] refreshFamilyAccountAsync 持读锁期间触发 Close() 不得因嵌套 enterLifecycleContext 自死锁 15s。
func TestW1_2_RefreshFamilyAccountAsyncNoShutdownDeadlock(t *testing.T) {
	cipher, err := secure.NewCipher(bytes.Repeat([]byte("b"), 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	repo := newW12TestRepo()
	repo.accounts[201] = domain.Account{
		ID:           201,
		Email:        "async201@example.com",
		AppleLoginID: "async201@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	nestedOK := make(chan error, 1)

	var svc *Service
	repo.onGetSess = func(ctx context.Context, accountID int64) (domain.NativeSession, error) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-release
		// 模拟后台刷新链路中嵌套调用 enterLifecycleContext（经 withAccountLock 触发）
		nestedErr := svc.withAccountLock(ctx, accountID, func() error {
			return nil
		})
		select {
		case nestedOK <- nestedErr:
		default:
		}
		return domain.NativeSession{}, store.ErrNotFound
	}

	svc = New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, fakeHeaderProvider{})

	svc.refreshFamilyAccountAsync(context.Background(), 201, nil)

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("refreshFamilyAccountAsync did not enter background work in time")
	}

	closeDone := make(chan struct{})
	go func() {
		svc.Close()
		close(closeDone)
	}()

	// 给 Close() 一点时间进入 lifecycle.Lock() 等待写锁状态（触发 Go RWMutex writer-preferring 语义）
	time.Sleep(40 * time.Millisecond)
	close(release)

	select {
	case err := <-nestedOK:
		if err != nil {
			t.Fatalf("nested withAccountLock under lifecyclePermit failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nested withAccountLock deadlocked during Close()")
	}

	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("svc.Close() deadlocked waiting for refreshFamilyAccountAsync")
	}
}

// [P1-5] UpdateAntiBanPolicy 切 PanicStop=true 自动取消在途 APS 重连循环；CancelAllAPSWorkers 幂等。
func TestW1_2_PanicStopCancelsInFlightAPSReconnectLoop(t *testing.T) {
	cipher, err := secure.NewCipher(bytes.Repeat([]byte("c"), 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	repo := newW12TestRepo()
	acc := domain.Account{
		ID:           301,
		Email:        "aps301@example.com",
		AppleLoginID: "aps301@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}
	repo.accounts[acc.ID] = acc

	svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, fakeHeaderProvider{})
	defer svc.Close()

	listenEntered := make(chan struct{}, 1)
	var listenCalls atomic.Int32
	svc.apsListen = func(ctx context.Context, _ applenative.APSDial, _ *applenative.APSCredentials, _ []byte, _ func([]byte) error, _ func(applenative.APSNotice)) error {
		if listenCalls.Add(1) == 1 {
			listenEntered <- struct{}{}
		}
		return applenative.ErrAPSConnection
	}

	wCtx, wCancel := context.WithCancel(context.Background())
	w := &apsWorker{
		account:    acc,
		adminID:    1,
		generation: 0,
		ctx:        wCtx,
		cancel:     wCancel,
		done:       make(chan struct{}),
	}
	svc.apsMu.Lock()
	svc.apsWorkers[acc.ID] = w
	svc.apsMu.Unlock()

	go svc.listenAPS(w, nil, nil, make([]byte, 32), store.AppleAPSDevice{AccountID: acc.ID, Enabled: true})

	select {
	case <-listenEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("listenAPS did not invoke apsListen")
	}
	// 稍候确保 listenAPS 已从首次失败转入重连退避等待，尚未退出
	time.Sleep(30 * time.Millisecond)
	select {
	case <-w.done:
		t.Fatal("listenAPS exited prematurely before PanicStop")
	default:
	}

	panicPolicy := domain.DefaultAntiBanPolicy()
	panicPolicy.PanicStop = true
	panicPolicy.PanicStopReason = "emergency-test"
	if _, err := svc.UpdateAntiBanPolicy(context.Background(), panicPolicy, "tester"); err != nil {
		t.Fatalf("UpdateAntiBanPolicy: %v", err)
	}

	select {
	case <-w.done:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight APS reconnect loop did not exit promptly after PanicStop=true")
	}

	// CancelAllAPSWorkers 必须幂等可重复调用
	svc.CancelAllAPSWorkers()
	svc.CancelAllAPSWorkers()

	// PanicStop 生效期间，新进入 listenAPS 在调用 apsListen 之前就被直接截停
	beforeCalls := listenCalls.Load()
	w2Ctx, w2Cancel := context.WithCancel(context.Background())
	defer w2Cancel()
	w2 := &apsWorker{
		account: acc,
		adminID: 1,
		ctx:     w2Ctx,
		cancel:  w2Cancel,
		done:    make(chan struct{}),
	}
	go svc.listenAPS(w2, nil, nil, make([]byte, 32), store.AppleAPSDevice{AccountID: acc.ID, Enabled: true})
	select {
	case <-w2.done:
	case <-time.After(2 * time.Second):
		t.Fatal("listenAPS did not stop immediately under active PanicStop")
	}
	if listenCalls.Load() != beforeCalls {
		t.Fatalf("listenAPS must not dial apsListen while PanicStop is active, calls went %d -> %d", beforeCalls, listenCalls.Load())
	}
}

// [P1-6] keepStoreChallenge 过期清理不依赖 withAccountLock，在账号锁被长期占用时仍立刻清理并释放。
func TestW1_2_KeepStoreChallengeExpiryCleansWithoutAccountLock(t *testing.T) {
	repo := newW12TestRepo()
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, fakeHeaderProvider{})
	defer svc.Close()

	const accountID int64 = 401
	lockHeld := make(chan struct{})
	releaseLock := make(chan struct{})
	lockDone := make(chan struct{})
	go func() {
		defer close(lockDone)
		_ = svc.withAccountLock(context.Background(), accountID, func() error {
			close(lockHeld)
			<-releaseLock
			return nil
		})
	}()
	<-lockHeld

	ch := &storeChallenge{
		id:          "store-ch-401",
		account:     domain.Account{ID: accountID, Email: "store401@example.com"},
		adminID:     7,
		passwordBox: "must-be-cleared-by-dispose",
		expires:     svc.now().Add(40 * time.Millisecond),
	}
	if err := svc.keepStoreChallenge(ch); err != nil {
		close(releaseLock)
		<-lockDone
		t.Fatalf("keepStoreChallenge: %v", err)
	}

	// 账号锁仍被外部占用的状态下，挑战过期应立即触发 removeStoreChallenge 清理 map 并 dispose
	deadline := time.Now().Add(1 * time.Second)
	cleaned := false
	for time.Now().Before(deadline) {
		svc.challengeMu.Lock()
		_, stillPresent := svc.storeChallenges[accountID]
		svc.challengeMu.Unlock()
		if !stillPresent && ch.disposed.Load() {
			if ch.passwordBox != "" {
				t.Fatalf("expected disposed storeChallenge passwordBox to be cleared, got %q", ch.passwordBox)
			}
			cleaned = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseLock)
	<-lockDone

	if !cleaned {
		t.Fatal("expired storeChallenge was blocked or leaked while account lock was held")
	}
}

// [Codex BUG] runtime_http.go 仅对明确非归属响应返回 ErrRuntimeNotOwner，绝不把超时/取消/连接故障/5xx 误吞成 ErrRuntimeNotOwner。
func TestW1_2_RuntimeHTTPDoesNotSwallowNonOwnerErrors(t *testing.T) {
	token := strings.Repeat("k", 40)
	baseURL := "http://127.0.0.1:19090"

	makeResp := func(status int, body string) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		})
	}
	makeErrRT := func(err error) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, err
		})
	}

	origReq := httptest.NewRequest(http.MethodPost, "http://panel.local/api/admin/accounts/12/goals/restore_mail", nil)

	// 1. 明确非归属 (裸 409 / APPLE_RUNTIME_NOT_OWNER) -> ErrRuntimeNotOwner
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"bare_409_conflict", http.StatusConflict, ``},
		{"explicit_not_owner_code", http.StatusServiceUnavailable, `{"error":{"code":"APPLE_RUNTIME_NOT_OWNER"}}`},
	} {
		t.Run("evict_"+tc.name, func(t *testing.T) {
			err := evictRemoteRuntimeAccount(context.Background(), baseURL, token, 12, makeResp(tc.status, tc.body))
			if !errors.Is(err, ErrRuntimeNotOwner) {
				t.Fatalf("expected ErrRuntimeNotOwner, got %v", err)
			}
		})
		t.Run("connect_"+tc.name, func(t *testing.T) {
			err := connectRemoteRuntimeAPS(context.Background(), baseURL, token, origReq, makeResp(tc.status, tc.body))
			if !errors.Is(err, ErrRuntimeNotOwner) {
				t.Fatalf("expected ErrRuntimeNotOwner, got %v", err)
			}
		})
	}

	// 2. 明确 draining -> ErrRuntimeDraining
	if err := evictRemoteRuntimeAccount(context.Background(), baseURL, token, 12, makeResp(http.StatusServiceUnavailable, `{"error":{"code":"APPLE_RUNTIME_DRAINING"}}`)); !errors.Is(err, ErrRuntimeDraining) {
		t.Fatalf("expected ErrRuntimeDraining for evict, got %v", err)
	}
	if err := connectRemoteRuntimeAPS(context.Background(), baseURL, token, origReq, makeResp(http.StatusServiceUnavailable, `{"error":{"code":"APPLE_RUNTIME_DRAINING"}}`)); !errors.Is(err, ErrRuntimeDraining) {
		t.Fatalf("expected ErrRuntimeDraining for connect, got %v", err)
	}

	// 3. 业务 409(其他错误码) / HTTP 500/503/401 绝不能被吞成 ErrRuntimeNotOwner
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusConflict, `{"error":{"code":"CONFLICT"}}`},
		{http.StatusInternalServerError, `{"error":{"code":"INTERNAL"}}`},
		{http.StatusServiceUnavailable, `{"error":{"code":"INTERNAL"}}`},
		{http.StatusUnauthorized, `{"error":{"code":"UNAUTHORIZED"}}`},
	} {
		if err := evictRemoteRuntimeAccount(context.Background(), baseURL, token, 12, makeResp(tc.status, tc.body)); err == nil || errors.Is(err, ErrRuntimeNotOwner) {
			t.Fatalf("evict HTTP %d must fail without ErrRuntimeNotOwner, got %v", tc.status, err)
		}
		if err := connectRemoteRuntimeAPS(context.Background(), baseURL, token, origReq, makeResp(tc.status, tc.body)); err == nil || errors.Is(err, ErrRuntimeNotOwner) {
			t.Fatalf("connect HTTP %d must fail without ErrRuntimeNotOwner, got %v", tc.status, err)
		}
	}

	// 4. context.Canceled / context.DeadlineExceeded / 网络故障 绝不能被吞成 ErrRuntimeNotOwner
	for _, tc := range []struct {
		name      string
		transport http.RoundTripper
		expectErr error
	}{
		{"canceled", makeErrRT(context.Canceled), context.Canceled},
		{"deadline", makeErrRT(context.DeadlineExceeded), context.DeadlineExceeded},
		{"net_closed", makeErrRT(net.ErrClosed), nil},
	} {
		t.Run("evict_err_"+tc.name, func(t *testing.T) {
			err := evictRemoteRuntimeAccount(context.Background(), baseURL, token, 12, tc.transport)
			if err == nil || errors.Is(err, ErrRuntimeNotOwner) {
				t.Fatalf("evict %s must not return nil or ErrRuntimeNotOwner, got %v", tc.name, err)
			}
			if tc.expectErr != nil && !errors.Is(err, tc.expectErr) {
				t.Fatalf("evict %s expected %v, got %v", tc.name, tc.expectErr, err)
			}
		})
		t.Run("connect_err_"+tc.name, func(t *testing.T) {
			err := connectRemoteRuntimeAPS(context.Background(), baseURL, token, origReq, tc.transport)
			if err == nil || errors.Is(err, ErrRuntimeNotOwner) {
				t.Fatalf("connect %s must not return nil or ErrRuntimeNotOwner, got %v", tc.name, err)
			}
			if tc.expectErr != nil && !errors.Is(err, tc.expectErr) {
				t.Fatalf("connect %s expected %v, got %v", tc.name, tc.expectErr, err)
			}
		})
	}
}

// [P2-1] recordAccountEvent 更新既有 accountID 时保持按 at 严格升序，防止 prune() 提前停止滞留过期事件。
func TestW1_2_RecordAccountEventMonotonicOrderAndPrune(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	window := 10 * time.Minute

	var events []egressAccountEvent
	var distinct int
	events, distinct = recordAccountEvent(events, 1, t0, window)
	events, distinct = recordAccountEvent(events, 2, t0.Add(1*time.Minute), window)
	events, distinct = recordAccountEvent(events, 3, t0.Add(2*time.Minute), window)
	// 更新既有旧账号 1，其时间更新至 t0+5m，必须被摘除旧位并追加至尾部
	events, distinct = recordAccountEvent(events, 1, t0.Add(5*time.Minute), window)

	if distinct != 3 || len(events) != 3 {
		t.Fatalf("expected 3 distinct events, got distinct=%d len=%d", distinct, len(events))
	}
	for i := 1; i < len(events); i++ {
		if events[i].at.Before(events[i-1].at) {
			t.Fatalf("events not monotonically non-decreasing at index %d: %+v", i, events)
		}
	}
	if events[2].accountID != 1 {
		t.Fatalf("expected updated account 1 at tail, got order %+v", events)
	}

	// 推进到 t0+13m（账号 2 在 t0+1m、账号 3 在 t0+2m 均已超出 10m 窗口，仅账号 1 在 t0+5m 存活）
	c := &egressCircuit{riskEvents: events}
	c.prune(t0.Add(13*time.Minute), window, window, window)
	if len(c.riskEvents) != 1 || c.riskEvents[0].accountID != 1 {
		t.Fatalf("prune retained expired events due to out-of-order slice: %+v", c.riskEvents)
	}
}

// [PERF #2/#18] 验证 per-account TLS Session Cache 隔离、pooled HTTP/1.1 复用、以及 proxyGeoTransportPool LRU 复用与淘汰。
func TestW1_2_PerfTransportPoolingAndGeoLRU(t *testing.T) {
	prevEgress := netproxy.DefaultEgress()
	t.Cleanup(func() { netproxy.SetDefaultEgress(prevEgress) })
	netproxy.SetDefaultEgress(netproxy.Config{})

	repo := newW12TestRepo()
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, fakeHeaderProvider{})
	defer svc.Close()

	acc1 := domain.Account{ID: 501, Email: "p501@example.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
	acc2 := domain.Account{ID: 502, Email: "p502@example.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}

	// 1. 不同账号独立 TLS ClientSessionCache 且开启 SessionTickets
	tr1, err := svc.familyTransportForMode(acc1, false)
	if err != nil {
		t.Fatalf("familyTransportForMode(acc1): %v", err)
	}
	tr2, err := svc.familyTransportForMode(acc2, false)
	if err != nil {
		t.Fatalf("familyTransportForMode(acc2): %v", err)
	}
	if tr1.TLSClientConfig == nil || tr2.TLSClientConfig == nil {
		t.Fatal("expected non-nil TLSClientConfig")
	}
	if tr1.TLSClientConfig.SessionTicketsDisabled || tr2.TLSClientConfig.SessionTicketsDisabled {
		t.Fatal("expected TLS session tickets enabled for per-account transport")
	}
	if tr1.TLSClientConfig.ClientSessionCache == nil || tr2.TLSClientConfig.ClientSessionCache == nil {
		t.Fatal("expected per-account TLS ClientSessionCache")
	}
	if tr1.TLSClientConfig.ClientSessionCache == tr2.TLSClientConfig.ClientSessionCache {
		t.Fatal("different accounts must NOT share TLS ClientSessionCache")
	}

	// 2. 通过 familyHTTPTransport 包装后，applenative.ForceHTTP1Transport 命中池化 HTTP/1.1 Transport
	obsH2 := svc.familyHTTPTransport(tr1)
	h1RT := applenative.ForceHTTP1Transport(obsH2, false)
	if h1RT == nil {
		t.Fatal("expected non-nil pooled HTTP/1.1 RoundTripper")
	}
	if pooledCheck, ok := h1RT.(interface{ IsPooled() bool }); !ok || !pooledCheck.IsPooled() {
		t.Fatalf("expected ForceHTTP1Transport on familyHTTPTransport to return pooled transport, got %T", h1RT)
	}
	if h1Check, ok := h1RT.(interface{ IsHTTP1Only() bool }); !ok || !h1Check.IsHTTP1Only() {
		t.Fatalf("expected ForceHTTP1Transport to mark IsHTTP1Only()=true, got %T", h1RT)
	}
	// 对已是池化 HTTP/1.1 的 transport 再次 ForceHTTP1Transport 应直接透传不重建
	h1RTAgain := applenative.ForceHTTP1Transport(h1RT, false)
	if h1RTAgain == nil {
		t.Fatal("expected non-nil passthrough HTTP/1.1 RoundTripper")
	}
	if pooledCheck, ok := h1RTAgain.(interface{ IsPooled() bool }); !ok || !pooledCheck.IsPooled() {
		t.Fatalf("expected repeated ForceHTTP1Transport to stay pooled, got %T", h1RTAgain)
	}
	// 同账号重复获取 HTTP/1.1 transport 应复用池中同一底层 *http.Transport
	tr1H1A, err := svc.familyTransportHTTP1(acc1)
	if err != nil {
		t.Fatalf("familyTransportHTTP1(acc1) #1: %v", err)
	}
	tr1H1B, err := svc.familyTransportHTTP1(acc1)
	if err != nil {
		t.Fatalf("familyTransportHTTP1(acc1) #2: %v", err)
	}
	if tr1H1A != tr1H1B {
		t.Fatal("expected familyTransportHTTP1 to reuse cached *http.Transport for same account")
	}

	// 3. proxyGeoTransportPool LRU 命中复用与容量淘汰
	pool := newProxyGeoTransportPool(2)
	pA := netproxy.Config{Endpoint: "http://127.0.0.1:21001"}
	pB := netproxy.Config{Endpoint: "http://127.0.0.1:21002"}
	pC := netproxy.Config{Endpoint: "http://127.0.0.1:21003"}

	geoA1, err := pool.get(pA)
	if err != nil {
		t.Fatalf("pool.get(pA) #1: %v", err)
	}
	if geoA1.DisableKeepAlives || geoA1.IdleConnTimeout != proxyGeoTransportIdleTimeout {
		t.Fatalf("unexpected geo transport keepalive settings: disable=%v idle=%v", geoA1.DisableKeepAlives, geoA1.IdleConnTimeout)
	}
	geoA2, err := pool.get(pA)
	if err != nil {
		t.Fatalf("pool.get(pA) #2: %v", err)
	}
	if geoA1 != geoA2 {
		t.Fatal("expected proxyGeoTransportPool to reuse transport for same proxy key")
	}
	if _, err := pool.get(pB); err != nil {
		t.Fatalf("pool.get(pB): %v", err)
	}
	// 访问 pA 使其成为 MRU，插入 pC 淘汰最久未用的 pB
	if _, err := pool.get(pA); err != nil {
		t.Fatalf("pool.get(pA) touch: %v", err)
	}
	if _, err := pool.get(pC); err != nil {
		t.Fatalf("pool.get(pC): %v", err)
	}
	geoA3, err := pool.get(pA)
	if err != nil {
		t.Fatalf("pool.get(pA) after C: %v", err)
	}
	if geoA3 != geoA1 {
		t.Fatal("expected MRU entry pA to stay cached after pC eviction")
	}
	if pool.order.Len() != 2 {
		t.Fatalf("expected pool size bounded at 2, got %d", pool.order.Len())
	}
}
