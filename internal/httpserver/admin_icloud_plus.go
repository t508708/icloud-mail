package httpserver

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/store"
)

func (s *Server) registerAdminICloudPlus(group *gin.RouterGroup) {
	group.GET("/overview", s.adminICloudPlusOverview)
	group.POST("/store-session", s.adminStartStoreSession)
	group.POST("/store-session/code", s.adminRequestStoreCode)
	group.POST("/store-session/verify", s.adminVerifyStoreSession)
	group.DELETE("/store-session", s.adminDeleteStoreSession)
	group.POST("/subscribe", s.adminSubscribePlus)
	group.POST("/cancel-auto-renew", s.adminCancelPlusRenewal)
	group.POST("/resume-auto-renew", s.adminResumePlusRenewal)
	group.POST("/purchases/:key/resolve", s.adminResolvePlusPurchase)
	group.POST("/gift-card/prepare", s.adminPrepareGiftCardRedeem)
	group.POST("/gift-card/redeem", s.adminRedeemGiftCard)
}

func (s *Server) adminRequestStoreCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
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
	challenge, err := s.familyService.RequestStoreCode(c.Request.Context(), id, mustSession(c).AdminID, input.ChallengeID, input.Method, input.PhoneID)
	if err != nil {
		s.writeAdminICloudPlusError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusAccepted, challenge)
}

func (s *Server) adminResolvePlusPurchase(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input applefamily.ResolvePurchaseInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	admin := mustSession(c)
	result, err := s.familyService.ResolvePlusPurchase(c.Request.Context(), id, admin.AdminID, c.Param("key"), input)
	if err != nil {
		s.auditICloudPlus(c, id, "apple_plus_resolve", "failed")
		s.writeAdminICloudPlusError(c, err)
		return
	}
	s.audit(c, &admin.AdminID, admin.Username, "apple_plus_resolve", "account", strconv.FormatInt(id, 10), result.State,
		"purchase="+result.Key+"; resolution_note="+result.ResolutionNote)
	s.invalidateNativeHMEAvailability()
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminICloudPlusOverview(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	refresh, present := c.GetQuery("refresh")
	if present && refresh != "true" && refresh != "false" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "refresh 应为 true 或 false")
		return
	}
	result, err := s.familyService.LoadPlusOverview(c.Request.Context(), id, mustSession(c).AdminID, refresh == "true")
	if err != nil {
		s.writeAdminICloudPlusError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminStartStoreSession(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		Password            string `json:"password"`
		UseSavedCredentials bool   `json:"use_saved_credentials"`
		UseLocalDeviceCode  bool   `json:"use_local_device_code"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if !s.adminAPIRequireStoreLoginOptions(c, id, input.UseLocalDeviceCode) {
		return
	}
	c.Header("Cache-Control", "no-store")
	if len(input.Password) == 0 && !input.UseSavedCredentials || len(input.Password) > 1024 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请填写 Apple ID 密码")
		return
	}
	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	session, challenge, err := s.familyService.StartStoreSessionWithOptions(c.Request.Context(), id, mustSession(c).AdminID, password, applefamily.StoreLoginOptions{UseSavedCredentials: input.UseSavedCredentials, UseLocalDeviceCode: input.UseLocalDeviceCode})
	if challenge != nil && err == nil {
		s.auditStoreAuthentication(c, id, "apple_store_login", challenge.Status, challenge.AuthAttempts)
		c.Header("X-Apple-Auth-Attempts", strconv.Itoa(challenge.AuthAttempts))
		writeAdminAPIData(c, http.StatusAccepted, challenge)
		return
	}
	s.writeStoreSessionResult(c, id, "apple_store_login", session, err)
}

func (s *Server) adminVerifyStoreSession(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string  `json:"challenge_id"`
		Code        string  `json:"code"`
		Method      *string `json:"method"`
		PhoneID     *int    `json:"phone_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	code := []byte(input.Code)
	input.Code = ""
	defer clear(code)
	session, err := s.familyService.VerifyStoreSessionWithMethod(c.Request.Context(), id, mustSession(c).AdminID, input.ChallengeID, code, input.Method, input.PhoneID)
	s.writeStoreSessionResult(c, id, "apple_store_verify", session, err)
}

func (s *Server) writeStoreSessionResult(c *gin.Context, id int64, action string, session applefamily.StoreSession, err error) {
	c.Header("X-Apple-Auth-Attempts", strconv.Itoa(session.AuthAttempts))
	if err != nil {
		if s.logger != nil {
			var upstream *applenative.StoreUpstreamError
			if errors.As(err, &upstream) {
				s.logger.Warn("Apple Store 认证失败",
					"account_id", id,
					"action", action,
					"attempts", session.AuthAttempts,
					"stage", upstream.Stage,
					"upstream_status", upstream.HTTPStatus,
					"originating_system", upstream.OriginatingSystem,
					"transport", upstream.Transport,
					"route_summary", upstream.RouteSummary,
					"failure_type", upstream.FailureType,
					"message_kind", upstream.MessageKind,
					"diagnostic", formatStoreDiagnostic(upstream),
					"error", err.Error(),
					"request_id", requestID(c),
				)
			} else {
				s.logger.Warn("Apple Store 认证失败",
					"account_id", id,
					"action", action,
					"attempts", session.AuthAttempts,
					"error", err.Error(),
					"request_id", requestID(c),
				)
			}
		}
		s.auditStoreAuthentication(c, id, action, "failed", session.AuthAttempts)
		s.writeAdminICloudPlusError(c, err)
		return
	}
	s.auditStoreAuthentication(c, id, action, session.Status, session.AuthAttempts)
	writeAdminAPIData(c, http.StatusOK, session)
}

func (s *Server) auditStoreAuthentication(c *gin.Context, id int64, action, outcome string, attempts int) {
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(id, 10), outcome,
		"auth_attempts="+strconv.Itoa(attempts))
}

func (s *Server) adminDeleteStoreSession(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	if err := s.familyService.LogoutStoreSession(c.Request.Context(), id); err != nil {
		s.writeAdminICloudPlusError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "apple_store_logout", "success")
	c.Status(http.StatusNoContent)
}

func (s *Server) adminSubscribePlus(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input applefamily.SubscribeInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.SubscribePlus(c.Request.Context(), id, mustSession(c).AdminID, input)
	s.writeICloudPlusPurchase(c, id, "apple_plus_subscribe", result, err)
}

func (s *Server) adminCancelPlusRenewal(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input applefamily.CancelRenewInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.CancelPlusAutoRenew(c.Request.Context(), id, mustSession(c).AdminID, input)
	s.writeICloudPlusPurchase(c, id, "apple_plus_cancel_renewal", result, err)
}

func (s *Server) adminResumePlusRenewal(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input applefamily.ResumeRenewInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.ResumePlusAutoRenew(c.Request.Context(), id, mustSession(c).AdminID, input)
	s.writeICloudPlusPurchase(c, id, "apple_plus_resume_renewal", result, err)
}

func (s *Server) adminPrepareGiftCardRedeem(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input applefamily.GiftCardPrepareInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	admin := mustSession(c)
	result, err := s.familyService.PrepareGiftCardRedeem(c.Request.Context(), id, admin.AdminID, input)
	input.Code = ""
	if err != nil {
		s.auditICloudPlus(c, id, "apple_gift_card_prepare", "failed")
		s.writeAdminICloudPlusError(c, err)
		return
	}
	s.audit(c, &admin.AdminID, admin.Username, "apple_gift_card_prepare", "account", strconv.FormatInt(id, 10), result.State,
		"code_hint="+result.CodeHint)
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminRedeemGiftCard(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input applefamily.GiftCardRedeemInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	admin := mustSession(c)
	result, err := s.familyService.RedeemGiftCard(c.Request.Context(), id, admin.AdminID, input)
	input.Code = ""
	if err != nil {
		s.auditICloudPlus(c, id, "apple_gift_card_redeem", "failed")
		s.writeAdminICloudPlusError(c, err)
		return
	}
	s.audit(c, &admin.AdminID, admin.Username, "apple_gift_card_redeem", "account", strconv.FormatInt(id, 10), result.State,
		"code_hint="+result.CodeHint)
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) writeICloudPlusPurchase(c *gin.Context, id int64, action string, result applefamily.PurchaseOutcome, err error) {
	if err != nil {
		s.auditICloudPlus(c, id, action, "failed")
		if errors.Is(err, applefamily.ErrAlreadySubscribed) {
			details := gin.H{"storage_bytes": result.ExistingPaidBytes}
			if sub := result.Subscription; sub != nil && sub.Present {
				details["is_bundle"] = sub.IsBundle
				if sub.AutoRenewKnown {
					details["auto_renew_enabled"] = sub.AutoRenewEnabled
				}
			}
			writeAdminAPIErrorDetails(c, http.StatusConflict, applefamily.ErrAlreadySubscribed.Error(), "当前付费权益仍有效，请勿重复购买", details)
			return
		}
		s.writeAdminICloudPlusError(c, err)
		return
	}
	s.invalidateNativeHMEAvailability()
	s.auditICloudPlus(c, id, action, result.State)
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) auditICloudPlus(c *gin.Context, id int64, action, outcome string) {
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(id, 10), outcome, "")
}

func (s *Server) writeAdminICloudPlusError(c *gin.Context, err error) {
	if _, diag := nativeAuthErrorDetails(err); diag != nil {
		if s.writeGSAAuthDiagnosticError(c, "apple_icloud_plus", err, "") {
			return
		}
	}
	var terms *applenative.PurchaseTermsError
	if errors.As(err, &terms) {
		writeAdminAPIErrorDetails(c, http.StatusConflict, applenative.ErrPurchaseTerms.Error(), "请阅读并确认最新 Store 条款后继续", gin.H{"terms_version": terms.Version})
		return
	}
	if rule, target, ok := matchAppleSentinelRule(err, icloudPlusSentinelRules); ok {
		status := rule.status
		message := rule.message
		code := target.Error()
		var retry *applenative.RetryError
		if errors.As(err, &retry) && retry.After > 0 {
			writeRetryAfterSecondsHeader(c, retryAfterSecondsFromDuration(retry.After))
		}
		var upstream *applenative.StoreUpstreamError
		if errors.As(err, &upstream) {
			if status == http.StatusBadGateway && !isUnconfirmedStoreMoneyError(err) && isStoreUpstreamClientRejection(upstream) {
				status = http.StatusUnprocessableEntity
				if target == applenative.ErrStoreRejected && upstream.HTTPStatus == http.StatusOK {
					if strings.EqualFold(strings.TrimSpace(upstream.OriginatingSystem), "MZFinance") &&
						strings.TrimSpace(upstream.FailureType) == "5005" {
						message = "Apple Store 拒绝本次登录（MZFinance 5005）：该 Apple ID 尚未在苹果真机 App Store 完成首次登录与条款/账单检查，或触发了商店侧安全限制；协议层无法绕过此账号检查，请先在真机 App Store 登录并免费获取任意 App 完成检查后再重试，或更换已激活过 App Store 的账号"
					} else {
						message = "Apple Store 未接受本次请求，尚未确认具体原因；请查看请求编号和诊断信息，暂停重试并检查账号代理出口"
					}
				} else if upstream.HTTPStatus >= http.StatusBadRequest && upstream.HTTPStatus < http.StatusInternalServerError {
					message = "Apple Store 拒绝了本次请求（HTTP " + strconv.Itoa(upstream.HTTPStatus) + "），请检查账号地区、付款状态或操作日志后重试"
				}
			} else if target == applenative.ErrStoreRejected && upstream.HTTPStatus == http.StatusNoContent {
				if upstream.Stage == "auth_code" {
					message = "Apple Store 二阶段验证通道返回空响应（HTTP 204，非验证码错误），系统未重放验证码；请检查账号代理出口或切换短信验证后重试"
				} else {
					message = "Apple Store 边缘通道返回空响应（HTTP 204），请检查账号代理出口或稍后重试"
				}
			}
			s.logAdminUpstreamError(c, "apple_icloud_plus", status, code, err)
			writeAdminAPIErrorDetails(c, status, code, message, storeUpstreamDetails(upstream))
			return
		}
		s.logAdminUpstreamError(c, "apple_icloud_plus", status, code, err)
		writeAdminAPIError(c, status, code, message)
		return
	}
	var storeUpstream *applenative.StoreUpstreamError
	if errors.As(err, &storeUpstream) {
		if !isUnconfirmedStoreMoneyError(err) && isStoreUpstreamClientRejection(storeUpstream) {
			msg := "Apple Store 拒绝了本次请求，请检查账号状态或操作日志后重试"
			if storeUpstream.HTTPStatus >= http.StatusBadRequest && storeUpstream.HTTPStatus < http.StatusInternalServerError {
				msg = "Apple Store 拒绝了本次请求（HTTP " + strconv.Itoa(storeUpstream.HTTPStatus) + "），请检查账号状态或操作日志后重试"
			}
			s.logAdminUpstreamError(c, "apple_icloud_plus", http.StatusUnprocessableEntity, applenative.ErrStoreRejected.Error(), err)
			writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, applenative.ErrStoreRejected.Error(), msg, storeUpstreamDetails(storeUpstream))
			return
		}
		s.logAdminUpstreamError(c, "apple_icloud_plus", http.StatusBadGateway, applenative.ErrUpstreamService.Error(), err)
		writeAdminAPIErrorDetails(c, http.StatusBadGateway, applenative.ErrUpstreamService.Error(), "Apple Store 连接暂未完成，请稍后重试", storeUpstreamDetails(storeUpstream))
		return
	}
	if errors.Is(err, store.ErrNativeAccountChanged) {
		err = applefamily.ErrAccountUnavailable
	}
	s.adminFamilyRefreshError(c, err)
}

func isUnconfirmedStoreMoneyError(err error) bool {
	return errors.Is(err, applenative.ErrPurchaseUnconfirmed) || errors.Is(err, applenative.ErrStoreRedeemUnconfirmed)
}

func isStoreUpstreamClientRejection(upstream *applenative.StoreUpstreamError) bool {
	if upstream == nil {
		return false
	}
	if upstream.HTTPStatus >= http.StatusBadRequest && upstream.HTTPStatus < http.StatusInternalServerError &&
		upstream.HTTPStatus != http.StatusRequestTimeout && upstream.HTTPStatus != http.StatusTooManyRequests {
		return true
	}
	return upstream.HTTPStatus == http.StatusOK && (upstream.FailureType != "" || upstream.MessageKind != "")
}

func storeUpstreamDetails(upstream *applenative.StoreUpstreamError) gin.H {
	details := gin.H{"stage": upstream.Stage, "upstream_status": upstream.HTTPStatus, "originating_system": upstream.OriginatingSystem, "transport": upstream.Transport}
	if upstream.RouteSummary != "" {
		details["route_summary"] = upstream.RouteSummary
	}
	if upstream.FailureType != "" {
		details["failure_type"] = upstream.FailureType
	}
	if upstream.MessageKind != "" {
		details["message_kind"] = upstream.MessageKind
	}
	if diagCode := storeUpstreamDiagnosticCode(upstream); diagCode != "" {
		details["diagnostic_code"] = diagCode
	}
	if summary := formatStoreDiagnostic(upstream); summary != "" {
		details["summary"] = summary
	}
	return details
}

func storeUpstreamDiagnosticCode(upstream *applenative.StoreUpstreamError) string {
	if upstream == nil {
		return ""
	}
	if upstream.FailureType != "" {
		return "STORE_FAILURE_" + strings.ToUpper(upstream.FailureType)
	}
	if upstream.HTTPStatus == http.StatusNoContent {
		if upstream.Stage == "auth_code" {
			return "STORE_AUTH_CODE_EDGE_204"
		}
		return "STORE_EDGE_NO_CONTENT_204"
	}
	if upstream.HTTPStatus > 0 {
		return "STORE_UPSTREAM_HTTP_" + strconv.Itoa(upstream.HTTPStatus)
	}
	if upstream.Stage != "" {
		return "STORE_STAGE_" + strings.ToUpper(upstream.Stage)
	}
	return ""
}

func formatStoreDiagnostic(upstream *applenative.StoreUpstreamError) string {
	if upstream == nil {
		return ""
	}
	if upstream.FailureType != "" {
		return "ft=" + upstream.FailureType
	}
	parts := make([]string, 0, 4)
	if upstream.Stage != "" {
		parts = append(parts, "stage="+upstream.Stage)
	}
	if upstream.HTTPStatus > 0 {
		parts = append(parts, "http="+strconv.Itoa(upstream.HTTPStatus))
	}
	if upstream.OriginatingSystem != "" {
		parts = append(parts, "orig="+upstream.OriginatingSystem)
	} else if upstream.HTTPStatus == http.StatusNoContent {
		parts = append(parts, "orig=edge_empty")
	}
	if upstream.MessageKind != "" {
		parts = append(parts, "msg="+upstream.MessageKind)
	}
	return strings.Join(parts, ";")
}
