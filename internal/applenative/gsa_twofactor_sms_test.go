package applenative

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDiscoverPhones28248PreservesSessionAndPhoneMetadata(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/auth":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-28248")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-28248")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{
				"direct": {
					"twoSV": {
						"phoneNumberVerification": {
							"noTrustedDevices": true,
							"phoneNumber": {
								"id": 1,
								"numberWithDialCode": "+86 138••••01",
								"obfuscatedNumber": "••••••01",
								"lastTwoDigits": "01",
								"pushMode": "sms"
							}
						}
					}
				},
				"serviceErrors": [{"code": "-28248", "message": "Verification codes can't be sent"}]
			}`)
		case r.Method == http.MethodPut && r.URL.Path == "/auth/verify/phone":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-sms-sent")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-sms-sent")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{
				"trustedPhoneNumbers": [{
					"id": 1,
					"numberWithDialCode": "+86 •••• •••• 01",
					"lastTwoDigits": "01",
					"pushMode": "sms"
				}]
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewGSAClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{
			"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "com.apple.akd/1.0 CFNetwork/1568.300.101 Darwin/24.3.0",
		}, nil
	})
	state := &GSALogin{ADSID: "adsid-1", idms: "idms-1", Continuation: "secondaryAuth"}

	discovery, err := client.DiscoverPhones(context.Background(), state)
	if !errors.Is(err, ErrUpstreamService) || !IsGSAAppleErrorCode(err, "-28248") {
		t.Fatalf("DiscoverPhones err = %v, want ErrUpstreamService(-28248)", err)
	}
	if discovery.AutoSent {
		t.Fatal("AutoSent = true on -28248 error, want false")
	}
	if !discovery.NoTrustedDevices || len(discovery.Phones) != 1 || discovery.Phones[0].ID != 1 || discovery.Phones[0].LastTwoDigits != "01" {
		t.Fatalf("unexpected discovery from -28248 body: %+v", discovery)
	}
	if !state.HasWebVerificationSession() {
		t.Fatal("expected state.HasWebVerificationSession() == true after capturing scnt/session headers on -28248")
	}

	smsDiscovery, err := client.SendSMSCodeWithDiscovery(context.Background(), state, 1)
	if err != nil {
		t.Fatalf("SendSMSCodeWithDiscovery: %v", err)
	}
	if len(smsDiscovery.Phones) != 1 || smsDiscovery.Phones[0].ID != 1 || !strings.Contains(smsDiscovery.Phones[0].Number, "01") {
		t.Fatalf("unexpected SendSMSCodeWithDiscovery phones: %+v", smsDiscovery)
	}
}
