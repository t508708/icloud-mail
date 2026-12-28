package applenative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"sort"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

var ErrNativeMailUnavailable = domain.ErrNativeMailUnavailable

type nativeHTTPAuthError struct {
	statusCode int
}

func (e *nativeHTTPAuthError) Error() string { return ErrNativeSessionExpired.Error() }
func (e *nativeHTTPAuthError) Unwrap() error { return ErrNativeSessionExpired }

// NativeAuthRejectedHTTPStatus returns the upstream HTTP status code when a
// native request was explicitly rejected with an authentication status
// (such as 401, 421, 450, or 403).
func NativeAuthRejectedHTTPStatus(err error) (int, bool) {
	var authErr *nativeHTTPAuthError
	if errors.As(err, &authErr) && authErr != nil && authErr.statusCode > 0 {
		return authErr.statusCode, true
	}
	return 0, false
}

// mergeFreshAnisetteIntoHeaders overlays fresh per-hop Anisette headers onto a
// base header map without mutating base, keeping X-Apple-I-MD* and X-Apple-MD*
// mirrored and case-deduplicated.
func mergeFreshAnisetteIntoHeaders(base, fresh map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(fresh)+4)
	for k, v := range base {
		merged[k] = v
	}
	setCI := func(name, val string) {
		for existing := range merged {
			if strings.EqualFold(existing, name) && existing != name {
				delete(merged, existing)
			}
		}
		merged[name] = val
	}
	if len(fresh) > 0 {
		for k := range merged {
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "x-apple-i-md", "x-apple-md", "x-apple-i-md-m", "x-apple-md-m",
				"x-apple-i-md-rinfo", "x-apple-md-rinfo", "x-apple-i-client-time":
				delete(merged, k)
			}
		}
		for k, v := range fresh {
			if strings.TrimSpace(v) == "" {
				continue
			}
			setCI(k, v)
		}
	}
	for _, pair := range [][2]string{
		{"X-Apple-I-MD", "X-Apple-MD"},
		{"X-Apple-I-MD-M", "X-Apple-MD-M"},
		{"X-Apple-I-MD-RINFO", "X-Apple-MD-RINFO"},
		{"X-Apple-I-MD-LU", "X-Apple-MD-LU"},
	} {
		iv := lookupFamilyHeader(merged, pair[0])
		mv := lookupFamilyHeader(merged, pair[1])
		if iv != "" {
			setCI(pair[0], iv)
			setCI(pair[1], iv)
		} else if mv != "" {
			setCI(pair[0], mv)
			setCI(pair[1], mv)
		}
	}
	return merged
}

// MailConfig contains credentials for the native IMAP connection. MailToken
// falls back to the MME token when account settings omit a dedicated mail token.
type MailConfig struct {
	Host           string
	Port           int
	Username       string
	PrimaryEmail   string
	DeliveryEmails []string
	DSID           string
	MMEAuthToken   string
	MailToken      string
}

// MailClient discovers native mail settings without a web account session.
type MailClient struct {
	settings      *nativeAccountSettings
	FallbackEmail string
}

func NewMailClient(transport http.RoundTripper, timeout time.Duration, session domain.NativeSessionSecrets, headers map[string]string) *MailClient {
	return &MailClient{settings: newNativeAccountSettings(transport, timeout, session, headers)}
}

// SetHeaderSource configures an optional per-hop Anisette header source so each
// outbound HTTP request and retry uses fresh one-time X-Apple-I-MD headers.
func (c *MailClient) SetHeaderSource(source func(context.Context) (map[string]string, error)) {
	if c != nil && c.settings != nil {
		c.settings.headerSource = source
	}
}

func (c *MailClient) Close() { c.settings.http.CloseIdleConnections() }

// ServiceDataURLs is a copy for the encrypted NativeSessionSecrets cache. It
// includes mail credentials and must be stored with the session secrets.
func (c *MailClient) ServiceDataURLs() map[string]string { return c.settings.snapshot() }

func (c *MailClient) FetchConfig(ctx context.Context) (MailConfig, error) {
	c.settings.fallbackEmail = c.FallbackEmail
	// Defaults and account email are applied after discovery. A partial delegate
	// cache must not hide settings that supply the actual mailbox host or token.
	if c.settings.loaded || (c.settings.cache["mailHostname"] != "" && c.settings.cache["mailUsername"] != "" && c.settings.cache["mailPrimaryEmail"] != "") {
		if config, ok := c.settings.mailConfig(); ok {
			return config, nil
		}
	}
	if err := c.settings.load(ctx); err != nil {
		return MailConfig{}, err
	}
	if config, ok := c.settings.mailConfig(); ok {
		return config, nil
	}
	return MailConfig{}, ErrNativeMailUnavailable
}

// CachedMailConfig performs no HTTP or device-provider work.
func CachedMailConfig(session domain.NativeSessionSecrets, fallbackEmail string) (MailConfig, bool) {
	cache := make(map[string]string, len(session.ServiceDataURLs))
	for key, value := range session.ServiceDataURLs {
		cache[key] = value
	}
	c := nativeAccountSettings{session: session, cache: cache, fallbackEmail: fallbackEmail}
	if c.cache["mailHostname"] == "" || c.cache["mailUsername"] == "" || c.cache["mailPrimaryEmail"] == "" {
		return MailConfig{}, false
	}
	return c.mailConfig()
}

// RefreshConfig discards discovered mail credentials before fetching current settings.
func (c *MailClient) RefreshConfig(ctx context.Context) (MailConfig, error) {
	c.settings.loaded = false
	for key := range c.settings.cache {
		if strings.HasPrefix(key, "mail") || key == "nativeIMAPATokenUnavailable" {
			delete(c.settings.cache, key)
		}
	}
	return c.FetchConfig(ctx)
}

// VerifyAccountSettings performs a lightweight authenticated get_account_settings
// request to confirm the native MME session is still accepted by Apple.
func (c *MailClient) VerifyAccountSettings(ctx context.Context) error {
	c.settings.loaded = false
	return c.settings.load(ctx)
}

type nativeAccountSettings struct {
	http          *http.Client
	session       domain.NativeSessionSecrets
	headers       map[string]string
	headerSource  func(context.Context) (map[string]string, error)
	cache         map[string]string
	loaded        bool
	fallbackEmail string
}

func (c *nativeAccountSettings) requestHeaders(ctx context.Context) (map[string]string, error) {
	if c.headerSource == nil {
		return c.headers, nil
	}
	fresh, err := c.headerSource(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrAnisetteFailed) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrAnisetteFailed, err)
	}
	if len(fresh) == 0 {
		return c.headers, nil
	}
	return mergeFreshAnisetteIntoHeaders(c.headers, fresh), nil
}

func newNativeAccountSettings(transport http.RoundTripper, timeout time.Duration, session domain.NativeSessionSecrets, headers map[string]string) *nativeAccountSettings {
	c := &nativeAccountSettings{http: nativeHTTPClient(transport, timeout, false), session: session,
		headers: make(map[string]string, len(headers)), cache: make(map[string]string, len(session.ServiceDataURLs))}
	for key, value := range session.ServiceDataURLs {
		c.cache[key] = value
	}
	for key, value := range headers {
		c.headers[key] = value
	}
	return c
}

func (c *nativeAccountSettings) snapshot() map[string]string {
	result := make(map[string]string, len(c.cache))
	for key, value := range c.cache {
		result[key] = value
	}
	return result
}

func nativeMailHeaders(req *http.Request, session domain.NativeSessionSecrets, headers map[string]string) {
	for _, key := range []string{"X-Apple-I-MD", "X-Apple-I-MD-M", "X-Apple-I-MD-RINFO", "X-Apple-I-MD-LU", "X-Apple-I-Client-Time", "X-Apple-I-TimeZone", "X-Apple-Locale", "X-MMe-Device-Id", "X-MMe-Client-Info", "X-Apple-I-SRL-NO"} {
		if value := lookupFamilyHeader(headers, key); value != "" {
			if key == "X-MMe-Client-Info" {
				value = normalizeGSAClientInfo(value)
			}
			req.Header.Set(key, value)
		}
	}
	if req.URL != nil {
		host := strings.ToLower(req.URL.Hostname())
		if host == "icloud.com.cn" || strings.HasSuffix(host, ".icloud.com.cn") ||
			host == "apple.com.cn" || strings.HasSuffix(host, ".apple.com.cn") {
			req.Header.Set("X-Apple-Requested-Partition", "1")
		} else {
			req.Header.Del("X-Apple-Requested-Partition")
		}
	} else {
		req.Header.Del("X-Apple-Requested-Partition")
	}
	for _, pair := range [][2]string{{"X-Apple-MD", "X-Apple-I-MD"}, {"X-Apple-MD-M", "X-Apple-I-MD-M"}, {"X-Apple-MD-RINFO", "X-Apple-I-MD-RINFO"}} {
		value := lookupFamilyHeader(headers, pair[0])
		if value == "" {
			value = lookupFamilyHeader(headers, pair[1])
		}
		if value != "" {
			req.Header.Set(pair[0], value)
		}
	}
	req.Header.Set("User-Agent", nativeMailUserAgent(headers))
	req.Header.Set("X-Apple-ADSID", session.ADSID)
	req.Header.Set("X-MMe-LoggedIn-AppleID", session.AppleID)
	country := strings.ToUpper(strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-Country")))
	if country == "" {
		country = strings.ToUpper(strings.TrimSpace(lookupFamilyHeader(headers, "X-MMe-Country")))
	}
	if country == "" {
		country = strings.ToUpper(strings.TrimSpace(session.ServiceDataURLs["nativeCountry"]))
	}
	if country == "" && req.URL != nil {
		host := strings.ToLower(req.URL.Hostname())
		if host == "icloud.com.cn" || strings.HasSuffix(host, ".icloud.com.cn") {
			country = "CN"
		}
	}
	if country != "" {
		req.Header.Set("X-MMe-Country", country)
	}
	_, defaultLang, defaultLocale, _, _ := CountryLocaleDefaults(country)
	lang := primaryLanguage(lookupFamilyHeader(headers, "X-MMe-Language"))
	if lang == "" {
		lang = primaryLanguage(lookupFamilyHeader(headers, "Accept-Language"))
	}
	if lang == "" {
		lang = defaultLang
	}
	req.Header.Set("X-MMe-Language", lang)
	if req.Header.Get("Accept-Language") == "" {
		req.Header.Set("Accept-Language", acceptLanguageHeader(lookupFamilyHeader(headers, "Accept-Language"), lang))
	}
	if req.Header.Get("X-Apple-I-Locale") == "" {
		locale := strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-Locale"))
		if locale == "" {
			locale = strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-Locale"))
		}
		if locale == "" {
			locale = defaultLocale
		}
		req.Header.Set("X-Apple-I-Locale", locale)
	}
	req.Header.Del("Origin")
	req.Header.Del("Referer")
	req.SetBasicAuth(session.DSID, session.MMEAuthToken)
}

// ExtractMailAttestation returns the per-attempt Anisette fields expected by
// Apple's 6-part SASL ATOKEN plugin (/usr/lib/sasl2/atoken.so & EmailCore).
func ExtractMailAttestation(identity domain.NativeDeviceSecrets, headers map[string]string) (machineID, oneTimePassword, clientInfo string) {
	machineID = strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-MD-M"))
	if machineID == "" {
		machineID = strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-MD-M"))
	}
	oneTimePassword = strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-MD"))
	if oneTimePassword == "" {
		oneTimePassword = strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-MD"))
	}
	clientInfo = strings.TrimSpace(normalizeGSAClientInfo(lookupFamilyHeader(headers, "X-MMe-Client-Info")))
	if clientInfo == "" {
		profile := ResolveDevicePersona(identity, headers).HardwareProfile
		clientInfo = "<" + profile.ModelIdentifier + "> <Mac OS X;" + profile.OSVersion + ";" + profile.OSBuild + "> <com.apple.akd/1.0>"
	}
	return machineID, oneTimePassword, clientInfo
}

func nativeMailUserAgent(headers map[string]string) string {
	info := normalizeGSAClientInfo(lookupFamilyHeader(headers, "X-MMe-Client-Info"))
	if profile, ok := hardwareProfileFromClientInfo(info); ok {
		if known, ok := hardwareProfileForOSVersion(profile.OSVersion); ok {
			return known.HelperUserAgent
		}
	}
	if suffix := providerNetworkUA.FindStringSubmatch(lookupFamilyHeader(headers, "User-Agent")); len(suffix) == 2 {
		return "com.apple.iCloudHelper/282 " + suffix[1]
	}
	return iCloudAgent
}

func (c *nativeAccountSettings) request(ctx context.Context, method, endpoint string, payload []byte) ([]byte, int, error) {
	return c.requestInternal(ctx, method, endpoint, payload, true, true)
}

func (c *nativeAccountSettings) requestAllowForbidden(ctx context.Context, method, endpoint string, payload []byte) ([]byte, int, error) {
	return c.requestInternal(ctx, method, endpoint, payload, true, false)
}

// requestHME sends maildomainws Hide My Email requests without translating
// upstream HTTP 401/421/450/403 into ErrNativeSessionExpired, preventing HME
// endpoint rejections from triggering full native device re-authentication.
func (c *nativeAccountSettings) requestHME(ctx context.Context, method, endpoint string, payload []byte) ([]byte, int, error) {
	return c.requestInternal(ctx, method, endpoint, payload, false, false)
}

func (c *nativeAccountSettings) requestInternal(ctx context.Context, method, endpoint string, payload []byte, treatAuthAsNativeExpired, treatForbiddenAsExpired bool) ([]byte, int, error) {
	if numericDSID(c.session.DSID) == "" || c.session.ADSID == "" || c.session.MMEAuthToken == "" {
		return nil, 0, ErrNativeSessionExpired
	}
	u, ok := allowedAppleURL(endpoint, "icloud.com", "icloud.com.cn")
	if !ok || u.Opaque != "" || strings.Contains(endpoint, "$") {
		return nil, 0, ErrUpstreamService
	}
	idempotent := method == http.MethodGet || method == http.MethodHead
	body, headers, status, err := plusReadWithBuilder(ctx, c.http, idempotent, func() (*http.Request, error) {
		reqHeaders, hErr := c.requestHeaders(ctx)
		if hErr != nil {
			return nil, hErr
		}
		var requestBody io.Reader
		if len(payload) > 0 {
			requestBody = bytes.NewReader(payload)
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, endpoint, requestBody)
		if reqErr != nil {
			return nil, ErrUpstreamService
		}
		nativeMailHeaders(req, c.session, reqHeaders)
		req.Header.Set("Accept", "application/json, application/x-plist")
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, nil
	})
	authRejected := status == http.StatusUnauthorized || status == http.StatusMisdirectedRequest || status == 450
	expired := treatAuthAsNativeExpired && (authRejected || (treatForbiddenAsExpired && status == http.StatusForbidden))
	if expired {
		slog.Warn("native_account_settings_auth_rejected",
			"method", method,
			"host", u.Host,
			"path", u.Path,
			"status", status,
		)
		clear(body)
		return nil, status, &nativeHTTPAuthError{statusCode: status}
	}
	if !treatAuthAsNativeExpired && authRejected {
		slog.Warn("native_hme_endpoint_auth_rejected",
			"method", method,
			"host", u.Host,
			"path", u.Path,
			"status", status,
		)
	}
	if status == http.StatusTooManyRequests {
		clear(body)
		return nil, status, retryError(ErrRateLimited, headers)
	}
	return body, status, err
}

func (c *nativeAccountSettings) fetchDocument(ctx context.Context) (map[string]any, error) {
	// Guizhou iCloud (setup.icloud.com.cn / p*-setup.icloud.com.cn) returns HTTP 401
	// "Not Implemented" on /setup/get_account_settings; Apple serves CN partition
	// discovery (including p*-imap.mail.icloud.com.cn) from setup.icloud.com.
	endpoints := []string{storageSettingsURL}
	if custom := c.cache["accountSettingsURL"]; custom != "" && custom != storageSettingsURL {
		endpoints = []string{custom, storageSettingsURL}
	}
	var (
		body   []byte
		status int
		err    error
	)
	for idx, endpoint := range endpoints {
		body, status, err = c.request(ctx, http.MethodPost, endpoint, nil)
		if err == nil && status == http.StatusConflict {
			clear(body)
			body, status, err = c.request(ctx, http.MethodGet, endpoint, nil)
		}
		if idx == 0 && len(endpoints) > 1 && strings.Contains(endpoint, ".icloud.com.cn/") &&
			(status == http.StatusUnauthorized || status == http.StatusNotFound || status == http.StatusNotImplemented) {
			clear(body)
			delete(c.cache, "accountSettingsURL")
			continue
		}
		break
	}
	defer clear(body)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, ErrUpstreamService
	}
	doc, ok := plusDocument(body)
	if !ok {
		return nil, ErrUpstreamService
	}
	return doc, nil
}

func (c *nativeAccountSettings) load(ctx context.Context) error {
	if c.loaded {
		return nil
	}
	doc, err := c.fetchDocument(ctx)
	if err != nil {
		return err
	}
	if !delegateAccepted(doc) {
		return ErrNativeMailUnavailable
	}
	mobileme := plusMap(plusMap(doc["delegates"])["com.apple.mobileme"])
	if mobileme != nil && !delegateAccepted(mobileme) {
		return ErrNativeMailUnavailable
	}
	delete(c.cache, "nativeTermsUpdateNeeded")
	for key, value := range nativeSettingsCache(doc) {
		c.cache[key] = value
	}
	c.loaded = true
	return nil
}

func nativeSettingsBlocks(doc map[string]any) []map[string]any {
	var blocks []map[string]any
	var visit func(any, int)
	visit = func(value any, depth int) {
		if depth > 8 {
			return
		}
		switch node := value.(type) {
		case map[string]any:
			blocks = append(blocks, node)
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				visit(node[key], depth+1)
			}
		case []any:
			for _, child := range node {
				visit(child, depth+1)
			}
		}
	}
	visit(doc, 0)
	return blocks
}

func nativeSettingText(block map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(plusText(block[key])); value != "" {
			return value
		}
	}
	return ""
}

func nativeParseTermsFlag(value any) (string, bool) {
	switch typed := value.(type) {
	case bool:
		if typed {
			return "true", true
		}
		return "false", true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true":
			return "true", true
		case "0", "false":
			return "false", true
		}
	default:
		if n, ok := familyNumericStatus(value); ok {
			if n == 1 {
				return "true", true
			}
			if n == 0 {
				return "false", true
			}
		}
	}
	return "", false
}

func nativeExtractICloudAliases(block map[string]any) []string {
	if block == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(raw string) {
		if alias, ok := nativeICloudEmail(raw); ok {
			if _, exists := seen[alias]; !exists {
				seen[alias] = struct{}{}
				out = append(out, alias)
			}
		}
	}
	for _, container := range []map[string]any{
		plusMap(block["appleAccountInfo"]),
		plusMap(block["dsInfo"]),
		plusMap(block["tokens"]),
		block,
	} {
		if container == nil {
			continue
		}
		for _, key := range []string{"iCloudAppleIdAlias", "icloudAppleIdAlias"} {
			if raw := nativeSettingText(container, key); raw != "" {
				add(raw)
			}
		}
		for _, listKey := range []string{"appleIdAliases", "aliases"} {
			if items, ok := container[listKey].([]any); ok {
				for _, item := range items {
					add(plusText(item))
				}
			}
		}
	}
	return out
}

func nativeCleanAppleServiceURL(raw string, domains ...string) string {
	clean := strings.TrimRight(strings.TrimSpace(raw), "/")
	if clean == "" || strings.Contains(clean, "$") {
		return ""
	}
	u, ok := allowedAppleURL(clean, domains...)
	if !ok || u.Opaque != "" {
		return ""
	}
	u.Host = strings.ToLower(u.Hostname())
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/")
}

func nativeSettingsCache(doc map[string]any) map[string]string {
	cache := make(map[string]string)
	deliverySet := make(map[string]struct{})
	addDelivery := func(raw string) {
		if addr, ok := nativeICloudEmail(raw); ok {
			deliverySet[addr] = struct{}{}
		}
	}
	set := func(key, value string) {
		if cache[key] == "" && value != "" {
			cache[key] = value
		}
	}
	setMailPrimary := func(value string, authoritative bool) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		addDelivery(value)
		if cache["mailPrimaryEmail"] == "" {
			cache["mailPrimaryEmail"] = value
			return
		}
		if _, currentICloud := nativeICloudEmail(cache["mailPrimaryEmail"]); !currentICloud {
			if _, nextICloud := nativeICloudEmail(value); nextICloud || authoritative {
				cache["mailPrimaryEmail"] = value
			}
		}
	}
	setTerms := func(container map[string]any) {
		if container == nil {
			return
		}
		for _, field := range []string{"termsUpdateNeeded", "iCloudTermsNeeded"} {
			if raw, exists := container[field]; exists {
				if flag, ok := nativeParseTermsFlag(raw); ok {
					if flag == "true" || cache["nativeTermsUpdateNeeded"] == "" {
						cache["nativeTermsUpdateNeeded"] = flag
					}
				}
			}
		}
	}
	setTerms(doc)
	setTerms(plusMap(doc["appleAccountInfo"]))
	for _, block := range nativeSettingsBlocks(doc) {
		setTerms(block)
		setTerms(plusMap(block["appleAccountInfo"]))
		for _, alias := range nativeExtractICloudAliases(block) {
			set("nativeICloudAlias", alias)
			addDelivery(alias)
		}
		for _, name := range []string{"com.apple.Dataclass.Account", "Account", "account"} {
			account := plusMap(block[name])
			endpoint := nativeSettingText(account, "accountSettingsURL", "accountSettingsUrl")
			if _, ok := allowedAppleURL(endpoint, "icloud.com", "icloud.com.cn"); ok && !strings.Contains(endpoint, "$") {
				set("accountSettingsURL", endpoint)
			}
		}
		for _, name := range []string{"com.apple.Dataclass.Mail", "mail", "Mail"} {
			mail := plusMap(block[name])
			if mail == nil {
				continue
			}
			if enabled, present := mail["isEnabled"].(bool); present && !enabled {
				set("mailAvailable", "false")
				continue
			}
			set("mailAvailable", "true")
			set("mailHostname", nativeSettingText(mail, "hostname", "imapHostname", "imapHost", "host"))
			mailUsername := nativeSettingText(mail, "fullUserName", "username", "userName", "imapUsername")
			set("mailUsername", mailUsername)
			addDelivery(mailUsername)
			setMailPrimary(nativeSettingText(mail, "primaryEmail", "emailAddress", "email"), true)
			for _, alias := range nativeExtractICloudAliases(mail) {
				set("nativeICloudAlias", alias)
				addDelivery(alias)
			}
			set("mailAuthToken", nativeSettingText(mail, "mmeMailToken", "mailToken", "mailAuthToken", "imapToken", "authToken"))
			set("mailAuthToken", nativeSettingText(plusMap(mail["tokens"]), "mmeMailToken", "mailToken", "mailAuthToken", "imapToken"))
			set("mailMMEAuthToken", nativeSettingText(plusMap(mail["tokens"]), "mmeAuthToken", "MMeAuthToken", "MMEAuthToken"))
			if value, present := mail["port"]; present {
				if port, ok := plusAmount(value); ok {
					set("mailPort", strconv.FormatUint(port, 10))
				} else {
					set("mailPort", "invalid")
				}
			} else if value, present := mail["imapPort"]; present {
				if port, ok := plusAmount(value); ok {
					set("mailPort", strconv.FormatUint(port, 10))
				} else {
					set("mailPort", "invalid")
				}
			}
		}
		set("mailAuthToken", nativeSettingText(plusMap(block["tokens"]), "mmeMailToken", "mailToken", "mailAuthToken", "imapToken"))
		set("mailAuthToken", nativeSettingText(block, "mmeMailToken", "mailToken", "mailAuthToken", "imapToken"))
		set("mailMMEAuthToken", nativeSettingText(plusMap(block["tokens"]), "mmeAuthToken", "MMeAuthToken", "MMEAuthToken"))
		setMailPrimary(nativeSettingText(block, "primaryEmail"), false)
		setMailPrimary(nativeSettingText(plusMap(block["appleAccountInfo"]), "primaryEmail"), false)
		set("premiumMailSettingsURL", nativeSettingText(block, "premiumMailSettingsURL", "premiumMailSettingsUrl", "PremiumMailSettingsURL"))
		for _, name := range []string{"com.apple.Dataclass.PremiumMailSettings", "PremiumMailSettings", "premiumMailSettings"} {
			set("premiumMailSettingsURL", nativeSettingText(plusMap(block[name]), "url", "serviceURL", "service-url"))
		}
		if clean := nativeCleanAppleServiceURL(nativeSettingText(block, "mccGatewayURL", "mccgatewayURL"), "icloud.com", "icloud.com.cn"); clean != "" {
			set("nativeMCCGatewayURL", clean)
		}
		for _, name := range []string{"com.apple.Dataclass.MailAccount", "MailAccount", "mailAccount", "com.apple.Dataclass.MCCGateway", "mccgateway", "MCCGateway"} {
			if clean := nativeCleanAppleServiceURL(nativeSettingText(plusMap(block[name]), "url", "serviceURL", "service-url"), "icloud.com", "icloud.com.cn"); clean != "" {
				set("nativeMCCGatewayURL", clean)
			}
		}
		if ws := plusMap(block["webservices"]); ws != nil {
			if clean := nativeCleanAppleServiceURL(nativeSettingText(plusMap(ws["mccgateway"]), "url", "serviceURL", "service-url"), "icloud.com", "icloud.com.cn"); clean != "" {
				set("nativeMCCGatewayURL", clean)
			}
		}
	}
	if cache["nativeICloudAlias"] != "" && cache["mailAvailable"] == "true" {
		setMailPrimary(cache["nativeICloudAlias"], false)
	}
	if len(deliverySet) > 0 {
		deliveries := make([]string, 0, len(deliverySet))
		for addr := range deliverySet {
			deliveries = append(deliveries, addr)
		}
		sort.Strings(deliveries)
		cache["mailDeliveryEmails"] = strings.Join(deliveries, ",")
	}
	if raw := cache["premiumMailSettingsURL"]; raw != "" {
		if u, ok := allowedAppleURL(raw, "icloud.com", "icloud.com.cn"); !ok || u.Opaque != "" || strings.Contains(raw, "$") {
			delete(cache, "premiumMailSettingsURL")
		}
	}
	if raw := cache["nativeMCCGatewayURL"]; raw != "" {
		if clean := nativeCleanAppleServiceURL(raw, "icloud.com", "icloud.com.cn"); clean == "" {
			delete(cache, "nativeMCCGatewayURL")
		} else {
			cache["nativeMCCGatewayURL"] = clean
		}
	}
	for key, value := range quotaEndpoints(doc) {
		if u, ok := allowedAppleURL(value, "icloud.com", "icloud.com.cn", "apple.com", "apple.com.cn"); ok && u.Opaque == "" && !strings.Contains(u.Host, "$") {
			cache[key] = value
		}
	}
	return cache
}

func validNativeMailHost(host string) bool {
	if len(host) > 253 || strings.TrimSpace(host) != host {
		return false
	}
	host = strings.ToLower(host)
	allowed := false
	for _, suffix := range []string{".mail.me.com", ".icloud.com", ".icloud.com.cn"} {
		allowed = allowed || strings.HasSuffix(host, suffix)
	}
	if !allowed {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
				return false
			}
		}
	}
	return true
}

func nativeEmail(value string) (string, bool) {
	value = strings.TrimSpace(value)
	address, err := mail.ParseAddress(value)
	return strings.ToLower(value), err == nil && address.Name == "" && strings.EqualFold(address.Address, value) && !strings.ContainsAny(value, "\r\n")
}

func nativeICloudEmail(value string) (string, bool) {
	address, valid := nativeEmail(value)
	if !valid {
		return "", false
	}
	for _, suffix := range []string{"@icloud.com", "@me.com", "@mac.com"} {
		if strings.HasSuffix(address, suffix) {
			return address, true
		}
	}
	return "", false
}

func (c *nativeAccountSettings) mailConfig() (MailConfig, bool) {
	config := MailConfig{Host: strings.ToLower(c.cache["mailHostname"]), Port: 993,
		Username: strings.TrimSpace(c.cache["mailUsername"]), PrimaryEmail: strings.TrimSpace(c.cache["mailPrimaryEmail"]),
		DSID: c.session.DSID, MMEAuthToken: c.session.MMEAuthToken, MailToken: c.cache["mailAuthToken"]}
	if token := c.cache["mailMMEAuthToken"]; token != "" {
		config.MMEAuthToken = token
	}
	if (!c.loaded && c.cache["mailHostname"] == "" && c.cache["mailAvailable"] == "" && c.cache["mailPrimaryEmail"] == "" && c.cache["mailUsername"] == "") || c.cache["mailAvailable"] == "false" || numericDSID(config.DSID) == "" || config.MMEAuthToken == "" || c.session.ADSID == "" {
		return MailConfig{}, false
	}
	hasICloudMailbox := false
	candidates := []string{config.PrimaryEmail, config.Username, c.session.AppleID, c.fallbackEmail}
	if c.cache["mailAvailable"] == "true" || config.Host != "" {
		candidates = append(candidates, c.cache["nativeICloudAlias"])
	}
	for _, value := range candidates {
		if _, ok := nativeICloudEmail(value); ok {
			hasICloudMailbox = true
			break
		}
	}
	if !hasICloudMailbox {
		return MailConfig{}, false
	}
	if port := c.cache["mailPort"]; port != "" {
		parsed, err := strconv.Atoi(port)
		if err != nil || parsed < 1 || parsed > 65535 {
			return MailConfig{}, false
		}
		config.Port = parsed
	}
	if config.PrimaryEmail == "" {
		if address, ok := nativeEmail(config.Username); ok {
			config.PrimaryEmail = address
		} else if address, ok := nativeICloudEmail(c.cache["nativeICloudAlias"]); ok && (c.cache["mailAvailable"] == "true" || config.Host != "") {
			config.PrimaryEmail = address
		} else if address, ok := nativeICloudEmail(c.session.AppleID); ok {
			config.PrimaryEmail = address
		} else if address, ok := nativeICloudEmail(c.fallbackEmail); ok {
			config.PrimaryEmail = address
		}
	}
	if config.Host == "" {
		_, cloudEmail := nativeICloudEmail(config.PrimaryEmail)
		if c.cache["mailAvailable"] != "true" && !cloudEmail {
			return MailConfig{}, false
		}
		config.Host = "imap.mail.me.com"
	}
	if !validNativeMailHost(config.Host) {
		return MailConfig{}, false
	}
	if _, ok := nativeEmail(config.PrimaryEmail); !ok {
		return MailConfig{}, false
	}
	if config.Username == "" {
		config.Username = config.PrimaryEmail
	}
	if strings.ContainsAny(config.Username, "\r\n\x00") {
		return MailConfig{}, false
	}
	if config.MailToken == "" {
		config.MailToken = config.MMEAuthToken
	}
	deliveryCandidates := []string{config.PrimaryEmail, c.cache["nativeICloudAlias"], config.Username}
	if rawList := strings.TrimSpace(c.cache["mailDeliveryEmails"]); rawList != "" {
		deliveryCandidates = append(deliveryCandidates, strings.Split(rawList, ",")...)
	}
	config.DeliveryEmails = domain.MergeDirectDeliveryEmails(nil, deliveryCandidates...)
	if _, ok := nativeICloudEmail(config.PrimaryEmail); !ok && len(config.DeliveryEmails) > 0 {
		config.PrimaryEmail = config.DeliveryEmails[0]
	}
	c.cache["mailHostname"], c.cache["mailPort"] = config.Host, strconv.Itoa(config.Port)
	c.cache["mailUsername"], c.cache["mailPrimaryEmail"] = config.Username, config.PrimaryEmail
	if len(config.DeliveryEmails) > 0 {
		c.cache["mailDeliveryEmails"] = strings.Join(config.DeliveryEmails, ",")
	}
	return config, true
}
