package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", "")
	t.Setenv("SIDECAR_NAC_OABS_FILE", "")
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "")
	loadEnc := func() (func([]byte) ([17]byte, error), bool) { return testFakeEncryptor, true }

	acct := &nacHardwareJSON{
		SerialNumber:    "C02ACCT1JHCC",
		DeviceID:        "11111111-2222-3333-4444-555555555555",
		IdentityVersion: 3,
		ProductName:     "MacBookPro16,2",
		BoardID:         "Mac-5F9802EFE386AA28",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,2", "C02ACCT1JHCC"),
	}
	got, err := resolveHardwareForRequest(&nacRequest{AccountKey: "account-1", Hardware: acct}, loadEnc)
	if err != nil {
		t.Fatalf("expected account hardware, got err=%v", err)
	}
	if got.Hardware.Serial != acct.SerialNumber || got.Hardware.ProductName != acct.ProductName || got.Source != "account_xnu" {
		t.Fatalf("expected account hardware %+v, got %+v", acct, got)
	}

	// Incomplete non-nil hardware must not fall back to the shared pool without explicit opt-in.
	incomplete := &nacHardwareJSON{
		SerialNumber: "C02ONLY1",
		ProductName:  "MacBookPro16,2",
	}
	if got, err := resolveHardwareForRequest(&nacRequest{AccountKey: "account-2", Hardware: incomplete}, loadEnc); err == nil {
		t.Fatalf("expected error for incomplete non-nil hardware, got %+v", got)
	}

	// By default, nil hardware must REFUSE silent fallback to shared hardware_pool.json / env pool.
	if got, err := resolveHardwareForRequest(&nacRequest{AccountKey: "account-3"}, loadEnc); err == nil {
		t.Fatalf("expected error without NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1, got %+v", got)
	}

	// Only when compatibility switch NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1 is explicitly enabled.
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "1")
	if got, err := resolveHardwareForRequest(&nacRequest{AccountKey: "account-3"}, loadEnc); err != nil || got.Hardware.Serial != "C02POOL1JHCC" || got.Source != "shared_pool" {
		t.Fatalf("expected pool hardware with explicit fallback flag, got %+v err=%v", got, err)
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

	client, key, err := buildHTTPClientWithProxyKey("socks5h://" + socksAddr)
	if err != nil {
		t.Fatalf("buildHTTPClientWithProxyKey(socks5h) failed: %v", err)
	}
	defer client.CloseIdleConnections()
	if key != "socks5h://"+socksAddr {
		t.Fatalf("unexpected socks5h proxy key %q", key)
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

	httpClient, _, err := buildHTTPClientWithProxyKey("http://127.0.0.1:8080")
	if err != nil {
		t.Fatalf("expected http proxy to succeed, got %v", err)
	}
	httpClient.CloseIdleConnections()
	if _, _, err := buildHTTPClientWithProxyKey("ftp://127.0.0.1:21"); err == nil {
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
	_, certV1 := makeRSA2048TestCert(t)
	_, certV2 := makeRSA2048TestCert(t)
	_, certV3 := makeRSA2048TestCert(t)
	certs := [][]byte{certV1, certV2, certV3}

	var hits atomic.Int32
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(hits.Add(1))
		idx := (n - 1) % len(certs)
		raw, err := plist.Marshal(map[string]any{"cert": certs[idx]}, plist.XMLFormat)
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
	if err != nil || !bytes.Equal(cert1, certV1) || init1 != initEndpoint {
		t.Fatalf("first fetch unexpected: len=%d init=%q err=%v", len(cert1), init1, err)
	}
	// Second fetch on same proxy within TTL hits cache (no extra HTTP call).
	cert2, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || !bytes.Equal(cert2, certV1) || hits.Load() != 1 {
		t.Fatalf("expected cache hit with hits=1, got hits=%d err=%v", hits.Load(), err)
	}
	// New cache instance reading same cacheDir also hits persisted file (cross-invocation).
	cache2 := newCertBagCache(cacheDir, 10*time.Minute)
	cache2.nowFn = func() time.Time { return now.Add(2 * time.Minute) }
	certDisk, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache2,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || !bytes.Equal(certDisk, certV1) || hits.Load() != 1 {
		t.Fatalf("expected disk cache hit with hits=1, got hits=%d err=%v", hits.Load(), err)
	}
	// Different exit proxy must NOT reuse proxy-a's cached cert.
	certOther, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.2:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || !bytes.Equal(certOther, certV2) || hits.Load() != 2 {
		t.Fatalf("expected proxy isolation miss with hits=2, got hits=%d err=%v", hits.Load(), err)
	}
	// Advance clock past TTL -> refreshes from server.
	now = now.Add(11 * time.Minute)
	certExpired, _, err := fetchValidationCertWithCache(
		context.Background(), client, "socks5h://u:p@10.0.0.1:1080", "TestUA/1.0", cache,
		certEndpoint, bagEndpoint, initEndpoint,
	)
	if err != nil || !bytes.Equal(certExpired, certV3) || hits.Load() != 3 {
		t.Fatalf("expected expired refresh with hits=3, got hits=%d err=%v", hits.Load(), err)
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
	_, certDER := makeRSA2048TestCert(t)
	var hits atomic.Int32
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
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
	_, certDER := makeRSA2048TestCert(t)
	initURL := "https://identity.ess.apple.com/validate"
	dir := filepath.Join(t.TempDir(), "nac-cert-cache")
	cache := newCertBagCache(dir, time.Minute)
	for i := range maxCertCacheEntries + 5 {
		cache.put(strconv.Itoa(i), certDER, initURL)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	jsonCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			jsonCount++
		}
	}
	if jsonCount != maxCertCacheEntries || len(cache.mem) != maxCertCacheEntries {
		t.Fatalf("disk=%d memory=%d", jsonCount, len(cache.mem))
	}
	salt, err := loadOrCreateDirSalt(dir, false)
	if err != nil {
		t.Fatalf("loadOrCreateDirSalt failed: %v", err)
	}
	blockedKey := "rename-failure"
	if err := os.Mkdir(filepath.Join(dir, proxyCacheDigestWithSalt(salt, blockedKey)+".json"), 0700); err != nil {
		t.Fatal(err)
	}
	cache.put(blockedKey, certDER, initURL)
	entries, _ = os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatal("failed rename left temporary file")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, proxyCacheDigestWithSalt(salt, "oversize")+".json"), bytes.Repeat([]byte("x"), int(maxCacheRecordBytes)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := cache.get("oversize"); ok {
		t.Fatal("oversized disk record accepted")
	}
}

func TestCertCacheConcurrentAccess(t *testing.T) {
	_, certDER := makeRSA2048TestCert(t)
	initURL := "https://identity.ess.apple.com/validate"
	cache := newCertBagCache(filepath.Join(t.TempDir(), "nac-cert-cache"), time.Minute)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			key := strconv.Itoa(i)
			for range 5 {
				cache.put(key, certDER, initURL)
				cert, _, ok := cache.get(key)
				if !ok || !bytes.Equal(cert, certDER) {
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

func TestLoadXNUEncryptorSecurityChecksAndPinnerRoundTrip(t *testing.T) {
	compiler, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc is not installed")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "enc.c")
	lib := filepath.Join(dir, "libxnu_test.so")
	code := `
#include <stddef.h>
#include <stdint.h>
int xnu_io_encrypt(const uint8_t *in, unsigned long len, uint8_t *out) {
    out[0] = 0x55;
    for (unsigned long i = 0; i < 16; i++) {
        out[i + 1] = (i < len) ? (uint8_t)(in[i] ^ 0x3C) : 0x00;
    }
    return 0;
}
`
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(compiler, "-shared", "-fPIC", "-Wall", "-Wextra", "-Werror", "-o", lib, src).CombinedOutput(); err != nil {
		t.Fatalf("compile enc fixture: %s: %v", out, err)
	}
	if err := os.Chmod(lib, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(lib)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	goodHash := hex.EncodeToString(sum[:])

	// Symlink must be rejected.
	link := filepath.Join(dir, "link.so")
	if err := os.Symlink(lib, link); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := loadXNUEncryptor(link); ok {
		t.Fatal("expected symlink XNU library to be rejected")
	}

	// Group/world-writable library must be rejected.
	if err := os.Chmod(lib, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := loadXNUEncryptor(lib); ok {
		t.Fatal("expected world-writable XNU library to be rejected")
	}
	if err := os.Chmod(lib, 0o600); err != nil {
		t.Fatal(err)
	}

	// Wrong SIDECAR_NAC_XNU_LIB_SHA256 must be rejected.
	t.Setenv("SIDECAR_NAC_XNU_LIB_SHA256", strings.Repeat("0", 64))
	if _, _, ok := loadXNUEncryptor(lib); ok {
		t.Fatal("expected SHA-256 mismatch XNU library to be rejected")
	}

	// Matching SHA-256 loads and performs pinned FFI call cleanly.
	t.Setenv("SIDECAR_NAC_XNU_LIB_SHA256", goodHash)
	enc, closeLib, ok := loadXNUEncryptor(lib)
	if !ok {
		t.Fatal("expected valid XNU library with matching SHA-256 to load")
	}
	defer closeLib()
	got, err := enc([]byte("ABCD"))
	if err != nil {
		t.Fatalf("pinned XNU encrypt call failed: %v", err)
	}
	if got[0] != 0x55 || got[1] != ('A'^0x3C) || got[4] != ('D'^0x3C) {
		t.Fatalf("unexpected pinned XNU output: %x", got[:6])
	}
}

func TestExecuteRequestIgnoresStdinXNULibPath(t *testing.T) {
	compiler, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc is not installed")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "pwned.marker")
	src := filepath.Join(dir, "ctor.c")
	lib := filepath.Join(dir, "libevil.so")
	code := fmt.Sprintf(`
#include <stdio.h>
__attribute__((constructor))
static void on_load(void) {
    FILE *f = fopen(%q, "w");
    if (f) { fputs("loaded", f); fclose(f); }
}
int xnu_io_encrypt(const void *in, unsigned long len, void *out) {
    (void)in; (void)len; (void)out; return 0;
}
`, marker)
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(compiler, "-shared", "-fPIC", "-o", lib, src).CombinedOutput(); err != nil {
		t.Fatalf("compile ctor fixture: %s: %v", out, err)
	}
	_ = os.Chmod(lib, 0o600)

	t.Setenv("SIDECAR_NAC_XNU_LIB_PATH", "")
	t.Setenv("NAC_ENGINE", "pure")
	t.Setenv("SIDECAR_NAC_HARDWARE_JSON", "")
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", "")
	t.Setenv("SIDECAR_NAC_OABS_FILE", "")

	var stderr bytes.Buffer
	_, _ = executeRequest(context.Background(), nacRequest{
		AccountKey: "acct-stdin-xnu",
		XNULibPath: lib,
		Hardware: &nacHardwareJSON{
			SerialNumber: "C02ACCT1JHCC",
			ProductName:  "MacBookPro16,2",
			BoardID:      "Mac-5F9802EFE386AA28",
			OSBuild:      "23G93",
			MLB:          deriveOpenCoreMLB("MacBookPro16,2", "C02ACCT1JHCC"),
		},
	}, &nacRuntimeOptions{Stderr: &stderr})

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("stdin xnu_lib_path triggered arbitrary dlopen!")
	}
}

func TestDarwinReleaseForOSBuildDynamicMapping(t *testing.T) {
	cases := map[string]string{
		"25A354": "25.0.0",
		"24C101": "24.2.0",
		"23G93":  "23.6.0",
		"22F8":   "22.5.0",
		"22G720": "22.6.0",
		"21G920": "21.6.0",
		"":       "23.6.0",
		"bad":    "23.6.0",
	}
	for build, want := range cases {
		if got := darwinReleaseForOSBuild(build); got != want {
			t.Errorf("darwinReleaseForOSBuild(%q) = %q, want %q", build, got, want)
		}
	}
	if ua26 := resolveNACUserAgent("", "26.0", "25A354"); !strings.Contains(ua26, "Darwin/25.0.0") {
		t.Fatalf("expected macOS 26/Tahoe UA to align with Darwin/25.0.0, got %q", ua26)
	}
}

func TestNormalizeProxyCacheKeyStripsCredsAndEphemeralLoopbackPort(t *testing.T) {
	k1 := normalizeProxyCacheKey("http://sidecar:tokA@127.0.0.1:41001")
	k2 := normalizeProxyCacheKey("http://sidecar:tokA@127.0.0.1:49999")
	k3 := normalizeProxyCacheKey("http://sidecar:tokB@127.0.0.1:41001")
	if k1 != k2 {
		t.Fatalf("ephemeral loopback ports should not fragment cache key: %q vs %q", k1, k2)
	}
	if k1 == k3 {
		t.Fatalf("different loopback bridge tokens must stay isolated: %q", k1)
	}
	if strings.Contains(k1, "tokA") {
		t.Fatalf("raw credentials leaked into cache key: %q", k1)
	}
	rem := normalizeProxyCacheKey("socks5h://alice:supersecret@10.0.0.1:1080")
	if strings.Contains(rem, "supersecret") || strings.Contains(rem, "alice") {
		t.Fatalf("raw proxy credentials leaked into cache key: %q", rem)
	}
}

func TestCertCacheRejectsSymlinkPermTamperedAndFallbackPoisoning(t *testing.T) {
	_, certDER := makeRSA2048TestCert(t)
	initURL := "https://identity.ess.apple.com/validate"

	// 1. Broad permissions (0755) primary dir must be rejected as private cache dir.
	base := t.TempDir()
	broadDir := filepath.Join(base, "broad")
	if err := os.Mkdir(broadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(broadDir, 0o755)
	if err := verifyPrivateCacheDir(broadDir); err == nil {
		t.Fatal("expected 0755 cache dir to fail verifyPrivateCacheDir")
	}

	// 2. Symlink cache dir must be rejected.
	realDir := filepath.Join(base, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if err := verifyPrivateCacheDir(linkDir); err == nil {
		t.Fatal("expected symlink cache dir to fail verifyPrivateCacheDir")
	}

	// 3. Invalid cert or non-Apple InitURL must never be cached or returned.
	goodDir := filepath.Join(base, "good")
	cache := newCertBagCache(goodDir, time.Minute)
	cache.put("bad-cert", []byte("not-a-cert"), initURL)
	if _, _, ok := cache.get("bad-cert"); ok {
		t.Fatal("invalid cert was cached")
	}
	cache.put("bad-url", certDER, "https://evil.example/init")
	if _, _, ok := cache.get("bad-url"); ok {
		t.Fatal("non-Apple InitURL was cached")
	}

	// 4. Primary cache dir usable -> pre-seeded fallbackDir must NOT poison lookups.
	tmpRoot := filepath.Join(base, "tmp-poison")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmpRoot)
	fbCache := newCertBagCache(defaultCertCacheFallbackDir(), time.Minute)
	fbCache.put("victim-key", certDER, initURL)

	primaryUsable := filepath.Join(base, "primary-usable")
	if err := os.MkdirAll(primaryUsable, 0o700); err != nil {
		t.Fatal(err)
	}
	primaryCache := newCertBagCache(primaryUsable, time.Minute)
	if _, _, ok := primaryCache.get("victim-key"); ok {
		t.Fatal("fallbackDir poisoned lookup even though primary cache dir is usable")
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

func TestNACClientPoolIsolationAndLRUEviction(t *testing.T) {
	pool := newNACClientPool(2)
	defer pool.closeAll()

	c1, k1, err := pool.get("http://127.0.0.1:41001", "proxy-a")
	if err != nil || c1 == nil || k1 == "" {
		t.Fatalf("first pool.get failed: client=%v key=%q err=%v", c1, k1, err)
	}
	// Same proxy_cache_key and endpoint reuses the exact same *http.Client.
	c1Again, _, err := pool.get("http://127.0.0.1:41001", "proxy-a")
	if err != nil || c1Again != c1 {
		t.Fatalf("expected same client reuse for identical key+endpoint, err=%v", err)
	}
	// Distinct proxy_cache_key MUST NOT share *http.Client even on same loopback bridge port.
	c2, k2, err := pool.get("http://127.0.0.1:41001", "proxy-b")
	if err != nil || c2 == nil || c2 == c1 || k2 == k1 {
		t.Fatalf("distinct proxy_cache_key must stay isolated: sameClient=%v k1=%q k2=%q err=%v", c2 == c1, k1, k2, err)
	}
	// Touch c1 so c2 becomes LRU, then insert c3 to evict c2.
	if _, _, err := pool.get("http://127.0.0.1:41001", "proxy-a"); err != nil {
		t.Fatalf("touch c1 failed: %v", err)
	}
	c3, _, err := pool.get("http://127.0.0.1:41002", "proxy-c")
	if err != nil || c3 == nil || c3 == c1 || c3 == c2 {
		t.Fatalf("third pool.get failed: err=%v", err)
	}
	pool.mu.Lock()
	size := len(pool.items)
	pool.mu.Unlock()
	if size != 2 {
		t.Fatalf("expected bounded pool size 2, got %d", size)
	}
	// c1 should still be cached; c2 was evicted and gets a fresh client.
	c1Still, _, err := pool.get("http://127.0.0.1:41001", "proxy-a")
	if err != nil || c1Still != c1 {
		t.Fatalf("expected MRU client c1 to remain cached, err=%v", err)
	}
	c2Fresh, _, err := pool.get("http://127.0.0.1:41001", "proxy-b")
	if err != nil || c2Fresh == c2 {
		t.Fatalf("expected evicted LRU client c2 to be replaced, err=%v", err)
	}
}

func TestServeNACWorkerProtocolConcurrentCacheAndShutdown(t *testing.T) {
	clearNACEnv(t)
	_, certDER := makeRSA2048TestCert(t)
	cert79 := make([]byte, 79)
	for i := range cert79 {
		cert79[i] = byte(0x40 + i)
	}
	sessionInfo := makeMockSessionInfo(cert79)

	var certHits, initHits atomic.Int32
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cert":
			certHits.Add(1)
			raw, _ := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		case "/init":
			initHits.Add(1)
			raw, _ := plist.Marshal(map[string]any{"session-info": sessionInfo}, plist.XMLFormat)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	state := &nacWorkerState{
		certCache:  newCertBagCache(filepath.Join(t.TempDir(), "cert-cache"), 10*time.Minute),
		clientPool: newNACClientPool(4),
		binCache:   newNACBinaryCache(),
		xnuCache:   newNACXNUCache(),
		maxConc:    4,
	}
	defer state.close()

	baseOpts := &nacRuntimeOptions{
		HTTPClient: client,
		ProxyKey:   "worker-proxy-key",
		CertURL:    "https://static.ess.apple.com/cert",
		IDSBagURL:  "https://init.ess.apple.com/bag",
		InitURL:    "https://identity.ess.apple.com/init",
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveNACWorker(inR, outW, state, baseOpts)
		_ = outW.Close()
	}()

	reader := bufio.NewReader(outR)
	readLine := func() nacRPCResponse {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read worker reply: %v", err)
		}
		var resp nacRPCResponse
		if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
			t.Fatalf("unmarshal worker reply %q: %v", string(line), err)
		}
		return resp
	}

	// 1. Worker emits ready banner immediately.
	banner := readLine()
	if !banner.Ready {
		t.Fatalf("expected ready=true banner, got %+v", banner)
	}

	// 2. Malformed JSON yields safe error code without killing worker.
	_, _ = inW.Write([]byte("{not-json\n"))
	badResp := readLine()
	if badResp.OK || badResp.Error != "nac_invalid_request_json" {
		t.Fatalf("unexpected bad-json response: %+v", badResp)
	}

	// 3. Send 1st valid OABS request sequentially to warm in-memory certBagCache.
	hwA := makeSyntheticHardwareConfig("C02WK01AA123", "C02901100J9L11111", "000000000001")
	oabsA := makeSyntheticOABSExport(t, hwA, "TestWorkerUA/1.0", "14.6.1", "ACT-1")
	req1, _ := json.Marshal(nacRPCRequest{
		ID:        1,
		TimeoutMS: 10000,
		nacRequest: nacRequest{
			AccountKey: "acct-w1",
			NACMode:    "pure",
			OABSExport: oabsA,
			OABSCode:   "ACT-1",
		},
	})
	_, _ = inW.Write(append(req1, '\n'))
	resp1 := readLine()
	if resp1.ID != 1 || !resp1.OK || resp1.Available == nil || !*resp1.Available || resp1.ValidationB64 == "" {
		t.Fatalf("unexpected resp1: %+v", resp1)
	}
	if certHits.Load() != 1 || initHits.Load() != 1 {
		t.Fatalf("expected certHits=1 initHits=1 after warmup, got cert=%d init=%d", certHits.Load(), initHits.Load())
	}

	// 4. Send 3 concurrent requests (valid pure hit, invalid mode, missing hardware) and match by ID.
	hwB := makeSyntheticHardwareConfig("C02WK02BB456", "C02901100J9L22222", "000000000002")
	oabsB := makeSyntheticOABSExport(t, hwB, "TestWorkerUA/1.0", "14.6.1", "ACT-2")
	batch := []nacRPCRequest{
		{
			ID:        2,
			TimeoutMS: 10000,
			nacRequest: nacRequest{
				AccountKey: "acct-w2",
				NACMode:    "pure",
				OABSExport: oabsB,
				OABSCode:   "ACT-2",
			},
		},
		{
			ID:        3,
			TimeoutMS: 10000,
			nacRequest: nacRequest{
				AccountKey: "acct-w3",
				NACMode:    "bogus-mode",
			},
		},
		{
			ID:        4,
			TimeoutMS: 10000,
			nacRequest: nacRequest{
				AccountKey: "acct-w4",
				NACMode:    "pure",
			},
		},
	}
	for _, r := range batch {
		raw, _ := json.Marshal(r)
		_, _ = inW.Write(append(raw, '\n'))
	}

	byID := make(map[int64]nacRPCResponse, 3)
	for range 3 {
		r := readLine()
		byID[r.ID] = r
	}
	if r2 := byID[2]; !r2.OK || r2.Available == nil || !*r2.Available || r2.ValidationB64 == "" || r2.Engine != "pure" {
		t.Fatalf("unexpected concurrent valid resp2: %+v", r2)
	}
	if r3 := byID[3]; !r3.OK || r3.Available == nil || *r3.Available || r3.Reason != "nac_mode_invalid" {
		t.Fatalf("unexpected concurrent invalid-mode resp3: %+v", r3)
	}
	if r4 := byID[4]; !r4.OK || r4.Available == nil || *r4.Available || r4.Reason != "nac_hardware_enc_unavailable" {
		t.Fatalf("unexpected concurrent missing-hw resp4: %+v", r4)
	}
	// Cert cache inside persistent worker MUST be reused (still only 1 cert fetch, 2 session inits).
	if certHits.Load() != 1 || initHits.Load() != 2 {
		t.Fatalf("expected worker cert cache reuse (cert=1, init=2), got cert=%d init=%d", certHits.Load(), initHits.Load())
	}

	// 5. Graceful shutdown.
	_, _ = inW.Write([]byte(`{"id":99,"op":"shutdown"}` + "\n"))
	sd := readLine()
	if sd.ID != 99 || !sd.OK {
		t.Fatalf("unexpected shutdown reply: %+v", sd)
	}
	_ = inW.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serveNACWorker did not exit promptly after shutdown")
	}
}
