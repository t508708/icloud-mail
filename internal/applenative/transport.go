package applenative

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"time"
)

const (
	nativeMinTLSHandshakeTimeout = 20 * time.Second
	nativeMaxIdleConnTimeout     = 45 * time.Second
	nativeTransientRetryDelay    = 150 * time.Millisecond
)

var errNativeRequestBuild = errors.New("native request build failed")

// hardenHTTPTransport lifts default TLS handshake timeout to 20s, bounds idle
// connection lifetime below Apple edge idle close, and enables HTTP/2 ping
// liveness checks when HTTP/2 is allowed.
func hardenHTTPTransport(tr *http.Transport, http1Only bool) {
	hardenHTTPTransportWithIsolation(tr, http1Only, false)
}

func hardenHTTPTransportWithIsolation(tr *http.Transport, http1Only, singleUse bool) {
	if tr == nil {
		return
	}
	if tr.TLSHandshakeTimeout == 0 || tr.TLSHandshakeTimeout <= 10*time.Second {
		tr.TLSHandshakeTimeout = nativeMinTLSHandshakeTimeout
	}
	if tr.IdleConnTimeout == 0 || tr.IdleConnTimeout > nativeMaxIdleConnTimeout {
		tr.IdleConnTimeout = nativeMaxIdleConnTimeout
	}
	if !http1Only && tr.HTTP2 == nil {
		tr.HTTP2 = &http.HTTP2Config{
			SendPingTimeout: 30 * time.Second,
			PingTimeout:     10 * time.Second,
		}
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
		tr.TLSClientConfig.MinVersion = max(tr.TLSClientConfig.MinVersion, tls.VersionTLS12)
	}
	if singleUse {
		tr.TLSClientConfig.SessionTicketsDisabled = true
		tr.TLSClientConfig.ClientSessionCache = nil
	} else {
		// Always allocate an isolated per-transport LRU cache so cloned transports
		// reuse TLS sessions within one account pool without ever sharing tickets
		// across accounts or with the caller's base transport.
		tr.TLSClientConfig.SessionTicketsDisabled = false
		tr.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(16)
	}
}

func isTransientNativeTransportError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{
		"eof",
		"connection reset",
		"broken pipe",
		"tls handshake timeout",
		"client connection lost",
		"http2: client connection",
		"use of closed network connection",
		"server closed idle connection",
	} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

// doNativeWithTransientRetry executes an HTTP request with at most one fresh-connection
// redial when the transport fails transiently (HTTPStatus==0) and either the request
// is idempotent or no header bytes were written to the wire yet.
func doNativeWithTransientRetry(ctx context.Context, client *http.Client, idempotent bool, buildReq func() (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; attempt < 2; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errNativeRequestBuild, err)
		}
		enteredTransport := false
		wroteHeaders := false
		trace := &httptrace.ClientTrace{
			GetConn:      func(string) { enteredTransport = true },
			WroteHeaders: func() { wroteHeaders = true },
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		resp, doErr := client.Do(req)
		if doErr == nil {
			return resp, nil
		}
		canRetry := idempotent || (enteredTransport && !wroteHeaders)
		if attempt == 0 && ctx.Err() == nil && canRetry && isTransientNativeTransportError(doErr) {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			client.CloseIdleConnections()
			timer := time.NewTimer(nativeTransientRetryDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
			continue
		}
		return resp, doErr
	}
	return nil, errors.New("native request exhausted")
}

// TransportWrapper can rebuild a decorator around a replacement transport.
// Unwrapping alone would silently drop observation or proxy policy.
type TransportWrapper interface {
	http.RoundTripper
	UnwrapTransport() http.RoundTripper
	WithBaseTransport(http.RoundTripper) http.RoundTripper
}

// ForceHTTP1Transport isolates protocol and connection settings from shared clients.
// When singleUse is false, outer wrappers that already expose an account-isolated
// pooled HTTP/1.1 transport are reused directly to avoid cold TCP/TLS handshakes.
func ForceHTTP1Transport(rt http.RoundTripper, singleUse bool) http.RoundTripper {
	if !singleUse && rt != nil {
		if h1Check, ok := rt.(interface{ IsHTTP1Only() bool }); ok && h1Check.IsHTTP1Only() {
			return rt
		}
		if factory, ok := rt.(interface{ NewHTTP1Transport() http.RoundTripper }); ok {
			if h1 := factory.NewHTTP1Transport(); h1 != nil {
				return h1
			}
		}
	}
	var wrappers []TransportWrapper
	for {
		wrapper, ok := rt.(TransportWrapper)
		if !ok {
			break
		}
		wrappers = append(wrappers, wrapper)
		rt = wrapper.UnwrapTransport()
	}
	if singleUse {
		if factory, ok := rt.(interface{ NewSingleUseTransport() http.RoundTripper }); ok {
			if single := factory.NewSingleUseTransport(); single != nil {
				for i := len(wrappers) - 1; i >= 0; i-- {
					single = wrappers[i].WithBaseTransport(single)
				}
				return single
			}
		}
	} else {
		if h1Check, ok := rt.(interface{ IsHTTP1Only() bool }); ok && h1Check.IsHTTP1Only() {
			if len(wrappers) != 0 {
				return wrappers[0]
			}
			return rt
		}
		if factory, ok := rt.(interface{ NewHTTP1Transport() http.RoundTripper }); ok {
			if h1 := factory.NewHTTP1Transport(); h1 != nil {
				for i := len(wrappers) - 1; i >= 0; i-- {
					h1 = wrappers[i].WithBaseTransport(h1)
				}
				return h1
			}
		}
	}
	base, ok := rt.(*http.Transport)
	if rt != nil && !ok {
		// Opaque transports, including caller-provided mocks, own their protocol.
		if len(wrappers) != 0 {
			return wrappers[0]
		}
		return rt
	}
	var clone *http.Transport
	if base == nil {
		if defaults, ok := http.DefaultTransport.(*http.Transport); ok {
			clone = defaults.Clone()
			clone.Proxy = nil
		} else {
			clone = new(http.Transport)
		}
	} else {
		clone = base.Clone()
	}
	clone.ForceAttemptHTTP2 = false
	clone.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	clone.Protocols = new(http.Protocols)
	clone.Protocols.SetHTTP1(true)
	hardenHTTPTransportWithIsolation(clone, true, singleUse)
	if clone.TLSClientConfig == nil {
		clone.TLSClientConfig = new(tls.Config)
	}
	cfg := clone.TLSClientConfig
	cfg.MinVersion = max(cfg.MinVersion, tls.VersionTLS12)
	cfg.NextProtos = []string{"http/1.1"}
	if cfg.RootCAs == nil {
		cfg.RootCAs = AppleRootCertPool()
	}
	if singleUse {
		cfg.SessionTicketsDisabled = true
		cfg.ClientSessionCache = nil
		clone.DisableKeepAlives = true
	}
	rt = clone
	for i := len(wrappers) - 1; i >= 0; i-- {
		rt = wrappers[i].WithBaseTransport(rt)
	}
	return rt
}

// isPooledRoundTripper reports whether rt explicitly marks itself as a shared
// account-isolated pool whose idle connections must not be torn down per call.
func isPooledRoundTripper(rt http.RoundTripper) bool {
	if p, ok := rt.(interface{ IsPooled() bool }); ok && p.IsPooled() {
		return true
	}
	return false
}

// closeIdleIfUnpooled closes idle connections only when client owns a freshly
// allocated non-pooled transport rather than a caller-managed pooled transport.
func closeIdleIfUnpooled(client *http.Client, _ http.RoundTripper) {
	if client == nil {
		return
	}
	if isPooledRoundTripper(client.Transport) {
		return
	}
	client.CloseIdleConnections()
}
