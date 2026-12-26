package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applenative"
)

func TestWriteAPSErrorAndDeviceFirstError_MapsSidecarRoutingErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := &Server{}

	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "sidecar_node_unknown",
			err:        applenative.ErrSidecarNodeUnknown,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "DEVICE_SIDECAR_NODE_UNKNOWN",
		},
		{
			name:       "sidecar_proxy_required",
			err:        applenative.ErrSidecarProxyRequired,
			wantStatus: http.StatusBadRequest,
			wantCode:   "DEVICE_SIDECAR_PROXY_REQUIRED",
		},
	}

	for _, tc := range cases {
		t.Run("writeAPSError/"+tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/aps/provision", nil)
			srv.writeAPSError(c, tc.err)
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
			}
			if body.Error.Code != tc.wantCode {
				t.Fatalf("code=%q want=%q body=%s", body.Error.Code, tc.wantCode, w.Body.String())
			}
		})

		t.Run("writeDeviceFirstError/"+tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/device-onboard", nil)
			srv.writeDeviceFirstError(c, tc.err)
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
			}
			if body.Error.Code != tc.wantCode {
				t.Fatalf("code=%q want=%q body=%s", body.Error.Code, tc.wantCode, w.Body.String())
			}
		})
	}
}

func TestWriteAPSErrorAndDeviceFirstError_DoesNotShadowInvalidCredentialsOrRiskBlocked(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := &Server{}

	bareInvalidCred := &applenative.GSAStatusError{Code: -22406, Kind: applenative.ErrInvalidCredentials}
	wrappedInvalidCred := &applenative.GSAAuthError{
		Stage:          "gsa_complete",
		Endpoint:       "/grandslam/GsService2",
		HTTPStatus:     http.StatusOK,
		AppleErrorCode: "-22406",
		Summary:        "invalid_credentials",
		Err:            bareInvalidCred,
	}
	bareRiskBlocked := &applenative.GSAStatusError{Code: -28044, Kind: applenative.ErrRiskBlocked}
	unclassifiedProtocol := &applenative.GSAStatusError{Code: -99999, Kind: applenative.ErrUpstreamService}

	cases := []struct {
		name            string
		err             error
		wantStatus      int
		wantCode        string
		wantAppleCode   string
		wantStage       string
		wantSummary     string
		wantMsgContains string
	}{
		{
			name:            "bare_invalid_credentials_22406",
			err:             bareInvalidCred,
			wantStatus:      http.StatusUnauthorized,
			wantCode:        "INVALID_CREDENTIALS",
			wantAppleCode:   "-22406",
			wantMsgContains: "未通过认证",
		},
		{
			name:            "wrapped_invalid_credentials_22406",
			err:             wrappedInvalidCred,
			wantStatus:      http.StatusUnauthorized,
			wantCode:        "INVALID_CREDENTIALS",
			wantAppleCode:   "-22406",
			wantStage:       "gsa_complete",
			wantSummary:     "invalid_credentials",
			wantMsgContains: "-22406",
		},
		{
			name:            "bare_risk_blocked",
			err:             bareRiskBlocked,
			wantStatus:      http.StatusUnprocessableEntity,
			wantCode:        "APPLE_RISK_BLOCKED",
			wantAppleCode:   "-28044",
			wantMsgContains: "风控保护",
		},
		{
			name:            "unclassified_gsa_status_error",
			err:             unclassifiedProtocol,
			wantStatus:      http.StatusUnprocessableEntity,
			wantCode:        "APPLE_NATIVE_UPSTREAM_REJECTED",
			wantAppleCode:   "-99999",
			wantMsgContains: "协议状态错误",
		},
	}

	for _, tc := range cases {
		for _, path := range []string{"writeAPSError", "writeDeviceFirstError"} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/device-onboard", nil)
				if path == "writeAPSError" {
					srv.writeAPSError(c, tc.err)
				} else {
					srv.writeDeviceFirstError(c, tc.err)
				}
				if w.Code != tc.wantStatus {
					t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
				}
				var body struct {
					Error struct {
						Code    string         `json:"code"`
						Message string         `json:"message"`
						Details map[string]any `json:"details"`
					} `json:"error"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
				}
				if body.Error.Code != tc.wantCode {
					t.Fatalf("code=%q want=%q body=%s", body.Error.Code, tc.wantCode, w.Body.String())
				}
				if tc.wantAppleCode != "" && body.Error.Details["apple_error_code"] != tc.wantAppleCode {
					t.Fatalf("apple_error_code=%v want=%q body=%s", body.Error.Details["apple_error_code"], tc.wantAppleCode, w.Body.String())
				}
				if tc.wantStage != "" && body.Error.Details["stage"] != tc.wantStage {
					t.Fatalf("stage=%v want=%q body=%s", body.Error.Details["stage"], tc.wantStage, w.Body.String())
				}
				if tc.wantSummary != "" && body.Error.Details["summary"] != tc.wantSummary {
					t.Fatalf("summary=%v want=%q body=%s", body.Error.Details["summary"], tc.wantSummary, w.Body.String())
				}
				if tc.wantMsgContains != "" && body.Error.Message == "" {
					t.Fatalf("empty error message body=%s", w.Body.String())
				}
			})
		}
	}

	t.Run("writeAPSError/circle_step_preserves_circle_context", func(t *testing.T) {
		code := -22406
		circleErr := &applenative.CircleStepError{
			HTTPStatus:      http.StatusOK,
			Code:            &code,
			DeliveryUnknown: false,
			Err:             bareInvalidCred,
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/aps/provision", nil)
		srv.writeAPSError(c, circleErr)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status=%d want=%d body=%s", w.Code, http.StatusUnprocessableEntity, w.Body.String())
		}
		var body struct {
			Error struct {
				Code    string         `json:"code"`
				Details map[string]any `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
		}
		if body.Error.Code != "APPLE_NATIVE_UPSTREAM_REJECTED" {
			t.Fatalf("code=%q want=APPLE_NATIVE_UPSTREAM_REJECTED body=%s", body.Error.Code, w.Body.String())
		}
		if body.Error.Details["stage"] != "circle_step" || body.Error.Details["apple_error_code"] != "-22406" {
			t.Fatalf("unexpected circle details=%v body=%s", body.Error.Details, w.Body.String())
		}
		if body.Error.Details["delivery_unknown"] != false {
			t.Fatalf("delivery_unknown=%v want=false body=%s", body.Error.Details["delivery_unknown"], w.Body.String())
		}
	})
}
