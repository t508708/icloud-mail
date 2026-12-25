package syncer

import (
	"context"
	"time"

	"icloud-api/internal/domain"
)

// EvictAccountConnection evicts the account's pooled IMAP connection, cancels
// any active receiver worker bound to the account, and cascades eviction to
// shared receiver physical connections (-receiverID) tied to the account.
func (m *Manager) EvictAccountConnection(accountID int64) {
	m.evictMailConnection(accountID)
}

func (m *Manager) evictMailConnection(accountID int64) {
	if m == nil || accountID == 0 {
		return
	}
	evictRaw := func(id int64) {
		if evictor, ok := m.fetcher.(interface{ EvictAccountConnection(int64) }); ok {
			evictor.EvictAccountConnection(id)
		}
	}
	evictRaw(accountID)
	if m.accountEvictionHook != nil {
		m.accountEvictionHook(accountID)
	}
	if accountID < 1 || m.repo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	evictedShared := make(map[int64]struct{})
	evictShared := func(receiverID int64) {
		if receiverID < 1 {
			return
		}
		if _, done := evictedShared[receiverID]; done {
			return
		}
		evictedShared[receiverID] = struct{}{}
		evictRaw(-receiverID)
	}
	if account, err := m.repo.GetAccount(ctx, accountID); err == nil && account.ReceiverID != nil && *account.ReceiverID > 0 {
		if receivers, ok := m.repo.(interface {
			GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
		}); ok {
			if receiver, err := receivers.GetMailReceiver(ctx, *account.ReceiverID); err == nil && receiver.Shared {
				evictShared(receiver.ID)
			}
		}
	}
	if lister, ok := m.repo.(interface {
		ListMailReceivers(context.Context) ([]domain.MailReceiver, error)
	}); ok {
		if receivers, err := lister.ListMailReceivers(ctx); err == nil {
			for _, receiver := range receivers {
				if receiver.Shared && receiver.OwnerAccountID != nil && *receiver.OwnerAccountID == accountID {
					evictShared(receiver.ID)
				}
			}
		}
	}
}
