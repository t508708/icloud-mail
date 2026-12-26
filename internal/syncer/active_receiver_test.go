package syncer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/domain"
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
