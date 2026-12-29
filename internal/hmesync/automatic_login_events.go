package hmesync

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// NotifyAutomaticLogin coalesces account changes without doing database or
// network I/O on the caller. Eligibility is checked again before any login.
func (s *Service) NotifyAutomaticLogin(id int64) {
	s.NotifyAutomaticLogins([]int64{id})
}

func (s *Service) NotifyAutomaticLogins(accountIDs []int64) {
	if s == nil || len(accountIDs) == 0 {
		return
	}
	s.autoLoginEventMu.Lock()
	defer s.autoLoginEventMu.Unlock()
	s.initAutomaticLoginEvents()
	queued := false
	for _, id := range accountIDs {
		if id > 0 {
			s.autoLoginEvents[id] = struct{}{}
			queued = true
		}
	}
	if !queued {
		return
	}
	select {
	case s.autoLoginWake <- struct{}{}:
	default:
	}
}

// Caller holds autoLoginEventMu.
func (s *Service) initAutomaticLoginEvents() {
	if s.autoLoginWake == nil {
		s.autoLoginWake = make(chan struct{}, 1)
		s.autoLoginEvents = make(map[int64]struct{})
	}
}

func (s *Service) takeAutomaticLoginEvents() map[int64]struct{} {
	s.autoLoginEventMu.Lock()
	defer s.autoLoginEventMu.Unlock()
	ids := s.autoLoginEvents
	s.autoLoginEvents = make(map[int64]struct{})
	return ids
}

// RunAutomaticLogin restores durable work once, then handles account events and
// individual deadlines. It never periodically scans accounts for expired sessions.
func (s *Service) RunAutomaticLogin(ctx context.Context, logger *slog.Logger) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return
	}
	if !s.hasAutomaticLoginCipher() {
		return
	}
	s.autoLoginEventMu.Lock()
	s.initAutomaticLoginEvents()
	wake := s.autoLoginWake
	s.autoLoginEventMu.Unlock()
	active := make(map[int64]bool)
	rerun := make(map[int64]bool)
	deadlines := make(map[int64]time.Time)
	type completion struct {
		id, revision int64
	}
	done := make(chan completion)
	var workers sync.WaitGroup
	defer workers.Wait()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	if !timer.Stop() {
		<-timer.C
	}

	reconcile := func(id, completedRevision int64) {
		if ctx.Err() != nil || active[id] {
			return
		}
		delete(deadlines, id)
		config, next, err := s.nextAutomaticLogin(ctx, id)
		if err != nil {
			// Retry only this failed read, never rescan all accounts.
			deadlines[id] = s.now().Add(5 * time.Minute)
			return
		}
		if next.IsZero() {
			return
		}
		if next.After(s.now()) {
			deadlines[id] = next
			return
		}
		if completedRevision == config.Revision {
			// Both channels were just considered. An unreserved preparation
			// failure is retried with backoff, never in a tight completion loop.
			deadlines[id] = s.now().Add(5 * time.Minute)
			return
		}
		flowCtx, finish, err := s.beginRuntimeFlow(ctx, id)
		if err != nil {
			if errors.Is(err, errRuntimeCapacity) {
				deadlines[id] = s.now().Add(5 * time.Second)
			}
			return
		}
		active[id] = true
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer finish()
			callCtx, cancel := context.WithTimeout(flowCtx, 210*time.Second)
			defer cancel()
			for _, channel := range s.orderedAutomaticLoginChannels(config.AccountID) {
				if callCtx.Err() != nil {
					break
				}
				s.runAutomaticLoginChannel(callCtx, config, channel, logger)
			}
			select {
			case done <- completion{id: id, revision: config.Revision}:
			case <-ctx.Done():
			}
		}()
	}
	bootstrap := func() {
		configs, err := repo.ListEnabledAccountAutoLoginConfigs(ctx)
		if err != nil {
			// A failed startup recovery has its own deadline; after success this
			// is removed permanently. Zero is not an account ID.
			deadlines[0] = s.now().Add(5 * time.Minute)
			if ctx.Err() == nil && logger != nil {
				logger.Warn("恢复自动登录保活计划暂未完成", "operation", "apple_auto_login_restore")
			}
			return
		}
		delete(deadlines, 0)
		staggerIdx := 0
		for _, config := range configs {
			if s.autoLoginWait == nil {
				_, next, nextErr := s.nextAutomaticLogin(ctx, config.AccountID)
				if nextErr == nil && !next.IsZero() && !next.After(s.now()) {
					deadlines[config.AccountID] = s.now().Add(time.Duration(staggerIdx+1) * 6 * time.Second)
					staggerIdx++
					continue
				}
			}
			reconcile(config.AccountID, 0)
		}
	}
	bootstrap()
	for ctx.Err() == nil {
		var earliest time.Time
		for _, next := range deadlines {
			if earliest.IsZero() || next.Before(earliest) {
				earliest = next
			}
		}
		var timerC <-chan time.Time
		if !earliest.IsZero() {
			timer.Reset(max(earliest.Sub(s.now()), 0))
			timerC = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
			for id := range s.takeAutomaticLoginEvents() {
				if active[id] {
					rerun[id] = true
					continue
				}
				reconcile(id, 0)
			}
		case result := <-done:
			delete(active, result.id)
			if rerun[result.id] {
				delete(rerun, result.id)
				// A new demand can target a channel already visited this round.
				result.revision = 0
			}
			reconcile(result.id, result.revision)
		case <-timerC:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		// Snapshot due IDs before reconciliation mutates the deadline map.
		var due []int64
		for id, next := range deadlines {
			if !next.After(s.now()) {
				due = append(due, id)
			}
		}
		for _, id := range due {
			if id == 0 {
				bootstrap()
			} else {
				reconcile(id, 0)
			}
		}
	}
}

// nextAutomaticLogin returns an exact known expiry/retry deadline, or now for
// an eligible expired channel. Healthy accounts with no expiry have no timer.
func (s *Service) nextAutomaticLogin(ctx context.Context, id int64) (domain.AccountAutoLoginConfig, time.Time, error) {
	repo := s.repo.(automaticLoginRepository)
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !config.Enabled {
		return config, time.Time{}, nil
	}
	if err != nil {
		return config, time.Time{}, err
	}
	account, err := s.repo.GetAccount(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && (!account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud) {
		return config, time.Time{}, nil
	}
	if err != nil {
		return config, time.Time{}, err
	}
	if until, permanent, riskErr := s.accountRiskSchedule(ctx, id); riskErr != nil || permanent || !until.IsZero() {
		if permanent {
			until = time.Time{}
		}
		return config, until, riskErr
	}
	now := s.now()
	interactive := s.automaticInteractiveDeadline(id)
	var next time.Time
	var readinessErr error
	for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		preState, preErr := repo.GetAccountAutoLoginState(ctx, id, channel)
		if preErr != nil && !errors.Is(preErr, store.ErrNotFound) {
			return config, time.Time{}, preErr
		}
		if preErr == nil && preState.ConfigRevision == config.Revision &&
			preState.Status != "authenticated" &&
			preState.LastErrorCode != CodeAccountLocked &&
			preState.LastErrorCode != CodeSignInRestricted &&
			preState.LastAttemptAt != nil {
			if preInfo, sessErr := s.automaticChannelSession(ctx, id, channel); sessErr == nil && preInfo.Status == StatusAuthenticated {
				if _, healErr := s.reconcileStaleChannelFailure(ctx, config, channel, preInfo); healErr != nil && !errors.Is(healErr, store.ErrNotFound) {
					return config, time.Time{}, healErr
				}
			}
		}
		enabled, err := s.automaticWebChannelEnabled(ctx, account, config, channel)
		if err != nil {
			return config, time.Time{}, err
		}
		if !enabled {
			if err := s.idleUnusedAutomaticChannel(ctx, config, channel); err != nil {
				return config, time.Time{}, err
			}
			continue
		}
		if err := s.requireAutomaticFirstLoginReady(ctx, id, channel); err != nil {
			readinessErr = err
			continue
		}
		info, err := s.automaticChannelSession(ctx, id, channel)
		if err != nil && Code(err) != CodeAccountSessionExpired {
			return config, time.Time{}, err
		}
		var candidate time.Time
		if err == nil && info.Status == StatusAuthenticated {
			candidate = s.nextAutomaticLoginWake(ctx, config, channel, info)
			if interactive.After(candidate) && !candidate.IsZero() {
				candidate = interactive
			}
		} else {
			state, stateErr := repo.GetAccountAutoLoginState(ctx, id, channel)
			if stateErr != nil && !errors.Is(stateErr, store.ErrNotFound) {
				return config, time.Time{}, stateErr
			}
			if stateErr == nil && (state.ConfigRevision != config.Revision || state.Status == "needs_action" && state.LastErrorCode != codeAutoLoginNoProvider) {
				continue
			}
			if dormant, err := s.automaticLoginDormant(ctx, account, config, channel, state, nil); err != nil {
				return config, time.Time{}, err
			} else if dormant {
				continue
			}
			if domain.NormalizeAutoLoginCodeSource(config.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal {
				credentials, err := s.decryptAccountAutoLogin(account, config.CredentialsCiphertext)
				if err != nil {
					return config, time.Time{}, wrapError(codeAutoLoginCredentials, ErrCredentialsInvalid, nil)
				}
				_, providerErr := s.chooseAutomaticCodeProvider(ctx, account, config, channel, credentials)
				credentials.Password, credentials.FallbackCodeURL = "", ""
				if Code(providerErr) == codeAutoLoginNoProvider {
					if err := s.WithAutoLoginSettingsLock(ctx, id, func() error { return s.pauseAutomaticLoginForProvider(ctx, config, channel) }); err != nil {
						return config, time.Time{}, err
					}
					continue
				}
				if providerErr != nil {
					readinessErr = providerErr
					continue
				}
				if state.Status == "needs_action" && state.LastErrorCode == codeAutoLoginNoProvider {
					if err := s.WithAutoLoginSettingsLock(ctx, id, func() error {
						current, err := repo.GetAccountAutoLoginConfig(ctx, id)
						if err != nil || current.Revision != config.Revision || !current.Enabled {
							return wrapError(codeAutoLoginChanged, ErrAccountChanged, nil)
						}
						latest, err := repo.GetAccountAutoLoginState(ctx, id, channel)
						if err != nil {
							return err
						}
						state = latest
						if state.ConfigRevision != config.Revision || state.Status != "needs_action" || state.LastErrorCode != codeAutoLoginNoProvider {
							return nil
						}
						state.Status, state.LastErrorCode = "idle", ""
						return repo.SaveAccountAutoLoginState(ctx, state)
					}); err != nil {
						return config, time.Time{}, err
					}
					if state.Status == "needs_action" || state.ConfigRevision != config.Revision {
						continue
					}
				}
			}
			candidate = now
			if state.NextAttemptAt != nil && state.NextAttemptAt.After(candidate) {
				candidate = *state.NextAttemptAt
			}
			if interactive.After(candidate) {
				candidate = interactive
			}
		}
		if !candidate.IsZero() && (next.IsZero() || candidate.Before(next)) {
			next = candidate
		}
	}
	if next.IsZero() && readinessErr != nil {
		return config, next, readinessErr
	}
	return config, next, nil
}

func (s *Service) automaticInteractiveDeadline(id int64) time.Time {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	var deadline time.Time
	if flow, ok := s.accountAuthChallenges[id]; ok && flow.expires.After(s.now()) {
		deadline = flow.expires
	}
	if key, ok := s.accountFlows[id]; ok {
		if flow, ok := s.challenges[key]; ok && flow.expiresAt.After(s.now()) && flow.expiresAt.After(deadline) {
			deadline = flow.expiresAt
		}
	}
	return deadline
}
