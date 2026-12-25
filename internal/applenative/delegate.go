package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"howett.net/plist"
)

const (
	delegateV2LoginPath           = "/setup/signin/v2/login"
	delegatePrefpaneLoginPath     = "/setup/prefpane/loginDelegates"
	delegateV2ClientInfoApp       = "<com.apple.AOSKit/282 (com.apple.accountsd/113)>"
	delegatePrefpaneClientInfoApp = "<com.apple.AOSKit/282 (com.apple.iCloudHelper/282)>"
)

func delegateHelperUserAgentForVersion(osVersion, osBuild string) string {
	build := strings.TrimSpace(osBuild)
	if build != "" {
		for _, preset := range devicePresets {
			if preset.Platform == "macos" && strings.EqualFold(preset.HardwareProfile.OSBuild, build) && preset.HardwareProfile.HelperUserAgent != "" {
				return preset.HardwareProfile.HelperUserAgent
			}
		}
	}
	ver := strings.TrimSpace(osVersion)
	if ver != "" {
		if known, ok := hardwareProfileForOSVersion(ver); ok && known.HelperUserAgent != "" {
			return known.HelperUserAgent
		}
		// Match by major.minor prefix first (e.g. 15.4.1 -> 15.4), then major prefix (e.g. 14.7.4 -> 14.x).
		parts := strings.Split(ver, ".")
		if len(parts) >= 2 {
			minorPrefix := parts[0] + "." + parts[1]
			for _, preset := range devicePresets {
				if preset.Platform == "macos" && preset.HardwareProfile.HelperUserAgent != "" &&
					(preset.HardwareProfile.OSVersion == minorPrefix || strings.HasPrefix(preset.HardwareProfile.OSVersion, minorPrefix+".")) {
					return preset.HardwareProfile.HelperUserAgent
				}
			}
		}
		majorPrefix := parts[0] + "."
		for _, preset := range devicePresets {
			if preset.Platform == "macos" && preset.HardwareProfile.HelperUserAgent != "" &&
				strings.HasPrefix(preset.HardwareProfile.OSVersion, majorPrefix) {
				return preset.HardwareProfile.HelperUserAgent
			}
		}
	}
	// Fallback by Apple build train prefix (24* -> macOS 15 / Darwin 24, 23* -> macOS 14 / Darwin 23, 22* -> macOS 13 / Darwin 22).
	if len(build) >= 2 {
		train := build[:2]
		for _, preset := range devicePresets {
			if preset.Platform == "macos" && preset.HardwareProfile.HelperUserAgent != "" &&
				strings.HasPrefix(preset.HardwareProfile.OSBuild, train) {
				return preset.HardwareProfile.HelperUserAgent
			}
		}
	}
	return ""
}

func delegateHelperUserAgent(clientInfo string, headers map[string]string, osBuild string) string {
	var parsedVer, parsedBuild string
	if ci := normalizeGSAClientInfo(clientInfo); ci != "" {
		if profile, ok := hardwareProfileFromClientInfo(ci); ok {
			parsedVer = profile.OSVersion
			parsedBuild = profile.OSBuild
		} else {
			// Also support "<Model> <macOS;15.4.1;24E263> ..." syntax.
			for _, segment := range strings.Split(ci, ">") {
				segment = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(segment), "<"))
				fields := strings.Split(segment, ";")
				if len(fields) == 3 && (strings.EqualFold(fields[0], "Mac OS X") || strings.EqualFold(fields[0], "macOS")) {
					parsedVer = strings.TrimSpace(fields[1])
					parsedBuild = strings.TrimSpace(fields[2])
					break
				}
			}
		}
	}
	effectiveBuild := strings.TrimSpace(osBuild)
	if effectiveBuild == "" {
		effectiveBuild = parsedBuild
	}
	if ua := delegateHelperUserAgentForVersion(parsedVer, effectiveBuild); ua != "" {
		return ua
	}
	if hdrInfo := normalizeGSAClientInfo(lookupFamilyHeader(headers, "X-MMe-Client-Info")); hdrInfo != "" && hdrInfo != clientInfo {
		if profile, ok := hardwareProfileFromClientInfo(hdrInfo); ok {
			if ua := delegateHelperUserAgentForVersion(profile.OSVersion, profile.OSBuild); ua != "" {
				return ua
			}
		}
	}
	if suffix := providerNetworkUA.FindStringSubmatch(lookupFamilyHeader(headers, "User-Agent")); len(suffix) == 2 {
		return "com.apple.iCloudHelper/282 " + suffix[1]
	}
	if def := defaultDeviceHardwareProfile().HelperUserAgent; def != "" {
		return def
	}
	return nativeMailUserAgent(headers)
}

// DelegateV2Input configures a macOS /setup/prefpane/loginDelegates or /setup/signin/v2/login delegate exchange.
type DelegateV2Input struct {
	Transport             http.RoundTripper
	Timeout               time.Duration
	Headers               map[string]string
	Email                 string
	AltDSID               string
	PET                   string
	DeviceID              string
	UDID                  string
	PreferredOrigin       string
	Region                string // 权威分区(cn/global)，为空时才回退到分区头/国家码
	Language              string
	Timezone              string
	TermsAccepted         bool
	AcceptedTermsHeader   string
	NACValidation         []byte
	NACProductName        string
	NACOSBuild            string
	NACSerialNumber       string
	NACPlatformUUID       string
	NACReason             string
	NACSource             string
	RefreshNAC            func(context.Context) ([]byte, error)
	RefreshNACAttestation func(context.Context) (*SidecarNACAttestation, error)
	CookieJar             http.CookieJar
}

var ErrDelegateRejected = errors.New("NATIVE_DELEGATE_REJECTED")

type DelegateError struct {
	Code           string
	Detail         string
	UpstreamReason string
	HasNAC         *bool
	NACReason      string
	NACSource      string
}

func (e *DelegateError) Error() string { return e.Code }
func (e *DelegateError) Unwrap() error { return ErrDelegateRejected }

// DelegateUpstreamReason returns Apple's classified reason independently of NAC status.
func DelegateUpstreamReason(err error) string {
	var de *DelegateError
	if !errors.As(err, &de) || de == nil {
		return ""
	}
	if reason := sanitizeNACToken(de.UpstreamReason); reason != "" {
		return reason
	}
	for _, part := range strings.FieldsFunc(de.Detail, func(r rune) bool { return r == ';' || r == ' ' }) {
		key, value, ok := strings.Cut(part, "=")
		if ok && (key == "reason" || key == "mme_reason") && sanitizeNACToken(value) != "" {
			return value
		}
	}
	return ""
}

const DelegateCodeNACRefreshFailed = "DELEGATE_ERR_NAC_REFRESH_FAILED"

func IsNACRefreshFailedDelegateError(err error) bool {
	return DelegateDiagnosticCode(err) == DelegateCodeNACRefreshFailed
}

func IsInvalidMacIdentityDelegateError(err error) bool {
	code := DelegateDiagnosticCode(err)
	for _, suffix := range []string{"_3005", "_INVALID_MAC_IDENTITY"} {
		if strings.HasSuffix(code, suffix) {
			return true
		}
	}
	if DelegateUpstreamReason(err) == "invalid_mac_identity" {
		return true
	}
	var de *DelegateError
	if errors.As(err, &de) && de != nil {
		for _, part := range strings.FieldsFunc(de.Detail, func(r rune) bool { return r == ';' || r == ' ' }) {
			key, value, ok := strings.Cut(part, "=")
			if ok && value == "3005" && (key == "status" || key == "err_id" || key == "mme_status" || key == "mme_err") {
				return true
			}
		}
	}
	return false
}

// AttachDelegateNACDiagnostics records the proof carried by the rejected request.
func AttachDelegateNACDiagnostics(err error, hasNAC bool, reason, source string) error {
	var de *DelegateError
	if errors.As(err, &de) && de != nil {
		de.UpstreamReason = DelegateUpstreamReason(err)
		de.HasNAC = new(bool)
		*de.HasNAC = hasNAC
		de.NACReason = ""
		if !hasNAC {
			de.NACReason = sanitizeNACReason(reason)
		}
		de.NACSource = sanitizeNACToken(source)
	}
	return err
}

func DelegateNACDiagnostics(err error) (hasNAC *bool, reason, source string) {
	var de *DelegateError
	if !errors.As(err, &de) || de == nil {
		return nil, "", ""
	}
	if de.HasNAC != nil && !*de.HasNAC {
		reason = sanitizeNACReason(de.NACReason)
	}
	return de.HasNAC, reason, sanitizeNACToken(de.NACSource)
}

// DelegateDiagnosticCode exposes only bounded codes accepted by native session storage.
func DelegateDiagnosticCode(err error) string {
	var rejected *DelegateError
	if !errors.As(err, &rejected) || rejected == nil || !validDelegateCode(rejected.Code) {
		return ""
	}
	return rejected.Code
}

// DelegateDiagnosticDetail returns bounded non-sensitive status metadata for operator diagnostics.
func DelegateDiagnosticDetail(err error) string {
	var rejected *DelegateError
	if !errors.As(err, &rejected) || rejected == nil {
		return ""
	}
	return rejected.Detail
}

func validDelegateCode(code string) bool {
	if !strings.HasPrefix(code, "DELEGATE_") || len(code) > 64 {
		return false
	}
	for _, c := range code {
		if c != '_' && c != '-' && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func IsOABSConfigNACReason(reason string) bool {
	return reason == NACReasonOABSAccountMismatch || reason == NACReasonOABSSharedDisabled
}

func IsUnprovenInvalidMacIdentityDelegateError(err error) bool {
	if !IsInvalidMacIdentityDelegateError(err) {
		return false
	}
	hasNAC, _, _ := DelegateNACDiagnostics(err)
	return hasNAC != nil && !*hasNAC
}

func isTerminalNonPartitionDelegateError(err error) bool {
	code := DelegateDiagnosticCode(err)
	if code == "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" ||
		code == "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" ||
		code == "DELEGATE_HTTP_409_NOT_ACTIVATED" ||
		code == "DELEGATE_ERR_NOT_ACTIVATED" ||
		IsInvalidMacIdentityDelegateError(err) ||
		IsNACRefreshFailedDelegateError(err) ||
		IsDelegateActivationTermsError(err) {
		return true
	}
	for _, suffix := range []string{
		"_DEVICE_ACCOUNT_LIMIT",
		"_NOT_ICLOUD_ACCOUNT",
		"_ACCOUNT_LOCKED",
		"_ACCOUNT_DISABLED",
		"_TERMS_REQUIRED",
		"_ICLOUD_UNSUPPORTED_DEVICE",
		"_UNSUPPORTED_DEVICE",
	} {
		if strings.HasSuffix(code, suffix) {
			return true
		}
	}
	switch DelegateUpstreamReason(err) {
	case "device_account_limit", "not_icloud_account", "account_locked", "terms_required", "unsupported_device", "invalid_mac_identity":
		return true
	default:
		return false
	}
}

func shouldRetryDelegateCrossPartition(idx, originsLen, statusCode int, hasRedirect, preferChina, china, needNAC bool, err error) bool {
	if isTerminalNonPartitionDelegateError(err) {
		return false
	}
	if hasRedirect || statusCode == http.StatusUnauthorized || statusCode == 330 || statusCode == http.StatusFound || statusCode == http.StatusMovedPermanently {
		return true
	}
	if idx != 0 || originsLen <= 1 {
		return false
	}
	// If the first hop intentionally tried an opposite preferredOrigin against
	// preferChina, always allow falling back to the preferChina partition unless
	// upstream returned a terminal non-partition rejection above.
	if (preferChina && !china) || (!preferChina && china) {
		return true
	}
	// Never burn a second single-use NAC proof on ambiguous 400/403/409 responses
	// when the first hop already matched preferChina without a redirect header.
	if needNAC {
		return false
	}
	return statusCode == http.StatusBadRequest || statusCode == http.StatusForbidden || statusCode == http.StatusConflict
}

func delegateErrorPriority(err error) int {
	switch code := DelegateDiagnosticCode(err); {
	case code == "":
		return 0
	case code == "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" || code == "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE":
		return 6
	case IsUnprovenInvalidMacIdentityDelegateError(err):
		_, nacReason, _ := DelegateNACDiagnostics(err)
		if IsOABSConfigNACReason(nacReason) {
			return 5
		}
		return 2
	case IsInvalidMacIdentityDelegateError(err):
		return 5
	case strings.HasPrefix(code, "DELEGATE_HTTP_401"):
		return 1
	case strings.HasPrefix(code, "DELEGATE_HTTP_") && len(code) == len("DELEGATE_HTTP_401"):
		return 2
	case strings.HasPrefix(code, "DELEGATE_HTTP_409_") && !strings.HasPrefix(code, "DELEGATE_HTTP_409_STATUS_") && !strings.HasPrefix(code, "DELEGATE_HTTP_409_REASON_"):
		return 4
	case strings.HasPrefix(code, "DELEGATE_ERR_"):
		return 4
	default:
		return 3
	}
}

// PreferDelegateError keeps the first specific rejection across regions and
// protocol versions. Cancellation and throttling always stop the exchange.
func PreferDelegateError(previous, next error) error {
	if next == nil {
		return previous
	}
	if errors.Is(next, ErrRateLimited) || errors.Is(next, context.Canceled) || errors.Is(next, context.DeadlineExceeded) {
		return next
	}
	prevPrio := delegateErrorPriority(previous)
	nextPrio := delegateErrorPriority(next)
	if prevPrio > 0 && prevPrio >= nextPrio {
		if prevPrio == nextPrio {
			prevUnproven := IsUnprovenInvalidMacIdentityDelegateError(previous)
			nextUnproven := IsUnprovenInvalidMacIdentityDelegateError(next)
			if !prevUnproven && nextUnproven {
				return next
			}
			if prevUnproven && nextUnproven {
				_, prevReason, _ := DelegateNACDiagnostics(previous)
				_, nextReason, _ := DelegateNACDiagnostics(next)
				prevGeneric := prevReason == "" || prevReason == "nac_unavailable"
				nextSpecific := nextReason != "" && nextReason != "nac_unavailable"
				if prevGeneric && nextSpecific {
					return next
				}
			}
		}
		return previous
	}
	return next
}

type DelegateTokens struct {
	DSID            string
	MMEAuthToken    string
	CloudKitToken   string
	ServiceDataURLs map[string]string
}

func LoginDelegates(ctx context.Context, transport http.RoundTripper, timeout time.Duration, headers map[string]string, email, altDSID, pet string) (DelegateTokens, error) {
	return LoginDelegatesWithRegion(ctx, transport, timeout, "", headers, email, altDSID, pet)
}

func LoginDelegatesWithRegion(ctx context.Context, transport http.RoundTripper, timeout time.Duration, region string, headers map[string]string, email, altDSID, pet string) (DelegateTokens, error) {
	if email == "" || altDSID == "" || pet == "" {
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_CREDENTIALS_MISSING"}
	}
	payload, err := plist.Marshal(map[string]any{
		"apple-id": email, "password": pet, "client-id": uuid.NewString(),
		"delegates": map[string]any{"com.apple.mobileme": map[string]any{}},
	}, plist.XMLFormat)
	if err != nil {
		return DelegateTokens{}, ErrUpstreamService
	}
	defer clear(payload)

	country := lookupFamilyHeader(headers, "X-Apple-I-Country")
	if country == "" {
		country = lookupFamilyHeader(headers, "X-MMe-Country")
	}
	preferChina := preferChinaSetup(region, headers)
	origins := []string{"https://setup.icloud.com", "https://setup.icloud.com.cn"}
	if preferChina {
		origins = []string{"https://setup.icloud.com.cn", "https://setup.icloud.com"}
	}

	client := nativeHTTPClient(transport, timeout, false)
	defer client.CloseIdleConnections()

	var lastErr error
	tried := map[string]bool{}
	for idx := 0; idx < len(origins) && len(tried) < 3; idx++ {
		origin := origins[idx]
		if tried[origin] {
			continue
		}
		tried[origin] = true
		china := strings.HasSuffix(origin, ".icloud.com.cn")

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/setup/iosbuddy/loginDelegates", bytes.NewReader(payload))
		if err != nil {
			return DelegateTokens{}, ErrUpstreamService
		}
		for key, value := range headers {
			if strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "Cookie") || strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Origin") || strings.EqualFold(key, "Referer") {
				continue
			}
			if strings.EqualFold(key, "X-Mme-Client-Info") {
				value = normalizeGSAClientInfo(value)
			}
			req.Header.Set(key, value)
		}
		for _, pair := range [][2]string{{"X-Apple-MD", "X-Apple-I-MD"}, {"X-Apple-MD-M", "X-Apple-I-MD-M"}, {"X-Apple-MD-RINFO", "X-Apple-I-MD-RINFO"}} {
			if value := lookupFamilyHeader(headers, pair[0]); value != "" {
				req.Header.Set(pair[0], value)
			} else if value := lookupFamilyHeader(headers, pair[1]); value != "" {
				req.Header.Set(pair[0], value)
			}
		}
		if ci := normalizeGSAClientInfo(lookupFamilyHeader(headers, "X-Mme-Client-Info")); ci != "" {
			req.Header.Set("X-MMe-Client-Info", ci)
		}
		req.Header.Set("User-Agent", nativeMailUserAgent(headers))
		req.Header.Set("Content-Type", "text/plist")
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("X-Apple-ADSID", altDSID)
		req.Header.Set("X-MMe-LoggedIn-AppleID", email)
		if china {
			req.Header.Set("X-MMe-Country", "CN")
			req.Header.Set("X-MMe-Language", "zh-CN")
			if req.Header.Get("X-Apple-I-Locale") == "" {
				req.Header.Set("X-Apple-I-Locale", "zh_CN")
			}
		} else {
			req.Header.Del("X-Apple-Requested-Partition")
			// 全球分区保留账号真实国家码（含 CN/CHN 注册国）。
			normCountry := normalizeDelegateCountry(country)
			if isISO2Country(normCountry) {
				req.Header.Set("X-MMe-Country", normCountry)
			}
			_, defaultLang, defaultLocale, _, _ := CountryLocaleDefaults(normCountry)
			if req.Header.Get("X-MMe-Language") == "" {
				if lang := primaryLanguage(lookupFamilyHeader(headers, "Accept-Language")); lang != "" {
					req.Header.Set("X-MMe-Language", lang)
				} else {
					req.Header.Set("X-MMe-Language", defaultLang)
				}
			}
			if req.Header.Get("X-Apple-I-Locale") == "" {
				if loc := lookupFamilyHeader(headers, "X-Apple-Locale"); loc != "" {
					req.Header.Set("X-Apple-I-Locale", loc)
				} else {
					req.Header.Set("X-Apple-I-Locale", defaultLocale)
				}
			}
		}
		req.SetBasicAuth(email, pet)

		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return DelegateTokens{}, ctx.Err()
			}
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_net_%s", ErrUpstreamService, origin))
			continue
		}
		statusCode := resp.StatusCode
		respHeader := resp.Header.Clone()
		if statusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return DelegateTokens{}, retryError(ErrRateLimited, respHeader)
		}
		const maxBody = 4 << 20
		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		if readErr != nil || len(rawBody) > maxBody {
			clear(rawBody)
			return DelegateTokens{}, fmt.Errorf("%w: delegate_read_%d", ErrUpstreamService, statusCode)
		}
		if statusCode/100 == 5 {
			clear(rawBody)
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_http_%d_%s", ErrUpstreamService, statusCode, origin))
			continue
		}
		body := rawBody
		if len(rawBody) > 0 && strings.EqualFold(respHeader.Get("Content-Encoding"), "gzip") {
			body, readErr = decodeBoundedGzip(rawBody, maxBody)
			clear(rawBody)
			if readErr != nil && statusCode == http.StatusOK {
				return DelegateTokens{}, fmt.Errorf("%w: delegate_gzip_%d", ErrUpstreamService, statusCode)
			}
		}
		if statusCode != http.StatusOK {
			code := delegateFailureCodeWithHeader(statusCode, respHeader, body)
			detail := summarizeDelegateBodyDetail(statusCode, body)
			clear(body)
			hasRedirect := false
			if next := delegateRedirectOrigin(respHeader.Get("X-Apple-MMe-Host")); next != "" && !tried[next] {
				origins = append(origins, next)
				hasRedirect = true
			}
			curErr := AttachDelegateNACDiagnostics(&DelegateError{Code: code, Detail: detail}, false, "", "")
			lastErr = PreferDelegateError(lastErr, curErr)
			if shouldRetryDelegateCrossPartition(idx, len(origins), statusCode, hasRedirect, preferChina, china, false, curErr) {
				continue
			}
			return DelegateTokens{}, lastErr
		}
		var doc map[string]any
		_, uErr := plist.Unmarshal(body, &doc)
		clear(body)
		if uErr != nil {
			return DelegateTokens{}, fmt.Errorf("%w: delegate_plist_%s", ErrUpstreamService, origin)
		}
		result, dErr := delegateTokens(doc)
		if dErr != nil {
			if errors.Is(dErr, ErrDelegateRejected) {
				curErr := AttachDelegateNACDiagnostics(dErr, false, "", "")
				lastErr = PreferDelegateError(lastErr, curErr)
				if isTerminalNonPartitionDelegateError(curErr) || idx+1 >= len(origins) {
					return DelegateTokens{}, lastErr
				}
				continue
			}
			return DelegateTokens{}, dErr
		}
		recordDelegatePartition(&result, china, respHeader.Get("X-Apple-I-Country"), country)
		return result, nil
	}
	if lastErr != nil {
		return DelegateTokens{}, lastErr
	}
	return DelegateTokens{}, &DelegateError{Code: "DELEGATE_HTTP_401"}
}

func delegateSetupOrigins(preferChina bool, preferredOrigin string) []string {
	origins := []string{"https://setup.icloud.com", "https://setup.icloud.com.cn"}
	if preferChina {
		origins = []string{"https://setup.icloud.com.cn", "https://setup.icloud.com"}
	}
	if pref := nativeOriginFromEndpoint(preferredOrigin); pref != "" {
		if strings.HasSuffix(pref, ".icloud.com.cn") {
			return []string{"https://setup.icloud.com.cn", "https://setup.icloud.com"}
		}
		if !preferChina {
			return []string{"https://setup.icloud.com", "https://setup.icloud.com.cn"}
		}
	}
	return origins
}

func applyAlignedNACPlatformUUID(req *http.Request, platformUUID string) {
	clean := strings.TrimSpace(platformUUID)
	if req == nil || clean == "" {
		return
	}
	req.Header.Set("X-Mme-Device-Id", clean)
	lu := anisetteMDLUFromUUID(clean)
	req.Header.Set("X-Apple-I-MD-LU", lu)
	if req.Header.Get("X-Apple-MD-LU") != "" {
		req.Header.Set("X-Apple-MD-LU", lu)
	}
}

func ensureTermsAcceptedCookie(jar http.CookieJar, req *http.Request) {
	if req == nil || req.URL == nil {
		return
	}
	if jar != nil {
		for _, cookie := range jar.Cookies(req.URL) {
			if cookie != nil && strings.EqualFold(cookie.Name, "termsAccepted") && strings.TrimSpace(cookie.Value) != "" {
				return
			}
		}
		jar.SetCookies(req.URL, []*http.Cookie{{Name: "termsAccepted", Value: "true", Path: "/"}})
		return
	}
	for _, cookie := range req.Cookies() {
		if strings.EqualFold(cookie.Name, "termsAccepted") && strings.TrimSpace(cookie.Value) != "" {
			return
		}
	}
	req.AddCookie(&http.Cookie{Name: "termsAccepted", Value: "true"})
}

// LoginDelegatesPrefpane calls Apple's macOS /setup/prefpane/loginDelegates endpoint
// with iCloudHelper client headers, termsAccepted cookie, and fresh X-Mme-Nas-Qualify validation.
func LoginDelegatesPrefpane(ctx context.Context, input DelegateV2Input) (DelegateTokens, error) {
	email := strings.TrimSpace(input.Email)
	altDSID := strings.TrimSpace(input.AltDSID)
	pet := strings.TrimSpace(input.PET)
	if email == "" || altDSID == "" || pet == "" {
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_CREDENTIALS_MISSING"}
	}

	country := lookupFamilyHeader(input.Headers, "X-Apple-I-Country")
	preferChina := preferChinaSetup(input.Region, input.Headers)
	origins := delegateSetupOrigins(preferChina, input.PreferredOrigin)

	client := nativeHTTPClient(ForceHTTP1Transport(input.Transport, false), input.Timeout, false)
	if input.CookieJar != nil {
		client.Jar = input.CookieJar
	}
	defer client.CloseIdleConnections()

	needNAC := len(input.NACValidation) > 0
	activeNAC := input.NACValidation
	activeModel := input.NACProductName
	activeOSBuild := input.NACOSBuild
	activeSerial := input.NACSerialNumber
	activeSource := input.NACSource
	activePlatformUUID := strings.TrimSpace(input.NACPlatformUUID)
	alignPlatformUUID := activePlatformUUID != ""
	var lastErr error
	tried := map[string]bool{}
	for idx := 0; idx < len(origins) && len(tried) < 3; idx++ {
		origin := origins[idx]
		if tried[origin] {
			continue
		}
		tried[origin] = true
		if idx > 0 && needNAC {
			activeNAC = nil
			if input.RefreshNACAttestation != nil {
				att, nErr := input.RefreshNACAttestation(ctx)
				if nErr != nil || att == nil || len(att.Validation) == 0 {
					if errors.Is(nErr, ErrNativeTermsMismatch) {
						return DelegateTokens{}, nErr
					}
					if ctx.Err() != nil {
						return DelegateTokens{}, ctx.Err()
					}
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_prefpane_nac_refresh_failed", ErrUpstreamService))
				}
				activeNAC = att.Validation
				activeModel = att.ProductName
				activeOSBuild = att.OSBuild
				activeSerial = att.SerialNumber
				activeSource = att.HardwareSource
				if alignPlatformUUID && strings.TrimSpace(att.PlatformUUID) != "" {
					activePlatformUUID = strings.TrimSpace(att.PlatformUUID)
				}
			} else {
				if input.RefreshNAC == nil {
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_prefpane_nac_refresh_unavailable", ErrUpstreamService))
				}
				freshNAC, nErr := input.RefreshNAC(ctx)
				if nErr != nil || len(freshNAC) == 0 {
					if ctx.Err() != nil {
						return DelegateTokens{}, ctx.Err()
					}
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_prefpane_nac_refresh_failed", ErrUpstreamService))
				}
				activeNAC = freshNAC
			}
		}
		china := strings.HasSuffix(origin, ".icloud.com.cn")

		payload, err := plist.Marshal(map[string]any{
			"apple-id":  email,
			"password":  pet,
			"client-id": strings.ToLower(uuid.NewString()),
			"delegates": map[string]any{"com.apple.mobileme": map[string]any{}},
		}, plist.XMLFormat)
		if err != nil {
			return DelegateTokens{}, ErrUpstreamService
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+delegatePrefpaneLoginPath, bytes.NewReader(payload))
		if err != nil {
			clear(payload)
			return DelegateTokens{}, ErrUpstreamService
		}
		applyNativeAnisetteAndDeviceHeaders(req, input.Headers, input.DeviceID, delegatePrefpaneClientInfoApp, china)
		req.Header.Set("Content-Type", "text/plist")
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("X-Apple-ADSID", altDSID)
		if input.TermsAccepted {
			ensureTermsAcceptedCookie(input.CookieJar, req)
		}
		if acceptedHdr := strings.TrimSpace(input.AcceptedTermsHeader); acceptedHdr != "" {
			req.Header.Set("X-Apple-I-Accepted-Terms", acceptedHdr)
		}
		if len(activeNAC) > 0 {
			req.Header.Set("X-Mme-Nas-Qualify", base64.StdEncoding.EncodeToString(activeNAC))
			applyNACPersonaHeaders(req, activeModel, activeOSBuild, activeSerial, delegatePrefpaneClientInfoApp)
			if activePlatformUUID != "" {
				applyAlignedNACPlatformUUID(req, activePlatformUUID)
			}
		}
		req.Header.Set("User-Agent", delegateHelperUserAgent(req.Header.Get("X-MMe-Client-Info"), input.Headers, activeOSBuild))
		req.SetBasicAuth(email, pet)

		resp, err := client.Do(req)
		clear(payload)
		if err != nil {
			if ctx.Err() != nil {
				return DelegateTokens{}, ctx.Err()
			}
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_prefpane_net_%s", ErrUpstreamService, origin))
			continue
		}
		statusCode := resp.StatusCode
		respHeader := resp.Header.Clone()
		if statusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return DelegateTokens{}, retryError(ErrRateLimited, respHeader)
		}
		body, readErr := readBoundedMaybeGzip(resp, 4<<20)
		resp.Body.Close()
		if readErr != nil {
			return DelegateTokens{}, fmt.Errorf("%w: delegate_prefpane_read_%d", ErrUpstreamService, statusCode)
		}
		if statusCode/100 == 5 {
			clear(body)
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_prefpane_http_%d_%s", ErrUpstreamService, statusCode, origin))
			continue
		}
		if statusCode != http.StatusOK {
			code := delegateFailureCodeWithHeader(statusCode, respHeader, body)
			detail := summarizeDelegateBodyDetail(statusCode, body)
			clear(body)
			hasRedirect := false
			if next := delegateRedirectOrigin(respHeader.Get("X-Apple-MMe-Host")); next != "" && !tried[next] {
				origins = append(origins, next)
				hasRedirect = true
			}
			curErr := AttachDelegateNACDiagnostics(&DelegateError{Code: code, Detail: detail}, len(activeNAC) > 0, input.NACReason, activeSource)
			lastErr = PreferDelegateError(lastErr, curErr)
			if shouldRetryDelegateCrossPartition(idx, len(origins), statusCode, hasRedirect, preferChina, china, needNAC, curErr) {
				continue
			}
			return DelegateTokens{}, lastErr
		}
		var doc map[string]any
		_, uErr := plist.Unmarshal(body, &doc)
		clear(body)
		if uErr != nil {
			return DelegateTokens{}, fmt.Errorf("%w: delegate_prefpane_plist_%s", ErrUpstreamService, origin)
		}
		result, dErr := delegateTokens(doc)
		if dErr != nil {
			if errors.Is(dErr, ErrDelegateRejected) {
				curErr := AttachDelegateNACDiagnostics(dErr, len(activeNAC) > 0, input.NACReason, activeSource)
				lastErr = PreferDelegateError(lastErr, curErr)
				if isTerminalNonPartitionDelegateError(curErr) || (needNAC && preferChina == china) || idx+1 >= len(origins) {
					return DelegateTokens{}, lastErr
				}
				continue
			}
			return DelegateTokens{}, dErr
		}
		recordDelegatePartition(&result, china, respHeader.Get("X-Apple-I-Country"), country)
		return result, nil
	}
	if lastErr != nil {
		return DelegateTokens{}, lastErr
	}
	return DelegateTokens{}, &DelegateError{Code: "DELEGATE_HTTP_401"}
}

// LoginDelegatesV2 calls Apple's macOS /setup/signin/v2/login endpoint with
// optional termsAccepted cookie and NAC validation header, returning the same
// DelegateTokens structure as LoginDelegates.
func LoginDelegatesV2(ctx context.Context, input DelegateV2Input) (DelegateTokens, error) {
	email := strings.TrimSpace(input.Email)
	altDSID := strings.TrimSpace(input.AltDSID)
	pet := strings.TrimSpace(input.PET)
	if email == "" || altDSID == "" || pet == "" {
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_CREDENTIALS_MISSING"}
	}

	country := lookupFamilyHeader(input.Headers, "X-Apple-I-Country")
	preferChina := preferChinaSetup(input.Region, input.Headers)
	origins := delegateSetupOrigins(preferChina, input.PreferredOrigin)

	tz := strings.TrimSpace(input.Timezone)
	if tz == "" {
		tz = strings.TrimSpace(lookupFamilyHeader(input.Headers, "X-Apple-I-TimeZone"))
	}
	if tz == "" {
		if normCountry := strings.ToUpper(strings.TrimSpace(country)); isISO2Country(normCountry) {
			_, _, _, tz, _ = CountryLocaleDefaults(normCountry)
		}
	}
	if tz == "" {
		tz = "UTC"
	}

	client := nativeHTTPClient(ForceHTTP1Transport(input.Transport, false), input.Timeout, false)
	if input.CookieJar != nil {
		client.Jar = input.CookieJar
	}
	defer client.CloseIdleConnections()

	needNAC := len(input.NACValidation) > 0
	activeNAC := input.NACValidation
	activeModel := input.NACProductName
	activeOSBuild := input.NACOSBuild
	activeSerial := input.NACSerialNumber
	activeSource := input.NACSource
	activePlatformUUID := strings.TrimSpace(input.NACPlatformUUID)
	alignPlatformUUID := activePlatformUUID != ""
	var lastErr error
	tried := map[string]bool{}
	for idx := 0; idx < len(origins) && len(tried) < 3; idx++ {
		origin := origins[idx]
		if tried[origin] {
			continue
		}
		tried[origin] = true
		if idx > 0 && needNAC {
			activeNAC = nil
			if input.RefreshNACAttestation != nil {
				att, nErr := input.RefreshNACAttestation(ctx)
				if nErr != nil || att == nil || len(att.Validation) == 0 {
					if errors.Is(nErr, ErrNativeTermsMismatch) {
						return DelegateTokens{}, nErr
					}
					if ctx.Err() != nil {
						return DelegateTokens{}, ctx.Err()
					}
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_v2_nac_refresh_failed", ErrUpstreamService))
				}
				activeNAC = att.Validation
				activeModel = att.ProductName
				activeOSBuild = att.OSBuild
				activeSerial = att.SerialNumber
				activeSource = att.HardwareSource
				if alignPlatformUUID && strings.TrimSpace(att.PlatformUUID) != "" {
					activePlatformUUID = strings.TrimSpace(att.PlatformUUID)
				}
			} else {
				if input.RefreshNAC == nil {
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_v2_nac_refresh_unavailable", ErrUpstreamService))
				}
				freshNAC, nErr := input.RefreshNAC(ctx)
				if nErr != nil || len(freshNAC) == 0 {
					if ctx.Err() != nil {
						return DelegateTokens{}, ctx.Err()
					}
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_v2_nac_refresh_failed", ErrUpstreamService))
				}
				activeNAC = freshNAC
			}
		}
		china := strings.HasSuffix(origin, ".icloud.com.cn")

		lang := strings.TrimSpace(input.Language)
		if lang == "" {
			if china {
				lang = "zh-CN"
			} else if explicit := primaryLanguage(lookupFamilyHeader(input.Headers, "Accept-Language")); explicit != "" {
				lang = explicit
			} else if normCountry := normalizeDelegateCountry(country); isISO2Country(normCountry) {
				_, lang, _, _, _ = CountryLocaleDefaults(normCountry)
			} else {
				lang = "en-US"
			}
		}
		payload, err := plist.Marshal(map[string]any{
			"protocolVersion": "1.0",
			"delegates":       map[string]any{"com.apple.mobileme": map[string]any{}},
			"userInfo": map[string]any{
				"client-id": strings.ToUpper(uuid.NewString()),
				"language":  lang,
				"timezone":  tz,
			},
		}, plist.XMLFormat)
		if err != nil {
			return DelegateTokens{}, ErrUpstreamService
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+delegateV2LoginPath, bytes.NewReader(payload))
		if err != nil {
			clear(payload)
			return DelegateTokens{}, ErrUpstreamService
		}
		applyNativeAnisetteAndDeviceHeaders(req, input.Headers, input.DeviceID, delegateV2ClientInfoApp, china)
		req.Header.Set("Content-Type", "text/plist")
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("X-Apple-ADSID", altDSID)
		req.Header.Set("X-MMe-LoggedIn-AppleID", email)
		if input.TermsAccepted {
			ensureTermsAcceptedCookie(input.CookieJar, req)
		}
		if len(activeNAC) > 0 {
			req.Header.Set("X-Mme-Nas-Qualify", base64.StdEncoding.EncodeToString(activeNAC))
			applyNACPersonaHeaders(req, activeModel, activeOSBuild, activeSerial, delegateV2ClientInfoApp)
			if activePlatformUUID != "" {
				applyAlignedNACPlatformUUID(req, activePlatformUUID)
			}
		}
		req.Header.Set("User-Agent", delegateHelperUserAgent(req.Header.Get("X-MMe-Client-Info"), input.Headers, activeOSBuild))
		if acceptedHdr := strings.TrimSpace(input.AcceptedTermsHeader); acceptedHdr != "" {
			req.Header.Set("X-Apple-I-Accepted-Terms", acceptedHdr)
		}
		req.SetBasicAuth(email, pet)

		resp, err := client.Do(req)
		clear(payload)
		if err != nil {
			if ctx.Err() != nil {
				return DelegateTokens{}, ctx.Err()
			}
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_v2_net_%s", ErrUpstreamService, origin))
			continue
		}
		statusCode := resp.StatusCode
		respHeader := resp.Header.Clone()
		if statusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return DelegateTokens{}, retryError(ErrRateLimited, respHeader)
		}
		body, readErr := readBoundedMaybeGzip(resp, 4<<20)
		resp.Body.Close()
		if readErr != nil {
			return DelegateTokens{}, fmt.Errorf("%w: delegate_v2_read_%d", ErrUpstreamService, statusCode)
		}
		if statusCode/100 == 5 {
			clear(body)
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: delegate_v2_http_%d_%s", ErrUpstreamService, statusCode, origin))
			continue
		}
		if statusCode != http.StatusOK {
			code := delegateFailureCodeWithHeader(statusCode, respHeader, body)
			detail := summarizeDelegateBodyDetail(statusCode, body)
			clear(body)
			hasRedirect := false
			if next := delegateRedirectOrigin(respHeader.Get("X-Apple-MMe-Host")); next != "" && !tried[next] {
				origins = append(origins, next)
				hasRedirect = true
			}
			curErr := AttachDelegateNACDiagnostics(&DelegateError{Code: code, Detail: detail}, len(activeNAC) > 0, input.NACReason, activeSource)
			lastErr = PreferDelegateError(lastErr, curErr)
			if shouldRetryDelegateCrossPartition(idx, len(origins), statusCode, hasRedirect, preferChina, china, needNAC, curErr) {
				continue
			}
			return DelegateTokens{}, lastErr
		}
		var doc map[string]any
		_, uErr := plist.Unmarshal(body, &doc)
		clear(body)
		if uErr != nil {
			return DelegateTokens{}, fmt.Errorf("%w: delegate_v2_plist_%s", ErrUpstreamService, origin)
		}
		result, dErr := delegateTokens(doc)
		if dErr != nil {
			if errors.Is(dErr, ErrDelegateRejected) {
				curErr := AttachDelegateNACDiagnostics(dErr, len(activeNAC) > 0, input.NACReason, activeSource)
				lastErr = PreferDelegateError(lastErr, curErr)
				if isTerminalNonPartitionDelegateError(curErr) || (needNAC && preferChina == china) || idx+1 >= len(origins) {
					return DelegateTokens{}, lastErr
				}
				continue
			}
			return DelegateTokens{}, dErr
		}
		recordDelegatePartition(&result, china, respHeader.Get("X-Apple-I-Country"), country)
		return result, nil
	}
	if lastErr != nil {
		return DelegateTokens{}, lastErr
	}
	return DelegateTokens{}, &DelegateError{Code: "DELEGATE_HTTP_401"}
}

// IsDelegateActivationTermsError reports whether a LoginDelegates / LoginDelegatesV2
// error indicates pending iCloud/AMS terms or unactivated mobileme status (e.g.
// com.apple.mobileme.status=1, HTTP 409, status 3001, or TermsUpdateNeeded).
func IsDelegateActivationTermsError(err error) bool {
	if err == nil {
		return false
	}
	var de *DelegateError
	if !errors.As(err, &de) || de == nil {
		return false
	}
	code := strings.ToUpper(strings.TrimSpace(de.Code))
	if code == "" {
		return false
	}
	if strings.HasPrefix(code, "DELEGATE_HTTP_409_") ||
		strings.Contains(code, "STATUS_3001") ||
		strings.Contains(code, "3001") ||
		strings.Contains(code, "TERMS") ||
		strings.Contains(code, "MOBILEME_STATUS_1") {
		return true
	}
	return false
}

func delegateRedirectOrigin(host string) string {
	rawHost := strings.ToLower(strings.TrimSpace(host))
	if rawHost == "" || strings.ContainsAny(rawHost, "/:@?#\\ ") {
		return ""
	}
	return nativeOriginFromEndpoint("https://" + rawHost)
}

func delegateFailureCode(status int, body []byte) string {
	return delegateFailureCodeWithHeader(status, nil, body)
}

func delegateFailureCodeWithHeader(status int, hdr http.Header, body []byte) string {
	base := "DELEGATE_HTTP_" + strconv.Itoa(status)
	var doc map[string]any
	if _, err := plist.Unmarshal(body, &doc); err == nil && doc != nil {
		if id := strings.ToUpper(delegateStatusString(doc["ErrorID"])); id != "" && validDelegateCode(base+"_"+id) {
			return base + "_" + id
		}
		if st := strings.ToUpper(delegateStatusString(doc["status"])); st != "" && st != "0" && len(st) <= 24 && validDelegateCode(base+"_STATUS_"+st) {
			return base + "_STATUS_" + st
		}
	}
	if hdr != nil {
		if rc := strings.ToUpper(strings.TrimSpace(hdr.Get("X-Apple-Reason-Code"))); rc != "" && len(rc) <= 24 && validDelegateCode(base+"_REASON_"+rc) {
			return base + "_REASON_" + rc
		}
	}
	return base
}

func delegateAccepted(doc map[string]any) bool {
	if v := doc["ErrorID"]; v != nil && v != "" {
		return false
	}
	switch value := doc["status"].(type) {
	case nil:
		return true
	case int64:
		return value == 0
	case uint64:
		return value == 0
	case json.Number:
		return value == "0"
	case string:
		return value == "0"
	default:
		return false
	}
}

func numericDSID(value any) string {
	var raw string
	switch value := value.(type) {
	case string:
		raw = value
	case json.Number:
		raw = value.String()
	case uint64:
		raw = strconv.FormatUint(value, 10)
	case int64:
		raw = strconv.FormatInt(value, 10)
	}
	if raw == "" || strings.ContainsFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) {
		return ""
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || n == 0 {
		return ""
	}
	return strconv.FormatUint(n, 10)
}

func delegateStatusString(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case json.Number:
		return strings.TrimSpace(v.String())
	default:
		return ""
	}
}

func classifyDelegateReason(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return ""
	}
	switch {
	case strings.Contains(lower, "cannot create another icloud account"),
		strings.Contains(lower, "maximum number of free accounts"):
		return "device_account_limit"
	case strings.Contains(lower, "not an icloud account"):
		return "not_icloud_account"
	case strings.Contains(lower, "verify the identity of this mac"),
		strings.Contains(lower, "validation data"),
		strings.Contains(lower, "invalid_mac_identity"):
		return "invalid_mac_identity"
	case strings.Contains(lower, "server problem is blocking"):
		return "server_blocking_signin"
	case strings.Contains(lower, "terms"):
		return "terms_required"
	case strings.Contains(lower, "unsupported"):
		return "unsupported_device"
	case strings.Contains(lower, "locked"),
		strings.Contains(lower, "disabled"):
		return "account_locked"
	case strings.Contains(lower, "unauthorized"),
		strings.Contains(lower, "authentication"):
		return "auth_rejected"
	default:
		return ""
	}
}

func summarizeDelegateDocDetail(doc map[string]any) string {
	if len(doc) == 0 {
		return ""
	}
	var parts []string
	addKV := func(k, v string) {
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 64 {
			return
		}
		for _, r := range v {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == ':') {
				return
			}
		}
		parts = append(parts, k+"="+v)
	}
	addKV("status", delegateStatusString(doc["status"]))
	addKV("err_id", delegateStatusString(doc["ErrorID"]))
	addKV("reason", classifyDelegateReason(delegateStatusString(doc["description"])))
	if mme := familyObject(familyObject(doc["delegates"])["com.apple.mobileme"]); len(mme) > 0 {
		addKV("mme_status", delegateStatusString(mme["status"]))
		addKV("mme_err", delegateStatusString(mme["ErrorID"]))
		addKV("mme_reason", classifyDelegateReason(delegateStatusString(mme["status-message"])))
	}
	joined := strings.Join(parts, "; ")
	if len(joined) > 220 {
		joined = joined[:220]
	}
	return joined
}

func summarizeDelegateBodyDetail(status int, body []byte) string {
	var doc map[string]any
	if _, err := plist.Unmarshal(body, &doc); err == nil && len(doc) > 0 {
		if d := summarizeDelegateDocDetail(doc); d != "" {
			return fmt.Sprintf("http=%d %s", status, d)
		}
	}
	return fmt.Sprintf("http=%d", status)
}

func delegateTokens(doc map[string]any) (DelegateTokens, error) {
	detail := summarizeDelegateDocDetail(doc)
	if !delegateAccepted(doc) {
		if id := strings.ToUpper(delegateStatusString(doc["ErrorID"])); id != "" && validDelegateCode("DELEGATE_ERR_"+id) {
			return DelegateTokens{}, &DelegateError{Code: "DELEGATE_ERR_" + id, Detail: detail}
		}
		if st := strings.ToUpper(delegateStatusString(doc["status"])); st != "" && st != "0" && len(st) <= 24 && validDelegateCode("DELEGATE_STATUS_"+st) {
			return DelegateTokens{}, &DelegateError{Code: "DELEGATE_STATUS_" + st, Detail: detail}
		}
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_ACCOUNT_REFUSED", Detail: detail}
	}
	mobileme := familyObject(familyObject(doc["delegates"])["com.apple.mobileme"])
	if mobileme == nil || !delegateAccepted(mobileme) {
		if mobileme != nil {
			if st := strings.ToUpper(delegateStatusString(mobileme["status"])); st != "" && st != "0" && len(st) <= 24 && validDelegateCode("DELEGATE_MOBILEME_STATUS_"+st) {
				return DelegateTokens{}, &DelegateError{Code: "DELEGATE_MOBILEME_STATUS_" + st, Detail: detail}
			}
		}
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_MOBILEME_REFUSED", Detail: detail}
	}
	service := familyObject(mobileme["service-data"])
	tokens := familyObject(service["tokens"])
	result := DelegateTokens{MMEAuthToken: familyString(tokens["mmeAuthToken"]), CloudKitToken: familyString(tokens["cloudKitToken"])}
	for _, value := range []any{doc["dsid"], doc["DsPrsId"], familyObject(doc["appleAccountInfo"])["dsPrsID"], service["dsid"]} {
		if result.DSID = numericDSID(value); result.DSID != "" {
			break
		}
	}
	if result.DSID == "" || result.MMEAuthToken == "" {
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_CREDENTIALS_MISSING"}
	}
	result.ServiceDataURLs = quotaEndpoints(doc)
	for key, raw := range result.ServiceDataURLs {
		if u, ok := allowedAppleURL(raw, "apple.com", "icloud.com", "apple.com.cn", "icloud.com.cn"); !ok || strings.Contains(u.Host, "$") {
			delete(result.ServiceDataURLs, key)
		}
	}
	for key, value := range nativeSettingsCache(doc) {
		result.ServiceDataURLs[key] = value
	}
	return result, nil
}

// normalizeDelegateCountry 把 alpha-3(CHN) 归一为 alpha-2(CN)，其余转大写。
func normalizeDelegateCountry(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "CHN" {
		return "CN"
	}
	return code
}

// recordDelegatePartition 把“实际命中的 setup 分区”与“账号国家码”解耦写入会话：
// nativeSetupRegion 只由服务主机决定；nativeCountry 保存真实国家码（响应头优先，其次请求头），
// 仅在 cn 主机且没有任何国家码时才回退为 CN。
func recordDelegatePartition(result *DelegateTokens, china bool, respCountry, reqCountry string) {
	if result.ServiceDataURLs == nil {
		result.ServiceDataURLs = make(map[string]string)
	}
	if china {
		result.ServiceDataURLs["nativeSetupRegion"] = "cn"
	} else {
		result.ServiceDataURLs["nativeSetupRegion"] = "global"
	}
	country := normalizeDelegateCountry(respCountry)
	if !isISO2Country(country) {
		country = normalizeDelegateCountry(reqCountry)
	}
	if !isISO2Country(country) {
		country = ""
	}
	if country == "" && china {
		country = "CN"
	}
	if country != "" {
		result.ServiceDataURLs["nativeCountry"] = country
	}
}
