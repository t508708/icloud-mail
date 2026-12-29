package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

type doctorEvidenceLayerDTO struct {
	Key           string  `json:"key"`
	Label         string  `json:"label"`
	Status        string  `json:"status"`
	Evidence      string  `json:"evidence"`
	Source        string  `json:"source"`
	ObservedAt    *string `json:"observed_at,omitempty"`
	FailureReason string  `json:"failure_reason,omitempty"`
}

type doctorGoalDTO struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

func maskSerialNumber(serial string) string {
	s := strings.TrimSpace(serial)
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	if len(s) <= 7 {
		return s[:2] + strings.Repeat("*", len(s)-4) + s[len(s)-2:]
	}
	return s[:3] + strings.Repeat("*", len(s)-7) + s[len(s)-4:]
}

func formatOptionalTime(t *time.Time) *string {
	if t == nil || t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (s *Server) adminAccountDeviceDoctor(c *gin.Context) {
	id, ok := s.adminNativeDeviceAccount(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionView) {
		return
	}

	result, err := s.accountDeviceDoctor(c.Request.Context(), id, false)
	if err != nil {
		s.writeDeviceFirstError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func doctorOptionalIdle(key, status, receiveMode string) bool {
	switch status {
	case "not_configured", "idle", "standby", "unknown", "":
		return key == "family" || key == "store" || key == "icloud_plus" ||
			(key == "mail_receiver" && domain.NormalizeReceiveMode(receiveMode) == domain.ReceiveModeNone)
	}
	return false
}

type deviceDoctorStore interface {
	GetAccount(ctx context.Context, id int64) (domain.Account, error)
	GetActiveDeviceGeneration(ctx context.Context, accountID int64) (store.DeviceGeneration, error)
	GetNativeDevice(ctx context.Context, accountID int64) (domain.NativeDevice, error)
	GetAppleAPSDevice(ctx context.Context, accountID int64) (store.AppleAPSDevice, error)
	GetNativeSession(ctx context.Context, accountID int64) (domain.NativeSession, error)
	GetAppleWebSession(ctx context.Context, id int64) (domain.AppleWebSession, error)
	GetAppleAccountSession(ctx context.Context, id int64) (domain.AppleWebSession, error)
	GetAccountAutoLoginConfig(ctx context.Context, accountID int64) (domain.AccountAutoLoginConfig, error)
	LastTrusted2FASuccessAt(ctx context.Context, accountID int64) (*time.Time, error)
}

func (s *Server) accountDeviceDoctor(ctx context.Context, id int64, autoHeal bool) (gin.H, error) {
	return s.accountDeviceDoctorWithStore(ctx, s.store, id, autoHeal)
}

func (s *Server) accountDeviceDoctorWithStore(ctx context.Context, st deviceDoctorStore, id int64, autoHeal bool) (gin.H, error) {
	if s.familyService == nil || st == nil {
		return nil, errors.New("device service unavailable")
	}
	account, err := st.GetAccount(ctx, id)
	if err != nil {
		return nil, err
	}
	if autoHeal {
		if err := s.familyService.EnsureNativeSession(ctx, id); err != nil {
			return nil, err
		}
	}

	readiness, err := s.familyService.GetAccountReadiness(ctx, id)
	if err != nil {
		return nil, err
	}
	localStatus, _ := s.familyService.GetLocalDeviceStatus(ctx, id)
	if !localStatus.OnboardingCompleted && localStatus.NativeSessionStatus == "authenticated" {
		if migrated, migErr := s.familyService.MigrateLegacyTrustedDevice(ctx, id); migErr == nil && migrated {
			localStatus, _ = s.familyService.GetLocalDeviceStatus(ctx, id)
			if refreshed, rErr := s.familyService.GetAccountReadiness(ctx, id); rErr == nil {
				readiness = refreshed
			}
		}
	}
	nativeStatus, _ := s.familyService.GetAccountNativeStatus(ctx, id)
	generation, genErr := st.GetActiveDeviceGeneration(ctx, id)
	hasActiveGen := genErr == nil && generation.Status == "active"

	nativeDevice, devErr := st.GetNativeDevice(ctx, id)
	hasNativeDevice := devErr == nil && strings.TrimSpace(nativeDevice.DeviceCiphertext) != ""
	apsDevice, apsErr := st.GetAppleAPSDevice(ctx, id)
	hasAPSDevice := apsErr == nil && strings.TrimSpace(apsDevice.Ciphertext) != ""

	var secrets domain.NativeDeviceSecrets
	hasDecryptedSecrets := false
	if hasNativeDevice && s.cipher != nil {
		loginID := strings.TrimSpace(account.AppleLoginID)
		if loginID == "" {
			loginID = account.Email
		}
		if dec, decErr := s.cipher.DecryptNativeDevice(id, nativeDevice.DeviceCiphertext, loginID); decErr == nil {
			secrets = dec
			hasDecryptedSecrets = true
		}
	}
	profile := applenative.ResolveDeviceHardwareProfile(secrets)
	iconStatus, iconAdvisory := "unknown", ""
	if hasDecryptedSecrets {
		iconStatus, iconAdvisory = applenative.DeviceProfileIconHealth(profile.ModelIdentifier, profile.BoardID)
	}
	advisories := []string{}
	if (iconStatus == "missing_cdn_icon" || iconStatus == "legacy_mixed_profile") && iconAdvisory != "" {
		advisories = append(advisories, iconAdvisory)
	}
	identityVersion := secrets.IdentityVersion
	if identityVersion < 1 {
		identityVersion = 1
	}

	nativeSess, nativeErr := st.GetNativeSession(ctx, id)
	webSess, webErr := st.GetAppleWebSession(ctx, id)
	acctSess, acctErr := st.GetAppleAccountSession(ctx, id)
	autoCfg, autoErr := st.GetAccountAutoLoginConfig(ctx, id)
	region := ""
	if webErr == nil && webSess.Authenticated {
		region = domain.NormalizeAuthoritativeRegion(webSess.Region)
	}
	if region == "" && acctErr == nil && acctSess.Authenticated {
		region = domain.NormalizeAuthoritativeRegion(acctSess.Region)
	}
	if region == "" && nativeErr == nil && nativeSess.SessionCiphertext != "" && s.cipher != nil {
		if nativeSec, decErr := s.cipher.DecryptNativeSession(id, nativeSess.SessionCiphertext, account.LoginID()); decErr == nil {
			region = nativeSec.AuthoritativeRegion()
			if nativeSec.GSAAppSession != nil {
				nativeSec.GSAAppSession.Clear()
			}
			clear(nativeSec.GSTokens)
		}
	}
	if region == "" && webErr == nil {
		region = domain.NormalizeAuthoritativeRegion(webSess.Region)
	}
	if region == "" && acctErr == nil {
		region = domain.NormalizeAuthoritativeRegion(acctSess.Region)
	}
	if region == "" && autoErr == nil {
		region = domain.NormalizeAuthoritativeRegion(autoCfg.Region)
	}
	if region == "" {
		region = "global"
	}

	partition := "0"
	language := "en-US"
	timezone := "UTC"
	if region == "cn" {
		partition = "1"
		language = "zh-CN"
		timezone = "Asia/Shanghai"
	}

	proxyDTO := adminAPIAccountProxyFromDomain(account)
	var conflicts []string
	if proxyDTO.Enabled && !proxyDTO.Configured {
		conflicts = append(conflicts, "已开启独立出口代理但未保存代理地址")
	}
	if hasAPSDevice && !apsDevice.CertNotAfter.IsZero() && apsDevice.CertNotAfter.Before(s.now()) {
		conflicts = append(conflicts, "APS 设备推送证书已过期，需轮换或重新配网")
	}

	// Build 6 independently verifiable evidence layers
	var genTime *time.Time
	if hasActiveGen && !generation.ActivatedAt.IsZero() {
		t := generation.ActivatedAt
		genTime = &t
	} else if hasNativeDevice && !nativeDevice.UpdatedAt.IsZero() {
		t := nativeDevice.UpdatedAt
		genTime = &t
	}

	layer1Status := "not_configured"
	layer1Evidence := "尚未为此账号绑定持久托管设备身份"
	if hasActiveGen || hasNativeDevice {
		layer1Status = "verified"
		layer1Evidence = "持久设备身份已建立并受 CAS 版本冻结保护，禁止静默替换硬件标识"
	}

	layer2Status := "not_configured"
	layer2Evidence := "尚未完成 ADI 与 APS 设备注册"
	layer2Fail := ""
	if hasNativeDevice && nativeDevice.Provisioned && hasAPSDevice {
		if nativeStatus.Status == "authenticated" && !nativeStatus.HasDeviceToken {
			layer2Status = "warning"
			layer2Evidence = "APS 证书已签发，但当前原生会话缺少设备管理令牌，请沿用当前虚拟 Mac 补全一次原生登录（不会新增设备）"
		} else if apsDevice.Enabled && !apsDevice.DeviceRegistered {
			layer2Status = "warning"
			layer2Evidence = "ADI 与 APS 证书已签发，待向 Apple 推送本机受信任设备登记"
		} else {
			layer2Status = "verified"
			layer2Evidence = "ADI 路由材料与 APS 客户端证书均已签发持久化"
		}
	} else if hasNativeDevice {
		layer2Status = "warning"
		layer2Evidence = "已保存基础设备记录，待补齐完整 APS 推送证书"
	}
	if hasAPSDevice && strings.TrimSpace(apsDevice.LastError) != "" {
		layer2Fail = apsDevice.LastError
	}

	devCap := readiness.Capabilities["device_aps"]
	layer3Status := devCap.Status
	if layer3Status == "" {
		layer3Status = "unknown"
	}
	layer3Evidence := "依赖完整序列号精确匹配受信任设备（已禁用同名模糊认领）"
	if secrets.SerialNumber != "" {
		layer3Evidence = "已锁定设备序列号 " + maskSerialNumber(secrets.SerialNumber) + " 用于精确匹配校验"
	}

	trusted2FATime, _ := st.LastTrusted2FASuccessAt(ctx, id)
	layer4Status := "not_configured"
	layer4Evidence := "尚未完成本机 6 位安全码生成或登录审批验证"
	layer4Observed := genTime
	if trusted2FATime != nil && (localStatus.LocalCodeEligible || readiness.HMEConnection.LocalDeviceReady) {
		layer4Status = "verified"
		layer4Observed = trusted2FATime
		layer4Evidence = "已有真实本机安全码生成或登录审批成功记录，可免人工执行可信验证"
	} else if localStatus.LocalCodeEligible || readiness.HMEConnection.LocalDeviceReady {
		layer4Status = "ready"
		layer4Evidence = "已具备本机可信出码前置条件（待首次实际出码或登录审批留证）"
	} else if localStatus.OnboardingCompleted {
		layer4Status = "warning"
		layer4Evidence = "设备已完成首次入驻，当前状态码：" + localStatus.ReasonCode
	}

	readyCount := 0
	totalEvaluated := 0
	var failingCaps, degradedCaps []string
	hmeState := readiness.HMEConnection.State
	if hmeState != "" {
		totalEvaluated++
		switch {
		case hmeState == "connected" || hmeState == "ready" || readiness.HMEConnection.Operations.Create || readiness.HMEConnection.Operations.Sync:
			readyCount++
		case hmeState == "action_required" || hmeState == "error" || hmeState == "failed":
			failingCaps = append(failingCaps, "hme_alias")
		case hmeState != "not_connected" && hmeState != "not_configured":
			degradedCaps = append(degradedCaps, "hme_alias")
		}
	}
	for _, key := range []string{"gsa_native", "mail_receiver", "icloud_plus", "family", "store"} {
		capItem, exists := readiness.Capabilities[key]
		if !exists {
			continue
		}
		if doctorOptionalIdle(key, capItem.Status, readiness.ReceiveMode) {
			continue
		}
		totalEvaluated++
		switch capItem.Status {
		case "ready":
			readyCount++
		case "action_required", "revoked", "failed", "error":
			failingCaps = append(failingCaps, key)
		default:
			degradedCaps = append(degradedCaps, key)
		}
	}
	layer5Status := "ready"
	if len(failingCaps) > 0 {
		layer5Status = "action_required"
	} else if len(degradedCaps) > 0 {
		if readyCount == 0 {
			layer5Status = "not_configured"
		} else {
			layer5Status = "degraded"
		}
	} else if totalEvaluated == 0 || readyCount == 0 {
		layer5Status = "not_configured"
	}
	layer5Evidence := "核心业务能力就绪项：" + strconv.Itoa(readyCount) + " / " + strconv.Itoa(totalEvaluated) + " 项（按需可选能力未计入异常）"
	layer5Fail := ""
	if len(failingCaps) > 0 {
		layer5Fail = "需确认能力：" + strings.Join(failingCaps, ", ")
	} else if len(degradedCaps) > 0 {
		layer5Fail = "未完全就绪能力：" + strings.Join(degradedCaps, ", ")
	}

	autoLoginCfg, autoLoginErr := st.GetAccountAutoLoginConfig(ctx, id)
	hasSavedAutoPassword := autoLoginErr == nil && autoLoginCfg.Enabled && strings.TrimSpace(autoLoginCfg.CredentialsCiphertext) != ""
	localChannelReady := localStatus.LocalCodeEligible || readiness.HMEConnection.LocalDeviceReady
	layer6Status := "healthy"
	layer6Evidence := "GSA 子服务令牌免密自动续期运行中；已配置本机安全码与恢复凭据（旧版网页保活已按需休眠）"
	if nativeErr != nil && !errors.Is(nativeErr, sql.ErrNoRows) && !errors.Is(nativeErr, store.ErrNotFound) {
		layer6Status = "degraded"
		layer6Evidence = "读取原生主会话状态异常"
	} else if nativeSess.Status != "authenticated" {
		layer6Status = "warning"
		layer6Evidence = "当前原生主会话未处于活跃认证态，首次验证后启用分层恢复"
	} else if !localChannelReady {
		layer6Status = "warning"
		layer6Evidence = "支持 GSA 子服务令牌免密刷新；待本机受信任推送设备就绪后解锁免人工主会话恢复"
	} else if !hasSavedAutoPassword {
		layer6Status = "ready"
		layer6Evidence = "GSA 子服务令牌免密自动续期已就绪；如需在极端主会话吊销时免人工重登，可保存主号登录密码"
	}
	var nativeObserved *time.Time
	if nativeErr == nil && !nativeSess.UpdatedAt.IsZero() {
		t := nativeSess.UpdatedAt
		nativeObserved = &t
	}

	layers := []doctorEvidenceLayerDTO{
		{
			Key:        "identity_stability",
			Label:      "身份稳定",
			Status:     layer1Status,
			Evidence:   layer1Evidence,
			Source:     "device_generations / apple_native_devices",
			ObservedAt: formatOptionalTime(genTime),
		},
		{
			Key:           "registration",
			Label:         "注册成功",
			Status:        layer2Status,
			Evidence:      layer2Evidence,
			Source:        "apple_aps_devices",
			ObservedAt:    formatOptionalTime(apsDevice.LastConnectedAt),
			FailureReason: layer2Fail,
		},
		{
			Key:           "device_match",
			Label:         "设备可定位",
			Status:        layer3Status,
			Evidence:      layer3Evidence,
			Source:        "trusted_device_matcher",
			ObservedAt:    formatOptionalTime(devCap.LastSuccessAt),
			FailureReason: devCap.LastErrorMessage,
		},
		{
			Key:        "trusted_2fa",
			Label:      "受信任能力有效",
			Status:     layer4Status,
			Evidence:   layer4Evidence,
			Source:     "audit_logs (apple_device_code / apple_aps_respond)",
			ObservedAt: formatOptionalTime(layer4Observed),
		},
		{
			Key:           "service_readiness",
			Label:         "生态服务可用",
			Status:        layer5Status,
			Evidence:      layer5Evidence,
			Source:        "capability_sessions",
			ObservedAt:    formatOptionalTime(readiness.Capabilities["gsa_native"].LastSuccessAt),
			FailureReason: layer5Fail,
		},
		{
			Key:        "recovery_resilience",
			Label:      "长期恢复稳定",
			Status:     layer6Status,
			Evidence:   layer6Evidence,
			Source:     "apple_native_sessions",
			ObservedAt: formatOptionalTime(nativeObserved),
		},
	}

	goals := []doctorGoalDTO{
		{Key: "prepare_hme", Label: "准备创建邮箱", Status: readiness.HMEConnection.State, Summary: "校验并连通原生 HME 或备用目录连接"},
		{Key: "restore_mail", Label: "恢复邮件接收", Status: readiness.Capabilities["mail_receiver"].Status, Summary: "校验邮件接收通道并触发一次增量拉取"},
		{Key: "prepare_family", Label: "准备家庭共享", Status: readiness.Capabilities["family"].Status, Summary: "校验原生会话与家庭共享只读快照"},
		{Key: "connect_store", Label: "连接订阅查询", Status: readiness.Capabilities["store"].Status, Summary: "使用已存凭据与本机安全码建立只读 Store 会话（不扣费）"},
	}

	overallStatus := readiness.LifecycleState
	for _, l := range layers {
		switch l.Status {
		case "action_required", "revoked", "failed", "error":
			overallStatus = "action_required"
		case "degraded", "expired", "warning", "not_configured":
			if overallStatus == "ready" || overallStatus == "" {
				overallStatus = "degraded"
			}
		}
	}
	if len(conflicts) > 0 && overallStatus == "ready" {
		overallStatus = "degraded"
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	return gin.H{
		"account_id":     id,
		"overall_status": overallStatus,
		"device": gin.H{
			"generation_no":          readiness.DeviceGeneration,
			"identity_version":       identityVersion,
			"identity_frozen":        hasActiveGen || hasNativeDevice,
			"device_name":            profile.ModelIdentifier,
			"preset_id":              strings.TrimSpace(profile.PresetID),
			"icon_status":            iconStatus,
			"icon_advisory":          iconAdvisory,
			"registered_device_name": strings.TrimSpace(apsDevice.DeviceName),
			"display_label":          profile.ModelIdentifier,
			"product_type":           profile.ModelIdentifier,
			"os_version":             profile.OSVersion,
			"os_build":               profile.OSBuild,
			"masked_serial":          maskSerialNumber(secrets.SerialNumber),
			"device_registered":      hasAPSDevice && apsDevice.DeviceRegistered,
			"has_device_token":       nativeStatus.HasDeviceToken,
		},
		"service_route": gin.H{
			"account_region":     strings.ToUpper(region),
			"service_partition":  partition,
			"language":           language,
			"timezone":           timezone,
			"proxy_isolated":     proxyDTO.Enabled && proxyDTO.Configured,
			"egress_key":         map[bool]string{true: "per-account-proxy", false: "default"}[proxyDTO.Enabled],
			"persona_consistent": len(conflicts) == 0,
			"conflicts":          conflicts,
		},
		"layers":     layers,
		"goals":      goals,
		"advisories": advisories,
		"checked_at": nowStr,
	}, nil
}

func goalDiagnosticCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, applefamily.ErrAPSNotConfigured):
		return "APS_NOT_CONFIGURED"
	case errors.Is(err, applefamily.ErrAccountUnavailable):
		return "ACCOUNT_UNAVAILABLE"
	default:
		return "ACTION_REQUIRED"
	}
}

func (s *Server) adminTriggerAccountGoal(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	goal := strings.TrimSpace(c.Param("goal"))

	switch goal {
	case "prepare_hme", "prepare_family":
		if !s.adminAPIRequireAccountPermission(c, id, adminPermissionWriteHMEFamily) ||
			!s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
			return
		}
	case "restore_mail":
		// Aligns with POST /sync (requires both manage_account and manage_keys);
		// APS socket connect additionally runs only when the caller holds approve_signin.
		if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) ||
			!s.adminAPIRequireAccountPermission(c, id, adminPermissionManageKeys) {
			return
		}
	case "connect_store":
		// Exact parity with formal Store session entry: requires manage_billing AND approve_signin when using local code.
		if !s.adminAPIRequireStoreLoginOptions(c, id, true) {
			return
		}
	default:
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "未知的目标操作类型")
		return
	}

	ctx := c.Request.Context()
	adminID := mustSession(c).AdminID

	status := "completed"
	reasonCode := ""
	message := "目标检查与恢复已完成"
	var steps []gin.H

	switch goal {
	case "prepare_hme":
		if err := s.familyService.EnsureNativeSession(ctx, id); err != nil {
			steps = append(steps, gin.H{"step": "ensure_native_session", "status": "fallback", "detail": goalDiagnosticCode(err)})
			if svc, ok := s.hmeSyncSnapshot().(hmeConnectionService); ok {
				reconnectCtx, allowed := s.adminHMEReconnectContext(c, id)
				if !allowed {
					return
				}
				connState, hErr := svc.RequestHMEConnection(reconnectCtx, adminID, id, domain.HMEIntentCreate)
				if hErr != nil {
					status = "action_required"
					reasonCode = goalDiagnosticCode(hErr)
					message = "需要完成一次登录验证以激活隐藏邮箱创建能力"
					steps = append(steps, gin.H{"step": "request_hme_connection", "status": "failed", "detail": reasonCode})
				} else if connState.State == "ready" {
					status = "completed"
					message = "隐藏邮箱连接已恢复就绪"
					steps = append(steps, gin.H{"step": "request_hme_connection", "status": "completed"})
				} else if connState.RequiredAction != nil {
					status = "action_required"
					reasonCode = connState.RequiredAction.Code
					message = "需要完成一次安全验证以激活隐藏邮箱连接"
					steps = append(steps, gin.H{"step": "request_hme_connection", "status": "action_required", "detail": reasonCode})
				} else {
					status = "queued"
					reasonCode = connState.State
					message = "已提交隐藏邮箱连接恢复请求，请等待后台校验完成"
					steps = append(steps, gin.H{"step": "request_hme_connection", "status": connState.State})
				}
			} else {
				status = "action_required"
				reasonCode = goalDiagnosticCode(err)
				message = "原生会话需验证，请完成一次安全验证"
			}
		} else {
			steps = append(steps, gin.H{"step": "ensure_native_session", "status": "completed"})
			message = "隐藏邮箱原生创建与同步能力已就绪"
		}
	case "restore_mail":
		apsFailed := false
		snap, snapErr := s.adminAPIGrantSnapshot(c)
		canConnectAPS := snapErr == nil && snap.allows(id, adminPermissionApproveSignin)
		if canConnectAPS {
			var apsErr error
			if s.cfg.DeviceRuntimeMode == "remote" {
				apsErr = applefamily.ConnectRemoteRuntimeAPS(ctx, s.cfg.DeviceRuntimeURL, s.cfg.DeviceRuntimeToken, c.Request)
			} else {
				_, apsErr = s.familyService.ConnectAPS(ctx, id, adminID)
			}
			if apsErr != nil {
				apsFailed = true
				reasonCode = goalDiagnosticCode(apsErr)
				steps = append(steps, gin.H{"step": "connect_aps", "status": "warning", "detail": reasonCode})
			} else {
				steps = append(steps, gin.H{"step": "connect_aps", "status": "completed"})
			}
		} else {
			apsFailed = true
			steps = append(steps, gin.H{"step": "connect_aps", "status": "skipped", "detail": "approve_signin_not_granted"})
		}
		if s.sync == nil {
			status = "failed"
			if reasonCode == "" {
				reasonCode = "MAIL_SYNC_UNAVAILABLE"
			}
			message = "当前实例未启用邮件同步调度器"
			steps = append(steps, gin.H{"step": "trigger_mail_sync", "status": "failed", "detail": "sync_not_configured"})
		} else if syncErr := s.sync(id); syncErr != nil && !errors.Is(syncErr, syncer.ErrSyncPending) && !errors.Is(syncErr, syncer.ErrSyncQueued) {
			status = "failed"
			reasonCode = "MAIL_SYNC_FAILED"
			message = "触发邮件增量同步未成功"
			steps = append(steps, gin.H{"step": "trigger_mail_sync", "status": "failed"})
		} else if apsFailed {
			status = "queued"
			message = "已触发邮件增量同步（APS 实时通道暂未就绪，已回退轮询拉取）"
			steps = append(steps, gin.H{"step": "trigger_mail_sync", "status": "queued"})
		} else {
			status = "completed"
			message = "已连通 APS 推送通道并触发邮件增量同步"
			steps = append(steps, gin.H{"step": "trigger_mail_sync", "status": "completed"})
		}
	case "prepare_family":
		if _, err := s.familyService.GetFamilyStatus(ctx, id); err != nil {
			status = "action_required"
			reasonCode = goalDiagnosticCode(err)
			message = "家庭共享会话需重新验证"
			steps = append(steps, gin.H{"step": "get_family_status", "status": "action_required", "detail": reasonCode})
		} else {
			message = "家庭共享状态已同步就绪"
			steps = append(steps, gin.H{"step": "get_family_status", "status": "completed"})
		}
	case "connect_store":
		_, ch, err := s.familyService.StartStoreSessionWithOptions(ctx, id, adminID, nil, applefamily.StoreLoginOptions{
			UseSavedCredentials: true,
			UseLocalDeviceCode:  true,
		})
		if err != nil || ch != nil {
			status = "action_required"
			if err != nil {
				reasonCode = goalDiagnosticCode(err)
			} else {
				reasonCode = "STORE_CHALLENGE_REQUIRED"
			}
			message = "Store 会话需要提供登录密码或验证码确认（未发生任何扣费）"
			steps = append(steps, gin.H{"step": "start_store_session", "status": "action_required", "detail": reasonCode})
		} else {
			message = "App Store 只读订阅查询会话已连通"
			steps = append(steps, gin.H{"step": "start_store_session", "status": "completed"})
		}
	}

	readiness, _ := s.familyService.GetAccountReadiness(ctx, id)
	s.auditICloudPlus(c, id, "account_goal_"+goal, status)
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"account_id":  id,
		"goal":        goal,
		"status":      status,
		"reason_code": reasonCode,
		"steps":       steps,
		"message":     message,
		"readiness":   readiness,
	})
}
