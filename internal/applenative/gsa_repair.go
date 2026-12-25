package applenative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"howett.net/plist"
)

const (
	gsaRepairPath               = "/appleid/account/manage/repair"
	gsaRepairPrivacyPath        = "/appleid/account/manage/repair/privacy"
	gsaRepairOptionsPath        = "/appleid/account/manage/repair/options"
	gsaRepairPrivacyConsentPath = "/appleid/account/manage/repair/privacy/consent"
	gsaRepairADIConsentPath     = "/appleid/account/manage/repair/privacy/consent/adiToAspPrivacyConsent"
	gsaAuthRepairPath           = "/auth/repair"
	gsaAuthRepairCompletePath   = "/auth/repair/complete"
)

func isGSARepairContinuation(au string) bool {
	switch strings.TrimSpace(au) {
	case "repair", "privacyRepair", "crossBorderPrivacyConsent", "adiToAspPrivacyConsent":
		return true
	default:
		return false
	}
}

func gsaRepairBootstrapPath(au string) string {
	if strings.TrimSpace(au) == "privacyRepair" {
		return gsaRepairPrivacyPath
	}
	return gsaRepairPath
}

type gsaRepairMode struct {
	allowStepUpDefer bool
	allowAuthProbe   bool
}

type gsaRepairSession struct {
	identityToken      string
	authSCNT           string
	authSessionID      string
	authAttributes     string
	scnt               string
	sessionID          string
	sessionToken       string
	repairSessionToken string
	oauthContext       string
	widgetKey          string
	akRepairType       string
	akAction           string
	manageOrigin       string
	isCN               bool
}

var errGSARepairStepUp2FA = errors.New("gsa_repair_step_up_2fa_required")

func isGSARepairStepUpRequired(err error) bool {
	if errors.Is(err, errGSARepairStepUp2FA) {
		return true
	}
	var diag *GSAAuthError
	if errors.As(err, &diag) && diag != nil {
		switch diag.Stage {
		case "gsa_repair_auth_probe", "gsa_repair_bootstrap", "gsa_repair_options":
			return diag.HTTPStatus == http.StatusUnavailableForLegalReasons || diag.HTTPStatus == http.StatusConflict
		}
	}
	return false
}

func newGSARepairSession(state *GSALogin, initialHeaders http.Header) *gsaRepairSession {
	sess := &gsaRepairSession{
		manageOrigin: gsaOrigin,
	}
	// Seed fallback fields from initialHeaders first (e.g. 412 Location / initial tokens),
	// then let live checkpoint values on state take precedence so retries never regress
	// rotated scnt / session-id / identity-token back to stale headers.
	sess.captureHeaders(initialHeaders, true)
	if state != nil {
		if state.authIdentityToken != "" {
			sess.identityToken = state.authIdentityToken
		} else if sess.identityToken == "" && state.ADSID != "" && state.idms != "" {
			sess.identityToken = basicFamilyToken(state.ADSID, state.idms)
		}
		if state.scnt != "" {
			sess.authSCNT = state.scnt
			sess.scnt = state.scnt
		}
		if state.authSessionID != "" {
			sess.authSessionID = state.authSessionID
			sess.sessionID = state.authSessionID
		}
		if state.repairAuthAttributes != "" {
			sess.authAttributes = state.repairAuthAttributes
		}
		if state.repairSessionToken != "" {
			sess.repairSessionToken = state.repairSessionToken
			sess.sessionToken = state.repairSessionToken
		}
		if state.repairOAuthContext != "" {
			sess.oauthContext = state.repairOAuthContext
		}
		if state.repairWidgetKey != "" {
			sess.widgetKey = state.repairWidgetKey
		}
	}
	return sess
}

func (s *gsaRepairSession) setManageOrigin(origin string) {
	if s == nil {
		return
	}
	s.manageOrigin = origin
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(origin)), ".com.cn") {
		s.isCN = true
	}
}

func (s *gsaRepairSession) captureHeaders(headers http.Header, updateAuthCheckpoint bool) {
	if s == nil || headers == nil {
		return
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-Identity-Token")); v != "" {
		s.identityToken = v
	} else if v := strings.TrimSpace(headers.Get("X-Apple-I-Identity-Token")); v != "" {
		s.identityToken = v
	}
	if v := strings.TrimSpace(headers.Get("scnt")); v != "" {
		s.scnt = v
		if updateAuthCheckpoint {
			s.authSCNT = v
		}
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-ID-Session-Id")); v != "" {
		s.sessionID = v
		if updateAuthCheckpoint {
			s.authSessionID = v
		}
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-Auth-Attributes")); v != "" && updateAuthCheckpoint {
		s.authAttributes = v
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-Repair-Session-Token")); v != "" {
		s.repairSessionToken = v
		if s.sessionToken == "" {
			s.sessionToken = v
		}
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-Session-Token")); v != "" {
		s.sessionToken = v
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-OAuth-Context")); v != "" {
		s.oauthContext = v
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-AK-Repair-Type")); v != "" {
		s.akRepairType = v
	}
	if v := strings.TrimSpace(headers.Get("X-Apple-AK-Action")); v != "" {
		s.akAction = v
	}
	if loc := strings.TrimSpace(headers.Get("Location")); loc != "" {
		if u, err := url.Parse(loc); err == nil {
			if strings.HasSuffix(strings.ToLower(u.Hostname()), ".com.cn") {
				s.isCN = true
			}
			if s.widgetKey == "" {
				if wk := strings.TrimSpace(u.Query().Get("widgetKey")); safeGSAServiceCode(wk) != "" {
					s.widgetKey = wk
				}
			}
		}
	}
}

func (s *gsaRepairSession) captureBootArgs(body []byte) {
	if s == nil || len(bytes.TrimSpace(body)) == 0 {
		return
	}
	rawJSON := extractGSARepairBootJSON(body)
	if len(rawJSON) == 0 {
		return
	}
	var boot struct {
		Direct struct {
			SessionID string `json:"sessionId"`
			SCNT      string `json:"scnt"`
			WidgetKey string `json:"widgetKey"`
		} `json:"direct"`
		SessionID string `json:"sessionId"`
		SCNT      string `json:"scnt"`
		WidgetKey string `json:"widgetKey"`
	}
	if json.Unmarshal(rawJSON, &boot) != nil {
		return
	}
	if v := strings.TrimSpace(boot.Direct.SessionID); v != "" {
		s.sessionID = v
	} else if v := strings.TrimSpace(boot.SessionID); v != "" {
		s.sessionID = v
	}
	if v := strings.TrimSpace(boot.Direct.SCNT); v != "" {
		s.scnt = v
	} else if v := strings.TrimSpace(boot.SCNT); v != "" {
		s.scnt = v
	}
	if v := strings.TrimSpace(boot.Direct.WidgetKey); safeGSAServiceCode(v) != "" {
		s.widgetKey = v
	} else if v := strings.TrimSpace(boot.WidgetKey); safeGSAServiceCode(v) != "" {
		s.widgetKey = v
	}
}

func extractGSARepairBootJSON(body []byte) []byte {
	if match := gsaBootArgs.FindSubmatch(body); len(match) == 2 {
		return bytes.TrimSpace(match[1])
	}
	z := html.NewTokenizer(bytes.NewReader(body))
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				return nil
			}
			return nil
		case html.StartTagToken:
			token := z.Token()
			if token.Data != "script" {
				continue
			}
			isBoot := false
			for _, attr := range token.Attr {
				if (attr.Key == "id" || attr.Key == "class") && strings.Contains(attr.Val, "boot_args") {
					isBoot = true
					break
				}
			}
			if !isBoot {
				continue
			}
			if z.Next() == html.TextToken {
				return bytes.TrimSpace(z.Text())
			}
		}
	}
}

func resolveGSARepairTarget(baseURL, location string) (fullURL, endpointLabel, manageOrigin string, isAuthStepUp, ok bool) {
	location = strings.TrimSpace(location)
	if location == "" || strings.HasPrefix(location, "//") {
		return "", "", "", false, false
	}
	rawRef, err := url.Parse(location)
	if err != nil || rawRef.User != nil || rawRef.RawPath != "" {
		return "", "", "", false, false
	}
	if baseURL == "" {
		baseURL = gsaOrigin + gsaRepairPath
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", "", "", false, false
	}
	u := base.ResolveReference(rawRef)
	u.Fragment, u.RawFragment = "", ""
	if u.Scheme != "https" || u.User != nil || u.RawPath != "" {
		return "", "", "", false, false
	}
	if port := u.Port(); (port != "" && port != "443") || (strings.Contains(u.Host, ":") && port != "443") {
		return "", "", "", false, false
	}
	pathWithQuery := u.Path
	if u.RawQuery != "" {
		pathWithQuery += "?" + u.RawQuery
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "gsa.apple.com":
		if u.Path == "/auth" || (strings.HasPrefix(u.Path, "/auth/") && !strings.HasPrefix(u.Path, "/auth/repair")) {
			return gsaOrigin + pathWithQuery, u.Path, "", true, true
		}
		if strings.HasPrefix(u.Path, "/appleid/") || u.Path == "/auth/repair" || strings.HasPrefix(u.Path, "/auth/repair/") {
			return gsaOrigin + pathWithQuery, u.Path, gsaOrigin, false, true
		}
		return "", "", "", false, false
	case "appleid.apple.com", "account.apple.com":
		if u.Path == "/widget/account/repair" || strings.HasPrefix(u.Path, "/account/manage/repair") {
			return "https://" + host + pathWithQuery, u.Path, "https://appleid.apple.com", false, true
		}
		return "", "", "", false, false
	case "appleid.apple.com.cn", "account.apple.com.cn":
		if u.Path == "/widget/account/repair" || strings.HasPrefix(u.Path, "/account/manage/repair") {
			return "https://" + host + pathWithQuery, u.Path, "https://appleid.apple.com.cn", false, true
		}
		return "", "", "", false, false
	default:
		return "", "", "", false, false
	}
}

// repairChinaPartition 判定 GSA 修复流程是否位于贵州 cn 分区。
// 顺序：已确认的管理主机(.com.cn) > 显式分区头/GSA 响应分区 > 国家码(仅分区完全未知时回退)。
func (c *GSAClient) repairChinaPartition(sess *gsaRepairSession, headerPartition, routeCountry string) bool {
	if sess != nil {
		if sess.isCN || strings.HasSuffix(strings.ToLower(strings.TrimSpace(sess.manageOrigin)), ".com.cn") {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(sess.manageOrigin), "https://appleid.apple.com") {
			return false
		}
	}
	partition := strings.TrimSpace(headerPartition)
	if partition == "" && c != nil {
		partition = c.partition
	}
	switch partition {
	case "1":
		return true
	case "0":
		return false
	}
	if c != nil && strings.EqualFold(c.country, "CN") {
		return true
	}
	return strings.EqualFold(routeCountry, "CN")
}

func (c *GSAClient) repairHeaders(ctx context.Context, sess *gsaRepairSession, targetURL, accept, contentType, skipAttr string, forAuthComplete bool) (map[string]string, error) {
	anisette, err := c.Headers(ctx)
	if err != nil {
		return nil, err
	}
	headers := make(map[string]string, len(anisette)+12)
	for key, value := range anisette {
		if strings.EqualFold(key, "X-Mme-Client-Info") {
			value = normalizeGSAAuthKitClientInfo(value)
		}
		headers[key] = value
	}
	persona := devicePersonaFromHeaders(headers)
	if persona.HardwareProfile.AKDUserAgent != "" {
		deleteHeaderCaseInsensitive(headers, "User-Agent")
		headers["User-Agent"] = persona.HardwareProfile.AKDUserAgent
	} else if lookupFamilyHeader(headers, "User-Agent") == "" {
		headers["User-Agent"] = gsaUserAgent(lookupFamilyHeader(headers, "X-Mme-Client-Info"), "")
	}
	deleteHeaderCaseInsensitive(headers, "Accept")
	if accept != "" {
		headers["Accept"] = accept
	}
	deleteHeaderCaseInsensitive(headers, "Content-Type")
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	isCN := c.repairChinaPartition(sess, lookupFamilyHeader(headers, "X-Apple-Requested-Partition"), persona.Route.Region)
	if sess != nil && isCN {
		sess.isCN = true
	}
	hasExplicitLang := lookupFamilyHeader(headers, "Accept-Language") != "" ||
		lookupFamilyHeader(headers, "X-MMe-Language") != "" ||
		lookupFamilyHeader(headers, "X-Apple-Locale") != "" ||
		lookupFamilyHeader(headers, "X-Apple-I-Locale") != ""
	if lookupFamilyHeader(headers, "Accept-Language") == "" {
		if !hasExplicitLang && isCN {
			headers["Accept-Language"] = "zh-CN"
		} else if persona.Route.Language != "" {
			headers["Accept-Language"] = persona.Route.Language
		}
	}
	hasExplicitTZ := lookupFamilyHeader(headers, "X-Apple-I-TimeZone") != "" ||
		lookupFamilyHeader(headers, "X-Mme-Timezone") != ""
	if lookupFamilyHeader(headers, "X-Apple-I-TimeZone") == "" {
		if !hasExplicitTZ && isCN {
			headers["X-Apple-I-TimeZone"] = "Asia/Shanghai"
		} else if persona.Route.Timezone != "" {
			headers["X-Apple-I-TimeZone"] = persona.Route.Timezone
		}
	}
	targetHost := "gsa.apple.com"
	if targetURL != "" {
		if parsed, parseErr := url.Parse(targetURL); parseErr == nil && parsed.Hostname() != "" {
			targetHost = parsed.Hostname()
		}
	}
	isGSAHost := forAuthComplete || strings.EqualFold(targetHost, "gsa.apple.com")

	headers["X-Apple-Privacy-Consent"] = "true"
	if !isGSAHost {
		refererOrigin := "https://appleid.apple.com"
		if sess != nil && (sess.manageOrigin == "https://appleid.apple.com" || sess.manageOrigin == "https://appleid.apple.com.cn") {
			refererOrigin = sess.manageOrigin
		} else if strings.HasSuffix(strings.ToLower(targetHost), ".com.cn") {
			refererOrigin = "https://appleid.apple.com.cn"
		}
		headers["Referer"] = refererOrigin + "/"
	} else {
		headers["Referer"] = gsaOrigin + gsaRepairPath
	}

	if sess == nil {
		return headers, nil
	}
	setOptional := func(name, value string) {
		deleteHeaderCaseInsensitive(headers, name)
		if value != "" {
			headers[name] = value
		}
	}
	if isGSAHost {
		setOptional("X-Apple-Identity-Token", sess.identityToken)
		setOptional("X-Apple-I-Identity-Token", sess.identityToken)
	} else {
		setOptional("X-Apple-Identity-Token", "")
		setOptional("X-Apple-I-Identity-Token", "")
	}

	if forAuthComplete {
		scnt := sess.authSCNT
		if scnt == "" {
			scnt = sess.scnt
		}
		sid := sess.authSessionID
		if sid == "" {
			sid = sess.sessionID
		}
		repairTok := sess.sessionToken
		if repairTok == "" {
			repairTok = sess.repairSessionToken
		}
		setOptional("scnt", scnt)
		setOptional("X-Apple-ID-Session-Id", sid)
		setOptional("X-Apple-Auth-Attributes", sess.authAttributes)
		setOptional("X-Apple-Repair-Session-Token", repairTok)
		setOptional("X-Apple-Widget-Key", sess.widgetKey)
		return headers, nil
	}

	setOptional("scnt", sess.scnt)
	setOptional("X-Apple-ID-Session-Id", sess.sessionID)
	setOptional("X-Apple-Session-Token", sess.sessionToken)
	setOptional("X-Apple-Repair-Session-Token", sess.repairSessionToken)
	setOptional("X-Apple-OAuth-Context", sess.oauthContext)
	setOptional("X-Apple-Widget-Key", sess.widgetKey)
	if sess.widgetKey != "" {
		setOptional("X-Apple-Offer-Security-Upgrade", "1")
	}
	setOptional("X-Apple-Skip-Repair-Attributes", skipAttr)
	return headers, nil
}

type gsaRepairOptionsDoc struct {
	RepairType                       string          `json:"repairType"`
	PhoneNumberRepair                bool            `json:"phoneNumberRepair"`
	AllowSkipPhoneNumberVerification bool            `json:"allowSkipPhoneNumberVerification"`
	RequiredSteps                    []string        `json:"requiredSteps"`
	CurrentSteps                     []string        `json:"currentSteps"`
	RemainingSteps                   []string        `json:"remainingSteps"`
	RequiresPassword                 bool            `json:"requiresPassword"`
	RequiresTerms                    *bool           `json:"requiresTerms"`
	PrivacyConsentRepair             bool            `json:"privacyConsentRepair"`
	PrivacyConsentRequired           bool            `json:"privacyConsentRequired"`
	CountrySpecificConsentRequired   bool            `json:"countrySpecificPrivacyConsentRequired"`
	CrossBorderConsentRequired       bool            `json:"appleCrossBorderPrivacyConsentRequired"`
	CrossBorderGeneric               bool            `json:"crossBorderPrivacyConsentRequired"`
	GCBDConsentRequired              bool            `json:"gcbdCrossBorderPrivacyConsentRequired"`
	ADIConsentRequired               bool            `json:"adiToAspPrivacyConsentRequired"`
	RequiredConsentCount             int             `json:"requiredConsentCount"`
	RepairItems                      json.RawMessage `json:"repairItems"`
	Type                             string          `json:"type"`
	Attribute                        string          `json:"repairAttribute"`
	GraceEnded                       *bool           `json:"phoneNumberRequirementGracePeriodEnded"`
}

func (o gsaRepairOptionsDoc) hasOtherActions() bool {
	return o.RequiresPassword ||
		(o.RequiresTerms != nil && *o.RequiresTerms) ||
		o.PrivacyConsentRepair ||
		o.PrivacyConsentRequired ||
		o.CountrySpecificConsentRequired ||
		o.CrossBorderConsentRequired ||
		o.CrossBorderGeneric ||
		o.GCBDConsentRequired ||
		o.ADIConsentRequired ||
		o.RequiredConsentCount != 0
}

type gsaPrivacySignals struct {
	crossBorder      bool
	appleCrossBorder bool
	gcbdCrossBorder  bool
	countrySpecific  bool
	adiConsent       bool
	privacyRequired  bool
}

func isGSAPrivacyStepName(step string) bool {
	switch strings.ToLower(strings.TrimSpace(step)) {
	case "crossborderprivacyconsent",
		"privacyconsent",
		"gcbdcrossborderprivacyconsent",
		"applecrossborderprivacyconsent",
		"countryspecificprivacyconsent",
		"aditoaspprivacyconsent":
		return true
	default:
		return false
	}
}

func applyGSAPrivacyEnumSignal(val string, sig *gsaPrivacySignals) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "crossborderprivacyconsent":
		sig.crossBorder = true
	case "applecrossborderprivacyconsent":
		sig.appleCrossBorder = true
	case "gcbdcrossborderprivacyconsent":
		sig.gcbdCrossBorder = true
	case "countryspecificprivacyconsent":
		sig.countrySpecific = true
	case "aditoaspprivacyconsent":
		sig.adiConsent = true
	case "privacyconsent":
		sig.privacyRequired = true
	}
}

func scanGSAPrivacySignals(v any, depth int, sig *gsaPrivacySignals) {
	if depth > 8 || v == nil {
		return
	}
	switch typed := v.(type) {
	case map[string]any:
		for k, child := range typed {
			kl := strings.ToLower(strings.TrimSpace(k))
			if b, ok := child.(bool); ok && b {
				switch kl {
				case "crossborderprivacyconsentrequired":
					sig.crossBorder = true
				case "applecrossborderprivacyconsentrequired":
					sig.appleCrossBorder = true
				case "gcbdcrossborderprivacyconsentrequired":
					sig.gcbdCrossBorder = true
				case "countryspecificprivacyconsentrequired":
					sig.countrySpecific = true
				case "aditoaspprivacyconsentrequired":
					sig.adiConsent = true
				case "privacyconsentrequired", "privacyconsentrepair":
					sig.privacyRequired = true
				}
			}
			switch kl {
			case "repairtype", "type", "step":
				if s, ok := child.(string); ok {
					applyGSAPrivacyEnumSignal(s, sig)
				}
			case "requiredsteps", "repairitems":
				if list, ok := child.([]any); ok {
					for _, elem := range list {
						if s, ok := elem.(string); ok {
							applyGSAPrivacyEnumSignal(s, sig)
						}
					}
				}
			}
			scanGSAPrivacySignals(child, depth+1, sig)
		}
	case []any:
		for _, child := range typed {
			scanGSAPrivacySignals(child, depth+1, sig)
		}
	}
}

type gsaPrivacyConsentPlan struct {
	RepairType     string
	RequiredSteps  []string
	RepairItems    json.RawMessage
	PrivacyPrefs   map[string]any
	UseADIEndpoint bool
}

func parseGSAPrivacyConsentPlan(body []byte, akRepairType string, isCN bool) (gsaPrivacyConsentPlan, string, bool) {
	trimmed := bytes.TrimSpace(authJSON(body))
	var rawMap map[string]any
	var opts gsaRepairOptionsDoc
	hasJSON := len(trimmed) > 0 && json.Unmarshal(trimmed, &rawMap) == nil && rawMap != nil && json.Unmarshal(trimmed, &opts) == nil

	if !hasJSON {
		akType := strings.TrimSpace(akRepairType)
		if !isGSAPrivacyStepName(akType) {
			return gsaPrivacyConsentPlan{}, safeGSAServiceCode(akType), false
		}
		opts.RepairType = akType
		opts.RequiredSteps = []string{akType}
		rawItems, _ := json.Marshal([]string{akType})
		opts.RepairItems = rawItems
	} else if opts.RepairType == "" && isGSAPrivacyStepName(akRepairType) {
		opts.RepairType = strings.TrimSpace(akRepairType)
	}

	detectedType := opts.RepairType
	if detectedType == "" {
		detectedType = strings.TrimSpace(akRepairType)
	}

	if opts.RequiresPassword || (opts.RequiresTerms != nil && *opts.RequiresTerms) {
		return gsaPrivacyConsentPlan{}, safeGSAServiceCode(detectedType), false
	}

	hasPrivacyStep := false
	for _, step := range opts.RequiredSteps {
		if isGSAPrivacyStepName(step) {
			hasPrivacyStep = true
			continue
		}
		if step != "phoneNumber" && step != "phoneNumberVerification" {
			return gsaPrivacyConsentPlan{}, safeGSAServiceCode(detectedType), false
		}
	}

	var sig gsaPrivacySignals
	if rawMap != nil {
		scanGSAPrivacySignals(rawMap, 0, &sig)
		// 响应里的 country/countryCode 是账号注册国，CHN 账号可托管在全球分区：
		// 不再据此强置 isCN，GCBD 仅在分区确认为 cn 或响应明确要求时才提交。
	}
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
		return gsaPrivacyConsentPlan{}, safeGSAServiceCode(detectedType), false
	}

	prefs := map[string]any{
		"appleCrossBorderPrivacyNoticeAccepted": true,
	}
	if isCN || opts.GCBDConsentRequired || sig.gcbdCrossBorder || rtLower == "gcbdcrossborderprivacyconsent" {
		prefs["gcbdCrossBorderPrivacyNoticeAccepted"] = true
	}
	if opts.PrivacyConsentRequired || sig.privacyRequired || rtLower == "privacyconsent" {
		prefs["privacyNoticeAccepted"] = true
	}
	if opts.CountrySpecificConsentRequired || sig.countrySpecific || rtLower == "countryspecificprivacyconsent" {
		prefs["countrySpecificPrivacyNoticeAccepted"] = true
	}
	useADI := opts.ADIConsentRequired || sig.adiConsent || rtLower == "aditoaspprivacyconsent"
	if useADI {
		prefs["adiToAspPrivacyNoticeAccepted"] = true
	}

	var privacySteps []string
	for _, step := range opts.RequiredSteps {
		if isGSAPrivacyStepName(step) {
			privacySteps = append(privacySteps, step)
		}
	}
	if len(privacySteps) == 0 {
		stepName := opts.RepairType
		if !isGSAPrivacyStepName(stepName) {
			if isCN && (opts.GCBDConsentRequired || sig.gcbdCrossBorder) {
				stepName = "gcbdCrossBorderPrivacyConsent"
			} else {
				stepName = "crossBorderPrivacyConsent"
			}
		}
		privacySteps = []string{stepName}
	}
	repairType := opts.RepairType
	if repairType == "" {
		repairType = privacySteps[0]
	}

	return gsaPrivacyConsentPlan{
		RepairType:     repairType,
		RequiredSteps:  privacySteps,
		RepairItems:    opts.RepairItems,
		PrivacyPrefs:   prefs,
		UseADIEndpoint: useADI,
	}, safeGSAServiceCode(detectedType), true
}

func maySkipGSAPhoneRepair(body []byte) bool {
	trimmed := bytes.TrimSpace(authJSON(body))
	var opts gsaRepairOptionsDoc
	if len(trimmed) == 0 || json.Unmarshal(trimmed, &opts) != nil {
		return false
	}
	if opts.RepairType != "phone_number_requirement" || !opts.PhoneNumberRepair || !opts.AllowSkipPhoneNumberVerification {
		return false
	}
	if opts.hasOtherActions() {
		return false
	}
	if opts.RequiresTerms != nil && *opts.RequiresTerms {
		return false
	}
	phoneRequired := false
	for _, step := range opts.RequiredSteps {
		if step == "phoneNumber" {
			phoneRequired = true
		}
	}
	for _, steps := range [][]string{opts.RequiredSteps, opts.CurrentSteps, opts.RemainingSteps} {
		for _, step := range steps {
			if step != "phoneNumber" && step != "phoneNumberVerification" {
				return false
			}
		}
	}
	return phoneRequired
}

func gsaRepairIsComplete(body []byte, headers http.Header) bool {
	if headers != nil && strings.EqualFold(strings.TrimSpace(headers.Get("X-Apple-AK-Action")), "complete") {
		return true
	}
	trimmed := bytes.TrimSpace(authJSON(body))
	if len(trimmed) == 0 {
		return false
	}
	var opts gsaRepairOptionsDoc
	if json.Unmarshal(trimmed, &opts) != nil {
		return false
	}
	if strings.EqualFold(opts.Attribute, "complete") && (opts.GraceEnded == nil || !*opts.GraceEnded) &&
		len(opts.RequiredSteps) == 0 && len(opts.CurrentSteps) == 0 && len(opts.RemainingSteps) == 0 && !opts.hasOtherActions() {
		return true
	}
	return false
}

func gsaPrivacyRepairSettled(body []byte, headers http.Header) bool {
	if maySkipGSAPhoneRepair(body) {
		return false
	}
	if headers != nil {
		akAction := strings.ToLower(strings.TrimSpace(headers.Get("X-Apple-AK-Action")))
		if akAction == "complete" {
			return true
		}
	}
	trimmed := bytes.TrimSpace(authJSON(body))
	if len(trimmed) == 0 {
		// Native AuthKit endpoints may return 200/204 with empty body once no options remain.
		return headers == nil || strings.TrimSpace(headers.Get("X-Apple-AK-Repair-Type")) == ""
	}
	var rawMap map[string]any
	var opts gsaRepairOptionsDoc
	if json.Unmarshal(trimmed, &rawMap) != nil || rawMap == nil || json.Unmarshal(trimmed, &opts) != nil {
		return false
	}
	if opts.PhoneNumberRepair || opts.hasOtherActions() {
		return false
	}
	if opts.GraceEnded != nil && *opts.GraceEnded {
		return false
	}
	if len(opts.RequiredSteps) != 0 || len(opts.CurrentSteps) != 0 || len(opts.RemainingSteps) != 0 {
		return false
	}
	var sig gsaPrivacySignals
	scanGSAPrivacySignals(rawMap, 0, &sig)
	return !sig.crossBorder && !sig.appleCrossBorder && !sig.gcbdCrossBorder && !sig.countrySpecific && !sig.adiConsent && !sig.privacyRequired
}

func gsaRepairHTTPFailure(stage, method, endpoint string, status int, headers http.Header, body []byte) error {
	if status == http.StatusUnauthorized {
		return newGSAProtocolError(stage, method, endpoint, status, headers, "", "repair_unauthorized", ErrNativeSessionExpired)
	}
	if status == http.StatusLocked || status == http.StatusTooManyRequests {
		return retryError(ErrRateLimited, headers)
	}
	if err := authResponseErrorWithContext(stage, method, endpoint, status, headers, body, false); err != nil {
		return err
	}
	return newGSAProtocolError(stage, method, endpoint, status, headers, "", "repair_http_error", ErrUpstreamService)
}

func repairEndpointsForOrigin(manageOrigin string) (optionsURL, optionsLabel, consentURL, consentLabel, adiConsentURL, adiConsentLabel string) {
	if manageOrigin == "https://appleid.apple.com" || manageOrigin == "https://appleid.apple.com.cn" {
		optionsLabel = "/account/manage/repair/options"
		optionsURL = manageOrigin + optionsLabel
		consentLabel = "/account/manage/repair/privacy/consent"
		consentURL = manageOrigin + consentLabel
		adiConsentLabel = "/account/manage/repair/privacy/consent/adiToAspPrivacyConsent"
		adiConsentURL = manageOrigin + adiConsentLabel
		return
	}
	optionsLabel = gsaRepairOptionsPath
	optionsURL = gsaOrigin + optionsLabel
	consentLabel = gsaRepairPrivacyConsentPath
	consentURL = gsaOrigin + consentLabel
	adiConsentLabel = gsaRepairADIConsentPath
	adiConsentURL = gsaOrigin + adiConsentLabel
	return
}

func (c *GSAClient) completeAccountRepair(ctx context.Context, state *GSALogin, initialHeaders http.Header, mode gsaRepairMode) error {
	if state == nil || (state.authIdentityToken == "" && (state.ADSID == "" || state.idms == "") && state.scnt == "") {
		return newGSAProtocolError("gsa_repair", "", gsaRepairPath, 0, initialHeaders, "", "missing_repair_identity", ErrUpstreamService)
	}
	sess := newGSARepairSession(state, initialHeaders)
	persistCheckpoint := func() {
		if state == nil {
			return
		}
		if sess.repairSessionToken != "" {
			if sess.sessionToken != "" {
				state.repairSessionToken = sess.sessionToken
			} else {
				state.repairSessionToken = sess.repairSessionToken
			}
		}
		if sess.oauthContext != "" {
			state.repairOAuthContext = sess.oauthContext
		}
		if sess.widgetKey != "" {
			state.repairWidgetKey = sess.widgetKey
		}
		if sess.authAttributes != "" {
			state.repairAuthAttributes = sess.authAttributes
		}
	}

	// Step 1: Bootstrap native AuthKit repair session (follow up to 2 allowlisted redirects).
	bootPath := gsaRepairBootstrapPath(state.Continuation)
	bootTarget := gsaOrigin + bootPath
	bootLabel := bootPath
	sess.manageOrigin = gsaOrigin
	initialLoc := ""
	if initialHeaders != nil {
		initialLoc = strings.TrimSpace(initialHeaders.Get("Location"))
	}
	if initialLoc != "" {
		fullURL, label, mOrigin, isAuthStepUp, ok := resolveGSARepairTarget(gsaOrigin+bootPath, initialLoc)
		if isAuthStepUp {
			if mode.allowStepUpDefer {
				return errGSARepairStepUp2FA
			}
			return newGSAProtocolError("gsa_repair_bootstrap", "", bootPath, http.StatusFound, initialHeaders, "", "disallowed_repair_redirect", ErrAccountRepairRequired)
		}
		if ok {
			bootTarget, bootLabel, sess.manageOrigin = fullURL, label, mOrigin
		}
	}

	if mode.allowAuthProbe && sess.repairSessionToken == "" && sess.sessionToken == "" && initialLoc == "" {
		probeReqHeaders, err := c.repairHeaders(ctx, sess, gsaOrigin+gsaAuthRepairPath, "application/json, text/html, application/xhtml+xml, */*", "", "", false)
		if err != nil {
			return err
		}
		probeStatus, probeHeaders, probeBody, probeErr := c.requestTarget(ctx, http.MethodGet, gsaOrigin+gsaAuthRepairPath, gsaAuthRepairPath, nil, probeReqHeaders)
		if probeErr != nil {
			clear(probeBody)
			return withGSAStage(probeErr, "gsa_repair_auth_probe", "")
		}
		if probeStatus == http.StatusLocked || probeStatus == http.StatusTooManyRequests {
			defer clear(probeBody)
			return gsaRepairHTTPFailure("gsa_repair_auth_probe", "", gsaAuthRepairPath, probeStatus, probeHeaders, probeBody)
		}
		if mode.allowStepUpDefer && (probeStatus == http.StatusConflict || probeStatus == http.StatusUnavailableForLegalReasons) {
			defer clear(probeBody)
			return gsaRepairHTTPFailure("gsa_repair_auth_probe", "", gsaAuthRepairPath, probeStatus, probeHeaders, probeBody)
		}
		if (probeStatus >= 300 && probeStatus < 400) || probeStatus == http.StatusPreconditionFailed {
			fullURL, label, mOrigin, isAuthStepUp, ok := resolveGSARepairTarget(gsaOrigin+gsaAuthRepairPath, probeHeaders.Get("Location"))
			clear(probeBody)
			if isAuthStepUp {
				if mode.allowStepUpDefer {
					return errGSARepairStepUp2FA
				}
			} else if ok {
				sess.captureHeaders(probeHeaders, true)
				state.captureAuthHeaders(probeHeaders)
				bootTarget, bootLabel, sess.manageOrigin = fullURL, label, mOrigin
			} else if probeStatus == http.StatusPreconditionFailed && strings.TrimSpace(probeHeaders.Get("Location")) == "" {
				sess.captureHeaders(probeHeaders, true)
				state.captureAuthHeaders(probeHeaders)
			}
		} else if probeStatus >= 200 && probeStatus < 300 {
			sess.captureHeaders(probeHeaders, true)
			state.captureAuthHeaders(probeHeaders)
			sess.captureBootArgs(probeBody)
			clear(probeBody)
		} else {
			clear(probeBody)
		}
	}

	var bootBody []byte
	var bootHeaders http.Header
	var bootStatus int
	didPost2FAAuthStepUp := false
	for hop := 0; hop < 4; hop++ {
		reqHeaders, err := c.repairHeaders(ctx, sess, bootTarget, "application/json, text/html, application/xhtml+xml, */*", "", "", false)
		if err != nil {
			return err
		}
		status, respHeaders, body, err := c.requestTarget(ctx, http.MethodGet, bootTarget, bootLabel, nil, reqHeaders)
		sess.captureHeaders(respHeaders, false)
		if err != nil {
			clear(body)
			return withGSAStage(err, "gsa_repair_bootstrap", "")
		}
		if status >= 300 && status < 400 {
			fullURL, nextLabel, mOrigin, isAuthStepUp, ok := resolveGSARepairTarget(bootTarget, respHeaders.Get("Location"))
			clear(body)
			if isAuthStepUp {
				if mode.allowStepUpDefer {
					return errGSARepairStepUp2FA
				}
				if !didPost2FAAuthStepUp && ok && fullURL != "" {
					didPost2FAAuthStepUp = true
					stepReqHeaders, err := c.repairHeaders(ctx, sess, fullURL, "text/html,application/xhtml+xml,application/json,*/*", "", "", false)
					if err != nil {
						return err
					}
					_, stepRespHeaders, stepBody, err := c.requestTarget(ctx, http.MethodGet, fullURL, nextLabel, nil, stepReqHeaders)
					if err != nil {
						clear(stepBody)
						return withGSAStage(err, "gsa_repair_bootstrap", "")
					}
					sess.captureHeaders(stepRespHeaders, true)
					state.captureAuthHeaders(stepRespHeaders)
					sess.captureBootArgs(stepBody)
					clear(stepBody)
					if stepURL, stepLabel, stepOrigin, stepIsAuthStepUp, stepOK := resolveGSARepairTarget(fullURL, stepRespHeaders.Get("Location")); stepOK && !stepIsAuthStepUp {
						bootTarget, bootLabel = stepURL, stepLabel
						sess.setManageOrigin(stepOrigin)
					} else {
						bootTarget, bootLabel = gsaOrigin+bootPath, bootPath
						sess.setManageOrigin(gsaOrigin)
					}
					continue
				}
				return newGSAProtocolError("gsa_repair_bootstrap", "", bootLabel, status, respHeaders, "", "disallowed_repair_redirect", ErrAccountRepairRequired)
			}
			if !ok {
				return newGSAProtocolError("gsa_repair_bootstrap", "", bootLabel, status, respHeaders, "", "disallowed_repair_redirect", ErrAccountRepairRequired)
			}
			bootTarget, bootLabel = fullURL, nextLabel
			sess.setManageOrigin(mOrigin)
			continue
		}
		bootStatus, bootHeaders, bootBody = status, respHeaders, body
		break
	}
	if bootStatus < 200 || bootStatus >= 300 {
		defer clear(bootBody)
		return gsaRepairHTTPFailure("gsa_repair_bootstrap", "", bootLabel, bootStatus, bootHeaders, bootBody)
	}
	sess.captureBootArgs(bootBody)

	optionsURL, optionsLabel, consentURL, consentLabel, adiConsentURL, adiConsentLabel := repairEndpointsForOrigin(sess.manageOrigin)

	// Step 2: Query repair/options (or reuse JSON options directly returned by bootstrap).
	fetchOptions := func(skipAttr string) (int, http.Header, []byte, error) {
		reqHeaders, err := c.repairHeaders(ctx, sess, optionsURL, "application/json, text/plain, */*", "", skipAttr, false)
		if err != nil {
			return 0, nil, nil, err
		}
		status, respHeaders, body, err := c.requestTarget(ctx, http.MethodGet, optionsURL, optionsLabel, nil, reqHeaders)
		sess.captureHeaders(respHeaders, false)
		if err != nil {
			clear(body)
			return status, respHeaders, nil, withGSAStage(err, "gsa_repair_options", "")
		}
		return status, respHeaders, body, nil
	}

	var optStatus int
	var optHeaders http.Header
	var optBody []byte
	for optHop := 0; optHop < 3; optHop++ {
		var err error
		optStatus, optHeaders, optBody, err = fetchOptions("[]")
		if err != nil {
			clear(bootBody)
			return err
		}
		if optStatus >= 300 && optStatus < 400 {
			fullURL, nextLabel, mOrigin, isAuthStepUp, ok := resolveGSARepairTarget(optionsURL, optHeaders.Get("Location"))
			clear(optBody)
			optBody = nil
			if isAuthStepUp && mode.allowStepUpDefer {
				clear(bootBody)
				return errGSARepairStepUp2FA
			}
			if !ok || isAuthStepUp {
				clear(bootBody)
				return newGSAProtocolError("gsa_repair_options", "", optionsLabel, optStatus, optHeaders, "", "disallowed_repair_redirect", ErrAccountRepairRequired)
			}
			sess.setManageOrigin(mOrigin)
			_, _, consentURL, consentLabel, adiConsentURL, adiConsentLabel = repairEndpointsForOrigin(sess.manageOrigin)
			optionsURL, optionsLabel = fullURL, nextLabel
			continue
		}
		break
	}
	// If /repair/options is unavailable (404) while bootstrap itself returned valid JSON options, fall back to bootBody.
	if optStatus == http.StatusNotFound && strings.Contains(strings.ToLower(gsaContentType(bootHeaders)), "json") && len(bytes.TrimSpace(bootBody)) > 0 {
		clear(optBody)
		optStatus, optHeaders, optBody = bootStatus, bootHeaders, bootBody
		bootBody = nil
	} else {
		clear(bootBody)
	}
	defer func() { clear(optBody) }()

	if optStatus < 200 || optStatus >= 300 {
		return gsaRepairHTTPFailure("gsa_repair_options", "", optionsLabel, optStatus, optHeaders, optBody)
	}

	isCN := c.repairChinaPartition(sess, "", "")

	// Step 3: Execute privacy / cross-border consent when requested.
	didPrivacyConsent := false
	akRepairType := optHeaders.Get("X-Apple-AK-Repair-Type")
	if akRepairType == "" {
		akRepairType = sess.akRepairType
	}
	if akRepairType == "" && isGSAPrivacyStepName(state.Continuation) {
		akRepairType = state.Continuation
	}

	plan, detectedType, ok := parseGSAPrivacyConsentPlan(optBody, akRepairType, isCN)
	if ok {
		if !c.AllowAutoPrivacyConsent {
			return newGSAProtocolError("gsa_repair_consent", "", consentLabel, optStatus, optHeaders, detectedType, "privacy_consent_confirmation_required", ErrAccountRepairRequired)
		}
		var repairItems any = []any{}
		if trimmed := bytes.TrimSpace(plan.RepairItems); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			repairItems = plan.RepairItems
		} else if len(plan.RequiredSteps) > 0 {
			repairItems = plan.RequiredSteps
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
		payloadBytes, err := json.Marshal(consentPayload)
		if err != nil {
			return newGSAProtocolError("gsa_repair_consent", "", consentLabel, 0, nil, "", "marshal_consent_error", ErrUpstreamService)
		}
		defer clear(payloadBytes)

		consentTarget, cLabel := consentURL, consentLabel
		if plan.UseADIEndpoint {
			consentTarget, cLabel = adiConsentURL, adiConsentLabel
		}
		reqHeaders, err := c.repairHeaders(ctx, sess, consentTarget, "application/json, text/plain, */*", "application/json", "[]", false)
		if err != nil {
			return err
		}
		cStatus, cHeaders, cBody, err := c.requestTarget(ctx, http.MethodPost, consentTarget, cLabel, payloadBytes, reqHeaders)
		clear(cBody)
		sess.captureHeaders(cHeaders, false)
		if err != nil {
			return withGSAStage(err, "gsa_repair_consent", "")
		}
		if plan.UseADIEndpoint && (cStatus == http.StatusNotFound || cStatus == http.StatusMethodNotAllowed) {
			consentTarget, cLabel = consentURL, consentLabel
			reqHeaders, err = c.repairHeaders(ctx, sess, consentTarget, "application/json, text/plain, */*", "application/json", "[]", false)
			if err != nil {
				return err
			}
			cStatus, cHeaders, cBody, err = c.requestTarget(ctx, http.MethodPost, consentTarget, cLabel, payloadBytes, reqHeaders)
			clear(cBody)
			sess.captureHeaders(cHeaders, false)
			if err != nil {
				return withGSAStage(err, "gsa_repair_consent", "")
			}
		}
		if cStatus != http.StatusOK && cStatus != http.StatusNoContent {
			return gsaRepairHTTPFailure("gsa_repair_consent", "", cLabel, cStatus, cHeaders, nil)
		}
		didPrivacyConsent = true
		consentCompleted := strings.EqualFold(strings.TrimSpace(cHeaders.Get("X-Apple-AK-Action")), "complete")

		// Re-query repair/options to verify privacy consent settled or detect chained skippable phone prompt.
		clear(optBody)
		var errFetch error
		optStatus, optHeaders, optBody, errFetch = fetchOptions("[]")
		if errFetch != nil {
			return errFetch
		}
		if optStatus < 200 || optStatus >= 300 {
			if consentCompleted && (optStatus == http.StatusNotFound || optStatus == http.StatusConflict) {
				optStatus = http.StatusNoContent
				optHeaders = cHeaders
				optBody = nil
			} else {
				return gsaRepairHTTPFailure("gsa_repair_options", "", optionsLabel, optStatus, optHeaders, optBody)
			}
		}
	}

	// Step 4: Handle skippable phone_number_requirement (standalone or chained right after privacy consent).
	didPhoneSkip := false
	if maySkipGSAPhoneRepair(optBody) {
		clear(optBody)
		var err error
		optStatus, optHeaders, optBody, err = fetchOptions(`["phoneNumber"]`)
		if err != nil {
			return err
		}
		if optStatus < 200 || optStatus >= 300 {
			return gsaRepairHTTPFailure("gsa_repair_phone_skip", "", optionsLabel, optStatus, optHeaders, optBody)
		}
		if !gsaRepairIsComplete(optBody, optHeaders) {
			return newGSAProtocolError("gsa_repair_phone_skip", "", optionsLabel, optStatus, optHeaders, "phone_number_requirement", "repair_incomplete_after_phone_skip", ErrAccountRepairRequired)
		}
		didPhoneSkip = true
	}

	if didPhoneSkip || (didPrivacyConsent && gsaPrivacyRepairSettled(optBody, optHeaders)) {
		if state != nil {
			state.repairConsentSettled = true
		}
		persistCheckpoint()
	}

	alreadySettledWithCheckpoint := ((state != nil && state.repairConsentSettled) || sess.repairSessionToken != "" || !mode.allowAuthProbe) &&
		(gsaRepairIsComplete(optBody, optHeaders) || gsaPrivacyRepairSettled(optBody, optHeaders))
	settled := didPhoneSkip || (didPrivacyConsent && gsaPrivacyRepairSettled(optBody, optHeaders)) || alreadySettledWithCheckpoint
	if !settled {
		code := detectedType
		if code == "" {
			var probe gsaRepairOptionsDoc
			if json.Unmarshal(bytes.TrimSpace(authJSON(optBody)), &probe) == nil {
				code = safeGSAServiceCode(probe.RepairType)
			}
		}
		if code == "" {
			code = safeGSAServiceCode(optHeaders.Get("X-Apple-AK-Repair-Type"))
		}
		if code == "" {
			code = "repair"
		}
		return newGSAProtocolError("gsa_repair", "", optionsLabel, optStatus, optHeaders, code, "manual_repair_required", ErrAccountRepairRequired)
	}

	// Step 5: When a repair session token was issued (e.g., 2FA 412 or widget checkpoint), finalize via /auth/repair/complete.
	needAuthComplete := !mode.allowAuthProbe || sess.repairSessionToken != ""
	if needAuthComplete {
		persistCheckpoint()
		completeHeaders, err := c.repairHeaders(ctx, sess, gsaOrigin+gsaAuthRepairCompletePath, "application/json, text/plain, */*", "", "", true)
		if err != nil {
			return err
		}
		compStatus, compRespHeaders, compBody, err := c.request(ctx, http.MethodPost, gsaAuthRepairCompletePath, nil, completeHeaders)
		defer clear(compBody)
		if err != nil {
			return withGSAStage(err, "gsa_repair_complete", "")
		}
		state.captureAuthHeaders(compRespHeaders)
		if v := strings.TrimSpace(compRespHeaders.Get("X-Apple-Auth-Attributes")); v != "" && state != nil {
			state.repairAuthAttributes = v
		}
		state.collectTokens(compRespHeaders)
		if compStatus != http.StatusNoContent && compStatus != http.StatusOK {
			return gsaRepairHTTPFailure("gsa_repair_complete", "", gsaAuthRepairCompletePath, compStatus, compRespHeaders, compBody)
		}
	}
	return nil
}

func gsaSecurityCodeRejected(body []byte) bool {
	trimmed := bytes.TrimSpace(authJSON(body))
	if len(trimmed) == 0 {
		return false
	}
	var parsed struct {
		ServiceErrors []struct {
			Code json.RawMessage `json:"code"`
		} `json:"serviceErrors"`
		Errors []struct {
			Code json.RawMessage `json:"code"`
		} `json:"errors"`
		SecurityCode struct {
			Valid                 *bool `json:"valid"`
			TooManyCodesSent      bool  `json:"tooManyCodesSent"`
			TooManyCodesValidated bool  `json:"tooManyCodesValidated"`
			SecurityCodeLocked    bool  `json:"securityCodeLocked"`
		} `json:"securityCode"`
	}
	if json.Unmarshal(trimmed, &parsed) != nil {
		var doc map[string]any
		if _, err := plist.Unmarshal(body, &doc); err == nil {
			if inner := familyObject(doc["Response"]); inner != nil {
				doc = inner
			}
			if _, err := gsaStatus(doc); err != nil {
				return true
			}
		}
		return false
	}
	if parsed.SecurityCode.Valid != nil && !*parsed.SecurityCode.Valid {
		return true
	}
	if parsed.SecurityCode.TooManyCodesSent || parsed.SecurityCode.TooManyCodesValidated || parsed.SecurityCode.SecurityCodeLocked {
		return true
	}
	return len(parsed.ServiceErrors) > 0 || len(parsed.Errors) > 0
}
