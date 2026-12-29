package mail

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestEgressPacerErrAttributes(t *testing.T) {
	if ErrEgressPaced.Error() == "" {
		t.Fatal("ErrEgressPaced.Error() must be non-empty")
	}
	var netErr net.Error
	if !errors.As(ErrEgressPaced, &netErr) {
		t.Fatal("ErrEgressPaced must satisfy net.Error")
	}
	if !netErr.Temporary() {
		t.Fatal("ErrEgressPaced.Temporary() = false, want true")
	}
	if netErr.Timeout() {
		t.Fatal("ErrEgressPaced.Timeout() = true, want false (must never trigger network_timeout self-heal)")
	}
	if isTimeoutError(ErrEgressPaced) {
		t.Fatal("isTimeoutError(ErrEgressPaced) = true, want false")
	}
	wrapped := fmt.Errorf("connect IMAP: %w", ErrEgressPaced)
	if !errors.Is(wrapped, ErrEgressPaced) {
		t.Fatal("wrapped ErrEgressPaced must match errors.Is")
	}
	if isTimeoutError(wrapped) {
		t.Fatal("isTimeoutError(wrapped ErrEgressPaced) = true, want false")
	}
}

func TestEgressPacerKeyRedactsCredentials(t *testing.T) {
	key, isProxy := EgressKeyForProxy(nil)
	if key != "direct" || isProxy {
		t.Fatalf("nil proxy = (%q, %v), want (\"direct\", false)", key, isProxy)
	}
	key, isProxy = EgressKeyForProxy(&netproxy.Config{})
	if key != "direct" || isProxy {
		t.Fatalf("empty proxy = (%q, %v), want (\"direct\", false)", key, isProxy)
	}

	p1 := &netproxy.Config{Endpoint: "http://alice:SuperSecretPass123@203.0.113.10:8080"}
	p2 := &netproxy.Config{Endpoint: "203.0.113.10:8080:bob:AnotherPass456"}
	p3 := &netproxy.Config{Endpoint: "socks5://alice:SuperSecretPass123@203.0.113.10:1080"}
	p4 := &netproxy.Config{
		Endpoint: "http://alice:SuperSecretPass123@203.0.113.10:8080",
		Upstream: "socks5://upuser:UpSecret789@198.51.100.2:1080",
	}

	k1, proxy1 := EgressKeyForProxy(p1)
	k2, proxy2 := EgressKeyForProxy(p2)
	k3, proxy3 := EgressKeyForProxy(p3)
	k4, proxy4 := EgressKeyForProxy(p4)

	if !proxy1 || !proxy2 || !proxy3 || !proxy4 {
		t.Fatalf("expected all proxy configs to report isProxy=true, got %v %v %v %v", proxy1, proxy2, proxy3, proxy4)
	}
	if k1 != k2 {
		t.Fatalf("same proxy endpoint with different credentials must share egressKey: %q != %q", k1, k2)
	}
	if k1 == k3 || k1 == k4 {
		t.Fatalf("distinct proxy routes must have distinct egressKeys: k1=%q k3=%q k4=%q", k1, k3, k4)
	}
	for _, k := range []string{k1, k2, k3, k4} {
		if !strings.HasPrefix(k, "egress:") {
			t.Fatalf("expected egress: prefix, got %q", k)
		}
		for _, secret := range []string{"alice", "bob", "SuperSecretPass123", "AnotherPass456", "UpSecret789", "203.0.113.10", "198.51.100.2"} {
			if strings.Contains(k, secret) {
				t.Fatalf("egressKey %q leaked sensitive substring %q", k, secret)
			}
		}
	}

	// CNIMAPDirect bypasses default proxy for CN hosts and falls back to direct key.
	cnSettings := fetchSettings{
		proxy:            p1,
		proxyFromDefault: true,
		cnIMAPDirect:     true,
	}
	cnKey, cnIsProxy := resolveIMAPEgressKey("imap.mail.icloud.com.cn", cnSettings)
	if cnKey != "direct" || cnIsProxy {
		t.Fatalf("CN direct bypass = (%q, %v), want (\"direct\", false)", cnKey, cnIsProxy)
	}
	globalKey, globalIsProxy := resolveIMAPEgressKey("imap.mail.me.com", cnSettings)
	if globalKey != k1 || !globalIsProxy {
		t.Fatalf("global host with default proxy = (%q, %v), want (%q, true)", globalKey, globalIsProxy, k1)
	}
}

func TestEgressPacerDefaultConfigValues(t *testing.T) {
	cfg := DefaultEgressPacerConfig()
	if cfg.ProxyMinInterval != 500*time.Millisecond || cfg.ProxyMaxJitter != 150*time.Millisecond || cfg.ProxyBurst != 3 {
		t.Fatalf("unexpected default proxy pacer config: %+v", cfg)
	}
	if cfg.DirectMinInterval != 250*time.Millisecond || cfg.DirectMaxJitter != 80*time.Millisecond || cfg.DirectBurst != 4 {
		t.Fatalf("unexpected default direct pacer config: %+v", cfg)
	}
	if cfg.MaxWait != 15*time.Second || cfg.MaxThrottleInterval != 10*time.Second {
		t.Fatalf("unexpected default wait/throttle bounds: %+v", cfg)
	}
	if cfg.HalfOpenInterval != 30*time.Second || cfg.HalfOpenBurst != 1 {
		t.Fatalf("unexpected default half_open config: %+v", cfg)
	}
	if cfg.MaxBuckets != 2048 || cfg.RecoverySuccesses != 20 {
		t.Fatalf("unexpected default bucket/recovery config: %+v", cfg)
	}
}

func TestEgressPacerColdDialSmoothingProxyVsDirect(t *testing.T) {
	p := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval:  60 * time.Millisecond,
		ProxyMaxJitter:    15 * time.Millisecond,
		ProxyBurst:        2,
		DirectMinInterval: 30 * time.Millisecond,
		DirectMaxJitter:   10 * time.Millisecond,
		DirectBurst:       3,
		MaxWait:           2 * time.Second,
	})
	ctx := context.Background()

	// Proxy route: burst=2 pass immediately, 3rd & 4th pace at >= 60ms intervals.
	var proxyTimes []time.Time
	start := time.Now()
	for i := 0; i < 4; i++ {
		if err := p.Wait(ctx, "proxy:aaa", true); err != nil {
			t.Fatalf("proxy Wait #%d: %v", i, err)
		}
		proxyTimes = append(proxyTimes, time.Now())
	}
	if d := proxyTimes[1].Sub(start); d > 35*time.Millisecond {
		t.Fatalf("proxy burst (2) took %v, expected immediate admission", d)
	}
	if d := proxyTimes[2].Sub(proxyTimes[1]); d < 50*time.Millisecond {
		t.Fatalf("proxy 3rd cold dial gap = %v, want >= 50ms (minInterval 60ms)", d)
	}
	// Check cumulative span from burst end to absorb OS timer wakeup jitter on
	// the 3rd dial without weakening the 2*60ms GCRA pacing invariant.
	if d := proxyTimes[3].Sub(proxyTimes[1]); d < 110*time.Millisecond {
		t.Fatalf("proxy 3rd+4th cold dial cumulative span = %v, want >= 110ms (2*60ms)", d)
	}

	// Direct route is independent from proxy route and uses burst=3 + 30ms spacing.
	var directTimes []time.Time
	dStart := time.Now()
	for i := 0; i < 5; i++ {
		if err := p.Wait(ctx, "direct", false); err != nil {
			t.Fatalf("direct Wait #%d: %v", i, err)
		}
		directTimes = append(directTimes, time.Now())
	}
	if d := directTimes[2].Sub(dStart); d > 35*time.Millisecond {
		t.Fatalf("direct burst (3) took %v, expected immediate admission", d)
	}
	if d := directTimes[3].Sub(directTimes[2]); d < 22*time.Millisecond {
		t.Fatalf("direct 4th cold dial gap = %v, want >= 22ms (minInterval 30ms)", d)
	}
	if d := directTimes[4].Sub(directTimes[2]); d < 52*time.Millisecond {
		t.Fatalf("direct 4th+5th cold dial cumulative span = %v, want >= 52ms (2*30ms)", d)
	}

	// Verify GCRA reserves under mutex and sleeps OUTSIDE mutex: two distinct
	// egress keys waiting concurrently must complete in parallel, not serially.
	p2 := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval: 120 * time.Millisecond,
		ProxyBurst:       1,
		DisableJitter:    true,
		MaxWait:          2 * time.Second,
	})
	_ = p2.Wait(ctx, "proxy:k1", true)
	_ = p2.Wait(ctx, "proxy:k2", true)

	parStart := time.Now()
	var wg sync.WaitGroup
	wg.Add(2)
	for _, k := range []string{"proxy:k1", "proxy:k2"} {
		key := k
		go func() {
			defer wg.Done()
			if err := p2.Wait(ctx, key, true); err != nil {
				t.Errorf("concurrent Wait(%s): %v", key, err)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(parStart); elapsed >= 210*time.Millisecond {
		t.Fatalf("concurrent waits on distinct keys took %v, suggests lock was held while sleeping", elapsed)
	}
}

func TestEgressPacerBreakerOpenAndHalfOpen(t *testing.T) {
	t.Run("open_returns_ErrEgressPaced_immediately", func(t *testing.T) {
		p := NewEgressPacer(DefaultEgressPacerConfig())
		p.SetBreakerStateFunc(func(egressKey string) (string, time.Duration) {
			if egressKey == "proxy:tripped" {
				return "open", 30 * time.Second
			}
			return "closed", 0
		})
		start := time.Now()
		err := p.Wait(context.Background(), "proxy:tripped", true)
		if !errors.Is(err, ErrEgressPaced) {
			t.Fatalf("open breaker err = %v, want ErrEgressPaced", err)
		}
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Fatalf("open breaker should reject immediately, took %v", elapsed)
		}
		// Unrelated closed egress remains unaffected.
		if err := p.Wait(context.Background(), "proxy:healthy", true); err != nil {
			t.Fatalf("healthy egress unexpectedly blocked: %v", err)
		}
	})

	t.Run("half_open_defaults_to_1_per_30s_burst_1_and_recovers_on_closed", func(t *testing.T) {
		p := NewEgressPacer(DefaultEgressPacerConfig())
		var state atomic.Value
		state.Store("half_open")
		p.SetBreakerStateFunc(func(string) (string, time.Duration) {
			return state.Load().(string), 0
		})

		// First probe in half_open passes immediately (burst=1).
		if err := p.Wait(context.Background(), "proxy:ho", true); err != nil {
			t.Fatalf("first half_open probe failed: %v", err)
		}
		// Second immediate probe needs 30s > 15s maxWait -> immediate ErrEgressPaced.
		start := time.Now()
		err := p.Wait(context.Background(), "proxy:ho", true)
		if !errors.Is(err, ErrEgressPaced) {
			t.Fatalf("second half_open probe err = %v, want ErrEgressPaced", err)
		}
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Fatalf("second half_open probe should fail fast, took %v", elapsed)
		}

		// Once breaker transitions back to closed, normal traffic must not be stuck behind 30s half_open window.
		state.Store("closed")
		start = time.Now()
		if err := p.Wait(context.Background(), "proxy:ho", true); err != nil {
			t.Fatalf("closed egress after half_open failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Fatalf("closed egress waited %v after half_open, want immediate admission", elapsed)
		}
	})

	t.Run("half_open_pacing_interval", func(t *testing.T) {
		p := NewEgressPacer(EgressPacerConfig{
			ProxyMinInterval: 10 * time.Millisecond,
			ProxyBurst:       3,
			HalfOpenInterval: 70 * time.Millisecond,
			HalfOpenBurst:    1,
			MaxWait:          time.Second,
			DisableJitter:    true,
		})
		p.SetBreakerStateFunc(func(string) (string, time.Duration) {
			return "half_open", 0
		})
		if err := p.Wait(context.Background(), "proxy:ho2", true); err != nil {
			t.Fatalf("probe 1: %v", err)
		}
		start := time.Now()
		if err := p.Wait(context.Background(), "proxy:ho2", true); err != nil {
			t.Fatalf("probe 2: %v", err)
		}
		if elapsed := time.Since(start); elapsed < 55*time.Millisecond {
			t.Fatalf("half_open probe 2 waited %v, want ~70ms", elapsed)
		}
	})
}

func TestEgressPacerObserveThrottleAndSuccessRecovery(t *testing.T) {
	p := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval:    40 * time.Millisecond,
		ProxyBurst:          3,
		MaxThrottleInterval: 200 * time.Millisecond, // floor = 200ms (rateScale = 0.2)
		MaxWait:             2 * time.Second,
		RecoverySuccesses:   20,
		DisableJitter:       true,
	})
	ctx := context.Background()
	const key = "proxy:adaptive"

	// Initialize bucket with isProxy=true.
	if err := p.Wait(ctx, key, true); err != nil {
		t.Fatalf("initial Wait: %v", err)
	}

	// 1. ObserveThrottle halves rate (40ms -> 80ms) and honors retryAfter.
	p.ObserveThrottle(key, 90*time.Millisecond)
	start := time.Now()
	if err := p.Wait(ctx, key, true); err != nil {
		t.Fatalf("Wait after throttle retryAfter: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 75*time.Millisecond {
		t.Fatalf("Wait did not respect retryAfter=90ms: waited %v", elapsed)
	}
	// Next call must observe halved rate (80ms interval, burst suppressed to 1).
	// Measure cumulative span from start (retryAfter 90ms + halved 80ms = 170ms)
	// so OS wakeup jitter on the first timer cannot eat into the second interval.
	if err := p.Wait(ctx, key, true); err != nil {
		t.Fatalf("second Wait after throttle: %v", err)
	}
	if totalElapsed := time.Since(start); totalElapsed < 155*time.Millisecond {
		t.Fatalf("retryAfter + halved rate cumulative span = %v, want >= 155ms (90ms + 80ms)", totalElapsed)
	}

	// 2. Repeated ObserveThrottle clamps at MaxThrottleInterval (200ms, never slower).
	for i := 0; i < 10; i++ {
		p.ObserveThrottle(key, 0)
	}
	p.mu.Lock()
	b := p.buckets[key]
	gotScale := b.rateScale
	p.mu.Unlock()
	const wantMinScale = float64(40*time.Millisecond) / float64(200*time.Millisecond) // 0.2
	if gotScale < wantMinScale-1e-9 || gotScale > wantMinScale+1e-9 {
		t.Fatalf("clamped rateScale = %v, want %v", gotScale, wantMinScale)
	}

	// 3. ObserveSuccess: 19 successes must NOT recover yet; 20th linearly adds +0.25.
	for i := 0; i < 19; i++ {
		p.ObserveSuccess(key)
	}
	p.mu.Lock()
	scaleAfter19 := p.buckets[key].rateScale
	p.mu.Unlock()
	if scaleAfter19 != gotScale {
		t.Fatalf("rateScale recovered early after 19 successes: got %v want %v", scaleAfter19, gotScale)
	}
	p.ObserveSuccess(key)
	p.mu.Lock()
	scaleAfter20 := p.buckets[key].rateScale
	p.mu.Unlock()
	if want := gotScale + 0.25; scaleAfter20 < want-1e-9 || scaleAfter20 > want+1e-9 {
		t.Fatalf("rateScale after 20 successes = %v, want %v", scaleAfter20, want)
	}

	// Mid-streak throttle resets consecutiveSuccess counter.
	for i := 0; i < 10; i++ {
		p.ObserveSuccess(key)
	}
	p.ObserveThrottle(key, 0)
	p.mu.Lock()
	streakAfterThrottle := p.buckets[key].consecutiveSuccess
	p.mu.Unlock()
	if streakAfterThrottle != 0 {
		t.Fatalf("consecutiveSuccess = %d after throttle, want 0", streakAfterThrottle)
	}

	// Enough 20-success streaks linearly recover back to full 1.0 baseline.
	for i := 0; i < 80; i++ {
		p.ObserveSuccess(key)
	}
	p.mu.Lock()
	recoveredScale := p.buckets[key].rateScale
	p.mu.Unlock()
	if recoveredScale != 1.0 {
		t.Fatalf("recovered rateScale = %v, want 1.0", recoveredScale)
	}

	// 4. Verify production default 10s/attempt floor for both proxy (500ms/10s=0.05) and direct (250ms/10s=0.025).
	pDefault := NewEgressPacer(DefaultEgressPacerConfig())
	_ = pDefault.Wait(ctx, "proxy:def", true)
	_ = pDefault.Wait(ctx, "direct", false)
	for i := 0; i < 12; i++ {
		pDefault.ObserveThrottle("proxy:def", 0)
		pDefault.ObserveThrottle("direct", 0)
	}
	pDefault.mu.Lock()
	proxyFloor := pDefault.buckets["proxy:def"].rateScale
	directFloor := pDefault.buckets["direct"].rateScale
	pDefault.mu.Unlock()
	if proxyFloor < 0.05-1e-9 || proxyFloor > 0.05+1e-9 {
		t.Fatalf("default proxy floor rateScale = %v, want 0.05 (10s/attempt)", proxyFloor)
	}
	if directFloor < 0.025-1e-9 || directFloor > 0.025+1e-9 {
		t.Fatalf("default direct floor rateScale = %v, want 0.025 (10s/attempt)", directFloor)
	}
}

func TestEgressPacerMaxWaitAndContextCancel(t *testing.T) {
	p := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval: 200 * time.Millisecond,
		ProxyBurst:       1,
		MaxWait:          250 * time.Millisecond,
		DisableJitter:    true,
	})

	// 1st passes immediately (nextPermitAt = t0 + 200ms).
	if err := p.Wait(context.Background(), "proxy:cap", true); err != nil {
		t.Fatalf("wait 1: %v", err)
	}
	p.mu.Lock()
	permitAfter1 := p.buckets["proxy:cap"].nextPermitAt
	p.mu.Unlock()

	// Reserve 2nd asynchronously (waits 200ms, advances nextPermitAt = t0 + 400ms).
	done2 := make(chan error, 1)
	go func() {
		done2 <- p.Wait(context.Background(), "proxy:cap", true)
	}()
	// Wait deterministically for goroutine 2 to claim its GCRA reservation before
	// issuing the 3rd request, eliminating scheduler startup races under load.
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		advanced := p.buckets["proxy:cap"].nextPermitAt.After(permitAfter1)
		p.mu.Unlock()
		if advanced {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for 2nd Wait to reserve GCRA slot")
		}
		time.Sleep(time.Millisecond)
	}

	// 3rd would wait ~390ms > 250ms MaxWait -> immediate ErrEgressPaced, without advancing nextPermitAt.
	start := time.Now()
	err := p.Wait(context.Background(), "proxy:cap", true)
	if !errors.Is(err, ErrEgressPaced) {
		t.Fatalf("over-MaxWait err = %v, want ErrEgressPaced", err)
	}
	if elapsed := time.Since(start); elapsed > 60*time.Millisecond {
		t.Fatalf("over-MaxWait should fail fast, took %v", elapsed)
	}
	if err := <-done2; err != nil {
		t.Fatalf("wait 2 failed: %v", err)
	}

	// Outer ctx cancellation while waiting must return ctx.Err(), NOT ErrEgressPaced.
	pCancel := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval: 300 * time.Millisecond,
		ProxyBurst:       1,
		MaxWait:          2 * time.Second,
		DisableJitter:    true,
	})
	_ = pCancel.Wait(context.Background(), "proxy:cancel", true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	err = pCancel.Wait(ctx, "proxy:cancel", true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Wait err = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrEgressPaced) {
		t.Fatal("outer ctx cancel must not be misclassified as ErrEgressPaced")
	}
}

func TestEgressPacerBucketLRUEviction(t *testing.T) {
	p := NewEgressPacer(EgressPacerConfig{
		DirectMinInterval: 5 * time.Millisecond,
		DirectBurst:       4,
		MaxBuckets:        3,
		DisableJitter:     true,
	})
	ctx := context.Background()
	for _, k := range []string{"k1", "k2", "k3"} {
		if err := p.Wait(ctx, k, false); err != nil {
			t.Fatalf("Wait(%s): %v", k, err)
		}
	}
	// Touch k1 so k2 becomes the least-recently-used bucket.
	if err := p.Wait(ctx, "k1", false); err != nil {
		t.Fatalf("touch k1: %v", err)
	}
	// Inserting k4 must evict k2 while keeping k1, k3, k4.
	if err := p.Wait(ctx, "k4", false); err != nil {
		t.Fatalf("Wait(k4): %v", err)
	}
	if got := p.BucketCount(); got != 3 {
		t.Fatalf("BucketCount() = %d, want 3", got)
	}
	p.mu.Lock()
	_, hasK1 := p.buckets["k1"]
	_, hasK2 := p.buckets["k2"]
	_, hasK3 := p.buckets["k3"]
	_, hasK4 := p.buckets["k4"]
	p.mu.Unlock()
	if !hasK1 || hasK2 || !hasK3 || !hasK4 {
		t.Fatalf("unexpected LRU bucket retention: k1=%v k2=%v k3=%v k4=%v (want true, false, true, true)", hasK1, hasK2, hasK3, hasK4)
	}
}

func startMockPreauthIMAP(t *testing.T, loginDelay time.Duration) (archiveIMAPDial, *atomic.Int32) {
	t.Helper()
	var dials atomic.Int32
	dial := func(ctx context.Context, address, serverName string, settings fetchSettings) (*imapclient.Client, error) {
		dials.Add(1)
		clientConn, serverConn := net.Pipe()
		t.Cleanup(func() { _ = serverConn.Close() })
		_ = serverConn.SetDeadline(time.Now().Add(5 * time.Second))
		go func() {
			defer serverConn.Close()
			_, _ = fmt.Fprint(serverConn, "* OK [CAPABILITY IMAP4rev1 IDLE] ready\r\n")
			r := bufio.NewReader(serverConn)
			var idleTag string
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				trimmed := strings.TrimSpace(line)
				if trimmed == "DONE" {
					_, _ = fmt.Fprintf(serverConn, "%s OK idle terminated\r\n", idleTag)
					idleTag = ""
					continue
				}
				tag, cmd, _ := strings.Cut(trimmed, " ")
				switch {
				case strings.HasPrefix(cmd, "LOGIN "):
					if loginDelay > 0 {
						time.Sleep(loginDelay)
					}
					_, _ = fmt.Fprintf(serverConn, "%s OK [CAPABILITY IMAP4rev1 IDLE] logged in\r\n", tag)
				case strings.HasPrefix(cmd, "EXAMINE"), strings.HasPrefix(cmd, "SELECT"):
					_, _ = fmt.Fprintf(serverConn, "* 0 EXISTS\r\n* OK [UIDVALIDITY 11] ok\r\n* OK [UIDNEXT 1] ok\r\n%s OK selected\r\n", tag)
				case cmd == "IDLE":
					idleTag = tag
					_, _ = fmt.Fprint(serverConn, "+ idling\r\n")
				default:
					_, _ = fmt.Fprintf(serverConn, "%s OK\r\n", tag)
				}
			}
		}()
		wrapped := &idleDeadlineConn{Conn: clientConn}
		if settings.connection != nil {
			settings.connection.mu.Lock()
			settings.connection.conn = wrapped
			settings.connection.mu.Unlock()
		}
		return imapclient.New(wrapped, nil), nil
	}
	return dial, &dials
}

func TestEgressPacerIntegrationHotReuseZeroCostAndSetupBudgetNotBurned(t *testing.T) {
	origDialer := archiveIMAPDialer
	dial, dials := startMockPreauthIMAP(t, 25*time.Millisecond)
	archiveIMAPDialer = dial
	t.Cleanup(func() { archiveIMAPDialer = origDialer })

	f := NewFetcher()
	defer f.Close()
	f.SetEgressPacerConfig(EgressPacerConfig{
		DirectMinInterval: 220 * time.Millisecond,
		DirectBurst:       1,
		MaxWait:           2 * time.Second,
		DisableJitter:     true,
	})

	// 1. Account 201 cold dial consumes burst=1 immediately.
	settings1 := f.settings()
	settings1.timeout = 120 * time.Millisecond // setupBudget = 120ms (< 220ms pacer wait!)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	lease1, err := acquireArchiveLease(ctx, 201, "imap.example.test:993", "imap.example.test", "u1", "secret", settings1)
	if err != nil {
		t.Fatalf("first cold dial failed: %v", err)
	}
	if lease1.reused {
		lease1.release(false)
		t.Fatal("first cold dial unexpectedly reported reused=true")
	}
	lease1.release(true)

	// 2. Account 202 cold dial on same direct egress must wait ~220ms in egressPacer.
	// Because egressPacer.Wait runs BEFORE startSetupBudget(), the 120ms setupBudget
	// must NOT be burned during the 220ms pacer wait, and the 25ms login must succeed!
	start2 := time.Now()
	lease2, err := acquireArchiveLease(ctx, 202, "imap.example.test:993", "imap.example.test", "u2", "secret", settings1)
	if err != nil {
		t.Fatalf("second cold dial failed (pacer wait must not burn setupBudget): %v", err)
	}
	elapsed2 := time.Since(start2)
	if elapsed2 < 180*time.Millisecond {
		t.Fatalf("second cold dial finished in %v, expected >= 180ms pacer delay", elapsed2)
	}
	lease2.release(true)
	if got := dials.Load(); got != 2 {
		t.Fatalf("dial count = %d, want 2", got)
	}

	// 3. Hot connection reuse pays ZERO pacer cost: even if breaker flips to "open",
	// reusing account 201's hot client succeeds immediately with 0 extra dials.
	var breakerOpen atomic.Bool
	breakerOpen.Store(true)
	f.SetEgressBreakerStateFunc(func(string) (string, time.Duration) {
		if breakerOpen.Load() {
			return "open", 30 * time.Second
		}
		return "closed", 0
	})

	hotStart := time.Now()
	hotLease, err := acquireArchiveLease(ctx, 201, "imap.example.test:993", "imap.example.test", "u1", "secret", f.settings())
	if err != nil {
		t.Fatalf("hot connection reuse should bypass open breaker/pacer, got %v", err)
	}
	if !hotLease.reused {
		hotLease.release(false)
		t.Fatal("expected hot connection reuse")
	}
	hotLease.release(true)
	if elapsed := time.Since(hotStart); elapsed > 50*time.Millisecond {
		t.Fatalf("hot connection reuse took %v, want immediate", elapsed)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("hot reuse must not dial: dial count = %d, want 2", got)
	}

	// 4. Cold dial for WatchMailbox uses the exact same Fetcher egressPacer:
	// while breaker is open, cold WatchMailbox returns ErrEgressPaced without dialing.
	coldAcct := domain.Account{
		ID:           203,
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: "idle-cold@example.test",
	}
	err = f.WatchMailbox(ctx, coldAcct, "secret", nil)
	if !errors.Is(err, ErrEgressPaced) {
		t.Fatalf("WatchMailbox cold dial under open breaker = %v, want ErrEgressPaced", err)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("WatchMailbox under open breaker should not dial: dial count = %d, want 2", got)
	}

	// Meanwhile WatchMailbox reusing account 201's hot client enters IDLE even under open breaker!
	hotWatchAcct := domain.Account{
		ID:           201,
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: "u1",
	}
	watchCtx, watchCancel := context.WithTimeout(ctx, 180*time.Millisecond)
	defer watchCancel()
	err = f.WatchMailbox(watchCtx, hotWatchAcct, "secret", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WatchMailbox hot reuse err = %v, want context.DeadlineExceeded when watchCtx expires", err)
	}
	if got := dials.Load(); got != 2 {
		t.Fatalf("WatchMailbox hot reuse must not dial: dial count = %d, want 2", got)
	}
}

func TestConnectionPoolDynamicCapacityAndO1LRU(t *testing.T) {
	t.Run("dynamic_capacity_bounds", func(t *testing.T) {
		capVal := dynamicMaxPooledAccounts()
		if capVal < minPooledAccounts || capVal > maxPooledAccountsCap {
			t.Fatalf("dynamicMaxPooledAccounts() = %d, want in [%d, %d]", capVal, minPooledAccounts, maxPooledAccountsCap)
		}
		var rl syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err == nil && rl.Cur > 0 {
			want := maxPooledAccountsCap
			if rl.Cur < uint64(maxPooledAccountsCap)*100/pooledAccountsNofilePct+1 {
				want = int(rl.Cur) * pooledAccountsNofilePct / 100
				if want < minPooledAccounts {
					want = minPooledAccounts
				}
			}
			if capVal != want {
				t.Fatalf("dynamicMaxPooledAccounts() = %d, want %d (RLIMIT_NOFILE=%d)", capVal, want, rl.Cur)
			}
		}
	})

	t.Run("lru_eviction_order_and_move_to_front", func(t *testing.T) {
		p := &connectionPool{maxAccounts: 3}
		defer p.close()

		s1, err := p.acquire(1, false)
		if err != nil {
			t.Fatalf("acquire 1: %v", err)
		}
		s2, err := p.acquire(2, false)
		if err != nil {
			t.Fatalf("acquire 2: %v", err)
		}
		s3, err := p.acquire(3, false)
		if err != nil {
			t.Fatalf("acquire 3: %v", err)
		}

		// Touch account 1 via lease+unpin so 1 moves to front and 2 becomes oldest.
		got1, unpin1, err := p.lease(1)
		if err != nil || got1 != s1 {
			t.Fatalf("lease 1 = (%v, %v), want s1", got1, err)
		}
		unpin1()

		// Acquiring account 4 must evict account 2 (oldest idle), keeping 1, 3, 4.
		if _, err := p.acquire(4, false); err != nil {
			t.Fatalf("acquire 4: %v", err)
		}
		p.mu.Lock()
		_, has1 := p.sessions[1]
		_, has2 := p.sessions[2]
		_, has3 := p.sessions[3]
		_, has4 := p.sessions[4]
		lruLen := p.lru.Len()
		mapLen := len(p.sessions)
		p.mu.Unlock()
		if !has1 || has2 || !has3 || !has4 {
			t.Fatalf("LRU eviction mismatch: has1=%v has2=%v has3=%v has4=%v", has1, has2, has3, has4)
		}
		if lruLen != mapLen || lruLen != 3 {
			t.Fatalf("LRU invariant broken: lru.Len()=%d len(sessions)=%d", lruLen, mapLen)
		}
		if s2.ctx.Err() == nil {
			t.Fatal("evicted session s2 must be closed")
		}
		if s3.ctx.Err() != nil {
			t.Fatal("retained session s3 must stay open")
		}
	})

	t.Run("bounded_tail_stale_sweep_and_fallback_scan_past_16_busy", func(t *testing.T) {
		// Create 20 accounts where the oldest 18 are actively pinned/watching
		// and account 19 is idle. Full-pool acquire must scan past the 16 busy
		// tail elements and evict the idle session instead of returning Busy.
		p := &connectionPool{maxAccounts: 20}
		defer p.close()

		var unpins []func()
		defer func() {
			for _, u := range unpins {
				u()
			}
		}()
		for id := int64(1); id <= 18; id++ {
			_, unpin, err := p.lease(id)
			if err != nil {
				t.Fatalf("lease %d: %v", id, err)
			}
			unpins = append(unpins, unpin)
		}
		idle19, err := p.acquire(19, false)
		if err != nil {
			t.Fatalf("acquire 19: %v", err)
		}
		_, unpin20, err := p.lease(20)
		if err != nil {
			t.Fatalf("lease 20: %v", err)
		}
		unpins = append(unpins, unpin20)

		// Now pool is full (20/20); tail 18 are pinned, 19 is idle, 20 is pinned.
		if _, err := p.acquire(21, true); err != nil {
			t.Fatalf("acquire 21 should evict idle 19 past 16 busy tail entries, got %v", err)
		}
		if idle19.ctx.Err() == nil {
			t.Fatal("expected idle session 19 to be evicted and closed")
		}
		// Now all 20 entries are pinned -> 22 must return ErrConnectionPoolBusy.
		if _, err := p.acquire(22, false); !errors.Is(err, ErrConnectionPoolBusy) {
			t.Fatalf("acquire 22 when all 20 pinned = %v, want ErrConnectionPoolBusy", err)
		}
	})

	t.Run("tail_stale_expired_sessions_retired_without_holding_lock", func(t *testing.T) {
		p := &connectionPool{maxAccounts: 10, ttl: time.Hour}
		defer p.close()

		var sessions []*activeConnection
		for id := int64(1); id <= 6; id++ {
			s, err := p.acquire(id, false)
			if err != nil {
				t.Fatalf("acquire %d: %v", id, err)
			}
			sessions = append(sessions, s)
		}
		// Mark the oldest 5 sessions expired; acquire must inspect at most 4 tail items per call.
		expiredAt := time.Now().Add(-2 * time.Hour)
		for i := 0; i < 5; i++ {
			sessions[i].mu.Lock()
			sessions[i].lastUsed = expiredAt
			sessions[i].mu.Unlock()
		}
		if _, err := p.acquire(7, false); err != nil {
			t.Fatalf("acquire 7: %v", err)
		}
		for i := 0; i < 4; i++ {
			if sessions[i].ctx.Err() == nil {
				t.Fatalf("tail expired session %d was not evicted on acquire", i+1)
			}
		}
		// The 5th oldest was beyond the bounded 4-item sweep and remains until next acquire.
		if sessions[4].ctx.Err() != nil {
			t.Fatal("session 5 was evicted despite 4-item bounded tail sweep")
		}
		if _, err := p.acquire(8, false); err != nil {
			t.Fatalf("acquire 8: %v", err)
		}
		if sessions[4].ctx.Err() == nil {
			t.Fatal("session 5 should be evicted on second acquire sweep")
		}
	})

	t.Run("concurrent_race_safety", func(t *testing.T) {
		f := NewFetcher()
		f.connections.maxAccounts = 16
		defer f.Close()

		var wg sync.WaitGroup
		const workers = 24
		const iters = 150
		for w := 0; w < workers; w++ {
			workerID := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					acctID := int64((workerID*13+i)%32 + 1)
					switch i % 7 {
					case 0:
						f.EvictAccountConnection(acctID)
					case 6:
						if workerID == 0 && i%28 == 6 {
							f.EvictAllConnections()
						}
					default:
						s, unpin, err := f.connections.lease(acctID)
						if err != nil {
							if !errors.Is(err, ErrConnectionPoolBusy) {
								t.Errorf("unexpected lease error: %v", err)
							}
							continue
						}
						// Simulate brief hot usage.
						s.mu.Lock()
						s.identity = sha256.Sum256([]byte(fmt.Sprintf("%d", acctID)))
						s.lastUsed = time.Now()
						s.mu.Unlock()
						unpin()
					}
				}
			}()
		}
		wg.Wait()

		f.connections.mu.Lock()
		lruLen := 0
		if f.connections.lru != nil {
			lruLen = f.connections.lru.Len()
		}
		mapLen := len(f.connections.sessions)
		f.connections.mu.Unlock()
		if lruLen != mapLen {
			t.Fatalf("post-race LRU invariant mismatch: lru.Len()=%d len(sessions)=%d", lruLen, mapLen)
		}
		if mapLen > 16 {
			t.Fatalf("pool size exceeded maxAccounts=16: got %d", mapLen)
		}
	})
}

func TestEgressPacerWaitCancelRollsBackReservation(t *testing.T) {
	p := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval: 10 * time.Millisecond,
		ProxyBurst:       1,
		HalfOpenInterval: 500 * time.Millisecond,
		HalfOpenBurst:    1,
		MaxWait:          800 * time.Millisecond,
		DisableJitter:    true,
	})
	p.SetBreakerStateFunc(func(string) (string, time.Duration) {
		return "half_open", 0
	})
	const key = "proxy:ho_cancel"
	// First probe succeeds immediately, advancing halfOpenPermitAt by +500ms.
	if err := p.Wait(context.Background(), key, true); err != nil {
		t.Fatalf("probe 1: %v", err)
	}
	// Second probe reserves the +500ms slot then cancels quickly.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := p.Wait(ctx, key, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled probe got %v, want deadline exceeded", err)
	}
	// Third probe must NOT see ErrEgressPaced (>800ms) caused by a leaked slot.
	if err := p.Wait(context.Background(), key, true); err != nil {
		t.Fatalf("subsequent probe after cancel failed: %v", err)
	}
}

func TestEgressPacerLRUProtectsActiveBackoffBuckets(t *testing.T) {
	now := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC)
	p := NewEgressPacer(EgressPacerConfig{
		DirectMinInterval:   100 * time.Millisecond,
		ProxyMinInterval:    100 * time.Millisecond,
		MaxThrottleInterval: 10 * time.Second,
		MaxBuckets:          8,
		DisableJitter:       true,
	})
	p.now = func() time.Time { return now }

	// Bucket 1: active cooldown + throttled rateScale (<1.0).
	p.ObserveThrottle("proxy:active-cooldown", 2*time.Minute)
	// Bucket 2: cooldown expired, but rateScale is still < 1.0 (active backoff).
	p.ObserveThrottle("proxy:active-scale", 10*time.Second)
	now = now.Add(20 * time.Second)

	// Fill remaining 6 slots with healthy normal buckets so the 2 active backoff buckets sit at LRU tail.
	for i := 1; i <= 6; i++ {
		key := fmt.Sprintf("proxy:normal-%d", i)
		if err := p.Wait(context.Background(), key, true); err != nil {
			t.Fatalf("wait %s: %v", key, err)
		}
	}

	// Add 2 more normal buckets -> must skip the 2 active backoff tail buckets and evict normal-1, normal-2.
	for i := 7; i <= 8; i++ {
		key := fmt.Sprintf("proxy:normal-%d", i)
		if err := p.Wait(context.Background(), key, true); err != nil {
			t.Fatalf("wait %s: %v", key, err)
		}
	}

	p.mu.Lock()
	_, hasCooldown := p.buckets["proxy:active-cooldown"]
	_, hasScale := p.buckets["proxy:active-scale"]
	_, hasNormal1 := p.buckets["proxy:normal-1"]
	_, hasNormal2 := p.buckets["proxy:normal-2"]
	bucketLen := len(p.buckets)
	lruLen := p.lru.Len()
	p.mu.Unlock()

	if !hasCooldown || !hasScale {
		t.Fatalf("active backoff buckets should be protected from eviction: hasCooldown=%v hasScale=%v", hasCooldown, hasScale)
	}
	if hasNormal1 || hasNormal2 {
		t.Fatalf("oldest non-backoff buckets should be evicted instead: hasNormal1=%v hasNormal2=%v", hasNormal1, hasNormal2)
	}
	if bucketLen != 8 || lruLen != 8 {
		t.Fatalf("bucket/LRU cap invariant broken: buckets=%d lru=%d", bucketLen, lruLen)
	}

	// Fallback test: when ALL buckets (or >32 tail buckets) are in active backoff, cap still holds by evicting oldest.
	p2 := NewEgressPacer(EgressPacerConfig{
		ProxyMinInterval:    100 * time.Millisecond,
		MaxThrottleInterval: 10 * time.Second,
		MaxBuckets:          34,
		DisableJitter:       true,
	})
	p2.now = func() time.Time { return now }
	for i := 1; i <= 34; i++ {
		p2.ObserveThrottle(fmt.Sprintf("proxy:throttled-%d", i), time.Minute)
	}
	// Adding a 35th bucket scans at most 32 tail buckets, finds none non-backoff, and falls back to evicting throttled-1.
	if err := p2.Wait(context.Background(), "proxy:new-35", true); err != nil {
		t.Fatalf("wait new-35: %v", err)
	}
	p2.mu.Lock()
	_, hasFirst := p2.buckets["proxy:throttled-1"]
	_, hasNew35 := p2.buckets["proxy:new-35"]
	p2Len := len(p2.buckets)
	p2LRULen := p2.lru.Len()
	p2.mu.Unlock()
	if hasFirst || !hasNew35 || p2Len != 34 || p2LRULen != 34 {
		t.Fatalf("all-backoff fallback eviction mismatch: hasFirst=%v hasNew35=%v len=%d lru=%d", hasFirst, hasNew35, p2Len, p2LRULen)
	}
}

func TestEgressPacerCancelRemovesDefaultZeroStateBucket(t *testing.T) {
	t.Run("normal_path_zero_state_removed_on_cancel", func(t *testing.T) {
		p := NewEgressPacer(EgressPacerConfig{
			ProxyMinInterval: 50 * time.Millisecond,
			ProxyBurst:       1,
			MaxWait:          time.Second,
			DisableJitter:    true,
		})
		p.SetBreakerStateFunc(func(string) (string, time.Duration) {
			return "closed", 250 * time.Millisecond
		})
		const key = "proxy:cancel-zero-normal"
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := p.Wait(ctx, key, true); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Wait err = %v, want DeadlineExceeded", err)
		}
		p.mu.Lock()
		_, exists := p.buckets[key]
		lruLen := p.lru.Len()
		p.mu.Unlock()
		if exists || lruLen != 0 {
			t.Fatalf("default zero-state bucket should be removed on cancel: exists=%v lruLen=%d", exists, lruLen)
		}
	})

	t.Run("half_open_path_zero_state_removed_on_cancel", func(t *testing.T) {
		p := NewEgressPacer(EgressPacerConfig{
			HalfOpenInterval: 200 * time.Millisecond,
			HalfOpenBurst:    1,
			MaxWait:          time.Second,
			DisableJitter:    true,
		})
		p.SetBreakerStateFunc(func(string) (string, time.Duration) {
			return "half_open", 250 * time.Millisecond
		})
		const key = "proxy:cancel-zero-halfopen"
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := p.Wait(ctx, key, true); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Wait err = %v, want DeadlineExceeded", err)
		}
		p.mu.Lock()
		_, exists := p.buckets[key]
		lruLen := p.lru.Len()
		p.mu.Unlock()
		if exists || lruLen != 0 {
			t.Fatalf("half_open default zero-state bucket should be removed on cancel: exists=%v lruLen=%d", exists, lruLen)
		}
	})

	t.Run("non_zero_bucket_retained_on_cancel", func(t *testing.T) {
		p := NewEgressPacer(EgressPacerConfig{
			ProxyMinInterval: 300 * time.Millisecond,
			ProxyBurst:       1,
			MaxWait:          time.Second,
			DisableJitter:    true,
		})
		const key = "proxy:cancel-nonzero"
		// First call succeeds immediately and populates nextPermitAt + hasBase.
		if err := p.Wait(context.Background(), key, true); err != nil {
			t.Fatalf("first wait: %v", err)
		}
		// Second call waits ~300ms and cancels -> rolls back reservation but keeps non-zero bucket.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := p.Wait(ctx, key, true); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("second wait err = %v, want DeadlineExceeded", err)
		}
		p.mu.Lock()
		b, exists := p.buckets[key]
		lruLen := p.lru.Len()
		hasBase := exists && b.hasBase
		p.mu.Unlock()
		if !exists || !hasBase || lruLen != 1 {
			t.Fatalf("non-zero bucket must be retained after cancel: exists=%v hasBase=%v lruLen=%d", exists, hasBase, lruLen)
		}
	})
}
