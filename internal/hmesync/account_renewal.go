package hmesync

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type dueICloudWebKeepAliveRepository interface {
	ListDueICloudWebKeepAliveIDs(context.Context, time.Time, int, int64) ([]int64, error)
}

type standbyWebHealCandidateRepository interface {
	ListStandbyWebHealCandidateIDs(context.Context, time.Time, time.Time, int, int64) ([]int64, error)
}

const (
	accountRenewalMaxConcurrency = 2
	accountRenewalStartupMin     = 5 * time.Second
	accountRenewalStartupSpread  = 15 * time.Second
	accountRenewalGapMin         = 1500 * time.Millisecond
	accountRenewalGapSpread      = 2500 * time.Millisecond
	accountRenewalTickMin        = 25 * time.Second
	accountRenewalTickSpread     = 10*time.Second + time.Nanosecond
)

func accountRenewalTickDelay() time.Duration {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return accountRenewalTickMin + 5*time.Second
	}
	offset := time.Duration(binary.BigEndian.Uint64(random[:]) % uint64(accountRenewalTickSpread))
	return accountRenewalTickMin + offset
}

func standbyHealJitter(base, spread time.Duration) time.Duration {
	if spread <= 0 {
		return base
	}
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return base
	}
	offset := time.Duration(binary.BigEndian.Uint32(random[:])) % spread
	return base + offset
}

func (s *Service) accountEligibleForBackgroundWebRenewal(ctx context.Context, id int64) (bool, error) {
	if s.isPanicStopActive(ctx) {
		return false, nil
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return false, err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false, nil
	}
	if s.isAccountRiskFrozen(ctx, id) {
		return false, nil
	}
	receiveMode := domain.NormalizeReceiveMode(account.ReceiveMode)
	if receiveMode == domain.ReceiveModeWebmail {
		return true, nil
	}
	native, err := s.nativeAccountSupersedesWebSession(ctx, id)
	if err != nil {
		return false, err
	}
	if native || receiveMode == domain.ReceiveModeNative {
		return s.accountChannelDemanded(ctx, id)
	}
	return true, nil
}

func (s *Service) lastAppleAccountConfirmation(ctx context.Context, id int64) *time.Time {
	var rowValidated, refreshedAt, authenticatedAt *time.Time
	if repo, ok := s.repo.(accountSessionRepository); ok {
		if rec, err := repo.GetAppleAccountSession(ctx, id); err == nil && rec.Authenticated {
			rowValidated = rec.LastValidatedAt
		}
	}
	if managed, err := s.readAccountManagementSession(ctx, id); err == nil && managed != nil {
		if !managed.RefreshedAt.IsZero() {
			t := managed.RefreshedAt
			refreshedAt = &t
		}
		if !managed.AuthenticatedAt.IsZero() {
			t := managed.AuthenticatedAt
			authenticatedAt = &t
		}
	}
	return latestTimePtr(rowValidated, refreshedAt, authenticatedAt)
}

// accountEligibleForBackgroundAccountRenewal gates periodic background
// apple_account (idmsa.apple.com) refreshes. Under Native-First, an account
// that already holds a healthy native device session stops periodic background
// Web renewals unless an unsatisfied explicit demand is pending or the account
// explicitly uses Webmail.
func (s *Service) accountEligibleForBackgroundAccountRenewal(ctx context.Context, id int64) (bool, error) {
	eligible, err := s.accountEligibleForBackgroundWebRenewal(ctx, id)
	if err != nil || !eligible {
		return eligible, err
	}
	nativeHealthy, err := s.hasHealthyNativeSession(ctx, id)
	if err != nil {
		return false, err
	}
	if !nativeHealthy {
		if s.isSilentOnDemandWebOnlyAccountByID(ctx, id) {
			return false, nil
		}
		return true, nil
	}
	if account, accErr := s.repo.GetAccount(ctx, id); accErr == nil && domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeWebmail {
		return true, nil
	}
	lastConfirmed := s.lastAppleAccountConfirmation(ctx, id)
	if demandedAt, demErr := s.accountChannelDemandedAt(ctx, id, domain.AutoLoginChannelAppleAccount); demErr == nil && demandedAt != nil {
		if lastConfirmed == nil || demandedAt.After(*lastConfirmed) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) accountChannelDemandedAt(ctx context.Context, accountID int64, channel string) (*time.Time, error) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return nil, nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !config.Enabled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	state, err := repo.GetAccountAutoLoginState(ctx, accountID, channel)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if state.ConfigRevision != config.Revision {
		return nil, nil
	}
	return state.DemandedAt, nil
}

func (s *Service) icloudWebKeepAliveDue(ctx context.Context, id int64) (bool, error) {
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return false, err
	}
	row, err := s.repo.GetAppleWebSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !row.Authenticated {
		return false, nil
	}
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
		if nativeHealthy, nativeErr := s.hasHealthyNativeSession(ctx, id); nativeErr != nil {
			return false, nativeErr
		} else if nativeHealthy {
			demandedAt, demErr := s.accountChannelDemandedAt(ctx, id, domain.AutoLoginChannelICloudWeb)
			if demErr != nil {
				return false, demErr
			}
			return demandedAt != nil && (row.LastValidatedAt == nil || demandedAt.After(*row.LastValidatedAt)), nil
		}
	}
	keepAliveInterval := s.effectiveICloudWebKeepAliveInterval(ctx, account, row.LastValidatedAt)
	if row.LastValidatedAt != nil && row.LastValidatedAt.After(s.now().Add(-keepAliveInterval)) {
		return false, nil
	}
	return true, nil
}

// RunAccountSessionRenewal checks local deadlines; only due, enabled accounts
// make management requests. It never reads mail or creates an address.
func (s *Service) RunAccountSessionRenewal(ctx context.Context, logger *slog.Logger) {
	// Leave scheduling headroom around the four-minute renewal deadline with
	// randomized 25s-35s outer timer intervals to avoid mechanical polling.
	ticks := make(chan time.Time, 1)
	tickCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(accountRenewalTickDelay())
		defer timer.Stop()
		for {
			select {
			case <-tickCtx.Done():
				return
			case t := <-timer.C:
				select {
				case ticks <- t:
				default:
				}
				timer.Reset(accountRenewalTickDelay())
			}
		}
	}()
	defer func() {
		cancel()
		<-done
	}()
	s.runAccountSessionRenewal(ctx, logger, ticks)
}

func (s *Service) runAccountSessionRenewal(ctx context.Context, logger *slog.Logger, ticks <-chan time.Time) {
	repo, ok := s.repo.(interface {
		ListDueAppleAccountSessionIDs(context.Context, time.Time, int, int64) ([]int64, error)
	})
	if !ok {
		return
	}
	webKeepAliveRepo, hasWebKeepAliveRepo := s.repo.(dueICloudWebKeepAliveRepository)
	standbyHealRepo, hasStandbyHealRepo := s.repo.(standbyWebHealCandidateRepository)

	completed := make(chan int64, accountRenewalMaxConcurrency)
	webCompleted := make(chan int64, accountRenewalMaxConcurrency)
	standbyDone := make(chan struct{}, 1)
	sem := make(chan struct{}, accountRenewalMaxConcurrency)
	var workers sync.WaitGroup
	defer workers.Wait()
	active := make(map[int64]bool)
	webActive := make(map[int64]bool)
	type renewalCandidate struct {
		id    int64
		key   string
		dueAt time.Time
	}
	var pending []renewalCandidate
	var webKeepAliveCursor int64
	var standbyHealCursor int64
	standbyBusy := false
	nextStandbyHealAt := s.now().Add(standbyHealJitter(25*time.Second, 10*time.Second))
	projectionChannel := 0
	var projectionCursors [2]int64
	drainCompleted := func() {
		for {
			select {
			case id := <-completed:
				delete(active, id)
			case id := <-webCompleted:
				delete(webActive, id)
			case <-standbyDone:
				standbyBusy = false
				nextStandbyHealAt = s.now().Add(standbyHealJitter(25*time.Second, 10*time.Second))
			default:
				return
			}
		}
	}
	start := func(id int64, key string) time.Duration {
		select {
		case sem <- struct{}{}:
		default:
			return 250 * time.Millisecond
		}
		release, retry := netproxy.BackgroundEgress.TryStart(ctx, key, time.Now(), standbyHealJitter(accountRenewalGapMin, accountRenewalGapSpread), true)
		if release == nil {
			<-sem
			return retry
		}
		active[id] = true
		workers.Add(1)
		go func(accountID int64) {
			defer workers.Done()
			defer func() {
				if r := recover(); r != nil {
					if logger != nil {
						logger.Error("Apple Account 保活协程异常恢复", "account_id", accountID, "operation", "apple_account_session_keepalive", "panic", r)
					} else {
						slog.Error("account_renewal_worker_panic", "account_id", accountID, "channel", "apple_account", "panic", r)
					}
				}
			}()
			defer func() {
				select {
				case completed <- accountID:
				case <-ctx.Done():
				}
			}()
			defer func() { <-sem }()
			defer release()
			callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			err := s.keepAliveAccountSession(callCtx, accountID, true, logger)
			if err != nil && ctx.Err() == nil {
				logAccountRenewalError(logger, accountID, err)
			}
		}(id)
		return 0
	}
	startWebKeepAlive := func(id int64) bool {
		key, err := s.BackgroundEgressRoute(ctx, id)
		if err != nil {
			return false
		}
		select {
		case sem <- struct{}{}:
		default:
			return false
		}
		release, _ := netproxy.BackgroundEgress.TryStart(ctx, key, time.Now(), standbyHealJitter(accountRenewalGapMin, accountRenewalGapSpread), true)
		if release == nil {
			<-sem
			return false
		}
		webActive[id] = true
		workers.Add(1)
		go func(accountID int64) {
			defer workers.Done()
			defer func() {
				if r := recover(); r != nil {
					if logger != nil {
						logger.Error("iCloud Web 保活协程异常恢复", "account_id", accountID, "operation", "icloud_web_session_keepalive", "panic", r)
					} else {
						slog.Error("account_renewal_worker_panic", "account_id", accountID, "channel", "icloud_web", "panic", r)
					}
				}
			}()
			defer func() {
				select {
				case webCompleted <- accountID:
				case <-ctx.Done():
				}
			}()
			defer func() { <-sem }()
			defer release()
			callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			err := s.keepAliveICloudWebSession(callCtx, accountID, logger)
			if err != nil && ctx.Err() == nil && logger != nil {
				logger.Warn("iCloud Web 会话保活暂未完成", "account_id", accountID, "operation", "icloud_web_session_keepalive", "error_code", Code(mapAppleError(err, false)))
			}
		}(id)
		return true
	}
	runWebKeepAlive := func() {
		if !hasWebKeepAliveRepo || ctx.Err() != nil || s.isPanicStopActive(ctx) {
			return
		}
		const batchSize = 2
		staleBefore := s.now().Add(-standbyICloudWebKeepAliveInterval)
		ids, err := webKeepAliveRepo.ListDueICloudWebKeepAliveIDs(ctx, staleBefore, batchSize, webKeepAliveCursor)
		if err == nil && len(ids) == 0 && webKeepAliveCursor != 0 {
			webKeepAliveCursor = 0
			ids, err = webKeepAliveRepo.ListDueICloudWebKeepAliveIDs(ctx, staleBefore, batchSize, webKeepAliveCursor)
		}
		if err != nil || len(ids) == 0 {
			if err == nil {
				webKeepAliveCursor = 0
			}
			return
		}
		for _, id := range ids {
			if ctx.Err() != nil || s.isPanicStopActive(ctx) {
				return
			}
			if webActive[id] {
				webKeepAliveCursor = id
				continue
			}
			eligible, eligErr := s.accountEligibleForBackgroundWebRenewal(ctx, id)
			if eligErr != nil || !eligible {
				webKeepAliveCursor = id
				continue
			}
			due, dueErr := s.icloudWebKeepAliveDue(ctx, id)
			if dueErr != nil || !due {
				webKeepAliveCursor = id
				continue
			}
			if !startWebKeepAlive(id) {
				return
			}
			webKeepAliveCursor = id
		}
		if len(ids) < batchSize {
			webKeepAliveCursor = 0
		}
	}
	runStandbyHeal := func() {
		if !hasStandbyHealRepo || standbyBusy || ctx.Err() != nil || !s.hasAutomaticLoginCipher() || s.isPanicStopActive(ctx) {
			return
		}
		now := s.now()
		if now.Before(nextStandbyHealAt) {
			return
		}
		const batchSize = 2
		staleBefore := now.Add(-standbyICloudWebKeepAliveInterval)
		ids, err := standbyHealRepo.ListStandbyWebHealCandidateIDs(ctx, now, staleBefore, batchSize, standbyHealCursor)
		if err == nil && len(ids) == 0 && standbyHealCursor != 0 {
			standbyHealCursor = 0
			ids, err = standbyHealRepo.ListStandbyWebHealCandidateIDs(ctx, now, staleBefore, batchSize, standbyHealCursor)
		}
		if err != nil {
			if ctx.Err() == nil && logger != nil {
				logger.Warn("读取网页冷备自愈候选暂未完成", "operation", "standby_web_heal_list")
			}
			nextStandbyHealAt = now.Add(time.Minute)
			return
		}
		if len(ids) == 0 {
			standbyHealCursor = 0
			nextStandbyHealAt = now.Add(standbyHealJitter(45*time.Second, 15*time.Second))
			return
		}
		standbyHealCursor = ids[len(ids)-1]
		if len(ids) < batchSize {
			standbyHealCursor = 0
		}
		standbyBusy = true
		batch := append([]int64(nil), ids...)
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() {
				select {
				case standbyDone <- struct{}{}:
				case <-ctx.Done():
				}
			}()
			for idx, id := range batch {
				if ctx.Err() != nil {
					return
				}
				if idx > 0 {
					wait := standbyHealJitter(20*time.Second, 10*time.Second)
					if err := s.waitAutomaticLogin(ctx, wait); err != nil {
						return
					}
				}
				callCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				s.healStandbyWebAccount(callCtx, id, logger)
				cancel()
			}
		}()
	}
	refresh := func(initial bool) {
		drainCompleted()
		if recoverRepo, ok := s.repo.(interface {
			RecoverStaleAutoLoginStates(context.Context, time.Time) (int64, error)
		}); ok {
			cutoff := s.now().Add(-15 * time.Minute)
			if initial {
				cutoff = s.bootAt
				if cutoff.IsZero() {
					cutoff = s.now().Add(-15 * time.Minute)
				}
			}
			if recovered, recErr := recoverRepo.RecoverStaleAutoLoginStates(ctx, cutoff); recErr != nil {
				if ctx.Err() == nil && logger != nil {
					logger.Warn("恢复过期自动登录状态暂未完成", "operation", "recover_stale_auto_login_states")
				}
			} else if recovered > 0 && logger != nil {
				logger.Info("已自动恢复僵尸自动登录状态", "operation", "recover_stale_auto_login_states", "recovered", recovered, "initial", initial)
			}
		}
		if s.isPanicStopActive(ctx) {
			return
		}
		channels := [...]string{LocalCodePurposeAccountWeb, LocalCodePurposeICloudWeb}
		_, projectionErr := s.backfillAppleSessionProjections(ctx, channels[projectionChannel], 32, &projectionCursors[projectionChannel])
		projectionChannel = (projectionChannel + 1) % len(channels)
		if projectionErr != nil && ctx.Err() == nil && logger != nil {
			logger.Warn("Apple 会话续期信息补录暂未完成", "operation", "apple_session_projection_backfill")
		}
		const pageSize = 128
		var candidates []renewalCandidate
		asOf := s.now()
		for cursor := int64(0); ctx.Err() == nil; {
			ids, err := repo.ListDueAppleAccountSessionIDs(ctx, asOf, pageSize, cursor)
			if err != nil {
				if ctx.Err() == nil && logger != nil {
					logger.Warn("读取 Apple Account 续期计划暂未完成", "operation", "apple_account_session_renew_list")
				}
				break
			}
			for _, id := range ids {
				if active[id] || webActive[id] {
					continue
				}
				eligible, err := s.accountEligibleForBackgroundAccountRenewal(ctx, id)
				if err != nil {
					logAccountRenewalError(logger, id, err)
					continue
				}
				if !eligible {
					continue
				}
				key, err := s.BackgroundEgressRoute(ctx, id)
				if err != nil {
					logAccountRenewalError(logger, id, err)
					continue
				}
				deadline := asOf
				var row domain.AppleWebSession
				if acctRepo, ok := s.repo.(accountSessionRepository); ok {
					row, _ = acctRepo.GetAppleAccountSession(ctx, id)
				}
				if row.NextRefreshAt == nil {
					row, _ = s.repo.GetAppleWebSession(ctx, id)
				}
				if row.NextRefreshAt != nil {
					deadline = *row.NextRefreshAt
				}
				candidates = append(candidates, renewalCandidate{id: id, key: key, dueAt: deadline})
			}
			if len(ids) < pageSize || ids[len(ids)-1] <= cursor {
				break
			}
			cursor = ids[len(ids)-1]
		}
		sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].dueAt.Before(candidates[j].dueAt) })
		pending = candidates
		if !initial {
			runStandbyHeal()
		}
	}
	dispatch := func() time.Duration {
		if len(pending) == 0 || ctx.Err() != nil || s.isPanicStopActive(ctx) {
			return 0
		}
		remaining := pending[:0]
		var next time.Duration
		for _, item := range pending {
			if active[item.id] {
				continue
			}
			if retry := start(item.id, item.key); retry > 0 {
				remaining = append(remaining, item)
				if next == 0 || retry < next {
					next = retry
				}
			}
		}
		pending = remaining
		return next
	}
	if err := s.waitBackgroundSleep(ctx, standbyHealJitter(accountRenewalStartupMin, accountRenewalStartupSpread)); err != nil {
		return
	}
	refresh(true)
	for ctx.Err() == nil {
		var retryC <-chan time.Time
		var retryTimer *time.Timer
		if retry := dispatch(); retry > 0 {
			retryTimer = time.NewTimer(retry)
			retryC = retryTimer.C
		}
		select {
		case <-ctx.Done():
		case <-ticks:
			refresh(false)
			runWebKeepAlive()
		case <-retryC:
		case id := <-completed:
			delete(active, id)
		case id := <-webCompleted:
			delete(webActive, id)
		case <-standbyDone:
			standbyBusy = false
			nextStandbyHealAt = s.now().Add(standbyHealJitter(25*time.Second, 10*time.Second))
		}
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}
}

// ICloudWebSessionReady checks login freshness independently of service entitlement.
func ICloudWebSessionReady(row domain.AppleWebSession, session apple.Session, now time.Time) bool {
	if !row.Authenticated || session.HSAChallengeRequired || session.WebVerification != nil || strings.TrimSpace(session.DSID) == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(row.RefreshState)) {
	case "revoked", "rejected", "refresh_rejected":
		return false
	}
	usable, validAuth := false, false
	for _, cookie := range session.Cookies {
		if cookie.Name == "" || cookie.Value == "" {
			continue
		}
		token := strings.EqualFold(cookie.Name, "X-APPLE-WEBAUTH-TOKEN")
		host := strings.TrimPrefix(strings.ToLower(cookie.Domain), ".")
		auth := (token || strings.EqualFold(cookie.Name, "X-APPLE-WEBAUTH-USER")) &&
			(host == "icloud.com" || strings.HasSuffix(host, ".icloud.com") || host == "icloud.com.cn" || strings.HasSuffix(host, ".icloud.com.cn"))
		if !cookie.Expires.IsZero() && !cookie.Expires.After(now) {
			if auth {
				return false
			}
			continue
		}
		usable = true
		validAuth = validAuth || auth && token && !cookie.Expires.IsZero()
	}
	last := latestTimePtr(row.LastValidatedAt, &session.ValidatedAt)
	return usable && (validAuth || last != nil && !last.After(now) && now.Before(last.Add(72*time.Hour)))
}

func HMEWebReady(row domain.AppleWebSession, session apple.Session, now time.Time) bool {
	return session.HideMyEmailActive && strings.TrimSpace(session.PremiumMailSettingsURL) != "" && ICloudWebSessionReady(row, session, now)
}

func (s *Service) keepAliveICloudWebSession(ctx context.Context, id int64, logger *slog.Logger) error {
	ctx, finish, flowErr := s.beginRuntimeFlow(ctx, id)
	if flowErr != nil {
		return flowErr
	}
	defer finish()
	notifyAutoLogin := false
	defer func() {
		if notifyAutoLogin {
			s.NotifyAutomaticLogin(id)
		}
	}()
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	manual := netproxy.ManualEgress(ctx)
	if !manual && s.isPanicStopActive(ctx) {
		return nil
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		if manual {
			return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
		}
		return nil
	}
	if !manual {
		if eligible, eligErr := s.accountEligibleForBackgroundWebRenewal(ctx, id); eligErr != nil || !eligible {
			return eligErr
		}
		if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
			if nativeHealthy, nativeErr := s.hasHealthyNativeSession(ctx, id); nativeErr != nil {
				return nativeErr
			} else if nativeHealthy {
				if due, dueErr := s.icloudWebKeepAliveDue(ctx, id); dueErr != nil || !due {
					return dueErr
				}
			}
		}
	}
	if err := s.checkAntiBanGuard(ctx, account, false); err != nil {
		return err
	}
	generation := s.automaticAuthGeneration(id)
	record, session, err := s.loadSession(ctx, id)
	if err != nil {
		if !manual && (errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrSessionExpired)) {
			return nil
		}
		return err
	}
	keepAliveInterval := s.effectiveICloudWebKeepAliveInterval(ctx, account, record.LastValidatedAt)
	if !manual && record.LastValidatedAt != nil && record.LastValidatedAt.After(s.now().Add(-keepAliveInterval)) {
		if HMEWebReady(record, session, s.now()) {
			s.markWebCapabilityReady(ctx, id, LocalCodePurposeICloudWeb, *record.LastValidatedAt)
		}
		return nil
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return err
	}
	original := session
	var validated apple.Session
	var valErr error
	if strings.TrimSpace(original.DSID) == "" {
		valErr = wrapError(CodeSessionExpired, ErrSessionExpired, nil)
	} else {
		validated, valErr = s.client.Validate(appleCtx, session)
	}
	expired := strings.TrimSpace(original.DSID) == "" || explicitWebFailure(valErr, apple.ErrInvalidSession)
	if valErr != nil && !expired {
		if risk, ok := classifyAutoLoginRiskError(valErr); ok {
			s.recordAntiBanRisk(ctx, account, string(session.Region), risk)
		}
		return mapAppleError(valErr, false)
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	persistErr := s.locker.WithAccountLock(persistCtx, id, func() error {
		if s.automaticAuthGeneration(id) != generation {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		currentAccount, accErr := s.repo.GetAccount(persistCtx, id)
		if accErr != nil {
			return accErr
		}
		if !sameIdentity(identityOf(currentAccount), identityOf(account)) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		current, recErr := s.repo.GetAppleWebSession(persistCtx, id)
		if recErr != nil {
			return wrapError(CodeAccountChanged, ErrAccountChanged, recErr)
		}
		if !sameAppleSessionCheckpoint(current, record) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		if expired {
			return s.expireWebSessionPreservingTrust(persistCtx, id)
		}
		if !sameEmail(validated.AppleID, original.AppleID) {
			return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		if err := validateSessionDSID(original.DSID, validated); err != nil {
			return err
		}
		now := s.now().UTC()
		normalizeSession(&validated, record.AppleID, original.Region, now)
		validated.ValidatedAt = now
		_, err := s.saveSession(persistCtx, id, validated)
		return err
	})
	if persistErr != nil {
		return persistErr
	}
	if expired {
		if repo, ok := s.repo.(automaticLoginRepository); ok && !manual {
			if eligible, eligErr := s.accountEligibleForBackgroundWebRenewal(persistCtx, id); eligErr == nil && eligible {
				if cfg, cfgErr := repo.GetAccountAutoLoginConfig(persistCtx, id); cfgErr == nil && s.standbyWebAutoHealEligible(persistCtx, account, cfg) {
					s.markAutomaticChannelDemandedOnExpiry(persistCtx, id, domain.AutoLoginChannelICloudWeb)
					notifyAutoLogin = true
				}
			}
		}
		return wrapError(CodeSessionExpired, ErrSessionExpired, valErr)
	}
	if logger != nil {
		logger.Info("iCloud Web 会话探活已续期", "account_id", id, "operation", "icloud_web_session_keepalive")
	}
	return nil
}

func (s *Service) healStandbyWebAccount(ctx context.Context, id int64, logger *slog.Logger) {
	if s.fgAuthActive.Load() > 0 || s.isPanicStopActive(ctx) {
		return
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil || !account.Enabled || s.isAccountRiskFrozen(ctx, id) {
		return
	}
	if eligible, eligErr := s.accountEligibleForBackgroundWebRenewal(ctx, id); eligErr != nil || !eligible {
		return
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if err != nil || !s.standbyWebAutoHealEligible(ctx, account, config) {
		return
	}
	now := s.now()
	nativeHealthy, _ := s.hasHealthyNativeSession(ctx, id)
	silentOnDemandWebOnly := !nativeHealthy && s.isSilentOnDemandWebOnlyAccount(ctx, account, config)
	needDemand := make([]string, 0, 2)
	for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		if ctx.Err() != nil {
			return
		}
		if channel == domain.AutoLoginChannelAppleAccount && silentOnDemandWebOnly {
			continue
		}
		state, stateErr := repo.GetAccountAutoLoginState(ctx, id, channel)
		if stateErr != nil && !errors.Is(stateErr, store.ErrNotFound) {
			continue
		}
		if stateErr == nil && state.ConfigRevision == config.Revision {
			if isTerminalAutoLoginAction(state) || state.Status == "logging_in" || state.Status == "waiting_code" {
				continue
			}
			if state.NextAttemptAt != nil && state.NextAttemptAt.After(now) {
				continue
			}
		}
		unauth, _, lastConfirmed, checkErr := s.standbyWebChannelNeedsHeal(ctx, id, channel, standbyICloudWebKeepAliveInterval)
		if checkErr != nil {
			continue
		}
		if nativeHealthy && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
			demanded, demErr := s.automaticChannelDemanded(ctx, config, channel)
			if demErr != nil || !demanded {
				continue
			}
			if !unauth {
				if channel == domain.AutoLoginChannelICloudWeb {
					_ = s.keepAliveICloudWebSession(ctx, id, logger)
				} else {
					_ = s.keepAliveAccountSession(ctx, id, false, logger)
				}
				continue
			}
			needDemand = append(needDemand, channel)
			continue
		}
		threshold := s.effectiveStandbyWebRefreshInterval(ctx, id, channel, lastConfirmed)
		stale := lastConfirmed == nil || !now.Before(lastConfirmed.Add(threshold))
		if !unauth {
			if channel == domain.AutoLoginChannelICloudWeb {
				if stale {
					_ = s.keepAliveICloudWebSession(ctx, id, logger)
				}
			} else if stale {
				_ = s.keepAliveAccountSession(ctx, id, false, logger)
			} else if lastConfirmed != nil {
				s.markWebCapabilityReady(ctx, id, LocalCodePurposeAccountWeb, *lastConfirmed)
			}
			continue
		}
		needDemand = append(needDemand, channel)
	}
	if len(needDemand) == 0 {
		return
	}
	woke := false
	_ = s.WithAutoLoginSettingsLock(ctx, id, func() error {
		current, cfgErr := repo.GetAccountAutoLoginConfig(ctx, id)
		if cfgErr != nil || !current.Enabled || current.Revision != config.Revision {
			return cfgErr
		}
		for _, ch := range needDemand {
			if s.saveAutomaticChannelDemand(ctx, current, ch, false) {
				woke = true
			}
		}
		return nil
	})
	if woke {
		s.NotifyAutomaticLogin(id)
		if logger != nil {
			logger.Info("已触发网页冷备通道静默自愈", "account_id", id, "operation", "standby_web_heal", "channels", needDemand)
		}
	}
}

func logAccountRenewalError(logger *slog.Logger, id int64, err error) {
	if logger == nil {
		return
	}
	code := Code(mapAppleError(err, false))
	if errors.Is(err, apple.ErrInvalidSession) {
		code = CodeAccountSessionExpired
	}
	attrs := []any{"account_id", id, "operation", "apple_account_session_renew", "error_code", code}
	var upstream *apple.Error
	if errors.As(err, &upstream) {
		attrs = append(attrs, "http_status", upstream.StatusCode, "upstream_operation", upstream.Op, "service_code", upstream.ServiceCode)
	}
	logger.Warn("Apple Account 会话续期暂未完成", attrs...)
}
