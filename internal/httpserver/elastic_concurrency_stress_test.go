package httpserver

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestElasticConcurrencySingleIPBurst500To2000(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, concurrency := range []int{500, 1000, 2000} {
		t.Run(fmt.Sprintf("single_ip_%d", concurrency), func(t *testing.T) {
			shutdown := make(chan struct{})
			waiters := NewWaiterLimiter()
			exec := startAdaptiveLimiter(func() sql.DBStats {
				return sql.DBStats{MaxOpenConnections: 100, InUse: 8}
			}, shutdown, waiters)
			defer func() {
				close(shutdown)
				exec.Close()
			}()

			s := &Server{
				shutdown:              shutdown,
				logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
				now:                   time.Now,
				sharedMailboxReceiver: true,
				pickupExecution:       exec,
				pickupWaiters:         waiters,
				externalAPILimiter:    newWindowLimiter(300, time.Minute),
				coldAuthLimiter:       newWindowLimiter(120, time.Minute),
				coldAuthCleanLimiter:  newWindowLimiter(3000, time.Minute),
				coldAuthSem:           make(chan struct{}, 32),
			}
			if err := config.NormalizePublicRateLimit(&s.cfg); err != nil {
				t.Fatal(err)
			}

			wake := make(chan struct{})
			var parkedWaiters atomic.Int32
			var silentSkipped atomic.Int64
			var authCalls atomic.Int64
			expectedWaiters := concurrency / 2

			r := gin.New()
			r.Use(s.pickupAdmission())

			poolAuth := s.poolAuthWith(func(_ context.Context, token string) (store.PoolClient, error) {
				if token != "pool_valid_stress" {
					return store.PoolClient{}, store.ErrNotFound
				}
				return store.PoolClient{ID: "proj-stress", Project: "gpt-management", RequestRate: 0}, nil
			})
			pool := r.Group("/api/v1/pool", s.publicRateLimit("pool"), poolAuth)
			pool.POST("/claim", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
			pool.GET("/leases/:leaseID/code", func(c *gin.Context) {
				if publicSilentRateLimited(c) {
					silentSkipped.Add(1)
					c.JSON(http.StatusOK, gin.H{"data": gin.H{"success": false, "code": "no_code"}})
					return
				}
				id, _ := strconv.ParseInt(c.Param("leaseID"), 10, 64)
				release, ok := s.beginMailboxPickupMode(c, id%20+1, id, true)
				if !ok {
					return
				}
				defer release()
				if publicSilentRateLimited(c) {
					silentSkipped.Add(1)
					c.JSON(http.StatusOK, gin.H{"data": gin.H{"success": false, "code": "no_code"}})
					return
				}
				resume := s.suspendPickupExecutionSlot(c)
				parkedWaiters.Add(1)
				select {
				case <-wake:
				case <-c.Request.Context().Done():
					return
				}
				if !s.resumePickupExecutionSlot(c, resume) {
					return
				}
				c.JSON(http.StatusOK, gin.H{"data": gin.H{"success": true, "otp": "123456"}})
			})
			r.GET("/api/v1/mail/latest", s.publicRateLimit("latest_mail"), func(c *gin.Context) {
				releaseCold, err := s.coldAuthGate(c)
				if s.writeColdAuthError(c, err) {
					return
				}
				if releaseCold != nil {
					defer releaseCold(false)
				}
				authCalls.Add(1)
				id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
				release, ok := s.beginMailboxPickup(c, id%20+1, id)
				if !ok {
					return
				}
				defer release()
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})

			var (
				wg             sync.WaitGroup
				status429      atomic.Int64
				status503      atomic.Int64
				statusOtherErr atomic.Int64
				latencies      = make([]time.Duration, concurrency)
			)

			// Release parked long-poll waiters once all of them have suspended
			// their execution slots, while also verifying inUse drops cleanly.
			var execInUseWhileParked atomic.Int64
			execInUseWhileParked.Store(-1)
			go func() {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					if int(parkedWaiters.Load()) >= expectedWaiters {
						_, inUse := exec.Stats()
						execInUseWhileParked.Store(int64(inUse))
						close(wake)
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				close(wake)
			}()

			startAll := time.Now()
			for i := range concurrency {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					var req *http.Request
					switch idx % 4 {
					case 0:
						req = httptest.NewRequest(http.MethodPost, "/api/v1/pool/claim", nil)
						req.Header.Set("Authorization", "Bearer pool_valid_stress")
					case 1, 3:
						req = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/pool/leases/%d/code?wait_seconds=2", idx+1), nil)
						req.Header.Set("Authorization", "Bearer pool_valid_stress")
					case 2:
						req = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/mail/latest?id=%d", idx+1), nil)
						req.Header.Set("Authorization", fmt.Sprintf("Bearer icm_stress_key_%06d", idx+1))
					}
					req.RemoteAddr = "198.247.0.153:40000"
					rec := httptest.NewRecorder()
					reqStart := time.Now()
					r.ServeHTTP(rec, req)
					latencies[idx] = time.Since(reqStart)
					switch rec.Code {
					case http.StatusOK:
					case http.StatusTooManyRequests:
						status429.Add(1)
					case http.StatusServiceUnavailable:
						status503.Add(1)
					default:
						statusOtherErr.Add(1)
					}
				}(i)
			}
			wg.Wait()
			totalDur := time.Since(startAll)

			if status429.Load() != 0 || status503.Load() != 0 || statusOtherErr.Load() != 0 {
				t.Fatalf("concurrency=%d unexpected rejections: 429=%d 503=%d other=%d silentSkipped=%d",
					concurrency, status429.Load(), status503.Load(), statusOtherErr.Load(), silentSkipped.Load())
			}
			if silentSkipped.Load() != 0 {
				t.Fatalf("concurrency=%d long-poll wait skipped by silent rate limit: %d", concurrency, silentSkipped.Load())
			}
			execLimit, execInUse := exec.Stats()
			waitLimit, waitInUse := waiters.Stats()
			if execInUse != 0 || waitInUse != 0 {
				t.Fatalf("slot leak after completion: exec=%d/%d wait=%d/%d", execInUse, execLimit, waitInUse, waitLimit)
			}
			slices.Sort(latencies)
			p50 := latencies[len(latencies)*50/100]
			p95 := latencies[len(latencies)*95/100]
			p99 := latencies[len(latencies)*99/100]
			rps := float64(concurrency) / totalDur.Seconds()
			t.Logf("[STRESS concurrency=%d] total=%v rps=%.1f p50=%v p95=%v p99=%v execLimit=%d waitLimit=%d execInUseWhileAllWaitersParked=%d coldAuth=%d",
				concurrency, totalDur, rps, p50, p95, p99, execLimit, waitLimit, execInUseWhileParked.Load(), authCalls.Load())
		})
	}
}

func TestElasticColdAuthCleanVsBruteForce(t *testing.T) {
	now := time.Unix(2000, 0)
	s := &Server{
		now:                  func() time.Time { return now },
		coldAuthLimiter:      newWindowLimiter(120, time.Minute),
		coldAuthCleanLimiter: newWindowLimiter(3000, time.Minute),
		coldAuthSem:          make(chan struct{}, 32),
	}
	const ip = "198.247.0.153"
	// Clean IP cold-starting 1000 distinct aliases: 0 rejections.
	for i := range 1000 {
		rel, err := s.coldAuthGateForIP(context.Background(), ip)
		if err != nil {
			t.Fatalf("clean IP cold auth rejected at #%d: %v", i+1, err)
		}
		if rel != nil {
			rel(false)
		}
	}
	// Occasional key-rotation 401s (< 5) do not penalize a shared NAT IP.
	failKey := publicRateFingerprint("authfail:" + ip)
	for range publicCleanIPFailureTolerance - 1 {
		s.publicRates.recordFailure(now, failKey)
	}
	if rel, err := s.coldAuthGateForIP(context.Background(), ip); err != nil {
		t.Fatalf("NAT rotation tolerance failed: %v", err)
	} else if rel != nil {
		rel(false)
	}
	// Once auth failures reach threshold (5), cold auth tightens to 120/min.
	s.publicRates.recordFailure(now, failKey)
	for i := range 120 {
		rel, err := s.coldAuthGateForIP(context.Background(), ip)
		if err != nil {
			t.Fatalf("dirty IP rejected before 120 budget at #%d: %v", i+1, err)
		}
		if rel != nil {
			rel(false)
		}
	}
	if _, err := s.coldAuthGateForIP(context.Background(), ip); err == nil {
		t.Fatal("dirty IP cold auth was not rate-limited at #121")
	}
}

func TestElasticConcurrentBadTokensHardCap120(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("cold_auth_200_distinct_bad_tokens", func(t *testing.T) {
		s := &Server{
			logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:                  time.Now,
			externalAPILimiter:   newWindowLimiter(10000, time.Minute),
			coldAuthLimiter:      newWindowLimiter(120, time.Minute),
			coldAuthCleanLimiter: newWindowLimiter(3000, time.Minute),
			coldAuthSem:          make(chan struct{}, 32),
		}
		if err := config.NormalizePublicRateLimit(&s.cfg); err != nil {
			t.Fatal(err)
		}

		var dbHits atomic.Int64
		r := gin.New()
		r.POST("/api/v1/pool/claim", s.publicRateLimit("pool"), func(c *gin.Context) {
			rel, err := s.coldAuthGate(c)
			if s.writeColdAuthError(c, err) {
				return
			}
			dbHits.Add(1)
			time.Sleep(2 * time.Millisecond)
			if rel != nil {
				rel(true)
			}
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_POOL_KEY", "项目 Key 无效")
			c.Abort()
		})

		const total = 200
		var wg sync.WaitGroup
		var code401, code429, codeOther atomic.Int64
		start := make(chan struct{})
		for i := range total {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				req := httptest.NewRequest(http.MethodPost, "/api/v1/pool/claim", nil)
				req.Header.Set("Authorization", fmt.Sprintf("Bearer pool_bad_concurrent_%04d", idx))
				req.RemoteAddr = "203.0.113.55:50000"
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				switch rec.Code {
				case http.StatusUnauthorized:
					code401.Add(1)
				case http.StatusTooManyRequests:
					code429.Add(1)
				default:
					codeOther.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()

		if codeOther.Load() != 0 {
			t.Fatalf("unexpected status codes: %d", codeOther.Load())
		}
		if dbHits.Load() > 120 {
			t.Fatalf("concurrent bad tokens bypassed auth_failure 120/min DB cap: dbHits=%d", dbHits.Load())
		}
		if code401.Load() > 120 {
			t.Fatalf("concurrent bad tokens exceeded 120 401 cap: 401=%d 429=%d", code401.Load(), code429.Load())
		}
		if code401.Load()+code429.Load() != total || code429.Load() < total-120 {
			t.Fatalf("unexpected totals: 401=%d 429=%d total=%d", code401.Load(), code429.Load(), total)
		}
		t.Logf("[BAD_TOKEN_COLD_BURST] total=%d dbHits=%d 401=%d 429=%d", total, dbHits.Load(), code401.Load(), code429.Load())
	})

	t.Run("in_memory_and_negative_cache_200_bad_tokens", func(t *testing.T) {
		s := &Server{
			logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:                  time.Now,
			externalAPILimiter:   newWindowLimiter(10000, time.Minute),
			coldAuthLimiter:      newWindowLimiter(120, time.Minute),
			coldAuthCleanLimiter: newWindowLimiter(3000, time.Minute),
			coldAuthSem:          make(chan struct{}, 32),
		}
		if err := config.NormalizePublicRateLimit(&s.cfg); err != nil {
			t.Fatal(err)
		}

		r := gin.New()
		r.GET("/api/v1/otp", s.publicRateLimit("otp"), func(c *gin.Context) {
			// Simulate warm-cache alias metadata hit with invalid HMAC signature.
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "API Key 无效")
		})

		const total = 200
		var wg sync.WaitGroup
		var code401, code429, reasonAuthFail atomic.Int64
		start := make(chan struct{})
		for i := range total {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/otp?token=ica_1_forged_%04d_xxxxxxxxxxxx", idx), nil)
				req.RemoteAddr = "203.0.113.56:50000"
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				switch rec.Code {
				case http.StatusUnauthorized:
					code401.Add(1)
				case http.StatusTooManyRequests:
					code429.Add(1)
					if rec.Header().Get("X-RateLimit-Reason") == "public_auth_failure" {
						reasonAuthFail.Add(1)
					}
				}
			}(i)
		}
		close(start)
		wg.Wait()

		if code401.Load() != 120 || code429.Load() != 80 || reasonAuthFail.Load() != 80 {
			t.Fatalf("expected 120x401 + 80x429(public_auth_failure), got 401=%d 429=%d reason=%d",
				code401.Load(), code429.Load(), reasonAuthFail.Load())
		}
	})
}

func TestWaitPoolIntentTimeoutRespectsAdaptiveLimiter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origAuth := poolIntentAuthClientFunc
	origLease := poolIntentGetLeaseFunc
	origAlias := poolIntentGetAliasFunc
	origResolve := poolIntentResolveFunc
	origFallback := poolIntentFallbackPollInterval
	t.Cleanup(func() {
		poolIntentAuthClientFunc = origAuth
		poolIntentGetLeaseFunc = origLease
		poolIntentGetAliasFunc = origAlias
		poolIntentResolveFunc = origResolve
		poolIntentFallbackPollInterval = origFallback
	})

	var resolveCalls atomic.Int64
	poolIntentAuthClientFunc = func(_ *Server, _ context.Context, _ string) (store.PoolClient, error) {
		return store.PoolClient{ID: "proj-1", Project: "test"}, nil
	}
	poolIntentGetLeaseFunc = func(_ *Server, _ context.Context, leaseID, _ string) (store.PoolLease, error) {
		return store.PoolLease{ID: leaseID, AliasID: 1}, nil
	}
	poolIntentGetAliasFunc = func(_ *Server, _ context.Context, aliasID int64) (domain.Alias, error) {
		return domain.Alias{ID: aliasID, AccountID: 1}, nil
	}
	poolIntentResolveFunc = func(_ *Server, _ context.Context, _, intentID string) (store.PoolIntent, error) {
		resolveCalls.Add(1)
		return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "waiting"}, nil
	}
	poolIntentFallbackPollInterval = 2 * time.Second

	// Tiny congested limiter with capacity 1 so once the waiter suspends its
	// slot and another holder claims it, timeout resume cannot steal a slot.
	exec := &AdaptiveLimiter{
		permitWindow: permitWindow{limit: 1, autoGrowCap: 1},
		minLimit:     1,
		maxLimit:     1,
	}
	exec.congested = true
	waiters := NewWaiterLimiter()
	s := &Server{
		logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:                   time.Now,
		sharedMailboxReceiver: true,
		pickupExecution:       exec,
		pickupWaiters:         waiters,
	}
	gate := &pickupAdmissionGate{
		shared:       true,
		dynamicExec:  exec,
		dynamicWait:  waiters,
		queueTimeout: 40 * time.Millisecond,
	}
	s.setPickupAdmissionGate(gate)

	changesCh := make(chan struct{})
	s.SetMailboxChanges(func(int64) (<-chan struct{}, time.Duration) {
		return changesCh, time.Second
	})

	parked := make(chan struct{})
	releaseHolder := make(chan struct{})
	holderDone := make(chan struct{})
	s.SetAliasDemandSync(func(context.Context, int64) error {
		return nil
	})

	r := gin.New()
	r.GET("/api/v1/pool/intents/:intentID", func(c *gin.Context) {
		c.Set("pool_client", store.PoolClient{ID: "proj-1", Project: "test"})
		rel, ok := s.acquireGateAdmission(c, gate, true, true)
		if !ok {
			return
		}
		defer rel()
		// Occupy the sole execution slot as soon as waitPoolIntent suspends it,
		// and hold it until ServeHTTP finishes so timeout resume sees congestion.
		go func() {
			defer close(holderDone)
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				_, inUse := exec.Stats()
				if inUse == 0 {
					holderRel, ok, _ := exec.Acquire(context.Background(), "other-peer")
					if ok {
						close(parked)
						<-releaseHolder
						holderRel()
						return
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
			close(parked)
		}()
		s.waitPoolIntent(c, store.PoolIntent{ID: "intent-1", LeaseID: "lease-1", Status: "waiting"}, 120*time.Millisecond, false)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/pool/intents/intent-1", nil)
	req.Header.Set("Authorization", "Bearer pool_valid_intent")
	req.RemoteAddr = "198.247.0.153:40001"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	<-parked
	close(releaseHolder)
	<-holderDone
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 degraded snapshot on congested wait timeout, got %d body=%s", rec.Code, rec.Body.String())
	}
	if calls := resolveCalls.Load(); calls != 1 {
		t.Fatalf("waitPoolIntent bypassed AdaptiveLimiter on timeout: resolveCalls=%d want 1", calls)
	}
}

func TestElasticAdaptiveCongestionProtectsPeers(t *testing.T) {
	l := &AdaptiveLimiter{
		permitWindow: permitWindow{limit: 100, autoGrowCap: 2048},
		minLimit:     32,
		maxLimit:     2048,
	}
	// Healthy: single client smoothly auto-grows past initial limit without rejection.
	releases := make([]func(), 0, 120)
	for range 120 {
		rel, ok, reason := l.Acquire(t.Context(), "single-heavy-client")
		if !ok {
			t.Fatalf("healthy auto-grow failed: %s", reason)
		}
		releases = append(releases, rel)
	}
	limitBefore, _ := l.Stats()
	if limitBefore <= 100 {
		t.Fatalf("expected auto-grow past 100, got %d", limitBefore)
	}
	for _, rel := range releases {
		rel()
	}

	// Simulate real DB congestion: limiter marks congested and shrinks multiplicatively.
	l.adjust(time.Now(), sql.DBStats{MaxOpenConnections: 100, InUse: 92}, 0, false)
	limitCongested, _ := l.Stats()
	if limitCongested >= limitBefore {
		t.Fatalf("expected shrink on DB congestion: before=%d after=%d", limitBefore, limitCongested)
	}
	// Under congestion, a heavy peer is capped at 70% so another peer still gets admitted.
	heavyCap := limitCongested * 70 / 100
	held := make([]func(), 0, heavyCap)
	for i := range heavyCap {
		rel, ok, reason := l.Acquire(t.Context(), "heavy")
		if !ok {
			t.Fatalf("heavy acquire %d/%d failed: %s", i+1, heavyCap, reason)
		}
		held = append(held, rel)
	}
	if _, ok, reason := l.Acquire(t.Context(), "heavy"); ok || reason != "client_concurrency" {
		t.Fatalf("expected client_concurrency under congestion, got ok=%v reason=%q", ok, reason)
	}
	relOther, ok, reason := l.Acquire(t.Context(), "other-peer")
	if !ok {
		t.Fatalf("peer starved under congestion: %s", reason)
	}
	relOther()
	for _, rel := range held {
		rel()
	}
}

func TestSingleInstanceLocalPublishLeaseAndDrainMutex(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("read_only_public_route_allowlist", func(t *testing.T) {
		r := gin.New()
		var got bool
		check := func(admin bool) gin.HandlerFunc {
			return func(c *gin.Context) {
				got = isReadOnlyPublicPublicationRoute(c, admin)
				c.Status(http.StatusNoContent)
			}
		}
		allowRoutes := []string{
			"/api/v1/otp",
			"/api/v1/mail/latest",
			"/api/v1/mail/recent",
			"/api/v1/inbox",
			"/inbox/view",
			"/api/v1/pool/leases/:leaseID/code",
			"/api/v1/pool/quota",
			"/api/v1/pool/capabilities",
			"/api/v1/pool/intents/:intent_id",
		}
		for _, p := range allowRoutes {
			r.GET(p, check(false))
		}
		// Never allowlisted: credential-bearing GET, POSTs, OAuth2 token, admin routes.
		r.GET("/api/v1/pool/leases/:leaseID", check(false))
		r.POST("/api/v1/pool/claim", check(false))
		r.POST("/oauth2/v2.0/token", check(false))
		r.GET("/admin/api/v1/aliases", check(true))

		for _, tc := range []struct {
			method string
			path   string
			want   bool
		}{
			{http.MethodGet, "/api/v1/otp", true},
			{http.MethodGet, "/api/v1/mail/latest", true},
			{http.MethodGet, "/api/v1/mail/recent", true},
			{http.MethodGet, "/api/v1/inbox", true},
			{http.MethodGet, "/inbox/view", true},
			{http.MethodGet, "/api/v1/pool/leases/l1/code", true},
			{http.MethodGet, "/api/v1/pool/quota", true},
			{http.MethodGet, "/api/v1/pool/capabilities", true},
			{http.MethodGet, "/api/v1/pool/intents/int1", true},
			{http.MethodGet, "/api/v1/pool/leases/l1", false},
			{http.MethodPost, "/api/v1/pool/claim", false},
			{http.MethodPost, "/oauth2/v2.0/token", false},
			{http.MethodGet, "/admin/api/v1/aliases", false},
		} {
			got = !tc.want
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if got != tc.want {
				t.Fatalf("%s %s: isReadOnlyPublicPublicationRoute=%v want %v", tc.method, tc.path, got, tc.want)
			}
		}
	})

	t.Run("local_inflight_and_drain_mutual_exclusion", func(t *testing.T) {
		st := &store.Store{}
		st.SetLocalPublishFastPathForTest(true)
		t.Cleanup(st.ResetLocalPublishFastPathForTest)

		s := &Server{
			store:  st,
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:    time.Now,
		}
		if !s.isSingleRuntimeInstance() {
			t.Fatal("expected single runtime instance enabled")
		}

		// Acquire local in-flight publication for alias:42.
		relInFlight, acquired, draining := s.tryAcquireLocalPublishLease([]string{"alias:42", "client:proj-1"}, time.Now().Add(4*time.Second))
		if !acquired || draining {
			t.Fatalf("tryAcquireLocalPublishLease failed unexpectedly: acquired=%v draining=%v", acquired, draining)
		}

		// Concurrent pool rotation (ClaimPool / ActPoolLease) on alias:42 MUST see local read as busy.
		if _, busy := st.LockLocalPublishScopesForMutation([]string{"alias:42"}); busy != "alias:42" {
			t.Fatalf("expected store mutation lock busy for alias:42, got %q", busy)
		}

		// Unrelated scope drain succeeds immediately without blocking on alias:42.
		endOther := st.BeginLocalPublishDrain([]string{"alias:99"})
		if err := s.waitLocalPublishDrain(context.Background(), []string{"alias:99"}); err != nil {
			t.Fatalf("unrelated drain should succeed immediately: %v", err)
		}
		endOther()

		// Overlapping scope drain MUST block until relInFlight() completes.
		drainEntered := make(chan struct{})
		drainDone := make(chan error, 1)
		endDrain42 := st.BeginLocalPublishDrain([]string{"alias:42"})
		go func() {
			close(drainEntered)
			drainDone <- s.waitLocalPublishDrain(context.Background(), []string{"alias:42"})
		}()
		<-drainEntered

		// While drain is active, new local publish on alias:42 MUST be rejected as draining.
		if _, acq, isDraining := s.tryAcquireLocalPublishLease([]string{"alias:42"}, time.Now().Add(4*time.Second)); acq || !isDraining {
			t.Fatalf("expected draining rejection during active drain, got acquired=%v draining=%v", acq, isDraining)
		}
		// Drain must still be waiting on the in-flight request.
		select {
		case err := <-drainDone:
			t.Fatalf("drain returned while local in-flight publication was still active: %v", err)
		case <-time.After(30 * time.Millisecond):
		}

		// Releasing in-flight immediately wakes the drain.
		relInFlight()
		select {
		case err := <-drainDone:
			if err != nil {
				t.Fatalf("drain failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("drain did not wake after local in-flight release")
		}
		endDrain42()

		// After drain ends, wildcard "*" drain must also block any scope.
		relWild, acqWild, drainWild := s.tryAcquireLocalPublishLease([]string{"alias:7"}, time.Now().Add(4*time.Second))
		if !acqWild || drainWild {
			t.Fatalf("re-acquire after drain failed: acquired=%v draining=%v", acqWild, drainWild)
		}
		endWild := st.BeginLocalPublishDrain([]string{"*"})
		wildDone := make(chan error, 1)
		go func() {
			wildDone <- s.waitLocalPublishDrain(context.Background(), []string{"*"})
		}()
		select {
		case err := <-wildDone:
			t.Fatalf("wildcard drain returned before alias:7 released: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
		relWild()
		select {
		case err := <-wildDone:
			if err != nil {
				t.Fatalf("wildcard drain failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("wildcard drain did not wake after alias:7 released")
		}
		endWild()

		// Multi-instance mode disables single-instance flag cleanly and falls back to PG lease (draining=false).
		st.SetLocalPublishFastPathForTest(false)
		if s.isSingleRuntimeInstance() {
			t.Fatal("expected single runtime instance disabled in multi-instance mode")
		}
		if _, acqMulti, drainMulti := s.tryAcquireLocalPublishLease([]string{"alias:7"}, time.Now().Add(4*time.Second)); acqMulti || drainMulti {
			t.Fatalf("expected multi-instance fallback, got acquired=%v draining=%v", acqMulti, drainMulti)
		}
	})
}

func TestWaitPoolIntentNoSpinOnZeroWaitDelayAndSkipsIdleSync(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origAuth := poolIntentAuthClientFunc
	origLease := poolIntentGetLeaseFunc
	origAlias := poolIntentGetAliasFunc
	origResolve := poolIntentResolveFunc
	origFallback := poolIntentFallbackPollInterval
	origRevalidate := poolIntentAuthRevalidateInterval
	t.Cleanup(func() {
		poolIntentAuthClientFunc = origAuth
		poolIntentGetLeaseFunc = origLease
		poolIntentGetAliasFunc = origAlias
		poolIntentResolveFunc = origResolve
		poolIntentFallbackPollInterval = origFallback
		poolIntentAuthRevalidateInterval = origRevalidate
	})

	// Set revalidation interval tiny so resolve/sync consumes it before waitDelay
	// calculation (historically triggering waitDelay == 0 spin skipping slot suspend).
	poolIntentAuthRevalidateInterval = 15 * time.Millisecond
	poolIntentFallbackPollInterval = 25 * time.Millisecond

	var (
		resolveCalls atomic.Int64
		syncCalls    atomic.Int64
		slotSeenZero atomic.Int64
		mu           sync.Mutex
		changesCh    = make(chan struct{})
	)
	exec := &AdaptiveLimiter{
		permitWindow: permitWindow{limit: 4, autoGrowCap: 4},
		minLimit:     4,
		maxLimit:     4,
	}
	waiters := NewWaiterLimiter()
	s := &Server{
		logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:                   time.Now,
		sharedMailboxReceiver: true,
		pickupExecution:       exec,
		pickupWaiters:         waiters,
	}
	gate := &pickupAdmissionGate{
		shared:       true,
		dynamicExec:  exec,
		dynamicWait:  waiters,
		queueTimeout: time.Second,
	}
	s.setPickupAdmissionGate(gate)
	s.SetMailboxChanges(func(int64) (<-chan struct{}, time.Duration) {
		mu.Lock()
		ch := changesCh
		mu.Unlock()
		return ch, time.Second
	})
	s.SetAliasDemandSync(func(_ context.Context, _ int64) error {
		syncCalls.Add(1)
		// Sleep longer than poolIntentAuthRevalidateInterval on first iteration to
		// guarantee lastAuthAt is stale when entering waitDelay calculation.
		time.Sleep(20 * time.Millisecond)
		return nil
	})
	poolIntentAuthClientFunc = func(_ *Server, _ context.Context, _ string) (store.PoolClient, error) {
		return store.PoolClient{ID: "proj-1", Project: "test"}, nil
	}
	poolIntentGetLeaseFunc = func(_ *Server, _ context.Context, leaseID, _ string) (store.PoolLease, error) {
		return store.PoolLease{ID: leaseID, AliasID: 7}, nil
	}
	poolIntentGetAliasFunc = func(_ *Server, _ context.Context, aliasID int64) (domain.Alias, error) {
		return domain.Alias{ID: aliasID, AccountID: 9}, nil
	}
	poolIntentResolveFunc = func(_ *Server, _ context.Context, _, intentID string) (store.PoolIntent, error) {
		n := resolveCalls.Add(1)
		// Trigger a real mailbox change after 2 idle fallback ticks (resolve #3)
		// so we verify: iter1 syncs, idle fallback wakes DO NOT sync, changed wake DOES sync.
		if n == 3 {
			go func() {
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				close(changesCh)
				changesCh = make(chan struct{})
				mu.Unlock()
			}()
		}
		if n >= 5 {
			return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "matched"}, nil
		}
		return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "waiting"}, nil
	}

	// Background probe verifying the execution slot is actually suspended during wait.
	probeStop := make(chan struct{})
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-probeStop:
				return
			case <-ticker.C:
				if _, inUse := exec.Stats(); inUse == 0 {
					slotSeenZero.Add(1)
				}
			}
		}
	}()

	r := gin.New()
	r.GET("/api/v1/pool/intents/:intent_id", func(c *gin.Context) {
		c.Set("pool_client", store.PoolClient{ID: "proj-1", Project: "test"})
		rel, ok := s.acquireGateAdmission(c, gate, true, true)
		if !ok {
			return
		}
		defer rel()
		s.waitPoolIntent(c, store.PoolIntent{ID: "intent-1", LeaseID: "lease-1", Status: "waiting"}, 600*time.Millisecond, false)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/pool/intents/intent-1", nil)
	req.Header.Set("Authorization", "Bearer pool_valid_intent")
	req.RemoteAddr = "198.247.0.153:40002"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	close(probeStop)
	<-probeDone

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if slotSeenZero.Load() == 0 {
		t.Fatal("waitPoolIntent spun without suspending execution slot when auth window elapsed")
	}
	// Only Iter 1 (firstIter) triggers demandAliasSync; idle fallback ticks and
	// sibling-alias mailbox change wakeups must NOT trigger redundant IMAP syncs
	// because ResolvePoolIntent already re-read the DB on wakeup.
	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 demandAliasSync call (first iter only), got %d (resolves=%d)", got, resolveCalls.Load())
	}
}
