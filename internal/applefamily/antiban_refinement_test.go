package applefamily

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
)

type refinementAntiBanRepo struct {
	*fakePhase2Repo
	refMu              sync.Mutex
	upsertProfileCalls int
	deletedProfileIDs  []int64
	listEventsErr      error
}

func newRefinementAntiBanRepo() *refinementAntiBanRepo {
	return &refinementAntiBanRepo{
		fakePhase2Repo: newFakePhase2Repo(),
	}
}

func (r *refinementAntiBanRepo) UpsertAccountProxyEgressProfile(ctx context.Context, profile domain.ProxyEgressProfile) error {
	r.refMu.Lock()
	r.upsertProfileCalls++
	r.refMu.Unlock()
	return r.fakePhase2Repo.UpsertAccountProxyEgressProfile(ctx, profile)
}

func (r *refinementAntiBanRepo) DeleteAccountProxyEgressProfile(_ context.Context, accountID int64) error {
	r.refMu.Lock()
	r.deletedProfileIDs = append(r.deletedProfileIDs, accountID)
	r.refMu.Unlock()
	r.fakePhase2Repo.mu.Lock()
	delete(r.fakePhase2Repo.profiles, accountID)
	r.fakePhase2Repo.mu.Unlock()
	return nil
}

func (r *refinementAntiBanRepo) ListAccountAntiBanEventsSince(ctx context.Context, kind string, since time.Time) ([]domain.AccountAntiBanEvent, error) {
	r.refMu.Lock()
	err := r.listEventsErr
	r.refMu.Unlock()
	if err != nil {
		return nil, err
	}
	return r.fakePhase2Repo.ListAccountAntiBanEventsSince(ctx, kind, since)
}

func (r *refinementAntiBanRepo) getUpsertProfileCalls() int {
	r.refMu.Lock()
	defer r.refMu.Unlock()
	return r.upsertProfileCalls
}

func (r *refinementAntiBanRepo) getDeletedProfileIDs() []int64 {
	r.refMu.Lock()
	defer r.refMu.Unlock()
	out := make([]int64, len(r.deletedProfileIDs))
	copy(out, r.deletedProfileIDs)
	return out
}

func newRefinementCipher(t *testing.T) *secure.Cipher {
	t.Helper()
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return cipher
}

// 1. 未保存草稿代理探测不污染 DB：
// - 账号未开代理时探测草稿代理 B：返回完整预览，绝不覆盖或写入 DB
// - 账号已绑定代理 A 时探测草稿代理 B：返回完整预览，DB 仍保持代理 A 持久化画像
func TestProxyEgressDraftProbeDoesNotPolluteDB(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	repo := newRefinementAntiBanRepo()
	cipher := newRefinementCipher(t)

	svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	proxyA := netproxy.Config{Endpoint: "socks5://127.0.0.1:11080"}
	proxyB := netproxy.Config{Endpoint: "socks5://127.0.0.1:12080"}

	idA, err := accountEgressIdentity(proxyA)
	if err != nil {
		t.Fatalf("accountEgressIdentity(proxyA): %v", err)
	}
	idB, err := accountEgressIdentity(proxyB)
	if err != nil {
		t.Fatalf("accountEgressIdentity(proxyB): %v", err)
	}

	svc.SetProxyGeoProbeHooks([]string{"https://mock.geo.local/probe"}, func(_ context.Context, cfg netproxy.Config, _ string) (int, []byte, error) {
		switch cfg.Endpoint {
		case proxyA.Endpoint:
			return 200, []byte(`{
				"success": true,
				"ip": "203.0.113.10",
				"country_code": "US",
				"region": "California",
				"city": "San Jose",
				"timezone": {"id": "America/Los_Angeles"},
				"connection": {"asn": 7922, "org": "Comcast Cable Communications", "isp": "Comcast"}
			}`), nil
		case proxyB.Endpoint:
			return 200, []byte(`{
				"success": true,
				"ip": "198.51.100.88",
				"country_code": "DE",
				"region": "Bavaria",
				"city": "Nuremberg",
				"timezone": {"id": "Europe/Berlin"},
				"connection": {"asn": 24940, "org": "Hetzner Online GmbH", "isp": "Hetzner"}
			}`), nil
		default:
			return 200, []byte(`{
				"success": true,
				"ip": "192.0.2.5",
				"country_code": "US",
				"region": "Oregon",
				"city": "Portland",
				"timezone": {"id": "America/Los_Angeles"},
				"connection": {"asn": 7018, "org": "AT&T Services", "isp": "AT&T"}
			}`), nil
		}
	})

	// 子场景 A：账号未启用代理（已有直连画像 & 无既有画像），用草稿代理 B 探测，绝不写 DB。
	accNoProxy := domain.Account{ID: 11, Email: "direct11@icloud.com", Enabled: true}
	accNoProxyEmpty := domain.Account{ID: 12, Email: "direct12@icloud.com", Enabled: true}
	directOriginal := domain.ProxyEgressProfile{
		AccountID:        11,
		RouteFingerprint: "direct",
		ExitIP:           "192.0.2.5",
		ExitSubnet24:     "192.0.2.0/24",
		CountryCode:      "US",
		Timezone:         "America/Los_Angeles",
		IPType:           domain.ProxyIPTypeISP,
		MatchStatus:      domain.GeoMatchStatusMatched,
	}
	repo.accounts[11] = accNoProxy
	repo.accounts[12] = accNoProxyEmpty
	repo.profiles[11] = directOriginal

	previewNoProxy, err := svc.ProbeProxyEgressProfile(ctx, accNoProxy, proxyB)
	if err != nil {
		t.Fatalf("ProbeProxyEgressProfile draft on no-proxy account: %v", err)
	}
	if previewNoProxy.ExitIP != "198.51.100.88" ||
		previewNoProxy.CountryCode != "DE" ||
		previewNoProxy.Timezone != "Europe/Berlin" ||
		previewNoProxy.RouteFingerprint != idB.Fingerprint() ||
		previewNoProxy.IPType != domain.ProxyIPTypeDatacenter {
		t.Fatalf("unexpected draft preview for no-proxy account: %+v", previewNoProxy)
	}
	if got := repo.getUpsertProfileCalls(); got != 0 {
		t.Fatalf("draft probe on no-proxy account must not persist, got upsert calls=%d", got)
	}
	if persisted := repo.profiles[11]; persisted.ExitIP != directOriginal.ExitIP || persisted.RouteFingerprint != "direct" {
		t.Fatalf("existing direct profile was polluted by draft probe: %+v", persisted)
	}

	if _, err := svc.ProbeProxyEgressProfile(ctx, accNoProxyEmpty, proxyB); err != nil {
		t.Fatalf("ProbeProxyEgressProfile draft on empty no-proxy account: %v", err)
	}
	if _, exists := repo.profiles[12]; exists {
		t.Fatalf("draft probe must not create DB profile for unproxied account 12")
	}

	// 子场景 B：账号已绑定代理 A，先用代理 A 正常落库，再用草稿代理 B 探测，DB 必须仍保持代理 A 画像。
	epCT, err := cipher.EncryptAccountProxyValue(13, "endpoint", proxyA.Endpoint)
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue: %v", err)
	}
	accProxyA := domain.Account{
		ID:      13,
		Email:   "bound13@icloud.com",
		Enabled: true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          13,
			Enabled:            true,
			EndpointCiphertext: epCT,
		},
	}
	repo.accounts[13] = accProxyA

	savedA, err := svc.ProbeProxyEgressProfile(ctx, accProxyA, proxyA)
	if err != nil {
		t.Fatalf("ProbeProxyEgressProfile bound proxy A: %v", err)
	}
	if savedA.RouteFingerprint != idA.Fingerprint() || savedA.ExitIP != "203.0.113.10" {
		t.Fatalf("unexpected bound proxy A profile: %+v", savedA)
	}
	if got := repo.getUpsertProfileCalls(); got != 1 {
		t.Fatalf("expected bound proxy A to persist once, got %d", got)
	}

	previewDraftB, err := svc.ProbeProxyEgressProfile(ctx, accProxyA, proxyB)
	if err != nil {
		t.Fatalf("ProbeProxyEgressProfile draft proxy B: %v", err)
	}
	if previewDraftB.ExitIP != "198.51.100.88" ||
		previewDraftB.CountryCode != "DE" ||
		previewDraftB.Timezone != "Europe/Berlin" ||
		previewDraftB.RouteFingerprint != idB.Fingerprint() ||
		previewDraftB.IPType != domain.ProxyIPTypeDatacenter {
		t.Fatalf("unexpected draft proxy B preview: %+v", previewDraftB)
	}
	if got := repo.getUpsertProfileCalls(); got != 1 {
		t.Fatalf("draft proxy B must not overwrite DB, got upsert calls=%d", got)
	}
	persistedA, ok := repo.profiles[13]
	if !ok || persistedA.RouteFingerprint != idA.Fingerprint() || persistedA.ExitIP != "203.0.113.10" || persistedA.CountryCode != "US" {
		t.Fatalf("DB profile for account 13 was overwritten by draft proxy B: %+v", persistedA)
	}
}

// 2. 代理停用/切换后陈旧画像自动失效 & DeleteAccountProxyEgressProfile 显式清除。
func TestProxyEgressStaleProfileInvalidationRefinement(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 18, 10, 0, 0, time.UTC)
	repo := newRefinementAntiBanRepo()
	cipher := newRefinementCipher(t)

	pol := domain.DefaultAntiBanPolicy()
	pol.RequireDedicatedProxy = false
	pol.BlockCrossRegionSensitive = true
	pol.BlockDatacenterSensitive = true
	if err := repo.SaveAntiBanPolicy(ctx, pol, "test"); err != nil {
		t.Fatalf("SaveAntiBanPolicy: %v", err)
	}

	svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	proxyA := netproxy.Config{Endpoint: "socks5://127.0.0.1:21080"}
	proxyB := netproxy.Config{Endpoint: "socks5://127.0.0.1:22080"}
	idA, err := accountEgressIdentity(proxyA)
	if err != nil {
		t.Fatalf("accountEgressIdentity(proxyA): %v", err)
	}
	epCTA, err := cipher.EncryptAccountProxyValue(21, "endpoint", proxyA.Endpoint)
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue A: %v", err)
	}
	epCTB, err := cipher.EncryptAccountProxyValue(21, "endpoint", proxyB.Endpoint)
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue B: %v", err)
	}

	// DB 中残留旧代理 A 的高危（机房 + 跨区）画像，带旧代理时区 Europe/Berlin。
	staleProfile := domain.ProxyEgressProfile{
		AccountID:        21,
		RouteFingerprint: idA.Fingerprint(),
		ExitIP:           "198.51.100.55",
		ExitSubnet24:     "198.51.100.0/24",
		CountryCode:      "DE",
		Timezone:         "Europe/Berlin",
		ASN:              "AS24940",
		ASOrg:            "Hetzner Online GmbH",
		IPType:           domain.ProxyIPTypeDatacenter,
		MatchStatus:      domain.GeoMatchStatusRegionMismatch,
		MatchDetail:      "账号归属 US 与出口 DE 不一致",
		ProbedAt:         now.Add(-time.Hour),
		UpdatedAt:        now.Add(-time.Hour),
	}
	repo.profiles[21] = staleProfile

	// 场景 A：代理停用后（Enabled=false），旧代理画像必须被全面忽略。
	accDisabled := domain.Account{
		ID:      21,
		Email:   "stale21@icloud.com",
		Enabled: true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          21,
			Enabled:            false,
			EndpointCiphertext: epCTA,
		},
	}
	repo.accounts[21] = accDisabled

	if _, err := svc.GetAccountProxyEgressProfile(ctx, 21); !errors.Is(err, ErrAccountUnavailable) {
		t.Fatalf("GetAccountProxyEgressProfile after disabling proxy: got err=%v, want ErrAccountUnavailable", err)
	}
	// 停用代理后旧画像失效；启用跨区/机房敏感拦截时，无当前 GeoIP 画像的敏感写操作必须 fail-closed（ErrProxyGeoNotReady），只读放行。
	if err := svc.CheckAntiBanGuard(ctx, accDisabled, true); !errors.Is(err, ErrProxyGeoNotReady) {
		t.Fatalf("CheckAntiBanGuard write without current GeoIP profile must fail-closed with ErrProxyGeoNotReady, got %v", err)
	}
	if err := svc.CheckAntiBanGuard(ctx, accDisabled, false); err != nil {
		t.Fatalf("CheckAntiBanGuard read must ignore stale proxy profile after disabling proxy, got %v", err)
	}
	if tz := svc.resolveAccountProxyTimezone(ctx, 21); tz != "" {
		t.Fatalf("resolveAccountProxyTimezone must not leak stale timezone after disabling proxy, got %q", tz)
	}
	graph, err := svc.AntiBanRiskGraph(ctx)
	if err != nil {
		t.Fatalf("AntiBanRiskGraph after disabling proxy: %v", err)
	}
	if len(graph.GeoMismatches) != 0 {
		t.Fatalf("AntiBanRiskGraph must ignore stale proxy profile, got GeoMismatches=%+v", graph.GeoMismatches)
	}

	// 场景 B：代理切换为新代理 B（但 DB 仍是代理 A 的旧指纹画像），同样必须自动失效。
	// 注：将旧画像 MatchStatus 设为 matched 但保留 datacenter + 时区，验证即使非 region_mismatch 也不会把旧时区带入 Persona 或误报机房阻断。
	staleDatacenterProfile := staleProfile
	staleDatacenterProfile.MatchStatus = domain.GeoMatchStatusDatacenterRisk
	repo.profiles[21] = staleDatacenterProfile

	accSwitchedB := domain.Account{
		ID:      21,
		Email:   "stale21@icloud.com",
		Enabled: true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          21,
			Enabled:            true,
			EndpointCiphertext: epCTB,
		},
	}
	repo.accounts[21] = accSwitchedB

	if _, err := svc.GetAccountProxyEgressProfile(ctx, 21); !errors.Is(err, ErrAccountUnavailable) {
		t.Fatalf("GetAccountProxyEgressProfile after switching proxy: got err=%v, want ErrAccountUnavailable", err)
	}
	// 切换至代理 B 后旧代理 A 画像失效，在新代理完成 GeoIP 探测前敏感写操作必须 fail-closed（ErrProxyGeoNotReady），只读放行。
	if err := svc.CheckAntiBanGuard(ctx, accSwitchedB, true); !errors.Is(err, ErrProxyGeoNotReady) {
		t.Fatalf("CheckAntiBanGuard write after proxy switch without fresh GeoIP must fail-closed with ErrProxyGeoNotReady, got %v", err)
	}
	if err := svc.CheckAntiBanGuard(ctx, accSwitchedB, false); err != nil {
		t.Fatalf("CheckAntiBanGuard read must ignore stale proxy profile after switching proxy, got %v", err)
	}
	if tz := svc.resolveAccountProxyTimezone(ctx, 21); tz != "" {
		t.Fatalf("resolveAccountProxyTimezone must not leak old proxy timezone after switching proxy, got %q", tz)
	}
	graphSwitched, err := svc.AntiBanRiskGraph(ctx)
	if err != nil {
		t.Fatalf("AntiBanRiskGraph after switching proxy: %v", err)
	}
	if len(graphSwitched.GeoMismatches) != 0 {
		t.Fatalf("AntiBanRiskGraph must ignore stale profile after proxy switch, got GeoMismatches=%+v", graphSwitched.GeoMismatches)
	}

	// 场景 C：显式调用 DeleteAccountProxyEgressProfile 后，DB 中持久化记录被彻底清除。
	if err := svc.DeleteAccountProxyEgressProfile(ctx, 21); err != nil {
		t.Fatalf("DeleteAccountProxyEgressProfile: %v", err)
	}
	if _, exists := repo.profiles[21]; exists {
		t.Fatalf("expected DB profile for account 21 to be deleted")
	}
	deleted := repo.getDeletedProfileIDs()
	if len(deleted) != 1 || deleted[0] != 21 {
		t.Fatalf("expected deletedProfileIDs=[21], got %v", deleted)
	}
}

// 3. classifyProxyIPType 防误判：含 "colo" 子串的正常运营商不误判为 datacenter，而 "Colocation Data Center" 判为 datacenter。
func TestClassifyProxyIPTypeRefinement(t *testing.T) {
	cases := []struct {
		name     string
		asOrg    string
		isp      string
		rawType  string
		wantType string
		forbidDC bool
	}{
		{
			name:     "colombia_telecom_not_datacenter",
			asOrg:    "Colombia Telecomunicaciones S.A. ESP",
			isp:      "Movistar Colombia",
			wantType: domain.ProxyIPTypeISP,
			forbidDC: true,
		},
		{
			name:     "colorado_broadband_not_datacenter",
			asOrg:    "Colorado Broadband Communications",
			isp:      "Colorado Broadband",
			wantType: domain.ProxyIPTypeISP,
			forbidDC: true,
		},
		{
			name:     "colombo_residential_not_datacenter",
			asOrg:    "Colombo Home Residential Net",
			isp:      "Colombo Fiber",
			wantType: domain.ProxyIPTypeResidential,
			forbidDC: true,
		},
		{
			name:     "colocation_data_center_is_datacenter",
			asOrg:    "Colocation Data Center",
			isp:      "",
			wantType: domain.ProxyIPTypeDatacenter,
		},
		{
			name:     "colocation_provider_is_datacenter",
			asOrg:    "Acme Colocation Services LLC",
			isp:      "Acme Colo",
			wantType: domain.ProxyIPTypeDatacenter,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyProxyIPType(tc.asOrg, tc.isp, tc.rawType)
			if tc.forbidDC && got == domain.ProxyIPTypeDatacenter {
				t.Fatalf("classifyProxyIPType(%q, %q, %q) misclassified as datacenter", tc.asOrg, tc.isp, tc.rawType)
			}
			if got != tc.wantType {
				t.Fatalf("classifyProxyIPType(%q, %q, %q) = %q, want %q", tc.asOrg, tc.isp, tc.rawType, got, tc.wantType)
			}
		})
	}
}

// 4. 熔断器 SetOnSequencedStateChange 锁内单调 seq 与 RestorePersistedStates 不覆盖运行期新态。
func TestEgressBreakerSequencedCallbacksAndRestoreProtection(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 20, 0, 0, time.UTC)

	t.Run("monotonic_seq_across_trip_and_reset", func(t *testing.T) {
		b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
		id := EgressIdentity{Endpoint: "socks5://127.0.0.1:31080"}
		fp := id.Fingerprint()

		type seqRecord struct {
			seq           uint64
			openUntil     *time.Time
			trippedByRisk bool
		}
		var (
			mu   sync.Mutex
			seen []seqRecord
		)
		b.SetOnSequencedStateChange(func(_ context.Context, key string, seq uint64, _ string, openUntil *time.Time, trippedByRisk bool, _ int) {
			if key != fp {
				return
			}
			var openCopy *time.Time
			if openUntil != nil {
				cp := *openUntil
				openCopy = &cp
			}
			mu.Lock()
			seen = append(seen, seqRecord{seq: seq, openUntil: openCopy, trippedByRisk: trippedByRisk})
			mu.Unlock()
		})

		// 连续 RiskEvent(1) -> RiskEvent(2, 触发 risk_cascade) -> Reset -> RiskEvent(1) -> RiskEvent(2, 再次触发) -> ResetAll
		b.RecordRiskEvent(id, applenative.ErrAccountLocked)
		b.RecordRiskEvent(id, applenative.ErrRiskBlocked)
		if !b.Reset(fp) {
			t.Fatalf("expected Reset(%q) to return true", fp)
		}
		b.RecordRiskEvent(id, applenative.ErrAccountLocked)
		b.RecordRiskEvent(id, applenative.ErrRiskBlocked)
		if count := b.ResetAll(); count < 1 {
			t.Fatalf("expected ResetAll() >= 1, got %d", count)
		}

		mu.Lock()
		got := append([]seqRecord(nil), seen...)
		mu.Unlock()

		if len(got) != 6 {
			t.Fatalf("expected 6 sequenced notifications for key %s, got %d: %+v", fp, len(got), got)
		}
		for i, rec := range got {
			wantSeq := uint64(i + 1)
			if rec.seq != wantSeq {
				t.Fatalf("event %d: got seq=%d, want strict monotonic %d", i, rec.seq, wantSeq)
			}
			if i > 0 && rec.seq <= got[i-1].seq {
				t.Fatalf("seq not strictly increasing at %d: %d <= %d", i, rec.seq, got[i-1].seq)
			}
		}
		if got[0].openUntil != nil || got[0].trippedByRisk {
			t.Fatalf("event 0 (single lock on shared egress) expected openUntil==nil and trippedByRisk=false, got %+v", got[0])
		}
		if got[1].openUntil == nil || !got[1].trippedByRisk {
			t.Fatalf("event 1 (cascade Trip) expected openUntil!=nil and trippedByRisk=true, got %+v", got[1])
		}
		if got[2].openUntil != nil || got[2].trippedByRisk {
			t.Fatalf("event 2 (Reset) expected cleared openUntil and trippedByRisk=false, got %+v", got[2])
		}
		if got[4].openUntil == nil || !got[4].trippedByRisk {
			t.Fatalf("event 4 (second cascade Trip) expected openUntil!=nil and trippedByRisk=true, got %+v", got[4])
		}
		if got[5].openUntil != nil || got[5].trippedByRisk {
			t.Fatalf("event 5 (ResetAll) expected cleared openUntil and trippedByRisk=false, got %+v", got[5])
		}
	})

	t.Run("restore_does_not_overwrite_runtime_tripped_or_reset_keys", func(t *testing.T) {
		// 构造来自“旧快照”的三条持久化记录（冷却长达 2 小时）
		oldBreaker := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
		oldBreaker.ConfigureRiskPolicy(2, 30*time.Minute, 2*time.Hour)

		idRuntimeTrip := EgressIdentity{Endpoint: "socks5://127.0.0.1:32001"}
		idRuntimeReset := EgressIdentity{Endpoint: "socks5://127.0.0.1:32002"}
		idColdRestore := EgressIdentity{Endpoint: "socks5://127.0.0.1:32003"}

		oldBreaker.RecordRiskEvent(idRuntimeTrip, applenative.ErrAccountLocked)
		oldBreaker.RecordRiskEvent(idRuntimeTrip, applenative.ErrRiskBlocked)
		oldBreaker.RecordRiskEvent(idRuntimeReset, applenative.ErrAccountLocked)
		oldBreaker.RecordRiskEvent(idRuntimeReset, applenative.ErrRiskBlocked)
		oldBreaker.RecordRiskEvent(idColdRestore, applenative.ErrAccountLocked)
		oldBreaker.RecordRiskEvent(idColdRestore, applenative.ErrRiskBlocked)
		staleRecords := oldBreaker.ExportPersistedStates()
		if len(staleRecords) != 3 {
			t.Fatalf("expected 3 exported stale records, got %d", len(staleRecords))
		}

		// 新运行期熔断器使用较短冷却（10 分钟），并在 Restore 之前对前两个 key 产生新态
		live := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
		live.ConfigureRiskPolicy(2, 30*time.Minute, 10*time.Minute)

		// Key 1：运行期已 Trip（10 分钟冷却），晚到的 2 小时旧记录不得覆盖它
		live.RecordRiskEvent(idRuntimeTrip, applenative.ErrAccountLocked)
		live.RecordRiskEvent(idRuntimeTrip, applenative.ErrRiskBlocked)
		// Key 2：运行期先 Trip 后 Reset，并模拟电路已从 map 中移除但 touchedKeys 仍保留，晚到旧记录不得令其复活
		live.RecordRiskEvent(idRuntimeReset, applenative.ErrAccountLocked)
		live.RecordRiskEvent(idRuntimeReset, applenative.ErrRiskBlocked)
		if !live.Reset(idRuntimeReset.Fingerprint()) {
			t.Fatalf("expected Reset on runtime reset key to succeed")
		}
		live.mu.Lock()
		delete(live.circuits, idRuntimeReset.Fingerprint())
		live.mu.Unlock()

		restored := live.RestorePersistedStates(staleRecords)
		if restored != 1 {
			t.Fatalf("expected only 1 untouched cold key restored, got %d", restored)
		}

		// 验证 Key 1 保持运行期的 10 分钟 openUntil，而不是旧快照的 2 小时
		live.mu.Lock()
		cTrip := live.circuits[idRuntimeTrip.Fingerprint()]
		live.mu.Unlock()
		if cTrip == nil {
			t.Fatalf("runtime tripped circuit missing")
		}
		wantRuntimeUntil := now.Add(10 * time.Minute)
		if !cTrip.until.Equal(wantRuntimeUntil) {
			t.Fatalf("runtime tripped key was overwritten by stale restore: got openUntil=%v want %v", cTrip.until, wantRuntimeUntil)
		}

		// 验证 Key 2 未被晚到的旧记录复活
		if live.IsOpen(idRuntimeReset) {
			t.Fatalf("runtime reset key must NOT be resurrected by late RestorePersistedStates")
		}

		// 验证 Key 3（冷 key）正常恢复为 open
		if !live.IsOpen(idColdRestore) {
			t.Fatalf("untouched cold key should be restored as open")
		}
	})
}

// 5. AntiBanOverview 图谱降级容错：
// 当 AntiBanRiskGraph 依赖查询（ListAccountAntiBanEventsSince）返回 DB 错误时，
// AntiBanOverview 仍返回 err == nil，且包含有效 Policy（含 PanicStop）与 ActiveBreakers。
func TestAntiBanOverviewDegradedRiskGraphRefinement(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 18, 30, 0, 0, time.UTC)
	repo := newRefinementAntiBanRepo()
	injectedErr := errors.New("sqlite busy: antiban_events table locked")
	repo.listEventsErr = injectedErr
	repo.directCount = 2

	pol := domain.DefaultAntiBanPolicy()
	pol.PanicStop = true
	pol.PanicStopReason = "emergency_stop_drill"
	pol.WarmupEnabled = true
	if err := repo.SaveAntiBanPolicy(ctx, pol, "ops"); err != nil {
		t.Fatalf("SaveAntiBanPolicy: %v", err)
	}
	repo.riskStates[77] = domain.AccountRiskState{
		AccountID:  77,
		State:      domain.RiskStateFrozenLocked,
		ReasonCode: "APPLE_ACCOUNT_LOCKED",
		UpdatedAt:  now,
	}

	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	svc.breaker.now = func() time.Time { return now }
	defer svc.Close()

	// 制造一个活跃熔断器
	id := EgressIdentity{Endpoint: "socks5://127.0.0.1:41080", AccountID: 77}
	svc.breaker.RecordRiskEvent(id, applenative.ErrAccountLocked)

	// 先确认直接调用 AntiBanRiskGraph 确实会因 ListAccountAntiBanEventsSince 失败而报错
	if _, err := svc.AntiBanRiskGraph(ctx); !errors.Is(err, injectedErr) {
		t.Fatalf("expected AntiBanRiskGraph to return injected error %v, got %v", injectedErr, err)
	}

	// 再调用 AntiBanOverview：必须优雅降级，不返回错误，并完整返回 Policy(PanicStop) 与 ActiveBreakers
	ov, err := svc.AntiBanOverview(ctx)
	if err != nil {
		t.Fatalf("AntiBanOverview must degrade risk_graph error gracefully, got err=%v", err)
	}
	if !ov.Policy.PanicStop || ov.Policy.PanicStopReason != "emergency_stop_drill" || !ov.Policy.WarmupEnabled {
		t.Fatalf("expected valid Policy with PanicStop=true in degraded overview, got %+v", ov.Policy)
	}
	if !ov.Protections["panic_stop"] {
		t.Fatalf("expected protections.panic_stop=true, got %+v", ov.Protections)
	}
	if len(ov.ActiveBreakers) == 0 {
		t.Fatalf("expected active breakers preserved in degraded overview, got empty")
	}
	if len(ov.FrozenAccounts) != 1 || ov.FrozenAccounts[0].AccountID != 77 {
		t.Fatalf("expected frozen account 77 preserved in degraded overview, got %+v", ov.FrozenAccounts)
	}
	if ov.DirectSharedAccountCount != 2 {
		t.Fatalf("expected direct_shared_account_count=2, got %d", ov.DirectSharedAccountCount)
	}
	if !ov.RiskGraph.GeneratedAt.IsZero() {
		t.Fatalf("expected zero RiskGraph on degraded fallback, got %+v", ov.RiskGraph)
	}
}
