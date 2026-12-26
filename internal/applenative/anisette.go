package applenative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"howett.net/plist"
	"icloud-api/internal/netproxy"
)

var (
	ErrAnisetteUnprovisioned = errors.New("ANISETTE_DEVICE_UNPROVISIONED")
	ErrAnisetteFailed        = errors.New("ANISETTE_UPSTREAM_ERROR")
	ErrAnisetteEnvMismatch   = errors.New("ANISETTE_ENVIRONMENT_MISMATCH")
	legacyXcodeClient        = regexp.MustCompile(`com\.apple\.dt\.Xcode(?:/[^\s()<>]+)?`)
)

const (
	gsaLookupURL          = "https://gsa.apple.com/grandslam/GsService2/lookup"
	anisetteClientInfoTTL = time.Hour
)

// AnisetteDevice contains only the values needed by the v3 protocol. Callers
// keep the identifier and provisioning blob encrypted at rest.
type AnisetteDevice struct {
	Identifier   []byte
	AdiPB        []byte
	SerialNumber string
}

func (d AnisetteDevice) valid() bool { return len(d.Identifier) == 16 }

func (d AnisetteDevice) identifier() string {
	v := hex.EncodeToString(d.Identifier)
	return strings.Join([]string{v[:8], v[8:12], v[12:16], v[16:20], v[20:]}, "-")
}

func (d AnisetteDevice) mdlu() string {
	sum := sha256.Sum256(d.Identifier)
	return hex.EncodeToString(sum[:])
}

// AnisetteMDLUFromUUID computes X-Apple-I-MD-LU using the exact same formula as
// AnisetteDevice.mdlu(): SHA-256 over the raw 16-byte UUID (lowercase hex).
// Falls back to hashing the uppercased string only when input is not a 16-byte UUID.
func AnisetteMDLUFromUUID(platformUUID string) string {
	return anisetteMDLUFromUUID(platformUUID)
}

// anisetteMDLUFromUUID computes X-Apple-I-MD-LU using the exact same formula as
// AnisetteDevice.mdlu(): SHA-256 over the raw 16-byte UUID (lowercase hex).
// Falls back to hashing the uppercased string only when input is not a 16-byte UUID.
func anisetteMDLUFromUUID(platformUUID string) string {
	clean := strings.TrimSpace(platformUUID)
	if clean == "" {
		return ""
	}
	hexOnly := strings.ReplaceAll(clean, "-", "")
	if len(hexOnly) == 32 {
		if raw, err := hex.DecodeString(hexOnly); err == nil && len(raw) == 16 {
			sum := sha256.Sum256(raw)
			return hex.EncodeToString(sum[:])
		}
	}
	sum := sha256.Sum256([]byte(strings.ToUpper(clean)))
	return hex.EncodeToString(sum[:])
}

type AnisetteClient struct {
	mu           sync.Mutex
	server       string
	serverClient *http.Client
	appleClient  *http.Client
	info         string
	userAgent    string
	infoExpires  time.Time
	refresh      *clientInfoRefresh
	now          func() time.Time
}

type clientInfoRefresh struct {
	done chan struct{}
	err  error
}

func (c *AnisetteClient) clock() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

// CachedClientInfo returns cached /v3/client_info metadata if still valid.
func (c *AnisetteClient) CachedClientInfo() (info, userAgent string, expires time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.info == "" || !c.clock().Before(c.infoExpires) {
		return "", "", time.Time{}
	}
	return c.info, c.userAgent, c.infoExpires
}

// SetCachedClientInfo seeds normalized /v3/client_info metadata across clients sharing a server.
func (c *AnisetteClient) SetCachedClientInfo(info, userAgent string, expires time.Time) {
	if info == "" || expires.IsZero() {
		return
	}
	c.mu.Lock()
	c.info = info
	c.userAgent = userAgent
	c.infoExpires = expires
	c.mu.Unlock()
}

func (c *AnisetteClient) currentClientInfo() (info, userAgent string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, c.userAgent
}

func (c *AnisetteClient) Close() {
	c.serverClient.CloseIdleConnections()
	c.appleClient.CloseIdleConnections()
}

// transport must be the account-specific transport used for Apple requests.
func NewAnisetteClient(server string, serverTransport, appleTransport http.RoundTripper, timeout time.Duration) (*AnisetteClient, error) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid anisette server")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &AnisetteClient{server: strings.TrimRight(u.String(), "/"),
		serverClient: nativeHTTPClient(serverTransport, timeout, false),
		appleClient:  nativeHTTPClient(wrapNativeAppleTransport(appleTransport), timeout, false),
	}, nil
}

// wrapNativeAppleTransport upgrades nil or standard *http.Transport instances
// (including those wrapped by TransportWrapper decorators) to the Safari uTLS +
// HTTP/2 + Brotli transport layer, while leaving custom non-*http.Transport
// mock RoundTrippers untouched for unit tests.
func wrapNativeAppleTransport(rt http.RoundTripper) http.RoundTripper {
	var wrappers []TransportWrapper
	for {
		wrapper, ok := rt.(TransportWrapper)
		if !ok {
			break
		}
		wrappers = append(wrappers, wrapper)
		rt = wrapper.UnwrapTransport()
	}
	if rt != nil {
		base, ok := rt.(*http.Transport)
		if !ok {
			if len(wrappers) != 0 {
				return wrappers[0]
			}
			return rt
		}
		clone := prepareAppleBaseTransport(base)
		rt = netproxy.WrapAppleTransport(clone, clone.DialContext)
	} else {
		base := http.DefaultTransport.(*http.Transport).Clone()
		base.Proxy = nil
		rt = netproxy.NewDirectAppleTransport(prepareAppleBaseTransport(base))
	}
	for i := len(wrappers) - 1; i >= 0; i-- {
		rt = wrappers[i].WithBaseTransport(rt)
	}
	return rt
}

func prepareAppleBaseTransport(base *http.Transport) *http.Transport {
	clone := base.Clone()
	if clone.TLSClientConfig == nil {
		clone.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		clone.TLSClientConfig = clone.TLSClientConfig.Clone()
	}
	if clone.TLSClientConfig.RootCAs == nil {
		clone.TLSClientConfig.RootCAs = AppleRootCertPool()
	}
	if clone.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		clone.TLSClientConfig.MinVersion = tls.VersionTLS12
	}
	hardenHTTPTransport(clone, false)
	return clone
}

func nativeHTTPClient(transport http.RoundTripper, timeout time.Duration, unpooled bool) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if transport == nil {
		defaultTransport := http.DefaultTransport.(*http.Transport).Clone()
		defaultTransport.Proxy = nil
		transport = defaultTransport
	}
	if t, ok := transport.(*http.Transport); ok {
		clone := t.Clone()
		if clone.TLSClientConfig == nil {
			clone.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			clone.TLSClientConfig = clone.TLSClientConfig.Clone()
		}
		if clone.TLSClientConfig.RootCAs == nil {
			clone.TLSClientConfig.RootCAs = AppleRootCertPool()
		}
		if unpooled {
			clone.DisableKeepAlives = true
			clone.ForceAttemptHTTP2 = false
			clone.Protocols = new(http.Protocols)
			clone.Protocols.SetHTTP1(true)
			clone.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		hardenHTTPTransport(clone, unpooled)
		transport = clone
	}
	return &http.Client{
		Transport: transport, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func anisetteRequest(ctx context.Context, client *http.Client, method, endpoint string, data []byte, headers map[string]string) ([]byte, error) {
	body, status, err := anisetteRequestRaw(ctx, client, method, endpoint, data, headers)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		clear(body)
		return nil, fmt.Errorf("%w: HTTP %d", ErrAnisetteFailed, status)
	}
	return body, nil
}

func anisetteRequestRaw(ctx context.Context, client *http.Client, method, endpoint string, data []byte, headers map[string]string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, 0, ErrAnisetteFailed
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: transport", ErrAnisetteFailed)
	}
	defer resp.Body.Close()
	result, err := io.ReadAll(io.LimitReader(resp.Body, (128<<10)+1))
	if err != nil || len(result) > 128<<10 {
		clear(result)
		if resp.StatusCode != http.StatusOK {
			return nil, resp.StatusCode, fmt.Errorf("%w: HTTP %d", ErrAnisetteFailed, resp.StatusCode)
		}
		return nil, resp.StatusCode, ErrAnisetteFailed
	}
	return result, resp.StatusCode, nil
}

func (c *AnisetteClient) Init(ctx context.Context) error {
	now := c.clock()
	c.mu.Lock()
	if c.info != "" && now.Before(c.infoExpires) {
		c.mu.Unlock()
		return nil
	}
	if pending := c.refresh; pending != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-pending.done:
			return pending.err
		}
	}
	pending := &clientInfoRefresh{done: make(chan struct{})}
	c.refresh = pending
	c.mu.Unlock()

	// In-flight header requests can still read the last complete pair.
	pending.err = c.refreshClientInfo(ctx)
	c.mu.Lock()
	c.refresh = nil
	close(pending.done)
	c.mu.Unlock()
	return pending.err
}

func (c *AnisetteClient) refreshClientInfo(ctx context.Context) error {
	body, err := anisetteRequest(ctx, c.serverClient, http.MethodGet, c.server+"/v3/client_info", nil, nil)
	if err != nil {
		return fmt.Errorf("%w: client_info", err)
	}
	defer clear(body)
	var info struct {
		ClientInfo string `json:"client_info"`
		UserAgent  string `json:"user_agent"`
	}
	if json.Unmarshal(body, &info) != nil {
		return anisetteStageError("client_info_response")
	}
	info.ClientInfo, info.UserAgent = strings.TrimSpace(info.ClientInfo), strings.TrimSpace(info.UserAgent)
	if info.ClientInfo == "" || strings.ContainsAny(info.ClientInfo+info.UserAgent, "\r\n\x00") {
		return anisetteStageError("client_info_response")
	}
	normalized := normalizeGSAClientInfo(legacyXcodeClient.ReplaceAllString(info.ClientInfo, "com.apple.akd/1.0"))
	c.mu.Lock()
	c.info = normalized
	c.userAgent = info.UserAgent
	c.infoExpires = c.clock().Add(anisetteClientInfoTTL)
	c.mu.Unlock()
	return nil
}

func anisetteStageError(stage string) error {
	return fmt.Errorf("%w: %s", ErrAnisetteFailed, stage)
}

func (c *AnisetteClient) clientHeaders(device AnisetteDevice) map[string]string {
	info, userAgent := c.currentClientInfo()
	h := map[string]string{
		"X-Mme-Client-Info":     info,
		"X-Apple-I-MD-LU":       device.mdlu(),
		"X-Mme-Device-Id":       device.identifier(),
		"X-Apple-I-Client-Time": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}
	if userAgent != "" {
		h["User-Agent"] = userAgent
	}
	if device.SerialNumber != "" {
		h["X-Apple-I-SRL-NO"] = device.SerialNumber
	}
	return h
}

func (c *AnisetteClient) Headers(ctx context.Context, device AnisetteDevice) (map[string]string, error) {
	info, _ := c.currentClientInfo()
	if !device.valid() || info == "" {
		return nil, anisetteStageError("headers_device")
	}
	if len(device.AdiPB) == 0 {
		return nil, ErrAnisetteUnprovisioned
	}
	request, _ := json.Marshal(map[string]string{
		"identifier":    base64.StdEncoding.EncodeToString(device.Identifier),
		"adi_pb":        base64.StdEncoding.EncodeToString(device.AdiPB),
		"serial_number": device.SerialNumber,
	})
	defer clear(request)
	body, err := anisetteRequest(ctx, c.serverClient, http.MethodPost, c.server+"/v3/get_headers", request, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return nil, fmt.Errorf("%w: headers", err)
	}
	defer clear(body)
	var reply struct {
		Result  string `json:"result"`
		Message string `json:"message"`
		MD      string `json:"X-Apple-I-MD"`
		MDM     string `json:"X-Apple-I-MD-M"`
		RINFO   string `json:"X-Apple-I-MD-RINFO"`
	}
	if json.Unmarshal(body, &reply) != nil || reply.Result != "Headers" || reply.MD == "" || reply.MDM == "" {
		if strings.Contains(reply.Message, "-45061") {
			return nil, ErrAnisetteUnprovisioned
		}
		return nil, anisetteStageError("headers_response")
	}
	if reply.RINFO == "" {
		reply.RINFO = "17106176"
	}
	headers := c.clientHeaders(device)
	headers["X-Apple-I-MD"] = reply.MD
	headers["X-Apple-I-MD-M"] = reply.MDM
	headers["X-Apple-I-MD-RINFO"] = reply.RINFO
	return headers, nil
}

func (c *AnisetteClient) provisionURLs(ctx context.Context, device AnisetteDevice) (string, string, error) {
	h := c.clientHeaders(device)
	h["Content-Type"] = "text/x-xml-plist"
	body, err := anisetteRequest(ctx, c.appleClient, http.MethodGet, gsaLookupURL, nil, h)
	if err != nil {
		return "", "", fmt.Errorf("%w: lookup", err)
	}
	defer clear(body)
	var document map[string]any
	if _, err := plist.Unmarshal(body, &document); err != nil {
		return "", "", anisetteStageError("lookup_response")
	}
	urls := familyObject(document["urls"])
	start := familyString(urls["midStartProvisioning"])
	finish := familyString(urls["midFinishProvisioning"])
	if _, err := familyAppleURL(start); err != nil {
		return "", "", anisetteStageError("lookup_start_url")
	}
	if _, err := familyAppleURL(finish); err != nil {
		return "", "", anisetteStageError("lookup_finish_url")
	}
	return start, finish, nil
}

func (c *AnisetteClient) albert(ctx context.Context, endpoint string, device AnisetteDevice, cpim string) (map[string]any, error) {
	inner := map[string]any{}
	if cpim != "" {
		inner["cpim"] = cpim
	}
	payload, err := plist.Marshal(map[string]any{"Header": map[string]any{}, "Request": inner}, plist.XMLFormat)
	if err != nil {
		return nil, anisetteStageError("albert_request")
	}
	defer clear(payload)
	h := c.clientHeaders(device)
	h["Content-Type"] = "text/x-xml-plist"
	body, status, err := anisetteRequestRaw(ctx, c.appleClient, http.MethodPost, endpoint, payload, h)
	if err != nil {
		return nil, fmt.Errorf("%w: albert", err)
	}
	defer clear(body)
	var document map[string]any
	if _, parseErr := plist.Unmarshal(body, &document); parseErr == nil {
		if response := familyObject(document["Response"]); response != nil {
			if statusObj := familyObject(response["Status"]); statusObj != nil {
				ec, hasEC := familyNumericStatus(statusObj["ec"])
				em := strings.ToLower(familyString(statusObj["em"]))
				if (hasEC && ec == -29003) || strings.Contains(em, "environment mismatch") {
					return nil, fmt.Errorf("%w: %w: albert HTTP %d ec=%d", ErrAnisetteFailed, ErrAnisetteEnvMismatch, status, ec)
				}
				if status != http.StatusOK && hasEC && ec != 0 {
					return nil, fmt.Errorf("%w: albert HTTP %d ec=%d", ErrAnisetteFailed, status, ec)
				}
			}
			if status == http.StatusOK {
				return response, nil
			}
		}
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d: albert", ErrAnisetteFailed, status)
	}
	return nil, anisetteStageError("albert_response")
}

// Provision completes the remote v3 websocket exchange using the same proxy
// chain as the Apple plist requests, and returns the new provisioning blob.
func (c *AnisetteClient) Provision(ctx context.Context, device AnisetteDevice) ([]byte, error) {
	info, _ := c.currentClientInfo()
	if !device.valid() || info == "" {
		return nil, anisetteStageError("provision_device")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	start, finish, err := c.provisionURLs(ctx, device)
	if err != nil {
		return nil, err
	}
	wsURL := strings.Replace(c.server, "https://", "wss://", 1)
	wsURL = strings.Replace(wsURL, "http://", "ws://", 1) + "/v3/provisioning_session"
	conn, response, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: c.serverClient})
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, anisetteStageError("websocket_dial")
	}
	defer conn.Close(websocket.StatusInternalError, "")
	conn.SetReadLimit(128 << 10)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return nil, anisetteStageError("websocket_read")
		}
		var msg struct {
			Result string `json:"result"`
			CPIM   string `json:"cpim"`
			AdiPB  string `json:"adi_pb"`
		}
		if json.Unmarshal(data, &msg) != nil {
			clear(data)
			return nil, anisetteStageError("websocket_message")
		}
		clear(data)
		var answer map[string]string
		switch msg.Result {
		case "GiveIdentifier":
			answer = map[string]string{"identifier": base64.StdEncoding.EncodeToString(device.Identifier)}
		case "GiveStartProvisioningData":
			response, err := c.albert(ctx, start, device, "")
			if err != nil {
				return nil, fmt.Errorf("%w: start_provisioning", err)
			}
			if familyString(response["spim"]) == "" {
				return nil, anisetteStageError("start_provisioning_response")
			}
			answer = map[string]string{"spim": familyString(response["spim"])}
		case "GiveEndProvisioningData":
			if msg.CPIM == "" {
				return nil, anisetteStageError("finish_provisioning_cpim")
			}
			response, err := c.albert(ctx, finish, device, msg.CPIM)
			if err != nil {
				return nil, fmt.Errorf("%w: finish_provisioning", err)
			}
			if familyString(response["ptm"]) == "" || familyString(response["tk"]) == "" {
				return nil, anisetteStageError("finish_provisioning_response")
			}
			answer = map[string]string{"ptm": familyString(response["ptm"]), "tk": familyString(response["tk"])}
		case "ProvisioningSuccess":
			adi, err := base64.StdEncoding.DecodeString(msg.AdiPB)
			if err != nil || len(adi) == 0 || len(adi) > 128<<10 {
				clear(adi)
				return nil, anisetteStageError("provisioning_blob")
			}
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return adi, nil
		default:
			return nil, anisetteStageError("websocket_result")
		}
		encoded := mustAnisetteJSON(answer)
		err = conn.Write(ctx, websocket.MessageText, encoded)
		clear(encoded)
		if err != nil {
			return nil, anisetteStageError("websocket_write")
		}
	}
}

func mustAnisetteJSON(value map[string]string) []byte {
	encoded, _ := json.Marshal(value)
	return encoded
}
