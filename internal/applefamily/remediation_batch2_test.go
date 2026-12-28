package applefamily

import (
	"bytes"
	"container/list"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"howett.net/plist"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type batch2RuntimeTestRepo struct {
	*stubRuntimeGovRepo
	nativeDevice        domain.NativeDevice
	nativeDeviceErr     error
	dueIDs              []int64
	claimCalls          atomic.Int32
	claimJob            store.AccountJob
	claimErr            error
	seedBatchCalled     bool
	seededJobs          []store.AccountJob
	getAccountFn        func(int64) (domain.Account, error)
	leaseByAccount      map[int64]store.AccountRuntimeLease
	saveSessionErr      error
	saveSessionCalls    atomic.Int32
	savedSessionRows    []domain.NativeSession
	savedSessionMu      sync.Mutex
	apsCertCommitHook   func()
	recoveryMarks       atomic.Int32
	candidateGenNo      int
	activeGeneration    store.DeviceGeneration
	activeGenerationErr error
	latestGeneration    store.DeviceGeneration
	latestGenerationErr error
	clearAPSCalls       atomic.Int32
	clearAPSCtxErr      error
	apsMu               sync.Mutex
}

func (r *batch2RuntimeTestRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.getAccountFn != nil {
		return r.getAccountFn(id)
	}
	return r.stubRuntimeGovRepo.GetAccount(context.Background(), id)
}

func (r *batch2RuntimeTestRepo) GetNativeDevice(_ context.Context, _ int64) (domain.NativeDevice, error) {
	if r.nativeDeviceErr != nil {
		return domain.NativeDevice{}, r.nativeDeviceErr
	}
	return r.nativeDevice, nil
}

func (r *batch2RuntimeTestRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func (r *batch2RuntimeTestRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *batch2RuntimeTestRepo) GetAppleDeviceListSnapshot(_ context.Context, _ int64) (domain.AppleDeviceListSnapshot, error) {
	return domain.AppleDeviceListSnapshot{}, store.ErrNotFound
}

func (r *batch2RuntimeTestRepo) GetAccountLease(_ context.Context, id int64) (store.AccountRuntimeLease, error) {
	if r.leaseByAccount != nil {
		if lease, ok := r.leaseByAccount[id]; ok {
			return lease, nil
		}
	}
	return r.stubRuntimeGovRepo.GetAccountLease(context.Background(), id)
}

func (r *batch2RuntimeTestRepo) SubscribeAccountJobs(chan struct{}) func() { return func() {} }
func (r *batch2RuntimeTestRepo) NextAccountJobAt(context.Context, []int64) (time.Time, error) {
	return time.Time{}, nil
}
func (r *batch2RuntimeTestRepo) DueAccountJobIDs(context.Context, []int64) ([]int64, error) {
	return slices.Clone(r.dueIDs), nil
}
func (r *batch2RuntimeTestRepo) RenewAccountLeasesBatch(context.Context, string, []store.AccountLeaseRenewal, time.Duration) (map[int64]time.Time, error) {
	return nil, nil
}
func (r *batch2RuntimeTestRepo) ClaimAccountJob(_ context.Context, _ store.AccountRuntimeLease, _ string, _ time.Duration) (store.AccountJob, error) {
	r.claimCalls.Add(1)
	if r.claimErr != nil {
		return store.AccountJob{}, r.claimErr
	}
	return r.claimJob, nil
}
func (r *batch2RuntimeTestRepo) SeedRuntimeJob(_ context.Context, _ store.AccountRuntimeLease, job store.AccountJob) (store.AccountJob, error) {
	r.seededJobs = append(r.seededJobs, job)
	return job, nil
}
func (r *batch2RuntimeTestRepo) SeedRuntimeJobs(_ context.Context, _ store.AccountRuntimeLease, jobs []store.AccountJob) ([]store.AccountJob, error) {
	r.seedBatchCalled = true
	r.seededJobs = append(r.seededJobs, jobs...)
	return jobs, nil
}
func (r *batch2RuntimeTestRepo) GetActiveDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	if r.activeGenerationErr != nil {
		return store.DeviceGeneration{}, r.activeGenerationErr
	}
	return r.activeGeneration, nil
}
func (r *batch2RuntimeTestRepo) GetLatestDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	if r.latestGenerationErr != nil {
		return store.DeviceGeneration{}, r.latestGenerationErr
	}
	if r.latestGeneration.Status != "" || r.latestGeneration.AccountID != 0 {
		return r.latestGeneration, nil
	}
	if r.activeGeneration.Status != "" || r.activeGeneration.AccountID != 0 {
		return r.activeGeneration, nil
	}
	return store.DeviceGeneration{}, store.ErrNotFound
}
func (r *batch2RuntimeTestRepo) InsertDeviceCandidate(_ context.Context, _ store.AccountRuntimeLease, g store.DeviceGeneration) (store.DeviceGeneration, error) {
	r.candidateGenNo++
	g.GenerationNo = r.candidateGenNo
	g.Status = "candidate"
	return g, nil
}
func (r *batch2RuntimeTestRepo) CommitAPSCertificateRotation(_ context.Context, _ store.APSCertificateRotation) error {
	if r.apsCertCommitHook != nil {
		r.apsCertCommitHook()
	}
	return nil
}
func (r *batch2RuntimeTestRepo) MarkAPSCertificateRecoveryRequired(_ context.Context, _ store.APSCertificateRotation) error {
	r.recoveryMarks.Add(1)
	return nil
}
func (r *batch2RuntimeTestRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	r.apsMu.Lock()
	defer r.apsMu.Unlock()
	if r.apsErr != nil {
		return store.AppleAPSDevice{}, r.apsErr
	}
	return r.aps, nil
}
func (r *batch2RuntimeTestRepo) UpdateAppleAPSConnection(_ context.Context, dev store.AppleAPSDevice, _, _ string, _ int64) error {
	r.apsMu.Lock()
	r.aps = dev
	r.apsMu.Unlock()
	return nil
}
func (r *batch2RuntimeTestRepo) ClearAppleAPSRegistration(ctx context.Context, _ int64, _ string, _ int64) error {
	r.clearAPSCalls.Add(1)
	r.clearAPSCtxErr = ctx.Err()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.apsMu.Lock()
	r.aps.DeviceRegistered = false
	r.aps.RotationReregisterPending = false
	r.apsMu.Unlock()
	return nil
}
func (r *batch2RuntimeTestRepo) SaveAppleDeviceListSnapshot(_ context.Context, _ domain.AppleDeviceListSnapshot, _ string, _ int64) error {
	return nil
}
func (r *batch2RuntimeTestRepo) SaveNativeSessionForAccount(_ context.Context, row domain.NativeSession, _ int64) error {
	r.saveSessionCalls.Add(1)
	if r.saveSessionErr != nil {
		return r.saveSessionErr
	}
	r.savedSessionMu.Lock()
	r.savedSessionRows = append(r.savedSessionRows, row)
	r.native = row
	r.savedSessionMu.Unlock()
	return nil
}

func TestBatch2_A1_SeedJobsStaggerAndDisabledAccountImmediateFirst(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	base := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 101, Email: "a1@icloud.com", Enabled: true},
		native:          domain.NativeSession{AccountID: 101, Status: "authenticated", SessionCiphertext: "cipher"},
		aps:             store.AppleAPSDevice{AccountID: 101, Enabled: true, CertNotAfter: now.Add(30 * 24 * time.Hour)},
	}
	repo := &batch2RuntimeTestRepo{stubRuntimeGovRepo: base}
	svc := &Service{
		repo:    repo,
		now:     func() time.Time { return now },
		sidecar: applenative.NewDeviceSidecarClient("http://127.0.0.1:1", "", nil, time.Second),
	}
	rt := &runtimeState{
		service:        svc,
		repo:           repo,
		scheduler:      repo,
		ownerID:        "node-a1",
		planGeneration: 1,
		now:            func() time.Time { return now },
		accounts:       make(map[int64]*runtimeAccount),
		budgets:        newRuntimeBudgets(),
		jobWake:        make(chan struct{}, 1),
	}
	acct := &runtimeAccount{
		account:  base.account,
		lease:    store.AccountRuntimeLease{AccountID: 101, OwnerEpoch: 2},
		group:    "grp-1",
		ctx:      context.Background(),
		stopAt:   now.Add(time.Hour),
		op:       make(chan struct{}, 1),
		restored: false,
	}
	if err := rt.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs(enabled) failed: %v", err)
	}
	byKey := make(map[string]store.AccountJob, len(repo.seededJobs))
	for _, job := range repo.seededJobs {
		byKey[job.DedupeKey] = job
	}
	bootstrap, ok := byKey["runtime-restore:101"]
	if !ok {
		t.Fatalf("missing runtime-restore:101 job, seeded=%+v", repo.seededJobs)
	}
	first := bootstrap.NextRunAt
	if got := byKey["runtime:101:session_restore"].NextRunAt; !got.Equal(first.Add(time.Hour)) {
		t.Fatalf("session_restore NextRunAt = %v, want first+1h (%v)", got, first.Add(time.Hour))
	}
	if got := byKey["runtime:101:aps_heartbeat"].NextRunAt; !got.Equal(first.Add(time.Second)) {
		t.Fatalf("aps_heartbeat NextRunAt = %v, want first+1s (%v)", got, first.Add(time.Second))
	}
	if got := byKey["runtime:101:device_registration"].NextRunAt; !got.Equal(first.Add(30*time.Second + 2*5*time.Second)) {
		t.Fatalf("device_registration NextRunAt = %v, want first+40s (%v)", got, first.Add(40*time.Second))
	}
	if got := byKey["runtime:101:aps_certificate_rotation"].NextRunAt; !got.Equal(first.Add(30*time.Second + 4*5*time.Second)) {
		t.Fatalf("aps_certificate_rotation NextRunAt = %v, want first+50s (%v)", got, first.Add(50*time.Second))
	}

	// Disabled authenticated APS account must seed only aps_heartbeat at first (5..90s from now).
	repo.seededJobs = nil
	base.account.Enabled = false
	acct.account.Enabled = false
	acct.seededPlanGeneration = 0
	if err := rt.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs(disabled) failed: %v", err)
	}
	if len(repo.seededJobs) != 1 || repo.seededJobs[0].JobType != RuntimeJobAPSHeartbeat {
		t.Fatalf("disabled account seeded = %+v, want only aps_heartbeat", repo.seededJobs)
	}
	delta := repo.seededJobs[0].NextRunAt.Sub(now)
	if delta < runtimeTakeoverMinDelay || delta > runtimeTakeoverMaxDelay {
		t.Fatalf("disabled aps_heartbeat delay = %v, want [%v, %v]", delta, runtimeTakeoverMinDelay, runtimeTakeoverMaxDelay)
	}
}

func TestBatch2_A2_RuntimeBudgetsReserveCommitCancelAndEgressLimit(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	b := newRuntimeBudgets()

	// Reserve 1 on g1 succeeds; second immediate reserve on g1 is blocked by per-group burst=1.
	if delay, ok := b.tryReserve(now, "g1"); !ok || delay != 0 {
		t.Fatalf("first tryReserve(g1) = (%v, %v), want (0, true)", delay, ok)
	}
	if delay, ok := b.tryReserve(now, "g1"); ok || delay <= 0 {
		t.Fatalf("second tryReserve(g1) = (%v, %v), want (>0, false)", delay, ok)
	}
	// Cancel returns reservation immediately.
	b.cancelReserve("g1")
	if delay, ok := b.tryReserve(now, "g1"); !ok || delay != 0 {
		t.Fatalf("tryReserve(g1) after cancel = (%v, %v), want (0, true)", delay, ok)
	}

	// Reserve remaining 3 global tokens on distinct groups (global burst=4).
	for _, g := range []string{"g2", "g3", "g4"} {
		if delay, ok := b.tryReserve(now, g); !ok || delay != 0 {
			t.Fatalf("tryReserve(%s) = (%v, %v), want (0, true)", g, delay, ok)
		}
	}
	// 5th distinct group hits global budget exhaustion.
	if delay, ok := b.tryReserve(now, "g5"); ok || delay <= 0 {
		t.Fatalf("tryReserve(g5) at global limit = (%v, %v), want (>0, false)", delay, ok)
	}

	// Commit g1 converts reservation into token consumption; take on g1 is still throttled until refill.
	b.commitReserve(now, "g1")
	if delay := b.take(now, "g1"); delay <= 0 {
		t.Fatalf("take(g1) right after commitReserve should be delayed, got %v", delay)
	}
	b.cancelReserve("g2")
	b.cancelReserve("g3")
	b.cancelReserve("g4")

	// Egress limit branch: fill 1024 active buckets, new group is rejected with 1s delay until idle TTL expires.
	b2 := newRuntimeBudgets()
	for i := 0; i < runtimeEgressLimit; i++ {
		b2.egress[uuid.NewString()] = &runtimeBucket{tokens: 1, last: now, rate: runtimeEgressRate, burst: 1}
	}
	if delay, ok := b2.tryReserve(now, "overflow-group"); ok || delay != time.Second {
		t.Fatalf("tryReserve at runtimeEgressLimit = (%v, %v), want (1s, false)", delay, ok)
	}
	// After idle TTL, idle buckets are evicted and new group succeeds.
	if delay, ok := b2.tryReserve(now.Add(runtimeEgressIdleTTL+time.Second), "overflow-group"); !ok || delay != 0 {
		t.Fatalf("tryReserve after idle eviction = (%v, %v), want (0, true)", delay, ok)
	}
}

func TestRemediationBatch2_A2_DispatchJobsPrecheckNoClaimAndEarlyExitRelease(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	lease := store.AccountRuntimeLease{AccountID: 201, OwnerID: "node-a2", OwnerEpoch: 3, LeaseUntil: now.Add(time.Hour)}
	base := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 201, Email: "a2@icloud.com", Enabled: true},
		native:          domain.NativeSession{AccountID: 201, Status: "authenticated", SessionCiphertext: "cipher"},
		aps:             store.AppleAPSDevice{AccountID: 201, Enabled: true, CertNotAfter: now.Add(24 * time.Hour)},
	}
	repo := &batch2RuntimeTestRepo{
		stubRuntimeGovRepo: base,
		dueIDs:             []int64{201},
		leaseByAccount:     map[int64]store.AccountRuntimeLease{201: lease},
	}
	svc := &Service{
		repo:       repo,
		now:        func() time.Time { return now },
		apsWorkers: make(map[int64]*apsWorker),
	}
	budgets := newRuntimeBudgets()
	rt := &runtimeState{
		service:   svc,
		repo:      repo,
		scheduler: repo,
		ownerID:   "node-a2",
		ctx:       context.Background(),
		now:       func() time.Time { return now },
		budgets:   budgets,
		accounts:  make(map[int64]*runtimeAccount),
		slots:     make(chan struct{}, 2),
		jobWake:   make(chan struct{}, 1),
	}
	acct := &runtimeAccount{
		account: base.account,
		lease:   lease,
		group:   "egress-a2",
		ctx:     context.Background(),
		cancel:  func() {},
		stopAt:  now.Add(time.Hour),
		op:      make(chan struct{}, 1),
	}
	acct.op <- struct{}{}
	rt.accounts[201] = acct

	// Exhaust egress-a2 before dispatchJobs -> must not call ClaimAccountJob and must return minBudgetDelay > 0.
	if delay := budgets.take(now, "egress-a2"); delay != 0 {
		t.Fatalf("seed take failed: %v", delay)
	}
	launched, minDelay := rt.dispatchJobs()
	if launched != 0 || minDelay <= 0 {
		t.Fatalf("dispatchJobs when budget exhausted = (%d, %v), want (0, >0)", launched, minDelay)
	}
	if repo.claimCalls.Load() != 0 {
		t.Fatalf("ClaimAccountJob must not be called when budget reservation fails, got %d calls", repo.claimCalls.Load())
	}

	now = now.Add(9 * time.Second)
	if launched, delay := rt.dispatchJobs(); launched != 0 || delay <= 0 || repo.claimCalls.Load() != 0 {
		t.Fatalf("egress budget refilled before 10s: launched=%d delay=%v claims=%d", launched, delay, repo.claimCalls.Load())
	}
	// At 10s the reservation succeeds; PanicStop must release it and signal jobWake.
	now = now.Add(time.Second)
	base.policy = domain.AntiBanPolicy{PanicStop: true}
	base.hasPolicy = true
	repo.claimJob = store.AccountJob{
		AccountID:   201,
		JobType:     RuntimeJobDeviceRegistration,
		OwnerEpoch:  3,
		LockOwner:   "node-a2",
		LockUntil:   now.Add(3 * time.Minute),
		MaxAttempts: 8,
	}
	launched, minDelay = rt.dispatchJobs()
	if launched != 1 || minDelay != 0 {
		t.Fatalf("dispatchJobs under available budget = (%d, %v), want (1, 0)", launched, minDelay)
	}
	rt.jobWG.Wait()
	budgets.mu.Lock()
	pg := budgets.pendingGlobal
	pgGroup := budgets.pendingGroup["egress-a2"]
	tokens := budgets.egress["egress-a2"].tokens
	budgets.mu.Unlock()
	if pg != 0 || pgGroup != 0 {
		t.Fatalf("early-exit worker leaked pending reservation: global=%d group=%d", pg, pgGroup)
	}
	if tokens < 1 {
		t.Fatalf("early-exit worker must cancel (not commit) budget reservation, tokens=%v", tokens)
	}
	select {
	case <-rt.jobWake:
	default:
		t.Fatal("expected wakeJobs signal after early-exit release")
	}

	// Exempt RuntimeJobAPSHeartbeat must release reservation (not consume token) when worker is already live.
	base.policy = domain.DefaultAntiBanPolicy()
	svc.antiBan.mu.Lock()
	svc.antiBan.policyCached = false
	svc.antiBan.mu.Unlock()
	svc.apsWorkers[201] = &apsWorker{account: base.account, ctx: context.Background()}
	repo.claimJob = store.AccountJob{
		AccountID:   201,
		JobType:     RuntimeJobAPSHeartbeat,
		OwnerEpoch:  3,
		LockOwner:   "node-a2",
		LockUntil:   now.Add(3 * time.Minute),
		MaxAttempts: 8,
	}
	launched, _ = rt.dispatchJobs()
	if launched != 1 {
		t.Fatalf("expected heartbeat job launched, got %d", launched)
	}
	rt.jobWG.Wait()
	budgets.mu.Lock()
	pg = budgets.pendingGlobal
	tokens = budgets.egress["egress-a2"].tokens
	budgets.mu.Unlock()
	if pg != 0 || tokens < 1 {
		t.Fatalf("aps_heartbeat must release reservation without consuming token: pending=%d tokens=%v", pg, tokens)
	}
}

func TestBatch2_A3_SeedAPSConnectionJobsRevalidatesEnabled(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	base := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 301, Email: "a3@icloud.com", Enabled: false},
	}
	repo := &batch2RuntimeTestRepo{stubRuntimeGovRepo: base}
	svc := &Service{
		repo:    repo,
		now:     func() time.Time { return now },
		sidecar: applenative.NewDeviceSidecarClient("http://127.0.0.1:1", "", nil, time.Second),
	}
	rt := &runtimeState{
		service:  svc,
		repo:     repo,
		ownerID:  "node-a3",
		now:      func() time.Time { return now },
		accounts: make(map[int64]*runtimeAccount),
	}
	// Stale in-memory account shows Enabled=true, but DB GetAccount reports Enabled=false.
	rt.accounts[301] = &runtimeAccount{
		account: domain.Account{ID: 301, Enabled: true},
		lease:   store.AccountRuntimeLease{AccountID: 301, OwnerEpoch: 4},
		group:   "grp-a3",
		ctx:     context.Background(),
	}
	svc.runtime = rt

	if err := svc.seedAPSConnectionJobs(context.Background(), 301); err != nil {
		t.Fatalf("seedAPSConnectionJobs(disabled) failed: %v", err)
	}
	if len(repo.seededJobs) != 1 || repo.seededJobs[0].JobType != RuntimeJobAPSHeartbeat {
		t.Fatalf("disabled account must only seed aps_heartbeat, got %+v", repo.seededJobs)
	}

	// Enabled account seeds all 3 APS connection maintenance jobs.
	repo.seededJobs = nil
	base.account.Enabled = true
	if err := svc.seedAPSConnectionJobs(context.Background(), 301); err != nil {
		t.Fatalf("seedAPSConnectionJobs(enabled) failed: %v", err)
	}
	var kinds []string
	for _, j := range repo.seededJobs {
		kinds = append(kinds, j.JobType)
	}
	slices.Sort(kinds)
	want := []string{RuntimeJobAPSCertificate, RuntimeJobAPSHeartbeat, RuntimeJobDeviceRegistration}
	if !slices.Equal(kinds, want) {
		t.Fatalf("enabled account seeded kinds = %v, want %v", kinds, want)
	}
}

func TestBatch2_B1_JobContextAndExpiredSidecarAPSRecoverable(t *testing.T) {
	now := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	base := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 401, Email: "b1@icloud.com", Enabled: true},
		native:          domain.NativeSession{AccountID: 401, Status: "expired", SessionCiphertext: ""},
		aps:             store.AppleAPSDevice{AccountID: 401, Enabled: true, DeviceRegistered: true, CertNotAfter: now.Add(-time.Hour)},
	}
	repo := &batch2RuntimeTestRepo{
		stubRuntimeGovRepo: base,
		nativeDevice:       domain.NativeDevice{AccountID: 401, Provider: "sidecar_adi", Provisioned: true},
	}
	svc := &Service{
		repo:    repo,
		now:     func() time.Time { return now },
		sidecar: applenative.NewDeviceSidecarClient("http://127.0.0.1:1", "", nil, time.Second),
	}
	rt := &runtimeState{
		service:        svc,
		repo:           repo,
		ownerID:        "node-b1",
		planGeneration: 1,
		now:            func() time.Time { return now },
		accounts:       make(map[int64]*runtimeAccount),
		jobWake:        make(chan struct{}, 1),
	}
	acct := &runtimeAccount{
		account:  base.account,
		lease:    store.AccountRuntimeLease{AccountID: 401, OwnerEpoch: 1},
		group:    "grp-b1",
		ctx:      context.Background(),
		stopAt:   now.Add(time.Hour),
		op:       make(chan struct{}, 1),
		restored: true,
	}

	// jobContext gives RuntimeJobAPSCertificate 2m timeout (bounded by LockUntil - runtimeStoreTimeout).
	ctx2m, cancel2m := rt.jobContext(acct, store.AccountJob{
		JobType:   RuntimeJobAPSCertificate,
		LockUntil: now.Add(5 * time.Minute),
	})
	defer cancel2m()
	deadline, ok := ctx2m.Deadline()
	if !ok || !deadline.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("RuntimeJobAPSCertificate deadline = %v (ok=%v), want %v", deadline, ok, now.Add(2*time.Minute))
	}

	// Enabled account with expired sidecar_adi APS keeps lease and seeds RuntimeJobAPSCertificate (not heartbeat/registration).
	ok, err := rt.renewableAccount(context.Background(), 401)
	if err != nil || !ok {
		t.Fatalf("expired sidecar_adi APS should remain renewable, got (%v, %v)", ok, err)
	}
	if err := rt.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs failed: %v", err)
	}
	hasCert, hasHB, hasReg := false, false, false
	for _, j := range repo.seededJobs {
		switch j.JobType {
		case RuntimeJobAPSCertificate:
			hasCert = true
		case RuntimeJobAPSHeartbeat:
			hasHB = true
		case RuntimeJobDeviceRegistration:
			hasReg = true
		}
	}
	if !hasCert || hasHB || hasReg {
		t.Fatalf("expired sidecar_adi seed flags: cert=%v hb=%v reg=%v, want true/false/false", hasCert, hasHB, hasReg)
	}

	// Non-sidecar provider with expired APS must NOT be renewable.
	repo.nativeDevice.Provider = "legacy_import"
	if ok, err := rt.renewableAccount(context.Background(), 401); err != nil || ok {
		t.Fatalf("non-sidecar expired APS must not be renewable, got (%v, %v)", ok, err)
	}

	// Missing sidecar configuration must mark expired sidecar_adi non-recoverable AND fail rotation explicitly.
	repo.nativeDevice.Provider = "sidecar_adi"
	svc.sidecar = nil
	if ok, err := rt.apsCertRotationRecoverable(context.Background(), 401); err != nil || ok {
		t.Fatalf("missing sidecar must not be recoverable, got (%v, %v)", ok, err)
	}
	if ok, err := rt.renewableAccount(context.Background(), 401); err != nil || ok {
		t.Fatalf("missing sidecar expired APS must not be renewable, got (%v, %v)", ok, err)
	}
	svc.coordinator = newChallengeCoordinator()
	if err := svc.rotateAPSCertificate(context.Background(), 401, 1); !errors.Is(err, applenative.ErrSidecarNotConfigured) {
		t.Fatalf("missing sidecar expired rotation must return ErrSidecarNotConfigured, got %v", err)
	}
}

func makeBatch2CertPEM(t *testing.T, notBefore, notAfter time.Time) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "APS-Test"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	keyDER := x509.MarshalPKCS1PrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: keyDER})
	return string(certPEM), string(keyPEM)
}

func TestBatch2_B1_RotateAPSCertificateForceRenewSemantics(t *testing.T) {
	now := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	setup := func(t *testing.T, handler http.HandlerFunc) (*Service, *batch2RuntimeTestRepo, *runtimeAccount) {
		t.Helper()
		cipher := newW1CTestCipher(t)
		acc := domain.Account{ID: 402, Email: "b1-rot@icloud.com", AppleLoginID: "b1-rot@icloud.com", Enabled: true}
		rawID := bytes.Repeat([]byte{0x42}, 16)
		identity := domain.NativeDeviceSecrets{
			IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
			SerialNumber:  "C02B1ROTATE1",
		}
		devCT, err := cipher.EncryptNativeDevice(402, identity, acc.AppleLoginID)
		if err != nil {
			t.Fatalf("EncryptNativeDevice: %v", err)
		}
		oldCertPEM, oldKeyPEM := makeBatch2CertPEM(t, now.Add(-10*24*time.Hour), now.Add(24*time.Hour))
		apsCT, err := cipher.EncryptAppleAPS(402, secure.AppleAPSSecrets{
			CertificatePEM: oldCertPEM,
			PrivateKeyPEM:  oldKeyPEM,
			PushTokenHex:   strings.Repeat("ab", 32),
			MACAddress:     []byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55},
		})
		if err != nil {
			t.Fatalf("EncryptAppleAPS: %v", err)
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)

		lease := store.AccountRuntimeLease{AccountID: 402, OwnerID: "owner-b1", OwnerEpoch: 7, LeaseUntil: now.Add(30 * time.Minute)}
		base := &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         acc,
			nativeErr:       store.ErrNotFound,
			aps: store.AppleAPSDevice{
				AccountID:    402,
				Enabled:      true,
				Ciphertext:   apsCT,
				CertNotAfter: now.Add(24 * time.Hour),
			},
		}
		repo := &batch2RuntimeTestRepo{
			stubRuntimeGovRepo: base,
			nativeDevice: domain.NativeDevice{
				AccountID:        402,
				Provider:         "sidecar_adi",
				DeviceIDHash:     "hash-402",
				DeviceCiphertext: devCT,
			},
			leaseByAccount: map[int64]store.AccountRuntimeLease{402: lease},
			activeGeneration: store.DeviceGeneration{
				AccountID:    402,
				GenerationNo: 1,
				Status:       "active",
				Provider:     "sidecar_adi",
				DeviceIDHash: "hash-402",
			},
			candidateGenNo: 1,
		}
		svc := &Service{
			repo:        repo,
			cipher:      cipher,
			now:         func() time.Time { return now },
			sidecar:     applenative.NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second),
			apsWorkers:  make(map[int64]*apsWorker),
			coordinator: newChallengeCoordinator(),
		}
		acct := &runtimeAccount{
			account:              acc,
			lease:                lease,
			stopAt:               now.Add(20 * time.Minute),
			ctx:                  context.Background(),
			op:                   make(chan struct{}, 1),
			seededPlanGeneration: 1,
		}
		acct.op <- struct{}{}
		svc.runtime = &runtimeState{
			service:  svc,
			repo:     repo,
			ownerID:  "owner-b1",
			ctx:      context.Background(),
			now:      func() time.Time { return now },
			accounts: map[int64]*runtimeAccount{402: acct},
			jobWake:  make(chan struct{}, 1),
		}
		return svc, repo, acct
	}

	t.Run("sidecar_profile_unchanged_does_not_mark_recovery_required", func(t *testing.T) {
		var sawForceRenew atomic.Bool
		svc, repo, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/provision-aps") {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if v, ok := body["force_renew"].(bool); ok && v {
					sawForceRenew.Store(true)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"upstream failed before publish","profile_mutated":false}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})
		err := svc.rotateAPSCertificate(context.Background(), 402, 7)
		if !errors.Is(err, applenative.ErrSidecarProfileUnchanged) {
			t.Fatalf("expected ErrSidecarProfileUnchanged, got %v", err)
		}
		if !sawForceRenew.Load() {
			t.Fatal("expected ProvisionAPSForceRenew to send force_renew=true")
		}
		if errors.Is(err, ErrAPSCertificateRecoveryRequired) || repo.recoveryMarks.Load() != 0 {
			t.Fatalf("unchanged sidecar failure must not mark recovery_required: err=%v marks=%d", err, repo.recoveryMarks.Load())
		}
	})

	t.Run("non_extended_certificate_is_rejected", func(t *testing.T) {
		shortCertPEM, shortKeyPEM := makeBatch2CertPEM(t, now.Add(-time.Hour), now.Add(48*time.Hour))
		svc, repo, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/provision-aps") {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"certificate_pem": shortCertPEM,
					"private_key_pem": shortKeyPEM,
					"push_token_hex":  strings.Repeat("cd", 32),
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})
		err := svc.rotateAPSCertificate(context.Background(), 402, 7)
		if !errors.Is(err, applenative.ErrAPSCredential) {
			t.Fatalf("expected ErrAPSCredential for <=7d cert, got %v", err)
		}
		if repo.recoveryMarks.Load() != 1 {
			t.Fatalf("mutated sidecar followed by invalid cert must mark recovery_required once, got %d", repo.recoveryMarks.Load())
		}
	})

	t.Run("commit_immediately_notifies_runtime_plan_changed", func(t *testing.T) {
		freshCertPEM, freshKeyPEM := makeBatch2CertPEM(t, now.Add(-time.Hour), now.Add(90*24*time.Hour))
		svc, repo, acct := setup(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/provision-aps"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"certificate_pem": freshCertPEM,
					"private_key_pem": freshKeyPEM,
					"push_token_hex":  strings.Repeat("ef", 32),
				})
			case strings.HasSuffix(r.URL.Path, "/snapshot"):
				snapBytes := []byte("snap-archive-bytes")
				sum := sha256.Sum256(snapBytes)
				_ = json.NewEncoder(w).Encode(applenative.SidecarSnapshot{
					ProfileKey:    applenative.DeriveDeviceProfileKey(bytes.Repeat([]byte{0x42}, 16)),
					ArchiveTGZB64: base64.StdEncoding.EncodeToString(snapBytes),
					SHA256:        hex.EncodeToString(sum[:]),
					FileCount:     1,
					SizeBytes:     len(snapBytes),
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		// Stop right after commit by invalidating lease epoch on RegisterTrustedDevice check,
		// while verifying notifyRuntimePlanChanged already ran right after commit.
		repo.apsCertCommitHook = func() {
			repo.leaseByAccount[402] = store.AccountRuntimeLease{
				AccountID: 402, OwnerID: "owner-b1", OwnerEpoch: 8, LeaseUntil: now.Add(30 * time.Minute),
			}
		}
		err := svc.rotateAPSCertificate(context.Background(), 402, 7)
		if !errors.Is(err, ErrRuntimeNotOwner) {
			t.Fatalf("expected ErrRuntimeNotOwner after simulated post-commit epoch advance, got %v", err)
		}
		if !acct.planDirty || acct.seededPlanGeneration != 0 {
			t.Fatalf("expected notifyRuntimePlanChanged immediately after CommitAPSCertificateRotation, got planDirty=%v seededGen=%d", acct.planDirty, acct.seededPlanGeneration)
		}
	})

	t.Run("rotation_reregister_pending_retries_register_without_reminting_cert_and_device_reg_job_allows", func(t *testing.T) {
		var provisionHits atomic.Int32
		svc, repo, acct := setup(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/provision-aps") {
				provisionHits.Add(1)
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		// Simulate post-commit state: new 90d certificate persisted, DeviceRegistered=false, RotationReregisterPending=true.
		repo.aps.CertNotAfter = now.Add(90 * 24 * time.Hour)
		repo.aps.DeviceRegistered = false
		repo.aps.RotationReregisterPending = true
		repo.aps.DeviceName = "Mac-Rotated"
		acct.restored = true

		// 1) rotateAPSCertificate must enter RegisterTrustedDevice compensation (fails with ErrAuthRequired
		// because native session is absent in stub) and NEVER re-mint certificate via sidecar /provision-aps.
		err := svc.rotateAPSCertificate(context.Background(), 402, 7)
		if !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected compensation path to reach RegisterTrustedDevice (ErrAuthRequired), got %v", err)
		}
		if provisionHits.Load() != 0 || repo.recoveryMarks.Load() != 0 {
			t.Fatalf("compensation must not call /provision-aps or mark recovery_required: provisionHits=%d marks=%d",
				provisionHits.Load(), repo.recoveryMarks.Load())
		}

		// 2) RuntimeJobDeviceRegistration must NOT skip when RotationReregisterPending=true && DeviceRegistered=false.
		if err := svc.runtime.executeJob(context.Background(), acct, RuntimeJobDeviceRegistration); !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("RuntimeJobDeviceRegistration must allow RotationReregisterPending=true, got %v", err)
		}

		// 3) When recovery_required is active, compensation path must refuse with ErrAPSCertificateRecoveryRequired.
		repo.latestGeneration = store.DeviceGeneration{
			AccountID: 402, GenerationNo: 2, Status: "recovery_required", Provider: "sidecar_adi", DeviceIDHash: "hash-402",
		}
		if err := svc.rotateAPSCertificate(context.Background(), 402, 7); !errors.Is(err, ErrAPSCertificateRecoveryRequired) {
			t.Fatalf("expected ErrAPSCertificateRecoveryRequired under recovery_required generation, got %v", err)
		}
		repo.latestGeneration = store.DeviceGeneration{}

		// 4) Once RotationReregisterPending=false and DeviceRegistered=false (explicitly unregistered),
		// both rotateAPSCertificate (not due) and RuntimeJobDeviceRegistration must skip cleanly.
		repo.aps.RotationReregisterPending = false
		if err := svc.rotateAPSCertificate(context.Background(), 402, 7); err != nil {
			t.Fatalf("non-pending fresh cert must skip rotateAPSCertificate cleanly, got %v", err)
		}
		if err := svc.runtime.executeJob(context.Background(), acct, RuntimeJobDeviceRegistration); err != nil {
			t.Fatalf("unregistered non-pending device must skip RuntimeJobDeviceRegistration cleanly, got %v", err)
		}
		if provisionHits.Load() != 0 {
			t.Fatalf("unexpected /provision-aps calls: %d", provisionHits.Load())
		}
	})

	t.Run("unregistered_rotation_skips_reregister_while_registered_rotation_reregisters", func(t *testing.T) {
		freshCertPEM, freshKeyPEM := makeBatch2CertPEM(t, now.Add(-time.Hour), now.Add(90*24*time.Hour))
		newHandler := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/provision-aps"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"certificate_pem": freshCertPEM,
					"private_key_pem": freshKeyPEM,
					"push_token_hex":  strings.Repeat("ef", 32),
				})
			case strings.HasSuffix(r.URL.Path, "/snapshot"):
				snapBytes := []byte("snap-archive-bytes")
				sum := sha256.Sum256(snapBytes)
				_ = json.NewEncoder(w).Encode(applenative.SidecarSnapshot{
					ProfileKey:    applenative.DeriveDeviceProfileKey(bytes.Repeat([]byte{0x42}, 16)),
					ArchiveTGZB64: base64.StdEncoding.EncodeToString(snapBytes),
					SHA256:        hex.EncodeToString(sum[:]),
					FileCount:     1,
					SizeBytes:     len(snapBytes),
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}

		// Case 1: Explicitly unregistered (DeviceRegistered=false, RotationReregisterPending=false)
		// must NOT call registerTrustedDeviceIfIntended after CommitAPSCertificateRotation.
		svc1, repo1, _ := setup(t, newHandler)
		repo1.aps.DeviceRegistered = false
		repo1.aps.RotationReregisterPending = false
		repo1.apsCertCommitHook = func() {
			// Even if aps row were flipped true post-commit, shouldReregister captured false pre-commit.
			// Pre-populate live worker so ConnectAPS succeeds immediately without dialing Apple.
			repo1.aps.DeviceRegistered = true
			svc1.apsMu.Lock()
			svc1.apsWorkers[402] = &apsWorker{account: repo1.account, ctx: context.Background()}
			svc1.apsMu.Unlock()
		}
		if err := svc1.rotateAPSCertificate(context.Background(), 402, 7); err != nil {
			t.Fatalf("unregistered rotation must skip register and connect cleanly, got %v", err)
		}

		// Case 2: Registered device (DeviceRegistered=true) MUST invoke registerTrustedDeviceIfIntended post-commit.
		svc2, repo2, _ := setup(t, newHandler)
		repo2.aps.DeviceRegistered = true
		repo2.apsCertCommitHook = func() {
			repo2.aps.DeviceRegistered = false
			repo2.aps.RotationReregisterPending = true
		}
		if err := svc2.rotateAPSCertificate(context.Background(), 402, 7); !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("registered rotation must enter registerTrustedDeviceIfIntended (ErrAuthRequired in stub), got %v", err)
		}
	})

	t.Run("device_registration_job_guards_recovery_required_expired_cert_and_intent", func(t *testing.T) {
		svc, repo, acct := setup(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/headers") {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"headers": map[string]string{
						"X-Apple-I-MD":   "otp-402",
						"X-Apple-I-MD-M": "mid-402",
					},
				})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		acct.restored = true
		repo.aps.DeviceRegistered = true
		repo.aps.CertNotAfter = now.Add(30 * 24 * time.Hour)

		// 1) recovery_required must block RuntimeJobDeviceRegistration explicitly.
		repo.latestGeneration = store.DeviceGeneration{
			AccountID: 402, GenerationNo: 2, Status: "recovery_required", Provider: "sidecar_adi", DeviceIDHash: "hash-402",
		}
		if err := svc.runtime.executeJob(context.Background(), acct, RuntimeJobDeviceRegistration); !errors.Is(err, ErrAPSCertificateRecoveryRequired) {
			t.Fatalf("RuntimeJobDeviceRegistration under recovery_required must fail with ErrAPSCertificateRecoveryRequired, got %v", err)
		}
		repo.latestGeneration = store.DeviceGeneration{}

		// 2) Expired APS certificate must skip RuntimeJobDeviceRegistration cleanly (wait for rotation).
		repo.aps.CertNotAfter = now.Add(-time.Minute)
		if err := svc.runtime.executeJob(context.Background(), acct, RuntimeJobDeviceRegistration); err != nil {
			t.Fatalf("RuntimeJobDeviceRegistration with expired cert must skip cleanly, got %v", err)
		}

		// 3) registerTrustedDeviceIfIntended returns store.ErrNativeAccountChanged with zero upstream calls when unregistered.
		repo.aps.CertNotAfter = now.Add(30 * 24 * time.Hour)
		repo.aps.DeviceRegistered = false
		repo.aps.RotationReregisterPending = false
		if _, err := svc.registerTrustedDeviceIfIntended(context.Background(), 402, "Mac"); !errors.Is(err, store.ErrNativeAccountChanged) {
			t.Fatalf("registerTrustedDeviceIfIntended without active intent must return ErrNativeAccountChanged, got %v", err)
		}

		// 4) withDeviceOpPermit serializes unregister and background register: queued register re-reads unregistered state.
		repo.apsMu.Lock()
		repo.aps.DeviceRegistered = true
		repo.apsMu.Unlock()
		unregisterStarted := make(chan struct{})
		releaseUnregister := make(chan struct{})
		registerDone := make(chan error, 1)
		go func() {
			_ = svc.withDeviceOpPermit(context.Background(), 402, func(context.Context) error {
				close(unregisterStarted)
				<-releaseUnregister
				repo.apsMu.Lock()
				repo.aps.DeviceRegistered = false
				repo.aps.RotationReregisterPending = false
				repo.apsMu.Unlock()
				return nil
			})
		}()
		<-unregisterStarted
		go func() {
			_, err := svc.registerTrustedDeviceIfIntended(context.Background(), 402, "Mac")
			registerDone <- err
		}()
		// Ensure register is blocked on withDeviceOpPermit until unregister releases it.
		select {
		case err := <-registerDone:
			t.Fatalf("registerTrustedDeviceIfIntended bypassed withDeviceOpPermit early: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
		close(releaseUnregister)
		if err := <-registerDone; !errors.Is(err, store.ErrNativeAccountChanged) {
			t.Fatalf("queued register after unregister must return ErrNativeAccountChanged, got %v", err)
		}

		// 5) recordAPSRegistrationResult skips both memory and DB writes when APS ciphertext changed concurrently.
		worker := &apsWorker{account: repo.account, ctx: context.Background()}
		svc.apsMu.Lock()
		svc.apsWorkers[402] = worker
		svc.apsMu.Unlock()
		repo.apsMu.Lock()
		repo.aps.DeviceRegistered = true
		repo.aps.LastError = ""
		repo.apsMu.Unlock()
		svc.recordAPSRegistrationResult(context.Background(), 402, "stale-old-ciphertext", true, errors.New("stale network err"))
		if worker.keepaliveError != "" || repo.aps.LastError != "" {
			t.Fatalf("stale ciphertext error polluted newer APS device: keepalive=%q db=%q", worker.keepaliveError, repo.aps.LastError)
		}

		// 6) Bootstrap must NOT re-register a device whose RotationReregisterPending intent was cleared while waiting for permit.
		repo.nativeDevice.Provisioned = true
		repo.apsMu.Lock()
		repo.aps.DeviceRegistered = false
		repo.aps.RotationReregisterPending = true
		repo.apsMu.Unlock()
		var bootstrapHTTP atomic.Int32
		gsaClient := applenative.NewGSAClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			bootstrapHTTP.Add(1)
			return nil, errors.New("bootstrap must not call upstream after intent cleared")
		}), time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid"}, nil
		})
		t.Cleanup(gsaClient.Close)
		holdStarted := make(chan struct{})
		releaseHold := make(chan struct{})
		bootDone := make(chan bool, 1)
		go func() {
			_ = svc.withDeviceOpPermit(context.Background(), 402, func(context.Context) error {
				close(holdStarted)
				<-releaseHold
				repo.apsMu.Lock()
				repo.aps.DeviceRegistered = false
				repo.aps.RotationReregisterPending = false
				repo.apsMu.Unlock()
				return nil
			})
		}()
		<-holdStarted
		go func() {
			st := &applenative.GSALogin{ADSID: "adsid-402", Tokens: map[string]string{applenative.TokenHeartbeat: "hb-402"}}
			bootDone <- svc.ensureBootstrapAPSDeviceRegisteredAndConnected(context.Background(), 1, repo.account, st, gsaClient)
		}()
		select {
		case ok := <-bootDone:
			t.Fatalf("bootstrap bypassed withDeviceOpPermit early: %v", ok)
		case <-time.After(25 * time.Millisecond):
		}
		close(releaseHold)
		if ok := <-bootDone; ok {
			t.Fatal("bootstrap must abort when RotationReregisterPending was revoked while waiting for permit")
		}
		if bootstrapHTTP.Load() != 0 {
			t.Fatalf("bootstrap must make 0 upstream calls after intent revocation, got %d", bootstrapHTTP.Load())
		}

		// 7) apsDeviceKeepalive must NOT overwrite worker.keepaliveError outside recordAPSRegistrationResult.
		repo.apsMu.Lock()
		repo.aps.DeviceRegistered = true
		repo.aps.LastError = ""
		repo.apsMu.Unlock()
		worker.keepaliveError = ""
		kaStarted := make(chan struct{})
		releaseKA := make(chan struct{})
		kaDone := make(chan struct{})
		go func() {
			_ = svc.withDeviceOpPermit(context.Background(), 402, func(context.Context) error {
				close(kaStarted)
				<-releaseKA
				repo.apsMu.Lock()
				repo.aps.DeviceRegistered = false
				repo.aps.RotationReregisterPending = false
				repo.apsMu.Unlock()
				return nil
			})
		}()
		<-kaStarted
		go func() {
			svc.apsDeviceKeepalive(worker)
			close(kaDone)
		}()
		time.Sleep(25 * time.Millisecond)
		close(releaseKA)
		<-kaDone
		if worker.keepaliveError != "" {
			t.Fatalf("apsDeviceKeepalive must not overwrite keepaliveError after unregistered/CAS skip, got %q", worker.keepaliveError)
		}

		// 8) removeTrustedDevicesOnce clears current device registration inside the RemoveAccountDevice
		// success callback using non-canceled ctx, even when token refresh succeeds and subsequent
		// persistDeviceTokenUpdate fails because the client canceled ctx mid-request.
		ciph := svc.cipher
		sessSecrets := domain.NativeSessionSecrets{
			AppleID:             repo.account.AppleLoginID,
			ADSID:               "adsid-402",
			DSID:                "1000402",
			MMEAuthToken:        "mme-402",
			DeviceIdentityToken: "idms-stale",
			GSTokens:            map[string]string{applenative.TokenAppleIDAuth: "idms-fresh"},
		}
		sessBox, err := ciph.EncryptNativeSession(402, sessSecrets, repo.account.AppleLoginID)
		if err != nil {
			t.Fatalf("EncryptNativeSession: %v", err)
		}
		repo.nativeErr = nil
		repo.native = domain.NativeSession{
			AccountID:         402,
			AccountEmail:      repo.account.Email,
			AppleID:           repo.account.AppleLoginID,
			Status:            "authenticated",
			SessionCiphertext: sessBox,
		}
		repo.apsMu.Lock()
		repo.aps.DeviceRegistered = true
		repo.aps.RotationReregisterPending = false
		repo.apsMu.Unlock()
		worker.keepaliveError = "stale error"
		removeCtx, cancelRemove := context.WithCancel(context.Background())
		defer cancelRemove()
		var delAttempts atomic.Int32
		mockRT := w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "devices"):
				body := `{"manageDevices":{"devices":[{"id":"dev-cur","name":"MacBook Pro","serialNumber":"C02B1ROTATE1","currentDevice":true},{"id":"dev-other","name":"iPhone","serialNumber":"C02OTHER","currentDevice":false}]}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "dev-cur"):
				// 1st attempt returns 401 forcing fallback/refresh to renewed token;
				// 2nd attempt succeeds while canceling client ctx so persistDeviceTokenUpdate fails!
				if delAttempts.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{}`)),
						Request:    r,
					}, nil
				}
				cancelRemove()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Request:    r,
				}, nil
			default:
				return nil, r.Context().Err()
			}
		})
		cacheKey, routeKey, keyErr := familyTransportCacheKey(repo.account, netproxy.Config{}, false)
		if keyErr != nil {
			t.Fatalf("familyTransportCacheKey: %v", keyErr)
		}
		h1Key, h1RouteKey, keyErr := familyTransportCacheKey(repo.account, netproxy.Config{}, true)
		if keyErr != nil {
			t.Fatalf("familyTransportCacheKey(h1): %v", keyErr)
		}
		mockTr := &http.Transport{}
		mockH1Tr := &http.Transport{}
		svc.familyTransportMu.Lock()
		svc.familyTransports = make(map[string]*list.Element)
		svc.familyTransportOrder = list.New()
		svc.familyTransportSet = map[*http.Transport]bool{mockTr: false, mockH1Tr: true}
		svc.familyAppleRTs = map[*http.Transport]http.RoundTripper{mockTr: mockRT, mockH1Tr: mockRT}
		svc.familyTransports[cacheKey] = svc.familyTransportOrder.PushFront(pooledFamilyTransport{
			key: cacheKey, accountID: repo.account.ID, routeKey: routeKey, http1Only: false, transport: mockTr,
		})
		svc.familyTransports[h1Key] = svc.familyTransportOrder.PushFront(pooledFamilyTransport{
			key: h1Key, accountID: repo.account.ID, routeKey: h1RouteKey, http1Only: true, transport: mockH1Tr,
		})
		svc.familyTransportMu.Unlock()
		_, _ = svc.removeTrustedDevicesOnce(removeCtx, 402, []string{"dev-cur", "dev-other"}, true)
		if repo.clearAPSCalls.Load() != 1 || repo.clearAPSCtxErr != nil || repo.aps.DeviceRegistered || worker.keepaliveError != "" {
			t.Fatalf("current device removal must immediately persist ClearAppleAPSRegistration with uncanceled ctx: calls=%d ctxErr=%v registered=%v keepaliveErr=%q",
				repo.clearAPSCalls.Load(), repo.clearAPSCtxErr, repo.aps.DeviceRegistered, worker.keepaliveError)
		}
	})
}

func sealBatch2AppTokenReply(t *testing.T, key []byte, service, token string) []byte {
	t.Helper()
	inner, err := plist.Marshal(map[string]any{
		"t": map[string]any{
			service: map[string]any{"token": token},
		},
	}, plist.XMLFormat)
	if err != nil {
		t.Fatalf("plist.Marshal inner: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		t.Fatalf("cipher.NewGCMWithNonceSize: %v", err)
	}
	nonce := bytes.Repeat([]byte{0x07}, 16)
	aad := []byte("XYZ")
	ct := gcm.Seal(nil, nonce, inner, aad)
	et := append(append(aad, nonce...), ct...)
	outer, err := plist.Marshal(map[string]any{
		"Response": map[string]any{
			"Status": map[string]any{"ec": int64(0)},
			"et":     et,
		},
	}, plist.XMLFormat)
	if err != nil {
		t.Fatalf("plist.Marshal outer: %v", err)
	}
	return outer
}

func TestBatch2_B6_HasRefreshableHeartbeatAndPersistBeforeSend(t *testing.T) {
	if hasRefreshableHeartbeat(domain.NativeSessionSecrets{}) {
		t.Fatal("empty secrets must not have refreshable heartbeat")
	}
	if !hasRefreshableHeartbeat(domain.NativeSessionSecrets{GSTokens: map[string]string{applenative.TokenHeartbeat: "hb-1"}}) {
		t.Fatal("explicit TokenHeartbeat must be refreshable")
	}
	sessionKey := bytes.Repeat([]byte{0x33}, 32)
	validAppSess := &domain.NativeGSAAppSession{
		IdentityToken: "idms-master",
		SessionKey:    sessionKey,
		Ticket:        []byte("ticket-bytes"),
	}
	if !hasRefreshableHeartbeat(domain.NativeSessionSecrets{GSAAppSession: validAppSess}) {
		t.Fatal("valid GSAAppSession without TokenHeartbeat must be refreshable")
	}

	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	newConnEnv := func(t *testing.T, rt http.RoundTripper, initialHB string) (*Service, *batch2RuntimeTestRepo, *familyConnection, *applenative.GSAClient) {
		t.Helper()
		ciph := newW1CTestCipher(t)
		acc := domain.Account{ID: 601, Email: "b6@icloud.com", AppleLoginID: "b6@icloud.com", Enabled: true}
		secrets := domain.NativeSessionSecrets{
			AppleID:      acc.AppleLoginID,
			ADSID:        "001122-adsid",
			DSID:         "1000601",
			MMEAuthToken: "mme-tok-601",
			GSTokens: map[string]string{
				applenative.TokenHeartbeat: initialHB,
			},
			GSAAppSession: &domain.NativeGSAAppSession{
				IdentityToken: "idms-master",
				SessionKey:    bytes.Clone(sessionKey),
				Ticket:        []byte("ticket-bytes"),
			},
			GSACookies: []domain.NativeCookie{{URL: "https://gsas.apple.com/", Name: "dslang", Value: "US-EN"}},
		}
		box, err := ciph.EncryptNativeSession(acc.ID, secrets, acc.AppleLoginID)
		if err != nil {
			t.Fatalf("EncryptNativeSession: %v", err)
		}
		row := domain.NativeSession{
			AccountID:         acc.ID,
			AccountEmail:      acc.Email,
			AppleID:           acc.AppleLoginID,
			Status:            "authenticated",
			SessionCiphertext: box,
		}
		base := &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         acc,
			native:          row,
		}
		repo := &batch2RuntimeTestRepo{stubRuntimeGovRepo: base}
		svc := &Service{
			repo:   repo,
			cipher: ciph,
			now:    func() time.Time { return now },
			cfg:    config.Config{NativeTimeout: 5 * time.Second},
		}
		conn := &familyConnection{
			account: acc,
			session: row,
			secrets: secrets,
			creds: applenative.FamilyCredentials{
				AnisetteHeaders: map[string]string{
					"X-Apple-I-MD":    "otp",
					"X-Apple-I-MD-M":  "mid",
					"X-Mme-Device-Id": "DEV-601",
				},
				APSToken: bytes.Repeat([]byte{0x99}, 32),
			},
		}
		client := applenative.NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
			return conn.creds.AnisetteHeaders, nil
		})
		t.Cleanup(client.Close)
		return svc, repo, conn, client
	}

	t.Run("persists_before_beforeRetry_and_send_renewed", func(t *testing.T) {
		replyBytes := sealBatch2AppTokenReply(t, sessionKey, applenative.TokenHeartbeat, "hb-fresh-2")
		rt := w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/x-xml-plist"}},
				Body:       io.NopCloser(bytes.NewReader(replyBytes)),
				Request:    r,
			}, nil
		})
		svc, repo, conn, client := newConnEnv(t, rt, "hb-stale-1")
		var trace []string
		err := svc.withHeartbeatTokenUnlocked(
			context.Background(),
			conn,
			client,
			func() error {
				trace = append(trace, "beforeRetry")
				if repo.saveSessionCalls.Load() != 1 {
					return errors.New("expected CAS persistence before beforeRetry")
				}
				if conn.secrets.GSTokens[applenative.TokenHeartbeat] != "hb-fresh-2" {
					return errors.New("conn.secrets not updated after CAS persistence")
				}
				return nil
			},
			func(err error) bool { return errors.Is(err, applenative.ErrNativeSessionExpired) },
			func(token string) error {
				trace = append(trace, "send:"+token)
				if token == "hb-stale-1" {
					return applenative.ErrNativeSessionExpired
				}
				if repo.saveSessionCalls.Load() != 1 {
					return errors.New("must persist before sending renewed token")
				}
				return nil
			},
		)
		if err != nil {
			t.Fatalf("withHeartbeatTokenUnlocked failed: %v", err)
		}
		wantTrace := []string{"send:hb-stale-1", "beforeRetry", "send:hb-fresh-2"}
		if !slices.Equal(trace, wantTrace) {
			t.Fatalf("execution order = %v, want %v", trace, wantTrace)
		}
		if repo.saveSessionCalls.Load() != 1 {
			t.Fatalf("expected 1 CAS save call, got %d", repo.saveSessionCalls.Load())
		}
	})

	t.Run("persist_failure_aborts_before_sending_renewed", func(t *testing.T) {
		replyBytes := sealBatch2AppTokenReply(t, sessionKey, applenative.TokenHeartbeat, "hb-fresh-3")
		rt := w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/x-xml-plist"}},
				Body:       io.NopCloser(bytes.NewReader(replyBytes)),
				Request:    r,
			}, nil
		})
		svc, repo, conn, client := newConnEnv(t, rt, "hb-stale-1")
		persistErr := errors.New("db write unavailable")
		repo.saveSessionErr = persistErr
		var sent []string
		err := svc.withHeartbeatTokenUnlocked(
			context.Background(),
			conn,
			client,
			func() error { t.Fatal("beforeRetry must not run when persist fails"); return nil },
			func(err error) bool { return errors.Is(err, applenative.ErrNativeSessionExpired) },
			func(token string) error {
				sent = append(sent, token)
				return applenative.ErrNativeSessionExpired
			},
		)
		if !errors.Is(err, persistErr) {
			t.Fatalf("expected persist error, got %v", err)
		}
		if !slices.Equal(sent, []string{"hb-stale-1"}) {
			t.Fatalf("must never send renewed token when persist fails, sent=%v", sent)
		}
	})

	t.Run("circle_delivery_unknown_never_retries_and_preserves_error", func(t *testing.T) {
		var refreshHits atomic.Int32
		rt := w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			refreshHits.Add(1)
			return nil, errors.New("must not refresh")
		})
		svc, _, conn, client := newConnEnv(t, rt, "hb-1")
		unknownErr := &applenative.CircleStepError{
			HTTPStatus:      http.StatusInternalServerError,
			DeliveryUnknown: true,
			Err:             applenative.ErrNativeSessionExpired,
		}
		sendCalls := 0
		err := svc.withHeartbeatTokenUnlocked(
			context.Background(),
			conn,
			client,
			nil,
			shouldRefreshCircleHeartbeat,
			func(string) error {
				sendCalls++
				return unknownErr
			},
		)
		if err != unknownErr {
			t.Fatalf("expected exact original *CircleStepError, got %v", err)
		}
		if sendCalls != 1 || refreshHits.Load() != 0 {
			t.Fatalf("DeliveryUnknown must forbid retry/refresh: sendCalls=%d refreshHits=%d", sendCalls, refreshHits.Load())
		}
	})

	t.Run("refresh_failure_preserves_first_circle_step_error", func(t *testing.T) {
		rt := w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		})
		svc, _, conn, client := newConnEnv(t, rt, "hb-1")
		firstErr := &applenative.CircleStepError{
			HTTPStatus:      http.StatusUnauthorized,
			DeliveryUnknown: false,
			Err:             applenative.ErrNativeSessionExpired,
		}
		err := svc.withHeartbeatTokenUnlocked(
			context.Background(),
			conn,
			client,
			nil,
			shouldRefreshCircleHeartbeat,
			func(string) error { return firstErr },
		)
		var stepErr *applenative.CircleStepError
		if !errors.As(err, &stepErr) || stepErr != firstErr {
			t.Fatalf("expected original *CircleStepError preserved on refresh failure, got %v", err)
		}
	})
}

func TestBatch2_B9_SaveStoreIdentityPersistsFrameworkState(t *testing.T) {
	svc, repo, acc, _ := setupW2AStoreService(t, nil)
	wantState := &applenative.StoreFrameworkState{
		GUID:                "001122334455",
		BagAuthEndpoint:     "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
		SetupURL:            "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/sapSetup",
		CertificateURL:      "https://init.itunes.apple.com/WebObjects/MZInit.woa/wa/signSapSetupCert",
		SAPVersion:          200,
		RedeemLandingPage:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemLandingPage",
		LastAuthHost:        "buy.itunes.apple.com",
		ConfiguratorProfile: "Configurator/2.18",
		UpdatedAt:           time.Date(2026, 12, 26, 15, 30, 0, 0, time.UTC),
	}
	identity := applenative.StoreIdentity{
		GUID:       "001122334455",
		StoreFront: "143441-1,29",
		Currency:   "USD",
		Pod:        "25",
		Secrets: domain.AppleStoreSecrets{
			DSID:          "1000701",
			PasswordToken: "store-tok",
		},
		FrameworkState: wantState,
	}
	if _, err := svc.saveStoreIdentity(context.Background(), acc, identity); err != nil {
		t.Fatalf("saveStoreIdentity failed: %v", err)
	}
	saved, err := repo.GetAppleStoreSession(context.Background(), acc.ID)
	if err != nil {
		t.Fatalf("GetAppleStoreSession failed: %v", err)
	}
	if strings.TrimSpace(saved.FrameworkState) == "" {
		t.Fatal("expected row.FrameworkState to be persisted as non-empty JSON")
	}
	var gotState applenative.StoreFrameworkState
	if err := json.Unmarshal([]byte(saved.FrameworkState), &gotState); err != nil {
		t.Fatalf("row.FrameworkState is not valid StoreFrameworkState JSON: %v", err)
	}
	if gotState.GUID != wantState.GUID || gotState.BagAuthEndpoint != wantState.BagAuthEndpoint ||
		gotState.SetupURL != wantState.SetupURL || gotState.CertificateURL != wantState.CertificateURL ||
		gotState.LastAuthHost != wantState.LastAuthHost {
		t.Fatalf("restored FrameworkState mismatch: got=%+v want=%+v", gotState, *wantState)
	}
	// Verify full round-trip alignment with StoreClient.RestoreFrameworkStateJSON.
	restoredClient := applenative.NewStoreClient(nil, 5*time.Second)
	defer restoredClient.Close()
	if err := restoredClient.RestoreFrameworkStateJSON(saved.FrameworkState); err != nil {
		t.Fatalf("RestoreFrameworkStateJSON rejected saved FrameworkState: %v", err)
	}
	exported := restoredClient.ExportFrameworkState("001122334455")
	if exported.SetupURL != wantState.SetupURL || exported.BagAuthEndpoint != wantState.BagAuthEndpoint {
		t.Fatalf("StoreClient round-trip mismatch: got=%+v want=%+v", exported, *wantState)
	}
}

type batch2ClearingGSA struct {
	mu           sync.Mutex
	loginCalls   int
	sendCalls    []string
	verifyCalls  []string
	verifyErr    error
	discoverResp applenative.PhoneDiscovery
	closed       bool
}

func (f *batch2ClearingGSA) Login(_ context.Context, _ string, _ []byte) (*applenative.GSALogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loginCalls++
	return &applenative.GSALogin{Continuation: "trustedDeviceSecondaryAuth"}, nil
}
func (f *batch2ClearingGSA) DiscoverPhones(_ context.Context, _ *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discoverResp, nil
}
func (f *batch2ClearingGSA) SendCode(_ context.Context, _ *applenative.GSALogin, method string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls = append(f.sendCalls, method)
	return nil
}
func (f *batch2ClearingGSA) VerifyCode(_ context.Context, state *applenative.GSALogin, method string, _ int, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls = append(f.verifyCalls, method+":"+code)
	if f.verifyErr != nil {
		return f.verifyErr
	}
	// Mimics real applenative VerifyCode clearing state.Continuation upon GSA 2FA acceptance.
	if state != nil {
		state.Continuation = ""
	}
	return nil
}
func (f *batch2ClearingGSA) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func TestBatch2_B10_StoreTwoFactorGSAVerifiedRecovery(t *testing.T) {
	ctx := context.Background()
	twoFactorPlist, _ := plist.Marshal(map[string]any{
		"failureType":     "",
		"customerMessage": "MZFinance.BadLogin.Configurator_message",
		"m-allowed":       false,
	}, plist.XMLFormat)
	okPlist, _ := plist.Marshal(map[string]any{
		"dsPersonId":    "1000701",
		"passwordToken": "tok-recovered",
	}, plist.XMLFormat)

	newTestChallenge := func(t *testing.T, svc *Service, acc domain.Account, now time.Time, acceptCode string, return204OnCode string, initialGSA *batch2ClearingGSA, method string, phoneID int, localEligible bool) *storeChallenge {
		t.Helper()
		client := makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			if return204OnCode != "" && doc["password"] == "secret-pass"+return204OnCode {
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
					Body:       io.NopCloser(bytes.NewReader(nil)),
					Request:    r,
				}, nil
			}
			if doc["password"] == "secret-pass"+acceptCode {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Apple-Originating-System": {"MZFinance"},
						"X-Set-Apple-Store-Front":  {"143441-1,29"},
						"Pod":                      {"25"},
					},
					Body:    io.NopCloser(bytes.NewReader(okPlist)),
					Request: r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
				Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
				Request:    r,
			}, nil
		}))
		lifeCtx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ch := &storeChallenge{
			challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
			id:                 "b10-ch",
			account:            acc,
			adminID:            1,
			guid:               "001122334455",
			client:             client,
			expires:            now.Add(10 * time.Minute),
			verification: &storeVerification{
				client:            initialGSA,
				state:             &applenative.GSALogin{Continuation: "trustedDeviceSecondaryAuth"},
				phones:            slices.Clone(initialGSA.discoverResp.Phones),
				method:            method,
				phoneID:           phoneID,
				localCodeEligible: localEligible,
				requestAfter:      now.Add(codeCooldown),
			},
		}
		var err error
		ch.passwordBox, err = svc.cipher.EncryptNativeChallengePassword(ch.binding(), []byte("secret-pass"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if err := svc.keepStoreChallenge(ch); err != nil {
			t.Fatalf("keepStoreChallenge: %v", err)
		}
		return ch
	}

	t.Run("store_reject_enables_cooldown_checked_rebuild_and_resend_preserving_invalid_codes", func(t *testing.T) {
		svc, _, acc, baseNow := setupW2AStoreService(t, nil)
		clock := baseNow
		svc.now = func() time.Time { return clock }

		firstGSA := &batch2ClearingGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			},
		}
		rebuiltGSA := &batch2ClearingGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return rebuiltGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := newTestChallenge(t, svc, acc, clock, "222222", "", firstGSA, applenative.MethodSMS, 1, false)
		sms := applenative.MethodSMS
		pid := 1

		// 1) GSA accepts 111111 (clearing Continuation), Store rejects -> gsaVerified=true, storeRetryAllowed=true, invalidCodes=1.
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, "b10-ch", []byte("111111"), &sms, &pid); !errors.Is(err, applenative.ErrVerificationCode) {
			t.Fatalf("expected ErrVerificationCode, got %v", err)
		}
		if !ch.gsaVerified || !ch.storeRetryAllowed || ch.invalidCodes != 1 {
			t.Fatalf("unexpected post-reject state: gsaVerified=%v retryAllowed=%v invalidCodes=%d", ch.gsaVerified, ch.storeRetryAllowed, ch.invalidCodes)
		}

		// 2) Within cooldown, RequestStoreCode must return ErrCodeCooldown and NOT rebuild GSA.
		if _, err := svc.RequestStoreCode(ctx, acc.ID, 1, "b10-ch", applenative.MethodSMS, 1); !errors.Is(err, applenative.ErrCodeCooldown) {
			t.Fatalf("expected ErrCodeCooldown during cooldown, got %v", err)
		}
		if rebuiltGSA.loginCalls != 0 {
			t.Fatalf("must not rebuild GSA during cooldown, loginCalls=%d", rebuiltGSA.loginCalls)
		}

		// 3) After cooldown, RequestStoreCode closes old GSA, rebuilds new GSA, resends SMS, resets gsaVerified, preserves invalidCodes=1.
		clock = clock.Add(codeCooldown + time.Second)
		if _, err := svc.RequestStoreCode(ctx, acc.ID, 1, "b10-ch", applenative.MethodSMS, 1); err != nil {
			t.Fatalf("RequestStoreCode after cooldown failed: %v", err)
		}
		if !firstGSA.closed || rebuiltGSA.loginCalls != 1 || len(rebuiltGSA.sendCalls) != 1 {
			t.Fatalf("expected old GSA closed and rebuilt GSA sent: oldClosed=%v login=%d sends=%v", firstGSA.closed, rebuiltGSA.loginCalls, rebuiltGSA.sendCalls)
		}
		if ch.gsaVerified || ch.storeRetryAllowed || ch.verifiedMethod != "" || ch.verifiedPhoneID != 0 {
			t.Fatalf("expected GSA verification fields reset after resend, got gsaVerified=%v retry=%v method=%q phone=%d",
				ch.gsaVerified, ch.storeRetryAllowed, ch.verifiedMethod, ch.verifiedPhoneID)
		}
		if ch.invalidCodes != 1 {
			t.Fatalf("invalidCodes must be preserved (1), got %d", ch.invalidCodes)
		}

		// 4) Submitting new code 222222 completes Store authentication.
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, "b10-ch", []byte("222222"), &sms, &pid)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("expected recovered verify to succeed, sess=%+v err=%v", sess, err)
		}
	})

	t.Run("direct_new_code_without_resend_rebuilds_gsa_and_preserves_invalid_codes", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		firstGSA := &batch2ClearingGSA{
			discoverResp: applenative.PhoneDiscovery{TrustedDeviceCount: 1},
		}
		rebuiltGSA := &batch2ClearingGSA{
			discoverResp: applenative.PhoneDiscovery{TrustedDeviceCount: 1},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return rebuiltGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := newTestChallenge(t, svc, acc, clock, "444444", "", firstGSA, applenative.MethodTrustedDevice, 0, true)
		ch.verification.requestAfter = time.Time{}
		td := applenative.MethodTrustedDevice

		// First code passes GSA (clears Continuation) and is rejected by Store.
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, "b10-ch", []byte("333333"), &td, nil); !errors.Is(err, applenative.ErrVerificationCode) {
			t.Fatalf("expected ErrVerificationCode, got %v", err)
		}
		if !ch.gsaVerified || !ch.storeRetryAllowed || ch.invalidCodes != 1 {
			t.Fatalf("unexpected state after store reject: gsaVerified=%v retry=%v invalid=%d", ch.gsaVerified, ch.storeRetryAllowed, ch.invalidCodes)
		}

		// Without calling RequestStoreCode, directly submitting a new 6-digit code rebuilds GSA and succeeds.
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, "b10-ch", []byte("444444"), &td, nil)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("direct new code verify failed: sess=%+v err=%v", sess, err)
		}
		if !firstGSA.closed || rebuiltGSA.loginCalls != 1 || len(rebuiltGSA.verifyCalls) != 1 || rebuiltGSA.verifyCalls[0] != "trusted_device:444444" {
			t.Fatalf("expected GSA rebuilt and verified new code: oldClosed=%v login=%d verify=%v", firstGSA.closed, rebuiltGSA.loginCalls, rebuiltGSA.verifyCalls)
		}
	})

	t.Run("sms_to_trusted_device_switch_resets_gsa_verified_and_204_keeps_invalid_codes_zero", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		firstGSA := &batch2ClearingGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:             []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				TrustedDeviceCount: 1,
			},
		}
		rebuiltGSA := &batch2ClearingGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:             []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				TrustedDeviceCount: 1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return rebuiltGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := newTestChallenge(t, svc, acc, clock, "666666", "555555", firstGSA, applenative.MethodSMS, 1, true)
		sms := applenative.MethodSMS
		pid := 1

		// Upstream 204 ErrStoreRejected does not increment invalidCodes, yet sets storeRetryAllowed=true.
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, "b10-ch", []byte("555555"), &sms, &pid); !errors.Is(err, applenative.ErrStoreRejected) {
			t.Fatalf("expected ErrStoreRejected, got %v", err)
		}
		if ch.invalidCodes != 0 || !ch.gsaVerified || !ch.storeRetryAllowed {
			t.Fatalf("expected invalidCodes=0 gsaVerified=true storeRetryAllowed=true, got %d/%v/%v", ch.invalidCodes, ch.gsaVerified, ch.storeRetryAllowed)
		}

		// Switch MethodSMS -> MethodTrustedDevice resets verification state without requiring SendCode.
		updated, err := svc.RequestStoreCode(ctx, acc.ID, 1, "b10-ch", applenative.MethodTrustedDevice, 0)
		if err != nil {
			t.Fatalf("switch sms->trusted_device failed: %v", err)
		}
		if updated.Method != applenative.MethodTrustedDevice || ch.gsaVerified || ch.storeRetryAllowed || ch.verifiedMethod != "" || ch.verifiedPhoneID != 0 {
			t.Fatalf("expected reset after method switch: updated=%+v gsaVerified=%v retry=%v method=%q phone=%d",
				updated, ch.gsaVerified, ch.storeRetryAllowed, ch.verifiedMethod, ch.verifiedPhoneID)
		}
		if len(rebuiltGSA.sendCalls) != 0 {
			t.Fatalf("switching back to local trusted_device must not call SendCode, got %v", rebuiltGSA.sendCalls)
		}
		if rebuiltGSA.loginCalls != 0 {
			t.Fatalf("switching sms->local trusted_device must not invoke GSA Login, got %d", rebuiltGSA.loginCalls)
		}
	})
}

type batch2DynamicGSA struct {
	mu            sync.Mutex
	loginCalls    int
	discoverCalls int
	sendCalls     []string
	verifyCalls   []string
	loginResp     *applenative.GSALogin
	discoverResp  applenative.PhoneDiscovery
	closed        bool
}

func (f *batch2DynamicGSA) Login(_ context.Context, _ string, _ []byte) (*applenative.GSALogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loginCalls++
	if f.loginResp != nil {
		cp := *f.loginResp
		return &cp, nil
	}
	return &applenative.GSALogin{Continuation: "trustedDeviceSecondaryAuth"}, nil
}
func (f *batch2DynamicGSA) DiscoverPhones(_ context.Context, _ *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discoverCalls++
	return f.discoverResp, nil
}
func (f *batch2DynamicGSA) SendCode(_ context.Context, _ *applenative.GSALogin, method string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls = append(f.sendCalls, method)
	return nil
}
func (f *batch2DynamicGSA) VerifyCode(_ context.Context, state *applenative.GSALogin, method string, _ int, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls = append(f.verifyCalls, method+":"+code)
	if state != nil {
		state.Continuation = ""
	}
	return nil
}
func (f *batch2DynamicGSA) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func TestBatch2_P1_SyncClaimFailureDoesNotWakeJobs(t *testing.T) {
	now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
	lease := store.AccountRuntimeLease{AccountID: 801, OwnerID: "node-p1", OwnerEpoch: 2, LeaseUntil: now.Add(time.Hour)}
	base := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 801, Email: "p1-claim@icloud.com", Enabled: true},
	}
	repo := &batch2RuntimeTestRepo{
		stubRuntimeGovRepo: base,
		dueIDs:             []int64{801},
		claimErr:           store.ErrNotFound,
		leaseByAccount:     map[int64]store.AccountRuntimeLease{801: lease},
	}
	budgets := newRuntimeBudgets()
	rt := &runtimeState{
		service:   &Service{repo: repo, now: func() time.Time { return now }},
		repo:      repo,
		scheduler: repo,
		ownerID:   "node-p1",
		ctx:       context.Background(),
		now:       func() time.Time { return now },
		budgets:   budgets,
		accounts:  make(map[int64]*runtimeAccount),
		slots:     make(chan struct{}, 2),
		jobWake:   make(chan struct{}, 1),
	}
	acct := &runtimeAccount{
		account: base.account,
		lease:   lease,
		group:   "egress-p1",
		ctx:     context.Background(),
		cancel:  func() {},
		stopAt:  now.Add(time.Hour),
		op:      make(chan struct{}, 1),
	}
	acct.op <- struct{}{}
	rt.accounts[801] = acct

	launched, minDelay := rt.dispatchJobs()
	if launched != 0 || minDelay != 0 {
		t.Fatalf("dispatchJobs on sync ClaimAccountJob ErrNotFound = (%d, %v), want (0, 0)", launched, minDelay)
	}
	if repo.claimCalls.Load() != 1 {
		t.Fatalf("expected 1 ClaimAccountJob attempt, got %d", repo.claimCalls.Load())
	}
	budgets.mu.Lock()
	pg := budgets.pendingGlobal
	pgGroup := budgets.pendingGroup["egress-p1"]
	budgets.mu.Unlock()
	if pg != 0 || pgGroup != 0 {
		t.Fatalf("sync claim failure leaked budget reservation: global=%d group=%d", pg, pgGroup)
	}
	select {
	case <-rt.jobWake:
		t.Fatal("sync ClaimAccountJob failure must NOT self-signal jobWake (prevents busy spin)")
	default:
	}
}

func TestBatch2_P1_ExpiredLegacyDeviceGenerationAndRecoveryRequired(t *testing.T) {
	now := time.Date(2026, 12, 26, 16, 10, 0, 0, time.UTC)
	lease := store.AccountRuntimeLease{AccountID: 802, OwnerID: "node-p1", OwnerEpoch: 5, LeaseUntil: now.Add(time.Hour)}

	t.Run("recovery_required_is_not_recoverable_and_rotation_fails_explicitly", func(t *testing.T) {
		base := &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         domain.Account{ID: 802, Email: "p1-rec@icloud.com", Enabled: true},
			aps:             store.AppleAPSDevice{AccountID: 802, Enabled: true, DeviceRegistered: true, CertNotAfter: now.Add(-time.Hour)},
		}
		repo := &batch2RuntimeTestRepo{
			stubRuntimeGovRepo:  base,
			nativeDevice:        domain.NativeDevice{AccountID: 802, Provider: "sidecar_adi", Provisioned: true, DeviceIDHash: "h802"},
			leaseByAccount:      map[int64]store.AccountRuntimeLease{802: lease},
			activeGenerationErr: store.ErrNotFound,
			latestGeneration: store.DeviceGeneration{
				AccountID: 802, GenerationNo: 2, Status: "recovery_required", Provider: "sidecar_adi", DeviceIDHash: "h802",
			},
		}
		svc := &Service{
			repo:        repo,
			now:         func() time.Time { return now },
			sidecar:     applenative.NewDeviceSidecarClient("http://127.0.0.1:1", "", nil, time.Second),
			coordinator: newChallengeCoordinator(),
		}
		rt := &runtimeState{service: svc, repo: repo, now: func() time.Time { return now }}
		if ok, err := rt.apsCertRotationRecoverable(context.Background(), 802); err != nil || ok {
			t.Fatalf("recovery_required must not be recoverable: ok=%v err=%v", ok, err)
		}
		if err := svc.rotateAPSCertificate(context.Background(), 802, 5); !errors.Is(err, ErrAPSCertificateRecoveryRequired) {
			t.Fatalf("expected ErrAPSCertificateRecoveryRequired, got %v", err)
		}
	})

	t.Run("unregistered_expired_legacy_without_generation_is_not_recoverable_and_fails_explicitly", func(t *testing.T) {
		base := &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         domain.Account{ID: 802, Email: "p1-unreg@icloud.com", Enabled: true},
			aps:             store.AppleAPSDevice{AccountID: 802, Enabled: true, DeviceRegistered: false, CertNotAfter: now.Add(-time.Hour)},
		}
		repo := &batch2RuntimeTestRepo{
			stubRuntimeGovRepo:  base,
			nativeDevice:        domain.NativeDevice{AccountID: 802, Provider: "sidecar_adi", Provisioned: false, DeviceIDHash: "h802"},
			leaseByAccount:      map[int64]store.AccountRuntimeLease{802: lease},
			activeGenerationErr: store.ErrNotFound,
			latestGenerationErr: store.ErrNotFound,
		}
		svc := &Service{
			repo:        repo,
			now:         func() time.Time { return now },
			sidecar:     applenative.NewDeviceSidecarClient("http://127.0.0.1:1", "", nil, time.Second),
			coordinator: newChallengeCoordinator(),
		}
		rt := &runtimeState{service: svc, repo: repo, now: func() time.Time { return now }}
		if ok, err := rt.apsCertRotationRecoverable(context.Background(), 802); err != nil || ok {
			t.Fatalf("unregistered expired legacy must not be recoverable: ok=%v err=%v", ok, err)
		}
		if err := svc.rotateAPSCertificate(context.Background(), 802, 5); !errors.Is(err, ErrAPSCertificateRecoveryRequired) {
			t.Fatalf("expected ErrAPSCertificateRecoveryRequired, got %v", err)
		}
	})
}

func TestBatch2_P1_StoreVerificationEdgeCases(t *testing.T) {
	ctx := context.Background()
	okPlist, _ := plist.Marshal(map[string]any{
		"dsPersonId":    "1000803",
		"passwordToken": "tok-edge-ok",
	}, plist.XMLFormat)

	makeStoreClientAccepting := func(acceptCode string) *applenative.StoreClient {
		return makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			if doc["password"] == "secret-pass"+acceptCode {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Apple-Originating-System": {"MZFinance"},
						"X-Set-Apple-Store-Front":  {"143441-1,29"},
						"Pod":                      {"25"},
					},
					Body:    io.NopCloser(bytes.NewReader(okPlist)),
					Request: r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string></string><key>customerMessage</key><string>MZFinance.BadLogin.Configurator_message</string><key>m-allowed</key><false/></dict></plist>`))),
				Request:    r,
			}, nil
		}))
	}

	makeChallenge := func(t *testing.T, svc *Service, acc domain.Account, now time.Time, acceptCode string, v *storeVerification) *storeChallenge {
		t.Helper()
		lifeCtx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ch := &storeChallenge{
			challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
			id:                 "p1-edge-ch",
			account:            acc,
			adminID:            1,
			guid:               "001122334455",
			client:             makeStoreClientAccepting(acceptCode),
			expires:            now.Add(10 * time.Minute),
			verification:       v,
		}
		var err error
		ch.passwordBox, err = svc.cipher.EncryptNativeChallengePassword(ch.binding(), []byte("secret-pass"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if err := svc.keepStoreChallenge(ch); err != nil {
			t.Fatalf("keepStoreChallenge: %v", err)
		}
		return ch
	}

	t.Run("sms_to_local_trusted_skips_cooldown_and_zero_gsa_network_calls", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return now }

		rebuiltGSA := &batch2DynamicGSA{}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return rebuiltGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		oldGSA := &batch2DynamicGSA{}
		ch := makeChallenge(t, svc, acc, now, "123456", &storeVerification{
			client:            oldGSA,
			state:             &applenative.GSALogin{Continuation: ""},
			phones:            []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			method:            applenative.MethodSMS,
			phoneID:           1,
			localCodeEligible: true,
			requestAfter:      now.Add(codeCooldown),
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true

		updated, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodTrustedDevice, 0)
		if err != nil {
			t.Fatalf("RequestStoreCode(sms->local) failed: %v", err)
		}
		if updated.Method != applenative.MethodTrustedDevice || ch.gsaVerified || ch.storeRetryAllowed {
			t.Fatalf("expected reset to trusted_device, updated=%+v gsaVerified=%v retry=%v", updated, ch.gsaVerified, ch.storeRetryAllowed)
		}
		if !oldGSA.closed || rebuiltGSA.loginCalls != 0 || rebuiltGSA.discoverCalls != 0 || len(rebuiltGSA.sendCalls) != 0 {
			t.Fatalf("expected zero GSA calls on local switch: oldClosed=%v login=%d discover=%d sends=%v",
				oldGSA.closed, rebuiltGSA.loginCalls, rebuiltGSA.discoverCalls, rebuiltGSA.sendCalls)
		}
	})

	t.Run("rebuilt_gsa_empty_continuation_completes_store_verify_preserving_invalid_codes", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return now }

		trustedGSA := &batch2DynamicGSA{
			loginResp: &applenative.GSALogin{Continuation: ""},
			discoverResp: applenative.PhoneDiscovery{
				TrustedDeviceCount: 1,
				NoTrustedDevices:   false,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return trustedGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, now, "777777", &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true
		ch.verifiedMethod = applenative.MethodTrustedDevice
		ch.invalidCodes = 1

		td := applenative.MethodTrustedDevice
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("777777"), &td, nil)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("expected Store verify success when rebuilt GSA returns empty Continuation: sess=%+v err=%v", sess, err)
		}
		if trustedGSA.loginCalls != 1 || len(trustedGSA.verifyCalls) != 0 || !trustedGSA.closed {
			t.Fatalf("expected GSA skipped VerifyCode and closed cleanly: login=%d verify=%v closed=%v",
				trustedGSA.loginCalls, trustedGSA.verifyCalls, trustedGSA.closed)
		}
		if ch.invalidCodes != 1 {
			t.Fatalf("invalidCodes must be preserved (1), got %d", ch.invalidCodes)
		}
	})

	t.Run("discover_phones_autosent_different_phone_records_cooldown_no_double_send", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return now }

		autoSentGSA := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{
					{ID: 1, Number: "+1 ***-0101"},
					{ID: 2, Number: "+1 ***-0202"},
				},
				AutoSent:  true,
				DefaultID: 1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return autoSentGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, now, "888888", &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true

		// Request phone 2 while DiscoverPhones already auto-sent to phone 1 -> record cooldown + ErrCodeCooldown, 0 SendCode calls.
		_, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 2)
		if !errors.Is(err, applenative.ErrCodeCooldown) {
			t.Fatalf("expected ErrCodeCooldown when DiscoverPhones AutoSent to default phone 1, got %v", err)
		}
		if len(autoSentGSA.sendCalls) != 0 {
			t.Fatalf("must NOT call SendCode after DiscoverPhones AutoSent, got %v", autoSentGSA.sendCalls)
		}
		if ch.verification.phoneID != 1 || ch.verification.method != applenative.MethodSMS || !ch.verification.requestAfter.After(now) {
			t.Fatalf("expected cooldown and default target recorded: method=%q phone=%d requestAfter=%v",
				ch.verification.method, ch.verification.phoneID, ch.verification.requestAfter)
		}
		if ch.gsaVerified || ch.storeRetryAllowed {
			t.Fatalf("expected resetGSAVerification after AutoSent, got gsaVerified=%v retry=%v", ch.gsaVerified, ch.storeRetryAllowed)
		}
	})

	t.Run("multi_phone_lazy_discovery_resets_gsa_verified_before_returning_list", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return now }

		multiPhoneGSA := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{
					{ID: 1, Number: "+1 ***-0101"},
					{ID: 2, Number: "+1 ***-0202"},
				},
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return multiPhoneGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, now, "999999", &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true

		got, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 0)
		if err != nil {
			t.Fatalf("RequestStoreCode(multi-phone discovery) failed: %v", err)
		}
		if len(got.TrustedPhones) != 2 || len(multiPhoneGSA.sendCalls) != 0 {
			t.Fatalf("expected 2 phones returned without SendCode: phones=%+v sends=%v", got.TrustedPhones, multiPhoneGSA.sendCalls)
		}
		if ch.gsaVerified || ch.storeRetryAllowed {
			t.Fatalf("expected resetGSAVerification on multi-phone early return, got gsaVerified=%v retry=%v", ch.gsaVerified, ch.storeRetryAllowed)
		}
	})

	t.Run("discover_phones_autosent_zero_default_id_still_records_cooldown_no_double_send", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return now }

		autoSentZeroID := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{
					{ID: 1, Number: "+1 ***-0101"},
					{ID: 2, Number: "+1 ***-0202"},
				},
				AutoSent:  true,
				DefaultID: 0,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return autoSentZeroID, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, now, "999999", &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true

		_, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 2)
		if !errors.Is(err, applenative.ErrCodeCooldown) {
			t.Fatalf("expected ErrCodeCooldown when DiscoverPhones AutoSent with DefaultID=0, got %v", err)
		}
		if len(autoSentZeroID.sendCalls) != 0 {
			t.Fatalf("must NOT call SendCode when AutoSent=true with DefaultID=0, got %v", autoSentZeroID.sendCalls)
		}
		if !ch.verification.requestAfter.After(now) {
			t.Fatalf("expected cooldown recorded for AutoSent DefaultID=0, got %v", ch.verification.requestAfter)
		}
	})

	t.Run("verify_rebuild_gsa_autosent_records_cooldown_and_blocks_immediate_resend", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return now }

		autoSentGSA := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:    []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				AutoSent:  true,
				DefaultID: 1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return autoSentGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, now, "999999", &storeVerification{
			phones:            []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			method:            applenative.MethodSMS,
			phoneID:           1,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true
		ch.verifiedMethod = applenative.MethodSMS
		ch.verifiedPhoneID = 1

		sms := applenative.MethodSMS
		pid := 1
		// Rebuilding GSA triggers DiscoverPhones AutoSent=true: must immediately return ErrCodeCooldown
		// WITHOUT feeding the stale code 111111 into new GSA VerifyCode or incrementing invalidCodes.
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("111111"), &sms, &pid); !errors.Is(err, applenative.ErrCodeCooldown) {
			t.Fatalf("expected ErrCodeCooldown when verify GSA rebuild triggers AutoSent, got %v", err)
		}
		if len(autoSentGSA.verifyCalls) != 0 {
			t.Fatalf("must NOT feed stale code to newly AutoSent GSA VerifyCode, got %v", autoSentGSA.verifyCalls)
		}
		if ch.invalidCodes != 0 {
			t.Fatalf("AutoSent short-circuit must not increment invalidCodes, got %d", ch.invalidCodes)
		}
		if ch.gsaVerified || ch.storeRetryAllowed {
			t.Fatalf("expected resetGSAVerification after AutoSent short-circuit, got gsaVerified=%v retry=%v", ch.gsaVerified, ch.storeRetryAllowed)
		}
		if !ch.verification.requestAfter.After(now) {
			t.Fatalf("expected requestAfter cooldown recorded during verify GSA rebuild AutoSent, got %v", ch.verification.requestAfter)
		}
		// Immediate RequestStoreCode must be blocked by ErrCodeCooldown without re-sending SMS.
		if _, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 1); !errors.Is(err, applenative.ErrCodeCooldown) {
			t.Fatalf("expected immediate RequestStoreCode after rebuild AutoSent blocked by ErrCodeCooldown, got %v", err)
		}
		if len(autoSentGSA.sendCalls) != 0 {
			t.Fatalf("must NOT send SMS again within AutoSent cooldown, sends=%v", autoSentGSA.sendCalls)
		}
		// Submitting the newly received SMS code 999999 uses the already-live GSA without waiting for cooldown.
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("999999"), &sms, &pid)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("expected newly auto-sent SMS code to authenticate immediately without cooldown wait: sess=%+v err=%v", sess, err)
		}
		if len(autoSentGSA.verifyCalls) != 1 || autoSentGSA.verifyCalls[0] != "sms:999999" {
			t.Fatalf("expected single VerifyCode for new SMS code, got %v", autoSentGSA.verifyCalls)
		}
	})

	t.Run("verify_rebuild_gsa_within_cooldown_blocks_discover_phones_without_consuming_code", func(t *testing.T) {
		svc, _, acc, baseNow := setupW2AStoreService(t, nil)
		clock := baseNow
		svc.now = func() time.Time { return clock }

		rebuiltGSA := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return rebuiltGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "777777", &storeVerification{
			phones:       []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			method:       applenative.MethodSMS,
			phoneID:      1,
			requestAfter: clock.Add(30 * time.Second),
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true
		ch.verifiedMethod = applenative.MethodSMS
		ch.verifiedPhoneID = 1

		sms := applenative.MethodSMS
		pid := 1
		// Within requestAfter cooldown, verify needing GSA rebuild must return ErrCodeCooldown
		// with ZERO Login/DiscoverPhones calls and WITHOUT consuming 777777 in RecordSubmittedCode.
		_, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("777777"), &sms, &pid)
		var retryErr *applenative.RetryError
		if !errors.Is(err, applenative.ErrCodeCooldown) || !errors.As(err, &retryErr) || retryErr.After != 30*time.Second {
			t.Fatalf("expected RetryError(ErrCodeCooldown, 30s), got %v", err)
		}
		if rebuiltGSA.loginCalls != 0 || rebuiltGSA.discoverCalls != 0 || ch.invalidCodes != 0 {
			t.Fatalf("cooldown gate must prevent GSA rebuild and not bump invalidCodes: login=%d discover=%d invalid=%d",
				rebuiltGSA.loginCalls, rebuiltGSA.discoverCalls, ch.invalidCodes)
		}

		// Once cooldown elapses, submitting the same 777777 succeeds (proving it was not consumed earlier).
		clock = clock.Add(31 * time.Second)
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("777777"), &sms, &pid)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("expected same code 777777 to succeed after cooldown elapses: sess=%+v err=%v", sess, err)
		}
		if rebuiltGSA.loginCalls != 1 || rebuiltGSA.discoverCalls != 1 {
			t.Fatalf("expected single GSA rebuild after cooldown: login=%d discover=%d", rebuiltGSA.loginCalls, rebuiltGSA.discoverCalls)
		}
	})

	t.Run("manual_reused_code_blocked_before_gsa_rebuild_and_local_prereserved_preserved", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		rebuiltGSA := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:             []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				TrustedDeviceCount: 1,
				AutoSent:           true,
				DefaultID:          1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return rebuiltGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "222222", &storeVerification{
			phones:            []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			method:            applenative.MethodSMS,
			phoneID:           1,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true
		ch.verifiedMethod = applenative.MethodSMS
		ch.verifiedPhoneID = 1
		ch.invalidCodes = 1

		// Record code 111111 as already consumed within the 90s replay window.
		if err := svc.RecordSubmittedCode(ctx, acc.ID, "111111"); err != nil {
			t.Fatalf("RecordSubmittedCode: %v", err)
		}
		sms := applenative.MethodSMS
		pid := 1

		// 1) Manual resubmission of already-used code 111111 must be blocked by ReserveSubmittedCode
		// BEFORE GSA rebuild (0 Login, 0 DiscoverPhones, invalidCodes unchanged).
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("111111"), &sms, &pid); !errors.Is(err, applenative.ErrVerificationCode) {
			t.Fatalf("reused manual code must fail with ErrVerificationCode, got %v", err)
		}
		if rebuiltGSA.loginCalls != 0 || rebuiltGSA.discoverCalls != 0 || ch.invalidCodes != 1 {
			t.Fatalf("reused code must not rebuild GSA or bump invalidCodes: login=%d discover=%d invalid=%d",
				rebuiltGSA.loginCalls, rebuiltGSA.discoverCalls, ch.invalidCodes)
		}

		// 2) Pre-reserved WaitLocalCode path (preReserved=true) must NOT be blocked by ReserveSubmittedCode
		// even though code 222222 is already marked used in coordinator.
		rebuiltGSA.discoverResp.AutoSent = false
		ch.verifiedMethod = applenative.MethodTrustedDevice
		ch.verifiedPhoneID = 0
		ch.verification.method = applenative.MethodTrustedDevice
		ch.verification.phoneID = 0
		if err := svc.RecordSubmittedCode(ctx, acc.ID, "222222"); err != nil {
			t.Fatalf("RecordSubmittedCode(222222): %v", err)
		}
		td := applenative.MethodTrustedDevice
		sess, err := svc.verifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("222222"), &td, nil, true)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("preReserved local code path must succeed: sess=%+v err=%v", sess, err)
		}
		if rebuiltGSA.loginCalls != 1 {
			t.Fatalf("expected 1 GSA rebuild for preReserved local code, got %d", rebuiltGSA.loginCalls)
		}
	})

	t.Run("autosent_zero_default_id_publishes_pending_phone_and_allows_phone_confirmation", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		autoSentZeroID := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{
					{ID: 1, Number: "+1 ***-0101"},
					{ID: 2, Number: "+1 ***-0202"},
				},
				AutoSent:  true,
				DefaultID: 0,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return autoSentZeroID, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "654321", &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true

		// Trigger 201 AutoSent with DefaultID=0 during SMS code request.
		if _, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 2); !errors.Is(err, applenative.ErrCodeCooldown) {
			t.Fatalf("expected ErrCodeCooldown for AutoSent DefaultID=0, got %v", err)
		}
		meta := ch.storeVerificationMetadata()
		if meta.Method != applenative.MethodSMS || meta.SelectedPhoneID != nil || !ch.verification.autoSentPendingPhone {
			t.Fatalf("expected published pending-phone SMS state, got method=%q selected=%v pending=%v",
				meta.Method, meta.SelectedPhoneID, ch.verification.autoSentPendingPhone)
		}

		// User confirms phone 2 and submits the received SMS code 654321 -> must NOT fail with ErrPhoneSelection.
		sms := applenative.MethodSMS
		pid2 := 2
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("654321"), &sms, &pid2)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("expected phone-confirmed SMS verification to succeed, got sess=%+v err=%v", sess, err)
		}
		if len(autoSentZeroID.verifyCalls) != 1 || autoSentZeroID.verifyCalls[0] != "sms:654321" {
			t.Fatalf("expected VerifyCode on sms:654321, got %v", autoSentZeroID.verifyCalls)
		}
	})

	t.Run("initial_prepare_autosent_zero_default_id_sets_pending_phone_and_allows_confirmation", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }
		svc.sidecar = nil // disable local virtual-device shortcut so initial AutoSent SMS branch runs

		initialGSA := &batch2DynamicGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{
					{ID: 1, Number: "+1 ***-0101"},
					{ID: 2, Number: "+1 ***-0202"},
				},
				NoTrustedDevices: true,
				AutoSent:         true,
				DefaultID:        0,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return initialGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "543210", nil)
		if err := svc.prepareStoreVerification(ctx, ch, []byte("secret-pass")); err != nil {
			t.Fatalf("prepareStoreVerification failed: %v", err)
		}
		if ch.verification == nil || ch.verification.method != applenative.MethodSMS || ch.verification.phoneID != 0 || !ch.verification.autoSentPendingPhone {
			t.Fatalf("expected initial AutoSent DefaultID=0 to set autoSentPendingPhone=true, got %+v", ch.verification)
		}
		sms := applenative.MethodSMS
		pid2 := 2
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("543210"), &sms, &pid2)
		if err != nil || sess.Status != "authenticated" {
			t.Fatalf("initial AutoSent DefaultID=0 phone confirmation must succeed: sess=%+v err=%v", sess, err)
		}
	})

	t.Run("rebuilt_gsa_empty_continuation_with_autosent_never_publishes_unsubmittable_sms", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		emptyContAutoSent := &batch2DynamicGSA{
			loginResp: &applenative.GSALogin{Continuation: ""},
			discoverResp: applenative.PhoneDiscovery{
				Phones:    []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				AutoSent:  true,
				DefaultID: 1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return emptyContAutoSent, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "314159", &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: true,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true

		// RequestStoreCode for SMS when rebuilt GSA has empty Continuation must NOT publish SMS (client is nil).
		if _, err := svc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 1); !errors.Is(err, ErrVerificationMethod) {
			t.Fatalf("expected ErrVerificationMethod when rebuilt GSA has empty Continuation, got %v", err)
		}
		if ch.verification.method != applenative.MethodTrustedDevice || ch.verification.client != nil {
			t.Fatalf("must not publish unsubmittable SMS with nil GSA client: method=%q clientNil=%v",
				ch.verification.method, ch.verification.client == nil)
		}
		if !ch.verification.requestAfter.After(clock) {
			t.Fatalf("expected cooldown still recorded on AutoSent even with empty Continuation, got %v", ch.verification.requestAfter)
		}
	})

	t.Run("submit_challenge_returns_lookup_error_instead_of_zero_account_permit", func(t *testing.T) {
		svc, _, _, _ := setupW2AStoreService(t, nil)
		// 1) Missing challenge returns repository lookup error directly before acquiring any permit.
		if _, err := svc.SubmitChallenge(ctx, "ch-missing", 1, ChallengeSubmit{Code: "123456"}); err == nil {
			t.Fatal("expected lookup error for missing challenge")
		}
		// 2) Repo without challengeRepository returns ErrChallengeExpired (never enters WithCodePermit with accountID=0).
		bare := &Service{
			repo:        &batch2RuntimeTestRepo{stubRuntimeGovRepo: &stubRuntimeGovRepo{fakeAntiBanRepo: newFakeAntiBanRepo()}},
			coordinator: newChallengeCoordinator(),
		}
		if _, err := bare.SubmitChallenge(ctx, "ch-missing", 1, ChallengeSubmit{Code: "123456"}); !errors.Is(err, ErrChallengeExpired) {
			t.Fatalf("expected ErrChallengeExpired when repo lacks challengeRepository, got %v", err)
		}
	})

	t.Run("initial_prepare_autosent_with_empty_continuation_still_records_cooldown", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }
		svc.sidecar = nil

		emptyContAutoSent := &batch2DynamicGSA{
			loginResp: &applenative.GSALogin{Continuation: ""},
			discoverResp: applenative.PhoneDiscovery{
				Phones:   []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				AutoSent: true,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return emptyContAutoSent, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "123456", nil)
		if err := svc.prepareStoreVerification(ctx, ch, []byte("secret-pass")); err != nil {
			t.Fatalf("prepareStoreVerification failed: %v", err)
		}
		if ch.verification == nil || !ch.verification.requestAfter.After(clock) {
			t.Fatalf("expected cooldown recorded when initial DiscoverPhones returns AutoSent with empty Continuation, got %+v", ch.verification)
		}
	})

	t.Run("verify_rebuild_empty_continuation_no_trusted_devices_terminates_challenge_and_clears_sms", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		emptyNoDevices := &batch2DynamicGSA{
			loginResp: &applenative.GSALogin{Continuation: ""},
			discoverResp: applenative.PhoneDiscovery{
				Phones:           []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				NoTrustedDevices: true,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return emptyNoDevices, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "888888", &storeVerification{
			phones:  []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
			method:  applenative.MethodSMS,
			phoneID: 1,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true
		ch.verifiedMethod = applenative.MethodSMS
		ch.verifiedPhoneID = 1

		sms := applenative.MethodSMS
		pid := 1
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("888888"), &sms, &pid); !errors.Is(err, ErrVerificationMethod) {
			t.Fatalf("expected ErrVerificationMethod when rebuilt GSA has empty Continuation and NoTrustedDevices, got %v", err)
		}
		if ch.verification.method != "" || ch.verification.phoneID != 0 {
			t.Fatalf("stale SMS state must be cleared, got method=%q phoneID=%d", ch.verification.method, ch.verification.phoneID)
		}
		svc.challengeMu.Lock()
		_, stillPresent := svc.storeChallenges[acc.ID]
		svc.challengeMu.Unlock()
		if stillPresent {
			t.Fatal("unrecoverable challenge with no available verification method must be removed")
		}
	})

	t.Run("verify_rebuild_empty_continuation_trusted_device_no_devices_terminates_challenge", func(t *testing.T) {
		svc, _, acc, clock := setupW2AStoreService(t, nil)
		svc.now = func() time.Time { return clock }

		emptyNoDevices := &batch2DynamicGSA{
			loginResp: &applenative.GSALogin{Continuation: ""},
			discoverResp: applenative.PhoneDiscovery{
				Phones:           []applenative.TrustedPhone{{ID: 1, Number: "+1 ***-0101"}},
				NoTrustedDevices: true,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return emptyNoDevices, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		ch := makeChallenge(t, svc, acc, clock, "999999", &storeVerification{
			method: applenative.MethodTrustedDevice,
		})
		ch.gsaVerified = true
		ch.storeRetryAllowed = true
		ch.verifiedMethod = applenative.MethodTrustedDevice
		ch.verifiedPhoneID = 0

		td := applenative.MethodTrustedDevice
		if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, ch.id, []byte("999999"), &td, nil); !errors.Is(err, ErrVerificationMethod) {
			t.Fatalf("expected ErrVerificationMethod when original MethodTrustedDevice rebuilds with empty Continuation and NoTrustedDevices, got %v", err)
		}
		if ch.verification.method != "" || ch.verification.phoneID != 0 {
			t.Fatalf("stale verification state must be cleared, got method=%q phoneID=%d", ch.verification.method, ch.verification.phoneID)
		}
		svc.challengeMu.Lock()
		_, stillPresent := svc.storeChallenges[acc.ID]
		svc.challengeMu.Unlock()
		if stillPresent {
			t.Fatal("unrecoverable trusted-device challenge with noTrustedDevices must be removed")
		}
	})
}
