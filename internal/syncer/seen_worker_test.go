package syncer

import (
	"context"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

type sharedSeenRepo struct {
	*syncerRegressionRepo
	receiverTasks map[int64][]domain.SeenTask
	deletedCalls  []struct {
		accountID     int64
		receiverID    int64
		sourceVersion int64
		uidValidity   uint32
		uids          []uint32
	}
}

func (r *sharedSeenRepo) ListReceiverSeenTaskAccountIDs(context.Context) ([]int64, error) {
	var ids []int64
	for id, tasks := range r.receiverTasks {
		if len(tasks) > 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (r *sharedSeenRepo) ListReceiverSeenSources(_ context.Context, accountID int64) ([]domain.MailReceiver, error) {
	acc, ok := r.accounts[accountID]
	if !ok || acc.ReceiverID == nil {
		return nil, nil
	}
	rec, ok := r.receivers[*acc.ReceiverID]
	if !ok {
		return nil, nil
	}
	return []domain.MailReceiver{rec}, nil
}

func (r *sharedSeenRepo) ListReceiverSeenTasks(_ context.Context, accountID, _ int64, _ int64, _ int) ([]domain.SeenTask, error) {
	return append([]domain.SeenTask(nil), r.receiverTasks[accountID]...), nil
}

func (r *sharedSeenRepo) DeleteForwardDrainSeenTasks(_ context.Context, accountID, receiverID, sourceVersion int64, uidValidity uint32, uids []uint32) error {
	r.deletedCalls = append(r.deletedCalls, struct {
		accountID     int64
		receiverID    int64
		sourceVersion int64
		uidValidity   uint32
		uids          []uint32
	}{
		accountID:     accountID,
		receiverID:    receiverID,
		sourceVersion: sourceVersion,
		uidValidity:   uidValidity,
		uids:          append([]uint32(nil), uids...),
	})
	delete(r.receiverTasks, accountID)
	return nil
}

func TestSeenWorkerSharedIMAPPinsNegativeCarrierAndUsesOwnerProxy(t *testing.T) {
	ownerID := int64(10)
	receiverID := int64(77)
	now := time.Now().UTC().Truncate(time.Second)

	base := newSyncerRegressionRepo()
	base.receivers[receiverID] = domain.MailReceiver{
		ID:             receiverID,
		Enabled:        true,
		Shared:         true,
		ReceiverType:   domain.ReceiveModeIMAP,
		OwnerAccountID: &ownerID,
		SourceVersion:  1,
		IMAPHost:       "imap.example.net",
		IMAPPort:       993,
		IMAPUsername:   "shared@example.net",
		UpdatedAt:      now,
	}
	base.accounts[10] = domain.Account{
		ID:          10,
		Email:       "member-a@icloud.com",
		Enabled:     true,
		ReceiverID:  &receiverID,
		ReceiveMode: domain.ReceiveModeIMAP,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          10,
			Enabled:            true,
			EndpointCiphertext: "enc-proxy-a",
		},
	}
	base.accounts[20] = domain.Account{
		ID:          20,
		Email:       "member-b@icloud.com",
		Enabled:     true,
		ReceiverID:  &receiverID,
		ReceiveMode: domain.ReceiveModeIMAP,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          20,
			Enabled:            true,
			EndpointCiphertext: "enc-proxy-b",
		},
	}

	repo := &sharedSeenRepo{
		syncerRegressionRepo: base,
		receiverTasks: map[int64][]domain.SeenTask{
			20: {{AccountID: 20, UIDValidity: 55, UID: 1001}},
		},
	}

	var markedAccount domain.Account
	marker := regressionMarker{
		fn: func(_ context.Context, account domain.Account, _ string, _ uint32, _ []uint32) error {
			markedAccount = account
			return nil
		},
	}
	mgr := New(repo, plainCipher{}, &regressionFetcher{}, nil, time.Minute, 2)
	worker := NewSeenWorker(repo, plainCipher{}, marker, mgr, nil, time.Minute)
	worker.DecryptReceiverPassword = func(int64, string) (string, error) { return "recv-pass", nil }

	pending := &seenAccountBatch{id: 20, receiverQueue: true}
	if err := worker.processSharedReceiverSeen(context.Background(), pending, base.accounts[20], base.receivers[receiverID]); err != nil {
		t.Fatalf("processSharedReceiverSeen failed: %v", err)
	}
	if markedAccount.ID != -receiverID {
		t.Fatalf("expected MarkSeen carrier ID %d, got %d", -receiverID, markedAccount.ID)
	}
	if markedAccount.Proxy == nil || markedAccount.Proxy.AccountID != 10 || markedAccount.Proxy.EndpointCiphertext != "enc-proxy-a" {
		t.Fatalf("expected member A's proxy (AccountID=10), got %+v", markedAccount.Proxy)
	}
	if len(repo.deletedCalls) != 1 || repo.deletedCalls[0].accountID != 20 || repo.deletedCalls[0].receiverID != receiverID {
		t.Fatalf("expected seen tasks deleted for member B (accountID=20), got %+v", repo.deletedCalls)
	}
}

func TestSeenWorkerSharedNativeKeepsOwnerAccountIDAndDiscardsUIDValidityMismatch(t *testing.T) {
	ownerID := int64(10)
	receiverID := int64(88)
	now := time.Now().UTC().Truncate(time.Second)

	base := newSyncerRegressionRepo()
	base.receivers[receiverID] = domain.MailReceiver{
		ID:             receiverID,
		Enabled:        true,
		Shared:         true,
		ReceiverType:   domain.ReceiveModeNative,
		OwnerAccountID: &ownerID,
		SourceVersion:  1,
		UpdatedAt:      now,
	}
	base.accounts[10] = domain.Account{
		ID:           10,
		Email:        "owner@icloud.com",
		AppleLoginID: "owner@icloud.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
		ReceiverID:   &receiverID,
		ReceiveMode:  domain.ReceiveModeNative,
		Proxy:        &domain.AccountProxyConfig{AccountID: 10, Enabled: true, EndpointCiphertext: "enc-owner"},
	}
	base.accounts[20] = domain.Account{
		ID:          20,
		Email:       "member-b@icloud.com",
		Enabled:     true,
		ReceiverID:  &receiverID,
		ReceiveMode: domain.ReceiveModeNative,
	}

	repo := &sharedSeenRepo{
		syncerRegressionRepo: base,
		receiverTasks: map[int64][]domain.SeenTask{
			20: {{AccountID: 20, UIDValidity: 55, UID: 2002}},
		},
	}

	var markedAccount domain.Account
	marker := regressionMarker{
		fn: func(_ context.Context, account domain.Account, _ string, _ uint32, _ []uint32) error {
			markedAccount = account
			return &mail.UIDValidityMismatchError{Expected: 55, Actual: 99}
		},
	}
	mgr := New(repo, plainCipher{}, &regressionFetcher{}, nil, time.Minute, 2)
	worker := NewSeenWorker(repo, plainCipher{}, marker, mgr, nil, time.Minute)

	pending := &seenAccountBatch{id: 20, receiverQueue: true}
	if err := worker.processSharedReceiverSeen(context.Background(), pending, base.accounts[20], base.receivers[receiverID]); err != nil {
		t.Fatalf("processSharedReceiverSeen native failed: %v", err)
	}
	if markedAccount.ID != ownerID {
		t.Fatalf("expected native shared receiver MarkSeen carrier ID %d, got %d", ownerID, markedAccount.ID)
	}
	if len(repo.deletedCalls) != 1 || repo.deletedCalls[0].accountID != 20 {
		t.Fatalf("expected obsolete UIDVALIDITY task to be discarded for member B, got %+v", repo.deletedCalls)
	}
}
