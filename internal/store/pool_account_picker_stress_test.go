package store

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPoolAccountPickerUniformSpread20Accounts2000Claims(t *testing.T) {
	const (
		numAccounts   = 20
		availPerAcct  = 200
		totalClaims   = 2000
		concurrency   = 200
		claimsPerWork = totalClaims / concurrency
	)
	picker := &poolAccountPicker{}
	counts := make([]poolAccountCount, 0, numAccounts)
	for i := 1; i <= numAccounts; i++ {
		counts = append(counts, poolAccountCount{accountID: int64(i), avail: availPerAcct})
	}
	picker.replaceSnapshot(counts)

	var perAccount [numAccounts + 1]atomic.Int64
	var emptyPicks atomic.Int64
	now := time.Unix(1700000000, 0).UTC()

	var wg sync.WaitGroup
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range claimsPerWork {
				ids, quotas := picker.pickForClaimAt(1, nil, now)
				if len(ids) != 1 || ids[0] < 1 || ids[0] > numAccounts {
					emptyPicks.Add(1)
					continue
				}
				picker.beginInFlight(ids, quotas)
				perAccount[ids[0]].Add(1)
				picker.recordClaimedAt(ids, now)
				picker.endInFlight(ids, quotas)
			}
		}()
	}
	wg.Wait()

	if emptyPicks.Load() != 0 {
		t.Fatalf("unexpected empty picks: %d", emptyPicks.Load())
	}
	mean := float64(totalClaims) / float64(numAccounts)
	var sumSq float64
	minCount, maxCount := int64(totalClaims), int64(0)
	for i := 1; i <= numAccounts; i++ {
		c := perAccount[i].Load()
		if c < minCount {
			minCount = c
		}
		if c > maxCount {
			maxCount = c
		}
		diff := float64(c) - mean
		sumSq += diff * diff
	}
	stddev := math.Sqrt(sumSq / float64(numAccounts))
	cv := stddev / mean
	t.Logf("[PICKER 20acct x 2000claims] mean=%.1f min=%d max=%d stddev=%.2f CV=%.4f", mean, minCount, maxCount, stddev, cv)
	if cv >= 0.25 {
		t.Fatalf("distribution too skewed: CV=%.4f >= 0.25 (min=%d max=%d)", cv, minCount, maxCount)
	}
}
