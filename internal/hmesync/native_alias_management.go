package hmesync

import (
	"context"
	"errors"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type nativeAliasManagementRepository interface {
	GetAlias(context.Context, int64) (domain.Alias, error)
	UpdateAlias(context.Context, domain.Alias) (domain.Alias, error)
}

// ErrAliasNotInDirectory identifies an address absent from the HME directory.
var ErrAliasNotInDirectory = errors.New("Apple alias is absent from the directory")

func (s *Service) PatchAliasMetadata(ctx context.Context, aliasID int64, label, note *string) error {
	var wantedLabel, wantedNote string
	initialized := false
	return s.mutateNativeAlias(ctx, aliasID, func(ctx context.Context, account domain.Account, remote apple.Alias) error {
		return s.nativeHME.NativeHMEUpdateMetadata(ctx, account.ID, remote.AnonymousID, wantedLabel, wantedNote)
	}, func(ctx context.Context, session apple.Session, remote apple.Alias) (apple.Session, error) {
		client, ok := s.client.(interface {
			UpdateMetadata(context.Context, apple.Session, string, string, string) (apple.Session, error)
		})
		if !ok {
			return session, errors.New("Apple metadata update is unavailable")
		}
		return client.UpdateMetadata(ctx, session, remote.AnonymousID, wantedLabel, wantedNote)
	}, func(remote apple.Alias) bool {
		if !initialized {
			wantedLabel, wantedNote = remote.Label, remote.Note
			if label != nil {
				wantedLabel = strings.TrimSpace(*label)
			}
			if note != nil {
				wantedNote = strings.TrimSpace(*note)
			}
			initialized = true
		}
		return remote.Label == wantedLabel && remote.Note == wantedNote
	}, func(local *domain.Alias) {
		if initialized {
			local.Label = wantedLabel
		}
	})
}

func (s *Service) DeactivateAlias(ctx context.Context, aliasID int64) error {
	return s.mutateNativeAlias(ctx, aliasID, func(ctx context.Context, account domain.Account, remote apple.Alias) error {
		return s.nativeHME.NativeHMEDeactivate(ctx, account.ID, remote.AnonymousID)
	}, func(ctx context.Context, session apple.Session, remote apple.Alias) (apple.Session, error) {
		client, ok := s.client.(interface {
			DeactivateAlias(context.Context, apple.Session, string) (apple.Session, error)
		})
		if !ok {
			return session, errors.New("Apple alias deactivation is unavailable")
		}
		return client.DeactivateAlias(ctx, session, remote.AnonymousID)
	}, func(remote apple.Alias) bool { return !remote.IsActive }, func(local *domain.Alias) { local.Enabled = false })
}

func (s *Service) ReactivateAlias(ctx context.Context, aliasID int64) error {
	return s.mutateNativeAlias(ctx, aliasID, func(ctx context.Context, account domain.Account, remote apple.Alias) error {
		return s.nativeHME.NativeHMEReactivate(ctx, account.ID, remote.AnonymousID)
	}, func(ctx context.Context, session apple.Session, remote apple.Alias) (apple.Session, error) {
		client, ok := s.client.(interface {
			ReactivateAlias(context.Context, apple.Session, string) (apple.Session, error)
		})
		if !ok {
			return session, errors.New("Apple alias reactivation is unavailable")
		}
		return client.ReactivateAlias(ctx, session, remote.AnonymousID)
	}, func(remote apple.Alias) bool { return remote.IsActive }, func(local *domain.Alias) { local.Enabled = true })
}

func (s *Service) mutateNativeAlias(ctx context.Context, aliasID int64,
	write func(context.Context, domain.Account, apple.Alias) error,
	legacyWrite func(context.Context, apple.Session, apple.Alias) (apple.Session, error),
	confirmed func(apple.Alias) bool, publish func(*domain.Alias)) (resultErr error) {
	repo, ok := s.repo.(nativeAliasManagementRepository)
	if !ok {
		return errors.New("native alias management persistence is unavailable")
	}
	initial, err := repo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	defer func() { s.reportAccountLock(ctx, initial.AccountID, resultErr) }()
	if native, err := s.nativeHMEForOperation(ctx, initial.AccountID); err != nil {
		return err
	} else if !native {
		return s.mutateWebAlias(ctx, initial, legacyWrite, confirmed, publish)
	}
	err = s.withNativeHMEOperation(ctx, initial.AccountID, func(ctx context.Context, account domain.Account) error {
		local, err := repo.GetAlias(ctx, aliasID)
		if err != nil {
			return err
		}
		if local.AccountID != account.ID || !sameEmail(local.Address, initial.Address) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		if !local.Enabled && local.LastSyncError == domain.AppleAliasConfirmationPending {
			return wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
		}
		proposed := local
		publish(&proposed)
		if !local.Enabled && proposed.Enabled {
			if capacity, ok := s.repo.(interface {
				CountAliasCreationOccupancy(context.Context, int64) (int, error)
			}); ok {
				count, err := capacity.CountAliasCreationOccupancy(ctx, account.ID)
				if err != nil {
					return err
				}
				if count >= domain.MaxEnabledAliasesPerAccount {
					return store.ErrAliasLimit
				}
			}
		}
		remote, found, err := s.nativeRemoteAlias(ctx, account, local.Address)
		if err != nil {
			return err
		}
		if !found || remote.AnonymousID == "" {
			return ErrAliasNotInDirectory
		}
		var writeErr error
		if !confirmed(remote) {
			writeErr = write(ctx, account, remote)
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
		defer cancel()
		remote, found, readErr := s.nativeRemoteAlias(readCtx, account, local.Address)
		if readErr != nil || !found || !confirmed(remote) {
			return errors.Join(mapAppleError(writeErr, false), readErr, wrapError(CodeUpstreamError, ErrUpstream, nil))
		}
		return s.locker.WithAccountLock(readCtx, account.ID, func() error {
			if err := s.nativeAccountUnchanged(readCtx, account); err != nil {
				return err
			}
			current, err := repo.GetAlias(readCtx, aliasID)
			if err != nil {
				return err
			}
			if current.AccountID != account.ID || !sameEmail(current.Address, local.Address) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			publish(&current)
			_, err = repo.UpdateAlias(readCtx, current)
			return err
		})
	})
	if s.allowNativeWebFallback(ctx, initial.AccountID) && s.rememberNativeHMEUnavailable(ctx, initial.AccountID, err) {
		return s.mutateWebAlias(ctx, initial, legacyWrite, confirmed, publish)
	}
	return err
}

func (s *Service) mutateWebAlias(ctx context.Context, initial domain.Alias,
	write func(context.Context, apple.Session, apple.Alias) (apple.Session, error),
	confirmed func(apple.Alias) bool, publish func(*domain.Alias)) error {
	if err := s.ensureHMEOperation(ctx, initial.AccountID, domain.HMEIntentManage, ""); err != nil {
		return err
	}
	repo := s.repo.(nativeAliasManagementRepository)
	return s.withForwardingWebSession(ctx, initial.AccountID, func(ctx context.Context, session *apple.Session) error {
		local, err := repo.GetAlias(ctx, initial.ID)
		if err != nil {
			return err
		}
		if local.AccountID != initial.AccountID || !sameEmail(local.Address, initial.Address) {
			return ErrAccountChanged
		}
		if !local.Enabled && local.LastSyncError == domain.AppleAliasConfirmationPending {
			return ErrAliasConfirmationPending
		}
		proposed := local
		publish(&proposed)
		if !local.Enabled && proposed.Enabled {
			if capacity, ok := s.repo.(interface {
				CountAliasCreationOccupancy(context.Context, int64) (int, error)
			}); ok {
				count, err := capacity.CountAliasCreationOccupancy(ctx, initial.AccountID)
				if err != nil {
					return err
				}
				if count >= domain.MaxEnabledAliasesPerAccount {
					return store.ErrAliasLimit
				}
			}
		}
		read := func(ctx context.Context) (apple.Alias, error) {
			list, returned, err := s.client.ListAliases(ctx, *session)
			if hasAppleSessionState(returned) {
				*session = returned
			}
			if err != nil {
				return apple.Alias{}, mapAppleError(err, false)
			}
			account, err := s.repo.GetAccount(ctx, initial.AccountID)
			if err != nil {
				return apple.Alias{}, err
			}
			aliases, _, err := filterAliases(list, account.Email)
			if err != nil {
				return apple.Alias{}, err
			}
			remote, found := findAppleAlias(aliases, initial.Address)
			if !found || remote.AnonymousID == "" {
				return apple.Alias{}, ErrAliasNotInDirectory
			}
			return remote, nil
		}
		remote, err := read(ctx)
		if err != nil {
			return err
		}
		var writeErr error
		if !confirmed(remote) {
			returned, err := write(ctx, *session, remote)
			writeErr = err
			if hasAppleSessionState(returned) {
				*session = returned
			}
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
		defer cancel()
		remote, err = read(readCtx)
		if err != nil || !confirmed(remote) {
			return errors.Join(mapAppleError(writeErr, false), err, ErrUpstream)
		}
		return s.locker.WithAccountLock(readCtx, initial.AccountID, func() error {
			current, err := repo.GetAlias(readCtx, initial.ID)
			if err != nil {
				return err
			}
			if current.AccountID != initial.AccountID || !sameEmail(current.Address, initial.Address) {
				return ErrAccountChanged
			}
			publish(&current)
			_, err = repo.UpdateAlias(readCtx, current)
			return err
		})
	})
}
