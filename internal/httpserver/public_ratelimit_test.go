package httpserver

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/config"
	"icloud-api/internal/store"
)

func newRateTestServer(t *testing.T) (*Server, *time.Time) {
	t.Helper()
	now := time.Unix(1000, 0)
	s := &Server{
		now:                func() time.Time { return now },
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		externalAPILimiter: newWindowLimiter(300, time.Minute),
	}
	if err := config.NormalizePublicRateLimit(&s.cfg); err != nil {
		t.Fatal(err)
	}
	return s, &now
}

func rateTestRouter(s *Server, rate int) http.Handler {
	r := gin.New()
	auth := s.poolAuthWith(func(_ context.Context, token string) (store.PoolClient, error) {
		if token != "pool_valid" {
			return store.PoolClient{}, store.ErrNotFound
		}
		return store.PoolClient{ID: "project", RequestRate: rate}, nil
	})
	ok := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	pool := r.Group("/api/v1/pool", s.publicRateLimit("pool"), auth)
	for _, path := range []string{"/claim", "/leases/commit", "/leases/:leaseID/commit", "/leases/:leaseID/renew", "/leases/:leaseID/release"} {
		pool.POST(path, ok)
	}
	pool.GET("/leases/:leaseID/code", ok)
	r.GET("/api/v1/pool/quota", s.publicRateLimit("pool_quota"), auth, ok)
	r.POST("/api/v1/pool/sandbox/simulate", s.publicRateLimit("pool_sandbox"), auth, ok)
	r.GET("/api/v1/mail/latest", s.publicRateLimit("latest_mail"), func(c *gin.Context) {
		if publicSilentRateLimited(c) {
			c.Header("X-Test-Archive", "true")
		}
		ok(c)
	})
	return r
}

func rateRequest(t *testing.T, r http.Handler, method, path, token string, want int) http.Header {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/"+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s %s: got %d want %d: %v %s", method, path, w.Code, want, w.Header(), w.Body.String())
	}
	if want == 429 && !strings.Contains(w.Body.String(), "RATE_LIMITED") {
		t.Fatalf("unexpected error: %s", w.Body.String())
	}
	return w.Header()
}

func TestPublicRateLimitPoolSurfaces(t *testing.T) {
	s, _ := newRateTestServer(t)
	r := rateTestRouter(s, 0)
	for range 40 {
		rateRequest(t, r, "POST", "pool/claim", "pool_valid", 204)
		rateRequest(t, r, "POST", "pool/leases/123/commit", "pool_valid", 204)
		rateRequest(t, r, "GET", "pool/quota", "pool_valid", 204)
		rateRequest(t, r, "POST", "pool/sandbox/simulate", "pool_valid", 204)
	}
	if len(s.publicRates.items) != 3 || len(s.poolClientRates) != 2 {
		t.Fatalf("expected three IP and two project buckets, got %d and %d", len(s.publicRates.items), len(s.poolClientRates))
	}
}

func TestPoolClientRateLifecycleAndRetry(t *testing.T) {
	s, now := newRateTestServer(t)
	r := rateTestRouter(s, 2)
	claim := func(status int) http.Header { return rateRequest(t, r, "POST", "pool/claim", "pool_valid", status) }
	claim(204)
	claim(204)
	h := claim(429)
	if h.Get("Retry-After") != "30" || h.Get("X-Retry-After-Ms") != "30000" || h.Get("X-RateLimit-Reason") != "pool_client_rate" {
		t.Fatal(h)
	}
	for _, op := range []string{"123/commit", "commit", "123/release", "123/renew"} {
		rateRequest(t, r, "POST", "pool/leases/"+op, "pool_valid", 204)
	}
	rateRequest(t, r, "GET", "pool/leases/123/code", "pool_valid", 204)
	*now = now.Add(29750 * time.Millisecond)
	if h := claim(429); h.Get("Retry-After") != "1" || h.Get("X-Retry-After-Ms") != "250" {
		t.Fatal(h)
	}
	*now = now.Add(250 * time.Millisecond)
	claim(204)
	claim(429)
}

func TestPublicRateLimitAuthFailures(t *testing.T) {
	if publicAuthFailureLimit(20) != 60 || publicAuthFailureLimit(180) != 90 || publicAuthFailureLimit(6000) != 120 {
		t.Fatal("incorrect failure threshold")
	}
	for _, token := range []string{"", "pool_invalid"} {
		s, now := newRateTestServer(t)
		r := rateTestRouter(s, 0)
		for range 120 {
			rateRequest(t, r, "POST", "pool/claim", token, 401)
		}
		h := rateRequest(t, r, "GET", "pool/quota", "pool_valid", 429)
		if h.Get("X-RateLimit-Reason") != "public_auth_failure" {
			t.Fatal(h)
		}
		*now = now.Add(time.Minute)
		rateRequest(t, r, "POST", "pool/claim", "pool_valid", 204)
	}
}

func TestPublicRateLimitInvalidKeyWaitAndIPIsolation(t *testing.T) {
	s, now := newRateTestServer(t)
	s.cfg.PublicRateLimitIPBurst = 1
	s.externalAPILimiter = newWindowLimiter(1, time.Minute)
	r := rateTestRouter(s, 0)
	rateRequest(t, r, "POST", "pool/claim", "", 401)
	rateRequest(t, r, "POST", "pool/claim", "pool_valid", 204)
	if h := rateRequest(t, r, "POST", "pool/claim", "bad", 429); h.Get("X-RateLimit-Reason") != "public_ip_rate" {
		t.Fatal(h)
	}
	*now = now.Add(17 * time.Second)
	for _, key := range []string{"pool_invalid", ""} {
		if h := rateRequest(t, r, "POST", "pool/claim", key, 429); h.Get("Retry-After") != "43" {
			t.Fatal(h)
		}
	}
}

func TestPublicRateLimitMailbox(t *testing.T) {
	s, _ := newRateTestServer(t)
	if s.cfg.PublicRateLimitMode != "enforce" || s.cfg.PublicRateLimitIPPerMin != 600 || s.cfg.PublicRateLimitIPBurst != 120 || s.cfg.PublicRateLimitKeyPerMin != 60 || s.cfg.PublicRateLimitKeyBurst != 20 {
		t.Fatal("wrong public rate defaults")
	}
	r := rateTestRouter(s, 0)
	for i := range 60 {
		if h := rateRequest(t, r, "GET", "mail/latest", "icm_mail"+strconv.Itoa(i), 204); h.Get("X-Test-Archive") != "" {
			t.Fatalf("different key %d was limited", i)
		}
	}
	for i := range 21 {
		h := rateRequest(t, r, "GET", "mail/latest", "icm_single", 204)
		if (h.Get("X-Test-Archive") == "true") != (i == 20) {
			t.Fatalf("single key request %d: %v", i+1, h)
		}
	}
}

func TestPoolClientRateCapacity(t *testing.T) {
	s, now := newRateTestServer(t)
	for i := range maxPoolClientRateEntries {
		if ok, _ := s.allowPoolClientRequest(store.PoolClient{ID: strconv.Itoa(i), RequestRate: 1}, false); !ok {
			t.Fatal(i)
		}
	}
	*now = now.Add(59 * time.Second)
	newClient := store.PoolClient{ID: "new"}
	if ok, retry := s.allowPoolClientRequest(newClient, false); ok || retry != time.Second {
		t.Fatal(ok, retry)
	}
	if ok, _ := s.allowPoolClientRequest(store.PoolClient{ID: "0", RequestRate: 1}, false); ok {
		t.Fatal("evicted depleted bucket")
	}
	*now = now.Add(time.Second)
	if ok, _ := s.allowPoolClientRequest(newClient, false); !ok || len(s.poolClientRates) != 1 {
		t.Fatal("full idle buckets were not reclaimed")
	}
}

func TestPoolClientRateConcurrentBurst(t *testing.T) {
	s, _ := newRateTestServer(t)
	for _, tc := range []struct{ rate, burst int }{{0, 200}, {40, 20}, {400, 100}} {
		var admitted atomic.Int32
		var wg sync.WaitGroup
		for range tc.burst + 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if ok, _ := s.allowPoolClientRequest(store.PoolClient{ID: "project", RequestRate: tc.rate}, false); ok {
					admitted.Add(1)
				}
			}()
		}
		wg.Wait()
		if int(admitted.Load()) != tc.burst {
			t.Fatalf("rate %d admitted %d", tc.rate, admitted.Load())
		}
	}
}
