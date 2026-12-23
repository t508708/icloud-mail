package applefamily

import (
	"context"
	"errors"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type authDeviceSource struct {
	device          domain.NativeDevice
	generation      int
	generationKnown bool
}

func (s *Service) captureAuthDevice(ctx context.Context, accountID int64) (*authDeviceSource, error) {
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	source := &authDeviceSource{device: device}
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		source.generation, source.generationKnown = generation.GenerationNo, true
	}
	return source, nil
}

func (s *Service) checkAuthDevice(ctx context.Context, account domain.Account, source *authDeviceSource) error {
	if source == nil {
		return nil
	}
	device, err := s.repo.GetNativeDevice(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return store.ErrNativeAccountChanged
	}
	if err != nil {
		return err
	}
	before := source.device
	if before.DeviceIDHash != device.DeviceIDHash || before.Provider != device.Provider || before.HasAPSCredential && !device.HasAPSCredential {
		return store.ErrNativeAccountChanged
	}
	if before.DeviceCiphertext != device.DeviceCiphertext {
		original, err := s.cipher.DecryptNativeDevice(account.ID, before.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return store.ErrNativeAccountChanged
		}
		current, err := s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil || !samePersistentDeviceIdentity(original, current) || original.APSTokenB64 != "" && original.APSTokenB64 != current.APSTokenB64 || original.APSCertPEM != "" && current.APSCertPEM == "" || original.APSKeyPEM != "" && current.APSKeyPEM == "" {
			return store.ErrNativeAccountChanged
		}
	}
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok && source.generationKnown {
		generation, err := repo.GetActiveDeviceGeneration(ctx, account.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if generation.GenerationNo != source.generation {
			return store.ErrNativeAccountChanged
		}
	}
	return nil
}
