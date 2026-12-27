package applenative

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

func TestNormalizeStoreAuthEndpoint_AllEntryPointsAndRedirectLoops(t *testing.T) {
	t.Run("pure_function_normalization", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{
				in:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
				want: "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
			},
			{
				in:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
				want: "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
			},
			{
				in:   "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
				want: "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
			},
			{
				in:   "https://p99-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate?guid=001122334455",
				want: "https://p99-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/?guid=001122334455",
			},
			{
				in:   "https://auth.itunes.apple.com/auth/v1/native",
				want: "https://auth.itunes.apple.com/auth/v1/native",
			},
			{
				in:   "https://evil.example.com/WebObjects/MZFinance.woa/wa/authenticate",
				want: "https://evil.example.com/WebObjects/MZFinance.woa/wa/authenticate",
			},
		}
		for _, tc := range cases {
			if got := normalizeStoreAuthEndpoint(tc.in); got != tc.want {
				t.Errorf("normalizeStoreAuthEndpoint(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("bag_and_restore_and_giftcard_bag_all_normalize_trailing_slash", func(t *testing.T) {
		guid := "001122334455"
		bagPlist, _ := plist.Marshal(map[string]any{
			"authenticateAccount": "https://p25-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
			"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
			"sign-sap-version":    "200",
			"redeemLandingPage":   "https://finance-app.itunes.apple.com/redeem/landing",
		}, plist.XMLFormat)

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/xml"}},
				Body:       io.NopCloser(bytes.NewReader(bagPlist)),
				Request:    r,
			}, nil
		})
		// 1) LoadStoreSAPBag
		bag, err := LoadStoreSAPBag(context.Background(), &http.Client{Transport: rt}, guid)
		if err != nil {
			t.Fatalf("LoadStoreSAPBag: %v", err)
		}
		const want = "https://p25-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/"
		if bag.AuthEndpoint != want {
			t.Fatalf("LoadStoreSAPBag AuthEndpoint = %q, want %q", bag.AuthEndpoint, want)
		}

		// 2) RestoreFrameworkState
		cRestore := NewStoreClient(rt, 5*time.Second)
		cRestore.RestoreFrameworkState(StoreFrameworkState{
			GUID:                guid,
			BagAuthEndpoint:     "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:            "https://buy.itunes.apple.com/setup",
			CertificateURL:      "https://buy.itunes.apple.com/cert",
			SAPVersion:          200,
			ConfiguratorProfile: storeConfiguratorProduct,
		})
		if cRestore.sapBag == nil || cRestore.sapBag.AuthEndpoint != storeLoginURL {
			t.Fatalf("RestoreFrameworkState AuthEndpoint = %+v, want %q", cRestore.sapBag, storeLoginURL)
		}

		// 3) loadGiftCardRedeemLandingURL
		cGift := NewStoreClient(rt, 5*time.Second)
		id := StoreIdentity{
			GUID:       guid,
			StoreFront: "143441-1,29",
			Secrets:    domain.AppleStoreSecrets{DSID: "123456", PasswordToken: "tok"},
		}
		if _, err := cGift.loadGiftCardRedeemLandingURL(context.Background(), id); err != nil {
			t.Fatalf("loadGiftCardRedeemLandingURL: %v", err)
		}
		if cGift.sapBag == nil || cGift.sapBag.AuthEndpoint != want {
			t.Fatalf("loadGiftCardRedeemLandingURL cached sapBag = %+v, want %q", cGift.sapBag, want)
		}
	})

	t.Run("redirect_loop_detection_after_normalization", func(t *testing.T) {
		guid := "001122334455"
		for _, tc := range []struct {
			name      string
			locations []string
			wantCalls int32
		}{
			{
				name:      "self_loop_missing_trailing_slash",
				locations: []string{"https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate"},
				wantCalls: 1,
			},
			{
				name: "two_hop_cycle_back_to_buy",
				locations: []string{
					"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
					"https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
				},
				wantCalls: 2,
			},
			{
				name: "redirect_budget_exhausted_at_max_sends",
				locations: []string{
					"https://p10-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
					"https://p20-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
					"https://p30-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
					"https://p40-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
					"https://p50-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
				},
				wantCalls: storeAuthMaxSends,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				var seenURLs []string
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					n := calls.Add(1)
					seenURLs = append(seenURLs, r.URL.String())
					loc := tc.locations[min(int(n-1), len(tc.locations)-1)]
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {loc}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				}), 5*time.Second)

				_, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
				if !errors.Is(err, ErrStoreRejected) {
					t.Fatalf("expected ErrStoreRejected, got %v", err)
				}
				var upstream *StoreUpstreamError
				if !errors.As(err, &upstream) || upstream.Stage != "auth_redirect" {
					t.Fatalf("expected Stage=auth_redirect, got %+v", upstream)
				}
				if got := calls.Load(); got != tc.wantCalls {
					t.Fatalf("calls = %d, want %d (urls=%v)", got, tc.wantCalls, seenURLs)
				}
				for _, u := range seenURLs {
					if !strings.HasSuffix(u, "/WebObjects/MZFinance.woa/wa/authenticate/") {
						t.Fatalf("expected trailing slash on %q", u)
					}
				}
			})
		}
	})
}

func TestStoreEdgeShieldRetry_PasswordAndTwoFactorRulesAndCookieIsolation(t *testing.T) {
	guid := "001122334455"
	okPlist, _ := plist.Marshal(map[string]any{
		"dsPersonId":    "100001",
		"passwordToken": "tok-edge-ok",
		"creditDisplay": "$12.34",
	}, plist.XMLFormat)

	t.Run("password_stage_pure_edge_codes_recover_with_fresh_anisette_and_sap_without_cookie_poisoning", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			header http.Header
			body   string
		}{
			{"empty_204", http.StatusNoContent, http.Header{}, ""},
			{"301_without_location", http.StatusMovedPermanently, http.Header{}, ""},
			{"302_whitespace_location", http.StatusFound, http.Header{"Location": {"   "}}, ""},
			{"edge_403_html", http.StatusForbidden, http.Header{"Content-Type": {"text/html"}}, "<html>Denied</html>"},
			{"edge_404_empty", http.StatusNotFound, http.Header{}, ""},
			{"edge_500_text", http.StatusInternalServerError, http.Header{}, "shield fault"},
			{"edge_503_html", http.StatusServiceUnavailable, http.Header{}, "<html>Unavailable</html>"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var (
					mu       sync.Mutex
					calls    atomic.Int32
					aniSeq   atomic.Int32
					sapSeq   atomic.Int32
					seenOTPs []string
					seenSigs []string
					seenBody [][]byte
					seenCook []string
				)
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					bodyBytes, _ := io.ReadAll(r.Body)
					n := calls.Add(1)
					mu.Lock()
					seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
					seenSigs = append(seenSigs, r.Header.Get("X-Apple-ActionSignature"))
					seenBody = append(seenBody, bodyBytes)
					seenCook = append(seenCook, r.Header.Get("Cookie"))
					mu.Unlock()

					if n <= 2 {
						h := tc.header.Clone()
						h.Add("Set-Cookie", "mz_at0=poison-"+strconv.Itoa(int(n))+"; Domain=.itunes.apple.com; Path=/; Secure")
						return &http.Response{
							StatusCode: tc.status,
							Header:     h,
							Body:       io.NopCloser(strings.NewReader(tc.body)),
							Request:    r,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header: http.Header{
							"Apple-Originating-System": {"MZFinance"},
							"X-Set-Apple-Store-Front":  {"143441-1,29"},
							"Pod":                      {"25"},
							"Set-Cookie":               {"mz_at0=real-session; Domain=.itunes.apple.com; Path=/; Secure"},
						},
						Body:    io.NopCloser(bytes.NewReader(okPlist)),
						Request: r,
					}, nil
				}), 5*time.Second)
				client.edgeShieldBackoff = func(int) time.Duration { return 0 }
				client.sapBag = &StoreSAPBag{
					AuthEndpoint:   storeLoginURL,
					SetupURL:       "https://buy.itunes.apple.com/setup",
					CertificateURL: "https://buy.itunes.apple.com/cert",
					Version:        200,
				}
				client.sapBagGUID = guid
				client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
					return map[string]string{"X-Apple-I-MD": "otp-" + strconv.Itoa(int(aniSeq.Add(1)))}, nil
				}
				client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
					return base64.StdEncoding.EncodeToString([]byte("sap-" + strconv.Itoa(int(sapSeq.Add(1))))), nil
				}

				id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
				if err != nil {
					t.Fatalf("Authenticate failed on %s: %v", tc.name, err)
				}
				if calls.Load() != 3 || id.Attempts != 3 {
					t.Fatalf("expected 3 sends, got calls=%d attempts=%d", calls.Load(), id.Attempts)
				}
				if seenOTPs[0] == seenOTPs[1] || seenOTPs[1] == seenOTPs[2] || seenSigs[0] == seenSigs[1] || seenSigs[1] == seenSigs[2] {
					t.Fatalf("expected fresh OTP+SAP on every edge retry: otps=%v sigs=%v", seenOTPs, seenSigs)
				}
				if !bytes.Equal(seenBody[0], seenBody[1]) || !bytes.Equal(seenBody[1], seenBody[2]) {
					t.Fatalf("edge retry must preserve request body unchanged")
				}
				for i, ck := range seenCook {
					if strings.Contains(ck, "poison-") {
						t.Fatalf("request %d sent poisoned edge cookie: %q", i, ck)
					}
				}
				u, _ := url.Parse(storeLoginURL)
				for _, ck := range client.http.Jar.Cookies(u) {
					if strings.HasPrefix(ck.Value, "poison-") {
						t.Fatalf("cookie jar poisoned with %+v", ck)
					}
				}
			})
		}
	})

	t.Run("password_stage_forbids_retry_on_502_504_origin_headers_retry_after_json_and_plist", func(t *testing.T) {
		plistBody, _ := plist.Marshal(map[string]any{"failureType": "-5000"}, plist.XMLFormat)
		cases := []struct {
			name    string
			status  int
			header  http.Header
			body    []byte
			wantErr error
		}{
			{"502_bad_gateway", http.StatusBadGateway, http.Header{}, nil, ErrStoreRejected},
			{"504_gateway_timeout", http.StatusGatewayTimeout, http.Header{}, nil, ErrStoreRejected},
			{"origin_header_503", http.StatusServiceUnavailable, http.Header{"Apple-Originating-System": {"MZFinance"}}, nil, ErrStoreRejected},
			{"responding_instance_403", http.StatusForbidden, http.Header{"X-Responding-Instance": {"pod99"}}, nil, ErrStoreRejected},
			{"retry_after_503", http.StatusServiceUnavailable, http.Header{"Retry-After": {"60"}}, nil, ErrRateLimited},
			{"status_429", http.StatusTooManyRequests, http.Header{}, nil, ErrRateLimited},
			{"json_object_403", http.StatusForbidden, http.Header{}, []byte(`  {"code":"blocked"}  `), ErrStoreRejected},
			{"json_array_500", http.StatusInternalServerError, http.Header{}, []byte(`[{"error":"fail"}]`), ErrStoreRejected},
			{"valid_plist_500", http.StatusInternalServerError, http.Header{}, plistBody, ErrStoreRejected},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					return &http.Response{
						StatusCode: tc.status,
						Header:     tc.header.Clone(),
						Body:       io.NopCloser(bytes.NewReader(tc.body)),
						Request:    r,
					}, nil
				}), 5*time.Second)
				client.edgeShieldBackoff = func(int) time.Duration { return 0 }
				_, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got err=%v, want %v", err, tc.wantErr)
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("%s must never retry: got %d calls", tc.name, got)
				}
			})
		}
	})

	t.Run("two_factor_stage_retries_only_empty_204_and_locationless_301_not_403_404_500_503", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
		}{
			{"empty_204", http.StatusNoContent},
			{"locationless_301", http.StatusMovedPermanently},
		} {
			t.Run("allow_"+tc.name, func(t *testing.T) {
				var calls, aniSeq, sapSeq atomic.Int32
				var bodies [][]byte
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					raw, _ := io.ReadAll(r.Body)
					bodies = append(bodies, raw)
					if calls.Add(1) == 1 {
						return &http.Response{
							StatusCode: tc.status,
							Header:     http.Header{"Set-Cookie": {"mz_at0=poison; Domain=.itunes.apple.com; Path=/; Secure"}},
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
				client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
					return map[string]string{"X-Apple-I-MD": "otp-" + strconv.Itoa(int(aniSeq.Add(1)))}, nil
				}
				client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
					return base64.StdEncoding.EncodeToString([]byte("sap-" + strconv.Itoa(int(sapSeq.Add(1))))), nil
				}
				client.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
				client.sapBagGUID = guid

				id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), []byte("123456"))
				if err != nil {
					t.Fatalf("2FA recovery on %s failed: %v", tc.name, err)
				}
				if calls.Load() != 2 || aniSeq.Load() != 2 || sapSeq.Load() != 2 {
					t.Fatalf("expected 2 sends with fresh OTP+SAP: calls=%d ani=%d sap=%d", calls.Load(), aniSeq.Load(), sapSeq.Load())
				}
				if !bytes.Equal(bodies[0], bodies[1]) || !strings.Contains(string(bodies[1]), "secret123456") {
					t.Fatalf("2FA retry must preserve identical body with 6-digit code")
				}
				if id.Secrets.PasswordToken != "tok-edge-ok" {
					t.Fatalf("unexpected identity: %+v", id)
				}
			})
		}

		for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout} {
			t.Run("forbid_"+strconv.Itoa(status), func(t *testing.T) {
				var calls atomic.Int32
				client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				}), 5*time.Second)
				client.edgeShieldBackoff = func(int) time.Duration { return 0 }
				_, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), []byte("123456"))
				if !errors.Is(err, ErrStoreRejected) {
					t.Fatalf("status %d expected ErrStoreRejected, got %v", status, err)
				}
				if calls.Load() != 1 {
					t.Fatalf("2FA stage must NEVER retry status %d, got %d calls", status, calls.Load())
				}
			})
		}
	})

	t.Run("shared_max_sends_budget_across_dial_and_edge_retries_and_stage_errors", func(t *testing.T) {
		// 1 dial failure + 4 edge 503 = 5 total sends (never exceeds storeAuthMaxSends).
		var calls atomic.Int32
		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}
			}
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Set-Cookie": {"mz_at0=poison-final; Domain=.itunes.apple.com; Path=/; Secure"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}), 5*time.Second)
		client.MaxRetryAttempts = 2
		client.retryBackoff = func(int) time.Duration { return 0 }
		client.edgeShieldBackoff = func(int) time.Duration { return 0 }

		id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
		if !errors.Is(err, ErrStoreRejected) {
			t.Fatalf("expected ErrStoreRejected, got %v", err)
		}
		if calls.Load() != storeAuthMaxSends || id.Attempts != storeAuthMaxSends {
			t.Fatalf("expected total sends=%d, got calls=%d attempts=%d", storeAuthMaxSends, calls.Load(), id.Attempts)
		}
		u, _ := url.Parse(storeLoginURL)
		if len(client.http.Jar.Cookies(u)) != 0 || len(client.cookies) != 0 {
			t.Fatalf("exhausted edge failure must not poison cookies: jar=%v saved=%v", client.http.Jar.Cookies(u), client.cookies)
		}

		// Edge retry failure stages: auth_edge_anisette & auth_edge_sap.
		var aniFailCalls atomic.Int32
		cAni := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}), 5*time.Second)
		cAni.edgeShieldBackoff = func(int) time.Duration { return 0 }
		cAni.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			if aniFailCalls.Add(1) == 1 {
				return map[string]string{"X-Apple-I-MD": "otp-1"}, nil
			}
			return nil, errors.New("anisette down")
		}
		_, err = cAni.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
		var up *StoreUpstreamError
		if !errors.As(err, &up) || up.Stage != "auth_edge_anisette" {
			t.Fatalf("expected Stage=auth_edge_anisette, got %+v (err=%v)", up, err)
		}
		var nested *StoreUpstreamError
		if errors.As(up.Unwrap(), &nested) {
			t.Fatalf("expected no double-wrapped StoreUpstreamError, got outer=%+v inner=%+v", up, nested)
		}

		var sapFailCalls atomic.Int32
		cSAP := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}), 5*time.Second)
		cSAP.edgeShieldBackoff = func(int) time.Duration { return 0 }
		cSAP.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
		cSAP.sapBagGUID = guid
		cSAP.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			if sapFailCalls.Add(1) == 1 {
				return base64.StdEncoding.EncodeToString([]byte("sap-1")), nil
			}
			return "", errors.New("sap down")
		}
		_, err = cSAP.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
		up = nil
		if !errors.As(err, &up) || up.Stage != "auth_edge_sap" {
			t.Fatalf("expected Stage=auth_edge_sap, got %+v (err=%v)", up, err)
		}
		nested = nil
		if errors.As(up.Unwrap(), &nested) {
			t.Fatalf("expected no double-wrapped StoreUpstreamError, got outer=%+v inner=%+v", up, nested)
		}
	})

	t.Run("edge_shield_backoff_bounds_and_ctx_cancel", func(t *testing.T) {
		for i := 0; i < 16; i++ {
			d0 := storeEdgeShieldBackoff(0)
			if d0 < 135*time.Millisecond || d0 > 225*time.Millisecond {
				t.Fatalf("edgeRetry 0 delay out of range: %s", d0)
			}
			d10 := storeEdgeShieldBackoff(10)
			if d10 < 750*time.Millisecond || d10 > time.Second {
				t.Fatalf("edgeRetry 10 delay out of range: %s", d10)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			cancel()
			return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}), 5*time.Second)
		client.edgeShieldBackoff = func(int) time.Duration { return time.Minute }
		_, err := client.Authenticate(ctx, "u@example.com", guid, []byte("secret"), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled during edge backoff, got %v", err)
		}
	})
}

func TestStoreBalanceFunctionsAndAuthGiftCardSnapshots(t *testing.T) {
	t.Run("FormatStoreZeroBalance_all_currencies", func(t *testing.T) {
		cases := map[string]string{
			"CNY":  "¥0.00",
			"usd":  "$0.00",
			"HKD":  "HK$0.00",
			"TWD":  "NT$0.00",
			"MOP":  "MOP$0.00",
			"JPY":  "¥0",
			"KRW":  "₩0",
			"EUR":  "€0.00",
			"GBP":  "£0.00",
			"CAD":  "CA$0.00",
			"AUD":  "A$0.00",
			"SGD":  "S$0.00",
			"NZD":  "NZ$0.00",
			"TRY":  "₺0.00",
			"BRL":  "R$0.00",
			"INR":  "₹0.00",
			"MYR":  "RM0.00",
			"THB":  "฿0.00",
			"PHP":  "₱0.00",
			"NGN":  "₦0.00",
			"VND":  "₫0",
			"IDR":  "Rp0.00",
			"KWD":  "KWD 0.000",
			"CLP":  "CLP 0",
			"CHF":  "CHF 0.00",
			"":     "",
			"US":   "",
			"USD1": "",
			"123":  "",
		}
		for cur, want := range cases {
			if got := FormatStoreZeroBalance(cur); got != want {
				t.Errorf("FormatStoreZeroBalance(%q) = %q, want %q", cur, got, want)
			}
		}
	})

	t.Run("NormalizeStoreBalanceDisplay_edge_cases", func(t *testing.T) {
		cases := []struct {
			name       string
			raw        string
			keyPresent bool
			currency   string
			wantDisp   string
			wantKnown  bool
		}{
			{"positive_usd", "$12.34", true, "USD", "$12.34", true},
			{"positive_cny", "¥50.00", true, "CNY", "¥50.00", true},
			{"positive_nbsp_cleaned", "HK$\u00a0100.00", true, "HKD", "HK$ 100.00", true},
			{"empty_key_usd_zero", "", true, "USD", "$0.00", true},
			{"empty_key_cny_zero", "   ", true, "CNY", "¥0.00", true},
			{"empty_key_jpy_zero", "", true, "JPY", "¥0", true},
			{"empty_key_mop_zero", "", true, "MOP", "MOP$0.00", true},
			{"missing_key_never_forges_zero", "", false, "USD", "", false},
			{"empty_currency_empty_raw_never_known", "", true, "", "", false},
			{"empty_currency_symbol_money_ok", "$12.34", true, "", "$12.34", true},
			{"empty_currency_eu_zero_ok", "0,00 €", true, "", "0,00 €", true},
			{"empty_currency_plain_number_rejected", "12.34", true, "", "", false},
			{"arbitrary_text_with_digits_rejected", "Error 500", true, "USD", "", false},
			{"control_char_rejected_not_zero", "\n", true, "USD", "", false},
			{"control_char_in_amount_rejected", "$12.34\r\n", true, "USD", "", false},
			{"overlong_rejected", "$" + strings.Repeat("9", 70) + ".00", true, "USD", "", false},
			{"currency_mismatch_rejected", "€12.34", true, "USD", "", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				gotDisp, gotKnown := NormalizeStoreBalanceDisplay(tc.raw, tc.keyPresent, tc.currency)
				if gotDisp != tc.wantDisp || gotKnown != tc.wantKnown {
					t.Fatalf("NormalizeStoreBalanceDisplay(%q, %v, %q) = (%q, %v), want (%q, %v)",
						tc.raw, tc.keyPresent, tc.currency, gotDisp, gotKnown, tc.wantDisp, tc.wantKnown)
				}
				if gotKnown && gotDisp == "" {
					t.Fatal("invariant violated: known=true with empty display")
				}
			})
		}
	})

	t.Run("IsStoreZeroBalance", func(t *testing.T) {
		for _, zero := range []string{"0,00 €", "€0,00", "¥0", "0円", "₩0", "$0.00", "HK$0.00", "NT$0.00", "MOP$0.00", "KWD 0.000", "USD 0.00", "0"} {
			if !IsStoreZeroBalance(zero) {
				t.Errorf("IsStoreZeroBalance(%q) = false, want true", zero)
			}
		}
		for _, nonZero := range []string{"$1.00", "$0.01", "0,01 €", "¥10", "1円", "-$0.00", "-$1.00", "", "   ", "USD", "0..00", "$0.00\n"} {
			if IsStoreZeroBalance(nonZero) {
				t.Errorf("IsStoreZeroBalance(%q) = true, want false", nonZero)
			}
		}
	})

	t.Run("auth_extracts_positive_zero_nested_and_clears_stale_on_missing_key", func(t *testing.T) {
		guid := "001122334455"
		runAuth := func(c *StoreClient, front string, bodyMap map[string]any) StoreIdentity {
			rawPlist, _ := plist.Marshal(bodyMap, plist.XMLFormat)
			c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Apple-Originating-System": {"MZFinance"},
						"X-Set-Apple-Store-Front":  {front},
						"Pod":                      {"25"},
					},
					Body:    io.NopCloser(bytes.NewReader(rawPlist)),
					Request: r,
				}, nil
			})
			id, err := c.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
			if err != nil {
				t.Fatalf("Authenticate failed: %v", err)
			}
			return id
		}

		client := NewStoreClient(nil, 5*time.Second)

		// 1) Top-level positive balance
		id1 := runAuth(client, "143441-1,29", map[string]any{
			"dsPersonId": "100001", "passwordToken": "tok-1", "creditDisplay": "$12.34",
		})
		if !id1.BalanceKnown || id1.BalanceDisplay != "$12.34" || id1.BalanceObservedAt.IsZero() {
			t.Fatalf("positive USD balance not captured: %+v", id1)
		}
		if id1.FrameworkState == nil || !id1.FrameworkState.BalanceKnown || id1.FrameworkState.BalanceDisplay != "$12.34" {
			t.Fatalf("FrameworkState missing balance: %+v", id1.FrameworkState)
		}

		// 2) Nested accountInfo.creditDisplay == "" -> canonical zero for JPY
		id2 := runAuth(client, "143462-9,29", map[string]any{
			"dsPersonId": "100001", "passwordToken": "tok-2",
			"accountInfo": map[string]any{"creditDisplay": ""},
		})
		if !id2.BalanceKnown || id2.BalanceDisplay != "¥0" || id2.BalanceObservedAt.IsZero() {
			t.Fatalf("nested empty JPY creditDisplay expected ¥0: %+v", id2)
		}

		// 2b) Top-level empty placeholder must NOT shadow nested positive balance in accountInfo.
		id2b := runAuth(client, "143441-1,29", map[string]any{
			"dsPersonId":    "100001",
			"passwordToken": "tok-2b",
			"creditDisplay": "   ",
			"accountInfo":   map[string]any{"creditDisplay": "$19.99"},
		})
		if !id2b.BalanceKnown || id2b.BalanceDisplay != "$19.99" || id2b.BalanceObservedAt.IsZero() {
			t.Fatalf("top-level empty placeholder must fall back to nested $19.99: %+v", id2b)
		}

		// 2c) Top-level and nested both empty strings -> canonical zero for USD.
		id2c := runAuth(client, "143441-1,29", map[string]any{
			"dsPersonId":    "100001",
			"passwordToken": "tok-2c",
			"creditDisplay": "",
			"accountInfo":   map[string]any{"creditDisplay": ""},
		})
		if !id2c.BalanceKnown || id2c.BalanceDisplay != "$0.00" || id2c.BalanceObservedAt.IsZero() {
			t.Fatalf("both empty creditDisplay expected $0.00: %+v", id2c)
		}

		// 3) Missing key must clear stale balance on client, identity, and framework state
		id3 := runAuth(client, "143465-19,29", map[string]any{
			"dsPersonId": "100001", "passwordToken": "tok-3",
		})
		if id3.BalanceKnown || id3.BalanceDisplay != "" || !id3.BalanceObservedAt.IsZero() {
			t.Fatalf("missing creditDisplay must clear stale balance: %+v", id3)
		}
		if id3.FrameworkState == nil || id3.FrameworkState.BalanceKnown || id3.FrameworkState.BalanceDisplay != "" || !id3.FrameworkState.BalanceObservedAt.IsZero() {
			t.Fatalf("FrameworkState must clear stale balance: %+v", id3.FrameworkState)
		}
		if disp, known, obs := client.BalanceSnapshot(); known || disp != "" || !obs.IsZero() {
			t.Fatalf("client.BalanceSnapshot not cleared: (%q, %v, %v)", disp, known, obs)
		}

		// 4) Non-string creditDisplay treated as keyPresent=false
		id4 := runAuth(client, "143441-1,29", map[string]any{
			"dsPersonId": "100001", "passwordToken": "tok-4", "creditDisplay": 0,
		})
		if id4.BalanceKnown || id4.BalanceDisplay != "" {
			t.Fatalf("non-string creditDisplay must not be treated as valid: %+v", id4)
		}

		// 5) RestoreFrameworkState / SetBalanceSnapshot / Close invariants
		now := time.Now().UTC().Truncate(time.Second)
		client.RestoreFrameworkState(StoreFrameworkState{
			BalanceDisplay:    "¥50.00",
			BalanceKnown:      true,
			BalanceObservedAt: now,
		})
		if disp, known, obs := client.BalanceSnapshot(); !known || disp != "¥50.00" || !obs.Equal(now) {
			t.Fatalf("RestoreFrameworkState balance mismatch: (%q, %v, %v)", disp, known, obs)
		}
		// Control chars or known=true+empty must clear.
		client.RestoreFrameworkState(StoreFrameworkState{
			BalanceDisplay:    "$10.00\n",
			BalanceKnown:      true,
			BalanceObservedAt: now,
		})
		if disp, known, obs := client.BalanceSnapshot(); known || disp != "" || !obs.IsZero() {
			t.Fatalf("invalid restored balance must clear: (%q, %v, %v)", disp, known, obs)
		}
		client.SetBalanceSnapshot("$88.00", true, now)
		client.Close()
		if disp, known, obs := client.BalanceSnapshot(); known || disp != "" || !obs.IsZero() {
			t.Fatalf("Close must clear balance snapshot: (%q, %v, %v)", disp, known, obs)
		}
	})

	t.Run("giftcard_prepare_priority_conflict_and_submit_writeback", func(t *testing.T) {
		guid := "001122334455"
		identity := StoreIdentity{
			AppleID:    "user@example.com",
			GUID:       guid,
			StoreFront: "143441-1,29",
			Currency:   "USD",
			Secrets:    domain.AppleStoreSecrets{DSID: "100001", PasswordToken: "tok"},
		}
		makeHTML := func(extra string) string {
			return `<html><body>` +
				`<div id="accountEmail">user@example.com</div>` +
				`<form id="redeemForm" action="https://finance-app.itunes.apple.com/redeem"><input id="codeField" name="code"/></form>` +
				extra +
				`</body></html>`
		}

		// 1) Primary balanceDisplay wins over fallback creditDisplay and updates client snapshot.
		c1 := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(makeHTML(`<script>var x={"creditDisplay":"$10.00","balanceDisplay":"$50.00"};</script>`))),
				Request:    r,
			}, nil
		}), 5*time.Second)
		c1.redeemLandingPage = "https://finance-app.itunes.apple.com/redeem/landing"
		prep1, err := c1.PrepareGiftCardRedeem(context.Background(), identity)
		if err != nil {
			t.Fatalf("PrepareGiftCardRedeem primary: %v", err)
		}
		if prep1.BalanceDisplay != "$50.00" {
			t.Fatalf("expected primary balanceDisplay $50.00, got %q", prep1.BalanceDisplay)
		}
		if disp, known, _ := c1.BalanceSnapshot(); !known || disp != "$50.00" {
			t.Fatalf("PrepareGiftCardRedeem must update snapshot to $50.00, got (%q, %v)", disp, known)
		}

		// 2) Fallback creditDisplay used only when primary keys are absent.
		c2 := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(makeHTML(`<script>var x={"creditDisplay":"$15.00"};</script>`))),
				Request:    r,
			}, nil
		}), 5*time.Second)
		c2.redeemLandingPage = "https://finance-app.itunes.apple.com/redeem/landing"
		prep2, err := c2.PrepareGiftCardRedeem(context.Background(), identity)
		if err != nil || prep2.BalanceDisplay != "$15.00" {
			t.Fatalf("fallback creditDisplay failed: prep=%+v err=%v", prep2, err)
		}
		if disp, known, _ := c2.BalanceSnapshot(); !known || disp != "$15.00" {
			t.Fatalf("fallback PrepareGiftCardRedeem snapshot mismatch: (%q, %v)", disp, known)
		}

		// 3) Conflicting primary balance keys produce empty BalanceDisplay and do not pollute existing snapshot.
		c3 := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(makeHTML(`<script>var x={"balanceDisplay":"$50.00","formattedBalance":"$20.00","creditDisplay":"$10.00"};</script>`))),
				Request:    r,
			}, nil
		}), 5*time.Second)
		c3.redeemLandingPage = "https://finance-app.itunes.apple.com/redeem/landing"
		c3.SetBalanceSnapshot("$30.00", true, time.Now().UTC())
		prep3, err := c3.PrepareGiftCardRedeem(context.Background(), identity)
		if err != nil {
			t.Fatalf("PrepareGiftCardRedeem conflict: %v", err)
		}
		if prep3.BalanceDisplay != "" {
			t.Fatalf("conflicting balances must yield empty BalanceDisplay, got %q", prep3.BalanceDisplay)
		}
		if disp, known, _ := c3.BalanceSnapshot(); !known || disp != "$30.00" {
			t.Fatalf("conflicting prepare page must not overwrite snapshot: (%q, %v)", disp, known)
		}

		// 4) SubmitGiftCardRedeem completed writes updated BalanceDisplay back to client snapshot.
		redeemOK, _ := plist.Marshal(map[string]any{
			"status":         0,
			"currency":       "USD",
			"creditDisplay":  "$25.00",
			"balanceDisplay": "$75.00",
			"appleId":        "user@example.com",
		}, plist.XMLFormat)
		c4 := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
				Body:       io.NopCloser(bytes.NewReader(redeemOK)),
				Request:    r,
			}, nil
		}), 5*time.Second)
		c4.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
		c4.sapBagGUID = guid
		c4.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			return base64.StdEncoding.EncodeToString([]byte("sap-redeem-ok")), nil
		}
		res, err := c4.SubmitGiftCardRedeem(context.Background(), identity, "https://finance-app.itunes.apple.com/redeem", "X123456789012345")
		if err != nil || res.Outcome != "completed" {
			t.Fatalf("SubmitGiftCardRedeem failed: res=%+v err=%v", res, err)
		}
		if disp, known, obs := c4.BalanceSnapshot(); !known || disp != "$75.00" || obs.IsZero() {
			t.Fatalf("SubmitGiftCardRedeem must write back $75.00 snapshot, got (%q, %v, %v)", disp, known, obs)
		}
	})
}

type testConnIDContextKey struct{}

type rotatingEdgeTestTransport struct {
	factory  func() *http.Transport
	current  *http.Transport
	rotates  *atomic.Int32
	closed   *atomic.Int32
	uncompFn func() // keeps struct uncomparable like egressObservedTransport
}

func (t rotatingEdgeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.current.RoundTrip(req)
}

func (t rotatingEdgeTestTransport) CloseIdleConnections() {
	if t.closed != nil {
		t.closed.Add(1)
	}
	if t.current != nil {
		t.current.CloseIdleConnections()
	}
}

func (t rotatingEdgeTestTransport) NewFreshEdgeRetryTransport() http.RoundTripper {
	if t.rotates != nil {
		t.rotates.Add(1)
	}
	return rotatingEdgeTestTransport{
		factory:  t.factory,
		current:  t.factory(),
		rotates:  t.rotates,
		closed:   t.closed,
		uncompFn: t.uncompFn,
	}
}

func TestStoreSession_EdgeShieldEvictsStickyKeepAliveConnectionAndRedialsFreshTCP(t *testing.T) {
	okPlist, err := plist.Marshal(map[string]any{
		"dsPersonId":    "100024",
		"passwordToken": "tok-sticky-recovered",
		"creditDisplay": "$20.01",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatalf("marshal plist: %v", err)
	}

	runCase := func(t *testing.T, withFactoryWrapper bool) {
		t.Helper()
		var (
			connSeq      atomic.Int64
			conn1Hits    atomic.Int32
			conn2PlusHit atomic.Int32
			rotates      atomic.Int32
			closes       atomic.Int32
		)
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			connID, _ := r.Context().Value(testConnIDContextKey{}).(int64)
			if connID == 1 {
				// Simulate Apple Daiquiri connection-sticky tarpit: returns
				// Connection: keep-alive + Content-Length: 0 + 204 forever on
				// the poisoned TCP socket.
				conn1Hits.Add(1)
				w.Header().Set("Connection", "keep-alive")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			conn2PlusHit.Add(1)
			w.Header().Set("Apple-Originating-System", "MZFinance")
			w.Header().Set("X-Set-Apple-Store-Front", "143441-1,34")
			w.Header().Set("Pod", "25")
			w.Header().Set("Content-Type", "application/x-apple-plist")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(okPlist)
		}))
		srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, testConnIDContextKey{}, connSeq.Add(1))
		}
		srv.StartTLS()
		defer srv.Close()

		certPool := x509.NewCertPool()
		certPool.AddCert(srv.Certificate())
		targetAddr := srv.Listener.Addr().String()
		newTestTransport := func() *http.Transport {
			return NewStoreHTTPTransport(&http.Transport{
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, network, targetAddr)
				},
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
					RootCAs:    certPool,
					ServerName: "127.0.0.1",
				},
			})
		}

		var rt http.RoundTripper = newTestTransport()
		if withFactoryWrapper {
			rt = rotatingEdgeTestTransport{
				factory:  newTestTransport,
				current:  newTestTransport(),
				rotates:  &rotates,
				closed:   &closes,
				uncompFn: func() {},
			}
		}

		client := NewStoreClient(rt, 5*time.Second)
		defer client.Close()
		client.edgeShieldBackoff = func(int) time.Duration { return 0 }

		id, authErr := client.Authenticate(context.Background(), "u@example.com", "001122334455", []byte("secret"), nil)
		if authErr != nil {
			t.Fatalf("Authenticate failed to break out of sticky tarpit: %v", authErr)
		}
		if id.Secrets.PasswordToken != "tok-sticky-recovered" || !id.BalanceKnown || id.BalanceDisplay != "$20.01" {
			t.Fatalf("unexpected identity: %+v", id)
		}
		if id.Attempts != 2 {
			t.Fatalf("expected 2 sends (1 sticky hit + 1 fresh TCP recovery), got %d", id.Attempts)
		}
		if got := conn1Hits.Load(); got != 1 {
			t.Fatalf("poisoned Keep-Alive TCP connection was reused %d times (want 1)", got)
		}
		if got := conn2PlusHit.Load(); got != 1 {
			t.Fatalf("expected 1 hit on fresh TCP connection, got %d", got)
		}
		if got := connSeq.Load(); got != 2 {
			t.Fatalf("expected 2 distinct TCP connections, got %d", got)
		}
		if withFactoryWrapper {
			if rotates.Load() != 1 || closes.Load() < 1 {
				t.Fatalf("expected wrapper rotation=1 and close>=1, got rotates=%d closes=%d", rotates.Load(), closes.Load())
			}
		}
	}

	t.Run("raw_store_http_transport", func(t *testing.T) { runCase(t, false) })
	t.Run("uncomparable_rotating_wrapper", func(t *testing.T) { runCase(t, true) })
}

func TestStoreSidecarTransport_NewFreshEdgeRetryTransportRotatesAccountKey(t *testing.T) {
	var (
		mu       sync.Mutex
		seenKeys []string
	)
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/store/http" {
			http.NotFound(w, r)
			return
		}
		var payload struct {
			AccountKey string `json:"account_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		seenKeys = append(seenKeys, payload.AccountKey)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   http.StatusOK,
			"proto":    "HTTP/1.1",
			"headers":  map[string][]string{"Apple-Originating-System": {"MZFinance"}},
			"body_b64": base64.StdEncoding.EncodeToString([]byte("ok")),
		})
	}))
	defer sidecarSrv.Close()

	sc := NewDeviceSidecarClient(sidecarSrv.URL, "0123456789abcdef0123456789abcdef", nil, 5*time.Second)
	rt0 := sc.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{
		AccountKey: "acct-42",
		Timeout:    5 * time.Second,
	})
	rotator0, ok := rt0.(interface{ NewFreshEdgeRetryTransport() http.RoundTripper })
	if !ok {
		t.Fatalf("expected storeSidecarTransport to implement NewFreshEdgeRetryTransport, got %T", rt0)
	}
	rt1 := rotator0.NewFreshEdgeRetryTransport()
	rt2 := rt1.(interface{ NewFreshEdgeRetryTransport() http.RoundTripper }).NewFreshEdgeRetryTransport()
	// A second StoreClient created for the same account must rotate into fresh
	// pool keys that never collide with rt1/rt2 from the previous client.
	rtOther0 := sc.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{
		AccountKey: "acct-42",
		Timeout:    5 * time.Second,
	})
	rtOther1 := rtOther0.(interface{ NewFreshEdgeRetryTransport() http.RoundTripper }).NewFreshEdgeRetryTransport()

	for i, rt := range []http.RoundTripper{rt0, rt1, rt2, rtOther1} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, storeLoginURL, strings.NewReader("x"))
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip %d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	if len(seenKeys) != 4 || seenKeys[0] != "acct-42" {
		t.Fatalf("unexpected seenKeys: %v", seenKeys)
	}
	uniq := make(map[string]struct{}, len(seenKeys))
	for i, key := range seenKeys {
		if i > 0 && !strings.HasPrefix(key, "acct-42-r") {
			t.Fatalf("seenKeys[%d] = %q, want prefix acct-42-r", i, key)
		}
		if _, dup := uniq[key]; dup {
			t.Fatalf("duplicate rotated account_key %q across retries/clients: %v", key, seenKeys)
		}
		uniq[key] = struct{}{}
	}

	// Boundary check: 128-char account_key must stay <= 128 chars after rotation.
	longKey := strings.Repeat("a", 128)
	rtLong := sc.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{AccountKey: longKey})
	rotatedLong := rtLong.(interface{ NewFreshEdgeRetryTransport() http.RoundTripper }).NewFreshEdgeRetryTransport().(*storeSidecarTransport)
	if len(rotatedLong.accountKey) > 128 || !strings.Contains(rotatedLong.accountKey, "-r") || rotatedLong.accountKey == longKey {
		t.Fatalf("unexpected rotated long account_key: len=%d val=%q", len(rotatedLong.accountKey), rotatedLong.accountKey)
	}
}
