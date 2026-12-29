package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SidecarNACHardware supplies optional Intel Mac attributes when an explicit
// factory-paired SerialNumber + MLB tuple is configured for NAC signing.
type SidecarNACHardware struct {
	SerialNumber    string `json:"serial_number,omitempty"`
	DeviceID        string `json:"device_id,omitempty"`
	IdentityVersion int    `json:"identity_version,omitempty"`
	ProductName     string `json:"product_name,omitempty"`
	BoardID         string `json:"board_id,omitempty"`
	OSBuild         string `json:"os_build,omitempty"`
	MACAddressHex   string `json:"mac_address_hex,omitempty"`
	MLB             string `json:"mlb,omitempty"`
	ROMHex          string `json:"rom_hex,omitempty"`
}

// SidecarNACAttestation bundles the signed X-Mme-Nas-Qualify payload together
// with the Intel Mac hardware persona attested inside the NAC blob.
type SidecarNACAttestation struct {
	Validation     []byte
	ProductName    string
	BoardID        string
	OSBuild        string
	SerialNumber   string
	PlatformUUID   string
	Engine         string
	HardwareSource string
}

type nacResponse struct {
	Available      bool   `json:"available"`
	Reason         string `json:"reason"`
	Engine         string `json:"engine"`
	HardwareSource string `json:"hardware_source"`
	ValidationB64  string `json:"validation_b64"`
	ProductName    string `json:"product_name"`
	BoardID        string `json:"board_id"`
	OSBuild        string `json:"os_build"`
	SerialNumber   string `json:"serial_number"`
	PlatformUUID   string `json:"platform_uuid"`
}

const (
	NACReasonOABSAccountMismatch = "nac_oabs_account_mismatch"
	NACReasonOABSSharedDisabled  = "nac_oabs_shared_disabled"
)

var allowedNACReasons = map[string]struct{}{
	"nac_asset_not_mounted":           {},
	"nac_binary_hash_mismatch":        {},
	"nac_hardware_required":           {},
	"nac_hardware_enc_unavailable":    {},
	"nac_oabs_code_required":          {},
	"nac_oabs_invalid":                {},
	"nac_oabs_invalid_magic":          {},
	"nac_oabs_decrypt_failed":         {},
	"nac_oabs_invalid_protobuf":       {},
	"nac_oabs_missing_required_field": {},
	NACReasonOABSAccountMismatch:      {},
	NACReasonOABSSharedDisabled:       {},
	"nac_mode_invalid":                {},
	"nac_unavailable":                 {},
	"nac_stdin_read_failed":           {},
	"nac_invalid_request_json":        {},
	"nac_proxy_config_failed":         {},
	"nac_cert_fetch_failed":           {},
	"nac_request_blob_failed":         {},
	"nac_session_init_failed":         {},
	"nac_key_establish_failed":        {},
	"nac_mint_failed":                 {},
	"nac_native_open_failed":          {},
	"nac_native_init_failed":          {},
	"nac_native_establish_failed":     {},
	"nac_native_sign_failed":          {},
	"nac_xnu_encrypt_failed":          {},
	"nac_helper_failed":               {},
	"nac_sidecar_unconfigured":        {},
	"nac_account_key_missing":         {},
	"nac_sidecar_proxy_required":      {},
	"nac_sidecar_request_failed":      {},
	"nac_sidecar_response_failed":     {},
	"nac_sidecar_response_invalid":    {},
	"nac_sidecar_validation_invalid":  {},
	"nac_account_unavailable":         {},
	"nac_not_requested":               {},
}

func isAllowedNACSidecarHTTPReason(reason string) bool {
	if !strings.HasPrefix(reason, "nac_sidecar_http_") {
		return false
	}
	codeStr := strings.TrimPrefix(reason, "nac_sidecar_http_")
	if len(codeStr) != 3 {
		return false
	}
	for _, c := range codeStr {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func sanitizeNACToken(value string) string {
	if len(value) < 1 || len(value) > 64 {
		return ""
	}
	for _, c := range value {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return ""
		}
	}
	return value
}

func sanitizeNACReason(reason string) string {
	clean := sanitizeNACToken(reason)
	if clean == "" {
		return "nac_unavailable"
	}
	if _, ok := allowedNACReasons[clean]; ok || isAllowedNACSidecarHTTPReason(clean) {
		return clean
	}
	return "nac_unavailable"
}

func FetchSidecarNACAttestation(ctx context.Context, client *http.Client, endpoint, token, accountKey, proxyURL string, hw *SidecarNACHardware) (*SidecarNACAttestation, error) {
	att, _, err := FetchSidecarNACAttestationWithDiag(ctx, client, endpoint, token, accountKey, proxyURL, hw)
	return att, err
}

// FetchSidecarNACAttestationWithDiag accepts the sidecar base URL and preserves
// a bounded reason independently of optional attestation data and transport errors.
func FetchSidecarNACAttestationWithDiag(ctx context.Context, client *http.Client, endpoint, token, accountKey, proxyURL string, hw *SidecarNACHardware) (*SidecarNACAttestation, string, error) {
	c := NewDeviceSidecarClient(endpoint, token, nil, 45*time.Second)
	if client != nil {
		c.client = client
	}
	if strings.TrimSpace(proxyURL) != "" {
		c = c.WithDeviceOptions(SidecarDeviceOptions{ProxyURL: proxyURL, RequireProxy: true})
	}
	return c.GenerateNACAttestationWithDiag(ctx, accountKey, hw)
}

// GenerateNAC requests optional Network Attestation Certificate (NAC) validation
// bytes for an account from the local device sidecar.
// When the sidecar is not configured, does not expose the NAC endpoint, or reports
// available=false, GenerateNAC gracefully degrades by returning (nil, nil).
func (c *DeviceSidecarClient) GenerateNAC(ctx context.Context, accountKey string) ([]byte, error) {
	return c.GenerateNACWithHardware(ctx, accountKey, nil)
}

func (c *DeviceSidecarClient) GenerateNACWithHardware(ctx context.Context, accountKey string, hw *SidecarNACHardware) ([]byte, error) {
	att, err := c.GenerateNACAttestation(ctx, accountKey, hw)
	if err != nil || att == nil {
		return nil, err
	}
	return att.Validation, nil
}

func (c *DeviceSidecarClient) GenerateNACAttestation(ctx context.Context, accountKey string, hw *SidecarNACHardware) (*SidecarNACAttestation, error) {
	att, _, err := c.GenerateNACAttestationWithDiag(ctx, accountKey, hw)
	return att, err
}

func (c *DeviceSidecarClient) GenerateNACAttestationWithDiag(ctx context.Context, accountKey string, hw *SidecarNACHardware) (*SidecarNACAttestation, string, error) {
	if c == nil || c.baseURL == "" {
		return nil, "nac_sidecar_unconfigured", nil
	}
	cleanKey := strings.TrimSpace(accountKey)
	if cleanKey == "" {
		return nil, "nac_account_key_missing", nil
	}
	timeout := c.timeouts.Headers
	if timeout <= 0 {
		timeout = c.timeout
	}
	if timeout < 45*time.Second {
		timeout = 45 * time.Second
	}

	reqBody := map[string]any{"account_key": cleanKey}
	if c.deviceOptions != nil {
		p, err := normalizeSidecarProxyURL(c.deviceOptions.ProxyURL)
		if err != nil {
			return nil, "nac_proxy_config_failed", err
		}
		if c.deviceOptions.RequireProxy {
			if p == "" {
				return nil, "nac_sidecar_proxy_required", ErrSidecarProxyRequired
			}
			reqBody["require_proxy"] = true
		}
		if p != "" {
			reqBody["proxy_url"] = p
		}
		upstream, err := normalizeSidecarProxyURL(c.deviceOptions.UpstreamProxyURL)
		if err != nil {
			return nil, "nac_proxy_config_failed", err
		}
		if upstream != "" {
			reqBody["upstream_proxy_url"] = upstream
		}
		if ua := strings.TrimSpace(c.deviceOptions.UserAgent); ua != "" {
			reqBody["user_agent"] = ua
		}
		if osVer := strings.TrimSpace(c.deviceOptions.OSVersion); osVer != "" {
			reqBody["os_version"] = osVer
		}
	}
	if hw != nil && *hw != (SidecarNACHardware{}) {
		mergedHW := *hw
		if c.deviceOptions != nil {
			if mergedHW.IdentityVersion == 0 && c.deviceOptions.IdentityVersion > 0 {
				mergedHW.IdentityVersion = c.deviceOptions.IdentityVersion
			}
			if mergedHW.MACAddressHex == "" && len(c.deviceOptions.MACAddress) == 6 {
				mergedHW.MACAddressHex = hex.EncodeToString(c.deviceOptions.MACAddress)
			}
			if mergedHW.ROMHex == "" && len(c.deviceOptions.MACAddress) == 6 {
				if mergedHW.IdentityVersion >= 3 {
					mergedHW.ROMHex = hex.EncodeToString(DeriveDeterministicROM(mergedHW.DeviceID, mergedHW.SerialNumber, c.deviceOptions.MACAddress))
				} else {
					mergedHW.ROMHex = hex.EncodeToString(c.deviceOptions.MACAddress)
				}
			}
		}
		reqBody["hardware"] = mergedHW
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, "nac_sidecar_request_failed", ErrSidecarFailed
	}
	defer clear(payload)

	endpoint := c.baseURL + "/v1/accounts/" + url.PathEscape(cleanKey) + "/nac"
	var data []byte
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, "nac_sidecar_request_failed", ctx.Err()
		}
		attemptCtx := ctx
		var cancel context.CancelFunc
		if timeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		req, reqErr := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if reqErr != nil {
			if cancel != nil {
				cancel()
			}
			return nil, "nac_sidecar_request_failed", ErrSidecarFailed
		}
		req.Header.Set("Content-Type", "application/json")
		if c.token != "" {
			req.Header.Set("X-Sidecar-Token", c.token)
		}
		resp, doErr := c.client.Do(req)
		if doErr != nil {
			if cancel != nil {
				cancel()
			}
			if ctx.Err() != nil {
				return nil, "nac_sidecar_request_failed", ctx.Err()
			}
			if attempt == 0 {
				continue
			}
			return nil, "nac_sidecar_request_failed", ErrSidecarFailed
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNotImplemented {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if cancel != nil {
				cancel()
			}
			return nil, "nac_sidecar_http_" + strconv.Itoa(resp.StatusCode), nil
		}
		bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		resp.Body.Close()
		if cancel != nil {
			cancel()
		}
		if readErr != nil || len(bodyBytes) > 1<<20 {
			clear(bodyBytes)
			if attempt == 0 {
				continue
			}
			return nil, "nac_sidecar_response_failed", ErrSidecarFailed
		}
		if resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout {
			clear(bodyBytes)
			if attempt == 0 {
				continue
			}
			return nil, "nac_sidecar_http_" + strconv.Itoa(resp.StatusCode), ErrSidecarFailed
		}
		if resp.StatusCode/100 != 2 {
			var failure struct {
				Error string `json:"error"`
			}
			isProxyRequired := json.Unmarshal(bodyBytes, &failure) == nil && failure.Error == "SIDECAR_PROXY_REQUIRED"
			clear(bodyBytes)
			if isProxyRequired {
				return nil, "nac_sidecar_proxy_required", ErrSidecarProxyRequired
			}
			return nil, "nac_sidecar_http_" + strconv.Itoa(resp.StatusCode), ErrSidecarFailed
		}
		data = bodyBytes
		break
	}
	defer clear(data)

	var result nacResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, "nac_sidecar_response_invalid", ErrSidecarFailed
	}
	if !result.Available || strings.TrimSpace(result.ValidationB64) == "" {
		return nil, sanitizeNACReason(result.Reason), nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(result.ValidationB64))
	if err != nil || len(raw) == 0 {
		return nil, "nac_sidecar_validation_invalid", ErrSidecarFailed
	}
	return &SidecarNACAttestation{
		Validation:     raw,
		ProductName:    strings.TrimSpace(result.ProductName),
		BoardID:        strings.TrimSpace(result.BoardID),
		OSBuild:        strings.TrimSpace(result.OSBuild),
		SerialNumber:   strings.TrimSpace(result.SerialNumber),
		PlatformUUID:   strings.TrimSpace(result.PlatformUUID),
		Engine:         sanitizeNACToken(result.Engine),
		HardwareSource: sanitizeNACToken(result.HardwareSource),
	}, "", nil
}
