package applefamily

import (
	"context"
	"encoding/base64"
	"maps"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func (s *Service) accountDeviceHeaders(ctx context.Context, accountID int64, identity domain.NativeDeviceSecrets, headers map[string]string) map[string]string {
	return s.accountDeviceHeadersMode(ctx, accountID, identity, headers, s.shouldPreserveRemotePersona(ctx, accountID, identity))
}

func (s *Service) shouldPreserveRemotePersona(ctx context.Context, accountID int64, identity domain.NativeDeviceSecrets) bool {
	if s.repo != nil && accountID > 0 {
		if device, err := s.repo.GetNativeDevice(ctx, accountID); err == nil {
			if device.Provider == "sidecar_adi" {
				return false
			}
			if device.Provider == "remote_v3" {
				return true
			}
		}
	}
	return identity.AdiPBB64 != ""
}

func (s *Service) resolveAccountNativeRegion(ctx context.Context, accountID int64) string {
	if region, _ := ctx.Value(nativeRegionContextKey{}).(string); strings.TrimSpace(region) != "" {
		return strings.TrimSpace(region)
	}
	fallback := ""
	if s.repo != nil && s.cipher != nil && accountID > 0 {
		if nativeRow, err := s.repo.GetNativeSession(ctx, accountID); err == nil && nativeRow.SessionCiphertext != "" {
			if account, accErr := s.repo.GetAccount(ctx, accountID); accErr == nil {
				if secrets, decErr := s.cipher.DecryptNativeSession(accountID, nativeRow.SessionCiphertext, accountAppleLoginID(account)); decErr == nil {
					inferred := secrets.AuthoritativeRegion()
					if secrets.GSAAppSession != nil {
						secrets.GSAAppSession.Clear()
					}
					clear(secrets.GSTokens)
					if nativeRow.Status == "authenticated" && inferred != "" {
						return inferred
					}
					if inferred != "" {
						fallback = inferred
					}
				}
			}
		}
	}
	if repo, ok := s.repo.(readinessWebRepository); ok {
		if session, err := repo.GetAppleWebSession(ctx, accountID); err == nil && session.Authenticated {
			if norm := domain.NormalizeAuthoritativeRegion(session.Region); norm != "" {
				return norm
			}
		}
		if session, err := repo.GetAppleAccountSession(ctx, accountID); err == nil && session.Authenticated {
			if norm := domain.NormalizeAuthoritativeRegion(session.Region); norm != "" {
				return norm
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	if repo, ok := s.repo.(storeCredentialsRepository); ok {
		if config, err := repo.GetAccountAutoLoginConfig(ctx, accountID); err == nil {
			if norm := domain.NormalizeAuthoritativeRegion(config.Region); norm != "" {
				return norm
			}
			return strings.TrimSpace(config.Region)
		}
	}
	return ""
}

// authoritativeRegionHint 返回已确认的 iCloud 服务分区（"cn"/"global"），未知返回 ""。
// 顺序：会话服务主机(AuthoritativeRegion) > 自动登录配置的分区；CHN/CN 注册国不参与判定。
func (s *Service) authoritativeRegionHint(ctx context.Context, accountID int64, secrets domain.NativeSessionSecrets) string {
	if region := secrets.AuthoritativeRegion(); region != "" {
		return region
	}
	if s != nil && s.repo != nil && accountID > 0 {
		if repo, ok := s.repo.(storeCredentialsRepository); ok {
			if cfg, err := repo.GetAccountAutoLoginConfig(ctx, accountID); err == nil {
				return domain.NormalizeAuthoritativeRegion(cfg.Region)
			}
		}
	}
	return ""
}

// nativeRegionIsCN 判定设备头应否按贵州 cn 分区生成。权威分区优先：
// CHN/CN 注册国账号可能托管在全球 icloud.com，国家码仅在分区未知时作为回退，绝不覆盖已确认的 global。
func nativeRegionIsCN(region, countryCode string) bool {
	switch domain.NormalizeAuthoritativeRegion(region) {
	case "cn":
		return true
	case "global":
		return false
	}
	return strings.EqualFold(strings.TrimSpace(countryCode), "CN")
}

func (s *Service) syncNativeAuthoritativeRegion(ctx context.Context, accountID int64, region string) {
	norm := domain.NormalizeAuthoritativeRegion(region)
	if accountID <= 0 || norm == "" || s.repo == nil {
		return
	}
	if syncer, ok := s.repo.(interface {
		SyncAccountAutoLoginRegion(context.Context, int64, string) error
	}); ok {
		_ = syncer.SyncAccountAutoLoginRegion(ctx, accountID, norm)
	}
}

type storeSessionHintContextKey struct{}

type proxyTimezoneContextKey struct{}

type accountProxyTimezoneRepository interface {
	GetAccountProxyTimezone(ctx context.Context, accountID int64) (string, error)
}

// WithProxyTimezone 在上下文中注入已探测/绑定的代理真实 IANA 时区，优先于国别默认及随机美区时区。
func WithProxyTimezone(ctx context.Context, tz string) context.Context {
	if ctx == nil {
		return nil
	}
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return ctx
	}
	return context.WithValue(ctx, proxyTimezoneContextKey{}, tz)
}

// SetProxyTimezoneResolver 注入可选的账号级代理真实 IANA 时区解析回调。
func (s *Service) SetProxyTimezoneResolver(fn func(context.Context, int64) string) {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	s.antiBan.proxyTimezoneResolver = fn
	s.antiBan.mu.Unlock()
}

func normalizeValidIANATimezone(raw string) string {
	tz := strings.TrimSpace(raw)
	if tz == "" {
		return ""
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return ""
	}
	return tz
}

func isPlaceholderTimezone(raw string) bool {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "UTC", "ETC/UTC", "GMT", "ETC/GMT", "GMT+0", "GMT+00:00", "GMT-0", "GMT-00:00":
		return true
	default:
		return false
	}
}

func (s *Service) resolveAccountProxyTimezone(ctx context.Context, accountID int64) string {
	if ctx != nil {
		if raw, ok := ctx.Value(proxyTimezoneContextKey{}).(string); ok {
			if tz := normalizeValidIANATimezone(raw); tz != "" {
				return tz
			}
		}
	}
	if s == nil || accountID <= 0 {
		return ""
	}
	s.antiBan.mu.Lock()
	resolver := s.antiBan.proxyTimezoneResolver
	s.antiBan.mu.Unlock()
	if resolver != nil {
		if tz := normalizeValidIANATimezone(resolver(ctx, accountID)); tz != "" {
			return tz
		}
	}
	if profile, err := s.GetAccountProxyEgressProfile(ctx, accountID); err == nil &&
		profile.MatchStatus != domain.GeoMatchStatusRegionMismatch {
		if tz := normalizeValidIANATimezone(profile.Timezone); tz != "" {
			return tz
		}
	}
	if repo, ok := s.repo.(accountProxyTimezoneRepository); ok {
		if raw, err := repo.GetAccountProxyTimezone(ctx, accountID); err == nil {
			if tz := normalizeValidIANATimezone(raw); tz != "" {
				return tz
			}
		}
	}
	return ""
}

func (s *Service) resolveAccountCountryCode(ctx context.Context, accountID int64, region string) string {
	if strings.EqualFold(strings.TrimSpace(region), "cn") {
		return "CN"
	}
	if s == nil || s.repo == nil || accountID <= 0 {
		return ""
	}
	market := s.resolveAccountMarket(ctx, accountID, nil)
	return normalizeMarketCountryCode(apple.NormalizeCountryCode(market.CountryCode))
}

func (s *Service) resolveAccountStorePersona(ctx context.Context, account domain.Account) domain.DevicePersona {
	var identity domain.NativeDeviceSecrets
	if s != nil && s.repo != nil && s.cipher != nil && account.ID > 0 {
		if device, err := s.repo.GetNativeDevice(ctx, account.ID); err == nil && device.DeviceCiphertext != "" {
			if decrypted, decErr := s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, accountAppleLoginID(account)); decErr == nil {
				identity = decrypted
			}
		}
	}
	return applenative.ResolveDevicePersona(identity, s.accountDeviceHeaders(ctx, account.ID, identity, nil))
}

func (s *Service) accountDeviceHeadersMode(ctx context.Context, accountID int64, identity domain.NativeDeviceSecrets, headers map[string]string, preserveRemotePersona bool) map[string]string {
	headers = maps.Clone(headers)
	if headers == nil {
		headers = make(map[string]string)
	}
	set := func(name, value string) {
		if value == "" {
			return
		}
		for key := range headers {
			if strings.EqualFold(key, name) {
				delete(headers, key)
			}
		}
		headers[name] = value
	}
	del := func(name string) {
		for key := range headers {
			if strings.EqualFold(key, name) {
				delete(headers, key)
			}
		}
	}
	missing := func(names ...string) bool {
		for key, value := range headers {
			for _, name := range names {
				if strings.EqualFold(key, name) && strings.TrimSpace(value) != "" {
					return false
				}
			}
		}
		return true
	}

	region := s.resolveAccountNativeRegion(ctx, accountID)
	countryCode := s.resolveAccountCountryCode(ctx, accountID, region)
	proxyTZ := s.resolveAccountProxyTimezone(ctx, accountID)
	isCN := nativeRegionIsCN(region, countryCode)
	effectiveCountry := countryCode
	if effectiveCountry == "" && isCN {
		effectiveCountry = "CN"
	}

	if effectiveCountry != "" {
		appleRegion := apple.RegionGlobal
		if isCN {
			appleRegion = apple.RegionChina
		}
		profile := apple.LocaleProfileForCountry(effectiveCountry, appleRegion)
		set("X-Apple-I-Country", effectiveCountry)
		if !isCN || !missing("X-MMe-Country") {
			set("X-MMe-Country", effectiveCountry)
		}
		// 权威分区已知时始终覆写 X-Apple-Requested-Partition，避免沿用上游过期/错误分区头。
		if isCN {
			set("X-Apple-Requested-Partition", "1")
		} else {
			set("X-Apple-Requested-Partition", "0")
		}
		// 即使上游 ClearADI/remote_v3 预填了默认的 en_US，只要账号权威国别/分区非 US
		// （或权威 LocaleProfile 非 en_US），必须以账号权威 LocaleProfile 强制覆写，保持 Persona 自洽。
		nonUSAuthoritative := !strings.EqualFold(effectiveCountry, "US") || isCN || !strings.EqualFold(profile.LocaleHeader(), "en_US")
		if nonUSAuthoritative {
			set("Accept-Language", profile.Language)
			set("X-Apple-Locale", profile.LocaleHeader())
			set("X-Apple-I-Locale", profile.LocaleHeader())
			if !missing("X-MMe-Language") {
				set("X-MMe-Language", profile.Language)
			}
		} else if missing("Accept-Language", "X-MMe-Language", "X-Apple-Locale", "X-Apple-I-Locale") {
			set("Accept-Language", profile.Language)
			set("X-Apple-Locale", profile.LocaleHeader())
			set("X-Apple-I-Locale", profile.LocaleHeader())
		}

		if proxyTZ != "" {
			set("X-Apple-I-TimeZone", proxyTZ)
			set("X-Mme-Timezone", proxyTZ)
			del("X-Apple-I-TimeZone-Offset")
		} else {
			curTZ := strings.TrimSpace(lookupHeader(headers, "X-Apple-I-TimeZone"))
			if curTZ == "" {
				curTZ = strings.TrimSpace(lookupHeader(headers, "X-Mme-Timezone"))
			}
			if !strings.EqualFold(effectiveCountry, "US") {
				if isPlaceholderTimezone(curTZ) {
					set("X-Apple-I-TimeZone", profile.Timezone)
					set("X-Mme-Timezone", profile.Timezone)
					del("X-Apple-I-TimeZone-Offset")
				}
			} else if isPlaceholderTimezone(curTZ) {
				// 清除上游默认 UTC 占位，交由 ResolveDevicePersona 派生一致的确定性美区时区。
				del("X-Apple-I-TimeZone")
				del("X-Mme-Timezone")
				del("X-Apple-I-TimeZone-Offset")
			}
		}
	} else {
		if domain.NormalizeAuthoritativeRegion(region) != "" {
			if isCN {
				set("X-Apple-Requested-Partition", "1")
			} else {
				set("X-Apple-Requested-Partition", "0")
			}
		}
		if proxyTZ != "" {
			set("X-Apple-I-TimeZone", proxyTZ)
			set("X-Mme-Timezone", proxyTZ)
			del("X-Apple-I-TimeZone-Offset")
		}
	}

	if preserveRemotePersona && strings.TrimSpace(lookupHeader(headers, "X-Mme-Client-Info")) != "" && strings.TrimSpace(lookupHeader(headers, "User-Agent")) != "" {
		clientInfo := lookupHeader(headers, "X-Mme-Client-Info")
		clientInfo = strings.ReplaceAll(clientInfo, "<macOS;", "<Mac OS X;")
		set("X-Mme-Client-Info", clientInfo)
		persona := applenative.ResolveDevicePersona(identity, headers)
		if strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id")) == "" {
			set("X-Mme-Device-Id", persona.DeviceID)
		}
		remoteModel := remoteClientInfoModel(clientInfo)
		localModel := strings.TrimSpace(persona.HardwareProfile.ModelIdentifier)
		curSerial := strings.TrimSpace(lookupHeader(headers, "X-Apple-I-SRL-NO"))
		if remoteModel != "" && !strings.EqualFold(remoteModel, localModel) {
			if curSerial != "" &&
				((strings.TrimSpace(identity.SerialNumber) != "" && strings.EqualFold(curSerial, strings.TrimSpace(identity.SerialNumber))) ||
					(strings.TrimSpace(persona.SerialNumber) != "" && strings.EqualFold(curSerial, strings.TrimSpace(persona.SerialNumber)))) {
				del("X-Apple-I-SRL-NO")
			}
		} else if curSerial == "" {
			set("X-Apple-I-SRL-NO", persona.SerialNumber)
		}
		effectiveTZ := strings.TrimSpace(lookupHeader(headers, "X-Apple-I-TimeZone"))
		if effectiveTZ == "" {
			effectiveTZ = strings.TrimSpace(lookupHeader(headers, "X-Mme-Timezone"))
		}
		if effectiveTZ == "" && persona.Route.Timezone != "" {
			effectiveTZ = persona.Route.Timezone
			set("X-Apple-I-TimeZone", effectiveTZ)
		}
		if effectiveTZ != "" {
			now := time.Now()
			if s != nil && s.now != nil {
				now = s.now()
			}
			if offset := applenative.TimezoneOffsetForIANA(effectiveTZ, now); offset != "" {
				set("X-Apple-I-TimeZone-Offset", offset)
			}
		}
		return headers
	}
	persona := applenative.ResolveDevicePersona(identity, headers)
	return applenative.ApplyDevicePersonaHeaders(headers, persona)
}

func remoteClientInfoModel(clientInfo string) string {
	trimmed := strings.TrimSpace(clientInfo)
	if !strings.HasPrefix(trimmed, "<") {
		return ""
	}
	end := strings.IndexByte(trimmed, '>')
	if end <= 1 {
		return ""
	}
	model := strings.TrimSpace(trimmed[1:end])
	if model == "" || strings.ContainsAny(model, "<>; \t\r\n") {
		return ""
	}
	return model
}

func lookupHeader(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func normalizeSidecarProxyChain(proxy netproxy.Config) (string, string, error) {
	proxyURL, err := netproxy.NormalizeURL(proxy.Endpoint)
	if err != nil {
		return "", "", ErrAccountUnavailable
	}
	upstreamURL, err := netproxy.NormalizeURL(proxy.Upstream)
	if err != nil {
		return "", "", ErrAccountUnavailable
	}
	return proxyURL, upstreamURL, nil
}

func (s *Service) accountSidecar(ctx context.Context, account domain.Account, identity domain.NativeDeviceSecrets) (*applenative.DeviceSidecarClient, error) {
	client, err := s.selectedSidecar(ctx, account)
	if err != nil {
		return nil, err
	}
	proxy, requireProxy, err := s.resolveAccountEgress(ctx, account)
	if err != nil {
		return nil, err
	}
	if requireProxy && strings.TrimSpace(proxy.Endpoint) == "" {
		return nil, applenative.ErrSidecarProxyRequired
	}
	proxyURL, upstreamProxyURL, err := normalizeSidecarProxyChain(proxy)
	if err != nil {
		return nil, err
	}
	mac, err := s.persistentDeviceMAC(ctx, account.ID, identity)
	if err != nil {
		return nil, err
	}
	hwProfile := applenative.ResolveDeviceHardwareProfile(identity)
	return client.WithDeviceOptions(applenative.SidecarDeviceOptions{
		ProxyURL:         proxyURL,
		UpstreamProxyURL: upstreamProxyURL,
		UserAgent:        hwProfile.AKDUserAgent,
		OSVersion:        hwProfile.OSVersion,
		RequireProxy:     requireProxy,
		IdentityVersion:  identity.IdentityVersion,
		ProfileVersion:   identity.ProfileVersion,
		MACAddress:       mac,
	}).
		WithOperationTimeouts(applenative.SidecarOperationTimeouts{
			ProvisionAPS: max(s.cfg.NativeTimeout, 150*time.Second),
			Headers:      max(s.cfg.NativeTimeout, 110*time.Second),
			Code:         max(s.cfg.NativeTimeout, 110*time.Second),
			Snapshot:     max(s.cfg.NativeTimeout, 30*time.Second),
			Diagnostics:  5 * time.Second,
		}), nil
}

func (s *Service) persistentDeviceMAC(ctx context.Context, accountID int64, identity domain.NativeDeviceSecrets) ([]byte, error) {
	aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if err != nil && !readinessMissing(err) {
		return nil, err
	}
	if err == nil && aps.Ciphertext != "" {
		secrets, err := s.cipher.DecryptAppleAPS(accountID, aps.Ciphertext)
		if err != nil {
			return nil, ErrAuthRequired
		}
		if len(secrets.MACAddress) != 0 {
			if len(secrets.MACAddress) != 6 {
				return nil, ErrAuthRequired
			}
			return append([]byte(nil), secrets.MACAddress...), nil
		}
	}
	raw, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	defer clear(raw)
	if err != nil || len(raw) != 16 {
		return nil, ErrAuthRequired
	}
	// Legacy devices with IdentityVersion==2 and ProfileVersion<=1 (e.g.
	// upgraded accounts retaining older APS/hw_info.plist state) must keep
	// their v1 MAC derivation; only explicit ProfileVersion>=2 or
	// IdentityVersion>=3 advances the MAC formula.
	macVersion := identity.ProfileVersion
	if identity.IdentityVersion >= 3 && macVersion < 3 {
		macVersion = 3
	}
	mac := applenative.DeriveProfileMAC(raw, macVersion)
	if mac == nil {
		return nil, ErrAuthRequired
	}
	return mac, nil
}
