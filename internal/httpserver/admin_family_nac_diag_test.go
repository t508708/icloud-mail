package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
)

func TestNativeDelegateRejectionNACMessages(t *testing.T) {
	attached, missing := true, false
	for _, tc := range []struct {
		name   string
		err    *applenative.DelegateError
		want   []string
		absent []string
	}{
		{"missing", &applenative.DelegateError{Code: "DELEGATE_STATUS_3005", HasNAC: &missing, NACReason: "nac_hardware_enc_unavailable"}, []string{"未提供有效 NAC 硬件证明", "nac_hardware_enc_unavailable", "bash scripts/stage-and-build-sidecar.sh --fetch --build", "纯 Go NAC 引擎", "Mac-Hardware-Info（OABS）", "已激活 iCloud/iCloud+", "@icloud.com"}, []string{"已携带 NAC"}},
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

func TestAnisetteNotConfiguredMessages(t *testing.T) {
	cases := []struct {
		name      string
		familySvc *applefamily.Service
		wants     []string
		absents   []string
	}{
		{
			name:      "no_native_provider_configured",
			familySvc: nil,
			wants:     []string{"未启用 Apple 原生认证服务", "stage-and-build-sidecar.sh --fetch --build", "ICLOUD_API_DEVICE_SIDECAR_TOKEN", "compose.sidecar.yaml", "高级兼容接入"},
			absents:   []string{"历史绑定的远端 Anisette"},
		},
		{
			name: "sidecar_configured_but_legacy_remote_v3_unavailable",
			familySvc: applefamily.New(nil, nil, config.Config{
				DeviceSidecarURL:   "http://device-sidecar:7979",
				DeviceSidecarToken: "test-token",
			}, nil),
			wants:   []string{"历史绑定的远端 Anisette", "自动迁移至 device-sidecar", "ICLOUD_API_ANISETTE_SERVERS"},
			absents: []string{"未启用 Apple 原生认证服务"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/accounts/device-onboard", nil)
			s := &Server{familyService: tc.familySvc}
			s.writeAppleOperationError(c, "device_onboard", applefamily.ErrAnisetteNotConfigured)
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d want 503 body=%s", w.Code, w.Body.String())
			}
			body := w.Body.String()
			for _, want := range tc.wants {
				if !strings.Contains(body, want) {
					t.Errorf("body %q missing %q", body, want)
				}
			}
			for _, absent := range tc.absents {
				if strings.Contains(body, absent) {
					t.Errorf("body %q unexpectedly contains %q", body, absent)
				}
			}
		})
	}
}

func TestNativeDelegateRejectionActivationPartitionAndUpstreamFocus(t *testing.T) {
	cases := []struct {
		name           string
		err            *applenative.DelegateError
		wantSubstrings []string
		wantOrigin     string
		wantAppleMsg   string
	}{
		{
			name: "wrong_partition_global_to_cn",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_STATUS_1",
				UpstreamReason:  "wrong_partition",
				UpstreamMessage: "Account belongs to icloud.com.cn",
				AttemptedOrigin: "setup.icloud.com",
			},
			wantSubstrings: []string{"分区不匹配", "setup.icloud.com（外区/全球）", "中国大陆（国区）", "Apple 响应重点：原文=Account belongs to icloud.com.cn"},
			wantOrigin:     "setup.icloud.com",
			wantAppleMsg:   "Account belongs to icloud.com.cn",
		},
		{
			name: "not_icloud_account",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_HTTP_409_NOT_ICLOUD_ACCOUNT",
				UpstreamReason:  "not_icloud_account",
				UpstreamMessage: "Not an iCloud account",
				AttemptedOrigin: "setup.icloud.com.cn",
			},
			wantSubstrings: []string{"尚未激活 iCloud 托管服务", "非 iCloud 账号", "setup.icloud.com.cn（中国大陆/云上贵州）", "Apple 响应重点：原文=Not an iCloud account"},
			wantOrigin:     "setup.icloud.com.cn",
			wantAppleMsg:   "Not an iCloud account",
		},
		{
			name: "not_activated_status_3001",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_HTTP_409_STATUS_3001",
				UpstreamMessage: "Account setup incomplete",
				AttemptedOrigin: "setup.icloud.com",
			},
			wantSubstrings: []string{"iCloud 服务尚未激活或初始化未完成", "DELEGATE_HTTP_409_STATUS_3001", "setup.icloud.com（外区/全球）", "Apple 响应重点：原文=Account setup incomplete"},
			wantOrigin:     "setup.icloud.com",
			wantAppleMsg:   "Account setup incomplete",
		},
		{
			name: "mail_not_activated",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_STATUS_1",
				UpstreamReason:  "mail_not_activated",
				UpstreamMessage: "Create an iCloud email address first",
				AttemptedOrigin: "setup.icloud.com",
			},
			wantSubstrings: []string{"尚未开通 @icloud.com 主邮箱", "Apple 响应重点：原文=Create an iCloud email address first"},
			wantOrigin:     "setup.icloud.com",
			wantAppleMsg:   "Create an iCloud email address first",
		},
		{
			name: "terms_required",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_STATUS_1",
				UpstreamReason:  "terms_required",
				UpstreamMessage: "Terms and Conditions must be accepted",
				AttemptedOrigin: "setup.icloud.com.cn",
			},
			wantSubstrings: []string{"最新 iCloud / 媒体服务条款", "原生双条款与网页条款同意", "setup.icloud.com.cn（中国大陆/云上贵州）", "Apple 响应重点：原文=Terms and Conditions must be accepted"},
			wantOrigin:     "setup.icloud.com.cn",
			wantAppleMsg:   "Terms and Conditions must be accepted",
		},
		{
			name: "account_locked",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_STATUS_1",
				UpstreamReason:  "account_locked",
				UpstreamMessage: "Apple ID is locked",
				AttemptedOrigin: "setup.icloud.com",
			},
			wantSubstrings: []string{"已被锁定或停用", "iforgot.apple.com", "Apple 响应重点：原文=Apple ID is locked"},
			wantOrigin:     "setup.icloud.com",
			wantAppleMsg:   "Apple ID is locked",
		},
		{
			name: "server_blocking_signin",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_STATUS_1",
				UpstreamReason:  "server_blocking_signin",
				UpstreamMessage: "Server problem is blocking sign in",
				AttemptedOrigin: "setup.icloud.com",
			},
			wantSubstrings: []string{"暂时拦截了本次登录", "代理出口 IP", "Apple 响应重点：原文=Server problem is blocking sign in"},
			wantOrigin:     "setup.icloud.com",
			wantAppleMsg:   "Server problem is blocking sign in",
		},
		{
			name: "bare_mobileme_status_1_with_detail_only",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_STATUS_1",
				Detail:          "status=0; mme_status=1",
				AttemptedOrigin: "setup.icloud.com",
			},
			wantSubstrings: []string{"mobileme status=1", "DELEGATE_MOBILEME_STATUS_1", "尚未在苹果真机激活过 iCloud", "账号分区选错", "setup.icloud.com（外区/全球）", "Apple 响应重点：status=0; mme_status=1"},
			wantOrigin:     "setup.icloud.com",
		},
		{
			name: "mobileme_refused_without_status_1_label",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_MOBILEME_REFUSED",
				AttemptedOrigin: "setup.icloud.com.cn",
			},
			wantSubstrings: []string{"Apple 拒绝签发 iCloud 业务令牌（诊断码：DELEGATE_MOBILEME_REFUSED）", "setup.icloud.com.cn（中国大陆/云上贵州）"},
			wantOrigin:     "setup.icloud.com.cn",
		},
		{
			name: "status_3001_with_explicit_terms_required_prefers_terms_guidance",
			err: &applenative.DelegateError{
				Code:            "DELEGATE_HTTP_409_STATUS_3001",
				UpstreamReason:  "terms_required",
				UpstreamMessage: "Terms and Conditions must be accepted",
				AttemptedOrigin: "setup.icloud.com.cn",
			},
			wantSubstrings: []string{"最新 iCloud / 媒体服务条款", "DELEGATE_HTTP_409_STATUS_3001", "Apple 响应重点：原文=Terms and Conditions must be accepted"},
			wantOrigin:     "setup.icloud.com.cn",
			wantAppleMsg:   "Terms and Conditions must be accepted",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, details := nativeDelegateRejectionMessage(fmt.Errorf("wrapped: %w", tc.err))
			for _, want := range tc.wantSubstrings {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q missing %q", msg, want)
				}
			}
			if tc.wantOrigin != "" && details["attempted_origin"] != tc.wantOrigin {
				t.Errorf("details[attempted_origin]=%v want %q", details["attempted_origin"], tc.wantOrigin)
			}
			if tc.wantAppleMsg != "" && details["apple_message"] != tc.wantAppleMsg {
				t.Errorf("details[apple_message]=%v want %q", details["apple_message"], tc.wantAppleMsg)
			}
		})
	}
}
