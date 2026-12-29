package apple

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAuthClassificationBeforeComplete(t *testing.T) {
	for _, path := range []string{"/authorize/signin", "/federate", "/signin/init"} {
		for _, status := range []int{401, 403} {
			t.Run(fmt.Sprintf("%s/%d", path[1:], status), func(t *testing.T) {
				c := trackCClient(t, func(r *http.Request, _ http.Header) (int, string) {
					if strings.HasSuffix(r.URL.Path, path) {
						return status, `{"errorCode":-20101}`
					}
					return 200, `{}`
				})
				_, _, err := c.SignIn(t.Context(), "user@example.com", "fixture", RegionGlobal, nil)
				var e *Error
				if !errors.As(err, &e) || e.StatusCode != status || !errors.Is(err, ErrService) || errors.Is(err, ErrAuthentication) {
					t.Fatalf("expected service error at %s, got %v", path, err)
				}
			})
		}
	}
}

func TestAuthClassificationComplete(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		want             error
	}{
		{"empty", "", "", ErrService},
		{"no code", `{}`, "", ErrService},
		{"html", `<html>Forbidden</html>`, "", ErrService},
		{"conflict", `{"errorCode":-900007}`, "-900007", ErrService},
		{"nested", `{"errorCode":-900007,"serviceErrors":[{"code":0},{"code":"-20101"}]}`, "-20101", ErrAuthentication},
		{"code", `{"code":"-22406"}`, "-22406", ErrAuthentication},
		{"server code", `{"serverErrorCode":-20751}`, "-20751", ErrAuthentication},
		{"error code", `{"errorCode":-20970}`, "-20970", ErrAuthentication},
		{"restricted", `{"code":-20101,"serviceErrors":[{"code":-20283}]}`, "-20283", ErrSignInRestricted},
		{"locked", `{"code":-20101,"serviceErrors":[{"code":-20283},{"code":-20209}]}`, "-20209", ErrAccountLocked},
	} {
		for _, flow := range []string{"web", "account"} {
			for _, status := range []int{401, 403} {
				t.Run(fmt.Sprintf("%s/%s/%d", flow, tc.name, status), func(t *testing.T) {
					c := trackCClient(t, func(r *http.Request, h http.Header) (int, string) {
						switch {
						case r.URL.Path == "/account/manage/gs/ws/token":
							h.Set("scnt", "fixture")
						case strings.HasSuffix(r.URL.Path, "/signin/init"):
							return 200, trackCInit
						case strings.HasSuffix(r.URL.Path, "/signin/complete"):
							return status, tc.body
						}
						return 200, `{}`
					})
					var err error
					if flow == "web" {
						_, _, err = c.SignIn(t.Context(), "user@example.com", "fixture", RegionGlobal, nil)
					} else {
						_, _, err = c.SignInAccount(t.Context(), "user@example.com", "fixture", RegionGlobal, nil)
					}
					var e *Error
					if !errors.As(err, &e) || e.StatusCode != status || e.ServiceCode != tc.code || !errors.Is(err, tc.want) ||
						errors.Is(err, ErrAuthentication) != (tc.want == ErrAuthentication) {
						t.Fatalf("want %v (code %q), got %v", tc.want, tc.code, err)
					}
				})
			}
		}
	}
}

func TestAuthClassificationNonRetryable(t *testing.T) {
	for _, code := range []string{"-20101", "-22406", "-20751", "-20970"} {
		if !IsInvalidCredentialsServiceCode(code) || !IsNonRetryableServiceCode(code) ||
			!isDeterministicBadCredentialsError(&Error{Kind: ErrService, ServiceCode: code}) {
			t.Errorf("expected deterministic credential rejection for %s", code)
		}
	}
}

func TestAuthClassificationRandomFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n     int
		terms bool
	}{
		{"frame UUID", 0, false}, {"client UUID", 16, false}, {"SRP secret", 32, false},
		{"terms frame UUID", 0, true}, {"terms client UUID", 16, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := trackCClient(t, func(*http.Request, http.Header) (int, string) { return 200, `{}` })
			c.random = bytes.NewReader(make([]byte, tc.n))
			var err error
			if tc.terms {
				_, err = c.AcceptPendingICloudTermsPre2FA(t.Context(), "user@example.com", "fixture", RegionGlobal, "")
			} else {
				_, _, err = c.SignIn(t.Context(), "user@example.com", "fixture", RegionGlobal, nil)
			}
			if !errors.Is(err, io.EOF) || !errors.Is(err, ErrService) || errors.Is(err, ErrAuthentication) {
				t.Fatalf("expected service error wrapping EOF, got %v", err)
			}
		})
	}
}
