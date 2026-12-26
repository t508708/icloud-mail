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
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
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

type readOnlyGuardTestRepo struct {
	*fakePhase2Repo
	nativeSessions map[int64]domain.NativeSession
}

func (r *readOnlyGuardTestRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	if s, ok := r.nativeSessions[id]; ok {
		return s, nil
	}
	return r.fakePhase2Repo.GetNativeSession(context.Background(), id)
}

func TestAntiBanGuardFirstLoginGeoAndUnknownASNAndReadOnlyEgress(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	t.Run("cross_region_allows_first_login_unknown_without_binding_and_blocks_bound_or_mismatch", func(t *testing.T) {
		repo := newFakePhase2Repo()
		svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
		svc.now = func() time.Time { return now }
		defer svc.Close()

		pol := domain.DefaultAntiBanPolicy()
		pol.BlockCrossRegionSensitive = true
		if _, err := svc.UpdateAntiBanPolicy(ctx, pol, "test"); err != nil {
			t.Fatalf("UpdateAntiBanPolicy: %v", err)
		}

		accNew := domain.Account{ID: 101, Email: "new101@icloud.com", Enabled: true}
		repo.accounts[101] = accNew
		repo.profiles[101] = domain.ProxyEgressProfile{
			AccountID:        101,
			RouteFingerprint: "direct",
			ExitIP:           "203.0.113.10",
			CountryCode:      "US",
			IPType:           domain.ProxyIPTypeResidential,
			MatchStatus:      domain.GeoMatchStatusUnknown,
			ProbedAt:         now,
		}

		// 新账号无持久化权威区域绑定 + 合法非空 CountryCode：即使 ctx 注入了 onboarding 瞬态区域，首次登录写操作必须放行。
		onboardingCtx := context.WithValue(ctx, nativeRegionContextKey{}, "us")
		if err := svc.CheckAntiBanGuard(onboardingCtx, accNew, true); err != nil {
			t.Fatalf("first-login account with unknown match and valid country code should pass, got %v", err)
		}

		// 代理国家码为空时仍严格拦截。
		repo.profiles[101] = domain.ProxyEgressProfile{
			AccountID:        101,
			RouteFingerprint: "direct",
			ExitIP:           "203.0.113.10",
			CountryCode:      "",
			IPType:           domain.ProxyIPTypeResidential,
			MatchStatus:      domain.GeoMatchStatusUnknown,
			ProbedAt:         now,
		}
		if err := svc.CheckAntiBanGuard(ctx, accNew, true); !errors.Is(err, ErrCrossRegionSensitiveBlocked) {
			t.Fatalf("empty country code must be blocked, got %v", err)
		}

		// 真正跨区不匹配仍严格拦截（即便账号尚未建立区域绑定）。
		repo.profiles[101] = domain.ProxyEgressProfile{
			AccountID:        101,
			RouteFingerprint: "direct",
			ExitIP:           "203.0.113.10",
			CountryCode:      "JP",
			IPType:           domain.ProxyIPTypeResidential,
			MatchStatus:      domain.GeoMatchStatusRegionMismatch,
			ProbedAt:         now,
		}
		if err := svc.CheckAntiBanGuard(ctx, accNew, true); !errors.Is(err, ErrCrossRegionSensitiveBlocked) {
			t.Fatalf("region mismatch must be blocked, got %v", err)
		}

		// 已建立权威区域绑定（AutoLoginConfig.Region）但画像仍为 unknown -> 严格拦截。
		repo.autoLoginCfg[102] = domain.AccountAutoLoginConfig{AccountID: 102, Region: "cn"}
		accBoundCfg := domain.Account{ID: 102, Email: "bound102@icloud.com", Enabled: true}
		repo.accounts[102] = accBoundCfg
		repo.profiles[102] = domain.ProxyEgressProfile{
			AccountID:        102,
			RouteFingerprint: "direct",
			ExitIP:           "203.0.113.11",
			CountryCode:      "US",
			IPType:           domain.ProxyIPTypeResidential,
			MatchStatus:      domain.GeoMatchStatusUnknown,
			ProbedAt:         now,
		}
		if err := svc.CheckAntiBanGuard(ctx, accBoundCfg, true); !errors.Is(err, ErrCrossRegionSensitiveBlocked) {
			t.Fatalf("bound account (autoLoginCfg.Region) with unknown geo match must be blocked, got %v", err)
		}

		// 已建立权威区域绑定（AppleStoreSession.StoreFront）但画像仍为 unknown -> 严格拦截。
		repo.storeSess[103] = store.AppleStoreSession{AccountID: 103, StoreFront: "143441-1,29"}
		accBoundStore := domain.Account{ID: 103, Email: "bound103@icloud.com", Enabled: true}
		repo.accounts[103] = accBoundStore
		repo.profiles[103] = domain.ProxyEgressProfile{
			AccountID:        103,
			RouteFingerprint: "direct",
			ExitIP:           "203.0.113.12",
			CountryCode:      "US",
			IPType:           domain.ProxyIPTypeResidential,
			MatchStatus:      domain.GeoMatchStatusUnknown,
			ProbedAt:         now,
		}
		if err := svc.CheckAntiBanGuard(ctx, accBoundStore, true); !errors.Is(err, ErrCrossRegionSensitiveBlocked) {
			t.Fatalf("bound account (storeSess.StoreFront) with unknown geo match must be blocked, got %v", err)
		}
	})

	t.Run("datacenter_guard_allows_unknown_with_non_dc_asn_or_org_and_blocks_dc_or_empty", func(t *testing.T) {
		repo := newFakePhase2Repo()
		svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
		svc.now = func() time.Time { return now }
		defer svc.Close()

		pol := domain.DefaultAntiBanPolicy()
		pol.BlockDatacenterSensitive = true
		if _, err := svc.UpdateAntiBanPolicy(ctx, pol, "test"); err != nil {
			t.Fatalf("UpdateAntiBanPolicy: %v", err)
		}

		acc := domain.Account{ID: 201, Email: "asn201@icloud.com", Enabled: true}
		repo.accounts[201] = acc

		cases := []struct {
			name    string
			profile domain.ProxyEgressProfile
			wantErr error
		}{
			{
				name: "unknown_with_asn_and_local_org_allowed",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "JP",
					ASN: "AS17676", ASOrg: "Local Regional FTTH Network", IPType: domain.ProxyIPTypeUnknown, MatchStatus: domain.GeoMatchStatusMatched,
				},
			},
			{
				name: "unknown_with_asn_only_allowed",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "US",
					ASN: "AS16509", ASOrg: "", IPType: domain.ProxyIPTypeUnknown, MatchStatus: domain.GeoMatchStatusMatched,
				},
				wantErr: ErrDatacenterSensitiveBlocked,
			},
			{
				name: "unknown_with_asn_and_non_dc_org_allowed",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "JP",
					ASN: "AS17676", ASOrg: "SoftBank BB Corp", IPType: domain.ProxyIPTypeUnknown, MatchStatus: domain.GeoMatchStatusMatched,
				},
			},
			{
				name: "unknown_with_org_only_allowed",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "JP",
					ASN: "", ASOrg: "Regional Home Fiber Co", IPType: domain.ProxyIPTypeUnknown, MatchStatus: domain.GeoMatchStatusMatched,
				},
			},
			{
				name: "unknown_without_asn_and_org_blocked",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "JP",
					ASN: "", ASOrg: "", IPType: domain.ProxyIPTypeUnknown, MatchStatus: domain.GeoMatchStatusMatched,
				},
				wantErr: ErrDatacenterSensitiveBlocked,
			},
			{
				name: "empty_iptype_even_with_asn_blocked",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "JP",
					ASN: "AS17676", ASOrg: "Regional Home Fiber Co", IPType: "", MatchStatus: domain.GeoMatchStatusMatched,
				},
				wantErr: ErrDatacenterSensitiveBlocked,
			},
			{
				name: "explicit_datacenter_blocked",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "US",
					ASN: "AS24940", ASOrg: "Hetzner Online GmbH", IPType: domain.ProxyIPTypeDatacenter, MatchStatus: domain.GeoMatchStatusDatacenterRisk,
				},
				wantErr: ErrDatacenterSensitiveBlocked,
			},
			{
				name: "unknown_with_datacenter_org_keyword_blocked",
				profile: domain.ProxyEgressProfile{
					AccountID: 201, RouteFingerprint: "direct", CountryCode: "US",
					ASN: "AS20473", ASOrg: "Vultr Cloud Hosting LLC", IPType: domain.ProxyIPTypeUnknown, MatchStatus: domain.GeoMatchStatusMatched,
				},
				wantErr: ErrDatacenterSensitiveBlocked,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				repo.profiles[201] = tc.profile
				err := svc.CheckAntiBanGuard(ctx, acc, true)
				if tc.wantErr == nil {
					if err != nil {
						t.Fatalf("expected nil error, got %v", err)
					}
				} else if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected %v, got %v", tc.wantErr, err)
				}
			})
		}
	})

	t.Run("read_only_egress_guard_separates_reads_from_writes_while_enforcing_global_stops", func(t *testing.T) {
		baseRepo := newFakePhase2Repo()
		repo := &readOnlyGuardTestRepo{
			fakePhase2Repo: baseRepo,
			nativeSessions: make(map[int64]domain.NativeSession),
		}
		cipher := newRefinementCipher(t)
		svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
		svc.now = func() time.Time { return now }
		svc.breaker.now = func() time.Time { return now }
		defer svc.Close()

		pol := domain.DefaultAntiBanPolicy()
		pol.RequireDedicatedProxy = true
		pol.BlockCrossRegionSensitive = true
		pol.BlockDatacenterSensitive = true
		if _, err := svc.UpdateAntiBanPolicy(ctx, pol, "test"); err != nil {
			t.Fatalf("UpdateAntiBanPolicy: %v", err)
		}

		// 无独立代理且无 GeoIP 画像的账号：只读守卫应放行，写守卫应拦截。
		acc := domain.Account{
			ID:           301,
			Email:        "ro301@icloud.com",
			AppleLoginID: "ro301@icloud.com",
			Enabled:      true,
			MailboxType:  domain.MailboxTypeICloud,
		}
		repo.accounts[301] = acc
		sessionCT, err := cipher.EncryptNativeSession(acc.ID, domain.NativeSessionSecrets{
			AppleID:      acc.AppleLoginID,
			ADSID:        "adsid-301",
			DSID:         "12345",
			MMEAuthToken: "mme-tok-301",
		}, acc.AppleLoginID)
		if err != nil {
			t.Fatalf("EncryptNativeSession: %v", err)
		}
		repo.nativeSessions[acc.ID] = domain.NativeSession{
			AccountID:         acc.ID,
			AppleID:           acc.AppleLoginID,
			Status:            "authenticated",
			SessionCiphertext: sessionCT,
		}

		if _, finish, err := svc.guardReadOnlyEgress(ctx, acc); err != nil {
			t.Fatalf("guardReadOnlyEgress should allow unproxied read op, got %v", err)
		} else {
			finish(nil)
		}
		if _, finish, err := svc.guardAccountReadOnlyEgress(ctx, acc.ID); err != nil {
			t.Fatalf("guardAccountReadOnlyEgress should allow unproxied read op, got %v", err)
		} else {
			finish(nil)
		}
		if _, _, err := svc.guardEgress(ctx, acc); !errors.Is(err, ErrDedicatedProxyRequired) {
			t.Fatalf("guardEgress should block unproxied write op with ErrDedicatedProxyRequired, got %v", err)
		}
		if _, _, err := svc.guardAccountEgress(ctx, acc.ID); !errors.Is(err, ErrDedicatedProxyRequired) {
			t.Fatalf("guardAccountEgress should block unproxied write op with ErrDedicatedProxyRequired, got %v", err)
		}

		// 验证带真实 authenticated NativeSession 时：
		// - 写入口（withNativeHMEOnce / NativeHMEGenerate）在 guardAccountEgress 精确被 ErrDedicatedProxyRequired 拦截；
		// - 当仅启用 Geo/Datacenter 写拦截（无 GeoIP 画像）时，写入口被 ErrProxyGeoNotReady 拦截，
		//   而只读入口（withNativeHMEReadOnce / NativeHMEList / ResolveNativeIMAPAuth / RefreshFamilyStatus）均越过只读守卫不被写策略误拦。
		if err := svc.withNativeHMEOnce(ctx, acc.ID, func(*applenative.HMEClient) error {
			t.Fatalf("write callback must not execute when blocked by guardAccountEgress")
			return nil
		}); !errors.Is(err, ErrDedicatedProxyRequired) {
			t.Fatalf("withNativeHMEOnce (write op) must be blocked by ErrDedicatedProxyRequired, got %v", err)
		}

		polGeoOnly := pol
		polGeoOnly.RequireDedicatedProxy = false
		if _, err := svc.UpdateAntiBanPolicy(ctx, polGeoOnly, "test"); err != nil {
			t.Fatalf("UpdateAntiBanPolicy geo-only: %v", err)
		}
		if err := svc.withNativeHMEOnce(ctx, acc.ID, func(*applenative.HMEClient) error {
			t.Fatalf("write callback must not execute when blocked by ErrProxyGeoNotReady")
			return nil
		}); !errors.Is(err, ErrProxyGeoNotReady) {
			t.Fatalf("withNativeHMEOnce (write op) must be blocked by ErrProxyGeoNotReady, got %v", err)
		}
		if err := svc.withNativeHMEReadOnce(ctx, acc.ID, func(*applenative.HMEClient) error { return nil }); errors.Is(err, ErrProxyGeoNotReady) || errors.Is(err, ErrCrossRegionSensitiveBlocked) || errors.Is(err, ErrDatacenterSensitiveBlocked) {
			t.Fatalf("withNativeHMEReadOnce must bypass write-only Geo/DC guards, got %v", err)
		}
		if _, err := svc.NativeHMEList(ctx, acc.ID); errors.Is(err, ErrProxyGeoNotReady) || errors.Is(err, ErrCrossRegionSensitiveBlocked) || errors.Is(err, ErrDatacenterSensitiveBlocked) {
			t.Fatalf("NativeHMEList must use read-only egress guard, got %v", err)
		}
		if _, err := svc.ResolveNativeIMAPAuth(ctx, acc.ID, false); errors.Is(err, ErrProxyGeoNotReady) || errors.Is(err, ErrCrossRegionSensitiveBlocked) || errors.Is(err, ErrDatacenterSensitiveBlocked) {
			t.Fatalf("ResolveNativeIMAPAuth must use read-only egress guard, got %v", err)
		}
		if _, err := svc.RefreshFamilyStatus(ctx, acc.ID); errors.Is(err, ErrProxyGeoNotReady) || errors.Is(err, ErrCrossRegionSensitiveBlocked) || errors.Is(err, ErrDatacenterSensitiveBlocked) {
			t.Fatalf("RefreshFamilyStatus must use read-only egress guard, got %v", err)
		}

		// 全局红线（PanicStop / 账号冻结 / 出口熔断）对 guardReadOnlyEgress 依然生效。
		polPanic := pol
		polPanic.PanicStop = true
		polPanic.PanicStopReason = "drill"
		if _, err := svc.UpdateAntiBanPolicy(ctx, polPanic, "test"); err != nil {
			t.Fatalf("enable panic stop: %v", err)
		}
		if _, _, err := svc.guardReadOnlyEgress(ctx, acc); !errors.Is(err, ErrAntiBanPanicStop) {
			t.Fatalf("guardReadOnlyEgress must still enforce PanicStop, got %v", err)
		}
		if _, err := svc.UpdateAntiBanPolicy(ctx, pol, "test"); err != nil {
			t.Fatalf("disable panic stop: %v", err)
		}

		// 账号冻结
		if err := repo.UpsertAccountRiskState(ctx, domain.AccountRiskState{
			AccountID: acc.ID, State: domain.RiskStateFrozenLocked, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertAccountRiskState: %v", err)
		}
		if _, _, err := svc.guardReadOnlyEgress(ctx, acc); !errors.Is(err, ErrAccountRiskFrozen) {
			t.Fatalf("guardReadOnlyEgress must still enforce account risk freeze, got %v", err)
		}
		if err := repo.ClearAccountRiskState(ctx, acc.ID); err != nil {
			t.Fatalf("ClearAccountRiskState: %v", err)
		}

		// 出口熔断
		svc.breaker.RecordRiskEvent(EgressIdentity{AccountID: acc.ID}, applenative.ErrAccountLocked)
		if _, _, err := svc.guardReadOnlyEgress(ctx, acc); !errors.Is(err, ErrEgressOpen) {
			t.Fatalf("guardReadOnlyEgress must still enforce open egress breaker, got %v", err)
		}
	})
}
