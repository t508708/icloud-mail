package apple

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type w2bTransport func(*http.Request) (*http.Response, error)

func (f w2bTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestW2BSignInCookieRetry(t *testing.T) {
	for _, tt := range []struct {
		body  string
		calls int
	}{
		{`{"errorCode":-900007}`, 1}, {`{}`, 1}, {`{"errorCode":"SIGNATURE_INVALID"}`, 1},
		{`{"code":"COOKIE_EXPIRED","serviceErrors":[{"code":-900007}]}`, 1},
		{`{"code":"COOKIE_EXPIRED"}`, 2},
	} {
		t.Run(tt.body, func(t *testing.T) {
			calls := 0
			client, err := NewClient(Config{Transport: w2bTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if (req.Header.Get("Cookie") != "") != (calls == 1) {
					t.Errorf("unexpected cookie on attempt %d", calls)
				}
				return &http.Response{Request: req, StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tt.body))}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			prev := &AccountSession{AppleID: "user@example.com", TrustToken: "trust", Cookies: []PersistentCookie{{Name: "old", Value: "1", Domain: "account.apple.com", Path: "/", HostOnly: true, Secure: true}}}
			s, _, err := client.SignInAccount(context.Background(), prev.AppleID, "unused", RegionGlobal, prev)
			if err == nil || calls != tt.calls || s.TrustToken != prev.TrustToken || len(prev.Cookies) != 1 {
				t.Fatalf("calls=%d want %d, err=%v", calls, tt.calls, err)
			}
		})
	}
}

func TestW2BClassifyCreation(t *testing.T) {
	for _, tt := range []struct {
		body, category, code string
		kind                 error
	}{
		{`{"ineligibilityReason":"icloud_plus_required"}`, "entitlement", "ICLOUD_PLUS_REQUIRED", ErrCreationNotAllowed},
		{`{"errorCode":"QUOTA_EXCEEDED"}`, "capacity", "QUOTA_EXCEEDED", ErrAliasCapacity},
		{`{"serviceErrors":[{"code":"TERMS_NOT_ACCEPTED"}]}`, "account_action", "TERMS_NOT_ACCEPTED", ErrTermsRequired},
		{`{"error":{"code":"REGION_RESTRICTED"}}`, "region_restricted", "REGION_RESTRICTED", ErrCreationNotAllowed},
		{`{"code":"ACCOUNT_RESTRICTED"}`, "account_restricted", "ACCOUNT_RESTRICTED", ErrCreationNotAllowed},
		{`{"code":-41015}`, "rate_limited", "-41015", ErrRateLimited},
		{`{"code":"secret@example.com","message":"secret-token","ineligibilityReason":"secret"}`, "creation_not_allowed", "", ErrCreationNotAllowed},
		{`{"code":123456789012}`, "creation_not_allowed", "", ErrCreationNotAllowed},
	} {
		for _, status := range []int{400, 412} {
			r := responseData{status: status, body: []byte(tt.body)}
			e := accountResponseError(r, ErrService)
			classifyAccountCreationFailure(r, e)
			d := e.AccountFailure
			raw, err := json.Marshal(d)
			if err != nil || d.Category != tt.category || e.Kind != tt.kind || d.ErrorCode != tt.code || d.UpstreamStatus != status || d.Hint == "" || strings.Contains(string(raw)+e.Error()+d.LogValue().String(), "secret") {
				t.Fatalf("status=%d diagnostics=%s error=%v", status, raw, e)
			}
		}
	}
}
