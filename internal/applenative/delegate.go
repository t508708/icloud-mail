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
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
	RefreshHeaders        func(context.Context) (map[string]string, error)
	RefreshNAC            func(context.Context) ([]byte, error)
	RefreshNACAttestation func(context.Context) (*SidecarNACAttestation, error)
	CookieJar             http.CookieJar
}

var ErrDelegateRejected = errors.New("NATIVE_DELEGATE_REJECTED")

type DelegateError struct {
	Code            string
	Detail          string
	UpstreamReason  string
	UpstreamMessage string
	AttemptedOrigin string
	HasNAC          *bool
	NACReason       string
	NACSource       string
}

func (e *DelegateError) Error() string { return e.Code }
func (e *DelegateError) Unwrap() error { return ErrDelegateRejected }

var (
	delegateHTMLTagRe     = regexp.MustCompile(`<[^>]*>`)
	delegateEmailRe       = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	delegateAuthSchemeRe  = regexp.MustCompile(`(?i)\b(bearer|basic|scnt|x-apple-id-session-id)\s+[^\s;,"']+`)
	delegateSensitiveKVRe = regexp.MustCompile(`(?i)(^|[\s;,{(\[&])(["']?[a-z0-9_.\-]*(?:password|passwd|pwd|token|pet|cookie|authorization|secret|dsid|adsid|altdsid|scnt|sessionkey|session_id|gsid)[a-z0-9_.\-]*["']?)(\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"?|'(?:\\.|[^'\\])*'?|[^\s;,}\])"']+)`)
	delegateJWTRe         = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{6,}\b`)
	delegateHighEntropyRe = regexp.MustCompile(`[A-Za-z0-9+/_=-]{28,}`)
	delegateMultiSpaceRe  = regexp.MustCompile(`\s+`)
)

func sanitizeAppleErrorSnippet(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = delegateHTMLTagRe.ReplaceAllString(s, " ")
	s = strings.NewReplacer("<", " ", ">", " ").Replace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = delegateJWTRe.ReplaceAllString(s, "[redacted]")
	s = delegateEmailRe.ReplaceAllString(s, "[redacted-email]")
	s = delegateAuthSchemeRe.ReplaceAllString(s, "${1} [redacted]")
	s = delegateSensitiveKVRe.ReplaceAllString(s, "${1}${2}${3}[redacted]")
	s = delegateHighEntropyRe.ReplaceAllStringFunc(s, func(tok string) string {
		if strings.HasPrefix(tok, "DELEGATE_") || strings.HasPrefix(tok, "ICLOUD_") {
			return tok
		}
		hasDigit, hasUpper, hasLower := false, false, false
		for _, r := range tok {
			switch {
			case r >= '0' && r <= '9':
				hasDigit = true
			case r >= 'A' && r <= 'Z':
				hasUpper = true
			case r >= 'a' && r <= 'z':
				hasLower = true
			}
		}
		if hasDigit && (hasUpper || hasLower) {
			return "[redacted]"
		}
		if len(tok) >= 48 && hasUpper && hasLower {
			return "[redacted]"
		}
		return tok
	})
	s = strings.TrimSpace(delegateMultiSpaceRe.ReplaceAllString(s, " "))
	if s == "" {
		return ""
	}
	const maxBytes = 180
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "..."
}

func sanitizeAttemptedOrigin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	candidate := trimmed
	if !strings.Contains(candidate, "://") {
		candidate = "https://" + candidate
	}
	u, ok := allowedAppleURL(candidate, "apple.com", "icloud.com", "apple.com.cn", "icloud.com.cn")
	if !ok || u == nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.Contains(host, "$") {
		return ""
	}
	return host
}

// DelegateUpstreamMessage returns a bounded, redacted summary of Apple's raw error text when available.
func DelegateUpstreamMessage(err error) string {
	var de *DelegateError
	if !errors.As(err, &de) || de == nil {
		return ""
	}
	return sanitizeAppleErrorSnippet(de.UpstreamMessage)
}

// DelegateAttemptedOrigin returns the validated Apple setup host hit by the rejected request.
func DelegateAttemptedOrigin(err error) string {
	var de *DelegateError
	if !errors.As(err, &de) || de == nil {
		return ""
	}
	return sanitizeAttemptedOrigin(de.AttemptedOrigin)
}

// DelegatePartitionMismatchHint reports whether Apple's rejection signals a region/partition mismatch.
func DelegatePartitionMismatchHint(err error) bool {
	code := DelegateDiagnosticCode(err)
	if IsInvalidMacIdentityDelegateError(err) ||
		IsNACRefreshFailedDelegateError(err) ||
		strings.Contains(code, "ICLOUD_UNSUPPORTED_DEVICE") {
		return false
	}
	for _, suffix := range []string{
		"_DEVICE_ACCOUNT_LIMIT",
		"_NOT_ICLOUD_ACCOUNT",
		"_NOT_ACTIVATED",
		"_ACCOUNT_LOCKED",
		"_ACCOUNT_DISABLED",
		"_TERMS_REQUIRED",
		"_TERMS_UPDATE_NEEDED",
		"_ICLOUD_UNSUPPORTED_DEVICE",
		"_UNSUPPORTED_DEVICE",
	} {
		if strings.HasSuffix(code, suffix) {
			return false
		}
	}
	reason := DelegateUpstreamReason(err)
	if reason == "wrong_partition" {
		return true
	}
	if reason != "" {
		return false
	}
	if strings.Contains(code, "PARTITION") || strings.Contains(code, "WRONG_REGION") {
		return true
	}
	msg := DelegateUpstreamMessage(err)
	if msg == "" {
		return false
	}
	msgReason := classifyDelegateReason(msg)
	if msgReason == "wrong_partition" {
		return true
	}
	if msgReason != "" {
		return false
	}
	// Only treat regional/China-mainland references as a partition mismatch when
	// the request actually hit a non-CN host and no specific business reason matched.
	origin := DelegateAttemptedOrigin(err)
	lower := strings.ToLower(msg)
	if origin != "" && !strings.HasSuffix(origin, ".icloud.com.cn") {
		if strings.Contains(lower, "icloud.com.cn") ||
			strings.Contains(lower, "gcbd") ||
			strings.Contains(lower, "guizhou") ||
			strings.Contains(lower, "china mainland") ||
			strings.Contains(lower, "chinese mainland") ||
			strings.Contains(msg, "云上贵州") {
			return true
		}
	}
	return false
}

// IsAccountUnactivatedDelegateError reports whether the rejection indicates an unactivated iCloud account.
func IsAccountUnactivatedDelegateError(err error) bool {
	switch DelegateUpstreamReason(err) {
	case "not_icloud_account", "not_activated", "mail_not_activated":
		return true
	}
	code := DelegateDiagnosticCode(err)
	switch code {
	case "DELEGATE_HTTP_409_NOT_ACTIVATED", "DELEGATE_ERR_NOT_ACTIVATED",
		"DELEGATE_HTTP_409_NOT_ICLOUD_ACCOUNT", "DELEGATE_ERR_NOT_ICLOUD_ACCOUNT",
		"DELEGATE_HTTP_409_STATUS_3001", "DELEGATE_STATUS_3001":
		return true
	}
	return strings.HasSuffix(code, "_NOT_ACTIVATED") || strings.HasSuffix(code, "_NOT_ICLOUD_ACCOUNT")
}

func classifyDelegateErrorID(id string) string {
	switch strings.ToUpper(strings.TrimSpace(id)) {
	case "ICLOUD_UNSUPPORTED_DEVICE", "UNSUPPORTED_DEVICE":
		return "unsupported_device"
	case "DEVICE_ACCOUNT_LIMIT":
		return "device_account_limit"
	case "NOT_ICLOUD_ACCOUNT":
		return "not_icloud_account"
	case "NOT_ACTIVATED":
		return "not_activated"
	case "MAIL_NOT_ACTIVATED":
		return "mail_not_activated"
	case "ACCOUNT_LOCKED", "ACCOUNT_DISABLED":
		return "account_locked"
	case "TERMS_REQUIRED", "TERMS_UPDATE_NEEDED":
		return "terms_required"
	case "INVALID_MAC_IDENTITY", "3005":
		return "invalid_mac_identity"
	case "WRONG_PARTITION", "WRONG_REGION":
		return "wrong_partition"
	default:
		return ""
	}
}

// DelegateUpstreamReason returns Apple's classified reason independently of NAC status.
func DelegateUpstreamReason(err error) string {
	var de *DelegateError
	if !errors.As(err, &de) || de == nil {
		return ""
	}
	if reason := sanitizeNACToken(de.UpstreamReason); reason != "" {
		return reason
	}
	var errIDReason string
	for _, part := range strings.FieldsFunc(de.Detail, func(r rune) bool { return r == ';' || r == ' ' }) {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		if (key == "reason" || key == "mme_reason") && sanitizeNACToken(value) != "" {
			return value
		}
		if errIDReason == "" && (key == "mme_err" || key == "err_id") {
			errIDReason = classifyDelegateErrorID(value)
		}
	}
	return errIDReason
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

func isAmbiguousMobileMeStatus1(err error) bool {
	code := DelegateDiagnosticCode(err)
	if code != "DELEGATE_MOBILEME_STATUS_1" {
		return false
	}
	reason := DelegateUpstreamReason(err)
	return reason == "" || reason == "wrong_partition"
}

func isTerminalNonPartitionDelegateError(err error) bool {
	code := DelegateDiagnosticCode(err)
	if code == "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" ||
		code == "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" ||
		code == "DELEGATE_HTTP_409_NOT_ACTIVATED" ||
		code == "DELEGATE_ERR_NOT_ACTIVATED" ||
		code == "DELEGATE_HTTP_409_NOT_ICLOUD_ACCOUNT" ||
		code == "DELEGATE_ERR_NOT_ICLOUD_ACCOUNT" ||
		IsInvalidMacIdentityDelegateError(err) ||
		IsNACRefreshFailedDelegateError(err) {
		return true
	}
	for _, suffix := range []string{
		"_DEVICE_ACCOUNT_LIMIT",
		"_NOT_ICLOUD_ACCOUNT",
		"_NOT_ACTIVATED",
		"_ACCOUNT_LOCKED",
		"_ACCOUNT_DISABLED",
		"_TERMS_REQUIRED",
		"_TERMS_UPDATE_NEEDED",
		"_ICLOUD_UNSUPPORTED_DEVICE",
		"_UNSUPPORTED_DEVICE",
	} {
		if strings.HasSuffix(code, suffix) {
			return true
		}
	}
	switch DelegateUpstreamReason(err) {
	case "device_account_limit", "not_icloud_account", "not_activated", "mail_not_activated", "account_locked", "terms_required", "unsupported_device", "invalid_mac_identity", "server_blocking_signin":
		return true
	}
	if DelegatePartitionMismatchHint(err) {
		return false
	}
	return IsDelegateActivationTermsError(err) && !isAmbiguousMobileMeStatus1(err)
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
	case code == "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" || code == "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" || code == "DELEGATE_MOBILEME_ERR_ICLOUD_UNSUPPORTED_DEVICE":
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
	case strings.HasPrefix(code, "DELEGATE_ERR_") || strings.HasPrefix(code, "DELEGATE_MOBILEME_ERR_"):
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
	if prevPrio > 0 && nextPrio > 0 && DelegatePartitionMismatchHint(previous) && !DelegatePartitionMismatchHint(next) {
		nextUpReason := DelegateUpstreamReason(next)
		// When the first hop failed only because of a wrong partition and the
		// cross-partition hop returned a concrete non-partition business rejection
		// (by classified reason or terminal diagnostic code, even at equal/lower
		// HTTP status priority such as 403 account_locked), always prefer the
		// authoritative partition's rejection.
		if (nextUpReason != "" && nextUpReason != "wrong_partition") || isTerminalNonPartitionDelegateError(next) {
			return next
		}
	}
	if prevPrio > 0 && prevPrio >= nextPrio {
		if prevPrio == nextPrio {
			prevUnproven := IsUnprovenInvalidMacIdentityDelegateError(previous)
			nextUnproven := IsUnprovenInvalidMacIdentityDelegateError(next)
			if !prevUnproven && nextUnproven {
				return next
			}
			if prevUnproven && !nextUnproven {
				return previous
			}
			_, prevNACReason, _ := DelegateNACDiagnostics(previous)
			_, nextNACReason, _ := DelegateNACDiagnostics(next)
			prevSpecificNAC := prevNACReason != "" && prevNACReason != "nac_unavailable"
			nextSpecificNAC := nextNACReason != "" && nextNACReason != "nac_unavailable"
			if prevUnproven && nextUnproven {
				if !prevSpecificNAC && nextSpecificNAC {
					return next
				}
				if prevSpecificNAC && !nextSpecificNAC {
					return previous
				}
			}
			if IsOABSConfigNACReason(prevNACReason) && !IsOABSConfigNACReason(nextNACReason) {
				return previous
			}
			if !IsOABSConfigNACReason(prevNACReason) && IsOABSConfigNACReason(nextNACReason) {
				return next
			}
			prevUpReason := DelegateUpstreamReason(previous)
			nextUpReason := DelegateUpstreamReason(next)
			if prevUpReason == "" && nextUpReason != "" {
				return next
			}
			if prevUpReason == nextUpReason && DelegateUpstreamMessage(previous) == "" && DelegateUpstreamMessage(next) != "" {
				return next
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

type delegateAttemptState struct {
	origin       string
	china        bool
	headers      map[string]string
	nac          []byte
	model        string
	osBuild      string
	serial       string
	platformUUID string
}

type delegateModeSpec struct {
	errPrefix             string
	transport             http.RoundTripper
	timeout               time.Duration
	forceHTTP1            bool
	cookieJar             http.CookieJar
	headers               map[string]string
	refreshHeaders        func(context.Context) (map[string]string, error)
	email                 string
	altDSID               string
	pet                   string
	region                string
	preferredOrigin       string
	country               string
	nacValidation         []byte
	nacProductName        string
	nacOSBuild            string
	nacSerialNumber       string
	nacPlatformUUID       string
	nacReason             string
	nacSource             string
	refreshNAC            func(context.Context) ([]byte, error)
	refreshNACAttestation func(context.Context) (*SidecarNACAttestation, error)
	buildRequest          func(ctx context.Context, st delegateAttemptState) (*http.Request, []byte, error)
}

func loginDelegates(ctx context.Context, spec delegateModeSpec) (DelegateTokens, error) {
	if spec.email == "" || spec.altDSID == "" || spec.pet == "" {
		return DelegateTokens{}, &DelegateError{Code: "DELEGATE_CREDENTIALS_MISSING"}
	}
	preferChina := preferChinaSetup(spec.region, spec.headers)
	origins := delegateSetupOrigins(preferChina, spec.preferredOrigin)

	rt := spec.transport
	if spec.forceHTTP1 {
		rt = ForceHTTP1Transport(rt, false)
	}
	client := nativeHTTPClient(rt, spec.timeout, false)
	if spec.cookieJar != nil {
		client.Jar = spec.cookieJar
	}
	defer closeIdleIfUnpooled(client, spec.transport)

	needNAC := len(spec.nacValidation) > 0
	activeHeaders := spec.headers
	activeNAC := spec.nacValidation
	activeModel := spec.nacProductName
	activeOSBuild := spec.nacOSBuild
	activeSerial := spec.nacSerialNumber
	activeSource := spec.nacSource
	activePlatformUUID := strings.TrimSpace(spec.nacPlatformUUID)
	alignPlatformUUID := activePlatformUUID != ""

	var lastErr error
	tried := map[string]bool{}
	for idx := 0; idx < len(origins) && len(tried) < 3; idx++ {
		origin := origins[idx]
		if tried[origin] {
			continue
		}
		tried[origin] = true
		if idx > 0 && spec.refreshHeaders != nil {
			freshHeaders, hErr := spec.refreshHeaders(ctx)
			if hErr != nil {
				if ctx.Err() != nil {
					return DelegateTokens{}, ctx.Err()
				}
				return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: %s_anisette_refresh_failed", ErrUpstreamService, spec.errPrefix))
			}
			if len(freshHeaders) > 0 {
				activeHeaders = mergeFreshAnisetteIntoHeaders(spec.headers, freshHeaders)
			}
		}
		if idx > 0 && needNAC {
			activeNAC = nil
			if spec.refreshNACAttestation != nil {
				att, nErr := spec.refreshNACAttestation(ctx)
				if nErr != nil || att == nil || len(att.Validation) == 0 {
					if errors.Is(nErr, ErrNativeTermsMismatch) {
						return DelegateTokens{}, nErr
					}
					if ctx.Err() != nil {
						return DelegateTokens{}, ctx.Err()
					}
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: %s_nac_refresh_failed", ErrUpstreamService, spec.errPrefix))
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
				if spec.refreshNAC == nil {
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: %s_nac_refresh_unavailable", ErrUpstreamService, spec.errPrefix))
				}
				freshNAC, nErr := spec.refreshNAC(ctx)
				if nErr != nil || len(freshNAC) == 0 {
					if ctx.Err() != nil {
						return DelegateTokens{}, ctx.Err()
					}
					return DelegateTokens{}, PreferDelegateError(lastErr, fmt.Errorf("%w: %s_nac_refresh_failed", ErrUpstreamService, spec.errPrefix))
				}
				activeNAC = freshNAC
			}
		}
		china := strings.HasSuffix(origin, ".icloud.com.cn")

		req, secretBuf, err := spec.buildRequest(ctx, delegateAttemptState{
			origin:       origin,
			china:        china,
			headers:      activeHeaders,
			nac:          activeNAC,
			model:        activeModel,
			osBuild:      activeOSBuild,
			serial:       activeSerial,
			platformUUID: activePlatformUUID,
		})
		if err != nil {
			clear(secretBuf)
			return DelegateTokens{}, err
		}

		resp, err := client.Do(req)
		clear(secretBuf)
		if err != nil {
			if ctx.Err() != nil {
				return DelegateTokens{}, ctx.Err()
			}
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: %s_net_%s", ErrUpstreamService, spec.errPrefix, origin))
			continue
		}
		statusCode := resp.StatusCode
		respHeader := resp.Header.Clone()
		if statusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return DelegateTokens{}, retryError(ErrRateLimited, respHeader)
		}
		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
		resp.Body.Close()
		if readErr != nil || int64(len(rawBody)) > 4<<20 {
			clear(rawBody)
			return DelegateTokens{}, fmt.Errorf("%w: %s_read_%d", ErrUpstreamService, spec.errPrefix, statusCode)
		}
		body := rawBody
		if len(rawBody) > 0 && strings.EqualFold(respHeader.Get("Content-Encoding"), "gzip") {
			decoded, gzErr := decodeBoundedGzip(rawBody, 4<<20)
			clear(rawBody)
			if gzErr != nil {
				return DelegateTokens{}, fmt.Errorf("%w: %s_gzip_%d", ErrUpstreamService, spec.errPrefix, statusCode)
			}
			body = decoded
		}
		if statusCode/100 == 5 {
			clear(body)
			lastErr = PreferDelegateError(lastErr, fmt.Errorf("%w: %s_http_%d_%s", ErrUpstreamService, spec.errPrefix, statusCode, origin))
			continue
		}
		if statusCode != http.StatusOK {
			code := delegateFailureCodeWithHeader(statusCode, respHeader, body)
			detail := summarizeDelegateBodyDetail(statusCode, body)
			upMsg := extractDelegateBodyMessage(body)
			clear(body)
			hasRedirect := false
			if next := delegateRedirectOrigin(respHeader.Get("X-Apple-MMe-Host")); next != "" && !tried[next] {
				origins = append(origins, next)
				hasRedirect = true
			}
			de := &DelegateError{
				Code:            code,
				Detail:          detail,
				UpstreamMessage: upMsg,
				AttemptedOrigin: sanitizeAttemptedOrigin(origin),
			}
			if de.UpstreamReason = DelegateUpstreamReason(de); de.UpstreamReason == "" && upMsg != "" {
				de.UpstreamReason = classifyDelegateReason(upMsg)
			}
			if de.UpstreamReason == "" && DelegatePartitionMismatchHint(de) {
				de.UpstreamReason = "wrong_partition"
			}
			curErr := AttachDelegateNACDiagnostics(de, len(activeNAC) > 0, spec.nacReason, activeSource)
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
			return DelegateTokens{}, fmt.Errorf("%w: %s_plist_%s", ErrUpstreamService, spec.errPrefix, origin)
		}
		result, dErr := delegateTokens(doc)
		if dErr != nil {
			if errors.Is(dErr, ErrDelegateRejected) {
				var de *DelegateError
				if errors.As(dErr, &de) && de != nil {
					if de.AttemptedOrigin == "" {
						de.AttemptedOrigin = sanitizeAttemptedOrigin(origin)
					}
					if de.UpstreamReason == "" && DelegatePartitionMismatchHint(de) {
						de.UpstreamReason = "wrong_partition"
					}
				}
				curErr := AttachDelegateNACDiagnostics(dErr, len(activeNAC) > 0, spec.nacReason, activeSource)
				lastErr = PreferDelegateError(lastErr, curErr)
				if isTerminalNonPartitionDelegateError(curErr) || (needNAC && preferChina == china) || idx+1 >= len(origins) {
					return DelegateTokens{}, lastErr
				}
				continue
			}
			return DelegateTokens{}, dErr
		}
		recordDelegatePartition(&result, china, respHeader.Get("X-Apple-I-Country"), spec.country)
		return result, nil
	}
	if lastErr != nil {
		return DelegateTokens{}, lastErr
	}
	return DelegateTokens{}, &DelegateError{Code: "DELEGATE_HTTP_401"}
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
	return loginDelegates(ctx, delegateModeSpec{
		errPrefix: "delegate",
		transport: transport,
		timeout:   timeout,
		headers:   headers,
		email:     email,
		altDSID:   altDSID,
		pet:       pet,
		region:    region,
		country:   country,
		buildRequest: func(ctx context.Context, st delegateAttemptState) (*http.Request, []byte, error) {
			effectiveHeaders := st.headers
			if effectiveHeaders == nil {
				effectiveHeaders = headers
			}
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, st.origin+"/setup/iosbuddy/loginDelegates", bytes.NewReader(payload))
			if reqErr != nil {
				return nil, nil, ErrUpstreamService
			}
			for key, value := range effectiveHeaders {
				if strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "Cookie") || strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Origin") || strings.EqualFold(key, "Referer") {
					continue
				}
				if strings.EqualFold(key, "X-Mme-Client-Info") {
					value = normalizeGSAClientInfo(value)
				}
				req.Header.Set(key, value)
			}
			for _, pair := range [][2]string{{"X-Apple-MD", "X-Apple-I-MD"}, {"X-Apple-MD-M", "X-Apple-I-MD-M"}, {"X-Apple-MD-RINFO", "X-Apple-I-MD-RINFO"}} {
				if value := lookupFamilyHeader(effectiveHeaders, pair[0]); value != "" {
					req.Header.Set(pair[0], value)
				} else if value := lookupFamilyHeader(effectiveHeaders, pair[1]); value != "" {
					req.Header.Set(pair[0], value)
				}
			}
			if ci := normalizeGSAClientInfo(lookupFamilyHeader(effectiveHeaders, "X-Mme-Client-Info")); ci != "" {
				req.Header.Set("X-MMe-Client-Info", ci)
			}
			req.Header.Set("User-Agent", nativeMailUserAgent(effectiveHeaders))
			req.Header.Set("Content-Type", "text/plist")
			req.Header.Set("Accept-Encoding", "gzip")
			req.Header.Set("X-Apple-ADSID", altDSID)
			req.Header.Set("X-MMe-LoggedIn-AppleID", email)
			if st.china {
				req.Header.Set("X-Apple-Requested-Partition", "1")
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
					if lang := primaryLanguage(lookupFamilyHeader(effectiveHeaders, "Accept-Language")); lang != "" {
						req.Header.Set("X-MMe-Language", lang)
					} else {
						req.Header.Set("X-MMe-Language", defaultLang)
					}
				}
				if req.Header.Get("X-Apple-I-Locale") == "" {
					if loc := lookupFamilyHeader(effectiveHeaders, "X-Apple-Locale"); loc != "" {
						req.Header.Set("X-Apple-I-Locale", loc)
					} else {
						req.Header.Set("X-Apple-I-Locale", defaultLocale)
					}
				}
			}
			req.SetBasicAuth(email, pet)
			return req, nil, nil
		},
	})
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

func applyMacDelegateCommonHeaders(req *http.Request, input DelegateV2Input, st delegateAttemptState, altDSID, email, pet, clientInfoApp string, setLoggedInHeader bool) {
	effectiveHeaders := st.headers
	if effectiveHeaders == nil {
		effectiveHeaders = input.Headers
	}
	applyNativeAnisetteAndDeviceHeaders(req, effectiveHeaders, input.DeviceID, clientInfoApp, st.china)
	req.Header.Set("Content-Type", "text/plist")
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("X-Apple-ADSID", altDSID)
	if setLoggedInHeader {
		req.Header.Set("X-MMe-LoggedIn-AppleID", email)
	}
	if input.TermsAccepted {
		ensureTermsAcceptedCookie(input.CookieJar, req)
	}
	if acceptedHdr := strings.TrimSpace(input.AcceptedTermsHeader); acceptedHdr != "" {
		req.Header.Set("X-Apple-I-Accepted-Terms", acceptedHdr)
	}
	if len(st.nac) > 0 {
		req.Header.Set("X-Mme-Nas-Qualify", base64.StdEncoding.EncodeToString(st.nac))
		applyNACPersonaHeaders(req, st.model, st.osBuild, st.serial, clientInfoApp)
		if st.platformUUID != "" {
			applyAlignedNACPlatformUUID(req, st.platformUUID)
		}
	}
	req.Header.Set("User-Agent", delegateHelperUserAgent(req.Header.Get("X-MMe-Client-Info"), effectiveHeaders, st.osBuild))
	req.SetBasicAuth(email, pet)
}

func newMacDelegateModeSpec(errPrefix string, input DelegateV2Input, buildRequest func(context.Context, delegateAttemptState) (*http.Request, []byte, error)) delegateModeSpec {
	return delegateModeSpec{
		errPrefix:             errPrefix,
		transport:             input.Transport,
		timeout:               input.Timeout,
		forceHTTP1:            true,
		cookieJar:             input.CookieJar,
		headers:               input.Headers,
		refreshHeaders:        input.RefreshHeaders,
		email:                 strings.TrimSpace(input.Email),
		altDSID:               strings.TrimSpace(input.AltDSID),
		pet:                   strings.TrimSpace(input.PET),
		region:                input.Region,
		preferredOrigin:       input.PreferredOrigin,
		country:               lookupFamilyHeader(input.Headers, "X-Apple-I-Country"),
		nacValidation:         input.NACValidation,
		nacProductName:        input.NACProductName,
		nacOSBuild:            input.NACOSBuild,
		nacSerialNumber:       input.NACSerialNumber,
		nacPlatformUUID:       input.NACPlatformUUID,
		nacReason:             input.NACReason,
		nacSource:             input.NACSource,
		refreshNAC:            input.RefreshNAC,
		refreshNACAttestation: input.RefreshNACAttestation,
		buildRequest:          buildRequest,
	}
}

// LoginDelegatesPrefpane calls Apple's macOS /setup/prefpane/loginDelegates endpoint
// with iCloudHelper client headers, termsAccepted cookie, and fresh X-Mme-Nas-Qualify validation.
func LoginDelegatesPrefpane(ctx context.Context, input DelegateV2Input) (DelegateTokens, error) {
	email := strings.TrimSpace(input.Email)
	altDSID := strings.TrimSpace(input.AltDSID)
	pet := strings.TrimSpace(input.PET)
	return loginDelegates(ctx, newMacDelegateModeSpec("delegate_prefpane", input, func(ctx context.Context, st delegateAttemptState) (*http.Request, []byte, error) {
		payload, err := plist.Marshal(map[string]any{
			"apple-id":  email,
			"password":  pet,
			"client-id": strings.ToLower(uuid.NewString()),
			"delegates": map[string]any{"com.apple.mobileme": map[string]any{}},
		}, plist.XMLFormat)
		if err != nil {
			return nil, nil, ErrUpstreamService
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.origin+delegatePrefpaneLoginPath, bytes.NewReader(payload))
		if err != nil {
			return nil, payload, ErrUpstreamService
		}
		applyMacDelegateCommonHeaders(req, input, st, altDSID, email, pet, delegatePrefpaneClientInfoApp, false)
		return req, payload, nil
	}))
}

// LoginDelegatesV2 calls Apple's macOS /setup/signin/v2/login endpoint with
// optional termsAccepted cookie and NAC validation header, returning the same
// DelegateTokens structure as LoginDelegates.
func LoginDelegatesV2(ctx context.Context, input DelegateV2Input) (DelegateTokens, error) {
	email := strings.TrimSpace(input.Email)
	altDSID := strings.TrimSpace(input.AltDSID)
	pet := strings.TrimSpace(input.PET)
	country := lookupFamilyHeader(input.Headers, "X-Apple-I-Country")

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

	return loginDelegates(ctx, newMacDelegateModeSpec("delegate_v2", input, func(ctx context.Context, st delegateAttemptState) (*http.Request, []byte, error) {
		effectiveHeaders := st.headers
		if effectiveHeaders == nil {
			effectiveHeaders = input.Headers
		}
		lang := strings.TrimSpace(input.Language)
		if lang == "" {
			if st.china {
				lang = "zh-CN"
			} else if explicit := primaryLanguage(lookupFamilyHeader(effectiveHeaders, "Accept-Language")); explicit != "" {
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
			return nil, nil, ErrUpstreamService
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.origin+delegateV2LoginPath, bytes.NewReader(payload))
		if err != nil {
			return nil, payload, ErrUpstreamService
		}
		applyMacDelegateCommonHeaders(req, input, st, altDSID, email, pet, delegateV2ClientInfoApp, true)
		return req, payload, nil
	}))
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
	case strings.Contains(lower, "not an icloud account"),
		strings.Contains(lower, "not a mobileme account"),
		strings.Contains(lower, "cannot use icloud"):
		return "not_icloud_account"
	case strings.Contains(lower, "not activated"),
		strings.Contains(lower, "unactivated"),
		strings.Contains(lower, "account is not active"),
		strings.Contains(lower, "setup incomplete"),
		strings.Contains(lower, "set up icloud"),
		strings.Contains(lower, "sign in on an ios"),
		strings.Contains(lower, "must be created on"),
		strings.Contains(lower, "no icloud account"):
		return "not_activated"
	case strings.Contains(lower, "verify the identity of this mac"),
		strings.Contains(lower, "validation data"),
		strings.Contains(lower, "invalid_mac_identity"):
		return "invalid_mac_identity"
	case strings.Contains(lower, "server problem is blocking"):
		return "server_blocking_signin"
	case strings.Contains(lower, "terms"),
		strings.Contains(lower, "agreement"),
		strings.Contains(lower, "t&c"):
		return "terms_required"
	case strings.Contains(lower, "no mail"),
		strings.Contains(lower, "mail not enabled"),
		strings.Contains(lower, "create an icloud email"),
		strings.Contains(lower, "icloud mail is not"):
		return "mail_not_activated"
	case strings.Contains(lower, "unsupported"):
		return "unsupported_device"
	case strings.Contains(lower, "locked"),
		strings.Contains(lower, "disabled"):
		return "account_locked"
	case strings.Contains(lower, "wrong partition"),
		strings.Contains(lower, "different partition"),
		strings.Contains(lower, "wrong region"):
		return "wrong_partition"
	case strings.Contains(lower, "unauthorized"),
		strings.Contains(lower, "authentication"):
		return "auth_rejected"
	default:
		return ""
	}
}

func firstNonEmptyDelegateText(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(delegateStatusString(m[k])); v != "" {
			return v
		}
	}
	return ""
}

func extractDelegateDocMessage(doc map[string]any) string {
	if len(doc) == 0 {
		return ""
	}
	textKeys := []string{"status-message", "error-message", "description", "localizedError", "message", "protocolMessage"}
	extractBlock := func(block map[string]any) string {
		if len(block) == 0 {
			return ""
		}
		title := sanitizeAppleErrorSnippet(firstNonEmptyDelegateText(block, "title", "errorTitle"))
		msg := sanitizeAppleErrorSnippet(firstNonEmptyDelegateText(block, textKeys...))
		switch {
		case title != "" && msg != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(title)):
			return sanitizeAppleErrorSnippet(title + ": " + msg)
		case msg != "":
			return msg
		default:
			return title
		}
	}
	if mme := familyObject(familyObject(doc["delegates"])["com.apple.mobileme"]); len(mme) > 0 {
		if m := extractBlock(mme); m != "" {
			return m
		}
	}
	return extractBlock(doc)
}

func extractDelegateBodyMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(body, &doc); err == nil && len(doc) > 0 {
		if m := extractDelegateDocMessage(doc); m != "" {
			return m
		}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '{' {
		var jdoc map[string]any
		if err := json.Unmarshal(trimmed, &jdoc); err == nil && len(jdoc) > 0 {
			if m := extractDelegateDocMessage(jdoc); m != "" {
				return m
			}
			if reason := sanitizeAppleErrorSnippet(firstNonEmptyDelegateText(jdoc, "errorMessage", "statusMessage", "reason", "error")); reason != "" {
				return reason
			}
		}
		// Never fall back to echoing raw JSON blobs that may contain tokens/DSIDs.
		return ""
	}
	if trimmed[0] == '[' || trimmed[0] == '<' {
		return ""
	}
	if len(trimmed) <= 256 {
		s := sanitizeAppleErrorSnippet(string(trimmed))
		lower := strings.ToLower(s)
		// Avoid echoing bare generic status words that add no real upstream detail.
		if s != "" && lower != "bad request" && lower != "forbidden" && lower != "unauthorized" && lower != "conflict" {
			return s
		}
	}
	return ""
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
	docText := firstNonEmptyDelegateText(doc, "description", "status-message", "error-message", "title", "message")
	addKV("reason", classifyDelegateReason(docText))
	if mme := familyObject(familyObject(doc["delegates"])["com.apple.mobileme"]); len(mme) > 0 {
		addKV("mme_status", delegateStatusString(mme["status"]))
		addKV("mme_err", delegateStatusString(mme["ErrorID"]))
		mmeText := firstNonEmptyDelegateText(mme, "status-message", "error-message", "description", "title", "message")
		addKV("mme_reason", classifyDelegateReason(mmeText))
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
	upMsg := extractDelegateDocMessage(doc)
	makeErr := func(code string) error {
		de := &DelegateError{Code: code, Detail: detail, UpstreamMessage: upMsg}
		if de.UpstreamReason = DelegateUpstreamReason(de); de.UpstreamReason == "" && upMsg != "" {
			de.UpstreamReason = classifyDelegateReason(upMsg)
		}
		return de
	}
	if !delegateAccepted(doc) {
		if id := strings.ToUpper(delegateStatusString(doc["ErrorID"])); id != "" && validDelegateCode("DELEGATE_ERR_"+id) {
			return DelegateTokens{}, makeErr("DELEGATE_ERR_" + id)
		}
		if st := strings.ToUpper(delegateStatusString(doc["status"])); st != "" && st != "0" && len(st) <= 24 && validDelegateCode("DELEGATE_STATUS_"+st) {
			return DelegateTokens{}, makeErr("DELEGATE_STATUS_" + st)
		}
		return DelegateTokens{}, makeErr("DELEGATE_ACCOUNT_REFUSED")
	}
	mobileme := familyObject(familyObject(doc["delegates"])["com.apple.mobileme"])
	if mobileme == nil || !delegateAccepted(mobileme) {
		if mobileme != nil {
			if id := strings.ToUpper(delegateStatusString(mobileme["ErrorID"])); id != "" && validDelegateCode("DELEGATE_MOBILEME_ERR_"+id) {
				return DelegateTokens{}, makeErr("DELEGATE_MOBILEME_ERR_" + id)
			}
			if st := strings.ToUpper(delegateStatusString(mobileme["status"])); st != "" && st != "0" && len(st) <= 24 && validDelegateCode("DELEGATE_MOBILEME_STATUS_"+st) {
				return DelegateTokens{}, makeErr("DELEGATE_MOBILEME_STATUS_" + st)
			}
		}
		return DelegateTokens{}, makeErr("DELEGATE_MOBILEME_REFUSED")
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
