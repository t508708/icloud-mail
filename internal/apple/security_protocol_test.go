package apple

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPersistentJar_RejectsCrossDomainAndPublicSuffix(t *testing.T) {
	jar, err := NewPersistentJar(nil)
	if err != nil {
		t.Fatalf("NewPersistentJar: %v", err)
	}
	u, _ := url.Parse("https://p01-mailws.icloud.com/wm/message")
	jar.SetCookies(u, []*http.Cookie{
		{Name: "cross_domain", Value: "evil", Domain: "apple.com", Path: "/"},
		{Name: "public_suffix", Value: "evil", Domain: "com", Path: "/"},
		{Name: "public_suffix_cn", Value: "evil", Domain: "com.cn", Path: "/"},
		{Name: "valid_parent", Value: "ok", Domain: "icloud.com", Path: "/"},
		{Name: "valid_host", Value: "hostonly", Path: "/"},
	})
	exported := jar.Export()
	if len(exported) != 2 {
		t.Fatalf("expected 2 exported cookies, got %d: %+v", len(exported), exported)
	}
	for _, c := range exported {
		if c.Name != "valid_parent" && c.Name != "valid_host" {
			t.Fatalf("unexpected exported cookie: %+v", c)
		}
	}
	if _, err := NewPersistentJar([]PersistentCookie{{Name: "bad", Value: "1", Domain: "com", Path: "/", HostOnly: false}}); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("expected ErrInvalidSession importing public suffix cookie, got %v", err)
	}
}

func TestPersistentJar_DeleteClearsBothHostOnlyAndDomainVariants(t *testing.T) {
	jar, err := NewPersistentJar([]PersistentCookie{
		{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "v1", Domain: "icloud.com", Path: "/", HostOnly: false},
		{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "v2", Domain: "www.icloud.com", Path: "/", HostOnly: true},
	})
	if err != nil {
		t.Fatalf("NewPersistentJar: %v", err)
	}
	u, _ := url.Parse("https://www.icloud.com/")
	jar.SetCookies(u, []*http.Cookie{
		{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "", Domain: "icloud.com", Path: "/", MaxAge: -1},
	})
	if got := jar.Export(); len(got) != 0 {
		t.Fatalf("expected both variants cleared after delete, got %+v", got)
	}
	// Also test deleting host-only variant when domain variant on same host exists.
	jar2, err := NewPersistentJar([]PersistentCookie{
		{Name: "sid", Value: "v1", Domain: "apple.com", Path: "/", HostOnly: false},
		{Name: "sid", Value: "v2", Domain: "apple.com", Path: "/", HostOnly: true},
	})
	if err != nil {
		t.Fatalf("NewPersistentJar2: %v", err)
	}
	u2, _ := url.Parse("https://apple.com/")
	jar2.SetCookies(u2, []*http.Cookie{
		{Name: "sid", Value: "", Path: "/", MaxAge: -1},
	})
	if got := jar2.Export(); len(got) != 0 {
		t.Fatalf("expected same-host domain/host-only variants cleared, got %+v", got)
	}
}

func TestComputeSecFetchSiteAndNavigationHeaders(t *testing.T) {
	if got := computeSecFetchSite("https://www.icloud.com", "https://www.icloud.com/setup"); got != "same-origin" {
		t.Fatalf("expected same-origin, got %q", got)
	}
	if got := computeSecFetchSite("https://www-mail.icloud.com", "https://p55-mccgateway.icloud.com/mailacct/v1/web/activateEmail"); got != "same-site" {
		t.Fatalf("expected same-site for icloud subdomains, got %q", got)
	}
	if got := computeSecFetchSite("https://www.icloud.com", "https://idmsa.apple.com/appleauth/auth/authorize/signin"); got != "cross-site" {
		t.Fatalf("expected cross-site between icloud.com and apple.com, got %q", got)
	}
	h := make(http.Header)
	h.Set("Sec-Fetch-Mode", "navigate")
	h.Set("Origin", "https://account.apple.com")
	h.Set("X-Requested-With", "XMLHttpRequest")
	h.Set("Referer", "https://account.apple.com/")
	normalizeSecFetchHeaders(h, "https://idmsa.apple.com/appleauth/auth/authorize/signin")
	if h.Get("Origin") != "" || h.Get("X-Requested-With") != "" {
		t.Fatalf("expected navigate request to strip Origin/X-Requested-With, got %v", h)
	}
	if got := h.Get("Sec-Fetch-Site"); got != "same-site" {
		t.Fatalf("expected same-site for account.apple.com -> idmsa.apple.com, got %q", got)
	}
}

func TestPersonaNormalizationAndIndependentAccountFingerprints(t *testing.T) {
	p := AccountPersona{Language: "zh_cn,zh;q=0.9", Timezone: "Asia/Shanghai"}
	lang, loc := p.locale()
	if lang != "zh-CN" {
		t.Fatalf("expected zh-CN, got %q", lang)
	}
	if loc.String() != "Asia/Shanghai" {
		t.Fatalf("expected embedded tzdata Asia/Shanghai, got %q", loc.String())
	}
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	h1 := make(http.Header)
	h1.Set("X-Apple-I-FD-Client-Info", "{}")
	h2 := make(http.Header)
	h2.Set("X-Apple-I-FD-Client-Info", "{}")
	applyAccountPersonaHeadersWithSeed(h1, p, "alice@example.com", "MacBookPro18,1", now)
	applyAccountPersonaHeadersWithSeed(h2, p, "bob@example.com", "MacBookPro18,1", now)
	var m1, m2 map[string]string
	_ = json.Unmarshal([]byte(h1.Get("X-Apple-I-FD-Client-Info")), &m1)
	_ = json.Unmarshal([]byte(h2.Get("X-Apple-I-FD-Client-Info")), &m2)
	if m1["F"] == "" || m2["F"] == "" || m1["F"] == m2["F"] {
		t.Fatalf("expected distinct non-empty FD fingerprints for different account seeds, got %q vs %q", m1["F"], m2["F"])
	}
}

func TestCrossHostRedirectStripsSensitiveHeaders(t *testing.T) {
	c, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "appleid.apple.com" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://account.apple.com/final"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}
			if r.Header.Get("scnt") != "" || r.Header.Get("X-Apple-Session-Token") != "" || r.Header.Get("Authorization") != "" {
				t.Fatalf("sensitive headers leaked across hosts: %v", r.Header)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	op, err := c.newOperation(&Session{Region: RegionGlobal})
	if err != nil {
		t.Fatalf("newOperation: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://appleid.apple.com/start", nil)
	req.Header.Set("scnt", "secret-scnt")
	req.Header.Set("X-Apple-Session-Token", "secret-token")
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := op.http.Do(req)
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	_ = resp.Body.Close()
}

func TestSignIn_DoesNotRetryDeterministicBadCredentials(t *testing.T) {
	var initCalls int
	c, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "/authorize/signin"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"X-Apple-HC-Bits": {"4"}, "X-Apple-HC-Challenge": {"test-challenge"}},
					Body:       io.NopCloser(strings.NewReader("<html></html>")),
				}, nil
			case strings.Contains(r.URL.Path, "/federate"):
				initCalls++
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-20101","message":"incorrect password"}]}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
				}, nil
			}
		}),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	prev := &Session{
		AppleID:    "user@example.com",
		Region:     RegionGlobal,
		ClientID:   "client-fixed-id",
		TrustToken: "stale-trust",
		Cookies:    []PersistentCookie{{Name: "a", Value: "b", Domain: "apple.com", Path: "/"}},
	}
	_, _, err = c.SignIn(context.Background(), "user@example.com", "wrong-pass", RegionGlobal, prev)
	if err == nil {
		t.Fatalf("expected error on bad credentials")
	}
	if initCalls != 1 {
		t.Fatalf("expected bad credentials (-20101) not to retry, got %d federate calls", initCalls)
	}
}

func TestRequestTransport_IsolatesUnscopedAccountID(t *testing.T) {
	c, err := NewClient(Config{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	tr1, err := c.requestTransport(context.Background())
	if err != nil {
		t.Fatalf("requestTransport 1: %v", err)
	}
	tr2, err := c.requestTransport(context.Background())
	if err != nil {
		t.Fatalf("requestTransport 2: %v", err)
	}
	if tr1 == c.transport || tr2 == c.transport || tr1 == tr2 {
		t.Fatalf("expected accountID<1 requests to use isolated transports, not shared c.transport")
	}
}

func TestCheckAvailabilityAndActivateRejectInvalidResponses(t *testing.T) {
	// 1. Missing all availability fields must return ErrInvalidResponse, not Available=false.
	c1, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"email":"alice@icloud.com"}`)),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	sess := Session{
		Region:          RegionGlobal,
		SetupServiceURL: "https://setup.icloud.com",
		MCCGatewayURL:   "https://p55-mccgateway.icloud.com",
		DSID:            "12345",
	}
	_, _, err = c1.CheckEmailAvailability(context.Background(), sess, "alice@icloud.com")
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("expected ErrInvalidResponse on missing availability fields, got %v", err)
	}

	// 2. ActivateICloudEmail must not replay POST on 307/308 redirect.
	var activateCalls int
	c2, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			activateCalls++
			return &http.Response{
				StatusCode: http.StatusTemporaryRedirect,
				Header:     http.Header{"Location": {"https://p56-mccgateway.icloud.com/mailacct/v1/web/activateEmail"}},
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient2: %v", err)
	}
	_, _, err = c2.ActivateICloudEmail(context.Background(), sess, "alice@icloud.com", "pat1")
	if !errors.Is(err, ErrMailActivationUnconfirmed) {
		t.Fatalf("expected ErrMailActivationUnconfirmed on 307 redirect, got %v", err)
	}
	if activateCalls != 1 {
		t.Fatalf("expected 307 POST redirect not to replay write request, got %d calls", activateCalls)
	}
}

func TestActivateICloudEmailPostRedirectGetReadback(t *testing.T) {
	sess := Session{
		Region:          RegionGlobal,
		SetupServiceURL: "https://setup.icloud.com",
		DSID:            "12345",
		PrimaryEmail:    "alice@example.com",
		Cookies: []PersistentCookie{
			{Name: "X-APPLE-WEBAUTH-LOGIN", Value: "tok", Domain: ".icloud.com", Path: "/"},
		},
	}

	validateOKBody := `{"dsInfo":{"dsid":"12345","primaryEmail":"alice@example.com","iCloudAppleIdAlias":"alice@icloud.com"},"webservices":{"mail":{"status":"active","url":"https://p55-mailws.icloud.com:443"}}}`
	validateInactiveBody := `{"dsInfo":{"dsid":"12345","primaryEmail":"alice@example.com"},"webservices":{"mail":{"status":"inactive","url":"https://p55-mailws.icloud.com:443"}}}`

	t.Run("303_See_Other_on_setup_web_confirms_via_validate_readback", func(t *testing.T) {
		var mccCalls, setupPostCalls, validateCallsAfterPost int
		client, err := NewClient(Config{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/mailacct/v1/web/activateEmail":
					mccCalls++
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{}`)),
					}, nil
				case strings.HasPrefix(r.URL.Path, "/setup/web/activate_email/"):
					setupPostCalls++
					return &http.Response{
						StatusCode: http.StatusSeeOther,
						Header:     http.Header{"Location": {"https://setup.icloud.com/setup/web/validate"}},
						Body:       io.NopCloser(strings.NewReader(`<html><body>Redirecting...</body></html>`)),
					}, nil
				case r.URL.Path == "/setup/ws/1/validate":
					body := validateInactiveBody
					if setupPostCalls > 0 {
						validateCallsAfterPost++
						body = validateOKBody
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
					return nil, nil
				}
			}),
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}

		gotSess, addr, err := client.ActivateICloudEmail(context.Background(), sess, "alice@icloud.com", "")
		if err != nil {
			t.Fatalf("expected PRG 303 activation confirmed via Validate, got err=%v", err)
		}
		if addr != "alice@icloud.com" || !gotSess.HasICloudMail {
			t.Fatalf("unexpected confirmed result: addr=%q hasMail=%v", addr, gotSess.HasICloudMail)
		}
		if mccCalls != 1 || setupPostCalls != 1 {
			t.Fatalf("expected 1 MCC attempt + 1 setup/web POST without replay, got mcc=%d setup=%d", mccCalls, setupPostCalls)
		}
		if validateCallsAfterPost < 1 {
			t.Fatalf("expected post-write Validate readback to be called, got %d", validateCallsAfterPost)
		}
	})

	t.Run("302_Found_on_mcc_activate_confirms_via_validate_readback", func(t *testing.T) {
		var postCalls, validateCallsAfterPost int
		client, err := NewClient(Config{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/mailacct/v1/web/activateEmail":
					postCalls++
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://setup.icloud.com/done"}},
						Body:       io.NopCloser(strings.NewReader(`<html><body>Found</body></html>`)),
					}, nil
				case r.URL.Path == "/setup/ws/1/validate":
					body := validateInactiveBody
					if postCalls > 0 {
						validateCallsAfterPost++
						body = validateOKBody
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
					return nil, nil
				}
			}),
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}

		gotSess, addr, err := client.ActivateICloudEmail(context.Background(), sess, "alice@icloud.com", "pat1")
		if err != nil {
			t.Fatalf("expected PRG 302 activation confirmed via Validate, got err=%v", err)
		}
		if addr != "alice@icloud.com" || !gotSess.HasICloudMail {
			t.Fatalf("unexpected confirmed result: addr=%q hasMail=%v", addr, gotSess.HasICloudMail)
		}
		if postCalls != 1 {
			t.Fatalf("expected exactly 1 POST activation write without replay, got %d", postCalls)
		}
		if validateCallsAfterPost < 1 {
			t.Fatalf("expected post-write Validate readback to be called, got %d", validateCallsAfterPost)
		}
	})

	t.Run("303_unconfirmed_by_validate_returns_ErrMailActivationUnconfirmed", func(t *testing.T) {
		var setupPostCalls, validateCallsAfterPost int
		client, err := NewClient(Config{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/mailacct/v1/web/activateEmail":
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{}`)),
					}, nil
				case strings.HasPrefix(r.URL.Path, "/setup/web/activate_email/"):
					setupPostCalls++
					return &http.Response{
						StatusCode: http.StatusSeeOther,
						Header:     http.Header{"Location": {"https://setup.icloud.com/done"}},
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				case r.URL.Path == "/setup/ws/1/validate":
					if setupPostCalls > 0 {
						validateCallsAfterPost++
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(validateInactiveBody)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
					return nil, nil
				}
			}),
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		_, _, err = client.ActivateICloudEmail(context.Background(), sess, "alice@icloud.com", "")
		if !errors.Is(err, ErrMailActivationUnconfirmed) {
			t.Fatalf("expected ErrMailActivationUnconfirmed when Validate does not confirm activation, got %v", err)
		}
		if setupPostCalls != 1 {
			t.Fatalf("expected exactly 1 setup/web POST call, got %d", setupPostCalls)
		}
		if validateCallsAfterPost < 1 {
			t.Fatalf("expected post-write Validate readback attempts, got %d", validateCallsAfterPost)
		}
	})

	t.Run("308_permanent_redirect_never_replays_and_returns_ErrMailActivationUnconfirmed", func(t *testing.T) {
		var postCalls, validateCallsAfterPost int
		client, err := NewClient(Config{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/mailacct/v1/web/activateEmail":
					postCalls++
					return &http.Response{
						StatusCode: http.StatusPermanentRedirect,
						Header:     http.Header{"Location": {"https://p56-mccgateway.icloud.com/mailacct/v1/web/activateEmail"}},
						Body:       io.NopCloser(strings.NewReader(`{}`)),
					}, nil
				case r.URL.Path == "/setup/ws/1/validate":
					if postCalls > 0 {
						validateCallsAfterPost++
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(validateOKBody)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
					return nil, nil
				}
			}),
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		_, _, err = client.ActivateICloudEmail(context.Background(), sess, "alice@icloud.com", "pat1")
		if !errors.Is(err, ErrMailActivationUnconfirmed) {
			t.Fatalf("expected ErrMailActivationUnconfirmed on 308 redirect, got %v", err)
		}
		if postCalls != 1 || validateCallsAfterPost != 0 {
			t.Fatalf("expected 308 not to replay POST or enter post-write PRG readback: postCalls=%d validateCallsAfterPost=%d", postCalls, validateCallsAfterPost)
		}
	})
}
