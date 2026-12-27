package applefamily

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type StoreSession struct {
	NativeAuthResult
	Status            string     `json:"status"`
	StoreFront        string     `json:"store_front"`
	Currency          string     `json:"currency"`
	Pod               string     `json:"pod"`
	GUIDMasked        string     `json:"guid_masked"`
	UpdatedAt         *time.Time `json:"updated_at"`
	LastErrorCode     string     `json:"last_error_code"`
	LastErrorMessage  string     `json:"last_error_message"`
	AuthAttempts      int        `json:"auth_attempts"`
	BalanceDisplay    string     `json:"balance_display,omitempty"`
	BalanceKnown      bool       `json:"balance_known"`
	BalanceObservedAt *time.Time `json:"balance_observed_at,omitempty"`
}

type StoreChallenge struct {
	NativeAuthResult
	Status       string    `json:"status"`
	ID           string    `json:"challenge_id"`
	ExpiresAt    time.Time `json:"expires_at"`
	AuthAttempts int       `json:"auth_attempts"`
}

type storeChallenge struct {
	challengeLifecycle
	id                       string
	account                  domain.Account
	adminID                  int64
	guid                     string
	passwordBox              string
	client                   *applenative.StoreClient
	expires                  time.Time
	savedCredentialsRevision int64
	expectedCiphertext       string
	deviceSource             *authDeviceSource
	verification             *storeVerification
	authAttempts             int
	invalidCodes             int
	gsaVerified              bool
	storeRetryAllowed        bool
	verifiedMethod           string
	verifiedPhoneID          int
}

func (ch *storeChallenge) resetGSAVerification() {
	ch.gsaVerified = false
	ch.storeRetryAllowed = false
	ch.verifiedMethod = ""
	ch.verifiedPhoneID = 0
}

type storeExpectedContextKey struct{}

func (ch *storeChallenge) binding() string {
	return fmt.Sprintf("store/%s/%d/%d/%s", ch.id, ch.account.ID, ch.adminID, ch.guid)
}

func (ch *storeChallenge) dispose() {
	ch.passwordBox = ""
	if ch.stopExpiry != nil {
		ch.stopExpiry()
		ch.cancel()
	}
	ch.client.Close()
	if ch.verification != nil {
		ch.verification.dispose()
	}
	ch.disposed.Store(true)
}

func (s *Service) removeStoreChallenge(accountID int64, id string) {
	s.challengeMu.Lock()
	ch, removed, dispose := s.storeChallenges.retireLocked(accountID, func(ch *storeChallenge) bool {
		return id == "" || ch.id == id
	})
	s.challengeMu.Unlock()
	if removed {
		s.expireRemovedChallenge(accountID, ch.adminID, ch.id, "store_login")
	}
	if dispose {
		ch.dispose()
	}
}

func (s *Service) borrowStoreChallenge(accountID, adminID int64, id string) (*storeChallenge, error) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	return s.storeChallenges.borrowLocked(accountID, func(ch *storeChallenge) bool {
		return ch.adminID == adminID && ch.id == id
	})
}

func (s *Service) releaseStoreChallenge(ch *storeChallenge) {
	s.challengeMu.Lock()
	dispose := s.storeChallenges.releaseLocked(ch)
	s.challengeMu.Unlock()
	if dispose {
		ch.dispose()
	}
}

func (s *Service) detachStoreChallenge(ch *storeChallenge) bool {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	return s.storeChallenges.detachLocked(ch.account.ID, ch)
}

func (s *Service) keepStoreChallenge(ch *storeChallenge) error {
	accountID, challengeID := ch.account.ID, ch.id
	s.challengeMu.Lock()
	if s.closed {
		s.challengeMu.Unlock()
		return ErrAccountUnavailable
	}
	replaced, shouldDispose, err := s.storeChallenges.keepLocked(accountID, ch, ch.expires.Sub(s.now()), false, s.challengeCapacityLocked, func() {
		s.removeStoreChallenge(accountID, challengeID)
	})
	s.challengeMu.Unlock()
	if shouldDispose && replaced != nil {
		replaced.dispose()
	}
	return err
}

var newStoreClientFn = func(s *Service, ctx context.Context, account domain.Account) (*applenative.StoreClient, error) {
	return s.newObservedStoreClient(ctx, account)
}

func (s *Service) newStoreClient(ctx context.Context, account domain.Account) (*applenative.StoreClient, error) {
	return newStoreClientFn(s, ctx, account)
}

// Authentication reads existing device material without provisioning or taking
// the account lock during upstream requests.
func (s *Service) storeAnisetteHeaders(ctx context.Context, account domain.Account, transport http.RoundTripper) (map[string]string, error) {
	device, err := s.repo.GetNativeDevice(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	local := device.Provider == "sidecar_adi" && s.sidecar != nil
	if !local && (s.headers == nil || len(s.cfg.AnisetteServers) == 0) {
		return nil, nil
	}
	identity, err := s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return nil, err
	}
	var pushToken []byte
	if local {
		pushToken, err = s.apsPushToken(ctx, account.ID, identity.APSTokenB64)
		if err != nil {
			return nil, err
		}
		defer clear(pushToken)
	}
	return s.resolveAnisetteHeaders(ctx, account.ID, identity, pushToken, transport)
}

type StoreLoginOptions struct {
	UseSavedCredentials bool
	UseLocalDeviceCode  bool
}

var ErrStoreCredentialsRequired = errors.New("STORE_CREDENTIALS_REQUIRED")

func (s *Service) storeLoginGUID(ctx context.Context, account domain.Account) string {
	appleID := accountAppleLoginID(account)
	if row, err := s.repo.GetAppleStoreSession(ctx, account.ID); err == nil && row.Status == "authenticated" &&
		strings.EqualFold(strings.TrimSpace(row.AppleID), appleID) && applenative.StoreGUIDValid(row.GUID) {
		if _, err := s.cipher.DecryptAppleStoreSession(account.ID, row.Ciphertext, appleID); err == nil {
			return row.GUID
		}
	}
	if device, err := s.repo.GetAppleAPSDevice(ctx, account.ID); err == nil {
		if secrets, err := s.cipher.DecryptAppleAPS(account.ID, device.Ciphertext); err == nil {
			guid := strings.ToUpper(hex.EncodeToString(secrets.MACAddress))
			if applenative.StoreGUIDValid(guid) {
				return guid
			}
		}
	}
	return s.cipher.AppleStoreGUID(account.ID, appleID)
}

type storeCredentialsRepository interface {
	GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error)
}

func (s *Service) checkStoreCredentials(ctx context.Context, ch *storeChallenge) error {
	if err := s.checkFamilyAccount(ctx, ch.account); err != nil {
		return err
	}
	if err := s.checkAuthDevice(ctx, ch.account, ch.deviceSource); err != nil {
		return err
	}
	if ch.savedCredentialsRevision == 0 {
		return nil
	}
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok {
		return ErrChallengeExpired
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, ch.account.ID)
	if err != nil {
		return err
	}
	if !config.Enabled || !ch.account.Enabled || config.Revision != ch.savedCredentialsRevision {
		return ErrChallengeExpired
	}
	return nil
}

func (s *Service) StartStoreSessionWithOptions(ctx context.Context, accountID, adminID int64, password []byte, options StoreLoginOptions) (StoreSession, *StoreChallenge, error) {
	if (options.UseLocalDeviceCode || s.localCodeEligible(ctx, accountID)) && s.runtimeManaged() {
		_ = s.PrepareRuntimeAccount(ctx, accountID)
	}
	var session StoreSession
	var challenge *StoreChallenge
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		session, challenge, err = s.startStoreSession(ctx, accountID, adminID, password, options)
		if err != nil || challenge == nil || !(options.UseLocalDeviceCode || challenge.LocalCodeEligible) || challenge.Method != applenative.MethodTrustedDevice {
			return err
		}
		apsDev, apsErr := s.repo.GetAppleAPSDevice(ctx, accountID)
		if apsErr != nil {
			if errors.Is(apsErr, store.ErrNotFound) {
				return nil
			}
			return apsErr
		}
		if !apsDev.DeviceRegistered {
			// Virtual device is not yet registered as an Apple trusted device; skip automatic
			// local ADI code submission so the challenge stays alive for manual 2FA verification.
			return nil
		}
		localCtx, cancel := context.WithTimeout(ctx, min(35*time.Second, challenge.ExpiresAt.Sub(s.now())))
		defer cancel()
		result, submitErr := s.SubmitChallenge(localCtx, challenge.ID, adminID, ChallengeSubmit{UseLocalDeviceCode: true})
		initialAttempts := session.AuthAttempts
		if continued, ok := result.(StoreSession); ok {
			session = continued
			session.AuthAttempts += initialAttempts
		}
		if submitErr == nil {
			_, ok := result.(StoreSession)
			if !ok {
				return ErrChallengeExpired
			}
			session.AutoVerified = true
			session.VerificationOwner = "local_virtual_device"
			challenge = nil
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !storeAutoLocalCodeShouldFallback(submitErr, ctx) {
			var upstream *applenative.StoreUpstreamError
			if errors.As(submitErr, &upstream) && upstream != nil {
				slog.WarnContext(ctx, "STORE_AUTO_LOCAL_CODE_UPSTREAM_FAILED",
					"account_id", accountID,
					"challenge_id", challenge.ID,
					"stage", upstream.Stage,
					"upstream_status", upstream.HTTPStatus,
					"originating_system", upstream.OriginatingSystem,
					"route_summary", upstream.RouteSummary,
					"failure_type", upstream.FailureType,
					"message_kind", upstream.MessageKind,
					"error", submitErr.Error(),
				)
			} else {
				slog.WarnContext(ctx, "STORE_AUTO_LOCAL_CODE_FAILED",
					"account_id", accountID,
					"challenge_id", challenge.ID,
					"error", submitErr.Error(),
				)
			}
			s.removeStoreChallenge(accountID, challenge.ID)
			challenge = nil
			return submitErr
		}
		var upstream *applenative.StoreUpstreamError
		if errors.As(submitErr, &upstream) && upstream != nil {
			slog.WarnContext(ctx, "STORE_AUTO_LOCAL_CODE_FALLBACK",
				"account_id", accountID,
				"challenge_id", challenge.ID,
				"stage", upstream.Stage,
				"upstream_status", upstream.HTTPStatus,
				"originating_system", upstream.OriginatingSystem,
				"route_summary", upstream.RouteSummary,
				"failure_type", upstream.FailureType,
				"message_kind", upstream.MessageKind,
				"error", submitErr.Error(),
			)
		} else if submitErr != nil {
			slog.WarnContext(ctx, "STORE_AUTO_LOCAL_CODE_FALLBACK",
				"account_id", accountID,
				"challenge_id", challenge.ID,
				"error", submitErr.Error(),
			)
		}
		// Verification code rejections or local code-provider failures keep the published
		// challenge available for manual input or SMS fallback.
		challengeExists := false
		liveErr := s.withAccountLock(ctx, accountID, func() error {
			s.challengeMu.Lock()
			ch := s.storeChallenges[accountID]
			s.challengeMu.Unlock()
			if ch == nil || ch.id != challenge.ID || !s.now().Before(ch.expires) {
				return ErrChallengeExpired
			}
			challengeExists = true
			if err := s.validatePublishedChallenge(ctx, challenge.ID, adminID); err != nil {
				return err
			}
			return s.checkStoreChallengeSource(ctx, ch)
		})
		if liveErr != nil {
			if !challengeExists {
				return submitErr
			}
			return liveErr
		}
		return nil
	})
	return session, challenge, err
}

// storeAutoLocalCodeShouldFallback decides whether an automatic local-device 2FA failure
// may safely fall back to the manual 2FA dialog (and optional SMS switch).
// Store upstream rejections (such as edge HTTP 204 or non-code upstream errors) must NOT
// be swallowed so callers receive structured diagnostics instead of a misleading fallback.
func storeAutoLocalCodeShouldFallback(err error, parentCtx context.Context) bool {
	if err == nil || (parentCtx != nil && parentCtx.Err() != nil) {
		return false
	}
	// Check explicit Apple code/2FA rejections first because StoreClient wraps them in
	// StoreAuthenticationError / StoreUpstreamError as well.
	if errors.Is(err, applenative.ErrVerificationCode) || errors.Is(err, applenative.ErrStoreTwoFactor) {
		return true
	}
	if storeVerificationSourceError(err) {
		return false
	}
	if errors.Is(err, applenative.ErrStoreRejected) ||
		errors.Is(err, applenative.ErrUpstreamService) ||
		errors.Is(err, applenative.ErrRateLimited) ||
		errors.Is(err, applenative.ErrInvalidCredentials) ||
		errors.Is(err, applenative.ErrAccountRepairRequired) ||
		errors.Is(err, applenative.ErrStoreExpired) {
		return false
	}
	var upstream *applenative.StoreUpstreamError
	if errors.As(err, &upstream) && upstream != nil {
		return false
	}
	var authErr *applenative.StoreAuthenticationError
	if errors.As(err, &authErr) && authErr != nil {
		return false
	}
	return true
}

func (s *Service) startStoreSession(ctx context.Context, accountID, adminID int64, password []byte, options StoreLoginOptions) (StoreSession, *StoreChallenge, error) {
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return StoreSession{}, nil, err
	}
	defer releaseLifecycle()
	prior, priorErr := s.repo.GetAppleStoreSession(ctx, accountID)
	if priorErr != nil && !readinessMissing(priorErr) {
		return StoreSession{}, nil, priorErr
	}
	expected := prior.Ciphertext
	ctx = context.WithValue(ctx, storeExpectedContextKey{}, &expected)
	var session StoreSession
	var pending *StoreChallenge
	err = func() error {
		account, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(account, account) || adminID < 1 && ctx.Value(storeAutoContextKey{}) != accountID {
			return ErrAccountUnavailable
		}
		var savedRevision int64
		if options.UseSavedCredentials && len(password) == 0 {
			repo, ok := s.repo.(storeCredentialsRepository)
			if !ok {
				return ErrStoreCredentialsRequired
			}
			config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return ErrStoreCredentialsRequired
				}
				return err
			}
			if !config.Enabled || !account.Enabled || config.Revision < 1 {
				return ErrStoreCredentialsRequired
			}
			credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), config.CredentialsCiphertext)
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
		if ctx.Value(storeAutoContextKey{}) == accountID {
			s.challengeMu.Lock()
			pending := s.storeChallenges[accountID]
			s.challengeMu.Unlock()
			if pending != nil && s.now().Before(pending.expires) {
				return ErrChallengeExpired
			}
		}
		s.removeStoreChallenge(accountID, "")
		if err := s.prepareStoreSidecarDevice(ctx, account, adminID); err != nil {
			return err
		}
		client, err := s.newStoreClient(ctx, account)
		if err != nil {
			return err
		}
		keep := false
		defer func() {
			if !keep {
				client.Close()
			}
		}()
		appleID := accountAppleLoginID(account)
		if priorErr == nil && strings.TrimSpace(prior.FrameworkState) != "" && strings.EqualFold(strings.TrimSpace(prior.AppleID), appleID) {
			_ = client.RestoreFrameworkStateJSON(prior.FrameworkState)
		}
		guid := s.storeLoginGUID(ctx, account)
		binding := &storeChallenge{account: account, savedCredentialsRevision: savedRevision}
		if checkErr := s.checkStoreCredentials(ctx, binding); checkErr != nil {
			return checkErr
		}
		challengeID := uuid.NewString()
		var challengeExpires time.Time
		identity, err := func() (applenative.StoreIdentity, error) {
			if options.UseLocalDeviceCode && s.localCodeEligible(ctx, accountID) {
				if err := ctx.Err(); err != nil {
					return applenative.StoreIdentity{}, err
				}
				endWindow := s.BeginLocalSignInWindow(accountID, challengeID)
				defer endWindow()
			}
			identity, err := client.Authenticate(ctx, appleID, guid, password, nil)
			challengeExpires = s.now().Add(challengeTTL)
			return identity, err
		}()
		session.AuthAttempts = identity.Attempts
		if checkErr := s.checkStoreCredentials(ctx, binding); checkErr != nil {
			return checkErr
		}
		if errors.Is(err, applenative.ErrStoreTwoFactor) {
			if err := s.checkFamilyAccount(ctx, account); err != nil {
				return err
			}
			ch := &storeChallenge{id: challengeID, account: account, adminID: adminID, guid: guid,
				client: client, expires: challengeExpires, savedCredentialsRevision: savedRevision,
				expectedCiphertext: expected, authAttempts: identity.Attempts}
			box, err := s.cipher.EncryptNativeChallengePassword(ch.binding(), password)
			if err != nil {
				return err
			}
			ch.passwordBox = box
			ch.deviceSource, err = s.captureAuthDevice(ctx, accountID)
			if err != nil {
				ch.passwordBox = ""
				return err
			}
			if err := s.prepareStoreVerification(ctx, ch, password); err != nil {
				ch.passwordBox = ""
				return err
			}
			if err := s.keepStoreChallenge(ch); err != nil {
				ch.passwordBox = ""
				return err
			}
			keep = true
			metadata := ch.storeVerificationMetadata()
			if _, ok := s.repo.(challengeRepository); ok {
				if _, err := s.RegisterSystemChallenge(ctx, ch.id, accountID, adminID, "store_login", metadata.Method, ch.expires, metadata.TrustedDeviceNames...); err != nil {
					s.removeStoreChallenge(accountID, ch.id)
					return err
				}
				if err := s.UpdateChallengeVerification(ctx, ch.id, adminID, metadata); err != nil {
					s.removeStoreChallenge(accountID, ch.id)
					return err
				}
			}
			pending = ch.publicChallenge(identity.Attempts)
			return nil
		}
		if err != nil {
			return err
		}
		return s.withAccountLock(ctx, accountID, func() error {
			var saveErr error
			session, saveErr = s.saveStoreIdentity(ctx, account, identity, savedRevision)
			return saveErr
		})
	}()
	return session, pending, err
}

func (s *Service) VerifyStoreSessionWithMethod(ctx context.Context, accountID, adminID int64, id string, code []byte, method *string, phoneID *int) (StoreSession, error) {
	var session StoreSession
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		session, err = s.verifyStoreSessionWithMethod(ctx, accountID, adminID, id, code, method, phoneID, false)
		if err == nil {
			err = s.consumePublishedChallenge(ctx, accountID, id)
		}
		return err
	})
	return session, err
}

func (s *Service) verifyStoreSessionWithMethod(ctx context.Context, accountID, adminID int64, id string, code []byte, methodOverride *string, phoneOverride *int, preReservedOpt ...bool) (StoreSession, error) {
	preReserved := len(preReservedOpt) > 0 && preReservedOpt[0]
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return StoreSession{}, err
	}
	defer releaseLifecycle()
	var result StoreSession
	if !applenative.StoreCodeValid(code) {
		return result, applenative.ErrVerificationCode
	}
	err = func() error {
		ch, err := s.borrowStoreChallenge(accountID, adminID, id)
		if err != nil {
			return err
		}
		defer s.releaseStoreChallenge(ch)
		if err := s.validatePublishedChallenge(ctx, id, adminID); err != nil {
			s.removeStoreChallenge(accountID, id)
			return err
		}
		ctx = context.WithValue(ctx, storeExpectedContextKey{}, &ch.expectedCiphertext)
		if ch.lifetime.Err() != nil || !s.now().Before(ch.expires) {
			s.removeStoreChallenge(accountID, id)
			return ErrChallengeExpired
		}
		if ch.invalidCodes >= maxInvalidCodes {
			s.removeStoreChallenge(accountID, id)
			return ErrChallengeExpired
		}
		if err := s.checkStoreChallengeSource(ctx, ch); err != nil {
			if errors.Is(err, ErrAccountUnavailable) || errors.Is(err, store.ErrNotFound) {
				s.removeStoreChallenge(accountID, id)
				return ErrChallengeExpired
			}
			s.removeStoreChallenge(accountID, id)
			return err
		}
		method, phoneID, err := ch.storeVerificationMethod(methodOverride, phoneOverride)
		if err != nil {
			return err
		}
		if ch.gsaVerified && (method != ch.verifiedMethod || phoneID != ch.verifiedPhoneID) {
			return ErrVerificationMethod
		}
		password, err := s.cipher.DecryptNativeChallengePassword(ch.binding(), ch.passwordBox)
		if err != nil {
			s.removeStoreChallenge(accountID, id)
			return err
		}
		defer clear(password)
		op, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(ch.lifetime, cancel)
		defer stop()
		if ch.lifetime.Err() != nil {
			s.removeStoreChallenge(accountID, id)
			return ErrChallengeExpired
		}
		needGSAVerify := ch.verification != nil && ((!ch.gsaVerified && ch.verification.client != nil) || (ch.gsaVerified && ch.storeRetryAllowed))
		needGSARebuild := needGSAVerify && (ch.verification.client == nil || ch.verification.state == nil || ch.verification.state.Continuation == "")
		if needGSARebuild {
			if now := s.now(); !ch.verification.requestAfter.IsZero() && now.Before(ch.verification.requestAfter) {
				return &applenative.RetryError{
					Kind:  applenative.ErrCodeCooldown,
					After: ch.verification.requestAfter.Sub(now),
				}
			}
		}
		if preReserved {
			if err := s.RecordSubmittedCode(op, accountID, string(code)); err != nil {
				return err
			}
		} else {
			used, err := s.ReserveSubmittedCode(op, accountID, string(code))
			if err != nil {
				return err
			}
			if used {
				return applenative.ErrVerificationCode
			}
		}
		if err := s.checkStoreChallengeSource(op, ch); err != nil {
			s.removeStoreChallenge(accountID, id)
			return err
		}
		if needGSAVerify {
			if needGSARebuild {
				ch.verification.closeGSA()
				discovery, err := s.ensureStoreVerificationGSA(op, ch)
				if err != nil {
					logGSAAuthFailure(op, "apple_store_verify_gsa_rebuild", accountID, err)
					if ch.lifetime.Err() != nil || storeVerificationSourceError(err) {
						s.removeStoreChallenge(accountID, id)
					}
					return err
				}
				if ch.lifetime.Err() != nil || !s.now().Before(ch.expires) {
					s.removeStoreChallenge(accountID, id)
					return ErrChallengeExpired
				}
				if err := s.checkStoreChallengeSource(op, ch); err != nil {
					s.removeStoreChallenge(accountID, id)
					return err
				}
				ch.resetGSAVerification()
				hasLiveGSA := ch.verification.client != nil && ch.verification.state != nil && ch.verification.state.Continuation != ""
				if !hasLiveGSA {
					if discovery.AutoSent {
						ch.verification.requestAfter = s.now().Add(codeCooldown)
					}
					if ch.verification.noTrustedDevices {
						ch.verification.method, ch.verification.phoneID = "", 0
						ch.verification.autoSentPendingPhone = false
						s.removeStoreChallenge(accountID, id)
						return ErrVerificationMethod
					}
					ch.verification.method, ch.verification.phoneID = applenative.MethodTrustedDevice, 0
					ch.verification.autoSentPendingPhone = false
					if err := s.UpdateChallengeVerification(op, id, adminID, ch.storeVerificationMetadata()); err != nil {
						return err
					}
					if method != applenative.MethodTrustedDevice || phoneID != 0 {
						return ErrVerificationMethod
					}
				} else if discovery.AutoSent {
					s.recordStoreAutoSent(ch, discovery)
					metadata := ch.storeVerificationMetadata()
					if err := s.UpdateChallengeVerification(op, id, adminID, metadata); err != nil {
						return err
					}
					return &applenative.RetryError{
						Kind:  applenative.ErrCodeCooldown,
						After: codeCooldown,
					}
				}
			}
			// 若重建后 GSA 已信任本次登录（client/state/Continuation 为空），则跳过 GSA VerifyCode，
			// 保留 invalidCodes 并继续提交新 6 位码至 Store 完成认证。
			if ch.verification.client != nil && ch.verification.state != nil && ch.verification.state.Continuation != "" {
				if err := ch.verification.validateMethod(method, phoneID); err != nil {
					return err
				}
				if err := ch.verification.client.VerifyCode(op, ch.verification.state, method, phoneID, string(code)); err != nil {
					if errors.Is(err, applenative.ErrVerificationCode) {
						ch.invalidCodes++
						if ch.invalidCodes >= maxInvalidCodes {
							s.removeStoreChallenge(accountID, id)
						}
					} else if ch.lifetime.Err() != nil || storeVerificationSourceError(err) {
						s.removeStoreChallenge(accountID, id)
					}
					return err
				}
				ch.gsaVerified = true
				ch.storeRetryAllowed = false
				ch.verifiedMethod, ch.verifiedPhoneID = method, phoneID
				ch.verification.method, ch.verification.phoneID = method, phoneID
				ch.verification.autoSentPendingPhone = false
			}
		}
		if err := s.checkStoreChallengeSource(op, ch); err != nil {
			s.removeStoreChallenge(accountID, id)
			return err
		}
		identity, err := ch.client.Authenticate(op, accountAppleLoginID(ch.account), ch.guid, password, code)
		result.AuthAttempts = identity.Attempts
		if ch.lifetime.Err() != nil {
			s.removeStoreChallenge(accountID, id)
			return ErrChallengeExpired
		}
		if err != nil {
			// Only increment invalidCodes when Apple explicitly rejects the verification code.
			// Upstream/edge rejections (e.g. HTTP 204 ErrStoreRejected) are not invalid-code attempts.
			if errors.Is(err, applenative.ErrVerificationCode) || errors.Is(err, applenative.ErrStoreTwoFactor) {
				ch.invalidCodes++
				if ch.invalidCodes >= maxInvalidCodes {
					s.removeStoreChallenge(accountID, id)
				} else if ch.gsaVerified {
					ch.storeRetryAllowed = true
				}
			} else if errors.Is(err, applenative.ErrStoreRejected) && ch.gsaVerified && ch.invalidCodes < maxInvalidCodes {
				ch.storeRetryAllowed = true
			}
			return err
		}
		detached := false
		err = s.withAccountLock(op, accountID, func() error {
			if err := s.checkStoreChallengeSource(op, ch); err != nil {
				return err
			}
			var saveErr error
			result, saveErr = s.saveStoreIdentity(op, ch.account, identity, ch.savedCredentialsRevision)
			if saveErr == nil {
				detached = s.detachStoreChallenge(ch)
				if !detached {
					return ErrChallengeExpired
				}
			}
			return saveErr
		})
		if err == nil {
			result.NativeAuthResult = ch.storeVerificationMetadata()
			result.Method = method
			result.VerificationOwner = storeVerificationOwner(method, result.LocalCodeEligible)
			result.SelectedPhoneID = nil
			if phoneID > 0 {
				result.SelectedPhoneID = new(phoneID)
			}
		} else if errors.Is(err, store.ErrNativeAccountChanged) || errors.Is(err, ErrAccountUnavailable) || errors.Is(err, ErrChallengeExpired) {
			s.removeStoreChallenge(accountID, id)
		}
		return err
	}()
	return result, err
}

func storeSessionDTO(row store.AppleStoreSession) StoreSession {
	if row.Status == "" {
		return StoreSession{Status: "not_configured"}
	}
	dto := StoreSession{Status: row.Status, StoreFront: row.StoreFront, Currency: row.Currency, Pod: row.Pod,
		UpdatedAt: &row.UpdatedAt, LastErrorCode: row.LastErrorCode, LastErrorMessage: row.LastErrorMessage}
	if len(row.GUID) == 12 {
		dto.GUIDMasked = row.GUID[:2] + "********" + row.GUID[10:]
	}
	if row.Status == "authenticated" && strings.TrimSpace(row.FrameworkState) != "" {
		var fw applenative.StoreFrameworkState
		if json.Unmarshal([]byte(row.FrameworkState), &fw) == nil {
			display := strings.Trim(fw.BalanceDisplay, " ")
			if fw.BalanceKnown && display != "" && len(display) <= 64 && !strings.ContainsFunc(display, unicode.IsControl) {
				dto.BalanceDisplay = display
				dto.BalanceKnown = true
				if !fw.BalanceObservedAt.IsZero() {
					observedAt := fw.BalanceObservedAt.UTC()
					dto.BalanceObservedAt = &observedAt
				}
			}
		}
	}
	return dto
}

func (s *Service) saveStoreIdentity(ctx context.Context, account domain.Account, identity applenative.StoreIdentity, savedRevision ...int64) (StoreSession, error) {
	ciphertext, err := s.cipher.EncryptAppleStoreSession(account.ID, identity.Secrets, accountAppleLoginID(account))
	if err != nil {
		return StoreSession{AuthAttempts: identity.Attempts}, err
	}
	var frameworkState string
	fw := identity.FrameworkState
	if fw == nil && identity.BalanceKnown && strings.TrimSpace(identity.BalanceDisplay) != "" {
		fw = &applenative.StoreFrameworkState{
			GUID:              identity.GUID,
			BalanceDisplay:    strings.TrimSpace(identity.BalanceDisplay),
			BalanceKnown:      true,
			BalanceObservedAt: identity.BalanceObservedAt.UTC(),
		}
	} else if fw != nil && !fw.BalanceKnown && identity.BalanceKnown && strings.TrimSpace(identity.BalanceDisplay) != "" {
		fwCopy := *fw
		fwCopy.BalanceDisplay = strings.TrimSpace(identity.BalanceDisplay)
		fwCopy.BalanceKnown = true
		fwCopy.BalanceObservedAt = identity.BalanceObservedAt.UTC()
		fw = &fwCopy
	}
	if fw != nil {
		raw, err := json.Marshal(fw)
		if err != nil {
			return StoreSession{AuthAttempts: identity.Attempts}, err
		}
		frameworkState = string(raw)
	}
	row := store.AppleStoreSession{AccountID: account.ID, AccountEmail: account.Email, AppleID: accountAppleLoginID(account), GUID: identity.GUID,
		StoreFront: identity.StoreFront, Currency: identity.Currency, Pod: identity.Pod, Status: "authenticated", Ciphertext: ciphertext, FrameworkState: frameworkState}
	if len(savedRevision) > 0 {
		row.ExpectedAutoLoginRevision = savedRevision[0]
	}
	row.ExpectedCiphertext, _ = ctx.Value(storeExpectedContextKey{}).(*string)
	if err := s.repo.SaveAppleStoreSession(ctx, row, proxyRevision(account)); err != nil {
		return StoreSession{AuthAttempts: identity.Attempts}, err
	}
	s.notifyRuntimePlanChanged(account.ID)
	s.storeAutoMu.Lock()
	if attempt := s.storeAuto[account.ID]; attempt != nil && attempt.done == nil {
		delete(s.storeAuto, account.ID)
	}
	s.storeAutoMu.Unlock()
	row.UpdatedAt = s.now()
	result := storeSessionDTO(row)
	result.AuthAttempts = identity.Attempts
	return result, nil
}

func (s *Service) LogoutStoreSession(ctx context.Context, accountID int64) error {
	return s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		return s.withAccountLock(ctx, accountID, func() error {
			s.removeStoreChallenge(accountID, "")
			return s.repo.DeleteAppleStoreSession(ctx, accountID)
		})
	})
}
