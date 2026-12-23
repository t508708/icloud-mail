package httpserver

import (
	"errors"
	"net/http"
	"strconv"
	"time"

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
	for _, mapping := range []struct {
		kind    error
		status  int
		message string
	}{
		{applefamily.ErrMemberPurchaseForbidden, http.StatusForbidden, "子号仅支持个人免费或家庭共享存储；如需管理付费订阅，请先将保存角色改为主号"},
		{applefamily.ErrPurchaseInput, http.StatusBadRequest, "请确认套餐、月价和续费操作"},
		{applefamily.ErrStoreAuthRequired, http.StatusConflict, "请先登录 Store"},
		{applefamily.ErrStoreCredentialsRequired, http.StatusConflict, "请填写密码或保存并启用账号登录凭据"},
		{store.ErrAutoLoginConfigChanged, http.StatusConflict, "账号登录凭据已更新，请重新连接 Store"},
		{applefamily.ErrPurchaseIdentity, http.StatusConflict, "原生登录和 Store 会话的账号不一致"},
		{applefamily.ErrAlreadySubscribed, http.StatusConflict, "账号已有有效的 iCloud+ 订阅"},
		{applefamily.ErrPriceChanged, http.StatusConflict, "实时月价或币种已变化，请刷新报价"},
		{applefamily.ErrCancelNotActive, http.StatusConflict, "当前订阅未开启自动续费"},
		{store.ErrApplePurchaseConflict, http.StatusConflict, "该幂等键已用于另一笔操作"},
		{store.ErrApplePurchasePending, http.StatusConflict, "该账号已有一笔待确认的交易"},
		{store.ErrApplePurchaseResolution, http.StatusConflict, "仅结果未知的交易可人工处置，已完成的决定请勿覆盖"},
		{store.ErrApplePurchaseResolutionInput, http.StatusBadRequest, "请填写 completed 或 failed，并说明账单确认依据"},
		{store.ErrAppleGiftCardInput, http.StatusBadRequest, "请填写有效的 16 位 X 开头礼品卡卡密并确认兑换参数"},
		{applenative.ErrGiftCardInvalidCode, http.StatusBadRequest, "请填写有效的 16 位 X 开头礼品卡卡密"},
		{applenative.ErrGiftCardAccountMismatch, http.StatusConflict, "Apple Store 兑换页面显示的账号与当前账号不一致"},
		{store.ErrAppleGiftCardConflict, http.StatusConflict, "该兑换请求已处理或与预检记录不匹配，请勿重复提交"},
		{store.ErrAppleGiftCardExpired, http.StatusGone, "礼品卡预检已过期，请重新发起预检"},
		{store.ErrAppleGiftCardClaimed, http.StatusConflict, "该礼品卡已发起过兑换，系统永久禁止重复提交，请先核实账户余额"},
		{applenative.ErrStoreRedeemConfirmationRequired, http.StatusConflict, "Apple 需要额外确认，请前往 Apple 核实，切勿重复兑换"},
		{applenative.ErrStoreRedeemRejected, http.StatusUnprocessableEntity, "Apple Store 拒绝了该礼品卡兑换"},
		{applenative.ErrStoreRedeemUnconfirmed, http.StatusBadGateway, "兑换结果未确认，请先刷新并核实 Apple 账户余额，切勿重复兑换"},
		{applenative.ErrStoreRedeemUnavailable, http.StatusBadGateway, "礼品卡兑换签名或前置检查未完成，请稍后重试"},
		{applenative.ErrStoreExpired, http.StatusUnauthorized, "Store 会话已失效，请重新登录"},
		{applenative.ErrSignInRestricted, http.StatusUnprocessableEntity, appleSignInRestrictedMessage},
		{applenative.ErrAccountLocked, http.StatusUnprocessableEntity, "该 Apple ID 因安全保护已被 Apple 临时锁定，请先前往 iforgot.apple.com 解锁或重设密码并在系统中更新密码后再试"},
		{applenative.ErrAccountRepairRequired, http.StatusUnprocessableEntity, appleAccountRepairRequiredMessage},
		{applenative.ErrInvalidCredentials, http.StatusUnauthorized, "Apple ID 密码未通过认证"},
		{applenative.ErrVerificationCode, http.StatusUnprocessableEntity, "验证码无效或已过期，请重新输入或获取验证码"},
		{applefamily.ErrChallengeExpired, http.StatusGone, "验证会话已过期，请重新发起 Store 登录"},
		{applenative.ErrPurchaseTerms, http.StatusConflict, "请先在 Apple 确认最新 Store 条款"},
		{applenative.ErrPurchaseConfirmation, http.StatusConflict, "Apple 返回的订单确认信息与当前操作不一致"},
		{applenative.ErrPurchaseUnconfirmed, http.StatusBadGateway, "购买结果未确认，请先刷新套餐与余额核实，切勿重复扣款"},
		{applenative.ErrPurchaseRejected, http.StatusBadGateway, "Apple Store 未接受交易"},
		{applenative.ErrInsufficientBalance, http.StatusConflict, "账号余额不足，请充值后重新发起操作"},
		{applenative.ErrPaymentRequired, http.StatusConflict, "请先在 Apple 账号中补充有效付款方式"},
		{applenative.ErrFamilyBillingRestricted, http.StatusConflict, "当前付款由家庭组织者管理，请使用组织者账号处理"},
		{applefamily.ErrOverviewBusy, http.StatusTooManyRequests, "当前更新任务较多，请稍后刷新"},
		{applenative.ErrSubscriptionUnavailable, http.StatusBadGateway, "暂未读到 Apple 返回的订阅状态"},
		{applenative.ErrPlansUnavailable, http.StatusBadGateway, "暂未读到 Apple 返回的套餐报价"},
		{applenative.ErrStoreRejected, http.StatusBadGateway, "Apple Store 未完成请求"},
		{applenative.ErrRateLimited, http.StatusTooManyRequests, "Apple Store 请求较多，请稍后重试"},
	} {
		if errors.Is(err, mapping.kind) {
			var retry *applenative.RetryError
			if errors.As(err, &retry) && retry.After > 0 {
				c.Header("Retry-After", strconv.FormatInt(int64((retry.After+time.Second-1)/time.Second), 10))
			}
			var upstream *applenative.StoreUpstreamError
			if errors.As(err, &upstream) {
				if mapping.status == http.StatusBadGateway && !isUnconfirmedStoreMoneyError(err) && isStoreUpstreamClientRejection(upstream) {
					mapping.status = http.StatusUnprocessableEntity
					if mapping.kind == applenative.ErrStoreRejected && upstream.HTTPStatus == http.StatusOK {
						mapping.message = "Apple Store 未接受本次请求，尚未确认具体原因；请查看请求编号和诊断信息，暂停重试并检查账号代理出口"
					} else if upstream.HTTPStatus >= http.StatusBadRequest && upstream.HTTPStatus < http.StatusInternalServerError {
						mapping.message = "Apple Store 拒绝了本次请求（HTTP " + strconv.Itoa(upstream.HTTPStatus) + "），请检查账号地区、付款状态或操作日志后重试"
					}
				}
				s.logAdminUpstreamError(c, "apple_icloud_plus", mapping.status, mapping.kind.Error(), err)
				writeAdminAPIErrorDetails(c, mapping.status, mapping.kind.Error(), mapping.message, storeUpstreamDetails(upstream))
				return
			}
			s.logAdminUpstreamError(c, "apple_icloud_plus", mapping.status, mapping.kind.Error(), err)
			writeAdminAPIError(c, mapping.status, mapping.kind.Error(), mapping.message)
			return
		}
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
		details["summary"] = formatStoreDiagnostic(upstream)
	}
	if upstream.MessageKind != "" {
		details["message_kind"] = upstream.MessageKind
	}
	return details
}

func formatStoreDiagnostic(upstream *applenative.StoreUpstreamError) string {
	if upstream.FailureType == "" {
		return ""
	}
	return "ft=" + upstream.FailureType
}
