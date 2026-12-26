package applenative

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGSARetryHardeningConstants(t *testing.T) {
	if maxGrandSlamAttempts != 3 {
		t.Fatalf("expected maxGrandSlamAttempts=3, got %d", maxGrandSlamAttempts)
	}
	if d := defaultGrandSlamRetryDelay(0); d != 0 {
		t.Fatalf("attempt 0 delay should be 0, got %s", d)
	}
	seenA1 := make(map[time.Duration]bool)
	for i := 0; i < 16; i++ {
		d1 := defaultGrandSlamRetryDelay(1)
		if d1 < 750*time.Millisecond || d1 > 1250*time.Millisecond {
			t.Fatalf("attempt 1 delay out of jittered range [750ms,1250ms]: got %s", d1)
		}
		seenA1[d1] = true
		d2 := defaultGrandSlamRetryDelay(2)
		if d2 < 1500*time.Millisecond || d2 > 2500*time.Millisecond {
			t.Fatalf("attempt 2 delay out of jittered range [1500ms,2500ms]: got %s", d2)
		}
		d5 := defaultGrandSlamRetryDelay(5)
		if d5 < 6000*time.Millisecond || d5 > 10000*time.Millisecond {
			t.Fatalf("attempt 5 delay out of capped jittered range [6s,10s]: got %s", d5)
		}
	}
	if len(seenA1) < 2 {
		t.Fatalf("expected randomized jitter in defaultGrandSlamRetryDelay, got constant samples %v", seenA1)
	}
	for _, s := range []int{http.StatusForbidden, 421, http.StatusNotFound} {
		if isGrandSlamRetryableStatus(s) {
			t.Fatalf("status %d must not be retryable", s)
		}
	}
	for _, s := range []int{http.StatusNoContent, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		if !isGrandSlamRetryableStatus(s) {
			t.Fatalf("status %d should stay retryable", s)
		}
	}
}

func TestGSAAndStoreRiskCodeMapping(t *testing.T) {
	for _, ec := range []int64{-22421, -22410} {
		if got := gsaErrorKind(ec); !errors.Is(got, ErrRiskBlocked) {
			t.Fatalf("gsaErrorKind(%d) = %v, want ErrRiskBlocked", ec, got)
		}
	}
	for _, code := range []string{"-22421", "-22410"} {
		if got := storeAuthStatus(map[string]any{"failureType": code}, false); !errors.Is(got, ErrRiskBlocked) {
			t.Fatalf("storeAuthStatus(%s) = %v, want ErrRiskBlocked", code, got)
		}
	}
	if got := storeAuthStatus(map[string]any{"failureType": "-20209"}, false); !errors.Is(got, ErrAccountLocked) {
		t.Fatalf("expected ErrAccountLocked, got %v", got)
	}
	if got := storeAuthStatus(map[string]any{"failureType": "-20283"}, false); !errors.Is(got, ErrSignInRestricted) {
		t.Fatalf("expected ErrSignInRestricted, got %v", got)
	}
}

func TestGSALoginReviewAndAppTokenExpiry(t *testing.T) {
	for _, ec := range []int64{-20751, -80045, -22411} {
		_, err := gsaLoginStatus(map[string]any{"Status": map[string]any{"ec": ec}})
		var status *GSAStatusError
		if !errors.Is(err, ErrGSALoginReview) || !errors.As(err, &status) || status.Code != ec || AccountRiskEvidence(err) != nil || errors.Is(err, ErrNativeSessionExpired) {
			t.Fatalf("login status %d: %v", ec, err)
		}
	}
	client := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `<?xml version="1.0"?><plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>-22411</integer></dict></dict></dict></plist>`
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}), time.Second, func(context.Context) (map[string]string, error) { return map[string]string{}, nil })
	_, err := client.RefreshAppToken(context.Background(), "123", domain.NativeGSAAppSession{IdentityToken: "idms", SessionKey: make([]byte, 32), Ticket: []byte("ticket")}, TokenICloud)
	if !errors.Is(err, ErrNativeSessionExpired) || errors.Is(err, ErrGSALoginReview) || AccountRiskEvidence(err) != nil {
		t.Fatalf("apptokens -22411: %v", err)
	}
}

func TestGrandSlamRiskStatusZeroRetry(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, 421} {
		var calls atomic.Int32
		client := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{
				StatusCode: status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}), 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Mme-Client-Info": "<MacBookPro18,3> <Mac OS X;15.2;24C101> <com.apple.akd/1.0>"}, nil
		})
		client.grandSlamRetryDelay = func(int) time.Duration { return 0 }

		_, _, err := client.grandSlam(context.Background(), map[string]any{"o": "init"})
		if !errors.Is(err, ErrRiskBlocked) {
			t.Fatalf("status %d: expected ErrRiskBlocked, got %v", status, err)
		}
		var gsaErr *GSAAuthError
		if !errors.As(err, &gsaErr) || gsaErr.HTTPStatus != status {
			t.Fatalf("status %d: expected GSAAuthError with status, got %v", status, err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("status %d: expected 1 attempt (zero retry), got %d", status, got)
		}
	}
}

func TestGrandSlamTransientRetryStopsAtThree(t *testing.T) {
	var calls atomic.Int32
	client := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	}), 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Mme-Client-Info": "<MacBookPro18,3> <Mac OS X;15.2;24C101> <com.apple.akd/1.0>"}, nil
	})
	client.grandSlamRetryDelay = func(int) time.Duration { return 0 }

	_, _, err := client.grandSlam(context.Background(), map[string]any{"o": "init"})
	if err == nil {
		t.Fatalf("expected error on 503")
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}
}

func TestGSALoginOnceWrapsInvalidCredentialsWithStageDiagnostic(t *testing.T) {
	client := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `<?xml version="1.0"?><plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>-22406</integer></dict></dict></dict></plist>`
		h := make(http.Header)
		h.Set("Content-Type", "application/x-apple-plist")
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}), 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Mme-Client-Info": "<MacBookPro18,3> <Mac OS X;15.2;24C101> <com.apple.akd/1.0>"}, nil
	})

	_, _, err := client.loginOnce(context.Background(), "user@example.com", []byte("wrong-pass"), false)
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
	var status *GSAStatusError
	if !errors.As(err, &status) || status.Code != -22406 {
		t.Fatalf("expected GSAStatusError -22406, got %v", err)
	}
	var diag *GSAAuthError
	if !errors.As(err, &diag) || diag.Stage != "gsa_init" || diag.Summary != "invalid_credentials" || diag.AppleErrorCode != "-22406" {
		t.Fatalf("expected GSAAuthError stage=gsa_init summary=invalid_credentials code=-22406, got %+v", diag)
	}
}
