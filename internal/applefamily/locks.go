package applefamily

import (
	"context"
	"sync"
)

// closeMutex is a zero-value-usable channel mutex that wakes context-bound
// callers immediately without ticker polling while preserving sync.Mutex-like
// Lock/Unlock/TryLock methods.
type closeMutex struct {
	once sync.Once
	ch   chan struct{}
}

func (m *closeMutex) init() {
	m.once.Do(func() {
		m.ch = make(chan struct{}, 1)
	})
}

func (m *closeMutex) Lock() {
	m.init()
	m.ch <- struct{}{}
}

func (m *closeMutex) Unlock() {
	m.init()
	select {
	case <-m.ch:
	default:
		panic("applefamily: unlock of unlocked closeMutex")
	}
}

func (m *closeMutex) TryLock() bool {
	m.init()
	select {
	case m.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (m *closeMutex) LockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.init()
	select {
	case m.ch <- struct{}{}:
		return nil
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case m.ch <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-m.ch
			return err
		}
		return nil
	}
}

// lifecycleRWMutex is a zero-value-usable, writer-preferring RWMutex backed by
// broadcast signal channels so RLockContext wakes immediately on ctx.Done()
// with zero polling.
type lifecycleRWMutex struct {
	mu             sync.Mutex
	readers        int
	writerActive   bool
	writersWaiting int
	readerWait     chan struct{}
	writerWait     chan struct{}
}

func (m *lifecycleRWMutex) readerWaitChLocked() <-chan struct{} {
	if m.readerWait == nil {
		m.readerWait = make(chan struct{})
	}
	return m.readerWait
}

func (m *lifecycleRWMutex) writerWaitChLocked() <-chan struct{} {
	if m.writerWait == nil {
		m.writerWait = make(chan struct{})
	}
	return m.writerWait
}

func (m *lifecycleRWMutex) signalReadersLocked() {
	if m.readerWait != nil {
		close(m.readerWait)
		m.readerWait = nil
	}
}

func (m *lifecycleRWMutex) signalWritersLocked() {
	if m.writerWait != nil {
		close(m.writerWait)
		m.writerWait = nil
	}
}

func (m *lifecycleRWMutex) TryRLock() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writerActive || m.writersWaiting > 0 {
		return false
	}
	m.readers++
	return true
}

func (m *lifecycleRWMutex) RLock() {
	for {
		m.mu.Lock()
		if !m.writerActive && m.writersWaiting == 0 {
			m.readers++
			m.mu.Unlock()
			return
		}
		wait := m.readerWaitChLocked()
		m.mu.Unlock()
		<-wait
	}
}

func (m *lifecycleRWMutex) RLockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		m.mu.Lock()
		if !m.writerActive && m.writersWaiting == 0 {
			if err := ctx.Err(); err != nil {
				m.mu.Unlock()
				return err
			}
			m.readers++
			m.mu.Unlock()
			return nil
		}
		wait := m.readerWaitChLocked()
		m.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

func (m *lifecycleRWMutex) RUnlock() {
	m.mu.Lock()
	if m.readers <= 0 || m.writerActive {
		m.mu.Unlock()
		panic("applefamily: RUnlock of unlocked lifecycleRWMutex")
	}
	m.readers--
	if m.readers == 0 && m.writersWaiting > 0 {
		m.signalWritersLocked()
	}
	m.mu.Unlock()
}

func (m *lifecycleRWMutex) Lock() {
	m.mu.Lock()
	m.writersWaiting++
	for m.writerActive || m.readers > 0 {
		wait := m.writerWaitChLocked()
		m.mu.Unlock()
		<-wait
		m.mu.Lock()
	}
	m.writersWaiting--
	m.writerActive = true
	m.mu.Unlock()
}

func (m *lifecycleRWMutex) Unlock() {
	m.mu.Lock()
	if !m.writerActive || m.readers != 0 {
		m.mu.Unlock()
		panic("applefamily: Unlock of unlocked lifecycleRWMutex")
	}
	m.writerActive = false
	if m.writersWaiting > 0 {
		m.signalWritersLocked()
	} else {
		m.signalReadersLocked()
	}
	m.mu.Unlock()
}
