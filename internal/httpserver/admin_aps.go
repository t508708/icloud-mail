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
	if _, diag := nativeAuthErrorDetails(err); diag != nil {
		if s.writeGSAAuthDiagnosticError(c, "apple_aps", err, "Apple 原生设备服务暂时不可用，请稍后重试") {
			return
		}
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
	var gsaStatus *applenative.GSAStatusError
	if errors.As(err, &gsaStatus) && gsaStatus != nil && gsaStatus.Code != 0 {
		s.logAdminUpstreamError(c, "apple_aps", http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED", err)
		writeAdminAPIErrorDetails(c, http.StatusUnprocessableEntity, "APPLE_NATIVE_UPSTREAM_REJECTED",
			"Apple 原生接口返回协议状态错误", gin.H{"apple_error_code": strconv.FormatInt(gsaStatus.Code, 10)})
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
	for _, item := range []struct {
		kind    error
		status  int
		message string
	}{
		{applenative.ErrInvalidDevicePreset, http.StatusUnprocessableEntity, "请选择已支持推送证书签发的 Mac 机型，iPhone 与 iPad 暂供目录展示"},
		{store.ErrDeviceIdentityConflict, http.StatusConflict, "设备名称、序列号或设备标识已被占用，请修改或重新生成"},
		{store.ErrDeviceReplaceConfirmRequired, http.StatusConflict, "该账号已签发证书或已登记受信任设备，更换将使现有证书与受信任状态失效，请再次确认"},
		{store.ErrDeviceFirstInput, http.StatusUnprocessableEntity, "设备名称、序列号或设备标识格式有误，请重新填写"},
		{store.ErrAwaitingHandover, http.StatusConflict, "服务实例正在完成连接交接（约需数秒），请稍候自动恢复"},
		{store.ErrAccountLeaseHeld, http.StatusConflict, "该账号的设备连接由另一个服务实例管理"},
		{applenative.ErrDeviceIdentityRequired, http.StatusConflict, "当前设备管理令牌需补全：请点击「补全本机设备凭据」沿用当前虚拟 Mac 完成一次验证并自动重新推送登记（不会新增设备；家庭会话与实时推送保持不变）"},
		{applenative.ErrDevicePermission, http.StatusForbidden, "Apple 未授予本次设备管理请求权限"},
		{applenative.ErrSidecarNotConfigured, http.StatusServiceUnavailable, "未连接本机设备认证协同服务"},
		{applenative.ErrSidecarNodeUnknown, http.StatusServiceUnavailable, "未找到可用的虚拟设备执行节点，请检查 Sidecar 节点池与出口路由配置"},
		{applenative.ErrSidecarProxyRequired, http.StatusBadRequest, "当前账号要求通过代理连接设备服务，但未解析到有效代理地址"},
		{applenative.ErrSidecarFailed, http.StatusBadGateway, "原生设备 Sidecar 调用失败"},
		{applenative.ErrDeviceRegistration, http.StatusBadGateway, "向 Apple 登记受信任设备失败"},
		{applefamily.ErrCurrentDeviceProtected, http.StatusConflict, "目标包含本机托管虚拟 Mac 受信任设备，移除后将中断本地自动接码与实时推送，请确认风险后再继续"},
		{applenative.ErrDeviceRemoveFailed, http.StatusUnprocessableEntity, "待移除的受信任设备标识无效"},
		{applenative.ErrCircleProtocol, http.StatusBadRequest, "Circle 设备配对状态无效或验证码不匹配"},
		{applenative.ErrAPSCredential, http.StatusBadRequest, "请导入仍有效的证书和匹配的 RSA 私钥，并检查 PushToken 格式"},
		{applefamily.ErrAPSAction, http.StatusBadRequest, "请选择有效的审批操作"},
		{applefamily.ErrAPSNotConfigured, http.StatusConflict, "请先导入推送证书"},
		{applefamily.ErrAPSEventUnavailable, http.StatusGone, "审批请求已失效或不属于当前会话"},
		{applefamily.ErrAPSHeartbeat, http.StatusConflict, "当前 Apple 会话缺少审批凭据，请重新登录"},
		{applefamily.ErrAPSCertificateRecoveryRequired, http.StatusConflict, "当前推送证书需要重新签发或导入"},
		{applenative.ErrUpstreamService, http.StatusBadGateway, "Apple 未确认本次审批操作"},
	} {
		if errors.Is(err, item.kind) {
			code := item.kind.Error()
			if errors.Is(err, store.ErrAwaitingHandover) {
				code = "AWAITING_HANDOVER"
			} else if errors.Is(err, store.ErrAccountLeaseHeld) {
				code = "APPLE_RUNTIME_NOT_OWNER"
			}
			s.logAdminUpstreamError(c, "apple_aps", item.status, code, err)
			writeAdminAPIError(c, item.status, code, item.message)
			return
		}
	}
	if errors.Is(err, store.ErrNativeAccountChanged) {
		err = applefamily.ErrAccountUnavailable
	}
	s.adminFamilyRefreshError(c, err)
}
