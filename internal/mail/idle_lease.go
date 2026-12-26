package mail

import (
	"context"
	"time"
)

// Notification maintenance never queues behind a reader. The reader restores
// IDLE itself, so a busy slot already has all the maintenance it needs.
func (s *activeConnection) renewIdle(ctx context.Context, guardAccountID int64, settings fetchSettings) error {
	if settings.egressGuard != nil {
		if err := settings.egressGuard(ctx, guardAccountID); err != nil {
			s.close()
			return err
		}
	}
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	default:
		return nil
	}
	s.mu.Lock()
	watching := s.watching
	s.mu.Unlock()
	if !watching {
		return nil
	}
	if err := s.idleCommand(ctx, settings.timeout, true); err != nil {
		return err
	}
	if settings.pool != nil {
		settings.pool.hit()
	}
	return nil
}

func (s *activeConnection) detachWatcher(timeout time.Duration) {
	s.mu.Lock()
	s.watching, s.listening = false, false
	s.mu.Unlock()
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
		_ = s.idleCommand(s.ctx, timeout, false)
	default:
		// A reader owns the socket. Leave it intact; its next lease also stops
		// any IDLE command started concurrently with this detachment.
	}
}

// The caller holds the slot; cancellation can only affect its own commands.
func (s *activeConnection) idleCommand(ctx context.Context, timeout time.Duration, restart bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	if client == nil {
		return nil
	}
	commandCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(commandCtx, func() { _ = client.Close(); close(done) })
	err := s.stopIdle()
	if err == nil && restart {
		err = s.startIdle(client, timeout)
	}
	if !stop() {
		<-done
		err = commandCtx.Err()
	}
	if err != nil {
		_ = client.Close()
		s.mu.Lock()
		if s.client == client {
			s.client = nil
		}
		s.mu.Unlock()
	}
	return err
}
