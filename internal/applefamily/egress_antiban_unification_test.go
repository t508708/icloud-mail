package applefamily

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

type retryAfterProvider interface {
	RetryAfter() time.Duration
}

type countingAntiBanRepo struct {
	*fakeAntiBanRepo
	mu                     sync.Mutex
	upsertCalls            int
	clearUnsupportedCalls  int
	clearUnsupportedReturn int64
	nativeSessions         map[int64]domain.NativeSession
	events                 []domain.AccountAntiBanEvent
}

func newCountingAntiBanRepo() *countingAntiBanRepo {
	return &countingAntiBanRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		nativeSessions:  make(map[int64]domain.NativeSession),
	}
}

func (r *countingAntiBanRepo) UpsertAccountRiskState(ctx context.Context, state domain.AccountRiskState) error {
	r.mu.Lock()
	r.upsertCalls++
	r.mu.Unlock()
	return r.fakeAntiBanRepo.UpsertAccountRiskState(ctx, state)
}

func (r *countingAntiBanRepo) ClearUnsupportedDeviceRiskStates(_ context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearUnsupportedCalls++
	var cleared int64
	for id, st := range r.fakeAntiBanRepo.riskStates {
		if st.State == domain.RiskStateFrozenUnsupportedDevice {
			r.fakeAntiBanRepo.riskStates[id] = domain.AccountRiskState{
				AccountID: id,
				State:     domain.RiskStateHealthy,
			}
			cleared++
		}
	}
	if r.clearUnsupportedReturn > 0 {
		return r.clearUnsupportedReturn, nil
	}
	return cleared, nil
}

func (r *countingAntiBanRepo) GetNativeSession(_ context.Context, accountID int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.nativeSessions[accountID]; ok {
		return s, nil
	}
	return domain.NativeSession{AccountID: accountID, Status: "expired"}, nil
}

func (r *countingAntiBanRepo) CompareAndSwapNativeSessionForAccount(_ context.Context, expectedCiphertext string, updated domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.nativeSessions[updated.AccountID]
	if cur.SessionCiphertext != expectedCiphertext {
		return errors.New("cas mismatch")
	}
	r.nativeSessions[updated.AccountID] = updated
	return nil
}

func (r *countingAntiBanRepo) SaveNativeSessionForAccount(_ context.Context, updated domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nativeSessions[updated.AccountID] = updated
	return nil
}

func (r *countingAntiBanRepo) RecordAccountAntiBanEvent(_ context.Context, ev domain.AccountAntiBanEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ev.ID = int64(len(r.events) + 1)
	r.events = append(r.events, ev)
	return nil
}

func (r *countingAntiBanRepo) CountAccountAntiBanEventsSince(_ context.Context, accountID int64, kind string, since time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, ev := range r.events {
		if ev.AccountID == accountID && ev.Kind == kind && !ev.CreatedAt.Before(since) {
			count++
		}
	}
	return count, nil
}

func (r *countingAntiBanRepo) ListAccountAntiBanEventsSince(_ context.Context, kind string, since time.Time) ([]domain.AccountAntiBanEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.AccountAntiBanEvent
	for _, ev := range r.events {
		if (kind == "" || ev.Kind == kind) && !ev.CreatedAt.Before(since) {
			out = append(out, ev)
		}
	}
	return out, nil
}

func TestUnifiedEgressOpenErrorStructuredReasonsAndIsOpenFor(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{FailureThreshold: 1})

	// 1) Shared network circuit open.
	netID := EgressIdentity{Endpoint: "http://proxy-net:8080", AccountID: 1}
	netPeer := EgressIdentity{Endpoint: "http://proxy-net:8080", AccountID: 2}
	p, err := b.Begin(netID)
	if err != nil {
		t.Fatalf("Begin netID: %v", err)
	}
	b.Observe(p, &net.OpError{Op: "dial", Err: errors.New("connection refused")})

	if !b.IsOpenFor(netPeer, false) || b.IsOpenFor(netPeer, true) {
		t.Fatalf("IsOpenFor mismatch: bg=%v manual=%v", b.IsOpenFor(netPeer, false), b.IsOpenFor(netPeer, true))
	}
	openErr := b.OpenError(netPeer)
	if openErr == nil || openErr.Reason != "network" || openErr.Scope != "shared" || openErr.Fingerprint != netID.Fingerprint() || openErr.RetryAfter != 2*time.Minute || openErr.TrippedByRisk {
		t.Fatalf("unexpected shared network OpenError: %+v", openErr)
	}
	if _, err := b.Begin(netPeer); err == nil {
		t.Fatal("expected Begin to fail on open shared network circuit")
	} else {
		var typed *EgressOpenError
		if !errors.As(err, &typed) || !errors.Is(err, ErrEgressOpen) || typed.Reason != "network" || typed.Scope != "shared" || typed.RetryAfterDuration() != 2*time.Minute {
			t.Fatalf("unexpected Begin error: %T %+v", err, typed)
		}
	}

	// 2) Shared rate-limit cooldown.
	rateID1 := EgressIdentity{Endpoint: "http://proxy-rate:8080", AccountID: 10}
	rateID2 := EgressIdentity{Endpoint: "http://proxy-rate:8080", AccountID: 20}
	ratePeer := EgressIdentity{Endpoint: "http://proxy-rate:8080", AccountID: 30}
	b.RecordRiskEvent(rateID1, apple.ErrRateLimited)
	b.RecordRiskEvent(rateID2, applenative.ErrRateLimited)
	if _, err := b.Begin(ratePeer); err == nil {
		t.Fatal("expected shared_rate_limit error")
	} else {
		var typed *EgressOpenError
		if !errors.As(err, &typed) || typed.Reason != "shared_rate_limit" || typed.Scope != "shared" || typed.RetryAfter != 10*time.Minute || typed.TrippedByRisk {
			t.Fatalf("unexpected shared_rate_limit error: %+v", typed)
		}
	}

	// 3) Account-scoped rate_limited circuit.
	acctOnly := EgressIdentity{Endpoint: "http://proxy-acct:8080", AccountID: 41}
	b.RecordRiskEvent(acctOnly, apple.ErrRateLimited)
	if openErr := b.OpenError(acctOnly); openErr == nil || openErr.Reason != "rate_limited" || openErr.Scope != "account" || openErr.Fingerprint != egressAccountKey(acctOnly.Fingerprint(), 41) || openErr.RetryAfter != 2*time.Minute || openErr.TrippedByRisk {
		t.Fatalf("unexpected account rate_limited OpenError: %+v", openErr)
	}

	// 4) Single-account lock: isolated only on account, never cascades shared proxy.
	lockID1 := EgressIdentity{Endpoint: "http://proxy-lock:8080", AccountID: 51}
	lockPeer := EgressIdentity{Endpoint: "http://proxy-lock:8080", AccountID: 52}
	b.RecordRiskEvent(lockID1, applenative.ErrAccountLocked)
	if openErr := b.OpenError(lockPeer); openErr != nil {
		t.Fatalf("single lock must not block peer on shared proxy, got %+v", openErr)
	}
	if openErr := b.OpenError(lockID1); openErr == nil || openErr.Reason != "risk_lock_isolated" || openErr.Scope != "account" || !openErr.TrippedByRisk || openErr.RetryAfter != 30*time.Minute {
		t.Fatalf("unexpected risk_lock_isolated OpenError: %+v", openErr)
	}
	// Second distinct account lock triggers shared risk_cascade.
	b.RecordRiskEvent(lockPeer, applenative.ErrAccountLocked)
	lockPeer3 := EgressIdentity{Endpoint: "http://proxy-lock:8080", AccountID: 53}
	if openErr := b.OpenError(lockPeer3); openErr == nil || openErr.Reason != "risk_cascade" || openErr.Scope != "shared" || !openErr.TrippedByRisk || openErr.RetryAfter != 30*time.Minute {
		t.Fatalf("unexpected risk_cascade OpenError: %+v", openErr)
	}

	// 5) Capacity exhausted returns structured EgressOpenError for background, but manual never blocks.
	capBreaker := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	for i := range maxTrackedEgressCircuits {
		capBreaker.circuits["full:"+strconv.Itoa(i)] = &egressCircuit{lastSeen: now, until: now.Add(time.Minute)}
	}
	overflow := EgressIdentity{Endpoint: "http://proxy-overflow:8080", AccountID: 99}
	if _, err := capBreaker.begin(overflow, false); err == nil {
		t.Fatal("expected capacity_exhausted error for background")
	} else {
		var typed *EgressOpenError
		if !errors.As(err, &typed) || typed.Reason != "capacity_exhausted" || typed.Scope != "shared" || typed.Fingerprint != overflow.Fingerprint() {
			t.Fatalf("unexpected capacity_exhausted error: %+v", typed)
		}
	}
	manualPermit, err := capBreaker.begin(overflow, true)
	if err != nil {
		t.Fatalf("manual begin must bypass capacity_exhausted: %v", err)
	}
	if manualPermit.circuit != nil || !manualPermit.manualBypass || manualPermit.probe {
		t.Fatalf("expected stateless manualBypass permit under full capacity, got %+v", manualPermit)
	}
	capBreaker.Observe(manualPermit, nil)
	if len(capBreaker.circuits) != maxTrackedEgressCircuits {
		t.Fatalf("stateless manual bypass mutated circuit capacity: got %d", len(capBreaker.circuits))
	}
}

func TestUnifiedManualBypassNeverStealsHalfOpenProbeAndRecoversProperly(t *testing.T) {
	now := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{FailureThreshold: 1})

	// Part A: Shared risk_cascade in half-open with active background probe.
	// Manual request must NOT clear probe or risk_cascade, and must NOT set probe.
	risk1 := EgressIdentity{Endpoint: "http://proxy-probe-risk:8080", AccountID: 1}
	risk2 := EgressIdentity{Endpoint: "http://proxy-probe-risk:8080", AccountID: 2}
	risk3 := EgressIdentity{Endpoint: "http://proxy-probe-risk:8080", AccountID: 3}
	b.RecordRiskEvent(risk1, applenative.ErrRiskBlocked)
	b.RecordRiskEvent(risk2, applenative.ErrRiskBlocked)

	now = now.Add(31 * time.Minute)
	bgProbe, err := b.Begin(risk3)
	if err != nil || !bgProbe.probe {
		t.Fatalf("expected background half-open probe, got permit=%+v err=%v", bgProbe, err)
	}
	manualBypass, err := b.begin(risk3, true)
	if err != nil {
		t.Fatalf("manual begin during half-open probe failed: %v", err)
	}
	if !manualBypass.manualBypass || manualBypass.probe {
		t.Fatalf("manual permit must use manualBypass without probe: %+v", manualBypass)
	}
	b.Observe(manualBypass, nil)

	b.mu.Lock()
	sharedRisk := b.circuits[risk1.Fingerprint()]
	probeStillActive := sharedRisk != nil && sharedRisk.probe
	stillTrippedByRisk := sharedRisk != nil && sharedRisk.trippedByRisk
	lastSuccess := sharedRisk.lastSuccess
	b.mu.Unlock()
	if !probeStillActive || !stillTrippedByRisk || !lastSuccess.Equal(now) {
		t.Fatalf("manual bypass on risk_cascade disturbed probe or cleared risk: probe=%v risk=%v lastSuccess=%v",
			probeStillActive, stillTrippedByRisk, lastSuccess)
	}
	// Background probe can still finish normally.
	b.Observe(bgProbe, nil)
	if b.IsOpen(risk3) {
		t.Fatal("background probe success should close half-open risk_cascade")
	}

	// Part B: Shared network circuit + active sharedRateUntil + events.
	// Manual success clears network open state, preserves sharedRateUntil/rateEvents/riskEvents,
	// and emits sequenced persistence notification.
	netID := EgressIdentity{Endpoint: "http://proxy-mixed:8080", AccountID: 11}
	netID2 := EgressIdentity{Endpoint: "http://proxy-mixed:8080", AccountID: 12}
	netPeer := EgressIdentity{Endpoint: "http://proxy-mixed:8080", AccountID: 13}
	b.RecordRiskEvent(netID, apple.ErrRateLimited)
	b.RecordRiskEvent(netID2, apple.ErrRateLimited)
	b.RecordRiskEvent(netID, applenative.ErrRiskBlocked) // 1 risk event below threshold

	// Trip shared network circuit while manual request runs.
	mpNetFail, err := b.begin(netPeer, true)
	if err != nil {
		t.Fatalf("begin netPeer manual: %v", err)
	}
	b.Observe(mpNetFail, &net.OpError{Op: "dial", Err: errors.New("timeout")})
	if openErr := b.OpenError(netPeer); openErr == nil || openErr.Reason != "network" {
		t.Fatalf("expected shared network open, got %+v", openErr)
	}

	var seqMu sync.Mutex
	var seqKeys []string
	b.SetOnSequencedStateChange(func(_ context.Context, key string, _ uint64, _ string, _ *time.Time, _ bool, _ int) {
		seqMu.Lock()
		seqKeys = append(seqKeys, key)
		seqMu.Unlock()
	})

	mpNetOK, err := b.begin(netPeer, true)
	if err != nil {
		t.Fatalf("manual bypass on network open failed: %v", err)
	}
	if !mpNetOK.manualBypass || mpNetOK.probe {
		t.Fatalf("expected manualBypass=true probe=false, got %+v", mpNetOK)
	}
	b.Observe(mpNetOK, nil)

	b.mu.Lock()
	mixed := b.circuits[netID.Fingerprint()]
	b.mu.Unlock()
	if !mixed.until.IsZero() || len(mixed.failures) != 0 || mixed.reason != "" || mixed.level != 0 || mixed.consecutive != 0 {
		t.Fatalf("manual success should clear shared network state, got %+v", mixed)
	}
	if mixed.sharedRateUntil.IsZero() || len(mixed.rateEvents) != 2 || len(mixed.riskEvents) != 1 {
		t.Fatalf("manual success must preserve sharedRateUntil/rateEvents/riskEvents, got sharedRateUntil=%v rate=%d risk=%d",
			mixed.sharedRateUntil, len(mixed.rateEvents), len(mixed.riskEvents))
	}
	seqMu.Lock()
	notified := append([]string(nil), seqKeys...)
	seqMu.Unlock()
	if len(notified) == 0 {
		t.Fatal("manual recovery must trigger sequenced persistence notification")
	}

	// Part C: Pure shared network recovery does not resurrect after restore, and
	// account-scoped rate_limited recovery clears & persists while risk_lock_isolated stays intact.
	pureNet := EgressIdentity{Endpoint: "http://proxy-pure-net:8080", AccountID: 21}
	pPure, err := b.Begin(pureNet)
	if err != nil {
		t.Fatal(err)
	}
	b.Observe(pPure, &net.OpError{Op: "dial", Err: errors.New("eof")})
	if !b.IsOpen(pureNet) {
		t.Fatal("expected pureNet open")
	}
	var lastPureState string
	var lastPureUntil *time.Time
	b.SetOnSequencedStateChange(func(_ context.Context, key string, _ uint64, stateJSON string, openUntil *time.Time, _ bool, _ int) {
		if key == pureNet.Fingerprint() {
			lastPureState = stateJSON
			lastPureUntil = openUntil
		}
	})
	mpPure, err := b.begin(pureNet, true)
	if err != nil {
		t.Fatal(err)
	}
	b.Observe(mpPure, nil)
	if b.IsOpen(pureNet) {
		t.Fatal("manual recovery must close pure shared network circuit")
	}
	if lastPureState == "" || lastPureUntil != nil || !isEmptyPersistedEgressState(lastPureState, lastPureUntil, false, 0) {
		t.Fatalf("expected empty persisted state notification after manual network recovery, got until=%v state=%s", lastPureUntil, lastPureState)
	}

	// Account-scoped rate_limited cleared by manual success; risk_lock_isolated preserved.
	acctRateID := EgressIdentity{Endpoint: "http://proxy-acct-rec:8080", AccountID: 31}
	acctRiskID := EgressIdentity{Endpoint: "http://proxy-acct-rec:8080", AccountID: 32}
	b.RecordRiskEvent(acctRateID, apple.ErrRateLimited)
	b.RecordRiskEvent(acctRiskID, applenative.ErrAccountLocked)
	if !b.IsOpen(acctRateID) || !b.IsOpen(acctRiskID) {
		t.Fatal("expected both account circuits open")
	}
	var acctRateNotified bool
	b.SetOnSequencedStateChange(func(_ context.Context, key string, _ uint64, _ string, openUntil *time.Time, _ bool, _ int) {
		if key == egressAccountKey(acctRateID.Fingerprint(), 31) && openUntil == nil {
			acctRateNotified = true
		}
	})
	mpAcctRate, err := b.begin(acctRateID, true)
	if err != nil || !mpAcctRate.acctBypass || mpAcctRate.acctProbe {
		t.Fatalf("expected acctBypass=true acctProbe=false, got %+v err=%v", mpAcctRate, err)
	}
	b.Observe(mpAcctRate, nil)
	if b.IsOpen(acctRateID) || !acctRateNotified {
		t.Fatalf("manual success should clear account rate_limited and notify persistence: open=%v notified=%v", b.IsOpen(acctRateID), acctRateNotified)
	}
	mpAcctRisk, err := b.begin(acctRiskID, true)
	if err != nil || !mpAcctRisk.acctBypass || mpAcctRisk.acctProbe {
		t.Fatalf("expected acctBypass on risk_lock_isolated, got %+v err=%v", mpAcctRisk, err)
	}
	b.Observe(mpAcctRisk, nil)
	if !b.IsOpen(acctRiskID) {
		t.Fatal("manual success must NOT clear risk_lock_isolated account circuit")
	}
}

func TestUnifiedRestoreCleansLegacyRiskLockCascadeOnAllSharedKeys(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	until := now.Add(30 * time.Minute)
	proxyLegacy := EgressIdentity{Endpoint: "http://proxy-legacy:8080"}
	proxyValidCascade := EgressIdentity{Endpoint: "http://proxy-valid-cascade:8080"}
	acctKey := egressAccountKey(proxyLegacy.Fingerprint(), 7)

	makeRec := func(key, reason string, byRisk bool) EgressPersistedRecord {
		raw, _ := json.Marshal(PersistedEgressState{
			Version:       persistedEgressStateVersion,
			EgressKey:     key,
			LastSeen:      now,
			Reason:        reason,
			TrippedByRisk: byRisk,
			TrippedAt:     now,
			OpenUntil:     &until,
			Level:         1,
		})
		return EgressPersistedRecord{
			EgressKey:     key,
			StateJSON:     string(raw),
			OpenUntil:     &until,
			TrippedByRisk: byRisk,
		}
	}

	records := []EgressPersistedRecord{
		makeRec("direct", "risk_cascade", true),
		makeRec(proxyLegacy.Fingerprint(), "risk_lock_cascade", true),
		makeRec(proxyValidCascade.Fingerprint(), "risk_cascade", true),
		makeRec(acctKey, "risk_lock_isolated", true),
	}

	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	cleanedKeys := make(map[string]bool)
	b.SetOnSequencedStateChange(func(_ context.Context, key string, _ uint64, _ string, openUntil *time.Time, trippedByRisk bool, _ int) {
		if openUntil == nil && !trippedByRisk {
			cleanedKeys[key] = true
		}
	})
	b.RestorePersistedStates(records)

	if !cleanedKeys["direct"] || !cleanedKeys[proxyLegacy.Fingerprint()] {
		t.Fatalf("expected direct and shared proxy risk_lock_cascade cleaned in DB callback, got %+v", cleanedKeys)
	}
	if b.IsOpen(EgressIdentity{AccountID: 99}) {
		t.Fatal("direct legacy cascade must be cleared")
	}
	if b.IsOpen(EgressIdentity{Endpoint: "http://proxy-legacy:8080", AccountID: 99}) {
		t.Fatal("shared proxy legacy risk_lock_cascade must be cleared")
	}
	if !b.IsOpen(EgressIdentity{Endpoint: "http://proxy-valid-cascade:8080", AccountID: 99}) {
		t.Fatal("valid shared proxy risk_cascade must be preserved")
	}
	if !b.IsOpen(EgressIdentity{Endpoint: "http://proxy-legacy:8080", AccountID: 7}) {
		t.Fatal("account-scoped risk_lock_isolated must be preserved")
	}
}

func TestUnifiedCheckAccountEgressAvailableManualAndStructuredError(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 30, 0, 0, time.UTC)
	repo := newCountingAntiBanRepo()
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{FailureThreshold: 1})
	svc := &Service{repo: repo, breaker: b, now: func() time.Time { return now }}

	b.RecordRiskEvent(EgressIdentity{AccountID: 1}, apple.ErrRateLimited)
	b.RecordRiskEvent(EgressIdentity{AccountID: 2}, apple.ErrRateLimited)

	// Background preflight returns structured *EgressOpenError.
	err := svc.checkAccountEgressAvailable(context.Background(), 3)
	var openErr *EgressOpenError
	if !errors.As(err, &openErr) || openErr.Reason != "shared_rate_limit" || openErr.Scope != "shared" || openErr.RetryAfter != 10*time.Minute {
		t.Fatalf("expected structured shared_rate_limit EgressOpenError, got %v", err)
	}

	// Manual preflight bypasses directly.
	manualCtx := netproxy.WithManualEgress(context.Background())
	if err := svc.checkAccountEgressAvailable(manualCtx, 3); err != nil {
		t.Fatalf("manual preflight must bypass egress breaker, got %v", err)
	}
	// Stripped manual flag enforces again.
	if err := svc.checkAccountEgressAvailable(netproxy.WithoutManualEgress(manualCtx), 3); !errors.Is(err, ErrEgressOpen) {
		t.Fatalf("WithoutManualEgress preflight must enforce egress breaker, got %v", err)
	}
}

func TestUnifiedGuardEgressNoReplaceOnNilAndSingleRiskAccounting(t *testing.T) {
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	repo := newCountingAntiBanRepo()
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{FailureThreshold: 1})
	svc := &Service{repo: repo, breaker: b, now: func() time.Time { return now }}
	account := domain.Account{ID: 77, MailboxType: domain.MailboxTypeICloud}

	// 1) Outer err == nil must NEVER be overwritten by observation.err.
	obsCtx := withEgressObservation(context.Background())
	obs := obsCtx.Value(egressObservationKey{}).(*egressObservation)
	obs.record(apple.ErrRateLimited)

	_, finish, err := svc.guardEgress(obsCtx, account)
	if err != nil {
		t.Fatalf("guardEgress: %v", err)
	}
	finish(nil)
	if b.IsOpen(EgressIdentity{AccountID: account.ID}) {
		t.Fatal("nil outer error must not be overwritten by observation.err to trip breaker")
	}

	// 2) Outer ErrUpstreamService still refines to observation.err.
	obsCtx2 := withEgressObservation(context.Background())
	obs2 := obsCtx2.Value(egressObservationKey{}).(*egressObservation)
	obs2.record(apple.ErrRateLimited)
	_, finish2, err := svc.guardEgress(obsCtx2, account)
	if err != nil {
		t.Fatalf("guardEgress 2: %v", err)
	}
	finish2(applenative.ErrUpstreamService)
	if !b.IsOpen(EgressIdentity{AccountID: account.ID}) {
		t.Fatal("ErrUpstreamService should still refine to observed 429")
	}
	b.ResetAll()

	// 3) Single accounting when RecordAccountRiskOutcome is called inside guardEgress.
	guardedCtx, finish3, err := svc.guardEgress(context.Background(), account)
	if err != nil {
		t.Fatalf("guardEgress 3: %v", err)
	}
	// Non-risk call inside guardEgress must not burn guard.recorded.
	svc.RecordAccountRiskOutcome(guardedCtx, account, "us", applenative.ErrInvalidCredentials)
	// Risk outcome inside guardEgress records risk state once and skips breaker RecordRiskEvent.
	svc.RecordAccountRiskOutcome(guardedCtx, account, "us", applenative.ErrAccountLocked)
	// Duplicate call inside guardEgress is also deduplicated.
	svc.RecordAccountRiskOutcome(guardedCtx, account, "us", applenative.ErrAccountLocked)
	// Outer defer finish observes breaker once and skips duplicate UpsertAccountRiskState.
	finish3(applenative.ErrAccountLocked)

	repo.mu.Lock()
	upserts := repo.upsertCalls
	repo.mu.Unlock()
	if upserts != 1 {
		t.Fatalf("expected exactly 1 UpsertAccountRiskState inside guardEgress, got %d", upserts)
	}
	acctKey := egressAccountKey("direct", account.ID)
	b.mu.Lock()
	riskFailures := b.circuits[acctKey].riskFailures
	b.mu.Unlock()
	if riskFailures != 1 {
		t.Fatalf("expected exactly 1 breaker risk observation via guardEgress, got %d", riskFailures)
	}

	// 4) recordAccountLockedOnExpiredNativeSession only updates session LastErrorCode (no extra risk accounting).
	repo.mu.Lock()
	repo.nativeSessions[account.ID] = domain.NativeSession{AccountID: account.ID, Status: "expired", SessionCiphertext: "old"}
	repo.mu.Unlock()
	svc.recordAccountLockedOnExpiredNativeSession(context.Background(), account)
	repo.mu.Lock()
	upsertsAfter := repo.upsertCalls
	lastErrCode := repo.nativeSessions[account.ID].LastErrorCode
	repo.mu.Unlock()
	if upsertsAfter != 1 {
		t.Fatalf("recordAccountLockedOnExpiredNativeSession must not call RecordAccountRiskOutcome, upserts=%d", upsertsAfter)
	}
	if lastErrCode != applenative.ErrAccountLocked.Error() {
		t.Fatalf("expected native session LastErrorCode updated to %q, got %q", applenative.ErrAccountLocked.Error(), lastErrCode)
	}

	// 5) Standalone RecordAccountRiskOutcome outside guardEgress keeps original behavior.
	other := domain.Account{ID: 78, MailboxType: domain.MailboxTypeICloud}
	svc.RecordAccountRiskOutcome(context.Background(), other, "us", applenative.ErrAccountLocked)
	repo.mu.Lock()
	upsertsStandalone := repo.upsertCalls
	repo.mu.Unlock()
	if upsertsStandalone != 2 {
		t.Fatalf("standalone RecordAccountRiskOutcome expected upsertCalls=2, got %d", upsertsStandalone)
	}
	if !b.IsOpen(EgressIdentity{AccountID: other.ID}) {
		t.Fatal("standalone RecordAccountRiskOutcome must still call breaker.RecordRiskEvent")
	}
}

func TestUnifiedUnsupportedDeviceNeverFreezesAndCleansLegacyOnce(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	repo := newCountingAntiBanRepo()
	future := now.Add(72 * time.Hour)
	repo.riskStates[409] = domain.AccountRiskState{
		AccountID:   409,
		State:       domain.RiskStateFrozenUnsupportedDevice,
		ReasonCode:  diagUnsupportedDeviceHTTP,
		FrozenUntil: &future,
		UpdatedAt:   now,
	}
	svc := &Service{
		repo:    repo,
		breaker: NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{}),
		now:     func() time.Time { return now },
	}

	// Before cleanup runs, accountRiskPause and IsAccountRiskFrozen still allow legacy RiskStateFrozenUnsupportedDevice.
	if err := svc.accountRiskPause(context.Background(), 409); err != nil {
		t.Fatalf("accountRiskPause must pass through legacy frozen_unsupported_device, got %v", err)
	}
	if svc.IsAccountRiskFrozen(context.Background(), 409) {
		t.Fatal("IsAccountRiskFrozen must return false for legacy frozen_unsupported_device")
	}

	// Recording 409 UNSUPPORTED_DEVICE must not persist a freeze.
	svc.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 410}, "us",
		&applenative.GSAAuthError{AppleErrorCode: diagUnsupportedDeviceHTTP, Err: applenative.ErrUpstreamService})
	repo.mu.Lock()
	upserts := repo.upsertCalls
	repo.mu.Unlock()
	if upserts != 0 {
		t.Fatalf("409 UNSUPPORTED_DEVICE must not upsert account_risk_states, got %d upserts", upserts)
	}

	// Startup wiring clears legacy frozen_unsupported_device exactly once.
	svc.ensureAntiBanPersistenceWired(context.Background())
	svc.ensureAntiBanPersistenceWired(context.Background())
	_, _ = svc.RestoreEgressBreakerStates(context.Background())
	repo.mu.Lock()
	clearCalls := repo.clearUnsupportedCalls
	repo.mu.Unlock()
	if clearCalls != 1 {
		t.Fatalf("expected ClearUnsupportedDeviceRiskStates called once, got %d", clearCalls)
	}
	if st, _ := repo.GetAccountRiskState(context.Background(), 409); st.State != domain.RiskStateHealthy {
		t.Fatalf("expected legacy account 409 cleaned to healthy, got %+v", st)
	}
}

func TestUnifiedWaitSensitiveOpPaceManualBypass(t *testing.T) {
	repo := newCountingAntiBanRepo()
	pol := domain.DefaultAntiBanPolicy()
	pol.SensitiveOpMinSpacingMs = 3000
	pol.EgressCrossAccountSpacingMs = 4000
	_ = repo.SaveAntiBanPolicy(context.Background(), pol, "test")

	svc := &Service{repo: repo}
	svc.antiBan.randIntn = func(int) int { return 0 }

	acct1 := domain.Account{ID: 101, MailboxType: domain.MailboxTypeICloud}
	acct2 := domain.Account{ID: 102, MailboxType: domain.MailboxTypeICloud}

	// Seed lastSensitiveOp so background calls would block for >= 3s.
	if err := svc.WaitSensitiveOpPaceForAccount(context.Background(), acct1); err != nil {
		t.Fatalf("initial pace: %v", err)
	}

	manualCtx := netproxy.WithManualEgress(context.Background())
	start := time.Now()
	if err := svc.WaitSensitiveOpPace(manualCtx, acct1.ID); err != nil {
		t.Fatalf("manual WaitSensitiveOpPace: %v", err)
	}
	if err := svc.WaitSensitiveOpPaceForAccount(manualCtx, acct2); err != nil {
		t.Fatalf("manual WaitSensitiveOpPaceForAccount: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("manual WaitSensitiveOpPace* must bypass without sleeping, took %s", elapsed)
	}
}

func TestUnifiedCooldownErrorsReturnExactRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	repo := newCountingAntiBanRepo()
	svc := &Service{
		repo:    repo,
		breaker: NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{}),
		now:     func() time.Time { return now },
	}

	// 1) CheckFamilyObserveGuard returns exact remaining RetryAfter().
	svc.SetFamilyGroupResolver(func(context.Context, int64) (string, []int64, error) {
		return "fam-retry", []int64{1, 2}, nil
	})
	svc.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 1}, "us", applenative.ErrAccountLocked)

	now = now.Add(90 * time.Minute)
	err := svc.CheckFamilyObserveGuard(context.Background(), 2)
	if !errors.Is(err, ErrFamilyRiskObserveCooldown) {
		t.Fatalf("expected ErrFamilyRiskObserveCooldown, got %v", err)
	}
	var ra retryAfterProvider
	if !errors.As(err, &ra) {
		t.Fatalf("expected RetryAfter() method on family cooldown error, got %T", err)
	}
	wantFamilyRemaining := antiBanFamilyObserveCooldownDur - 90*time.Minute
	if got := ra.RetryAfter(); got != wantFamilyRemaining {
		t.Fatalf("family cooldown RetryAfter=%v want %v", got, wantFamilyRemaining)
	}

	// 2) In-memory reprovision limiter returns exact sliding-window RetryAfter().
	remoteMem := NewRemoteAnisetteHeaders([]string{"http://anisette.local"}, time.Second)
	remoteMem.now = func() time.Time { return now }
	if err := remoteMem.allowReprovisionMemory(50, "dev-50", 2, 24*time.Hour, now); err != nil {
		t.Fatalf("first mem reprovision: %v", err)
	}
	if err := remoteMem.allowReprovisionMemory(50, "dev-50", 2, 24*time.Hour, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("second mem reprovision: %v", err)
	}
	memErr := remoteMem.allowReprovisionMemory(50, "dev-50", 2, 24*time.Hour, now.Add(5*time.Hour))
	if !errors.Is(memErr, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("expected ErrAnisetteReprovisionRateLimited, got %v", memErr)
	}
	var memRA retryAfterProvider
	if !errors.As(memErr, &memRA) || memRA.RetryAfter() != 19*time.Hour {
		t.Fatalf("memory reprovision RetryAfter=%v want 19h (err=%T)", memRA, memErr)
	}

	// 3) Persisted reprovision limiter via attachReprovisionPersistence returns exact RetryAfter().
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v3/client_info":
			_, _ = w.Write([]byte(`{"client_info":"<MacBookPro16,2> <Mac OS X;14.6.1;23G93> <com.apple.akd/1.0>","user_agent":"akd/1.0"}`))
		case "/v3/get_headers":
			_, _ = w.Write([]byte(`{"result":"Error","message":"ADI error -45061"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	pol := domain.DefaultAntiBanPolicy()
	pol.ReprovisionDailyLimit = 2
	_ = repo.SaveAntiBanPolicy(context.Background(), pol, "test")
	_ = repo.RecordAccountAntiBanEvent(context.Background(), domain.AccountAntiBanEvent{
		AccountID: 66,
		Kind:      domain.AntiBanEventKindReprovision,
		CreatedAt: now.Add(-20 * time.Hour),
	})
	_ = repo.RecordAccountAntiBanEvent(context.Background(), domain.AccountAntiBanEvent{
		AccountID: 66,
		Kind:      domain.AntiBanEventKindReprovision,
		CreatedAt: now.Add(-5 * time.Hour),
	})

	remoteDB := NewRemoteAnisetteHeaders([]string{srv.URL}, 2*time.Second)
	remoteDB.now = func() time.Time { return now }
	defer remoteDB.Close()

	svcDB := New(repo, nil, config.Config{AnisetteServers: []string{srv.URL}, NativeTimeout: 2 * time.Second}, remoteDB)
	svcDB.now = func() time.Time { return now }
	defer svcDB.Close()

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:  base64.StdEncoding.EncodeToString(rawID),
		AdiPBB64:       base64.StdEncoding.EncodeToString([]byte("old-adi")),
		AnisetteServer: srv.URL,
		SerialNumber:   "C02RETRY66",
	}
	failRT := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("blocked external lookup")
	})

	_, _, dbErr := remoteDB.ensure(WithAnisetteAccountID(context.Background(), 66), identity, failRT, func(domain.NativeDeviceSecrets) error { return nil })
	if !errors.Is(dbErr, ErrAnisetteReprovisionRateLimited) {
		t.Fatalf("expected persisted ErrAnisetteReprovisionRateLimited, got %v", dbErr)
	}
	var dbRA retryAfterProvider
	if !errors.As(dbErr, &dbRA) {
		t.Fatalf("expected RetryAfter() on persisted reprovision error, got %T", dbErr)
	}
	if got := dbRA.RetryAfter(); got != 4*time.Hour {
		t.Fatalf("persisted reprovision RetryAfter=%v want 4h", got)
	}
}
