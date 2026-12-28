package applefamily

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type rc16RiskRepo struct {
	*fakeAntiBanRepo
	calls int
	locks int
}

func (r *rc16RiskRepo) LockAccountAndSyncSessions(ctx context.Context, state domain.AccountRiskState) (bool, error) {
	r.locks++
	return true, r.UpsertAccountRiskState(ctx, state)
}
func (r *rc16RiskRepo) ReconcileLockedAccountSessions(context.Context) ([]int64, error) {
	r.calls++
	if r.calls == 1 {
		return nil, errors.New("transient")
	}
	return []int64{91}, nil
}

func TestRC16WorkerLockAndReadiness(t *testing.T) {
	repo := &rc16RiskRepo{fakeAntiBanRepo: newFakeAntiBanRepo()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	worker := &apsWorker{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	svc := &Service{repo: repo, now: time.Now, apsWorkers: map[int64]*apsWorker{91: worker}}
	hooks := make(chan int64, 2)
	svc.SetAccountLockedHook(func(id int64) { hooks <- id })
	returned := make(chan struct{})
	go func() {
		svc.RecordAccountRiskOutcome(ctx, domain.Account{ID: 91}, "", applenative.ErrAccountLocked)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		close(worker.done)
		t.Fatal("worker waiting for itself")
	}
	close(worker.done)
	if ctx.Err() == nil || svc.apsWorkers[91] != nil || repo.locks != 1 {
		t.Fatal("worker still attached or lock not persisted")
	}
	select {
	case id := <-hooks:
		if id != 91 {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("missing eviction")
	}
	info, err := svc.GetAccountReadiness(context.Background(), 91)
	if err != nil || !info.AccountLocked || info.LifecycleState != "locked" || info.RepairPlan == nil || len(info.RepairPlan) != 0 || len(info.Capabilities) != 8 {
		t.Fatalf("readiness: %+v %v", info, err)
	}
	for _, cap := range info.Capabilities {
		if cap.Status != "locked" || cap.Detail != domain.LockedAccountMessage {
			t.Fatal(cap)
		}
	}
	status, err := svc.GetAccountNativeStatus(context.Background(), 91)
	if err != nil || status.Status != "locked" || !status.AccountLocked {
		t.Fatal(status, err)
	}
	svc.antiBan.backgroundWG.Wait()
}

func TestRC16ReconcileRetries(t *testing.T) {
	repo := &rc16RiskRepo{fakeAntiBanRepo: newFakeAntiBanRepo()}
	svc := &Service{repo: repo, now: time.Now}
	ctx := context.Background()
	if svc.ReconcileLockedAccounts(ctx) == nil {
		t.Fatal("expected first failure")
	}
	if svc.ReconcileLockedAccounts(ctx) != nil || svc.ReconcileLockedAccounts(ctx) != nil || repo.calls != 2 {
		t.Fatal(repo.calls)
	}
}

func TestRC16LockedAccountSkipsSeedJobsAndUnfreezeReinvalidatesPlan(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	repo := &batch2RuntimeTestRepo{
		stubRuntimeGovRepo: &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         domain.Account{ID: 91, Email: "locked@example.invalid", Enabled: true},
			native:          domain.NativeSession{AccountID: 91, Status: "locked"},
		},
	}
	repo.riskStates[91] = domain.AccountRiskState{
		AccountID:  91,
		State:      domain.RiskStateFrozenLocked,
		ReasonCode: "APPLE_ACCOUNT_LOCKED",
		UpdatedAt:  now,
	}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	r := &runtimeState{
		service:        svc,
		repo:           repo,
		ownerID:        "node-1",
		now:            func() time.Time { return now },
		planGeneration: 1,
		accounts:       map[int64]*runtimeAccount{},
		states:         map[int64]string{},
		stateTimes:     map[int64]time.Time{},
		jobWake:        make(chan struct{}, 1),
	}
	svc.runtime = r
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	acct := &runtimeAccount{
		account: repo.account,
		lease:   store.AccountRuntimeLease{AccountID: 91, OwnerID: "node-1", OwnerEpoch: 2, LeaseUntil: now.Add(time.Minute)},
		group:   "direct",
		ctx:     ctx,
		cancel:  cancel,
		stopAt:  now.Add(time.Hour),
	}
	r.accounts[91] = acct

	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs on locked account: %v", err)
	}
	if len(repo.seededJobs) != 0 || acct.seededPlanGeneration != 1 || !acct.seededWhileLocked {
		t.Fatalf("expected locked account to skip seeding without writing jobs, got seeded=%d gen=%d whileLocked=%v", len(repo.seededJobs), acct.seededPlanGeneration, acct.seededWhileLocked)
	}

	// Simulate cross-instance unfreeze: risk state cleared in DB without local UnfreezeAccountRisk call.
	delete(repo.riskStates, 91)
	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs after cross-instance unfreeze: %v", err)
	}
	if len(repo.seededJobs) == 0 || acct.seededWhileLocked || acct.seededPlanGeneration != 1 {
		t.Fatalf("expected cross-instance unfreeze to reseed jobs, got seeded=%d whileLocked=%v gen=%d", len(repo.seededJobs), acct.seededWhileLocked, acct.seededPlanGeneration)
	}

	// Re-lock and verify local UnfreezeAccountRisk still invalidates immediately.
	repo.seededJobs = nil
	acct.planDirty = true
	repo.riskStates[91] = domain.AccountRiskState{
		AccountID:  91,
		State:      domain.RiskStateFrozenLocked,
		ReasonCode: "APPLE_ACCOUNT_LOCKED",
		UpdatedAt:  now,
	}
	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("re-lock seedJobs: %v", err)
	}
	if err := svc.UnfreezeAccountRisk(ctx, 91); err != nil {
		t.Fatalf("UnfreezeAccountRisk: %v", err)
	}
	if !acct.planDirty || acct.seededPlanGeneration != 0 {
		t.Fatalf("expected UnfreezeAccountRisk to invalidate runtime seed plan, got planDirty=%v gen=%d", acct.planDirty, acct.seededPlanGeneration)
	}
	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs after local unfreeze: %v", err)
	}
	if len(repo.seededJobs) == 0 || acct.seededWhileLocked {
		t.Fatal("expected unlocked account to seed runtime jobs after local unfreeze")
	}
}

type rc16CrossInstanceRepo struct {
	*batch2RuntimeTestRepo
}

func (r *rc16CrossInstanceRepo) ListHealthyAccountRiskUpdatedAt(_ context.Context, ids []int64) (map[int64]time.Time, error) {
	out := make(map[int64]time.Time)
	for _, id := range ids {
		if st, ok := r.riskStates[id]; ok && st.State == domain.RiskStateHealthy && !st.UpdatedAt.IsZero() {
			out[id] = st.UpdatedAt.UTC()
		}
	}
	return out, nil
}

func TestRC16CrossInstanceUnfreezeInvalidatesHealthySeededAccount(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 40, 0, 0, time.UTC)
	repo := &rc16CrossInstanceRepo{
		batch2RuntimeTestRepo: &batch2RuntimeTestRepo{
			stubRuntimeGovRepo: &stubRuntimeGovRepo{
				fakeAntiBanRepo: newFakeAntiBanRepo(),
				account:         domain.Account{ID: 91, Email: "healthy@example.invalid", Enabled: true},
				native:          domain.NativeSession{AccountID: 91, Status: "authenticated", SessionCiphertext: "ans1.ok"},
			},
		},
	}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &runtimeState{
		service:        svc,
		repo:           repo,
		ownerID:        "node-a",
		ctx:            ctx,
		now:            func() time.Time { return now },
		planGeneration: 1,
		accounts:       map[int64]*runtimeAccount{},
		states:         map[int64]string{},
		stateTimes:     map[int64]time.Time{},
		jobWake:        make(chan struct{}, 1),
	}
	acct := &runtimeAccount{
		account: repo.account,
		lease:   store.AccountRuntimeLease{AccountID: 91, OwnerID: "node-a", OwnerEpoch: 2, LeaseUntil: now.Add(time.Minute)},
		group:   "direct",
		ctx:     ctx,
		cancel:  cancel,
		stopAt:  now.Add(time.Hour),
	}
	r.accounts[91] = acct

	// Step 1: Node A seeds while account is healthy (seededWhileLocked stays false).
	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("initial healthy seedJobs: %v", err)
	}
	if len(repo.seededJobs) == 0 || acct.seededWhileLocked {
		t.Fatalf("expected healthy seed, seeded=%d whileLocked=%v", len(repo.seededJobs), acct.seededWhileLocked)
	}
	repo.seededJobs = nil

	// Step 2: Node B locks and then unfreezes account #91 without Node A running any in-flight job.
	unfrozenAt := now.Add(5 * time.Second)
	repo.riskStates[91] = domain.AccountRiskState{
		AccountID: 91,
		State:     domain.RiskStateHealthy,
		UpdatedAt: unfrozenAt,
	}

	// Step 3: Node A's discovery tick detects the persisted monotonic unfreeze timestamp and reseeds.
	r.syncCrossInstanceUnfreezes()
	if !acct.planDirty || acct.seededPlanGeneration != 0 {
		t.Fatalf("expected syncCrossInstanceUnfreezes to mark planDirty, planDirty=%v gen=%d", acct.planDirty, acct.seededPlanGeneration)
	}
	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("reseed after cross-instance unfreeze: %v", err)
	}
	if len(repo.seededJobs) == 0 || !acct.seededRiskUpdatedAt.Equal(unfrozenAt) {
		t.Fatalf("expected full reseed consuming unfrozenAt, seeded=%d recorded=%v", len(repo.seededJobs), acct.seededRiskUpdatedAt)
	}

	// Step 4: Subsequent discovery tick does NOT spuriously re-invalidate the already-consumed timestamp.
	repo.seededJobs = nil
	r.syncCrossInstanceUnfreezes()
	if acct.planDirty || acct.seededPlanGeneration != 1 {
		t.Fatalf("expected consumed unfreeze timestamp to be a no-op, planDirty=%v gen=%d", acct.planDirty, acct.seededPlanGeneration)
	}
}

type rc16LockedCancelHookRepo struct {
	*batch2RuntimeTestRepo
	onFinish func(status string)
}

func (r *rc16LockedCancelHookRepo) FinishAccountJob(ctx context.Context, lease store.AccountRuntimeLease, job store.AccountJob, status, resultJSON string) error {
	if r.onFinish != nil {
		r.onFinish(status)
	}
	return r.batch2RuntimeTestRepo.FinishAccountJob(ctx, lease, job, status, resultJSON)
}

func TestRC16FinishJobLockedInvalidatesSeedAfterCancel(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 50, 0, 0, time.UTC)
	unfrozenAt := now.Add(2 * time.Second)
	baseRepo := &batch2RuntimeTestRepo{
		stubRuntimeGovRepo: &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         domain.Account{ID: 91, Email: "race@example.invalid", Enabled: true},
			native:          domain.NativeSession{AccountID: 91, Status: "authenticated", SessionCiphertext: "ans1.ok"},
		},
	}
	var hookRepo *rc16LockedCancelHookRepo
	svc := &Service{repo: baseRepo, now: func() time.Time { return now }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &runtimeState{
		service:        svc,
		ownerID:        "node-a",
		ctx:            ctx,
		now:            func() time.Time { return now },
		planGeneration: 1,
		accounts:       map[int64]*runtimeAccount{},
		states:         map[int64]string{},
		stateTimes:     map[int64]time.Time{},
		jobWake:        make(chan struct{}, 1),
	}
	acct := &runtimeAccount{
		account:              baseRepo.account,
		lease:                store.AccountRuntimeLease{AccountID: 91, OwnerID: "node-a", OwnerEpoch: 2, LeaseUntil: now.Add(time.Minute)},
		group:                "direct",
		ctx:                  ctx,
		cancel:               cancel,
		stopAt:               now.Add(time.Hour),
		seededPlanGeneration: 1,
		seededRiskUpdatedAt:  unfrozenAt,
	}
	r.accounts[91] = acct

	sawFinish := false
	hookRepo = &rc16LockedCancelHookRepo{
		batch2RuntimeTestRepo: baseRepo,
		onFinish: func(status string) {
			sawFinish = true
			if status != "cancelled" {
				t.Errorf("expected cancelled status, got %q", status)
			}
			// Must NOT mark seededWhileLocked before cancellation commits.
			if acct.seededWhileLocked {
				t.Errorf("seededWhileLocked must not be set before FinishAccountJob commits")
			}
			// Simulate concurrent cross-instance unfreeze already committed and timestamp consumed.
			baseRepo.riskStates[91] = domain.AccountRiskState{
				AccountID: 91,
				State:     domain.RiskStateHealthy,
				UpdatedAt: unfrozenAt,
			}
		},
	}
	svc.repo = hookRepo
	r.repo = hookRepo

	job := store.AccountJob{
		ID:        "job-periodic-91",
		AccountID: 91,
		JobType:   RuntimeJobSessionRestore,
		DedupeKey: "runtime:91:session_restore",
	}
	lockedErr := accountRiskPausedError{locked: true}
	r.finishJobContext(ctx, acct, job, lockedErr, time.Hour)

	if !sawFinish {
		t.Fatal("expected FinishAccountJob to be invoked")
	}
	if !acct.planDirty || acct.seededPlanGeneration != 0 {
		t.Fatalf("expected post-cancel invalidateAccountSeed to mark planDirty=true gen=0, got planDirty=%v gen=%d", acct.planDirty, acct.seededPlanGeneration)
	}
	select {
	case <-r.jobWake:
	default:
		t.Fatal("expected jobWake signal after post-cancel invalidateAccountSeed")
	}
	// Reseeding after cancellation must re-check risk state (now healthy) and reseed periodic session_restore.
	if err := r.seedJobs(acct); err != nil {
		t.Fatalf("seedJobs after post-cancel invalidation: %v", err)
	}
	foundPeriodic := false
	for _, seeded := range baseRepo.seededJobs {
		if seeded.DedupeKey == "runtime:91:session_restore" {
			foundPeriodic = true
			break
		}
	}
	if !foundPeriodic {
		t.Fatalf("expected periodic session_restore to be reseeded after concurrent unfreeze, got %+v", baseRepo.seededJobs)
	}
}
