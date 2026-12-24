package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
)

func testFakeEncryptor(data []byte) ([17]byte, error) {
	var out [17]byte
	out[0] = 0xAA
	for i := 0; i < len(data) && i+1 < len(out); i++ {
		out[i+1] = data[i] ^ 0x5A
	}
	return out, nil
}

func TestSelectConfiguredIntelHardwarePrefersAccountHardware(t *testing.T) {
	poolJSON := `[{"serial_number":"C02POOL1JHCC","mlb":"C02901100J9L12345","product_name":"MacBookPro15,1","board_id":"Mac-937A206F2EE63C01","os_build":"22F8"}]`
	t.Setenv("SIDECAR_NAC_HARDWARE_JSON", poolJSON)
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "")

	acct := &nacHardwareJSON{
		SerialNumber:    "C02ACCT1JHCC",
		DeviceID:        "11111111-2222-3333-4444-555555555555",
		IdentityVersion: 3,
		ProductName:     "MacBookPro16,2",
		BoardID:         "Mac-5F9802EFE386AA28",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,2", "C02ACCT1JHCC"),
	}
	got := selectConfiguredIntelHardware("account-1", acct)
	if got == nil {
		t.Fatal("expected account hardware, got nil")
	}
	if got.SerialNumber != acct.SerialNumber || got.ProductName != acct.ProductName {
		t.Fatalf("expected account hardware %+v, got %+v", acct, got)
	}

	// Incomplete non-nil hardware must not fall back to the shared pool.
	incomplete := &nacHardwareJSON{
		SerialNumber: "C02ONLY1",
		ProductName:  "MacBookPro16,2",
	}
	if got := selectConfiguredIntelHardware("account-2", incomplete); got != nil {
		t.Fatalf("expected nil for incomplete non-nil hardware, got %+v", got)
	}

	// By default, nil hardware must REFUSE silent fallback to shared hardware_pool.json / env pool.
	if got := selectConfiguredIntelHardware("account-3", nil); got != nil {
		t.Fatalf("expected nil without NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1, got %+v", got)
	}

	// Only when compatibility switch NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1 is explicitly enabled.
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "1")
	if got := selectConfiguredIntelHardware("account-3", nil); got == nil || got.SerialNumber != "C02POOL1JHCC" {
		t.Fatalf("expected pool hardware with explicit fallback flag, got %+v", got)
	}
}

func TestBuildHardwareFailClosedNoBaselineFallback(t *testing.T) {
	t.Setenv("SIDECAR_NAC_HARDWARE_JSON", "")
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", "")
	t.Setenv("SIDECAR_NAC_OABS_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE_FILE", "")
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "")
	t.Setenv("SIDECAR_ALLOW_UNSAFE_BASELINE_FALLBACK", "")

	// Even if a shared hardware pool file exists, default must refuse fallback.
	poolFile := filepath.Join(t.TempDir(), "hardware_pool.json")
	_ = os.WriteFile(poolFile, []byte(`[{"serial_number":"C02POOL1JHCC","mlb":"C02901100J9L12345","product_name":"MacBookPro15,1","board_id":"Mac-937A206F2EE63C01","os_build":"22F8"}]`), 0o600)
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", poolFile)

	hw, err := buildHardwareWithEncryptor("account-99", nil, func() (func([]byte) ([17]byte, error), bool) {
		return testFakeEncryptor, true
	})
	if err == nil {
		t.Fatalf("expected nac_hardware_enc_unavailable error, got hw serial=%s", hw.Serial)
	}
	if err.Error() != "nac_hardware_enc_unavailable" {
		t.Fatalf("unexpected error: %v", err)
	}
	if hw.Serial == "C02POOL1JHCC" || hw.Serial != "" {
		t.Fatalf("refused shared hardware leaked: %s", hw.Serial)
	}

	// Even with explicit fallback opt-in, an empty pool MUST fail closed (no hardcoded real-Mac baseline).
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", "")
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "1")
	base, err := buildHardwareWithEncryptor("account-99", nil, func() (func([]byte) ([17]byte, error), bool) {
		return testFakeEncryptor, true
	})
	if err == nil {
		t.Fatalf("expected fail-closed error when pool is empty, got serial=%s", base.Serial)
	}
	if err.Error() != "nac_hardware_enc_unavailable" {
		t.Fatalf("expected nac_hardware_enc_unavailable, got %v", err)
	}

	// Explicit opt-in with valid shared pool and encryptor selects from pool.
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", poolFile)
	pooled, err := buildHardwareWithEncryptor("account-99", nil, func() (func([]byte) ([17]byte, error), bool) {
		return testFakeEncryptor, true
	})
	if err != nil {
		t.Fatalf("expected shared pool hardware with explicit fallback flag, got err=%v", err)
	}
	if pooled.Serial != "C02POOL1JHCC" {
		t.Fatalf("expected pool serial C02POOL1JHCC, got %s", pooled.Serial)
	}
}

func TestBuildHardwareXNUEncryptErrorsFailClosed(t *testing.T) {
	t.Setenv("SIDECAR_ALLOW_UNSAFE_BASELINE_FALLBACK", "")
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", "")
	t.Setenv("SIDECAR_NAC_OABS_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE_FILE", "")
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "")
	acct := &nacHardwareJSON{
		SerialNumber:    "C02ACCT1JHCC",
		DeviceID:        "11111111-2222-3333-4444-555555555555",
		IdentityVersion: 3,
		ProductName:     "MacBookPro16,2",
		BoardID:         "Mac-5F9802EFE386AA28",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,2", "C02ACCT1JHCC"),
	}

	if _, err := buildHardwareWithEncryptor("account-1", acct, func() (func([]byte) ([17]byte, error), bool) {
		return nil, false
	}); err == nil || err.Error() != "nac_hardware_enc_unavailable" {
		t.Fatalf("expected nac_hardware_enc_unavailable, got %v", err)
	}

	callCount := 0
	if _, err := buildHardwareWithEncryptor("account-1", acct, func() (func([]byte) ([17]byte, error), bool) {
		return func(b []byte) ([17]byte, error) {
			callCount++
			if callCount == 3 {
				return [17]byte{}, errors.New("boom")
			}
			return testFakeEncryptor(b)
		}, true
	}); err == nil || err.Error() != "nac_xnu_encrypt_failed" {
		t.Fatalf("expected nac_xnu_encrypt_failed, got %v", err)
	}
}

func TestBuildHardwareV2VsV3MACAndROM(t *testing.T) {
	serial := "C02ZQ123MD6R"
	devID := "12345678-1234-4321-8888-AABBCCDDEEFF"
	loadEnc := func() (func([]byte) ([17]byte, error), bool) { return testFakeEncryptor, true }

	hw2, err := buildHardwareWithEncryptor("account-v2", &nacHardwareJSON{
		SerialNumber:    serial,
		DeviceID:        devID,
		IdentityVersion: 2,
		ProductName:     "MacBookPro16,1",
		BoardID:         "Mac-E1008331FDC96864",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,1", serial),
	}, loadEnc)
	if err != nil {
		t.Fatalf("v2 build failed: %v", err)
	}
	if hw2.MAC[0]&3 != 2 {
		t.Fatalf("v2 MAC must remain LAA unicast, got %x", hw2.MAC)
	}
	if !bytes.Equal(hw2.ROM, hw2.MAC[:]) {
		t.Fatalf("v2 ROM must match MAC for zero drift, mac=%x rom=%x", hw2.MAC, hw2.ROM)
	}

	hw3, err := buildHardwareWithEncryptor("account-v3", &nacHardwareJSON{
		SerialNumber:    serial,
		DeviceID:        devID,
		IdentityVersion: 3,
		ProductName:     "MacBookPro16,1",
		BoardID:         "Mac-E1008331FDC96864",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,1", serial),
	}, loadEnc)
	if err != nil {
		t.Fatalf("v3 build failed: %v", err)
	}
	if hw3.MAC[0]&3 != 0 {
		t.Fatalf("v3 MAC must be global unicast Apple OUI, got %x", hw3.MAC)
	}
	foundOUI := false
	for _, oui := range appleMACOUIs {
		if bytes.Equal(hw3.MAC[0:3], oui[:]) {
			foundOUI = true
			break
		}
	}
	if !foundOUI {
		t.Fatalf("v3 MAC OUI %x not in appleMACOUIs", hw3.MAC[0:3])
	}
	if bytes.Equal(hw3.ROM, hw3.MAC[:]) {
		t.Fatalf("v3 ROM must be independent from MAC, both=%x", hw3.MAC)
	}
	// Check cross-language reference vector when explicit MAC is supplied.
	expMAC, _ := hex.DecodeString("38f9d3112233")
	var macArr [6]byte
	copy(macArr[:], expMAC)
	romVec := deriveDeterministicROM(devID, serial, macArr)
	if hex.EncodeToString(romVec[:]) != "a0873d59ca54" {
		t.Fatalf("deterministic ROM mismatch with Python bridge: got %x want a0873d59ca54", romVec)
	}
	if hw3.PlatformUUID != hw2.PlatformUUID || hw3.RootDiskUUID != hw2.RootDiskUUID {
		t.Fatalf("v3 must share v2 PlatformUUID/RootDiskUUID derivation: v2=(%s,%s) v3=(%s,%s)",
			hw2.PlatformUUID, hw2.RootDiskUUID, hw3.PlatformUUID, hw3.RootDiskUUID)
	}
}

func TestDeriveOpenCoreMLBAllIntelModels(t *testing.T) {
	models := []string{
		"MacBookPro15,1", "MacBookPro15,2", "MacBookPro15,4",
		"MacBookPro16,1", "MacBookPro16,2", "MacBookPro16,3",
		"MacBookAir8,1", "MacBookAir8,2", "MacBookAir9,1",
		"Macmini8,1", "iMac19,1", "iMac20,1",
	}
	for _, model := range models {
		mlb := deriveOpenCoreMLB(model, "C02G10ABC000")
		if len(mlb) != 17 {
			t.Fatalf("model %s MLB len=%d (%q), want 17", model, len(mlb), mlb)
		}
		if mlb[3] != '1' {
			t.Fatalf("model %s year code 'G' (2021) should yield MLB year digit '1', got %q", model, mlb)
		}
	}
}

func startMockSOCKS5Server(t *testing.T, targetAddr string, seenHost *atomic.Value) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock socks5: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				hdr := make([]byte, 2)
				if _, err := io.ReadFull(conn, hdr); err != nil || hdr[0] != 5 {
					return
				}
				methods := make([]byte, int(hdr[1]))
				if _, err := io.ReadFull(conn, methods); err != nil {
					return
				}
				_, _ = conn.Write([]byte{0x05, 0x00})

				req := make([]byte, 4)
				if _, err := io.ReadFull(conn, req); err != nil || req[0] != 5 || req[1] != 1 {
					return
				}
				var host string
				switch req[3] {
				case 1:
					ip := make([]byte, 4)
					if _, err := io.ReadFull(conn, ip); err != nil {
						return
					}
					host = net.IP(ip).String()
				case 3:
					lb := make([]byte, 1)
					if _, err := io.ReadFull(conn, lb); err != nil {
						return
					}
					dom := make([]byte, int(lb[0]))
					if _, err := io.ReadFull(conn, dom); err != nil {
						return
					}
					host = string(dom)
				default:
					return
				}
				pb := make([]byte, 2)
				if _, err := io.ReadFull(conn, pb); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(pb)
				if seenHost != nil {
					seenHost.Store(net.JoinHostPort(host, strconv.Itoa(int(port))))
				}

				up, err := net.DialTimeout("tcp", targetAddr, 3*time.Second)
				if err != nil {
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				go func() {
					_, _ = io.Copy(up, conn)
				}()
				_, _ = io.Copy(conn, up)
			}(c)
		}
	}()
	return ln.Addr().String()
}

func TestBuildHTTPClientSupportsSocks5hAndHTTPProxies(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("via-socks5h-ok"))
	}))
	defer backend.Close()
	backendAddr := strings.TrimPrefix(backend.URL, "http://")

	var seenTarget atomic.Value
	socksAddr := startMockSOCKS5Server(t, backendAddr, &seenTarget)

	client, err := buildHTTPClient("socks5h://" + socksAddr)
	if err != nil {
		t.Fatalf("buildHTTPClient(socks5h) failed: %v", err)
	}
	resp, err := client.Get("http://apple-mock.example:80/test")
	if err != nil {
		t.Fatalf("GET via socks5h failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "via-socks5h-ok" {
		t.Fatalf("unexpected body %q", string(body))
	}
	if got, _ := seenTarget.Load().(string); got != "apple-mock.example:80" {
		t.Fatalf("expected remote DNS target apple-mock.example:80, got %q", got)
	}

	if _, err := buildHTTPClient("http://127.0.0.1:8080"); err != nil {
		t.Fatalf("expected http proxy to succeed, got %v", err)
	}
	if _, err := buildHTTPClient("ftp://127.0.0.1:21"); err == nil {
		t.Fatal("expected unsupported scheme error for ftp proxy")
	}
}

func newTrustedAppleMockClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "NAC Test Root CA"},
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
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "static.ess.apple.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"static.ess.apple.com", "init.ess.apple.com", "identity.ess.apple.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
		MinVersion:   tls.VersionTLS12,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	targetAddr := srv.Listener.Addr().String()
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, CheckRedirect: checkNACRedirect}
}

func TestCertBagCacheIsolationAndTTL(t *testing.T) {
	var hits atomic.Int32
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		raw, err := plist.Marshal(map[string]any{"cert": []byte("cert-v" + strconv.Itoa(int(n)))}, plist.XMLFormat)
		if err != nil {
			t.Fatalf("marshal plist: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}))

	cacheDir := filepath.Join(t.TempDir(), "nac-cert-cache")
	now := time.Unix(1700000000, 0)
	cache := newCertBagCache(cacheDir, 10*time.Minute)
	cache.nowFn = func() time.Time { return now }

	certEndpoint := "https://static.ess.apple.com/cert"
	bagEndpoint := "https://init.ess.apple.com/bag"
	initEndpoint := "https://identity.ess.apple.com/validate"

	// First fetch populates cache for proxy-a.
	cert1, init1, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || string(cert1) != "cert-v1" || init1 != initEndpoint {
		t.Fatalf("first fetch unexpected: cert=%q init=%q err=%v", string(cert1), init1, err)
	}
	// Second fetch on same proxy within TTL hits cache (no extra HTTP call).
	cert2, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || string(cert2) != "cert-v1" || hits.Load() != 1 {
		t.Fatalf("expected cache hit with hits=1, got cert=%q hits=%d err=%v", string(cert2), hits.Load(), err)
	}
	// New cache instance reading same cacheDir also hits persisted file (cross-invocation).
	cache2 := newCertBagCache(cacheDir, 10*time.Minute)
	cache2.nowFn = func() time.Time { return now.Add(2 * time.Minute) }
	certDisk, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache2,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || string(certDisk) != "cert-v1" || hits.Load() != 1 {
		t.Fatalf("expected disk cache hit with hits=1, got cert=%q hits=%d err=%v", string(certDisk), hits.Load(), err)
	}
	// Different exit proxy must NOT reuse proxy-a's cached cert.
	certOther, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.2:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || string(certOther) != "cert-v2" || hits.Load() != 2 {
		t.Fatalf("expected proxy isolation miss with hits=2, got cert=%q hits=%d err=%v", string(certOther), hits.Load(), err)
	}
	// Advance clock past TTL -> refreshes from server.
	now = now.Add(11 * time.Minute)
	certExpired, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || string(certExpired) != "cert-v3" || hits.Load() != 3 {
		t.Fatalf("expected expired refresh with hits=3, got cert=%q hits=%d err=%v", string(certExpired), hits.Load(), err)
	}
}

func TestResolveNACUserAgentAndDynamicHeaders(t *testing.T) {
	if got := resolveNACUserAgent("", "", ""); strings.Contains(got, "Darwin/22.5.0") {
		t.Fatalf("default UA must not hardcode legacy Darwin/22.5.0, got %q", got)
	}
	ua15 := resolveNACUserAgent("", "15.2", "")
	if !strings.Contains(ua15, "Darwin/24.2.0") {
		t.Fatalf("expected macOS 15 Darwin/24.2.0 UA, got %q", ua15)
	}
	ua14 := resolveNACUserAgent("", "14.6.1", "")
	if !strings.Contains(ua14, "Darwin/23.6.0") {
		t.Fatalf("expected macOS 14 Darwin/23.6.0 UA, got %q", ua14)
	}
	explicit := "com.apple.iCloudHelper/282 CFNetwork/1568.500.101 Darwin/24.4.0"
	if got := resolveNACUserAgent(explicit, "14.6.1", "23G93"); got != explicit {
		t.Fatalf("expected explicit UA %q, got %q", explicit, got)
	}

	var seenUA string
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		raw, _ := plist.Marshal(map[string]any{"session-info": []byte("sess")}, plist.XMLFormat)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}))

	gotSess, err := fetchSessionInfo(context.Background(), client, "https://identity.ess.apple.com/init", []byte("req"), explicit)
	if err != nil || string(gotSess) != "sess" {
		t.Fatalf("fetchSessionInfo failed: %q err=%v", string(gotSess), err)
	}
	if seenUA != explicit {
		t.Fatalf("expected dynamic UA %q on wire, got %q", explicit, seenUA)
	}
}

type responseTestBody struct {
	io.Reader
	closed    bool
	bytesRead int
}

func (b *responseTestBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.bytesRead += n
	return n, err
}
func (b *responseTestBody) Close() error { b.closed = true; return nil }

type responseErrorReader struct{}

func (responseErrorReader) Read([]byte) (int, error) { return 0, errors.New("read error") }

func TestResponseBodyBoundsAndClosure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		reader  io.Reader
		wantErr bool
	}{
		{"exact-limit", 200, strings.NewReader("1234"), false},
		{"oversize", 200, strings.NewReader("12345"), true},
		{"read-error", 200, responseErrorReader{}, true},
		{"status", 503, strings.NewReader(strings.Repeat("x", 10000)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &responseTestBody{Reader: tc.reader}
			_, err := readResponseBody(&http.Response{Body: body, StatusCode: tc.status}, 4)
			if (err != nil) != tc.wantErr || !body.closed {
				t.Fatalf("err=%v closed=%v", err, body.closed)
			}
			if body.bytesRead > 4096 {
				t.Fatalf("error body read=%d", body.bytesRead)
			}
		})
	}
}

func TestNACInvalidProxyNeverFallsBack(t *testing.T) {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, "")
	}
	for _, raw := range []string{"http://", "http://127.0.0.1:0", "http://127.0.0.1:65536", "socks5h://127.0.0.1:no", "ftp://127.0.0.1:21"} {
		client, key, err := buildHTTPClientWithProxyKey(raw)
		if err == nil || client != nil || key != "" {
			t.Fatalf("invalid proxy %q accepted", raw)
		}
	}
	t.Setenv("HTTPS_PROXY", "not-a-proxy")
	if client, _, err := buildHTTPClientWithProxyKey(""); err == nil || client != nil {
		t.Fatal("invalid environment proxy accepted")
	}
	client, key, err := buildHTTPClientWithProxyKey("http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	if key != "http://127.0.0.1:8080" {
		t.Fatal("explicit proxy did not override environment")
	}
}

func TestCertCacheSeparatesUserAgentAndEndpoints(t *testing.T) {
	var hits atomic.Int32
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		raw, _ := plist.Marshal(map[string]any{"cert": []byte(strconv.Itoa(int(n)))}, plist.XMLFormat)
		_, _ = w.Write(raw)
	}))
	cache := newCertBagCache("", time.Minute)
	for _, tc := range []struct{ ua, path, fallback string }{
		{"ua-a", "/a", "https://identity.ess.apple.com/a"},
		{"ua-b", "/a", "https://identity.ess.apple.com/a"},
		{"ua-b", "/b", "https://identity.ess.apple.com/a"},
		{"ua-b", "/b", "https://identity.ess.apple.com/b"},
	} {
		_, init, err := fetchValidationCertWithCache(context.Background(), client, "route-a", tc.ua, cache, "https://static.ess.apple.com"+tc.path, "https://init.ess.apple.com/bag", tc.fallback)
		if err != nil || init != tc.fallback {
			t.Fatalf("init=%q err=%v", init, err)
		}
	}
	if hits.Load() != 4 {
		t.Fatalf("cache mixed request settings: hits=%d", hits.Load())
	}
}

func TestNACURLAndRedirectAllowlist(t *testing.T) {
	for _, okURL := range []string{
		"https://static.ess.apple.com/identity/validation/cert-1.0.plist",
		"https://init.ess.apple.com/WebObjects/VCInit.woa/wa/getBag?ix=3",
		"https://identity.ess.apple.com/WebObjects/TDIdentityService.woa/wa/initializeValidation",
		"https://identity-p01.ess.apple.com:443/validate",
		"https://static.ips.apple.com/cert",
	} {
		if _, err := validateAppleNACURL(okURL); err != nil {
			t.Errorf("expected valid Apple URL %q, got %v", okURL, err)
		}
	}

	for _, badURL := range []string{
		"http://static.ess.apple.com/cert",
		"https://evil.example/cert",
		"https://ess.apple.com.evil.com/cert",
		"https://127.0.0.1/cert",
		"https://user:pass@static.ess.apple.com/cert",
		"https://static.ess.apple.com:8443/cert",
		"https://static.ess.apple.com/cert#frag",
	} {
		if _, err := validateAppleNACURL(badURL); err == nil {
			t.Errorf("expected URL %q to be rejected", badURL)
		}
	}

	// Redirect to non-Apple or plain HTTP host must be blocked.
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-evil":
			http.Redirect(w, r, "https://evil.example/cert", http.StatusFound)
		case "/redirect-http":
			http.Redirect(w, r, "http://static.ess.apple.com/cert", http.StatusFound)
		case "/cert":
			w.WriteHeader(http.StatusNotFound)
		case "/bag":
			raw, _ := plist.Marshal(map[string]any{
				"id-validation-cert":       "https://static.ess.apple.com/cert-ok",
				"id-initialize-validation": "http://identity.ess.apple.com/init",
			}, plist.XMLFormat)
			_, _ = w.Write(raw)
		case "/bag-evil":
			raw, _ := plist.Marshal(map[string]any{
				"id-validation-cert": "https://evil.example/cert",
			}, plist.XMLFormat)
			_, _ = w.Write(raw)
		}
	}))

	if _, err := getPlistBytesField(context.Background(), client, "https://static.ess.apple.com/redirect-evil", "cert", "ua"); err == nil {
		t.Fatal("expected redirect to evil host to be blocked")
	}
	if _, err := getPlistBytesField(context.Background(), client, "https://static.ess.apple.com/redirect-http", "cert", "ua"); err == nil {
		t.Fatal("expected redirect to http to be blocked")
	}
	if _, _, err := fetchValidationCertWithCache(context.Background(), client, "p", "ua", nil, "https://static.ess.apple.com/cert", "https://init.ess.apple.com/bag", "https://identity.ess.apple.com/init"); err == nil {
		t.Fatal("expected HTTP id-initialize-validation in bag to be rejected")
	}
	if _, _, err := fetchValidationCertWithCache(context.Background(), client, "p", "ua", nil, "https://static.ess.apple.com/cert", "https://init.ess.apple.com/bag-evil", "https://identity.ess.apple.com/init"); err == nil {
		t.Fatal("expected non-Apple id-validation-cert in bag to be rejected")
	}
}

func TestCertCacheCapacityAndTemporaryFileCleanup(t *testing.T) {
	dir := t.TempDir()
	cache := newCertBagCache(dir, time.Minute)
	for i := range maxCertCacheEntries + 5 {
		cache.put(strconv.Itoa(i), []byte("cert"), "https://init.example/")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxCertCacheEntries || len(cache.mem) != maxCertCacheEntries {
		t.Fatalf("disk=%d memory=%d", len(entries), len(cache.mem))
	}
	blockedKey := "rename-failure"
	if err := os.Mkdir(filepath.Join(dir, proxyCacheDigest(blockedKey)+".json"), 0700); err != nil {
		t.Fatal(err)
	}
	cache.put(blockedKey, []byte("cert"), "https://init.example/")
	entries, _ = os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatal("failed rename left temporary file")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, proxyCacheDigest("oversize")+".json"), bytes.Repeat([]byte("x"), int(maxCacheRecordBytes)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := cache.get("oversize"); ok {
		t.Fatal("oversized disk record accepted")
	}
}

func TestCertCacheConcurrentAccess(t *testing.T) {
	cache := newCertBagCache(t.TempDir(), time.Minute)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			key := strconv.Itoa(i)
			for range 5 {
				cache.put(key, []byte("cert"), "https://init.example/")
				cert, _, ok := cache.get(key)
				if !ok || string(cert) != "cert" {
					t.Error("concurrent cache lookup failed")
				}
			}
		})
	}
	wg.Wait()
}

func TestLoadXNUEncryptorHandlesMissingSymbolAndCloses(t *testing.T) {
	compiler, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc is not installed")
	}
	for _, tc := range []struct {
		name, source string
		available    bool
	}{
		{"missing-symbol", "int sidecar_noop(void) { return 0; }", false},
		{"error-result", "int xnu_io_encrypt(void *in, unsigned long len, void *out) { (void)in; (void)len; (void)out; return -1; }", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			source, library := filepath.Join(dir, "library.c"), filepath.Join(dir, "library.so")
			if err := os.WriteFile(source, []byte(tc.source), 0600); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.Command(compiler, "-shared", "-fPIC", "-Wall", "-Wextra", "-Werror", "-o", library, source).CombinedOutput(); err != nil {
				t.Fatalf("compile fixture: %s: %v", output, err)
			}
			enc, closeLibrary, ok := loadXNUEncryptor(library)
			if ok != tc.available {
				t.Fatalf("available=%v", ok)
			}
			if !ok {
				return
			}
			defer closeLibrary()
			if _, err := enc([]byte("x")); err == nil {
				t.Fatal("library error was lost")
			}
			closeLibrary()
			closeLibrary()
		})
	}
}

func TestDialPublicNACContextBlocksPrivateAddresses(t *testing.T) {
	dialCalled := false
	guarded := dialPublicNACContext(func(_ context.Context, _, _ string) (net.Conn, error) {
		dialCalled = true
		return nil, errors.New("should not dial")
	})
	for _, target := range []string{"127.0.0.1:443", "10.0.0.1:443", "169.254.169.254:443", "100.64.0.1:443", "[::1]:443"} {
		if _, err := guarded(context.Background(), "tcp", target); err == nil {
			t.Fatalf("expected non-public address %s to be blocked", target)
		}
	}
	if dialCalled {
		t.Fatal("base dialer was invoked for blocked non-public address")
	}
}
