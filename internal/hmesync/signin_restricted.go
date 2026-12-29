package hmesync

import (
	"context"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type automaticLoginStateHealer interface {
	HealAccountAutoLoginStateIfMatched(context.Context, domain.AccountAutoLoginState, domain.AccountAutoLoginState) (bool, error)
}

func sameAutoLoginStateSnapshot(a, b domain.AccountAutoLoginState) bool {
	return a.AccountID == b.AccountID &&
		a.Channel == b.Channel &&
		a.ConfigRevision == b.ConfigRevision &&
		a.Status == b.Status &&
		a.Failures == b.Failures &&
		a.LastErrorCode == b.LastErrorCode &&
		autoLoginTimePtrEqual(a.LastAttemptAt, b.LastAttemptAt) &&
		autoLoginTimePtrEqual(a.LastSuccessAt, b.LastSuccessAt) &&
		autoLoginTimePtrEqual(a.NextAttemptAt, b.NextAttemptAt) &&
		autoLoginTimePtrEqual(a.DemandedAt, b.DemandedAt)
}

func autoLoginTimePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

const signInRestrictedCooldown = 2 * time.Hour

func isSignInRestricted(err error) bool {
	if errors.Is(err, apple.ErrSignInRestricted) || errors.Is(err, applenative.ErrSignInRestricted) {
		return true
	}
	// Older adapters may still attach the lock kind to this service code.
	var upstream *apple.Error
	return errors.As(err, &upstream) && strings.TrimSpace(upstream.ServiceCode) == "-20283"
}

func (s *Service) interactiveAutoLoginRevision(ctx context.Context, id int64) (int64, error) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return 0, nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !config.Enabled {
		return 0, nil
	}
	return config.Revision, err
}

// Called under the operation/settings lock, after releasing the session-write
// account lock. SaveAccountAutoLoginState checks revision under its own row lock.
// A legacy lock code alone is never evidence of a temporary restriction.
func (s *Service) recordInteractiveAuth(ctx context.Context, id, expectedRevision int64, channel string, result error) error {
	if expectedRevision == 0 || result != nil && !isSignInRestricted(result) {
		return nil
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !config.Enabled {
		return nil
	}
	if err != nil {
		return err
	}
	if config.Revision != expectedRevision {
		return nil
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil || !account.Enabled {
		return err
	}
	state, err := repo.GetAccountAutoLoginState(ctx, id, channel)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil && state.ConfigRevision != config.Revision {
		return nil
	}
	if result == nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if state.Status == "authenticated" && state.LastErrorCode == "" && state.Failures == 0 &&
			state.NextAttemptAt == nil && state.DemandedAt == nil {
			return nil
		}
	}
	if result != nil && state.Status == "needs_action" && state.LastErrorCode != "" &&
		state.LastErrorCode != CodeAccountLocked && state.LastErrorCode != CodeSignInRestricted {
		return nil
	}
	now := s.now()
	state.AccountID, state.Channel, state.ConfigRevision = id, channel, config.Revision
	if result == nil {
		state.Status = "authenticated"
		state.Failures = 0
		state.LastErrorCode = ""
		state.LastSuccessAt = &now
		state.NextAttemptAt = nil
		state.DemandedAt = nil
	} else {
		next := now.Add(max(signInRestrictedCooldown, apple.RetryDelay(result)))
		if state.NextAttemptAt != nil && state.NextAttemptAt.After(next) {
			next = *state.NextAttemptAt
		}
		state.Status, state.LastErrorCode, state.LastAttemptAt, state.NextAttemptAt = "retry_wait", CodeSignInRestricted, &now, &next
		state.Failures++
	}
	if err := repo.SaveAccountAutoLoginState(ctx, state); err != nil {
		if errors.Is(err, store.ErrAutoLoginConfigChanged) {
			return nil
		}
		return err
	}
	if result == nil {
		s.clearUnknownAuthRejection(id, channel)
	}
	s.NotifyAutomaticLogin(id)
	return nil
}

// HealAutoLoginStatesOnNativeAuth resets stale credential-error needs_action
// channel rows back to idle after a real native SRP login has explicitly
// verified the currently saved auto-login password for verifiedConfigRevision.
// It never clears account locks or fakes an authenticated channel session.
func (s *Service) HealAutoLoginStatesOnNativeAuth(ctx context.Context, accountID, verifiedConfigRevision int64) error {
	if s == nil || accountID <= 0 || verifiedConfigRevision <= 0 {
		return nil
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (!config.Enabled || config.Revision != verifiedConfigRevision)) {
		return nil
	}
	if err != nil {
		return err
	}
	healer, hasHealer := s.repo.(automaticLoginStateHealer)
	for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		state, err := repo.GetAccountAutoLoginState(ctx, accountID, channel)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if state.ConfigRevision != config.Revision || state.Status != "needs_action" ||
			(state.LastErrorCode != CodeCredentialsInvalid && state.LastErrorCode != codeAutoLoginCredentials) {
			continue
		}
		healed := state
		healed.Status = "idle"
		healed.Failures = 0
		healed.LastErrorCode = ""
		healed.NextAttemptAt = nil
		healed.DemandedAt = nil

		var updated bool
		if hasHealer {
			updated, err = healer.HealAccountAutoLoginStateIfMatched(ctx, state, healed)
			if err != nil {
				return err
			}
		} else {
			err = s.WithAutoLoginSettingsLock(ctx, accountID, func() error {
				currentCfg, cfgErr := repo.GetAccountAutoLoginConfig(ctx, accountID)
				if errors.Is(cfgErr, store.ErrNotFound) || (cfgErr == nil && (!currentCfg.Enabled || currentCfg.Revision != verifiedConfigRevision)) {
					return nil
				}
				if cfgErr != nil {
					return cfgErr
				}
				latest, latestErr := repo.GetAccountAutoLoginState(ctx, accountID, channel)
				if errors.Is(latestErr, store.ErrNotFound) {
					return nil
				}
				if latestErr != nil {
					return latestErr
				}
				if !sameAutoLoginStateSnapshot(latest, state) {
					return nil
				}
				if saveErr := repo.SaveAccountAutoLoginState(ctx, healed); saveErr != nil {
					if errors.Is(saveErr, store.ErrAutoLoginConfigChanged) {
						return nil
					}
					return saveErr
				}
				updated = true
				return nil
			})
			if err != nil {
				return err
			}
		}
		if updated {
			s.clearUnknownAuthRejection(accountID, channel)
			s.NotifyAutomaticLogin(accountID)
		}
	}
	return nil
}
