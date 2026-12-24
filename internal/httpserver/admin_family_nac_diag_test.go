package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applenative"
)

func TestNativeDelegateRejectionNACMessages(t *testing.T) {
	attached, missing := true, false
	for _, tc := range []struct {
		name   string
		err    *applenative.DelegateError
		want   []string
		absent []string
	}{
		{"missing", &applenative.DelegateError{Code: "DELEGATE_STATUS_3005", HasNAC: &missing, NACReason: "nac_hardware_enc_unavailable"}, []string{"未提供有效 NAC 硬件证明", "nac_hardware_enc_unavailable", "bash scripts/stage-and-build-sidecar.sh --fetch --build", "纯 Go NAC 引擎", "Mac-Hardware-Info（OABS）"}, []string{"已携带 NAC"}},
		{"attached", &applenative.DelegateError{Code: "DELEGATE_HTTP_409_STATUS_3005", HasNAC: &attached, NACSource: "oabs_export"}, []string{"已携带 NAC 证明", "nac_source=oabs_export", "完整性或有效性"}, []string{"构建纯 Go"}},
		{"reason_only", &applenative.DelegateError{Code: "DELEGATE_HTTP_403", Detail: "reason=invalid_mac_identity", HasNAC: &missing, NACReason: "nac_asset_not_mounted"}, []string{"invalid_mac_identity", "nac_asset_not_mounted"}, nil},
		{"unknown", &applenative.DelegateError{Code: "DELEGATE_STATUS_3005"}, []string{"携带状态未知", "DELEGATE_STATUS_3005"}, []string{"未提供有效 NAC", "构建纯 Go"}},
		{"unsupported", &applenative.DelegateError{Code: "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE"}, []string{"Apple 返回设备不受支持", "可能与硬件资格、设备激活配额或未提供有效真机 OABS 有关"}, []string{"已满", "3 账号", "出厂白名单"}},
		{"limit", &applenative.DelegateError{Code: "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE", Detail: "reason=device_account_limit"}, []string{"免费 iCloud 激活配额已满", "device_account_limit"}, []string{"可能与"}},
		{"bad_reason", &applenative.DelegateError{Code: "DELEGATE_STATUS_3005", HasNAC: &missing, NACReason: "secret\nvalue", NACSource: "secret/value"}, []string{"nac_unavailable"}, []string{"secret"}},
		{"oabs_account_mismatch_3005", &applenative.DelegateError{Code: "DELEGATE_STATUS_3005", HasNAC: &missing, NACReason: applenative.NACReasonOABSAccountMismatch}, []string{"已绑定其他账号", "nac_oabs_account_mismatch", "SIDECAR_NAC_OABS_ACCOUNT_KEY", "NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1", "SIDECAR_NAC_HARDWARE_FILE"}, []string{"构建纯 Go"}},
		{"oabs_shared_disabled_3005", &applenative.DelegateError{Code: "DELEGATE_STATUS_3005", HasNAC: &missing, NACReason: applenative.NACReasonOABSSharedDisabled}, []string{"未开启多账号共享开关", "nac_oabs_shared_disabled", "SIDECAR_NAC_OABS_ACCOUNT_KEY", "NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1", "SIDECAR_NAC_HARDWARE_FILE"}, []string{"构建纯 Go"}},
		{"nac_refresh_failed_shared_disabled", &applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed, Detail: "nac_refresh_failed", HasNAC: &missing, NACReason: applenative.NACReasonOABSSharedDisabled}, []string{"重新签发 NAC 硬件证明失败", "已终止后续无证明请求", "nac_oabs_shared_disabled", "SIDECAR_NAC_OABS_ACCOUNT_KEY", "NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1", "SIDECAR_NAC_HARDWARE_FILE"}, nil},
		{"nac_refresh_failed_account_mismatch", &applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed, Detail: "nac_refresh_failed", HasNAC: &missing, NACReason: applenative.NACReasonOABSAccountMismatch}, []string{"重新签发 NAC 硬件证明失败", "已绑定其他账号", "nac_oabs_account_mismatch", "SIDECAR_NAC_OABS_ACCOUNT_KEY", "NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1", "SIDECAR_NAC_HARDWARE_FILE"}, nil},
		{"nac_refresh_failed_generic", &applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed, Detail: "nac_refresh_failed", HasNAC: &missing, NACReason: "nac_asset_not_mounted"}, []string{"重新签发 NAC 硬件证明失败", "nac_asset_not_mounted"}, nil},
		{"generic_delegate_oabs_shared_disabled", &applenative.DelegateError{Code: "DELEGATE_HTTP_403", HasNAC: &missing, NACReason: applenative.NACReasonOABSSharedDisabled}, []string{"DELEGATE_HTTP_403", "nac_oabs_shared_disabled", "NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1", "SIDECAR_NAC_OABS_ACCOUNT_KEY", "SIDECAR_NAC_HARDWARE_FILE"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := fmt.Errorf("wrapped: %w", tc.err)
			msg, details := nativeDelegateRejectionMessage(err)
			for _, want := range append(tc.want, tc.err.Code) {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q missing %q", msg, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(msg, absent) {
					t.Errorf("message %q contains %q", msg, absent)
				}
			}
			if details["diagnostic_code"] != tc.err.Code {
				t.Fatalf("diagnostic code missing: %+v", details)
			}
			if tc.err.HasNAC != nil && details["has_nac"] != *tc.err.HasNAC {
				t.Fatalf("NAC status missing: %+v", details)
			}
			if tc.err.HasNAC == nil && details["has_nac"] != nil {
				t.Fatalf("unknown status inferred: %+v", details)
			}
			for _, entry := range []string{"family", "mail_setup"} {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/admin/accounts/1", nil)
				s := &Server{}
				if entry == "family" {
					s.adminFamilyRefreshError(c, err)
				} else {
					s.writeICloudMailSetupError(c, 1, "mail_setup", err)
				}
				if w.Code != http.StatusConflict {
					t.Fatalf("%s HTTP=%d body=%s", entry, w.Code, w.Body.String())
				}
				var payload map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(w.Body.String(), tc.err.Code) {
					t.Fatalf("%s lost diagnostic: %s", entry, w.Body.String())
				}
			}
		})
	}
	refreshErr := fmt.Errorf("wrapped: %w", &applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed})
	if got := classifyAdminUpstreamErrorCategory(refreshErr); got != "native_delegate_nac_refresh_failed" {
		t.Fatalf("classifyAdminUpstreamErrorCategory(nac_refresh_failed) = %q, want native_delegate_nac_refresh_failed", got)
	}
}
