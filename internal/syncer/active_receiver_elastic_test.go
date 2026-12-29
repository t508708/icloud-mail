package syncer

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
	"icloud-api/internal/store"
)

type elasticTestRepo struct {
	Repository
	aliasDemandRepository

	mu               sync.Mutex
	account          domain.Account
	alias            domain.Alias
	selfHealState    store.AccountSelfHeal
	enableSelfHeal   bool
	getAliasCalls    atomic.Int64
	getAccountCalls  atomic.Int64
	versionCalls     atomic.Int64
	failureCalls     atomic.Int64
	lastFailure      string
	globalVer        uint64
	aliasVer         uint64
	accountVer       uint64
	listening        bool
	invalidatedAccts []int64
}

func newElasticTestRepo(now time.Time) *elasticTestRepo {
	return &elasticTestRepo{
		account: domain.Account{
			ID:                 1,
			Email:              "owner@icloud.com",
			Enabled:            true,
			ReceiveMode:        domain.ReceiveModeIMAP,
			IMAPUsername:       "owner@icloud.com",
			PasswordCiphertext: "secret",
			UpdatedAt:          now.Add(-time.Hour),
		},
		alias: domain.Alias{
			ID:        101,
			AccountID: 1,
			Address:   "alias@icloud.com",
			Enabled:   true,
			CreatedAt: now.Add(-10 * time.Minute),
		},
		selfHealState: store.AccountSelfHeal{AccountID: 1, State: "healthy"},
		globalVer:     1,
		aliasVer:      1,
		accountVer:    1,
		listening:     true,
	}
}

func (r *elasticTestRepo) GetAlias(_ context.Context, id int64) (domain.Alias, error) {
	r.getAliasCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.alias.ID {
		return domain.Alias{}, store.ErrNotFound
	}
	return r.alias, nil
}

func (r *elasticTestRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.getAccountCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != r.account.ID {
		return domain.Account{}, store.ErrNotFound
	}
	return r.account, nil
}

func (r *elasticTestRepo) ListEnabledAliasesByAccount(_ context.Context, _ int64) ([]domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return []domain.Alias{r.alias}, nil
}

func (r *elasticTestRepo) ListMailboxSnapshotPositions(context.Context, int64) (map[int64]domain.MailboxSnapshotPosition, error) {
	return nil, nil
}

func (r *elasticTestRepo) GetIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error) {
	return domain.IMAPSyncState{}, store.ErrNotFound
}

func (r *elasticTestRepo) ApplyMailboxSync(context.Context, int64, time.Time, []domain.Alias, domain.MailboxSyncResult, time.Time) error {
	return nil
}

func (r *elasticTestRepo) RecordMailboxSyncFailure(_ context.Context, _ int64, _ time.Time, msg string, _ time.Time) error {
	r.failureCalls.Add(1)
	r.mu.Lock()
	r.lastFailure = msg
	r.mu.Unlock()
	return nil
}

func (r *elasticTestRepo) MailboxScopeVersion(aliasID, accountID int64) (uint64, uint64, uint64, bool) {
	r.versionCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = aliasID
	_ = accountID
	return r.globalVer, r.aliasVer, r.accountVer, r.listening
}

func (r *elasticTestRepo) InvalidateAccountScope(accountID int64) {
	r.mu.Lock()
	r.invalidatedAccts = append(r.invalidatedAccts, accountID)
	r.accountVer++
	r.mu.Unlock()
}

type elasticSelfHealRepo struct {
	*elasticTestRepo
	getSelfHealCalls atomic.Int64
}

func (r *elasticSelfHealRepo) GetAccountSelfHeal(context.Context, int64) (store.AccountSelfHeal, error) {
	r.getSelfHealCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.selfHealState, nil
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	c.now = c.now.Add(d)
	t := c.now
	c.mu.Unlock()
	return t
}

func TestActiveReceiverThreeStateWindows(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	repo := newElasticTestRepo(clock.Now())
	manager := New(repo, plainCipher{}, nil, nil, time.Minute, 2)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	var (
		syncCalls   atomic.Int32
		emitNewMail atomic.Bool
		syncErrMu   sync.Mutex
		syncErr     error
	)
	pushCh := make(chan struct{}, 8)
	dropWatch := make(chan struct{})
	allowWatch := make(chan struct{})
	watchReady := make(chan struct{}, 1)

	receiver := NewActiveReceiver(context.Background(), manager, func(ctx context.Context, _ domain.Account, _ string, notify func()) error {
		select {
		case <-allowWatch:
		case <-ctx.Done():
			return ctx.Err()
		}
		notify()
		select {
		case watchReady <- struct{}{}:
		default:
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-dropWatch:
				return errors.New("watch dropped")
			case <-pushCh:
				notify()
			}
		}
	})
	receiver.nowFn = clock.Now
	receiver.syncAccount = func(ctx context.Context, _ int64) error {
		syncCalls.Add(1)
		if emitNewMail.Load() {
			markActiveSyncNewMail(ctx)
		}
		syncErrMu.Lock()
		err := syncErr
		syncErrMu.Unlock()
		return err
	}
	defer receiver.Close()

	// Verify pending arm before worker start is adopted and bounded.
	receiver.ArmAccount(1, 10*time.Minute) // clamped to 5m
	for id := int64(10000); id < 10000+maxPendingArms+25; id++ {
		receiver.ArmAccount(id, 30*time.Second)
	}
	receiver.mu.Lock()
	if len(receiver.pendingArms) > maxPendingArms {
		receiver.mu.Unlock()
		t.Fatalf("pendingArms exceeded cap %d: got %d", maxPendingArms, len(receiver.pendingArms))
	}
	// Ensure account 1 still has a pending arm (refresh if evicted during cap test).
	receiver.mu.Unlock()
	receiver.ArmAccount(1, 0) // default 90s

	// Initial empty-mailbox sync (lastSync.IsZero()) must happen immediately even if armed/idle.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("initial SyncAlias: %v", err)
	}
	if syncCalls.Load() != 1 {
		t.Fatalf("initial SyncAlias syncCalls = %d, want 1", syncCalls.Load())
	}

	// Wait for IDLE watch to connect and finish its initial notify sync.
	close(allowWatch)
	select {
	case <-watchReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchReady")
	}
	waitSettled := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			receiver.mu.Lock()
			w := receiver.workers[1]
			done := w != nil && w.connected && w.committed == w.generation && w.err == nil && !w.lastSync.IsZero()
			receiver.mu.Unlock()
			if done {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("worker did not settle after notify")
	}
	waitSettled()

	// Adopted pending arm: armedAt=t0, armedUntil=t0+90s -> modeArmedOTP 0~30s => 15s.
	receiver.mu.Lock()
	w := receiver.workers[1]
	if w.idleWindow < idleWindowMin || w.idleWindow > idleWindowMax {
		receiver.mu.Unlock()
		t.Fatalf("worker idleWindow = %v, want [%v, %v]", w.idleWindow, idleWindowMin, idleWindowMax)
	}
	if got := receiver.effectiveFreshnessLocked(w, clock.Now()); got != 15*time.Second {
		receiver.mu.Unlock()
		t.Fatalf("armed 0~30s freshness = %v, want 15s", got)
	}
	// Check deterministic spread across different account IDs.
	distinct := make(map[time.Duration]struct{})
	for id := int64(1); id <= 32; id++ {
		iw := workerIdleWindow(id)
		if iw < idleWindowMin || iw > idleWindowMax {
			receiver.mu.Unlock()
			t.Fatalf("workerIdleWindow(%d) = %v outside [90s, 120s]", id, iw)
		}
		distinct[iw] = struct{}{}
	}
	if len(distinct) < 8 {
		receiver.mu.Unlock()
		t.Fatalf("expected deterministic jitter spread across accounts, got %d distinct values", len(distinct))
	}
	receiver.mu.Unlock()

	// MailboxChanges hint must reflect armed 15s window.
	_, hint := receiver.MailboxChanges(1)
	if hint <= 0 || hint > 15*time.Second {
		t.Fatalf("MailboxChanges armed 0~30s hint = %v, want (0, 15s]", hint)
	}

	// Simulate 2 missed pushes during armed 0~30s fallback -> narrows window to 10s.
	emitNewMail.Store(true)
	beforeFallback := syncCalls.Load()
	clock.Advance(15 * time.Second)
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("fallback sync 1: %v", err)
	}
	if syncCalls.Load() != beforeFallback+1 {
		t.Fatalf("expected fallback sync 1 to trigger, calls=%d", syncCalls.Load())
	}

	// Re-arm fresh at current time and trigger 2nd missed push at +15s (still < 30s).
	receiver.mu.Lock()
	w = receiver.workers[1]
	w.armedAt = clock.Now()
	w.armedUntil = clock.Now().Add(90 * time.Second)
	receiver.mu.Unlock()

	clock.Advance(15 * time.Second)
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("fallback sync 2: %v", err)
	}
	emitNewMail.Store(false)

	receiver.mu.Lock()
	w = receiver.workers[1]
	if w.missedPushCount != 2 {
		receiver.mu.Unlock()
		t.Fatalf("missedPushCount = %d, want 2", w.missedPushCount)
	}
	if got := receiver.effectiveFreshnessLocked(w, clock.Now()); got != 10*time.Second {
		receiver.mu.Unlock()
		t.Fatalf("armed with missedPushCount>=2 freshness = %v, want 10s", got)
	}
	receiver.mu.Unlock()

	// Receiving a real IDLE push resets missedPushCount back to 0 (window returns to 15s).
	pushCh <- struct{}{}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		reset := receiver.workers[1].missedPushCount == 0 && receiver.workers[1].committed == receiver.workers[1].generation
		receiver.mu.Unlock()
		if reset {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	receiver.mu.Lock()
	w = receiver.workers[1]
	if w.missedPushCount != 0 {
		receiver.mu.Unlock()
		t.Fatalf("expected push to reset missedPushCount to 0, got %d", w.missedPushCount)
	}
	// Verify armed 0~30s -> 15s, 30~60s -> 25s, >=60s -> 45s, expired -> idleWindow (90s~120s).
	baseArmed := clock.Now()
	w.armedAt = baseArmed
	w.armedUntil = baseArmed.Add(90 * time.Second)
	if got := receiver.effectiveFreshnessLocked(w, baseArmed.Add(10*time.Second)); got != 15*time.Second {
		receiver.mu.Unlock()
		t.Fatalf("armed +10s freshness = %v, want 15s", got)
	}
	if got := receiver.effectiveFreshnessLocked(w, baseArmed.Add(30*time.Second)); got != 25*time.Second {
		receiver.mu.Unlock()
		t.Fatalf("armed +30s freshness = %v, want 25s", got)
	}
	if got := receiver.effectiveFreshnessLocked(w, baseArmed.Add(60*time.Second)); got != 45*time.Second {
		receiver.mu.Unlock()
		t.Fatalf("armed +60s freshness = %v, want 45s", got)
	}
	if got := receiver.effectiveFreshnessLocked(w, baseArmed.Add(95*time.Second)); got != w.idleWindow {
		receiver.mu.Unlock()
		t.Fatalf("idle freshness = %v, want worker idleWindow %v", got, w.idleWindow)
	}
	// Newly created alias after lastSync must trigger immediate sync even inside idleWindow.
	w.lastSync = clock.Now()
	w.armedUntil = time.Time{}
	receiver.mu.Unlock()

	repo.mu.Lock()
	repo.alias.CreatedAt = clock.Now().Add(time.Second)
	repo.accountVer++ // force bypass fast-path so new CreatedAt is observed
	repo.mu.Unlock()
	callsBeforeNewAlias := syncCalls.Load()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("new alias immediate sync: %v", err)
	}
	if syncCalls.Load() != callsBeforeNewAlias+1 {
		t.Fatalf("expected newly created alias to sync immediately, calls=%d want %d", syncCalls.Load(), callsBeforeNewAlias+1)
	}

	// Disconnect watch -> modeFallback => 8s.
	close(dropWatch)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		disconnected := !receiver.workers[1].connected
		receiver.mu.Unlock()
		if disconnected {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	receiver.mu.Lock()
	w = receiver.workers[1]
	if got := receiver.effectiveFreshnessLocked(w, clock.Now()); got != 8*time.Second {
		receiver.mu.Unlock()
		t.Fatalf("fallback freshness = %v, want 8s", got)
	}
	// Custom tiny test freshness (< 5s) must still be respected when connected.
	w.connected = true
	receiver.freshness = 25 * time.Millisecond
	if got := receiver.effectiveFreshnessLocked(w, clock.Now()); got != 25*time.Millisecond {
		receiver.mu.Unlock()
		t.Fatalf("custom small test freshness = %v, want 25ms", got)
	}
	receiver.mu.Unlock()
}

func TestActiveReceiverFirstEmptyMailboxFailureReturnsError(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
	repo := newElasticTestRepo(clock.Now())
	manager := New(repo, plainCipher{}, nil, nil, time.Minute, 1)
	receiver := NewActiveReceiver(context.Background(), manager, nil)
	receiver.nowFn = clock.Now
	wantErr := errors.New("upstream imap failure")
	receiver.syncAccount = func(context.Context, int64) error { return wantErr }
	defer receiver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); !errors.Is(err, wantErr) {
		t.Fatalf("initial empty mailbox SyncAlias err = %v, want %v", err, wantErr)
	}
}

func TestActiveReceiverHotMemoryFastPath(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC))
	baseRepo := newElasticTestRepo(clock.Now())
	repo := &elasticSelfHealRepo{elasticTestRepo: baseRepo}
	manager := New(repo, plainCipher{}, nil, nil, time.Minute, 2)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	watchReady := make(chan struct{}, 1)
	receiver := NewActiveReceiver(context.Background(), manager, func(ctx context.Context, _ domain.Account, _ string, notify func()) error {
		notify()
		select {
		case watchReady <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	})
	receiver.nowFn = clock.Now
	receiver.syncAccount = func(context.Context, int64) error { return nil }
	defer receiver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Cold call populates worker & aliasMetaCache.
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("cold SyncAlias: %v", err)
	}
	select {
	case <-watchReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchReady")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		w := receiver.workers[1]
		settled := w != nil && w.connected && w.committed == w.generation && !w.lastSync.IsZero()
		receiver.mu.Unlock()
		if settled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Reset counters: subsequent hot calls within 30s & idleWindow must hit memory fast path (0 DB calls).
	repo.getAliasCalls.Store(0)
	repo.getAccountCalls.Store(0)
	for i := 0; i < 5; i++ {
		clock.Advance(2 * time.Second)
		if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
			t.Fatalf("hot SyncAlias #%d: %v", i, err)
		}
	}
	if gotAlias, gotAcct := repo.getAliasCalls.Load(), repo.getAccountCalls.Load(); gotAlias != 0 || gotAcct != 0 {
		t.Fatalf("hot fast path must perform 0 DB reads, got GetAlias=%d GetAccount=%d", gotAlias, gotAcct)
	}

	// Bumping aliasVer forces authoritative fallback and refreshes cache.
	repo.mu.Lock()
	repo.aliasVer++
	repo.mu.Unlock()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("SyncAlias after aliasVer bump: %v", err)
	}
	if repo.getAliasCalls.Load() == 0 || repo.getAccountCalls.Load() == 0 {
		t.Fatalf("expected authoritative read after aliasVer bump, got GetAlias=%d GetAccount=%d", repo.getAliasCalls.Load(), repo.getAccountCalls.Load())
	}

	// Immediately hot again with refreshed aliasVer.
	repo.getAliasCalls.Store(0)
	repo.getAccountCalls.Store(0)
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("SyncAlias re-warmed: %v", err)
	}
	if repo.getAliasCalls.Load() != 0 || repo.getAccountCalls.Load() != 0 {
		t.Fatalf("expected 0 DB reads after cache refresh, got GetAlias=%d GetAccount=%d", repo.getAliasCalls.Load(), repo.getAccountCalls.Load())
	}

	// Bumping globalVer forces authoritative fallback.
	repo.mu.Lock()
	repo.globalVer++
	repo.mu.Unlock()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("SyncAlias after globalVer bump: %v", err)
	}
	if repo.getAliasCalls.Load() == 0 || repo.getAccountCalls.Load() == 0 {
		t.Fatalf("expected authoritative read after globalVer bump")
	}

	// listening=false forces authoritative fallback.
	repo.getAliasCalls.Store(0)
	repo.getAccountCalls.Store(0)
	repo.mu.Lock()
	repo.listening = false
	repo.mu.Unlock()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("SyncAlias with listening=false: %v", err)
	}
	if repo.getAliasCalls.Load() == 0 || repo.getAccountCalls.Load() == 0 {
		t.Fatalf("expected authoritative read when listening=false")
	}

	// Quarantine isolation invalidates aliasMetaCache & repo account scope.
	repo.mu.Lock()
	repo.listening = true
	repo.selfHealState = store.AccountSelfHeal{AccountID: 1, State: "quarantined"}
	repo.accountVer++
	repo.mu.Unlock()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatalf("SyncAlias quarantined err = %v, want ErrAccountQuarantined", err)
	}
	repo.mu.Lock()
	invalidated := append([]int64(nil), repo.invalidatedAccts...)
	repo.mu.Unlock()
	if len(invalidated) == 0 || invalidated[0] != 1 {
		t.Fatalf("expected InvalidateAccountScope(1) on isolation, got %v", invalidated)
	}
	if _, stillCached := receiver.aliasMeta.get(repo.alias.ID); stillCached {
		t.Fatal("expected aliasMeta entry to be invalidated on isolation")
	}
}

func TestErrEgressPacedExemptFromFailureRecordingAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	repo := newElasticTestRepo(now)
	var fetchErr atomic.Pointer[error]
	pacedErr := fmt.Errorf("connect IMAP: %w", mailfetch.ErrEgressPaced)
	fetchErr.Store(&pacedErr)

	fetcher := &regressionFetcher{
		fetchFn: func(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
			return domain.MailboxSyncResult{}, *fetchErr.Load()
		},
	}
	manager := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)

	// 5 consecutive ErrEgressPaced results must NEVER record a sync failure.
	for i := 0; i < 5; i++ {
		err := manager.SyncAccountWithTimeout(context.Background(), 1)
		if !errors.Is(err, mailfetch.ErrEgressPaced) {
			t.Fatalf("attempt %d err = %v, want ErrEgressPaced", i+1, err)
		}
	}
	if got := repo.failureCalls.Load(); got != 0 {
		t.Fatalf("RecordMailboxSyncFailure called %d times for ErrEgressPaced, want 0", got)
	}

	// Real upstream network timeout must still be recorded normally.
	timeoutErr := errors.New("read tcp 10.0.0.1:993: i/o timeout")
	fetchErr.Store(&timeoutErr)
	if err := manager.SyncAccountWithTimeout(context.Background(), 1); err == nil {
		t.Fatal("expected timeout error from SyncAccountWithTimeout")
	}
	if got := repo.failureCalls.Load(); got != 1 {
		t.Fatalf("RecordMailboxSyncFailure called %d times for real timeout, want 1", got)
	}

	// ActiveReceiver.run must keep ErrEgressPaced on short 1s..1.5s backoff without escalating.
	clock := newFakeClock(now)
	receiver := NewActiveReceiver(context.Background(), manager, nil)
	receiver.nowFn = clock.Now
	receiver.syncAccount = func(context.Context, int64) error { return pacedErr }
	defer receiver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); !errors.Is(err, mailfetch.ErrEgressPaced) {
		t.Fatalf("ActiveReceiver SyncAlias err = %v, want ErrEgressPaced", err)
	}
	receiver.mu.Lock()
	w := receiver.workers[1]
	backoff := w.nextTry.Sub(clock.Now())
	receiver.mu.Unlock()
	if backoff < time.Second || backoff > 1500*time.Millisecond {
		t.Fatalf("ErrEgressPaced backoff = %v, want [1s, 1.5s]", backoff)
	}
}

func TestDynamicSemaphoreConcurrentResizeAndManagerElasticity(t *testing.T) {
	sem := newDynamicSemaphore(4)
	const workers = 200

	var (
		wg         sync.WaitGroup
		completed  atomic.Int32
		stopResize = make(chan struct{})
	)

	// Concurrently expand and shrink semaphore across extreme bounds while 200 goroutines contend.
	var resizerWG sync.WaitGroup
	resizerWG.Add(1)
	go func() {
		defer resizerWG.Done()
		limits := []int{1, 16, 2, 32, 1, 8, 24, 3, 12}
		for i := 0; ; i++ {
			select {
			case <-stopResize:
				return
			default:
				sem.SetLimit(limits[i%len(limits)])
				runtime.Gosched()
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%10 == 0 {
				if release, ok := sem.TryAcquire(); ok {
					runtime.Gosched()
					release()
					release() // idempotent release check
				}
			}
			release, err := sem.Acquire(ctx, nil)
			if err != nil {
				t.Errorf("worker %d Acquire failed: %v", idx, err)
				return
			}
			runtime.Gosched()
			release()
			release() // idempotent release check
			completed.Add(1)
		}(i)
	}

	wg.Wait()
	close(stopResize)
	resizerWG.Wait()

	if got := completed.Load(); got != workers {
		t.Fatalf("completed = %d, want %d", got, workers)
	}
	if got := sem.InUse(); got != 0 {
		t.Fatalf("semaphore leaked holders: InUse() = %d, want 0", got)
	}

	// Verify context cancellation unblocks waiter cleanly.
	sem.SetLimit(1)
	hold, err := sem.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatalf("initial Acquire: %v", err)
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer waitCancel()
	if _, err := sem.Acquire(waitCtx, nil); !errors.Is(err, context.DeadlineExceeded) {
		hold()
		t.Fatalf("canceled Acquire err = %v, want DeadlineExceeded", err)
	}
	// Expanding while a goroutine waits must wake it without releasing the existing holder.
	acquiredCh := make(chan func(), 1)
	go func() {
		rel, acqErr := sem.Acquire(context.Background(), nil)
		if acqErr == nil {
			acquiredCh <- rel
		}
	}()
	time.Sleep(15 * time.Millisecond)
	sem.SetLimit(2)
	select {
	case rel2 := <-acquiredCh:
		rel2()
	case <-time.After(2 * time.Second):
		hold()
		t.Fatal("expanding dynamicSemaphore did not wake waiting goroutine")
	}
	hold()
	if got := sem.InUse(); got != 0 {
		t.Fatalf("InUse() after release = %d, want 0", got)
	}

	// Verify Manager adaptive defaults and runtime SetSyncConcurrency.
	m := New(newSyncerRegressionRepo(), plainCipher{}, &regressionFetcher{}, nil, time.Minute, 0)
	wantDefault := min(max(runtime.GOMAXPROCS(0)*4, 8), 64)
	if got := m.syncSlots.Limit(); got != wantDefault {
		t.Fatalf("New(..., 0) syncSlots.Limit() = %d, want %d", got, wantDefault)
	}
	wantDemand := min(max(wantDefault*3, 32), 1024)
	if got := m.demandSlots.Limit(); got != wantDemand {
		t.Fatalf("New(..., 0) demandSlots.Limit() = %d, want %d", got, wantDemand)
	}
	m.SetSyncConcurrency(48)
	if m.syncSlots.Limit() != 48 || m.demandSlots.Limit() != 144 {
		t.Fatalf("SetSyncConcurrency(48): sync=%d demand=%d", m.syncSlots.Limit(), m.demandSlots.Limit())
	}
	m.SetSyncConcurrency(512)
	if m.syncSlots.Limit() != 512 || m.demandSlots.Limit() != 1024 {
		t.Fatalf("SetSyncConcurrency(512): sync=%d demand=%d", m.syncSlots.Limit(), m.demandSlots.Limit())
	}
}

func TestActiveReceiverTickVersionSkipAndFallbacks(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC))
	baseRepo := newElasticTestRepo(clock.Now())
	repo := &elasticSelfHealRepo{elasticTestRepo: baseRepo}
	manager := New(repo, plainCipher{}, nil, nil, time.Minute, 2)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	var (
		syncErrMu sync.Mutex
		syncErr   error
	)
	receiver := NewActiveReceiver(context.Background(), manager, nil)
	receiver.nowFn = clock.Now
	receiver.idleTTL = 30 * time.Minute
	receiver.tickInterval = 15 * time.Millisecond
	receiver.syncAccount = func(context.Context, int64) error {
		syncErrMu.Lock()
		err := syncErr
		syncErrMu.Unlock()
		return err
	}
	defer receiver.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("initial SyncAlias: %v", err)
	}

	// 1. Version unchanged within 60s: multiple ticks must skip both GetAccount and GetAccountSelfHeal.
	repo.getAccountCalls.Store(0)
	repo.getSelfHealCalls.Store(0)
	clock.Advance(45 * time.Second)
	time.Sleep(85 * time.Millisecond) // >= 5 ticks
	if gotAcct, gotSH := repo.getAccountCalls.Load(), repo.getSelfHealCalls.Load(); gotAcct != 0 || gotSH != 0 {
		t.Fatalf("unchanged version within 60s should skip DB reads, got GetAccount=%d GetAccountSelfHeal=%d", gotAcct, gotSH)
	}

	// 2. Advance past 60s (but < 3m): self-heal fallback runs once, GetAccount still skipped!
	clock.Advance(20 * time.Second) // total +65s
	deadline := time.Now().Add(time.Second)
	for repo.getSelfHealCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if repo.getSelfHealCalls.Load() == 0 {
		t.Fatal("expected GetAccountSelfHeal fallback after 60s")
	}
	if got := repo.getAccountCalls.Load(); got != 0 {
		t.Fatalf("GetAccount must still be skipped at +65s, got %d", got)
	}
	// Additional ticks right after 60s check must stay quiet.
	repo.getSelfHealCalls.Store(0)
	time.Sleep(50 * time.Millisecond)
	if got := repo.getSelfHealCalls.Load(); got != 0 {
		t.Fatalf("expected no repeated GetAccountSelfHeal within 60s cooldown, got %d", got)
	}

	// 3. After a sync failure, next tick must re-check GetAccountSelfHeal immediately (<60s), still skipping GetAccount.
	// Reset counters BEFORE triggering the failed sync to avoid racing with the 15ms ticker.
	repo.getSelfHealCalls.Store(0)
	repo.getAccountCalls.Store(0)
	syncErrMu.Lock()
	syncErr = errors.New("temporary imap timeout")
	syncErrMu.Unlock()
	clock.Advance(10 * time.Second) // total +75s (10s since last self-heal check)
	receiver.mu.Lock()
	w := receiver.workers[1]
	w.lastAccess = clock.Now()
	w.generation++
	select {
	case w.wake <- struct{}{}:
	default:
	}
	receiver.mu.Unlock()
	// Expect >= 2 GetAccountSelfHeal calls: 1 immediately on sync error + 1 on the next tick due to lastSyncErrored.
	deadline = time.Now().Add(time.Second)
	for repo.getSelfHealCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := repo.getSelfHealCalls.Load(); got < 2 {
		t.Fatalf("expected immediate GetAccountSelfHeal re-check on tick after sync error (>=2 calls), got %d", got)
	}
	if got := repo.getAccountCalls.Load(); got != 0 {
		t.Fatalf("GetAccount must still be skipped after transient sync error, got %d", got)
	}
	// Recover sync so worker settles cleanly.
	syncErrMu.Lock()
	syncErr = nil
	syncErrMu.Unlock()
	receiver.mu.Lock()
	w = receiver.workers[1]
	w.nextTry = time.Time{}
	w.lastAccess = clock.Now()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	receiver.mu.Unlock()
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		clean := receiver.workers[1] != nil && receiver.workers[1].err == nil && receiver.workers[1].committed == receiver.workers[1].generation
		receiver.mu.Unlock()
		if clean {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 4. Advance past 3m full-check fallback: GetAccount runs once and refreshes baseline.
	repo.getAccountCalls.Store(0)
	clock.Advance(2*time.Minute + 15*time.Second) // total +3m30s
	receiver.mu.Lock()
	receiver.workers[1].lastAccess = clock.Now()
	receiver.mu.Unlock()
	deadline = time.Now().Add(time.Second)
	for repo.getAccountCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if repo.getAccountCalls.Load() == 0 {
		t.Fatal("expected full GetAccount verification after 3m fallback interval")
	}
	// Immediately after 3m refresh, subsequent ticks skip GetAccount again.
	repo.getAccountCalls.Store(0)
	clock.Advance(20 * time.Second)
	time.Sleep(55 * time.Millisecond)
	if got := repo.getAccountCalls.Load(); got != 0 {
		t.Fatalf("expected GetAccount skipped again right after 3m baseline refresh, got %d", got)
	}

	// 5. Listening=false forces full verification on tick.
	repo.mu.Lock()
	repo.listening = false
	repo.mu.Unlock()
	deadline = time.Now().Add(time.Second)
	for repo.getAccountCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if repo.getAccountCalls.Load() == 0 {
		t.Fatal("expected full verification when listening=false")
	}
	repo.mu.Lock()
	repo.listening = true
	repo.mu.Unlock()
	// Wait deterministically for the tick loop to observe listening=true, rebuild
	// its baseline, and complete at least two consecutive version-skipped ticks
	// without calling GetAccount (avoids CPU-starvation flakes under parallel go test).
	baselineDeadline := time.Now().Add(2 * time.Second)
	restored := false
	for time.Now().Before(baselineDeadline) {
		vStart := repo.versionCalls.Load()
		aStart := repo.getAccountCalls.Load()
		for repo.versionCalls.Load()-vStart < 2 && time.Now().Before(baselineDeadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if repo.versionCalls.Load()-vStart >= 2 && repo.getAccountCalls.Load() == aStart {
			restored = true
			break
		}
	}
	if !restored {
		t.Fatalf("expected version skip restored after listening=true (getAccountCalls=%d)", repo.getAccountCalls.Load())
	}

	// 6. Account version bump + disable triggers immediate full check and stops worker.
	repo.mu.Lock()
	repo.account.Enabled = false
	repo.accountVer++
	repo.mu.Unlock()
	select {
	case <-w.done:
	case <-time.After(time.Second):
		t.Fatal("worker did not exit after accountVer bump + disable")
	}
	if repo.getAccountCalls.Load() == 0 {
		t.Fatal("expected GetAccount verification on accountVer bump")
	}
}

type activeSyncCursorRepo struct {
	*elasticTestRepo
	stateMu      sync.Mutex
	imapState    domain.IMAPSyncState
	hasIMAPState bool
	getStateCnt  atomic.Int64
}

func (r *activeSyncCursorRepo) GetIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error) {
	r.getStateCnt.Add(1)
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if !r.hasIMAPState {
		return domain.IMAPSyncState{}, store.ErrNotFound
	}
	return r.imapState, nil
}

func (r *activeSyncCursorRepo) ApplyMailboxSync(_ context.Context, _ int64, _ time.Time, _ []domain.Alias, result domain.MailboxSyncResult, syncedAt time.Time) error {
	r.stateMu.Lock()
	r.imapState = result.State
	if r.imapState.UpdatedAt.IsZero() {
		r.imapState.UpdatedAt = syncedAt
	}
	r.hasIMAPState = true
	r.stateMu.Unlock()
	return nil
}

type activeTestFetcher struct {
	*regressionFetcher
}

func (f *activeTestFetcher) FetchActiveIncremental(ctx context.Context, account domain.Account, password string, aliases []domain.Alias, state *domain.IMAPSyncState, positions map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	return f.FetchIncremental(ctx, account, password, aliases, state, positions)
}

func TestSyncActiveAccountNoRedundantGetIMAPSyncStateAndMissedPush(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC))
	repo := &activeSyncCursorRepo{elasticTestRepo: newElasticTestRepo(clock.Now())}

	var nextUID atomic.Uint32
	nextUID.Store(10)
	fetcher := &activeTestFetcher{
		regressionFetcher: &regressionFetcher{
			fetchFn: func(_ context.Context, _ domain.Account, _ string, _ []domain.Alias, _ *domain.IMAPSyncState, _ map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
				uid := nextUID.Add(5)
				return domain.MailboxSyncResult{
					State: domain.IMAPSyncState{
						AccountID:   1,
						UIDValidity: 77,
						LastUID:     uid,
						UpdatedAt:   time.Now().UTC(),
					},
				}, nil
			},
		},
	}
	manager := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	watchReady := make(chan struct{}, 1)
	receiver := NewActiveReceiver(context.Background(), manager, func(ctx context.Context, _ domain.Account, _ string, notify func()) error {
		notify()
		select {
		case watchReady <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	})
	receiver.nowFn = clock.Now
	defer receiver.Close()

	// Arm OTP window so fallback sync finding new mail increments missedPushCount.
	receiver.ArmAccount(1, 90*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("initial SyncAlias: %v", err)
	}
	select {
	case <-watchReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchReady")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		w := receiver.workers[1]
		settled := w != nil && w.connected && w.committed == w.generation && !w.lastSync.IsZero()
		receiver.mu.Unlock()
		if settled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Reset counter and perform one real SyncActiveAccount fallback pass via ActiveReceiver.
	repo.getStateCnt.Store(0)
	clock.Advance(15 * time.Second)
	if err := receiver.SyncAlias(ctx, repo.alias.ID); err != nil {
		t.Fatalf("fallback SyncAlias: %v", err)
	}

	// Single active sync should only call GetIMAPSyncState twice (load state + active publish verify),
	// NOT 4 times (eliminating SyncActiveAccount's redundant before/after reads).
	if got := repo.getStateCnt.Load(); got != 2 {
		t.Fatalf("GetIMAPSyncState calls during single SyncActiveAccount = %d, want 2", got)
	}

	receiver.mu.Lock()
	missed := receiver.workers[1].missedPushCount
	receiver.mu.Unlock()
	if missed != 1 {
		t.Fatalf("missedPushCount = %d, want 1 (cursorAdvanced must invoke markActiveSyncNewMail)", missed)
	}
}

func TestAliasMetaCacheCooldownAndBatchEviction(t *testing.T) {
	base := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	cache := &aliasMetaCache{
		maxEntries: 64,
		evictBatch: 16,
	}

	// Fill cache to capacity with fresh entries.
	for i := int64(1); i <= 64; i++ {
		cache.set(aliasMetaEntry{
			aliasID:    i,
			accountID:  (i % 4) + 1,
			verifiedAt: base.Add(time.Duration(i) * time.Millisecond),
		}, base.Add(100*time.Millisecond))
	}
	if cache.fullSweeps != 0 {
		t.Fatalf("unexpected fullSweeps before capacity overflow: %d", cache.fullSweeps)
	}

	// Trigger overflow at t=200ms: performs 1 full sweep, then batch-evicts 16 entries leaving 48+1=49.
	cache.set(aliasMetaEntry{
		aliasID:    65,
		accountID:  2,
		verifiedAt: base.Add(200 * time.Millisecond),
	}, base.Add(200*time.Millisecond))
	if cache.fullSweeps != 1 {
		t.Fatalf("fullSweeps after first overflow = %d, want 1", cache.fullSweeps)
	}
	if got := len(cache.entries); got != 49 {
		t.Fatalf("len(entries) after batch eviction = %d, want 49", got)
	}

	// Insert 30 more items within the 1s sweep cooldown: must NOT trigger another full sweep,
	// and must keep len(entries) <= 64 and entries/byAccount strictly consistent.
	for i := int64(66); i <= 95; i++ {
		cache.set(aliasMetaEntry{
			aliasID:    i,
			accountID:  (i % 4) + 1,
			verifiedAt: base.Add(300*time.Millisecond + time.Duration(i)*time.Millisecond),
		}, base.Add(500*time.Millisecond))
	}
	if cache.fullSweeps != 1 {
		t.Fatalf("fullSweeps during 1s cooldown = %d, want 1", cache.fullSweeps)
	}
	if len(cache.entries) > 64 {
		t.Fatalf("len(entries) exceeded capacity 64: got %d", len(cache.entries))
	}
	indexedCount := 0
	for acctID, set := range cache.byAccount {
		for aliasID := range set {
			e, ok := cache.entries[aliasID]
			if !ok || e.accountID != acctID {
				t.Fatalf("byAccount index mismatch for account=%d alias=%d", acctID, aliasID)
			}
			indexedCount++
		}
	}
	if indexedCount != len(cache.entries) {
		t.Fatalf("byAccount total=%d != len(entries)=%d", indexedCount, len(cache.entries))
	}

	// After > 1s cooldown and > 30s TTL, next overflow triggers a second full sweep removing expired items.
	for i := int64(96); len(cache.entries) < 64; i++ {
		cache.set(aliasMetaEntry{
			aliasID:    i,
			accountID:  1,
			verifiedAt: base.Add(500 * time.Millisecond),
		}, base.Add(500*time.Millisecond))
	}
	cache.set(aliasMetaEntry{
		aliasID:    999,
		accountID:  9,
		verifiedAt: base.Add(40 * time.Second),
	}, base.Add(40*time.Second))
	if cache.fullSweeps != 2 {
		t.Fatalf("fullSweeps after cooldown elapsed = %d, want 2", cache.fullSweeps)
	}
	if len(cache.entries) != 1 {
		t.Fatalf("expected expired entries purged by second full sweep, got len=%d", len(cache.entries))
	}
}

func TestActiveReceiverWaitDemandSyncAndArmEpochReset(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 12, 29, 6, 21, 0, 0, time.UTC))
	repo := &activeSyncCursorRepo{elasticTestRepo: newElasticTestRepo(clock.Now())}

	var syncCalls atomic.Int32
	var nextUID atomic.Uint32
	nextUID.Store(10)
	fetcher := &activeTestFetcher{
		regressionFetcher: &regressionFetcher{
			fetchFn: func(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
				syncCalls.Add(1)
				return domain.MailboxSyncResult{
					State: domain.IMAPSyncState{
						AccountID:   1,
						UIDValidity: 77,
						LastUID:     nextUID.Add(1),
						UpdatedAt:   clock.Now(),
					},
				}, nil
			},
		},
	}
	manager := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	watchReady := make(chan struct{}, 1)
	receiver := NewActiveReceiver(context.Background(), manager, func(ctx context.Context, _ domain.Account, _ string, notify func()) error {
		notify()
		select {
		case watchReady <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	})
	receiver.nowFn = clock.Now
	defer receiver.Close()

	// Start worker and wait for IDLE connection + initial notify sync.
	receiver.ArmAccount(1, 90*time.Second)
	baseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(baseCtx, repo.alias.ID); err != nil {
		t.Fatalf("initial SyncAlias: %v", err)
	}
	select {
	case <-watchReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchReady")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		receiver.mu.Lock()
		w := receiver.workers[1]
		settled := w != nil && w.connected && w.committed == w.generation && !w.lastSync.IsZero()
		receiver.mu.Unlock()
		if settled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Simulate an account whose armedUntil was continuously extended beyond 60s
	// so effectiveFreshnessLocked sits in armedLateFreshness (45s).
	clock.Advance(65 * time.Second)
	receiver.mu.Lock()
	w := receiver.workers[1]
	w.lastSync = clock.Now()
	w.armedUntil = clock.Now().Add(80 * time.Second)
	if got := receiver.effectiveFreshnessLocked(w, clock.Now()); got != armedLateFreshness {
		receiver.mu.Unlock()
		t.Fatalf("freshness after +65s = %v, want %v", got, armedLateFreshness)
	}
	receiver.mu.Unlock()

	// Warm aliasMetaCache without sync: plain SyncAlias stays inside 45s cooldown.
	clock.Advance(10 * time.Second)
	beforeCalls := syncCalls.Load()
	if err := receiver.SyncAlias(baseCtx, repo.alias.ID); err != nil {
		t.Fatalf("plain SyncAlias inside 45s cooldown: %v", err)
	}
	if syncCalls.Load() != beforeCalls {
		t.Fatalf("plain SyncAlias triggered unexpectedly inside 45s window: calls=%d", syncCalls.Load())
	}

	// wait_seconds > 0 context (WithWaitDemandSync) caps cooldown to waitDemandMinInterval (8s),
	// triggering sync at +10s via fast-path and throttling rapid sub-8s calls afterward.
	waitCtx := WithWaitDemandSync(baseCtx)
	if err := receiver.SyncAlias(waitCtx, repo.alias.ID); err != nil {
		t.Fatalf("wait-demand SyncAlias at +10s: %v", err)
	}
	if syncCalls.Load() != beforeCalls+1 {
		t.Fatalf("wait-demand SyncAlias did not trigger after 10s: calls=%d want %d", syncCalls.Load(), beforeCalls+1)
	}

	clock.Advance(3 * time.Second)
	if err := receiver.SyncAlias(waitCtx, repo.alias.ID); err != nil {
		t.Fatalf("wait-demand SyncAlias at +3s: %v", err)
	}
	if syncCalls.Load() != beforeCalls+1 {
		t.Fatalf("wait-demand SyncAlias bypassed 8s throttle at +3s: calls=%d", syncCalls.Load())
	}

	// Repeated ArmAccount after >= defaultActiveArmWindow (90s) resets armedAt instead
	// of locking the account in armedLateFreshness (45s) indefinitely.
	clock.Advance(30 * time.Second) // total > 90s since initial armedAt
	receiver.ArmAccount(1, 90*time.Second)
	receiver.mu.Lock()
	gotFreshness := receiver.effectiveFreshnessLocked(receiver.workers[1], clock.Now())
	receiver.mu.Unlock()
	if gotFreshness != armedEarlyFreshness {
		t.Fatalf("freshness after ArmAccount past 90s epoch = %v, want %v", gotFreshness, armedEarlyFreshness)
	}
}
