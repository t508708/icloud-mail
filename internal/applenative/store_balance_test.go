package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

type storeBalanceRoundTripFunc func(*http.Request) (*http.Response, error)

func (f storeBalanceRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func testBalanceStoreIdentity() StoreIdentity {
	return StoreIdentity{
		AppleID:    "user@example.com",
		GUID:       "001122334455",
		StoreFront: "143441-1,29",
		Pod:        "25",
		Currency:   "USD",
		Persona: domain.DevicePersona{
			DeviceID: "DEV-BALANCE-01",
			HardwareProfile: domain.DeviceHardwareProfile{
				OSVersion: "15.3.2",
			},
			Route: domain.ServiceRoute{
				Region:     "US",
				Language:   "en-US",
				Storefront: "143441-1,29",
			},
		},
		Secrets: domain.AppleStoreSecrets{
			DSID:          "100200300",
			PasswordToken: "tok-store-balance",
			Cookies: []domain.AppleStoreCookie{
				{
					Name:   "mz_at0-100200300",
					Value:  "cookie-val-123",
					Domain: ".itunes.apple.com",
					Path:   "/",
				},
			},
		},
	}
}

func makeBalanceBagPlist(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	raw, err := plist.Marshal(fields, plist.XMLFormat)
	if err != nil {
		t.Fatalf("plist.Marshal bag: %v", err)
	}
	return raw
}

func TestStoreClient_ReadAccountBalance_HTMLParsing(t *testing.T) {
	t.Run("real_skeleton_positive_balance_headers_and_appstore_ua", func(t *testing.T) {
		id := testBalanceStoreIdentity()
		bagRaw := makeBalanceBagPlist(t, map[string]any{
			"accountSummary": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/accountSummary",
		})
		summaryHTML := `<!doctype html><html><body>
<section class="account-summary">
  <div id="account-info-section" class="subsection">
    <div class="row">
      <div class="label"><label>Apple Account:</label></div>
      <div class="info"><span>USER@EXAMPLE.COM</span></div>
    </div>
    <div class="row">
      <div class="label"><label aria-label="Balance:"> Balance: </label></div>
      <div class="info"><span>$19.02</span></div>
      <div class="action"><a href="https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/add-funds?from=summary">Add Money</a></div>
    </div>
  </div>
</section></body></html>`

		var gotSummaryReq *http.Request
		var gotSummaryCookie string
		rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/xml"}},
					Body:       io.NopCloser(bytes.NewReader(bagRaw)),
					Request:    r,
				}, nil
			}
			gotSummaryReq = r.Clone(context.Background())
			gotSummaryCookie = r.Header.Get("Cookie")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(summaryHTML)),
				Request:    r,
			}, nil
		})
		c := NewStoreClient(rt, 5*time.Second)
		c.RestoreCookies(id.Secrets.Cookies)

		res, err := c.ReadAccountBalance(context.Background(), id)
		if err != nil {
			t.Fatalf("ReadAccountBalance error = %v", err)
		}
		if !res.Known || res.Display != "$19.02" {
			t.Fatalf("ReadAccountBalance = %+v, want {Display:$19.02 Known:true}", res)
		}
		if gotSummaryReq == nil {
			t.Fatal("accountSummary request was not sent")
		}
		if gotSummaryReq.URL.Host != "p25-buy.itunes.apple.com" {
			t.Fatalf("accountSummary host = %q, want p25-buy.itunes.apple.com", gotSummaryReq.URL.Host)
		}
		ua := gotSummaryReq.Header.Get("User-Agent")
		if !strings.HasPrefix(ua, "AppStore/3.0 ") || strings.Contains(ua, "Configurator") {
			t.Fatalf("User-Agent = %q, want AppStore/3.0 without Configurator", ua)
		}
		if gotSummaryReq.Header.Get("X-Dsid") != id.Secrets.DSID ||
			gotSummaryReq.Header.Get("iCloud-DSID") != id.Secrets.DSID ||
			gotSummaryReq.Header.Get("X-Token") != id.Secrets.PasswordToken ||
			gotSummaryReq.Header.Get("X-Apple-Store-Front") != id.StoreFront {
			t.Fatalf("missing required Store headers: %+v", gotSummaryReq.Header)
		}
		if !strings.Contains(gotSummaryReq.Header.Get("Accept"), "text/html") {
			t.Fatalf("Accept = %q, want text/html", gotSummaryReq.Header.Get("Accept"))
		}
		if !strings.Contains(gotSummaryCookie, "mz_at0-100200300=cookie-val-123") {
			t.Fatalf("Cookie = %q, want restored store cookie", gotSummaryCookie)
		}
	})

	t.Run("explicit_zero_and_multilocale_labels_and_add_funds_row", func(t *testing.T) {
		cases := []struct {
			name     string
			currency string
			front    string
			html     string
			want     string
		}{
			{
				name:     "explicit_zero_usd",
				currency: "USD",
				front:    "143441-1,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$0.00</span></div></div>
				</div>`,
				want: "$0.00",
			},
			{
				name:     "explicit_zero_cny_zh_cn",
				currency: "CNY",
				front:    "143465-19,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="label"><label>Apple 账户：</label></div><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label>余额：</label></div><div class="info"><span>¥0.00</span></div></div>
				</div>`,
				want: "¥0.00",
			},
			{
				name:     "zh_tw_label_and_credit_card_excluded",
				currency: "TWD",
				front:    "143470-19,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label>Credit Card</label></div><div class="info"><span>NT$9999</span></div></div>
					<div class="row"><div class="label"><label>餘額：</label></div><div class="info"><span>NT$320</span></div></div>
				</div>`,
				want: "NT$320",
			},
			{
				name:     "japanese_label",
				currency: "JPY",
				front:    "143462-9,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label aria-label="残高">アカウント残高</label></div><div class="info"><span>¥1,500</span></div></div>
				</div>`,
				want: "¥1,500",
			},
			{
				name:     "korean_label",
				currency: "KRW",
				front:    "143466-13,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label>잔액:</label></div><div class="info"><span>₩5,000</span></div></div>
				</div>`,
				want: "₩5,000",
			},
			{
				name:     "german_label",
				currency: "EUR",
				front:    "143443-4,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label>Guthaben:</label></div><div class="info"><span>€12,50</span></div></div>
				</div>`,
				want: "€12,50",
			},
			{
				name:     "unknown_locale_matched_via_add_funds_link",
				currency: "USD",
				front:    "143441-1,29",
				html: `<div id="account-info-section">
					<div class="row"><div class="info"><span>user@example.com</span></div></div>
					<div class="row"><div class="label"><label>Konto-Kredit:</label></div><div class="info"><span>$7.25</span></div><div class="action"><a href="/wa/add-funds">Top up</a></div></div>
				</div>`,
				want: "$7.25",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := parseAccountSummaryBalanceResponse([]byte(tc.html), "text/html; charset=utf-8", "user@example.com", tc.currency)
				if err != nil {
					t.Fatalf("parseAccountSummaryBalanceResponse err = %v", err)
				}
				if !res.Known || res.Display != tc.want {
					t.Fatalf("got %+v, want {Display:%q Known:true}", res, tc.want)
				}
			})
		}
	})

	t.Run("omitted_balance_row_zero_guards", func(t *testing.T) {
		validZeroHTML := `<section class="account-summary"><div id="account-info-section">
			<div class="row"><div class="label"><label>Apple Account:</label></div><div class="info"><span>user@example.com</span></div></div>
			<div class="row"><div class="action"><a href="https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/add-funds">Add Money</a></div></div>
			<div class="error hidden" aria-hidden="true">Hidden template error</div>
		</div></section>`

		resUSD, err := parseAccountSummaryBalanceResponse([]byte(validZeroHTML), "text/html; charset=utf-8", "user@example.com", "USD")
		if err != nil || !resUSD.Known || resUSD.Display != "$0.00" {
			t.Fatalf("USD omitted zero = %+v, %v; want $0.00", resUSD, err)
		}
		resTWD, err := parseAccountSummaryBalanceResponse([]byte(validZeroHTML), "text/html; charset=utf-8", "user@example.com", "TWD")
		if err != nil || !resTWD.Known || resTWD.Display != "NT$0.00" {
			t.Fatalf("TWD omitted zero = %+v, %v; want NT$0.00", resTWD, err)
		}

		// Currency inferred from StoreFront when id.Currency is empty.
		id := testBalanceStoreIdentity()
		id.Currency = ""
		id.StoreFront = "143470-19,29" // TW -> TWD -> NT$0.00
		rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(validZeroHTML)),
				Request:    r,
			}, nil
		})
		c := NewStoreClient(rt, 5*time.Second)
		inferred, err := c.ReadAccountBalance(context.Background(), id)
		if err != nil || !inferred.Known || inferred.Display != "NT$0.00" {
			t.Fatalf("inferred TWD zero = %+v, %v; want NT$0.00", inferred, err)
		}

		// Guard rejections: must NOT infer zero balance.
		rejectCases := []struct {
			name        string
			contentType string
			html        string
		}{
			{
				name:        "missing_add_funds_link",
				contentType: "text/html",
				html:        `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>`,
			},
			{
				name:        "non_html_content_type",
				contentType: "text/plain",
				html:        validZeroHTML,
			},
			{
				name:        "visible_error_notice",
				contentType: "text/html",
				html:        `<div id="account-info-section"><div class="alert-error">Temporary error</div><div class="row"><div class="info"><span>user@example.com</span></div></div><a href="/add-funds">Add</a></div>`,
			},
			{
				name:        "contains_failureType",
				contentType: "text/html",
				html:        `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div><a href="/add-funds">Add</a><!-- failureType=5008 --></div>`,
			},
			{
				name:        "loading_skeleton_placeholder",
				contentType: "text/html",
				html:        `<div id="account-info-section"><div class="skeleton"></div><div class="row"><div class="info"><span>user@example.com</span></div></div><a href="/add-funds">Add</a></div>`,
			},
			{
				name:        "unparseable_balance_row",
				contentType: "text/html",
				html:        `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>--</span></div><a href="/add-funds">Add</a></div></div>`,
			},
		}
		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := parseAccountSummaryBalanceResponse([]byte(tc.html), tc.contentType, "user@example.com", "USD")
				if err != nil {
					t.Fatalf("unexpected err = %v", err)
				}
				if res.Known {
					t.Fatalf("expected Known=false for %s, got %+v", tc.name, res)
				}
			})
		}
	})

	t.Run("cross_account_login_form_and_shell_rejections", func(t *testing.T) {
		rejectHTMLs := []struct {
			name string
			body string
		}{
			{
				name: "missing_email_row",
				body: `<div id="account-info-section"><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div></div></div>`,
			},
			{
				name: "mismatched_email",
				body: `<div id="account-info-section"><div class="row"><div class="info"><span>other@example.com</span></div></div><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div></div></div>`,
			},
			{
				name: "two_emails_one_mismatched",
				body: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div><div class="row"><div class="info"><span>other@example.com</span></div></div><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div></div></div>`,
			},
			{
				name: "password_input_login_page",
				body: `<form action="/signin"><input type="password" name="pw"/></form><div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div></div></div>`,
			},
			{
				name: "missing_account_info_section",
				body: `<html><body><div>$19.02</div></body></html>`,
			},
			{
				name: "nine_byte_empty_shell",
				body: `<html></html>`,
			},
		}
		for _, tc := range rejectHTMLs {
			t.Run(tc.name, func(t *testing.T) {
				res, err := parseAccountSummaryBalanceResponse([]byte(tc.body), "text/html; charset=utf-8", "user@example.com", "USD")
				if err != nil {
					t.Fatalf("unexpected err = %v", err)
				}
				if res.Known {
					t.Fatalf("case %s must return Known=false, got %+v", tc.name, res)
				}
			})
		}
	})
}

func TestStoreClient_ReadAccountBalance_RoutingRedirectsAndErrors(t *testing.T) {
	validHTML := `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$12.34</span></div></div></div>`

	t.Run("bag_fallback_and_untrusted_bag_url_ignored", func(t *testing.T) {
		id := testBalanceStoreIdentity()
		id.Pod = ""
		bagRaw := makeBalanceBagPlist(t, map[string]any{
			"accountSummary": "https://evil.example/WebObjects/MZFinance.woa/wa/accountSummary",
		})
		var seenHost string
		rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
			}
			seenHost = r.URL.Host
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(validHTML)), Request: r}, nil
		})
		c := NewStoreClient(rt, 5*time.Second)
		res, err := c.ReadAccountBalance(context.Background(), id)
		if err != nil || !res.Known || res.Display != "$12.34" {
			t.Fatalf("got (%+v, %v), want $12.34", res, err)
		}
		if seenHost != "buy.itunes.apple.com" {
			t.Fatalf("fallback host with empty pod = %q, want buy.itunes.apple.com", seenHost)
		}
	})

	t.Run("redirect_to_valid_pod_succeeds", func(t *testing.T) {
		id := testBalanceStoreIdentity()
		var hops []string
		rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			hops = append(hops, r.URL.Host)
			if r.URL.Host == "p25-buy.itunes.apple.com" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/accountSummary"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(validHTML)),
				Request:    r,
			}, nil
		})
		c := NewStoreClient(rt, 5*time.Second)
		res, err := c.ReadAccountBalance(context.Background(), id)
		if err != nil || !res.Known || res.Display != "$12.34" {
			t.Fatalf("redirected read = (%+v, %v), want $12.34", res, err)
		}
		if len(hops) != 2 || hops[1] != "p42-buy.itunes.apple.com" {
			t.Fatalf("redirect hops = %v, want [p25-buy..., p42-buy...]", hops)
		}
	})

	t.Run("redirect_guard_blocks_login_and_non_apple_hosts", func(t *testing.T) {
		cases := []struct {
			name     string
			location string
			wantErr  error
		}{
			{"idmsa_signin", "https://idmsa.apple.com/appleauth/auth/signin", ErrStoreExpired},
			{"authenticate_path", "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate", ErrStoreExpired},
			{"signin_path", "https://finance-app.itunes.apple.com/account/signin", ErrStoreExpired},
			{"non_apple_host", "https://evil.example/WebObjects/MZFinance.woa/wa/accountSummary", ErrStoreRejected},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				id := testBalanceStoreIdentity()
				var nonBagCalls atomic.Int32
				rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "init.itunes.apple.com" {
						return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}
					nonBagCalls.Add(1)
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {tc.location}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				})
				c := NewStoreClient(rt, 5*time.Second)
				_, err := c.ReadAccountBalance(context.Background(), id)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("redirect %s err = %v, want %v", tc.location, err, tc.wantErr)
				}
				if nonBagCalls.Load() != 1 {
					t.Fatalf("redirect must not be followed, got %d requests", nonBagCalls.Load())
				}
			})
		}
	})

	t.Run("http_status_and_plist_error_classification", func(t *testing.T) {
		cases := []struct {
			name        string
			status      int
			contentType string
			headers     http.Header
			body        string
			wantErr     error
		}{
			{"401_expired", http.StatusUnauthorized, "text/html", nil, "", ErrStoreExpired},
			{"403_expired", http.StatusForbidden, "text/html", nil, "", ErrStoreExpired},
			{"421_expired", http.StatusMisdirectedRequest, "text/html", nil, "", ErrStoreExpired},
			{"403_risk_blocked", http.StatusForbidden, "application/json", nil, `{"failureType":"-22421"}`, ErrRiskBlocked},
			{"429_rate_limited", http.StatusTooManyRequests, "text/plain", http.Header{"Retry-After": {"15"}}, "", ErrRateLimited},
			{"503_rate_limited", http.StatusServiceUnavailable, "text/plain", http.Header{"Retry-After": {"30"}}, "", ErrRateLimited},
			{"plist_5008_expired", http.StatusOK, "text/xml", nil, `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string>5008</string></dict></plist>`, ErrStoreExpired},
			{"plist_2002_expired", http.StatusOK, "text/xml", nil, `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string>2002</string></dict></plist>`, ErrStoreExpired},
			{"plist_2034_expired", http.StatusOK, "text/xml", nil, `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string>2034</string></dict></plist>`, ErrStoreExpired},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				id := testBalanceStoreIdentity()
				rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "init.itunes.apple.com" {
						return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}
					h := http.Header{"Content-Type": {tc.contentType}}
					for k, vals := range tc.headers {
						h[k] = vals
					}
					return &http.Response{
						StatusCode: tc.status,
						Header:     h,
						Body:       io.NopCloser(strings.NewReader(tc.body)),
						Request:    r,
					}, nil
				})
				c := NewStoreClient(rt, 5*time.Second)
				_, err := c.ReadAccountBalance(context.Background(), id)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("case %s err = %v, want %v", tc.name, err, tc.wantErr)
				}
			})
		}
	})
}

func TestStoreProtocolFixes_NCSubGiftCardAndPurchase(t *testing.T) {
	t.Run("storeDocumentExpired_includes_5008", func(t *testing.T) {
		if !storeDocumentExpired(map[string]any{"failureType": "5008"}) {
			t.Fatal("storeDocumentExpired must treat failureType 5008 as expired")
		}
	})

	t.Run("changeNCSub_429_and_503_map_to_ErrRateLimited", func(t *testing.T) {
		for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Retry-After": {"20"}},
					Body:       io.NopCloser(strings.NewReader("busy")),
					Request:    r,
				}, nil
			})
			c := NewStoreClient(rt, 5*time.Second)
			err := c.changeNCSub(context.Background(), testBalanceStoreIdentity(), "https://p25-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub?quota=FREE", "FREE")
			if !errors.Is(err, ErrRateLimited) {
				t.Fatalf("changeNCSub status=%d err = %v, want ErrRateLimited", status, err)
			}
			var upstream *StoreUpstreamError
			if !errors.As(err, &upstream) || upstream.HTTPStatus != status {
				t.Fatalf("changeNCSub status=%d expected StoreUpstreamError, got %T (%v)", status, err, err)
			}
		}
	})

	t.Run("PrepareGiftCardRedeem_supports_redeemCodeLanding_and_validates_sap_bag", func(t *testing.T) {
		landingHTML := `<html><body><form id="redeemForm" action="https://finance-app.itunes.apple.com/redeem/submit" method="post"><input id="codeField" name="code"/></form><script>{"accountEmail":"user@example.com","balanceDisplay":"$5.00"}</script></body></html>`

		// 1) Supports redeemCodeLanding when redeemLandingPage is absent, and caches valid SAP bag.
		validBag := makeBalanceBagPlist(t, map[string]any{
			"redeemCodeLanding":   "https://finance-app.itunes.apple.com/redeem/code-landing",
			"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
			"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
			"sign-sap-version":    "200",
		})
		rt1 := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(validBag)), Request: r}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(landingHTML)), Request: r}, nil
		})
		c1 := NewStoreClient(rt1, 5*time.Second)
		prep, err := c1.PrepareGiftCardRedeem(context.Background(), testBalanceStoreIdentity())
		if err != nil {
			t.Fatalf("PrepareGiftCardRedeem with redeemCodeLanding failed: %v", err)
		}
		if prep.LandingURL != "https://finance-app.itunes.apple.com/redeem/code-landing" {
			t.Fatalf("LandingURL = %q", prep.LandingURL)
		}
		if c1.sapBag == nil || c1.sapBag.Version != 200 {
			t.Fatalf("expected valid sapBag cached, got %+v", c1.sapBag)
		}

		// 2) Rejects caching sapBag when sign-sap-version != 200 or authenticateAccount is non-buy host.
		badBags := []map[string]any{
			{
				"redeemCodeLanding":   "https://finance-app.itunes.apple.com/redeem/code-landing",
				"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
				"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
				"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
				"sign-sap-version":    "300",
			},
			{
				"redeemCodeLanding":   "https://finance-app.itunes.apple.com/redeem/code-landing",
				"authenticateAccount": "https://auth.itunes.apple.com/auth/v1/native",
				"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
				"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
				"sign-sap-version":    "200",
			},
		}
		for i, fields := range badBags {
			bagRaw := makeBalanceBagPlist(t, fields)
			rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "init.itunes.apple.com" {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(landingHTML)), Request: r}, nil
			})
			c := NewStoreClient(rt, 5*time.Second)
			if _, err := c.PrepareGiftCardRedeem(context.Background(), testBalanceStoreIdentity()); err != nil {
				t.Fatalf("badBag[%d] PrepareGiftCardRedeem err = %v", i, err)
			}
			if c.sapBag != nil {
				t.Fatalf("badBag[%d] must not cache invalid sapBag: %+v", i, c.sapBag)
			}
		}
	})

	t.Run("SubmitGiftCardRedeem_dual_hooks_order_and_failure_isolation", func(t *testing.T) {
		bagRaw := makeBalanceBagPlist(t, map[string]any{
			"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
			"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
			"sign-sap-version":    "200",
		})
		redeemOK, _ := plist.Marshal(map[string]any{
			"status":         0,
			"currency":       "USD",
			"creditDisplay":  "$25.00",
			"balanceDisplay": "$25.00",
			"appleId":        "user@example.com",
		}, plist.XMLFormat)
		submitURL := "https://finance-app.itunes.apple.com/redeem/submit"

		// Case A: BeforeWrite blocks -> SAP/Anisette/BeforeTransmit/HTTP never called.
		{
			var sapCalls, aniCalls, transmitCalls, httpCalls atomic.Int32
			c := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				httpCalls.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(redeemOK)), Request: r}, nil
			}), 5*time.Second)
			c.BeforeWrite = func(context.Context) error { return errors.New("preflight_blocked") }
			c.BeforeTransmit = func(context.Context) error { transmitCalls.Add(1); return nil }
			c.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
				sapCalls.Add(1)
				return base64.StdEncoding.EncodeToString([]byte("sig")), nil
			}
			c.AnisetteHeaders = func(context.Context) (map[string]string, error) {
				aniCalls.Add(1)
				return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid"}, nil
			}
			if _, err := c.SubmitGiftCardRedeem(context.Background(), testBalanceStoreIdentity(), submitURL, "XABCD1234EFGH567"); err == nil {
				t.Fatal("expected BeforeWrite error")
			}
			if sapCalls.Load() != 0 || aniCalls.Load() != 0 || transmitCalls.Load() != 0 || httpCalls.Load() != 0 {
				t.Fatalf("blocked BeforeWrite called downstream: sap=%d ani=%d transmit=%d http=%d", sapCalls.Load(), aniCalls.Load(), transmitCalls.Load(), httpCalls.Load())
			}
		}

		// Case B: SAP failure does NOT invoke BeforeTransmit or submit HTTP.
		{
			var transmitCalls, submitHTTP atomic.Int32
			c := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "init.itunes.apple.com" {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
				}
				submitHTTP.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(redeemOK)), Request: r}, nil
			}), 5*time.Second)
			c.BeforeTransmit = func(context.Context) error { transmitCalls.Add(1); return nil }
			c.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
				return "", errors.New("sap_down")
			}
			_, err := c.SubmitGiftCardRedeem(context.Background(), testBalanceStoreIdentity(), submitURL, "XABCD1234EFGH567")
			if !errors.Is(err, ErrStoreRedeemUnavailable) {
				t.Fatalf("SAP failure err = %v, want ErrStoreRedeemUnavailable", err)
			}
			if transmitCalls.Load() != 0 || submitHTTP.Load() != 0 {
				t.Fatalf("SAP failure must not invoke BeforeTransmit or submit HTTP: transmit=%d http=%d", transmitCalls.Load(), submitHTTP.Load())
			}
		}

		// Case C: Anisette failure does NOT invoke BeforeTransmit or submit HTTP.
		{
			var transmitCalls, submitHTTP atomic.Int32
			c := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "init.itunes.apple.com" {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
				}
				submitHTTP.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(redeemOK)), Request: r}, nil
			}), 5*time.Second)
			c.BeforeTransmit = func(context.Context) error { transmitCalls.Add(1); return nil }
			c.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
				return base64.StdEncoding.EncodeToString([]byte("sig")), nil
			}
			c.AnisetteHeaders = func(context.Context) (map[string]string, error) {
				return nil, errors.New("anisette_down")
			}
			_, err := c.SubmitGiftCardRedeem(context.Background(), testBalanceStoreIdentity(), submitURL, "XABCD1234EFGH567")
			if !errors.Is(err, ErrStoreRedeemUnavailable) {
				t.Fatalf("Anisette failure err = %v, want ErrStoreRedeemUnavailable", err)
			}
			if transmitCalls.Load() != 0 || submitHTTP.Load() != 0 {
				t.Fatalf("Anisette failure must not invoke BeforeTransmit or submit HTTP: transmit=%d http=%d", transmitCalls.Load(), submitHTTP.Load())
			}
		}

		// Case D: Full happy-path call order: before_write -> bag -> sap -> anisette -> before_transmit -> http.
		{
			var mu sync.Mutex
			var events []string
			record := func(e string) {
				mu.Lock()
				events = append(events, e)
				mu.Unlock()
			}
			c := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "init.itunes.apple.com" {
					record("bag")
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
				}
				record("http")
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/x-apple-plist"}}, Body: io.NopCloser(bytes.NewReader(redeemOK)), Request: r}, nil
			}), 5*time.Second)
			c.BeforeWrite = func(context.Context) error { record("before_write"); return nil }
			c.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
				record("sap")
				return base64.StdEncoding.EncodeToString([]byte("sig")), nil
			}
			c.AnisetteHeaders = func(context.Context) (map[string]string, error) {
				record("anisette")
				return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid"}, nil
			}
			c.BeforeTransmit = func(context.Context) error { record("before_transmit"); return nil }
			res, err := c.SubmitGiftCardRedeem(context.Background(), testBalanceStoreIdentity(), submitURL, "XABCD1234EFGH567")
			if err != nil || res.Outcome != "completed" {
				t.Fatalf("SubmitGiftCardRedeem = (%+v, %v), want completed", res, err)
			}
			gotOrder := strings.Join(events, ",")
			wantOrder := "before_write,bag,sap,anisette,before_transmit,http"
			if gotOrder != wantOrder {
				t.Fatalf("call order = %q, want %q", gotOrder, wantOrder)
			}
		}
	})

	t.Run("buyProduct_dual_hooks_creditDisplay_capture_and_cancellation_pod_routing", func(t *testing.T) {
		bagRaw := makeBalanceBagPlist(t, map[string]any{
			"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
			"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
			"sign-sap-version":    "200",
		})
		buyOK, _ := plist.Marshal(map[string]any{
			"status":        0,
			"jingleDocType": "purchaseSuccess",
			"creditDisplay": "$16.03",
		}, plist.XMLFormat)

		// 1) Order + creditDisplay snapshot capture.
		var events []string
		c := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				events = append(events, "bag")
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
			}
			events = append(events, "http")
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/x-apple-plist"}}, Body: io.NopCloser(bytes.NewReader(buyOK)), Request: r}, nil
		}), 5*time.Second)
		c.BeforeWrite = func(context.Context) error { events = append(events, "before_write"); return nil }
		c.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			events = append(events, "anisette")
			return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid"}, nil
		}
		c.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			events = append(events, "sap")
			return base64.StdEncoding.EncodeToString([]byte("sig")), nil
		}
		c.BeforeTransmit = func(context.Context) error { events = append(events, "before_transmit"); return nil }

		_, err := c.buyProduct(context.Background(), testBalanceStoreIdentity(), url.Values{"offerName": {"50GB"}, "salableAdamId": {"6449562876"}}, false)
		if err != nil {
			t.Fatalf("buyProduct err = %v", err)
		}
		if got, want := strings.Join(events, ","), "before_write,anisette,bag,sap,before_transmit,http"; got != want {
			t.Fatalf("buyProduct order = %q, want %q", got, want)
		}
		balDisp, balKnown, balObs := c.BalanceSnapshot()
		if !balKnown || balDisp != "$16.03" || balObs.IsZero() {
			t.Fatalf("buyProduct BalanceSnapshot = (%q, %v, %v), want ($16.03, true, non-zero)", balDisp, balKnown, balObs)
		}

		// 2) SAP failure prevents BeforeTransmit and HTTP.
		var transmitCalls, buyHTTP atomic.Int32
		c2 := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagRaw)), Request: r}, nil
			}
			buyHTTP.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(buyOK)), Request: r}, nil
		}), 5*time.Second)
		c2.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) { return "", errors.New("sap_err") }
		c2.BeforeTransmit = func(context.Context) error { transmitCalls.Add(1); return nil }
		if _, err := c2.buyProduct(context.Background(), testBalanceStoreIdentity(), url.Values{"offerName": {"50GB"}}, false); err == nil {
			t.Fatal("expected SAP error")
		}
		if transmitCalls.Load() != 0 || buyHTTP.Load() != 0 {
			t.Fatalf("SAP failure must not invoke BeforeTransmit or HTTP: transmit=%d http=%d", transmitCalls.Load(), buyHTTP.Load())
		}

		// 3) Cancellation routes to pod host p25-buy.itunes.apple.com.
		var cancelHost string
		c3 := NewStoreClient(storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			cancelHost = r.URL.Host
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/x-apple-plist"}}, Body: io.NopCloser(bytes.NewReader(buyOK)), Request: r}, nil
		}), 5*time.Second)
		if _, err := c3.buyProduct(context.Background(), testBalanceStoreIdentity(), url.Values{"subscriptionId": {"12345"}, "cancelSubscription": {"true"}}, true); err != nil {
			t.Fatalf("cancellation buyProduct err = %v", err)
		}
		if cancelHost != "p25-buy.itunes.apple.com" {
			t.Fatalf("cancellation host = %q, want p25-buy.itunes.apple.com", cancelHost)
		}
	})
}

func TestParseAccountSummaryBalanceResponse_LiveAppleAccountSubsectionAndDSID(t *testing.T) {
	t.Run("live_us_balance_in_apple_id_account_subsection_ignores_purchase_history", func(t *testing.T) {
		liveUSHTML := `<!doctype html><html><body>
<section class="account-summary">
  <div id="account-info-section" class="subsection">
    <div class="row">
      <div class="label"><label>Apple Account:</label></div>
      <div class="info"><span>user@example.com</span></div>
    </div>
  </div>
  <div id="purchase-history-section" class="subsection">
    <div class="row">
      <div class="label"><label>Balance:</label></div>
      <div class="info"><span>$9.99</span></div>
    </div>
  </div>
  <div id="apple-id-account" class="subsection">
    <div class="row">
      <div class="label"><label aria-label="Balance:">Balance:</label></div>
      <div class="info"><span>$19.02</span></div>
      <div class="action"><a href="https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/add-funds?from=summary">Add Money</a></div>
    </div>
  </div>
</section>
<script>var pageMetricsUrl = "https://xp.apple.com/report/2/its_account_summary?dsid=100200300&cc=us";</script>
</body></html>`

		res, err := parseAccountSummaryBalanceResponseWithDSID([]byte(liveUSHTML), "text/html; charset=utf-8", "user@example.com", "100200300", "USD")
		if err != nil {
			t.Fatalf("parse err = %v", err)
		}
		if !res.Known || res.Display != "$19.02" {
			t.Fatalf("got %+v, want {Display:$19.02 Known:true}", res)
		}
	})

	t.Run("live_cn_zero_balance_prompt_with_login_alias_verified_by_dsid", func(t *testing.T) {
		liveCNZeroHTML := `<!doctype html><html><body>
<section class="account-summary">
  <div id="account-info-section" class="subsection">
    <div class="row">
      <div class="label"><label>Apple 账户：</label></div>
      <div class="info"><span>primary-owner@example.org</span></div>
    </div>
  </div>
  <div id="apple-id-account" class="subsection">
    <div class="row">
      <div class="label"></div>
      <div class="info"><span>为 Apple ID 快速充` + "\u2060" + `值</span></div>
      <div class="action"><a href="https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/add-funds">充值</a></div>
    </div>
  </div>
</section>
<script>window.pageMetricsUrl = "https://xp.apple.com/report/2/its_account_summary?foo=1&amp;dsid=100200300&amp;cc=cn";</script>
</body></html>`

		res, err := parseAccountSummaryBalanceResponseWithDSID([]byte(liveCNZeroHTML), "text/html; charset=utf-8", "login-alias@icloud.com", "100200300", "CNY")
		if err != nil {
			t.Fatalf("parse err = %v", err)
		}
		if !res.Known || res.Display != "¥0.00" {
			t.Fatalf("got %+v, want {Display:¥0.00 Known:true}", res)
		}
	})

	t.Run("read_account_balance_passes_dsid_for_alias_account", func(t *testing.T) {
		id := testBalanceStoreIdentity()
		id.AppleID = "alias-login@icloud.com"
		id.Currency = "CNY"
		id.StoreFront = "143465-19,29"
		liveCNHTML := `<!doctype html><html><body>
<div id="account-info-section"><div class="row"><div class="info"><span>primary@example.org</span></div></div></div>
<div id="apple-id-account"><div class="row"><div class="label"></div><div class="info"><span>为 Apple ID 快速充值</span></div><div class="action"><a href="/wa/add-funds">充值</a></div></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>
</body></html>`
		rt := storeBalanceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "init.itunes.apple.com" {
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(liveCNHTML)),
				Request:    r,
			}, nil
		})
		c := NewStoreClient(rt, 5*time.Second)
		res, err := c.ReadAccountBalance(context.Background(), id)
		if err != nil {
			t.Fatalf("ReadAccountBalance err = %v", err)
		}
		if !res.Known || res.Display != "¥0.00" {
			t.Fatalf("ReadAccountBalance = %+v, want {Display:¥0.00 Known:true}", res)
		}
	})

	t.Run("strict_guards_reject_mismatched_dsid_unknown_sections_and_unparseable_rows", func(t *testing.T) {
		rejectCases := []struct {
			name string
			html string
		}{
			{
				name: "mismatched_dsid_even_when_email_matches",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account"><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div><a href="/wa/add-funds">Add</a></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=999888777";</script>`,
			},
			{
				name: "outside_unknown_wallet_section_add_funds_never_inferred_zero",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="wallet-v2"><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$88.00</span></div><a href="/wa/add-funds">Add Money</a></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>`,
			},
			{
				name: "add_funds_in_non_row_wrapper_inside_apple_id_account_never_inferred_zero",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account"><div class="balance-card"><span>$19.02</span><a href="/wa/add-funds">Add Money</a></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>`,
			},
			{
				name: "add_funds_row_with_unknown_locale_label_never_inferred_zero",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account"><div class="row"><div class="label"><span>الرصيد:</span></div><div class="info"><span>N/A</span></div><a href="/wa/add-funds">Add</a></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>`,
			},
			{
				name: "add_funds_row_with_unrecognized_digit_text_never_inferred_zero",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account"><div class="row"><div class="label"></div><div class="info"><span>19.02 USD credits</span></div><a href="/wa/add-funds">Add</a></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>`,
			},
			{
				name: "add_funds_row_with_renamed_value_wrapper_containing_digit_never_inferred_zero",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account"><div class="row"><div class="label"></div><div class="value"><span>$19.02</span></div><a href="/wa/add-funds">Add</a></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>`,
			},
			{
				name: "purchase_history_amount_not_extracted_when_no_balance_row_exists",
				html: `<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="purchase-history-section"><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$9.99</span></div></div></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>`,
			},
		}

		for _, tc := range rejectCases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := parseAccountSummaryBalanceResponseWithDSID([]byte(tc.html), "text/html; charset=utf-8", "user@example.com", "100200300", "USD")
				if err != nil {
					t.Fatalf("unexpected err = %v", err)
				}
				if res.Known {
					t.Fatalf("case %s must return Known=false, got %+v", tc.name, res)
				}
			})
		}
	})

	t.Run("hidden_stale_balance_rows_and_hidden_containers_are_ignored", func(t *testing.T) {
		hiddenStaleBeforeVisible := `<!doctype html><html><body>
<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account">
  <div class="row hidden"><div class="label"><label>Balance:</label></div><div class="info"><span>$0.00</span></div><a href="/wa/add-funds">Add</a></div>
  <div style="display:none"><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$1.00</span></div><a href="/wa/add-funds">Add</a></div></div>
  <div class="row" aria-hidden="true"><div class="label"><label>Balance:</label></div><div class="info"><span>$2.00</span></div><a href="/wa/add-funds">Add</a></div>
  <div class="row">
    <div class="label"><label>Balance:</label></div>
    <div class="info"><span class="hidden">$0.00</span><span>$19.02</span></div>
    <a href="/wa/add-funds">Add Money</a>
  </div>
</div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>
</body></html>`

		res, err := parseAccountSummaryBalanceResponseWithDSID([]byte(hiddenStaleBeforeVisible), "text/html; charset=utf-8", "user@example.com", "100200300", "USD")
		if err != nil {
			t.Fatalf("parse err = %v", err)
		}
		if !res.Known || res.Display != "$19.02" {
			t.Fatalf("hidden stale rows must be skipped; got %+v, want $19.02", res)
		}

		// Hidden legacy modal with stale amount & add-funds must not break visible zero prompt.
		hiddenModalWithVisibleZero := `<!doctype html><html><body>
<div id="account-info-section"><div class="row"><div class="info"><span>primary@example.org</span></div></div></div>
<div id="apple-id-account">
  <div hidden><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>¥99.00</span></div><a href="/wa/add-funds">充值</a></div></div>
  <div class="row"><div class="label"></div><div class="info"><span>为 Apple ID 快速充值</span></div><a href="/wa/add-funds">充值</a></div>
</div>
<div class="modal d-none"><a href="/wa/add-funds">hidden modal add</a></div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>
</body></html>`

		resZero, err := parseAccountSummaryBalanceResponseWithDSID([]byte(hiddenModalWithVisibleZero), "text/html; charset=utf-8", "alias@icloud.com", "100200300", "CNY")
		if err != nil {
			t.Fatalf("parse zero err = %v", err)
		}
		if !resZero.Known || resZero.Display != "¥0.00" {
			t.Fatalf("hidden modal must not pollute visible zero prompt; got %+v, want ¥0.00", resZero)
		}

		// CSS whitespace variants (newline/tab) in inline style must also hide stale rows.
		cssWhitespaceHidden := `<!doctype html><html><body>
<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account">
  <div class="row" style="display:` + "\n" + `none"><div class="label"><label>Balance:</label></div><div class="info"><span>$0.00</span></div><a href="/wa/add-funds">Add</a></div>
  <div class="row" style="visibility:` + "\t" + `hidden"><div class="label"><label>Balance:</label></div><div class="info"><span>$3.00</span></div><a href="/wa/add-funds">Add</a></div>
  <div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div><a href="/wa/add-funds">Add</a></div>
</div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>
</body></html>`
		resCSS, err := parseAccountSummaryBalanceResponseWithDSID([]byte(cssWhitespaceHidden), "text/html; charset=utf-8", "user@example.com", "100200300", "USD")
		if err != nil || !resCSS.Known || resCSS.Display != "$19.02" {
			t.Fatalf("CSS whitespace hidden rows must be ignored; got (%+v, %v), want $19.02", resCSS, err)
		}

		// Hidden <label>Balance:</label> on a non-balance amount row must NOT become fallbackBalance.
		hiddenLabelNonBalance := `<!doctype html><html><body>
<div id="account-info-section"><div class="row"><div class="info"><span>user@example.com</span></div></div></div>
<div id="apple-id-account">
  <div class="row"><div class="label"><label class="hidden">Balance:</label><label>Monthly Plan:</label></div><div class="info"><span>$9.99</span></div></div>
</div>
<script>var pageMetricsUrl = "https://xp.apple.com/report?dsid=100200300";</script>
</body></html>`
		resHiddenLabel, err := parseAccountSummaryBalanceResponseWithDSID([]byte(hiddenLabelNonBalance), "text/html; charset=utf-8", "user@example.com", "100200300", "USD")
		if err != nil || resHiddenLabel.Known {
			t.Fatalf("hidden balance label on non-balance row must return Known=false; got (%+v, %v)", resHiddenLabel, err)
		}

		// Without DSID, a hidden span containing expected email must NOT verify account identity.
		hiddenEmailFallback := `<!doctype html><html><body>
<div id="account-info-section"><div class="row"><div class="info"><span class="hidden">user@example.com</span></div></div></div>
<div id="apple-id-account"><div class="row"><div class="label"><label>Balance:</label></div><div class="info"><span>$19.02</span></div><a href="/wa/add-funds">Add</a></div></div>
</body></html>`
		resHiddenEmail, err := parseAccountSummaryBalanceResponse([]byte(hiddenEmailFallback), "text/html; charset=utf-8", "user@example.com", "USD")
		if err != nil || resHiddenEmail.Known {
			t.Fatalf("hidden email span must not satisfy identity check; got (%+v, %v)", resHiddenEmail, err)
		}
	})
}
