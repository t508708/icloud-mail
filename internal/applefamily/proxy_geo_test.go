package applefamily

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestProxyGeoPersistenceFencedByCurrentAuthenticatedConfig(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	repo := newRefinementAntiBanRepo()
	cipher := newRefinementCipher(t)
	svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	oldProxy := netproxy.Config{Endpoint: "http://old-user:old-pass@127.0.0.1:18080"}
	newProxy := netproxy.Config{Endpoint: "http://new-user:new-pass@127.0.0.1:18080"}
	oldCiphertext, err := cipher.EncryptAccountProxyValue(71, "endpoint", oldProxy.Endpoint)
	if err != nil {
		t.Fatalf("encrypt old proxy: %v", err)
	}
	newCiphertext, err := cipher.EncryptAccountProxyValue(71, "endpoint", newProxy.Endpoint)
	if err != nil {
		t.Fatalf("encrypt new proxy: %v", err)
	}
	account := domain.Account{
		ID: 71, Email: "proxy71@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 71, Enabled: true, EndpointCiphertext: oldCiphertext, Revision: 9},
	}
	repo.accounts[71] = account

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	svc.SetProxyGeoProbeHooks([]string{"https://geo.test/"}, func(ctx context.Context, _ netproxy.Config, endpoint string) (int, []byte, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return 200, []byte(`{"success":true,"ip":"203.0.113.71","country_code":"US","timezone":{"id":"America/New_York"},"connection":{"asn":7922,"org":"Comcast","isp":"Comcast"}}`), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	})
	svc.SetProxyDNSProbeHook(func(_ context.Context, _ netproxy.Config, endpoint string) (int, []byte, error) {
		if endpoint != proxyDNSProbeEndpoint {
			return 404, nil, nil
		}
		return 200, []byte(`{"dns":{"ip":"9.9.9.9"}}`), nil
	})

	type result struct {
		profile domain.ProxyEgressProfile
		err     error
	}
	done := make(chan result, 1)
	go func() {
		profile, probeErr := svc.ProbeProxyEgressProfile(context.Background(), account, oldProxy)
		done <- result{profile: profile, err: probeErr}
	}()
	<-started
	repo.mu.Lock()
	changed := account
	changed.Proxy = &domain.AccountProxyConfig{AccountID: 71, Enabled: true, EndpointCiphertext: newCiphertext, Revision: 9}
	repo.accounts[71] = changed
	repo.mu.Unlock()
	close(release)

	got := <-done
	if got.err != nil {
		t.Fatalf("probe: %v", got.err)
	}
	if !strings.Contains(got.profile.MatchDetail, "dns_egress=9.9.9.9") {
		t.Fatalf("missing DNS observation: %q", got.profile.MatchDetail)
	}
	if repo.getUpsertProfileCalls() != 0 {
		t.Fatalf("changed proxy credentials must fence persistence")
	}
	if _, exists := repo.profiles[71]; exists {
		t.Fatalf("stale probe unexpectedly persisted")
	}

	if _, err := svc.ProbeProxyEgressProfile(context.Background(), changed, oldProxy); err != nil {
		t.Fatalf("draft probe: %v", err)
	}
	if repo.getUpsertProfileCalls() != 0 {
		t.Fatalf("draft credentials must remain preview-only")
	}
}

func TestProxyDNSObservationFailureIsInformational(t *testing.T) {
	repo := newRefinementAntiBanRepo()
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	defer svc.Close()
	account := domain.Account{ID: 72, Email: "direct72@icloud.com", Enabled: true}
	repo.accounts[72] = account
	svc.SetProxyGeoProbeHooks([]string{"https://geo.test/"}, func(_ context.Context, _ netproxy.Config, _ string) (int, []byte, error) {
		return 200, []byte(`{"success":true,"ip":"198.51.100.72","country_code":"US","connection":{"asn":7922,"org":"Comcast","isp":"Comcast"}}`), nil
	})
	svc.SetProxyDNSProbeHook(func(_ context.Context, _ netproxy.Config, _ string) (int, []byte, error) {
		return 503, nil, nil
	})

	profile, err := svc.ProbeProxyEgressProfile(context.Background(), account, netproxy.Config{})
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if profile.MatchStatus != domain.GeoMatchStatusUnknown {
		t.Fatalf("DNS observation changed match status: %q", profile.MatchStatus)
	}
	if !strings.HasSuffix(profile.MatchDetail, "dns_egress=unknown") {
		t.Fatalf("unexpected DNS failure detail: %q", profile.MatchDetail)
	}
}

func TestProxyGeoDeleteInvalidatesInFlightAndAllowsImmediateReprobe(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)
	repo := newRefinementAntiBanRepo()
	cipher := newRefinementCipher(t)
	svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	oldProxy := netproxy.Config{Endpoint: "http://old-u:old-p@127.0.0.1:18101"}
	newProxy := netproxy.Config{Endpoint: "http://new-u:new-p@127.0.0.1:18102"}
	oldCT, err := cipher.EncryptAccountProxyValue(73, "endpoint", oldProxy.Endpoint)
	if err != nil {
		t.Fatalf("encrypt old: %v", err)
	}
	newCT, err := cipher.EncryptAccountProxyValue(73, "endpoint", newProxy.Endpoint)
	if err != nil {
		t.Fatalf("encrypt new: %v", err)
	}
	repo.accounts[73] = domain.Account{
		ID: 73, Email: "proxy73@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 73, Enabled: true, EndpointCiphertext: oldCT, Revision: 1},
	}

	oldStarted := make(chan struct{})
	releaseOld := make(chan struct{})
	newPersisted := make(chan struct{}, 1)
	svc.SetProxyGeoProbeHooks([]string{"https://geo.test/"}, func(ctx context.Context, proxy netproxy.Config, _ string) (int, []byte, error) {
		if proxy.Endpoint == oldProxy.Endpoint {
			close(oldStarted)
			select {
			case <-releaseOld:
				return 200, []byte(`{"success":true,"ip":"198.51.100.1","country_code":"US","connection":{"asn":7922,"org":"Comcast"}}`), nil
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			}
		}
		select {
		case newPersisted <- struct{}{}:
		default:
		}
		return 200, []byte(`{"success":true,"ip":"203.0.113.2","country_code":"US","connection":{"asn":7922,"org":"Comcast"}}`), nil
	})
	svc.SetProxyDNSProbeHook(func(_ context.Context, _ netproxy.Config, _ string) (int, []byte, error) {
		return 200, []byte(`{"dns":{"ip":"1.1.1.1"}}`), nil
	})

	svc.ProbeAccountProxyEgressAsync(73)
	<-oldStarted

	// 代理切到新节点并执行 DeleteAccountProxyEgressProfile：必须立刻允许新探针启动，不被旧 in-flight 吞掉。
	repo.mu.Lock()
	repo.accounts[73] = domain.Account{
		ID: 73, Email: "proxy73@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 73, Enabled: true, EndpointCiphertext: newCT, Revision: 2},
	}
	repo.mu.Unlock()
	if err := svc.DeleteAccountProxyEgressProfile(context.Background(), 73); err != nil {
		t.Fatalf("delete profile: %v", err)
	}
	svc.ProbeAccountProxyEgressAsync(73)

	select {
	case <-newPersisted:
	case <-time.After(3 * time.Second):
		t.Fatalf("new proxy probe was blocked by stale in-flight probe")
	}

	// 等新画像落库后再放行旧探针，确保旧探针不会覆盖新画像
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		repo.mu.Lock()
		got, ok := repo.profiles[73]
		repo.mu.Unlock()
		if ok && got.ExitIP == "203.0.113.2" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseOld)
	time.Sleep(50 * time.Millisecond)

	repo.mu.Lock()
	finalProfile := repo.profiles[73]
	repo.mu.Unlock()
	if finalProfile.ExitIP != "203.0.113.2" {
		t.Fatalf("expected new proxy profile 203.0.113.2 to remain intact, got %+v", finalProfile)
	}
}

type trustedPhoneRiskRepo struct {
	*refinementAntiBanRepo
	snapshots []domain.TrustedPhoneSnapshot
}

func (r *trustedPhoneRiskRepo) ListLatestTrustedPhoneSnapshots(context.Context) ([]domain.TrustedPhoneSnapshot, error) {
	return r.snapshots, nil
}

func TestRiskGraphSkipsStaleTrustedPhoneSnapshotAfterLoginChange(t *testing.T) {
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	base := newRefinementAntiBanRepo()
	base.accounts[1] = domain.Account{ID: 1, Email: "a1@icloud.com", AppleLoginID: "new-a1@icloud.com", Enabled: true}
	base.accounts[2] = domain.Account{ID: 2, Email: "a2@icloud.com", AppleLoginID: "a2@icloud.com", Enabled: true}
	repo := &trustedPhoneRiskRepo{
		refinementAntiBanRepo: base,
		snapshots: []domain.TrustedPhoneSnapshot{
			{
				AccountID: 1, AccountIdentity: "old-a1@icloud.com", Source: "native", ObservedAt: now,
				Phones: []domain.TrustedPhoneObservation{{Fingerprint: "fp-shared", DialCode: "+1", LastDigits: "88", MaskedSample: "+1 *** 88"}},
			},
			{
				AccountID: 2, AccountIdentity: "a2@icloud.com", Source: "native", ObservedAt: now,
				Phones: []domain.TrustedPhoneObservation{{Fingerprint: "fp-shared", DialCode: "+1", LastDigits: "88", MaskedSample: "+1 *** 88"}},
			},
		},
	}
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	graph, err := svc.AntiBanRiskGraph(context.Background())
	if err != nil {
		t.Fatalf("AntiBanRiskGraph: %v", err)
	}
	if len(graph.TrustedPhoneClusters) != 0 {
		t.Fatalf("stale phone snapshot from prior login identity must be skipped, got %+v", graph.TrustedPhoneClusters)
	}
}

func TestProxyGeoProbeUsesDedicatedUserAgentAndJitterBounds(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true,"ip":"198.51.100.1"}`))
	}))
	defer srv.Close()

	status, _, err := defaultProxyGeoFetch(context.Background(), netproxy.Config{}, srv.URL)
	if err != nil || status != http.StatusOK {
		t.Fatalf("defaultProxyGeoFetch failed: status=%d err=%v", status, err)
	}
	if gotUA != "icloud-mail-egress-probe/1.0" {
		t.Fatalf("User-Agent = %q, want %q", gotUA, "icloud-mail-egress-probe/1.0")
	}
	if strings.Contains(gotUA, "Safari") || strings.Contains(gotUA, "Mozilla") {
		t.Fatalf("User-Agent must not mimic Safari/Mozilla: %q", gotUA)
	}

	base := 6 * time.Hour
	minWant := time.Duration(float64(base) * 0.85)
	maxWant := time.Duration(float64(base) * 1.15)
	for i := 0; i < 100; i++ {
		d := proxyEgressProbeIntervalWithJitter(base)
		if d < minWant || d > maxWant {
			t.Fatalf("proxyEgressProbeIntervalWithJitter(6h) = %v, want [%v, %v]", d, minWant, maxWant)
		}
	}
}

func TestDefaultEgressFallbackAndGeoPersistence(t *testing.T) {
	prev := netproxy.DefaultEgress()
	prevPolicy := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetDefaultEgress(prev)
		netproxy.SetDefaultPolicy(prevPolicy)
	})
	netproxy.SetDefaultPolicy(netproxy.Policy{BlockPrivate: false})
	fallback := netproxy.Config{Endpoint: "http://host.docker.internal:17902"}
	netproxy.SetDefaultEgress(fallback)

	svc := New(newRefinementAntiBanRepo(), nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	defer svc.Close()

	acc := domain.Account{ID: 88, Email: "fallback@icloud.com", Enabled: true}
	got, err := svc.accountProxy(acc)
	if err != nil {
		t.Fatalf("accountProxy fallback: %v", err)
	}
	if got.Endpoint != fallback.Endpoint {
		t.Fatalf("accountProxy endpoint = %q, want %q", got.Endpoint, fallback.Endpoint)
	}
	if !proxyGeoEligible(acc) {
		t.Fatal("account without dedicated proxy should be geo-eligible when DefaultEgress is configured")
	}

	// Direct empty proxy must not persist while DefaultEgress is active.
	if _, ok := svc.proxyGeoPersistenceRevision(acc, netproxy.Config{}); ok {
		t.Fatal("direct proxy must not be accepted for persistence while DefaultEgress is active")
	}
	// Unsaved ad-hoc proxy must not persist.
	if _, ok := svc.proxyGeoPersistenceRevision(acc, netproxy.Config{Endpoint: "http://203.0.113.99:8080"}); ok {
		t.Fatal("unsaved ad-hoc proxy must not be accepted for persistence")
	}
	// Matching DefaultEgress must persist and match isProxyEgressProfileCurrent.
	if rev, ok := svc.proxyGeoPersistenceRevision(acc, fallback); !ok || rev == "" {
		t.Fatalf("matching DefaultEgress should persist, got ok=%v rev=%q", ok, rev)
	}
	identity, err := accountEgressIdentity(fallback)
	if err != nil {
		t.Fatalf("accountEgressIdentity: %v", err)
	}
	if !svc.isProxyEgressProfileCurrent(acc, domain.ProxyEgressProfile{RouteFingerprint: identity.Fingerprint()}) {
		t.Fatal("profile bound to DefaultEgress fingerprint should be current")
	}
	if svc.isProxyEgressProfileCurrent(acc, domain.ProxyEgressProfile{RouteFingerprint: "direct"}) {
		t.Fatal("direct profile should be stale when DefaultEgress is active")
	}
}
