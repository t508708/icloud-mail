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
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

var (
	ErrSidecarNotConfigured    = errors.New("DEVICE_SIDECAR_NOT_CONFIGURED")
	ErrSidecarFailed           = errors.New("DEVICE_SIDECAR_FAILED")
	ErrSidecarProxyUnsupported = errors.New("DEVICE_SIDECAR_PROXY_CONTEXT_UNSUPPORTED")
	ErrSidecarProxyRequired    = errors.New("DEVICE_SIDECAR_PROXY_REQUIRED")
	ErrSidecarProfileUnchanged = errors.New("sidecar profile unchanged")
)

const (
	// Allow tar and gzip framing above the sidecar's 2 MiB file-content limit.
	SidecarSnapshotMaxBytes     = 2<<20 + 64<<10
	sidecarSnapshotJSONMaxBytes = 4 << 20
)

type DeviceSidecarClient struct {
	baseURL       string
	token         string
	client        *http.Client
	deviceOptions *SidecarDeviceOptions
	timeouts      SidecarOperationTimeouts
	timeout       time.Duration
}

// SidecarDeviceOptions describes one account; copies never mutate a pooled client.
type SidecarDeviceOptions struct {
	ProxyURL         string `json:"proxy_url,omitempty"`
	UpstreamProxyURL string `json:"upstream_proxy_url,omitempty"`
	UserAgent        string `json:"user_agent,omitempty"`
	OSVersion        string `json:"os_version,omitempty"`
	RequireProxy     bool   `json:"require_proxy,omitempty"`
	IdentityVersion  int    `json:"identity_version,omitempty"`
	ProfileVersion   int    `json:"-"`
	MACAddress       []byte `json:"-"`
}

type SidecarOperationTimeouts struct {
	ProvisionAPS time.Duration
	Headers      time.Duration
	Code         time.Duration
	Snapshot     time.Duration
	Diagnostics  time.Duration
}

func (c *DeviceSidecarClient) WithDeviceOptions(options SidecarDeviceOptions) *DeviceSidecarClient {
	if c == nil {
		return nil
	}
	copy := *c
	options.MACAddress = bytes.Clone(options.MACAddress)
	copy.deviceOptions = &options
	return &copy
}

func (c *DeviceSidecarClient) WithOperationTimeouts(options SidecarOperationTimeouts) *DeviceSidecarClient {
	if c == nil {
		return nil
	}
	copy := *c
	if options.ProvisionAPS > 0 {
		copy.timeouts.ProvisionAPS = options.ProvisionAPS
	}
	if options.Headers > 0 {
		copy.timeouts.Headers = options.Headers
	}
	if options.Code > 0 {
		copy.timeouts.Code = options.Code
	}
	if options.Snapshot > 0 {
		copy.timeouts.Snapshot = options.Snapshot
	}
	if options.Diagnostics > 0 {
		copy.timeouts.Diagnostics = options.Diagnostics
	}
	return &copy
}

type SidecarProvisionResult struct {
	DeviceID       string `json:"device_id"`
	CertificatePEM string `json:"certificate_pem"`
	PrivateKeyPEM  string `json:"private_key_pem"`
	PushTokenHex   string `json:"push_token_hex"`
}

type SidecarCodeResult struct {
	DeviceID string `json:"device_id"`
	Code     string `json:"code"`
}

// SidecarSnapshot contains device secrets and must only be stored encrypted.
type SidecarSnapshot struct {
	ProfileKey    string `json:"profile_key"`
	SHA256        string `json:"sha256"`
	FileCount     int    `json:"file_count"`
	SizeBytes     int    `json:"size_bytes"`
	ArchiveTGZB64 string `json:"archive_tgz_b64"`
}

type SidecarDiagnostics struct {
	Status                string `json:"status"`
	ContentHash           int64  `json:"content_hash"`
	LibrarySHA256         string `json:"library_sha256"`
	EgressProxyConfigured bool   `json:"egress_proxy_configured"`
	ADIWorkersActive      int64  `json:"adi_workers_active"`
	ADIWorkersBusy        int64  `json:"adi_workers_busy"`
	ADIWorkersReserved    int64  `json:"adi_workers_reserved"`
	ADIWorkersMax         int64  `json:"adi_workers_max"`
	ADIWorkersRSSBytes    int64  `json:"adi_workers_rss_bytes"`
	ProvisionActive       int64  `json:"provision_active"`
	ProvisionMax          int64  `json:"provision_max"`
	IdleTTLSeconds        int64  `json:"idle_ttl_seconds"`
	StartsTotal           int64  `json:"starts_total"`
	EvictionsTotal        int64  `json:"evictions_total"`
	TimeoutsTotal         int64  `json:"timeouts_total"`
	ProvisionsTotal       int64  `json:"provisions_total"`
}

func NewDeviceSidecarClient(baseURL, token string, transport http.RoundTripper, timeout time.Duration) *DeviceSidecarClient {
	timeouts := SidecarOperationTimeouts{150 * time.Second, 110 * time.Second, 110 * time.Second, 30 * time.Second, 5 * time.Second}
	if timeout > 0 {
		timeouts = SidecarOperationTimeouts{timeout, timeout, timeout, timeout, min(timeout, 5*time.Second)}
	} else {
		timeout = 60 * time.Second
	}
	if transport == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		hardenHTTPTransport(tr, false)
		transport = tr
	}
	return &DeviceSidecarClient{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:    strings.TrimSpace(token),
		client:   &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		timeouts: timeouts,
		timeout:  timeout,
	}
}

func DeriveDeviceProfileKey(identifier []byte) string {
	sum := sha256.Sum256(append([]byte("icloud-mail-device-v1\x00"), identifier...))
	return hex.EncodeToString(sum[:16])
}

func DeriveDeviceMACAddress(identifier []byte) []byte {
	return DeriveProfileMAC(identifier, 1)
}

var appleMACOUIs = [][3]byte{
	{0x38, 0xf9, 0xd3},
	{0xac, 0xbc, 0x32},
	{0xa4, 0x83, 0xe7},
	{0xf0, 0x18, 0x98},
	{0xdc, 0xa9, 0x04},
	{0x8c, 0x85, 0x90},
	{0x3c, 0x22, 0xfb},
	{0xf4, 0x5c, 0x89},
	{0x78, 0x4f, 0x43},
	{0xbc, 0xd0, 0x74},
}

// Legacy encrypted records (version <= 2) retain their exact MAC formula for
// zero-drift compatibility. Version >= 3 uses real Apple OUIs (globally
// administered unicast, low two bits cleared).
func DeriveProfileMAC(identifier []byte, version int) []byte {
	switch version {
	case 0, 1:
		sum := sha256.Sum256(append([]byte("appleservices-mac-network-v1\x00"), identifier...))
		mac := append([]byte(nil), sum[:6]...)
		mac[0] = (mac[0] | 2) & 0xfe
		return mac
	case 2:
		sum := sha256.Sum256(append([]byte("icloud-mail-virtual-mac-v2\x00"), identifier...))
		mac := append([]byte(nil), sum[:6]...)
		mac[0] = (mac[0] | 2) & 0xfe
		return mac
	case 3:
		sum := sha256.Sum256(append([]byte("icloud-mail-virtual-mac-v3\x00"), identifier...))
		oui := appleMACOUIs[int(sum[0])%len(appleMACOUIs)]
		mac := make([]byte, 6)
		copy(mac[0:3], oui[:])
		mac[0] &= 0xfc
		copy(mac[3:6], sum[1:4])
		return mac
	default:
		if version > 3 {
			return DeriveProfileMAC(identifier, 3)
		}
		return nil
	}
}

func (c *DeviceSidecarClient) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	return c.doJSONLimited(ctx, method, path, reqBody, out, 1<<20)
}

func (c *DeviceSidecarClient) doJSONLimited(ctx context.Context, method, path string, reqBody any, out any, limit int64) error {
	if c == nil || c.baseURL == "" {
		return ErrSidecarNotConfigured
	}
	timeout := c.timeout
	switch {
	case strings.HasSuffix(path, "/provision-aps"):
		timeout = c.timeouts.ProvisionAPS
	case strings.HasSuffix(path, "/headers"):
		timeout = c.timeouts.Headers
	case strings.HasSuffix(path, "/code"):
		timeout = c.timeouts.Code
	case path == "/v1/diagnostics":
		timeout = c.timeouts.Diagnostics
	case strings.HasSuffix(path, "/snapshot"):
		timeout = c.timeouts.Snapshot
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var raw []byte
	if reqBody != nil {
		var err error
		raw, err = json.Marshal(reqBody)
		if err != nil {
			return ErrSidecarFailed
		}
		if method == http.MethodPost {
			merged, mergeErr := c.mergeOptionalSidecarFields(path, raw)
			if mergeErr != nil {
				clear(raw)
				return ErrSidecarFailed
			}
			if merged != nil {
				clear(raw)
				raw = merged
			}
		}
		defer clear(raw)
		if len(raw) > sidecarSnapshotJSONMaxBytes {
			return ErrSidecarFailed
		}
	}
	idempotent := method == http.MethodGet || method == http.MethodHead
	resp, err := doNativeWithTransientRetry(ctx, c.client, idempotent, func() (*http.Request, error) {
		var bodyReader io.Reader
		if reqBody != nil {
			bodyReader = bytes.NewReader(raw)
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
		if reqErr != nil {
			return nil, reqErr
		}
		if reqBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.token != "" {
			req.Header.Set("X-Sidecar-Token", c.token)
		}
		return req, nil
	})
	if err != nil {
		if errors.Is(err, errNativeRequestBuild) {
			return ErrSidecarFailed
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if detail := sanitizeSidecarErrorDetail(err.Error()); detail != "" {
			return fmt.Errorf("%w (transport: %s)", ErrSidecarFailed, detail)
		}
		return ErrSidecarFailed
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		if out != nil {
			return ErrSidecarFailed
		}
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	defer clear(data)
	if err != nil {
		return ErrSidecarFailed
	}
	if int64(len(data)) > limit {
		return ErrSidecarFailed
	}
	if resp.StatusCode/100 != 2 {
		var failure struct {
			Error          string `json:"error"`
			ProfileMutated *bool  `json:"profile_mutated"`
		}
		baseErr := ErrSidecarFailed
		detail := ""
		if json.Unmarshal(data, &failure) == nil {
			if failure.Error == "native_device_proxy_context_unsupported" {
				baseErr = ErrSidecarProxyUnsupported
			} else if failure.Error == "SIDECAR_PROXY_REQUIRED" {
				baseErr = ErrSidecarProxyRequired
			}
			detail = sanitizeSidecarErrorDetail(failure.Error)
			if failure.ProfileMutated != nil && !*failure.ProfileMutated {
				if baseErr == ErrSidecarFailed && detail != "" {
					return fmt.Errorf("%w: %w (status=%d: %s)", ErrSidecarProfileUnchanged, baseErr, resp.StatusCode, detail)
				}
				return fmt.Errorf("%w: %w", ErrSidecarProfileUnchanged, baseErr)
			}
		}
		if baseErr == ErrSidecarFailed {
			if detail != "" {
				return fmt.Errorf("%w (status=%d: %s)", baseErr, resp.StatusCode, detail)
			}
			return fmt.Errorf("%w (status=%d)", baseErr, resp.StatusCode)
		}
		return baseErr
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return ErrSidecarFailed
		}
	}
	return nil
}

func (s SidecarSnapshot) validate(identifier []byte) error {
	if len(identifier) != 16 || s.ProfileKey != DeriveDeviceProfileKey(identifier) ||
		s.FileCount < 0 || s.FileCount > 32 || s.SizeBytes <= 0 || s.SizeBytes > SidecarSnapshotMaxBytes ||
		len(s.SHA256) != sha256.Size*2 || len(s.ArchiveTGZB64) != base64.StdEncoding.EncodedLen(s.SizeBytes) {
		return ErrSidecarFailed
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(s.ArchiveTGZB64)
	defer clear(raw)
	if err != nil || len(raw) != s.SizeBytes {
		return ErrSidecarFailed
	}
	sum := sha256.Sum256(raw)
	if s.SHA256 != hex.EncodeToString(sum[:]) {
		return ErrSidecarFailed
	}
	return nil
}

func (c *DeviceSidecarClient) ExportSnapshot(ctx context.Context, identifier []byte) (SidecarSnapshot, error) {
	if len(identifier) != 16 {
		return SidecarSnapshot{}, ErrSidecarFailed
	}
	var snapshot SidecarSnapshot
	path := "/v1/profiles/" + DeriveDeviceProfileKey(identifier) + "/snapshot"
	if err := c.doJSONLimited(ctx, http.MethodGet, path, nil, &snapshot, sidecarSnapshotJSONMaxBytes); err != nil {
		return SidecarSnapshot{}, err
	}
	if err := snapshot.validate(identifier); err != nil {
		return SidecarSnapshot{}, err
	}
	return snapshot, nil
}

func (c *DeviceSidecarClient) RestoreSnapshot(ctx context.Context, identifier []byte, snapshot SidecarSnapshot) error {
	if err := snapshot.validate(identifier); err != nil {
		return err
	}
	var result struct {
		ProfileKey string `json:"profile_key"`
		SHA256     string `json:"sha256"`
		FileCount  int    `json:"file_count"`
		Restored   bool   `json:"restored"`
	}
	path := "/v1/profiles/" + snapshot.ProfileKey + "/snapshot"
	if err := c.doJSON(ctx, http.MethodPut, path, snapshot, &result); err != nil {
		return err
	}
	if !result.Restored || result.ProfileKey != snapshot.ProfileKey || result.SHA256 != snapshot.SHA256 || result.FileCount != snapshot.FileCount {
		return ErrSidecarFailed
	}
	return nil
}

func (c *DeviceSidecarClient) Diagnostics(ctx context.Context) (SidecarDiagnostics, error) {
	var result SidecarDiagnostics
	if err := c.doJSON(ctx, http.MethodGet, "/v1/diagnostics", nil, &result); err != nil {
		return SidecarDiagnostics{}, err
	}
	if result.Status != "ok" {
		return SidecarDiagnostics{}, ErrSidecarFailed
	}
	return result, nil
}

func (c *DeviceSidecarClient) ProvisionAPS(ctx context.Context, identifier []byte, serial string, profiles ...domain.DeviceHardwareProfile) (SidecarProvisionResult, error) {
	return c.provisionAPS(ctx, identifier, serial, false, profiles...)
}

func (c *DeviceSidecarClient) ProvisionAPSForceRenew(ctx context.Context, identifier []byte, serial string, profiles ...domain.DeviceHardwareProfile) (SidecarProvisionResult, error) {
	return c.provisionAPS(ctx, identifier, serial, true, profiles...)
}

func (c *DeviceSidecarClient) provisionAPS(ctx context.Context, identifier []byte, serial string, forceRenew bool, profiles ...domain.DeviceHardwareProfile) (SidecarProvisionResult, error) {
	if len(identifier) != 16 || strings.TrimSpace(serial) == "" {
		return SidecarProvisionResult{}, ErrSidecarFailed
	}
	key := DeriveDeviceProfileKey(identifier)
	payload := map[string]any{
		"identifier_b64":  base64.StdEncoding.EncodeToString(identifier),
		"serial":          strings.TrimSpace(serial),
		"mac_address_b64": base64.StdEncoding.EncodeToString(DeriveDeviceMACAddress(identifier)),
	}
	if forceRenew {
		payload["force_renew"] = true
	}
	if len(profiles) > 0 {
		payload["hardware_profile"] = profiles[0]
	}
	if err := c.addDeviceOptions(payload, identifier); err != nil {
		return SidecarProvisionResult{}, err
	}
	var res SidecarProvisionResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/profiles/"+key+"/provision-aps", payload, &res); err != nil {
		return SidecarProvisionResult{}, err
	}
	if res.CertificatePEM == "" || res.PrivateKeyPEM == "" || len(res.PushTokenHex) != 64 {
		return SidecarProvisionResult{}, ErrSidecarFailed
	}
	return res, nil
}

func (c *DeviceSidecarClient) GetHeaders(ctx context.Context, identifier []byte, serial string, pushToken []byte, profiles ...domain.DeviceHardwareProfile) (map[string]string, error) {
	if len(identifier) != 16 || strings.TrimSpace(serial) == "" || len(pushToken) != 32 {
		return nil, ErrSidecarFailed
	}
	key := DeriveDeviceProfileKey(identifier)
	payload := map[string]any{
		"identifier_b64":  base64.StdEncoding.EncodeToString(identifier),
		"serial":          strings.TrimSpace(serial),
		"mac_address_b64": base64.StdEncoding.EncodeToString(DeriveDeviceMACAddress(identifier)),
		"push_token_b64":  base64.StdEncoding.EncodeToString(pushToken),
	}
	if len(profiles) > 0 {
		payload["hardware_profile"] = profiles[0]
	}
	if err := c.addDeviceOptions(payload, identifier); err != nil {
		return nil, err
	}
	var res struct {
		Headers map[string]string `json:"headers"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/profiles/"+key+"/headers", payload, &res); err != nil {
		return nil, err
	}
	if len(res.Headers) == 0 || res.Headers["X-Apple-I-MD"] == "" || res.Headers["X-Apple-I-MD-M"] == "" {
		return nil, ErrSidecarFailed
	}
	return res.Headers, nil
}

func (c *DeviceSidecarClient) GenerateCode(ctx context.Context, identifier []byte, serial string, pushToken []byte, profiles ...domain.DeviceHardwareProfile) (SidecarCodeResult, error) {
	if len(identifier) != 16 || strings.TrimSpace(serial) == "" || len(pushToken) != 32 {
		return SidecarCodeResult{}, ErrSidecarFailed
	}
	key := DeriveDeviceProfileKey(identifier)
	payload := map[string]any{
		"identifier_b64":  base64.StdEncoding.EncodeToString(identifier),
		"serial":          strings.TrimSpace(serial),
		"mac_address_b64": base64.StdEncoding.EncodeToString(DeriveDeviceMACAddress(identifier)),
		"push_token_b64":  base64.StdEncoding.EncodeToString(pushToken),
	}
	if len(profiles) > 0 {
		payload["hardware_profile"] = profiles[0]
	}
	if err := c.addDeviceOptions(payload, identifier); err != nil {
		return SidecarCodeResult{}, err
	}
	var res SidecarCodeResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/profiles/"+key+"/code", payload, &res); err != nil {
		return SidecarCodeResult{}, err
	}
	if len(res.Code) != 6 || strings.Trim(res.Code, "0123456789") != "" {
		return SidecarCodeResult{}, ErrSidecarFailed
	}
	return res, nil
}

func normalizeSidecarProxyURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	normalized, err := netproxy.NormalizeURL(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: invalid proxy endpoint", ErrSidecarFailed)
	}
	return normalized, nil
}

func redactBareProxyToken(tok string) string {
	trimmed := strings.Trim(tok, "\"'(),;[]{}")
	if trimmed == "" || strings.Contains(trimmed, "://") {
		return tok
	}
	// Redact schemeless user:pass@host or host:port@user:pass tokens.
	if at := strings.LastIndexByte(trimmed, '@'); at > 0 && at < len(trimmed)-1 {
		prefix := trimmed[:at]
		suffix := trimmed[at+1:]
		if !strings.ContainsAny(prefix, "/") && (strings.Contains(prefix, ":") || strings.Contains(suffix, ":")) {
			return "<redacted-endpoint>"
		}
	}
	// Redact 4-part host:port:user:pass proxy tokens (skip IPv6 literals).
	if !strings.HasPrefix(trimmed, "[") && strings.Count(trimmed, ":") >= 3 {
		parts := strings.Split(trimmed, ":")
		if len(parts) >= 4 && parts[0] != "" {
			if port, err := strconv.Atoi(parts[1]); err == nil && port >= 1 && port <= 65535 {
				return "<redacted-endpoint>"
			}
		}
	}
	return tok
}

func sanitizeSidecarErrorDetail(raw string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if s == "" {
		return ""
	}
	// Strip credentials from any URL-like substrings (scheme://user:pass@host),
	// using LastIndexByte within the authority segment so unencoded '@' in passwords is also stripped.
	for searchFrom := 0; searchFrom < len(s); {
		rel := strings.Index(s[searchFrom:], "://")
		if rel < 0 {
			break
		}
		idx := searchFrom + rel
		rest := s[idx+3:]
		// RFC 3986 authority terminates only at '/', '?', '#', whitespace, or enclosing quotes;
		// sub-delims like ',' and ';' may legally appear inside proxy passwords.
		authEnd := strings.IndexAny(rest, "/?# \t\r\n\"'")
		if authEnd < 0 {
			authEnd = len(rest)
		}
		authority := rest[:authEnd]
		at := strings.LastIndexByte(authority, '@')
		if at < 0 {
			searchFrom = idx + 3
			continue
		}
		const redacted = "<redacted>@"
		s = s[:idx+3] + redacted + rest[at+1:]
		searchFrom = idx + 3 + len(redacted)
	}
	// Strip schemeless user:pass@host and host:port:user:pass tokens.
	fields := strings.Fields(s)
	for i, tok := range fields {
		fields[i] = redactBareProxyToken(tok)
	}
	s = strings.Join(fields, " ")

	lower := strings.ToLower(s)
	for _, sensitive := range []string{
		"private_key",
		"certificate_pem",
		"push_token",
		"-----begin",
		"mmeauthtoken",
		"authorization",
		"x-sidecar-token",
		"basic ",
		"bearer ",
		"password",
		"passwd",
		"secret",
		"cookie",
		"token",
		"session_id",
		"scnt",
	} {
		if strings.Contains(lower, sensitive) {
			return "redacted"
		}
	}
	if len(s) > 160 {
		cut := 0
		for i := range s {
			if i > 160 {
				break
			}
			cut = i
		}
		s = s[:cut]
	}
	return s
}

func (c *DeviceSidecarClient) mergeOptionalSidecarFields(path string, raw []byte) ([]byte, error) {
	if c == nil || c.deviceOptions == nil {
		return nil, nil
	}
	upstream, err := normalizeSidecarProxyURL(c.deviceOptions.UpstreamProxyURL)
	if err != nil {
		return nil, err
	}
	ua := ""
	if path != "/v1/store/sap-sign" && path != "/v1/store/http" {
		ua = strings.TrimSpace(c.deviceOptions.UserAgent)
	}
	osVer := strings.TrimSpace(c.deviceOptions.OSVersion)
	if upstream == "" && ua == "" && osVer == "" {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, nil
	}
	changed := false
	if upstream != "" {
		if _, exists := obj["upstream_proxy_url"]; !exists {
			obj["upstream_proxy_url"] = upstream
			changed = true
		}
	}
	if ua != "" {
		if _, exists := obj["user_agent"]; !exists {
			obj["user_agent"] = ua
			changed = true
		}
	}
	if osVer != "" {
		if _, exists := obj["os_version"]; !exists {
			obj["os_version"] = osVer
			changed = true
		}
	}
	if !changed {
		return nil, nil
	}
	return json.Marshal(obj)
}

func (c *DeviceSidecarClient) addDeviceOptions(payload map[string]any, identifier []byte) error {
	if c != nil && c.deviceOptions != nil {
		if len(c.deviceOptions.MACAddress) != 0 && len(c.deviceOptions.MACAddress) != 6 {
			return ErrSidecarFailed
		}
		proxyURL, err := normalizeSidecarProxyURL(c.deviceOptions.ProxyURL)
		if err != nil {
			return err
		}
		if c.deviceOptions.RequireProxy {
			if proxyURL == "" {
				return ErrSidecarProxyRequired
			}
			payload["require_proxy"] = true
		}
		payload["proxy_url"] = proxyURL
		upstream, err := normalizeSidecarProxyURL(c.deviceOptions.UpstreamProxyURL)
		if err != nil {
			return err
		}
		if upstream != "" {
			payload["upstream_proxy_url"] = upstream
		}
		if ua := strings.TrimSpace(c.deviceOptions.UserAgent); ua != "" {
			payload["user_agent"] = ua
		}
		if osVer := strings.TrimSpace(c.deviceOptions.OSVersion); osVer != "" {
			payload["os_version"] = osVer
		}
		payload["identity_version"] = c.deviceOptions.IdentityVersion
		if len(c.deviceOptions.MACAddress) == 6 {
			payload["mac_address_b64"] = base64.StdEncoding.EncodeToString(c.deviceOptions.MACAddress)
		} else if len(identifier) == 16 {
			// Preserve v1 MAC derivation for legacy IdentityVersion==2 && ProfileVersion<=1
			// devices unless ProfileVersion>=2 or IdentityVersion>=3 is explicitly set.
			macVersion := c.deviceOptions.ProfileVersion
			if c.deviceOptions.IdentityVersion >= 3 && macVersion < 3 {
				macVersion = 3
			}
			if macVersion >= 2 {
				payload["mac_address_b64"] = base64.StdEncoding.EncodeToString(DeriveProfileMAC(identifier, macVersion))
			}
		}
	}
	return nil
}

func (c *DeviceSidecarClient) DeleteProfile(ctx context.Context, identifier []byte) error {
	if len(identifier) != 16 {
		return nil
	}
	key := DeriveDeviceProfileKey(identifier)
	return c.doJSON(ctx, http.MethodDelete, "/v1/profiles/"+key, nil, nil)
}
