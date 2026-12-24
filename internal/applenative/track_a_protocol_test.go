package applenative

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
)

func TestNativeAccountUnactivatedStatusRecognizesAllSettingsShapes(t *testing.T) {
	cases := []map[string]any{
		{"appleAccountInfo": map[string]any{"statusCode": 4}},
		{"appleAccountInfo": map[string]any{"statusCode": json.Number("4.0")}},
		{"appleAccountInfo": map[string]any{"statusCode": json.Number("4e0")}},
		{"com.apple.mobileme": map[string]any{"com.apple.Dataclass.Account": map[string]any{"accountStatusCode": json.Number("4")}}},
		{"delegates": map[string]any{"com.apple.mobileme": map[string]any{"com.apple.Dataclass.Account": map[string]any{"accountStatusCode": 4}}}},
		{"settings": map[string]any{"appleAccountInfo": map[string]any{"statusCode": " 4 "}}},
		{"settings": map[string]any{"com.apple.Dataclass.Account": map[string]any{"statusCode": 4}}},
	}
	for _, doc := range cases {
		mobileme := plusMap(plusMap(doc["delegates"])["com.apple.mobileme"])
		if !nativeAccountUnactivatedStatus(doc, mobileme) || !hasValidNativeAccountSettings(doc, nil) {
			t.Fatalf("unactivated settings were not recognized: %#v", doc)
		}
	}
	negativeCases := []map[string]any{
		{"appleAccountInfo": map[string]any{"statusCode": 3}},
		{"appleAccountInfo": map[string]any{"statusCode": 2}},
		{"appleAccountInfo": map[string]any{"statusCode": "4.0"}},
		{"appleAccountInfo": map[string]any{"statusCode": "4e0"}},
		{"appleAccountInfo": map[string]any{"statusCode": json.Number("4.5")}},
		{"com.apple.Dataclass.Mail": map[string]any{"accountStatusCode": 4}},
		{"otherService": map[string]any{"accountStatusCode": 4}},
		{"accountStatusCode": 4},
	}
	for _, doc := range negativeCases {
		if nativeAccountUnactivatedStatus(doc, nil) {
			t.Fatalf("non-account statusCode/accountStatusCode must not be treated as unactivated: %#v", doc)
		}
	}
}

func TestInspectUnactivatedAccountClearsDirtyMailDisabledAndActivatedMarksDisabled(t *testing.T) {
	t.Run("unactivated_status4_heals_dirty_mailAvailable_false", func(t *testing.T) {
		secrets := testNativeSecrets()
		secrets.ServiceDataURLs = map[string]string{
			"mailAvailable": "false",
		}
		client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":4.0,"primaryEmail":"user@example.com"}}`)),
				Request:    r,
			}, nil
		}), 0, secrets, nil)
		defer client.Close()

		status, err := client.Inspect(context.Background())
		if err != nil {
			t.Fatalf("Inspect failed: %v", err)
		}
		if status.AccountActivated || !status.TermsUpdateNeeded || status.MailExplicitlyDisabled {
			t.Fatalf("unexpected unactivated status: %+v", status)
		}
		if got := status.ServiceDataURLs["nativeAccountActivated"]; got != "false" {
			t.Fatalf("expected nativeAccountActivated=false, got %q", got)
		}
		if got := status.ServiceDataURLs["nativeTermsUpdateNeeded"]; got != "true" {
			t.Fatalf("expected nativeTermsUpdateNeeded=true, got %q", got)
		}
		if got := status.ServiceDataURLs["mailAvailable"]; got != "" {
			t.Fatalf("dirty mailAvailable=false should have been cleared for unactivated account, got %q", got)
		}
	})

	t.Run("activated_without_mailbox_marks_mailAvailable_false", func(t *testing.T) {
		secrets := testNativeSecrets()
		client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"primaryEmail":"user@example.com"}}`)),
				Request:    r,
			}, nil
		}), 0, secrets, nil)
		defer client.Close()

		status, err := client.Inspect(context.Background())
		if err != nil {
			t.Fatalf("Inspect failed: %v", err)
		}
		if !status.AccountActivated || status.TermsUpdateNeeded || status.HasICloudMailbox {
			t.Fatalf("unexpected activated status: %+v", status)
		}
		if got := status.ServiceDataURLs["nativeAccountActivated"]; got != "true" {
			t.Fatalf("expected nativeAccountActivated=true, got %q", got)
		}
		if got := status.ServiceDataURLs["mailAvailable"]; got != "false" {
			t.Fatalf("expected activated account without mailbox to mark mailAvailable=false, got %q", got)
		}
	})
}

func TestEnsureTermsAcceptedCookiePreservesExistingPathScopedValue(t *testing.T) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	setupURL, _ := url.Parse("https://setup.icloud.com/setup/prefpane/loginDelegates")
	jar.SetCookies(setupURL, []*http.Cookie{{Name: "termsAccepted", Value: "signed-receipt", Path: "/setup"}})
	req, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com/setup/signin/v2/login", nil)
	ensureTermsAcceptedCookie(jar, req)
	cookies := jar.Cookies(req.URL)
	var cookie *http.Cookie
	for _, candidate := range cookies {
		if candidate.Name == "termsAccepted" {
			cookie = candidate
			break
		}
	}
	if cookie == nil || cookie.Value != "signed-receipt" {
		got := ""
		if cookie != nil {
			got = cookie.Value
		}
		t.Fatalf("path-scoped receipt was overwritten: %q", got)
	}
	missing, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com/setup/signin/v2/login", nil)
	ensureTermsAcceptedCookie(nil, missing)
	cookie, err = missing.Cookie("termsAccepted")
	if err != nil || cookie == nil || cookie.Value != "true" {
		got := ""
		if cookie != nil {
			got = cookie.Value
		}
		t.Fatalf("missing receipt was not added: %q", got)
	}
}

func TestLoginDelegatesPrefpaneSendsAcceptedTermsHeaderAndCookie(t *testing.T) {
	t.Run("preserves_signed_cookie_and_forwards_header", func(t *testing.T) {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		originURL, _ := url.Parse("https://setup.icloud.com/setup/prefpane/loginDelegates")
		jar.SetCookies(originURL, []*http.Cookie{{Name: "termsAccepted", Value: "signed-prefpane", Path: "/setup"}})

		var gotHeader, gotCookie string
		transport := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != delegatePrefpaneLoginPath {
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
			gotHeader = r.Header.Get("X-Apple-I-Accepted-Terms")
			if ck, ckErr := r.Cookie("termsAccepted"); ckErr == nil && ck != nil {
				gotCookie = ck.Value
			}
			body := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>dsid</key><string>123456</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>tok-pref</string></dict></dict></dict></dict></dict></plist>`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/plist"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})
		tokens, err := LoginDelegatesPrefpane(context.Background(), DelegateV2Input{
			Transport:           transport,
			Email:               "user@example.com",
			AltDSID:             "000123-alt",
			PET:                 "pet-token",
			DeviceID:            "01020304-0506-0708-090a-0b0c0d0e0f10",
			TermsAccepted:       true,
			AcceptedTermsHeader: "receipt-prefpane-1",
			CookieJar:           jar,
		})
		if err != nil {
			t.Fatalf("LoginDelegatesPrefpane failed: %v", err)
		}
		if tokens.MMEAuthToken != "tok-pref" {
			t.Fatalf("unexpected token: %+v", tokens)
		}
		if gotHeader != "receipt-prefpane-1" {
			t.Fatalf("expected X-Apple-I-Accepted-Terms header, got %q", gotHeader)
		}
		if gotCookie != "signed-prefpane" {
			t.Fatalf("expected preserved termsAccepted cookie, got %q", gotCookie)
		}
	})

	t.Run("adds_default_termsAccepted_when_missing", func(t *testing.T) {
		var gotCookie string
		transport := trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			if ck, ckErr := r.Cookie("termsAccepted"); ckErr == nil && ck != nil {
				gotCookie = ck.Value
			}
			body := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>dsid</key><string>123456</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>tok-pref2</string></dict></dict></dict></dict></dict></plist>`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/plist"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})
		if _, err := LoginDelegatesPrefpane(context.Background(), DelegateV2Input{
			Transport:     transport,
			Email:         "user@example.com",
			AltDSID:       "000123-alt",
			PET:           "pet-token",
			DeviceID:      "01020304-0506-0708-090a-0b0c0d0e0f10",
			TermsAccepted: true,
		}); err != nil {
			t.Fatalf("LoginDelegatesPrefpane failed: %v", err)
		}
		if gotCookie != "true" {
			t.Fatalf("expected fallback termsAccepted=true cookie, got %q", gotCookie)
		}
	})
}

type trackARedirectTransport func(*http.Request) (*http.Response, error)

func (f trackARedirectTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoRequestSpecKeepsAcceptedTermsAcross303WithoutMutatingClient(t *testing.T) {
	calls := 0
	client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: http.StatusSeeOther, Header: http.Header{
				"Location":                 []string{"/setup/follow"},
				"X-Apple-I-Accepted-Terms": []string{"receipt-1"},
			}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	}), 0, testNativeSecrets(), nil)
	defer client.Close()
	body, header, status, _, err := client.doRequestSpec(context.Background(), http.MethodGet, "https://setup.icloud.com/setup/test", nil, nativeSetupRequestSpec{})
	defer clear(body)
	if err != nil || status != http.StatusOK || header.Get("X-Apple-I-Accepted-Terms") != "receipt-1" {
		t.Fatalf("receipt lost across redirect: status=%d header=%q err=%v", status, header.Get("X-Apple-I-Accepted-Terms"), err)
	}
	if client.AcceptedTermsHeader() != "" {
		t.Fatalf("generic doRequestSpec must not directly publish acceptedTermsHeader, got %q", client.AcceptedTermsHeader())
	}
}

func TestAcceptTermsRepairDoneCapturesWriteReceiptAndBlocksStaleGetTermsHeader(t *testing.T) {
	t.Run("303_write_receipt_and_cookie_published_after_readonly_confirm", func(t *testing.T) {
		client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case nativeGetTermsPath:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":             []string{"application/json"},
						"X-Apple-I-Accepted-Terms": []string{"stale-from-get-terms"},
					},
					Body:    io.NopCloser(strings.NewReader(`{"version":7}`)),
					Request: r,
				}, nil
			case nativeRepairDonePath:
				return &http.Response{
					StatusCode: http.StatusSeeOther,
					Header: http.Header{
						"Location":                 []string{"/setup/ws/1/repairFollow"},
						"X-Apple-I-Accepted-Terms": []string{"write-receipt-303"},
						"Set-Cookie":               []string{"termsAccepted=signed-303; Path=/setup/ws/1"},
					},
					Body:    io.NopCloser(strings.NewReader("")),
					Request: r,
				}, nil
			case "/setup/ws/1/repairFollow":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":             []string{"application/json"},
						"X-Apple-I-Accepted-Terms": []string{"readonly-get-must-not-override"},
					},
					Body:    io.NopCloser(strings.NewReader(`{"success":true}`)),
					Request: r,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			}
		}), 0, testNativeSecrets(), nil)
		defer client.Close()

		if err := client.AcceptTerms(context.Background(), "en-US"); err != nil {
			t.Fatalf("AcceptTerms failed: %v", err)
		}
		if got := client.AcceptedTermsHeader(); got != "write-receipt-303" {
			t.Fatalf("expected write-receipt-303, got %q", got)
		}
		if client.TermsCookieJar() == nil || len(client.TermsCookieURLs()) == 0 {
			t.Fatalf("expected captured repair cookie jar and urls, got jar=%v urls=%v", client.TermsCookieJar(), client.TermsCookieURLs())
		}
		u, _ := url.Parse(client.TermsCookieURLs()[0])
		found := false
		for _, ck := range client.TermsCookieJar().Cookies(u) {
			if ck.Name == "termsAccepted" && ck.Value == "signed-303" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected signed-303 cookie in jar for %s", u)
		}
		if got := client.ServiceDataURLs()["nativeAccountActivated"]; got != "true" {
			t.Fatalf("expected confirmed read-only inspect to set nativeAccountActivated=true, got %q", got)
		}
	})

	t.Run("getTerms_header_never_leaks_when_repairDone_omits_header", func(t *testing.T) {
		client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case nativeGetTermsPath:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":             []string{"application/json"},
						"X-Apple-I-Accepted-Terms": []string{"stale-from-get-terms"},
					},
					Body:    io.NopCloser(strings.NewReader(`{"version":7}`)),
					Request: r,
				}, nil
			case nativeRepairDonePath:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"success":true}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		}), 0, testNativeSecrets(), nil)
		defer client.Close()

		if err := client.AcceptTerms(context.Background(), "en-US"); err != nil {
			t.Fatalf("AcceptTerms failed: %v", err)
		}
		if got := client.AcceptedTermsHeader(); got != "" {
			t.Fatalf("getTerms preparation header must not leak into AcceptedTermsHeader, got %q", got)
		}
		if client.TermsCookieJar() != nil {
			t.Fatalf("expected nil cookie jar when no cookies were set")
		}
	})
}

func TestAcceptTermsIOSBuddyFallbackCapturesAndFailureClearsState(t *testing.T) {
	t.Run("iosbuddy_success_captures_agree_receipt_and_cookie", func(t *testing.T) {
		client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case nativeGetTermsPath:
				return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case "/setup/iosbuddy/ui/genericTermsUI":
				xmlBody := `<xmlui><clientInfo agreeUrl="/setup/iosbuddy/agreeTerms"/></xmlui>`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":             []string{"text/xml"},
						"X-Apple-I-Accepted-Terms": []string{"stale-prep-header"},
						"Set-Cookie":               []string{"buddyStep=1; Path=/setup/iosbuddy"},
					},
					Body:    io.NopCloser(strings.NewReader(xmlBody)),
					Request: r,
				}, nil
			case "/setup/iosbuddy/agreeTerms":
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header: http.Header{
						"X-Apple-I-Accepted-Terms": []string{"buddy-agree-receipt"},
						"Set-Cookie":               []string{"termsAccepted=signed-buddy; Path=/setup/iosbuddy"},
					},
					Body:    io.NopCloser(strings.NewReader("")),
					Request: r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		}), 0, testNativeSecrets(), nil)
		defer client.Close()

		if err := client.AcceptTerms(context.Background(), "en-US"); err != nil {
			t.Fatalf("AcceptTerms iosbuddy failed: %v", err)
		}
		if got := client.AcceptedTermsHeader(); got != "buddy-agree-receipt" {
			t.Fatalf("expected buddy-agree-receipt, got %q", got)
		}
		if client.TermsCookieJar() == nil || len(client.TermsCookieURLs()) == 0 {
			t.Fatalf("expected captured cookie jar and urls")
		}
	})

	t.Run("iosbuddy_midflow_failure_clears_partial_state", func(t *testing.T) {
		client := NewICloudMailSetupClient(trackARedirectTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case nativeGetTermsPath:
				return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case "/setup/iosbuddy/ui/genericTermsUI":
				xmlBody := `<xmlui><clientInfo agreeUrl="/setup/iosbuddy/agreeTerms"/></xmlui>`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type": []string{"text/xml"},
						"Set-Cookie":   []string{"termsAccepted=partial-cookie; Path=/setup/iosbuddy"},
					},
					Body:    io.NopCloser(strings.NewReader(xmlBody)),
					Request: r,
				}, nil
			case "/setup/iosbuddy/agreeTerms":
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"X-Apple-I-Accepted-Terms": []string{"partial-header"}},
					Body:       io.NopCloser(strings.NewReader("fail")),
					Request:    r,
				}, nil
			default:
				// Read-only inspect confirms account is still unactivated.
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":4,"primaryEmail":"user@example.com"}}`)),
					Request:    r,
				}, nil
			}
		}), 0, testNativeSecrets(), nil)
		defer client.Close()

		if err := client.AcceptTerms(context.Background(), "en-US"); err == nil {
			t.Fatal("expected iosbuddy failure to return error")
		}
		if client.AcceptedTermsHeader() != "" || client.TermsCookieJar() != nil || len(client.TermsCookieURLs()) != 0 || len(client.TermsCookies()) != 0 {
			t.Fatalf("failed iosbuddy flow retained partial receipt state: header=%q jar=%v urls=%v cookies=%d", client.AcceptedTermsHeader(), client.TermsCookieJar(), client.TermsCookieURLs(), len(client.TermsCookies()))
		}
	})
}

func TestAcceptTermsFailureClearsCapturedState(t *testing.T) {
	client := NewICloudMailSetupClient(nil, 0, testNativeSecrets(), nil)
	client.acceptedTermsHeader = "stale"
	client.termsCookieURLs = []string{"https://setup.icloud.com/setup"}
	client.termsCookieJar, _ = cookiejar.New(nil)
	client.termsCookies = []CapturedTermsCookie{{URL: "https://setup.icloud.com/setup", Cookie: &http.Cookie{Name: "termsAccepted", Value: "stale"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.AcceptTerms(ctx, "en-US"); err == nil {
		t.Fatal("expected cancelled terms request to fail")
	}
	if client.AcceptedTermsHeader() != "" || client.TermsCookieJar() != nil || len(client.TermsCookieURLs()) != 0 || len(client.TermsCookies()) != 0 {
		t.Fatalf("failed terms flow retained receipt state: header=%q jar=%v urls=%v cookies=%d", client.AcceptedTermsHeader(), client.TermsCookieJar(), client.TermsCookieURLs(), len(client.TermsCookies()))
	}
}
