package apple

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func trackCClient(t *testing.T, respond func(*http.Request, http.Header) (int, string)) *Client {
	t.Helper()
	c, err := NewClient(Config{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		status, body := respond(r, h)
		return &http.Response{Request: r, StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTrackCValidateSetup421(t *testing.T) {
	for _, tc := range []struct {
		name        string
		loginStatus int
		retryAt     string
		want        error
	}{
		{"recovered", 200, "", nil},
		{"expired", 421, "", ErrInvalidSession},
		{"validate delayed", 0, "validate", ErrService},
		{"exchange delayed", 421, "accountLogin", ErrService},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			c := trackCClient(t, func(r *http.Request, h http.Header) (int, string) {
				path := r.URL.Path
				if tc.retryAt != "" && strings.HasSuffix(path, "/"+tc.retryAt) {
					h.Set("Retry-After", "60")
				}
				switch {
				case strings.HasSuffix(path, "/validate"):
					calls = append(calls, "validate")
					return 421, `{}`
				case strings.HasSuffix(path, "/accountLogin") && tc.loginStatus != 0:
					calls = append(calls, "accountLogin")
					return tc.loginStatus, `{"dsInfo":{"dsid":"42"}}`
				default:
					t.Fatalf("unexpected request: %s", path)
					return 400, `{}`
				}
			})
			got, err := c.Validate(t.Context(), Session{Region: RegionGlobal, SessionToken: "fixture", DSID: "42"})
			wantCalls := []string{"validate"}
			if tc.loginStatus != 0 {
				wantCalls = append(wantCalls, "accountLogin")
			}
			if !slices.Equal(calls, wantCalls) || !errors.Is(err, tc.want) {
				t.Fatalf("calls=%v err=%v", calls, err)
			}
			if err == nil {
				if got.DSID != "42" || got.ValidatedAt.IsZero() {
					t.Fatal("recovered session missing identity or timestamp")
				}
				return
			}
			var upstream *Error
			if !errors.As(err, &upstream) || upstream.StatusCode != 421 || tc.retryAt != "" && (errors.Is(err, ErrInvalidSession) || RetryDelay(err) != time.Minute) {
				t.Fatalf("unexpected 421 classification: %v", err)
			}
		})
	}
}

const trackCInit = `{"salt":"AQIDBA==","b":"Ag==","c":"fixture","iteration":1,"protocol":"s2k"}`

func trackCCheckTrust(t *testing.T, r *http.Request, want bool) {
	t.Helper()
	var payload struct {
		Tokens []string `json:"trustTokens"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if want && !slices.Equal(payload.Tokens, []string{"old-trust"}) || !want && len(payload.Tokens) != 0 {
		t.Fatalf("unexpected trust token count: %d", len(payload.Tokens))
	}
}

func TestTrackCSignInRetryLimit(t *testing.T) {
	for _, tc := range []struct {
		name             string
		status, attempts int
		delayed          bool
	}{
		{"exchange rejected", 421, 2, false},
		{"cookie only", 400, 2, false},
		{"delayed", 421, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts, exchanges := 0, 0
			c := trackCClient(t, func(r *http.Request, h http.Header) (int, string) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/authorize/signin"):
					attempts++
					if _, err := r.Cookie("old"); (err == nil) != (attempts == 1) {
						t.Fatalf("stale cookie on wrong attempt: %d", attempts)
					}
				case strings.HasSuffix(r.URL.Path, "/signin/init"):
					return 200, trackCInit
				case strings.HasSuffix(r.URL.Path, "/signin/complete"):
					trackCCheckTrust(t, r, attempts == 1 || tc.status == 400)
					h.Set("X-Apple-Session-Token", "fixture")
				case strings.HasSuffix(r.URL.Path, "/accountLogin"):
					exchanges++
					if tc.delayed {
						h.Set("Retry-After", "60")
					}
					return tc.status, `{}`
				}
				return 200, `{}`
			})
			prev := &Session{AppleID: "user@example.com", Region: RegionGlobal, TrustToken: "old-trust",
				Cookies: []PersistentCookie{{Name: "old", Value: "1", Domain: "idmsa.apple.com", Path: "/", Secure: true, HostOnly: true}}}
			_, _, err := c.SignIn(t.Context(), prev.AppleID, "fixture", RegionGlobal, prev)
			if err == nil || attempts != tc.attempts || exchanges != tc.attempts || errors.Is(err, ErrInvalidSession) != (tc.status == 421 && !tc.delayed) {
				t.Fatalf("attempts=%d exchanges=%d err=%v", attempts, exchanges, err)
			}
		})
	}
}

func TestTrackCSignInAccountConflict(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		failedPath                 string
		delayed, noState, repeated bool
		attempts                   int
	}{
		{name: "clean retry", failedPath: "/signin/complete", attempts: 2},
		{name: "retry once", failedPath: "/authorize/signin", repeated: true, attempts: 2},
		{name: "retry after", failedPath: "/federate", delayed: true, attempts: 1},
		{name: "no stale state", failedPath: "/signin/init", noState: true, attempts: 1},
		{name: "after authentication", failedPath: "/account/manage", attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			c := trackCClient(t, func(r *http.Request, h http.Header) (int, string) {
				path := r.URL.Path
				if path == "/account/manage/section/privacy" {
					attempts++
					if _, err := r.Cookie("old"); (err == nil) != (attempts == 1 && !tc.noState) {
						t.Fatalf("unexpected portal cookie on attempt %d", attempts)
					}
				}
				if strings.HasSuffix(path, "/signin/complete") {
					trackCCheckTrust(t, r, attempts == 1 && !tc.noState)
				}
				if strings.HasSuffix(path, tc.failedPath) && (tc.repeated || attempts == 1) {
					if tc.delayed {
						h.Set("Retry-After", "60")
					}
					return 400, `{"errorCode":-900007}`
				}
				switch {
				case strings.HasSuffix(path, "/signin/init"):
					return 200, trackCInit
				case path == "/account/manage/gs/ws/token":
					h.Set("scnt", "fixture")
				case path == "/account/manage":
					return 200, `{"apiKey":"fixture"}`
				}
				return 200, `{}`
			})
			prev := &AccountSession{AppleID: "user@example.com", Region: RegionGlobal, CountryCode: "US"}
			if !tc.noState {
				prev.TrustToken = "old-trust"
				prev.Cookies = []PersistentCookie{{Name: "old", Value: "1", Domain: "account.apple.com", Path: "/", Secure: true, HostOnly: true}}
			}
			got, pending, err := c.SignInAccount(t.Context(), prev.AppleID, "fixture", RegionGlobal, prev)
			if attempts != tc.attempts || pending || !tc.noState && (prev.TrustToken != "old-trust" || len(prev.Cookies) != 1) {
				t.Fatalf("attempts=%d pending=%v err=%v", attempts, pending, err)
			}
			if tc.attempts == 2 && !tc.repeated {
				if err != nil || got.TrustToken != "" || got.AuthenticatedAt.IsZero() || got.CountryCode != "US" {
					t.Fatalf("clean retry failed: %v", err)
				}
				return
			}
			var upstream *Error
			if !errors.As(err, &upstream) || upstream.StatusCode != 400 || upstream.ServiceCode != "-900007" || tc.delayed && upstream.RetryAfter != time.Minute {
				t.Fatalf("unexpected conflict: %v", err)
			}
		})
	}
}
