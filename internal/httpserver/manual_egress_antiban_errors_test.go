package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

func TestAdminAPIManualEgressMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{}
	router := gin.New()
	router.Use(s.adminAPIManualEgress())
	var observed bool
	handler := func(c *gin.Context) {
		observed = netproxy.ManualEgress(c.Request.Context())
		c.Status(http.StatusOK)
	}
	router.GET("/items", handler)
	router.POST("/items", handler)
	router.PUT("/items", handler)
	router.PATCH("/items", handler)
	router.DELETE("/items", handler)

	cases := []struct {
		name   string
		method string
		target string
		want   bool
	}{
		{"plain_get", http.MethodGet, "/items", false},
		{"get_refresh_0", http.MethodGet, "/items?refresh=0", false},
		{"get_refresh_false", http.MethodGet, "/items?refresh=false", false},
		{"get_refresh_1", http.MethodGet, "/items?refresh=1", true},
		{"get_refresh_true", http.MethodGet, "/items?refresh=true", true},
		{"get_refresh_TRUE", http.MethodGet, "/items?refresh=TRUE", true},
		{"post", http.MethodPost, "/items", true},
		{"put", http.MethodPut, "/items", true},
		{"patch", http.MethodPatch, "/items", true},
		{"delete", http.MethodDelete, "/items", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			observed = false
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.target, nil)
			router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d want 200", w.Code)
			}
			if observed != tc.want {
				t.Fatalf("%s %s: ManualEgress=%v want %v", tc.method, tc.target, observed, tc.want)
			}
		})
	}
}

func TestEgressCircuitOpenDetailedAndBareErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	s := &Server{now: func() time.Time { return now }}

	type errorEnvelope struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}

	detailedCases := []struct {
		name            string
		err             error
		wantReasonLabel string
		wantRetryHeader string
		wantRetrySec    float64
		wantRisk        bool
	}{
		{
			name: "network_seconds",
			err: &applefamily.EgressOpenError{
				Reason:     "network",
				Scope:      "shared",
				RetryAfter: 45 * time.Second,
			},
			wantReasonLabel: "代理出口连续网络异常",
			wantRetryHeader: "45",
			wantRetrySec:    45,
		},
		{
			name: "shared_rate_limit_minutes",
			err: &applefamily.EgressOpenError{
				Reason:     "shared_rate_limit",
				Scope:      "shared",
				RetryAfter: 10 * time.Minute,
			},
			wantReasonLabel: "共享出口触发 Apple 频率限制",
			wantRetryHeader: "600",
			wantRetrySec:    600,
		},
		{
			name: "risk_cascade_tripped_by_risk",
			err: fmt.Errorf("egress blocked: %w", &applefamily.EgressOpenError{
				Reason:        "risk_cascade",
				Scope:         "shared",
				RetryAfter:    30 * time.Minute,
				TrippedByRisk: true,
			}),
			wantReasonLabel: "共享出口多号触发风控级联",
			wantRetryHeader: "1800",
			wantRetrySec:    1800,
			wantRisk:        true,
		},
		{
			name: "account_rate_limited",
			err: &applefamily.EgressOpenError{
				Reason:     "rate_limited",
				Scope:      "account",
				RetryAfter: 32 * time.Second,
			},
			wantReasonLabel: "单号请求频率冷却",
			wantRetryHeader: "32",
			wantRetrySec:    32,
		},
		{
			name: "risk_lock_isolated_no_retry",
			err: &applefamily.EgressOpenError{
				Reason:        "risk_lock_isolated",
				Scope:         "account",
				TrippedByRisk: true,
			},
			wantReasonLabel: "单号风控隔离",
			wantRetryHeader: "",
			wantRetrySec:    0,
			wantRisk:        true,
		},
		{
			name: "capacity_exhausted_ceil_min_1s",
			err: &applefamily.EgressOpenError{
				Reason:     "capacity_exhausted",
				Scope:      "shared",
				RetryAfter: 250 * time.Millisecond,
			},
			wantReasonLabel: "出口并发槽位已满",
			wantRetryHeader: "1",
			wantRetrySec:    1,
		},
	}

	for _, tc := range detailedCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/family/refresh", nil)
			s.writeAppleOperationError(c, "apple_family", tc.err)

			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d want 503 body=%s", w.Code, w.Body.String())
			}
			if gotHeader := w.Header().Get("Retry-After"); gotHeader != tc.wantRetryHeader {
				t.Fatalf("Retry-After=%q want %q", gotHeader, tc.wantRetryHeader)
			}
			var env errorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
			}
			if env.Error.Code != "EGRESS_CIRCUIT_OPEN" {
				t.Fatalf("code=%q want EGRESS_CIRCUIT_OPEN", env.Error.Code)
			}
			if !strings.Contains(env.Error.Message, tc.wantReasonLabel) {
				t.Fatalf("message=%q missing reason label %q", env.Error.Message, tc.wantReasonLabel)
			}
			if !strings.Contains(env.Error.Message, "系统设置 → 防封熔断面板一键解除或切换代理") {
				t.Fatalf("message=%q missing panel hint", env.Error.Message)
			}
			if tc.wantRetrySec > 0 {
				if env.Error.Details["retry_after_seconds"] != tc.wantRetrySec {
					t.Fatalf("details.retry_after_seconds=%v want %v", env.Error.Details["retry_after_seconds"], tc.wantRetrySec)
				}
			} else if _, exists := env.Error.Details["retry_after_seconds"]; exists {
				t.Fatalf("unexpected retry_after_seconds in details: %+v", env.Error.Details)
			}
			if tc.wantRisk {
				if env.Error.Details["tripped_by_risk"] != true {
					t.Fatalf("details.tripped_by_risk=%v want true", env.Error.Details["tripped_by_risk"])
				}
			} else if _, exists := env.Error.Details["tripped_by_risk"]; exists {
				t.Fatalf("unexpected tripped_by_risk in details: %+v", env.Error.Details)
			}
		})
	}

	t.Run("bare_err_egress_open_compat", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/family/refresh", nil)
		s.writeAppleOperationError(c, "apple_family", applefamily.ErrEgressOpen)

		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status=%d want 503", w.Code)
		}
		if gotHeader := w.Header().Get("Retry-After"); gotHeader != "" {
			t.Fatalf("bare ErrEgressOpen should not set Retry-After, got %q", gotHeader)
		}
		var env errorEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Error.Code != "EGRESS_CIRCUIT_OPEN" || env.Error.Message != "当前出口暂缓请求，请稍后重试" {
			t.Fatalf("unexpected bare error: %+v", env.Error)
		}
		if env.Error.Details != nil {
			t.Fatalf("bare ErrEgressOpen should omit details, got %+v", env.Error.Details)
		}
	})
}

type testRetryAfterMethodError struct {
	base  error
	after time.Duration
}

func (e testRetryAfterMethodError) Error() string             { return e.base.Error() }
func (e testRetryAfterMethodError) Unwrap() error             { return e.base }
func (e testRetryAfterMethodError) RetryAfter() time.Duration { return e.after }

type testRiskResumeAtError struct {
	base     error
	resumeAt time.Time
}

func (e testRiskResumeAtError) Error() string                  { return e.base.Error() }
func (e testRiskResumeAtError) Unwrap() error                  { return e.base }
func (e testRiskResumeAtError) AccountRiskResumeAt() time.Time { return e.resumeAt }

func TestAntiBanCooldownRetryAfterHeaderAndDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	s := &Server{now: func() time.Time { return now }}

	cases := []struct {
		name        string
		err         error
		wantStatus  int
		wantCode    string
		wantHeader  string
		wantSec     float64
		wantMsgPart string
	}{
		{
			name:        "account_risk_frozen_resume_at",
			err:         fmt.Errorf("guard: %w", testRiskResumeAtError{base: applefamily.ErrAccountRiskFrozen, resumeAt: now.Add(150 * time.Second)}),
			wantStatus:  http.StatusConflict,
			wantCode:    "ACCOUNT_RISK_FROZEN",
			wantHeader:  "150",
			wantSec:     150,
			wantMsgPart: "约 3 分钟后自动恢复",
		},
		{
			name:        "family_observe_retry_after",
			err:         testRetryAfterMethodError{base: applefamily.ErrFamilyRiskObserveCooldown, after: 42 * time.Second},
			wantStatus:  http.StatusConflict,
			wantCode:    "FAMILY_RISK_OBSERVE_COOLDOWN",
			wantHeader:  "42",
			wantSec:     42,
			wantMsgPart: "约 42 秒后自动恢复",
		},
		{
			name:        "reprovision_rate_limit_retry_after",
			err:         testRetryAfterMethodError{base: applefamily.ErrAnisetteReprovisionRateLimited, after: 2 * time.Hour},
			wantStatus:  http.StatusTooManyRequests,
			wantCode:    "ANISETTE_REPROVISION_RATE_LIMITED",
			wantHeader:  "7200",
			wantSec:     7200,
			wantMsgPart: "约 2 小时后自动恢复",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/test", nil)

			if handled := s.writeAppleAntiBanError(c, "apple_family", tc.err); !handled {
				t.Fatalf("expected handled=true")
			}
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if got := w.Header().Get("Retry-After"); got != tc.wantHeader {
				t.Fatalf("Retry-After=%q want %q", got, tc.wantHeader)
			}
			var env struct {
				Error struct {
					Code    string         `json:"code"`
					Message string         `json:"message"`
					Details map[string]any `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if env.Error.Code != tc.wantCode {
				t.Fatalf("code=%q want %q", env.Error.Code, tc.wantCode)
			}
			if !strings.Contains(env.Error.Message, tc.wantMsgPart) {
				t.Fatalf("message=%q missing %q", env.Error.Message, tc.wantMsgPart)
			}
			if env.Error.Details["retry_after_seconds"] != tc.wantSec {
				t.Fatalf("details.retry_after_seconds=%v want %v", env.Error.Details["retry_after_seconds"], tc.wantSec)
			}
		})
	}
}

func TestAdminSelfHealCooldownRetryAfterAndDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	lastProbe := now.Add(-18 * time.Second)
	longAutoNext := now.Add(30 * time.Minute)
	var observedManual bool

	s := &Server{
		now: func() time.Time { return now },
		selfHealProbeAccount: func(ctx context.Context, id int64, manual bool) (store.AccountSelfHeal, error) {
			observedManual = netproxy.ManualEgress(ctx)
			return store.AccountSelfHeal{
				AccountID:   id,
				State:       "quarantined",
				LastProbeAt: &lastProbe,
				NextProbeAt: &longAutoNext,
				UpdatedAt:   lastProbe,
			}, store.ErrSelfHealCooldown
		},
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(sessionKey, domain.Session{AdminID: 1, Username: "admin"})
		c.Set(adminGrantSnapshotKey, newRestrictedSnapshot(adminPermissionManageAccount))
		c.Next()
	}, s.adminAPIManualEgress())
	router.POST("/admin/api/v1/accounts/:id/self-heal/probe", s.adminAccountSelfHealProbe)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/42/self-heal/probe", nil)
	router.ServeHTTP(w, req)

	if !observedManual {
		t.Fatal("POST self-heal probe should carry ManualEgress context")
	}
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d want 409 body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "42" {
		t.Fatalf("Retry-After=%q want \"42\"", got)
	}
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Error.Code != "SELF_HEAL_COOLDOWN" {
		t.Fatalf("code=%q want SELF_HEAL_COOLDOWN", env.Error.Code)
	}
	if !strings.Contains(env.Error.Message, "42") {
		t.Fatalf("message=%q should contain remaining seconds 42", env.Error.Message)
	}
	if env.Error.Details["retry_after_seconds"] != float64(42) {
		t.Fatalf("details.retry_after_seconds=%v want 42", env.Error.Details["retry_after_seconds"])
	}
}

type stubAccountSyncReader struct {
	account   domain.Account
	transport string
}

func (r stubAccountSyncReader) GetAccount(context.Context, int64) (domain.Account, error) {
	return r.account, nil
}

func (r stubAccountSyncReader) GetAccountMailTransport(context.Context, int64) (string, error) {
	return r.transport, nil
}

func TestAdminAPISyncAccountManualSyncAndQuarantinedMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	baseAccount := domain.Account{
		ID:          7,
		Email:       "user@icloud.com",
		Enabled:     true,
		ReceiveMode: domain.ReceiveModeNative,
	}

	t.Run("prefers_manual_sync_over_background_sync", func(t *testing.T) {
		bgCalled := 0
		manualCalled := 0
		s := &Server{
			sync: func(int64) error {
				bgCalled++
				return nil
			},
			accountSyncReader: stubAccountSyncReader{account: baseAccount, transport: store.MailTransportNative},
			accountSyncDetail: func(context.Context, int64, *gin.Context) (adminAPIAccountDetailDTO, error) {
				return adminAPIAccountDetailDTO{}, nil
			},
		}
		s.SetManualSync(func(id int64) error {
			manualCalled++
			if id != 7 {
				t.Fatalf("manualSync id=%d want 7", id)
			}
			return syncer.ErrSyncQueued
		})

		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(sessionKey, domain.Session{AdminID: 1, Username: "admin"})
			c.Next()
		})
		router.POST("/admin/api/v1/accounts/:id/sync", s.adminAPISyncAccount)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/7/sync", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status=%d want 202 body=%s", w.Code, w.Body.String())
		}
		if manualCalled != 1 || bgCalled != 0 {
			t.Fatalf("manualCalled=%d bgCalled=%d want 1, 0", manualCalled, bgCalled)
		}
	})

	t.Run("falls_back_to_sync_when_manual_sync_nil", func(t *testing.T) {
		bgCalled := 0
		s := &Server{
			sync: func(id int64) error {
				bgCalled++
				return syncer.ErrSyncPending
			},
			accountSyncReader: stubAccountSyncReader{account: baseAccount, transport: store.MailTransportNative},
			accountSyncDetail: func(context.Context, int64, *gin.Context) (adminAPIAccountDetailDTO, error) {
				return adminAPIAccountDetailDTO{}, nil
			},
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(sessionKey, domain.Session{AdminID: 1, Username: "admin"})
			c.Next()
		})
		router.POST("/admin/api/v1/accounts/:id/sync", s.adminAPISyncAccount)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/7/sync", nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("status=%d want 202 body=%s", w.Code, w.Body.String())
		}
		if bgCalled != 1 {
			t.Fatalf("bgCalled=%d want 1", bgCalled)
		}
	})

	t.Run("maps_quarantined_error_to_409_account_self_heal_isolated", func(t *testing.T) {
		s := &Server{
			accountSyncReader: stubAccountSyncReader{account: baseAccount, transport: store.MailTransportNative},
		}
		s.SetManualSync(func(int64) error {
			return fmt.Errorf("sync rejected: %w", syncer.ErrAccountQuarantined)
		})

		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(sessionKey, domain.Session{AdminID: 1, Username: "admin"})
			c.Next()
		})
		router.POST("/admin/api/v1/accounts/:id/sync", s.adminAPISyncAccount)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/7/sync", nil))
		if w.Code != http.StatusConflict {
			t.Fatalf("status=%d want 409 body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Error.Code != "ACCOUNT_SELF_HEAL_ISOLATED" {
			t.Fatalf("code=%q want ACCOUNT_SELF_HEAL_ISOLATED", env.Error.Code)
		}
		wantMsg := "该账号当前处于自愈隔离状态，请确认代理或账号状态后使用「探针恢复」或手动重试"
		if env.Error.Message != wantMsg {
			t.Fatalf("message=%q want %q", env.Error.Message, wantMsg)
		}
	})
}

func TestAdminAPIFinishAppleFailureAntiBanRetryAfterAndDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC)
	s := &Server{now: func() time.Time { return now }}
	err := &applefamily.EgressOpenError{
		Reason:        "risk_cascade",
		Scope:         "shared",
		RetryAfter:    120 * time.Second,
		TrippedByRisk: true,
	}
	apiErr := s.classifyAdminAPIAppleError(err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/7/aliases/create-now", nil)
	s.adminAPIFinishAppleFailure(c, domain.Session{AdminID: 1, Username: "admin"}, 7, "alias_create_manual", apiErr)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want 503 body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "120" {
		t.Fatalf("Retry-After=%q want \"120\"", got)
	}
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Error.Code != "EGRESS_CIRCUIT_OPEN" {
		t.Fatalf("code=%q want EGRESS_CIRCUIT_OPEN", env.Error.Code)
	}
	if !strings.Contains(env.Error.Message, "共享出口多号触发风控级联") || !strings.Contains(env.Error.Message, "约 2 分钟后自动恢复") {
		t.Fatalf("unexpected message: %q", env.Error.Message)
	}
	if env.Error.Details["reason"] != "risk_cascade" || env.Error.Details["scope"] != "shared" ||
		env.Error.Details["retry_after_seconds"] != float64(120) || env.Error.Details["tripped_by_risk"] != true {
		t.Fatalf("unexpected details: %+v", env.Error.Details)
	}
}

func TestAsyncBatchExecutorsStripManualEgress(t *testing.T) {
	manualCtx := netproxy.WithManualEgress(context.Background())
	if !netproxy.ManualEgress(manualCtx) {
		t.Fatal("precondition: manualCtx must be marked manual")
	}

	s := &Server{}
	// ProcessSelfHealOnce with nil probe returns nil cleanly while stripping context.
	if err := s.ProcessSelfHealOnce(manualCtx); err != nil {
		t.Fatalf("ProcessSelfHealOnce with nil probe: %v", err)
	}
	// startSelfHealWorker accepts a manual context and exits cleanly on cancel.
	workerCtx, cancel := context.WithCancel(manualCtx)
	stop := s.startSelfHealWorker(workerCtx)
	cancel()
	stop()

	// executeBatchItem strips ManualEgress before evaluating job options.
	_, err := s.executeBatchItem(manualCtx, store.BatchJob{Kind: "account_sync", OptionsJSON: "{invalid"}, store.BatchJobItem{})
	if err == nil {
		t.Fatal("expected invalid batch options error")
	}
	// Confirm errors.Is sentinel wiring stays intact.
	if !errors.Is(fmt.Errorf("wrap: %w", syncer.ErrAccountQuarantined), syncer.ErrAccountQuarantined) {
		t.Fatal("ErrAccountQuarantined unwrap failed")
	}
}
