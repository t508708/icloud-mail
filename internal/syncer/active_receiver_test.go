package syncer

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
)

type g2bActiveRepository struct {
	Repository
	aliasDemandRepository
	mu      sync.Mutex
	account domain.Account
}

func (r *g2bActiveRepository) GetAccount(context.Context, int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.account, nil
}

func (r *g2bActiveRepository) GetAlias(context.Context, int64) (domain.Alias, error) {
	return domain.Alias{ID: 2, AccountID: 1, Enabled: true}, nil
}

type g2bActiveFetcher struct {
	MailFetcher
	mu      sync.Mutex
	opens   int
	closing chan struct{}
	release chan struct{}
}

func (f *g2bActiveFetcher) OpenActiveAccount(ctx context.Context, _ int64) (context.Context, func()) {
	f.mu.Lock()
	f.opens++
	first := f.opens == 1
	f.mu.Unlock()
	return ctx, func() {
		if first {
			close(f.closing)
			<-f.release
		}
	}
}

func TestActiveReceiverIMAPSourceChangeWaitsForClose(t *testing.T) {
	for _, cancelRead := range []bool{false, true} {
		name := "rebuild"
		if cancelRead {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			repo := &g2bActiveRepository{account: domain.Account{ID: 1, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP}}
			fetcher := &g2bActiveFetcher{closing: make(chan struct{}), release: make(chan struct{})}
			manager := New(repo, nil, fetcher, nil, time.Minute, 1)
			receiver := NewActiveReceiver(context.Background(), manager, nil)
			receiver.syncAccount = func(context.Context, int64) error { return nil }
			release := sync.OnceFunc(func() { close(fetcher.release) })
			defer receiver.Close()
			defer release()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := receiver.SyncAlias(ctx, 2); err != nil {
				t.Fatal(err)
			}
			repo.mu.Lock()
			repo.account.MailboxConfigVersion++
			repo.mu.Unlock()
			readCtx, cancelRequest := context.WithCancel(ctx)
			defer cancelRequest()
			result := make(chan error, 1)
			go func() { result <- receiver.SyncAlias(readCtx, 2) }()
			select {
			case <-fetcher.closing:
			case err := <-result:
				t.Fatalf("read returned before old connection closed: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			fetcher.mu.Lock()
			opens := fetcher.opens
			fetcher.mu.Unlock()
			if opens != 1 {
				t.Fatalf("opened %d workers before old close finished", opens)
			}
			if cancelRead {
				cancelRequest()
			} else {
				release()
			}
			select {
			case err := <-result:
				if cancelRead && !errors.Is(err, context.Canceled) || !cancelRead && err != nil {
					t.Fatalf("unexpected read result: %v", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			fetcher.mu.Lock()
			opens = fetcher.opens
			fetcher.mu.Unlock()
			want := 2
			if cancelRead {
				want = 1
			}
			if opens != want {
				t.Fatalf("opened %d workers, want %d", opens, want)
			}
		})
	}
}

func TestActiveReceiverHealthyAndColdStartOrdering(t *testing.T) {
	repo := &g2bActiveRepository{account: domain.Account{
		ID:                 1,
		Enabled:            true,
		ReceiveMode:        domain.ReceiveModeIMAP,
		PasswordCiphertext: "unused",
	}}
	manager := New(repo, nil, nil, nil, time.Minute, 1)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	var syncCalls int
	var syncMu sync.Mutex
	var syncErr error
	watchStarted := make(chan int, 4)
	dropWatch := make(chan struct{})

	var receiver *ActiveReceiver
	receiver = NewActiveReceiver(context.Background(), manager, func(ctx context.Context, _ domain.Account, _ string, notify func()) error {
		syncMu.Lock()
		seenSyncCalls := syncCalls
		syncMu.Unlock()
		watchStarted <- seenSyncCalls
		notify()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-dropWatch:
			return errors.New("watch disconnected")
		}
	})
	receiver.syncAccount = func(context.Context, int64) error {
		syncMu.Lock()
		defer syncMu.Unlock()
		syncCalls++
		return syncErr
	}
	defer receiver.Close()

	if receiver.Healthy(1) {
		t.Fatal("expected Healthy(1)=false before any worker starts")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := receiver.SyncAlias(ctx, 2); err != nil {
		t.Fatalf("initial SyncAlias: %v", err)
	}

	// watchAccount must wait until initial syncAccount committed at least once.
	select {
	case seen := <-watchStarted:
		if seen < 1 {
			t.Fatalf("watch started before initial sync committed: syncCalls=%d", seen)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watchAccount to start after initial sync")
	}

	// Once IDLE notifies and the initial sync succeeded cleanly, Healthy(1) must be true.
	deadline := time.Now().Add(2 * time.Second)
	for !receiver.Healthy(1) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !receiver.Healthy(1) {
		t.Fatal("expected Healthy(1)=true while IDLE is connected and clean sync committed")
	}

	// Disconnecting IDLE must flip Healthy(1) to false.
	close(dropWatch)
	deadline = time.Now().Add(2 * time.Second)
	for receiver.Healthy(1) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if receiver.Healthy(1) {
		t.Fatal("expected Healthy(1)=false after watch disconnect")
	}

	receiver.Close()
	if receiver.Healthy(1) {
		t.Fatal("expected Healthy(1)=false after Close()")
	}
}

func TestActiveReceiverWatchAccountTieredBackoff(t *testing.T) {
	repo := &g2bActiveRepository{account: domain.Account{
		ID:                 1,
		Enabled:            true,
		ReceiveMode:        domain.ReceiveModeIMAP,
		PasswordCiphertext: "unused",
	}}
	manager := New(repo, nil, nil, nil, time.Minute, 1)
	manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	type watchStep struct {
		lifetime time.Duration
		err      error
	}
	steps := []watchStep{
		{lifetime: 10 * time.Second, err: errors.New("eof-1")},          // fast fail #1 -> 15s
		{lifetime: 59 * time.Second, err: errors.New("eof-2")},          // fast fail #2 -> 30s
		{lifetime: 1 * time.Second, err: errors.New("eof-3")},           // fast fail #3 -> 60s
		{lifetime: 1 * time.Second, err: errors.New("eof-4")},           // fast fail #4 -> 120s (cap)
		{lifetime: 1 * time.Second, err: errors.New("eof-5")},           // fast fail #5 -> 120s (still capped)
		{lifetime: 1 * time.Second, err: mailfetch.ErrEgressPaced},      // paced -> 2s..3s, does not alter fast-fail state
		{lifetime: 60 * time.Second, err: errors.New("recycle")},        // >= 60s -> reset to 5s normal reconnect
		{lifetime: 120 * time.Second, err: errors.New("recycle2")},      // >= 60s -> stays 5s
		{lifetime: 5 * time.Second, err: errors.New("eof-after-reset")}, // fast fail reset back to 15s
		{lifetime: 1 * time.Second, err: mailfetch.ErrIdleUnsupported},  // exit contract unchanged
	}

	var stepIdx atomic.Int32
	var delaysMu sync.Mutex
	var delays []time.Duration
	watchDone := make(chan struct{})

	receiver := NewActiveReceiver(context.Background(), manager, func(ctx context.Context, _ domain.Account, _ string, notify func()) error {
		idx := int(stepIdx.Add(1)) - 1
		if idx >= len(steps) {
			return mailfetch.ErrIdleUnsupported
		}
		step := steps[idx]
		notify()
		advanceClock(step.lifetime)
		return step.err
	})
	receiver.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	receiver.watchWaitFn = func(ctx context.Context, d time.Duration) bool {
		if ctx.Err() != nil {
			return false
		}
		delaysMu.Lock()
		delays = append(delays, d)
		delaysMu.Unlock()
		return true
	}
	defer receiver.Close()

	wCtx, wCancel := context.WithCancel(context.Background())
	defer wCancel()
	w := &activeReceiverWorker{
		account:   repo.account,
		ctx:       wCtx,
		cancel:    wCancel,
		wake:      make(chan struct{}, 1),
		changed:   make(chan struct{}),
		done:      make(chan struct{}),
		committed: 1,
	}
	receiver.mu.Lock()
	receiver.workers[1] = w
	receiver.mu.Unlock()

	go func() {
		defer close(watchDone)
		receiver.watchAccount(w)
	}()

	select {
	case <-watchDone:
	case <-time.After(3 * time.Second):
		t.Fatal("watchAccount did not exit on ErrIdleUnsupported")
	}

	// Clean worker map before receiver.Close().
	receiver.mu.Lock()
	delete(receiver.workers, 1)
	receiver.mu.Unlock()

	type delayRange struct {
		name string
		min  time.Duration
		max  time.Duration
	}
	want := []delayRange{
		{"fast_fail_1", 15 * time.Second, 15*time.Second + 15*time.Second/4},
		{"fast_fail_2", 30 * time.Second, 30*time.Second + 30*time.Second/4},
		{"fast_fail_3", 60 * time.Second, 60*time.Second + 60*time.Second/4},
		{"fast_fail_4_cap", 2 * time.Minute, 2*time.Minute + 2*time.Minute/4},
		{"fast_fail_5_cap", 2 * time.Minute, 2*time.Minute + 2*time.Minute/4},
		{"egress_paced", 2 * time.Second, 3 * time.Second},
		{"healthy_60s_reset", 5 * time.Second, 5*time.Second + 5*time.Second/4},
		{"healthy_120s_normal", 5 * time.Second, 5*time.Second + 5*time.Second/4},
		{"fast_fail_after_reset", 15 * time.Second, 15*time.Second + 15*time.Second/4},
	}

	delaysMu.Lock()
	got := append([]time.Duration(nil), delays...)
	delaysMu.Unlock()

	if len(got) != len(want) {
		t.Fatalf("recorded %d backoff delays (%v), want %d", len(got), got, len(want))
	}
	for i, wRange := range want {
		if got[i] < wRange.min || got[i] > wRange.max {
			t.Errorf("step %d (%s): delay = %v, want within [%v, %v]", i, wRange.name, got[i], wRange.min, wRange.max)
		}
	}
}

type prewarmTestRepo struct {
	Repository
	aliasDemandRepository
	mu              sync.Mutex
	accounts        map[int64]domain.Account
	getAccountCalls atomic.Int32
	onGetAccount    func(ctx context.Context, accountID int64)
}

func (r *prewarmTestRepo) GetAccount(ctx context.Context, id int64) (domain.Account, error) {
	r.getAccountCalls.Add(1)
	if r.onGetAccount != nil {
		r.onGetAccount(ctx, id)
	}
	if err := ctx.Err(); err != nil {
		return domain.Account{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	acc, ok := r.accounts[id]
	if !ok {
		return domain.Account{}, errors.New("account not found")
	}
	return acc, nil
}

func (r *prewarmTestRepo) GetAlias(_ context.Context, id int64) (domain.Alias, error) {
	return domain.Alias{ID: id, AccountID: 1, Enabled: true}, nil
}

func TestActiveReceiverPrewarmAccount(t *testing.T) {
	t.Run("noop_for_existing_worker_and_starts_cold_account", func(t *testing.T) {
		repo := &prewarmTestRepo{
			accounts: map[int64]domain.Account{
				1: {ID: 1, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "p"},
				2: {ID: 2, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "p"},
				3: {ID: 3, Enabled: false, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "p"},
				4: {ID: 4, Enabled: true, ReceiveMode: domain.ReceiveModeWebmail, PasswordCiphertext: "p"},
				5: {ID: 5, Enabled: true, ReceiveMode: domain.ReceiveModeNone, PasswordCiphertext: "p"},
			},
		}
		manager := New(repo, nil, nil, nil, time.Minute, 1)
		manager.DecryptAccountPassword = func(int64, string) (string, error) { return "secret", nil }

		var synced sync.Map
		watchStarted := make(chan int64, 8)
		receiver := NewActiveReceiver(context.Background(), manager, func(ctx context.Context, acc domain.Account, _ string, notify func()) error {
			notify()
			select {
			case watchStarted <- acc.ID:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		})
		receiver.syncAccount = func(_ context.Context, id int64) error {
			synced.Store(id, true)
			return nil
		}
		defer receiver.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := receiver.SyncAlias(ctx, 100); err != nil {
			t.Fatalf("SyncAlias(100): %v", err)
		}
		// Wait for worker 1's watchAccount startup GetAccount to settle before
		// measuring zero-DB-query behavior of PrewarmAccount(1).
		select {
		case id := <-watchStarted:
			if id != 1 {
				t.Fatalf("unexpected initial watch account %d, want 1", id)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for worker 1 watch to settle")
		}

		// Account 1 already has an active worker: PrewarmAccount must do zero DB lookups and zero goroutines.
		beforeCalls := repo.getAccountCalls.Load()
		receiver.PrewarmAccount(1)
		receiver.PrewarmAccount(1)
		receiver.PrewarmAccount(0)
		receiver.PrewarmAccount(-5)
		time.Sleep(30 * time.Millisecond)
		if after := repo.getAccountCalls.Load(); after != beforeCalls {
			t.Fatalf("PrewarmAccount on active worker performed %d DB queries, want 0", after-beforeCalls)
		}
		receiver.mu.Lock()
		semCreated := receiver.prewarmSem != nil
		prewarmCount := len(receiver.prewarming)
		receiver.mu.Unlock()
		if semCreated || prewarmCount != 0 {
			t.Fatalf("PrewarmAccount on active worker initialized prewarm state: semCreated=%t prewarming=%d", semCreated, prewarmCount)
		}

		// Cold account 2 with prior ArmAccount must adopt pending arm, sync, and enter IDLE.
		receiver.ArmAccount(2, 45*time.Second)
		receiver.PrewarmAccount(2)
		deadline := time.Now().Add(2 * time.Second)
		for !receiver.Healthy(2) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !receiver.Healthy(2) {
			t.Fatal("expected PrewarmAccount(2) to start worker, complete initial sync, and connect IDLE")
		}
		if _, ok := synced.Load(int64(2)); !ok {
			t.Fatal("expected PrewarmAccount(2) to trigger initial sync")
		}
		receiver.mu.Lock()
		w2 := receiver.workers[2]
		armed := w2 != nil && !w2.armedUntil.IsZero()
		receiver.mu.Unlock()
		if !armed {
			t.Fatal("expected PrewarmAccount worker to adopt pending ArmAccount window")
		}

		// Disabled / webmail / none accounts must not spawn workers.
		receiver.PrewarmAccount(3)
		receiver.PrewarmAccount(4)
		receiver.PrewarmAccount(5)
		time.Sleep(50 * time.Millisecond)
		receiver.mu.Lock()
		for _, id := range []int64{3, 4, 5} {
			if receiver.workers[id] != nil {
				t.Errorf("account %d should not have been prewarmed into a worker", id)
			}
		}
		receiver.mu.Unlock()
	})

	t.Run("deduplicates_concurrent_prewarm_same_account", func(t *testing.T) {
		gate := make(chan struct{})
		entered := make(chan struct{}, 10)
		repo := &prewarmTestRepo{
			accounts: map[int64]domain.Account{
				20: {ID: 20, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "p"},
			},
			onGetAccount: func(ctx context.Context, _ int64) {
				entered <- struct{}{}
				select {
				case <-gate:
				case <-ctx.Done():
				}
			},
		}
		manager := New(repo, nil, nil, nil, time.Minute, 1)
		receiver := NewActiveReceiver(context.Background(), manager, nil)
		receiver.syncAccount = func(context.Context, int64) error { return nil }
		defer receiver.Close()

		for i := 0; i < 10; i++ {
			receiver.PrewarmAccount(20)
		}
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("prewarm lookup did not start")
		}
		time.Sleep(30 * time.Millisecond)
		if got := repo.getAccountCalls.Load(); got != 1 {
			close(gate)
			t.Fatalf("duplicate PrewarmAccount(20) caused %d GetAccount calls, want 1", got)
		}
		close(gate)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			receiver.mu.Lock()
			hasWorker := receiver.workers[20] != nil
			receiver.mu.Unlock()
			if hasWorker {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		receiver.mu.Lock()
		hasWorker := receiver.workers[20] != nil
		receiver.mu.Unlock()
		if !hasWorker {
			t.Fatal("expected worker 20 to start after gate released")
		}
	})

	t.Run("bounded_concurrency_nonblocking_and_fast_close", func(t *testing.T) {
		var inFlight atomic.Int32
		var maxObserved atomic.Int32
		allStarted := make(chan struct{}, 32)
		accounts := make(map[int64]domain.Account, 20)
		for id := int64(1); id <= 20; id++ {
			accounts[id] = domain.Account{ID: id, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "p"}
		}
		repo := &prewarmTestRepo{
			accounts: accounts,
			onGetAccount: func(ctx context.Context, _ int64) {
				cur := inFlight.Add(1)
				for {
					prev := maxObserved.Load()
					if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
						break
					}
				}
				allStarted <- struct{}{}
				<-ctx.Done()
				inFlight.Add(-1)
			},
		}
		manager := New(repo, nil, nil, nil, time.Minute, 1)
		receiver := NewActiveReceiver(context.Background(), manager, nil)
		receiver.maxWorkers = 3 // sem capacity = min(8, max(1, 3)) = 3
		receiver.syncAccount = func(context.Context, int64) error { return nil }

		start := time.Now()
		for id := int64(1); id <= 20; id++ {
			receiver.PrewarmAccount(id)
		}
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("PrewarmAccount calls blocked for %v, want non-blocking", elapsed)
		}

		for i := 0; i < 3; i++ {
			select {
			case <-allStarted:
			case <-time.After(time.Second):
				t.Fatalf("expected 3 concurrent prewarm lookups, got %d", i)
			}
		}
		time.Sleep(30 * time.Millisecond)
		if got := maxObserved.Load(); got != 3 {
			t.Fatalf("max concurrent prewarm lookups = %d, want 3", got)
		}
		if got := repo.getAccountCalls.Load(); got != 3 {
			t.Fatalf("total GetAccount calls while saturated = %d, want 3 (excess dropped)", got)
		}

		// Close() must immediately cancel blocked prewarm lookups even when receiver.ctx is Background().
		closeStart := time.Now()
		receiver.Close()
		if elapsed := time.Since(closeStart); elapsed > 500*time.Millisecond {
			t.Fatalf("Close() took %v to cancel in-flight prewarm lookups, want immediate cancellation", elapsed)
		}
		if cur := inFlight.Load(); cur != 0 {
			t.Fatalf("in-flight prewarm goroutines after Close() = %d, want 0", cur)
		}
		receiver.mu.Lock()
		remaining := len(receiver.prewarming)
		semUsed := len(receiver.prewarmSem)
		receiver.mu.Unlock()
		if remaining != 0 || semUsed != 0 {
			t.Fatalf("post-Close prewarm state not clean: prewarming=%d semUsed=%d", remaining, semUsed)
		}
	})
}
