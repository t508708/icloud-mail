package applefamily

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"icloud-api/internal/store"
)

var ErrFamilyOperationBusy = errors.New("FAMILY_OPERATION_BUSY")

type familyOperationGroup struct {
	mu       sync.Mutex
	accounts map[int64]bool
	active   int
}

type familyOperationContextKey struct{}
type familyOperationPermit struct {
	group         *familyOperationGroup
	first, second int64
	active        *atomic.Bool
}

func (g *familyOperationGroup) admit(first, second int64) (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active >= 4 || g.accounts[first] || second > 0 && g.accounts[second] {
		return nil, ErrFamilyOperationBusy
	}
	if g.accounts == nil {
		g.accounts = make(map[int64]bool)
	}
	g.accounts[first] = true
	if second > 0 {
		g.accounts[second] = true
	}
	g.active++
	return func() {
		g.mu.Lock()
		delete(g.accounts, first)
		if second > 0 {
			delete(g.accounts, second)
		}
		g.active--
		g.mu.Unlock()
	}, nil
}

func (s *Service) withFamilyOperation(ctx context.Context, first, second int64, operation func() error) error {
	return s.withFamilyOperationContext(ctx, first, second, func(context.Context) error { return operation() })
}

func (s *Service) withFamilyOperationContext(ctx context.Context, first, second int64, operation func(context.Context) error) error {
	if held, ok := ctx.Value(familyOperationContextKey{}).(familyOperationPermit); ok && held.group == &s.familyOperations && held.active.Load() {
		contains := func(id int64) bool { return id <= 0 || id == held.first || id == held.second }
		if contains(first) && contains(second) {
			return operation(ctx)
		}
	}
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return err
	}
	defer releaseLifecycle()
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return ErrAccountUnavailable
	}
	release, err := s.familyOperations.admit(first, second)
	if err != nil {
		return err
	}
	defer release()
	var active atomic.Bool
	active.Store(true)
	defer active.Store(false)
	return operation(context.WithValue(ctx, familyOperationContextKey{}, familyOperationPermit{group: &s.familyOperations, first: first, second: second, active: &active}))
}

// The caller owns a lifecycle permit; only local source reads and publication
// belong inside these account locks.
func (s *Service) withFamilySourceLocks(ctx context.Context, first, second int64, operation func() error) error {
	if second <= 0 || first == second {
		return s.lockFamilyAccount(ctx, first, operation)
	}
	if first > second {
		first, second = second, first
	}
	return s.lockFamilyAccount(ctx, first, func() error { return s.lockFamilyAccount(ctx, second, operation) })
}

func (s *Service) checkFamilyConnection(ctx context.Context, connection *familyConnection) error {
	if err := s.checkNativeConnectionSource(ctx, connection); err != nil {
		return err
	}
	current, err := s.repo.GetAccount(ctx, connection.account.ID)
	if err != nil {
		return err
	}
	if current.MailboxConfigVersion != connection.account.MailboxConfigVersion {
		return store.ErrNativeAccountChanged
	}
	return nil
}

func (s *Service) familyWriteGuard(connection *familyConnection, extra func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		return s.withFamilySourceLocks(ctx, connection.account.ID, connection.peerAccountID, func() error {
			if err := s.checkFamilyConnection(ctx, connection); err != nil {
				return err
			}
			if extra != nil {
				return extra(ctx)
			}
			return nil
		})
	}
}
