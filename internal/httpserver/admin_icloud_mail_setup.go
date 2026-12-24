package httpserver

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

func isAppleTermsRequired(err error) bool {
	return errors.Is(err, apple.ErrTermsRequired) || errors.Is(err, applefamily.ErrICloudTermsStillPending) ||
		errors.Is(err, applenative.ErrICloudTermsStillPending)
}

func isICloudMailWriteUnconfirmed(err error) bool {
	return errors.Is(err, applenative.ErrICloudMailUnconfirmed) || errors.Is(err, apple.ErrMailActivationUnconfirmed)
}

func parseRefreshQuery(c *gin.Context) bool {
	switch strings.ToLower(strings.TrimSpace(c.Query("refresh"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// classifyAdminUpstreamErrorCategory maps an error to a bounded, credential-free
// diagnostic category token suitable for structured operator logging.
func classifyAdminUpstreamErrorCategory(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, applenative.ErrAnisetteEnvMismatch):
		return "anisette_env_mismatch"
	case errors.Is(err, applefamily.ErrAnisetteNotConfigured), errors.Is(err, applenative.ErrAnisetteFailed), errors.Is(err, applenative.ErrAnisetteUnprovisioned):
		return "anisette_unavailable"
	case errors.Is(err, applenative.ErrNativeSetupBridgeRequired), errors.Is(err, applefamily.ErrICloudMailBridgeRequired):
		return "native_setup_bridge_required"
	case errors.Is(err, applenative.ErrNativeSessionExpired):
		return "native_session_expired"
	case applenative.IsNACRefreshFailedDelegateError(err):
		return "native_delegate_nac_refresh_failed"
	case errors.Is(err, applenative.ErrDelegateRejected):
		return "native_delegate_rejected"
	case errors.Is(err, applenative.ErrFamilyWriteUnconfirmed):
		return "family_write_unconfirmed"
	case errors.Is(err, applefamily.ErrICloudMailCreationPending):
		return "mail_creation_pending"
	case errors.Is(err, hmesync.ErrHMEFirstAliasRequired):
		return "hme_first_alias_required"
	case isICloudMailWriteUnconfirmed(err):
		return "icloud_mail_write_unconfirmed"
	case errors.Is(err, applefamily.ErrEgressOpen):
		return "egress_circuit_open"
	case errors.Is(err, hmesync.ErrICloudMailSetupUnsupported):
		return "icloud_mail_setup_unsupported"
	case errors.Is(err, applenative.ErrAppTokenMissing):
		return "apple_app_token_missing"
	case errors.Is(err, hmesync.ErrHMEConnectionRetryWait):
		return "hme_connection_retry_wait"
	case errors.Is(err, applenative.ErrRateLimited), errors.Is(err, hmesync.ErrRateLimited), errors.Is(err, apple.ErrRateLimited), apple.IsRateLimited(err):
		return "apple_rate_limited"
	case isAppleTermsRequired(err):
		return "apple_terms_required"
	case errors.Is(err, applenative.ErrUpstreamService), errors.Is(err, applenative.ErrFamilyUnsupportedAuth):
		return "apple_native_upstream"
	case errors.Is(err, apple.ErrService), errors.Is(err, hmesync.ErrUpstream), errors.Is(err, apple.ErrInvalidResponse), errors.Is(err, apple.ErrResponseTooLarge):
		return "apple_web_upstream"
	default:
		return "upstream_or_gateway_failure"
	}
}

func adminDiagnosticLabel(raw string, allowed ...string) string {
	for _, label := range allowed {
		if raw == label {
			return label
		}
	}
	return ""
}

func adminAppleServiceCode(raw string) string {
	if n, err := strconv.ParseInt(raw, 10, 32); err == nil && n != 0 {
		return strconv.FormatInt(n, 10)
	}
	return adminDiagnosticLabel(raw, "ACCESS_DENIED", "password_reset_required", "phone_number_requirement",
		"repair", "privacyRepair", "privacyConsent", "crossBorderPrivacyConsent", "adiToAspPrivacyConsent",
		"gcbdCrossBorderPrivacyConsent", "appleCrossBorderPrivacyConsent", "countrySpecificPrivacyConsent")
}

func classifyUpstreamTransportError(err error) string {
	if err == nil {
		return "network_error"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr != nil && netErr.Timeout() {
		return "timeout"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "eof"
	}
	return "network_error"
}

// logAdminUpstreamError records gateway failures and native delegate rejections.
// Raw err.Error() and free-form upstream StatusMessage are strictly excluded
// so reflected credentials, cookies, or tokens can never enter logs.
func (s *Server) logAdminUpstreamError(c *gin.Context, scope string, status int, code string, err error) {
	var webUp *apple.Error
	hasWebUp := errors.As(err, &webUp) && webUp != nil
	misdirected := hasWebUp && webUp.StatusCode == http.StatusMisdirectedRequest
	delegateRejected := status == http.StatusConflict && code == "NATIVE_DELEGATE_REJECTED"
	upstreamRejected := status == http.StatusUnprocessableEntity && code == hmesync.CodeUpstreamError
	if s == nil || s.logger == nil || (status < http.StatusInternalServerError && !delegateRejected && !upstreamRejected && !misdirected) {
		return
	}
	attrs := []any{
		"scope", scope,
		"status", status,
		"code", code,
		"error_category", classifyAdminUpstreamErrorCategory(err),
		"request_id", requestID(c),
	}
	if delegateRejected {
		if diagnostic := applenative.DelegateDiagnosticCode(err); diagnostic != "" {
			attrs = append(attrs, "diagnostic_code", diagnostic)
		}
		if reason := applenative.DelegateUpstreamReason(err); reason != "" {
			attrs = append(attrs, "upstream_reason", reason)
		}
		hasNAC, reason, source := applenative.DelegateNACDiagnostics(err)
		if hasNAC != nil {
			attrs = append(attrs, "has_nac", *hasNAC)
		}
		if reason != "" {
			attrs = append(attrs, "nac_reason", reason)
		}
		if source != "" {
			attrs = append(attrs, "nac_source", source)
		}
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
	var famUp *applenative.FamilyUpstreamError
	if errors.As(err, &famUp) && famUp != nil {
		attrs = append(attrs,
			"upstream_operation", familyDiagnosticOperation(famUp.Operation),
			"upstream_http_status", famUp.HTTPStatus,
			"apple_status_code", famUp.StatusCode,
		)
		if famUp.HTTPStatus == 0 {
			attrs = append(attrs, "upstream_transport_error", classifyUpstreamTransportError(err))
		}
	}
	var storeUp *applenative.StoreUpstreamError
	if errors.As(err, &storeUp) && storeUp != nil {
		attrs = append(attrs,
			"upstream_http_status", storeUp.HTTPStatus,
		)
	}
	if hasWebUp {
		attrs = append(attrs,
			"upstream_operation", adminDiagnosticLabel(webUp.Op, "accept iCloud terms", "get iCloud terms",
				"decode iCloud terms", "decode iCloud terms version", "decode iCloud terms acceptance",
				"activate iCloud email", "check iCloud email availability", "get iCloud email suggestions",
				"decode activated iCloud email", "decode iCloud email availability", "decode iCloud email suggestions",
				"decode Apple account",
				"confirm activated iCloud email", "exchange Apple session token", "validate Apple session",
				"native Hide My Email", "list Hide My Email aliases", "update Hide My Email forwarding target",
				"sign in", "initialize sign in", "federate Apple ID", "initialize SRP", "decode SRP challenge",
				"decode SRP salt", "decode SRP public value", "complete SRP sign in", "trust Apple session",
				"read two-factor options", "request two-factor code", "verify two-factor code"),
			"upstream_http_status", webUp.StatusCode,
			"upstream_service_code", adminAppleServiceCode(webUp.ServiceCode),
		)
	}
	if misdirected {
		s.logger.Error("Apple 上游或网关操作异常", attrs...)
		return
	}
	s.logger.Warn("Apple 上游或网关操作异常", attrs...)
}

func (s *Server) adminAPIGetICloudMailSetup(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	state, err := s.familyService.GetICloudMailSetup(c.Request.Context(), id, parseRefreshQuery(c))
	if err != nil {
		s.writeICloudMailSetupError(c, id, "icloud_mail_setup_get", err)
		return
	}
	if state.SavedCredentialsReady {
		grants, grantErr := s.adminAPIGrantSnapshot(c)
		if grantErr != nil || !grants.allows(id, adminPermissionManageAccount) || !grants.allows(id, adminPermissionApproveSignin) {
			state.SavedCredentialsReady = false
		}
	}
	writeAdminAPIData(c, http.StatusOK, state)
}

func (s *Server) adminAPIActivateICloudMailSetup(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		Password            string `json:"password"`
		UseSavedCredentials *bool  `json:"use_saved_credentials"`
		UseLocalDeviceCode  *bool  `json:"use_local_device_code"`
		Locale              string `json:"locale"`
	}
	if c.Request.ContentLength != 0 {
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
	}
	if len(input.Password) > 1024 {
		input.Password = ""
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "密码长度超出限制")
		return
	}
	useSaved := true
	if input.UseSavedCredentials != nil {
		useSaved = *input.UseSavedCredentials
	}
	if len(input.Password) > 0 {
		useSaved = false
	}
	if useSaved {
		grants, grantErr := s.adminAPIGrantSnapshot(c)
		if grantErr != nil {
			input.Password = ""
			s.writeAdminAPIInternalError(c, grantErr)
			return
		}
		if !grants.allows(id, adminPermissionManageAccount) || !grants.allows(id, adminPermissionApproveSignin) {
			if input.UseSavedCredentials != nil && *input.UseSavedCredentials {
				input.Password = ""
				_ = s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin)
				return
			}
			useSaved = false
		}
	}
	useLocal := false
	if input.UseLocalDeviceCode != nil {
		useLocal = *input.UseLocalDeviceCode
		if useLocal && !s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin) {
			input.Password = ""
			return
		}
	} else {
		grants, grantErr := s.adminAPIGrantSnapshot(c)
		if grantErr == nil && grants.allows(id, adminPermissionApproveSignin) {
			useLocal, _ = s.familyService.LocalDeviceCodeEligible(c.Request.Context(), id)
		}
	}

	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	admin := mustSession(c)

	state, err := s.familyService.ActivateICloudMailSetup(c.Request.Context(), id, admin.AdminID, applefamily.ICloudMailActivateInput{
		Password:            password,
		UseSavedCredentials: useSaved,
		UseLocalDeviceCode:  useLocal,
		Locale:              strings.TrimSpace(input.Locale),
	})
	if err != nil {
		s.writeICloudMailSetupError(c, id, "icloud_mail_setup_activate", err)
		return
	}
	outcome := "success"
	httpStatus := http.StatusOK
	if state.Status == "two_factor_required" {
		outcome = "challenge"
		httpStatus = http.StatusAccepted
	}
	s.audit(c, &admin.AdminID, admin.Username, "icloud_mail_setup_activate", "account", strconv.FormatInt(id, 10), outcome, state.Status)
	writeAdminAPIData(c, httpStatus, state)
}

func (s *Server) adminAPIVerifyICloudMailActivation(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string `json:"challenge_id"`
		Action      string `json:"action"`
		Code        string `json:"code"`
		Method      string `json:"method"`
		PhoneID     int64  `json:"phone_id"`
		Locale      string `json:"locale"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	action := strings.TrimSpace(input.Action)
	code := strings.TrimSpace(input.Code)
	input.Code = ""
	defer func() { code = "" }()

	if !strings.EqualFold(action, "request_code") && code == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请输入 6 位双重认证验证码")
		return
	}
	admin := mustSession(c)
	state, err := s.familyService.VerifyICloudMailActivation(c.Request.Context(), id, admin.AdminID, applefamily.ICloudMailVerifyInput{
		ChallengeID: strings.TrimSpace(input.ChallengeID),
		Action:      action,
		Code:        code,
		Method:      strings.TrimSpace(input.Method),
		PhoneID:     input.PhoneID,
		Locale:      strings.TrimSpace(input.Locale),
	})
	if err != nil {
		s.writeICloudMailSetupError(c, id, "icloud_mail_setup_verify", err)
		return
	}
	outcome := "success"
	httpStatus := http.StatusOK
	if state.Status == "two_factor_required" {
		outcome = "challenge"
		httpStatus = http.StatusAccepted
	}
	s.audit(c, &admin.AdminID, admin.Username, "icloud_mail_setup_verify", "account", strconv.FormatInt(id, 10), outcome, state.Status)
	writeAdminAPIData(c, httpStatus, state)
}

func (s *Server) adminAPICheckICloudMailAvailability(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		Email string `json:"email"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.CheckICloudMailAvailability(c.Request.Context(), id, input.Email)
	if err != nil {
		s.writeICloudMailSetupError(c, id, "icloud_mail_check_availability", err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminAPICreateICloudMailAddress(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		Email             string `json:"email"`
		PatternID         string `json:"pattern_id"`
		SetAsHMEForwardTo *bool  `json:"set_as_hme_forward_to"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if strings.TrimSpace(input.Email) == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请输入或选择要创建的 @icloud.com 邮箱地址")
		return
	}
	setAsHME := input.SetAsHMEForwardTo != nil && *input.SetAsHMEForwardTo
	state, err := s.familyService.CreateICloudMailAddress(c.Request.Context(), id, applefamily.ICloudMailCreateInput{
		Email:             input.Email,
		PatternID:         input.PatternID,
		SetAsHMEForwardTo: setAsHME,
	})
	if err != nil {
		s.writeICloudMailSetupError(c, id, "icloud_mail_create", err)
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "icloud_mail_create", "account", strconv.FormatInt(id, 10), "success", state.CreatedEmail)
	writeAdminAPIData(c, http.StatusOK, state)
}

func (s *Server) adminAPIGetAccountHMEForwarding(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	state, err := s.familyService.GetAccountHMEForwarding(c.Request.Context(), id, parseRefreshQuery(c))
	if err != nil {
		s.writeICloudMailSetupError(c, id, "account_hme_forwarding_get", err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, state)
}

func (s *Server) adminAPIUpdateAccountHMEForwarding(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		TargetEmail string `json:"target_email"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if strings.TrimSpace(input.TargetEmail) == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请选择要切换的目标转发邮箱")
		return
	}
	state, err := s.familyService.UpdateAccountHMEForwarding(c.Request.Context(), id, input.TargetEmail)
	if err != nil {
		s.writeICloudMailSetupError(c, id, "account_hme_forwarding_update", err)
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "account_hme_forwarding_update", "account", strconv.FormatInt(id, 10), "success", state.SelectedForwardTo)
	writeAdminAPIData(c, http.StatusOK, state)
}

func (s *Server) writeAppleTransportError(c *gin.Context, scope string, err error, upstreamStatus int) bool {
	if s.writeAppleAntiBanError(c, scope, err) {
		return true
	}
	switch {
	case errors.Is(err, hmesync.ErrHMEConnectionRetryWait):
		delay := hmesync.ConnectionRetryAfter(err, s.now())
		message := "Apple 通道自动重登冷却中，请稍后重试"
		if delay > 0 {
			seconds := int64((delay + time.Second - 1) / time.Second)
			c.Header("Retry-After", strconv.FormatInt(seconds, 10))
			message = "Apple 通道自动重登冷却中，请约 " + strconv.FormatInt(seconds, 10) + " 秒后重试"
		}
		writeAdminAPIError(c, http.StatusTooManyRequests, hmesync.CodeConnectionRetryWait, message)
	case errors.Is(err, applenative.ErrCodeCooldown), errors.Is(err, applenative.ErrRateLimited),
		errors.Is(err, hmesync.ErrRateLimited), errors.Is(err, apple.ErrRateLimited), apple.IsRateLimited(err),
		upstreamStatus == http.StatusTooManyRequests:
		delay := apple.RetryDelay(err)
		var retry *applenative.RetryError
		if errors.As(err, &retry) && retry != nil {
			delay = max(delay, retry.After)
		}
		if delay > 0 {
			c.Header("Retry-After", strconv.FormatInt(int64((delay-1)/time.Second+1), 10))
		}
		if errors.Is(err, applenative.ErrCodeCooldown) {
			writeAdminAPIError(c, http.StatusTooManyRequests, "APPLE_CODE_COOLDOWN", "验证码请求处于冷却期，请稍后再试")
		} else {
			writeAdminAPIError(c, http.StatusTooManyRequests, "APPLE_RATE_LIMITED", "Apple 当前请求较多，请稍后重试")
		}
	case errors.Is(err, context.DeadlineExceeded), upstreamStatus == http.StatusGatewayTimeout, upstreamStatus == http.StatusRequestTimeout:
		s.logAdminUpstreamError(c, scope, http.StatusGatewayTimeout, hmesync.CodeUpstreamError, err)
		writeAdminAPIError(c, http.StatusGatewayTimeout, hmesync.CodeUpstreamError, "Apple 服务响应超时，请稍后再试")
	case errors.Is(err, context.Canceled):
		writeAdminAPIError(c, 499, "CLIENT_CLOSED_REQUEST", "客户端已断开连接")
	case upstreamStatus == http.StatusServiceUnavailable:
		s.logAdminUpstreamError(c, scope, http.StatusServiceUnavailable, hmesync.CodeUpstreamError, err)
		writeAdminAPIError(c, http.StatusServiceUnavailable, hmesync.CodeUpstreamError, "Apple 服务暂不可用，请稍后再试")
	default:
		return false
	}
	return true
}

func (s *Server) writeICloudMailSetupError(c *gin.Context, _ int64, scope string, err error) {
	switch {
	case errors.Is(err, applefamily.ErrICloudMailCreationPending):
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAIL_UNCONFIRMED", "上次创建邮箱的结果尚未确认，请刷新邮箱状态后再操作")
		return
	case errors.Is(err, hmesync.ErrHMEFirstAliasRequired):
		writeAdminAPIError(c, http.StatusConflict, "HME_FIRST_ALIAS_REQUIRED", "转发目标已保存，创建首个隐藏邮箱后将自动尝试切换")
		return
	case errors.Is(err, applefamily.ErrICloudMailInvalidFormat):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请输入符合规范的 @icloud.com 邮箱前缀（3–20 位字母、数字、句点或下划线，以字母开头并以字母或数字结尾）")
		return
	case errors.Is(err, applefamily.ErrICloudMailAlreadyCreated):
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAIL_ALREADY_CREATED", "该账号已创建过 @icloud.com 邮箱，无需重复创建")
		return
	case errors.Is(err, applefamily.ErrICloudMailUnavailable):
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAIL_UNAVAILABLE", "该 @icloud.com 邮箱已被占用或暂不可用，请更换其他前缀后重试")
		return
	case isICloudMailWriteUnconfirmed(err):
		if errors.Is(err, hmesync.ErrHMEConnectionRetryWait) {
			if delay := hmesync.ConnectionRetryAfter(err, s.now()); delay > 0 {
				c.Header("Retry-After", strconv.FormatInt(int64((delay+time.Second-1)/time.Second), 10))
			}
			writeAdminAPIError(c, http.StatusTooManyRequests, hmesync.CodeConnectionRetryWait, "Apple 通道自动重登冷却中，尚未确认 @icloud.com 邮箱激活结果；请稍后先刷新状态确认是否已生效，避免重复提交")
			return
		}
		var upstream *apple.Error
		upstream429 := errors.As(err, &upstream) && upstream != nil && upstream.StatusCode == http.StatusTooManyRequests
		if errors.Is(err, applenative.ErrCodeCooldown) || errors.Is(err, applenative.ErrRateLimited) ||
			errors.Is(err, hmesync.ErrRateLimited) || errors.Is(err, apple.ErrRateLimited) || apple.IsRateLimited(err) || upstream429 {
			delay := apple.RetryDelay(err)
			var retry *applenative.RetryError
			if errors.As(err, &retry) && retry != nil {
				delay = max(delay, retry.After)
			}
			if delay > 0 {
				c.Header("Retry-After", strconv.FormatInt(int64((delay-1)/time.Second+1), 10))
			}
			code := "APPLE_RATE_LIMITED"
			if errors.Is(err, applenative.ErrCodeCooldown) {
				code = "APPLE_CODE_COOLDOWN"
			}
			writeAdminAPIError(c, http.StatusTooManyRequests, code, "Apple 当前请求较多，尚未确认 @icloud.com 邮箱激活结果；请稍后先刷新状态确认是否已生效，避免重复提交")
			return
		}
		s.logAdminUpstreamError(c, scope, http.StatusBadGateway, "ICLOUD_MAIL_WRITE_UNCONFIRMED", err)
		writeAdminAPIError(c, http.StatusBadGateway, "ICLOUD_MAIL_WRITE_UNCONFIRMED", "Apple 尚未确认 @icloud.com 邮箱激活结果，请先刷新状态确认是否已生效，避免重复提交")
		return
	case errors.Is(err, hmesync.ErrICloudMailSetupUnsupported):
		s.logAdminUpstreamError(c, scope, http.StatusServiceUnavailable, "ICLOUD_MAIL_SETUP_UNSUPPORTED", err)
		writeAdminAPIError(c, http.StatusServiceUnavailable, "ICLOUD_MAIL_SETUP_UNSUPPORTED", "当前服务未启用 iCloud 邮箱设置")
		return
	case errors.Is(err, applefamily.ErrHMEForwardingUnavailable):
		writeAdminAPIError(c, http.StatusConflict, "HME_FORWARDING_UNAVAILABLE", "当前账号尚未启用 iCloud+ 或家庭组共享存储，启用后即可切换隐藏邮箱转发目标")
		return
	case errors.Is(err, applefamily.ErrForwardTarget), errors.Is(err, store.ErrForwardRouteState):
		writeAdminAPIError(c, http.StatusConflict, "FORWARD_TARGET_NOT_READY", "仅允许切换为该账号自身的原注册邮箱或已激活的 @icloud.com 邮箱，且该地址需出现在 Apple 已验证候选列表中")
		return
	case errors.Is(err, hmesync.ErrSavedCredentialsRequired), errors.Is(err, applefamily.ErrSavedPasswordUnavailable):
		writeAdminAPIError(c, http.StatusConflict, "SAVED_PASSWORD_UNAVAILABLE", "当前账号未保存登录密码，请输入一次 Apple ID 密码以完成 iCloud 激活")
		return
	}

	s.writeAppleOperationError(c, scope, err)
}

func (s *Server) writeAppleWebOperationError(c *gin.Context, scope string, err error, upstream *apple.Error) bool {
	switch {
	case hmesync.Code(err) != "":
		// 已分类的同步错误保留外层语义。
	case errors.Is(err, apple.ErrInvalidSession):
		err = hmesync.ErrSessionExpired
	case errors.Is(err, apple.ErrTwoFactorCode):
		err = hmesync.ErrVerificationInvalid
	case errors.Is(err, apple.ErrAuthentication):
		err = hmesync.ErrCredentialsInvalid
	case errors.Is(err, apple.ErrHMEUnavailable), errors.Is(err, hmesync.ErrHMEUnavailable):
		writeAdminAPIError(c, http.StatusConflict, hmesync.CodeHMEUnavailable, "该账号当前未启用隐藏邮箱服务，请检查 iCloud+ 订阅或家庭共享状态")
		return true
	}
	apiErr := classifyAdminAPIAppleError(err)
	if apiErr.Status == http.StatusInternalServerError {
		if upstream == nil && !errors.Is(err, apple.ErrService) && !errors.Is(err, apple.ErrInvalidResponse) && !errors.Is(err, apple.ErrResponseTooLarge) {
			return false
		}
		apiErr = classifyAdminAPIAppleError(hmesync.ErrUpstream)
	}
	if upstream != nil && apiErr.Code == hmesync.CodeUpstreamError {
		serviceCode := adminAppleServiceCode(upstream.ServiceCode)
		if upstream.StatusCode >= 400 && upstream.StatusCode < 500 ||
			upstream.StatusCode == http.StatusOK && upstream.Kind == apple.ErrService && serviceCode != "" {
			details := gin.H{"upstream_status": upstream.StatusCode}
			if serviceCode != "" {
				details["apple_error_code"] = serviceCode
			}
			s.logAdminUpstreamError(c, scope, http.StatusUnprocessableEntity, hmesync.CodeUpstreamError, err)
			writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, hmesync.CodeUpstreamError,
				"Apple 未接受此次操作，请检查账号状态", details)
			return true
		}
	}
	s.logAdminUpstreamError(c, scope, apiErr.Status, apiErr.Code, err)
	if d := apiErr.AccountActionDiagnostics; d != nil && (d.Reason == "terms_update" || d.Reason == "account_repair") {
		writeErrorEnvelopeEx(c, apiErr.Status, apiErr.Code, apiErr.Message, errorEnvelopeOptions{ErrorExtra: gin.H{"account_action": d}})
	} else {
		writeAdminAPIError(c, apiErr.Status, apiErr.Code, apiErr.Message)
	}
	return true
}
