package applefamily

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type runtimeScheduleStub struct {
	scheduledRuntimeRepository
	next              time.Time
	queries, renewals int
	batch             []store.AccountLeaseRenewal
	until             time.Time
	err               error
}

func (s *runtimeScheduleStub) NextAccountJobAt(_ context.Context, ids []int64) (time.Time, error) {
	s.queries++
	return s.next, s.err
}

func (s *runtimeScheduleStub) RenewAccountLeasesBatch(_ context.Context, _ string, batch []store.AccountLeaseRenewal, _ time.Duration) (map[int64]time.Time, error) {
	s.renewals++
	s.batch = batch
	return map[int64]time.Time{1: s.until}, s.err
}

func TestRuntimeBatchRenewAndJobWake(t *testing.T) {
	now := time.Now()
	scheduler := &runtimeScheduleStub{until: now.Add(time.Minute)}
	r := &runtimeState{scheduler: scheduler, ctx: t.Context(), now: func() time.Time { return now }, jobWake: make(chan struct{}, 1), slots: make(chan struct{}, 1), accounts: map[int64]*runtimeAccount{}}
	r.wakeJobs()
	r.wakeJobs()
	if len(r.jobWake) != 1 || r.nextJobDelay() != 30*time.Second || scheduler.queries != 0 {
		t.Fatal("idle scheduler polled or lost wake")
	}
	for id := int64(1); id <= 2; id++ {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		a := &runtimeAccount{ctx: ctx, cancel: cancel, op: make(chan struct{}, 1), lease: store.AccountRuntimeLease{AccountID: id, OwnerEpoch: 4}, renewal: store.AccountLeaseRenewal{ID: id, Epoch: 4}, stopAt: now.Add(time.Second), stopTimer: time.AfterFunc(time.Hour, cancel)}
		a.op <- struct{}{}
		r.accounts[id] = a
		t.Cleanup(func() { a.stopTimer.Stop() })
	}
	for _, delay := range []time.Duration{0, 700 * time.Millisecond, time.Hour} {
		scheduler.next = now.Add(delay)
		if got := r.nextJobDelay(); got != min(delay, 30*time.Second) {
			t.Fatalf("delay %s got %s", delay, got)
		}
	}
	scheduler.err = context.DeadlineExceeded
	r.renewLeases()
	if !r.accounts[1].stopAt.Equal(now.Add(time.Second)) {
		t.Fatal("deadline extended on error")
	}
	scheduler.err = nil
	r.renewLeases()
	if scheduler.renewals != 2 || len(scheduler.batch) != 2 || !r.accounts[1].stopAt.Equal(now.Add(45*time.Second)) || r.accounts[2].ctx.Err() == nil {
		t.Fatal("invalid renewed or missing lease handling")
	}
}

func TestRuntimeRenewalDeadline(t *testing.T) {
	now := time.Unix(1800000000, 0)
	token := func(d time.Duration) string {
		return "a." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, now.Add(d).Unix()))) + ".b"
	}
	short := make(map[time.Duration]bool)
	for range 20 {
		got := nativeRenewalDelay(now, 30*time.Minute, 1, token(3*time.Hour), token(45*time.Minute))
		if got < 15*time.Minute || got > 18*time.Minute {
			t.Fatal(got)
		}
		short[got] = true
	}
	if len(short) < 2 {
		t.Fatal("short expiry did not jitter")
	}
	if got := nativeRenewalDelay(now, 30*time.Minute, 1, token(time.Minute)); got != 0 {
		t.Fatal(got)
	}
}

type runtimeDemandRepo struct {
	*stubRuntimeGovRepo
	organizer bool
}

func (s *runtimeDemandRepo) GetFamilySnapshot(context.Context, int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{Organizer: s.organizer}, nil
}
func (s *runtimeDemandRepo) GetAppleStoreSession(context.Context, int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func TestRuntimeSeedByDemand(t *testing.T) {
	now := time.Now()
	repo := &runtimeDemandRepo{stubRuntimeGovRepo: &stubRuntimeGovRepo{fakeAntiBanRepo: newFakeAntiBanRepo(), account: domain.Account{ID: 1, Enabled: true}, aps: store.AppleAPSDevice{Enabled: true, CertNotAfter: now.Add(time.Hour)}}}
	r := &runtimeState{service: &Service{repo: repo}, repo: repo, now: func() time.Time { return now }}
	a := &runtimeAccount{account: repo.account, ctx: t.Context(), lease: store.AccountRuntimeLease{AccountID: 1}}
	if err := r.seedJobs(a); err != nil {
		t.Fatal(err)
	}
	for _, j := range repo.seeded {
		if j.JobType == RuntimeJobNativeRenewal || j.JobType == RuntimeJobBusinessSnapshot {
			t.Fatal(j.JobType)
		}
	}
	repo.organizer = true
	repo.native = domain.NativeSession{Status: "authenticated", SessionCiphertext: "opaque"}
	r.planGeneration = 2
	repo.seeded = nil
	if err := r.seedJobs(a); err != nil {
		t.Fatal(err)
	}
	seen := map[string]time.Time{}
	for _, j := range repo.seeded {
		seen[j.JobType] = j.NextRunAt
	}
	if d := seen[RuntimeJobNativeRenewal].Sub(now); d < 270*time.Minute || d > 450*time.Minute || seen[RuntimeJobBusinessSnapshot].IsZero() {
		t.Fatal(seen)
	}
	for kind, want := range map[string]time.Duration{RuntimeJobAPSHeartbeat: 10 * time.Minute, RuntimeJobBusinessSnapshot: 2 * time.Hour} {
		if plan, ok := runtimePlan(kind); !ok || plan.interval != want {
			t.Fatal(kind)
		}
	}
}

func TestRuntimeInvalidateAccountSeedReseedsMissingJobs(t *testing.T) {
	now := time.Now()
	repo := &runtimeDemandRepo{stubRuntimeGovRepo: &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 1, Enabled: true},
		aps:             store.AppleAPSDevice{Enabled: true, CertNotAfter: now.Add(time.Hour)},
	}}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	r := &runtimeState{
		service:  svc,
		repo:     repo,
		now:      func() time.Time { return now },
		jobWake:  make(chan struct{}, 1),
		accounts: make(map[int64]*runtimeAccount),
	}
	svc.runtime = r
	a := &runtimeAccount{
		account: repo.account,
		ctx:     t.Context(),
		lease:   store.AccountRuntimeLease{AccountID: 1},
		stopAt:  now.Add(time.Hour),
	}
	r.accounts[1] = a

	if err := r.seedJobs(a); err != nil {
		t.Fatal(err)
	}
	for _, j := range repo.seeded {
		if j.JobType == RuntimeJobNativeRenewal || j.JobType == RuntimeJobBusinessSnapshot {
			t.Fatalf("unexpected early job %s", j.JobType)
		}
	}

	// Simulate account authenticating and becoming family organizer WITHOUT
	// bumping global r.planGeneration: notifyRuntimePlanChanged must invalidate
	// the account's seed state so subsequent seedJobs schedules missing jobs.
	repo.organizer = true
	repo.native = domain.NativeSession{Status: "authenticated", SessionCiphertext: "opaque"}
	repo.seeded = nil
	svc.notifyRuntimePlanChanged(1)
	if err := r.seedJobs(a); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, j := range repo.seeded {
		seen[j.JobType] = true
	}
	if !seen[RuntimeJobNativeRenewal] || !seen[RuntimeJobBusinessSnapshot] {
		t.Fatalf("expected missing renewal and business_snapshot jobs after notifyRuntimePlanChanged, got %+v", seen)
	}
}

func TestNativeTokensNearExpiryDetection(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	makeJWT := func(d time.Duration) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, now.Add(d).Unix()))) + ".s"
	}
	cipher, err := secure.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	acc := domain.Account{ID: 7, Email: "u@icloud.com", AppleLoginID: "u@icloud.com"}

	famCiphertext, err := cipher.EncryptNativeSession(acc.ID, domain.NativeSessionSecrets{
		AppleID:      acc.AppleLoginID,
		ADSID:        "adsid-1",
		DSID:         "1",
		MMEAuthToken: makeJWT(4 * time.Hour),
		GSTokens:     map[string]string{applenative.TokenFamily: makeJWT(10 * time.Minute)},
	}, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession family near: %v", err)
	}
	svc := &Service{now: func() time.Time { return now }, cipher: cipher}
	mmeNear, famNear := svc.nativeTokensNearExpiry(acc, domain.NativeSession{AccountID: 7, Status: "authenticated", SessionCiphertext: famCiphertext}, nativeRenewalLeadWindow)
	if mmeNear || !famNear {
		t.Fatalf("expected family-only near expiry, got mme=%v family=%v", mmeNear, famNear)
	}

	mmeCiphertext, err := cipher.EncryptNativeSession(acc.ID, domain.NativeSessionSecrets{
		AppleID:      acc.AppleLoginID,
		ADSID:        "adsid-1",
		DSID:         "1",
		MMEAuthToken: makeJWT(5 * time.Minute),
		GSTokens:     map[string]string{applenative.TokenFamily: makeJWT(4 * time.Hour)},
	}, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession mme near: %v", err)
	}
	mmeNear, famNear = svc.nativeTokensNearExpiry(acc, domain.NativeSession{AccountID: 7, Status: "authenticated", SessionCiphertext: mmeCiphertext}, nativeRenewalLeadWindow)
	if !mmeNear || famNear {
		t.Fatalf("expected MME near expiry, got mme=%v family=%v", mmeNear, famNear)
	}
}

func TestRuntimeReseedDirtyAccountsBeforeNextJobDelay(t *testing.T) {
	now := time.Now()
	repo := &runtimeDemandRepo{stubRuntimeGovRepo: &stubRuntimeGovRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         domain.Account{ID: 1, Enabled: true},
		aps:             store.AppleAPSDevice{Enabled: true, CertNotAfter: now.Add(time.Hour)},
	}}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	r := &runtimeState{
		service:  svc,
		repo:     repo,
		now:      func() time.Time { return now },
		jobWake:  make(chan struct{}, 1),
		accounts: make(map[int64]*runtimeAccount),
	}
	svc.runtime = r
	a := &runtimeAccount{
		account: repo.account,
		ctx:     t.Context(),
		lease:   store.AccountRuntimeLease{AccountID: 1},
		stopAt:  now.Add(time.Hour),
	}
	r.accounts[1] = a

	if err := r.seedJobs(a); err != nil {
		t.Fatal(err)
	}
	repo.seeded = nil
	repo.native = domain.NativeSession{Status: "authenticated", SessionCiphertext: "opaque"}
	svc.notifyRuntimePlanChanged(1)
	// Even with no currently due jobs, reseedDirtyAccounts runs before nextJobDelay on wake.
	r.reseedDirtyAccounts()
	foundRenewal := false
	for _, j := range repo.seeded {
		if j.JobType == RuntimeJobNativeRenewal {
			foundRenewal = true
		}
	}
	if !foundRenewal {
		t.Fatalf("expected reseedDirtyAccounts to schedule native_session_renewal, got %+v", repo.seeded)
	}
	// Second call must be a zero-DB no-op once planDirty is cleared.
	repo.seeded = nil
	r.reseedDirtyAccounts()
	if len(repo.seeded) != 0 {
		t.Fatalf("expected zero reseed on clean account, got %d", len(repo.seeded))
	}
}

type subtokenChangeRecoveryRepo struct {
	*stubRuntimeGovRepo
}

func (r *subtokenChangeRecoveryRepo) GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error) {
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}
func (r *subtokenChangeRecoveryRepo) GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, store.ErrNotFound
}
func (r *subtokenChangeRecoveryRepo) CompareAndSwapNativeSessionForDevice(context.Context, string, string, int, int64, domain.NativeSession, int64) error {
	return nil
}

func TestRecoverNativeSessionSkipSubtokenRejectsSubtokenOnlyChange(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	makeJWT := func(d time.Duration) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, now.Add(d).Unix()))) + ".s"
	}
	cipher, err := secure.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	acc := domain.Account{ID: 7, Email: "u@icloud.com", AppleLoginID: "u@icloud.com", Enabled: true}
	oldBox, err := cipher.EncryptNativeSession(acc.ID, domain.NativeSessionSecrets{
		AppleID:      acc.AppleLoginID,
		ADSID:        "adsid-1",
		DSID:         "1",
		MMEAuthToken: makeJWT(5 * time.Minute),
		GSTokens:     map[string]string{applenative.TokenFamily: makeJWT(2 * time.Hour)},
	}, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession old: %v", err)
	}
	// Concurrent foreground request only refreshed the Family subtoken; MME is still near expiry.
	subtokenOnlyBox, err := cipher.EncryptNativeSession(acc.ID, domain.NativeSessionSecrets{
		AppleID:      acc.AppleLoginID,
		ADSID:        "adsid-1",
		DSID:         "1",
		MMEAuthToken: makeJWT(5 * time.Minute),
		GSTokens:     map[string]string{applenative.TokenFamily: makeJWT(6 * time.Hour)},
	}, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession subtokenOnly: %v", err)
	}
	// Full renewal refreshed MME token far beyond the lead window.
	freshMMEBox, err := cipher.EncryptNativeSession(acc.ID, domain.NativeSessionSecrets{
		AppleID:      acc.AppleLoginID,
		ADSID:        "adsid-1",
		DSID:         "1",
		MMEAuthToken: makeJWT(6 * time.Hour),
		GSTokens:     map[string]string{applenative.TokenFamily: makeJWT(6 * time.Hour)},
	}, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession freshMME: %v", err)
	}

	repo := &subtokenChangeRecoveryRepo{
		stubRuntimeGovRepo: &stubRuntimeGovRepo{
			fakeAntiBanRepo: newFakeAntiBanRepo(),
			account:         acc,
			native:          domain.NativeSession{AccountID: acc.ID, Status: "authenticated", SessionCiphertext: subtokenOnlyBox},
		},
	}
	coord := newChallengeCoordinator()
	t.Cleanup(coord.cancel)
	svc := &Service{repo: repo, cipher: cipher, coordinator: coord, now: func() time.Time { return now }}

	if err := svc.recoverNativeSessionWithOptions(t.Context(), acc.ID, oldBox, true); err != store.ErrNativeAccountChanged {
		t.Fatalf("expected ErrNativeAccountChanged when only subtoken changed while MME still near expiry, got %v", err)
	}

	repo.native.SessionCiphertext = freshMMEBox
	if err := svc.recoverNativeSessionWithOptions(t.Context(), acc.ID, oldBox, true); err != nil {
		t.Fatalf("expected nil when concurrent refresh already renewed MME token, got %v", err)
	}
}
