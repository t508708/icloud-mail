package applefamily

import (
	"math/rand/v2"
	"sync"
	"time"
)

const (
	runtimeLeaseTTL       = 60 * time.Second
	runtimeRenewInterval  = 15 * time.Second
	runtimeStopMargin     = 15 * time.Second
	runtimeDrainTimeout   = 30 * time.Second
	runtimeStoreTimeout   = 5 * time.Second
	runtimeJobTimeout     = 30 * time.Second
	runtimeJobClaimTTL    = 3 * time.Minute
	runtimeWorkerCount    = 4
	runtimeDiscoveryLimit = 100
	runtimeEgressLimit    = 1024
	runtimeEgressIdleTTL  = time.Minute
)

type runtimeBucket struct {
	tokens float64
	last   time.Time
	rate   float64
	burst  float64
}

func (b *runtimeBucket) refill(now time.Time) {
	if b.last.IsZero() {
		b.tokens = b.burst
	} else if now.After(b.last) {
		b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	}
	if now.After(b.last) {
		b.last = now
	}
}

func (b *runtimeBucket) delay() time.Duration {
	if b.tokens >= 1 {
		return 0
	}
	return time.Duration((1-b.tokens)/b.rate*float64(time.Second)) + time.Millisecond
}

type runtimeBudgets struct {
	mu     sync.Mutex
	global runtimeBucket
	egress map[string]*runtimeBucket
}

func newRuntimeBudgets() *runtimeBudgets {
	return &runtimeBudgets{
		global: runtimeBucket{rate: 4, burst: 4},
		egress: make(map[string]*runtimeBucket),
	}
}

// 两层预算一起扣除，出口排队时不占用全局额度。
func (b *runtimeBudgets) take(now time.Time, group string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	local := b.egress[group]
	if local == nil {
		for key, bucket := range b.egress {
			if now.Sub(bucket.last) >= runtimeEgressIdleTTL {
				delete(b.egress, key)
			}
		}
		// Keep recent budgets intact: replacing one would reset its allowance.
		if len(b.egress) >= runtimeEgressLimit {
			return time.Second
		}
		local = &runtimeBucket{rate: 1, burst: 1}
		b.egress[group] = local
	}
	b.global.refill(now)
	local.refill(now)
	if delay := max(b.global.delay(), local.delay()); delay > 0 {
		return delay
	}
	b.global.tokens--
	local.tokens--
	return 0
}

func runtimeJitter(interval time.Duration) time.Duration {
	return time.Duration(float64(interval) * (0.85 + rand.Float64()*0.3))
}

func runtimeTakeoverDelay() time.Duration {
	return 5*time.Second + time.Duration(rand.Int64N(int64(10*time.Second)))
}

func runtimeRetryDelay(attempts int64) time.Duration {
	attempts = min(max(attempts, 0), 6)
	return runtimeJitter(min(5*time.Second*time.Duration(1<<uint(attempts)), 5*time.Minute))
}
