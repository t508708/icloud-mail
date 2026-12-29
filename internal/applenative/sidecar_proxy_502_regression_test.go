package applenative

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"icloud-api/internal/netproxy"
)

func TestNetproxyNormalizeURL_CanonicalizesAllSupportedForms(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty", raw: "   ", want: ""},
		{name: "bare_host_port", raw: "203.0.113.10:8080", want: "http://203.0.113.10:8080"},
		{name: "four_part_special_pass", raw: "203.0.113.10:8080:alice:pass#1%2", want: "http://alice:pass%231%252@203.0.113.10:8080"},
		{name: "user_pass_at_host_port", raw: "alice:secret@proxy.example:3128", want: "http://alice:secret@proxy.example:3128"},
		{name: "host_port_at_user_pass", raw: "proxy.example:3128@alice:secret", want: "http://alice:secret@proxy.example:3128"},
		{name: "socks5_preserved", raw: "socks5://127.0.0.1:1080", want: "socks5://127.0.0.1:1080"},
		{name: "socks5h_preserved", raw: "socks5h://u:p@127.0.0.1:1080", want: "socks5h://u:p@127.0.0.1:1080"},
		{name: "https_preserved", raw: "https://u:p@proxy.example:8443", want: "https://u:p@proxy.example:8443"},
		{name: "invalid_missing_port", raw: "proxy.example", wantErr: true},
		{name: "invalid_scheme", raw: "ftp://proxy.example:21", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := netproxy.NormalizeURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NormalizeURL(%q) expected error, got %q", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeURL(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestDeviceSidecarClient_NormalizesProxyFormatsAndSanitizesErrors(t *testing.T) {
	var seen map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		_ = json.NewDecoder(r.Body).Decode(&seen)
		switch {
		case strings.HasSuffix(r.URL.Path, "/provision-aps"):
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":           "APS provisioning worker exited 1: proxy http://alice:topsecret@203.0.113.10:8080 failed",
				"profile_mutated": false,
			})
		case strings.HasSuffix(r.URL.Path, "/headers"):
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"headers": map[string]string{
					"X-Apple-I-MD":   "otp-ok",
					"X-Apple-I-MD-M": "mid-ok",
				},
			})
		case strings.HasSuffix(r.URL.Path, "/nac"):
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"available": false,
				"reason":    "nac_unavailable",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	base := NewDeviceSidecarClient(srv.URL, "token-secret", srv.Client().Transport, 5*time.Second)
	client := base.WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL:         "203.0.113.10:8080:alice:pass#1%2",
		UpstreamProxyURL: "198.51.100.5:3128",
		RequireProxy:     true,
		IdentityVersion:  3,
	})

	identifier := []byte("0123456789abcdef")
	pushToken := make([]byte, 32)
	for i := range pushToken {
		pushToken[i] = byte(i + 1)
	}

	// 1) GetHeaders sends canonical RFC proxy URLs.
	seen = nil
	if _, err := client.GetHeaders(context.Background(), identifier, "C02PROXY001", pushToken); err != nil {
		t.Fatalf("GetHeaders unexpected error: %v", err)
	}
	if seen["proxy_url"] != "http://alice:pass%231%252@203.0.113.10:8080" {
		t.Fatalf("proxy_url not normalized: %+v", seen["proxy_url"])
	}
	if seen["upstream_proxy_url"] != "http://198.51.100.5:3128" {
		t.Fatalf("upstream_proxy_url not normalized: %+v", seen["upstream_proxy_url"])
	}

	// 2) ProvisionAPS failure preserves ErrSidecarFailed & ErrSidecarProfileUnchanged while redacting credentials.
	seen = nil
	_, err := client.ProvisionAPS(context.Background(), identifier, "C02PROXY001")
	if err == nil {
		t.Fatalf("expected ProvisionAPS error")
	}
	if !errors.Is(err, ErrSidecarFailed) {
		t.Fatalf("expected errors.Is(err, ErrSidecarFailed), got: %v", err)
	}
	if !errors.Is(err, ErrSidecarProfileUnchanged) {
		t.Fatalf("expected errors.Is(err, ErrSidecarProfileUnchanged), got: %v", err)
	}
	if !strings.Contains(err.Error(), "status=502") {
		t.Fatalf("expected status=502 in diagnostic error, got: %v", err)
	}
	if strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "alice:topsecret") {
		t.Fatalf("credentials leaked in sidecar error: %v", err)
	}
	if !strings.Contains(err.Error(), "http://<redacted>@203.0.113.10:8080") {
		t.Fatalf("expected redacted proxy url in error, got: %v", err)
	}

	// 3) NAC request normalizes proxy_url and upstream_proxy_url as well.
	seen = nil
	if _, _, err := client.GenerateNACAttestationWithDiag(context.Background(), "account-1", nil); err != nil {
		t.Fatalf("GenerateNACAttestationWithDiag unexpected error: %v", err)
	}
	if seen["proxy_url"] != "http://alice:pass%231%252@203.0.113.10:8080" || seen["upstream_proxy_url"] != "http://198.51.100.5:3128" {
		t.Fatalf("NAC proxy fields not normalized: %+v", seen)
	}
}

func TestSanitizeSidecarErrorDetail_RedactsMultipleURLsAndSecrets(t *testing.T) {
	got := sanitizeSidecarErrorDetail("hop1 http://u1:p@ss,1;2@1.2.3.4:8080 -> hop2 socks5://u2:p2@5.6.7.8:1080 failed")
	if strings.Contains(got, "u1:p") || strings.Contains(got, "p@ss,1;2") || strings.Contains(got, "u2:p2") {
		t.Fatalf("credentials leaked: %q", got)
	}
	if !strings.Contains(got, "http://<redacted>@1.2.3.4:8080") || !strings.Contains(got, "socks5://<redacted>@5.6.7.8:1080") {
		t.Fatalf("unexpected redacted format: %q", got)
	}

	bare := sanitizeSidecarErrorDetail("dial failed via alice:secret99@proxy.example:8080 and 203.0.113.10:8080:bob:toppass")
	if strings.Contains(bare, "secret99") || strings.Contains(bare, "toppass") {
		t.Fatalf("schemeless credentials leaked: %q", bare)
	}

	for _, sensitive := range []string{
		"leaked MMEAuthToken xyz",
		"header Basic dXNlcjpwYXNz rejected",
		"Bearer eyJhbGciOiJIUzI1NiJ9",
		"x-sidecar-token mismatch",
		"bad token value",
	} {
		if redacted := sanitizeSidecarErrorDetail(sensitive); redacted != "redacted" {
			t.Fatalf("expected sensitive error %q to be redacted, got %q", sensitive, redacted)
		}
	}

	// Ensure >160 byte Chinese message is truncated cleanly on UTF-8 rune boundaries.
	longUTF8 := strings.Repeat("代理连接失败原因明细", 10)
	trunc := sanitizeSidecarErrorDetail(longUTF8)
	if len(trunc) > 160 || !utf8.ValidString(trunc) {
		t.Fatalf("invalid UTF-8 truncation: len=%d valid=%v", len(trunc), utf8.ValidString(trunc))
	}
}

func TestStoreHTTPTransportWithOptions_InvalidProxyFailsClosed(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	base := NewDeviceSidecarClient(srv.URL, "token-secret", srv.Client().Transport, 5*time.Second)
	rt := base.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{
		ProxyURL: "bad-proxy-without-port",
		Timeout:  3 * time.Second,
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://init.itunes.apple.com/bag.xml", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if _, err := rt.RoundTrip(req); !errors.Is(err, ErrSidecarFailed) {
		t.Fatalf("expected ErrSidecarFailed for invalid ProxyURL, got %v", err)
	}
	if called {
		t.Fatalf("sidecar should not be called when ProxyURL is invalid")
	}

	rtUp := base.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{
		UpstreamProxyURL: "ftp://198.51.100.1:21",
		Timeout:          3 * time.Second,
	})
	if _, err := rtUp.RoundTrip(req); !errors.Is(err, ErrSidecarFailed) {
		t.Fatalf("expected ErrSidecarFailed for invalid UpstreamProxyURL, got %v", err)
	}
	if called {
		t.Fatalf("sidecar should not be called when UpstreamProxyURL is invalid")
	}
}
