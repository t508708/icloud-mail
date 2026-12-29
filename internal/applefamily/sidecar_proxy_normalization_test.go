package applefamily

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

func TestAccountSidecar_NormalizesNonURLProxyFormats(t *testing.T) {
	var seen map[string]any
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		_ = json.NewDecoder(r.Body).Decode(&seen)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"headers": map[string]string{
				"X-Apple-I-MD":   "otp-ok",
				"X-Apple-I-MD-M": "mid-ok",
			},
		})
	}))
	defer sidecarSrv.Close()

	sidecar := applenative.NewDeviceSidecarClient(sidecarSrv.URL, "test-token", sidecarSrv.Client().Transport, 5*time.Second)
	svc, repo, cipher := newTestDeviceService(t, sidecar)

	// Typical residential proxy formats accepted by netproxy.Parse:
	// endpoint in host:port:user:pass form, upstream in bare host:port form.
	epCT, err := cipher.EncryptAccountProxyValue(11, "endpoint", "203.0.113.20:8080:resuser:pass#9%1")
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue endpoint: %v", err)
	}
	upCT, err := cipher.EncryptAccountProxyValue(11, "upstream", "198.51.100.7:3128")
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue upstream: %v", err)
	}
	acc := domain.Account{
		ID:           11,
		Email:        "norm11@icloud.com",
		AppleLoginID: "norm11@icloud.com",
		Proxy: &domain.AccountProxyConfig{
			AccountID:          11,
			Enabled:            true,
			EndpointCiphertext: epCT,
			UpstreamCiphertext: upCT,
		},
	}
	repo.accounts[11] = acc

	rawID := make([]byte, 16)
	_, _ = rand.Read(rawID)
	pushToken := make([]byte, 32)
	_, _ = rand.Read(pushToken)
	identity := domain.NativeDeviceSecrets{
		IdentifierB64:   base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:    "C02NORM0011",
		IdentityVersion: 3,
		ProfileVersion:  3,
	}

	sc, err := svc.accountSidecar(context.Background(), acc, identity)
	if err != nil {
		t.Fatalf("accountSidecar failed: %v", err)
	}
	if _, err := sc.GetHeaders(context.Background(), rawID, identity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(identity)); err != nil {
		t.Fatalf("GetHeaders failed: %v", err)
	}
	if seen["proxy_url"] != "http://resuser:pass%239%251@203.0.113.20:8080" {
		t.Fatalf("expected canonical proxy_url, got %+v", seen["proxy_url"])
	}
	if seen["upstream_proxy_url"] != "http://198.51.100.7:3128" {
		t.Fatalf("expected canonical upstream_proxy_url, got %+v", seen["upstream_proxy_url"])
	}
}

func TestOptionalAccountNAC_InvalidUpstreamWithoutRequireProxyFailsClosed(t *testing.T) {
	called := false
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer sidecarSrv.Close()

	sidecar := applenative.NewDeviceSidecarClient(sidecarSrv.URL, "test-token", sidecarSrv.Client().Transport, 5*time.Second)
	svc, repo, cipher := newTestDeviceService(t, sidecar)

	// Endpoint is empty (requireProxy == false), but explicit Upstream is malformed:
	// must fail closed instead of silently falling back to direct egress.
	upCT, err := cipher.EncryptAccountProxyValue(12, "upstream", "ftp://malformed-upstream:21")
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue upstream: %v", err)
	}
	acc := domain.Account{
		ID:           12,
		Email:        "norm12@icloud.com",
		AppleLoginID: "norm12@icloud.com",
		Proxy: &domain.AccountProxyConfig{
			AccountID:          12,
			Enabled:            true,
			UpstreamCiphertext: upCT,
		},
	}
	repo.accounts[12] = acc

	att, reason := svc.optionalAccountNACAttestationWithDiag(context.Background(), 12)
	if att != nil {
		t.Fatalf("expected nil attestation on malformed upstream proxy, got %+v", att)
	}
	if reason != "nac_sidecar_proxy_required" {
		t.Fatalf("expected reason nac_sidecar_proxy_required, got %q", reason)
	}
	if called {
		t.Fatalf("sidecar must not be invoked with direct egress when explicit upstream proxy is invalid")
	}
}
