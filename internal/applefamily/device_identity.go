package applefamily

import (
	"context"
	"errors"
	"reflect"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func samePersistentDeviceIdentity(before, after domain.NativeDeviceSecrets) bool {
	return before.IdentifierB64 == after.IdentifierB64 && before.SerialNumber == after.SerialNumber &&
		before.PreferredDeviceName == after.PreferredDeviceName && before.ProfileVersion == after.ProfileVersion &&
		before.IdentityVersion == after.IdentityVersion && before.DevicePresetID == after.DevicePresetID &&
		before.PresetRevision == after.PresetRevision && reflect.DeepEqual(before.HardwareProfile, after.HardwareProfile)
}

func (s *Service) saveNativeDeviceIdentity(ctx context.Context, expected string, row domain.NativeDevice, appleID string, revision int64) error {
	if repo, ok := s.repo.(uniqueIdentityRepository); ok && expected == "" {
		identity, err := s.cipher.DecryptNativeDevice(row.AccountID, row.DeviceCiphertext, appleID)
		if err != nil {
			return err
		}
		return repo.PublishUniqueNativeDevice(ctx, expected, row, appleID, revision, false, false, func(peers []store.NativeIdentityPeer) error {
			return s.checkIdentityPeers(identity, peers)
		})
	}
	if repo, ok := s.repo.(interface {
		CompareAndSwapNativeDeviceForAccount(context.Context, string, domain.NativeDevice, string, int64) error
	}); ok {
		return repo.CompareAndSwapNativeDeviceForAccount(ctx, expected, row, appleID, revision)
	}
	current, err := s.repo.GetNativeDevice(ctx, row.AccountID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if expected != current.DeviceCiphertext {
		return store.ErrNativeAccountChanged
	}
	return s.repo.SaveNativeDeviceForAccount(ctx, row, appleID, revision)
}
