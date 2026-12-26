package applefamily

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

var ErrAPSCertificateRecoveryRequired = errors.New("APS_CERTIFICATE_RECOVERY_REQUIRED")

func (s *Service) certificateRotationAllowed(ctx context.Context, accountID int64) error {
	repo, ok := s.repo.(interface {
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	})
	if !ok {
		return nil
	}
	generation, err := repo.GetLatestDeviceGeneration(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if generation.Status == "recovery_required" {
		return ErrAPSCertificateRecoveryRequired
	}
	return nil
}

type certificateRotationRepository interface {
	GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	InsertDeviceCandidate(context.Context, store.AccountRuntimeLease, store.DeviceGeneration) (store.DeviceGeneration, error)
	CommitAPSCertificateRotation(context.Context, store.APSCertificateRotation) error
	MarkAPSCertificateRecoveryRequired(context.Context, store.APSCertificateRotation) error
}

func (s *Service) certificateRotationLease(ctx context.Context, accountID, ownerEpoch int64) (store.AccountRuntimeLease, error) {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil || ownerEpoch <= 0 {
		return store.AccountRuntimeLease{}, ErrRuntimeNotOwner
	}
	if err := r.fence(ctx, accountID); err != nil {
		return store.AccountRuntimeLease{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.accounts[accountID]
	if a == nil || a.lease.OwnerEpoch != ownerEpoch || a.draining || a.ctx.Err() != nil {
		return store.AccountRuntimeLease{}, ErrRuntimeNotOwner
	}
	return a.lease, nil
}

// rotateAPSCertificate runs under the scheduler's per-account operation permit.
func (s *Service) rotateAPSCertificate(ctx context.Context, accountID, ownerEpoch int64) error {
	return s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		return s.rotateAPSCertificateWithCodePermit(ctx, accountID, ownerEpoch)
	})
}

func (s *Service) rotateAPSCertificateWithCodePermit(ctx context.Context, accountID, ownerEpoch int64) (rotationErr error) {
	if pending, deviceName, err := s.apsRotationReregisterPending(ctx, accountID); err != nil {
		return err
	} else if pending {
		if err := s.certificateRotationAllowed(ctx, accountID); err != nil {
			return err
		}
		if _, err := s.apsAccount(ctx, accountID); err != nil {
			return err
		}
		if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
			return err
		}
		if _, err := s.registerTrustedDeviceIfIntended(ctx, accountID, deviceName); err != nil {
			if errors.Is(err, store.ErrNativeAccountChanged) {
				return nil
			}
			return err
		}
		if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
			return err
		}
		_, err = s.ConnectAPS(ctx, accountID, 0)
		return err
	}
	due, err := s.apsCertificateRotationDue(ctx, accountID)
	if err != nil || !due {
		return err
	}
	repo, ok := s.repo.(certificateRotationRepository)
	if !ok {
		return nil
	}
	var account domain.Account
	var native domain.NativeDevice
	var aps store.AppleAPSDevice
	var previous store.DeviceGeneration
	var lease store.AccountRuntimeLease
	var identity domain.NativeDeviceSecrets
	var selected *applenative.DeviceSidecarClient
	var sourceSession domain.NativeSession
	var sessionMissing bool
	var rawID []byte
	var mac []byte
	defer func() { clear(rawID) }()
	ready := false
	prepare := func(allowLegacyRecover bool) (bool, error) {
		needsLegacyRecover := false
		lockErr := s.withAccountLock(ctx, accountID, func() error {
			due, err := s.apsCertificateRotationDue(ctx, accountID)
			if err != nil || !due {
				return err
			}
			account, err = s.apsAccount(ctx, accountID)
			if err != nil {
				return err
			}
			native, err = s.repo.GetNativeDevice(ctx, accountID)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if native.Provider != "sidecar_adi" {
				return nil
			}
			if s.sidecar == nil && s.sidecarPool == nil {
				return applenative.ErrSidecarNotConfigured
			}
			aps, err = s.repo.GetAppleAPSDevice(ctx, accountID)
			if err != nil {
				return err
			}
			previous, err = repo.GetActiveDeviceGeneration(ctx, accountID)
			if errors.Is(err, store.ErrNotFound) {
				if allowErr := s.certificateRotationAllowed(ctx, accountID); allowErr != nil {
					return allowErr
				}
				expired := aps.Enabled && !aps.CertNotAfter.IsZero() && !aps.CertNotAfter.After(s.now())
				if !expired {
					return nil
				}
				if allowLegacyRecover && aps.DeviceRegistered && native.Provisioned {
					needsLegacyRecover = true
					return nil
				}
				return ErrAPSCertificateRecoveryRequired
			}
			if err != nil {
				return err
			}
			if previous.Provider != "sidecar_adi" {
				return nil
			}
			lease, err = s.certificateRotationLease(ctx, accountID, ownerEpoch)
			if err != nil {
				return err
			}
			if !aps.Enabled || previous.DeviceIDHash != native.DeviceIDHash {
				return ErrAPSNotConfigured
			}
			identity, err = s.cipher.DecryptNativeDevice(accountID, native.DeviceCiphertext, accountAppleLoginID(account))
			if err != nil {
				return ErrAuthRequired
			}
			rawID, err = decodeDeviceID(identity.IdentifierB64)
			if err != nil {
				return err
			}
			if strings.TrimSpace(identity.SerialNumber) == "" {
				return ErrAuthRequired
			}
			selected, err = s.accountSidecar(ctx, account, identity)
			if err != nil {
				return err
			}
			if selected == nil {
				return applenative.ErrSidecarNotConfigured
			}
			mac, err = s.persistentDeviceMAC(ctx, accountID, identity)
			if err != nil {
				return err
			}
			sourceSession, err = s.repo.GetNativeSession(ctx, accountID)
			sessionMissing = readinessMissing(err)
			if err != nil && !sessionMissing {
				return err
			}
			ready = true
			return nil
		})
		return needsLegacyRecover, lockErr
	}
	needsLegacyRecover, err := prepare(true)
	if err != nil {
		return err
	}
	if needsLegacyRecover {
		if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
			return err
		}
		migrated, migErr := s.migrateExpiredLegacySidecarGeneration(ctx, accountID)
		if migErr != nil {
			return migErr
		}
		if !migrated {
			return ErrAPSCertificateRecoveryRequired
		}
		if _, err := prepare(false); err != nil {
			return err
		}
	}
	if !ready {
		return nil
	}
	sameSession := func(readCtx context.Context) error {
		current, err := s.repo.GetNativeSession(readCtx, accountID)
		if sessionMissing && readinessMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if sessionMissing || current.SessionCiphertext != sourceSession.SessionCiphertext || current.Status != sourceSession.Status || current.AppleID != sourceSession.AppleID {
			return store.ErrNativeAccountChanged
		}
		return nil
	}
	checkSources := func(readCtx context.Context) error {
		if _, err := s.certificateRotationLease(readCtx, accountID, ownerEpoch); err != nil {
			return err
		}
		current, err := s.repo.GetAccount(readCtx, accountID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(account, current) || account.MailboxConfigVersion != current.MailboxConfigVersion {
			return store.ErrNativeAccountChanged
		}
		currentNative, err := s.repo.GetNativeDevice(readCtx, accountID)
		if err != nil {
			return err
		}
		currentAPS, err := s.repo.GetAppleAPSDevice(readCtx, accountID)
		if err != nil {
			return err
		}
		currentGeneration, err := repo.GetActiveDeviceGeneration(readCtx, accountID)
		if err != nil {
			return err
		}
		if currentNative.DeviceCiphertext != native.DeviceCiphertext || currentNative.Provider != native.Provider || currentNative.DeviceIDHash != native.DeviceIDHash ||
			!currentAPS.Enabled || currentAPS.Ciphertext != aps.Ciphertext || currentGeneration != previous {
			return store.ErrDeviceFirstConflict
		}
		return sameSession(readCtx)
	}
	// Wait for the old listener's final database write without holding the account lock.
	s.apsMu.Lock()
	existingWorker := s.apsWorkers[accountID]
	wasRunning := existingWorker != nil && existingWorker.ctx.Err() == nil
	s.apsMu.Unlock()
	s.stopAPS(accountID, true)
	change := store.APSCertificateRotation{
		Lease: lease, LoginID: accountAppleLoginID(account), ProxyRevision: proxyRevision(account),
		PreviousGeneration: previous, PreviousAPSCiphertext: aps.Ciphertext, PreviousNativeCiphertext: native.DeviceCiphertext,
	}
	// 仅在真正准备调用 ProvisionAPS 变更远端/Sidecar 凭据后失败且未提交时才标记需恢复；
	// 凭据尚未发生任何变更前的失败不应误标 recovery_required，并应尽量恢复原有 APS 监听。
	committed := false
	credentialsMutated := false
	defer func() {
		if rotationErr == nil || committed {
			return
		}
		repairCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if !credentialsMutated {
			if wasRunning {
				if _, leaseErr := s.certificateRotationLease(repairCtx, accountID, ownerEpoch); leaseErr == nil {
					_, _ = s.ConnectAPS(repairCtx, accountID, 0)
				}
			}
			return
		}
		markErr := s.withAccountLock(repairCtx, accountID, func() error {
			if err := sameSession(repairCtx); err != nil {
				return err
			}
			return repo.MarkAPSCertificateRecoveryRequired(repairCtx, change)
		})
		rotationErr = errors.Join(ErrAPSCertificateRecoveryRequired, rotationErr, markErr)
	}()
	if err := s.withAccountLock(ctx, accountID, func() error { return checkSources(ctx) }); err != nil {
		return err
	}
	if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
		return err
	}
	minted, err := selected.ProvisionAPSForceRenew(ctx, rawID, identity.SerialNumber, applenative.ResolveDeviceHardwareProfile(identity))
	if err != nil {
		if !errors.Is(err, applenative.ErrSidecarProfileUnchanged) {
			credentialsMutated = true
		}
		return err
	}
	credentialsMutated = true
	keyBytes := []byte(minted.PrivateKeyPEM)
	defer clear(keyBytes)
	credentials, err := applenative.ParseAPSCredentials([]byte(minted.CertificatePEM), keyBytes, s.now())
	if err != nil {
		return err
	}
	if !credentials.NotAfter().After(aps.CertNotAfter) || !credentials.NotAfter().After(s.now().Add(7*24*time.Hour)) {
		return applenative.ErrAPSCredential
	}
	tokenHex := strings.ToLower(strings.TrimSpace(minted.PushTokenHex))
	token, err := apsTokenFromHex(tokenHex)
	if err != nil || len(token) != 32 {
		return applenative.ErrAPSCredential
	}
	defer clear(token)
	snapshot, err := selected.ExportSnapshot(ctx, rawID)
	if err != nil {
		return err
	}
	identity.APSTokenB64 = base64.StdEncoding.EncodeToString(token)
	bundle, err := json.Marshal(deviceGenerationBundle{LoginID: accountAppleLoginID(account), Identity: identity, Snapshot: &snapshot})
	if err != nil {
		return err
	}
	defer clear(bundle)
	nextNative := native
	nextNative.DeviceCiphertext, err = s.cipher.EncryptNativeDevice(accountID, identity, accountAppleLoginID(account))
	if err != nil {
		return err
	}
	nextNative.Provisioned, nextNative.HasAPSCredential = true, true
	nextAPS := aps
	nextAPS.Ciphertext, err = s.cipher.EncryptAppleAPS(accountID, secure.AppleAPSSecrets{
		CertificatePEM: minted.CertificatePEM, PrivateKeyPEM: minted.PrivateKeyPEM, PushTokenHex: tokenHex,
		MACAddress: mac,
	})
	if err != nil {
		return err
	}
	nextAPS.CertSubject, nextAPS.CertNotAfter, nextAPS.Fingerprint = apsSafeSubject(credentials.Subject()), credentials.NotAfter(), apsFingerprint(tokenHex)
	change.Native, change.APS = nextNative, nextAPS
	err = s.withAccountLock(ctx, accountID, func() error {
		if err := checkSources(ctx); err != nil {
			return err
		}
		candidate, err := repo.InsertDeviceCandidate(ctx, lease, store.DeviceGeneration{
			AccountID: accountID, ProfileRevision: 1, Provider: "sidecar_adi", DeviceIDHash: native.DeviceIDHash,
			KeyID: s.cipher.ActiveKeyID(), ProfileSHA256: snapshot.SHA256,
		})
		if err != nil {
			return err
		}
		change.Candidate = candidate
		change.Candidate.EncryptedBundle, err = s.cipher.EncryptDeviceGeneration(accountID, int64(candidate.GenerationNo), bundle, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
			return err
		}
		if err := repo.CommitAPSCertificateRotation(ctx, change); err != nil {
			return err
		}
		committed = true
		s.removeChallenge(accountID)
		s.cancelMemberAdds(accountID)
		s.clearAccountCircles(accountID, "device_rotated")
		return nil
	})
	if err != nil {
		return err
	}
	shouldReregister := aps.DeviceRegistered || aps.RotationReregisterPending
	s.notifyRuntimePlanChanged(accountID)
	if shouldReregister {
		if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
			return err
		}
		if _, err := s.registerTrustedDeviceIfIntended(ctx, accountID, aps.DeviceName); err != nil {
			if !errors.Is(err, store.ErrNativeAccountChanged) {
				return err
			}
		}
	}
	if _, err := s.certificateRotationLease(ctx, accountID, ownerEpoch); err != nil {
		return err
	}
	_, err = s.ConnectAPS(ctx, accountID, 0)
	return err
}

func (s *Service) apsRotationReregisterPending(ctx context.Context, accountID int64) (bool, string, error) {
	aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if !aps.Enabled || !aps.RotationReregisterPending || aps.DeviceRegistered {
		return false, "", nil
	}
	if aps.CertNotAfter.IsZero() || !aps.CertNotAfter.After(s.now().Add(7*24*time.Hour)) {
		return false, "", nil
	}
	return true, aps.DeviceName, nil
}

func (s *Service) apsCertificateRotationDue(ctx context.Context, accountID int64) (bool, error) {
	aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return aps.Enabled && !aps.CertNotAfter.IsZero() && !aps.CertNotAfter.After(s.now().Add(7*24*time.Hour)), nil
}
