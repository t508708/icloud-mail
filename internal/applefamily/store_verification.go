package applefamily

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type storeGSA interface {
	Login(context.Context, string, []byte) (*applenative.GSALogin, error)
	DiscoverPhones(context.Context, *applenative.GSALogin) (applenative.PhoneDiscovery, error)
	SendCode(context.Context, *applenative.GSALogin, string, int) error
	VerifyCode(context.Context, *applenative.GSALogin, string, int, string) error
	Close()
}

type storeVerification struct {
	client                 storeGSA
	state                  *applenative.GSALogin
	transport              *http.Transport
	phones                 []applenative.TrustedPhone
	trustedDeviceCount     int
	trustedDeviceNames     []string
	noTrustedDevices       bool
	phoneDiscoveryDegraded bool
	localCodeEligible      bool
	method                 string
	phoneID                int
	autoSentPendingPhone   bool
	requestAfter           time.Time
	deviceReady            bool
	deviceIdentity         domain.NativeDeviceSecrets
}

func (v *storeVerification) dispose() {
	v.closeGSA()
	*v = storeVerification{}
}

func (v *storeVerification) closeGSA() {
	if v.state != nil {
		v.state.Clear()
		v.state = nil
	}
	if v.client != nil {
		v.client.Close()
		v.client = nil
	}
	if v.transport != nil {
		v.transport.CloseIdleConnections()
		v.transport = nil
	}
}

func storeVerificationOwner(method string, localCodeEligible bool) string {
	switch method {
	case applenative.MethodSMS:
		return "sms"
	case applenative.MethodTrustedDevice:
		if localCodeEligible {
			return "local_virtual_device"
		}
		return "external_device"
	default:
		return ""
	}
}

func (ch *storeChallenge) storeVerificationMetadata() NativeAuthResult {
	metadata := NativeAuthResult{
		Method:             applenative.MethodTrustedDevice,
		TrustedPhones:      []applenative.TrustedPhone{},
		TrustedDeviceNames: []string{},
		VerificationOwner:  "external_device",
	}
	if ch.verification == nil {
		return metadata
	}
	v := ch.verification
	metadata.Method = v.method
	metadata.TrustedPhones = slices.Clone(v.phones)
	metadata.VerificationOwner = storeVerificationOwner(v.method, v.localCodeEligible)
	metadata.LocalCodeEligible = v.localCodeEligible
	metadata.TrustedDeviceCount = v.trustedDeviceCount
	metadata.NoTrustedDevices = v.noTrustedDevices
	metadata.TrustedDeviceNames = slices.Clone(v.trustedDeviceNames)
	metadata.PhoneDiscoveryDegraded = v.phoneDiscoveryDegraded
	if metadata.TrustedPhones == nil {
		metadata.TrustedPhones = []applenative.TrustedPhone{}
	}
	if metadata.TrustedDeviceNames == nil {
		metadata.TrustedDeviceNames = []string{}
	}
	if v.phoneID > 0 {
		metadata.SelectedPhoneID = new(v.phoneID)
	}
	if !v.requestAfter.IsZero() {
		metadata.RequestAfter = timePointer(v.requestAfter)
	}
	return metadata
}

func (ch *storeChallenge) publicChallenge(authAttempts int) *StoreChallenge {
	return &StoreChallenge{
		NativeAuthResult: ch.storeVerificationMetadata(),
		Status:           "two_factor_required",
		ID:               ch.id,
		ExpiresAt:        ch.expires,
		AuthAttempts:     authAttempts,
	}
}

func (ch *storeChallenge) storeVerificationMethod(methodOverride *string, phoneOverride *int) (string, int, error) {
	method, phoneID := applenative.MethodTrustedDevice, 0
	if ch.verification != nil {
		method, phoneID = ch.verification.method, ch.verification.phoneID
	}
	if methodOverride != nil && method != *methodOverride {
		method, phoneID = *methodOverride, 0
	}
	if phoneOverride != nil {
		phoneID = *phoneOverride
	}
	if ch.gsaVerified {
		if method != ch.verifiedMethod || phoneID != ch.verifiedPhoneID {
			return "", 0, ErrVerificationMethod
		}
		return method, phoneID, nil
	}
	if ch.verification == nil || ch.verification.client == nil {
		if method != applenative.MethodTrustedDevice || phoneID != 0 {
			return "", 0, ErrVerificationMethod
		}
		return method, phoneID, nil
	}
	if err := ch.verification.validateMethod(method, phoneID); err != nil {
		return "", 0, err
	}
	if method == applenative.MethodSMS {
		if ch.verification.autoSentPendingPhone {
			// 201 自动发码未带 DefaultID 时允许调用方从本次已发现的可信号码中确认收码目标
			// （上方 validateMethod 已验证 phoneID 属于当前 phones 列表）。
			return method, phoneID, nil
		}
		if ch.verification.method != method || ch.verification.phoneID != phoneID {
			return "", 0, ErrPhoneSelection
		}
	}
	return method, phoneID, nil
}

func (v *storeVerification) validateMethod(method string, phoneID int) error {
	switch method {
	case applenative.MethodSMS:
		if phoneID <= 0 || !slices.ContainsFunc(v.phones, func(phone applenative.TrustedPhone) bool { return phone.ID == phoneID }) {
			return ErrPhoneSelection
		}
	case applenative.MethodTrustedDevice:
		if v.noTrustedDevices || phoneID != 0 || v.state == nil || v.state.Continuation != "trustedDeviceSecondaryAuth" {
			return ErrVerificationMethod
		}
	default:
		return ErrVerificationMethod
	}
	return nil
}

func (s *Service) storeLocalVirtualDeviceReady(ctx context.Context, accountID int64) bool {
	return s.sidecar != nil && s.localCodeEligible(ctx, accountID)
}

func (s *Service) restoreStoreGSACookies(ctx context.Context, account domain.Account, client storeGSA) {
	if s == nil || s.cipher == nil || s.repo == nil || client == nil {
		return
	}
	restorer, ok := client.(interface{ RestoreCookies([]domain.NativeCookie) })
	if !ok {
		return
	}
	session, err := s.repo.GetNativeSession(ctx, account.ID)
	if err != nil || session.SessionCiphertext == "" {
		return
	}
	loginID := accountAppleLoginID(account)
	if !strings.EqualFold(session.AppleID, loginID) {
		return
	}
	var secrets domain.NativeSessionSecrets
	switch session.Status {
	case "authenticated", "expired":
		secrets, err = s.cipher.DecryptNativeSession(account.ID, session.SessionCiphertext, loginID)
		if err != nil {
			secrets, err = s.cipher.DecryptNativeCheckpoint(account.ID, session.SessionCiphertext, loginID)
		}
	case "delegate_failed":
		secrets, err = s.cipher.DecryptNativeCheckpoint(account.ID, session.SessionCiphertext, loginID)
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

func (s *Service) prepareStoreVerification(ctx context.Context, ch *storeChallenge, password []byte) error {
	v := &storeVerification{method: applenative.MethodTrustedDevice}
	v.localCodeEligible = s.localCodeEligible(ctx, ch.account.ID)
	if ch.deviceSource != nil {
		identity, decryptErr := s.cipher.DecryptNativeDevice(ch.account.ID, ch.deviceSource.device.DeviceCiphertext, accountAppleLoginID(ch.account))
		if decryptErr == nil {
			v.deviceReady = true
			v.deviceIdentity = identity
		}
	}

	// 优先走该账号已绑定的本地虚拟 Mac ADI / Sidecar 离线生成 6 位受信任设备验证码，
	// 严禁在已有本地受信任设备离线产码路径时另起空白 GSAClient 并发重跑密码 SRP 把主原生会话踢下线。
	if v.localCodeEligible && s.storeLocalVirtualDeviceReady(ctx, ch.account.ID) {
		v.method = applenative.MethodTrustedDevice
		ch.verification = v
		return nil
	}

	// 确需通过 GSA 查受信任手机号或触发外部设备验证码时，必须在账号原生认证互斥锁保护下执行，
	// 严禁在无锁状态下与主原生登录/续期并发重跑密码 SRP 互踢。
	releaseAuth, admitErr := s.nativeAuthOperations.admit(ch.account.ID, 0)
	if admitErr != nil {
		ch.verification = v
		return nil
	}
	defer releaseAuth()

	client, err := newStoreGSAFn(s, ctx, ch, v)
	if err != nil {
		if ctx.Err() != nil || storeVerificationSourceError(err) {
			return err
		}
		v.closeGSA()
		ch.verification = v
		return nil
	}
	if client == nil {
		ch.verification = v
		return nil
	}
	v.client = client
	keep := false
	defer func() {
		if !keep {
			v.dispose()
		}
	}()
	fallback := func() {
		v.closeGSA()
		ch.verification = v
		keep = true
	}
	v.state, err = client.Login(ctx, accountAppleLoginID(ch.account), password)
	if err != nil {
		if ctx.Err() != nil || storeVerificationSourceError(err) {
			return err
		}
		fallback()
		return nil
	}
	if v.state == nil {
		return ErrVerificationMethod
	}
	discovery, err := client.DiscoverPhones(ctx, v.state)
	degraded := err != nil && applenative.IsPhoneDiscoveryUnavailableError(err) && normalizeDegradedPhoneDiscovery(err, v.state.Continuation, &discovery)
	if err != nil && !degraded {
		if ctx.Err() != nil || storeVerificationSourceError(err) {
			return err
		}
		if v.state.Continuation != "" {
			fallback()
			return nil
		}
	}
	if err == nil || degraded {
		v.phoneDiscoveryDegraded = degraded
		if degraded {
			logGSAAuthFailure(ctx, "apple_store_phone_discovery", ch.account.ID, err)
		}
		v.phones = slices.Clone(discovery.Phones)
		v.trustedDeviceCount = discovery.TrustedDeviceCount
		v.trustedDeviceNames = slices.Clone(discovery.TrustedDeviceNames)
		v.noTrustedDevices = discovery.NoTrustedDevices
		v.localCodeEligible = v.localCodeEligible && !discovery.NoTrustedDevices && v.state.Continuation == "trustedDeviceSecondaryAuth"
		if len(discovery.Phones) > 0 {
			_ = s.RecordTrustedPhonesFromDiscovery(ctx, ch.account, "store", discovery.Phones)
		}
		if discovery.AutoSent {
			v.requestAfter = s.now().Add(codeCooldown)
		}
	}
	if v.state.Continuation == "" {
		// GSA may already trust this login while Store still requires a password suffix.
		// Keep any public discovery data and fall back to the original Store continuation.
		fallback()
		return nil
	}
	switch {
	case v.localCodeEligible && !discovery.NoTrustedDevices && v.state.Continuation == "trustedDeviceSecondaryAuth":
		v.method = applenative.MethodTrustedDevice
		if discovery.AutoSent {
			v.requestAfter = s.now().Add(codeCooldown)
		}
	case discovery.AutoSent && len(v.phones) > 0:
		applyStoreAutoSent(v, discovery, s.now())
	case discovery.NoTrustedDevices:
		v.method = applenative.MethodSMS
		if len(v.phones) == 1 {
			v.phoneID = discovery.DefaultID
			if v.phoneID <= 0 {
				v.phoneID = v.phones[0].ID
			}
		}
	case v.state.Continuation == "trustedDeviceSecondaryAuth":
		v.method = applenative.MethodTrustedDevice
		if discovery.AutoSent {
			v.requestAfter = s.now().Add(codeCooldown)
		}
	case len(v.phones) > 0:
		v.method = applenative.MethodSMS
		if len(v.phones) == 1 {
			v.phoneID = discovery.DefaultID
			if v.phoneID <= 0 {
				v.phoneID = v.phones[0].ID
			}
		}
	default:
		return ErrVerificationMethod
	}
	ch.verification = v
	keep = true
	return nil
}

func storeVerificationSourceError(err error) bool {
	return errors.Is(err, ErrAccountUnavailable) || errors.Is(err, ErrChallengeExpired) ||
		errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrNativeAccountChanged) ||
		isAccountLockError(err) || errors.Is(err, apple.ErrSignInRestricted) || applenative.AccountRiskEvidence(err) != nil
}

var newStoreGSAFn = func(s *Service, ctx context.Context, ch *storeChallenge, v *storeVerification) (storeGSA, error) {
	return s.newStoreGSA(ctx, ch, v)
}

func (s *Service) newStoreGSA(ctx context.Context, ch *storeChallenge, v *storeVerification) (storeGSA, error) {
	configured := s.nativeProviderConfigured() && (s.headers != nil || s.sidecar != nil)
	if !configured {
		return nil, nil
	}
	transport, err := s.familyTransport(ch.account)
	if err != nil {
		return nil, err
	}
	v.transport = transport
	identity := v.deviceIdentity
	var initialHeaders map[string]string
	if !v.deviceReady {
		if err := s.ensureSidecarDeviceProvisioned(ctx, ch.account, ch.adminID, false); err != nil {
			return nil, err
		}
		deviceTransport := observeEgressTransport(s.familyHTTPTransport(transport), true)
		identity, initialHeaders, err = s.ensureDevice(ctx, ch.account, deviceTransport)
		if err != nil {
			return nil, err
		}
		source, err := s.captureAuthDevice(ctx, ch.account.ID)
		if err != nil {
			return nil, err
		}
		if source == nil {
			return nil, store.ErrNativeAccountChanged
		}
		ch.deviceSource = source
		v.deviceReady, v.deviceIdentity = true, identity
	}
	initialUsed := false
	headerSource := func(callCtx context.Context) (map[string]string, error) {
		if !initialUsed && len(initialHeaders) > 0 {
			initialUsed = true
			return s.accountDeviceHeaders(callCtx, ch.account.ID, identity, maps.Clone(initialHeaders)), nil
		}
		return s.storeGSAHeaders(callCtx, ch, v)
	}
	pushToken, err := s.apsPushToken(ctx, ch.account.ID, identity.APSTokenB64)
	if err != nil {
		return nil, err
	}
	defer clear(pushToken)
	client := s.newMemberGSA(transport, headerSource, pushToken)
	storeClient, ok := client.(storeGSA)
	if !ok {
		client.Close()
		return nil, ErrVerificationMethod
	}
	s.restoreStoreGSACookies(ctx, ch.account, storeClient)
	return storeClient, nil
}

func (s *Service) storeGSAHeaders(ctx context.Context, ch *storeChallenge, v *storeVerification) (map[string]string, error) {
	if err := s.checkStoreChallengeSource(ctx, ch); err != nil {
		return nil, err
	}
	device, err := s.repo.GetNativeDevice(ctx, ch.account.ID)
	if err != nil {
		return nil, err
	}
	identity, err := s.cipher.DecryptNativeDevice(ch.account.ID, device.DeviceCiphertext, accountAppleLoginID(ch.account))
	if err != nil {
		return nil, err
	}
	pushToken, err := s.apsPushToken(ctx, ch.account.ID, identity.APSTokenB64)
	if err != nil {
		return nil, err
	}
	defer clear(pushToken)
	headers, err := s.resolveAnisetteHeaders(ctx, ch.account.ID, identity, pushToken, v.transport)
	if err != nil {
		return nil, err
	}
	return s.accountDeviceHeaders(ctx, ch.account.ID, identity, headers), nil
}

func (s *Service) checkStoreChallengeSource(ctx context.Context, ch *storeChallenge) error {
	if err := s.checkStoreCredentials(ctx, ch); err != nil {
		return err
	}
	row, err := s.repo.GetAppleStoreSession(ctx, ch.account.ID)
	switch {
	case ch.expectedCiphertext == "" && errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	case row.Ciphertext != ch.expectedCiphertext:
		return store.ErrNativeAccountChanged
	}
	return nil
}

func (s *Service) RequestStoreCode(ctx context.Context, accountID, adminID int64, id, method string, phoneID int) (StoreChallenge, error) {
	var result StoreChallenge
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		result, err = s.requestStoreCode(ctx, accountID, adminID, id, method, phoneID)
		return err
	})
	return result, err
}

func (s *Service) ensureStoreVerificationGSA(ctx context.Context, ch *storeChallenge) (applenative.PhoneDiscovery, error) {
	if ch == nil {
		return applenative.PhoneDiscovery{}, ErrChallengeExpired
	}
	if ch.verification == nil {
		ch.verification = &storeVerification{
			method:            applenative.MethodTrustedDevice,
			localCodeEligible: s.localCodeEligible(ctx, ch.account.ID),
		}
	}
	v := ch.verification
	if v.client != nil && v.state != nil && v.state.Continuation != "" {
		return applenative.PhoneDiscovery{
			Phones:             slices.Clone(v.phones),
			TrustedDeviceCount: v.trustedDeviceCount,
			TrustedDeviceNames: slices.Clone(v.trustedDeviceNames),
			NoTrustedDevices:   v.noTrustedDevices,
		}, nil
	}
	v.closeGSA()
	if ch.passwordBox == "" {
		return applenative.PhoneDiscovery{}, ErrVerificationMethod
	}
	password, err := s.cipher.DecryptNativeChallengePassword(ch.binding(), ch.passwordBox)
	if err != nil {
		return applenative.PhoneDiscovery{}, err
	}
	defer clear(password)

	if !v.deviceReady && ch.deviceSource != nil {
		identity, decryptErr := s.cipher.DecryptNativeDevice(ch.account.ID, ch.deviceSource.device.DeviceCiphertext, accountAppleLoginID(ch.account))
		if decryptErr == nil {
			v.deviceReady = true
			v.deviceIdentity = identity
		}
	}

	// Lazily initializing GSA for SMS / external-device fallback must be serialized
	// with the account's native auth lock so SRP never races main session login/renewal.
	releaseAuth, admitErr := s.nativeAuthOperations.admit(ch.account.ID, 0)
	if admitErr != nil {
		return applenative.PhoneDiscovery{}, ErrNativeAuthBusy
	}
	defer releaseAuth()

	client, err := newStoreGSAFn(s, ctx, ch, v)
	if err != nil {
		v.closeGSA()
		return applenative.PhoneDiscovery{}, err
	}
	if client == nil {
		v.closeGSA()
		return applenative.PhoneDiscovery{}, ErrVerificationMethod
	}
	v.client = client
	keep := false
	defer func() {
		if !keep {
			v.closeGSA()
		}
	}()

	state, err := client.Login(ctx, accountAppleLoginID(ch.account), password)
	clear(password)
	if err != nil {
		return applenative.PhoneDiscovery{}, err
	}
	if state == nil {
		return applenative.PhoneDiscovery{}, ErrVerificationMethod
	}
	v.state = state

	discovery, err := client.DiscoverPhones(ctx, v.state)
	degraded := err != nil && applenative.IsPhoneDiscoveryUnavailableError(err) && normalizeDegradedPhoneDiscovery(err, v.state.Continuation, &discovery)
	if err != nil && !degraded {
		return applenative.PhoneDiscovery{}, err
	}
	v.phoneDiscoveryDegraded = degraded
	if degraded {
		logGSAAuthFailure(ctx, "apple_store_phone_discovery", ch.account.ID, err)
	}
	v.phones = slices.Clone(discovery.Phones)
	v.trustedDeviceCount = discovery.TrustedDeviceCount
	v.trustedDeviceNames = slices.Clone(discovery.TrustedDeviceNames)
	v.noTrustedDevices = discovery.NoTrustedDevices
	v.autoSentPendingPhone = false
	v.localCodeEligible = v.localCodeEligible && !discovery.NoTrustedDevices && (v.state.Continuation == "" || v.state.Continuation == "trustedDeviceSecondaryAuth")
	if len(discovery.Phones) > 0 {
		_ = s.RecordTrustedPhonesFromDiscovery(ctx, ch.account, "store", discovery.Phones)
	}
	if v.state.Continuation == "" {
		// GSA 已信任本次登录但 Store 仍需 2FA 后缀：保留已发现的公开元数据并释放多余 GSA 会话，
		// 交由调用方直接沿用原 Store 验证流程（保留 invalidCodes）。
		return discovery, nil
	}
	keep = true
	return discovery, nil
}

func applyStoreAutoSent(v *storeVerification, discovery applenative.PhoneDiscovery, now time.Time) bool {
	if v == nil || !discovery.AutoSent {
		return false
	}
	v.requestAfter = now.Add(codeCooldown)
	if discovery.DefaultID > 0 &&
		slices.ContainsFunc(v.phones, func(p applenative.TrustedPhone) bool { return p.ID == discovery.DefaultID }) {
		v.method, v.phoneID = applenative.MethodSMS, discovery.DefaultID
		v.autoSentPendingPhone = false
		return true
	}
	if len(v.phones) > 0 {
		v.method, v.phoneID = applenative.MethodSMS, 0
		v.autoSentPendingPhone = true
	}
	return false
}

func (s *Service) recordStoreAutoSent(ch *storeChallenge, discovery applenative.PhoneDiscovery) bool {
	if ch == nil || ch.verification == nil || !discovery.AutoSent {
		return false
	}
	return applyStoreAutoSent(ch.verification, discovery, s.now())
}

func (s *Service) requestStoreCode(ctx context.Context, accountID, adminID int64, id, method string, phoneID int) (StoreChallenge, error) {
	if err := s.enterLifecycle(ctx); err != nil {
		return StoreChallenge{}, err
	}
	defer s.lifecycle.RUnlock()
	ch, err := s.borrowStoreChallenge(accountID, adminID, id)
	if err != nil {
		return StoreChallenge{}, err
	}
	defer s.releaseStoreChallenge(ch)
	if err := s.validatePublishedChallenge(ctx, id, adminID); err != nil {
		return StoreChallenge{}, err
	}
	if ch.lifetime.Err() != nil || !s.now().Before(ch.expires) {
		return StoreChallenge{}, ErrChallengeExpired
	}
	if err := s.checkStoreChallengeSource(ctx, ch); err != nil {
		s.removeStoreChallenge(accountID, id)
		return StoreChallenge{}, err
	}
	if ch.gsaVerified && !ch.storeRetryAllowed {
		return StoreChallenge{}, ErrVerificationMethod
	}
	if ch.invalidCodes >= maxInvalidCodes {
		s.removeStoreChallenge(accountID, id)
		return StoreChallenge{}, ErrChallengeExpired
	}
	switch method {
	case applenative.MethodSMS:
		if phoneID < 0 {
			return StoreChallenge{}, ErrPhoneSelection
		}
	case applenative.MethodTrustedDevice:
		if phoneID != 0 {
			return StoreChallenge{}, ErrVerificationMethod
		}
	default:
		return StoreChallenge{}, ErrVerificationMethod
	}
	op, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ch.lifetime, cancel)
	defer stop()

	switchSMSToLocalTrusted := method == applenative.MethodTrustedDevice && ch.verification != nil && ch.verification.localCodeEligible && ch.verification.method == applenative.MethodSMS
	// 纯本地受信任设备切换无需重建 GSA、不触发任何上游请求，因此可直接豁免冷却并立即切回。
	if switchSMSToLocalTrusted && !ch.verification.noTrustedDevices {
		ch.verification.closeGSA()
		ch.verification.method, ch.verification.phoneID = applenative.MethodTrustedDevice, 0
		ch.verification.autoSentPendingPhone = false
		ch.resetGSAVerification()
		metadata := ch.storeVerificationMetadata()
		if err := s.UpdateChallengeVerification(ctx, id, adminID, metadata); err != nil {
			return StoreChallenge{}, err
		}
		return *ch.publicChallenge(ch.authAttempts), nil
	}

	needsGSA := ch.verification == nil || ch.verification.client == nil || ch.verification.state == nil || ch.verification.state.Continuation == ""
	if needsGSA && ch.verification != nil {
		now := s.now()
		if now.Before(ch.verification.requestAfter) {
			return StoreChallenge{}, &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: ch.verification.requestAfter.Sub(now)}
		}
	}

	var lazyDiscovery applenative.PhoneDiscovery
	lazyInitialized := false
	if needsGSA {
		if ch.verification != nil {
			ch.verification.closeGSA()
		}
		lazyDiscovery, err = s.ensureStoreVerificationGSA(op, ch)
		if err != nil {
			logGSAAuthFailure(op, "apple_store_code_gsa_init", accountID, err)
			if ch.lifetime.Err() != nil || storeVerificationSourceError(err) {
				s.removeStoreChallenge(accountID, id)
			}
			return StoreChallenge{}, err
		}
		if ch.lifetime.Err() != nil || !s.now().Before(ch.expires) {
			s.removeStoreChallenge(accountID, id)
			return StoreChallenge{}, ErrChallengeExpired
		}
		if err := s.checkStoreChallengeSource(op, ch); err != nil {
			s.removeStoreChallenge(accountID, id)
			return StoreChallenge{}, err
		}
		lazyInitialized = true
	}

	// GSA 已信任本次登录（Continuation 为空，client 已释放）时先于 AutoSent 分支处理，
	// 严禁在无活跃 GSA 会话的情况下发布无法提交的 MethodSMS 状态。
	if lazyInitialized && (ch.verification.client == nil || ch.verification.state == nil || ch.verification.state.Continuation == "") {
		if lazyDiscovery.AutoSent {
			ch.verification.requestAfter = s.now().Add(codeCooldown)
		}
		ch.resetGSAVerification()
		if !ch.verification.noTrustedDevices {
			ch.verification.method, ch.verification.phoneID = applenative.MethodTrustedDevice, 0
			ch.verification.autoSentPendingPhone = false
			metadata := ch.storeVerificationMetadata()
			if err := s.UpdateChallengeVerification(ctx, id, adminID, metadata); err != nil {
				return StoreChallenge{}, err
			}
			if method == applenative.MethodTrustedDevice {
				return *ch.publicChallenge(ch.authAttempts), nil
			}
			return StoreChallenge{}, ErrVerificationMethod
		}
		ch.verification.method, ch.verification.phoneID = "", 0
		ch.verification.autoSentPendingPhone = false
		s.removeStoreChallenge(accountID, id)
		return StoreChallenge{}, ErrVerificationMethod
	}

	// DiscoverPhones 返回 201 自动发码时（无论 DefaultID 是否有效），均必须先记录冷却并终止本轮主动 SendCode，防止重复发码。
	if lazyInitialized && lazyDiscovery.AutoSent {
		defaultMatched := s.recordStoreAutoSent(ch, lazyDiscovery)
		ch.resetGSAVerification()
		metadata := ch.storeVerificationMetadata()
		if err := s.UpdateChallengeVerification(ctx, id, adminID, metadata); err != nil {
			return StoreChallenge{}, err
		}
		if defaultMatched && method == applenative.MethodSMS && (phoneID == 0 || phoneID == lazyDiscovery.DefaultID) {
			return *ch.publicChallenge(ch.authAttempts), nil
		}
		return StoreChallenge{}, &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: codeCooldown}
	}

	if lazyInitialized && method == applenative.MethodSMS {
		if len(ch.verification.phones) == 0 {
			return StoreChallenge{}, ErrPhoneSelection
		}
		if phoneID == 0 {
			if len(ch.verification.phones) == 1 {
				phoneID = ch.verification.phones[0].ID
			} else {
				// Multiple trusted phones discovered lazily: return phone list so operator can pick one.
				ch.resetGSAVerification()
				metadata := ch.storeVerificationMetadata()
				if err := s.UpdateChallengeVerification(ctx, id, adminID, metadata); err != nil {
					return StoreChallenge{}, err
				}
				return *ch.publicChallenge(ch.authAttempts), nil
			}
		}
	}

	if err := ch.verification.validateMethod(method, phoneID); err != nil {
		return StoreChallenge{}, err
	}
	now := s.now()
	if now.Before(ch.verification.requestAfter) {
		return StoreChallenge{}, &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: ch.verification.requestAfter.Sub(now)}
	}
	prevRequestAfter := ch.verification.requestAfter
	ch.verification.requestAfter = now.Add(codeCooldown)
	var (
		smsDiscovery applenative.PhoneDiscovery
		sendErr      error
	)
	if method == applenative.MethodSMS {
		smsDiscovery, sendErr = sendSMSCodeWithOptionalDiscovery(op, ch.verification.client, ch.verification.client.SendCode, ch.verification.state, phoneID)
	} else {
		sendErr = ch.verification.client.SendCode(op, ch.verification.state, method, phoneID)
	}
	if sendErr != nil {
		logGSAAuthFailure(op, "apple_store_code_request", accountID, sendErr)
		if deterministicCodeRequestFailure(sendErr) {
			ch.verification.requestAfter = prevRequestAfter
		}
		var retry *applenative.RetryError
		if errors.As(sendErr, &retry) {
			ch.verification.requestAfter = maxTime(ch.verification.requestAfter, s.now().Add(retry.After))
		}
		if ch.lifetime.Err() != nil || storeVerificationSourceError(sendErr) {
			s.removeStoreChallenge(accountID, id)
		}
		return StoreChallenge{}, sendErr
	}
	if ch.lifetime.Err() != nil || !s.now().Before(ch.expires) {
		s.removeStoreChallenge(accountID, id)
		return StoreChallenge{}, ErrChallengeExpired
	}
	if err := s.checkStoreChallengeSource(op, ch); err != nil {
		s.removeStoreChallenge(accountID, id)
		return StoreChallenge{}, err
	}
	if method == applenative.MethodSMS && len(smsDiscovery.Phones) > 0 {
		ch.verification.phones = slices.Clone(smsDiscovery.Phones)
		ch.verification.phoneDiscoveryDegraded = false
		phoneID = reconcileSMSDiscoveryPhoneID(phoneID, smsDiscovery)
		_ = s.RecordTrustedPhonesFromDiscovery(op, ch.account, "store", smsDiscovery.Phones)
	}
	ch.verification.method, ch.verification.phoneID = method, phoneID
	ch.verification.autoSentPendingPhone = false
	ch.resetGSAVerification()
	metadata := ch.storeVerificationMetadata()
	if err := s.UpdateChallengeVerification(ctx, id, adminID, metadata); err != nil {
		return StoreChallenge{}, err
	}
	return *ch.publicChallenge(ch.authAttempts), nil
}
