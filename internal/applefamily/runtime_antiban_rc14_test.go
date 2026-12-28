package applefamily

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

func TestRuntimeRenewalSpreadAndJitter(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for id := int64(1); id <= 20; id++ {
		var first time.Duration
		var varied bool
		for range 16 {
			d := nativeRenewalDelay(now, 30*time.Minute, id, "opaque")
			if d < 270*time.Minute || d > 450*time.Minute {
				t.Fatalf("account %d: delay %v", id, d)
			}
			// These two IDs have disjoint phase windows even at maximum jitter.
			if id == 7 && d >= 6*time.Hour || id == 16 && d <= 6*time.Hour {
				t.Fatalf("account %d lost its renewal phase: %v", id, d)
			}
			if first == 0 {
				first = d
			}
			varied = varied || first != d
		}
		if !varied {
			t.Fatalf("account %d has a fixed renewal time", id)
		}
	}
}

type rc14StartupRepo struct {
	*batch2RuntimeTestRepo
	spreads         int
	kind            string
	window, spacing time.Duration
	threshold       int
}

func (r *rc14StartupRepo) SpreadClusteredRuntimeJobs(_ context.Context, kind string, window time.Duration, threshold int, spacing time.Duration) (int, error) {
	r.spreads++
	r.kind, r.window, r.threshold, r.spacing = kind, window, threshold, spacing
	return 20, nil
}

func (*rc14StartupRepo) CleanupStaleAccountLeases(context.Context, string) error { return nil }
func (*rc14StartupRepo) ListRuntimeDeviceAccountIDs(context.Context, int, int) ([]int64, error) {
	return nil, nil
}

func TestRuntimeSpreadOnStartup(t *testing.T) {
	repo := &rc14StartupRepo{batch2RuntimeTestRepo: &batch2RuntimeTestRepo{}}
	s := &Service{repo: repo}
	if err := s.StartRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.stopRuntime()
	if repo.spreads != 1 || repo.kind != RuntimeJobNativeRenewal || repo.window != 10*time.Minute || repo.threshold != 3 || repo.spacing != 8*time.Minute {
		t.Fatalf("unexpected startup spread: %+v", repo)
	}
}

type rc14JobRepo struct {
	*batch2RuntimeTestRepo
	cooldowns          int
	rescheduled        int
	lastRescheduleAt   time.Time
	lastRescheduleCode string
	next               time.Time
	code, message      string
	nativeRead         func(context.Context) error
	upserts            int
	auditMu            sync.Mutex
	audits             []domain.AuditLog
}

func (r *rc14JobRepo) RescheduleRuntimeJob(ctx context.Context, lease store.AccountRuntimeLease, job store.AccountJob, next time.Time, code, msg string) error {
	r.rescheduled++
	r.lastRescheduleAt = next
	r.lastRescheduleCode = code
	return r.batch2RuntimeTestRepo.RescheduleRuntimeJob(ctx, lease, job, next, code, msg)
}

func (r *rc14JobRepo) FailRuntimeJobCooldown(_ context.Context, lease store.AccountRuntimeLease, job store.AccountJob, next time.Time, code, msg string) error {
	if job.JobType != RuntimeJobDeviceRegistration || job.AccountID != lease.AccountID || job.LastErrorCode != code || job.LastErrorMessage != msg {
		return errors.New("unexpected cooldown parameters")
	}
	r.cooldowns++
	r.next, r.code, r.message = next, code, msg
	return nil
}

func (r *rc14JobRepo) GetNativeSession(ctx context.Context, id int64) (domain.NativeSession, error) {
	if r.nativeRead != nil {
		return domain.NativeSession{}, r.nativeRead(ctx)
	}
	return r.batch2RuntimeTestRepo.GetNativeSession(ctx, id)
}

func (r *rc14JobRepo) UpsertAccountRiskState(ctx context.Context, state domain.AccountRiskState) error {
	r.upserts++
	return r.fakeAntiBanRepo.UpsertAccountRiskState(ctx, state)
}

func (r *rc14JobRepo) CreateAuditLog(_ context.Context, entry domain.AuditLog) (domain.AuditLog, error) {
	r.auditMu.Lock()
	defer r.auditMu.Unlock()
	r.audits = append(r.audits, entry)
	return entry, nil
}

func rc14JobFixture(t *testing.T) (*runtimeState, *runtimeAccount, *rc14JobRepo, store.AccountJob) {
	t.Helper()
	now := time.Now()
	cipher := newW1CTestCipher(t)
	account := testAccountWithProxy(t, 14, cipher, "http://rc14.invalid:8080", "", 1)
	lease := store.AccountRuntimeLease{AccountID: account.ID, OwnerID: "rc14", OwnerEpoch: 1, LeaseUntil: now.Add(time.Hour)}
	repo := &rc14JobRepo{batch2RuntimeTestRepo: &batch2RuntimeTestRepo{
		stubRuntimeGovRepo: &stubRuntimeGovRepo{fakeAntiBanRepo: newFakeAntiBanRepo(), account: account},
		leaseByAccount:     map[int64]store.AccountRuntimeLease{account.ID: lease},
	}}
	repo.aps = store.AppleAPSDevice{
		AccountID:        account.ID,
		Enabled:          true,
		DeviceRegistered: true,
		CertNotAfter:     now.Add(time.Hour),
	}
	s := &Service{repo: repo, cipher: cipher, now: func() time.Time { return now }}
	s.breaker = NewEgressBreakerWithOptions(s.now, EgressBreakerOptions{})
	t.Cleanup(s.stopEgressBreakerPersister)
	a := &runtimeAccount{account: account, lease: lease, ctx: t.Context(), stopAt: lease.LeaseUntil, restored: true}
	r := &runtimeState{service: s, repo: repo, now: s.now, ownerID: lease.OwnerID, budgets: newRuntimeBudgets(), accounts: map[int64]*runtimeAccount{account.ID: a}}
	job := store.AccountJob{AccountID: account.ID, JobType: RuntimeJobDeviceRegistration, OwnerEpoch: lease.OwnerEpoch, LockOwner: lease.OwnerID, LockUntil: now.Add(3 * time.Minute), Attempts: 1, MaxAttempts: 8}
	return r, a, repo, job
}

func TestRuntimeDeviceRegistrationTimeoutAndCooldown(t *testing.T) {
	r, a, repo, job := rc14JobFixture(t)
	ctx, cancel := r.jobContext(a, job)
	defer cancel()
	if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(r.now().Add(2*time.Minute)) {
		t.Fatalf("registration deadline: %v", deadline)
	}
	for _, sess := range []domain.NativeSession{{Status: "expired", SessionCiphertext: "old"}, {Status: "authenticated", SessionCiphertext: " "}} {
		repo.native = sess
		if err := r.executeJob(ctx, a, job.JobType); !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("missing authentication: %v", err)
		}
	}
	r.finishJob(a, job, applenative.ErrInvalidCredentials, time.Minute)
	if repo.cooldowns != 1 || repo.code == "" || repo.message == "" || !repo.next.Equal(r.now().Add(6*time.Hour)) {
		t.Fatalf("terminal registration: %d %q %v", repo.cooldowns, repo.code, repo.next)
	}
	job.Attempts = job.MaxAttempts
	r.finishJob(a, job, ErrAuthRequired, time.Minute)
	if repo.cooldowns != 2 || repo.code != "NATIVE_AUTH_REQUIRED" || !repo.next.Equal(r.now().Add(6*time.Hour)) || repo.retried != 0 {
		t.Fatalf("exhausted registration: %d %q %v", repo.cooldowns, repo.code, repo.next)
	}
	r.repo = repo.batch2RuntimeTestRepo
	r.finishJob(a, job, ErrAuthRequired, time.Minute)
	r.repo = repo
	job.JobType = RuntimeJobNativeRenewal
	r.finishJob(a, job, errors.New("transient"), time.Minute)
	if len(repo.finished) != 2 || repo.finished[0] != "failed" || repo.finished[1] != "cancelled" || repo.cooldowns != 2 {
		t.Fatalf("registration fallback and renewal: %v", repo.finished)
	}
}

func TestRuntimeAntiBanOneRiskAndRedactedAudit(t *testing.T) {
	r, a, repo, job := rc14JobFixture(t)
	s := r.service
	// Inject a nested permit at the registration read, using the actual job context.
	repo.nativeRead = func(ctx context.Context) error {
		if !errors.Is(netproxy.BackgroundManagementDeferred(ctx), errRuntimeRestorePending) || netproxy.ManualEgress(ctx) {
			t.Fatal("runtime did not switch to background pacing")
		}
		_, err := callAccountEgress(ctx, s, a.account, func(context.Context) (bool, error) {
			return false, fmt.Errorf("%s password=secret token=abc cookie=xyz DSID=1234: %w", a.account.Email, applenative.ErrAccountLocked)
		})
		return err
	}
	r.runJobWithPermitBudget(netproxy.WithManualEgress(t.Context()), a, job, nil, nil)
	s.RecordAccountRiskOutcome(t.Context(), domain.Account{ID: 15}, "private@example.invalid", applenative.ErrSignInRestricted)
	s.stopEgressBreakerPersister()
	if s.startGuardTask(func() {}) {
		t.Fatal("accepted work after shutdown")
	}
	id, err := s.egressIdentityForAccount(a.account)
	if err != nil {
		t.Fatal(err)
	}
	c := s.breaker.circuits[egressAccountKey(id.Fingerprint(), a.account.ID)]
	// When device_registration triggers permanent lock (ErrAccountLocked),
	// the job must be cancelled immediately rather than entering 6h cooldown or remaining pending.
	if c == nil || c.riskFailures != 1 || repo.upserts != 2 || repo.cooldowns != 0 || repo.rescheduled != 0 || len(repo.finished) != 1 || repo.finished[0] != "cancelled" || len(repo.audits) != 2 {
		t.Fatalf("risk accounting: circuit=%+v upserts=%d cooldowns=%d rescheduled=%d finished=%v audits=%d", c, repo.upserts, repo.cooldowns, repo.rescheduled, repo.finished, len(repo.audits))
	}
	// Temporary risk freeze (ErrSignInRestricted) must still reschedule beyond 12h rather than cancelling.
	// Use the same account #14 matching a.lease so the test reflects real Store lease fencing.
	tempUntil := r.now().Add(72 * time.Hour)
	repo.riskStates[a.account.ID] = domain.AccountRiskState{
		AccountID:   a.account.ID,
		State:       domain.RiskStateFrozenRestricted,
		ReasonCode:  "APPLE_RISK_BLOCKED",
		FrozenUntil: &tempUntil,
		UpdatedAt:   r.now(),
	}
	r.finishJob(a, store.AccountJob{
		ID:          "job-14-restricted",
		AccountID:   a.account.ID,
		JobType:     RuntimeJobDeviceRegistration,
		DedupeKey:   fmt.Sprintf("runtime:%d:device_registration", a.account.ID),
		OwnerEpoch:  a.lease.OwnerEpoch,
		MaxAttempts: 8,
	}, r.service.accountRiskPause(t.Context(), a.account.ID), time.Minute)
	if repo.rescheduled != 1 || repo.lastRescheduleCode != ErrAccountRiskFrozen.Error() || !repo.lastRescheduleAt.After(r.now().Add(12*time.Hour)) {
		t.Fatalf("expected long temporary risk freeze reschedule, got rescheduled=%d code=%q next=%v", repo.rescheduled, repo.lastRescheduleCode, repo.lastRescheduleAt)
	}
	want := map[string]string{"14": domain.RiskStateFrozenLocked, "15": domain.RiskStateFrozenRestricted}
	for _, entry := range repo.audits {
		if entry.Action != "antiban_risk_freeze" || entry.ResourceType != "account" || want[entry.ResourceID] == "" || entry.Result != want[entry.ResourceID] {
			t.Fatalf("unexpected audit %q for %q", entry.Action, entry.ResourceID)
		}
		delete(want, entry.ResourceID)
		var detail map[string]any
		if err := json.Unmarshal([]byte(entry.Detail), &detail); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"reason_code", "reason_detail", "egress_fingerprint", "region", "risk_score", "auto_disabled"} {
			if _, ok := detail[key]; !ok {
				t.Fatalf("missing audit field %s", key)
			}
		}
		for _, forbidden := range []string{"@", "password", "secret", "token", "cookie", "dsid", "rc14.invalid"} {
			if strings.Contains(strings.ToLower(entry.Detail), forbidden) {
				t.Fatalf("sensitive field in audit: %s", forbidden)
			}
		}
	}
}

func TestDeviceRegistrationHeartbeatRefreshAndNoReplay(t *testing.T) {
	key := bytes.Repeat([]byte{0x33}, 32)
	account := domain.Account{ID: 7, Email: "fixture@example.invalid", AppleLoginID: "fixture@example.invalid"}
	repo := &subtokenChangeRecoveryRepo{stubRuntimeGovRepo: &stubRuntimeGovRepo{fakeAntiBanRepo: newFakeAntiBanRepo(), account: account}}
	s := &Service{repo: repo, now: time.Now, cipher: newW1CTestCipher(t)}
	secrets := domain.NativeSessionSecrets{
		AppleID: account.AppleLoginID, ADSID: "fixture", DSID: "7", MMEAuthToken: "mme",
		GSAAppSession: &domain.NativeGSAAppSession{IdentityToken: "master", SessionKey: key, Ticket: []byte("ticket")},
	}
	// The fourth reply deliberately repeats the token rejected by the device.
	replies := [][]byte{
		sealBatch2AppTokenReply(t, key, applenative.TokenFamily, "family"),
		sealBatch2AppTokenReply(t, key, applenative.TokenICloud, "cloud"),
		sealBatch2AppTokenReply(t, key, applenative.TokenHeartbeat, "heartbeat"),
		sealBatch2AppTokenReply(t, key, applenative.TokenHeartbeat, "heartbeat"),
	}
	calls := 0
	client := applenative.NewGSAClient(w2aRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if calls >= len(replies) {
			return nil, errors.New("unexpected refresh")
		}
		body := replies[calls]
		calls++
		return &http.Response{StatusCode: http.StatusOK, Request: req, Header: http.Header{"Content-Type": {"text/x-xml-plist"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
	}), 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid", "X-Mme-Device-Id": "fixture"}, nil
	})
	defer client.Close()
	updated, err := s.tryRefreshNativeSubtokensInPermit(t.Context(), account, domain.NativeSession{Status: "authenticated"}, "old",
		domain.NativeDevice{HasAPSCredential: true}, store.DeviceGeneration{}, 0, &secrets, client, repo)
	if err != nil || !updated || calls != 3 || secrets.GSTokens[applenative.TokenHeartbeat] != "heartbeat" {
		t.Fatalf("heartbeat refresh: updated=%v calls=%d err=%v", updated, calls, err)
	}
	sent := 0
	err = s.withDeviceTokenPolicy(t.Context(), &familyConnection{account: account, secrets: secrets}, client, applenative.TokenHeartbeat, false, func(string) error {
		sent++
		return applenative.ErrDeviceIdentityRequired
	})
	if !errors.Is(err, applenative.ErrDeviceIdentityRequired) || calls != 4 || sent != 1 {
		t.Fatalf("same token: refresh calls=%d sends=%d err=%v", calls, sent, err)
	}
}

type rc14LeaseRepo struct {
	runtimeRepository
	ackErr         error
	acks, releases int
}

func (r *rc14LeaseRepo) AcknowledgeAccountLease(context.Context, store.AccountRuntimeLease) error {
	r.acks++
	return r.ackErr
}

func (r *rc14LeaseRepo) ReleaseAccountLease(context.Context, store.AccountRuntimeLease) error {
	r.releases++
	return store.ErrAccountLeaseLost
}

func TestRuntimeCleanupLostLease(t *testing.T) {
	for _, atAck := range []bool{true, false} {
		repo := &rc14LeaseRepo{}
		if atAck {
			repo.ackErr = fmt.Errorf("ack: %w", store.ErrAccountLeaseLost)
		}
		r := &runtimeState{repo: repo}
		err := r.closeThenRelease(t.Context(), &runtimeAccount{}, func(context.Context) error { return nil })
		if err != nil || repo.acks != 1 || atAck && repo.releases != 0 || !atAck && repo.releases != 1 {
			t.Fatalf("lost at ack=%v: acks=%d releases=%d err=%v", atAck, repo.acks, repo.releases, err)
		}
	}
}

type rc14BreakerRepo struct {
	*fakePhase2Repo
	deletedID int64
	sweptAt   time.Time
	retention time.Duration
}

func (r *rc14BreakerRepo) DeleteAccountEgressBreakerStates(_ context.Context, id int64) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deletedID = id
	delete(r.breakerStates, egressAccountKey("direct", id))
	return 1, nil
}

func (r *rc14BreakerRepo) DeleteOrphanAccountEgressBreakerStates(_ context.Context, now time.Time, retention time.Duration) (int64, error) {
	r.sweptAt, r.retention = now, retention
	return 1, nil
}

func TestBreakerRestoreAndDeletedAccountCleanup(t *testing.T) {
	now := time.Now().UTC()
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	repo := &rc14BreakerRepo{fakePhase2Repo: newFakePhase2Repo()}
	const key = "direct|acct:1"
	for _, row := range []domain.EgressBreakerPersistedState{
		{EgressKey: key, OpenUntil: &future},
		{EgressKey: "direct|acct:10", OpenUntil: &future},
		{EgressKey: "direct|acct:2", OpenUntil: &past, TrippedByRisk: true},
		{EgressKey: "direct|acct:3", UpdatedAt: now.Add(-8 * 24 * time.Hour), TrippedByRisk: true},
	} {
		repo.breakerStates[row.EgressKey] = row
	}
	s := &Service{repo: repo, now: func() time.Time { return now }}
	b := NewEgressBreakerWithOptions(s.now, EgressBreakerOptions{})
	s.breaker = b
	t.Cleanup(s.stopEgressBreakerPersister)
	n, err := s.RestoreEgressBreakerStates(t.Context())
	if err != nil || n != 2 || !repo.sweptAt.Equal(now) || repo.retention != 7*24*time.Hour || b.circuits[key] == nil || b.circuits["direct|acct:10"] == nil {
		t.Fatalf("restore: count=%d swept=%v retention=%v err=%v", n, repo.sweptAt, repo.retention, err)
	}
	// Stage a queued write and hold a second copy as a delayed callback.
	note := b.notificationLocked(key, b.circuits[key])
	p := s.antiBan.breakerPersister
	p.dirty[key] = pendingEgressPersist{key: key, seq: note.seq, openUntil: &future}
	p.lastObserved[key] = egressPersistObserved{openUntil: &future}
	s.antiBan.lastSensitiveOp = map[int64]time.Time{1: now, 10: now}
	s.antiBan.familyObservations = map[int64]FamilyRiskObservation{1: {}}
	s.antiBan.reprovisionInFlight = map[int64][]time.Time{1: {now}}
	s.antiBan.reprovisionFallbackLog = map[int64][]time.Time{1: {now}}
	s.nativeRecovery = map[int64]nativeRecoveryAttempt{1: {}}
	s.storeAuto = map[int64]*storeAutoAttempt{1: {}}
	s.deviceCodeReservations = map[int64]deviceCodeReservation{1: {}}
	s.CleanupDeletedAccount(t.Context(), DeletedAccountCleanup{AccountID: 1})
	b.onSequencedStateChange(t.Context(), key, note.seq, "{}", &future, true, 1)
	s.stopEgressBreakerPersister()
	if b.circuits[key] != nil || b.circuits["direct|acct:10"] == nil || b.persistSeq[key] <= note.seq || len(p.dirty) != 0 || len(p.lastObserved) != 0 {
		t.Fatal("deleted circuit or pending write survived cleanup, or peer was dropped")
	}
	if _, found := repo.breakerStates[key]; found || repo.deletedID != 1 {
		t.Fatal("deleted breaker persisted again")
	}
	if len(s.antiBan.lastSensitiveOp) != 1 || !s.antiBan.lastSensitiveOp[10].Equal(now) || len(s.antiBan.familyObservations) != 0 ||
		len(s.antiBan.reprovisionInFlight)+len(s.antiBan.reprovisionFallbackLog)+len(s.nativeRecovery)+len(s.storeAuto)+len(s.deviceCodeReservations)+len(s.locks) != 0 {
		t.Fatal("account state leaked or peer state lost")
	}
}
