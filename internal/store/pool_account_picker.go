package store

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

const (
	poolAccountPickerRefreshInterval = 10 * time.Second
	poolAccountPickerFailBackoff     = 2 * time.Second
	poolAccountPickerRefreshTimeout  = 1 * time.Second
	poolAccountPickerMaxBatchShards  = 8
	poolAccountPickerColdDuration    = 5 * time.Second
	poolAccountPickerWindowBuckets   = 6
	poolAccountPickerBucketWidthSec  = 10
	poolAccountPickerCountMask       = uint64(0xFFFFFF)
	poolAccountPickerCountBits       = 24
	poolAccountPickerMaxRegistrySize = 512
)

// poolAccountPickers maps live *Store instances to their process-local P2C
// healthy account picker without adding fields to Store. Weak keys plus
// runtime.AddCleanup guarantee closed/GC'd Stores never leak entries.
var poolAccountPickers sync.Map // map[weak.Pointer[Store]]*poolAccountPicker

type poolAccountCount struct {
	accountID int64
	avail     int64
}

type poolAccountSlot struct {
	accountID     int64
	availEst      atomic.Int64
	inFlight      atomic.Int64
	coldUntilNano atomic.Int64
	// 6 x 10s rolling buckets packing (slot << 24) | count for lock-free 60s tracking.
	buckets [poolAccountPickerWindowBuckets]atomic.Uint64
}

func (e *poolAccountSlot) addRecentClaims(nowSec int64, delta int64) {
	if delta <= 0 {
		return
	}
	if nowSec < 0 {
		nowSec = 0
	}
	slot := uint64(nowSec / poolAccountPickerBucketWidthSec)
	idx := slot % poolAccountPickerWindowBuckets
	for {
		old := e.buckets[idx].Load()
		oldSlot := old >> poolAccountPickerCountBits
		oldCount := old & poolAccountPickerCountMask
		var nextCount uint64
		if oldSlot == slot {
			nextCount = oldCount + uint64(delta)
		} else {
			nextCount = uint64(delta)
		}
		if nextCount > poolAccountPickerCountMask {
			nextCount = poolAccountPickerCountMask
		}
		next := (slot << poolAccountPickerCountBits) | nextCount
		if e.buckets[idx].CompareAndSwap(old, next) {
			return
		}
	}
}

func (e *poolAccountSlot) recentClaims(nowSec int64) int64 {
	if nowSec < 0 {
		nowSec = 0
	}
	curSlot := uint64(nowSec / poolAccountPickerBucketWidthSec)
	var total int64
	for i := range e.buckets {
		v := e.buckets[i].Load()
		s := v >> poolAccountPickerCountBits
		if s <= curSlot && curSlot-s < poolAccountPickerWindowBuckets {
			total += int64(v & poolAccountPickerCountMask)
		}
	}
	return total
}

func (e *poolAccountSlot) decAvail(delta int64) {
	if delta <= 0 {
		return
	}
	for {
		cur := e.availEst.Load()
		if cur <= 0 {
			return
		}
		next := cur - delta
		if next < 0 {
			next = 0
		}
		if e.availEst.CompareAndSwap(cur, next) {
			return
		}
	}
}

func (e *poolAccountSlot) setColdUntil(untilNano int64) {
	for {
		cur := e.coldUntilNano.Load()
		if cur >= untilNano {
			return
		}
		if e.coldUntilNano.CompareAndSwap(cur, untilNano) {
			return
		}
	}
}

type poolPickerSnapshot struct {
	accounts []*poolAccountSlot
	byID     map[int64]*poolAccountSlot
}

type poolAccountPicker struct {
	snap            atomic.Pointer[poolPickerSnapshot]
	nextRefreshNano atomic.Int64
	refreshing      atomic.Bool
	cursor          atomic.Uint64
	lastUsedNano    atomic.Int64
}

func newPoolAccountPicker() *poolAccountPicker {
	p := &poolAccountPicker{}
	p.lastUsedNano.Store(time.Now().UnixNano())
	return p
}

func (s *Store) pickerNow() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) poolPicker() *poolAccountPicker {
	if s == nil {
		return nil
	}
	key := weak.Make(s)
	if v, ok := poolAccountPickers.Load(key); ok {
		p := v.(*poolAccountPicker)
		p.lastUsedNano.Store(time.Now().UnixNano())
		return p
	}
	p := newPoolAccountPicker()
	actual, loaded := poolAccountPickers.LoadOrStore(key, p)
	if !loaded {
		runtime.AddCleanup(s, func(k weak.Pointer[Store]) {
			poolAccountPickers.Delete(k)
		}, key)
		pruneDeadPoolAccountPickers()
	}
	res := actual.(*poolAccountPicker)
	res.lastUsedNano.Store(time.Now().UnixNano())
	return res
}

func pruneDeadPoolAccountPickers() {
	count := 0
	poolAccountPickers.Range(func(k, _ any) bool {
		count++
		if wp, ok := k.(weak.Pointer[Store]); ok && wp.Value() == nil {
			poolAccountPickers.Delete(k)
		}
		return count <= poolAccountPickerMaxRegistrySize
	})
}

const poolAccountPickerRefreshSQL = `SELECT m.account_id, count(*) AS avail
FROM pool_members m
JOIN aliases al ON al.id = m.alias_id
JOIN accounts a ON a.id = m.account_id
WHERE m.state = 'available'
  AND a.enabled = TRUE
  AND al.enabled = TRUE
  AND al.pool_track IN ('unclaimed', 'exclusive')
  AND a.last_sync_status = 'ok'
  AND NOT EXISTS (SELECT 1 FROM account_self_heal sh WHERE sh.account_id = a.id AND sh.state <> 'healthy')
  AND NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id = a.id AND ms.mailbox_type <> 'icloud')
GROUP BY m.account_id
ORDER BY m.account_id`

// ensureFresh lazily refreshes healthy available accounts at most once every
// 10s, coalescing concurrent callers so only one query hits PostgreSQL.
func (p *poolAccountPicker) ensureFresh(ctx context.Context, s *Store) {
	if p == nil || s == nil || s.db == nil {
		return
	}
	now := s.pickerNow()
	nowNano := now.UnixNano()
	if next := p.nextRefreshNano.Load(); next > 0 && nowNano < next {
		return
	}
	if !p.refreshing.CompareAndSwap(false, true) {
		return
	}
	defer p.refreshing.Store(false)

	if next := p.nextRefreshNano.Load(); next > 0 && nowNano < next {
		return
	}
	refreshCtx, cancel := context.WithTimeout(ctx, poolAccountPickerRefreshTimeout)
	defer cancel()

	rows, err := s.queryContext(refreshCtx, poolAccountPickerRefreshSQL)
	if err != nil {
		p.nextRefreshNano.Store(now.Add(poolAccountPickerFailBackoff).UnixNano())
		return
	}
	defer rows.Close()

	counts := make([]poolAccountCount, 0, 32)
	for rows.Next() {
		var item poolAccountCount
		if scanErr := rows.Scan(&item.accountID, &item.avail); scanErr != nil {
			p.nextRefreshNano.Store(now.Add(poolAccountPickerFailBackoff).UnixNano())
			return
		}
		if item.accountID > 0 && item.avail > 0 {
			counts = append(counts, item)
		}
	}
	if err := rows.Err(); err != nil {
		p.nextRefreshNano.Store(now.Add(poolAccountPickerFailBackoff).UnixNano())
		return
	}

	p.replaceSnapshot(counts)
	p.nextRefreshNano.Store(now.Add(poolAccountPickerRefreshInterval).UnixNano())
}

func (p *poolAccountPicker) replaceSnapshot(counts []poolAccountCount) {
	old := p.snap.Load()
	var oldByID map[int64]*poolAccountSlot
	if old != nil {
		oldByID = old.byID
	}
	nextAccounts := make([]*poolAccountSlot, 0, len(counts))
	nextByID := make(map[int64]*poolAccountSlot, len(counts))
	for _, item := range counts {
		if item.accountID <= 0 || item.avail <= 0 {
			continue
		}
		if _, dup := nextByID[item.accountID]; dup {
			continue
		}
		var slot *poolAccountSlot
		if oldByID != nil {
			slot = oldByID[item.accountID]
		}
		if slot == nil {
			slot = &poolAccountSlot{accountID: item.accountID}
		}
		slot.availEst.Store(item.avail)
		nextAccounts = append(nextAccounts, slot)
		nextByID[item.accountID] = slot
	}
	p.snap.Store(&poolPickerSnapshot{
		accounts: nextAccounts,
		byID:     nextByID,
	})
}

func (p *poolAccountPicker) pickForClaim(count int) ([]int64, []int32) {
	return p.pickForClaimAt(count, nil, time.Now().UTC())
}

func (p *poolAccountPicker) pickForClaimAt(count int, exclude map[int64]struct{}, now time.Time) ([]int64, []int32) {
	if p == nil || count <= 0 {
		return nil, nil
	}
	snap := p.snap.Load()
	if snap == nil || len(snap.accounts) == 0 {
		return nil, nil
	}
	nowNano := now.UnixNano()
	nowSec := now.Unix()

	eligible := make([]*poolAccountSlot, 0, len(snap.accounts))
	for _, slot := range snap.accounts {
		if _, skip := exclude[slot.accountID]; skip {
			continue
		}
		if slot.coldUntilNano.Load() > nowNano {
			continue
		}
		if slot.availEst.Load() <= 0 {
			continue
		}
		eligible = append(eligible, slot)
	}
	if len(eligible) == 0 {
		// Fall back to non-cold, non-excluded accounts if local availEst was
		// transiently depleted before the next 10s refresh.
		for _, slot := range snap.accounts {
			if _, skip := exclude[slot.accountID]; skip {
				continue
			}
			if slot.coldUntilNano.Load() > nowNano {
				continue
			}
			eligible = append(eligible, slot)
		}
	}
	if len(eligible) == 0 {
		return nil, nil
	}

	if count == 1 {
		if len(eligible) == 1 {
			return []int64{eligible[0].accountID}, []int32{1}
		}
		n := uint64(len(eligible))
		seq := p.cursor.Add(1)
		i1 := seq % n
		// Golden-ratio mix ensures i2 != i1 while rotating every candidate evenly.
		mix := (seq * 0x9e3779b97f4a7c15) >> 32
		i2 := (i1 + 1 + (mix % (n - 1))) % n
		a, b := eligible[i1], eligible[i2]
		loadA := a.recentClaims(nowSec) + a.inFlight.Load()
		loadB := b.recentClaims(nowSec) + b.inFlight.Load()
		chosen := a
		if loadB < loadA || (loadB == loadA && b.availEst.Load() > a.availEst.Load()) {
			chosen = b
		}
		return []int64{chosen.accountID}, []int32{1}
	}

	k := count
	if k > len(eligible) {
		k = len(eligible)
	}
	if k > poolAccountPickerMaxBatchShards {
		k = poolAccountPickerMaxBatchShards
	}
	n := uint64(len(eligible))
	start := (p.cursor.Add(uint64(k)) - uint64(k)) % n
	ids := make([]int64, k)
	quotas := make([]int32, k)
	baseQuota := count / k
	remainder := count % k
	for i := 0; i < k; i++ {
		slot := eligible[(int(start)+i)%len(eligible)]
		ids[i] = slot.accountID
		q := baseQuota
		if i < remainder {
			q++
		}
		quotas[i] = int32(q)
	}
	return ids, quotas
}

func (p *poolAccountPicker) beginInFlight(ids []int64, quotas []int32) {
	p.adjustInFlight(ids, quotas, 1)
}

func (p *poolAccountPicker) endInFlight(ids []int64, quotas []int32) {
	p.adjustInFlight(ids, quotas, -1)
}

func (p *poolAccountPicker) adjustInFlight(ids []int64, quotas []int32, sign int64) {
	if p == nil || len(ids) == 0 {
		return
	}
	snap := p.snap.Load()
	if snap == nil {
		return
	}
	for i, id := range ids {
		slot := snap.byID[id]
		if slot == nil {
			continue
		}
		q := int64(1)
		if i < len(quotas) && quotas[i] > 0 {
			q = int64(quotas[i])
		}
		delta := sign * q
		if delta > 0 {
			slot.inFlight.Add(delta)
			continue
		}
		for {
			cur := slot.inFlight.Load()
			next := cur + delta
			if next < 0 {
				next = 0
			}
			if slot.inFlight.CompareAndSwap(cur, next) {
				break
			}
		}
	}
}

func (p *poolAccountPicker) recordClaimed(accountIDs []int64) {
	p.recordClaimedAt(accountIDs, time.Now().UTC())
}

func (p *poolAccountPicker) recordClaimedAt(accountIDs []int64, now time.Time) {
	if p == nil || len(accountIDs) == 0 {
		return
	}
	snap := p.snap.Load()
	if snap == nil {
		return
	}
	nowSec := now.Unix()
	if len(accountIDs) == 1 {
		if slot := snap.byID[accountIDs[0]]; slot != nil {
			slot.addRecentClaims(nowSec, 1)
			slot.decAvail(1)
		}
		return
	}
	counts := make(map[int64]int64, len(accountIDs))
	for _, id := range accountIDs {
		if id > 0 {
			counts[id]++
		}
	}
	for id, n := range counts {
		if slot := snap.byID[id]; slot != nil {
			slot.addRecentClaims(nowSec, n)
			slot.decAvail(n)
		}
	}
}

func (p *poolAccountPicker) markAccountCold(accountID int64, d time.Duration) {
	p.markAccountColdAt(accountID, d, time.Now().UTC())
}

func (p *poolAccountPicker) markAccountColdAt(accountID int64, d time.Duration, now time.Time) {
	if p == nil || accountID <= 0 || d <= 0 {
		return
	}
	snap := p.snap.Load()
	if snap == nil {
		return
	}
	if slot := snap.byID[accountID]; slot != nil {
		slot.setColdUntil(now.Add(d).UnixNano())
	}
}
