package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

func TestStoreSession_CrossPodRedirectResignsSAPAndRefreshesAnisette(t *testing.T) {
	guid := "001122334455"
	persona := domain.DevicePersona{
		HardwareProfile: domain.DeviceHardwareProfile{
			ModelIdentifier: "Mac15,3",
			OSVersion:       "15.4",
			OSBuild:         "24E248",
			AKDUserAgent:    "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
		},
	}
	wantUA := StoreConfiguratorUserAgent(persona)

	var (
		mu             sync.Mutex
		seenHosts      []string
		seenOTPs       []string
		seenSigs       []string
		seenPostUAs    []string
		seenSignUAs    []string
		seenSignOSVers []string
		aniSeq         atomic.Int32
		sapSeq         atomic.Int32
	)

	okPlist, _ := plist.Marshal(map[string]any{
		"dsPersonId":    "100001",
		"passwordToken": "tok-pod-99",
	}, plist.XMLFormat)

	client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seenHosts = append(seenHosts, r.URL.Hostname())
		seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
		seenSigs = append(seenSigs, r.Header.Get("X-Apple-ActionSignature"))
		seenPostUAs = append(seenPostUAs, r.Header.Get("User-Agent"))
		hop := len(seenHosts)
		mu.Unlock()

		switch hop {
		case 1:
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		case 2:
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://p99-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Apple-Originating-System": {"MZFinance"},
					"X-Set-Apple-Store-Front":  {"143441-1,29"},
					"Pod":                      {"99"},
				},
				Body:    io.NopCloser(bytes.NewReader(okPlist)),
				Request: r,
			}, nil
		}
	}), 5*time.Second)
	client.Persona = persona
	client.sapBag = &StoreSAPBag{
		AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
		SetupURL:       "https://buy.itunes.apple.com/setup",
		CertificateURL: "https://buy.itunes.apple.com/cert",
		Version:        200,
	}
	client.sapBagGUID = guid
	client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
		n := aniSeq.Add(1)
		return map[string]string{"X-Apple-I-MD": "otp-" + strconv.Itoa(int(n))}, nil
	}
	client.SAPSigner = func(ctx context.Context, _ string, _ StoreSAPBag, _ []byte) (string, error) {
		n := sapSeq.Add(1)
		ua, osVer := storeSAPSignContextFrom(ctx)
		mu.Lock()
		seenSignUAs = append(seenSignUAs, ua)
		seenSignOSVers = append(seenSignOSVers, osVer)
		mu.Unlock()
		return base64.StdEncoding.EncodeToString([]byte("sap-signature-hop-" + strconv.Itoa(int(n)))), nil
	}

	id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
	if err != nil {
		t.Fatalf("Authenticate across pod redirects failed: %v", err)
	}
	if id.Pod != "99" || id.Secrets.PasswordToken != "tok-pod-99" {
		t.Fatalf("unexpected identity: %+v", id)
	}
	if len(seenHosts) != 3 || seenHosts[0] != "buy.itunes.apple.com" || seenHosts[1] != "p42-buy.itunes.apple.com" || seenHosts[2] != "p99-buy.itunes.apple.com" {
		t.Fatalf("unexpected redirect hosts: %v", seenHosts)
	}
	if len(seenOTPs) != 3 || seenOTPs[0] != "otp-1" || seenOTPs[1] != "otp-2" || seenOTPs[2] != "otp-3" {
		t.Fatalf("expected fresh Anisette OTP on every cross-pod hop, got %v", seenOTPs)
	}
	if len(seenSigs) != 3 || seenSigs[0] == "" || seenSigs[1] == "" || seenSigs[2] == "" ||
		seenSigs[0] == seenSigs[1] || seenSigs[1] == seenSigs[2] || seenSigs[0] == seenSigs[2] {
		t.Fatalf("expected re-signed SAP signature on every cross-pod hop, got %v", seenSigs)
	}
	if len(seenSignUAs) != 3 || len(seenPostUAs) != 3 {
		t.Fatalf("unexpected UA counts sign=%d post=%d", len(seenSignUAs), len(seenPostUAs))
	}
	for i := 0; i < 3; i++ {
		if seenPostUAs[i] != wantUA || seenSignUAs[i] != wantUA {
			t.Fatalf("hop %d UA drift: post=%q sign=%q want=%q", i, seenPostUAs[i], seenSignUAs[i], wantUA)
		}
		if seenSignOSVers[i] != "15.4" {
			t.Fatalf("hop %d OSVersion=%q, want 15.4", i, seenSignOSVers[i])
		}
	}
}

func TestStoreSAPSign_ForwardsUserAgentAndOSVersionWithoutAKDDrift(t *testing.T) {
	guid := "001122334455"
	var (
		mu       sync.Mutex
		requests []map[string]any
	)
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/store/sap-sign" {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, payload)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"signature_b64": base64.StdEncoding.EncodeToString([]byte("signed-sap-bytes")),
		})
	}))
	defer sidecarSrv.Close()

	// Simulate service_native.go attaching AKDUserAgent on deviceOptions.
	sidecar := NewDeviceSidecarClient(sidecarSrv.URL, strings.Repeat("k", 32), sidecarSrv.Client().Transport, 5*time.Second).
		WithDeviceOptions(SidecarDeviceOptions{
			UserAgent: "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
			OSVersion: "15.2",
		})

	t.Run("explicit_input_fields_forwarded", func(t *testing.T) {
		wantUA := "Configurator/2.18 (Macintosh; OS X 15.4; 24E248) AppleWebKit/0621.1.15.11.10"
		sig, err := sidecar.SignStoreSAP(context.Background(), StoreSAPSignInput{
			HardwareHex: guid,
			SetupURL:    "https://buy.itunes.apple.com/setup",
			CertURL:     "https://buy.itunes.apple.com/cert",
			Version:     200,
			Body:        []byte("<plist/>"),
			UserAgent:   wantUA,
			OSVersion:   "15.4",
		})
		if err != nil || sig == "" {
			t.Fatalf("SignStoreSAP failed: sig=%q err=%v", sig, err)
		}
		mu.Lock()
		got := requests[len(requests)-1]
		mu.Unlock()
		if got["user_agent"] != wantUA || got["os_version"] != "15.4" {
			t.Fatalf("sidecar payload=%+v want user_agent=%q os_version=15.4", got, wantUA)
		}
	})

	t.Run("store_client_context_overrides_akd_device_options", func(t *testing.T) {
		persona := domain.DevicePersona{
			HardwareProfile: domain.DeviceHardwareProfile{
				ModelIdentifier: "Mac15,3",
				OSVersion:       "15.4",
				OSBuild:         "24E248",
				AKDUserAgent:    "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
			},
		}
		wantUA := StoreConfiguratorUserAgent(persona)
		var postUA string
		okPlist, _ := plist.Marshal(map[string]any{
			"dsPersonId":    "100001",
			"passwordToken": "tok-sync-ua",
		}, plist.XMLFormat)

		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			postUA = r.Header.Get("User-Agent")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"X-Set-Apple-Store-Front": {"143441-1,29"},
					"Pod":                     {"25"},
				},
				Body:    io.NopCloser(bytes.NewReader(okPlist)),
				Request: r,
			}, nil
		}), 5*time.Second)
		client.Persona = persona
		client.sapBag = &StoreSAPBag{
			AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:       "https://buy.itunes.apple.com/setup",
			CertificateURL: "https://buy.itunes.apple.com/cert",
			Version:        200,
		}
		client.sapBagGUID = guid
		// Mimic service_native.go forwarding ctx without filling UserAgent/OSVersion manually.
		client.SAPSigner = func(ctx context.Context, g string, bag StoreSAPBag, body []byte) (string, error) {
			return sidecar.SignStoreSAP(ctx, StoreSAPSignInput{
				HardwareHex: g,
				SetupURL:    bag.SetupURL,
				CertURL:     bag.CertificateURL,
				Version:     bag.Version,
				Body:        body,
			})
		}

		if _, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil); err != nil {
			t.Fatalf("Authenticate failed: %v", err)
		}
		mu.Lock()
		got := requests[len(requests)-1]
		mu.Unlock()
		if postUA != wantUA {
			t.Fatalf("Store POST UA=%q want %q", postUA, wantUA)
		}
		if got["user_agent"] != postUA {
			t.Fatalf("SAP sign user_agent=%q drifted from Store POST UA=%q", got["user_agent"], postUA)
		}
		if got["os_version"] != "15.4" {
			t.Fatalf("SAP sign os_version=%q want 15.4", got["os_version"])
		}
	})
}

func TestStoreSession_FirstStageEdge204RetriesInPlaceWithFreshSignatures(t *testing.T) {
	guid := "001122334455"

	t.Run("stage1_edge_204_retries_in_place_without_cookie_poisoning_and_pins_stage2", func(t *testing.T) {
		var (
			mu          sync.Mutex
			seenURLs    []string
			seenOTPs    []string
			seenSigs    []string
			seenCookies []string
			aniSeq      atomic.Int32
			sapSeq      atomic.Int32
		)

		twoFactorPlist, _ := plist.Marshal(map[string]any{
			"failureType":     "",
			"customerMessage": "MZFinance.BadLogin.Configurator_message",
			"m-allowed":       false,
		}, plist.XMLFormat)
		okPlist, _ := plist.Marshal(map[string]any{
			"dsPersonId":    "100001",
			"passwordToken": "tok-edge-2fa",
		}, plist.XMLFormat)

		const wantPodURL = "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/"

		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			pwd := plusText(doc["password"])

			mu.Lock()
			seenURLs = append(seenURLs, r.URL.String())
			seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
			seenSigs = append(seenSigs, r.Header.Get("X-Apple-ActionSignature"))
			seenCookies = append(seenCookies, r.Header.Get("Cookie"))
			step := len(seenURLs)
			mu.Unlock()

			switch step {
			case 1:
				// buy.itunes.apple.com redirects to pod host (missing trailing slash) and sets session cookie.
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location":   {"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate"},
						"Set-Cookie": {"mz_at0=session-cookie-1; Domain=.itunes.apple.com; Path=/; Secure"},
					},
					Body:    io.NopCloser(strings.NewReader("")),
					Request: r,
				}, nil
			case 2:
				// Pod edge returns empty HTTP 204 without Apple-Originating-System plus a poisoned cookie that must be ignored.
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header: http.Header{
						"Set-Cookie": {"mz_at0=poisoned-edge-cookie; Domain=.itunes.apple.com; Path=/; Secure"},
					},
					Body:    io.NopCloser(strings.NewReader("")),
					Request: r,
				}, nil
			case 3:
				// In-place fresh-signed retry reaches origin and requests 2FA.
				if pwd != "secret" {
					t.Fatalf("stage1 edge retry expected password only, got %q", pwd)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
					Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
					Request:    r,
				}, nil
			default:
				// Stage 2 must hit normalized pod endpoint directly with password+6-digit code.
				if pwd != "secret654321" {
					t.Fatalf("stage2 expected password+code, got %q", pwd)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Apple-Originating-System": {"MZFinance"},
						"X-Set-Apple-Store-Front":  {"143441-1,29"},
						"Pod":                      {"42"},
					},
					Body:    io.NopCloser(bytes.NewReader(okPlist)),
					Request: r,
				}, nil
			}
		}), 5*time.Second)
		client.edgeShieldBackoff = func(int) time.Duration { return 0 }
		client.sapBag = &StoreSAPBag{
			AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:       "https://buy.itunes.apple.com/setup",
			CertificateURL: "https://buy.itunes.apple.com/cert",
			Version:        200,
		}
		client.sapBagGUID = guid
		client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp-" + strconv.Itoa(int(aniSeq.Add(1)))}, nil
		}
		client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			return base64.StdEncoding.EncodeToString([]byte("sap-sig-" + strconv.Itoa(int(sapSeq.Add(1))))), nil
		}

		_, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
		if !errors.Is(err, ErrStoreTwoFactor) {
			t.Fatalf("stage1 expected ErrStoreTwoFactor, got %v", err)
		}
		var upstream *StoreUpstreamError
		if !errors.As(err, &upstream) {
			t.Fatalf("expected StoreUpstreamError, got %T", err)
		}
		for _, wantSegment := range []string{
			"buy.itunes.apple.com:302->p42-buy.itunes.apple.comx1",
			"p42-buy.itunes.apple.com:204->edge_retryx1",
			"p42-buy.itunes.apple.com:200(MZFinance)x1",
		} {
			if !strings.Contains(upstream.RouteSummary, wantSegment) {
				t.Fatalf("RouteSummary %q missing %q", upstream.RouteSummary, wantSegment)
			}
		}
		if client.establishedAuthEndpoint != wantPodURL {
			t.Fatalf("expected establishedAuthEndpoint=%q, got %q", wantPodURL, client.establishedAuthEndpoint)
		}
		if !strings.Contains(seenCookies[2], "mz_at0=session-cookie-1") || strings.Contains(seenCookies[2], "poisoned-edge-cookie") {
			t.Fatalf("edge retry must preserve session cookie and ignore edge Set-Cookie, got %q", seenCookies[2])
		}
		if seenOTPs[2] == seenOTPs[1] || seenSigs[2] == seenSigs[1] {
			t.Fatalf("edge retry must refresh Anisette and SAP: otps=%v sigs=%v", seenOTPs, seenSigs)
		}

		// Stage 2: must go directly to normalized established pod endpoint.
		id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), []byte("654321"))
		if err != nil {
			t.Fatalf("stage2 on pinned pod endpoint failed: %v", err)
		}
		if id.Secrets.PasswordToken != "tok-edge-2fa" {
			t.Fatalf("unexpected identity: %+v", id)
		}
		if len(seenURLs) != 4 || seenURLs[0] != storeLoginURL || seenURLs[1] != wantPodURL || seenURLs[2] != wantPodURL || seenURLs[3] != wantPodURL {
			t.Fatalf("unexpected URL sequence: %v", seenURLs)
		}
	})

	t.Run("origin_and_non_edge_responses_never_trigger_edge_retry", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			header http.Header
			body   string
		}{
			{"app_layer_204_with_orig", http.StatusNoContent, http.Header{"Apple-Originating-System": {"MZAuth"}}, ""},
			{"non_empty_204", http.StatusNoContent, http.Header{}, "x"},
			{"origin_403", http.StatusForbidden, http.Header{"Apple-Originating-System": {"MZFinance"}}, ""},
			{"responding_instance_403", http.StatusForbidden, http.Header{"X-Responding-Instance": {"pod42"}}, ""},
			{"json_error_403", http.StatusForbidden, http.Header{}, `{"error":"forbidden"}`},
			{"http_400", http.StatusBadRequest, http.Header{}, ""},
			{"http_502", http.StatusBadGateway, http.Header{}, ""},
			{"http_504", http.StatusGatewayTimeout, http.Header{}, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					return &http.Response{
						StatusCode: tc.status,
						Header:     tc.header.Clone(),
						Body:       io.NopCloser(strings.NewReader(tc.body)),
						Request:    r,
					}, nil
				}), 5*time.Second)
				client.edgeShieldBackoff = func(int) time.Duration { return 0 }
				client.sapBag = &StoreSAPBag{
					AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
					SetupURL:       "https://buy.itunes.apple.com/setup",
					CertificateURL: "https://buy.itunes.apple.com/cert",
					Version:        200,
				}
				client.sapBagGUID = guid
				client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
					return base64.StdEncoding.EncodeToString([]byte("sap-sig-once")), nil
				}

				_, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
				if !errors.Is(err, ErrStoreRejected) {
					t.Fatalf("expected ErrStoreRejected, got %v", err)
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("must not retry on %s: calls=%d", tc.name, got)
				}
			})
		}
	})
}

func TestStoreSession_SecondStageEdgeRetryPolicy(t *testing.T) {
	guid := "001122334455"
	const wantPodURL = "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/"

	twoFactorPlist, _ := plist.Marshal(map[string]any{
		"failureType":     "",
		"customerMessage": "MZFinance.BadLogin.Configurator_message",
		"m-allowed":       false,
	}, plist.XMLFormat)
	okPlist, _ := plist.Marshal(map[string]any{
		"dsPersonId":    "100001",
		"passwordToken": "tok-stage2-edge-recovered",
	}, plist.XMLFormat)

	t.Run("stage2_pure_empty_204_recovers_with_fresh_signature", func(t *testing.T) {
		var stage2Calls atomic.Int32
		var seenStage2URLs []string
		var aniSeq, sapSeq atomic.Int32
		var seenStage2OTPs, seenStage2Sigs []string

		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			pwd := plusText(doc["password"])
			if pwd == "secret" {
				if r.URL.Hostname() == "buy.itunes.apple.com" {
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate"}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
					Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
					Request:    r,
				}, nil
			}
			call := stage2Calls.Add(1)
			seenStage2URLs = append(seenStage2URLs, r.URL.String())
			seenStage2OTPs = append(seenStage2OTPs, r.Header.Get("X-Apple-I-MD"))
			seenStage2Sigs = append(seenStage2Sigs, r.Header.Get("X-Apple-ActionSignature"))
			if call == 1 {
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Apple-Originating-System": {"MZFinance"},
					"X-Set-Apple-Store-Front":  {"143441-1,29"},
					"Pod":                      {"42"},
				},
				Body:    io.NopCloser(bytes.NewReader(okPlist)),
				Request: r,
			}, nil
		}), 5*time.Second)
		client.edgeShieldBackoff = func(int) time.Duration { return 0 }
		client.sapBag = &StoreSAPBag{
			AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:       "https://buy.itunes.apple.com/setup",
			CertificateURL: "https://buy.itunes.apple.com/cert",
			Version:        200,
		}
		client.sapBagGUID = guid
		client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp-" + strconv.Itoa(int(aniSeq.Add(1)))}, nil
		}
		client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			return base64.StdEncoding.EncodeToString([]byte("sap-sig-" + strconv.Itoa(int(sapSeq.Add(1))))), nil
		}

		if _, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil); !errors.Is(err, ErrStoreTwoFactor) {
			t.Fatalf("stage1 expected ErrStoreTwoFactor, got %v", err)
		}
		id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), []byte("123456"))
		if err != nil {
			t.Fatalf("stage2 pure empty 204 recovery failed: %v", err)
		}
		if id.Secrets.PasswordToken != "tok-stage2-edge-recovered" {
			t.Fatalf("unexpected identity: %+v", id)
		}
		if stage2Calls.Load() != 2 || len(seenStage2URLs) != 2 || seenStage2URLs[0] != wantPodURL || seenStage2URLs[1] != wantPodURL {
			t.Fatalf("stage2 expected 2 calls on %s, got calls=%d urls=%v", wantPodURL, stage2Calls.Load(), seenStage2URLs)
		}
		if seenStage2OTPs[0] == seenStage2OTPs[1] || seenStage2Sigs[0] == seenStage2Sigs[1] {
			t.Fatalf("stage2 edge retry must refresh OTP and SAP: otps=%v sigs=%v", seenStage2OTPs, seenStage2Sigs)
		}
	})

	t.Run("stage2_never_replays_on_origin_204_or_403_404_500_503", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			header http.Header
		}{
			{"origin_204", http.StatusNoContent, http.Header{"Apple-Originating-System": {"MZFinance"}}},
			{"edge_403", http.StatusForbidden, http.Header{}},
			{"edge_404", http.StatusNotFound, http.Header{}},
			{"edge_500", http.StatusInternalServerError, http.Header{}},
			{"edge_503", http.StatusServiceUnavailable, http.Header{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var stage2Calls atomic.Int32
				var seenStage2URLs []string
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					raw, _ := io.ReadAll(r.Body)
					var doc map[string]any
					_, _ = plist.Unmarshal(raw, &doc)
					if plusText(doc["password"]) == "secret" {
						if r.URL.Hostname() == "buy.itunes.apple.com" {
							return &http.Response{
								StatusCode: http.StatusFound,
								Header:     http.Header{"Location": {"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate"}},
								Body:       io.NopCloser(strings.NewReader("")),
								Request:    r,
							}, nil
						}
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
							Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
							Request:    r,
						}, nil
					}
					stage2Calls.Add(1)
					seenStage2URLs = append(seenStage2URLs, r.URL.String())
					return &http.Response{
						StatusCode: tc.status,
						Header:     tc.header.Clone(),
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				}), 5*time.Second)
				client.MaxRetryAttempts = 2
				client.edgeShieldBackoff = func(int) time.Duration { return 0 }
				client.sapBag = &StoreSAPBag{
					AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
					SetupURL:       "https://buy.itunes.apple.com/setup",
					CertificateURL: "https://buy.itunes.apple.com/cert",
					Version:        200,
				}
				client.sapBagGUID = guid
				client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
					return base64.StdEncoding.EncodeToString([]byte("sap-sig-stage2")), nil
				}

				if _, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil); !errors.Is(err, ErrStoreTwoFactor) {
					t.Fatalf("stage1 expected ErrStoreTwoFactor, got %v", err)
				}
				id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), []byte("123456"))
				if !errors.Is(err, ErrStoreRejected) {
					t.Fatalf("stage2 expected ErrStoreRejected, got %v", err)
				}
				if stage2Calls.Load() != 1 || id.Attempts != 1 {
					t.Fatalf("stage2 MUST NEVER replay 2FA code on %s: calls=%d attempts=%d", tc.name, stage2Calls.Load(), id.Attempts)
				}
				if len(seenStage2URLs) != 1 || seenStage2URLs[0] != wantPodURL {
					t.Fatalf("stage2 should reuse normalized pod endpoint %s, got %v", wantPodURL, seenStage2URLs)
				}
				var upstream *StoreUpstreamError
				if !errors.As(err, &upstream) || upstream.Stage != "auth_code" || upstream.HTTPStatus != tc.status {
					t.Fatalf("expected StoreUpstreamError{Stage:auth_code, HTTPStatus:%d}, got %+v", tc.status, upstream)
				}
			})
		}
	})
}
