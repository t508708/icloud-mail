package applenative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestICloudMailSetupHeaderSourceFreshOTPPerRequest(t *testing.T) {
	secrets := testNativeSecrets()
	secrets.ServiceDataURLs = map[string]string{
		"nativeMCCGatewayURL": "https://p66-mccgateway.icloud.com",
	}

	staticHeaders := map[string]string{
		"x-apple-i-md":          "stale-otp",
		"X-Apple-I-MD-M":        "stale-mdm",
		"x-apple-i-md-rinfo":    "stale-rinfo",
		"X-Apple-I-MD-LU":       "stale-lu",
		"X-Apple-I-SRL-NO":      "stale-srl",
		"x-apple-i-client-time": "2020-01-01T00:00:00Z",
		"X-Apple-I-TimeZone":    "UTC",
		"x-apple-md":            "stale-short-md",
		"X-Apple-MD-M":          "stale-short-mdm",
		"X-Apple-MD-RINFO":      "stale-short-rinfo",
		"X-Apple-I-Country":     "US",
		"X-MMe-Device-Id":       "static-dev-id",
	}

	var (
		mu         sync.Mutex
		seenOTPs   []string
		shortOTPs  []string
		seenLU     []string
		seenSRL    []string
		seenCty    []string
		seenDev    []string
		redirected bool
	)

	tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
		shortOTPs = append(shortOTPs, r.Header.Get("X-Apple-MD"))
		seenLU = append(seenLU, r.Header.Get("X-Apple-I-MD-LU"))
		seenSRL = append(seenSRL, r.Header.Get("X-Apple-I-SRL-NO"))
		seenCty = append(seenCty, r.Header.Get("X-MMe-Country"))
		seenDev = append(seenDev, r.Header.Get("X-MMe-Device-Id"))
		mu.Unlock()

		switch r.URL.Path {
		case "/setup/get_account_settings":
			if !redirected {
				redirected = true
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://p66-setup.icloud.com/setup/get_account_settings"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
				Request:    r,
			}, nil
		case "/mailacct/v1/web/emailSuggestions":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"suggestions":[{"patternId":"p1","email":"fresh1@icloud.com"}]}`)),
				Request:    r,
			}, nil
		case "/mailacct/v1/web/emailAvailability":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"available":true}`)),
				Request:    r,
			}, nil
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
			return nil, nil
		}
	})

	client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, staticHeaders)
	defer client.Close()

	var mintCount atomic.Int32
	client.SetHeaderSource(func(context.Context) (map[string]string, error) {
		n := mintCount.Add(1)
		return map[string]string{
			"X-Apple-I-MD":          fmt.Sprintf("fresh-otp-%d", n),
			"X-Apple-I-MD-M":        fmt.Sprintf("fresh-mdm-%d", n),
			"X-Apple-I-MD-RINFO":    "17106176",
			"X-Apple-I-Client-Time": "2026-12-25T16:00:00Z",
			"X-Apple-I-Country":     "", // Empty value must be ignored so static non-volatile fallback survives.
		}, nil
	})

	if _, err := client.Inspect(context.Background()); err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if _, err := client.EmailSuggestions(context.Background()); err != nil {
		t.Fatalf("EmailSuggestions failed: %v", err)
	}
	avail, err := client.CheckEmailAvailability(context.Background(), "fresh1@icloud.com")
	if err != nil || !avail {
		t.Fatalf("CheckEmailAvailability failed: avail=%v err=%v", avail, err)
	}

	// 4 total HTTP hops: Inspect (302) -> Inspect (200) -> EmailSuggestions -> CheckEmailAvailability.
	if got := len(seenOTPs); got != 4 {
		t.Fatalf("expected 4 HTTP hops, got %d (%v)", got, seenOTPs)
	}
	unique := make(map[string]struct{}, len(seenOTPs))
	for i, otp := range seenOTPs {
		want := fmt.Sprintf("fresh-otp-%d", i+1)
		if otp != want {
			t.Fatalf("hop %d: X-Apple-I-MD=%q want %q", i, otp, want)
		}
		if shortOTPs[i] != want {
			t.Fatalf("hop %d: X-Apple-MD=%q want %q (stale short alias leaked)", i, shortOTPs[i], want)
		}
		if seenLU[i] != "" {
			t.Fatalf("hop %d: stale X-Apple-I-MD-LU leaked: %q", i, seenLU[i])
		}
		if seenSRL[i] != "" {
			t.Fatalf("hop %d: stale X-Apple-I-SRL-NO leaked: %q", i, seenSRL[i])
		}
		if seenCty[i] != "US" {
			t.Fatalf("hop %d: expected static non-volatile country US, got %q", i, seenCty[i])
		}
		if seenDev[i] != "static-dev-id" {
			t.Fatalf("hop %d: expected static non-volatile device id, got %q", i, seenDev[i])
		}
		unique[otp] = struct{}{}
	}
	if len(unique) != 4 {
		t.Fatalf("OTP replayed across hops: %v", seenOTPs)
	}
}

func TestICloudMailSetupHeaderSourceErrorHandlingPreWriteAndPostWriteRedirect(t *testing.T) {
	errMintFailed := errors.New("ANISETTESOURCE_FAILED")

	t.Run("pre_write_header_error_propagates_without_replaying_stale_otp", func(t *testing.T) {
		secrets := testNativeSecrets()
		secrets.ServiceDataURLs = map[string]string{
			"nativeMCCGatewayURL": "https://p66-mccgateway.icloud.com",
		}
		var httpCalls atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			httpCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, map[string]string{"X-Apple-I-MD": "stale-otp"})
		defer client.Close()
		client.SetHeaderSource(func(context.Context) (map[string]string, error) {
			return nil, errMintFailed
		})

		if _, err := client.Inspect(context.Background()); !errors.Is(err, errMintFailed) {
			t.Fatalf("Inspect expected %v, got %v", errMintFailed, err)
		}
		if _, err := client.ActivateEmail(context.Background(), "alpha123@icloud.com", "p1"); !errors.Is(err, errMintFailed) {
			t.Fatalf("ActivateEmail expected %v, got %v", errMintFailed, err)
		}
		if !client.ActivationFailedBeforeWrite() {
			t.Fatalf("ActivateEmail failure on pre-write header mint must mark ActivationFailedBeforeWrite=true")
		}
		if httpCalls.Load() != 0 {
			t.Fatalf("must not issue HTTP request with stale OTP when headerSource fails, got %d calls", httpCalls.Load())
		}
	})

	t.Run("post_write_303_redirect_header_error_returns_upstream_service_to_force_readback", func(t *testing.T) {
		secrets := testNativeSecrets()
		var hop atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			cur := hop.Add(1)
			if cur == 1 {
				return &http.Response{
					StatusCode: http.StatusSeeOther,
					Header:     http.Header{"Location": {"https://setup.icloud.com/setup/ws/1/confirm"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			t.Fatalf("second hop must not be dispatched when headerSource fails")
			return nil, nil
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, map[string]string{"X-Apple-I-MD": "stale-otp"})
		defer client.Close()

		var mintCalls atomic.Int32
		client.SetHeaderSource(func(context.Context) (map[string]string, error) {
			if mintCalls.Add(1) == 1 {
				return map[string]string{"X-Apple-I-MD": "otp-write-1"}, nil
			}
			return nil, errMintFailed
		})

		postRedirected := false
		_, _, status, _, err := client.doRequestSpec(context.Background(), http.MethodPost, "https://setup.icloud.com/mailacct/v1/web/activateEmail", []byte(`{}`), nativeSetupRequestSpec{
			isWrite:             true,
			postWriteRedirected: &postRedirected,
		})
		if !postRedirected {
			t.Fatalf("expected postWriteRedirected=true after 303 See Other")
		}
		if status != 0 || !errors.Is(err, ErrUpstreamService) {
			t.Fatalf("post-write 303 redirect header failure must return status=0, ErrUpstreamService; got status=%d err=%v", status, err)
		}
		if errors.Is(err, errMintFailed) {
			t.Fatalf("post-write 303 redirect header failure must not masquerade as pre-write mint error: %v", err)
		}
	})
}

func TestICloudMailSetupRateLimitedLoggingAndRetryAfter(t *testing.T) {
	secrets := testNativeSecrets()
	secrets.AppleID = "secret.user@example.com"
	secrets.MMEAuthToken = "super-secret-mme-token"

	var logBuf bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(oldLogger)

	tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Retry-After": {"45"}},
			Body:       io.NopCloser(strings.NewReader("rate limited")),
			Request:    r,
		}, nil
	})
	client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
	defer client.Close()

	_, err := client.Inspect(context.Background())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
	var retry *RetryError
	if !errors.As(err, &retry) || retry.After != 45*time.Second {
		t.Fatalf("expected RetryError(45s), got %#v", err)
	}

	logged := logBuf.String()
	for _, want := range []string{
		"apple_native_mail_setup_rate_limited",
		"endpoint_host=setup.icloud.com",
		"endpoint_path=/setup/get_account_settings",
		"method=POST",
		"http_status=429",
		"retry_after_seconds=45",
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected structured rate-limit log to contain %q, got:\n%s", want, logged)
		}
	}
	for _, forbidden := range []string{"secret.user@example.com", "super-secret-mme-token"} {
		if strings.Contains(logged, forbidden) {
			t.Fatalf("rate-limit log must not contain sensitive value %q:\n%s", forbidden, logged)
		}
	}
}

func TestSanitizeRateLimitEndpointPathRedactsEmailAndDynamicSegments(t *testing.T) {
	cases := map[string]string{
		"/setup/web/check_availability/secret.user@icloud.com":              "/setup/web/check_availability/:email",
		"/setup/web/activate_email/secret.user%40icloud.com":                "/setup/web/activate_email/:email",
		"/mailacct/v1/web/custom/user@example.com/1234567890abcdef12345678": "/mailacct/v1/web/custom/:email/:id",
		"/setup/get_account_settings":                                       "/setup/get_account_settings",
	}
	for in, want := range cases {
		if got := sanitizeRateLimitEndpointPath(in); got != want {
			t.Fatalf("sanitizeRateLimitEndpointPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSetupWebEmailSuggestionsEmptyReturnsBridgeRequired(t *testing.T) {
	t.Run("empty_suggestions_with_usernameErrorCode_minus_one_requires_bridge", func(t *testing.T) {
		secrets := testNativeSecrets()
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			case "/setup/web/activate_email/_":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"passwordErrorCode":0,"success":false,"suggestions":[],"usernameErrorCode":-1}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		sugs, err := client.EmailSuggestions(context.Background())
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired, got sugs=%v err=%v", sugs, err)
		}
	})

	t.Run("empty_suggestions_with_extra_error_text_still_requires_bridge", func(t *testing.T) {
		secrets := testNativeSecrets()
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			case "/setup/web/activate_email/_":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"success":false,"usernameErrorCode":-1,"suggestions":[],"error":"INVALID_REQUEST"}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		sugs, err := client.EmailSuggestions(context.Background())
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired even with extra error text, got sugs=%v err=%v", sugs, err)
		}
	})

	t.Run("non_empty_suggestions_still_parsed_normally", func(t *testing.T) {
		secrets := testNativeSecrets()
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			case "/setup/web/activate_email/_":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"success":false,"usernameErrorCode":-1,"suggestions":["demo1@icloud.com","demo2@icloud.com"]}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		sugs, err := client.EmailSuggestions(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(sugs) != 2 || sugs[0].Email != "demo1@icloud.com" || sugs[1].Email != "demo2@icloud.com" {
			t.Fatalf("unexpected suggestions: %+v", sugs)
		}
	})
}

func TestCheckEmailAvailabilityNeverCallsLegacySetupWebEndpoint(t *testing.T) {
	t.Run("missing_mcc_gateway_returns_bridge_required_without_legacy_post", func(t *testing.T) {
		secrets := testNativeSecrets()
		var legacyCalls atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/setup/web/check_availability") {
				legacyCalls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			if r.URL.Path == "/setup/get_account_settings" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			}
			t.Fatalf("unexpected path: %s", r.URL.Path)
			return nil, nil
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		_, err := client.CheckEmailAvailability(context.Background(), "freshname123@icloud.com")
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired, got %v", err)
		}
		if legacyCalls.Load() != 0 {
			t.Fatalf("must never call legacy /setup/web/check_availability, got %d calls", legacyCalls.Load())
		}
	})

	t.Run("mcc_gateway_403_invalid_request_returns_bridge_required_without_legacy_post", func(t *testing.T) {
		secrets := testNativeSecrets()
		secrets.ServiceDataURLs = map[string]string{
			"nativeMCCGatewayURL": "https://p182-mccgateway.icloud.com",
		}
		var legacyCalls atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/setup/web/check_availability") {
				legacyCalls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			if r.URL.Path == "/mailacct/v1/web/emailAvailability" {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"errorCode":"INVALID_REQUEST_B","errorDescription":"INVALID_REQUEST"}`)),
					Request:    r,
				}, nil
			}
			t.Fatalf("unexpected path: %s", r.URL.Path)
			return nil, nil
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		_, err := client.CheckEmailAvailability(context.Background(), "freshname123@icloud.com")
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired, got %v", err)
		}
		if legacyCalls.Load() != 0 {
			t.Fatalf("must never call legacy /setup/web/check_availability, got %d calls", legacyCalls.Load())
		}
	})
}

func TestActivateEmailNeverCallsLegacySetupWebEndpointAndPreservesPreWrite(t *testing.T) {
	t.Run("missing_mcc_gateway_returns_bridge_required_pre_write", func(t *testing.T) {
		secrets := testNativeSecrets()
		var legacyCalls atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/setup/web/activate_email") {
				legacyCalls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			if r.URL.Path == "/setup/get_account_settings" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			}
			t.Fatalf("unexpected path: %s", r.URL.Path)
			return nil, nil
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		_, err := client.ActivateEmail(context.Background(), "freshname123@icloud.com", "p1")
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired, got %v", err)
		}
		if !client.ActivationFailedBeforeWrite() {
			t.Fatalf("expected ActivationFailedBeforeWrite=true")
		}
		if legacyCalls.Load() != 0 {
			t.Fatalf("must never call legacy /setup/web/activate_email, got %d calls", legacyCalls.Load())
		}
	})

	t.Run("mcc_gateway_403_pre_write_rejection_returns_bridge_required_pre_write", func(t *testing.T) {
		secrets := testNativeSecrets()
		secrets.ServiceDataURLs = map[string]string{
			"nativeMCCGatewayURL": "https://p182-mccgateway.icloud.com",
		}
		var legacyCalls atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/setup/web/activate_email") {
				legacyCalls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			if r.URL.Path == "/mailacct/v1/web/activateEmail" {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"errorCode":"INVALID_REQUEST_B","errorDescription":"INVALID_REQUEST"}`)),
					Request:    r,
				}, nil
			}
			t.Fatalf("unexpected path: %s", r.URL.Path)
			return nil, nil
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		_, err := client.ActivateEmail(context.Background(), "freshname123@icloud.com", "p1")
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired, got %v", err)
		}
		if !client.ActivationFailedBeforeWrite() {
			t.Fatalf("expected ActivationFailedBeforeWrite=true on pre-write 403 rejection")
		}
		if legacyCalls.Load() != 0 {
			t.Fatalf("must never call legacy /setup/web/activate_email, got %d calls", legacyCalls.Load())
		}
	})

	t.Run("mcc_gateway_400_bridge_rejection_preserves_pre_write_and_does_not_mark_unconfirmed", func(t *testing.T) {
		secrets := testNativeSecrets()
		secrets.ServiceDataURLs = map[string]string{
			"nativeMCCGatewayURL": "https://p182-mccgateway.icloud.com",
		}
		var inspectCalls atomic.Int32
		tr := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/mailacct/v1/web/activateEmail":
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"errorCode":"INVALID_REQUEST_B","errorDescription":"INVALID_REQUEST"}`)),
					Request:    r,
				}, nil
			case "/setup/get_account_settings":
				inspectCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})
		client := NewICloudMailSetupClient(tr, 5*time.Second, secrets, nil)
		defer client.Close()

		_, err := client.ActivateEmail(context.Background(), "freshname123@icloud.com", "p1")
		if !errors.Is(err, ErrNativeSetupBridgeRequired) {
			t.Fatalf("expected ErrNativeSetupBridgeRequired on 400 INVALID_REQUEST_B, got %v", err)
		}
		if !client.ActivationFailedBeforeWrite() {
			t.Fatalf("expected ActivationFailedBeforeWrite=true on 400 bridge rejection")
		}
		if inspectCalls.Load() != 0 {
			t.Fatalf("must not fall through to post-write Inspect readback on 400 bridge rejection, got %d calls", inspectCalls.Load())
		}
	})
}
