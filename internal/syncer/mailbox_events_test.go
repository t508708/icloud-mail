package syncer

import (
	"context"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type g2bEventRepository struct {
	mu       sync.Mutex
	accounts []domain.Account
	receiver domain.MailReceiver
}

func (r *g2bEventRepository) ListEnabledAccounts(context.Context) ([]domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.Account(nil), r.accounts...), nil
}

func (r *g2bEventRepository) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, account := range r.accounts {
		if account.ID == id {
			return account, nil
		}
	}
	return domain.Account{}, nil
}

func (r *g2bEventRepository) GetMailReceiver(context.Context, int64) (domain.MailReceiver, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.receiver, nil
}

func g2bSharedEventsRepository() *g2bEventRepository {
	id := int64(7)
	return &g2bEventRepository{
		accounts: []domain.Account{
			{ID: 2, ReceiverID: &id, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP},
			{ID: 1, ReceiverID: &id, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP},
		},
		receiver: domain.MailReceiver{ID: id, Shared: true, Enabled: true, SourceVersion: 1,
			ReceiverType: domain.ReceiveModeIMAP, IMAPHost: "mail.example", IMAPPort: 993, IMAPUsername: "shared@example", PasswordCiphertext: "receiver-secret"},
	}
}

func TestMailboxEventsSharedSourceIdentity(t *testing.T) {
	repo := g2bSharedEventsRepository()
	events := NewMailboxEvents(repo, nil, nil, nil, nil)
	ctx := context.Background()
	first, err := events.source(ctx, repo.accounts[0])
	if err != nil {
		t.Fatal(err)
	}
	second, err := events.source(ctx, repo.accounts[1])
	if err != nil {
		t.Fatal(err)
	}
	if first.key() != -7 || first.identity != second.identity {
		t.Fatal("bound accounts must share a physical source identity")
	}
	repo.receiver.SourceVersion++
	updated, err := events.source(ctx, repo.accounts[0])
	if err != nil {
		t.Fatal(err)
	}
	if updated.identity == first.identity {
		t.Fatal("source version must replace the subscription")
	}
}

func TestMailboxEventsSharesWatchAndJoinsSourceReplacement(t *testing.T) {
	repo := g2bSharedEventsRepository()
	type observation struct {
		account  domain.Account
		password string
	}
	opened := make(chan observation, 4)
	closing := make(chan struct{}, 4)
	releaseClose := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseClose) })
	watch := func(ctx context.Context, account domain.Account, password string, notify func()) error {
		opened <- observation{account, password}
		notify()
		<-ctx.Done()
		closing <- struct{}{}
		<-releaseClose
		return ctx.Err()
	}
	synced := make(chan int64, 4)
	events := NewMailboxEvents(repo, nil, watch, func(_ context.Context, id int64) error {
		synced <- id
		return nil
	}, nil)
	events.DecryptReceiverPassword = func(id int64, ciphertext string) (string, error) {
		if id != 7 || ciphertext != "receiver-secret" {
			t.Errorf("wrong receiver credentials: id=%d", id)
		}
		return "password", nil
	}
	events.reconcileInterval = 5 * time.Millisecond
	events.eventCooldown = 0
	evicted := make(chan int64, 4)
	events.SetConnectionEvictor(func(id int64) { evicted <- id })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); events.Run(ctx) }()
	defer func() {
		cancel()
		release()
		<-done
	}()
	select {
	case item := <-opened:
		if item.account.ID != -7 || item.account.IMAPUsername != "shared@example" || item.password != "password" {
			t.Fatalf("wrong source watch: %+v", item.account)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case id := <-synced:
		if id != 1 {
			t.Fatalf("sync must use a bound account, got %d", id)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for !events.Healthy(1) || !events.Healthy(2) {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	repo.mu.Lock()
	repo.receiver.SourceVersion++
	repo.mu.Unlock()
	select {
	case <-closing:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-opened:
		t.Fatal("duplicate or replacement watch opened before old watch exited")
	default:
	}
	select {
	case <-evicted:
		t.Fatal("connection evicted before old watch exited")
	default:
	}
	release()
	select {
	case id := <-evicted:
		if id != -7 {
			t.Fatalf("evicted account %d, want physical source -7", id)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestMailboxEventsNativeReceiverWatchUsesOwner(t *testing.T) {
	repo := g2bSharedEventsRepository()
	ownerID := int64(9)
	repo.receiver.ReceiverType = domain.ReceiveModeNative
	repo.receiver.OwnerAccountID = &ownerID
	repo.accounts = append(repo.accounts, domain.Account{ID: ownerID, Email: "owner@example", Enabled: true, ReceiveMode: domain.ReceiveModeNative})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	called := false
	events := NewMailboxEvents(repo, nil, func(_ context.Context, owner domain.Account, password string, _ func()) error {
		called = true
		if owner.ID != ownerID || owner.LoginID() != "owner@example" || password != "" {
			t.Errorf("wrong native receiver owner: owner=%d", owner.ID)
		}
		cancel()
		return context.Canceled
	}, func(context.Context, int64) error { return nil }, nil)
	events.runAccount(ctx, repo.accounts[0], &mailboxWatchState{})
	if !called {
		t.Fatal("native receiver watcher was not called")
	}
}
