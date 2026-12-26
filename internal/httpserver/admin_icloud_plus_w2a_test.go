package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applenative"
)

func TestAdminICloudPlus_StoreUpstream204StructuredDiagnostics(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("stage2_auth_code_204_returns_502_with_diagnostic_code_and_summary", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin/accounts/1/icloud-plus/store-session/verify", nil)

		err := &applenative.StoreAuthenticationError{
			Attempts: 1,
			Err: &applenative.StoreUpstreamError{
				Stage:        "auth_code",
				HTTPStatus:   http.StatusNoContent,
				Transport:    "go_http1",
				RouteSummary: "p42-buy.itunes.apple.com:204x1",
				Err:          applenative.ErrStoreRejected,
			},
		}
		(&Server{}).writeAdminICloudPlusError(c, err)

		if w.Code != http.StatusBadGateway {
			t.Fatalf("HTTP status=%d want 502 body=%s", w.Code, w.Body.String())
		}
		var body struct {
			Error struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Details map[string]any `json:"details"`
			} `json:"error"`
		}
		if decErr := json.Unmarshal(w.Body.Bytes(), &body); decErr != nil {
			t.Fatalf("decode json: %v body=%s", decErr, w.Body.String())
		}
		if body.Error.Code != applenative.ErrStoreRejected.Error() {
			t.Fatalf("code=%q want %q", body.Error.Code, applenative.ErrStoreRejected.Error())
		}
		if !strings.Contains(body.Error.Message, "HTTP 204") || !strings.Contains(body.Error.Message, "非验证码错误") {
			t.Fatalf("message %q should distinguish HTTP 204 from invalid verification code", body.Error.Message)
		}
		if body.Error.Details["stage"] != "auth_code" ||
			body.Error.Details["upstream_status"] != float64(http.StatusNoContent) ||
			body.Error.Details["diagnostic_code"] != "STORE_AUTH_CODE_EDGE_204" ||
			body.Error.Details["summary"] != "stage=auth_code;http=204;orig=edge_empty" ||
			body.Error.Details["route_summary"] != "p42-buy.itunes.apple.com:204x1" {
			t.Fatalf("unexpected details: %+v", body.Error.Details)
		}
	})

	t.Run("stage1_204_and_failure_type_diagnostics", func(t *testing.T) {
		u1 := &applenative.StoreUpstreamError{
			Stage:      "auth_password",
			HTTPStatus: http.StatusNoContent,
			Transport:  "go_http1",
			Err:        applenative.ErrStoreRejected,
		}
		d1 := storeUpstreamDetails(u1)
		if d1["diagnostic_code"] != "STORE_EDGE_NO_CONTENT_204" || d1["summary"] != "stage=auth_password;http=204;orig=edge_empty" {
			t.Fatalf("unexpected stage1 204 details: %+v", d1)
		}

		u2 := &applenative.StoreUpstreamError{
			Stage:       "auth_password",
			HTTPStatus:  http.StatusOK,
			FailureType: "5002",
			Transport:   "go_http1",
			Err:         applenative.ErrStoreRejected,
		}
		d2 := storeUpstreamDetails(u2)
		if d2["diagnostic_code"] != "STORE_FAILURE_5002" || d2["summary"] != "ft=5002" {
			t.Fatalf("unexpected failureType details: %+v", d2)
		}
	})
}
