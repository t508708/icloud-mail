package applenative

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"
	"howett.net/plist"

	"icloud-api/internal/applenative/srp"
	"icloud-api/internal/domain"
)

const (
	gsaOrigin       = "https://gsa.apple.com"
	gsaPath         = "/grandslam/GsService2"
	TokenPET        = "com.apple.gs.idms.pet"
	TokenICloud     = "com.apple.gs.icloud.auth"
	TokenICloudMail = "com.apple.gs.icloud.mail.auth"
	TokenFamily     = "com.apple.gs.icloud.family.auth"
	TokenStorageBuy = "com.apple.gs.icloud.storage.buy"
)

var (
	ErrInvalidCredentials    = errors.New("INVALID_CREDENTIALS")
	ErrAccountLocked         = errors.New("APPLE_ACCOUNT_LOCKED")
	ErrSignInRestricted      = errors.New("APPLE_SIGNIN_RESTRICTED")
	ErrRiskBlocked           = errors.New("APPLE_RISK_BLOCKED")
	ErrGSALoginReview        = errors.New("APPLE_GSA_LOGIN_REVIEW")
	ErrAccountRepairRequired = errors.New("APPLE_ACCOUNT_REPAIR_REQUIRED")
	ErrNativeSessionExpired  = errors.New("NATIVE_SESSION_EXPIRED")
	ErrVerificationCode      = errors.New("INVALID_VERIFICATION_CODE")
	ErrCodeCooldown          = errors.New("APPLE_CODE_COOLDOWN")
	ErrAppTokenMissing       = errors.New("APPLE_APP_TOKEN_MISSING")
)

type RetryError struct {
	Kind  error
	After time.Duration
}

func (e *RetryError) Error() string { return e.Kind.Error() }
func (e *RetryError) Unwrap() error { return e.Kind }

func nativeRetryResponse(status int, header http.Header) bool {
	return status == http.StatusTooManyRequests ||
		(status == http.StatusServiceUnavailable && header.Get("Retry-After") != "")
}

func retryError(kind error, header http.Header) error {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.ParseInt(value, 10, 32); err == nil && seconds > 0 {
		return &RetryError{Kind: kind, After: time.Duration(seconds) * time.Second}
	}
	if until, err := http.ParseTime(value); err == nil {
		if delay := time.Until(until); delay > 0 {
			return &RetryError{Kind: kind, After: delay}
		}
	}
	return kind
}

func waitNativeRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

type GSAClient struct {
	client                  *http.Client
	headers                 func(context.Context) (map[string]string, error)
	requestID               string
	pushToken               string
	country                 string
	partition               string
	AllowAutoPrivacyConsent bool
	grandSlamRetryDelay     func(attempt int) time.Duration
}

type GSASession struct {
	DSID           string
	ADSID          string
	PET            string
	HeartbeatToken string
	IDMSToken      string
	Country        string
	Tokens         map[string]string
	CachedGSTokens map[string]string
	DirectCaptured bool
}

type GSALogin struct {
	DSID                 string
	ADSID                string
	PET                  string
	Country              string
	DirectCaptured       bool
	Continuation         string
	Tokens               map[string]string
	cachedGSTokens       map[string]string
	idms                 string
	key                  []byte
	ticket               []byte
	scnt                 string
	authSessionID        string
	authIdentityToken    string
	webAuthReady         bool
	web2FAVerified       bool
	repairDeferred       bool
	repairContinuation   string
	repairCodeVerified   bool
	repairCodeWas412     bool
	repairConsentSettled bool
	repairSessionToken   string
	repairOAuthContext   string
	repairWidgetKey      string
	repairAuthAttributes string
	repairHeaders        http.Header
}

func (s *GSALogin) RepairDeferred() bool { return s != nil && s.repairDeferred }

func (l *GSALogin) Web2FAVerified() bool { return l != nil && l.web2FAVerified }

func (s *GSALogin) clearRepairCheckpoint() {
	if s == nil {
		return
	}
	s.repairDeferred = false
	s.repairContinuation = ""
	s.repairCodeVerified = false
	s.repairCodeWas412 = false
	s.repairConsentSettled = false
	s.repairSessionToken = ""
	s.repairOAuthContext = ""
	s.repairWidgetKey = ""
	s.repairAuthAttributes = ""
	s.repairHeaders = nil
}

func (s *GSALogin) Clear() {
	if s == nil {
		return
	}
	s.ClearMaster()
	clear(s.Tokens)
	clear(s.cachedGSTokens)
	s.clearRepairCheckpoint()
	s.web2FAVerified = false
	*s = GSALogin{}
}

func (s *GSALogin) ClearMaster() {
	if s == nil {
		return
	}
	clear(s.key)
	clear(s.ticket)
	s.key, s.ticket, s.idms = nil, nil, ""
}

func (s *GSALogin) PasswordEquivalentToken() string {
	if s == nil {
		return ""
	}
	if tok := s.Tokens[TokenPET]; tok != "" {
		return tok
	}
	return s.PET
}

func (s *GSALogin) HeartbeatToken() string {
	if s == nil {
		return ""
	}
	return s.Tokens[TokenHeartbeat]
}

func (s *GSALogin) CachedGSTokens() map[string]string {
	if s == nil || len(s.cachedGSTokens) == 0 {
		return nil
	}
	out := make(map[string]string, len(s.cachedGSTokens))
	for k, v := range s.cachedGSTokens {
		out[k] = v
	}
	return out
}

func (s *GSALogin) HasDirectSessionTokens() bool {
	return s != nil && !s.repairDeferred && s.ADSID != "" && s.PasswordEquivalentToken() != "" && s.HeartbeatToken() != ""
}

func (s *GSALogin) BuildGSASession() (*GSASession, bool) {
	if !s.HasDirectSessionTokens() {
		return nil, false
	}
	tokens := make(map[string]string, len(s.Tokens)+1)
	for k, v := range s.Tokens {
		if v != "" {
			tokens[k] = v
		}
	}
	pet := s.PasswordEquivalentToken()
	tokens[TokenPET] = pet
	direct := s.DirectCaptured || len(s.key) != 32 || len(s.ticket) == 0
	return &GSASession{
		DSID:           s.DSID,
		ADSID:          s.ADSID,
		PET:            pet,
		HeartbeatToken: s.HeartbeatToken(),
		IDMSToken:      s.idms,
		Country:        s.Country,
		Tokens:         tokens,
		CachedGSTokens: s.CachedGSTokens(),
		DirectCaptured: direct,
	}, true
}

func (s *GSALogin) cloneDirectTokens() *GSALogin {
	if s == nil {
		return nil
	}
	out := &GSALogin{
		DSID:           s.DSID,
		ADSID:          s.ADSID,
		PET:            s.PasswordEquivalentToken(),
		Country:        s.Country,
		DirectCaptured: true,
		Tokens:         make(map[string]string, len(s.Tokens)+1),
		idms:           s.idms,
	}
	for k, v := range s.Tokens {
		if v != "" {
			out.Tokens[k] = v
		}
	}
	if out.PET != "" {
		out.Tokens[TokenPET] = out.PET
	}
	if len(s.cachedGSTokens) > 0 {
		out.cachedGSTokens = make(map[string]string, len(s.cachedGSTokens))
		for k, v := range s.cachedGSTokens {
			out.cachedGSTokens[k] = v
		}
	}
	return out
}

func (s *GSALogin) mergeDirectTokens(prev *GSALogin) {
	if s == nil || prev == nil {
		return
	}
	if s.Tokens == nil {
		s.Tokens = make(map[string]string)
	}
	if s.DSID == "" {
		s.DSID = prev.DSID
	}
	if s.ADSID == "" {
		s.ADSID = prev.ADSID
	}
	if s.Country == "" && prev.Country != "" {
		s.Country = prev.Country
	}
	if prevPET := prev.PasswordEquivalentToken(); prevPET != "" && s.PasswordEquivalentToken() == "" {
		s.Tokens[TokenPET] = prevPET
		s.PET = prevPET
	} else if s.PET == "" && s.Tokens[TokenPET] != "" {
		s.PET = s.Tokens[TokenPET]
	}
	for k, v := range prev.Tokens {
		if v != "" && s.Tokens[k] == "" {
			s.Tokens[k] = v
		}
	}
	if len(prev.cachedGSTokens) > 0 {
		if s.cachedGSTokens == nil {
			s.cachedGSTokens = make(map[string]string, len(prev.cachedGSTokens))
		}
		for k, v := range prev.cachedGSTokens {
			if v != "" && s.cachedGSTokens[k] == "" {
				s.cachedGSTokens[k] = v
			}
		}
	}
}

func (s *GSALogin) NeedsPasswordFallback() bool {
	if s != nil && s.repairDeferred {
		return true
	}
	return s.PasswordEquivalentToken() == "" || (s.Tokens[TokenICloud] == "" || s.Tokens[TokenFamily] == "") &&
		(len(s.key) != 32 || len(s.ticket) == 0 || s.idms == "")
}

func NewGSAClient(transport http.RoundTripper, timeout time.Duration, headers func(context.Context) (map[string]string, error)) *GSAClient {
	c := nativeHTTPClient(wrapNativeAppleTransport(transport), timeout, false)
	c.Jar, _ = cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	return &GSAClient{client: c, headers: func(ctx context.Context) (map[string]string, error) {
		provided, err := headers(ctx)
		if err != nil {
			return nil, err
		}
		result := make(map[string]string, len(provided)+1)
		for key, value := range provided {
			if !strings.EqualFold(key, "User-Agent") {
				result[key] = value
			}
		}
		result["User-Agent"] = gsaUserAgent(lookupFamilyHeader(provided, "X-Mme-Client-Info"), lookupFamilyHeader(provided, "User-Agent"))
		return result, nil
	}}
}

func (c *GSAClient) Close() {
	c.pushToken = ""
	c.client.CloseIdleConnections()
}

func (c *GSAClient) SetPushToken(token []byte) {
	c.pushToken = ""
	if len(token) == 32 {
		c.pushToken = strings.ToUpper(hex.EncodeToString(token))
	}
}

// Country returns the normalized ISO-3166-1 alpha-2 country code captured from
// GSA X-Apple-I-Country response headers, if any.
func (c *GSAClient) Country() string {
	if c == nil {
		return ""
	}
	return c.country
}

// ApplyCountryToServiceDataURLs persists a valid captured ISO-2 country code
// into ServiceDataURLs["nativeCountry"].
func (s *GSALogin) ApplyCountryToServiceDataURLs(urls map[string]string) {
	if s == nil || urls == nil {
		return
	}
	if country := strings.ToUpper(strings.TrimSpace(s.Country)); isISO2Country(country) {
		urls["nativeCountry"] = country
	}
}

func (c *GSAClient) Headers(ctx context.Context) (map[string]string, error) {
	h, err := c.headers(ctx)
	if err != nil {
		return nil, err
	}
	if c.country != "" {
		for key := range h {
			if strings.EqualFold(key, "X-Apple-I-Country") {
				delete(h, key)
			}
		}
		h["X-Apple-I-Country"] = c.country
	}
	if c.partition != "" {
		for key := range h {
			if strings.EqualFold(key, "X-Apple-Requested-Partition") {
				delete(h, key)
			}
		}
		h["X-Apple-Requested-Partition"] = c.partition
	}
	return h, nil
}

func gsaCookieURL(path string) *url.URL {
	return &url.URL{Scheme: "https", Host: "gsa.apple.com", Path: path}
}

func (c *GSAClient) RestoreCookies(cookies []domain.NativeCookie) {
	for _, item := range cookies {
		u, err := url.Parse(item.URL)
		if err != nil || u.Scheme != "https" || u.Host != "gsa.apple.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || item.Name == "" || item.Value == "" {
			continue
		}
		path := "/"
		if u.Path == "/auth" || strings.HasPrefix(u.Path, "/auth/") {
			path = u.Path
		} else if strings.HasPrefix(u.Path, "/grandslam/") {
			path = "/grandslam"
		} else if u.Path == "/appleid" || strings.HasPrefix(u.Path, "/appleid/") {
			path = "/appleid"
		}
		c.client.Jar.SetCookies(u, []*http.Cookie{{Name: item.Name, Value: item.Value, Secure: true, Path: path}})
	}
}

func (c *GSAClient) Cookies() []domain.NativeCookie {
	var result []domain.NativeCookie
	for _, path := range []string{"/", "/auth", "/auth/verify", "/auth/verify/phone", "/auth/verify/phone/securitycode", "/auth/verify/trusteddevice", "/auth/verify/trusteddevice/securitycode", "/auth/2sv", "/auth/2sv/trust", gsaPath, "/appleid"} {
		u := gsaCookieURL(path)
		for _, cookie := range c.client.Jar.Cookies(u) {
			inherited := false
			for _, saved := range result {
				parent, _ := url.Parse(saved.URL)
				if saved.Name == cookie.Name && saved.Value == cookie.Value &&
					(parent.Path == "/" || path == parent.Path || strings.HasPrefix(path, parent.Path+"/")) {
					inherited = true
					break
				}
			}
			if inherited {
				continue
			}
			result = append(result, domain.NativeCookie{URL: u.String(), Name: cookie.Name, Value: cookie.Value})
		}
	}
	return result
}

func (c *GSAClient) request(ctx context.Context, method, endpoint string, body []byte, headers map[string]string) (int, http.Header, []byte, error) {
	return c.requestTarget(ctx, method, gsaOrigin+endpoint, endpoint, body, headers)
}

func (c *GSAClient) requestTarget(ctx context.Context, method, targetURL, endpointLabel string, body []byte, headers map[string]string) (int, http.Header, []byte, error) {
	u, err := url.Parse(targetURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" {
		return 0, nil, nil, newGSAProtocolError("gsa_request_build", "", endpointLabel, 0, nil, "", "disallowed_target_host", ErrUpstreamService)
	}
	if port := u.Port(); (port != "" && port != "443") || (strings.Contains(u.Host, ":") && port != "443") {
		return 0, nil, nil, newGSAProtocolError("gsa_request_build", "", endpointLabel, 0, nil, "", "disallowed_target_host", ErrUpstreamService)
	}
	switch strings.ToLower(u.Hostname()) {
	case "gsa.apple.com":
	case "appleid.apple.com", "account.apple.com", "appleid.apple.com.cn", "account.apple.com.cn":
		if u.Path != "/widget/account/repair" && !strings.HasPrefix(u.Path, "/account/manage/repair") {
			return 0, nil, nil, newGSAProtocolError("gsa_request_build", "", endpointLabel, 0, nil, "", "disallowed_target_host", ErrUpstreamService)
		}
	default:
		return 0, nil, nil, newGSAProtocolError("gsa_request_build", "", endpointLabel, 0, nil, "", "disallowed_target_host", ErrUpstreamService)
	}
	idempotent := method == http.MethodGet || method == http.MethodHead
	resp, err := doNativeWithTransientRetry(ctx, c.client, idempotent, func() (*http.Request, error) {
		var bodyReader io.Reader
		if len(body) > 0 {
			bodyReader = bytes.NewReader(body)
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
		if reqErr != nil {
			return nil, reqErr
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return req, nil
	})
	if err != nil {
		if errors.Is(err, errNativeRequestBuild) {
			return 0, nil, nil, newGSAProtocolError("gsa_request_build", "", endpointLabel, 0, nil, "", "request_build_error", ErrUpstreamService)
		}
		if ctx.Err() != nil {
			return 0, nil, nil, ctx.Err()
		}
		return 0, nil, nil, newGSAProtocolError("gsa_network", "", endpointLabel, 0, nil, "", "network_error", ErrUpstreamService)
	}
	defer resp.Body.Close()
	if country := strings.ToUpper(strings.TrimSpace(resp.Header.Get("X-Apple-I-Country"))); len(country) == 2 && country[0] >= 'A' && country[0] <= 'Z' && country[1] >= 'A' && country[1] <= 'Z' {
		c.country = country
	}
	if partition := resp.Header.Get("X-Apple-Requested-Partition"); partition == "0" || partition == "1" {
		c.partition = partition
	}
	if nativeRetryResponse(resp.StatusCode, resp.Header) {
		cause := retryError(ErrRateLimited, resp.Header)
		return resp.StatusCode, resp.Header, nil, newGSAProtocolError("gsa_http", "", endpointLabel, resp.StatusCode, resp.Header, strconv.Itoa(resp.StatusCode), "rate_limited", cause)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	if err != nil || len(body) > maxFamilyReplyBytes {
		clear(body)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return resp.StatusCode, resp.Header, nil, ctxErr
		}
		summary := "read_error"
		if err == nil {
			summary = "response_too_large"
		}
		return resp.StatusCode, resp.Header, nil, newGSAProtocolError("gsa_http_read", "", endpointLabel, resp.StatusCode, resp.Header, "", summary, ErrUpstreamService)
	}
	return resp.StatusCode, resp.Header, body, nil
}

func normalizeGSAClientInfo(value string) string {
	// Apple's gsa.apple.com edge rejects "<macOS;...>" with HTTP 503 while
	// accepting real macOS AuthKit's "<Mac OS X;...>" client info header.
	if strings.Contains(value, "<macOS;") {
		return strings.ReplaceAll(value, "<macOS;", "<Mac OS X;")
	}
	return value
}

func normalizeGSAAuthKitClientInfo(value string) string {
	// gsa.apple.com/auth* (R3_1) additionally requires the third segment to
	// carry the AuthKit framework wrapper rather than bare <com.apple.akd/1.0>.
	value = strings.TrimSpace(normalizeGSAClientInfo(value))
	value = strings.ReplaceAll(value, "<com.apple.akd/1.0 (com.apple.akd/1.0)>", "<com.apple.AuthKit/1 (com.apple.akd/1.0)>")
	if strings.HasSuffix(value, "<com.apple.akd/1.0>") {
		value = strings.TrimSuffix(value, "<com.apple.akd/1.0>") + "<com.apple.AuthKit/1 (com.apple.akd/1.0)>"
	}
	return value
}

var (
	providerHardwareInfo = regexp.MustCompile(`^<([^<>;\r\n]+)>\s+<(?:Mac OS X|macOS);([^<>;\r\n]+);([^<>;\r\n]+)>`)
	providerNetworkUA    = regexp.MustCompile(`(?:^|\s)(CFNetwork/[^\s]+ Darwin/[^\s]+)$`)
)

func hardwareProfileFromClientInfo(info string) (domain.DeviceHardwareProfile, bool) {
	parts := providerHardwareInfo.FindStringSubmatch(strings.TrimSpace(info))
	if len(parts) != 4 {
		return domain.DeviceHardwareProfile{}, false
	}
	return domain.DeviceHardwareProfile{ModelIdentifier: parts[1], OSVersion: parts[2], OSBuild: parts[3]}, true
}

// Apple's gsa.apple.com edge resets or blackholes requests carrying the bare
// "akd/1.0 CFNetwork/..." User-Agent before returning an HTTP status, while
// accepting "com.apple.akd/1.0 CFNetwork/..." (matching the bundle identifier
// in X-Mme-Client-Info). Preserve the persona's CFNetwork/Darwin network stack suffix.
func normalizeGSAUserAgent(ua string) string {
	trimmed := strings.TrimSpace(ua)
	if trimmed == "" {
		return ""
	}
	sep := strings.IndexFunc(trimmed, unicode.IsSpace)
	if sep < 0 {
		return ua
	}
	head := trimmed[:sep]
	if !strings.EqualFold(head, "akd/1.0") {
		return ua
	}
	rest := strings.TrimLeftFunc(trimmed[sep:], unicode.IsSpace)
	const cfPrefix = "CFNetwork/"
	if len(rest) <= len(cfPrefix) || !strings.EqualFold(rest[:len(cfPrefix)], cfPrefix) {
		return ua
	}
	nextRune, _ := utf8.DecodeRuneInString(rest[len(cfPrefix):])
	if nextRune == utf8.RuneError || unicode.IsSpace(nextRune) {
		return ua
	}
	return "com.apple.akd/1.0 " + rest
}

func gsaUserAgent(clientInfo, supplied string) string {
	if normalized := normalizeGSAUserAgent(supplied); normalized != "" {
		return normalized
	}
	profile, _ := hardwareProfileFromClientInfo(clientInfo)
	if known, ok := hardwareProfileForOSVersion(profile.OSVersion); ok {
		return normalizeGSAUserAgent(known.AKDUserAgent)
	}
	return normalizeGSAUserAgent(defaultDeviceHardwareProfile().AKDUserAgent)
}

const maxGrandSlamAttempts = 3

func cryptoRandDuration(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return limit / 2
	}
	return time.Duration(binary.LittleEndian.Uint64(raw[:]) % uint64(limit))
}

func defaultGrandSlamRetryDelay(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	shift := min(attempt-1, 3)
	base := time.Duration(1000<<shift) * time.Millisecond
	if base > 8*time.Second {
		base = 8 * time.Second
	}
	minDelay := base * 3 / 4
	span := base / 2
	return minDelay + cryptoRandDuration(span+1)
}

func isGrandSlamRetryableStatus(status int) bool {
	switch status {
	case http.StatusNoContent,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

var allowedGSACPDHeaderNames = map[string]string{
	"x-apple-i-md":                        "X-Apple-I-MD",
	"x-apple-i-md-m":                      "X-Apple-I-MD-M",
	"x-apple-i-md-rinfo":                  "X-Apple-I-MD-RINFO",
	"x-apple-i-md-lu":                     "X-Apple-I-MD-LU",
	"x-apple-i-md-data":                   "X-Apple-I-MD-Data",
	"x-apple-i-srl-no":                    "X-Apple-I-SRL-NO",
	"x-apple-i-client-time":               "X-Apple-I-Client-Time",
	"x-apple-i-timezone":                  "X-Apple-I-TimeZone",
	"x-apple-i-timezone-offset":           "X-Apple-I-TimeZone-Offset",
	"x-apple-i-locale":                    "X-Apple-I-Locale",
	"x-apple-locale":                      "X-Apple-Locale",
	"x-apple-i-country":                   "X-Apple-I-Country",
	"x-apple-requested-partition":         "X-Apple-Requested-Partition",
	"x-apple-i-device-configuration-mode": "X-Apple-I-Device-Configuration-Mode",
	"x-apple-i-deviceusermode":            "X-Apple-I-DeviceUserMode",
	"x-mme-device-id":                     "X-Mme-Device-Id",
	"x-mme-client-info":                   "X-Mme-Client-Info",
}

func canonicalGSACPDHeader(key string) (string, bool) {
	canonical, ok := allowedGSACPDHeaderNames[strings.ToLower(strings.TrimSpace(key))]
	return canonical, ok
}

func (c *GSAClient) grandSlam(ctx context.Context, fields map[string]any) (map[string]any, http.Header, error) {
	op := familyString(fields["o"])
	maxAttempts := 1
	if strings.EqualFold(op, "init") {
		maxAttempts = maxGrandSlamAttempts
	}
	lastStatus := 0
	var lastHeaders http.Header
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt != 0 {
			delay := defaultGrandSlamRetryDelay(attempt)
			if c.grandSlamRetryDelay != nil {
				delay = c.grandSlamRetryDelay(attempt)
			}
			if err := waitNativeRetry(ctx, delay); err != nil {
				return nil, nil, err
			}
		} else if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		h, err := c.Headers(ctx)
		if err != nil {
			return nil, nil, err
		}
		clientInfo := normalizeGSAAuthKitClientInfo(lookupFamilyHeader(h, "X-Mme-Client-Info"))
		route := ResolveServiceRoute(h)
		normCountry, defaultLang, defaultLocale, _, defaultPart := CountryLocaleDefaults(route.Region)
		cpdLocale := route.Locale
		if cpdLocale == "" {
			cpdLocale = defaultLocale
		}
		cpdPartition := route.Partition
		if cpdPartition == "" {
			cpdPartition = defaultPart
		}
		cpd := map[string]any{"bootstrap": true, "icscrec": true, "pbe": false, "prkgen": true, "svct": "iCloud"}
		if c.pushToken != "" {
			cpd["svct"] = "icloud"
			cpd["capp"] = "AppleIDSettings"
			cpd["cbid"] = "com.apple.systempreferences.AppleIDSettings"
			cpd["loc"], cpd["cou"] = cpdLocale, normCountry
			cpd["X-Apple-I-Device-Configuration-Mode"] = "0"
			cpd["X-Apple-Requested-Partition"] = cpdPartition
			cpd["X-Apple-Security-Upgrade-Context"] = "com.apple.authkit.generic"
			cpd["at"], cpd["ckgen"], cpd["fcd"] = 0, true, true
		}
		for k, v := range h {
			canonical, allowed := canonicalGSACPDHeader(k)
			if !allowed || strings.TrimSpace(v) == "" {
				continue
			}
			if canonical == "X-Mme-Client-Info" {
				cpd[canonical] = clientInfo
				continue
			}
			cpd[canonical] = v
		}
		if lookupFamilyHeader(h, "X-Apple-I-TimeZone-Offset") == "" {
			if offset := routeTimezoneOffset(route, time.Now()); offset != "" {
				cpd["X-Apple-I-TimeZone-Offset"] = offset
			}
		}
		delete(cpd, "ptkn")
		if c.pushToken != "" {
			cpd["ptkn"] = c.pushToken
		}
		if c.requestID != "" {
			cpd["X-Apple-I-Request-UUID"] = c.requestID
		}
		fields["cpd"] = cpd
		body, err := plist.Marshal(map[string]any{"Header": map[string]any{"Version": "1.0.1"}, "Request": fields}, plist.XMLFormat)
		if err != nil {
			return nil, nil, newGSAProtocolError("gsa_"+op, "", gsaPath, 0, nil, "", "marshal_error", ErrUpstreamService)
		}
		userAgent := normalizeGSAUserAgent(gsaUserAgent(clientInfo, lookupFamilyHeader(h, "User-Agent")))
		headers := map[string]string{
			"Content-Type":      "text/x-xml-plist",
			"Accept":            "*/*",
			"User-Agent":        userAgent,
			"X-Mme-Client-Info": clientInfo,
			"Accept-Language":   acceptLanguageHeader(lookupFamilyHeader(h, "Accept-Language"), defaultLang),
		}
		if c.pushToken != "" {
			headers["X-Apple-AK-Context-Type"] = "icloud"
			headers["X-Apple-Client-App-Name"] = "AppleIDSettings"
			headers["X-Apple-I-Client-Bundle-Id"] = "com.apple.systempreferences.AppleIDSettings"
		}
		for _, name := range []string{
			"X-Apple-I-MD",
			"X-Apple-I-MD-M",
			"X-Mme-Device-Id",
			"X-Apple-I-MD-LU",
			"X-Apple-I-MD-RINFO",
		} {
			if _, exists := headers[name]; exists {
				continue
			}
			if value := strings.TrimSpace(lookupFamilyHeader(h, name)); value != "" {
				headers[name] = value
			}
		}
		status, responseHeaders, data, err := c.request(ctx, http.MethodPost, gsaPath, body, headers)
		clear(body)
		if err != nil {
			return nil, nil, withGSAStage(err, "gsa_"+op, "")
		}
		lastStatus = status
		lastHeaders = responseHeaders
		if status == http.StatusOK {
			if responseHeaders.Get("Retry-After") != "" {
				clear(data)
				return nil, nil, retryError(ErrRateLimited, responseHeaders)
			}
			if len(bytes.TrimSpace(data)) == 0 {
				clear(data)
				lastErr = newGSAProtocolError("gsa_"+op, "", gsaPath, status, responseHeaders, "", "invalid_plist_body", ErrUpstreamService)
				continue
			}
			var doc map[string]any
			_, err := plist.Unmarshal(data, &doc)
			clear(data)
			if err == nil {
				if value := familyObject(doc["Response"]); value != nil {
					return value, responseHeaders, nil
				}
				return nil, nil, newGSAProtocolError("gsa_"+op, "", gsaPath, status, responseHeaders, "", "missing_response", ErrUpstreamService)
			}
			lastErr = newGSAProtocolError("gsa_"+op, "", gsaPath, status, responseHeaders, "", "invalid_plist_body", ErrUpstreamService)
			continue
		}
		clear(data)
		if status == http.StatusForbidden || status == 421 {
			return nil, nil, newGSAProtocolError("gsa_"+op, "", gsaPath, status, responseHeaders, strconv.Itoa(status), "risk_blocked", ErrRiskBlocked)
		}
		if responseHeaders.Get("Retry-After") != "" {
			return nil, nil, retryError(ErrRateLimited, responseHeaders)
		}
		if !isGrandSlamRetryableStatus(status) {
			return nil, nil, newGSAProtocolError("gsa_"+op, "", gsaPath, status, responseHeaders, strconv.Itoa(status), "http_status_error", ErrUpstreamService)
		}
		lastErr = newGSAProtocolError("gsa_"+op, "", gsaPath, status, responseHeaders, strconv.Itoa(status), "http_status_error", ErrUpstreamService)
	}
	if lastErr != nil {
		return nil, nil, lastErr
	}
	return nil, nil, newGSAProtocolError("gsa_"+op, "", gsaPath, lastStatus, lastHeaders, strconv.Itoa(lastStatus), "http_status_error", ErrUpstreamService)
}

// GSAStatusError carries Apple's numeric status code in typed form so
// callers classify with errors.Is/errors.As instead of parsing the
// code out of message strings (wave14 unified classification). Kind
// is the mapped sentinel; Code is the raw Apple ec value and is kept
// for diagnostics even when the kind is a specific sentinel.
type GSAStatusError struct {
	Code int64
	Kind error
}

func (e *GSAStatusError) Error() string {
	if e.Kind == nil {
		return fmt.Sprintf("gsa_ec_%d", e.Code)
	}
	return fmt.Sprintf("%s: gsa_ec_%d", e.Kind, e.Code)
}

func (e *GSAStatusError) Unwrap() error { return e.Kind }

// AccountRiskEvidence ignores plain HTTP denials without an Apple business code.
func AccountRiskEvidence(err error) error {
	switch {
	case errors.Is(err, ErrAccountLocked):
		return ErrAccountLocked
	case errors.Is(err, ErrSignInRestricted):
		return ErrSignInRestricted
	}
	var status *GSAStatusError
	if errors.As(err, &status) && status != nil {
		switch kind := gsaErrorKind(status.Code); kind {
		case ErrAccountLocked, ErrSignInRestricted, ErrRiskBlocked:
			return kind
		}
	}
	var auth *GSAAuthError
	if errors.As(err, &auth) && auth != nil {
		code, _ := strconv.ParseInt(strings.TrimSpace(auth.AppleErrorCode), 10, 64)
		switch kind := gsaErrorKind(code); kind {
		case ErrAccountLocked, ErrSignInRestricted, ErrRiskBlocked:
			return kind
		}
		if auth.Stage == "http_transport" && errors.Is(auth.Err, ErrRiskBlocked) {
			return ErrRiskBlocked
		}
		if auth.HTTPStatus == http.StatusForbidden || auth.HTTPStatus == 421 {
			return nil
		}
	}
	if errors.Is(err, ErrRiskBlocked) {
		return ErrRiskBlocked
	}
	return nil
}

func gsaLoginStatus(doc map[string]any) (map[string]any, error) {
	status, err := gsaStatus(doc)
	var business *GSAStatusError
	if errors.As(err, &business) {
		switch business.Code {
		case -20751, -80045, -22411:
			return status, &GSAStatusError{Code: business.Code, Kind: ErrGSALoginReview}
		}
	}
	return status, err
}

// IsTwoFactorCodeValidationError reports whether err indicates Apple rejected
// a submitted 2FA security code — either via the canonical wrong-code error
// (-21669 / HTTP 400-412 invalid code) or via the native /validate plist
// protocol rejection (-27589, commonly returned when Apple rejects an offline
// trusted-device code on /grandslam/GsService2/validate).
func IsTwoFactorCodeValidationError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrVerificationCode) {
		return true
	}
	var statusErr *GSAStatusError
	if errors.As(err, &statusErr) && statusErr != nil && statusErr.Code == -27589 {
		return true
	}
	var diagnostic *GSAAuthError
	if errors.As(err, &diagnostic) && diagnostic != nil && strings.TrimSpace(diagnostic.AppleErrorCode) == "-27589" {
		return true
	}
	return false
}

// gsaErrorKind is the single mapping point from Apple GSA status
// codes to local error kinds. Codes without an established meaning
// stay ErrUpstreamService but keep their numeric code on the error.
func gsaErrorKind(ec int64) error {
	switch ec {
	case -20208, -20209, -20210, -20755: // locked / account restricted / security locked / inactive
		return ErrAccountLocked
	case -20283, -22420, -22422: // sign-in or password/auth method restricted
		return ErrSignInRestricted
	case -22421, -22410: // high-risk rejection / cannot complete action
		return ErrRiskBlocked
	case -28043: // Anisette MD / device attestation rejected (recoverable via device proof refresh)
		return ErrDeviceIdentityRequired
	case -22406, -20101, -20970, -29004: // bad credentials / authentication signature failure
		return ErrInvalidCredentials
	case -21669: // wrong verification code
		return ErrVerificationCode
	// -22411 is deliberately NOT mapped here: its "main session
	// expired" meaning is specific to the apptokens operation, which
	// classifies it from the typed code (see RefreshAppToken). In SRP
	// login flows gsaLoginStatus classifies it as a login review.
	default:
		return ErrUpstreamService
	}
}

func gsaStatus(doc map[string]any) (map[string]any, error) {
	status := familyObject(doc["Status"])
	if status == nil {
		status = doc
	}
	switch status["ec"].(type) {
	case int, int64, uint64:
	default:
		return status, fmt.Errorf("%w: gsa_ec_non_numeric", ErrUpstreamService)
	}
	ec := familyInt(status["ec"])
	if ec == 0 {
		return status, nil
	}
	return status, &GSAStatusError{Code: ec, Kind: gsaErrorKind(ec)}
}

func deriveGSAKey(password []byte, protocol string, salt []byte, iterations int64) ([]byte, error) {
	if iterations < 1 || iterations > 1000000 || len(salt) == 0 || len(salt) > 1024 {
		return nil, ErrUpstreamService
	}
	hash := sha256.Sum256(password)
	defer clear(hash[:])
	switch protocol {
	case "s2k":
		return pbkdf2.Key(sha256.New, string(hash[:]), salt, int(iterations), 32)
	case "s2k_fo":
		return pbkdf2.Key(sha256.New, hex.EncodeToString(hash[:]), salt, int(iterations), 32)
	default:
		return nil, ErrUpstreamService
	}
}

func gsaMAC(key []byte, inputs ...string) []byte {
	mac := hmac.New(sha256.New, key)
	for _, part := range inputs {
		_, _ = io.WriteString(mac, part)
	}
	return mac.Sum(nil)
}

func decryptSPD(key, encrypted []byte) (map[string]any, error) {
	if len(encrypted) == 0 || len(encrypted)%aes.BlockSize != 0 {
		return nil, ErrUpstreamService
	}
	extra := gsaMAC(key, "extra data key:")
	defer clear(extra)
	block, err := aes.NewCipher(extra)
	if err != nil {
		return nil, ErrUpstreamService
	}
	plain := make([]byte, len(encrypted))
	defer clear(plain)
	iv := gsaMAC(key, "extra data iv:")
	defer clear(iv)
	cipher.NewCBCDecrypter(block, iv[:aes.BlockSize]).CryptBlocks(plain, encrypted)
	padding := int(plain[len(plain)-1])
	if padding < 1 || padding > aes.BlockSize {
		return nil, ErrUpstreamService
	}
	for _, value := range plain[len(plain)-padding:] {
		if int(value) != padding {
			return nil, ErrUpstreamService
		}
	}
	var document map[string]any
	if _, err := plist.Unmarshal(plain[:len(plain)-padding], &document); err != nil {
		return nil, ErrUpstreamService
	}
	return document, nil
}

func allowedGSToken(service string) bool {
	switch service {
	case TokenPET, TokenICloud, TokenICloudMail, TokenFamily, TokenStorageBuy, "com.apple.gs.idms.hb", "com.apple.gs.appleid.auth":
		return true
	default:
		return false
	}
}

func isPrintableASCIIToken(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for _, b := range data {
		if b < 0x20 || b > 0x7e {
			return false
		}
	}
	return true
}

func parseAppleTokenHeader(raw string) (prefix, token string, hasPrefix bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
	}
	if !strings.Contains(trimmed, ":") {
		for _, enc := range []*base64.Encoding{
			base64.StdEncoding,
			base64.RawStdEncoding,
			base64.URLEncoding,
			base64.RawURLEncoding,
		} {
			decoded, err := enc.DecodeString(trimmed)
			if err != nil {
				continue
			}
			if isPrintableASCIIToken(decoded) && bytes.IndexByte(decoded, ':') > 0 {
				left, right, ok := strings.Cut(string(decoded), ":")
				clear(decoded)
				return strings.TrimSpace(left), strings.TrimSpace(right), ok
			}
			clear(decoded)
		}
		return "", trimmed, false
	}
	left, right, ok := strings.Cut(trimmed, ":")
	return strings.TrimSpace(left), strings.TrimSpace(right), ok
}

func (s *GSALogin) collectTokens(headers http.Header) {
	if s == nil || len(headers) == 0 {
		return
	}
	if s.Tokens == nil {
		s.Tokens = make(map[string]string)
	}
	for _, header := range []string{"X-Apple-PE-Token", "X-Apple-HB-Token", "X-Apple-GS-Token"} {
		for _, encoded := range headers.Values(header) {
			prefix, token, hasPrefix := parseAppleTokenHeader(encoded)
			if token == "" {
				continue
			}
			switch header {
			case "X-Apple-PE-Token":
				if hasPrefix && s.ADSID == "" && prefix != "" && !strings.HasPrefix(prefix, "com.apple.") {
					s.ADSID = prefix
				}
				if hasPrefix || s.PET == "" {
					s.Tokens[TokenPET] = token
					s.PET = token
				}
			case "X-Apple-HB-Token":
				if hasPrefix && s.ADSID == "" && prefix != "" && !strings.HasPrefix(prefix, "com.apple.") {
					s.ADSID = prefix
				}
				s.Tokens[TokenHeartbeat] = token
			case "X-Apple-GS-Token":
				if s.cachedGSTokens == nil {
					s.cachedGSTokens = make(map[string]string)
				}
				if hasPrefix {
					if allowedGSToken(prefix) {
						s.Tokens[prefix] = token
						if prefix == TokenPET {
							s.PET = token
						}
						s.cachedGSTokens[prefix] = token
					} else if strings.HasPrefix(prefix, "com.apple.") {
						s.cachedGSTokens[prefix] = token
					} else {
						if s.ADSID == "" && prefix != "" {
							s.ADSID = prefix
						}
						s.cachedGSTokens["default"] = token
					}
				} else {
					s.cachedGSTokens["default"] = token
				}
			}
		}
	}
}

func (s *GSALogin) inheritPost2FAAuthContext(prev *GSALogin) {
	if s == nil || prev == nil {
		return
	}
	if s.scnt == "" {
		s.scnt = prev.scnt
	}
	if s.authSessionID == "" {
		s.authSessionID = prev.authSessionID
	}
	if s.repairSessionToken == "" {
		s.repairSessionToken = prev.repairSessionToken
	}
	if s.repairOAuthContext == "" {
		s.repairOAuthContext = prev.repairOAuthContext
	}
	if s.repairWidgetKey == "" {
		s.repairWidgetKey = prev.repairWidgetKey
	}
	if s.repairAuthAttributes == "" {
		s.repairAuthAttributes = prev.repairAuthAttributes
	}
}

func (c *GSAClient) Login(ctx context.Context, email string, password []byte) (*GSALogin, error) {
	return c.loginWithMode(ctx, nil, email, password, true)
}

func (c *GSAClient) LoginAfter2FA(ctx context.Context, email string, password []byte) (*GSALogin, error) {
	return c.LoginAfter2FAWithState(ctx, nil, email, password)
}

// DirectSessionAfter2FA builds a reusable GSASession directly from post-2FA
// captured headers when ADSID, PET, and HeartbeatToken are already present and
// the caller does not require an extra password SRP AppTokens exchange.
func DirectSessionAfter2FA(state *GSALogin) (*GSASession, bool) {
	return state.BuildGSASession()
}

func (s *GSALogin) cloneWithoutPET() *GSALogin {
	if s == nil {
		return nil
	}
	cp := *s
	cp.PET = ""
	if len(s.Tokens) > 0 {
		cp.Tokens = make(map[string]string, len(s.Tokens))
		for k, v := range s.Tokens {
			if k == TokenPET || v == "" {
				continue
			}
			cp.Tokens[k] = v
		}
	} else {
		cp.Tokens = nil
	}
	if len(s.cachedGSTokens) > 0 {
		cp.cachedGSTokens = make(map[string]string, len(s.cachedGSTokens))
		for k, v := range s.cachedGSTokens {
			if k == TokenPET || v == "" {
				continue
			}
			cp.cachedGSTokens[k] = v
		}
	} else {
		cp.cachedGSTokens = nil
	}
	return &cp
}

func (s *GSALogin) clearPre2FATokens() {
	if s == nil {
		return
	}
	// Pre-2FA / repair challenges must not retain partial or temporary PET/app/heartbeat tokens
	// (e.g. GTMd emitted alongside secondaryAuth) that would skip post-2FA relogin.
	s.PET = ""
	delete(s.Tokens, TokenPET)
	delete(s.Tokens, TokenICloud)
	delete(s.Tokens, TokenICloudMail)
	delete(s.Tokens, TokenFamily)
	delete(s.Tokens, TokenStorageBuy)
	delete(s.Tokens, TokenAppleIDAuth)
	delete(s.Tokens, TokenHeartbeat)
	clear(s.cachedGSTokens)
}

// LoginAfter2FAWithState performs post-2FA GrandSlam login while inheriting rotated
// Web Auth / repair headers from prev when post-2FA SRP still requires repair.
// When password is empty and prev already carries direct-captured PET+ADSID+HB,
// it avoids a redundant password SRP round-trip; when secondary SRP is rejected
// upstream after 2FA, any direct-captured session tokens on prev are preserved.
// When prev has completed Web 2FA verification (Web2FAVerified), pre-trust PET
// tokens (such as GTMd) are stripped and never resurrected via fallback.
func (c *GSAClient) LoginAfter2FAWithState(ctx context.Context, prev *GSALogin, email string, password []byte) (*GSALogin, error) {
	web2FAVerified := prev != nil && prev.Web2FAVerified()
	if !web2FAVerified && len(password) == 0 && prev.HasDirectSessionTokens() {
		return prev.cloneDirectTokens(), nil
	}
	effectivePrev := prev
	if web2FAVerified {
		effectivePrev = prev.cloneWithoutPET()
	}
	state, err := c.loginWithMode(ctx, effectivePrev, email, password, false)
	if err != nil {
		if !web2FAVerified && prev.HasDirectSessionTokens() && ctx.Err() == nil &&
			!errors.Is(err, ErrInvalidCredentials) &&
			!errors.Is(err, ErrAccountLocked) &&
			!errors.Is(err, ErrAccountRepairRequired) {
			return prev.cloneDirectTokens(), nil
		}
		return nil, err
	}
	state.mergeDirectTokens(effectivePrev)
	return state, nil
}

func (c *GSAClient) loginWithMode(ctx context.Context, prev *GSALogin, email string, password []byte, allowDeferRepairTo2FA bool) (*GSALogin, error) {
	state, headers, err := c.loginOnce(ctx, email, password, true)
	if err != nil {
		return nil, err
	}
	if isGSARepairContinuation(state.Continuation) {
		if !allowDeferRepairTo2FA {
			state.inheritPost2FAAuthContext(prev)
		}
		repairErr := c.completeAccountRepair(ctx, state, headers, gsaRepairMode{
			allowStepUpDefer: allowDeferRepairTo2FA,
			allowAuthProbe:   true,
		})
		if repairErr != nil {
			if allowDeferRepairTo2FA && isGSARepairStepUpRequired(repairErr) {
				state.repairDeferred = true
				state.repairContinuation = state.Continuation
				state.Continuation = "trustedDeviceSecondaryAuth"
				return state, nil
			}
			state.Clear()
			return nil, repairErr
		}
		state.clearRepairCheckpoint()
		state.Clear()
		repairedState, postHeaders, reloginErr := c.loginOnce(ctx, email, password, false)
		if reloginErr != nil {
			return nil, reloginErr
		}
		if isGSARepairContinuation(repairedState.Continuation) {
			au := repairedState.Continuation
			repairedState.Clear()
			return nil, newGSAProtocolError("gsa_repair_relogin", "", gsaPath, http.StatusOK, postHeaders, safeGSAServiceCode(au), "repair_persisted", ErrAccountRepairRequired)
		}
		return repairedState, nil
	}
	return state, nil
}

func (c *GSAClient) loginOnce(ctx context.Context, email string, password []byte, allowRepair bool) (*GSALogin, http.Header, error) {
	c.requestID = strings.ToUpper(uuid.NewString())
	params := srp.NewParams()
	client, err := srp.NewClient(params, email)
	if err != nil {
		return nil, nil, err
	}
	initial, initialHeaders, err := c.grandSlam(ctx, map[string]any{"o": "init", "u": email, "A2k": client.PublicABytes(), "ps": []string{"s2k", "s2k_fo"}})
	if err != nil {
		return nil, nil, err
	}
	initialStatus, err := gsaLoginStatus(initial)
	if err != nil {
		code := strconv.FormatInt(familyInt(initialStatus["ec"]), 10)
		if errors.Is(err, ErrInvalidCredentials) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "invalid_credentials", err)
		}
		if errors.Is(err, ErrGSALoginReview) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "login_review", err)
		}
		if errors.Is(err, ErrSignInRestricted) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "signin_restricted", err)
		}
		if errors.Is(err, ErrAccountLocked) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "account_locked", err)
		}
		if errors.Is(err, ErrRiskBlocked) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "risk_blocked", err)
		}
		if errors.Is(err, ErrDeviceIdentityRequired) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "device_attestation_failed", err)
		}
		if errors.Is(err, ErrUpstreamService) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, code, "plist_status_error", err)
		}
		return nil, nil, err
	}
	salt, _ := initial["s"].([]byte)
	serverPublic, _ := initial["B"].([]byte)
	challenge := familyString(initial["c"])
	if len(serverPublic) == 0 || len(serverPublic) > 256 || challenge == "" {
		return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, "", "missing_srp_challenge", ErrUpstreamService)
	}
	derived, err := deriveGSAKey(password, familyString(initial["sp"]), salt, familyInt(initial["i"]))
	if err != nil {
		if errors.Is(err, ErrUpstreamService) {
			return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, "", "invalid_srp_parameters", ErrUpstreamService)
		}
		return nil, nil, err
	}
	defer clear(derived)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	proof, key, err := client.ProcessChallenge(params.DeriveX(salt, derived), salt, new(big.Int).SetBytes(serverPublic))
	if err != nil {
		return nil, nil, newGSAProtocolError("gsa_init", "", gsaPath, http.StatusOK, initialHeaders, "", "srp_process_failed", ErrUpstreamService)
	}
	defer clear(key)
	defer clear(proof)
	done, headers, err := c.grandSlam(ctx, map[string]any{"o": "complete", "u": email, "c": challenge, "M1": proof})
	if err != nil {
		return nil, nil, err
	}
	status, err := gsaLoginStatus(done)
	if err != nil {
		code := strconv.FormatInt(familyInt(status["ec"]), 10)
		if errors.Is(err, ErrInvalidCredentials) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "invalid_credentials", err)
		}
		if errors.Is(err, ErrGSALoginReview) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "login_review", err)
		}
		if errors.Is(err, ErrSignInRestricted) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "signin_restricted", err)
		}
		if errors.Is(err, ErrAccountLocked) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "account_locked", err)
		}
		if errors.Is(err, ErrRiskBlocked) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "risk_blocked", err)
		}
		if errors.Is(err, ErrDeviceIdentityRequired) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "device_attestation_failed", err)
		}
		if errors.Is(err, ErrUpstreamService) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, code, "plist_status_error", err)
		}
		return nil, nil, err
	}
	serverProof, _ := done["M2"].([]byte)
	if err := client.VerifyServer(serverProof); err != nil {
		return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, "", "srp_verify_failed", ErrUpstreamService)
	}
	encrypted, _ := done["spd"].([]byte)
	spd, err := decryptSPD(key, encrypted)
	if err != nil {
		if errors.Is(err, ErrUpstreamService) {
			return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, "", "spd_decrypt_failed", ErrUpstreamService)
		}
		return nil, nil, err
	}
	state := &GSALogin{DSID: numericDSID(spd["dsid"]), ADSID: familyString(spd["adsid"]), idms: familyString(spd["GsIdmsToken"]),
		Continuation: familyString(status["au"]), Tokens: make(map[string]string)}
	state.key, _ = spd["sk"].([]byte)
	state.ticket, _ = spd["c"].([]byte)
	validContinuation := state.Continuation == "" ||
		state.Continuation == "trustedDeviceSecondaryAuth" ||
		state.Continuation == "secondaryAuth" ||
		isGSARepairContinuation(state.Continuation)
	if state.ADSID == "" || !validContinuation || (state.Continuation != "" && state.idms == "") {
		au := state.Continuation
		state.Clear()
		return nil, nil, newGSAProtocolError("gsa_complete", "", gsaPath, http.StatusOK, headers, safeGSAServiceCode(au), "invalid_continuation", ErrUpstreamService)
	}
	if !allowRepair && isGSARepairContinuation(state.Continuation) {
		state.captureAuthHeaders(initialHeaders)
		state.captureAuthHeaders(headers)
		if state.Country == "" && isISO2Country(c.country) {
			state.Country = c.country
		}
		state.clearPre2FATokens()
		return state, headers, nil
	}
	if state.Continuation == "" {
		for service, entry := range familyObject(spd["t"]) {
			if token := familyString(familyObject(entry)["token"]); allowedGSToken(service) && token != "" {
				state.Tokens[service] = token
				if service == TokenPET {
					state.PET = token
				}
			}
		}
	}
	state.captureAuthHeaders(initialHeaders)
	state.captureAuthHeaders(headers)
	if state.Country == "" && isISO2Country(c.country) {
		state.Country = c.country
	}
	state.collectTokens(headers)
	if state.Continuation != "" {
		state.clearPre2FATokens()
	}
	return state, headers, nil
}

func (s *GSALogin) IDMSToken() string {
	if s == nil {
		return ""
	}
	return s.idms
}

// AppTokenSession copies renewal material before FetchRequiredTokens clears the
// live master. Callers must encrypt the copy and clear it when finished.
func (s *GSALogin) AppTokenSession() domain.NativeGSAAppSession {
	if s == nil {
		return domain.NativeGSAAppSession{}
	}
	return domain.NativeGSAAppSession{IdentityToken: s.idms, SessionKey: bytes.Clone(s.key), Ticket: bytes.Clone(s.ticket)}
}

func (c *GSAClient) RefreshAppToken(ctx context.Context, adsid string, session domain.NativeGSAAppSession, service string) (string, error) {
	if adsid == "" || session.IdentityToken == "" || len(session.SessionKey) != 32 || len(session.Ticket) == 0 {
		return "", ErrAppTokenMissing
	}
	if service != TokenAppleIDAuth && service != TokenHeartbeat && service != TokenICloud && service != TokenFamily && service != TokenStorageBuy {
		return "", ErrAppTokenMissing
	}
	state := &GSALogin{ADSID: adsid, idms: session.IdentityToken, key: bytes.Clone(session.SessionKey), ticket: bytes.Clone(session.Ticket), Tokens: make(map[string]string)}
	defer state.Clear()
	if err := c.fetchTokens(ctx, state, service); err != nil {
		return "", err
	}
	return state.Tokens[service], nil
}

func (c *GSAClient) FetchRequiredTokens(ctx context.Context, state *GSALogin) error {
	defer state.ClearMaster()
	if err := c.fetchTokens(ctx, state, TokenPET, TokenICloud, TokenFamily); err != nil {
		return err
	}
	_ = c.fetchTokens(ctx, state, TokenStorageBuy)
	_ = c.fetchTokens(ctx, state, TokenHeartbeat)
	_ = c.fetchTokens(ctx, state, TokenAppleIDAuth)
	return nil
}

func (c *GSAClient) FetchPET(ctx context.Context, state *GSALogin) (string, error) {
	defer state.ClearMaster()
	if err := c.fetchTokens(ctx, state, TokenPET); err != nil {
		return "", err
	}
	return state.Tokens[TokenPET], nil
}

func (c *GSAClient) fetchTokens(ctx context.Context, state *GSALogin, services ...string) error {
	if state.Continuation != "" {
		return ErrNativeSessionExpired
	}
	if state.RepairDeferred() {
		return ErrAppTokenMissing
	}
	for _, service := range services {
		if state.Tokens[service] != "" {
			continue
		}
		// PET is issued by password authentication, never by apptokens.
		if service == TokenPET {
			return ErrAppTokenMissing
		}
		if len(state.key) != 32 || len(state.ticket) == 0 || state.idms == "" {
			return ErrAppTokenMissing
		}
		checksum := gsaMAC(state.key, "apptokens", state.ADSID, service)
		resp, respHeaders, err := c.grandSlam(ctx, map[string]any{
			"o": "apptokens", "u": state.ADSID, "t": state.idms, "c": state.ticket, "app": []string{service}, "checksum": checksum,
		})
		clear(checksum)
		if err != nil {
			return err
		}
		if statusDoc, err := gsaStatus(resp); err != nil {
			code := ""
			if statusDoc != nil {
				code = strconv.FormatInt(familyInt(statusDoc["ec"]), 10)
			}
			if errors.Is(err, ErrAccountLocked) {
				return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, code, "account_locked", err)
			}
			if errors.Is(err, ErrSignInRestricted) {
				return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, code, "signin_restricted", err)
			}
			if errors.Is(err, ErrRiskBlocked) {
				return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, code, "risk_blocked", err)
			}
			if errors.Is(err, ErrDeviceIdentityRequired) {
				return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, code, "device_attestation_failed", err)
			}
			var statusErr *GSAStatusError
			if errors.As(err, &statusErr) && statusErr.Code == -22411 {
				// In the apptokens scope -22411 means the main session
				// expired and silent token issuance was refused.
				return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, code, "plist_status_error", &GSAStatusError{Code: -22411, Kind: ErrNativeSessionExpired})
			}
			if errors.Is(err, ErrUpstreamService) {
				return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, code, "plist_status_error", err)
			}
			return err
		}
		box, _ := resp["et"].([]byte)
		if len(box) < 35 || string(box[:3]) != "XYZ" {
			return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, "", "apptoken_box_invalid", ErrUpstreamService)
		}
		block, err := aes.NewCipher(state.key)
		if err != nil {
			return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, "", "apptoken_cipher_failed", ErrUpstreamService)
		}
		gcm, err := cipher.NewGCMWithNonceSize(block, 16)
		if err != nil {
			return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, "", "apptoken_gcm_init_failed", ErrUpstreamService)
		}
		plain, err := gcm.Open(nil, box[3:19], box[19:], box[:3])
		if err != nil {
			return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, "", "apptoken_gcm_failed", ErrUpstreamService)
		}
		var document map[string]any
		_, err = plist.Unmarshal(plain, &document)
		clear(plain)
		if err != nil {
			return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, "", "apptoken_plist_invalid", ErrUpstreamService)
		}
		token := familyString(familyObject(familyObject(document["t"])[service])["token"])
		if token == "" {
			return newGSAProtocolError("gsa_apptokens", service, gsaPath, http.StatusOK, respHeaders, "", "apptoken_empty", ErrAppTokenMissing)
		}
		state.Tokens[service] = token
	}
	return nil
}
