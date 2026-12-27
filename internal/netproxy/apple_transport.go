package netproxy

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/andybalholm/brotli"
	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

const (
	// EnvAppleTLSProfile selects the TLS/HTTP transport profile for sensitive
	// Apple endpoints. Defaults to AppleTLSProfileSafari.
	EnvAppleTLSProfile = "ICLOUD_API_APPLE_TLS_PROFILE"

	appleDefaultAcceptEncoding    = "gzip, deflate, br"
	appleDefaultHandshakeTimeout  = 20 * time.Second
	appleDefaultIdleConnTimeout   = 45 * time.Second
	appleDefaultReadIdleTimeout   = 30 * time.Second
	appleDefaultPingTimeout       = 10 * time.Second
	appleDefaultWriteByteTimeout  = 30 * time.Second
	appleSafariH2MaxReadFrameSize = 16384
	appleSafariH2HeaderTableSize  = 4096
	appleDefaultDialTimeout       = 30 * time.Second
	appleDefaultDialKeepAlive     = 30 * time.Second
)

// AppleTLSProfile identifies which TLS fingerprint profile is active for
// sensitive Apple endpoints.
type AppleTLSProfile string

const (
	// AppleTLSProfileSafari mimics Apple Safari / NSURLSession TLS (uTLS
	// HelloSafari_Auto) + HTTP/2 framing + transparent Brotli decoding.
	AppleTLSProfileSafari AppleTLSProfile = "apple_safari"
	// AppleTLSProfileStdlib bypasses uTLS and delegates directly to the base
	// standard-library *http.Transport.
	AppleTLSProfileStdlib AppleTLSProfile = "stdlib"
)

var appleTLSFallbackCount atomic.Uint64

// AppleTLSFallbackCount returns the cumulative number of requests that fell
// back from the Safari uTLS transport to the standard-library base transport.
func AppleTLSFallbackCount() uint64 {
	return appleTLSFallbackCount.Load()
}

// EffectiveAppleTLSProfile reads ICLOUD_API_APPLE_TLS_PROFILE and returns the
// active profile. It defaults to AppleTLSProfileSafari and returns
// AppleTLSProfileStdlib when set to stdlib, off, false, or 0.
func EffectiveAppleTLSProfile() AppleTLSProfile {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(EnvAppleTLSProfile)))
	switch raw {
	case "stdlib", "off", "false", "0":
		return AppleTLSProfileStdlib
	default:
		return AppleTLSProfileSafari
	}
}

var exactSensitiveAppleHosts = map[string]struct{}{
	"gsa.apple.com":                {},
	"gsa.apple.com.cn":             {},
	"gsa-cn.apple.com":             {},
	"gsas.apple.com":               {},
	"gsas.apple.com.cn":            {},
	"idmsa.apple.com":              {},
	"idmsa.apple.com.cn":           {},
	"appleid.apple.com":            {},
	"appleid.apple.com.cn":         {},
	"account.apple.com":            {},
	"account.apple.com.cn":         {},
	"www.apple.com":                {},
	"www.apple.com.cn":             {},
	"iforgot.apple.com":            {},
	"iforgot.apple.com.cn":         {},
	"id.apple.com":                 {},
	"id.apple.com.cn":              {},
	"static.ess.apple.com":         {},
	"init.ess.apple.com":           {},
	"identity.ess.apple.com":       {},
	"swcdn.apple.com":              {},
	"s.mzstatic.com":               {},
	"albert.apple.com":             {},
	"albert.apple.com.cn":          {},
	"setup.icloud.com":             {},
	"setup.icloud.com.cn":          {},
	"mail.icloud.com":              {},
	"mail.icloud.com.cn":           {},
	"buy.itunes.apple.com":         {},
	"itunes.apple.com":             {},
	"finance-app.itunes.apple.com": {},
}

var sensitiveICloudSubdomainKeywords = map[string]struct{}{
	"buy":             {},
	"setup":           {},
	"auth":            {},
	"gsa":             {},
	"acsegateway":     {},
	"www":             {},
	"www-mail":        {},
	"mail":            {},
	"mailws":          {},
	"maildomainws":    {},
	"mccgateway":      {},
	"quota":           {},
	"family":          {},
	"fresno":          {},
	"gateway":         {},
	"caldav":          {},
	"contacts":        {},
	"fmip":            {},
	"fmf":             {},
	"ckdatabasews":    {},
	"ckdevice":        {},
	"docws":           {},
	"pushws":          {},
	"keyvalueservice": {},
	"sharedstreams":   {},
	"ubiquityws":      {},
	"ws":              {},
}

var sensitiveITunesSubdomainKeywords = map[string]struct{}{
	"buy":         {},
	"setup":       {},
	"auth":        {},
	"gsa":         {},
	"acsegateway": {},
	"init":        {},
	"speedysub":   {},
	"fpinit":      {},
	"play":        {},
	"mzfinance":   {},
	"bag":         {},
	"finance-app": {},
	"amp-api":     {},
}

var wildcardSensitiveAppleSuffixes = []string{
	".ess.apple.com",
	".ips.apple.com",
	".apple-cloudkit.com",
	".icloud-content.com",
	".icloud-content.com.cn",
}

// IsSensitiveAppleHost reports whether host (optionally with port and in any
// case) is a sensitive Apple authentication, setup, or store endpoint that
// should use the Safari/NSURLSession TLS transport profile.
func IsSensitiveAppleHost(host string) bool {
	h := normalizeAppleHost(host)
	if h == "" {
		return false
	}
	if _, ok := exactSensitiveAppleHosts[h]; ok {
		return true
	}

	for _, suffix := range wildcardSensitiveAppleSuffixes {
		if strings.HasSuffix(h, suffix) {
			sub := strings.TrimSuffix(h, suffix)
			return isValidMultiLevelSubdomain(sub)
		}
	}

	for _, suffix := range []string{".icloud.com", ".icloud.com.cn"} {
		if strings.HasSuffix(h, suffix) {
			sub := strings.TrimSuffix(h, suffix)
			return isSensitiveAppleSubdomainPath(sub, sensitiveICloudSubdomainKeywords)
		}
	}
	if strings.HasSuffix(h, ".itunes.apple.com") {
		sub := strings.TrimSuffix(h, ".itunes.apple.com")
		return isSensitiveAppleSubdomainPath(sub, sensitiveITunesSubdomainKeywords)
	}
	return false
}

func isValidMultiLevelSubdomain(sub string) bool {
	if sub == "" || strings.HasPrefix(sub, ".") || strings.HasSuffix(sub, ".") || strings.Contains(sub, "..") {
		return false
	}
	for _, label := range strings.Split(sub, ".") {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
	}
	return true
}

func isSensitiveAppleSubdomainPath(sub string, keywords map[string]struct{}) bool {
	if !isValidMultiLevelSubdomain(sub) {
		return false
	}
	if !strings.Contains(sub, ".") {
		return isSensitiveAppleSubdomainLabel(sub, keywords)
	}
	labels := strings.Split(sub, ".")
	// Match multi-level iCloud/CloudKit/iTunes subdomains where the partition or
	// service label (e.g. a.p12-setup.icloud.com, ws.p12-ckdatabasews.icloud.com)
	// belongs to a sensitive Apple service.
	for _, label := range labels {
		if isSensitiveAppleSubdomainLabel(label, keywords) {
			return true
		}
	}
	return false
}

func normalizeAppleHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	h = strings.TrimSuffix(h, ".")
	return strings.ToLower(strings.TrimSpace(h))
}

func isSensitiveAppleSubdomainLabel(label string, keywords map[string]struct{}) bool {
	if _, ok := keywords[label]; ok {
		return true
	}
	// Regional variants such as setup-cn, gsa-cn, buy-cn, and p12-setup-cn.
	base := strings.TrimSuffix(label, "-cn")
	if _, ok := keywords[base]; ok {
		return true
	}
	// Partitioned hosts such as p42-buy, p12-setup, p142-acsegateway, p12-www-mail.
	if len(base) > 3 && base[0] == 'p' {
		if dash := strings.IndexByte(base, '-'); dash > 1 {
			digits := base[1:dash]
			service := base[dash+1:]
			if allASCII(digits, isASCIIDigit) {
				if _, ok := keywords[service]; ok {
					return true
				}
			}
		}
	}
	return false
}

func allASCII(s string, pred func(byte) bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !pred(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// AppleHTTPTransport builds a proxy-routed RoundTripper wrapped with the
// Safari/NSURLSession uTLS + HTTP/2 + Brotli transport layer for sensitive
// Apple endpoints.
func (c Config) AppleHTTPTransport() (http.RoundTripper, error) {
	base, err := c.HTTPTransport()
	if err != nil {
		return nil, err
	}
	return WrapAppleTransport(base, c.DialContext), nil
}

// NewDirectAppleTransport builds a direct (non-proxied) RoundTripper wrapped
// with the Safari/NSURLSession uTLS + HTTP/2 + Brotli transport layer.
func NewDirectAppleTransport(base *http.Transport) http.RoundTripper {
	if base == nil {
		base = defaultDirectAppleBaseTransport()
	}
	return WrapAppleTransport(base, base.DialContext)
}

func defaultDirectAppleBaseTransport() *http.Transport {
	return &http.Transport{
		Proxy:             nil,
		DialContext:       guardedDirectDialContext,
		ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{
			MinVersion:             tls.VersionTLS12,
			SessionTicketsDisabled: true,
			ClientSessionCache:     nil,
		},
		MaxConnsPerHost:       8,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       appleDefaultIdleConnTimeout,
		TLSHandshakeTimeout:   appleDefaultHandshakeTimeout,
		ResponseHeaderTimeout: 30 * time.Second,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: appleDefaultReadIdleTimeout,
			PingTimeout:     appleDefaultPingTimeout,
		},
	}
}

func guardedDirectDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{
		Timeout:   appleDefaultDialTimeout,
		KeepAlive: appleDefaultDialKeepAlive,
		Control:   guardControl(DefaultPolicy(), nil),
	}
	return d.DialContext(ctx, network, addr)
}

// GuardedDirectDialContext dials a direct TCP connection constrained by the
// process-wide proxy network policy (blocking loopback/link-local/metadata by
// default, plus private ranges in strict mode unless allow-listed).
func GuardedDirectDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return guardedDirectDialContext(ctx, network, addr)
}

var tunFakeIPPrefix = netip.MustParsePrefix("198.18.0.0/15")

// GuardedPublicDialContext dials a direct TCP connection with strict private
// range blocking enabled (blocking loopback, link-local, metadata, RFC 1918,
// ULA, CGNAT, and reserved ranges unless explicitly allow-listed in DefaultPolicy).
func GuardedPublicDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	policy := DefaultPolicy()
	policy.BlockPrivate = true
	d := net.Dialer{
		Timeout:   appleDefaultDialTimeout,
		KeepAlive: appleDefaultDialKeepAlive,
		Control:   guardControl(policy, nil),
	}
	return d.DialContext(ctx, network, addr)
}

// GuardedIMAPDirectDialContext dials a direct IMAP TCP connection while
// blocking loopback, link-local, metadata, RFC 1918, ULA, CGNAT, and other
// non-public ranges against DNS-rebinding SSRF unless explicitly allow-listed
// via ICLOUD_API_PROXY_ALLOW_CIDRS. When strict BlockPrivate mode is not
// enabled, it additionally permits 198.18.0.0/15 (RFC 2544 / Clash·mihomo·sing-box
// TUN Fake-IP) so transparent TUN proxy hosts keep working out of the box.
func GuardedIMAPDirectDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	base := DefaultPolicy()
	policy := Policy{
		BlockPrivate: true,
		Allow:        append([]netip.Prefix(nil), base.Allow...),
	}
	if !base.BlockPrivate {
		policy.Allow = append(policy.Allow, tunFakeIPPrefix)
	}
	d := net.Dialer{
		Timeout:   appleDefaultDialTimeout,
		KeepAlive: appleDefaultDialKeepAlive,
		Control:   guardControl(policy, nil),
	}
	return d.DialContext(ctx, network, addr)
}

// WrapAppleTransport wraps base with a Safari/NSURLSession uTLS + HTTP/2 +
// Brotli transport for sensitive Apple HTTPS hosts while delegating all other
// traffic (or all traffic when EffectiveAppleTLSProfile() == stdlib) to base.
//
// dialContext is always used to establish the underlying TCP/tunnel connection
// so proxy routing and SSRF guards are strictly preserved.
func WrapAppleTransport(base *http.Transport, dialContext func(ctx context.Context, network, addr string) (net.Conn, error)) http.RoundTripper {
	return wrapAppleTransport(base, dialContext, false, false)
}

// WrapAppleTransportHTTP1Only wraps base with a Safari/NSURLSession uTLS
// transport restricted strictly to HTTP/1.1 ALPN and an isolated HTTP/1.1 pool.
// Any fallback to base also remains pinned to HTTP/1.1.
func WrapAppleTransportHTTP1Only(base *http.Transport, dialContext func(ctx context.Context, network, addr string) (net.Conn, error)) http.RoundTripper {
	return wrapAppleTransport(base, dialContext, true, false)
}

func wrapAppleTransport(base *http.Transport, dialContext func(ctx context.Context, network, addr string) (net.Conn, error), http1Only, singleUse bool) *appleRoundTripper {
	if base == nil {
		base = defaultDirectAppleBaseTransport()
	} else {
		// Clone base so each WrapAppleTransport instance owns isolated H1/H2
		// pools and never shares TLSClientConfig.ClientSessionCache across accounts.
		base = base.Clone()
	}
	if base.TLSClientConfig == nil {
		base.TLSClientConfig = &tls.Config{
			MinVersion:             tls.VersionTLS12,
			SessionTicketsDisabled: true,
			ClientSessionCache:     nil,
		}
	} else {
		tlsCfg := base.TLSClientConfig.Clone()
		tlsCfg.SessionTicketsDisabled = true
		tlsCfg.ClientSessionCache = nil
		base.TLSClientConfig = tlsCfg
	}
	if dialContext == nil && base.DialContext != nil {
		dialContext = base.DialContext
	} else if dialContext != nil && base.DialContext == nil {
		base.DialContext = dialContext
	}
	if http1Only || singleUse {
		base.ForceAttemptHTTP2 = false
		base.TLSNextProto = make(map[string]func(authority string, c *tls.Conn) http.RoundTripper)
		base.Protocols = new(http.Protocols)
		base.Protocols.SetHTTP1(true)
		base.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	if singleUse {
		base.DisableKeepAlives = true
		base.MaxIdleConns = 0
		base.MaxIdleConnsPerHost = 0
	}

	idleTimeout := base.IdleConnTimeout
	if idleTimeout <= 0 {
		idleTimeout = appleDefaultIdleConnTimeout
	}
	readIdleTimeout := appleDefaultReadIdleTimeout
	pingTimeout := appleDefaultPingTimeout
	if base.HTTP2 != nil {
		if base.HTTP2.SendPingTimeout > 0 {
			readIdleTimeout = base.HTTP2.SendPingTimeout
		}
		if base.HTTP2.PingTimeout > 0 {
			pingTimeout = base.HTTP2.PingTimeout
		}
	}

	rt := &appleRoundTripper{
		base:        base,
		dialContext: dialContext,
		http1Only:   http1Only || singleUse,
		singleUse:   singleUse,
		protoCache:  make(map[string]appleProto),
		h2Conns:     make(map[string][]*http2.ClientConn),
		h2Dialing:   make(map[string]*h2DialWait),
	}

	if !rt.http1Only {
		rt.h2Transport = &http2.Transport{
			MaxReadFrameSize:           appleSafariH2MaxReadFrameSize,
			MaxDecoderHeaderTableSize:  appleSafariH2HeaderTableSize,
			MaxEncoderHeaderTableSize:  appleSafariH2HeaderTableSize,
			StrictMaxConcurrentStreams: true,
			DisableCompression:         true,
			IdleConnTimeout:            idleTimeout,
			ReadIdleTimeout:            readIdleTimeout,
			PingTimeout:                pingTimeout,
			WriteByteTimeout:           appleDefaultWriteByteTimeout,
		}
	}

	rt.h1Transport = &http.Transport{
		Proxy:                  nil,
		ForceAttemptHTTP2:      false,
		TLSNextProto:           make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		DisableCompression:     true,
		MaxConnsPerHost:        base.MaxConnsPerHost,
		MaxIdleConns:           base.MaxIdleConns,
		MaxIdleConnsPerHost:    base.MaxIdleConnsPerHost,
		IdleConnTimeout:        idleTimeout,
		TLSHandshakeTimeout:    base.TLSHandshakeTimeout,
		ResponseHeaderTimeout:  base.ResponseHeaderTimeout,
		ExpectContinueTimeout:  base.ExpectContinueTimeout,
		MaxResponseHeaderBytes: base.MaxResponseHeaderBytes,
		DisableKeepAlives:      base.DisableKeepAlives,
		DialTLSContext:         rt.dialH1TLSContext,
	}

	return rt
}

type appleProto uint8

const (
	appleProtoUnknown appleProto = iota
	appleProtoH2
	appleProtoH1
)

type h2DialWait struct {
	done chan struct{}
}

type appleRoundTripper struct {
	base        *http.Transport
	dialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	http1Only   bool
	singleUse   bool
	h2Transport *http2.Transport
	h1Transport *http.Transport

	mu         sync.Mutex
	protoCache map[string]appleProto
	h2Conns    map[string][]*http2.ClientConn
	h2Dialing  map[string]*h2DialWait
}

// NewSingleUseTransport returns an isolated HTTP/1.1 Safari uTLS RoundTripper
// with keep-alives disabled while preserving proxy dialing, root CAs, and
// compression settings.
func (rt *appleRoundTripper) NewSingleUseTransport() http.RoundTripper {
	return wrapAppleTransport(rt.base, rt.dialContext, true, true)
}

// IsHTTP1Only reports whether this transport is already restricted strictly to HTTP/1.1.
func (rt *appleRoundTripper) IsHTTP1Only() bool {
	return rt != nil && rt.http1Only
}

// NewHTTP1Transport returns an isolated HTTP/1.1 Safari uTLS RoundTripper
// preserving proxy dialing, root CAs, compression, and single-use settings.
func (rt *appleRoundTripper) NewHTTP1Transport() http.RoundTripper {
	return wrapAppleTransport(rt.base, rt.dialContext, true, rt.singleUse)
}

// NewIsolatedHTTP1Transport returns a fresh, non-pooled HTTP/1.1 Safari uTLS
// RoundTripper with keep-alives enabled for a single Store session lifecycle.
func (rt *appleRoundTripper) NewIsolatedHTTP1Transport() http.RoundTripper {
	return wrapAppleTransport(rt.base, rt.dialContext, true, false)
}

func (rt *appleRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return rt.base.RoundTrip(req)
	}
	if EffectiveAppleTLSProfile() == AppleTLSProfileStdlib {
		return rt.base.RoundTrip(req)
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return rt.base.RoundTrip(req)
	}
	if !IsSensitiveAppleHost(req.URL.Host) {
		return rt.base.RoundTrip(req)
	}

	origReq := req
	disableCompression := rt.base.DisableCompression
	outReq, addedAcceptEncoding := prepareAppleRequest(req, disableCompression)

	addr := canonicalHTTPSAddr(outReq.URL)
	serverName := rt.resolveServerName(outReq.URL.Hostname())

	resp, beforeWrite, err := rt.roundTripApple(outReq, addr, serverName)
	if err != nil {
		if shouldFallbackToBase(err) && isIdempotentSafeForFallback(origReq, beforeWrite) {
			count := appleTLSFallbackCount.Add(1)
			slog.WarnContext(origReq.Context(), "apple uTLS transport fallback to stdlib",
				slog.String("host", origReq.URL.Host),
				slog.String("method", origReq.Method),
				slog.Bool("before_write", beforeWrite),
				slog.Uint64("fallback_count", count),
				slog.String("error", err.Error()),
			)
			fallbackReq, prepErr := restoreRequestForFallback(origReq, beforeWrite)
			if prepErr != nil {
				return nil, err
			}
			return rt.base.RoundTrip(fallbackReq)
		}
		return nil, err
	}

	decompressAppleResponseForRequest(resp, origReq, addedAcceptEncoding, disableCompression)
	return resp, nil
}

// CloseIdleConnections closes idle connections held by the HTTP/2 pool,
// HTTP/1.1 uTLS pool, and underlying base transport.
func (rt *appleRoundTripper) CloseIdleConnections() {
	if rt.base != nil {
		rt.base.CloseIdleConnections()
	}
	if rt.h1Transport != nil {
		rt.h1Transport.CloseIdleConnections()
	}
	if rt.h2Transport != nil {
		rt.h2Transport.CloseIdleConnections()
	}

	var toClose []*http2.ClientConn
	rt.mu.Lock()
	for addr, list := range rt.h2Conns {
		for _, cc := range list {
			st := cc.State()
			if st.Closed || st.Closing {
				continue
			}
			// Mark every pooled connection as non-reusable so in-flight connections
			// can finish their current streams without accepting new requests after
			// proxy/account eviction.
			cc.SetDoNotReuse()
			if st.StreamsActive == 0 && st.StreamsReserved == 0 && st.StreamsPending == 0 {
				toClose = append(toClose, cc)
			}
		}
		delete(rt.h2Conns, addr)
		delete(rt.protoCache, addr)
	}
	for addr := range rt.protoCache {
		delete(rt.protoCache, addr)
	}
	rt.mu.Unlock()

	for _, cc := range toClose {
		_ = cc.Close()
	}
}

func (rt *appleRoundTripper) roundTripApple(req *http.Request, addr, serverName string) (*http.Response, bool, error) {
	if rt.http1Only {
		return rt.roundTripH1(req, addr, serverName, nil)
	}
	ctx := req.Context()
	const maxReserveAttempts = 4
	readRetryUsed := false
	for attempt := 0; attempt < maxReserveAttempts; attempt++ {
		rt.mu.Lock()
		if rt.protoCache[addr] == appleProtoH1 {
			rt.mu.Unlock()
			resp, beforeWrite, err := rt.roundTripH1(req, addr, serverName, nil)
			return resp, beforeWrite, err
		}

		if cc := rt.reserveCachedH2Locked(addr); cc != nil {
			rt.mu.Unlock()
			var wrote atomic.Bool
			tracedReq := req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
				WroteHeaders: func() { wrote.Store(true) },
				WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) },
			}))
			resp, err := cc.RoundTrip(tracedReq)
			if err != nil {
				rt.evictClosedH2(addr, cc)
				wroteAny := wrote.Load()
				beforeWrite := isCachedH2Retryable(err) && !wroteAny
				if beforeWrite && isIdempotentSafeForFallback(req, true) {
					if req.Body != nil && req.Body != http.NoBody && req.GetBody != nil {
						replayed, replayErr := restoreRequestForFallback(req, false)
						if replayErr != nil {
							return nil, false, err
						}
						req = replayed
					}
					continue
				}
				if !wroteAny && !readRetryUsed && isReadOnlyCachedH2Retryable(req, err) {
					readRetryUsed = true
					continue
				}
				return nil, beforeWrite, err
			}
			return resp, false, nil
		}

		if wait, ok := rt.h2Dialing[addr]; ok {
			rt.mu.Unlock()
			select {
			case <-wait.done:
				continue
			case <-ctx.Done():
				return nil, true, ctx.Err()
			}
		}

		wait := &h2DialWait{done: make(chan struct{})}
		rt.h2Dialing[addr] = wait
		rt.mu.Unlock()

		releaseWait := func() {
			rt.mu.Lock()
			if rt.h2Dialing[addr] == wait {
				delete(rt.h2Dialing, addr)
				close(wait.done)
			}
			rt.mu.Unlock()
		}

		uconn, err := rt.dialUTLS(ctx, req, "tcp", addr, serverName, false)
		if err != nil {
			releaseWait()
			return nil, true, err
		}

		negotiated := uconn.ConnectionState().NegotiatedProtocol
		if negotiated == "h2" {
			cc, h2Err := rt.h2Transport.NewClientConn(adaptUTLSConn(uconn))
			if h2Err != nil {
				_ = uconn.Close()
				releaseWait()
				return nil, true, &appleH2InitError{err: h2Err}
			}

			rt.mu.Lock()
			reserved := cc.ReserveNewRequest()
			rt.protoCache[addr] = appleProtoH2
			rt.h2Conns[addr] = append(rt.h2Conns[addr], cc)
			if rt.h2Dialing[addr] == wait {
				delete(rt.h2Dialing, addr)
				close(wait.done)
			}
			rt.mu.Unlock()

			if !reserved {
				rt.evictClosedH2(addr, cc)
				continue
			}
			resp, rtErr := cc.RoundTrip(req)
			if rtErr != nil {
				rt.evictClosedH2(addr, cc)
				return nil, false, rtErr
			}
			return resp, false, nil
		}

		// Server negotiated HTTP/1.1 (or no ALPN). Record protocol and hand off
		// the already-handshaked connection directly to h1Transport so zero
		// handshakes are wasted.
		rt.mu.Lock()
		rt.protoCache[addr] = appleProtoH1
		if rt.h2Dialing[addr] == wait {
			delete(rt.h2Dialing, addr)
			close(wait.done)
		}
		rt.mu.Unlock()

		return rt.roundTripH1(req, addr, serverName, adaptUTLSConn(uconn))
	}
	return nil, true, &appleH2InitError{err: errors.New("apple HTTP/2 connection could not reserve stream")}
}

func (rt *appleRoundTripper) reserveCachedH2Locked(addr string) *http2.ClientConn {
	list := rt.h2Conns[addr]
	if len(list) == 0 {
		return nil
	}
	kept := list[:0]
	var selected *http2.ClientConn
	for _, cc := range list {
		st := cc.State()
		if st.Closed || st.Closing {
			continue
		}
		kept = append(kept, cc)
		if selected == nil && cc.ReserveNewRequest() {
			selected = cc
		}
	}
	if len(kept) == 0 {
		delete(rt.h2Conns, addr)
	} else {
		rt.h2Conns[addr] = kept
	}
	return selected
}

func (rt *appleRoundTripper) evictClosedH2(addr string, target *http2.ClientConn) {
	st := target.State()
	if !st.Closed && !st.Closing {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	list := rt.h2Conns[addr]
	if len(list) == 0 {
		return
	}
	kept := list[:0]
	for _, cc := range list {
		if cc == target {
			continue
		}
		cs := cc.State()
		if cs.Closed || cs.Closing {
			continue
		}
		kept = append(kept, cc)
	}
	if len(kept) == 0 {
		delete(rt.h2Conns, addr)
	} else {
		rt.h2Conns[addr] = kept
	}
}

type h1DialMetaKey struct{}

type h1DialMeta struct {
	req        *http.Request
	serverName string

	mu          sync.Mutex
	preDialed   net.Conn
	dialFailure error
}

func (m *h1DialMeta) takePreDialed() net.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.preDialed
	m.preDialed = nil
	return c
}

func (m *h1DialMeta) closeUnused() {
	if c := m.takePreDialed(); c != nil {
		_ = c.Close()
	}
}

func (m *h1DialMeta) recordDialError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dialFailure = err
}

func (m *h1DialMeta) lastDialError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dialFailure
}

func (rt *appleRoundTripper) roundTripH1(req *http.Request, addr, serverName string, preDialed net.Conn) (*http.Response, bool, error) {
	meta := &h1DialMeta{
		req:        req,
		serverName: serverName,
		preDialed:  preDialed,
	}
	defer meta.closeUnused()

	ctx := context.WithValue(req.Context(), h1DialMetaKey{}, meta)
	h1Req := req.WithContext(ctx)
	resp, err := rt.h1Transport.RoundTrip(h1Req)
	if err != nil {
		if dialErr := meta.lastDialError(); dialErr != nil {
			return nil, true, dialErr
		}
		return nil, false, err
	}
	return resp, false, nil
}

func (rt *appleRoundTripper) dialH1TLSContext(ctx context.Context, network, addr string) (net.Conn, error) {
	var meta *h1DialMeta
	if v := ctx.Value(h1DialMetaKey{}); v != nil {
		meta, _ = v.(*h1DialMeta)
	}
	if meta != nil {
		if pre := meta.takePreDialed(); pre != nil {
			return pre, nil
		}
	}

	var req *http.Request
	serverName := ""
	if meta != nil {
		req = meta.req
		serverName = meta.serverName
	}
	if serverName == "" {
		host, _, err := net.SplitHostPort(addr)
		if err == nil {
			serverName = rt.resolveServerName(host)
		}
	}

	uconn, err := rt.dialUTLS(ctx, req, network, addr, serverName, rt.http1Only)
	if err != nil {
		if meta != nil {
			meta.recordDialError(err)
		}
		return nil, err
	}
	if !rt.http1Only && uconn.ConnectionState().NegotiatedProtocol == "h2" {
		// Peer switched to advertising h2. Clear cached H1 status so future
		// requests probe h2, and redial with HTTP/1.1-only ALPN for this H1 call.
		_ = uconn.Close()
		rt.mu.Lock()
		delete(rt.protoCache, addr)
		rt.mu.Unlock()

		uconn, err = rt.dialUTLS(ctx, req, network, addr, serverName, true)
		if err != nil {
			if meta != nil {
				meta.recordDialError(err)
			}
			return nil, err
		}
	}
	return adaptUTLSConn(uconn), nil
}

func (rt *appleRoundTripper) dialUnderlying(ctx context.Context, req *http.Request, network, addr string) (net.Conn, error) {
	if rt.dialContext != nil {
		return rt.dialContext(ctx, network, addr)
	}
	if rt.base != nil && rt.base.DialContext != nil {
		return rt.base.DialContext(ctx, network, addr)
	}
	if rt.base != nil && rt.base.Proxy != nil && req != nil {
		proxyURL, err := rt.base.Proxy(req)
		if err != nil {
			return nil, err
		}
		if proxyURL != nil {
			var proxyTLS *tls.Config
			if rt.base.TLSClientConfig != nil {
				proxyTLS = rt.base.TLSClientConfig.Clone()
				proxyTLS.ServerName = ""
			}
			proxyCfg := Config{
				Endpoint:  proxyURL.String(),
				TLSConfig: proxyTLS,
			}
			return proxyCfg.DialContext(ctx, network, addr)
		}
	}
	return guardedDirectDialContext(ctx, network, addr)
}

func (rt *appleRoundTripper) dialUTLS(ctx context.Context, req *http.Request, network, addr, serverName string, forceHTTP1ALPN bool) (*utls.UConn, error) {
	rawConn, err := rt.dialUnderlying(ctx, req, network, addr)
	if err != nil {
		return nil, err
	}

	utlsCfg := rt.buildUTLSConfig(serverName, forceHTTP1ALPN)

	spec, specErr := buildSafariClientHelloSpec(utlsCfg.NextProtos, utlsCfg.MinVersion, utlsCfg.MaxVersion)
	if specErr != nil {
		_ = rawConn.Close()
		return nil, &utlsHandshakeError{err: specErr}
	}
	uconn := utls.UClient(rawConn, utlsCfg, utls.HelloCustom)
	if applyErr := uconn.ApplyPreset(&spec); applyErr != nil {
		_ = rawConn.Close()
		return nil, &utlsHandshakeError{err: applyErr}
	}

	handshakeTimeout := appleDefaultHandshakeTimeout
	if rt.base != nil && rt.base.TLSHandshakeTimeout > 0 {
		handshakeTimeout = rt.base.TLSHandshakeTimeout
	}
	handshakeCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	if err := uconn.HandshakeContext(handshakeCtx); err != nil {
		_ = rawConn.Close()
		if isUTLSNetworkTransportError(err) {
			return nil, err
		}
		return nil, &utlsHandshakeError{err: err}
	}
	return uconn, nil
}

// isUTLSNetworkTransportError identifies transient network/proxy disconnect or
// timeout errors during a uTLS handshake. These must never trigger a silent
// downgrade from Safari uTLS to Go stdlib TLS mid-session.
func isUTLSNetworkTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		// crypto/tls and utls wrap remote TLS alerts (e.g. handshake_failure)
		// in *net.OpError{Op: "remote error"}. Those are genuine TLS protocol
		// rejections, not transient network/proxy drops.
		if opErr.Op != "remote error" {
			return true
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

func (rt *appleRoundTripper) resolveServerName(targetHost string) string {
	if rt.base != nil && rt.base.TLSClientConfig != nil && rt.base.TLSClientConfig.ServerName != "" {
		return rt.base.TLSClientConfig.ServerName
	}
	return strings.Trim(targetHost, "[]")
}

func (rt *appleRoundTripper) buildUTLSConfig(serverName string, forceHTTP1ALPN bool) *utls.Config {
	nextProtos := []string{"h2", "http/1.1"}
	if forceHTTP1ALPN {
		nextProtos = []string{"http/1.1"}
	}
	cfg := &utls.Config{
		ServerName:             serverName,
		MinVersion:             tls.VersionTLS12,
		NextProtos:             nextProtos,
		InsecureSkipVerify:     false,
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
	}
	if rt.base != nil && rt.base.TLSClientConfig != nil {
		src := rt.base.TLSClientConfig
		cfg.RootCAs = src.RootCAs
		if src.MinVersion >= tls.VersionTLS12 {
			cfg.MinVersion = src.MinVersion
		}
		if src.MaxVersion != 0 {
			cfg.MaxVersion = src.MaxVersion
		}
		cfg.VerifyPeerCertificate = src.VerifyPeerCertificate
		cfg.Time = src.Time
		cfg.Rand = src.Rand
		cfg.KeyLogWriter = src.KeyLogWriter
	}
	return cfg
}

type utlsHandshakeError struct {
	err error
}

func (e *utlsHandshakeError) Error() string {
	return fmt.Sprintf("apple uTLS handshake: %v", e.err)
}

func (e *utlsHandshakeError) Unwrap() error { return e.err }

type appleH2InitError struct {
	err error
}

func (e *appleH2InitError) Error() string {
	return fmt.Sprintf("apple HTTP/2 init: %v", e.err)
}

func (e *appleH2InitError) Unwrap() error { return e.err }

func shouldFallbackToBase(err error) bool {
	if err == nil {
		return false
	}
	var hsErr *utlsHandshakeError
	var h2Err *appleH2InitError
	if !errors.As(err, &hsErr) && !errors.As(err, &h2Err) {
		return false
	}
	// Never treat caller cancellation, transient network/proxy drops,
	// proxy/policy rejection, or certificate chain verification failure as a
	// uTLS compatibility fallback trigger.
	if isUTLSNetworkTransportError(err) {
		return false
	}
	if errors.Is(err, ErrBlockedAddress) || errors.Is(err, ErrAuthentication) {
		return false
	}
	var connectErr *ConnectError
	if errors.As(err, &connectErr) {
		return false
	}
	var certVerifyErr *utls.CertificateVerificationError
	var unknownAuthErr x509.UnknownAuthorityError
	var certInvalidErr x509.CertificateInvalidError
	var hostnameErr x509.HostnameError
	var sysRootsErr x509.SystemRootsError
	if errors.As(err, &certVerifyErr) ||
		errors.As(err, &unknownAuthErr) ||
		errors.As(err, &certInvalidErr) ||
		errors.As(err, &hostnameErr) ||
		errors.As(err, &sysRootsErr) {
		return false
	}
	return true
}

func isIdempotentSafeForFallback(req *http.Request, beforeWrite bool) bool {
	if req == nil {
		return false
	}
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil || beforeWrite
	default:
		// Never silently downgrade mutating Apple requests (POST/PUT/PATCH/DELETE)
		// from Safari uTLS to Go stdlib TLS; keep Go TLS strictly opt-in via profile=stdlib.
		return false
	}
}

func restoreRequestForFallback(origReq *http.Request, beforeWrite bool) (*http.Request, error) {
	if beforeWrite || origReq.Body == nil || origReq.Body == http.NoBody {
		return origReq, nil
	}
	if origReq.GetBody == nil {
		return nil, errors.New("request body is not replayable")
	}
	body, err := origReq.GetBody()
	if err != nil {
		return nil, err
	}
	cloned := origReq.Clone(origReq.Context())
	cloned.Body = body
	return cloned, nil
}

func isCachedH2Retryable(err error) bool {
	if err == nil {
		return false
	}
	// Only retry when http2 explicitly reports no connection was acquired;
	// never infer unsent state from GOAWAY or closed-connection error text.
	return errors.Is(err, http2.ErrNoCachedConn)
}

func isReadOnlyCachedH2Retryable(req *http.Request, err error) bool {
	if req == nil || err == nil {
		return false
	}
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
	default:
		return false
	}
	if req.Body != nil && req.Body != http.NoBody {
		return false
	}
	return errors.Is(err, http2.ErrNoCachedConn) || strings.Contains(err.Error(), "client conn not usable")
}

func canonicalHTTPSAddr(u *url.URL) string {
	host := u.Host
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), "443")
}

// utlsConnAdapter exposes crypto/tls.ConnectionState on top of *utls.UConn so
// golang.org/x/net/http2 populates http.Response.TLS accurately.
type utlsConnAdapter struct {
	*utls.UConn
}

func adaptUTLSConn(c *utls.UConn) net.Conn {
	return &utlsConnAdapter{UConn: c}
}

func (a *utlsConnAdapter) ConnectionState() tls.ConnectionState {
	st := a.UConn.ConnectionState()
	return tls.ConnectionState{
		Version:                     st.Version,
		HandshakeComplete:           st.HandshakeComplete,
		DidResume:                   st.DidResume,
		CipherSuite:                 st.CipherSuite,
		NegotiatedProtocol:          st.NegotiatedProtocol,
		NegotiatedProtocolIsMutual:  st.NegotiatedProtocolIsMutual,
		ServerName:                  st.ServerName,
		PeerCertificates:            st.PeerCertificates,
		VerifiedChains:              st.VerifiedChains,
		SignedCertificateTimestamps: st.SignedCertificateTimestamps,
		OCSPResponse:                st.OCSPResponse,
		TLSUnique:                   st.TLSUnique,
		ECHAccepted:                 st.ECHAccepted,
	}
}

func prepareAppleRequest(req *http.Request, disableCompression bool) (*http.Request, bool) {
	if disableCompression ||
		req.Method == http.MethodHead ||
		req.Header.Get("Accept-Encoding") != "" ||
		req.Header.Get("Range") != "" ||
		req.Header.Get("Upgrade") != "" {
		return req, false
	}
	cloned := req.Clone(req.Context())
	if cloned.Header == nil {
		cloned.Header = make(http.Header)
	}
	cloned.Header.Set("Accept-Encoding", appleDefaultAcceptEncoding)
	return cloned, true
}

func decompressAppleResponse(resp *http.Response, method string, addedAcceptEncoding, disableCompression bool) {
	decompressAppleResponseWithFlags(resp, method, addedAcceptEncoding, true, false, disableCompression)
}

func decompressAppleResponseForRequest(resp *http.Response, origReq *http.Request, addedAcceptEncoding, disableCompression bool) {
	method := ""
	hasRange := false
	explicitBR := false
	if origReq != nil {
		method = origReq.Method
		hasRange = origReq.Header.Get("Range") != ""
		explicitBR = requestExplicitlyAcceptsToken(origReq, "br")
	}
	decompressAppleResponseWithFlags(resp, method, addedAcceptEncoding, addedAcceptEncoding || explicitBR, hasRange, disableCompression)
}

func decompressAppleResponseWithFlags(resp *http.Response, method string, addedAcceptEncoding, allowBrotli, hasRange, disableCompression bool) {
	if resp == nil || resp.Body == nil || disableCompression || hasRange {
		return
	}
	if method == http.MethodHead ||
		resp.StatusCode == http.StatusNoContent ||
		resp.StatusCode == http.StatusNotModified {
		return
	}

	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch encoding {
	case "br":
		if allowBrotli {
			resp.Body = &brotliReadCloser{
				reader: brotli.NewReader(resp.Body),
				closer: resp.Body,
			}
			clearEncodingHeaders(resp)
		}
	case "gzip", "x-gzip":
		if addedAcceptEncoding {
			resp.Body = &lazyGzipReadCloser{body: resp.Body}
			clearEncodingHeaders(resp)
		}
	case "deflate":
		if addedAcceptEncoding {
			resp.Body = &lazyDeflateReadCloser{body: resp.Body}
			clearEncodingHeaders(resp)
		}
	}
}

func requestExplicitlyAcceptsToken(req *http.Request, token string) bool {
	if req == nil {
		return false
	}
	for _, raw := range req.Header.Values("Accept-Encoding") {
		for _, item := range strings.Split(raw, ",") {
			name, params, _ := strings.Cut(item, ";")
			if strings.EqualFold(strings.TrimSpace(name), token) {
				if strings.Contains(strings.ToLower(strings.ReplaceAll(params, " ", "")), "q=0") &&
					!strings.Contains(strings.ToLower(strings.ReplaceAll(params, " ", "")), "q=0.") {
					return false
				}
				return true
			}
		}
	}
	return false
}

func clearEncodingHeaders(resp *http.Response) {
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Uncompressed = true
}

type brotliReadCloser struct {
	reader    io.Reader
	closer    io.Closer
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func (b *brotliReadCloser) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, http.ErrBodyReadAfterClose
	}
	if b.reader == nil {
		return 0, io.EOF
	}
	return b.reader.Read(p)
}

func (b *brotliReadCloser) Close() error {
	b.closed.Store(true)
	b.closeOnce.Do(func() {
		if b.closer != nil {
			b.closeErr = b.closer.Close()
		}
	})
	return b.closeErr
}

type lazyGzipReadCloser struct {
	body      io.ReadCloser
	zr        *gzip.Reader
	err       error
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func (g *lazyGzipReadCloser) Read(p []byte) (int, error) {
	if g.closed.Load() {
		return 0, http.ErrBodyReadAfterClose
	}
	if g.zr == nil {
		if g.err != nil {
			return 0, g.err
		}
		zr, err := gzip.NewReader(g.body)
		if err != nil {
			g.err = err
			return 0, err
		}
		g.zr = zr
	}
	return g.zr.Read(p)
}

func (g *lazyGzipReadCloser) Close() error {
	g.closed.Store(true)
	g.closeOnce.Do(func() {
		var firstErr error
		if g.zr != nil {
			firstErr = g.zr.Close()
		}
		if g.body != nil {
			if err := g.body.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		g.closeErr = firstErr
	})
	return g.closeErr
}

type lazyDeflateReadCloser struct {
	body      io.ReadCloser
	rc        io.ReadCloser
	err       error
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func (d *lazyDeflateReadCloser) Read(p []byte) (int, error) {
	if d.closed.Load() {
		return 0, http.ErrBodyReadAfterClose
	}
	if d.rc == nil {
		if d.err != nil {
			return 0, d.err
		}
		br := bufio.NewReader(d.body)
		peek, err := br.Peek(2)
		if err != nil && err != io.EOF {
			d.err = err
			return 0, err
		}
		if len(peek) == 2 && peek[0]&0x0f == 8 && (uint16(peek[0])<<8|uint16(peek[1]))%31 == 0 {
			saved := append([]byte(nil), peek...)
			if zr, zerr := zlib.NewReader(br); zerr == nil {
				d.rc = zr
			} else {
				// zlib.NewReader may have consumed the 2-byte header before failing.
				d.rc = flate.NewReader(io.MultiReader(bytes.NewReader(saved), br))
			}
		} else {
			d.rc = flate.NewReader(br)
		}
	}
	return d.rc.Read(p)
}

func (d *lazyDeflateReadCloser) Close() error {
	d.closed.Store(true)
	d.closeOnce.Do(func() {
		var firstErr error
		if d.rc != nil {
			firstErr = d.rc.Close()
		}
		if d.body != nil {
			if err := d.body.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		d.closeErr = firstErr
	})
	return d.closeErr
}
