package hmesync

import (
	"context"
	"errors"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type automaticLoginDeviceGenerationReader interface {
	GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
}

// Explicit unfinished onboarding pauses first login on each channel. Existing
// successful channels and installations without device records keep renewing.
func (s *Service) requireAutomaticFirstLoginReady(ctx context.Context, id int64, channel string) error {
	if activeReader, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		active, err := activeReader.GetActiveDeviceGeneration(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return localCodeError(ctx, err)
		}
		if err == nil && active.Status == "active" && active.EncryptedBundle != "" && !active.ActivatedAt.IsZero() {
			return nil
		}
	}
	repo, ok := s.repo.(automaticLoginDeviceGenerationReader)
	if !ok {
		return nil
	}
	generation, generationErr := repo.GetLatestDeviceGeneration(ctx, id)
	if errors.Is(generationErr, store.ErrNotFound) {
		return nil
	}
	if generationErr == nil && generation.Status == "active" && generation.EncryptedBundle != "" && !generation.ActivatedAt.IsZero() {
		return nil
	}
	succeeded, err := s.automaticChannelHasLoginHistory(ctx, id, channel)
	if err != nil {
		return localCodeError(ctx, err)
	}
	if succeeded {
		return nil
	}
	if generationErr != nil {
		return localCodeError(ctx, generationErr)
	}
	return localCodeUnavailable()
}

func (s *Service) automaticChannelHasLoginHistory(ctx context.Context, id int64, channel string) (bool, error) {
	state, err := s.repo.(automaticLoginRepository).GetAccountAutoLoginState(ctx, id, channel)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	if err == nil && state.LastSuccessAt != nil && !state.LastSuccessAt.IsZero() {
		return true, nil
	}
	var record domain.AppleWebSession
	if channel == domain.AutoLoginChannelAppleAccount {
		if repo, ok := s.repo.(accountSessionRepository); ok {
			record, err = repo.GetAppleAccountSession(ctx, id)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return false, err
			}
			if err == nil && successfulAutomaticSessionRecord(record) {
				return true, nil
			}
		}
		// Legacy Web envelopes can carry a successful independent ACC session.
		managed, err := s.readAccountManagementSession(ctx, id)
		if errors.Is(err, store.ErrNotFound) || Code(err) == CodeAccountSessionExpired {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return managed != nil && managed.APIKey != "" && !managed.AuthenticatedAt.IsZero(), nil
	}
	record, err = s.repo.GetAppleWebSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return successfulAutomaticSessionRecord(record), nil
}

func successfulAutomaticSessionRecord(record domain.AppleWebSession) bool {
	return record.Authenticated || record.LastValidatedAt != nil && !record.LastValidatedAt.IsZero()
}
