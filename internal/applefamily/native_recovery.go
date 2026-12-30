package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

type nativeRecoveryAttempt struct {
	ciphertext         string
	fingerprint        string
	credentialRevision int64
	next               time.Time
	err                error
}

func (a nativeRecoveryAttempt) matches(ciphertext, fingerprint string) bool {
	if a.fingerprint != "" && fingerprint != "" {
		return a.fingerprint == fingerprint
	}
	return a.ciphertext == ciphertext
}

func writeFingerprintField(h interface{ Write([]byte) (int, error) }, name, value string) {
	_, _ = h.Write([]byte(name))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(strconv.Itoa(len(value))))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(value))
	_, _ = h.Write([]byte{0})
}

func nativeCredentialFingerprint(secrets domain.NativeSessionSecrets) string {
	h := sha256.New()
	writeFingerprintField(h, "apple_id", strings.ToLower(strings.TrimSpace(secrets.AppleID)))
	writeFingerprintField(h, "adsid", strings.TrimSpace(secrets.ADSID))
	writeFingerprintField(h, "dsid", strings.TrimSpace(secrets.DSID))
	writeFingerprintField(h, "mme", strings.TrimSpace(secrets.MMEAuthToken))
	writeFingerprintField(h, "cloudkit", strings.TrimSpace(secrets.CloudKitToken))
	writeFingerprintField(h, "device_identity", strings.TrimSpace(secrets.DeviceIdentityToken))
	if len(secrets.GSTokens) > 0 {
		keys := make([]string, 0, len(secrets.GSTokens))
		for k, v := range secrets.GSTokens {
			if strings.TrimSpace(v) != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			writeFingerprintField(h, "gs:"+k, strings.TrimSpace(secrets.GSTokens[k]))
		}
	}
	if m := secrets.GSAAppSession; m != nil {
		writeFingerprintField(h, "gsa_idms", strings.TrimSpace(m.IdentityToken))
		writeFingerprintField(h, "gsa_key", hex.EncodeToString(m.SessionKey))
		writeFingerprintField(h, "gsa_ticket", hex.EncodeToString(m.Ticket))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Service) nativeSessionCredentialFingerprint(account domain.Account, ciphertext string) string {
	if s.cipher == nil || ciphertext == "" {
		return ""
	}
	loginID := accountAppleLoginID(account)
	secrets, err := s.cipher.DecryptNativeSession(account.ID, ciphertext, loginID)
	if err != nil {
		secrets, err = s.cipher.DecryptNativeCheckpoint(account.ID, ciphertext, loginID)
		if err != nil {
			return ""
		}
	}
	defer func() {
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		clear(secrets.GSTokens)
		secrets.MMEAuthToken = ""
		secrets.CloudKitToken = ""
		secrets.DeviceIdentityToken = ""
	}()
	return nativeCredentialFingerprint(secrets)
}

func isNativeRecoveryStopLossError(err error) bool {
	if err == nil {
		return false
	}
	if matchesAccountRiskStateError(err) || apple.IsRateLimited(err) {
		return true
	}
	for _, sentinel := range []error{
		applenative.ErrInvalidCredentials,
		apple.ErrAuthentication,
		hmesync.ErrCredentialsInvalid,
		applenative.ErrAccountLocked,
		apple.ErrAccountLocked,
		applenative.ErrSignInRestricted,
		apple.ErrSignInRestricted,
		applenative.ErrAccountRepairRequired,
		applenative.ErrRiskBlocked,
		applenative.ErrRateLimited,
		apple.ErrRateLimited,
		hmesync.ErrRateLimited,
		applenative.ErrVerificationCode,
		applenative.ErrStoreTwoFactor,
		ErrLocalCodeUnavailable,
		ErrAccountRiskFrozen,
		ErrAntiBanPanicStop,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

func nativeRecoveryBackoff(err error) (time.Duration, bool) {
	if errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, apple.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrInvalidCredentials) ||
		errors.Is(err, apple.ErrAuthentication) ||
		errors.Is(err, hmesync.ErrCredentialsInvalid) ||
		errors.Is(err, applenative.ErrRiskBlocked) ||
		applenative.AccountRiskEvidence(err) == applenative.ErrRiskBlocked ||
		errors.Is(err, ErrLocalCodeUnavailable) {
		return 12 * time.Hour, true
	}
	if errors.Is(err, applenative.ErrRateLimited) ||
		errors.Is(err, apple.ErrRateLimited) ||
		errors.Is(err, hmesync.ErrRateLimited) ||
		apple.IsRateLimited(err) {
		delay := 30 * time.Minute
		var retry *applenative.RetryError
		if errors.As(err, &retry) && retry.After > delay {
			delay = retry.After
		}
		return delay, false
	}
	if errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, apple.ErrSignInRestricted) ||
		errors.Is(err, applenative.ErrAccountRepairRequired) {
		return 2 * time.Hour, true
	}
	return time.Minute, false
}

type recoveryMailboxTask struct {
	runningAccount    domain.Account
	runningCiphertext string
	cancel            context.CancelFunc
	hasPending        bool
	pendingAccount    domain.Account
	pendingCiphertext string
}

type nativeRecoveryRepository interface {
	GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error)
	GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	CompareAndSwapNativeSessionForDevice(context.Context, string, string, int, int64, domain.NativeSession, int64) error
}

func (s *Service) saveNativeSessionCAS(ctx context.Context, expected string, row domain.NativeSession, revision int64) error {
	if repo, ok := s.repo.(interface {
		CompareAndSwapNativeSessionForAccount(context.Context, string, domain.NativeSession, int64) error
	}); ok {
		return repo.CompareAndSwapNativeSessionForAccount(ctx, expected, row, revision)
	}
	current, err := s.repo.GetNativeSession(ctx, row.AccountID)
	if err != nil {
		return err
	}
	if current.SessionCiphertext != expected {
		return store.ErrNativeAccountChanged
	}
	return s.repo.SaveNativeSessionForAccount(ctx, row, revision)
}

// EnsureNativeSession restores expired sessions and incomplete native credentials.
func (s *Service) EnsureNativeSession(ctx context.Context, accountID int64) error {
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if readinessMissing(err) {
		return ErrAuthRequired
	}
	if err != nil {
		return err
	}
	if row.Status == "authenticated" {
		local, err := s.nativeCapabilitySession(ctx, accountID)
		if errors.Is(err, ErrAuthRequired) {
			return s.recoverNativeSession(ctx, accountID, row.SessionCiphertext)
		}
		if err != nil {
			return err
		}
		defer clearNativeCapabilitySession(local)
		if nativeSessionHasRequiredTokens(local.secrets) {
			return nil
		}
		if handled, err := s.refreshNativeFamilyServiceToken(ctx, accountID); handled || err != nil {
			return err
		}
		return s.recoverNativeSession(ctx, accountID, local.session.SessionCiphertext)
	}
	if row.Status != "expired" && !(row.Status == "delegate_failed" && row.LastErrorCode == "ROOT_CHECKPOINT_PENDING") {
		return ErrAuthRequired
	}
	return s.recoverNativeSession(ctx, accountID, row.SessionCiphertext)
}

func nativeSessionHasRequiredTokens(secrets domain.NativeSessionSecrets) bool {
	return strings.TrimSpace(secrets.DSID) != "" && strings.TrimSpace(secrets.MMEAuthToken) != "" && strings.TrimSpace(secrets.GSTokens[applenative.TokenFamily]) != ""
}

// A missing Family app token can use the saved GSA master without password login.
func (s *Service) refreshNativeFamilyServiceToken(ctx context.Context, accountID int64) (bool, error) {
	return s.refreshNativeFamilyServiceTokenWithForce(ctx, accountID, false)
}

func (s *Service) refreshNativeFamilyServiceTokenWithForce(ctx context.Context, accountID int64, force bool) (bool, error) {
	repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		CompareAndSwapNativeLoginSessionForDevice(context.Context, string, bool, int64, string, int, domain.NativeSession, int64) error
	})
	if !ok {
		return false, nil
	}
	handled := true
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) (resultErr error) {
		ctx = withEgressObservation(ctx)
		var source *familyConnection
		var device domain.NativeDevice
		var generation store.DeviceGeneration
		var currentRev int64
		var sourceFP string
		if err := s.withAccountLock(ctx, accountID, func() error {
			var err error
			source, err = s.nativeCapabilitySession(ctx, accountID)
			if err != nil {
				return err
			}
			if !force && nativeSessionHasRequiredTokens(source.secrets) {
				return nil
			}
			sourceFP = nativeCredentialFingerprint(source.secrets)
			master := source.secrets.GSAAppSession
			if strings.TrimSpace(source.secrets.DSID) == "" || strings.TrimSpace(source.secrets.MMEAuthToken) == "" || strings.TrimSpace(source.secrets.ADSID) == "" ||
				master == nil || strings.TrimSpace(master.IdentityToken) == "" || len(master.SessionKey) != 32 || len(master.Ticket) == 0 {
				handled = false
				return nil
			}
			if cfgRepo, ok := s.repo.(nativeRecoveryRepository); ok {
				if cfg, cfgErr := cfgRepo.GetAccountAutoLoginConfig(ctx, accountID); cfgErr == nil {
					currentRev = cfg.Revision
				}
			}
			s.nativeRecoveryMu.Lock()
			s.pruneNativeRecoveryLocked()
			previous := s.nativeRecovery[accountID]
			s.nativeRecoveryMu.Unlock()
			if previous.matches(source.session.SessionCiphertext, sourceFP) &&
				(previous.credentialRevision == 0 || previous.credentialRevision == currentRev) &&
				s.now().Before(previous.next) {
				return previous.err
			}
			if !source.account.Enabled {
				return ErrAccountUnavailable
			}
			if s.IsPanicStopActive(ctx) {
				return ErrAntiBanPanicStop
			}
			if s.IsAccountRiskFrozen(ctx, accountID) {
				return ErrAccountRiskFrozen
			}
			device, err = s.repo.GetNativeDevice(ctx, accountID)
			if err != nil {
				return err
			}
			active, err := repo.GetActiveDeviceGeneration(ctx, accountID)
			if readinessMissing(err) {
				return nil
			}
			generation = active
			return err
		}); err != nil {
			if source != nil {
				clearNativeCapabilitySession(source)
			}
			return err
		}
		defer clearNativeCapabilitySession(source)
		if !handled || (!force && nativeSessionHasRequiredTokens(source.secrets)) {
			return nil
		}
		recordFailure := true
		defer func() {
			if !recordFailure && (resultErr != nil || !handled) {
				return
			}
			s.nativeRecoveryMu.Lock()
			defer s.nativeRecoveryMu.Unlock()
			if resultErr == nil {
				delete(s.nativeRecovery, accountID)
				return
			}
			if s.nativeRecovery == nil {
				s.nativeRecovery = make(map[int64]nativeRecoveryAttempt)
			}
			s.pruneNativeRecoveryLocked()
			backoff, bindRev := nativeRecoveryBackoff(resultErr)
			revision := int64(0)
			if bindRev {
				revision = currentRev
			}
			s.nativeRecovery[accountID] = nativeRecoveryAttempt{ciphertext: source.session.SessionCiphertext, fingerprint: sourceFP, credentialRevision: revision, next: s.now().Add(backoff), err: resultErr}
		}()
		ctx, finish, err := s.guardEgress(ctx, source.account)
		if err != nil {
			return err
		}
		var upstreamErr error
		defer func() { finish(upstreamErr) }()
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			upstreamErr = err
			return err
		}
		defer conn.close()
		if !sameNativeAccount(source.account, conn.account) || source.session.SessionCiphertext != conn.session.SessionCiphertext {
			return store.ErrNativeAccountChanged
		}
		client := s.deviceGSAClient(conn)
		defer client.Close()
		token, err := client.RefreshAppToken(ctx, conn.secrets.ADSID, *conn.secrets.GSAAppSession, applenative.TokenFamily)
		upstreamErr = err
		if err != nil {
			s.RecordAccountRiskOutcome(ctx, conn.account, "", err)
		}
		if errors.Is(err, applenative.ErrInvalidCredentials) || errors.Is(err, applenative.ErrAppTokenMissing) || errors.Is(err, applenative.ErrNativeSessionExpired) {
			recordFailure = false
			handled = false
			return nil
		}
		if err != nil {
			return err
		}
		if token == "" {
			return applenative.ErrUpstreamService
		}
		recordFailure = false
		if conn.secrets.GSTokens == nil {
			conn.secrets.GSTokens = make(map[string]string)
		}
		conn.secrets.GSTokens[applenative.TokenFamily] = token
		conn.secrets.GSACookies = client.Cookies()
		now := s.now()
		conn.secrets.UpdatedAt = now
		box, err := s.cipher.EncryptNativeSession(accountID, conn.secrets, accountAppleLoginID(conn.account))
		if err != nil {
			return err
		}
		row := conn.session
		row.AccountEmail, row.SessionCiphertext = conn.account.Email, box
		row.HasMMEToken, row.HasFamilyToken = true, true
		row.LastErrorCode, row.LastValidatedAt = "", &now
		return s.withAccountLock(ctx, accountID, func() error {
			if err := s.runtimeLeaseFence(ctx, accountID); err != nil {
				return err
			}
			active, err := repo.GetActiveDeviceGeneration(ctx, accountID)
			if readinessMissing(err) {
				active, err = store.DeviceGeneration{}, nil
			}
			if err != nil {
				return err
			}
			if active != generation {
				return store.ErrNativeAccountChanged
			}
			return repo.CompareAndSwapNativeLoginSessionForDevice(ctx, source.session.SessionCiphertext, false,
				source.account.MailboxConfigVersion, device.DeviceCiphertext, generation.GenerationNo, row, proxyRevision(source.account))
		})
	})
	return handled, err
}

// Only an explicit authentication rejection permits replaying the operation.
func (s *Service) WithNativeSessionRecovery(ctx context.Context, accountID int64, operation func() error) error {
	if err := s.EnsureNativeSession(ctx, accountID); err != nil {
		return err
	}
	before, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil {
		return err
	}
	err = operation()
	if !errors.Is(err, applenative.ErrNativeSessionExpired) || isNativeRecoveryStopLossError(err) {
		return err
	}
	if err := s.recoverNativeSession(ctx, accountID, before.SessionCiphertext); err != nil {
		if errors.Is(err, ErrAuthRequired) && errors.Is(err, ErrLocalCodeUnavailable) {
			return err
		}
		return &applenative.NativeSessionRecoveryError{Cause: err}
	}
	return operation()
}

const (
	nativeKeepaliveVerifyInterval = 24 * time.Hour
	nativeRenewalLeadWindow       = 30 * time.Minute
)

func (s *Service) nativeTokensNearExpiry(account domain.Account, row domain.NativeSession, lead time.Duration) (mmeOrCloudKitNear bool, familyNear bool) {
	if s == nil || s.cipher == nil || row.SessionCiphertext == "" || lead <= 0 {
		return false, false
	}
	secrets, err := s.cipher.DecryptNativeSession(account.ID, row.SessionCiphertext, accountAppleLoginID(account))
	if err != nil {
		return false, false
	}
	defer clear(secrets.GSTokens)
	if secrets.GSAAppSession != nil {
		defer secrets.GSAAppSession.Clear()
	}
	now := s.now()
	mmeOrCloudKitNear = nativeTokenLeadDelay(now, lead, secrets.MMEAuthToken, secrets.CloudKitToken) == 0
	familyNear = nativeTokenLeadDelay(now, lead, secrets.GSTokens[applenative.TokenFamily]) == 0
	return mmeOrCloudKitNear, familyNear
}

// MaintainNativeSession renews early while retaining the device identity.
func (s *Service) MaintainNativeSession(ctx context.Context, accountID int64) error {
	account, accErr := s.repo.GetAccount(ctx, accountID)
	if accErr != nil {
		return accErr
	}
	if !account.Enabled {
		return nil
	}
	if s.IsPanicStopActive(ctx) || s.IsAccountRiskFrozen(ctx, accountID) {
		return nil
	}
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil {
		return err
	}
	if row.Status == "authenticated" {
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		if latest, latestErr := s.repo.GetNativeSession(ctx, accountID); latestErr == nil && latest.Status == "authenticated" {
			row = latest
		}
		mmeOrCloudKitNear, familyNear := s.nativeTokensNearExpiry(account, row, nativeRenewalLeadWindow)
		if familyNear && !mmeOrCloudKitNear {
			handled, refreshErr := s.refreshNativeFamilyServiceTokenWithForce(ctx, accountID, true)
			if refreshErr != nil {
				return refreshErr
			}
			if handled {
				s.refreshNativeCapabilityReadiness(ctx, accountID)
				return nil
			}
		}
		if mmeOrCloudKitNear || familyNear {
			if repo, ok := s.repo.(nativeRecoveryRepository); ok {
				config, cfgErr := repo.GetAccountAutoLoginConfig(ctx, accountID)
				if cfgErr != nil && !readinessMissing(cfgErr) {
					return cfgErr
				}
				if cfgErr == nil && config.Enabled && config.Revision >= 1 && config.CredentialsCiphertext != "" {
					if err := s.recoverNativeSessionWithOptions(ctx, accountID, row.SessionCiphertext, mmeOrCloudKitNear); err != nil {
						return err
					}
					s.refreshNativeCapabilityReadiness(ctx, accountID)
					return nil
				}
			}
			return s.verifyNativeSessionKeepalive(ctx, accountID)
		}
		if s.needsNativeKeepaliveVerify(ctx, accountID) {
			return s.verifyNativeSessionKeepalive(ctx, accountID)
		}
		return nil
	}
	repo, ok := s.repo.(nativeRecoveryRepository)
	if !ok {
		return nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if readinessMissing(err) || err == nil && (!config.Enabled || config.Revision < 1 || config.CredentialsCiphertext == "") {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.recoverNativeSession(ctx, accountID, row.SessionCiphertext); err != nil {
		return err
	}
	s.refreshNativeCapabilityReadiness(ctx, accountID)
	return nil
}

func (s *Service) needsNativeKeepaliveVerify(ctx context.Context, accountID int64) bool {
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil || row.Status != "authenticated" {
		return false
	}
	now := s.now()
	confirmed := readinessLatest(row.LastValidatedAt, row.AuthenticatedAt)
	if confirmed == nil || now.Sub(*confirmed) >= nativeKeepaliveVerifyInterval {
		return true
	}
	if capRepo, ok := s.repo.(interface {
		GetCapabilitySession(context.Context, int64, string) (store.CapabilitySession, error)
	}); ok {
		capRow, capErr := capRepo.GetCapabilitySession(ctx, accountID, "gsa_native")
		if capErr == nil && (capRow.LastSuccessAt.IsZero() || now.Sub(capRow.LastSuccessAt) >= nativeKeepaliveVerifyInterval) {
			return true
		}
	}
	return false
}

func (s *Service) verifyNativeSessionKeepalive(ctx context.Context, accountID int64) (upstreamErr error) {
	ctx = withEgressObservation(ctx)
	ctx, finish, err := s.guardAccountEgress(ctx, accountID)
	if err != nil {
		return err
	}
	defer func() { finish(upstreamErr) }()
	conn, err := s.openFamily(ctx, accountID)
	if err != nil {
		upstreamErr = err
		return err
	}
	defer conn.close()
	if conn.session.Status != "authenticated" {
		return nil
	}
	client := applenative.NewMailClient(observeEgressTransport(s.familyHTTPTransport(conn.transport)), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
	defer client.Close()
	err = client.VerifyAccountSettings(ctx)
	if errors.Is(err, applenative.ErrNativeSessionExpired) {
		expectedCiphertext := conn.session.SessionCiphertext
		conn.close()
		if recErr := s.recoverNativeSession(ctx, accountID, expectedCiphertext); recErr != nil {
			upstreamErr = recErr
			return recErr
		}
		s.refreshNativeCapabilityReadiness(ctx, accountID)
		return nil
	}
	if err != nil {
		upstreamErr = err
		return err
	}
	urls := client.ServiceDataURLs()
	if err := s.withAccountLock(ctx, accountID, func() error {
		if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
			return err
		}
		if len(urls) > 0 && !maps.Equal(urls, conn.secrets.ServiceDataURLs) {
			conn.secrets.ServiceDataURLs = maps.Clone(urls)
		}
		return s.persistNativeConnection(ctx, conn)
	}); err != nil {
		return err
	}
	s.refreshNativeCapabilityReadiness(ctx, accountID)
	return nil
}

func (s *Service) refreshNativeCapabilityReadiness(ctx context.Context, accountID int64) {
	s.notifyRuntimePlanChanged(accountID)
	readyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := s.GetAccountReadiness(readyCtx, accountID); err == nil {
		return
	}
	if capRepo, ok := s.repo.(interface {
		GetCapabilitySession(context.Context, int64, string) (store.CapabilitySession, error)
		SaveCapabilitySession(context.Context, store.CapabilitySession) error
	}); ok {
		now := s.now().UTC()
		prev, err := capRepo.GetCapabilitySession(readyCtx, accountID, "gsa_native")
		if err != nil && !readinessMissing(err) {
			return
		}
		row := store.CapabilitySession{
			AccountID:        accountID,
			Capability:       "gsa_native",
			Status:           "ready",
			SessionRevision:  max(prev.SessionRevision+1, now.UnixNano()),
			DeviceGeneration: prev.DeviceGeneration,
			LastSuccessAt:    now,
		}
		_ = capRepo.SaveCapabilitySession(readyCtx, row)
	}
}

func (s *Service) recoverNativeSession(ctx context.Context, accountID int64, expected string) error {
	return s.recoverNativeSessionWithOptions(ctx, accountID, expected, false)
}

func (s *Service) recoverNativeSessionWithOptions(ctx context.Context, accountID int64, expected string, skipSubtokenShortcut bool) error {
	// The code permit is always acquired before taking the account lock.
	return s.WithCodePermit(ctx, accountID, func(ctx context.Context) (resultErr error) {
		ctx, cancel := context.WithTimeout(withEgressObservation(ctx), 2*time.Minute)
		defer cancel()
		repo, ok := s.repo.(nativeRecoveryRepository)
		if !ok || s.cipher == nil {
			return ErrAuthRequired
		}
		current, err := s.repo.GetNativeSession(ctx, accountID)
		if err != nil {
			return err
		}
		var preloadedAccount *domain.Account
		var expFP string
		if current.SessionCiphertext != expected {
			if current.Status != "authenticated" {
				return store.ErrNativeAccountChanged
			}
			acc, accErr := s.repo.GetAccount(ctx, accountID)
			if accErr != nil {
				if skipSubtokenShortcut {
					return accErr
				}
				return nil
			}
			preloadedAccount = &acc
			expFP = s.nativeSessionCredentialFingerprint(acc, expected)
			curFP := s.nativeSessionCredentialFingerprint(acc, current.SessionCiphertext)
			// Only skip recovery when core auth tokens actually changed; a pure
			// ServiceDataURLs update changes ciphertext without refreshing credentials.
			if expFP == "" || curFP == "" || expFP != curFP {
				if skipSubtokenShortcut {
					if curFP == "" {
						return store.ErrNativeAccountChanged
					}
					if mmeStillNear, _ := s.nativeTokensNearExpiry(acc, current, nativeRenewalLeadWindow); mmeStillNear {
						return store.ErrNativeAccountChanged
					}
				}
				return nil
			}
			expected = current.SessionCiphertext
		} else {
			if acc, accErr := s.repo.GetAccount(ctx, accountID); accErr == nil {
				preloadedAccount = &acc
				expFP = s.nativeSessionCredentialFingerprint(acc, expected)
			}
		}
		var currentConfigRev int64
		if cfg, cfgErr := repo.GetAccountAutoLoginConfig(ctx, accountID); cfgErr == nil {
			currentConfigRev = cfg.Revision
		}
		s.nativeRecoveryMu.Lock()
		s.pruneNativeRecoveryLocked()
		previous := s.nativeRecovery[accountID]
		s.nativeRecoveryMu.Unlock()
		if previous.matches(expected, expFP) && (previous.credentialRevision == 0 || previous.credentialRevision == currentConfigRev) && s.now().Before(previous.next) {
			return previous.err
		}
		var riskAccount domain.Account
		var riskRegion string
		defer func() {
			if resultErr != nil && riskAccount.ID > 0 {
				s.RecordAccountRiskOutcome(ctx, riskAccount, riskRegion, resultErr)
			}
			s.nativeRecoveryMu.Lock()
			defer s.nativeRecoveryMu.Unlock()
			if s.nativeRecovery == nil {
				s.nativeRecovery = make(map[int64]nativeRecoveryAttempt)
			}
			s.pruneNativeRecoveryLocked()
			if resultErr != nil {
				backoff, bindRev := nativeRecoveryBackoff(resultErr)
				rev := int64(0)
				if bindRev {
					rev = currentConfigRev
				}
				s.nativeRecovery[accountID] = nativeRecoveryAttempt{ciphertext: expected, fingerprint: expFP, credentialRevision: rev, next: s.now().Add(backoff), err: resultErr}
			} else {
				delete(s.nativeRecovery, accountID)
			}
		}()
		var account domain.Account
		if preloadedAccount != nil {
			account = *preloadedAccount
		} else {
			account, err = s.repo.GetAccount(ctx, accountID)
			if err != nil {
				return err
			}
		}
		if !account.Enabled || !sameNativeAccount(account, account) {
			return ErrAccountUnavailable
		}
		if s.IsPanicStopActive(ctx) {
			return ErrAntiBanPanicStop
		}
		if s.IsAccountRiskFrozen(ctx, accountID) {
			return ErrAccountRiskFrozen
		}
		riskAccount = account
		local, err := s.GetLocalDeviceStatus(ctx, accountID)
		if err != nil {
			return err
		}
		if !local.OnboardingCompleted {
			if migrated, migErr := s.MigrateLegacyTrustedDevice(ctx, accountID); migErr == nil && migrated {
				local, err = s.GetLocalDeviceStatus(ctx, accountID)
				if err != nil {
					return err
				}
			}
		}
		if !local.OnboardingCompleted {
			return applenative.ErrNativeSessionExpired
		}
		config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
		if err != nil {
			return err
		}
		riskRegion = config.Region
		if !config.Enabled || config.Revision < 1 || config.CredentialsCiphertext == "" {
			return ErrAuthRequired
		}
		credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), config.CredentialsCiphertext)
		if err != nil {
			return err
		}
		password := []byte(credentials.Password)
		credentials.Password = ""
		defer clear(password)
		if len(password) == 0 {
			return ErrAuthRequired
		}
		device, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return ErrAuthRequired
		}
		generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if err != nil {
			return err
		}
		if generation.GenerationNo != local.ActiveGeneration || generation.Status != "active" {
			return store.ErrNativeAccountChanged
		}
		transport, err := s.familyTransport(account)
		if err != nil {
			return err
		}
		if !s.isPooledFamilyTransport(transport) {
			defer transport.CloseIdleConnections()
		}
		ctx, finish, err := s.guardEgress(ctx, account)
		if err != nil {
			return err
		}
		defer func() { finish(resultErr) }()
		roundTripper := observeEgressTransport(s.familyHTTPTransport(transport), true)
		token, err := s.apsPushToken(ctx, accountID, identity.APSTokenB64)
		if err != nil {
			return err
		}
		defer clear(token)
		client := applenative.NewGSAClient(roundTripper, s.cfg.NativeTimeout, func(callCtx context.Context) (map[string]string, error) {
			regionCtx := context.WithValue(callCtx, nativeRegionContextKey{}, config.Region)
			headers, err := s.resolveAnisetteHeaders(regionCtx, accountID, identity, token, roundTripper)
			if err != nil {
				return nil, err
			}
			return s.accountDeviceHeaders(regionCtx, accountID, identity, headers), nil
		})
		defer client.Close()
		if len(token) == 32 {
			client.SetPushToken(token)
		}
		old, err := s.cipher.DecryptNativeSession(accountID, expected, accountAppleLoginID(account))
		if err != nil {
			old, err = s.cipher.DecryptNativeCheckpoint(accountID, expected, accountAppleLoginID(account))
		}
		if err != nil {
			return ErrAuthRequired
		}
		markExternalManualRequired := func() error {
			row := current
			row.Status = "expired"
			row.LastErrorCode = "MANUAL_LOGIN_REQUIRED"
			_ = s.withAccountLock(ctx, accountID, func() error {
				return s.saveNativeSessionCAS(ctx, expected, row, proxyRevision(account))
			})
			s.markAccountSelfHealManualRequired(ctx, accountID, "external_device_manual_login_required")
			return errors.Join(ErrAuthRequired, ErrLocalCodeUnavailable)
		}
		if !local.LocalCodeEligible && len(old.GSACookies) == 0 {
			if old.GSAAppSession != nil {
				old.GSAAppSession.Clear()
			}
			clear(old.GSTokens)
			return markExternalManualRequired()
		}
		if err == nil {
			client.RestoreCookies(old.GSACookies)
			if !skipSubtokenShortcut {
				if refreshed, subErr := s.tryRefreshNativeSubtokensInPermit(ctx, account, current, expected, device, generation, config.Revision, &old, client, repo); subErr != nil {
					if old.GSAAppSession != nil {
						old.GSAAppSession.Clear()
					}
					clear(old.GSTokens)
					return subErr
				} else if refreshed {
					if old.GSAAppSession != nil {
						old.GSAAppSession.Clear()
					}
					clear(old.GSTokens)
					return nil
				}
			}
			if old.GSAAppSession != nil {
				old.GSAAppSession.Clear()
			}
			clear(old.GSTokens)
		}
		// 外部设备（!LocalCodeEligible）严禁在后台恢复路径执行完整密码 SRP 登录，
		// 避免每轮定时恢复向号主真实设备反复轰炸 2FA 弹窗；直接标记需人工重新登录。
		if !local.LocalCodeEligible {
			return markExternalManualRequired()
		}
		var endWindow func()
		if local.LocalCodeEligible {
			endWindow = s.BeginLocalSignInWindow(accountID, uuid.NewString())
			defer endWindow()
		}
		if err := s.WaitSensitiveOpPaceForAccount(ctx, account); err != nil {
			return err
		}
		state, err := client.Login(ctx, accountAppleLoginID(account), password)
		if endWindow != nil && (err != nil || state.Continuation != "trustedDeviceSecondaryAuth") {
			endWindow()
		}
		if err != nil {
			if errors.Is(err, applenative.ErrAccountLocked) {
				s.RecordAccountRiskOutcome(ctx, account, "", err)
			} else if errors.Is(err, applenative.ErrInvalidCredentials) {
				row := current
				row.Status, row.LastErrorCode = "expired", "NATIVE_CREDENTIALS_INVALID"
				_ = s.withAccountLock(ctx, accountID, func() error {
					return s.saveNativeSessionCAS(ctx, expected, row, proxyRevision(account))
				})
			}
			return err
		}
		defer func() { state.Clear() }()
		var lastCheckpointed domain.NativeSessionSecrets
		hasCheckpointed := false
		checkpointRoot := func(code string) error {
			prepareNativeLoginTokens(state, nil)
			if current.Status == "authenticated" {
				return nil
			}
			cookies := client.Cookies()
			if !hasVerifiedNativeRootCredentials(state, cookies) {
				return nil
			}
			appleID := accountAppleLoginID(account)
			curr := nativeRootSecrets(appleID, state, cookies)
			if code == "" {
				if hasCheckpointed && sameNativeRootCheckpoint(lastCheckpointed, curr) {
					return nil
				}
				code = "ROOT_CHECKPOINT_PENDING"
			}
			checkpointBox, cpErr := s.cipher.EncryptNativeRootCheckpoint(accountID, curr, appleID)
			if cpErr != nil {
				return cpErr
			}
			cpRow := domain.NativeSession{
				AccountID:         accountID,
				AccountEmail:      account.Email,
				AppleID:           appleID,
				Status:            "delegate_failed",
				HasFamilyToken:    state.Tokens[applenative.TokenFamily] != "",
				DelegateProfile:   "iosbuddy",
				LastErrorCode:     code,
				SessionCiphertext: checkpointBox,
			}
			if cpErr := s.withAccountLock(ctx, accountID, func() error {
				if err := s.runtimeLeaseFence(ctx, accountID); err != nil {
					return err
				}
				latest, err := s.repo.GetAccount(ctx, accountID)
				if err != nil {
					return err
				}
				if !sameNativeAccount(account, latest) || !strings.EqualFold(cpRow.AppleID, accountAppleLoginID(latest)) {
					return store.ErrNativeAccountChanged
				}
				return repo.CompareAndSwapNativeSessionForDevice(ctx, expected, device.DeviceCiphertext, generation.GenerationNo, config.Revision, cpRow, proxyRevision(account))
			}); cpErr != nil {
				return cpErr
			}
			expected = checkpointBox
			lastCheckpointed = curr
			hasCheckpointed = true
			return nil
		}
		web2FAVerified := false
		if state.Continuation != "" {
			// A challenge on the new login says nothing about the saved session.
			if state.Continuation != "trustedDeviceSecondaryAuth" || !local.LocalCodeEligible {
				return errors.Join(ErrAuthRequired, ErrLocalCodeUnavailable)
			}
			code, err := s.nativeRecoveryCode(ctx, accountID, generation.GenerationNo)
			if errors.Is(err, ErrLocalCodeUnavailable) {
				return errors.Join(ErrAuthRequired, err)
			}
			if err != nil {
				return err
			}
			if err := s.WaitSensitiveOpPaceForAccount(ctx, account); err != nil {
				return err
			}
			if err := client.VerifyCode(ctx, state, applenative.MethodTrustedDevice, 0, code); err != nil {
				return err
			}
			endWindow()
			code = ""
			web2FAVerified = state.Web2FAVerified()
			if web2FAVerified {
				state.PET = ""
				delete(state.Tokens, applenative.TokenPET)
			}
			if err := checkpointRoot(""); err != nil {
				return err
			}
			// Validate may omit fresh PET material; repeat SRP with verified cookies.
			if web2FAVerified || state.PasswordEquivalentToken() == "" || state.NeedsPasswordFallback() {
				if web2FAVerified && state.HasWebVerificationSession() {
					if trustErr := client.TrustWebAuthSession(ctx, state); trustErr != nil {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						logGSAAuthFailure(ctx, "apple_native_recovery_2sv_trust", accountID, trustErr)
						if errors.Is(trustErr, applenative.ErrRateLimited) || errors.Is(trustErr, applenative.ErrAccountLocked) || errors.Is(trustErr, applenative.ErrSignInRestricted) || errors.Is(trustErr, applenative.ErrRiskBlocked) {
							return trustErr
						}
					}
				}
				if err := s.WaitSensitiveOpPaceForAccount(ctx, account); err != nil {
					return err
				}
				fresh, reloginErr := client.LoginAfter2FAWithState(ctx, state, accountAppleLoginID(account), password)
				if reloginErr != nil {
					if web2FAVerified || post2FAReloginFatal(reloginErr) || !canFallbackToDirectPET(state) {
						return reloginErr
					}
				} else if fresh.Continuation != "" || fresh.ADSID != state.ADSID {
					adsidMatch := fresh.ADSID == state.ADSID
					fresh.Clear()
					if web2FAVerified || !adsidMatch || !canFallbackToDirectPET(state) {
						return applenative.ErrAppTokenMissing
					}
				} else {
					if web2FAVerified {
						delete(state.Tokens, applenative.TokenPET)
						state.PET = ""
					}
					prepareNativeLoginTokens(fresh, state.Tokens)
					state.Clear()
					state = fresh
					if err := checkpointRoot(""); err != nil {
						return err
					}
				}
			}
		} else {
			if err := checkpointRoot(""); err != nil {
				return err
			}
		}
		appSession := state.AppTokenSession()
		defer appSession.Clear()
		if err := client.FetchRequiredTokens(ctx, state); err != nil &&
			!(!web2FAVerified && (errors.Is(err, applenative.ErrAppTokenMissing) || errors.Is(err, applenative.ErrUpstreamService)) && canFallbackToDirectPET(state)) {
			return err
		}
		if err := checkpointRoot(""); err != nil {
			return err
		}
		headers, err := client.Headers(ctx)
		if err != nil {
			return err
		}
		delegate, err := s.loginNativeDelegatesWithRecoveryTermsBridge(ctx, account, config.Region, password, state, roundTripper, headers, client)
		if err != nil {
			if code := applenative.DelegateDiagnosticCode(err); hasCheckpointed && code != "" {
				if saveErr := checkpointRoot(code); saveErr != nil {
					return errors.Join(saveErr, err)
				}
			}
			return err
		}
		now := s.now()
		secrets := domain.NativeSessionSecrets{AppleID: accountAppleLoginID(account), ADSID: state.ADSID, DSID: delegate.DSID, MMEAuthToken: delegate.MMEAuthToken, CloudKitToken: delegate.CloudKitToken, GSTokens: maps.Clone(state.Tokens), GSACookies: client.Cookies(), ServiceDataURLs: delegate.ServiceDataURLs, DelegateProfile: "iosbuddy", AuthenticatedAt: now, UpdatedAt: now}
		defer clear(secrets.GSTokens)
		if appSession.IdentityToken != "" {
			secrets.GSAAppSession = &appSession
		}
		inferredRegion := secrets.AuthoritativeRegion()
		box, err := s.cipher.EncryptNativeSession(accountID, secrets, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		row := domain.NativeSession{AccountID: accountID, AccountEmail: account.Email, AppleID: accountAppleLoginID(account), Status: "authenticated", HasMMEToken: delegate.MMEAuthToken != "", HasFamilyToken: state.Tokens[applenative.TokenFamily] != "", DelegateProfile: "iosbuddy", SessionCiphertext: box, AuthenticatedAt: &now, LastValidatedAt: &now}
		shouldScheduleMailbox := !isAppleICloudMailboxAddress(account.Email) &&
			!isAppleICloudMailboxAddress(accountAppleLoginID(account)) &&
			!isAppleICloudMailboxAddress(delegate.ServiceDataURLs["nativeICloudAlias"]) &&
			!isAppleICloudMailboxAddress(delegate.ServiceDataURLs["mailPrimaryEmail"]) &&
			!strings.EqualFold(strings.TrimSpace(delegate.ServiceDataURLs["mailAvailable"]), "false")
		recoveredReceiveMode := account.ReceiveMode
		casErr := s.withAccountLock(ctx, accountID, func() error {
			if err := s.runtimeLeaseFence(ctx, accountID); err != nil {
				return err
			}
			latest, err := s.repo.GetAccount(ctx, accountID)
			if err != nil {
				return err
			}
			if !sameNativeAccount(account, latest) || !strings.EqualFold(row.AppleID, accountAppleLoginID(latest)) {
				return store.ErrNativeAccountChanged
			}
			recoveredReceiveMode = latest.ReceiveMode
			if err := repo.CompareAndSwapNativeSessionForDevice(ctx, expected, device.DeviceCiphertext, generation.GenerationNo, config.Revision, row, proxyRevision(account)); err != nil {
				return err
			}
			if shouldScheduleMailbox {
				s.scheduleRecoveredNativeMailboxBootstrap(account, box)
			}
			return nil
		})
		if casErr == nil {
			s.syncNativeAuthoritativeRegion(ctx, accountID, inferredRegion)
			s.resetSelfHealAfterNativeRecovery(ctx, accountID, recoveredReceiveMode)
		}
		return casErr
	})
}

func (s *Service) markAccountSelfHealManualRequired(ctx context.Context, accountID int64, reason string) {
	if s == nil || s.repo == nil || accountID <= 0 {
		return
	}
	if marker, ok := s.repo.(interface {
		MarkAccountManualRequired(context.Context, int64, string, time.Time) error
	}); ok {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = marker.MarkAccountManualRequired(saveCtx, accountID, reason, s.now().UTC())
	}
}

func (s *Service) resetSelfHealAfterNativeRecovery(ctx context.Context, accountID int64, receiveMode string) {
	if resetter, ok := s.repo.(interface {
		ResetAccountSelfHealOnNativeAuth(context.Context, int64, time.Time) error
	}); ok {
		_ = resetter.ResetAccountSelfHealOnNativeAuth(ctx, accountID, s.now().UTC())
		return
	}
	if domain.NormalizeReceiveMode(receiveMode) != domain.ReceiveModeNative {
		return
	}
	if resetter, ok := s.repo.(interface {
		ResetAccountSelfHeal(context.Context, int64, string, time.Time) error
	}); ok {
		_ = resetter.ResetAccountSelfHeal(ctx, accountID, "native_session_recovered", s.now().UTC())
	}
}

func (s *Service) scheduleRecoveredNativeMailboxBootstrap(account domain.Account, expectedCiphertext string) {
	if s == nil || account.ID <= 0 || strings.TrimSpace(expectedCiphertext) == "" {
		return
	}
	s.recoveryMailboxMu.Lock()
	if s.recoveryMailboxClosed {
		s.recoveryMailboxMu.Unlock()
		return
	}
	if s.recoveryMailboxTasks == nil {
		s.recoveryMailboxTasks = make(map[int64]*recoveryMailboxTask)
	}
	if existing, ok := s.recoveryMailboxTasks[account.ID]; ok {
		var cancelStale context.CancelFunc
		if existing.hasPending {
			if existing.pendingCiphertext != expectedCiphertext {
				existing.pendingAccount = account
				existing.pendingCiphertext = expectedCiphertext
			}
		} else if existing.runningCiphertext != expectedCiphertext {
			existing.hasPending = true
			existing.pendingAccount = account
			existing.pendingCiphertext = expectedCiphertext
			cancelStale = existing.cancel
		}
		s.recoveryMailboxMu.Unlock()
		if cancelStale != nil {
			cancelStale()
		}
		return
	}
	task := &recoveryMailboxTask{
		runningAccount:    account,
		runningCiphertext: expectedCiphertext,
	}
	s.recoveryMailboxTasks[account.ID] = task
	s.recoveryMailboxWG.Add(1)
	s.recoveryMailboxMu.Unlock()

	go func() {
		defer s.recoveryMailboxWG.Done()
		curAccount := account
		curCiphertext := expectedCiphertext
		for {
			mailCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			s.recoveryMailboxMu.Lock()
			if s.recoveryMailboxClosed || s.recoveryMailboxTasks[account.ID] != task {
				delete(s.recoveryMailboxTasks, account.ID)
				s.recoveryMailboxMu.Unlock()
				cancel()
				return
			}
			task.cancel = cancel
			s.recoveryMailboxMu.Unlock()

			s.bootstrapRecoveredNativeMailboxBestEffort(mailCtx, curAccount, curCiphertext)
			cancel()

			s.recoveryMailboxMu.Lock()
			if s.recoveryMailboxClosed || s.recoveryMailboxTasks[account.ID] != task || !task.hasPending {
				if s.recoveryMailboxTasks[account.ID] == task {
					delete(s.recoveryMailboxTasks, account.ID)
				}
				s.recoveryMailboxMu.Unlock()
				return
			}
			curAccount = task.pendingAccount
			curCiphertext = task.pendingCiphertext
			task.runningAccount = curAccount
			task.runningCiphertext = curCiphertext
			task.hasPending = false
			task.pendingAccount = domain.Account{}
			task.pendingCiphertext = ""
			task.cancel = nil
			s.recoveryMailboxMu.Unlock()
		}
	}()
}

func (s *Service) cancelRecoveryMailboxBootstrap(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.recoveryMailboxMu.Lock()
	task := s.recoveryMailboxTasks[accountID]
	var cancel context.CancelFunc
	if task != nil {
		task.hasPending = false
		task.pendingAccount = domain.Account{}
		task.pendingCiphertext = ""
		cancel = task.cancel
	}
	s.recoveryMailboxMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) evictRecoveryMailboxBootstrap(accountID int64, latest domain.Account, lookupErr error) {
	if s == nil || accountID <= 0 {
		return
	}
	notFound := errors.Is(lookupErr, store.ErrNotFound)
	if !notFound && lookupErr != nil {
		return
	}
	s.recoveryMailboxMu.Lock()
	task := s.recoveryMailboxTasks[accountID]
	var cancel context.CancelFunc
	if task != nil {
		if task.hasPending && (notFound || !sameNativeAccount(task.pendingAccount, latest)) {
			task.hasPending = false
			task.pendingAccount = domain.Account{}
			task.pendingCiphertext = ""
		}
		if notFound || !sameNativeAccount(task.runningAccount, latest) {
			cancel = task.cancel
		}
	}
	s.recoveryMailboxMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.evictFamilyTransportsForAccount(accountID, latest, lookupErr)
}

func (s *Service) closeRecoveryMailboxBootstraps() {
	if s == nil {
		return
	}
	s.recoveryMailboxMu.Lock()
	s.recoveryMailboxClosed = true
	cancels := make([]context.CancelFunc, 0, len(s.recoveryMailboxTasks))
	for _, task := range s.recoveryMailboxTasks {
		if task != nil {
			task.hasPending = false
			task.pendingAccount = domain.Account{}
			task.pendingCiphertext = ""
			if task.cancel != nil {
				cancels = append(cancels, task.cancel)
			}
		}
	}
	s.recoveryMailboxMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	s.recoveryMailboxWG.Wait()
	s.closeFamilyTransports()
}

func (s *Service) bootstrapRecoveredNativeMailboxBestEffort(mailCtx context.Context, expectedAccount domain.Account, expectedCiphertext string) {
	if !expectedAccount.Enabled || s.IsPanicStopActive(mailCtx) || s.IsAccountRiskFrozen(mailCtx, expectedAccount.ID) {
		return
	}
	accountID := expectedAccount.ID
	conn, err := s.openFamily(mailCtx, accountID)
	if err != nil || conn == nil {
		return
	}
	closed := false
	closeConn := func(sc *applenative.ICloudMailSetupClient) {
		if sc != nil {
			sc.Close()
		}
		if !closed {
			closed = true
			conn.close()
		}
	}
	defer func() { closeConn(nil) }()

	if !sameNativeAccount(expectedAccount, conn.account) ||
		conn.session.Status != "authenticated" ||
		conn.session.SessionCiphertext != expectedCiphertext {
		return
	}
	if isAppleICloudMailboxAddress(conn.account.Email) ||
		isAppleICloudMailboxAddress(accountAppleLoginID(conn.account)) ||
		isAppleICloudMailboxAddress(conn.secrets.ServiceDataURLs["nativeICloudAlias"]) ||
		isAppleICloudMailboxAddress(conn.secrets.ServiceDataURLs["mailPrimaryEmail"]) {
		return
	}

	checkStrictSourceLocked := func() error {
		latestAccount, acctErr := s.repo.GetAccount(mailCtx, accountID)
		if acctErr != nil {
			return acctErr
		}
		if !sameNativeAccount(expectedAccount, latestAccount) {
			return store.ErrNativeAccountChanged
		}
		if conn.deviceCiphertext != "" {
			curDevice, devErr := s.repo.GetNativeDevice(mailCtx, accountID)
			if devErr != nil || curDevice.DeviceCiphertext != conn.deviceCiphertext {
				return store.ErrNativeAccountChanged
			}
		}
		curSession, sessErr := s.repo.GetNativeSession(mailCtx, accountID)
		if sessErr != nil {
			return sessErr
		}
		if curSession.Status != "authenticated" || curSession.SessionCiphertext != conn.session.SessionCiphertext {
			return store.ErrNativeAccountChanged
		}
		return nil
	}
	checkStrictSource := func() bool {
		return s.withAccountLock(mailCtx, accountID, checkStrictSourceLocked) == nil
	}

	progressRepo, hasProgressRepo := s.repo.(mailSetupProgressRepository)
	var initProg store.MailSetupProgress
	if hasProgressRepo {
		var progErr error
		initProg, progErr = progressRepo.GetMailSetupProgress(mailCtx, expectedAccount)
		if progErr != nil {
			return
		}
	}

	setupClient := applenative.NewICloudMailSetupClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
	s.attachFreshSetupHeaders(mailCtx, accountID, conn.transport, conn.creds.AnisetteHeaders, setupClient)
	defer func() { closeConn(setupClient) }()

	persistStrictSetup := func(claimedEmail string, termsClean, mailDisabled bool) error {
		readbackTS := s.now().UTC()
		nextURLs := maps.Clone(setupClient.ServiceDataURLs())
		if nextURLs == nil {
			nextURLs = make(map[string]string)
		}
		if termsClean {
			nextURLs["nativeTermsUpdateNeeded"] = "false"
			nextURLs["nativeAccountActivated"] = "true"
			delete(nextURLs, "nativeTermsNeeded")
			stampNativeSetupConfirmedAt(nextURLs, readbackTS)
		} else if !mailDisabled && claimedEmail == "" {
			nextURLs["nativeTermsUpdateNeeded"] = "true"
			nextURLs["nativeAccountActivated"] = "false"
			stampNativeSetupConfirmedAt(nextURLs, readbackTS)
		}
		if mailDisabled {
			purgeDisabledNativeMailAttributes(nextURLs)
			stampNativeMailConfirmedAt(nextURLs, readbackTS)
		} else if isAppleICloudMailboxAddress(claimedEmail) {
			applyConfirmedNativeMailboxAttrs(nextURLs, claimedEmail)
			stampNativeMailConfirmedAt(nextURLs, readbackTS)
		}
		return s.withAccountLock(mailCtx, accountID, func() error {
			if err := checkStrictSourceLocked(); err != nil {
				return err
			}
			conn.secrets.ServiceDataURLs = nextURLs
			return s.persistNativeConnection(mailCtx, conn)
		})
	}

	refreshAndSwitchNativeMail := func(claimedEmail string, termsClean bool) {
		setupClient.Close()
		mailClient := applenative.NewMailClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
		mailClient.FallbackEmail = claimedEmail
		defer mailClient.Close()

		if _, cfgErr := mailClient.RefreshConfig(mailCtx); cfgErr != nil {
			if strings.EqualFold(strings.TrimSpace(mailClient.ServiceDataURLs()["mailAvailable"]), "false") {
				_ = persistStrictSetup("", termsClean, true)
			} else {
				slog.WarnContext(mailCtx, "apple_native_recovery_first_mailbox_failed",
					"account_id", accountID, "stage", "refresh_config", "error_category", post2FAFailureSummary(cfgErr))
			}
			return
		}
		refreshedURLs := maps.Clone(mailClient.ServiceDataURLs())
		if refreshedURLs == nil {
			refreshedURLs = make(map[string]string)
		}
		_ = s.withAccountLock(mailCtx, accountID, func() error {
			if err := checkStrictSourceLocked(); err != nil {
				return err
			}
			carryForwardNativeMailURLs(refreshedURLs, conn.secrets.ServiceDataURLs)
			conn.secrets.ServiceDataURLs = refreshedURLs
			if err := s.persistNativeConnection(mailCtx, conn); err != nil {
				return err
			}
			return s.promoteAccountNativeMailTransportLocked(mailCtx, expectedAccount)
		})
	}

	reconcileReadbackMailbox := func(claimedEmail string, termsClean bool) {
		if persistErr := persistStrictSetup(claimedEmail, termsClean, false); persistErr != nil {
			if !errors.Is(persistErr, store.ErrNativeAccountChanged) {
				slog.WarnContext(mailCtx, "apple_native_recovery_first_mailbox_failed",
					"account_id", accountID, "stage", "persist_strict", "error_category", post2FAFailureSummary(persistErr))
			}
			return
		}
		if hasProgressRepo && termsClean {
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(mailCtx), 5*time.Second)
			curProg, progErr := progressRepo.GetMailSetupProgress(saveCtx, expectedAccount)
			if progErr == nil && creationPending(curProg) && strings.EqualFold(claimedEmail, curProg.CandidateEmail) {
				_, _ = progressRepo.FinishMailSetup(saveCtx, expectedAccount, curProg.OperationID, "ready")
			}
			cancel()
		}
		refreshAndSwitchNativeMail(claimedEmail, termsClean)
	}

	status, err := setupClient.Inspect(mailCtx)
	if err != nil {
		if !errors.Is(err, applenative.ErrNativeSetupBridgeRequired) {
			slog.WarnContext(mailCtx, "apple_native_recovery_first_mailbox_failed",
				"account_id", accountID, "stage", "inspect", "error_category", post2FAFailureSummary(err))
		}
		return
	}

	// When a manual or prior mailbox creation is already pending confirmation,
	// strictly perform read-only reconciliation and never bind another address.
	if creationPending(initProg) {
		termsClean := status.AccountActivated && !status.TermsUpdateNeeded
		if status.HasICloudMailbox && isAppleICloudMailboxAddress(status.ICloudEmail) {
			reconcileReadbackMailbox(strings.ToLower(strings.TrimSpace(status.ICloudEmail)), termsClean)
		} else if status.MailExplicitlyDisabled {
			_ = persistStrictSetup("", termsClean, true)
		}
		return
	}

	// 后台恢复路径仅做只读对账：严禁静默调用 AcceptTerms 或用随机候选地址 ActivateEmail 抢注不可逆 @icloud.com 邮箱。
	if status.TermsUpdateNeeded || !status.AccountActivated {
		if !checkStrictSource() {
			return
		}
		if persistErr := persistStrictSetup("", false, false); persistErr != nil && !errors.Is(persistErr, store.ErrNativeAccountChanged) {
			slog.WarnContext(mailCtx, "apple_native_recovery_first_mailbox_failed",
				"account_id", accountID, "stage", "persist_terms_pending", "error_category", post2FAFailureSummary(persistErr))
		}
		slog.InfoContext(mailCtx, "apple_native_recovery_mailbox_pending_confirmation",
			"account_id", accountID,
			"terms_update_needed", status.TermsUpdateNeeded,
			"account_activated", status.AccountActivated)
		return
	}
	termsClean := status.AccountActivated && !status.TermsUpdateNeeded
	if status.HasICloudMailbox && isAppleICloudMailboxAddress(status.ICloudEmail) {
		reconcileReadbackMailbox(strings.ToLower(strings.TrimSpace(status.ICloudEmail)), termsClean)
		return
	}
	if status.MailExplicitlyDisabled {
		if persistErr := persistStrictSetup("", termsClean, true); persistErr != nil && !errors.Is(persistErr, store.ErrNativeAccountChanged) {
			slog.WarnContext(mailCtx, "apple_native_recovery_first_mailbox_failed",
				"account_id", accountID, "stage", "persist_disabled", "error_category", post2FAFailureSummary(persistErr))
		}
		return
	}
	if checkStrictSource() {
		slog.InfoContext(mailCtx, "apple_native_recovery_mailbox_manual_activation_required",
			"account_id", accountID,
			"terms_clean", termsClean)
	}
}

func (s *Service) tryRefreshNativeSubtokensInPermit(
	ctx context.Context,
	account domain.Account,
	current domain.NativeSession,
	expected string,
	device domain.NativeDevice,
	generation store.DeviceGeneration,
	configRev int64,
	old *domain.NativeSessionSecrets,
	client *applenative.GSAClient,
	repo nativeRecoveryRepository,
) (bool, error) {
	if current.Status != "authenticated" || current.LastErrorCode == "ROOT_CHECKPOINT_PENDING" || old == nil || client == nil || repo == nil {
		return false, nil
	}
	master := old.GSAAppSession
	if strings.TrimSpace(old.DSID) == "" || strings.TrimSpace(old.ADSID) == "" || strings.TrimSpace(old.MMEAuthToken) == "" ||
		master == nil || strings.TrimSpace(master.IdentityToken) == "" || len(master.SessionKey) != 32 || len(master.Ticket) == 0 {
		return false, nil
	}
	updated := false
	var transientErr error
	services := []string{applenative.TokenFamily, applenative.TokenICloud}
	if device.HasAPSCredential || strings.TrimSpace(old.GSTokens[applenative.TokenHeartbeat]) != "" {
		services = append(services, applenative.TokenHeartbeat)
	}
	for _, service := range services {
		token, err := client.RefreshAppToken(ctx, old.ADSID, *master, service)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if errors.Is(err, applenative.ErrAccountLocked) ||
				errors.Is(err, applenative.ErrSignInRestricted) ||
				errors.Is(err, applenative.ErrRiskBlocked) ||
				errors.Is(err, applenative.ErrRateLimited) ||
				errors.Is(err, applenative.ErrAccountRepairRequired) {
				return false, err
			}
			if errors.Is(err, applenative.ErrInvalidCredentials) ||
				errors.Is(err, applenative.ErrAppTokenMissing) ||
				errors.Is(err, applenative.ErrNativeSessionExpired) {
				continue
			}
			transientErr = err
			continue
		}
		trimmed := strings.TrimSpace(token)
		if trimmed != "" && trimmed != strings.TrimSpace(old.GSTokens[service]) {
			if old.GSTokens == nil {
				old.GSTokens = make(map[string]string)
			}
			old.GSTokens[service] = trimmed
			updated = true
		}
	}
	if !updated {
		if transientErr != nil {
			return false, transientErr
		}
		return false, nil
	}
	old.GSACookies = client.Cookies()
	now := s.now()
	old.UpdatedAt = now
	box, err := s.cipher.EncryptNativeSession(account.ID, *old, accountAppleLoginID(account))
	if err != nil {
		return false, err
	}
	row := current
	row.AccountEmail = account.Email
	row.SessionCiphertext = box
	row.HasMMEToken = true
	row.HasFamilyToken = strings.TrimSpace(old.GSTokens[applenative.TokenFamily]) != ""
	row.LastErrorCode = ""
	row.LastValidatedAt = &now
	if err := s.withAccountLock(ctx, account.ID, func() error {
		if err := s.runtimeLeaseFence(ctx, account.ID); err != nil {
			return err
		}
		active, err := repo.GetActiveDeviceGeneration(ctx, account.ID)
		if readinessMissing(err) {
			active, err = store.DeviceGeneration{}, nil
		}
		if err != nil {
			return err
		}
		if active != generation {
			return store.ErrNativeAccountChanged
		}
		return repo.CompareAndSwapNativeSessionForDevice(ctx, expected, device.DeviceCiphertext, generation.GenerationNo, configRev, row, proxyRevision(account))
	}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) pruneNativeRecoveryLocked() {
	now := s.now()
	var oldestID int64
	var oldest time.Time
	for id, attempt := range s.nativeRecovery {
		if !now.Before(attempt.next) {
			delete(s.nativeRecovery, id)
			continue
		}
		if oldest.IsZero() || attempt.next.Before(oldest) {
			oldestID, oldest = id, attempt.next
		}
	}
	if len(s.nativeRecovery) >= 1024 {
		delete(s.nativeRecovery, oldestID)
	}
}

func (s *Service) nativeRecoveryCode(ctx context.Context, accountID int64, generation int) (string, error) {
	for {
		result, err := s.GenerateTrustedDeviceCode(ctx, accountID)
		code := result.Code
		if err != nil {
			return "", err
		}
		if !validChallengeCode(code) {
			return "", applenative.ErrVerificationCode
		}
		used, err := s.reserveCode(accountID, generation, code)
		if err != nil {
			return "", err
		}
		if !used {
			return code, nil
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Service) loginNativeDelegatesWithRecoveryTermsBridge(
	ctx context.Context,
	account domain.Account,
	configuredRegion string,
	password []byte,
	state *applenative.GSALogin,
	roundTripper http.RoundTripper,
	headers map[string]string,
	client *applenative.GSAClient,
) (applenative.DelegateTokens, error) {
	regionCtx := context.WithValue(ctx, nativeRegionContextKey{}, configuredRegion)
	delegate, err := s.loginNativeDelegates(regionCtx, account, state, roundTripper, headers, client)
	if err == nil || !shouldRetryNativeDelegateTermsViaWeb(err) {
		return delegate, err
	}
	repairBridge := s.accountRepairBridge()
	if repairBridge == nil {
		return delegate, err
	}
	if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, account); paceErr != nil {
		return applenative.DelegateTokens{}, paceErr
	}
	termsRegion := resolveNativeDelegateTermsRegion(err, s.resolveAccountNativeRegion(regionCtx, account.ID))
	accepted, termsErr := repairBridge.BridgeAcceptTermsPre2FA(ctx, account.ID, string(password), termsRegion, "")
	if termsErr == nil && accepted {
		if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, account); paceErr != nil {
			return applenative.DelegateTokens{}, paceErr
		}
		freshHeaders, hErr := client.Headers(ctx)
		if hErr == nil {
			retryDelegate, retryErr := s.loginNativeDelegates(regionCtx, account, state, roundTripper, freshHeaders, client)
			if retryErr == nil {
				return retryDelegate, nil
			}
			if isFatalTermsBridgeError(retryErr) {
				return applenative.DelegateTokens{}, retryErr
			}
			return applenative.DelegateTokens{}, applenative.PreferDelegateError(err, retryErr)
		}
		if isFatalTermsBridgeError(hErr) {
			return applenative.DelegateTokens{}, hErr
		}
		return applenative.DelegateTokens{}, err
	}
	if isFatalTermsBridgeError(termsErr) {
		return applenative.DelegateTokens{}, termsErr
	}
	if termsErr != nil {
		slog.WarnContext(ctx, "apple_native_pre2fa_terms_bridge_failed",
			"account_id", account.ID,
			"stage", "recovery_delegate_rejected",
			"error_category", post2FAFailureSummary(termsErr))
	}
	return applenative.DelegateTokens{}, err
}
