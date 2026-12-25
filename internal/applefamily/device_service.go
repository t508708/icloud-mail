package applefamily

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	defaultTrustedDeviceName = "MacBook Pro"
	apsKeepaliveInterval     = 12 * time.Hour
	apsKeepaliveJitterRatio  = 0.20
)

type anisetteHeadersCacheState struct {
	mu            sync.Mutex
	profileEpochs map[string]uint64
	accountEpochs map[int64]uint64
}

var (
	anisetteHeadersCache  anisetteHeadersCacheState
	anisetteHeadersNow    = time.Now
	apsKeepaliveRandFloat = rand.Float64
)

func invalidateAnisetteHeadersCache(profileKey string) {
	if profileKey == "" {
		return
	}
	anisetteHeadersCache.mu.Lock()
	if anisetteHeadersCache.profileEpochs == nil {
		anisetteHeadersCache.profileEpochs = make(map[string]uint64)
	}
	anisetteHeadersCache.profileEpochs[profileKey]++
	anisetteHeadersCache.mu.Unlock()
}

// anisetteAccountEpoch 返回账号级失效纪元；用于在登出/换新/换代理时标记状态变更。
func anisetteAccountEpoch(accountID int64) uint64 {
	anisetteHeadersCache.mu.Lock()
	defer anisetteHeadersCache.mu.Unlock()
	return anisetteHeadersCache.accountEpochs[accountID]
}

func invalidateAnisetteHeadersCacheByAccount(accountID int64) {
	if accountID < 1 {
		return
	}
	anisetteHeadersCache.mu.Lock()
	if anisetteHeadersCache.accountEpochs == nil {
		anisetteHeadersCache.accountEpochs = make(map[int64]uint64)
	}
	anisetteHeadersCache.accountEpochs[accountID]++
	anisetteHeadersCache.mu.Unlock()
}

func (s *Service) invalidateAnisetteHeadersCacheForAccount(ctx context.Context, accountID int64) {
	invalidateAnisetteHeadersCacheByAccount(accountID)
	if s == nil || s.repo == nil || s.cipher == nil || accountID < 1 {
		return
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return
	}
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil || device.DeviceCiphertext == "" {
		return
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil || identity.IdentifierB64 == "" {
		return
	}
	rawID, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	if err != nil || len(rawID) != 16 {
		return
	}
	defer clear(rawID)
	invalidateAnisetteHeadersCache(applenative.DeriveDeviceProfileKey(rawID))
}

// loadAnisetteHeadersCached 绝不缓存或跨请求复用含一次性 X-Apple-I-MD OTP 的头，
// 每次调用均强制铸造新鲜 OTP 头，彻底消除 OTP 缓存重放风险。
func loadAnisetteHeadersCached(ctx context.Context, _ string, _ int64, _ string, _ bool, fetch func() (map[string]string, error)) (map[string]string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	headers, err := fetch()
	if err != nil {
		return nil, err
	}
	return maps.Clone(headers), nil
}

func anisetteRegionKey(ctx context.Context) string {
	if region, ok := ctx.Value(nativeRegionContextKey{}).(string); ok {
		return strings.ToLower(strings.TrimSpace(region))
	}
	return ""
}

type TrustedDeviceRegisterResult struct {
	Registered           bool                        `json:"registered"`
	DeviceName           string                      `json:"device_name"`
	RegisteredAt         time.Time                   `json:"registered_at"`
	CurrentDeviceVisible bool                        `json:"current_device_visible"`
	Devices              []applenative.AccountDevice `json:"devices"`
	deviceListErr        error
}

var ErrCurrentDeviceProtected = errors.New("CURRENT_DEVICE_PROTECTED")

type TrustedDeviceRemoveFailure struct {
	DeviceID string `json:"device_id"`
	Code     string `json:"code,omitempty"`
	Message  string `json:"message"`
}

type TrustedDevicesRemoveResult struct {
	Devices              []applenative.AccountDevice  `json:"devices"`
	CurrentDeviceVisible bool                         `json:"current_device_visible"`
	RegisteredDeviceName string                       `json:"registered_device_name"`
	RemovedIDs           []string                     `json:"removed_ids"`
	Failed               []TrustedDeviceRemoveFailure `json:"failed"`
}

type TrustedDevicesResult struct {
	Devices              []applenative.AccountDevice `json:"devices"`
	CurrentDeviceVisible bool                        `json:"current_device_visible"`
	RegisteredDeviceName string                      `json:"registered_device_name"`
}

type TrustedDeviceCodeResult struct {
	Code string `json:"code"`
	// ExpiresIn is a compatibility display hint; Apple's actual code expiry is unknown.
	ExpiresIn               int        `json:"expires_in"`
	DisplayHideAfterSeconds int        `json:"display_hide_after_seconds"`
	ExpiresAt               *time.Time `json:"expires_at"`
	GeneratedAt             time.Time  `json:"generated_at"`
}

func deriveVirtualMacSerial(digest [32]byte) string {
	const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	var serial [10]byte
	for i := range serial {
		serial[i] = alphabet[digest[i]&31]
	}
	return string(serial[:])
}

func devicePresetForCreation(id string) (applenative.DevicePreset, error) {
	id = normalizePresetID(id)
	if id != "" {
		if _, ok := applenative.GetDevicePreset(id); !ok || strings.HasPrefix(id, "legacy") {
			return applenative.DevicePreset{}, store.ErrDeviceFirstInput
		}
	}
	preset, err := randomDevicePreset(id, nil)
	if err != nil {
		return preset, errors.Join(store.ErrDeviceFirstInput, err)
	}
	return preset, nil
}

func deviceNameForProfile(name string, identity domain.NativeDeviceSecrets) (string, error) {
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", store.ErrDeviceFirstInput
		}
	}
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > 64 {
		return "", store.ErrDeviceFirstInput
	}
	if name == "" {
		if identity.PreferredDeviceName != "" {
			return identity.PreferredDeviceName, nil
		}
		if preset, ok := applenative.GetDevicePreset(identity.DevicePresetID); ok && len(preset.SuggestedNames) > 0 {
			name = preset.SuggestedNames[0]
		} else {
			name = defaultTrustedDeviceName
		}
	}
	return name, nil
}

func pinDevicePreset(identity domain.NativeDeviceSecrets, preset applenative.DevicePreset) domain.NativeDeviceSecrets {
	identity.DevicePresetID = preset.ID
	identity.PresetRevision = preset.PresetRevision
	profile := preset.HardwareProfile
	identity.HardwareProfile = &profile
	return identity
}

func (s *Service) ensureDeviceIdentity(ctx context.Context, account domain.Account, identity domain.NativeDeviceSecrets, provider string, hasAPS bool, expectedSource ...string) (domain.NativeDeviceSecrets, error) {
	for attempt := 0; attempt < 64; attempt++ {
		result, err := s.ensureDeviceIdentityOnce(ctx, account, identity, provider, hasAPS, expectedSource...)
		if !errors.Is(err, store.ErrDeviceIdentityConflict) || identity.IdentifierB64 != "" || identity.PreferredDeviceName != "" || identity.SerialNumber != "" {
			return result, err
		}
	}
	return identity, store.ErrDeviceIdentityConflict
}

func (s *Service) ensureDeviceIdentityOnce(ctx context.Context, account domain.Account, identity domain.NativeDeviceSecrets, provider string, hasAPS bool, expectedSource ...string) (domain.NativeDeviceSecrets, error) {
	previous, previousErr := s.repo.GetNativeDevice(ctx, account.ID)
	if previousErr != nil && !errors.Is(previousErr, sql.ErrNoRows) {
		return identity, previousErr
	}
	if len(expectedSource) > 0 && previous.DeviceCiphertext != expectedSource[0] {
		return identity, store.ErrNativeAccountChanged
	}
	if previousErr == nil {
		original, err := s.cipher.DecryptNativeDevice(account.ID, previous.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil || !samePersistentDeviceIdentity(original, identity) {
			return identity, store.ErrNativeAccountChanged
		}
		if len(expectedSource) > 0 {
			if previous.DeviceCiphertext != expectedSource[0] {
				return identity, store.ErrNativeAccountChanged
			}
		} else {
			// Identity-only callers adopt the latest mutable credentials. Publishing
			// new ADI or APS material requires its captured source revision.
			identity = original
		}
	}
	changed := false
	if errors.Is(previousErr, sql.ErrNoRows) && identity.DevicePresetID != "" {
		if _, err := applenative.ResolveDevicePresetForCreation(identity.DevicePresetID); err != nil {
			return identity, err
		}
	}
	if errors.Is(previousErr, sql.ErrNoRows) && identity.IdentifierB64 == "" {
		generated, err := s.generateDeviceIdentity(ctx, account.ID, DeviceIdentityInput{PresetID: identity.DevicePresetID, DeviceName: identity.PreferredDeviceName, SerialNumber: identity.SerialNumber})
		if err != nil {
			return identity, err
		}
		identity = generated
		if !hasAPS {
			_, apsErr := s.repo.GetAppleAPSDevice(ctx, account.ID)
			if readinessMissing(apsErr) {
				if identity.IdentityVersion >= 3 {
					identity.ProfileVersion = 3
				} else {
					identity.ProfileVersion = 2
				}
			} else if apsErr != nil {
				return identity, apsErr
			}
		}
		changed = true
	}
	if errors.Is(previousErr, sql.ErrNoRows) && identity.DevicePresetID == "" {
		preset, err := devicePresetForCreation("")
		if err != nil {
			return identity, err
		}
		identity = pinDevicePreset(identity, preset)
		changed = true
	}
	if identity.IdentifierB64 == "" {
		return identity, ErrAuthRequired
	}
	if identity.SerialNumber == "" {
		raw, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
		defer clear(raw)
		if err != nil || len(raw) != 16 {
			return identity, ErrAuthRequired
		}
		digest := sha256.Sum256(raw)
		hwProfile := applenative.ResolveDeviceHardwareProfile(identity)
		if applenative.IsIntelMacModel(hwProfile.ModelIdentifier) {
			identity.SerialNumber = applenative.DeriveValidIntelMacSerial(hwProfile.ModelIdentifier, digest)
		} else {
			identity.SerialNumber = deriveVirtualMacSerial(digest)
		}
		changed = true
	}
	if !changed && provider == "" {
		return identity, nil
	}
	raw, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	defer clear(raw)
	if err != nil || len(raw) != 16 {
		return identity, ErrAuthRequired
	}
	digest := sha256.Sum256(raw)
	if provider == "" {
		provider = "remote_v3"
	}
	if previousErr == nil && (!hasAPS || provider == "") && previous.Provider != "" {
		provider = previous.Provider
	}
	if provider == "sidecar_adi" && identity.AdiPBB64 != "" {
		identity.AdiPBB64 = ""
	}
	ciphertext, err := s.cipher.EncryptNativeDevice(account.ID, identity, accountAppleLoginID(account))
	if err != nil {
		return identity, err
	}
	provisioned := identity.AdiPBB64 != "" || hasAPS && provider == "sidecar_adi"
	hasCredential := hasAPS || identity.APSTokenB64 != ""
	if previousErr == nil {
		provisioned = provisioned || previous.Provisioned
		hasCredential = hasCredential || previous.HasAPSCredential
	}
	err = s.saveNativeDeviceIdentity(ctx, previous.DeviceCiphertext, domain.NativeDevice{
		AccountID:        account.ID,
		Provider:         provider,
		DeviceIDHash:     hex.EncodeToString(digest[:8]),
		Provisioned:      provisioned,
		HasAPSCredential: hasCredential,
		DeviceCiphertext: ciphertext,
	}, accountAppleLoginID(account), proxyRevision(account))
	return identity, err
}

func (s *Service) resolveAnisetteHeaders(ctx context.Context, accountID int64, identity domain.NativeDeviceSecrets, pushToken []byte, transport http.RoundTripper) (map[string]string, error) {
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	region := anisetteRegionKey(ctx)
	useSidecar := device.Provider == "sidecar_adi" || errors.Is(err, sql.ErrNoRows) && s.sidecar != nil
	if useSidecar {
		if s.sidecar == nil {
			return nil, applenative.ErrSidecarNotConfigured
		}
		if len(pushToken) != 32 || identity.IdentifierB64 == "" || identity.SerialNumber == "" {
			return nil, ErrAPSNotConfigured
		}
		if rawID, err := base64.StdEncoding.DecodeString(identity.IdentifierB64); err == nil && len(rawID) == 16 {
			defer clear(rawID)
			account, err := s.repo.GetAccount(ctx, accountID)
			if err != nil {
				return nil, err
			}
			proxy, err := s.accountProxy(account)
			if err != nil {
				return nil, err
			}
			routeKey, _, _, err := normalizeFamilyProxyRoute(account, proxy)
			if err != nil {
				return nil, err
			}
			client, err := s.accountSidecar(ctx, account, identity)
			if err != nil {
				return nil, err
			}
			profileKey := applenative.DeriveDeviceProfileKey(rawID)
			cacheKey := fmt.Sprintf("%s\x00acct=%d\x00provider=sidecar_adi\x00region=%s\x00route=%s", profileKey, accountID, region, routeKey)
			rawHeaders, err := loadAnisetteHeadersCached(ctx, profileKey, accountID, cacheKey, true, func() (map[string]string, error) {
				return client.GetHeaders(ctx, rawID, identity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(identity))
			})
			if err != nil {
				return nil, err
			}
			return s.accountDeviceHeaders(ctx, accountID, identity, rawHeaders), nil
		}
		return nil, ErrAuthRequired
	}
	if s.headers == nil || len(s.cfg.AnisetteServers) == 0 {
		return nil, ErrAnisetteNotConfigured
	}
	s.attachReprovisionPersistence()
	anisetteCtx := WithAnisetteAccountID(ctx, accountID)
	profileKey := fmt.Sprintf("acct-%d", accountID)
	if rawID, decErr := base64.StdEncoding.DecodeString(identity.IdentifierB64); decErr == nil && len(rawID) == 16 {
		profileKey = applenative.DeriveDeviceProfileKey(rawID)
		clear(rawID)
	}
	routeKey := "unknown"
	cacheable := false
	if account, accErr := s.repo.GetAccount(ctx, accountID); accErr == nil {
		if proxy, pErr := s.accountProxy(account); pErr == nil {
			if rk, _, _, rkErr := normalizeFamilyProxyRoute(account, proxy); rkErr == nil {
				routeKey = rk
				cacheable = true
			}
		}
	}
	var rawHeaders map[string]string
	if cacheable {
		cacheKey := fmt.Sprintf("%s\x00acct=%d\x00provider=remote_v3\x00region=%s\x00route=%s", profileKey, accountID, region, routeKey)
		rawHeaders, err = loadAnisetteHeadersCached(anisetteCtx, profileKey, accountID, cacheKey, false, func() (map[string]string, error) {
			return s.headers.Headers(anisetteCtx, accountID, identity, transport)
		})
	} else {
		rawHeaders, err = s.headers.Headers(anisetteCtx, accountID, identity, transport)
	}
	if err != nil {
		return nil, err
	}
	return s.accountDeviceHeadersMode(ctx, accountID, identity, rawHeaders, true), nil
}

func (s *Service) loadOrCreateDeviceSecrets(ctx context.Context, account domain.Account, presets ...applenative.DevicePreset) (domain.NativeDeviceSecrets, []byte, error) {
	return s.loadOrCreateNamedDeviceSecrets(ctx, account, "", presets...)
}

func (s *Service) loadOrCreateNamedDeviceSecrets(ctx context.Context, account domain.Account, name string, presets ...applenative.DevicePreset) (domain.NativeDeviceSecrets, []byte, error) {
	var identity domain.NativeDeviceSecrets
	rec, err := s.repo.GetNativeDevice(ctx, account.ID)
	if err == nil {
		identity, err = s.cipher.DecryptNativeDevice(account.ID, rec.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return identity, nil, ErrAuthRequired
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return identity, nil, err
	} else {
		if len(presets) > 0 {
			identity = pinDevicePreset(identity, presets[0])
		}
		identity.PreferredDeviceName = strings.TrimSpace(name)
	}
	provider := "remote_v3"
	if s.sidecar != nil {
		provider = "sidecar_adi"
	}
	identity, err = s.ensureDeviceIdentity(ctx, account, identity, provider, false)
	if err != nil {
		return identity, nil, err
	}
	rawID, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	if err != nil || len(rawID) != 16 {
		return identity, nil, ErrAuthRequired
	}
	return identity, rawID, nil
}

// ProvisionAPS uses the private Linux native ClearADI sidecar to mint a fresh
// virtual Mac client push certificate, private key, and 32-byte PushToken.
func (s *Service) ProvisionAPS(ctx context.Context, accountID, adminID int64) (APSStatus, error) {
	return s.ProvisionAPSWithIdentity(ctx, accountID, adminID, DeviceIdentityInput{})
}

func (s *Service) provisionAPS(ctx context.Context, accountID, adminID int64) (APSStatus, error) {
	return s.provisionAPSMode(ctx, accountID, adminID, false)
}

func (s *Service) provisionAPSMode(ctx context.Context, accountID, adminID int64, onlyIfMissing bool) (APSStatus, error) {
	if s.sidecar == nil {
		return APSStatus{}, applenative.ErrSidecarNotConfigured
	}
	repo, ok := s.repo.(interface {
		CompareAndSwapNativeDeviceAndAPSForAccount(context.Context, string, string, domain.NativeDevice, store.AppleAPSDevice, string, int64) error
	})
	if !ok {
		return APSStatus{}, store.ErrNativeAccountChanged
	}
	var account domain.Account
	var identity domain.NativeDeviceSecrets
	var source domain.NativeDevice
	var sourceAPS store.AppleAPSDevice
	var rawID []byte
	defer func() { clear(rawID) }()
	alreadyReady := false
	var stoppedWorker *apsWorker
	err := s.withAccountLock(ctx, accountID, func() error {
		var err error
		account, err = s.apsAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if onlyIfMissing {
			recheck, rec, existingIdentity, tokenB64, inspectErr := s.inspectSidecarDeviceBootstrap(ctx, account)
			if inspectErr != nil {
				return inspectErr
			}
			if recheck == sidecarBootstrapNone {
				alreadyReady = true
				return nil
			}
			if recheck == sidecarBootstrapSyncIdentity {
				if err := s.syncSidecarDeviceIdentityLocked(ctx, account, rec, existingIdentity, tokenB64); err != nil {
					return err
				}
				alreadyReady = true
				return nil
			}
		}
		stoppedWorker = s.detachAPSWorker(accountID, true)
		identity, rawID, err = s.loadOrCreateDeviceSecrets(ctx, account)
		if err != nil {
			return err
		}
		source, err = s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		sourceAPS, err = s.repo.GetAppleAPSDevice(ctx, accountID)
		if readinessMissing(err) {
			return nil
		}
		return err
	})
	s.waitAPSWorkerStopped(stoppedWorker)
	if err != nil {
		return APSStatus{}, err
	}
	if alreadyReady {
		return s.GetAPSStatus(ctx, accountID, adminID)
	}
	client, err := s.accountSidecar(ctx, account, identity)
	if err != nil {
		return APSStatus{}, err
	}
	mac, err := s.persistentDeviceMAC(ctx, accountID, identity)
	if err != nil {
		return APSStatus{}, err
	}
	minted, err := client.ProvisionAPS(ctx, rawID, identity.SerialNumber, applenative.ResolveDeviceHardwareProfile(identity))
	if err != nil {
		return APSStatus{}, err
	}
	keyBytes := []byte(minted.PrivateKeyPEM)
	defer clear(keyBytes)
	cred, err := applenative.ParseAPSCredentials([]byte(minted.CertificatePEM), keyBytes, s.now())
	if err != nil {
		return APSStatus{}, err
	}
	pushTokenHex := strings.ToLower(strings.TrimSpace(minted.PushTokenHex))
	pushToken, err := apsTokenFromHex(pushTokenHex)
	if err != nil || len(pushToken) != 32 {
		return APSStatus{}, applenative.ErrAPSCredential
	}
	defer clear(pushToken)
	ciphertext, err := s.cipher.EncryptAppleAPS(accountID, secure.AppleAPSSecrets{
		CertificatePEM: minted.CertificatePEM, PrivateKeyPEM: minted.PrivateKeyPEM,
		PushTokenHex: pushTokenHex, MACAddress: mac,
	})
	if err != nil {
		return APSStatus{}, err
	}
	identity.APSTokenB64 = base64.StdEncoding.EncodeToString(pushToken)
	identity.AdiPBB64 = ""
	nativeCiphertext, err := s.cipher.EncryptNativeDevice(accountID, identity, accountAppleLoginID(account))
	if err != nil {
		return APSStatus{}, err
	}
	updated := source
	updated.Provider, updated.Provisioned, updated.HasAPSCredential = "sidecar_adi", true, true
	updated.DeviceCiphertext = nativeCiphertext
	allowUnowned := sourceAPS.AccountID == 0 || !sourceAPS.Enabled || !sourceAPS.CertNotAfter.After(s.now())
	err = s.withAccountLock(ctx, accountID, func() error {
		if err := s.checkFamilyAccount(ctx, account); err != nil {
			return err
		}
		if onlyIfMissing {
			recheck, rec, existingIdentity, tokenB64, inspectErr := s.inspectSidecarDeviceBootstrap(ctx, account)
			if inspectErr != nil {
				return inspectErr
			}
			if recheck == sidecarBootstrapNone {
				return nil
			}
			if recheck == sidecarBootstrapSyncIdentity {
				return s.syncSidecarDeviceIdentityLocked(ctx, account, rec, existingIdentity, tokenB64)
			}
		}
		if err := s.runtimeProvisionFence(ctx, accountID, allowUnowned); err != nil {
			return err
		}
		if err := repo.CompareAndSwapNativeDeviceAndAPSForAccount(ctx, source.DeviceCiphertext, sourceAPS.Ciphertext, updated, store.AppleAPSDevice{
			AccountID:    accountID,
			Enabled:      true,
			CertSubject:  apsSafeSubject(cred.Subject()),
			CertNotAfter: cred.NotAfter(),
			Fingerprint:  apsFingerprint(pushTokenHex),
			Ciphertext:   ciphertext,
		}, accountAppleLoginID(account), proxyRevision(account)); err != nil {
			return err
		}
		s.removeChallenge(accountID)
		s.cancelMemberAdds(accountID)
		s.clearAccountCircles(accountID, "device_rotated")
		return nil
	})
	if err != nil {
		return APSStatus{}, err
	}
	if s.runtimeManaged() {
		_ = s.EnsureRuntimeOwner(ctx, accountID)
	}
	return s.GetAPSStatus(ctx, accountID, adminID)
}

func (s *Service) deleteSidecarProfile(ctx context.Context, accountID int64) {
	if s.sidecar == nil {
		return
	}
	rec, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil {
		return
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, rec.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return
	}
	rawID, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	if err != nil || len(rawID) != 16 {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	defer clear(rawID)
	client, err := s.selectedSidecar(cleanCtx, account)
	if err == nil {
		_ = client.DeleteProfile(cleanCtx, rawID)
	}
}

func (s *Service) GenerateTrustedDeviceCode(ctx context.Context, accountID int64) (TrustedDeviceCodeResult, error) {
	var result TrustedDeviceCodeResult
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		result, err = s.generateTrustedDeviceCodeUnlocked(ctx, accountID)
		return err
	})
	return result, err
}

func hasUnmaskedSerial(serial string) bool {
	if serial == "" {
		return false
	}
	for _, r := range serial {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' {
			return false
		}
	}
	return true
}

func matchCurrentVirtualDevice(devices []applenative.AccountDevice, serial, _ string) bool {
	serial = strings.TrimSpace(serial)
	for _, dev := range devices {
		devSerial := strings.TrimSpace(dev.SerialNumber)
		if hasUnmaskedSerial(devSerial) {
			if serial != "" && strings.EqualFold(devSerial, serial) {
				return true
			}
			continue
		}
		if dev.CurrentDevice {
			suffix := strings.TrimSpace(dev.SerialSuffix)
			if suffix == "" || serial == "" || (len(serial) >= 4 && strings.EqualFold(suffix, serial[len(serial)-4:])) {
				return true
			}
		}
	}
	return false
}

func annotateCurrentVirtualDevices(devices []applenative.AccountDevice, serial, regName string) bool {
	visible := false
	for i := range devices {
		matched := matchCurrentVirtualDevice(devices[i:i+1], serial, regName)
		devices[i].CurrentDevice = matched
		if matched {
			visible = true
		}
	}
	return visible
}

func (s *Service) RegisterTrustedDevice(ctx context.Context, accountID int64, deviceName string) (TrustedDeviceRegisterResult, error) {
	result, err := s.registerTrustedDeviceOnce(ctx, accountID, deviceName, true)
	if !errors.Is(err, applenative.ErrDeviceIdentityRequired) {
		return result, err
	}
	_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
	account, readErr := s.repo.GetAccount(ctx, accountID)
	if readErr != nil || !s.hasSavedStorePassword(ctx, account) {
		return result, err
	}
	if current, readErr := s.repo.GetNativeSession(ctx, accountID); readErr == nil {
		if recoverErr := s.recoverNativeSession(ctx, accountID, current.SessionCiphertext); recoverErr == nil {
			return s.registerTrustedDeviceOnce(ctx, accountID, deviceName, true)
		}
	}
	return result, err
}

func (s *Service) registerTrustedDeviceOnce(ctx context.Context, accountID int64, deviceName string, recordFailure bool) (TrustedDeviceRegisterResult, error) {
	if _, err := deviceNameForProfile(deviceName, domain.NativeDeviceSecrets{}); err != nil {
		return TrustedDeviceRegisterResult{}, applenative.ErrDeviceRegistration
	}
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return TrustedDeviceRegisterResult{}, ErrAccountUnavailable
	}
	var result TrustedDeviceRegisterResult
	err := func() (operationErr error) {
		defer func() {
			if operationErr != nil && ctx.Err() != nil {
				// 当调用上下文（如正在关闭的 APS worker）已被取消时，绝不反向回抢 accountLock 写入取消错误。
				return
			}
			if recordFailure || operationErr == nil {
				recCtx, recCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer recCancel()
				_ = s.withAccountLock(recCtx, accountID, func() error {
					s.recordAPSRegistrationResult(recCtx, accountID, operationErr)
					return nil
				})
			}
		}()
		ctx = withEgressObservation(ctx)
		ctx, finish, err := s.guardAccountEgress(ctx, accountID)
		if err != nil {
			return err
		}
		defer func() { finish(operationErr) }()
		// Network I/O (openFamily, RegisterDevice, ListAccountDevices) runs strictly
		// outside withAccountLock so background 10m registration never stalls foreground ops.
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer conn.close()
		deviceName, err = deviceNameForProfile(deviceName, conn.device)
		if err != nil {
			return applenative.ErrDeviceRegistration
		}
		if len(conn.creds.APSToken) != 32 {
			return ErrAPSNotConfigured
		}
		gsaClient := s.deviceGSAClient(conn)
		defer gsaClient.Close()
		if err := s.withDeviceTokenUnlocked(ctx, conn, gsaClient, applenative.TokenHeartbeat, func(token string) error {
			return gsaClient.RegisterDevice(ctx, conn.secrets.ADSID, token, deviceName, conn.creds.APSToken)
		}); err != nil {
			return err
		}
		now := s.now()
		if err := s.withAccountLock(ctx, accountID, func() error {
			return s.repo.UpdateAppleAPSRegistration(ctx, accountID, deviceName, now, accountAppleLoginID(conn.account), proxyRevision(conn.account))
		}); err != nil {
			return err
		}

		devices := []applenative.AccountDevice{}
		visible := false
		listedOK := false
		var deviceListErr error
		if deviceIdentityToken(conn) != "" {
			if listed, listErr := s.listDevicesForConnectionUnlocked(ctx, conn, gsaClient); listErr == nil {
				visible = annotateCurrentVirtualDevices(listed, conn.device.SerialNumber, deviceName)
				devices = listed
				listedOK = true
				if err := s.withAccountLock(ctx, accountID, func() error {
					return s.saveDeviceListSnapshot(ctx, conn, listed, visible)
				}); err != nil {
					return err
				}
			} else {
				deviceListErr = listErr
			}
		}
		if !listedOK {
			_ = s.withAccountLock(ctx, accountID, func() error {
				if snap, snapErr := s.repo.GetAppleDeviceListSnapshot(ctx, accountID); snapErr == nil && len(snap.Devices) > 0 {
					devices = cachedAccountDevices(snap.Devices)
					changed := false
					for i := range devices {
						matched := matchCurrentVirtualDevice(devices[i:i+1], conn.device.SerialNumber, deviceName)
						if devices[i].CurrentDevice != matched {
							devices[i].CurrentDevice = matched
							changed = true
						}
						if matched && devices[i].Name != deviceName {
							devices[i].Name = deviceName
							changed = true
						}
					}
					visible = annotateCurrentVirtualDevices(devices, conn.device.SerialNumber, deviceName)
					if changed || visible != snap.CurrentDeviceVisible {
						_ = s.saveDeviceListSnapshot(ctx, conn, devices, visible)
					}
				}
				return nil
			})
		}
		result = TrustedDeviceRegisterResult{
			Registered:           true,
			DeviceName:           deviceName,
			RegisteredAt:         now,
			CurrentDeviceVisible: visible,
			Devices:              devices,
			deviceListErr:        deviceListErr,
		}
		return nil
	}()
	if err == nil {
		_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
	}
	return result, err
}

const apsRegistrationFailureMessage = "Apple 设备注册失败，请重新注册设备"

func (s *Service) recordAPSRegistrationResult(ctx context.Context, accountID int64, registrationErr error) {
	message := ""
	if registrationErr != nil {
		message = apsRegistrationFailureMessage
	}
	s.apsMu.Lock()
	if worker := s.apsWorkers[accountID]; worker != nil {
		worker.keepaliveError = message
	}
	s.apsMu.Unlock()
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	account, err := s.repo.GetAccount(writeCtx, accountID)
	if err != nil {
		return
	}
	device, err := s.repo.GetAppleAPSDevice(writeCtx, accountID)
	if err != nil {
		return
	}
	if registrationErr == nil && device.LastError != apsRegistrationFailureMessage {
		return
	}
	device.LastError = message
	_ = s.repo.UpdateAppleAPSConnection(writeCtx, device, device.Ciphertext, accountAppleLoginID(account), proxyRevision(account))
}

func (s *Service) ListTrustedDevices(ctx context.Context, accountID int64) (TrustedDevicesResult, error) {
	result, err := s.listTrustedDevicesOnce(ctx, accountID)
	if !errors.Is(err, applenative.ErrDeviceIdentityRequired) {
		return result, err
	}
	_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
	account, readErr := s.repo.GetAccount(ctx, accountID)
	if readErr != nil || !s.hasSavedStorePassword(ctx, account) {
		return result, err
	}
	if current, readErr := s.repo.GetNativeSession(ctx, accountID); readErr == nil {
		if recoverErr := s.recoverNativeSession(ctx, accountID, current.SessionCiphertext); recoverErr == nil {
			return s.listTrustedDevicesOnce(ctx, accountID)
		}
	}
	return result, err
}

func (s *Service) listTrustedDevicesOnce(ctx context.Context, accountID int64) (TrustedDevicesResult, error) {
	var result TrustedDevicesResult
	err := s.withAccountLock(ctx, accountID, func() error {
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer conn.close()
		gsaClient := s.deviceGSAClient(conn)
		defer gsaClient.Close()
		devices, err := s.listDevicesForConnection(ctx, conn, gsaClient)
		if err != nil {
			return err
		}
		regName := ""
		if aps, apsErr := s.repo.GetAppleAPSDevice(ctx, accountID); apsErr == nil {
			regName = aps.DeviceName
		}
		visible := annotateCurrentVirtualDevices(devices, conn.device.SerialNumber, regName)
		result = TrustedDevicesResult{
			Devices:              devices,
			CurrentDeviceVisible: visible,
			RegisteredDeviceName: regName,
		}
		return s.saveDeviceListSnapshot(ctx, conn, devices, result.CurrentDeviceVisible)
	})
	return result, err
}

func sanitizeRemoveDeviceIDs(deviceIDs []string) ([]string, error) {
	seen := make(map[string]struct{}, len(deviceIDs))
	targets := make([]string, 0, len(deviceIDs))
	for _, raw := range deviceIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if len(id) > 256 || !utf8.ValidString(id) {
			return nil, store.ErrDeviceFirstInput
		}
		for _, r := range id {
			if unicode.IsControl(r) || unicode.IsSpace(r) || r == '/' || r == '?' || r == '#' || r == '\\' {
				return nil, store.ErrDeviceFirstInput
			}
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		targets = append(targets, id)
	}
	if len(targets) == 0 || len(targets) > 50 {
		return nil, store.ErrDeviceFirstInput
	}
	return targets, nil
}

func trustedDeviceRemoveFailureCode(err error) string {
	switch {
	case errors.Is(err, applenative.ErrDeviceIdentityRequired):
		return applenative.ErrDeviceIdentityRequired.Error()
	case errors.Is(err, applenative.ErrDevicePermission):
		return applenative.ErrDevicePermission.Error()
	case errors.Is(err, applenative.ErrRateLimited):
		return applenative.ErrRateLimited.Error()
	case errors.Is(err, applenative.ErrNativeSessionExpired):
		return applenative.ErrNativeSessionExpired.Error()
	case errors.Is(err, applenative.ErrDeviceRemoveFailed):
		return applenative.ErrDeviceRemoveFailed.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "REQUEST_TIMEOUT"
	default:
		return applenative.ErrUpstreamService.Error()
	}
}

func trustedDeviceRemoveFailureMessage(err error) string {
	switch {
	case errors.Is(err, applenative.ErrDeviceIdentityRequired):
		return "当前设备管理令牌已失效，请补全设备凭据后重试"
	case errors.Is(err, applenative.ErrDevicePermission):
		return "Apple 未授予移除该受信任设备的权限"
	case errors.Is(err, applenative.ErrRateLimited):
		return "Apple 请求过于频繁，请稍后重试"
	case errors.Is(err, applenative.ErrNativeSessionExpired):
		return "Apple 原生主会话已过期，请重新登录后重试"
	case errors.Is(err, applenative.ErrDeviceRemoveFailed):
		return "待移除的受信任设备标识无效"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "移除受信任设备请求超时，请刷新设备列表确认状态"
	default:
		return "Apple 未确认移除该受信任设备，请稍后重试"
	}
}

func (s *Service) RemoveTrustedDevices(ctx context.Context, accountID int64, deviceIDs []string, allowRemoveCurrent bool) (TrustedDevicesRemoveResult, error) {
	result, err := s.removeTrustedDevicesOnce(ctx, accountID, deviceIDs, allowRemoveCurrent)
	if !errors.Is(err, applenative.ErrDeviceIdentityRequired) {
		return result, err
	}
	_, _ = s.MigrateLegacyTrustedDevice(ctx, accountID)
	account, readErr := s.repo.GetAccount(ctx, accountID)
	if readErr != nil || !s.hasSavedStorePassword(ctx, account) {
		return result, err
	}
	if current, readErr := s.repo.GetNativeSession(ctx, accountID); readErr == nil {
		if recoverErr := s.recoverNativeSession(ctx, accountID, current.SessionCiphertext); recoverErr == nil {
			return s.removeTrustedDevicesOnce(ctx, accountID, deviceIDs, allowRemoveCurrent)
		}
	}
	return result, err
}

func (s *Service) removeTrustedDevicesOnce(ctx context.Context, accountID int64, deviceIDs []string, allowRemoveCurrent bool) (TrustedDevicesRemoveResult, error) {
	targets, err := sanitizeRemoveDeviceIDs(deviceIDs)
	if err != nil {
		return TrustedDevicesRemoveResult{}, err
	}
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return TrustedDevicesRemoveResult{}, ErrAccountUnavailable
	}
	var result TrustedDevicesRemoveResult
	err = func() (operationErr error) {
		ctx = withEgressObservation(ctx)
		ctx, finish, err := s.guardAccountEgress(ctx, accountID)
		if err != nil {
			return err
		}
		defer func() { finish(operationErr) }()
		// Network I/O (openFamily, ListAccountDevices, RemoveAccountDevice) runs
		// outside withAccountLock so multi-device removal never stalls foreground reads.
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer conn.close()
		gsaClient := s.deviceGSAClient(conn)
		defer gsaClient.Close()

		regName := ""
		if aps, apsErr := s.repo.GetAppleAPSDevice(ctx, accountID); apsErr == nil {
			regName = aps.DeviceName
		}

		existing, err := s.listDevicesForConnectionUnlocked(ctx, conn, gsaClient)
		if err != nil {
			return err
		}
		annotateCurrentVirtualDevices(existing, conn.device.SerialNumber, regName)

		targetSet := make(map[string]struct{}, len(targets))
		for _, id := range targets {
			targetSet[id] = struct{}{}
		}
		currentDeviceIDs := make(map[string]struct{})
		removingCurrent := false
		for _, dev := range existing {
			if _, selected := targetSet[dev.ID]; !selected {
				continue
			}
			if dev.CurrentDevice {
				removingCurrent = true
				currentDeviceIDs[dev.ID] = struct{}{}
			}
		}
		if removingCurrent && !allowRemoveCurrent {
			return ErrCurrentDeviceProtected
		}

		removedIDs := make([]string, 0, len(targets))
		failed := make([]TrustedDeviceRemoveFailure, 0)
		for _, targetID := range targets {
			delErr := s.withDeviceTokenUnlocked(ctx, conn, gsaClient, applenative.TokenAppleIDAuth, func(token string) error {
				return gsaClient.RemoveAccountDevice(ctx, conn.secrets.ADSID, token, targetID)
			})
			if delErr == nil {
				removedIDs = append(removedIDs, targetID)
				continue
			}
			if len(removedIDs) == 0 && (errors.Is(delErr, applenative.ErrDeviceIdentityRequired) ||
				errors.Is(delErr, applenative.ErrDevicePermission) ||
				errors.Is(delErr, applenative.ErrRateLimited) ||
				errors.Is(delErr, applenative.ErrNativeSessionExpired)) {
				return delErr
			}
			failed = append(failed, TrustedDeviceRemoveFailure{
				DeviceID: targetID,
				Code:     trustedDeviceRemoveFailureCode(delErr),
				Message:  trustedDeviceRemoveFailureMessage(delErr),
			})
		}

		if removingCurrent {
			removedCurrent := false
			for _, id := range removedIDs {
				if _, ok := currentDeviceIDs[id]; ok {
					removedCurrent = true
					break
				}
			}
			if removedCurrent {
				if clearer, ok := s.repo.(interface {
					ClearAppleAPSRegistration(context.Context, int64, string, int64) error
				}); ok {
					if clearErr := s.withAccountLock(ctx, accountID, func() error {
						return clearer.ClearAppleAPSRegistration(ctx, accountID, accountAppleLoginID(conn.account), proxyRevision(conn.account))
					}); clearErr != nil {
						return clearErr
					}
				}
			}
		}

		updatedDevices, listErr := s.listDevicesForConnectionUnlocked(ctx, conn, gsaClient)
		if listErr != nil {
			removedSet := make(map[string]struct{}, len(removedIDs))
			for _, id := range removedIDs {
				removedSet[id] = struct{}{}
			}
			updatedDevices = make([]applenative.AccountDevice, 0, len(existing))
			for _, dev := range existing {
				if _, removed := removedSet[dev.ID]; !removed {
					updatedDevices = append(updatedDevices, dev)
				}
			}
		}
		if updatedDevices == nil {
			updatedDevices = []applenative.AccountDevice{}
		}
		visible := annotateCurrentVirtualDevices(updatedDevices, conn.device.SerialNumber, regName)
		if snapErr := s.withAccountLock(ctx, accountID, func() error {
			return s.saveDeviceListSnapshot(ctx, conn, updatedDevices, visible)
		}); snapErr != nil {
			return snapErr
		}
		result = TrustedDevicesRemoveResult{
			Devices:              updatedDevices,
			CurrentDeviceVisible: visible,
			RegisteredDeviceName: regName,
			RemovedIDs:           removedIDs,
			Failed:               failed,
		}
		return nil
	}()
	return result, err
}

func apsKeepaliveJitterInterval(base time.Duration, randFloat func() float64) time.Duration {
	if base <= 0 {
		base = apsKeepaliveInterval
	}
	if randFloat == nil {
		randFloat = apsKeepaliveRandFloat
	}
	if randFloat == nil {
		randFloat = rand.Float64
	}
	r := randFloat()
	if r < 0 {
		r = 0
	} else if r > 1 {
		r = 1
	}
	factor := (1.0 - apsKeepaliveJitterRatio) + r*(2.0*apsKeepaliveJitterRatio)
	return time.Duration(float64(base) * factor)
}

func (s *Service) apsDeviceKeepaliveLoop(w *apsWorker, stop <-chan struct{}) {
	if s.runtimeManaged() {
		return
	}
	for {
		timer := time.NewTimer(apsKeepaliveJitterInterval(apsKeepaliveInterval, nil))
		select {
		case <-w.ctx.Done():
			timer.Stop()
			return
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
			s.apsDeviceKeepalive(w)
		}
	}
}

func (s *Service) apsDeviceKeepalive(w *apsWorker) {
	dev, err := s.repo.GetAppleAPSDevice(w.ctx, w.account.ID)
	if err != nil {
		s.setAPSKeepaliveError(w, "读取 Apple 设备注册信息失败")
		return
	}
	if !dev.DeviceRegistered {
		return
	}
	hbCtx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	_, err = s.RegisterTrustedDevice(hbCtx, w.account.ID, dev.DeviceName)
	cancel()
	if w.ctx.Err() != nil {
		return
	}
	message := ""
	if err != nil {
		message = "Apple 设备定期注册失败，请重新注册设备"
	}
	s.setAPSKeepaliveError(w, message)
}

func (s *Service) setAPSKeepaliveError(w *apsWorker, message string) {
	s.apsMu.Lock()
	defer s.apsMu.Unlock()
	if s.apsWorkers[w.account.ID] == w {
		w.keepaliveError = message
	}
}

func (s *Service) clearNativeAPSToken(ctx context.Context, accountID int64) error {
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return ErrAuthRequired
	}
	previous := device.DeviceCiphertext
	identity.APSTokenB64 = ""
	device.DeviceCiphertext, err = s.cipher.EncryptNativeDevice(accountID, identity, accountAppleLoginID(account))
	if err != nil {
		return err
	}
	return s.repo.ClearNativeDeviceAPS(ctx, accountID, previous, device.DeviceCiphertext)
}
