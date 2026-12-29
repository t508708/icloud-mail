package applenative

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"
)

// NewStoreHTTPTransport configures the concrete transport before observers wrap it.
// Cloning preserves the account's proxy and custom dial functions.
func NewStoreHTTPTransport(base *http.Transport) *http.Transport {
	if base == nil {
		base = http.DefaultTransport.(*http.Transport).Clone()
		base.Proxy = nil
	}
	tr := base.Clone()
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	if tr.TLSClientConfig.RootCAs == nil {
		tr.TLSClientConfig.RootCAs = AppleRootCertPool()
	}
	tr.TLSClientConfig.MinVersion = max(tr.TLSClientConfig.MinVersion, tls.VersionTLS12)
	tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	hardenHTTPTransport(tr, true)
	tr.DisableKeepAlives = false
	tr.DisableCompression = true
	return tr
}

func validStoreHTTPURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" || u.Port() != "" && u.Port() != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "init.itunes.apple.com" {
		return u.Path == "/bag.xml"
	}
	if host == "auth.itunes.apple.com" {
		return storeAuthPath(u.Path, true)
	}
	if host == "speedysub.itunes.apple.com" {
		return strings.HasPrefix(u.Path, "/subscription/")
	}
	if host == "finance-app.itunes.apple.com" {
		if strings.Contains(u.Path, "..") || strings.Contains(u.Path, `\`) {
			return false
		}
		return u.Path == "/redeem" ||
			strings.HasPrefix(u.Path, "/redeem/") ||
			strings.HasPrefix(u.Path, "/WebObjects/MZFinance.woa/wa/") ||
			u.Path == "/WebObjects/MZFinance.woa/DirectAction/termsPage" ||
			strings.HasPrefix(u.Path, "/account/") ||
			u.Path == "/bag.xml"
	}
	return storeBuyHost(host) && (strings.HasPrefix(u.Path, "/WebObjects/MZFinance.woa/wa/") || u.Path == "/WebObjects/MZFinance.woa/DirectAction/termsPage")
}

func storeBuyHost(host string) bool {
	if host == "buy.itunes.apple.com" {
		return true
	}
	prefixed, starts := strings.CutPrefix(host, "p")
	pod, ok := strings.CutSuffix(prefixed, "-buy.itunes.apple.com")
	return starts && ok && pod != "" && validStorePod(pod)
}

func storeAuthPath(path string, native bool) bool {
	return path == "/WebObjects/MZFinance.woa/wa/authenticate" || path == "/WebObjects/MZFinance.woa/wa/authenticate/" ||
		native && (path == "/auth/v1/native" || path == "/auth/v1/native/fast" || path == "/auth/v1/native/fast/")
}

func validStoreAuthURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !validStoreHTTPURL(u) {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return (host == "auth.itunes.apple.com" || storeBuyHost(host)) && storeAuthPath(u.Path, host == "auth.itunes.apple.com")
}

func normalizeStoreAuthEndpoint(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !validStoreAuthURL(raw) {
		return raw
	}
	if storeBuyHost(strings.ToLower(u.Hostname())) && u.Path == "/WebObjects/MZFinance.woa/wa/authenticate" {
		u.Path = "/WebObjects/MZFinance.woa/wa/authenticate/"
		return u.String()
	}
	return raw
}

// StoreHTTPTransportOptions configures optional double-hop proxy and session
// keying metadata forwarded to the sidecar /v1/store/http endpoint.
type StoreHTTPTransportOptions struct {
	ProxyURL         string
	UpstreamProxyURL string
	AccountKey       string
	DirectEgress     bool
	Timeout          time.Duration
}

var storeSidecarEdgeRetrySeq atomic.Uint64

type storeSidecarTransport struct {
	client           *DeviceSidecarClient
	proxyURL         string
	upstreamProxyURL string
	proxyErr         error
	accountKey       string
	baseAccountKey   string
	directEgress     bool
	timeout          time.Duration
}

// StoreHTTPTransport forwards finalized bytes; the sidecar never chooses a bag
// endpoint, rewrites a plist, or follows redirects on behalf of the Go client.
func (c *DeviceSidecarClient) StoreHTTPTransport(proxyURL string, timeout time.Duration) http.RoundTripper {
	return c.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{
		ProxyURL: proxyURL,
		Timeout:  timeout,
	})
}

// StoreHTTPTransportWithOptions constructs a sidecar Store HTTP transport with
// explicit double-hop proxy and per-account session key passthrough.
func (c *DeviceSidecarClient) StoreHTTPTransportWithOptions(opts StoreHTTPTransportOptions) http.RoundTripper {
	upstreamProxyURL := strings.TrimSpace(opts.UpstreamProxyURL)
	if upstreamProxyURL == "" && !opts.DirectEgress && c != nil && c.deviceOptions != nil {
		upstreamProxyURL = strings.TrimSpace(c.deviceOptions.UpstreamProxyURL)
	}
	var proxyErr error
	proxyURL := strings.TrimSpace(opts.ProxyURL)
	if proxyURL != "" {
		norm, err := normalizeSidecarProxyURL(proxyURL)
		if err != nil {
			proxyURL = ""
			proxyErr = err
		} else {
			proxyURL = norm
		}
	}
	if upstreamProxyURL != "" {
		norm, err := normalizeSidecarProxyURL(upstreamProxyURL)
		if err != nil {
			upstreamProxyURL = ""
			if proxyErr == nil {
				proxyErr = err
			}
		} else {
			upstreamProxyURL = norm
		}
	}
	cleanKey := strings.TrimSpace(opts.AccountKey)
	return &storeSidecarTransport{
		client:           c,
		proxyURL:         proxyURL,
		upstreamProxyURL: upstreamProxyURL,
		proxyErr:         proxyErr,
		accountKey:       cleanKey,
		baseAccountKey:   cleanKey,
		directEgress:     opts.DirectEgress,
		timeout:          opts.Timeout,
	}
}

// NewFreshEdgeRetryTransport returns a cloned sidecar Store transport with a
// process-unique rotated account_key generation so the sidecar opens a fresh
// OpenSSL socket instead of reusing a connection stuck in an upstream
// edge-shield tarpit across retries or consecutive StoreClient instances.
func (t *storeSidecarTransport) NewFreshEdgeRetryTransport() http.RoundTripper {
	if t == nil {
		return nil
	}
	next := *t
	base := next.baseAccountKey
	if base == "" {
		base = next.accountKey
	}
	if base != "" {
		seq := storeSidecarEdgeRetrySeq.Add(1)
		suffix := "-r" + strconv.FormatUint(seq, 10)
		const maxSidecarAccountKeyLen = 128
		if len(base)+len(suffix) > maxSidecarAccountKeyLen {
			keep := maxSidecarAccountKeyLen - len(suffix)
			if keep < 0 {
				keep = 0
			}
			base = base[:keep]
		}
		next.accountKey = base + suffix
	}
	return &next
}

const (
	storeSidecarMaxTimeout    = 30 * time.Second
	storeSidecarTimeoutBuffer = 1500 * time.Millisecond
	storeSidecarBufferMinWait = 3 * time.Second
)

func resolveStoreSidecarTimeout(ctx context.Context, configured, clientTimeout time.Duration) (time.Duration, int64) {
	timeout := configured
	if timeout <= 0 || timeout > storeSidecarMaxTimeout {
		timeout = storeSidecarMaxTimeout
	}
	if clientTimeout > 0 && clientTimeout < timeout {
		timeout = clientTimeout
	}
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	if timeout <= 0 {
		return 0, 1
	}
	wireTimeout := timeout
	if wireTimeout > storeSidecarBufferMinWait {
		wireTimeout -= storeSidecarTimeoutBuffer
	}
	return timeout, max(wireTimeout.Milliseconds(), 1)
}

func (t *storeSidecarTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.proxyErr != nil {
		return nil, t.proxyErr
	}
	if !validStoreHTTPURL(req.URL) || req.Method != http.MethodGet && req.Method != http.MethodPost || strings.EqualFold(req.URL.Hostname(), "init.itunes.apple.com") && req.Method != http.MethodGet {
		return nil, ErrSidecarFailed
	}
	var body []byte
	if req.Body != nil {
		defer req.Body.Close()
		var err error
		body, err = io.ReadAll(io.LimitReader(req.Body, maxPlusBody+1))
		defer clear(body)
		if err != nil || len(body) > maxPlusBody {
			return nil, ErrSidecarFailed
		}
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	var clientTimeout time.Duration
	if t.client != nil {
		clientTimeout = t.client.timeout
	}
	timeout, wireTimeoutMS := resolveStoreSidecarTimeout(req.Context(), t.timeout, clientTimeout)
	callCtx := req.Context()
	if timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(req.Context(), timeout)
		defer cancel()
	}
	input := struct {
		Method           string      `json:"method"`
		URL              string      `json:"url"`
		Headers          http.Header `json:"headers"`
		Body             string      `json:"body_b64"`
		ProxyURL         string      `json:"proxy_url"`
		UpstreamProxyURL string      `json:"upstream_proxy_url,omitempty"`
		AccountKey       string      `json:"account_key,omitempty"`
		DirectEgress     bool        `json:"direct_egress,omitempty"`
		TimeoutMS        int64       `json:"timeout_ms"`
	}{req.Method, req.URL.String(), req.Header.Clone(), base64.StdEncoding.EncodeToString(body), t.proxyURL, t.upstreamProxyURL, t.accountKey, t.directEgress, wireTimeoutMS}
	defer func() { input.Body, input.ProxyURL, input.UpstreamProxyURL = "", "", "" }()
	var output struct {
		Status  int         `json:"status"`
		Proto   string      `json:"proto"`
		Headers http.Header `json:"headers"`
		Body    string      `json:"body_b64"`
	}
	if err := t.client.doJSONLimited(callCtx, http.MethodPost, "/v1/store/http", input, &output, 4<<20); err != nil {
		return nil, err
	}
	if output.Status < 200 || output.Status > 599 || output.Proto != "HTTP/1.1" || len(output.Body) > base64.StdEncoding.EncodedLen(maxPlusBody) {
		return nil, ErrSidecarFailed
	}
	raw, err := base64.StdEncoding.DecodeString(output.Body)
	output.Body = ""
	if err != nil || len(raw) > maxPlusBody {
		clear(raw)
		return nil, ErrSidecarFailed
	}
	headers := make(http.Header)
	for key, values := range output.Headers {
		if !httpguts.ValidHeaderFieldName(key) {
			clear(raw)
			return nil, ErrSidecarFailed
		}
		for _, value := range values {
			if !httpguts.ValidHeaderFieldValue(value) {
				clear(raw)
				return nil, ErrSidecarFailed
			}
			headers.Add(key, value)
		}
	}
	headers.Del("Transfer-Encoding")
	headers.Del("Content-Length")
	return &http.Response{StatusCode: output.Status, Status: strconv.Itoa(output.Status) + " " + http.StatusText(output.Status), Proto: output.Proto, ProtoMajor: 1, ProtoMinor: 1, Header: headers, Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw)), Request: req}, nil
}

type StoreSAPSignInput struct {
	HardwareHex      string
	SetupURL         string
	CertURL          string
	Version          uint32
	Body             []byte
	UserAgent        string
	OSVersion        string
	ProxyURL         string
	UpstreamProxyURL string
	DirectEgress     bool
	Timeout          time.Duration
}

type storeSAPSignContextKey struct{}

type storeSAPSignContext struct {
	userAgent string
	osVersion string
}

func withStoreSAPSignContext(ctx context.Context, userAgent, osVersion string) context.Context {
	ua := strings.TrimSpace(userAgent)
	osVer := strings.TrimSpace(osVersion)
	if ua == "" && osVer == "" {
		return ctx
	}
	return context.WithValue(ctx, storeSAPSignContextKey{}, storeSAPSignContext{
		userAgent: ua,
		osVersion: osVer,
	})
}

func storeSAPSignContextFrom(ctx context.Context) (string, string) {
	if ctx == nil {
		return "", ""
	}
	meta, _ := ctx.Value(storeSAPSignContextKey{}).(storeSAPSignContext)
	return meta.userAgent, meta.osVersion
}

func validStoreSAPSignature(signature string) bool {
	if signature == "" || len(signature) > 64<<10 {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(signature)
	defer clear(raw)
	return err == nil && len(raw) > 0 && base64.StdEncoding.EncodeToString(raw) == signature
}

// SignStoreSAP delegates the exact plist bytes and account route to one sidecar.
func (c *DeviceSidecarClient) SignStoreSAP(ctx context.Context, input StoreSAPSignInput) (string, error) {
	if !validStoreGUID(input.HardwareHex) || !validStoreSAPURL(input.SetupURL) || !validStoreSAPURL(input.CertURL) || input.Version != 200 || len(input.Body) == 0 || len(input.Body) > maxPlusBody {
		return "", ErrSidecarFailed
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctxUA, ctxOS := storeSAPSignContextFrom(ctx)
	userAgent := strings.TrimSpace(input.UserAgent)
	if userAgent == "" {
		// Never fall back to c.deviceOptions.UserAgent (which carries akd/1.0 for GSA).
		userAgent = ctxUA
	}
	osVersion := strings.TrimSpace(input.OSVersion)
	if osVersion == "" {
		osVersion = ctxOS
	}
	if osVersion == "" && c != nil && c.deviceOptions != nil {
		osVersion = strings.TrimSpace(c.deviceOptions.OSVersion)
	}
	if strings.ContainsAny(userAgent, "\r\n\x00") || len(userAgent) > 256 ||
		strings.ContainsAny(osVersion, "\r\n\x00;()") || len(osVersion) > 32 {
		return "", ErrSidecarFailed
	}
	var clientTimeout time.Duration
	if c != nil {
		clientTimeout = c.timeout
	}
	timeout, wireTimeoutMS := resolveStoreSidecarTimeout(ctx, input.Timeout, clientTimeout)
	callCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	wire := struct {
		HardwareHex      string `json:"hardware_hex"`
		SetupURL         string `json:"setup_url"`
		CertURL          string `json:"cert_url"`
		Version          uint32 `json:"version"`
		Body             []byte `json:"body_b64"`
		UserAgent        string `json:"user_agent,omitempty"`
		OSVersion        string `json:"os_version,omitempty"`
		ProxyURL         string `json:"proxy_url,omitempty"`
		UpstreamProxyURL string `json:"upstream_proxy_url,omitempty"`
		DirectEgress     bool   `json:"direct_egress,omitempty"`
		TimeoutMS        int64  `json:"timeout_ms"`
	}{input.HardwareHex, input.SetupURL, input.CertURL, input.Version, input.Body, userAgent, osVersion, input.ProxyURL, input.UpstreamProxyURL, input.DirectEgress, wireTimeoutMS}
	var output struct {
		Signature string `json:"signature_b64"`
	}
	if err := c.doJSONLimited(callCtx, http.MethodPost, "/v1/store/sap-sign", wire, &output, 128<<10); err != nil {
		return "", err
	}
	if !validStoreSAPSignature(output.Signature) {
		return "", ErrSidecarFailed
	}
	return output.Signature, nil
}
