package syncer

import (
	"context"
	"errors"
	"sync"
)

// WithAccountLock serializes configuration and Apple management operations.
// IMAP network work uses a separate keyed lock; its publication rechecks source
// configuration and recipient identities in a short database transaction.
func (m *Manager) WithAccountLock(ctx context.Context, accountID int64, operation func() error) error {
	if operation == nil {
		return errors.New("主号操作不能为空")
	}
	release, err := m.acquireAccount(ctx, accountID)
	if err != nil {
		return err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	return operation()
}

// AcquireAccountLock exposes the keyed account boundary to operations that
// must keep configuration changes from racing an irreversible remote request.
// Callers must invoke the returned release function exactly once.
func (m *Manager) AcquireAccountLock(ctx context.Context, accountID int64) (func(), error) {
	return m.acquireAccount(ctx, accountID)
}

func (m *Manager) acquireAccount(ctx context.Context, accountID int64) (func(), error) {
	return m.acquireAccountUntil(ctx, nil, accountID)
}

func (m *Manager) acquireAccountUntil(ctx, stopCtx context.Context, accountID int64) (func(), error) {
	return m.acquireKeyedAccountUntil(ctx, stopCtx, accountID, false)
}

func (m *Manager) acquireIMAPAccountUntil(ctx, stopCtx context.Context, accountID int64) (func(), error) {
	return m.acquireKeyedAccountUntil(ctx, stopCtx, accountID, true)
}

func (m *Manager) acquireKeyedAccountUntil(ctx, stopCtx context.Context, accountID int64, imap bool) (func(), error) {
	m.locksMu.Lock()
	locks := m.locks
	if imap {
		locks = m.imapLocks
	}
	lock, ok := locks[accountID]
	if !ok {
		lock = &accountLock{token: make(chan struct{}, 1)}
		locks[accountID] = lock
	}
	lock.refs++
	m.locksMu.Unlock()
	var stopDone <-chan struct{}
	if stopCtx != nil {
		stopDone = stopCtx.Done()
	}
	select {
	case lock.token <- struct{}{}:
		return m.accountLockRelease(accountID, lock, imap), nil
	case <-ctx.Done():
		m.releaseAccountLock(accountID, lock, imap)
		return nil, contextTerminationError(ctx)
	case <-stopDone:
		m.releaseAccountLock(accountID, lock, imap)
		if ctx.Err() != nil {
			return nil, contextTerminationError(ctx)
		}
		return nil, contextTerminationError(stopCtx)
	}
}

func (m *Manager) tryAcquireIMAPAccount(accountID int64) (func(), bool) {
	m.locksMu.Lock()
	locks := m.imapLocks
	if _, busy := locks[accountID]; busy {
		m.locksMu.Unlock()
		return nil, false
	}
	lock := &accountLock{token: make(chan struct{}, 1), refs: 1}
	lock.token <- struct{}{}
	locks[accountID] = lock
	m.locksMu.Unlock()
	return m.accountLockRelease(accountID, lock, true), true
}

func (m *Manager) accountLockRelease(accountID int64, lock *accountLock, imap bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			<-lock.token
			m.releaseAccountLock(accountID, lock, imap)
		})
	}
}

func (m *Manager) acquireSyncSlot(ctx context.Context) (func(), error) {
	return m.acquireSyncSlotUntil(ctx, nil)
}

func (m *Manager) acquireSyncSlotUntil(ctx, stopCtx context.Context) (func(), error) {
	var stopDone <-chan struct{}
	if stopCtx != nil {
		stopDone = stopCtx.Done()
	}
	select {
	case m.syncSlots <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-m.syncSlots })
		}, nil
	case <-ctx.Done():
		return nil, contextTerminationError(ctx)
	case <-stopDone:
		if ctx.Err() != nil {
			return nil, contextTerminationError(ctx)
		}
		return nil, contextTerminationError(stopCtx)
	}
}

func contextTerminationError(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), errRetryWindowElapsed) {
		return errRetryWindowElapsed
	}
	return ctx.Err()
}

func (m *Manager) releaseAccountLock(accountID int64, lock *accountLock, imap bool) {
	m.locksMu.Lock()
	defer m.locksMu.Unlock()
	lock.refs--
	locks := m.locks
	if imap {
		locks = m.imapLocks
	}
	if lock.refs == 0 && locks[accountID] == lock {
		delete(locks, accountID)
	}
}
