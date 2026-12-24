package applenative

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchSidecarNACAttestationDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		reason string
		want   string
	}{
		{"nac_hardware_enc_unavailable", "nac_hardware_enc_unavailable"},
		{"nac_asset_not_mounted", "nac_asset_not_mounted"},
		{"nac_oabs_code_required", "nac_oabs_code_required"},
		{NACReasonOABSAccountMismatch, NACReasonOABSAccountMismatch},
		{NACReasonOABSSharedDisabled, NACReasonOABSSharedDisabled},
		{"nac_unlisted_reason", "nac_unavailable"},
		{"", "nac_unavailable"},
		{"bad\nsecret", "nac_unavailable"},
		{"UPPER", "nac_unavailable"},
		{"has space", "nac_unavailable"},
		{strings.Repeat("a", 65), "nac_unavailable"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/accounts/account-1/nac" || r.Header.Get("X-Sidecar-Token") != "token" {
					t.Errorf("unexpected sidecar request: %s %s", r.Method, r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"available": false, "reason": tc.reason})
			}))
			defer srv.Close()
			att, got, err := FetchSidecarNACAttestationWithDiag(context.Background(), srv.Client(), srv.URL, "token", "account-1", "", nil)
			if att != nil || err != nil || got != tc.want {
				t.Fatalf("got att=%v reason=%q err=%v; want %q", att, got, err, tc.want)
			}
		})
	}
	att, reason, err := FetchSidecarNACAttestationWithDiag(context.Background(), nil, " ", "", "account-1", "", nil)
	if att != nil || reason != "nac_sidecar_unconfigured" || err != nil {
		t.Fatalf("unconfigured: %v %q %v", att, reason, err)
	}
}

func TestFetchSidecarNACAttestationMetadataAndCompatibility(t *testing.T) {
	for _, engine := range []string{"pure", "native"} {
		for _, source := range []string{"account_xnu", "oabs_export", "shared_pool"} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"available": true, "validation_b64": "AQID", "engine": engine, "hardware_source": source, "platform_uuid": "device"})
			}))
			att, reason, err := FetchSidecarNACAttestationWithDiag(context.Background(), srv.Client(), srv.URL, "", "account-1", "", nil)
			if err != nil || reason != "" || att == nil || att.Engine != engine || att.HardwareSource != source || string(att.Validation) != "\x01\x02\x03" {
				t.Fatalf("metadata: %+v %q %v", att, reason, err)
			}
			legacy, err := FetchSidecarNACAttestation(context.Background(), srv.Client(), srv.URL, "", "account-1", "", nil)
			if err != nil || legacy == nil || legacy.Engine != engine {
				t.Fatalf("legacy call: %+v %v", legacy, err)
			}
			srv.Close()
		}
	}
}

func TestFetchSidecarNACAttestationFailures(t *testing.T) {
	for _, status := range []int{404, 501, 403, 500, 502} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			defer srv.Close()
			att, reason, err := FetchSidecarNACAttestationWithDiag(context.Background(), srv.Client(), srv.URL, "", "account-1", "", nil)
			if att != nil || !strings.HasPrefix(reason, "nac_sidecar_http_") || (err == nil) != (status == 404 || status == 501) {
				t.Fatalf("HTTP %d: %v %q %v", status, att, reason, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, reason, err := FetchSidecarNACAttestationWithDiag(ctx, nil, "http://sidecar.invalid", "", "account-1", "", nil)
	if !errors.Is(err, context.Canceled) || reason != "nac_sidecar_request_failed" {
		t.Fatalf("canceled request: %q %v", reason, err)
	}
}
