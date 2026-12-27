package apple

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"icloud-api/internal/applerepair"
)

// validWidgetKeys checks that widgetKey appears at least once and every value matches widget.
func validWidgetKeys(vals []string, widget string) bool {
	if len(vals) == 0 || widget == "" {
		return false
	}
	for _, val := range vals {
		if val != widget {
			return false
		}
	}
	return true
}

// stripDefaultHTTPSPort rejects non-443 or empty-colon ports and strips :443 from u.Host.
func stripDefaultHTTPSPort(u *url.URL) (string, bool) {
	return applerepair.StripDefaultHTTPSPort(u)
}

func isAllowedRepairWidgetHost(host string) bool {
	return applerepair.IsAllowedWidgetHost(host)
}

func canonicalRepairQuery(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for k, vals := range q {
		if k == "widgetKey" && len(vals) > 1 {
			allSame := true
			for _, v := range vals[1:] {
				if v != vals[0] {
					allSame = false
					break
				}
			}
			if allSame {
				out[k] = []string{vals[0]}
				continue
			}
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		out[k] = cp
	}
	return out
}

// Repair is a separate widget session. Its tokens must never replace IDMSA's
// accepted authentication checkpoint before /repair/complete succeeds.
func loginRepairLocation(response responseData, widget string) (*url.URL, bool) {
	if response.status != http.StatusPreconditionFailed || (widget != accountWidget && widget != defaultWidgetKey) {
		return nil, false
	}
	for _, name := range []string{"scnt", "X-Apple-ID-Session-Id", "X-Apple-Repair-Session-Token", "X-Apple-OAuth-Context"} {
		if strings.TrimSpace(response.header.Get(name)) == "" {
			return nil, false
		}
	}
	u, err := url.Parse(response.header.Get("Location"))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "/widget/account/repair" || u.RawPath != "" {
		return nil, false
	}
	host, portOK := stripDefaultHTTPSPort(u)
	if !portOK || !isAllowedRepairWidgetHost(host) {
		return nil, false
	}
	// Apple may include browser navigation state after '#'. It is not part
	// of the HTTP target; keep it out of both the request and session state.
	u.Fragment, u.RawFragment = "", ""
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || !validWidgetKeys(q["widgetKey"], widget) || len(q["rv"]) != 1 {
		return nil, false
	}
	rv := "3"
	if widget == accountWidget {
		rv = "11"
	}
	if q.Get("rv") != rv {
		return nil, false
	}
	for key, vals := range q {
		if !isSafeRepairQueryParam(key, vals) {
			return nil, false
		}
	}
	return u, true
}

func isSafeRepairQueryParam(key string, vals []string) bool {
	switch key {
	case "widgetKey", "rv", "language", "locale", "v",
		"appIdKey", "clientId", "client_id", "authVersion",
		"state", "frame_id", "flow.id", "trace-id",
		"isRememberMeEnabled", "domain":
	default:
		return false
	}
	for _, val := range vals {
		if len(val) > 512 {
			return false
		}
		for i := 0; i < len(val); i++ {
			if val[i] < 0x20 || val[i] == 0x7f {
				return false
			}
		}
	}
	return true
}

func repairCodeWasAccepted(response responseData) bool {
	var body struct {
		SecurityCode struct {
			Valid bool `json:"valid"`
		} `json:"securityCode"`
	}
	return json.Unmarshal(response.body, &body) == nil && body.SecurityCode.Valid
}

func repairCodeWasRejected(r responseData) bool {
	var body struct {
		SecurityCode *struct {
			Valid                 *bool `json:"valid"`
			TooManyCodesValidated bool  `json:"tooManyCodesValidated"`
			Locked                bool  `json:"locked"`
		} `json:"securityCode"`
	}
	if json.Unmarshal(r.body, &body) == nil && body.SecurityCode != nil {
		if (body.SecurityCode.Valid != nil && !*body.SecurityCode.Valid) ||
			body.SecurityCode.TooManyCodesValidated ||
			body.SecurityCode.Locked {
			return true
		}
	}
	if responseServiceCode(r.body) != "" {
		_, hasDefaultLoc := loginRepairLocation(r, defaultWidgetKey)
		_, hasAccountLoc := loginRepairLocation(r, accountWidget)
		if !hasDefaultLoc && !hasAccountLoc {
			return true
		}
	}
	return false
}

// The legacy public widget now migrates to account.apple.com(.cn). Permit that
// single bodyless navigation only; authentication and API redirects stay errors.
func checkRepairWidgetRedirect(next *http.Request, via []*http.Request) error {
	if len(via) != 1 || via[0].Method != http.MethodGet || next.Method != http.MethodGet {
		return http.ErrUseLastResponse
	}
	from, to := via[0].URL, next.URL
	validPair := (from.Host == "appleid.apple.com" && to.Host == "account.apple.com") ||
		(from.Host == "appleid.apple.com.cn" && to.Host == "account.apple.com.cn")
	if from.Scheme != "https" || from.User != nil || from.Path != "/widget/account/repair" || from.RawPath != "" ||
		to.Scheme != "https" || to.User != nil || to.Path != from.Path || to.RawPath != "" || !validPair {
		return http.ErrUseLastResponse
	}
	fromQuery, fromErr := url.ParseQuery(from.RawQuery)
	toQuery, toErr := url.ParseQuery(to.RawQuery)
	if fromErr != nil || toErr != nil || canonicalRepairQuery(fromQuery).Encode() != canonicalRepairQuery(toQuery).Encode() {
		return http.ErrUseLastResponse
	}
	to.Fragment, to.RawFragment = "", ""
	// Only public navigation headers cross hosts. The client's isolated jar
	// supplies cookies according to the destination's domain and path.
	next.Header = make(http.Header)
	for _, name := range []string{"Accept", "User-Agent", "Referer"} {
		if value := via[0].Header.Get(name); value != "" {
			next.Header.Set(name, value)
		}
	}
	return nil
}

// Only fixed categories and presence flags may reach the operation log. Never
// include a Location, header value, query key supplied by Apple, or body text.
func loginRepairDiagnostic(response responseData, widget string) string {
	flags := ""
	for _, name := range []string{"scnt", "X-Apple-ID-Session-Id", "X-Apple-Repair-Session-Token", "X-Apple-OAuth-Context"} {
		if strings.TrimSpace(response.header.Get(name)) == "" {
			flags += "0"
		} else {
			flags += "1"
		}
	}
	location := "accepted"
	u, err := url.Parse(response.header.Get("Location"))
	switch {
	case response.header.Get("Location") == "":
		location = "missing"
	case err != nil:
		location = "malformed"
	case u.Scheme == "" && u.Host == "":
		location = "relative_url"
	case u.Scheme != "https":
		location = "scheme"
	case u.User != nil:
		location = "userinfo"
	case u.RawPath != "":
		location = "rawpath"
	default:
		host, portOK := stripDefaultHTTPSPort(u)
		switch {
		case !portOK || !isAllowedRepairWidgetHost(host):
			location = "host"
		case u.Path != "/widget/account/repair":
			location = "path"
		default:
			q, parseErr := url.ParseQuery(u.RawQuery)
			rv := "3"
			if widget == accountWidget {
				rv = "11"
			}
			switch {
			case parseErr != nil:
				location = "query_malformed"
			case !validWidgetKeys(q["widgetKey"], widget):
				location = "widget"
			case len(q["rv"]) != 1 || q.Get("rv") != rv:
				location = "rv"
			default:
				for key, vals := range q {
					if !isSafeRepairQueryParam(key, vals) {
						location = "query_extra"
						break
					}
				}
			}
		}
	}
	return fmt.Sprintf("Apple login repair gate: headers=%s location=%s code_accepted=%t", flags, location, repairCodeWasAccepted(response))
}

type repairBoot struct {
	Direct struct {
		SessionID string `json:"sessionId"`
		SCNT      string `json:"scnt"`
		Origin    string `json:"origin"`
		WidgetKey string `json:"widgetKey"`
	} `json:"direct"`
}

func isAllowedRepairBootOrigin(origin, widgetHost string) bool {
	return origin == "https://idmsa.apple.com" ||
		(origin == "https://idmsa.apple.com.cn" && strings.HasSuffix(strings.ToLower(strings.TrimSpace(widgetHost)), ".cn"))
}

func decodeRepairBoot(body []byte, widget, widgetHost string) (repairBoot, bool) {
	raw, ok := applerepair.ExtractBootArgsJSON(body, true)
	if !ok {
		return repairBoot{}, false
	}
	var boot repairBoot
	if json.Unmarshal(raw, &boot) != nil {
		return repairBoot{}, false
	}
	if boot.Direct.SessionID == "" || boot.Direct.SCNT == "" || !isAllowedRepairBootOrigin(boot.Direct.Origin, widgetHost) || boot.Direct.WidgetKey != widget {
		return repairBoot{}, false
	}
	return boot, true
}

func maySkipPhoneRepair(body []byte) bool {
	return applerepair.MaySkipPhoneRepair(body)
}

func repairIsComplete(r responseData) bool {
	return applerepair.IsComplete(r.body, r.header, false)
}

func parsePrivacyConsentRepair(body []byte) (applerepair.PrivacyConsentPlan, bool) {
	plan, _, ok := applerepair.ParsePrivacyConsentPlan(body, applerepair.PrivacyConsentOptions{
		AllowSubstringStep: true,
		ScanMode:           applerepair.ScanModeWeb,
	})
	return plan, ok
}

func privacyRepairSettled(body []byte) bool {
	return applerepair.PrivacySettled(body, nil, applerepair.SettledOptions{
		ScanMode: applerepair.ScanModeWeb,
	})
}

func (c *Client) repairPhoneRequirement(ctx context.Context, auth AccountSession, challenge responseData, authHeaders http.Header) (AccountSession, responseData, error) {
	widget := authHeaders.Get("X-Apple-Widget-Key")
	u, ok := loginRepairLocation(challenge, widget)
	if !ok {
		return auth, responseData{}, challenge.operationError(loginRepairDiagnostic(challenge, widget), ErrTermsRequired, nil)
	}
	// Copy IDMSA's accepted headers, not the earlier request's headers.
	auth.SCNT = challenge.header.Get("scnt")
	auth.SessionID = challenge.header.Get("X-Apple-ID-Session-Id")
	authHeaders = authHeaders.Clone()
	authHeaders.Set("scnt", auth.SCNT)
	authHeaders.Set("X-Apple-ID-Session-Id", auth.SessionID)
	if value := challenge.header.Get("X-Apple-Auth-Attributes"); value != "" {
		auth.AuthAttributes = value
		authHeaders.Set("X-Apple-Auth-Attributes", value)
	}
	q := u.Query()
	if q.Get("v") == "" {
		q.Set("v", "0.3.4")
	}
	u.RawQuery = q.Encode()
	widgetSession := AccountSession{Region: auth.Region, Cookies: append([]PersistentCookie(nil), auth.Cookies...)}
	h := make(http.Header)
	h.Set("Accept", "text/html,application/xhtml+xml")
	h.Set("User-Agent", authHeaders.Get("User-Agent"))
	h.Set("Referer", "https://idmsa.apple.com/")
	r, err := c.accountCall(ctx, &widgetSession, http.MethodGet, u.String(), nil, h, false)
	if err != nil {
		return auth, r, err
	}
	boot, ok := decodeRepairBoot(r.body, widget, u.Hostname())
	if !ok {
		return auth, r, r.operationError("decode Apple repair widget", ErrInvalidResponse, nil)
	}
	if (r.header.Get("scnt") != "" && r.header.Get("scnt") != boot.Direct.SCNT) ||
		(r.header.Get("X-Apple-ID-Session-Id") != "" && r.header.Get("X-Apple-ID-Session-Id") != boot.Direct.SessionID) {
		return auth, r, r.operationError("Apple repair widget checkpoint mismatch", ErrInvalidResponse, nil)
	}
	widgetSession.SCNT, widgetSession.SessionID = boot.Direct.SCNT, boot.Direct.SessionID
	widgetSession.SessionToken = challenge.header.Get("X-Apple-Repair-Session-Token")
	manageBase := accountManage
	if strings.HasSuffix(strings.ToLower(u.Hostname()), ".cn") {
		manageBase = "https://appleid.apple.com.cn"
	}
	repairAPIHeaders := func(skip string) http.Header {
		h := make(http.Header)
		h.Set("Accept", "application/json, text/plain, */*")
		h.Set("Content-Type", "application/json")
		h.Set("User-Agent", authHeaders.Get("User-Agent"))
		h.Set("Origin", manageBase)
		h.Set("Referer", manageBase+"/")
		h.Set("X-Apple-Widget-Key", widget)
		h.Set("X-Apple-I-FD-Client-Info", authHeaders.Get("X-Apple-I-FD-Client-Info"))
		_, location := accountPersonaFromContext(ctx, auth.Region).locale()
		h.Set("X-Apple-I-TimeZone", location.String())
		h.Set("X-Apple-Privacy-Consent", "true")
		h.Set("X-Apple-ID-Session-Id", widgetSession.SessionID)
		h.Set("scnt", widgetSession.SCNT)
		h.Set("X-Apple-Session-Token", widgetSession.SessionToken)
		h.Set("X-Apple-OAuth-Context", challenge.header.Get("X-Apple-OAuth-Context"))
		h.Set("X-Apple-Skip-Repair-Attributes", skip)
		if widget == defaultWidgetKey {
			h.Set("X-Apple-Offer-Security-Upgrade", "1")
		}
		return h
	}
	options := func(skip string) (responseData, error) {
		return c.accountCall(ctx, &widgetSession, http.MethodGet, manageBase+"/account/manage/repair/options", nil, repairAPIHeaders(skip), false)
	}
	r, err = options("[]")
	if err != nil {
		return auth, r, err
	}

	didPrivacyConsent := false
	if plan, ok := parsePrivacyConsentRepair(r.body); ok {
		if widgetSession.SCNT == "" || widgetSession.SessionToken == "" {
			return auth, r, r.operationError("Apple repair privacy options checkpoint", ErrInvalidResponse, nil)
		}
		consentPayload := applerepair.BuildConsentPayload(plan, false)
		r, err = c.accountCall(ctx, &widgetSession, http.MethodPost, manageBase+"/account/manage/repair/privacy/consent", consentPayload, repairAPIHeaders("[]"), false)
		if err != nil {
			return auth, r, err
		}
		if r.status != http.StatusOK && r.status != http.StatusNoContent {
			return auth, r, r.operationError("submit Apple repair privacy consent", ErrInvalidResponse, nil)
		}
		didPrivacyConsent = true
		r, err = options("[]")
		if err != nil {
			return auth, r, err
		}
	}

	switch {
	case didPrivacyConsent && privacyRepairSettled(r.body):
		if widgetSession.SessionToken == "" {
			return auth, r, r.operationError("Apple repair privacy completion checkpoint", ErrInvalidResponse, nil)
		}
	case maySkipPhoneRepair(r.body):
		if !didPrivacyConsent && (r.header.Get("scnt") == "" || r.header.Get("X-Apple-Session-Token") == "") {
			return auth, r, r.operationError("Apple repair options checkpoint", ErrInvalidResponse, nil)
		}
		if widgetSession.SCNT == "" || widgetSession.SessionToken == "" {
			return auth, r, r.operationError("Apple repair options checkpoint", ErrInvalidResponse, nil)
		}
		r, err = options(`["phoneNumber"]`)
		if err != nil {
			return auth, r, err
		}
		if !repairIsComplete(r) {
			return auth, r, r.operationError("Apple repair remains incomplete", ErrTermsRequired, nil)
		}
		if (!didPrivacyConsent && r.header.Get("X-Apple-Session-Token") == "") || widgetSession.SessionToken == "" {
			return auth, r, r.operationError("Apple repair completion checkpoint", ErrInvalidResponse, nil)
		}
	default:
		return auth, r, r.operationError("Apple repair requires account action", ErrTermsRequired, nil)
	}

	// Complete against IDMSA with its original SCNT/session ID and the latest
	// widget token. Never persist widget OAuth or repair tokens as login state.
	auth.Cookies = widgetSession.Cookies
	authHeaders.Set("X-Apple-Repair-Session-Token", widgetSession.SessionToken)
	r, err = c.accountCall(ctx, &auth, http.MethodPost, accountAuth+"/repair/complete", nil, authHeaders, false)
	if err == nil {
		okStatus := r.status == http.StatusNoContent || (didPrivacyConsent && r.status == http.StatusOK)
		if !okStatus {
			err = r.operationError("complete Apple phone repair", ErrInvalidResponse, nil)
		}
	}
	return auth, r, err
}

func (op *operation) repairPhoneRequirement(ctx context.Context, challenge responseData) error {
	s := op.session
	auth := AccountSession{Region: s.Region, SCNT: s.SCNT, SessionID: s.SessionID, SessionToken: s.SessionToken, TrustToken: s.TrustToken, AuthAttributes: s.AuthAttributes, Cookies: op.jar.Export()}
	repaired, response, err := op.owner.repairPhoneRequirement(ctx, auth, challenge, op.authHeaders())
	if err != nil {
		return err
	}
	jar, err := NewPersistentJar(repaired.Cookies)
	if err != nil {
		return err
	}
	op.jar, op.http.Jar = jar, jar
	op.capture(response.header)
	return nil
}
