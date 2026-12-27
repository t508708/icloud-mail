package httpserver

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

func TestAdaptiveLimiterResize(t *testing.T) {
	for _, n := range []int{500, 1000} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			l := &AdaptiveLimiter{permitWindow: permitWindow{limit: n}, minLimit: 32, maxLimit: 2 * n}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var ready, done sync.WaitGroup
			ready.Add(n)
			start := make(chan struct{})
			for i := range n {
				done.Go(func() {
					release, ok, reason := l.Acquire(ctx, strconv.Itoa(i))
					ready.Done()
					if !ok {
						t.Errorf("acquire: %s", reason)
						return
					}
					<-start
					release()
					release()
				})
			}
			ready.Wait()
			l.adjust(time.Now(), sql.DBStats{}, 0, false)
			if limit, used := l.Stats(); limit <= n || used != n {
				t.Errorf("growth %d/%d", used, limit)
			}
			l.adjust(time.Now(), sql.DBStats{MaxOpenConnections: 10, InUse: 9}, 0, false)
			if limit, used := l.Stats(); limit >= n || used != n {
				t.Errorf("shrink %d/%d", used, limit)
			}
			close(start)
			for i := range 12 {
				l.adjust(time.Now(), sql.DBStats{}, 0, i%2 == 0)
			}
			done.Wait()
			if _, used := l.Stats(); used != 0 {
				t.Fatalf("leaked %d", used)
			}
		})
	}
}

func TestAdaptiveLimiterClientFairness(t *testing.T) {
	l := &AdaptiveLimiter{permitWindow: permitWindow{limit: 100}}
	for range 70 {
		release, ok, reason := l.Acquire(t.Context(), "busy")
		if !ok {
			t.Fatalf("early refusal: %s", reason)
		}
		defer release()
	}
	if _, ok, reason := l.Acquire(t.Context(), "busy"); ok || reason != "client_concurrency" {
		t.Fatalf("busy: %v %q", ok, reason)
	}
	release, ok, reason := l.Acquire(t.Context(), "other")
	if !ok {
		t.Fatalf("other: %s", reason)
	}
	release()
}

func TestAdaptiveLimiterShutdown(t *testing.T) {
	shutdown := make(chan struct{})
	w := NewWaiterLimiter()
	l := startAdaptiveLimiter(nil, shutdown, w)
	close(shutdown)
	select {
	case <-l.done:
	case <-time.After(3 * time.Second):
		t.Fatal("observer still running")
	}
	if _, ok := w.Acquire(t.Context()); ok {
		t.Fatal("waiter admitted after shutdown")
	}
	if _, ok, reason := l.Acquire(t.Context(), "client"); ok || reason != "closed" {
		t.Fatal("execution admitted after shutdown")
	}
}

func TestWaiterLimiterSuspendResume(t *testing.T) {
	const n = 1000
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	s := &Server{sharedMailboxReceiver: true, pickupExecution: &AdaptiveLimiter{permitWindow: permitWindow{limit: 128}}, pickupWaiters: &WaiterLimiter{permitWindow{limit: n}}}
	engine := gin.New()
	var parked, done sync.WaitGroup
	parked.Add(n)
	wake := make(chan struct{})
	for i := range n {
		done.Go(func() {
			c := gin.CreateTestContextOnly(httptest.NewRecorder(), engine)
			c.Request = httptest.NewRequestWithContext(ctx, "GET", "/api/v1/otp?wait_seconds=15", nil)
			c.Request.RemoteAddr = fmt.Sprintf("192.0.%d.%d:80", i/256, i%256)
			release, ok := s.acquirePickupWaitAdmission(c)
			if !ok {
				parked.Done()
				t.Error("waiter refused")
				return
			}
			defer release()
			resume := s.suspendPickupExecutionSlot(c)
			parked.Done()
			<-wake
			if !resume(ctx) || !c.GetBool(pickupAdmissionHeldSlotKey) {
				t.Error("resume failed")
				return
			}
			resume = s.suspendPickupExecutionSlot(c)
			if !resume(ctx) {
				t.Error("second resume failed")
			}
			release()
		})
	}
	parked.Wait()
	if _, used := s.pickupExecution.Stats(); used != 0 {
		t.Errorf("parked execution=%d", used)
	}
	if _, used := s.pickupWaiters.Stats(); used != n {
		t.Errorf("parked waiters=%d", used)
	}
	close(wake)
	done.Wait()
	if _, used := s.pickupExecution.Stats(); used != 0 {
		t.Fatalf("execution leak=%d", used)
	}
	if _, used := s.pickupWaiters.Stats(); used != 0 {
		t.Fatalf("waiter leak=%d", used)
	}
	if s.pickupExecution.emaRTT <= 0 {
		t.Fatal("no active samples")
	}
}

func TestAdaptiveLimiterCanceledResume(t *testing.T) {
	s := &Server{sharedMailboxReceiver: true, pickupExecution: &AdaptiveLimiter{permitWindow: permitWindow{limit: 1}}, pickupWaiters: &WaiterLimiter{permitWindow{limit: 1}}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/", nil)
	release, ok := s.acquirePickupWaitAdmission(c)
	if !ok {
		t.Fatal("admission failed")
	}
	resume := s.suspendPickupExecutionSlot(c)
	before := s.pickupExecution.emaRTT
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if resume(ctx) {
		t.Fatal("resumed after cancellation")
	}
	release()
	if resume(t.Context()) || s.pickupExecution.emaRTT != before {
		t.Fatal("completed request resumed or reported parked time")
	}
	if _, used := s.pickupWaiters.Stats(); used != 0 {
		t.Fatal("waiter leak")
	}
}

func TestAdaptivePoolClientRateAndBusy(t *testing.T) {
	s, _ := newRateTestServer(t)
	for i := range 1000 {
		if ok, _ := s.allowPoolClientRequest(store.PoolClient{ID: "project", RequestRate: 0}, i%2 == 0); !ok {
			t.Fatal("unlimited project throttled")
		}
	}
	r := rateTestRouter(s, 1)
	rateRequest(t, r, "POST", "pool/claim", "pool_valid", 204)
	if h := rateRequest(t, r, "POST", "pool/claim", "pool_valid", 429); h.Get("X-RateLimit-Reason") != "pool_client_rate" {
		t.Fatal(h)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("POST", "/api/v1/pool/claim", nil)
	s.poolError(c, fmt.Errorf("claim: %w", store.ErrPoolBusy))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || !strings.Contains(rec.Body.String(), "POOL_BUSY") {
		t.Fatalf("busy: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}

func TestAdaptivePickupStandardCooldown(t *testing.T) {
	s, _ := newRateTestServer(t)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("GET", "/api/v1/otp", nil)
	release, ok := s.beginMailboxPickup(c, 1, 1)
	if !ok {
		t.Fatal("initial admission")
	}
	release()
	if _, ok := s.beginMailboxPickup(c, 1, 1); ok || rec.Code != 429 || rec.Header().Get("X-RateLimit-Reason") != "mailbox_cooldown" {
		t.Fatalf("cooldown: %d %v", rec.Code, rec.Header())
	}
}

func TestPublicRateShardsConcurrent(t *testing.T) {
	var l publicRateLimiter
	var keys [64]string
	for i, missing := 0, len(keys); missing > 0; i++ {
		key := strconv.Itoa(i)
		if j := publicShard(key); keys[j] == "" {
			keys[j] = key
			missing--
		}
	}
	var wg sync.WaitGroup
	now := time.Now()
	for i, key := range keys {
		wg.Go(func() {
			for range 100 {
				l.take(now, key, keys[63-i], 600, 600, 600, 600)
				l.recordFailure(now, key)
				l.failureRetry(now, key, 120)
				l.recordNegativeToken(now, key)
				l.isNegativeToken(now, key)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shards stalled")
	}
	if got := publicRateBucketCount(&l); got != 64 {
		t.Fatal(got)
	}
}

func TestPublicRateNegativeOnlyAfterUnauthorized(t *testing.T) {
	s, now := newRateTestServer(t)
	r := gin.New()
	calls := 0
	r.GET("/api/v1/mail/latest", s.publicRateLimit("latest_mail"), func(c *gin.Context) {
		calls++
		if c.GetHeader("Authorization") == "Bearer icm_good" {
			c.Status(204)
			return
		}
		c.Status(401)
	})
	for range 2 {
		rateRequest(t, r, "GET", "mail/latest", "icm_good", 204)
	}
	if s.publicRates.isNegativeToken(*now, "icm_good") || s.publicRates.isNegativeToken(*now, "icm_fake") {
		t.Fatal("unexpected negative hit")
	}
	rateRequest(t, r, "GET", "mail/latest", "icm_fake", 401)
	*now = now.Add(1999 * time.Millisecond)
	rateRequest(t, r, "GET", "mail/latest", "icm_fake", 401)
	if calls != 3 {
		t.Fatalf("cached token reached auth: %d", calls)
	}
	*now = now.Add(time.Millisecond)
	rateRequest(t, r, "GET", "mail/latest", "icm_fake", 401)
	if calls != 4 {
		t.Fatalf("negative TTL extended: %d", calls)
	}
	for range 117 {
		rateRequest(t, r, "GET", "mail/latest", "icm_fake", 401)
	}
	if h := rateRequest(t, r, "GET", "mail/latest", "icm_fake", 429); h.Get("X-RateLimit-Reason") != "public_auth_failure" {
		t.Fatal(h)
	}
}

func TestPublicRateNegativeShardCapacity(t *testing.T) {
	var l publicRateLimiter
	now := time.Unix(1000, 0)
	var first string
	for i, n := 0, 0; n < 257; i++ {
		token := strconv.Itoa(i)
		if publicShard(publicRateFingerprint(token)) != 0 {
			continue
		}
		if n == 0 {
			first = token
		}
		l.recordNegativeToken(now.Add(time.Duration(n)*time.Millisecond), token)
		n++
	}
	if len(l.negative[0].items) != 256 || l.isNegativeToken(now.Add(time.Second), first) {
		t.Fatal("oldest negative token not evicted")
	}
}

func TestPermitWindowFIFONoThunderingHerdAndCancelRelay(t *testing.T) {
	t.Run("release_and_grow_wake_exact_fifo_count", func(t *testing.T) {
		w := &permitWindow{limit: 1}
		rel0, ok, _ := w.acquire(t.Context(), nil)
		if !ok {
			t.Fatal("initial acquire failed")
		}

		// Enqueue 4 waiters sequentially to establish deterministic FIFO order.
		const totalWaiters = 4
		acquired := make([]chan func(), totalWaiters)
		waitNodes := make([]*permitWaiter, totalWaiters)
		for i := range totalWaiters {
			acquired[i] = make(chan func(), 1)
			go func(idx int) {
				rel, ok, _ := w.acquire(t.Context(), nil)
				if ok {
					acquired[idx] <- rel
				}
			}(i)
			deadline := time.Now().Add(2 * time.Second)
			for {
				w.mu.Lock()
				cnt := 0
				for n := w.waitHead; n != nil; n = n.next {
					if cnt == i {
						waitNodes[i] = n
					}
					cnt++
				}
				w.mu.Unlock()
				if cnt == i+1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("waiter %d did not enqueue", i)
				}
				time.Sleep(time.Millisecond)
			}
		}

		// Releasing 1 permit wakes ONLY waiter 0; waiters 1..3 stay asleep (no thundering herd).
		rel0()
		var relW0 func()
		select {
		case relW0 = <-acquired[0]:
		case <-time.After(2 * time.Second):
			t.Fatal("waiter 0 not woken in FIFO order")
		}
		for i := 1; i < totalWaiters; i++ {
			select {
			case <-waitNodes[i].ch:
				t.Fatalf("thundering herd: waiter %d was woken on single release", i)
			default:
			}
		}

		// Growing limit by 2 wakes ONLY waiters 1 and 2, leaving waiter 3 asleep.
		w.mu.Lock()
		w.limit += 2
		w.wakeLocked(2)
		w.mu.Unlock()

		var relW1, relW2 func()
		for idx, dst := range map[int]*func(){1: &relW1, 2: &relW2} {
			select {
			case *dst = <-acquired[idx]:
			case <-time.After(2 * time.Second):
				t.Fatalf("waiter %d not woken on +2 growth", idx)
			}
		}
		select {
		case <-waitNodes[3].ch:
			t.Fatal("thundering herd: waiter 3 was woken when only 2 permits were added")
		default:
		}

		// Release one permit -> waiter 3 wakes and succeeds.
		relW0()
		select {
		case relW3 := <-acquired[3]:
			relW1()
			relW2()
			relW3()
		case <-time.After(2 * time.Second):
			t.Fatal("waiter 3 not woken after release")
		}
		if _, used := w.Stats(); used != 0 {
			t.Fatalf("permit leak: used=%d", used)
		}
	})

	t.Run("canceled_head_waiter_relays_wakeup_without_deadlock", func(t *testing.T) {
		w := &permitWindow{limit: 1}
		rel0, ok, _ := w.acquire(t.Context(), nil)
		if !ok {
			t.Fatal("initial acquire failed")
		}

		ctx1, cancel1 := context.WithCancel(t.Context())
		done1 := make(chan bool, 1)
		go func() {
			rel, ok, _ := w.acquire(ctx1, nil)
			if ok && rel != nil {
				rel()
			}
			done1 <- ok
		}()
		deadline := time.Now().Add(2 * time.Second)
		for {
			w.mu.Lock()
			hasOne := w.waitHead != nil
			w.mu.Unlock()
			if hasOne {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("waiter 1 did not enqueue")
			}
			time.Sleep(time.Millisecond)
		}

		done2 := make(chan func(), 1)
		go func() {
			rel, ok, _ := w.acquire(t.Context(), nil)
			if ok {
				done2 <- rel
			}
		}()
		deadline = time.Now().Add(2 * time.Second)
		for {
			w.mu.Lock()
			hasTwo := w.waitHead != nil && w.waitHead.next != nil
			w.mu.Unlock()
			if hasTwo {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("waiter 2 did not enqueue")
			}
			time.Sleep(time.Millisecond)
		}

		// Cancel waiter 1 and release permit concurrently; waiter 2 must NEVER starve.
		cancel1()
		rel0()

		select {
		case <-done1:
		case <-time.After(2 * time.Second):
			t.Fatal("waiter 1 stuck")
		}
		select {
		case rel2 := <-done2:
			rel2()
		case <-time.After(2 * time.Second):
			t.Fatal("waiter 2 starved after waiter 1 canceled during wakeup")
		}
		if _, used := w.Stats(); used != 0 {
			t.Fatalf("permit leak: used=%d", used)
		}
	})

	t.Run("close_wakes_all_blocked_waiters", func(t *testing.T) {
		w := &permitWindow{limit: 1}
		rel0, ok, _ := w.acquire(t.Context(), nil)
		if !ok {
			t.Fatal("initial acquire failed")
		}
		const n = 8
		var woken atomic.Int32
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, ok, reason := w.acquire(t.Context(), nil); !ok && reason == "closed" {
					woken.Add(1)
				}
			}()
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			w.mu.Lock()
			cnt := 0
			for p := w.waitHead; p != nil; p = p.next {
				cnt++
			}
			w.mu.Unlock()
			if cnt == n {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("only %d/%d waiters queued", cnt, n)
			}
			time.Sleep(time.Millisecond)
		}
		w.Close()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Close did not wake all waiters")
		}
		rel0()
		if woken.Load() != n {
			t.Fatalf("expected %d closed wakes, got %d", n, woken.Load())
		}
	})
}

func TestCgroupMemoryMaxCacheTTL(t *testing.T) {
	dir := t.TempDir()
	memFile := filepath.Join(dir, "memory.max")
	origPath := cgroupMemoryMaxPath
	cgroupMemoryMaxPath = memFile
	cgroupMemMaxCache.mu.Lock()
	cgroupMemMaxCache.checkedAt = time.Time{}
	cgroupMemMaxCache.limit = 0
	cgroupMemMaxCache.valid = false
	cgroupMemMaxCache.mu.Unlock()
	t.Cleanup(func() {
		cgroupMemoryMaxPath = origPath
		cgroupMemMaxCache.mu.Lock()
		cgroupMemMaxCache.checkedAt = time.Time{}
		cgroupMemMaxCache.limit = 0
		cgroupMemMaxCache.valid = false
		cgroupMemMaxCache.mu.Unlock()
	})

	if err := os.WriteFile(memFile, []byte("  1073741824 \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := time.Unix(5000, 0)
	got, valid := readCgroupMemoryMax(base)
	if !valid || got != 1073741824 {
		t.Fatalf("initial read got (%d, %v)", got, valid)
	}

	// Update underlying file; within 30s TTL cached value must be served without rereading.
	if err := os.WriteFile(memFile, []byte("2147483648\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotCached, validCached := readCgroupMemoryMax(base.Add(29 * time.Second))
	if !validCached || gotCached != 1073741824 {
		t.Fatalf("expected cached value within TTL, got (%d, %v)", gotCached, validCached)
	}

	// After 30s TTL expires, new value is picked up.
	gotRefreshed, validRefreshed := readCgroupMemoryMax(base.Add(30 * time.Second))
	if !validRefreshed || gotRefreshed != 2147483648 {
		t.Fatalf("expected refreshed value after TTL, got (%d, %v)", gotRefreshed, validRefreshed)
	}

	// Non-numeric ("max") and uint64 overflow must cleanly return false.
	for _, raw := range []string{"max\n", "  \n", "999999999999999999999999999\n", "18446744073709551616\n"} {
		if err := os.WriteFile(memFile, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if v, ok := readCgroupUint(memFile); ok {
			t.Fatalf("expected parse failure for %q, got %d", raw, v)
		}
	}
	if err := os.WriteFile(memFile, []byte("18446744073709551615\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, ok := readCgroupUint(memFile); !ok || v != ^uint64(0) {
		t.Fatalf("expected MaxUint64 parse success, got (%d, %v)", v, ok)
	}
}
