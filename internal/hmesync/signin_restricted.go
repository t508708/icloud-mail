package hmesync

import (
	"context"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/store"
)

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
	if result == nil && (err != nil || state.LastErrorCode != CodeAccountLocked && state.LastErrorCode != CodeSignInRestricted) {
		return nil
	}
	if result != nil && state.Status == "needs_action" && state.LastErrorCode != "" &&
		state.LastErrorCode != CodeAccountLocked && state.LastErrorCode != CodeSignInRestricted {
		return nil
	}
	now := s.now()
	state.AccountID, state.Channel, state.ConfigRevision = id, channel, config.Revision
	if result == nil {
		state.Status, state.Failures, state.LastErrorCode, state.LastSuccessAt, state.NextAttemptAt = "authenticated", 0, "", &now, nil
	} else {
		next := now.Add(max(signInRestrictedCooldown, apple.RetryDelay(result)))
		if state.NextAttemptAt != nil && state.NextAttemptAt.After(next) {
			next = *state.NextAttemptAt
		}
		state.Status, state.LastErrorCode, state.LastAttemptAt, state.NextAttemptAt = "retry_wait", CodeSignInRestricted, &now, &next
		state.Failures++
	}
	if err := repo.SaveAccountAutoLoginState(ctx, state); err != nil {
		return err
	}
	s.NotifyAutomaticLogin(id)
	return nil
}
