package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

type degradedEventsAntiBanHTTPTestRepo struct {
	*fakeAntiBanHTTPTestRepo
	listEventsErr error
}

func (r *degradedEventsAntiBanHTTPTestRepo) ListAccountAntiBanEventsSince(context.Context, string, time.Time) ([]domain.AccountAntiBanEvent, error) {
	if r.listEventsErr != nil {
		return nil, r.listEventsErr
	}
	return []domain.AccountAntiBanEvent{}, nil
}

// 6. PUT /system/antiban/policy 部分更新不静默关闭预热，并保留其他未传入的既有策略字段。
func TestPutAntiBanPolicyPartialUpdatePreservesWarmupAndExistingFields(t *testing.T) {
	repo := newFakeAntiBanHTTPTestRepo()
	initial := domain.DefaultAntiBanPolicy()
	initial.PanicStop = false
	initial.RequireDedicatedProxy = true
	initial.SensitiveOpMinSpacingMs = 5500
	initial.EgressCrossAccountSpacingMs = 7000
	initial.BlockCrossRegionSensitive = true
	initial.BlockDatacenterSensitive = true
	initial.WarmupEnabled = true
	initial.WarmupStage0Hours = 18
	initial.WarmupStage0HourlyLimit = 4
	initial.WarmupStage1Hours = 60
	initial.WarmupStage1HourlyLimit = 12
	initial.ReprovisionDailyLimit = 5
	if err := repo.SaveAntiBanPolicy(context.Background(), initial, "seed"); err != nil {
		t.Fatalf("seed SaveAntiBanPolicy: %v", err)
	}

	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x23}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	svc := applefamily.New(repo, cipher, config.Config{}, nil)
	defer svc.Close()

	s := &Server{familyService: svc}
	router := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView, adminPermissionManageKeys))

	type policyResponse struct {
		Data struct {
			Policy                      domain.AntiBanPolicy `json:"policy"`
			PanicStop                   bool                 `json:"panic_stop"`
			RequireDedicatedProxy       bool                 `json:"require_dedicated_proxy"`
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

	// 仅传入 {"panic_stop":true}，省略 warmup_enabled 等所有其他字段
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/policy", bytes.NewBufferString(`{"panic_stop":true}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT partial panic_stop=true: got status %d, body=%s", w.Code, w.Body.String())
	}

	var resp1 policyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal partial update response: %v", err)
	}
	if !resp1.Data.PanicStop || !resp1.Data.Policy.PanicStop {
		t.Fatalf("expected panic_stop=true after partial update, got top=%v policy=%v", resp1.Data.PanicStop, resp1.Data.Policy.PanicStop)
	}
	if !resp1.Data.WarmupEnabled || !resp1.Data.Policy.WarmupEnabled {
		t.Fatalf("partial update must NOT silently disable warmup_enabled, got top=%v policy=%v", resp1.Data.WarmupEnabled, resp1.Data.Policy.WarmupEnabled)
	}
	if !resp1.Data.Policy.RequireDedicatedProxy ||
		!resp1.Data.Policy.BlockCrossRegionSensitive ||
		!resp1.Data.Policy.BlockDatacenterSensitive ||
		resp1.Data.Policy.SensitiveOpMinSpacingMs != 5500 ||
		resp1.Data.Policy.EgressCrossAccountSpacingMs != 7000 ||
		resp1.Data.Policy.WarmupStage0Hours != 18 ||
		resp1.Data.Policy.WarmupStage0HourlyLimit != 4 ||
		resp1.Data.Policy.WarmupStage1Hours != 60 ||
		resp1.Data.Policy.WarmupStage1HourlyLimit != 12 ||
		resp1.Data.Policy.ReprovisionDailyLimit != 5 {
		t.Fatalf("partial update clobbered omitted policy fields: %+v", resp1.Data.Policy)
	}

	// 再次仅传入 {"panic_stop":false} 解除急停，warmup_enabled 仍应保持 true
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/policy", bytes.NewBufferString(`{"panic_stop":false}`))
	req2.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("PUT partial panic_stop=false: got status %d, body=%s", w2.Code, w2.Body.String())
	}
	var resp2 policyResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal second partial update response: %v", err)
	}
	if resp2.Data.PanicStop || resp2.Data.Policy.PanicStop {
		t.Fatalf("expected panic_stop=false after release, got %+v", resp2.Data.Policy)
	}
	if !resp2.Data.WarmupEnabled || !resp2.Data.Policy.WarmupEnabled {
		t.Fatalf("warmup_enabled must remain true after releasing panic_stop, got %+v", resp2.Data.Policy)
	}

	// 显式传入 {"warmup_enabled":false} 时应可正确关闭，且不污染其他字段
	w3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/policy", bytes.NewBufferString(`{"warmup_enabled":false}`))
	req3.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("PUT explicit warmup_enabled=false: got status %d, body=%s", w3.Code, w3.Body.String())
	}
	var resp3 policyResponse
	if err := json.Unmarshal(w3.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("unmarshal explicit warmup disable response: %v", err)
	}
	if resp3.Data.WarmupEnabled || resp3.Data.Policy.WarmupEnabled {
		t.Fatalf("expected explicit warmup_enabled=false to take effect, got %+v", resp3.Data.Policy)
	}
	if !resp3.Data.Policy.RequireDedicatedProxy || resp3.Data.Policy.ReprovisionDailyLimit != 5 {
		t.Fatalf("explicit warmup_enabled=false must preserve other policy fields: %+v", resp3.Data.Policy)
	}
}

// 端到端 HTTP 回归：当 RiskGraph 查询报错时，GET /system/antiban 仍返回 200 且包含有效 Policy(PanicStop) 与 ActiveBreakers。
func TestAntiBanOverviewDegradedRiskGraphHTTPRefinement(t *testing.T) {
	baseRepo := newFakeAntiBanHTTPTestRepo()
	pol := domain.DefaultAntiBanPolicy()
	pol.PanicStop = true
	pol.PanicStopReason = "http_degraded_drill"
	if err := baseRepo.SaveAntiBanPolicy(context.Background(), pol, "ops"); err != nil {
		t.Fatalf("SaveAntiBanPolicy: %v", err)
	}
	repo := &degradedEventsAntiBanHTTPTestRepo{
		fakeAntiBanHTTPTestRepo: baseRepo,
		listEventsErr:           errors.New("db timeout reading antiban events"),
	}

	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x29}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	svc := applefamily.New(repo, cipher, config.Config{}, nil)
	defer svc.Close()

	// 制造一个活跃出口熔断器
	svc.RecordAccountRiskOutcome(context.Background(), domain.Account{ID: 88, Email: "locked88@icloud.com"}, "global", applenative.ErrAccountLocked)

	s := &Server{familyService: svc}
	router := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/antiban", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /system/antiban must stay 200 when risk graph degrades, got %d body=%s", w.Code, w.Body.String())
	}

	var env struct {
		Data struct {
			PanicStop      bool                         `json:"panic_stop"`
			Policy         domain.AntiBanPolicy         `json:"policy"`
			ActiveBreakers []applefamily.EgressSnapshot `json:"active_breakers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal degraded overview response: %v", err)
	}
	if !env.Data.PanicStop || !env.Data.Policy.PanicStop || env.Data.Policy.PanicStopReason != "http_degraded_drill" {
		t.Fatalf("expected PanicStop=true preserved in HTTP overview, got %+v", env.Data)
	}
	if len(env.Data.ActiveBreakers) == 0 {
		t.Fatalf("expected active breakers preserved in HTTP overview, got empty")
	}
}
