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

func (s *Service) nextAutomaticLoginWake(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, info SessionInfo) time.Time {
	if channel == domain.AutoLoginChannelAppleAccount {
		if account, err := s.repo.GetAccount(ctx, config.AccountID); err == nil && s.isSilentOnDemandWebOnlyAccount(ctx, account, config) {
			return time.Time{}
		}
	}
	var next time.Time
	if info.ExpiresAt != nil && info.ExpiresAt.After(s.now()) {
		next = *info.ExpiresAt
	}
	if !config.Enabled || info.Status != StatusAuthenticated || info.AuthenticatedAt == nil || info.AuthenticatedAt.IsZero() ||
		domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal ||
		s.requireLocalDeviceReady(ctx, config.AccountID) != nil {
		return next
	}
	state, err := s.repo.(automaticLoginRepository).GetAccountAutoLoginState(ctx, config.AccountID, channel)
	// Only a newer completed login may clear a failed proactive attempt.
	if err == nil && state.ConfigRevision == config.Revision && state.Status != "authenticated" &&
		state.LastAttemptAt != nil && info.AuthenticatedAt.After(*state.LastAttemptAt) &&
		state.LastErrorCode != CodeCredentialsInvalid && state.LastErrorCode != codeAutoLoginCredentials {
		state.Status, state.Failures, state.LastErrorCode, state.NextAttemptAt = "authenticated", 0, "", nil
		state.LastSuccessAt = cloneTime(info.AuthenticatedAt)
		if err := s.repo.(automaticLoginRepository).SaveAccountAutoLoginState(ctx, state); err != nil {
			return next
		}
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
