package applenative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"howett.net/plist"
)

const (
	MethodTrustedDevice = "trusted_device"
	MethodSMS           = "sms"
)

type TrustedPhone struct {
	ID            int    `json:"id"`
	Label         string `json:"label"`
	Number        string `json:"number"`
	LastTwoDigits string `json:"last_two_digits"`
}

type PhoneDiscovery struct {
	Phones             []TrustedPhone
	DefaultID          int
	AutoSent           bool
	TrustedDeviceCount int
	NoTrustedDevices   bool
	TrustedDeviceNames []string
}

// GSAAuthError contains only bounded, non-secret protocol diagnostics. The
// response body, credentials, cookies, phone numbers, and verification codes
// are deliberately excluded.
type GSAAuthError struct {
	Stage          string
	Method         string
	Endpoint       string
	HTTPStatus     int
	ContentType    string
	AppleErrorCode string
	Summary        string
	AppleRequestID string
	BuildVersion   string
	Err            error
}

func (e *GSAAuthError) Error() string {
	if e == nil {
		return ErrUpstreamService.Error()
	}
	return fmt.Sprintf("%s: gsa_auth_http_%d", e.Err, e.HTTPStatus)
}

func (e *GSAAuthError) Unwrap() error {
	if e == nil || e.Err == nil {
		return ErrUpstreamService
	}
	return e.Err
}

func safeGSAServiceCode(value string) string {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 64 {
		return ""
	}
	for _, r := range value {
		if r != '.' && r != ':' && r != '_' && r != '-' &&
			(r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return ""
		}
	}
	return value
}

func gsaContentType(headers http.Header) string {
	value, _, err := mime.ParseMediaType(headers.Get("Content-Type"))
	if err != nil {
		return strings.TrimSpace(strings.SplitN(headers.Get("Content-Type"), ";", 2)[0])
	}
	return value
}

func deleteHeaderCaseInsensitive(headers map[string]string, name string) {
	for key := range headers {
		if strings.EqualFold(key, name) {
			delete(headers, key)
		}
	}
}

type appleTrustedDevice struct {
	Name          string `json:"name"`
	DeviceName    string `json:"deviceName"`
	ModelName     string `json:"modelName"`
	QualifiedName string `json:"qualifiedName"`
}

type applePhone struct {
	ID                 int
	Label              string `json:"label"`
	LastTwoDigits      string
	NumberWithDialCode string
	ObfuscatedNumber   string
	PhoneNumber        string
	Number             string
}

// Apple uses both strings and JSON numbers for IDs and masked phone fields.
func (p *applePhone) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key, raw := range fields {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			var number json.Number
			if json.Unmarshal(raw, &number) != nil {
				continue
			}
			value = number.String()
			if strings.EqualFold(key, "lastTwoDigits") && len(value) == 1 {
				value = "0" + value
			}
		}
		switch strings.ToLower(key) {
		case "id":
			p.ID, _ = strconv.Atoi(value)
		case "label":
			p.Label = value
		case "lasttwodigits":
			p.LastTwoDigits = value
		case "numberwithdialcode":
			p.NumberWithDialCode = value
		case "obfuscatednumber":
			p.ObfuscatedNumber = value
		case "phonenumber":
			p.PhoneNumber = value
		case "number":
			p.Number = value
		}
	}
	return nil
}

var gsaBootArgs = regexp.MustCompile(`(?is)<script\b[^>]*\bclass\s*=\s*["'][^"']*\bboot_args\b[^"']*["'][^>]*>(.*?)</script\s*>`)

func authJSON(body []byte) []byte {
	if match := gsaBootArgs.FindSubmatch(body); len(match) == 2 {
		return match[1]
	}
	return body
}

func lastTwoDigits(fields ...string) string {
	for _, field := range fields {
		var tail [2]byte
		found := 0
		for i := len(field) - 1; i >= 0 && found < 2; i-- {
			if field[i] >= '0' && field[i] <= '9' {
				tail[1-found] = field[i]
				found++
			}
		}
		if found == 2 {
			return string(tail[:])
		}
	}
	return ""
}

func maskedPhoneNumber(tail string, values ...string) string {
	for _, raw := range values {
		value := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, raw))
		if value == "" || len([]rune(value)) > 64 {
			continue
		}
		digits := 0
		masked := false
		for _, r := range value {
			switch {
			case r >= '0' && r <= '9':
				digits++
			case r == '*' || r == '•' || r == 'x' || r == 'X' || r == '●' || r == '·':
				masked = true
			}
		}
		if masked && digits <= 7 {
			return value
		}
	}
	return "••••••" + tail
}

func phoneLabel(value, tail string) string {
	value = strings.TrimSpace(value)
	digits := 0
	for _, r := range value {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	if digits > 4 || len(value) > 128 || value == "" {
		if tail != "" {
			return "Phone ending in " + tail
		}
		return ""
	}
	return value
}

func parsePhoneDiscovery(body []byte) (PhoneDiscovery, error) {
	var parsed struct {
		TrustedPhoneNumbers []applePhone
		TrustedPhoneNumber  applePhone
		NoTrustedDevices    bool                 `json:"noTrustedDevices"`
		TrustedDevices      []appleTrustedDevice `json:"trustedDevices"`
		Direct              struct {
			NoTrustedDevices        bool                 `json:"noTrustedDevices"`
			TrustedDevices          []appleTrustedDevice `json:"trustedDevices"`
			PhoneNumberVerification struct {
				TrustedPhoneNumbers []applePhone
				TrustedPhoneNumber  applePhone
				NoTrustedDevices    bool                 `json:"noTrustedDevices"`
				TrustedDevices      []appleTrustedDevice `json:"trustedDevices"`
			}
			TwoSV struct {
				NoTrustedDevices bool                 `json:"noTrustedDevices"`
				TrustedDevices   []appleTrustedDevice `json:"trustedDevices"`
			} `json:"twoSV"`
		}
	}
	parsedOK := json.Unmarshal(authJSON(body), &parsed) == nil
	if !parsedOK {
		var raw any
		if json.Unmarshal(authJSON(body), &raw) != nil {
			return PhoneDiscovery{}, ErrUpstreamService
		}
	}
	nested := parsed.Direct.PhoneNumberVerification
	result := PhoneDiscovery{
		Phones:           []TrustedPhone{},
		DefaultID:        nested.TrustedPhoneNumber.ID,
		NoTrustedDevices: parsed.NoTrustedDevices || parsed.Direct.NoTrustedDevices || nested.NoTrustedDevices || parsed.Direct.TwoSV.NoTrustedDevices,
	}
	if result.DefaultID <= 0 {
		result.DefaultID = parsed.TrustedPhoneNumber.ID
	}
	seenDeviceNames := map[string]bool{}
	for _, group := range [][]appleTrustedDevice{parsed.TrustedDevices, parsed.Direct.TrustedDevices, nested.TrustedDevices, parsed.Direct.TwoSV.TrustedDevices} {
		if len(group) > result.TrustedDeviceCount {
			result.TrustedDeviceCount = len(group)
		}
		for _, dev := range group {
			label := strings.TrimSpace(dev.Name)
			if label == "" {
				label = strings.TrimSpace(dev.DeviceName)
			}
			if label == "" {
				label = strings.TrimSpace(dev.ModelName)
			}
			if label == "" {
				label = strings.TrimSpace(dev.QualifiedName)
			}
			label = strings.TrimSpace(strings.Map(func(r rune) rune {
				if r < 32 || r == 127 {
					return -1
				}
				return r
			}, label))
			if label == "" {
				continue
			}
			runes := []rune(label)
			if len(runes) > 64 {
				label = string(runes[:64])
			}
			if !seenDeviceNames[label] && len(result.TrustedDeviceNames) < 10 {
				seenDeviceNames[label] = true
				result.TrustedDeviceNames = append(result.TrustedDeviceNames, label)
			}
		}
	}
	seen := map[int]int{}
	for _, group := range [][]applePhone{parsed.TrustedPhoneNumbers, nested.TrustedPhoneNumbers, {nested.TrustedPhoneNumber, parsed.TrustedPhoneNumber}} {
		for _, phone := range group {
			if phone.ID <= 0 {
				continue
			}
			tail := lastTwoDigits(phone.LastTwoDigits, phone.ObfuscatedNumber, phone.NumberWithDialCode, phone.PhoneNumber, phone.Number)
			label := phoneLabel(phone.Label, tail)
			number := maskedPhoneNumber(tail, phone.NumberWithDialCode, phone.ObfuscatedNumber, phone.PhoneNumber, phone.Number)
			if index, ok := seen[phone.ID]; ok {
				if result.Phones[index].LastTwoDigits == "" {
					result.Phones[index].LastTwoDigits = tail
				}
				if result.Phones[index].Label == "" {
					result.Phones[index].Label = label
				}
				if result.Phones[index].Number == "" || result.Phones[index].Number == "••••••" {
					result.Phones[index].Number = number
				}
				continue
			}
			seen[phone.ID] = len(result.Phones)
			result.Phones = append(result.Phones, TrustedPhone{ID: phone.ID, Label: label, Number: number, LastTwoDigits: tail})
		}
	}
	// GSA has returned the same fields below boot_args arrays at varying depths.
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case []any:
			for _, child := range value {
				walk(child)
			}
		case map[string]any:
			if flag, ok := value["noTrustedDevices"].(bool); ok {
				result.NoTrustedDevices = result.NoTrustedDevices || flag
			}
			for _, key := range []string{"trustedPhoneNumbers", "trustedPhoneNumber", "phoneNumber"} {
				raw, ok := value[key]
				if !ok {
					continue
				}
				items := []any{raw}
				if list, ok := raw.([]any); ok {
					items = list
				}
				for _, item := range items {
					data, _ := json.Marshal(item)
					var phone applePhone
					if json.Unmarshal(data, &phone) != nil || phone.ID <= 0 {
						continue
					}
					if key == "trustedPhoneNumber" && result.DefaultID <= 0 {
						result.DefaultID = phone.ID
					}
					tail := lastTwoDigits(phone.LastTwoDigits, phone.ObfuscatedNumber, phone.NumberWithDialCode, phone.PhoneNumber, phone.Number)
					masked := maskedPhoneNumber(tail, phone.NumberWithDialCode, phone.ObfuscatedNumber, phone.PhoneNumber, phone.Number)
					label := phoneLabel(phone.Label, tail)
					if index, exists := seen[phone.ID]; exists {
						if result.Phones[index].LastTwoDigits == "" {
							result.Phones[index].LastTwoDigits = tail
						}
						if result.Phones[index].Label == "" {
							result.Phones[index].Label = label
						}
						if result.Phones[index].Number == "" || result.Phones[index].Number == "••••••" {
							result.Phones[index].Number = masked
						}
					} else {
						seen[phone.ID] = len(result.Phones)
						result.Phones = append(result.Phones, TrustedPhone{ID: phone.ID, Label: label, Number: masked, LastTwoDigits: tail})
					}
				}
			}
			for _, child := range value {
				walk(child)
			}
		}
	}
	var raw any
	if json.Unmarshal(authJSON(body), &raw) == nil {
		walk(raw)
	}
	if result.DefaultID == 0 && len(result.Phones) == 1 {
		result.DefaultID = result.Phones[0].ID
	}
	return result, nil
}

func (c *GSAClient) twoFactorHeaders(ctx context.Context, state *GSALogin) (map[string]string, error) {
	h, err := c.Headers(ctx)
	if err != nil {
		return nil, err
	}
	headers := make(map[string]string, len(h)+4)
	for key, value := range h {
		if strings.EqualFold(key, "X-Mme-Client-Info") {
			value = normalizeGSAAuthKitClientInfo(value)
		}
		headers[key] = value
	}
	ua := normalizeGSAUserAgent(lookupFamilyHeader(headers, "User-Agent"))
	if ua == "" {
		ua = gsaUserAgent(lookupFamilyHeader(headers, "X-Mme-Client-Info"), "")
	}
	deleteHeaderCaseInsensitive(headers, "User-Agent")
	headers["User-Agent"] = ua
	identityToken := state.authIdentityToken
	if identityToken == "" {
		identityToken = basicFamilyToken(state.ADSID, state.idms)
	}
	for key, value := range map[string]string{
		"X-Apple-Identity-Token":   identityToken,
		"X-Apple-I-Identity-Token": identityToken,
		"scnt":                     state.scnt,
		"X-Apple-ID-Session-Id":    state.authSessionID,
	} {
		for existing := range headers {
			if strings.EqualFold(existing, key) {
				delete(headers, existing)
			}
		}
		if value != "" {
			headers[key] = value
		}
	}
	route := ResolveServiceRoute(h)
	_, defaultLang, _, _, _ := CountryLocaleDefaults(route.Region)
	headers["Accept-Language"] = acceptLanguageHeader(route.Language, defaultLang)
	return headers, nil
}

func (s *GSALogin) captureAuthHeaders(headers http.Header) {
	if s == nil || len(headers) == 0 {
		return
	}
	for key, dst := range map[string]*string{
		"scnt":                  &s.scnt,
		"X-Apple-ID-Session-Id": &s.authSessionID,
	} {
		if value := headers.Get(key); value != "" {
			*dst = value
		}
	}
	if value := headers.Get("X-Apple-Identity-Token"); value != "" {
		s.authIdentityToken = value
	} else if value := headers.Get("X-Apple-I-Identity-Token"); value != "" {
		s.authIdentityToken = value
	}
	if country := strings.ToUpper(strings.TrimSpace(headers.Get("X-Apple-I-Country"))); isISO2Country(country) {
		s.Country = country
	}
	s.collectTokens(headers)
}

func (s *GSALogin) HasWebAuthSession() bool {
	return s != nil && (s.scnt != "" || s.authSessionID != "")
}

func (s *GSALogin) HasWebVerificationSession() bool {
	return s != nil && s.webAuthReady && s.HasWebAuthSession()
}

func withGSAStage(err error, stage, method string) error {
	var diagnostic *GSAAuthError
	if errors.As(err, &diagnostic) && diagnostic != nil {
		switch diagnostic.Stage {
		case "", "gsa_network", "gsa_http_read", "gsa_request_build":
			diagnostic.Stage = stage
		}
		if diagnostic.Method == "" && method != "" {
			diagnostic.Method = method
		}
	}
	return err
}

func newGSAProtocolError(stage, method, endpoint string, status int, headers http.Header, code, summary string, cause error) error {
	if cause == nil {
		cause = ErrUpstreamService
	}
	return &GSAAuthError{
		Stage: stage, Method: method, Endpoint: endpoint, HTTPStatus: status,
		ContentType: gsaContentType(headers), AppleErrorCode: safeGSAServiceCode(code), Summary: summary,
		AppleRequestID: safeGSAServiceCode(headers.Get("X-Apple-I-Request-ID")),
		BuildVersion:   safeGSAServiceCode(headers.Get("X-BuildVersion")), Err: cause,
	}
}

// IsPhoneDiscoveryUnavailableError reports whether err represents Apple's
// -28248 phone discovery error (GET /auth cannot auto-send verification codes).
func IsPhoneDiscoveryUnavailableError(err error) bool {
	var authErr *GSAAuthError
	return errors.As(err, &authErr) && authErr != nil && strings.TrimSpace(authErr.AppleErrorCode) == "-28248"
}

func authResponseErrorWithContext(stage, method, endpoint string, status int, headers http.Header, body []byte, verifying bool) error {
	var parsed struct {
		ServiceErrors []struct {
			Code json.RawMessage
		}
		Errors []struct {
			Code json.RawMessage
		}
		SecurityCode struct {
			Valid                 *bool
			TooManyCodesSent      bool
			TooManyCodesValidated bool
			SecurityCodeLocked    bool
		}
	}
	rawBody := authJSON(body)
	_ = json.Unmarshal(rawBody, &parsed)
	serviceCode := ""
	bestPriority := -1
	const phoneDiscoveryUnavailableCode = -28248
	codePriority := func(code string) int {
		ec, err := strconv.ParseInt(code, 10, 64)
		if err != nil || ec == 0 {
			return 0
		}
		switch gsaErrorKind(ec) {
		case ErrAccountLocked:
			return 4
		case ErrSignInRestricted, ErrRiskBlocked:
			return 3
		case ErrUpstreamService:
			if ec == phoneDiscoveryUnavailableCode {
				return 1
			}
			return 0
		default:
			return 2
		}
	}
	for _, item := range append(parsed.ServiceErrors, parsed.Errors...) {
		var value string
		if json.Unmarshal(item.Code, &value) != nil {
			value = strings.Trim(string(item.Code), "\"")
		}
		candidate := safeGSAServiceCode(value)
		if candidate == "" {
			continue
		}
		if p := codePriority(candidate); p > bestPriority {
			serviceCode = candidate
			bestPriority = p
		}
	}
	if serviceCode == "" {
		var plistDoc map[string]any
		if _, err := plist.Unmarshal(body, &plistDoc); err == nil {
			if inner := familyObject(plistDoc["Response"]); inner != nil {
				plistDoc = inner
			}
			statusDoc := familyObject(plistDoc["Status"])
			if statusDoc != nil {
				serviceCode = safeGSAServiceCode(strconv.FormatInt(familyInt(statusDoc["ec"]), 10))
			}
		}
	}
	newError := func(cause error) error {
		summary := "http_status_error"
		switch {
		case len(bytes.TrimSpace(body)) == 0:
			summary = "empty_body"
		case serviceCode != "":
			summary = "apple_service_error"
		case strings.Contains(strings.ToLower(gsaContentType(headers)), "html"):
			summary = "html_challenge_or_access_denied"
		case strings.Contains(strings.ToLower(gsaContentType(headers)), "plist"):
			summary = "plist_status_error"
		}
		return newGSAProtocolError(stage, method, endpoint, status, headers, serviceCode, summary, cause)
	}
	if ec, parseErr := strconv.ParseInt(serviceCode, 10, 64); parseErr == nil && ec != 0 {
		switch kind := gsaErrorKind(ec); kind {
		case ErrAccountLocked, ErrSignInRestricted, ErrRiskBlocked:
			return newError(kind)
		}
	}
	if parsed.SecurityCode.SecurityCodeLocked || parsed.SecurityCode.TooManyCodesValidated {
		return retryError(ErrRateLimited, headers)
	}
	if parsed.SecurityCode.TooManyCodesSent {
		return retryError(ErrCodeCooldown, headers)
	}
	if status == http.StatusLocked {
		return retryError(ErrRateLimited, headers)
	}
	if verifying && parsed.SecurityCode.Valid != nil && !*parsed.SecurityCode.Valid {
		return newError(ErrVerificationCode)
	}
	if status >= 200 && status < 300 {
		if len(parsed.ServiceErrors) > 0 || len(parsed.Errors) > 0 {
			if verifying {
				return newError(ErrVerificationCode)
			}
			return newError(ErrUpstreamService)
		}
		return nil
	}
	if verifying && (status == 400 || status == 401 || status == http.StatusPreconditionFailed || status == 422) {
		for _, item := range append(parsed.ServiceErrors, parsed.Errors...) {
			if n, _ := strconv.Atoi(strings.Trim(string(item.Code), "\"")); n == -21669 {
				return newError(ErrVerificationCode)
			}
		}
		if status != 401 && status != http.StatusPreconditionFailed {
			return newError(ErrVerificationCode)
		}
		var doc map[string]any
		if _, err := plist.Unmarshal(body, &doc); err == nil {
			if inner := familyObject(doc["Response"]); inner != nil {
				doc = inner
			}
			if _, err := gsaStatus(doc); errors.Is(err, ErrVerificationCode) {
				return newError(ErrVerificationCode)
			}
		}
	}
	if status == http.StatusUnauthorized {
		return newError(ErrNativeSessionExpired)
	}
	return newError(ErrUpstreamService)
}

func (c *GSAClient) DiscoverPhones(ctx context.Context, state *GSALogin) (PhoneDiscovery, error) {
	headers, err := c.twoFactorHeaders(ctx, state)
	if err != nil {
		return PhoneDiscovery{}, err
	}
	for key := range headers {
		if strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Accept") {
			delete(headers, key)
		}
	}
	headers["Accept"] = "application/json, text/html, application/xhtml+xml, */*"
	status, responseHeaders, body, err := c.request(ctx, http.MethodGet, "/auth", nil, headers)
	defer clear(body)
	state.captureAuthHeaders(responseHeaders)
	if err != nil {
		return PhoneDiscovery{}, withGSAStage(err, "phone_discovery", "")
	}
	if err := authResponseErrorWithContext("phone_discovery", "", "/auth", status, responseHeaders, body, false); err != nil {
		if IsPhoneDiscoveryUnavailableError(err) {
			if state != nil && state.Continuation == "secondaryAuth" && state.HasWebAuthSession() {
				state.webAuthReady = true
			}
			if parsed, parseErr := parsePhoneDiscovery(body); parseErr == nil {
				parsed.AutoSent = false
				return parsed, err
			}
		}
		return PhoneDiscovery{}, err
	}
	if state.HasWebAuthSession() {
		state.webAuthReady = true
	}
	result, err := parsePhoneDiscovery(body)
	if err != nil && errors.Is(err, ErrUpstreamService) {
		return PhoneDiscovery{}, newGSAProtocolError("phone_discovery", "", "/auth", status, responseHeaders, "", "invalid_discovery_body", ErrUpstreamService)
	}
	result.AutoSent = status == http.StatusCreated
	return result, err
}

func (c *GSAClient) SendCode(ctx context.Context, state *GSALogin, method string, phoneID int) error {
	_, err := c.codeWithResponse(ctx, state, method, phoneID, "")
	return err
}

// SendSMSCodeWithDiscovery sends an SMS verification code via PUT /auth/verify/phone
// and returns any trusted phone metadata present in Apple's response body.
func (c *GSAClient) SendSMSCodeWithDiscovery(ctx context.Context, state *GSALogin, phoneID int) (PhoneDiscovery, error) {
	return c.codeWithResponse(ctx, state, MethodSMS, phoneID, "")
}

func (c *GSAClient) VerifyCode(ctx context.Context, state *GSALogin, method string, phoneID int, code string) error {
	if len(code) != 6 || strings.ContainsFunc(code, func(r rune) bool { return r < '0' || r > '9' }) {
		return ErrVerificationCode
	}
	_, err := c.codeWithResponse(ctx, state, method, phoneID, code)
	return err
}

func hasExplicitGSARepairCheckpoint(headers http.Header) bool {
	if headers == nil {
		return false
	}
	if strings.TrimSpace(headers.Get("X-Apple-Repair-Session-Token")) != "" {
		return true
	}
	if loc := strings.TrimSpace(headers.Get("Location")); loc != "" {
		_, _, _, isAuthStepUp, ok := resolveGSARepairTarget(gsaOrigin+gsaRepairPath, loc)
		return ok && !isAuthStepUp
	}
	return false
}

func (c *GSAClient) codeWithResponse(ctx context.Context, state *GSALogin, method string, phoneID int, code string) (PhoneDiscovery, error) {
	if code != "" && state != nil && state.repairCodeVerified {
		stage := "verify_code"
		mode := gsaRepairMode{allowStepUpDefer: false, allowAuthProbe: false}
		origCont := state.repairContinuation
		if origCont == "" {
			origCont = "repair"
		}
		prevCont := state.Continuation
		state.Continuation = origCont
		repairErr := c.completeAccountRepair(ctx, state, state.repairHeaders, mode)
		if repairErr == nil {
			state.clearRepairCheckpoint()
			if method == MethodSMS || state.HasWebVerificationSession() {
				state.web2FAVerified = true
			}
			state.Continuation = ""
			return PhoneDiscovery{}, nil
		}
		state.Continuation = prevCont
		return PhoneDiscovery{}, withGSAStage(repairErr, stage, method)
	}
	headers, err := c.twoFactorHeaders(ctx, state)
	if err != nil {
		return PhoneDiscovery{}, err
	}
	deleteHeaderCaseInsensitive(headers, "Content-Type")
	deleteHeaderCaseInsensitive(headers, "Accept")
	var verb, path string
	var body []byte
	switch method {
	case MethodSMS:
		if phoneID < 1 {
			return PhoneDiscovery{}, ErrUpstreamService
		}
		verb, path = http.MethodPut, "/auth/verify/phone"
		headers["Content-Type"], headers["Accept"] = "application/json", "application/json"
		payload := map[string]any{"phoneNumber": map[string]int{"id": phoneID}, "mode": MethodSMS}
		if code != "" {
			verb, path = http.MethodPost, "/auth/verify/phone/securitycode"
			payload["securityCode"] = map[string]string{"code": code}
		}
		body, _ = json.Marshal(payload)
	case MethodTrustedDevice:
		verb, path = http.MethodGet, "/auth/verify/trusteddevice"
		headers["Accept"] = "application/json, text/html, application/xhtml+xml, */*"
		if code != "" {
			if state.HasWebVerificationSession() {
				verb, path = http.MethodPost, "/auth/verify/trusteddevice/securitycode"
				headers["Content-Type"], headers["Accept"] = "application/json", "application/json"
				body, _ = json.Marshal(map[string]any{"securityCode": map[string]string{"code": code}})
			} else {
				path = gsaPath + "/validate"
				headers["Content-Type"], headers["Accept"] = "text/x-xml-plist", "text/x-xml-plist"
				headers["security-code"] = code
				if state.ADSID != "" && state.idms != "" {
					headers["X-Apple-Identity-Token"] = basicFamilyToken(state.ADSID, state.idms)
					headers["X-Apple-I-Identity-Token"] = headers["X-Apple-Identity-Token"]
				}
			}
		}
	default:
		return PhoneDiscovery{}, ErrUpstreamService
	}
	defer clear(body)
	stage := "send_code_" + method
	if code != "" {
		stage = "verify_code"
	}
	status, responseHeaders, response, err := c.request(ctx, verb, path, body, headers)
	defer clear(response)
	state.captureAuthHeaders(responseHeaders)
	if err != nil {
		return PhoneDiscovery{}, withGSAStage(err, stage, method)
	}
	if code != "" && status == http.StatusPreconditionFailed && !gsaSecurityCodeRejected(response) {
		if preErr := authResponseErrorWithContext(stage, method, path, status, responseHeaders, response, true); isTerminalAuthPreconditionError(preErr) {
			return PhoneDiscovery{}, preErr
		}
		state.repairCodeVerified = true
		state.repairCodeWas412 = true
		state.repairHeaders = responseHeaders.Clone()
		if repairErr := c.completeAccountRepair(ctx, state, responseHeaders, gsaRepairMode{allowStepUpDefer: false, allowAuthProbe: false}); repairErr != nil {
			return PhoneDiscovery{}, withGSAStage(repairErr, stage, method)
		}
		state.clearRepairCheckpoint()
		if path != gsaPath+"/validate" {
			state.web2FAVerified = true
		}
		state.Continuation = ""
		return PhoneDiscovery{}, nil
	}
	if err := authResponseErrorWithContext(stage, method, path, status, responseHeaders, response, code != ""); err != nil {
		return PhoneDiscovery{}, err
	}
	if code == "" {
		if state.HasWebAuthSession() {
			state.webAuthReady = true
		}
		if method == MethodSMS {
			if parsed, parseErr := parsePhoneDiscovery(response); parseErr == nil {
				parsed.AutoSent = false
				return parsed, nil
			}
		}
		return PhoneDiscovery{}, nil
	}
	if path == gsaPath+"/validate" {
		trimmed := bytes.TrimSpace(response)
		isJSONObjectOrArray := len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed)
		if len(trimmed) != 0 && !isJSONObjectOrArray {
			var doc map[string]any
			if _, err := plist.Unmarshal(trimmed, &doc); err != nil {
				return PhoneDiscovery{}, newGSAProtocolError("verify_code", method, path, status, responseHeaders, "", "invalid_plist_body", ErrUpstreamService)
			}
			if inner := familyObject(doc["Response"]); inner != nil {
				doc = inner
			}
			if statusDoc, err := gsaStatus(doc); err != nil {
				var diagnostic *GSAAuthError
				if errors.As(err, &diagnostic) {
					return PhoneDiscovery{}, err
				}
				ec := ""
				if statusDoc != nil {
					ec = strconv.FormatInt(familyInt(statusDoc["ec"]), 10)
				}
				return PhoneDiscovery{}, newGSAProtocolError("verify_code", method, path, status, responseHeaders, ec, "plist_status_error", err)
			}
		}
	}
	state.collectTokens(responseHeaders)
	if state.repairDeferred && hasExplicitGSARepairCheckpoint(responseHeaders) {
		state.repairCodeVerified = true
		state.repairCodeWas412 = true
		state.repairHeaders = responseHeaders.Clone()
		origCont := state.repairContinuation
		if origCont == "" {
			origCont = "repair"
		}
		prevCont := state.Continuation
		state.Continuation = origCont
		if repairErr := c.completeAccountRepair(ctx, state, responseHeaders, gsaRepairMode{allowStepUpDefer: false, allowAuthProbe: false}); repairErr != nil {
			state.Continuation = prevCont
			return PhoneDiscovery{}, withGSAStage(repairErr, stage, method)
		}
		state.clearRepairCheckpoint()
	}
	if path != gsaPath+"/validate" {
		state.web2FAVerified = true
	}
	state.Continuation = ""
	return PhoneDiscovery{}, nil
}

func (c *GSAClient) TrustWebAuthSession(ctx context.Context, state *GSALogin) error {
	if !state.HasWebVerificationSession() {
		return nil
	}
	for attempt := 0; attempt < 2; attempt++ {
		headers, err := c.twoFactorHeaders(ctx, state)
		if err != nil {
			return err
		}
		deleteHeaderCaseInsensitive(headers, "Content-Type")
		deleteHeaderCaseInsensitive(headers, "Accept")
		headers["Accept"] = "application/json, text/html, application/xhtml+xml, */*"
		status, responseHeaders, body, err := c.request(ctx, http.MethodGet, "/auth/2sv/trust", nil, headers)
		state.captureAuthHeaders(responseHeaders)
		if err != nil {
			clear(body)
			return withGSAStage(err, "trust_2sv", "")
		}
		parsedErr := authResponseErrorWithContext("trust_2sv", "", "/auth/2sv/trust", status, responseHeaders, body, false)
		clear(body)
		if attempt == 0 && status == http.StatusPreconditionFailed && !isTerminalAuthPreconditionError(parsedErr) {
			if repairErr := c.completeAccountRepair(ctx, state, responseHeaders, gsaRepairMode{allowStepUpDefer: false, allowAuthProbe: false}); repairErr != nil {
				return withGSAStage(repairErr, "trust_2sv", "")
			}
			state.clearRepairCheckpoint()
			continue
		}
		if parsedErr != nil {
			return parsedErr
		}
		state.collectTokens(responseHeaders)
		return nil
	}
	return nil
}

func isTerminalAuthPreconditionError(err error) bool {
	return errors.Is(err, ErrAccountLocked) ||
		errors.Is(err, ErrSignInRestricted) ||
		errors.Is(err, ErrRiskBlocked) ||
		errors.Is(err, ErrRateLimited) ||
		errors.Is(err, ErrCodeCooldown)
}
