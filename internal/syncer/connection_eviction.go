package syncer

import (
	"context"
	"errors"
	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"time"

	"icloud-api/internal/domain"
)

type accountWork struct{ cancel context.CancelFunc }

type reportedLockedError struct{ err error }

func (e *reportedLockedError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *reportedLockedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func (m *Manager) SetAccountLockGuard(guard AccountLockGuard) { m.lockGuard = guard }

func (m *Manager) accountLocked(ctx context.Context, id int64) bool {
	return m != nil && m.lockGuard != nil && id > 0 && m.lockGuard.IsAccountLocked(ctx, id)
}

func isAppleLock(err error) bool {
	return errors.Is(err, apple.ErrAccountLocked) || errors.Is(err, applenative.ErrAccountLocked)
}

func (m *Manager) reportLocked(ctx context.Context, id int64, err error) {
	if m == nil || m.lockGuard == nil || !isAppleLock(err) {
		return
	}
	var already *reportedLockedError
	if errors.As(err, &already) {
		return
	}
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	m.lockGuard.RecordAccountLocked(reportCtx, id, err)
}

func (m *Manager) reportLockedForAccount(ctx context.Context, id int64, err error) error {
	if err == nil || !isAppleLock(err) {
		return err
	}
	m.reportLocked(ctx, id, err)
	return &reportedLockedError{err: err}
}

// Register before checking durable state so an overlapping eviction cancels this run.
func (m *Manager) trackAccountWork(ctx context.Context, id int64) (context.Context, func()) {
	if m == nil || m.lockGuard == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	work := &accountWork{cancel: cancel}
	m.workMu.Lock()
	if m.accountWork == nil {
		m.accountWork = make(map[int64]map[*accountWork]struct{})
	}
	if m.accountWork[id] == nil {
		m.accountWork[id] = make(map[*accountWork]struct{})
	}
	m.accountWork[id][work] = struct{}{}
	m.workMu.Unlock()
	return ctx, func() {
		cancel()
		m.workMu.Lock()
		defer m.workMu.Unlock()
		delete(m.accountWork[id], work)
		if len(m.accountWork[id]) == 0 {
			delete(m.accountWork, id)
		}
	}
}

func (m *Manager) EvictLockedAccount(id int64) {
	m.workMu.Lock()
	runs := m.accountWork[id]
	delete(m.accountWork, id)
	m.workMu.Unlock()
	for w := range runs {
		w.cancel()
	}
	m.EvictAccountConnection(id)
}

// EvictAccountConnection evicts the account's pooled IMAP connection, cancels
// any active receiver worker bound to the account, and cascades eviction to
// shared receiver physical connections (-receiverID) tied to the account.
func (m *Manager) EvictAccountConnection(accountID int64) {
	m.EvictAccountConnectionWithReceivers(accountID, nil)
}

func (m *Manager) evictMailConnection(accountID int64) {
	m.EvictAccountConnection(accountID)
}

// EvictAccountConnectionWithReceivers also handles bindings captured before deletion.
func (m *Manager) EvictAccountConnectionWithReceivers(accountID int64, receiverIDs []int64) {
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
	if accountID < 1 {
		return
	}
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
	for _, receiverID := range receiverIDs {
		evictShared(receiverID)
	}
	if m.repo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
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
