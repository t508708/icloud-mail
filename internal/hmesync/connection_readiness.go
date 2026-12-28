package hmesync

import (
	"context"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type hmeConnectionSnapshot struct {
	info       domain.HMEConnectionInfo
	account    domain.Account
	config     domain.AccountAutoLoginConfig
	states     map[string]domain.AccountAutoLoginState
	actions    map[string]*domain.HMEConnectionAction
	providers  map[string]bool
	configured bool
}

// GetHMEConnection reads local sessions, device status and durable scheduling
// metadata. It performs no Apple requests and does not establish channel demand.
func (s *Service) GetHMEConnection(ctx context.Context, accountID int64) (domain.HMEConnectionInfo, error) {
	snapshot, err := s.readHMEConnection(ctx, accountID)
	return snapshot.info, err
}

func hmeRegion(region string) string {
	if strings.TrimSpace(region) == "" {
		return ""
	}
	value, err := normalizeRegion(apple.Region(region))
	if err != nil {
		return ""
	}
	return string(value)
}

func (s *Service) readHMEConnection(ctx context.Context, accountID int64) (hmeConnectionSnapshot, error) {
	if s.isAccountPermanentlyLocked(ctx, accountID) {
		return hmeConnectionSnapshot{info: domain.LockedHMEConnection(accountID)}, nil
	}
	x := hmeConnectionSnapshot{info: domain.HMEConnectionInfo{AccountID: accountID, State: "not_configured"},
		states: make(map[string]domain.AccountAutoLoginState), actions: make(map[string]*domain.HMEConnectionAction), providers: make(map[string]bool)}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return x, err
	}
	x.account = account
	native, nativeErr := s.nativeHMEDirectReady(ctx, accountID)
	nativeExpired := errors.Is(nativeErr, ErrSessionExpired)
	if nativeErr != nil && !nativeExpired {
		return x, nativeErr
	}
	native = native && nativeErr == nil
	if native && s.nativeHMEBypassed(ctx, accountID) {
		native = false
	}
	if native {
		x.info.Channels.AppleNative.Status = StatusAuthenticated
	} else if nativeExpired {
		x.info.Channels.AppleNative.Status = StatusExpired
	} else {
		x.info.Channels.AppleNative.Status = "not_configured"
	}
	managed, err := s.GetAccountSession(ctx, accountID)
	if Code(err) == CodeAccountSessionExpired {
		managed, err = SessionInfo{Status: StatusExpired, Health: "login_required"}, nil
	}
	if err != nil {
		return x, err
	}
	web, err := s.GetSession(ctx, accountID)
	if err != nil {
		return x, err
	}
	// A retained browser-trust envelope has never established a Web session.
	// Keep it dormant rather than presenting it as a failed login.
	var webmail bool
	webRegionKnown := false
	webmailAuthPaused := false
	row, rowErr := s.repo.GetAppleWebSession(ctx, accountID)
	if rowErr != nil && !errors.Is(rowErr, store.ErrNotFound) {
		return x, rowErr
	}
	if rowErr == nil {
		webmailAuthPaused = strings.HasPrefix(account.LastSyncError, "WEB_MAIL_AUTH_REQUIRED") && account.LastSyncedAt != nil &&
			(row.LastValidatedAt == nil || !row.LastValidatedAt.After(*account.LastSyncedAt))
		material, decodeErr := s.decryptSessionForChannel(ctx, row, LocalCodePurposeICloudWeb)
		if decodeErr == nil {
			webRegionKnown = hmeRegion(string(material.Region)) != ""
			if !row.Authenticated && row.LastValidatedAt == nil && material.ValidatedAt.IsZero() && material.DSID == "" && !material.HSAChallengeRequired && material.WebVerification == nil {
				web.Status = StatusLoginRequired
			}
			webmail = web.Status == StatusAuthenticated && material.MailGatewayURL != "" && !webmailAuthPaused
		}
	}
	x.info.Channels.AppleAccount = domain.HMEAppleAccountConnection{Status: managed.Status, Region: hmeRegion(managed.Region), Health: managed.Health,
		LastRefreshedAt: cloneTime(managed.LastRefreshedAt), NextRefreshAt: cloneTime(managed.NextRefreshAt)}
	x.info.Channels.ICloudWeb = domain.HMEICloudWebConnection{Status: web.Status, Region: hmeRegion(web.Region), AuthenticatedAt: cloneTime(web.AuthenticatedAt)}
	accountReady, webReady := managed.Status == StatusAuthenticated, web.Status == StatusAuthenticated && !webmailAuthPaused
	if webmailAuthPaused && x.info.Channels.ICloudWeb.Status == StatusAuthenticated {
		x.info.Channels.ICloudWeb.Status = StatusExpired
	}
	if accountReady && managed.AppleID != "" && !sameEmail(managed.AppleID, account.LoginID()) {
		accountReady = false
		x.info.Channels.AppleAccount.Status = StatusExpired
	}
	if webReady && web.AppleID != "" && !sameEmail(web.AppleID, account.LoginID()) {
		webReady, webmail = false, false
		x.info.Channels.ICloudWeb.Status = StatusExpired
	}
	x.info.Operations = domain.HMEConnectionOperations{Sync: webReady || accountReady && s.supportsAccountHMEOperation(domain.HMEIntentSync),
		Create: webReady || accountReady && s.supportsAccountHMEOperation(domain.HMEIntentCreate),
		Manage: webReady, Webmail: webmail && webmailReceiveMode(account.ReceiveMode)}
	for _, candidate := range []struct {
		ready  bool
		region string
	}{{webReady, web.Region}, {accountReady, managed.Region}, {webRegionKnown, web.Region}} {
		if candidate.ready && hmeRegion(candidate.region) != "" {
			x.info.ResolvedRegion = hmeRegion(candidate.region)
			break
		}
	}
	if s.localCodeCoordinator != nil {
		status, err := s.localDeviceStatus(ctx, accountID)
		if err != nil {
			return x, err
		}
		x.info.LocalDeviceReady = status.LocalCodeEligible && s.trustedDeviceCodeContext != nil
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if ok {
		config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return x, err
		}
		x.config = config
		if x.info.ResolvedRegion == "" {
			x.info.ResolvedRegion = hmeRegion(config.Region)
		}
		if err == nil {
			for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
				state, err := repo.GetAccountAutoLoginState(ctx, accountID, channel)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return x, err
				}
				if err == nil && state.ConfigRevision == config.Revision {
					x.states[channel] = state
				}
			}
		}
		if s.hasAutomaticLoginCipher() && config.Enabled && config.CredentialsCiphertext != "" {
			credentials, err := s.decryptAccountAutoLogin(account, config.CredentialsCiphertext)
			if err == nil && strings.TrimSpace(credentials.Password) != "" && !credentials.DeviceOnboardPending {
				x.configured = true
				for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
					local, providerErr := s.chooseAutomaticCodeProvider(ctx, account, config, channel, credentials)
					x.providers[channel] = providerErr == nil && (local || autologincode.ValidateURL(credentials.CodeURL) == nil || autologincode.ValidateURL(credentials.FallbackCodeURL) == nil)
					if x.providers[channel] && s.requireAutomaticFirstLoginReady(ctx, accountID, channel) != nil {
						x.providers[channel] = false
					}
				}
			}
			credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
		}
	}
	x.info.AutoConnectCapable = account.Enabled && domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeICloud &&
		(x.providers[domain.AutoLoginChannelAppleAccount] || x.providers[domain.AutoLoginChannelICloudWeb])
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		x.info.Operations = domain.HMEConnectionOperations{}
		x.info.RequiredAction = &domain.HMEConnectionAction{Code: "account_unavailable", Message: "请启用 iCloud 主号后连接"}
		x.info.State = "action_required"
		return x, nil
	}
	connecting := false
	for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		ready := accountReady
		if channel == domain.AutoLoginChannelICloudWeb {
			ready = webReady
		}
		if ready {
			continue
		}
		state := x.states[channel]
		if state.Status == "needs_action" && !(state.LastErrorCode == codeAutoLoginNoProvider && x.providers[channel]) {
			x.actions[channel] = hmeAction(state.LastErrorCode)
			if x.info.RequiredAction == nil {
				x.info.RequiredAction = x.actions[channel]
			}
			if channel == domain.AutoLoginChannelAppleAccount {
				x.info.Channels.AppleAccount.Status, x.info.Channels.AppleAccount.Health = "action_required", "action_required"
			} else {
				x.info.Channels.ICloudWeb.Status = "action_required"
			}
			continue
		}
		if state.NextAttemptAt != nil && state.NextAttemptAt.After(s.now()) && state.Status != "logging_in" && state.Status != "waiting_code" {
			x.info.NextRetryAt = earliestConnectionTime(x.info.NextRetryAt, state.NextAttemptAt)
			if channel == domain.AutoLoginChannelAppleAccount {
				x.info.Channels.AppleAccount.Status = "retry_wait"
			} else {
				x.info.Channels.ICloudWeb.Status = "retry_wait"
			}
			continue
		}
		var pending bool
		if channel == domain.AutoLoginChannelICloudWeb {
			pending = hasUnsatisfiedChannelDemand(state, x.config.Revision, latestTimePtr(row.LastValidatedAt, web.AuthenticatedAt))
		} else {
			pending = s.channelDemandPending(ctx, x.config, channel, state, &managed)
		}
		if pending || state.Status == "logging_in" || state.Status == "waiting_code" {
			connecting = true
			if channel == domain.AutoLoginChannelAppleAccount {
				x.info.Channels.AppleAccount.Status = "connecting"
			} else {
				x.info.Channels.ICloudWeb.Status = "connecting"
			}
		}
	}
	if managed.NextRetryAt != nil && managed.NextRetryAt.After(s.now()) {
		x.info.NextRetryAt = earliestConnectionTime(x.info.NextRetryAt, managed.NextRetryAt)
	}
	switch {
	case accountReady && webReady:
		x.info.State = "ready"
	case accountReady || webReady:
		x.info.State = "partial"
	case x.info.RequiredAction != nil:
		x.info.State = "action_required"
	case connecting:
		x.info.State = "connecting"
	case x.info.NextRetryAt != nil:
		x.info.State = "retry_wait"
	case x.info.AutoConnectCapable:
		x.info.State = "connectable"
	}
	if native {
		x.info.LocalDeviceReady = true
		x.info.Operations.Sync, x.info.Operations.Create, x.info.Operations.Manage = true, true, true
		if webmailAuthPaused && domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeWebmail {
			x.info.State = "partial"
			if x.info.RequiredAction == nil {
				x.info.RequiredAction = &domain.HMEConnectionAction{Code: "webmail_auth_required", Message: "网页收件连接已过期，请重新连接 iCloud Web 目录"}
			}
		} else {
			x.info.State = "ready"
			x.info.RequiredAction, x.info.NextRetryAt = nil, nil
		}
	} else if nativeExpired && !accountReady && !webReady {
		x.info.State = "action_required"
		x.info.RequiredAction = &domain.HMEConnectionAction{Code: "native_auth", Message: "请恢复设备上的 Apple 登录"}
	}
	return x, nil
}

func earliestConnectionTime(current, candidate *time.Time) *time.Time {
	if candidate != nil && (current == nil || candidate.Before(*current)) {
		return cloneTime(candidate)
	}
	return current
}

func hmeAction(code string) *domain.HMEConnectionAction {
	action := &domain.HMEConnectionAction{Code: "connect_hme", Message: "请处理 Apple 登录提示后重新连接"}
	switch code {
	case "APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED":
		action.Code, action.Message = "terms_update", "请先在 Apple 官方页面接受更新后的条款，再重新连接"
	case "APPLE_ACCOUNT_REPAIR_REQUIRED":
		action.Code, action.Message = "account_repair", "请先在 Apple 官方页面完成账户信息处理，再重新连接"
	case CodeAccountLocked:
		action.Code, action.Message = "account_locked", "该 Apple ID 已被 Apple 安全锁定或限制登录，请先前往 iforgot.apple.com 或 appleid.apple.com 解锁后再重新连接"
	case CodeCredentialsInvalid, codeAutoLoginCredentials:
		action.Code, action.Message = "credentials_required", "请更新已保存的 Apple 登录密码后重新连接"
	case codeAutoLoginNoProvider, codeAutoLoginCodeService:
		action.Code, action.Message = "verification_provider_required", "请恢复本地受信任设备接码，或配置备用接码来源"
	case codeAutoLoginCodeURL:
		action.Code, action.Message = "verification_provider_required", "请更新已保存的接码来源"
	}
	return action
}
