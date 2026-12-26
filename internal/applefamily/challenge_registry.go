package applefamily

import (
	"context"
	"sync/atomic"
	"time"
)

// challengeLifecycle 保存驻留内存认证挑战的共享引用计数与过期定时状态。
type challengeLifecycle struct {
	users      int
	retired    bool
	disposed   atomic.Bool
	lifetime   context.Context
	cancel     context.CancelFunc
	stopExpiry func() bool
}

func (l *challengeLifecycle) challengeLifecyclePtr() *challengeLifecycle {
	return l
}

func (l *challengeLifecycle) cancelLifetime() {
	if l.stopExpiry != nil {
		l.stopExpiry()
	}
	if l.cancel != nil {
		l.cancel()
	}
}

type challengeEntry interface {
	comparable
	challengeLifecyclePtr() *challengeLifecycle
	dispose()
}

// challengeRegistry 统一管理按账号 ID 索引的驻留认证挑战表（调用方持有 challengeMu）。
type challengeRegistry[T challengeEntry] map[int64]T

func (r *challengeRegistry[T]) keepLocked(
	key int64,
	entry T,
	ttl time.Duration,
	borrow bool,
	capacityOK func() bool,
	onExpire func(),
) (replaced T, shouldDispose bool, err error) {
	if *r == nil {
		*r = make(challengeRegistry[T])
	}
	var zero T
	if existing, exists := (*r)[key]; !exists || existing == zero {
		if capacityOK != nil && !capacityOK() {
			return zero, false, ErrNativeAuthBusy
		}
	} else if existing != entry {
		old, removed, disposeOld := r.retireLocked(key, nil)
		if removed {
			old.challengeLifecyclePtr().cancelLifetime()
			replaced, shouldDispose = old, disposeOld
		}
	} else {
		existing.challengeLifecyclePtr().cancelLifetime()
	}
	lc := entry.challengeLifecyclePtr()
	lc.lifetime, lc.cancel = context.WithTimeout(context.Background(), ttl)
	if borrow {
		lc.users++
	}
	(*r)[key] = entry
	if onExpire != nil {
		lc.stopExpiry = context.AfterFunc(lc.lifetime, onExpire)
	}
	return replaced, shouldDispose, nil
}

func (r challengeRegistry[T]) borrowLocked(key int64, match func(T) bool) (T, error) {
	var zero T
	entry, ok := r[key]
	if !ok || entry == zero {
		return zero, ErrChallengeExpired
	}
	lc := entry.challengeLifecyclePtr()
	if lc.retired || (match != nil && !match(entry)) {
		return zero, ErrChallengeExpired
	}
	lc.users++
	return entry, nil
}

func (r challengeRegistry[T]) releaseLocked(entry T) bool {
	var zero T
	if entry == zero {
		return false
	}
	lc := entry.challengeLifecyclePtr()
	lc.users--
	return lc.retired && lc.users == 0
}

func (r challengeRegistry[T]) retireLocked(key int64, match func(T) bool) (entry T, removed bool, shouldDispose bool) {
	var zero T
	existing, ok := r[key]
	if !ok || existing == zero || (match != nil && !match(existing)) {
		return zero, false, false
	}
	delete(r, key)
	lc := existing.challengeLifecyclePtr()
	lc.retired = true
	if lc.cancel != nil {
		lc.cancel()
	}
	return existing, true, lc.users == 0
}

func (r challengeRegistry[T]) detachLocked(key int64, target T) bool {
	existing, ok := r[key]
	if !ok || existing != target {
		return false
	}
	lc := existing.challengeLifecyclePtr()
	if lc.retired {
		return false
	}
	delete(r, key)
	lc.retired = true
	if lc.stopExpiry != nil {
		lc.stopExpiry()
	}
	return true
}

func (r challengeRegistry[T]) cancelAllLocked() {
	for _, entry := range r {
		entry.challengeLifecyclePtr().cancelLifetime()
	}
}

func (r *challengeRegistry[T]) drainAllLocked() []T {
	if len(*r) == 0 {
		*r = make(challengeRegistry[T])
		return nil
	}
	drained := make([]T, 0, len(*r))
	for _, entry := range *r {
		drained = append(drained, entry)
	}
	*r = make(challengeRegistry[T])
	return drained
}

func (r challengeRegistry[T]) cancelWhereLocked(pred func(T) bool) {
	for _, entry := range r {
		if pred == nil || pred(entry) {
			if lc := entry.challengeLifecyclePtr(); lc.cancel != nil {
				lc.cancel()
			}
		}
	}
}
