// Package applenative implements the Apple native protocols independently of
// the application's existing web sessions.
package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"howett.net/plist"

	"icloud-api/internal/domain"
)

const familyConfigurationURL = "https://setup.icloud.com/configurations/init?context=settings"
const familyConfigurationCNURL = "https://setup.icloud.com.cn/configurations/init?context=settings"
const familyStorageURL = "https://setup.icloud.com/setup/family/v2/macos/storage"
const maxFamilyReplyBytes = 2 << 20
const maxFamilyRedirects = 5

var (
	ErrFamilyUnsupportedAuth    = errors.New("FAMILY_UPSTREAM_REJECTED")
	ErrRateLimited              = errors.New("APPLE_RATE_LIMITED")
	ErrUpstreamService          = errors.New("APPLE_UPSTREAM_ERROR")
	errUnreadableFamilyResponse = errors.New("APPLE_FAMILY_UNREADABLE_RESPONSE")
)

type familyRequestKind uint8

const (
	familyBag familyRequestKind = iota
	familyFresno
	familyAPI
	familyJSONMutation
	familyPlistMutation
	familyFormMutation
)

type FamilyCredentials struct {
	AppleID         string
	ADSID           string
	DSID            string
	MMEAuthToken    string
	ICloudToken     string
	FamilyToken     string
	DeviceID        string
	AnisetteHeaders map[string]string
	APSToken        []byte
}

const defaultFamilyBagCacheTTL = 10 * time.Minute

type familyBagCacheEntry struct {
	urls      map[string]any
	expiresAt time.Time
}

// FamilyBagCache caches Apple's public configurations/init URL bag per route
// ("cn" or "global") to avoid redundant network round-trips across family calls.
type FamilyBagCache struct {
	mu      sync.RWMutex
	ttl     time.Duration
	now     func() time.Time
	entries map[string]familyBagCacheEntry
}

func NewFamilyBagCache(ttl time.Duration) *FamilyBagCache {
	if ttl <= 0 {
		ttl = defaultFamilyBagCacheTTL
	}
	return &FamilyBagCache{
		ttl:     ttl,
		now:     time.Now,
		entries: make(map[string]familyBagCacheEntry, 2),
	}
}

func cloneFamilyBagValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return cloneFamilyBagMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = cloneFamilyBagValue(item)
		}
		return out
	default:
		return v
	}
}

func cloneFamilyBagMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = cloneFamilyBagValue(v)
	}
	return dst
}

func (c *FamilyBagCache) nowFn() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *FamilyBagCache) ttlDuration() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return defaultFamilyBagCacheTTL
}

func (c *FamilyBagCache) Get(routeKey string) (map[string]any, bool) {
	if c == nil || routeKey == "" {
		return nil, false
	}
	c.mu.RLock()
	entry, ok := c.entries[routeKey]
	c.mu.RUnlock()
	if !ok || len(entry.urls) == 0 || !c.nowFn().Before(entry.expiresAt) {
		return nil, false
	}
	return cloneFamilyBagMap(entry.urls), true
}

func (c *FamilyBagCache) Set(routeKey string, urls map[string]any) {
	if c == nil || routeKey == "" || len(urls) == 0 {
		return
	}
	copied := cloneFamilyBagMap(urls)
	exp := c.nowFn().Add(c.ttlDuration())
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]familyBagCacheEntry, 2)
	}
	c.entries[routeKey] = familyBagCacheEntry{urls: copied, expiresAt: exp}
	c.mu.Unlock()
}

func (c *FamilyBagCache) Invalidate(routeKey string) {
	if c == nil || routeKey == "" {
		return
	}
	c.mu.Lock()
	delete(c.entries, routeKey)
	c.mu.Unlock()
}

// FamilyClient accepts a per-account transport. Native auth owns the transport
// lifetime and routes it through that account's configured proxy.
type FamilyClient struct {
	client          *http.Client
	BeforeWrite     func(context.Context) error
	BagCache        *FamilyBagCache
	RefreshAnisette func(ctx context.Context) (map[string]string, error)
	confirmWait     time.Duration
	attemptTimeout  time.Duration
	confirmSleep    time.Duration

	rosterMu       sync.Mutex
	rosterDSID     string
	rosterURLs     map[string]any
	rosterCached   familyRoster
	rosterCachedAt time.Time
}

const (
	defaultFamilyRosterCacheTTL = 10 * time.Second
)

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// SeedAnisetteCache is retained as a compatibility no-op. One-time X-Apple-I-MD
// OTP headers must never be cached or replayed across requests; every write
// request mints fresh Anisette headers via RefreshAnisette.
func (f *FamilyClient) SeedAnisetteCache(_ map[string]string, _ time.Time) {}

// RefreshAnisetteCached always mints fresh Anisette headers via RefreshAnisette
// without caching or replaying one-time X-Apple-I-MD OTP values.
func (f *FamilyClient) RefreshAnisetteCached(ctx context.Context, force bool) (map[string]string, error) {
	if f == nil || f.RefreshAnisette == nil {
		return nil, nil
	}
	fresh, err := f.RefreshAnisette(ctx)
	if err != nil || len(fresh) == 0 {
		return fresh, err
	}
	return cloneStringMap(fresh), nil
}

func (f *FamilyClient) cacheRoster(dsid string, urls map[string]any, roster familyRoster) {
	if f == nil || dsid == "" || len(urls) == 0 {
		return
	}
	f.rosterMu.Lock()
	f.rosterDSID = dsid
	f.rosterURLs = cloneFamilyBagMap(urls)
	f.rosterCached = roster
	f.rosterCachedAt = time.Now()
	f.rosterMu.Unlock()
}

func (f *FamilyClient) recentRoster(dsid string, maxAge time.Duration) (map[string]any, familyRoster, bool) {
	if f == nil || dsid == "" {
		return nil, familyRoster{}, false
	}
	if maxAge <= 0 {
		maxAge = defaultFamilyRosterCacheTTL
	}
	f.rosterMu.Lock()
	defer f.rosterMu.Unlock()
	if f.rosterDSID != dsid || len(f.rosterURLs) == 0 || f.rosterCachedAt.IsZero() || time.Since(f.rosterCachedAt) >= maxAge {
		return nil, familyRoster{}, false
	}
	return cloneFamilyBagMap(f.rosterURLs), f.rosterCached, true
}

func (f *FamilyClient) clearRosterCache() {
	if f == nil {
		return
	}
	f.rosterMu.Lock()
	f.rosterDSID = ""
	f.rosterURLs = nil
	f.rosterCached = familyRoster{}
	f.rosterCachedAt = time.Time{}
	f.rosterMu.Unlock()
}

type FamilyUpstreamError struct {
	Operation               string
	HTTPStatus              int
	StatusCode              int
	RawStatus               string
	StatusMessage           string
	ResponseKeys            []string
	ReasonClass             string
	ContentType             string
	BodyBytes               int
	AuthRejectedBeforeWrite bool
	Underlying              error
}

func (e *FamilyUpstreamError) IsAuthRejectedBeforeWrite() bool {
	return e != nil && e.AuthRejectedBeforeWrite
}

func (e *FamilyUpstreamError) Error() string {
	if e == nil {
		return ErrUpstreamService.Error()
	}
	base := ErrUpstreamService.Error()
	if e.Underlying != nil {
		base = e.Underlying.Error()
	}
	var parts []string
	if e.Operation != "" {
		parts = append(parts, "op="+e.Operation)
	}
	if e.HTTPStatus != 0 {
		parts = append(parts, "http="+strconv.Itoa(e.HTTPStatus))
	}
	if e.StatusCode != 0 {
		parts = append(parts, "status="+strconv.Itoa(e.StatusCode))
	}
	if e.StatusMessage != "" {
		parts = append(parts, "msg="+e.StatusMessage)
	}
	if len(parts) == 0 {
		return base
	}
	return base + " (" + strings.Join(parts, ", ") + ")"
}

func (e *FamilyUpstreamError) Unwrap() error { return e.Underlying }

// Keep the original error available to errors.Is/As without rendering request
// URLs or transport diagnostics in FamilyUpstreamError.Error.
type familyTransportError struct {
	category error
	cause    error
}

func (e familyTransportError) Error() string   { return e.category.Error() }
func (e familyTransportError) Unwrap() []error { return []error{e.category, e.cause} }

func familyRequestFailure(operation string, status int, mutation bool, cause error) error {
	category := ErrUpstreamService
	if mutation {
		category = ErrFamilyWriteUnconfirmed
	}
	if cause != nil {
		category = familyTransportError{category: category, cause: cause}
	}
	return &FamilyUpstreamError{Operation: operation, HTTPStatus: status, Underlying: category}
}

func familyBusinessFailure(operation string, doc map[string]any) error {
	code, _, msg := familyStatusMessageFromObject(doc)
	return &FamilyUpstreamError{
		Operation: operation, HTTPStatus: http.StatusOK, StatusCode: code,
		StatusMessage: msg, Underlying: ErrFamilyUnsupportedAuth,
	}
}

func (f *FamilyClient) Close() { closeIdleIfUnpooled(f.client, nil) }

func NewFamilyClient(transport http.RoundTripper, timeout time.Duration) *FamilyClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	transport = ForceHTTP1Transport(transport, false)
	return &FamilyClient{client: &http.Client{Transport: transport, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func familyAppleURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Port() != "" {
		return nil, errors.New("invalid Apple family endpoint")
	}
	host := strings.ToLower(u.Hostname())
	if host != "apple.com" && !strings.HasSuffix(host, ".apple.com") && host != "icloud.com" && !strings.HasSuffix(host, ".icloud.com") && host != "icloud.com.cn" && !strings.HasSuffix(host, ".icloud.com.cn") && host != "apple.com.cn" && !strings.HasSuffix(host, ".apple.com.cn") {
		return nil, errors.New("invalid Apple family endpoint")
	}
	return u, nil
}

func familyDecodeObject(body []byte) (map[string]any, error) {
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&object) == nil && object != nil && decoder.Decode(new(any)) == io.EOF {
		return object, nil
	}
	object = nil
	if _, err := plist.Unmarshal(body, &object); err != nil || object == nil {
		return nil, errUnreadableFamilyResponse
	}
	return object, nil
}

func isAllowedFamilyAnisetteHeader(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "x-apple-i-md", "x-apple-i-md-m", "x-apple-i-md-rinfo", "x-apple-i-md-lu", "x-apple-i-md-data",
		"x-apple-md", "x-apple-md-m", "x-apple-md-rinfo", "x-apple-md-lu",
		"x-apple-i-client-time", "x-apple-i-timezone", "x-apple-i-timezone-offset",
		"x-apple-i-locale", "x-apple-locale", "x-apple-i-country", "x-apple-requested-partition",
		"x-apple-i-srl-no", "x-apple-store-front",
		"x-mme-device-id", "x-mme-client-info", "x-mme-country", "x-mme-language", "x-mme-timezone",
		"x-mme-nac-version":
		return true
	default:
		return false
	}
}

func mergeFreshFamilyAnisetteHeaders(base, fresh map[string]string) map[string]string {
	merged := make(map[string]string, len(base)+len(fresh)+4)
	for k, v := range base {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "x-apple-i-md", "x-apple-md", "x-apple-i-md-m", "x-apple-md-m",
			"x-apple-i-md-rinfo", "x-apple-md-rinfo", "x-apple-i-client-time":
			continue
		}
		if isAllowedFamilyAnisetteHeader(k) || strings.EqualFold(k, "User-Agent") {
			merged[k] = v
		}
	}
	setMerged := func(name, value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		for existing := range merged {
			if strings.EqualFold(existing, name) {
				delete(merged, existing)
			}
		}
		merged[name] = value
	}
	for k, v := range fresh {
		if isAllowedFamilyAnisetteHeader(k) || strings.EqualFold(k, "Accept-Language") || strings.EqualFold(k, "User-Agent") {
			setMerged(k, v)
		}
	}
	// 将新鲜的 X-Apple-I-MD* 同步镜像写入 X-Apple-MD* 兼容头，不再剔除 X-Apple-MD*，
	// 避免部分家庭端点仅认短名或长名头导致 HTTP 401。
	for _, pair := range [][2]string{
		{"X-Apple-I-MD", "X-Apple-MD"},
		{"X-Apple-I-MD-M", "X-Apple-MD-M"},
		{"X-Apple-I-MD-RINFO", "X-Apple-MD-RINFO"},
		{"X-Apple-I-MD-LU", "X-Apple-MD-LU"},
	} {
		if v := strings.TrimSpace(lookupFamilyHeader(fresh, pair[0])); v != "" {
			setMerged(pair[0], v)
			setMerged(pair[1], v)
		} else if v := strings.TrimSpace(lookupFamilyHeader(fresh, pair[1])); v != "" {
			setMerged(pair[0], v)
			setMerged(pair[1], v)
		} else if v := strings.TrimSpace(lookupFamilyHeader(merged, pair[0])); v != "" {
			setMerged(pair[1], v)
		} else if v := strings.TrimSpace(lookupFamilyHeader(merged, pair[1])); v != "" {
			setMerged(pair[0], v)
		}
	}
	return merged
}

func (f *FamilyClient) applyHeaders(req *http.Request, credentials FamilyCredentials, persona domain.DevicePersona, kind familyRequestKind, contentType string) {
	for key, value := range credentials.AnisetteHeaders {
		if isAllowedFamilyAnisetteHeader(key) {
			req.Header.Set(key, value)
		}
	}
	route := persona.Route
	reqHost := ""
	if req.URL != nil {
		reqHost = strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
	}
	isCNHost := reqHost == "icloud.com.cn" || strings.HasSuffix(reqHost, ".icloud.com.cn") ||
		reqHost == "apple.com.cn" || strings.HasSuffix(reqHost, ".apple.com.cn")
	if isCNHost {
		req.Header.Set("X-Apple-Requested-Partition", "1")
		if req.Header.Get("X-Apple-I-Country") == "" && route.Region != "" {
			req.Header.Set("X-Apple-I-Country", route.Region)
		}
	} else if reqHost != "" {
		// 发往全球域（如 setup.icloud.com）时不得携带 CN 分区 "1"，确保与目标 host 严格一致。
		if strings.TrimSpace(req.Header.Get("X-Apple-Requested-Partition")) == "1" {
			req.Header.Del("X-Apple-Requested-Partition")
		}
	} else if route.Partition == "1" {
		if req.Header.Get("X-Apple-Requested-Partition") == "" {
			req.Header.Set("X-Apple-Requested-Partition", "1")
		}
		if req.Header.Get("X-Apple-I-Country") == "" && route.Region != "" {
			req.Header.Set("X-Apple-I-Country", route.Region)
		}
	}
	clientInfo := normalizeGSAClientInfo(lookupFamilyHeader(credentials.AnisetteHeaders, "X-Mme-Client-Info"))
	profile := persona.HardwareProfile
	networkUA := strings.TrimSpace(strings.TrimPrefix(profile.SetupUserAgent, "Setup/1.0"))
	if networkUA == "" {
		networkUA = strings.TrimSpace(strings.TrimPrefix(defaultDeviceHardwareProfile().SetupUserAgent, "Setup/1.0"))
	}
	if kind == familyBag {
		req.Header.Set("User-Agent", "Setup/1.0 "+networkUA)
		if clientInfo != "" {
			req.Header.Set("X-MMe-Client-Info", clientInfo)
		} else {
			req.Header.Set("X-MMe-Client-Info", fmt.Sprintf("<%s> <Mac OS X;%s;%s> <com.apple.akd/1.0>", profile.ModelIdentifier, profile.OSVersion, profile.OSBuild))
		}
	} else {
		req.Header.Set("User-Agent", "com.apple.Preferences/1.0 "+networkUA)
		req.Header.Set("X-MMe-Client-Info", fmt.Sprintf("<%s> <Mac OS X;%s;%s> <com.apple.AppleAccount/1.0 (com.apple.systempreferences.AppleIDSettings/1)>", profile.ModelIdentifier, profile.OSVersion, profile.OSBuild))
	}
	req.Header.Set("X-MMe-Country", route.Region)
	req.Header.Set("X-MMe-Language", primaryLanguage(route.Language))
	req.Header.Set("X-Apple-Locale", route.Locale)
	if nacVersion := strings.TrimSpace(lookupFamilyHeader(credentials.AnisetteHeaders, "X-MMe-Nac-Version")); isValidFamilyNACVersion(nacVersion) {
		req.Header.Set("X-MMe-Nac-Version", nacVersion)
	} else {
		req.Header.Del("X-MMe-Nac-Version")
	}
	if kind == familyJSONMutation {
		req.Header.Set("Accept", "application/json; charset=UTF-8")
	} else {
		req.Header.Set("Accept", "application/json, text/plist, application/x-plist")
	}
	req.Header.Set("Accept-Language", acceptLanguageHeader(route.Language, ""))
	if credentials.MMEAuthToken != "" {
		req.Header.Set("Authorization", "Basic "+basicFamilyToken(credentials.DSID, credentials.MMEAuthToken))
		if strings.TrimSpace(credentials.ICloudToken) != "" {
			req.Header.Set("X-Apple-GS-Token", basicFamilyToken(credentials.DSID, credentials.ICloudToken))
		} else {
			req.Header.Del("X-Apple-GS-Token")
		}
		if strings.TrimSpace(credentials.FamilyToken) != "" {
			req.Header.Set("X-Apple-Family-GS-Token", basicFamilyToken(credentials.DSID, credentials.FamilyToken))
		} else {
			req.Header.Del("X-Apple-Family-GS-Token")
		}
		req.Header.Set("X-Apple-ADSID", credentials.ADSID)
		req.Header.Set("X-MMe-LoggedIn-AppleID", credentials.AppleID)
		devID := strings.TrimSpace(lookupFamilyHeader(credentials.AnisetteHeaders, "X-Mme-Device-Id"))
		if devID == "" {
			devID = strings.TrimSpace(credentials.DeviceID)
		}
		if devID != "" {
			req.Header.Set("X-MMe-Device-Id", devID)
		}
		req.Header.Set("X-MMe-FMFAllowed", "false")
	} else if devID := strings.TrimSpace(req.Header.Get("X-MMe-Device-Id")); devID != "" {
		req.Header.Set("X-MMe-Device-Id", devID)
	}
	if kind == familyFresno && len(credentials.APSToken) == 32 {
		req.Header.Set("X-APNS-Push-Token", strings.ToUpper(hex.EncodeToString(credentials.APSToken)))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
}

func isValidFamilyNACVersion(v string) bool {
	if v == "" || len(v) > 8 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func isFamilyRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func isAppleFamilyOrSetupEndpoint(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "setup.icloud.com" || host == "setup.icloud.com.cn" ||
		strings.HasSuffix(host, "-setup.icloud.com") || strings.HasSuffix(host, "-setup.icloud.com.cn") ||
		strings.Contains(host, "family") {
		return true
	}
	path := strings.ToLower(u.Path)
	return strings.HasPrefix(path, "/setup/") || strings.HasPrefix(path, "/family") || strings.HasPrefix(path, "/configurations/")
}

func resolveSafeAppleRedirect(current *url.URL, location string, domains ...string) (*url.URL, bool) {
	location = strings.TrimSpace(location)
	if current == nil || location == "" || len(location) > 8192 {
		return nil, false
	}
	raw, err := url.Parse(location)
	if err != nil || raw.User != nil || raw.Opaque != "" {
		return nil, false
	}
	if raw.Scheme != "" && !strings.EqualFold(raw.Scheme, "https") {
		return nil, false
	}
	// Reject protocol-relative redirects ("//host/path") unless they validate strictly.
	resolved := current.ResolveReference(raw)
	resolved.Fragment, resolved.RawFragment = "", ""
	checked, ok := allowedAppleURL(resolved.String(), domains...)
	if !ok || checked.Opaque != "" {
		return nil, false
	}
	return checked, true
}

func familyOperationName(u *url.URL, kind familyRequestKind) string {
	if kind == familyBag {
		return "family_bag"
	}
	fallback := "family_request"
	if kind == familyJSONMutation || kind == familyPlistMutation || kind == familyFormMutation {
		fallback = "family_mutation"
	}
	if u == nil || u.Path == "" {
		return fallback
	}
	lower := strings.ToLower(u.Path)
	switch {
	case strings.Contains(lower, "addfamilymember"):
		return "addFamilyMember"
	case strings.Contains(lower, "createfamily"):
		return "createFamily"
	case strings.Contains(lower, "removefromfamily"), strings.Contains(lower, "removefamilymember"):
		return "removeFamilyMember"
	case strings.Contains(lower, "leavefamily"):
		return "leaveFamily"
	case strings.Contains(lower, "buildinvite"):
		return "buildInvite"
	case strings.Contains(lower, "registerinvite"):
		return "registerInvite"
	case strings.Contains(lower, "acceptfamilyinvitation"), strings.Contains(lower, "acceptinvite"):
		return "acceptInvite"
	case strings.Contains(lower, "updatestorage"), strings.Contains(lower, "updatesharedservices"):
		return "updateSharedServices"
	case strings.Contains(lower, "checkicloudmember"), strings.Contains(lower, "checkfamilymember"):
		return "checkICloudMember"
	case strings.Contains(lower, "getfamilydetails"), strings.HasSuffix(lower, "/details"):
		return "getFamilyDetails"
	case strings.Contains(lower, "eligibility"):
		return "checkFamilyEligibility"
	case strings.Contains(lower, "storage"):
		return "getFamilyStorage"
	case strings.Contains(lower, "sharedservices"), strings.HasSuffix(lower, "/services"):
		return "getSharedServices"
	default:
		return fallback
	}
}

// SanitizeFamilyStatusMessage normalizes whitespace and redacts emails, URLs,
// secret/token key-value pairs, and opaque token-like identifiers while keeping
// normal Apple diagnostic prose intact (capped at 160 runes).
func SanitizeFamilyStatusMessage(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var cleaned strings.Builder
	cleaned.Grow(min(len(raw), 200))
	prevSpace := false
	for _, r := range raw {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace && cleaned.Len() > 0 {
				cleaned.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		cleaned.WriteRune(r)
		prevSpace = false
	}
	text := strings.TrimSpace(redactSensitiveStatusTokens(redactEmailTokens(cleaned.String())))
	if utf8.RuneCountInString(text) <= 160 {
		return text
	}
	var truncated strings.Builder
	count := 0
	for _, r := range text {
		if count >= 160 {
			break
		}
		truncated.WriteRune(r)
		count++
	}
	return strings.TrimSpace(truncated.String())
}

func sanitizeFamilyStatusMessage(raw string) string {
	return SanitizeFamilyStatusMessage(raw)
}

func redactSensitiveStatusTokens(text string) string {
	if text == "" {
		return ""
	}
	words := strings.Split(text, " ")
	for i, w := range words {
		if w == "" || strings.Contains(w, "***@") {
			continue
		}
		lower := strings.ToLower(w)
		if strings.Contains(lower, "http://") || strings.Contains(lower, "https://") {
			words[i] = "[REDACTED]"
			continue
		}
		core := strings.Trim(w, ".,;:!?()[]\"'<>")
		if core == "" {
			continue
		}
		if isSensitiveKeyValueToken(core) || looksLikeOpaqueSecretToken(core) {
			words[i] = "[REDACTED]"
		}
	}
	return strings.Join(words, " ")
}

func isSensitiveKeyValueToken(token string) bool {
	sep := strings.IndexAny(token, "=:")
	if sep <= 0 || sep >= len(token)-1 {
		return false
	}
	key := strings.ToLower(token[:sep])
	for _, kw := range []string{"token", "secret", "password", "passwd", "cookie", "session", "auth", "apikey", "api_key", "pet", "bearer", "dsid", "adsid"} {
		if strings.Contains(key, kw) {
			return true
		}
	}
	return false
}

func looksLikeOpaqueSecretToken(token string) bool {
	for i := 0; i < len(token); i++ {
		if token[i] >= utf8.RuneSelf {
			return false
		}
	}
	if len(token) >= 24 {
		return true
	}
	hasUpper, hasLower, hasDigit, hasSep := false, false, false, false
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '-' || c == '_' || c == '/' || c == '+' || c == '=':
			hasSep = true
		}
	}
	if len(token) >= 16 && (hasDigit || hasSep) {
		return true
	}
	if len(token) >= 12 && hasDigit && ((hasUpper && hasLower) || hasSep) {
		return true
	}
	return false
}

func redactEmailTokens(text string) string {
	if !strings.Contains(text, "@") {
		return text
	}
	words := strings.Split(text, " ")
	for i, w := range words {
		at := strings.IndexByte(w, '@')
		if at <= 0 || at >= len(w)-1 {
			continue
		}
		prefix := ""
		suffix := ""
		core := w
		for len(core) > 0 && strings.ContainsRune("<>\"'()[]{},;:", rune(core[0])) {
			prefix += core[:1]
			core = core[1:]
		}
		for len(core) > 0 && strings.ContainsRune("<>\"'()[]{},;:.", rune(core[len(core)-1])) {
			suffix = core[len(core)-1:] + suffix
			core = core[:len(core)-1]
		}
		local, host, ok := strings.Cut(core, "@")
		if ok && local != "" && strings.Contains(host, ".") && !strings.Contains(host, "@") {
			words[i] = prefix + "***@" + host + suffix
		}
	}
	return strings.Join(words, " ")
}

func familyNumericStatus(v any) (int, bool) {
	switch typed := v.(type) {
	case nil:
		return 0, false
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case uint64:
		if typed <= 1<<31-1 {
			return int(typed), true
		}
	case float64:
		if typed >= -1<<31 && typed <= 1<<31-1 && typed == float64(int(typed)) {
			return int(typed), true
		}
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return int(n), true
		}
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		if n, err := strconv.Atoi(trimmed); err == nil {
			return n, true
		}
	}
	return 0, false
}

func familyStatusMessageFromObject(values map[string]any) (int, bool, string) {
	return familyStatusMessageFromObjectDepth(values, 0)
}

func familyStatusMessageFromObjectDepth(values map[string]any, depth int) (int, bool, string) {
	if len(values) == 0 || depth > 3 {
		return 0, false, ""
	}
	var code int
	var hasCode bool
	for _, codeKey := range []string{"status", "statusCode", "errorCode", "error-code", "code", "serviceErrorCode"} {
		if c, ok := familyNumericStatus(values[codeKey]); ok {
			code, hasCode = c, true
			break
		}
	}
	var rawMsg string
	for _, key := range []string{
		"status-message", "statusMessage", "errorMessage", "error-message",
		"userString", "userMessage", "localizedDescription", "errorDescription",
		"message", "reason", "detail", "details", "error",
	} {
		if text := strings.TrimSpace(familyString(values[key])); text != "" {
			rawMsg = text
			break
		}
	}
	titleText := strings.TrimSpace(familyString(values["title"]))
	descText := strings.TrimSpace(familyString(values["description"]))
	if rawMsg == "" {
		switch {
		case titleText != "" && descText != "" && !strings.EqualFold(titleText, descText):
			rawMsg = titleText + ": " + descText
		case descText != "":
			rawMsg = descText
		case titleText != "":
			rawMsg = titleText
		}
	} else if titleText != "" && !strings.Contains(strings.ToLower(rawMsg), strings.ToLower(titleText)) {
		rawMsg = titleText + ": " + rawMsg
	}

	if nestedErr := familyObject(values["error"]); len(nestedErr) > 0 && (!hasCode || rawMsg == "") {
		nCode, nHas, nMsg := familyStatusMessageFromObjectDepth(nestedErr, depth+1)
		if !hasCode && nHas {
			code, hasCode = nCode, true
		}
		if rawMsg == "" && nMsg != "" {
			rawMsg = nMsg
		}
	}
	for _, listKey := range []string{"errors", "service-errors", "serviceErrors"} {
		if hasCode && rawMsg != "" {
			break
		}
		items, _ := values[listKey].([]any)
		for _, item := range items {
			if elemObj := familyObject(item); len(elemObj) > 0 {
				eCode, eHas, eMsg := familyStatusMessageFromObjectDepth(elemObj, depth+1)
				if !hasCode && eHas {
					code, hasCode = eCode, true
				}
				if rawMsg == "" && eMsg != "" {
					rawMsg = eMsg
				}
			} else if text := strings.TrimSpace(familyString(item)); text != "" && rawMsg == "" {
				rawMsg = text
			}
			if hasCode && rawMsg != "" {
				break
			}
		}
	}
	return code, hasCode, sanitizeFamilyStatusMessage(rawMsg)
}

func isSafeFamilyResponseKey(key string) bool {
	if key == "" || len(key) > 48 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func extractFamilyResponseKeys(obj map[string]any) []string {
	if len(obj) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(obj))
	addKey := func(k string) {
		if isSafeFamilyResponseKey(k) {
			seen[k] = struct{}{}
		}
	}
	for k, v := range obj {
		if !isSafeFamilyResponseKey(k) {
			continue
		}
		addKey(k)
		switch child := v.(type) {
		case map[string]any:
			for ck := range child {
				if isSafeFamilyResponseKey(ck) {
					addKey(k + "." + ck)
				}
			}
		case []any:
			if len(child) > 0 {
				if first, ok := child[0].(map[string]any); ok {
					for ck := range first {
						if isSafeFamilyResponseKey(ck) {
							addKey(k + "." + ck)
						}
					}
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 20 {
		keys = keys[:20]
	}
	return keys
}

func sanitizeFamilyContentType(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	mediaType, _, err := mime.ParseMediaType(trimmed)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(trimmed, ";")[0])
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if mediaType == "" || len(mediaType) > 64 {
		return ""
	}
	parts := strings.Split(mediaType, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	for _, p := range parts {
		for i := 0; i < len(p); i++ {
			c := p[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '+' || c == '-') {
				return ""
			}
		}
	}
	return mediaType
}

// ClassifyFamilyUpstreamReason maps Apple family upstream status codes/messages
// into a fixed allowlisted diagnostic category without leaking free-form text.
func ClassifyFamilyUpstreamReason(statusCode int, statusMessage string, bodyBytes int) string {
	lower := strings.ToLower(strings.TrimSpace(statusMessage))
	if bodyBytes == 0 && lower == "" && statusCode == 0 {
		return "empty_body"
	}
	switch {
	case strings.Contains(lower, "country") || strings.Contains(lower, "region") ||
		strings.Contains(lower, "storefront") || strings.Contains(lower, "different store") ||
		strings.Contains(lower, "same store") || strings.Contains(lower, "partition"):
		return "region_mismatch"
	case strings.Contains(lower, "family is full") || strings.Contains(lower, "maximum number of") ||
		strings.Contains(lower, "maximum family") || strings.Contains(lower, "member limit") ||
		strings.Contains(lower, "6 members") || strings.Contains(lower, "six members"):
		return "family_full"
	case strings.Contains(lower, "twice") || strings.Contains(lower, "365") ||
		strings.Contains(lower, "180") || strings.Contains(lower, "switch famil") ||
		strings.Contains(lower, "once per year") || strings.Contains(lower, "per year"):
		return "member_switch_limit"
	case strings.Contains(lower, "already in a family") || strings.Contains(lower, "already in your family") ||
		strings.Contains(lower, "already a member") || strings.Contains(lower, "already part of") ||
		strings.Contains(lower, "another family") || strings.Contains(lower, "other family"):
		return "already_in_family"
	case strings.Contains(lower, "payment") || strings.Contains(lower, "pvk") ||
		strings.Contains(lower, "billing") || strings.Contains(lower, "security code") ||
		strings.Contains(lower, "cvv") || strings.Contains(lower, "credit card"):
		return "payment_required"
	case strings.Contains(lower, "terms") || strings.Contains(lower, "privacy") || strings.Contains(lower, "agreement"):
		return "terms_required"
	case strings.Contains(lower, "child") || strings.Contains(lower, "underage") || strings.Contains(lower, "minor"):
		return "child_account_restricted"
	case strings.Contains(lower, "two-factor") || strings.Contains(lower, "two factor") ||
		strings.Contains(lower, "2fa") || strings.Contains(lower, "hsa2") || strings.Contains(lower, "trusted device"):
		return "two_factor_required"
	case strings.Contains(lower, "password") || strings.Contains(lower, "pet") ||
		strings.Contains(lower, "credential") || strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "expired token") || strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "bad login") || statusCode == -20101 || statusCode == -22406:
		return "invalid_credentials_or_pet"
	case strings.Contains(lower, "verif") || strings.Contains(lower, "repair") ||
		strings.Contains(lower, "locked") || strings.Contains(lower, "security"):
		return "verification_required"
	case strings.Contains(lower, "not eligible") || strings.Contains(lower, "ineligible") ||
		strings.Contains(lower, "not a valid icloud") || strings.Contains(lower, "invalid icloud") ||
		strings.Contains(lower, "cannot join") || strings.Contains(lower, "can't join") ||
		strings.Contains(lower, "only join"):
		return "account_ineligible"
	case strings.Contains(lower, "cannot complete action") || strings.Contains(lower, "cannot be completed") ||
		strings.Contains(lower, "无法完成"):
		return "action_cannot_be_completed"
	default:
		return "unknown"
	}
}

// SanitizeFamilyRawStatus validates and normalizes a short, non-sensitive
// upstream status code or localized status title for operator logs/audits.
func SanitizeFamilyRawStatus(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	candidate := strings.Join(fields, " ")
	if utf8.RuneCountInString(candidate) > 32 || len(candidate) > 64 {
		return ""
	}
	for _, r := range candidate {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '_' || r == '.' || r == ':' || r == '-') {
			return ""
		}
	}
	for _, word := range fields {
		if isSensitiveKeyValueToken(word) || looksLikeOpaqueSecretToken(word) {
			return ""
		}
	}
	if len(fields) == 1 && looksLikeOpaqueSecretToken(candidate) {
		return ""
	}
	return candidate
}

func extractFamilyRawStatus(obj map[string]any) string {
	if len(obj) == 0 {
		return ""
	}
	var candidate string
	for _, key := range []string{"status", "errorCode", "code"} {
		raw, exists := obj[key]
		if !exists || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case string:
			candidate = strings.TrimSpace(v)
		case json.Number:
			candidate = strings.TrimSpace(v.String())
		case int:
			candidate = strconv.Itoa(v)
		case int64:
			candidate = strconv.FormatInt(v, 10)
		case uint64:
			candidate = strconv.FormatUint(v, 10)
		case float64:
			candidate = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			candidate = strconv.FormatBool(v)
		}
		if candidate != "" {
			break
		}
	}
	return SanitizeFamilyRawStatus(candidate)
}

func isExplicitFamilyBusinessRejectionReason(reason string) bool {
	switch reason {
	case "region_mismatch",
		"family_full",
		"member_switch_limit",
		"already_in_family",
		"payment_required",
		"terms_required",
		"child_account_restricted",
		"two_factor_required",
		"verification_required",
		"account_ineligible",
		"action_cannot_be_completed":
		return true
	default:
		return false
	}
}

func isFamilyBagNotFoundError(err error) bool {
	if errors.Is(err, ErrFamilyWriteUnconfirmed) {
		return false
	}
	var up *FamilyUpstreamError
	return errors.As(err, &up) && up != nil && up.HTTPStatus == http.StatusNotFound
}

func extractFamilyErrorDiagnostics(rawContentType string, data []byte) (statusCode int, rawStatus, statusMessage string, keys []string, reasonClass, contentType string, bodyBytes int) {
	bodyBytes = len(data)
	contentType = sanitizeFamilyContentType(rawContentType)
	if len(bytes.TrimSpace(data)) > 0 {
		if obj, err := familyDecodeObject(data); err == nil {
			keys = extractFamilyResponseKeys(obj)
			rawStatus = extractFamilyRawStatus(obj)
			statusCode, _, statusMessage = familyStatusMessageFromObject(obj)
		}
	}
	reasonClass = ClassifyFamilyUpstreamReason(statusCode, statusMessage, bodyBytes)
	return statusCode, rawStatus, statusMessage, keys, reasonClass, contentType, bodyBytes
}

func (f *FamilyClient) request(ctx context.Context, method, endpoint string, payload []byte, credentials FamilyCredentials, kind familyRequestKind) (map[string]any, error) {
	u, err := familyAppleURL(endpoint)
	if err != nil {
		return nil, err
	}
	mutation := kind == familyJSONMutation || kind == familyPlistMutation || kind == familyFormMutation
	baseCreds := credentials
	baseCreds.AnisetteHeaders = cloneStringMap(credentials.AnisetteHeaders)
	// 显式分区头优先；CHN/CN 注册国账号可托管在全球分区，国家码只在没有分区头时回退。
	if preferChinaSetup("", baseCreds.AnisetteHeaders) && kind != familyBag {
		rewriteChinaFamilyHost(u)
	}
	contentType := ""
	switch kind {
	case familyFresno, familyPlistMutation:
		contentType = "application/x-plist"
	case familyJSONMutation:
		contentType = "application/json"
	case familyFormMutation:
		contentType = "application/x-www-form-urlencoded"
	}

	opName := familyOperationName(u, kind)
	currentMethod := method
	currentURL := u
	currentPayload := payload
	visited := make(map[string]bool, maxFamilyRedirects+1)

	mintAttemptCreds := func() (FamilyCredentials, domain.DevicePersona, error) {
		attemptCreds := baseCreds
		if kind != familyBag && f.RefreshAnisette != nil {
			fresh, refreshErr := f.RefreshAnisetteCached(ctx, true)
			if refreshErr != nil || len(fresh) == 0 {
				if refreshErr == nil {
					refreshErr = ErrAnisetteFailed
				}
				return FamilyCredentials{}, domain.DevicePersona{}, fmt.Errorf("%w: %v", ErrAnisetteFailed, refreshErr)
			}
			attemptCreds.AnisetteHeaders = mergeFreshFamilyAnisetteHeaders(baseCreds.AnisetteHeaders, fresh)
		} else {
			attemptCreds.AnisetteHeaders = cloneStringMap(baseCreds.AnisetteHeaders)
		}
		return attemptCreds, devicePersonaFromHeaders(attemptCreds.AnisetteHeaders), nil
	}

	var resp *http.Response
	redirectedAfterMutation := false
	for hop := 0; ; hop++ {
		visited[currentMethod+" "+currentURL.String()] = true
		var anisetteErr error
		buildReq := func() (*http.Request, error) {
			attemptCreds, attemptPersona, mintErr := mintAttemptCreds()
			if mintErr != nil {
				anisetteErr = mintErr
				return nil, mintErr
			}
			req, reqErr := http.NewRequestWithContext(ctx, currentMethod, currentURL.String(), bytes.NewReader(currentPayload))
			if reqErr != nil {
				return nil, reqErr
			}
			f.applyHeaders(req, attemptCreds, attemptPersona, kind, contentType)
			if mutation && currentMethod != http.MethodGet {
				// A write may have reached Apple even when the connection fails.
				req.GetBody = nil
			}
			return req, nil
		}
		var (
			doResp *http.Response
			doErr  error
		)
		if kind == familyBag {
			// loadURLBag already manages its own CN->global candidate host fallback.
			req, reqErr := buildReq()
			if reqErr != nil {
				if anisetteErr != nil {
					return nil, anisetteErr
				}
				return nil, ErrUpstreamService
			}
			doResp, doErr = f.client.Do(req)
		} else {
			doResp, doErr = doNativeWithTransientRetry(ctx, f.client, !mutation, buildReq)
		}
		if doErr != nil {
			if anisetteErr != nil {
				return nil, anisetteErr
			}
			if errors.Is(doErr, errNativeRequestBuild) {
				return nil, ErrUpstreamService
			}
			return nil, familyRequestFailure(opName, 0, mutation, doErr)
		}
		if !isFamilyRedirectStatus(doResp.StatusCode) {
			resp = doResp
			break
		}
		loc := doResp.Header.Get("Location")
		_, _ = io.Copy(io.Discard, io.LimitReader(doResp.Body, 4096))
		doResp.Body.Close()

		if hop >= maxFamilyRedirects {
			return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: doResp.StatusCode, StatusMessage: "redirect limit exceeded", Underlying: ErrUpstreamService}
		}
		nextURL, ok := resolveSafeAppleRedirect(currentURL, loc, "icloud.com", "icloud.com.cn", "apple.com", "apple.com.cn")
		if !ok {
			return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: doResp.StatusCode, StatusMessage: "untrusted redirect target", Underlying: ErrUpstreamService}
		}
		if doResp.StatusCode == http.StatusSeeOther {
			currentMethod = http.MethodGet
			currentPayload = nil
			contentType = ""
			if mutation {
				redirectedAfterMutation = true
			}
		} else if mutation && (doResp.StatusCode == http.StatusMovedPermanently || doResp.StatusCode == http.StatusFound) {
			// 写请求收到 301/302 时严禁携带原请求体继续重发 POST，避免向重定向目标重复写入；
			// 直接返回 ErrFamilyWriteUnconfirmed 交由上层按目标态回读核实。
			return nil, &FamilyUpstreamError{
				Operation:               opName,
				HTTPStatus:              doResp.StatusCode,
				StatusMessage:           "mutation redirected (" + http.StatusText(doResp.StatusCode) + ")",
				AuthRejectedBeforeWrite: false,
				Underlying:              ErrFamilyWriteUnconfirmed,
			}
		} else {
			preserve := doResp.StatusCode == http.StatusTemporaryRedirect ||
				doResp.StatusCode == http.StatusPermanentRedirect ||
				nextURL.Path == currentURL.Path ||
				isAppleFamilyOrSetupEndpoint(nextURL)
			if !preserve && currentMethod == http.MethodPost {
				currentMethod = http.MethodGet
				currentPayload = nil
				contentType = ""
			}
			if mutation && currentMethod != http.MethodPost {
				redirectedAfterMutation = true
			}
		}
		if visited[currentMethod+" "+nextURL.String()] {
			return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: doResp.StatusCode, StatusMessage: "redirect loop detected", Underlying: ErrUpstreamService}
		}
		currentURL = nextURL
	}
	defer resp.Body.Close()
	if nativeRetryResponse(resp.StatusCode, resp.Header) {
		kind := ErrRateLimited
		if mutation && (resp.StatusCode == http.StatusServiceUnavailable || redirectedAfterMutation) {
			kind = ErrFamilyWriteUnconfirmed
		}
		return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: resp.StatusCode, Underlying: retryError(kind, resp.Header)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	defer clear(data)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusMisdirectedRequest {
		sc, rawStatus, msg, keys, reason, ct, bodyBytes := extractFamilyErrorDiagnostics(resp.Header.Get("Content-Type"), data)
		if kind == familyBag || baseCreds.MMEAuthToken == "" {
			return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: resp.StatusCode, StatusCode: sc, RawStatus: rawStatus, StatusMessage: msg, ResponseKeys: keys, ReasonClass: reason, ContentType: ct, BodyBytes: bodyBytes, Underlying: ErrUpstreamService}
		}
		if redirectedAfterMutation {
			return nil, &FamilyUpstreamError{
				Operation:               opName,
				HTTPStatus:              resp.StatusCode,
				StatusCode:              sc,
				RawStatus:               rawStatus,
				StatusMessage:           msg,
				ResponseKeys:            keys,
				ReasonClass:             reason,
				ContentType:             ct,
				BodyBytes:               bodyBytes,
				AuthRejectedBeforeWrite: false,
				Underlying:              ErrFamilyWriteUnconfirmed,
			}
		}
		return nil, &FamilyUpstreamError{
			Operation:               opName,
			HTTPStatus:              resp.StatusCode,
			StatusCode:              sc,
			RawStatus:               rawStatus,
			StatusMessage:           msg,
			ResponseKeys:            keys,
			ReasonClass:             reason,
			ContentType:             ct,
			BodyBytes:               bodyBytes,
			AuthRejectedBeforeWrite: mutation,
			Underlying:              ErrNativeSessionExpired,
		}
	}
	if resp.StatusCode == http.StatusForbidden {
		sc, rawStatus, msg, keys, reason, ct, bodyBytes := extractFamilyErrorDiagnostics(resp.Header.Get("Content-Type"), data)
		if kind == familyBag || baseCreds.MMEAuthToken == "" {
			return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: resp.StatusCode, StatusCode: sc, RawStatus: rawStatus, StatusMessage: msg, ResponseKeys: keys, ReasonClass: reason, ContentType: ct, BodyBytes: bodyBytes, Underlying: ErrUpstreamService}
		}
		underlying := ErrNativeSessionExpired
		if redirectedAfterMutation {
			underlying = ErrFamilyWriteUnconfirmed
		} else if isExplicitFamilyBusinessRejectionReason(reason) {
			underlying = ErrFamilyUnsupportedAuth
		}
		return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: resp.StatusCode, StatusCode: sc, RawStatus: rawStatus, StatusMessage: msg, ResponseKeys: keys, ReasonClass: reason, ContentType: ct, BodyBytes: bodyBytes, Underlying: underlying}
	}
	if resp.StatusCode != http.StatusOK {
		sc, rawStatus, msg, keys, reason, ct, bodyBytes := extractFamilyErrorDiagnostics(resp.Header.Get("Content-Type"), data)
		if redirectedAfterMutation || (mutation && resp.StatusCode >= 500) {
			return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: resp.StatusCode, StatusCode: sc, RawStatus: rawStatus, StatusMessage: msg, ResponseKeys: keys, ReasonClass: reason, ContentType: ct, BodyBytes: bodyBytes, Underlying: ErrFamilyWriteUnconfirmed}
		}
		return nil, &FamilyUpstreamError{Operation: opName, HTTPStatus: resp.StatusCode, StatusCode: sc, RawStatus: rawStatus, StatusMessage: msg, ResponseKeys: keys, ReasonClass: reason, ContentType: ct, BodyBytes: bodyBytes, Underlying: ErrUpstreamService}
	}
	if err != nil || len(data) > maxFamilyReplyBytes {
		return nil, familyRequestFailure(opName, resp.StatusCode, mutation, err)
	}
	object, err := familyDecodeObject(data)
	if err != nil {
		return nil, familyRequestFailure(opName, resp.StatusCode, mutation, err)
	}
	if redirectedAfterMutation && familyResponseError(object) {
		code, _, msg := familyStatusMessageFromObject(object)
		return nil, &FamilyUpstreamError{
			Operation:               opName,
			HTTPStatus:              resp.StatusCode,
			StatusCode:              code,
			RawStatus:               extractFamilyRawStatus(object),
			StatusMessage:           msg,
			ResponseKeys:            extractFamilyResponseKeys(object),
			ReasonClass:             ClassifyFamilyUpstreamReason(code, msg, len(object)),
			AuthRejectedBeforeWrite: false,
			Underlying:              ErrFamilyWriteUnconfirmed,
		}
	}
	return object, err
}

func lookupFamilyHeader(values map[string]string, name string) string {
	for key, value := range values {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func basicFamilyToken(dsid, token string) string {
	return base64.StdEncoding.EncodeToString([]byte(dsid + ":" + token))
}

func familyResponseError(values map[string]any) bool {
	if code, hasCode := familyNumericStatus(values["status"]); hasCode && code != 0 {
		return true
	}
	for key, value := range values {
		lower := strings.ToLower(key)
		if strings.Contains(lower, "error") || strings.HasPrefix(lower, "invalid-") {
			return true
		}
		if lower == "status-message" {
			message := strings.ToLower(familyString(value))
			if strings.Contains(message, "invalid") || strings.Contains(message, "error") || strings.Contains(message, "fail") {
				return true
			}
		}
		if lower == "success" {
			if success, ok := value.(bool); ok && !success {
				return true
			}
		}
	}
	return false
}

func familyString(v any) string         { value, _ := v.(string); return value }
func familyBool(v any) bool             { value, _ := v.(bool); return value }
func familyList(v any) []any            { value, _ := v.([]any); return value }
func familyObject(v any) map[string]any { value, _ := v.(map[string]any); return value }

func familyInt(v any) int64 {
	switch typed := v.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case uint64:
		if typed <= 1<<63-1 {
			return int64(typed)
		}
	case float64:
		if typed >= 0 && typed < 1<<63 && typed == float64(int64(typed)) {
			return int64(typed)
		}
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return n
	case json.Number:
		n, _ := typed.Int64()
		return n
	}
	return 0
}

func familyFindBool(node any, depth int, predicate func(string) bool) (bool, bool) {
	if depth > 12 {
		return false, false
	}
	switch v := node.(type) {
	case map[string]any:
		for key, raw := range v {
			if predicate(strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(key))) {
				if b, ok := raw.(bool); ok {
					return b, true
				}
			}
			if b, ok := familyFindBool(raw, depth+1, predicate); ok {
				return b, true
			}
		}
	case []any:
		for _, raw := range v {
			if b, ok := familyFindBool(raw, depth+1, predicate); ok {
				return b, true
			}
		}
	}
	return false, false
}

func familyStorageBytes(node any, depth int) int64 {
	if depth > 12 {
		return 0
	}
	switch v := node.(type) {
	case map[string]any:
		for key, raw := range v {
			if strings.EqualFold(key, "storageInBytes") {
				if size := familyInt(raw); size > 0 {
					return size
				}
			}
		}
		for _, raw := range v {
			if n := familyStorageBytes(raw, depth+1); n > 0 {
				return n
			}
		}
	case []any:
		for _, raw := range v {
			if n := familyStorageBytes(raw, depth+1); n > 0 {
				return n
			}
		}
	}
	return 0
}

func (f *FamilyClient) FetchFamily(ctx context.Context, credentials FamilyCredentials) (domain.FamilySnapshot, error) {
	urls, routeKey, fromCache, err := f.familyEndpointsWithSource(ctx, credentials)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	details, err := f.familyDetails(ctx, credentials, urls)
	if fromCache && isFamilyBagNotFoundError(err) {
		if refreshed, refreshErr := f.reloadURLBagAfterNotFound(ctx, credentials, routeKey); refreshErr == nil {
			urls = refreshed
			fromCache = false
			details, err = f.familyDetails(ctx, credentials, urls)
		}
	}
	if err != nil && !errors.Is(err, errUnreadableFamilyResponse) {
		return domain.FamilySnapshot{}, err
	}
	status := domain.FamilySnapshot{CheckedAt: time.Now().UTC(), APSTokenUsed: len(credentials.APSToken) == 32}
	if err != nil || !familyBool(details["is-member-of-family"]) {
		eligibilityURL := familyString(urls["checkFamilyEligibility"])
		if eligibilityURL == "" {
			return domain.FamilySnapshot{}, ErrUpstreamService
		}
		eligibility, eligibilityErr := f.request(ctx, http.MethodPost, eligibilityURL, nil, credentials, familyAPI)
		if fromCache && isFamilyBagNotFoundError(eligibilityErr) {
			if refreshed, refreshErr := f.reloadURLBagAfterNotFound(ctx, credentials, routeKey); refreshErr == nil {
				urls = refreshed
				fromCache = false
				if nextURL := familyString(urls["checkFamilyEligibility"]); nextURL != "" {
					eligibility, eligibilityErr = f.request(ctx, http.MethodPost, nextURL, nil, credentials, familyAPI)
				}
			}
		}
		if eligibilityErr != nil {
			return domain.FamilySnapshot{}, eligibilityErr
		}
		if familyResponseError(eligibility) {
			return domain.FamilySnapshot{}, familyBusinessFailure("checkFamilyEligibility", eligibility)
		}
		status.Eligible, status.EligibilityKnown = eligibility["eligible"].(bool)
		return status, nil
	}
	f.cacheRoster(credentials.DSID, urls, rosterFromDetails(details, credentials))
	return f.memberSnapshot(ctx, credentials, urls, details, status)
}

func (f *FamilyClient) familyEndpointsWithSource(ctx context.Context, credentials FamilyCredentials) (map[string]any, string, bool, error) {
	if credentials.AppleID == "" || credentials.DSID == "" || credentials.ADSID == "" ||
		credentials.MMEAuthToken == "" || credentials.FamilyToken == "" || credentials.ICloudToken == "" || credentials.DeviceID == "" {
		return nil, "", false, ErrFamilyUnsupportedAuth
	}
	return f.loadURLBagWithSource(ctx, credentials)
}

func (f *FamilyClient) familyEndpoints(ctx context.Context, credentials FamilyCredentials) (map[string]any, error) {
	urls, _, _, err := f.familyEndpointsWithSource(ctx, credentials)
	return urls, err
}

func shouldRewriteChinaFamilyHost(u *url.URL) bool {
	if u == nil {
		return false
	}
	if strings.EqualFold(strings.TrimRight(strings.TrimSpace(u.Path), "/"), "/setup/mac/family/addFamilyMember") {
		return false
	}
	return true
}

func rewriteChinaFamilyHost(u *url.URL) {
	if !shouldRewriteChinaFamilyHost(u) {
		return
	}
	hostname := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if !strings.HasSuffix(hostname, ".icloud.com") {
		return
	}
	if hostname == "setup.icloud.com" ||
		strings.HasSuffix(hostname, "-setup.icloud.com") ||
		hostname == "family.icloud.com" ||
		strings.HasSuffix(hostname, "-family.icloud.com") ||
		hostname == "fresno.icloud.com" ||
		strings.HasSuffix(hostname, "-fresno.icloud.com") {
		rewritten := hostname + ".cn"
		if port := u.Port(); port != "" {
			u.Host = rewritten + ":" + port
		} else {
			u.Host = rewritten
		}
	}
}

func (f *FamilyClient) reloadURLBagAfterNotFound(ctx context.Context, credentials FamilyCredentials, routeKey string) (map[string]any, error) {
	f.BagCache.Invalidate(routeKey)
	return f.loadURLBag(ctx, credentials)
}

func (f *FamilyClient) loadURLBag(ctx context.Context, credentials FamilyCredentials) (map[string]any, error) {
	urls, _, _, err := f.loadURLBagWithSource(ctx, credentials)
	return urls, err
}

func (f *FamilyClient) loadURLBagWithSource(ctx context.Context, credentials FamilyCredentials) (map[string]any, string, bool, error) {
	bagCreds := FamilyCredentials{AnisetteHeaders: credentials.AnisetteHeaders}
	routeKey := "global"
	candidates := []string{familyConfigurationURL}
	if preferChinaSetup("", credentials.AnisetteHeaders) {
		routeKey = "cn"
		candidates = []string{familyConfigurationCNURL, familyConfigurationURL}
	}
	if cached, ok := f.BagCache.Get(routeKey); ok {
		return cached, routeKey, true, nil
	}
	var lastErr error
	for idx, endpoint := range candidates {
		config, err := f.request(ctx, http.MethodGet, endpoint, nil, bagCreds, familyBag)
		if err != nil {
			if errors.Is(err, ErrRateLimited) || ctx.Err() != nil {
				return nil, routeKey, false, err
			}
			lastErr = err
			if idx+1 < len(candidates) && shouldFallbackFamilyBag(err) {
				continue
			}
			if isFamilyBagNotFoundError(err) {
				f.BagCache.Invalidate(routeKey)
			}
			return nil, routeKey, false, err
		}
		if familyResponseError(config) || familyObject(config["urls"]) == nil {
			lastErr = familyBusinessFailure("family_bag", config)
			if idx+1 < len(candidates) {
				continue
			}
			return nil, routeKey, false, lastErr
		}
		urls := familyObject(config["urls"])
		if validCacheableFamilyBag(urls) {
			f.BagCache.Set(routeKey, urls)
		}
		return cloneFamilyBagMap(urls), routeKey, false, nil
	}
	if lastErr != nil {
		if isFamilyBagNotFoundError(lastErr) {
			f.BagCache.Invalidate(routeKey)
		}
		return nil, routeKey, false, lastErr
	}
	return nil, routeKey, false, ErrUpstreamService
}

func validCacheableFamilyBag(urls map[string]any) bool {
	if len(urls) == 0 {
		return false
	}
	detailsURL := familyString(urls["getFamilyDetails"])
	if detailsURL == "" {
		detailsURL = familyString(urls["getFamilyDetailsURL"])
	}
	if detailsURL == "" {
		return false
	}
	if _, err := familyAppleURL(detailsURL); err != nil {
		return false
	}
	for _, key := range []string{
		"getFamilyDetails",
		"getFamilyDetailsURL",
		"checkFamilyEligibility",
		"getFamilySubscriptions",
		"checkiCloudMembership",
		"checkFamilyMember",
		"createFamily",
		"updateStorage",
		"updateSharedServices",
		"acceptFamilyInvitation",
		"removeFromFamily",
		"leaveFamily",
		"removeFamilyMember",
	} {
		raw, exists := urls[key]
		if !exists || raw == nil {
			continue
		}
		str, ok := raw.(string)
		if !ok {
			return false
		}
		if strings.TrimSpace(str) == "" {
			continue
		}
		if _, err := familyAppleURL(str); err != nil {
			return false
		}
	}
	return true
}

func shouldFallbackFamilyBag(err error) bool {
	var up *FamilyUpstreamError
	if errors.As(err, &up) {
		if up.HTTPStatus == 0 || up.HTTPStatus >= http.StatusInternalServerError {
			return true
		}
		switch up.HTTPStatus {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusNotImplemented,
			http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			return true
		}
	}
	return errors.Is(err, errUnreadableFamilyResponse)
}

func (f *FamilyClient) familyDetails(ctx context.Context, credentials FamilyCredentials, urls map[string]any) (map[string]any, error) {
	detailsURL := familyString(urls["getFamilyDetails"])
	if detailsURL == "" {
		detailsURL = familyString(urls["getFamilyDetailsURL"])
	}
	if detailsURL == "" {
		return nil, ErrUpstreamService
	}
	account := map[string]any{"appleID": credentials.AppleID, "dsid": credentials.DSID,
		"altDSID": credentials.ADSID, "dsFamilyToken": credentials.FamilyToken}
	payload, err := plist.Marshal(map[string]any{"iCloudAccountDetails": account, "iTunesAccountDetails": account}, plist.XMLFormat)
	if err != nil {
		return nil, ErrUpstreamService
	}
	details, err := f.request(ctx, http.MethodPost, detailsURL, payload, credentials, familyFresno)
	if err == nil && familyResponseError(details) {
		return nil, familyBusinessFailure("getFamilyDetails", details)
	}
	return details, err
}

func (f *FamilyClient) memberSnapshot(ctx context.Context, credentials FamilyCredentials, urls, details map[string]any, status domain.FamilySnapshot) (domain.FamilySnapshot, error) {
	status.Member = true
	members := familyList(details["family-members"])
	status.MembersCount = len(members)
	status.InvitationsCount = len(familyList(details["family-invitations"]))
	status.PendingCount = len(familyList(details["pending-members"]))
	for _, raw := range members {
		member := familyObject(raw)
		name := familyMemberName(member)
		entry := domain.FamilyMember{AppleID: familyUsageEmail(member), DSIDKey: domain.FamilyUsageDSIDKey(extractMemberDSID(member)), DisplayName: name,
			Organizer: familyBool(member["member-is-organizer"]), Self: familyBool(member["is-me"]), Child: familyBool(member["member-is-child-account"])}
		if entry.Self && entry.DSIDKey == "" {
			entry.DSIDKey = domain.FamilyUsageDSIDKey(credentials.DSID)
		}
		entry.StorageUsedBytes = familyUsageBytes(member)
		for _, key := range []string{"isParticipatingInFamilyStorage", "storageParticipating", "storage-participating"} {
			if value, ok := member[key].(bool); ok {
				entry.StorageParticipating = &value
				break
			}
		}
		for _, key := range []string{"member-status", "status", "memberStatus"} {
			if value := familyString(member[key]); value != "" {
				entry.Status = value
				break
			}
		}
		status.Members = append(status.Members, entry)
		if familyBool(member["member-is-organizer"]) {
			status.OrganizersCount++
		}
		if familyBool(member["member-is-child-account"]) {
			status.ChildrenCount++
		}
		if familyBool(member["is-me"]) {
			status.SelfCount++
			status.Organizer = familyBool(member["member-is-organizer"])
			status.PurchaseSharingEnabled, status.PurchaseSharingKnown = familyFindBool(member, 0,
				func(key string) bool {
					return strings.Contains(key, "purchasesharing") || strings.Contains(key, "sharingpurchases") || strings.Contains(key, "sharemypurchases")
				})
			status.LocationSharingEnabled, status.LocationSharingKnown = familyFindBool(member, 0,
				func(key string) bool {
					return strings.Contains(key, "locationsharing") || strings.Contains(key, "sharinglocation") || strings.Contains(key, "sharemylocation")
				})
		}
	}
	status.Members = domain.NormalizeFamilyMembers(status.Members)
	domain.ApplyFamilyStorageUsage(&status, 0, nil, familyQuotaMemberUsage(details))
	var (
		storage    map[string]any
		storageErr error
		services   map[string]any
		serviceErr error
	)
	if endpoint := familyString(urls["getFamilySubscriptions"]); endpoint != "" {
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			storage, storageErr = f.request(reqCtx, http.MethodGet, familyStorageURL, nil, credentials, familyAPI)
			if errors.Is(storageErr, ErrRateLimited) || errors.Is(storageErr, ErrNativeSessionExpired) {
				cancel()
			}
		}()
		go func() {
			defer wg.Done()
			services, serviceErr = f.request(reqCtx, http.MethodGet, endpoint, nil, credentials, familyAPI)
			if errors.Is(serviceErr, ErrRateLimited) || errors.Is(serviceErr, ErrNativeSessionExpired) {
				cancel()
			}
		}()
		wg.Wait()
	} else {
		storage, storageErr = f.request(ctx, http.MethodGet, familyStorageURL, nil, credentials, familyAPI)
	}
	if errors.Is(storageErr, ErrRateLimited) || errors.Is(storageErr, ErrNativeSessionExpired) {
		return domain.FamilySnapshot{}, storageErr
	}
	if errors.Is(serviceErr, ErrRateLimited) || errors.Is(serviceErr, ErrNativeSessionExpired) {
		return domain.FamilySnapshot{}, serviceErr
	}
	hasAvail := false
	if storageErr == nil && !familyResponseError(storage) {
		if participating, ok := storage["isParticipatingInFamilyStorage"].(bool); ok {
			status.StorageKnown = true
			status.StorageParticipating = participating
		}
		_, hasAvail = storage["familyStorageAvailable"]
		status.StorageAvailable = familyBool(storage["familyStorageAvailable"])
		status.StorageEnabled = familyBool(storage["isEnabled"])
		status.StorageBytes = familyStorageBytes(storage, 0)
		used := familyUsageBytes(storage)
		memberUsage := familyQuotaMemberUsage(storage)
		if used != nil || len(memberUsage) > 0 {
			domain.ApplyFamilyStorageUsage(&status, status.StorageBytes, used, memberUsage)
		}
	}
	if services != nil && serviceErr == nil && !familyResponseError(services) {
		for _, raw := range familyList(services["familySharedServices"]) {
			service := familyObject(raw)
			if familyString(service["name"]) == "ICLOUD_STORAGE" && familyString(service["groupID"]) == "1" {
				status.StorageSharedService = true
			}
		}
	}
	if !hasAvail && (status.StorageEnabled || status.StorageParticipating || status.StorageSharedService ||
		(status.Member && status.StorageBytes >= int64(Bytes50GB))) {
		status.StorageAvailable = true
	}
	return status, nil
}

func familyMemberName(member map[string]any) string {
	appleID := familyUsageEmail(member)
	// The full display name is the authoritative roster label.  Some responses
	// contain stale split-name fields that would otherwise truncate "无忌呀" into "忌".
	for _, key := range []string{"member-full-name", "fullName", "full_name", "member-display-name", "displayName"} {
		if name := domain.FamilyMemberNameWithAppleID(familyString(member[key]), appleID); name != "" {
			return name
		}
	}
	for _, keys := range [][2]string{{"member-first-name", "member-last-name"}, {"firstName", "lastName"}, {"first_name", "last_name"}} {
		first, last := strings.TrimSpace(familyString(member[keys[0]])), strings.TrimSpace(familyString(member[keys[1]]))
		if name := domain.FamilyMemberNameWithAppleID(first+" "+last, appleID); name != "" {
			return name
		}
	}
	local, _, _ := strings.Cut(appleID, "@")
	return local
}
