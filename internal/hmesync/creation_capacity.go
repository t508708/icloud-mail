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

type creationIntentRepository interface {
	GetHMECreationIntent(context.Context, int64) (store.HMECreationIntent, error)
	ReserveHMECreationIntent(context.Context, domain.Account, store.HMECreationIntent) (store.HMECreationIntent, bool, error)
	CheckpointHMECreationIntent(context.Context, store.HMECreationIntent, string, string, bool) error
	ReleaseHMECreationIntent(context.Context, store.HMECreationIntent) error
	SetHMECreationIntentChannel(context.Context, store.HMECreationIntent, string) error
}

type creationIntentMetadataKey struct{}
type creationIntentMetadata struct {
	label, note string
	intent      *store.HMECreationIntent
}

type remoteCreationNotStartedError struct{ cause error }

func (e *remoteCreationNotStartedError) Error() string { return e.cause.Error() }
func (e *remoteCreationNotStartedError) Unwrap() error { return e.cause }

func (s *Service) hasCreationIntent(ctx context.Context, id int64) (bool, error) {
	repo, ok := s.repo.(creationIntentRepository)
	if !ok {
		return false, nil
	}
	_, err := repo.GetHMECreationIntent(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

type intentConfirmationWait struct {
	error
	until time.Time
}

func (e *intentConfirmationWait) Unwrap() error                { return e.error }
func (e *intentConfirmationWait) ConfirmationAfter() time.Time { return e.until }

func waitForIntent(ctx context.Context, until time.Time) error {
	domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 0)
	return &intentConfirmationWait{markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, store.ErrAliasConfirmationPending)), until}
}

func (s *Service) reserveCreationIntent(ctx context.Context, account domain.Account, proposed store.HMECreationIntent) (*store.HMECreationIntent, bool, error) {
	repo, ok := s.repo.(creationIntentRepository)
	if !ok {
		return nil, false, nil
	}
	var intent store.HMECreationIntent
	var resumed bool
	err := s.locker.WithAccountLock(ctx, account.ID, func() error {
		var err error
		intent, resumed, err = repo.ReserveHMECreationIntent(ctx, account, proposed)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrAliasConfirmationPending) {
			err = waitForIntent(ctx, intent.LeaseUntil)
		}
		return nil, false, err
	}
	return &intent, resumed, nil
}

// A missing addressed alias must move into the regular candidate lifecycle.
// An empty address can only be discarded after a successful directory read.
type creationRecovery struct {
	intent           *store.HMECreationIntent
	alias            apple.Alias
	resumed, missing bool
}

func (s *Service) reconcileCreationIntent(ctx context.Context, account domain.Account, proposed store.HMECreationIntent, list []apple.Alias, listedAt time.Time) (creationRecovery, error) {
	intent, resumed, err := s.reserveCreationIntent(ctx, account, proposed)
	if err != nil || !resumed {
		return creationRecovery{intent: intent}, err
	}
	domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 0)
	if intent.CreatedAt.After(listedAt) {
		return creationRecovery{}, waitForIntent(ctx, intent.LeaseUntil)
	}
	alias, status := matchCreationIntentAlias(list, intent)
	switch status {
	case creationIntentMatchFound:
		if strings.TrimSpace(intent.Address) != "" && !sameEmail(intent.Address, alias.HME) {
			return creationRecovery{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		return creationRecovery{intent: intent, alias: alias, resumed: true}, nil
	case creationIntentMatchAmbiguous:
		return creationRecovery{}, waitForIntent(ctx, intent.LeaseUntil)
	}
	if strings.TrimSpace(intent.Address) != "" {
		alias := apple.Alias{HME: intent.Address, AnonymousID: intent.RemoteID, Label: intent.Label}
		return creationRecovery{intent: intent, alias: alias, resumed: true, missing: true}, nil
	}
	if strings.TrimSpace(intent.RemoteID) != "" && s.now().Before(intent.CreatedAt.Add(10*time.Minute)) {
		return creationRecovery{}, waitForIntent(ctx, intent.LeaseUntil)
	}
	if err := s.deleteOrphanCreationIntent(ctx, intent); err != nil {
		return creationRecovery{}, markPendingConfirmation(wrapPersistenceError(err))
	}
	intent, resumed, err = s.reserveCreationIntent(ctx, account, proposed)
	if err == nil && resumed {
		return creationRecovery{}, waitForIntent(ctx, intent.LeaseUntil)
	}
	return creationRecovery{intent: intent}, err
}

func creationIntentContext(ctx context.Context, intent *store.HMECreationIntent) context.Context {
	if intent == nil {
		return ctx
	}
	ctx = store.WithHMECreationIntent(ctx, intent.ID, intent.LeaseToken)
	return context.WithValue(ctx, creationIntentMetadataKey{}, creationIntentMetadata{intent.Label, intent.Note, intent})
}

func (s *Service) selectCreationIntentChannel(ctx context.Context, channel string) error {
	metadata, ok := ctx.Value(creationIntentMetadataKey{}).(creationIntentMetadata)
	if !ok || metadata.intent == nil {
		return nil
	}
	intent := metadata.intent
	err := s.locker.WithAccountLock(ctx, intent.AccountID, func() error {
		return s.repo.(creationIntentRepository).SetHMECreationIntentChannel(ctx, *intent, channel)
	})
	if err == nil {
		intent.Channel = channel
	}
	return err
}

func (s *Service) checkpointCreationIntent(ctx context.Context, intent *store.HMECreationIntent, address, remoteID string, started bool) error {
	if intent == nil {
		return nil
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	err := s.locker.WithAccountLock(persistCtx, intent.AccountID, func() error {
		return s.repo.(creationIntentRepository).CheckpointHMECreationIntent(persistCtx, *intent, address, remoteID, started)
	})
	if err == nil {
		intent.Address, intent.RemoteID, intent.RemoteStarted = address, remoteID, started
	}
	return err
}

func (s *Service) releaseCreationIntent(ctx context.Context, intent *store.HMECreationIntent) error {
	if intent == nil {
		return nil
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	return s.locker.WithAccountLock(persistCtx, intent.AccountID, func() error {
		return s.repo.(creationIntentRepository).ReleaseHMECreationIntent(persistCtx, *intent)
	})
}

type creationIntentOrphanDeleter interface {
	DeleteHMECreationIntent(context.Context, store.HMECreationIntent) error
}

func (s *Service) deleteOrphanCreationIntent(ctx context.Context, intent *store.HMECreationIntent) error {
	if intent == nil {
		return nil
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	return s.locker.WithAccountLock(persistCtx, intent.AccountID, func() error {
		return s.deleteOrphanCreationIntentLocked(persistCtx, intent)
	})
}

func (s *Service) deleteOrphanCreationIntentLocked(ctx context.Context, intent *store.HMECreationIntent) error {
	if intent == nil {
		return nil
	}
	if deleter, ok := s.repo.(creationIntentOrphanDeleter); ok {
		return deleter.DeleteHMECreationIntent(ctx, *intent)
	}
	if repo, ok := s.repo.(creationIntentRepository); ok {
		err := repo.ReleaseHMECreationIntent(ctx, *intent)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAliasConfirmationPending) {
			return nil
		}
		return err
	}
	return nil
}

func remoteCreationDefinitelyFailed(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var uncertain interface{ RemoteSideEffectPossible() bool }
	if errors.As(err, &uncertain) && uncertain.RemoteSideEffectPossible() {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !remoteCreationDefinitelyFailed(child) {
				return false
			}
		}
		return true
	}
	var notStarted *remoteCreationNotStartedError
	var budget *store.AppleCreationBudgetError
	return errors.Is(err, ErrSelfHealIsolated) || errors.As(err, &notStarted) || errors.As(err, &budget) || apple.IsRateLimited(err) ||
		explicitWebFailure(err, apple.ErrInvalidSession) ||
		explicitWebFailure(err, apple.ErrCreationNotAllowed) ||
		explicitWebFailure(err, apple.ErrAliasCapacity) ||
		explicitWebFailure(err, apple.ErrTermsRequired) ||
		explicitWebFailure(err, apple.ErrAccountLocked) ||
		explicitWebFailure(err, apple.ErrHMEAuthentication) ||
		explicitWebFailure(err, apple.ErrAppPasswordReauthRequired) ||
		explicitWebFailure(err, ErrCreationNotAllowed) ||
		explicitWebFailure(err, ErrAliasCapacity) ||
		explicitWebFailure(err, ErrAccountActionRequired) ||
		explicitWebFailure(err, ErrForwardingTargetMissing) ||
		explicitWebFailure(err, ErrSessionExpired) ||
		explicitWebFailure(err, ErrLoginRequired) ||
		explicitWebFailure(err, ErrAccountMismatch) ||
		explicitWebFailure(err, domain.ErrNativeAuthRequired) ||
		explicitWebFailure(err, applenative.ErrNativeSessionExpired)
}

type creationIntentMatchStatus uint8

const (
	creationIntentMatchMissing creationIntentMatchStatus = iota
	creationIntentMatchFound
	creationIntentMatchAmbiguous
)

func matchCreationIntentAlias(list []apple.Alias, intent *store.HMECreationIntent) (apple.Alias, creationIntentMatchStatus) {
	if intent == nil {
		return apple.Alias{}, creationIntentMatchMissing
	}
	if strings.TrimSpace(intent.Address) != "" {
		if alias, found := findAppleAlias(list, intent.Address); found {
			return alias, creationIntentMatchFound
		}
		return apple.Alias{}, creationIntentMatchMissing
	}
	remoteID := strings.TrimSpace(intent.RemoteID)
	var found apple.Alias
	count := 0
	for _, alias := range list {
		aliasRemoteID := strings.TrimSpace(alias.AnonymousID)
		if remoteID != "" && aliasRemoteID == remoteID {
			return alias, creationIntentMatchFound
		}
		if remoteID != "" && aliasRemoteID != "" {
			continue
		}
		if intent.Label != "" && alias.Label == intent.Label {
			found, count = alias, count+1
		}
	}
	switch count {
	case 0:
		return apple.Alias{}, creationIntentMatchMissing
	case 1:
		return found, creationIntentMatchFound
	default:
		return apple.Alias{}, creationIntentMatchAmbiguous
	}
}

func findCreationIntentAlias(list []apple.Alias, intent *store.HMECreationIntent) (apple.Alias, bool) {
	alias, status := matchCreationIntentAlias(list, intent)
	return alias, status == creationIntentMatchFound
}

func creationIntentRemoteContext(ctx context.Context, intent *store.HMECreationIntent) (context.Context, context.CancelFunc) {
	if intent == nil {
		return context.WithCancel(ctx)
	}
	// Leave enough time to persist an uncertain result before another owner
	// can resume the intent after its lease expires.
	return context.WithDeadline(ctx, intent.LeaseUntil.Add(-30*time.Second))
}
