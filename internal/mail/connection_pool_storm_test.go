package mail

import (
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestConnectionPoolSingleSharedReaperGoroutineAndDynamicShortTTL(t *testing.T) {
	// Stabilize goroutine baseline before measuring pool creation overhead.
	runtime.GC()
	time.Sleep(15 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	p := &connectionPool{maxAccounts: 512, ttl: time.Minute}
	for id := int64(1); id <= 256; id++ {
		if _, err := p.acquire(id, false); err != nil {
			p.close()
			t.Fatalf("acquire %d: %v", id, err)
		}
	}

	afterAcquire := runtime.NumGoroutine()
	if delta := afterAcquire - baseGoroutines; delta > 16 {
		p.close()
		t.Fatalf("256 pooled sessions spawned too many goroutines: delta=%d (want <=16 with single shared reaper)", delta)
	}

	p.mu.Lock()
	reaperStarted := p.reaperStarted
	idleLen := 0
	if p.idleLRU != nil {
		idleLen = p.idleLRU.Len()
	}
	p.mu.Unlock()
	if !reaperStarted {
		p.close()
		t.Fatal("expected shared reaper goroutine to be started")
	}
	if idleLen != 256 {
		p.close()
		t.Fatalf("idleLRU.Len() = %d, want 256", idleLen)
	}

	p.close()

	p.mu.Lock()
	closedReaper := p.reaperStarted
	remainingSessions := len(p.sessions)
	remainingIdle := 0
	if p.idleLRU != nil {
		remainingIdle = p.idleLRU.Len()
	}
	p.mu.Unlock()
	if closedReaper || remainingSessions != 0 || remainingIdle != 0 {
		t.Fatalf("close() did not cleanly stop reaper/sessions: reaperStarted=%v sessions=%d idle=%d", closedReaper, remainingSessions, remainingIdle)
	}

	// Verify dynamic short TTL (20ms) is respected by the single shared reaper without closing pinned/watching sessions.
	p2 := &connectionPool{maxAccounts: 16, ttl: time.Hour}
	defer p2.close()

	idleSess, err := p2.acquire(1, false)
	if err != nil {
		t.Fatalf("acquire idle 1: %v", err)
	}
	pinnedSess, unpinPinned, err := p2.lease(2)
	if err != nil {
		t.Fatalf("lease pinned 2: %v", err)
	}
	defer unpinPinned()
	watchSess, err := p2.acquire(3, false)
	if err != nil {
		t.Fatalf("acquire watch 3: %v", err)
	}
	watchSess.mu.Lock()
	watchSess.watching = true
	watchSess.mu.Unlock()

	// Dynamically shrink ttl to 20ms and trigger a fresh acquire so reaper adjusts its ticker immediately.
	p2.mu.Lock()
	p2.ttl = 20 * time.Millisecond
	p2.mu.Unlock()
	idleSess2, err := p2.acquire(4, false)
	if err != nil {
		t.Fatalf("acquire idle 4 after ttl shrink: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if idleSess.ctx.Err() != nil && idleSess2.ctx.Err() != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if idleSess.ctx.Err() == nil || idleSess2.ctx.Err() == nil {
		t.Fatalf("shared reaper did not reap expired idle sessions under dynamic 20ms TTL: idle1Closed=%v idle4Closed=%v",
			idleSess.ctx.Err() != nil, idleSess2.ctx.Err() != nil)
	}
	if pinnedSess.ctx.Err() != nil {
		t.Fatal("shared reaper closed pinned session")
	}
	if watchSess.ctx.Err() != nil {
		t.Fatal("shared reaper closed watching session")
	}
}

func TestConnectionPoolO1IdleLRUEvictionAndWatchingGuard(t *testing.T) {
	t.Run("o1_idle_lru_evicts_single_idle_among_many_pinned", func(t *testing.T) {
		const capN = 1024
		p := &connectionPool{maxAccounts: capN, ttl: time.Hour}
		defer p.close()

		unpins := make([]func(), 0, capN-1)
		defer func() {
			for _, u := range unpins {
				u()
			}
		}()

		for id := int64(1); id <= 500; id++ {
			_, unpin, err := p.lease(id)
			if err != nil {
				t.Fatalf("lease %d: %v", id, err)
			}
			unpins = append(unpins, unpin)
		}
		targetIdle, err := p.acquire(501, false)
		if err != nil {
			t.Fatalf("acquire idle 501: %v", err)
		}
		for id := int64(502); id <= capN; id++ {
			_, unpin, err := p.lease(id)
			if err != nil {
				t.Fatalf("lease %d: %v", id, err)
			}
			unpins = append(unpins, unpin)
		}

		// Even with 1023 pinned sessions (well beyond 32-step fallback scan), idleLRU hits 501 in O(1).
		if _, err := p.acquire(capN+1, true); err != nil {
			t.Fatalf("full-pool acquire should O(1) evict idle 501, got %v", err)
		}
		if targetIdle.ctx.Err() == nil {
			t.Fatal("expected idle session 501 to be evicted and closed")
		}
		// Now all 1024 entries are pinned -> next acquire returns ErrConnectionPoolBusy promptly.
		if _, err := p.acquire(capN+2, false); !errors.Is(err, ErrConnectionPoolBusy) {
			t.Fatalf("acquire when all 1024 pinned = %v, want ErrConnectionPoolBusy", err)
		}
	})

	t.Run("watching_state_revalidated_and_skipped_from_idle_lru", func(t *testing.T) {
		p := &connectionPool{maxAccounts: 3, ttl: time.Hour}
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

		// Mark oldest idle session s1 as watching outside pool.mu (as idle_watcher does).
		s1.mu.Lock()
		s1.watching = true
		s1.mu.Unlock()

		// Full-pool acquire must double-check s1, detach it from idleLRU, and evict truly idle s2.
		if _, err := p.acquire(4, false); err != nil {
			t.Fatalf("acquire 4: %v", err)
		}
		if s1.ctx.Err() != nil {
			t.Fatal("watching session s1 must NOT be evicted")
		}
		if s2.ctx.Err() == nil {
			t.Fatal("idle session s2 should be evicted when s1 became watching")
		}
		if s3.ctx.Err() != nil {
			t.Fatal("newer idle session s3 should remain open")
		}

		p.mu.Lock()
		_, s1InIdle := p.idleElems[s1]
		p.mu.Unlock()
		if s1InIdle {
			t.Fatal("watching session s1 should be detached from idleLRU")
		}
	})

	t.Run("concurrent_reaper_and_eviction_race_safety", func(t *testing.T) {
		f := NewFetcher()
		f.connections.maxAccounts = 12
		f.connections.ttl = 15 * time.Millisecond
		defer f.Close()
		p := &f.connections

		var wg sync.WaitGroup
		for w := 0; w < 16; w++ {
			workerID := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 80; i++ {
					acctID := int64((workerID*7+i)%24 + 1)
					switch i % 5 {
					case 0:
						f.EvictAccountConnection(acctID)
					case 1:
						s, err := p.acquire(acctID, false)
						if err == nil && i%10 == 1 {
							s.mu.Lock()
							s.watching = !s.watching
							s.lastUsed = time.Now().Add(-time.Second)
							s.mu.Unlock()
						}
					default:
						s, unpin, err := p.lease(acctID)
						if err != nil {
							continue
						}
						s.mu.Lock()
						s.lastUsed = time.Now()
						s.mu.Unlock()
						unpin()
					}
				}
			}()
		}
		wg.Wait()

		p.mu.Lock()
		if p.lru != nil && p.lru.Len() != len(p.sessions) {
			p.mu.Unlock()
			t.Fatalf("lru/sessions mismatch: lru=%d sessions=%d", p.lru.Len(), len(p.sessions))
		}
		if p.idleLRU != nil && p.idleLRU.Len() != len(p.idleElems) {
			p.mu.Unlock()
			t.Fatalf("idleLRU/idleElems mismatch: idleLRU=%d idleElems=%d", p.idleLRU.Len(), len(p.idleElems))
		}
		p.mu.Unlock()
	})
}
