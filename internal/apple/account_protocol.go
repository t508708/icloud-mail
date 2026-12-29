package apple

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Protocol reference: q1953258942/iCloud-Privacy-Mail, commit 3a839c7a.
// Account management and iCloud Web use distinct widgets and cookie state.
const accountWidget = "af1139274f266b22b68c2a3e7ad932cb3c0bbe854e13a79af78dcc73136882c3"
const accountPortal = "https://account.apple.com"
const accountManage = "https://appleid.apple.com"
const accountAuth = "https://idmsa.apple.com/appleauth/auth"
const accountUserAgent = userAgent

type AccountSession struct {
	Verification         *WebVerification   `json:"verification,omitempty"`
	AppleID              string             `json:"apple_id"`
	Region               Region             `json:"region"`
	CountryCode          string             `json:"country_code,omitempty"`
	SCNT                 string             `json:"scnt,omitempty"`
	APIKey               string             `json:"api_key,omitempty"`
	SessionToken         string             `json:"session_token,omitempty"`
	SessionID            string             `json:"session_id,omitempty"`
	TrustToken           string             `json:"trust_token,omitempty"`
	AuthAttributes       string             `json:"auth_attributes,omitempty"`
	FrameID              string             `json:"frame_id,omitempty"`
	AuthenticatedAt      time.Time          `json:"authenticated_at,omitempty"`
	ExpiresAt            time.Time          `json:"expires_at,omitempty"`
	UpdatedAt            time.Time          `json:"updated_at,omitempty"`
	RefreshedAt          time.Time          `json:"refreshed_at,omitempty"`
	RefreshAfter         time.Time          `json:"refresh_after,omitempty"`
	RefreshFailures      int                `json:"refresh_failures,omitempty"`
	RefreshRejected      bool               `json:"refresh_rejected,omitempty"`
	RenewalJitterSeconds int                `json:"renewal_jitter_seconds,omitempty"`
	Cookies              []PersistentCookie `json:"cookies,omitempty"`
}

// Keep the reference client's four-minute cadence even when the management
// TTL is longer. The TTL is not a lifetime guarantee for the whole login.
func (s AccountSession) NextRefreshAt() time.Time {
	anchor := s.RefreshedAt
	if anchor.IsZero() {
		anchor = s.AuthenticatedAt
	}
	var next time.Time
	if !anchor.IsZero() {
		interval := 4 * time.Minute
		if s.RenewalJitterSeconds >= 240 && s.RenewalJitterSeconds <= 360 {
			interval = time.Duration(s.RenewalJitterSeconds) * time.Second
		}
		next = anchor.Add(interval)
	}
	if !s.ExpiresAt.IsZero() {
		lead := 3 * time.Minute
		if lifetime := s.ExpiresAt.Sub(anchor); lifetime > 0 && lifetime/5 < lead {
			lead = lifetime / 5
		}
		if deadline := s.ExpiresAt.Add(-lead); next.IsZero() || deadline.Before(next) {
			next = deadline
		}
	}
	if s.RefreshAfter.After(next) {
		next = s.RefreshAfter
	}
	return next
}

// Refresh while creation waits on its own quota, but honor upstream backoff
// and stop after explicit rejection of the saved login.
func (s AccountSession) NeedsRefresh(now time.Time) bool {
	return !s.RefreshRejected && !s.NextRefreshAt().After(now)
}

func accountHeaders(s AccountSession, auth bool) http.Header {
	h := make(http.Header)
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", accountUserAgent)
	h.Set("Sec-Fetch-Dest", "empty")
	h.Set("Sec-Fetch-Mode", "cors")
	h.Set("Sec-Fetch-Site", "same-origin")
	h.Set("Origin", accountPortal)
	h.Set("Referer", accountPortal+"/")
	h.Set("X-Apple-I-FD-Client-Info", "{}")
	if s.SCNT != "" {
		h.Set("scnt", s.SCNT)
	}
	if auth {
		frame := "auth-" + s.FrameID
		h.Set("Origin", "https://idmsa.apple.com")
		h.Set("Referer", "https://idmsa.apple.com/")
		h.Set("Accept", "application/json, text/javascript, */*; q=0.01")
		h.Set("X-Apple-Widget-Key", accountWidget)
		h.Set("X-Apple-OAuth-Client-Id", accountWidget)
		h.Set("X-Apple-OAuth-Client-Type", "firstPartyAuth")
		h.Set("X-Apple-OAuth-Redirect-URI", accountPortal)
		h.Set("X-Apple-OAuth-Response-Mode", "web_message")
		h.Set("X-Apple-OAuth-Response-Type", "code")
		h.Set("X-Apple-OAuth-State", frame)
		h.Set("X-Apple-Frame-Id", frame)
		h.Set("X-Requested-With", "XMLHttpRequest")
		h.Set("X-Apple-Domain-Id", "11")
		h.Set("X-Apple-Privacy-Consent", "true")
		h.Set("X-Apple-Privacy-Consent-Accepted", "true")
		if s.SessionID != "" {
			h.Set("X-Apple-ID-Session-Id", s.SessionID)
		}
		if s.SessionToken != "" {
			h.Set("X-Apple-Session-Token", s.SessionToken)
		}
		if s.AuthAttributes != "" {
			h.Set("X-Apple-Auth-Attributes", s.AuthAttributes)
		}
	} else {
		h.Set("X-Apple-I-Request-Context", "ca")
		h.Set("X-Apple-I-TimeZone", "UTC")
		if s.APIKey != "" {
			h.Set("X-Apple-Api-Key", s.APIKey)
		}
	}
	applyAccountPersonaHeaders(h, defaultAccountPersonaForSession(s.Region, s.CountryCode), time.Now())
	return h
}

// Failed management responses do not overwrite a usable SCNT or cookie jar.
// Redirects never forward authentication material to a different endpoint.
func (c *Client) accountCall(ctx context.Context, s *AccountSession, method, rawURL string, payload any, headers http.Header, allowConflict bool) (responseData, error) {
	return c.accountCallPolicy(ctx, s, method, rawURL, payload, headers, allowConflict, false)
}

// Only explicit login steps may accept a repair checkpoint. Management failures
// continue to leave the last accepted session untouched.
func (c *Client) accountLoginCall(ctx context.Context, s *AccountSession, path string, payload any, headers http.Header, allowConflict bool) (responseData, error) {
	return c.accountCallPolicy(ctx, s, http.MethodPost, accountAuth+path, payload, headers, allowConflict, true)
}

func effectiveURLPort(u *url.URL) string {
	if u == nil {
		return ""
	}
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func computeSecFetchSite(originOrReferer, targetURL string) string {
	src, err1 := url.Parse(strings.TrimSpace(originOrReferer))
	dst, err2 := url.Parse(strings.TrimSpace(targetURL))
	if err1 != nil || err2 != nil || src == nil || dst == nil {
		return "cross-site"
	}
	srcScheme := strings.ToLower(strings.TrimSpace(src.Scheme))
	dstScheme := strings.ToLower(strings.TrimSpace(dst.Scheme))
	srcHost := normalizeCookieDomain(src.Hostname())
	dstHost := normalizeCookieDomain(dst.Hostname())
	if srcScheme == "" || dstScheme == "" || srcHost == "" || dstHost == "" {
		return "cross-site"
	}
	if srcScheme == dstScheme && srcHost == dstHost && effectiveURLPort(src) == effectiveURLPort(dst) {
		return "same-origin"
	}
	if srcScheme != dstScheme {
		return "cross-site"
	}
	if net.ParseIP(srcHost) != nil || net.ParseIP(dstHost) != nil {
		if srcHost == dstHost {
			return "same-site"
		}
		return "cross-site"
	}
	srcSite, errSrc := publicsuffix.EffectiveTLDPlusOne(srcHost)
	dstSite, errDst := publicsuffix.EffectiveTLDPlusOne(dstHost)
	if errSrc == nil && errDst == nil && strings.EqualFold(srcSite, dstSite) {
		return "same-site"
	}
	return "cross-site"
}

func normalizeSecFetchHeaders(headers http.Header, targetURL string) {
	if headers == nil {
		return
	}
	if strings.EqualFold(headers.Get("Sec-Fetch-Mode"), "navigate") {
		headers.Del("Origin")
		headers.Del("X-Requested-With")
		if ref := strings.TrimSpace(headers.Get("Referer")); ref != "" {
			headers.Set("Sec-Fetch-Site", computeSecFetchSite(ref, targetURL))
		} else {
			headers.Set("Sec-Fetch-Site", "none")
		}
		return
	}
	if origin := strings.TrimSpace(headers.Get("Origin")); origin != "" {
		headers.Set("Sec-Fetch-Site", computeSecFetchSite(origin, targetURL))
	}
}

func accountSessionFingerprintSeed(s *AccountSession) string {
	if s == nil {
		return ""
	}
	for _, candidate := range []string{s.AppleID, s.FrameID, s.SessionID} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
}

func isDeterministicBadCredentialsError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrAuthentication) ||
		errors.Is(err, ErrAccountLocked) ||
		errors.Is(err, ErrSignInRestricted) ||
		errors.Is(err, ErrSecurityQuestionsPaused) {
		return true
	}
	var appleErr *Error
	if errors.As(err, &appleErr) && appleErr != nil {
		return IsInvalidCredentialsServiceCode(appleErr.ServiceCode) ||
			IsAccountLockedServiceCode(appleErr.ServiceCode) || strings.TrimSpace(appleErr.ServiceCode) == "-20283"
	}
	return false
}

func isApprovedAccountHost(host string) bool {
	switch host {
	case "idmsa.apple.com", "appleid.apple.com", "appleid.apple.com.cn", "account.apple.com", "account.apple.com.cn":
		return true
	default:
		return false
	}
}

func (c *Client) accountCallPolicy(ctx context.Context, s *AccountSession, method, rawURL string, payload any, headers http.Header, allowConflict, allowRepair bool) (responseData, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !isApprovedAccountHost(u.Host) {
		return responseData{}, operationError("account URL", ErrInvalidConfig, 0, nil)
	}
	jar, err := NewPersistentJar(s.Cookies)
	if err != nil {
		return responseData{}, err
	}
	var rawBody []byte
	if payload != nil {
		b, e := json.Marshal(payload)
		if e != nil {
			return responseData{}, e
		}
		rawBody = b
	}
	transport, err := c.requestTransport(ctx)
	if err != nil {
		return responseData{}, err
	}
	client := &http.Client{Transport: transport, Timeout: c.timeout, Jar: jar, CheckRedirect: checkRepairWidgetRedirect}
	idempotent := method == http.MethodGet || method == http.MethodHead || u.Path == "/account/manage/security/account"
	buildReq := func() (*http.Request, error) {
		var body io.Reader
		if rawBody != nil {
			body = bytes.NewReader(rawBody)
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, u.String(), body)
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header = headers.Clone()
		normalizeSecFetchHeaders(req.Header, u.String())
		applyAccountPersonaHeadersWithSeed(
			req.Header,
			accountPersonaFromContextForSession(ctx, s.Region, s.CountryCode),
			accountSessionFingerprintSeed(s),
			AccountDeviceModelFromContext(ctx),
			time.Now(),
		)
		return req, nil
	}
	resp, err := doAppleWithTransientRetry(ctx, client, idempotent, buildReq)
	if err != nil {
		if errors.Is(err, errAppleRequestBuild) {
			return responseData{}, err
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return responseData{}, operationError("account transport", ErrService, 0, err)
	}
	defer resp.Body.Close()
	r := responseData{status: resp.StatusCode, header: resp.Header.Clone()}
	r.body, err = io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if err != nil {
		return r, r.operationError("account response", ErrInvalidResponse, err)
	}
	if int64(len(r.body)) > c.maxResponseBytes {
		return r, r.operationError("account response", ErrResponseTooLarge, nil)
	}
	if s.Verification != nil && s.APIKey == "" && s.AuthenticatedAt.IsZero() && u.Host == "idmsa.apple.com" &&
		(u.Path == "/appleauth/auth/verify/phone" || u.Path == "/appleauth/auth/verify/phone/securitycode" || u.Path == "/appleauth/auth/verify/trusteddevice/securitycode") {
		// Pending authentication can rotate its anti-replay state on a rejected
		// code. This never changes a persisted, authenticated management session.
		s.Cookies = jar.Export()
		if value := r.header.Get("scnt"); value != "" {
			s.SCNT = value
		}
		if value := r.header.Get("X-Apple-ID-Session-Id"); value != "" {
			s.SessionID = value
		}
	}
	_, repair := loginRepairLocation(r, headers.Get("X-Apple-Widget-Key"))
	repair = allowRepair && repair && method == http.MethodPost &&
		(u.Path == "/appleauth/auth/signin/complete" || u.Path == "/appleauth/auth/verify/trusteddevice/securitycode" || u.Path == "/appleauth/auth/verify/phone/securitycode")
	if repair && (u.Path == "/appleauth/auth/verify/trusteddevice/securitycode" || u.Path == "/appleauth/auth/verify/phone/securitycode") {
		repair = repairCodeWasAccepted(r)
	}
	accepted := r.status >= 200 && r.status < 300 || allowConflict && r.status == 409 || repair
	if !accepted {
		kind := ErrService
		if r.status == 419 || r.status == 401 || r.status == 403 || r.status == http.StatusMisdirectedRequest {
			kind = ErrInvalidSession
		}
		if r.status == 412 {
			isVerifyCodePath := u.Path == "/appleauth/auth/verify/trusteddevice/securitycode" || u.Path == "/appleauth/auth/verify/phone/securitycode"
			if isVerifyCodePath && repairCodeWasRejected(r) {
				kind = ErrTwoFactorCode
			} else {
				kind = ErrTermsRequired
			}
		}
		failure := accountResponseError(r, kind)
		if allowRepair && r.status == http.StatusPreconditionFailed && kind != ErrTwoFactorCode {
			failure.Op = loginRepairDiagnostic(r, headers.Get("X-Apple-Widget-Key"))
		}
		return r, failure
	}
	if r.status != 409 && !repair {
		var envelope struct {
			ErrorCode     json.RawMessage   `json:"errorCode"`
			ServiceErrors []json.RawMessage `json:"serviceErrors"`
		}
		code := ""
		if json.Unmarshal(r.body, &envelope) == nil {
			code = strings.Trim(string(envelope.ErrorCode), `"`)
		}
		if code != "" && code != "null" && code != "0" || len(envelope.ServiceErrors) > 0 {
			return r, accountResponseError(r, ErrService)
		}
	}
	s.Cookies = jar.Export()
	s.UpdatedAt = time.Now().UTC()
	country := r.header.Get("X-Apple-ID-Account-Country")
	if country == "" {
		country = responseCountry(r.body)
	}
	if country != "" {
		s.CountryCode = country
		// X-Apple-ID-Account-Country identifies the Apple ID registration country
		// (e.g. CHN), not the iCloud service partition: CHN accounts can be hosted
		// on global icloud.com. Never overwrite an explicit partition with it.
		if s.Region == "" {
			if region, known := RegionForCountry(country); known {
				s.Region = region
			}
		}
	}
	for key, target := range map[string]*string{"scnt": &s.SCNT, "X-Apple-ID-Session-Id": &s.SessionID, "X-Apple-Session-Token": &s.SessionToken, "X-Apple-Auth-Attributes": &s.AuthAttributes, "X-Apple-TwoSV-Trust-Token": &s.TrustToken} {
		if value := r.header.Get(key); value != "" {
			*target = value
		}
	}
	return r, nil
}

func accountResponseError(r responseData, kind error) *Error {
	e := r.operationError("account API", kind, nil)
	// A cookie diagnostic must never mask a second sign-in rejection.
	if r.status == http.StatusBadRequest && accountCookieRejected(e) {
		var body accountCreationErrorEnvelope
		if json.Unmarshal(r.body, &body) != nil || body.IneligibilityReason != "" {
			e.ServiceCode = ""
		} else {
			for _, raw := range body.codes() {
				if code := serviceCodeValue(raw); code != "" && code != "0" && code != e.ServiceCode {
					e.ServiceCode = safeAccountServiceCode(code)
					if accountCookieRejected(e) {
						e.ServiceCode = ""
					}
					break
				}
			}
		}
	}
	var envelope struct {
		IneligibilityReason string `json:"ineligibilityReason"`
	}
	if json.Unmarshal(r.body, &envelope) == nil {
		if strings.EqualFold(strings.TrimSpace(envelope.IneligibilityReason), "rate_limit_exceeded") {
			// This explicit settings response is a throttle, including on HTTP
			// 412. Do not expose it as an account-terms action to service callers.
			e.Kind = ErrRateLimited
		}
	}
	return e
}

func (c *Client) accountManagementCall(ctx context.Context, s *AccountSession, method, path string, body any) (responseData, error) {
	h := accountHeaders(*s, false)
	if path == "/account/manage/gs/ws/token" || path == "/account/manage" {
		h.Del("X-Apple-Api-Key")
	}
	r, err := c.accountCall(ctx, s, method, accountManage+path, body, h, false)
	var upstream *Error
	if errors.As(err, &upstream) {
		upstream.Op = "account " + method + " " + path
		if method == http.MethodPost && path == "/account/manage/email/private/add" ||
			method == http.MethodPut && path == "/account/manage/email/private/add/complete" {
			classifyAccountCreationFailure(r, upstream)
		}
	}
	return r, err
}

func (c *Client) warmAccountPortal(ctx context.Context, s *AccountSession) error {
	h := accountHeaders(*s, false)
	h.Del("X-Apple-Api-Key")
	h.Del("scnt")
	// A document navigation is not a JSON request; the portal returns HTTP
	// 500 when application/json is sent here even though the GET has no body.
	h.Del("Content-Type")
	h.Set("Accept", "text/html,application/xhtml+xml")
	h.Set("Sec-Fetch-Dest", "document")
	h.Set("Sec-Fetch-Mode", "navigate")
	if _, err := c.accountCall(ctx, s, http.MethodGet, accountPortal+"/account/manage/section/privacy", nil, h, false); err != nil {
		return err
	}
	h = accountHeaders(*s, false)
	h.Del("X-Apple-Api-Key")
	r, err := c.accountCall(ctx, s, http.MethodGet, accountPortal+"/bootstrap/portal", nil, h, false)
	if err == nil {
		setAccountTTL(s, r.body)
	}
	return err
}

func setAccountTTL(s *AccountSession, body []byte) {
	var token struct {
		Minutes int `json:"timeOutInterval"`
	}
	if json.Unmarshal(body, &token) == nil && token.Minutes > 0 && token.Minutes <= 24*60 {
		s.ExpiresAt = time.Now().UTC().Add(time.Duration(token.Minutes) * time.Minute)
	}
}

func (c *Client) RefreshAccountSession(ctx context.Context, s AccountSession) (AccountSession, error) {
	if s.SCNT == "" {
		return s, operationError("account session", ErrInvalidSession, 0, nil)
	}
	refresh := func(withoutSCNT bool) error {
		tokenSession := s
		if withoutSCNT {
			tokenSession.SCNT = ""
		}
		r, err := c.accountManagementCall(ctx, &tokenSession, http.MethodGet, "/account/manage/gs/ws/token", nil)
		if err != nil {
			return err
		}
		if tokenSession.SCNT == "" {
			return operationError("account management token", ErrInvalidSession, r.status, nil)
		}
		s = tokenSession
		setAccountTTL(&s, r.body)
		r, err = c.accountManagementCall(ctx, &s, http.MethodGet, "/account/manage", nil)
		if err != nil {
			return err
		}
		var info struct {
			APIKey string `json:"apiKey"`
		}
		if json.Unmarshal(r.body, &info) != nil || strings.TrimSpace(info.APIKey) == "" {
			return operationError("account API key", ErrInvalidSession, r.status, nil)
		}
		s.APIKey = info.APIKey
		// Touch the management resource after rotating the token/API key. This
		// mirrors the reference keepalive flow and extends the idle management
		// session instead of merely fetching a local TTL value.
		if _, err := c.accountManagementCall(ctx, &s, http.MethodGet, "/account/manage/forwardemail", nil); err != nil {
			return err
		}
		if s.AuthenticatedAt.IsZero() {
			s.AuthenticatedAt = time.Now().UTC()
		}
		s.RefreshedAt = time.Now().UTC()
		s.RefreshAfter = time.Time{}
		s.RefreshFailures = 0
		s.RefreshRejected = false
		s.RenewalJitterSeconds = randomRenewalJitterSeconds()
		return nil
	}
	err := refresh(false)
	if err != nil && errors.Is(err, ErrInvalidSession) {
		if warmErr := c.warmAccountPortal(ctx, &s); warmErr != nil {
			return s, warmErr
		}
		// The reference recovery bootstraps a token from existing cookies
		// without a stale SCNT, then falls back to the accepted checkpoint.
		err = refresh(true)
		if errors.Is(err, ErrInvalidSession) {
			err = refresh(false)
		}
	}
	return s, err
}

func randomRenewalJitterSeconds() int {
	value, err := cryptorand.Int(cryptorand.Reader, big.NewInt(121))
	if err != nil {
		return 300
	}
	return 240 + int(value.Int64())
}

func (c *Client) SignInAccount(ctx context.Context, appleID, password string, region Region, previous *AccountSession) (AccountSession, bool, error) {
	defer func() {
		password = ""
	}()
	var inAuthStage bool
	s, pending, err := c.signInAccountAttempt(ctx, appleID, password, region, previous, &inAuthStage)
	if err == nil || pending || ctx.Err() != nil || previous == nil || !strings.EqualFold(previous.AppleID, s.AppleID) {
		return s, pending, err
	}
	clean := &AccountSession{AppleID: previous.AppleID, Region: previous.Region, CountryCode: previous.CountryCode}
	var delay time.Duration
	switch {
	case len(previous.Cookies) > 0 && accountCookieRejected(err):
		clean.TrustToken = previous.TrustToken
		delay = 200 * time.Millisecond
	case inAuthStage && (len(previous.Cookies) > 0 || strings.TrimSpace(previous.TrustToken) != "") && accountSessionConflict(err):
		delay = 500 * time.Millisecond
	default:
		return s, pending, err
	}
	if n, randomErr := cryptorand.Int(cryptorand.Reader, big.NewInt(delay.Milliseconds()+1)); randomErr == nil {
		delay += time.Duration(n.Int64()) * time.Millisecond
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return s, false, ctx.Err()
	case <-timer.C:
	}
	return c.signInAccountAttempt(ctx, appleID, password, region, clean, &inAuthStage)
}

func accountSessionConflict(err error) bool {
	e, ok := err.(*Error)
	return ok && e != nil && e.StatusCode == http.StatusBadRequest && e.Kind == ErrService && e.RetryAfter == 0 && e.Err == nil &&
		ClassifyServiceCode(e.ServiceCode) == ServiceCodeSessionConflict && !IsRateLimited(err) &&
		!errors.Is(err, ErrTermsRequired) && !errors.Is(err, ErrAuthentication)
}

func accountCookieRejected(err error) bool {
	e, ok := err.(*Error)
	if !ok || e.StatusCode != http.StatusBadRequest || e.Kind != ErrService || e.RetryAfter > 0 || e.Err != nil {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(e.ServiceCode)) {
	case "COOKIE_EXPIRED", "EXPIRED_COOKIE", "INVALID_COOKIE", "SESSION_COOKIE_EXPIRED":
		return true
	}
	return false
}

func (c *Client) signInAccountAttempt(ctx context.Context, appleID, password string, region Region, previous *AccountSession, inAuthStage *bool) (AccountSession, bool, error) {
	*inAuthStage = false
	if region == "" {
		region = RegionGlobal
	}
	s := AccountSession{AppleID: strings.ToLower(strings.TrimSpace(appleID)), Region: region}
	if s.AppleID == "" || password == "" {
		return s, false, operationError("account sign in", ErrAuthentication, 0, nil)
	}
	if region != RegionGlobal && region != RegionChina {
		return s, false, ErrInvalidConfig
	}
	// The reference uses global account management for both mail regions.
	if previous != nil && strings.EqualFold(previous.AppleID, s.AppleID) {
		s.Cookies = append([]PersistentCookie(nil), previous.Cookies...)
		s.TrustToken = previous.TrustToken
		s.CountryCode = previous.CountryCode
		if s.Region == "" && (previous.Region == RegionGlobal || previous.Region == RegionChina) {
			s.Region = previous.Region
		}
	}
	if s.Region == "" {
		if actual, known := RegionForCountry(s.CountryCode); known {
			s.Region = actual
		}
	}
	frame, err := c.newUUID()
	if err != nil {
		return s, false, err
	}
	s.FrameID = frame
	if err = c.warmAccountPortal(ctx, &s); err != nil {
		return s, false, err
	}
	h := accountHeaders(s, false)
	h.Del("scnt")
	h.Del("X-Apple-Api-Key")
	r, tokenErr := c.accountCall(ctx, &s, http.MethodGet, accountManage+"/account/manage/gs/ws/token", nil, h, false)
	manageSCNT := r.header.Get("scnt")
	if tokenErr != nil && manageSCNT == "" {
		return s, false, tokenErr
	}
	q := url.Values{"frame_id": {"auth-" + frame}, "skVersion": {"7"}, "iframeId": {"auth-" + frame}, "client_id": {accountWidget}, "redirect_uri": {accountPortal}, "response_type": {"code"}, "response_mode": {"web_message"}, "state": {"auth-" + frame}, "authVersion": {"8.0.2"}}
	h = accountHeaders(s, true)
	h.Set("Accept", "text/html,application/xhtml+xml")
	h.Del("Content-Type")
	h.Del("Origin")
	h.Del("X-Requested-With")
	h.Set("Referer", accountPortal+"/")
	h.Set("Sec-Fetch-Dest", "iframe")
	h.Set("Sec-Fetch-Mode", "navigate")
	h.Set("Sec-Fetch-Site", computeSecFetchSite(accountPortal+"/", accountAuth))
	// Portal warm-up and post-login management errors must not restart IDMSA.
	*inAuthStage = true
	r, err = c.accountCall(ctx, &s, http.MethodGet, accountAuth+"/authorize/signin?"+q.Encode(), nil, h, false)
	if err != nil {
		return s, false, err
	}
	bits, _ := strconv.Atoi(r.header.Get("X-Apple-HC-Bits"))
	challenge := r.header.Get("X-Apple-HC-Challenge")
	h = accountHeaders(s, true)
	h.Del("scnt")
	h.Del("X-Apple-ID-Session-Id")
	if _, err = c.accountCall(ctx, &s, http.MethodPost, accountAuth+"/verify/device/key/challenge", map[string]bool{"passkeyAutofill": false}, h, false); err != nil {
		return s, false, err
	}
	if _, err = c.accountCall(ctx, &s, http.MethodPost, accountAuth+"/federate?isRememberMeEnabled=true", map[string]any{"accountName": s.AppleID, "rememberMe": true}, accountHeaders(s, true), false); err != nil {
		return s, false, err
	}
	secret := make([]byte, 32)
	if err = c.readRandom(secret); err != nil {
		return s, false, err
	}
	srp, err := newSRPClient(bytes.NewReader(secret))
	if err != nil {
		return s, false, err
	}
	r, err = c.accountCall(ctx, &s, http.MethodPost, accountAuth+"/signin/init", map[string]any{"a": base64.StdEncoding.EncodeToString(srp.publicKey()), "accountName": s.AppleID, "protocols": []string{"s2k", "s2k_fo"}}, accountHeaders(s, true), false)
	if err != nil {
		return s, false, err
	}
	var init struct {
		Salt      string `json:"salt"`
		B         string `json:"b"`
		C         string `json:"c"`
		Iteration int    `json:"iteration"`
		Protocol  string `json:"protocol"`
	}
	if json.Unmarshal(r.body, &init) != nil || init.C == "" {
		return s, false, ErrInvalidResponse
	}
	salt, err := base64.StdEncoding.Strict().DecodeString(init.Salt)
	if err != nil || len(salt) == 0 || len(salt) > 1024 {
		return s, false, ErrInvalidResponse
	}
	server, err := base64.StdEncoding.Strict().DecodeString(init.B)
	if err != nil || len(server) == 0 || len(server) > appleSRPSize {
		return s, false, ErrInvalidResponse
	}
	key, err := deriveApplePassword(password, salt, init.Iteration, init.Protocol)
	password = ""
	if err != nil {
		return s, false, err
	}
	if err = srp.processChallenge([]byte(s.AppleID), key, salt, server); err != nil {
		return s, false, err
	}
	if initBits, convErr := strconv.Atoi(r.header.Get("X-Apple-HC-Bits")); convErr == nil && initBits > 0 {
		bits = initBits
	}
	if initChallenge := strings.TrimSpace(r.header.Get("X-Apple-HC-Challenge")); initChallenge != "" {
		challenge = initChallenge
	}
	h = accountHeaders(s, true)
	if bits > 0 && strings.TrimSpace(challenge) != "" {
		hc, hcErr := accountHashcash(ctx, bits, challenge)
		if hcErr != nil {
			return s, false, hcErr
		}
		h.Set("X-Apple-HC", hc)
	}
	trustTokens := []string{}
	if s.TrustToken != "" {
		trustTokens = append(trustTokens, s.TrustToken)
	}
	r, err = c.accountLoginCall(ctx, &s, "/signin/complete?isRememberMeEnabled=true", map[string]any{"accountName": s.AppleID, "m1": base64.StdEncoding.EncodeToString(srp.m1), "m2": base64.StdEncoding.EncodeToString(srp.m2), "c": init.C, "rememberMe": true, "trustTokens": trustTokens}, h, true)
	if securityQuestionsRequired(r.status, r.body) {
		return s, false, ErrSecurityQuestionsPaused
	}
	if err != nil {
		if r.status == 401 || r.status == 403 {
			return s, false, accountResponseError(r, completeSignInAuthKind(r.body))
		}
		return s, false, err
	}
	*inAuthStage = false
	if r.status == 409 {
		var initial *WebVerification
		if len(r.body) > 0 {
			initial = decodeWebVerification(r.body)
		}
		h = accountHeaders(s, true)
		h.Set("Accept", "text/html")
		h.Del("Origin")
		h.Del("Content-Type")
		h.Del("X-Requested-With")
		h.Set("Sec-Fetch-Dest", "document")
		h.Set("Sec-Fetch-Mode", "navigate")
		options, readErr := c.accountCall(ctx, &s, http.MethodGet, accountAuth, nil, h, false)
		s.Verification = decodeWebVerification(options.body)
		mergeTrustedDeviceMeta(s.Verification, initial)
		mergeTrustedPhones(s.Verification, initial)
		s.Verification.DiscoveryStatus = options.status
		if trustedDeviceVerification(ctx) {
			s.Verification = trustedDeviceVerificationState(s.Verification)
		} else if s.Verification.selectedPhoneImpliesSMS() {
			s.Verification.Method = "sms"
			s.Verification.VerificationOwner = "sms"
		} else if s.Verification.Method == "sms" {
			s.Verification.VerificationOwner = "sms"
		} else if !s.Verification.NoTrustedDevices && s.Verification.Method == "device" {
			s.Verification.VerificationOwner = "external_device"
		}
		if readErr != nil {
			s.Verification.DeliveryFailed = true
		}
		return s, true, nil
	}
	if r.status == http.StatusPreconditionFailed {
		s, _, err = c.repairPhoneRequirement(ctx, s, r, accountHeaders(s, true))
		if err != nil {
			return s, false, err
		}
		if err = c.trustAccountSession(ctx, &s); err != nil {
			return s, false, err
		}
	}
	if s.SCNT == "" {
		s.SCNT = manageSCNT
	}
	s, err = c.RefreshAccountSession(ctx, s)
	return s, false, err
}

func (c *Client) VerifyAccountCode(ctx context.Context, s AccountSession, code string) (AccountSession, error) {
	if trustedDeviceVerification(ctx) {
		s.Verification = trustedDeviceVerificationState(s.Verification)
	}
	if !validSecurityCode(code) {
		return s, ErrTwoFactorCode
	}
	if s.SCNT == "" || s.FrameID == "" {
		return s, ErrInvalidSession
	}
	h := accountHeaders(s, true)
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("X-Apple-App-Id", accountWidget)
	h.Del("X-Requested-With")
	path := "/verify/trusteddevice/securitycode"
	payload := map[string]any{"securityCode": map[string]string{"code": code}}
	if v := s.Verification; v != nil && v.Method == "sms" {
		phone, ok := v.selectedPhone(v.PhoneID)
		if !ok {
			return s, ErrInvalidConfig
		}
		path = "/verify/phone/securitycode"
		payload["phoneNumber"] = phone.verificationPayload()
		payload["mode"] = "sms"
	}
	r, err := c.accountLoginCall(ctx, &s, path, payload, h, false)
	if err != nil {
		if r.status == 400 || r.status == 401 || r.status == 403 || r.status == 409 || r.status == 422 {
			return s, accountResponseError(r, ErrTwoFactorCode)
		}
		return s, err
	}
	if r.status == http.StatusPreconditionFailed {
		if !repairCodeWasAccepted(r) {
			return s, r.operationError("verify Apple Account code", ErrTermsRequired, nil)
		}
		s, _, err = c.repairPhoneRequirement(ctx, s, r, accountHeaders(s, true))
		if err != nil {
			return s, err
		}
	}
	if err = c.trustAccountSession(ctx, &s); err != nil {
		return s, err
	}
	s, err = c.RefreshAccountSession(ctx, s)
	if err == nil {
		s.Verification = nil
	}
	return s, err
}

func (c *Client) trustAccountSession(ctx context.Context, s *AccountSession) error {
	response, trustErr := c.accountCall(ctx, s, http.MethodGet, accountAuth+"/2sv/trust", nil, accountHeaders(*s, true), false)
	if trustErr != nil {
		return &Error{Op: "trust Apple Account session", Kind: ErrService, StatusCode: response.status, Retryable: response.status >= 500, RetryAfter: parseRetryAfter(response.header.Get("Retry-After"), time.Now())}
	}
	return nil
}

func (c *Client) CreateAccountAlias(ctx context.Context, s AccountSession, label, note string) (Alias, AccountSession, error) {
	if s.APIKey == "" || s.SCNT == "" || s.RefreshRejected {
		return Alias{}, s, ErrInvalidSession
	}
	now := time.Now()
	if s.RefreshAfter.After(now) && !now.Before(s.ExpiresAt) {
		return Alias{}, s, &Error{Op: "account refresh backoff", Kind: ErrService, StatusCode: http.StatusServiceUnavailable, Retryable: true, RetryAfter: s.RefreshAfter.Sub(now)}
	}
	if s.NeedsRefresh(now) || !now.Before(s.ExpiresAt) {
		var err error
		s, err = c.RefreshAccountSession(ctx, s)
		if err != nil {
			return Alias{}, s, err
		}
	}
	r, err := c.accountManagementCall(ctx, &s, http.MethodPost, "/account/manage/email/private/add", map[string]any{})
	if r.status == http.StatusUnauthorized && errors.Is(err, ErrInvalidSession) {
		// Only an explicit 401 before a candidate exists permits one retry.
		// Never replay a timeout, an ambiguous result, or completion.
		s, err = c.RefreshAccountSession(ctx, s)
		if err == nil {
			r, err = c.accountManagementCall(ctx, &s, http.MethodPost, "/account/manage/email/private/add", map[string]any{})
		}
	}
	if err != nil {
		return Alias{}, s, err
	}
	var candidate struct {
		EmailAddress string `json:"emailAddress"`
	}
	if json.Unmarshal(r.body, &candidate) != nil || !validAccountAliasAddress(candidate.EmailAddress) {
		return Alias{}, s, r.operationError("account generate response", ErrInvalidResponse, nil)
	}
	return c.CompleteAccountAlias(ctx, s, candidate.EmailAddress, label, note)
}

// CompleteAccountAlias finishes a previously generated address. Unlike the
// generate operation, repeating this request retains the same email address,
// so one short retry is safe for a transient 5xx response.
func (c *Client) CompleteAccountAlias(ctx context.Context, s AccountSession, emailAddress, label, note string) (Alias, AccountSession, error) {
	emailAddress = strings.TrimSpace(emailAddress)
	if s.APIKey == "" || s.SCNT == "" || s.RefreshRejected || !validAccountAliasAddress(emailAddress) {
		return Alias{}, s, ErrInvalidSession
	}
	alias := Alias{HME: strings.ToLower(emailAddress), Label: label, Note: note, Origin: "APPLE_ACCOUNT"}
	retriedAfter5xx := false
	r, err := c.accountManagementCall(ctx, &s, http.MethodPut, "/account/manage/email/private/add/complete", map[string]string{"emailAddress": emailAddress, "label": label, "note": note})
	if err != nil && r.status >= http.StatusInternalServerError && r.status < 600 && ctx.Err() == nil {
		// Replaying completion for the same generated email is idempotent; do
		// not replay the preceding address-generation request.
		retriedAfter5xx = true
		timer := time.NewTimer(600 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return alias, s, ctx.Err()
		case <-timer.C:
		}
		r, err = c.accountManagementCall(ctx, &s, http.MethodPut, "/account/manage/email/private/add/complete", map[string]string{"emailAddress": emailAddress, "label": label, "note": note})
	}
	if err != nil {
		// Only explicit rejection on the initial attempt clears the candidate.
		// If a prior 5xx occurred, Apple may have committed the address before
		// returning 429/401 on replay, so retain it for directory reconciliation.
		if !retriedAfter5xx && (IsRateLimited(err) || errors.Is(err, ErrAliasCapacity) || errors.Is(err, ErrInvalidSession)) {
			return Alias{}, s, err
		}
		return alias, s, err
	}
	var completed struct {
		EmailAddress string `json:"emailAddress"`
		ID           string `json:"id"`
		Active       bool   `json:"active"`
	}
	if json.Unmarshal(r.body, &completed) != nil || completed.ID == "" || completed.EmailAddress != "" && !strings.EqualFold(completed.EmailAddress, emailAddress) {
		return alias, s, r.operationError("account complete response", ErrInvalidResponse, nil)
	}
	alias.AnonymousID = completed.ID
	alias.IsActive = completed.Active
	// The shared Web directory path confirms activation and forwarding.
	return alias, s, nil
}

func validAccountAliasAddress(address string) bool {
	address = strings.TrimSpace(address)
	parts := strings.Split(address, "@")
	return len(parts) == 2 && parts[0] != "" && strings.EqualFold(parts[1], "icloud.com") && !strings.ContainsAny(address, " \r\n\t<>")
}

// GetAccountAlias verifies one completed address independently of Apple's list
// projections, which can omit an address that the detail endpoint has activated.
func (c *Client) GetAccountAlias(ctx context.Context, s AccountSession, expected Alias) (Alias, AccountSession, error) {
	if s.APIKey == "" || s.SCNT == "" || s.RefreshRejected || !validAccountAliasAddress(expected.HME) ||
		strings.TrimSpace(expected.AnonymousID) == "" || len(expected.AnonymousID) > 1024 {
		return Alias{}, s, ErrInvalidSession
	}
	r, err := c.accountManagementCall(ctx, &s, http.MethodGet,
		"/account/manage/email/private/"+url.PathEscape(expected.AnonymousID)+".em", nil)
	if err != nil {
		return Alias{}, s, err
	}
	var detail struct {
		EmailAddress   string `json:"emailAddress"`
		ID             string `json:"id"`
		ForwardToEmail string `json:"forwardToEmail"`
		Active         *bool  `json:"active"`
		Exists         *bool  `json:"exists"`
	}
	if json.Unmarshal(r.body, &detail) != nil || detail.ID != expected.AnonymousID ||
		!strings.EqualFold(detail.EmailAddress, expected.HME) || detail.Active == nil || !*detail.Active ||
		detail.Exists == nil || !*detail.Exists || strings.TrimSpace(detail.ForwardToEmail) == "" {
		return Alias{}, s, r.operationError("account alias detail response", ErrInvalidResponse, nil)
	}
	expected.IsActive = true
	expected.ForwardToEmail = detail.ForwardToEmail
	return expected, s, nil
}

func accountHashcash(ctx context.Context, bits int, challenge string) (string, error) {
	if bits < 1 || bits > 24 || challenge == "" || len(challenge) > 1024 {
		return "", operationError("account proof challenge", ErrInvalidResponse, 0, nil)
	}
	prefix := fmt.Sprintf("1:%d:%s:%s::", bits, time.Now().UTC().Format("20060102150405"), challenge)
	for n := uint64(0); n < 1<<27; n++ {
		if n%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		proof := prefix + strconv.FormatUint(n, 36)
		digest := sha1.Sum([]byte(proof))
		zeros := 0
		for _, b := range digest {
			if b == 0 {
				zeros += 8
				continue
			}
			for mask := byte(128); b&mask == 0; mask >>= 1 {
				zeros++
			}
			break
		}
		if zeros >= bits {
			return proof, nil
		}
	}
	return "", operationError("account proof exhausted", ErrService, 0, nil)
}
