package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// WebVerification is confined to a pending, owner-bound login challenge.
// Full phone numbers and upstream HTML are never retained.
type WebVerification struct {
	Method               string         `json:"method"`
	PhoneID              int64          `json:"phone_id,omitempty"`
	Phones               []TrustedPhone `json:"phones,omitempty"`
	Sent                 bool           `json:"sent"`
	DiscoveryStatus      int            `json:"discovery_status,omitempty"`
	DeliveryStatus       int            `json:"delivery_status,omitempty"`
	RequestAfter         time.Time      `json:"request_after,omitempty"`
	OptionsSource        string         `json:"options_source,omitempty"`
	PhoneListPresent     bool           `json:"phone_list_present"`
	RawPhoneCount        int            `json:"raw_phone_count"`
	InvalidPhoneCount    int            `json:"invalid_phone_count"`
	SMSHidden            bool           `json:"sms_hidden"`
	SelectedPhonePresent bool           `json:"selected_phone_present"`
	AutomaticSMS         bool           `json:"automatic_sms"`
	InitialPhoneRoute    bool           `json:"initial_phone_route"`
	DeliveryFailed       bool           `json:"delivery_failed"`
	TrustedDeviceCount   int            `json:"trusted_device_count"`
	HasTrustedDevices    bool           `json:"has_trusted_devices,omitempty"`
	NoTrustedDevices     bool           `json:"no_trusted_devices"`
	TrustedDeviceNames   []string       `json:"trusted_device_names,omitempty"`
	VerificationOwner    string         `json:"verification_owner,omitempty"`
	LocalCodeEligible    bool           `json:"local_code_eligible"`
}

type TrustedPhone struct {
	ID            int64  `json:"id"`
	NonFTEU       *bool  `json:"non_fteu,omitempty"`
	Number        string `json:"number,omitempty"`
	LastTwoDigits string `json:"last_two_digits,omitempty"`
}

func (p TrustedPhone) verificationPayload() map[string]any {
	out := map[string]any{"id": p.ID}
	if p.NonFTEU != nil {
		out["nonFTEU"] = *p.NonFTEU
	}
	return out
}

func (v *WebVerification) selectedPhone(id int64) (TrustedPhone, bool) {
	for _, phone := range v.Phones {
		if phone.ID == id {
			return phone, true
		}
	}
	return TrustedPhone{}, false
}

func cloneWebVerification(v *WebVerification) *WebVerification {
	if v == nil {
		return &WebVerification{}
	}
	copy := *v
	copy.Phones = append([]TrustedPhone(nil), v.Phones...)
	copy.TrustedDeviceNames = append([]string(nil), v.TrustedDeviceNames...)
	return &copy
}

func (op *operation) prepareWebVerification(ctx context.Context, signinBody []byte) error {
	var initial *WebVerification
	if len(signinBody) > 0 {
		initial = decodeWebVerification(signinBody)
	}
	state := &WebVerification{Method: "device"}
	if initial != nil {
		mergeTrustedDeviceMeta(state, initial)
		mergeTrustedPhones(state, initial)
	}
	op.session.WebVerification = state
	headers := op.authHeaders()
	headers.Set("Accept", "text/html,application/json")
	headers.Del("Content-Type")
	headers.Del("Origin")
	r, err := op.request(ctx, "read two-factor options", http.MethodGet, op.endpoints.Auth, nil, headers)
	state.DiscoveryStatus = r.status
	if err == nil && r.status == http.StatusOK {
		parsed := decodeWebVerification(r.body)
		parsed.DiscoveryStatus = r.status
		mergeTrustedDeviceMeta(parsed, initial)
		mergeTrustedPhones(parsed, initial)
		state = parsed
		op.session.WebVerification = state
	} else if err != nil && ctx.Err() != nil {
		return err
	} else if r.status == http.StatusTooManyRequests || r.status >= 500 {
		return r.operationError("read two-factor options", ErrService, nil)
	} else if r.status == 401 || r.status == 403 || r.status == 419 {
		return r.operationError("read two-factor options", ErrInvalidSession, nil)
	}
	if trustedDeviceVerification(ctx) && !smsVerification(ctx) {
		state.Method, state.PhoneID, state.Sent = "device", 0, false
		state.VerificationOwner = "local_virtual_device"
		state.LocalCodeEligible = true
		return nil
	}
	if state.selectedPhoneImpliesSMS() || state.InitialPhoneRoute && len(state.Phones) == 1 {
		// Apple's selected phone can belong to an SMS already dispatched during
		// sign-in. Offer verification without assuming delivery or sending twice.
		state.Method = "sms"
		state.VerificationOwner = "sms"
		if !state.SelectedPhonePresent {
			state.PhoneID = state.Phones[0].ID
		}
		state.RequestAfter = time.Now().Add(time.Minute)
		return nil
	}
	if state.SMSHidden && len(state.Phones) > 0 {
		state.Method = "sms"
		state.VerificationOwner = "sms"
		if !state.SelectedPhonePresent {
			if len(state.Phones) == 1 {
				state.PhoneID = state.Phones[0].ID
			} else {
				state.Method = ""
			}
		}
		return nil
	}
	if smsVerification(ctx) {
		state.VerificationOwner = "sms"
		if len(state.Phones) == 1 {
			return finishWebSMS(ctx, state, state.Phones[0].ID, op.sendWebVerification)
		}
		if len(state.Phones) > 1 {
			state.Method = ""
			return nil
		}
		return ErrInvalidConfig
	}
	finishSend := func(method string, phoneID int64) error {
		if sendErr := op.sendWebVerification(ctx, method, phoneID); sendErr != nil {
			if ctx.Err() != nil {
				return sendErr
			}
			// Credentials were accepted. Preserve their pending challenge even
			// when delivery is uncertain, and expose the failure in its metadata.
			state.DeliveryFailed = true
		}
		return nil
	}
	if (state.TrustedDeviceCount > 0 || state.HasTrustedDevices) && !state.NoTrustedDevices {
		state.VerificationOwner = "external_device"
		return finishSend("device", 0)
	}
	if len(state.Phones) == 1 {
		state.VerificationOwner = "sms"
		return finishSend("sms", state.Phones[0].ID)
	}
	if len(state.Phones) > 1 {
		// Several numbers require an explicit user choice; never text a random one.
		state.Method = ""
		state.VerificationOwner = "sms"
		return nil
	}
	if state.NoTrustedDevices {
		state.Method = ""
		state.VerificationOwner = ""
		return nil
	}
	state.VerificationOwner = "external_device"
	return finishSend("device", 0)
}

func mergeTrustedDeviceMeta(dst, src *WebVerification) {
	if dst == nil || src == nil {
		return
	}
	if src.NoTrustedDevices {
		dst.NoTrustedDevices = true
	}
	if src.HasTrustedDevices {
		dst.HasTrustedDevices = true
	}
	if src.TrustedDeviceCount > dst.TrustedDeviceCount {
		dst.TrustedDeviceCount = src.TrustedDeviceCount
	}
	if len(src.TrustedDeviceNames) > 0 {
		seen := make(map[string]bool, len(dst.TrustedDeviceNames))
		for _, name := range dst.TrustedDeviceNames {
			seen[name] = true
		}
		for _, name := range src.TrustedDeviceNames {
			if !seen[name] && len(dst.TrustedDeviceNames) < 10 {
				seen[name] = true
				dst.TrustedDeviceNames = append(dst.TrustedDeviceNames, name)
			}
		}
	}
}

func mergeTrustedPhones(dst, src *WebVerification) {
	if dst == nil || src == nil || len(src.Phones) == 0 {
		return
	}
	indexes := make(map[int64]int, len(dst.Phones))
	for i, phone := range dst.Phones {
		indexes[phone.ID] = i
	}
	for _, phone := range src.Phones {
		if i, ok := indexes[phone.ID]; ok {
			if dst.Phones[i].Number == "" {
				dst.Phones[i].Number = phone.Number
			}
			if dst.Phones[i].LastTwoDigits == "" {
				dst.Phones[i].LastTwoDigits = phone.LastTwoDigits
			}
			if dst.Phones[i].NonFTEU == nil {
				dst.Phones[i].NonFTEU = phone.NonFTEU
			}
			continue
		}
		indexes[phone.ID] = len(dst.Phones)
		dst.Phones = append(dst.Phones, phone)
	}
	dst.PhoneListPresent = dst.PhoneListPresent || src.PhoneListPresent
	if src.RawPhoneCount > dst.RawPhoneCount {
		dst.RawPhoneCount = src.RawPhoneCount
	}
	if src.InvalidPhoneCount > dst.InvalidPhoneCount {
		dst.InvalidPhoneCount = src.InvalidPhoneCount
	}
}

func finishWebSMS(ctx context.Context, state *WebVerification, phoneID int64, send func(context.Context, string, int64) error) error {
	if err := send(ctx, "sms", phoneID); err != nil {
		if ctx.Err() != nil {
			return err
		}
		state.DeliveryFailed = true
	}
	return nil
}

// RequestWebVerification sends once for the existing challenge. It never signs
// in again or falls back to another recipient after an ambiguous send result.
func (c *Client) RequestWebVerification(ctx context.Context, session Session, method string, phoneID int64) (result Session, err error) {
	result = session
	result.WebVerification = cloneWebVerification(session.WebVerification)
	op, err := c.newOperationForContext(ctx, &result)
	if err != nil {
		return result, err
	}
	defer op.persist(&result)
	err = op.sendWebVerification(ctx, method, phoneID)
	return result, err
}

func (op *operation) sendWebVerification(ctx context.Context, method string, phoneID int64) error {
	v := op.session.WebVerification
	if v == nil {
		v = &WebVerification{}
		op.session.WebVerification = v
	}
	return sendVerification(ctx, v, method, phoneID, func(ctx context.Context, httpMethod, path string, payload any) (responseData, error) {
		return op.request(ctx, "request "+method+" two-factor code", httpMethod, op.endpoints.Auth+path, payload, op.authHeaders())
	})
}

type verificationRequest func(context.Context, string, string, any) (responseData, error)

func sendVerification(ctx context.Context, v *WebVerification, method string, phoneID int64, request verificationRequest) error {
	if method == "trusted_device" {
		method = "device"
	}
	if trustedDeviceVerification(ctx) && method != "device" {
		return operationError("select trusted-device verification", ErrInvalidConfig, 0, nil)
	}
	if method != "sms" && method != "device" {
		return operationError("select two-factor method", ErrInvalidConfig, 0, nil)
	}
	if trustedDeviceVerification(ctx) {
		v.Method, v.PhoneID, v.Sent, v.DeliveryStatus, v.DeliveryFailed = "device", 0, false, 0, false
		v.VerificationOwner = "local_virtual_device"
		v.LocalCodeEligible = true
		return nil
	}
	var payload any
	path := "/verify/trusteddevice/securitycode"
	if method == "sms" {
		if _, ok := v.selectedPhone(phoneID); !ok {
			return operationError("select trusted phone", ErrInvalidConfig, 0, nil)
		}
		if v.SMSHidden {
			return operationError("SMS resend not offered", ErrService, http.StatusConflict, nil)
		}
		path = "/verify/phone"
		payload = map[string]any{"phoneNumber": map[string]any{"id": phoneID}, "mode": "sms"}
	} else {
		phoneID = 0
	}
	if now := time.Now(); now.Before(v.RequestAfter) {
		return &Error{Op: "request two-factor code cooldown", Kind: ErrService, StatusCode: http.StatusTooManyRequests, RetryAfter: v.RequestAfter.Sub(now)}
	}
	// Reserve before I/O: a timeout may still have delivered a message.
	v.RequestAfter = time.Now().Add(time.Minute)
	v.Method, v.PhoneID, v.Sent, v.DeliveryStatus, v.DeliveryFailed = method, phoneID, false, 0, false
	if method == "sms" {
		v.VerificationOwner = "sms"
	} else {
		v.VerificationOwner = "external_device"
	}
	r, err := request(ctx, http.MethodPut, path, payload)
	v.DeliveryStatus = r.status
	if r.status == http.StatusPreconditionFailed && method == "device" {
		parsed := decodeWebVerification(r.body)
		if len(parsed.Phones) > 0 {
			v.Phones = parsed.Phones
			v.PhoneListPresent = parsed.PhoneListPresent
			v.RawPhoneCount = parsed.RawPhoneCount
			v.OptionsSource = "device_response"
			v.SMSHidden = parsed.SMSHidden
			v.SelectedPhonePresent = parsed.SelectedPhonePresent
			v.AutomaticSMS = parsed.AutomaticSMS
			if parsed.SelectedPhonePresent && !trustedDeviceVerification(ctx) {
				v.PhoneID = parsed.PhoneID
				v.Method = "sms"
				v.VerificationOwner = "sms"
			}
		}
	}
	if delay := parseRetryAfter(r.header.Get("Retry-After"), time.Now()); delay > 0 {
		v.RequestAfter = maxTime(v.RequestAfter, time.Now().Add(delay))
	}
	if err != nil {
		return err
	}
	if r.status == http.StatusMethodNotAllowed && method == "device" {
		// Some Apple device flows dispatch during sign-in and reject a resend.
		// Keep the input usable, while explicitly not claiming a confirmed send.
		return nil
	}
	if r.status != http.StatusOK && r.status != http.StatusNoContent && r.status != http.StatusAccepted {
		return r.operationError("request "+method+" two-factor code", ErrService, nil)
	}
	var envelope struct {
		ServiceErrors []json.RawMessage `json:"serviceErrors"`
		Success       json.RawMessage   `json:"success"`
	}
	trimmed := bytes.TrimSpace(r.body)
	if r.status == http.StatusOK && len(trimmed) > 0 && (trimmed[0] != '{' || json.Unmarshal(trimmed, &envelope) != nil) {
		return r.operationError("request "+method+" two-factor code", ErrInvalidResponse, nil)
	}
	if r.status == http.StatusAccepted && len(trimmed) > 0 && trimmed[0] == '{' {
		_ = json.Unmarshal(trimmed, &envelope)
	}
	if len(envelope.ServiceErrors) > 0 || bytes.Equal(envelope.Success, []byte("false")) || bytes.Equal(envelope.Success, []byte("0")) || responseServiceCode(r.body) != "" && responseServiceCode(r.body) != "0" {
		return r.operationError("request "+method+" two-factor code", ErrService, nil)
	}
	v.Sent = true
	return nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func decodeWebVerification(body []byte) *WebVerification {
	state := &WebVerification{Method: "device", OptionsSource: "unrecognized"}
	var roots []map[string]json.RawMessage
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) == nil && root != nil {
		roots = append(roots, root)
		state.OptionsSource = "json"
	} else {
		z := html.NewTokenizer(bytes.NewReader(body))
		for {
			kind := z.Next()
			if kind == html.ErrorToken {
				break
			}
			if kind != html.StartTagToken {
				continue
			}
			token := z.Token()
			if token.Data != "script" {
				continue
			}
			id, class, mime := "", "", ""
			for _, a := range token.Attr {
				if a.Key == "id" {
					id = a.Val
				}
				if a.Key == "class" {
					class = a.Val
				}
				if a.Key == "type" {
					mime = a.Val
				}
			}
			bootClass := false
			for _, name := range strings.Fields(class) {
				bootClass = bootClass || name == "boot_args"
			}
			if id != "app_config" && id != "boot_args" && !(bootClass && mime == "application/json") {
				continue
			}
			var candidate map[string]json.RawMessage
			if z.Next() != html.TextToken || json.Unmarshal(z.Text(), &candidate) != nil {
				continue
			}
			roots = append(roots, candidate)
			state.OptionsSource = "html_boot"
		}
	}
	seen := map[int64]bool{}
	parsePhone := func(raw json.RawMessage) (TrustedPhone, bool) {
		var entry map[string]json.RawMessage
		if json.Unmarshal(raw, &entry) != nil {
			return TrustedPhone{}, false
		}
		text := string(entry["id"])
		if len(text) > 0 && text[0] == '"' {
			if json.Unmarshal(entry["id"], &text) != nil {
				return TrustedPhone{}, false
			}
		}
		id, err := strconv.ParseInt(text, 10, 64)
		if err != nil || id < 0 || id > 9007199254740991 {
			return TrustedPhone{}, false
		}
		var mode string
		_ = json.Unmarshal(entry["pushMode"], &mode)
		if mode != "" && !strings.EqualFold(mode, "sms") {
			return TrustedPhone{}, false
		}
		phone := TrustedPhone{ID: id}
		var nonFTEU bool
		if json.Unmarshal(entry["nonFTEU"], &nonFTEU) == nil {
			phone.NonFTEU = &nonFTEU
		}
		_ = json.Unmarshal(entry["lastTwoDigits"], &phone.LastTwoDigits)
		for _, key := range []string{"numberWithDialCode", "obfuscatedNumber", "phoneNumber", "number"} {
			var masked string
			if json.Unmarshal(entry[key], &masked) == nil {
				masked = safeWebMaskedPhone(masked)
				if masked != "" {
					phone.Number = masked
					break
				}
			}
		}
		tail := phone.LastTwoDigits
		if len(tail) != 2 || tail[0] < '0' || tail[0] > '9' || tail[1] < '0' || tail[1] > '9' {
			phone.LastTwoDigits = ""
		}
		return phone, true
	}
	addPhone := func(p TrustedPhone) {
		if !seen[p.ID] && len(state.Phones) < 20 {
			seen[p.ID] = true
			state.Phones = append(state.Phones, p)
		}
	}
	seenDeviceNames := map[string]bool{}
	addDeviceName := func(raw string) {
		clean := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, raw))
		if clean == "" {
			return
		}
		runes := []rune(clean)
		if len(runes) > 64 {
			clean = string(runes[:64])
		}
		if !seenDeviceNames[clean] && len(state.TrustedDeviceNames) < 10 {
			seenDeviceNames[clean] = true
			state.TrustedDeviceNames = append(state.TrustedDeviceNames, clean)
		}
	}
	var walk func(map[string]json.RawMessage, int, bool)
	walk = func(node map[string]json.RawMessage, depth int, phoneContext bool) {
		if depth > 8 || len(state.Phones) >= 20 {
			return
		}
		var route string
		if json.Unmarshal(node["authInitialRoute"], &route) == nil && route == "/auth/verify/phone" {
			state.InitialPhoneRoute = true
		}
		var hidden bool
		if json.Unmarshal(node["hideSendSMSCodeOption"], &hidden) == nil && hidden {
			state.SMSHidden = true
		}
		if rawNoTrusted, ok := node["noTrustedDevices"]; ok {
			var noTrusted *bool
			if json.Unmarshal(rawNoTrusted, &noTrusted) == nil && noTrusted != nil {
				if *noTrusted {
					state.NoTrustedDevices = true
				} else {
					state.HasTrustedDevices = true
				}
			}
		}
		if raw, ok := node["trustedDevices"]; ok {
			var list []map[string]json.RawMessage
			if json.Unmarshal(raw, &list) == nil {
				if len(list) > 0 {
					state.HasTrustedDevices = true
				}
				if len(list) > state.TrustedDeviceCount {
					state.TrustedDeviceCount = len(list)
				}
				for _, dev := range list {
					for _, key := range []string{"name", "deviceName", "modelName", "qualifiedName"} {
						var label string
						if json.Unmarshal(dev[key], &label) == nil && strings.TrimSpace(label) != "" {
							addDeviceName(label)
							break
						}
					}
				}
			}
		}
		if raw, ok := node["trustedPhoneNumbers"]; ok {
			state.PhoneListPresent = true
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil {
				state.RawPhoneCount += len(list)
				for _, entry := range list {
					if p, ok := parsePhone(entry); ok {
						addPhone(p)
					} else {
						state.InvalidPhoneCount++
					}
				}
			}
		}
		if phoneContext {
			for _, key := range []string{"trustedPhoneNumber", "phoneNumber"} {
				if p, ok := parsePhone(node[key]); ok {
					addPhone(p)
					state.PhoneID = p.ID
					state.SelectedPhonePresent = true
					var success bool
					var numeric int
					if json.Unmarshal(node["success"], &success) == nil && success || json.Unmarshal(node["success"], &numeric) == nil && numeric == 1 {
						state.AutomaticSMS = true
					}
				}
			}
		}
		for _, key := range []string{"bootData", "direct", "twoSV", "trustedDeviceVerification", "phoneNumberVerification", "authFactors"} {
			var child map[string]json.RawMessage
			if json.Unmarshal(node[key], &child) == nil {
				walk(child, depth+1, phoneContext || key == "phoneNumberVerification")
			}
		}
	}
	for _, root := range roots {
		walk(root, 0, false)
	}
	if state.selectedPhoneImpliesSMS() {
		state.Method = "sms"
	} else if state.InitialPhoneRoute {
		if len(state.Phones) == 1 {
			state.Method = "sms"
			state.PhoneID = state.Phones[0].ID
		} else if len(state.Phones) > 1 {
			state.Method = ""
		}
	}
	return state
}

func safeWebMaskedPhone(value string) string {
	value = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, value))
	if value == "" || len([]rune(value)) > 64 {
		return ""
	}
	digits, masked := 0, false
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '*' || r == '•' || r == 'x' || r == 'X' || r == '●' || r == '·':
			masked = true
		}
	}
	if !masked || digits > 7 {
		return ""
	}
	return value
}

func (v *WebVerification) selectedPhoneImpliesSMS() bool {
	if v == nil || !v.SelectedPhonePresent {
		return false
	}
	return v.AutomaticSMS || v.SMSHidden || v.InitialPhoneRoute || v.NoTrustedDevices
}
