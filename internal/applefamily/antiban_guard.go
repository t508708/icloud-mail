package applefamily

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

var (
	ErrAntiBanPanicStop          = errors.New("ANTIBAN_PANIC_STOP")
	ErrAccountRiskFrozen         = errors.New("ACCOUNT_RISK_FROZEN")
	ErrDedicatedProxyRequired    = errors.New("DEDICATED_PROXY_REQUIRED")
	ErrFamilyRiskObserveCooldown = errors.New("FAMILY_RISK_OBSERVE_COOLDOWN")
)

type retryAfterSentinelError struct {
	sentinel   error
	retryAfter time.Duration
}

func wrapRetryAfterSentinel(sentinel error, retryAfter time.Duration) error {
	if retryAfter < 0 {
		retryAfter = 0
	}
	return &retryAfterSentinelError{
		sentinel:   sentinel,
		retryAfter: retryAfter,
	}
}

func (e *retryAfterSentinelError) Error() string {
	if e == nil || e.sentinel == nil {
		return ""
	}
	return e.sentinel.Error()
}

func (e *retryAfterSentinelError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.sentinel
}

func (e *retryAfterSentinelError) RetryAfter() time.Duration {
	if e == nil || e.retryAfter < 0 {
		return 0
	}
	return e.retryAfter
}

func (e *retryAfterSentinelError) RetryAfterDuration() time.Duration {
	return e.RetryAfter()
}

func reprovisionRetryAfter(timestamps []time.Time, limit int, window time.Duration, now time.Time) time.Duration {
	if limit <= 0 || window <= 0 || len(timestamps) < limit {
		return 0
	}
	sorted := slices.Clone(timestamps)
	slices.SortFunc(sorted, func(a, b time.Time) int {
		switch {
		case a.Before(b):
			return -1
		case a.After(b):
			return 1
		default:
			return 0
		}
	})
	idx := len(sorted) - limit
	remaining := sorted[idx].Add(window).Sub(now)
	if remaining < 0 {
		return 0
	}
	return remaining
}

const (
	antiBanPolicyCacheTTL             = 3 * time.Second
	antiBanAccountSilence             = 72 * time.Hour
	antiBanFamilyObserveCooldownDur   = 6 * time.Hour
	antiBanPaceMaxJitterMs            = 250
	antiBanPaceLegacyThresholdMs      = 1500
	defaultEgressCrossAccountPaceMs   = 4000
	defaultEgressCrossAccountJitterMs = 2500
	maxTrackedEgressPaceEntries       = 2048
	maxConcurrentSensitiveOpEventLog  = 16

	egressPersistDebounce        = 300 * time.Millisecond
	egressPersistMaxDirtyKeys    = 4096
	egressPersistMaxObservedKeys = 8192
	egressPersistMaxConcurrency  = 4
	egressPersistWriteTimeout    = 3 * time.Second
	egressPersistIdleExitTimeout = 2 * time.Second

	diagUnsupportedDeviceHTTP = "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE"
	diagUnsupportedDeviceErr  = "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE"
)

// FamilyRiskObservation 描述某家庭成员触发冻结/锁定风控后，同家庭组关联账号的观察冷却状态。
type FamilyRiskObservation struct {
	TriggerAccountID  int64     `json:"trigger_account_id"`
	FamilyID          string    `json:"family_id,omitempty"`
	MemberAccountIDs  []int64   `json:"member_account_ids,omitempty"`
	TriggerState      string    `json:"trigger_state"`
	ReasonCode        string    `json:"reason_code"`
	EgressFingerprint string    `json:"egress_fingerprint"`
	Region            string    `json:"region,omitempty"`
	ObserveUntil      time.Time `json:"observe_until"`
	RecordedAt        time.Time `json:"recorded_at"`
}

// FamilyRiskCooldownObserver 在家庭组成员触发冻结/锁定风控时接收同组观察冷却事件。
type FamilyRiskCooldownObserver func(ctx context.Context, obs FamilyRiskObservation)

type familyRiskPeerRepository interface {
	ListFamilyGroupAccountIDs(ctx context.Context, accountID int64) (familyID string, memberAccountIDs []int64, err error)
}

type familyObservationReplayRepository interface {
	ListLatestFamilyObservationEvents(ctx context.Context, since time.Time) ([]domain.AccountAntiBanEvent, error)
}

type antiBanEventWriter interface {
	RecordAccountAntiBanEvent(ctx context.Context, event domain.AccountAntiBanEvent) error
}

type egressPaceRecord struct {
	at        time.Time
	accountID int64
}

type pendingEgressPersist struct {
	key           string
	seq           uint64
	stateJSON     string
	openUntil     *time.Time
	trippedByRisk bool
	affectedCount int
	shouldDelete  bool
	updatedAt     time.Time
	dueAt         time.Time
}

type egressPersistObserved struct {
	openUntil     *time.Time
	trippedByRisk bool
	shouldDelete  bool
}

type egressBreakerPersister struct {
	mu             sync.Mutex
	dirty          map[string]pendingEgressPersist
	lastObserved   map[string]egressPersistObserved
	signalCh       chan struct{}
	stopCh         chan struct{}
	doneCh         chan struct{}
	running        bool
	stopped        bool
	debounce       time.Duration
	idleExit       time.Duration
	maxConcurrency int
	maxDirtyKeys   int
}

func newEgressBreakerPersister() *egressBreakerPersister {
	return &egressBreakerPersister{
		dirty:          make(map[string]pendingEgressPersist),
		lastObserved:   make(map[string]egressPersistObserved),
		signalCh:       make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
		debounce:       egressPersistDebounce,
		idleExit:       egressPersistIdleExitTimeout,
		maxConcurrency: egressPersistMaxConcurrency,
		maxDirtyKeys:   egressPersistMaxDirtyKeys,
	}
}

func openUntilTransitioned(prev, next *time.Time) bool {
	switch {
	case prev == nil && next == nil:
		return false
	case prev == nil && next != nil:
		return true
	case prev != nil && next == nil:
		return true
	default:
		return next.After(*prev)
	}
}

func (p *egressBreakerPersister) debounceDurationLocked() time.Duration {
	if p.debounce > 0 {
		return p.debounce
	}
	return egressPersistDebounce
}

func (p *egressBreakerPersister) idleExitDurationLocked() time.Duration {
	if p.idleExit > 0 {
		return p.idleExit
	}
	return egressPersistIdleExitTimeout
}

func (p *egressBreakerPersister) maxConcurrencyLocked() int {
	if p.maxConcurrency > 0 {
		return p.maxConcurrency
	}
	return egressPersistMaxConcurrency
}

func (p *egressBreakerPersister) maxDirtyKeysLocked() int {
	if p.maxDirtyKeys > 0 {
		return p.maxDirtyKeys
	}
	return egressPersistMaxDirtyKeys
}

func (p *egressBreakerPersister) evictDirtyOverflowLocked() {
	limit := p.maxDirtyKeysLocked()
	if len(p.dirty) < limit {
		return
	}
	// 优先淘汰非熔断/非删除的最早同态计数项，确保关键状态跃迁不丢失且内存有界。
	var dropKey string
	var dropDue time.Time
	var fallbackKey string
	var fallbackDue time.Time
	for k, v := range p.dirty {
		if fallbackKey == "" || v.dueAt.Before(fallbackDue) {
			fallbackKey = k
			fallbackDue = v.dueAt
		}
		if !v.shouldDelete && v.openUntil == nil && !v.trippedByRisk {
			if dropKey == "" || v.dueAt.Before(dropDue) {
				dropKey = k
				dropDue = v.dueAt
			}
		}
	}
	if dropKey != "" {
		delete(p.dirty, dropKey)
		return
	}
	if fallbackKey != "" {
		delete(p.dirty, fallbackKey)
	}
}

func (p *egressBreakerPersister) pruneObservedLocked() {
	limit := max(p.maxDirtyKeysLocked()*2, egressPersistMaxObservedKeys)
	if len(p.lastObserved) <= limit {
		return
	}
	for k := range p.lastObserved {
		if _, inDirty := p.dirty[k]; !inDirty {
			delete(p.lastObserved, k)
			if len(p.lastObserved) <= limit {
				return
			}
		}
	}
}

func (p *egressBreakerPersister) enqueue(item pendingEgressPersist, startFlusher func()) {
	realNow := time.Now()
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	if existing, exists := p.dirty[item.key]; exists && item.seq < existing.seq {
		p.mu.Unlock()
		return
	}
	prev, seen := p.lastObserved[item.key]
	transition := !seen ||
		item.shouldDelete ||
		prev.shouldDelete != item.shouldDelete ||
		prev.trippedByRisk != item.trippedByRisk ||
		openUntilTransitioned(prev.openUntil, item.openUntil)

	if transition {
		item.dueAt = realNow
	} else {
		item.dueAt = realNow.Add(p.debounceDurationLocked())
	}
	if existing, exists := p.dirty[item.key]; exists && existing.dueAt.Before(item.dueAt) {
		item.dueAt = existing.dueAt
	}
	if _, exists := p.dirty[item.key]; !exists {
		p.evictDirtyOverflowLocked()
	}
	p.dirty[item.key] = item
	p.lastObserved[item.key] = egressPersistObserved{
		openUntil:     item.openUntil,
		trippedByRisk: item.trippedByRisk,
		shouldDelete:  item.shouldDelete,
	}
	p.pruneObservedLocked()

	needStart := !p.running
	if needStart {
		p.running = true
		p.doneCh = make(chan struct{})
	}
	p.mu.Unlock()

	if needStart {
		go startFlusher()
	}
	select {
	case p.signalCh <- struct{}{}:
	default:
	}
}

func (p *egressBreakerPersister) nextWork(now time.Time) (batch []pendingEgressPersist, nextDue time.Time, stopped bool, idleExit time.Duration, maxConc int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	maxConc = p.maxConcurrencyLocked()
	idleExit = p.idleExitDurationLocked()
	stopped = p.stopped
	for k, item := range p.dirty {
		if !item.dueAt.After(now) {
			batch = append(batch, item)
			delete(p.dirty, k)
		} else if nextDue.IsZero() || item.dueAt.Before(nextDue) {
			nextDue = item.dueAt
		}
	}
	return batch, nextDue, stopped, idleExit, maxConc
}

func (p *egressBreakerPersister) tryExitIdle() (chan struct{}, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.dirty) > 0 && !p.stopped {
		return nil, false
	}
	done := p.doneCh
	p.doneCh = nil
	p.running = false
	return done, true
}

func (p *egressBreakerPersister) drainAllAndStopRunning() (remaining []pendingEgressPersist, maxConc int, done chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	maxConc = p.maxConcurrencyLocked()
	if len(p.dirty) > 0 {
		remaining = make([]pendingEgressPersist, 0, len(p.dirty))
		for k, item := range p.dirty {
			remaining = append(remaining, item)
			delete(p.dirty, k)
		}
	}
	done = p.doneCh
	p.doneCh = nil
	p.running = false
	return remaining, maxConc, done
}

func (p *egressBreakerPersister) stopAndWait() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if !p.stopped {
		p.stopped = true
		close(p.stopCh)
	}
	done := p.doneCh
	running := p.running
	p.mu.Unlock()
	if running && done != nil {
		<-done
	}
}

type AntiBanOverview struct {
	frozenLabels             map[int64]frozenAccountLabel
	Policy                   domain.AntiBanPolicy      `json:"policy"`
	ActiveBreakers           []EgressSnapshot          `json:"active_breakers"`
	FrozenAccounts           []domain.AccountRiskState `json:"frozen_accounts"`
	DirectSharedAccountCount int                       `json:"direct_shared_account_count"`
	Protections              map[string]bool           `json:"protections"`
	RiskGraph                domain.AntiBanRiskGraph   `json:"risk_graph"`
	TLSProfile               string                    `json:"tls_profile"`
}

func (o AntiBanOverview) FrozenAccountLabel(id int64) (email, name string) {
	label := o.frozenLabels[id]
	return label.Email, label.Name
}

type antiBanRepository interface {
	GetAntiBanPolicy(context.Context) (domain.AntiBanPolicy, error)
	SaveAntiBanPolicy(context.Context, domain.AntiBanPolicy, string) error
	GetAccountRiskState(context.Context, int64) (domain.AccountRiskState, error)
	UpsertAccountRiskState(context.Context, domain.AccountRiskState) error
	ClearAccountRiskState(context.Context, int64) error
	ListFrozenAccountRiskStates(context.Context, time.Time) ([]domain.AccountRiskState, error)
}

type antiBanDirectCountRepository interface {
	CountDirectSharedAccounts(context.Context) (int, error)
}

type egressBreakerStateRepository interface {
	SaveEgressBreakerState(ctx context.Context, state domain.EgressBreakerPersistedState) error
	DeleteEgressBreakerState(ctx context.Context, egressKey string) error
	ListEgressBreakerStates(ctx context.Context) ([]domain.EgressBreakerPersistedState, error)
}

type antiBanEventRepository interface {
	antiBanEventWriter
	CountAccountAntiBanEventsSince(ctx context.Context, accountID int64, kind string, since time.Time) (int, error)
	ListAccountAntiBanEventsSince(ctx context.Context, kind string, since time.Time) ([]domain.AccountAntiBanEvent, error)
}

type antiBanGuardState struct {
	backgroundWG             sync.WaitGroup
	backgroundStopped        bool
	graphCache               antiBanReadCache[antiBanGraphSnapshot]
	overviewCache            antiBanReadCache[AntiBanOverview]
	policyVersion            uint64
	mu                       sync.Mutex
	policyCached             bool
	policy                   domain.AntiBanPolicy
	policyLoadedAt           time.Time
	lastSensitiveOp          map[int64]time.Time
	lastEgressSensitiveOp    map[string]egressPaceRecord
	egressPaceConfigured     bool
	egressPaceBaseMs         int
	egressPaceMaxJitterMs    int
	randIntn                 func(int) int
	proxyTimezoneResolver    func(context.Context, int64) string
	familyGroupResolver      func(context.Context, int64) (string, []int64, error)
	familyRiskObserver       FamilyRiskCooldownObserver
	accountRiskWake          func(int64)
	familyObservationMu      sync.Mutex
	familyObservations       map[int64]FamilyRiskObservation
	familyObserveRestored    bool
	familyObserveDur         time.Duration
	breakerPersistBound      bool
	breakerRestored          bool
	unsupportedDeviceCleaned bool
	lockedReconciled         bool
	onAccountLocked          func(int64)
	breakerPersister         *egressBreakerPersister
	sensitiveOpEventSem      chan struct{}
	reprovisionBound         bool
	reprovisionMu            sync.Mutex
	reprovisionInFlight      map[int64][]time.Time
	reprovisionFallbackLog   map[int64][]time.Time
	proxyGeoEndpoints        []string
	proxyGeoFetcher          proxyGeoFetcher
	proxyDNSFetcher          proxyGeoFetcher
	proxyGeoGen              map[int64]uint64
	proxyGeoInFlight         map[int64]uint64
}

func (s *Service) clock() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) isServiceClosed() bool {
	if s == nil {
		return true
	}
	s.lifecycle.RLock()
	closed := s.closed
	s.lifecycle.RUnlock()
	return closed
}

// Register before launching: Close drains these tasks after releasing the
// lifecycle write lock, so APS responses may still acquire lifecycle permits.
func (s *Service) startGuardTask(fn func()) bool {
	s.antiBan.mu.Lock()
	defer s.antiBan.mu.Unlock()
	if s.antiBan.backgroundStopped {
		return false
	}
	s.antiBan.backgroundWG.Add(1)
	go func() {
		defer s.antiBan.backgroundWG.Done()
		fn()
	}()
	return true
}

func (s *Service) stopEgressBreakerPersister() {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	s.antiBan.backgroundStopped = true
	p := s.antiBan.breakerPersister
	s.antiBan.mu.Unlock()
	s.antiBan.backgroundWG.Wait()
	p.stopAndWait()
}

func (s *Service) attachEgressBreakerPersistence() {
	if s == nil || s.breaker == nil || s.repo == nil {
		return
	}
	repo, ok := s.repo.(egressBreakerStateRepository)
	if !ok {
		return
	}
	s.antiBan.mu.Lock()
	if s.antiBan.breakerPersistBound {
		s.antiBan.mu.Unlock()
		return
	}
	s.antiBan.breakerPersistBound = true
	if s.antiBan.breakerPersister == nil {
		s.antiBan.breakerPersister = newEgressBreakerPersister()
	}
	persister := s.antiBan.breakerPersister
	s.antiBan.mu.Unlock()

	breaker := s.breaker
	breaker.persistMu.Lock()
	breaker.persister = persister
	breaker.persistMu.Unlock()
	writeItem := func(item pendingEgressPersist) {
		breaker.persistMu.RLock()
		defer breaker.persistMu.RUnlock()
		if !breaker.isLatestPersistSequence(item.key, item.seq) {
			return
		}
		writeCtx, cancel := context.WithTimeout(context.Background(), egressPersistWriteTimeout)
		defer cancel()
		if item.shouldDelete {
			if err := repo.DeleteEgressBreakerState(writeCtx, item.key); err != nil {
				slog.WarnContext(writeCtx, "egress_breaker_state_delete_failed",
					slog.String("egress_key", item.key),
					slog.String("error", err.Error()))
				return
			}
			persister.mu.Lock()
			if _, stillDirty := persister.dirty[item.key]; !stillDirty {
				if obs, ok := persister.lastObserved[item.key]; ok && obs.shouldDelete {
					delete(persister.lastObserved, item.key)
				}
			}
			persister.mu.Unlock()
			return
		}
		if err := repo.SaveEgressBreakerState(writeCtx, domain.EgressBreakerPersistedState{
			EgressKey:            item.key,
			StateJSON:            item.stateJSON,
			OpenUntil:            item.openUntil,
			TrippedByRisk:        item.trippedByRisk,
			AffectedAccountCount: item.affectedCount,
			UpdatedAt:            item.updatedAt,
		}); err != nil {
			slog.WarnContext(writeCtx, "egress_breaker_state_save_failed",
				slog.String("egress_key", item.key),
				slog.String("error", err.Error()))
		}
	}

	flushBatch := func(batch []pendingEgressPersist, maxConc int) {
		if len(batch) == 0 {
			return
		}
		if len(batch) == 1 || maxConc <= 1 {
			for _, item := range batch {
				writeItem(item)
			}
			return
		}
		workers := min(len(batch), maxConc)
		jobs := make(chan pendingEgressPersist, len(batch))
		for _, item := range batch {
			jobs <- item
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				for item := range jobs {
					writeItem(item)
				}
			}()
		}
		wg.Wait()
	}

	runFlusher := func() {
		var exitDone chan struct{}
		defer func() {
			if exitDone != nil {
				close(exitDone)
				return
			}
			persister.mu.Lock()
			done := persister.doneCh
			persister.doneCh = nil
			persister.running = false
			persister.mu.Unlock()
			if done != nil {
				close(done)
			}
		}()

		var timer *time.Timer
		stopTimer := func() {
			if timer == nil {
				return
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		defer stopTimer()

		for {
			batch, nextDue, stopped, idleExit, maxConc := persister.nextWork(time.Now())
			if len(batch) > 0 {
				flushBatch(batch, maxConc)
				continue
			}

			if stopped {
				remaining, conc, done := persister.drainAllAndStopRunning()
				flushBatch(remaining, conc)
				exitDone = done
				return
			}

			var waitDur time.Duration
			isIdleWait := false
			if !nextDue.IsZero() {
				waitDur = time.Until(nextDue)
				if waitDur <= 0 {
					continue
				}
			} else {
				if s.isServiceClosed() {
					if done, ok := persister.tryExitIdle(); ok {
						exitDone = done
						return
					}
					continue
				}
				isIdleWait = true
				waitDur = idleExit
			}

			if timer == nil {
				timer = time.NewTimer(waitDur)
			} else {
				stopTimer()
				timer.Reset(waitDur)
			}

			select {
			case <-persister.signalCh:
			case <-persister.stopCh:
				// 退出前尽力把已入队的最新状态刷净一次，不丢失最终一致状态。
				remaining, conc, done := persister.drainAllAndStopRunning()
				flushBatch(remaining, conc)
				exitDone = done
				return
			case <-timer.C:
				if isIdleWait {
					if done, ok := persister.tryExitIdle(); ok {
						exitDone = done
						return
					}
				}
			}
		}
	}

	breaker.SetOnSequencedStateChange(func(_ context.Context, key string, seq uint64, stateJSON string, openUntil *time.Time, trippedByRisk bool, affectedCount int) {
		breaker.persistMu.RLock()
		defer breaker.persistMu.RUnlock()
		if !breaker.isLatestPersistSequence(key, seq) {
			return
		}
		var openCopy *time.Time
		if openUntil != nil && !openUntil.IsZero() {
			t := openUntil.UTC()
			openCopy = &t
		}
		updatedAt := s.clock()
		shouldDelete := isEmptyPersistedEgressState(stateJSON, openCopy, trippedByRisk, affectedCount)

		persister.enqueue(pendingEgressPersist{
			key:           key,
			seq:           seq,
			stateJSON:     stateJSON,
			openUntil:     openCopy,
			trippedByRisk: trippedByRisk,
			affectedCount: affectedCount,
			shouldDelete:  shouldDelete,
			updatedAt:     updatedAt,
		}, runFlusher)
	})
}

func isEmptyPersistedEgressState(stateJSON string, openUntil *time.Time, trippedByRisk bool, affectedCount int) bool {
	if openUntil != nil && !openUntil.IsZero() {
		return false
	}
	if trippedByRisk || affectedCount > 0 {
		return false
	}
	if strings.TrimSpace(stateJSON) == "" {
		return true
	}
	var st PersistedEgressState
	if err := json.Unmarshal([]byte(stateJSON), &st); err != nil {
		return false
	}
	return st.OpenUntil == nil && st.SharedRateUntil == nil && !st.TrippedByRisk &&
		len(st.Failures) == 0 && len(st.RiskEvents) == 0 && len(st.RateEvents) == 0
}

const breakerRiskRetention = 7 * 24 * time.Hour

func (s *Service) cleanupOrphanBreakers(ctx context.Context, now time.Time) {
	repo, ok := s.repo.(interface {
		DeleteOrphanAccountEgressBreakerStates(context.Context, time.Time, time.Duration) (int64, error)
	})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, egressPersistWriteTimeout)
	defer cancel()
	if count, err := repo.DeleteOrphanAccountEgressBreakerStates(ctx, now, breakerRiskRetention); err != nil {
		slog.WarnContext(ctx, "egress_breaker_orphan_cleanup_failed")
	} else if count > 0 {
		s.invalidateAntiBanReads()
	}
}

// RestoreEgressBreakerStates 从持久化存储恢复活跃出口熔断态与级联窗口，并确保变更写回回调已绑定。
func (s *Service) RestoreEgressBreakerStates(ctx context.Context) (int, error) {
	if s == nil || s.repo == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.clearLegacyUnsupportedDeviceRiskStatesOnce(ctx)
	now := s.clock()
	s.cleanupOrphanBreakers(ctx, now)
	familyErr := s.restoreFamilyRiskObservations(ctx)
	if s.breaker == nil {
		return 0, familyErr
	}
	s.attachEgressBreakerPersistence()
	repo, ok := s.repo.(egressBreakerStateRepository)
	if !ok {
		return 0, familyErr
	}
	rows, err := repo.ListEgressBreakerStates(ctx)
	if err != nil {
		slog.WarnContext(ctx, "egress_breaker_state_restore_failed", slog.String("error", err.Error()))
		return 0, errors.Join(err, familyErr)
	}
	records := make([]EgressPersistedRecord, 0, len(rows))
	for _, row := range rows {
		if row.OpenUntil != nil && !row.OpenUntil.After(now) ||
			row.OpenUntil == nil && !row.UpdatedAt.IsZero() && !row.UpdatedAt.After(now.Add(-breakerRiskRetention)) {
			continue
		}
		records = append(records, EgressPersistedRecord{
			EgressKey:     row.EgressKey,
			StateJSON:     row.StateJSON,
			OpenUntil:     row.OpenUntil,
			TrippedByRisk: row.TrippedByRisk,
			AffectedCount: row.AffectedAccountCount,
		})
	}
	restored := s.breaker.RestorePersistedStates(records)
	s.antiBan.mu.Lock()
	s.antiBan.breakerRestored = true
	s.antiBan.mu.Unlock()
	return restored, familyErr
}

func (s *Service) attachReprovisionPersistence() {
	if s == nil || s.headers == nil {
		return
	}
	remote, ok := s.headers.(*RemoteAnisetteHeaders)
	if !ok || remote == nil {
		return
	}
	s.antiBan.mu.Lock()
	if s.antiBan.reprovisionBound {
		s.antiBan.mu.Unlock()
		return
	}
	s.antiBan.reprovisionBound = true
	s.antiBan.mu.Unlock()

	pruneTimes := func(items []time.Time, cutoff time.Time) []time.Time {
		if len(items) == 0 {
			return nil
		}
		kept := items[:0]
		for _, ts := range items {
			if !ts.Before(cutoff) {
				kept = append(kept, ts)
			}
		}
		if len(kept) == 0 {
			return nil
		}
		return kept
	}

	remote.SetReprovisionLimiter(anisetteReprovisionLimiterFunc(func(ctx context.Context, accountID int64, deviceKey, reason string, now time.Time) error {
		policy := s.AntiBanPolicy(ctx)
		limit := policy.ReprovisionDailyLimit
		if limit <= 0 {
			limit = domain.DefaultAntiBanPolicy().ReprovisionDailyLimit
		}
		if accountID > 0 {
			if repo, ok := s.repo.(antiBanEventRepository); ok {
				s.antiBan.reprovisionMu.Lock()
				defer s.antiBan.reprovisionMu.Unlock()
				windowStart := now.Add(-defaultAnisetteReprovisionWindow)
				if s.antiBan.reprovisionInFlight != nil {
					if pruned := pruneTimes(s.antiBan.reprovisionInFlight[accountID], windowStart); len(pruned) > 0 {
						s.antiBan.reprovisionInFlight[accountID] = pruned
					} else {
						delete(s.antiBan.reprovisionInFlight, accountID)
					}
				}
				if s.antiBan.reprovisionFallbackLog != nil {
					if pruned := pruneTimes(s.antiBan.reprovisionFallbackLog[accountID], windowStart); len(pruned) > 0 {
						s.antiBan.reprovisionFallbackLog[accountID] = pruned
					} else {
						delete(s.antiBan.reprovisionFallbackLog, accountID)
					}
				}
				dbCount, err := repo.CountAccountAntiBanEventsSince(ctx, accountID, domain.AntiBanEventKindReprovision, windowStart)
				if err != nil {
					slog.ErrorContext(ctx, "antiban_reprovision_count_failed_fail_closed",
						slog.Int64("account_id", accountID),
						slog.String("reason", reason),
						slog.String("error", err.Error()))
					return wrapRetryAfterSentinel(ErrAnisetteReprovisionRateLimited, 0)
				}
				inFlight := s.antiBan.reprovisionInFlight[accountID]
				fallbackLog := s.antiBan.reprovisionFallbackLog[accountID]
				totalCount := dbCount + len(inFlight) + len(fallbackLog)
				if totalCount >= limit {
					retryAfter := defaultAnisetteReprovisionWindow
					times := make([]time.Time, 0, totalCount)
					times = append(times, inFlight...)
					times = append(times, fallbackLog...)
					if events, listErr := repo.ListAccountAntiBanEventsSince(ctx, domain.AntiBanEventKindReprovision, windowStart); listErr == nil {
						for _, ev := range events {
							if ev.AccountID == accountID && !ev.CreatedAt.Before(windowStart) {
								times = append(times, ev.CreatedAt)
							}
						}
					}
					if len(times) >= limit {
						retryAfter = reprovisionRetryAfter(times, limit, defaultAnisetteReprovisionWindow, now)
						if retryAfter <= 0 {
							retryAfter = time.Second
						}
					}
					return wrapRetryAfterSentinel(ErrAnisetteReprovisionRateLimited, retryAfter)
				}
				// 原子预留本次配额槽位，防止并发 reprovision 同时通过计数检查穿透日限流。
				if s.antiBan.reprovisionInFlight == nil {
					s.antiBan.reprovisionInFlight = make(map[int64][]time.Time)
				}
				s.antiBan.reprovisionInFlight[accountID] = append(s.antiBan.reprovisionInFlight[accountID], now)
				return nil
			}
		}
		return remote.allowReprovisionMemory(accountID, deviceKey, limit, defaultAnisetteReprovisionWindow, now)
	}))

	remote.SetReprovisionObserver(anisetteReprovisionObserverFunc(func(ctx context.Context, event AnisetteReprovisionEvent) {
		if !event.Allowed || event.AccountID <= 0 {
			return
		}
		repo, ok := s.repo.(antiBanEventRepository)
		if !ok {
			return
		}
		detail := ""
		if event.Err != nil {
			detail = event.Err.Error()
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		recordErr := repo.RecordAccountAntiBanEvent(writeCtx, domain.AccountAntiBanEvent{
			AccountID: event.AccountID,
			Kind:      domain.AntiBanEventKindReprovision,
			Reason:    event.Reason,
			Detail:    detail,
			EgressKey: event.Endpoint,
			CreatedAt: event.At,
		})
		if recordErr != nil {
			slog.WarnContext(writeCtx, "antiban_reprovision_event_record_failed",
				slog.Int64("account_id", event.AccountID),
				slog.String("error", recordErr.Error()))
		}
		// 消费一条内存预留槽位；若数据库落库失败则保留时间戳到 fallback 计数直至窗口过期，避免失败绕过限流。
		s.antiBan.reprovisionMu.Lock()
		if slots := s.antiBan.reprovisionInFlight[event.AccountID]; len(slots) > 1 {
			s.antiBan.reprovisionInFlight[event.AccountID] = slots[1:]
		} else {
			delete(s.antiBan.reprovisionInFlight, event.AccountID)
		}
		if recordErr != nil {
			ts := event.At
			if ts.IsZero() {
				ts = s.clock()
			}
			if s.antiBan.reprovisionFallbackLog == nil {
				s.antiBan.reprovisionFallbackLog = make(map[int64][]time.Time)
			}
			s.antiBan.reprovisionFallbackLog[event.AccountID] = append(s.antiBan.reprovisionFallbackLog[event.AccountID], ts)
		}
		s.antiBan.reprovisionMu.Unlock()
	}))
}

type unsupportedDeviceRiskCleaner interface {
	ClearUnsupportedDeviceRiskStates(context.Context) (int64, error)
}

func (s *Service) clearLegacyUnsupportedDeviceRiskStatesOnce(ctx context.Context) {
	if s == nil || s.repo == nil {
		return
	}
	cleaner, ok := s.repo.(unsupportedDeviceRiskCleaner)
	if !ok {
		return
	}
	s.antiBan.mu.Lock()
	if s.antiBan.unsupportedDeviceCleaned {
		s.antiBan.mu.Unlock()
		return
	}
	s.antiBan.unsupportedDeviceCleaned = true
	s.antiBan.mu.Unlock()

	cleanCtx := ctx
	if cleanCtx == nil {
		cleanCtx = context.Background()
	}
	cleanCtx, cancel := context.WithTimeout(cleanCtx, 3*time.Second)
	defer cancel()
	cleared, err := cleaner.ClearUnsupportedDeviceRiskStates(cleanCtx)
	if err != nil {
		s.antiBan.mu.Lock()
		s.antiBan.unsupportedDeviceCleaned = false
		s.antiBan.mu.Unlock()
		slog.WarnContext(cleanCtx, "antiban_clear_unsupported_device_risk_states_failed",
			slog.String("error", err.Error()))
		return
	}
	if cleared > 0 {
		s.invalidateAntiBanReads()
		slog.InfoContext(cleanCtx, "antiban_cleared_legacy_unsupported_device_risk_states",
			slog.Int64("cleared_count", cleared))
	}
}

func (s *Service) SetAccountLockedHook(hook func(int64)) {
	s.antiBan.mu.Lock()
	defer s.antiBan.mu.Unlock()
	s.antiBan.onAccountLocked = hook
}

func (s *Service) evictLockedAccount(id int64) {
	worker := s.detachAPSWorker(id, true)
	s.removeChallenge(id)
	s.cancelMemberAdds(id)
	s.antiBan.mu.Lock()
	hook := s.antiBan.onAccountLocked
	s.antiBan.mu.Unlock()
	// The reporting goroutine may itself own the APS worker or an account lock.
	if hook != nil {
		s.startGuardTask(func() { hook(id) })
	}
	if worker != nil {
		s.startGuardTask(func() { s.waitAPSWorkerStopped(worker) })
	}
}

func (s *Service) ReconcileLockedAccounts(ctx context.Context) error {
	return s.reconcileLockedAccountSessionsOnce(ctx)
}

func (s *Service) reconcileLockedAccountSessionsOnce(ctx context.Context) error {
	repo, ok := s.repo.(interface {
		ReconcileLockedAccountSessions(context.Context) ([]int64, error)
	})
	if !ok {
		return nil
	}
	s.antiBan.mu.Lock()
	if s.antiBan.lockedReconciled {
		s.antiBan.mu.Unlock()
		return nil
	}
	s.antiBan.lockedReconciled = true
	s.antiBan.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	ids, err := repo.ReconcileLockedAccountSessions(ctx)
	for _, id := range ids {
		s.evictLockedAccount(id)
	}
	if err != nil {
		s.antiBan.mu.Lock()
		s.antiBan.lockedReconciled = false
		s.antiBan.mu.Unlock()
	}
	return err
}

func (s *Service) ensureAntiBanPersistenceWired(ctx context.Context) {
	if s == nil {
		return
	}
	s.attachEgressBreakerPersistence()
	s.attachReprovisionPersistence()
	s.clearLegacyUnsupportedDeviceRiskStatesOnce(ctx)
	if err := s.reconcileLockedAccountSessionsOnce(ctx); err != nil {
		slog.WarnContext(ctx, "locked account reconciliation failed", "error", err)
	}

	s.antiBan.mu.Lock()
	alreadyRestored := s.antiBan.breakerRestored
	s.antiBan.mu.Unlock()
	if !alreadyRestored && s.breaker != nil && s.repo != nil {
		if _, ok := s.repo.(egressBreakerStateRepository); ok {
			restoreCtx := ctx
			if restoreCtx == nil {
				restoreCtx = context.Background()
			}
			restoreCtx, cancel := context.WithTimeout(restoreCtx, 3*time.Second)
			defer cancel()
			_, _ = s.RestoreEgressBreakerStates(restoreCtx)
		}
	}
}

func (s *Service) syncBreakerRiskPolicy(policy domain.AntiBanPolicy) {
	if s == nil || s.breaker == nil {
		return
	}
	policy = policy.Normalize()
	s.breaker.ConfigureRiskPolicy(
		policy.EgressCascadeThreshold,
		time.Duration(policy.EgressCascadeWindowSec)*time.Second,
		time.Duration(policy.EgressCooldownSec)*time.Second,
	)
}

func failClosedAntiBanPolicy() domain.AntiBanPolicy {
	p := domain.DefaultAntiBanPolicy()
	p.PanicStop = true
	p.RequireDedicatedProxy = true
	p.BlockCrossRegionSensitive = true
	p.BlockDatacenterSensitive = true
	return p.Normalize()
}

func (s *Service) AntiBanPolicy(ctx context.Context) domain.AntiBanPolicy {
	if s == nil {
		return domain.DefaultAntiBanPolicy()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.clock()
	s.antiBan.mu.Lock()
	if s.antiBan.policyCached && now.Sub(s.antiBan.policyLoadedAt) < antiBanPolicyCacheTTL {
		cached := s.antiBan.policy
		s.antiBan.mu.Unlock()
		return cached
	}
	hadCached := s.antiBan.policyCached
	version := s.antiBan.policyVersion
	cachedPolicy := s.antiBan.policy
	s.antiBan.mu.Unlock()

	policy := domain.DefaultAntiBanPolicy()
	if repo, ok := s.repo.(antiBanRepository); ok {
		loaded, err := repo.GetAntiBanPolicy(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "antiban policy load failed", slog.String("error", err.Error()))
			if !hadCached {
				// 首次加载防封策略遇 DB 失败必须 fail-closed，且绝不缓存 3s，确保 DB 恢复后立即生效。
				return failClosedAntiBanPolicy()
			}
			// 已有历史缓存时继续沿用旧缓存，不延长 policyLoadedAt，以便 DB 恢复后第一时间刷新。
			return cachedPolicy
		}
		policy = loaded.Normalize()
	}

	s.antiBan.mu.Lock()
	if s.antiBan.policyVersion != version {
		current := s.antiBan.policy
		s.antiBan.mu.Unlock()
		return current
	}
	s.antiBan.policy = policy
	s.antiBan.policyCached = true
	s.antiBan.policyLoadedAt = now
	s.antiBan.mu.Unlock()
	s.syncBreakerRiskPolicy(policy)
	return policy
}

func (s *Service) UpdateAntiBanPolicy(ctx context.Context, policy domain.AntiBanPolicy, actor string) (domain.AntiBanPolicy, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := policy.Normalize()
	if s == nil {
		return normalized, nil
	}
	if repo, ok := s.repo.(antiBanRepository); ok {
		if err := repo.SaveAntiBanPolicy(ctx, normalized, actor); err != nil {
			return domain.AntiBanPolicy{}, err
		}
	}
	s.antiBan.mu.Lock()
	s.antiBan.policyVersion++
	s.antiBan.policy = normalized
	s.antiBan.policyCached = true
	s.antiBan.policyLoadedAt = s.clock()
	s.antiBan.mu.Unlock()
	s.syncBreakerRiskPolicy(normalized)
	s.invalidateAntiBanReads()

	if normalized.PanicStop {
		s.CancelAllAPSWorkers()
		slog.ErrorContext(ctx, "antiban panic stop enabled",
			slog.String("actor", actor),
			slog.String("reason", normalized.PanicStopReason))
	} else {
		slog.InfoContext(ctx, "antiban policy updated",
			slog.String("actor", actor),
			slog.Bool("require_dedicated_proxy", normalized.RequireDedicatedProxy),
			slog.Int("egress_cascade_threshold", normalized.EgressCascadeThreshold),
			slog.Int("egress_cascade_window_sec", normalized.EgressCascadeWindowSec),
			slog.Int("egress_cooldown_sec", normalized.EgressCooldownSec),
			slog.Int("sensitive_op_min_spacing_ms", normalized.SensitiveOpMinSpacingMs))
	}
	return normalized, nil
}

func (s *Service) IsPanicStopActive(ctx context.Context) bool {
	return s.AntiBanPolicy(ctx).PanicStop
}

func (s *Service) IsAccountLocked(ctx context.Context, id int64) bool {
	state, err := s.AccountRiskState(ctx, id)
	return err != nil || state.State == domain.RiskStateFrozenLocked
}

func (s *Service) RecordAccountLocked(ctx context.Context, id int64, err error) {
	if !isAccountLockError(err) {
		return
	}
	account, getErr := s.repo.GetAccount(ctx, id)
	if getErr != nil {
		account = domain.Account{ID: id}
	}
	s.RecordAccountRiskOutcome(ctx, account, "", err)
}

func (s *Service) IsAccountRiskFrozen(ctx context.Context, accountID int64) bool {
	state, err := s.AccountRiskState(ctx, accountID)
	if err != nil {
		slog.ErrorContext(ctx, "antiban risk state lookup failed", "account_id", accountID, "error", err)
		return true
	}
	if state.State == domain.RiskStateFrozenUnsupportedDevice {
		return false
	}
	return state.IsFrozen(s.clock())
}

func (s *Service) AccountRiskState(ctx context.Context, accountID int64) (domain.AccountRiskState, error) {
	if s == nil || accountID <= 0 {
		return domain.AccountRiskState{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if repo, ok := s.repo.(antiBanRepository); ok {
		return repo.GetAccountRiskState(ctx, accountID)
	}
	return domain.AccountRiskState{}, nil
}

type accountRiskPausedError struct {
	resumeAt time.Time
	locked   bool
}

func (e accountRiskPausedError) Error() string                  { return ErrAccountRiskFrozen.Error() }
func (e accountRiskPausedError) Unwrap() error                  { return ErrAccountRiskFrozen }
func (e accountRiskPausedError) AccountRiskResumeAt() time.Time { return e.resumeAt }
func (e accountRiskPausedError) IsAccountLocked() bool          { return e.locked }

func (s *Service) accountRiskPause(ctx context.Context, id int64) error {
	state, err := s.AccountRiskState(ctx, id)
	if err != nil {
		return errors.Join(ErrAccountRiskFrozen, err)
	}
	if state.State == domain.RiskStateFrozenUnsupportedDevice {
		return nil
	}
	if state.IsFrozen(s.clock()) {
		return accountRiskPausedError{
			resumeAt: store.AccountRiskResumeAt(state),
			locked:   state.State == domain.RiskStateFrozenLocked,
		}
	}
	return nil
}

func (s *Service) IsAccountEgressOpen(account domain.Account) bool {
	if s == nil || s.breaker == nil {
		return false
	}
	identity, err := s.egressIdentityForAccount(account)
	if err != nil {
		return false
	}
	identity.AccountID = account.ID
	return s.breaker.IsOpen(identity)
}

// EgressBreakerRouteState returns the shared egress breaker state ("open",
// "half_open", or "closed") and retry-after hint for a canonical egress key
// ("direct" or "egress:<sha256>").
func (s *Service) EgressBreakerRouteState(egressKey string) (string, time.Duration) {
	if s == nil || s.breaker == nil {
		return "closed", 0
	}
	return s.breaker.RouteState(egressKey)
}

func (s *Service) accountHasAuthoritativeRegionBinding(ctx context.Context, accountID int64) bool {
	if s == nil || accountID <= 0 {
		return false
	}
	lookupCtx := ctx
	if lookupCtx == nil {
		lookupCtx = context.Background()
	}
	// Strip transient form/call-site region hints so first-time onboarding checks
	// only persisted authoritative account region/country bindings.
	lookupCtx = context.WithValue(lookupCtx, nativeRegionContextKey{}, "")
	region := s.resolveAccountNativeRegion(lookupCtx, accountID)
	if domain.NormalizeAuthoritativeRegion(region) != "" || strings.TrimSpace(region) != "" {
		return true
	}
	return strings.TrimSpace(s.resolveAccountCountryCode(lookupCtx, accountID, region)) != ""
}

func (s *Service) CheckAntiBanGuard(ctx context.Context, account domain.Account, writeOp bool) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.ensureAntiBanPersistenceWired(ctx)
	policy := s.AntiBanPolicy(ctx)
	// 紧急止损期间读侧同样受控：任何对 Apple 的出站访问（含只读探测）都应被阻断。
	if policy.PanicStop {
		return ErrAntiBanPanicStop
	}
	if err := s.accountRiskPause(ctx, account.ID); err != nil {
		return err
	}
	if !netproxy.ManualEgress(ctx) && s.IsAccountEgressOpen(account) {
		return ErrEgressOpen
	}
	if writeOp && policy.RequireDedicatedProxy {
		if account.Proxy == nil || !account.Proxy.Enabled || strings.TrimSpace(account.Proxy.EndpointCiphertext) == "" {
			return ErrDedicatedProxyRequired
		}
		if s.cipher != nil {
			proxyCfg, err := s.accountProxy(account)
			if err != nil {
				return err
			}
			if strings.TrimSpace(proxyCfg.Endpoint) == "" {
				return ErrDedicatedProxyRequired
			}
		}
	}
	if writeOp && account.ID > 0 && (policy.BlockCrossRegionSensitive || policy.BlockDatacenterSensitive) {
		if _, hasGeoRepo := s.repo.(proxyEgressProfileRepository); hasGeoRepo {
			profile, ok := s.getCurrentProxyEgressProfileForAccount(ctx, account)
			if !ok {
				// 敏感写操作在 GeoIP 画像未就绪（未探测、探测失败、代理切换后旧画像已失效或直连无画像）时 fail-closed。
				if policy.BlockCrossRegionSensitive {
					return errors.Join(ErrProxyGeoNotReady, ErrCrossRegionSensitiveBlocked)
				}
				return errors.Join(ErrProxyGeoNotReady, ErrDatacenterSensitiveBlocked)
			}
			if policy.BlockCrossRegionSensitive {
				exitCC := strings.TrimSpace(profile.CountryCode)
				switch {
				case exitCC == "" || profile.MatchStatus == domain.GeoMatchStatusRegionMismatch:
					return ErrCrossRegionSensitiveBlocked
				case profile.MatchStatus == domain.GeoMatchStatusUnknown:
					// 新账号尚未建立任何权威区域绑定且代理探测已拿到合法非空国家码时，放行首次登录/初始化以建立区域绑定；
					// 若账号已有权威区域绑定但画像仍为 unknown，仍 fail-closed 拦截。
					if s.accountHasAuthoritativeRegionBinding(ctx, account.ID) {
						return ErrCrossRegionSensitiveBlocked
					}
				}
			}
			if policy.BlockDatacenterSensitive {
				asOrg := strings.TrimSpace(profile.ASOrg)
				switch profile.IPType {
				case domain.ProxyIPTypeDatacenter, "":
					return ErrDatacenterSensitiveBlocked
				case domain.ProxyIPTypeUnknown:
					// 仅当画像已成功探测到非空 ASOrg 且未命中机房关键词黑名单时放行，
					// 避免仅有纯机房 ASN（如 AS16509）而缺少 ASOrg 时绕过机房拦截。
					if asOrg == "" || classifyProxyIPType(asOrg, "", "") == domain.ProxyIPTypeDatacenter {
						return ErrDatacenterSensitiveBlocked
					}
				}
			}
		}
	}
	if deferred := netproxy.BackgroundManagementDeferred(ctx); deferred != nil {
		proxy, err := s.accountProxy(account)
		if err != nil {
			return err
		}
		key, err := netproxy.EgressRouteKey(proxy)
		if err != nil {
			return err
		}
		if release, _ := netproxy.BackgroundEgress.TryStart(ctx, key, time.Now(), time.Second, false); release == nil {
			return deferred
		}
	}
	return nil
}

// ConfigureSensitiveOpEgressPace 配置同出口指纹跨账号敏感操作的错峰基础间隔与最大抖动。
// 传 base <= 0 恢复默认值（4000ms + 0..2500ms）；maxJitter < 0 恢复默认抖动。
func (s *Service) ConfigureSensitiveOpEgressPace(base, maxJitter time.Duration) {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	if base <= 0 {
		s.antiBan.egressPaceConfigured = false
		s.antiBan.egressPaceBaseMs = 0
		s.antiBan.egressPaceMaxJitterMs = 0
	} else {
		s.antiBan.egressPaceConfigured = true
		s.antiBan.egressPaceBaseMs = int(base / time.Millisecond)
		if maxJitter < 0 {
			s.antiBan.egressPaceMaxJitterMs = defaultEgressCrossAccountJitterMs
		} else {
			s.antiBan.egressPaceMaxJitterMs = int(maxJitter / time.Millisecond)
		}
	}
	s.antiBan.mu.Unlock()
}

// SetFamilyRiskCooldownObserver 注册家庭成员触发冻结/锁定风控时的同组观察冷却回调。
func (s *Service) SetFamilyRiskCooldownObserver(fn FamilyRiskCooldownObserver) {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	s.antiBan.familyRiskObserver = fn
	s.antiBan.mu.Unlock()
}

// SetFamilyGroupResolver 注册可选的账号家庭组成员查找器，用于将风控事件传播为同组观察冷却。
func (s *Service) SetFamilyGroupResolver(fn func(context.Context, int64) (string, []int64, error)) {
	if s == nil {
		return
	}
	s.antiBan.mu.Lock()
	s.antiBan.familyGroupResolver = fn
	s.antiBan.mu.Unlock()
}

// FamilyRiskObservationForAccount 查询指定账号当前是否处于同家庭组风控关联观察冷却期。
func (s *Service) FamilyRiskObservationForAccount(accountID int64) (FamilyRiskObservation, bool) {
	if s == nil || accountID <= 0 {
		return FamilyRiskObservation{}, false
	}
	now := s.clock()
	s.antiBan.familyObservationMu.Lock()
	defer s.antiBan.familyObservationMu.Unlock()
	obs, ok := s.antiBan.familyObservations[accountID]
	if !ok {
		return FamilyRiskObservation{}, false
	}
	if !obs.ObserveUntil.IsZero() && !now.Before(obs.ObserveUntil) {
		delete(s.antiBan.familyObservations, accountID)
		return FamilyRiskObservation{}, false
	}
	obs.MemberAccountIDs = slices.Clone(obs.MemberAccountIDs)
	return obs, true
}

type familyObservationReason struct {
	FamilyID         string    `json:"family_id"`
	TriggerAccountID int64     `json:"trigger_account_id"`
	ReasonCode       string    `json:"reason_code"`
	ObserveUntil     time.Time `json:"observe_until"`
}

func (s *Service) restoreFamilyRiskObservations(ctx context.Context) error {
	s.antiBan.familyObservationMu.Lock()
	defer s.antiBan.familyObservationMu.Unlock()
	if s.antiBan.familyObserveRestored {
		return nil
	}
	now := s.clock()
	since := now.Add(-24 * time.Hour)
	var events []domain.AccountAntiBanEvent
	if repo, ok := s.repo.(familyObservationReplayRepository); ok {
		var err error
		events, err = repo.ListLatestFamilyObservationEvents(ctx, since)
		if err != nil {
			return err
		}
	} else if repo, ok := s.repo.(antiBanEventRepository); ok {
		for _, kind := range []string{domain.AntiBanEventKindFamilyObserve, domain.AntiBanEventKindFamilyObserveCleared} {
			rows, err := repo.ListAccountAntiBanEventsSince(ctx, kind, since)
			if err != nil {
				return err
			}
			events = append(events, rows...)
		}
	}
	latest := make(map[int64]domain.AccountAntiBanEvent, len(events))
	for _, ev := range events {
		if ev.CreatedAt.Before(since) || (ev.Kind != domain.AntiBanEventKindFamilyObserve && ev.Kind != domain.AntiBanEventKindFamilyObserveCleared) {
			continue
		}
		prev, ok := latest[ev.AccountID]
		if !ok || ev.CreatedAt.After(prev.CreatedAt) || (ev.CreatedAt.Equal(prev.CreatedAt) && ev.ID >= prev.ID) {
			latest[ev.AccountID] = ev
		}
	}
	if s.antiBan.familyObservations == nil {
		s.antiBan.familyObservations = make(map[int64]FamilyRiskObservation)
	}
	for id, ev := range latest {
		if _, live := s.antiBan.familyObservations[id]; live || ev.Kind != domain.AntiBanEventKindFamilyObserve {
			continue
		}
		var reason familyObservationReason
		if err := json.Unmarshal([]byte(ev.Reason), &reason); err != nil || !now.Before(reason.ObserveUntil) {
			continue
		}
		s.antiBan.familyObservations[id] = FamilyRiskObservation{
			FamilyID: reason.FamilyID, TriggerAccountID: reason.TriggerAccountID, ReasonCode: reason.ReasonCode,
			ObserveUntil: reason.ObserveUntil, RecordedAt: ev.CreatedAt, EgressFingerprint: ev.EgressKey,
		}
	}
	s.antiBan.familyObserveRestored = true
	return nil
}

func (s *Service) ClearFamilyRiskObservation(ctx context.Context, accountID int64) error {
	if s == nil || accountID <= 0 {
		return nil
	}
	s.antiBan.familyObservationMu.Lock()
	defer s.antiBan.familyObservationMu.Unlock()
	if repo, ok := s.repo.(antiBanEventWriter); ok {
		if err := repo.RecordAccountAntiBanEvent(ctx, domain.AccountAntiBanEvent{
			AccountID: accountID, Kind: domain.AntiBanEventKindFamilyObserveCleared, CreatedAt: s.clock(),
		}); err != nil {
			return err
		}
	}
	delete(s.antiBan.familyObservations, accountID)
	s.invalidateAntiBanReads()
	return nil
}

func (s *Service) CheckFamilyObserveGuard(ctx context.Context, accountID int64) error {
	if s == nil || accountID <= 0 {
		return nil
	}
	if err := s.restoreFamilyRiskObservations(ctx); err != nil {
		return err
	}
	if obs, active := s.FamilyRiskObservationForAccount(accountID); active {
		remaining := obs.ObserveUntil.Sub(s.clock())
		if remaining < 0 {
			remaining = 0
		}
		return wrapRetryAfterSentinel(ErrFamilyRiskObserveCooldown, remaining)
	}
	return nil
}

func (s *Service) checkFamilyAddObserveGuard(ctx context.Context, organizerID, targetID int64) error {
	if err := s.CheckFamilyObserveGuard(ctx, organizerID); err != nil {
		return err
	}
	return s.CheckFamilyObserveGuard(ctx, targetID)
}

func (s *Service) WaitSensitiveOpPace(ctx context.Context, accountID int64) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if netproxy.ManualEgress(ctx) {
		return nil
	}
	return s.waitSensitiveOpPace(ctx, accountID, "")
}

// WaitSensitiveOpPaceForAccount 执行「账号级 + 同出口 IP 跨账号级」双维节律锁，并有界异步记录 sensitive_op 事件。
func (s *Service) WaitSensitiveOpPaceForAccount(ctx context.Context, account domain.Account) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if netproxy.ManualEgress(ctx) {
		return nil
	}
	egressFP := ""
	if s != nil {
		if identity, err := s.egressIdentityForAccount(account); err == nil {
			egressFP = identity.Fingerprint()
		}
	}
	if err := s.waitSensitiveOpPace(ctx, account.ID, egressFP); err != nil {
		return err
	}
	s.recordSensitiveEvent(ctx, account.ID, domain.AntiBanEventKindSensitiveOp, "sensitive_op_pace", egressFP)
	return nil
}

func (s *Service) RecordSensitiveBusinessEvent(ctx context.Context, accountID int64, kind, reason string) {
	switch kind {
	case domain.AntiBanEventKindGiftCardRedeem, domain.AntiBanEventKindICloudPlusSub, domain.AntiBanEventKindFamilyChange:
		s.recordSensitiveEvent(ctx, accountID, kind, reason, "")
	}
}

func (s *Service) recordSensitiveEvent(ctx context.Context, accountID int64, kind, reason, egressFP string) {
	if s == nil || accountID <= 0 {
		return
	}
	repo, ok := s.repo.(antiBanEventWriter)
	if !ok {
		return
	}
	s.antiBan.mu.Lock()
	if s.antiBan.sensitiveOpEventSem == nil {
		s.antiBan.sensitiveOpEventSem = make(chan struct{}, maxConcurrentSensitiveOpEventLog)
	}
	sem := s.antiBan.sensitiveOpEventSem
	s.antiBan.mu.Unlock()
	select {
	case sem <- struct{}{}:
		event := domain.AccountAntiBanEvent{AccountID: accountID, Kind: kind, Reason: reason, EgressKey: egressFP, CreatedAt: s.clock()}
		if !s.startGuardTask(func() {
			defer func() { <-sem }()
			writeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := repo.RecordAccountAntiBanEvent(writeCtx, event); err != nil {
				slog.WarnContext(writeCtx, "antiban_sensitive_op_event_failed", "account_id", accountID, "kind", kind, "error", err)
			}
		}) {
			<-sem
		}
	default:
		slog.DebugContext(ctx, "antiban_sensitive_op_event_skipped_busy", "account_id", accountID, "kind", kind)
	}
}

func sensitiveOpJitterRangeMs(minSpacingMs int) int {
	if minSpacingMs <= antiBanPaceLegacyThresholdMs {
		return antiBanPaceMaxJitterMs
	}
	return max(antiBanPaceMaxJitterMs, minSpacingMs/5)
}

func (s *Service) waitSensitiveOpPace(ctx context.Context, accountID int64, egressFP string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	policy := s.AntiBanPolicy(ctx)
	minSpacingMs := policy.SensitiveOpMinSpacingMs
	if minSpacingMs <= 0 {
		minSpacingMs = domain.DefaultAntiBanPolicy().SensitiveOpMinSpacingMs
	}

	s.antiBan.mu.Lock()
	jitterFn := s.antiBan.randIntn
	if jitterFn == nil {
		jitterFn = rand.IntN
	}
	acctJitterMax := sensitiveOpJitterRangeMs(minSpacingMs)
	acctJitterMs := 0
	if acctJitterMax > 0 {
		acctJitterMs = jitterFn(acctJitterMax + 1)
		if acctJitterMs < 0 {
			acctJitterMs = 0
		} else if acctJitterMs > acctJitterMax {
			acctJitterMs = acctJitterMax
		}
	}
	target := time.Duration(minSpacingMs+acctJitterMs) * time.Millisecond
	var crossTarget time.Duration
	if egressFP != "" {
		baseMs := policy.EgressCrossAccountSpacingMs
		if baseMs <= 0 {
			baseMs = defaultEgressCrossAccountPaceMs
		}
		maxJitterMs := defaultEgressCrossAccountJitterMs
		if s.antiBan.egressPaceConfigured {
			baseMs = s.antiBan.egressPaceBaseMs
			maxJitterMs = s.antiBan.egressPaceMaxJitterMs
		}
		crossJitterMs := 0
		if maxJitterMs > 0 {
			crossJitterMs = jitterFn(maxJitterMs + 1)
			if crossJitterMs < 0 {
				crossJitterMs = 0
			} else if crossJitterMs > maxJitterMs {
				crossJitterMs = maxJitterMs
			}
		}
		crossTarget = time.Duration(baseMs+crossJitterMs) * time.Millisecond
	}
	s.antiBan.mu.Unlock()

	var waitedUntil time.Time
	for {
		s.antiBan.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.antiBan.mu.Unlock()
			return err
		}
		now := s.clock()
		if waitedUntil.After(now) {
			now = waitedUntil
		}
		scheduled := s.antiBan.lastSensitiveOp[accountID].Add(target)
		if prev, ok := s.antiBan.lastEgressSensitiveOp[egressFP]; egressFP != "" && ok && prev.accountID != accountID {
			if earliest := prev.at.Add(crossTarget); earliest.After(scheduled) {
				scheduled = earliest
			}
		}
		if wait := scheduled.Sub(now); wait > 0 {
			s.antiBan.mu.Unlock()
			if !sleepWithContext(ctx, wait) {
				return ctx.Err()
			}
			waitedUntil = scheduled
			continue
		}

		// Only admitted operations advance pacing; canceled waiters leave no reservations.
		if s.antiBan.lastSensitiveOp == nil {
			s.antiBan.lastSensitiveOp = make(map[int64]time.Time)
		}
		s.antiBan.lastSensitiveOp[accountID] = now
		if egressFP != "" {
			if s.antiBan.lastEgressSensitiveOp == nil {
				s.antiBan.lastEgressSensitiveOp = make(map[string]egressPaceRecord)
			}
			if len(s.antiBan.lastEgressSensitiveOp) >= maxTrackedEgressPaceEntries {
				cutoff := now.Add(-time.Hour)
				for fp, rec := range s.antiBan.lastEgressSensitiveOp {
					if rec.at.Before(cutoff) {
						delete(s.antiBan.lastEgressSensitiveOp, fp)
					}
				}
				// 清理 1h 过期条目后仍超限时，按最旧时间淘汰多余条目以严格保证有界。
				if _, exists := s.antiBan.lastEgressSensitiveOp[egressFP]; !exists {
					for len(s.antiBan.lastEgressSensitiveOp) >= maxTrackedEgressPaceEntries {
						oldestKey := ""
						var oldestAt time.Time
						for fp, rec := range s.antiBan.lastEgressSensitiveOp {
							if oldestKey == "" || rec.at.Before(oldestAt) {
								oldestKey = fp
								oldestAt = rec.at
							}
						}
						if oldestKey == "" {
							break
						}
						delete(s.antiBan.lastEgressSensitiveOp, oldestKey)
					}
				}
			}
			s.antiBan.lastEgressSensitiveOp[egressFP] = egressPaceRecord{at: now, accountID: accountID}
		}
		s.antiBan.mu.Unlock()
		return nil
	}
}

func matchesAccountRiskStateError(err error) bool {
	if err == nil {
		return false
	}
	return isAccountLockError(err) ||
		errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, apple.ErrSignInRestricted) ||
		applenative.AccountRiskEvidence(err) != nil
}

func (s *Service) RecordAccountRiskOutcome(ctx context.Context, account domain.Account, region string, err error) {
	if s == nil || err == nil {
		return
	}
	if guard, ok := egressRiskGuardFromContext(ctx); ok {
		if !matchesAccountRiskStateError(err) {
			return
		}
		if guard.recorded.CompareAndSwap(false, true) {
			// Only a nested permit has already observed the breaker outcome.
			jobGuard, _ := ctx.Value(runtimeRiskGuardKey{}).(*egressRiskGuard)
			s.recordAccountRiskState(ctx, account, region, err, guard == jobGuard)
		}
		return
	}
	s.recordAccountRiskState(ctx, account, region, err, true)
}

func (s *Service) recordAccountRiskState(ctx context.Context, account domain.Account, region string, err error, recordBreaker bool) {
	if s == nil || err == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.clock()
	var (
		riskState     domain.AccountRiskState
		triggerEgress bool
		matched       bool
	)

	identity, idErr := s.egressIdentityForAccount(account)
	egressFP := "unknown"
	if idErr == nil {
		identity.AccountID = account.ID
		egressFP = identity.Fingerprint()
	}

	switch {
	case isAccountLockError(err):
		matched = true
		triggerEgress = true
		riskState = domain.AccountRiskState{
			AccountID:         account.ID,
			State:             domain.RiskStateFrozenLocked,
			ReasonCode:        "APPLE_ACCOUNT_LOCKED",
			ReasonDetail:      safeRiskReasonDetail(err),
			EgressFingerprint: egressFP,
			Region:            strings.TrimSpace(region),
			RiskScore:         100,
			FrozenUntil:       nil,
			AutoDisabled:      true,
			UpdatedAt:         now,
		}
	case errors.Is(err, applenative.ErrSignInRestricted),
		errors.Is(err, apple.ErrSignInRestricted),
		applenative.AccountRiskEvidence(err) != nil:
		matched = true
		triggerEgress = true
		until := now.Add(antiBanAccountSilence)
		riskState = domain.AccountRiskState{
			AccountID:         account.ID,
			State:             domain.RiskStateFrozenRestricted,
			ReasonCode:        riskReasonCode(err),
			ReasonDetail:      safeRiskReasonDetail(err),
			EgressFingerprint: egressFP,
			Region:            strings.TrimSpace(region),
			RiskScore:         80,
			FrozenUntil:       &until,
			AutoDisabled:      true,
			UpdatedAt:         now,
		}
	default:
		if code := unsupportedDeviceDiagCode(err); code != "" {
			slog.WarnContext(ctx, "antiban unsupported device diagnostic ignored for risk freeze",
				slog.Int64("account_id", account.ID),
				slog.String("reason_code", code),
				slog.String("reason_detail", safeRiskReasonDetail(err)),
				slog.String("egress_fingerprint", egressFP),
				slog.String("region", strings.TrimSpace(region)))
			return
		}
	}

	if !matched {
		return
	}
	if jobGuard, _ := ctx.Value(runtimeRiskGuardKey{}).(*egressRiskGuard); jobGuard != nil {
		// The permit callback claims its own guard before reaching this point.
		if local, _ := egressRiskGuardFromContext(ctx); local != jobGuard && !jobGuard.recorded.CompareAndSwap(false, true) {
			return
		}
	}
	defer s.invalidateAntiBanReads()

	if recordBreaker && triggerEgress && s.breaker != nil && idErr == nil {
		s.breaker.RecordRiskEvent(identity, err)
	}

	if account.ID > 0 {
		if repo, ok := s.repo.(antiBanRepository); ok {
			var saveErr error
			locked := riskState.State == domain.RiskStateFrozenLocked
			if writer, ok := s.repo.(interface {
				LockAccountAndSyncSessions(context.Context, domain.AccountRiskState) (bool, error)
			}); ok && locked {
				saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				locked, saveErr = writer.LockAccountAndSyncSessions(saveCtx, riskState)
				cancel()
				if saveErr == nil && !locked {
					return
				}
			} else {
				saveErr = repo.UpsertAccountRiskState(ctx, riskState)
			}
			if saveErr != nil {
				slog.ErrorContext(ctx, "antiban risk state persist failed",
					slog.Int64("account_id", account.ID),
					slog.String("state", riskState.State),
					slog.String("reason_code", riskState.ReasonCode),
					slog.String("error", saveErr.Error()))
			} else if locked {
				s.evictLockedAccount(account.ID)
			} else if saved, readErr := repo.GetAccountRiskState(ctx, account.ID); readErr == nil {
				riskState = saved
			}
		}
	}

	attrs := []any{
		slog.Int64("account_id", account.ID),
		slog.String("state", riskState.State),
		slog.String("reason_code", riskState.ReasonCode),
		slog.String("reason_detail", riskState.ReasonDetail),
		slog.String("egress_fingerprint", riskState.EgressFingerprint),
		slog.String("region", riskState.Region),
		slog.Bool("egress_cascade", triggerEgress),
		slog.Bool("auto_disabled", riskState.AutoDisabled),
	}
	if riskState.FrozenUntil != nil {
		attrs = append(attrs, slog.Time("frozen_until", *riskState.FrozenUntil))
	}
	slog.ErrorContext(ctx, "antiban risk event recorded", attrs...)

	if account.ID > 0 && (riskState.State == domain.RiskStateFrozenLocked || riskState.State == domain.RiskStateFrozenRestricted) {
		s.auditRiskFreeze(account.ID, riskState, egressFP, region, now)
		s.notifyFamilyRiskObservation(ctx, account, riskState, now)
	}
}

func (s *Service) auditRiskFreeze(id int64, state domain.AccountRiskState, fingerprint, region string, now time.Time) {
	repo, ok := s.repo.(interface {
		CreateAuditLog(context.Context, domain.AuditLog) (domain.AuditLog, error)
	})
	if !ok {
		return
	}
	// Never copy free-form upstream diagnostics or persisted account labels.
	code := state.ReasonCode
	switch code {
	case "APPLE_ACCOUNT_LOCKED", "APPLE_SIGNIN_RESTRICTED", "APPLE_RISK_BLOCKED":
	default:
		code = "APPLE_RISK_EVENT"
	}
	region = strings.TrimSpace(region)
	if len(region) > 8 || strings.ContainsFunc(region, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-')
	}) {
		region = ""
	}
	detail, _ := json.Marshal(map[string]any{
		"reason_code": code, "reason_detail": state.State, "egress_fingerprint": fingerprint,
		"region": region, "risk_score": state.RiskScore, "auto_disabled": state.AutoDisabled,
	})
	entry := domain.AuditLog{Username: "device-runtime", Action: "antiban_risk_freeze", ResourceType: "account",
		ResourceID: strconv.FormatInt(id, 10), Result: state.State, Detail: string(detail), CreatedAt: now}
	s.startGuardTask(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := repo.CreateAuditLog(ctx, entry); err != nil {
			slog.WarnContext(ctx, "antiban_risk_freeze_audit_failed", "account_id", id)
		}
	})
}

func (s *Service) notifyFamilyRiskObservation(ctx context.Context, account domain.Account, riskState domain.AccountRiskState, now time.Time) {
	if s == nil || account.ID <= 0 {
		return
	}
	s.antiBan.mu.Lock()
	resolver := s.antiBan.familyGroupResolver
	observer := s.antiBan.familyRiskObserver
	observeDur := s.antiBan.familyObserveDur
	s.antiBan.mu.Unlock()

	if observeDur <= 0 {
		observeDur = antiBanFamilyObserveCooldownDur
	}

	var (
		familyID  string
		memberIDs []int64
		lookupErr error
	)
	if resolver != nil {
		familyID, memberIDs, lookupErr = resolver(ctx, account.ID)
	} else if repo, ok := s.repo.(familyRiskPeerRepository); ok {
		familyID, memberIDs, lookupErr = repo.ListFamilyGroupAccountIDs(ctx, account.ID)
	}
	if lookupErr != nil {
		slog.WarnContext(ctx, "antiban family risk group lookup failed",
			slog.Int64("account_id", account.ID),
			slog.String("error", lookupErr.Error()))
	}

	peers := make([]int64, 0, len(memberIDs))
	seen := map[int64]struct{}{account.ID: {}}
	for _, id := range memberIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		peers = append(peers, id)
	}

	if len(peers) == 0 && familyID == "" && observer == nil {
		return
	}

	obs := FamilyRiskObservation{
		TriggerAccountID:  account.ID,
		FamilyID:          strings.TrimSpace(familyID),
		MemberAccountIDs:  peers,
		TriggerState:      riskState.State,
		ReasonCode:        riskState.ReasonCode,
		EgressFingerprint: riskState.EgressFingerprint,
		Region:            riskState.Region,
		ObserveUntil:      now.Add(observeDur),
		RecordedAt:        now,
	}

	if len(peers) > 0 {
		slices.Sort(peers)
		s.antiBan.familyObservationMu.Lock()
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		obs.RecordedAt = s.clock()
		obs.ObserveUntil = obs.RecordedAt.Add(observeDur)
		reason, _ := json.Marshal(familyObservationReason{obs.FamilyID, obs.TriggerAccountID, obs.ReasonCode, obs.ObserveUntil})
		repo, persistent := s.repo.(antiBanEventWriter)
		if s.antiBan.familyObservations == nil {
			s.antiBan.familyObservations = make(map[int64]FamilyRiskObservation)
		}
		for id, existing := range s.antiBan.familyObservations {
			if !obs.RecordedAt.Before(existing.ObserveUntil) {
				delete(s.antiBan.familyObservations, id)
			}
		}
		for _, peerID := range peers {
			s.antiBan.familyObservations[peerID] = obs
			if persistent {
				if err := repo.RecordAccountAntiBanEvent(writeCtx, domain.AccountAntiBanEvent{
					AccountID: peerID, Kind: domain.AntiBanEventKindFamilyObserve,
					Reason: string(reason), EgressKey: obs.EgressFingerprint, CreatedAt: obs.RecordedAt,
				}); err != nil {
					slog.WarnContext(writeCtx, "antiban_family_observation_persist_failed", "account_id", peerID, "error", err)
				}
			}
		}
		s.antiBan.familyObservationMu.Unlock()
	}

	slog.WarnContext(ctx, "antiban family risk observation triggered",
		slog.Int64("trigger_account_id", obs.TriggerAccountID),
		slog.String("family_id", obs.FamilyID),
		slog.Int("peer_count", len(peers)),
		slog.String("trigger_state", obs.TriggerState),
		slog.String("reason_code", obs.ReasonCode),
		slog.Time("observe_until", obs.ObserveUntil))

	if observer != nil {
		obs.MemberAccountIDs = slices.Clone(obs.MemberAccountIDs)
		observer(ctx, obs)
	}
}

func (s *Service) UnfreezeAccountRisk(ctx context.Context, accountID int64) error {
	if s == nil || accountID <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if repo, ok := s.repo.(interface {
		UnfreezeAccountAndResume(context.Context, int64) error
	}); ok {
		if err := repo.UnfreezeAccountAndResume(ctx, accountID); err != nil {
			return err
		}
	} else if repo, ok := s.repo.(antiBanRepository); ok {
		if err := repo.ClearAccountRiskState(ctx, accountID); err != nil {
			return err
		}
	}
	if s.breaker != nil && s.repo != nil {
		if account, err := s.repo.GetAccount(ctx, accountID); err == nil {
			if identity, err := s.egressIdentityForAccount(account); err == nil {
				s.breaker.resetAccountRisk(egressAccountKey(identity.Fingerprint(), accountID))
			}
		}
	}
	s.invalidateAntiBanReads()
	s.notifyRuntimePlanChanged(accountID)
	s.antiBan.mu.Lock()
	wake := s.antiBan.accountRiskWake
	s.antiBan.mu.Unlock()
	if wake != nil {
		wake(accountID)
	}
	slog.InfoContext(ctx, "antiban account unfrozen", slog.Int64("account_id", accountID))
	return nil
}

func (s *Service) SetAccountRiskWake(wake func(int64)) {
	s.antiBan.mu.Lock()
	s.antiBan.accountRiskWake = wake
	s.antiBan.mu.Unlock()
}

func (s *Service) ResetEgressBreaker(fingerprint string, all bool) int {
	if s == nil || s.breaker == nil {
		return 0
	}
	defer s.invalidateAntiBanReads()
	if all {
		return s.breaker.ResetAll()
	}
	if s.breaker.Reset(strings.TrimSpace(fingerprint)) {
		return 1
	}
	return 0
}

func (s *Service) AntiBanOverview(ctx context.Context) (AntiBanOverview, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		overview, _, err := s.loadAntiBanOverview(ctx)
		return overview, err
	}
	return s.antiBan.overviewCache.get(ctx, s, s.loadAntiBanOverview, cloneAntiBanOverview)
}

func (s *Service) loadAntiBanOverview(ctx context.Context) (AntiBanOverview, bool, error) {
	s.ensureAntiBanPersistenceWired(ctx)
	policy := s.AntiBanPolicy(ctx)
	tlsProfile := netproxy.EffectiveAppleTLSProfile()
	breakerPersisted := false
	if s != nil && s.breaker != nil {
		if _, ok := s.repo.(egressBreakerStateRepository); ok {
			breakerPersisted = true
		}
	}
	overview := AntiBanOverview{
		Policy:         policy,
		ActiveBreakers: []EgressSnapshot{},
		FrozenAccounts: []domain.AccountRiskState{},
		TLSProfile:     string(tlsProfile),
		Protections: map[string]bool{
			"panic_stop":                  policy.PanicStop,
			"egress_cascade_breaker":      true,
			"gsa_retry_hardening":         true,
			"store_retry_hardening":       true,
			"sensitive_op_pacing":         true,
			"proxy_fail_closed":           true,
			"dedicated_proxy_required":    policy.RequireDedicatedProxy,
			"otp_no_replay":               true,
			"egress_breaker_persisted":    breakerPersisted,
			"risk_lookup_fail_closed":     true,
			"cross_account_egress_pacing": true,
			"geo_consistency_check":       true,
			"account_warmup_curve":        policy.WarmupEnabled,
			"apple_tls_fingerprint":       tlsProfile == netproxy.AppleTLSProfileSafari,
			"sidecar_chain_proxy":         true,
		},
	}
	if s == nil {
		return overview, false, nil
	}
	if s.breaker != nil {
		for _, snap := range s.breaker.Snapshots() {
			if snap.State != "closed" || snap.TrippedByRisk {
				overview.ActiveBreakers = append(overview.ActiveBreakers, snap)
			}
		}
	}
	if repo, ok := s.repo.(antiBanDirectCountRepository); ok {
		count, err := repo.CountDirectSharedAccounts(ctx)
		if err != nil {
			return overview, false, err
		}
		overview.DirectSharedAccountCount = count
	}
	degraded := false
	snapshot, err := s.antiBanGraphSnapshot(ctx)
	if err != nil {
		degraded = true
		slog.WarnContext(ctx, "antiban_overview_risk_graph_degraded", slog.String("error", err.Error()))
		// Keep the freeze list available even when an unrelated graph query fails,
		// but do not cache this degraded snapshot so healthy callers recover immediately.
		if repo, ok := s.repo.(antiBanRepository); ok && snapshot.frozen == nil {
			snapshot.frozen, err = repo.ListFrozenAccountRiskStates(ctx, s.clock())
			if err != nil {
				return overview, false, err
			}
		}
	} else {
		overview.RiskGraph = snapshot.graph
	}
	overview.frozenLabels = snapshot.labels
	if snapshot.frozen != nil {
		overview.FrozenAccounts = snapshot.frozen
	}
	return overview, !degraded, nil
}

func riskReasonCode(err error) string {
	switch {
	case errors.Is(err, applenative.ErrAccountLocked), errors.Is(err, apple.ErrAccountLocked):
		return "APPLE_ACCOUNT_LOCKED"
	case errors.Is(err, applenative.ErrSignInRestricted), errors.Is(err, apple.ErrSignInRestricted):
		return "APPLE_SIGNIN_RESTRICTED"
	case errors.Is(err, applenative.ErrRiskBlocked):
		return "APPLE_RISK_BLOCKED"
	default:
		return "APPLE_RISK_EVENT"
	}
}

func unsupportedDeviceDiagCode(err error) string {
	if err == nil {
		return ""
	}
	var gsaErr *applenative.GSAAuthError
	if errors.As(err, &gsaErr) && gsaErr != nil {
		for _, field := range []string{gsaErr.AppleErrorCode, gsaErr.Summary} {
			if strings.Contains(field, diagUnsupportedDeviceHTTP) {
				return diagUnsupportedDeviceHTTP
			}
			if strings.Contains(field, diagUnsupportedDeviceErr) {
				return diagUnsupportedDeviceErr
			}
		}
	}
	msg := err.Error()
	if strings.Contains(msg, diagUnsupportedDeviceHTTP) {
		return diagUnsupportedDeviceHTTP
	}
	if strings.Contains(msg, diagUnsupportedDeviceErr) {
		return diagUnsupportedDeviceErr
	}
	return ""
}

func safeRiskReasonDetail(err error) string {
	var gsaErr *applenative.GSAAuthError
	if errors.As(err, &gsaErr) && gsaErr != nil {
		parts := make([]string, 0, 3)
		if gsaErr.Stage != "" {
			parts = append(parts, gsaErr.Stage)
		}
		if gsaErr.AppleErrorCode != "" {
			parts = append(parts, gsaErr.AppleErrorCode)
		}
		if gsaErr.Summary != "" {
			parts = append(parts, gsaErr.Summary)
		}
		if len(parts) > 0 {
			return strings.Join(parts, ":")
		}
	}
	var statusErr *applenative.GSAStatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		return statusErr.Error()
	}
	return riskReasonCode(err)
}
