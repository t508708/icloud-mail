package applenative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"howett.net/plist"
)

const (
	authKitPostDataURL = "https://gsas.apple.com/grandslam/GsService2/postdata"
	authKitDevicesURL  = "https://gsa.apple.com/appleid/account/manage/security/devices/summary"
	authKitDeviceBase  = "https://gsa.apple.com/appleid/account/manage/security/devices/"
	authKitCircleURL   = "https://gsa.apple.com/grandslam/GsService2/circle"
	TokenAppleIDAuth   = "com.apple.gs.appleid.auth"
)

var (
	ErrDeviceRegistration     = errors.New("DEVICE_REGISTRATION_FAILED")
	ErrDeviceRemoveFailed     = errors.New("DEVICE_REMOVE_FAILED")
	ErrDeviceIdentityRequired = errors.New("DEVICE_IDENTITY_REFRESH_REQUIRED")
	ErrDevicePermission       = errors.New("DEVICE_PERMISSION_DENIED")
	ErrCircleProtocol         = errors.New("CIRCLE_PROTOCOL_ERROR")
)

type AccountDevice struct {
	ID                        string `json:"id"`
	Name                      string `json:"name"`
	ModelName                 string `json:"model_name"`
	DeviceClass               string `json:"device_class,omitempty"`
	IconURL                   string `json:"icon_url,omitempty"`
	OSVersion                 string `json:"os_version,omitempty"`
	LastUpdated               string `json:"last_updated,omitempty"`
	DeviceFingerprint         string `json:"device_fingerprint,omitempty"`
	IdentityFingerprint       string `json:"-"`
	SharedAccountCount        int    `json:"shared_account_count,omitempty"`
	CurrentDevice             bool   `json:"current_device"`
	SerialNumber              string `json:"-"`
	SerialSuffix              string `json:"serial_suffix"`
	IsTrustedDevice           bool   `json:"is_trusted_device"`
	SupportsVerificationCodes bool   `json:"supports_verification_codes"`
}

func sanitizeAppleDeviceIconURL(raw string) string {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return ""
		}
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u == nil || u.Opaque != "" {
		return ""
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" || strings.Contains(u.Host, ":") {
		return ""
	}
	host := u.Hostname()
	if !strings.EqualFold(host, "appleid.cdn-apple.com") && !strings.EqualFold(host, "statici.icloud.com") {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/") {
		return ""
	}
	return u.String()
}

func maskSerialSuffix(serial string) string {
	s := strings.TrimSpace(serial)
	if len(s) <= 4 {
		return s
	}
	return s[len(s)-4:]
}

func (c *GSAClient) applyAuthKitDeviceHeaders(req *http.Request, anisette map[string]string) {
	for key, value := range anisette {
		req.Header.Set(key, value)
	}
	if ci := normalizeGSAAuthKitClientInfo(req.Header.Get("X-Mme-Client-Info")); ci != "" {
		req.Header.Set("X-Mme-Client-Info", ci)
	}
	persona := devicePersonaFromHeaders(anisette)
	if ua := normalizeGSAUserAgent(persona.HardwareProfile.AKDUserAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	} else if ua := normalizeGSAUserAgent(req.Header.Get("User-Agent")); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", acceptLanguageHeader(persona.Route.Language, ""))
}

func mapPostDataGSAStatusError(err error) error {
	if err == nil {
		return nil
	}
	var statusErr *GSAStatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		switch statusErr.Code {
		case -22411, -22406, -20101:
			return fmt.Errorf("%w: %w", ErrDeviceIdentityRequired, statusErr)
		}
	}
	if errors.Is(err, ErrInvalidCredentials) {
		return fmt.Errorf("%w: %w", ErrDeviceIdentityRequired, err)
	}
	return err
}

// RegisterDevice submits Apple's AuthKit postdata liveness & PushToken registration.
func (c *GSAClient) RegisterDevice(ctx context.Context, adsid, heartbeat, deviceName string, pushToken []byte) error {
	for _, r := range deviceName {
		if unicode.IsControl(r) {
			return ErrDeviceRegistration
		}
	}
	deviceName = strings.TrimSpace(deviceName)
	if adsid == "" || heartbeat == "" || deviceName == "" || !utf8.ValidString(deviceName) || utf8.RuneCountInString(deviceName) > 64 || len(pushToken) != 32 {
		return ErrDeviceRegistration
	}
	var (
		headerErr error
		lastBody  []byte
	)
	defer func() { clear(lastBody) }()

	resp, err := doNativeWithTransientRetry(ctx, c.client, false, func() (*http.Request, error) {
		anisette, hErr := c.Headers(ctx)
		if hErr != nil {
			headerErr = hErr
			return nil, hErr
		}
		route := ResolveServiceRoute(anisette)
		locale := route.Locale
		partition := route.Partition
		signinPartition := 0
		if partition == "1" {
			signinPartition = 1
		}
		body, mErr := plist.Marshal(map[string]any{
			"Header": map[string]any{"Version": "1.0.1"},
			"Request": map[string]any{
				"dn":              deviceName,
				"event":           "liveness",
				"loc":             locale,
				"services":        []string{"icloud"},
				"cfuids":          []string{},
				"cdpStatus":       false,
				"circleStatus":    false,
				"otStatus":        false,
				"rep":             1,
				"ut":              1,
				"signinPartition": signinPartition,
				"ptkn":            strings.ToUpper(hex.EncodeToString(pushToken)),
			},
		}, plist.XMLFormat)
		if mErr != nil {
			return nil, mErr
		}
		clear(lastBody)
		lastBody = body
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, authKitPostDataURL, bytes.NewReader(body))
		if reqErr != nil {
			return nil, reqErr
		}
		req.GetBody = nil
		c.applyAuthKitDeviceHeaders(req, anisette)
		req.Header.Set("Content-Type", "text/x-xml-plist")
		req.Header.Set("X-Apple-HB-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+heartbeat)))
		req.Header.Set("X-Apple-I-UrlSwitch-Info", base64.StdEncoding.EncodeToString([]byte(adsid+":postdata")))
		req.Header.Set("X-Apple-I-Service-Type", "icloud")
		req.Header.Set("X-Apple-I-Device-Configuration-Mode", "0")
		req.Header.Set("X-Apple-I-DeviceUserMode", "0")
		req.Header.Set("X-Apple-Requested-Partition", partition)
		if offset := lookupFamilyHeader(anisette, "X-Apple-I-TimeZone-Offset"); offset != "" {
			req.Header.Set("X-Apple-I-TimeZone-Offset", offset)
		} else if offset := routeTimezoneOffset(route, time.Now()); offset != "" {
			req.Header.Set("X-Apple-I-TimeZone-Offset", offset)
		}
		req.Header.Set("X-Apple-I-Device-Type", "1")
		req.Header.Set("X-Apple-I-CDP-Status", "false")
		req.Header.Set("X-Apple-I-OT-Status", "false")
		return req, nil
	})
	if err != nil {
		if headerErr != nil {
			return headerErr
		}
		if errors.Is(err, errNativeRequestBuild) {
			return ErrDeviceRegistration
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUpstreamService
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusMisdirectedRequest:
		return ErrDeviceIdentityRequired
	case http.StatusForbidden:
		return ErrDevicePermission
	case http.StatusTooManyRequests:
		return retryError(ErrRateLimited, resp.Header)
	}
	if resp.StatusCode/100 != 2 {
		return newGSAProtocolError("device_postdata", "", "/grandslam/GsService2/postdata", resp.StatusCode, resp.Header, strconv.Itoa(resp.StatusCode), "http_status_error", ErrUpstreamService)
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	if err != nil || len(reply) > maxFamilyReplyBytes {
		return newGSAProtocolError("device_postdata", "", "/grandslam/GsService2/postdata", resp.StatusCode, resp.Header, "", "read_error", ErrUpstreamService)
	}
	defer clear(reply)
	if len(bytes.TrimSpace(reply)) == 0 {
		return nil
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(reply, &doc); err != nil || doc == nil {
		return newGSAProtocolError("device_postdata", "", "/grandslam/GsService2/postdata", resp.StatusCode, resp.Header, "", "invalid_plist_body", ErrUpstreamService)
	}
	if inner, present := doc["Response"]; present {
		doc = familyObject(inner)
		if doc == nil {
			return newGSAProtocolError("device_postdata", "", "/grandslam/GsService2/postdata", resp.StatusCode, resp.Header, "", "missing_response", ErrUpstreamService)
		}
	}
	if msg := familyString(doc["localizedError"]); msg != "" {
		return ErrDeviceRegistration
	}
	if _, present := doc["Status"]; present {
		_, err := gsaStatus(doc)
		return mapPostDataGSAStatusError(err)
	}
	if _, present := doc["ec"]; present {
		_, err := gsaStatus(doc)
		return mapPostDataGSAStatusError(err)
	}
	return nil
}

// ListAccountDevices fetches the account's trusted device summary from Apple AuthKit.
func (c *GSAClient) ListAccountDevices(ctx context.Context, adsid, identityToken string) ([]AccountDevice, error) {
	if adsid == "" || identityToken == "" {
		return nil, ErrDeviceIdentityRequired
	}
	var headerErr error
	resp, err := doNativeWithTransientRetry(ctx, c.client, true, func() (*http.Request, error) {
		anisette, hErr := c.Headers(ctx)
		if hErr != nil {
			headerErr = hErr
			return nil, hErr
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, authKitDevicesURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		c.applyAuthKitDeviceHeaders(req, anisette)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Apple-Identity-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+identityToken)))
		return req, nil
	})
	if err != nil {
		if headerErr != nil {
			return nil, headerErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstreamService
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrDeviceIdentityRequired
	case http.StatusForbidden:
		return nil, ErrDevicePermission
	case http.StatusTooManyRequests:
		return nil, retryError(ErrRateLimited, resp.Header)
	}
	if resp.StatusCode/100 != 2 {
		return nil, newGSAProtocolError("device_list", "", "/appleid/account/manage/security/devices/summary", resp.StatusCode, resp.Header, strconv.Itoa(resp.StatusCode), "http_status_error", ErrUpstreamService)
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	if err != nil || len(reply) > maxFamilyReplyBytes {
		return nil, newGSAProtocolError("device_list", "", "/appleid/account/manage/security/devices/summary", resp.StatusCode, resp.Header, "", "read_error", ErrUpstreamService)
	}
	defer clear(reply)
	var envelope struct {
		ManageDevices *struct {
			Devices []struct {
				ID                        string `json:"id"`
				Name                      string `json:"name"`
				ModelName                 string `json:"modelName"`
				ModelDisplayName          string `json:"modelDisplayName"`
				DeviceClass               string `json:"deviceClass"`
				QualifiedDeviceClass      string `json:"qualifiedDeviceClass"`
				ListImageLocation2x       string `json:"listImageLocation2x"`
				ListImageLocation         string `json:"listImageLocation"`
				InfoboxImageLocation2x    string `json:"infoboxImageLocation2x"`
				InfoboxImageLocation      string `json:"infoboxImageLocation"`
				OSVersion                 string `json:"osVersion"`
				SWVersion                 string `json:"swVersion"`
				OperatingSystemVersion    string `json:"operatingSystemVersion"`
				LastModified              any    `json:"lastModified"`
				LastUpdatedDate           any    `json:"lastUpdatedDate"`
				CurrentDevice             bool   `json:"currentDevice"`
				SerialNumber              string `json:"serialNumber"`
				IsTrustedDevice           bool   `json:"isTrustedDevice"`
				SupportsVerificationCodes bool   `json:"supportsVerificationCodes"`
			} `json:"devices"`
		} `json:"manageDevices"`
	}
	if err := json.Unmarshal(reply, &envelope); err != nil {
		return nil, newGSAProtocolError("device_list", "", "/appleid/account/manage/security/devices/summary", resp.StatusCode, resp.Header, "", "invalid_json_body", ErrUpstreamService)
	}
	if envelope.ManageDevices == nil {
		return nil, newGSAProtocolError("device_list", "", "/appleid/account/manage/security/devices/summary", resp.StatusCode, resp.Header, "", "missing_manage_devices", ErrUpstreamService)
	}
	devices := make([]AccountDevice, 0, len(envelope.ManageDevices.Devices))
	for _, item := range envelope.ManageDevices.Devices {
		model := strings.TrimSpace(item.ModelName)
		if model == "" {
			model = strings.TrimSpace(item.ModelDisplayName)
		}
		if strings.EqualFold(model, "Windows") && strings.EqualFold(strings.TrimSpace(item.Name), "Windows") {
			if display := strings.TrimSpace(item.ModelDisplayName); display != "" {
				model = display
			}
		}
		osVersion := ""
		for _, value := range []string{item.OSVersion, item.SWVersion, item.OperatingSystemVersion} {
			if osVersion = strings.TrimSpace(value); osVersion != "" {
				break
			}
		}
		updated := deviceLastUpdated(item.LastModified)
		if updated == "" {
			updated = deviceLastUpdated(item.LastUpdatedDate)
		}
		fingerprint := ""
		if id := strings.TrimSpace(item.ID); id != "" {
			sum := sha256.Sum256([]byte(id))
			fingerprint = strings.ToUpper(hex.EncodeToString(sum[:3]))
		}
		identityFingerprint := ""
		if serial := strings.TrimSpace(item.SerialNumber); len(serial) >= 10 && !strings.ContainsAny(serial, "*•") {
			sum := sha256.Sum256([]byte("apple-device-serial:" + strings.ToUpper(serial)))
			identityFingerprint = hex.EncodeToString(sum[:])
		}
		deviceClass := strings.TrimSpace(item.DeviceClass)
		if deviceClass == "" {
			deviceClass = strings.TrimSpace(item.QualifiedDeviceClass)
		}
		iconURL := ""
		for _, candidate := range []string{
			item.ListImageLocation2x,
			item.ListImageLocation,
			item.InfoboxImageLocation2x,
			item.InfoboxImageLocation,
		} {
			if sanitized := sanitizeAppleDeviceIconURL(candidate); sanitized != "" {
				iconURL = sanitized
				break
			}
		}
		devices = append(devices, NormalizeAccountDeviceDisplay(AccountDevice{
			ID:                        strings.TrimSpace(item.ID),
			Name:                      strings.TrimSpace(item.Name),
			ModelName:                 model,
			DeviceClass:               deviceClass,
			IconURL:                   iconURL,
			OSVersion:                 osVersion,
			LastUpdated:               updated,
			DeviceFingerprint:         fingerprint,
			IdentityFingerprint:       identityFingerprint,
			CurrentDevice:             item.CurrentDevice,
			SerialNumber:              strings.TrimSpace(item.SerialNumber),
			SerialSuffix:              maskSerialSuffix(item.SerialNumber),
			IsTrustedDevice:           item.IsTrustedDevice,
			SupportsVerificationCodes: item.SupportsVerificationCodes,
		}))
	}
	return devices, nil
}

func deviceLastUpdated(value any) string {
	switch value := value.(type) {
	case string:
		return strings.TrimSpace(value)
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return ""
	}
}

// GetAccountDeviceDetail fetches one device detail document using a strict allowlisted URL.
func (c *GSAClient) GetAccountDeviceDetail(ctx context.Context, adsid, identityToken, deviceID string) (map[string]any, error) {
	deviceID = strings.TrimSpace(deviceID)
	if adsid == "" || identityToken == "" || deviceID == "" || strings.ContainsAny(deviceID, "/?#\\ ") {
		return nil, ErrUpstreamService
	}
	endpoint := authKitDeviceBase + url.PathEscape(deviceID)
	var headerErr error
	resp, err := doNativeWithTransientRetry(ctx, c.client, true, func() (*http.Request, error) {
		anisette, hErr := c.Headers(ctx)
		if hErr != nil {
			headerErr = hErr
			return nil, hErr
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		c.applyAuthKitDeviceHeaders(req, anisette)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Apple-Identity-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+identityToken)))
		return req, nil
	})
	if err != nil {
		if headerErr != nil {
			return nil, headerErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstreamService
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrDeviceIdentityRequired
	case http.StatusForbidden:
		return nil, ErrDevicePermission
	case http.StatusTooManyRequests:
		return nil, retryError(ErrRateLimited, resp.Header)
	}
	if resp.StatusCode/100 != 2 {
		return nil, newGSAProtocolError("device_detail", "", "/appleid/account/manage/security/devices", resp.StatusCode, resp.Header, strconv.Itoa(resp.StatusCode), "http_status_error", ErrUpstreamService)
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	if err != nil || len(reply) > maxFamilyReplyBytes {
		return nil, newGSAProtocolError("device_detail", "", "/appleid/account/manage/security/devices", resp.StatusCode, resp.Header, "", "read_error", ErrUpstreamService)
	}
	defer clear(reply)
	var doc map[string]any
	if err := json.Unmarshal(reply, &doc); err != nil {
		return nil, newGSAProtocolError("device_detail", "", "/appleid/account/manage/security/devices", resp.StatusCode, resp.Header, "", "invalid_json_body", ErrUpstreamService)
	}
	return doc, nil
}

// RemoveAccountDevice removes one trusted device from the Apple ID security device list.
func (c *GSAClient) RemoveAccountDevice(ctx context.Context, adsid, identityToken, deviceID string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || len(deviceID) > 256 || !utf8.ValidString(deviceID) {
		return ErrDeviceRemoveFailed
	}
	for _, r := range deviceID {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '/' || r == '?' || r == '#' || r == '\\' {
			return ErrDeviceRemoveFailed
		}
	}
	if adsid == "" || identityToken == "" {
		return ErrDeviceIdentityRequired
	}
	var headerErr error
	resp, err := doNativeWithTransientRetry(ctx, c.client, false, func() (*http.Request, error) {
		anisette, hErr := c.Headers(ctx)
		if hErr != nil {
			headerErr = hErr
			return nil, hErr
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodDelete, authKitDeviceBase+url.PathEscape(deviceID), nil)
		if reqErr != nil {
			return nil, reqErr
		}
		c.applyAuthKitDeviceHeaders(req, anisette)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Apple-Identity-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+identityToken)))
		return req, nil
	})
	if err != nil {
		if headerErr != nil {
			return headerErr
		}
		if errors.Is(err, errNativeRequestBuild) {
			return ErrDeviceRemoveFailed
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUpstreamService
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxFamilyReplyBytes))

	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound:
		return nil
	case http.StatusUnauthorized:
		return ErrDeviceIdentityRequired
	case http.StatusForbidden:
		return ErrDevicePermission
	case http.StatusTooManyRequests:
		return retryError(ErrRateLimited, resp.Header)
	}
	if resp.StatusCode/100 == 2 {
		return nil
	}
	return newGSAProtocolError("device_remove", "", "/appleid/account/manage/security/devices", resp.StatusCode, resp.Header, strconv.Itoa(resp.StatusCode), "http_status_error", ErrUpstreamService)
}

type CircleStepRequest struct {
	ADSID       string
	Token       string
	Responder   bool
	Transaction string
	Step        int
	IDMSData    string
	PAKE        string
	PushToken   []byte
	ErrorCode   *int
}

// CircleStepError retains numeric diagnostics without exposing upstream text.
type CircleStepError struct {
	HTTPStatus      int
	Code            *int
	DeliveryUnknown bool
	Err             error
}

func (e *CircleStepError) Error() string { return "CIRCLE_STEP_FAILED" }
func (e *CircleStepError) Unwrap() error { return e.Err }

// SendCircleStep transmits one Circle pairing message (step 0..5) to Apple AuthKit.
func (c *GSAClient) SendCircleStep(ctx context.Context, input CircleStepRequest) error {
	if input.ADSID == "" || input.Token == "" || input.Transaction == "" || len(input.PushToken) != 32 {
		return ErrCircleProtocol
	}
	anisette, err := c.Headers(ctx)
	if err != nil {
		return err
	}
	reqMap := map[string]any{
		"atxid":      input.Transaction,
		"circlestep": input.Step,
		"pakedata":   input.PAKE,
		"ptkn":       strings.ToUpper(hex.EncodeToString(input.PushToken)),
	}
	if input.Step != 0 && input.IDMSData != "" {
		reqMap["idmsdata"] = input.IDMSData
	}
	if input.ErrorCode != nil {
		reqMap["ec"] = *input.ErrorCode
	}
	body, err := plist.Marshal(map[string]any{
		"Header":  map[string]any{"Version": "1.0.1"},
		"Request": reqMap,
	}, plist.XMLFormat)
	if err != nil {
		return ErrCircleProtocol
	}
	defer clear(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authKitCircleURL, bytes.NewReader(body))
	if err != nil {
		return ErrCircleProtocol
	}
	req.GetBody = nil
	c.applyAuthKitDeviceHeaders(req, anisette)
	req.Header.Set("Content-Type", "text/x-xml-plist")
	if req.Header.Get("X-Apple-I-Device-Configuration-Mode") == "" {
		req.Header.Set("X-Apple-I-Device-Configuration-Mode", "0")
	}
	if req.Header.Get("X-Apple-I-DeviceUserMode") == "" {
		req.Header.Set("X-Apple-I-DeviceUserMode", "0")
	}
	if req.Header.Get("X-Apple-I-TimeZone-Offset") == "" {
		offset := routeTimezoneOffset(ResolveServiceRoute(anisette), time.Now())
		if offset == "" {
			offset = "0"
		}
		req.Header.Set("X-Apple-I-TimeZone-Offset", offset)
	}
	if input.Responder {
		req.Header.Set("X-Apple-HB-Token", base64.StdEncoding.EncodeToString([]byte(input.ADSID+":"+input.Token)))
	} else {
		req.Header.Set("X-Apple-Identity-Token", base64.StdEncoding.EncodeToString([]byte(input.ADSID+":"+input.Token)))
	}
	req.Header.Set("X-Apple-I-UrlSwitch-Info", base64.StdEncoding.EncodeToString([]byte(input.ADSID+":circle")))

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return &CircleStepError{DeliveryUnknown: true, Err: ctx.Err()}
		}
		return &CircleStepError{DeliveryUnknown: true, Err: ErrUpstreamService}
	}
	defer resp.Body.Close()
	failure := &CircleStepError{HTTPStatus: resp.StatusCode, Err: ErrUpstreamService, DeliveryUnknown: resp.StatusCode/100 == 2 || resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout}
	reply, readErr := io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	defer clear(reply)
	var doc map[string]any
	var parseErr error
	if readErr == nil && len(reply) <= maxFamilyReplyBytes && len(bytes.TrimSpace(reply)) != 0 {
		_, parseErr = plist.Unmarshal(reply, &doc)
		if inner, present := doc["Response"]; present {
			doc = familyObject(inner)
		}
	}
	status := familyObject(doc["Status"])
	if status == nil {
		status = doc
	}
	switch status["ec"].(type) {
	case int, int64, uint64:
		ec := int(familyInt(status["ec"]))
		failure.Code = &ec
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		failure.Err = ErrNativeSessionExpired
		return failure
	case http.StatusTooManyRequests:
		failure.Err = retryError(ErrRateLimited, resp.Header)
		return failure
	}
	if resp.StatusCode/100 != 2 {
		return failure
	}
	if readErr != nil || len(reply) > maxFamilyReplyBytes {
		return failure
	}
	if len(bytes.TrimSpace(reply)) == 0 {
		return nil
	}
	if parseErr != nil || doc == nil {
		return failure
	}
	if _, present := doc["Status"]; present || status["ec"] != nil {
		if _, err := gsaStatus(doc); err != nil {
			failure.Err = err
			failure.DeliveryUnknown = failure.Code == nil
			return failure
		}
	}
	return nil
}
