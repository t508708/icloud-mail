package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"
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
	if port := u.Port(); port != "" {
		if port != "443" {
			return "", false
		}
		host := strings.ToLower(u.Hostname())
		u.Host = host
		return host, true
	}
	if strings.Contains(u.Host, ":") {
		return "", false
	}
	return strings.ToLower(u.Host), true
}

func isAllowedRepairWidgetHost(host string) bool {
	switch host {
	case "appleid.apple.com", "appleid.apple.com.cn", "account.apple.com", "account.apple.com.cn":
		return true
	default:
		return false
	}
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
	for key := range q {
		if key != "widgetKey" && key != "rv" && key != "language" && key != "v" {
			return nil, false
		}
	}
	return u, true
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
				for key := range q {
					if key != "widgetKey" && key != "rv" && key != "language" && key != "v" {
						location = "query_extra"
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

func decodeRepairBoot(body []byte, widget string) (repairBoot, bool) {
	z := html.NewTokenizer(bytes.NewReader(body))
	var boot repairBoot
	found := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return boot, found && z.Err() == io.EOF
		case html.StartTagToken:
			token := z.Token()
			if token.Data != "script" {
				continue
			}
			id, mime := "", ""
			for _, attr := range token.Attr {
				if attr.Key == "id" {
					id = attr.Val
				}
				if attr.Key == "type" {
					mime = attr.Val
				}
			}
			if id != "boot_args" || mime != "application/json" {
				continue
			}
			if found || z.Next() != html.TextToken || json.Unmarshal(z.Text(), &boot) != nil {
				return repairBoot{}, false
			}
			if boot.Direct.SessionID == "" || boot.Direct.SCNT == "" || boot.Direct.Origin != "https://idmsa.apple.com" || boot.Direct.WidgetKey != widget {
				return repairBoot{}, false
			}
			found = true
		}
	}
}

type phoneRepairOptions struct {
	RepairType                       string   `json:"repairType"`
	PhoneNumberRepair                bool     `json:"phoneNumberRepair"`
	AllowSkipPhoneNumberVerification bool     `json:"allowSkipPhoneNumberVerification"`
	RequiredSteps                    []string `json:"requiredSteps"`
	CurrentSteps                     []string `json:"currentSteps"`
	RemainingSteps                   []string `json:"remainingSteps"`
	RequiresPassword                 bool     `json:"requiresPassword"`
	RequiresTerms                    *bool    `json:"requiresTerms"`
	PrivacyConsentRepair             bool     `json:"privacyConsentRepair"`
	PrivacyConsentRequired           bool     `json:"privacyConsentRequired"`
	CountrySpecificConsentRequired   bool     `json:"countrySpecificPrivacyConsentRequired"`
	CrossBorderConsentRequired       bool     `json:"appleCrossBorderPrivacyConsentRequired"`
	GCBDConsentRequired              bool     `json:"gcbdCrossBorderPrivacyConsentRequired"`
	ADIConsentRequired               bool     `json:"adiToAspPrivacyConsentRequired"`
	RequiredConsentCount             int      `json:"requiredConsentCount"`
}

func (options phoneRepairOptions) hasOtherActions() bool {
	return options.RequiresPassword || options.RequiresTerms != nil && *options.RequiresTerms || options.PrivacyConsentRepair || options.PrivacyConsentRequired || options.CountrySpecificConsentRequired || options.CrossBorderConsentRequired || options.GCBDConsentRequired || options.ADIConsentRequired || options.RequiredConsentCount != 0
}

func maySkipPhoneRepair(body []byte) bool {
	var options phoneRepairOptions
	if json.Unmarshal(body, &options) != nil || options.RepairType != "phone_number_requirement" || !options.PhoneNumberRepair || !options.AllowSkipPhoneNumberVerification || options.hasOtherActions() {
		return false
	}
	phoneRequired := false
	for _, step := range options.RequiredSteps {
		phoneRequired = phoneRequired || step == "phoneNumber"
	}
	for _, steps := range [][]string{options.RequiredSteps, options.CurrentSteps, options.RemainingSteps} {
		for _, step := range steps {
			if step != "phoneNumber" && step != "phoneNumberVerification" {
				return false
			}
		}
	}
	return phoneRequired
}

func repairIsComplete(r responseData) bool {
	var result struct {
		phoneRepairOptions
		Type       string `json:"type"`
		Attribute  string `json:"repairAttribute"`
		GraceEnded *bool  `json:"phoneNumberRequirementGracePeriodEnded"`
	}
	if json.Unmarshal(r.body, &result) != nil {
		return false
	}
	completeSignal := result.Attribute == "complete" ||
		strings.EqualFold(strings.TrimSpace(r.header.Get("X-Apple-AK-Action")), "complete")
	return completeSignal &&
		(result.GraceEnded == nil || !*result.GraceEnded) &&
		len(result.RequiredSteps) == 0 &&
		len(result.CurrentSteps) == 0 &&
		len(result.RemainingSteps) == 0 &&
		!result.hasOtherActions()
}

type privacyConsentPlan struct {
	RepairType    string
	RequiredSteps []string
	RepairItems   json.RawMessage
	PrivacyPrefs  map[string]any
}

type privacySignals struct {
	crossBorder           bool
	appleCrossBorder      bool
	gcbdCrossBorder       bool
	countrySpecific       bool
	adiConsent            bool
	privacyRequired       bool
	mentionsGCBD          bool
	mentionsPrivacyNotice bool
	mentionsADI           bool
}

func isPrivacyStepName(step string) bool {
	s := strings.ToLower(strings.TrimSpace(step))
	return s == "crossborderprivacyconsent" ||
		s == "privacyconsent" ||
		s == "gcbdcrossborderprivacyconsent" ||
		s == "applecrossborderprivacyconsent" ||
		s == "countryspecificprivacyconsent" ||
		s == "aditoaspprivacyconsent" ||
		strings.Contains(s, "privacy")
}

func scanNestedPrivacySignals(v any, depth int, sig *privacySignals) {
	if depth > 8 || v == nil {
		return
	}
	switch typed := v.(type) {
	case map[string]any:
		for k, child := range typed {
			kl := strings.ToLower(strings.TrimSpace(k))
			if strings.Contains(kl, "gcbd") {
				if b, ok := child.(bool); !ok || b {
					sig.mentionsGCBD = true
				}
			}
			if kl == "privacynoticeaccepted" {
				sig.mentionsPrivacyNotice = true
			}
			if b, ok := child.(bool); ok && b {
				switch kl {
				case "crossborderprivacyconsentrequired":
					sig.crossBorder = true
				case "applecrossborderprivacyconsentrequired":
					sig.appleCrossBorder = true
				case "gcbdcrossborderprivacyconsentrequired":
					sig.gcbdCrossBorder = true
					sig.mentionsGCBD = true
				case "countryspecificprivacyconsentrequired":
					sig.countrySpecific = true
				case "aditoaspprivacyconsentrequired":
					sig.adiConsent = true
				case "privacyconsentrequired", "privacyconsentrepair":
					sig.privacyRequired = true
				}
			}
			scanNestedPrivacySignals(child, depth+1, sig)
		}
	case []any:
		for _, child := range typed {
			scanNestedPrivacySignals(child, depth+1, sig)
		}
	case string:
		sl := strings.ToLower(strings.TrimSpace(typed))
		if strings.Contains(sl, "gcbd") {
			sig.mentionsGCBD = true
		}
		if sl == "privacynoticeaccepted" {
			sig.mentionsPrivacyNotice = true
		}
		if sl == "aditoaspprivacyconsent" {
			sig.mentionsADI = true
		}
	}
}

func parsePrivacyConsentRepair(body []byte) (privacyConsentPlan, bool) {
	var rawMap map[string]any
	if json.Unmarshal(body, &rawMap) != nil || rawMap == nil {
		return privacyConsentPlan{}, false
	}
	var opts struct {
		phoneRepairOptions
		CrossBorderGeneric bool            `json:"crossBorderPrivacyConsentRequired"`
		RepairItems        json.RawMessage `json:"repairItems"`
	}
	if json.Unmarshal(body, &opts) != nil {
		return privacyConsentPlan{}, false
	}
	if opts.RequiresPassword || (opts.RequiresTerms != nil && *opts.RequiresTerms) {
		return privacyConsentPlan{}, false
	}
	hasPrivacyStep := false
	for _, step := range opts.RequiredSteps {
		if isPrivacyStepName(step) {
			hasPrivacyStep = true
			continue
		}
		if step != "phoneNumber" && step != "phoneNumberVerification" {
			return privacyConsentPlan{}, false
		}
	}
	var sig privacySignals
	scanNestedPrivacySignals(rawMap, 0, &sig)
	rtLower := strings.ToLower(strings.TrimSpace(opts.RepairType))
	isPrivacyType := rtLower == "crossborderprivacyconsent" ||
		rtLower == "privacyconsent" ||
		rtLower == "gcbdcrossborderprivacyconsent" ||
		rtLower == "applecrossborderprivacyconsent" ||
		rtLower == "countryspecificprivacyconsent" ||
		rtLower == "aditoaspprivacyconsent"
	needsConsent := isPrivacyType ||
		hasPrivacyStep ||
		opts.CrossBorderGeneric ||
		opts.CrossBorderConsentRequired ||
		opts.GCBDConsentRequired ||
		opts.CountrySpecificConsentRequired ||
		opts.ADIConsentRequired ||
		opts.PrivacyConsentRequired ||
		opts.PrivacyConsentRepair ||
		sig.crossBorder ||
		sig.appleCrossBorder ||
		sig.gcbdCrossBorder ||
		sig.countrySpecific ||
		sig.adiConsent ||
		sig.privacyRequired
	if !needsConsent {
		return privacyConsentPlan{}, false
	}
	prefs := map[string]any{
		"appleCrossBorderPrivacyNoticeAccepted": true,
	}
	if opts.GCBDConsentRequired || sig.gcbdCrossBorder || sig.mentionsGCBD {
		prefs["gcbdCrossBorderPrivacyNoticeAccepted"] = true
	}
	if opts.PrivacyConsentRequired || sig.privacyRequired || sig.mentionsPrivacyNotice || rtLower == "privacyconsent" {
		prefs["privacyNoticeAccepted"] = true
	}
	if opts.CountrySpecificConsentRequired || sig.countrySpecific || rtLower == "countryspecificprivacyconsent" {
		prefs["countrySpecificPrivacyNoticeAccepted"] = true
	}
	if opts.ADIConsentRequired || sig.adiConsent || sig.mentionsADI || rtLower == "aditoaspprivacyconsent" {
		prefs["adiToAspPrivacyNoticeAccepted"] = true
	}
	reqSteps := append([]string(nil), opts.RequiredSteps...)
	if reqSteps == nil {
		reqSteps = []string{}
	}
	return privacyConsentPlan{
		RepairType:    opts.RepairType,
		RequiredSteps: reqSteps,
		RepairItems:   opts.RepairItems,
		PrivacyPrefs:  prefs,
	}, true
}

func privacyRepairSettled(body []byte) bool {
	var rawMap map[string]any
	if json.Unmarshal(body, &rawMap) != nil || rawMap == nil {
		return false
	}
	if maySkipPhoneRepair(body) {
		return false
	}
	var result struct {
		phoneRepairOptions
		CrossBorderGeneric bool   `json:"crossBorderPrivacyConsentRequired"`
		Attribute          string `json:"repairAttribute"`
		GraceEnded         *bool  `json:"phoneNumberRequirementGracePeriodEnded"`
	}
	if json.Unmarshal(body, &result) != nil {
		return false
	}
	if result.PhoneNumberRepair || result.CrossBorderGeneric || result.hasOtherActions() {
		return false
	}
	if result.GraceEnded != nil && *result.GraceEnded {
		return false
	}
	if len(result.RequiredSteps) != 0 || len(result.CurrentSteps) != 0 || len(result.RemainingSteps) != 0 {
		return false
	}
	var sig privacySignals
	scanNestedPrivacySignals(rawMap, 0, &sig)
	return !sig.crossBorder && !sig.appleCrossBorder && !sig.gcbdCrossBorder && !sig.countrySpecific && !sig.adiConsent && !sig.privacyRequired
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
	boot, ok := decodeRepairBoot(r.body, widget)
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
		var repairItems any = []any{}
		if trimmed := bytes.TrimSpace(plan.RepairItems); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			repairItems = plan.RepairItems
		}
		consentPayload := map[string]any{
			"requiredSteps":  plan.RequiredSteps,
			"completedSteps": []string{},
			"repairContext": map[string]any{
				"repairType":  plan.RepairType,
				"repairItems": repairItems,
			},
			"account": map[string]any{
				"preferences": map[string]any{
					"privacyPreferences": plan.PrivacyPrefs,
				},
			},
		}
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
