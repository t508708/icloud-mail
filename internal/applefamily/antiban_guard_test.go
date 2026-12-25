package applefamily

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

type fakeAntiBanRepo struct {
	Repository
	mu          sync.Mutex
	policy      domain.AntiBanPolicy
	hasPolicy   bool
	riskStates  map[int64]domain.AccountRiskState
	directCount int
}

func newFakeAntiBanRepo() *fakeAntiBanRepo {
	return &fakeAntiBanRepo{
		riskStates: make(map[int64]domain.AccountRiskState),
	}
}

func (r *fakeAntiBanRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	return domain.Account{ID: id, Enabled: true, MailboxType: domain.MailboxTypeICloud}, nil
}

func (r *fakeAntiBanRepo) GetAntiBanPolicy(context.Context) (domain.AntiBanPolicy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.hasPolicy {
		return domain.DefaultAntiBanPolicy(), nil
	}
	return r.policy, nil
}

func (r *fakeAntiBanRepo) SaveAntiBanPolicy(_ context.Context, p domain.AntiBanPolicy, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = p.Normalize()
	r.hasPolicy = true
	return nil
}

func (r *fakeAntiBanRepo) GetAccountRiskState(_ context.Context, accountID int64) (domain.AccountRiskState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.riskStates[accountID]; ok {
		return st, nil
	}
	return domain.AccountRiskState{AccountID: accountID, State: domain.RiskStateHealthy}, nil
}

func (r *fakeAntiBanRepo) UpsertAccountRiskState(_ context.Context, state domain.AccountRiskState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.riskStates[state.AccountID] = state
	return nil
}

func (r *fakeAntiBanRepo) ClearAccountRiskState(_ context.Context, accountID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.riskStates[accountID] = domain.AccountRiskState{AccountID: accountID, State: domain.RiskStateHealthy}
	return nil
}

func (r *fakeAntiBanRepo) ListFrozenAccountRiskStates(_ context.Context, now time.Time) ([]domain.AccountRiskState, error) {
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

func (r *fakeAntiBanRepo) CountDirectSharedAccounts(context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.directCount, nil
}

type stubNetErr struct{}

func (stubNetErr) Error() string   { return "dial failed" }
func (stubNetErr) Timeout() bool   { return true }
func (stubNetErr) Temporary() bool { return true }

func TestEgressErrorCategory(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, 0},
		{"canceled", context.Canceled, 0},
		{"invalid creds", applenative.ErrInvalidCredentials, 0},
		{"apple lock", apple.ErrAccountLocked, 3},
		{"native lock", applenative.ErrAccountLocked, 3},
		{"apple restricted", apple.ErrSignInRestricted, 3},
		{"native restricted", applenative.ErrSignInRestricted, 3},
		{"risk blocked", applenative.ErrRiskBlocked, 3},
		{"apple 403 non-risk", &apple.Error{StatusCode: 403}, 0},
		{"apple 421 non-risk", &apple.Error{StatusCode: 421}, 0},
		{"gsa 403 non-risk", &applenative.GSAAuthError{HTTPStatus: 403, Err: applenative.ErrUpstreamService}, 0},
		{"gsa 421 non-risk", &applenative.GSAAuthError{HTTPStatus: 421, Err: applenative.ErrUpstreamService}, 0},
		{"gsa -22421 risk", &applenative.GSAAuthError{HTTPStatus: 403, AppleErrorCode: "-22421", Err: applenative.ErrUpstreamService}, 3},
		{"gsa -22410 risk", &applenative.GSAAuthError{HTTPStatus: 421, AppleErrorCode: "-22410", Err: applenative.ErrUpstreamService}, 3},
		{"gsa risk summary without code", &applenative.GSAAuthError{HTTPStatus: 403, Summary: "risk_blocked", Err: applenative.ErrUpstreamService}, 0},
		{"apple 429", &apple.Error{StatusCode: 429}, 2},
		{"apple 423", &apple.Error{StatusCode: 423}, 2},
		{"rate limited", applenative.ErrRateLimited, 2},
		{"net error", stubNetErr{}, 1},
	}
	var _ net.Error = stubNetErr{}
	for _, tc := range cases {
		if got := egressErrorCategory(tc.err); got != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}

func TestEgressBreakerSingleLockIsolatedAndTwoAccountCascade(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	id1 := EgressIdentity{Endpoint: "http://proxy.local:8080", AccountID: 1}
	id2 := EgressIdentity{Endpoint: "http://proxy.local:8080", AccountID: 2}
	id3 := EgressIdentity{Endpoint: "http://proxy.local:8080", AccountID: 3}

	p, err := b.Begin(id1)
	if err != nil {
		t.Fatalf("Begin id1: %v", err)
	}
	b.Observe(p, applenative.ErrAccountLocked)

	if !b.IsOpen(id1) {
		t.Fatalf("single account lock must isolate the locked account circuit")
	}
	if b.IsOpen(id2) {
		t.Fatalf("single account lock must not cascade to shared egress for peer accounts")
	}
	snaps := b.Snapshots()
	var shared, acct *EgressSnapshot
	fp := id1.Fingerprint()
	acctKey := egressAccountKey(fp, 1)
	for i := range snaps {
		if snaps[i].Fingerprint == fp {
			shared = &snaps[i]
		}
		if snaps[i].Fingerprint == acctKey {
			acct = &snaps[i]
		}
	}
	if acct == nil || !acct.TrippedByRisk || acct.Reason != "risk_lock_isolated" || acct.TrippedAt == nil || acct.RiskFailures != 1 {
		t.Fatalf("unexpected locked account snapshot: %+v", acct)
	}
	if shared == nil || shared.State != "closed" || shared.TrippedByRisk || shared.Reason != "" || shared.RiskFailures != 1 {
		t.Fatalf("unexpected shared snapshot after single lock: %+v", shared)
	}

	// Second distinct account lock on same shared proxy triggers shared risk_cascade.
	b.RecordRiskEvent(id2, applenative.ErrAccountLocked)
	if !b.IsOpen(id3) {
		t.Fatalf("two distinct accounts locked on shared proxy must trip shared risk_cascade")
	}
	if !b.Reset(fp) {
		t.Fatalf("expected Reset(fp) to return true")
	}
	if b.IsOpen(id3) {
		t.Fatalf("expected shared egress to close after Reset")
	}
	if n := b.ResetAll(); n < 1 {
		t.Fatalf("expected ResetAll to clear remaining account circuits, got %d", n)
	}
	if b.IsOpen(id1) || b.IsOpen(id2) {
		t.Fatalf("expected account circuits closed after ResetAll")
	}
}

func TestEgressBreakerTwoAccountRiskCascade(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	b.ConfigureRiskPolicy(2, 30*time.Minute, 30*time.Minute)

	id1 := EgressIdentity{Endpoint: "http://proxy.local:8080", AccountID: 1}
	id2 := EgressIdentity{Endpoint: "http://proxy.local:8080", AccountID: 2}
	id3 := EgressIdentity{Endpoint: "http://proxy.local:8080", AccountID: 3}

	// Same account hitting risk twice must deduplicate and only isolate itself.
	b.RecordRiskEvent(id1, applenative.ErrRiskBlocked)
	b.RecordRiskEvent(id1, applenative.ErrSignInRestricted)
	if !b.IsOpen(id1) {
		t.Fatalf("expected account 1 isolated")
	}
	if b.IsOpen(id2) || b.IsOpen(id3) {
		t.Fatalf("single account non-lock risk must not trip shared egress")
	}

	// Second distinct account triggers cascade trip on shared egress.
	b.RecordRiskEvent(id2, &applenative.GSAAuthError{HTTPStatus: 403, AppleErrorCode: "-22421", Err: applenative.ErrRiskBlocked})
	if !b.IsOpen(id3) {
		t.Fatalf("two distinct accounts with risk must trip shared egress")
	}
	fp := id1.Fingerprint()
	var shared *EgressSnapshot
	for _, s := range b.Snapshots() {
		if s.Fingerprint == fp {
			cp := s
			shared = &cp
		}
	}
	if shared == nil || shared.Reason != "risk_cascade" || !shared.TrippedByRisk || shared.AffectedAccountCount != 2 {
		t.Fatalf("unexpected shared snapshot: %+v", shared)
	}
}

func TestEgressBreakerSharedRateLimitDoesNotDowngradeRisk(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	id1 := EgressIdentity{Endpoint: "http://proxy.local:9090", AccountID: 10}
	id2 := EgressIdentity{Endpoint: "http://proxy.local:9090", AccountID: 20}
	id3 := EgressIdentity{Endpoint: "http://proxy.local:9090", AccountID: 30}

	b.RecordRiskEvent(id1, applenative.ErrRateLimited)
	if b.IsOpen(id3) {
		t.Fatalf("single account rate limit should not open shared egress")
	}
	b.RecordRiskEvent(id2, &apple.Error{StatusCode: 429})
	if !b.IsOpen(id3) {
		t.Fatalf("two distinct accounts rate limited should open shared egress")
	}
	fp := id1.Fingerprint()
	var shared EgressSnapshot
	for _, s := range b.Snapshots() {
		if s.Fingerprint == fp {
			shared = s
		}
	}
	if shared.Reason != "shared_rate_limit" || shared.OpenUntil == nil || !shared.OpenUntil.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("unexpected shared rate limit snapshot: %+v", shared)
	}

	// Escalate to two-account risk cascade (30m), then observe rate limit: must not downgrade.
	b.RecordRiskEvent(id1, applenative.ErrAccountLocked)
	b.RecordRiskEvent(id2, applenative.ErrSignInRestricted)
	b.RecordRiskEvent(id2, applenative.ErrRateLimited)
	for _, s := range b.Snapshots() {
		if s.Fingerprint == fp {
			if s.Reason != "risk_cascade" || !s.TrippedByRisk || !s.OpenUntil.Equal(now.Add(30*time.Minute)) {
				t.Fatalf("rate limit downgraded risk cascade: %+v", s)
			}
		}
	}
}

func TestAntiBanGuardPaceAndPolicy(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	repo := newFakeAntiBanRepo()
	repo.directCount = 3
	s := &Service{
		repo:    repo,
		breaker: NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{}),
		now:     func() time.Time { return now },
	}
	s.antiBan.randIntn = func(int) int { return 0 }

	acctDirect := domain.Account{ID: 1, MailboxType: domain.MailboxTypeICloud}
	// Default RequireDedicatedProxy is false: direct accounts pass.
	if err := s.CheckAntiBanGuard(context.Background(), acctDirect, true); err != nil {
		t.Fatalf("default direct account should pass: %v", err)
	}
	if _, err := s.familyTransport(acctDirect); err != nil {
		t.Fatalf("default direct familyTransport should pass: %v", err)
	}

	// Enable RequireDedicatedProxy: direct write blocked, proxy-configured allowed.
	if _, err := s.UpdateAntiBanPolicy(context.Background(), domain.AntiBanPolicy{RequireDedicatedProxy: true}, "1"); err != nil {
		t.Fatalf("update policy: %v", err)
	}
	if err := s.CheckAntiBanGuard(context.Background(), acctDirect, true); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("expected ErrDedicatedProxyRequired, got %v", err)
	}
	if _, err := s.familyTransport(acctDirect); !errors.Is(err, ErrDedicatedProxyRequired) {
		t.Fatalf("expected familyTransport ErrDedicatedProxyRequired, got %v", err)
	}
	// Read ops ignore RequireDedicatedProxy.
	if err := s.CheckAntiBanGuard(context.Background(), acctDirect, false); err != nil {
		t.Fatalf("read op should bypass dedicated proxy check: %v", err)
	}

	// Panic stop blocks both write and read ops towards Apple.
	if _, err := s.UpdateAntiBanPolicy(context.Background(), domain.AntiBanPolicy{PanicStop: true, PanicStopReason: "test"}, "1"); err != nil {
		t.Fatalf("enable panic stop: %v", err)
	}
	if err := s.CheckAntiBanGuard(context.Background(), acctDirect, true); !errors.Is(err, ErrAntiBanPanicStop) {
		t.Fatalf("expected ErrAntiBanPanicStop, got %v", err)
	}
	if err := s.CheckAntiBanGuard(context.Background(), acctDirect, false); !errors.Is(err, ErrAntiBanPanicStop) {
		t.Fatalf("read op should also be blocked during panic stop, got %v", err)
	}

	// Proxy fail-closed when enabled but cipher is nil.
	acctBadProxy := domain.Account{
		ID:          2,
		MailboxType: domain.MailboxTypeICloud,
		Proxy:       &domain.AccountProxyConfig{Enabled: true, EndpointCiphertext: "bad"},
	}
	if _, err := s.accountProxy(acctBadProxy); !errors.Is(err, ErrAccountUnavailable) {
		t.Fatalf("expected fail-closed ErrAccountUnavailable, got %v", err)
	}

	// Disable panic stop and verify Risk Outcomes + Unfreeze + Overview.
	if _, err := s.UpdateAntiBanPolicy(context.Background(), domain.AntiBanPolicy{SensitiveOpMinSpacingMs: 1000}, "1"); err != nil {
		t.Fatalf("reset policy: %v", err)
	}
	s.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 10}, "us", applenative.ErrAccountLocked)
	if !s.IsAccountRiskFrozen(context.Background(), 10) {
		t.Fatalf("locked account should be frozen")
	}
	if err := s.CheckAntiBanGuard(context.Background(), domain.Account{ID: 10}, false); !errors.Is(err, ErrAccountRiskFrozen) {
		t.Fatalf("frozen account must be blocked, got %v", err)
	}
	if st, _ := repo.GetAccountRiskState(context.Background(), 10); st.State != domain.RiskStateFrozenLocked || st.FrozenUntil != nil || !st.AutoDisabled {
		t.Fatalf("unexpected locked risk state: %+v", st)
	}

	s.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 11}, "cn", applenative.ErrRiskBlocked)
	if st, _ := repo.GetAccountRiskState(context.Background(), 11); st.State != domain.RiskStateFrozenRestricted || st.FrozenUntil == nil || !st.FrozenUntil.Equal(now.Add(72*time.Hour)) || !st.AutoDisabled {
		t.Fatalf("unexpected restricted risk state: %+v", st)
	}

	// Unsupported device must NOT freeze the account or trip shared egress.
	s.ResetEgressBreaker("", true)
	unsupportedErr := &applenative.GSAAuthError{AppleErrorCode: diagUnsupportedDeviceHTTP, Err: applenative.ErrUpstreamService}
	s.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 12}, "us", unsupportedErr)
	if st, _ := repo.GetAccountRiskState(context.Background(), 12); st.State != domain.RiskStateHealthy || st.FrozenUntil != nil {
		t.Fatalf("unsupported device must not write frozen state, got: %+v", st)
	}
	if s.IsAccountRiskFrozen(context.Background(), 12) {
		t.Fatalf("unsupported device account must not be frozen")
	}
	if s.breaker.IsOpen(EgressIdentity{AccountID: 99}) {
		t.Fatalf("unsupported device must not trip shared egress")
	}

	ov, err := s.AntiBanOverview(context.Background())
	if err != nil {
		t.Fatalf("AntiBanOverview failed: %v", err)
	}
	if len(ov.FrozenAccounts) != 2 || ov.DirectSharedAccountCount != 3 || !ov.Protections["egress_cascade_breaker"] {
		t.Fatalf("unexpected overview: %+v", ov)
	}

	var woken int64
	s.SetAccountRiskWake(func(id int64) { woken = id })
	if err := s.UnfreezeAccountRisk(context.Background(), 10); err != nil {
		t.Fatalf("UnfreezeAccountRisk failed: %v", err)
	}
	if s.IsAccountRiskFrozen(context.Background(), 10) || woken != 10 {
		t.Fatalf("account 10 should be unfrozen")
	}
}

func TestWaitSensitiveOpPaceAndStoreClientLimits(t *testing.T) {
	if _, n := storeClientLimits(context.Background(), 1, 10*time.Second); n != 3 {
		t.Fatalf("expected default store attempts=3, got %d", n)
	}
	mctx := context.WithValue(context.Background(), storeMaintenanceKey{}, int64(1))
	if _, n := storeClientLimits(mctx, 1, 60*time.Second); n != 2 {
		t.Fatalf("expected maintenance store attempts=2, got %d", n)
	}

	s := &Service{repo: newFakeAntiBanRepo()}
	s.antiBan.randIntn = func(int) int { return 0 }
	start := time.Now()
	if err := s.WaitSensitiveOpPace(context.Background(), 77); err != nil {
		t.Fatalf("first pace failed: %v", err)
	}
	if err := s.WaitSensitiveOpPace(context.Background(), 77); err != nil {
		t.Fatalf("second pace failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 950*time.Millisecond {
		t.Fatalf("expected ~1s spacing, got %s", elapsed)
	}

	// Canceled context returns immediately while a wait is scheduled.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WaitSensitiveOpPace(cctx, 77); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
