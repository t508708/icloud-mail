package applenative

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

const (
	nativeSetupGlobalOrigin       = "https://setup.icloud.com"
	nativeSetupChinaOrigin        = "https://setup.icloud.com.cn"
	nativeGetTermsPath            = "/setup/ws/1/getTerms"
	nativeRepairDonePath          = "/setup/ws/1/repairDone"
	maxNativeSetupRedirects       = 5
	nativeSetupClientBuildNumber  = "2534Project66"
	nativeSetupClientMasteringNum = "2534B22"
)

var (
	ErrNativeSetupBridgeRequired       = errors.New("APPLE_NATIVE_SETUP_BRIDGE_REQUIRED")
	ErrICloudMailInvalidFormat         = errors.New("ICLOUD_MAIL_INVALID_FORMAT")
	ErrICloudMailUnavailable           = errors.New("ICLOUD_MAIL_UNAVAILABLE")
	ErrICloudMailUnconfirmed           = errors.New("ICLOUD_MAIL_UNCONFIRMED")
	ErrICloudMailFailedBeforeWrite     = errors.New("ICLOUD_MAIL_FAILED_BEFORE_WRITE")
	ErrICloudMailContradictoryResponse = errors.New("ICLOUD_MAIL_CONTRADICTORY_RESPONSE")
	ErrICloudTermsStillPending         = errors.New("ICLOUD_TERMS_STILL_PENDING")
)

type NativeICloudSetupStatus struct {
	AccountActivated       bool              `json:"account_activated"`
	TermsUpdateNeeded      bool              `json:"terms_update_needed"`
	HasICloudMailbox       bool              `json:"has_icloud_mailbox"`
	ICloudEmail            string            `json:"icloud_email,omitempty"`
	PrimaryEmail           string            `json:"primary_email,omitempty"`
	MCCGatewayURL          string            `json:"mcc_gateway_url,omitempty"`
	SetupOrigin            string            `json:"setup_origin,omitempty"`
	Region                 string            `json:"region,omitempty"`
	ServiceDataURLs        map[string]string `json:"-"`
	MailExplicitlyDisabled bool              `json:"-"`
}

type NativeEmailSuggestion struct {
	PatternID string `json:"pattern_id"`
	Email     string `json:"email"`
}

// CapturedTermsCookie preserves the original Set-Cookie attributes and issuing URL
// because net/http/cookiejar.Jar.Cookies strips Path/Domain metadata on read.
type CapturedTermsCookie struct {
	URL    string
	Cookie *http.Cookie
}

// ValidateDesiredICloudEmail validates and normalizes a desired @icloud.com mailbox address or prefix.
func ValidateDesiredICloudEmail(raw string) (normalizedEmail string, localPart string, reason string, ok bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", "", "请输入要创建的 @icloud.com 邮箱前缀或完整地址", false
	}
	if idx := strings.IndexByte(trimmed, '@'); idx >= 0 {
		domainPart := trimmed[idx+1:]
		if domainPart != "icloud.com" {
			return "", "", "仅支持创建 @icloud.com 邮箱地址", false
		}
		localPart = trimmed[:idx]
	} else {
		localPart = trimmed
	}

	runeCount := utf8.RuneCountInString(localPart)
	if runeCount < 3 || runeCount > 20 {
		return "", "", "邮箱前缀长度必须在 3 到 20 个字符之间", false
	}
	for _, r := range localPart {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_') {
			return "", "", "邮箱前缀仅允许包含英文字母（a-z）、数字（0-9）、句点（.）和下划线（_）", false
		}
	}
	first := localPart[0]
	if !(first >= 'a' && first <= 'z') {
		return "", "", "邮箱前缀必须以英文字母开头", false
	}
	last := localPart[len(localPart)-1]
	if !((last >= 'a' && last <= 'z') || (last >= '0' && last <= '9')) {
		return "", "", "邮箱前缀必须以英文字母或数字结尾", false
	}
	if strings.Contains(localPart, "..") {
		return "", "", "邮箱前缀不能包含连续两个句点（..）", false
	}
	return localPart + "@icloud.com", localPart, "", true
}

// ICloudMailSetupClient executes native-first iCloud account inspection, terms acceptance,
// and @icloud.com mailbox onboarding before falling back to web setup cookies when required.
type ICloudMailSetupClient struct {
	http                      *http.Client
	session                   domain.NativeSessionSecrets
	headers                   map[string]string
	headerSource              func(context.Context) (map[string]string, error)
	cache                     map[string]string
	mccGatewayURL             string
	setupOrigin               string
	inspected                 bool
	confirmedTermsStatus      *NativeICloudSetupStatus
	activationPreWrite        bool
	postActivateMailConfirmed bool
	acceptedTermsHeader       string
	termsCookieJar            http.CookieJar
	termsCookieURLs           []string
	termsCookies              []CapturedTermsCookie
}

func NewICloudMailSetupClient(transport http.RoundTripper, timeout time.Duration, session domain.NativeSessionSecrets, headers map[string]string) *ICloudMailSetupClient {
	c := &ICloudMailSetupClient{
		http:    nativeHTTPClient(transport, timeout, false),
		session: session,
		headers: make(map[string]string, len(headers)),
		cache:   make(map[string]string, len(session.ServiceDataURLs)),
	}
	for k, v := range session.ServiceDataURLs {
		c.cache[k] = v
	}
	for k, v := range headers {
		c.headers[k] = v
	}
	if clean := nativeCleanAppleServiceURL(c.cache["nativeMCCGatewayURL"], "icloud.com", "icloud.com.cn"); clean != "" {
		c.mccGatewayURL = clean
	}
	for _, key := range []string{"accountSettingsURL", "nativeSetupOrigin", "setupOrigin"} {
		if origin := nativeOriginFromEndpoint(c.cache[key]); origin != "" {
			c.setupOrigin = origin
			break
		}
	}
	return c
}

func (c *ICloudMailSetupClient) Close() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// SetHeaderSource configures a per-request provider that mints fresh single-use
// Anisette OTP headers before every HTTP hop.
func (c *ICloudMailSetupClient) SetHeaderSource(source func(context.Context) (map[string]string, error)) *ICloudMailSetupClient {
	if c != nil {
		c.headerSource = source
	}
	return c
}

func isVolatileAnisetteHeader(key string) bool {
	switch http.CanonicalHeaderKey(strings.TrimSpace(key)) {
	case http.CanonicalHeaderKey("X-Apple-I-MD"),
		http.CanonicalHeaderKey("X-Apple-I-MD-M"),
		http.CanonicalHeaderKey("X-Apple-I-MD-RINFO"),
		http.CanonicalHeaderKey("X-Apple-I-MD-LU"),
		http.CanonicalHeaderKey("X-Apple-I-SRL-NO"),
		http.CanonicalHeaderKey("X-Apple-I-Client-Time"),
		http.CanonicalHeaderKey("X-Apple-I-TimeZone"),
		http.CanonicalHeaderKey("X-Apple-MD"),
		http.CanonicalHeaderKey("X-Apple-MD-M"),
		http.CanonicalHeaderKey("X-Apple-MD-RINFO"):
		return true
	default:
		return false
	}
}

func mergeFreshSetupHeaders(staticHeaders, freshHeaders map[string]string) map[string]string {
	merged := make(map[string]string, len(staticHeaders)+len(freshHeaders))
	present := make(map[string]struct{}, len(freshHeaders))
	for k, v := range freshHeaders {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		merged[k] = v
		present[http.CanonicalHeaderKey(strings.TrimSpace(k))] = struct{}{}
	}
	for k, v := range staticHeaders {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		if isVolatileAnisetteHeader(k) {
			continue
		}
		canon := http.CanonicalHeaderKey(strings.TrimSpace(k))
		if _, exists := present[canon]; exists {
			continue
		}
		merged[k] = v
		present[canon] = struct{}{}
	}
	return merged
}

func sanitizeRateLimitEndpointPath(rawPath string) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "/setup/web/check_availability/"):
		return "/setup/web/check_availability/:email"
	case strings.HasPrefix(lower, "/setup/web/activate_email/"):
		return "/setup/web/activate_email/:email"
	}
	parts := strings.Split(trimmed, "/")
	for i, seg := range parts {
		if seg == "" {
			continue
		}
		segLower := strings.ToLower(seg)
		if strings.Contains(segLower, "@") || strings.Contains(segLower, "%40") {
			parts[i] = ":email"
			continue
		}
		if len(seg) >= 24 && strings.ContainsAny(seg, "0123456789") {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

func logNativeMailSetupRateLimited(ctx context.Context, currentURL *url.URL, method string, status int, rateErr error) {
	retryAfterSeconds := 0
	var retry *RetryError
	if errors.As(rateErr, &retry) && retry != nil && retry.After > 0 {
		retryAfterSeconds = int(math.Ceil(retry.After.Seconds()))
	}
	host, path := "", ""
	if currentURL != nil {
		host = currentURL.Hostname()
		path = sanitizeRateLimitEndpointPath(currentURL.Path)
	}
	slog.WarnContext(ctx, "apple_native_mail_setup_rate_limited",
		"endpoint_host", host,
		"endpoint_path", path,
		"method", method,
		"http_status", status,
		"retry_after_seconds", retryAfterSeconds)
}

func (c *ICloudMailSetupClient) ServiceDataURLs() map[string]string {
	result := make(map[string]string, len(c.cache))
	for k, v := range c.cache {
		result[k] = v
	}
	return result
}

// SetupOrigin returns the currently selected native setup origin.
func (c *ICloudMailSetupClient) SetupOrigin() string {
	if c == nil {
		return ""
	}
	return c.activeSetupOrigin()
}

// AcceptedTermsHeader returns the terms receipt captured during the last successful AcceptTerms call.
func (c *ICloudMailSetupClient) AcceptedTermsHeader() string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.acceptedTermsHeader)
}

// TermsCookieJar returns the isolated cookie jar captured during AcceptTerms.
func (c *ICloudMailSetupClient) TermsCookieJar() http.CookieJar {
	if c == nil {
		return nil
	}
	return c.termsCookieJar
}

// TermsCookieURLs returns the URLs that issued terms-flow cookies.
func (c *ICloudMailSetupClient) TermsCookieURLs() []string {
	if c == nil {
		return nil
	}
	return append([]string(nil), c.termsCookieURLs...)
}

// TermsCookies returns deep copies of the raw Set-Cookie entries captured during
// AcceptTerms along with their issuing URLs so callers can preserve original Path/Domain scope.
func (c *ICloudMailSetupClient) TermsCookies() []CapturedTermsCookie {
	if c == nil || len(c.termsCookies) == 0 {
		return nil
	}
	out := make([]CapturedTermsCookie, 0, len(c.termsCookies))
	for _, entry := range c.termsCookies {
		if entry.Cookie == nil {
			continue
		}
		cp := *entry.Cookie
		out = append(out, CapturedTermsCookie{
			URL:    entry.URL,
			Cookie: &cp,
		})
	}
	return out
}

// ConfirmedTermsStatus returns the read-only Inspect snapshot already verified
// inside AcceptTerms when an ambiguous repair submission had to be confirmed.
func (c *ICloudMailSetupClient) ConfirmedTermsStatus() (NativeICloudSetupStatus, bool) {
	if c == nil || c.confirmedTermsStatus == nil {
		return NativeICloudSetupStatus{}, false
	}
	out := *c.confirmedTermsStatus
	out.ServiceDataURLs = c.ServiceDataURLs()
	return out, true
}

// ActivationFailedBeforeWrite reports whether ActivateEmail failed before
// handing any mailbox write to the HTTP client.
func (c *ICloudMailSetupClient) ActivationFailedBeforeWrite() bool {
	return c != nil && c.activationPreWrite
}

// PostActivateMailConfirmed reports whether the read-back Inspect executed inside
// ActivateEmail returned an explicit mailbox state (either a confirmed @icloud.com
// address, an explicit disabled flag, or an activated post-terms no-mailbox state)
// rather than merely inheriting prior cached attributes on an omitted terms response.
func (c *ICloudMailSetupClient) PostActivateMailConfirmed() bool {
	return c != nil && c.postActivateMailConfirmed
}

// RestoreConfirmedMailbox restores previously confirmed @icloud.com mailbox metadata into the
// setup cache when a brief post-terms refresh omits the mail dataclass without disabling it.
func (c *ICloudMailSetupClient) RestoreConfirmedMailbox(email string, prevURLs map[string]string) {
	addr, ok := nativeICloudEmail(email)
	if !ok {
		return
	}
	c.cache["mailAvailable"] = "true"
	if c.cache["nativeICloudAlias"] == "" {
		c.cache["nativeICloudAlias"] = addr
	}
	for _, key := range []string{
		"mailPrimaryEmail",
		"mailUsername",
		"mailHostname",
		"mailPort",
		"mailAuthToken",
		"mailMMEAuthToken",
	} {
		if c.cache[key] == "" && prevURLs[key] != "" {
			c.cache[key] = prevURLs[key]
		}
	}
	if c.cache["mailPrimaryEmail"] == "" {
		c.cache["mailPrimaryEmail"] = addr
	}
}

// MarkMailExplicitlyDisabled records an authoritative disabled/absent mailbox state
// in the setup cache and purges any stale @icloud.com mailbox identifiers.
func (c *ICloudMailSetupClient) MarkMailExplicitlyDisabled() {
	if c == nil {
		return
	}
	c.cache["mailAvailable"] = "false"
	for _, staleKey := range []string{
		"nativeICloudAlias",
		"mailPrimaryEmail",
		"mailUsername",
		"mailHostname",
		"mailPort",
		"mailAuthToken",
		"mailMMEAuthToken",
	} {
		delete(c.cache, staleKey)
	}
}

// hostPartitionEvidence 返回由已确认服务主机/显式分区头推出的分区；known=false 表示没有主机级证据。
func (c *ICloudMailSetupClient) hostPartitionEvidence() (china bool, known bool) {
	if region := c.session.AuthoritativeRegion(); region != "" {
		return region == "cn", true
	}
	if origin := nativeOriginFromEndpoint(c.setupOrigin); origin != "" {
		return strings.HasSuffix(origin, ".icloud.com.cn"), true
	}
	switch strings.TrimSpace(lookupFamilyHeader(c.headers, "X-Apple-Requested-Partition")) {
	case "1":
		return true, true
	case "0":
		return false, true
	}
	return false, false
}

// isChinaPartition 判定是否位于云上贵州(cn)分区。
// 顺序：已确认服务主机(会话 URL / 已选 setup 源) > 显式分区头 > 国家码回退。
// CHN/CN 注册国账号可能托管在全球 icloud.com，国家码只在没有任何主机证据时才生效。
func (c *ICloudMailSetupClient) isChinaPartition() bool {
	if china, known := c.hostPartitionEvidence(); known {
		return china
	}
	if strings.EqualFold(strings.TrimSpace(lookupFamilyHeader(c.headers, "X-Apple-I-Country")), "CN") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(c.cache["nativeCountry"]), "CN")
}

func (c *ICloudMailSetupClient) region() string {
	if c.isChinaPartition() {
		return "cn"
	}
	return "global"
}

func (c *ICloudMailSetupClient) defaultSetupOrigin() string {
	// The account partition selects the region, not the initial MMe host.
	return nativeSetupGlobalOrigin
}

func (c *ICloudMailSetupClient) activeSetupOrigin() string {
	if origin := nativeOriginFromEndpoint(c.setupOrigin); origin != "" {
		return origin
	}
	return c.defaultSetupOrigin()
}

func nativeOriginFromEndpoint(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" || strings.Contains(clean, "$") {
		return ""
	}
	u, ok := allowedAppleURL(clean, "icloud.com", "icloud.com.cn")
	if !ok || u.Opaque != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "setup.icloud.com" || host == "setup.icloud.com.cn" ||
		strings.HasSuffix(host, "-setup.icloud.com") || strings.HasSuffix(host, "-setup.icloud.com.cn") {
		return "https://" + host
	}
	return ""
}

func nativeMMeSetupOrigin(header http.Header) string {
	rawHost := strings.ToLower(strings.TrimSpace(header.Get("X-Apple-MMe-Host")))
	if rawHost == "" || strings.ContainsAny(rawHost, "/:@?#\\ ") {
		return ""
	}
	return nativeOriginFromEndpoint("https://" + rawHost)
}

func appleHTTPSOrigin(raw string) string {
	clean := strings.TrimSpace(raw)
	if clean == "" || strings.Contains(clean, "$") {
		return ""
	}
	u, ok := allowedAppleURL(clean, "icloud.com", "icloud.com.cn")
	if !ok || u.Opaque != "" || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" {
		return "https://" + host + ":" + port
	}
	return "https://" + host
}

type nativeSetupRequestSpec struct {
	bridgeOnWebAuth     bool
	termsJSON           bool
	isWrite             bool
	postWriteRedirected *bool
	attemptedGlobal     *bool
	contentType         string
	accept              string
	scopedOrigin        string
	requireScopedOrigin bool
	extraHeaders        map[string]string
	crossOriginPayload  []byte
	hasCrossOriginBody  bool
	jar                 http.CookieJar
	cookieURLs          *[]string
	capturedCookies     *[]CapturedTermsCookie
}

func appendUniqueString(values []string, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func isDefinitePreWriteStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusMisdirectedRequest,
		450,
		http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

func (c *ICloudMailSetupClient) doRequest(ctx context.Context, method, endpoint string, payload []byte, bridgeOnWebAuth bool) ([]byte, http.Header, int, string, error) {
	return c.doRequestSpec(ctx, method, endpoint, payload, nativeSetupRequestSpec{bridgeOnWebAuth: bridgeOnWebAuth})
}

func (c *ICloudMailSetupClient) doRequestSpec(ctx context.Context, method, endpoint string, payload []byte, spec nativeSetupRequestSpec) (retBody []byte, retHeader http.Header, retStatus int, retURL string, retErr error) {
	if numericDSID(c.session.DSID) == "" || c.session.ADSID == "" || c.session.MMEAuthToken == "" {
		return nil, nil, 0, "", ErrNativeSessionExpired
	}
	u, ok := allowedAppleURL(endpoint, "icloud.com", "icloud.com.cn")
	if !ok || u.Opaque != "" || strings.Contains(endpoint, "$") {
		return nil, nil, 0, "", ErrUpstreamService
	}

	currentMethod := method
	currentURL := u
	currentPayload := payload
	retriedGlobal := false
	visitedGlobal := false
	postWriteRedirect := false
	visited := make(map[string]bool, maxNativeSetupRedirects+1)
	accept := spec.accept
	if accept == "" {
		accept = "application/json, application/x-plist"
	}
	contentType := spec.contentType
	if contentType == "" {
		contentType = "application/json"
	}
	writeAcceptedTermsHeader := ""
	fallbackAcceptedTermsHeader := ""
	defer func() {
		if writeAcceptedTermsHeader != "" {
			if retHeader == nil {
				retHeader = make(http.Header)
			} else {
				retHeader = retHeader.Clone()
			}
			retHeader.Set("X-Apple-I-Accepted-Terms", writeAcceptedTermsHeader)
			return
		}
		if fallbackAcceptedTermsHeader == "" {
			return
		}
		if retHeader == nil {
			retHeader = make(http.Header)
		} else {
			retHeader = retHeader.Clone()
		}
		if strings.TrimSpace(retHeader.Get("X-Apple-I-Accepted-Terms")) == "" {
			retHeader.Set("X-Apple-I-Accepted-Terms", fallbackAcceptedTermsHeader)
		}
	}()

	for hop := 0; ; hop++ {
		currentOrigin := nativeOriginFromEndpoint(currentURL.String())
		if spec.termsJSON && len(currentPayload) > 0 && (currentURL.Path != u.Path || currentOrigin == "") {
			return nil, nil, 0, currentURL.String(), ErrUpstreamService
		}
		visited[currentMethod+" "+currentURL.String()] = true
		if strings.EqualFold(currentOrigin, nativeSetupGlobalOrigin) {
			visitedGlobal = true
			if spec.attemptedGlobal != nil {
				*spec.attemptedGlobal = true
			}
		}
		currentHTTPSOrigin := appleHTTPSOrigin(currentURL.String())
		sameScopedOrigin := !spec.requireScopedOrigin && spec.scopedOrigin == ""
		if !sameScopedOrigin {
			sameScopedOrigin = spec.scopedOrigin != "" && currentHTTPSOrigin != "" && strings.EqualFold(currentHTTPSOrigin, spec.scopedOrigin)
		}
		activePayload := currentPayload
		if currentMethod == http.MethodGet && (!spec.termsJSON || len(currentPayload) == 0) {
			activePayload = nil
		} else if !sameScopedOrigin {
			if spec.hasCrossOriginBody {
				activePayload = spec.crossOriginPayload
			} else {
				activePayload = nil
			}
		}
		var bodyReader io.Reader
		if len(activePayload) > 0 {
			bodyReader = bytes.NewReader(activePayload)
		}
		reqHeaders := c.headers
		if c.headerSource != nil {
			fresh, hErr := c.headerSource(ctx)
			if hErr != nil {
				if postWriteRedirect {
					return nil, nil, 0, currentURL.String(), ErrUpstreamService
				}
				return nil, nil, 0, currentURL.String(), hErr
			}
			reqHeaders = mergeFreshSetupHeaders(c.headers, fresh)
		}
		req, err := http.NewRequestWithContext(ctx, currentMethod, currentURL.String(), bodyReader)
		if err != nil {
			return nil, nil, 0, "", ErrUpstreamService
		}
		nativeMailHeaders(req, c.session, reqHeaders)
		req.Header.Set("Accept", accept)
		if bodyReader != nil {
			req.Header.Set("Content-Type", contentType)
			if spec.termsJSON && spec.isWrite {
				// A repair GET mutates state. Do not let net/http replay it on a stale connection.
				req.GetBody = nil
			}
		}
		if sameScopedOrigin {
			for hk, hv := range spec.extraHeaders {
				if hv != "" {
					req.Header.Set(hk, hv)
				}
			}
		}
		if spec.jar != nil {
			for _, ck := range spec.jar.Cookies(currentURL) {
				if ck != nil && ck.Name != "" {
					req.AddCookie(ck)
				}
			}
		}

		if spec.isWrite && c.activationPreWrite {
			if err := ctx.Err(); err != nil {
				return nil, nil, 0, currentURL.String(), err
			}
			c.activationPreWrite = false
		}
		body, respHeader, status, readErr := plusRead(c.http, req)
		if respHeader != nil {
			if received := strings.TrimSpace(respHeader.Get("X-Apple-I-Accepted-Terms")); received != "" {
				if spec.isWrite && !postWriteRedirect {
					writeAcceptedTermsHeader = received
				} else if writeAcceptedTermsHeader == "" {
					fallbackAcceptedTermsHeader = received
				}
			}
		}
		if respHeader != nil && (spec.jar != nil || spec.capturedCookies != nil) {
			if parsedCookies := (&http.Response{Header: respHeader}).Cookies(); len(parsedCookies) > 0 {
				if spec.jar != nil {
					spec.jar.SetCookies(currentURL, parsedCookies)
				}
				if spec.cookieURLs != nil {
					*spec.cookieURLs = appendUniqueString(*spec.cookieURLs, currentURL.String())
				}
				if spec.capturedCookies != nil {
					for _, ck := range parsedCookies {
						if ck == nil || strings.TrimSpace(ck.Name) == "" {
							continue
						}
						cp := *ck
						*spec.capturedCookies = append(*spec.capturedCookies, CapturedTermsCookie{
							URL:    currentURL.String(),
							Cookie: &cp,
						})
					}
				}
			}
		}
		if readErr != nil {
			clear(body)
			if status == http.StatusTooManyRequests {
				rateErr := retryError(ErrRateLimited, respHeader)
				logNativeMailSetupRateLimited(ctx, currentURL, currentMethod, status, rateErr)
				return nil, respHeader, status, currentURL.String(), rateErr
			}
			if postWriteRedirect {
				return nil, respHeader, 0, currentURL.String(), ErrUpstreamService
			}
			return nil, respHeader, status, currentURL.String(), readErr
		}

		// Only the original operation can switch methods. A 303 follow-up has no payload.
		if spec.termsJSON && status == http.StatusMethodNotAllowed && currentMethod == http.MethodGet && bodyReader != nil {
			clear(body)
			writeAcceptedTermsHeader = ""
			currentMethod = http.MethodPost
			continue
		}

		if isFamilyRedirectStatus(status) {
			loc := ""
			if respHeader != nil {
				loc = respHeader.Get("Location")
			}
			clear(body)
			if status == http.StatusSeeOther && spec.isWrite {
				postWriteRedirect = true
				if spec.postWriteRedirected != nil {
					*spec.postWriteRedirected = true
				}
			}
			if hop >= maxNativeSetupRedirects {
				if postWriteRedirect {
					return nil, respHeader, 0, currentURL.String(), ErrUpstreamService
				}
				if spec.bridgeOnWebAuth && (strings.HasPrefix(currentURL.Path, "/setup/ws/1/") || strings.HasPrefix(currentURL.Path, "/setup/iosbuddy/") || strings.HasPrefix(currentURL.Path, "/setup/web/")) {
					return nil, respHeader, status, currentURL.String(), ErrNativeSetupBridgeRequired
				}
				return nil, respHeader, status, currentURL.String(), ErrUpstreamService
			}
			nextURL, safe := resolveSafeAppleRedirect(currentURL, loc, "icloud.com", "icloud.com.cn")
			if !safe {
				if postWriteRedirect {
					return nil, respHeader, 0, currentURL.String(), ErrUpstreamService
				}
				return nil, respHeader, status, currentURL.String(), ErrUpstreamService
			}
			if status == http.StatusSeeOther {
				currentMethod = http.MethodGet
				currentPayload = nil
			}
			if visited[currentMethod+" "+nextURL.String()] {
				if postWriteRedirect {
					return nil, respHeader, 0, currentURL.String(), ErrUpstreamService
				}
				if spec.bridgeOnWebAuth && (strings.HasPrefix(currentURL.Path, "/setup/ws/1/") || strings.HasPrefix(currentURL.Path, "/setup/iosbuddy/") || strings.HasPrefix(currentURL.Path, "/setup/web/")) {
					return nil, respHeader, status, currentURL.String(), ErrNativeSetupBridgeRequired
				}
				return nil, respHeader, status, currentURL.String(), ErrUpstreamService
			}
			if origin := nativeOriginFromEndpoint(nextURL.String()); origin != "" {
				c.setupOrigin = origin
			}
			currentURL = nextURL
			continue
		}

		if !postWriteRedirect && (status == 330 || status == http.StatusMisdirectedRequest) && hop < maxNativeSetupRedirects && currentOrigin != "" {
			mmeOrigin := nativeMMeSetupOrigin(respHeader)
			mmeURL, parseErr := url.Parse(mmeOrigin)
			if mmeOrigin != "" && parseErr == nil && !strings.EqualFold(mmeURL.Host, currentURL.Host) {
				nextURL := *currentURL
				nextURL.Scheme = "https"
				nextURL.Host = mmeURL.Host
				if !visited[currentMethod+" "+nextURL.String()] {
					clear(body)
					writeAcceptedTermsHeader = ""
					c.setupOrigin = mmeOrigin
					currentURL = &nextURL
					continue
				}
			}
		}

		if !postWriteRedirect && strings.HasSuffix(currentOrigin, ".icloud.com.cn") &&
			(status == http.StatusUnauthorized || status == http.StatusNotFound || (status == http.StatusNotImplemented && !(spec.termsJSON && spec.isWrite))) {
			c.setupOrigin = ""
			for _, key := range []string{"accountSettingsURL", "nativeSetupOrigin", "setupOrigin"} {
				if strings.HasSuffix(nativeOriginFromEndpoint(c.cache[key]), ".icloud.com.cn") {
					delete(c.cache, key)
				}
			}
			fallback := *currentURL
			fallback.Host = strings.TrimPrefix(nativeSetupGlobalOrigin, "https://")
			if !visitedGlobal && !retriedGlobal && hop < maxNativeSetupRedirects && !visited[currentMethod+" "+fallback.String()] {
				retriedGlobal = true
				clear(body)
				writeAcceptedTermsHeader = ""
				currentURL = &fallback
				continue
			}
		}

		if status == http.StatusTooManyRequests {
			clear(body)
			rateErr := retryError(ErrRateLimited, respHeader)
			logNativeMailSetupRateLimited(ctx, currentURL, currentMethod, status, rateErr)
			return nil, respHeader, status, currentURL.String(), rateErr
		}

		if postWriteRedirect && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
			// Once a write already completed with 303 See Other and switched to a read-only GET,
			// any non-429 failure on the follow-up GET (e.g. 401/403/404/500) must NOT be treated as a definite
			// pre-write rejection; force read-only confirmation on callers with status=0, ErrUpstreamService.
			clear(body)
			return nil, respHeader, 0, currentURL.String(), ErrUpstreamService
		}
		if strings.HasPrefix(u.Path, "/mailacct/v1/web/") || strings.HasPrefix(u.Path, "/setup/web/") {
			// A 400 can carry a definitive address rejection. Keep the body
			// for the mailbox parser instead of discarding it as a login error.
			if status == http.StatusBadRequest || status == http.StatusOK {
				return body, respHeader, status, currentURL.String(), nil
			}
		}
		if spec.bridgeOnWebAuth {
			if isNativeSetupBridgeStatus(status) && (!spec.isWrite || status < http.StatusInternalServerError) {
				clear(body)
				return nil, respHeader, status, currentURL.String(), ErrNativeSetupBridgeRequired
			}
		} else {
			if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusMisdirectedRequest || status == 450 {
				clear(body)
				return nil, respHeader, status, currentURL.String(), ErrNativeSessionExpired
			}
		}
		return body, respHeader, status, currentURL.String(), nil
	}
}

func isNativeSetupBridgeStatus(status int) bool {
	switch status {
	case 330,
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusPreconditionFailed,
		http.StatusMisdirectedRequest,
		450,
		http.StatusInternalServerError:
		return true
	default:
		return false
	}
}

func hasNonEmptySettingsValue(val any, depth int) bool {
	if depth > 6 {
		return false
	}
	switch typed := val.(type) {
	case nil:
		return false
	case map[string]any:
		return hasNonEmptySettingsMap(typed, depth+1)
	case []any:
		for _, item := range typed {
			if hasNonEmptySettingsValue(item, depth+1) {
				return true
			}
		}
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	default:
		return true
	}
}

func hasNonEmptySettingsMap(m map[string]any, depth int) bool {
	if len(m) == 0 || depth > 6 {
		return false
	}
	for _, val := range m {
		if hasNonEmptySettingsValue(val, depth) {
			return true
		}
	}
	return false
}

func nativeStatusCodeValue(v any) (int64, bool) {
	switch value := v.(type) {
	case int:
		return int64(value), true
	case int8:
		return int64(value), true
	case int16:
		return int64(value), true
	case int32:
		return int64(value), true
	case int64:
		return value, true
	case uint:
		if uint64(value) <= math.MaxInt64 {
			return int64(value), true
		}
	case uint8:
		return int64(value), true
	case uint16:
		return int64(value), true
	case uint32:
		return int64(value), true
	case uint64:
		if value <= math.MaxInt64 {
			return int64(value), true
		}
	case float32:
		f := float64(value)
		if !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && f >= math.MinInt64 && f < float64(uint64(1)<<63) {
			return int64(f), true
		}
	case float64:
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value == math.Trunc(value) && value >= math.MinInt64 && value < float64(uint64(1)<<63) {
			return int64(value), true
		}
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return n, true
		}
		if f, err := value.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && f >= math.MinInt64 && f < float64(uint64(1)<<63) {
			return int64(f), true
		}
	case string:
		raw := strings.TrimSpace(value)
		if raw == "" {
			return 0, false
		}
		for _, r := range raw {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

func nativeStatusCodeIs(block map[string]any, key string) bool {
	value, ok := nativeStatusCodeValue(block[key])
	return ok && value == 4
}

func nativeAccountUnactivatedStatus(doc, mobileme map[string]any) bool {
	checkContainer := func(container map[string]any) bool {
		if container == nil {
			return false
		}
		if nativeStatusCodeIs(plusMap(container["appleAccountInfo"]), "statusCode") {
			return true
		}
		if account := plusMap(container["com.apple.Dataclass.Account"]); account != nil {
			if nativeStatusCodeIs(account, "accountStatusCode") || nativeStatusCodeIs(account, "statusCode") {
				return true
			}
		}
		return false
	}
	if checkContainer(doc) || checkContainer(mobileme) || checkContainer(plusMap(doc["com.apple.mobileme"])) {
		return true
	}
	for _, block := range nativeSettingsBlocks(doc) {
		if checkContainer(block) {
			return true
		}
	}
	return false
}

func hasValidNativeAccountSettings(doc map[string]any, extracted map[string]string) bool {
	if doc == nil {
		return false
	}
	if ok, isBool := doc["success"].(bool); isBool && !ok {
		return false
	}
	if doc["error"] != nil || doc["errorCode"] != nil {
		return false
	}
	for _, key := range []string{
		"nativeTermsUpdateNeeded",
		"nativeICloudAlias",
		"mailPrimaryEmail",
		"mailHostname",
		"accountSettingsURL",
		"nativeMCCGatewayURL",
		"premiumMailSettingsURL",
	} {
		if strings.TrimSpace(extracted[key]) != "" {
			return true
		}
	}
	if _, isBool := doc["isRepairNeeded"].(bool); isBool {
		return true
	}
	mobileme := plusMap(plusMap(doc["delegates"])["com.apple.mobileme"])
	if nativeAccountUnactivatedStatus(doc, mobileme) {
		return true
	}
	if nativeInspectHasTermsSignal(doc, mobileme) {
		return true
	}
	for _, key := range []string{
		"appleAccountInfo",
		"dsInfo",
		"delegates",
		"webservices",
		"tokens",
		"iCloudInfo",
		"config",
		"storageUsageInfo",
		"storageUsageByMedia",
	} {
		if hasNonEmptySettingsMap(plusMap(doc[key]), 0) {
			return true
		}
	}
	for key, val := range doc {
		if strings.HasPrefix(key, "com.apple.") && hasNonEmptySettingsMap(plusMap(val), 0) {
			return true
		}
	}
	return false
}

func (c *ICloudMailSetupClient) Inspect(ctx context.Context) (NativeICloudSetupStatus, error) {
	c.confirmedTermsStatus = nil
	endpoint := c.cache["accountSettingsURL"]
	if endpoint == "" {
		endpoint = storageSettingsURL
	}
	body, _, status, finalURL, reqErr := c.doRequest(ctx, http.MethodPost, endpoint, nil, false)
	defer clear(body)
	if reqErr != nil {
		if errors.Is(reqErr, ErrNativeSessionExpired) && isNativeSetupBridgeStatus(status) &&
			status != http.StatusUnauthorized &&
			status != http.StatusForbidden &&
			status != http.StatusMisdirectedRequest &&
			status != 450 {
			return NativeICloudSetupStatus{}, ErrNativeSetupBridgeRequired
		}
		return NativeICloudSetupStatus{}, reqErr
	}
	if status == http.StatusConflict {
		doc, ok := plusDocument(body)
		if !ok || !nativeTermsConflict(doc) {
			return NativeICloudSetupStatus{}, ErrNativeSetupBridgeRequired
		}
		extracted := nativeSettingsCache(doc)
		c.cache["nativeTermsUpdateNeeded"] = "true"
		c.cache["nativeAccountActivated"] = "false"
		mailExplicitlyDisabled := extracted["mailAvailable"] == "false"
		hasMailbox := false
		var icloudEmail string
		if mailExplicitlyDisabled {
			c.MarkMailExplicitlyDisabled()
		} else {
			for _, candidate := range []string{
				extracted["nativeICloudAlias"],
				extracted["mailPrimaryEmail"],
				extracted["mailUsername"],
			} {
				if addr, valid := nativeICloudEmail(candidate); valid {
					hasMailbox = true
					icloudEmail = addr
					break
				}
			}
			if hasMailbox {
				c.cache["mailAvailable"] = "true"
				c.cache["nativeICloudAlias"] = icloudEmail
				if c.cache["mailPrimaryEmail"] == "" {
					c.cache["mailPrimaryEmail"] = icloudEmail
				}
			} else {
				priorKnownAddr := ""
				for _, key := range []string{"nativeICloudAlias", "mailPrimaryEmail"} {
					if addr, valid := nativeICloudEmail(c.cache[key]); valid {
						priorKnownAddr = addr
						break
					}
				}
				if priorKnownAddr == "" {
					delete(c.cache, "mailAvailable")
				}
			}
		}
		return NativeICloudSetupStatus{
			TermsUpdateNeeded:      true,
			HasICloudMailbox:       hasMailbox,
			ICloudEmail:            icloudEmail,
			PrimaryEmail:           c.inspectedPrimaryEmail(doc, extracted["mailPrimaryEmail"]),
			MCCGatewayURL:          c.mccGatewayURL,
			SetupOrigin:            c.activeSetupOrigin(),
			Region:                 c.region(),
			ServiceDataURLs:        c.ServiceDataURLs(),
			MailExplicitlyDisabled: mailExplicitlyDisabled,
		}, nil
	}
	if status != http.StatusOK {
		if isNativeSetupBridgeStatus(status) {
			return NativeICloudSetupStatus{}, ErrNativeSetupBridgeRequired
		}
		return NativeICloudSetupStatus{}, ErrUpstreamService
	}
	doc, ok := plusDocument(body)
	if !ok {
		return NativeICloudSetupStatus{}, ErrNativeSetupBridgeRequired
	}
	extracted := nativeSettingsCache(doc)
	if !hasValidNativeAccountSettings(doc, extracted) {
		return NativeICloudSetupStatus{}, ErrNativeSetupBridgeRequired
	}

	if origin := nativeOriginFromEndpoint(finalURL); origin != "" && origin != nativeSetupGlobalOrigin {
		c.setupOrigin = origin
	}

	priorExplicitlyDisabled := strings.EqualFold(strings.TrimSpace(c.cache["mailAvailable"]), "false")
	priorKnownMailbox := ""
	priorURLsSnapshot := c.ServiceDataURLs()
	if !priorExplicitlyDisabled {
		for _, key := range []string{"nativeICloudAlias", "mailPrimaryEmail"} {
			if addr, valid := nativeICloudEmail(c.cache[key]); valid {
				priorKnownMailbox = addr
				break
			}
		}
	}

	for _, staleKey := range []string{
		"nativeTermsUpdateNeeded",
		"mailAvailable",
		"mailPrimaryEmail",
		"mailUsername",
		"mailHostname",
		"mailPort",
		"mailAuthToken",
		"mailMMEAuthToken",
		"nativeICloudAlias",
	} {
		delete(c.cache, staleKey)
	}
	for k, v := range extracted {
		c.cache[k] = v
	}
	if clean := nativeCleanAppleServiceURL(c.cache["nativeMCCGatewayURL"], "icloud.com", "icloud.com.cn"); clean != "" {
		c.mccGatewayURL = clean
	}
	for _, key := range []string{"accountSettingsURL", "nativeSetupOrigin", "setupOrigin"} {
		if origin := nativeOriginFromEndpoint(c.cache[key]); origin != "" {
			c.setupOrigin = origin
			break
		}
	}
	if acctWS := plusMap(plusMap(doc["webservices"])["account"]); acctWS != nil {
		if origin := nativeOriginFromEndpoint(nativeSettingText(acctWS, "url", "serviceURL")); origin != "" {
			c.setupOrigin = origin
		}
	}

	topAccepted := delegateAccepted(doc)
	mobileme := plusMap(plusMap(doc["delegates"])["com.apple.mobileme"])
	mobilemeAccepted := mobileme == nil || delegateAccepted(mobileme)
	activated := topAccepted && mobilemeAccepted
	unactivated := nativeAccountUnactivatedStatus(doc, mobileme)
	if unactivated {
		activated = false
	}

	termsNeeded := extracted["nativeTermsUpdateNeeded"] == "true"
	if isRepair, ok := doc["isRepairNeeded"].(bool); ok && isRepair {
		termsNeeded = true
	} else if nativeInspectHasTermsSignal(doc, mobileme) {
		termsNeeded = true
	}
	if !activated && extracted["nativeTermsUpdateNeeded"] != "false" {
		termsNeeded = true
	}
	if unactivated {
		termsNeeded = true
	}
	if termsNeeded {
		activated = false
	}

	primaryEmail := c.inspectedPrimaryEmail(doc, extracted["mailPrimaryEmail"])

	var icloudEmail string
	hasMailbox := false
	mailExplicitlyDisabled := extracted["mailAvailable"] == "false"
	if !mailExplicitlyDisabled {
		for _, candidate := range []string{
			extracted["nativeICloudAlias"],
			extracted["mailPrimaryEmail"],
			extracted["mailUsername"],
			nativeSettingText(plusMap(doc["appleAccountInfo"]), "primaryEmail", "appleId"),
			nativeSettingText(plusMap(doc["dsInfo"]), "primaryEmail", "appleId"),
		} {
			if addr, valid := nativeICloudEmail(candidate); valid {
				hasMailbox = true
				icloudEmail = addr
				break
			}
		}
	}
	if primaryEmail == "" && icloudEmail != "" {
		primaryEmail = icloudEmail
	}

	if termsNeeded {
		c.cache["nativeTermsUpdateNeeded"] = "true"
	} else {
		c.cache["nativeTermsUpdateNeeded"] = "false"
	}
	if hasMailbox {
		c.cache["mailAvailable"] = "true"
		if icloudEmail != "" && c.cache["nativeICloudAlias"] == "" {
			c.cache["nativeICloudAlias"] = icloudEmail
		}
	} else if mailExplicitlyDisabled || (!termsNeeded && activated) {
		c.MarkMailExplicitlyDisabled()
	} else if priorKnownMailbox != "" {
		c.RestoreConfirmedMailbox(priorKnownMailbox, priorURLsSnapshot)
	} else {
		delete(c.cache, "mailAvailable")
	}
	if activated {
		c.cache["nativeAccountActivated"] = "true"
	} else {
		c.cache["nativeAccountActivated"] = "false"
	}
	c.inspected = true

	region := c.region()
	if c.mccGatewayURL != "" && strings.Contains(strings.ToLower(c.mccGatewayURL), ".icloud.com.cn") {
		region = "cn"
	}

	return NativeICloudSetupStatus{
		AccountActivated:       activated,
		TermsUpdateNeeded:      termsNeeded,
		HasICloudMailbox:       hasMailbox,
		ICloudEmail:            icloudEmail,
		PrimaryEmail:           primaryEmail,
		MCCGatewayURL:          c.mccGatewayURL,
		SetupOrigin:            c.activeSetupOrigin(),
		Region:                 region,
		ServiceDataURLs:        c.ServiceDataURLs(),
		MailExplicitlyDisabled: mailExplicitlyDisabled,
	}, nil
}

func (c *ICloudMailSetupClient) inspectedPrimaryEmail(doc map[string]any, mailPrimary string) string {
	for _, candidate := range []string{
		mailPrimary,
		nativeSettingText(doc, "primaryEmail"),
		nativeSettingText(plusMap(doc["appleAccountInfo"]), "primaryEmail", "appleId"),
		nativeSettingText(plusMap(doc["dsInfo"]), "primaryEmail", "appleId"),
		c.session.AppleID,
	} {
		if addr, valid := nativeEmail(candidate); valid {
			return addr
		}
	}
	return ""
}

func nativeTermsConflict(doc map[string]any) bool {
	for _, key := range []string{"ErrorID", "Body", "localizedError", "errorCode"} {
		if strings.Contains(strings.ToUpper(plusText(doc[key])), "TERMS_OF_SERVICE") {
			return true
		}
	}
	for _, key := range []string{"description", "message"} {
		msg := strings.ToLower(plusText(doc[key]))
		if strings.Contains(msg, "accept the tos") || strings.Contains(msg, "terms") || strings.Contains(msg, "privacy") {
			return true
		}
	}
	return nativeInspectHasTermsSignal(doc, nil)
}

func nativeInspectHasTermsSignal(doc, mobileme map[string]any) bool {
	for _, block := range []map[string]any{mobileme, doc} {
		if block == nil {
			continue
		}
		for _, key := range []string{"status-message", "statusMessage", "message", "error"} {
			low := strings.ToLower(strings.TrimSpace(plusText(block[key])))
			if strings.Contains(low, "term") || strings.Contains(low, "privacy") || strings.Contains(low, "agreement") {
				return true
			}
		}
	}
	return false
}

func parseNativeTermsVersion(value any) (int, bool) {
	switch v := value.(type) {
	case json.Number:
		return parseNativeTermsVersion(v.String())
	case string:
		n, err := strconv.ParseUint(v, 10, strconv.IntSize-1)
		if err == nil && n > 0 && v[0] != '0' {
			return int(n), true
		}
	case int, int64, uint64:
		if n, ok := plusAmount(v); ok && n > 0 && n <= math.MaxInt {
			return int(n), true
		}
	}
	return 0, false
}

func (c *ICloudMailSetupClient) setupActionURL(origin, path string) string {
	q := url.Values{}
	q.Set("clientBuildNumber", nativeSetupClientBuildNumber)
	q.Set("clientMasteringNumber", nativeSetupClientMasteringNum)
	clientID := strings.TrimSpace(c.cache["nativeClientID"])
	if clientID == "" {
		clientID = strings.TrimSpace(lookupFamilyHeader(c.headers, "X-Mme-Device-Id"))
	}
	if clientID == "" {
		clientID = strings.TrimSpace(c.session.ADSID)
	}
	if clientID != "" {
		q.Set("clientId", clientID)
	}
	if dsid := numericDSID(c.session.DSID); dsid != "" {
		q.Set("dsid", dsid)
	}
	return origin + path + "?" + q.Encode()
}

func (c *ICloudMailSetupClient) AcceptTerms(ctx context.Context, locale string) (retErr error) {
	c.confirmedTermsStatus = nil
	c.acceptedTermsHeader = ""
	c.termsCookieJar = nil
	c.termsCookieURLs = nil
	c.termsCookies = nil
	defer func() {
		if retErr != nil {
			c.acceptedTermsHeader = ""
			c.termsCookieJar = nil
			c.termsCookieURLs = nil
			c.termsCookies = nil
		}
		if retErr == nil && c.confirmedTermsStatus == nil {
			c.inspected = false
		}
	}()
	locale = strings.TrimSpace(locale)
	if locale == "" {
		locale = strings.TrimSpace(lookupFamilyHeader(c.headers, "X-Apple-Locale"))
	}
	if locale == "" {
		locale = strings.TrimSpace(lookupFamilyHeader(c.headers, "X-Apple-I-Locale"))
	}
	if locale == "" {
		locale = primaryLanguage(lookupFamilyHeader(c.headers, "Accept-Language"))
	}
	if locale == "" {
		country := strings.TrimSpace(lookupFamilyHeader(c.headers, "X-Apple-I-Country"))
		if country == "" {
			country = strings.TrimSpace(lookupFamilyHeader(c.headers, "X-MMe-Country"))
		}
		if country == "" {
			country = strings.TrimSpace(c.cache["nativeCountry"])
		}
		if country == "" && c.isChinaPartition() {
			country = "CN"
		}
		_, defaultLang, _, _, _ := CountryLocaleDefaults(country)
		locale = defaultLang
	}
	locale = strings.ToLower(strings.ReplaceAll(locale, "_", "-"))

	origin := c.activeSetupOrigin()
	getTermsBody, err := json.Marshal(map[string]string{"locale": locale})
	if err != nil {
		return ErrUpstreamService
	}
	fallbackBuddy := func(status int) error {
		// A second 405 exhausts the two supported methods for this operation.
		if status == http.StatusMethodNotAllowed || !isDefinitePreWriteStatus(status) {
			return ErrUpstreamService
		}
		c.acceptedTermsHeader = ""
		c.termsCookieJar = nil
		c.termsCookieURLs = nil
		c.termsCookies = nil
		return c.acceptTermsViaIOSBuddy(ctx)
	}

	respBody, _, status, targetURL, err := c.doRequestSpec(ctx, http.MethodGet, c.setupActionURL(origin, nativeGetTermsPath), getTermsBody, nativeSetupRequestSpec{
		bridgeOnWebAuth: true,
		termsJSON:       true,
	})
	defer clear(respBody)
	if err != nil {
		if errors.Is(err, ErrNativeSetupBridgeRequired) {
			return fallbackBuddy(status)
		}
		return err
	}
	if status < 200 || status >= 300 {
		return ErrUpstreamService
	}
	if resolvedOrigin := nativeOriginFromEndpoint(targetURL); resolvedOrigin != "" {
		origin = resolvedOrigin
		c.setupOrigin = resolvedOrigin
	}

	termsDoc, ok := plusDocument(respBody)
	if !ok {
		return ErrUpstreamService
	}
	if rejected, ambiguous := classifyTermsRepairDoneDoc(termsDoc); rejected || ambiguous {
		return ErrUpstreamService
	}
	rawVersion, nested := plusMap(termsDoc["iCloudTerms"])["version"]
	if !nested {
		rawVersion = termsDoc["version"]
	}
	version, ok := parseNativeTermsVersion(rawVersion)
	if !ok {
		return ErrUpstreamService
	}
	if top, present := termsDoc["version"]; nested && present {
		if other, valid := parseNativeTermsVersion(top); !valid || other != version {
			return ErrUpstreamService
		}
	}

	isChina := c.isChinaPartition()
	// 条款文档的 country 是账号注册国，不是服务分区：仅在没有主机级证据时才作回退。
	if _, hostKnown := c.hostPartitionEvidence(); !hostKnown {
		if country := strings.ToUpper(strings.TrimSpace(plusText(termsDoc["country"]))); country != "" {
			isChina = country == "CN" || country == "CHN"
		}
	}

	_ = strings.TrimSpace(plusText(termsDoc["gcbdPrivacyNoticeContent"]))
	_ = strings.TrimSpace(plusText(termsDoc["gcbdPrivacyNoticeMessage"]))
	_ = strings.TrimSpace(plusText(termsDoc["applePrivacyNoticeContent"]))
	_ = strings.TrimSpace(plusText(termsDoc["applePrivacyNoticeMessage"]))
	showGCBD, hasShowGCBD := termsDoc["showGcbdPrivacyNotice"].(bool)
	showApple, hasShowApple := termsDoc["showApplePrivacyNotice"].(bool)

	var requireGCBD, requireApple bool
	if isChina {
		requireGCBD = !hasShowGCBD || showGCBD
		requireApple = showApple
	} else {
		if hasShowApple {
			requireApple = showApple
		} else {
			requireApple = true
		}
		requireGCBD = showGCBD
	}

	repairPayload := map[string]any{
		"acceptedICloudTerms": version,
	}
	if requireGCBD {
		repairPayload["gcbdPrivacyNoticeAccepted"] = true
	}
	if requireApple {
		repairPayload["applePrivacyNoticeAccepted"] = true
	}

	repairBody, err := json.Marshal(repairPayload)
	if err != nil {
		return ErrUpstreamService
	}
	repairRedirected := false
	repairJar, jarErr := cookiejar.New(nil)
	if jarErr != nil {
		return ErrUpstreamService
	}
	var repairCookieURLs []string
	var repairCapturedCookies []CapturedTermsCookie
	doneResp, doneHeader, doneStatus, _, err := c.doRequestSpec(ctx, http.MethodGet, c.setupActionURL(origin, nativeRepairDonePath), repairBody, nativeSetupRequestSpec{
		bridgeOnWebAuth:     true,
		termsJSON:           true,
		isWrite:             true,
		postWriteRedirected: &repairRedirected,
		jar:                 repairJar,
		cookieURLs:          &repairCookieURLs,
		capturedCookies:     &repairCapturedCookies,
	})
	defer clear(doneResp)
	capturedHeader := ""
	if doneHeader != nil {
		capturedHeader = strings.TrimSpace(doneHeader.Get("X-Apple-I-Accepted-Terms"))
	}
	publishRepairCapture := func() {
		if capturedHeader != "" {
			c.acceptedTermsHeader = capturedHeader
		}
		if len(repairCookieURLs) > 0 {
			c.termsCookieJar = repairJar
			c.termsCookieURLs = append([]string(nil), repairCookieURLs...)
		}
		if len(repairCapturedCookies) > 0 {
			c.termsCookies = append([]CapturedTermsCookie(nil), repairCapturedCookies...)
		}
	}
	if err != nil {
		if !repairRedirected && isDefinitePreWriteStatus(doneStatus) && errors.Is(err, ErrNativeSetupBridgeRequired) {
			return fallbackBuddy(doneStatus)
		}
		if errors.Is(err, ErrRateLimited) || errors.Is(err, ErrNativeSessionExpired) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if confirmErr := c.resolveAmbiguousTermsSubmit(ctx, err); confirmErr != nil {
			return confirmErr
		}
		publishRepairCapture()
		return nil
	}
	if doneStatus < http.StatusOK || doneStatus >= http.StatusMultipleChoices {
		if confirmErr := c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService); confirmErr != nil {
			return confirmErr
		}
		publishRepairCapture()
		return nil
	}
	if repairRedirected {
		// The write already returned 303 See Other and switched to a read-only GET;
		// never interpret the follow-up GET payload as a pre-write rejection or blindly assume commit.
		if confirmErr := c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService); confirmErr != nil {
			return confirmErr
		}
		publishRepairCapture()
		return nil
	}
	if trimmed := bytes.TrimSpace(doneResp); len(trimmed) > 0 {
		doc, ok := plusDocument(trimmed)
		if !ok {
			if confirmErr := c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService); confirmErr != nil {
				return confirmErr
			}
			publishRepairCapture()
			return nil
		}
		explicitReject, ambiguousTerms := classifyTermsRepairDoneDoc(doc)
		if ambiguousTerms {
			if confirmErr := c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService); confirmErr != nil {
				return confirmErr
			}
			publishRepairCapture()
			return nil
		}
		if explicitReject {
			return ErrNativeSetupBridgeRequired
		}
	}
	publishRepairCapture()
	return nil
}

func classifyTermsRepairDoneDoc(doc map[string]any) (explicitReject bool, ambiguous bool) {
	if doc == nil {
		return false, true
	}
	hasErrText := hasMeaningfulDocError(doc)
	weirdErrField := doc["error"] != nil && !hasErrText

	rawSuccess, hasSuccess := doc["success"]
	successBool, successIsBool := rawSuccess.(bool)
	if hasSuccess && !successIsBool {
		return false, true
	}

	rawStatus, hasStatus := doc["status"]
	statusCode, statusOK := familyNumericStatus(rawStatus)
	if hasStatus && !statusOK {
		return false, true
	}
	statusPositive := hasStatus && statusOK && (statusCode == 0 || (statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices))
	statusNegative := hasStatus && statusOK && !statusPositive

	positive := (hasSuccess && successIsBool && successBool) || statusPositive
	negative := (hasSuccess && successIsBool && !successBool) || statusNegative || hasErrText
	if positive && negative {
		return false, true
	}
	if !positive && weirdErrField && !negative {
		return false, true
	}
	if !positive && negative {
		return true, false
	}
	return false, false
}

func (c *ICloudMailSetupClient) resolveAmbiguousTermsSubmit(ctx context.Context, fallback error) error {
	if confirmed, confirmErr := c.confirmTermsAcceptedReadOnly(ctx); confirmed {
		return nil
	} else if confirmErr != nil {
		return confirmErr
	}
	if fallback != nil && !errors.Is(fallback, ErrNativeSetupBridgeRequired) {
		return fallback
	}
	return ErrUpstreamService
}

func (c *ICloudMailSetupClient) confirmTermsAcceptedReadOnly(ctx context.Context) (bool, error) {
	probe := *c
	probe.confirmedTermsStatus = nil
	probe.acceptedTermsHeader = ""
	probe.termsCookieJar = nil
	probe.termsCookieURLs = nil
	probe.termsCookies = nil
	probe.cache = c.ServiceDataURLs()
	delete(probe.cache, "nativeTermsUpdateNeeded")
	delete(probe.cache, "nativeAccountActivated")
	inspected, inspectErr := probe.Inspect(ctx)
	if inspectErr != nil {
		if errors.Is(inspectErr, ErrRateLimited) || errors.Is(inspectErr, ErrNativeSessionExpired) || ctx.Err() != nil {
			return false, inspectErr
		}
		return false, nil
	}
	if inspected.AccountActivated && !inspected.TermsUpdateNeeded {
		c.cache = probe.cache
		c.cache["nativeTermsUpdateNeeded"] = "false"
		c.cache["nativeAccountActivated"] = "true"
		c.mccGatewayURL = probe.mccGatewayURL
		c.setupOrigin = probe.setupOrigin
		c.inspected = probe.inspected
		inspected.ServiceDataURLs = c.ServiceDataURLs()
		statusCopy := inspected
		c.confirmedTermsStatus = &statusCopy
		return true, nil
	}
	return false, nil
}

type iosBuddyXMLUIDoc struct {
	validXMLUI   bool
	hasAlert     bool
	agreeURL     string
	choiceURL    string
	choiceMethod string
	bmlSession   string
}

func isIOSBuddyAuxiliaryChoice(meta, rawURL string) bool {
	for _, token := range []string{
		"cancel", "back", "decline", "disagree", "notnow", "not_now", "not-now",
		"skip", "later", "dismiss", "learnmore", "learn_more", "learn-more",
		"moreinfo", "more_info", "more-info", "detail", "about", "help", "faq",
		"support", "print", "email", "send", "share", "termsgcbd", "terms_gcbd",
		"termschinalearnmore", "viewterms", "view_terms", "readmore", "read_more",
	} {
		if strings.Contains(meta, token) || strings.Contains(rawURL, token) {
			return true
		}
	}
	return false
}

func isIOSBuddyBlockingAlert(attrs []xml.Attr) bool {
	for _, attr := range attrs {
		val := strings.TrimSpace(attr.Value)
		if strings.EqualFold(attr.Name.Local, "style") && strings.EqualFold(val, "sheet") {
			return false
		}
		if strings.EqualFold(attr.Name.Local, "id") && strings.EqualFold(val, "termsConfirmation") {
			return false
		}
	}
	return true
}

func isIOSBuddyPrimaryChoice(meta, rawURL string) bool {
	for _, token := range []string{
		"agree", "accept", "continue", "next", "submit", "primary", "default", "done",
		"/accountrepair", "/agree",
	} {
		if strings.Contains(meta, token) || strings.Contains(rawURL, token) {
			return true
		}
	}
	return false
}

func parseIOSBuddyTermsXMLUI(body []byte) iosBuddyXMLUIDoc {
	var parsed iosBuddyXMLUIDoc
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return iosBuddyXMLUIDoc{}
	}
	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	dec.Entity = xml.HTMLEntity
	seenFirstElement := false
	seenRootXMLUI := false
	closedRootXMLUI := false
	elementDepth := 0
	alertDepth := 0
	var alertNonBlockingStack []bool
	hasOuterBMLSession := false
	lockedPrimaryChoice := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return iosBuddyXMLUIDoc{}
		}
		switch typed := tok.(type) {
		case xml.CharData:
			if (!seenFirstElement || closedRootXMLUI || elementDepth == 0) && len(bytes.TrimSpace(typed)) > 0 {
				return iosBuddyXMLUIDoc{}
			}
		case xml.StartElement:
			if closedRootXMLUI {
				return iosBuddyXMLUIDoc{}
			}
			tag := strings.ToLower(typed.Name.Local)
			if !seenFirstElement {
				seenFirstElement = true
				if tag != "xmlui" {
					return iosBuddyXMLUIDoc{}
				}
				seenRootXMLUI = true
			} else if tag == "xmlui" {
				return iosBuddyXMLUIDoc{}
			}
			elementDepth++
			switch tag {
			case "alert":
				alertNonBlockingStack = append(alertNonBlockingStack, !isIOSBuddyBlockingAlert(typed.Attr))
				alertDepth++
			case "button":
				if alertDepth > 0 && len(alertNonBlockingStack) > 0 {
					for _, attr := range typed.Attr {
						if strings.EqualFold(attr.Name.Local, "name") && strings.EqualFold(strings.TrimSpace(attr.Value), "agree") {
							alertNonBlockingStack[len(alertNonBlockingStack)-1] = true
						}
					}
				}
			case "clientinfo":
				if alertDepth > 0 {
					continue
				}
				for _, attr := range typed.Attr {
					if strings.EqualFold(attr.Name.Local, "agreeurl") && strings.TrimSpace(attr.Value) != "" && parsed.agreeURL == "" {
						parsed.agreeURL = strings.TrimSpace(attr.Value)
					}
				}
			case "serverinfo":
				for _, attr := range typed.Attr {
					if strings.EqualFold(attr.Name.Local, "session") && strings.TrimSpace(attr.Value) != "" {
						if alertDepth == 0 {
							parsed.bmlSession = strings.TrimSpace(attr.Value)
							hasOuterBMLSession = true
						} else if !hasOuterBMLSession {
							parsed.bmlSession = strings.TrimSpace(attr.Value)
						}
					}
				}
			case "choice":
				if alertDepth > 0 {
					continue
				}
				var rawURL, method string
				var metaParts []string
				for _, attr := range typed.Attr {
					switch strings.ToLower(attr.Name.Local) {
					case "url":
						rawURL = strings.TrimSpace(attr.Value)
					case "httpmethod":
						method = strings.ToUpper(strings.TrimSpace(attr.Value))
					case "id", "style", "title", "label", "name", "type", "role":
						if v := strings.ToLower(strings.TrimSpace(attr.Value)); v != "" {
							metaParts = append(metaParts, v)
						}
					}
				}
				lowerURL := strings.ToLower(rawURL)
				meta := strings.Join(metaParts, " ")
				if rawURL == "" || isIOSBuddyAuxiliaryChoice(meta, lowerURL) {
					continue
				}
				if method == "" {
					method = http.MethodPost
				}
				primary := isIOSBuddyPrimaryChoice(meta, lowerURL)
				if parsed.choiceURL == "" ||
					(parsed.choiceMethod != http.MethodPost && method == http.MethodPost) ||
					(!lockedPrimaryChoice && primary && method == http.MethodPost) {
					parsed.choiceURL = rawURL
					parsed.choiceMethod = method
					if primary && method == http.MethodPost {
						lockedPrimaryChoice = true
					}
				}
			}
		case xml.EndElement:
			if strings.EqualFold(typed.Name.Local, "alert") && alertDepth > 0 {
				alertDepth--
				if n := len(alertNonBlockingStack); n > 0 {
					nonBlocking := alertNonBlockingStack[n-1]
					alertNonBlockingStack = alertNonBlockingStack[:n-1]
					if !nonBlocking {
						parsed.hasAlert = true
					}
				}
			}
			if elementDepth > 0 {
				elementDepth--
				if elementDepth == 0 && seenRootXMLUI {
					closedRootXMLUI = true
				}
			}
		}
	}
	if !seenRootXMLUI || !closedRootXMLUI || elementDepth != 0 {
		return iosBuddyXMLUIDoc{}
	}
	parsed.validXMLUI = true
	return parsed
}

func resolveIOSBuddyTarget(baseEndpoint, nextRef string) (string, bool) {
	baseURL, ok := allowedAppleURL(baseEndpoint, "icloud.com", "icloud.com.cn")
	if !ok {
		baseURL, ok = allowedAppleURL(nativeSetupGlobalOrigin, "icloud.com")
		if !ok {
			return "", false
		}
	}
	resolved, safe := resolveSafeAppleRedirect(baseURL, strings.TrimSpace(nextRef), "icloud.com", "icloud.com.cn")
	if !safe || resolved == nil || strings.Contains(resolved.String(), "$") {
		return "", false
	}
	return resolved.String(), true
}

// acceptTermsViaIOSBuddy signs pending iCloud & GCBD/Apple privacy terms via the native
// iOS/macOS Setup Assistant XMLUI flow (/setup/iosbuddy/ui/genericTermsUI -> choice -> agreeUrl)
// using pure MMe Basic Auth without requiring web cookies, password re-entry, or 2FA.
func (c *ICloudMailSetupClient) acceptTermsViaIOSBuddy(ctx context.Context) (retErr error) {
	initPayload, err := plist.Marshal(map[string]any{"format": "plist"}, plist.XMLFormat)
	if err != nil {
		return ErrUpstreamService
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return ErrUpstreamService
	}
	var buddyCookieURLs []string
	var buddyCapturedCookies []CapturedTermsCookie
	capturedHeader := ""
	defer func() {
		if retErr != nil {
			return
		}
		if capturedHeader != "" {
			c.acceptedTermsHeader = capturedHeader
		}
		if len(buddyCookieURLs) > 0 {
			c.termsCookieJar = jar
			c.termsCookieURLs = append([]string(nil), buddyCookieURLs...)
		}
		if len(buddyCapturedCookies) > 0 {
			c.termsCookies = append([]CapturedTermsCookie(nil), buddyCapturedCookies...)
		}
	}()

	startOrigin := c.activeSetupOrigin()
	startURL := startOrigin + "/setup/iosbuddy/ui/genericTermsUI"
	triedGlobal := false
	spec := nativeSetupRequestSpec{
		bridgeOnWebAuth: true,
		attemptedGlobal: &triedGlobal,
		contentType:     "application/x-plist",
		accept:          "application/x-plist, text/xml, */*",
		jar:             jar,
		cookieURLs:      &buddyCookieURLs,
		capturedCookies: &buddyCapturedCookies,
	}
	body, _, status, currentURL, reqErr := c.doRequestSpec(ctx, http.MethodPost, startURL, initPayload, spec)
	if reqErr != nil && !errors.Is(reqErr, ErrNativeSetupBridgeRequired) {
		clear(body)
		return reqErr
	}
	if (reqErr != nil || status < 200 || status >= 300) && !triedGlobal && startOrigin != nativeSetupGlobalOrigin && isDefinitePreWriteStatus(status) {
		clear(body)
		c.setupOrigin = ""
		startURL = nativeSetupGlobalOrigin + "/setup/iosbuddy/ui/genericTermsUI"
		body, _, status, currentURL, reqErr = c.doRequestSpec(ctx, http.MethodPost, startURL, initPayload, spec)
	}
	if reqErr != nil {
		clear(body)
		return reqErr
	}
	if status < 200 || status >= 300 {
		clear(body)
		return ErrNativeSetupBridgeRequired
	}
	if currentURL == "" {
		currentURL = startURL
	}

	var bmlSession string
	var bmlOrigin string
	submittedAgree := false
	seenActions := make(map[string]bool, 6)

	for step := 0; step < 6; step++ {
		parsed := parseIOSBuddyTermsXMLUI(body)
		clear(body)
		body = nil
		currentSetupOrigin := nativeOriginFromEndpoint(currentURL)
		if currentSetupOrigin != "" {
			c.setupOrigin = currentSetupOrigin
		}
		currentHTTPSOrigin := appleHTTPSOrigin(currentURL)
		if !parsed.validXMLUI {
			if submittedAgree {
				return c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService)
			}
			return ErrNativeSetupBridgeRequired
		}
		if parsed.hasAlert {
			if submittedAgree {
				return c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService)
			}
			return ErrNativeSetupBridgeRequired
		}
		if parsed.bmlSession != "" {
			if currentHTTPSOrigin != "" {
				bmlSession = parsed.bmlSession
				bmlOrigin = currentHTTPSOrigin
			} else {
				bmlSession = ""
				bmlOrigin = ""
			}
		} else if bmlOrigin != "" && (currentHTTPSOrigin == "" || !strings.EqualFold(bmlOrigin, currentHTTPSOrigin)) {
			bmlSession = ""
			bmlOrigin = ""
		}

		if parsed.agreeURL != "" {
			if submittedAgree {
				return c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService)
			}
			target, ok := resolveIOSBuddyTarget(currentURL, parsed.agreeURL)
			if !ok || seenActions["AGREE "+target] {
				if submittedAgree {
					return c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService)
				}
				return ErrNativeSetupBridgeRequired
			}
			seenActions["AGREE "+target] = true

			targetHTTPSOrigin := appleHTTPSOrigin(target)
			safeAgreePayload, sErr := plist.Marshal(map[string]any{"button": "agree"}, plist.XMLFormat)
			if sErr != nil {
				return ErrUpstreamService
			}
			agreeMap := map[string]any{"button": "agree"}
			extra := make(map[string]string, 1)
			sameSessionOrigin := bmlSession != "" && bmlOrigin != "" && targetHTTPSOrigin != "" && strings.EqualFold(bmlOrigin, targetHTTPSOrigin)
			scoped := targetHTTPSOrigin
			if sameSessionOrigin {
				agreeMap["serverInfo"] = map[string]any{"session": bmlSession}
				extra["X-Apple-I-BML-Session"] = bmlSession
				scoped = bmlOrigin
			}
			agreePayload, mErr := plist.Marshal(agreeMap, plist.XMLFormat)
			if mErr != nil {
				return ErrUpstreamService
			}
			agreeRedirected := false
			var agreeHeader http.Header
			body, agreeHeader, status, currentURL, reqErr = c.doRequestSpec(ctx, http.MethodPost, target, agreePayload, nativeSetupRequestSpec{
				bridgeOnWebAuth:     true,
				isWrite:             true,
				postWriteRedirected: &agreeRedirected,
				contentType:         "application/x-plist",
				accept:              "application/x-plist, text/xml, */*",
				scopedOrigin:        scoped,
				requireScopedOrigin: sameSessionOrigin,
				extraHeaders:        extra,
				crossOriginPayload:  safeAgreePayload,
				hasCrossOriginBody:  true,
				jar:                 jar,
				cookieURLs:          &buddyCookieURLs,
				capturedCookies:     &buddyCapturedCookies,
			})
			if agreeHeader != nil {
				if hdr := strings.TrimSpace(agreeHeader.Get("X-Apple-I-Accepted-Terms")); hdr != "" {
					capturedHeader = hdr
				}
			}
			if agreeRedirected {
				clear(body)
				if reqErr != nil && (errors.Is(reqErr, ErrRateLimited) || errors.Is(reqErr, ErrNativeSessionExpired) || ctx.Err() != nil) {
					return reqErr
				}
				return c.resolveAmbiguousTermsSubmit(ctx, reqErr)
			}
			if reqErr != nil {
				clear(body)
				if errors.Is(reqErr, ErrRateLimited) || errors.Is(reqErr, ErrNativeSessionExpired) || ctx.Err() != nil {
					return reqErr
				}
				if errors.Is(reqErr, ErrNativeSetupBridgeRequired) && !submittedAgree {
					return reqErr
				}
				return c.resolveAmbiguousTermsSubmit(ctx, reqErr)
			}
			if status < 200 || status >= 300 {
				clear(body)
				if isDefinitePreWriteStatus(status) && !submittedAgree {
					return ErrNativeSetupBridgeRequired
				}
				return c.resolveAmbiguousTermsSubmit(ctx, ErrUpstreamService)
			}
			submittedAgree = true
			if status == http.StatusNoContent || len(bytes.TrimSpace(body)) == 0 {
				clear(body)
				return nil
			}
			continue
		}

		if parsed.choiceURL != "" && !submittedAgree {
			target, ok := resolveIOSBuddyTarget(currentURL, parsed.choiceURL)
			if !ok || seenActions["CHOICE "+target] {
				return ErrNativeSetupBridgeRequired
			}
			seenActions["CHOICE "+target] = true
			method := http.MethodPost
			if strings.EqualFold(parsed.choiceMethod, http.MethodGet) {
				method = http.MethodGet
			}
			targetHTTPSOrigin := appleHTTPSOrigin(target)
			sameSessionOrigin := bmlSession != "" && bmlOrigin != "" && targetHTTPSOrigin != "" && strings.EqualFold(bmlOrigin, targetHTTPSOrigin)
			var choicePayload, safeChoicePayload []byte
			extra := make(map[string]string, 1)
			scoped := targetHTTPSOrigin
			if sameSessionOrigin {
				extra["X-Apple-I-BML-Session"] = bmlSession
				scoped = bmlOrigin
			}
			if method != http.MethodGet {
				var sErr error
				safeChoicePayload, sErr = plist.Marshal(map[string]any{}, plist.XMLFormat)
				if sErr != nil {
					return ErrUpstreamService
				}
				choiceMap := map[string]any{}
				if sameSessionOrigin {
					choiceMap["serverInfo"] = map[string]any{"session": bmlSession}
				}
				var mErr error
				choicePayload, mErr = plist.Marshal(choiceMap, plist.XMLFormat)
				if mErr != nil {
					return ErrUpstreamService
				}
			}
			body, _, status, currentURL, reqErr = c.doRequestSpec(ctx, method, target, choicePayload, nativeSetupRequestSpec{
				bridgeOnWebAuth:     true,
				contentType:         "application/x-plist",
				accept:              "application/x-plist, text/xml, */*",
				scopedOrigin:        scoped,
				requireScopedOrigin: sameSessionOrigin,
				extraHeaders:        extra,
				crossOriginPayload:  safeChoicePayload,
				hasCrossOriginBody:  method != http.MethodGet,
				jar:                 jar,
				cookieURLs:          &buddyCookieURLs,
				capturedCookies:     &buddyCapturedCookies,
			})
			if reqErr != nil {
				clear(body)
				return reqErr
			}
			if status < 200 || status >= 300 {
				clear(body)
				return ErrNativeSetupBridgeRequired
			}
			continue
		}

		if submittedAgree {
			return nil
		}
		return ErrNativeSetupBridgeRequired
	}

	if submittedAgree {
		return nil
	}
	return ErrNativeSetupBridgeRequired
}

func (c *ICloudMailSetupClient) resolveMCCGatewayURL(ctx context.Context) (string, error) {
	if clean := nativeCleanAppleServiceURL(c.mccGatewayURL, "icloud.com", "icloud.com.cn"); clean != "" {
		c.mccGatewayURL = clean
		return clean, nil
	}
	if clean := nativeCleanAppleServiceURL(c.cache["nativeMCCGatewayURL"], "icloud.com", "icloud.com.cn"); clean != "" {
		c.mccGatewayURL = clean
		return clean, nil
	}
	if c.inspected {
		return "", ErrNativeSetupBridgeRequired
	}
	status, err := c.Inspect(ctx)
	if err != nil {
		return "", err
	}
	if clean := nativeCleanAppleServiceURL(status.MCCGatewayURL, "icloud.com", "icloud.com.cn"); clean != "" {
		c.mccGatewayURL = clean
		return clean, nil
	}
	return "", ErrNativeSetupBridgeRequired
}

func stringifySuggestionID(v any) string {
	switch typed := v.(type) {
	case string:
		return strings.TrimSpace(typed)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
	case json.Number:
		return strings.TrimSpace(typed.String())
	}
	return ""
}

func mailboxResponseError(doc map[string]any, status int) error {
	if status == http.StatusOK && doc["success"] == false {
		code, _ := familyNumericStatus(doc["usernameErrorCode"])
		message := strings.ToLower(plusText(doc["message"]))
		switch {
		case code == -21135, strings.Contains(message, "invalid characters"), strings.Contains(message, "invalid email"):
			return ErrICloudMailInvalidFormat
		case code == -1:
			return ErrICloudMailUnavailable
		}
	}
	for _, block := range []map[string]any{doc, plusMap(doc["error"])} {
		for _, key := range []string{"errorCode", "error_code", "code", "error", "reason"} {
			code := strings.ToLower(strings.TrimSpace(plusText(block[key])))
			switch strings.NewReplacer("_", "", "-", "").Replace(code) {
			case "emailtaken", "emailalreadytaken", "emailalreadyexists", "emailalreadyinuse", "emailunavailable", "emailnotavailable", "addresstaken", "addressalreadyinuse":
				return ErrICloudMailUnavailable
			case "invalidemail", "invalidemailformat", "invalidemailaddress", "emailinvalid", "invalidaddress", "invalidformat":
				return ErrICloudMailInvalidFormat
			}
		}
	}
	if doc == nil || status != http.StatusOK {
		return ErrNativeSetupBridgeRequired
	}
	if success, present := doc["success"]; present && success != true {
		return ErrNativeSetupBridgeRequired
	}
	if hasMeaningfulDocError(doc) {
		return ErrNativeSetupBridgeRequired
	}
	if raw, present := doc["status"]; present {
		if code, ok := familyNumericStatus(raw); !ok || (code != 0 && code != http.StatusOK) {
			return ErrNativeSetupBridgeRequired
		}
	}
	return nil
}

func (c *ICloudMailSetupClient) doSetupWebFormPOST(ctx context.Context, path string, form url.Values, isWrite bool) ([]byte, int, error) {
	body, status, _, err := c.doSetupWebFormPOSTWithRedirect(ctx, path, form, isWrite)
	return body, status, err
}

func (c *ICloudMailSetupClient) doSetupWebFormPOSTWithRedirect(ctx context.Context, path string, form url.Values, isWrite bool) ([]byte, int, bool, error) {
	payload := []byte(form.Encode())
	redirected := false
	triedGlobal := false
	spec := nativeSetupRequestSpec{
		bridgeOnWebAuth:     true,
		isWrite:             isWrite,
		postWriteRedirected: &redirected,
		attemptedGlobal:     &triedGlobal,
		contentType:         "application/x-www-form-urlencoded; charset=UTF-8",
		accept:              "application/json, text/javascript, */*; q=0.01",
	}
	origin := c.activeSetupOrigin()
	body, _, status, _, err := c.doRequestSpec(ctx, http.MethodPost, origin+path, payload, spec)
	if origin != nativeSetupGlobalOrigin && !triedGlobal {
		canRetryGlobal := false
		if isWrite {
			// For mailbox write calls, NEVER re-submit on 500/408/409/network errors or after a 303 write redirect.
			canRetryGlobal = !redirected && isDefinitePreWriteStatus(status) && (err == nil || errors.Is(err, ErrNativeSetupBridgeRequired))
		} else {
			if err == nil || errors.Is(err, ErrNativeSetupBridgeRequired) {
				canRetryGlobal = isDefinitePreWriteStatus(status)
			}
		}
		if canRetryGlobal {
			clear(body)
			c.setupOrigin = ""
			redirected = false
			body, _, status, _, err = c.doRequestSpec(ctx, http.MethodPost, nativeSetupGlobalOrigin+path, payload, spec)
		}
	}
	return body, status, redirected, err
}

func extractNativeEmailSuggestionItems(rawItems []any) ([]NativeEmailSuggestion, error) {
	out := make([]NativeEmailSuggestion, 0, len(rawItems))
	seen := make(map[string]bool, len(rawItems))
	for _, raw := range rawItems {
		item := plusMap(raw)
		rawEmail := nativeSettingText(item, "email", "name", "address")
		if item == nil {
			rawEmail = strings.TrimSpace(plusText(raw))
		}
		if rawEmail == "" {
			continue
		}
		normalized, _, _, ok := ValidateDesiredICloudEmail(rawEmail)
		if !ok {
			if fallback, valid := nativeICloudEmail(rawEmail); valid {
				normalized = fallback
			} else {
				continue
			}
		}
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		var patternID string
		for _, idKey := range []string{"patternId", "pattern_id", "id"} {
			if pid := stringifySuggestionID(item[idKey]); pid != "" {
				patternID = pid
				break
			}
		}
		out = append(out, NativeEmailSuggestion{
			PatternID: patternID,
			Email:     normalized,
		})
	}
	if len(rawItems) > 0 && len(out) == 0 {
		return nil, ErrNativeSetupBridgeRequired
	}
	return out, nil
}

func parseNativeEmailSuggestions(body []byte) ([]NativeEmailSuggestion, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, ErrNativeSetupBridgeRequired
	}
	var rawItems []any
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&rawItems); err != nil || dec.Decode(new(any)) != io.EOF {
			return nil, ErrNativeSetupBridgeRequired
		}
	} else {
		doc, _ := plusDocument(trimmed)
		for _, key := range []string{"suggestions", "suggestionsWithId", "emails", "results"} {
			if list, ok := doc[key].([]any); ok {
				rawItems = list
				if len(rawItems) > 0 {
					break
				}
			}
		}
		// /setup/web/activate_email/_ intentionally returns {"success":false,"usernameErrorCode":-1,"suggestions":[...]}
		// when queried with the "_" placeholder. Only fail through mailboxResponseError when no suggestions list was returned.
		if len(rawItems) == 0 {
			if err := mailboxResponseError(doc, http.StatusOK); err != nil {
				return nil, err
			}
			if rawItems == nil {
				return nil, ErrNativeSetupBridgeRequired
			}
		}
	}
	return extractNativeEmailSuggestionItems(rawItems)
}

func (c *ICloudMailSetupClient) setupWebEmailSuggestions(ctx context.Context) ([]NativeEmailSuggestion, error) {
	body, status, err := c.doSetupWebFormPOST(ctx, "/setup/web/activate_email/_", url.Values{"meEmail": {"_"}}, false)
	defer clear(body)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		doc, _ := plusDocument(body)
		return nil, mailboxResponseError(doc, status)
	}
	if doc, ok := plusDocument(body); ok && doc != nil {
		if list, hasSuggestions := doc["suggestions"].([]any); hasSuggestions && len(list) == 0 {
			// Legacy /setup/web/activate_email/_ rejects native Basic Auth with
			// {"success":false,"usernameErrorCode":-1,"suggestions":[]} (with or without
			// extra error text) instead of returning official recommendations. Signal
			// ErrNativeSetupBridgeRequired unless Apple explicitly reported terms/session/rate-limit.
			code, hasCode := familyNumericStatus(doc["usernameErrorCode"])
			success, hasSuccess := doc["success"].(bool)
			if (hasCode && code == -1) || (hasSuccess && !success) {
				if mErr := mailboxResponseError(doc, status); errors.Is(mErr, ErrICloudTermsStillPending) || errors.Is(mErr, ErrRateLimited) || errors.Is(mErr, ErrNativeSessionExpired) {
					return nil, mErr
				}
				return nil, ErrNativeSetupBridgeRequired
			}
		}
	}
	return parseNativeEmailSuggestions(body)
}

func evaluateMailboxAvailabilityDoc(doc map[string]any, status int, allowSuccessWithoutFlag bool) (bool, bool, error) {
	var (
		availVal, isAvailVal       any
		hasAvail, hasIsAvail       bool
		availBool, availIsBool     bool
		isAvailBool, isAvailIsBool bool
	)
	if doc != nil {
		availVal, hasAvail = doc["available"]
		availBool, availIsBool = availVal.(bool)
		if hasAvail && !availIsBool {
			return false, true, errors.Join(ErrUpstreamService, ErrICloudMailContradictoryResponse)
		}
		isAvailVal, hasIsAvail = doc["isAvailable"]
		isAvailBool, isAvailIsBool = isAvailVal.(bool)
		if hasIsAvail && !isAvailIsBool {
			return false, true, errors.Join(ErrUpstreamService, ErrICloudMailContradictoryResponse)
		}
		if hasAvail && hasIsAvail && availBool != isAvailBool {
			return false, true, errors.Join(ErrUpstreamService, ErrICloudMailContradictoryResponse)
		}
	}
	if err := mailboxResponseError(doc, status); err != nil {
		if errors.Is(err, ErrICloudMailUnavailable) {
			return false, false, nil
		}
		return false, false, err
	}
	if code, hasCode := familyNumericStatus(doc["usernameErrorCode"]); hasCode && code != 0 {
		return false, true, ErrNativeSetupBridgeRequired
	}
	if hasAvail {
		return availBool, false, nil
	}
	if hasIsAvail {
		return isAvailBool, false, nil
	}
	if allowSuccessWithoutFlag && status == http.StatusOK && doc["success"] == true {
		return true, false, nil
	}
	return false, false, ErrNativeSetupBridgeRequired
}

func (c *ICloudMailSetupClient) EmailSuggestions(ctx context.Context) ([]NativeEmailSuggestion, error) {
	base, err := c.resolveMCCGatewayURL(ctx)
	if err != nil {
		if errors.Is(err, ErrNativeSetupBridgeRequired) {
			return c.setupWebEmailSuggestions(ctx)
		}
		return nil, err
	}
	endpoint := base + "/mailacct/v1/web/emailSuggestions?entryPoint=USER_LAUNCH"
	body, _, status, _, err := c.doRequest(ctx, http.MethodGet, endpoint, nil, true)
	defer clear(body)
	if err != nil {
		if errors.Is(err, ErrNativeSetupBridgeRequired) {
			return c.setupWebEmailSuggestions(ctx)
		}
		return nil, err
	}
	if status != http.StatusOK {
		doc, _ := plusDocument(body)
		mErr := mailboxResponseError(doc, status)
		if errors.Is(mErr, ErrNativeSetupBridgeRequired) {
			return c.setupWebEmailSuggestions(ctx)
		}
		return nil, mErr
	}
	suggestions, pErr := parseNativeEmailSuggestions(body)
	if errors.Is(pErr, ErrNativeSetupBridgeRequired) {
		return c.setupWebEmailSuggestions(ctx)
	}
	return suggestions, pErr
}

func (c *ICloudMailSetupClient) CheckEmailAvailability(ctx context.Context, email string) (bool, error) {
	normalizedEmail, _, reason, ok := ValidateDesiredICloudEmail(email)
	if !ok {
		return false, errors.New(reason)
	}
	// Do not fall back to legacy POST /setup/web/check_availability/<email> with
	// native Basic Auth: Apple's edge unconditionally returns HTTP 429 for that
	// endpoint without WebAuth cookies. Hand off cleanly to WebAuth MCCGateway.
	base, err := c.resolveMCCGatewayURL(ctx)
	if err != nil {
		return false, err
	}
	payload, err := json.Marshal(map[string]string{"email": normalizedEmail})
	if err != nil {
		return false, ErrUpstreamService
	}
	body, _, status, _, err := c.doRequest(ctx, http.MethodPost, base+"/mailacct/v1/web/emailAvailability", payload, true)
	defer clear(body)
	if err != nil {
		return false, err
	}
	doc, _ := plusDocument(body)
	avail, _, evalErr := evaluateMailboxAvailabilityDoc(doc, status, false)
	if evalErr != nil {
		return false, evalErr
	}
	return avail, nil
}

func hasMeaningfulErrorCodeValue(v any, allow2xxSuccess bool) bool {
	if v == nil {
		return false
	}
	if n, ok := familyNumericStatus(v); ok {
		if n == 0 {
			return false
		}
		if allow2xxSuccess && n >= http.StatusOK && n < http.StatusMultipleChoices {
			return false
		}
		return true
	}
	s := strings.TrimSpace(plusText(v))
	if s == "" {
		return false
	}
	if parsed, err := strconv.ParseInt(s, 10, 64); err == nil {
		if parsed == 0 {
			return false
		}
		if allow2xxSuccess && parsed >= http.StatusOK && parsed < http.StatusMultipleChoices {
			return false
		}
		return true
	}
	return true
}

func hasMeaningfulDocError(doc map[string]any) bool {
	if len(doc) == 0 {
		return false
	}
	for _, key := range []string{"errorCode", "error_code", "code"} {
		if hasMeaningfulErrorCodeValue(doc[key], false) {
			return true
		}
	}
	if _, isMap := doc["error"].(map[string]any); isMap {
		if hasMeaningfulErrorObject(doc["error"]) {
			return true
		}
	} else if hasMeaningfulErrorCodeValue(doc["error"], false) {
		return true
	}
	if hasMeaningfulErrorCodeValue(doc["reason"], false) {
		return true
	}
	return false
}

func hasMeaningfulErrorObject(v any) bool {
	errMap := plusMap(v)
	if len(errMap) == 0 {
		return false
	}
	for _, key := range []string{"code", "errorCode", "error_code"} {
		if hasMeaningfulErrorCodeValue(errMap[key], false) {
			return true
		}
	}
	if hasMeaningfulErrorCodeValue(errMap["status"], true) {
		return true
	}
	for _, key := range []string{"message", "reason", "description", "detail", "title", "statusMessage", "status-message"} {
		if hasMeaningfulErrorCodeValue(errMap[key], false) {
			return true
		}
	}
	return false
}

func hasPositiveMailboxWriteSignal(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	if success, isBool := doc["success"].(bool); isBool && success {
		return true
	}
	if raw, present := doc["status"]; present {
		if code, ok := familyNumericStatus(raw); ok && (code == 0 || (code >= http.StatusOK && code < http.StatusMultipleChoices)) {
			return true
		}
	}
	return false
}

func isExplicitMailboxWriteRejection(doc map[string]any, parsedOK bool, status int) bool {
	if !parsedOK || doc == nil || status < http.StatusOK || status >= http.StatusMultipleChoices {
		return false
	}
	rawSuccess, hasSuccess := doc["success"]
	successBool, successIsBool := rawSuccess.(bool)
	if hasSuccess && (!successIsBool || successBool) {
		return false
	}
	rawStatus, hasStatus := doc["status"]
	statusCode, statusOK := familyNumericStatus(rawStatus)
	if hasStatus && (!statusOK || statusCode == 0 || (statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices)) {
		return false
	}
	hasErr := hasMeaningfulDocError(doc)
	if hasSuccess && successIsBool && !successBool {
		return true
	}
	if hasErr {
		return true
	}
	if hasStatus && statusOK && statusCode != 0 && (statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices) {
		return true
	}
	return false
}

func (c *ICloudMailSetupClient) ActivateEmail(ctx context.Context, email, patternID string) (string, error) {
	if c != nil {
		c.activationPreWrite = true
		c.postActivateMailConfirmed = false
	}
	normalizedEmail, _, reason, ok := ValidateDesiredICloudEmail(email)
	if !ok {
		return "", errors.New(reason)
	}
	var (
		body            []byte
		status          int
		err             error
		writeRedirected bool
	)
	// Do not fall back to legacy POST /setup/web/activate_email/<email> with
	// native Basic Auth when MCCGateway is absent or rejects Basic Auth pre-write;
	// keep activationPreWrite=true and delegate cleanly to WebAuth MCCGateway.
	base, mccErr := c.resolveMCCGatewayURL(ctx)
	if mccErr != nil {
		return "", mccErr
	}
	reqMap := map[string]string{
		"email":      normalizedEmail,
		"entryPoint": "USER_LAUNCH",
	}
	if pid := strings.TrimSpace(patternID); pid != "" {
		reqMap["patternId"] = pid
	}
	payload, mErr := json.Marshal(reqMap)
	if mErr != nil {
		return "", ErrUpstreamService
	}
	body, _, status, _, err = c.doRequestSpec(ctx, http.MethodPost, base+"/mailacct/v1/web/activateEmail", payload, nativeSetupRequestSpec{
		bridgeOnWebAuth:     true,
		isWrite:             true,
		postWriteRedirected: &writeRedirected,
	})
	defer clear(body)
	// Never treat 500/408/409/network errors or any post-303 GET response as pre-write rejections;
	// only definite pre-write auth/routing rejections may hand off to WebAuth MCCGateway.
	if !writeRedirected && isDefinitePreWriteStatus(status) && (err == nil || errors.Is(err, ErrNativeSetupBridgeRequired)) {
		if c != nil {
			c.activationPreWrite = true
		}
		return "", ErrNativeSetupBridgeRequired
	}

	ambiguousWrite := writeRedirected || status == http.StatusRequestTimeout || status == http.StatusConflict || status >= http.StatusInternalServerError
	if err != nil {
		if c.activationPreWrite {
			return "", err
		}
		if !writeRedirected && errors.Is(err, ErrNativeSetupBridgeRequired) {
			return "", err
		}
		if errors.Is(err, ErrRateLimited) || errors.Is(err, ErrNativeSessionExpired) || ctx.Err() != nil {
			if writeRedirected {
				return "", errors.Join(ErrUpstreamService, ErrICloudMailUnconfirmed, err)
			}
			return "", err
		}
		// Transport/read failure (or post-303 GET failure) after sending the write request leaves server-side commit uncertain.
		ambiguousWrite = true
	}

	var doc map[string]any
	var parsedOK bool
	var responseErr error
	var rawAddr, addr string
	var valid, explicitSuccess, explicitReject bool
	if err == nil && !writeRedirected {
		doc, parsedOK = plusDocument(body)
		responseErr = mailboxResponseError(doc, status)
		positiveSignal := status >= http.StatusOK && status < http.StatusMultipleChoices && hasPositiveMailboxWriteSignal(doc)
		if responseErr != nil && !positiveSignal && (!errors.Is(responseErr, ErrNativeSetupBridgeRequired) || isDefinitePreWriteStatus(status) || status == http.StatusBadRequest) {
			if c != nil && (isDefinitePreWriteStatus(status) || status == http.StatusBadRequest) {
				c.activationPreWrite = true
			}
			return "", responseErr
		}
		rawAddr = nativeSettingText(doc, "email", "name", "address")
		addr, valid = nativeICloudEmail(rawAddr)
		if valid && !strings.EqualFold(addr, normalizedEmail) {
			return "", ErrUpstreamService
		}
		explicitReject = isExplicitMailboxWriteRejection(doc, parsedOK, status)
		explicitSuccess = parsedOK && !explicitReject && (doc["success"] == true || valid)
		if !explicitReject {
			// Any 2xx (or non-prewrite) write response lacking an uncontradicted explicit rejection
			// (e.g. 200 "{}", 201 `{"success":true}`, `{"success":true,"error":{}}`, `{"error":{}}`,
			// contradictory fields, or truncated 2xx body) may have already committed server-side
			// and must only go through read-only confirmation, never a second write.
			ambiguousWrite = true
		}
	}

	// A malformed or ambiguous HTTP reply (e.g. 408/409/500, 200 "{}", 201, or interrupted read) can follow a
	// committed write. Confirm against fresh read-only mailbox fields before reporting status,
	// and NEVER permit a second write when commit state remains genuinely unconfirmed.
	var (
		probe                   ICloudMailSetupClient
		inspected               NativeICloudSetupStatus
		inspectErr              error
		priorURLsSnapshot       = c.ServiceDataURLs()
		priorExplicitlyDisabled = strings.EqualFold(strings.TrimSpace(c.cache["mailAvailable"]), "false")
		priorKnownMailbox       string
	)
	if !priorExplicitlyDisabled {
		for _, key := range []string{"nativeICloudAlias", "mailPrimaryEmail"} {
			if addr, valid := nativeICloudEmail(c.cache[key]); valid {
				priorKnownMailbox = addr
				break
			}
		}
	}
	probe = *c
	probe.acceptedTermsHeader = ""
	probe.termsCookieJar = nil
	probe.termsCookieURLs = nil
	probe.termsCookies = nil
	probe.cache = c.ServiceDataURLs()
	for _, key := range []string{"mailPrimaryEmail", "mailUsername", "nativeICloudAlias"} {
		delete(probe.cache, key)
	}
	if !priorExplicitlyDisabled {
		delete(probe.cache, "mailAvailable")
	}
	inspected, inspectErr = probe.Inspect(ctx)
	if inspectErr != nil {
		if ambiguousWrite || explicitSuccess {
			if errors.Is(inspectErr, ErrRateLimited) || errors.Is(inspectErr, ErrNativeSessionExpired) || ctx.Err() != nil {
				return "", errors.Join(ErrUpstreamService, ErrICloudMailUnconfirmed, inspectErr)
			}
			return "", errors.Join(ErrUpstreamService, ErrICloudMailUnconfirmed)
		}
		return "", inspectErr
	}
	if inspected.HasICloudMailbox && !strings.EqualFold(inspected.ICloudEmail, normalizedEmail) {
		return "", ErrUpstreamService
	}
	readbackAuthoritativeMail := inspected.HasICloudMailbox || inspected.MailExplicitlyDisabled || (!inspected.TermsUpdateNeeded && inspected.AccountActivated)
	if !inspected.AccountActivated || inspected.TermsUpdateNeeded {
		c.postActivateMailConfirmed = readbackAuthoritativeMail
		c.cache = probe.cache
		c.cache["nativeTermsUpdateNeeded"] = "true"
		c.cache["nativeAccountActivated"] = "false"
		if inspected.HasICloudMailbox {
			c.cache["nativeICloudAlias"] = inspected.ICloudEmail
			c.cache["mailPrimaryEmail"] = inspected.ICloudEmail
			c.cache["mailAvailable"] = "true"
		} else if inspected.MailExplicitlyDisabled {
			c.MarkMailExplicitlyDisabled()
		} else if priorKnownMailbox != "" {
			c.RestoreConfirmedMailbox(priorKnownMailbox, priorURLsSnapshot)
		} else {
			delete(c.cache, "mailAvailable")
		}
		return "", ErrICloudTermsStillPending
	}
	if !inspected.HasICloudMailbox {
		if ambiguousWrite || explicitSuccess {
			return "", errors.Join(ErrUpstreamService, ErrICloudMailUnconfirmed)
		}
		if explicitReject {
			if c != nil {
				c.activationPreWrite = true
			}
			return "", ErrNativeSetupBridgeRequired
		}
		return "", errors.Join(ErrUpstreamService, ErrICloudMailUnconfirmed)
	}
	c.postActivateMailConfirmed = true
	activated := inspected.ICloudEmail
	c.cache = probe.cache
	c.cache["nativeAccountActivated"] = "true"
	c.cache["nativeICloudAlias"] = activated
	c.cache["mailPrimaryEmail"] = activated
	c.cache["mailAvailable"] = "true"
	return activated, nil
}
