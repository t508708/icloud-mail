package applenative

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/publicsuffix"
	"icloud-api/internal/domain"
)

const (
	storeLoginURL = "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/"
	// Default to a single attempt (no automatic password/2FA retries) to avoid
	// burning one-time 6-digit codes or triggering Apple account lockout.
	storeMaxRetryAttempts    = 1
	storeMaxRetryAttemptsCap = 2
	// Hard upper bound on real network sends across a single Authenticate call
	// (including redirects, edge-shield retries, and pre-send dial retries).
	// 5 allows a normal buy -> 302 -> pXX-buy hop pair plus fresh-socket edge
	// redials while keeping origin credential submissions strictly bounded.
	storeAuthMaxSends = 5
	// Configurator/2.21 causes Apple bag.xml?ix=6 to return auth.itunes.apple.com/auth/v1/native,
	// which rejects legacy password+6-digit auto-2FA submissions with AMD-Action:authenticate:SP.
	// Configurator/2.18 aligns with device_persona.go and routes through buy.itunes.apple.com.
	storeConfiguratorProduct = "Configurator/2.18"
)

var (
	storeLoginAgent   = personaStoreUserAgent(domain.DevicePersona{}, storeConfiguratorProduct)
	storeAgent        = personaStoreUserAgent(domain.DevicePersona{}, storeConfiguratorProduct)
	ErrStoreTwoFactor = errors.New("STORE_TWO_FACTOR_REQUIRED")
	ErrStoreExpired   = errors.New("STORE_SESSION_EXPIRED")
	ErrStoreRejected  = errors.New("STORE_UPSTREAM_REJECTED")
	storeFrontPattern = regexp.MustCompile(`^[0-9]{6}(?:-[0-9]{1,3}){0,3}(?:,[0-9]{1,3})?$`)
)

// StoreFrameworkState captures non-secret Store provisioning and routing
// metadata persisted in encrypted storage to avoid redundant bag/setup rounds.
type StoreFrameworkState struct {
	GUID                string    `json:"guid,omitempty"`
	BagAuthEndpoint     string    `json:"bag_auth_endpoint,omitempty"`
	SetupURL            string    `json:"setup_url,omitempty"`
	CertificateURL      string    `json:"certificate_url,omitempty"`
	SAPVersion          uint32    `json:"sap_version,omitempty"`
	RedeemLandingPage   string    `json:"redeem_landing_page,omitempty"`
	LastAuthHost        string    `json:"last_auth_host,omitempty"`
	ConfiguratorProfile string    `json:"configurator_profile,omitempty"`
	BalanceDisplay      string    `json:"balance_display,omitempty"`
	BalanceKnown        bool      `json:"balance_known,omitempty"`
	BalanceObservedAt   time.Time `json:"balance_observed_at,omitempty"`
	UpdatedAt           time.Time `json:"updated_at,omitempty"`
}

// StoreConfiguratorUserAgent builds the unified Configurator Store User-Agent aligned to persona.
func StoreConfiguratorUserAgent(persona domain.DevicePersona) string {
	return personaStoreUserAgent(persona, storeConfiguratorProduct)
}

func storePersonaOSVersion(persona domain.DevicePersona) string {
	if v := strings.TrimSpace(persona.HardwareProfile.OSVersion); v != "" {
		return v
	}
	return defaultDeviceHardwareProfile().OSVersion
}

func applyStoreConfiguratorHeaders(req *http.Request, persona domain.DevicePersona) {
	req.Header.Set("User-Agent", StoreConfiguratorUserAgent(persona))
	req.Header.Set("Accept", "*/*")
	req.Header.Set("X-Apple-Client-Application", "Configurator")
	if req.Header.Get("Accept-Language") == "" {
		_, defaultLang, _, _, _ := CountryLocaleDefaults(persona.Route.Region)
		req.Header.Set("Accept-Language", acceptLanguageHeader(persona.Route.Language, defaultLang))
	}
	if req.Header.Get("X-Apple-Store-Front") == "" && storeFrontPattern.MatchString(persona.Route.Storefront) {
		req.Header.Set("X-Apple-Store-Front", persona.Route.Storefront)
	}
}

type StoreIdentity struct {
	Persona           domain.DevicePersona `json:"-"`
	AppleID           string               `json:"-"`
	MMEAuthToken      string               `json:"-"`
	ADSID             string               `json:"-"`
	StorageBuyToken   string               `json:"-"`
	GUID              string
	StoreFront        string
	Pod               string
	Currency          string
	BalanceDisplay    string
	BalanceKnown      bool
	BalanceObservedAt time.Time
	Attempts          int                      `json:"attempts"`
	Secrets           domain.AppleStoreSecrets `json:"-"`
	FrameworkState    *StoreFrameworkState     `json:"-"`
}

type StoreAuthenticationError struct {
	Attempts int
	Err      error
}

// StoreUpstreamError carries only bounded protocol metadata, never response text.
type StoreUpstreamError struct {
	Stage             string
	HTTPStatus        int
	OriginatingSystem string
	Transport         string
	RouteSummary      string
	FailureType       string
	MessageKind       string
	Err               error
}

func (e *StoreUpstreamError) Error() string { return e.Err.Error() }
func (e *StoreUpstreamError) Unwrap() error { return e.Err }

// Keep plusRead's bounded decoder for ordinary replies. Once the headers
// determine the outcome, a stalled or corrupt body must not delay it.
type storeRetryTransport struct{ http.RoundTripper }

func (t storeRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err == nil && resp != nil && nativeRetryResponse(resp.StatusCode, resp.Header) {
		if resp.Body != nil {
			resp.Body.Close()
		}
		resp.Body, resp.ContentLength = http.NoBody, 0
	}
	return resp, err
}

func isStorePreSendDialError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr *net.OpError
	if errors.As(err, &netErr) {
		return strings.EqualFold(netErr.Op, "dial")
	}
	return false
}

// readOnlyCookieJar lets http.Client attach session cookies on outbound requests
// while preventing unvalidated responses (such as edge-shield 204/403/503 blocks)
// from mutating the cookie jar before captureStoreCookies validates the response.
type readOnlyCookieJar struct{ http.CookieJar }

func (readOnlyCookieJar) SetCookies(*url.URL, []*http.Cookie) {}

// storeReadAuth executes a single Store authentication request without hidden
// transport-level replay and reports whether failure occurred before send (dial).
func storeReadAuth(client *http.Client, req *http.Request) ([]byte, http.Header, int, bool, error) {
	local := *client
	if local.Transport == nil {
		local.Transport = http.DefaultTransport
	}
	if local.Jar != nil {
		local.Jar = readOnlyCookieJar{CookieJar: local.Jar}
	}
	local.Transport = storeRetryTransport{local.Transport}
	resp, err := local.Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return nil, nil, 0, false, ctxErr
		}
		return nil, nil, 0, isStorePreSendDialError(err), ErrUpstreamService
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlusBody+1))
	if err != nil || len(body) > maxPlusBody {
		clear(body)
		return nil, resp.Header, resp.StatusCode, false, ErrUpstreamService
	}
	return body, resp.Header, resp.StatusCode, false, nil
}

func storeRead(client *http.Client, req *http.Request) ([]byte, http.Header, int, error) {
	local := *client
	if local.Transport == nil {
		local.Transport = http.DefaultTransport
	}
	local.Transport = storeRetryTransport{local.Transport}
	return plusRead(&local, req)
}

func (c *StoreClient) storeHTTPFailure(stage string, status int, header http.Header, unavailable error) error {
	kind := ErrRateLimited
	if status == http.StatusServiceUnavailable && unavailable != nil {
		kind = unavailable
	} else if status == http.StatusServiceUnavailable && header.Get("Retry-After") == "" {
		kind = ErrStoreRejected
	}
	return &StoreUpstreamError{
		Stage: stage, HTTPStatus: status, Transport: c.TransportName,
		OriginatingSystem: storeOriginatingSystem(header), Err: retryError(kind, header),
	}
}

func (e *StoreAuthenticationError) Error() string { return e.Err.Error() }
func (e *StoreAuthenticationError) Unwrap() error { return e.Err }

func storeAuthenticationResult(identity StoreIdentity, attempts int, err error) (StoreIdentity, error) {
	identity.Attempts = attempts
	if err != nil {
		err = &StoreAuthenticationError{Attempts: attempts, Err: err}
	}
	return identity, err
}

type StoreClient struct {
	Persona                   domain.DevicePersona
	http                      *http.Client
	BeforeWrite               func(context.Context) error
	BeforeTransmit            func(context.Context) error
	AnisetteHeaders           func(context.Context) (map[string]string, error)
	SAPSigner                 func(context.Context, string, StoreSAPBag, []byte) (string, error)
	MaxRetryAttempts          int // Nonpositive defaults to 1 (no auto-retry). Capped at 2 for pre-send dial errors on password auth only; 6-digit 2FA submissions never retry to avoid account lockout.
	ConfiguratorProfileActive bool
	sapBag                    *StoreSAPBag
	sapBagGUID                string
	redeemLandingPage         string
	lastAuthHost              string
	establishedAuthEndpoint   string
	establishedAuthGUID       string
	lastAppAdamID             string
	lastAppExtVrsID           string
	balanceDisplay            string
	balanceKnown              bool
	balanceObservedAt         time.Time
	retryBackoff              func(attempt int) time.Duration
	edgeShieldBackoff         func(edgeRetries int) time.Duration
	cookies                   []domain.AppleStoreCookie
	TransportName             string
	PurchaseWriteTracing      bool
	AcceptLatestTerms         bool
}

// Store cookies without an explicit path apply to the whole Store session.
type storeCookieJar struct{ http.CookieJar }

func (j storeCookieJar) SetCookies(origin *url.URL, cookies []*http.Cookie) {
	normalized := make([]*http.Cookie, 0, len(cookies))
	for _, cookie := range cookies {
		value := *cookie
		if !strings.HasPrefix(value.Path, "/") {
			value.Path = "/"
		}
		normalized = append(normalized, &value)
	}
	j.CookieJar.SetCookies(origin, normalized)
}

func NewStoreClient(transport http.RoundTripper, timeout time.Duration) *StoreClient {
	if transport == nil {
		transport = NewStoreHTTPTransport(nil)
	} else if tr, ok := transport.(*http.Transport); ok {
		transport = NewStoreHTTPTransport(tr)
	}
	client := nativeHTTPClient(transport, timeout, false)
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	client.Jar = storeCookieJar{CookieJar: jar}
	return &StoreClient{http: client, TransportName: "go_http1"}
}

func (c *StoreClient) Close() {
	if c == nil {
		return
	}
	if c.http != nil {
		closeIdleIfUnpooled(c.http, nil)
		c.http.Jar = nil
	}
	clear(c.cookies)
	c.cookies = nil
	c.sapBag = nil
	c.sapBagGUID = ""
	c.redeemLandingPage = ""
	c.lastAuthHost = ""
	c.establishedAuthEndpoint = ""
	c.establishedAuthGUID = ""
	c.lastAppAdamID = ""
	c.lastAppExtVrsID = ""
	c.balanceDisplay = ""
	c.balanceKnown = false
	c.balanceObservedAt = time.Time{}
	c.AnisetteHeaders = nil
	c.SAPSigner = nil
}

// SetBalanceSnapshot stores a sanitized account balance snapshot on the client,
// clearing all fields when known is false or display sanitizes to empty.
func (c *StoreClient) SetBalanceSnapshot(display string, known bool, observedAt time.Time) {
	if c == nil {
		return
	}
	cleaned := cleanStoreBalanceDisplay(display)
	if !known || cleaned == "" {
		c.balanceDisplay = ""
		c.balanceKnown = false
		c.balanceObservedAt = time.Time{}
		return
	}
	c.balanceDisplay = cleaned
	c.balanceKnown = true
	if !observedAt.IsZero() {
		c.balanceObservedAt = observedAt.UTC()
	} else {
		c.balanceObservedAt = time.Time{}
	}
}

// BalanceSnapshot returns the currently recorded Store account balance snapshot.
func (c *StoreClient) BalanceSnapshot() (display string, known bool, observedAt time.Time) {
	if c == nil || !c.balanceKnown || c.balanceDisplay == "" {
		return "", false, time.Time{}
	}
	return c.balanceDisplay, true, c.balanceObservedAt
}

// ExportFrameworkState exports validated Store provisioning and routing metadata.
func (c *StoreClient) ExportFrameworkState(guid string) StoreFrameworkState {
	balDisplay, balKnown, balObservedAt := c.BalanceSnapshot()
	state := StoreFrameworkState{
		GUID:              guid,
		RedeemLandingPage: c.redeemLandingPage,
		LastAuthHost:      c.lastAuthHost,
		BalanceDisplay:    balDisplay,
		BalanceKnown:      balKnown,
		BalanceObservedAt: balObservedAt,
		UpdatedAt:         time.Now().UTC(),
	}
	if c.ConfiguratorProfileActive {
		state.ConfiguratorProfile = storeConfiguratorProduct
	}
	if c.sapBag != nil && (guid == "" || c.sapBagGUID == "" || c.sapBagGUID == guid) {
		state.BagAuthEndpoint = c.sapBag.AuthEndpoint
		state.SetupURL = c.sapBag.SetupURL
		state.CertificateURL = c.sapBag.CertificateURL
		state.SAPVersion = c.sapBag.Version
		if state.GUID == "" {
			state.GUID = c.sapBagGUID
		}
	}
	return state
}

// RestoreFrameworkState restores previously persisted Store framework metadata
// after re-validating every URL against the Store allowlist.
func (c *StoreClient) RestoreFrameworkState(state StoreFrameworkState) {
	legacyConfigurator221 := strings.EqualFold(strings.TrimSpace(state.ConfiguratorProfile), "Configurator/2.21")
	if !legacyConfigurator221 && validStoreGUID(state.GUID) && validStoreSAPURL(state.SetupURL) && validStoreSAPURL(state.CertificateURL) {
		authEndpoint := normalizeStoreAuthEndpoint(strings.TrimSpace(state.BagAuthEndpoint))
		parsedAuth, parseErr := url.Parse(authEndpoint)
		// Drop stale auth.itunes.apple.com bag snapshots so Store login re-fetches
		// buy.itunes.apple.com via bag.xml under Configurator/2.18.
		if parseErr == nil && parsedAuth != nil && validStoreAuthURL(authEndpoint) && storeBuyHost(strings.ToLower(parsedAuth.Hostname())) {
			version := state.SAPVersion
			if version == 0 {
				version = 200
			}
			if version == 200 {
				c.sapBag = &StoreSAPBag{
					AuthEndpoint:   authEndpoint,
					SetupURL:       state.SetupURL,
					CertificateURL: state.CertificateURL,
					Version:        version,
				}
				c.sapBagGUID = state.GUID
			}
		}
	}
	if _, ok := validGiftCardBagURL(state.RedeemLandingPage); ok {
		c.redeemLandingPage = state.RedeemLandingPage
	}
	if state.LastAuthHost != "" {
		host := strings.ToLower(strings.TrimSpace(state.LastAuthHost))
		if storeBuyHost(host) || (!legacyConfigurator221 && strings.EqualFold(host, "auth.itunes.apple.com")) {
			c.lastAuthHost = host
		}
	}
	if !legacyConfigurator221 && state.ConfiguratorProfile == storeConfiguratorProduct {
		c.ConfiguratorProfileActive = true
	}
	c.SetBalanceSnapshot(state.BalanceDisplay, state.BalanceKnown, state.BalanceObservedAt)
}

// MarshalFrameworkState serializes current framework state to compact JSON.
func (c *StoreClient) MarshalFrameworkState(guid string) (string, error) {
	state := c.ExportFrameworkState(guid)
	raw, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// RestoreFrameworkStateJSON parses and restores a JSON framework state snapshot.
func (c *StoreClient) RestoreFrameworkStateJSON(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var state StoreFrameworkState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return err
	}
	c.RestoreFrameworkState(state)
	return nil
}

func storeOriginatingSystem(header http.Header) string {
	switch value := header.Get("Apple-Originating-System"); value {
	case "", "MZAuth", "MZFinance":
		return value
	default:
		return "other"
	}
}

func (c *StoreClient) signStoreSAP(ctx context.Context, guid string, bag StoreSAPBag, body []byte) (string, error) {
	if c == nil || c.SAPSigner == nil {
		return "", ErrUpstreamService
	}
	signCtx := withStoreSAPSignContext(ctx, StoreConfiguratorUserAgent(c.Persona), storePersonaOSVersion(c.Persona))
	return c.SAPSigner(signCtx, guid, bag, body)
}

func (c *StoreClient) authenticationHeaders(ctx context.Context, guid string, body []byte) (http.Header, error) {
	fail := func(stage string) (http.Header, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, &StoreUpstreamError{Stage: stage, Transport: c.TransportName, Err: ErrUpstreamService}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	headers := make(http.Header)
	if c.AnisetteHeaders != nil {
		fresh, err := c.AnisetteHeaders(ctx)
		if err != nil {
			return fail("auth_anisette")
		}
		if !applyStoreAnisetteHeaders(headers, fresh) {
			return fail("auth_anisette")
		}
	}
	if c.SAPSigner != nil {
		if c.sapBag == nil || c.sapBagGUID != guid {
			bag, err := loadStoreSAPBagWithPersona(ctx, c.http, guid, c.captureStoreCookies, c.Persona)
			if err != nil {
				var upstream *StoreUpstreamError
				if errors.As(err, &upstream) {
					upstream.Transport = c.TransportName
				}
				return nil, err
			}
			c.sapBag, c.sapBagGUID = &bag, guid
		}
		signature, err := c.signStoreSAP(ctx, guid, *c.sapBag, body)
		if err != nil || !validStoreSAPSignature(signature) {
			return fail("auth_sap")
		}
		headers.Set("X-Apple-ActionSignature", signature)
	}
	return headers, nil
}

func applyStoreAnisetteHeaders(headers http.Header, fresh map[string]string) bool {
	for name, value := range fresh {
		switch strings.ToLower(name) {
		case "x-apple-i-md", "x-apple-i-md-m", "x-apple-i-md-rinfo", "x-apple-i-client-time", "x-apple-i-locale", "x-apple-i-timezone", "x-mme-device-id", "x-apple-locale", "x-apple-i-country", "x-apple-requested-partition", "accept-language", "x-apple-i-srl-no":
			if len(value) > 8192 || !httpguts.ValidHeaderFieldValue(value) {
				return false
			}
			headers.Set(name, value)
		}
	}
	return true
}

func validStoreGUID(guid string) bool {
	value, err := hex.DecodeString(guid)
	return err == nil && len(value) == 6 && value[0]&1 == 0 && guid == strings.ToUpper(guid) && guid != "000000000000"
}

// StoreGUIDValid accepts a canonical six-byte unicast Store device identifier.
func StoreGUIDValid(guid string) bool { return validStoreGUID(guid) }

func storeLoginBodyWithAttempt(email, guid string, password, code []byte, attempt int) ([]byte, error) {
	if attempt < 1 {
		attempt = 1
	}
	var body bytes.Buffer
	body.WriteString(xml.Header)
	body.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
`)
	for _, field := range []struct {
		key  string
		data []byte
	}{
		{"appleId", []byte(email)}, {"attempt", []byte(strconv.Itoa(attempt))}, {"guid", []byte(guid)},
		{"password", password}, {"rmp", []byte("0")}, {"why", []byte("signIn")},
	} {
		body.WriteString("<key>" + field.key + "</key><string>")
		if err := writeStoreXMLString(&body, field.data); err != nil {
			clear(body.Bytes())
			return nil, err
		}
		if field.key == "password" {
			body.Write(code)
		}
		body.WriteString("</string>\n")
	}
	body.WriteString("</dict></plist>")
	return body.Bytes(), nil
}

func storeRetryBackoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	shift := min(attempt, 5)
	base := time.Duration(150<<shift) * time.Millisecond
	if base > 4*time.Second {
		base = 4 * time.Second
	}
	minDelay := base * 3 / 4
	span := base / 2
	return minDelay + cryptoRandDuration(span+1)
}

func storeEdgeShieldBackoff(edgeRetries int) time.Duration {
	if edgeRetries < 0 {
		edgeRetries = 0
	}
	base := time.Duration(edgeRetries+1) * 180 * time.Millisecond
	if base > time.Second {
		base = time.Second
	}
	minDelay := base * 3 / 4
	span := base / 2
	delay := minDelay + cryptoRandDuration(span+1)
	if delay > time.Second {
		delay = time.Second
	}
	return delay
}

func isStoreEdgeShieldResponse(status int, header http.Header, raw []byte, docOK bool, verifying bool) bool {
	if status == http.StatusTooManyRequests || header.Get("Retry-After") != "" {
		return false
	}
	if header.Get("Apple-Originating-System") != "" || header.Get("X-Responding-Instance") != "" {
		return false
	}
	if docOK {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
		return false
	}
	if status == http.StatusNoContent && len(raw) == 0 {
		return true
	}
	if (status == http.StatusMovedPermanently || status == http.StatusFound || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect) &&
		strings.TrimSpace(header.Get("Location")) == "" {
		return true
	}
	if !verifying {
		switch status {
		case http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable:
			return true
		}
	}
	return false
}

func cleanStoreBalanceDisplay(raw string) string {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return ""
	}
	cleaned := normalizeGiftCardSpaces(raw)
	if cleaned == "" || len(cleaned) > 64 {
		return ""
	}
	return cleaned
}

// FormatStoreZeroBalance returns the canonical zero-balance display string for a currency code.
func FormatStoreZeroBalance(currency string) string {
	code := strings.ToUpper(strings.TrimSpace(currency))
	switch code {
	case "CNY":
		return "¥0.00"
	case "USD":
		return "$0.00"
	case "HKD":
		return "HK$0.00"
	case "TWD":
		return "NT$0.00"
	case "MOP":
		return "MOP$0.00"
	case "JPY":
		return "¥0"
	case "KRW":
		return "₩0"
	case "EUR":
		return "€0.00"
	case "GBP":
		return "£0.00"
	case "CAD":
		return "CA$0.00"
	case "AUD":
		return "A$0.00"
	case "SGD":
		return "S$0.00"
	case "NZD":
		return "NZ$0.00"
	case "TRY":
		return "₺0.00"
	case "BRL":
		return "R$0.00"
	case "INR":
		return "₹0.00"
	case "MYR":
		return "RM0.00"
	case "THB":
		return "฿0.00"
	case "PHP":
		return "₱0.00"
	case "NGN":
		return "₦0.00"
	case "VND":
		return "₫0"
	case "IDR":
		return "Rp0.00"
	}
	if len(code) != 3 {
		return ""
	}
	for i := 0; i < 3; i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return ""
		}
	}
	switch giftCardCurrencyMinorDigits(code) {
	case 0:
		return code + " 0"
	case 3:
		return code + " 0.000"
	default:
		return code + " 0.00"
	}
}

// NormalizeStoreBalanceDisplay validates and normalizes an upstream creditDisplay value.
func NormalizeStoreBalanceDisplay(raw string, keyPresent bool, currency string) (display string, known bool) {
	if !keyPresent {
		return "", false
	}
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	normalized := normalizeGiftCardSpaces(raw)
	if normalized == "" {
		zero := FormatStoreZeroBalance(currency)
		if zero == "" {
			return "", false
		}
		return zero, true
	}
	if len(normalized) > 64 {
		return "", false
	}
	if _, ok := giftCardMoney(normalized, currency); !ok {
		return "", false
	}
	return normalized, true
}

// IsStoreZeroBalance reports whether display represents an exact zero Store balance.
func IsStoreZeroBalance(display string) bool {
	cleaned := cleanStoreBalanceDisplay(display)
	if cleaned == "" || strings.ContainsAny(cleaned, "-−") {
		return false
	}
	firstDigit, lastDigit := -1, -1
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] >= '0' && cleaned[i] <= '9' {
			if firstDigit == -1 {
				firstDigit = i
			}
			lastDigit = i
		}
	}
	if firstDigit == -1 || lastDigit == -1 {
		return false
	}
	prefix := strings.TrimSpace(cleaned[:firstDigit])
	numPart := cleaned[firstDigit : lastDigit+1]
	suffix := strings.TrimSpace(cleaned[lastDigit+1:])
	if prefix != "" && suffix != "" {
		return false
	}
	n, ok := parseGiftCardAmount(numPart, 3)
	if !ok {
		n, ok = parseGiftCardAmount(numPart, 0)
	}
	return ok && n == 0
}

func extractStoreAuthCreditDisplay(doc map[string]any) (raw string, keyPresent bool) {
	if doc == nil {
		return "", false
	}
	sawEmptyStringKey := false
	if val, exists := doc["creditDisplay"]; exists {
		if s, ok := val.(string); ok {
			if strings.TrimSpace(s) != "" {
				return s, true
			}
			sawEmptyStringKey = true
		}
	}
	if accountInfo, ok := doc["accountInfo"].(map[string]any); ok {
		if val, exists := accountInfo["creditDisplay"]; exists {
			if s, ok := val.(string); ok {
				if strings.TrimSpace(s) != "" {
					return s, true
				}
				sawEmptyStringKey = true
			}
		}
	}
	if sawEmptyStringKey {
		return "", true
	}
	return "", false
}

// Preserve the reference login bytes while rejecting invalid XML 1.0 text.
func writeStoreXMLString(body *bytes.Buffer, value []byte) error {
	for len(value) > 0 {
		r, size := utf8.DecodeRune(value)
		if r == utf8.RuneError && size == 1 || !(r == '\t' || r == '\n' || r == '\r' || r >= 0x20 && r <= 0xd7ff || r >= 0xe000 && r <= 0xfffd || r >= 0x10000 && r <= 0x10ffff) {
			return ErrInvalidCredentials
		}
		switch r {
		case '&':
			body.WriteString("&amp;")
		case '<':
			body.WriteString("&lt;")
		case '>':
			body.WriteString("&gt;")
		default:
			body.Write(value[:size])
		}
		value = value[size:]
	}
	return nil
}

func StoreCodeValid(code []byte) bool {
	return len(code) == 6 && bytes.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) == -1
}

func storeFrontCurrency(front string) string {
	return StoreCountryCurrency(storeFrontCountry(front))
}

func validStorePod(pod string) bool {
	if pod == "" {
		return true
	}
	number, err := strconv.ParseUint(pod, 10, 16)
	return err == nil && number > 0 && strconv.FormatUint(number, 10) == pod
}

func storeCookieOrigin() *url.URL {
	u, _ := url.Parse(storeLoginURL)
	return u
}

func storeResponseCookies(header http.Header) []domain.AppleStoreCookie {
	var cookies []domain.AppleStoreCookie
	for _, c := range (&http.Response{Header: header}).Cookies() {
		if len(cookies) >= 64 || c.Valid() != nil || len(c.Name)+len(c.Value) > 4096 {
			continue
		}
		domainName := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		switch domainName {
		case "", "apple.com", "itunes.apple.com", "auth.itunes.apple.com", "finance-app.itunes.apple.com", "speedysub.itunes.apple.com":
		default:
			if !validStoreHTTPURL(&url.URL{Scheme: "https", Host: domainName, Path: "/WebObjects/MZFinance.woa/wa/authenticate"}) {
				continue
			}
		}
		expires := c.Expires
		if c.MaxAge < 0 {
			expires = time.Unix(1, 0)
		}
		if c.MaxAge > 0 {
			expires = time.Now().Add(time.Duration(min(c.MaxAge, 86400*365)) * time.Second)
		}
		path := c.Path
		if !strings.HasPrefix(path, "/") {
			path = "/"
		}
		cookies = append(cookies, domain.AppleStoreCookie{Name: c.Name, Value: c.Value, Domain: domainName, Path: path, Expires: expires})
	}
	return cookies
}

func (c *StoreClient) RestoreCookies(cookies []domain.AppleStoreCookie) {
	for _, stored := range cookies {
		origin := storeCookieOrigin()
		if stored.Origin != "" {
			u, err := url.Parse(stored.Origin)
			if err != nil || !validStoreHTTPURL(u) {
				continue
			}
			origin = u
		}
		if stored.Path == "" {
			stored.Path = "/"
		}
		cookie := &http.Cookie{Name: stored.Name, Value: stored.Value, Domain: stored.Domain, Path: stored.Path, Secure: true, Expires: stored.Expires}
		if cookie.Valid() == nil {
			c.http.Jar.SetCookies(origin, []*http.Cookie{cookie})
		}
	}
}

// Authenticate keeps the same origin and cookie jar for the entire challenge.
func (c *StoreClient) Authenticate(ctx context.Context, email, guid string, password, code []byte) (StoreIdentity, error) {
	if email == "" || !validStoreGUID(guid) || len(password) == 0 || len(password) > 1024 {
		return StoreIdentity{}, ErrInvalidCredentials
	}
	if len(code) != 0 && !StoreCodeValid(code) {
		return StoreIdentity{}, ErrVerificationCode
	}
	attempts := c.MaxRetryAttempts
	if attempts <= 0 {
		attempts = storeMaxRetryAttempts
	}
	attempts = min(attempts, storeMaxRetryAttemptsCap)
	if len(code) != 0 {
		// Never automatically retry a 6-digit 2FA verification code.
		attempts = 1
	}
	sends := 0
	var trace storeRouteTrace
	if len(code) == 0 {
		c.establishedAuthEndpoint = ""
		c.establishedAuthGUID = ""
	}
	var headers http.Header
	for attempt := 0; attempt < attempts && sends < storeAuthMaxSends; attempt++ {
		if err := ctx.Err(); err != nil {
			return storeAuthenticationResult(StoreIdentity{}, sends, err)
		}
		attemptBody, bodyErr := storeLoginBodyWithAttempt(email, guid, password, code, attempt+1)
		if bodyErr != nil {
			return storeAuthenticationResult(StoreIdentity{}, sends, ErrInvalidCredentials)
		}
		var requestHeaders http.Header
		if attempt == 0 {
			var hdrErr error
			headers, hdrErr = c.authenticationHeaders(ctx, guid, attemptBody)
			if hdrErr != nil {
				clear(attemptBody)
				return storeAuthenticationResult(StoreIdentity{}, sends, hdrErr)
			}
			requestHeaders = headers.Clone()
		} else {
			updated := headers.Clone()
			if c.AnisetteHeaders != nil {
				fresh, freshErr := c.AnisetteHeaders(ctx)
				if freshErr != nil || !applyStoreAnisetteHeaders(updated, fresh) {
					clear(attemptBody)
					if ctxErr := ctx.Err(); ctxErr != nil {
						return storeAuthenticationResult(StoreIdentity{}, sends, ctxErr)
					}
					return storeAuthenticationResult(StoreIdentity{}, sends, &StoreUpstreamError{Stage: "auth_anisette", Transport: c.TransportName, Err: ErrUpstreamService})
				}
				headers = updated.Clone()
			}
			if c.SAPSigner != nil {
				if c.sapBag == nil || c.sapBagGUID != guid {
					bag, bagErr := loadStoreSAPBagWithPersona(ctx, c.http, guid, c.captureStoreCookies, c.Persona)
					if bagErr != nil {
						clear(attemptBody)
						return storeAuthenticationResult(StoreIdentity{}, sends, bagErr)
					}
					c.sapBag, c.sapBagGUID = &bag, guid
				}
				sig, signErr := c.signStoreSAP(ctx, guid, *c.sapBag, attemptBody)
				if signErr != nil || !validStoreSAPSignature(sig) {
					clear(attemptBody)
					if ctxErr := ctx.Err(); ctxErr != nil {
						return storeAuthenticationResult(StoreIdentity{}, sends, ctxErr)
					}
					return storeAuthenticationResult(StoreIdentity{}, sends, &StoreUpstreamError{Stage: "auth_sap", Transport: c.TransportName, Err: ErrUpstreamService})
				}
				updated.Set("X-Apple-ActionSignature", sig)
			}
			requestHeaders = updated
		}
		trace.sawValidRedirect = false
		remainingSends := storeAuthMaxSends - sends
		identity, retry, sent, finalEndpoint, err := c.authenticateOnceMode(ctx, guid, attemptBody, requestHeaders, len(code) != 0, &trace, remainingSends)
		clear(attemptBody)
		sends += sent
		if errors.Is(err, ErrStoreTwoFactor) {
			if len(code) == 0 && validStoreAuthURL(finalEndpoint) {
				c.establishedAuthEndpoint = normalizeStoreAuthEndpoint(finalEndpoint)
				c.establishedAuthGUID = guid
			}
		} else if err == nil {
			c.establishedAuthEndpoint = ""
			c.establishedAuthGUID = ""
		}
		if !retry || attempt+1 == attempts || sends >= storeAuthMaxSends {
			if err != nil {
				var upstream *StoreUpstreamError
				if errors.As(err, &upstream) && upstream.RouteSummary == "" {
					upstream.RouteSummary = trace.summary()
				}
			}
			return storeAuthenticationResult(identity, sends, err)
		}
		delay := storeRetryBackoff(attempt)
		if c.retryBackoff != nil {
			delay = c.retryBackoff(attempt)
		}
		if err := waitNativeRetry(ctx, delay); err != nil {
			return storeAuthenticationResult(StoreIdentity{}, sends, err)
		}
	}
	return storeAuthenticationResult(StoreIdentity{}, sends, ErrStoreRejected)
}

type storeRouteTrace struct {
	sawValidRedirect bool
	order            []string
	counts           map[string]int
}

func (t *storeRouteTrace) record(host string, status int, orig, redirectHost string) {
	if t == nil {
		return
	}
	if t.counts == nil {
		t.counts = make(map[string]int, 8)
	}
	key := host + ":" + strconv.Itoa(status)
	if orig != "" {
		key += "(" + orig + ")"
	}
	if redirectHost != "" {
		key += "->" + redirectHost
	}
	if _, exists := t.counts[key]; !exists {
		if len(t.order) >= 16 {
			return
		}
		t.order = append(t.order, key)
	}
	t.counts[key]++
}

func (t *storeRouteTrace) summary() string {
	if t == nil || len(t.order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(t.order))
	for _, key := range t.order {
		parts = append(parts, key+"x"+strconv.Itoa(t.counts[key]))
	}
	return strings.Join(parts, ",")
}

// resetAuthTransportForEdgeRetry evicts the poisoned Keep-Alive TCP/TLS socket
// after an Apple Daiquiri edge-shield response (which sticks to the connection
// even though it returns Connection: keep-alive) and rotates to a fresh,
// isolated transport instance when supported.
func (c *StoreClient) resetAuthTransportForEdgeRetry() {
	if c == nil || c.http == nil || c.http.Transport == nil {
		return
	}
	current := c.http.Transport
	if factory, ok := current.(interface{ NewFreshEdgeRetryTransport() http.RoundTripper }); ok {
		if fresh := factory.NewFreshEdgeRetryTransport(); fresh != nil {
			closeIdleIfUnpooled(c.http, nil)
			c.http.Transport = fresh
			return
		}
	}
	if !isPooledRoundTripper(current) {
		if factory, ok := current.(interface{ NewIsolatedHTTP1Transport() http.RoundTripper }); ok {
			if fresh := factory.NewIsolatedHTTP1Transport(); fresh != nil {
				closeIdleIfUnpooled(c.http, nil)
				c.http.Transport = fresh
				return
			}
		}
	}
	closeIdleIfUnpooled(c.http, nil)
}

func (c *StoreClient) authenticateOnceMode(ctx context.Context, guid string, body []byte, headers http.Header, verifying bool, trace *storeRouteTrace, maxSends int) (identity StoreIdentity, retry bool, sends int, finalEndpoint string, resultErr error) {
	stage := "auth_password"
	if verifying {
		stage = "auth_code"
	}
	if maxSends <= 0 {
		maxSends = storeAuthMaxSends
	}
	var raw []byte
	var header http.Header
	var status int
	var failureType, messageKind string
	defer func() {
		clear(raw)
		if resultErr != nil && ctx.Err() == nil {
			var existing *StoreUpstreamError
			if errors.As(resultErr, &existing) && existing != nil {
				if existing.Transport == "" {
					existing.Transport = c.TransportName
				}
				if existing.RouteSummary == "" {
					existing.RouteSummary = trace.summary()
				}
				return
			}
			resultErr = &StoreUpstreamError{Stage: stage, HTTPStatus: status, OriginatingSystem: storeOriginatingSystem(header), Transport: c.TransportName, RouteSummary: trace.summary(), FailureType: failureType, MessageKind: messageKind, Err: resultErr}
		}
	}()
	endpoint := normalizeStoreAuthEndpoint(storeLoginURL)
	redirects := 0
	edgeRetries := 0
	redirectedToLegacy := false
	if c.SAPSigner != nil && c.sapBag != nil && c.sapBag.AuthEndpoint != "" {
		endpoint = normalizeStoreAuthEndpoint(c.sapBag.AuthEndpoint)
	}
	if verifying && c.establishedAuthGUID == guid && validStoreAuthURL(c.establishedAuthEndpoint) {
		endpoint = normalizeStoreAuthEndpoint(c.establishedAuthEndpoint)
	}
	finalEndpoint = endpoint
	visitedEndpoints := make(map[string]bool, maxSends)
	for {
		endpoint = normalizeStoreAuthEndpoint(endpoint)
		finalEndpoint = endpoint
		visitedEndpoints[endpoint] = true
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
		}
		req.GetBody = nil
		req.Header = headers.Clone()
		applyPersonaRouteHeaders(req, c.Persona.Route)
		applyStoreConfiguratorHeaders(req, c.Persona)
		req.Header.Set("Content-Type", "application/x-apple-plist")
		if c.SAPSigner == nil && !redirectedToLegacy {
			req.Header.Set("Accept", "application/x-apple-plist, application/xml, */*")
		}
		sends++
		var dialFailed bool
		raw, header, status, dialFailed, err = storeReadAuth(c.http, req)
		if status == http.StatusTooManyRequests || header.Get("Retry-After") != "" {
			trace.record(req.URL.Hostname(), status, storeOriginatingSystem(header), "")
			return StoreIdentity{}, false, sends, finalEndpoint, retryError(ErrRateLimited, header)
		}
		if err != nil {
			trace.record(req.URL.Hostname(), status, storeOriginatingSystem(header), "")
			// Only retry when the connection failed before send (dial), no 2FA code was sent, and send budget remains.
			return StoreIdentity{}, !verifying && dialFailed && sends < maxSends, sends, finalEndpoint, err
		}
		doc, ok := plusDocument(raw)
		failureType, messageKind = storeFailureType(doc["failureType"]), storeMessageKind(doc)
		if isStoreEdgeShieldResponse(status, header, raw, ok, verifying) {
			if sends >= maxSends {
				closeIdleIfUnpooled(c.http, nil)
				trace.record(req.URL.Hostname(), status, storeOriginatingSystem(header), "")
				return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
			}
			trace.record(req.URL.Hostname(), status, "", "edge_retry")
			clear(raw)
			raw = nil
			c.resetAuthTransportForEdgeRetry()
			delay := storeEdgeShieldBackoff(edgeRetries)
			if c.edgeShieldBackoff != nil {
				delay = c.edgeShieldBackoff(edgeRetries)
			}
			if waitErr := waitNativeRetry(ctx, delay); waitErr != nil {
				return StoreIdentity{}, false, sends, finalEndpoint, waitErr
			}
			if c.AnisetteHeaders != nil {
				fresh, freshErr := c.AnisetteHeaders(ctx)
				updated := headers.Clone()
				if freshErr != nil || !applyStoreAnisetteHeaders(updated, fresh) {
					stage = "auth_edge_anisette"
					status = 0
					header = nil
					failureType, messageKind = "", ""
					if ctxErr := ctx.Err(); ctxErr != nil {
						return StoreIdentity{}, false, sends, finalEndpoint, ctxErr
					}
					return StoreIdentity{}, false, sends, finalEndpoint, ErrUpstreamService
				}
				headers = updated
			}
			if c.SAPSigner != nil {
				if c.sapBag == nil || c.sapBagGUID != guid {
					bag, bagErr := loadStoreSAPBagWithPersona(ctx, c.http, guid, c.captureStoreCookies, c.Persona)
					if bagErr != nil {
						stage = "auth_edge_bag"
						status = 0
						header = nil
						failureType, messageKind = "", ""
						return StoreIdentity{}, false, sends, finalEndpoint, bagErr
					}
					c.sapBag, c.sapBagGUID = &bag, guid
				}
				signature, signErr := c.signStoreSAP(ctx, guid, *c.sapBag, body)
				if signErr != nil || !validStoreSAPSignature(signature) {
					stage = "auth_edge_sap"
					status = 0
					header = nil
					failureType, messageKind = "", ""
					if ctxErr := ctx.Err(); ctxErr != nil {
						return StoreIdentity{}, false, sends, finalEndpoint, ctxErr
					}
					return StoreIdentity{}, false, sends, finalEndpoint, ErrUpstreamService
				}
				headers = headers.Clone()
				headers.Set("X-Apple-ActionSignature", signature)
			}
			edgeRetries++
			continue
		}
		c.captureStoreCookies(req.URL, header)
		if (status == 301 || status == 302 || status == 307 || status == 308) && strings.TrimSpace(header.Get("Location")) != "" {
			next, parseErr := req.URL.Parse(strings.TrimSpace(header.Get("Location")))
			redirectHost := ""
			if next != nil {
				redirectHost = next.Hostname()
			}
			trace.record(req.URL.Hostname(), status, storeOriginatingSystem(header), redirectHost)
			if parseErr != nil || !validStoreAuthURL(next.String()) || redirects >= 4 || sends >= maxSends {
				stage = "auth_redirect"
				return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
			}
			nextEndpoint := normalizeStoreAuthEndpoint(next.String())
			if visitedEndpoints[nextEndpoint] {
				stage = "auth_redirect"
				return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
			}
			fromNativeFast := strings.EqualFold(req.URL.Hostname(), "auth.itunes.apple.com") &&
				strings.HasPrefix(req.URL.Path, "/auth/v1/native")
			toLegacyBuy := storeBuyHost(strings.ToLower(next.Hostname())) && storeAuthPath(next.Path, false)
			crossHostRedirect := !strings.EqualFold(req.URL.Hostname(), next.Hostname())
			if (fromNativeFast && toLegacyBuy) || crossHostRedirect {
				if c.AnisetteHeaders != nil {
					fresh, freshErr := c.AnisetteHeaders(ctx)
					updated := headers.Clone()
					if freshErr != nil || !applyStoreAnisetteHeaders(updated, fresh) {
						stage = "auth_redirect_anisette"
						if ctxErr := ctx.Err(); ctxErr != nil {
							return StoreIdentity{}, false, sends, finalEndpoint, ctxErr
						}
						return StoreIdentity{}, false, sends, finalEndpoint, ErrUpstreamService
					}
					headers = updated
				}
			}
			if fromNativeFast && toLegacyBuy {
				redirectedToLegacy = true
			}
			if ((fromNativeFast && toLegacyBuy) || crossHostRedirect) && c.SAPSigner != nil {
				if c.sapBag == nil || c.sapBagGUID != guid {
					bag, bagErr := loadStoreSAPBagWithPersona(ctx, c.http, guid, c.captureStoreCookies, c.Persona)
					if bagErr != nil {
						stage = "auth_redirect_bag"
						return StoreIdentity{}, false, sends, finalEndpoint, bagErr
					}
					c.sapBag, c.sapBagGUID = &bag, guid
				}
				signature, signErr := c.signStoreSAP(ctx, guid, *c.sapBag, body)
				if signErr != nil || !validStoreSAPSignature(signature) {
					stage = "auth_redirect_sap"
					if ctxErr := ctx.Err(); ctxErr != nil {
						return StoreIdentity{}, false, sends, finalEndpoint, ctxErr
					}
					return StoreIdentity{}, false, sends, finalEndpoint, ErrUpstreamService
				}
				headers = headers.Clone()
				headers.Set("X-Apple-ActionSignature", signature)
			}
			endpoint = nextEndpoint
			c.lastAuthHost = strings.ToLower(next.Hostname())
			trace.sawValidRedirect = true
			redirects++
			clear(raw)
			raw = nil
			continue
		}
		trace.record(req.URL.Hostname(), status, storeOriginatingSystem(header), "")
		if status != http.StatusOK {
			// Once the server replied with any HTTP status, do not blindly replay credentials or 2FA codes.
			return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
		}
		if !ok {
			return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
		}
		if err := storeAuthStatus(doc, verifying); err != nil {
			return StoreIdentity{}, false, sends, finalEndpoint, err
		}
		front := header.Get("X-Set-Apple-Store-Front")
		pod := header.Get("Pod")
		dsid, token := numericDSID(doc["dsPersonId"]), plusText(doc["passwordToken"])
		if dsid == "" || token == "" || len(token) > 8192 || strings.ContainsAny(token, "\r\n") ||
			!storeFrontPattern.MatchString(front) || !validStorePod(pod) {
			return StoreIdentity{}, false, sends, finalEndpoint, ErrStoreRejected
		}
		c.lastAuthHost = strings.ToLower(req.URL.Hostname())
		persona := c.Persona
		persona.Route.Storefront = front
		currency := storeFrontCurrency(front)
		rawBalance, balanceKeyPresent := extractStoreAuthCreditDisplay(doc)
		balDisplay, balKnown := NormalizeStoreBalanceDisplay(rawBalance, balanceKeyPresent, currency)
		var observedAt time.Time
		if balKnown {
			observedAt = time.Now().UTC()
		}
		c.SetBalanceSnapshot(balDisplay, balKnown, observedAt)
		fwState := c.ExportFrameworkState(guid)
		return StoreIdentity{
			Persona:           persona,
			GUID:              guid,
			StoreFront:        front,
			Pod:               pod,
			Currency:          currency,
			BalanceDisplay:    balDisplay,
			BalanceKnown:      balKnown,
			BalanceObservedAt: observedAt,
			Secrets:           domain.AppleStoreSecrets{DSID: dsid, PasswordToken: token, Cookies: slices.Clone(c.cookies)},
			FrameworkState:    &fwState,
		}, false, sends, finalEndpoint, nil
	}
}

func (c *StoreClient) captureStoreCookies(origin *url.URL, header http.Header) {
	for _, cookie := range storeResponseCookies(header) {
		cookie.Origin = origin.Scheme + "://" + origin.Host + origin.EscapedPath()
		if cookie.Domain != "" && origin.Hostname() != cookie.Domain && !strings.HasSuffix(origin.Hostname(), "."+cookie.Domain) {
			continue
		}
		c.cookies = slices.DeleteFunc(c.cookies, func(old domain.AppleStoreCookie) bool {
			oldOrigin, _ := url.Parse(old.Origin)
			if old.Origin == "" {
				oldOrigin = storeCookieOrigin()
			}
			return old.Name == cookie.Name && old.Domain == cookie.Domain && old.Path == cookie.Path && (cookie.Domain != "" || oldOrigin != nil && oldOrigin.Host == origin.Host)
		})
		if len(c.cookies) < 64 && (cookie.Expires.IsZero() || time.Now().Before(cookie.Expires)) {
			c.cookies = append(c.cookies, cookie)
		}
		c.http.Jar.SetCookies(origin, []*http.Cookie{{Name: cookie.Name, Value: cookie.Value, Domain: cookie.Domain, Path: cookie.Path, Secure: true, Expires: cookie.Expires}})
	}
}
