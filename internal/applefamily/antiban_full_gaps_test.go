package applefamily

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fullGapsRepo struct {
	*fakeAntiBanRepo
	mu           sync.Mutex
	events       []domain.AccountAntiBanEvent
	accounts     []domain.Account
	devices      []domain.NativeDevice
	profiles     map[int64]domain.ProxyEgressProfile
	profileSaved chan domain.ProxyEgressProfile
	eventStarted chan struct{}
	eventHold    <-chan struct{}
	accountReads atomic.Int32
}

func newFullGapsRepo() *fullGapsRepo {
	return &fullGapsRepo{fakeAntiBanRepo: newFakeAntiBanRepo(), profiles: make(map[int64]domain.ProxyEgressProfile)}
}

func (r *fullGapsRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.accountReads.Add(1)
	for _, a := range r.accounts {
		if a.ID == id {
			return a, nil
		}
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *fullGapsRepo) ListAccounts(context.Context) ([]domain.Account, error) {
	return r.accounts, nil
}

func (r *fullGapsRepo) GetNativeSession(context.Context, int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *fullGapsRepo) GetFamilySnapshot(context.Context, int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func (r *fullGapsRepo) GetAppleStoreSession(context.Context, int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *fullGapsRepo) ListFamilyOverview(context.Context, string, string, int, int) ([]store.FamilyOverviewRow, int, error) {
	return nil, 0, nil
}

func (r *fullGapsRepo) ListFamilyGroupAccountIDs(context.Context, int64) (string, []int64, error) {
	return "household", []int64{3, 2, 1, 2}, nil
}

func (r *fullGapsRepo) ListNativeDeviceCiphertexts(context.Context) ([]domain.NativeDevice, error) {
	return r.devices, nil
}

func (r *fullGapsRepo) RecordAccountAntiBanEvent(ctx context.Context, event domain.AccountAntiBanEvent) error {
	if r.eventHold != nil {
		r.eventStarted <- struct{}{}
		select {
		case <-r.eventHold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	event.ID = int64(len(r.events) + 1)
	r.events = append(r.events, event)
	return nil
}

func (r *fullGapsRepo) ListAccountAntiBanEventsSince(_ context.Context, kind string, since time.Time) ([]domain.AccountAntiBanEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var matching []domain.AccountAntiBanEvent
	for _, event := range r.events {
		if (kind == "" || kind == event.Kind) && !event.CreatedAt.Before(since) {
			matching = append(matching, event)
		}
	}
	return matching, nil
}

func (r *fullGapsRepo) CountAccountAntiBanEventsSince(ctx context.Context, id int64, kind string, since time.Time) (int, error) {
	events, err := r.ListAccountAntiBanEventsSince(ctx, kind, since)
	n := 0
	for _, event := range events {
		if event.AccountID == id {
			n++
		}
	}
	return n, err
}

func (r *fullGapsRepo) UpsertAccountProxyEgressProfile(_ context.Context, p domain.ProxyEgressProfile) error {
	r.mu.Lock()
	r.profiles[p.AccountID] = p
	r.mu.Unlock()
	if r.profileSaved != nil {
		r.profileSaved <- p
	}
	return nil
}

func (r *fullGapsRepo) GetAccountProxyEgressProfile(_ context.Context, id int64) (domain.ProxyEgressProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.profiles[id]; ok {
		return p, nil
	}
	return domain.ProxyEgressProfile{}, store.ErrNotFound
}

func (r *fullGapsRepo) ListAccountProxyEgressProfiles(context.Context) ([]domain.ProxyEgressProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var profiles []domain.ProxyEgressProfile
	for _, p := range r.profiles {
		profiles = append(profiles, p)
	}
	return profiles, nil
}

func fullGapsClock() time.Time { return time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC) }

func TestAntiBanFullGapsFamilyObservation(t *testing.T) {
	ctx := context.Background()
	repo := newFullGapsRepo()
	s := &Service{repo: repo, now: fullGapsClock}
	s.RecordAccountRiskOutcome(ctx, domain.Account{ID: 1}, "US", applenative.ErrAccountLocked)
	if got := len(repo.events); got != 2 {
		t.Fatalf("observation events = %d; want one per peer", got)
	}
	if err := s.CheckFamilyObserveGuard(ctx, 1); err != nil {
		t.Fatalf("trigger should not receive its own cooldown: %v", err)
	}
	restarted := &Service{repo: repo, now: fullGapsClock}
	if _, err := restarted.RestoreEgressBreakerStates(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.StartFamilyMemberAddWithOptions(ctx, 5, 2, 1, nil, MemberAddOptions{}); !errors.Is(err, ErrFamilyRiskObserveCooldown) {
		t.Fatalf("add with observed target: %v", err)
	}
	if err := restarted.executePlusPurchase(ctx, domain.Account{ID: 2}, &PurchaseOutcome{}); !errors.Is(err, ErrFamilyRiskObserveCooldown) {
		t.Fatalf("subscription with observed account: %v", err)
	}
	if err := restarted.CheckAntiBanGuard(ctx, domain.Account{ID: 2}, false); err != nil {
		t.Fatalf("observation should not block reads: %v", err)
	}
	if err := restarted.ClearFamilyRiskObservation(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := restarted.UnfreezeAccountRisk(ctx, 1); err != nil {
		t.Fatal(err)
	}
	restarted = &Service{repo: repo, now: fullGapsClock}
	if err := restarted.CheckFamilyObserveGuard(ctx, 2); err != nil {
		t.Fatalf("cleared cooldown returned after restart: %v", err)
	}
	graph, err := restarted.AntiBanRiskGraph(ctx)
	if err != nil || len(graph.FamilyContagion) != 1 {
		t.Fatalf("family contagion = %+v, %v", graph.FamilyContagion, err)
	}
	got := graph.FamilyContagion[0]
	if !slices.Equal(got.ObservingAccountIDs, []int64{3}) || got.ObserveUntil == nil ||
		!got.ObserveUntil.Equal(fullGapsClock().Add(6*time.Hour)) || got.ObserveReason != "APPLE_ACCOUNT_LOCKED" {
		t.Fatalf("family contagion = %+v", got)
	}
	expired := &Service{repo: repo, now: func() time.Time { return fullGapsClock().Add(6 * time.Hour) }}
	if err := expired.CheckFamilyObserveGuard(ctx, 3); err != nil {
		t.Fatalf("elapsed cooldown remained active: %v", err)
	}
}

func fullGapsCipher(t *testing.T) *secure.Cipher {
	t.Helper()
	cipher, err := secure.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func TestAntiBanFullGapsProxyProbe(t *testing.T) {
	repo := newFullGapsRepo()
	repo.profileSaved = make(chan domain.ProxyEgressProfile, 4)
	s := &Service{repo: repo, cipher: fullGapsCipher(t), now: fullGapsClock}
	for _, id := range []int64{1, 2, 3, 4, 5} {
		ciphertext, err := s.cipher.EncryptAccountProxyValue(id, "endpoint", "http://proxy.example:8080")
		if err != nil {
			t.Fatal(err)
		}
		repo.accounts = append(repo.accounts, domain.Account{
			ID: id, Enabled: id != 4,
			Proxy: &domain.AccountProxyConfig{Enabled: id != 5, EndpointCiphertext: ciphertext},
		})
	}
	repo.profiles[2] = domain.ProxyEgressProfile{AccountID: 2, ProbedAt: fullGapsClock()}
	repo.profiles[3] = domain.ProxyEgressProfile{AccountID: 3, ProbedAt: fullGapsClock().Add(-13 * time.Hour)}
	started, unblock := make(chan struct{}, 4), make(chan struct{})
	var calls atomic.Int32
	s.SetProxyGeoProbeHooks([]string{"https://geo.example"}, func(ctx context.Context, proxy netproxy.Config, endpoint string) (int, []byte, error) {
		calls.Add(1)
		started <- struct{}{}
		if endpoint != "https://geo.example" || proxy.Endpoint == "" {
			return 0, nil, errors.New("unexpected route")
		}
		select {
		case <-unblock:
			return 200, []byte(`{"ip":"203.0.113.10","country_code":"US","timezone":"America/New_York","asn":"AS64500"}`), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	})
	s.ProbeAccountProxyEgressAsync(1)
	fullGapsReceive(t, started)
	for range 20 {
		s.ProbeAccountProxyEgressAsync(1)
	}
	close(unblock)
	first := fullGapsReceive(t, repo.profileSaved)
	if first.AccountID != 1 || first.ExitIP != "203.0.113.10" || first.ExitSubnet24 != "203.0.113.0/24" || first.CountryCode != "US" {
		t.Fatalf("profile = %+v", first)
	}
	s.runProxyEgressProbeSweep(context.Background(), func() time.Duration { return 0 })
	if next := fullGapsReceive(t, repo.profileSaved); next.AccountID != 3 || calls.Load() != 2 {
		t.Fatalf("sweep saved %+v and made %d probes", next, calls.Load())
	}
	if _, err := s.UpdateAntiBanPolicy(context.Background(), domain.AntiBanPolicy{PanicStop: true}, "operator"); err != nil {
		t.Fatal(err)
	}
	s.runProxyEgressProbeSweep(context.Background(), func() time.Duration { t.Fatal("panic stop entered sweep"); return 0 })
	gen, ok := s.claimProxyGeoProbe(3)
	if !ok {
		t.Fatal("sweep left an in-flight entry")
	}
	s.probeClaimedProxyEgress(context.Background(), 3, gen, false)
	if calls.Load() != 2 {
		t.Fatalf("panic stop made a probe; total = %d", calls.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.RunProxyEgressProbeLoop(ctx, 0)
}

func fullGapsReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for background work")
		var zero T
		return zero
	}
}

func TestAntiBanFullGapsHardwareClusters(t *testing.T) {
	repo := newFullGapsRepo()
	s := &Service{repo: repo, cipher: fullGapsCipher(t), now: fullGapsClock}
	for i, serial := range []string{"ABCDEF1234", " abcdef1234 ", "ABCDEF1234", "DIFFERENT", "OTHER"} {
		id := int64(i + 1)
		identifier := "YWJjZGUtfg=="
		if i%2 == 0 {
			identifier = strings.TrimRight(identifier, "=")
		}
		if i == 3 {
			identifier = "ZGlzdGluY3Q="
		}
		ciphertext, err := s.cipher.EncryptNativeDevice(id, domain.NativeDeviceSecrets{SerialNumber: serial, IdentifierB64: identifier})
		if err != nil {
			t.Fatal(err)
		}
		repo.accounts = append(repo.accounts, domain.Account{ID: id, Enabled: i != 2})
		if i == 4 {
			ciphertext = "invalid"
		}
		repo.devices = append(repo.devices, domain.NativeDevice{AccountID: id, DeviceCiphertext: ciphertext})
	}
	repo.devices = append(repo.devices, repo.devices[0])
	graph, err := s.AntiBanRiskGraph(context.Background())
	if err != nil || len(graph.HardwareClusters) != 2 {
		t.Fatalf("hardware clusters = %+v, %v", graph.HardwareClusters, err)
	}
	for _, cluster := range graph.HardwareClusters {
		if cluster.AccountCount != 2 || !slices.Equal(cluster.AccountIDs, []int64{1, 2}) || cluster.Severity != domain.RiskSeverityCritical ||
			strings.Contains(cluster.HardwareKey, "ABCDEF") || strings.Contains(cluster.HardwareKey, "YWJjZG") {
			t.Fatalf("hardware cluster = %+v", cluster)
		}
	}
	s.cipher = nil
	graph, err = s.AntiBanRiskGraph(context.Background())
	if err != nil || graph.HardwareClusters == nil || len(graph.HardwareClusters) != 0 {
		t.Fatalf("graph without cipher = %+v, %v", graph.HardwareClusters, err)
	}
}

func TestAntiBanFullGapsVelocity(t *testing.T) {
	ctx := context.Background()
	repo := newFullGapsRepo()
	s := &Service{repo: repo, now: fullGapsClock}
	for kind, n := range map[string]int{
		domain.AntiBanEventKindGiftCardRedeem: 3, domain.AntiBanEventKindFamilyChange: 6,
		domain.AntiBanEventKindICloudPlusSub: 2, domain.AntiBanEventKindSensitiveOp: 4,
	} {
		for i := range n + 1 {
			at := fullGapsClock().Add(-time.Duration(i) * time.Minute)
			if i == n {
				at = at.Add(-24 * time.Hour)
			}
			if err := repo.RecordAccountAntiBanEvent(ctx, domain.AccountAntiBanEvent{
				AccountID: 1, Kind: kind, Reason: "detail-not-kind", CreatedAt: at,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	graph, err := s.AntiBanRiskGraph(ctx)
	if err != nil || len(graph.VelocityAlerts) != 3 {
		t.Fatalf("velocity alerts = %+v, %v", graph.VelocityAlerts, err)
	}
	for i, want := range []struct {
		kind, severity string
		count          int
	}{
		{domain.AntiBanEventKindFamilyChange, domain.RiskSeverityCritical, 6},
		{"detail-not-kind", domain.RiskSeverityWarn, 4},
		{domain.AntiBanEventKindGiftCardRedeem, domain.RiskSeverityWarn, 3},
	} {
		got := graph.VelocityAlerts[i]
		if got.OpKind != want.kind || got.Count24h != want.count || got.Severity != want.severity {
			t.Fatalf("velocity alert = %+v; want %+v", got, want)
		}
	}
}

func TestAntiBanFullGapsEventWriterIsBounded(t *testing.T) {
	repo := newFullGapsRepo()
	unblock := make(chan struct{})
	defer close(unblock)
	repo.eventHold = unblock
	repo.eventStarted = make(chan struct{}, maxConcurrentSensitiveOpEventLog+1)
	s := &Service{repo: repo}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range maxConcurrentSensitiveOpEventLog + 5 {
		s.RecordSensitiveBusinessEvent(ctx, 1, domain.AntiBanEventKindFamilyChange, "remove_member")
	}
	for range maxConcurrentSensitiveOpEventLog {
		fullGapsReceive(t, repo.eventStarted)
	}
	if inFlight := len(s.antiBan.sensitiveOpEventSem); inFlight != maxConcurrentSensitiveOpEventLog {
		t.Fatalf("in-flight event writers = %d", inFlight)
	}
}

func TestAntiBanFullGapsCanceledPaceDoesNotReserve(t *testing.T) {
	s := &Service{repo: newFullGapsRepo(), now: fullGapsClock}
	s.antiBan.randIntn = func(int) int { return 0 }
	account := domain.Account{ID: 1}
	if err := s.WaitSensitiveOpPaceForAccount(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	before := s.antiBan.lastSensitiveOp[1]
	egressBefore := s.antiBan.lastEgressSensitiveOp["direct"]
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.WaitSensitiveOpPaceForAccount(ctx, account); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled pace = %v", err)
	}
	if s.antiBan.lastSensitiveOp[1] != before || s.antiBan.lastEgressSensitiveOp["direct"] != egressBefore {
		t.Fatal("a canceled waiter advanced pacing")
	}
}

func TestAntiBanFullGapsEgressTrackingPrunesIdleKeys(t *testing.T) {
	now := fullGapsClock()
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	p, err := b.Begin(EgressIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	var seq uint64
	b.SetOnSequencedStateChange(func(_ context.Context, _ string, value uint64, _ string, _ *time.Time, _ bool, _ int) { seq = value })
	b.Observe(p, stubNetErr{})
	original := seq
	now = now.Add(2 * time.Hour)
	if _, err := b.Begin(EgressIdentity{AccountID: 4, Endpoint: "http://next.example"}); err != nil {
		t.Fatal(err)
	}
	if b.isLatestPersistSequence(p.key, original) || len(b.touchedKeys) != 0 || len(b.persistSeq) != 0 {
		t.Fatal("idle circuit left tracking data behind")
	}
	p, err = b.Begin(EgressIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	b.Observe(p, stubNetErr{})
	if seq <= original || !b.isLatestPersistSequence(p.key, seq) {
		t.Fatal("sequence reused after eviction")
	}
}
