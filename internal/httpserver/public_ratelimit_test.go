package httpserver

import (
	"bytes"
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
	if got := publicRateBucketCount(&s.publicRates); got != 3 || len(s.poolClientRates) != 0 {
		t.Fatalf("expected three IP and no project buckets, got %d and %d", got, len(s.poolClientRates))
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
	newClient := store.PoolClient{ID: "new", RequestRate: 1}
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
		want := tc.burst
		if tc.rate == 0 {
			want += 10
		}
		if int(admitted.Load()) != want {
			t.Fatalf("rate %d admitted %d", tc.rate, admitted.Load())
		}
	}
}

func TestPublicShardZeroAllocAndDistribution(t *testing.T) {
	var seen [64]bool
	for i := range 2048 {
		s := publicShard("key-prefix:" + strconv.Itoa(i))
		if s >= 64 {
			t.Fatalf("shard out of range: %d", s)
		}
		seen[s] = true
	}
	for i, ok := range seen {
		if !ok {
			t.Fatalf("shard %d was never hit across 2048 keys", i)
		}
	}
	key := "198.247.0.153:icm_token_fingerprint_0123456789abcdef"
	allocs := testing.AllocsPerRun(200, func() {
		_ = publicShard(key)
	})
	if allocs != 0 {
		t.Fatalf("publicShard allocated %.2f times per call, want 0", allocs)
	}
}

func TestWindowLimiterShardedConcurrentAndBoundedEviction(t *testing.T) {
	l := newWindowLimiter(2, time.Minute)
	l.maxItems = 64 * 4 // 4 items per shard

	base := time.Unix(2000, 0)
	// Fill shard 0 beyond its per-shard cap (4) and ensure bounded eviction & exact item count.
	shard0Keys := make([]string, 0, 12)
	for i := 0; len(shard0Keys) < 12; i++ {
		k := "s0-" + strconv.Itoa(i)
		if publicShard(k) == 0 {
			shard0Keys = append(shard0Keys, k)
		}
	}
	for idx, k := range shard0Keys {
		if wait := l.allowAt(k, base.Add(time.Duration(idx)*time.Millisecond)); wait != 0 {
			t.Fatalf("unexpected reject for new key %s: %v", k, wait)
		}
	}
	l.shards[0].mu.Lock()
	gotShard0 := len(l.shards[0].items)
	l.shards[0].mu.Unlock()
	if gotShard0 != 4 {
		t.Fatalf("shard 0 exceeded per-shard cap: got %d want 4", gotShard0)
	}
	if len(l.items) != 4 {
		t.Fatalf("len(l.items)=%d drifted from shard count 4", len(l.items))
	}

	// Concurrent stress across all 64 shards with mixed hits, evictions and sweeps.
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 200 {
				k := "g" + strconv.Itoa(id) + "-k" + strconv.Itoa(j)
				l.allowAt(k, base.Add(time.Duration(j)*time.Millisecond))
				_ = l.blockedAt(k, base.Add(time.Duration(j)*time.Millisecond))
			}
		}(g)
	}
	wg.Wait()

	totalInShards := 0
	for i := range l.shards {
		l.shards[i].mu.Lock()
		n := len(l.shards[i].items)
		l.shards[i].mu.Unlock()
		if n > 4 {
			t.Fatalf("shard %d exceeded cap 4: got %d", i, n)
		}
		totalInShards += n
	}
	if len(l.items) != totalInShards {
		t.Fatalf("item count mismatch after concurrent traffic: len(items)=%d sum(shards)=%d", len(l.items), totalInShards)
	}

	// After window expires, sweeping every shard clears everything cleanly.
	afterWindow := base.Add(2 * time.Minute)
	for i := range l.shards {
		l.shards[i].mu.Lock()
		l.sweepExpiredLocked(&l.shards[i], afterWindow)
		l.shards[i].mu.Unlock()
	}
	if len(l.items) != 0 {
		t.Fatalf("expected 0 items after sweep, got %d", len(l.items))
	}
}

func TestRequestContextSamplesHighFreqSuccessPost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var logBuf bytes.Buffer
	s := &Server{
		logger: slog.New(slog.NewTextHandler(&logBuf, nil)),
		cfg:    config.Config{AdminPath: "/admin"},
	}
	r := gin.New()
	r.Use(s.requestContext())

	sampledRoutes := []string{
		"/api/v1/pool/claim",
		"/api/v1/pool/intents",
		"/api/v1/pool/leases/commit",
		"/api/v1/pool/leases/:leaseID/release",
		"/oauth2/v2.0/token",
	}
	for _, route := range sampledRoutes {
		r.POST(route, func(c *gin.Context) {
			if c.Query("fail") == "1" {
				c.Status(http.StatusBadRequest)
				return
			}
			c.Status(http.StatusOK)
		})
	}
	r.POST("/api/v1/pool/unsampled", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	concretePaths := []string{
		"/api/v1/pool/claim",
		"/api/v1/pool/intents",
		"/api/v1/pool/leases/commit",
		"/api/v1/pool/leases/lease-1/release",
		"/oauth2/v2.0/token",
	}
	// 10 fast 200 POSTs per sampled route -> only 1 log line per route (5 total).
	for _, p := range concretePaths {
		for range 10 {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, p, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status=%d", p, rec.Code)
			}
		}
	}
	lines := strings.Count(logBuf.String(), "\n")
	if lines != len(concretePaths) {
		t.Fatalf("expected %d sampled log lines for 50 fast 200 POSTs, got %d:\n%s", len(concretePaths), lines, logBuf.String())
	}

	// 4xx error POST on a sampled route MUST NOT be sampled (every error is logged).
	logBuf.Reset()
	for range 4 {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/pool/claim?fail=1", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d", rec.Code)
		}
	}
	if errLines := strings.Count(logBuf.String(), "\n"); errLines != 4 {
		t.Fatalf("expected all 4 error POSTs logged, got %d", errLines)
	}

	// Non-allowlisted POST route MUST NOT be sampled.
	logBuf.Reset()
	for range 4 {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/pool/unsampled", nil))
	}
	if unsampledLines := strings.Count(logBuf.String(), "\n"); unsampledLines != 4 {
		t.Fatalf("expected all 4 unsampled POSTs logged, got %d", unsampledLines)
	}
}
