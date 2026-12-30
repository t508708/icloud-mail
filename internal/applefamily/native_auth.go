package applefamily

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	challengeTTL    = 10 * time.Minute
	codeCooldown    = time.Minute
	maxInvalidCodes = 5
)

var (
	ErrChallengeExpired         = errors.New("APPLE_CHALLENGE_EXPIRED")
	ErrPhoneSelection           = errors.New("APPLE_PHONE_SELECTION_REQUIRED")
	ErrVerificationMethod       = errors.New("APPLE_VERIFICATION_METHOD_REQUIRED")
	ErrNativeAuthBusy           = errors.New("NATIVE_AUTH_BUSY")
	ErrSavedPasswordUnavailable = errors.New("SAVED_PASSWORD_UNAVAILABLE")
)

func logGSAAuthFailure(ctx context.Context, event string, accountID int64, err error) {
	var diagnostic *applenative.GSAAuthError
	if !errors.As(err, &diagnostic) {
		return
	}
	slog.WarnContext(ctx, event, "account_id", accountID,
		"stage", diagnostic.Stage, "endpoint", diagnostic.Endpoint,
		"upstream_status", diagnostic.HTTPStatus, "content_type", diagnostic.ContentType,
		"apple_error_code", diagnostic.AppleErrorCode, "summary", diagnostic.Summary,
		"apple_request_id", diagnostic.AppleRequestID, "build_version", diagnostic.BuildVersion)
}

type NativeAuthResult struct {
	Status                          string                     `json:"status,omitempty"`
	Session                         *NativeStatus              `json:"session,omitempty"`
	ChallengeID                     string                     `json:"challenge_id,omitempty"`
	Method                          string                     `json:"method"`
	SelectedPhoneID                 *int                       `json:"selected_phone_id"`
	TrustedPhones                   []applenative.TrustedPhone `json:"trusted_phones"`
	RequestAfter                    *time.Time                 `json:"request_after"`
	ExpiresAt                       *time.Time                 `json:"expires_at,omitempty"`
	AutoVerified                    bool                       `json:"auto_verified"`
	VerificationOwner               string                     `json:"verification_owner"`
	LocalCodeEligible               bool                       `json:"local_code_eligible"`
	TrustedDeviceCount              int                        `json:"trusted_device_count"`
	NoTrustedDevices                bool                       `json:"no_trusted_devices"`
	TrustedDeviceNames              []string                   `json:"trusted_device_names"`
	PhoneDiscoveryDegraded          bool                       `json:"phone_discovery_degraded,omitempty"`
	DeviceCredentialsSynced         bool                       `json:"device_credentials_synced"`
	DeviceSyncWarning               string                     `json:"device_sync_warning,omitempty"`
	MailboxBootstrapWarning         string                     `json:"mailbox_bootstrap_warning,omitempty"`
	VerifiedAutoLoginConfigRevision int64                      `json:"-"`
}

type NativeLoginOptions struct {
	UseLocalDeviceCode     bool
	UseSavedCredentials    bool
	SyncDeviceRegistration bool
	ForceReauth            bool
}

type nativeChallenge struct {
	challengeLifecycle
	initializing           bool
	syncDeviceRegistration bool
	source                 domain.NativeSession
	sourceMissing          bool
	continuation           string
	deviceCipher           string
	deviceIDHash           string
	deviceProvider         string
	deviceHadAPS           bool
	activeGeneration       int
	generationKnown        bool
	id                     string
	adminID                int64
	region                 string
	account                domain.Account
	client                 *applenative.GSAClient
	state                  *applenative.GSALogin
	transport              http.RoundTripper
	stopTransport          func()
	passwordBox            string
	pushToken              []byte
	phones                 []applenative.TrustedPhone
	trustedDeviceCount     int
	noTrustedDevices       bool
	trustedDeviceNames     []string
	phoneDiscoveryDegraded bool
	localCodeEligible      bool
	method                 string
	phoneID                int
	requestAfter           time.Time
	verifyAfter            time.Time
	expiresAt              time.Time
	invalidCodes           int
	onboarding             bool
	authCompleted          *NativeAuthResult
	authCiphertext         string
	webRepairChallengeID   string
	webRepairTermsPending  bool
	webRepairPreGSA        bool
	webSessionTrusted      bool
	deferredRiskErr        error
}

type nativeRegionContextKey struct{}

func (c *nativeChallenge) dispose() {
	clear(c.pushToken)
	if c.stopExpiry != nil {
		c.stopExpiry()
		c.cancel()
	}
	if c.state != nil {
		c.state.Clear()
	}
	if c.client != nil {
		c.client.Close()
	}
	if c.stopTransport != nil {
		c.stopTransport()
	}
	*c = nativeChallenge{}
}

func (c *nativeChallenge) passwordBinding() string {
	return fmt.Sprintf("%d/%d/%s", c.account.ID, c.adminID, c.id)
}

func (c *nativeChallenge) result() NativeAuthResult {
	owner := ""
	switch c.method {
	case applenative.MethodSMS:
		owner = "sms"
	case applenative.MethodTrustedDevice:
		if c.localCodeEligible {
			owner = "local_virtual_device"
		} else {
			owner = "external_device"
		}
	}
	result := NativeAuthResult{
		Status:                 "verification_required",
		ChallengeID:            c.id,
		Method:                 c.method,
		TrustedPhones:          slices.Clone(c.phones),
		ExpiresAt:              timePointer(c.expiresAt),
		VerificationOwner:      owner,
		LocalCodeEligible:      c.localCodeEligible,
		TrustedDeviceCount:     c.trustedDeviceCount,
		NoTrustedDevices:       c.noTrustedDevices,
		TrustedDeviceNames:     slices.Clone(c.trustedDeviceNames),
		PhoneDiscoveryDegraded: c.phoneDiscoveryDegraded,
	}
	if result.TrustedPhones == nil {
		result.TrustedPhones = []applenative.TrustedPhone{}
	}
	if result.TrustedDeviceNames == nil {
		result.TrustedDeviceNames = []string{}
	}
	if c.phoneID > 0 {
		result.SelectedPhoneID = new(c.phoneID)
	} else if len(c.phones) == 1 {
		result.SelectedPhoneID = new(c.phones[0].ID)
	}
	if !c.requestAfter.IsZero() {
		result.RequestAfter = timePointer(c.requestAfter)
	}
	return result
}

func (s *Service) StartNativeLoginWithOptions(ctx context.Context, accountID, adminID int64, password []byte, options NativeLoginOptions) (NativeAuthResult, error) {
	defer s.beginForegroundAuth()()
	if !options.ForceReauth && len(password) == 0 && options.SyncDeviceRegistration {
		if synced, ok := s.trySyncDeviceCredentialsInPlace(ctx, accountID); ok {
			return synced, nil
		}
	}
	var savedPassword []byte
	if len(password) == 0 {
		if !options.UseSavedCredentials {
			return NativeAuthResult{}, ErrSavedPasswordUnavailable
		}
		loaded, _, loadErr := s.loadInteractiveSavedPassword(ctx, accountID, adminID)
		if loadErr != nil {
			return NativeAuthResult{}, loadErr
		}
		savedPassword = loaded
		password = savedPassword
		defer clear(savedPassword)
	}
	if (options.UseLocalDeviceCode || s.localCodeEligible(ctx, accountID)) && s.runtimeManaged() {
		_ = s.PrepareRuntimeAccount(ctx, accountID)
	}
	var result NativeAuthResult
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		challengeID := uuid.NewString()
		if options.UseLocalDeviceCode || s.localCodeEligible(ctx, accountID) {
			endWindow := s.BeginLocalSignInWindow(accountID, challengeID)
			defer endWindow()
		}
		var err error
		result, err = s.startNativeLoginWithID(ctx, accountID, adminID, password, challengeID, "native_login")
		if err != nil {
			return err
		}
		if options.SyncDeviceRegistration && result.ChallengeID != "" {
			s.markChallengeSyncDeviceRegistration(accountID, result.ChallengeID)
		}
		if result.Status == "authenticated" {
			if options.SyncDeviceRegistration {
				s.syncExistingAPSDeviceAfterNativeLogin(ctx, accountID, &result)
			}
			_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
			return nil
		}
		if result.Status != "verification_required" || !(options.UseLocalDeviceCode || result.LocalCodeEligible) || result.Method != applenative.MethodTrustedDevice {
			return nil
		}
		apsDev, apsErr := s.repo.GetAppleAPSDevice(ctx, accountID)
		if apsErr != nil {
			if errors.Is(apsErr, sql.ErrNoRows) || errors.Is(apsErr, store.ErrNotFound) {
				return nil
			}
			return apsErr
		}
		if !apsDev.DeviceRegistered {
			return nil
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
		code, codeErr := s.WaitLocalCode(localCtx, accountID, row.ChallengeID, row.SessionRevision, row.OwnerEpoch)
		if codeErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ch, checkErr := s.checkedChallenge(ctx, accountID, adminID, row.ChallengeID)
			if checkErr != nil {
				return checkErr
			}
			s.releaseNativeChallenge(ch)
			if _, _, checkErr := s.registeredChallenge(ctx, row.ChallengeID, adminID); checkErr != nil {
				return checkErr
			}
			return nil
		}
		defer func() { code = "" }()
		continued, verifyErr := s.verifyNativeCode(ctx, accountID, adminID, row.ChallengeID, code, nil, nil)
		if verifyErr != nil {
			if applenative.IsTwoFactorCodeValidationError(verifyErr) {
				if ch, checkErr := s.checkedChallenge(ctx, accountID, adminID, row.ChallengeID); checkErr == nil {
					if ch.state != nil && ch.client != nil && (!ch.state.HasWebVerificationSession() || len(ch.phones) == 0 || ch.phoneDiscoveryDegraded) {
						discCtx, discCancel := context.WithTimeout(ctx, 20*time.Second)
						var stopLifetime func() bool
						if ch.lifetime != nil {
							stopLifetime = context.AfterFunc(ch.lifetime, discCancel)
						}
						discovery, discErr := ch.client.DiscoverPhones(discCtx, ch.state)
						degraded := discErr != nil && normalizeDegradedPhoneDiscovery(discErr, ch.state.Continuation, &discovery)
						if discErr == nil || degraded {
							ch.phoneDiscoveryDegraded = degraded
							if degraded {
								logGSAAuthFailure(discCtx, "native_login_phone_discovery_fallback", accountID, discErr)
							}
							if applyTrustedPhoneDiscovery(ch, discovery, discErr) {
								if recordErr := s.RecordTrustedPhonesFromDiscovery(discCtx, ch.account, "native", discovery.Phones); recordErr != nil {
									slog.DebugContext(discCtx, "trusted_phone_snapshot_failed", "account_id", accountID, "source", "native")
								}
							}
							if discErr == nil || discovery.TrustedDeviceCount > 0 {
								ch.trustedDeviceCount = discovery.TrustedDeviceCount
							}
							if discErr == nil || discovery.NoTrustedDevices {
								ch.noTrustedDevices = discovery.NoTrustedDevices
							}
							if discErr == nil || len(discovery.TrustedDeviceNames) > 0 {
								ch.trustedDeviceNames = slices.Clone(discovery.TrustedDeviceNames)
							}
							ch.localCodeEligible = ch.localCodeEligible && !ch.noTrustedDevices && ch.state.Continuation == "trustedDeviceSecondaryAuth"
							if discovery.AutoSent {
								ch.method, ch.phoneID = applenative.MethodSMS, discovery.DefaultID
								ch.requestAfter = s.now().Add(codeCooldown)
							} else if ch.noTrustedDevices {
								ch.method = applenative.MethodSMS
								if len(ch.phones) == 1 {
									ch.phoneID = ch.phones[0].ID
								}
							}
							refreshed := ch.result()
							if _, ok := s.repo.(challengeRepository); ok {
								_ = s.UpdateChallengeVerification(ctx, row.ChallengeID, adminID, refreshed)
							}
							result = refreshed
						} else {
							ch.phoneDiscoveryDegraded = true
							logGSAAuthFailure(discCtx, "native_login_phone_discovery_fallback", accountID, discErr)
							if isTerminalPhoneDiscoveryError(discErr) {
								if stopLifetime != nil {
									stopLifetime()
								}
								discCancel()
								s.releaseNativeChallenge(ch)
								return discErr
							}
						}
						if stopLifetime != nil {
							stopLifetime()
						}
						discCancel()
					}
					s.releaseNativeChallenge(ch)
					return nil
				}
			}
			return verifyErr
		}
		if continued.Status == "verification_required" && continued.ChallengeID != "" {
			result = continued
			return nil
		}
		if consumeErr := s.consumePublishedChallenge(ctx, accountID, row.ChallengeID); consumeErr != nil {
			return consumeErr
		}
		continued.AutoVerified = true
		continued.VerificationOwner = "local_virtual_device"
		if options.SyncDeviceRegistration {
			s.syncExistingAPSDeviceAfterNativeLogin(ctx, accountID, &continued)
		}
		if continued.Status == "authenticated" {
			_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
		}
		result = continued
		return nil
	})
	if err != nil {
		return NativeAuthResult{}, err
	}
	return result, err
}

func (s *Service) startNativeLogin(ctx context.Context, accountID, adminID int64, password []byte, purpose string, deviceNames ...string) (NativeAuthResult, error) {
	return s.startNativeLoginWithID(ctx, accountID, adminID, password, uuid.NewString(), purpose, deviceNames...)
}

func (s *Service) startNativeLoginWithID(ctx context.Context, accountID, adminID int64, password []byte, challengeID, purpose string, deviceNames ...string) (NativeAuthResult, error) {
	var result NativeAuthResult
	ctx = withEgressObservation(ctx)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	err := s.withNativeAuthOperation(ctx, accountID, func(ctx context.Context) (operationErr error) {
		if !s.nativeProviderConfigured() || (s.headers == nil && s.sidecar == nil) {
			return ErrAnisetteNotConfigured
		}
		if adminID < 1 || len(password) == 0 || len(password) > 1024 {
			return applenative.ErrInvalidCredentials
		}
		account, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(account, account) {
			return ErrAccountUnavailable
		}
		var (
			ch              *nativeChallenge
			deferredRiskErr error
		)
		ctx, finish, err := s.guardEgress(ctx, account)
		if err != nil {
			return err
		}
		defer func() {
			egressErr := operationErr
			if egressErr == nil {
				if deferredRiskErr != nil {
					egressErr = deferredRiskErr
				} else if ch != nil && ch.deferredRiskErr != nil {
					egressErr = ch.deferredRiskErr
				}
			}
			finish(egressErr)
		}()
		if err := s.ensureSidecarDeviceProvisioned(ctx, account, adminID, true); err != nil {
			return err
		}
		s.removeChallenge(accountID)
		transport, err := s.familyTransport(account)
		if err != nil {
			return err
		}
		// 池化 transport 由 Service 的 LRU 池统一管理空闲连接，挑战结束时不得误关；
		// 挑战专属的单次使用克隆体由 ch.client.Close() 经 egressObservedTransport 关闭。
		var stopTransport func()
		if !s.isPooledFamilyTransport(transport) {
			stopTransport = transport.CloseIdleConnections
		}
		ch = &nativeChallenge{id: challengeID, adminID: adminID, account: account,
			transport: observeEgressTransport(s.familyHTTPTransport(transport), true), stopTransport: stopTransport, onboarding: purpose == "device_onboard",
			initializing: true, expiresAt: s.now().Add(challengeTTL)}
		keepCalled := false
		if err := s.lockFamilyAccount(ctx, accountID, func() error {
			if err := s.checkFamilyAccount(ctx, account); err != nil {
				return err
			}
			keepCalled = true
			return s.keepChallenge(ch, true)
		}); err != nil {
			if !keepCalled {
				ch.dispose()
			}
			return err
		}
		defer s.releaseNativeChallenge(ch)
		defer func() {
			if ch != nil && ch.deferredRiskErr != nil {
				deferredRiskErr = ch.deferredRiskErr
			}
		}()
		retained := false
		defer func() {
			if !retained {
				s.removeNativeChallenge(accountID, ch.id)
			}
		}()
		ctx, stopChallenge := ch.operationContext(ctx)
		defer stopChallenge()
		identity, headers, err := s.ensureDevice(ctx, account, ch.transport)
		if err != nil {
			return err
		}
		if err := s.lockFamilyAccount(ctx, accountID, func() error {
			device, err := s.repo.GetNativeDevice(ctx, accountID)
			if err != nil {
				return err
			}
			storedIdentity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(storedIdentity, identity) {
				return store.ErrNativeAccountChanged
			}
			ch.deviceCipher = device.DeviceCiphertext
			ch.deviceIDHash, ch.deviceProvider, ch.deviceHadAPS = device.DeviceIDHash, device.Provider, device.HasAPSCredential
			return s.checkNativeAuthSource(ctx, ch)
		}); err != nil {
			return err
		}
		region := s.resolveAccountNativeRegion(ctx, accountID)
		ch.region = region
		// Keep the push identity stable while anisette OTP headers are refreshed.
		ch.pushToken, err = s.apsPushToken(ctx, accountID, identity.APSTokenB64)
		if err != nil {
			return err
		}
		var headerMu sync.Mutex
		initialHeaders := maps.Clone(headers)
		fetchedAt := s.now()
		headerSource := func(callCtx context.Context) (map[string]string, error) {
			if err := s.withNativeAuthSource(callCtx, ch, func() error { return nil }); err != nil {
				return nil, err
			}
			preserveRemotePersona := ch.deviceProvider != "sidecar_adi" && (ch.deviceProvider == "remote_v3" || identity.AdiPBB64 != "")
			// 仅消费一次 ensureDevice 铸造的初始新鲜头并立即销毁，绝不跨请求缓存或复用任何 X-Apple-I-MD OTP。
			headerMu.Lock()
			var initial map[string]string
			if len(initialHeaders) > 0 {
				if s.now().Sub(fetchedAt) < 45*time.Second {
					initial = initialHeaders
				}
				initialHeaders = nil
			}
			headerMu.Unlock()
			if len(initial) > 0 {
				return s.accountDeviceHeadersMode(context.WithValue(callCtx, nativeRegionContextKey{}, region), accountID, identity, initial, preserveRemotePersona), nil
			}
			fresh, err := s.resolveAnisetteHeaders(callCtx, accountID, identity, ch.pushToken, ch.transport)
			if err != nil {
				return nil, err
			}
			return s.accountDeviceHeadersMode(context.WithValue(callCtx, nativeRegionContextKey{}, region), accountID, identity, maps.Clone(fresh), preserveRemotePersona), nil
		}
		ch.client = applenative.NewGSAClient(ch.transport, s.cfg.NativeTimeout, headerSource)
		ch.client.SetPushToken(ch.pushToken)
		if err := s.restoreNativeCookies(ctx, account, ch.client); err != nil {
			return err
		}
		ch.state, err = ch.client.Login(ctx, accountAppleLoginID(account), password)
		if errors.Is(err, applenative.ErrAccountRepairRequired) {
			if repairBridge := s.accountRepairBridge(); repairBridge != nil {
				res, bridgeErr := repairBridge.BridgeStartAccountRepair(ctx, adminID, accountID, string(password), false, false, region, "")
				if bridgeErr != nil {
					slog.WarnContext(ctx, "apple_native_web_repair_start_failed", "account_id", accountID, "stage", "pre_gsa", "error", bridgeErr.Error())
				} else {
					if res.Status == "two_factor_required" && res.ChallengeID != "" {
						if s.cipher != nil {
							ch.passwordBox, err = s.cipher.EncryptNativeChallengePassword(ch.passwordBinding(), password)
							if err != nil {
								return err
							}
						}
						ch.webRepairChallengeID = res.ChallengeID
						ch.webRepairPreGSA = true
						s.applyWebVerificationToChallenge(ch, res.Verification, true)
						if err := s.registerRetainedChallenge(ctx, ch, accountID, adminID, purpose, deviceNames...); err != nil {
							return err
						}
						retained = true
						result = ch.result()
						return nil
					}
					ch.state, err = ch.client.Login(ctx, accountAppleLoginID(account), password)
				}
			}
		}
		if err != nil {
			if errors.Is(err, applenative.ErrAccountLocked) {
				s.RecordAccountRiskOutcome(ctx, account, "", err)
			}
			return err
		}
		if s.cipher != nil {
			ch.passwordBox, err = s.cipher.EncryptNativeChallengePassword(ch.passwordBinding(), password)
			if err != nil {
				return err
			}
		}
		if ch.state.Continuation == "" {
			result, err = s.finishNativeLogin(ctx, ch)
			if err == nil && result.Status == "verification_required" && result.ChallengeID != "" {
				if regErr := s.registerRetainedChallenge(ctx, ch, accountID, adminID, purpose, deviceNames...); regErr != nil {
					return regErr
				}
				retained = true
				result = ch.result()
			}
			return err
		}
		if err := s.populateChallengePhonesFromGSA(ctx, ch); err != nil {
			return err
		}
		if err := s.registerRetainedChallenge(ctx, ch, accountID, adminID, purpose, deviceNames...); err != nil {
			return err
		}
		retained = true
		result = ch.result()
		return nil
	})
	return result, err
}

func webMethodToNative(method string) string {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "device", applenative.MethodTrustedDevice:
		return applenative.MethodTrustedDevice
	case applenative.MethodSMS:
		return applenative.MethodSMS
	default:
		return strings.TrimSpace(method)
	}
}

func nativeMethodToWeb(method string) string {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case applenative.MethodTrustedDevice, "device":
		return "device"
	case applenative.MethodSMS:
		return applenative.MethodSMS
	default:
		return strings.TrimSpace(method)
	}
}

func mapWebRepairBridgeError(err error) error {
	if errors.Is(err, hmesync.ErrVerificationInvalid) {
		return applenative.ErrVerificationCode
	}
	return err
}

func (s *Service) applyWebVerificationToChallenge(ch *nativeChallenge, v *hmesync.WebVerificationInfo, resetLists bool) {
	if ch == nil || v == nil {
		return
	}
	if method := webMethodToNative(v.Method); method != "" {
		ch.method = method
	}
	phoneID := v.SelectedPhoneID
	if phoneID == 0 {
		phoneID = v.PhoneID
	}
	rawPhones := v.TrustedPhones
	if len(rawPhones) == 0 {
		rawPhones = v.Phones
	}
	phones := make([]applenative.TrustedPhone, 0, len(rawPhones))
	for _, p := range rawPhones {
		phones = append(phones, applenative.TrustedPhone{
			ID:            int(p.ID),
			Label:         p.Label,
			Number:        p.Number,
			LastTwoDigits: p.LastTwoDigits,
		})
	}
	if len(phones) > 0 {
		recordCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := s.RecordTrustedPhonesFromDiscovery(recordCtx, ch.account, "web", phones); err != nil {
			slog.DebugContext(recordCtx, "trusted_phone_snapshot_failed", "account_id", ch.account.ID, "source", "web")
		}
		cancel()
	}
	if resetLists {
		ch.phoneID = int(phoneID)
		ch.phones = phones
		ch.trustedDeviceCount = v.TrustedDeviceCount
		ch.noTrustedDevices = v.NoTrustedDevices
		ch.trustedDeviceNames = slices.Clone(v.TrustedDeviceNames)
		ch.localCodeEligible = v.LocalCodeEligible
		ch.requestAfter = time.Time{}
		if v.NoTrustedDevices {
			ch.continuation = ""
		} else {
			ch.continuation = "trustedDeviceSecondaryAuth"
		}
		if ch.method == "" {
			switch {
			case !v.NoTrustedDevices:
				ch.method = applenative.MethodTrustedDevice
			case len(ch.phones) > 0:
				ch.method = applenative.MethodSMS
				if ch.phoneID == 0 && len(ch.phones) == 1 {
					ch.phoneID = ch.phones[0].ID
				}
			}
		}
	} else {
		if phoneID != 0 {
			ch.phoneID = int(phoneID)
		}
		if len(phones) > 0 {
			ch.phones = phones
		}
		if v.TrustedDeviceCount > 0 || v.NoTrustedDevices {
			ch.trustedDeviceCount = v.TrustedDeviceCount
			ch.noTrustedDevices = v.NoTrustedDevices
		}
		if len(v.TrustedDeviceNames) > 0 {
			ch.trustedDeviceNames = slices.Clone(v.TrustedDeviceNames)
		}
		if v.LocalCodeEligible {
			ch.localCodeEligible = true
		}
	}
	if v.RequestAfter != nil && !v.RequestAfter.IsZero() {
		ch.requestAfter = *v.RequestAfter
	} else if v.Sent {
		ch.requestAfter = s.now().Add(codeCooldown)
	}
}

type smsCodeWithDiscoverySender interface {
	SendSMSCodeWithDiscovery(context.Context, *applenative.GSALogin, int) (applenative.PhoneDiscovery, error)
}

func sendSMSCodeWithOptionalDiscovery(
	ctx context.Context,
	client any,
	fallback func(context.Context, *applenative.GSALogin, string, int) error,
	state *applenative.GSALogin,
	phoneID int,
) (applenative.PhoneDiscovery, error) {
	if sender, ok := client.(smsCodeWithDiscoverySender); ok {
		return sender.SendSMSCodeWithDiscovery(ctx, state, phoneID)
	}
	return applenative.PhoneDiscovery{}, fallback(ctx, state, applenative.MethodSMS, phoneID)
}

func phoneListContainsID(phones []applenative.TrustedPhone, phoneID int) bool {
	return phoneID > 0 && slices.ContainsFunc(phones, func(phone applenative.TrustedPhone) bool {
		return phone.ID == phoneID
	})
}

func reconcileSMSDiscoveryPhoneID(requestedPhoneID int, discovery applenative.PhoneDiscovery) int {
	if len(discovery.Phones) == 0 {
		return requestedPhoneID
	}
	if phoneListContainsID(discovery.Phones, requestedPhoneID) {
		return requestedPhoneID
	}
	if phoneListContainsID(discovery.Phones, discovery.DefaultID) {
		return discovery.DefaultID
	}
	if len(discovery.Phones) == 1 {
		return discovery.Phones[0].ID
	}
	for _, phone := range discovery.Phones {
		if phone.ID > 0 {
			return phone.ID
		}
	}
	return requestedPhoneID
}

func normalizeDegradedPhoneDiscovery(err error, continuation string, discovery *applenative.PhoneDiscovery) bool {
	if err == nil {
		return true
	}
	if discovery != nil && discovery.AutoSent {
		return false
	}
	if applenative.IsPhoneDiscoveryUnavailableError(err) {
		switch continuation {
		case "secondaryAuth":
			if discovery != nil {
				discovery.AutoSent = false
				discovery.NoTrustedDevices = true
				if len(discovery.Phones) == 0 {
					discovery.Phones = []applenative.TrustedPhone{{
						ID:    1,
						Label: "SMS Phone #1",
					}}
					discovery.DefaultID = 1
				} else if len(discovery.Phones) == 1 && !phoneListContainsID(discovery.Phones, discovery.DefaultID) {
					discovery.DefaultID = discovery.Phones[0].ID
				}
			}
			return true
		case "trustedDeviceSecondaryAuth":
			if discovery != nil {
				discovery.AutoSent = false
				if len(discovery.Phones) == 1 && !phoneListContainsID(discovery.Phones, discovery.DefaultID) {
					discovery.DefaultID = discovery.Phones[0].ID
				}
			}
			return true
		default:
			return false
		}
	}
	return errors.Is(err, applenative.ErrUpstreamService) && continuation == "trustedDeviceSecondaryAuth"
}

func (s *Service) populateChallengePhonesFromGSA(ctx context.Context, ch *nativeChallenge) error {
	accountID := ch.account.ID
	discovery, err := ch.client.DiscoverPhones(ctx, ch.state)
	if err != nil && !normalizeDegradedPhoneDiscovery(err, ch.state.Continuation, &discovery) {
		return err
	}
	if err != nil {
		ch.phoneDiscoveryDegraded = true
		logGSAAuthFailure(ctx, "native_phone_discovery", accountID, err)
		slog.WarnContext(ctx, "native_phone_discovery", "account_id", accountID,
			"result", "degraded", "error_code", "APPLE_UPSTREAM_ERROR")
	} else {
		ch.phoneDiscoveryDegraded = false
	}
	if applyTrustedPhoneDiscovery(ch, discovery, err) {
		if recordErr := s.RecordTrustedPhonesFromDiscovery(ctx, ch.account, "native", discovery.Phones); recordErr != nil {
			slog.DebugContext(ctx, "trusted_phone_snapshot_failed", "account_id", accountID, "source", "native")
		}
	}
	ch.trustedDeviceCount = discovery.TrustedDeviceCount
	ch.noTrustedDevices = discovery.NoTrustedDevices
	ch.trustedDeviceNames = slices.Clone(discovery.TrustedDeviceNames)
	ch.localCodeEligible = false
	if apsDev, apsErr := s.repo.GetAppleAPSDevice(ctx, accountID); apsErr == nil && apsDev.Enabled && apsDev.DeviceRegistered && apsDev.CertNotAfter.After(s.now()) {
		ch.localCodeEligible = !discovery.NoTrustedDevices && ch.state.Continuation == "trustedDeviceSecondaryAuth"
	}
	ch.phoneID = 0
	if ch.localCodeEligible && !discovery.NoTrustedDevices && ch.state.Continuation == "trustedDeviceSecondaryAuth" {
		ch.method = applenative.MethodTrustedDevice
		if discovery.AutoSent {
			ch.requestAfter = s.now().Add(codeCooldown)
		}
	} else if discovery.AutoSent {
		ch.method, ch.phoneID = applenative.MethodSMS, discovery.DefaultID
		ch.requestAfter = s.now().Add(codeCooldown)
	} else if discovery.NoTrustedDevices {
		if len(ch.phones) > 0 {
			ch.method = applenative.MethodSMS
			if len(ch.phones) == 1 {
				ch.phoneID = discovery.DefaultID
				if ch.phoneID <= 0 {
					ch.phoneID = ch.phones[0].ID
				}
			}
		}
	} else if ch.state.Continuation == "trustedDeviceSecondaryAuth" {
		ch.method = applenative.MethodTrustedDevice
	}
	return nil
}

func applyTrustedPhoneDiscovery(ch *nativeChallenge, discovery applenative.PhoneDiscovery, discoveryErr error) bool {
	if ch == nil {
		return false
	}
	if len(discovery.Phones) > 0 {
		ch.phones = slices.Clone(discovery.Phones)
		return true
	}
	if discoveryErr == nil {
		ch.phones = nil
	}
	return false
}

type trustedPhoneSnapshotRepository interface {
	RecordTrustedPhoneSnapshot(context.Context, domain.TrustedPhoneSnapshot) error
}

func trustedPhoneDialCode(masked string) string {
	value := strings.TrimSpace(masked)
	if !strings.HasPrefix(value, "+") {
		return "unknown"
	}
	var digits strings.Builder
	for _, r := range value[1:] {
		if r < '0' || r > '9' {
			break
		}
		digits.WriteRune(r)
		if digits.Len() == 3 {
			break
		}
	}
	prefix := digits.String()
	known := map[string]struct{}{
		"1": {}, "7": {}, "20": {}, "27": {}, "30": {}, "31": {}, "32": {}, "33": {}, "34": {}, "36": {}, "39": {}, "40": {}, "41": {}, "43": {}, "44": {}, "45": {}, "46": {}, "47": {}, "48": {}, "49": {},
		"51": {}, "52": {}, "53": {}, "54": {}, "55": {}, "56": {}, "57": {}, "58": {}, "60": {}, "61": {}, "62": {}, "63": {}, "64": {}, "65": {}, "66": {}, "81": {}, "82": {}, "84": {}, "86": {}, "90": {}, "91": {}, "92": {}, "93": {}, "94": {}, "95": {}, "98": {},
		"211": {}, "212": {}, "213": {}, "216": {}, "218": {}, "220": {}, "221": {}, "222": {}, "223": {}, "224": {}, "225": {}, "226": {}, "227": {}, "228": {}, "229": {}, "230": {}, "231": {}, "232": {}, "233": {}, "234": {}, "235": {}, "236": {}, "237": {}, "238": {}, "239": {}, "240": {}, "241": {}, "242": {}, "243": {}, "244": {}, "245": {}, "246": {}, "248": {}, "249": {}, "250": {}, "251": {}, "252": {}, "253": {}, "254": {}, "255": {}, "256": {}, "257": {}, "258": {}, "260": {}, "261": {}, "262": {}, "263": {}, "264": {}, "265": {}, "266": {}, "267": {}, "268": {}, "269": {}, "290": {}, "291": {}, "297": {}, "298": {}, "299": {},
		"350": {}, "351": {}, "352": {}, "353": {}, "354": {}, "355": {}, "356": {}, "357": {}, "358": {}, "359": {}, "370": {}, "371": {}, "372": {}, "373": {}, "374": {}, "375": {}, "376": {}, "377": {}, "378": {}, "380": {}, "381": {}, "382": {}, "383": {}, "385": {}, "386": {}, "387": {}, "389": {},
		"420": {}, "421": {}, "423": {}, "500": {}, "501": {}, "502": {}, "503": {}, "504": {}, "505": {}, "506": {}, "507": {}, "508": {}, "509": {}, "590": {}, "591": {}, "592": {}, "593": {}, "594": {}, "595": {}, "596": {}, "597": {}, "598": {}, "599": {},
		"670": {}, "672": {}, "673": {}, "674": {}, "675": {}, "676": {}, "677": {}, "678": {}, "679": {}, "680": {}, "681": {}, "682": {}, "683": {}, "685": {}, "686": {}, "687": {}, "688": {}, "689": {}, "690": {}, "691": {}, "692": {},
		"850": {}, "852": {}, "853": {}, "855": {}, "856": {}, "880": {}, "886": {}, "960": {}, "961": {}, "962": {}, "963": {}, "964": {}, "965": {}, "966": {}, "967": {}, "968": {}, "970": {}, "971": {}, "972": {}, "973": {}, "974": {}, "975": {}, "976": {}, "977": {}, "992": {}, "993": {}, "994": {}, "995": {}, "996": {}, "998": {},
	}
	for n := min(3, len(prefix)); n > 0; n-- {
		if _, ok := known[prefix[:n]]; ok {
			return "+" + prefix[:n]
		}
	}
	return "unknown"
}

func normalizeTrustedPhoneMask(value string) string {
	var out strings.Builder
	space := false
	for _, r := range strings.TrimSpace(value) {
		switch {
		case r >= '0' && r <= '9' || r == '+':
			if space && out.Len() > 0 {
				out.WriteByte(' ')
			}
			space = false
			out.WriteRune(r)
		case r == '*' || r == '•' || r == 'x' || r == 'X' || r == '●' || r == '·':
			if space && out.Len() > 0 {
				out.WriteByte(' ')
			}
			space = false
			out.WriteByte('*')
		default:
			space = true
		}
	}
	return strings.TrimSpace(out.String())
}

func trustedPhoneLastDigits(masked, fallback string) string {
	var tail []byte
	for i := len(masked) - 1; i >= 0; i-- {
		if masked[i] >= '0' && masked[i] <= '9' {
			tail = append([]byte{masked[i]}, tail...)
			if len(tail) == 4 {
				break
			}
			continue
		}
		if len(tail) > 0 && masked[i] != ' ' && masked[i] != '-' && masked[i] != ')' {
			break
		}
	}
	if len(tail) >= 2 {
		return string(tail)
	}
	fallback = strings.TrimSpace(fallback)
	if len(fallback) >= 2 && len(fallback) <= 4 {
		for _, r := range fallback {
			if r < '0' || r > '9' {
				return ""
			}
		}
		return fallback
	}
	return ""
}

// RecordTrustedPhonesFromDiscovery stores only masked metadata already present
// in an existing Apple response. It performs no discovery request of its own.
func (s *Service) RecordTrustedPhonesFromDiscovery(ctx context.Context, account domain.Account, source string, phones []applenative.TrustedPhone) error {
	repo, ok := s.repo.(trustedPhoneSnapshotRepository)
	if !ok || s.cipher == nil || account.ID <= 0 || len(phones) == 0 {
		return nil
	}
	key, err := s.cipher.KeyBindingFingerprint(secure.PrimaryKeyID)
	if err != nil {
		key, err = s.cipher.KeyBindingFingerprint(s.cipher.ActiveKeyID())
		if err != nil {
			return err
		}
	}
	observations := make([]domain.TrustedPhoneObservation, 0, len(phones))
	seen := make(map[string]struct{}, len(phones))
	for _, phone := range phones {
		masked := strings.TrimSpace(phone.Number)
		normalized := normalizeTrustedPhoneMask(masked)
		lastDigits := trustedPhoneLastDigits(normalized, phone.LastTwoDigits)
		if masked == "" || normalized == "" || lastDigits == "" || !strings.Contains(normalized, "*") {
			continue
		}
		dialCode := trustedPhoneDialCode(normalized)
		mac := hmac.New(sha256.New, key[:])
		_, _ = mac.Write([]byte("trusted-phone/v1\x00" + dialCode + "\x00" + lastDigits))
		fingerprint := "v1:" + hex.EncodeToString(mac.Sum(nil))
		if _, duplicate := seen[fingerprint]; duplicate {
			continue
		}
		seen[fingerprint] = struct{}{}
		observations = append(observations, domain.TrustedPhoneObservation{
			Fingerprint: fingerprint, DialCode: dialCode, LastDigits: lastDigits,
			MaskedSample: masked, MaskedNormalized: normalized,
		})
	}
	if len(observations) == 0 {
		return nil
	}
	return repo.RecordTrustedPhoneSnapshot(ctx, domain.TrustedPhoneSnapshot{
		AccountID: account.ID, AccountIdentity: account.LoginID(), Source: source,
		Phones: observations, ObservedAt: s.clock(),
	})
}

func (s *Service) registerRetainedChallenge(ctx context.Context, ch *nativeChallenge, accountID, adminID int64, purpose string, deviceNames ...string) error {
	return s.withNativeAuthSource(ctx, ch, func() error {
		if _, ok := s.repo.(challengeRepository); ok {
			if _, err := s.RegisterSystemChallenge(ctx, ch.id, accountID, adminID, purpose, ch.method, ch.expiresAt, deviceNames...); err != nil {
				return err
			}
			if err := s.UpdateChallengeVerification(ctx, ch.id, adminID, ch.result()); err != nil {
				return err
			}
		}
		s.challengeMu.Lock()
		if ch.state != nil && ch.state.Continuation != "" {
			ch.continuation = ch.state.Continuation
		}
		ch.initializing = false
		s.challengeMu.Unlock()
		return nil
	})
}

func (s *Service) RequestNativeCode(ctx context.Context, accountID, adminID int64, id, method string, phoneID int) (NativeAuthResult, error) {
	defer s.beginForegroundAuth()()
	var result NativeAuthResult
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		result, err = s.requestNativeCode(ctx, accountID, adminID, id, method, phoneID)
		return err
	})
	return result, err
}

func (s *Service) requestNativeCode(ctx context.Context, accountID, adminID int64, id, method string, phoneID int) (NativeAuthResult, error) {
	var result NativeAuthResult
	ctx = withEgressObservation(ctx)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := s.withNativeAuthOperation(ctx, accountID, func(ctx context.Context) (operationErr error) {
		ch, err := s.checkedChallenge(ctx, accountID, adminID, id)
		if err != nil {
			return err
		}
		defer s.releaseNativeChallenge(ch)
		ctx, cancelChallenge := ch.operationContext(ctx)
		defer cancelChallenge()
		if ch.authCompleted != nil {
			return ErrChallengeExpired
		}
		phoneID = ch.resolvePhoneID(method, phoneID)
		if err := ch.validateMethod(method, phoneID); err != nil {
			return err
		}
		if ch.webRepairTermsPending {
			return s.withNativeAuthSource(ctx, ch, func() error {
				ch.method, ch.phoneID = method, phoneID
				result = ch.result()
				return s.UpdateChallengeVerification(ctx, id, adminID, result)
			})
		}
		if ch.webRepairChallengeID != "" {
			now := s.now()
			if now.Before(ch.requestAfter) {
				return &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: ch.requestAfter.Sub(now)}
			}
			repairBridge := s.accountRepairBridge()
			if repairBridge == nil {
				return ErrICloudMailBridgeRequired
			}
			ctx, finish, err := s.guardEgress(ctx, ch.account)
			if err != nil {
				return err
			}
			defer func() { finish(operationErr) }()
			res, bridgeErr := repairBridge.BridgeVerifyAccountRepair(ctx, adminID, accountID, ch.webRepairChallengeID, "request_code", "", nativeMethodToWeb(method), int64(phoneID), "")
			if bridgeErr != nil {
				if ch.lifetime.Err() != nil {
					return ErrChallengeExpired
				}
				mapped := mapWebRepairBridgeError(bridgeErr)
				logGSAAuthFailure(ctx, "apple_native_web_repair_code_request", accountID, mapped)
				return mapped
			}
			return s.withNativeAuthSource(ctx, ch, func() error {
				ch.method, ch.phoneID, ch.requestAfter = method, phoneID, s.now().Add(codeCooldown)
				s.applyWebVerificationToChallenge(ch, res.Verification, false)
				ch.method, ch.phoneID = method, phoneID
				result = ch.result()
				return s.UpdateChallengeVerification(ctx, id, adminID, result)
			})
		}
		if method == applenative.MethodTrustedDevice && ch.localCodeEligible {
			return s.withNativeAuthSource(ctx, ch, func() error {
				ch.method, ch.phoneID = method, 0
				result = ch.result()
				return s.UpdateChallengeVerification(ctx, id, adminID, result)
			})
		}
		now := s.now()
		if now.Before(ch.requestAfter) {
			return &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: ch.requestAfter.Sub(now)}
		}
		ctx, finish, err := s.guardEgress(ctx, ch.account)
		if err != nil {
			return err
		}
		defer func() { finish(operationErr) }()
		prevRequestAfter := ch.requestAfter
		var (
			smsDiscovery applenative.PhoneDiscovery
			sendErr      error
		)
		if method == applenative.MethodSMS {
			smsDiscovery, sendErr = sendSMSCodeWithOptionalDiscovery(ctx, ch.client, ch.client.SendCode, ch.state, phoneID)
		} else {
			sendErr = ch.client.SendCode(ctx, ch.state, method, phoneID)
		}
		if sendErr != nil {
			if ch.lifetime.Err() != nil {
				return ErrChallengeExpired
			}
			logGSAAuthFailure(ctx, "apple_native_code_request", accountID, sendErr)
			_ = s.withNativeAuthSource(ctx, ch, func() error {
				if deterministicCodeRequestFailure(sendErr) {
					ch.requestAfter = prevRequestAfter
				}
				sendErr = s.applyCodeRetry(ch, sendErr)
				return nil
			})
			return sendErr
		}
		return s.withNativeAuthSource(ctx, ch, func() error {
			if method == applenative.MethodSMS && len(smsDiscovery.Phones) > 0 {
				ch.phones = slices.Clone(smsDiscovery.Phones)
				ch.phoneDiscoveryDegraded = false
				phoneID = reconcileSMSDiscoveryPhoneID(phoneID, smsDiscovery)
				if recordErr := s.RecordTrustedPhonesFromDiscovery(ctx, ch.account, "native", smsDiscovery.Phones); recordErr != nil {
					slog.DebugContext(ctx, "trusted_phone_snapshot_failed", "account_id", accountID, "source", "native")
				}
			}
			ch.method, ch.phoneID, ch.requestAfter = method, phoneID, s.now().Add(codeCooldown)
			result = ch.result()
			return s.UpdateChallengeVerification(ctx, id, adminID, result)
		})
	})
	return result, err
}

func (s *Service) VerifyNativeCode(ctx context.Context, accountID, adminID int64, id, code string, methodOverride *string, phoneOverride *int, syncDeviceOverride ...bool) (NativeAuthResult, error) {
	defer s.beginForegroundAuth()()
	var result NativeAuthResult
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var onboard *challengeSummary
		if repo, ok := s.repo.(challengeRepository); ok {
			row, lookupErr := repo.GetAuthChallenge(ctx, id)
			if lookupErr == nil && row.Purpose == "device_onboard" {
				_, summary, bindErr := s.registeredChallenge(ctx, id, adminID)
				if bindErr != nil {
					return bindErr
				}
				onboard = &summary
			} else if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
				return lookupErr
			}
		}
		if onboard != nil {
			ctx = context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
		}
		syncRequested := s.isChallengeSyncDeviceRegistration(accountID, id)
		if len(syncDeviceOverride) > 0 && syncDeviceOverride[0] {
			syncRequested = true
		}
		var err error
		result, err = s.verifyNativeCode(ctx, accountID, adminID, id, code, methodOverride, phoneOverride)
		if err == nil && result.Status == "verification_required" && result.ChallengeID != "" {
			return nil
		}
		if err == nil && onboard != nil {
			row, lookupErr := s.repo.(challengeRepository).GetAuthChallenge(ctx, id)
			if lookupErr != nil {
				return lookupErr
			}
			_, err = s.finishDeviceOnboardWithWarning(ctx, accountID, adminID, onboard.DeviceName, result.MailboxBootstrapWarning, row.DeviceGeneration)
		}
		if err == nil {
			err = s.consumePublishedChallenge(ctx, accountID, id)
		}
		if err == nil && onboard != nil {
			err = s.withAccountLock(ctx, accountID, func() error { s.removeChallenge(accountID); return nil })
		}
		if err == nil && onboard == nil && syncRequested && result.Status == "authenticated" {
			s.syncExistingAPSDeviceAfterNativeLogin(ctx, accountID, &result)
		}
		if err == nil && onboard == nil && result.Status == "authenticated" {
			_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
		}
		return err
	})
	return result, err
}

func (s *Service) verifyNativeCode(ctx context.Context, accountID, adminID int64, id, code string, methodOverride *string, phoneOverride *int) (NativeAuthResult, error) {
	var result NativeAuthResult
	ctx = withEgressObservation(ctx)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	err := s.withNativeAuthOperation(ctx, accountID, func(opCtx context.Context) (operationErr error) {
		ch, err := s.checkedChallenge(opCtx, accountID, adminID, id)
		if err != nil {
			return err
		}
		defer s.releaseNativeChallenge(ch)
		ctx, cancelChallenge := ch.operationContext(opCtx)
		defer cancelChallenge()
		if ch.onboarding {
			ctx = context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
		}
		if ch.authCompleted != nil {
			session, err := s.repo.GetNativeSession(ctx, accountID)
			if err != nil || session.Status != "authenticated" || session.SessionCiphertext != ch.authCiphertext {
				return ErrChallengeExpired
			}
			result = *ch.authCompleted
			return nil
		}
		if now := s.now(); now.Before(ch.verifyAfter) {
			return &applenative.RetryError{Kind: applenative.ErrRateLimited, After: ch.verifyAfter.Sub(now)}
		}
		method, phoneID := ch.method, ch.phoneID
		if methodOverride != nil && method != *methodOverride {
			method, phoneID = *methodOverride, 0
		}
		if phoneOverride != nil {
			phoneID = *phoneOverride
		}
		if method == "" && methodOverride == nil {
			return ErrPhoneSelection
		}
		phoneID = ch.resolvePhoneID(method, phoneID)
		if err := ch.validateMethod(method, phoneID); err != nil {
			return err
		}
		ctx, finish, err := s.guardEgress(ctx, ch.account)
		if err != nil {
			return err
		}
		defer func() {
			egressErr := operationErr
			if egressErr == nil && ch != nil && ch.deferredRiskErr != nil {
				egressErr = ch.deferredRiskErr
			}
			finish(egressErr)
		}()
		if err := s.RecordSubmittedCode(ctx, accountID, code); err != nil {
			return err
		}
		if err := s.withNativeAuthSource(ctx, ch, func() error { return nil }); err != nil {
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
				res, bridgeErr = repairBridge.BridgeVerifyAccountRepair(ctx, adminID, accountID, "", "complete_terms", "", "", 0, "")
			} else {
				res, bridgeErr = repairBridge.BridgeVerifyAccountRepair(ctx, adminID, accountID, ch.webRepairChallengeID, "", code, nativeMethodToWeb(method), int64(phoneID), "")
			}
			if bridgeErr != nil {
				if ch.lifetime.Err() != nil {
					return ErrChallengeExpired
				}
				if res.Status == "web_authenticated_terms_pending" {
					ch.webRepairChallengeID = ""
					ch.webRepairTermsPending = true
				}
				mapped := mapWebRepairBridgeError(bridgeErr)
				logGSAAuthFailure(ctx, "apple_native_web_repair_verify", accountID, mapped)
				if !ch.webRepairTermsPending && errors.Is(mapped, applenative.ErrVerificationCode) {
					ch.invalidCodes++
					if ch.invalidCodes >= maxInvalidCodes {
						s.removeChallenge(accountID)
					}
				}
				return mapped
			}
			if res.Status == "two_factor_required" && res.ChallengeID != "" {
				return s.withNativeAuthSource(ctx, ch, func() error {
					resetLists := ch.webRepairChallengeID != res.ChallengeID
					ch.webRepairChallengeID = res.ChallengeID
					ch.webRepairTermsPending = false
					s.applyWebVerificationToChallenge(ch, res.Verification, resetLists)
					result = ch.result()
					return s.UpdateChallengeVerification(ctx, id, adminID, result)
				})
			}
			wasPreGSA := ch.webRepairPreGSA
			ch.webRepairChallengeID = ""
			ch.webRepairTermsPending = false
			ch.webRepairPreGSA = false
			if wasPreGSA {
				if ch.passwordBox == "" || s.cipher == nil {
					return ErrSavedPasswordUnavailable
				}
				plainPassword, decErr := s.cipher.DecryptNativeChallengePassword(ch.passwordBinding(), ch.passwordBox)
				if decErr != nil {
					return decErr
				}
				ch.state, err = ch.client.Login(ctx, accountAppleLoginID(ch.account), plainPassword)
				clear(plainPassword)
				if err != nil {
					if errors.Is(err, applenative.ErrAccountLocked) {
						s.RecordAccountRiskOutcome(ctx, ch.account, "", err)
					}
					s.removeChallenge(accountID)
					return err
				}
				if ch.state.Continuation != "" {
					if discoverErr := s.populateChallengePhonesFromGSA(ctx, ch); discoverErr != nil {
						s.removeChallenge(accountID)
						return discoverErr
					}
					return s.withNativeAuthSource(ctx, ch, func() error {
						ch.continuation = ch.state.Continuation
						result = ch.result()
						return s.UpdateChallengeVerification(ctx, id, adminID, result)
					})
				}
			}
			result, err = s.finishNativeLogin(ctx, ch)
		} else {
			if err := ch.client.VerifyCode(ctx, ch.state, method, phoneID, code); err != nil {
				if ch.lifetime.Err() != nil {
					return ErrChallengeExpired
				}
				logGSAAuthFailure(ctx, "apple_native_code_verify", accountID, err)
				switch {
				case applenative.IsTwoFactorCodeValidationError(err):
					ch.invalidCodes++
					if ch.invalidCodes >= maxInvalidCodes {
						s.removeChallenge(accountID)
					}
				case errors.Is(err, applenative.ErrNativeSessionExpired):
					s.removeChallenge(accountID)
				case errors.Is(err, applenative.ErrRateLimited):
					var retry *applenative.RetryError
					delay := codeCooldown
					if errors.As(err, &retry) {
						delay = max(delay, retry.After)
					}
					ch.verifyAfter = s.now().Add(delay)
					ch.requestAfter = maxTime(ch.requestAfter, ch.verifyAfter)
				default:
					s.applyCodeRetry(ch, err)
				}
				return err
			}
			result, err = s.finishNativeLogin(ctx, ch)
		}
		if err != nil {
			if ch.lifetime.Err() != nil {
				return ErrChallengeExpired
			}
			logGSAAuthFailure(ctx, "apple_native_login_finish", accountID, err)
			if ch.webRepairTermsPending {
				return err
			}
		}
		if err == nil && result.Status == "verification_required" && result.ChallengeID != "" {
			return nil
		}
		if repo, ok := s.repo.(challengeRepository); err == nil && ok {
			row, loadErr := repo.GetAuthChallenge(ctx, id)
			if loadErr == nil {
				ch.onboarding = row.Purpose == "device_onboard"
			}
		}
		if err == nil && ch.onboarding {
			session, loadErr := s.repo.GetNativeSession(ctx, accountID)
			if loadErr == nil {
				return s.withNativeAuthSource(ctx, ch, func() error {
					ch.authCompleted, ch.authCiphertext = &result, session.SessionCiphertext
					ch.state.Clear()
					ch.passwordBox = ""
					ch.client.Close()
					return nil
				})
			}
			err = loadErr
		}
		// Successful verification is consumed by the caller under the same permit.
		s.retireNativeChallenge(accountID, id, err != nil)
		return err
	})
	return result, err
}
