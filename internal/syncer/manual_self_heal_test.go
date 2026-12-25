package syncer

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type manualSyncRepo struct {
	*afterPublishTestRepo
	health map[int64]string
	reset  chan int64
}

func newManualSyncRepo() *manualSyncRepo {
	return &manualSyncRepo{
		afterPublishTestRepo: &afterPublishTestRepo{
			account: domain.Account{ID: 1, Enabled: true, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "test"},
			aliases: []domain.Alias{{ID: 11, AccountID: 1, Enabled: true}},
		},
		health: map[int64]string{1: "quarantined", 2: "quarantined"},
		reset:  make(chan int64, 1),
	}
}

func (r *manualSyncRepo) GetAccountSelfHeal(_ context.Context, id int64) (store.AccountSelfHeal, error) {
	return store.AccountSelfHeal{State: r.health[id]}, nil
}

func (r *manualSyncRepo) ResetAccountSelfHeal(ctx context.Context, id int64, reason string, at time.Time) error {
	if !netproxy.ManualEgress(ctx) || reason != "manual_sync_succeeded" || at.IsZero() {
		return errors.New("unexpected recovery context")
	}
	r.health[id] = "healthy"
	r.reset <- id
	return nil
}

func TestQueuedManualSyncSelfHeal(t *testing.T) {
	repo := newManualSyncRepo()
	fetcher := &afterPublishTestFetcher{result: domain.MailboxSyncResult{
		State: domain.IMAPSyncState{AccountID: 1, UIDValidity: 2, LastUID: 5},
	}}
	m := New(repo, afterPublishTestCipher{}, fetcher, nil, time.Minute, 1)
	manual := netproxy.WithManualEgress(context.Background())
	background := netproxy.WithoutManualEgress(manual)
	if err := m.QueueAccountSync(background, 1); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatalf("background enqueue: %v", err)
	}
	if err := m.SyncAccount(background, 1); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatalf("manual trigger without explicit context: %v", err)
	}
	if err := m.SyncAccountFromNotification(manual, 1); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatalf("notification with inherited context: %v", err)
	}
	if err := m.QueueAccountSync(manual, 1); !errors.Is(err, ErrSyncQueued) {
		t.Fatalf("manual enqueue: %v", err)
	}
	select {
	case id := <-repo.reset:
		if id != 1 || repo.health[1] != "healthy" || repo.health[2] != "quarantined" || repo.applyCalls != 1 {
			t.Fatalf("reset=%d health=%v applied=%d", id, repo.health, repo.applyCalls)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued sync did not restore target")
	}
}

func TestManualSyncPendingDoesNotResetSelfHeal(t *testing.T) {
	repo := newManualSyncRepo()
	fetcher := &afterPublishTestFetcher{result: domain.MailboxSyncResult{HasMore: true}}
	m := New(repo, afterPublishTestCipher{}, fetcher, nil, time.Minute, 1)
	err := m.SyncAccount(netproxy.WithManualEgress(context.Background()), 1)
	if !errors.Is(err, ErrSyncPending) || len(repo.reset) != 0 || repo.health[1] != "quarantined" {
		t.Fatalf("pending sync: err=%v health=%v", err, repo.health)
	}
}

type manualSharedSyncRepo struct {
	*manualSyncRepo
	receiver domain.MailReceiver
	ownerID  int64
}

func (r *manualSharedSyncRepo) GetMailReceiver(context.Context, int64) (domain.MailReceiver, error) {
	return r.receiver, nil
}

func (r *manualSharedSyncRepo) ListAccountsByReceiver(context.Context, int64) ([]domain.Account, error) {
	return []domain.Account{r.account}, nil
}

func (r *manualSharedSyncRepo) GetSharedReceiverState(context.Context, int64, int64) (*domain.IMAPSyncState, error) {
	return nil, nil
}

func (r *manualSharedSyncRepo) GetSharedWebmailReceiverOwner(context.Context, int64) (domain.Account, error) {
	return domain.Account{ID: r.ownerID, Enabled: true}, nil
}

func (r *manualSharedSyncRepo) ApplySharedReceiverBatch(context.Context, domain.MailReceiver, []domain.Account, []domain.Alias, *domain.IMAPSyncState, mail.SharedReceiverBatch) error {
	r.applyCalls++
	return nil
}

func TestSharedReceiverManualSyncProtectsOwner(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		configured, resolved int64
		blocked              bool
	}{
		{"isolated_configured_owner", 2, 2, true},
		{"isolated_resolved_owner", 0, 2, true},
		{"own_receiver", 1, 1, false},
		{"healthy_other_owner", 3, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &manualSharedSyncRepo{manualSyncRepo: newManualSyncRepo(), ownerID: tc.resolved,
				receiver: domain.MailReceiver{ID: 9, Shared: true, Enabled: true, ReceiverType: domain.ReceiveModeWebmail}}
			repo.health[3] = "healthy"
			repo.account.ReceiverID = &repo.receiver.ID
			if tc.configured != 0 {
				repo.receiver.OwnerAccountID = &tc.configured
			}
			m := New(repo, afterPublishTestCipher{}, &afterPublishTestFetcher{}, nil, time.Minute, 1)
			fetched := false
			m.SetSharedWebMailFetcher(func(context.Context, domain.MailReceiver, domain.Account, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
				fetched = true
				return mail.SharedReceiverBatch{}, nil
			})
			err := m.SyncAccount(netproxy.WithManualEgress(context.Background()), 1)
			if tc.blocked {
				if !errors.Is(err, ErrAccountQuarantined) || fetched || len(repo.reset) != 0 || repo.health[1] != "quarantined" {
					t.Fatalf("owner isolation: err=%v fetched=%t health=%v", err, fetched, repo.health)
				}
			} else if err != nil || !fetched || repo.applyCalls != 1 || repo.health[1] != "healthy" || len(repo.reset) != 1 {
				t.Fatalf("manual sync: err=%v fetched=%t health=%v", err, fetched, repo.health)
			}
		})
	}
}
