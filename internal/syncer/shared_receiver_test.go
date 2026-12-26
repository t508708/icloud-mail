package syncer

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

type sharedProxySyncRepo struct {
	*syncerRegressionRepo
	sharedState *domain.IMAPSyncState
}

func (r *sharedProxySyncRepo) GetSharedReceiverState(context.Context, int64, int64) (*domain.IMAPSyncState, error) {
	return r.sharedState, nil
}

func (r *sharedProxySyncRepo) ApplySharedReceiverBatch(_ context.Context, _ domain.MailReceiver, _ []domain.Account, _ []domain.Alias, _ *domain.IMAPSyncState, batch mail.SharedReceiverBatch) error {
	state := batch.State
	r.sharedState = &state
	return nil
}

func TestSharedIMAPReceiverPinsNegativeCarrierAndReusesOwnerProxyAcrossMembers(t *testing.T) {
	ownerID := int64(10)
	receiverID := int64(77)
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
	base.aliases[10] = []domain.Alias{{ID: 101, AccountID: 10, Address: "a@icloud.com", Enabled: true}}
	base.aliases[20] = []domain.Alias{{ID: 201, AccountID: 20, Address: "b@icloud.com", Enabled: true}}
	repo := &sharedProxySyncRepo{syncerRegressionRepo: base}

	var fetchedCarriers []domain.Account
	fetcher := &regressionFetcher{
		sharedFetchFn: func(_ context.Context, _ domain.MailReceiver, carrier domain.Account, _ string, _ []domain.Alias, _ *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
			fetchedCarriers = append(fetchedCarriers, carrier)
			return mail.SharedReceiverBatch{
				State: domain.IMAPSyncState{UIDValidity: 9, LastUID: 100},
			}, nil
		},
	}
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)
	m.SetSyncTimeout(5 * time.Second)
	m.SetDecryptReceiverPassword(func(int64, string) (string, error) { return "recv-pass", nil })

	// Trigger by member B (ID=20), then member A (ID=10).
	if err := m.SyncAccountWithTimeout(context.Background(), 20); err != nil {
		t.Fatalf("member B shared IMAP sync failed: %v", err)
	}
	if err := m.SyncAccountWithTimeout(context.Background(), 10); err != nil {
		t.Fatalf("member A shared IMAP sync failed: %v", err)
	}
	if len(fetchedCarriers) != 2 {
		t.Fatalf("expected 2 shared fetches, got %d", len(fetchedCarriers))
	}
	for i, carrier := range fetchedCarriers {
		if carrier.ID != -receiverID {
			t.Fatalf("fetch #%d: expected shared carrier ID %d, got %d", i+1, -receiverID, carrier.ID)
		}
		if carrier.Proxy == nil || carrier.Proxy.AccountID != 10 || carrier.Proxy.EndpointCiphertext != "enc-proxy-a" {
			t.Fatalf("fetch #%d: expected member A's proxy (AccountID=10), got %+v", i+1, carrier.Proxy)
		}
	}

	// Verify real mail.Fetcher accepts the pinned carrier and passes AAD ownerID=10,
	// while still rejecting a single-account cross-member proxy mismatch.
	sentinel := errors.New("reached proxy decrypt")
	var gotAADOwner int64
	realFetcher := mail.NewFetcher()
	realFetcher.ProxyAccountDecrypt = func(ownerID int64, field, ciphertext string) (string, error) {
		gotAADOwner = ownerID
		return "", sentinel
	}
	_, err := realFetcher.FetchSharedReceiver(context.Background(), base.receivers[receiverID], fetchedCarriers[0], "recv-pass", base.aliases[20], nil)
	if !errors.Is(err, sentinel) || gotAADOwner != 10 {
		t.Fatalf("expected real fetcher to accept shared carrier with AAD owner 10, got err=%v owner=%d", err, gotAADOwner)
	}

	singleMismatch := base.accounts[20]
	singleMismatch.Proxy = &domain.AccountProxyConfig{AccountID: 10, Enabled: true, EndpointCiphertext: "enc-proxy-a"}
	singleMismatch.IMAPHost, singleMismatch.IMAPPort, singleMismatch.IMAPUsername = "imap.example.net", 993, "single@example.net"
	if _, err := realFetcher.FetchIncremental(context.Background(), singleMismatch, "single-pass", base.aliases[20], nil, nil); err == nil || err.Error() != "IMAP account proxy ownership mismatch" {
		t.Fatalf("single account cross-member proxy must still fail with ownership mismatch, got %v", err)
	}
}

func TestPinSharedReceiverAccountKeepsNativeOwnerID(t *testing.T) {
	ownerID := int64(10)
	receiverID := int64(88)
	repo := newSyncerRegressionRepo()
	repo.accounts[10] = domain.Account{
		ID:           10,
		Email:        "owner@icloud.com",
		AppleLoginID: "owner@icloud.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
		Proxy:        &domain.AccountProxyConfig{AccountID: 10, Enabled: true, EndpointCiphertext: "enc-owner"},
	}
	memberB := domain.Account{ID: 20, Email: "member-b@icloud.com", Enabled: true}
	nativeRecv := domain.MailReceiver{
		ID:             receiverID,
		Enabled:        true,
		Shared:         true,
		ReceiverType:   domain.ReceiveModeNative,
		OwnerAccountID: &ownerID,
	}
	pinned, err := pinSharedReceiverAccount(context.Background(), repo, nativeRecv, memberB)
	if err != nil {
		t.Fatalf("pinSharedReceiverAccount native failed: %v", err)
	}
	if pinned.ID != memberB.ID || pinned.AppleLoginID != "owner@icloud.com" || pinned.Proxy == nil || pinned.Proxy.AccountID != 10 {
		t.Fatalf("unexpected native pinned carrier: %+v", pinned)
	}
}
