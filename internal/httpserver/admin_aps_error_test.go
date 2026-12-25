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
