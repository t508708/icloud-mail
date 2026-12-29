package hmesync

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// Optional for repository adapters; the production Store always implements it.
type appleCreationBudgetRepository interface {
	ClaimAppleCreationAttempt(context.Context, int64, time.Time) error
	PauseAppleCreation(context.Context, int64, time.Time) error
}

type scheduledAppleCreationBudgetRepository interface {
	ClaimScheduledAppleCreationAttempt(context.Context, int64, time.Time) error
}

func (s *Service) claimBackgroundCreationBudget(
	ctx context.Context,
	budget appleCreationBudgetRepository,
	accountID int64,
	now time.Time,
	probe bool,
) error {
	if isScheduledAutoCreation(ctx, probe) {
		if guarded, ok := s.repo.(scheduledAppleCreationBudgetRepository); ok {
			if err := guarded.ClaimScheduledAppleCreationAttempt(ctx, accountID, now); err != nil {
				if errors.Is(err, store.ErrAccountDisabled) {
					return wrapError(CodeAccountDisabled, ErrAccountDisabled, err)
				}
				if errors.Is(err, store.ErrSelfHealIsolated) {
					return wrapError(CodeSelfHealIsolated, ErrSelfHealIsolated, err)
				}
				return err
			}
			return nil
		}
	}
	if err := budget.ClaimAppleCreationAttempt(ctx, accountID, now); err != nil {
		if errors.Is(err, store.ErrAccountDisabled) {
			return wrapError(CodeAccountDisabled, ErrAccountDisabled, err)
		}
		if errors.Is(err, store.ErrSelfHealIsolated) {
			return wrapError(CodeSelfHealIsolated, ErrSelfHealIsolated, err)
		}
		return err
	}
	return nil
}

type appleChannelCreationBudgetRepository interface {
	ClaimAppleChannelCreationAttempt(context.Context, int64, string, time.Time) error
	PauseAppleChannelCreation(context.Context, int64, string, time.Time) error
}

type observedAppleCreationBudgetRepository interface {
	ObserveAppleCreationAttempt(context.Context, int64, time.Time) error
}

type observedAppleChannelCreationBudgetRepository interface {
	ObserveAppleChannelCreationAttempt(context.Context, int64, string, time.Time) error
	RecordObservedAppleChannelCooldown(context.Context, int64, string, time.Time) error
}

func (s *Service) observeManualCreationAttempt(ctx context.Context, accountID int64, now time.Time) {
	if s == nil || accountID < 1 {
		return
	}
	repo, ok := s.repo.(observedAppleCreationBudgetRepository)
	if !ok {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	if err := repo.ObserveAppleCreationAttempt(persistCtx, accountID, now.UTC()); err != nil {
		slog.Warn("observe manual apple creation attempt failed", "account_id", accountID, "error", err)
	}
}

func (s *Service) observeManualChannelCreationAttempt(ctx context.Context, accountID int64, channel string, now time.Time) {
	if s == nil || accountID < 1 || channel == "" {
		return
	}
	repo, ok := s.repo.(observedAppleChannelCreationBudgetRepository)
	if !ok {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	if err := repo.ObserveAppleChannelCreationAttempt(persistCtx, accountID, channel, now.UTC()); err != nil {
		slog.Warn("observe manual apple channel creation attempt failed", "account_id", accountID, "channel", channel, "error", err)
	}
}

// recordObservedManualChannelCooldown records a channel-level cooldown observed
// from a manual probe rate-limit response without mutating automatic pacing or
// blocking/rewriting the manual probe error.
func (s *Service) recordObservedManualChannelCooldown(ctx context.Context, accountID int64, channel string, err error) {
	if s == nil || accountID < 1 || channel == "" || err == nil {
		return
	}
	if !apple.IsRateLimited(err) {
		return
	}
	var possible interface{ RemoteSideEffectPossible() bool }
	if errors.As(err, &possible) && possible.RemoteSideEffectPossible() {
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	until := now.Add(max(domain.AppleCreationRateLimitCooldown, apple.RetryDelay(err)))
	s.operationMu.Lock()
	s.rememberCreationCooldownLocked(accountID, channel, until)
	s.operationMu.Unlock()
	repo, ok := s.repo.(observedAppleChannelCreationBudgetRepository)
	if !ok {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	if persistErr := repo.RecordObservedAppleChannelCooldown(persistCtx, accountID, channel, until); persistErr != nil {
		slog.Warn("record observed manual apple channel cooldown failed", "account_id", accountID, "channel", channel, "error", persistErr)
	}
}

type creationChannelWaitError struct{ cause error }

func (e *creationChannelWaitError) Error() string               { return e.cause.Error() }
func (e *creationChannelWaitError) Unwrap() error               { return e.cause }
func (e *creationChannelWaitError) CreationChannelScoped() bool { return true }

type channelPendingRepository interface {
	GetPendingAutoAliasConfirmationForChannel(context.Context, int64, string) (domain.PendingAliasAPIKey, error)
}

type candidateDetailRepository interface {
	SaveAliasCreationCandidateDetail(context.Context, int64, int64, string, string) error
}

func (s *Service) creationChannelPausedUntil(ctx context.Context, id int64, channel string) (time.Time, error) {
	s.operationMu.Lock()
	until := s.creationChannelCooldownLocked(id, channel)
	s.operationMu.Unlock()
	if repo, ok := s.repo.(interface {
		AppleCreationChannelPausedUntil(context.Context, int64, string) (time.Time, error)
	}); ok {
		persisted, err := repo.AppleCreationChannelPausedUntil(ctx, id, channel)
		if err != nil {
			return until, err
		}
		if persisted.After(until) {
			until = persisted
		}
	}
	return until, nil
}

// Completion and detail throttles have the same scope as their creation channel.
func (s *Service) scopeCreationThrottle(ctx context.Context, id int64, channel string, err error) error {
	if !apple.IsRateLimited(err) && !errors.Is(err, ErrRateLimited) {
		return err
	}
	var scoped interface{ CreationChannelScoped() bool }
	if errors.As(err, &scoped) && scoped.CreationChannelScoped() {
		return err
	}
	until := s.now().Add(max(domain.AppleCreationRateLimitCooldown, apple.RetryDelay(err)))
	s.operationMu.Lock()
	s.rememberCreationCooldownLocked(id, channel, until)
	s.operationMu.Unlock()
	if budget, ok := s.repo.(appleChannelCreationBudgetRepository); ok {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		if persistErr := budget.PauseAppleChannelCreation(persistCtx, id, channel, until); persistErr != nil {
			err = errors.Join(wrapPersistenceError(persistErr), err)
		}
	}
	return &creationChannelWaitError{cause: err}
}

// Caller holds operationMu. Overflow retains the deadline for the channel so
// capacity pressure cannot discard an upstream pause.
func (s *Service) creationChannelCooldownLocked(id int64, channel string) time.Time {
	until := s.creationCooldowns[id][channel]
	if overflow := s.creationCooldownOverflow[channel]; overflow.After(until) {
		until = overflow
	}
	return until
}

func (s *Service) rememberCreationCooldownLocked(id int64, channel string, until time.Time) {
	if s.creationCooldowns == nil {
		s.creationCooldowns = make(map[int64]map[string]time.Time)
	}
	if len(s.creationCooldowns) >= 1024 {
		now := s.now()
		for accountID, channels := range s.creationCooldowns {
			for name, deadline := range channels {
				if !deadline.After(now) {
					delete(channels, name)
				}
			}
			if len(channels) == 0 {
				delete(s.creationCooldowns, accountID)
			}
		}
	}
	if s.creationCooldowns[id] == nil {
		if len(s.creationCooldowns) >= 4096 {
			if s.creationCooldownOverflow == nil {
				s.creationCooldownOverflow = make(map[string]time.Time)
			}
			if until.After(s.creationCooldownOverflow[channel]) {
				s.creationCooldownOverflow[channel] = until
			}
			return
		}
		s.creationCooldowns[id] = make(map[string]time.Time)
	}
	if until.After(s.creationCooldowns[id][channel]) {
		s.creationCooldowns[id][channel] = until
	}
}

func creationCooldownError(until, now time.Time) error {
	return mapAppleError(&creationChannelWaitError{cause: &apple.Error{Op: "creation channel cooling down", Kind: apple.ErrService,
		StatusCode: http.StatusTooManyRequests, RetryAfter: until.Sub(now)}}, false)
}
