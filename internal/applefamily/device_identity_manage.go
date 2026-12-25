package applefamily

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (s *Service) ReplaceDeviceIdentity(ctx context.Context, accountID, adminID int64, input DeviceIdentityInput) (APSStatus, error) {
	var result APSStatus
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		return s.withFamilyOperationContext(ctx, accountID, 0, func(ctx context.Context) error {
			if err := s.replaceDeviceIdentity(ctx, accountID, input); err != nil {
				return err
			}
			var err error
			result, err = s.GetAPSStatus(ctx, accountID, adminID)
			return err
		})
	})
	return result, err
}

func (s *Service) replaceDeviceIdentity(ctx context.Context, accountID int64, input DeviceIdentityInput) error {
	for attempt := 0; attempt < 64; attempt++ {
		err := s.replaceDeviceIdentityOnce(ctx, accountID, input)
		if !errors.Is(err, store.ErrDeviceIdentityConflict) || input.DeviceName != "" || !input.RegenerateIdentity && (input.SerialNumber != "" || input.IdentifierB64 != "") {
			return err
		}
	}
	return store.ErrDeviceIdentityConflict
}

func (s *Service) replaceDeviceIdentityOnce(ctx context.Context, accountID int64, input DeviceIdentityInput) error {
	var oldID []byte
	defer func() { clear(oldID) }()
	var cleanup *applenative.DeviceSidecarClient
	var stoppedWorker *apsWorker
	err := s.withFamilySourceLocks(ctx, accountID, 0, func() error {
		account, err := s.apsAccount(ctx, accountID)
		if err != nil {
			return err
		}
		old, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		if (aps.AccountID != 0 || old.HasAPSCredential) && !input.ConfirmReplace {
			return store.ErrDeviceReplaceConfirmRequired
		}
		if input.PresetID != "" {
			if _, err := applenative.ResolveDevicePresetForCreation(input.PresetID); err != nil {
				return err
			}
		}
		identity, err := s.generateDeviceIdentity(ctx, accountID, input)
		if err != nil {
			return err
		}
		if old.DeviceCiphertext == "" && aps.AccountID == 0 && !old.HasAPSCredential {
			identity.ProfileVersion = 2
		}
		if old.DeviceCiphertext != "" {
			previous, err := s.cipher.DecryptNativeDevice(accountID, old.DeviceCiphertext, accountAppleLoginID(account))
			if err != nil {
				return ErrAuthRequired
			}
			identity.ProfileVersion = previous.ProfileVersion
			oldID, err = base64.StdEncoding.DecodeString(previous.IdentifierB64)
			if err != nil || len(oldID) != 16 {
				return ErrAuthRequired
			}
			// Removing the old profile must never remove a newly published profile.
			if identity.IdentifierB64 == previous.IdentifierB64 && (aps.AccountID != 0 || old.HasAPSCredential) {
				return store.ErrDeviceIdentityConflict
			}
			if s.sidecar != nil && identity.IdentifierB64 != previous.IdentifierB64 {
				cleanup, err = s.selectedSidecar(ctx, account)
				if err != nil {
					return err
				}
			}
		}
		provider := "remote_v3"
		if s.sidecar != nil {
			provider = "sidecar_adi"
			identity.AdiPBB64 = ""
		}
		ciphertext, err := s.cipher.EncryptNativeDevice(accountID, identity, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		hash, _ := deviceIdentityHash(identity.IdentifierB64)
		repo, ok := s.repo.(uniqueIdentityRepository)
		if !ok {
			return ErrAccountUnavailable
		}
		// All conflict checks precede effects on the active listener.
		if err := repo.PublishUniqueNativeDevice(ctx, old.DeviceCiphertext, domain.NativeDevice{
			AccountID: accountID, Provider: provider, DeviceIDHash: hash, DeviceCiphertext: ciphertext,
		}, accountAppleLoginID(account), proxyRevision(account), true, input.ConfirmReplace, func(peers []store.NativeIdentityPeer) error {
			return s.checkIdentityPeers(identity, peers)
		}); err != nil {
			return err
		}
		stoppedWorker = s.detachAPSWorker(accountID, true)
		s.removeChallenge(accountID)
		s.cancelMemberAdds(accountID)
		s.clearAccountCircles(accountID, "device_rotated")
		return nil
	})
	s.waitAPSWorkerStopped(stoppedWorker)
	if err != nil {
		return err
	}
	if err := s.evictRuntimeAccountLocked(ctx, accountID); err != nil {
		return err
	}
	if cleanup != nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := cleanup.DeleteProfile(cleanCtx, oldID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) provisionIdentityChange(ctx context.Context, accountID int64, input DeviceIdentityInput) (bool, error) {
	if !input.requested() {
		return false, nil
	}
	if input.PresetID != "" {
		if _, err := applenative.ResolveDevicePresetForCreation(input.PresetID); err != nil {
			return false, err
		}
	}
	account, err := s.apsAccount(ctx, accountID)
	if err != nil {
		return false, err
	}
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if readinessMissing(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return false, ErrAuthRequired
	}
	return input.RegenerateIdentity || input.PresetID != "" && input.PresetID != identity.DevicePresetID ||
		input.IdentifierB64 != "" && input.IdentifierB64 != identity.IdentifierB64 ||
		input.SerialNumber != "" && input.SerialNumber != identity.SerialNumber ||
		input.DeviceName != "" && strings.TrimSpace(input.DeviceName) != identity.PreferredDeviceName, nil
}

// ProvisionAPSWithIdentity preserves the empty-body API while applying the same
// replacement confirmation and atomic invalidation as the explicit PUT endpoint.
func (s *Service) ProvisionAPSWithIdentity(ctx context.Context, accountID, adminID int64, input DeviceIdentityInput) (APSStatus, error) {
	var result APSStatus
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		return s.withFamilyOperationContext(ctx, accountID, 0, func(ctx context.Context) error {
			change, err := s.provisionIdentityChange(ctx, accountID, input)
			if err != nil {
				return err
			}
			if change {
				if err := s.replaceDeviceIdentity(ctx, accountID, input); err != nil {
					return err
				}
			}
			result, err = s.provisionAPS(ctx, accountID, adminID)
			return err
		})
	})
	return result, err
}
