package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"

	"icloud-api/internal/store"
)

func (s *Service) persistAPSToken(ctx context.Context, worker *apsWorker, next store.AppleAPSDevice, previous string, token []byte) error {
	repo, ok := s.repo.(interface {
		RotateAppleAPSToken(context.Context, store.APSTokenRotation) error
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	})
	if !ok {
		return ErrAuthRequired
	}
	// The ACK is published before topic subscription, so a failed write closes
	// the socket without accepting messages under an unrecorded device token.
	if err := s.approvalWorkerFence(ctx, worker); err != nil {
		return err
	}
	device, err := s.repo.GetNativeDevice(ctx, next.AccountID)
	if readinessMissing(err) {
		return repo.RotateAppleAPSToken(ctx, store.APSTokenRotation{LoginID: accountAppleLoginID(worker.account), ProxyRevision: proxyRevision(worker.account), OwnerEpoch: worker.ownerEpoch, PreviousAPSCiphertext: previous, APS: next})
	}
	if err != nil {
		return err
	}
	identity, err := s.cipher.DecryptNativeDevice(next.AccountID, device.DeviceCiphertext, accountAppleLoginID(worker.account))
	if err != nil {
		return err
	}
	change := store.APSTokenRotation{LoginID: accountAppleLoginID(worker.account), ProxyRevision: proxyRevision(worker.account), PreviousAPSCiphertext: previous, PreviousNativeCiphertext: device.DeviceCiphertext, APS: next, Native: device}
	change.OwnerEpoch = worker.ownerEpoch
	identity.APSTokenB64 = base64.StdEncoding.EncodeToString(token)
	change.Native.DeviceCiphertext, err = s.cipher.EncryptNativeDevice(next.AccountID, identity, change.LoginID)
	if err != nil {
		return err
	}
	change.Native.HasAPSCredential = true
	generation, err := repo.GetActiveDeviceGeneration(ctx, next.AccountID)
	if err != nil && !readinessMissing(err) {
		return err
	}
	if err == nil {
		change.PreviousGenerationBundle = generation.EncryptedBundle
		raw, err := s.cipher.DecryptDeviceGeneration(next.AccountID, int64(generation.GenerationNo), generation.EncryptedBundle, change.LoginID)
		if err != nil {
			return err
		}
		defer clear(raw)
		var bundle deviceGenerationBundle
		if json.Unmarshal(raw, &bundle) != nil || bundle.LoginID != change.LoginID || bundle.Identity.IdentifierB64 != identity.IdentifierB64 {
			return ErrAuthRequired
		}
		bundle.Identity.APSTokenB64 = identity.APSTokenB64
		encoded, err := json.Marshal(bundle)
		if err != nil {
			return err
		}
		defer clear(encoded)
		generation.EncryptedBundle, err = s.cipher.EncryptDeviceGeneration(next.AccountID, int64(generation.GenerationNo), encoded, change.LoginID)
		if err != nil {
			return err
		}
		if bundle.Snapshot == nil {
			digest := sha256.Sum256(encoded)
			generation.ProfileSHA256 = hex.EncodeToString(digest[:])
		}
		change.Generation = generation
	}
	return repo.RotateAppleAPSToken(ctx, change)
}
