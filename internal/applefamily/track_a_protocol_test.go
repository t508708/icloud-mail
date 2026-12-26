package applefamily

import (
	"context"
	"database/sql"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func TestMergeCookieJarsScopeAndReceiptPrecedence(t *testing.T) {
	dst, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	src, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	agreeURL, _ := url.Parse("https://setup.icloud.com/setup/iosbuddy/agree")
	rootURL, _ := url.Parse("https://setup.icloud.com/")
	src.SetCookies(agreeURL, []*http.Cookie{
		{Name: "termsAccepted", Value: "signed-receipt", Path: "/setup/iosbuddy"},
		{Name: "buddyOnly", Value: "scoped-val", Path: "/setup/iosbuddy"},
		{Name: "session", Value: "src-overwrite", Path: "/"},
	})
	// Even if a weaker generic "true" exists at root, the server-issued signed receipt must win.
	src.SetCookies(rootURL, []*http.Cookie{
		{Name: "termsAccepted", Value: "true", Path: "/"},
	})
	dst.SetCookies(rootURL, []*http.Cookie{
		{Name: "session", Value: "keep-me", Path: "/"},
	})

	mergeCookieJars(dst, src, []string{rootURL.String(), agreeURL.String()})

	loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
	sawTerms, sawSession, sawBuddyAtLogin := 0, 0, 0
	for _, cookie := range dst.Cookies(loginURL) {
		switch cookie.Name {
		case "termsAccepted":
			sawTerms++
			if cookie.Value != "signed-receipt" {
				t.Fatalf("terms receipt changed: %q", cookie.Value)
			}
		case "session":
			sawSession++
			if cookie.Value != "keep-me" {
				t.Fatalf("existing dst session overwritten: %q", cookie.Value)
			}
		case "buddyOnly":
			sawBuddyAtLogin++
		}
	}
	if sawTerms != 1 || sawSession != 1 {
		t.Fatalf("expected sawTerms=1 and sawSession=1 at login URL, got sawTerms=%d sawSession=%d", sawTerms, sawSession)
	}
	if sawBuddyAtLogin != 0 {
		t.Fatalf("non-terms path-scoped cookie must not be promoted to root, saw %d at login URL", sawBuddyAtLogin)
	}

	// Regular cookie remains visible under its original path scope.
	buddyPeerURL, _ := url.Parse("https://setup.icloud.com/setup/iosbuddy/next")
	sawBuddyAtScope := 0
	for _, cookie := range dst.Cookies(buddyPeerURL) {
		if cookie.Name == "buddyOnly" && cookie.Value == "scoped-val" {
			sawBuddyAtScope++
		}
	}
	if sawBuddyAtScope != 1 {
		t.Fatalf("expected non-terms cookie to remain scoped under /setup/iosbuddy, saw %d", sawBuddyAtScope)
	}
}

func TestAcceptNativeTermsFallbackWithNilPlanJarForwardsReceiptToDelegates(t *testing.T) {
	svc, repo, _ := newTestDeviceService(t, nil)
	repo.accounts[41] = domain.Account{ID: 41, Email: "fallback@example.com", AppleLoginID: "fallback@example.com"}

	var gotV2Header, gotV2Cookie, gotV2SetupSession string
	var v2Calls atomic.Int32
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/setup/update_account_ui":
			// Simulate PrepareNativeAccountTerms returning no plan and no cookie jar (planJar == nil).
			return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("not found")), Request: r}, nil
		case "/setup/ws/1/getTerms":
			return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		case "/setup/iosbuddy/ui/genericTermsUI":
			xmlBody := `<xmlui><clientInfo agreeUrl="/setup/iosbuddy/agreeTerms"/></xmlui>`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/xml"}}, Body: io.NopCloser(strings.NewReader(xmlBody)), Request: r}, nil
		case "/setup/iosbuddy/agreeTerms":
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Header: http.Header{
					"X-Apple-I-Accepted-Terms": []string{"fallback-header-receipt"},
					"Set-Cookie": []string{
						"termsAccepted=signed-from-iosbuddy; Path=/setup/iosbuddy",
						"ios_setup_sid=setup-scoped-cookie; Path=/setup",
					},
				},
				Body:    io.NopCloser(strings.NewReader("")),
				Request: r,
			}, nil
		case "/setup/iosbuddy/loginDelegates":
			// Force fallback past v1 to LoginDelegatesV2 so receipt header & cookie jar forwarding are exercised.
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		case "/setup/signin/v2/login":
			v2Calls.Add(1)
			gotV2Header = r.Header.Get("X-Apple-I-Accepted-Terms")
			if ck, err := r.Cookie("termsAccepted"); err == nil && ck != nil {
				gotV2Cookie = ck.Value
			}
			if ck, err := r.Cookie("ios_setup_sid"); err == nil && ck != nil {
				gotV2SetupSession = ck.Value
			}
			body := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>dsid</key><string>123456</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>tok-v2</string></dict></dict></dict></dict></dict></plist>`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/plist"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		default:
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unexpected: " + r.URL.Path)), Request: r}, nil
		}
	})

	session := &domain.NativeSessionSecrets{
		AppleID:      "fallback@example.com",
		DSID:         "123456",
		ADSID:        "000123-alt",
		MMEAuthToken: "mme-init",
	}
	res, err := svc.acceptNativeTermsAndActivateDelegates(context.Background(), nativeAccountTermsActivationInput{
		AccountID:            41,
		AppleID:              "fallback@example.com",
		ADSID:                "000123-alt",
		PET:                  "pet-token",
		DeviceID:             "01020304-0506-0708-090a-0b0c0d0e0f10",
		Transport:            transport,
		Headers:              map[string]string{"X-Mme-Device-Id": "01020304-0506-0708-090a-0b0c0d0e0f10"},
		Session:              session,
		AllowGenericFallback: true,
	})
	if err != nil {
		t.Fatalf("acceptNativeTermsAndActivateDelegates failed: %v", err)
	}
	if !res.TermsAccepted || !res.HasTokens || v2Calls.Load() == 0 {
		t.Fatalf("expected fallback terms + v2 login success, got res=%+v v2Calls=%d", res, v2Calls.Load())
	}
	if gotV2Header != "fallback-header-receipt" {
		t.Fatalf("expected LoginDelegatesV2 to receive X-Apple-I-Accepted-Terms, got %q", gotV2Header)
	}
	if gotV2Cookie != "signed-from-iosbuddy" {
		t.Fatalf("expected LoginDelegatesV2 to receive promoted termsAccepted cookie even when planJar was nil, got %q", gotV2Cookie)
	}
	if gotV2SetupSession != "setup-scoped-cookie" {
		t.Fatalf("expected LoginDelegatesV2 to receive Path=/setup session cookie without path narrowing, got %q", gotV2SetupSession)
	}
	if got := res.Tokens.ServiceDataURLs["nativeAccountActivated"]; got != "true" {
		t.Fatalf("expected markTermsClean to set nativeAccountActivated=true, got %q", got)
	}
}

func TestMergeCapturedTermsCookiesPreservesOriginalPathAndDstSessions(t *testing.T) {
	dst, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	rootURL, _ := url.Parse("https://setup.icloud.com/")
	dst.SetCookies(rootURL, []*http.Cookie{
		{Name: "existing_sid", Value: "keep-dst", Path: "/"},
	})

	captured := []applenative.CapturedTermsCookie{
		{
			URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
			Cookie: &http.Cookie{Name: "setup_sid", Value: "v1", Path: "/setup"},
		},
		{
			URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
			Cookie: &http.Cookie{Name: "setup_sid", Value: "v2", Path: "/setup"},
		},
		{
			URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
			Cookie: &http.Cookie{Name: "buddy_only", Value: "narrow", Path: "/setup/iosbuddy"},
		},
		{
			URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
			Cookie: &http.Cookie{Name: "existing_sid", Value: "clobber-attempt", Path: "/setup"},
		},
		{
			URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
			Cookie: &http.Cookie{Name: "termsAccepted", Value: "signed-receipt", Path: "/setup/iosbuddy"},
		},
		{
			URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
			Cookie: &http.Cookie{Name: "termsAccepted", Value: "true", Path: "/"},
		},
	}

	mergeCapturedTermsCookies(dst, captured)

	loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
	got := map[string]string{}
	for _, ck := range dst.Cookies(loginURL) {
		got[ck.Name] = ck.Value
	}
	if got["setup_sid"] != "v2" {
		t.Fatalf("expected Path=/setup cookie visible at /setup/signin/v2/login with latest value v2, got %q", got["setup_sid"])
	}
	if got["existing_sid"] != "keep-dst" {
		t.Fatalf("existing dst session cookie overwritten: %q", got["existing_sid"])
	}
	if got["termsAccepted"] != "signed-receipt" {
		t.Fatalf("expected signed termsAccepted receipt promoted to root, got %q", got["termsAccepted"])
	}
	if _, leaked := got["buddy_only"]; leaked {
		t.Fatalf("Path=/setup/iosbuddy cookie must not leak to /setup/signin/v2/login")
	}
	otherRootURL, _ := url.Parse("https://setup.icloud.com/other/path")
	for _, ck := range dst.Cookies(otherRootURL) {
		if ck.Name == "setup_sid" {
			t.Fatalf("Path=/setup cookie must not leak outside /setup")
		}
	}
}

func TestMergeCapturedTermsCookiesRespectsRevokedTermsCookie(t *testing.T) {
	t.Run("revoked_same_slot_termsAccepted_is_not_promoted", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		captured := []applenative.CapturedTermsCookie{
			{
				URL:    "https://setup.icloud.com/setup/ws/1/repairDone",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "signed-v1", Path: "/setup"},
			},
			{
				URL:    "https://setup.icloud.com/setup/ws/1/repairFollow",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "", Path: "/setup", MaxAge: -1},
			},
		}
		mergeCapturedTermsCookies(dst, captured)
		loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
		for _, ck := range dst.Cookies(loginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") {
				t.Fatalf("revoked termsAccepted cookie must not be promoted, got %q", ck.Value)
			}
		}
	})

	t.Run("revoking_one_path_keeps_other_surviving_slot", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		captured := []applenative.CapturedTermsCookie{
			{
				URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "signed-narrow", Path: "/setup/iosbuddy"},
			},
			{
				URL:    "https://setup.icloud.com/setup/ws/1/repairDone",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "signed-setup", Path: "/setup"},
			},
			{
				URL:    "https://setup.icloud.com/setup/iosbuddy/follow",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "", Path: "/setup/iosbuddy", MaxAge: -1},
			},
		}
		mergeCapturedTermsCookies(dst, captured)
		loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
		got := ""
		for _, ck := range dst.Cookies(loginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") {
				got = ck.Value
			}
		}
		if got != "signed-setup" {
			t.Fatalf("expected surviving /setup termsAccepted receipt, got %q", got)
		}
	})

	t.Run("cross_subdomain_same_domain_attr_revocation_clears_slot", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		setCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=signed-shared; Domain=.icloud.com; Path=/setup"},
		}}).Cookies()
		revokeCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=; Domain=.icloud.com; Path=/setup; Max-Age=0"},
		}}).Cookies()
		captured := []applenative.CapturedTermsCookie{
			{URL: "https://setup.icloud.com/setup/ws/1/repairDone", Cookie: setCookies[0]},
			{URL: "https://p12-setup.icloud.com/setup/ws/1/follow", Cookie: revokeCookies[0]},
		}
		mergeCapturedTermsCookies(dst, captured)
		loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
		for _, ck := range dst.Cookies(loginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") {
				t.Fatalf("cross-subdomain revoked domain cookie must not be promoted, got %q", ck.Value)
			}
		}
	})

	t.Run("same_host_bidirectional_domain_and_hostonly_revocation", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			setHeader string
			revokeHdr string
		}{
			{
				name:      "hostonly_set_then_explicit_host_domain_revoke",
				setHeader: "termsAccepted=signed-hostonly; Path=/setup",
				revokeHdr: "termsAccepted=; Domain=setup.icloud.com; Path=/setup; Max-Age=0",
			},
			{
				name:      "explicit_host_domain_set_then_hostonly_revoke",
				setHeader: "termsAccepted=signed-domain; Domain=setup.icloud.com; Path=/setup",
				revokeHdr: "termsAccepted=; Path=/setup; Max-Age=0",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dst, err := cookiejar.New(nil)
				if err != nil {
					t.Fatal(err)
				}
				setCookies := (&http.Response{Header: http.Header{"Set-Cookie": []string{tc.setHeader}}}).Cookies()
				revokeCookies := (&http.Response{Header: http.Header{"Set-Cookie": []string{tc.revokeHdr}}}).Cookies()
				captured := []applenative.CapturedTermsCookie{
					{URL: "https://setup.icloud.com/setup/ws/1/repairDone", Cookie: setCookies[0]},
					{URL: "https://setup.icloud.com/setup/ws/1/follow", Cookie: revokeCookies[0]},
				}
				mergeCapturedTermsCookies(dst, captured)
				loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
				for _, ck := range dst.Cookies(loginURL) {
					if strings.EqualFold(ck.Name, "termsAccepted") {
						t.Fatalf("%s: revoked termsAccepted must not be promoted, got %q", tc.name, ck.Value)
					}
				}
			})
		}
	})

	t.Run("revocation_clears_preexisting_dst_slot_without_touching_session_cookies", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		preURL, _ := url.Parse("https://setup.icloud.com/setup/update_account_ui")
		dst.SetCookies(preURL, []*http.Cookie{
			{Name: "termsAccepted", Value: "stale-prepared-receipt", Path: "/setup"},
			{Name: "existing_sid", Value: "keep-dst-session", Path: "/"},
		})
		revokeCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=; Domain=setup.icloud.com; Path=/setup; Max-Age=0"},
		}}).Cookies()
		captured := []applenative.CapturedTermsCookie{
			{URL: "https://setup.icloud.com/setup/ws/1/repairDone", Cookie: revokeCookies[0]},
		}
		mergeCapturedTermsCookies(dst, captured)

		loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
		gotSession := ""
		for _, ck := range dst.Cookies(loginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") {
				t.Fatalf("pre-existing dst termsAccepted slot must be cleared on revocation, got %q", ck.Value)
			}
			if ck.Name == "existing_sid" {
				gotSession = ck.Value
			}
		}
		if gotSession != "keep-dst-session" {
			t.Fatalf("expected existing_sid to be preserved, got %q", gotSession)
		}
	})

	t.Run("promotion_replaces_preexisting_dst_subpath_receipt_with_single_cookie_for_all_delegates", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		preURL, _ := url.Parse("https://setup.icloud.com/setup/update_account_ui")
		dst.SetCookies(preURL, []*http.Cookie{
			{Name: "termsAccepted", Value: "stale-setup-receipt", Path: "/setup"},
			{Name: "existing_sid", Value: "keep-dst-session", Path: "/"},
		})
		captured := []applenative.CapturedTermsCookie{
			{
				URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "fresh-iosbuddy-receipt", Path: "/setup/iosbuddy"},
			},
		}
		mergeCapturedTermsCookies(dst, captured)

		for _, raw := range []string{
			"https://setup.icloud.com/setup/signin/v2/login",
			"https://setup.icloud.com/setup/prefpane/loginDelegates",
			"https://setup.icloud.com/setup/iosbuddy/loginDelegates",
		} {
			u, _ := url.Parse(raw)
			termsCount := 0
			termsVal := ""
			gotSession := ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
				if ck.Name == "existing_sid" {
					gotSession = ck.Value
				}
			}
			if termsCount != 1 || termsVal != "fresh-iosbuddy-receipt" {
				t.Fatalf("%s: expected exactly 1 termsAccepted=fresh-iosbuddy-receipt, got count=%d val=%q", raw, termsCount, termsVal)
			}
			if gotSession != "keep-dst-session" {
				t.Fatalf("%s: expected existing_sid preserved, got %q", raw, gotSession)
			}
		}
	})

	t.Run("positive_max_age_overrides_past_expires_while_zero_max_age_respects_expires", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		maxAgeWinsCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=signed-maxage-wins; Path=/setup; Max-Age=3600; Expires=Thu, 01 Jan 1970 00:00:00 GMT"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://setup.icloud.com/setup/ws/1/repairDone", Cookie: maxAgeWinsCookies[0]},
		})
		loginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
		termsCount, termsVal := 0, ""
		for _, ck := range dst.Cookies(loginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") {
				termsCount++
				termsVal = ck.Value
			}
		}
		if termsCount != 1 || termsVal != "signed-maxage-wins" {
			t.Fatalf("expected positive Max-Age to override past Expires, got count=%d val=%q", termsCount, termsVal)
		}

		// Without Max-Age (MaxAge == 0), a past Expires must still revoke the slot.
		expiredCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=signed-expired; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://setup.icloud.com/setup/ws/1/follow", Cookie: expiredCookies[0]},
		})
		for _, ck := range dst.Cookies(loginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") {
				t.Fatalf("expected past Expires with MaxAge==0 to revoke termsAccepted, got %q", ck.Value)
			}
		}
	})

	t.Run("promotion_clears_trailing_slash_subpath_prefix_in_dst_jar", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		preURL, _ := url.Parse("https://setup.icloud.com/setup/update_account_ui")
		dst.SetCookies(preURL, []*http.Cookie{
			{Name: "termsAccepted", Value: "stale-trailing-slash-setup", Path: "/setup/"},
			{Name: "existing_sid", Value: "keep-dst-session", Path: "/"},
		})
		captured := []applenative.CapturedTermsCookie{
			{
				URL:    "https://setup.icloud.com/setup/iosbuddy/agree",
				Cookie: &http.Cookie{Name: "termsAccepted", Value: "fresh-receipt-after-slash", Path: "/setup/iosbuddy"},
			},
		}
		mergeCapturedTermsCookies(dst, captured)

		for _, raw := range []string{
			"https://setup.icloud.com/setup/signin/v2/login",
			"https://setup.icloud.com/setup/prefpane/loginDelegates",
			"https://setup.icloud.com/setup/iosbuddy/loginDelegates",
		} {
			u, _ := url.Parse(raw)
			termsCount, termsVal, gotSession := 0, "", ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
				if ck.Name == "existing_sid" {
					gotSession = ck.Value
				}
			}
			if termsCount != 1 || termsVal != "fresh-receipt-after-slash" {
				t.Fatalf("%s: expected 1 termsAccepted=fresh-receipt-after-slash after clearing /setup/, got count=%d val=%q", raw, termsCount, termsVal)
			}
			if gotSession != "keep-dst-session" {
				t.Fatalf("%s: expected existing_sid preserved, got %q", raw, gotSession)
			}
		}
	})

	t.Run("shared_domain_receipt_from_partition_host_clears_setup_hostonly_stale_receipts_and_respects_strong_guard", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		setupPreURL, _ := url.Parse("https://setup.icloud.com/setup/update_account_ui")
		dst.SetCookies(setupPreURL, []*http.Cookie{
			{Name: "termsAccepted", Value: "stale-setup-hostonly", Path: "/setup"},
			{Name: "termsAccepted", Value: "stale-setup-slash", Path: "/setup/"},
			{Name: "existing_sid", Value: "keep-setup-session", Path: "/"},
		})

		// First: weak generic "true" on .icloud.com from p12-setup must NOT downgrade or clear setup.icloud.com's strong receipt.
		weakShared := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=true; Domain=.icloud.com; Path=/setup"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://p12-setup.icloud.com/setup/ws/1/repairDone", Cookie: weakShared[0]},
		})
		setupLoginURL, _ := url.Parse("https://setup.icloud.com/setup/signin/v2/login")
		foundStaleStrong := false
		for _, ck := range dst.Cookies(setupLoginURL) {
			if strings.EqualFold(ck.Name, "termsAccepted") && ck.Value == "stale-setup-hostonly" {
				foundStaleStrong = true
			}
		}
		if !foundStaleStrong {
			t.Fatalf("weak shared-domain termsAccepted=true must not clear existing strong receipt on setup.icloud.com")
		}

		// Second: strong shared-domain receipt from p12-setup.icloud.com must clear setup.icloud.com host-only slots and yield exactly 1 cookie on all delegate URLs.
		strongShared := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=fresh-shared-p12-receipt; Domain=.icloud.com; Path=/setup"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://p12-setup.icloud.com/setup/ws/1/repairDone", Cookie: strongShared[0]},
		})

		for _, raw := range []string{
			"https://setup.icloud.com/setup/signin/v2/login",
			"https://setup.icloud.com/setup/prefpane/loginDelegates",
			"https://setup.icloud.com/setup/iosbuddy/loginDelegates",
			"https://p12-setup.icloud.com/setup/signin/v2/login",
		} {
			u, _ := url.Parse(raw)
			termsCount, termsVal := 0, ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
			}
			if termsCount != 1 || termsVal != "fresh-shared-p12-receipt" {
				t.Fatalf("%s: expected exactly 1 termsAccepted=fresh-shared-p12-receipt, got count=%d val=%q", raw, termsCount, termsVal)
			}
		}
		gotSession := ""
		for _, ck := range dst.Cookies(setupLoginURL) {
			if ck.Name == "existing_sid" {
				gotSession = ck.Value
			}
		}
		if gotSession != "keep-setup-session" {
			t.Fatalf("expected setup.icloud.com existing_sid preserved, got %q", gotSession)
		}
	})

	t.Run("same_partition_host_shared_then_hostonly_preserves_shared_for_default_delegate_without_duplicates", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		sharedCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=shared-domain-receipt; Domain=.icloud.com; Path=/setup"},
		}}).Cookies()
		hostOnlyCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=p12-hostonly-receipt; Path=/setup/iosbuddy"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://p12-setup.icloud.com/setup/ws/1/repairDone", Cookie: sharedCookies[0]},
			{URL: "https://p12-setup.icloud.com/setup/iosbuddy/agree", Cookie: hostOnlyCookies[0]},
		})

		for _, tc := range []struct {
			raw  string
			want string
		}{
			{"https://setup.icloud.com/setup/signin/v2/login", "shared-domain-receipt"},
			{"https://setup.icloud.com/setup/prefpane/loginDelegates", "shared-domain-receipt"},
			{"https://setup.icloud.com/setup/iosbuddy/loginDelegates", "shared-domain-receipt"},
			{"https://p12-setup.icloud.com/setup/signin/v2/login", "p12-hostonly-receipt"},
		} {
			u, _ := url.Parse(tc.raw)
			termsCount, termsVal := 0, ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
			}
			if termsCount != 1 || termsVal != tc.want {
				t.Fatalf("%s: expected exactly 1 termsAccepted=%q, got count=%d val=%q", tc.raw, tc.want, termsCount, termsVal)
			}
		}
	})

	t.Run("cross_partition_shared_and_hostonly_do_not_clobber_each_other_via_parent_cleanup", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		sharedCookies := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=shared-p12-receipt; Domain=.icloud.com; Path=/setup"},
		}}).Cookies()
		p13HostOnly := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=p13-hostonly-receipt; Path=/setup/iosbuddy"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://p12-setup.icloud.com/setup/ws/1/repairDone", Cookie: sharedCookies[0]},
			{URL: "https://p13-setup.icloud.com/setup/iosbuddy/agree", Cookie: p13HostOnly[0]},
		})

		for _, tc := range []struct {
			raw  string
			want string
		}{
			{"https://setup.icloud.com/setup/signin/v2/login", "shared-p12-receipt"},
			{"https://setup.icloud.com/setup/prefpane/loginDelegates", "shared-p12-receipt"},
			{"https://p12-setup.icloud.com/setup/signin/v2/login", "shared-p12-receipt"},
			{"https://p13-setup.icloud.com/setup/signin/v2/login", "p13-hostonly-receipt"},
		} {
			u, _ := url.Parse(tc.raw)
			termsCount, termsVal := 0, ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
			}
			if termsCount != 1 || termsVal != tc.want {
				t.Fatalf("%s: expected exactly 1 termsAccepted=%q, got count=%d val=%q", tc.raw, tc.want, termsCount, termsVal)
			}
		}
	})

	t.Run("hostonly_update_on_one_host_preserves_preexisting_parent_receipt_for_default_delegate", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		preURL, _ := url.Parse("https://p12-setup.icloud.com/setup/update_account_ui")
		preShared := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=preexisting-shared-strong; Domain=.icloud.com; Path=/"},
		}}).Cookies()
		dst.SetCookies(preURL, preShared)

		p13HostOnly := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=p13-fresh-hostonly; Path=/setup/iosbuddy"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://p13-setup.icloud.com/setup/iosbuddy/agree", Cookie: p13HostOnly[0]},
		})

		for _, tc := range []struct {
			raw  string
			want string
		}{
			{"https://setup.icloud.com/setup/signin/v2/login", "preexisting-shared-strong"},
			{"https://p13-setup.icloud.com/setup/signin/v2/login", "p13-fresh-hostonly"},
		} {
			u, _ := url.Parse(tc.raw)
			termsCount, termsVal := 0, ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
			}
			if termsCount != 1 || termsVal != tc.want {
				t.Fatalf("%s: expected exactly 1 termsAccepted=%q, got count=%d val=%q", tc.raw, tc.want, termsCount, termsVal)
			}
		}
	})

	t.Run("preserved_strong_parent_receipt_restores_even_when_weak_hostonly_remains_on_delegate", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		setupURL, _ := url.Parse("https://setup.icloud.com/setup/update_account_ui")
		dst.SetCookies(setupURL, []*http.Cookie{
			{Name: "termsAccepted", Value: "true", Path: "/setup"},
		})
		preShared := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=preexisting-shared-strong; Domain=.icloud.com; Path=/"},
		}}).Cookies()
		dst.SetCookies(setupURL, preShared)

		p13HostOnly := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=p13-fresh-hostonly; Path=/setup/iosbuddy"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://p13-setup.icloud.com/setup/iosbuddy/agree", Cookie: p13HostOnly[0]},
		})

		for _, tc := range []struct {
			raw  string
			want string
		}{
			{"https://setup.icloud.com/setup/signin/v2/login", "preexisting-shared-strong"},
			{"https://setup.icloud.com/setup/prefpane/loginDelegates", "preexisting-shared-strong"},
			{"https://setup.icloud.com/setup/iosbuddy/loginDelegates", "preexisting-shared-strong"},
			{"https://p13-setup.icloud.com/setup/signin/v2/login", "p13-fresh-hostonly"},
		} {
			u, _ := url.Parse(tc.raw)
			termsCount, termsVal := 0, ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
			}
			if termsCount != 1 || termsVal != tc.want {
				t.Fatalf("%s: expected exactly 1 termsAccepted=%q, got count=%d val=%q", tc.raw, tc.want, termsCount, termsVal)
			}
		}
	})

	t.Run("apex_domain_explicit_domain_cookie_covers_default_delegate_hosts", func(t *testing.T) {
		dst, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		apexShared := (&http.Response{Header: http.Header{
			"Set-Cookie": []string{"termsAccepted=signed-apex-shared; Domain=.icloud.com; Path=/"},
		}}).Cookies()
		mergeCapturedTermsCookies(dst, []applenative.CapturedTermsCookie{
			{URL: "https://icloud.com/setup/ws/1/repairDone", Cookie: apexShared[0]},
		})

		for _, raw := range []string{
			"https://setup.icloud.com/setup/signin/v2/login",
			"https://setup.icloud.com/setup/prefpane/loginDelegates",
			"https://setup.icloud.com/setup/iosbuddy/loginDelegates",
			"https://p12-setup.icloud.com/setup/signin/v2/login",
		} {
			u, _ := url.Parse(raw)
			termsCount, termsVal := 0, ""
			for _, ck := range dst.Cookies(u) {
				if strings.EqualFold(ck.Name, "termsAccepted") {
					termsCount++
					termsVal = ck.Value
				}
			}
			if termsCount != 1 || termsVal != "signed-apex-shared" {
				t.Fatalf("%s: expected apex Domain=.icloud.com receipt to cover delegate host with count=1, got count=%d val=%q", raw, termsCount, termsVal)
			}
		}
	})
}

type fakeSetupStateRepo struct {
	*fakeDeviceRepo
	sessions        map[int64]domain.NativeSession
	progress        map[int64]store.MailSetupProgress
	familySnapshots map[int64]domain.FamilySnapshot
}

func (r *fakeSetupStateRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.sessions[id]
	if !ok {
		return domain.NativeSession{}, sql.ErrNoRows
	}
	return sess, nil
}

func (r *fakeSetupStateRepo) CompareAndSwapNativeSessionForAccount(_ context.Context, expected string, sess domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions[sess.AccountID].SessionCiphertext != expected {
		return store.ErrNativeAccountChanged
	}
	r.sessions[sess.AccountID] = sess
	return nil
}

func (r *fakeSetupStateRepo) SaveNativeSessionForAccount(_ context.Context, sess domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[sess.AccountID] = sess
	return nil
}

func (r *fakeSetupStateRepo) GetFamilySnapshot(_ context.Context, id int64) (domain.FamilySnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if snap, ok := r.familySnapshots[id]; ok {
		return snap, nil
	}
	return domain.FamilySnapshot{}, sql.ErrNoRows
}

type fakeForwardingBackend struct {
	loadCalls       atomic.Int32
	invalidateCalls atomic.Int32
}

func (f *fakeForwardingBackend) GetAccountSession(context.Context, int64) (hmesync.SessionInfo, error) {
	return hmesync.SessionInfo{}, nil
}
func (f *fakeForwardingBackend) StartAccountAuth(context.Context, int64, int64, string, string, apple.Region) (hmesync.AuthResult, error) {
	return hmesync.AuthResult{}, nil
}
func (f *fakeForwardingBackend) LoadForwardingTargets(context.Context, int64) (string, []string, error) {
	f.loadCalls.Add(1)
	return "", nil, nil
}
func (f *fakeForwardingBackend) UpdateAccountForwardTo(context.Context, int64, string) error {
	return nil
}
func (f *fakeForwardingBackend) BeginReachableEmail(context.Context, int64, string, string) (apple.ReachableEmailPending, error) {
	return apple.ReachableEmailPending{}, nil
}
func (f *fakeForwardingBackend) VerifyReachableEmail(context.Context, int64, apple.ReachableEmailPending, string) error {
	return nil
}
func (f *fakeForwardingBackend) InvalidateNativeHMEAvailability(int64) {
	f.invalidateCalls.Add(1)
}

func (r *fakeSetupStateRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, sql.ErrNoRows
}

func (r *fakeSetupStateRepo) GetAppleDeviceListSnapshot(_ context.Context, _ int64) (domain.AppleDeviceListSnapshot, error) {
	return domain.AppleDeviceListSnapshot{}, sql.ErrNoRows
}

func (r *fakeSetupStateRepo) ListFamilyOverview(_ context.Context, _ string, _ string, _ int, _ int) ([]store.FamilyOverviewRow, int, error) {
	return nil, 0, nil
}

func (r *fakeSetupStateRepo) GetHMEForwardingSnapshot(_ context.Context, _ int64, _ string) (store.HMEForwardingSnapshot, error) {
	return store.HMEForwardingSnapshot{}, sql.ErrNoRows
}

func (r *fakeSetupStateRepo) ListAccounts(_ context.Context) ([]domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.Account, 0, len(r.accounts))
	for _, a := range r.accounts {
		out = append(out, a)
	}
	return out, nil
}

func (r *fakeSetupStateRepo) GetMailSetupProgress(_ context.Context, account domain.Account) (store.MailSetupProgress, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.progress[account.ID], nil
}

func (r *fakeSetupStateRepo) BeginMailSetup(context.Context, domain.Account, string, string, ...bool) (bool, error) {
	return true, nil
}

func (r *fakeSetupStateRepo) FinishMailSetup(context.Context, domain.Account, string, string) (bool, error) {
	return true, nil
}

func (r *fakeSetupStateRepo) SetMailForwardIntent(context.Context, domain.Account, string, string) error {
	return nil
}

func (r *fakeSetupStateRepo) FinishMailForwardIntent(context.Context, domain.Account, string, string) (bool, error) {
	return true, nil
}

type fakeHeaderProvider struct{}

func (fakeHeaderProvider) Headers(context.Context, int64, domain.NativeDeviceSecrets, http.RoundTripper) (map[string]string, error) {
	return map[string]string{"X-Apple-I-MD": "md", "X-Apple-I-MD-M": "mdm"}, nil
}

func TestGetICloudMailSetupUnactivatedGuardAndStateRecovery(t *testing.T) {
	if !isStatefulNativeMailSetupKey("nativeAccountActivated") {
		t.Fatal("nativeAccountActivated must be treated as a stateful native mail setup key")
	}

	now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 7)
	}
	cipher, err := secure.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeSetupStateRepo{
		fakeDeviceRepo:  newFakeDeviceRepo(),
		sessions:        make(map[int64]domain.NativeSession),
		progress:        make(map[int64]store.MailSetupProgress),
		familySnapshots: make(map[int64]domain.FamilySnapshot),
	}
	account := domain.Account{
		ID:           52,
		Email:        "unactivated@example.com",
		AppleLoginID: "unactivated@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}
	repo.accounts[52] = account

	deviceSecrets := domain.NativeDeviceSecrets{
		IdentifierB64:   base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
		IdentityVersion: 3,
		SerialNumber:    "C02TEST1JHCC",
	}
	devBox, err := cipher.EncryptNativeDevice(52, deviceSecrets, account.AppleLoginID)
	if err != nil {
		t.Fatal(err)
	}
	repo.devices[52] = domain.NativeDevice{AccountID: 52, DeviceCiphertext: devBox}

	sessionSecrets := domain.NativeSessionSecrets{
		AppleID:      account.AppleLoginID,
		DSID:         "123456",
		ADSID:        "000123-alt",
		MMEAuthToken: "mme-tok",
		GSTokens: map[string]string{
			applenative.TokenFamily: "family-tok",
		},
		ServiceDataURLs: map[string]string{
			"mailAvailable":       "false",
			"nativeMCCGatewayURL": "https://p52-mccgateway.icloud.com",
		},
	}
	sessBox, err := cipher.EncryptNativeSession(52, sessionSecrets, account.AppleLoginID)
	if err != nil {
		t.Fatal(err)
	}
	repo.sessions[52] = domain.NativeSession{
		AccountID:         52,
		AccountEmail:      account.Email,
		AppleID:           account.AppleLoginID,
		Status:            "authenticated",
		SessionCiphertext: sessBox,
	}

	var suggestionsCalls atomic.Int32
	inspectPayload := `{"appleAccountInfo":{"statusCode":4,"primaryEmail":"unactivated@example.com"}}`
	mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/setup/web/activate_email/_") {
			t.Fatalf("must not probe deprecated /setup/web/activate_email/_ endpoint")
		}
		if strings.Contains(r.URL.Path, "emailSuggestions") ||
			strings.Contains(r.URL.Path, "suggestions") {
			suggestionsCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"success":false,"usernameErrorCode":-1,"suggestions":["demo1@icloud.com"]}`)),
				Request:    r,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(inspectPayload)),
			Request:    r,
		}, nil
	})
	svc := &Service{
		repo:    repo,
		cipher:  cipher,
		cfg:     config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.test"}},
		headers: fakeHeaderProvider{},
		now:     func() time.Time { return now },
	}
	tr, err := svc.familyTransport(account)
	if err != nil {
		t.Fatalf("familyTransport failed: %v", err)
	}
	svc.familyTransportMu.Lock()
	svc.familyAppleRTs[tr] = mockRT
	svc.familyTransportMu.Unlock()

	// 1a. Live refresh sees statusCode==4: must stay unactivated, never call EmailSuggestions
	// (including /setup/web/activate_email/_), and clear dirty mailAvailable=false.
	liveState, err := svc.GetICloudMailSetup(context.Background(), 52, true)
	if err != nil {
		t.Fatalf("GetICloudMailSetup(refresh=true) failed: %v", err)
	}
	if liveState.ICloudActivated || !liveState.TermsUpdateNeeded || liveState.Status != "needs_terms" {
		t.Fatalf("expected unactivated needs_terms state, got %+v", liveState)
	}
	if suggestionsCalls.Load() != 0 {
		t.Fatalf("EmailSuggestions must not be called for statusCode=4 unactivated account, got %d calls", suggestionsCalls.Load())
	}

	// 1b. Live refresh sees status=1 with explicit termsUpdateNeeded=false: TermsUpdateNeeded is false,
	// so ONLY the state.ICloudActivated guard prevents EmailSuggestions (/setup/web/activate_email/_) from firing.
	inspectPayload = `{"status":1,"termsUpdateNeeded":false,"appleAccountInfo":{"statusCode":2,"primaryEmail":"unactivated@example.com"}}`
	status1State, err := svc.GetICloudMailSetup(context.Background(), 52, true)
	if err != nil {
		t.Fatalf("status=1 GetICloudMailSetup(refresh=true) failed: %v", err)
	}
	if status1State.ICloudActivated || status1State.TermsUpdateNeeded || status1State.Status != "needs_activation" {
		t.Fatalf("expected status=1 termsUpdateNeeded=false to yield unactivated needs_activation, got %+v", status1State)
	}
	if suggestionsCalls.Load() != 0 {
		t.Fatalf("EmailSuggestions must not be called when status=1 & termsUpdateNeeded=false, got %d calls", suggestionsCalls.Load())
	}

	// 1c. Positive control: status=0, termsUpdateNeeded=false, statusCode=2 (activated, no mailbox)
	// MUST trigger EmailSuggestions via MCCGateway to prove the counter covers the real path.
	inspectPayload = `{"status":0,"termsUpdateNeeded":false,"appleAccountInfo":{"statusCode":2,"primaryEmail":"unactivated@example.com"}}`
	activatedNoMail, err := svc.GetICloudMailSetup(context.Background(), 52, true)
	if err != nil {
		t.Fatalf("activated control GetICloudMailSetup(refresh=true) failed: %v", err)
	}
	if !activatedNoMail.ICloudActivated || activatedNoMail.TermsUpdateNeeded || suggestionsCalls.Load() != 1 {
		t.Fatalf("expected activated control to trigger 1 suggestion lookup, got state=%+v calls=%d", activatedNoMail, suggestionsCalls.Load())
	}

	// Restore unactivated statusCode=4 live refresh to continue cache/recovery assertions.
	inspectPayload = `{"appleAccountInfo":{"statusCode":4,"primaryEmail":"unactivated@example.com"}}`
	if _, err := svc.GetICloudMailSetup(context.Background(), 52, true); err != nil {
		t.Fatalf("restore unactivated state failed: %v", err)
	}
	if suggestionsCalls.Load() != 1 {
		t.Fatalf("second unactivated refresh must not trigger suggestion lookup, got %d", suggestionsCalls.Load())
	}

	// 2. Cached read while still unactivated stays needs_terms.
	cachedUnactivated, err := svc.GetICloudMailSetup(context.Background(), 52, false)
	if err != nil {
		t.Fatalf("GetICloudMailSetup(refresh=false) failed: %v", err)
	}
	if cachedUnactivated.ICloudActivated || !cachedUnactivated.TermsUpdateNeeded || cachedUnactivated.Status != "needs_terms" {
		t.Fatalf("expected cached unactivated state, got %+v", cachedUnactivated)
	}

	// 2b. Stale bridge result (even WITH an explicit mailbox when native has no explicit mail state,
	// AND even when Family Shared Storage is active with missing forwarding snapshot)
	// must not override newer nativeAccountActivated=false / nativeTermsUpdateNeeded=false cache
	// and must not clear nativeHMEUnavailable / nativeHMEUnavailableScope during sync, overlay, or attachHME.
	fwdBackend := &fakeForwardingBackend{}
	svc.SetForwardingBackend(fwdBackend)
	repo.familySnapshots[52] = domain.FamilySnapshot{
		AccountID:            52,
		Member:               true,
		StorageParticipating: true,
		StorageEnabled:       true,
	}
	staleOverlaySess := domain.NativeSessionSecrets{
		AppleID:      account.AppleLoginID,
		DSID:         "123456",
		ADSID:        "000123-alt",
		MMEAuthToken: "mme-tok",
		GSTokens:     map[string]string{applenative.TokenFamily: "family-tok"},
		ServiceDataURLs: map[string]string{
			"nativeTermsUpdateNeeded":   "false",
			"nativeAccountActivated":    "false",
			nativeSetupConfirmedAtKey:   now.Format(time.RFC3339Nano),
			"nativeHMEUnavailable":      "1",
			"nativeHMEUnavailableAt":    now.Format(time.RFC3339),
			"nativeHMEUnavailableScope": "account",
		},
	}
	staleBox, err := cipher.EncryptNativeSession(52, staleOverlaySess, account.AppleLoginID)
	if err != nil {
		t.Fatal(err)
	}
	repo.sessions[52] = domain.NativeSession{
		AccountID:         52,
		AccountEmail:      account.Email,
		AppleID:           account.AppleLoginID,
		Status:            "authenticated",
		SessionCiphertext: staleBox,
	}
	bridgeOut := svc.stateFromBridgeResult(context.Background(), account, ICloudMailSetupState{AccountID: 52, Transport: "bridge"}, hmesync.ICloudMailBridgeResult{
		TermsAccepted:     true,
		TermsUpdateNeeded: false,
		HasICloudMail:     true,
		ICloudEmail:       "legacybox@icloud.com",
		TermsUpdatedAt:    now.Add(-time.Minute),
		MailUpdatedAt:     now.Add(-time.Minute),
		UpdatedAt:         now.Add(-time.Minute),
	})
	if bridgeOut.ICloudActivated || bridgeOut.TermsAccepted || !bridgeOut.TermsUpdateNeeded || bridgeOut.Status != "needs_terms" {
		t.Fatalf("stale bridge result bypassed newer nativeAccountActivated=false cache: %+v", bridgeOut)
	}
	if fwdBackend.loadCalls.Load() == 0 {
		t.Fatalf("expected shared-storage populateHMEForwardingState path to execute during 2b")
	}
	if fwdBackend.invalidateCalls.Load() != 0 {
		t.Fatalf("unactivated 2b path must not invalidate native HME availability, got %d", fwdBackend.invalidateCalls.Load())
	}
	afterBridgeSecrets, err := cipher.DecryptNativeSession(52, repo.sessions[52].SessionCiphertext, account.AppleLoginID)
	if err != nil {
		t.Fatal(err)
	}
	if afterBridgeSecrets.ServiceDataURLs["nativeICloudAlias"] != "legacybox@icloud.com" {
		t.Fatalf("expected allowMail=true branch to persist bridge mailbox, got %+v", afterBridgeSecrets.ServiceDataURLs)
	}
	if afterBridgeSecrets.ServiceDataURLs["nativeHMEUnavailable"] != "1" || afterBridgeSecrets.ServiceDataURLs["nativeHMEUnavailableScope"] != "account" {
		t.Fatalf("stale bridge result with mailbox or shared storage cleared nativeHMEUnavailable despite unactivated native cache: %+v", afterBridgeSecrets.ServiceDataURLs)
	}

	// 2c. Guarded HME invalidation must fail closed on lock acquisition error (canceled ctx)
	// and on session load error (missing session), without calling InvalidateNativeHMEAvailability.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.clearNativeHMEUnavailableFlagIfActivated(canceledCtx, 52)
	svc.clearNativeHMEUnavailableFlagIfActivated(context.Background(), 999999)
	if fwdBackend.invalidateCalls.Load() != 0 {
		t.Fatalf("guarded HME cleanup must fail closed on canceled ctx or session lookup failure, got %d invalidations", fwdBackend.invalidateCalls.Load())
	}
	svc.SetForwardingBackend(nil)
	delete(repo.familySnapshots, 52)

	// 3. Bridge sync confirms terms accepted at the SAME timestamp: nativeAccountActivated must flip to true instead of staying stuck false.
	svc.syncNativeSessionFromBridge(context.Background(), 52, hmesync.ICloudMailBridgeResult{
		TermsAccepted:     true,
		TermsUpdateNeeded: false,
		TermsUpdatedAt:    now,
		UpdatedAt:         now,
	})
	recoveredByBridge, err := svc.GetICloudMailSetup(context.Background(), 52, false)
	if err != nil {
		t.Fatalf("GetICloudMailSetup after bridge sync failed: %v", err)
	}
	if !recoveredByBridge.ICloudActivated || recoveredByBridge.TermsUpdateNeeded || recoveredByBridge.Status != "needs_email_creation" {
		t.Fatalf("bridge sync failed to clear stale nativeAccountActivated=false: %+v", recoveredByBridge)
	}

	// 4. Reset to unactivated, then recover via updateNativeSessionMailAttributesForAccount(clearTermsNeeded=true).
	svc.syncNativeSessionFromBridge(context.Background(), 52, hmesync.ICloudMailBridgeResult{
		TermsAccepted:     false,
		TermsUpdateNeeded: true,
		TermsUpdatedAt:    now.Add(time.Second),
		UpdatedAt:         now.Add(time.Second),
	})
	if err := svc.updateNativeSessionMailAttributesForAccount(context.Background(), account, "freshbox@icloud.com", true, now.Add(time.Second)); err != nil {
		t.Fatalf("updateNativeSessionMailAttributesForAccount failed: %v", err)
	}
	recoveredByAttr, err := svc.GetICloudMailSetup(context.Background(), 52, false)
	if err != nil {
		t.Fatalf("GetICloudMailSetup after mail attr update failed: %v", err)
	}
	if !recoveredByAttr.ICloudActivated || recoveredByAttr.TermsUpdateNeeded || !recoveredByAttr.HasICloudMailbox || recoveredByAttr.ICloudEmail != "freshbox@icloud.com" || recoveredByAttr.Status != "ready" {
		t.Fatalf("updateNativeSessionMailAttributesForAccount failed to clear stale nativeAccountActivated=false: %+v", recoveredByAttr)
	}
}

func TestNativeCachedAccountActivationFalseWinsTermsCache(t *testing.T) {
	activated, known := nativeCachedAccountActivated(map[string]string{
		"nativeTermsUpdateNeeded": "false",
		"nativeAccountActivated":  "false",
	})
	if !known || activated {
		t.Fatalf("cached activation state=%v known=%v", activated, known)
	}
}
