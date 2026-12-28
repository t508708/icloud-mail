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
	return s.backgroundRenewalAllowed(ctx, id, domain.AutoLoginChannelICloudWeb)
}

func (s *Service) backgroundRenewalAllowed(ctx context.Context, id int64, channel string) (bool, error) {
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
	if webmailReceiveChannel(account, channel) {
		return true, nil
	}
	if active, err := s.activeLegacyCreationWorkRequired(ctx, id); err != nil {
		return false, err
	} else if active {
		return true, nil
	}
	// Web-only management accounts retain their configured renewal policy.
	if channel == domain.AutoLoginChannelAppleAccount && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
		native, err := s.nativeAccountSupersedesWebSession(ctx, id)
		if err != nil {
			return false, err
		}
		if !native && !s.isSilentOnDemandWebOnlyAccountByID(ctx, id) {
			return true, nil
		}
	}
	demand, err := s.accountChannelDemandedAt(ctx, id, channel)
	return demand != nil, err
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

func (s *Service) accountEligibleForBackgroundAccountRenewal(ctx context.Context, id int64) (bool, error) {
	return s.backgroundRenewalAllowed(ctx, id, domain.AutoLoginChannelAppleAccount)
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
	if !s.channelDemandPending(ctx, config, channel, state, nil) {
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
		active, err := s.activeLegacyCreationWorkRequired(ctx, id)
		if err != nil {
			return false, err
		}
		if !active {
			demandedAt, err := s.accountChannelDemandedAt(ctx, id, domain.AutoLoginChannelICloudWeb)
			return demandedAt != nil, err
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
			// A queued refresh can outlive its demand. Never run login recovery
			// from a timer when the management cookie expires.
			if eligible, _ := s.accountEligibleForBackgroundAccountRenewal(callCtx, accountID); !eligible {
				return
			}
			err, rejected, _ := s.keepAliveAccountSessionAttempt(callCtx, accountID, true, logger)
			if rejected {
				return
			}
			if err != nil && ctx.Err() == nil {
				logAccountRenewalError(logger, accountID, err)
			}
		}(id)
		return 0
	}
	startWebKeepAlive := func(id int64) (started bool, skip bool) {
		key, err := s.BackgroundEgressRoute(ctx, id)
		if err != nil {
			return false, true
		}
		select {
		case sem <- struct{}{}:
		default:
			return false, false
		}
		release, _ := netproxy.BackgroundEgress.TryStart(ctx, key, time.Now(), standbyHealJitter(accountRenewalGapMin, accountRenewalGapSpread), true)
		if release == nil {
			<-sem
			return false, false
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
			if err != nil && !errors.Is(err, ErrAccountChanged) && Code(err) != CodeAccountChanged && ctx.Err() == nil && logger != nil {
				logger.Warn("iCloud Web 会话保活暂未完成", "account_id", accountID, "operation", "icloud_web_session_keepalive", "error_code", Code(mapAppleError(err, false)))
			}
		}(id)
		return true, false
	}
	runWebKeepAlive := func() {
		if !hasWebKeepAliveRepo || ctx.Err() != nil || s.isPanicStopActive(ctx) {
			return
		}
		const batchSize = 64
		staleBefore := s.now().Add(-activeLegacyICloudWebKeepAliveBase)
		startCursor := webKeepAliveCursor
		wrapped := false
		for ctx.Err() == nil && !s.isPanicStopActive(ctx) {
			pageCursor := webKeepAliveCursor
			ids, err := webKeepAliveRepo.ListDueICloudWebKeepAliveIDs(ctx, staleBefore, batchSize, pageCursor)
			if err != nil {
				return
			}
			if len(ids) == 0 {
				if pageCursor == 0 || wrapped {
					webKeepAliveCursor = 0
					return
				}
				webKeepAliveCursor = 0
				wrapped = true
				continue
			}
			for _, id := range ids {
				if ctx.Err() != nil || s.isPanicStopActive(ctx) {
					return
				}
				if id <= webKeepAliveCursor {
					webKeepAliveCursor = 0
					return
				}
				if wrapped && id > startCursor {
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
				started, skip := startWebKeepAlive(id)
				if !started {
					if skip {
						webKeepAliveCursor = id
						continue
					}
					return
				}
				webKeepAliveCursor = id
			}
			if len(ids) < batchSize {
				if startCursor == 0 || wrapped {
					webKeepAliveCursor = 0
					return
				}
				webKeepAliveCursor = 0
				wrapped = true
			}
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
	manual := netproxy.ManualEgress(ctx)
	var (
		account    domain.Account
		generation uint64
		record     domain.AppleWebSession
		session    apple.Session
		appleCtx   context.Context
		skip       bool
	)
	// Phase 1: short operation-lock snapshot; release before network I/O so slow
	// Validate calls never starve concurrent 5s recovery/demand lock waiters.
	readErr := func() error {
		release, err := s.acquireOperation(ctx, id)
		if err != nil {
			return err
		}
		defer release()
		if !manual && s.isPanicStopActive(ctx) {
			skip = true
			return nil
		}
		acc, err := s.repo.GetAccount(ctx, id)
		if err != nil {
			return err
		}
		if !acc.Enabled || domain.NormalizeMailboxType(acc.MailboxType) != domain.MailboxTypeICloud {
			if manual {
				return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
			}
			skip = true
			return nil
		}
		if !manual {
			if eligible, eligErr := s.accountEligibleForBackgroundWebRenewal(ctx, id); eligErr != nil || !eligible {
				skip = true
				return eligErr
			}
		}
		if err := s.checkAntiBanGuard(ctx, acc, false); err != nil {
			return err
		}
		gen := s.automaticAuthGeneration(id)
		rec, sess, err := s.loadSession(ctx, id)
		if err != nil {
			if !manual && (errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrSessionExpired)) {
				skip = true
				return nil
			}
			return err
		}
		keepAliveInterval := s.effectiveICloudWebKeepAliveInterval(ctx, acc, rec.LastValidatedAt)
		if !manual && rec.LastValidatedAt != nil && rec.LastValidatedAt.After(s.now().Add(-keepAliveInterval)) {
			if HMEWebReady(rec, sess, s.now()) {
				s.markWebCapabilityReady(ctx, id, LocalCodePurposeICloudWeb, *rec.LastValidatedAt)
			}
			skip = true
			return nil
		}
		aCtx, err := s.accountProxyForAccount(ctx, acc)
		if err != nil {
			return err
		}
		account = acc
		generation = gen
		record = rec
		session = sess
		appleCtx = aCtx
		return nil
	}()
	if readErr != nil || skip {
		return readErr
	}
	// Phase 2: network validation completely outside operation/account locks.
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
	// Phase 3: short re-check under operation -> account lock order + database-level
	// atomic CAS writeback so concurrent ClearAccountAuth (which holds operation lock),
	// non-shared Webmail receives (under their own WebMail lock), or fresh logins can
	// never be clobbered, resurrected, or have their sync cursor rolled back.
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	_, hasAtomicSave := s.repo.(interface {
		SaveAppleWebSessionIfCurrent(context.Context, domain.Account, domain.AppleWebSession, domain.AppleWebSession) (domain.AppleWebSession, error)
	})
	persistErr := func() error {
		releaseCommit, err := s.acquireOperation(persistCtx, id)
		if err != nil {
			return err
		}
		defer releaseCommit()
		return s.locker.WithAccountLock(persistCtx, id, func() error {
			if s.automaticAuthGeneration(id) != generation {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			currentAccount, accErr := s.repo.GetAccount(persistCtx, id)
			if accErr != nil {
				return accErr
			}
			if !currentAccount.Enabled || !sameIdentity(identityOf(currentAccount), identityOf(account)) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			current, recErr := s.repo.GetAppleWebSession(persistCtx, id)
			if recErr != nil {
				if errors.Is(recErr, store.ErrNotFound) {
					return wrapError(CodeAccountChanged, ErrAccountChanged, recErr)
				}
				return recErr
			}
			if !sameAppleSessionCheckpoint(current, record) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			if expired {
				changed, expErr := s.expireWebSessionPreservingTrustIfCurrentBody(persistCtx, id, record)
				if expErr != nil {
					return expErr
				}
				if !changed {
					return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
				}
				return nil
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
			if hasAtomicSave {
				saved, err := s.saveWebSessionIfCurrent(persistCtx, currentAccount, record, validated)
				if err != nil {
					return err
				}
				if HMEWebReady(saved, validated, s.now()) {
					s.markWebCapabilityReady(persistCtx, id, LocalCodePurposeICloudWeb, validated.ValidatedAt)
				}
				s.syncAuthoritativeAutoLoginRegion(persistCtx, id, saved.Region)
				return nil
			}
			_, err := s.saveSession(persistCtx, id, validated)
			return err
		})
	}()
	if persistErr != nil {
		return persistErr
	}
	if expired {
		if !manual {
			if webmailReceiveChannel(account, domain.AutoLoginChannelICloudWeb) {
				notifyAutoLogin = true
			}
			if active, activeErr := s.activeLegacyCreationWorkRequired(persistCtx, id); activeErr == nil && active {
				_ = s.WithAutoLoginSettingsLock(persistCtx, id, func() error {
					if s.markAutomaticChannelDemandedOnExpiry(persistCtx, id, domain.AutoLoginChannelICloudWeb) {
						notifyAutoLogin = true
					}
					return nil
				})
			}
			return nil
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
	if err != nil || !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud || s.isAccountRiskFrozen(ctx, id) {
		return
	}
	isWebmail := webmailReceiveChannel(account, domain.AutoLoginChannelICloudWeb)
	activeLegacy, activeErr := s.activeLegacyCreationWorkRequired(ctx, id)
	if activeErr != nil || (!isWebmail && !activeLegacy) {
		return
	}
	if eligible, eligErr := s.accountEligibleForBackgroundWebRenewal(ctx, id); eligErr != nil || !eligible {
		return
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if err != nil {
		return
	}
	configEligible := s.standbyWebAutoHealEligible(ctx, account, config)
	if !configEligible && activeLegacy && config.Enabled && strings.TrimSpace(config.CredentialsCiphertext) != "" &&
		domain.NormalizeAutoLoginCodeSource(config.CodeSource) == domain.AutoLoginCodeSourceURL {
		configEligible = true
	}
	if !configEligible {
		return
	}
	now := s.now()
	channels := []string{domain.AutoLoginChannelICloudWeb}
	if activeLegacy {
		channels = []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb}
	}
	notifyAutoLogin := false
	needWebKeepAlive := false
	for _, channel := range channels {
		if ctx.Err() != nil {
			return
		}
		if pausedUntil, pauseErr := s.creationChannelPausedUntil(ctx, id, channel); pauseErr != nil || now.Before(pausedUntil) {
			continue
		}
		state, stateErr := repo.GetAccountAutoLoginState(ctx, id, channel)
		if stateErr != nil && !errors.Is(stateErr, store.ErrNotFound) {
			continue
		}
		if stateErr == nil && state.ConfigRevision == config.Revision && (isTerminalAutoLoginAction(state) || state.Status == "logging_in" ||
			state.Status == "waiting_code" || state.NextAttemptAt != nil && state.NextAttemptAt.After(now)) {
			continue
		}
		staleThreshold := standbyICloudWebKeepAliveInterval
		if channel == domain.AutoLoginChannelAppleAccount {
			staleThreshold = accountRootSessionLifetime
		} else if activeLegacy {
			staleThreshold = activeLegacyICloudWebKeepAliveBase
		}
		unauth, stale, last, checkErr := s.standbyWebChannelNeedsHeal(ctx, id, channel, staleThreshold)
		if checkErr != nil || ctx.Err() != nil {
			continue
		}
		if unauth {
			if activeLegacy {
				demanded := false
				_ = s.WithAutoLoginSettingsLock(ctx, id, func() error {
					demanded = s.markAutomaticChannelDemandedOnExpiry(ctx, id, channel)
					return nil
				})
				if demanded || (isWebmail && channel == domain.AutoLoginChannelICloudWeb) {
					notifyAutoLogin = true
				}
			} else {
				notifyAutoLogin = true
			}
			continue
		}
		if channel == domain.AutoLoginChannelICloudWeb {
			if activeLegacy {
				if stale {
					needWebKeepAlive = true
				}
			} else if last == nil || !now.Before(last.Add(s.effectiveStandbyWebRefreshInterval(ctx, id, channel, last))) {
				needWebKeepAlive = true
			}
		}
	}
	if notifyAutoLogin {
		s.NotifyAutomaticLogin(id)
	}
	if needWebKeepAlive {
		_ = s.keepAliveICloudWebSession(ctx, id, logger)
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
