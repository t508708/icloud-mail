package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fakeAntiBanHTTPTestRepo struct {
	applefamily.Repository
	mu               sync.Mutex
	policy           domain.AntiBanPolicy
	hasPolicy        bool
	riskStates       map[int64]domain.AccountRiskState
	warmupExemptions map[int64]domain.AccountWarmupExemption
	trustedSince     map[int64]time.Time
	directCount      int
}

func newFakeAntiBanHTTPTestRepo() *fakeAntiBanHTTPTestRepo {
	return &fakeAntiBanHTTPTestRepo{
		riskStates:       make(map[int64]domain.AccountRiskState),
		warmupExemptions: make(map[int64]domain.AccountWarmupExemption),
		trustedSince:     make(map[int64]time.Time),
	}
}

func (r *fakeAntiBanHTTPTestRepo) GetAntiBanPolicy(context.Context) (domain.AntiBanPolicy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.hasPolicy {
		return domain.DefaultAntiBanPolicy(), nil
	}
	return r.policy, nil
}

func (r *fakeAntiBanHTTPTestRepo) SaveAntiBanPolicy(_ context.Context, p domain.AntiBanPolicy, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = p.Normalize()
	r.hasPolicy = true
	return nil
}

func (r *fakeAntiBanHTTPTestRepo) GetAccountRiskState(_ context.Context, accountID int64) (domain.AccountRiskState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.riskStates[accountID]; ok {
		return st, nil
	}
	return domain.AccountRiskState{AccountID: accountID, State: domain.RiskStateHealthy}, nil
}

func (r *fakeAntiBanHTTPTestRepo) UpsertAccountRiskState(_ context.Context, state domain.AccountRiskState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.riskStates[state.AccountID] = state
	return nil
}

func (r *fakeAntiBanHTTPTestRepo) ClearAccountRiskState(_ context.Context, accountID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.riskStates[accountID] = domain.AccountRiskState{AccountID: accountID, State: domain.RiskStateHealthy}
	return nil
}

func (r *fakeAntiBanHTTPTestRepo) ListFrozenAccountRiskStates(_ context.Context, now time.Time) ([]domain.AccountRiskState, error) {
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

func (r *fakeAntiBanHTTPTestRepo) CountDirectSharedAccounts(context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.directCount, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListNativeIdentityPeers(context.Context, int64) ([]store.NativeIdentityPeer, error) {
	return nil, nil
}

func (r *fakeAntiBanHTTPTestRepo) PublishUniqueNativeDevice(context.Context, string, domain.NativeDevice, string, int64, bool, bool, func([]store.NativeIdentityPeer) error) error {
	return nil
}

func (r *fakeAntiBanHTTPTestRepo) SetAccountWarmupExemption(_ context.Context, ex domain.AccountWarmupExemption) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warmupExemptions[ex.AccountID] = ex
	return nil
}

func (r *fakeAntiBanHTTPTestRepo) GetAccountWarmupExemption(_ context.Context, accountID int64) (domain.AccountWarmupExemption, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ex, ok := r.warmupExemptions[accountID]; ok {
		return ex, nil
	}
	return domain.AccountWarmupExemption{AccountID: accountID}, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListAccountWarmupExemptions(context.Context) (map[int64]domain.AccountWarmupExemption, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]domain.AccountWarmupExemption, len(r.warmupExemptions))
	for k, v := range r.warmupExemptions {
		out[k] = v
	}
	return out, nil
}

func (r *fakeAntiBanHTTPTestRepo) GetAccountTrustedSince(_ context.Context, accountID int64) (*time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ts, ok := r.trustedSince[accountID]; ok {
		cp := ts
		return &cp, nil
	}
	return nil, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListAccountTrustedSinceMap(context.Context) (map[int64]time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]time.Time, len(r.trustedSince))
	for k, v := range r.trustedSince {
		out[k] = v
	}
	return out, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListAccountProxyEgressProfiles(context.Context) ([]domain.ProxyEgressProfile, error) {
	return []domain.ProxyEgressProfile{}, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListAccountAntiBanEventsSince(context.Context, string, time.Time) ([]domain.AccountAntiBanEvent, error) {
	return []domain.AccountAntiBanEvent{}, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListAccounts(context.Context) ([]domain.Account, error) {
	return []domain.Account{}, nil
}

func (r *fakeAntiBanHTTPTestRepo) ListFamilyOverview(_ context.Context, _, _ string, _, _ int) ([]store.FamilyOverviewRow, int, error) {
	return []store.FamilyOverviewRow{}, 0, nil
}

func newTestAntiBanRouter(s *Server, snapshot *adminGrantSnapshot) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/admin/api/v1")
	g.Use(func(c *gin.Context) {
		c.Set(sessionKey, domain.Session{AdminID: 1, Username: "ops-tester"})
		if snapshot != nil {
			c.Set(adminGrantSnapshotKey, snapshot)
		}
		c.Next()
	})
	s.registerAdminSystem(g)
	s.registerAdminDeviceFirst(g)
	return r
}

func newRestrictedSnapshot(perms ...string) *adminGrantSnapshot {
	allowed := make(map[string]bool, len(perms))
	for _, p := range perms {
		allowed[p] = true
	}
	return &adminGrantSnapshot{
		adminID:    1,
		configured: true,
		permissions: map[int64]map[string]bool{
			0: allowed,
		},
	}
}

func TestAntiBanRouteAndAccountPolicies(t *testing.T) {
	cases := []struct {
		method string
		route  string
		perm   string
		global bool
	}{
		{http.MethodGet, "/apple-device-presets/preview-random", adminPermissionView, true},
		{http.MethodGet, "/admin/api/v1/apple-device-presets/preview-random", adminPermissionView, true},
		{http.MethodGet, "/system/antiban", adminPermissionView, true},
		{http.MethodGet, "/system/antiban/risk-graph", adminPermissionView, true},
		{http.MethodPut, "/system/antiban/policy", adminPermissionManageKeys, true},
		{http.MethodPost, "/system/egress-health/reset", adminPermissionManageAccount, true},
	}
	for _, tc := range cases {
		policy := adminResourceRoutePolicy(tc.method, tc.route)
		if !policy.global || !slices.Equal(policy.permissions, []string{tc.perm}) {
			t.Fatalf("%s %s policy mismatch: got global=%v perms=%v, want global=%v perm=%s",
				tc.method, tc.route, policy.global, policy.permissions, tc.global, tc.perm)
		}
	}
	proxyTest := adminResourceRoutePolicy(http.MethodPost, "/accounts/proxy-test")
	if !proxyTest.public || proxyTest.global || len(proxyTest.permissions) != 0 {
		t.Fatalf("POST /accounts/proxy-test must defer body-scoped authorization to handler: %+v", proxyTest)
	}

	unfreeze := adminResourceAccountPolicy(http.MethodPost, "/risk/unfreeze")
	if !slices.Equal(unfreeze.permissions, []string{adminPermissionManageAccount}) || unfreeze.global {
		t.Fatalf("POST /risk/unfreeze policy mismatch: %+v", unfreeze)
	}
	warmupExempt := adminResourceAccountPolicy(http.MethodPost, "/warmup/exempt")
	if !slices.Equal(warmupExempt.permissions, []string{adminPermissionManageAccount}) || warmupExempt.global {
		t.Fatalf("POST /warmup/exempt policy mismatch: %+v", warmupExempt)
	}
	familyObserveClear := adminResourceRoutePolicy(http.MethodPost, "/accounts/:id/antiban/family-observe/clear")
	if !familyObserveClear.account || familyObserveClear.global || !slices.Equal(familyObserveClear.permissions, []string{adminPermissionManageAccount}) {
		t.Fatalf("POST /antiban/family-observe/clear policy mismatch: %+v", familyObserveClear)
	}
}

func TestAntiBanOperationLabels(t *testing.T) {
	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/system/antiban"},
		{http.MethodGet, "/system/antiban/risk-graph"},
		{http.MethodPut, "/system/antiban/policy"},
		{http.MethodPost, "/system/egress-health/reset"},
		{http.MethodPost, "/accounts/:id/risk/unfreeze"},
		{http.MethodPost, "/accounts/:id/warmup/exempt"},
		{http.MethodPost, "/accounts/:id/antiban/family-observe/clear"},
		{http.MethodGet, "/apple-device-presets/preview-random"},
	}
	for _, tc := range routes {
		if got := additionalHTTPOperation(tc.path, tc.method); got == "" {
			t.Fatalf("missing Chinese operation label for %s %s", tc.method, tc.path)
		}
	}
	zh, en := auditActionLabels("account_warmup_exempt")
	if zh == "系统操作" || en == "System operation" {
		t.Fatalf("missing audit label for account_warmup_exempt: zh=%q en=%q", zh, en)
	}
	zh, en = auditActionLabels("account_family_observe_clear")
	if zh == "系统操作" || en == "System operation" {
		t.Fatalf("missing audit label for account_family_observe_clear: zh=%q en=%q", zh, en)
	}
}

func TestPreviewRegionAndSerialMask(t *testing.T) {
	validCases := []struct {
		raw  string
		want string
	}{
		{"", "global"},
		{"US", "global"},
		{"us", "global"},
		{"global", "global"},
		{"CN", "cn"},
		{" cn ", "cn"},
	}
	for _, tc := range validCases {
		got, ok := normalizePreviewRegion(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("normalizePreviewRegion(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
	}
	if _, ok := normalizePreviewRegion("JP"); ok {
		t.Fatalf("normalizePreviewRegion(JP) should fail")
	}
	if got := maskSerialPreview("C02ABCD12345"); got != "C02A••••2345" {
		t.Fatalf("maskSerialPreview long = %q, want C02A••••2345", got)
	}
	if got := maskSerialPreview("SHORT123"); got != "SHORT123" {
		t.Fatalf("maskSerialPreview short = %q, want SHORT123", got)
	}
}

func TestAntiBanUnavailableAndValidation(t *testing.T) {
	s := &Server{}
	router := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView, adminPermissionManageAccount, adminPermissionManageKeys))

	for _, path := range []string{"/admin/api/v1/system/antiban", "/admin/api/v1/system/antiban/risk-graph", "/admin/api/v1/apple-device-presets/preview-random"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		router.ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s with nil familyService: got %d, body=%s", path, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("GET %s expected Cache-Control=no-store, got %q", path, got)
		}
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error.Code != "NATIVE_AUTH_UNAVAILABLE" {
			t.Fatalf("GET %s unexpected error body: %s (err=%v)", path, w.Body.String(), err)
		}
	}

	// POST warmup/exempt with nil familyService returns 503 NATIVE_AUTH_UNAVAILABLE.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/7/warmup/exempt", bytes.NewBufferString(`{"exempt":true,"reason":"ok"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST warmup/exempt with nil familyService: got %d, body=%s", w.Code, w.Body.String())
	}

	// POST warmup/exempt with reason > 200 chars returns 400 VALIDATION_FAILED.
	longReason := strings.Repeat("x", 201)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/7/warmup/exempt", bytes.NewBufferString(`{"exempt":true,"reason":"`+longReason+`"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("POST warmup/exempt long reason: got %d, body=%s", w.Code, w.Body.String())
	}

	// Empty egress reset payload must fail with 400 before reaching store audit.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/system/egress-health/reset", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("POST /system/egress-health/reset empty body: got %d, body=%s", w.Code, w.Body.String())
	}

	// Invalid region must fail with 400.
	repo := newFakeAntiBanHTTPTestRepo()
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	s.SetAppleFamilyService(applefamily.New(repo, cipher, config.Config{}, nil))
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/api/v1/apple-device-presets/preview-random?region=JP", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("GET preview-random invalid region: got %d, body=%s", w.Code, w.Body.String())
	}
}

func TestAntiBanOverviewAndPreviewRandomHandlers(t *testing.T) {
	repo := newFakeAntiBanHTTPTestRepo()
	repo.directCount = 3
	repo.riskStates[42] = domain.AccountRiskState{
		AccountID:    42,
		State:        domain.RiskStateFrozenRestricted,
		ReasonCode:   "test_restricted",
		ReasonDetail: "mock restricted freeze",
		FrozenUntil:  func() *time.Time { ts := time.Now().UTC().Add(2 * time.Hour); return &ts }(),
	}
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	svc := applefamily.New(repo, cipher, config.Config{}, nil)
	s := &Server{familyService: svc}
	router := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView))

	// 1. GET /system/antiban
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/antiban", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /system/antiban: got %d, body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /system/antiban missing no-store header")
	}
	var overviewEnv struct {
		Data struct {
			PanicStop                bool                    `json:"panic_stop"`
			DirectSharedCount        int                     `json:"direct_shared_count"`
			DirectSharedAccountCount int                     `json:"direct_shared_account_count"`
			ActiveBreakers           []any                   `json:"active_breakers"`
			EgressBreakers           []any                   `json:"egress_breakers"`
			FrozenAccounts           []map[string]any        `json:"frozen_accounts"`
			Protections              map[string]bool         `json:"protections"`
			Policy                   domain.AntiBanPolicy    `json:"policy"`
			RiskGraph                domain.AntiBanRiskGraph `json:"risk_graph"`
			TLSProfile               string                  `json:"tls_profile"`
			Baseline                 map[string]any          `json:"baseline"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &overviewEnv); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}
	if overviewEnv.Data.DirectSharedCount != 3 || overviewEnv.Data.DirectSharedAccountCount != 3 {
		t.Fatalf("expected direct_shared_count=3, got %d/%d", overviewEnv.Data.DirectSharedCount, overviewEnv.Data.DirectSharedAccountCount)
	}
	if len(overviewEnv.Data.FrozenAccounts) != 1 {
		t.Fatalf("expected 1 frozen account, got %d", len(overviewEnv.Data.FrozenAccounts))
	}
	if overviewEnv.Data.Baseline["shared_fallback_disabled"] != true {
		t.Fatalf("expected baseline.shared_fallback_disabled=true, got %+v", overviewEnv.Data.Baseline)
	}
	if overviewEnv.Data.TLSProfile == "" || overviewEnv.Data.Baseline["tls_profile"] != overviewEnv.Data.TLSProfile {
		t.Fatalf("expected non-empty tls_profile in overview and baseline, got %q / %+v", overviewEnv.Data.TLSProfile, overviewEnv.Data.Baseline["tls_profile"])
	}
	if overviewEnv.Data.Baseline["warmup_enabled"] != true {
		t.Fatalf("expected baseline.warmup_enabled=true, got %+v", overviewEnv.Data.Baseline["warmup_enabled"])
	}
	if overviewEnv.Data.RiskGraph.GeneratedAt.IsZero() {
		t.Fatalf("expected populated risk_graph.generated_at")
	}

	// 2. GET /apple-device-presets/preview-random twice (US & CN)
	var previews []struct {
		Data struct {
			PresetID      string `json:"preset_id"`
			SerialNumber  string `json:"serial_number"`
			SerialPreview string `json:"serial_preview"`
			IdentifierB64 string `json:"identifier_b64"`
			DeviceName    string `json:"device_name"`
			Region        string `json:"region"`
			AutoSelected  bool   `json:"auto_selected"`
		} `json:"data"`
	}
	for _, query := range []string{"region=US&preset_id=auto", "region=CN"} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/admin/api/v1/apple-device-presets/preview-random?"+query, nil)
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET preview-random?%s: got %d, body=%s", query, w.Code, w.Body.String())
		}
		var env struct {
			Data struct {
				PresetID      string `json:"preset_id"`
				SerialNumber  string `json:"serial_number"`
				SerialPreview string `json:"serial_preview"`
				IdentifierB64 string `json:"identifier_b64"`
				DeviceName    string `json:"device_name"`
				Region        string `json:"region"`
				AutoSelected  bool   `json:"auto_selected"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal preview: %v", err)
		}
		if !env.Data.AutoSelected || env.Data.PresetID == "" || env.Data.SerialNumber == "" || env.Data.SerialPreview == "" || env.Data.DeviceName == "" {
			t.Fatalf("incomplete preview response: %+v", env.Data)
		}
		previews = append(previews, env)
	}
	if previews[0].Data.Region != "global" || previews[1].Data.Region != "cn" {
		t.Fatalf("unexpected regions: %q, %q", previews[0].Data.Region, previews[1].Data.Region)
	}
	if previews[0].Data.SerialNumber == previews[1].Data.SerialNumber || previews[0].Data.IdentifierB64 == previews[1].Data.IdentifierB64 {
		t.Fatalf("expected distinct random identities across calls")
	}

	// 3. Explicit preset_id sets auto_selected=false
	targetPreset := applenative.DefaultDevicePresetID
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/api/v1/apple-device-presets/preview-random?preset_id="+targetPreset, nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET preview-random explicit preset: got %d, body=%s", w.Code, w.Body.String())
	}
	var explicitEnv struct {
		Data struct {
			PresetID     string `json:"preset_id"`
			AutoSelected bool   `json:"auto_selected"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &explicitEnv); err != nil {
		t.Fatalf("unmarshal explicit preview: %v", err)
	}
	if explicitEnv.Data.AutoSelected || explicitEnv.Data.PresetID != targetPreset {
		t.Fatalf("expected explicit preset %q auto_selected=false, got %+v", targetPreset, explicitEnv.Data)
	}

	// 4. Restricted view-only snapshot does not satisfy manage_keys or manage_account.
	viewOnly := newRestrictedSnapshot(adminPermissionView)
	if !viewOnly.allows(0, adminPermissionView) {
		t.Fatalf("expected view-only snapshot to allow view")
	}
	if viewOnly.allows(0, adminPermissionManageKeys) {
		t.Fatalf("expected view-only snapshot to deny manage_keys")
	}
	if viewOnly.allows(0, adminPermissionManageAccount) {
		t.Fatalf("expected view-only snapshot to deny manage_account")
	}
}

func TestAntiBanRiskGraphPolicyAndWarmupExemptHandlers(t *testing.T) {
	repo := newFakeAntiBanHTTPTestRepo()
	repo.trustedSince[42] = time.Now().UTC().Add(-2 * time.Hour)
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{11}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	svc := applefamily.New(repo, cipher, config.Config{}, nil)
	s := &Server{familyService: svc}
	router := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView, adminPermissionManageAccount, adminPermissionManageKeys))

	// 1. GET /system/antiban/risk-graph
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/antiban/risk-graph", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /system/antiban/risk-graph: got %d, body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /system/antiban/risk-graph missing no-store header")
	}
	var graphEnv struct {
		Data domain.AntiBanRiskGraph `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &graphEnv); err != nil {
		t.Fatalf("unmarshal risk-graph: %v", err)
	}
	if graphEnv.Data.GeneratedAt.IsZero() {
		t.Fatalf("expected non-zero risk graph generated_at")
	}

	// 2. PUT /system/antiban/policy exposes all extended policy fields at top-level and inside policy.
	policyPayload := `{
		"panic_stop": false,
		"require_dedicated_proxy": true,
		"sensitive_op_min_spacing_ms": 5000,
		"egress_cross_account_spacing_ms": 6000,
		"block_cross_region_sensitive": true,
		"block_datacenter_sensitive": true,
		"warmup_enabled": true,
		"warmup_stage0_hours": 12,
		"warmup_stage0_hourly_limit": 3,
		"warmup_stage1_hours": 48,
		"warmup_stage1_hourly_limit": 10,
		"reprovision_daily_limit": 4
	}`
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/policy", bytes.NewBufferString(policyPayload))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /system/antiban/policy: got %d, body=%s", w.Code, w.Body.String())
	}
	var policyEnv struct {
		Data struct {
			Policy                      domain.AntiBanPolicy `json:"policy"`
			SensitiveOpMinSpacingMs     int                  `json:"sensitive_op_min_spacing_ms"`
			EgressCrossAccountSpacingMs int                  `json:"egress_cross_account_spacing_ms"`
			BlockCrossRegionSensitive   bool                 `json:"block_cross_region_sensitive"`
			BlockDatacenterSensitive    bool                 `json:"block_datacenter_sensitive"`
			WarmupEnabled               bool                 `json:"warmup_enabled"`
			WarmupStage0Hours           int                  `json:"warmup_stage0_hours"`
			WarmupStage0HourlyLimit     int                  `json:"warmup_stage0_hourly_limit"`
			WarmupStage1Hours           int                  `json:"warmup_stage1_hours"`
			WarmupStage1HourlyLimit     int                  `json:"warmup_stage1_hourly_limit"`
			ReprovisionDailyLimit       int                  `json:"reprovision_daily_limit"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &policyEnv); err != nil {
		t.Fatalf("unmarshal policy update: %v", err)
	}
	if policyEnv.Data.SensitiveOpMinSpacingMs != 5000 ||
		policyEnv.Data.EgressCrossAccountSpacingMs != 6000 ||
		!policyEnv.Data.BlockCrossRegionSensitive ||
		!policyEnv.Data.BlockDatacenterSensitive ||
		!policyEnv.Data.WarmupEnabled ||
		policyEnv.Data.WarmupStage0Hours != 12 ||
		policyEnv.Data.WarmupStage0HourlyLimit != 3 ||
		policyEnv.Data.WarmupStage1Hours != 48 ||
		policyEnv.Data.WarmupStage1HourlyLimit != 10 ||
		policyEnv.Data.ReprovisionDailyLimit != 4 {
		t.Fatalf("unexpected updated policy payload: %+v", policyEnv.Data)
	}

	// 3. POST /accounts/42/warmup/exempt -> exempt=true then exempt=false.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/42/warmup/exempt", bytes.NewBufferString(`{"exempt":true,"reason":"verified aged account"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST warmup/exempt true: got %d, body=%s", w.Code, w.Body.String())
	}
	var exemptEnv struct {
		Data struct {
			AccountID int64                      `json:"account_id"`
			Warmup    domain.AccountWarmupStatus `json:"warmup"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &exemptEnv); err != nil {
		t.Fatalf("unmarshal warmup exempt: %v", err)
	}
	if exemptEnv.Data.AccountID != 42 || !exemptEnv.Data.Warmup.Exempt || exemptEnv.Data.Warmup.StageLabel != domain.WarmupStageLabelExempt || exemptEnv.Data.Warmup.ExemptReason != "verified aged account" {
		t.Fatalf("unexpected warmup exempt response: %+v", exemptEnv.Data)
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/42/warmup/exempt", bytes.NewBufferString(`{"exempt":false,"reason":""}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST warmup/exempt false: got %d, body=%s", w.Code, w.Body.String())
	}
	exemptEnv = struct {
		Data struct {
			AccountID int64                      `json:"account_id"`
			Warmup    domain.AccountWarmupStatus `json:"warmup"`
		} `json:"data"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &exemptEnv); err != nil {
		t.Fatalf("unmarshal warmup unexempt: %v", err)
	}
	if exemptEnv.Data.Warmup.Exempt || exemptEnv.Data.Warmup.StageLabel != domain.WarmupStageLabelColdStart {
		t.Fatalf("expected cold_start after clearing exemption, got %+v", exemptEnv.Data.Warmup)
	}

	// 4. POST /accounts/42/antiban/family-observe/clear is account-scoped and idempotent.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/42/antiban/family-observe/clear", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST family-observe/clear: got %d, body=%s", w.Code, w.Body.String())
	}
	var clearEnv struct {
		Data struct {
			AccountID int64 `json:"account_id"`
			Cleared   bool  `json:"cleared"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &clearEnv); err != nil {
		t.Fatalf("unmarshal family observe clear: %v", err)
	}
	if clearEnv.Data.AccountID != 42 || !clearEnv.Data.Cleared {
		t.Fatalf("unexpected family observe clear response: %+v", clearEnv.Data)
	}

	deniedRouter := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView))
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/42/antiban/family-observe/clear", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	deniedRouter.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("POST family-observe/clear without manage_account: got %d, body=%s", w.Code, w.Body.String())
	}
}

func TestAdminAPIAccountDetailDTOFamilyObserveJSON(t *testing.T) {
	payload, err := json.Marshal(adminAPIAccountDetailDTO{
		FamilyObserve: &applefamily.FamilyRiskObservation{},
	})
	if err != nil {
		t.Fatalf("marshal account detail: %v", err)
	}
	if !strings.Contains(string(payload), `"family_observe":{`) {
		t.Fatalf("account detail must expose family_observe, payload=%s", payload)
	}
}

func TestProbeAccountProxyEgressIfEnabled(t *testing.T) {
	original := adminProbeAccountProxyEgressAsync
	t.Cleanup(func() { adminProbeAccountProxyEgressAsync = original })
	var called []int64
	adminProbeAccountProxyEgressAsync = func(_ *applefamily.Service, accountID int64) {
		called = append(called, accountID)
	}
	service := &applefamily.Service{}
	enabled := domain.Account{ID: 42, Proxy: &domain.AccountProxyConfig{Enabled: true}}
	if !probeAccountProxyEgressIfEnabled(service, enabled, true) {
		t.Fatal("enabled changed proxy must trigger egress probe")
	}
	if len(called) != 1 || called[0] != 42 {
		t.Fatalf("unexpected probe calls: %v", called)
	}
	if probeAccountProxyEgressIfEnabled(service, enabled, false) {
		t.Fatal("unchanged proxy must not trigger egress probe")
	}
	if probeAccountProxyEgressIfEnabled(service, domain.Account{ID: 43}, true) {
		t.Fatal("missing proxy must not trigger egress probe")
	}
	if probeAccountProxyEgressIfEnabled(nil, enabled, true) {
		t.Fatal("missing family service must not trigger egress probe")
	}
}

func TestWriteAppleAntiBanErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{}
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"panic_stop", applefamily.ErrAntiBanPanicStop, http.StatusServiceUnavailable, "ANTIBAN_PANIC_STOP"},
		{"risk_frozen", fmt.Errorf("wrapped: %w", applefamily.ErrAccountRiskFrozen), http.StatusConflict, "ACCOUNT_RISK_FROZEN"},
		{"family_observe", applefamily.ErrFamilyRiskObserveCooldown, http.StatusConflict, "FAMILY_RISK_OBSERVE_COOLDOWN"},
		{"dedicated_proxy", applefamily.ErrDedicatedProxyRequired, http.StatusConflict, "DEDICATED_PROXY_REQUIRED"},
		{"cross_region", applefamily.ErrCrossRegionSensitiveBlocked, http.StatusConflict, "CROSS_REGION_SENSITIVE_BLOCKED"},
		{"datacenter", applefamily.ErrDatacenterSensitiveBlocked, http.StatusConflict, "DATACENTER_SENSITIVE_BLOCKED"},
		{"reprovision_limit", applefamily.ErrAnisetteReprovisionRateLimited, http.StatusTooManyRequests, "ANISETTE_REPROVISION_RATE_LIMITED"},
		{"aps_breaker", applefamily.ErrAPSReconnectBreakerOpen, http.StatusServiceUnavailable, "APS_RECONNECT_BREAKER_OPEN"},
	}

	for _, tc := range cases {
		// Verify via writeAppleOperationError.
		w1 := httptest.NewRecorder()
		c1, _ := gin.CreateTestContext(w1)
		c1.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
		s.writeAppleOperationError(c1, "test_scope", tc.err)
		if w1.Code != tc.wantStatus {
			t.Fatalf("%s via writeAppleOperationError: got status %d want %d (body=%s)", tc.name, w1.Code, tc.wantStatus, w1.Body.String())
		}
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w1.Body.Bytes(), &env); err != nil || env.Error.Code != tc.wantCode {
			t.Fatalf("%s via writeAppleOperationError: got code %q want %q (body=%s)", tc.name, env.Error.Code, tc.wantCode, w1.Body.String())
		}

		// Verify via writeAppleTransportError directly.
		w2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(w2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
		if handled := s.writeAppleTransportError(c2, "test_scope", tc.err, 0); !handled {
			t.Fatalf("%s via writeAppleTransportError: expected handled=true", tc.name)
		}
		if w2.Code != tc.wantStatus {
			t.Fatalf("%s via writeAppleTransportError: got status %d want %d (body=%s)", tc.name, w2.Code, tc.wantStatus, w2.Body.String())
		}
		env.Error.Code = ""
		if err := json.Unmarshal(w2.Body.Bytes(), &env); err != nil || env.Error.Code != tc.wantCode {
			t.Fatalf("%s via writeAppleTransportError: got code %q want %q (body=%s)", tc.name, env.Error.Code, tc.wantCode, w2.Body.String())
		}

		// Verify via classifyAdminAPIAppleError (hmesync / manual alias / auth path).
		classified := classifyAdminAPIAppleError(tc.err)
		if classified.Status != tc.wantStatus || classified.Code != tc.wantCode {
			t.Fatalf("%s via classifyAdminAPIAppleError: got (%d, %q) want (%d, %q)", tc.name, classified.Status, classified.Code, tc.wantStatus, tc.wantCode)
		}
	}

	egressErr := classifyAdminAPIAppleError(applefamily.ErrEgressOpen)
	if egressErr.Status != http.StatusServiceUnavailable || egressErr.Code != "EGRESS_CIRCUIT_OPEN" {
		t.Fatalf("ErrEgressOpen via classifyAdminAPIAppleError: got (%d, %q)", egressErr.Status, egressErr.Code)
	}
}

type stubPolicyInspector struct {
	resolution store.CreationPolicyResolution
}

func (s stubPolicyInspector) ResolveEffectiveCreationPolicy(context.Context, int64, time.Time) (domain.CreationCadencePolicy, error) {
	return s.resolution.Policy, nil
}

func (s stubPolicyInspector) InspectEffectiveCreationPolicy(context.Context, int64, time.Time) (store.CreationPolicyResolution, error) {
	return s.resolution, nil
}

func TestApplyEffectiveCreationPolicyToDTOExposesReasonAndRecoverAt(t *testing.T) {
	origResolver := adminCreationPolicyResolver
	t.Cleanup(func() { adminCreationPolicyResolver = origResolver })

	recoverAt := time.Date(2026, 12, 30, 10, 41, 7, 0, time.UTC)
	adminCreationPolicyResolver = func(*Server) creationPolicyResolver {
		return stubPolicyInspector{
			resolution: store.CreationPolicyResolution{
				Policy:    domain.DefaultCreationCadencePolicy(),
				Reason:    store.CreationPolicyReasonRecentCooldown,
				RecoverAt: &recoverAt,
			},
		}
	}

	s := &Server{now: func() time.Time { return time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC) }}
	dto := &adminAPIAutoCreationDTO{}
	s.applyEffectiveCreationPolicyToDTO(context.Background(), 78, dto)
	if dto.HourlyLimit != 23 || dto.PolicyReason != store.CreationPolicyReasonRecentCooldown {
		t.Fatalf("expected 23/h recent_cooldown, got %+v", dto)
	}
	if dto.PolicyRecoverAt == nil || *dto.PolicyRecoverAt != recoverAt.Format(time.RFC3339) {
		t.Fatalf("expected policy_recover_at=%q, got %v", recoverAt.Format(time.RFC3339), dto.PolicyRecoverAt)
	}
}
