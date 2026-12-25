package applefamily

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

type MemberAddResult struct {
	NativeAuthResult
	Method              string        `json:"method"`
	PhoneID             int           `json:"phone_id,omitempty"`
	Status              string        `json:"status"`
	ChallengeID         string        `json:"challenge_id,omitempty"`
	TargetAccountID     int64         `json:"target_account_id,omitempty"`
	TargetEmail         string        `json:"target_email,omitempty"`
	ExpiresAt           *time.Time    `json:"expires_at,omitempty"`
	OrganizerFamily     *FamilyStatus `json:"organizer_family,omitempty"`
	TargetStorageJoined bool          `json:"target_storage_joined"`
	TargetStorageError  string        `json:"target_storage_error"`
}

type memberAddChallenge struct {
	verification             nativeChallenge
	organizerDevice          *authDeviceSource
	targetDevice             *authDeviceSource
	users                    int
	retired                  bool
	organizerSession         domain.NativeSession
	targetSession            domain.NativeSession
	method                   string
	phoneID                  int
	id                       string
	adminID                  int64
	organizer, target        domain.Account
	autoJoin                 bool
	client                   memberGSA
	state                    *applenative.GSALogin
	passwordBox              string
	lifetime                 context.Context
	cancel                   context.CancelFunc
	stopExpiry               func() bool
	expiresAt                time.Time
	verifyAfter              time.Time
	codeSent                 bool
	invalidCodes             int
	savedCredentialsRevision int64
	webRepairChallengeID     string
	webRepairTermsPending    bool
}

type MemberAddOptions struct {
	UseSavedCredentials bool
	UseLocalDeviceCode  bool
	AutoJoinStorage     bool
}

type memberGSA interface {
	Login(context.Context, string, []byte) (*applenative.GSALogin, error)
	SendCode(context.Context, *applenative.GSALogin, string, int) error
	VerifyCode(context.Context, *applenative.GSALogin, string, int, string) error
	FetchPET(context.Context, *applenative.GSALogin) (string, error)
	Close()
}

func (ch *memberAddChallenge) passwordBinding() string {
	return fmt.Sprintf("member_add/%d/%d/%d/%s", ch.organizer.ID, ch.target.ID, ch.adminID, ch.id)
}

func (ch *memberAddChallenge) dispose() {
	ch.passwordBox = ""
	if ch.stopExpiry != nil {
		ch.stopExpiry()
		ch.cancel()
	}
	if ch.state != nil {
		ch.state.Clear()
	}
	if ch.client != nil {
		ch.client.Close()
	}
	*ch = memberAddChallenge{}
}

func (s *Service) parkMemberAdd(ch *memberAddChallenge) error {
	organizerID, challengeID := ch.organizer.ID, ch.id
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if s.closed {
		return ErrAccountUnavailable
	}
	if s.addChallenges[organizerID] == nil && !s.challengeCapacityLocked() {
		return ErrNativeAuthBusy
	}
	ch.lifetime, ch.cancel = context.WithTimeout(context.Background(), ch.expiresAt.Sub(s.now()))
	ch.users++
	s.addChallenges[organizerID] = ch
	ch.stopExpiry = context.AfterFunc(ch.lifetime, func() { s.removeMemberAdd(organizerID, challengeID) })
	return nil
}

func (s *Service) borrowMemberAdd(organizerID, adminID int64, id string) (*memberAddChallenge, error) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	ch := s.addChallenges[organizerID]
	if ch == nil || ch.id != id || adminID > 0 && ch.adminID != adminID || ch.retired {
		return nil, ErrChallengeExpired
	}
	ch.users++
	return ch, nil
}

func (s *Service) releaseMemberAdd(ch *memberAddChallenge) {
	s.challengeMu.Lock()
	ch.users--
	dispose := ch.retired && ch.users == 0
	s.challengeMu.Unlock()
	if dispose {
		ch.dispose()
	}
}

func (s *Service) removeMemberAdd(organizerID int64, id string) {
	s.challengeMu.Lock()
	ch := s.addChallenges[organizerID]
	if ch == nil || id != "" && ch.id != id {
		s.challengeMu.Unlock()
		return
	}
	delete(s.addChallenges, organizerID)
	ch.retired = true
	ch.cancel()
	dispose := ch.users == 0
	s.challengeMu.Unlock()
	if dispose {
		ch.dispose()
	}
}

func (s *Service) cancelMemberAdds(accountID int64) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	for _, ch := range s.addChallenges {
		if ch.organizer.ID == accountID || ch.target.ID == accountID {
			ch.cancel()
		}
	}
}

func (s *Service) memberAddTarget(organizerID, adminID int64, id string) int64 {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	ch := s.addChallenges[organizerID]
	if ch == nil || ch.id != id || ch.adminID != adminID {
		return 0
	}
	return ch.target.ID
}

// MemberAddTarget returns the target of a live challenge owned by this admin.
func (s *Service) MemberAddTarget(organizerID, adminID int64, challengeID string) int64 {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	ch := s.addChallenges[organizerID]
	if adminID < 1 || ch == nil || ch.id != challengeID || ch.adminID != adminID ||
		ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
		return 0
	}
	return ch.target.ID
}

// MemberAddOrganizer returns the organizer of a live challenge owned by this admin.
func (s *Service) MemberAddOrganizer(targetID, adminID int64, challengeID string) int64 {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if adminID < 1 {
		return 0
	}
	for _, ch := range s.addChallenges {
		if ch.id == challengeID && ch.target.ID == targetID && ch.adminID == adminID &&
			ch.lifetime.Err() == nil && s.now().Before(ch.expiresAt) {
			return ch.organizer.ID
		}
	}
	return 0
}

func (s *Service) StartFamilyMemberAddWithOptions(ctx context.Context, organizerID, targetID, adminID int64, password []byte, options MemberAddOptions) (MemberAddResult, error) {
	defer clear(password)
	var result MemberAddResult
	if organizerID == targetID || targetID < 1 || adminID < 1 {
		return result, ErrFamilyTargetInvalid
	}
	if err := s.checkFamilyAddObserveGuard(ctx, organizerID, targetID); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := s.verifyFamilyAccountsRegionCompatible(ctx, organizerID, targetID); err != nil {
		return result, err
	}
	if err := s.checkAccountEgressAvailable(ctx, organizerID); err != nil {
		return result, err
	}
	if (options.UseLocalDeviceCode || s.localCodeEligible(ctx, targetID)) && s.runtimeManaged() {
		_ = s.PrepareRuntimeAccount(ctx, targetID)
	}
	err := s.withFamilyOperationContext(ctx, organizerID, targetID, func(ctx context.Context) error {
		return s.WithCodePermit(ctx, targetID, func(ctx context.Context) error {
			challengeID := uuid.NewString()
			if options.UseLocalDeviceCode || s.localCodeEligible(ctx, targetID) {
				endWindow := s.BeginLocalSignInWindow(targetID, challengeID)
				defer endWindow()
			}
			var err error
			result, err = s.startFamilyMemberAdd(ctx, organizerID, targetID, adminID, password, options, challengeID)
			if err != nil || result.Status != "two_factor_required" || !(options.UseLocalDeviceCode || result.LocalCodeEligible) || result.Method == applenative.MethodSMS {
				return err
			}
			row, _, err := s.registeredChallenge(ctx, result.ChallengeID, adminID)
			if err != nil {
				if _, supported := s.repo.(challengeRepository); !supported {
					return nil
				}
				return err
			}
			localCtx, cancel := context.WithTimeout(ctx, min(35*time.Second, row.ExpiresAt.Sub(s.now())))
			defer cancel()
			code, codeErr := s.WaitLocalCode(localCtx, targetID, row.ChallengeID, row.SessionRevision, row.OwnerEpoch)
			if codeErr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if validErr := s.validateMemberAddChallenge(ctx, targetID, adminID, row.ChallengeID); validErr != nil {
					return validErr
				}
				return nil
			}
			defer func() { code = "" }()
			continued, err := s.VerifyFamilyMemberAdd(ctx, organizerID, adminID, row.ChallengeID, code)
			if errors.Is(err, applenative.ErrVerificationCode) && s.validateMemberAddChallenge(ctx, targetID, adminID, row.ChallengeID) == nil {
				return nil
			}
			result = continued
			if err == nil && result.Status != "two_factor_required" {
				result.AutoVerified, result.VerificationOwner = true, "local_virtual_device"
			}
			return err
		})
	})
	return result, err
}

func (s *Service) startFamilyMemberAdd(ctx context.Context, organizerID, targetID, adminID int64, password []byte, options MemberAddOptions, challengeID string) (MemberAddResult, error) {
	var result MemberAddResult
	ctx = withEgressObservation(ctx)
	if organizerID == targetID || targetID < 1 || adminID < 1 {
		return result, ErrFamilyTargetInvalid
	}
	if len(password) > 1024 || len(password) == 0 && !options.UseSavedCredentials {
		return result, ErrStoreCredentialsRequired
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	err := s.withFamilyOperation(ctx, organizerID, targetID, func() (operationErr error) {
		defer clear(password)
		target, err := s.repo.GetAccount(ctx, targetID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(target, target) {
			return ErrFamilyTargetInvalid
		}
		var savedRevision int64
		if options.UseSavedCredentials && len(password) == 0 {
			repo, ok := s.repo.(storeCredentialsRepository)
			if !ok {
				return ErrStoreCredentialsRequired
			}
			config, err := repo.GetAccountAutoLoginConfig(ctx, targetID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return ErrStoreCredentialsRequired
				}
				return err
			}
			if !config.Enabled || config.Revision < 1 {
				return ErrStoreCredentialsRequired
			}
			credentials, err := s.cipher.DecryptAccountAutoLoginV2(target.ID, accountAppleLoginID(target), config.CredentialsCiphertext)
			if err != nil || credentials.Password == "" {
				return ErrStoreCredentialsRequired
			}
			password = []byte(credentials.Password)
			credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
			defer clear(password)
			savedRevision = config.Revision
		}
		if len(password) == 0 || len(password) > 1024 {
			return ErrStoreCredentialsRequired
		}
		target, err = s.eligibleFamilyTarget(ctx, targetID)
		if err != nil {
			return err
		}
		if err := s.verifyFamilyAccountsRegionCompatible(ctx, organizerID, targetID); err != nil {
			return err
		}
		ctx, finish, err := s.guardAccountEgress(ctx, organizerID)
		if err != nil {
			return err
		}
		defer func() { finish(operationErr) }()
		var organizer *familyConnection
		var targetSession domain.NativeSession
		var precheckErr error
		recErr := s.WithNativeSessionRecovery(ctx, organizerID, func() error {
			conn, err := s.openFamily(ctx, organizerID)
			if err != nil {
				return err
			}
			ts, err := s.repo.GetNativeSession(ctx, targetID)
			if err != nil {
				conn.close()
				precheckErr = err
				return nil
			}
			targetDSID, targetCandidates := s.targetFamilyIdentity(ctx, target, &ts)
			if err := s.checkDirectAddCached(ctx, conn, target, ts, targetDSID, targetCandidates); err != nil {
				mapped := s.familyConnectionError(ctx, conn, err)
				conn.close()
				if errors.Is(mapped, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(mapped) {
					return mapped
				}
				precheckErr = mapped
				return nil
			}
			organizer = conn
			targetSession = ts
			precheckErr = nil
			return nil
		})
		if recErr != nil {
			return recErr
		}
		if precheckErr != nil {
			return precheckErr
		}
		defer organizer.close()
		s.removeMemberAdd(organizerID, "")
		headers := func(callCtx context.Context) (map[string]string, error) {
			pushToken, err := s.apsPushToken(callCtx, organizer.account.ID, organizer.device.APSTokenB64)
			if err != nil {
				return nil, err
			}
			defer clear(pushToken)
			regionCtx := context.WithValue(callCtx, nativeRegionContextKey{}, "global")
			rawHeaders, err := s.resolveAnisetteHeaders(regionCtx, organizer.account.ID, organizer.device, pushToken, organizer.transport)
			if err != nil {
				return nil, err
			}
			out := s.accountDeviceHeaders(regionCtx, target.ID, organizer.device, rawHeaders)
			targetCC := s.resolveAccountCountryCode(callCtx, target.ID, "")
			for key := range out {
				if strings.EqualFold(key, "X-Apple-Requested-Partition") ||
					strings.EqualFold(key, "X-Apple-I-Country") ||
					strings.EqualFold(key, "X-MMe-Country") ||
					strings.EqualFold(key, "Accept-Language") ||
					strings.EqualFold(key, "X-Apple-I-Locale") ||
					strings.EqualFold(key, "X-Apple-Locale") ||
					strings.EqualFold(key, "X-Apple-I-TimeZone") ||
					strings.EqualFold(key, "X-Mme-Timezone") {
					delete(out, key)
				}
			}
			if targetCC != "" && targetCC != "CN" {
				_, lang, locale, tz, _ := applenative.CountryLocaleDefaults(targetCC)
				out["X-Apple-I-Country"] = targetCC
				out["X-MMe-Country"] = targetCC
				out["X-Apple-Requested-Partition"] = "0"
				out["Accept-Language"] = lang
				out["X-Apple-I-Locale"] = locale
				out["X-Apple-I-TimeZone"] = tz
			}
			return out, nil
		}
		ch := &memberAddChallenge{
			id: challengeID, adminID: adminID, organizer: organizer.account, target: target, autoJoin: options.AutoJoinStorage,
			client:                   s.newMemberGSA(organizer.transport, headers, organizer.creds.APSToken),
			savedCredentialsRevision: savedRevision,
			targetSession:            targetSession,
		}
		ch.organizerSession = organizer.session
		retained := false
		defer func() {
			if !retained {
				ch.dispose()
			}
		}()
		s.restoreMemberGSACookies(target, ch.targetSession, ch.client)
		ch.organizerDevice, err = s.captureAuthDevice(ctx, organizerID)
		if err != nil {
			return err
		}
		ch.targetDevice, err = s.captureAuthDevice(ctx, targetID)
		if err != nil {
			return err
		}
		if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
			return err
		}
		ch.state, err = ch.client.Login(ctx, accountAppleLoginID(target), password)
		if err == nil && ch.state != nil && ch.state.Continuation != "" && ch.state.NeedsPasswordFallback() && s.cipher != nil {
			ch.passwordBox, err = s.cipher.EncryptNativeChallengePassword(ch.passwordBinding(), password)
		}
		clear(password)
		if checkErr := s.checkMemberAddAccounts(ctx, ch); checkErr != nil {
			return checkErr
		}
		if err != nil {
			logGSAAuthFailure(ctx, "family_member_login", targetID, err)
			return err
		}
		ch.verification.localCodeEligible = s.localCodeEligible(ctx, targetID)
		// 当子号具备本地虚拟 Mac ADI 离线产 6 位码资格（或显式指定本地受信任设备取码）且触发
		// trustedDeviceSecondaryAuth 时，禁止先调用 DiscoverPhones（GET /auth）把 webAuthReady 置 true
		// 从而跳过原生受信任设备挑战；必须直接走原生 SendCode(trusted_device) -> 离线产码 -> VerifyCode(/validate)。
		nativeTrustedDeviceFlow := ch.state.Continuation == "trustedDeviceSecondaryAuth" &&
			(options.UseLocalDeviceCode || ch.verification.localCodeEligible)
		if ch.state.Continuation != "" && !nativeTrustedDeviceFlow {
			if discoverer, ok := ch.client.(interface {
				DiscoverPhones(context.Context, *applenative.GSALogin) (applenative.PhoneDiscovery, error)
			}); ok {
				discovery, err := discoverer.DiscoverPhones(ctx, ch.state)
				if err != nil && (!errors.Is(err, applenative.ErrUpstreamService) || ch.state.Continuation != "trustedDeviceSecondaryAuth" || discovery.AutoSent) {
					logGSAAuthFailure(ctx, "family_member_phone_discovery", targetID, err)
					return err
				}
				if err != nil {
					ch.verification.phoneDiscoveryDegraded = true
					logGSAAuthFailure(ctx, "family_member_phone_discovery", targetID, err)
				}
				ch.verification.phones, ch.verification.trustedDeviceCount = discovery.Phones, discovery.TrustedDeviceCount
				ch.verification.noTrustedDevices, ch.verification.trustedDeviceNames = discovery.NoTrustedDevices, discovery.TrustedDeviceNames
				ch.verification.localCodeEligible = ch.verification.localCodeEligible && !discovery.NoTrustedDevices && ch.state.Continuation == "trustedDeviceSecondaryAuth"
				if discovery.AutoSent {
					ch.method, ch.phoneID, ch.codeSent = applenative.MethodSMS, discovery.DefaultID, true
					ch.verification.requestAfter = s.now().Add(codeCooldown)
				}
				if discovery.NoTrustedDevices {
					ch.method = applenative.MethodSMS
					if len(discovery.Phones) == 1 {
						ch.phoneID = discovery.Phones[0].ID
					}
				}
			}
		}
		switch ch.state.Continuation {
		case "":
			result, err = s.finishMemberAdd(ctx, organizer, ch)
			return err
		case "trustedDeviceSecondaryAuth":
			if ch.method == "" || nativeTrustedDeviceFlow || ch.verification.localCodeEligible && !ch.verification.noTrustedDevices {
				ch.method = applenative.MethodTrustedDevice
				ch.phoneID = 0
			}
		case "secondaryAuth":
			discoverer, ok := ch.client.(interface {
				DiscoverPhones(context.Context, *applenative.GSALogin) (applenative.PhoneDiscovery, error)
			})
			if !ok {
				return ErrVerificationMethod
			}
			_ = discoverer
			ch.method = applenative.MethodSMS
			if len(ch.verification.phones) == 1 {
				ch.phoneID = ch.verification.phones[0].ID
			}
		default:
			return ErrVerificationMethod
		}
		if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
			return err
		}
		if !ch.codeSent && !(ch.method == applenative.MethodSMS && ch.phoneID == 0) {
			if err := ch.client.SendCode(ctx, ch.state, ch.method, ch.phoneID); err != nil {
				logGSAAuthFailure(ctx, "family_member_code_request", targetID, err)
				return err
			}
			ch.codeSent = true
			ch.verification.requestAfter = s.now().Add(codeCooldown)
		}
		ch.expiresAt = s.now().Add(challengeTTL)
		result = ch.result()
		if _, ok := s.repo.(challengeRepository); ok {
			if _, err := s.RegisterSystemChallenge(ctx, ch.id, targetID, adminID, "family_member_add", ch.method, ch.expiresAt); err != nil {
				return err
			}
			if err := s.UpdateChallengeVerification(ctx, ch.id, adminID, result.NativeAuthResult); err != nil {
				return err
			}
		}
		if err := s.withFamilySourceLocks(ctx, organizerID, targetID, func() error {
			if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
				return err
			}
			return s.parkMemberAdd(ch)
		}); err != nil {
			_ = s.ResolveSystemChallenge(ctx, targetID, ch.id, "failed")
			return err
		}
		retained = true
		defer s.releaseMemberAdd(ch)
		return nil
	})
	return result, err
}

func (s *Service) newMemberGSA(transport *http.Transport, headers func(context.Context) (map[string]string, error), token []byte) memberGSA {
	client := applenative.NewGSAClient(observeEgressTransport(s.familyHTTPTransport(transport), true), s.cfg.NativeTimeout, headers)
	client.SetPushToken(token)
	return client
}

func (s *Service) checkMemberAddAccounts(ctx context.Context, ch *memberAddChallenge) error {
	if err := s.checkAuthDevice(ctx, ch.organizer, ch.organizerDevice); err != nil {
		return err
	}
	if err := s.checkAuthDevice(ctx, ch.target, ch.targetDevice); err != nil {
		return err
	}
	if err := s.checkFamilyAccount(ctx, ch.organizer); err != nil {
		return err
	}
	if err := s.checkStoreCredentials(ctx, &storeChallenge{account: ch.target, savedCredentialsRevision: ch.savedCredentialsRevision}); err != nil {
		return err
	}
	if err := s.checkFamilyAccount(ctx, ch.target); err != nil {
		return err
	}
	for _, pair := range []struct {
		account domain.Account
		source  domain.NativeSession
	}{
		{account: ch.organizer, source: ch.organizerSession},
		{account: ch.target, source: ch.targetSession},
	} {
		if pair.source.AccountID <= 0 {
			continue
		}
		current, err := s.repo.GetNativeSession(ctx, pair.source.AccountID)
		if err != nil {
			return err
		}
		if current.Status != "authenticated" {
			return store.ErrNativeAccountChanged
		}
		if current.SessionCiphertext != pair.source.SessionCiphertext {
			if s.cipher == nil {
				return store.ErrNativeAccountChanged
			}
			loginID := accountAppleLoginID(pair.account)
			origSecrets, origErr := s.cipher.DecryptNativeSession(pair.source.AccountID, pair.source.SessionCiphertext, loginID)
			currSecrets, currErr := s.cipher.DecryptNativeSession(pair.source.AccountID, current.SessionCiphertext, loginID)
			sameIdentity := origErr == nil && currErr == nil &&
				strings.TrimSpace(origSecrets.DSID) != "" &&
				origSecrets.DSID == currSecrets.DSID &&
				origSecrets.ADSID == currSecrets.ADSID &&
				strings.EqualFold(strings.TrimSpace(origSecrets.AppleID), strings.TrimSpace(currSecrets.AppleID))
			if origSecrets.GSAAppSession != nil {
				origSecrets.GSAAppSession.Clear()
			}
			clear(origSecrets.GSTokens)
			if currSecrets.GSAAppSession != nil {
				currSecrets.GSAAppSession.Clear()
			}
			clear(currSecrets.GSTokens)
			if !sameIdentity {
				return store.ErrNativeAccountChanged
			}
		}
	}
	return nil
}

func (s *Service) memberAddOrganizer(targetID, adminID int64, id string) int64 {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	for _, ch := range s.addChallenges {
		if ch.id == id && ch.target.ID == targetID && (adminID == 0 || ch.adminID == adminID) {
			return ch.organizer.ID
		}
	}
	return 0
}

func (s *Service) validateMemberAddChallenge(ctx context.Context, targetID, adminID int64, id string) error {
	if err := s.enterLifecycle(ctx); err != nil {
		return err
	}
	defer s.lifecycle.RUnlock()
	if err := s.validatePublishedChallenge(ctx, id, adminID); err != nil {
		return err
	}
	organizerID := s.memberAddOrganizer(targetID, adminID, id)
	if organizerID == 0 {
		return ErrChallengeExpired
	}
	ch, err := s.borrowMemberAdd(organizerID, adminID, id)
	if err != nil {
		return err
	}
	defer s.releaseMemberAdd(ch)
	return s.withFamilySourceLocks(ctx, organizerID, targetID, func() error {
		if ch.target.ID != targetID || ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
			return ErrChallengeExpired
		}
		return s.checkMemberAddAccounts(ctx, ch)
	})
}

func (s *Service) VerifyFamilyMemberAdd(ctx context.Context, organizerID, adminID int64, id, code string) (MemberAddResult, error) {
	return s.VerifyFamilyMemberAddWithMethod(ctx, organizerID, adminID, id, code, nil, nil)
}

func (s *Service) VerifyFamilyMemberAddWithMethod(ctx context.Context, organizerID, adminID int64, id, code string, method *string, phoneID *int) (MemberAddResult, error) {
	var result MemberAddResult
	targetID := s.memberAddTarget(organizerID, adminID, id)
	if targetID == 0 {
		return result, ErrChallengeExpired
	}
	if err := s.checkFamilyAddObserveGuard(ctx, organizerID, targetID); err != nil {
		return result, err
	}
	err := s.withFamilyOperationContext(ctx, organizerID, targetID, func(ctx context.Context) error {
		return s.WithCodePermit(ctx, targetID, func(ctx context.Context) error {
			var err error
			result, err = s.verifyFamilyMemberAddSelected(ctx, organizerID, adminID, id, code, method, phoneID)
			if err == nil && !(result.Status == "two_factor_required" && result.ChallengeID != "") {
				err = s.consumePublishedChallenge(ctx, targetID, id)
			} else if err != nil && s.memberAddOrganizer(targetID, adminID, id) == 0 {
				_ = s.ResolveSystemChallenge(context.WithoutCancel(ctx), targetID, id, "failed")
			}
			return err
		})
	})
	return result, err
}

func (s *Service) verifyFamilyMemberAddSelected(ctx context.Context, organizerID, adminID int64, id, code string, methodOverride *string, phoneOverride *int) (MemberAddResult, error) {
	var result MemberAddResult
	if !validChallengeCode(code) {
		return result, applenative.ErrVerificationCode
	}
	ctx = withEgressObservation(ctx)
	targetID := s.memberAddTarget(organizerID, adminID, id)
	if targetID == 0 {
		return result, ErrChallengeExpired
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	err := s.withFamilyOperation(ctx, organizerID, targetID, func() (operationErr error) {
		ch, err := s.borrowMemberAdd(organizerID, adminID, id)
		if err != nil {
			return err
		}
		defer s.releaseMemberAdd(ch)
		if ch.target.ID != targetID {
			return ErrChallengeExpired
		}
		method, phoneID := ch.method, ch.phoneID
		if methodOverride != nil {
			method = *methodOverride
		}
		if phoneOverride != nil {
			phoneID = *phoneOverride
		}
		if methodOverride != nil && method != ch.method && phoneOverride == nil {
			phoneID = 0
		}
		if ch.webRepairChallengeID == "" && !ch.webRepairTermsPending {
			ch.verification.continuation = ch.state.Continuation
		}
		if err := ch.verification.validateMethod(method, phoneID); err != nil {
			return err
		}
		if !ch.webRepairTermsPending && method == applenative.MethodSMS && (method != ch.method || phoneID != ch.phoneID) {
			return ErrPhoneSelection
		}
		if err := s.validatePublishedChallenge(ctx, id, adminID); err != nil {
			return err
		}
		if ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
			s.removeMemberAdd(organizerID, id)
			return ErrChallengeExpired
		}
		if now := s.now(); now.Before(ch.verifyAfter) {
			return &applenative.RetryError{Kind: applenative.ErrRateLimited, After: ch.verifyAfter.Sub(now)}
		}
		if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
			s.removeMemberAdd(organizerID, id)
			return errors.Join(ErrChallengeExpired, err)
		}
		ctx, finish, err := s.guardEgress(ctx, ch.organizer)
		if err != nil {
			return err
		}
		defer func() { finish(operationErr) }()
		verifyCtx, stop := context.WithCancel(ctx)
		defer stop()
		stopExpiry := context.AfterFunc(ch.lifetime, stop)
		defer stopExpiry()
		if err := s.EnsureNativeSession(verifyCtx, organizerID); err != nil {
			return err
		}
		organizer, err := s.openFamily(verifyCtx, organizerID)
		if err != nil {
			return err
		}
		defer organizer.close()
		if organizer.session.Status == "authenticated" &&
			sameNativeAccount(ch.organizer, organizer.account) &&
			organizer.session.SessionCiphertext != ch.organizerSession.SessionCiphertext {
			ch.organizerSession = organizer.session
		}
		if err := s.RecordSubmittedCode(verifyCtx, targetID, code); err != nil {
			return err
		}
		if ch.webRepairChallengeID != "" || ch.webRepairTermsPending {
			repairBridge := s.accountRepairBridge()
			if repairBridge == nil {
				return ErrICloudMailBridgeRequired
			}
			var (
				res       hmesync.ICloudMailBridgeResult
				bridgeErr error
			)
			if ch.webRepairTermsPending {
				res, bridgeErr = repairBridge.BridgeVerifyAccountRepair(verifyCtx, adminID, targetID, "", "complete_terms", "", "", 0, "")
			} else {
				res, bridgeErr = repairBridge.BridgeVerifyAccountRepair(verifyCtx, adminID, targetID, ch.webRepairChallengeID, "", code, nativeMethodToWeb(method), int64(phoneID), "")
			}
			if bridgeErr != nil {
				if ch.lifetime.Err() != nil {
					s.removeMemberAdd(organizerID, id)
					return ErrChallengeExpired
				}
				if res.Status == "web_authenticated_terms_pending" {
					ch.webRepairChallengeID = ""
					ch.webRepairTermsPending = true
				}
				mapped := mapWebRepairBridgeError(bridgeErr)
				logGSAAuthFailure(verifyCtx, "family_member_web_repair_verify", targetID, mapped)
				if !ch.webRepairTermsPending && errors.Is(mapped, applenative.ErrVerificationCode) {
					ch.invalidCodes++
					if ch.invalidCodes >= maxInvalidCodes {
						s.removeMemberAdd(organizerID, id)
					}
				}
				return mapped
			}
			if res.Status == "two_factor_required" && res.ChallengeID != "" {
				resetLists := ch.webRepairChallengeID != res.ChallengeID
				ch.webRepairChallengeID = res.ChallengeID
				ch.webRepairTermsPending = false
				s.applyWebVerificationToChallenge(&ch.verification, res.Verification, resetLists)
				ch.method = ch.verification.method
				ch.phoneID = ch.verification.phoneID
				ch.codeSent = true
				result = ch.result()
				if _, ok := s.repo.(challengeRepository); ok {
					if err := s.UpdateChallengeVerification(verifyCtx, id, adminID, result.NativeAuthResult); err != nil {
						return err
					}
				}
				return nil
			}
			ch.webRepairChallengeID = ""
			ch.webRepairTermsPending = false
		} else {
			if err := ch.client.VerifyCode(verifyCtx, ch.state, method, phoneID, code); err != nil {
				if ch.lifetime.Err() != nil {
					s.removeMemberAdd(organizerID, id)
					return ErrChallengeExpired
				}
				logGSAAuthFailure(verifyCtx, "family_member_code_verify", targetID, err)
				switch {
				case errors.Is(err, applenative.ErrVerificationCode):
					ch.invalidCodes++
					if ch.invalidCodes >= maxInvalidCodes {
						s.removeMemberAdd(organizerID, id)
					}
				case errors.Is(err, applenative.ErrNativeSessionExpired):
					s.removeMemberAdd(organizerID, id)
				case errors.Is(err, applenative.ErrRateLimited), errors.Is(err, applenative.ErrCodeCooldown):
					delay := codeCooldown
					var retry *applenative.RetryError
					if errors.As(err, &retry) {
						delay = max(delay, retry.After)
					}
					ch.verifyAfter = s.now().Add(delay)
				}
				return err
			}
		}
		result, err = s.finishMemberAdd(verifyCtx, organizer, ch)
		if err != nil {
			if ch.lifetime.Err() == nil {
				logGSAAuthFailure(verifyCtx, "family_member_login_finish", targetID, err)
			}
			if !ch.webRepairTermsPending && ch.webRepairChallengeID == "" {
				s.removeMemberAdd(organizerID, id)
			}
			return err
		}
		if result.Status == "two_factor_required" && result.ChallengeID != "" {
			return nil
		}
		s.removeMemberAdd(organizerID, id)
		return nil
	})
	return result, err
}

func (s *Service) finishMemberAdd(ctx context.Context, organizer *familyConnection, ch *memberAddChallenge) (MemberAddResult, error) {
	keepChallengePassword := false
	defer func() {
		if !keepChallengePassword {
			ch.passwordBox = ""
		}
	}()
	pet, err := ch.client.FetchPET(ctx, ch.state)
	if errors.Is(err, applenative.ErrAppTokenMissing) && ch.passwordBox != "" && s.cipher != nil {
		box := ch.passwordBox
		if !ch.verification.webSessionTrusted && ch.state != nil && ch.state.HasWebVerificationSession() {
			ch.verification.webSessionTrusted = true
			if truster, ok := ch.client.(interface {
				TrustWebAuthSession(context.Context, *applenative.GSALogin) error
			}); ok {
				if trustErr := truster.TrustWebAuthSession(ctx, ch.state); trustErr != nil {
					if ctx.Err() != nil {
						return MemberAddResult{}, ctx.Err()
					}
					logGSAAuthFailure(ctx, "family_member_2sv_trust", ch.target.ID, trustErr)
					if errors.Is(trustErr, applenative.ErrRateLimited) || errors.Is(trustErr, applenative.ErrAccountLocked) || errors.Is(trustErr, applenative.ErrSignInRestricted) {
						return MemberAddResult{}, trustErr
					}
				}
			}
		}
		password, decryptErr := s.cipher.DecryptNativeChallengePassword(ch.passwordBinding(), box)
		if decryptErr != nil {
			return MemberAddResult{}, decryptErr
		}
		defer clear(password)
		var fresh *applenative.GSALogin
		var loginErr error
		loginAfter2FA := func() (*applenative.GSALogin, error) {
			if after2FAWithState, ok := ch.client.(interface {
				LoginAfter2FAWithState(context.Context, *applenative.GSALogin, string, []byte) (*applenative.GSALogin, error)
			}); ok {
				return after2FAWithState.LoginAfter2FAWithState(ctx, ch.state, accountAppleLoginID(ch.target), password)
			}
			if after2FA, ok := ch.client.(interface {
				LoginAfter2FA(context.Context, string, []byte) (*applenative.GSALogin, error)
			}); ok {
				return after2FA.LoginAfter2FA(ctx, accountAppleLoginID(ch.target), password)
			}
			return ch.client.Login(ctx, accountAppleLoginID(ch.target), password)
		}
		fresh, loginErr = loginAfter2FA()
		if errors.Is(loginErr, applenative.ErrAccountRepairRequired) {
			if repairBridge := s.accountRepairBridge(); repairBridge != nil {
				res, bErr := repairBridge.BridgeStartAccountRepair(ctx, ch.adminID, ch.target.ID, string(password), false, ch.verification.localCodeEligible, s.resolveAccountNativeRegion(ctx, ch.target.ID), "")
				if bErr != nil {
					slog.WarnContext(ctx, "family_member_web_repair_start_failed",
						"account_id", ch.target.ID,
						"organizer_id", ch.organizer.ID,
						"terms_pending", res.Status == "web_authenticated_terms_pending",
						"error", bErr.Error())
					if res.Status == "web_authenticated_terms_pending" {
						keepChallengePassword = true
						ch.passwordBox = box
						ch.webRepairChallengeID = ""
						ch.webRepairTermsPending = true
					}
					return MemberAddResult{}, mapWebRepairBridgeError(bErr)
				}
				if res.Status == "two_factor_required" && res.ChallengeID != "" {
					keepChallengePassword = true
					ch.passwordBox = box
					ch.webRepairChallengeID = res.ChallengeID
					ch.webRepairTermsPending = false
					s.applyWebVerificationToChallenge(&ch.verification, res.Verification, true)
					ch.method = ch.verification.method
					ch.phoneID = ch.verification.phoneID
					ch.codeSent = true
					if _, ok := s.repo.(challengeRepository); ok {
						_ = s.UpdateChallengeVerification(ctx, ch.id, ch.adminID, ch.result().NativeAuthResult)
					}
					return ch.result(), nil
				}
				fresh, loginErr = loginAfter2FA()
			}
		}
		clear(password)
		if loginErr != nil {
			return MemberAddResult{}, loginErr
		}
		if fresh == nil || fresh.Continuation != "" || (ch.state != nil && ch.state.ADSID != "" && fresh.ADSID != ch.state.ADSID) {
			summary := "continuation_still_required"
			au := ""
			if fresh != nil {
				au = fresh.Continuation
				if ch.state != nil && ch.state.ADSID != "" && fresh.ADSID != ch.state.ADSID {
					summary = "adsid_mismatch"
				}
				fresh.Clear()
			}
			return MemberAddResult{}, &applenative.GSAAuthError{
				Stage:          "gsa_relogin_after_2fa",
				Endpoint:       "/grandslam/GsService2",
				AppleErrorCode: au,
				Summary:        summary,
				Err:            applenative.ErrAppTokenMissing,
			}
		}
		if ch.state != nil {
			for service, token := range ch.state.Tokens {
				if fresh.Tokens[service] == "" {
					fresh.Tokens[service] = token
				}
			}
			ch.state.Clear()
		}
		ch.state = fresh
		pet, err = ch.client.FetchPET(ctx, ch.state)
	}
	if ch.lifetime != nil && (ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt)) {
		return MemberAddResult{}, ErrChallengeExpired
	}
	if err != nil {
		return MemberAddResult{}, err
	}
	ch.state.Clear()
	if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
		return MemberAddResult{}, err
	}
	s.persistMemberGSACookies(ctx, ch)
	organizer.peerAccountID = ch.target.ID
	organizer.client.BeforeWrite = func(ctx context.Context) error {
		if ch.lifetime != nil && ch.lifetime.Err() != nil {
			return ErrChallengeExpired
		}
		return s.checkMemberAddAccounts(ctx, ch)
	}
	targetDSID, targetCandidates := s.targetFamilyIdentity(ctx, ch.target, &ch.targetSession)
	cachedPrecheck := s.takeDirectAddPrecheck(organizer, ch.target, ch.targetSession)
	s.invalidateDirectAddCache(organizer.account.ID)
	s.refreshFamilyConnectionHeaders(ctx, organizer)
	family, err := s.runFamilyChangeTracked(ctx, organizer, nil, "add_member", true, func(client *applenative.FamilyClient, ctx context.Context, creds applenative.FamilyCredentials) (domain.FamilySnapshot, error) {
		if cachedPrecheck != nil {
			return client.AddFamilyMemberWithPrecheck(ctx, creds, cachedPrecheck, pet)
		}
		return client.AddFamilyMemberWithIdentity(ctx, creds, targetDSID, targetCandidates, accountAppleLoginID(ch.target), pet)
	})
	pet = ""
	var (
		preloadedTarget       *familyConnection
		preloadedTargetStatus *FamilyStatus
	)
	if err != nil {
		if !errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) {
			return MemberAddResult{}, err
		}
		confirmedFamily, targetConn, targetStatus, confirmed := s.confirmUnconfirmedMemberAdd(ctx, organizer, ch, targetCandidates)
		if !confirmed {
			if targetConn != nil {
				targetConn.close()
			}
			return MemberAddResult{}, err
		}
		family = confirmedFamily
		preloadedTarget = targetConn
		preloadedTargetStatus = targetStatus
	}
	defer func() {
		if preloadedTarget != nil {
			preloadedTarget.close()
		}
	}()
	result := ch.result()
	result.Status, result.ChallengeID, result.ExpiresAt = "added", "", nil
	result.OrganizerFamily = &family
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		s.clearFamilyAvailability(cleanup, ch.target.ID)
	}()
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer stop()
	if err := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, ch.target.ID); err != nil {
		return result, err
	}
	organizerShared := family.Snapshot != nil && (family.Snapshot.StorageSharedService || (family.Snapshot.StorageEnabled && family.Snapshot.StorageBytes >= int64(applenative.Bytes50GB)))
	var current FamilyStatus
	if preloadedTarget != nil && preloadedTargetStatus != nil {
		current = *preloadedTargetStatus
		err = nil
		if ch.autoJoin {
			current, err = s.autoJoinTargetStorage(finish, preloadedTarget, current, organizerShared, defaultStoragePropagationDelays, defaultStoragePrecondRetryDelay)
			if errors.Is(err, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(err) {
				err = s.WithNativeSessionRecovery(finish, ch.target.ID, func() error {
					conn, openErr := s.openFamily(finish, ch.target.ID)
					if openErr != nil {
						return openErr
					}
					defer conn.close()
					refreshed, rErr := s.refreshConnectedFamily(finish, conn)
					if rErr != nil {
						return rErr
					}
					joined, jErr := s.autoJoinTargetStorage(finish, conn, refreshed, organizerShared, defaultStoragePropagationDelays, defaultStoragePrecondRetryDelay)
					current = joined
					return jErr
				})
			}
		}
	} else {
		err = s.WithNativeSessionRecovery(finish, ch.target.ID, func() error {
			conn, openErr := s.openFamily(finish, ch.target.ID)
			if openErr != nil {
				return openErr
			}
			defer conn.close()
			refreshed, rErr := s.refreshConnectedFamily(finish, conn)
			if rErr != nil {
				return rErr
			}
			current = refreshed
			if !ch.autoJoin {
				return nil
			}
			joined, jErr := s.autoJoinTargetStorage(finish, conn, current, organizerShared, defaultStoragePropagationDelays, defaultStoragePrecondRetryDelay)
			current = joined
			return jErr
		})
	}
	if err == nil {
		result.TargetStorageJoined = confirmedTargetStorage(current.Snapshot)
		if result.TargetStorageJoined {
			s.syncStorageSourcePreference(finish, ch.target.ID, store.FamilyStorageSourceShared)
		}
	}
	if ch.autoJoin && !result.TargetStorageJoined {
		var (
			hasSnapshot, member, storageAvailable, storageParticipating, storageEnabled bool
			storageBytes                                                                int64
		)
		if current.Snapshot != nil {
			hasSnapshot = true
			member = current.Snapshot.Member
			storageAvailable = current.Snapshot.StorageAvailable
			storageParticipating = current.Snapshot.StorageParticipating
			storageEnabled = current.Snapshot.StorageEnabled
			storageBytes = max(current.Snapshot.StorageBytes, current.Snapshot.StorageTotalBytes)
		}
		slog.WarnContext(finish, "family_member_add_auto_join_storage_unconfirmed",
			"organizer_id", ch.organizer.ID,
			"target_account_id", ch.target.ID,
			"organizer_shared", organizerShared,
			"has_snapshot", hasSnapshot,
			"member", member,
			"storage_available", storageAvailable,
			"storage_participating", storageParticipating,
			"storage_enabled", storageEnabled,
			"storage_bytes", storageBytes,
			"error", err)
		result.TargetStorageError = "成员已添加，目标账号的共享存储尚未确认"
	}
	return result, nil
}

var defaultStoragePropagationDelays = []time.Duration{
	1000 * time.Millisecond,
	1500 * time.Millisecond,
	2000 * time.Millisecond,
}

const defaultStoragePrecondRetryDelay = 1500 * time.Millisecond

func sleepWithContext(ctx context.Context, delay time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func (s *Service) autoJoinTargetStorage(
	ctx context.Context,
	target *familyConnection,
	current FamilyStatus,
	organizerShared bool,
	propagationDelays []time.Duration,
	precondRetryDelay time.Duration,
) (FamilyStatus, error) {
	needsPropagation := func(st FamilyStatus) bool {
		return st.Snapshot == nil || !st.Snapshot.Member || (!st.Snapshot.StorageAvailable && organizerShared)
	}
	if needsPropagation(current) {
		startedWithoutMember := current.Snapshot == nil || !current.Snapshot.Member
		var lastRefreshErr error
		for attempt, delay := range propagationDelays {
			if !sleepWithContext(ctx, delay) {
				break
			}
			refreshed, rErr := s.refreshConnectedFamily(ctx, target)
			if rErr != nil {
				if errors.Is(rErr, applenative.ErrRateLimited) || errors.Is(rErr, applenative.ErrNativeSessionExpired) {
					return current, rErr
				}
				lastRefreshErr = rErr
				slog.WarnContext(ctx, "family_member_add_storage_refresh_retry_failed",
					"target_account_id", target.account.ID,
					"attempt", attempt+1,
					"error", rErr)
				continue
			}
			lastRefreshErr = nil
			current = refreshed
			if confirmedTargetStorage(current.Snapshot) {
				return current, nil
			}
			if !needsPropagation(current) {
				break
			}
			if startedWithoutMember && current.Snapshot != nil && current.Snapshot.Member {
				break
			}
		}
		if lastRefreshErr != nil && (current.Snapshot == nil || !current.Snapshot.Member) {
			return current, lastRefreshErr
		}
	}
	switch {
	case current.Snapshot == nil || !current.Snapshot.Member:
		return current, applenative.ErrFamilyPrecondition
	case !current.Snapshot.StorageAvailable && !organizerShared:
		return current, applenative.ErrFamilyPrecondition
	case confirmedTargetStorage(current.Snapshot):
		return current, nil
	case !current.Snapshot.StorageParticipating || !current.Snapshot.StorageEnabled || (!current.Snapshot.StorageAvailable && organizerShared):
		joined, err := s.runFamilyChange(ctx, target, (*applenative.FamilyClient).JoinSharedStorage)
		if err == nil {
			current = joined
			return current, nil
		}
		if !errors.Is(err, applenative.ErrFamilyPrecondition) || errors.Is(err, applenative.ErrRateLimited) || ctx.Err() != nil {
			return current, err
		}
		slog.WarnContext(ctx, "family_member_add_join_storage_precondition_retry",
			"target_account_id", target.account.ID,
			"error", err)
		if !sleepWithContext(ctx, precondRetryDelay) {
			return current, err
		}
		refreshed, rErr := s.refreshConnectedFamily(ctx, target)
		if rErr != nil {
			if errors.Is(rErr, applenative.ErrRateLimited) || errors.Is(rErr, applenative.ErrNativeSessionExpired) {
				return current, rErr
			}
			slog.WarnContext(ctx, "family_member_add_join_storage_post_precondition_refresh_failed",
				"target_account_id", target.account.ID,
				"error", rErr)
			return current, err
		}
		current = refreshed
		if confirmedTargetStorage(current.Snapshot) {
			return current, nil
		}
		if current.Snapshot != nil && current.Snapshot.Member &&
			(current.Snapshot.StorageAvailable || organizerShared) &&
			(!current.Snapshot.StorageParticipating || !current.Snapshot.StorageEnabled || !current.Snapshot.StorageAvailable) {
			joined, retryErr := s.runFamilyChange(ctx, target, (*applenative.FamilyClient).JoinSharedStorage)
			if retryErr != nil {
				return current, retryErr
			}
			return joined, nil
		}
		return current, err
	default:
		return current, nil
	}
}

const (
	directAddCheckTTL   = 30 * time.Second
	directAddCheckLimit = 512
)

type directAddCheckKey struct {
	organizerID int64
	targetID    int64
	partition   string
}

func directAddKey(organizer *familyConnection, targetID int64) directAddCheckKey {
	return directAddCheckKey{
		organizerID: organizer.account.ID,
		targetID:    targetID,
		partition:   applenative.ResolveServiceRoute(organizer.creds.AnisetteHeaders).Partition,
	}
}

type directAddCheckEntry struct {
	key          directAddCheckKey
	orgCipher    string
	targetCipher string
	precheck     *applenative.FamilyDirectAddPrecheck
	expiresAt    time.Time
}

type directAddCheckCache struct {
	mu      sync.Mutex
	entries map[directAddCheckKey]*list.Element
	lru     list.List
}

func (c *directAddCheckCache) remove(e *list.Element) {
	delete(c.entries, e.Value.(directAddCheckEntry).key)
	c.lru.Remove(e)
}

func (c *directAddCheckCache) lookup(key directAddCheckKey, orgCipher, targetCipher string, now time.Time, take bool) *applenative.FamilyDirectAddPrecheck {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil {
		return nil
	}
	entry := e.Value.(directAddCheckEntry)
	if !now.Before(entry.expiresAt) || entry.orgCipher != orgCipher || entry.targetCipher != targetCipher {
		c.remove(e)
		return nil
	}
	if take {
		c.remove(e)
	} else {
		c.lru.MoveToFront(e)
	}
	return entry.precheck
}

func (c *directAddCheckCache) put(entry directAddCheckEntry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[directAddCheckKey]*list.Element)
	}
	for key, e := range c.entries {
		if key == entry.key || !now.Before(e.Value.(directAddCheckEntry).expiresAt) {
			c.remove(e)
		}
	}
	if len(c.entries) >= directAddCheckLimit {
		c.remove(c.lru.Back())
	}
	entry.expiresAt = now.Add(directAddCheckTTL)
	c.entries[entry.key] = c.lru.PushFront(entry)
}

func (s *Service) checkDirectAddCached(ctx context.Context, organizer *familyConnection, target domain.Account, targetSession domain.NativeSession, targetDSID string, targetCandidates []string) error {
	key := directAddKey(organizer, target.ID)
	cacheable := s != nil && key.organizerID > 0 && key.targetID > 0
	if cacheable && s.directAddChecks.lookup(key, organizer.session.SessionCiphertext, targetSession.SessionCiphertext, s.now(), false) != nil {
		return nil
	}
	precheck, err := organizer.client.PrepareDirectAddWithIdentity(ctx, organizer.creds, targetDSID, targetCandidates, accountAppleLoginID(target))
	if err == nil && cacheable && precheck != nil {
		s.directAddChecks.put(directAddCheckEntry{
			key:          key,
			orgCipher:    organizer.session.SessionCiphertext,
			targetCipher: targetSession.SessionCiphertext,
			precheck:     precheck,
		}, s.now())
	}
	return err
}

func (s *Service) takeDirectAddPrecheck(organizer *familyConnection, target domain.Account, targetSession domain.NativeSession) *applenative.FamilyDirectAddPrecheck {
	if s == nil || organizer == nil || organizer.account.ID <= 0 || target.ID <= 0 {
		return nil
	}
	return s.directAddChecks.lookup(directAddKey(organizer, target.ID), organizer.session.SessionCiphertext, targetSession.SessionCiphertext, s.now(), true)
}

func (s *Service) invalidateDirectAddCache(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	c := &s.directAddChecks
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, e := range c.entries {
		if key.organizerID == accountID || key.targetID == accountID {
			c.remove(e)
		}
	}
}

func (s *Service) restoreMemberGSACookies(target domain.Account, session domain.NativeSession, client memberGSA) {
	if s == nil || s.cipher == nil || client == nil || session.SessionCiphertext == "" {
		return
	}
	restorer, ok := client.(interface{ RestoreCookies([]domain.NativeCookie) })
	if !ok {
		return
	}
	loginID := accountAppleLoginID(target)
	if !strings.EqualFold(session.AppleID, loginID) {
		return
	}
	var (
		secrets domain.NativeSessionSecrets
		err     error
	)
	switch session.Status {
	case "authenticated", "expired":
		secrets, err = s.cipher.DecryptNativeSession(target.ID, session.SessionCiphertext, loginID)
		if err != nil {
			secrets, err = s.cipher.DecryptNativeCheckpoint(target.ID, session.SessionCiphertext, loginID)
		}
	case "delegate_failed":
		secrets, err = s.cipher.DecryptNativeCheckpoint(target.ID, session.SessionCiphertext, loginID)
	default:
		return
	}
	if secrets.GSAAppSession != nil {
		secrets.GSAAppSession.Clear()
	}
	clear(secrets.GSTokens)
	if err == nil && strings.EqualFold(secrets.AppleID, loginID) && len(secrets.GSACookies) > 0 {
		restorer.RestoreCookies(secrets.GSACookies)
	}
}

func exportMemberGSACookies(client memberGSA) []domain.NativeCookie {
	if client == nil {
		return nil
	}
	if exporter, ok := client.(interface{ ExportCookies() []domain.NativeCookie }); ok {
		return exporter.ExportCookies()
	}
	if exporter, ok := client.(interface{ Cookies() []domain.NativeCookie }); ok {
		return exporter.Cookies()
	}
	return nil
}

func mergeNativeCookies(existing, fresh []domain.NativeCookie) []domain.NativeCookie {
	if len(fresh) == 0 {
		return existing
	}
	merged := make([]domain.NativeCookie, 0, len(existing)+len(fresh))
	index := make(map[string]int, len(existing)+len(fresh))
	add := func(item domain.NativeCookie) {
		if item.URL == "" || item.Name == "" || item.Value == "" {
			return
		}
		key := item.URL + "\x00" + item.Name
		if pos, exists := index[key]; exists {
			merged[pos] = item
			return
		}
		index[key] = len(merged)
		merged = append(merged, item)
	}
	for _, item := range existing {
		add(item)
	}
	for _, item := range fresh {
		add(item)
	}
	return merged
}

func (s *Service) persistMemberGSACookies(ctx context.Context, ch *memberAddChallenge) {
	if s == nil || s.cipher == nil || s.repo == nil || ch == nil || ch.target.ID <= 0 {
		return
	}
	fresh := exportMemberGSACookies(ch.client)
	if len(fresh) == 0 {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	loginID := accountAppleLoginID(ch.target)
	_ = s.withAccountLock(saveCtx, ch.target.ID, func() error {
		current, err := s.repo.GetNativeSession(saveCtx, ch.target.ID)
		if err != nil || current.Status != "authenticated" || current.SessionCiphertext == "" || !strings.EqualFold(current.AppleID, loginID) {
			return nil
		}
		secrets, err := s.cipher.DecryptNativeSession(ch.target.ID, current.SessionCiphertext, loginID)
		if err != nil {
			return nil
		}
		defer func() {
			if secrets.GSAAppSession != nil {
				secrets.GSAAppSession.Clear()
			}
			clear(secrets.GSTokens)
		}()
		secrets.GSACookies = mergeNativeCookies(secrets.GSACookies, fresh)
		secrets.UpdatedAt = s.now()
		ciphertext, err := s.cipher.EncryptNativeSession(ch.target.ID, secrets, loginID)
		if err != nil {
			return nil
		}
		updated := current
		updated.SessionCiphertext = ciphertext
		if err := s.saveNativeSessionCAS(saveCtx, current.SessionCiphertext, updated, proxyRevision(ch.target)); err != nil {
			return err
		}
		ch.targetSession = updated
		return nil
	})
}

func familySnapshotContainsTarget(snapshot *Snapshot, targetID int64, targetCandidates []string) bool {
	if snapshot == nil || snapshot.FamilySnapshot == nil || !snapshot.Member {
		return false
	}
	for _, member := range snapshot.Members {
		if targetID > 0 && member.LocalAccountID == targetID {
			return true
		}
		appleID := strings.TrimSpace(member.AppleID)
		if appleID == "" {
			continue
		}
		for _, candidate := range targetCandidates {
			if strings.EqualFold(appleID, strings.TrimSpace(candidate)) {
				return true
			}
		}
	}
	return false
}

func familySnapshotConfirmedTargetJoined(snapshot *Snapshot, organizer *familyConnection) bool {
	if snapshot == nil || snapshot.FamilySnapshot == nil || snapshot.Stale || !snapshot.Member || snapshot.Organizer || organizer == nil {
		return false
	}
	dsidKey := domain.FamilyUsageDSIDKey(organizer.creds.DSID)
	for _, member := range snapshot.Members {
		if !member.Organizer || member.Self {
			continue
		}
		if dsidKey != "" && member.DSIDKey != "" {
			return member.DSIDKey == dsidKey
		}
		appleID := strings.TrimSpace(member.AppleID)
		for _, email := range []string{organizer.creds.AppleID, accountAppleLoginID(organizer.account)} {
			if appleID != "" && strings.EqualFold(appleID, strings.TrimSpace(email)) {
				return true
			}
		}
	}
	return false
}

func (s *Service) confirmUnconfirmedMemberAdd(ctx context.Context, organizer *familyConnection, ch *memberAddChallenge, targetCandidates []string) (FamilyStatus, *familyConnection, *FamilyStatus, bool) {
	readCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer stop()
	orgStatus, orgErr := s.refreshConnectedFamily(readCtx, organizer)
	orgConfirmed := orgErr == nil && familySnapshotContainsTarget(orgStatus.Snapshot, ch.target.ID, targetCandidates)

	var (
		targetConn      *familyConnection
		targetStatusPtr *FamilyStatus
		targetConfirmed bool
	)
	if conn, openErr := s.openFamily(readCtx, ch.target.ID); openErr == nil {
		targetConn = conn
		if tStatus, tErr := s.refreshConnectedFamily(readCtx, targetConn); tErr == nil {
			targetStatusPtr = &tStatus
			targetConfirmed = familySnapshotConfirmedTargetJoined(tStatus.Snapshot, organizer)
		}
	}
	if !orgConfirmed && !targetConfirmed {
		return FamilyStatus{}, targetConn, nil, false
	}
	if orgErr != nil {
		if cached, statusErr := s.GetFamilyStatus(readCtx, organizer.account.ID); statusErr == nil {
			orgStatus = cached
		}
	}
	return orgStatus, targetConn, targetStatusPtr, true
}

func confirmedTargetStorage(snapshot *Snapshot) bool {
	return snapshot != nil && snapshot.FamilySnapshot != nil && !snapshot.Stale && snapshot.Member &&
		snapshot.StorageKnown && snapshot.StorageParticipating && snapshot.StorageAvailable &&
		snapshot.StorageEnabled && max(snapshot.StorageBytes, snapshot.StorageTotalBytes) >= 50<<30
}

func (s *Service) targetFamilyIdentity(ctx context.Context, target domain.Account, cachedSession *domain.NativeSession) (string, []string) {
	seen := make(map[string]bool, 4)
	var emails []string
	addEmail := func(raw string) {
		trimmed := strings.ToLower(strings.TrimSpace(raw))
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			emails = append(emails, trimmed)
		}
	}
	addEmail(accountAppleLoginID(target))
	addEmail(target.Email)
	addEmail(target.AppleLoginID)

	if s.cipher == nil || target.ID <= 0 {
		return "", emails
	}
	var session domain.NativeSession
	if cachedSession != nil && cachedSession.AccountID == target.ID && cachedSession.SessionCiphertext != "" {
		session = *cachedSession
	} else if loaded, err := s.repo.GetNativeSession(ctx, target.ID); err == nil {
		session = loaded
	}
	if session.SessionCiphertext == "" {
		return "", emails
	}
	secrets, err := s.cipher.DecryptNativeSession(target.ID, session.SessionCiphertext, accountAppleLoginID(target))
	if err != nil {
		return "", emails
	}
	dsid := strings.TrimSpace(secrets.DSID)
	addEmail(secrets.AppleID)
	addEmail(secrets.ServiceDataURLs["mailPrimaryEmail"])
	addEmail(secrets.ServiceDataURLs["nativeICloudAlias"])
	if secrets.GSAAppSession != nil {
		secrets.GSAAppSession.Clear()
	}
	clear(secrets.GSTokens)
	return dsid, emails
}
