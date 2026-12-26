package hmesync

import (
	"context"
	"log/slog"
	"time"

	"icloud-api/internal/netproxy"
)

var (
	keepAliveSyncRecoveryTimeout       = 25 * time.Second
	keepAliveBackgroundRecoveryTimeout = 2 * time.Minute
)

// Both Web channels sign in through IDMSA. Keep the target channel on the
// attempt, but reserve the entire account until that attempt finishes.
func loginFlightKey(key keepAliveRecoveryKey) keepAliveRecoveryKey {
	return keepAliveRecoveryKey{accountID: key.accountID}
}

func (s *Service) automaticLoginFlight(key keepAliveRecoveryKey, start bool) (done chan struct{}, owner bool) {
	key = loginFlightKey(key)
	s.keepAliveRecoveryMu.Lock()
	defer s.keepAliveRecoveryMu.Unlock()
	if existing := s.keepAliveRecoveries[key]; existing != nil || !start {
		return existing, false
	}
	if s.keepAliveRecoveries == nil {
		s.keepAliveRecoveries = make(map[keepAliveRecoveryKey]chan struct{})
	}
	done = make(chan struct{})
	s.keepAliveRecoveries[key] = done
	return done, true
}

func (s *Service) finishAutomaticLoginFlight(key keepAliveRecoveryKey, done chan struct{}) {
	key = loginFlightKey(key)
	s.keepAliveRecoveryMu.Lock()
	defer s.keepAliveRecoveryMu.Unlock()
	if s.keepAliveRecoveries[key] == done {
		delete(s.keepAliveRecoveries, key)
	}
	delete(s.keepAliveRecoveryStarted, done)
	close(done)
}

func (s *Service) markLoginFlightStarted(key keepAliveRecoveryKey, done chan struct{}) bool {
	key = loginFlightKey(key)
	s.keepAliveRecoveryMu.Lock()
	defer s.keepAliveRecoveryMu.Unlock()
	if s.keepAliveRecoveries[key] != done {
		return false
	}
	if s.keepAliveRecoveryStarted == nil {
		s.keepAliveRecoveryStarted = make(map[chan struct{}]bool)
	}
	s.keepAliveRecoveryStarted[done] = true
	return true
}

func (s *Service) manualKeepAliveRecovery(ctx context.Context, id int64, channel string) error {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok || !s.hasAutomaticLoginCipher() {
		return wrapError(CodeLoginRequired, ErrLoginRequired, nil)
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if err != nil || !config.Enabled {
		return wrapError(CodeLoginRequired, ErrLoginRequired, err)
	}
	key := keepAliveRecoveryKey{accountID: id}
	s.keepAliveRecoveryMu.Lock()
	if done := s.keepAliveRecoveries[key]; s.keepAliveRecoveryStarted[done] {
		s.keepAliveRecoveryMu.Unlock()
		select {
		case <-done:
			info, err := s.automaticChannelSession(ctx, id, channel)
			if err == nil && automaticSessionReady(info, config.Region) {
				return nil
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		return s.manualKeepAliveRecovery(ctx, id, channel)
	}
	if s.keepAliveRecoveries == nil {
		s.keepAliveRecoveries = make(map[keepAliveRecoveryKey]chan struct{})
	}
	if s.keepAliveRecoveryStarted == nil {
		s.keepAliveRecoveryStarted = make(map[chan struct{}]bool)
	}
	done := make(chan struct{})
	s.keepAliveRecoveries[key], s.keepAliveRecoveryStarted[done] = done, true
	s.keepAliveRecoveryMu.Unlock()
	defer s.finishAutomaticLoginFlight(key, done)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.executeLoginChannel(netproxy.WithManualEgress(ctx), config, channel, nil, true, nil)
}

func (s *Service) trySyncKeepAliveRecovery(ctx context.Context, id int64, channel string, logger *slog.Logger) bool {
	if ctx.Err() != nil || !s.hasAutomaticLoginCipher() {
		return false
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return false
	}
	waitCtx, cancel := context.WithTimeout(ctx, keepAliveSyncRecoveryTimeout)
	defer cancel()
	key := keepAliveRecoveryKey{accountID: id, channel: channel}
	done, _ := s.automaticLoginFlight(key, false)
	if done == nil {
		config, err := repo.GetAccountAutoLoginConfig(waitCtx, id)
		if err != nil || !config.Enabled {
			return false
		}
		// Another worker can reserve a retry deadline during the database reads.
		// Always look again, even if that deadline made the channel appear idle.
		due := s.automaticChannelDue(waitCtx, config, channel)
		var owner bool
		done, owner = s.automaticLoginFlight(key, due && waitCtx.Err() == nil)
		if done == nil {
			return false
		}
		if owner {
			bgCtx, bgCancel := context.WithTimeout(context.WithoutCancel(ctx), keepAliveBackgroundRecoveryTimeout)
			go func() {
				defer s.finishAutomaticLoginFlight(key, done)
				defer bgCancel()
				s.executeAutomaticLoginFlight(bgCtx, config, channel, logger, func() bool {
					return s.markLoginFlightStarted(key, done)
				})
			}()
		}
	}

	select {
	case <-done:
		config, err := repo.GetAccountAutoLoginConfig(waitCtx, id)
		if err != nil {
			return false
		}
		info, infoErr := s.automaticChannelSession(waitCtx, id, channel)
		return infoErr == nil && automaticSessionReady(info, config.Region)
	case <-waitCtx.Done():
		return false
	}
}
