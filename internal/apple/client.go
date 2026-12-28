package apple

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptrace"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/publicsuffix"

	"icloud-api/internal/netproxy"
)

const (
	defaultTimeout          = 30 * time.Second
	defaultMaxResponseBytes = int64(8 << 20)
	userAgent               = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.6 Safari/605.1.15"
)

// Config controls request limits and permits transport/endpoint injection.
// Injected endpoints still have to be HTTPS URLs on the expected Apple hosts;
// tests can intercept those requests with Transport.
type Config struct {
	Endpoints             map[Region]Endpoints
	Transport             http.RoundTripper
	Timeout               time.Duration
	MaxResponseBytes      int64
	Random                io.Reader
	ClientBuildNumber     string
	ClientMasteringNumber string
}

// Client is safe for concurrent use. Every operation gets an isolated cookie
// jar so sessions for different Apple IDs never share authentication state.
type Client struct {
	endpoints             map[Region]Endpoints
	transport             http.RoundTripper
	baseTransport         *http.Transport
	customTransport       bool
	timeout               time.Duration
	maxResponseBytes      int64
	random                io.Reader
	randomMu              sync.Mutex
	clientBuildNumber     string
	clientMasteringNumber string
	proxyMu               sync.Mutex
	proxyTransports       map[string]*list.Element
	proxyTransportOrder   list.List
}

type accountTransport struct {
	key       string
	transport http.RoundTripper
}

func closeIdleRoundTripper(rt http.RoundTripper) {
	if closer, ok := rt.(interface{ CloseIdleConnections() }); ok && closer != nil {
		closer.CloseIdleConnections()
	}
}

// NewClient validates all security-sensitive configuration up front.
func NewClient(config Config) (*Client, error) {
	endpoints := make(map[Region]Endpoints, 2)
	for _, region := range []Region{RegionGlobal, RegionChina} {
		defaults, err := DefaultEndpoints(region)
		if err != nil {
			return nil, err
		}
		endpoints[region] = defaults
	}
	for region, configured := range config.Endpoints {
		if region == "" {
			region = RegionGlobal
		}
		if region != RegionGlobal && region != RegionChina {
			return nil, fmt.Errorf("%w: endpoint region %q", ErrInvalidConfig, region)
		}
		endpoints[region] = configured
	}
	for region, configured := range endpoints {
		if err := validateEndpoints(region, configured); err != nil {
			return nil, err
		}
	}

	timeout := config.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	if timeout < time.Second || timeout > 2*time.Minute {
		return nil, fmt.Errorf("%w: timeout must be between 1 second and 2 minutes", ErrInvalidConfig)
	}
	maxResponseBytes := config.MaxResponseBytes
	if maxResponseBytes == 0 {
		maxResponseBytes = defaultMaxResponseBytes
	}
	if maxResponseBytes < 1024 || maxResponseBytes > 64<<20 {
		return nil, fmt.Errorf("%w: response limit must be between 1 KiB and 64 MiB", ErrInvalidConfig)
	}
	transport := config.Transport
	var baseTransport *http.Transport
	if transport == nil {
		direct := http.DefaultTransport.(*http.Transport).Clone()
		direct.Proxy = nil
		hardenAppleHTTPTransport(direct)
		baseTransport = direct
		transport = netproxy.NewDirectAppleTransport(direct.Clone())
	} else if stdTransport, ok := transport.(*http.Transport); ok {
		cloned := stdTransport.Clone()
		baseTransport = cloned
		transport = netproxy.WrapAppleTransport(cloned.Clone(), cloned.DialContext)
	}
	randomSource := config.Random
	if randomSource == nil {
		randomSource = rand.Reader
	}
	build := strings.TrimSpace(config.ClientBuildNumber)
	if build == "" {
		build = defaultBuild
	}
	mastering := strings.TrimSpace(config.ClientMasteringNumber)
	if mastering == "" {
		mastering = defaultMastering
	}
	if !validBuildIdentifier(build) || !validBuildIdentifier(mastering) {
		return nil, fmt.Errorf("%w: invalid Apple build identifier", ErrInvalidConfig)
	}
	return &Client{
		endpoints:             endpoints,
		transport:             transport,
		baseTransport:         baseTransport,
		customTransport:       config.Transport != nil,
		timeout:               timeout,
		maxResponseBytes:      maxResponseBytes,
		random:                randomSource,
		clientBuildNumber:     build,
		clientMasteringNumber: mastering,
		proxyTransports:       make(map[string]*list.Element),
	}, nil
}

type proxyContextKey struct{}
type proxyAccountContextKey struct{}

// WithProxy binds Apple requests in ctx to an isolated proxy transport.
func WithProxy(ctx context.Context, config netproxy.Config) context.Context {
	return context.WithValue(ctx, proxyContextKey{}, config)
}

// WithAccount isolates HTTP connection pools per primary account even when no
// upstream proxy is configured, preventing HTTP/2 socket reuse across Apple IDs.
func WithAccount(ctx context.Context, accountID int64) context.Context {
	if accountID < 1 {
		return ctx
	}
	return context.WithValue(ctx, proxyAccountContextKey{}, accountID)
}

// WithAccountProxy keeps HTTP connection pools independent between accounts.
func WithAccountProxy(ctx context.Context, accountID int64, config netproxy.Config) context.Context {
	return context.WithValue(WithProxy(ctx, config), proxyAccountContextKey{}, accountID)
}

// EvictAccountTransports closes idle connections and removes cached transports
// associated with accountID (for example when proxy settings change).
func (c *Client) EvictAccountTransports(accountID int64) {
	if c == nil || accountID < 1 {
		return
	}
	prefix := fmt.Sprintf("acct:%d:", accountID)
	var retired []http.RoundTripper
	c.proxyMu.Lock()
	for key, element := range c.proxyTransports {
		if strings.HasPrefix(key, prefix) {
			retired = append(retired, c.removeTransportLocked(element))
		}
	}
	c.proxyMu.Unlock()
	for _, tr := range retired {
		closeIdleRoundTripper(tr)
	}
}

// EvictAllTransports closes idle connections and clears every cached HTTP
// transport (used when the process-wide fallback proxy changes at runtime).
func (c *Client) EvictAllTransports() {
	if c == nil {
		return
	}
	var retired []http.RoundTripper
	c.proxyMu.Lock()
	for _, element := range c.proxyTransports {
		retired = append(retired, c.removeTransportLocked(element))
	}
	c.proxyMu.Unlock()
	for _, tr := range retired {
		closeIdleRoundTripper(tr)
	}
	if c.transport != nil {
		closeIdleRoundTripper(c.transport)
	}
	if c.baseTransport != nil {
		closeIdleRoundTripper(c.baseTransport)
	}
}

// ProxyConfigFromContext returns the proxy configuration bound to ctx.
func ProxyConfigFromContext(ctx context.Context) (netproxy.Config, bool) {
	config, ok := ctx.Value(proxyContextKey{}).(netproxy.Config)
	return config, ok
}

func (c *Client) requestTransport(ctx context.Context) (http.RoundTripper, error) {
	config, hasProxy := ProxyConfigFromContext(ctx)
	accountID, _ := ctx.Value(proxyAccountContextKey{}).(int64)
	base := c.baseTransport
	if !hasProxy && !c.customTransport {
		if fallback := netproxy.DefaultEgress(); strings.TrimSpace(fallback.Endpoint) != "" {
			config = fallback
			hasProxy = true
		}
	}
	if !hasProxy && c.customTransport && (base == nil || accountID < 1) {
		return c.transport, nil
	}
	if accountID < 1 && !c.customTransport {
		// Without an explicit account scope, never reuse shared HTTP/2 or
		// keep-alive pools across unrelated Apple IDs.
		if hasProxy {
			transport, err := config.AppleHTTPTransport()
			if err != nil {
				return nil, fmt.Errorf("configure Apple proxy: %w", err)
			}
			return transport, nil
		}
		if base != nil {
			isolated := base.Clone()
			isolated.Proxy = nil
			isolated.DisableKeepAlives = true
			isolated.MaxIdleConns = -1
			hardenAppleHTTPTransport(isolated)
			return netproxy.NewDirectAppleTransport(isolated), nil
		}
		return c.transport, nil
	}
	if !hasProxy && base == nil {
		return c.transport, nil
	}
	key := fmt.Sprintf("acct:%d:direct", accountID)
	if hasProxy {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", accountID, config.Endpoint, config.Upstream)))
		key = fmt.Sprintf("acct:%d:%x", accountID, sum)
	}
	c.proxyMu.Lock()
	if element := c.proxyTransports[key]; element != nil {
		c.proxyTransportOrder.MoveToFront(element)
		c.proxyMu.Unlock()
		return element.Value.(accountTransport).transport, nil
	}
	var transport http.RoundTripper
	if hasProxy {
		var err error
		transport, err = config.AppleHTTPTransport()
		if err != nil {
			c.proxyMu.Unlock()
			return nil, fmt.Errorf("configure Apple proxy: %w", err)
		}
	} else {
		cloned := base.Clone()
		cloned.Proxy = nil
		if !c.customTransport {
			hardenAppleHTTPTransport(cloned)
		}
		transport = netproxy.NewDirectAppleTransport(cloned)
	}
	c.proxyTransports[key] = c.proxyTransportOrder.PushFront(accountTransport{key, transport})
	var retired http.RoundTripper
	if len(c.proxyTransports) > 256 {
		retired = c.removeTransportLocked(c.proxyTransportOrder.Back())
	}
	c.proxyMu.Unlock()
	if retired != nil {
		closeIdleRoundTripper(retired)
	}
	return transport, nil
}

func (c *Client) removeTransportLocked(element *list.Element) http.RoundTripper {
	entry := c.proxyTransportOrder.Remove(element).(accountTransport)
	delete(c.proxyTransports, entry.key)
	return entry.transport
}

// SignIn performs Apple's current SRP login flow. The returned bool reports
// whether a two-factor code is required. The password is used only for local
// proof generation and is never copied into Session.
func (c *Client) SignIn(ctx context.Context, appleID, password string, region Region, previous *Session) (result Session, needsTwoFactor bool, err error) {
	defer func() {
		password = ""
	}()
	result, needsTwoFactor, err = c.signInAttempt(ctx, appleID, password, region, previous)
	if err == nil || ctx.Err() != nil || previous == nil || (len(previous.Cookies) == 0 && strings.TrimSpace(previous.TrustToken) == "") {
		return result, needsTwoFactor, err
	}
	var upstream *Error
	if !errors.As(err, &upstream) || upstream == nil || upstream.RetryAfter > 0 ||
		isDeterministicBadCredentialsError(err) || IsRateLimited(err) || errors.Is(err, ErrTermsRequired) {
		return result, needsTwoFactor, err
	}
	exchangeRejected := upstream.Op == "exchange Apple session token" && upstream.StatusCode == http.StatusMisdirectedRequest
	if upstream.StatusCode != http.StatusBadRequest && !exchangeRejected {
		return result, needsTwoFactor, err
	}
	clean := Session{AppleID: previous.AppleID, Region: previous.Region, CountryCode: previous.CountryCode, ClientID: previous.ClientID}
	if _, setupRegion, ok := normalizeSetupServiceURL(previous.SetupServiceURL); ok && (previous.Region == "" || setupRegion == previous.Region) {
		clean.SetupServiceURL = previous.SetupServiceURL
	}
	if !exchangeRejected && len(previous.Cookies) > 0 && strings.TrimSpace(previous.TrustToken) != "" {
		clean.TrustToken = previous.TrustToken
	}
	return c.signInAttempt(ctx, appleID, password, region, &clean)
}

func (c *Client) signInAttempt(ctx context.Context, appleID, password string, region Region, previous *Session) (result Session, needsTwoFactor bool, err error) {
	if c == nil {
		return result, false, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	if region == "" {
		region = RegionGlobal
	}
	if _, ok := c.endpoints[region]; !ok {
		return result, false, fmt.Errorf("%w: unknown region %q", ErrInvalidConfig, region)
	}
	appleID = strings.ToLower(strings.TrimSpace(appleID))
	if appleID == "" || password == "" {
		return result, false, operationError("sign in", ErrAuthentication, 0, nil)
	}
	if previous != nil {
		result = *previous
		result.Cookies = append([]PersistentCookie(nil), previous.Cookies...)
		if result.AppleID != "" && !strings.EqualFold(strings.TrimSpace(result.AppleID), appleID) {
			return result, false, fmt.Errorf("%w: session identity mismatch", ErrInvalidSession)
		}
		if result.Region != "" {
			region = result.Region
		}
	}
	result.Region = region
	result.WebVerification = nil
	result.AppleID = appleID
	result.FrameID, err = c.newUUID()
	if err != nil {
		return result, false, operationError("sign in", ErrAuthentication, 0, err)
	}
	if result.ClientID == "" {
		result.ClientID, err = c.newUUID()
		if err != nil {
			return result, false, operationError("sign in", ErrAuthentication, 0, err)
		}
	}

	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, false, err
	}
	defer op.persist(&result)

	if err := op.authorize(ctx); err != nil {
		return result, false, err
	}
	status, completeBody, err := op.authenticateSRP(ctx, appleID, password)
	if err != nil {
		return result, false, err
	}
	switch status {
	case http.StatusConflict:
		if inlineLocale, ok := inlinePre2FATermsFromContext(ctx); ok && op.session.SessionToken != "" {
			savedSCNT := op.session.SCNT
			savedSessionID := op.session.SessionID
			savedSessionToken := op.session.SessionToken
			savedAuthAttrs := op.session.AuthAttributes
			_, _ = op.acceptPre2FATermsInCurrentSession(ctx, inlineLocale)
			op.session.SCNT = savedSCNT
			op.session.SessionID = savedSessionID
			op.session.SessionToken = savedSessionToken
			op.session.AuthAttributes = savedAuthAttrs
		}
		if err := op.prepareWebVerification(ctx, completeBody); err != nil {
			return result, false, err
		}
		return result, true, nil
	case http.StatusOK:
		account, err := op.accountLogin(ctx)
		if err != nil {
			return result, false, err
		}
		result.applyAccount(account)
		result.ValidatedAt = time.Now().UTC()
		needsTwoFactor = requiresTwoFactor(result)
		return result, needsTwoFactor, nil
	default:
		return result, false, operationError("complete SRP sign in", ErrInvalidResponse, status, nil)
	}
}

// RequestCode repeats the selected verification method, subject to its delay.
func (c *Client) RequestCode(ctx context.Context, session Session) (result Session, err error) {
	result = session
	result.WebVerification = cloneWebVerification(session.WebVerification)
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	defer op.persist(&result)
	method, phoneID := "device", int64(0)
	if session.WebVerification != nil {
		method, phoneID = session.WebVerification.Method, session.WebVerification.PhoneID
	}
	if trustedDeviceVerification(ctx) {
		method, phoneID = "device", 0
	}
	err = op.sendWebVerification(ctx, method, phoneID)
	return result, err
}

// VerifyCode verifies a trusted-device code, trusts the browser, and exchanges
// the IDMSA token for an iCloud web session.
func (c *Client) VerifyCode(ctx context.Context, session Session, code string) (result Session, err error) {
	result = session
	if trustedDeviceVerification(ctx) {
		result.WebVerification = trustedDeviceVerificationState(session.WebVerification)
	}
	if !validSecurityCode(code) {
		return result, operationError("verify two-factor code", ErrTwoFactorCode, 0, nil)
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	defer op.persist(&result)
	path := "/verify/trusteddevice/securitycode"
	payload := map[string]any{
		"securityCode": map[string]string{"code": code},
	}
	if verification := result.WebVerification; verification != nil && verification.Method == "sms" {
		phone, ok := verification.selectedPhone(verification.PhoneID)
		if !ok {
			return result, operationError("verify SMS code without delivery", ErrTwoFactorCode, 0, nil)
		}
		path = "/verify/phone/securitycode"
		payload["phoneNumber"] = phone.verificationPayload()
		payload["mode"] = "sms"
	}
	response, err := op.request(ctx, "verify two-factor code", http.MethodPost, op.endpoints.Auth+path, payload, op.authHeaders())
	if err != nil {
		return result, err
	}
	acceptedConflict := response.status == http.StatusConflict && response.header.Get("X-Apple-Session-Token") != ""
	if response.status == http.StatusPreconditionFailed {
		if !repairCodeWasAccepted(response) {
			if repairCodeWasRejected(response) {
				return result, &Error{
					Op:          "verify two-factor code",
					Kind:        ErrTwoFactorCode,
					StatusCode:  response.status,
					ServiceCode: responseServiceCode(response.body),
				}
			}
			return result, response.operationError(loginRepairDiagnostic(response, defaultWidgetKey), ErrTermsRequired, nil)
		}
		if err := op.repairPhoneRequirement(ctx, response); err != nil {
			return result, err
		}
	} else if response.status != http.StatusOK && response.status != http.StatusNoContent && !acceptedConflict {
		kind := ErrService
		if response.status == http.StatusBadRequest || response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == http.StatusConflict || response.status == http.StatusUnprocessableEntity {
			kind = ErrTwoFactorCode
		}
		return result, &Error{
			Op:          "verify two-factor code",
			Kind:        kind,
			StatusCode:  response.status,
			ServiceCode: responseServiceCode(response.body),
			Retryable:   response.status == http.StatusTooManyRequests || response.status >= 500,
			RetryAfter:  parseRetryAfter(response.header.Get("Retry-After"), time.Now()),
		}
	}
	if err := op.trust(ctx); err != nil {
		return result, err
	}
	account, err := op.accountLogin(ctx)
	if err != nil {
		return result, err
	}
	result.applyAccount(account)
	result.ValidatedAt = time.Now().UTC()
	if requiresTwoFactor(result) {
		return result, operationError("complete two-factor authentication", ErrTwoFactorCode, 0, nil)
	}
	result.WebVerification = nil
	return result, nil
}

// Validate checks a persisted web session, exchanging its trusted token once
// on HTTP 421 without triggering a fresh sign-in.
func (c *Client) Validate(ctx context.Context, session Session) (result Session, err error) {
	result = session
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	account, err := op.validate(ctx)
	op.persist(&result)
	var upstream *Error
	if errors.Is(err, ErrInvalidSession) && errors.As(err, &upstream) && upstream.StatusCode == http.StatusMisdirectedRequest && session.SessionToken != "" && !IsRateLimited(err) && !errors.Is(err, ErrTermsRequired) {
		// A rejected Web cookie does not prove the trusted session token expired.
		// Exchange that checkpoint once; never repeat SRP, 2FA or an HME mutation.
		checkpoint := session
		checkpoint.Region = result.Region
		if _, setupRegion, ok := normalizeSetupServiceURL(checkpoint.SetupServiceURL); ok && setupRegion != result.Region {
			checkpoint.SetupServiceURL = ""
		}
		checkpoint.CountryCode = result.CountryCode
		checkpoint.Account = result.Account
		recovery, recoveryErr := c.newOperationForContext(ctx, &checkpoint)
		if recoveryErr != nil {
			return session, recoveryErr
		}
		account, recoveryErr = recovery.accountLogin(ctx)
		if recoveryErr != nil {
			return session, recoveryErr
		}
		if string(account.DSInfo.DSID) == "" || session.DSID != "" && string(account.DSInfo.DSID) != session.DSID {
			return session, operationError("recover Apple session identity", ErrInvalidResponse, http.StatusOK, nil)
		}
		checkpoint.applyAccount(account)
		if requiresTwoFactor(checkpoint) {
			return session, operationError("recover Apple session trust", ErrInvalidSession, http.StatusOK, nil)
		}
		recovery.persist(&checkpoint)
		result = checkpoint
		err = nil
	}
	if err != nil {
		return result, err
	}
	result.applyAccount(account)
	result.ValidatedAt = time.Now().UTC()
	return result, nil
}

// ListAliases returns Apple's authoritative full Hide My Email list and the
// updated session (including any rotated cookies).
func (c *Client) ListAliases(ctx context.Context, session Session) (list ListResult, result Session, err error) {
	result = session
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return list, result, err
	}
	defer func() {
		if errors.Is(err, ErrHMEAuthentication) {
			// An unaccepted directory response must not replace a checkpoint
			// that was just authenticated by the account service.
			result = session
			return
		}
		op.persist(&result)
	}()
	if result.DSID == "" {
		return list, result, operationError("list Hide My Email aliases", ErrInvalidSession, 0, nil)
	}
	if result.PremiumMailSettingsURL == "" {
		return list, result, operationError("discover Hide My Email service", ErrHMEUnavailable, 0, nil)
	}
	requestURL, err := c.premiumMailSettingsRequestURL(result, "/v2/hme/list")
	if err != nil {
		return list, result, fmt.Errorf("%w: invalid premium mail service URL", ErrInvalidSession)
	}
	headers := op.serviceHeadersForURL(requestURL)
	headers.Set("Accept", "*/*")
	headers.Set("Content-Type", "text/plain")
	diagnostics := op.webSessionDiagnostics(requestURL)
	response, err := op.request(ctx, "list Hide My Email aliases", http.MethodGet, requestURL, nil, headers)
	if err != nil {
		return list, result, err
	}
	if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == 450 || response.status == http.StatusMisdirectedRequest {
		failure := response.operationError("list Hide My Email aliases", ErrHMEAuthentication, nil)
		failure.WebSession = &diagnostics
		return list, result, failure
	}
	if response.status == http.StatusPreconditionFailed {
		return list, result, responseError("list Hide My Email aliases", ErrTermsRequired, response)
	}
	if response.status < 200 || response.status >= 300 {
		return list, result, responseError("list Hide My Email aliases", ErrService, response)
	}
	var envelope struct {
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(response.body, &envelope); err != nil {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, err)
	}
	if !envelope.Success {
		return list, result, responseError("list Hide My Email aliases", ErrService, response)
	}
	if containsPaginationMarker(response.body) || containsPaginationMarker(envelope.Result) {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, errors.New("unexpected pagination marker"))
	}
	var resultFields map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Result, &resultFields); err != nil {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, err)
	}
	rawAliases, present := resultFields["hmeEmails"]
	trimmedAliases := bytes.TrimSpace(rawAliases)
	if !present || len(trimmedAliases) == 0 || trimmedAliases[0] != '[' {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, errors.New("hmeEmails must be an array"))
	}
	var rawAliasEntries []json.RawMessage
	if err := json.Unmarshal(rawAliases, &rawAliasEntries); err != nil {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, errors.New("hmeEmails must be an array"))
	}
	if err := validateListCounts(response.body, len(rawAliasEntries)); err != nil {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, err)
	}
	for index, rawAlias := range rawAliasEntries {
		if err := validateAliasFields(rawAlias); err != nil {
			return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, fmt.Errorf("hmeEmails[%d]: %w", index, err))
		}
	}
	if err := json.Unmarshal(envelope.Result, &list); err != nil {
		return list, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, err)
	}
	if list.Aliases == nil {
		list.Aliases = []Alias{}
	}
	seen := make(map[string]struct{}, len(list.Aliases))
	seenAnonymousIDs := make(map[string]struct{}, len(list.Aliases))
	for _, alias := range list.Aliases {
		address := strings.ToLower(strings.TrimSpace(alias.HME))
		if address == "" {
			return ListResult{}, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, errors.New("empty alias address"))
		}
		if _, duplicate := seen[address]; duplicate {
			return ListResult{}, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, errors.New("duplicate alias address"))
		}
		seen[address] = struct{}{}
		anonymousID := strings.ToLower(strings.TrimSpace(alias.AnonymousID))
		if anonymousID != "" {
			if _, duplicate := seenAnonymousIDs[anonymousID]; duplicate {
				return ListResult{}, result, response.operationError("decode Hide My Email list", ErrInvalidResponse, errors.New("duplicate anonymous ID"))
			}
			seenAnonymousIDs[anonymousID] = struct{}{}
		}
	}
	return list, result, nil
}

func (op *operation) webSessionDiagnostics(rawURL string) WebSessionDiagnostics {
	diagnostic := WebSessionDiagnostics{Region: op.session.Region, HMEActive: op.session.HideMyEmailActive, HMEAvailable: op.session.HideMyEmailFeatureAvailable}
	u, err := url.Parse(rawURL)
	if err != nil {
		return diagnostic
	}
	if strings.HasSuffix(u.Hostname(), ".icloud.com.cn") {
		diagnostic.ServiceRegion = RegionChina
	} else if strings.HasSuffix(u.Hostname(), ".icloud.com") {
		diagnostic.ServiceRegion = RegionGlobal
	}
	cookies := op.jar.Cookies(u)
	diagnostic.MatchingCookies = len(cookies)
	for _, cookie := range cookies {
		switch strings.ToUpper(cookie.Name) {
		case "X-APPLE-WEBAUTH-TOKEN":
			diagnostic.WebAuthPresent = cookie.Value != ""
		case "X-APPLE-WEBAUTH-USER":
			diagnostic.WebUserPresent = cookie.Value != ""
		}
	}
	return diagnostic
}

// UpdateForwardTo sets the account-wide Hide My Email forwarding target. The
// caller must verify the selected target with ListAliases before reserving an
// alias because a lost response can leave the mutation outcome uncertain.
func (c *Client) UpdateForwardTo(ctx context.Context, session Session, forwardToEmail string) (result Session, err error) {
	result = session
	forwardToEmail, err = normalizeHMEAddress(forwardToEmail)
	if err != nil {
		return result, operationError("update Hide My Email forwarding target", ErrInvalidConfig, 0,
			errors.New("invalid forwarding email address"))
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	defer op.persist(&result)
	if result.PremiumMailSettingsURL == "" || result.DSID == "" {
		return result, operationError("update Hide My Email forwarding target", ErrInvalidSession, 0, nil)
	}
	requestURL, err := c.premiumMailSettingsRequestURL(result, "/v1/hme/updateForwardTo")
	if err != nil {
		return result, fmt.Errorf("%w: invalid premium mail service URL", ErrInvalidSession)
	}
	response, err := op.request(
		ctx,
		"update Hide My Email forwarding target",
		http.MethodPost,
		requestURL,
		map[string]string{"forwardToEmail": forwardToEmail},
		op.serviceHeadersForURL(requestURL),
	)
	if err != nil {
		return result, err
	}
	if err := decodeHMEMutation("update Hide My Email forwarding target", response); err != nil {
		return result, err
	}
	return result, nil
}

// DeactivateAlias stops delivery to one Hide My Email address. Apple requires
// the opaque anonymous ID returned by ListAliases rather than the address.
func (c *Client) DeactivateAlias(ctx context.Context, session Session, anonymousID string) (Session, error) {
	return c.mutateAlias(ctx, session, anonymousID, "/v1/hme/deactivate", "deactivate Hide My Email alias")
}

// DeleteAlias permanently removes one deactivated Hide My Email address.
// Callers are responsible for deactivating active aliases first.
func (c *Client) DeleteAlias(ctx context.Context, session Session, anonymousID string) (Session, error) {
	return c.mutateAlias(ctx, session, anonymousID, "/v1/hme/delete", "delete Hide My Email alias")
}

func (c *Client) mutateAlias(
	ctx context.Context,
	session Session,
	anonymousID string,
	endpoint string,
	operation string,
) (result Session, err error) {
	result = session
	if !validHMEAnonymousID(anonymousID) {
		return result, operationError(operation, ErrInvalidConfig, 0,
			errors.New("invalid Hide My Email anonymous ID"))
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	defer op.persist(&result)
	if result.PremiumMailSettingsURL == "" || result.DSID == "" {
		return result, operationError(operation, ErrInvalidSession, 0, nil)
	}
	requestURL, err := c.premiumMailSettingsRequestURL(result, endpoint)
	if err != nil {
		return result, fmt.Errorf("%w: invalid premium mail service URL", ErrInvalidSession)
	}
	response, err := op.request(
		ctx,
		operation,
		http.MethodPost,
		requestURL,
		map[string]string{"anonymousId": anonymousID},
		op.serviceHeadersForURL(requestURL),
	)
	if err != nil {
		return result, nonRetryableAppleError(err)
	}
	if err := decodeHMEMutation(operation, response); err != nil {
		return result, nonRetryableAppleError(err)
	}
	return result, nil
}

// CreateAlias generates and reserves one new Hide My Email address. The
// reserve request is a remote side effect, so errors after it starts are
// deliberately marked non-retryable even when Apple returns a transient HTTP
// status or the response is lost. When the reserve outcome is ambiguous,
// created carries the generated address and requested metadata for read-only
// reconciliation by the caller.
func (c *Client) CreateAlias(ctx context.Context, session Session, label, note string) (created Alias, result Session, err error) {
	result = session
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return created, result, err
	}
	defer op.persist(&result)
	if result.PremiumMailSettingsURL == "" || result.DSID == "" {
		return created, result, operationError("create Hide My Email alias", ErrInvalidSession, 0, nil)
	}

	generateURL, err := c.premiumMailSettingsRequestURL(result, "/v1/hme/generate")
	if err != nil {
		return created, result, fmt.Errorf("%w: invalid premium mail service URL", ErrInvalidSession)
	}
	language := strings.ToLower(op.resolvedLanguageForContext(ctx))
	response, err := op.request(
		ctx,
		"generate Hide My Email alias",
		http.MethodPost,
		generateURL,
		map[string]string{"langCode": language},
		op.serviceHeadersForURL(generateURL),
	)
	if err != nil {
		return created, result, err
	}
	generatedResult, err := decodeHMEResult("generate Hide My Email alias", response)
	if err != nil {
		return created, result, err
	}
	candidate, err := decodeGeneratedHME(generatedResult)
	if err != nil {
		return created, result, response.operationError("decode generated Hide My Email alias", ErrInvalidResponse, err)
	}

	reserveURL, err := c.premiumMailSettingsRequestURL(result, "/v1/hme/reserve")
	if err != nil {
		return created, result, fmt.Errorf("%w: invalid premium mail service URL", ErrInvalidSession)
	}
	response, err = op.request(
		ctx,
		"reserve Hide My Email alias",
		http.MethodPost,
		reserveURL,
		map[string]string{"hme": candidate, "label": label, "note": note},
		op.serviceHeadersForURL(reserveURL),
	)
	if err != nil {
		err = nonRetryableAppleError(err)
		if uncertainReserveError(err) {
			return reserveCandidate(candidate, label, note), result, err
		}
		return Alias{}, result, err
	}
	reservedResult, err := decodeHMEResult("reserve Hide My Email alias", response)
	if err != nil {
		err = nonRetryableAppleError(err)
		if !responseExplicitlyFailed(response.body) && uncertainReserveError(err) {
			return reserveCandidate(candidate, label, note), result, err
		}
		return Alias{}, result, err
	}
	created, err = decodeReservedAlias(reservedResult, candidate)
	if err != nil {
		err = response.operationError("decode reserved Hide My Email alias", ErrInvalidResponse, err)
		return reserveCandidate(candidate, label, note), result, nonRetryableAppleError(err)
	}
	return created, result, nil
}

func reserveCandidate(hme, label, note string) Alias {
	return Alias{HME: hme, Label: label, Note: note}
}

func uncertainReserveError(err error) bool {
	var typed *Error
	if !errors.As(err, &typed) {
		return false
	}
	if typed.StatusCode == 0 {
		return errors.Is(typed, ErrService) && typed.Err != nil
	}
	return (typed.StatusCode > 0 && typed.StatusCode < 200) ||
		typed.StatusCode >= 300 && typed.StatusCode < 400 ||
		typed.StatusCode >= 500 ||
		(typed.StatusCode >= 200 && typed.StatusCode < 300 &&
			(errors.Is(typed, ErrInvalidResponse) || errors.Is(typed, ErrResponseTooLarge)))
}

func responseExplicitlyFailed(body []byte) bool {
	var envelope struct {
		Success *bool `json:"success"`
	}
	return json.Unmarshal(body, &envelope) == nil && envelope.Success != nil && !*envelope.Success
}

func (c *Client) premiumMailSettingsRequestURL(session Session, endpoint string) (string, error) {
	base, err := url.Parse(session.PremiumMailSettingsURL)
	if err != nil || !validICloudServiceURL(base) {
		return "", errors.New("invalid premium mail service URL")
	}
	base.Path = strings.TrimRight(base.Path, "/") + endpoint
	query := base.Query()
	query.Set("clientBuildNumber", c.clientBuildNumber)
	query.Set("clientMasteringNumber", c.clientMasteringNumber)
	query.Set("clientId", session.ClientID)
	query.Set("dsid", session.DSID)
	base.RawQuery = query.Encode()
	return base.String(), nil
}

func isHMEAuthFailureBody(body []byte) bool {
	if code := strings.TrimSpace(responseServiceCode(body)); code != "" {
		switch strings.ToUpper(code) {
		case "401", "403", "421", "UNAUTHORIZED", "UNAUTHENTICATED":
			return true
		}
	}
	var doc struct {
		ErrorCode json.RawMessage `json:"errorCode"`
		Code      json.RawMessage `json:"code"`
		Error     *struct {
			ErrorCode json.RawMessage `json:"errorCode"`
			Code      json.RawMessage `json:"code"`
			Reason    json.RawMessage `json:"reason"`
		} `json:"error"`
		ServiceErrors []struct {
			Code json.RawMessage `json:"code"`
		} `json:"serviceErrors"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return false
	}
	candidates := []json.RawMessage{doc.ErrorCode, doc.Code}
	if doc.Error != nil {
		candidates = append(candidates, doc.Error.ErrorCode, doc.Error.Code, doc.Error.Reason)
	}
	for _, item := range doc.ServiceErrors {
		candidates = append(candidates, item.Code)
	}
	for _, raw := range candidates {
		switch strings.ToUpper(strings.TrimSpace(serviceCodeValue(raw))) {
		case "401", "403", "421", "UNAUTHORIZED", "UNAUTHENTICATED":
			return true
		}
	}
	return false
}

func decodeHMEResult(operation string, response responseData) (json.RawMessage, error) {
	if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == http.StatusMisdirectedRequest || response.status == 450 {
		return nil, responseError(operation, ErrInvalidSession, response)
	}
	if response.status == http.StatusPreconditionFailed {
		return nil, responseError(operation, ErrTermsRequired, response)
	}
	if response.status < 200 || response.status >= 300 {
		return nil, responseError(operation, ErrService, response)
	}
	var envelope struct {
		Success *bool           `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(response.body, &envelope); err != nil {
		return nil, response.operationError("decode "+operation, ErrInvalidResponse, err)
	}
	if envelope.Success == nil {
		return nil, response.operationError("decode "+operation, ErrInvalidResponse, errors.New("success must be a boolean"))
	}
	if !*envelope.Success {
		if isHMEAuthFailureBody(response.body) {
			return nil, responseError(operation, ErrInvalidSession, response)
		}
		return nil, responseError(operation, ErrService, response)
	}
	trimmed := bytes.TrimSpace(envelope.Result)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, response.operationError("decode "+operation, ErrInvalidResponse, errors.New("result is required"))
	}
	return envelope.Result, nil
}

func decodeHMEMutation(operation string, response responseData) error {
	if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == http.StatusMisdirectedRequest || response.status == 450 {
		return responseError(operation, ErrInvalidSession, response)
	}
	if response.status == http.StatusPreconditionFailed {
		return responseError(operation, ErrTermsRequired, response)
	}
	if response.status < 200 || response.status >= 300 {
		return responseError(operation, ErrService, response)
	}
	var envelope struct {
		Success *bool `json:"success"`
	}
	if err := json.Unmarshal(response.body, &envelope); err != nil {
		return response.operationError("decode "+operation, ErrInvalidResponse, err)
	}
	if envelope.Success == nil {
		return response.operationError("decode "+operation, ErrInvalidResponse,
			errors.New("success must be a boolean"))
	}
	if !*envelope.Success {
		if isHMEAuthFailureBody(response.body) {
			return responseError(operation, ErrInvalidSession, response)
		}
		return responseError(operation, ErrService, response)
	}
	return nil
}

func decodeGeneratedHME(result json.RawMessage) (string, error) {
	fields, err := decodeJSONObject(result, "generate result")
	if err != nil {
		return "", err
	}
	rawHME, present := fields["hme"]
	if !present {
		return "", errors.New("generate result.hme is required")
	}
	trimmed := bytes.TrimSpace(rawHME)
	if len(trimmed) == 0 {
		return "", errors.New("generate result.hme is required")
	}
	if trimmed[0] == '{' {
		nested, err := decodeJSONObject(rawHME, "generate result.hme")
		if err != nil {
			return "", err
		}
		rawHME, present = nested["hme"]
		if !present {
			return "", errors.New("generate result.hme.hme is required")
		}
	}
	address, err := decodeJSONString(rawHME, "generate result.hme")
	if err != nil {
		return "", err
	}
	if _, err := normalizeHMEAddress(address); err != nil {
		return "", fmt.Errorf("generate result.hme: %w", err)
	}
	return strings.TrimSpace(address), nil
}

func decodeReservedAlias(result json.RawMessage, candidate string) (Alias, error) {
	fields, err := decodeJSONObject(result, "reserve result")
	if err != nil {
		return Alias{}, err
	}
	rawAlias, present := fields["hme"]
	if !present {
		return Alias{}, errors.New("reserve result.hme is required")
	}
	aliasFields, err := decodeJSONObject(rawAlias, "reserve result.hme")
	if err != nil {
		return Alias{}, err
	}
	rawAddress, present := aliasFields["hme"]
	if !present {
		return Alias{}, errors.New("reserve result.hme.hme is required")
	}
	address, err := decodeJSONString(rawAddress, "reserve result.hme.hme")
	if err != nil {
		return Alias{}, err
	}
	normalizedAddress, err := normalizeHMEAddress(address)
	if err != nil {
		return Alias{}, fmt.Errorf("reserve result.hme.hme: %w", err)
	}
	normalizedCandidate, err := normalizeHMEAddress(candidate)
	if err != nil {
		return Alias{}, fmt.Errorf("generated candidate: %w", err)
	}
	if normalizedAddress != normalizedCandidate {
		return Alias{}, errors.New("reserved Hide My Email alias does not match generated candidate")
	}
	var reserved Alias
	if err := json.Unmarshal(rawAlias, &reserved); err != nil {
		return Alias{}, fmt.Errorf("decode reserve result.hme: %w", err)
	}
	// encoding/json matches struct fields case-insensitively. Pin the address to
	// the exact lower-case JSON member validated above so a second HME variant
	// cannot overwrite it after the candidate comparison.
	reserved.HME = strings.TrimSpace(address)
	// A successful reserve response is not guaranteed to repeat every field
	// returned by the authoritative list endpoint. In particular, Apple may
	// omit isActive; reserve success itself means the new alias is active. Keep
	// an explicit false value intact so callers can still reject contradictory
	// responses.
	if _, present := aliasFields["isActive"]; !present {
		reserved.IsActive = true
	}
	return reserved, nil
}

func decodeJSONObject(raw json.RawMessage, name string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%s must be an object", name)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%s must be an object: %w", name, err)
	}
	if fields == nil {
		return nil, fmt.Errorf("%s must be an object", name)
	}
	return fields, nil
}

func decodeJSONString(raw json.RawMessage, name string) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("%s must be a string", name)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	return value, nil
}

func normalizeHMEAddress(value string) (string, error) {
	value = strings.TrimSpace(value)
	parsed, err := mail.ParseAddress(value)
	if value == "" || err != nil || parsed.Name != "" || !strings.EqualFold(strings.TrimSpace(parsed.Address), value) {
		return "", errors.New("must be a valid email address")
	}
	return strings.ToLower(value), nil
}

func nonRetryableAppleError(err error) error {
	var typed *Error
	if !errors.As(err, &typed) || typed == nil {
		return err
	}
	// Preserve all metadata, including RetryAfter; the hint does not authorize
	// automatic replay of a mutation whose outcome may be uncertain.
	copy := *typed
	copy.Retryable = false
	return &copy
}

type operation struct {
	mu          sync.Mutex
	owner       *Client
	session     *Session
	jar         *PersistentJar
	http        *http.Client
	endpoints   Endpoints
	deviceModel string
	hcBits      int
	hcChallenge string
}

type responseData struct {
	status int
	header http.Header
	body   []byte
}

func (response responseData) operationError(operation string, kind error, cause error) *Error {
	err := operationError(operation, kind, response.status, cause)
	err.ServiceCode = responseServiceCode(response.body)
	if isAccountLockedServiceCode(err.ServiceCode) {
		err.Kind = ErrAccountLocked
		err.Retryable = false
	} else if err.ServiceCode == "-20283" {
		err.Kind = ErrSignInRestricted
		err.Retryable = false
	} else if IsNonRetryableServiceCode(err.ServiceCode) {
		err.Retryable = false
	}
	err.RetryAfter = parseRetryAfter(response.header.Get("Retry-After"), time.Now())
	return err
}

func (c *Client) newOperation(session *Session) (*operation, error) {
	if c == nil || session == nil {
		return nil, fmt.Errorf("%w: nil client or session", ErrInvalidConfig)
	}
	region := session.Region
	if region == "" {
		region = RegionGlobal
		session.Region = region
	}
	endpoints, ok := c.endpoints[region]
	if !ok {
		return nil, fmt.Errorf("%w: unknown session region %q", ErrInvalidSession, region)
	}
	for _, cookie := range session.Cookies {
		if !isAppleDomain(strings.TrimPrefix(cookie.Domain, ".")) {
			return nil, fmt.Errorf("%w: non-Apple cookie domain", ErrInvalidSession)
		}
	}
	jar, err := NewPersistentJar(session.Cookies)
	if err != nil {
		return nil, err
	}
	op := &operation{owner: c, session: session, jar: jar, endpoints: endpoints}
	op.http = &http.Client{
		Transport: c.transport,
		Jar:       jar,
		Timeout:   c.timeout,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) > 0 && strings.HasPrefix(via[0].URL.Path, "/setup/ws/1/") {
				return http.ErrUseLastResponse
			}
			if len(via) >= 5 {
				return errors.New("too many Apple redirects")
			}
			if !validAppleURL(request.URL) {
				return errors.New("Apple redirect left the allowed HTTPS domains")
			}
			if len(via) > 0 && !strings.EqualFold(request.URL.Host, via[len(via)-1].URL.Host) {
				for _, sensitive := range []string{
					"scnt",
					"X-Apple-ID-Session-Id",
					"X-Apple-Session-Token",
					"X-Apple-OAuth-Context",
					"X-Apple-Repair-Session-Token",
					"Authorization",
				} {
					request.Header.Del(sensitive)
				}
			}
			return nil
		},
	}
	return op, nil
}

func (c *Client) newOperationForContext(ctx context.Context, session *Session) (*operation, error) {
	op, err := c.newOperation(session)
	if err != nil {
		return nil, err
	}
	transport, err := c.requestTransport(ctx)
	if err != nil {
		return nil, err
	}
	op.http.Transport = transport
	op.deviceModel = AccountDeviceModelFromContext(ctx)
	return op, nil
}

func (op *operation) persist(session *Session) {
	op.mu.Lock()
	defer op.mu.Unlock()
	session.Cookies = op.jar.Export()
}

func (op *operation) authorize(ctx context.Context) error {
	frame := "auth-" + op.session.FrameID
	u, _ := url.Parse(op.endpoints.Auth + "/authorize/signin")
	query := u.Query()
	query.Set("frame_id", frame)
	authLang := strings.ReplaceAll(op.resolvedLanguageForContext(ctx), "-", "_")
	query.Set("language", authLang)
	query.Set("skVersion", "7")
	query.Set("iframeId", frame)
	query.Set("client_id", defaultWidgetKey)
	query.Set("redirect_uri", op.endpoints.Home)
	query.Set("response_type", "code")
	query.Set("response_mode", "web_message")
	query.Set("state", frame)
	query.Set("authVersion", "latest")
	u.RawQuery = query.Encode()
	headers := op.authHeaders()
	headers.Set("Accept", "text/html,application/xhtml+xml")
	headers.Del("Content-Type")
	headers.Del("Origin")
	headers.Del("X-Requested-With")
	headers.Set("Referer", op.endpoints.Home+"/")
	headers.Set("Sec-Fetch-Dest", "iframe")
	headers.Set("Sec-Fetch-Mode", "navigate")
	headers.Set("Sec-Fetch-Site", computeSecFetchSite(op.endpoints.Home+"/", u.String()))
	response, err := op.request(ctx, "initialize sign in", http.MethodGet, u.String(), nil, headers)
	if err != nil {
		return err
	}
	if response.status != http.StatusOK {
		return response.operationError("initialize sign in", ErrAuthentication, nil)
	}
	op.captureHashcash(response.header)
	return nil
}

func (op *operation) captureHashcash(header http.Header) {
	if header == nil {
		return
	}
	bits, err := strconv.Atoi(strings.TrimSpace(header.Get("X-Apple-HC-Bits")))
	challenge := strings.TrimSpace(header.Get("X-Apple-HC-Challenge"))
	op.mu.Lock()
	defer op.mu.Unlock()
	if err == nil && bits > 0 {
		op.hcBits = bits
	}
	if challenge != "" {
		op.hcChallenge = challenge
	}
}

func (op *operation) authenticateSRP(ctx context.Context, appleID, password string) (int, []byte, error) {
	if err := op.federate(ctx, appleID); err != nil {
		return 0, nil, err
	}
	secret := make([]byte, 32)
	if err := op.owner.readRandom(secret); err != nil {
		return 0, nil, operationError("initialize SRP", ErrAuthentication, 0, err)
	}
	srp, err := newSRPClient(bytes.NewReader(secret))
	if err != nil {
		return 0, nil, operationError("initialize SRP", ErrAuthentication, 0, err)
	}
	challenge, err := op.srpInit(ctx, appleID, srp.publicKey())
	if err != nil {
		return 0, nil, err
	}
	passwordKey, err := deriveApplePassword(password, challenge.salt, challenge.iterations, challenge.protocol)
	if err != nil {
		return 0, nil, operationError("derive SRP proof", ErrInvalidResponse, 0, err)
	}
	if err := srp.processChallenge([]byte(appleID), passwordKey, challenge.salt, challenge.serverPublic); err != nil {
		return 0, nil, operationError("derive SRP proof", ErrInvalidResponse, 0, err)
	}
	return op.srpComplete(ctx, appleID, challenge.challenge, srp.m1, srp.m2)
}

func (op *operation) federate(ctx context.Context, appleID string) error {
	response, err := op.request(ctx, "federate Apple ID", http.MethodPost, op.endpoints.Auth+"/federate?isRememberMeEnabled=true", map[string]any{
		"accountName": appleID,
		"rememberMe":  true,
	}, op.authHeaders())
	if err != nil {
		return err
	}
	if response.status != http.StatusOK {
		kind := ErrService
		if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden {
			kind = ErrAuthentication
		}
		return response.operationError("federate Apple ID", kind, nil)
	}
	return nil
}

type srpChallenge struct {
	salt         []byte
	serverPublic []byte
	challenge    string
	iterations   int
	protocol     string
}

func (op *operation) srpInit(ctx context.Context, appleID string, public []byte) (srpChallenge, error) {
	response, err := op.request(ctx, "initialize SRP", http.MethodPost, op.endpoints.Auth+"/signin/init", map[string]any{
		"a":           base64.StdEncoding.EncodeToString(public),
		"accountName": appleID,
		"protocols":   []string{"s2k", "s2k_fo"},
	}, op.authHeaders())
	if err != nil {
		return srpChallenge{}, err
	}
	if response.status != http.StatusOK {
		kind := ErrService
		if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden {
			kind = ErrAuthentication
		}
		return srpChallenge{}, response.operationError("initialize SRP", kind, nil)
	}
	op.captureHashcash(response.header)
	var body struct {
		Salt      string `json:"salt"`
		B         string `json:"b"`
		C         string `json:"c"`
		Iteration int    `json:"iteration"`
		Protocol  string `json:"protocol"`
	}
	if err := json.Unmarshal(response.body, &body); err != nil {
		return srpChallenge{}, response.operationError("decode SRP challenge", ErrInvalidResponse, err)
	}
	salt, err := base64.StdEncoding.Strict().DecodeString(body.Salt)
	if err != nil || len(salt) == 0 || len(salt) > 1024 {
		return srpChallenge{}, response.operationError("decode SRP salt", ErrInvalidResponse, err)
	}
	serverPublic, err := base64.StdEncoding.Strict().DecodeString(body.B)
	if err != nil || len(serverPublic) == 0 || len(serverPublic) > appleSRPSize {
		return srpChallenge{}, response.operationError("decode SRP public value", ErrInvalidResponse, err)
	}
	if body.C == "" {
		return srpChallenge{}, response.operationError("decode SRP challenge", ErrInvalidResponse, nil)
	}
	return srpChallenge{salt: salt, serverPublic: serverPublic, challenge: body.C, iterations: body.Iteration, protocol: body.Protocol}, nil
}

func (op *operation) srpComplete(ctx context.Context, appleID, challenge string, m1, m2 []byte) (int, []byte, error) {
	trustTokens := []string{}
	if op.session.TrustToken != "" {
		trustTokens = append(trustTokens, op.session.TrustToken)
	}
	headers := op.authHeaders()
	op.mu.Lock()
	hcBits, hcChallenge := op.hcBits, op.hcChallenge
	op.mu.Unlock()
	if hcBits > 0 && hcChallenge != "" {
		hc, err := accountHashcash(ctx, hcBits, hcChallenge)
		if err != nil {
			return 0, nil, err
		}
		headers.Set("X-Apple-HC", hc)
	}
	response, err := op.request(ctx, "complete SRP sign in", http.MethodPost, op.endpoints.Auth+"/signin/complete?isRememberMeEnabled=true", map[string]any{
		"accountName": appleID,
		"c":           challenge,
		"m1":          base64.StdEncoding.EncodeToString(m1),
		"m2":          base64.StdEncoding.EncodeToString(m2),
		"rememberMe":  true,
		"trustTokens": trustTokens,
	}, headers)
	if err != nil {
		return 0, nil, err
	}
	if securityQuestionsRequired(response.status, response.body) {
		return 0, nil, ErrSecurityQuestionsPaused
	}
	switch response.status {
	case http.StatusOK, http.StatusConflict:
		return response.status, response.body, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return 0, nil, response.operationError("complete SRP sign in", ErrAuthentication, nil)
	case http.StatusPreconditionFailed:
		if err := op.repairPhoneRequirement(ctx, response); err != nil {
			return 0, nil, err
		}
		if err := op.trust(ctx); err != nil {
			return 0, nil, err
		}
		return http.StatusOK, response.body, nil
	default:
		return 0, nil, response.operationError("complete SRP sign in", ErrService, nil)
	}
}

func (op *operation) trust(ctx context.Context) error {
	response, err := op.request(ctx, "trust Apple session", http.MethodGet, op.endpoints.Auth+"/2sv/trust", nil, op.authHeaders())
	if err != nil {
		return err
	}
	if response.status != http.StatusOK && response.status != http.StatusNoContent {
		return response.operationError("trust Apple session", ErrService, nil)
	}
	return nil
}

func (response responseData) hasSetupRepairCookie(targetURL string) bool {
	const name = "X-APPLE-WEBAUTH-REPAIR"
	var repair []*http.Cookie
	for _, cookie := range (&http.Response{Header: response.header}).Cookies() {
		if strings.EqualFold(cookie.Name, name) {
			cookie.Name = name
			repair = append(repair, cookie)
		}
	}
	if len(repair) == 0 {
		return false
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return false
	}
	// Apply expiry, domain, path and deletion rules to this response alone.
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	jar.SetCookies(u, repair)
	for _, cookie := range jar.Cookies(u) {
		switch strings.ToLower(strings.TrimSpace(cookie.Value)) {
		case "", "deleted", "expired", "null":
			continue
		}
		return true
	}
	return false
}

func (op *operation) pendingSetupAction(response responseData, targetURL, opName string) *Error {
	ok := response.status >= 200 && response.status < 300
	if !ok && response.status != http.StatusConflict && response.status != http.StatusPreconditionFailed && response.status != http.StatusMisdirectedRequest {
		return nil
	}
	var flags struct {
		Success                   *bool `json:"success"`
		ShowGCBDTermsNotification bool  `json:"showGCBDTermsNotification"`
		ShowGCBDPrivacyNotice     bool  `json:"showGcbdPrivacyNotice"`
		ShowApplePrivacyNotice    bool  `json:"showApplePrivacyNotice"`
	}
	if len(bytes.TrimSpace(response.body)) != 0 && json.Unmarshal(response.body, &flags) != nil {
		return nil
	}
	failure := response.accountActionError(opName)
	notice := flags.ShowGCBDTermsNotification || flags.ShowGCBDPrivacyNotice || flags.ShowApplePrivacyNotice
	repair := response.hasSetupRepairCookie(targetURL)
	if failure == nil {
		if !notice && !repair {
			return nil
		}
		if code := responseServiceCode(response.body); code != "" && code != "0" && code != "TERMS_REQUIRED" {
			return response.operationError(opName, ErrService, nil)
		}
		if ok && !notice && flags.Success != nil && !*flags.Success {
			return response.operationError(opName, ErrService, nil)
		}
		failure = response.operationError(opName, ErrTermsRequired, nil)
		switch {
		case flags.ShowGCBDTermsNotification:
			failure.AccountAction = &AccountActionDiagnostics{Reason: "terms_update"}
		case notice:
			failure.AccountAction = &AccountActionDiagnostics{Reason: "terms_notice"}
		default:
			failure.AccountAction = &AccountActionDiagnostics{Reason: "repair_cookie"}
		}
	}
	if !errors.Is(failure, ErrTermsRequired) {
		return failure
	}
	op.session.applyPendingAccountMetadata(response.body, targetURL)
	if flags.ShowGCBDTermsNotification {
		op.session.ShowGCBDPrivacyNotice = true
	}
	if notice || repair {
		op.session.TermsUpdateNeeded = true
	}
	if repair {
		op.session.RepairNeeded = true
	}
	return failure
}

func (op *operation) seedWebClientCookies(targetURL, dsid string) {
	if op == nil || op.jar == nil {
		return
	}
	home := strings.TrimSpace(op.serviceHomeOriginForURL(targetURL))
	if home == "" {
		return
	}
	u, err := url.Parse(home)
	if err != nil || u.Hostname() == "" {
		return
	}
	cookieDomain := "icloud.com"
	if strings.HasSuffix(strings.ToLower(u.Hostname()), ".icloud.com.cn") || strings.EqualFold(u.Hostname(), "icloud.com.cn") {
		cookieDomain = "icloud.com.cn"
	}
	hasGroup := false
	for _, ck := range op.jar.Cookies(u) {
		if ck.Name == "x-apple-group" && ck.Value != "" {
			hasGroup = true
			break
		}
	}
	var toSet []*http.Cookie
	if !hasGroup {
		toSet = append(toSet, &http.Cookie{
			Name:   "x-apple-group",
			Value:  "false",
			Domain: cookieDomain,
			Path:   "/",
			Secure: true,
		})
	}
	if trimmedDSID := strings.TrimSpace(dsid); trimmedDSID != "" {
		sum := sha1.Sum([]byte(trimmedDSID + "2"))
		webID := strings.ToUpper(hex.EncodeToString(sum[:]))
		toSet = append(toSet, &http.Cookie{
			Name:   "X-APPLE-WEB-ID",
			Value:  webID,
			Domain: cookieDomain,
			Path:   "/",
			Secure: true,
		})
	}
	if len(toSet) > 0 {
		op.jar.SetCookies(u, toSet)
	}
}

func (op *operation) requestSetupAction(
	ctx context.Context,
	opName string,
	baseSetup string,
	action string,
	query url.Values,
	checkAccountAction bool,
	makeBody func() ([]byte, error),
) (responseData, string, error) {
	targetURL := op.setupActionURL(baseSetup, action, query)
	seen := map[string]bool{targetURL: true}
	for attempt := 0; ; attempt++ {
		var body []byte
		if makeBody != nil {
			var err error
			body, err = makeBody()
			if err != nil {
				return responseData{}, targetURL, operationError(opName, ErrInvalidConfig, 0, err)
			}
		}
		op.seedWebClientCookies(targetURL, op.session.DSID)
		headers := op.serviceHeadersForURL(targetURL)
		headers.Set("Accept", "*/*")
		if len(body) > 0 {
			headers.Set("Content-Type", "text/plain;charset=UTF-8")
		} else {
			headers.Del("Content-Type")
		}
		response, err := op.requestRaw(ctx, opName, http.MethodPost, targetURL, body, headers)
		if err != nil {
			return responseData{}, targetURL, err
		}
		if checkAccountAction {
			if failure := op.pendingSetupAction(response, targetURL, opName); failure != nil {
				return response, targetURL, failure
			}
		}
		if attempt < maxSetupRedirects {
			if nextURL, ok := op.nextSetupRedirectURL(response, action, query, seen); ok {
				seen[nextURL] = true
				targetURL = nextURL
				continue
			}
		}
		return response, targetURL, nil
	}
}

// Only classify the final setup response, after account actions and redirects.
func isSetupSessionExpiredStatus(r responseData) bool {
	switch r.status {
	case http.StatusUnauthorized, http.StatusForbidden, 450:
		return true
	case http.StatusMisdirectedRequest:
		return parseRetryAfter(r.header.Get("Retry-After"), time.Now()) <= 0
	default:
		return false
	}
}

func (op *operation) accountLogin(ctx context.Context) (accountResponse, error) {
	if op.session.SessionToken == "" {
		return accountResponse{}, operationError("exchange Apple session token", ErrInvalidSession, 0, nil)
	}
	op.resolveSetupRegion()
	q := op.setupQuery()
	if reqID, err := op.owner.newUUID(); err == nil && reqID != "" {
		q.Set("requestId", reqID)
	}
	response, targetURL, err := op.requestSetupAction(ctx, "exchange Apple session token", op.endpoints.Setup, "accountLogin", q, true, func() ([]byte, error) {
		payload := map[string]any{
			"accountCountryCode": op.session.CountryCode,
			"dsWebAuthToken":     op.session.SessionToken,
			"extended_login":     false,
		}
		if op.session.TrustToken != "" {
			payload["trustToken"] = op.session.TrustToken
		}
		return json.Marshal(payload)
	})
	if err != nil {
		return accountResponse{}, err
	}
	if isSetupSessionExpiredStatus(response) {
		return accountResponse{}, response.operationError("exchange Apple session token", ErrInvalidSession, nil)
	}
	if response.status < 200 || response.status >= 300 {
		return accountResponse{}, response.operationError("exchange Apple session token", ErrService, nil)
	}
	account, err := decodeAccountResponse(response.body)
	if err != nil {
		return accountResponse{}, response.operationError("decode Apple account", ErrInvalidResponse, err)
	}
	account.setupOrigin = setupOriginFromURL(targetURL)
	op.seedWebClientCookies(targetURL, string(account.DSInfo.DSID))
	return account, nil
}

func (op *operation) validate(ctx context.Context) (accountResponse, error) {
	op.resolveSetupRegion()
	q := op.setupQuery()
	if reqID, err := op.owner.newUUID(); err == nil && reqID != "" {
		q.Set("requestId", reqID)
	}
	response, targetURL, err := op.requestSetupAction(ctx, "validate Apple session", op.endpoints.Setup, "validate", q, true, nil)
	if err != nil {
		return accountResponse{}, err
	}
	if isSetupSessionExpiredStatus(response) {
		return accountResponse{}, response.operationError("validate Apple session", ErrInvalidSession, nil)
	}
	if response.status < 200 || response.status >= 300 {
		return accountResponse{}, response.operationError("validate Apple session", ErrService, nil)
	}
	account, err := decodeAccountResponse(response.body)
	if err != nil {
		return accountResponse{}, response.operationError("decode Apple session", ErrInvalidResponse, err)
	}
	if account.Success != nil && !*account.Success && string(account.DSInfo.DSID) == "" {
		return accountResponse{}, response.operationError("validate Apple session", ErrInvalidSession, nil)
	}
	account.setupOrigin = setupOriginFromURL(targetURL)
	op.seedWebClientCookies(targetURL, string(account.DSInfo.DSID))
	return account, nil
}

func (op *operation) regionLocale() (acceptLang, fdLang, fdTZ string) {
	op.mu.Lock()
	region := RegionGlobal
	country := ""
	if op.session != nil {
		region = op.session.Region
		country = op.session.CountryCode
	}
	op.mu.Unlock()
	profile := LocaleProfileForCountry(country, region)
	return profile.AcceptLanguage, profile.Language, profile.GMTOffset
}

func (op *operation) sessionCountryCode() string {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.session == nil {
		return ""
	}
	return op.session.CountryCode
}

func (op *operation) sessionRegion() Region {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.session == nil {
		return RegionGlobal
	}
	return op.session.Region
}

func (op *operation) resolvedLanguageForContext(ctx context.Context) string {
	persona := accountPersonaFromContextForSession(ctx, op.sessionRegion(), op.sessionCountryCode())
	lang, _ := persona.locale()
	if strings.TrimSpace(lang) != "" {
		return lang
	}
	return LocaleProfileForCountry(op.sessionCountryCode(), op.sessionRegion()).Language
}

func (op *operation) fingerprintSeed() string {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.session == nil {
		return ""
	}
	for _, candidate := range []string{op.session.ClientID, op.session.DSID, op.session.AppleID} {
		if s := strings.TrimSpace(candidate); s != "" {
			return s
		}
	}
	return ""
}

func applyAccountFDClientInfo(headers http.Header, persona AccountPersona, seed, model string, now time.Time) {
	if headers.Get("X-Apple-I-FD-Client-Info") == "" {
		return
	}
	language, location := persona.locale()
	ua := strings.TrimSpace(persona.UserAgent)
	if ua == "" || strings.IndexFunc(ua, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		ua = userAgent
	}
	localNow := now.In(location)
	_, offset := localNow.Zone()
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	fd, _ := json.Marshal(map[string]string{
		"U": ua,
		"L": language,
		"Z": fmt.Sprintf("GMT%s%02d:%02d", sign, offset/3600, offset%3600/60),
		"V": "1.1",
		"F": accountFingerprintFor(localNow, AccountFingerprintInput{
			Seed:      seed,
			UserAgent: ua,
			Locale:    language,
			Timezone:  location.String(),
			Model:     model,
		}),
	})
	headers.Set("X-Apple-I-FD-Client-Info", string(fd))
}

func (op *operation) authHeaders() http.Header {
	op.mu.Lock()
	frameID := op.session.FrameID
	region := op.session.Region
	country := op.session.CountryCode
	scnt := op.session.SCNT
	sessionID := op.session.SessionID
	authAttrs := op.session.AuthAttributes
	op.mu.Unlock()
	frame := "auth-" + frameID
	originURL, _ := url.Parse(op.endpoints.Auth)
	origin := "https://" + originURL.Host
	acceptLang, _, _ := op.regionLocale()
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Language", acceptLang)
	headers.Set("Content-Type", "application/json")
	headers.Set("Origin", origin)
	headers.Set("Referer", origin+"/")
	headers.Set("Sec-Fetch-Dest", "empty")
	headers.Set("Sec-Fetch-Mode", "cors")
	headers.Set("Sec-Fetch-Site", "same-origin")
	headers.Set("User-Agent", userAgent)
	headers.Set("X-Apple-Widget-Key", defaultWidgetKey)
	headers.Set("X-Apple-Domain-Id", "3")
	headers.Set("X-Apple-OAuth-Client-Id", defaultWidgetKey)
	headers.Set("X-Apple-OAuth-Client-Type", "firstPartyAuth")
	headers.Set("X-Apple-OAuth-Redirect-URI", op.endpoints.Home)
	headers.Set("X-Apple-OAuth-Require-Grant-Code", "true")
	headers.Set("X-Apple-OAuth-Response-Mode", "web_message")
	headers.Set("X-Apple-OAuth-Response-Type", "code")
	headers.Set("X-Apple-OAuth-State", frame)
	headers.Set("X-Apple-Frame-Id", frame)
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("X-Apple-Mandate-Security-Upgrade", "0")
	headers.Set("X-Apple-I-Require-UE", "true")
	headers.Set("X-Apple-I-FD-Client-Info", "{}")
	now := time.Now()
	defaultPersona := defaultAccountPersonaForSession(region, country)
	applyAccountPersonaHeaders(headers, defaultPersona, now)
	applyAccountFDClientInfo(headers, defaultPersona, op.fingerprintSeed(), op.deviceModel, now)
	if scnt != "" {
		headers.Set("scnt", scnt)
	}
	if sessionID != "" {
		headers.Set("X-Apple-ID-Session-Id", sessionID)
	}
	if authAttrs != "" {
		headers.Set("X-Apple-Auth-Attributes", authAttrs)
	}
	return headers
}

func (op *operation) serviceHomeOriginForURL(targetURL string) string {
	if raw := strings.TrimSpace(targetURL); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
			switch {
			case strings.HasSuffix(host, ".cn"):
				return "https://www.icloud.com.cn"
			case host == "icloud.com" || strings.HasSuffix(host, ".icloud.com"):
				return "https://www.icloud.com"
			}
		}
	}
	return op.endpoints.Home
}

func (op *operation) serviceHeadersForURL(targetURL string) http.Header {
	acceptLang, _, _ := op.regionLocale()
	home := op.serviceHomeOriginForURL(targetURL)
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	headers.Set("Accept-Language", acceptLang)
	headers.Set("Content-Type", "application/json")
	headers.Set("Origin", home)
	headers.Set("Referer", home+"/")
	headers.Set("Sec-Fetch-Dest", "empty")
	headers.Set("Sec-Fetch-Mode", "cors")
	headers.Set("Sec-Fetch-Site", "same-site")
	headers.Set("User-Agent", userAgent)
	return headers
}

func (op *operation) request(ctx context.Context, operation, method, rawURL string, body any, headers http.Header) (responseData, error) {
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return responseData{}, operationError(operation, ErrInvalidConfig, 0, err)
		}
	}
	return op.requestRaw(ctx, operation, method, rawURL, encoded, headers)
}

func (op *operation) requestRaw(ctx context.Context, operation, method, rawURL string, body []byte, headers http.Header) (responseData, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !validAppleURL(u) {
		return responseData{}, operationError(operation, ErrInvalidConfig, 0, err)
	}
	requestContext, cancel := context.WithTimeout(ctx, op.owner.timeout)
	defer cancel()
	idempotent := method == http.MethodGet || method == http.MethodHead ||
		operation == "validate Apple session" || operation == "authenticate iCloud web session"
	buildReq := func() (*http.Request, error) {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, reqErr := http.NewRequestWithContext(requestContext, method, u.String(), reader)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header = headers.Clone()
		if strings.EqualFold(req.Header.Get("Sec-Fetch-Site"), "same-site") {
			switch req.Header.Get("Origin") {
			case "https://www.icloud.com", "https://www.icloud.com.cn":
				home := op.serviceHomeOriginForURL(u.String())
				req.Header.Set("Origin", home)
				req.Header.Set("Referer", home+"/")
			}
		}
		normalizeSecFetchHeaders(req.Header, u.String())
		persona := accountPersonaFromContextForSession(ctx, op.sessionRegion(), op.sessionCountryCode())
		if strings.HasPrefix(u.Path, "/mailacct/") || strings.HasPrefix(u.Path, "/setup/ws/") {
			applyBrowserOnlyPersonaHeaders(req.Header, persona)
		} else {
			now := time.Now()
			applyAccountPersonaHeaders(req.Header, persona, now)
			model := AccountDeviceModelFromContext(ctx)
			if model == "" {
				model = op.deviceModel
			}
			applyAccountFDClientInfo(req.Header, persona, op.fingerprintSeed(), model, now)
		}
		return req, nil
	}
	response, err := doAppleWithTransientRetry(requestContext, op.http, idempotent, buildReq)
	var data responseData
	if response != nil {
		data.status = response.StatusCode
		data.header = response.Header.Clone()
		op.capture(response.Header)
	}
	if err != nil {
		if response != nil {
			if response.Body != nil {
				_ = response.Body.Close()
			}
		}
		if errors.Is(err, errAppleRequestBuild) {
			return responseData{}, operationError(operation, ErrInvalidConfig, 0, err)
		}
		if requestContext.Err() != nil {
			err = requestContext.Err()
		}
		return responseData{}, data.operationError(operation, ErrService, err)
	}
	if response.Body == nil {
		return responseData{}, data.operationError(operation, ErrInvalidResponse, errors.New("empty response body"))
	}
	defer response.Body.Close()
	limited := io.LimitReader(response.Body, op.owner.maxResponseBytes+1)
	responseBody, err := io.ReadAll(limited)
	if err != nil {
		return responseData{}, data.operationError(operation, ErrInvalidResponse, err)
	}
	if int64(len(responseBody)) > op.owner.maxResponseBytes {
		return responseData{}, data.operationError(operation, ErrResponseTooLarge, nil)
	}
	data.body = responseBody
	return data, nil
}

func (op *operation) capture(headers http.Header) {
	op.mu.Lock()
	defer op.mu.Unlock()
	if value := headers.Get("X-Apple-ID-Account-Country"); value != "" {
		op.session.CountryCode = value
	}
	if value := headers.Get("X-Apple-ID-Session-Id"); value != "" {
		op.session.SessionID = value
	}
	if value := headers.Get("X-Apple-Session-Token"); value != "" {
		op.session.SessionToken = value
	}
	if value := headers.Get("X-Apple-TwoSV-Trust-Token"); value != "" {
		op.session.TrustToken = value
	}
	if value := headers.Get("scnt"); value != "" {
		op.session.SCNT = value
	}
	if value := headers.Get("X-Apple-Auth-Attributes"); value != "" {
		op.session.AuthAttributes = value
	}
}

func decodeAccountResponse(body []byte) (accountResponse, error) {
	var response accountResponse
	if len(body) == 0 {
		return response, errors.New("empty account response")
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return response, err
	}
	if string(response.DSInfo.DSID) == "" && len(response.Webservices) == 0 {
		return response, errors.New("account response contains no identity or services")
	}
	return response, nil
}

func responseCountry(body []byte) string {
	var response struct {
		RequestInfo []struct {
			Country string `json:"country"`
		} `json:"requestInfo"`
	}
	if json.Unmarshal(body, &response) == nil && len(response.RequestInfo) != 0 {
		return response.RequestInfo[0].Country
	}
	return ""
}

func responseDomainToUse(body []byte) (region Region, present bool, valid bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return "", false, false
	}
	raw, exists := fields["domainToUse"]
	if !exists {
		return "", false, false
	}
	trimmedRaw := bytes.TrimSpace(raw)
	if len(trimmedRaw) == 0 || trimmedRaw[0] != '"' {
		return "", true, false
	}
	var domain string
	if json.Unmarshal(trimmedRaw, &domain) != nil {
		return "", true, false
	}
	domain = strings.TrimSpace(domain)
	switch {
	case strings.EqualFold(domain, "icloud.com"):
		return RegionGlobal, true, true
	case strings.EqualFold(domain, "icloud.com.cn"):
		return RegionChina, true, true
	default:
		return "", true, false
	}
}

func responseServiceCode(body []byte) string {
	var response struct {
		ErrorCode       json.RawMessage `json:"errorCode"`
		Code            json.RawMessage `json:"code"`
		ServerErrorCode json.RawMessage `json:"serverErrorCode"`
		Error           *struct {
			ErrorCode json.RawMessage `json:"errorCode"`
			Code      json.RawMessage `json:"code"`
		} `json:"error"`
		ServiceErrors []struct {
			Code json.RawMessage `json:"code"`
		} `json:"serviceErrors"`
	}
	if json.Unmarshal(body, &response) != nil {
		return ""
	}
	codes := []json.RawMessage{response.ErrorCode, response.Code, response.ServerErrorCode}
	if response.Error != nil {
		codes = append(codes, response.Error.ErrorCode, response.Error.Code)
	}
	for _, item := range response.ServiceErrors {
		codes = append(codes, item.Code)
	}
	for _, raw := range codes {
		if code := serviceCodeValue(raw); isAccountLockedServiceCode(code) {
			return code
		}
	}
	for _, raw := range codes {
		if code := serviceCodeValue(raw); code == "-20283" {
			return code
		}
	}
	if code := serviceCodeValue(response.ErrorCode); code != "" {
		return code
	}
	if code := serviceCodeValue(response.Code); code != "" {
		return code
	}
	if code := serviceCodeValue(response.ServerErrorCode); code != "" {
		return code
	}
	if response.Error != nil {
		if code := serviceCodeValue(response.Error.ErrorCode); code != "" {
			return code
		}
		if code := serviceCodeValue(response.Error.Code); code != "" {
			return code
		}
	}
	for _, item := range response.ServiceErrors {
		if code := serviceCodeValue(item.Code); code != "" {
			return code
		}
	}
	return ""
}

func serviceCodeValue(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var value string
		if json.Unmarshal(trimmed, &value) == nil {
			return strings.TrimSpace(value)
		}
	}
	return string(trimmed)
}

func responseError(operation string, kind error, response responseData) error {
	err := response.operationError(operation, kind, nil)
	err.ServiceCode = responseServiceCode(response.body)
	return err
}

func containsPaginationMarker(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return false
	}
	return hasPaginationMarker(value)
}

func hasPaginationMarker(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if paginationFieldIndicatesMore(key, child) {
				return true
			}
			if hasPaginationMarker(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if hasPaginationMarker(child) {
				return true
			}
		}
	}
	return false
}

func isPaginationKey(key string) bool {
	switch strings.ToLower(key) {
	case "next", "cursor", "page", "currentpage", "current_page", "pagenumber", "page_number",
		"totalpages", "total_pages", "pagecount", "page_count", "pages",
		"pagination", "paging",
		"hasmore", "has_more", "hasnext", "has_next", "hasnextpage", "has_next_page",
		"offset", "continuationtoken", "continuation_token", "nexttoken", "next_token",
		"nextpage", "next_page", "nextcursor", "next_cursor", "nextoffset", "next_offset",
		"bookmark", "startkey", "lastevaluatedkey", "last_evaluated_key",
		"limit", "pagesize", "page_size", "perpage", "per_page":
		return true
	default:
		return false
	}
}

func isKnownPaginationContainerKey(key string) bool {
	if isPaginationKey(key) {
		return true
	}
	switch strings.ToLower(key) {
	case "total", "totalcount", "total_count", "count":
		return true
	default:
		return false
	}
}

func paginationFieldIndicatesMore(key string, child any) bool {
	switch strings.ToLower(key) {
	case "hasmore", "has_more", "hasnext", "has_next", "hasnextpage", "has_next_page":
		if child == nil {
			return false
		}
		v, ok := child.(bool)
		return !ok || v
	case "next", "cursor", "continuationtoken", "continuation_token", "nexttoken", "next_token",
		"nextpage", "next_page", "nextcursor", "next_cursor", "nextoffset", "next_offset",
		"bookmark", "startkey", "lastevaluatedkey", "last_evaluated_key":
		return !isEmptyPaginationToken(child)
	case "offset":
		return !isZeroPaginationNumber(child)
	case "page", "currentpage", "current_page", "pagenumber", "page_number",
		"totalpages", "total_pages", "pagecount", "page_count", "pages":
		return !isFirstPageNumber(child)
	case "limit", "pagesize", "page_size", "perpage", "per_page":
		return !isPositivePaginationNumber(child)
	case "pagination", "paging":
		if child == nil {
			return false
		}
		switch v := child.(type) {
		case bool:
			return v
		case map[string]any:
			for subKey, subVal := range v {
				if !isKnownPaginationContainerKey(subKey) && subVal != nil {
					return true
				}
				if strings.ToLower(subKey) == "count" && subVal != nil && !isNonNegativePaginationInt(subVal) {
					return true
				}
			}
			// Known nested keys are checked via recursive traversal in hasPaginationMarker.
			return false
		default:
			return true
		}
	default:
		return false
	}
}

func isEmptyPaginationToken(child any) bool {
	if child == nil {
		return true
	}
	switch v := child.(type) {
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}

func isZeroPaginationNumber(child any) bool {
	if child == nil {
		return true
	}
	num, ok := child.(json.Number)
	if !ok {
		return false
	}
	n, err := num.Int64()
	return err == nil && n == 0
}

func isFirstPageNumber(child any) bool {
	if child == nil {
		return true
	}
	num, ok := child.(json.Number)
	if !ok {
		return false
	}
	n, err := num.Int64()
	return err == nil && (n == 0 || n == 1)
}

func isPositivePaginationNumber(child any) bool {
	if child == nil {
		return true
	}
	num, ok := child.(json.Number)
	if !ok {
		return false
	}
	n, err := num.Int64()
	return err == nil && n > 0
}

func isNonNegativePaginationInt(child any) bool {
	num, ok := child.(json.Number)
	if !ok {
		return false
	}
	n, err := num.Int64()
	return err == nil && n >= 0
}

type listCountCheckState struct {
	hasLimit         bool
	minLimit         int64
	explicitComplete bool
}

func validateListCounts(body []byte, aliasCount int) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	state := &listCountCheckState{}
	if err := validateListCountValue(value, aliasCount, 0, state); err != nil {
		return err
	}
	if state.hasLimit && int64(aliasCount) >= state.minLimit && !state.explicitComplete {
		return fmt.Errorf("alias list reached page limit %d without explicit completion marker", state.minLimit)
	}
	return nil
}

// scope: 0=root, 1=result, 2=direct pagination/paging container, 3=other nested value.
func validateListCountValue(value any, aliasCount int, scope int, state *listCountCheckState) error {
	inCompletionScope := scope <= 2
	inPaginationContainer := scope == 2
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			lower := strings.ToLower(key)
			switch lower {
			case "total", "totalcount", "total_count":
				count, ok := child.(json.Number)
				if !ok {
					return fmt.Errorf("%s must be a number", key)
				}
				parsed, err := count.Int64()
				if err != nil || parsed < 0 {
					return fmt.Errorf("%s must be a non-negative integer", key)
				}
				if parsed != int64(aliasCount) {
					return fmt.Errorf("%s does not match hmeEmails length", key)
				}
				if inCompletionScope {
					state.explicitComplete = true
				}
			case "count":
				if inPaginationContainer && child != nil {
					count, ok := child.(json.Number)
					if !ok {
						return fmt.Errorf("%s must be a number", key)
					}
					parsed, err := count.Int64()
					if err != nil || parsed < 0 || parsed != int64(aliasCount) {
						return fmt.Errorf("%s does not match hmeEmails length", key)
					}
				}
			case "totalpages", "total_pages", "pagecount", "page_count", "pages":
				if child != nil {
					num, ok := child.(json.Number)
					if !ok {
						return fmt.Errorf("%s must be an integer", key)
					}
					parsed, err := num.Int64()
					if err != nil || (aliasCount == 0 && parsed != 0 && parsed != 1) || (aliasCount > 0 && parsed != 1) {
						return fmt.Errorf("%s is incompatible with hmeEmails length", key)
					}
					if inCompletionScope {
						state.explicitComplete = true
					}
				}
			case "hasmore", "has_more", "hasnext", "has_next", "hasnextpage", "has_next_page":
				if inCompletionScope {
					if b, ok := child.(bool); ok && !b {
						state.explicitComplete = true
					}
				}
			case "limit", "pagesize", "page_size", "perpage", "per_page":
				if child != nil {
					num, ok := child.(json.Number)
					if !ok {
						return fmt.Errorf("%s must be a positive integer", key)
					}
					parsed, err := num.Int64()
					if err != nil || parsed <= 0 {
						return fmt.Errorf("%s must be a positive integer", key)
					}
					if !state.hasLimit || parsed < state.minLimit {
						state.hasLimit = true
						state.minLimit = parsed
					}
				}
			}
			childScope := 3
			if scope == 0 && lower == "result" {
				childScope = 1
			} else if (scope == 0 || scope == 1) && (lower == "pagination" || lower == "paging") {
				childScope = 2
			}
			if err := validateListCountValue(child, aliasCount, childScope, state); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := validateListCountValue(child, aliasCount, 3, state); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateAliasFields(body []byte) error {
	var fields map[string]json.RawMessage
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(body, &fields) != nil {
		return errors.New("alias must be an object")
	}
	for _, key := range []string{"hme", "forwardToEmail"} {
		raw, present := fields[key]
		trimmedField := bytes.TrimSpace(raw)
		if !present || len(trimmedField) == 0 || trimmedField[0] != '"' {
			return fmt.Errorf("%s must be a string", key)
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("%s must be a string", key)
		}
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s must not be empty", key)
		}
	}
	rawActive, present := fields["isActive"]
	trimmedActive := bytes.TrimSpace(rawActive)
	if !present || (!bytes.Equal(trimmedActive, []byte("true")) && !bytes.Equal(trimmedActive, []byte("false"))) {
		return errors.New("isActive must be a boolean")
	}
	return nil
}

func requiresTwoFactor(session Session) bool {
	return session.HSAVersion >= 1 && (session.HSAChallengeRequired || !session.HSATrustedBrowser)
}

func validSecurityCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for _, character := range code {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func (c *Client) newUUID() (string, error) {
	bytes := make([]byte, 16)
	if err := c.readRandom(bytes); err != nil {
		return "", err
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(bytes)
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func (c *Client) readRandom(destination []byte) error {
	c.randomMu.Lock()
	defer c.randomMu.Unlock()
	_, err := io.ReadFull(c.random, destination)
	return err
}

func validateEndpoints(region Region, endpoints Endpoints) error {
	auth, err := validateBaseURL(endpoints.Auth)
	if err != nil || auth.Hostname() != "idmsa.apple.com" || auth.Path != "/appleauth/auth" {
		return fmt.Errorf("%w: invalid auth endpoint for %s", ErrInvalidConfig, region)
	}
	home, err := validateBaseURL(endpoints.Home)
	wantHome := "www.icloud.com"
	wantSetup := "setup.icloud.com"
	if region == RegionChina {
		wantHome += ".cn"
		wantSetup += ".cn"
	}
	if err != nil || home.Hostname() != wantHome || (home.Path != "" && home.Path != "/") {
		return fmt.Errorf("%w: invalid home endpoint for %s", ErrInvalidConfig, region)
	}
	setup, err := validateBaseURL(endpoints.Setup)
	if err != nil || setup.Hostname() != wantSetup || setup.Path != "/setup/ws/1" {
		return fmt.Errorf("%w: invalid setup endpoint for %s", ErrInvalidConfig, region)
	}
	return nil
}

func validateBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return nil, errors.New("invalid HTTPS URL")
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, errors.New("non-HTTPS port")
	}
	return u, nil
}

func validAppleURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return false
	}
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	return isAppleDomain(u.Hostname())
}

func validICloudServiceURL(u *url.URL) bool {
	if !validAppleURL(u) || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	return host == "icloud.com" || strings.HasSuffix(host, ".icloud.com") || host == "icloud.com.cn" || strings.HasSuffix(host, ".icloud.com.cn")
}

func isAppleDomain(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, domain := range []string{"apple.com", "icloud.com", "apple.com.cn", "icloud.com.cn"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func validBuildIdentifier(value string) bool {
	if len(value) < 1 || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '-' || character == '_') {
			return false
		}
	}
	return true
}

func validHMEAnonymousID(value string) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '-' || character == '_') {
			return false
		}
	}
	return true
}

const (
	appleMinTLSHandshakeTimeout = 20 * time.Second
	appleMaxIdleConnTimeout     = 45 * time.Second
	appleTransientRetryDelay    = 150 * time.Millisecond
)

var errAppleRequestBuild = errors.New("apple request build failed")

func hardenAppleHTTPTransport(tr *http.Transport) {
	if tr == nil {
		return
	}
	if tr.TLSHandshakeTimeout == 0 || tr.TLSHandshakeTimeout <= 10*time.Second {
		tr.TLSHandshakeTimeout = appleMinTLSHandshakeTimeout
	}
	if tr.IdleConnTimeout == 0 || tr.IdleConnTimeout > appleMaxIdleConnTimeout {
		tr.IdleConnTimeout = appleMaxIdleConnTimeout
	}
	if tr.HTTP2 == nil {
		tr.HTTP2 = &http.HTTP2Config{
			SendPingTimeout: 30 * time.Second,
			PingTimeout:     10 * time.Second,
		}
	}
}

func isTransientAppleTransportError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{
		"eof",
		"connection reset",
		"broken pipe",
		"tls handshake timeout",
		"client connection lost",
		"http2: client connection",
		"use of closed network connection",
		"server closed idle connection",
	} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func doAppleWithTransientRetry(ctx context.Context, client *http.Client, idempotent bool, buildReq func() (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; attempt < 2; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errAppleRequestBuild, err)
		}
		enteredTransport := false
		wroteHeaders := false
		trace := &httptrace.ClientTrace{
			GetConn:      func(string) { enteredTransport = true },
			WroteHeaders: func() { wroteHeaders = true },
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		resp, doErr := client.Do(req)
		if doErr == nil {
			return resp, nil
		}
		canRetry := idempotent || (enteredTransport && !wroteHeaders)
		if attempt == 0 && ctx.Err() == nil && canRetry && isTransientAppleTransportError(doErr) {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			client.CloseIdleConnections()
			timer := time.NewTimer(appleTransientRetryDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
			continue
		}
		return resp, doErr
	}
	return nil, errors.New("apple request exhausted")
}
