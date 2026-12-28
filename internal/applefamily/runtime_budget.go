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
	runtimeEgressRate     = 1.0 / 10.0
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
	return runtimeBucketDelay(b.tokens, b.rate)
}

func runtimeBucketDelay(avail, rate float64) time.Duration {
	if avail >= 1 {
		return 0
	}
	return time.Duration((1-avail)/rate*float64(time.Second)) + time.Millisecond
}

type runtimeBudgets struct {
	mu            sync.Mutex
	global        runtimeBucket
	egress        map[string]*runtimeBucket
	pendingGlobal int
	pendingGroup  map[string]int
}

func newRuntimeBudgets() *runtimeBudgets {
	return &runtimeBudgets{
		global:       runtimeBucket{rate: 4, burst: 4},
		egress:       make(map[string]*runtimeBucket),
		pendingGroup: make(map[string]int),
	}
}

func (b *runtimeBudgets) evictIdleEgressLocked(now time.Time) {
	for key, bucket := range b.egress {
		if now.Sub(bucket.last) >= runtimeEgressIdleTTL && b.pendingGroup[key] == 0 {
			delete(b.egress, key)
		}
	}
}

func (b *runtimeBudgets) egressLimitReachedLocked(group string) bool {
	if b.egress[group] != nil || b.pendingGroup[group] > 0 {
		return false
	}
	untrackedPending := 0
	for key, count := range b.pendingGroup {
		if count > 0 && b.egress[key] == nil {
			untrackedPending++
		}
	}
	return len(b.egress)+untrackedPending >= runtimeEgressLimit
}

// tryReserve 在领取任务前原子预留全局与出口组额度，避免预算不足时反复 Claim/Reschedule 写放大。
func (b *runtimeBudgets) tryReserve(now time.Time, group string) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingGroup == nil {
		b.pendingGroup = make(map[string]int)
	}
	local := b.egress[group]
	if local == nil {
		b.evictIdleEgressLocked(now)
		// Keep recent budgets intact: replacing one would reset its allowance.
		if b.egressLimitReachedLocked(group) {
			return time.Second, false
		}
	}
	b.global.refill(now)
	localTokens := 1.0
	localRate := runtimeEgressRate
	if local != nil {
		local.refill(now)
		localTokens = local.tokens
		localRate = local.rate
	}
	globalAvail := b.global.tokens - float64(b.pendingGlobal)
	localAvail := localTokens - float64(b.pendingGroup[group])
	if delay := max(runtimeBucketDelay(globalAvail, b.global.rate), runtimeBucketDelay(localAvail, localRate)); delay > 0 {
		return delay, false
	}
	b.pendingGlobal++
	b.pendingGroup[group]++
	return 0, true
}

// commitReserve 将已预留的额度转为正式扣减。
func (b *runtimeBudgets) commitReserve(now time.Time, group string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingGlobal > 0 {
		b.pendingGlobal--
	}
	if b.pendingGroup != nil {
		if b.pendingGroup[group] > 1 {
			b.pendingGroup[group]--
		} else {
			delete(b.pendingGroup, group)
		}
	}
	local := b.egress[group]
	if local == nil {
		b.evictIdleEgressLocked(now)
		local = &runtimeBucket{rate: runtimeEgressRate, burst: 1}
		b.egress[group] = local
	}
	b.global.refill(now)
	local.refill(now)
	b.global.tokens = max(0, b.global.tokens-1)
	local.tokens = max(0, local.tokens-1)
}

// cancelReserve 归还未使用（早退、免预算任务或 Claim 失败）的预留额度。
func (b *runtimeBudgets) cancelReserve(group string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingGlobal > 0 {
		b.pendingGlobal--
	}
	if b.pendingGroup != nil {
		if b.pendingGroup[group] > 1 {
			b.pendingGroup[group]--
		} else {
			delete(b.pendingGroup, group)
		}
	}
}

// 两层预算一起扣除，出口排队时不占用全局额度。
func (b *runtimeBudgets) take(now time.Time, group string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	local := b.egress[group]
	if local == nil {
		b.evictIdleEgressLocked(now)
		// Keep recent budgets intact: replacing one would reset its allowance.
		if b.egressLimitReachedLocked(group) {
			return time.Second
		}
	}
	b.global.refill(now)
	localTokens := 1.0
	localRate := runtimeEgressRate
	if local != nil {
		local.refill(now)
		localTokens = local.tokens
		localRate = local.rate
	}
	globalAvail := b.global.tokens - float64(b.pendingGlobal)
	localAvail := localTokens - float64(b.pendingGroup[group])
	if delay := max(runtimeBucketDelay(globalAvail, b.global.rate), runtimeBucketDelay(localAvail, localRate)); delay > 0 {
		return delay
	}
	if local == nil {
		local = &runtimeBucket{rate: runtimeEgressRate, burst: 1}
		local.refill(now)
		b.egress[group] = local
	}
	b.global.tokens = max(0, b.global.tokens-1)
	local.tokens = max(0, local.tokens-1)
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
