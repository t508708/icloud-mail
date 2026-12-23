package apple

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Region selects the iCloud service cluster. Apple ID authentication itself
// always uses the global IDMSA endpoint.
type Region string

const (
	RegionGlobal Region = "global"
	RegionChina  Region = "cn"
)

const (
	defaultWidgetKey = "d39ba9916b7251055b22c7f910e2ea796ee65e98b2ddecea8f5dde8d9d1a815d"
	defaultBuild     = "2646Build26"
	defaultMastering = "2646Build26"
)

// Endpoints contains the three Apple service roots used by this package.
// NewClient validates every endpoint before accepting it.
type Endpoints struct {
	Auth  string
	Home  string
	Setup string
}

// DefaultEndpoints returns the production Apple endpoints for region.
func DefaultEndpoints(region Region) (Endpoints, error) {
	switch region {
	case "", RegionGlobal:
		return Endpoints{
			Auth:  "https://idmsa.apple.com/appleauth/auth",
			Home:  "https://www.icloud.com",
			Setup: "https://setup.icloud.com/setup/ws/1",
		}, nil
	case RegionChina:
		return Endpoints{
			Auth:  "https://idmsa.apple.com/appleauth/auth",
			Home:  "https://www.icloud.com.cn",
			Setup: "https://setup.icloud.com.cn/setup/ws/1",
		}, nil
	default:
		return Endpoints{}, fmt.Errorf("%w: unknown region %q", ErrInvalidConfig, region)
	}
}

// Session is the complete resumable Apple web session. It intentionally has
// no password field and can be encrypted and persisted as JSON by callers.
type Session struct {
	WebMailCursor               *WebMailCursor     `json:"web_mail_cursor,omitempty"`
	WebMailState                *WebMailSyncState  `json:"web_mail_state,omitempty"`
	WebVerification             *WebVerification   `json:"web_verification,omitempty"`
	Account                     *AccountSession    `json:"account_session,omitempty"`
	Region                      Region             `json:"region"`
	AppleID                     string             `json:"apple_id,omitempty"`
	CountryCode                 string             `json:"country_code,omitempty"`
	SessionID                   string             `json:"session_id,omitempty"`
	SessionToken                string             `json:"session_token,omitempty"`
	TrustToken                  string             `json:"trust_token,omitempty"`
	SCNT                        string             `json:"scnt,omitempty"`
	AuthAttributes              string             `json:"auth_attributes,omitempty"`
	FrameID                     string             `json:"frame_id,omitempty"`
	ClientID                    string             `json:"client_id,omitempty"`
	DSID                        string             `json:"dsid,omitempty"`
	PrimaryEmail                string             `json:"primary_email,omitempty"`
	ICloudAppleIDAlias          string             `json:"icloud_apple_id_alias,omitempty"`
	PremiumMailSettingsURL      string             `json:"premium_mail_settings_url,omitempty"`
	MailURL                     string             `json:"mail_url,omitempty"`
	MailGatewayURL              string             `json:"mail_gateway_url,omitempty"`
	MCCGatewayURL               string             `json:"mcc_gateway_url,omitempty"`
	SetupServiceURL             string             `json:"setup_service_url,omitempty"`
	HSAVersion                  int                `json:"hsa_version,omitempty"`
	HSAChallengeRequired        bool               `json:"hsa_challenge_required,omitempty"`
	HSATrustedBrowser           bool               `json:"hsa_trusted_browser,omitempty"`
	HideMyEmailActive           bool               `json:"hide_my_email_active,omitempty"`
	HideMyEmailFeatureAvailable bool               `json:"hide_my_email_feature_available,omitempty"`
	TermsUpdateNeeded           bool               `json:"terms_update_needed,omitempty"`
	RepairNeeded                bool               `json:"repair_needed,omitempty"`
	ShowGCBDPrivacyNotice       bool               `json:"show_gcbd_privacy_notice,omitempty"`
	ShowApplePrivacyNotice      bool               `json:"show_apple_privacy_notice,omitempty"`
	HasICloudMail               bool               `json:"has_icloud_mail,omitempty"`
	MailExplicitlyDisabled      bool               `json:"mail_explicitly_disabled,omitempty"`
	Cookies                     []PersistentCookie `json:"cookies,omitempty"`
	TermsValidatedAt            time.Time          `json:"terms_validated_at,omitempty"`
	ValidatedAt                 time.Time          `json:"validated_at,omitempty"`
	AuthenticatedAt             time.Time          `json:"authenticated_at,omitempty"`
}

// Alias is one Hide My Email address returned by Apple's premium mail service.
type Alias struct {
	Origin          string `json:"origin"`
	OriginAppName   string `json:"originAppName,omitempty"`
	AppIconURL      string `json:"appIconUrl,omitempty"`
	AppBundleID     string `json:"appBundleId,omitempty"`
	AnonymousID     string `json:"anonymousId"`
	Domain          string `json:"domain"`
	ForwardToEmail  string `json:"forwardToEmail"`
	HME             string `json:"hme"`
	IsActive        bool   `json:"isActive"`
	Label           string `json:"label"`
	Note            string `json:"note"`
	CreateTimestamp int64  `json:"createTimestamp"`
	RecipientMailID string `json:"recipientMailId"`
}

// CreatedAt converts Apple's millisecond timestamp to UTC.
func (a Alias) CreatedAt() time.Time {
	return time.UnixMilli(a.CreateTimestamp).UTC()
}

// ListResult is the authoritative full Hide My Email list. It includes both
// active and deactivated aliases; IsActive differentiates them.
type ListResult struct {
	Aliases           []Alias  `json:"hmeEmails"`
	SelectedForwardTo string   `json:"selectedForwardTo"`
	ForwardToEmails   []string `json:"forwardToEmails"`
}

type accountResponse struct {
	Success                *bool                 `json:"success,omitempty"`
	DSInfo                 dsInfo                `json:"dsInfo"`
	Webservices            map[string]webservice `json:"webservices"`
	HSAChallengeRequired   bool                  `json:"hsaChallengeRequired"`
	HSATrustedBrowser      bool                  `json:"hsaTrustedBrowser"`
	TermsUpdateNeeded      bool                  `json:"termsUpdateNeeded"`
	IsRepairNeeded         bool                  `json:"isRepairNeeded"`
	ShowGCBDPrivacyNotice  bool                  `json:"showGcbdPrivacyNotice"`
	ShowApplePrivacyNotice bool                  `json:"showApplePrivacyNotice"`
	setupOrigin            string
}

func (response responseData) accountActionError(op string) *Error {
	var flags struct {
		TermsUpdateNeeded bool `json:"termsUpdateNeeded"`
		IsRepairNeeded    bool `json:"isRepairNeeded"`
	}
	if json.Unmarshal(response.body, &flags) != nil {
		return nil
	}
	reason := ""
	if flags.TermsUpdateNeeded {
		reason = "terms_update"
	} else if flags.IsRepairNeeded {
		reason = "account_repair"
	}
	if reason == "" {
		return nil
	}
	err := response.operationError(op, ErrTermsRequired, nil)
	err.AccountAction = &AccountActionDiagnostics{Reason: reason}
	return err
}

type dsInfo struct {
	DSID                        stringish `json:"dsid"`
	AppleID                     string    `json:"appleId"`
	PrimaryEmail                string    `json:"primaryEmail"`
	ICloudAppleIDAlias          string    `json:"iCloudAppleIdAlias"`
	CountryCode                 string    `json:"countryCode"`
	HSAVersion                  int       `json:"hsaVersion"`
	HideMyEmailActive           bool      `json:"isHideMyEmailSubscriptionActive"`
	HideMyEmailFeatureAvailable bool      `json:"isHideMyEmailFeatureAvailable"`
}

type webservice struct {
	URL    string `json:"url"`
	Status string `json:"status"`
}

func normalizeICloudServiceURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !validICloudServiceURL(u) {
		return "", false
	}
	clean := url.URL{
		Scheme: "https",
		Host:   strings.ToLower(u.Hostname()),
		Path:   strings.TrimRight(u.Path, "/"),
	}
	return clean.String(), true
}

func isICloudMailAddress(address string) bool {
	address = strings.ToLower(strings.TrimSpace(address))
	at := strings.LastIndexByte(address, "@"[0])
	if at <= 0 {
		return false
	}
	switch address[at+1:] {
	case "icloud.com", "me.com", "mac.com":
		return true
	default:
		return false
	}
}

func derivePartitionMCCGatewayURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !validICloudServiceURL(u) {
		return "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	suffix := ""
	switch {
	case strings.HasSuffix(host, ".icloud.com.cn"):
		suffix = ".icloud.com.cn"
	case strings.HasSuffix(host, ".icloud.com"):
		suffix = ".icloud.com"
	default:
		return "", false
	}
	label := strings.TrimSuffix(host, suffix)
	if strings.Contains(label, ".") || len(label) < 4 || label[0] != 'p' {
		return "", false
	}
	dash := strings.IndexByte(label, '-')
	if dash <= 1 {
		return "", false
	}
	for i := 1; i < dash; i++ {
		if label[i] < '0' || label[i] > '9' {
			return "", false
		}
	}
	return "https://" + label[:dash] + "-mccgateway" + suffix, true
}

func (s *Session) applyAccount(response accountResponse) {
	s.DSID = string(response.DSInfo.DSID)
	if primary := strings.TrimSpace(response.DSInfo.PrimaryEmail); primary != "" {
		s.PrimaryEmail = primary
	} else if appleID := strings.TrimSpace(response.DSInfo.AppleID); appleID != "" {
		s.PrimaryEmail = appleID
	}
	s.ICloudAppleIDAlias = strings.TrimSpace(response.DSInfo.ICloudAppleIDAlias)
	if response.DSInfo.CountryCode != "" {
		s.CountryCode = response.DSInfo.CountryCode
	}
	s.HSAVersion = response.DSInfo.HSAVersion
	s.HSAChallengeRequired = response.HSAChallengeRequired
	s.HSATrustedBrowser = response.HSATrustedBrowser
	s.HideMyEmailActive = response.DSInfo.HideMyEmailActive
	s.HideMyEmailFeatureAvailable = response.DSInfo.HideMyEmailFeatureAvailable
	s.TermsUpdateNeeded = response.TermsUpdateNeeded
	s.RepairNeeded = response.IsRepairNeeded
	s.ShowGCBDPrivacyNotice = response.ShowGCBDPrivacyNotice
	s.ShowApplePrivacyNotice = response.ShowApplePrivacyNotice
	if premium, ok := response.Webservices["premiummailsettings"]; ok {
		s.PremiumMailSettingsURL = strings.TrimRight(premium.URL, "/")
	}
	mailWS, hasMailWS := response.Webservices["mail"]
	if hasMailWS {
		s.MailURL = strings.TrimRight(mailWS.URL, "/")
	}
	if acctWS, ok := response.Webservices["account"]; ok {
		if cleanSetup, _, ok := normalizeSetupServiceURL(acctWS.URL); ok {
			s.SetupServiceURL = cleanSetup
		}
	}
	if s.SetupServiceURL == "" && response.setupOrigin != "" {
		s.SetupServiceURL = response.setupOrigin
	}
	if gateway, ok := response.Webservices["mccgateway"]; ok && strings.TrimSpace(gateway.URL) != "" {
		s.MailGatewayURL = strings.TrimRight(gateway.URL, "/")
		if cleanMCC, ok := normalizeICloudServiceURL(gateway.URL); ok {
			s.MCCGatewayURL = cleanMCC
		}
	} else {
		s.MailGatewayURL = ""
		candidates := []string{
			s.SetupServiceURL,
			response.setupOrigin,
			response.Webservices["account"].URL,
			response.Webservices["docws"].URL,
			response.Webservices["ckdatabasews"].URL,
			response.Webservices["contacts"].URL,
		}
		if len(response.Webservices) > 0 {
			keys := make([]string, 0, len(response.Webservices))
			for k := range response.Webservices {
				if k == "mail" || k == "premiummailsettings" {
					continue
				}
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				candidates = append(candidates, response.Webservices[k].URL)
			}
		}
		candidates = append(candidates, s.MailURL, s.PremiumMailSettingsURL)
		s.MCCGatewayURL = ""
		for _, cand := range candidates {
			if derived, ok := derivePartitionMCCGatewayURL(cand); ok {
				s.MCCGatewayURL = derived
				break
			}
		}
	}
	mailStatus := strings.TrimSpace(mailWS.Status)
	if hasMailWS && mailStatus != "" && !strings.EqualFold(mailStatus, "active") {
		s.HasICloudMail = false
		s.MailExplicitlyDisabled = true
	} else {
		s.HasICloudMail = s.ICloudAppleIDAlias != "" || isICloudMailAddress(s.PrimaryEmail)
		if s.HasICloudMail {
			s.MailExplicitlyDisabled = false
		} else if !s.TermsUpdateNeeded && !s.RepairNeeded && !s.ShowGCBDPrivacyNotice && !s.ShowApplePrivacyNotice && strings.TrimSpace(s.DSID) != "" {
			s.MailExplicitlyDisabled = true
		}
	}
}

func (s *Session) applyPendingAccountMetadata(body []byte, targetURL string) {
	if origin := setupOriginFromURL(targetURL); origin != "" && s.SetupServiceURL == "" {
		s.SetupServiceURL = origin
	}
	var partial accountResponse
	if json.Unmarshal(body, &partial) != nil {
		return
	}
	s.TermsUpdateNeeded = partial.TermsUpdateNeeded
	s.RepairNeeded = partial.IsRepairNeeded
	s.ShowGCBDPrivacyNotice = partial.ShowGCBDPrivacyNotice
	s.ShowApplePrivacyNotice = partial.ShowApplePrivacyNotice
	if partial.DSInfo.CountryCode != "" {
		s.CountryCode = partial.DSInfo.CountryCode
	}
	partialPrimary := strings.TrimSpace(partial.DSInfo.PrimaryEmail)
	if partialPrimary != "" {
		s.PrimaryEmail = partialPrimary
	} else if appleID := strings.TrimSpace(partial.DSInfo.AppleID); appleID != "" && s.PrimaryEmail == "" {
		s.PrimaryEmail = appleID
	}
	partialAlias := strings.TrimSpace(partial.DSInfo.ICloudAppleIDAlias)
	if partialAlias != "" {
		s.ICloudAppleIDAlias = partialAlias
	}
	if gateway, ok := partial.Webservices["mccgateway"]; ok {
		if cleanMCC, ok := normalizeICloudServiceURL(gateway.URL); ok {
			s.MCCGatewayURL = cleanMCC
		}
	}
	if acctWS, ok := partial.Webservices["account"]; ok {
		if cleanSetup, _, ok := normalizeSetupServiceURL(acctWS.URL); ok {
			s.SetupServiceURL = cleanSetup
		}
	} else if origin := setupOriginFromURL(targetURL); origin != "" {
		s.SetupServiceURL = origin
	}
	hasExplicitMailWS := false
	mailWSActive := false
	if mailWS, hasMailWS := partial.Webservices["mail"]; hasMailWS {
		if mailStatus := strings.TrimSpace(mailWS.Status); mailStatus != "" {
			hasExplicitMailWS = true
			mailWSActive = strings.EqualFold(mailStatus, "active")
		}
	}
	switch {
	case hasExplicitMailWS && !mailWSActive:
		s.HasICloudMail = false
		s.MailExplicitlyDisabled = true
	case hasExplicitMailWS && mailWSActive:
		if partialAlias != "" || isICloudMailAddress(partialPrimary) || s.ICloudAppleIDAlias != "" || isICloudMailAddress(s.PrimaryEmail) {
			s.HasICloudMail = true
			s.MailExplicitlyDisabled = false
		}
	case !s.MailExplicitlyDisabled && (partialAlias != "" || isICloudMailAddress(partialPrimary)):
		s.HasICloudMail = true
		s.MailExplicitlyDisabled = false
	}
}

// stringish accepts Apple's DSID in either string or JSON-number form.
type stringish string

func (s *stringish) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*s = stringish(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	if _, err := strconv.ParseUint(string(number), 10, 64); err != nil {
		return err
	}
	*s = stringish(number)
	return nil
}
