package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type nativeAccountTermsActivationInput struct {
	AccountID            int64
	AppleID              string
	ADSID                string
	PET                  string
	FamilyToken          string
	DeviceID             string
	APSToken             string
	Region               string
	Locale               string
	Transport            http.RoundTripper
	Headers              map[string]string
	RefreshHeaders       func(context.Context) (map[string]string, error)
	Session              *domain.NativeSessionSecrets
	AllowGenericFallback bool
}

type nativeAccountTermsActivationResult struct {
	Tokens         applenative.DelegateTokens
	HasTokens      bool
	TermsAccepted  bool
	UsedDualTerms  bool
	UsedDelegateV2 bool
}

var fallbackNACIntelSpecs = [...]struct {
	model string
	board string
}{
	{model: "MacBookPro15,1", board: "Mac-937A206F2EE63C01"},
	{model: "MacBookPro15,2", board: "Mac-827FB448E656EC26"},
	{model: "MacBookPro15,4", board: "Mac-53FDB3D8DB8CA971"},
	{model: "MacBookPro16,1", board: "Mac-E1008331FDC96864"},
	{model: "MacBookPro16,2", board: "Mac-5F9802EFE386AA28"},
	{model: "MacBookPro16,3", board: "Mac-E7203C0F68AA0004"},
	{model: "MacBookAir8,1", board: "Mac-827FAC58A8FDFA22"},
	{model: "MacBookAir8,2", board: "Mac-226CB3C6A851A671"},
	{model: "MacBookAir9,1", board: "Mac-0CFF9C7C2B63DF8D"},
	{model: "Macmini8,1", board: "Mac-7BA5B2DFE22DDD8C"},
	{model: "iMac19,1", board: "Mac-AA95B1DDAB278B95"},
	{model: "iMac20,1", board: "Mac-CFF7D910A743CAAF"},
}

func buildAccountNACHardware(identity domain.NativeDeviceSecrets) *applenative.SidecarNACHardware {
	var deviceID string
	if rawID, err := base64.StdEncoding.DecodeString(strings.TrimSpace(identity.IdentifierB64)); err == nil && len(rawID) == 16 {
		deviceID = fmt.Sprintf("%x-%x-%x-%x-%x", rawID[0:4], rawID[4:6], rawID[6:8], rawID[8:10], rawID[10:16])
		clear(rawID)
	}
	serial := strings.ToUpper(strings.TrimSpace(identity.SerialNumber))
	if deviceID == "" && (len(serial) < 10 || len(serial) > 14) {
		return nil
	}
	profile := applenative.ResolveDeviceHardwareProfile(identity)
	model := strings.TrimSpace(profile.ModelIdentifier)
	board := strings.TrimSpace(profile.BoardID)
	osBuild := strings.TrimSpace(profile.OSBuild)
	if model == "" {
		seed := sha256.Sum256([]byte("nac-intel-fallback:" + deviceID + ":" + serial))
		picked := fallbackNACIntelSpecs[int(seed[0])%len(fallbackNACIntelSpecs)]
		model = picked.model
		if board == "" {
			board = picked.board
		}
	}
	if board == "" && applenative.IsIntelMacModel(model) {
		board = "Mac-937A206F2EE63C01"
	}
	if osBuild == "" {
		osBuild = "22F8"
	}
	if len(serial) < 10 || len(serial) > 14 {
		seed := sha256.Sum256([]byte("nac-serial:" + deviceID + ":" + model))
		serial = applenative.DeriveValidIntelMacSerial(model, seed)
	}
	return &applenative.SidecarNACHardware{
		SerialNumber:    serial,
		DeviceID:        deviceID,
		IdentityVersion: identity.IdentityVersion,
		ProductName:     model,
		BoardID:         board,
		OSBuild:         osBuild,
		MLB:             applenative.DeriveOpenCoreMLB(model, serial),
	}
}

func (s *Service) optionalAccountNACAttestation(ctx context.Context, accountID int64) *applenative.SidecarNACAttestation {
	att, _ := s.optionalAccountNACAttestationWithDiag(ctx, accountID)
	return att
}

func (s *Service) optionalAccountNACAttestationWithDiag(ctx context.Context, accountID int64) (*applenative.SidecarNACAttestation, string) {
	if s == nil || s.repo == nil || accountID <= 0 {
		return nil, "nac_account_unavailable"
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return nil, "nac_account_unavailable"
	}
	proxy, requireProxy, pErr := s.resolveAccountEgress(ctx, account)
	if pErr != nil || (requireProxy && strings.TrimSpace(proxy.Endpoint) == "") {
		errMsg := ""
		if pErr != nil {
			errMsg = pErr.Error()
		}
		slog.WarnContext(ctx, "apple_native_optional_nac_proxy_unavailable",
			"account_id", accountID,
			"has_upstream", proxy.Upstream != "",
			"proxy_err", errMsg)
		return nil, "nac_sidecar_proxy_required"
	}
	var client *applenative.DeviceSidecarClient
	var nacHW *applenative.SidecarNACHardware
	if s.cipher != nil {
		if rec, dErr := s.repo.GetNativeDevice(ctx, accountID); dErr == nil && rec.DeviceCiphertext != "" {
			if identity, decErr := s.cipher.DecryptNativeDevice(accountID, rec.DeviceCiphertext, accountAppleLoginID(account)); decErr == nil {
				nacHW = buildAccountNACHardware(identity)
				if nacHW != nil {
					if macBytes, macErr := s.persistentDeviceMAC(ctx, accountID, identity); macErr == nil && len(macBytes) == 6 {
						macHex := hex.EncodeToString(macBytes)
						nacHW.MACAddressHex = macHex
						if identity.IdentityVersion >= 3 {
							nacHW.ROMHex = hex.EncodeToString(applenative.DeriveDeterministicROM(nacHW.DeviceID, nacHW.SerialNumber, macBytes))
						} else {
							nacHW.ROMHex = macHex
						}
					}
				}
				if c, cErr := s.accountSidecar(ctx, account, identity); cErr == nil {
					client = c
				} else {
					slog.WarnContext(ctx, "apple_native_optional_nac_sidecar_unavailable", "account_id", accountID, "error", cErr.Error())
					if errors.Is(cErr, ErrDedicatedProxyRequired) || errors.Is(cErr, applenative.ErrSidecarProxyRequired) || errors.Is(cErr, ErrAccountUnavailable) {
						return nil, "nac_sidecar_proxy_required"
					}
				}
			}
		}
	}
	if client == nil {
		hwProfile := applenative.ResolveDeviceHardwareProfile(domain.NativeDeviceSecrets{})
		c, cErr := s.selectedSidecar(ctx, account)
		if cErr != nil || c == nil {
			return nil, "nac_sidecar_unconfigured"
		}
		opts := applenative.SidecarDeviceOptions{
			UserAgent: hwProfile.AKDUserAgent,
			OSVersion: hwProfile.OSVersion,
		}
		if requireProxy {
			proxyURL, upstreamProxyURL, normErr := normalizeSidecarProxyChain(proxy)
			if normErr != nil {
				return nil, "nac_sidecar_proxy_required"
			}
			opts.ProxyURL = proxyURL
			opts.UpstreamProxyURL = upstreamProxyURL
			opts.RequireProxy = true
		} else if strings.TrimSpace(proxy.Endpoint) != "" || strings.TrimSpace(proxy.Upstream) != "" {
			proxyURL, upstreamProxyURL, normErr := normalizeSidecarProxyChain(proxy)
			if normErr != nil {
				return nil, "nac_sidecar_proxy_required"
			}
			opts.ProxyURL = proxyURL
			opts.UpstreamProxyURL = upstreamProxyURL
		}
		client = c.WithDeviceOptions(opts)
	}
	att, reason, err := client.GenerateNACAttestationWithDiag(ctx, "account-"+strconv.FormatInt(accountID, 10), nacHW)
	if err != nil {
		slog.WarnContext(ctx, "apple_native_optional_nac_failed", "account_id", accountID, "nac_reason", reason)
		return nil, reason
	}
	return att, reason
}

func (s *Service) expectedAccountPlatformUUID(ctx context.Context, accountID int64) string {
	if s == nil || s.repo == nil || s.cipher == nil || accountID <= 0 {
		return ""
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return ""
	}
	rec, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil || rec.DeviceCiphertext == "" {
		return ""
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, rec.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return ""
	}
	rawID, err := base64.StdEncoding.DecodeString(strings.TrimSpace(identity.IdentifierB64))
	if err != nil || len(rawID) != 16 {
		return ""
	}
	rawUUID := fmt.Sprintf("%x-%x-%x-%x-%x", rawID[0:4], rawID[4:6], rawID[6:8], rawID[8:10], rawID[10:16])
	clear(rawID)
	platformUUID, _ := applenative.DeriveDeviceHardwareUUIDs(rawUUID, identity.IdentityVersion)
	return platformUUID
}

func (s *Service) optionalAccountAPSTokenHex(ctx context.Context, accountID int64) string {
	if s == nil || s.repo == nil || s.cipher == nil || accountID <= 0 {
		return ""
	}
	row, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if err != nil || !row.Enabled || row.Ciphertext == "" {
		return ""
	}
	creds, err := s.cipher.DecryptAppleAPS(accountID, row.Ciphertext)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(creds.PushTokenHex)
}

func stopDelegateActivation(err error) bool {
	return isSetupRateLimitedError(err) ||
		errors.Is(err, applenative.ErrNativeTermsMismatch) ||
		applenative.IsNACRefreshFailedDelegateError(err) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

var errNACPlatformUUIDMismatch = fmt.Errorf("%w: NAC_PLATFORM_UUID_MISMATCH", applenative.ErrNativeTermsMismatch)

func maskUUIDForLog(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if len(u) <= 8 {
		return "****"
	}
	return u[:4] + "****" + u[len(u)-4:]
}

func (s *Service) loginNativeDelegates(ctx context.Context, account domain.Account, state *applenative.GSALogin, transport http.RoundTripper, headers map[string]string, client *applenative.GSAClient) (applenative.DelegateTokens, error) {
	appleID := accountAppleLoginID(account)
	pet := strings.TrimSpace(state.PasswordEquivalentToken())
	adsid := strings.TrimSpace(state.ADSID)
	region := s.resolveAccountNativeRegion(ctx, account.ID)
	delegate, err := applenative.LoginDelegatesWithRegion(ctx, transport, s.cfg.NativeTimeout, region, headers, appleID, adsid, pet)
	if !errors.Is(err, applenative.ErrDelegateRejected) || pet == "" || adsid == "" || stopDelegateActivation(err) {
		return delegate, err
	}
	if ctx.Err() != nil {
		return delegate, ctx.Err()
	}
	activation, actErr := s.acceptNativeTermsAndActivateDelegates(ctx, nativeAccountTermsActivationInput{
		AccountID:      account.ID,
		AppleID:        appleID,
		ADSID:          adsid,
		PET:            pet,
		FamilyToken:    state.Tokens[applenative.TokenFamily],
		DeviceID:       strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id")),
		Region:         region,
		Transport:      transport,
		Headers:        headers,
		RefreshHeaders: client.Headers,
	})
	if activation.HasTokens {
		return activation.Tokens, nil
	}
	_, actNACReason, _ := applenative.DelegateNACDiagnostics(actErr)
	actOABSConfigErr := applenative.IsOABSConfigNACReason(actNACReason)
	actProvenOrUnknown3005 := applenative.IsInvalidMacIdentityDelegateError(actErr) && !applenative.IsUnprovenInvalidMacIdentityDelegateError(actErr)
	if stopDelegateActivation(actErr) || isHardwareQualificationUnsupportedError(actErr) || actOABSConfigErr || actProvenOrUnknown3005 || applenative.IsNACRefreshFailedDelegateError(actErr) {
		if isHardwareQualificationUnsupportedError(actErr) {
			slog.WarnContext(ctx, "apple_native_dual_terms_activation_fallback",
				"account_id", account.ID, "stage", "delegate_rejected",
				"terms_accepted", activation.TermsAccepted, "error_category", post2FAFailureSummary(actErr))
		}
		return delegate, actErr
	}
	if actErr != nil {
		slog.WarnContext(ctx, "apple_native_dual_terms_activation_fallback",
			"account_id", account.ID, "stage", "delegate_rejected",
			"terms_accepted", activation.TermsAccepted, "error_category", post2FAFailureSummary(actErr))
	}
	return delegate, applenative.PreferDelegateError(err, actErr)
}

func isExternalHardwareSource(source string) bool {
	return source == "oabs_export" || source == "shared_pool"
}

func alignHeadersPlatformUUID(headers map[string]string, platformUUID, expectedPlatformUUID, hardwareSource string, accountIDs ...int64) (string, error) {
	var accountID int64
	if len(accountIDs) > 0 {
		accountID = accountIDs[0]
	}
	existing := strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id"))
	clean := strings.TrimSpace(platformUUID)
	if clean == "" {
		return existing, nil
	}
	expected := strings.TrimSpace(expectedPlatformUUID)
	if !isExternalHardwareSource(hardwareSource) && ((expected != "" && !strings.EqualFold(clean, expected)) ||
		(expected == "" && existing != "" && !strings.EqualFold(clean, existing))) {
		slog.Warn("apple_native_nac_platform_uuid_mismatch",
			"account_id", accountID,
			"conflict_type", "foreign_platform_uuid",
			"hardware_source", hardwareSource,
			"nac_uuid", maskUUIDForLog(clean),
			"expected_uuid", maskUUIDForLog(expected),
			"existing_uuid", maskUUIDForLog(existing))
		return "", errNACPlatformUUIDMismatch
	}
	if isExternalHardwareSource(hardwareSource) && !strings.EqualFold(clean, existing) {
		slog.Info("apple_native_nac_external_platform_uuid_selected",
			"account_id", accountID,
			"hardware_source", hardwareSource, "nac_uuid", maskUUIDForLog(clean),
			"existing_uuid", maskUUIDForLog(existing))
	}
	if headers != nil {
		var hasLegacyLU bool
		for key := range headers {
			if strings.EqualFold(key, "X-Apple-MD-LU") {
				hasLegacyLU = true
				delete(headers, key)
			} else if strings.EqualFold(key, "X-Mme-Device-Id") || strings.EqualFold(key, "X-Apple-I-MD-LU") {
				delete(headers, key)
			}
		}
		headers["X-Mme-Device-Id"] = clean
		lu := applenative.AnisetteMDLUFromUUID(clean)
		headers["X-Apple-I-MD-LU"] = lu
		if hasLegacyLU {
			headers["X-Apple-MD-LU"] = lu
		}
	}
	return clean, nil
}

func isStrongTermsReceipt(value string) bool {
	trimmed := strings.TrimSpace(value)
	return trimmed != "" && !strings.EqualFold(trimmed, "true")
}

func dstHasNonEmptyCookie(dst http.CookieJar, target *url.URL, name string) bool {
	if dst == nil || target == nil {
		return false
	}
	for _, existing := range dst.Cookies(target) {
		if existing != nil && strings.EqualFold(strings.TrimSpace(existing.Name), name) && strings.TrimSpace(existing.Value) != "" {
			return true
		}
	}
	return false
}

type cookieSlotKey struct {
	domain string
	path   string
	name   string
}

func defaultCookiePath(uriPath string) string {
	if !strings.HasPrefix(uriPath, "/") {
		return "/"
	}
	lastSlash := strings.LastIndexByte(uriPath, '/')
	if lastSlash <= 0 {
		return "/"
	}
	return uriPath[:lastSlash]
}

func canonicalCookieSlot(u *url.URL, c *http.Cookie) (cookieSlotKey, bool) {
	if u == nil || c == nil {
		return cookieSlotKey{}, false
	}
	name := strings.ToLower(strings.TrimSpace(c.Name))
	if name == "" {
		return cookieSlotKey{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return cookieSlotKey{}, false
	}
	domainAttr := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(c.Domain), "."), "."))
	effectiveDomain := host
	if domainAttr != "" {
		if host != domainAttr && !strings.HasSuffix(host, "."+domainAttr) {
			return cookieSlotKey{}, false
		}
		effectiveDomain = domainAttr
	}
	effectivePath := strings.TrimSpace(c.Path)
	if effectivePath == "" || !strings.HasPrefix(effectivePath, "/") {
		effectivePath = defaultCookiePath(u.Path)
	}
	return cookieSlotKey{
		domain: effectiveDomain,
		path:   effectivePath,
		name:   name,
	}, true
}

func cookiePathPrefixes(p string) []string {
	cleaned := strings.TrimSpace(p)
	if cleaned == "" || !strings.HasPrefix(cleaned, "/") {
		return []string{"/"}
	}
	out := []string{"/"}
	seen := map[string]struct{}{"/": {}}
	add := func(v string) {
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	trimmed := strings.TrimRight(cleaned, "/")
	if trimmed == "" {
		return out
	}
	parts := strings.Split(strings.TrimPrefix(trimmed, "/"), "/")
	cur := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		cur += "/" + part
		add(cur)
		add(cur + "/")
	}
	return out
}

func cookieDomainMatchesHost(domain, host string) bool {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(domain), "."), "."))
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if d == "" || h == "" {
		return false
	}
	return h == d || strings.HasSuffix(h, "."+d)
}

func hostParentDomains(host string) []string {
	parts := strings.Split(strings.ToLower(strings.TrimSuffix(host, ".")), ".")
	if len(parts) < 3 {
		return nil
	}
	out := make([]string, 0, len(parts)-2)
	for i := 1; i <= len(parts)-2; i++ {
		out = append(out, strings.Join(parts[i:], "."))
	}
	return out
}

func revokeTermsCookieInJar(dst http.CookieJar, u *url.URL, rawCookie *http.Cookie, slot cookieSlotKey) {
	if dst == nil || u == nil {
		return
	}
	scopeURL := *u
	scopeURL.Path = slot.path
	if scopeURL.Path == "" || !strings.HasPrefix(scopeURL.Path, "/") {
		scopeURL.Path = "/"
	}
	scopeURL.RawPath = ""
	scopeURL.RawQuery = ""
	scopeURL.Fragment = ""

	nameSet := make(map[string]struct{}, 2)
	if rawCookie != nil {
		if n := strings.TrimSpace(rawCookie.Name); n != "" {
			nameSet[n] = struct{}{}
		}
	}
	for _, existing := range dst.Cookies(&scopeURL) {
		if existing != nil && strings.EqualFold(strings.TrimSpace(existing.Name), "termsAccepted") {
			nameSet[existing.Name] = struct{}{}
		}
	}
	if len(nameSet) == 0 {
		nameSet["termsAccepted"] = struct{}{}
	}

	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	domains := []string{""}
	if slot.domain == host {
		domains = []string{"", host}
	} else if slot.domain != "" {
		domains = []string{"." + slot.domain}
	}

	expired := time.Unix(0, 0).UTC()
	var removals []*http.Cookie
	for name := range nameSet {
		for _, dom := range domains {
			removals = append(removals, &http.Cookie{
				Name:    name,
				Value:   "",
				Path:    scopeURL.Path,
				Domain:  dom,
				MaxAge:  -1,
				Expires: expired,
			})
		}
	}
	dst.SetCookies(&scopeURL, removals)
}

func mergeCapturedTermsCookies(dst http.CookieJar, captured []applenative.CapturedTermsCookie, extraOrigins ...string) {
	if dst == nil || len(captured) == 0 {
		return
	}
	type parsedEntry struct {
		url    *url.URL
		cookie *http.Cookie
	}
	entries := make([]parsedEntry, 0, len(captured))
	for _, raw := range captured {
		if raw.Cookie == nil || strings.TrimSpace(raw.Cookie.Name) == "" {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(raw.URL))
		if err != nil || u.Scheme == "" || u.Host == "" {
			continue
		}
		cp := *raw.Cookie
		entries = append(entries, parsedEntry{url: u, cookie: &cp})
	}
	if len(entries) == 0 {
		return
	}

	// Snapshot pre-existing dst cookies before mutating dst so same-flow Set-Cookie updates
	// can supersede earlier cookies from the same capture while never overwriting prior dst sessions.
	skipNonTerms := make([]bool, len(entries))
	for i, entry := range entries {
		name := strings.TrimSpace(entry.cookie.Name)
		if strings.EqualFold(name, "termsAccepted") {
			continue
		}
		if dstHasNonEmptyCookie(dst, entry.url, name) {
			skipNonTerms[i] = true
			continue
		}
		if p := strings.TrimSpace(entry.cookie.Path); strings.HasPrefix(p, "/") {
			scopeURL := *entry.url
			scopeURL.Path = p
			scopeURL.RawPath = ""
			scopeURL.RawQuery = ""
			scopeURL.Fragment = ""
			if dstHasNonEmptyCookie(dst, &scopeURL, name) {
				skipNonTerms[i] = true
			}
		}
	}

	type liveTermsEntry struct {
		originKey string
		sourceURL *url.URL
		root      *url.URL
		slot      cookieSlotKey
		cookie    *http.Cookie
		seq       int
	}
	liveTermsSlots := make(map[cookieSlotKey]liveTermsEntry)
	now := time.Now()
	for i, entry := range entries {
		name := strings.TrimSpace(entry.cookie.Name)
		if strings.EqualFold(name, "termsAccepted") {
			slot, ok := canonicalCookieSlot(entry.url, entry.cookie)
			if !ok {
				continue
			}
			val := strings.TrimSpace(entry.cookie.Value)
			expiredByTime := entry.cookie.MaxAge == 0 && !entry.cookie.Expires.IsZero() && !entry.cookie.Expires.After(now)
			deleted := val == "" || entry.cookie.MaxAge < 0 || expiredByTime
			if deleted {
				delete(liveTermsSlots, slot)
				revokeTermsCookieInJar(dst, entry.url, entry.cookie, slot)
				continue
			}
			originKey := strings.ToLower(entry.url.Scheme + "://" + entry.url.Host)
			r := *entry.url
			r.Path, r.RawPath, r.RawQuery, r.Fragment = "/", "", "", ""
			cp := *entry.cookie
			liveTermsSlots[slot] = liveTermsEntry{
				originKey: originKey,
				sourceURL: entry.url,
				root:      &r,
				slot:      slot,
				cookie:    &cp,
				seq:       i,
			}
			continue
		}
		if skipNonTerms[i] {
			continue
		}
		cp := *entry.cookie
		dst.SetCookies(entry.url, []*http.Cookie{&cp})
	}

	liveTermsList := make([]liveTermsEntry, 0, len(liveTermsSlots))
	for _, item := range liveTermsSlots {
		liveTermsList = append(liveTermsList, item)
	}
	if len(liveTermsList) == 0 {
		return
	}

	delegatePaths := []string{
		"/setup/signin/v2/login",
		"/setup/prefpane/loginDelegates",
		"/setup/iosbuddy/loginDelegates",
	}
	defaultDelegateHosts := []string{
		"setup.icloud.com",
		"setup.icloud.com.cn",
	}

	isDomainCookieEntry := func(item liveTermsEntry) bool {
		if item.root == nil || item.cookie == nil {
			return false
		}
		return strings.TrimSpace(item.cookie.Domain) != "" && item.slot.domain != ""
	}
	termsEntryCoversHost := func(item liveTermsEntry, targetScheme, targetHost string) bool {
		if item.root == nil || item.cookie == nil {
			return false
		}
		if !strings.EqualFold(item.root.Scheme, targetScheme) {
			return false
		}
		itemHost := strings.ToLower(strings.TrimSuffix(item.root.Hostname(), "."))
		if strings.TrimSpace(item.cookie.Domain) == "" {
			return itemHost == targetHost
		}
		return cookieDomainMatchesHost(item.slot.domain, targetHost)
	}

	// Phase 1: discover every target host covered by surviving liveTermsSlots and
	// resolve each host's own winning receipt independently before mutating dst.
	targetRootsByKey := make(map[string]*url.URL)
	addTargetRoot := func(u *url.URL) {
		if u == nil || u.Scheme == "" || u.Host == "" {
			return
		}
		key := strings.ToLower(u.Scheme + "://" + u.Host)
		if _, exists := targetRootsByKey[key]; exists {
			return
		}
		cp := *u
		cp.Path, cp.RawPath, cp.RawQuery, cp.Fragment = "/", "", "", ""
		targetRootsByKey[key] = &cp
	}
	for _, item := range liveTermsList {
		addTargetRoot(item.root)
		if !isDomainCookieEntry(item) {
			continue
		}
		for _, h := range defaultDelegateHosts {
			if cookieDomainMatchesHost(item.slot.domain, h) {
				addTargetRoot(&url.URL{Scheme: item.root.Scheme, Host: h, Path: "/"})
			}
		}
		for _, rawOrigin := range extraOrigins {
			if u, err := url.Parse(strings.TrimSpace(rawOrigin)); err == nil && u.Scheme != "" && u.Host != "" {
				if strings.EqualFold(u.Scheme, item.root.Scheme) && cookieDomainMatchesHost(item.slot.domain, u.Hostname()) {
					addTargetRoot(u)
				}
			}
		}
		for _, entry := range entries {
			if entry.url != nil && strings.EqualFold(entry.url.Scheme, item.root.Scheme) && cookieDomainMatchesHost(item.slot.domain, entry.url.Hostname()) {
				addTargetRoot(entry.url)
			}
		}
	}

	orderedTargetKeys := make([]string, 0, len(targetRootsByKey))
	for key := range targetRootsByKey {
		orderedTargetKeys = append(orderedTargetKeys, key)
	}
	sort.Strings(orderedTargetKeys)

	type hostTermsDecision struct {
		originKey string
		root      *url.URL
		host      string
		winner    liveTermsEntry
		hasWinner bool
		skip      bool
	}
	probePaths := append([]string{"/"}, delegatePaths...)
	decisions := make([]hostTermsDecision, 0, len(orderedTargetKeys))
	decisionByKey := make(map[string]hostTermsDecision, len(orderedTargetKeys))
	for _, key := range orderedTargetKeys {
		targetRoot := targetRootsByKey[key]
		targetHost := strings.ToLower(strings.TrimSuffix(targetRoot.Hostname(), "."))
		var best liveTermsEntry
		found := false
		for _, item := range liveTermsList {
			if !termsEntryCoversHost(item, targetRoot.Scheme, targetHost) {
				continue
			}
			if !found {
				best = item
				found = true
				continue
			}
			itemStrong := isStrongTermsReceipt(item.cookie.Value)
			bestStrong := isStrongTermsReceipt(best.cookie.Value)
			if (itemStrong && !bestStrong) || (itemStrong == bestStrong && item.seq > best.seq) {
				best = item
			}
		}
		dec := hostTermsDecision{
			originKey: key,
			root:      targetRoot,
			host:      targetHost,
			winner:    best,
			hasWinner: found,
		}
		if found {
			hasExistingStrong := false
			for _, p := range probePaths {
				probeURL := *targetRoot
				probeURL.Path = p
				for _, existing := range dst.Cookies(&probeURL) {
					if existing != nil && strings.EqualFold(existing.Name, "termsAccepted") && isStrongTermsReceipt(existing.Value) {
						hasExistingStrong = true
						break
					}
				}
				if hasExistingStrong {
					break
				}
			}
			if hasExistingStrong && !isStrongTermsReceipt(best.cookie.Value) {
				dec.skip = true
			}
		}
		decisions = append(decisions, dec)
		decisionByKey[key] = dec
	}

	// Determine whether a shared-domain winner is unanimous across all covered target hosts.
	// If any covered host selects a different receipt (e.g., a newer host-only receipt) or skips
	// due to strong-receipt protection, emit per-host host-only cookies instead so no host receives
	// duplicate termsAccepted cookies or loses its winning receipt.
	canEmitShared := func(item liveTermsEntry) bool {
		if !isDomainCookieEntry(item) {
			return false
		}
		for _, dec := range decisions {
			if !strings.EqualFold(dec.root.Scheme, item.root.Scheme) || !cookieDomainMatchesHost(item.slot.domain, dec.host) {
				continue
			}
			if dec.skip || !dec.hasWinner || dec.winner.slot != item.slot || dec.winner.seq != item.seq {
				return false
			}
		}
		return true
	}

	// Phase 2a: snapshot any unaffected sibling delegate hosts that currently rely on a parent-domain
	// termsAccepted cookie in dst, then perform ALL stale-slot cleanup before ANY writes.
	activeUpdates := make([]hostTermsDecision, 0, len(decisions))
	for _, dec := range decisions {
		if dec.hasWinner && !dec.skip {
			activeUpdates = append(activeUpdates, dec)
		}
	}
	if len(activeUpdates) == 0 {
		return
	}

	clearPathsByKey := make(map[string]map[string]struct{}, len(activeUpdates))
	for _, dec := range activeUpdates {
		clearPaths := map[string]struct{}{"/": {}}
		for _, dp := range delegatePaths {
			for _, prefix := range cookiePathPrefixes(dp) {
				clearPaths[prefix] = struct{}{}
			}
		}
		for _, item := range liveTermsList {
			if termsEntryCoversHost(item, dec.root.Scheme, dec.host) {
				for _, prefix := range cookiePathPrefixes(item.slot.path) {
					clearPaths[prefix] = struct{}{}
				}
			}
		}
		clearPathsByKey[dec.originKey] = clearPaths
	}

	// Collect sibling hosts that are NOT being updated so parent-domain cleanup never strips
	// a pre-existing parent-domain receipt they still rely on.
	preservedRootsByKey := make(map[string]*url.URL)
	addPreservedCandidate := func(u *url.URL) {
		if u == nil || u.Scheme == "" || u.Host == "" {
			return
		}
		key := strings.ToLower(u.Scheme + "://" + u.Host)
		if dec, exists := decisionByKey[key]; exists && dec.hasWinner && !dec.skip {
			return
		}
		if _, exists := preservedRootsByKey[key]; exists {
			return
		}
		cp := *u
		cp.Path, cp.RawPath, cp.RawQuery, cp.Fragment = "/", "", "", ""
		preservedRootsByKey[key] = &cp
	}
	for _, dec := range decisions {
		if dec.skip {
			addPreservedCandidate(dec.root)
		}
	}
	for _, dec := range activeUpdates {
		for _, parent := range hostParentDomains(dec.host) {
			for _, h := range defaultDelegateHosts {
				if cookieDomainMatchesHost(parent, h) {
					addPreservedCandidate(&url.URL{Scheme: dec.root.Scheme, Host: h, Path: "/"})
				}
			}
			for _, rawOrigin := range extraOrigins {
				if u, err := url.Parse(strings.TrimSpace(rawOrigin)); err == nil && u.Scheme != "" && u.Host != "" {
					if strings.EqualFold(u.Scheme, dec.root.Scheme) && cookieDomainMatchesHost(parent, u.Hostname()) {
						addPreservedCandidate(u)
					}
				}
			}
			for _, entry := range entries {
				if entry.url != nil && strings.EqualFold(entry.url.Scheme, dec.root.Scheme) && cookieDomainMatchesHost(parent, entry.url.Hostname()) {
					addPreservedCandidate(entry.url)
				}
			}
		}
	}

	type preservedHostReceipt struct {
		root           *url.URL
		cookie         *http.Cookie
		expectedByPath map[string]string
	}
	preservedSnapshots := make(map[string]preservedHostReceipt)
	for key, otherRoot := range preservedRootsByKey {
		var bestExisting *http.Cookie
		expectedByPath := make(map[string]string)
		for _, p := range probePaths {
			probeURL := *otherRoot
			probeURL.Path = p
			var pathBest *http.Cookie
			for _, ck := range dst.Cookies(&probeURL) {
				if ck == nil || !strings.EqualFold(ck.Name, "termsAccepted") || strings.TrimSpace(ck.Value) == "" {
					continue
				}
				if pathBest == nil || (isStrongTermsReceipt(ck.Value) && !isStrongTermsReceipt(pathBest.Value)) {
					cp := *ck
					pathBest = &cp
				}
			}
			if pathBest != nil {
				expectedByPath[p] = strings.TrimSpace(pathBest.Value)
				if bestExisting == nil || (isStrongTermsReceipt(pathBest.Value) && !isStrongTermsReceipt(bestExisting.Value)) {
					cp := *pathBest
					bestExisting = &cp
				}
			}
		}
		if bestExisting != nil {
			preservedSnapshots[key] = preservedHostReceipt{
				root:           otherRoot,
				cookie:         bestExisting,
				expectedByPath: expectedByPath,
			}
		}
	}

	// Execute all cleanup across every host scheduled for update.
	for _, dec := range activeUpdates {
		clearPaths := clearPathsByKey[dec.originKey]
		parentDomains := hostParentDomains(dec.host)
		for p := range clearPaths {
			revokeTermsCookieInJar(dst, dec.root, dec.winner.cookie, cookieSlotKey{
				domain: dec.winner.slot.domain,
				path:   p,
				name:   dec.winner.slot.name,
			})
			if dec.host != "" && dec.winner.slot.domain != dec.host {
				revokeTermsCookieInJar(dst, dec.root, dec.winner.cookie, cookieSlotKey{
					domain: dec.host,
					path:   p,
					name:   dec.winner.slot.name,
				})
			}
			for _, parent := range parentDomains {
				if parent == dec.winner.slot.domain {
					continue
				}
				probeURL := *dec.root
				probeURL.Path = p
				stillHasTerms := false
				for _, ck := range dst.Cookies(&probeURL) {
					if ck != nil && strings.EqualFold(ck.Name, "termsAccepted") {
						stillHasTerms = true
						break
					}
				}
				if !stillHasTerms {
					break
				}
				revokeTermsCookieInJar(dst, dec.root, dec.winner.cookie, cookieSlotKey{
					domain: parent,
					path:   p,
					name:   dec.winner.slot.name,
				})
			}
		}
	}

	// Phase 2b: restore any preserved non-updated host receipt that lost its parent-domain backing
	// (comparing each pre-existing path's best value/strength before vs after cleanup so a leftover
	// weak "true" cannot mask a stripped strong parent receipt, while untouched hosts stay intact),
	// then emit every active host's final winning receipt.
	orderedPreservedKeys := make([]string, 0, len(preservedSnapshots))
	for key := range preservedSnapshots {
		orderedPreservedKeys = append(orderedPreservedKeys, key)
	}
	sort.Strings(orderedPreservedKeys)
	restoreClearPaths := map[string]struct{}{"/": {}}
	for _, dp := range delegatePaths {
		for _, prefix := range cookiePathPrefixes(dp) {
			restoreClearPaths[prefix] = struct{}{}
		}
	}
	for _, key := range orderedPreservedKeys {
		snap := preservedSnapshots[key]
		needsRestore := false
		for p, expectedVal := range snap.expectedByPath {
			probeURL := *snap.root
			probeURL.Path = p
			wantStrong := isStrongTermsReceipt(expectedVal)
			pathStillHasExpected := false
			for _, ck := range dst.Cookies(&probeURL) {
				if ck == nil || !strings.EqualFold(ck.Name, "termsAccepted") {
					continue
				}
				val := strings.TrimSpace(ck.Value)
				if val == expectedVal && (!wantStrong || isStrongTermsReceipt(val)) {
					pathStillHasExpected = true
					break
				}
			}
			if !pathStillHasExpected {
				needsRestore = true
				break
			}
		}
		if needsRestore {
			snapHost := strings.ToLower(strings.TrimSuffix(snap.root.Hostname(), "."))
			for p := range restoreClearPaths {
				revokeTermsCookieInJar(dst, snap.root, snap.cookie, cookieSlotKey{
					domain: snapHost,
					path:   p,
					name:   strings.ToLower(strings.TrimSpace(snap.cookie.Name)),
				})
			}
			restored := *snap.cookie
			restored.Domain = ""
			restored.Path = "/"
			dst.SetCookies(snap.root, []*http.Cookie{&restored})
		}
	}

	emittedShared := make(map[string]struct{})
	for _, dec := range activeUpdates {
		if canEmitShared(dec.winner) {
			sharedKey := strings.ToLower(dec.winner.root.Scheme) + "://" + dec.winner.slot.domain
			if _, already := emittedShared[sharedKey]; already {
				continue
			}
			emittedShared[sharedKey] = struct{}{}
			candidate := *dec.winner.cookie
			candidate.Path = "/"
			dst.SetCookies(dec.winner.root, []*http.Cookie{&candidate})
			continue
		}
		candidate := *dec.winner.cookie
		candidate.Domain = ""
		candidate.Path = "/"
		dst.SetCookies(dec.root, []*http.Cookie{&candidate})
	}
}

func mergeCookieJars(dst, src http.CookieJar, rawURLs []string) {
	if dst == nil || src == nil {
		return
	}
	seen := make(map[string]struct{}, len(rawURLs))
	parsedURLs := make([]*url.URL, 0, len(rawURLs))
	for _, raw := range rawURLs {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Scheme == "" || u.Host == "" {
			continue
		}
		key := u.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		parsedURLs = append(parsedURLs, u)
	}
	// Preserve path scope for regular cookies and never overwrite existing dst session cookies.
	// Promote only termsAccepted to origin root so /setup/signin/v2/login and /setup/prefpane/loginDelegates
	// can reuse server-issued receipts without letting a generic "true" clobber a signed receipt.
	bestTermsByOrigin := make(map[string]*http.Cookie)
	rootByOrigin := make(map[string]*url.URL)
	for _, u := range parsedURLs {
		cookies := src.Cookies(u)
		if len(cookies) == 0 {
			continue
		}
		existingNames := make(map[string]struct{})
		for _, existing := range dst.Cookies(u) {
			if existing != nil && strings.TrimSpace(existing.Name) != "" && strings.TrimSpace(existing.Value) != "" {
				existingNames[strings.ToLower(strings.TrimSpace(existing.Name))] = struct{}{}
			}
		}
		originKey := strings.ToLower(u.Scheme + "://" + u.Host)
		root := rootByOrigin[originKey]
		if root == nil {
			r := *u
			r.Path, r.RawPath, r.RawQuery, r.Fragment = "/", "", "", ""
			root = &r
			rootByOrigin[originKey] = root
		}
		scopedNonTerms := make([]*http.Cookie, 0, len(cookies))
		for _, cookie := range cookies {
			if cookie == nil || strings.TrimSpace(cookie.Name) == "" {
				continue
			}
			if strings.EqualFold(cookie.Name, "termsAccepted") {
				val := strings.TrimSpace(cookie.Value)
				if val == "" {
					continue
				}
				prev := bestTermsByOrigin[originKey]
				if prev == nil || (isStrongTermsReceipt(val) && !isStrongTermsReceipt(prev.Value)) {
					copyCookie := *cookie
					copyCookie.Path = "/"
					bestTermsByOrigin[originKey] = &copyCookie
				}
				continue
			}
			if _, exists := existingNames[strings.ToLower(strings.TrimSpace(cookie.Name))]; exists {
				continue
			}
			copyCookie := *cookie
			scopedNonTerms = append(scopedNonTerms, &copyCookie)
		}
		if len(scopedNonTerms) > 0 {
			dst.SetCookies(u, scopedNonTerms)
		}
	}
	for originKey, candidate := range bestTermsByOrigin {
		root := rootByOrigin[originKey]
		if root == nil || candidate == nil {
			continue
		}
		var existingRoot *http.Cookie
		for _, existing := range dst.Cookies(root) {
			if existing != nil && strings.EqualFold(existing.Name, "termsAccepted") && strings.TrimSpace(existing.Value) != "" {
				existingRoot = existing
				break
			}
		}
		if existingRoot != nil && isStrongTermsReceipt(existingRoot.Value) && !isStrongTermsReceipt(candidate.Value) {
			continue
		}
		dst.SetCookies(root, []*http.Cookie{candidate})
	}
}

func (s *Service) acceptNativeTermsAndActivateDelegates(ctx context.Context, input nativeAccountTermsActivationInput) (nativeAccountTermsActivationResult, error) {
	var out nativeAccountTermsActivationResult
	appleID := strings.TrimSpace(input.AppleID)
	adsid := strings.TrimSpace(input.ADSID)
	pet := strings.TrimSpace(input.PET)
	if appleID == "" || adsid == "" || pet == "" {
		return out, applenative.ErrNativeTermsPrepareFailed
	}

	headers := maps.Clone(input.Headers)
	if headers == nil {
		headers = make(map[string]string, 16)
	}
	apsToken := strings.TrimSpace(input.APSToken)
	if apsToken == "" {
		apsToken = s.optionalAccountAPSTokenHex(ctx, input.AccountID)
	}

	expectedPlatformUUID := s.expectedAccountPlatformUUID(ctx, input.AccountID)
	accountNAC, nacReason := s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
	alignedDeviceID := strings.TrimSpace(input.DeviceID)
	var nacPlatformUUID string
	nacAligned := false
	applyNACHeaders := func(target map[string]string, att *applenative.SidecarNACAttestation) error {
		if att == nil || len(att.Validation) == 0 || strings.TrimSpace(att.PlatformUUID) == "" {
			return nil
		}
		clean := strings.TrimSpace(att.PlatformUUID)
		if nacPlatformUUID != "" && !strings.EqualFold(nacPlatformUUID, clean) {
			slog.WarnContext(ctx, "apple_native_nac_platform_uuid_mismatch", "account_id", input.AccountID,
				"conflict_type", "proof_identity_changed", "hardware_source", att.HardwareSource,
				"nac_uuid", maskUUIDForLog(clean), "expected_uuid", maskUUIDForLog(nacPlatformUUID))
			return errNACPlatformUUIDMismatch
		}
		aligned, err := alignHeadersPlatformUUID(target, clean, expectedPlatformUUID, att.HardwareSource, input.AccountID)
		if err != nil {
			return err
		}
		nacPlatformUUID = aligned
		alignedDeviceID = aligned
		nacAligned = true
		return nil
	}
	if accountNAC != nil && len(accountNAC.Validation) > 0 && strings.TrimSpace(accountNAC.PlatformUUID) != "" {
		if err := applyNACHeaders(headers, accountNAC); err != nil {
			return out, err
		}
	} else if alignedDeviceID == "" {
		alignedDeviceID = strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id"))
	}

	termsInput := applenative.NativeAccountTermsInput{
		Transport:   input.Transport,
		Timeout:     s.cfg.NativeTimeout,
		Headers:     headers,
		AppleID:     appleID,
		ADSID:       adsid,
		PET:         pet,
		FamilyToken: strings.TrimSpace(input.FamilyToken),
		DeviceID:    alignedDeviceID,
		APSToken:    apsToken,
		Region:      strings.TrimSpace(input.Region),
	}

	var termsErr error
	var preferredOrigin string
	var acceptedTermsHdr string
	var planJar http.CookieJar
	var termsNACConsumed bool
	plan, prepErr := applenative.PrepareNativeAccountTerms(ctx, termsInput)
	if plan != nil {
		if strings.TrimSpace(plan.Origin) != "" {
			preferredOrigin = plan.Origin
		}
		if plan.CookieJar != nil {
			planJar = plan.CookieJar
		}
	}
	if prepErr == nil {
		if plan != nil && strings.TrimSpace(plan.NASQualify) == "" {
			att := accountNAC
			if att == nil {
				att, nacReason = s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
			}
			if att != nil {
				if err := applyNACHeaders(headers, att); err != nil {
					return out, err
				}
				accountNAC = att
				termsNACConsumed = true
				termsInput.DeviceID = alignedDeviceID
				termsInput.NACValidation = att.Validation
				termsInput.NACProductName = att.ProductName
				termsInput.NACOSBuild = att.OSBuild
				termsInput.NACSerialNumber = att.SerialNumber
			}
		}
		acceptRes, acceptErr := applenative.AcceptNativeAccountTerms(ctx, plan, termsInput)
		if acceptErr == nil {
			out.TermsAccepted = true
			out.UsedDualTerms = true
			acceptedTermsHdr = strings.TrimSpace(acceptRes.AcceptedTerms)
		} else {
			termsErr = acceptErr
		}
	} else {
		termsErr = prepErr
	}

	if !out.TermsAccepted {
		if stopDelegateActivation(termsErr) {
			return out, termsErr
		}
		if input.AllowGenericFallback && input.Session != nil && strings.TrimSpace(input.Session.DSID) != "" && strings.TrimSpace(input.Session.MMEAuthToken) != "" {
			setupClient := applenative.NewICloudMailSetupClient(input.Transport, s.cfg.NativeTimeout, *input.Session, headers)
			if input.RefreshHeaders != nil {
				setupClient.SetHeaderSource(input.RefreshHeaders)
			} else {
				s.attachFreshSetupHeaders(ctx, input.AccountID, input.Transport, headers, setupClient)
			}
			fallbackErr := setupClient.AcceptTerms(ctx, input.Locale)
			if fallbackErr == nil {
				if hdr := strings.TrimSpace(setupClient.AcceptedTermsHeader()); hdr != "" {
					acceptedTermsHdr = hdr
				}
				capturedCookies := setupClient.TermsCookies()
				fallbackJar := setupClient.TermsCookieJar()
				if len(capturedCookies) > 0 || fallbackJar != nil {
					if planJar == nil {
						if newJar, jarErr := cookiejar.New(nil); jarErr == nil {
							planJar = newJar
						}
					}
					if planJar != nil {
						if len(capturedCookies) > 0 {
							extraOrigins := []string{setupClient.SetupOrigin()}
							if plan != nil && strings.TrimSpace(plan.Origin) != "" {
								extraOrigins = append(extraOrigins, plan.Origin)
							}
							mergeCapturedTermsCookies(planJar, capturedCookies, extraOrigins...)
						} else if fallbackJar != nil {
							cookieURLs := setupClient.TermsCookieURLs()
							cookieURLs = append(cookieURLs, setupClient.SetupOrigin(), "https://setup.icloud.com", "https://setup.icloud.com.cn")
							for _, endpoint := range setupClient.ServiceDataURLs() {
								if parsed, parseErr := url.Parse(strings.TrimSpace(endpoint)); parseErr == nil && parsed.Scheme != "" && parsed.Host != "" {
									parsed.Path, parsed.RawQuery, parsed.Fragment = "", "", ""
									cookieURLs = append(cookieURLs, parsed.String())
								}
							}
							mergeCookieJars(planJar, fallbackJar, cookieURLs)
						}
					}
				}
			}
			setupClient.Close()
			if fallbackErr == nil {
				out.TermsAccepted = true
			} else {
				termsErr = fallbackErr
			}
		}
	}

	if stopDelegateActivation(termsErr) {
		return out, termsErr
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}

	activeHeaders := maps.Clone(headers)
	if input.RefreshHeaders != nil {
		if fresh, hErr := input.RefreshHeaders(ctx); stopDelegateActivation(hErr) {
			return out, hErr
		} else if hErr == nil && len(fresh) > 0 {
			activeHeaders = maps.Clone(fresh)
			if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
				return out, err
			}
		}
	}

	markTermsClean := func(tok *applenative.DelegateTokens) {
		if tok == nil || !out.TermsAccepted {
			return
		}
		if strings.EqualFold(strings.TrimSpace(tok.ServiceDataURLs["nativeTermsUpdateNeeded"]), "true") {
			return
		}
		if tok.ServiceDataURLs == nil {
			tok.ServiceDataURLs = make(map[string]string)
		}
		tok.ServiceDataURLs["nativeTermsUpdateNeeded"] = "false"
		tok.ServiceDataURLs["nativeAccountActivated"] = "true"
		delete(tok.ServiceDataURLs, "nativeTermsNeeded")
	}

	// Fast path for already-activated accounts that only needed terms acceptance:
	// try lightweight iosbuddy LoginDelegates first without spending a second NAC signing pass.
	if out.TermsAccepted {
		if v1Tokens, v1Err := applenative.LoginDelegatesWithRegion(ctx, input.Transport, s.cfg.NativeTimeout, input.Region, activeHeaders, appleID, adsid, pet); v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
			markTermsClean(&v1Tokens)
			out.Tokens = v1Tokens
			out.HasTokens = true
			return out, nil
		} else if stopDelegateActivation(v1Err) {
			return out, v1Err
		}
	}

	v2NAC := accountNAC
	if v2NAC == nil || termsNACConsumed {
		v2NAC, nacReason = s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
	}
	if (termsNACConsumed || nacAligned) && (v2NAC == nil || len(v2NAC.Validation) == 0) {
		slog.WarnContext(ctx, "apple_native_delegate_v2_nac_refresh_failed",
			"account_id", input.AccountID,
			"nac_reason", nacReason)
		refreshErr := applenative.AttachDelegateNACDiagnostics(
			&applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed, Detail: "nac_refresh_failed"},
			false, nacReason, "",
		)
		return out, refreshErr
	}
	var v2NACValidation []byte
	var v2NACModel, v2NACOSBuild, v2NACSerial, v2NACPlatformUUID string
	if v2NAC != nil {
		accountNAC = v2NAC
		v2NACValidation = v2NAC.Validation
		v2NACModel = v2NAC.ProductName
		v2NACOSBuild = v2NAC.OSBuild
		v2NACSerial = v2NAC.SerialNumber
		v2NACPlatformUUID = strings.TrimSpace(v2NAC.PlatformUUID)
		if err := applyNACHeaders(activeHeaders, v2NAC); err != nil {
			return out, err
		}
	}
	refreshNACAttestation := func(callCtx context.Context) (*applenative.SidecarNACAttestation, error) {
		if callCtx.Err() != nil {
			return nil, callCtx.Err()
		}
		att, _ := s.optionalAccountNACAttestationWithDiag(callCtx, input.AccountID)
		if att == nil || len(att.Validation) == 0 {
			return nil, applenative.ErrSidecarFailed
		}
		updatedHeaders := maps.Clone(activeHeaders)
		if err := applyNACHeaders(updatedHeaders, att); err != nil {
			return nil, err
		}
		clear(activeHeaders)
		maps.Copy(activeHeaders, updatedHeaders)
		accountNAC = att
		return att, nil
	}
	refreshNAC := func(callCtx context.Context) ([]byte, error) {
		att, err := refreshNACAttestation(callCtx)
		if err != nil {
			return nil, err
		}
		return att.Validation, nil
	}
	delegateInput := applenative.DelegateV2Input{
		Transport:             input.Transport,
		Timeout:               s.cfg.NativeTimeout,
		Headers:               activeHeaders,
		Email:                 appleID,
		AltDSID:               adsid,
		PET:                   pet,
		DeviceID:              alignedDeviceID,
		PreferredOrigin:       preferredOrigin,
		Region:                strings.TrimSpace(input.Region),
		TermsAccepted:         out.TermsAccepted,
		AcceptedTermsHeader:   acceptedTermsHdr,
		NACValidation:         v2NACValidation,
		NACProductName:        v2NACModel,
		NACOSBuild:            v2NACOSBuild,
		NACSerialNumber:       v2NACSerial,
		NACPlatformUUID:       v2NACPlatformUUID,
		NACReason:             nacReason,
		RefreshNAC:            refreshNAC,
		RefreshNACAttestation: refreshNACAttestation,
		CookieJar:             planJar,
	}
	if v2NAC != nil {
		delegateInput.NACSource = v2NAC.HardwareSource
	}

	completeV2Tokens := func(tok applenative.DelegateTokens) (nativeAccountTermsActivationResult, error) {
		expectCN := strings.EqualFold(strings.TrimSpace(input.Region), "cn")
		if expectCN && !delegateTokensInChina(tok) {
			if input.RefreshHeaders != nil {
				if fresh, hErr := input.RefreshHeaders(ctx); hErr == nil && len(fresh) > 0 {
					activeHeaders = maps.Clone(fresh)
					if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
						return out, err
					}
				}
			}
			if v1Tokens, v1Err := applenative.LoginDelegatesWithRegion(ctx, input.Transport, s.cfg.NativeTimeout, input.Region, activeHeaders, appleID, adsid, pet); v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
				markTermsClean(&v1Tokens)
				out.Tokens = v1Tokens
				out.HasTokens = true
				out.UsedDelegateV2 = true
				return out, nil
			}
		}
		markTermsClean(&tok)
		out.Tokens = tok
		out.HasTokens = true
		out.UsedDelegateV2 = true
		return out, nil
	}

	v2Tokens, v2Err := applenative.LoginDelegatesV2(ctx, delegateInput)
	if v2Err == nil && v2Tokens.DSID != "" && v2Tokens.MMEAuthToken != "" {
		return completeV2Tokens(v2Tokens)
	}
	if v2Err != nil {
		termsErrStr := ""
		if termsErr != nil {
			termsErrStr = termsErr.Error()
		}
		slog.WarnContext(ctx, "apple_native_delegate_v2_attempt",
			"account_id", input.AccountID,
			"has_nac", len(v2NACValidation) > 0,
			"nac_model", v2NACModel,
			"terms_accepted", out.TermsAccepted,
			"terms_err", termsErrStr,
			"v2_code", applenative.DelegateDiagnosticCode(v2Err),
			"v2_detail", applenative.DelegateDiagnosticDetail(v2Err))
	}
	if stopDelegateActivation(v2Err) {
		return out, v2Err
	}

	// Fail closed on factory hardware qualification rejection: never fall back
	// to a shared baseline device across accounts.
	v2Code := applenative.DelegateDiagnosticCode(v2Err)
	if v2Code == "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" || v2Code == "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" {
		slog.WarnContext(ctx, "apple_native_delegate_v2_hardware_rejected_no_baseline_fallback",
			"account_id", input.AccountID,
			"nac_model", v2NACModel,
			"v2_code", v2Code,
			"v2_detail", applenative.DelegateDiagnosticDetail(v2Err))
		return out, v2Err
	}

	// Only fall back to prefpane if LoginDelegatesV2 failed for reasons other than
	// terminal hardware eligibility and sufficient context deadline remains for another NAC pass.
	var bestErr = v2Err
	if v2Code != "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" && v2Code != "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" {
		if deadline, hasDeadline := ctx.Deadline(); !hasDeadline || time.Until(deadline) > 25*time.Second {
			prefNAC, prefReason := s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
			nacReason = prefReason
			delegateInput.NACReason = prefReason
			delegateInput.NACSource = ""
			if prefNAC != nil && len(prefNAC.Validation) > 0 {
				accountNAC = prefNAC
				delegateInput.NACSource = prefNAC.HardwareSource
				delegateInput.NACValidation = prefNAC.Validation
				delegateInput.NACProductName = prefNAC.ProductName
				delegateInput.NACOSBuild = prefNAC.OSBuild
				delegateInput.NACSerialNumber = prefNAC.SerialNumber
				delegateInput.NACPlatformUUID = strings.TrimSpace(prefNAC.PlatformUUID)
				if err := applyNACHeaders(delegateInput.Headers, prefNAC); err != nil {
					return out, err
				}
				delegateInput.DeviceID = alignedDeviceID
			} else {
				if len(v2NACValidation) > 0 || nacAligned {
					slog.WarnContext(ctx, "apple_native_delegate_prefpane_nac_refresh_failed",
						"account_id", input.AccountID,
						"nac_reason", prefReason)
					refreshErr := applenative.AttachDelegateNACDiagnostics(
						&applenative.DelegateError{
							Code:   applenative.DelegateCodeNACRefreshFailed,
							Detail: "nac_refresh_failed",
						},
						false, prefReason, "",
					)
					return out, refreshErr
				}
				delegateInput.NACValidation = nil
				delegateInput.NACPlatformUUID = ""
			}
			prefTokens, prefErr := applenative.LoginDelegatesPrefpane(ctx, delegateInput)
			if prefErr == nil && prefTokens.DSID != "" && prefTokens.MMEAuthToken != "" {
				expectCN := strings.EqualFold(strings.TrimSpace(input.Region), "cn")
				if expectCN && !delegateTokensInChina(prefTokens) {
					if input.RefreshHeaders != nil {
						if fresh, hErr := input.RefreshHeaders(ctx); hErr == nil && len(fresh) > 0 {
							activeHeaders = maps.Clone(fresh)
							if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
								return out, err
							}
						}
					}
					if v1Tokens, v1Err := applenative.LoginDelegatesWithRegion(ctx, input.Transport, s.cfg.NativeTimeout, input.Region, activeHeaders, appleID, adsid, pet); v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
						markTermsClean(&v1Tokens)
						out.Tokens = v1Tokens
						out.HasTokens = true
						out.UsedDelegateV2 = true
						return out, nil
					}
				}
				markTermsClean(&prefTokens)
				out.Tokens = prefTokens
				out.HasTokens = true
				out.UsedDelegateV2 = true
				return out, nil
			}
			if prefErr != nil {
				slog.WarnContext(ctx, "apple_native_delegate_prefpane_attempt",
					"account_id", input.AccountID,
					"has_nac", len(delegateInput.NACValidation) > 0,
					"terms_accepted", out.TermsAccepted,
					"prefpane_code", applenative.DelegateDiagnosticCode(prefErr),
					"prefpane_detail", applenative.DelegateDiagnosticDetail(prefErr))
			}
			bestErr = applenative.PreferDelegateError(bestErr, prefErr)
			if stopDelegateActivation(prefErr) {
				return out, prefErr
			}
		}
	}

	if !out.TermsAccepted && bestErr == nil {
		return out, termsErr
	}

	if input.RefreshHeaders != nil {
		if fresh, hErr := input.RefreshHeaders(ctx); stopDelegateActivation(hErr) {
			return out, hErr
		} else if hErr == nil && len(fresh) > 0 {
			activeHeaders = maps.Clone(fresh)
			if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
				return out, err
			}
		}
	}
	v1Tokens, v1Err := applenative.LoginDelegatesWithRegion(ctx, input.Transport, s.cfg.NativeTimeout, input.Region, activeHeaders, appleID, adsid, pet)
	if nacReason == "" {
		nacReason = "nac_not_requested"
	}
	v1Err = applenative.AttachDelegateNACDiagnostics(v1Err, false, nacReason, "")
	if v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
		markTermsClean(&v1Tokens)
		out.Tokens = v1Tokens
		out.HasTokens = true
		return out, nil
	}
	finalErr := applenative.PreferDelegateError(bestErr, v1Err)
	if finalErr == nil && termsErr != nil {
		return out, termsErr
	}
	return out, finalErr
}

func (s *Service) applyActivatedDelegateTokensToConn(conn *familyConnection, tokens applenative.DelegateTokens) {
	if conn == nil {
		return
	}
	if tokens.DSID != "" {
		conn.secrets.DSID = tokens.DSID
	}
	if tokens.MMEAuthToken != "" {
		conn.secrets.MMEAuthToken = tokens.MMEAuthToken
	}
	if tokens.CloudKitToken != "" {
		conn.secrets.CloudKitToken = tokens.CloudKitToken
	}
	if conn.secrets.ServiceDataURLs == nil {
		conn.secrets.ServiceDataURLs = make(map[string]string)
	}
	for k, v := range tokens.ServiceDataURLs {
		if strings.TrimSpace(v) != "" {
			conn.secrets.ServiceDataURLs[k] = v
		}
	}
	delete(conn.secrets.ServiceDataURLs, "nativeHMEUnavailable")
	delete(conn.secrets.ServiceDataURLs, "nativeHMEUnavailableScope")
}

func (s *Service) tryNativeDualTermsForConnection(ctx context.Context, conn *familyConnection, region, locale string, allowGenericFallback bool) (bool, error) {
	if conn == nil {
		return false, nil
	}
	pet := strings.TrimSpace(conn.secrets.GSTokens[applenative.TokenPET])
	adsid := strings.TrimSpace(conn.secrets.ADSID)
	if pet == "" || adsid == "" {
		return false, nil
	}
	appleID := strings.TrimSpace(conn.secrets.AppleID)
	if appleID == "" {
		appleID = accountAppleLoginID(conn.account)
	}
	transport := s.familyHTTPTransport(conn.transport)
	res, err := s.acceptNativeTermsAndActivateDelegates(ctx, nativeAccountTermsActivationInput{
		AccountID:            conn.account.ID,
		AppleID:              appleID,
		ADSID:                adsid,
		PET:                  pet,
		FamilyToken:          conn.secrets.GSTokens[applenative.TokenFamily],
		DeviceID:             conn.creds.DeviceID,
		Region:               region,
		Locale:               locale,
		Transport:            transport,
		Headers:              conn.creds.AnisetteHeaders,
		Session:              &conn.secrets,
		AllowGenericFallback: allowGenericFallback,
	})
	if res.HasTokens {
		upstreamStillNeedsTerms := strings.EqualFold(strings.TrimSpace(res.Tokens.ServiceDataURLs["nativeTermsUpdateNeeded"]), "true")
		s.applyActivatedDelegateTokensToConn(conn, res.Tokens)
		if res.TermsAccepted && !upstreamStillNeedsTerms {
			conn.secrets.ServiceDataURLs["nativeTermsUpdateNeeded"] = "false"
			conn.secrets.ServiceDataURLs["nativeAccountActivated"] = "true"
			delete(conn.secrets.ServiceDataURLs, "nativeTermsNeeded")
		}
		persistErr := s.withAccountLock(ctx, conn.account.ID, func() error {
			if checkErr := s.checkNativeConnectionSource(ctx, conn); checkErr != nil {
				return checkErr
			}
			return s.persistNativeConnection(ctx, conn)
		})
		if persistErr != nil {
			return false, persistErr
		}
		if upstreamStillNeedsTerms {
			return false, nil
		}
		if !res.TermsAccepted {
			client := applenative.NewICloudMailSetupClient(transport, s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
			s.attachFreshSetupHeaders(ctx, conn.account.ID, transport, conn.creds.AnisetteHeaders, client)
			defer client.Close()
			status, inspectErr := client.Inspect(ctx)
			if inspectErr != nil {
				return false, inspectErr
			}
			return status.AccountActivated && !status.TermsUpdateNeeded, nil
		}
	} else if !res.TermsAccepted || stopDelegateActivation(err) {
		return false, err
	}
	return true, nil
}

func (s *Service) repairNativeAccountTermsForSession(ctx context.Context, accountID int64, locale string) (bool, error) {
	conn, err := s.openFamily(ctx, accountID)
	if err != nil {
		return false, err
	}
	defer conn.close()
	region := s.resolveAccountNativeRegion(ctx, accountID)
	return s.tryNativeDualTermsForConnection(ctx, conn, region, locale, true)
}

func isHardwareQualificationUnsupportedError(err error) bool {
	switch applenative.DelegateDiagnosticCode(err) {
	case "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE",
		"DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE":
		return true
	default:
		return false
	}
}

func isUnsupportedDeviceDelegateError(err error) bool {
	switch applenative.DelegateDiagnosticCode(err) {
	case "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE",
		"DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE",
		"DELEGATE_HTTP_409_NOT_ACTIVATED",
		"DELEGATE_ERR_NOT_ACTIVATED":
		return true
	default:
		return false
	}
}

func fallbackICloudMailboxCandidates(loginID string, accountID int64) []string {
	local := strings.ToLower(strings.TrimSpace(loginID))
	if at := strings.IndexByte(local, '@'); at > 0 {
		local = local[:at]
	}
	var b strings.Builder
	for i := 0; i < len(local) && b.Len() < 12; i++ {
		ch := local[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			if b.Len() == 0 && (ch < 'a' || ch > 'z') {
				b.WriteString("ic")
			}
			b.WriteByte(ch)
		}
	}
	prefix := b.String()
	if len(prefix) < 4 {
		prefix += "mail"
	}
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	out := make([]string, 0, 5)
	for idx := 0; idx < 5; idx++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s#%d#%d", strings.ToLower(strings.TrimSpace(loginID)), accountID, idx)))
		num := (uint32(sum[0])<<16 | uint32(sum[1])<<8 | uint32(sum[2])) % 900000
		out = append(out, fmt.Sprintf("%s%06d@icloud.com", prefix, 100000+num))
	}
	return out
}

func (s *Service) ensureBootstrapAPSDeviceRegisteredAndConnected(
	ctx context.Context,
	adminID int64,
	account domain.Account,
	state *applenative.GSALogin,
	client *applenative.GSAClient,
) bool {
	if s == nil || s.sidecar == nil || s.cipher == nil || s.repo == nil || state == nil || client == nil {
		return false
	}
	apsRow, apsErr := s.repo.GetAppleAPSDevice(ctx, account.ID)
	if apsErr != nil || !apsRow.Enabled || apsRow.Ciphertext == "" || !apsRow.CertNotAfter.After(s.now()) {
		return false
	}
	devRow, devErr := s.repo.GetNativeDevice(ctx, account.ID)
	if devErr != nil || !devRow.Provisioned || devRow.DeviceCiphertext == "" {
		return false
	}
	if !apsRow.DeviceRegistered {
		hadRotationPending := apsRow.RotationReregisterPending
		regOK := false
		_ = s.withDeviceOpPermit(ctx, account.ID, func(ctx context.Context) error {
			latestAPS, latestErr := s.repo.GetAppleAPSDevice(ctx, account.ID)
			if latestErr != nil || !latestAPS.Enabled || latestAPS.Ciphertext == "" || !latestAPS.CertNotAfter.After(s.now()) {
				return nil
			}
			if latestAPS.DeviceRegistered {
				regOK = true
				return nil
			}
			if hadRotationPending && !latestAPS.RotationReregisterPending {
				// 等待许可期间轮换续注册意图已被并发解绑撤销，严禁重注册已解绑设备。
				return nil
			}
			apsCreds, decErr := s.cipher.DecryptAppleAPS(account.ID, latestAPS.Ciphertext)
			if decErr != nil {
				return nil
			}
			apsToken, tokErr := apsTokenFromHex(apsCreds.PushTokenHex)
			defer clear(apsToken)
			if tokErr != nil || len(apsToken) != 32 {
				return nil
			}
			devSecrets, devDecErr := s.cipher.DecryptNativeDevice(account.ID, devRow.DeviceCiphertext, accountAppleLoginID(account))
			if devDecErr != nil {
				return nil
			}
			devName, nameErr := deviceNameForProfile(latestAPS.DeviceName, devSecrets)
			if nameErr != nil {
				return nil
			}
			hbToken := strings.TrimSpace(state.Tokens[applenative.TokenHeartbeat])
			if hbToken == "" {
				_ = client.FetchRequiredTokens(ctx, state)
				hbToken = strings.TrimSpace(state.Tokens[applenative.TokenHeartbeat])
			}
			if hbToken == "" || strings.TrimSpace(state.ADSID) == "" {
				return nil
			}
			if regErr := client.RegisterDevice(ctx, state.ADSID, hbToken, devName, apsToken); regErr != nil {
				slog.WarnContext(ctx, "apple_native_bootstrap_aps_register_failed",
					"account_id", account.ID, "error", regErr.Error())
				return nil
			}
			now := s.now()
			requireIntent := hadRotationPending || latestAPS.RotationReregisterPending
			if updErr := s.withAccountLock(ctx, account.ID, func() error {
				return s.repo.UpdateAppleAPSRegistration(ctx, account.ID, devName, now, latestAPS.Ciphertext, requireIntent, accountAppleLoginID(account), proxyRevision(account))
			}); updErr != nil {
				return nil
			}
			regOK = true
			return nil
		})
		if !regOK {
			return false
		}
	}
	s.apsMu.Lock()
	worker := s.apsWorkers[account.ID]
	alive := worker != nil && worker.ctx.Err() == nil
	s.apsMu.Unlock()
	if !alive {
		if err := s.ensureAPSRuntimeOwner(ctx, account.ID); err == nil {
			_, _ = s.connectAPSWithCodePermit(ctx, account.ID, adminID)
		}
	}
	ready, readyErr := s.bootstrapAPSDeviceReady(ctx, account.ID)
	return readyErr == nil && ready
}

const maxAutoMailboxAvailabilityProbes = 3

type icloudMailboxCandidate struct {
	email     string
	patternID string
}

func collectICloudMailboxCandidates(primary []icloudMailboxCandidate, appleID string, accountID int64, includeFallback bool, limit int) []icloudMailboxCandidate {
	capHint := len(primary) + 4
	if limit > 0 && limit < capHint {
		capHint = limit
	}
	candidates := make([]icloudMailboxCandidate, 0, capHint)
	seen := make(map[string]struct{}, capHint)
	addCandidate := func(raw, patternID string) {
		if limit > 0 && len(candidates) >= limit {
			return
		}
		addr := strings.ToLower(strings.TrimSpace(raw))
		if !isAppleICloudMailboxAddress(addr) {
			return
		}
		if _, ok := seen[addr]; ok {
			return
		}
		seen[addr] = struct{}{}
		candidates = append(candidates, icloudMailboxCandidate{
			email:     addr,
			patternID: strings.TrimSpace(patternID),
		})
	}
	for _, cand := range primary {
		addCandidate(cand.email, cand.patternID)
	}
	if includeFallback {
		for _, candidate := range fallbackICloudMailboxCandidates(appleID, accountID) {
			addCandidate(candidate, "")
		}
	}
	return candidates
}

func applyDelegateConfirmedMailboxURLs(delegate *applenative.DelegateTokens, claimedEmail string, confirmedAt time.Time) {
	if delegate == nil {
		return
	}
	claimedEmail = strings.ToLower(strings.TrimSpace(claimedEmail))
	if claimedEmail == "" {
		return
	}
	if delegate.ServiceDataURLs == nil {
		delegate.ServiceDataURLs = make(map[string]string)
	}
	if strings.TrimSpace(delegate.ServiceDataURLs["nativeICloudAlias"]) == "" {
		delegate.ServiceDataURLs["nativeICloudAlias"] = claimedEmail
	}
	if strings.TrimSpace(delegate.ServiceDataURLs["mailPrimaryEmail"]) == "" {
		delegate.ServiceDataURLs["mailPrimaryEmail"] = claimedEmail
	}
	delegate.ServiceDataURLs["mailAvailable"] = "true"
	delegate.ServiceDataURLs["nativeTermsUpdateNeeded"] = "false"
	delegate.ServiceDataURLs["nativeAccountActivated"] = "true"
	delete(delegate.ServiceDataURLs, "nativeTermsNeeded")
	stampNativeMailConfirmedAt(delegate.ServiceDataURLs, confirmedAt)
	stampNativeSetupConfirmedAt(delegate.ServiceDataURLs, confirmedAt)
}

// bootstrapFirstICloudMailboxNatively provisions the first mailbox with the
// delegate session that was just established. It deliberately only mutates
// the returned delegate URLs; the caller persists the complete native session
// after the mailbox operation finishes.
func (s *Service) bootstrapFirstICloudMailboxNatively(
	ctx context.Context,
	account domain.Account,
	state *applenative.GSALogin,
	transport http.RoundTripper,
	headers map[string]string,
	headerSource func(context.Context) (map[string]string, error),
	delegate *applenative.DelegateTokens,
) (string, error) {
	if state == nil || delegate == nil || strings.TrimSpace(delegate.MMEAuthToken) == "" || strings.TrimSpace(delegate.DSID) == "" {
		return "", applenative.ErrNativeSetupBridgeRequired
	}
	appleID := accountAppleLoginID(account)
	if appleID == "" {
		return "", applenative.ErrNativeSetupBridgeRequired
	}
	pet := strings.TrimSpace(state.PasswordEquivalentToken())
	if pet == "" {
		return "", applenative.ErrNativeSetupBridgeRequired
	}
	secrets := domain.NativeSessionSecrets{
		AppleID:         appleID,
		ADSID:           strings.TrimSpace(state.ADSID),
		DSID:            strings.TrimSpace(delegate.DSID),
		MMEAuthToken:    strings.TrimSpace(delegate.MMEAuthToken),
		CloudKitToken:   strings.TrimSpace(delegate.CloudKitToken),
		GSTokens:        maps.Clone(state.Tokens),
		ServiceDataURLs: maps.Clone(delegate.ServiceDataURLs),
	}
	setupClient := applenative.NewICloudMailSetupClient(transport, s.cfg.NativeTimeout, secrets, headers)
	if headerSource != nil {
		setupClient.SetHeaderSource(headerSource)
	} else {
		s.attachFreshSetupHeaders(ctx, account.ID, transport, headers, setupClient)
	}
	defer setupClient.Close()

	status, err := setupClient.Inspect(ctx)
	if err != nil {
		return "", err
	}
	if status.HasICloudMailbox && isAppleICloudMailboxAddress(status.ICloudEmail) {
		delegate.ServiceDataURLs = setupClient.ServiceDataURLs()
		return strings.ToLower(strings.TrimSpace(status.ICloudEmail)), nil
	}
	if status.TermsUpdateNeeded || !status.AccountActivated {
		if err := setupClient.AcceptTerms(ctx, ""); err != nil {
			return "", err
		}
		status, err = setupClient.Inspect(ctx)
		if err != nil {
			return "", err
		}
		if status.HasICloudMailbox && isAppleICloudMailboxAddress(status.ICloudEmail) {
			delegate.ServiceDataURLs = setupClient.ServiceDataURLs()
			return strings.ToLower(strings.TrimSpace(status.ICloudEmail)), nil
		}
		if status.TermsUpdateNeeded || !status.AccountActivated {
			return "", applenative.ErrICloudTermsStillPending
		}
	}

	suggestions, err := setupClient.EmailSuggestions(ctx)
	if err != nil {
		return "", err
	}
	primary := make([]icloudMailboxCandidate, 0, len(suggestions))
	for _, suggestion := range suggestions {
		primary = append(primary, icloudMailboxCandidate{email: suggestion.Email, patternID: suggestion.PatternID})
	}
	candidates := collectICloudMailboxCandidates(primary, appleID, account.ID, true, maxAutoMailboxAvailabilityProbes)
	for _, candidate := range candidates {
		available, checkErr := setupClient.CheckEmailAvailability(ctx, candidate.email)
		if checkErr != nil {
			return "", checkErr
		}
		if !available {
			continue
		}
		activated, activateErr := setupClient.ActivateEmail(ctx, candidate.email, candidate.patternID)
		if activateErr != nil {
			return "", activateErr
		}
		if isAppleICloudMailboxAddress(activated) {
			delegate.ServiceDataURLs = setupClient.ServiceDataURLs()
			// The mailbox write can rotate the service URLs used by the delegate
			// exchange. Refresh the v1 delegate snapshot with fresh Anisette OTP headers
			// before the caller persists the native session, retaining confirmed mailbox fields.
			refreshHeaders := headers
			canRefresh := true
			if headerSource != nil {
				fresh, hErr := headerSource(ctx)
				if hErr != nil {
					slog.WarnContext(ctx, "apple_native_first_mailbox_delegate_refresh_headers_failed",
						"account_id", account.ID, "error", hErr.Error())
					canRefresh = false
				} else if len(fresh) > 0 {
					refreshHeaders = fresh
				} else {
					canRefresh = false
				}
			}
			if canRefresh {
				refreshRegion := strings.TrimSpace(delegate.ServiceDataURLs["nativeSetupRegion"])
				if refreshRegion == "" {
					refreshRegion = s.resolveAccountNativeRegion(ctx, account.ID)
				}
				refreshed, refreshErr := applenative.LoginDelegatesWithRegion(ctx, transport, s.cfg.NativeTimeout, refreshRegion, refreshHeaders, appleID, secrets.ADSID, pet)
				if refreshErr == nil && refreshed.DSID != "" && refreshed.MMEAuthToken != "" {
					mailURLs := delegate.ServiceDataURLs
					*delegate = refreshed
					if delegate.ServiceDataURLs == nil {
						delegate.ServiceDataURLs = make(map[string]string)
					}
					for key, value := range mailURLs {
						if strings.TrimSpace(value) != "" {
							delegate.ServiceDataURLs[key] = value
						}
					}
				}
			}
			return strings.ToLower(strings.TrimSpace(activated)), nil
		}
	}
	return "", applenative.ErrICloudMailUnavailable
}

func (s *Service) bootstrapFirstICloudMailboxForNativeLogin(
	ctx context.Context,
	adminID int64,
	account domain.Account,
	state *applenative.GSALogin,
	transport http.RoundTripper,
	fallbackHeaders map[string]string,
	client *applenative.GSAClient,
	plainPassword []byte,
) (applenative.DelegateTokens, string, error) {
	bridge := s.icloudMailBridge()
	if bridge == nil || state == nil || client == nil {
		return applenative.DelegateTokens{}, "", ErrICloudMailBridgeRequired
	}
	appleID := accountAppleLoginID(account)
	adsid := strings.TrimSpace(state.ADSID)
	pet := strings.TrimSpace(state.PasswordEquivalentToken())
	if appleID == "" || adsid == "" || pet == "" {
		return applenative.DelegateTokens{}, "", applenative.ErrDelegateRejected
	}

	localReady := s.ensureBootstrapAPSDeviceRegisteredAndConnected(ctx, adminID, account, state, client)
	bridgeCtx := ctx
	if localReady {
		bridgeCtx = withBootstrapLocalDeviceReady(ctx, account.ID)
	}
	region := s.resolveAccountNativeRegion(ctx, account.ID)
	passwordStr := strings.TrimSpace(string(plainPassword))

	res, bErr := bridge.BridgeAcceptICloudTermsAndSuggestions(bridgeCtx, adminID, account.ID, "", false, false, region, "")
	if stopDelegateActivation(bErr) {
		return applenative.DelegateTokens{}, "", bErr
	}
	if bErr != nil || res.Status == "two_factor_required" {
		// Give Apple's directory and IDMSA rate-limiter a brief cooldown after GSA
		// SRP + dual-terms acceptance + LoginDelegatesV2 before starting Web SRP.
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return applenative.DelegateTokens{}, "", ctx.Err()
		case <-timer.C:
		}
		res, bErr = bridge.BridgeAcceptICloudTermsAndSuggestions(bridgeCtx, adminID, account.ID, passwordStr, true, localReady, region, "")
	}
	if bErr != nil {
		return applenative.DelegateTokens{}, "", bErr
	}
	if res.Status == "two_factor_required" {
		return applenative.DelegateTokens{}, "", ErrLocalCodeUnavailable
	}

	claimedEmail := ""
	confirmedAt := res.EffectiveMailUpdatedAt()
	if res.HasICloudMail && isAppleICloudMailboxAddress(res.ICloudEmail) {
		claimedEmail = strings.ToLower(strings.TrimSpace(res.ICloudEmail))
	} else {
		primary := make([]icloudMailboxCandidate, 0, len(res.Suggestions))
		for _, sug := range res.Suggestions {
			primary = append(primary, icloudMailboxCandidate{email: sug.Email, patternID: sug.PatternID})
		}
		candidates := collectICloudMailboxCandidates(primary, appleID, account.ID, false, 2)
		if len(candidates) == 0 {
			generated := fallbackICloudMailboxCandidates(appleID, account.ID)
			if len(generated) > maxAutoMailboxAvailabilityProbes {
				generated = generated[:maxAutoMailboxAvailabilityProbes]
			}
			for _, cand := range generated {
				avail, availErr := bridge.BridgeCheckICloudEmailAvailability(bridgeCtx, account.ID, cand)
				if availErr == nil && avail.Available {
					addr := strings.ToLower(strings.TrimSpace(avail.Email))
					if !isAppleICloudMailboxAddress(addr) {
						addr = cand
					}
					candidates = append(candidates, icloudMailboxCandidate{email: addr})
					break
				}
				if stopDelegateActivation(availErr) {
					return applenative.DelegateTokens{}, "", availErr
				}
			}
			if len(candidates) == 0 && len(generated) > 0 {
				candidates = append(candidates, icloudMailboxCandidate{email: generated[0]})
			}
		}

		var lastActErr error
		for _, cand := range candidates {
			activated, _, actTS, actErr := bridge.BridgeActivateICloudEmail(bridgeCtx, account.ID, cand.email, cand.patternID)
			if actErr == nil && isAppleICloudMailboxAddress(activated) {
				claimedEmail = strings.ToLower(strings.TrimSpace(activated))
				confirmedAt = actTS
				break
			}
			lastActErr = actErr
			if errors.Is(actErr, applenative.ErrICloudMailUnconfirmed) {
				chk, chkErr := bridge.BridgeAcceptICloudTermsAndSuggestions(bridgeCtx, adminID, account.ID, "", false, false, region, "")
				if chkErr == nil && chk.HasICloudMail && isAppleICloudMailboxAddress(chk.ICloudEmail) {
					claimedEmail = strings.ToLower(strings.TrimSpace(chk.ICloudEmail))
					confirmedAt = chk.EffectiveMailUpdatedAt()
					break
				}
				return applenative.DelegateTokens{}, "", actErr
			}
			if stopDelegateActivation(actErr) {
				return applenative.DelegateTokens{}, "", actErr
			}
		}
		if claimedEmail == "" {
			if lastActErr != nil {
				return applenative.DelegateTokens{}, "", lastActErr
			}
			return applenative.DelegateTokens{}, "", ErrICloudMailUnavailable
		}
	}
	if confirmedAt.IsZero() {
		confirmedAt = s.now().UTC()
	}

	var (
		delegate applenative.DelegateTokens
		retryErr error
	)
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(800 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return applenative.DelegateTokens{}, claimedEmail, ctx.Err()
			case <-timer.C:
			}
		}
		reqHeaders := fallbackHeaders
		if freshHeaders, hErr := client.Headers(ctx); hErr == nil && len(freshHeaders) > 0 {
			reqHeaders = freshHeaders
		}
		delegate, retryErr = applenative.LoginDelegatesWithRegion(ctx, transport, s.cfg.NativeTimeout, region, reqHeaders, appleID, adsid, pet)
		if retryErr == nil {
			break
		}
		if stopDelegateActivation(retryErr) || isHardwareQualificationUnsupportedError(retryErr) || (applenative.IsInvalidMacIdentityDelegateError(retryErr) && !applenative.IsUnprovenInvalidMacIdentityDelegateError(retryErr)) {
			return applenative.DelegateTokens{}, claimedEmail, retryErr
		}
	}
	if retryErr != nil {
		return applenative.DelegateTokens{}, claimedEmail, retryErr
	}

	applyDelegateConfirmedMailboxURLs(&delegate, claimedEmail, confirmedAt)
	return delegate, claimedEmail, nil
}

func (s *Service) promoteAccountNativeMailTransportLocked(ctx context.Context, expectedAccount domain.Account) error {
	if s == nil || s.repo == nil {
		return nil
	}
	if accountSetter, ok := s.repo.(interface {
		SetAccountMailTransportForAccount(context.Context, domain.Account, string, bool) error
	}); ok {
		return accountSetter.SetAccountMailTransportForAccount(ctx, expectedAccount, domain.ReceiveModeNative, true)
	}
	if setter, ok := s.repo.(interface {
		SetAccountMailTransport(context.Context, int64, string) error
	}); ok {
		current, err := s.repo.GetAccount(ctx, expectedAccount.ID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(expectedAccount, current) {
			return store.ErrNativeAccountChanged
		}
		if !needsNativeMailTransport(current) {
			return nil
		}
		return setter.SetAccountMailTransport(ctx, expectedAccount.ID, domain.ReceiveModeNative)
	}
	return nil
}

func (s *Service) promoteAccountNativeMailTransportBestEffort(ctx context.Context, account domain.Account) {
	if s == nil || s.repo == nil {
		return
	}
	_ = s.withAccountLock(ctx, account.ID, func() error {
		return s.promoteAccountNativeMailTransportLocked(ctx, account)
	})
}

// delegateTokensInChina 判定 delegate 实际命中的 setup 分区是否为贵州 cn。
// 优先使用与国家码解耦的 nativeSetupRegion；旧数据缺失时才回退 nativeCountry。
func delegateTokensInChina(tok applenative.DelegateTokens) bool {
	if region := domain.NormalizeAuthoritativeRegion(tok.ServiceDataURLs["nativeSetupRegion"]); region != "" {
		return region == "cn"
	}
	return strings.EqualFold(tok.ServiceDataURLs["nativeCountry"], "CN")
}
