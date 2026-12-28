package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fakeForwardingRepo struct {
	applefamily.Repository
	account domain.Account
	routes  []store.ForwardRoute
}

func (r *fakeForwardingRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if id != r.account.ID {
		return domain.Account{}, store.ErrNotFound
	}
	return r.account, nil
}

func (r *fakeForwardingRepo) GetAppleAPSDevice(context.Context, int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) GetNativeSession(context.Context, int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) GetNativeDevice(context.Context, int64) (domain.NativeDevice, error) {
	return domain.NativeDevice{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) GetFamilySnapshot(context.Context, int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) GetMailReceiver(context.Context, int64) (store.MailReceiver, error) {
	return store.MailReceiver{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) ListForwardRoutes(context.Context, int64) ([]store.ForwardRoute, error) {
	return append([]store.ForwardRoute(nil), r.routes...), nil
}

func (r *fakeForwardingRepo) CreateForwardRoute(_ context.Context, route store.ForwardRoute) (store.ForwardRoute, error) {
	route.ID = int64(len(r.routes) + 1)
	r.routes = append(r.routes, route)
	return route, nil
}

func (r *fakeForwardingRepo) FailReachableBegin(_ context.Context, _ int64, routeID int64, _ string) (store.ForwardRoute, error) {
	return store.ForwardRoute{ID: routeID}, nil
}

func (r *fakeForwardingRepo) GetForwardRoute(context.Context, int64, int64) (store.ForwardRoute, error) {
	return store.ForwardRoute{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) UpdateForwardRoute(_ context.Context, route store.ForwardRoute) (store.ForwardRoute, error) {
	return route, nil
}

func (r *fakeForwardingRepo) ActivateForwardRoute(_ context.Context, _ int64, routeID int64, _ string, _ *int64, _ time.Time) (store.ForwardRoute, error) {
	return store.ForwardRoute{ID: routeID}, nil
}

func (r *fakeForwardingRepo) GetHMEForwardingSnapshot(context.Context, int64, string) (store.HMEForwardingSnapshot, error) {
	return store.HMEForwardingSnapshot{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) SaveHMEForwardingSnapshot(context.Context, store.HMEForwardingSnapshot) error {
	return nil
}

type stubHMEConnectionRetryService struct {
	stubDemandHMESync
	info domain.HMEConnectionInfo
	err  error
}

func (s *stubHMEConnectionRetryService) GetHMEConnection(context.Context, int64) (domain.HMEConnectionInfo, error) {
	return s.info, s.err
}

func (s *stubHMEConnectionRetryService) RequestHMEConnection(context.Context, int64, int64, domain.HMEConnectionIntent) (domain.HMEConnectionInfo, error) {
	return s.info, s.err
}

func newTestForwardingServer(t *testing.T, now time.Time) (*Server, *stubDemandHMESync, domain.Account, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x31}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	account := domain.Account{
		ID:          77,
		Email:       "native-forward@icloud.com",
		Name:        "Forward Test",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo := &fakeForwardingRepo{account: account}
	grants := &memoryGrantRepo{configured: map[int64]bool{}}

	hme := &stubDemandHMESync{}
	familySvc := applefamily.New(repo, cipher, config.Config{}, nil)
	srv := &Server{
		cipher:        cipher,
		hmeSync:       hme,
		familyService: familySvc,
		now:           func() time.Time { return now },
	}

	router := gin.New()
	group := router.Group("/admin/api/v1")
	group.Use(func(c *gin.Context) {
		c.Set(sessionKey, domain.Session{AdminID: 1, Username: "root"})
		c.Set(adminGrantSnapshotKey, &adminGrantSnapshot{adminID: 1, configured: false})
		c.Set("admin_grant_repository", adminGrantRepository(grants))
		c.Set("test_account_lookup", func(ctx context.Context, id int64) (domain.Account, error) {
			return repo.GetAccount(ctx, id)
		})
		c.Next()
	})
	srv.registerAdminForwarding(group)
	group.POST("/accounts/:id/hme-connection", srv.adminAPIRequestHMEConnection)
	return srv, hme, account, router
}

func TestForwardingRoutesExplicitManagementDemandIsolation(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 30, 0, 0, time.UTC)
	_, hme, account, router := newTestForwardingServer(t, now)
	base := fmt.Sprintf("/admin/api/v1/accounts/%d", account.ID)

	// 1. Read-only GET /forward-routes MUST succeed and MUST NOT trigger MarkExplicitManagementDemand.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, base+"/forward-routes", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /forward-routes status=%d want=200 body=%s", w.Code, w.Body.String())
	}
	if hme.HasExplicitManagementDemand(account.ID) {
		t.Fatalf("GET /forward-routes unexpectedly triggered MarkExplicitManagementDemand (status=%d body=%s)", w.Code, w.Body.String())
	}

	// 2. POST /forward-routes/switch MUST NOT trigger MarkExplicitManagementDemand.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, base+"/forward-routes/switch", bytes.NewBufferString(`{"target_email":"native-forward@icloud.com"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if hme.HasExplicitManagementDemand(account.ID) {
		t.Fatalf("POST /forward-routes/switch unexpectedly triggered MarkExplicitManagementDemand (status=%d body=%s)", w.Code, w.Body.String())
	}

	// 3. Invalid POST /reachable-emails/verify (route_id=0) rejects before triggering demand.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, base+"/reachable-emails/verify", bytes.NewBufferString(`{"route_id":0,"code":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for route_id=0, got %d body=%s", w.Code, w.Body.String())
	}
	if hme.HasExplicitManagementDemand(account.ID) {
		t.Fatalf("invalid POST /reachable-emails/verify should not trigger MarkExplicitManagementDemand")
	}

	// 4. Valid POST /reachable-emails/begin MUST trigger MarkExplicitManagementDemand.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, base+"/reachable-emails/begin", bytes.NewBufferString(`{"target_email":"reach@example.com","password":"secret-password"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if !hme.HasExplicitManagementDemand(account.ID) {
		t.Fatalf("POST /reachable-emails/begin did not trigger MarkExplicitManagementDemand (status=%d body=%s)", w.Code, w.Body.String())
	}

	// 5. Reset demand flag; valid POST /reachable-emails/verify MUST trigger MarkExplicitManagementDemand.
	delete(hme.demanded, account.ID)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, base+"/reachable-emails/verify", bytes.NewBufferString(`{"route_id":42,"code":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if !hme.HasExplicitManagementDemand(account.ID) {
		t.Fatalf("POST /reachable-emails/verify did not trigger MarkExplicitManagementDemand (status=%d body=%s)", w.Code, w.Body.String())
	}
}

func TestRateLimitAndRetryAfterAcrossHTTPExits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 16, 30, 0, 0, time.UTC)
	srv := &Server{now: func() time.Time { return now }}
	adminSession := domain.Session{AdminID: 1, Username: "root"}

	decodeBody := func(t *testing.T, w *httptest.ResponseRecorder) (code, msg, msgZh, msgEn string) {
		t.Helper()
		var payload struct {
			Error struct {
				Code      string `json:"code"`
				Message   string `json:"message"`
				MessageZh string `json:"message_zh"`
				MessageEn string `json:"message_en"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
		}
		return payload.Error.Code, payload.Error.Message, payload.Error.MessageZh, payload.Error.MessageEn
	}

	t.Run("admin_apple_api_finish_failure_sets_retry_after_and_distinguishes_codes", func(t *testing.T) {
		cases := []struct {
			name           string
			err            error
			wantCode       string
			wantRetryAfter string
			wantZhSubstr   string
			wantEnSubstr   string
			forbidZhSubstr string
		}{
			{
				name:           "native_rate_limited_retry_error",
				err:            &applenative.RetryError{Kind: applenative.ErrRateLimited, After: 41200 * time.Millisecond},
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "42",
				wantZhSubstr:   "Apple 上游触发频率限制",
				wantEnSubstr:   "Apple upstream rate limit",
			},
			{
				name:           "native_code_cooldown_ceil_seconds",
				err:            &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: 1200 * time.Millisecond},
				wantCode:       "APPLE_CODE_COOLDOWN",
				wantRetryAfter: "2",
				wantZhSubstr:   "冷却期",
				wantEnSubstr:   "cooling down",
			},
			{
				name: "web_apple_error_429",
				err: &apple.Error{
					Op:         "sign in",
					Kind:       apple.ErrRateLimited,
					StatusCode: http.StatusTooManyRequests,
					RetryAfter: 33 * time.Second,
				},
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "33",
				wantZhSubstr:   "Apple 上游触发频率限制",
				wantEnSubstr:   "Apple upstream rate limit",
			},
			{
				name:           "hme_connection_retry_wait_not_labeled_as_apple",
				err:            fmt.Errorf("wrapped: %w", hmesync.ErrHMEConnectionRetryWait),
				wantCode:       "HME_CONNECTION_RETRY_WAIT",
				wantRetryAfter: "",
				wantZhSubstr:   "本地自动连接冷却中",
				wantEnSubstr:   "Local auto-connection cooldown",
				forbidZhSubstr: "Apple",
			},
			{
				name:           "creation_budget_wait",
				err:            &store.AppleCreationBudgetError{Now: now, Until: now.Add(19 * time.Second)},
				wantCode:       "APPLE_CREATION_BUDGET_WAIT",
				wantRetryAfter: "19",
				wantZhSubstr:   "冷却中",
				wantEnSubstr:   "Local automatic creation interval cooling down",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/apple/auth/start", nil)
				srv.adminAPIFinishAppleFailure(c, adminSession, 1, "apple_auth_start", srv.classifyAdminAPIAppleError(tc.err))

				if w.Code != http.StatusTooManyRequests {
					t.Fatalf("status=%d want=429 body=%s", w.Code, w.Body.String())
				}
				if got := w.Header().Get("Retry-After"); got != tc.wantRetryAfter {
					t.Fatalf("Retry-After=%q want=%q body=%s", got, tc.wantRetryAfter, w.Body.String())
				}
				code, _, msgZh, msgEn := decodeBody(t, w)
				if code != tc.wantCode {
					t.Fatalf("code=%q want=%q", code, tc.wantCode)
				}
				if !strings.Contains(msgZh, tc.wantZhSubstr) {
					t.Fatalf("message_zh=%q missing %q", msgZh, tc.wantZhSubstr)
				}
				if !strings.Contains(msgEn, tc.wantEnSubstr) {
					t.Fatalf("message_en=%q missing %q", msgEn, tc.wantEnSubstr)
				}
				if tc.forbidZhSubstr != "" && strings.Contains(msgZh, tc.forbidZhSubstr) {
					t.Fatalf("message_zh=%q must not contain %q", msgZh, tc.forbidZhSubstr)
				}
			})
		}
	})

	t.Run("device_first_and_family_and_forwarding_and_mail_setup_exits_set_retry_after", func(t *testing.T) {
		native429 := &applenative.RetryError{Kind: applenative.ErrRateLimited, After: 27 * time.Second}
		nativeCooldown := &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: 15 * time.Second}
		web429 := &apple.Error{Op: "verify", Kind: apple.ErrRateLimited, StatusCode: http.StatusTooManyRequests, RetryAfter: 51 * time.Second}
		unconfirmedWeb429 := fmt.Errorf("%w: %w", applenative.ErrICloudMailUnconfirmed, web429)
		unconfirmedCooldown := fmt.Errorf("%w: %w", applenative.ErrICloudMailUnconfirmed, hmesync.ErrHMEConnectionRetryWait)
		gsa429 := fmt.Errorf("%w: %w", native429, &applenative.GSAAuthError{HTTPStatus: http.StatusTooManyRequests, Stage: "gsa_init"})

		invocations := []struct {
			name           string
			call           func(*gin.Context)
			wantCode       string
			wantRetryAfter string
			wantZhSubstr   string
			forbidZhSubstr string
		}{
			{
				name:           "writeDeviceFirstError/web_429",
				call:           func(c *gin.Context) { srv.writeDeviceFirstError(c, web429) },
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "51",
				wantZhSubstr:   "Apple 上游触发频率限制",
			},
			{
				name:           "writeDeviceFirstError/native_cooldown",
				call:           func(c *gin.Context) { srv.writeDeviceFirstError(c, nativeCooldown) },
				wantCode:       "APPLE_CODE_COOLDOWN",
				wantRetryAfter: "15",
				wantZhSubstr:   "冷却期",
			},
			{
				name:           "writeDeviceFirstError/hme_retry_wait",
				call:           func(c *gin.Context) { srv.writeDeviceFirstError(c, hmesync.ErrHMEConnectionRetryWait) },
				wantCode:       "HME_CONNECTION_RETRY_WAIT",
				wantRetryAfter: "",
				wantZhSubstr:   "本地自动连接冷却中",
				forbidZhSubstr: "Apple",
			},
			{
				name:           "writeNativeAuthError/gsa_429",
				call:           func(c *gin.Context) { srv.writeNativeAuthError(c, "apple_native_login", gsa429) },
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "27",
				wantZhSubstr:   "Apple 上游触发频率限制",
			},
			{
				name:           "writeAppleOperationError/native_429",
				call:           func(c *gin.Context) { srv.writeAppleOperationError(c, "apple_family", native429) },
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "27",
				wantZhSubstr:   "Apple 上游触发频率限制",
			},
			{
				name:           "writeForwardingError/web_429",
				call:           func(c *gin.Context) { srv.writeForwardingError(c, web429) },
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "51",
				wantZhSubstr:   "Apple 上游触发频率限制",
			},
			{
				name:           "writeICloudMailSetupError/unconfirmed_web_429",
				call:           func(c *gin.Context) { srv.writeICloudMailSetupError(c, 1, "icloud_mail_create", unconfirmedWeb429) },
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "51",
				wantZhSubstr:   "Apple 上游触发频率限制",
			},
			{
				name:           "writeICloudMailSetupError/unconfirmed_hme_retry_wait",
				call:           func(c *gin.Context) { srv.writeICloudMailSetupError(c, 1, "icloud_mail_create", unconfirmedCooldown) },
				wantCode:       "HME_CONNECTION_RETRY_WAIT",
				wantRetryAfter: "",
				wantZhSubstr:   "本地自动连接冷却中",
				forbidZhSubstr: "Apple",
			},
			{
				name:           "writeAppleWebOperationError/web_429",
				call:           func(c *gin.Context) { srv.writeAppleWebOperationError(c, "icloud_mail_setup_get", web429, web429) },
				wantCode:       "APPLE_RATE_LIMITED",
				wantRetryAfter: "51",
				wantZhSubstr:   "Apple 上游触发频率限制",
			},
		}

		for _, tc := range invocations {
			t.Run(tc.name, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/test", nil)
				tc.call(c)

				if w.Code != http.StatusTooManyRequests {
					t.Fatalf("status=%d want=429 body=%s", w.Code, w.Body.String())
				}
				if got := w.Header().Get("Retry-After"); got != tc.wantRetryAfter {
					t.Fatalf("Retry-After=%q want=%q body=%s", got, tc.wantRetryAfter, w.Body.String())
				}
				code, _, msgZh, _ := decodeBody(t, w)
				if code != tc.wantCode {
					t.Fatalf("code=%q want=%q body=%s", code, tc.wantCode, w.Body.String())
				}
				if !strings.Contains(msgZh, tc.wantZhSubstr) {
					t.Fatalf("message_zh=%q missing %q", msgZh, tc.wantZhSubstr)
				}
				if tc.forbidZhSubstr != "" && strings.Contains(msgZh, tc.forbidZhSubstr) {
					t.Fatalf("message_zh=%q must not contain %q", msgZh, tc.forbidZhSubstr)
				}
			})
		}
	})
}

func TestHMEConnectionRetryWaitHeaderAndBilingualCopy(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 30, 0, 0, time.UTC)
	srv, _, account, router := newTestForwardingServer(t, now)
	nextRetry := now.Add(24500 * time.Millisecond)
	srv.hmeSync = &stubHMEConnectionRetryService{
		info: domain.HMEConnectionInfo{
			State:       "retry_wait",
			NextRetryAt: &nextRetry,
		},
		err: hmesync.ErrHMEConnectionRetryWait,
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf("/admin/api/v1/accounts/%d/hme-connection", account.ID),
		bytes.NewBufferString(`{"intent":"connect"}`),
	)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "en-US")
	router.ServeHTTP(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d want=429 body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "25" {
		t.Fatalf("Retry-After=%q want=25 body=%s", got, w.Body.String())
	}
	var payload struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			MessageZh string `json:"message_zh"`
			MessageEn string `json:"message_en"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
	}
	if payload.Error.Code != "HME_CONNECTION_RETRY_WAIT" {
		t.Fatalf("code=%q want=HME_CONNECTION_RETRY_WAIT", payload.Error.Code)
	}
	if !strings.Contains(payload.Error.MessageZh, "本地自动连接冷却中") || strings.Contains(payload.Error.MessageZh, "Apple") {
		t.Fatalf("unexpected zh copy: %q", payload.Error.MessageZh)
	}
	if !strings.Contains(payload.Error.MessageEn, "Local auto-connection cooldown") || strings.Contains(payload.Error.MessageEn, "Apple") {
		t.Fatalf("unexpected en copy: %q", payload.Error.MessageEn)
	}
	if payload.Error.Message != payload.Error.MessageEn {
		t.Fatalf("expected English primary message for Accept-Language en-US, got %q", payload.Error.Message)
	}
}

func TestErrorI18nDistinguishesLocalCooldownVsAppleRateLimit(t *testing.T) {
	zhWait, enWait := localizeAPIErrorMessage("HME_CONNECTION_RETRY_WAIT", "")
	if !strings.Contains(zhWait, "本地自动连接冷却中") || strings.Contains(zhWait, "Apple") {
		t.Fatalf("HME_CONNECTION_RETRY_WAIT zh=%q must describe local cooldown without mentioning Apple", zhWait)
	}
	if !strings.Contains(enWait, "Local auto-connection cooldown") || strings.Contains(enWait, "Apple") {
		t.Fatalf("HME_CONNECTION_RETRY_WAIT en=%q must describe local cooldown without mentioning Apple", enWait)
	}

	zhRate, enRate := localizeAPIErrorMessage("APPLE_RATE_LIMITED", "")
	if !strings.Contains(zhRate, "Apple 上游触发频率限制") {
		t.Fatalf("APPLE_RATE_LIMITED zh=%q mismatch", zhRate)
	}
	if !strings.Contains(enRate, "Apple upstream rate limit reached") {
		t.Fatalf("APPLE_RATE_LIMITED en=%q mismatch", enRate)
	}
}

func TestAdminAPIRequestHMEConnectionMapsUpstreamProbeErrors(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("rate_limited_429_with_retry_after", func(t *testing.T) {
		srv, _, account, router := newTestForwardingServer(t, now)
		srv.hmeSync = &stubHMEConnectionRetryService{
			err: &apple.Error{
				Op:         "validate",
				Kind:       apple.ErrRateLimited,
				StatusCode: http.StatusTooManyRequests,
				RetryAfter: 45 * time.Second,
			},
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/api/v1/accounts/%d/hme-connection", account.ID), bytes.NewBufferString(`{"intent":"connect"}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		if w.Code != http.StatusTooManyRequests {
			t.Fatalf("status=%d want=429 body=%s", w.Code, w.Body.String())
		}
		if got := w.Header().Get("Retry-After"); got != "45" {
			t.Fatalf("Retry-After=%q want=45 body=%s", got, w.Body.String())
		}
	})

	t.Run("timeout_returns_504_not_500", func(t *testing.T) {
		srv, _, account, router := newTestForwardingServer(t, now)
		srv.hmeSync = &stubHMEConnectionRetryService{
			err: context.DeadlineExceeded,
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/api/v1/accounts/%d/hme-connection", account.ID), bytes.NewBufferString(`{"intent":"connect"}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		if w.Code != http.StatusGatewayTimeout {
			t.Fatalf("status=%d want=504 body=%s", w.Code, w.Body.String())
		}
	})
}
