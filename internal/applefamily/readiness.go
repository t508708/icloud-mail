package applefamily

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

type AccountReadiness struct {
	AccountLocked    bool                           `json:"account_locked"`
	RiskState        string                         `json:"risk_state"`
	RiskReasonCode   string                         `json:"risk_reason_code"`
	RiskReasonDetail string                         `json:"risk_reason_detail"`
	AccountID        int64                          `json:"account_id"`
	AppleLoginID     string                         `json:"apple_login_id"`
	ReceiveMode      string                         `json:"receive_mode"`
	LifecycleState   string                         `json:"lifecycle_state"`
	DeviceGeneration int                            `json:"device_generation"`
	ProfileRevision  int                            `json:"profile_revision"`
	Capabilities     map[string]CapabilityReadiness `json:"capabilities"`
	RepairPlan       []RepairPlan                   `json:"repair_plan"`
	HMEConnection    domain.HMEConnectionInfo       `json:"hme_connection"`
	webmailNeeded    bool
}

type CapabilityReadiness struct {
	Detail           string     `json:"detail,omitempty"`
	Status           string     `json:"status"`
	LastSuccessAt    *time.Time `json:"last_success_at"`
	LastErrorCode    string     `json:"last_error_code"`
	LastErrorMessage string     `json:"last_error_message"`
}

type RepairPlan struct {
	ID          string   `json:"id"`
	Capability  string   `json:"capability"`
	Severity    string   `json:"severity"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	ActionKey   string   `json:"action_key"`
	Restores    []string `json:"restores"`
}

type readinessWebRepository interface {
	GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error)
	GetAppleAccountSession(context.Context, int64) (domain.AppleWebSession, error)
}

func readinessMissing(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound)
}

func readinessTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	value = value.UTC()
	return &value
}

func readinessLatest(values ...*time.Time) *time.Time {
	var latest time.Time
	for _, value := range values {
		if value != nil && value.After(latest) {
			latest = *value
		}
	}
	return readinessTime(latest)
}

func readinessRequired(code, message string) CapabilityReadiness {
	return CapabilityReadiness{Status: "action_required", LastErrorCode: code, LastErrorMessage: message}
}

// GetAccountReadiness derives and saves readiness from local credential material.
func (s *Service) GetAccountReadiness(ctx context.Context, accountID int64) (AccountReadiness, error) {
	var result AccountReadiness
	risk, riskErr := s.AccountRiskState(ctx, accountID)
	if riskErr != nil {
		return result, riskErr
	}
	if risk.State == domain.RiskStateFrozenLocked {
		result = AccountReadiness{AccountID: accountID, AccountLocked: true, RiskState: risk.State, RiskReasonCode: risk.ReasonCode, RiskReasonDetail: risk.ReasonDetail, LifecycleState: "locked", RepairPlan: []RepairPlan{}, Capabilities: map[string]CapabilityReadiness{}, HMEConnection: domain.LockedHMEConnection(accountID)}
		result.ReceiveMode = domain.ReceiveModeNone
		for _, key := range readinessCapabilities {
			result.Capabilities[key] = CapabilityReadiness{Status: "locked", Detail: domain.LockedAccountMessage, LastErrorCode: "APPLE_ACCOUNT_LOCKED", LastErrorMessage: domain.LockedAccountMessage}
		}
		return result, nil
	}
	// The connection reader also takes the account lock.
	var connection *domain.HMEConnectionInfo
	if reader, ok := s.forwarding.(interface {
		GetHMEConnection(context.Context, int64) (domain.HMEConnectionInfo, error)
	}); ok {
		info, err := reader.GetHMEConnection(ctx, accountID)
		if err != nil {
			return AccountReadiness{}, err
		}
		connection = &info
	}
	err := s.withAccountLock(ctx, accountID, func() error {
		repo, ok := s.repo.(deviceFirstRepository)
		if !ok {
			return ErrAccountUnavailable
		}
		webRepo, ok := s.repo.(readinessWebRepository)
		if !ok {
			return ErrAccountUnavailable
		}
		account, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		device, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		native, err := s.repo.GetNativeSession(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		commerce, err := s.repo.GetAppleStoreSession(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		web, err := webRepo.GetAppleWebSession(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		managed, err := webRepo.GetAppleAccountSession(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		if err != nil || generation.Status != "active" {
			generation = store.DeviceGeneration{}
		}
		sessions, err := repo.ListCapabilitySessions(ctx, accountID)
		if err != nil {
			return err
		}
		result = s.deriveAccountReadiness(account, device, native, aps, commerce, web, managed, generation)
		if account.AccountRole == domain.AccountRoleMember {
			for _, name := range []string{"store", "icloud_plus"} {
				result.Capabilities[name] = CapabilityReadiness{Status: "standby"}
			}
		}
		for _, row := range sessions {
			capability, exists := result.Capabilities[row.Capability]
			if !exists || row.AccountID != accountID || row.DeviceGeneration != result.DeviceGeneration {
				continue
			}
			observedSuccess := capability.LastSuccessAt
			capability.LastSuccessAt = readinessLatest(observedSuccess, readinessTime(row.LastSuccessAt))
			// On-demand Store/Plus channels derive directly from live commerce/native state;
			// stale persisted backoff or session-required projections must not override standby.
			if row.Capability == "store" || row.Capability == "icloud_plus" {
				result.Capabilities[row.Capability] = capability
				continue
			}
			if (row.Capability == "account_web" || row.Capability == "icloud_web") && row.Status == "revoked" &&
				(capability.Status != "ready" || observedSuccess == nil || !observedSuccess.After(row.UpdatedAt)) {
				capability.Status, capability.LastErrorCode, capability.LastErrorMessage = row.Status, row.LastErrorCode, row.LastErrorMessage
			}
			if capability.Status == "not_configured" && (capability.LastSuccessAt != nil || row.Status == "action_required" || row.Status == "standby") {
				switch row.Capability {
				case "icloud_web":
					capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "action_required", "ICLOUD_WEB_SESSION_REQUIRED", "需要登录 iCloud Web 并启用隐藏邮件地址服务"
				case "account_web":
					capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "action_required", "ACCOUNT_WEB_SESSION_REQUIRED", "需要重新登录 Apple 账户管理会话"
				}
			}
			// A saved success cannot replace missing or expired credential material.
			if capability.Status == "ready" && (observedSuccess == nil || !observedSuccess.After(row.UpdatedAt)) {
				switch row.Status {
				case "refreshing", "backoff", "action_required", "revoked":
					capability.Status = row.Status
					capability.LastErrorCode = row.LastErrorCode
					capability.LastErrorMessage = row.LastErrorMessage
				}
			}
			result.Capabilities[row.Capability] = capability
		}
		if account.AccountRole == domain.AccountRoleMember {
			for _, name := range []string{"store", "icloud_plus"} {
				result.Capabilities[name] = CapabilityReadiness{Status: "standby"}
			}
		}
		failure, err := s.storeAutoFailure(ctx, accountID, commerce, true)
		if err != nil {
			return err
		}
		if account.AccountRole != domain.AccountRoleMember && failure != nil && commerce.Status != "authenticated" {
			if status, message := storeFailureStatus(failure.Code); status == "action_required" {
				for _, name := range []string{"store", "icloud_plus"} {
					capability := result.Capabilities[name]
					capability.Status, capability.LastErrorCode, capability.LastErrorMessage = status, failure.Code, message
					result.Capabilities[name] = capability
				}
			}
		}
		// A newer saved failure also invalidates capabilities that use that session.
		if result.Capabilities["gsa_native"].Status != "ready" {
			for _, name := range []string{"family", "icloud_plus"} {
				capability := result.Capabilities[name]
				if capability.Status == "ready" {
					failure := readinessRequired("NATIVE_AUTH_REQUIRED", "需要先恢复原生 Apple 会话")
					failure.LastSuccessAt = capability.LastSuccessAt
					result.Capabilities[name] = failure
				}
			}
		}
		if account.ReceiverID != nil {
			if receivers, ok := s.repo.(interface {
				GetMailReceiver(context.Context, int64) (store.MailReceiver, error)
			}); ok {
				receiver, err := receivers.GetMailReceiver(ctx, *account.ReceiverID)
				if err != nil {
					return err
				}
				if !receiver.Enabled {
					result.Capabilities["mail_receiver"] = readinessRequired("RECEIVER_DISABLED", "收件器已停用，可启用后继续收件")
				}
			}
		}
		if connection != nil {
			result.HMEConnection = *connection
		}
		result.applyOptionalWebStandby()
		result.finishReadiness(account.Enabled, device.DeviceCiphertext != "")
		if connection != nil {
			result.applyHMEConnection(*connection)
		}
		s.fillReadyCommerceSuccess(result.Capabilities, commerce.UpdatedAt)
		return s.persistReadiness(ctx, accountID, result.DeviceGeneration, result.Capabilities, sessions)
	})
	if err != nil {
		return AccountReadiness{}, err
	}
	result.RiskState, result.RiskReasonCode, result.RiskReasonDetail = risk.State, risk.ReasonCode, risk.ReasonDetail
	return result, nil
}

// Fill only missing times after saved failures have been applied. A local
// readiness read must not turn a newer failed session back into a ready one.
func (s *Service) fillReadyCommerceSuccess(capabilities map[string]CapabilityReadiness, storeUpdatedAt time.Time) {
	for _, name := range []string{"store", "icloud_plus"} {
		capability, exists := capabilities[name]
		if !exists || capability.Status != "ready" || capability.LastSuccessAt != nil && !capability.LastSuccessAt.IsZero() {
			continue
		}
		for _, candidate := range []*time.Time{capabilities["gsa_native"].LastSuccessAt, readinessTime(storeUpdatedAt), capabilities["store"].LastSuccessAt, readinessTime(s.now())} {
			if candidate != nil && !candidate.IsZero() {
				value := candidate.UTC()
				capability.LastSuccessAt = &value
				break
			}
		}
		capabilities[name] = capability
	}
}

var readinessCapabilities = [...]string{"device_aps", "gsa_native", "family", "icloud_plus", "store", "account_web", "icloud_web", "mail_receiver"}

func (s *Service) deriveAccountReadiness(account domain.Account, device domain.NativeDevice, native domain.NativeSession,
	aps store.AppleAPSDevice, commerce store.AppleStoreSession, web, managed domain.AppleWebSession, generation store.DeviceGeneration) AccountReadiness {
	result := AccountReadiness{AccountID: account.ID, AppleLoginID: accountAppleLoginID(account),
		ReceiveMode: domain.NormalizeReceiveMode(account.ReceiveMode), DeviceGeneration: generation.GenerationNo,
		ProfileRevision: generation.ProfileRevision, Capabilities: make(map[string]CapabilityReadiness, 8), RepairPlan: []RepairPlan{},
		HMEConnection: domain.HMEConnectionInfo{AccountID: account.ID, State: "not_configured"}}
	caps := result.Capabilities
	for _, name := range readinessCapabilities {
		caps[name] = CapabilityReadiness{Status: "not_configured"}
	}
	if account.AccountRole == domain.AccountRoleMember {
		caps["store"] = CapabilityReadiness{Status: "standby"}
		caps["icloud_plus"] = CapabilityReadiness{Status: "standby"}
	}

	var identity domain.NativeDeviceSecrets
	deviceReady := false
	if device.DeviceCiphertext != "" && s.cipher != nil {
		var err error
		identity, err = s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, accountAppleLoginID(account))
		deviceReady = err == nil && device.Provisioned
		if deviceReady {
			_, err = deviceIdentifier(identity.IdentifierB64)
			deviceReady = err == nil
		}
	}
	if device.DeviceCiphertext != "" {
		capability := readinessRequired("APS_CREDENTIAL_REQUIRED", "设备需要有效的 APS 凭据和连接")
		switch {
		case !deviceReady:
			capability = readinessRequired("DEVICE_PROFILE_REQUIRED", "设备身份需要重新准备")
		case generation.GenerationNo > 0 && (generation.DeviceIDHash != device.DeviceIDHash || generation.EncryptedBundle == ""):
			capability = readinessRequired("DEVICE_SNAPSHOT_REQUIRED", "当前设备与已保存的设备代次不一致，需要恢复设备快照")
		case !aps.CertNotAfter.After(s.now()):
			capability = readinessRequired("APS_CREDENTIAL_EXPIRED", "APS 凭据缺失或已到期")
		case !aps.Enabled:
			capability = readinessRequired("APS_DISABLED", "需要启用 APS 连接")
		case aps.Ciphertext != "" && (aps.State == "connecting" || aps.State == "connected" && aps.DeviceRegistered) && s.cipher != nil:
			secrets, err := s.cipher.DecryptAppleAPS(account.ID, aps.Ciphertext)
			token, tokenErr := apsTokenFromHex(secrets.PushTokenHex)
			hasToken := tokenErr == nil && len(token) == 32
			clear(token)
			if err == nil && hasToken {
				key := []byte(secrets.PrivateKeyPEM)
				_, credentialErr := applenative.ParseAPSCredentials([]byte(secrets.CertificatePEM), key, s.now())
				clear(key)
				if credentialErr == nil {
					switch {
					case aps.State == "connected":
						capability = CapabilityReadiness{Status: "ready", LastSuccessAt: readinessLatest(aps.LastConnectedAt, aps.LastRegisteredAt)}
					case strings.TrimSpace(aps.LastError) == "" || aps.LastError == "Apple 推送连接中断，正在自动重连":
						capability = CapabilityReadiness{Status: "refreshing", LastSuccessAt: readinessLatest(aps.LastConnectedAt, aps.LastRegisteredAt)}
					}
				}
			}
		}
		caps["device_aps"] = capability
	}

	var secrets domain.NativeSessionSecrets
	nativeReady := false
	if native.Status != "" {
		capability := readinessRequired("NATIVE_AUTH_REQUIRED", "需要重新建立原生 Apple 会话")
		if native.LastErrorCode != "" {
			capability.LastErrorCode = native.LastErrorCode
		}
		capability.LastSuccessAt = readinessLatest(native.LastValidatedAt, native.AuthenticatedAt)
		if native.Status == "authenticated" && native.HasMMEToken && deviceReady && s.cipher != nil &&
			strings.EqualFold(native.AppleID, result.AppleLoginID) {
			var err error
			secrets, err = s.cipher.DecryptNativeSession(account.ID, native.SessionCiphertext, accountAppleLoginID(account))
			nativeReady = err == nil && strings.EqualFold(secrets.AppleID, result.AppleLoginID)
			if nativeReady {
				capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "ready", "", ""
			}
		}
		caps["gsa_native"] = capability
	}
	if native.Status != "" {
		caps["family"] = readinessRequired("FAMILY_SESSION_REQUIRED", "需要带有家庭服务凭据的原生会话")
		if nativeReady && native.HasFamilyToken && secrets.GSTokens[applenative.TokenFamily] != "" && secrets.GSTokens[applenative.TokenICloud] != "" {
			caps["family"] = CapabilityReadiness{Status: "ready", LastSuccessAt: caps["gsa_native"].LastSuccessAt}
		}
	}
	var storeDSID string
	if account.AccountRole != domain.AccountRoleMember && (commerce.Status != "" || nativeReady) {
		capability := CapabilityReadiness{Status: "standby"}
		if commerce.LastErrorCode != "" {
			if failureStatus, failureMessage := storeFailureStatus(commerce.LastErrorCode); failureStatus == "action_required" {
				capability.Status, capability.LastErrorCode, capability.LastErrorMessage = failureStatus, commerce.LastErrorCode, failureMessage
			}
		}
		if commerce.Status == "authenticated" && strings.EqualFold(commerce.AppleID, result.AppleLoginID) && s.cipher != nil {
			if storeSecrets, err := s.cipher.DecryptAppleStoreSession(account.ID, commerce.Ciphertext, accountAppleLoginID(account)); err == nil {
				storeDSID = storeSecrets.DSID
				capability = CapabilityReadiness{Status: "ready", LastSuccessAt: readinessTime(commerce.UpdatedAt)}
			}
		}
		caps["store"] = capability
	}
	if account.AccountRole != domain.AccountRoleMember && (commerce.Status != "" || nativeReady) {
		caps["icloud_plus"] = CapabilityReadiness{Status: "standby"}
		if nativeReady && caps["store"].Status == "ready" && secrets.DSID == storeDSID {
			caps["icloud_plus"] = CapabilityReadiness{Status: "ready", LastSuccessAt: readinessLatest(caps["gsa_native"].LastSuccessAt, caps["store"].LastSuccessAt)}
		}
	}

	webSession, webValid := s.readinessWebMaterial(account, web, "icloud_web")
	webNow := s.now()
	if readinessWebConfigured(web, webSession, webValid, "icloud_web") {
		capability := readinessRequired("ICLOUD_WEB_SESSION_REQUIRED", "需要登录 iCloud Web 并启用隐藏邮件地址服务")
		capability.LastSuccessAt = readinessLatest(web.LastValidatedAt, readinessTime(webSession.ValidatedAt))
		if webValid && hmesync.HMEWebReady(web, webSession, webNow) {
			capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "ready", "", ""
		}
		caps["icloud_web"] = capability
	}
	managedSession, managedValid := s.readinessWebMaterial(account, managed, "account_web")
	accountSession := managedSession.Account
	managedConfigured := readinessWebConfigured(managed, managedSession, managedValid, "account_web")
	managedAuthenticated := managed.Authenticated
	managedMaterial := managed
	// Legacy installations retain the Account Web checkpoint inside the Web envelope.
	if accountSession == nil && managed.Ciphertext == "" && webValid {
		accountSession, managedValid = webSession.Account, true
		managedConfigured = managedConfigured || readinessWebConfigured(domain.AppleWebSession{}, webSession, true, "account_web")
		managedAuthenticated = web.Authenticated
		managedMaterial = web
	}
	if managedConfigured {
		capability := readinessRequired("ACCOUNT_WEB_SESSION_REQUIRED", "需要重新登录 Apple 账户管理会话")
		capability.LastSuccessAt = readinessLatest(managed.LastValidatedAt)
		if accountSession != nil {
			capability.LastSuccessAt = readinessLatest(managed.LastValidatedAt, readinessTime(accountSession.RefreshedAt), readinessTime(accountSession.AuthenticatedAt))
		}
		if managedValid && managedAuthenticated && accountSession != nil && accountSession.Verification == nil && strings.EqualFold(accountSession.AppleID, result.AppleLoginID) &&
			!accountSession.RefreshRejected && !readinessWebRejected(managedMaterial) && readinessAccountWebFresh(managedMaterial, accountSession, s.now()) &&
			!accountSession.AuthenticatedAt.IsZero() && len(accountSession.Cookies) > 0 {
			capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "ready", "", ""
		}
		caps["account_web"] = capability
	}
	for name, material := range map[string]domain.AppleWebSession{"icloud_web": web, "account_web": managedMaterial} {
		if strings.EqualFold(strings.TrimSpace(material.RefreshState), "revoked") {
			capability := caps[name]
			capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "revoked", strings.ToUpper(name)+"_REVOKED", "网页会话已吊销"
			caps[name] = capability
		}
	}
	if result.ReceiveMode != domain.ReceiveModeNone {
		capability := readinessRequired("RECEIVE_CONFIGURATION_REQUIRED", "需要配置收件方式并完成一次收件")
		configured := false
		webmailReady := webValid && hmesync.ICloudWebSessionReady(web, webSession, webNow) && webSession.MailGatewayURL != "" &&
			!(strings.HasPrefix(account.LastSyncError, "WEB_MAIL_AUTH_REQUIRED") && account.LastSyncedAt != nil && (web.LastValidatedAt == nil || !web.LastValidatedAt.After(*account.LastSyncedAt)))
		isICloudMailboxAccount := domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeICloud &&
			(result.ReceiveMode == domain.ReceiveModeNative ||
				(result.ReceiveMode == domain.ReceiveModeIMAP &&
					(strings.HasSuffix(strings.ToLower(strings.TrimSpace(account.IMAPHost)), ".me.com") ||
						strings.HasSuffix(strings.ToLower(strings.TrimSpace(account.IMAPHost)), ".icloud.com"))))
		hasKnownICloudAddress := isAppleICloudMailboxAddress(account.Email) ||
			isAppleICloudMailboxAddress(account.AppleLoginID) ||
			isAppleICloudMailboxAddress(secrets.ServiceDataURLs["nativeICloudAlias"]) ||
			isAppleICloudMailboxAddress(secrets.ServiceDataURLs["mailPrimaryEmail"])
		icloudMailSetupNeeded := isICloudMailboxAccount && nativeReady &&
			(secrets.ServiceDataURLs["nativeTermsUpdateNeeded"] == "true" ||
				(secrets.ServiceDataURLs["mailAvailable"] == "false" && !hasKnownICloudAddress))
		nativeFallbackToWebmail := result.ReceiveMode == domain.ReceiveModeNative && !icloudMailSetupNeeded &&
			(strings.HasPrefix(account.LastSyncError, "WEB_MAIL_AUTH_REQUIRED") ||
				(nativeReady && secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] != "" &&
					secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] == domain.NativeMailCredentialDigest(accountAppleLoginID(account), secrets)))
		result.webmailNeeded = nativeFallbackToWebmail
		switch result.ReceiveMode {
		case domain.ReceiveModeIMAP:
			if icloudMailSetupNeeded {
				configured = false
			} else {
				configured = account.IMAPHost != "" && account.IMAPPort > 0 && account.PasswordCiphertext != ""
			}
		case domain.ReceiveModeWebmail:
			configured = webmailReady
		case domain.ReceiveModeNative:
			if icloudMailSetupNeeded {
				configured = false
			} else if nativeFallbackToWebmail {
				configured = webmailReady
			} else {
				configured = nativeReady && secrets.DSID != "" && secrets.MMEAuthToken != ""
			}
		}
		if icloudMailSetupNeeded {
			capability = readinessRequired("ICLOUD_MAIL_SETUP_REQUIRED", "该账号尚未激活并创建 @icloud.com 邮箱，请先完成 iCloud 激活与邮箱设置")
		} else if configured && result.ReceiveMode == domain.ReceiveModeNative && !nativeFallbackToWebmail && account.LastSyncStatus != domain.SyncStatusError {
			capability = CapabilityReadiness{Status: "ready", LastSuccessAt: readinessLatest(account.LastSyncedAt, native.LastValidatedAt, native.AuthenticatedAt)}
		} else if configured && account.LastSyncStatus == domain.SyncStatusOK && readinessLatest(account.LastSyncedAt) != nil {
			capability = CapabilityReadiness{Status: "ready", LastSuccessAt: readinessLatest(account.LastSyncedAt)}
		} else if configured && account.LastSyncStatus != domain.SyncStatusError {
			capability = CapabilityReadiness{Status: "refreshing", LastErrorCode: "RECEIVER_PENDING", LastErrorMessage: "等待首次成功收件"}
		} else if nativeFallbackToWebmail && !webmailReady {
			capability = readinessRequired("WEB_MAIL_AUTH_REQUIRED", "网页收件登录待恢复，请重新连接 iCloud Web 目录")
		} else if configured {
			capability = readinessRequired("RECEIVER_FAILED", "最近一次收件失败，需要恢复收件连接")
		}
		caps["mail_receiver"] = capability
	}
	return result
}

const readinessWebTTL = 72 * time.Hour

func readinessWebRejected(row domain.AppleWebSession) bool {
	switch strings.ToLower(strings.TrimSpace(row.RefreshState)) {
	case "revoked", "rejected", "refresh_rejected":
		return true
	}
	return false
}

func readinessWebRecent(now time.Time, values ...*time.Time) bool {
	last := readinessLatest(values...)
	return last != nil && !last.After(now) && now.Before(last.Add(readinessWebTTL))
}

func readinessAccountWebFresh(row domain.AppleWebSession, session *apple.AccountSession, now time.Time) bool {
	if !session.ExpiresAt.IsZero() {
		return session.ExpiresAt.After(now)
	}
	return readinessWebRecent(now, row.LastValidatedAt, readinessTime(session.RefreshedAt), readinessTime(session.AuthenticatedAt))
}

func (r *AccountReadiness) webmailRequired() bool {
	return r.webmailNeeded || r.ReceiveMode == domain.ReceiveModeWebmail || r.Capabilities["mail_receiver"].LastErrorCode == "WEB_MAIL_AUTH_REQUIRED" ||
		r.HMEConnection.RequiredAction != nil && r.HMEConnection.RequiredAction.Code == "webmail_auth_required"
}

func (r *AccountReadiness) applyOptionalWebStandby() {
	if r.Capabilities["gsa_native"].Status != "ready" {
		return
	}
	for _, name := range []string{"account_web", "icloud_web"} {
		capability := r.Capabilities[name]
		if name == "icloud_web" && r.webmailRequired() {
			continue
		}
		if capability.Status == "action_required" {
			capability.Status, capability.LastErrorCode, capability.LastErrorMessage = "standby", "", ""
			r.Capabilities[name] = capability
		}
	}
}

func (r *AccountReadiness) applyHMEConnection(connection domain.HMEConnectionInfo) {
	r.HMEConnection = connection
	quiet := connection.AutoConnectCapable || connection.Operations.Sync || connection.Operations.Create
	steps := make([]RepairPlan, 0, len(r.RepairPlan)+1)
	webmailNeeded := r.webmailRequired()
	for _, step := range r.RepairPlan {
		if step.Capability == "account_web" || step.Capability == "icloud_web" {
			capability := r.Capabilities[step.Capability]
			nativeManaged := connection.Channels.AppleNative.Status == "authenticated" &&
				(step.Capability == "account_web" || !webmailNeeded)
			webmailRequired := step.Capability == "icloud_web" && webmailNeeded
			if connection.RequiredAction != nil || nativeManaged || !webmailRequired && quiet && capability.Status == "not_configured" && capability.LastErrorCode == "" {
				continue
			}
		}
		steps = append(steps, step)
	}
	if connection.RequiredAction != nil && connection.RequiredAction.Code != "account_unavailable" {
		title := "连接 HME 服务"
		actionKey := "connect_hme"
		restores := []string{"account_web", "icloud_web"}
		if connection.RequiredAction.Code == "webmail_auth_required" {
			title = "恢复 iCloud Web 收件连接"
			actionKey = "login_icloud_web"
			restores = []string{"icloud_web", "mail_receiver"}
		}
		steps = append(steps, RepairPlan{ID: actionKey, Capability: "hme_connection", Severity: "warning", Title: title,
			Description: connection.RequiredAction.Message, ActionKey: actionKey, Restores: restores})
		if r.LifecycleState == "operational" {
			r.LifecycleState = "action_required"
		}
	}
	r.RepairPlan = steps
}

func (s *Service) readinessWebMaterial(account domain.Account, row domain.AppleWebSession, channel string) (apple.Session, bool) {
	if row.Ciphertext == "" || s.cipher == nil || !strings.EqualFold(row.AppleID, accountAppleLoginID(account)) {
		return apple.Session{}, false
	}
	raw, err := s.cipher.DecryptAppleSessionForAccount(account.ID, accountAppleLoginID(account), channel, row.Ciphertext)
	var session apple.Session
	if err != nil || json.Unmarshal([]byte(raw), &session) != nil || !strings.EqualFold(session.AppleID, row.AppleID) ||
		string(session.Region) != row.Region {
		return apple.Session{}, false
	}
	return session, true
}

func readinessWebConfigured(row domain.AppleWebSession, session apple.Session, valid bool, channel string) bool {
	if row.Authenticated || readinessLatest(row.LastValidatedAt) != nil || row.Ciphertext != "" && !valid {
		return true
	}
	if !valid {
		return false
	}
	// Browser trust alone may be retained after a background login failed.
	if channel == "icloud_web" {
		return !session.ValidatedAt.IsZero() || session.DSID != "" || session.HSAChallengeRequired || session.WebVerification != nil
	}
	return session.Account != nil && (!session.Account.AuthenticatedAt.IsZero() || !session.Account.RefreshedAt.IsZero() || session.Account.Verification != nil)
}

func (r *AccountReadiness) finishReadiness(enabled, hasDevice bool) {
	r.LifecycleState = "operational"
	switch {
	case !enabled:
		r.LifecycleState = "suspended"
	case !hasDevice && r.DeviceGeneration == 0 && r.Capabilities["gsa_native"].Status == "not_configured":
		r.LifecycleState = "draft"
	case r.Capabilities["gsa_native"].Status == "ready" && r.DeviceGeneration == 0:
		r.LifecycleState = "activating"
	case r.Capabilities["gsa_native"].Status == "ready" && r.DeviceGeneration > 0 && r.Capabilities["device_aps"].Status == "refreshing":
		r.LifecycleState = "activating"
	case r.Capabilities["device_aps"].Status != "ready" || r.Capabilities["gsa_native"].Status != "ready":
		r.LifecycleState = "action_required"
	}
	steps := []RepairPlan{
		{ID: "device_aps", Capability: "device_aps", Title: "恢复设备与 APS", Description: "恢复已保存的设备身份、APS 凭据和连接登记", ActionKey: "repair_device", Restores: []string{"device_aps"}},
		{ID: "gsa_native", Capability: "gsa_native", Title: "恢复原生会话", Description: "重新登录原生 Apple 会话，按提示处理验证请求", ActionKey: "login_native", Restores: []string{"gsa_native", "family", "icloud_plus"}},
		{ID: "family", Capability: "family", Title: "恢复家庭服务凭据", Description: "刷新带有家庭服务凭据的原生会话", ActionKey: "repair_native", Restores: []string{"family"}},
		{ID: "store", Capability: "store", Title: "登录 Store 商务会话", Description: "独立登录 Store，以启用 iCloud+ 商务功能", ActionKey: "login_store", Restores: []string{"store", "icloud_plus"}},
		{ID: "icloud_plus", Capability: "icloud_plus", Title: "恢复 iCloud+ 会话", Description: "恢复原生会话与 Store 商务会话后重试", ActionKey: "repair_plus", Restores: []string{"icloud_plus"}},
		{ID: "account_web", Capability: "account_web", Title: "登录账户管理", Description: "建立独立的 Apple 账户管理会话", ActionKey: "login_account_web", Restores: []string{"account_web"}},
		{ID: "icloud_web", Capability: "icloud_web", Title: "登录 iCloud Web", Description: "建立 iCloud Web 会话并启用隐藏邮件地址服务", ActionKey: "login_icloud_web", Restores: []string{"icloud_web"}},
		{ID: "mail_receiver", Capability: "mail_receiver", Title: "配置邮件收件", Description: "选择 IMAP 或 iCloud Webmail 并配置收件连接", ActionKey: "configure_receive_mode", Restores: []string{"mail_receiver"}},
	}
	for _, step := range steps {
		if r.Capabilities["gsa_native"].Status == "ready" &&
			(step.Capability == "account_web" || step.Capability == "icloud_web" && !r.webmailRequired()) {
			continue
		}
		capability := r.Capabilities[step.Capability]
		if capability.Status == "ready" || capability.Status == "refreshing" || capability.Status == "standby" {
			continue
		}
		switch step.Capability {
		case "family":
			if r.Capabilities["gsa_native"].Status != "ready" {
				continue
			}
		case "icloud_plus":
			if r.Capabilities["gsa_native"].Status != "ready" || r.Capabilities["store"].Status != "ready" {
				continue
			}
		case "mail_receiver":
			if capability.LastErrorCode == "ICLOUD_MAIL_SETUP_REQUIRED" {
				step.ID = "setup_icloud_mail"
				step.Title = "激活并创建 @icloud.com 邮箱"
				step.Description = "第三方邮箱注册的 Apple ID 需先同意 iCloud 条款并创建 @icloud.com 邮箱，才能启用原生邮件收件与家庭转发。"
				step.ActionKey = "setup_icloud_mail"
			} else if r.ReceiveMode == domain.ReceiveModeNone {
				step.ID = "setup_mail_receiver"
				step.Title = "配置收件方式"
				step.Description = "当前未配置收件器，家庭与设备功能不受影响；如需收信可启用 Webmail 或配置 IMAP。"
			}
		}
		step.Severity = "warning"
		if capability.Status == "not_configured" {
			step.Severity = "info"
		}
		if capability.Status == "revoked" || step.Capability == "device_aps" || step.Capability == "gsa_native" {
			step.Severity = "error"
		}
		r.RepairPlan = append(r.RepairPlan, step)
	}
}
