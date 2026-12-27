package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type permitWaiter struct {
	ch    chan struct{}
	prev  *permitWaiter
	next  *permitWaiter
	inQ   bool
	woken bool
}

// The count owns the permits. A FIFO per-waiter queue wakes only as many
// blocked callers as permits become available, avoiding thundering herds; a
// shrink never invalidates a permit or admits a replacement until usage drops.
type permitWindow struct {
	mu           sync.Mutex
	limit, inUse int
	autoGrowCap  int
	congested    bool
	waitHead     *permitWaiter
	waitTail     *permitWaiter
	closed       bool
}

func (w *permitWindow) enqueueTailLocked(node *permitWaiter) {
	node.prev = w.waitTail
	node.next = nil
	if w.waitTail != nil {
		w.waitTail.next = node
	} else {
		w.waitHead = node
	}
	w.waitTail = node
	node.inQ = true
}

func (w *permitWindow) enqueueHeadLocked(node *permitWaiter) {
	node.prev = nil
	node.next = w.waitHead
	if w.waitHead != nil {
		w.waitHead.prev = node
	} else {
		w.waitTail = node
	}
	w.waitHead = node
	node.inQ = true
}

func (w *permitWindow) removeWaiterLocked(node *permitWaiter) {
	if !node.inQ {
		return
	}
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		w.waitHead = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		w.waitTail = node.prev
	}
	node.prev = nil
	node.next = nil
	node.inQ = false
}

func (w *permitWindow) wakeLocked(n int) {
	for n > 0 && w.waitHead != nil {
		node := w.waitHead
		w.removeWaiterLocked(node)
		node.woken = true
		close(node.ch)
		n--
	}
}

func (w *permitWindow) wakeAllLocked() {
	for w.waitHead != nil {
		node := w.waitHead
		w.removeWaiterLocked(node)
		node.woken = true
		close(node.ch)
	}
}

func (w *permitWindow) acquire(ctx context.Context, client *atomic.Int32) (func(), bool, string) {
	wasWoken := false
	for {
		w.mu.Lock()
		switch {
		case w.closed:
			w.mu.Unlock()
			return nil, false, "closed"
		case ctx.Err() != nil:
			if wasWoken && w.inUse < w.limit {
				w.wakeLocked(1)
			}
			w.mu.Unlock()
			return nil, false, "context"
		case client != nil && w.inUse >= w.limit*70/100 && int(client.Load()) >= max(16, w.limit/2):
			if !w.congested && w.autoGrowCap > 0 && w.limit < w.autoGrowCap {
				oldLimit := w.limit
				w.limit = min(w.autoGrowCap, w.limit+max(128, w.limit/2))
				if grow := w.limit - oldLimit; grow > 0 && w.inUse < w.limit {
					w.wakeLocked(min(grow, w.limit-w.inUse))
				}
				w.mu.Unlock()
				continue
			}
			if wasWoken && w.inUse < w.limit {
				w.wakeLocked(1)
			}
			w.mu.Unlock()
			return nil, false, "client_concurrency"
		case w.inUse < w.limit:
			w.inUse++
			if client != nil {
				client.Add(1)
			}
			if !w.congested && w.autoGrowCap > 0 && w.inUse >= w.limit*70/100 && w.limit < w.autoGrowCap {
				oldLimit := w.limit
				w.limit = min(w.autoGrowCap, w.limit+max(128, w.limit/2))
				if grow := w.limit - oldLimit; grow > 0 && w.inUse < w.limit {
					w.wakeLocked(min(grow, w.limit-w.inUse))
				}
			}
			w.mu.Unlock()
			return sync.OnceFunc(func() {
				w.mu.Lock()
				if client != nil {
					client.Add(-1)
				}
				w.inUse--
				if !w.closed && w.inUse < w.limit {
					w.wakeLocked(1)
				}
				w.mu.Unlock()
			}), true, ""
		}
		node := &permitWaiter{ch: make(chan struct{})}
		if wasWoken {
			w.enqueueHeadLocked(node)
			wasWoken = false
		} else {
			w.enqueueTailLocked(node)
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			w.mu.Lock()
			if node.woken {
				if !w.closed && w.inUse < w.limit {
					w.wakeLocked(1)
				}
			} else {
				w.removeWaiterLocked(node)
			}
			w.mu.Unlock()
			return nil, false, "context"
		case <-node.ch:
			wasWoken = true
		}
	}
}

func (w *permitWindow) Stats() (limit, inUse int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.limit, w.inUse
}

func (w *permitWindow) Close() {
	w.mu.Lock()
	w.closed = true
	w.wakeAllLocked()
	w.mu.Unlock()
}

// AdaptiveLimiter controls active work, excluding time parked on mailbox events.
type AdaptiveLimiter struct {
	permitWindow
	minLimit, maxLimit int
	clientInFlight     [1024]atomic.Int32
	dbStats            func() sql.DBStats
	stop, done         chan struct{}
	closeOnce          sync.Once
	latMu              sync.Mutex
	emaRTT, minRTT     time.Duration
	minima             [30]struct {
		second int64
		d      time.Duration
	}
}

func nofileLimit() int {
	var r syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &r) == nil && r.Cur > 0 {
		return int(min(r.Cur, 1<<30))
	}
	return 0
}

func newAdaptiveLimiter(dbStats func() sql.DBStats) *AdaptiveLimiter {
	return startAdaptiveLimiter(dbStats, nil, nil)
}

func startAdaptiveLimiter(dbStats func() sql.DBStats, shutdown <-chan struct{}, waiters *WaiterLimiter) *AdaptiveLimiter {
	p := runtime.GOMAXPROCS(0)
	maxLim := max(4096, nofileLimit()/5)
	initLim := min(maxLim, max(512, p*64))
	l := &AdaptiveLimiter{
		permitWindow: permitWindow{limit: initLim, autoGrowCap: maxLim},
		minLimit:     max(32, p*8), maxLimit: maxLim,
		dbStats: dbStats, stop: make(chan struct{}), done: make(chan struct{}),
	}
	go l.observe(shutdown, waiters)
	return l
}

func (l *AdaptiveLimiter) Acquire(ctx context.Context, clientKey string) (func(), bool, string) {
	h := uint32(2166136261)
	for i := 0; i < len(clientKey); i++ {
		h = (h ^ uint32(clientKey[i])) * 16777619
	}
	return l.acquire(ctx, &l.clientInFlight[h&1023])
}

func (l *AdaptiveLimiter) ObserveLatency(d time.Duration) {
	if d <= 0 {
		return
	}
	second := time.Now().Unix()
	l.latMu.Lock()
	defer l.latMu.Unlock()
	if l.emaRTT == 0 {
		l.emaRTT = d
	} else {
		l.emaRTT += (d - l.emaRTT) / 8
	}
	b := &l.minima[second%int64(len(l.minima))]
	if b.second != second || d < b.d {
		b.second, b.d = second, d
	}
}

func (l *AdaptiveLimiter) Close() {
	l.closeOnce.Do(func() { close(l.stop) })
	<-l.done
}

func (l *AdaptiveLimiter) adjust(now time.Time, stats sql.DBStats, waitDelta time.Duration, memoryHigh bool) {
	l.latMu.Lock()
	l.minRTT = 0
	for _, b := range l.minima {
		if b.d > 0 && now.Unix()-b.second < int64(len(l.minima)) && (l.minRTT == 0 || b.d < l.minRTT) {
			l.minRTT = b.d
		}
	}
	if l.minRTT == 0 {
		l.emaRTT = 0
	}
	slow := l.minRTT > 0 && l.emaRTT > 4*l.minRTT && l.emaRTT > 500*time.Millisecond
	l.latMu.Unlock()
	dbBusy := waitDelta > 50*time.Millisecond || stats.MaxOpenConnections > 0 && float64(stats.InUse)/float64(stats.MaxOpenConnections) >= .85
	l.mu.Lock()
	defer l.mu.Unlock()
	if dbBusy || slow || memoryHigh {
		l.congested = true
		l.limit = max(l.minLimit, l.limit*7/10)
	} else {
		l.congested = false
		if l.inUse >= l.limit*60/100 {
			oldLimit := l.limit
			l.limit = min(l.maxLimit, l.limit+max(32, l.limit/10))
			if grow := l.limit - oldLimit; grow > 0 && l.inUse < l.limit {
				l.wakeLocked(min(grow, l.limit-l.inUse))
			}
		}
	}
}

func (l *AdaptiveLimiter) observe(shutdown <-chan struct{}, waiters *WaiterLimiter) {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	defer close(l.done)
	defer l.permitWindow.Close()
	if waiters != nil {
		defer waiters.Close()
	}
	var (
		previous time.Duration
		memHigh  bool
		lastHeap uint64
		memTicks int
	)
	if l.dbStats != nil {
		previous = l.dbStats().WaitDuration
	}
	nextResize := time.Now().Add(5 * time.Second)
	samples := []metrics.Sample{{Name: heapObjectsMetric}}
	for {
		select {
		case <-l.stop:
			return
		case <-shutdown:
			return
		case now := <-t.C:
			var stats sql.DBStats
			if l.dbStats != nil {
				stats = l.dbStats()
			}
			if memTicks == 0 {
				metrics.Read(samples)
				lastHeap = samples[0].Value.Uint64()
				lim := debug.SetMemoryLimit(-1)
				memHigh = (lim > 0 && lim < math.MaxInt64 && lastHeap >= uint64(lim)/5*4) || cgroupMemoryHighAt(now)
			}
			memTicks++
			if memTicks >= 5 {
				memTicks = 0
			}
			l.adjust(now, stats, stats.WaitDuration-previous, memHigh)
			previous = stats.WaitDuration
			if waiters != nil && !now.Before(nextResize) {
				waiters.resize(lastHeap)
				nextResize = now.Add(5 * time.Second)
			}
		}
	}
}

// WaiterLimiter budgets long-lived HTTP connections separately from active work.
type WaiterLimiter struct{ permitWindow }

const cgroupMemoryMaxTTL = 30 * time.Second

var cgroupMemoryMaxPath = "/sys/fs/cgroup/memory.max"

var cgroupMemMaxCache struct {
	mu        sync.Mutex
	checkedAt time.Time
	limit     uint64
	valid     bool
}

func readCgroupUint(path string) (uint64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	var buf [64]byte
	n, readErr := f.Read(buf[:])
	_ = f.Close()
	if n <= 0 || (readErr != nil && !errors.Is(readErr, io.EOF)) {
		return 0, false
	}
	start, end := 0, n
	for start < end && (buf[start] == ' ' || buf[start] == '\t' || buf[start] == '\r' || buf[start] == '\n') {
		start++
	}
	for end > start && (buf[end-1] == ' ' || buf[end-1] == '\t' || buf[end-1] == '\r' || buf[end-1] == '\n') {
		end--
	}
	if start >= end {
		return 0, false
	}
	const maxUint64Div10 = math.MaxUint64 / 10
	const maxUint64Mod10 = math.MaxUint64 % 10
	var val uint64
	for i := start; i < end; i++ {
		ch := buf[i]
		if ch < '0' || ch > '9' {
			return 0, false
		}
		digit := uint64(ch - '0')
		if val > maxUint64Div10 || (val == maxUint64Div10 && digit > maxUint64Mod10) {
			return 0, false
		}
		val = val*10 + digit
	}
	return val, true
}

func readCgroupMemoryMax(now time.Time) (uint64, bool) {
	cgroupMemMaxCache.mu.Lock()
	if !cgroupMemMaxCache.checkedAt.IsZero() && now.Sub(cgroupMemMaxCache.checkedAt) < cgroupMemoryMaxTTL {
		limit, valid := cgroupMemMaxCache.limit, cgroupMemMaxCache.valid
		cgroupMemMaxCache.mu.Unlock()
		return limit, valid
	}
	cgroupMemMaxCache.mu.Unlock()

	limit, ok := readCgroupUint(cgroupMemoryMaxPath)
	valid := ok && limit > 0
	cgroupMemMaxCache.mu.Lock()
	cgroupMemMaxCache.checkedAt = now
	cgroupMemMaxCache.limit = limit
	cgroupMemMaxCache.valid = valid
	cgroupMemMaxCache.mu.Unlock()
	return limit, valid
}

func cgroupMemoryHighAt(now time.Time) bool {
	limit, valid := readCgroupMemoryMax(now)
	if !valid || limit == 0 {
		return false
	}
	used, ok := readCgroupUint("/sys/fs/cgroup/memory.current")
	if !ok {
		return false
	}
	return used >= limit/20*17
}

func cgroupMemoryHigh() bool {
	return cgroupMemoryHighAt(time.Now())
}

const heapObjectsMetric = "/memory/classes/heap/objects:bytes"

func NewWaiterLimiter() *WaiterLimiter {
	w := &WaiterLimiter{}
	samples := []metrics.Sample{{Name: heapObjectsMetric}}
	metrics.Read(samples)
	w.resize(samples[0].Value.Uint64())
	return w
}

func waiterCapacity(heap uint64) int {
	files := nofileLimit()
	if files == 0 {
		return 4096
	}
	available := uint64(1<<63 - 1)
	if limit := debug.SetMemoryLimit(-1); limit > 0 && limit < math.MaxInt64 {
		available = uint64(limit) - min(heap, uint64(limit))
	}
	if info, err := os.ReadFile("/proc/meminfo"); err == nil {
		for line := range strings.SplitSeq(string(info), "\n") {
			if value, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
				if kb, err := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(value, "kB")), 10, 64); err == nil {
					available = min(available, kb*1024)
				}
				break
			}
		}
	}
	// Inside a container /proc/meminfo may report the host's free memory.
	if limit, valid := readCgroupMemoryMax(time.Now()); valid {
		if used, ok := readCgroupUint("/sys/fs/cgroup/memory.current"); ok {
			available = min(available, limit-min(limit, used))
		}
	}
	return int(max(512, min(32768, uint64(files)*40/100, available/(128*1024))))
}

func (w *WaiterLimiter) resize(heap uint64) {
	n := waiterCapacity(heap)
	w.mu.Lock()
	oldLimit := w.limit
	w.limit = n
	if n > oldLimit && !w.closed && w.inUse < w.limit {
		w.wakeLocked(min(n-oldLimit, w.limit-w.inUse))
	}
	w.mu.Unlock()
}

func (w *WaiterLimiter) Acquire(ctx context.Context) (func(), bool) {
	release, ok, _ := w.acquire(ctx, nil)
	return release, ok
}
