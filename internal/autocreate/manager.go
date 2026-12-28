// Package autocreate schedules bounded, rate-limited Hide My Email creation
// attempts for individual iCloud accounts.
package autocreate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	randv2 "math/rand/v2"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

const (
	// CreationsPerCycle is this project's configured hourly ceiling, not an
	// Apple-published quota or guarantee.
	CreationsPerCycle = domain.AppleCreationHourlyLimit

	// MinimumInterval is the smallest permitted interval between attempts.
	MinimumInterval = domain.AppleCreationMinInterval

	// CycleDuration is the duration covered by one generated plan.
	CycleDuration = time.Hour

	// appleRateLimitCooldown is a conservative pause after explicit upstream throttling.
	appleRateLimitCooldown = domain.AppleCreationRateLimitCooldown

	// ScheduleCadenceVersion bumps whenever scheduling cadence semantics change
	// so UpgradeCadence refreshes legacy plans once at startup.
	ScheduleCadenceVersion = "23-per-hour-steady-v6"

	defaultPollInterval                  = time.Second
	defaultIdlePollInterval              = 5 * time.Minute
	defaultOverdueGrace                  = 2 * time.Minute
	defaultPrecheckBackoffBase           = 10 * time.Second
	defaultPrecheckBackoffMax            = 10 * time.Minute
	initialPlanLead                      = 30 * time.Second
	terminalStatePersistTimeout          = 5 * time.Second
	appleServiceCodeFingerprintHexLength = 16
)

const minimumCycleDuration = MinimumInterval * CreationsPerCycle

var (
	errNilRepository               = errors.New("alias creation repository is required")
	errNilCreator                  = errors.New("alias creator is required")
	errInvalidAccountID            = errors.New("account ID must be positive")
	errInvalidRandom               = errors.New("random source returned an invalid index")
	errEmptyAliasAddress           = errors.New("alias creator returned an empty address")
	errAliasCreationPlanCorrection = errors.New("automatic alias creation plan correction failed")
	errAliasCreationPlanConflict   = errors.New("automatic alias creation plan changed before correction")
	// ErrCapacityReached tells the worker that the account's provider-side
	// alias limit has been reached permanently for this schedule. The current
	// slot is recorded as failed and the opt-in is disabled to prevent further
	// remote creation attempts.
	ErrCapacityReached = errors.New("automatic alias capacity reached")
	// ErrSelfHealIsolated tells the automatic creation worker to defer the
	// current slot while the account is isolated by account_self_heal.
	ErrSelfHealIsolated = errors.New("ACCOUNT_SELF_HEAL_ISOLATED")
)

// Repository is the persistence boundary for an automatic alias schedule.
//
// EnableAliasCreation and DisableAliasCreation are idempotent mutations.
// RescheduleAliasCreation and ClaimAliasCreation compare expectedNext with
// the persisted next run and return false when another worker changed it.
// planned is the complete replacement plan, ordered by time; an empty plan is
// not used by Manager.
type Repository interface {
	GetAliasCreationSchedule(context.Context, int64) (domain.AliasCreationSchedule, error)
	ListDueAliasCreationSchedules(context.Context, time.Time) ([]domain.AliasCreationSchedule, error)
	EnableAliasCreation(context.Context, int64, []time.Time, time.Time) error
	DisableAliasCreation(context.Context, int64, time.Time) error
	StopAliasCreationIfFull(context.Context, int64, time.Time) (bool, error)
	RescheduleAliasCreation(context.Context, int64, time.Time, []time.Time, time.Time) (bool, error)
	ClaimAliasCreation(context.Context, int64, time.Time, []time.Time, time.Time) (bool, error)
	RecordAliasCreationSuccess(context.Context, int64, time.Time, string) error
	RecordAliasCreationFailure(context.Context, int64, time.Time, string) error
}

// Creator performs one remote creation and returns the locally persisted
// alias. It should not return a raw API key in an error or log message.
type Creator func(context.Context, int64) (domain.Alias, error)

// Availability reads local session state only; it must not probe Apple.
type ChannelAvailability func(context.Context, int64) (domain.CreationChannelAvailability, error)

// ChannelRecovery wakes background automatic login when a scheduled slot is
// skipped because fallback creation channels have expired or are unavailable.
type ChannelRecovery func(context.Context, int64, domain.CreationChannelAvailability)

// CreationGuard checks anti-ban panic stop, risk freeze, or egress breaker
// state before claiming or executing an automatic alias creation slot.
type CreationGuard func(context.Context, int64) error

func WithChannelAvailability(read ChannelAvailability) Option {
	return func(m *Manager) error {
		if read == nil {
			return errors.New("channel availability reader is required")
		}
		m.channelAvailability = read
		return nil
	}
}

func WithChannelRecovery(recoverFn ChannelRecovery) Option {
	return func(m *Manager) error {
		if recoverFn == nil {
			return errors.New("channel recovery handler is required")
		}
		m.channelRecovery = recoverFn
		return nil
	}
}

func (m *Manager) SetChannelRecovery(recoverFn ChannelRecovery) {
	if m == nil {
		return
	}
	m.channelRecovery = recoverFn
}

func WithCreationGuard(guard CreationGuard) Option {
	return func(m *Manager) error {
		if guard == nil {
			return errors.New("creation guard is required")
		}
		m.creationGuard = guard
		return nil
	}
}

func (m *Manager) SetCreationGuard(guard CreationGuard) {
	if m == nil {
		return
	}
	m.creationGuard = guard
}

func (m *Manager) SetEgressRouteResolver(resolve func(context.Context, int64) (string, error)) {
	m.egressRoute = resolve
}

// RandomSource supplies randomness for scheduling only.
type RandomSource interface {
	IntN(int) int
}

// WaitFunc waits for a duration or until the context is canceled. Returning
// false stops the manager. The production implementation uses a timer.
type WaitFunc func(context.Context, time.Duration) bool

// Option configures a Manager.
type Option func(*Manager) error

// Manager owns the in-process polling loop. Durability and cross-process
// coordination are provided by Repository's compare-and-swap methods.
type Manager struct {
	repo    Repository
	creator Creator
	logger  *slog.Logger

	clock               func() time.Time
	random              RandomSource
	wait                WaitFunc
	pollInterval        time.Duration
	idlePollInterval    time.Duration
	overdueGrace        time.Duration
	concurrency         int
	wakeCh              chan struct{}
	randomMu            sync.Mutex
	inFlightMu          sync.Mutex
	inFlight            map[int64]struct{}
	workerSem           chan struct{}
	workerWG            sync.WaitGroup
	runSeq              atomic.Uint64
	channelAvailability ChannelAvailability
	channelRecovery     ChannelRecovery
	creationGuard       CreationGuard
	egressRoute         func(context.Context, int64) (string, error)
	warmupMu            sync.RWMutex
	warmupProvider      WarmupLimitProvider
	warmupRecent        map[int64][]time.Time
	precheckBackoffBase time.Duration
	precheckBackoffMax  time.Duration
	backoffMu           sync.Mutex
	precheckBackoff     map[int64]precheckBackoffEntry
}

type precheckBackoffEntry struct {
	failures int
	until    time.Time
}

type aliasCreationScheduleDiagnosticError struct {
	cause error
}

func (e aliasCreationScheduleDiagnosticError) Error() string {
	return "automatic alias schedule operation failed"
}

func (e aliasCreationScheduleDiagnosticError) DiagnosticCode() string {
	return "AUTO_CREATE_SCHEDULE_ERROR"
}

func (e aliasCreationScheduleDiagnosticError) Unwrap() error { return e.cause }

// New constructs an automatic alias creation manager.
func New(repo Repository, creator Creator, logger *slog.Logger, options ...Option) (*Manager, error) {
	if repo == nil {
		return nil, errNilRepository
	}
	if creator == nil {
		return nil, errNilCreator
	}
	if logger == nil {
		logger = slog.Default()
	}
	manager := &Manager{
		repo:                repo,
		creator:             creator,
		logger:              logger,
		clock:               func() time.Time { return time.Now().UTC() },
		random:              defaultRandom{},
		pollInterval:        defaultPollInterval,
		idlePollInterval:    defaultIdlePollInterval,
		overdueGrace:        defaultOverdueGrace,
		precheckBackoffBase: defaultPrecheckBackoffBase,
		precheckBackoffMax:  defaultPrecheckBackoffMax,
		concurrency:         3,
		wakeCh:              make(chan struct{}, 1),
		inFlight:            make(map[int64]struct{}),
		precheckBackoff:     make(map[int64]precheckBackoffEntry),
	}
	for _, option := range options {
		if option == nil {
			continue
		}
		if err := option(manager); err != nil {
			return nil, fmt.Errorf("configure alias creation manager: %w", err)
		}
	}
	manager.workerSem = make(chan struct{}, max(1, manager.concurrency))
	return manager, nil
}

// Wake requests an immediate schedule check without waiting for the current
// idle sleep timer to expire.
func (m *Manager) Wake() {
	if m == nil {
		return
	}
	m.ensureAsyncState()
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// Run polls until ctx is canceled or the injected wait function returns false.
// Due schedules are dispatched asynchronously per account so one slow RPC never
// stalls the polling cadence for other accounts; Run waits for active workers
// before returning.
func (m *Manager) Run(ctx context.Context) {
	if m == nil || ctx == nil {
		return
	}
	m.ensureAsyncState()
	var repoWake <-chan struct{}
	if notifier, ok := m.repo.(interface {
		AliasCreationScheduleWake() <-chan struct{}
	}); ok {
		repoWake = notifier.AliasCreationScheduleWake()
	}
	defer m.workerWG.Wait()
	for ctx.Err() == nil {
		stats := m.dispatchDue(ctx)
		if ctx.Err() != nil {
			return
		}
		delay := m.nextPollWait(ctx, stats)
		if m.wait != nil {
			if !m.wait(ctx, delay) {
				return
			}
			continue
		}
		if !waitForIntervalOrWake(ctx, delay, m.wakeCh, repoWake) {
			return
		}
	}
}

type dispatchDueStats struct {
	dueCutoff       time.Time
	dueCount        int
	launched        int
	skippedBackoff  int
	skippedBusy     int
	minBackoffUntil time.Time
	listFailed      bool
}

func (m *Manager) nextPollWait(ctx context.Context, stats dispatchDueStats) time.Duration {
	minWait := m.pollInterval
	if minWait <= 0 {
		minWait = defaultPollInterval
	}
	idleWait := m.idlePollInterval
	if idleWait < minWait {
		idleWait = defaultIdlePollInterval
		if idleWait < minWait {
			idleWait = minWait
		}
	}
	nextReader, ok := m.repo.(interface {
		NextAliasCreationScheduleAt(context.Context, time.Time) (time.Time, bool, error)
	})
	if !ok {
		return minWait
	}
	if stats.listFailed {
		return minWait
	}
	now := m.now()
	wait := idleWait
	after := time.Time{}
	if stats.dueCount > 0 {
		after = stats.dueCutoff
		if stats.launched > 0 || stats.skippedBusy > 0 {
			// Active workers signal m.Wake() when they finish; cap wait defensively.
			wait = min(30*time.Second, wait)
		}
		if stats.skippedBackoff > 0 && !stats.minBackoffUntil.IsZero() {
			if backoffWait := stats.minBackoffUntil.Sub(now); backoffWait < wait {
				wait = backoffWait
			}
		}
		if stats.launched == 0 && stats.skippedBusy == 0 && stats.skippedBackoff == 0 {
			wait = min(30*time.Second, wait)
		}
	}
	nextAt, hasNext, err := nextReader.NextAliasCreationScheduleAt(ctx, after)
	if err != nil {
		return minWait
	}
	if hasNext {
		if futureWait := nextAt.Sub(now); futureWait < wait {
			wait = futureWait
		}
	}
	if wait < minWait {
		return minWait
	}
	if wait > idleWait {
		return idleWait
	}
	return wait
}

// UpgradeCadence runs before the polling loop. A durable marker ensures that
// restarting the service never resets an already running plan or cooldown.
func (m *Manager) UpgradeCadence(ctx context.Context) error {
	upgrader, ok := m.repo.(interface {
		UpgradeAliasCreationCadence(context.Context, string, time.Time, func(time.Time) ([]time.Time, error)) error
	})
	if !ok {
		return nil
	}
	return upgrader.UpgradeAliasCreationCadence(ctx, ScheduleCadenceVersion, m.now(), m.newInitialPlan)
}

// GetSchedule returns a persisted schedule. An absent row means the feature
// has never been enabled and is represented as a disabled default.
func (m *Manager) GetSchedule(ctx context.Context, accountID int64) (domain.AliasCreationSchedule, error) {
	if err := validateAccountID(accountID); err != nil {
		return domain.AliasCreationSchedule{}, err
	}
	if ctx == nil {
		return domain.AliasCreationSchedule{}, errors.New("context is required")
	}
	schedule, err := m.repo.GetAliasCreationSchedule(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AliasCreationSchedule{AccountID: accountID}, nil
	}
	if err != nil {
		return domain.AliasCreationSchedule{}, fmt.Errorf("read alias creation schedule: %w", err)
	}
	return schedule, nil
}

func (m *Manager) GetSchedules(ctx context.Context, accountIDs []int64) (map[int64]domain.AliasCreationSchedule, error) {
	result := make(map[int64]domain.AliasCreationSchedule, len(accountIDs))
	ids := make([]int64, 0, len(accountIDs))
	for _, id := range accountIDs {
		if err := validateAccountID(id); err != nil {
			return nil, err
		}
		if _, seen := result[id]; !seen {
			ids = append(ids, id)
			result[id] = domain.AliasCreationSchedule{AccountID: id}
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	if ctx == nil {
		return nil, errors.New("context is required")
	}
	if repo, ok := m.repo.(interface {
		ListAliasCreationSchedulesByAccountIDs(context.Context, []int64) (map[int64]domain.AliasCreationSchedule, error)
	}); ok {
		rows, err := repo.ListAliasCreationSchedulesByAccountIDs(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("read alias creation schedules: %w", err)
		}
		for _, id := range ids {
			if schedule, ok := rows[id]; ok {
				result[id] = schedule
			}
		}
		return result, nil
	}
	for _, id := range ids {
		schedule, err := m.GetSchedule(ctx, id)
		if err != nil {
			return nil, err
		}
		result[id] = schedule
	}
	return result, nil
}

// SetEnabled enables or disables automatic creation for one account. Enabling
// seeds a fresh absolute plan beginning at now; disabling leaves no future
// work. Repeating the same operation is idempotent and does not reshuffle an
// already enabled plan.
func (m *Manager) SetEnabled(ctx context.Context, accountID int64, enabled bool) (domain.AliasCreationSchedule, error) {
	if err := validateAccountID(accountID); err != nil {
		return domain.AliasCreationSchedule{}, err
	}
	if ctx == nil {
		return domain.AliasCreationSchedule{}, errors.New("context is required")
	}
	current, err := m.repo.GetAliasCreationSchedule(ctx, accountID)
	if err == nil && current.Enabled == enabled {
		if enabled {
			stopped, stopErr := m.repo.StopAliasCreationIfFull(ctx, accountID, m.now())
			if stopErr != nil {
				return domain.AliasCreationSchedule{}, stopErr
			}
			if stopped {
				return domain.AliasCreationSchedule{}, ErrCapacityReached
			}
		}
		return current, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.AliasCreationSchedule{}, fmt.Errorf("read alias creation schedule: %w", err)
	}
	now := m.now()
	if enabled {
		planned, planErr := m.newInitialPlan(now)
		if planErr != nil {
			return domain.AliasCreationSchedule{}, planErr
		}
		if err := m.repo.EnableAliasCreation(ctx, accountID, planned, now); err != nil {
			return domain.AliasCreationSchedule{}, fmt.Errorf("enable alias creation: %w", err)
		}
		m.Wake()
	} else if err := m.repo.DisableAliasCreation(ctx, accountID, now); err != nil {
		return domain.AliasCreationSchedule{}, fmt.Errorf("disable alias creation: %w", err)
	}
	m.clearPrecheckBackoff(accountID)
	return m.GetSchedule(ctx, accountID)
}

func (m *Manager) precheckBackoffUntil(accountID int64, now time.Time) (time.Time, bool) {
	if accountID < 1 {
		return time.Time{}, false
	}
	maxDelay := m.precheckBackoffMax
	if maxDelay <= 0 {
		maxDelay = defaultPrecheckBackoffMax
	}
	m.backoffMu.Lock()
	defer m.backoffMu.Unlock()
	entry, ok := m.precheckBackoff[accountID]
	if !ok {
		return time.Time{}, false
	}
	if now.Before(entry.until) {
		return entry.until, true
	}
	if now.Sub(entry.until) > maxDelay*2 {
		delete(m.precheckBackoff, accountID)
	}
	return time.Time{}, false
}

func (m *Manager) inPrecheckBackoff(accountID int64, now time.Time) bool {
	_, active := m.precheckBackoffUntil(accountID, now)
	return active
}

func (m *Manager) recordPrecheckBackoff(accountID int64, now time.Time) time.Duration {
	if accountID < 1 {
		return 0
	}
	base := m.precheckBackoffBase
	if base <= 0 {
		base = defaultPrecheckBackoffBase
	}
	maxDelay := m.precheckBackoffMax
	if maxDelay <= 0 {
		maxDelay = defaultPrecheckBackoffMax
	}
	if maxDelay < base {
		maxDelay = base
	}
	m.backoffMu.Lock()
	defer m.backoffMu.Unlock()
	if m.precheckBackoff == nil {
		m.precheckBackoff = make(map[int64]precheckBackoffEntry)
	}
	entry := m.precheckBackoff[accountID]
	entry.failures++
	shift := entry.failures - 1
	if shift > 10 {
		shift = 10
	}
	delay := base << shift
	if delay <= 0 || delay > maxDelay {
		delay = maxDelay
	}
	entry.until = now.Add(delay)
	m.precheckBackoff[accountID] = entry
	return delay
}

func (m *Manager) clearPrecheckBackoff(accountID int64) {
	if accountID < 1 {
		return
	}
	m.backoffMu.Lock()
	delete(m.precheckBackoff, accountID)
	m.backoffMu.Unlock()
}

func (m *Manager) ensureAsyncState() {
	m.inFlightMu.Lock()
	if m.inFlight == nil {
		m.inFlight = make(map[int64]struct{})
	}
	if m.workerSem == nil {
		m.workerSem = make(chan struct{}, max(1, m.concurrency))
	}
	if m.wakeCh == nil {
		m.wakeCh = make(chan struct{}, 1)
	}
	m.inFlightMu.Unlock()
}

func (m *Manager) dispatchDue(ctx context.Context) dispatchDueStats {
	m.ensureAsyncState()
	now := m.now()
	stats := dispatchDueStats{dueCutoff: now}
	schedules, err := m.repo.ListDueAliasCreationSchedules(ctx, now)
	if err != nil {
		stats.listFailed = true
		if ctx.Err() == nil {
			m.logAutomaticScheduleError(ctx, 0, "list_due_schedules", domain.AliasCreationPhasePreparing, now, err)
		}
		return stats
	}
	seen := make(map[int64]struct{}, len(schedules))
	for _, schedule := range schedules {
		if ctx.Err() != nil {
			return stats
		}
		if _, ok := seen[schedule.AccountID]; ok {
			continue
		}
		seen[schedule.AccountID] = struct{}{}
		stats.dueCount++
		if until, active := m.precheckBackoffUntil(schedule.AccountID, now); active {
			stats.skippedBackoff++
			if stats.minBackoffUntil.IsZero() || until.Before(stats.minBackoffUntil) {
				stats.minBackoffUntil = until
			}
			continue
		}
		m.inFlightMu.Lock()
		if _, busy := m.inFlight[schedule.AccountID]; busy {
			m.inFlightMu.Unlock()
			stats.skippedBusy++
			continue
		}
		select {
		case m.workerSem <- struct{}{}:
			m.inFlight[schedule.AccountID] = struct{}{}
			m.workerWG.Add(1)
			stats.launched++
		default:
			m.inFlightMu.Unlock()
			stats.skippedBusy++
			return stats
		}
		m.inFlightMu.Unlock()
		go func(s domain.AliasCreationSchedule) {
			defer func() {
				m.inFlightMu.Lock()
				delete(m.inFlight, s.AccountID)
				m.inFlightMu.Unlock()
				<-m.workerSem
				m.workerWG.Done()
				m.Wake()
			}()
			m.processDue(ctx, s)
		}(schedule)
	}
	return stats
}

func disableAliasCreationAfterError(err error) bool {
	if isCreationRiskError(err) {
		return false
	}
	switch diagnoseAliasCreationError(err).code {
	case "APPLE_LOGIN_REQUIRED", "APPLE_SESSION_EXPIRED", "APPLE_ACCOUNT_LOGIN_REQUIRED",
		"APPLE_CREATION_NOT_ALLOWED", "APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED",
		"APPLE_ACCOUNT_SESSION_EXPIRED", "APPLE_CREDENTIALS_INVALID",
		"APPLE_VERIFICATION_INVALID", "APPLE_FLOW_EXPIRED", "APPLE_ACCOUNT_ACTION_REQUIRED", "APPLE_HME_AUTH_FAILED",
		"APPLE_ACCOUNT_MISMATCH", "ACCOUNT_DISABLED", "ACCOUNT_CHANGED", "IMAP_AUTHENTICATION_PAUSED":
		return true
	default:
		return false
	}
}

func creationSessionError(err error) bool {
	switch diagnoseAliasCreationError(err).code {
	case "APPLE_LOGIN_REQUIRED", "APPLE_SESSION_EXPIRED", "APPLE_ACCOUNT_LOGIN_REQUIRED", "APPLE_ACCOUNT_SESSION_EXPIRED":
		return true
	default:
		return false
	}
}

func enforceMinIntervalInPlace(planned []time.Time, firstEarliest time.Time) {
	if len(planned) == 0 {
		return
	}
	if planned[0].Before(firstEarliest) {
		planned[0] = firstEarliest.UTC()
	}
	for i := 1; i < len(planned); i++ {
		minNext := planned[i-1].Add(MinimumInterval)
		if planned[i].Before(minNext) {
			planned[i] = minNext
		} else {
			break
		}
	}
}

func (m *Manager) correctPlanAfterClaim(
	ctx context.Context,
	accountID int64,
	planned []time.Time,
	actualAt time.Time,
) (bool, []time.Time, error) {
	if len(planned) == 0 {
		return true, nil, nil
	}
	earliest := actualAt.Add(MinimumInterval)
	if !planned[0].Before(earliest) {
		return true, append([]time.Time(nil), planned...), nil
	}
	adjusted := append([]time.Time(nil), planned...)
	enforceMinIntervalInPlace(adjusted, earliest)
	changed, err := m.repo.RescheduleAliasCreation(ctx, accountID, planned[0], adjusted, actualAt)
	if err != nil || !changed {
		return changed, nil, err
	}
	return true, adjusted, nil
}

func (m *Manager) planAfterClaim(ctx context.Context, schedule domain.AliasCreationSchedule, expected, attemptedAt time.Time) ([]time.Time, error) {
	remaining := futurePlan(schedule.PlannedAt, expected)
	if len(remaining) > CreationsPerCycle-1 || !validPlan(remaining) {
		remaining = nil
	}
	if len(remaining) == 0 {
		// Anchor the next hourly cycle at expected (when not overdue) so clock
		// jitter/RPC latency never accumulates positive drift across cycles.
		anchor := expected
		if attemptedAt.After(anchor) && attemptedAt.Sub(anchor) > m.overdueGrace {
			anchor = attemptedAt
		}
		planned, err := m.newPlan(anchor)
		if err != nil {
			return nil, err
		}
		enforceMinIntervalInPlace(planned, attemptedAt.Add(MinimumInterval))
		m.applyWarmupToPlan(ctx, schedule.AccountID, planned, attemptedAt)
		return planned, nil
	}
	baseGap := remaining[0].Sub(expected)
	interval, _, err := m.pacingIntervalForBase(ctx, schedule.AccountID, baseGap, attemptedAt)
	if err != nil {
		return nil, err
	}
	if _, adaptive := m.repo.(pacingRepository); adaptive {
		switch {
		case interval > baseGap:
			// Cautious/cooldown pacing explicitly widens the gap from attemptedAt.
			earliest := attemptedAt.Add(interval)
			if shift := earliest.Sub(remaining[0]); shift != 0 {
				for index := range remaining {
					remaining[index] = remaining[index].Add(shift)
				}
			}
		case interval < baseGap:
			// Accelerated pacing shortens the gap anchored on expected without
			// violating MinimumInterval from attemptedAt.
			target := expected.Add(interval)
			if floor := attemptedAt.Add(MinimumInterval); target.Before(floor) {
				target = floor
			}
			if shift := target.Sub(remaining[0]); shift != 0 {
				for index := range remaining {
					remaining[index] = remaining[index].Add(shift)
				}
			}
		default:
			// Standard 1.0x pacing keeps remaining slots anchored to their
			// absolute cycle timestamps, only nudging slot 0 if needed to honor
			// MinimumInterval from attemptedAt (zero cumulative forward drift).
			enforceMinIntervalInPlace(remaining, attemptedAt.Add(MinimumInterval))
		}
		m.applyWarmupToPlan(ctx, schedule.AccountID, remaining, attemptedAt)
		return remaining, nil
	}
	enforceMinIntervalInPlace(remaining, attemptedAt.Add(MinimumInterval))
	m.applyWarmupToPlan(ctx, schedule.AccountID, remaining, attemptedAt)
	return remaining, nil
}

func (m *Manager) shiftCurrentPlan(schedule domain.AliasCreationSchedule, expected, earliest time.Time) ([]time.Time, error) {
	planned := append([]time.Time(nil), schedule.PlannedAt...)
	if len(planned) == 0 {
		return m.newPlan(earliest.Add(-MinimumInterval))
	}
	planned = futurePlanIncludingCurrent(planned, expected)
	if len(planned) == 0 || len(planned) > CreationsPerCycle || !validPlan(planned) {
		return m.newPlan(earliest.Add(-MinimumInterval))
	}
	if planned[0].Before(earliest) {
		shift := earliest.Sub(planned[0])
		for index := range planned {
			planned[index] = planned[index].Add(shift)
		}
	}
	return planned, nil
}

// deferCurrentSlotTo pushes the current unconsumed slot to earliest without
// shifting later slots unless MinimumInterval requires it, preventing small
// budget waits from accumulating drift across hourly cycles.
func (m *Manager) deferCurrentSlotTo(schedule domain.AliasCreationSchedule, expected, earliest time.Time) ([]time.Time, error) {
	planned := append([]time.Time(nil), schedule.PlannedAt...)
	if len(planned) == 0 {
		return m.newPlanStartingAt(earliest)
	}
	planned = futurePlanIncludingCurrent(planned, expected)
	if len(planned) == 0 || len(planned) > CreationsPerCycle || !validPlan(planned) {
		return m.newPlanStartingAt(earliest)
	}
	enforceMinIntervalInPlace(planned, earliest)
	return planned, nil
}

func futurePlan(planned []time.Time, expected time.Time) []time.Time {
	result := make([]time.Time, 0, len(planned))
	for _, value := range planned {
		value = value.UTC()
		if value.After(expected) {
			result = append(result, value)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Before(result[j]) })
	return result
}

func futurePlanIncludingCurrent(planned []time.Time, expected time.Time) []time.Time {
	result := make([]time.Time, 0, len(planned))
	for _, value := range planned {
		value = value.UTC()
		if !value.Before(expected) {
			result = append(result, value)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Before(result[j]) })
	return result
}

func validPlan(planned []time.Time) bool {
	if len(planned) == 0 {
		return true
	}
	for index := 1; index < len(planned); index++ {
		if planned[index].Sub(planned[index-1]) < MinimumInterval {
			return false
		}
	}
	return true
}

func (m *Manager) newPlan(anchor time.Time) ([]time.Time, error) {
	m.randomMu.Lock()
	defer m.randomMu.Unlock()
	return generatePlan(anchor, m.random)
}

// newInitialPlan seeds a fresh cycle whose first deadline runs ~30s earlier
// (still strictly > MinimumInterval) so the 23rd slot completes ~30s before
// the 60-minute boundary while every subsequent cycle spans a full 3600s.
func (m *Manager) newInitialPlan(anchor time.Time) ([]time.Time, error) {
	planned, err := m.newPlan(anchor)
	if err != nil {
		return nil, err
	}
	lead := initialPlanLead
	minFirst := anchor.UTC().Add(MinimumInterval + 4*time.Second)
	if maxLead := planned[0].Sub(minFirst); maxLead < lead {
		lead = maxLead
	}
	if lead > 0 {
		for i := range planned {
			planned[i] = planned[i].Add(-lead)
		}
	}
	return planned, nil
}

func (m *Manager) newPlanStartingAt(first time.Time) ([]time.Time, error) {
	planned, err := m.newPlan(first)
	if err != nil {
		return nil, err
	}
	// Keep the configured attempts in the following hour, with the first deadline
	// exact end of the cooldown instead of adding another random scheduling gap.
	planned[0] = first.UTC()
	return planned, nil
}

// generatePlan spreads the configured deadlines across an hour using
// multi-round paired zero-sum random redistribution so consecutive intervals
// follow a natural human-like wide distribution (~122s..230s for 23/h) while
// strictly keeping every gap >= MinimumInterval and summing to CycleDuration.
func generatePlan(anchor time.Time, random RandomSource) ([]time.Time, error) {
	if random == nil {
		return nil, errors.New("random source is required")
	}
	if CycleDuration < minimumCycleDuration {
		return nil, errors.New("cycle duration is shorter than minimum intervals")
	}
	totalSeconds := int(CycleDuration / time.Second)
	baseSeconds := totalSeconds / CreationsPerCycle
	extraSeconds := totalSeconds - baseSeconds*CreationsPerCycle
	gaps := [CreationsPerCycle]time.Duration{}
	for index := range gaps {
		sec := baseSeconds
		if index < extraSeconds {
			sec++
		}
		gaps[index] = time.Duration(sec) * time.Second
	}
	minGap := MinimumInterval + 2*time.Second
	maxGap := 230 * time.Second
	if maxGap < time.Duration(baseSeconds+1)*time.Second {
		maxGap = time.Duration(baseSeconds+1) * time.Second
	}
	if minGap <= time.Duration(baseSeconds)*time.Second && CreationsPerCycle > 1 {
		const maxStepSeconds = 35
		rounds := CreationsPerCycle * 4
		for round := 0; round < rounds; round++ {
			src := random.IntN(CreationsPerCycle)
			if src < 0 || src >= CreationsPerCycle {
				return nil, fmt.Errorf("%w: %d", errInvalidRandom, src)
			}
			dstPick := random.IntN(CreationsPerCycle - 1)
			if dstPick < 0 || dstPick >= CreationsPerCycle-1 {
				return nil, fmt.Errorf("%w: %d", errInvalidRandom, dstPick)
			}
			dst := dstPick
			if dst >= src {
				dst++
			}
			canGive := int((gaps[src] - minGap) / time.Second)
			canTake := int((maxGap - gaps[dst]) / time.Second)
			transferMax := min(canGive, canTake, maxStepSeconds)
			if transferMax <= 0 {
				continue
			}
			pick := random.IntN(transferMax)
			if pick < 0 || pick >= transferMax {
				return nil, fmt.Errorf("%w: %d", errInvalidRandom, pick)
			}
			delta := time.Duration(pick+1) * time.Second
			gaps[src] -= delta
			gaps[dst] += delta
		}
	}
	planned := make([]time.Time, CreationsPerCycle)
	next := anchor.UTC()
	for index, gap := range gaps {
		next = next.Add(gap)
		planned[index] = next
	}
	return planned, nil
}

type defaultRandom struct{}

func (defaultRandom) IntN(n int) int { return randv2.IntN(n) }

func waitForInterval(ctx context.Context, interval time.Duration) bool {
	return waitForIntervalOrWake(ctx, interval, nil, nil)
}

func waitForIntervalOrWake(ctx context.Context, interval time.Duration, wakeCh, repoWake <-chan struct{}) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wakeCh:
		return true
	case <-repoWake:
		return true
	case <-timer.C:
		return true
	}
}

func (m *Manager) now() time.Time {
	return m.clock().UTC()
}

func validateAccountID(accountID int64) error {
	if accountID < 1 {
		return errInvalidAccountID
	}
	return nil
}

func failureMessage(err error) string {
	return diagnoseAliasCreationError(err).reason
}

func aliasCreationRequiresRateLimitCooldown(err error) bool {
	code := diagnoseAliasCreationError(err).code
	if code == "APPLE_CREATION_BUDGET_WAIT" {
		// Even when wrapped in creationChannelWaitError (no available channel
		// left), honor the exact rolling budget deadline instead of spinning.
		return true
	}
	var scoped interface{ CreationChannelScoped() bool }
	if errors.As(err, &scoped) && scoped.CreationChannelScoped() {
		// The channel ledger owns this pause; keep the other channel's slots.
		return false
	}
	// Keep the stable diagnostic-code path for callers that only expose a
	// classified error, but also inspect wrapped Apple causes. A reserve can
	// return a rate-limit response while a session checkpoint fails, in which
	// case hmesync joins the persistence error before APPLE_RATE_LIMITED.
	return code == "APPLE_RATE_LIMITED" || apple.IsRateLimited(err)
}

func localCreationBudgetRetryDelay(err error) time.Duration {
	var retry interface{ RetryDelay() time.Duration }
	if errors.As(err, &retry) && retry != nil {
		return retry.RetryDelay()
	}
	return MinimumInterval
}

func (m *Manager) logAutomaticScheduleError(
	ctx context.Context,
	accountID int64,
	operation string,
	stage domain.AliasCreationPhase,
	scheduledFor time.Time,
	err error,
) {
	attemptedAt := m.now()
	flow := m.newAliasCreationFlow(attemptedAt)
	flow.markStarted()
	var nextRunAt *time.Time
	if accountID > 0 && !scheduledFor.IsZero() {
		next := scheduledFor.UTC()
		nextRunAt = &next
	}
	startAttributes := aliasCreationTimingAttrs(scheduledFor, attemptedAt, nextRunAt)
	startAttributes = append(startAttributes, slog.String("schedule_action", aliasCreationScheduleAction(false, nextRunAt)))
	m.logAliasCreationFlow(
		context.WithoutCancel(ctx),
		slog.LevelDebug,
		"自动创建隐私邮箱计划处理开始",
		accountID,
		flow,
		"run_started",
		startAttributes...,
	)
	wrapped := aliasCreationScheduleDiagnosticError{cause: err}
	m.logAliasCreationFailureWithOperation(
		context.WithoutCancel(ctx),
		accountID,
		flow,
		stage,
		operation,
		wrapped,
		scheduledFor,
		attemptedAt,
		nextRunAt,
		false,
		false,
	)
}

func (m *Manager) logAutomaticScheduleCancellation(
	ctx context.Context,
	accountID int64,
	scheduledFor, attemptedAt time.Time,
) {
	flow := m.newAliasCreationFlow(m.now())
	nextRunAt := scheduledFor.UTC()
	m.logAliasCreationCancellationWithError(
		context.WithoutCancel(ctx),
		accountID,
		flow,
		domain.AliasCreationPhasePreparing,
		ctx.Err(),
		scheduledFor,
		attemptedAt,
		&nextRunAt,
	)
}

func safeAppleOperation(value string) string {
	value = strings.TrimSpace(value)
	switch value {
	case "sign in",
		"initialize sign in",
		"initialize SRP",
		"derive SRP proof",
		"complete SRP sign in",
		"decode SRP challenge",
		"decode SRP salt",
		"decode SRP public value",
		"federate Apple ID",
		"request two-factor code",
		"verify two-factor code",
		"complete two-factor authentication",
		"trust Apple session",
		"exchange Apple session token",
		"decode Apple account",
		"validate Apple session",
		"decode Apple session",
		"list Hide My Email aliases",
		"decode Hide My Email list",
		"update Hide My Email forwarding target",
		"decode update Hide My Email forwarding target",
		"generate Hide My Email alias",
		"decode generate Hide My Email alias",
		"decode generated Hide My Email alias",
		"reserve Hide My Email alias",
		"decode reserve Hide My Email alias",
		"decode reserved Hide My Email alias",
		"deactivate Hide My Email alias",
		"decode deactivate Hide My Email alias",
		"delete Hide My Email alias",
		"decode delete Hide My Email alias",
		"create Hide My Email alias",
		"account GET /account/manage/gs/ws/token",
		"account GET /account/manage",
		"account GET /account/manage/forwardemail",
		"account refresh backoff",
		"account POST /account/manage/email/private/add",
		"account PUT /account/manage/email/private/add/complete",
		"reserve alias":
		return value
	default:
		return "unknown"
	}
}

func appleServiceCodeFingerprint(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])[:appleServiceCodeFingerprintHexLength], true
}
