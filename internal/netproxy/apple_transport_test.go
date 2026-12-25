package netproxy

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"golang.org/x/net/http2"
)

func TestEffectiveAppleTLSProfile(t *testing.T) {
	t.Run("default_is_safari", func(t *testing.T) {
		t.Setenv(EnvAppleTLSProfile, "")
		if got := EffectiveAppleTLSProfile(); got != AppleTLSProfileSafari {
			t.Fatalf("got %q, want %q", got, AppleTLSProfileSafari)
		}
	})

	for _, tc := range []struct {
		raw  string
		want AppleTLSProfile
	}{
		{"apple_safari", AppleTLSProfileSafari},
		{"APPLE_SAFARI", AppleTLSProfileSafari},
		{"  apple_safari  ", AppleTLSProfileSafari},
		{"stdlib", AppleTLSProfileStdlib},
		{"STDLIB", AppleTLSProfileStdlib},
		{"off", AppleTLSProfileStdlib},
		{"false", AppleTLSProfileStdlib},
		{"0", AppleTLSProfileStdlib},
		{"  Off ", AppleTLSProfileStdlib},
	} {
		t.Run("env_"+strings.TrimSpace(tc.raw), func(t *testing.T) {
			t.Setenv(EnvAppleTLSProfile, tc.raw)
			if got := EffectiveAppleTLSProfile(); got != tc.want {
				t.Fatalf("env=%q -> %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestIsSensitiveAppleHost(t *testing.T) {
	sensitive := []string{
		"gsa.apple.com",
		"GSA.APPLE.COM",
		"gsa.apple.com:443",
		"gsa.apple.com.",
		"gsa-cn.apple.com",
		"gsas.apple.com",
		"idmsa.apple.com",
		"IDMSA.APPLE.COM:443",
		"appleid.apple.com",
		"appleid.apple.com.cn",
		"account.apple.com",
		"account.apple.com.cn",
		"www.apple.com",
		"iforgot.apple.com",
		"id.apple.com",
		"static.ess.apple.com",
		"init.ess.apple.com",
		"identity.ess.apple.com",
		"swcdn.apple.com",
		"s.mzstatic.com",
		"albert.apple.com",
		"itunes.apple.com",
		"setup.icloud.com",
		"setup.icloud.com.cn",
		"www.icloud.com",
		"www-mail.icloud.com",
		"p12-mailws.icloud.com",
		"p12-maildomainws.icloud.com",
		"p12-mccgateway.icloud.com",
		"p12-quota.icloud.com",
		"p12-family.icloud.com",
		"p12-fresno.icloud.com",
		"p12-gateway.icloud.com",
		"p12-caldav.icloud.com",
		"p12-contacts.icloud.com",
		"p12-fmip.icloud.com",
		"p12-fmf.icloud.com",
		"p12-www-mail-cn.icloud.com.cn",
		"buy.itunes.apple.com",
		"p42-buy.itunes.apple.com",
		"P12-BUY.ITUNES.APPLE.COM:443",
		"init.itunes.apple.com",
		"auth.itunes.apple.com",
		"speedysub.itunes.apple.com",
		"fpinit.itunes.apple.com",
		"play.itunes.apple.com",
		"mzfinance.itunes.apple.com",
		"bag.itunes.apple.com",
		"p12-play-cn.itunes.apple.com",
		"p12-setup.icloud.com",
		"p05-setup.icloud.com.cn",
		"p142-acsegateway.icloud.com",
		"p01-auth.icloud.com",
		"p9-gsa.icloud.com",
		"acsegateway.icloud.com",
		"auth.icloud.com",
		"gsa.icloud.com",
		"idmsa.apple.com.cn",
		"gsa.apple.com.cn",
		"iforgot.apple.com.cn",
		"finance-app.itunes.apple.com",
		"mail.icloud.com",
		"mail.icloud.com.cn",
		"p12-ckdatabasews.icloud.com",
		"p12-docws.icloud.com",
		"p12-pushws.icloud.com",
		"p12-keyvalueservice.icloud.com",
		"a.p12-setup.icloud.com",
		"ws.p12-ckdatabasews.icloud.com",
		"custom.ess.apple.com",
		"init.ips.apple.com",
		"api.apple-cloudkit.com",
		"cvws.icloud-content.com",
		"cvws.icloud-content.com.cn",
	}
	for _, host := range sensitive {
		if !IsSensitiveAppleHost(host) {
			t.Errorf("IsSensitiveAppleHost(%q) = false, want true", host)
		}
	}

	nonSensitive := []string{
		"",
		"example.com",
		"apple.com",
		"gsa.apple.com.evil.com",
		"evil-gsa.apple.com",
		"p-setup.icloud.com",
		"p12x-setup.icloud.com",
		"127.0.0.1",
		"127.0.0.1:443",
		"[::1]:443",
	}
	for _, host := range nonSensitive {
		if IsSensitiveAppleHost(host) {
			t.Errorf("IsSensitiveAppleHost(%q) = true, want false", host)
		}
	}
}

type testAppleTLSFixture struct {
	server        *httptest.Server
	rootCAs       *x509.CertPool
	clientHellos  []*tls.ClientHelloInfo
	mu            sync.Mutex
	seenAcceptEnc []string
}

func newTestAppleTLSServer(t *testing.T, enableHTTP2 bool, dnsNames []string) *testAppleTLSFixture {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Apple Root CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafTLSCert := tls.Certificate{
		Certificate: [][]byte{leafDER, caDER},
		PrivateKey:  leafKey,
	}

	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	fixture := &testAppleTLSFixture{rootCAs: pool}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		fixture.seenAcceptEnc = append(fixture.seenAcceptEnc, r.Header.Get("Accept-Encoding"))
		fixture.mu.Unlock()

		switch r.URL.Path {
		case "/br":
			var buf bytes.Buffer
			bw := brotli.NewWriter(&buf)
			_, _ = bw.Write([]byte(`{"status":"ok","encoding":"brotli","proto":"` + r.Proto + `"}`))
			_ = bw.Close()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
		case "/gzip":
			var buf bytes.Buffer
			gw := gzip.NewWriter(&buf)
			_, _ = gw.Write([]byte(`{"status":"ok","encoding":"gzip"}`))
			_ = gw.Close()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
		case "/echo-ae":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(r.Header.Get("Accept-Encoding")))
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("plain:" + r.Proto))
		}
	})

	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = enableHTTP2
	nextProtos := []string{"http/1.1"}
	if enableHTTP2 {
		nextProtos = []string{"h2", "http/1.1"}
	}
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{leafTLSCert},
		NextProtos:   nextProtos,
		MinVersion:   tls.VersionTLS12,
		GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
			fixture.mu.Lock()
			fixture.clientHellos = append(fixture.clientHellos, chi)
			fixture.mu.Unlock()
			return nil, nil
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	fixture.server = srv
	return fixture
}

func TestWrapAppleTransport_HTTP2_UTLS_Brotli_Reuse_And_CloseIdle(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))

	fixture := newTestAppleTLSServer(t, true, []string{"gsa.apple.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	var dialCount atomic.Int32
	var dialedTargets []string
	var dialMu sync.Mutex
	customDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCount.Add(1)
		dialMu.Lock()
		dialedTargets = append(dialedTargets, addr)
		dialMu.Unlock()
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}

	base := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
	}

	rt := WrapAppleTransport(base, customDial)
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	// 1. Brotli response over H2 + uTLS
	resp, err := client.Get("https://gsa.apple.com/br")
	if err != nil {
		t.Fatalf("GET /br failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read /br body failed: %v", err)
	}
	if resp.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2, got %s", resp.Proto)
	}
	if resp.TLS == nil || !resp.TLS.HandshakeComplete || resp.TLS.NegotiatedProtocol != "h2" {
		t.Fatalf("unexpected resp.TLS = %+v", resp.TLS)
	}
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("Content-Encoding was not cleared: %q", resp.Header.Get("Content-Encoding"))
	}
	if resp.Header.Get("Content-Length") != "" || resp.ContentLength != -1 || !resp.Uncompressed {
		t.Fatalf("unexpected content-length/uncompressed: header=%q len=%d uncompressed=%v",
			resp.Header.Get("Content-Length"), resp.ContentLength, resp.Uncompressed)
	}
	wantBR := `{"status":"ok","encoding":"brotli","proto":"HTTP/2.0"}`
	if string(body) != wantBR {
		t.Fatalf("brotli body = %q, want %q", string(body), wantBR)
	}

	// Verify ClientHello carried Safari SNI + ALPN [h2, http/1.1] + auto Accept-Encoding.
	fixture.mu.Lock()
	if len(fixture.clientHellos) != 1 {
		fixture.mu.Unlock()
		t.Fatalf("clientHellos count = %d, want 1", len(fixture.clientHellos))
	}
	chi := fixture.clientHellos[0]
	ae := fixture.seenAcceptEnc[0]
	fixture.mu.Unlock()
	if chi.ServerName != "gsa.apple.com" {
		t.Fatalf("ClientHello ServerName = %q, want gsa.apple.com", chi.ServerName)
	}
	if len(chi.SupportedProtos) < 2 || chi.SupportedProtos[0] != "h2" || chi.SupportedProtos[1] != "http/1.1" {
		t.Fatalf("ClientHello ALPN = %v, want [h2 http/1.1]", chi.SupportedProtos)
	}
	if ae != "gzip, deflate, br" {
		t.Fatalf("server saw Accept-Encoding = %q, want %q", ae, "gzip, deflate, br")
	}

	// 2. Gzip response should also transparently decompress on the same reused H2 conn.
	resp2, err := client.Get("https://gsa.apple.com/gzip")
	if err != nil {
		t.Fatalf("GET /gzip failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if string(body2) != `{"status":"ok","encoding":"gzip"}` {
		t.Fatalf("gzip body = %q", string(body2))
	}

	// 3. Custom Accept-Encoding must be preserved untouched.
	reqCustom, _ := http.NewRequest(http.MethodGet, "https://gsa.apple.com/echo-ae", nil)
	reqCustom.Header.Set("Accept-Encoding", "identity")
	resp3, err := client.Do(reqCustom)
	if err != nil {
		t.Fatalf("GET /echo-ae failed: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if string(body3) != "identity" {
		t.Fatalf("custom Accept-Encoding mutated: got %q, want identity", string(body3))
	}

	// All 3 requests must have reused the single H2 connection.
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("dialCount before CloseIdleConnections = %d, want 1 (single H2 reuse)", got)
	}
	dialMu.Lock()
	if len(dialedTargets) == 0 || dialedTargets[0] != "gsa.apple.com:443" {
		dialMu.Unlock()
		t.Fatalf("dialedTargets = %v, want [gsa.apple.com:443]", dialedTargets)
	}
	dialMu.Unlock()

	// 4. CloseIdleConnections must tear down idle H2 connection so the next request redials.
	type idleCloser interface{ CloseIdleConnections() }
	closer, ok := rt.(idleCloser)
	if !ok {
		t.Fatal("wrapped transport does not implement CloseIdleConnections()")
	}
	closer.CloseIdleConnections()

	resp4, err := client.Get("https://gsa.apple.com/br")
	if err != nil {
		t.Fatalf("GET /br after CloseIdleConnections failed: %v", err)
	}
	_, _ = io.ReadAll(resp4.Body)
	_ = resp4.Body.Close()

	if got := dialCount.Load(); got != 2 {
		t.Fatalf("dialCount after CloseIdleConnections = %d, want 2", got)
	}
}

func TestWrapAppleTransport_HTTP1_FallbackALPN_Reuse_And_Brotli(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))

	// HTTP/1.1-only TLS server
	fixture := newTestAppleTLSServer(t, false, []string{"setup.icloud.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	var dialCount atomic.Int32
	customDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCount.Add(1)
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}

	base := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
	}

	rt := WrapAppleTransport(base, customDial)
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	for i := 0; i < 2; i++ {
		resp, err := client.Get("https://setup.icloud.com/br")
		if err != nil {
			t.Fatalf("req %d GET /br failed: %v", i, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("req %d read failed: %v", i, err)
		}
		if resp.ProtoMajor != 1 || resp.ProtoMinor != 1 {
			t.Fatalf("req %d expected HTTP/1.1, got %s", i, resp.Proto)
		}
		want := `{"status":"ok","encoding":"brotli","proto":"HTTP/1.1"}`
		if string(body) != want {
			t.Fatalf("req %d body = %q, want %q", i, string(body), want)
		}
	}

	// First probe handshake must be handed off to h1Transport and reused via keep-alive.
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("H1 dialCount = %d, want 1 (zero-waste handoff + keep-alive)", got)
	}

	rt.(interface{ CloseIdleConnections() }).CloseIdleConnections()

	resp, err := client.Get("https://setup.icloud.com/br")
	if err != nil {
		t.Fatalf("GET after CloseIdleConnections failed: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if got := dialCount.Load(); got != 2 {
		t.Fatalf("H1 dialCount after CloseIdleConnections = %d, want 2", got)
	}
}

func TestWrapAppleTransport_StdlibProfileAndNonSensitiveBypass(t *testing.T) {
	fixture := newTestAppleTLSServer(t, true, []string{"gsa.apple.com", "example.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	var baseDialCount atomic.Int32
	var utlsDialCount atomic.Int32

	base := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			baseDialCount.Add(1)
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
		},
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
	}
	utlsDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		utlsDialCount.Add(1)
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}

	rt := WrapAppleTransport(base, utlsDial)
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	// 1. In safari mode, non-sensitive host bypasses uTLS and goes directly to base.
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))
	resp, err := client.Get("https://example.com/plain")
	if err != nil {
		t.Fatalf("non-sensitive GET failed: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if baseDialCount.Load() != 1 || utlsDialCount.Load() != 0 {
		t.Fatalf("non-sensitive host should use base only: base=%d utls=%d", baseDialCount.Load(), utlsDialCount.Load())
	}

	// 2. In stdlib mode, sensitive host also bypasses uTLS and goes directly to base.
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileStdlib))
	resp2, err := client.Get("https://gsa.apple.com/plain")
	if err != nil {
		t.Fatalf("stdlib GET failed: %v", err)
	}
	_, _ = io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if baseDialCount.Load() != 2 || utlsDialCount.Load() != 0 {
		t.Fatalf("stdlib mode should use base only: base=%d utls=%d", baseDialCount.Load(), utlsDialCount.Load())
	}
}

func startForwardingConnectProxy(t *testing.T, forwardTo string) (string, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	var connectCount atomic.Int32
	go func() {
		for {
			clientConn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				connectCount.Add(1)
				upstream, err := net.DialTimeout("tcp", forwardTo, 5*time.Second)
				if err != nil {
					_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
					return
				}
				defer upstream.Close()
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))

				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					_, _ = io.Copy(upstream, br)
				}()
				go func() {
					defer wg.Done()
					_, _ = io.Copy(c, upstream)
				}()
				wg.Wait()
			}(clientConn)
		}
	}()
	return listener.Addr().String(), &connectCount
}

func TestConfigAppleHTTPTransport_RoutesThroughProxyAndPreservesSSRFPolicy(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))

	fixture := newTestAppleTLSServer(t, true, []string{"p42-buy.itunes.apple.com"})
	proxyAddr, connectCount := startForwardingConnectProxy(t, fixture.server.Listener.Addr().String())

	// 1. Loopback proxy without allow-list must still be blocked by SSRF policy,
	//    and must NOT increment AppleTLSFallbackCount.
	beforeBlocked := AppleTLSFallbackCount()
	blockedCfg := Config{
		Endpoint:  "http://" + proxyAddr,
		Policy:    &Policy{},
		TLSConfig: &tls.Config{RootCAs: fixture.rootCAs, MinVersion: tls.VersionTLS12},
	}
	blockedRT, err := blockedCfg.AppleHTTPTransport()
	if err != nil {
		t.Fatalf("AppleHTTPTransport failed: %v", err)
	}
	blockedClient := &http.Client{Transport: blockedRT, Timeout: 5 * time.Second}
	if _, err := blockedClient.Get("https://p42-buy.itunes.apple.com/br"); err == nil {
		t.Fatal("expected SSRF policy block for loopback proxy")
	}
	if AppleTLSFallbackCount() != beforeBlocked {
		t.Fatalf("SSRF block must not trigger uTLS fallback: count=%d want=%d", AppleTLSFallbackCount(), beforeBlocked)
	}

	// 2. Allow-listed proxy must tunnel uTLS traffic through CONNECT proxy.
	allowLoopback, err := ParsePolicy("", "127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Endpoint:  "http://" + proxyAddr,
		Policy:    &allowLoopback,
		TLSConfig: &tls.Config{RootCAs: fixture.rootCAs, MinVersion: tls.VersionTLS12},
	}
	rt, err := cfg.AppleHTTPTransport()
	if err != nil {
		t.Fatalf("AppleHTTPTransport failed: %v", err)
	}
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	resp, err := client.Get("https://p42-buy.itunes.apple.com/br")
	if err != nil {
		t.Fatalf("proxied GET /br failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read proxied body failed: %v", err)
	}
	if connectCount.Load() != 1 {
		t.Fatalf("proxy CONNECT count = %d, want 1", connectCount.Load())
	}
	if resp.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2 through proxy, got %s", resp.Proto)
	}
	want := `{"status":"ok","encoding":"brotli","proto":"HTTP/2.0"}`
	if string(body) != want {
		t.Fatalf("proxied brotli body = %q, want %q", string(body), want)
	}
}

func TestWrapAppleTransport_FallbackOnlyOnCompatibleHandshakeErrorsAndIdempotentRequests(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))

	fixture := newTestAppleTLSServer(t, true, []string{"gsa.apple.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	// Start a TCP server that immediately sends a fatal TLS handshake_failure alert.
	alertLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = alertLn.Close() })
	go func() {
		for {
			conn, err := alertLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				// Read client hello bytes briefly then send TLS fatal handshake_failure alert (21, 3.3, len 2, fatal=2, handshake_failure=40).
				buf := make([]byte, 2048)
				_ = c.SetReadDeadline(time.Now().Add(time.Second))
				_, _ = c.Read(buf)
				_, _ = c.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
			}(conn)
		}
	}()

	base := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
		},
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
	}
	failingUTLSDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, alertLn.Addr().String())
	}

	rt := WrapAppleTransport(base, failingUTLSDial)
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	// 1. Idempotent GET should safely fall back to base and increment AppleTLSFallbackCount.
	before := AppleTLSFallbackCount()
	resp, err := client.Get("https://gsa.apple.com/plain")
	if err != nil {
		t.Fatalf("expected GET fallback to succeed, got error: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.HasPrefix(string(body), "plain:") {
		t.Fatalf("unexpected fallback body: %q", string(body))
	}
	if got := AppleTLSFallbackCount(); got != before+1 {
		t.Fatalf("AppleTLSFallbackCount = %d, want %d", got, before+1)
	}

	// 2. Non-idempotent POST with non-replayable body (GetBody == nil) must NOT fall back.
	beforePost := AppleTLSFallbackCount()
	nonReplayable := io.NopCloser(strings.NewReader("payload"))
	reqPost, err := http.NewRequest(http.MethodPost, "https://gsa.apple.com/plain", nonReplayable)
	if err != nil {
		t.Fatal(err)
	}
	reqPost.GetBody = nil
	if _, err := client.Do(reqPost); err == nil {
		t.Fatal("expected non-replayable POST not to fall back")
	}
	if got := AppleTLSFallbackCount(); got != beforePost {
		t.Fatalf("non-replayable POST must not increment fallback count: got=%d want=%d", got, beforePost)
	}

	// 3. Certificate verification failure must NOT skip verification or trigger fallback.
	untrustedBase := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:    x509.NewCertPool(), // empty pool -> untrusted CA
			MinVersion: tls.VersionTLS12,
		},
	}
	directDialToGoodTLS := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}
	untrustedRT := WrapAppleTransport(untrustedBase, directDialToGoodTLS)
	untrustedClient := &http.Client{Transport: untrustedRT, Timeout: 5 * time.Second}

	beforeCertErr := AppleTLSFallbackCount()
	if _, err := untrustedClient.Get("https://gsa.apple.com/plain"); err == nil {
		t.Fatal("expected untrusted certificate verification failure")
	}
	if got := AppleTLSFallbackCount(); got != beforeCertErr {
		t.Fatalf("cert verify error must not trigger fallback: got=%d want=%d", got, beforeCertErr)
	}
}

func TestNewDirectAppleTransport_Smoke(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))
	rt := NewDirectAppleTransport(nil)
	if rt == nil {
		t.Fatal("NewDirectAppleTransport(nil) returned nil")
	}
	rt.(interface{ CloseIdleConnections() }).CloseIdleConnections()
}

func TestWrapAppleTransport_IsolatesTLSSessionCacheAndH2PoolsAcrossInstances(t *testing.T) {
	fixture := newTestAppleTLSServer(t, true, []string{"gsa.apple.com"})
	// Explicitly enable server-side TLS session tickets to prove clients never resume across instances.
	fixture.server.TLS.SessionTicketsDisabled = false
	targetAddr := fixture.server.Listener.Addr().String()

	sharedCache := tls.NewLRUClientSessionCache(32)
	var sharedBaseDials atomic.Int32
	sharedBase := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			sharedBaseDials.Add(1)
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
		},
		TLSClientConfig: &tls.Config{
			RootCAs:                fixture.rootCAs,
			MinVersion:             tls.VersionTLS12,
			ClientSessionCache:     sharedCache,
			SessionTicketsDisabled: false,
		},
		ForceAttemptHTTP2: true,
	}

	var dialA, dialB atomic.Int32
	rtA := WrapAppleTransport(sharedBase, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialA.Add(1)
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}).(*appleRoundTripper)
	rtB := WrapAppleTransport(sharedBase, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialB.Add(1)
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}).(*appleRoundTripper)
	defer rtA.CloseIdleConnections()
	defer rtB.CloseIdleConnections()

	// Caller's sharedBase must remain untouched while wrapped transports strip shared ClientSessionCache.
	if sharedBase.TLSClientConfig.ClientSessionCache != sharedCache {
		t.Fatal("WrapAppleTransport mutated caller's TLSClientConfig.ClientSessionCache")
	}
	for name, rt := range map[string]*appleRoundTripper{"A": rtA, "B": rtB} {
		if rt.base == sharedBase {
			t.Fatalf("transport %s reused caller base pointer instead of isolated clone", name)
		}
		if rt.base.TLSClientConfig.ClientSessionCache != nil || !rt.base.TLSClientConfig.SessionTicketsDisabled {
			t.Fatalf("transport %s base TLS config did not isolate/disable session tickets", name)
		}
		ucfg := rt.buildUTLSConfig("gsa.apple.com", false)
		if ucfg.ClientSessionCache != nil || !ucfg.SessionTicketsDisabled {
			t.Fatalf("transport %s uTLS config did not disable session tickets/cache", name)
		}
	}

	// 1. Safari uTLS H2 mode: A and B use separate connections and never resume each other's TLS session ticket.
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))
	clientA := &http.Client{Transport: rtA, Timeout: 10 * time.Second}
	clientB := &http.Client{Transport: rtB, Timeout: 10 * time.Second}

	respA, err := clientA.Get("https://gsa.apple.com/plain")
	if err != nil {
		t.Fatalf("clientA GET failed: %v", err)
	}
	_, _ = io.ReadAll(respA.Body)
	_ = respA.Body.Close()

	respB, err := clientB.Get("https://gsa.apple.com/plain")
	if err != nil {
		t.Fatalf("clientB GET failed: %v", err)
	}
	_, _ = io.ReadAll(respB.Body)
	_ = respB.Body.Close()

	if dialA.Load() != 1 || dialB.Load() != 1 {
		t.Fatalf("expected independent H2 connections per instance: dialA=%d dialB=%d", dialA.Load(), dialB.Load())
	}
	if respA.TLS == nil || respB.TLS == nil || respA.TLS.DidResume || respB.TLS.DidResume {
		t.Fatalf("TLS session ticket must not be resumed across instances: A=%+v B=%+v", respA.TLS, respB.TLS)
	}

	// 2. Stdlib fallback mode: cloned base transports must also stay isolated with no shared session ticket resumption.
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileStdlib))
	respStdA, err := clientA.Get("https://gsa.apple.com/plain")
	if err != nil {
		t.Fatalf("clientA stdlib GET failed: %v", err)
	}
	_, _ = io.ReadAll(respStdA.Body)
	_ = respStdA.Body.Close()

	respStdB, err := clientB.Get("https://gsa.apple.com/plain")
	if err != nil {
		t.Fatalf("clientB stdlib GET failed: %v", err)
	}
	_, _ = io.ReadAll(respStdB.Body)
	_ = respStdB.Body.Close()

	if sharedBaseDials.Load() != 2 {
		t.Fatalf("stdlib mode must not share connections across instances: dials=%d want 2", sharedBaseDials.Load())
	}
	if respStdA.TLS == nil || respStdB.TLS == nil || respStdA.TLS.DidResume || respStdB.TLS.DidResume {
		t.Fatalf("stdlib mode must not share TLS session tickets across instances: A=%+v B=%+v", respStdA.TLS, respStdB.TLS)
	}
}

type trackingReadCloser struct {
	io.Reader
	closes   atomic.Int32
	closeErr error
}

func (t *trackingReadCloser) Close() error {
	t.closes.Add(1)
	return t.closeErr
}

func TestBrotliGzipDeflateReadCloser_ProtectsUnderlyingBodyAndIdempotentClose(t *testing.T) {
	makeBrotli := func(plain string) []byte {
		var buf bytes.Buffer
		w := brotli.NewWriter(&buf)
		_, _ = w.Write([]byte(plain))
		_ = w.Close()
		return buf.Bytes()
	}

	t.Run("brotli_partial_read_and_idempotent_close", func(t *testing.T) {
		underlying := &trackingReadCloser{Reader: bytes.NewReader(makeBrotli("hello-brotli-stream-payload"))}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Encoding": []string{"br"}},
			Body:       underlying,
		}
		decompressAppleResponse(resp, http.MethodGet, true, false)

		partial := make([]byte, 5)
		n, err := io.ReadFull(resp.Body, partial)
		if err != nil || n != 5 || string(partial) != "hello" {
			t.Fatalf("partial read = (%q, %v), want (hello, nil)", string(partial), err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("first Close failed: %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatalf("second Close failed: %v", err)
		}
		if got := underlying.closes.Load(); got != 1 {
			t.Fatalf("underlying Close count = %d, want 1", got)
		}
		if _, err := resp.Body.Read(partial); !errors.Is(err, http.ErrBodyReadAfterClose) {
			t.Fatalf("Read after Close err = %v, want ErrBodyReadAfterClose", err)
		}
	})

	t.Run("brotli_unread_and_corrupt_close_safely", func(t *testing.T) {
		wantErr := errors.New("close boom")
		unread := &trackingReadCloser{Reader: bytes.NewReader(makeBrotli("never-read")), closeErr: wantErr}
		respUnread := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Encoding": []string{"BR"}},
			Body:       unread,
		}
		decompressAppleResponse(respUnread, http.MethodGet, true, false)
		if err := respUnread.Body.Close(); !errors.Is(err, wantErr) {
			t.Fatalf("unread Close err = %v, want %v", err, wantErr)
		}
		if err := respUnread.Body.Close(); !errors.Is(err, wantErr) {
			t.Fatalf("second unread Close err = %v, want cached %v", err, wantErr)
		}
		if got := unread.closes.Load(); got != 1 {
			t.Fatalf("unread underlying Close count = %d, want 1", got)
		}

		corrupt := &trackingReadCloser{Reader: bytes.NewReader([]byte{0xff, 0xfe, 0x00, 0x01, 0xaa})}
		respCorrupt := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Encoding": []string{"br"}},
			Body:       corrupt,
		}
		decompressAppleResponse(respCorrupt, http.MethodGet, true, false)
		_, _ = io.ReadAll(respCorrupt.Body)
		if err := respCorrupt.Body.Close(); err != nil {
			t.Fatalf("corrupt Close err = %v", err)
		}
		if got := corrupt.closes.Load(); got != 1 {
			t.Fatalf("corrupt underlying Close count = %d, want 1", got)
		}
	})

	t.Run("gzip_and_deflate_idempotent_close", func(t *testing.T) {
		var gzBuf bytes.Buffer
		gw := gzip.NewWriter(&gzBuf)
		_, _ = gw.Write([]byte("gzip-body"))
		_ = gw.Close()
		gzUnderlying := &trackingReadCloser{Reader: bytes.NewReader(gzBuf.Bytes())}
		gzResp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Encoding": []string{"gzip"}}, Body: gzUnderlying}
		decompressAppleResponse(gzResp, http.MethodGet, true, false)
		if err := gzResp.Body.Close(); err != nil {
			t.Fatalf("gzip Close err = %v", err)
		}
		_ = gzResp.Body.Close()
		if gzUnderlying.closes.Load() != 1 {
			t.Fatalf("gzip underlying closes = %d, want 1", gzUnderlying.closes.Load())
		}
		if _, err := gzResp.Body.Read(make([]byte, 4)); !errors.Is(err, http.ErrBodyReadAfterClose) {
			t.Fatalf("gzip Read after Close err = %v", err)
		}

		var flBuf bytes.Buffer
		fw, _ := flate.NewWriter(&flBuf, flate.DefaultCompression)
		_, _ = fw.Write([]byte("deflate-body"))
		_ = fw.Close()
		flUnderlying := &trackingReadCloser{Reader: bytes.NewReader(flBuf.Bytes())}
		flResp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Encoding": []string{"deflate"}}, Body: flUnderlying}
		decompressAppleResponse(flResp, http.MethodGet, true, false)
		out, err := io.ReadAll(flResp.Body)
		if err != nil || string(out) != "deflate-body" {
			t.Fatalf("deflate read = (%q, %v)", string(out), err)
		}
		_ = flResp.Body.Close()
		_ = flResp.Body.Close()
		if flUnderlying.closes.Load() != 1 {
			t.Fatalf("deflate underlying closes = %d, want 1", flUnderlying.closes.Load())
		}
		if _, err := flResp.Body.Read(make([]byte, 4)); !errors.Is(err, http.ErrBodyReadAfterClose) {
			t.Fatalf("deflate Read after Close err = %v", err)
		}
	})
}

func TestWrapAppleTransport_CloseIdleConnectionsReclaimsH2H1AndProtoCache(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))

	h2Fixture := newTestAppleTLSServer(t, true, []string{"gsa.apple.com"})
	h1Fixture := newTestAppleTLSServer(t, false, []string{"setup.icloud.com"})

	var h2Dials, h1Dials atomic.Int32
	base := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:    combineCertPools(t, h2Fixture.server.TLS.Certificates[0], h1Fixture.server.TLS.Certificates[0]),
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
	}

	rt := WrapAppleTransport(base, func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "gsa.apple.com:443":
			h2Dials.Add(1)
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, h2Fixture.server.Listener.Addr().String())
		case "setup.icloud.com:443":
			h1Dials.Add(1)
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, h1Fixture.server.Listener.Addr().String())
		default:
			return nil, errors.New("unexpected addr: " + addr)
		}
	}).(*appleRoundTripper)

	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	for _, u := range []string{"https://gsa.apple.com/plain", "https://setup.icloud.com/plain"} {
		resp, err := client.Get(u)
		if err != nil {
			t.Fatalf("GET %s failed: %v", u, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if h2Dials.Load() != 1 || h1Dials.Load() != 1 {
		t.Fatalf("initial dials: h2=%d h1=%d, want 1/1", h2Dials.Load(), h1Dials.Load())
	}

	rt.CloseIdleConnections()

	rt.mu.Lock()
	remainingH2 := len(rt.h2Conns)
	remainingProto := len(rt.protoCache)
	rt.mu.Unlock()
	if remainingH2 != 0 || remainingProto != 0 {
		t.Fatalf("CloseIdleConnections left stale entries: h2Conns=%d protoCache=%d", remainingH2, remainingProto)
	}

	for _, u := range []string{"https://gsa.apple.com/plain", "https://setup.icloud.com/plain"} {
		resp, err := client.Get(u)
		if err != nil {
			t.Fatalf("post-CloseIdle GET %s failed: %v", u, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if h2Dials.Load() != 2 || h1Dials.Load() != 2 {
		t.Fatalf("post-CloseIdle dials: h2=%d h1=%d, want 2/2", h2Dials.Load(), h1Dials.Load())
	}
}

func combineCertPools(t *testing.T, certs ...tls.Certificate) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	for _, c := range certs {
		for _, der := range c.Certificate {
			parsed, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.IsCA {
				pool.AddCert(parsed)
			}
		}
	}
	return pool
}

func TestIsCachedH2Retryable_RejectsGOAWAYAndClosedErrorText(t *testing.T) {
	if !isCachedH2Retryable(http2.ErrNoCachedConn) {
		t.Fatal("expected http2.ErrNoCachedConn to be retryable")
	}
	for _, err := range []error{
		errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=1"),
		errors.New("http2: client conn is closed"),
		errors.New("http2: client conn not usable"),
		errors.New("unexpected EOF"),
	} {
		if isCachedH2Retryable(err) {
			t.Fatalf("error text %q must not be treated as unsent/retryable", err)
		}
	}
}

func TestWrapAppleTransportHTTP1Only_ForcesHTTP1ALPNAndFallback(t *testing.T) {
	fixture := newTestAppleTLSServer(t, true, []string{"buy.itunes.apple.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	dialFn := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}
	base := &http.Transport{
		DialContext: dialFn,
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2:  true,
		DisableCompression: true,
	}
	rt := WrapAppleTransportHTTP1Only(base, dialFn)
	client := &http.Client{Transport: rt, Timeout: 10 * time.Second}

	// Safari uTLS mode must advertise strictly ["http/1.1"] and never negotiate H2.
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))
	resp, err := client.Get("https://buy.itunes.apple.com/echo-ae")
	if err != nil {
		t.Fatalf("GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.ProtoMajor != 1 || resp.ProtoMinor != 1 {
		t.Fatalf("expected HTTP/1.1, got %s", resp.Proto)
	}
	if string(body) != "" {
		t.Fatalf("DisableCompression=true must not inject Accept-Encoding, got %q", string(body))
	}
	fixture.mu.Lock()
	if len(fixture.clientHellos) != 1 {
		fixture.mu.Unlock()
		t.Fatalf("clientHellos = %d, want 1", len(fixture.clientHellos))
	}
	protos := fixture.clientHellos[0].SupportedProtos
	fixture.mu.Unlock()
	if len(protos) != 1 || protos[0] != "http/1.1" {
		t.Fatalf("ClientHello ALPN = %v, want [http/1.1]", protos)
	}

	// Stdlib fallback mode must also stay pinned to HTTP/1.1.
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileStdlib))
	respStd, err := client.Get("https://buy.itunes.apple.com/plain")
	if err != nil {
		t.Fatalf("stdlib GET failed: %v", err)
	}
	_, _ = io.ReadAll(respStd.Body)
	_ = respStd.Body.Close()
	if respStd.ProtoMajor != 1 || respStd.ProtoMinor != 1 {
		t.Fatalf("stdlib fallback negotiated %s, want HTTP/1.1", respStd.Proto)
	}
}

func TestWrapAppleTransport_NewSingleUseTransportIsolatesAndDisablesKeepAlive(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))
	fixture := newTestAppleTLSServer(t, true, []string{"p42-buy.itunes.apple.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	var dials atomic.Int32
	base := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		DisableCompression: true,
	}
	parent := WrapAppleTransport(base, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
	}).(*appleRoundTripper)
	defer parent.CloseIdleConnections()

	single := parent.NewSingleUseTransport().(*appleRoundTripper)
	defer single.CloseIdleConnections()
	if single == parent {
		t.Fatal("NewSingleUseTransport must return an isolated instance")
	}
	if !single.http1Only || !single.singleUse || !single.base.DisableKeepAlives || !single.h1Transport.DisableKeepAlives {
		t.Fatalf("single-use flags not enforced: http1Only=%v singleUse=%v baseDisableKA=%v h1DisableKA=%v",
			single.http1Only, single.singleUse, single.base.DisableKeepAlives, single.h1Transport.DisableKeepAlives)
	}
	client := &http.Client{Transport: single, Timeout: 10 * time.Second}
	for i := 0; i < 2; i++ {
		resp, err := client.Get("https://p42-buy.itunes.apple.com/plain")
		if err != nil {
			t.Fatalf("req %d failed: %v", i, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.ProtoMajor != 1 || resp.ProtoMinor != 1 {
			t.Fatalf("req %d expected HTTP/1.1, got %s", i, resp.Proto)
		}
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("expected 2 fresh dials with keep-alive disabled, got %d", got)
	}
}

func TestDialAppleUTLS_CustomALPNNoSessionCacheAndStrictCert(t *testing.T) {
	if !IsAppleIMAPHost("imap.mail.me.com") || !IsAppleIMAPHost("p12-imap.mail.me.com") || !IsAppleIMAPHost("imap.icloud.com") {
		t.Fatal("expected Apple IMAP hosts to match")
	}
	if IsAppleIMAPHost("imap.gmail.com") || IsAppleIMAPHost("imap.mail.me.com.evil.com") {
		t.Fatal("non-Apple IMAP host matched")
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "UTLS Dialer CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "courier.push.apple.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"courier.push.apple.com", "imap.mail.me.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	runHandshake := func(serverName string, nextProtos []string, roots *x509.CertPool) ([]string, string, error) {
		clientRaw, serverRaw := net.Pipe()
		defer clientRaw.Close()
		defer serverRaw.Close()
		var gotProtos []string
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			srvTLS := tls.Server(serverRaw, &tls.Config{
				Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
				NextProtos:   []string{"apns-security-v3", "http/1.1"},
				GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
					gotProtos = append([]string(nil), chi.SupportedProtos...)
					return nil, nil
				},
			})
			_ = srvTLS.SetDeadline(time.Now().Add(5 * time.Second))
			_ = srvTLS.Handshake()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, hsErr := DialAppleUTLS(ctx, clientRaw, serverName, nextProtos, &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
		<-srvDone
		if hsErr != nil {
			return gotProtos, "", hsErr
		}
		state := conn.(interface{ ConnectionState() tls.ConnectionState }).ConnectionState()
		_ = conn.Close()
		return gotProtos, state.NegotiatedProtocol, nil
	}

	// APS ALPN preserved
	protos, neg, err := runHandshake("courier.push.apple.com", []string{"apns-security-v3"}, pool)
	if err != nil || neg != "apns-security-v3" || len(protos) != 1 || protos[0] != "apns-security-v3" {
		t.Fatalf("APS uTLS failed: protos=%v neg=%q err=%v", protos, neg, err)
	}
	// IMAP omits ALPN
	protos, neg, err = runHandshake("imap.mail.me.com", nil, pool)
	if err != nil || neg != "" || len(protos) != 0 {
		t.Fatalf("IMAP uTLS failed: protos=%v neg=%q err=%v", protos, neg, err)
	}
	// Strict cert check must fail with empty root pool
	if _, _, err := runHandshake("courier.push.apple.com", []string{"apns-security-v3"}, x509.NewCertPool()); err == nil {
		t.Fatal("expected certificate verification failure with untrusted root pool")
	}

	// TLS 1.1-only server must be rejected (ApplyPreset must not drop MinVersion below TLS 1.2).
	{
		clientRaw, serverRaw := net.Pipe()
		defer clientRaw.Close()
		defer serverRaw.Close()
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			srvTLS := tls.Server(serverRaw, &tls.Config{
				Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
				MinVersion:   tls.VersionTLS10,
				MaxVersion:   tls.VersionTLS11,
			})
			_ = srvTLS.SetDeadline(time.Now().Add(3 * time.Second))
			_ = srvTLS.Handshake()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if conn, hsErr := DialAppleUTLS(ctx, clientRaw, "courier.push.apple.com", []string{"apns-security-v3"}, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}); hsErr == nil {
			_ = conn.Close()
			t.Fatal("DialAppleUTLS unexpectedly completed handshake with TLS 1.1 server")
		}
		<-srvDone
	}
}

func TestIsReadOnlyCachedH2RetryableAndMutatingNoFallback(t *testing.T) {
	getReq, _ := http.NewRequest(http.MethodGet, "https://gsa.apple.com/check", nil)
	postReq, _ := http.NewRequest(http.MethodPost, "https://gsa.apple.com/write", strings.NewReader("payload"))
	unusable := errors.New("http2: client conn not usable")

	if !isReadOnlyCachedH2Retryable(getReq, unusable) {
		t.Fatal("expected read-only GET to allow single redial on unusable cached H2 conn")
	}
	if isReadOnlyCachedH2Retryable(postReq, unusable) {
		t.Fatal("mutating POST must never retry cached H2 conn unusable")
	}
	if isIdempotentSafeForFallback(postReq, true) {
		t.Fatal("mutating POST must never silently downgrade Safari uTLS to Go stdlib TLS")
	}
}
