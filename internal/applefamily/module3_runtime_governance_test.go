package applefamily

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type stubRuntimeGovRepo struct {
	*fakeAntiBanRepo
	runtimeRepository
	account   domain.Account
	native    domain.NativeSession
	nativeErr error
	aps       store.AppleAPSDevice
	apsErr    error
	seeded    []store.AccountJob
	finished  []string
	retried   int
	resched   []time.Time
}

func (r *stubRuntimeGovRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}
func (r *stubRuntimeGovRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	if r.nativeErr != nil {
		return domain.NativeSession{}, r.nativeErr
	}
	return r.native, nil
}
func (r *stubRuntimeGovRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	if r.apsErr != nil {
		return store.AppleAPSDevice{}, r.apsErr
	}
	return r.aps, nil
}
func (r *stubRuntimeGovRepo) SeedRuntimeJob(_ context.Context, _ store.AccountRuntimeLease, job store.AccountJob) (store.AccountJob, error) {
	r.seeded = append(r.seeded, job)
	return job, nil
}
func (r *stubRuntimeGovRepo) FinishAccountJob(_ context.Context, _ store.AccountRuntimeLease, _ store.AccountJob, status, _ string) error {
	r.finished = append(r.finished, status)
	return nil
}
func (r *stubRuntimeGovRepo) RetryAccountJob(context.Context, store.AccountRuntimeLease, store.AccountJob, time.Time, string, string) error {
	r.retried++
	return nil
}
func (r *stubRuntimeGovRepo) RescheduleRuntimeJob(_ context.Context, _ store.AccountRuntimeLease, _ store.AccountJob, next time.Time, _, _ string) error {
	r.resched = append(r.resched, next)
	return nil
}
func (r *stubRuntimeGovRepo) CheckAccountRuntimeLease(context.Context, store.AccountRuntimeLease) error {
	return nil
}
func (r *stubRuntimeGovRepo) GetAccountLease(_ context.Context, id int64) (store.AccountRuntimeLease, error) {
	return store.AccountRuntimeLease{
		AccountID:  id,
		OwnerID:    "node-1",
		OwnerEpoch: 1,
		LeaseUntil: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
	}, nil
}

func TestRuntimePlanIntervalsAndTakeoverDelay(t *testing.T) {
	devPlan, ok := runtimePlan(RuntimeJobDeviceRegistration)
	if !ok || devPlan.interval != 12*time.Hour {
		t.Fatalf("device_registration interval = %v, want 12h", devPlan.interval)
	}
	renewPlan, ok := runtimePlan(RuntimeJobNativeRenewal)
	if !ok || renewPlan.interval != 30*time.Minute {
		t.Fatalf("native_session_renewal interval = %v, want 30m", renewPlan.interval)
	}
	for i := 0; i < 100; i++ {
		d := runtimeJobTakeoverDelay()
		if d < 5*time.Second || d > 90*time.Second {
			t.Fatalf("runtimeJobTakeoverDelay() = %v, want [5s, 90s]", d)
		}
	}
}

func TestDisabledAccountBoundariesAndSeedJobs(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	repo := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 5, Enabled: false},
		native:          domain.NativeSession{Status: "expired", SessionCiphertext: "cipher"},
		aps:             store.AppleAPSDevice{Enabled: true, DeviceRegistered: true, CertNotAfter: now.Add(24 * time.Hour)},
	}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	rt := &runtimeState{
		service:        svc,
		repo:           repo,
		ownerID:        "node-1",
		planGeneration: 1,
		now:            func() time.Time { return now },
		accounts:       make(map[int64]*runtimeAccount),
		budgets:        newRuntimeBudgets(),
	}

	if ok, err := rt.renewableAccount(context.Background(), 5); err != nil || ok {
		t.Fatalf("disabled non-authenticated must not be renewable, got (%v, %v)", ok, err)
	}
	acct := &runtimeAccount{
		account: repo.account,
		lease:   store.AccountRuntimeLease{AccountID: 5, OwnerEpoch: 1},
		ctx:     context.Background(),
		stopAt:  now.Add(time.Hour),
		op:      make(chan struct{}, 1),
	}
	if err := rt.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs failed: %v", err)
	}
	if len(repo.seeded) != 0 {
		t.Fatalf("disabled non-authenticated must seed 0 jobs, got %d", len(repo.seeded))
	}

	repo.native.Status = "authenticated"
	acct.seededPlanGeneration = 0
	if ok, err := rt.renewableAccount(context.Background(), 5); err != nil || !ok {
		t.Fatalf("disabled authenticated with APS should keep heartbeat lease, got (%v, %v)", ok, err)
	}
	if err := rt.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs (authenticated+aps) failed: %v", err)
	}
	if len(repo.seeded) != 1 || repo.seeded[0].JobType != RuntimeJobAPSHeartbeat {
		t.Fatalf("expected only aps_heartbeat seeded, got %+v", repo.seeded)
	}

	repo.aps.Enabled = false
	if ok, err := rt.renewableAccount(context.Background(), 5); err != nil || ok {
		t.Fatalf("disabled authenticated without APS must not be renewable, got (%v, %v)", ok, err)
	}
}

func TestRunJobAndFinishJobTerminalBrake(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	repo := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 9, Email: "a@icloud.com", Enabled: true},
		native:          domain.NativeSession{Status: "authenticated", SessionCiphertext: "cipher"},
	}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	rt := &runtimeState{
		service:  svc,
		repo:     repo,
		ownerID:  "node-1",
		now:      func() time.Time { return now },
		accounts: make(map[int64]*runtimeAccount),
		budgets:  newRuntimeBudgets(),
	}
	acct := &runtimeAccount{
		account: repo.account,
		lease:   store.AccountRuntimeLease{AccountID: 9, OwnerEpoch: 1},
		ctx:     context.Background(),
		cancel:  func() {},
		stopAt:  now.Add(time.Hour),
		op:      make(chan struct{}, 1),
	}
	rt.accounts[9] = acct

	// PanicStop pauses job with 24h cooldown instead of calling Apple.
	repo.policy = domain.AntiBanPolicy{PanicStop: true}
	repo.hasPolicy = true
	job := store.AccountJob{AccountID: 9, JobType: RuntimeJobNativeRenewal, OwnerEpoch: 1, LockOwner: "node-1", Attempts: 1, MaxAttempts: 8}
	rt.runJobWithPermit(context.Background(), acct, job)
	if len(repo.resched) != 1 || repo.resched[0].Sub(now) < 24*time.Hour {
		t.Fatalf("expected 24h pause under PanicStop, got %v", repo.resched)
	}

	// Account risk parks the job at the persisted silence deadline.
	repo.policy = domain.DefaultAntiBanPolicy()
	svc.antiBan.mu.Lock()
	svc.antiBan.policyCached = false
	svc.antiBan.mu.Unlock()
	rt.finishJob(acct, job, applenative.ErrRiskBlocked, time.Minute)
	if len(repo.finished) != 0 || len(repo.resched) != 2 || !repo.resched[1].Equal(now.Add(72*time.Hour)) {
		t.Fatalf("expected job parked for 72h, finished=%v rescheduled=%v", repo.finished, repo.resched)
	}
	if st := repo.riskStates[9]; st.State != domain.RiskStateFrozenRestricted {
		t.Fatalf("expected account risk frozen, got %+v", st)
	}

	// MaxAttempts exhaustion cancels job instead of 15m infinite revival.
	exhausted := store.AccountJob{AccountID: 9, JobType: RuntimeJobNativeRenewal, OwnerEpoch: 1, LockOwner: "node-1", Attempts: 8, MaxAttempts: 8}
	rt.finishJob(acct, exhausted, errors.New("transient"), time.Minute)
	if len(repo.finished) != 1 || repo.finished[0] != "cancelled" {
		t.Fatalf("expected cancelled on MaxAttempts exhausted, got %v", repo.finished)
	}
}

func TestStoreAutoAttemptLimitAndNonDestructiveEviction(t *testing.T) {
	if storeAutoAttemptLimit != 2048 {
		t.Fatalf("storeAutoAttemptLimit = %d, want 2048", storeAutoAttemptLimit)
	}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	svc := &Service{
		now:       func() time.Time { return now },
		storeAuto: make(map[int64]*storeAutoAttempt, storeAutoAttemptLimit),
	}
	// Fill all slots with active long-backoff entries (except id=1 expired).
	for i := int64(1); i <= storeAutoAttemptLimit; i++ {
		if i == 1 {
			svc.storeAuto[i] = &storeAutoAttempt{completedAt: now.Add(-time.Hour)}
		} else {
			svc.storeAuto[i] = &storeAutoAttempt{
				failedUntil: now.Add(12 * time.Hour),
			}
		}
	}
	for id, old := range svc.storeAuto {
		if old.done == nil && !old.failure(false).blocks(now) && !old.failure(true).blocks(now) {
			delete(svc.storeAuto, id)
		}
	}
	if _, exists := svc.storeAuto[1]; exists {
		t.Fatal("expired entry should have been evicted")
	}
	if len(svc.storeAuto) != storeAutoAttemptLimit-1 {
		t.Fatalf("expected active long-backoff entries preserved, len=%d", len(svc.storeAuto))
	}
}

type selfHealAwareRuntimeGovRepo struct {
	*stubRuntimeGovRepo
	selfHealState     string
	selfHealReadCalls int
	getAccountCalls   int
	apsCalls          int
}

func (r *selfHealAwareRuntimeGovRepo) GetAccount(ctx context.Context, id int64) (domain.Account, error) {
	r.getAccountCalls++
	return r.stubRuntimeGovRepo.GetAccount(ctx, id)
}

func (r *selfHealAwareRuntimeGovRepo) GetAppleAPSDevice(ctx context.Context, id int64) (store.AppleAPSDevice, error) {
	r.apsCalls++
	return r.stubRuntimeGovRepo.GetAppleAPSDevice(ctx, id)
}

func (r *selfHealAwareRuntimeGovRepo) GetAccountSelfHealState(context.Context, int64) (string, error) {
	r.selfHealReadCalls++
	return r.selfHealState, nil
}

func TestRuntimeJobBusinessSnapshotManualRequiredIsolation(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	base := &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 15, Email: "rt15@icloud.com", Enabled: true},
		native:          domain.NativeSession{AccountID: 15, Status: "authenticated", SessionCiphertext: "cipher"},
		aps:             store.AppleAPSDevice{AccountID: 15, Enabled: false},
	}
	repo := &selfHealAwareRuntimeGovRepo{
		stubRuntimeGovRepo: base,
		selfHealState:      "manual_required",
	}
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()
	rt := &runtimeState{
		service:  svc,
		repo:     repo,
		ownerID:  "node-1",
		now:      func() time.Time { return now },
		accounts: make(map[int64]*runtimeAccount),
		budgets:  newRuntimeBudgets(),
	}
	acct := &runtimeAccount{
		account:  repo.account,
		lease:    store.AccountRuntimeLease{AccountID: 15, OwnerEpoch: 1},
		ctx:      context.Background(),
		stopAt:   now.Add(time.Hour),
		restored: true,
		op:       make(chan struct{}, 1),
	}

	// 1. manual_required skips RuntimeJobBusinessSnapshot without touching RefreshFamilyStatus.
	if err := rt.executeJob(context.Background(), acct, RuntimeJobBusinessSnapshot); err != nil {
		t.Fatalf("manual_required business snapshot should skip cleanly, got %v", err)
	}
	if repo.selfHealReadCalls != 1 || repo.getAccountCalls != 0 {
		t.Fatalf("expected self-heal check without RefreshFamilyStatus, selfHealReads=%d getAccountCalls=%d", repo.selfHealReadCalls, repo.getAccountCalls)
	}

	// 2. manual_required MUST NOT block RuntimeJobAPSHeartbeat or RuntimeJobNativeRenewal.
	if err := rt.executeJob(context.Background(), acct, RuntimeJobAPSHeartbeat); err != nil {
		t.Fatalf("APS heartbeat must remain unblocked under manual_required, got %v", err)
	}
	if repo.apsCalls == 0 {
		t.Fatal("expected RuntimeJobAPSHeartbeat to query APS device under manual_required")
	}
	if err := rt.executeJob(context.Background(), acct, RuntimeJobNativeRenewal); err == nil {
		// MaintainNativeSession reaches native renewal path (fails only because cipher is nil in stub, proving it wasn't skipped).
		t.Fatal("expected RuntimeJobNativeRenewal to enter MaintainNativeSession rather than skipping")
	}

	// 3. quarantined and healthy do NOT skip RuntimeJobBusinessSnapshot (only manual_required skips);
	//    both proceed into RefreshFamilyStatus and return ErrAnisetteNotConfigured in this stub.
	for _, state := range []string{"quarantined", "healthy"} {
		repo.selfHealState = state
		if err := rt.executeJob(context.Background(), acct, RuntimeJobBusinessSnapshot); !errors.Is(err, ErrAnisetteNotConfigured) {
			t.Fatalf("state=%s must enter RefreshFamilyStatus instead of skipping, got %v", state, err)
		}
	}
}

func TestRuntimeDiscoveryAdaptiveIdleBackoffAndProviderCheck(t *testing.T) {
	// 1. nativeProviderConfigured covers sidecar, sidecarPool, and AnisetteServers.
	if (&Service{}).nativeProviderConfigured() {
		t.Fatal("empty service must not report nativeProviderConfigured")
	}
	if !(&Service{sidecar: &applenative.DeviceSidecarClient{}}).nativeProviderConfigured() {
		t.Fatal("sidecar != nil must report nativeProviderConfigured")
	}
	if !(&Service{sidecarPool: &applenative.DeviceSidecarPool{}}).nativeProviderConfigured() {
		t.Fatal("sidecarPool != nil must report nativeProviderConfigured")
	}
	if !(&Service{cfg: config.Config{AnisetteServers: []string{"http://anisette.local"}}}).nativeProviderConfigured() {
		t.Fatal("AnisetteServers configured must report nativeProviderConfigured")
	}

	// 2. Empty DB + no native provider + 0 active accounts backs off from 30s to ~10m (8.5m..11.5m).
	idleSvc := &Service{}
	idleRT := &runtimeState{
		service:  idleSvc,
		accounts: make(map[int64]*runtimeAccount),
	}
	for i := 0; i < 32; i++ {
		d := idleRT.discoveryInterval(0, true)
		if d < 8*time.Minute+30*time.Second || d > 11*time.Minute+30*time.Second {
			t.Fatalf("idle discoveryInterval(0, true) = %v, want [8m30s, 11m30s]", d)
		}
	}

	// 3. Any provider configured (including sidecarPool), non-zero discovered, active accounts,
	//    or failed discover stays on the ~30s cadence (25.5s..34.5s).
	assertNormal := func(label string, rt *runtimeState, discovered int, ok bool) {
		t.Helper()
		for i := 0; i < 16; i++ {
			d := rt.discoveryInterval(discovered, ok)
			if d < 25*time.Second || d > 35*time.Second {
				t.Fatalf("%s discoveryInterval(%d, %v) = %v, want [25s, 35s]", label, discovered, ok, d)
			}
		}
	}
	assertNormal("discover error", idleRT, 0, false)
	assertNormal("discovered>0", idleRT, 1, true)
	idleRT.accounts[1] = &runtimeAccount{}
	assertNormal("active account", idleRT, 0, true)
	delete(idleRT.accounts, 1)
	idleSvc.sidecarPool = &applenative.DeviceSidecarPool{}
	assertNormal("sidecarPool configured", idleRT, 0, true)
}
