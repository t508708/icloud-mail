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
	Validation   []byte
	ProductName  string
	BoardID      string
	OSBuild      string
	SerialNumber string
	PlatformUUID string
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
	if c == nil || c.baseURL == "" {
		return nil, nil
	}
	cleanKey := strings.TrimSpace(accountKey)
	if cleanKey == "" {
		return nil, nil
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
		p := strings.TrimSpace(c.deviceOptions.ProxyURL)
		if c.deviceOptions.RequireProxy {
			if p == "" {
				return nil, ErrSidecarProxyRequired
			}
			reqBody["require_proxy"] = true
		}
		if p != "" {
			reqBody["proxy_url"] = p
		}
		if upstream := strings.TrimSpace(c.deviceOptions.UpstreamProxyURL); upstream != "" {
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
		return nil, ErrSidecarFailed
	}
	defer clear(payload)

	endpoint := c.baseURL + "/v1/accounts/" + url.PathEscape(cleanKey) + "/nac"
	var data []byte
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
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
			return nil, ErrSidecarFailed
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
				return nil, ctx.Err()
			}
			if attempt == 0 {
				continue
			}
			return nil, ErrSidecarFailed
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNotImplemented {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if cancel != nil {
				cancel()
			}
			return nil, nil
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
			return nil, ErrSidecarFailed
		}
		if resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout {
			clear(bodyBytes)
			if attempt == 0 {
				continue
			}
			return nil, ErrSidecarFailed
		}
		if resp.StatusCode/100 != 2 {
			var failure struct {
				Error string `json:"error"`
			}
			isProxyRequired := json.Unmarshal(bodyBytes, &failure) == nil && failure.Error == "SIDECAR_PROXY_REQUIRED"
			clear(bodyBytes)
			if isProxyRequired {
				return nil, ErrSidecarProxyRequired
			}
			return nil, ErrSidecarFailed
		}
		data = bodyBytes
		break
	}
	defer clear(data)

	var result struct {
		Available     bool   `json:"available"`
		Reason        string `json:"reason"`
		ValidationB64 string `json:"validation_b64"`
		ProductName   string `json:"product_name"`
		BoardID       string `json:"board_id"`
		OSBuild       string `json:"os_build"`
		SerialNumber  string `json:"serial_number"`
		PlatformUUID  string `json:"platform_uuid"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, ErrSidecarFailed
	}
	if !result.Available || strings.TrimSpace(result.ValidationB64) == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(result.ValidationB64))
	if err != nil || len(raw) == 0 {
		return nil, ErrSidecarFailed
	}
	return &SidecarNACAttestation{
		Validation:   raw,
		ProductName:  strings.TrimSpace(result.ProductName),
		BoardID:      strings.TrimSpace(result.BoardID),
		OSBuild:      strings.TrimSpace(result.OSBuild),
		SerialNumber: strings.TrimSpace(result.SerialNumber),
		PlatformUUID: strings.TrimSpace(result.PlatformUUID),
	}, nil
}
