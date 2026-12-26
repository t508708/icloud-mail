package syncer

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
	"icloud-api/internal/store"
)

type drainReceiveRepo struct {
	Repository
	aliasDemandRepository
	account                             domain.Account
	alias                               domain.Alias
	old, current                        domain.MailReceiver
	cursor, shared                      *domain.IMAPSyncState
	drainRuns, acknowledged, aliasPages int
	oldBacklog                          bool
}

func newDrainReceiveRepo(shared bool) *drainReceiveRepo {
	r := &drainReceiveRepo{
		old:     domain.MailReceiver{ID: 10, Enabled: true, ReceiverType: domain.ReceiveModeIMAP, SourceVersion: 1},
		current: domain.MailReceiver{ID: 20, Enabled: true, Shared: shared, ReceiverType: domain.ReceiveModeWebmail, SourceVersion: 1},
		alias:   domain.Alias{ID: 3, AccountID: 1, Enabled: true},
	}
	r.account = domain.Account{ID: 1, Enabled: true, ReceiverID: &r.current.ID, ReceiveMode: domain.ReceiveModeWebmail}
	return r
}

func (r *drainReceiveRepo) GetAccount(context.Context, int64) (domain.Account, error) {
	return r.account, nil
}
func (r *drainReceiveRepo) GetAlias(context.Context, int64) (domain.Alias, error) {
	return r.alias, nil
}
func (r *drainReceiveRepo) GetMailReceiver(_ context.Context, id int64) (domain.MailReceiver, error) {
	if id == r.old.ID {
		return r.old, nil
	}
	if id == r.current.ID {
		return r.current, nil
	}
	return domain.MailReceiver{}, store.ErrNotFound
}
func (r *drainReceiveRepo) ListEnabledAliasesByAccount(context.Context, int64) ([]domain.Alias, error) {
	return []domain.Alias{r.alias}, nil
}
func (r *drainReceiveRepo) ListForwardRoutes(context.Context, int64) ([]domain.ForwardRoute, error) {
	r.drainRuns++
	until := time.Now().Add(time.Hour)
	return []domain.ForwardRoute{{AccountID: r.account.ID, State: store.ForwardRouteDraining, ReceiverID: &r.old.ID, DrainUntil: &until}}, nil
}
func (r *drainReceiveRepo) GetForwardDrainState(context.Context, int64, int64, int64) (*domain.IMAPSyncState, error) {
	return r.cursor, nil
}
func (r *drainReceiveRepo) ApplyForwardDrain(_ context.Context, _ domain.ForwardRoute, _ domain.MailReceiver, previous *domain.IMAPSyncState, _ []domain.Alias, result domain.MailboxSyncResult, _ time.Time) error {
	if previous != r.cursor {
		return errors.New("old receiver cursor changed")
	}
	r.cursor = &result.State
	return nil
}

// The old source publishes its cursor first; only its second page contains mail.
func (r *drainReceiveRepo) FetchIncremental(_ context.Context, account domain.Account, _ string, _ []domain.Alias, previous *domain.IMAPSyncState, _ map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	if account.ReceiverID == nil || *account.ReceiverID != r.old.ID {
		return domain.MailboxSyncResult{}, errors.New("wrong old receiver")
	}
	result := domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: account.ID, UIDValidity: 1, LastUID: 129}}
	if previous == nil {
		result.Reset, result.HasMore, result.State.LastUID = true, true, 128
	} else if previous.LastUID == 128 {
		result.ArchivedMessages = []domain.ArchivedMessage{{AccountID: account.ID, UID: 129, AliasIDs: []int64{r.alias.ID}}}
	}
	if previous != nil && r.oldBacklog {
		result.State.LastUID = previous.LastUID + 1
		result.HasMore = true
	}
	result.AfterPublish = func(context.Context) error {
		if r.cursor == nil || r.cursor.LastUID != result.State.LastUID {
			return errors.New("old page not committed")
		}
		r.acknowledged++
		return nil
	}
	return result, nil
}

func (r *drainReceiveRepo) ListAccountsByReceiver(context.Context, int64) ([]domain.Account, error) {
	return []domain.Account{r.account}, nil
}
func (r *drainReceiveRepo) GetSharedWebmailReceiverOwner(context.Context, int64) (domain.Account, error) {
	return r.account, nil
}
func (r *drainReceiveRepo) GetSharedReceiverState(context.Context, int64, int64) (*domain.IMAPSyncState, error) {
	return r.shared, nil
}
func (r *drainReceiveRepo) ApplySharedReceiverBatch(_ context.Context, _ domain.MailReceiver, _ []domain.Account, _ []domain.Alias, previous *domain.IMAPSyncState, batch mail.SharedReceiverBatch) error {
	if previous != r.shared {
		return errors.New("shared cursor changed")
	}
	r.shared = &batch.State
	return nil
}
func (r *drainReceiveRepo) ListMailboxSnapshotPositions(context.Context, int64) (map[int64]domain.MailboxSnapshotPosition, error) {
	return nil, nil
}
func (r *drainReceiveRepo) GetAliasIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error) {
	return domain.IMAPSyncState{}, store.ErrNotFound
}
func (r *drainReceiveRepo) ApplyAliasWebMailboxSync(context.Context, time.Time, domain.Alias, domain.MailboxSyncResult, time.Time) error {
	r.aliasPages++
	return nil
}

func (r *drainReceiveRepo) manager() *Manager {
	m := New(r, nil, r, nil, time.Second, 1)
	m.SetSyncTimeout(time.Second)
	m.SetDecryptReceiverPassword(func(int64, string) (string, error) { return "", nil })
	return m
}

func TestOldReceiverDrainsBeforeWebmailDispatch(t *testing.T) {
	for _, shared := range []bool{false, true} {
		r := newDrainReceiveRepo(shared)
		m := r.manager()
		m.SetSharedWebMailFetcher(func(context.Context, domain.MailReceiver, domain.Account, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
			if r.acknowledged != 2 {
				return mail.SharedReceiverBatch{}, errors.New("shared read before old mail")
			}
			return mail.SharedReceiverBatch{}, nil
		})
		err := m.SyncAccountWithTimeout(context.Background(), r.account.ID)
		if shared && (err != nil || r.shared == nil) || !shared && !errors.Is(err, ErrSyncDeferred) {
			t.Fatalf("shared=%v: current receiver returned %v", shared, err)
		}
		if r.drainRuns != 1 || r.acknowledged != 2 || r.cursor.LastUID != 129 {
			t.Fatalf("shared=%v: drain runs=%d, published=%d, cursor=%v", shared, r.drainRuns, r.acknowledged, r.cursor)
		}
	}
}

func TestAliasDemandContinuesFromPublishedPages(t *testing.T) {
	for _, shared := range []bool{false, true} {
		r := newDrainReceiveRepo(shared)
		m := r.manager()
		pages := func() int {
			if !shared {
				return r.aliasPages
			}
			if r.shared == nil {
				return 0
			}
			return int(r.shared.LastUID) / 128
		}
		m.SetSharedWebMailFetcher(func(_ context.Context, _ domain.MailReceiver, _ domain.Account, _ []domain.Alias, previous *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
			if previous != r.shared || r.acknowledged < 2 {
				return mail.SharedReceiverBatch{}, errors.New("shared read before publication")
			}
			return mail.SharedReceiverBatch{State: domain.IMAPSyncState{LastUID: uint32(pages()+1) * 128}, HasMore: pages() < maxReceiveBatches}, nil
		})
		m.SetWebMailFetcher(func(context.Context, domain.Account, domain.Alias, []domain.Alias) (domain.MailboxSyncResult, error) {
			if r.acknowledged < 2 {
				return domain.MailboxSyncResult{}, errors.New("alias read before old mail")
			}
			return domain.MailboxSyncResult{HasMore: pages() < maxReceiveBatches}, nil
		})
		for i, want := range []int{maxReceiveBatches, maxReceiveBatches + 1, maxReceiveBatches + 1} {
			err := m.SyncAliasOnDemand(context.Background(), r.alias.ID)
			if err != nil || pages() != want || r.drainRuns != min(i+1, 2) {
				t.Fatalf("shared=%v request=%d: pages=%d, drains=%d, err=%v", shared, i+1, pages(), r.drainRuns, err)
			}
		}
	}
}

func TestPendingOldRouteLeavesCurrentMailReadable(t *testing.T) {
	r := newDrainReceiveRepo(false)
	m := r.manager()
	r.oldBacklog = true
	m.SetWebMailFetcher(func(context.Context, domain.Account, domain.Alias, []domain.Alias) (domain.MailboxSyncResult, error) {
		return domain.MailboxSyncResult{}, nil
	})
	for request := 1; request <= 2; request++ {
		if err := m.SyncAliasOnDemand(context.Background(), r.alias.ID); err != nil {
			t.Fatal(err)
		}
		if r.acknowledged != request*maxReceiveBatches || r.aliasPages != request {
			t.Fatalf("request %d: published old=%d current=%d", request, r.acknowledged, r.aliasPages)
		}
	}
}

func TestSharedIMAPForwardDrainUsesNegativeCarrierAndPreservesMemberAccountID(t *testing.T) {
	ownerID := int64(10)
	receiverID := int64(77)
	until := time.Now().Add(time.Hour)

	repo := newSyncerRegressionRepo()
	repo.accounts[10] = domain.Account{
		ID:      10,
		Email:   "member-a@icloud.com",
		Enabled: true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          10,
			Enabled:            true,
			EndpointCiphertext: "enc-proxy-a",
		},
	}
	repo.accounts[20] = domain.Account{
		ID:      20,
		Email:   "member-b@icloud.com",
		Enabled: true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          20,
			Enabled:            true,
			EndpointCiphertext: "enc-proxy-b",
		},
	}
	repo.aliases[20] = []domain.Alias{{ID: 201, AccountID: 20, Address: "b@icloud.com", Enabled: true}}
	repo.receivers[receiverID] = domain.MailReceiver{
		ID:             receiverID,
		Enabled:        true,
		Shared:         true,
		ReceiverType:   domain.ReceiveModeIMAP,
		OwnerAccountID: &ownerID,
		SourceVersion:  1,
		IMAPHost:       "imap.example.net",
		IMAPPort:       993,
		IMAPUsername:   "shared@example.net",
	}
	repo.routes[20] = []domain.ForwardRoute{{
		AccountID:  20,
		State:      store.ForwardRouteDraining,
		ReceiverID: &receiverID,
		DrainUntil: &until,
	}}

	var gotCarrier domain.Account
	sharedCalled := false
	incrementalCalled := false
	fetcher := &regressionFetcher{
		fetchFn: func(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
			incrementalCalled = true
			return domain.MailboxSyncResult{}, errors.New("shared IMAP drain must not call FetchIncremental")
		},
		sharedFetchFn: func(_ context.Context, _ domain.MailReceiver, carrier domain.Account, _ string, _ []domain.Alias, _ *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
			sharedCalled = true
			gotCarrier = carrier
			return mail.SharedReceiverBatch{
				State:    domain.IMAPSyncState{AccountID: carrier.ID, UIDValidity: 5, LastUID: 88},
				Messages: []domain.ArchivedMessage{{AccountID: 20, UID: 88, AliasIDs: []int64{201}}},
			}, nil
		},
	}
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)
	m.SetSyncTimeout(5 * time.Second)
	m.SetDecryptReceiverPassword(func(int64, string) (string, error) { return "recv-pass", nil })

	if err := m.SyncForwardDrains(context.Background(), 20); err != nil {
		t.Fatalf("shared IMAP forward drain failed: %v", err)
	}
	if !sharedCalled || incrementalCalled {
		t.Fatalf("expected FetchSharedReceiver only, got shared=%v incremental=%v", sharedCalled, incrementalCalled)
	}
	if gotCarrier.ID != -receiverID {
		t.Fatalf("expected shared carrier ID %d, got %d", -receiverID, gotCarrier.ID)
	}
	if gotCarrier.Proxy == nil || gotCarrier.Proxy.AccountID != 10 || gotCarrier.Proxy.EndpointCiphertext != "enc-proxy-a" {
		t.Fatalf("expected member A's proxy (AccountID=10), got %+v", gotCarrier.Proxy)
	}
}

type sharedDrainPreferredFetcher struct {
	*regressionFetcher
	drainCalled bool
	gotCarrier  domain.Account
}

func (f *sharedDrainPreferredFetcher) FetchSharedReceiverDrain(_ context.Context, _ domain.MailReceiver, carrier domain.Account, _ string, _ []domain.Alias, _ *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
	f.drainCalled = true
	f.gotCarrier = carrier
	return mail.SharedReceiverBatch{
		State:    domain.IMAPSyncState{AccountID: carrier.ID, UIDValidity: 9, LastUID: 101},
		Messages: []domain.ArchivedMessage{{AccountID: 20, UID: 101, AliasIDs: []int64{201}}},
	}, nil
}

func TestSyncForwardDrainsPrefersFetchSharedReceiverDrainWhenAvailable(t *testing.T) {
	repo := newSyncerRegressionRepo()
	ownerID := int64(10)
	receiverID := int64(56)
	until := time.Now().Add(time.Hour)

	repo.accounts[10] = domain.Account{ID: 10, Email: "owner@icloud.com", Enabled: true}
	repo.accounts[20] = domain.Account{ID: 20, Email: "member-b@icloud.com", Enabled: true}
	repo.aliases[20] = []domain.Alias{{ID: 201, AccountID: 20, Address: "b@icloud.com", Enabled: true}}
	repo.receivers[receiverID] = domain.MailReceiver{
		ID:             receiverID,
		Enabled:        true,
		Shared:         true,
		ReceiverType:   domain.ReceiveModeIMAP,
		OwnerAccountID: &ownerID,
		SourceVersion:  1,
		IMAPHost:       "imap.example.net",
		IMAPPort:       993,
		IMAPUsername:   "shared@example.net",
	}
	repo.routes[20] = []domain.ForwardRoute{{
		AccountID:  20,
		State:      store.ForwardRouteDraining,
		ReceiverID: &receiverID,
		DrainUntil: &until,
	}}

	sharedCalled := false
	fetcher := &sharedDrainPreferredFetcher{
		regressionFetcher: &regressionFetcher{
			sharedFetchFn: func(context.Context, domain.MailReceiver, domain.Account, string, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
				sharedCalled = true
				return mail.SharedReceiverBatch{}, errors.New("must prefer FetchSharedReceiverDrain")
			},
		},
	}
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)
	m.SetSyncTimeout(5 * time.Second)
	m.SetDecryptReceiverPassword(func(int64, string) (string, error) { return "recv-pass", nil })

	if err := m.SyncForwardDrains(context.Background(), 20); err != nil {
		t.Fatalf("shared IMAP forward drain failed: %v", err)
	}
	if !fetcher.drainCalled || sharedCalled {
		t.Fatalf("expected FetchSharedReceiverDrain only, got drain=%v shared=%v", fetcher.drainCalled, sharedCalled)
	}
	if fetcher.gotCarrier.ID != -receiverID {
		t.Fatalf("expected carrier ID %d, got %d", -receiverID, fetcher.gotCarrier.ID)
	}
}
