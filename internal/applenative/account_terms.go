package applenative

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const (
	appleIDSettingsClientApp    = "<com.apple.AppleAccount/1.0 (com.apple.systempreferences.AppleIDSettings/1)>"
	appleIDSettingsCurrentApp   = "com.apple.systempreferences.AppleIDSettings"
	defaultMacClientInfoPrefix  = "<MacBookAir9,1> <Mac OS X;15.1.1;24B91>"
	nativeUpdateAccountUIPath   = "/setup/update_account_ui"
	nativeBasicAuthUpdatePrefix = "/setup/web/basic_auth_update_account/"
	emptyDictXMLPlist           = `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict/></plist>`
)

var (
	ErrNativeTermsPrepareFailed = errors.New("NATIVE_ACCOUNT_TERMS_PREPARE_FAILED")
	ErrNativeTermsAcceptFailed  = errors.New("NATIVE_ACCOUNT_TERMS_ACCEPT_FAILED")
	ErrNativeTermsMismatch      = errors.New("NATIVE_ACCOUNT_TERMS_ACCOUNT_MISMATCH")
)

// NativeAccountTermsInput holds the credentials and per-account device context
// for macOS System Settings dual-terms (iCloud + AMS/Media) preparation and submission.
type NativeAccountTermsInput struct {
	Transport       http.RoundTripper
	Timeout         time.Duration
	Headers         map[string]string
	AppleID         string
	ADSID           string
	PET             string
	FamilyToken     string
	DeviceID        string
	UDID            string
	APSToken        string
	Region          string
	NACValidation   []byte
	NACProductName  string
	NACOSBuild      string
	NACSerialNumber string
}

// NativeAccountTermsPlan captures the parsed hidden form fields, JS configuration,
// setup origin, and cookie jar produced by /setup/update_account_ui.
type NativeAccountTermsPlan struct {
	Origin             string
	AppleID            string
	AuthHeader         string
	SetupToken         string
	TOSVersion         string
	AMSTOSVersion      string
	CountryCode        string
	MacOSTOSVersion    string
	WarrantyTOSVersion string
	CertQualify        string
	CertID             string
	ParentalConsentVer string
	NASQualify         string
	CookieJar          http.CookieJar
}

// NativeAccountTermsResult describes the accepted terms confirmation.
type NativeAccountTermsResult struct {
	Origin        string
	AcceptedTerms string
	Success       bool
}

var (
	htmlInputTagRe          = regexp.MustCompile(`(?is)<input\b[^>]*>`)
	htmlAttrRe              = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	jsKeyValRe              = regexp.MustCompile(`(?i)(?:["']?(authHeader|appleId|nasQualify|tosversion_field|amstosversion_field|countryCode_field|setuptoken_field|macostosversion_field|warrantytosversion_field|certQualify_field|certId_field|parentalConsentversion_field)["']?\s*[:=]\s*)(?:"([^"\\]*(?:\\.[^"\\]*)*)"|'([^'\\]*(?:\\.[^'\\]*)*)')`)
	internalServerErrTrueRe = regexp.MustCompile(`(?i)\binternalservererror\s*[:=]\s*true\b`)
	hex64Re                 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

func replaceClientInfoAppSegment(raw, appSegment string) string {
	trimmed := strings.TrimSpace(normalizeGSAClientInfo(raw))
	if trimmed == "" {
		return defaultMacClientInfoPrefix + " " + appSegment
	}
	parts := providerHardwareInfo.FindStringSubmatch(trimmed)
	if len(parts) == 4 {
		return fmt.Sprintf("<%s> <Mac OS X;%s;%s> %s", parts[1], parts[2], parts[3], appSegment)
	}
	firstClose := strings.IndexByte(trimmed, '>')
	if firstClose > 0 {
		rest := strings.TrimSpace(trimmed[firstClose+1:])
		secondClose := strings.IndexByte(rest, '>')
		if secondClose > 0 {
			prefix := strings.TrimSpace(trimmed[:firstClose+1]) + " " + strings.TrimSpace(rest[:secondClose+1])
			return prefix + " " + appSegment
		}
	}
	return defaultMacClientInfoPrefix + " " + appSegment
}

func applyNACPersonaHeaders(req *http.Request, productName, osBuild, serialNumber, appSegment string) {
	if req == nil {
		return
	}
	model := strings.TrimSpace(productName)
	build := strings.TrimSpace(osBuild)
	serial := strings.ToUpper(strings.TrimSpace(serialNumber))
	if serial != "" {
		req.Header.Set("X-Apple-I-SRL-NO", serial)
	}
	if model == "" {
		return
	}
	osVer := "15.1.1"
	if build == "" {
		build = "24B91"
	} else if strings.EqualFold(build, "22C65") {
		osVer = "13.1"
	} else {
		for _, preset := range devicePresets {
			if preset.Platform == "macos" && strings.EqualFold(preset.HardwareProfile.OSBuild, build) && preset.HardwareProfile.OSVersion != "" {
				osVer = preset.HardwareProfile.OSVersion
				break
			}
		}
	}
	current := strings.TrimSpace(req.Header.Get("X-MMe-Client-Info"))
	if parts := providerHardwareInfo.FindStringSubmatch(current); len(parts) == 4 && strings.EqualFold(parts[1], model) {
		if strings.TrimSpace(osBuild) == "" {
			build = parts[3]
			osVer = parts[2]
		} else if strings.EqualFold(parts[3], build) {
			osVer = parts[2]
		}
	}
	req.Header.Set("X-MMe-Client-Info", fmt.Sprintf("<%s> <Mac OS X;%s;%s> %s", model, osVer, build, appSegment))
}

func deriveNativeTermsUDID(udid, deviceID string, headers map[string]string, appleID string) string {
	if clean := strings.TrimSpace(udid); hex64Re.MatchString(clean) {
		return strings.ToLower(clean)
	}
	if mdLU := strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-MD-LU")); hex64Re.MatchString(mdLU) {
		return strings.ToLower(mdLU)
	}
	seed := strings.TrimSpace(deviceID)
	if seed == "" {
		seed = strings.TrimSpace(lookupFamilyHeader(headers, "X-Mme-Device-Id"))
	}
	if seed == "" {
		seed = strings.ToLower(strings.TrimSpace(appleID))
	} else {
		seed = strings.ToUpper(seed)
	}
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

// preferChinaSetup 判定 setup 请求是否应优先走 .icloud.com.cn。
// 权威分区(region 参数)优先；其次显式 X-Apple-Requested-Partition；国家码仅在二者都缺失时回退。
// CHN/CN 注册国账号可能托管在全球 icloud.com，不能仅凭国家码走贵州分区。
func preferChinaSetup(region string, headers map[string]string) bool {
	switch domain.NormalizeAuthoritativeRegion(region) {
	case "cn":
		return true
	case "global":
		return false
	}
	switch strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-Requested-Partition")) {
	case "1":
		return true
	case "0":
		return false
	}
	country := strings.ToUpper(strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-Country")))
	return country == "CN" || country == "CHN"
}

func nativeTermsOrigins(region string, headers map[string]string) []string {
	if preferChinaSetup(region, headers) {
		return []string{"https://setup.icloud.com.cn", "https://setup.icloud.com"}
	}
	return []string{"https://setup.icloud.com", "https://setup.icloud.com.cn"}
}

func applyNativeAnisetteAndDeviceHeaders(req *http.Request, headers map[string]string, deviceID, clientInfoApp string, china bool) {
	for key, value := range headers {
		if strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "Cookie") || strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Origin") || strings.EqualFold(key, "Referer") {
			continue
		}
		if strings.EqualFold(key, "X-Mme-Client-Info") {
			continue
		}
		req.Header.Set(key, value)
	}
	for _, pair := range [][2]string{
		{"X-Apple-MD", "X-Apple-I-MD"},
		{"X-Apple-MD-M", "X-Apple-I-MD-M"},
		{"X-Apple-MD-RINFO", "X-Apple-I-MD-RINFO"},
	} {
		if value := lookupFamilyHeader(headers, pair[0]); value != "" {
			req.Header.Set(pair[0], value)
		} else if value := lookupFamilyHeader(headers, pair[1]); value != "" {
			req.Header.Set(pair[0], value)
		}
	}
	if devID := strings.TrimSpace(lookupFamilyHeader(headers, "X-Mme-Device-Id")); devID != "" {
		req.Header.Set("X-Mme-Device-Id", devID)
	} else if devID := strings.TrimSpace(deviceID); devID != "" {
		req.Header.Set("X-Mme-Device-Id", devID)
	}
	rawClientInfo := lookupFamilyHeader(headers, "X-Mme-Client-Info")
	req.Header.Set("X-MMe-Client-Info", replaceClientInfoAppSegment(rawClientInfo, clientInfoApp))
	req.Header.Set("Accept-Encoding", "gzip")
	if china {
		req.Header.Set("X-Apple-Requested-Partition", "1")
		req.Header.Set("X-MMe-Country", "CN")
		req.Header.Set("X-MMe-Language", "zh-CN")
		if req.Header.Get("X-Apple-I-Locale") == "" {
			req.Header.Set("X-Apple-I-Locale", "zh_CN")
		}
		if req.Header.Get("Accept-Language") == "" {
			req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		}
	} else {
		req.Header.Del("X-Apple-Requested-Partition")
		country := strings.ToUpper(strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-Country")))
		if country == "" {
			country = strings.ToUpper(strings.TrimSpace(lookupFamilyHeader(headers, "X-MMe-Country")))
		}
		// 全球分区保留账号真实国家码（含 CN/CHN 注册国），仅不再带贵州分区头。
		if country == "CHN" {
			country = "CN"
		}
		if isISO2Country(country) {
			req.Header.Set("X-MMe-Country", country)
		}
		_, defaultLang, defaultLocale, _, _ := CountryLocaleDefaults(country)
		if req.Header.Get("X-MMe-Language") == "" {
			if lang := primaryLanguage(lookupFamilyHeader(headers, "Accept-Language")); lang != "" {
				req.Header.Set("X-MMe-Language", lang)
			} else {
				req.Header.Set("X-MMe-Language", defaultLang)
			}
		}
		if req.Header.Get("X-Apple-I-Locale") == "" {
			if loc := strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-Locale")); loc != "" {
				req.Header.Set("X-Apple-I-Locale", loc)
			} else {
				req.Header.Set("X-Apple-I-Locale", defaultLocale)
			}
		}
		if req.Header.Get("Accept-Language") == "" {
			req.Header.Set("Accept-Language", acceptLanguageHeader(req.Header.Get("X-MMe-Language"), defaultLang))
		}
	}
}

func readBoundedMaybeGzip(resp *http.Response, maxBytes int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		clear(raw)
		return nil, ErrUpstreamService
	}
	if len(raw) > 0 && strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		defer clear(raw)
		return decodeBoundedGzip(raw, maxBytes)
	}
	return raw, nil
}

func decodeBoundedGzip(raw []byte, maxBytes int64) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, ErrUpstreamService
	}
	defer gz.Close()
	decoded, err := io.ReadAll(io.LimitReader(gz, maxBytes+1))
	if err != nil || int64(len(decoded)) > maxBytes {
		clear(decoded)
		return nil, ErrUpstreamService
	}
	return decoded, nil
}

func parseNativeAccountTermsHTML(htmlBody []byte, origin, expectedAppleID string) (*NativeAccountTermsPlan, error) {
	text := string(htmlBody)
	if internalServerErrTrueRe.MatchString(text) {
		return nil, fmt.Errorf("%w: internal_server_error", ErrNativeTermsPrepareFailed)
	}

	fields := make(map[string]string, 16)
	for _, tag := range htmlInputTagRe.FindAllString(text, -1) {
		var nameAttr, idAttr, valAttr string
		for _, m := range htmlAttrRe.FindAllStringSubmatch(tag, -1) {
			attrName := strings.ToLower(m[1])
			attrVal := m[2]
			if attrVal == "" && m[3] != "" {
				attrVal = m[3]
			} else if attrVal == "" && m[4] != "" {
				attrVal = m[4]
			}
			attrVal = strings.TrimSpace(html.UnescapeString(attrVal))
			switch attrName {
			case "name":
				nameAttr = attrVal
			case "id":
				idAttr = attrVal
			case "value":
				valAttr = attrVal
			}
		}
		if nameAttr != "" && valAttr != "" {
			if _, exists := fields[strings.ToLower(nameAttr)]; !exists {
				fields[strings.ToLower(nameAttr)] = valAttr
			}
		}
		if idAttr != "" && valAttr != "" {
			if _, exists := fields[strings.ToLower(idAttr)]; !exists {
				fields[strings.ToLower(idAttr)] = valAttr
			}
		}
	}

	for _, m := range jsKeyValRe.FindAllStringSubmatch(text, -1) {
		key := strings.ToLower(strings.TrimSpace(m[1]))
		val := m[2]
		if val == "" {
			val = m[3]
		}
		val = strings.TrimSpace(html.UnescapeString(strings.ReplaceAll(val, `\"`, `"`)))
		if val != "" {
			if _, exists := fields[key]; !exists {
				fields[key] = val
			}
		}
	}

	getField := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(fields[strings.ToLower(k)]); v != "" {
				return v
			}
		}
		return ""
	}

	parsedAppleID := getField("appleid", "appleid_field", "apple_id")
	if parsedAppleID != "" && !strings.EqualFold(parsedAppleID, strings.TrimSpace(expectedAppleID)) {
		return nil, fmt.Errorf("%w: unexpected appleId", ErrNativeTermsMismatch)
	}

	plan := &NativeAccountTermsPlan{
		Origin:             origin,
		AppleID:            strings.TrimSpace(expectedAppleID),
		AuthHeader:         getField("authheader"),
		SetupToken:         getField("setuptoken_field", "mobileme-setup-token"),
		TOSVersion:         getField("tosversion_field", "tos-version"),
		AMSTOSVersion:      getField("amstosversion_field", "ams-tos-version"),
		CountryCode:        getField("countrycode_field", "country-code"),
		MacOSTOSVersion:    getField("macostosversion_field", "macos-tos-version"),
		WarrantyTOSVersion: getField("warrantytosversion_field", "warranty-tos-version"),
		CertQualify:        getField("certqualify_field", "cert-qualify"),
		CertID:             getField("certid_field", "cert-id"),
		ParentalConsentVer: getField("parentalconsentversion_field", "parental-consent-version"),
		NASQualify:         getField("nasqualify"),
	}
	if plan.AuthHeader != "" && !strings.HasPrefix(plan.AuthHeader, "Basic ") {
		plan.AuthHeader = ""
	}
	if plan.SetupToken == "" && plan.AuthHeader == "" {
		return nil, fmt.Errorf("%w: missing setup token and authHeader", ErrNativeTermsPrepareFailed)
	}
	return plan, nil
}

// PrepareNativeAccountTerms requests macOS System Settings' /setup/update_account_ui
// using an isolated CookieJar + HTTP/1.1 client and parses hidden form fields and JS config.
func PrepareNativeAccountTerms(ctx context.Context, input NativeAccountTermsInput) (*NativeAccountTermsPlan, error) {
	appleID := strings.TrimSpace(input.AppleID)
	adsid := strings.TrimSpace(input.ADSID)
	pet := strings.TrimSpace(input.PET)
	if appleID == "" || adsid == "" || pet == "" {
		return nil, fmt.Errorf("%w: credentials_missing", ErrNativeTermsPrepareFailed)
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, ErrUpstreamService
	}
	client := nativeHTTPClient(ForceHTTP1Transport(input.Transport, false), input.Timeout, false)
	client.Jar = jar
	defer closeIdleIfUnpooled(client, input.Transport)

	origins := nativeTermsOrigins(input.Region, input.Headers)
	tried := make(map[string]bool, 4)
	var lastErr error

	for idx := 0; idx < len(origins) && len(tried) < 4; idx++ {
		origin := origins[idx]
		if tried[origin] {
			continue
		}
		tried[origin] = true
		china := strings.HasSuffix(origin, ".icloud.com.cn")

		resp, err := doNativeWithTransientRetry(ctx, client, true, func() (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, origin+nativeUpdateAccountUIPath, strings.NewReader(emptyDictXMLPlist))
			if reqErr != nil {
				return nil, reqErr
			}
			applyNativeAnisetteAndDeviceHeaders(req, input.Headers, input.DeviceID, appleIDSettingsClientApp, china)
			req.Header.Set("User-Agent", nativeMailUserAgent(input.Headers))
			req.Header.Set("Content-Type", "text/plist")
			req.Header.Set("X-Apple-ADSID", adsid)
			req.Header.Set("X-MMe-LoggedIn-AppleID", appleID)
			req.Header.Set("X-Apple-I-Current-Application", appleIDSettingsCurrentApp)
			if familyToken := strings.TrimSpace(input.FamilyToken); familyToken != "" {
				gsToken := base64.StdEncoding.EncodeToString([]byte(adsid + ":" + familyToken))
				req.Header.Set("X-Apple-GS-Token", gsToken)
			}
			req.SetBasicAuth(appleID, pet)
			return req, nil
		})
		if err != nil {
			if errors.Is(err, errNativeRequestBuild) {
				return nil, ErrUpstreamService
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("%w: prepare_net", ErrUpstreamService)
			continue
		}
		statusCode := resp.StatusCode
		respHeader := resp.Header.Clone()
		if statusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return nil, retryError(ErrRateLimited, respHeader)
		}
		body, readErr := readBoundedMaybeGzip(resp, 4<<20)
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}

		hasRedirect := false
		if next := delegateRedirectOrigin(respHeader.Get("X-Apple-MMe-Host")); next != "" && !tried[next] {
			origins = slices.Insert(origins, idx+1, next)
			hasRedirect = true
		} else if statusCode == http.StatusMovedPermanently || statusCode == http.StatusFound || statusCode == http.StatusSeeOther || statusCode == http.StatusTemporaryRedirect || statusCode == 330 {
			if loc := strings.TrimSpace(respHeader.Get("Location")); loc != "" {
				if nextOrigin := nativeOriginFromEndpoint(loc); nextOrigin != "" && !tried[nextOrigin] {
					origins = slices.Insert(origins, idx+1, nextOrigin)
					hasRedirect = true
				}
			}
		}
		if statusCode/100 == 5 {
			clear(body)
			lastErr = fmt.Errorf("%w: prepare_http_%d", ErrUpstreamService, statusCode)
			continue
		}
		if statusCode != http.StatusOK {
			probeErr := &DelegateError{
				Code:   delegateFailureCodeWithHeader(statusCode, respHeader, body),
				Detail: summarizeDelegateBodyDetail(statusCode, body),
			}
			clear(body)
			lastErr = fmt.Errorf("%w: prepare_http_%d", ErrNativeTermsPrepareFailed, statusCode)
			if isTerminalNonPartitionDelegateError(probeErr) {
				return nil, lastErr
			}
			ambiguousPartitionStatus := idx == 0 && len(origins) > 1 &&
				(statusCode == http.StatusForbidden || statusCode == http.StatusConflict) &&
				delegateErrorPriority(probeErr) <= 2 &&
				DelegateUpstreamReason(probeErr) == ""
			if hasRedirect || ambiguousPartitionStatus || statusCode == http.StatusUnauthorized || statusCode == 330 || statusCode == http.StatusFound || statusCode == http.StatusMovedPermanently || statusCode == http.StatusTemporaryRedirect {
				continue
			}
			return nil, lastErr
		}

		plan, parseErr := parseNativeAccountTermsHTML(body, origin, appleID)
		clear(body)
		if parseErr != nil {
			if errors.Is(parseErr, ErrNativeTermsMismatch) {
				return nil, parseErr
			}
			return &NativeAccountTermsPlan{Origin: origin, CookieJar: jar}, parseErr
		}
		plan.CookieJar = jar
		return plan, nil
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrNativeTermsPrepareFailed
}

// AcceptNativeAccountTerms submits a single macOS basic_auth_update_account
// form using the CookieJar and parsed fields from PrepareNativeAccountTerms.
func AcceptNativeAccountTerms(ctx context.Context, plan *NativeAccountTermsPlan, input NativeAccountTermsInput) (NativeAccountTermsResult, error) {
	if plan == nil {
		return NativeAccountTermsResult{}, fmt.Errorf("%w: nil_plan", ErrNativeTermsAcceptFailed)
	}
	appleID := strings.TrimSpace(input.AppleID)
	if appleID == "" {
		appleID = strings.TrimSpace(plan.AppleID)
	}
	if appleID == "" {
		return NativeAccountTermsResult{}, fmt.Errorf("%w: missing_apple_id", ErrNativeTermsAcceptFailed)
	}
	origin := nativeOriginFromEndpoint(plan.Origin)
	if origin == "" {
		return NativeAccountTermsResult{}, fmt.Errorf("%w: invalid_origin", ErrNativeTermsAcceptFailed)
	}

	udid := deriveNativeTermsUDID(input.UDID, input.DeviceID, input.Headers, appleID)
	endpoint := origin + nativeBasicAuthUpdatePrefix + url.PathEscape(appleID) + "/" + udid

	form := url.Values{}
	form.Set("udid", udid)
	if apsToken := strings.TrimSpace(input.APSToken); apsToken != "" {
		form.Set("aps-token", apsToken)
	}
	if plan.SetupToken != "" {
		form.Set("mobileme-setup-token", plan.SetupToken)
	}
	if plan.TOSVersion != "" {
		form.Set("tos-version", plan.TOSVersion)
	}
	if plan.AMSTOSVersion != "" {
		form.Set("ams-tos-version", plan.AMSTOSVersion)
	}
	if plan.CountryCode != "" {
		form.Set("country-code", plan.CountryCode)
	}
	if plan.MacOSTOSVersion != "" {
		form.Set("macos-tos-version", plan.MacOSTOSVersion)
	}
	if plan.WarrantyTOSVersion != "" {
		form.Set("warranty-tos-version", plan.WarrantyTOSVersion)
	}
	if plan.CertQualify != "" {
		form.Set("cert-qualify", plan.CertQualify)
	}
	if plan.CertID != "" {
		form.Set("cert-id", plan.CertID)
	}
	if plan.ParentalConsentVer != "" {
		form.Set("parental-consent-version", plan.ParentalConsentVer)
	}

	jar := plan.CookieJar
	if jar == nil {
		var err error
		jar, err = cookiejar.New(nil)
		if err != nil {
			return NativeAccountTermsResult{}, ErrUpstreamService
		}
	}
	client := nativeHTTPClient(ForceHTTP1Transport(input.Transport, false), input.Timeout, false)
	client.Jar = jar
	defer closeIdleIfUnpooled(client, input.Transport)

	encodedForm := form.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(encodedForm))
	if err != nil {
		return NativeAccountTermsResult{}, ErrUpstreamService
	}
	china := strings.HasSuffix(origin, ".icloud.com.cn")
	applyNativeAnisetteAndDeviceHeaders(req, input.Headers, input.DeviceID, appleIDSettingsClientApp, china)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+nativeUpdateAccountUIPath)
	req.Header.Set("User-Agent", nativeMailUserAgent(input.Headers))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Apple-I-Current-Application", appleIDSettingsCurrentApp)
	if adsid := strings.TrimSpace(input.ADSID); adsid != "" {
		req.Header.Set("X-Apple-ADSID", adsid)
	}
	req.Header.Set("X-MMe-LoggedIn-AppleID", appleID)

	switch {
	case strings.HasPrefix(plan.AuthHeader, "Basic "):
		req.Header.Set("Authorization", plan.AuthHeader)
	case plan.SetupToken != "":
		req.SetBasicAuth(appleID, plan.SetupToken)
	case strings.TrimSpace(input.PET) != "":
		req.SetBasicAuth(appleID, strings.TrimSpace(input.PET))
	default:
		return NativeAccountTermsResult{}, fmt.Errorf("%w: missing_auth", ErrNativeTermsAcceptFailed)
	}

	if strings.TrimSpace(plan.NASQualify) != "" {
		req.Header.Set("X-Mme-Nas-Qualify", strings.TrimSpace(plan.NASQualify))
	} else if len(input.NACValidation) > 0 {
		req.Header.Set("X-Mme-Nas-Qualify", base64.StdEncoding.EncodeToString(input.NACValidation))
		applyNACPersonaHeaders(req, input.NACProductName, input.NACOSBuild, input.NACSerialNumber, appleIDSettingsClientApp)
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return NativeAccountTermsResult{}, ctx.Err()
		}
		return NativeAccountTermsResult{}, fmt.Errorf("%w: accept_net", ErrUpstreamService)
	}
	statusCode := resp.StatusCode
	respHeader := resp.Header.Clone()
	if statusCode == http.StatusTooManyRequests {
		resp.Body.Close()
		return NativeAccountTermsResult{}, retryError(ErrRateLimited, respHeader)
	}
	body, readErr := readBoundedMaybeGzip(resp, 1<<20)
	resp.Body.Close()
	if readErr != nil {
		return NativeAccountTermsResult{}, readErr
	}
	defer clear(body)

	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return NativeAccountTermsResult{}, fmt.Errorf("%w: accept_http_%d", ErrNativeTermsAcceptFailed, statusCode)
	}

	acceptedHeader := strings.TrimSpace(respHeader.Get("X-Apple-I-Accepted-Terms"))
	trimmed := bytes.TrimSpace(body)
	if statusCode == http.StatusNoContent || len(trimmed) == 0 {
		return NativeAccountTermsResult{
			Origin:        origin,
			AcceptedTerms: acceptedHeader,
			Success:       true,
		}, nil
	}
	var payload struct {
		Success *bool `json:"success"`
	}
	if err := json.Unmarshal(trimmed, &payload); err == nil {
		if payload.Success != nil && !*payload.Success {
			return NativeAccountTermsResult{}, fmt.Errorf("%w: accept_unconfirmed", ErrNativeTermsAcceptFailed)
		}
		if (payload.Success != nil && *payload.Success) || acceptedHeader != "" {
			return NativeAccountTermsResult{
				Origin:        origin,
				AcceptedTerms: acceptedHeader,
				Success:       true,
			}, nil
		}
		return NativeAccountTermsResult{}, fmt.Errorf("%w: accept_unconfirmed", ErrNativeTermsAcceptFailed)
	}
	// 非 JSON 的 2xx 确认页（如 HTML 回执）不做盲目报错，交由上层复查状态收敛。
	return NativeAccountTermsResult{
		Origin:        origin,
		AcceptedTerms: acceptedHeader,
		Success:       true,
	}, nil
}
