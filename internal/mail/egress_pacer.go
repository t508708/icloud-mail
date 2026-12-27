package mail

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/netproxy"
)

const (
	defaultPacerProxyMinInterval    = 500 * time.Millisecond
	defaultPacerProxyMaxJitter      = 150 * time.Millisecond
	defaultPacerProxyBurst          = 3
	defaultPacerDirectMinInterval   = 250 * time.Millisecond
	defaultPacerDirectMaxJitter     = 80 * time.Millisecond
	defaultPacerDirectBurst         = 4
	defaultPacerMaxWait             = 15 * time.Second
	defaultPacerMaxThrottleInterval = 10 * time.Second
	defaultPacerHalfOpenInterval    = 30 * time.Second
	defaultPacerHalfOpenBurst       = 1
	defaultPacerMaxBuckets          = 2048
	defaultPacerRecoverySuccesses   = 20
	defaultPacerRecoveryStep        = 0.25
	pacerEvictProtectScanLimit      = 32
)

// ErrEgressPaced indicates that a cold IMAP connection attempt was deferred
// locally by the egress pacer or an open egress circuit breaker.
// Timeout() intentionally returns false so callers never classify local pacing
// as an upstream network_timeout or trigger account_self_heal quarantine.
var ErrEgressPaced = egressPacedError{}

type egressPacedError struct{}

func (egressPacedError) Error() string   { return "IMAP egress cold-dial paced" }
func (egressPacedError) Temporary() bool { return true }
func (egressPacedError) Timeout() bool   { return false }

// EgressBreakerStateFunc returns the breaker state for a redacted egress key:
// "open", "half_open", or "closed"/"" along with an optional retry-after hint.
type EgressBreakerStateFunc func(egressKey string) (state string, retryAfter time.Duration)

// EgressPacerConfig configures cold-connection pacing per egress route.
type EgressPacerConfig struct {
	ProxyMinInterval    time.Duration
	ProxyMaxJitter      time.Duration
	ProxyBurst          int
	DirectMinInterval   time.Duration
	DirectMaxJitter     time.Duration
	DirectBurst         int
	MaxWait             time.Duration
	MaxThrottleInterval time.Duration
	HalfOpenInterval    time.Duration
	HalfOpenBurst       int
	MaxBuckets          int
	RecoverySuccesses   int
	DisableJitter       bool
}

// DefaultEgressPacerConfig returns the production defaults for IMAP cold-dial pacing.
func DefaultEgressPacerConfig() EgressPacerConfig {
	return EgressPacerConfig{
		ProxyMinInterval:    defaultPacerProxyMinInterval,
		ProxyMaxJitter:      defaultPacerProxyMaxJitter,
		ProxyBurst:          defaultPacerProxyBurst,
		DirectMinInterval:   defaultPacerDirectMinInterval,
		DirectMaxJitter:     defaultPacerDirectMaxJitter,
		DirectBurst:         defaultPacerDirectBurst,
		MaxWait:             defaultPacerMaxWait,
		MaxThrottleInterval: defaultPacerMaxThrottleInterval,
		HalfOpenInterval:    defaultPacerHalfOpenInterval,
		HalfOpenBurst:       defaultPacerHalfOpenBurst,
		MaxBuckets:          defaultPacerMaxBuckets,
		RecoverySuccesses:   defaultPacerRecoverySuccesses,
	}
}

func normalizeEgressPacerConfig(cfg EgressPacerConfig) EgressPacerConfig {
	proxyIntervalSet := cfg.ProxyMinInterval > 0
	directIntervalSet := cfg.DirectMinInterval > 0
	if !proxyIntervalSet {
		cfg.ProxyMinInterval = defaultPacerProxyMinInterval
	}
	if cfg.DisableJitter || cfg.ProxyMaxJitter < 0 {
		cfg.ProxyMaxJitter = 0
	} else if cfg.ProxyMaxJitter == 0 && !proxyIntervalSet {
		cfg.ProxyMaxJitter = defaultPacerProxyMaxJitter
	}
	if cfg.ProxyBurst <= 0 {
		cfg.ProxyBurst = defaultPacerProxyBurst
	}
	if !directIntervalSet {
		cfg.DirectMinInterval = defaultPacerDirectMinInterval
	}
	if cfg.DisableJitter || cfg.DirectMaxJitter < 0 {
		cfg.DirectMaxJitter = 0
	} else if cfg.DirectMaxJitter == 0 && !directIntervalSet {
		cfg.DirectMaxJitter = defaultPacerDirectMaxJitter
	}
	if cfg.DirectBurst <= 0 {
		cfg.DirectBurst = defaultPacerDirectBurst
	}
	if cfg.MaxWait <= 0 {
		cfg.MaxWait = defaultPacerMaxWait
	}
	if cfg.MaxThrottleInterval <= 0 {
		cfg.MaxThrottleInterval = defaultPacerMaxThrottleInterval
	}
	if cfg.HalfOpenInterval <= 0 {
		cfg.HalfOpenInterval = defaultPacerHalfOpenInterval
	}
	if cfg.HalfOpenBurst <= 0 {
		cfg.HalfOpenBurst = defaultPacerHalfOpenBurst
	}
	if cfg.MaxBuckets <= 0 {
		cfg.MaxBuckets = defaultPacerMaxBuckets
	}
	if cfg.RecoverySuccesses <= 0 {
		cfg.RecoverySuccesses = defaultPacerRecoverySuccesses
	}
	return cfg
}

type egressBucket struct {
	key                string
	elem               *list.Element
	nextPermitAt       time.Time // GCRA theoretical arrival time (normal mode)
	halfOpenPermitAt   time.Time // GCRA theoretical arrival time (half_open mode)
	cooldownUntil      time.Time
	rateScale          float64 // (0, 1], 1.0 = full baseline rate
	consecutiveSuccess int
	isProxy            bool
	hasBase            bool
}

// EgressPacer smooths cold IMAP connection starts per egress route using GCRA
// time reservations with bounded LRU buckets. It never sleeps while holding its
// mutex and is bypassed completely for hot connection reuse.
type EgressPacer struct {
	mu           sync.Mutex
	cfg          EgressPacerConfig
	breakerState EgressBreakerStateFunc
	buckets      map[string]*egressBucket
	lru          *list.List
	now          func() time.Time
	jitter       func(max time.Duration) time.Duration
}

// NewEgressPacer constructs an EgressPacer with normalized configuration.
func NewEgressPacer(cfg EgressPacerConfig) *EgressPacer {
	return &EgressPacer{
		cfg:     normalizeEgressPacerConfig(cfg),
		buckets: make(map[string]*egressBucket),
		lru:     list.New(),
		now:     time.Now,
		jitter:  defaultPacerJitter,
	}
}

func defaultPacerJitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(max) + 1))
}

func (p *EgressPacer) initLocked() {
	if p.buckets == nil {
		p.buckets = make(map[string]*egressBucket)
	}
	if p.lru == nil {
		p.lru = list.New()
	}
	if p.cfg.MaxBuckets <= 0 {
		p.cfg = normalizeEgressPacerConfig(p.cfg)
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.jitter == nil {
		p.jitter = defaultPacerJitter
	}
}

// SetBreakerStateFunc installs an optional circuit-breaker state probe.
func (p *EgressPacer) SetBreakerStateFunc(fn EgressBreakerStateFunc) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.initLocked()
	p.breakerState = fn
	p.mu.Unlock()
}

// UpdateConfig replaces the pacer configuration while preserving breaker hooks
// and active bucket state (evicting excess idle buckets if MaxBuckets shrank).
func (p *EgressPacer) UpdateConfig(cfg EgressPacerConfig) {
	if p == nil {
		return
	}
	norm := normalizeEgressPacerConfig(cfg)
	p.mu.Lock()
	p.initLocked()
	p.cfg = norm
	now := p.now()
	for len(p.buckets) > p.cfg.MaxBuckets {
		if !p.evictOneBucketLocked(now) {
			break
		}
	}
	p.mu.Unlock()
}

// BucketCount reports the number of tracked egress buckets.
func (p *EgressPacer) BucketCount() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	n := len(p.buckets)
	p.mu.Unlock()
	return n
}

func normalizeEgressKey(egressKey string) string {
	key := strings.TrimSpace(egressKey)
	if key == "" {
		return "direct"
	}
	return key
}

func (b *egressBucket) isActiveBackoff(now time.Time) bool {
	if b == nil {
		return false
	}
	return b.rateScale < 1.0 || (!b.cooldownUntil.IsZero() && now.Before(b.cooldownUntil))
}

func (b *egressBucket) isDefaultZeroState() bool {
	if b == nil {
		return false
	}
	return b.rateScale == 1.0 &&
		!b.hasBase &&
		b.cooldownUntil.IsZero() &&
		b.nextPermitAt.IsZero() &&
		b.halfOpenPermitAt.IsZero()
}

func (p *EgressPacer) evictOneBucketLocked(now time.Time) bool {
	back := p.lru.Back()
	if back == nil {
		return false
	}
	victimElem := back
	scanned := 0
	for elem := back; elem != nil && scanned < pacerEvictProtectScanLimit; elem = elem.Prev() {
		b := elem.Value.(*egressBucket)
		if !b.isActiveBackoff(now) {
			victimElem = elem
			break
		}
		scanned++
	}
	victim := victimElem.Value.(*egressBucket)
	p.lru.Remove(victimElem)
	victim.elem = nil
	delete(p.buckets, victim.key)
	return true
}

func (p *EgressPacer) getOrCreateBucketLocked(key string, now time.Time) *egressBucket {
	if b, ok := p.buckets[key]; ok {
		if b.elem != nil {
			p.lru.MoveToFront(b.elem)
		}
		return b
	}
	for len(p.buckets) >= p.cfg.MaxBuckets {
		if !p.evictOneBucketLocked(now) {
			break
		}
	}
	b := &egressBucket{
		key:       key,
		rateScale: 1.0,
	}
	b.elem = p.lru.PushFront(b)
	p.buckets[key] = b
	return b
}

func (p *EgressPacer) minRateScaleLocked(baseInterval time.Duration) float64 {
	if baseInterval <= 0 || p.cfg.MaxThrottleInterval <= 0 {
		return 1.0
	}
	scale := float64(baseInterval) / float64(p.cfg.MaxThrottleInterval)
	if scale > 1.0 {
		return 1.0
	}
	if scale <= 0 {
		return 0.001
	}
	return scale
}

// Wait reserves the next cold-dial slot for egressKey using GCRA and waits
// outside the mutex until the reserved time or ctx cancellation.
func (p *EgressPacer) Wait(ctx context.Context, egressKey string, isProxy bool) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key := normalizeEgressKey(egressKey)

	p.mu.Lock()
	p.initLocked()
	breakerFn := p.breakerState
	p.mu.Unlock()

	var breakerState string
	var breakerRetryAfter time.Duration
	if breakerFn != nil {
		breakerState, breakerRetryAfter = breakerFn(key)
		breakerState = strings.ToLower(strings.TrimSpace(breakerState))
		if breakerState == "open" {
			return ErrEgressPaced
		}
	}

	p.mu.Lock()
	p.initLocked()
	now := p.now()
	maxWait := p.cfg.MaxWait
	b := p.getOrCreateBucketLocked(key, now)

	var (
		waitDur        time.Duration
		isHalfOpen     bool
		prevPermit     time.Time
		reservedPermit time.Time
		prevHasBase    bool
		prevIsProxy    bool
	)
	if breakerState == "half_open" {
		isHalfOpen = true
		prevPermit = b.halfOpenPermitAt
		interval := p.cfg.HalfOpenInterval
		burst := p.cfg.HalfOpenBurst
		if burst < 1 {
			burst = 1
		}
		burstTol := time.Duration(burst-1) * interval
		tat := b.halfOpenPermitAt
		if tat.IsZero() || tat.Before(now) {
			tat = now
		}
		earliest := tat.Add(-burstTol)
		if breakerRetryAfter > 0 {
			if hint := now.Add(breakerRetryAfter); hint.After(earliest) {
				earliest = hint
			}
		}
		if b.cooldownUntil.After(earliest) {
			earliest = b.cooldownUntil
		}
		waitAt := earliest
		if waitAt.Before(now) {
			waitAt = now
		}
		waitDur = waitAt.Sub(now)
		if waitDur > maxWait {
			p.mu.Unlock()
			return ErrEgressPaced
		}
		if waitDur == 0 {
			b.halfOpenPermitAt = tat.Add(interval)
		} else {
			b.halfOpenPermitAt = waitAt.Add(burstTol).Add(interval)
		}
		reservedPermit = b.halfOpenPermitAt
	} else {
		prevPermit = b.nextPermitAt
		prevHasBase = b.hasBase
		prevIsProxy = b.isProxy
		baseInterval := p.cfg.DirectMinInterval
		maxJitter := p.cfg.DirectMaxJitter
		burst := p.cfg.DirectBurst
		if isProxy {
			baseInterval = p.cfg.ProxyMinInterval
			maxJitter = p.cfg.ProxyMaxJitter
			burst = p.cfg.ProxyBurst
		}
		b.isProxy = isProxy
		b.hasBase = true
		if b.rateScale <= 0 || b.rateScale > 1.0 {
			b.rateScale = 1.0
		}
		minScale := p.minRateScaleLocked(baseInterval)
		if b.rateScale < minScale {
			b.rateScale = minScale
		}
		effectiveInterval := time.Duration(math.Round(float64(baseInterval) / b.rateScale))
		maxInterval := p.cfg.MaxThrottleInterval
		if maxInterval < baseInterval {
			maxInterval = baseInterval
		}
		if effectiveInterval < baseInterval {
			effectiveInterval = baseInterval
		}
		if effectiveInterval > maxInterval {
			effectiveInterval = maxInterval
		}
		// While throttled (rateScale < 1.0), suppress bursts so cold dials stay
		// evenly spaced until recovery completes.
		effectiveBurst := burst
		if b.rateScale < 1.0 {
			effectiveBurst = 1
		}
		if effectiveBurst < 1 {
			effectiveBurst = 1
		}
		burstTol := time.Duration(effectiveBurst-1) * effectiveInterval
		tat := b.nextPermitAt
		if tat.IsZero() || tat.Before(now) {
			tat = now
		}
		earliest := tat.Add(-burstTol)
		if breakerRetryAfter > 0 {
			if hint := now.Add(breakerRetryAfter); hint.After(earliest) {
				earliest = hint
			}
		}
		if b.cooldownUntil.After(earliest) {
			earliest = b.cooldownUntil
		}
		if !earliest.After(now) {
			waitDur = 0
			b.nextPermitAt = tat.Add(effectiveInterval)
		} else {
			waitAt := earliest.Add(p.jitter(maxJitter))
			waitDur = waitAt.Sub(now)
			if waitDur > maxWait {
				if !prevHasBase && prevPermit.IsZero() {
					b.hasBase = false
					b.isProxy = prevIsProxy
				}
				p.mu.Unlock()
				return ErrEgressPaced
			}
			b.nextPermitAt = waitAt.Add(burstTol).Add(effectiveInterval)
		}
		reservedPermit = b.nextPermitAt
	}
	p.mu.Unlock()

	if waitDur <= 0 {
		return nil
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		p.mu.Lock()
		if cur, ok := p.buckets[key]; ok && cur == b {
			if isHalfOpen {
				if cur.halfOpenPermitAt.Equal(reservedPermit) {
					cur.halfOpenPermitAt = prevPermit
				}
			} else if cur.nextPermitAt.Equal(reservedPermit) {
				cur.nextPermitAt = prevPermit
				if !prevHasBase && prevPermit.IsZero() {
					cur.hasBase = false
					cur.isProxy = prevIsProxy
				}
			}
			if cur.isDefaultZeroState() {
				if cur.elem != nil && p.lru != nil {
					p.lru.Remove(cur.elem)
					cur.elem = nil
				}
				delete(p.buckets, key)
			}
		}
		p.mu.Unlock()
		return ctx.Err()
	}
}

// ObserveThrottle halves the effective rate for egressKey (floored at
// MaxThrottleInterval, default 10s/attempt) and honors retryAfter.
func (p *EgressPacer) ObserveThrottle(egressKey string, retryAfter time.Duration) {
	if p == nil {
		return
	}
	key := normalizeEgressKey(egressKey)
	p.mu.Lock()
	p.initLocked()
	now := p.now()
	b := p.getOrCreateBucketLocked(key, now)
	if b.rateScale <= 0 || b.rateScale > 1.0 {
		b.rateScale = 1.0
	}
	baseInterval := min(p.cfg.DirectMinInterval, p.cfg.ProxyMinInterval)
	if b.hasBase {
		if b.isProxy {
			baseInterval = p.cfg.ProxyMinInterval
		} else {
			baseInterval = p.cfg.DirectMinInterval
		}
	}
	minScale := p.minRateScaleLocked(baseInterval)
	b.rateScale *= 0.5
	if b.rateScale < minScale {
		b.rateScale = minScale
	}
	b.consecutiveSuccess = 0
	if retryAfter > 0 {
		if until := now.Add(retryAfter); until.After(b.cooldownUntil) {
			b.cooldownUntil = until
		}
	}
	p.mu.Unlock()
}

// ObserveSuccess records a successful cold dial for egressKey and linearly
// recovers 25% of baseline rate after every 20 consecutive successes.
func (p *EgressPacer) ObserveSuccess(egressKey string) {
	if p == nil {
		return
	}
	key := normalizeEgressKey(egressKey)
	p.mu.Lock()
	p.initLocked()
	b, ok := p.buckets[key]
	if !ok {
		p.mu.Unlock()
		return
	}
	if b.elem != nil {
		p.lru.MoveToFront(b.elem)
	}
	if b.rateScale >= 1.0 {
		b.rateScale = 1.0
		b.consecutiveSuccess = 0
		p.mu.Unlock()
		return
	}
	b.consecutiveSuccess++
	if b.consecutiveSuccess >= p.cfg.RecoverySuccesses {
		b.consecutiveSuccess = 0
		b.rateScale += defaultPacerRecoveryStep
		if b.rateScale >= 1.0 {
			b.rateScale = 1.0
		}
	}
	p.mu.Unlock()
}

// EgressKeyForProxy returns a stable, credential-free egress key and whether
// traffic exits through a proxy. The key matches applefamily.EgressIdentity
// fingerprints ("direct" or "egress:<sha256>") so IMAP pacing and upstream
// egress circuit breakers share the exact same route identity without leaking
// proxy credentials or hostnames.
func EgressKeyForProxy(proxy *netproxy.Config) (egressKey string, isProxy bool) {
	if proxy == nil || strings.TrimSpace(proxy.Endpoint) == "" {
		return "direct", false
	}
	endpoint, err := netproxy.Parse(proxy.Endpoint)
	if err == nil {
		var chain []string
		if strings.TrimSpace(proxy.Upstream) != "" {
			upstream, upErr := netproxy.Parse(proxy.Upstream)
			if upErr == nil {
				chain = []string{upstream.String()}
			} else {
				err = upErr
			}
		}
		if err == nil {
			route := struct {
				Endpoint string
				Chain    []string
				Protocol string
			}{
				Endpoint: endpoint.String(),
				Chain:    chain,
			}
			raw, _ := json.Marshal(route)
			sum := sha256.Sum256(raw)
			return "egress:" + hex.EncodeToString(sum[:]), true
		}
	}
	route := strings.TrimSpace(proxy.Endpoint) + "\x00" + strings.TrimSpace(proxy.Upstream)
	sum := sha256.Sum256([]byte(route))
	return "egress:" + hex.EncodeToString(sum[:]), true
}

func resolveIMAPEgressKey(host string, settings fetchSettings) (egressKey string, isProxy bool) {
	return EgressKeyForProxy(settings.effectiveProxy(host))
}

func isUpstreamThrottleError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "status 429") ||
		strings.Contains(msg, "status 503") ||
		strings.Contains(msg, "429 too many") ||
		strings.Contains(msg, "503 service unavailable")
}
