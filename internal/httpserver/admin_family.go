package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func nacMissingGuidanceMessage(nacReason string) string {
	switch nacReason {
	case applenative.NACReasonOABSAccountMismatch:
		return "进程级真机 OABS 硬件导出码已绑定其他账号（原因码：" + nacReason + "）；请通过 SIDECAR_NAC_OABS_ACCOUNT_KEY 指定该账号归属、开启多账号共享开关 NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1，或配置多机 SIDECAR_NAC_HARDWARE_FILE 硬件池"
	case applenative.NACReasonOABSSharedDisabled:
		return "进程级真机 OABS 硬件导出码未开启多账号共享开关 NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1（原因码：" + nacReason + "）；请通过 SIDECAR_NAC_OABS_ACCOUNT_KEY 指定账号归属、开启共享开关 NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1，或配置多机 SIDECAR_NAC_HARDWARE_FILE 硬件池"
	default:
		reasonText := nacReason
		if reasonText == "" {
			reasonText = "nac_unavailable"
		}
		return "当前侧车未提供有效 NAC 硬件证明（原因码：" + reasonText + "）；若账号需激活设备资格，请通过 bash scripts/stage-and-build-sidecar.sh --fetch --build 构建纯 Go NAC 引擎，并导入真机 Mac-Hardware-Info（OABS）导出码；若账号已激活 iCloud/iCloud+，请确认账号区域（国区/外区）、最新 iCloud 条款及 @icloud.com 主邮箱已就绪后重试"
	}
}

func nativeDelegateRejectionMessage(err error) (string, gin.H) {
	code := applenative.DelegateDiagnosticCode(err)
	msg := "iCloud 原生令牌交换未通过"
	details := gin.H{}
	if code == "" {
		return msg, details
	}
	msg += "（诊断码：" + code + "）"
	details["diagnostic_code"] = code
	if detail := applenative.DelegateDiagnosticDetail(err); detail != "" {
		details["diagnostic_detail"] = detail
	}
	upstreamReason := applenative.DelegateUpstreamReason(err)
	if upstreamReason != "" {
		details["upstream_reason"] = upstreamReason
	}
	hasNAC, nacReason, nacSource := applenative.DelegateNACDiagnostics(err)
	if hasNAC != nil {
		details["has_nac"] = *hasNAC
	}
	if nacReason != "" {
		details["nac_reason"] = nacReason
	}
	if nacSource != "" {
		details["nac_source"] = nacSource
	}
	switch {
	case applenative.IsNACRefreshFailedDelegateError(err):
		if applenative.IsOABSConfigNACReason(nacReason) {
			msg = "条款确认后重新签发 NAC 硬件证明失败，已终止后续无证明请求（诊断码：" + code + "）；" + nacMissingGuidanceMessage(nacReason)
		} else {
			reasonText := nacReason
			if reasonText == "" {
				reasonText = "nac_unavailable"
			}
			msg = "条款确认后重新签发 NAC 硬件证明失败，已终止后续无证明请求（诊断码：" + code + "，原因码：" + reasonText + "）；请检查侧车 NAC 引擎及真机 OABS 硬件配置后重试"
		}
	case applenative.IsInvalidMacIdentityDelegateError(err):
		msg = "Apple 返回 invalid_mac_identity / 3005（诊断码：" + code + "）"
		if hasNAC == nil {
			msg += "，本次 NAC 携带状态未知"
		} else if !*hasNAC {
			msg += "，" + nacMissingGuidanceMessage(nacReason)
		} else {
			source := nacSource
			if source == "" {
				source = "unknown"
			}
			msg += "，本次已携带 NAC 证明（nac_source=" + source + "），但上游仍拒绝设备身份；请检查所用真机 OABS 硬件导出码的完整性或有效性"
		}
	case strings.Contains(code, "ICLOUD_UNSUPPORTED_DEVICE"):
		if upstreamReason == "device_account_limit" {
			msg = "Apple 明确返回 device_account_limit，该设备免费 iCloud 激活配额已满（诊断码：" + code + "）；请使用仍有激活配额的真机设备"
		} else {
			msg = "Apple 返回设备不受支持（诊断码：" + code + "），可能与硬件资格、设备激活配额或未提供有效真机 OABS 有关"
		}
	case hasNAC != nil && !*hasNAC && applenative.IsOABSConfigNACReason(nacReason):
		msg += "；" + nacMissingGuidanceMessage(nacReason)
	}
	return msg, details
}

func (s *Server) adminFamilyAccount(c *gin.Context) (int64, bool) {
	return s.adminICloudAccount(c, false)
}

func (s *Server) adminNativeDeviceAccount(c *gin.Context) (int64, bool) {
	return s.adminICloudAccount(c, true)
}

func (s *Server) adminLookupAccount(c *gin.Context, id int64) (domain.Account, error) {
	if s.store != nil {
		return s.store.GetAccount(c.Request.Context(), id)
	}
	if value, exists := c.Get("test_account_lookup"); exists {
		if lookup, ok := value.(func(context.Context, int64) (domain.Account, error)); ok && lookup != nil {
			return lookup(c.Request.Context(), id)
		}
	}
	return domain.Account{}, store.ErrNotFound
}

func (s *Server) adminICloudAccount(c *gin.Context, allowDisabledWrite bool) (int64, bool) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return 0, false
	}
	account, err := s.adminLookupAccount(c, id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return 0, false
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		s.adminFamilyRefreshError(c, applefamily.ErrAccountUnavailable)
		return 0, false
	}
	if !allowDisabledWrite && !account.Enabled && c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		message := "主号已停用，请先启用主号"
		if strings.HasPrefix(strings.ToLower(c.GetHeader("Accept-Language")), "en") {
			message = "The account is disabled. Enable it before performing this operation."
		}
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", message)
		return 0, false
	}
	if s.familyService == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return 0, false
	}
	if !s.adminFamilyIdentityContext(c) {
		return 0, false
	}
	return id, true
}

func (s *Server) adminFamilyIdentityContext(c *gin.Context) bool {
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	ctx := applefamily.WithFamilyIdentityVisibility(c.Request.Context(), func(id int64) bool {
		return grants.allows(id, adminPermissionView) && grants.allows(id, adminPermissionManageAccount)
	})
	c.Request = c.Request.WithContext(ctx)
	return true
}

func (s *Server) adminAPIGetNativeAuth(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	status, err := s.familyService.GetAccountNativeStatus(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if status.HasSavedPassword {
		grants, grantErr := s.adminAPIGrantSnapshot(c)
		if grantErr != nil || !grants.allows(id, adminPermissionManageAccount) || !grants.allows(id, adminPermissionApproveSignin) {
			status.HasSavedPassword = false
		}
	}
	writeAdminAPIData(c, http.StatusOK, status)
}

func (s *Server) adminAPIStartNativeAuth(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		Password               string `json:"password"`
		UseLocalDeviceCode     *bool  `json:"use_local_device_code"`
		UseSavedCredentials    *bool  `json:"use_saved_credentials"`
		SyncDeviceRegistration *bool  `json:"sync_device_registration"`
		ForceReauth            *bool  `json:"force_reauth"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	useSaved := input.UseSavedCredentials != nil && *input.UseSavedCredentials && len(input.Password) == 0
	syncDevice := input.SyncDeviceRegistration != nil && *input.SyncDeviceRegistration
	forceReauth := input.ForceReauth != nil && *input.ForceReauth
	if (!useSaved && (!syncDevice || forceReauth) && len(input.Password) == 0) || len(input.Password) > 1024 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请填写 Apple ID 密码")
		return
	}
	if (useSaved || (syncDevice && !forceReauth && len(input.Password) == 0)) && (!s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) || !s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin)) {
		return
	}
	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	admin := mustSession(c)
	useLocal := false
	if input.UseLocalDeviceCode != nil {
		useLocal = *input.UseLocalDeviceCode
	} else {
		useLocal, _ = s.familyService.LocalDeviceCodeEligible(c.Request.Context(), id)
	}
	if ready, err := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), id); err == nil && ready && !s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin) {
		return
	}
	result, err := s.familyService.StartNativeLoginWithOptions(c.Request.Context(), id, admin.AdminID, password, applefamily.NativeLoginOptions{
		UseLocalDeviceCode:     useLocal,
		UseSavedCredentials:    useSaved,
		SyncDeviceRegistration: syncDevice,
		ForceReauth:            forceReauth,
	})
	s.writeNativeAuthResult(c, id, "apple_native_login", result, err)
}

func (s *Server) adminAPIRequestNativeCode(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string `json:"challenge_id"`
		Method      string `json:"method"`
		PhoneID     int    `json:"phone_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	admin := mustSession(c)
	result, err := s.familyService.RequestNativeCode(c.Request.Context(), id, admin.AdminID, input.ChallengeID, input.Method, input.PhoneID)
	s.writeNativeAuthResult(c, id, "apple_native_code_request", result, err)
}

func (s *Server) adminAPIVerifyNativeCode(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID            string  `json:"challenge_id"`
		Code                   string  `json:"code"`
		Method                 *string `json:"method"`
		PhoneID                *int    `json:"phone_id"`
		SyncDeviceRegistration *bool   `json:"sync_device_registration"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if len(input.Code) != 6 || strings.ContainsFunc(input.Code, func(r rune) bool { return r < '0' || r > '9' }) {
		s.writeNativeAuthResult(c, id, "apple_native_verify", applefamily.NativeAuthResult{}, applenative.ErrVerificationCode)
		return
	}
	admin := mustSession(c)
	syncDevice := input.SyncDeviceRegistration != nil && *input.SyncDeviceRegistration
	result, err := s.familyService.VerifyNativeCode(c.Request.Context(), id, admin.AdminID, input.ChallengeID, input.Code, input.Method, input.PhoneID, syncDevice)
	input.Code = ""
	s.writeNativeAuthResult(c, id, "apple_native_verify", result, err)
}

func (s *Server) writeNativeAuthResult(c *gin.Context, id int64, action string, result applefamily.NativeAuthResult, err error) {
	admin := mustSession(c)
	if err != nil {
		s.logger.Warn("Apple 原生认证操作失败", "account_id", id, "action", action, "error_category", classifyAdminUpstreamErrorCategory(err), "request_id", requestID(c))
		s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(id, 10), "failed", "")
		s.writeNativeAuthError(c, action, err)
		return
	}
	if result.TrustedPhones == nil {
		result.TrustedPhones = []applenative.TrustedPhone{}
	}
	if result.TrustedDeviceNames == nil {
		result.TrustedDeviceNames = []string{}
	}
	if result.Status == "authenticated" {
		if invalidator, ok := s.hmeSyncSnapshot().(interface{ InvalidateNativeHMEAvailability(int64) }); ok {
			invalidator.InvalidateNativeHMEAvailability(id)
		}
		if s.store != nil {
			if resetErr := s.store.ResetAccountSelfHealOnNativeAuth(c.Request.Context(), id, s.now().UTC()); resetErr != nil && s.logger != nil {
				s.logger.Warn("重置主号自愈状态失败", "account_id", id, "request_id", requestID(c))
			}
		}
	}
	outcome := result.Status
	if action == "apple_native_code_request" {
		outcome = "success"
	}
	s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(id, 10), outcome, "")
	status := http.StatusOK
	if (action == "apple_native_login" || action == "apple_native_verify") && result.Session == nil && result.ChallengeID != "" {
		status = http.StatusAccepted
	}
	writeAdminAPIData(c, status, result)
}

var (
	appleDiagnosticRequestID = regexp.MustCompile(`(?i)^(req-)?[0-9a-f]{4,8}(-[0-9a-f]{4,12}){1,4}$`)
	appleDiagnosticBuild     = regexp.MustCompile(`^[A-Z]?[0-9]{1,6}([._][0-9]{1,6}){0,4}$`)
	familyRegionSummary      = regexp.MustCompile(`^主号 [\p{Han}A-Za-z0-9 .()\-]{2,36} / 子号 [\p{Han}A-Za-z0-9 .()\-]{2,36}$`)
)

func nativeAuthErrorDetails(err error) (gin.H, *applenative.GSAAuthError) {
	var raw *applenative.GSAAuthError
	if !errors.As(err, &raw) || raw == nil {
		return nil, nil
	}
	// 响应和日志共用同一份筛选后的诊断，保留原错误供调用方判断。
	diagnostic := &applenative.GSAAuthError{
		HTTPStatus:     raw.HTTPStatus,
		AppleErrorCode: adminAppleServiceCode(raw.AppleErrorCode),
		Stage: adminDiagnosticLabel(raw.Stage, "gsa_init", "gsa_complete", "gsa_apptokens", "gsa_network",
			"gsa_relogin_after_2fa", "family_storage_join", "family_member_check", "terms_required", "continuation_still_required",
			"gsa_http_read", "gsa_request_build", "gsa_repair", "gsa_repair_bootstrap", "gsa_repair_options",
			"gsa_repair_auth_probe", "gsa_repair_consent", "gsa_repair_phone_skip", "gsa_repair_relogin", "gsa_repair_complete",
			"phone_discovery", "verify_code", "trust_2sv", "device_remove",
			"send_code_sms", "send_code_trusted_device", "send_code_voice", "device_list", "device_detail", "device_postdata",
			"verify_trusted_device", "fetch_app_tokens"),
		Endpoint: adminDiagnosticLabel(raw.Endpoint, "/auth", "/auth/verify/trusteddevice", "/auth/verify/phone",
			"/auth/verify/trusteddevice/securitycode", "/auth/verify/phone/securitycode",
			"/auth/2sv/trust", "/grandslam/GsService2", "/grandslam/GsService2/postdata",
			"/auth/repair", "/auth/repair/complete", "/appleid/account/manage/repair", "/appleid/account/manage/repair/options",
			"/appleid/account/manage/repair/privacy", "/appleid/account/manage/repair/privacy/consent",
			"/appleid/account/manage/repair/privacy/consent/adiToAspPrivacyConsent",
			"/appleid/account/manage/security/devices", "/appleid/account/manage/security/devices/summary"),
		ContentType: adminDiagnosticLabel(raw.ContentType, "text/html", "application/json", "text/xml", "application/xml", "application/x-apple-plist"),
		Summary: adminDiagnosticLabel(raw.Summary, "empty_body", "apple_service_error", "html_challenge_or_access_denied",
			"continuation_still_required", "terms_required",
			"plist_status_error", "signin_restricted", "account_locked", "network_error", "http_status_error",
			"read_error", "response_too_large", "missing_response", "invalid_plist_body", "invalid_json_body",
			"repair_unauthorized", "repair_http_error", "repair_persisted", "apptoken_empty", "manual_repair_required",
			"missing_repair_identity", "disallowed_repair_redirect", "marshal_consent_error", "repair_incomplete_after_phone_skip",
			"invalid_discovery_body", "missing_manage_devices", "disallowed_target_host", "request_build_error",
			"missing_srp_challenge", "invalid_srp_parameters", "srp_process_failed", "srp_verify_failed", "spd_decrypt_failed",
			"invalid_continuation", "apptoken_box_invalid", "apptoken_gcm_failed", "apptoken_plist_invalid"),
	}
	if appleDiagnosticRequestID.MatchString(raw.AppleRequestID) {
		diagnostic.AppleRequestID = raw.AppleRequestID
	}
	if appleDiagnosticBuild.MatchString(raw.BuildVersion) {
		diagnostic.BuildVersion = raw.BuildVersion
	}
	return gin.H{
		"stage":            diagnostic.Stage,
		"endpoint":         diagnostic.Endpoint,
		"upstream_status":  diagnostic.HTTPStatus,
		"content_type":     diagnostic.ContentType,
		"apple_error_code": diagnostic.AppleErrorCode,
		"summary":          diagnostic.Summary,
		"apple_request_id": diagnostic.AppleRequestID,
		"build_version":    diagnostic.BuildVersion,
	}, diagnostic
}

func isGSATwoFactorDiagnosticStage(stage string) bool {
	stage = strings.TrimSpace(stage)
	return stage == "phone_discovery" ||
		stage == "verify_code" ||
		stage == "trust_2sv" ||
		strings.HasPrefix(stage, "send_code_")
}

func (s *Server) writeGSAAuthDiagnosticError(c *gin.Context, action string, err error, default502Message string) bool {
	details, diagnostic := nativeAuthErrorDetails(err)
	if diagnostic != nil && s.logger != nil {
		s.logger.Warn("Apple 原生认证上游诊断", "action", action,
			"stage", diagnostic.Stage, "endpoint", diagnostic.Endpoint,
			"upstream_status", diagnostic.HTTPStatus, "content_type", diagnostic.ContentType,
			"apple_error_code", diagnostic.AppleErrorCode, "summary", diagnostic.Summary,
			"apple_request_id", diagnostic.AppleRequestID, "build_version", diagnostic.BuildVersion,
			"request_id", requestID(c))
	}
	if errors.Is(err, applenative.ErrSignInRestricted) {
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_SIGNIN_RESTRICTED", appleSignInRestrictedMessage, details)
		return true
	}
	if errors.Is(err, applenative.ErrAccountLocked) {
		codeHint := "-20209"
		if diagnostic != nil && diagnostic.AppleErrorCode != "" {
			codeHint = diagnostic.AppleErrorCode
		}
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_ACCOUNT_LOCKED",
			fmt.Sprintf("该 Apple ID 因安全保护已被 Apple 临时锁定（错误码 %s），请先前往 iforgot.apple.com 解锁或重设密码，并在账号编辑页同步更新新密码后再试（切勿继续重试）", codeHint), details)
		return true
	}
	if errors.Is(err, applenative.ErrAccountRepairRequired) {
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_ACCOUNT_REPAIR_REQUIRED", appleAccountRepairRequiredMessage, details)
		return true
	}
	if errors.Is(err, applenative.ErrVerificationCode) && details != nil {
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "INVALID_VERIFICATION_CODE",
			"验证码无效或已过期，请确认后重试", details)
		return true
	}
	if errors.Is(err, applenative.ErrNativeSessionExpired) &&
		(details != nil || action == "apple_native_code_request" || action == "apple_native_verify") {
		writeAdminAPIErrorDetails(c, http.StatusUnauthorized, "NATIVE_SESSION_EXPIRED",
			"当前二次验证上游会话令牌已失效或被 Apple 拒绝，请重新输入密码发起登录", details)
		return true
	}
	if errors.Is(err, applenative.ErrAppTokenMissing) && details != nil {
		writeAdminAPIErrorDetails(c, http.StatusBadGateway, "APPLE_APP_TOKEN_MISSING",
			"Apple 未返回所需的原生服务令牌", details)
		return true
	}
	if errors.Is(err, applenative.ErrCodeCooldown) || errors.Is(err, applenative.ErrRateLimited) ||
		(diagnostic != nil && diagnostic.HTTPStatus == http.StatusTooManyRequests) {
		upstreamStatus := 0
		if diagnostic != nil {
			upstreamStatus = diagnostic.HTTPStatus
		}
		if s.writeAppleTransportError(c, action, err, upstreamStatus) {
			return true
		}
	}
	if errors.Is(err, applenative.ErrUpstreamService) && (details != nil || default502Message != "") {
		upstreamStatus := 0
		if diagnostic != nil {
			upstreamStatus = diagnostic.HTTPStatus
		}
		if s.writeAppleTransportError(c, action, err, upstreamStatus) {
			return true
		}
		status, code := http.StatusBadGateway, "APPLE_UPSTREAM_ERROR"
		message := default502Message
		if message == "" {
			message = "Apple 原生认证服务暂时不可用，请稍后重试"
		}
		if diagnostic != nil && (diagnostic.HTTPStatus >= 400 && diagnostic.HTTPStatus < 500 || diagnostic.HTTPStatus == http.StatusOK && diagnostic.AppleErrorCode != "") {
			status, code = http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED"
			if diagnostic.HTTPStatus == http.StatusOK && diagnostic.AppleErrorCode != "" {
				message = fmt.Sprintf("Apple 原生接口返回协议状态错误（错误码 %s）", diagnostic.AppleErrorCode)
			} else if diagnostic.AppleErrorCode != "" {
				message = fmt.Sprintf("Apple 原生认证接口拒绝了本次请求（Apple 错误码 %s，HTTP %d），请检查账号安全状态或代理出口后重试", diagnostic.AppleErrorCode, diagnostic.HTTPStatus)
			} else if isGSATwoFactorDiagnosticStage(diagnostic.Stage) {
				message = fmt.Sprintf("Apple 原生二次验证接口拒绝了本次请求（HTTP %d）。可在已受信任 Apple 设备的“设置 → Apple 账户 → 登录与安全性 → 获取验证码”主动获取 6 位码直接填入，或检查账号代理出口", diagnostic.HTTPStatus)
			} else if strings.HasPrefix(strings.TrimSpace(diagnostic.Stage), "gsa_repair") {
				message = fmt.Sprintf("Apple 原生协议修复接口拒绝了本次请求（HTTP %d），请检查账号安全状态或代理出口后重试", diagnostic.HTTPStatus)
			} else {
				message = fmt.Sprintf("Apple 原生认证接口拒绝了本次请求（HTTP %d），请检查账号安全状态或代理出口后重试", diagnostic.HTTPStatus)
			}
		}
		writeAdminAPIErrorDetails(c, status, code, message, details)
		return true
	}
	return false
}

func (s *Server) writeNativeAuthError(c *gin.Context, action string, err error) {
	if s.writeGSAAuthDiagnosticError(c, action, err, "Apple 原生二次验证服务暂时不可用，请稍后重试") {
		return
	}
	s.adminFamilyRefreshError(c, err)
}

func writeAdminAPIErrorDetails(c *gin.Context, status int, code, message string, details gin.H) {
	writeErrorEnvelope(c, status, code, message, details)
}

func (s *Server) adminAPILogoutNativeAuth(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	if err := s.familyService.LogoutNative(c.Request.Context(), id); err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "apple_native_logout", "account", strconv.FormatInt(id, 10), "success", "")
	c.Status(http.StatusNoContent)
}

func (s *Server) adminAPIGetFamily(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	status, err := s.familyService.GetFamilyStatus(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, status)
}

func (s *Server) adminAPIRefreshFamily(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	if c.Request.ContentLength != 0 {
		var input struct{}
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
	}
	status, err := s.familyService.RefreshFamilyStatus(c.Request.Context(), id)
	if err != nil {
		s.adminFamilyRefreshError(c, err)
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "apple_family_refresh", "account", strconv.FormatInt(id, 10), "success", "")
	writeAdminAPIData(c, http.StatusOK, status)
}

func familyPreconditionDetailsAndMessage(precond *applenative.FamilyPreconditionError) (string, gin.H) {
	msg := "当前家庭角色或成员状态不满足操作条件"
	details := gin.H{}
	if precond == nil {
		return msg, details
	}
	if precond.StatusCode != 0 {
		details["apple_status"] = precond.StatusCode
	}
	switch precond.Check {
	case "terms_not_accepted":
		msg = "目标子号尚未启用 iCloud 或未同意最新服务条款与隐私协议，请先在该子号详情页完成「激活并设置 iCloud 邮箱」后再入组"
	case "invalid_icloud_account":
		msg = "目标子号尚未激活 iCloud 服务，请先在该子号详情页完成 iCloud 激活后再入组"
	case "organizer_payment_verification_required":
		msg = "主号（家庭组织者）需先在 Apple 账号中完成付款方式验证后，才能直接将成员拉入家庭组"
	case "send_invitation_only":
		msg = "Apple 限制该目标子号仅支持通过「发送家庭邀请」方式加入，暂不支持免邀请直接拉入"
	case "member_already_in_family":
		msg = "目标子号已在当前家庭组中（或已加入其他家庭组），请先刷新家庭状态核实"
	case "family_full":
		msg = "目标主号家庭组成员已满（6/6），请先在主号移除闲置成员腾出名额或选择其他未满员主号"
	case "region_mismatch":
		if familyRegionSummary.MatchString(precond.SafeLocalSummary) {
			msg = fmt.Sprintf("跨区不兼容（%s）", precond.SafeLocalSummary)
		} else {
			msg = "跨区不兼容（主号与子号所属 Apple 账户国家/地区不一致）"
		}
	case "not_eligible_to_invite":
		msg = "目标子号当前不满足 Apple 家庭共享加入条件，请检查主号与子号的 Apple 分区/国家设置是否一致，或核实子号一年内是否已切换过两次家庭组"
	default:
		return msg, details
	}
	details["precondition_check"] = precond.Check
	return msg, details
}

func familyDiagnosticOperation(op string) string {
	return adminDiagnosticLabel(op, "family_bag", "family_request", "family_mutation", "addFamilyMember",
		"family_storage_join", "family_member_check",
		"createFamily", "removeFamilyMember", "leaveFamily", "buildInvite", "registerInvite", "acceptInvite",
		"shareStorage", "joinStorage", "leaveStorage", "updateSharedServices", "checkICloudMember",
		"getFamilyDetails", "checkFamilyEligibility", "getFamilyStorage", "getSharedServices")
}

func familyDiagnosticReasonClass(raw string) string {
	return adminDiagnosticLabel(raw,
		"region_mismatch", "family_full", "already_in_family", "member_switch_limit",
		"payment_required", "terms_required", "invalid_credentials_or_pet",
		"child_account_restricted", "account_ineligible", "two_factor_required",
		"verification_required", "action_cannot_be_completed", "empty_body", "unknown")
}

func familyDiagnosticContentType(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > 64 {
		return ""
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	for _, p := range parts {
		for i := 0; i < len(p); i++ {
			c := p[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '+' || c == '-') {
				return ""
			}
		}
	}
	return trimmed
}

func familyDiagnosticResponseKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(keys), 20))
	for _, k := range keys {
		if len(out) >= 20 {
			break
		}
		if k == "" || len(k) > 48 {
			continue
		}
		safe := true
		for i := 0; i < len(k); i++ {
			c := k[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-') {
				safe = false
				break
			}
		}
		if safe {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func familyUpstreamDetails(famUp *applenative.FamilyUpstreamError) gin.H {
	if famUp == nil {
		return nil
	}
	details := gin.H{}
	if op := familyDiagnosticOperation(famUp.Operation); op != "" {
		details["operation"] = op
	}
	if famUp.HTTPStatus != 0 {
		details["upstream_status"] = famUp.HTTPStatus
	}
	if famUp.StatusCode != 0 {
		details["apple_status"] = famUp.StatusCode
	}
	if rawStatus := familyDiagnosticRawStatus(famUp.RawStatus); rawStatus != "" {
		details["raw_status"] = rawStatus
	}
	if reason := familyDiagnosticReasonClass(famUp.ReasonClass); reason != "" && reason != "unknown" {
		details["reason_class"] = reason
	}
	if safeMsg := applenative.SanitizeFamilyStatusMessage(famUp.StatusMessage); safeMsg != "" {
		details["status_message"] = safeMsg
	}
	if len(details) == 0 {
		return nil
	}
	return details
}

func formatFamilyUpstreamMessage(defaultMsg string, famUp *applenative.FamilyUpstreamError) string {
	if famUp == nil {
		return defaultMsg
	}
	var hints []string
	if op := familyDiagnosticOperation(famUp.Operation); op != "" {
		hints = append(hints, op)
	}
	if famUp.HTTPStatus != 0 {
		hints = append(hints, "HTTP "+strconv.Itoa(famUp.HTTPStatus))
	}
	if famUp.StatusCode != 0 {
		hints = append(hints, "status="+strconv.Itoa(famUp.StatusCode))
	}
	if len(hints) == 0 {
		return defaultMsg
	}
	return defaultMsg + "（" + strings.Join(hints, " · ") + "）"
}

func familyUpstreamOperationBaseMessage(famUp *applenative.FamilyUpstreamError) string {
	if famUp == nil {
		return "读取 Apple 家庭状态失败"
	}
	switch famUp.Operation {
	case "addFamilyMember":
		return "Apple 拒绝将此成员加入家庭组"
	case "buildInvite", "registerInvite":
		return "Apple 拒绝生成家庭共享邀请"
	case "acceptInvite":
		return "Apple 拒绝接受家庭共享邀请"
	case "removeFamilyMember":
		return "Apple 拒绝移除该家庭成员"
	case "createFamily":
		return "Apple 拒绝创建家庭共享组"
	case "leaveFamily":
		return "Apple 拒绝退出当前家庭组"
	case "shareStorage", "joinStorage", "leaveStorage", "updateSharedServices":
		return "Apple 拒绝切换家庭共享存储状态"
	default:
		if famUp.HTTPStatus == http.StatusOK || famUp.HTTPStatus >= 400 && famUp.HTTPStatus < 500 {
			return "Apple 拒绝了当前家庭共享操作"
		}
		return "读取 Apple 家庭状态失败"
	}
}

func formatFamilyUpstreamRejectionMessage(famUp *applenative.FamilyUpstreamError) string {
	base := familyUpstreamOperationBaseMessage(famUp)
	formatted := formatFamilyUpstreamMessage(base, famUp)
	if famUp != nil && famUp.Operation == "addFamilyMember" {
		switch familyDiagnosticReasonClass(famUp.ReasonClass) {
		case "region_mismatch":
			return formatted + "：主号与子号所属 Apple 账户国家/地区不一致"
		case "family_full":
			return formatted + "：主号家庭组人数已达上限（最多 6 人）"
		case "already_in_family":
			return formatted + "：目标子号当前已属于其他家庭组，请先退出后再加入"
		case "member_switch_limit":
			return formatted + "：目标子号一年内切换家庭组次数已达 Apple 上限"
		case "payment_required":
			return formatted + "：主号缺少有效付款方式或需要完成付款安全校验"
		case "terms_required":
			return formatted + "：目标子号或主号尚未同意最新 iCloud 服务条款"
		case "invalid_credentials_or_pet":
			return formatted + "：子号身份验证令牌（PET）无效或已过期，请重试"
		case "child_account_restricted":
			return formatted + "：目标账号为受限儿童账号，无法通过此方式加入"
		case "account_ineligible":
			return formatted + "：Apple 判定该子号当前不符合加入家庭组资格"
		case "two_factor_required":
			return formatted + "：目标子号需开启或完成双重认证后方可加入"
		case "verification_required":
			return formatted + "：目标子号需要完成 Apple 账户安全验证或修复"
		case "action_cannot_be_completed":
			return formatted + "：Apple 上游暂时拒绝完成此操作（Cannot Complete Action）"
		default:
			return formatted + "：请检查主号与子号所属 Apple 账户国家/地区是否一致、子号一年内是否已切换过两次家庭组，或主号家庭组是否已满员"
		}
	}
	if famUp != nil && (famUp.Operation == "removeFamilyMember" || famUp.Operation == "leaveFamily") {
		switch familyDiagnosticReasonClass(famUp.ReasonClass) {
		case "child_account_restricted":
			return formatted + "：受限儿童账号无法直接移出或退出家庭组"
		case "two_factor_required":
			return formatted + "：账号需完成双重认证后方可移出或退出家庭组"
		case "verification_required":
			return formatted + "：账号需要完成 Apple 账户安全验证或修复"
		case "action_cannot_be_completed":
			return formatted + "：Apple 上游暂时拒绝完成此操作（Cannot Complete Action）"
		default:
			if safeMsg := applenative.SanitizeFamilyStatusMessage(famUp.StatusMessage); safeMsg != "" {
				return formatted + "：" + safeMsg
			}
		}
	}
	return formatted
}

func (s *Server) logAdminNativeAccountChanged(c *gin.Context, scope string) {
	if s == nil || s.logger == nil {
		return
	}
	attrs := []any{
		"scope", scope,
		"status", http.StatusConflict,
		"code", "NATIVE_ACCOUNT_CHANGED",
		"request_id", requestID(c),
	}
	if c != nil {
		if rawID := strings.TrimSpace(c.Param("id")); rawID != "" {
			if parsed, parseErr := strconv.ParseInt(rawID, 10, 64); parseErr == nil {
				attrs = append(attrs, "account_id", parsed)
			}
		}
		if c.Request != nil {
			attrs = append(attrs, "method", c.Request.Method, "path", c.FullPath())
		}
	}
	s.logger.Warn("账号原生连接状态在操作期间发生变更", attrs...)
}

func familyDiagnosticRawStatus(raw string) string {
	normalized := applenative.SanitizeFamilyRawStatus(raw)
	if normalized == "" {
		return ""
	}
	if sanitized := applenative.SanitizeFamilyStatusMessage(normalized); sanitized != normalized {
		return ""
	}
	return normalized
}

func (s *Server) logAdminUpstreamRejection(c *gin.Context, scope string, status int, code string, famUp *applenative.FamilyUpstreamError) {
	if s == nil || s.logger == nil {
		return
	}
	attrs := []any{
		"scope", scope,
		"status", status,
		"code", code,
		"request_id", requestID(c),
	}
	if c != nil {
		if rawID := strings.TrimSpace(c.Param("id")); rawID != "" {
			if parsed, parseErr := strconv.ParseInt(rawID, 10, 64); parseErr == nil {
				attrs = append(attrs, "account_id", parsed)
			}
		}
		if c.Request != nil {
			attrs = append(attrs, "method", c.Request.Method, "path", c.FullPath())
		}
	}
	if famUp != nil {
		attrs = append(attrs,
			"upstream_operation", familyDiagnosticOperation(famUp.Operation),
			"upstream_http_status", famUp.HTTPStatus,
			"apple_status_code", famUp.StatusCode,
			"upstream_raw_status", familyDiagnosticRawStatus(famUp.RawStatus),
			"upstream_reason_class", familyDiagnosticReasonClass(famUp.ReasonClass),
			"upstream_response_keys", familyDiagnosticResponseKeys(famUp.ResponseKeys),
			"upstream_content_type", familyDiagnosticContentType(famUp.ContentType),
			"upstream_body_bytes", famUp.BodyBytes,
			"upstream_safe_message", applenative.SanitizeFamilyStatusMessage(famUp.StatusMessage),
		)
	}
	s.logger.Warn("Apple 上游拒绝家庭共享操作", attrs...)
}

func (s *Server) adminFamilyRefreshError(c *gin.Context, err error) {
	s.writeAppleOperationError(c, "apple_family", err)
}

func antiBanRetryAfterDuration(err error, now time.Time) time.Duration {
	if err == nil {
		return 0
	}
	if now.IsZero() {
		now = time.Now()
	}
	var maxDelay time.Duration
	update := func(d time.Duration) {
		if d > maxDelay {
			maxDelay = d
		}
	}
	var openErr *applefamily.EgressOpenError
	if errors.As(err, &openErr) && openErr != nil {
		if d := openErr.RetryAfterDuration(); d > 0 {
			update(d)
		} else if openErr.RetryAfter > 0 {
			update(openErr.RetryAfter)
		}
	}
	var retryAfterMethod interface{ RetryAfter() time.Duration }
	if errors.As(err, &retryAfterMethod) && retryAfterMethod != nil {
		update(retryAfterMethod.RetryAfter())
	}
	var retryAfterDurationMethod interface{ RetryAfterDuration() time.Duration }
	if errors.As(err, &retryAfterDurationMethod) && retryAfterDurationMethod != nil {
		update(retryAfterDurationMethod.RetryAfterDuration())
	}
	var riskResumeAt interface{ AccountRiskResumeAt() time.Time }
	if errors.As(err, &riskResumeAt) && riskResumeAt != nil {
		if resumeAt := riskResumeAt.AccountRiskResumeAt(); !resumeAt.IsZero() && resumeAt.After(now) {
			update(resumeAt.Sub(now))
		}
	}
	if d := retryAfterDuration(err, now); d > 0 {
		update(d)
	}
	return maxDelay
}

func antiBanRetryAfterSeconds(err error, now time.Time) int64 {
	return retryAfterSecondsFromDuration(antiBanRetryAfterDuration(err, now))
}

func formatAntiBanRetryAfterZh(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	if seconds < 60 {
		return fmt.Sprintf("约 %d 秒后自动恢复", seconds)
	}
	if seconds < 3600 {
		minutes := (seconds + 59) / 60
		return fmt.Sprintf("约 %d 分钟后自动恢复", minutes)
	}
	hours := seconds / 3600
	mins := (seconds%3600 + 59) / 60
	if mins == 60 {
		hours++
		mins = 0
	}
	if mins > 0 {
		return fmt.Sprintf("约 %d 小时 %d 分钟后自动恢复", hours, mins)
	}
	return fmt.Sprintf("约 %d 小时后自动恢复", hours)
}

func egressOpenReasonLabel(reason, scope string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "network":
		return "代理出口连续网络异常"
	case "shared_rate_limit":
		return "共享出口触发 Apple 频率限制"
	case "risk_cascade":
		return "共享出口多号触发风控级联"
	case "rate_limited":
		return "单号请求频率冷却"
	case "risk_isolated", "risk_lock_isolated":
		return "单号风控隔离"
	case "capacity_exhausted":
		return "出口并发槽位已满"
	default:
		switch strings.ToLower(strings.TrimSpace(scope)) {
		case "account":
			return "单号出口保护"
		case "shared":
			return "共享代理出口熔断"
		default:
			return ""
		}
	}
}

func formatEgressOpenError(openErr *applefamily.EgressOpenError, retrySec int64) (string, gin.H) {
	if openErr == nil && retrySec <= 0 {
		return "当前出口暂缓请求，请稍后重试", nil
	}
	reasonLabel := ""
	if openErr != nil {
		reasonLabel = egressOpenReasonLabel(openErr.Reason, openErr.Scope)
	}
	msg := "当前出口暂缓请求"
	if reasonLabel != "" {
		msg = "当前出口已暂缓请求（" + reasonLabel + "）"
	}
	if retrySec > 0 {
		msg += "，" + formatAntiBanRetryAfterZh(retrySec)
	}
	if openErr != nil {
		msg += "，可在系统设置 → 防封熔断面板一键解除或切换代理"
	} else {
		msg += "，请稍后重试"
	}
	details := gin.H{}
	if openErr != nil {
		if r := strings.TrimSpace(openErr.Reason); r != "" {
			details["reason"] = r
		}
		if sc := strings.TrimSpace(openErr.Scope); sc != "" {
			details["scope"] = sc
		}
		if openErr.TrippedByRisk {
			details["tripped_by_risk"] = true
		}
	}
	if retrySec > 0 {
		details["retry_after_seconds"] = retrySec
	}
	if len(details) == 0 {
		details = nil
	}
	return msg, details
}

func classifyAppleAntiBanError(err error) (adminAPIAppleError, bool) {
	return classifyAppleAntiBanErrorAt(err, time.Now())
}

func classifyAppleAntiBanErrorAt(err error, now time.Time) (adminAPIAppleError, bool) {
	switch {
	case errors.Is(err, applefamily.ErrAntiBanPanicStop):
		return adminAPIAppleError{
			Status:  http.StatusServiceUnavailable,
			Code:    "ANTIBAN_PANIC_STOP",
			Message: "防封全局急停已开启，敏感操作已暂停",
		}, true
	case errors.Is(err, applefamily.ErrAccountRiskFrozen):
		msg := "该账号因触发风控保护已冻结，请先确认安全后手动解冻"
		retrySec := antiBanRetryAfterSeconds(err, now)
		var details gin.H
		if retrySec > 0 {
			msg += "（" + formatAntiBanRetryAfterZh(retrySec) + "）"
			details = gin.H{"retry_after_seconds": retrySec}
		}
		return adminAPIAppleError{
			Status:            http.StatusConflict,
			Code:              "ACCOUNT_RISK_FROZEN",
			Message:           msg,
			RetryAfterSeconds: retrySec,
			Details:           details,
		}, true
	case errors.Is(err, applefamily.ErrFamilyRiskObserveCooldown):
		msg := "同家庭组近期触发风控，该账号处于安全观察冷却期，请确认风险解除后再操作或手动解除观察期"
		retrySec := antiBanRetryAfterSeconds(err, now)
		var details gin.H
		if retrySec > 0 {
			msg += "（" + formatAntiBanRetryAfterZh(retrySec) + "）"
			details = gin.H{"retry_after_seconds": retrySec}
		}
		return adminAPIAppleError{
			Status:            http.StatusConflict,
			Code:              "FAMILY_RISK_OBSERVE_COOLDOWN",
			Message:           msg,
			RetryAfterSeconds: retrySec,
			Details:           details,
		}, true
	case errors.Is(err, applefamily.ErrDedicatedProxyRequired):
		return adminAPIAppleError{
			Status:  http.StatusConflict,
			Code:    "DEDICATED_PROXY_REQUIRED",
			Message: "当前防封策略要求使用独立代理，请先为账号配置专用代理",
		}, true
	case errors.Is(err, applefamily.ErrCrossRegionSensitiveBlocked):
		return adminAPIAppleError{
			Status:  http.StatusConflict,
			Code:    "CROSS_REGION_SENSITIVE_BLOCKED",
			Message: "当前代理出口与账号归属分区不一致，高敏操作已被防封策略拦截",
		}, true
	case errors.Is(err, applefamily.ErrDatacenterSensitiveBlocked):
		return adminAPIAppleError{
			Status:  http.StatusConflict,
			Code:    "DATACENTER_SENSITIVE_BLOCKED",
			Message: "当前代理出口为机房 IP，高敏操作已被防封策略拦截",
		}, true
	case errors.Is(err, applefamily.ErrAnisetteReprovisionRateLimited):
		msg := "该账号 24 小时内设备重建次数已达上限，请稍后再试"
		retrySec := antiBanRetryAfterSeconds(err, now)
		var details gin.H
		if retrySec > 0 {
			msg += "（" + formatAntiBanRetryAfterZh(retrySec) + "）"
			details = gin.H{"retry_after_seconds": retrySec}
		}
		return adminAPIAppleError{
			Status:            http.StatusTooManyRequests,
			Code:              "ANISETTE_REPROVISION_RATE_LIMITED",
			Message:           msg,
			RetryAfterSeconds: retrySec,
			Details:           details,
		}, true
	case errors.Is(err, applefamily.ErrAPSReconnectBreakerOpen):
		return adminAPIAppleError{
			Status:  http.StatusServiceUnavailable,
			Code:    "APS_RECONNECT_BREAKER_OPEN",
			Message: "推送通道连续重连失败已触发熔断保护，请稍后重试",
		}, true
	case errors.Is(err, applefamily.ErrEgressOpen):
		var openErr *applefamily.EgressOpenError
		if !errors.As(err, &openErr) {
			openErr = nil
		}
		retrySec := antiBanRetryAfterSeconds(err, now)
		msg, details := formatEgressOpenError(openErr, retrySec)
		return adminAPIAppleError{
			Status:            http.StatusServiceUnavailable,
			Code:              "EGRESS_CIRCUIT_OPEN",
			Message:           msg,
			RetryAfterSeconds: retrySec,
			Details:           details,
		}, true
	default:
		return adminAPIAppleError{}, false
	}
}

func (s *Server) writeAppleAntiBanError(c *gin.Context, scope string, err error) bool {
	if errors.Is(err, applefamily.ErrEgressOpen) {
		// 保持 writeAppleOperationError / admin_icloud_mail_setup 的既有 ErrEgressOpen 处理分支不变。
		return false
	}
	apiErr, ok := classifyAppleAntiBanErrorAt(err, s.currentTime())
	if !ok {
		return false
	}
	if apiErr.RetryAfterSeconds > 0 {
		writeRetryAfterSecondsHeader(c, apiErr.RetryAfterSeconds)
	} else if apiErr.Status == http.StatusTooManyRequests {
		s.writeRetryAfterHeader(c, err)
	}
	if apiErr.Status == http.StatusServiceUnavailable {
		s.logAdminUpstreamError(c, scope, apiErr.Status, apiErr.Code, err)
	}
	if len(apiErr.Details) > 0 {
		writeAdminAPIErrorDetails(c, apiErr.Status, apiErr.Code, apiErr.Message, apiErr.Details)
		return true
	}
	writeAdminAPIError(c, apiErr.Status, apiErr.Code, apiErr.Message)
	return true
}

func (s *Server) writeAppleOperationError(c *gin.Context, scope string, err error) {
	var precond *applenative.FamilyPreconditionError
	if errors.As(err, &precond) && precond != nil {
		msg, details := familyPreconditionDetailsAndMessage(precond)
		if c != nil {
			if targetID := c.GetInt64("family_target_account_id"); targetID > 0 {
				details["target_account_id"] = targetID
			}
			if orgID := c.GetInt64("family_organizer_account_id"); orgID > 0 {
				details["organizer_account_id"] = orgID
			}
		}
		if len(details) > 0 {
			writeAdminAPIErrorDetails(c, http.StatusConflict, "FAMILY_PRECONDITION_FAILED", msg, details)
		} else {
			writeAdminAPIError(c, http.StatusConflict, "FAMILY_PRECONDITION_FAILED", msg)
		}
		return
	}
	var famUp *applenative.FamilyUpstreamError
	var webUp *apple.Error
	var diagnostic *applenative.GSAAuthError
	var protocol *applenative.GSAStatusError
	upstreamStatus := 0
	if errors.As(err, &famUp) && famUp != nil {
		upstreamStatus = famUp.HTTPStatus
	} else if errors.As(err, &webUp) && webUp != nil {
		upstreamStatus = webUp.StatusCode
	} else if errors.As(err, &diagnostic) && diagnostic != nil {
		upstreamStatus = diagnostic.HTTPStatus
	}

	switch {
	case errors.Is(err, applenative.ErrFamilyWriteUnconfirmed):
		s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "FAMILY_WRITE_UNCONFIRMED", err)
		msg := "Apple 尚未确认操作结果，请先刷新家庭状态"
		if famUp != nil && famUp.Operation == "registerInvite" && famUp.HTTPStatus == http.StatusInternalServerError {
			msg = "Apple 拒绝模拟 Messages 邀请回调（registerInvite · HTTP 500），请优先使用「从账号池拉入子号」"
		}
		writeAdminAPIErrorDetails(c, http.StatusBadGateway, "FAMILY_WRITE_UNCONFIRMED", msg, familyUpstreamDetails(famUp))
	case isAppleTermsRequired(err):
		if webUp != nil && webUp.AccountAction != nil && webUp.AccountAction.Reason == "account_repair" {
			writeErrorEnvelopeEx(c, http.StatusConflict, "APPLE_ACCOUNT_ACTION_REQUIRED",
				"Apple 账户需要完成账户修复，处理后可继续连接", errorEnvelopeOptions{ErrorExtra: gin.H{"account_action": webUp.AccountAction}})
			return
		}
		writeAdminAPIError(c, http.StatusConflict, "APPLE_TERMS_REQUIRED", "该账号尚未完成最新 iCloud 服务条款与隐私协议确认，请先点击「激活并同意条款」后再继续")
	case errors.Is(err, applefamily.ErrICloudMailBridgeRequired), errors.Is(err, applenative.ErrNativeSetupBridgeRequired):
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAIL_SETUP_BRIDGE_REQUIRED", "当前步骤需要完成一次 iCloud 初始化认证，请使用已保存凭据或输入 Apple ID 密码继续")
	case errors.As(err, &diagnostic) && diagnostic != nil && s.writeGSAAuthDiagnosticError(c, scope, err, ""):
		return
	case s.writeAppleAntiBanError(c, scope, err):
		return
	case s.writeAppleTransportError(c, scope, err, upstreamStatus):
		return
	case webUp != nil && webUp.StatusCode == http.StatusConflict && webUp.Op == "activate iCloud email":
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAIL_UNAVAILABLE", "该 @icloud.com 邮箱已被抢注或该账号已绑定主邮箱，请先检查可用性后重试")
	case errors.Is(err, applefamily.ErrNativeAuthBusy):
		writeAdminAPIError(c, http.StatusConflict, "NATIVE_AUTH_BUSY", "原生登录正在进行，请稍后再试")
	case errors.Is(err, applefamily.ErrRuntimeNotOwner), errors.Is(err, applefamily.ErrRuntimeDraining):
		writeAdminAPIError(c, http.StatusConflict, "APPLE_RUNTIME_NOT_OWNER", "设备连接正在交接，请稍后重试")
	case errors.Is(err, store.ErrAwaitingHandover):
		writeAdminAPIError(c, http.StatusConflict, "AWAITING_HANDOVER", "正在等待前一个运行实例完成连接交接")
	case errors.Is(err, applefamily.ErrAPSCertificateRecoveryRequired):
		writeAdminAPIError(c, http.StatusConflict, "APPLE_APS_CERT_RECOVERY_REQUIRED", "当前推送证书需要重新签发或导入")
	case errors.Is(err, applefamily.ErrFamilyOperationBusy):
		writeAdminAPIError(c, http.StatusConflict, "FAMILY_OPERATION_BUSY", "家庭操作正在进行，请完成后再试")
	case errors.Is(err, applefamily.ErrEgressOpen):
		s.logAdminUpstreamError(c, scope, http.StatusServiceUnavailable, "EGRESS_CIRCUIT_OPEN", err)
		apiErr, _ := classifyAppleAntiBanErrorAt(err, s.currentTime())
		if apiErr.RetryAfterSeconds > 0 {
			writeRetryAfterSecondsHeader(c, apiErr.RetryAfterSeconds)
		}
		if len(apiErr.Details) > 0 {
			writeAdminAPIErrorDetails(c, http.StatusServiceUnavailable, "EGRESS_CIRCUIT_OPEN", apiErr.Message, apiErr.Details)
		} else {
			writeAdminAPIError(c, http.StatusServiceUnavailable, "EGRESS_CIRCUIT_OPEN", apiErr.Message)
		}
	case errors.Is(err, applefamily.ErrAnisetteNotConfigured):
		s.logAdminUpstreamError(c, scope, http.StatusServiceUnavailable, "ANISETTE_NOT_CONFIGURED", err)
		msg := "未启用 Apple 原生认证服务（device-sidecar）：请先执行 bash scripts/stage-and-build-sidecar.sh --fetch --build，在 .env 配置 ICLOUD_API_DEVICE_SIDECAR_TOKEN 后使用 docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait 启动（升级时也需保留 -f compose.sidecar.yaml）；若暂不部署边车，可切换至「高级兼容接入」完成网页登录"
		if s.familyService != nil && s.familyService.NativeProviderConfigured() {
			msg = "该账号历史绑定的远端 Anisette 认证服务已不可用：请重新发起一次 Apple 原生登录以自动迁移至 device-sidecar，或在 .env 中补回对应的 ICLOUD_API_ANISETTE_SERVERS 配置后重试"
		}
		writeAdminAPIError(c, http.StatusServiceUnavailable, "ANISETTE_NOT_CONFIGURED", msg)
	case errors.Is(err, applefamily.ErrSavedPasswordUnavailable):
		writeAdminAPIError(c, http.StatusConflict, "SAVED_PASSWORD_UNAVAILABLE", "当前主号未保存登录密码，请手动输入一次 Apple ID 密码")
	case errors.Is(err, applefamily.ErrAuthRequired):
		writeAdminAPIError(c, http.StatusConflict, "NATIVE_AUTH_REQUIRED", "请先完成 Apple 原生登录")
	case errors.Is(err, applefamily.ErrAccountUnavailable):
		writeAdminAPIError(c, http.StatusConflict, "NATIVE_ACCOUNT_UNAVAILABLE", "当前主号不支持此操作")
	case errors.Is(err, store.ErrNativeAccountChanged):
		s.logAdminNativeAccountChanged(c, scope)
		writeAdminAPIError(c, http.StatusConflict, "NATIVE_ACCOUNT_CHANGED", "账号原生连接状态在操作期间发生变更，请刷新后重试")
	case errors.Is(err, applenative.ErrSignInRestricted):
		writeAdminAPIError(c, http.StatusUnprocessableEntity, "APPLE_SIGNIN_RESTRICTED", appleSignInRestrictedMessage)
	case errors.Is(err, applenative.ErrAccountLocked):
		writeAdminAPIError(c, http.StatusUnprocessableEntity, "APPLE_ACCOUNT_LOCKED", "该 Apple ID 因安全保护已被 Apple 临时锁定，请先前往 iforgot.apple.com 解锁或重设密码并在账号编辑页更新密码后再试")
	case errors.Is(err, applenative.ErrAccountRepairRequired):
		writeAdminAPIError(c, http.StatusUnprocessableEntity, "APPLE_ACCOUNT_REPAIR_REQUIRED", appleAccountRepairRequiredMessage)
	case errors.Is(err, applenative.ErrInvalidCredentials):
		writeAdminAPIError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Apple ID 密码未通过认证")
	case errors.Is(err, applenative.ErrNativeSessionExpired):
		writeAdminAPIError(c, http.StatusUnauthorized, "NATIVE_SESSION_EXPIRED", "Apple 原生会话已失效，请重新登录")
	case errors.Is(err, applefamily.ErrChallengeExpired):
		writeAdminAPIError(c, http.StatusGone, "APPLE_CHALLENGE_EXPIRED", "验证会话已过期，请重新发起原生登录")
	case errors.Is(err, applefamily.ErrInvitationExpired):
		writeAdminAPIError(c, http.StatusGone, "FAMILY_INVITATION_EXPIRED", "邀请已失效，请重新发起邀请")
	case errors.Is(err, applefamily.ErrFamilyTargetInvalid):
		writeAdminAPIError(c, http.StatusBadRequest, "FAMILY_TARGET_INVALID", "请选择有效的家庭成员账号")
	case errors.Is(err, applenative.ErrFamilyPrecondition):
		writeAdminAPIError(c, http.StatusConflict, "FAMILY_PRECONDITION_FAILED", "当前家庭角色或成员状态不满足操作条件")
	case errors.Is(err, applefamily.ErrPhoneSelection):
		writeAdminAPIError(c, http.StatusConflict, "APPLE_PHONE_SELECTION_REQUIRED", "请先选择有效的受信任手机号")
	case errors.Is(err, applefamily.ErrVerificationMethod):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请选择可用的验证方式")
	case errors.Is(err, applenative.ErrVerificationCode):
		writeAdminAPIError(c, http.StatusUnprocessableEntity, "INVALID_VERIFICATION_CODE", "验证码无效或已过期，请确认后重试")
	case errors.Is(err, applenative.ErrAnisetteEnvMismatch):
		s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "ANISETTE_ENV_MISMATCH", err)
		writeAdminAPIError(c, http.StatusBadGateway, "ANISETTE_ENV_MISMATCH", "Apple 拒绝了当前远端 Anisette v3 服务器的设备初始化请求（错误码 -29003：environment mismatch）。单挂公开 dadoum/anisette-v3-server 无法完成原生登录初始化，请先构建并启用 device-sidecar 虚拟设备边车（bash scripts/stage-and-build-sidecar.sh --fetch --build）")
	case errors.Is(err, applenative.ErrAnisetteFailed), errors.Is(err, applenative.ErrAnisetteUnprovisioned):
		s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "ANISETTE_UNAVAILABLE", err)
		writeAdminAPIError(c, http.StatusBadGateway, "ANISETTE_UNAVAILABLE", "Anisette 服务暂不可用，请稍后重试")
	case errors.Is(err, applenative.ErrDelegateRejected):
		s.logAdminUpstreamError(c, scope, http.StatusConflict, "NATIVE_DELEGATE_REJECTED", err)
		msg, details := nativeDelegateRejectionMessage(err)
		writeAdminAPIErrorDetails(c, http.StatusConflict, "NATIVE_DELEGATE_REJECTED", msg, details)
	case errors.Is(err, applenative.ErrAppTokenMissing):
		s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "APPLE_APP_TOKEN_MISSING", err)
		writeAdminAPIError(c, http.StatusBadGateway, "APPLE_APP_TOKEN_MISSING", "Apple 未返回所需的原生服务令牌")
	case errors.As(err, &protocol) && protocol != nil && protocol.Code != 0:
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED",
			"Apple 原生接口返回协议状态错误", gin.H{"apple_error_code": strconv.FormatInt(protocol.Code, 10)})
	case errors.Is(err, applenative.ErrFamilyUnsupportedAuth) && upstreamStatus == 0,
		famUp != nil && ((upstreamStatus >= 400 && upstreamStatus < 500 && upstreamStatus != http.StatusRequestTimeout && upstreamStatus != http.StatusTooManyRequests) ||
			upstreamStatus == http.StatusOK && (famUp.StatusCode != 0 || errors.Is(err, applenative.ErrFamilyUnsupportedAuth))):
		s.logAdminUpstreamRejection(c, scope, http.StatusUnprocessableEntity, "FAMILY_UPSTREAM_REJECTED", famUp)
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "FAMILY_UPSTREAM_REJECTED",
			formatFamilyUpstreamRejectionMessage(famUp), familyUpstreamDetails(famUp))
	case famUp == nil && s.writeAppleWebOperationError(c, scope, err, webUp):
		return
	case errors.Is(err, store.ErrNotFound):
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "主号不存在")
	default:
		var storeUp *applenative.StoreUpstreamError
		if errors.As(err, &storeUp) && !isUnconfirmedStoreMoneyError(err) && isStoreUpstreamClientRejection(storeUp) {
			s.logAdminUpstreamError(c, scope, http.StatusUnprocessableEntity, applenative.ErrStoreRejected.Error(), err)
			writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, applenative.ErrStoreRejected.Error(),
				"Apple Store 拒绝了本次请求，请检查账号状态或操作日志", storeUpstreamDetails(storeUp))
			return
		}
		if scope != "apple_family" && famUp == nil {
			s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "ICLOUD_MAIL_UPSTREAM_ERROR", err)
			message := "Apple iCloud 邮箱服务暂时返回异常，请稍后重试"
			if strings.HasPrefix(scope, "account_hme_forwarding_") {
				message = "Apple 隐藏邮箱转发服务暂时返回异常，请稍后重试"
			}
			writeAdminAPIError(c, http.StatusBadGateway, "ICLOUD_MAIL_UPSTREAM_ERROR", message)
			return
		}
		s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "FAMILY_UPSTREAM_REJECTED", err)
		msg := formatFamilyUpstreamMessage("Apple 家庭服务暂时异常，请稍后重试", famUp)
		writeAdminAPIErrorDetails(c, http.StatusBadGateway, "FAMILY_UPSTREAM_REJECTED", msg, familyUpstreamDetails(famUp))
	}
}

func (s *Server) adminAPIListFamilyOverview(c *gin.Context) {
	if !s.adminFamilyIdentityContext(c) {
		return
	}
	if _, ok := adminListSort(c, "family/overview"); !ok {
		return
	}
	if s.familyService == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 家庭服务尚未就绪")
		return
	}
	q := strings.TrimSpace(c.Query("q"))
	if len([]rune(q)) > 200 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "搜索内容过长")
		return
	}
	role := c.DefaultQuery("role", "all")
	includeDisabled := c.Query("include_disabled") == "true"
	if raw, present := c.GetQuery("include_disabled"); present && raw != "true" && raw != "false" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "include_disabled 应为 true 或 false")
		return
	}
	if includeDisabled {
		c.Request = c.Request.WithContext(store.WithFamilyOverviewIncludeDisabled(c.Request.Context(), true))
	}
	limit, ok := adminAPIQueryInt(c, "limit", 20, 1, 1000)
	if !ok {
		return
	}
	offset, ok := adminAPIQueryInt(c, "offset", 0, 0, 1000000)
	if !ok {
		return
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if !grants.allows(0, adminPermissionView) {
		// Apply visibility before page offsets and counts. The summary follows
		// the existing unfiltered meaning, restricted to visible accounts.
		readVisible := func(query, filter string, summaryOnly bool) (applefamily.Overview, error) {
			visible := applefamily.Overview{Items: make([]applefamily.OverviewItem, 0), Limit: limit, Offset: offset}
			for sourceOffset := 0; ; {
				page, err := s.familyService.ListFamilyOverview(c.Request.Context(), query, filter, 1000, sourceOffset)
				if err != nil {
					return visible, err
				}
				for _, item := range page.Items {
					allowed, err := s.adminAPICanViewAccount(c, item.AccountID)
					if err != nil {
						return visible, err
					}
					if !allowed {
						continue
					}
					if summaryOnly {
						visible.Summary.TotalICloudAccounts++
						if item.NativeStatus == "authenticated" {
							visible.Summary.NativeAuthenticated++
						}
						if item.Snapshot != nil {
							if item.Snapshot.Member {
								visible.Summary.InFamily++
							}
							if item.Snapshot.Organizer {
								visible.Summary.Organizers++
							}
							if item.Snapshot.StorageEnabled && item.Snapshot.StorageParticipating {
								visible.Summary.SharedStorageActive++
							}
							if item.Snapshot.Stale {
								visible.Summary.StaleCount++
							}
						}
					} else {
						if visible.Total >= offset && len(visible.Items) < limit {
							visible.Items = append(visible.Items, item)
						}
						visible.Total++
					}
				}
				sourceOffset += len(page.Items)
				if len(page.Items) == 0 || sourceOffset >= page.Total {
					return visible, nil
				}
			}
		}
		result, err := readVisible(q, role, false)
		if err == nil {
			var summary applefamily.Overview
			summary, err = readVisible("", "all", true)
			result.Summary = summary.Summary
		}
		if err != nil {
			if strings.Contains(err.Error(), "family role filter") {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "家庭角色筛选无效")
				return
			}
			s.writeAdminAPIInternalError(c, err)
			return
		}
		writeAdminAPIData(c, http.StatusOK, gin.H{"summary": result.Summary, "items": result.Items,
			"pagination": gin.H{"total": result.Total, "limit": limit, "offset": offset, "has_more": offset+len(result.Items) < result.Total}})
		return
	}
	result, err := s.familyService.ListFamilyOverview(c.Request.Context(), q, role, limit, offset)
	if err != nil {
		if strings.Contains(err.Error(), "family role filter") {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "家庭角色筛选无效")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"summary": result.Summary, "items": result.Items,
		"pagination": gin.H{"total": result.Total, "limit": result.Limit, "offset": result.Offset, "has_more": result.Offset+len(result.Items) < result.Total}})
}
