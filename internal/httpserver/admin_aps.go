package httpserver

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func (s *Server) registerAdminAPS(group *gin.RouterGroup) {
	group.GET("", s.adminGetAPS)
	group.POST("/provision", s.adminProvisionAPS)
	group.POST("/device-preview", s.adminPreviewAPSDevice)
	group.PUT("/device-identity", s.adminReplaceAPSDevice)
	group.POST("/import", s.adminImportAPS)
	group.POST("/connect", s.adminConnectAPS)
	group.POST("/disconnect", s.adminDisconnectAPS)
	group.POST("/respond", s.adminRespondAPS)
	group.DELETE("", s.adminDeleteAPS)
}

func (s *Server) adminProvisionAPS(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input applefamily.DeviceIdentityInput
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.ProvisionAPSWithIdentity(c.Request.Context(), id, mustSession(c).AdminID, input)
	s.writeAuditedAPSStatus(c, id, "apple_aps_provision", result, err)
}

func (s *Server) adminGetAPS(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	if _, err := s.store.GetAccount(c.Request.Context(), id); err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if s.familyService == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	result, err := s.familyService.GetAPSStatus(c.Request.Context(), id, mustSession(c).AdminID)
	s.writeAPSStatus(c, result, err)
}

func (s *Server) adminImportAPS(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input secure.AppleAPSSecrets
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.ImportAPS(c.Request.Context(), id, mustSession(c).AdminID, input)
	s.writeAuditedAPSStatus(c, id, "apple_aps_import", result, err)
}

func (s *Server) adminConnectAPS(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &struct{}{}) {
		return
	}
	result, err := s.familyService.ConnectAPS(c.Request.Context(), id, mustSession(c).AdminID)
	s.writeAuditedAPSStatus(c, id, "apple_aps_connect", result, err)
}

func (s *Server) adminDisconnectAPS(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &struct{}{}) {
		return
	}
	result, err := s.familyService.DisconnectAPS(c.Request.Context(), id, mustSession(c).AdminID)
	s.writeAuditedAPSStatus(c, id, "apple_aps_disconnect", result, err)
}

func (s *Server) adminRespondAPS(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	var input struct {
		Transaction string `json:"txnid"`
		Action      string `json:"action"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if err := s.familyService.RespondAPS(c.Request.Context(), id, mustSession(c).AdminID, input.Transaction, input.Action); err != nil {
		s.auditICloudPlus(c, id, "apple_aps_respond", "failed")
		s.writeAPSError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "apple_aps_respond", input.Action)
	resp := gin.H{"txnid": input.Transaction, "action": input.Action}
	if input.Action == "approve" {
		if codeRes, codeErr := s.familyService.GenerateTrustedDeviceCode(c.Request.Context(), id); codeErr == nil && len(codeRes.Code) == 6 {
			resp["verification_code"] = codeRes.Code
			resp["expires_in"] = codeRes.ExpiresIn
			s.auditICloudPlus(c, id, "apple_device_code", "success")
		}
	}
	writeAdminAPIData(c, http.StatusOK, resp)
}

func (s *Server) adminDeleteAPS(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	if err := s.familyService.DeleteAPS(c.Request.Context(), id); err != nil {
		s.auditICloudPlus(c, id, "apple_aps_delete", "failed")
		s.writeAPSError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "apple_aps_delete", "success")
	c.Status(http.StatusNoContent)
}

func (s *Server) writeAuditedAPSStatus(c *gin.Context, accountID int64, action string, result applefamily.APSStatus, err error) {
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	s.auditICloudPlus(c, accountID, action, outcome)
	s.writeAPSStatus(c, result, err)
}

func (s *Server) writeAPSStatus(c *gin.Context, result applefamily.APSStatus, err error) {
	if err != nil {
		s.writeAPSError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) writeAPSError(c *gin.Context, err error) {
	if errors.Is(err, applenative.ErrDeviceIdentityRequired) {
		details, diagnostic := nativeAuthErrorDetails(err)
		message := "当前设备管理令牌需补全：请点击「补全本机设备凭据」沿用当前虚拟 Mac 完成一次验证并自动重新推送登记（不会新增设备；家庭会话与实时推送保持不变）"
		if diagnostic != nil && diagnostic.AppleErrorCode == "-22411" {
			message = "该账号的 Apple 原生主会话已过期或需重新验证（-22411），请手动完成一次原生登录以刷新设备管理凭据；家庭会话与推送连接继续保留"
		}
		if diagnostic != nil && s.logger != nil {
			s.logger.Warn("Apple 设备管理凭据需要更新", "action", "apple_aps",
				"stage", diagnostic.Stage, "endpoint", diagnostic.Endpoint,
				"upstream_status", diagnostic.HTTPStatus, "apple_error_code", diagnostic.AppleErrorCode,
				"summary", diagnostic.Summary, "apple_request_id", diagnostic.AppleRequestID,
				"build_version", diagnostic.BuildVersion, "request_id", requestID(c))
		}
		if details == nil {
			details = gin.H{}
		}
		details["recovery_action"] = "refresh_native_login"
		details["reuse_existing_device"] = true
		writeAdminAPIErrorDetails(
			c,
			http.StatusConflict,
			applenative.ErrDeviceIdentityRequired.Error(),
			message,
			details,
		)
		return
	}
	var circleErr *applenative.CircleStepError
	if errors.As(err, &circleErr) && !errors.Is(err, applenative.ErrRateLimited) && !errors.Is(err, applenative.ErrNativeSessionExpired) {
		details := gin.H{
			"stage":            "circle_step",
			"upstream_status":  circleErr.HTTPStatus,
			"delivery_unknown": circleErr.DeliveryUnknown,
		}
		if circleErr.Code != nil {
			details["apple_error_code"] = strconv.Itoa(*circleErr.Code)
		}
		clientRejected := !circleErr.DeliveryUnknown &&
			((circleErr.HTTPStatus >= http.StatusBadRequest && circleErr.HTTPStatus < http.StatusInternalServerError &&
				circleErr.HTTPStatus != http.StatusRequestTimeout && circleErr.HTTPStatus != http.StatusTooManyRequests) ||
				(circleErr.Code != nil && *circleErr.Code != 0))
		if clientRejected {
			s.logAdminUpstreamError(c, "apple_aps", http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED", err)
			writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED", "Apple 拒绝了本次 Circle 配对步骤，请检查账号或设备状态后重试", details)
			return
		}
		s.logAdminUpstreamError(c, "apple_aps", http.StatusBadGateway, applenative.ErrUpstreamService.Error(), err)
		writeAdminAPIErrorDetails(c, http.StatusBadGateway, applenative.ErrUpstreamService.Error(), "Apple Circle 配对步骤未获确认，请重试或重新发起配对", details)
		return
	}
	defaultGSAMessage := ""
	if _, diag := nativeAuthErrorDetails(err); diag != nil {
		defaultGSAMessage = "Apple 原生设备服务暂时不可用，请稍后重试"
	}
	if s.writeGSAAuthDiagnosticError(c, "apple_aps", err, defaultGSAMessage) {
		return
	}
	var gsaStatus *applenative.GSAStatusError
	if errors.As(err, &gsaStatus) && gsaStatus != nil && gsaStatus.Code != 0 &&
		(gsaStatus.Kind == nil || errors.Is(gsaStatus.Kind, applenative.ErrUpstreamService)) {
		s.logAdminUpstreamError(c, "apple_aps", http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED", err)
		codeStr := strconv.FormatInt(gsaStatus.Code, 10)
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED",
			"Apple 原生接口返回协议状态错误（错误码 "+codeStr+"）", gin.H{"apple_error_code": codeStr})
		return
	}
	var famUp *applenative.FamilyUpstreamError
	if errors.As(err, &famUp) && famUp != nil && !errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) &&
		famUp.HTTPStatus >= http.StatusBadRequest && famUp.HTTPStatus < http.StatusInternalServerError &&
		famUp.HTTPStatus != http.StatusRequestTimeout && famUp.HTTPStatus != http.StatusTooManyRequests {
		s.logAdminUpstreamRejection(c, "apple_aps", http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED", famUp)
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED",
			formatFamilyUpstreamRejectionMessage(famUp), familyUpstreamDetails(famUp))
		return
	}
	if s.writeMatchedAppleSentinelError(c, "apple_aps", err, apsSentinelRules) {
		return
	}
	if errors.Is(err, store.ErrNativeAccountChanged) {
		err = applefamily.ErrAccountUnavailable
	}
	s.adminFamilyRefreshError(c, err)
}
