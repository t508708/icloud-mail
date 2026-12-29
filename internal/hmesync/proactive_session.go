package hmesync

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (s *Service) automaticChannelSession(ctx context.Context, id int64, channel string) (SessionInfo, error) {
	if channel == domain.AutoLoginChannelAppleAccount {
		return s.GetAccountSession(ctx, id)
	}
	return s.GetSession(ctx, id)
}

// A standby session's TTL is not a request to sign in. Only an expired
// native standby may use the existing self-heal policy without a demand.
func (s *Service) automaticLoginDormant(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig, channel string, state domain.AccountAutoLoginState, info *SessionInfo) (bool, error) {
	if webmailReceiveChannel(account, channel) || s.channelDemandPending(ctx, config, channel, state, info) {
		return false, nil
	}
	native, err := s.nativeAccountSupersedesWebSession(ctx, account.ID)
	if err != nil {
		return true, err
	}
	if !native {
		return s.isSilentOnDemandWebOnlyAccount(ctx, account, config), nil
	}
	if info != nil {
		return true, nil
	}
	allowed, err := s.standbyWebAutoHealAllowed(ctx, account, config, channel)
	return !allowed, err
}

func (s *Service) reconcileStaleChannelFailure(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, info SessionInfo) (domain.AccountAutoLoginState, error) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return domain.AccountAutoLoginState{}, nil
	}
	state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if err != nil {
		return state, err
	}
	if !config.Enabled || state.ConfigRevision != config.Revision ||
		state.Status == "authenticated" ||
		state.LastErrorCode == CodeAccountLocked ||
		state.LastErrorCode == CodeSignInRestricted ||
		state.LastAttemptAt == nil ||
		info.Status != StatusAuthenticated ||
		info.AuthenticatedAt == nil || info.AuthenticatedAt.IsZero() ||
		!info.AuthenticatedAt.After(*state.LastAttemptAt) {
		return state, nil
	}
	healed := state
	healed.Status = "authenticated"
	healed.Failures = 0
	healed.LastErrorCode = ""
	healed.NextAttemptAt = nil
	if state.DemandedAt != nil && state.DemandedAt.After(*info.AuthenticatedAt) {
		healed.DemandedAt = cloneTime(state.DemandedAt)
	} else {
		healed.DemandedAt = nil
	}
	healed.LastSuccessAt = cloneTime(info.AuthenticatedAt)
	if healer, ok := s.repo.(automaticLoginStateHealer); ok {
		updated, healErr := healer.HealAccountAutoLoginStateIfMatched(ctx, state, healed)
		if healErr != nil {
			return state, healErr
		}
		if updated {
			s.clearUnknownAuthRejection(config.AccountID, channel)
			return healed, nil
		}
		latest, readErr := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
		if readErr == nil {
			return latest, nil
		}
		return state, nil
	}
	resultState := state
	lockErr := s.WithAutoLoginSettingsLock(ctx, config.AccountID, func() error {
		currentCfg, cfgErr := repo.GetAccountAutoLoginConfig(ctx, config.AccountID)
		if errors.Is(cfgErr, store.ErrNotFound) || (cfgErr == nil && (!currentCfg.Enabled || currentCfg.Revision != config.Revision)) {
			return nil
		}
		if cfgErr != nil {
			return cfgErr
		}
		latest, latestErr := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
		if errors.Is(latestErr, store.ErrNotFound) {
			return nil
		}
		if latestErr != nil {
			return latestErr
		}
		if !sameAutoLoginStateSnapshot(latest, state) {
			resultState = latest
			return nil
		}
		if saveErr := repo.SaveAccountAutoLoginState(ctx, healed); saveErr != nil {
			if errors.Is(saveErr, store.ErrAutoLoginConfigChanged) {
				return nil
			}
			return saveErr
		}
		s.clearUnknownAuthRejection(config.AccountID, channel)
		resultState = healed
		return nil
	})
	if lockErr != nil {
		return state, lockErr
	}
	return resultState, nil
}

func (s *Service) nextAutomaticLoginWake(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, info SessionInfo) time.Time {
	account, err := s.repo.GetAccount(ctx, config.AccountID)
	if err != nil {
		return time.Time{}
	}
	state, err := s.repo.(automaticLoginRepository).GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if dormant, checkErr := s.automaticLoginDormant(ctx, account, config, channel, state, &info); checkErr != nil || dormant {
		return time.Time{}
	}
	var next time.Time
	now := s.now()
	if channel == domain.AutoLoginChannelAppleAccount {
		// apple_account 的 ExpiresAt 通常是 15 分钟短生命周期 caw-at 访问令牌，由
		// RefreshAccountSession 免密刷新；自动登录仅按根会话真实周期调度，避免 13 分钟唤醒风暴。
		anchor := info.LastRefreshedAt
		if anchor == nil || anchor.IsZero() {
			anchor = info.AuthenticatedAt
		}
		if anchor != nil && !anchor.IsZero() {
			rootDeadline := anchor.Add(accountRootSessionLifetime)
			if info.ExpiresAt != nil && info.ExpiresAt.After(anchor.Add(2*time.Hour)) && info.ExpiresAt.Before(rootDeadline) {
				rootDeadline = *info.ExpiresAt
			}
			if rootDeadline.After(now) {
				next = rootDeadline
			}
		} else if info.ExpiresAt != nil && info.ExpiresAt.After(now.Add(2*time.Hour)) {
			next = *info.ExpiresAt
		}
	} else if info.ExpiresAt != nil && info.ExpiresAt.After(now) {
		next = *info.ExpiresAt
	}
	if !config.Enabled || info.Status != StatusAuthenticated || info.AuthenticatedAt == nil || info.AuthenticatedAt.IsZero() ||
		domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal ||
		s.requireLocalDeviceReady(ctx, config.AccountID) != nil {
		return next
	}
	// Only a newer completed login may clear a failed proactive attempt.
	if err == nil {
		reconciled, reconcileErr := s.reconcileStaleChannelFailure(ctx, config, channel, info)
		if reconcileErr != nil {
			return next
		}
		state = reconciled
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) || err == nil &&
		(state.ConfigRevision != config.Revision || state.Status == "needs_action") {
		return next
	}
	// Do not force password re-login based on an artificial AuthenticatedAt+6.5h
	// wall-clock cutoff while silent refresh/Validate keeps the session alive.
	// Only schedule a lead wake when Apple provided an explicit ExpiresAt.
	if next.IsZero() {
		return time.Time{}
	}
	candidate := next.Add(-2 * time.Minute)
	if state.NextAttemptAt != nil && state.NextAttemptAt.After(candidate) {
		candidate = *state.NextAttemptAt
	}
	return candidate
}
