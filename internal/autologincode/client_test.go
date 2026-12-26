package autologincode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateURLRejectsPlainHTTPByDefaultAndAllowsOptIn(t *testing.T) {
	t.Setenv("ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP", "")

	if err := ValidateURL("https://codes.example.com/poll?token=abc"); err != nil {
		t.Fatalf("expected https public URL valid, got %v", err)
	}
	for _, raw := range []string{
		"http://codes.example.com/poll",
		"http://127.0.0.1:8080/poll",
		"http://localhost:8080/poll",
		"https://localhost/poll",
		"https://intranet/poll",
		"https://169.254.169.254/latest/meta-data",
		"https://10.0.0.1/poll",
	} {
		if err := ValidateURL(raw); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("ValidateURL(%q) = %v, want ErrInvalidURL", raw, err)
		}
	}

	t.Setenv("ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP", "true")
	if err := ValidateURL("http://127.0.0.1:8080/poll"); err != nil {
		t.Fatalf("expected loopback http allowed when env enabled, got %v", err)
	}
	if err := ValidateURL("http://codes.example.com/poll"); err != nil {
		t.Fatalf("expected http allowed when env enabled, got %v", err)
	}
	// 非 loopback 私网/云元数据即使开启 HTTP 兼容开关仍必须拒绝。
	if err := ValidateURL("http://169.254.169.254/latest/meta-data"); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("expected metadata IP rejected even with insecure HTTP opt-in, got %v", err)
	}
	if err := ValidateURL("http://10.0.0.1/poll"); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("expected private RFC1918 IP rejected even with insecure HTTP opt-in, got %v", err)
	}
}

func TestClientFetchBlocksHTTPSDowngradeRedirectAndSupportsOptInLocalHTTP(t *testing.T) {
	t.Setenv("ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP", "")

	t.Run("opt_in_context_fetches_loopback_http", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"error":0,"data":{"otp":"654987"}}`))
		}))
		defer srv.Close()

		client := NewClient()
		if _, err := client.Fetch(context.Background(), srv.URL); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("default Fetch on plain http = %v, want ErrInvalidURL", err)
		}
		res, err := client.Fetch(WithAllowInsecureHTTP(context.Background()), srv.URL)
		if err != nil || res.Code != "654987" {
			t.Fatalf("opt-in Fetch = (%+v, %v), want code 654987", res, err)
		}
	})

	t.Run("https_redirect_downgrade_to_http_returns_ErrInvalidURL", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://codes.example.com/downgraded")
			w.WriteHeader(http.StatusFound)
		}))
		defer srv.Close()

		// 使用自定义 TLS client（保持禁止自动跟随重定向）直接验证 Fetch 的降级检测逻辑。
		httpClient := srv.Client()
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client := &Client{httpClient: httpClient}
		// 127.0.0.1 TLS 需要 loopback 放行才能通过前置 validateURL，同时请求本身是 https://。
		ctx := WithAllowInsecureHTTP(context.Background())
		if !strings.HasPrefix(srv.URL, "https://") {
			t.Fatalf("expected https test server, got %s", srv.URL)
		}
		if _, err := client.Fetch(ctx, srv.URL); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("https->http redirect = %v, want ErrInvalidURL", err)
		}
	})

	t.Run("plain_http_rejection_includes_clear_guidance_without_leaking_url_secret", func(t *testing.T) {
		rawSecretURL := "http://codes.example.com/poll?token=super-secret-provider-token"
		validateErr := ValidateURL(rawSecretURL)
		if !errors.Is(validateErr, ErrInvalidURL) {
			t.Fatalf("ValidateURL plain http = %v, want ErrInvalidURL", validateErr)
		}
		msg := validateErr.Error()
		if !strings.Contains(msg, "ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP=true") || !strings.Contains(msg, "HTTPS") {
			t.Fatalf("ValidateURL plain http error missing actionable guidance: %q", msg)
		}
		if strings.Contains(msg, "super-secret-provider-token") {
			t.Fatalf("ValidateURL error must not leak URL secret: %q", msg)
		}

		client := NewClient()
		_, fetchErr := client.Fetch(context.Background(), rawSecretURL)
		if !errors.Is(fetchErr, ErrInvalidURL) {
			t.Fatalf("Fetch plain http = %v, want ErrInvalidURL", fetchErr)
		}
		fetchMsg := fetchErr.Error()
		if !strings.Contains(fetchMsg, "ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP=true") || !strings.Contains(fetchMsg, "HTTPS") {
			t.Fatalf("Fetch plain http error missing actionable guidance: %q", fetchMsg)
		}
		if strings.Contains(fetchMsg, "super-secret-provider-token") {
			t.Fatalf("Fetch error must not leak URL secret: %q", fetchMsg)
		}
	})
}
