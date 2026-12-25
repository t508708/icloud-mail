package syncer

import (
	"context"
	"errors"
	"sync"
)

type accountLockKind uint8

const (
	accountLockKindManage accountLockKind = iota
	accountLockKindIMAP
	accountLockKindWebMail
)

// Global lock hierarchy (strict DAG — never invert):
//
//	webmailLocks -> locks (WithAccountLock) -> imapLocks (pos then neg) -> syncSlots
//
// SeenWorker acquires: locks -> imapLocks -> syncSlots.
// Syncer IMAP acquires: imapLocks -> syncSlots (never acquires locks or calls EnsureHMEConnection).
// Syncer Webmail acquires: webmailLocks -> (optional locks inside EnsureHMEConnection), never imapLocks/syncSlots.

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

// WithAccountWebMailLock serializes Webmail fetches and session preparation for
// one account or shared receiver (-receiverID) without occupying imapLocks or
// global IMAP syncSlots.
func (m *Manager) WithAccountWebMailLock(ctx context.Context, key int64, operation func() error) error {
	if operation == nil {
		return errors.New("account webmail operation must not be nil")
	}
	release, err := m.acquireWebMailAccountUntil(ctx, nil, key)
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
	return m.acquireKeyedLockUntil(ctx, stopCtx, accountID, accountLockKindManage)
}

func (m *Manager) acquireIMAPAccountUntil(ctx, stopCtx context.Context, accountID int64) (func(), error) {
	return m.acquireKeyedLockUntil(ctx, stopCtx, accountID, accountLockKindIMAP)
}

func (m *Manager) acquireWebMailAccountUntil(ctx, stopCtx context.Context, key int64) (func(), error) {
	return m.acquireKeyedLockUntil(ctx, stopCtx, key, accountLockKindWebMail)
}

func (m *Manager) lockMapLocked(kind accountLockKind) map[int64]*accountLock {
	switch kind {
	case accountLockKindIMAP:
		if m.imapLocks == nil {
			m.imapLocks = make(map[int64]*accountLock)
		}
		return m.imapLocks
	case accountLockKindWebMail:
		if m.webmailLocks == nil {
			m.webmailLocks = make(map[int64]*accountLock)
		}
		return m.webmailLocks
	default:
		if m.locks == nil {
			m.locks = make(map[int64]*accountLock)
		}
		return m.locks
	}
}

func (m *Manager) acquireKeyedLockUntil(ctx, stopCtx context.Context, accountID int64, kind accountLockKind) (func(), error) {
	m.locksMu.Lock()
	locks := m.lockMapLocked(kind)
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
		return m.accountLockRelease(accountID, lock, kind), nil
	case <-ctx.Done():
		m.releaseAccountLock(accountID, lock, kind)
		return nil, contextTerminationError(ctx)
	case <-stopDone:
		m.releaseAccountLock(accountID, lock, kind)
		if ctx.Err() != nil {
			return nil, contextTerminationError(ctx)
		}
		return nil, contextTerminationError(stopCtx)
	}
}

func (m *Manager) tryAcquireIMAPAccount(accountID int64) (func(), bool) {
	m.locksMu.Lock()
	locks := m.lockMapLocked(accountLockKindIMAP)
	if _, busy := locks[accountID]; busy {
		m.locksMu.Unlock()
		return nil, false
	}
	lock := &accountLock{token: make(chan struct{}, 1), refs: 1}
	lock.token <- struct{}{}
	locks[accountID] = lock
	m.locksMu.Unlock()
	return m.accountLockRelease(accountID, lock, accountLockKindIMAP), true
}

func (m *Manager) tryAcquireWebMailAccount(key int64) (func(), bool) {
	m.locksMu.Lock()
	locks := m.lockMapLocked(accountLockKindWebMail)
	if _, busy := locks[key]; busy {
		m.locksMu.Unlock()
		return nil, false
	}
	lock := &accountLock{token: make(chan struct{}, 1), refs: 1}
	lock.token <- struct{}{}
	locks[key] = lock
	m.locksMu.Unlock()
	return m.accountLockRelease(key, lock, accountLockKindWebMail), true
}

func (m *Manager) accountLockRelease(accountID int64, lock *accountLock, kind accountLockKind) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			<-lock.token
			m.releaseAccountLock(accountID, lock, kind)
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

func (m *Manager) releaseAccountLock(accountID int64, lock *accountLock, kind accountLockKind) {
	m.locksMu.Lock()
	defer m.locksMu.Unlock()
	lock.refs--
	locks := m.lockMapLocked(kind)
	if lock.refs == 0 && locks[accountID] == lock {
		delete(locks, accountID)
	}
}
