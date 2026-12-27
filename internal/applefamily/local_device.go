package applefamily

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type LocalDeviceStatus struct {
	OnboardingCompleted bool   `json:"onboarding_completed"`
	ActiveGeneration    int    `json:"active_generation"`
	LocalCodeEligible   bool   `json:"local_code_eligible"`
	CloudDeviceVisible  bool   `json:"cloud_device_visible"`
	VerificationOwner   string `json:"verification_owner"`
	NativeSessionStatus string `json:"native_session_status"`
	ReasonCode          string `json:"reason_code"`
}

// GetLocalDeviceStatus reads persisted device material without contacting Apple
// or the sidecar. Native session expiry does not revoke a registered local device.
func (s *Service) GetLocalDeviceStatus(ctx context.Context, accountID int64) (LocalDeviceStatus, error) {
	status := LocalDeviceStatus{
		NativeSessionStatus: "login_required",
		ReasonCode:          "ONBOARDING_INCOMPLETE",
		VerificationOwner:   "external_or_sms",
	}
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok {
		return status, nil
	}
	err := s.withAccountLock(ctx, accountID, func() error {
		account, err := s.repo.GetAccount(ctx, accountID)
		if readinessMissing(err) {
			status.ReasonCode = "ACCOUNT_UNAVAILABLE"
			return nil
		}
		if err != nil {
			return err
		}
		if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
			status.ReasonCode = "ACCOUNT_UNAVAILABLE"
			return nil
		}
		status.NativeSessionStatus, err = s.localNativeSessionStatus(ctx, account)
		if err != nil {
			return err
		}
		generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if readinessMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		status.ActiveGeneration = generation.GenerationNo
		if generation.Status != "active" || generation.EncryptedBundle == "" || generation.ActivatedAt.IsZero() {
			return nil
		}
		if s.cipher == nil {
			status.ReasonCode = "DEVICE_CIPHER_UNAVAILABLE"
			return nil
		}
		status.ReasonCode = "DEVICE_IDENTITY_INVALID"
		device, err := s.repo.GetNativeDevice(ctx, accountID)
		if readinessMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !device.Provisioned || generation.DeviceIDHash != device.DeviceIDHash {
			return nil
		}
		identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return nil
		}
		identifier, err := decodeDeviceID(identity.IdentifierB64)
		if err != nil {
			return nil
		}
		digest := sha256.Sum256(identifier)
		clear(identifier)
		if identity.SerialNumber == "" || device.DeviceIDHash != hex.EncodeToString(digest[:8]) ||
			identity.DevicePresetID != "" && (identity.HardwareProfile == nil || identity.PresetRevision < 1) {
			return nil
		}
		status.ReasonCode = "DEVICE_BUNDLE_INVALID"
		bundleBytes, err := s.cipher.DecryptDeviceGeneration(accountID, int64(generation.GenerationNo), generation.EncryptedBundle, accountAppleLoginID(account))
		if err != nil {
			return nil
		}
		defer clear(bundleBytes)
		var bundle deviceGenerationBundle
		if json.Unmarshal(bundleBytes, &bundle) != nil || !deviceBundleMatchesIdentity(bundle, accountAppleLoginID(account), identity) {
			return nil
		}
		status.OnboardingCompleted = true
		if s.sidecar == nil {
			status.ReasonCode = "SIDECAR_NOT_CONFIGURED"
			return nil
		}
		status.ReasonCode = "APS_NOT_CONFIGURED"
		aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if readinessMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !aps.Enabled {
			return nil
		}
		if !aps.DeviceRegistered {
			status.ReasonCode = "APS_NOT_REGISTERED"
			return nil
		}
		status.CloudDeviceVisible = true
		if !aps.CertNotAfter.After(s.now()) {
			status.ReasonCode = "APS_CERTIFICATE_EXPIRED"
			return nil
		}
		status.ReasonCode = "APS_CREDENTIAL_INVALID"
		credentials, err := s.cipher.DecryptAppleAPS(accountID, aps.Ciphertext)
		if err != nil {
			return nil
		}
		key := []byte(credentials.PrivateKeyPEM)
		defer clear(key)
		_, err = applenative.ParseAPSCredentials([]byte(credentials.CertificatePEM), key, s.now())
		if err != nil {
			return nil
		}
		token, err := apsTokenFromHex(credentials.PushTokenHex)
		defer clear(token)
		if err != nil || len(token) != 32 {
			return nil
		}
		if identity.APSTokenB64 != "" {
			identityToken, err := base64.StdEncoding.DecodeString(identity.APSTokenB64)
			defer clear(identityToken)
			if err != nil || !bytes.Equal(identityToken, token) {
				return nil
			}
		}
		status.LocalCodeEligible = true
		status.VerificationOwner = "local_virtual_device"
		status.ReasonCode = ""
		return nil
	})
	return status, err
}

func (s *Service) localNativeSessionStatus(ctx context.Context, account domain.Account) (string, error) {
	native, err := s.repo.GetNativeSession(ctx, account.ID)
	if readinessMissing(err) {
		return "login_required", nil
	}
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(native.AppleID, accountAppleLoginID(account)) || native.Status == "" {
		return "login_required", nil
	}
	if native.Status != "authenticated" {
		return native.Status, nil
	}
	if s.cipher == nil {
		return "login_required", nil
	}
	session, err := s.cipher.DecryptNativeSession(account.ID, native.SessionCiphertext, accountAppleLoginID(account))
	if err != nil || !strings.EqualFold(session.AppleID, accountAppleLoginID(account)) || session.DSID == "" || session.MMEAuthToken == "" {
		return "login_required", nil
	}
	return "authenticated", nil
}

type bootstrapLocalDeviceReadyContextKey struct{}

func withBootstrapLocalDeviceReady(ctx context.Context, accountID int64) context.Context {
	if accountID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, bootstrapLocalDeviceReadyContextKey{}, accountID)
}

func hasBootstrapLocalDeviceReady(ctx context.Context, accountID int64) bool {
	if ctx == nil || accountID <= 0 {
		return false
	}
	id, ok := ctx.Value(bootstrapLocalDeviceReadyContextKey{}).(int64)
	return ok && id == accountID
}

func (s *Service) bootstrapAPSDeviceReady(ctx context.Context, accountID int64) (bool, error) {
	if s == nil || s.sidecar == nil || s.cipher == nil || s.repo == nil {
		return false, nil
	}
	var ready bool
	err := s.withAccountLock(ctx, accountID, func() error {
		account, err := s.repo.GetAccount(ctx, accountID)
		if readinessMissing(err) || err != nil {
			return err
		}
		if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
			return nil
		}
		device, err := s.repo.GetNativeDevice(ctx, accountID)
		if readinessMissing(err) || err != nil {
			return err
		}
		if !device.Provisioned || device.DeviceCiphertext == "" {
			return nil
		}
		if repo, ok := s.repo.(deviceFirstRepository); ok {
			latest, latestErr := repo.GetLatestDeviceGeneration(ctx, accountID)
			if latestErr != nil {
				if errors.Is(latestErr, store.ErrNotFound) {
					return nil
				}
				return latestErr
			}
			if (latest.Status != "candidate" && latest.Status != "active") ||
				latest.DeviceIDHash == "" || latest.DeviceIDHash != device.DeviceIDHash {
				return nil
			}
		}
		identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return nil
		}
		aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if readinessMissing(err) || err != nil {
			return err
		}
		if !aps.Enabled || !aps.DeviceRegistered || !aps.CertNotAfter.After(s.now()) {
			return nil
		}
		credentials, err := s.cipher.DecryptAppleAPS(accountID, aps.Ciphertext)
		if err != nil {
			return nil
		}
		key := []byte(credentials.PrivateKeyPEM)
		defer clear(key)
		if _, err := applenative.ParseAPSCredentials([]byte(credentials.CertificatePEM), key, s.now()); err != nil {
			return nil
		}
		token, err := apsTokenFromHex(credentials.PushTokenHex)
		defer clear(token)
		if err != nil || len(token) != 32 {
			return nil
		}
		if identity.APSTokenB64 != "" {
			identityToken, err := base64.StdEncoding.DecodeString(identity.APSTokenB64)
			defer clear(identityToken)
			if err != nil || !bytes.Equal(identityToken, token) {
				return nil
			}
		}
		ready = true
		return nil
	})
	if readinessMissing(err) {
		return false, nil
	}
	return ready, err
}

func (s *Service) LocalDeviceReady(ctx context.Context, accountID int64) (bool, error) {
	status, err := s.GetLocalDeviceStatus(ctx, accountID)
	if err != nil || status.LocalCodeEligible || !hasBootstrapLocalDeviceReady(ctx, accountID) {
		return status.LocalCodeEligible, err
	}
	return s.bootstrapAPSDeviceReady(ctx, accountID)
}

func deviceBundleMatchesIdentity(bundle deviceGenerationBundle, loginID string, identity domain.NativeDeviceSecrets) bool {
	if !strings.EqualFold(bundle.LoginID, loginID) ||
		bundle.Identity.IdentifierB64 != identity.IdentifierB64 ||
		bundle.Identity.SerialNumber != identity.SerialNumber ||
		bundle.Identity.DevicePresetID != identity.DevicePresetID ||
		bundle.Identity.PresetRevision != identity.PresetRevision ||
		(bundle.Identity.HardwareProfile == nil) != (identity.HardwareProfile == nil) {
		return false
	}
	if identity.HardwareProfile != nil && *bundle.Identity.HardwareProfile != *identity.HardwareProfile {
		return false
	}
	return true
}

type inDeviceOnboardContextKey struct{}

func (s *Service) hasActiveDeviceOnboardChallenge(ctx context.Context, accountID int64) (bool, error) {
	now := s.now()
	s.challengeMu.Lock()
	ch := s.challenges[accountID]
	activeMem := ch != nil && !ch.retired && ch.onboarding && now.Before(ch.expiresAt)
	s.challengeMu.Unlock()
	if activeMem {
		return true, nil
	}
	if repo, ok := s.repo.(challengeRepository); ok {
		rows, err := repo.ListAuthChallenges(ctx, "pending", accountID, "device_onboard", 20)
		if err != nil {
			if readinessMissing(err) {
				return false, nil
			}
			return false, err
		}
		for _, row := range rows {
			if row.AccountID == accountID && row.Purpose == "device_onboard" && row.Status == "pending" && now.Before(row.ExpiresAt) {
				return true, nil
			}
		}
	}
	return false, nil
}

// MigrateLegacyTrustedDevice idempotently upgrades or synchronizes a trusted local
// virtual device when the account either has zero device_generations rows, has an
// unactivated candidate row for the exact same authenticated & APS-registered device,
// or needs an in-place bundle sync for the active generation of the same device.
// Retired or recovery_required generations are never revived.
func (s *Service) MigrateLegacyTrustedDevice(ctx context.Context, accountID int64) (bool, error) {
	return s.migrateLegacyTrustedDevice(ctx, accountID, false)
}

// migrateExpiredLegacySidecarGeneration 为证书已过期但身份与私钥完整一致的已注册旧 sidecar_adi 设备
// 建立受保护的 active generation 基线，使后续强制续证与原子提交有据可依。
func (s *Service) migrateExpiredLegacySidecarGeneration(ctx context.Context, accountID int64) (bool, error) {
	return s.migrateLegacyTrustedDevice(ctx, accountID, true)
}

func (s *Service) migrateLegacyTrustedDevice(ctx context.Context, accountID int64, allowExpiredAPS bool) (bool, error) {
	if activeOnboard, _ := ctx.Value(inDeviceOnboardContextKey{}).(bool); activeOnboard {
		return false, nil
	}
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok || s.cipher == nil {
		return false, nil
	}
	var (
		account                  domain.Account
		loginID                  string
		device                   domain.NativeDevice
		identity                 domain.NativeDeviceSecrets
		rawID                    []byte
		expectedDeviceCiphertext string
		priorLatest              store.DeviceGeneration
		hasPriorLatest           bool
		eligible                 bool
	)
	err := s.withAccountLock(ctx, accountID, func() error {
		var err error
		account, err = s.repo.GetAccount(ctx, accountID)
		if readinessMissing(err) || err != nil {
			return err
		}
		if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
			return nil
		}
		latest, latestErr := repo.GetLatestDeviceGeneration(ctx, accountID)
		if latestErr != nil && !errors.Is(latestErr, store.ErrNotFound) {
			return latestErr
		}
		hasPriorLatest = latestErr == nil
		priorLatest = latest
		if hasPriorLatest && latest.Status != "candidate" && latest.Status != "active" {
			// Never revive retired or recovery_required generations.
			return nil
		}
		device, err = s.repo.GetNativeDevice(ctx, accountID)
		if readinessMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !device.Provisioned || device.Provider != "sidecar_adi" || device.DeviceCiphertext == "" {
			return nil
		}
		if hasPriorLatest && latest.DeviceIDHash != "" && latest.DeviceIDHash != device.DeviceIDHash {
			return nil
		}
		loginID = accountAppleLoginID(account)
		identity, err = s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, loginID)
		if err != nil {
			return nil
		}
		identifier, err := decodeDeviceID(identity.IdentifierB64)
		if err != nil {
			return nil
		}
		digest := sha256.Sum256(identifier)
		if identity.SerialNumber == "" || device.DeviceIDHash != hex.EncodeToString(digest[:8]) ||
			(identity.DevicePresetID != "" && (identity.HardwareProfile == nil || identity.PresetRevision < 1)) {
			clear(identifier)
			return nil
		}
		if hasPriorLatest {
			switch latest.Status {
			case "candidate":
				activeOnboard, activeErr := s.hasActiveDeviceOnboardChallenge(ctx, accountID)
				if activeErr != nil {
					clear(identifier)
					return activeErr
				}
				if activeOnboard {
					clear(identifier)
					return nil
				}
				nativeStatus, statusErr := s.localNativeSessionStatus(ctx, account)
				if statusErr != nil || nativeStatus != "authenticated" {
					clear(identifier)
					return statusErr
				}
			case "active":
				if latest.EncryptedBundle != "" && !latest.ActivatedAt.IsZero() {
					bundleBytes, decErr := s.cipher.DecryptDeviceGeneration(accountID, int64(latest.GenerationNo), latest.EncryptedBundle, loginID)
					if decErr == nil {
						var existingBundle deviceGenerationBundle
						unmarshalErr := json.Unmarshal(bundleBytes, &existingBundle)
						clear(bundleBytes)
						if unmarshalErr == nil && deviceBundleMatchesIdentity(existingBundle, loginID, identity) && existingBundle.Identity.APSTokenB64 == identity.APSTokenB64 {
							clear(identifier)
							return nil
						}
					}
				}
			}
		}
		aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if readinessMissing(err) {
			clear(identifier)
			return nil
		}
		if err != nil {
			clear(identifier)
			return err
		}
		if !aps.Enabled || !aps.DeviceRegistered || aps.CertNotAfter.IsZero() || (!allowExpiredAPS && !aps.CertNotAfter.After(s.now())) {
			clear(identifier)
			return nil
		}
		credentials, err := s.cipher.DecryptAppleAPS(accountID, aps.Ciphertext)
		if err != nil {
			clear(identifier)
			return nil
		}
		key := []byte(credentials.PrivateKeyPEM)
		defer clear(key)
		parseAt := s.now()
		if allowExpiredAPS && !aps.CertNotAfter.After(parseAt) {
			parseAt = aps.CertNotAfter.Add(-time.Second)
		}
		if _, err := applenative.ParseAPSCredentials([]byte(credentials.CertificatePEM), key, parseAt); err != nil {
			clear(identifier)
			return nil
		}
		token, err := apsTokenFromHex(credentials.PushTokenHex)
		defer clear(token)
		if err != nil || len(token) != 32 {
			clear(identifier)
			return nil
		}
		if identity.APSTokenB64 != "" {
			identityToken, err := base64.StdEncoding.DecodeString(identity.APSTokenB64)
			defer clear(identityToken)
			if err != nil || !bytes.Equal(identityToken, token) {
				clear(identifier)
				return nil
			}
		}
		rawID = identifier
		expectedDeviceCiphertext = device.DeviceCiphertext
		eligible = true
		return nil
	})
	if rawID != nil {
		defer clear(rawID)
	}
	if err != nil || !eligible {
		if readinessMissing(err) {
			return false, nil
		}
		return false, err
	}

	bundle := deviceGenerationBundle{LoginID: loginID, Identity: identity}
	profileSHA := ""
	if s.sidecar != nil {
		client, err := s.selectedSidecar(ctx, account)
		if err != nil {
			return false, err
		}
		snapshot, err := client.ExportSnapshot(ctx, rawID)
		if err != nil {
			return false, err
		}
		bundle.Snapshot = &snapshot
		profileSHA = snapshot.SHA256
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		return false, err
	}
	defer clear(raw)
	if profileSHA == "" {
		digest := sha256.Sum256(raw)
		profileSHA = hex.EncodeToString(digest[:])
	}

	migrated := false
	err = s.withAccountLock(ctx, accountID, func() error {
		latest, latestErr := repo.GetLatestDeviceGeneration(ctx, accountID)
		if latestErr != nil && !errors.Is(latestErr, store.ErrNotFound) {
			return latestErr
		}
		if hasPriorLatest {
			if errors.Is(latestErr, store.ErrNotFound) || latest.ID != priorLatest.ID ||
				latest.Status != priorLatest.Status || latest.ProfileRevision != priorLatest.ProfileRevision {
				return nil
			}
			if latest.Status == "candidate" {
				activeOnboard, activeErr := s.hasActiveDeviceOnboardChallenge(ctx, accountID)
				if activeErr != nil {
					return activeErr
				}
				if activeOnboard {
					return nil
				}
				nativeStatus, statusErr := s.localNativeSessionStatus(ctx, account)
				if statusErr != nil || nativeStatus != "authenticated" {
					return statusErr
				}
			}
		} else if latestErr == nil {
			return nil
		}
		currentAccount, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if accountAppleLoginID(currentAccount) != loginID {
			return nil
		}
		currentDevice, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		if !currentDevice.Provisioned || currentDevice.DeviceCiphertext != expectedDeviceCiphertext || currentDevice.DeviceIDHash != device.DeviceIDHash {
			return nil
		}
		currentAPS, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if err != nil {
			return err
		}
		if !currentAPS.Enabled || !currentAPS.DeviceRegistered || currentAPS.CertNotAfter.IsZero() || (!allowExpiredAPS && !currentAPS.CertNotAfter.After(s.now())) {
			return nil
		}
		if atomicMigrator, ok := s.repo.(interface {
			MigrateLegacyDeviceGeneration(context.Context, store.DeviceGeneration, func(generationNo int) (string, error)) (store.DeviceGeneration, bool, error)
		}); ok {
			spec := store.DeviceGeneration{
				ID:              priorLatest.ID,
				AccountID:       accountID,
				GenerationNo:    priorLatest.GenerationNo,
				ProfileRevision: max(priorLatest.ProfileRevision, 1),
				Provider:        currentDevice.Provider,
				DeviceIDHash:    currentDevice.DeviceIDHash,
				KeyID:           s.cipher.ActiveKeyID(),
				ProfileSHA256:   profileSHA,
			}
			_, promoted, err := atomicMigrator.MigrateLegacyDeviceGeneration(ctx, spec, func(generationNo int) (string, error) {
				return s.cipher.EncryptDeviceGeneration(accountID, int64(generationNo), raw, loginID)
			})
			if err != nil {
				return err
			}
			migrated = promoted
			return nil
		}
		if hasPriorLatest && priorLatest.Status == "active" {
			return nil
		}
		generation := priorLatest
		if !hasPriorLatest {
			var err error
			generation, err = repo.CreateDeviceGeneration(ctx, store.DeviceGeneration{
				AccountID:       accountID,
				Status:          "candidate",
				ProfileRevision: 1,
				Provider:        currentDevice.Provider,
				DeviceIDHash:    currentDevice.DeviceIDHash,
				KeyID:           s.cipher.ActiveKeyID(),
			})
			if err != nil {
				return err
			}
		}
		encrypted, err := s.cipher.EncryptDeviceGeneration(accountID, int64(generation.GenerationNo), raw, loginID)
		if err != nil {
			return err
		}
		generation.EncryptedBundle = encrypted
		generation.ProfileSHA256 = profileSHA
		generation.DeviceIDHash = currentDevice.DeviceIDHash
		generation.KeyID = s.cipher.ActiveKeyID()
		generation.Provider = currentDevice.Provider
		if err := repo.ActivateDeviceGeneration(ctx, generation); err != nil {
			return err
		}
		migrated = true
		return nil
	})
	if !allowExpiredAPS && err == nil && migrated && (!hasPriorLatest || priorLatest.Status != "active") {
		s.notifyOnboardAutoLogin(accountID)
	}
	return migrated, err
}

// MigrateLegacyTrustedDevices scans enabled accounts at startup and upgrades any
// pre-device-first registered virtual devices missing a device_generations record.
func (s *Service) MigrateLegacyTrustedDevices(ctx context.Context) int {
	lister, ok := s.repo.(interface {
		ListAccounts(context.Context) ([]domain.Account, error)
	})
	if !ok {
		return 0
	}
	accounts, err := lister.ListAccounts(ctx)
	if err != nil {
		return 0
	}
	migrated := 0
	for _, account := range accounts {
		if ctx.Err() != nil {
			break
		}
		if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
			continue
		}
		if ok, err := s.MigrateLegacyTrustedDevice(ctx, account.ID); err == nil && ok {
			migrated++
		}
	}
	return migrated
}

// ReconcileAuthoritativeRegions uses the same locked session reads as login writes.
func (s *Service) ReconcileAuthoritativeRegions(ctx context.Context) int {
	repo, ok := s.repo.(interface {
		ReconcileAutoLoginRegions(context.Context, store.RowCipher) (int64, error)
	})
	if !ok || s.cipher == nil {
		return 0
	}
	fixed, _ := repo.ReconcileAutoLoginRegions(ctx, s.cipher)
	return int(fixed)
}
