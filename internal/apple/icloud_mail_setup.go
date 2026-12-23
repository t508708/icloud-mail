package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ICloudTermsInfo describes the iCloud terms version and regional privacy
// notices required before an Apple ID can finish iCloud Web setup.
type ICloudTermsInfo struct {
	Country             string
	TermsVersion        int
	RequireGCBDPrivacy  bool
	RequireApplePrivacy bool
}

// EmailSuggestion represents a recommended @icloud.com address returned by
// Apple's mail account onboarding service.
type EmailSuggestion struct {
	PatternID string `json:"patternId"`
	Email     string `json:"name"`
}

// EmailAvailabilityResult reports whether a candidate @icloud.com address can
// be claimed by the authenticated account.
type EmailAvailabilityResult struct {
	Email     string `json:"email"`
	Available bool   `json:"available"`
}

// ErrMailActivationFailedBeforeWrite indicates ActivateICloudEmail failed
// before dispatching the irreversible POST /mailacct/v1/web/activateEmail write.
var ErrMailActivationFailedBeforeWrite = errors.New("mail activation failed before write")

type inlinePre2FATermsContextKey struct{}

// WithInlinePre2FATerms enables inline pre-2FA Setup terms inspection and
// acceptance inside the same 409 SignIn session so callers do not need a
// separate throwaway SRP round-trip before interactive/local-code sign-in.
func WithInlinePre2FATerms(ctx context.Context, locale string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, inlinePre2FATermsContextKey{}, strings.TrimSpace(locale))
}

func inlinePre2FATermsFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	locale, ok := ctx.Value(inlinePre2FATermsContextKey{}).(string)
	return locale, ok
}

// SupportsInlinePre2FATerms reports that Client performs pre-2FA Setup terms
// handling inline during SignIn when WithInlinePre2FATerms is set on ctx.
func (c *Client) SupportsInlinePre2FATerms() bool {
	return c != nil
}

func (op *operation) currentSetupBase() string {
	op.resolveSetupRegion()
	if cleanOrigin, _, ok := normalizeSetupServiceURL(op.session.SetupServiceURL); ok {
		return cleanOrigin + "/setup/ws/1"
	}
	return op.endpoints.Setup
}

func normalizeTermsLocaleForSession(locale string, region Region, countryCode string) string {
	locale = strings.TrimSpace(locale)
	if locale != "" {
		return locale
	}
	return LocaleProfileForCountry(countryCode, region).TermsLocale
}

func (op *operation) setupQuery() url.Values {
	q := url.Values{}
	q.Set("clientBuildNumber", op.owner.clientBuildNumber)
	q.Set("clientMasteringNumber", op.owner.clientMasteringNumber)
	if op.session.ClientID != "" {
		q.Set("clientId", op.session.ClientID)
	}
	if op.session.DSID != "" {
		q.Set("dsid", op.session.DSID)
	}
	return q
}

func parseTermsVersion(raw json.RawMessage) (int, error) {
	trimmed := bytes.TrimSpace(raw)
	text := string(trimmed)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return 0, errors.New("invalid iCloud terms version")
		}
		text = strings.TrimSpace(text)
	}
	version, err := strconv.Atoi(text)
	if err != nil || version <= 0 || strings.HasPrefix(text, "+") {
		return 0, errors.New("iCloud terms version must be a positive integer")
	}
	return version, nil
}

func (op *operation) fetchICloudTerms(ctx context.Context, locale string) (ICloudTermsInfo, error) {
	var info ICloudTermsInfo
	locale = normalizeTermsLocaleForSession(locale, op.sessionRegion(), op.sessionCountryCode())
	response, targetURL, err := op.requestSetupAction(ctx, "get iCloud terms", op.currentSetupBase(), "getTerms", op.setupQuery(), false, func() ([]byte, error) {
		return json.Marshal(map[string]string{"locale": locale})
	})
	if err != nil {
		return info, err
	}
	if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == 450 {
		return info, response.operationError("get iCloud terms", ErrInvalidSession, nil)
	}
	if response.status < 200 || response.status >= 300 {
		return info, responseError("get iCloud terms", ErrService, response)
	}
	if origin := setupOriginFromURL(targetURL); origin != "" {
		op.session.SetupServiceURL = origin
	}

	var raw struct {
		Success     *bool  `json:"success"`
		Country     string `json:"country"`
		ICloudTerms struct {
			Version json.RawMessage `json:"version"`
		} `json:"iCloudTerms"`
		Version                   json.RawMessage `json:"version"`
		GCBDPrivacyNoticeTitle    string          `json:"gcbdPrivacyNoticeTitle"`
		GCBDPrivacyNoticeContent  string          `json:"gcbdPrivacyNoticeContent"`
		GCBDPrivacyNoticeMessage  string          `json:"gcbdPrivacyNoticeMessage"`
		ApplePrivacyNoticeTitle   string          `json:"applePrivacyNoticeTitle"`
		ApplePrivacyNoticeContent string          `json:"applePrivacyNoticeContent"`
		ApplePrivacyNoticeMessage string          `json:"applePrivacyNoticeMessage"`
		ShowGCBDPrivacyNotice     bool            `json:"showGcbdPrivacyNotice"`
		ShowApplePrivacyNotice    bool            `json:"showApplePrivacyNotice"`
	}
	if err := json.Unmarshal(response.body, &raw); err != nil {
		return info, response.operationError("decode iCloud terms", ErrInvalidResponse, err)
	}
	if raw.Success != nil && !*raw.Success {
		return info, response.operationError("get iCloud terms", ErrService, nil)
	}
	versionField := raw.ICloudTerms.Version
	if versionField == nil {
		versionField = raw.Version
	}
	version, err := parseTermsVersion(versionField)
	if err != nil {
		return info, response.operationError("decode iCloud terms version", ErrInvalidResponse, err)
	}
	country := strings.TrimSpace(raw.Country)
	if country == "" {
		country = strings.TrimSpace(op.session.CountryCode)
	} else if op.session.CountryCode == "" {
		op.session.CountryCode = country
	}
	if _, setupRegion, ok := normalizeSetupServiceURL(op.session.SetupServiceURL); ok {
		op.setRegion(setupRegion)
	} else if op.session.Region != RegionGlobal && op.session.Region != RegionChina {
		if detected, known := RegionForCountry(country); known {
			op.setRegion(detected)
		}
	}

	isChina := chinaPartitionFor(op.session.Region, country)
	var requireGCBD, requireApple bool
	if isChina {
		requireGCBD = true
		requireApple = raw.ShowApplePrivacyNotice || op.session.ShowApplePrivacyNotice
	} else {
		requireApple = raw.ShowApplePrivacyNotice || op.session.ShowApplePrivacyNotice
		requireGCBD = raw.ShowGCBDPrivacyNotice || op.session.ShowGCBDPrivacyNotice
	}

	info = ICloudTermsInfo{
		Country:             country,
		TermsVersion:        version,
		RequireGCBDPrivacy:  requireGCBD,
		RequireApplePrivacy: requireApple,
	}
	return info, nil
}

func buildRepairDonePayload(_ Session, info ICloudTermsInfo) map[string]any {
	payload := map[string]any{
		"acceptedICloudTerms": info.TermsVersion,
	}
	if info.RequireGCBDPrivacy {
		payload["gcbdPrivacyNoticeAccepted"] = true
	}
	if info.RequireApplePrivacy {
		payload["applePrivacyNoticeAccepted"] = true
	}
	return payload
}

func (op *operation) submitRepairDone(ctx context.Context, info ICloudTermsInfo) error {
	if info.TermsVersion <= 0 {
		return operationError("accept iCloud terms", ErrInvalidResponse, 0, errors.New("missing positive iCloud terms version"))
	}
	payload := buildRepairDonePayload(*op.session, info)
	response, targetURL, err := op.requestSetupAction(ctx, "accept iCloud terms", op.currentSetupBase(), "repairDone", op.setupQuery(), false, func() ([]byte, error) {
		return json.Marshal(payload)
	})
	if err != nil {
		return err
	}
	if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == 450 {
		return response.operationError("accept iCloud terms", ErrInvalidSession, nil)
	}
	if response.status != http.StatusOK {
		return responseError("accept iCloud terms", ErrService, response)
	}
	if origin := setupOriginFromURL(targetURL); origin != "" {
		op.session.SetupServiceURL = origin
	}
	if trimmed := bytes.TrimSpace(response.body); len(trimmed) > 0 {
		var ack struct {
			Success *bool `json:"success"`
		}
		if err := json.Unmarshal(trimmed, &ack); err != nil {
			return response.operationError("decode iCloud terms acceptance", ErrInvalidResponse, err)
		}
		if ack.Success != nil && !*ack.Success {
			return responseError("accept iCloud terms", ErrService, response)
		}
	}
	return nil
}

// A successful HSA login is not sufficient for MCC mail calls. Apple expects
// the web session and PCS-Mail cookies that are normally issued by repairDone.
func hasWebMailAuthCookiePair(cookies []PersistentCookie) bool {
	var hasLogin, hasPCS bool
	for _, cookie := range cookies {
		switch {
		case strings.EqualFold(strings.TrimSpace(cookie.Name), "X-APPLE-WEBAUTH-LOGIN") && strings.TrimSpace(cookie.Value) != "":
			hasLogin = true
		case strings.EqualFold(strings.TrimSpace(cookie.Name), "X-APPLE-WEBAUTH-PCS-Mail") && strings.TrimSpace(cookie.Value) != "":
			hasPCS = true
		}
	}
	return hasLogin && hasPCS
}

// HasWebMailLoginCookie reports whether the web session has the primary
// WEBAUTH login cookie required by the mail onboarding gateway.
func HasWebMailLoginCookie(cookies []PersistentCookie) bool {
	for _, cookie := range cookies {
		if strings.EqualFold(strings.TrimSpace(cookie.Name), "X-APPLE-WEBAUTH-LOGIN") && strings.TrimSpace(cookie.Value) != "" {
			return true
		}
	}
	return false
}

func (op *operation) hasWebMailAuthCookiePair() bool {
	if op == nil || op.jar == nil {
		return false
	}
	return hasWebMailAuthCookiePair(op.jar.Export())
}

// GetICloudTerms queries Apple's setup service for pending iCloud terms and
// regional privacy notice requirements.
func (c *Client) GetICloudTerms(ctx context.Context, session Session, locale string) (result Session, info ICloudTermsInfo, err error) {
	if c == nil {
		return session, info, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	result = session
	if result.ClientID == "" {
		if id, idErr := c.newUUID(); idErr == nil {
			result.ClientID = id
		}
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, info, err
	}
	defer op.persist(&result)

	info, err = op.fetchICloudTerms(ctx, locale)
	return result, info, err
}

// AcceptICloudTerms fetches the current iCloud terms version, submits regional
// privacy and terms acceptance via repairDone, and refreshes webservices.
func (c *Client) AcceptICloudTerms(ctx context.Context, session Session, locale string) (Session, error) {
	if c == nil {
		return session, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	result, info, err := c.GetICloudTerms(ctx, session, locale)
	if err != nil {
		return result, err
	}
	isChina := chinaPartitionFor(result.Region, info.Country)
	noPendingTerms := !result.TermsUpdateNeeded && !result.RepairNeeded && !info.RequireApplePrivacy && !info.RequireGCBDPrivacy
	hasRequiredMailCookie := hasWebMailAuthCookiePair(result.Cookies)
	if !result.HasICloudMail {
		hasRequiredMailCookie = HasWebMailLoginCookie(result.Cookies)
	}
	if !isChina && noPendingTerms && hasRequiredMailCookie {
		return c.refreshSessionAfterTerms(ctx, result)
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	err = op.submitRepairDone(ctx, info)
	op.persist(&result)
	if err != nil {
		if noPendingTerms && !errors.Is(err, ErrInvalidSession) {
			if refreshed, refreshErr := c.refreshSessionAfterTerms(ctx, result); refreshErr == nil {
				return refreshed, nil
			}
		}
		return result, err
	}
	return c.refreshSessionAfterTerms(ctx, result)
}

// AcceptPendingICloudTermsPre2FA signs into Apple SRP up to the pre-2FA repair
// state and accepts pending iCloud / GCBD terms without triggering 2FA code
// delivery or verification. It returns true if terms were accepted.
func (c *Client) AcceptPendingICloudTermsPre2FA(ctx context.Context, appleID, password string, preferredRegion Region, locale string) (bool, error) {
	if c == nil {
		return false, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	if preferredRegion == "" {
		preferredRegion = RegionGlobal
	}
	if _, ok := c.endpoints[preferredRegion]; !ok {
		return false, fmt.Errorf("%w: unknown region %q", ErrInvalidConfig, preferredRegion)
	}
	appleID = strings.ToLower(strings.TrimSpace(appleID))
	if appleID == "" || password == "" {
		return false, operationError("sign in", ErrAuthentication, 0, nil)
	}
	frameID, err := c.newUUID()
	if err != nil {
		return false, operationError("sign in", ErrAuthentication, 0, err)
	}
	clientID, err := c.newUUID()
	if err != nil {
		return false, operationError("sign in", ErrAuthentication, 0, err)
	}
	session := Session{
		Region:   preferredRegion,
		AppleID:  appleID,
		FrameID:  frameID,
		ClientID: clientID,
	}
	op, err := c.newOperationForContext(ctx, &session)
	if err != nil {
		return false, err
	}
	requestedLocale := strings.TrimSpace(locale)

	if err := op.authorize(ctx); err != nil {
		return false, err
	}
	status, _, err := op.authenticateSRP(ctx, appleID, password)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		account, loginErr := op.accountLogin(ctx)
		if errors.Is(loginErr, ErrTermsRequired) {
			// A notice or repair cookie alone only reports pending setup.
			var upstream *Error
			if !errors.As(loginErr, &upstream) || upstream.AccountAction == nil ||
				(upstream.AccountAction.Reason != "terms_update" && upstream.AccountAction.Reason != "account_repair") {
				return false, loginErr
			}
			op.persist(&session)
			if _, acceptErr := c.AcceptICloudTerms(ctx, session, requestedLocale); acceptErr != nil {
				return false, acceptErr
			}
			return true, nil
		}
		if loginErr != nil {
			return false, loginErr
		}
		session.applyAccount(account)
		op.persist(&session)
		if session.TermsUpdateNeeded || session.ShowGCBDPrivacyNotice || session.ShowApplePrivacyNotice || !op.hasWebMailAuthCookiePair() {
			if _, acceptErr := c.AcceptICloudTerms(ctx, session, requestedLocale); acceptErr != nil {
				return false, acceptErr
			}
			return true, nil
		}
		return false, nil

	case http.StatusConflict:
		return op.acceptPre2FATermsInCurrentSession(ctx, requestedLocale)

	default:
		return false, operationError("complete SRP sign in", ErrInvalidResponse, status, nil)
	}
}

func (op *operation) acceptPre2FATermsInCurrentSession(ctx context.Context, requestedLocale string) (bool, error) {
	if op.session.SessionToken == "" {
		return false, operationError("exchange Apple session token", ErrInvalidSession, http.StatusConflict, nil)
	}
	op.resolveSetupRegion()
	q := op.setupQuery()
	if reqID, err := op.owner.newUUID(); err == nil && reqID != "" {
		q.Set("requestId", reqID)
	}
	response, targetURL, loginErr := op.requestSetupAction(ctx, "exchange Apple session token", op.endpoints.Setup, "accountLogin", q, false, func() ([]byte, error) {
		return json.Marshal(map[string]any{
			"dsWebAuthToken":     op.session.SessionToken,
			"accountCountryCode": op.session.CountryCode,
			"extended_login":     false,
		})
	})
	if loginErr != nil {
		return false, loginErr
	}
	if response.status == http.StatusUnauthorized || response.status == http.StatusForbidden || response.status == 450 {
		return false, response.operationError("exchange Apple session token", ErrInvalidSession, nil)
	}
	if response.status < 200 || response.status >= 300 {
		return false, responseError("exchange Apple session token", ErrService, response)
	}
	var pre2FALogin struct {
		accountResponse
		ShowGCBDTermsNotification bool `json:"showGCBDTermsNotification"`
	}
	if err := json.Unmarshal(response.body, &pre2FALogin); err != nil {
		return false, response.operationError("decode Apple account", ErrInvalidResponse, err)
	}
	op.session.applyPendingAccountMetadata(response.body, targetURL)
	if dsid := strings.TrimSpace(string(pre2FALogin.DSInfo.DSID)); dsid != "" {
		op.session.DSID = dsid
		op.seedWebClientCookies(targetURL, dsid)
	}
	if origin := setupOriginFromURL(targetURL); origin != "" {
		if acctWS, hasAcct := pre2FALogin.Webservices["account"]; !hasAcct || strings.TrimSpace(acctWS.URL) == "" {
			op.session.SetupServiceURL = origin
		}
	}
	if pre2FALogin.ShowGCBDTermsNotification {
		op.session.ShowGCBDPrivacyNotice = true
	}
	needsTerms := pre2FALogin.TermsUpdateNeeded ||
		pre2FALogin.IsRepairNeeded ||
		pre2FALogin.ShowGCBDPrivacyNotice ||
		pre2FALogin.ShowGCBDTermsNotification
	if !needsTerms && op.hasWebMailAuthCookiePair() {
		return false, nil
	}
	info, termsErr := op.fetchICloudTerms(ctx, requestedLocale)
	if termsErr != nil {
		return false, termsErr
	}
	if err := op.submitRepairDone(ctx, info); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Client) refreshSessionAfterTerms(ctx context.Context, session Session) (Session, error) {
	result := session
	if result.SessionToken != "" {
		op, err := c.newOperationForContext(ctx, &result)
		if err != nil {
			return result, err
		}
		account, err := op.accountLogin(ctx)
		op.persist(&result)
		if err != nil {
			return result, err
		}
		result.applyAccount(account)
		result.ValidatedAt = time.Now().UTC()
		if result.TermsUpdateNeeded || result.ShowGCBDPrivacyNotice || result.ShowApplePrivacyNotice || strings.TrimSpace(result.DSID) == "" {
			return result, nonRetryableAppleError(fmt.Errorf("%w: iCloud terms remain pending after acceptance", ErrTermsRequired))
		}
		return result, nil
	}
	validated, err := c.Validate(ctx, result)
	if err != nil {
		return validated, err
	}
	if validated.TermsUpdateNeeded || validated.ShowGCBDPrivacyNotice || validated.ShowApplePrivacyNotice || strings.TrimSpace(validated.DSID) == "" {
		return validated, nonRetryableAppleError(fmt.Errorf("%w: iCloud terms remain pending after acceptance", ErrTermsRequired))
	}
	return validated, nil
}

func validMCCGatewayURL(raw string) (*url.URL, string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !validICloudServiceURL(u) {
		return nil, "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !strings.HasSuffix(host, ".icloud.com") && !strings.HasSuffix(host, ".icloud.com.cn") {
		return nil, "", false
	}
	clean := &url.URL{
		Scheme: "https",
		Host:   host,
		Path:   strings.TrimRight(u.Path, "/"),
	}
	return clean, clean.String(), true
}

func redirectedMCCGatewayBase(current *url.URL, resp responseData) (*url.URL, string, bool) {
	candidates := make([]string, 0, 3)
	if resp.header != nil {
		if mmeHost := strings.TrimSpace(resp.header.Get("X-Apple-MMe-Host")); mmeHost != "" {
			if strings.Contains(mmeHost, "://") {
				candidates = append(candidates, mmeHost)
			} else {
				candidates = append(candidates, "https://"+mmeHost)
			}
		}
	}
	if resp.status == http.StatusMisdirectedRequest && len(bytes.TrimSpace(resp.body)) > 0 {
		var doc struct {
			Host    string `json:"host"`
			MMeHost string `json:"mmeHost"`
			URL     string `json:"url"`
		}
		if json.Unmarshal(resp.body, &doc) == nil {
			for _, raw := range []string{doc.URL, doc.MMeHost, doc.Host} {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					continue
				}
				if strings.Contains(raw, "://") {
					candidates = append(candidates, raw)
				} else {
					candidates = append(candidates, "https://"+raw)
				}
			}
		}
	}
	for _, cand := range candidates {
		derived, ok := derivePartitionMCCGatewayURL(cand)
		if !ok {
			continue
		}
		parsed, clean, valid := validMCCGatewayURL(derived)
		if !valid {
			continue
		}
		if current != nil && strings.EqualFold(parsed.Host, current.Host) {
			continue
		}
		return parsed, clean, true
	}
	return nil, "", false
}

func (c *Client) ensureMailOnboardingSession(ctx context.Context, session Session) (Session, *url.URL, error) {
	result := session
	if _, setupRegion, ok := normalizeSetupServiceURL(result.SetupServiceURL); ok {
		result.Region = setupRegion
	} else if !((!result.ValidatedAt.IsZero() || strings.TrimSpace(result.DSID) != "") &&
		(result.Region == RegionGlobal || result.Region == RegionChina)) {
		if detected, known := RegionForCountry(result.CountryCode); known {
			result.Region = detected
		}
	}
	if result.ClientID == "" {
		if id, err := c.newUUID(); err == nil {
			result.ClientID = id
		}
	}
	if explicit := strings.TrimSpace(result.MailGatewayURL); explicit != "" {
		result.MCCGatewayURL = explicit
	} else if derived, ok := derivePartitionMCCGatewayURL(result.SetupServiceURL); ok {
		result.MCCGatewayURL = derived
	} else if strings.TrimSpace(result.MCCGatewayURL) == "" {
		for _, cand := range []string{result.MailURL, result.PremiumMailSettingsURL} {
			if derived, ok := derivePartitionMCCGatewayURL(cand); ok {
				result.MCCGatewayURL = derived
				break
			}
		}
	}
	if strings.TrimSpace(result.MCCGatewayURL) == "" || strings.TrimSpace(result.DSID) == "" {
		validated, err := c.Validate(ctx, result)
		if err != nil {
			return validated, nil, err
		}
		result = validated
		if explicit := strings.TrimSpace(result.MailGatewayURL); explicit != "" {
			result.MCCGatewayURL = explicit
		} else if derived, ok := derivePartitionMCCGatewayURL(result.SetupServiceURL); ok {
			result.MCCGatewayURL = derived
		}
	}
	parsed, clean, ok := validMCCGatewayURL(result.MCCGatewayURL)
	if ok {
		if strings.HasSuffix(parsed.Hostname(), ".icloud.com.cn") {
			result.Region = RegionChina
		} else if result.Region == "" {
			result.Region = RegionGlobal
		}
		result.MCCGatewayURL = clean
	} else {
		parsed = nil
		if result.Region == "" {
			if chinaCountry(result.CountryCode) {
				result.Region = RegionChina
			} else {
				result.Region = RegionGlobal
			}
		}
	}
	return result, parsed, nil
}

const mccOnboardingBuild = "2646Hotfix97"

func (c *Client) mccGatewayBuildNumbers() (string, string) {
	build := strings.TrimSpace(c.clientBuildNumber)
	mastering := strings.TrimSpace(c.clientMasteringNumber)
	if build == "" || build == defaultBuild {
		build = mccOnboardingBuild
	}
	if mastering == "" || mastering == defaultMastering {
		mastering = mccOnboardingBuild
	}
	return build, mastering
}

func (c *Client) mccGatewayRequestURL(base *url.URL, session Session, endpoint string, extra url.Values) string {
	u := *base
	u.Path = strings.TrimRight(u.Path, "/") + endpoint
	q := url.Values{}
	for k, vals := range extra {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	build, mastering := c.mccGatewayBuildNumbers()
	q.Set("clientBuildNumber", build)
	q.Set("clientMasteringNumber", mastering)
	if session.ClientID != "" {
		q.Set("clientId", session.ClientID)
	}
	if session.DSID != "" {
		q.Set("dsid", session.DSID)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

type rawEmailSuggestion struct {
	ID        json.RawMessage `json:"id"`
	PatternID json.RawMessage `json:"patternId"`
	Name      string          `json:"name"`
	Email     string          `json:"email"`
}

func parseSuggestionID(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", err
		}
		return strings.TrimSpace(s), nil
	}
	var num json.Number
	if err := json.Unmarshal(trimmed, &num); err == nil {
		return strings.TrimSpace(num.String()), nil
	}
	return "", errors.New("suggestion id must be a string or number")
}

func (s *EmailSuggestion) unmarshalSuggestionEntry(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var email string
		if err := json.Unmarshal(trimmed, &email); err != nil {
			return err
		}
		s.Email = strings.TrimSpace(email)
		return nil
	}
	var obj rawEmailSuggestion
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	patternID, err := parseSuggestionID(obj.PatternID)
	if err != nil {
		return err
	}
	if patternID == "" {
		patternID, err = parseSuggestionID(obj.ID)
		if err != nil {
			return err
		}
	}
	email := strings.TrimSpace(obj.Name)
	if email == "" {
		email = strings.TrimSpace(obj.Email)
	}
	s.PatternID = patternID
	s.Email = email
	return nil
}

func isDefinitePreWriteMailSetupStatus(status int) bool {
	switch status {
	case http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusMisdirectedRequest,
		http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

func isInvalidOrigin403(resp responseData) bool {
	return resp.status == http.StatusForbidden && bytes.Contains(resp.body, []byte("INVALID_REQUEST_OGN"))
}

func mccMailFallbackOrigin(result Session, requestURL string) string {
	u, err := url.Parse(strings.TrimSpace(requestURL))
	if err != nil {
		return ""
	}
	if result.Region == RegionChina || strings.HasSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".icloud.com.cn") {
		return "https://www-mail.icloud.com.cn"
	}
	return "https://www-mail.icloud.com"
}

func (op *operation) mccMailAcctHeaders(targetURL, originOverride string, hasJSONBody bool) (http.Header, string) {
	acceptLang, _, _ := op.regionLocale()
	home := op.serviceHomeOriginForURL(targetURL)
	usedOrigin := home
	fetchSite := "same-site"
	if trimmed := strings.TrimSpace(originOverride); trimmed != "" {
		usedOrigin = trimmed
		if !strings.EqualFold(trimmed, home) {
			fetchSite = "cross-site"
		}
	}
	headers := make(http.Header)
	headers.Set("Accept", "*/*")
	headers.Set("Accept-Language", acceptLang)
	if hasJSONBody {
		headers.Set("Content-Type", "application/json")
	}
	headers.Set("Origin", usedOrigin)
	headers.Set("Referer", usedOrigin+"/")
	headers.Set("Sec-Fetch-Dest", "empty")
	headers.Set("Sec-Fetch-Mode", "cors")
	headers.Set("Sec-Fetch-Site", fetchSite)
	headers.Set("User-Agent", userAgent)
	return headers, usedOrigin
}

func (c *Client) doMCCMailAcctRequest(
	ctx context.Context,
	op *operation,
	result *Session,
	base **url.URL,
	opName, method, endpoint string,
	extraQuery url.Values,
	payload any,
	postWriteRedirected *bool,
) (responseData, string, string, error) {
	hasBody := payload != nil
	redirected := func() bool {
		return postWriteRedirected != nil && *postWriteRedirected
	}
	sendOnce := func(originOverride string) (responseData, string, string, error) {
		reqURL := c.mccGatewayRequestURL(*base, *result, endpoint, extraQuery)
		op.seedWebClientCookies(reqURL, result.DSID)
		headers, usedOrigin := op.mccMailAcctHeaders(reqURL, originOverride, hasBody)
		resp, err := op.request(ctx, opName, method, reqURL, payload, headers)
		if err == nil && !redirected() && resp.status == http.StatusMisdirectedRequest {
			if nextBase, nextClean, ok := redirectedMCCGatewayBase(*base, resp); ok {
				*base = nextBase
				result.MCCGatewayURL = nextClean
				reqURL = c.mccGatewayRequestURL(*base, *result, endpoint, extraQuery)
				headers, usedOrigin = op.mccMailAcctHeaders(reqURL, originOverride, hasBody)
				resp, err = op.request(ctx, opName, method, reqURL, payload, headers)
			}
		}
		return resp, reqURL, usedOrigin, err
	}

	resp, reqURL, usedOrigin, err := sendOnce("")
	if err == nil && !redirected() && isInvalidOrigin403(resp) {
		logMailOnboardingUpstreamFailure(ctx, opName, reqURL, usedOrigin, *result, resp)
		if altOrigin := mccMailFallbackOrigin(*result, reqURL); altOrigin != "" && !strings.EqualFold(altOrigin, usedOrigin) {
			altResp, altURL, altUsedOrigin, altErr := sendOnce(altOrigin)
			if altErr != nil {
				resp, reqURL, usedOrigin, err = altResp, altURL, altUsedOrigin, altErr
			} else if !isInvalidOrigin403(altResp) {
				resp, reqURL, usedOrigin = altResp, altURL, altUsedOrigin
			}
		}
	}
	if err != nil || redirected() {
		return resp, reqURL, usedOrigin, err
	}
	if resp.status == http.StatusUnauthorized ||
		resp.status == http.StatusForbidden ||
		resp.status == http.StatusMisdirectedRequest ||
		resp.status == 450 {
		prevPrimary := result.PrimaryEmail
		validated, valErr := c.Validate(ctx, *result)
		if valErr != nil && ctx.Err() != nil {
			return resp, reqURL, usedOrigin, ctx.Err()
		}
		if valErr == nil {
			if strings.TrimSpace(validated.PrimaryEmail) == "" && strings.TrimSpace(prevPrimary) != "" {
				validated.PrimaryEmail = prevPrimary
			}
			if explicit := strings.TrimSpace(validated.MailGatewayURL); explicit != "" {
				validated.MCCGatewayURL = explicit
			} else if derived, ok := derivePartitionMCCGatewayURL(validated.SetupServiceURL); ok {
				validated.MCCGatewayURL = derived
			}
			if nextBase, nextClean, ok := validMCCGatewayURL(validated.MCCGatewayURL); ok {
				*base = nextBase
				validated.MCCGatewayURL = nextClean
			}
			*result = validated
			if freshOp, opErr := c.newOperationForContext(ctx, result); opErr == nil {
				op.session = result
				op.jar = freshOp.jar
				op.endpoints = freshOp.endpoints
				if op.http != nil && freshOp.http != nil {
					op.http.Jar = freshOp.http.Jar
				}
			}
			resp, reqURL, usedOrigin, err = sendOnce("")
			if err == nil && !redirected() && isInvalidOrigin403(resp) {
				if altOrigin := mccMailFallbackOrigin(*result, reqURL); altOrigin != "" && !strings.EqualFold(altOrigin, usedOrigin) {
					altResp, altURL, altUsedOrigin, altErr := sendOnce(altOrigin)
					if altErr != nil {
						resp, reqURL, usedOrigin, err = altResp, altURL, altUsedOrigin, altErr
					} else if !isInvalidOrigin403(altResp) {
						resp, reqURL, usedOrigin = altResp, altURL, altUsedOrigin
					}
				}
			}
		}
	}
	return resp, reqURL, usedOrigin, err
}

func cookieNamesForDiagnostics(cookies []PersistentCookie) []string {
	if len(cookies) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(cookies))
	out := make([]string, 0, len(cookies))
	for _, ck := range cookies {
		name := strings.TrimSpace(ck.Name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func jsonTopLevelKeys(raw []byte) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(trimmed, &doc) != nil || len(doc) == 0 {
		return nil
	}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func logMailOnboardingUpstreamFailure(ctx context.Context, opName, rawURL, reqOrigin string, session Session, resp responseData) {
	host, path := "", ""
	if u, err := url.Parse(rawURL); err == nil {
		host = u.Hostname()
		path = u.Path
	}
	var errText, errCode, reason, msgText string
	var usernameCode *int
	var success *bool
	if trimmed := bytes.TrimSpace(resp.body); len(trimmed) > 0 && trimmed[0] == '{' {
		var doc map[string]any
		if json.Unmarshal(trimmed, &doc) == nil {
			if b, ok := doc["success"].(bool); ok {
				success = &b
			}
			if n, ok := doc["usernameErrorCode"].(float64); ok {
				iv := int(n)
				usernameCode = &iv
			}
			for _, k := range []string{"errorCode", "error_code", "code", "serverErrorCode"} {
				if v, ok := doc[k]; ok && v != nil {
					errCode = fmt.Sprint(v)
					break
				}
			}
			if v, ok := doc["reason"].(string); ok {
				reason = strings.TrimSpace(v)
			}
			for _, k := range []string{"errorMessage", "message", "detail", "description", "status"} {
				if v, ok := doc[k]; ok && v != nil {
					msgText = strings.TrimSpace(fmt.Sprint(v))
					if msgText != "" {
						break
					}
				}
			}
			switch v := doc["error"].(type) {
			case string:
				errText = strings.TrimSpace(v)
			case float64:
				errText = strconv.Itoa(int(v))
			case map[string]any:
				if c, ok := v["code"]; ok && c != nil && errCode == "" {
					errCode = fmt.Sprint(c)
				}
				if r, ok := v["reason"].(string); ok && reason == "" {
					reason = strings.TrimSpace(r)
				}
				if m, ok := v["message"].(string); ok && msgText == "" {
					msgText = strings.TrimSpace(m)
				}
			}
		}
	}
	rawPreview := strings.TrimSpace(string(resp.body))
	rawPreview = strings.ReplaceAll(rawPreview, "\n", " ")
	rawPreview = strings.ReplaceAll(rawPreview, "\r", " ")
	if len(rawPreview) > 240 {
		rawPreview = rawPreview[:240]
	}
	cookieSummary := strings.Join(cookieNamesForDiagnostics(session.Cookies), ",")
	diagDetail := fmt.Sprintf("region=%s country=%s code=%s msg=%s cookies=%s body=%s",
		string(session.Region), session.CountryCode, errCode, msgText, cookieSummary, rawPreview)
	slog.WarnContext(ctx, "apple_mail_onboarding_upstream_non2xx",
		"op", opName,
		"host", host,
		"path", path,
		"req_origin", reqOrigin,
		"country_code", session.CountryCode,
		"setup_url", session.SetupServiceURL,
		"mcc_url", session.MCCGatewayURL,
		"mail_gw_url", session.MailGatewayURL,
		"status", resp.status,
		"service_code", responseServiceCode(resp.body),
		"err_code", errCode,
		"err_text", errText,
		"reason", reason,
		"message", msgText,
		"username_error_code", usernameCode,
		"success", success,
		"mme_host", strings.TrimSpace(resp.header.Get("X-Apple-MMe-Host")),
		"diag_detail", diagDetail,
	)
}

func shouldRetrySetupWebWithLocalPart(resp responseData) bool {
	if resp.status == http.StatusBadRequest || resp.status == http.StatusNotFound {
		return true
	}
	trimmed := bytes.TrimSpace(resp.body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var doc struct {
		Success           *bool `json:"success"`
		UsernameErrorCode *int  `json:"usernameErrorCode"`
	}
	if json.Unmarshal(trimmed, &doc) != nil {
		return false
	}
	if doc.UsernameErrorCode != nil && *doc.UsernameErrorCode == -21135 {
		return true
	}
	return false
}

func (op *operation) requestSetupWebAvailability(ctx context.Context, normalizedEmail string) (responseData, error) {
	resp, _, err := op.requestSetupWebForm(
		ctx,
		"check iCloud email availability",
		"/setup/web/check_availability/"+url.PathEscape(normalizedEmail),
		url.Values{"appleId": {normalizedEmail}},
		false,
		nil,
	)
	if err != nil || !shouldRetrySetupWebWithLocalPart(resp) {
		return resp, err
	}
	localPart, _, ok := strings.Cut(normalizedEmail, "@")
	if !ok || strings.TrimSpace(localPart) == "" {
		return resp, nil
	}
	retryResp, _, retryErr := op.requestSetupWebForm(
		ctx,
		"check iCloud email availability",
		"/setup/web/check_availability/"+url.PathEscape(localPart),
		url.Values{"appleId": {localPart}},
		false,
		nil,
	)
	return retryResp, retryErr
}

func (op *operation) requestSetupWebActivate(ctx context.Context, normalizedEmail string, postWriteRedirected *bool) (responseData, error) {
	resp, _, err := op.requestSetupWebForm(
		ctx,
		"activate iCloud email",
		"/setup/web/activate_email/"+url.PathEscape(normalizedEmail),
		url.Values{"meEmail": {normalizedEmail}},
		true,
		postWriteRedirected,
	)
	if err != nil || (postWriteRedirected != nil && *postWriteRedirected) || !shouldRetrySetupWebWithLocalPart(resp) {
		return resp, err
	}
	localPart, _, ok := strings.Cut(normalizedEmail, "@")
	if !ok || strings.TrimSpace(localPart) == "" {
		return resp, nil
	}
	retryResp, _, retryErr := op.requestSetupWebForm(
		ctx,
		"activate iCloud email",
		"/setup/web/activate_email/"+url.PathEscape(localPart),
		url.Values{"meEmail": {localPart}},
		true,
		postWriteRedirected,
	)
	return retryResp, retryErr
}

func (op *operation) currentSetupWebOrigins() []string {
	op.resolveSetupRegion()
	origins := make([]string, 0, 2)
	if cleanOrigin, _, ok := normalizeSetupServiceURL(op.session.SetupServiceURL); ok && cleanOrigin != "" {
		origins = append(origins, cleanOrigin)
	}
	if globalOrigin := setupOriginFromURL(op.endpoints.Setup); globalOrigin != "" {
		dup := false
		for _, existing := range origins {
			if strings.EqualFold(existing, globalOrigin) {
				dup = true
				break
			}
		}
		if !dup {
			origins = append(origins, globalOrigin)
		}
	}
	return origins
}

func (op *operation) setupWebFormURL(origin, path string) string {
	target := strings.TrimRight(origin, "/") + path
	q := op.setupQuery()
	if len(q) == 0 {
		return target
	}
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (op *operation) requestSetupWebForm(
	ctx context.Context,
	opName, path string,
	form url.Values,
	isWrite bool,
	postWriteRedirected *bool,
) (responseData, string, error) {
	origins := op.currentSetupWebOrigins()
	if len(origins) == 0 {
		return responseData{}, "", operationError(opName, ErrService, 0, errors.New("missing iCloud setup origin"))
	}
	encoded := []byte(form.Encode())
	visited := make(map[string]bool, 4)
	var lastResp responseData
	var lastURL string
	for _, startOrigin := range origins {
		currentOrigin := startOrigin
		for hop := 0; hop < 3; hop++ {
			targetURL := op.setupWebFormURL(currentOrigin, path)
			if visited[targetURL] {
				break
			}
			visited[targetURL] = true
			headers := op.serviceHeadersForURL(targetURL)
			headers.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
			headers.Set("Accept", "application/json, text/javascript, */*; q=0.01")
			resp, err := op.requestRaw(ctx, opName, http.MethodPost, targetURL, encoded, headers)
			lastResp = resp
			lastURL = targetURL
			if err != nil {
				return resp, targetURL, err
			}
			redirectedAfterWrite := postWriteRedirected != nil && *postWriteRedirected
			if !redirectedAfterWrite && (resp.status == 330 || resp.status == http.StatusMisdirectedRequest) && resp.header != nil {
				if rawHost := strings.TrimSpace(resp.header.Get("X-Apple-MMe-Host")); rawHost != "" {
					cand := rawHost
					if !strings.Contains(cand, "://") {
						cand = "https://" + cand
					}
					if nextOrigin, _, ok := normalizeSetupServiceURL(cand); ok && !strings.EqualFold(nextOrigin, currentOrigin) {
						op.session.SetupServiceURL = nextOrigin
						currentOrigin = nextOrigin
						continue
					}
				}
			}
			if resp.status >= 200 && resp.status < 300 {
				if cleanOrigin := setupOriginFromURL(targetURL); cleanOrigin != "" {
					op.session.SetupServiceURL = cleanOrigin
				}
				return resp, targetURL, nil
			}
			logMailOnboardingUpstreamFailure(ctx, opName, targetURL, currentOrigin, *op.session, resp)
			if redirectedAfterWrite || (isWrite && !isDefinitePreWriteMailSetupStatus(resp.status)) {
				return resp, targetURL, nil
			}
			if !isDefinitePreWriteMailSetupStatus(resp.status) {
				return resp, targetURL, nil
			}
			break
		}
	}
	return lastResp, lastURL, nil
}

// GetEmailSuggestions retrieves Apple's suggested @icloud.com email addresses
// for an account that has not yet created its primary iCloud Mail address.
func (c *Client) GetEmailSuggestions(ctx context.Context, session Session) (Session, []EmailSuggestion, error) {
	if c == nil {
		return session, nil, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	result, base, err := c.ensureMailOnboardingSession(ctx, session)
	if err != nil {
		return result, nil, err
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, nil, err
	}
	defer op.persist(&result)

	var (
		response     responseData
		usedSetupWeb bool
	)
	if base != nil {
		var reqURL, usedOrigin string
		response, reqURL, usedOrigin, err = c.doMCCMailAcctRequest(
			ctx, op, &result, &base,
			"get iCloud email suggestions", http.MethodGet, "/mailacct/v1/web/emailSuggestions",
			url.Values{"entryPoint": {"TILE_CLICK"}}, nil, nil,
		)
		if err != nil {
			return result, nil, err
		}
		if response.status < 200 || response.status >= 300 {
			logMailOnboardingUpstreamFailure(ctx, "get iCloud email suggestions", reqURL, usedOrigin, result, response)
		}
		if err == nil && isDefinitePreWriteMailSetupStatus(response.status) {
			setupResp, setupURL, setupErr := op.requestSetupWebForm(ctx, "get iCloud email suggestions", "/setup/web/activate_email/_", url.Values{"meEmail": {"_"}}, false, nil)
			if setupErr == nil && (setupResp.status < 200 || setupResp.status >= 300) {
				logMailOnboardingUpstreamFailure(ctx, "get iCloud email suggestions (setup/web)", setupURL, "", result, setupResp)
			}
			if setupErr == nil && ((setupResp.status >= 200 && setupResp.status < 300) || setupResp.status == http.StatusPreconditionFailed) {
				response = setupResp
				usedSetupWeb = true
			}
		}
	} else {
		response, _, err = op.requestSetupWebForm(ctx, "get iCloud email suggestions", "/setup/web/activate_email/_", url.Values{"meEmail": {"_"}}, false, nil)
		if err != nil {
			return result, nil, err
		}
		usedSetupWeb = true
	}
	if response.status == http.StatusUnauthorized || response.status == 450 {
		return result, nil, response.operationError("get iCloud email suggestions", ErrInvalidSession, nil)
	}
	if response.status == http.StatusPreconditionFailed {
		return result, nil, responseError("get iCloud email suggestions", ErrTermsRequired, response)
	}
	if response.status < 200 || response.status >= 300 {
		return result, nil, responseError("get iCloud email suggestions", ErrService, response)
	}

	trimmedBody := bytes.TrimSpace(response.body)
	var envelope struct {
		Success           *bool             `json:"success"`
		UsernameErrorCode *int              `json:"usernameErrorCode"`
		Suggestions       []json.RawMessage `json:"suggestions"`
		SuggestionsWithID []json.RawMessage `json:"suggestionsWithId"`
		Emails            []json.RawMessage `json:"emails"`
		Results           []json.RawMessage `json:"results"`
	}
	if len(trimmedBody) > 0 && trimmedBody[0] == '[' {
		if err := json.Unmarshal(trimmedBody, &envelope.Suggestions); err != nil {
			return result, nil, response.operationError("decode iCloud email suggestions", ErrInvalidResponse, err)
		}
	} else if err := json.Unmarshal(trimmedBody, &envelope); err != nil {
		return result, nil, response.operationError("decode iCloud email suggestions", ErrInvalidResponse, err)
	}
	totalCap := len(envelope.Suggestions) + len(envelope.SuggestionsWithID) + len(envelope.Emails) + len(envelope.Results)
	if usedSetupWeb && totalCap == 0 && envelope.Success != nil && !*envelope.Success {
		if envelope.UsernameErrorCode == nil || *envelope.UsernameErrorCode != -1 || envelope.Suggestions == nil {
			return result, nil, responseError("get iCloud email suggestions", ErrService, response)
		}
	}
	out := make([]EmailSuggestion, 0, totalCap)
	seen := make(map[string]int, totalCap)
	appendEntries := func(items []json.RawMessage) error {
		for _, rawItem := range items {
			var entry EmailSuggestion
			if err := entry.unmarshalSuggestionEntry(rawItem); err != nil {
				return err
			}
			rawAddr := strings.TrimSpace(entry.Email)
			if rawAddr == "" {
				continue
			}
			if !strings.Contains(rawAddr, "@") && !strings.ContainsAny(rawAddr, " \t\r\n/") {
				rawAddr += "@icloud.com"
				entry.Email = rawAddr
			}
			key := strings.ToLower(rawAddr)
			if idx, exists := seen[key]; exists {
				if out[idx].PatternID == "" && entry.PatternID != "" {
					out[idx].PatternID = entry.PatternID
				}
				continue
			}
			seen[key] = len(out)
			out = append(out, entry)
		}
		return nil
	}
	for _, group := range [][]json.RawMessage{envelope.Suggestions, envelope.SuggestionsWithID, envelope.Emails, envelope.Results} {
		if err := appendEntries(group); err != nil {
			return result, nil, response.operationError("decode iCloud email suggestions", ErrInvalidResponse, err)
		}
	}
	return result, out, nil
}

// CheckEmailAvailability checks whether the given @icloud.com address is free
// to be claimed by the authenticated account.
func (c *Client) CheckEmailAvailability(ctx context.Context, session Session, email string) (Session, EmailAvailabilityResult, error) {
	if c == nil {
		return session, EmailAvailabilityResult{}, fmt.Errorf("%w: nil client", ErrInvalidConfig)
	}
	normalizedEmail, err := normalizeHMEAddress(email)
	if err != nil {
		return session, EmailAvailabilityResult{}, operationError("check iCloud email availability", ErrInvalidConfig, 0, errors.New("invalid email address"))
	}
	result, base, err := c.ensureMailOnboardingSession(ctx, session)
	if err != nil {
		return result, EmailAvailabilityResult{}, err
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, EmailAvailabilityResult{}, err
	}
	defer op.persist(&result)

	var response responseData
	if base != nil {
		var reqURL, usedOrigin string
		response, reqURL, usedOrigin, err = c.doMCCMailAcctRequest(
			ctx, op, &result, &base,
			"check iCloud email availability", http.MethodPost, "/mailacct/v1/web/emailAvailability",
			nil, map[string]string{"email": normalizedEmail}, nil,
		)
		if err != nil {
			return result, EmailAvailabilityResult{}, err
		}
		if response.status < 200 || response.status >= 300 {
			logMailOnboardingUpstreamFailure(ctx, "check iCloud email availability", reqURL, usedOrigin, result, response)
		}
		if err == nil && isDefinitePreWriteMailSetupStatus(response.status) {
			setupResp, setupErr := op.requestSetupWebAvailability(ctx, normalizedEmail)
			if setupErr == nil && (setupResp.status < 200 || setupResp.status >= 300) {
				logMailOnboardingUpstreamFailure(ctx, "check iCloud email availability (setup/web)", result.SetupServiceURL+"/setup/web/check_availability", "", result, setupResp)
			}
			if setupErr == nil && ((setupResp.status >= 200 && setupResp.status < 300) || setupResp.status == http.StatusPreconditionFailed) {
				response = setupResp
			}
		}
	} else {
		response, err = op.requestSetupWebAvailability(ctx, normalizedEmail)
		if err != nil {
			return result, EmailAvailabilityResult{}, err
		}
	}
	if response.status == http.StatusUnauthorized || response.status == 450 {
		return result, EmailAvailabilityResult{}, response.operationError("check iCloud email availability", ErrInvalidSession, nil)
	}
	if response.status == http.StatusPreconditionFailed {
		return result, EmailAvailabilityResult{}, responseError("check iCloud email availability", ErrTermsRequired, response)
	}
	if response.status < 200 || response.status >= 300 {
		return result, EmailAvailabilityResult{}, responseError("check iCloud email availability", ErrService, response)
	}

	var rawDoc struct {
		Email             string `json:"email"`
		Available         *bool  `json:"available"`
		IsAvailable       *bool  `json:"isAvailable"`
		Success           *bool  `json:"success"`
		UsernameErrorCode *int   `json:"usernameErrorCode"`
	}
	if err := json.Unmarshal(response.body, &rawDoc); err != nil {
		return result, EmailAvailabilityResult{}, response.operationError("decode iCloud email availability", ErrInvalidResponse, err)
	}
	availability := EmailAvailabilityResult{Email: strings.TrimSpace(rawDoc.Email)}
	if availability.Email == "" {
		availability.Email = normalizedEmail
	}
	switch {
	case rawDoc.Available != nil:
		availability.Available = *rawDoc.Available
	case rawDoc.IsAvailable != nil:
		availability.Available = *rawDoc.IsAvailable
	case rawDoc.UsernameErrorCode != nil && *rawDoc.UsernameErrorCode == -21135:
		return result, EmailAvailabilityResult{}, operationError("check iCloud email availability", ErrInvalidConfig, response.status, errors.New("invalid email address"))
	case rawDoc.UsernameErrorCode != nil && *rawDoc.UsernameErrorCode != 0:
		availability.Available = false
	case rawDoc.Success != nil:
		availability.Available = *rawDoc.Success
	}
	return result, availability, nil
}

// ActivateICloudEmail creates and binds the requested @icloud.com address on
// Apple's mail onboarding service, then refreshes the session via Validate.
func (c *Client) ActivateICloudEmail(ctx context.Context, session Session, email, patternID string) (Session, string, error) {
	if c == nil {
		return session, "", errors.Join(ErrMailActivationFailedBeforeWrite, fmt.Errorf("%w: nil client", ErrInvalidConfig))
	}
	normalizedEmail, err := normalizeHMEAddress(email)
	if err != nil {
		return session, "", errors.Join(ErrMailActivationFailedBeforeWrite, operationError("activate iCloud email", ErrInvalidConfig, 0, errors.New("invalid email address")))
	}
	patternID = strings.TrimSpace(patternID)
	result, base, err := c.ensureMailOnboardingSession(ctx, session)
	if err != nil {
		return result, "", errors.Join(ErrMailActivationFailedBeforeWrite, err)
	}
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, "", errors.Join(ErrMailActivationFailedBeforeWrite, err)
	}
	var postWriteRedirected bool
	prevCheckRedirect := op.http.CheckRedirect
	op.http.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) > 0 && request.Method == http.MethodGet && via[len(via)-1].Method != http.MethodGet {
			postWriteRedirected = true
		}
		if prevCheckRedirect != nil {
			return prevCheckRedirect(request, via)
		}
		return nil
	}

	if err := ctx.Err(); err != nil {
		return result, "", errors.Join(ErrMailActivationFailedBeforeWrite, nonRetryableAppleError(err))
	}
	wrapWriteStatus := func(status int, baseErr error) error {
		if postWriteRedirected {
			return errors.Join(ErrMailActivationUnconfirmed, baseErr)
		}
		if status >= 400 && status < 500 && status != http.StatusRequestTimeout {
			return errors.Join(ErrMailActivationFailedBeforeWrite, baseErr)
		}
		return errors.Join(ErrMailActivationUnconfirmed, baseErr)
	}

	var response responseData
	if base != nil {
		payload := map[string]string{
			"email":      normalizedEmail,
			"entryPoint": "TILE_CLICK",
		}
		if patternID != "" {
			payload["patternId"] = patternID
		}
		var reqURL, usedOrigin string
		response, reqURL, usedOrigin, err = c.doMCCMailAcctRequest(
			ctx, op, &result, &base,
			"activate iCloud email", http.MethodPost, "/mailacct/v1/web/activateEmail",
			nil, payload, &postWriteRedirected,
		)
		if err == nil && (response.status < 200 || response.status >= 300) {
			logMailOnboardingUpstreamFailure(ctx, "activate iCloud email", reqURL, usedOrigin, result, response)
		}
		if err == nil && !postWriteRedirected && isDefinitePreWriteMailSetupStatus(response.status) {
			setupResp, setupErr := op.requestSetupWebActivate(ctx, normalizedEmail, &postWriteRedirected)
			if setupErr == nil && (setupResp.status < 200 || setupResp.status >= 300) {
				logMailOnboardingUpstreamFailure(ctx, "activate iCloud email (setup/web)", result.SetupServiceURL+"/setup/web/activate_email", "", result, setupResp)
			}
			if setupErr != nil || postWriteRedirected || (setupResp.status >= 200 && setupResp.status < 300) || setupResp.status == http.StatusPreconditionFailed {
				response, err = setupResp, setupErr
			}
		}
	} else {
		response, err = op.requestSetupWebActivate(ctx, normalizedEmail, &postWriteRedirected)
	}
	op.persist(&result)
	if err != nil {
		if errors.Is(err, ErrInvalidConfig) {
			if postWriteRedirected {
				return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(err))
			}
			return result, "", errors.Join(ErrMailActivationFailedBeforeWrite, nonRetryableAppleError(err))
		}
		var appleErr *Error
		if errors.As(err, &appleErr) && appleErr != nil {
			switch {
			case appleErr.StatusCode == http.StatusUnauthorized || appleErr.StatusCode == 450:
				sessionErr := *appleErr
				sessionErr.Kind = ErrInvalidSession
				sessionErr.Retryable = false
				return result, "", wrapWriteStatus(appleErr.StatusCode, &sessionErr)
			case appleErr.StatusCode == http.StatusPreconditionFailed:
				termsErr := *appleErr
				termsErr.Kind = ErrTermsRequired
				termsErr.Retryable = false
				return result, "", wrapWriteStatus(appleErr.StatusCode, &termsErr)
			case postWriteRedirected ||
				(appleErr.StatusCode >= http.StatusOK && appleErr.StatusCode < http.StatusMultipleChoices) ||
				appleErr.StatusCode == http.StatusRequestTimeout ||
				appleErr.StatusCode >= http.StatusInternalServerError ||
				(appleErr.StatusCode == 0 && !errors.Is(err, context.Canceled)):
				return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(err))
			default:
				return result, "", wrapWriteStatus(appleErr.StatusCode, nonRetryableAppleError(err))
			}
		}
		return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(err))
	}
	if response.status == http.StatusUnauthorized || response.status == 450 {
		return result, "", wrapWriteStatus(response.status, nonRetryableAppleError(response.operationError("activate iCloud email", ErrInvalidSession, nil)))
	}
	if response.status == http.StatusPreconditionFailed {
		return result, "", wrapWriteStatus(response.status, nonRetryableAppleError(responseError("activate iCloud email", ErrTermsRequired, response)))
	}
	if response.status == http.StatusRequestTimeout || response.status >= http.StatusInternalServerError {
		return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(responseError("activate iCloud email", ErrService, response)))
	}
	if response.status < 200 || response.status >= 300 {
		return result, "", wrapWriteStatus(response.status, nonRetryableAppleError(responseError("activate iCloud email", ErrService, response)))
	}

	if !postWriteRedirected {
		if trimmed := bytes.TrimSpace(response.body); len(trimmed) > 0 {
			var ack map[string]any
			if err := json.Unmarshal(trimmed, &ack); err != nil {
				return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(response.operationError("decode activated iCloud email", ErrInvalidResponse, err)))
			}
			if success, present := ack["success"].(bool); present && !success {
				return result, "", nonRetryableAppleError(responseError("activate iCloud email", ErrService, response))
			}
			for _, errKey := range []string{"error", "errorCode", "error_code", "reason"} {
				if val, exists := ack[errKey]; exists && val != nil {
					switch v := val.(type) {
					case string:
						if strings.TrimSpace(v) != "" {
							return result, "", nonRetryableAppleError(responseError("activate iCloud email", ErrService, response))
						}
					case bool:
						if v {
							return result, "", nonRetryableAppleError(responseError("activate iCloud email", ErrService, response))
						}
					default:
						return result, "", nonRetryableAppleError(responseError("activate iCloud email", ErrService, response))
					}
				}
			}
			if statusRaw, exists := ack["status"]; exists && statusRaw != nil {
				switch v := statusRaw.(type) {
				case float64:
					if int(v) != 0 && int(v) != http.StatusOK {
						return result, "", nonRetryableAppleError(responseError("activate iCloud email", ErrService, response))
					}
				case string:
					norm := strings.ToLower(strings.TrimSpace(v))
					if norm != "" && norm != "0" && norm != "200" && norm != "ok" && norm != "active" && norm != "success" {
						return result, "", nonRetryableAppleError(responseError("activate iCloud email", ErrService, response))
					}
				}
			}
			for _, addrKey := range []string{"email", "name", "address"} {
				if rawAddr, ok := ack[addrKey].(string); ok {
					if clean, cleanErr := normalizeHMEAddress(rawAddr); cleanErr == nil &&
						(strings.HasSuffix(clean, "@icloud.com") || strings.HasSuffix(clean, "@me.com") || strings.HasSuffix(clean, "@mac.com")) {
						if !strings.EqualFold(clean, normalizedEmail) {
							return result, "", nonRetryableAppleError(response.operationError("confirm activated iCloud email", ErrService, errors.New("Apple activate response returned a different iCloud mailbox than requested")))
						}
						break
					}
				}
			}
		}
	}

	prevPrimaryEmail := result.PrimaryEmail
	var (
		validated Session
		valErr    error
	)
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(600 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(ctx.Err()))
			case <-timer.C:
			}
		}
		probe := result
		probe.PrimaryEmail = ""
		probe.ICloudAppleIDAlias = ""
		probe.HasICloudMail = false
		validated, valErr = c.Validate(ctx, probe)
		if valErr == nil {
			if len(validated.Cookies) == 0 && len(result.Cookies) > 0 {
				validated.Cookies = result.Cookies
			}
			result = validated
		}
		if valErr != nil || validated.HasICloudMail {
			break
		}
	}
	if valErr != nil {
		if strings.TrimSpace(result.PrimaryEmail) == "" {
			result.PrimaryEmail = prevPrimaryEmail
		}
		return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(valErr))
	}
	matchedRequested := false
	confirmedAddr := ""
	for _, candidate := range []string{result.ICloudAppleIDAlias, result.PrimaryEmail} {
		cand := strings.ToLower(strings.TrimSpace(candidate))
		if strings.HasSuffix(cand, "@icloud.com") || strings.HasSuffix(cand, "@me.com") || strings.HasSuffix(cand, "@mac.com") {
			if confirmedAddr == "" {
				confirmedAddr = cand
			}
			if strings.EqualFold(cand, normalizedEmail) {
				matchedRequested = true
				confirmedAddr = cand
				break
			}
		}
	}
	restoreUnconfirmed := func(s Session) Session {
		if strings.TrimSpace(s.PrimaryEmail) == "" {
			s.PrimaryEmail = prevPrimaryEmail
		}
		s.HasICloudMail = false
		return s
	}
	if !matchedRequested {
		result = restoreUnconfirmed(result)
		if confirmedAddr != "" {
			return result, "", nonRetryableAppleError(response.operationError("confirm activated iCloud email", ErrService, errors.New("Apple readback returned an existing iCloud mailbox different from requested address")))
		}
		return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(response.operationError("confirm activated iCloud email", ErrService, errors.New("Apple readback did not confirm requested iCloud mailbox"))))
	}
	if !result.HasICloudMail {
		result = restoreUnconfirmed(result)
		return result, "", errors.Join(ErrMailActivationUnconfirmed, nonRetryableAppleError(response.operationError("confirm activated iCloud email", ErrService, errors.New("Apple readback did not report active iCloud Mail service for requested mailbox"))))
	}
	if strings.TrimSpace(result.PrimaryEmail) == "" {
		result.PrimaryEmail = prevPrimaryEmail
	}
	if strings.TrimSpace(result.ICloudAppleIDAlias) == "" {
		result.ICloudAppleIDAlias = confirmedAddr
	}
	return result, confirmedAddr, nil
}
