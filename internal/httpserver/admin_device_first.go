package httpserver

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

func (s *Server) registerAdminDeviceFirst(group *gin.RouterGroup) {
	group.GET("/apple-device-presets", s.adminAppleDevicePresets)
	group.GET("/apple-device-presets/preview-random", s.adminAppleDevicePreviewRandom)
	group.POST("/accounts/device-onboard", s.adminDeviceOnboard)
	group.POST("/accounts/:id/device-onboard/verify", s.adminVerifyDeviceOnboard)
	group.GET("/accounts/:id/readiness", s.adminAccountReadiness)
	group.GET("/accounts/:id/doctor", s.adminAccountDeviceDoctor)
	group.POST("/accounts/:id/goals/:goal", s.adminTriggerAccountGoal)
	group.GET("/challenges", s.adminListChallenges)
	group.POST("/challenges/:challenge_id/submit", s.adminSubmitChallenge)
	group.POST("/challenges/:challenge_id/code", s.adminRequestChallengeCode)
	group.POST("/challenges/:challenge_id/approve", s.adminDecideChallenge(true))
	group.POST("/challenges/:challenge_id/deny", s.adminDecideChallenge(false))
}

func (s *Server) adminRequestChallengeCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	row, ok := s.adminChallenge(c, adminPermissionView)
	if !ok {
		return
	}
	permission := adminPermissionManageAccount
	if row.Purpose == "store_login" {
		permission = adminPermissionManageBilling
	}
	if row.Purpose == "family_member_add" {
		permission = adminPermissionWriteHMEFamily
	}
	if !s.adminAPIRequireAccountPermission(c, row.AccountID, permission) {
		return
	}
	if row.Purpose == "family_member_add" {
		organizerID := s.familyService.MemberAddOrganizer(row.AccountID, mustSession(c).AdminID, row.ChallengeID)
		if organizerID == 0 {
			s.writeDeviceFirstError(c, applefamily.ErrChallengeExpired)
			return
		}
		if !s.adminAPIRequireAccountPermission(c, organizerID, adminPermissionWriteHMEFamily) {
			return
		}
	}
	var input struct {
		Method  string `json:"method"`
		PhoneID int    `json:"phone_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	c.Header("Cache-Control", "no-store")
	result, err := s.familyService.RequestChallengeCode(c.Request.Context(), row.ChallengeID, mustSession(c).AdminID, input.Method, input.PhoneID)
	if err != nil {
		s.writeDeviceFirstError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusAccepted, result)
}

func (s *Server) adminAppleDevicePresets(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionView) {
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"default_preset_id": applenative.DefaultDevicePresetID,
		"items":             applenative.ListDevicePresets(),
	})
}

func normalizePreviewRegion(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "global", "us":
		return "global", true
	case "cn":
		return "cn", true
	default:
		return "", false
	}
}

func maskSerialPreview(serial string) string {
	s := strings.TrimSpace(serial)
	if len(s) <= 8 {
		return s
	}
	return s[:4] + "••••" + s[len(s)-4:]
}

func (s *Server) adminAppleDevicePreviewRandom(c *gin.Context) {
	if !s.deviceFirstAvailable(c) || !s.adminAPIRequireAccountPermission(c, 0, adminPermissionView) {
		return
	}
	region, ok := normalizePreviewRegion(c.Query("region"))
	if !ok {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "区域仅支持 US / global 或 CN")
		return
	}
	rawPreset := strings.TrimSpace(c.Query("preset_id"))
	autoSelected := rawPreset == "" || strings.EqualFold(rawPreset, "auto")
	presetID := rawPreset
	if autoSelected {
		presetID = ""
	}
	preview, err := s.familyService.PreviewDeviceIdentity(c.Request.Context(), 0, presetID)
	if err != nil {
		s.writeDeviceFirstError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"preset_id":         preview.PresetID,
		"preset_revision":   preview.PresetRevision,
		"platform":          preview.Platform,
		"display_name":      preview.DisplayName,
		"model_identifier":  preview.ModelIdentifier,
		"os_version":        preview.OSVersion,
		"os_build":          preview.OSBuild,
		"device_name":       preview.DeviceName,
		"serial_number":     preview.SerialNumber,
		"serial_suffix":     preview.SerialSuffix,
		"serial_preview":    maskSerialPreview(preview.SerialNumber),
		"identifier_b64":    preview.IdentifierB64,
		"device_id_hash":    preview.DeviceIDHash,
		"aps_verified":      preview.APSVerified,
		"gsa_init_verified": preview.GSAInitVerified,
		"mac_address_hex":   preview.MACAddressHex,
		"mlb":               preview.MLB,
		"region":            region,
		"auto_selected":     autoSelected,
	})
}

func (s *Server) deviceFirstAvailable(c *gin.Context) bool {
	c.Header("Cache-Control", "no-store")
	if s.familyService == nil {
		writeAdminAPIError(c, 503, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return false
	}
	return true
}

func (s *Server) adminDeviceOnboard(c *gin.Context) {
	if !s.deviceFirstAvailable(c) || !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageAccount) {
		return
	}
	var input struct {
		AccountRole     adminAPIOptionalString `json:"account_role"`
		AppleLoginID    string                 `json:"apple_login_id"`
		Password        string                 `json:"password"`
		Name            string                 `json:"name"`
		DeviceName      string                 `json:"device_name"`
		DevicePresetID  string                 `json:"device_preset_id"`
		Region          string                 `json:"region"`
		Proxy           *adminAPIProxyInput    `json:"proxy"`
		EnableAutoLogin bool                   `json:"enable_auto_login"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	roleAccount := domain.Account{}
	if message := adminAPIAccountRoleInput(input.AccountRole, &roleAccount); message != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
		return
	}
	if !s.adminAPIRequireAutoLoginPermission(c, &domain.AccountAutoLoginConfig{
		Enabled: input.EnableAutoLogin, CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
	}) {
		return
	}
	proxy, message, err := s.prepareAccountProxy(input.Proxy, domain.Account{})
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if message != "" {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", message)
		return
	}
	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	result, err := s.familyService.StartDeviceOnboard(c.Request.Context(), mustSession(c).AdminID, applefamily.DeviceOnboardInput{AccountRole: roleAccount.AccountRole, AppleLoginID: input.AppleLoginID, Password: password, Name: input.Name, DeviceName: input.DeviceName, DevicePresetID: input.DevicePresetID, Region: input.Region, Proxy: proxy, EnableAutoLogin: input.EnableAutoLogin})
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("Apple 设备一键接入未完成", "operation", "device_onboard", "request_id", requestID(c), "error", err.Error())
		}
		s.auditICloudPlus(c, result.Account.ID, "device_onboard", "failed")
		s.writeDeviceFirstError(c, err)
		return
	}
	s.auditICloudPlus(c, result.Account.ID, "device_onboard", result.Status)
	s.writeDeviceOnboard(c, result)
}

func (s *Server) writeDeviceOnboard(c *gin.Context, result applefamily.DeviceOnboardResult) {
	data := gin.H{"account": s.adminAPIAccountFromDomain(result.Account), "status": result.Status, "steps": result.Steps}
	status := http.StatusOK
	if result.ChallengeID != "" {
		status = http.StatusAccepted
		data["challenge_id"] = result.ChallengeID
	}
	if result.Verification != nil {
		data["verification"] = result.Verification
	}
	if result.Readiness != nil {
		data["readiness"] = result.Readiness
	}
	if warning := strings.TrimSpace(result.MailboxBootstrapWarning); warning != "" {
		data["mailbox_bootstrap_warning"] = warning
	} else if result.Verification != nil && strings.TrimSpace(result.Verification.MailboxBootstrapWarning) != "" {
		data["mailbox_bootstrap_warning"] = strings.TrimSpace(result.Verification.MailboxBootstrapWarning)
	}
	writeAdminAPIData(c, status, data)
}

func (s *Server) adminVerifyDeviceOnboard(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	var input struct {
		ChallengeID string `json:"challenge_id"`
		Code        string `json:"code"`
		Method      string `json:"method"`
		PhoneID     int    `json:"phone_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	defer func() { input.Code = "" }()
	result, err := s.familyService.VerifyDeviceOnboard(c.Request.Context(), id, mustSession(c).AdminID, input.ChallengeID, input.Code, input.Method, input.PhoneID)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("Apple 设备接入校验未完成", "operation", "device_onboard_verify", "account_id", id, "request_id", requestID(c), "error", err.Error())
		}
		s.auditICloudPlus(c, id, "device_onboard_verify", "failed")
		s.writeDeviceFirstError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "device_onboard_verify", "success")
	s.writeDeviceOnboard(c, result)
}

func (s *Server) adminAccountReadiness(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionView) {
		return
	}
	result, err := s.familyService.GetAccountReadiness(c.Request.Context(), id)
	if err != nil {
		s.writeDeviceFirstError(c, err)
		return
	}
	writeAdminAPIData(c, 200, result)
}

type challengeCountCache struct {
	last atomic.Pointer[challengeCountEntry]
}

type challengeCountEntry struct {
	accountID int64
	purpose   string
	ids       []int64
	exclude   bool
	until     time.Time
	count     int
}

func (s *Server) adminListChallenges(c *gin.Context) {
	if _, ok := adminListSort(c, "challenges"); !ok {
		return
	}
	if !s.deviceFirstAvailable(c) {
		return
	}
	accountID := int64(0)
	var err error
	if raw := c.Query("account_id"); raw != "" {
		accountID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || accountID < 1 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "主号 ID 无效")
			return
		}
	}
	limit := 50
	if raw := c.Query("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 1000 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "列表数量应为 1 至 1000")
			return
		}
	}
	status, purpose := c.DefaultQuery("status", "pending"), c.Query("purpose")
	if status == "all" || status == "*" {
		status = ""
	}
	if !validChallengeFilter(status, purpose) {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "验证会话状态或用途无效")
		return
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	var ids []int64
	exclude := true
	if grants.configured {
		exclude = grants.permissions[0][adminPermissionView]
		for id, permissions := range grants.permissions {
			if id > 0 && permissions[adminPermissionView] != exclude {
				ids = append(ids, id)
			}
		}
	}
	if grants.configured && !exclude && len(ids) == 0 {
		writeAdminAPIData(c, 200, gin.H{"items": []applefamily.ChallengeView{}, "pending_count": 0})
		return
	}
	rows, err := s.familyService.ListChallengesScoped(c.Request.Context(), status, accountID, purpose, limit, ids, exclude)
	if err != nil {
		s.writeDeviceFirstError(c, err)
		return
	}
	result := make([]applefamily.ChallengeView, 0, len(rows))
	for _, row := range rows {
		if row.AccountID > 0 && grants.allows(row.AccountID, adminPermissionView) {
			result = append(result, row)
		}
	}
	// A complete pending page already contains the exact visible count.
	pendingCount := len(result)
	if status != "pending" || len(rows) == limit {
		slices.Sort(ids)
		entry := s.challengeCounts.last.Load()
		now := time.Now()
		if entry != nil && now.Before(entry.until) && entry.accountID == accountID && entry.purpose == purpose && entry.exclude == exclude && slices.Equal(entry.ids, ids) && (status != "pending" || entry.count >= len(result)) {
			pendingCount = entry.count
		} else {
			pendingCount, err = s.store.CountPendingAuthChallengesScoped(c.Request.Context(), accountID, purpose, ids, exclude)
			if err != nil {
				s.writeAdminAPIInternalError(c, err)
				return
			}
			s.challengeCounts.last.Store(&challengeCountEntry{accountID: accountID, purpose: purpose, ids: ids, exclude: exclude, until: now.Add(250 * time.Millisecond), count: pendingCount})
		}
	}
	writeAdminAPIData(c, 200, gin.H{"items": result, "pending_count": pendingCount})
}

func validChallengeFilter(status, purpose string) bool {
	switch status {
	case "", "pending", "consumed", "approved", "denied", "expired", "failed":
	default:
		return false
	}
	switch purpose {
	case "", "device_onboard", "native_login", "account_web", "icloud_web", "store_login", "family_member_add", "aps_approval", "circle_pairing":
		return true
	}
	return false
}

func (s *Server) adminChallenge(c *gin.Context, permission string) (store.AuthChallenge, bool) {
	if !s.deviceFirstAvailable(c) {
		return store.AuthChallenge{}, false
	}
	id := strings.TrimSpace(c.Param("challenge_id"))
	if len(id) > 128 || id == "" {
		writeAdminAPIError(c, 410, "APPLE_CHALLENGE_EXPIRED", "验证会话已过期，请重新发起登录")
		return store.AuthChallenge{}, false
	}
	row, err := s.store.GetAuthChallenge(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, 410, "APPLE_CHALLENGE_EXPIRED", "验证会话已过期，请重新发起登录")
			return row, false
		}
		s.writeDeviceFirstError(c, err)
		return row, false
	}
	return row, s.adminAPIRequireAccountPermission(c, row.AccountID, permission)
}

func (s *Server) adminSubmitChallenge(c *gin.Context) {
	row, ok := s.adminChallenge(c, adminPermissionView)
	if !ok {
		return
	}
	permission := adminPermissionManageAccount
	if row.Purpose == "store_login" {
		permission = adminPermissionManageBilling
	} else if row.Purpose == "family_member_add" {
		permission = adminPermissionWriteHMEFamily
	}
	if !s.adminAPIRequireAccountPermission(c, row.AccountID, permission) {
		return
	}
	if row.Purpose == "family_member_add" {
		organizerID := s.familyService.MemberAddOrganizer(row.AccountID, mustSession(c).AdminID, row.ChallengeID)
		if organizerID == 0 {
			s.writeDeviceFirstError(c, applefamily.ErrChallengeExpired)
			return
		}
		if !s.adminAPIRequireAccountPermission(c, organizerID, adminPermissionWriteHMEFamily) {
			return
		}
	}
	var input applefamily.ChallengeSubmit
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	defer func() { input.Code = "" }()
	if input.UseLocalDeviceCode && !s.adminAPIRequireAccountPermission(c, row.AccountID, adminPermissionApproveSignin) {
		return
	}
	result, err := s.familyService.SubmitChallenge(c.Request.Context(), row.ChallengeID, mustSession(c).AdminID, input)
	if err != nil {
		s.auditICloudPlus(c, row.AccountID, "challenge_submit", "failed")
		s.writeDeviceFirstError(c, err)
		return
	}
	if onboard, ok := result.(applefamily.DeviceOnboardResult); ok {
		outcome := "consumed"
		if onboard.ChallengeID != "" {
			outcome = "continued"
		}
		s.auditChallengeResolution(c, row, "challenge_submit", outcome)
		s.writeDeviceOnboard(c, onboard)
		return
	}
	if nativeRes, ok := result.(applefamily.NativeAuthResult); ok && nativeRes.Status == "verification_required" && nativeRes.ChallengeID != "" {
		s.auditChallengeResolution(c, row, "challenge_submit", "continued")
		writeAdminAPIData(c, http.StatusAccepted, nativeRes)
		return
	}
	if memberRes, ok := result.(applefamily.MemberAddResult); ok && memberRes.Status == "two_factor_required" && memberRes.ChallengeID != "" {
		s.auditChallengeResolution(c, row, "challenge_submit", "continued")
		writeAdminAPIData(c, http.StatusAccepted, memberRes)
		return
	}
	s.auditChallengeResolution(c, row, "challenge_submit", "consumed")
	writeAdminAPIData(c, 200, result)
}

func (s *Server) adminDecideChallenge(approve bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		row, ok := s.adminChallenge(c, adminPermissionApproveSignin)
		if !ok {
			return
		}
		if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &struct{}{}) {
			return
		}
		result, err := s.familyService.DecideChallenge(c.Request.Context(), row.ChallengeID, mustSession(c).AdminID, approve)
		if err != nil {
			s.writeDeviceFirstError(c, err)
			return
		}
		action := "challenge_deny"
		outcome := "denied"
		if approve {
			action = "challenge_approve"
			outcome = "approved"
		}
		s.auditChallengeResolution(c, row, action, outcome)
		writeAdminAPIData(c, 200, result)
	}
}

func (s *Server) auditChallengeResolution(c *gin.Context, row store.AuthChallenge, action, outcome string) {
	admin := mustSession(c)
	detail := "initiator_admin_id=" + strconv.FormatInt(row.InitiatorAdminID, 10) + " resolver_admin_id=" + strconv.FormatInt(admin.AdminID, 10)
	s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(row.AccountID, 10), outcome, detail)
}

func (s *Server) writeDeviceFirstError(c *gin.Context, err error) {
	if s.writeGSAAuthDiagnosticError(c, "device_first", err, "Apple 认证服务暂时不可用或拒绝了本次请求，请检查网络出口/代理后重试") {
		return
	}
	var webUpstream *apple.Error
	if hmesync.Code(err) != "" || errors.As(err, &webUpstream) ||
		errors.Is(err, hmesync.ErrVerificationInvalid) || errors.Is(err, hmesync.ErrFlowExpired) ||
		errors.Is(err, hmesync.ErrRateLimited) || errors.Is(err, hmesync.ErrHMEConnectionRetryWait) ||
		errors.Is(err, hmesync.ErrAccountActionRequired) ||
		errors.Is(err, hmesync.ErrSessionExpired) || errors.Is(err, hmesync.ErrCredentialsInvalid) ||
		errors.Is(err, hmesync.ErrUpstream) {
		apiErr := s.classifyAdminAPIAppleError(err)
		if apiErr.Status == http.StatusTooManyRequests {
			if s.writeRetryAfterHeader(c, err) == 0 && apiErr.RetryAfterSeconds > 0 {
				writeRetryAfterSecondsHeader(c, apiErr.RetryAfterSeconds)
			}
		}
		s.logAdminUpstreamError(c, "device_first", apiErr.Status, apiErr.Code, err)
		if apiErr.AccountActionDiagnostics != nil {
			writeErrorEnvelopeEx(c, apiErr.Status, apiErr.Code, apiErr.Message, errorEnvelopeOptions{ErrorExtra: gin.H{"account_action": apiErr.AccountActionDiagnostics}})
			return
		}
		writeAdminAPIError(c, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	switch {
	case errors.Is(err, applenative.ErrInvalidDevicePreset):
		s.writeAPSError(c, err)
	case errors.Is(err, applefamily.ErrAccountExists):
		writeAdminAPIError(c, 409, "APPLE_ACCOUNT_EXISTS", "该 Apple 账号已存在")
	case errors.Is(err, applefamily.ErrLocalCodeUnavailable):
		writeAdminAPIError(c, 409, "LOCAL_DEVICE_CODE_UNAVAILABLE", "当前验证会话尚未具备本机取码条件")
	case errors.Is(err, applefamily.ErrRuntimeNotOwner), errors.Is(err, applefamily.ErrRuntimeDraining):
		writeAdminAPIError(c, 409, "APPLE_RUNTIME_NOT_OWNER", "设备连接正在交接，请稍后重试")
	case errors.Is(err, store.ErrAwaitingHandover):
		writeAdminAPIError(c, 409, "AWAITING_HANDOVER", "正在等待前一个运行实例完成连接交接")
	case errors.Is(err, store.ErrDeviceFirstInput):
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "请求参数有误")
	case errors.Is(err, store.ErrDeviceFirstConflict):
		writeAdminAPIError(c, 409, "DEVICE_STATE_CHANGED", "设备状态已变化，请刷新后重试")
	case errors.Is(err, applenative.ErrUpstreamService):
		s.logAdminUpstreamError(c, "device_first", http.StatusBadGateway, applenative.ErrUpstreamService.Error(), err)
		writeAdminAPIError(c, http.StatusBadGateway, applenative.ErrUpstreamService.Error(), "Apple 认证服务暂时不可用或拒绝了本次请求，请检查网络出口/代理后重试")
	default:
		s.writeAPSError(c, err)
	}
}
