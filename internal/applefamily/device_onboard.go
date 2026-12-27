package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func isAppleManagedMailboxDomain(email string) bool {
	return isAppleICloudMailboxAddress(email)
}

func (s *Service) accountHasNativeICloudMailbox(ctx context.Context, accountID int64) bool {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return false
	}
	return s.cachedICloudEmailForAccount(ctx, account) != ""
}

var ErrAccountExists = errors.New("APPLE_ACCOUNT_EXISTS")

func decodeDeviceID(value string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(raw) != 16 {
		clear(raw)
		return nil, ErrAuthRequired
	}
	return raw, nil
}

type deviceFirstRepository interface {
	CreateAccount(context.Context, domain.Account) (domain.Account, error)
	DeleteAccount(context.Context, int64) error
	GetAccountByEmail(context.Context, string) (domain.Account, error)
	GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error)
	UpdateAccountAutoLoginConfig(context.Context, domain.AccountAutoLoginConfig) error
	CreateDeviceGeneration(context.Context, store.DeviceGeneration) (store.DeviceGeneration, error)
	GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	ActivateDeviceGeneration(context.Context, store.DeviceGeneration) error
	ListCapabilitySessions(context.Context, int64) ([]store.CapabilitySession, error)
	SaveCapabilitySession(context.Context, store.CapabilitySession) error
}

type DeviceOnboardInput struct {
	AccountRole     string
	AppleLoginID    string
	Password        []byte
	Name            string
	DeviceName      string
	DevicePresetID  string
	Region          string
	Proxy           *domain.AccountProxyConfig
	EnableAutoLogin bool
}

type OnboardStep struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

type DeviceOnboardResult struct {
	Account                 domain.Account    `json:"-"`
	AutoLoginActivated      bool              `json:"-"`
	Status                  string            `json:"status"`
	ChallengeID             string            `json:"challenge_id,omitempty"`
	Verification            *NativeAuthResult `json:"verification,omitempty"`
	Readiness               *AccountReadiness `json:"readiness,omitempty"`
	Steps                   []OnboardStep     `json:"steps"`
	MailboxBootstrapWarning string            `json:"mailbox_bootstrap_warning,omitempty"`
}

func applyOnboardMailboxBootstrapWarning(result *DeviceOnboardResult, warning string) {
	warning = strings.TrimSpace(warning)
	if result == nil || warning == "" {
		return
	}
	result.MailboxBootstrapWarning = warning
	if result.Verification == nil {
		result.Verification = &NativeAuthResult{
			Status:                  "authenticated",
			MailboxBootstrapWarning: warning,
		}
		return
	}
	result.Verification.MailboxBootstrapWarning = warning
}

type deviceGenerationBundle struct {
	LoginID  string                       `json:"apple_login_id"`
	Identity domain.NativeDeviceSecrets   `json:"identity"`
	Snapshot *applenative.SidecarSnapshot `json:"snapshot,omitempty"`
}

// SetAutomaticLoginNotifier wakes the scheduler only after onboarding commits
// an enabled configuration, including completion through older login routes.
func (s *Service) SetAutomaticLoginNotifier(notify func(int64)) {
	s.lockMu.Lock()
	s.autoLoginNotifier = notify
	s.lockMu.Unlock()
}

func (s *Service) notifyOnboardAutoLogin(accountID int64) {
	s.lockMu.Lock()
	notify := s.autoLoginNotifier
	s.lockMu.Unlock()
	if notify != nil {
		notify(accountID)
	}
}

func (s *Service) StartDeviceOnboard(ctx context.Context, adminID int64, input DeviceOnboardInput) (result DeviceOnboardResult, err error) {
	defer s.beginForegroundAuth()()
	defer clear(input.Password)
	ctx = context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
	input.AccountRole = domain.NormalizeAccountRole(input.AccountRole)
	if input.AccountRole == "" {
		return result, store.ErrDeviceFirstInput
	}
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok {
		return result, ErrAccountUnavailable
	}
	input.AppleLoginID = domain.NormalizeEmail(input.AppleLoginID)
	address, err := mail.ParseAddress(input.AppleLoginID)
	if err != nil || address.Address != input.AppleLoginID || adminID < 1 || len(input.Password) < 1 || len(input.Password) > 1024 || len(input.Name) > 200 {
		return result, applenative.ErrInvalidCredentials
	}
	var presets []applenative.DevicePreset
	if normalizePresetID(input.DevicePresetID) != "" {
		preset, err := devicePresetForCreation(input.DevicePresetID)
		if err != nil {
			return result, err
		}
		presets = append(presets, preset)
	}
	_, err = deviceNameForProfile(input.DeviceName, domain.NativeDeviceSecrets{})
	if err != nil {
		return result, err
	}
	if input.Region == "" {
		input.Region = "global"
	}
	if input.Region != "global" && input.Region != "cn" {
		return result, store.ErrDeviceFirstInput
	}
	if !s.nativeProviderConfigured() || (s.headers == nil && s.sidecar == nil) {
		return result, ErrAnisetteNotConfigured
	}
	if existing, err := repo.GetAccountByEmail(ctx, input.AppleLoginID); err == nil {
		return s.resumeDeviceOnboard(ctx, adminID, existing, input)
	} else if !errors.Is(err, store.ErrNotFound) {
		return result, err
	}
	account := domain.Account{Name: strings.TrimSpace(input.Name), AccountRole: input.AccountRole, Email: input.AppleLoginID, AppleLoginID: input.AppleLoginID, ReceiveMode: domain.ReceiveModeNone, MailboxType: domain.MailboxTypeICloud, IMAPHost: "imap.mail.me.com", IMAPPort: 993, Enabled: true, Proxy: input.Proxy}
	if input.EnableAutoLogin {
		box, err := s.cipher.EncryptAccountAutoLogin(input.AppleLoginID, secure.AccountAutoLoginCredentials{Password: string(input.Password), CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal, DeviceOnboardPending: true, WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand})
		if err != nil {
			return result, err
		}
		account.AutoLogin = &domain.AccountAutoLoginConfig{Enabled: false, Region: input.Region, CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal, CredentialsCiphertext: box}
	}
	account, err = repo.CreateAccount(ctx, account)
	if err != nil {
		if _, readErr := repo.GetAccountByEmail(ctx, input.AppleLoginID); readErr == nil {
			return result, ErrAccountExists
		}
		return result, err
	}
	result.Account = account
	keepAccount := false
	defer func() {
		if keepAccount {
			return
		}
		// Request cancellation must not leave a newly created account or listener.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = s.EvictRuntimeAccount(cleanupCtx, account.ID)
		s.stopAPS(account.ID, true)
		s.deleteSidecarProfile(cleanupCtx, account.ID)
		deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer deleteCancel()
		if deleteErr := repo.DeleteAccount(deleteCtx, account.ID); deleteErr != nil && !errors.Is(deleteErr, store.ErrNotFound) {
			err = errors.Join(err, errors.New("device onboarding account cleanup failed"))
		}
	}()
	result.Steps = append(result.Steps, OnboardStep{ID: "account", Status: "completed"})
	err = s.withAccountLock(ctx, account.ID, func() error {
		identity, rawID, err := s.loadOrCreateNamedDeviceSecrets(ctx, account, input.DeviceName, presets...)
		clear(rawID)
		if err == nil {
			input.DeviceName, err = deviceNameForProfile(input.DeviceName, identity)
		}
		return err
	})
	if err != nil {
		return result, err
	}
	device, err := s.repo.GetNativeDevice(ctx, account.ID)
	if err != nil {
		return result, err
	}
	_, err = repo.CreateDeviceGeneration(ctx, store.DeviceGeneration{AccountID: account.ID, Status: "candidate", ProfileRevision: 1, Provider: device.Provider, DeviceIDHash: device.DeviceIDHash, KeyID: s.cipher.ActiveKeyID()})
	if err != nil {
		return result, err
	}
	result.Steps = append(result.Steps, OnboardStep{ID: "device_identity", Status: "completed"})
	if s.sidecar != nil {
		if _, err = s.ProvisionAPS(ctx, account.ID, adminID); err != nil {
			return result, err
		}
		if err = s.EnsureRuntimeOwner(ctx, account.ID); err != nil {
			return result, err
		}
		if _, err = s.ConnectAPS(ctx, account.ID, adminID); err != nil {
			return result, err
		}
		result.Steps = append(result.Steps, OnboardStep{ID: "aps", Status: "completed"})
	} else {
		result.Steps = append(result.Steps, OnboardStep{ID: "aps", Status: "not_configured", Message: "尚未配置设备服务，使用远端认证服务"})
	}
	var auth NativeAuthResult
	err = s.WithCodePermit(ctx, account.ID, func(ctx context.Context) error {
		var err error
		auth, err = s.startNativeLogin(context.WithValue(ctx, nativeRegionContextKey{}, input.Region), account.ID, adminID, input.Password, "device_onboard", input.DeviceName)
		return err
	})
	if err != nil {
		return result, err
	}
	if auth.ChallengeID != "" {
		if completed, ok, err := s.tryOnboardLocalCode(ctx, account.ID, adminID, auth); err != nil {
			return result, err
		} else if ok {
			keepAccount = true
			return completed, nil
		}
		result.Status = "two_factor_required"
		result.ChallengeID = auth.ChallengeID
		result.Verification = &auth
		result.Steps = append(result.Steps, OnboardStep{ID: "native_login", Status: "action_required"})
		keepAccount = true
		return result, nil
	}
	finished, err := s.finishDeviceOnboardWithWarning(ctx, account.ID, adminID, input.DeviceName, auth.MailboxBootstrapWarning)
	applyOnboardMailboxBootstrapWarning(&finished, auth.MailboxBootstrapWarning)
	finished.Steps = append(result.Steps, finished.Steps...)
	keepAccount = err == nil
	return finished, err
}

func (s *Service) resumeDeviceOnboard(ctx context.Context, adminID int64, account domain.Account, input DeviceOnboardInput) (result DeviceOnboardResult, err error) {
	ctx = context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
	repo := s.repo.(deviceFirstRepository)
	generation, err := repo.GetLatestDeviceGeneration(ctx, account.ID)
	if readinessMissing(err) || err == nil && generation.Status != "candidate" {
		return result, ErrAccountExists
	}
	if err != nil {
		return result, err
	}
	if !sameNativeAccount(account, account) || accountAppleLoginID(account) != input.AppleLoginID || domain.NormalizeAccountRole(account.AccountRole) != input.AccountRole {
		return result, ErrAccountExists
	}
	result.Account = account
	result.Steps = []OnboardStep{{ID: "account", Status: "completed"}, {ID: "device_identity", Status: "completed"}}
	err = s.WithCodePermit(ctx, account.ID, func(ctx context.Context) error {
		var auth NativeAuthResult
		err := s.withAccountLock(ctx, account.ID, func() error {
			current, err := repo.GetLatestDeviceGeneration(ctx, account.ID)
			if err != nil {
				return err
			}
			if current.ID != generation.ID || current.Status != "candidate" {
				return ErrAccountExists
			}
			s.challengeMu.Lock()
			ch := s.challenges[account.ID]
			if ch != nil && !ch.initializing {
				ch.users++
			} else {
				ch = nil
			}
			s.challengeMu.Unlock()
			if ch != nil {
				defer s.releaseNativeChallenge(ch)
			}
			if ch != nil && s.now().Before(ch.expiresAt) {
				if !ch.onboarding || ch.adminID != adminID {
					return ErrAccountExists
				}
				auth = ch.result()
			}
			return nil
		})
		if err != nil {
			return err
		}
		if auth.ChallengeID == "" {
			row, err := s.repo.GetNativeSession(ctx, account.ID)
			if err != nil && !readinessMissing(err) {
				return err
			}
			if err == nil && row.Status == "authenticated" {
				result, err = s.finishDeviceOnboard(ctx, account.ID, adminID, input.DeviceName, generation.GenerationNo)
				return err
			}
			auth, err = s.startNativeLogin(context.WithValue(ctx, nativeRegionContextKey{}, input.Region), account.ID, adminID, input.Password, "device_onboard", input.DeviceName)
			if err != nil {
				return err
			}
		}
		if auth.ChallengeID != "" {
			if completed, ok, err := s.tryOnboardLocalCode(ctx, account.ID, adminID, auth); err != nil {
				return err
			} else if ok {
				result = completed
				return nil
			}
			result.Status, result.ChallengeID, result.Verification = "two_factor_required", auth.ChallengeID, &auth
			return nil
		}
		result, err = s.finishDeviceOnboardWithWarning(ctx, account.ID, adminID, input.DeviceName, auth.MailboxBootstrapWarning, generation.GenerationNo)
		applyOnboardMailboxBootstrapWarning(&result, auth.MailboxBootstrapWarning)
		return err
	})
	return result, err
}

func (s *Service) VerifyDeviceOnboard(ctx context.Context, accountID, adminID int64, id, code, method string, phoneID int) (DeviceOnboardResult, error) {
	defer s.beginForegroundAuth()()
	ctx = context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
	var result DeviceOnboardResult
	row, summary, err := s.registeredChallenge(ctx, id, adminID)
	if err != nil {
		return result, err
	}
	if row.AccountID != accountID || row.Purpose != "device_onboard" {
		return result, ErrChallengeExpired
	}
	err = s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var methodPtr *string
		var phonePtr *int
		if method != "" {
			methodPtr = &method
			phonePtr = &phoneID
		}
		authRes, err := s.verifyNativeCode(ctx, accountID, adminID, id, code, methodPtr, phonePtr)
		if err != nil {
			return err
		}
		if authRes.Status == "verification_required" && authRes.ChallengeID != "" {
			if acc, accErr := s.repo.GetAccount(ctx, accountID); accErr == nil {
				result.Account = acc
			}
			result.Status = "verification_required"
			result.ChallengeID = authRes.ChallengeID
			result.Verification = &authRes
			return nil
		}
		result, err = s.finishDeviceOnboardWithWarning(ctx, accountID, adminID, summary.DeviceName, authRes.MailboxBootstrapWarning, row.DeviceGeneration)
		if err != nil {
			return err
		}
		applyOnboardMailboxBootstrapWarning(&result, authRes.MailboxBootstrapWarning)
		if err := s.ResolveSystemChallenge(ctx, accountID, id, "consumed"); err != nil {
			return err
		}
		return s.withAccountLock(ctx, accountID, func() error { s.removeChallenge(accountID); return nil })
	})
	return result, err
}

func (s *Service) tryOnboardLocalCode(ctx context.Context, accountID, adminID int64, auth NativeAuthResult) (DeviceOnboardResult, bool, error) {
	if !auth.LocalCodeEligible || auth.Method != applenative.MethodTrustedDevice {
		return DeviceOnboardResult{}, false, nil
	}
	op, cancel := context.WithTimeout(context.WithValue(ctx, inDeviceOnboardContextKey{}, true), 35*time.Second)
	defer cancel()
	value, err := s.SubmitChallenge(op, auth.ChallengeID, adminID, ChallengeSubmit{UseLocalDeviceCode: true})
	if err == nil {
		result, ok := value.(DeviceOnboardResult)
		if !ok {
			return result, false, ErrChallengeExpired
		}
		if result.Status == "verification_required" && result.ChallengeID != "" {
			result.Status = "two_factor_required"
			return result, true, nil
		}
		auth.Status, auth.ChallengeID, auth.AutoVerified = "authenticated", "", true
		auth.VerificationOwner = "local_virtual_device"
		warning := result.MailboxBootstrapWarning
		if warning == "" && result.Verification != nil {
			warning = result.Verification.MailboxBootstrapWarning
		}
		auth.MailboxBootstrapWarning = warning
		result.Verification = &auth
		applyOnboardMailboxBootstrapWarning(&result, warning)
		return result, true, nil
	}
	if ctx.Err() != nil {
		return DeviceOnboardResult{}, false, ctx.Err()
	}
	if errors.Is(err, applenative.ErrVerificationCode) || errors.Is(err, ErrLocalCodeUnavailable) || errors.Is(err, context.DeadlineExceeded) {
		if err := s.validatePublishedChallenge(ctx, auth.ChallengeID, adminID); err != nil {
			return DeviceOnboardResult{}, false, err
		}
		return DeviceOnboardResult{}, false, nil
	}
	return DeviceOnboardResult{}, false, err
}

func (s *Service) finishDeviceOnboard(ctx context.Context, accountID, adminID int64, deviceName string, expectedGeneration ...int) (DeviceOnboardResult, error) {
	return s.finishDeviceOnboardWithWarning(ctx, accountID, adminID, deviceName, "", expectedGeneration...)
}

func (s *Service) finishDeviceOnboardWithWarning(ctx context.Context, accountID, adminID int64, deviceName, mailboxBootstrapWarning string, expectedGeneration ...int) (DeviceOnboardResult, error) {
	defer s.beginForegroundAuth()()
	ctx = context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
	var result DeviceOnboardResult
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok {
		return result, ErrAccountUnavailable
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return result, err
	}
	result.Account = account
	completedWarning := strings.TrimSpace(mailboxBootstrapWarning)
	if completedWarning == "" {
		s.challengeMu.Lock()
		if ch := s.challenges[accountID]; ch != nil && ch.authCompleted != nil {
			completedWarning = strings.TrimSpace(ch.authCompleted.MailboxBootstrapWarning)
		}
		s.challengeMu.Unlock()
	}
	generation, err := repo.GetLatestDeviceGeneration(ctx, accountID)
	if err != nil {
		return result, err
	}
	if len(expectedGeneration) > 0 && generation.GenerationNo != expectedGeneration[0] {
		return result, ErrChallengeExpired
	}
	if generation.Status != "candidate" && generation.Status != "active" {
		return result, store.ErrDeviceFirstConflict
	}
	native, err := s.GetAccountNativeStatus(ctx, accountID)
	if err != nil {
		return result, err
	}
	if native.Status != "authenticated" {
		return result, ErrAuthRequired
	}
	if generation.Status == "candidate" && s.sidecar != nil {
		if _, err = s.RegisterTrustedDevice(ctx, accountID, deviceName); err != nil {
			return result, err
		}
		result.Steps = append(result.Steps, OnboardStep{ID: "device_registration", Status: "completed"})
	}
	err = s.withAccountLock(ctx, accountID, func() error {
		nativeStatus, err := s.localNativeSessionStatus(ctx, account)
		if err != nil {
			return err
		}
		if nativeStatus != "authenticated" {
			return ErrAuthRequired
		}
		current, err := repo.GetLatestDeviceGeneration(ctx, accountID)
		if err != nil {
			return err
		}
		if current.ID != generation.ID || current.GenerationNo != generation.GenerationNo {
			return ErrChallengeExpired
		}
		generation = current
		if generation.Status == "active" {
			return nil
		}
		if generation.Status != "candidate" {
			return store.ErrDeviceFirstConflict
		}
		device, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		bundle := deviceGenerationBundle{LoginID: accountAppleLoginID(account), Identity: identity}
		if s.sidecar != nil {
			rawID, err := decodeDeviceID(identity.IdentifierB64)
			if err != nil {
				return err
			}
			defer clear(rawID)
			client, err := s.selectedSidecar(ctx, account)
			if err != nil {
				return err
			}
			snapshot, err := client.ExportSnapshot(ctx, rawID)
			if err != nil {
				return err
			}
			bundle.Snapshot = &snapshot
			generation.ProfileSHA256 = snapshot.SHA256
		}
		raw, err := json.Marshal(bundle)
		if err != nil {
			return err
		}
		defer clear(raw)
		if generation.ProfileSHA256 == "" {
			digest := sha256.Sum256(raw)
			generation.ProfileSHA256 = hex.EncodeToString(digest[:])
		}
		generation.EncryptedBundle, err = s.cipher.EncryptDeviceGeneration(accountID, int64(generation.GenerationNo), raw, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		generation.DeviceIDHash = device.DeviceIDHash
		generation.KeyID = s.cipher.ActiveKeyID()
		generation.Provider = device.Provider
		return repo.ActivateDeviceGeneration(ctx, generation)
	})
	if err != nil {
		return result, err
	}
	if setter, ok := s.repo.(interface {
		SetAccountMailTransport(context.Context, int64, string) error
	}); ok {
		current, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return result, err
		}
		if domain.NormalizeMailboxType(current.MailboxType) == domain.MailboxTypeICloud &&
			current.ReceiverID == nil && current.ReceiveMode == domain.ReceiveModeNone &&
			completedWarning == "" &&
			(isAppleManagedMailboxDomain(current.Email) || s.accountHasNativeICloudMailbox(ctx, accountID)) {
			if err := setter.SetAccountMailTransport(ctx, accountID, domain.ReceiveModeNative); err != nil {
				return result, err
			}
		}
	}
	readiness, err := s.GetAccountReadiness(ctx, accountID)
	if err != nil {
		return result, err
	}
	result.Status = readiness.LifecycleState
	result.Account, err = s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return result, err
	}
	result.Readiness = &readiness
	result.Steps = append(result.Steps, OnboardStep{ID: "device_snapshot", Status: "completed"})
	activated, err := s.promotePendingDeviceOnboardAutoLogin(ctx, accountID)
	if err != nil {
		return result, err
	}
	result.AutoLoginActivated = activated
	applyOnboardMailboxBootstrapWarning(&result, completedWarning)
	return result, nil
}

// PromotePendingAutoLogin promotes a pending local-device auto-login config
// once the native session is authenticated and the local trusted device is ready.
func (s *Service) PromotePendingAutoLogin(ctx context.Context, accountID int64) (bool, error) {
	return s.promotePendingDeviceOnboardAutoLogin(ctx, accountID)
}

// promotePendingDeviceOnboardAutoLogin idempotently promotes a pending
// local-device auto-login config (DeviceOnboardPending == true)
// once the native session is authenticated and the local trusted device is ready.
func (s *Service) promotePendingDeviceOnboardAutoLogin(ctx context.Context, accountID int64) (bool, error) {
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok || s.cipher == nil {
		return false, nil
	}
	localStatus, err := s.GetLocalDeviceStatus(ctx, accountID)
	if err != nil {
		return false, err
	}
	if !localStatus.LocalCodeEligible && localStatus.NativeSessionStatus == "authenticated" {
		if _, migErr := s.MigrateLegacyTrustedDevice(ctx, accountID); migErr == nil {
			if refreshed, refreshErr := s.GetLocalDeviceStatus(ctx, accountID); refreshErr == nil {
				localStatus = refreshed
			}
		}
	}
	if !localStatus.LocalCodeEligible || localStatus.NativeSessionStatus != "authenticated" {
		return false, nil
	}
	activated := false
	err = s.withAccountLock(ctx, accountID, func() error {
		account, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		nativeStatus, err := s.localNativeSessionStatus(ctx, account)
		if err != nil {
			return err
		}
		if nativeStatus != "authenticated" {
			return ErrAuthRequired
		}
		config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal || config.CredentialsCiphertext == "" {
			return nil
		}
		// Revision one belongs to creation. Later disabled edits take precedence
		// over the original request to enable automatic login after device activation.
		if !config.Enabled && config.Revision != 1 {
			return nil
		}
		credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), config.CredentialsCiphertext)
		if err != nil {
			return err
		}
		defer func() { credentials = secure.AccountAutoLoginCredentials{} }()
		if !credentials.DeviceOnboardPending {
			return nil
		}
		credentials.DeviceOnboardPending = false
		config.CredentialsCiphertext, err = s.cipher.EncryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), credentials)
		if err != nil {
			return err
		}
		if account.Enabled {
			config.Enabled = true
		}
		if err := repo.UpdateAccountAutoLoginConfig(ctx, config); err != nil {
			return err
		}
		activated = account.Enabled
		return nil
	})
	if err != nil {
		return false, err
	}
	if activated {
		s.notifyOnboardAutoLogin(accountID)
	}
	return activated, nil
}

func (s *Service) persistReadiness(ctx context.Context, accountID int64, generation int, capabilities map[string]CapabilityReadiness, sessions []store.CapabilitySession) error {
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok {
		return ErrAccountUnavailable
	}
	s.fillReadyCommerceSuccess(capabilities, time.Time{})
	existing := make(map[string]store.CapabilitySession, len(sessions))
	for _, row := range sessions {
		if row.AccountID == accountID {
			existing[row.Capability] = row
		}
	}
	for name, capability := range capabilities {
		var success time.Time
		if capability.LastSuccessAt != nil {
			success = *capability.LastSuccessAt
		}
		previous, found := existing[name]
		nextRetryAt := previous.NextRetryAt
		if capability.Status == "standby" || capability.Status == "ready" {
			nextRetryAt = time.Time{}
		}
		row := store.CapabilitySession{AccountID: accountID, Capability: name, Status: capability.Status,
			DeviceGeneration: generation, LastSuccessAt: success, LastErrorCode: capability.LastErrorCode,
			LastErrorMessage: capability.LastErrorMessage, NextRetryAt: nextRetryAt}
		// Persistence stores capability times in milliseconds. Sub-millisecond
		// differences in credential timestamps do not describe a new state.
		if found && previous.Status == row.Status && previous.DeviceGeneration == row.DeviceGeneration &&
			previous.LastErrorCode == row.LastErrorCode && previous.LastErrorMessage == row.LastErrorMessage &&
			previous.LastSuccessAt.Truncate(time.Millisecond).Equal(row.LastSuccessAt.Truncate(time.Millisecond)) &&
			previous.NextRetryAt.Equal(row.NextRetryAt) {
			continue
		}
		row.SessionRevision = max(previous.SessionRevision+1, s.now().UnixNano())
		if err := repo.SaveCapabilitySession(ctx, row); err != nil {
			return err
		}
	}
	return nil
}
