package main

import (
	"context"
	"sync"
	"time"
)

type mailboxChangeSubscription struct {
	archive  <-chan struct{}
	receiver <-chan struct{}
	changed  chan struct{}
	once     sync.Once
}

func (s *mailboxChangeSubscription) close() {
	s.once.Do(func() { close(s.changed) })
}

// Share one listener per account and source generation across HTTP waiters.
// The receiver retains ownership of freshness and retry scheduling.
func combineMailboxChanges(ctx context.Context, archive, receiver func(int64) (<-chan struct{}, time.Duration)) func(int64) (<-chan struct{}, time.Duration) {
	var mu sync.Mutex
	subscriptions := make(map[int64]*mailboxChangeSubscription)
	return func(accountID int64) (<-chan struct{}, time.Duration) {
		archiveChanged, archiveDelay := archive(accountID)
		receiverChanged, delay := receiver(accountID)
		if receiverChanged == nil && delay <= 0 {
			delay = archiveDelay
		}
		mu.Lock()
		defer mu.Unlock()
		if receiverChanged == nil || receiverChanged == archiveChanged {
			if current := subscriptions[accountID]; current != nil {
				current.close()
				delete(subscriptions, accountID)
			}
			return archiveChanged, delay
		}
		if archiveChanged == nil {
			if current := subscriptions[accountID]; current != nil {
				current.close()
				delete(subscriptions, accountID)
			}
			return receiverChanged, delay
		}
		if current := subscriptions[accountID]; current != nil {
			if current.archive == archiveChanged && current.receiver == receiverChanged {
				return current.changed, delay
			}
			current.close()
		}
		subscription := &mailboxChangeSubscription{
			archive: archiveChanged, receiver: receiverChanged, changed: make(chan struct{}),
		}
		subscriptions[accountID] = subscription
		go func() {
			select {
			case <-ctx.Done():
			case <-archiveChanged:
			case <-receiverChanged:
			case <-subscription.changed:
			}
			subscription.close()
			mu.Lock()
			if subscriptions[accountID] == subscription {
				delete(subscriptions, accountID)
			}
			mu.Unlock()
		}()
		return subscription.changed, delay
	}
}
