package applerepair

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// ScanMode controls how nested JSON repair options are scanned for privacy signals.
type ScanMode uint8

const (
	// ScanModeWeb matches boolean consent flags and Web widget text clues (e.g. gcbd, privacyNoticeAccepted).
	ScanModeWeb ScanMode = iota
	// ScanModeGSA strictly matches boolean consent flags and structured repair step enum fields.
	ScanModeGSA
)

// StripDefaultHTTPSPort rejects non-443 or malformed colon ports and strips :443 from u.Host.
func StripDefaultHTTPSPort(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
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

// IsAllowedWidgetHost reports whether host is an official Apple repair widget host.
func IsAllowedWidgetHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "appleid.apple.com", "appleid.apple.com.cn", "account.apple.com", "account.apple.com.cn":
		return true
	default:
		return false
	}
}

// ExtractBootArgsJSON extracts the JSON payload inside a repair HTML page's
// <script ... boot_args ...> tag.
// When strictIDAndMIME is true, it requires id="boot_args", type="application/json",
// exactly one match, and clean EOF.
func ExtractBootArgsJSON(body []byte, strictIDAndMIME bool) ([]byte, bool) {
	z := html.NewTokenizer(bytes.NewReader(body))
	var out []byte
	found := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			if strictIDAndMIME {
				return out, found && z.Err() == io.EOF
			}
			return nil, false
		case html.StartTagToken:
			token := z.Token()
			if token.Data != "script" {
				continue
			}
			if strictIDAndMIME {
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
				if found || z.Next() != html.TextToken {
					return nil, false
				}
				raw := bytes.TrimSpace(z.Text())
				out = append([]byte(nil), raw...)
				found = true
			} else {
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
					raw := bytes.TrimSpace(z.Text())
					return append([]byte(nil), raw...), true
				}
			}
		}
	}
}

// OptionsDoc represents the shared fields of Apple's /repair/options JSON response
// across both Web repair widget and native GSA AuthKit flows.
type OptionsDoc struct {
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

// HasOtherActions reports whether the repair options document still demands
// password, terms, or privacy consent actions.
func (o OptionsDoc) HasOtherActions() bool {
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

// PrivacySignals aggregates detected privacy-consent indicators from a repair document.
type PrivacySignals struct {
	CrossBorder           bool
	AppleCrossBorder      bool
	GCBDCrossBorder       bool
	CountrySpecific       bool
	ADIConsent            bool
	PrivacyRequired       bool
	MentionsGCBD          bool
	MentionsPrivacyNotice bool
	MentionsADI           bool
}

// AnyRequired reports whether any required privacy consent flag was detected.
func (s PrivacySignals) AnyRequired() bool {
	return s.CrossBorder || s.AppleCrossBorder || s.GCBDCrossBorder ||
		s.CountrySpecific || s.ADIConsent || s.PrivacyRequired
}

// IsPrivacyStepName reports whether step names an Apple privacy consent repair step.
func IsPrivacyStepName(step string, allowSubstring bool) bool {
	s := strings.ToLower(strings.TrimSpace(step))
	switch s {
	case "crossborderprivacyconsent",
		"privacyconsent",
		"gcbdcrossborderprivacyconsent",
		"applecrossborderprivacyconsent",
		"countryspecificprivacyconsent",
		"aditoaspprivacyconsent":
		return true
	}
	return allowSubstring && strings.Contains(s, "privacy")
}

func applyPrivacyEnumSignal(val string, sig *PrivacySignals) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "crossborderprivacyconsent":
		sig.CrossBorder = true
	case "applecrossborderprivacyconsent":
		sig.AppleCrossBorder = true
	case "gcbdcrossborderprivacyconsent":
		sig.GCBDCrossBorder = true
	case "countryspecificprivacyconsent":
		sig.CountrySpecific = true
	case "aditoaspprivacyconsent":
		sig.ADIConsent = true
	case "privacyconsent":
		sig.PrivacyRequired = true
	}
}

// ScanPrivacySignals recursively scans decoded JSON values (up to depth 8) for privacy signals.
func ScanPrivacySignals(v any, mode ScanMode) PrivacySignals {
	var sig PrivacySignals
	scanPrivacySignals(v, 0, mode, &sig)
	return sig
}

func scanPrivacySignals(v any, depth int, mode ScanMode, sig *PrivacySignals) {
	if depth > 8 || v == nil {
		return
	}
	switch typed := v.(type) {
	case map[string]any:
		for k, child := range typed {
			kl := strings.ToLower(strings.TrimSpace(k))
			if mode == ScanModeWeb {
				if strings.Contains(kl, "gcbd") {
					if b, ok := child.(bool); !ok || b {
						sig.MentionsGCBD = true
					}
				}
				if kl == "privacynoticeaccepted" {
					sig.MentionsPrivacyNotice = true
				}
			}
			if b, ok := child.(bool); ok && b {
				switch kl {
				case "crossborderprivacyconsentrequired":
					sig.CrossBorder = true
				case "applecrossborderprivacyconsentrequired":
					sig.AppleCrossBorder = true
				case "gcbdcrossborderprivacyconsentrequired":
					sig.GCBDCrossBorder = true
					if mode == ScanModeWeb {
						sig.MentionsGCBD = true
					}
				case "countryspecificprivacyconsentrequired":
					sig.CountrySpecific = true
				case "aditoaspprivacyconsentrequired":
					sig.ADIConsent = true
				case "privacyconsentrequired", "privacyconsentrepair":
					sig.PrivacyRequired = true
				}
			}
			if mode == ScanModeGSA {
				switch kl {
				case "repairtype", "type", "step":
					if s, ok := child.(string); ok {
						applyPrivacyEnumSignal(s, sig)
					}
				case "requiredsteps", "repairitems":
					if list, ok := child.([]any); ok {
						for _, elem := range list {
							if s, ok := elem.(string); ok {
								applyPrivacyEnumSignal(s, sig)
							}
						}
					}
				}
			}
			scanPrivacySignals(child, depth+1, mode, sig)
		}
	case []any:
		for _, child := range typed {
			scanPrivacySignals(child, depth+1, mode, sig)
		}
	case string:
		if mode == ScanModeWeb {
			sl := strings.ToLower(strings.TrimSpace(typed))
			if strings.Contains(sl, "gcbd") {
				sig.MentionsGCBD = true
			}
			if sl == "privacynoticeaccepted" {
				sig.MentionsPrivacyNotice = true
			}
			if sl == "aditoaspprivacyconsent" {
				sig.MentionsADI = true
			}
		}
	}
}

// PrivacyConsentPlan holds the normalized parameters required to submit a privacy consent POST.
type PrivacyConsentPlan struct {
	RepairType     string
	RequiredSteps  []string
	RepairItems    json.RawMessage
	PrivacyPrefs   map[string]any
	UseADIEndpoint bool
}

// PrivacyConsentOptions customizes ParsePrivacyConsentPlan for Web vs GSA callers.
type PrivacyConsentOptions struct {
	AKRepairType        string
	IsCN                bool
	AllowSubstringStep  bool
	ScanMode            ScanMode
	AllowHeaderFallback bool
	FilterPrivacySteps  bool
}

// ParsePrivacyConsentPlan parses a cleaned JSON repair options body (and optional
// X-Apple-AK-Repair-Type header) into a PrivacyConsentPlan.
func ParsePrivacyConsentPlan(cleanedBody []byte, cfg PrivacyConsentOptions) (PrivacyConsentPlan, string, bool) {
	trimmed := bytes.TrimSpace(cleanedBody)
	var rawMap map[string]any
	var opts OptionsDoc
	hasJSON := len(trimmed) > 0 && json.Unmarshal(trimmed, &rawMap) == nil && rawMap != nil && json.Unmarshal(trimmed, &opts) == nil

	if !hasJSON {
		if !cfg.AllowHeaderFallback {
			return PrivacyConsentPlan{}, "", false
		}
		akType := strings.TrimSpace(cfg.AKRepairType)
		if !IsPrivacyStepName(akType, cfg.AllowSubstringStep) {
			return PrivacyConsentPlan{}, akType, false
		}
		opts.RepairType = akType
		opts.RequiredSteps = []string{akType}
		rawItems, _ := json.Marshal([]string{akType})
		opts.RepairItems = rawItems
	} else if cfg.AllowHeaderFallback && opts.RepairType == "" && IsPrivacyStepName(cfg.AKRepairType, cfg.AllowSubstringStep) {
		opts.RepairType = strings.TrimSpace(cfg.AKRepairType)
	}

	detectedType := opts.RepairType
	if detectedType == "" {
		detectedType = strings.TrimSpace(cfg.AKRepairType)
	}

	if opts.RequiresPassword || (opts.RequiresTerms != nil && *opts.RequiresTerms) {
		return PrivacyConsentPlan{}, detectedType, false
	}

	hasPrivacyStep := false
	for _, step := range opts.RequiredSteps {
		if IsPrivacyStepName(step, cfg.AllowSubstringStep) {
			hasPrivacyStep = true
			continue
		}
		if step != "phoneNumber" && step != "phoneNumberVerification" {
			return PrivacyConsentPlan{}, detectedType, false
		}
	}

	var sig PrivacySignals
	if rawMap != nil {
		sig = ScanPrivacySignals(rawMap, cfg.ScanMode)
	}
	rtLower := strings.ToLower(strings.TrimSpace(opts.RepairType))
	isPrivacyType := IsPrivacyStepName(rtLower, false)

	needsConsent := isPrivacyType ||
		hasPrivacyStep ||
		opts.CrossBorderGeneric ||
		opts.CrossBorderConsentRequired ||
		opts.GCBDConsentRequired ||
		opts.CountrySpecificConsentRequired ||
		opts.ADIConsentRequired ||
		opts.PrivacyConsentRequired ||
		opts.PrivacyConsentRepair ||
		sig.AnyRequired()
	if !needsConsent {
		return PrivacyConsentPlan{}, detectedType, false
	}

	prefs := map[string]any{
		"appleCrossBorderPrivacyNoticeAccepted": true,
	}
	if cfg.IsCN || opts.GCBDConsentRequired || sig.GCBDCrossBorder || sig.MentionsGCBD || rtLower == "gcbdcrossborderprivacyconsent" {
		prefs["gcbdCrossBorderPrivacyNoticeAccepted"] = true
	}
	if opts.PrivacyConsentRequired || sig.PrivacyRequired || sig.MentionsPrivacyNotice || rtLower == "privacyconsent" {
		prefs["privacyNoticeAccepted"] = true
	}
	if opts.CountrySpecificConsentRequired || sig.CountrySpecific || rtLower == "countryspecificprivacyconsent" {
		prefs["countrySpecificPrivacyNoticeAccepted"] = true
	}
	useADI := opts.ADIConsentRequired || sig.ADIConsent || sig.MentionsADI || rtLower == "aditoaspprivacyconsent"
	if useADI {
		prefs["adiToAspPrivacyNoticeAccepted"] = true
	}

	var reqSteps []string
	repairType := opts.RepairType
	if cfg.FilterPrivacySteps {
		for _, step := range opts.RequiredSteps {
			if IsPrivacyStepName(step, cfg.AllowSubstringStep) {
				reqSteps = append(reqSteps, step)
			}
		}
		if len(reqSteps) == 0 {
			stepName := opts.RepairType
			if !IsPrivacyStepName(stepName, cfg.AllowSubstringStep) {
				if cfg.IsCN && (opts.GCBDConsentRequired || sig.GCBDCrossBorder) {
					stepName = "gcbdCrossBorderPrivacyConsent"
				} else {
					stepName = "crossBorderPrivacyConsent"
				}
			}
			reqSteps = []string{stepName}
		}
		if repairType == "" {
			repairType = reqSteps[0]
		}
	} else {
		reqSteps = append([]string(nil), opts.RequiredSteps...)
		if reqSteps == nil {
			reqSteps = []string{}
		}
	}

	return PrivacyConsentPlan{
		RepairType:     repairType,
		RequiredSteps:  reqSteps,
		RepairItems:    opts.RepairItems,
		PrivacyPrefs:   prefs,
		UseADIEndpoint: useADI,
	}, detectedType, true
}

// BuildConsentPayload constructs the JSON body for Apple's privacy consent POST endpoint.
func BuildConsentPayload(plan PrivacyConsentPlan, fallbackStepsAsItems bool) map[string]any {
	var repairItems any = []any{}
	if trimmed := bytes.TrimSpace(plan.RepairItems); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		repairItems = plan.RepairItems
	} else if fallbackStepsAsItems && len(plan.RequiredSteps) > 0 {
		repairItems = plan.RequiredSteps
	}
	return map[string]any{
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
}

// MaySkipPhoneRepair reports whether a cleaned repair options JSON payload allows
// skipping the phone number requirement with no other blocking repair actions.
func MaySkipPhoneRepair(cleanedBody []byte) bool {
	trimmed := bytes.TrimSpace(cleanedBody)
	var opts OptionsDoc
	if len(trimmed) == 0 || json.Unmarshal(trimmed, &opts) != nil {
		return false
	}
	if opts.RepairType != "phone_number_requirement" || !opts.PhoneNumberRepair || !opts.AllowSkipPhoneNumberVerification || opts.HasOtherActions() {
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

// IsComplete reports whether a repair response signals completion with no remaining steps.
func IsComplete(cleanedBody []byte, headers http.Header, allowHeaderOnly bool) bool {
	headerComplete := headers != nil && strings.EqualFold(strings.TrimSpace(headers.Get("X-Apple-AK-Action")), "complete")
	if allowHeaderOnly && headerComplete {
		return true
	}
	trimmed := bytes.TrimSpace(cleanedBody)
	if len(trimmed) == 0 {
		return false
	}
	var opts OptionsDoc
	if json.Unmarshal(trimmed, &opts) != nil {
		return false
	}
	completeSignal := strings.EqualFold(opts.Attribute, "complete") || headerComplete
	return completeSignal &&
		(opts.GraceEnded == nil || !*opts.GraceEnded) &&
		len(opts.RequiredSteps) == 0 &&
		len(opts.CurrentSteps) == 0 &&
		len(opts.RemainingSteps) == 0 &&
		!opts.HasOtherActions()
}

// SettledOptions configures PrivacySettled evaluation for Web vs GSA flows.
type SettledOptions struct {
	ScanMode                         ScanMode
	AllowAKActionComplete            bool
	AllowEmptyBodyWhenNoAKRepairType bool
}

// PrivacySettled reports whether post-consent repair options show no remaining privacy or phone actions.
func PrivacySettled(cleanedBody []byte, headers http.Header, cfg SettledOptions) bool {
	if MaySkipPhoneRepair(cleanedBody) {
		return false
	}
	if cfg.AllowAKActionComplete && headers != nil &&
		strings.EqualFold(strings.TrimSpace(headers.Get("X-Apple-AK-Action")), "complete") {
		return true
	}
	trimmed := bytes.TrimSpace(cleanedBody)
	if len(trimmed) == 0 {
		if !cfg.AllowEmptyBodyWhenNoAKRepairType {
			return false
		}
		return headers == nil || strings.TrimSpace(headers.Get("X-Apple-AK-Repair-Type")) == ""
	}
	var rawMap map[string]any
	var opts OptionsDoc
	if json.Unmarshal(trimmed, &rawMap) != nil || rawMap == nil || json.Unmarshal(trimmed, &opts) != nil {
		return false
	}
	if opts.PhoneNumberRepair || opts.HasOtherActions() {
		return false
	}
	if opts.GraceEnded != nil && *opts.GraceEnded {
		return false
	}
	if len(opts.RequiredSteps) != 0 || len(opts.CurrentSteps) != 0 || len(opts.RemainingSteps) != 0 {
		return false
	}
	sig := ScanPrivacySignals(rawMap, cfg.ScanMode)
	return !sig.AnyRequired()
}
