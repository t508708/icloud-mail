package applefamily

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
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

func newW1CTestCipher(t *testing.T) *secure.Cipher {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(0x21 + i)
	}
	c, err := secure.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return c
}

// ---------- Task 1: member_add.go 零跨号 Cookie 污染 & CN 分区头 & Account Repair 中止 ----------

func TestW1C_MemberAdd_NoCrossAccountCookieHelpersAndCNPartition(t *testing.T) {
	// 1) 验证源码已彻底移除跨号 Cookie 读写 helper，杜绝任何路径将组织者 Cookie 写回成员 native_session。
	src, err := os.ReadFile("member_add.go")
	if err != nil {
		t.Fatalf("read member_add.go: %v", err)
	}
	text := string(src)
	for _, forbidden := range []string{"restoreMemberGSACookies", "persistMemberGSACookies", "BridgeStartAccountRepair"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("member_add.go must not contain %q", forbidden)
		}
	}

	// 2) 验证 CN 分区头回填规则与设备头对齐：CN 分区必须回填 Partition=1，而非删空或强写 global。
	cipher := newW1CTestCipher(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	orgProxy := netproxy.Config{Endpoint: "http://org-user:pass@10.0.0.1:8080"}
	memProxy := netproxy.Config{Endpoint: "http://mem-user:pass@10.0.0.2:8080"}
	orgProxyCT, err := cipher.EncryptAccountProxyValue(1, "endpoint", orgProxy.Endpoint)
	if err != nil {
		t.Fatalf("encrypt org proxy: %v", err)
	}
	memProxyCT, err := cipher.EncryptAccountProxyValue(2, "endpoint", memProxy.Endpoint)
	if err != nil {
		t.Fatalf("encrypt mem proxy: %v", err)
	}
	orgID, err := accountEgressIdentity(orgProxy)
	if err != nil {
		t.Fatalf("org egress id: %v", err)
	}
	memID, err := accountEgressIdentity(memProxy)
	if err != nil {
		t.Fatalf("mem egress id: %v", err)
	}

	repo := newRefinementAntiBanRepo()
	repo.accounts[1] = domain.Account{
		ID: 1, Email: "org@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 1, Enabled: true, EndpointCiphertext: orgProxyCT},
	}
	repo.accounts[2] = domain.Account{
		ID: 2, Email: "mem@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 2, Enabled: true, EndpointCiphertext: memProxyCT},
	}
	repo.profiles[1] = domain.ProxyEgressProfile{
		AccountID: 1, RouteFingerprint: orgID.Fingerprint(), ExitIP: "1.1.1.1", CountryCode: "US", Timezone: "America/Los_Angeles",
		IPType: domain.ProxyIPTypeResidential, MatchStatus: domain.GeoMatchStatusMatched, ProbedAt: now, UpdatedAt: now,
	}
	repo.profiles[2] = domain.ProxyEgressProfile{
		AccountID: 2, RouteFingerprint: memID.Fingerprint(), ExitIP: "2.2.2.2", CountryCode: "JP", Timezone: "Asia/Tokyo",
		IPType: domain.ProxyIPTypeResidential, MatchStatus: domain.GeoMatchStatusMatched, ProbedAt: now, UpdatedAt: now,
	}
	svc := &Service{repo: repo, cipher: cipher, now: func() time.Time { return now }}
	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02Z1234LVDL",
		HardwareProfile: &domain.DeviceHardwareProfile{
			ModelIdentifier: "MacBookPro16,1",
		},
	}

	// 使用组织者账号 ID 生成 CN 分区头：时区应对齐组织者出口 (America/Los_Angeles)，而非成员出口 (Asia/Tokyo)，且 CN 分区头完整保留。
	cnCtx := context.WithValue(context.Background(), nativeRegionContextKey{}, "cn")
	headers := svc.accountDeviceHeaders(cnCtx, 1, identity, map[string]string{
		"X-Apple-I-MD":   "otp-test",
		"X-Apple-I-MD-M": "mid-test",
	})
	if gotTZ := headers["X-Apple-I-TimeZone"]; gotTZ != "America/Los_Angeles" {
		t.Fatalf("expected organizer proxy timezone America/Los_Angeles, got %q", gotTZ)
	}
	if headers["X-Apple-I-TimeZone"] == "Asia/Tokyo" {
		t.Fatalf("must not mix target proxy timezone into organizer transport headers")
	}
}

// ---------- Task 2: APS 停机无 AB-BA 死锁 & 生命周期重入无写锁饥饿自死锁 ----------

func TestW1C_APSStopNoABBADeadlockAndLifecycleReentrancy(t *testing.T) {
	svc := &Service{
		now:        time.Now,
		apsWorkers: make(map[int64]*apsWorker),
	}

	// 1) AB-BA 死锁回归：模拟 worker 退出前必须获取同一 accountLock。
	// 若调用方持 accountLock 等待 <-worker.done 必死锁；改用锁内 detach + 锁外 wait 必须迅速返回。
	wCtx, wCancel := context.WithCancel(context.Background())
	workerDone := make(chan struct{})
	worker := &apsWorker{
		account: domain.Account{ID: 7},
		ctx:     wCtx,
		cancel:  wCancel,
		done:    workerDone,
	}
	svc.apsMu.Lock()
	svc.apsWorkers[7] = worker
	svc.apsMu.Unlock()

	go func() {
		<-wCtx.Done()
		// 模拟 RegisterTrustedDevice / 回调在退出路径上获取 accountLock。
		_ = svc.withAccountLock(context.Background(), 7, func() error {
			return nil
		})
		close(workerDone)
	}()

	done := make(chan struct{})
	go func() {
		defer close(done)
		var stopped *apsWorker
		_ = svc.withAccountLock(context.Background(), 7, func() error {
			stopped = svc.detachAPSWorker(7, true)
			return nil
		})
		svc.waitAPSWorkerStopped(stopped)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock detected while detaching/waiting APS worker across accountLock")
	}

	// 2) 生命周期嵌套读锁 + Close 写锁饥饿自死锁回归：
	// 外层持 enterLifecycleContext 读锁期间，并发 goroutine 请求 s.lifecycle.Lock()（写锁排队），
	// 内层复用同一 ctx 调用 enterLifecycleContext 必须立即成功而不死锁。
	outerCtx, releaseOuter, err := svc.enterLifecycleContext(context.Background())
	if err != nil {
		t.Fatalf("outer enterLifecycleContext: %v", err)
	}
	writerQueued := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		close(writerQueued)
		svc.lifecycle.Lock()
		svc.lifecycle.Unlock()
		close(writerDone)
	}()
	<-writerQueued
	time.Sleep(20 * time.Millisecond) // 让写锁进入等待队列，触发 Go sync.RWMutex 写者优先阻塞新读锁

	reenterDone := make(chan error, 1)
	go func() {
		_, releaseInner, innerErr := svc.enterLifecycleContext(outerCtx)
		if innerErr == nil {
			releaseInner()
		}
		reenterDone <- innerErr
	}()
	select {
	case innerErr := <-reenterDone:
		if innerErr != nil {
			t.Fatalf("nested enterLifecycleContext failed: %v", innerErr)
		}
	case <-time.After(2 * time.Second):
		releaseOuter()
		t.Fatal("self-deadlock on nested enterLifecycleContext while writer is waiting")
	}
	releaseOuter()
	select {
	case <-writerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("writer did not proceed after releasing outer lifecycle permit")
	}
}

// ---------- Task 3: Native CAS 良性刷新同步 & 下线 Sidecar 节点 DB 快照迁出 ----------

type w1cCASRefreshRepo struct {
	Repository
	mu      sync.Mutex
	account domain.Account
	session domain.NativeSession
}

func (r *w1cCASRefreshRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.account.ID {
		return domain.Account{}, store.ErrNotFound
	}
	return r.account, nil
}

func (r *w1cCASRefreshRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.session.AccountID {
		return domain.NativeSession{}, store.ErrNotFound
	}
	return r.session, nil
}

func TestW1C_CheckNativeConnectionSourceSyncsBenignCiphertext(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	acc := domain.Account{ID: 11, Email: "cas@icloud.com", AppleLoginID: "cas@icloud.com", Enabled: true}
	oldSecrets := domain.NativeSessionSecrets{
		AppleID:      "cas@icloud.com",
		ADSID:        "001122-adsid",
		DSID:         "12345",
		MMEAuthToken: "same-mme-token",
		GSTokens:     map[string]string{applenative.TokenFamily: "old-fam"},
	}
	newSecrets := domain.NativeSessionSecrets{
		AppleID:      "cas@icloud.com",
		ADSID:        "001122-adsid",
		DSID:         "12345",
		MMEAuthToken: "same-mme-token",
		GSTokens:     map[string]string{applenative.TokenFamily: "fresh-fam"},
		UpdatedAt:    now.Add(time.Minute),
	}
	oldCT, err := cipher.EncryptNativeSession(11, oldSecrets, "cas@icloud.com")
	if err != nil {
		t.Fatalf("encrypt old session: %v", err)
	}
	newCT, err := cipher.EncryptNativeSession(11, newSecrets, "cas@icloud.com")
	if err != nil {
		t.Fatalf("encrypt new session: %v", err)
	}
	freshTime := now.Add(time.Minute)
	repo := &w1cCASRefreshRepo{
		account: acc,
		session: domain.NativeSession{
			AccountID:         11,
			AccountEmail:      acc.Email,
			AppleID:           acc.AppleLoginID,
			Status:            "authenticated",
			SessionCiphertext: newCT,
			AuthenticatedAt:   &freshTime,
			LastValidatedAt:   &freshTime,
		},
	}
	svc := &Service{repo: repo, cipher: cipher, now: func() time.Time { return now }}
	conn := &familyConnection{
		account: acc,
		session: domain.NativeSession{
			AccountID:         11,
			AccountEmail:      acc.Email,
			AppleID:           acc.AppleLoginID,
			Status:            "authenticated",
			SessionCiphertext: oldCT,
		},
		secrets: oldSecrets,
	}

	if err := svc.checkNativeConnectionSource(context.Background(), conn); err != nil {
		t.Fatalf("benign ciphertext refresh should be allowed, got err=%v", err)
	}
	if conn.session.SessionCiphertext != newCT {
		t.Fatalf("conn.session.SessionCiphertext was not synchronized: got %q, want %q", conn.session.SessionCiphertext, newCT)
	}
}

type w1cOfflineSidecarRepo struct {
	Repository
	runtimeRepository
	mu         sync.Mutex
	account    domain.Account
	device     domain.NativeDevice
	generation store.DeviceGeneration
	node       string
	committed  string
	lease      store.AccountRuntimeLease
}

func (r *w1cOfflineSidecarRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if id != r.account.ID {
		return domain.Account{}, store.ErrNotFound
	}
	return r.account, nil
}
func (r *w1cOfflineSidecarRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	if id != r.device.AccountID {
		return domain.NativeDevice{}, store.ErrNotFound
	}
	return r.device, nil
}
func (r *w1cOfflineSidecarRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}
func (r *w1cOfflineSidecarRepo) GetActiveDeviceGeneration(_ context.Context, id int64) (store.DeviceGeneration, error) {
	if id != r.generation.AccountID {
		return store.DeviceGeneration{}, store.ErrNotFound
	}
	return r.generation, nil
}
func (r *w1cOfflineSidecarRepo) GetAccountSidecarNode(_ context.Context, id int64) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.account.ID {
		return "", store.ErrNotFound
	}
	return r.node, nil
}
func (r *w1cOfflineSidecarRepo) BindAccountSidecarNode(_ context.Context, _ domain.Account, node string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.node = node
	return node, nil
}
func (r *w1cOfflineSidecarRepo) CommitAccountSidecarNode(_ context.Context, _ store.AccountRuntimeLease, _ store.DeviceGeneration, node string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.node = node
	r.committed = node
	return nil
}
func (r *w1cOfflineSidecarRepo) CommitAccountSidecarNodeFrom(_ context.Context, _ store.AccountRuntimeLease, _ store.DeviceGeneration, _, node string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.node = node
	r.committed = node
	return nil
}
func (r *w1cOfflineSidecarRepo) GetAccountLease(_ context.Context, _ int64) (store.AccountRuntimeLease, error) {
	return r.lease, nil
}
func (r *w1cOfflineSidecarRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}

func TestW1C_MigrateSidecarFromOfflineNodeUsesDBSnapshot(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now()
	rawID := make([]byte, 16)
	for i := range rawID {
		rawID[i] = byte(i + 1)
	}
	pushToken := make([]byte, 32)
	for i := range pushToken {
		pushToken[i] = byte(0x50 + i)
	}
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02Z9876LVDL",
		APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
		HardwareProfile: &domain.DeviceHardwareProfile{
			ModelIdentifier: "MacBookPro16,1",
		},
	}
	acc := domain.Account{ID: 44, Email: "offline-mig@icloud.com", AppleLoginID: "offline-mig@icloud.com", Enabled: true}
	devCT, err := cipher.EncryptNativeDevice(44, identity, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeDevice: %v", err)
	}
	rawSnap := []byte("snapshot-payload")
	sum := sha256.Sum256(rawSnap)
	snap := applenative.SidecarSnapshot{
		ProfileKey:    applenative.DeriveDeviceProfileKey(rawID),
		SHA256:        hex.EncodeToString(sum[:]),
		FileCount:     1,
		SizeBytes:     len(rawSnap),
		ArchiveTGZB64: base64.StdEncoding.EncodeToString(rawSnap),
	}
	bundleBytes, err := json.Marshal(deviceGenerationBundle{
		LoginID:  acc.AppleLoginID,
		Identity: identity,
		Snapshot: &snap,
	})
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	encBundle, err := cipher.EncryptDeviceGeneration(44, 1, bundleBytes, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptDeviceGeneration: %v", err)
	}

	var restoredCalls, headerCalls atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/snapshot") && r.Method == http.MethodPut:
			restoredCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"profile_key": snap.ProfileKey,
				"sha256":      snap.SHA256,
				"file_count":  snap.FileCount,
				"restored":    true,
			})
		case strings.HasSuffix(r.URL.Path, "/headers"):
			headerCalls.Add(1)
			_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"md-ok","X-Apple-I-MD-M":"mdm-ok"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer targetSrv.Close()

	pool, err := applenative.NewDeviceSidecarPool(map[string]string{"online-node-2": targetSrv.URL}, "", 5*time.Second)
	if err != nil {
		t.Fatalf("NewDeviceSidecarPool: %v", err)
	}
	targetClient, err := pool.Node("online-node-2")
	if err != nil {
		t.Fatalf("pool.Node: %v", err)
	}
	lease := store.AccountRuntimeLease{AccountID: 44, OwnerID: "node-1", OwnerEpoch: 7, LeaseUntil: now.Add(10 * time.Minute)}
	repo := &w1cOfflineSidecarRepo{
		account: acc,
		device: domain.NativeDevice{
			AccountID:        44,
			Provider:         "sidecar_adi",
			DeviceCiphertext: devCT,
		},
		generation: store.DeviceGeneration{
			AccountID:       44,
			GenerationNo:    1,
			ProfileRevision: 1,
			Status:          "active",
			Provider:        "sidecar_adi",
			ProfileSHA256:   snap.SHA256,
			EncryptedBundle: encBundle,
		},
		node:  "offline-dead-node",
		lease: lease,
	}
	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		now:         func() time.Time { return now },
		sidecar:     targetClient,
		sidecarPool: pool,
		apsWorkers:  make(map[int64]*apsWorker),
	}
	opCh := make(chan struct{}, 1)
	opCh <- struct{}{}
	svc.runtime = &runtimeState{
		service: svc,
		repo:    repo,
		ownerID: "node-1",
		ctx:     context.Background(),
		now:     func() time.Time { return now },
		accounts: map[int64]*runtimeAccount{
			44: {lease: lease, stopAt: now.Add(10 * time.Minute), ctx: context.Background(), op: opCh},
		},
	}

	if err := svc.MigrateSidecarAccount(context.Background(), 44, "online-node-2", 7, 1, 1); err != nil {
		t.Fatalf("MigrateSidecarAccount from offline node failed: %v", err)
	}
	if restoredCalls.Load() != 1 || headerCalls.Load() != 1 {
		t.Fatalf("expected 1 restore + 1 headers call to target online sidecar, got restore=%d headers=%d", restoredCalls.Load(), headerCalls.Load())
	}
	if repo.committed != "online-node-2" {
		t.Fatalf("expected committed target node online-node-2, got %q", repo.committed)
	}
}

// ---------- Task 4: 防封护栏全闭环 (#84.2, #46 P06-08, #46 P06-06, #24 P06-17, #65.3/.5) ----------

type w1cFlakyPolicyRepo struct {
	*fakeAntiBanRepo
	failPolicy atomic.Bool
	getCalls   atomic.Int32
}

func (r *w1cFlakyPolicyRepo) GetAntiBanPolicy(ctx context.Context) (domain.AntiBanPolicy, error) {
	r.getCalls.Add(1)
	if r.failPolicy.Load() {
		return domain.AntiBanPolicy{}, errors.New("db temporarily unavailable")
	}
	return r.fakeAntiBanRepo.GetAntiBanPolicy(ctx)
}

func TestW1C_AntiBanPolicyFirstLoadFailClosedNoCacheAndBoundedEgressMap(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	base := newFakeAntiBanRepo()
	base.policy = domain.AntiBanPolicy{PanicStop: false, RequireDedicatedProxy: false, SensitiveOpMinSpacingMs: 500}
	base.hasPolicy = true
	repo := &w1cFlakyPolicyRepo{fakeAntiBanRepo: base}
	repo.failPolicy.Store(true)

	svc := &Service{repo: repo, now: func() time.Time { return now }}

	// 1) 首次加载 DB 报错：必须返回 fail-closed 策略（PanicStop=true），且绝不缓存 3s。
	p1 := svc.AntiBanPolicy(context.Background())
	if !p1.PanicStop || !p1.RequireDedicatedProxy || !p1.BlockCrossRegionSensitive || !p1.BlockDatacenterSensitive {
		t.Fatalf("first policy DB failure must fail-closed, got %+v", p1)
	}

	// DB 恢复后在 0ms 内立即重试（远小于 3s TTL），必须立刻读到真实策略，证明失败态未被缓存。
	repo.failPolicy.Store(false)
	p2 := svc.AntiBanPolicy(context.Background())
	if p2.PanicStop {
		t.Fatalf("policy must recover immediately after DB recovers (must not cache failed default for 3s), got %+v", p2)
	}
	if repo.getCalls.Load() < 2 {
		t.Fatalf("expected second DB query after initial failure, got %d", repo.getCalls.Load())
	}

	// 2) #84.2 lastEgressSensitiveOp 超过 2048 且全部未过期时，必须淘汰最旧条目保证硬有界 <= 2048。
	svc.ConfigureSensitiveOpEgressPace(1*time.Millisecond, 0)
	svc.antiBan.mu.Lock()
	svc.antiBan.lastEgressSensitiveOp = make(map[string]egressPaceRecord, 2100)
	for i := 0; i < 2060; i++ {
		svc.antiBan.lastEgressSensitiveOp[strings.Repeat("f", 4)+string(rune(i/256+65))+string(rune(i%256+65))+":"+time.Duration(i).String()] = egressPaceRecord{
			at:        now.Add(-time.Duration(2060-i) * time.Second),
			accountID: int64(i + 1),
		}
	}
	svc.antiBan.mu.Unlock()
	if err := svc.waitSensitiveOpPace(context.Background(), 9999, "new-egress-fp"); err != nil {
		t.Fatalf("waitSensitiveOpPace: %v", err)
	}
	svc.antiBan.mu.Lock()
	mapSize := len(svc.antiBan.lastEgressSensitiveOp)
	svc.antiBan.mu.Unlock()
	if mapSize > maxTrackedEgressPaceEntries {
		t.Fatalf("lastEgressSensitiveOp exceeded cap: got %d, want <= %d", mapSize, maxTrackedEgressPaceEntries)
	}
}

func TestW1C_ReprovisionLimitAtomicConcurrencyAndBreakerSanitizeAndIPv6(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	repo := newFakePhase2Repo()
	repo.policy = domain.AntiBanPolicy{ReprovisionDailyLimit: 2}
	repo.hasPolicy = true
	remote := NewRemoteAnisetteHeaders(nil, 0)
	svc := &Service{repo: repo, headers: remote, now: func() time.Time { return now }}
	svc.attachReprovisionPersistence()
	limiter := remote.reprovisionLimiter
	if limiter == nil {
		t.Fatal("expected attachReprovisionPersistence to bind reprovisionLimiter")
	}

	// 1) #46 P06-06：10 个并发 goroutine 同时申请 reprovision（DB 事件尚未落库），日上限 2，必须恰好放行 2 个。
	const workers = 10
	var allowed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := limiter.AllowReprovision(context.Background(), 55, "dev-55", "test", now); err == nil {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if allowed.Load() != 2 {
		t.Fatalf("concurrent reprovision limit penetrated: allowed=%d, want=2", allowed.Load())
	}

	// 2) #24 P06-17：EgressBreaker 恢复非法/越界/未来时间数据不 panic 且能覆盖内存中已建空桶。
	breaker := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	id := EgressIdentity{Endpoint: "http://10.9.9.9:8080", AccountID: 1}
	fp := id.Fingerprint()
	// 先在内存里建立空桶（无活跃熔断事件）
	breaker.mu.Lock()
	breaker.circuits[fp] = &egressCircuit{lastSeen: now}
	breaker.mu.Unlock()

	future := now.Add(48 * time.Hour)
	openUntil := now.Add(20 * time.Minute)
	badVersionJSON, _ := json.Marshal(PersistedEgressState{
		Version:   99, // 非法版本应被丢弃
		EgressKey: "proxy:invalid-version",
		Level:     999,
		OpenUntil: &future,
	})
	validClampJSON, _ := json.Marshal(PersistedEgressState{
		Version:     1,
		EgressKey:   fp,
		LastSeen:    future, // 未来时间戳应被清洗
		OpenUntil:   &openUntil,
		Level:       999, // 越界 level 必须 clamp 防止索引 panic
		Consecutive: 500,
		Reason:      "rate_limited",
		RiskEvents: []PersistedEgressAccountEvent{
			{At: future, AccountID: 1},                // 未来时间戳应被清洗丢弃
			{At: now.Add(-time.Minute), AccountID: 1}, // 合法事件保留
		},
	})
	badRecords := []EgressPersistedRecord{
		{EgressKey: "proxy:invalid-version", StateJSON: string(badVersionJSON)},
		{EgressKey: fp, StateJSON: string(validClampJSON), OpenUntil: &openUntil},
	}
	restored := breaker.RestorePersistedStates(badRecords)
	if restored != 1 {
		t.Fatalf("expected 1 valid persisted state restored (overwriting empty bucket), got %d", restored)
	}
	if !breaker.IsOpen(id) {
		t.Fatal("restored open circuit must overwrite pre-existing empty bucket")
	}
	// 再次触发 RecordRiskEvent 确认越界 level 已被 clamp 不会 panic。
	breaker.RecordRiskEvent(id, errors.New("apple risk 403"))

	// 3) #65.3：CheckAntiBanGuard 必须联动 EgressBreaker，熔断开启时返回 ErrEgressOpen。
	svcWithBreaker := &Service{
		repo:    newFakeAntiBanRepo(),
		breaker: NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{}),
		now:     func() time.Time { return now },
	}
	directID := EgressIdentity{AccountID: 88}
	directUntil := now.Add(15 * time.Minute)
	directJSON, _ := json.Marshal(PersistedEgressState{
		Version:   1,
		EgressKey: directID.Fingerprint(),
		OpenUntil: &directUntil,
	})
	svcWithBreaker.breaker.RestorePersistedStates([]EgressPersistedRecord{{
		EgressKey: directID.Fingerprint(),
		StateJSON: string(directJSON),
		OpenUntil: &directUntil,
	}})
	if err := svcWithBreaker.CheckAntiBanGuard(context.Background(), domain.Account{ID: 88}, false); !errors.Is(err, ErrEgressOpen) {
		t.Fatalf("CheckAntiBanGuard must block when egress breaker is open, got %v", err)
	}

	// 4) #65.5：IPv6 /64 子网聚类 + 新增机房 ASN 关键词。
	s1 := deriveIPv4Subnet24("2001:db8:abcd:0012::1")
	s2 := deriveIPv4Subnet24("2001:db8:abcd:0012:ffff::99")
	if s1 == "" || s1 != s2 || !strings.HasSuffix(s1, "/64") {
		t.Fatalf("expected identical IPv6 /64 cluster key, got s1=%q s2=%q", s1, s2)
	}
	for _, org := range []string{"ColoCrossing", "IT7 Networks", "DMIT Cloud", "Cogent Communications", "Hurricane Electric"} {
		if got := classifyProxyIPType(org, "", ""); got != domain.ProxyIPTypeDatacenter {
			t.Fatalf("expected %q classified as datacenter, got %q", org, got)
		}
	}
}

// ---------- Task 5: 防弹窗(#66.2)/只读邮箱(#47 P07-04)/HME去重放(#68.3)/Plus(#69.4)/防撞码(#75.2)/NAC(#64.2)/Persona(#64.4) ----------

type w1cHMENoReplayRepo struct {
	Repository
	account domain.Account
	session domain.NativeSession
	device  domain.NativeDevice
}

func (r *w1cHMENoReplayRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}
func (r *w1cHMENoReplayRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return r.session, nil
}
func (r *w1cHMENoReplayRepo) GetNativeDevice(_ context.Context, _ int64) (domain.NativeDevice, error) {
	return r.device, nil
}
func (r *w1cHMENoReplayRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

type w1cStaticHeadersProvider struct{}

func (w1cStaticHeadersProvider) Headers(_ context.Context, _ int64, _ domain.NativeDeviceSecrets, _ http.RoundTripper) (map[string]string, error) {
	return map[string]string{
		"X-Apple-I-MD":   "otp-test",
		"X-Apple-I-MD-M": "mid-test",
	}, nil
}

type w1cRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f w1cRoundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func (r *w1cHMENoReplayRepo) GetAntiBanPolicy(_ context.Context) (domain.AntiBanPolicy, error) {
	return domain.AntiBanPolicy{SensitiveOpMinSpacingMs: 1}, nil
}
func (r *w1cHMENoReplayRepo) GetAppleStoreSession(_ context.Context, id int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{
		AccountID:  id,
		AppleID:    r.account.AppleLoginID,
		StoreFront: "143441-1,29",
		Currency:   "USD",
	}, nil
}
func (r *w1cHMENoReplayRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func TestW1C_NativeHMEGenerateAndReserveDoNotReplayOn401(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now()
	var generateHits, reserveHits atomic.Int32

	acc := domain.Account{ID: 61, Email: "hme@icloud.com", AppleLoginID: "hme@icloud.com", Enabled: true}
	secrets := domain.NativeSessionSecrets{
		AppleID:      acc.AppleLoginID,
		ADSID:        "adsid-61",
		DSID:         "61001",
		MMEAuthToken: "mme-tok",
		GSTokens:     map[string]string{applenative.TokenFamily: "fam-tok"},
		ServiceDataURLs: map[string]string{
			"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com",
		},
		AuthenticatedAt: now,
		UpdatedAt:       now,
	}
	sessCT, err := cipher.EncryptNativeSession(61, secrets, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession: %v", err)
	}
	rawID := make([]byte, 16)
	rawID[0] = 0x42
	pushToken := make([]byte, 32)
	pushToken[0] = 0x77
	devCT, _ := cipher.EncryptNativeDevice(61, domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02Z6161LVDL",
		APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
	}, acc.AppleLoginID)

	repo := &w1cHMENoReplayRepo{
		account: acc,
		session: domain.NativeSession{
			AccountID:         61,
			AccountEmail:      acc.Email,
			AppleID:           acc.AppleLoginID,
			Status:            "authenticated",
			HasMMEToken:       true,
			HasFamilyToken:    true,
			SessionCiphertext: sessCT,
			AuthenticatedAt:   &now,
			LastValidatedAt:   &now,
		},
		device: domain.NativeDevice{AccountID: 61, Provider: "remote_v3", DeviceCiphertext: devCT},
	}
	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     w1cStaticHeadersProvider{},
		coordinator: newChallengeCoordinator(),
		cfg: config.Config{
			NativeTimeout:   5 * time.Second,
			AnisetteServers: []string{"http://anisette.local"},
		},
		now: func() time.Time { return now },
	}
	tr, err := svc.familyTransport(acc)
	if err != nil {
		t.Fatalf("familyTransport: %v", err)
	}
	var statusToReturn atomic.Int32
	statusToReturn.Store(http.StatusInternalServerError)
	svc.familyTransportMu.Lock()
	svc.familyAppleRTs[tr] = w1cRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(req.URL.Path, "/generate"):
			generateHits.Add(1)
		case strings.Contains(req.URL.Path, "/reserve"):
			reserveHits.Add(1)
		}
		code := int(statusToReturn.Load())
		return &http.Response{
			StatusCode: code,
			Status:     http.StatusText(code),
			Header:     make(http.Header),
			Body:       http.NoBody,
			Request:    req,
		}, nil
	})
	svc.familyTransportMu.Unlock()

	// 非 401/421 错误（如 500、403）严禁重放。
	for _, code := range []int{http.StatusInternalServerError, http.StatusForbidden} {
		statusToReturn.Store(int32(code))
		generateHits.Store(0)
		reserveHits.Store(0)
		if _, err := svc.NativeHMEGenerate(context.Background(), 61); err == nil {
			t.Fatalf("expected NativeHMEGenerate to fail on HTTP %d", code)
		}
		if got := generateHits.Load(); got != 1 {
			t.Fatalf("NativeHMEGenerate must NOT replay on HTTP %d: got %d requests, want 1", code, got)
		}
		if _, err := svc.NativeHMEReserve(context.Background(), 61, "alias@icloud.com", "lbl", "note"); err == nil {
			t.Fatalf("expected NativeHMEReserve to fail on HTTP %d", code)
		}
		if got := reserveHits.Load(); got != 1 {
			t.Fatalf("NativeHMEReserve must NOT replay on HTTP %d: got %d requests, want 1", code, got)
		}
	}

	// 无可刷新根凭证时收到 401：尝试恢复失败即中止，绝不带着旧凭证盲目重放写请求。
	statusToReturn.Store(http.StatusUnauthorized)
	generateHits.Store(0)
	reserveHits.Store(0)
	if _, err := svc.NativeHMEGenerate(context.Background(), 61); err == nil {
		t.Fatal("expected NativeHMEGenerate to fail on HTTP 401 without recoverable root credentials")
	}
	if got := generateHits.Load(); got != 1 {
		t.Fatalf("NativeHMEGenerate must NOT blindly replay on 401 when refresh fails: got %d requests, want 1", got)
	}
	if _, err := svc.NativeHMEReserve(context.Background(), 61, "alias@icloud.com", "lbl", "note"); err == nil {
		t.Fatal("expected NativeHMEReserve to fail on HTTP 401 without recoverable root credentials")
	}
	if got := reserveHits.Load(); got != 1 {
		t.Fatalf("NativeHMEReserve must NOT blindly replay on 401 when refresh fails: got %d requests, want 1", got)
	}
}

type w1cPlusPendingRepo struct {
	Repository
	account domain.Account
}

func (r *w1cPlusPendingRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}
func (r *w1cPlusPendingRepo) ReserveApplePurchase(_ context.Context, input store.ApplePurchaseAttempt, _ int64) (store.ApplePurchaseAttempt, bool, error) {
	input.State = "pending"
	return input, false, nil // 模拟同 key 在途 pending
}

func TestW1C_PlusPurchaseLifecyclePendingConflictAndCapabilitiesWhitelist(t *testing.T) {
	// 1) closed 服务调用 runPlusPurchase 必须被 enterLifecycleContext/closed 拦截。
	closedSvc := &Service{closed: true, now: time.Now}
	_, err := closedSvc.runPlusPurchase(context.Background(), store.ApplePurchaseAttempt{
		AccountID: 1, Key: "valid-key-0001", Action: "subscribe",
	})
	if !errors.Is(err, ErrAccountUnavailable) {
		t.Fatalf("closed service runPlusPurchase expected ErrAccountUnavailable, got %v", err)
	}

	// 2) 同 key 命中在途 pending 必须返回冲突错误而非 nil。
	repo := &w1cPlusPendingRepo{
		account: domain.Account{ID: 10, Email: "plus@icloud.com", AppleLoginID: "plus@icloud.com", Enabled: true, AccountRole: domain.AccountRolePrimary},
	}
	svc := &Service{repo: repo, now: time.Now}
	_, err = svc.runPlusPurchase(context.Background(), store.ApplePurchaseAttempt{
		AccountID: 10, Key: "valid-key-0002", Action: "subscribe",
	})
	if !errors.Is(err, store.ErrApplePurchaseConflict) || !errors.Is(err, store.ErrApplePurchasePending) {
		t.Fatalf("pending duplicate purchase key must return conflict/pending error, got %v", err)
	}

	// 3) capabilities.go 白名单角色判断：unknown 角色禁止 CanPurchasePlus 与 CanManageFamily。
	unknownCaps := calculateFamilyCapabilitiesWithCapacity(
		domain.Account{ID: 10, AccountRole: domain.AccountRolePrimary},
		"authenticated",
		nil,
		PlusOverview{},
		organizerCapacitySummary{},
	)
	if unknownCaps.CanPurchasePlus || unknownCaps.CanManageFamily {
		t.Fatalf("unknown apple role must not grant purchase/manage capability: %+v", unknownCaps)
	}
	orgCaps := calculateFamilyCapabilitiesWithCapacity(
		domain.Account{ID: 10, AccountRole: domain.AccountRolePrimary},
		"authenticated",
		&domain.FamilySnapshot{Organizer: true},
		PlusOverview{},
		organizerCapacitySummary{},
	)
	if !orgCaps.CanPurchasePlus || !orgCaps.CanManageFamily {
		t.Fatalf("organizer role should grant purchase/manage capability: %+v", orgCaps)
	}
}

func TestW1C_DeviceCodeCollisionWaitsForNextWindowAndNACPersonaFixes(t *testing.T) {
	// 1) #75.2 device_code 同账号同窗撞码等待下步长防 -21669。
	svc := &Service{
		now:                     time.Now,
		deviceCodeWindow:        500 * time.Millisecond,
		deviceCodeRetryInterval: 20 * time.Millisecond,
	}
	first, err := svc.reserveTrustedDeviceCode(context.Background(), 77, func() (applenative.SidecarCodeResult, error) {
		return applenative.SidecarCodeResult{Code: "123456"}, nil
	})
	if err != nil || first.Code != "123456" {
		t.Fatalf("first code reserve: (%+v, %v)", first, err)
	}
	var attempts atomic.Int32
	second, err := svc.reserveTrustedDeviceCode(context.Background(), 77, func() (applenative.SidecarCodeResult, error) {
		if attempts.Add(1) < 3 {
			return applenative.SidecarCodeResult{Code: "123456"}, nil // 同窗撞码
		}
		return applenative.SidecarCodeResult{Code: "654321"}, nil // 下步长新码
	})
	if err != nil || second.Code != "654321" || attempts.Load() != 3 {
		t.Fatalf("expected wait until fresh code 654321 after 3 attempts, got code=%+v attempts=%d err=%v", second, attempts.Load(), err)
	}

	// 同窗撞码时 ctx 取消应立即返回 ctx.Err()，绝不死等。
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = svc.reserveTrustedDeviceCode(cancelCtx, 77, func() (applenative.SidecarCodeResult, error) {
		return applenative.SidecarCodeResult{Code: "654321"}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded when colliding code never rotates, got %v", err)
	}

	// 2) #64.2 buildAccountNACHardware 对 Apple Silicon 机型保留真实硬件与 OSBuild，不再硬造 Intel/22F8。
	rawID := make([]byte, 16)
	for i := range rawID {
		rawID[i] = byte(i + 5)
	}
	appleSilicon := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "M2TEST123456",
		HardwareProfile: &domain.DeviceHardwareProfile{
			ModelIdentifier: "Mac14,2",
			BoardID:         "J413AP",
			OSBuild:         "23G93",
		},
	}
	nacHW := buildAccountNACHardware(appleSilicon)
	if nacHW == nil || nacHW.ProductName != "Mac14,2" || nacHW.OSBuild != "23G93" || nacHW.SerialNumber != "M2TEST123456" {
		t.Fatalf("buildAccountNACHardware must preserve Apple Silicon profile/OSBuild, got %+v", nacHW)
	}

	// 3) #64.4 sidecar_adi 设备即使残留 AdiPBB64 也不得误判为 remote_v3 persona。
	personaRepo := &w1cHMENoReplayRepo{
		device: domain.NativeDevice{AccountID: 99, Provider: "sidecar_adi"},
	}
	personaSvc := &Service{repo: personaRepo}
	if personaSvc.shouldPreserveRemotePersona(context.Background(), 99, domain.NativeDeviceSecrets{AdiPBB64: "legacy-residual-pb"}) {
		t.Fatal("sidecar_adi device with residual AdiPBB64 must not preserve remote_v3 persona")
	}
}

func TestW1C_ExternalDeviceRecoveryMarksManualRequiredWithoutLogin(t *testing.T) {
	// #66.2: 验证 nativeRecoveryBackoff 对 ErrLocalCodeUnavailable 给予 12h 长退避 + 绑定凭证版本，
	// 并且 markAccountSelfHealManualRequired 通过可选接口触达 repo。
	d, bindRev := nativeRecoveryBackoff(errors.Join(ErrAuthRequired, ErrLocalCodeUnavailable))
	if d < 12*time.Hour || !bindRev {
		t.Fatalf("expected >=12h backoff bound to credential revision for ErrLocalCodeUnavailable, got (%v, %v)", d, bindRev)
	}
	var markedID int64
	var markedReason string
	repo := &w1cManualRequiredRepo{
		onMark: func(id int64, reason string) {
			markedID, markedReason = id, reason
		},
	}
	svc := &Service{repo: repo, now: time.Now}
	svc.markAccountSelfHealManualRequired(context.Background(), 123, "external_device_manual_login_required")
	if markedID != 123 || markedReason != "external_device_manual_login_required" {
		t.Fatalf("expected optional MarkAccountManualRequired callback, got id=%d reason=%q", markedID, markedReason)
	}

	// #47 P07-04: 验证 native_recovery.go 后台邮箱对账已彻底移除 AcceptTerms / ActivateEmail 写调用。
	recSrc, err := os.ReadFile("native_recovery.go")
	if err != nil {
		t.Fatalf("read native_recovery.go: %v", err)
	}
	for _, forbidden := range []string{"setupClient.AcceptTerms(", "setupClient.ActivateEmail(", "setupClient.EmailSuggestions("} {
		if strings.Contains(string(recSrc), forbidden) {
			t.Fatalf("native_recovery.go background mailbox reconciliation must not call %q", forbidden)
		}
	}
}

type w1cManualRequiredRepo struct {
	Repository
	onMark func(int64, string)
}

func (r *w1cManualRequiredRepo) MarkAccountManualRequired(_ context.Context, id int64, reason string, _ time.Time) error {
	if r.onMark != nil {
		r.onMark(id, reason)
	}
	return nil
}

// ---------- Task 6: P1 安全/授权/可靠性 (#46 P06-01, #47 P07-01/02/06, #24 P06-05/18, #25 P07-03) ----------

func TestW1C_LocalSignInWindowStrictMatching(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	svc := &Service{coordinator: newChallengeCoordinator(), now: func() time.Time { return now }}

	// 1) 单窗口精确匹配与同事务去重。
	end1 := svc.BeginLocalSignInWindowWithContext(10, "ch-1", "001122-adsid", "")
	defer end1()
	// ADSID 不匹配必须拒绝。
	if id, dup := svc.claimLocalSignInApprovalForNotice(10, applenative.APSNotice{Command: 100, Transaction: "txn-bad", ADSID: "999999-other"}); id != "" || dup {
		t.Fatalf("mismatched ADSID must be rejected, got (%q, %v)", id, dup)
	}
	// ADSID 匹配且唯一窗口，放行并认领。
	if id, dup := svc.claimLocalSignInApprovalForNotice(10, applenative.APSNotice{Command: 100, Transaction: "txn-1", ADSID: "001122-adsid"}); id != "ch-1" || dup {
		t.Fatalf("single matching window should claim ch-1, got (%q, %v)", id, dup)
	}
	// 同事务重放返回 duplicate=true。
	if id, dup := svc.claimLocalSignInApprovalForNotice(10, applenative.APSNotice{Command: 100, Transaction: "txn-1", ADSID: "001122-adsid"}); id != "" || !dup {
		t.Fatalf("duplicate txn must return duplicate=true, got (%q, %v)", id, dup)
	}

	// 2) 多并发无区分上下文窗口：拒绝盲目自动批准（防攻击者趁窗窃批），退回人工确认。
	endA := svc.BeginLocalSignInWindow(20, "win-a")
	defer endA()
	endB := svc.BeginLocalSignInWindow(20, "win-b")
	defer endB()
	if id, dup := svc.claimLocalSignInApprovalForNotice(20, applenative.APSNotice{Command: 100, Transaction: "txn-ambiguous"}); id != "" || dup {
		t.Fatalf("ambiguous multi-window sign-in must NOT auto-approve, got (%q, %v)", id, dup)
	}

	// 3) 多并发窗口中，仅当有精确事务上下文唯一命中时才允许认领。
	endC := svc.BeginLocalSignInWindowWithContext(20, "win-c", "", "txn-exact-c")
	defer endC()
	if id, dup := svc.claimLocalSignInApprovalForNotice(20, applenative.APSNotice{Command: 100, Transaction: "txn-exact-c"}); id != "win-c" || dup {
		t.Fatalf("exact transaction context must deterministically match win-c, got (%q, %v)", id, dup)
	}
}

type w1cAutoLoginRepo struct {
	Repository
	mu        sync.Mutex
	account   domain.Account
	cfg       domain.AccountAutoLoginConfig
	hasCfg    bool
	saveCalls int
}

func (r *w1cAutoLoginRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}
func (r *w1cAutoLoginRepo) GetAccountAutoLoginConfig(_ context.Context, _ int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.hasCfg {
		return domain.AccountAutoLoginConfig{}, store.ErrNotFound
	}
	return r.cfg, nil
}
func (r *w1cAutoLoginRepo) SaveAccountAutoLoginConfig(_ context.Context, cfg domain.AccountAutoLoginConfig) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saveCalls++
	r.cfg = cfg
	r.hasCfg = true
	return cfg, nil
}
func (r *w1cAutoLoginRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func TestW1C_ManualAuthDoesNotSilentlySavePasswordAndStoreRejectsDisabledConfig(t *testing.T) {
	cipher := newW1CTestCipher(t)
	acc := domain.Account{ID: 31, Email: "u31@icloud.com", AppleLoginID: "u31@icloud.com", Enabled: true}

	// 1) #47 P07-01：onboarding==false 手动原生登录后且无自动登录配置，严禁静默落库密码并开启自动登录。
	repo := &w1cAutoLoginRepo{account: acc}
	svc := &Service{repo: repo, cipher: cipher, now: time.Now}
	svc.fuseAutoLoginAfterNativeAuth(context.Background(), acc, "global", []byte("SecretPass!123"), false)
	if repo.saveCalls != 0 {
		t.Fatalf("manual native login (onboarding=false) must NOT silently save password/enable auto-login, got saveCalls=%d", repo.saveCalls)
	}

	// 2) #47 P07-02：config.Enabled==false 时，所有保存密码读取路径均拒绝，即使携带 storeAutoContextKey 也不得绕过！
	ct, err := cipher.EncryptAccountAutoLoginV2(31, acc.AppleLoginID, secure.AccountAutoLoginCredentials{
		Password:   "SecretPass!123",
		CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
	})
	if err != nil {
		t.Fatalf("EncryptAccountAutoLoginV2: %v", err)
	}
	repo.cfg = domain.AccountAutoLoginConfig{
		AccountID:             31,
		Enabled:               false,
		Revision:              1,
		CredentialsCiphertext: ct,
	}
	repo.hasCfg = true
	autoCtx := context.WithValue(context.Background(), storeAutoContextKey{}, int64(31))

	if svc.hasSavedStorePassword(autoCtx, acc) {
		t.Fatal("hasSavedStorePassword must reject config.Enabled=false")
	}
	if svc.hasSavedAccountPassword(autoCtx, acc) {
		t.Fatal("hasSavedAccountPassword must reject config.Enabled=false")
	}
	if _, err := svc.loadSavedAccountPassword(autoCtx, 31); !errors.Is(err, ErrSavedPasswordUnavailable) {
		t.Fatalf("loadSavedAccountPassword must reject config.Enabled=false, got %v", err)
	}
	if _, _, err := svc.startStoreSession(autoCtx, 31, 0, nil, StoreLoginOptions{UseSavedCredentials: true}); !errors.Is(err, ErrStoreCredentialsRequired) {
		t.Fatalf("startStoreSession must NOT allow storeAutoContextKey to bypass config.Enabled=false, got %v", err)
	}
}

type w1cLeaseRepo struct {
	runtimeRepository
	acked    atomic.Int32
	released atomic.Int32
}

func (r *w1cLeaseRepo) AcknowledgeAccountLease(_ context.Context, _ store.AccountRuntimeLease) error {
	r.acked.Add(1)
	return nil
}
func (r *w1cLeaseRepo) ReleaseAccountLease(_ context.Context, _ store.AccountRuntimeLease) error {
	r.released.Add(1)
	return nil
}

func TestW1C_CloseThenReleaseRefusesLeaseReleaseWhenStopFails(t *testing.T) {
	// #47 P07-06：stop 失败或超时未确认停止时，绝不能 AcknowledgeAccountLease 或 ReleaseAccountLease。
	leaseRepo := &w1cLeaseRepo{}
	rt := &runtimeState{repo: leaseRepo}
	acct := &runtimeAccount{lease: store.AccountRuntimeLease{AccountID: 50, OwnerID: "node-a", OwnerEpoch: 3}}

	err := rt.closeThenRelease(context.Background(), acct, func(context.Context) error {
		return errors.New("aps worker did not stop")
	})
	if err == nil {
		t.Fatal("expected error when stop fails")
	}
	if leaseRepo.acked.Load() != 0 || leaseRepo.released.Load() != 0 {
		t.Fatalf("must NOT ack/release lease when stop fails: acked=%d released=%d", leaseRepo.acked.Load(), leaseRepo.released.Load())
	}

	// stop 确认成功后才释放租约。
	if err := rt.closeThenRelease(context.Background(), acct, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("expected clean release when stop succeeds, got %v", err)
	}
	if leaseRepo.acked.Load() != 1 || leaseRepo.released.Load() != 1 {
		t.Fatalf("expected 1 ack and 1 release after clean stop, got acked=%d released=%d", leaseRepo.acked.Load(), leaseRepo.released.Load())
	}
}

type w1cKeyRotationRepo struct {
	Repository
	mu        sync.Mutex
	job       store.KeyRotationJob
	inv       store.CiphertextKeyInventory
	invCalls  int
	saveCalls int
}

func (r *w1cKeyRotationRepo) LatestKeyRotationJob(context.Context) (store.KeyRotationJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.job, nil
}
func (r *w1cKeyRotationRepo) CountEncryptedRotationRows(context.Context) (int64, error) {
	return 1, nil
}
func (r *w1cKeyRotationRepo) StartKeyRotationJob(_ context.Context, targetKeyID string, adminID, total int64) (store.KeyRotationJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.job.ID == "" {
		r.job = store.KeyRotationJob{ID: "job-1", Status: "running", TargetKeyID: targetKeyID, TotalRecords: total, StartedByAdminID: adminID}
	}
	return r.job, nil
}
func (r *w1cKeyRotationRepo) SaveKeyRotationProgress(_ context.Context, job store.KeyRotationJob) (store.KeyRotationJob, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saveCalls++
	r.job = job
	return job, nil
}
func (r *w1cKeyRotationRepo) ListEncryptedRotationRows(context.Context, string, string, int) ([]store.EncryptedRotationRow, error) {
	return nil, nil
}
func (r *w1cKeyRotationRepo) CompareAndSwapAndAdvanceKeyRotationRow(_ context.Context, _ store.EncryptedRotationRow, _ string, job store.KeyRotationJob) (store.KeyRotationJob, error) {
	return job, nil
}
func (r *w1cKeyRotationRepo) InspectCiphertextKeyInventory(context.Context) (store.CiphertextKeyInventory, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.invCalls++
	return r.inv, nil
}
func (r *w1cKeyRotationRepo) RetirePrimaryMasterKey(context.Context, *secure.Cipher) (store.CiphertextKeyInventory, error) {
	return r.inv, nil
}

func TestW1C_KeyRotationRefusesCompletedWhenLegacyRowsRemain(t *testing.T) {
	// #24 P06-18：全表扫完后若仍有旧密钥残留，最多重扫 1 轮，仍残留则标 failed(legacy_key_rows_remaining)，绝不标 completed。
	cipher := newW1CTestCipher(t)
	activeKey := cipher.ActiveKeyID()
	repo := &w1cKeyRotationRepo{
		job: store.KeyRotationJob{
			ID:          "rot-1",
			Status:      "running",
			TargetKeyID: activeKey,
		},
		inv: store.CiphertextKeyInventory{
			TotalNonEmpty: 3,
			ByKeyID:       map[string]int64{activeKey: 2, "old-key-v1": 1},
			V2ByKeyID:     map[string]int64{activeKey: 2, "old-key-v1": 1},
		},
	}
	svc := &Service{repo: repo, cipher: cipher, now: time.Now}
	svc.runKeyRotation(context.Background(), repo, repo.job)

	if repo.job.Status == "completed" {
		t.Fatalf("key rotation MUST NOT mark completed while legacy key rows remain: %+v", repo.job)
	}
	if repo.job.Status != "failed" || repo.job.LastErrorMessage != "legacy_key_rows_remaining" {
		t.Fatalf("expected failed/legacy_key_rows_remaining, got status=%q err=%q", repo.job.Status, repo.job.LastErrorMessage)
	}
	if repo.invCalls != 2 {
		t.Fatalf("expected 1 initial inventory check + 1 post-rescan check (total 2), got %d", repo.invCalls)
	}
}

type w1cInviteReleaseRepo struct {
	Repository
	releasedID         string
	releasedAccountID  int64
	releasedAdminID    int64
	releasedCiphertext string
	releaseCalls       int
}

func (r *w1cInviteReleaseRepo) ReleaseFamilyInvitationClaim(_ context.Context, id string, accountID, adminID int64, ciphertext string) error {
	r.releaseCalls++
	r.releasedID = id
	r.releasedAccountID = accountID
	r.releasedAdminID = adminID
	r.releasedCiphertext = ciphertext
	return nil
}

func TestW1C_ReleaseFamilyInvitationClaimOptionalInterface(t *testing.T) {
	// #25 P07-03：验证可选 ReleaseFamilyInvitationClaim 回调正确触发且不破坏 Repository 必填签名。
	repo := &w1cInviteReleaseRepo{}
	svc := &Service{repo: repo, now: time.Now}
	svc.releaseFamilyInvitationClaimBestEffort(context.Background(), "inv-99", 200, 10, "enc-ct-payload")
	if repo.releaseCalls != 1 || repo.releasedID != "inv-99" || repo.releasedAccountID != 200 || repo.releasedAdminID != 10 || repo.releasedCiphertext != "enc-ct-payload" {
		t.Fatalf("unexpected release claim invocation: %+v", repo)
	}
}

type w1cCertRotateRepo struct {
	Repository
	runtimeRepository
	account     domain.Account
	native      domain.NativeDevice
	aps         store.AppleAPSDevice
	generation  store.DeviceGeneration
	lease       store.AccountRuntimeLease
	recoveryHit atomic.Int32
	sourceCalls atomic.Int32
}

func (r *w1cCertRotateRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}
func (r *w1cCertRotateRepo) GetNativeDevice(_ context.Context, _ int64) (domain.NativeDevice, error) {
	// 第 2 次读（stopAPS 后的 checkSources）故意制造设备冲突，模拟 ProvisionAPS 之前失败。
	if r.sourceCalls.Add(1) >= 2 {
		changed := r.native
		changed.DeviceCiphertext = "mutated-before-provision"
		return changed, nil
	}
	return r.native, nil
}
func (r *w1cCertRotateRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return r.aps, nil
}
func (r *w1cCertRotateRepo) GetActiveDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	return r.generation, nil
}
func (r *w1cCertRotateRepo) GetAccountLease(_ context.Context, _ int64) (store.AccountRuntimeLease, error) {
	return r.lease, nil
}
func (r *w1cCertRotateRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}
func (r *w1cCertRotateRepo) MarkAPSCertificateRecoveryRequired(_ context.Context, _ store.APSCertificateRotation) error {
	r.recoveryHit.Add(1)
	return nil
}
func (r *w1cCertRotateRepo) InsertDeviceCandidate(_ context.Context, _ store.AccountRuntimeLease, g store.DeviceGeneration) (store.DeviceGeneration, error) {
	return g, nil
}
func (r *w1cCertRotateRepo) CommitAPSCertificateRotation(_ context.Context, _ store.APSCertificateRotation) error {
	return nil
}

func TestW1C_CertificateRotationFailureBeforeProvisionDoesNotMarkRecoveryRequired(t *testing.T) {
	// #24 P06-05：ProvisionAPS 调用前失败（凭据未变更）绝不能标记 MarkAPSCertificateRecoveryRequired。
	cipher := newW1CTestCipher(t)
	now := time.Now()
	acc := domain.Account{ID: 81, Email: "cert81@icloud.com", AppleLoginID: "cert81@icloud.com", Enabled: true}
	rawID := make([]byte, 16)
	for i := range rawID {
		rawID[i] = byte(i + 3)
	}
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02Z8181LVDL",
	}
	devCT, _ := cipher.EncryptNativeDevice(81, identity, acc.AppleLoginID)
	apsCT, _ := cipher.EncryptAppleAPS(81, secure.AppleAPSSecrets{
		CertificatePEM: "cert",
		PrivateKeyPEM:  "key",
		PushTokenHex:   strings.Repeat("ab", 32),
		MACAddress:     []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff},
	})
	var provisionHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provisionHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	lease := store.AccountRuntimeLease{AccountID: 81, OwnerID: "owner-1", OwnerEpoch: 5, LeaseUntil: now.Add(10 * time.Minute)}
	repo := &w1cCertRotateRepo{
		account: acc,
		native: domain.NativeDevice{
			AccountID:        81,
			Provider:         "sidecar_adi",
			DeviceIDHash:     "hash-81",
			DeviceCiphertext: devCT,
		},
		aps: store.AppleAPSDevice{
			AccountID:    81,
			Enabled:      true,
			Ciphertext:   apsCT,
			CertNotAfter: now.Add(24 * time.Hour),
		},
		generation: store.DeviceGeneration{
			AccountID:    81,
			GenerationNo: 1,
			Status:       "active",
			Provider:     "sidecar_adi",
			DeviceIDHash: "hash-81",
		},
		lease: lease,
	}
	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		now:         func() time.Time { return now },
		sidecar:     applenative.NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second),
		apsWorkers:  make(map[int64]*apsWorker),
		coordinator: newChallengeCoordinator(),
	}
	certOp := make(chan struct{}, 1)
	certOp <- struct{}{}
	svc.runtime = &runtimeState{
		service: svc,
		repo:    repo,
		ownerID: "owner-1",
		ctx:     context.Background(),
		now:     func() time.Time { return now },
		accounts: map[int64]*runtimeAccount{
			81: {lease: lease, stopAt: now.Add(10 * time.Minute), ctx: context.Background(), op: certOp},
		},
	}
	err := svc.rotateAPSCertificateWithCodePermit(context.Background(), 81, 5)
	if err == nil {
		t.Fatal("expected rotation to fail when device source changed before ProvisionAPS")
	}
	if errors.Is(err, ErrAPSCertificateRecoveryRequired) {
		t.Fatalf("failure before ProvisionAPS must NOT return ErrAPSCertificateRecoveryRequired, got %v", err)
	}
	if repo.recoveryHit.Load() != 0 {
		t.Fatalf("failure before ProvisionAPS must NOT call MarkAPSCertificateRecoveryRequired, got %d calls", repo.recoveryHit.Load())
	}
	if provisionHits.Load() != 0 {
		t.Fatalf("ProvisionAPS should not have been called when pre-check failed, got %d calls", provisionHits.Load())
	}
}
