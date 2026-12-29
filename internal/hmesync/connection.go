package hmesync

import (
	"context"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type hmeConnectionRequestMode uint8

const (
	hmeOperationDemand hmeConnectionRequestMode = iota
	hmeExplicitReconnect
)

type hmeConnectionDemandRepository interface {
	RequestAccountAutoLoginDemand(context.Context, int64, int64, []store.AccountAutoLoginDemand, time.Time) error
}

type autoLoginConfigUpdater interface {
	UpdateAccountAutoLoginConfig(context.Context, domain.AccountAutoLoginConfig) error
}

var (
	ErrHMEConnectionActionRequired = errors.New("HME connection requires action")
	ErrHMEConnectionRetryWait      = errors.New("HME connection is waiting to retry")
	ErrHMEConnectionIntentInvalid  = errors.New("invalid HME connection intent")
)

type hmeConfigRevisionKey struct{}

type hmeConfigAuthorization struct {
	revision   int64
	canApprove bool
}

// WithHMEConfigRevision binds a conditional authorization to the settings
// observed by the HTTP handler before acquiring the operation lock.
func WithHMEConfigRevision(ctx context.Context, revision int64, canApprove bool) context.Context {
	return context.WithValue(ctx, hmeConfigRevisionKey{}, hmeConfigAuthorization{revision: revision, canApprove: canApprove})
}

// RequestHMEConnection persists channel demand and wakes the existing account
// scheduler. Password and verification work stays in its sequential login flow.
func (s *Service) RequestHMEConnection(ctx context.Context, adminID, accountID int64, intent domain.HMEConnectionIntent) (domain.HMEConnectionInfo, error) {
	return s.requestHMEConnection(netproxy.WithManualEgress(ctx), adminID, accountID, intent, "", hmeExplicitReconnect)
}

const (
	explicitReconnectWaitTimeout  = 24 * time.Second
	explicitReconnectPollInterval = 350 * time.Millisecond
)

func isTermsUpdateProbeError(err error) bool {
	if err == nil {
		return false
	}
	if Code(err) == CodeAccountLocked ||
		Code(err) == CodeAccountRepairRequired ||
		errors.Is(err, apple.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrAccountRepairRequired) {
		return false
	}
	var appleErr *apple.Error
	if errors.As(err, &appleErr) && appleErr.AccountAction != nil {
		reason := strings.ToLower(strings.TrimSpace(appleErr.AccountAction.Reason))
		if reason != "" {
			return reason == "terms_update"
		}
	}
	return errors.Is(err, apple.ErrTermsRequired) || errors.Is(err, applenative.ErrICloudTermsStillPending)
}

func (s *Service) requestHMEConnection(ctx context.Context, adminID, accountID int64, intent domain.HMEConnectionIntent, requiredChannel string, mode hmeConnectionRequestMode) (domain.HMEConnectionInfo, error) {
	if s.isAccountPermanentlyLocked(ctx, accountID) {
		return domain.LockedHMEConnection(accountID), ErrHMEConnectionActionRequired
	}
	if !domain.ValidHMEConnectionIntent(intent) {
		return domain.HMEConnectionInfo{}, ErrHMEConnectionIntentInvalid
	}
	if mode == hmeExplicitReconnect && requiredChannel == "" && intent != domain.HMEIntentWebmail {
		if err := s.discoverNativeHMEOnDemand(ctx, accountID); isTermsUpdateProbeError(err) {
			x, readErr := s.readHMEConnection(ctx, accountID)
			if readErr != nil {
				return x.info, readErr
			}
			if x.info.State == "locked" {
				return x.info, ErrHMEConnectionActionRequired
			}
			x.info.State = "action_required"
			x.info.RequiredAction = &domain.HMEConnectionAction{Code: "terms_update", Message: "请先查看并确认 iCloud 条款，再重新连接隐藏邮箱"}
			return x.info, ErrHMEConnectionActionRequired
		}
	}
	if mode == hmeExplicitReconnect && intent == domain.HMEIntentConnect && requiredChannel == "" {
		snap, readErr := s.readHMEConnection(ctx, accountID)
		if readErr != nil {
			return snap.info, readErr
		}
		needsWeb := snap.info.Channels.AppleNative.Status != StatusAuthenticated ||
			domain.NormalizeReceiveMode(snap.account.ReceiveMode) == domain.ReceiveModeWebmail
		if needsWeb && snap.info.Channels.ICloudWeb.Status == StatusAuthenticated {
			row, rowErr := s.repo.GetAppleWebSession(ctx, accountID)
			if rowErr != nil && !errors.Is(rowErr, store.ErrNotFound) {
				return snap.info, rowErr
			}
			if rowErr == nil && row.Authenticated {
				refreshState := strings.ToLower(strings.TrimSpace(row.RefreshState))
				staleOrSuspicious := row.LastValidatedAt == nil ||
					s.now().Sub(*row.LastValidatedAt) >= activeLegacyICloudWebKeepAliveBase ||
					refreshState == "no_embedded_account" ||
					refreshState == "login_required"
				if staleOrSuspicious {
					probeCtx, cancel := context.WithTimeout(netproxy.WithManualEgress(ctx), 8*time.Second)
					probeErr := s.keepAliveICloudWebSession(probeCtx, accountID, nil)
					cancel()
					if probeErr != nil &&
						!errors.Is(probeErr, ErrSessionExpired) &&
						!errors.Is(probeErr, ErrLoginRequired) &&
						!errors.Is(probeErr, ErrAccountChanged) &&
						Code(probeErr) != CodeAccountChanged {
						if isTermsUpdateProbeError(probeErr) {
							x, infoErr := s.readHMEConnection(ctx, accountID)
							if infoErr != nil {
								return x.info, infoErr
							}
							if x.info.State == "locked" {
								return x.info, ErrHMEConnectionActionRequired
							}
							x.info.State = "action_required"
							x.info.RequiredAction = &domain.HMEConnectionAction{Code: "terms_update", Message: "请先查看并确认 iCloud 条款，再重新连接隐藏邮箱"}
							return x.info, ErrHMEConnectionActionRequired
						}
						x, infoErr := s.readHMEConnection(ctx, accountID)
						if infoErr != nil {
							return snap.info, probeErr
						}
						return x.info, probeErr
					}
				}
			}
		}
	}
	var result domain.HMEConnectionInfo
	queued := false
	var queuedChannels []string
	highPriorityManual := mode == hmeExplicitReconnect || (mode == hmeOperationDemand && netproxy.ManualEgress(ctx))
	err := s.WithAutoLoginSettingsLock(ctx, accountID, func() error {
		x, err := s.readHMEConnection(ctx, accountID)
		result = x.info
		if result.State == "locked" {
			return ErrHMEConnectionActionRequired
		}
		if err != nil {
			return err
		}
		if grant, bound := ctx.Value(hmeConfigRevisionKey{}).(hmeConfigAuthorization); bound && mode == hmeExplicitReconnect {
			if grant.revision != x.config.Revision || (!grant.canApprove && domain.NormalizeAutoLoginCodeSource(x.config.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal &&
				(x.config.Enabled || x.config.CredentialsCiphertext != "")) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
		}
		explicitConnectWebSupplement := mode == hmeExplicitReconnect &&
			intent == domain.HMEIntentConnect &&
			requiredChannel == "" &&
			(result.Channels.AppleNative.Status != StatusAuthenticated || domain.NormalizeReceiveMode(x.account.ReceiveMode) == domain.ReceiveModeWebmail) &&
			(result.Channels.AppleAccount.Status != StatusAuthenticated || result.Channels.ICloudWeb.Status != StatusAuthenticated)
		if s.hmeConnectionSatisfies(result, intent, requiredChannel) {
			if !explicitConnectWebSupplement {
				return nil
			}
			if !x.configured {
				if promoted, promoteErr := s.promotePendingDeviceOnboardConfigLocked(ctx, x, mode); promoteErr == nil && promoted {
					refreshed, readErr := s.readHMEConnection(ctx, accountID)
					if readErr != nil {
						return readErr
					}
					if refreshed.config.Revision != x.config.Revision+1 {
						return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
					}
					x = refreshed
					result = x.info
				}
			}
			supplementChannels := s.hmeRequiredChannels(x, intent, requiredChannel, mode)
			canSupplement := x.configured && len(supplementChannels) > 0
			if canSupplement {
				for _, ch := range supplementChannels {
					if !x.providers[ch] {
						canSupplement = false
						break
					}
				}
			}
			if !canSupplement {
				return nil
			}
		}
		if requiredChannel == "" && intent != domain.HMEIntentWebmail && result.RequiredAction != nil && result.RequiredAction.Code == "native_auth" {
			return ErrHMEConnectionActionRequired
		}
		if intent == domain.HMEIntentWebmail && !webmailReceiveMode(x.account.ReceiveMode) {
			result.RequiredAction = &domain.HMEConnectionAction{Code: "receive_mode_required", Message: "请先将收件方式设为 iCloud Webmail"}
			return ErrHMEConnectionActionRequired
		}
		if intent == domain.HMEIntentWebmail && result.Channels.ICloudWeb.Status == StatusAuthenticated && !result.Operations.Webmail {
			result.RequiredAction = &domain.HMEConnectionAction{Code: "webmail_unavailable", Message: "请先在 iCloud 官方页面启用邮件服务，再重新连接"}
			return ErrHMEConnectionActionRequired
		}
		if !x.account.Enabled || domain.NormalizeMailboxType(x.account.MailboxType) != domain.MailboxTypeICloud {
			return ErrHMEConnectionActionRequired
		}
		if requiredChannel == domain.AutoLoginChannelAppleAccount && !s.supportsAccountHMEOperation(intent) {
			result.RequiredAction = &domain.HMEConnectionAction{Code: "account_channel_unavailable", Message: "当前连接适配器尚未启用独立的 Apple 账户操作"}
			return ErrHMEConnectionActionRequired
		}
		if !x.configured {
			if promoted, promoteErr := s.promotePendingDeviceOnboardConfigLocked(ctx, x, mode); promoteErr == nil && promoted {
				refreshed, readErr := s.readHMEConnection(ctx, accountID)
				if readErr != nil {
					return readErr
				}
				if refreshed.config.Revision != x.config.Revision+1 {
					return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
				}
				x = refreshed
				result = x.info
			}
		}
		channels := s.hmeRequiredChannels(x, intent, requiredChannel, mode)
		resetBackoff := mode == hmeExplicitReconnect
		manualDemand := mode == hmeOperationDemand && netproxy.ManualEgress(ctx)
		for _, channel := range channels {
			if action := x.actions[channel]; action != nil && !(resetBackoff && store.IsReconnectableAutoLoginAction(x.states[channel])) {
				result.RequiredAction = action
				return ErrHMEConnectionActionRequired
			}
		}
		if !x.configured {
			if requiredChannel == "" && intent != domain.HMEIntentWebmail && s.nativeHMEOmitted(ctx, accountID) {
				result.RequiredAction = &domain.HMEConnectionAction{Code: "hme_unavailable", Message: "Apple 原生登录已就绪，但当前账号未返回隐藏邮箱服务入口；请检查是否已开通 iCloud+ 或加入共享家庭组"}
				return ErrHMEConnectionActionRequired
			}
			result.RequiredAction = &domain.HMEConnectionAction{Code: "credentials_required", Message: "请保存并启用 Apple 自动连接凭据"}
			return ErrHMEConnectionActionRequired
		}
		for _, channel := range channels {
			if !x.providers[channel] {
				if requiredChannel == "" && intent != domain.HMEIntentWebmail && s.nativeHMEOmitted(ctx, accountID) {
					result.RequiredAction = &domain.HMEConnectionAction{Code: "hme_unavailable", Message: "Apple 原生登录已就绪，但当前账号未返回隐藏邮箱服务入口；请检查是否已开通 iCloud+ 或加入共享家庭组"}
					return ErrHMEConnectionActionRequired
				}
				result.RequiredAction = &domain.HMEConnectionAction{Code: "verification_provider_required", Message: "请恢复本地受信任设备接码，或配置备用接码来源"}
				return ErrHMEConnectionActionRequired
			}
		}
		if len(channels) == 0 {
			return nil
		}
		repo, ok := s.repo.(hmeConnectionDemandRepository)
		if !ok {
			return errors.New("HME connection demand storage is unavailable")
		}
		now := s.now()
		retrying := false
		var nextRetryAt *time.Time
		requests := make([]store.AccountAutoLoginDemand, 0, len(channels))
		for _, channel := range channels {
			state := x.states[channel]
			if state.ConfigRevision == 0 {
				state = domain.AccountAutoLoginState{AccountID: accountID, Channel: channel}
			}
			bypassBackoff := manualDemand && (state.Status == "idle" || state.Status == "retry_wait" || state.Status == "authenticated")
			if !resetBackoff && !bypassBackoff && state.NextAttemptAt != nil && state.NextAttemptAt.After(now) && state.Status != "logging_in" && state.Status != "waiting_code" {
				retrying = true
				nextRetryAt = earliestConnectionTime(nextRetryAt, state.NextAttemptAt)
			}
			reset := resetBackoff && (state.Status == "needs_action" && state.LastErrorCode == codeAutoLoginNoProvider ||
				store.IsReconnectableAutoLoginAction(state))
			requests = append(requests, store.AccountAutoLoginDemand{
				Expected:      state,
				ResetAction:   reset,
				ResetBackoff:  resetBackoff,
				BypassBackoff: bypassBackoff,
			})
		}
		if err := repo.RequestAccountAutoLoginDemand(ctx, accountID, x.config.Revision, requests, now); err != nil {
			if errors.Is(err, store.ErrAutoLoginConfigChanged) ||
				errors.Is(err, store.ErrAutoLoginStateChanged) ||
				errors.Is(err, store.ErrInvalidAutoLoginState) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, err)
			}
			return err
		}
		queued = true
		queuedChannels = append([]string(nil), channels...)
		updated, err := s.readHMEConnection(ctx, accountID)
		result = updated.info
		if err != nil {
			return err
		}
		if retrying {
			result.NextRetryAt = nextRetryAt
			return ErrHMEConnectionRetryWait
		}
		return nil
	})
	if result.State == "locked" {
		return result, ErrHMEConnectionActionRequired
	}
	if queued {
		if highPriorityManual {
			s.markManualAutoLoginPriority(accountID, queuedChannels)
		}
		s.NotifyAutomaticLogin(accountID)
	}
	if err == nil && queued && mode == hmeExplicitReconnect && len(queuedChannels) > 0 {
		result, err = s.waitForExplicitHMEConnection(ctx, accountID, intent, requiredChannel, queuedChannels, result)
	}
	if errors.Is(err, ErrHMEConnectionActionRequired) && result.State != "partial" && result.State != "locked" {
		result.State = "action_required"
	}
	return result, err
}

func hmeChannelsAuthenticated(info domain.HMEConnectionInfo, channels []string) bool {
	for _, channel := range channels {
		switch channel {
		case domain.AutoLoginChannelAppleAccount:
			if info.Channels.AppleAccount.Status != StatusAuthenticated {
				return false
			}
		case domain.AutoLoginChannelICloudWeb:
			if info.Channels.ICloudWeb.Status != StatusAuthenticated {
				return false
			}
		}
	}
	return true
}

func hmeChannelAuthenticated(info domain.HMEConnectionInfo, channel string) bool {
	switch channel {
	case domain.AutoLoginChannelAppleAccount:
		return info.Channels.AppleAccount.Status == StatusAuthenticated
	case domain.AutoLoginChannelICloudWeb:
		return info.Channels.ICloudWeb.Status == StatusAuthenticated
	default:
		return false
	}
}

func (s *Service) waitForExplicitHMEConnection(
	ctx context.Context,
	accountID int64,
	intent domain.HMEConnectionIntent,
	requiredChannel string,
	channels []string,
	initial domain.HMEConnectionInfo,
) (domain.HMEConnectionInfo, error) {
	latest := initial
	if hmeChannelsAuthenticated(latest, channels) && s.hmeConnectionSatisfies(latest, intent, requiredChannel) {
		return latest, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, explicitReconnectWaitTimeout)
	defer cancel()
	ticker := time.NewTicker(explicitReconnectPollInterval)
	defer ticker.Stop()

	evaluate := func(x hmeConnectionSnapshot) (domain.HMEConnectionInfo, bool, error) {
		latest = x.info
		if latest.State == "locked" {
			return latest, true, ErrHMEConnectionActionRequired
		}
		if hmeChannelsAuthenticated(latest, channels) && s.hmeConnectionSatisfies(latest, intent, requiredChannel) {
			return latest, true, nil
		}
		var firstAction *domain.HMEConnectionAction
		var retryAt *time.Time
		retrying := false
		inProgress := false
		for _, ch := range channels {
			if hmeChannelAuthenticated(latest, ch) {
				continue
			}
			state := x.states[ch]
			if action := x.actions[ch]; action != nil {
				if !store.IsReconnectableAutoLoginAction(state) {
					latest.RequiredAction = action
					if latest.State != "partial" {
						latest.State = "action_required"
					}
					return latest, true, ErrHMEConnectionActionRequired
				}
				if firstAction == nil {
					firstAction = action
				}
				continue
			}
			if state.Status == "retry_wait" || (state.NextAttemptAt != nil && state.NextAttemptAt.After(s.now()) &&
				state.Status != "logging_in" && state.Status != "waiting_code") {
				retrying = true
				retryAt = earliestConnectionTime(retryAt, state.NextAttemptAt)
				continue
			}
			lastConfirmed := latest.Channels.ICloudWeb.AuthenticatedAt
			if ch == domain.AutoLoginChannelAppleAccount {
				lastConfirmed = latest.Channels.AppleAccount.LastRefreshedAt
			}
			if state.Status == "" || state.Status == "idle" || state.Status == "logging_in" || state.Status == "waiting_code" ||
				hasUnsatisfiedChannelDemand(state, x.config.Revision, lastConfirmed) {
				inProgress = true
			}
		}
		if retrying {
			latest.NextRetryAt = retryAt
		}
		if !inProgress {
			if firstAction != nil {
				latest.RequiredAction = firstAction
				if latest.State != "partial" {
					latest.State = "action_required"
				}
				return latest, true, ErrHMEConnectionActionRequired
			}
			if retrying {
				latest.State = "retry_wait"
				if latest.Channels.AppleNative.Status == StatusAuthenticated || latest.Channels.AppleAccount.Status == StatusAuthenticated ||
					latest.Channels.ICloudWeb.Status == StatusAuthenticated {
					latest.State = "partial"
				}
				return latest, true, ErrHMEConnectionRetryWait
			}
			return latest, true, nil
		}
		return latest, false, nil
	}

	for {
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return latest, ctx.Err()
			}
			readCtx, readCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			snap, readErr := s.readHMEConnection(readCtx, accountID)
			readCancel()
			if readErr == nil {
				if info, done, evalErr := evaluate(snap); done {
					return info, evalErr
				}
			}
			latest.State = "connecting"
			latest.RequiredAction = nil
			return latest, nil
		case <-ticker.C:
			snap, readErr := s.readHMEConnection(waitCtx, accountID)
			if readErr != nil {
				if ctx.Err() != nil {
					return latest, ctx.Err()
				}
				continue
			}
			if info, done, evalErr := evaluate(snap); done {
				return info, evalErr
			}
		}
	}
}

func (s *Service) promotePendingDeviceOnboardConfigLocked(ctx context.Context, x hmeConnectionSnapshot, mode hmeConnectionRequestMode) (bool, error) {
	if !s.hasAutomaticLoginCipher() || x.configured || x.config.CredentialsCiphertext == "" {
		return false, nil
	}
	if domain.NormalizeAutoLoginCodeSource(x.config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return false, nil
	}
	if x.config.Revision < 1 || (mode != hmeExplicitReconnect && !x.config.Enabled && x.config.Revision != 1) {
		return false, nil
	}
	updater, ok := s.repo.(autoLoginConfigUpdater)
	if !ok {
		return false, nil
	}
	nativeReady := x.info.LocalDeviceReady || x.info.Channels.AppleNative.Status == StatusAuthenticated
	if !nativeReady && s.localCodeCoordinator != nil {
		if status, err := s.localDeviceStatus(ctx, x.account.ID); err == nil {
			nativeReady = status.LocalCodeEligible && status.NativeSessionStatus == StatusAuthenticated
		}
	}
	if !nativeReady {
		return false, nil
	}
	credentials, err := s.decryptAccountAutoLogin(x.account, x.config.CredentialsCiphertext)
	if err != nil {
		return false, err
	}
	defer func() { credentials = secure.AccountAutoLoginCredentials{} }()
	if strings.TrimSpace(credentials.Password) == "" {
		return false, nil
	}
	if mode != hmeExplicitReconnect && !credentials.DeviceOnboardPending {
		return false, nil
	}
	credentials.DeviceOnboardPending = false
	ciphertext, err := s.encryptAccountAutoLogin(x.account, credentials)
	if err != nil {
		return false, err
	}
	cfg := x.config
	cfg.Enabled = true
	cfg.CredentialsCiphertext = ciphertext
	if err := updater.UpdateAccountAutoLoginConfig(ctx, cfg); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) supportsAccountHMEOperation(intent domain.HMEConnectionIntent) bool {
	_, directory := s.client.(accountDirectoryLister)
	_, accountStorage := s.repo.(accountSessionRepository)
	if !directory || !accountStorage {
		return false
	}
	if intent == domain.HMEIntentSync {
		return true
	}
	_, creation := s.repo.(channelAutoCreateRepository)
	_, creator := s.client.(accountClient)
	return intent == domain.HMEIntentCreate && creation && creator
}

func (s *Service) hmeConnectionSatisfies(info domain.HMEConnectionInfo, intent domain.HMEConnectionIntent, requiredChannel string) bool {
	if requiredChannel == domain.AutoLoginChannelAppleAccount {
		return info.Channels.AppleAccount.Status == StatusAuthenticated && info.Satisfies(intent) && s.supportsAccountHMEOperation(intent)
	}
	if requiredChannel == domain.AutoLoginChannelICloudWeb {
		if intent == domain.HMEIntentCreate {
			return info.Channels.ICloudWeb.Status == StatusAuthenticated && info.Operations.Manage
		}
		return info.Channels.ICloudWeb.Status == StatusAuthenticated && info.Satisfies(intent)
	}
	return info.Satisfies(intent)
}

func (s *Service) hmeRequiredChannels(x hmeConnectionSnapshot, intent domain.HMEConnectionIntent, requiredChannel string, mode hmeConnectionRequestMode) []string {
	if requiredChannel != "" {
		return []string{requiredChannel}
	}
	return s.hmeIntentChannels(x, intent, mode)
}

func (s *Service) hmeIntentChannels(x hmeConnectionSnapshot, intent domain.HMEConnectionIntent, mode hmeConnectionRequestMode) []string {
	accountReady := x.info.Channels.AppleAccount.Status == StatusAuthenticated
	webReady := x.info.Channels.ICloudWeb.Status == StatusAuthenticated
	switch intent {
	case domain.HMEIntentManage, domain.HMEIntentWebmail:
		return []string{domain.AutoLoginChannelICloudWeb}
	case domain.HMEIntentSync, domain.HMEIntentCreate:
		if webReady {
			return nil
		}
		// Independent Account operations require transactional channel storage.
		if s.supportsAccountHMEOperation(intent) &&
			(x.actions[domain.AutoLoginChannelAppleAccount] == nil || mode == hmeExplicitReconnect && store.IsReconnectableAutoLoginAction(x.states[domain.AutoLoginChannelAppleAccount])) &&
			(x.providers[domain.AutoLoginChannelAppleAccount] || accountReady) {
			return []string{domain.AutoLoginChannelAppleAccount}
		}
		return []string{domain.AutoLoginChannelICloudWeb}
	default:
		channels := make([]string, 0, 2)
		if !accountReady {
			channels = append(channels, domain.AutoLoginChannelAppleAccount)
		}
		if !webReady {
			channels = append(channels, domain.AutoLoginChannelICloudWeb)
		}
		return channels
	}
}
