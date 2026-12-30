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

// CreationPolicyResolver resolves the effective per-account alias creation
// cadence policy. Failures or invalid policies fail closed to
// domain.DefaultCreationCadencePolicy().
type CreationPolicyResolver func(ctx context.Context, accountID int64, now time.Time) (domain.CreationCadencePolicy, error)

func WithCreationPolicyResolver(resolver CreationPolicyResolver) Option {
	return func(m *Manager) error {
		m.SetCreationPolicyResolver(resolver)
		return nil
	}
}

func (m *Manager) SetCreationPolicyResolver(resolver CreationPolicyResolver) {
	if m == nil {
		return
	}
	m.policyMu.Lock()
	m.policyResolver = resolver
	m.policyMu.Unlock()
}

func (m *Manager) getCreationPolicyResolver() CreationPolicyResolver {
	if m == nil {
		return nil
	}
	m.policyMu.RLock()
	resolver := m.policyResolver
	m.policyMu.RUnlock()
	return resolver
}

func (m *Manager) effectivePolicy(ctx context.Context, accountID int64, now time.Time) domain.CreationCadencePolicy {
	def := domain.DefaultCreationCadencePolicy()
	resolver := m.getCreationPolicyResolver()
	if resolver == nil || accountID < 1 {
		return def
	}
	if ctx == nil {
		ctx = context.Background()
	}
	policy, err := resolver(ctx, accountID, now.UTC())
	if err != nil {
		if m.logger != nil {
			m.logger.Warn("resolve account creation cadence policy failed, falling back to default policy",
				"account_id", accountID,
				"error", err,
			)
		}
		return def
	}
	if err := policy.Validate(); err != nil {
		if m.logger != nil {
			m.logger.Warn("invalid account creation cadence policy, falling back to default policy",
				"account_id", accountID,
				"error", err,
			)
		}
		return def
	}
	return policy
}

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
	policyMu            sync.RWMutex
	policyResolver      CreationPolicyResolver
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

// RefreshEffectiveSchedules smoothly aligns all enabled persisted schedules
// with their current effective per-account cadence policy at startup (e.g.
// migrating legacy 23/h plans to 30/h mature optimal or back to conservative
// 23/h) while strictly skipping accounts in active cooldown/error pauses and
// never shortening existing next_run_at or minimum-interval floors.
func (m *Manager) RefreshEffectiveSchedules(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		return errors.New("context is required")
	}
	if lister, ok := m.repo.(interface {
		ListAliasCreationSchedules(context.Context) ([]domain.AliasCreationSchedule, error)
	}); ok {
		schedules, err := lister.ListAliasCreationSchedules(ctx)
		if err != nil {
			return fmt.Errorf("list alias creation schedules: %w", err)
		}
		return m.refreshSchedules(ctx, schedules)
	}
	if lister, ok := m.repo.(interface {
		ListEnabledAliasCreationSchedules(context.Context) ([]domain.AliasCreationSchedule, error)
	}); ok {
		schedules, err := lister.ListEnabledAliasCreationSchedules(ctx)
		if err != nil {
			return fmt.Errorf("list enabled alias creation schedules: %w", err)
		}
		return m.refreshSchedules(ctx, schedules)
	}
	if accountLister, ok := m.repo.(interface {
		ListEnabledAccounts(context.Context) ([]domain.Account, error)
	}); ok {
		accounts, err := accountLister.ListEnabledAccounts(ctx)
		if err != nil {
			return fmt.Errorf("list enabled accounts for schedule refresh: %w", err)
		}
		ids := make([]int64, 0, len(accounts))
		for _, account := range accounts {
			if account.Enabled && account.ID > 0 {
				ids = append(ids, account.ID)
			}
		}
		return m.refreshSchedulesForAccounts(ctx, ids)
	}
	if accountLister, ok := m.repo.(interface {
		ListAccounts(context.Context) ([]domain.Account, error)
	}); ok {
		accounts, err := accountLister.ListAccounts(ctx)
		if err != nil {
			return fmt.Errorf("list accounts for schedule refresh: %w", err)
		}
		ids := make([]int64, 0, len(accounts))
		for _, account := range accounts {
			if account.Enabled && account.ID > 0 {
				ids = append(ids, account.ID)
			}
		}
		return m.refreshSchedulesForAccounts(ctx, ids)
	}
	return nil
}

// RefreshCanarySchedules smoothly aligns persisted schedules for the given
// account IDs with their effective per-account cadence policy at startup.
// Accounts not in accountIDs and ScheduleCadenceVersion are untouched.
func (m *Manager) RefreshCanarySchedules(ctx context.Context, accountIDs []int64) error {
	return m.refreshSchedulesForAccounts(ctx, accountIDs)
}

func (m *Manager) refreshSchedulesForAccounts(ctx context.Context, accountIDs []int64) error {
	if m == nil || len(accountIDs) == 0 {
		return nil
	}
	if ctx == nil {
		return errors.New("context is required")
	}
	seen := make(map[int64]struct{}, len(accountIDs))
	ids := make([]int64, 0, len(accountIDs))
	for _, accountID := range accountIDs {
		if accountID < 1 {
			continue
		}
		if _, ok := seen[accountID]; ok {
			continue
		}
		seen[accountID] = struct{}{}
		ids = append(ids, accountID)
	}
	if len(ids) == 0 {
		return nil
	}
	if batchRepo, ok := m.repo.(interface {
		ListAliasCreationSchedulesByAccountIDs(context.Context, []int64) (map[int64]domain.AliasCreationSchedule, error)
	}); ok {
		rows, err := batchRepo.ListAliasCreationSchedulesByAccountIDs(ctx, ids)
		if err != nil {
			return fmt.Errorf("read alias creation schedules: %w", err)
		}
		schedules := make([]domain.AliasCreationSchedule, 0, len(rows))
		for _, accountID := range ids {
			if schedule, exists := rows[accountID]; exists {
				schedules = append(schedules, schedule)
			}
		}
		return m.refreshSchedules(ctx, schedules)
	}
	refreshed := false
	for _, accountID := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		schedule, err := m.repo.GetAliasCreationSchedule(ctx, accountID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read alias creation schedule for account %d: %w", accountID, err)
		}
		changed, err := m.refreshSchedule(ctx, schedule)
		if err != nil {
			return err
		}
		if changed {
			refreshed = true
		}
	}
	if refreshed {
		m.Wake()
	}
	return nil
}

func (m *Manager) refreshSchedules(ctx context.Context, schedules []domain.AliasCreationSchedule) error {
	if m == nil || len(schedules) == 0 {
		return nil
	}
	if ctx == nil {
		return errors.New("context is required")
	}
	seen := make(map[int64]struct{}, len(schedules))
	refreshed := false
	for _, schedule := range schedules {
		if err := ctx.Err(); err != nil {
			return err
		}
		if schedule.AccountID < 1 {
			continue
		}
		if _, ok := seen[schedule.AccountID]; ok {
			continue
		}
		seen[schedule.AccountID] = struct{}{}
		changed, err := m.refreshSchedule(ctx, schedule)
		if err != nil {
			return err
		}
		if changed {
			refreshed = true
		}
	}
	if refreshed {
		m.Wake()
	}
	return nil
}

func (m *Manager) refreshSchedule(ctx context.Context, schedule domain.AliasCreationSchedule) (bool, error) {
	if !schedule.Enabled || schedule.NextRunAt == nil || schedule.AccountID < 1 {
		return false, nil
	}
	accountID := schedule.AccountID
	now := m.now()
	expected := schedule.NextRunAt.UTC()

	// Preserve active rate-limit/budget cooldowns and recorded error/risk
	// backoff windows untouched.
	if IsRateLimitStatus(schedule.LastError) {
		return false, nil
	}
	if strings.TrimSpace(schedule.LastError) != "" && expected.After(now) {
		return false, nil
	}
	// Let processDue's overdue rebuild path handle deeply overdue schedules so
	// restarts after downtime do not bunch accounts at `now`.
	if m.overdueGrace > 0 && now.Sub(expected) > m.overdueGrace {
		return false, nil
	}
	if reader, ok := m.repo.(interface {
		GetAccountSelfHealState(context.Context, int64) (string, error)
	}); ok {
		if state, stateErr := reader.GetAccountSelfHealState(ctx, accountID); stateErr == nil {
			switch state {
			case "quarantined", "probing", "manual_required":
				return false, nil
			}
		}
	}

	policy := m.effectivePolicy(ctx, accountID, now)
	minInterval := policy.EffectiveMinInterval()
	effectiveGap := minInterval
	if _, hasPacing := m.repo.(pacingRepository); hasPacing {
		interval, cooldownUntil, err := m.pacingIntervalForPolicy(ctx, accountID, now, policy)
		if err != nil {
			if m.logger != nil {
				m.logger.Warn("read account pacing during schedule refresh failed, skipping account",
					"account_id", accountID,
					"error", err,
				)
			}
			return false, nil
		}
		if cooldownUntil != nil && cooldownUntil.After(now) {
			return false, nil
		}
		if interval > effectiveGap {
			effectiveGap = interval
		}
	}

	future := futurePlanIncludingCurrent(schedule.PlannedAt, expected)
	if !scheduleNeedsPolicyRefresh(future, policy, schedule.LastAttemptedAt, effectiveGap) {
		return false, nil
	}

	first := expected
	if first.Before(now) {
		first = now
	}
	if schedule.LastAttemptedAt != nil {
		if earliest := schedule.LastAttemptedAt.UTC().Add(effectiveGap); first.Before(earliest) {
			first = earliest
		}
	}
	planned, err := m.newPlanStartingAtFor(first, policy)
	if err != nil {
		return false, fmt.Errorf("build schedule for account %d: %w", accountID, err)
	}
	changed, err := m.repo.RescheduleAliasCreation(ctx, accountID, expected, planned, now)
	if err != nil {
		return false, fmt.Errorf("refresh schedule for account %d: %w", accountID, err)
	}
	return changed, nil
}

// scheduleNeedsPolicyRefresh decides whether a remaining persisted plan must be
// rebuilt on startup/policy refresh without disturbing an in-progress cycle
// already running under the same effective cadence policy.
func scheduleNeedsPolicyRefresh(future []time.Time, policy domain.CreationCadencePolicy, lastAttempted *time.Time, effectiveGap time.Duration) bool {
	if len(future) == 0 {
		return false
	}
	minInterval := policy.EffectiveMinInterval()
	if !validPlanFor(future, minInterval) {
		return true
	}
	if lastAttempted != nil && future[0].Before(lastAttempted.UTC().Add(effectiveGap)) {
		return true
	}
	targetSlots := policy.HourlyLimit()
	// More remaining slots than the target hourly limit clearly belongs to a faster legacy plan.
	if len(future) > targetSlots {
		return true
	}
	// A single remaining slot will finish shortly and naturally rebuild via planAfterClaimFor.
	if len(future) < 2 {
		return false
	}
	// Detect a slower legacy plan (e.g. 23/h ~156.5s avg gap when upgrading to 30/h ~120s avg gap)
	// without resetting a healthy in-progress cycle of the current policy.
	avgGap := future[len(future)-1].Sub(future[0]) / time.Duration(len(future)-1)
	targetAvg := time.Hour / time.Duration(targetSlots)
	return avgGap > targetAvg+targetAvg/6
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
		planned, planErr := m.newInitialPlanFor(now, m.effectivePolicy(ctx, accountID, now))
		if planErr != nil {
			return domain.AliasCreationSchedule{}, planErr
		}
		if err := m.repo.EnableAliasCreation(ctx, accountID, planned, now); err != nil {
			return domain.AliasCreationSchedule{}, fmt.Errorf("enable alias creation: %w", err)
		}
		m.Wake()
	} else {
		if err := m.repo.DisableAliasCreation(ctx, accountID, now); err != nil {
			return domain.AliasCreationSchedule{}, fmt.Errorf("disable alias creation: %w", err)
		}
		// Manual pause clears any stale automatic failure message so the UI
		// distinguishes an operator pause from an error-triggered pause.
		if clearer, ok := m.repo.(interface {
			ClearAliasCreationError(context.Context, int64, time.Time) error
		}); ok {
			_ = clearer.ClearAliasCreationError(ctx, accountID, now)
		}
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
	case "APPLE_LOGIN_REQUIRED", "APPLE_SESSION_EXPIRED",
		"APPLE_ACCOUNT_LOGIN_REQUIRED", "APPLE_ACCOUNT_SESSION_EXPIRED",
		"APPLE_HME_AUTH_FAILED", "APPLE_FLOW_EXPIRED", "APPLE_VERIFICATION_INVALID":
		return true
	default:
		return false
	}
}

func enforceMinIntervalInPlace(planned []time.Time, firstEarliest time.Time) {
	enforceMinIntervalInPlaceFor(planned, firstEarliest, MinimumInterval)
}

func enforceMinIntervalInPlaceFor(planned []time.Time, firstEarliest time.Time, minInterval time.Duration) {
	if len(planned) == 0 {
		return
	}
	if minInterval <= 0 {
		minInterval = MinimumInterval
	}
	if planned[0].Before(firstEarliest) {
		planned[0] = firstEarliest.UTC()
	}
	for i := 1; i < len(planned); i++ {
		minNext := planned[i-1].Add(minInterval)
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
	return m.correctPlanAfterClaimFor(ctx, accountID, planned, actualAt, m.effectivePolicy(ctx, accountID, actualAt))
}

func (m *Manager) correctPlanAfterClaimFor(
	ctx context.Context,
	accountID int64,
	planned []time.Time,
	actualAt time.Time,
	policy domain.CreationCadencePolicy,
) (bool, []time.Time, error) {
	if len(planned) == 0 {
		return true, nil, nil
	}
	minInterval := policy.EffectiveMinInterval()
	earliest := actualAt.Add(minInterval)
	if !planned[0].Before(earliest) {
		return true, append([]time.Time(nil), planned...), nil
	}
	adjusted := append([]time.Time(nil), planned...)
	enforceMinIntervalInPlaceFor(adjusted, earliest, minInterval)
	changed, err := m.repo.RescheduleAliasCreation(ctx, accountID, planned[0], adjusted, actualAt)
	if err != nil || !changed {
		return changed, nil, err
	}
	return true, adjusted, nil
}

func (m *Manager) planAfterClaim(ctx context.Context, schedule domain.AliasCreationSchedule, expected, attemptedAt time.Time) ([]time.Time, error) {
	return m.planAfterClaimFor(ctx, schedule, expected, attemptedAt, m.effectivePolicy(ctx, schedule.AccountID, attemptedAt))
}

func (m *Manager) planAfterClaimFor(
	ctx context.Context,
	schedule domain.AliasCreationSchedule,
	expected, attemptedAt time.Time,
	policy domain.CreationCadencePolicy,
) ([]time.Time, error) {
	minInterval := policy.EffectiveMinInterval()
	remaining := futurePlan(schedule.PlannedAt, expected)
	if len(remaining) > policy.HourlyLimit()-1 || !validPlanFor(remaining, minInterval) {
		remaining = nil
	}
	if len(remaining) == 0 {
		// Anchor the next hourly cycle at expected (when not overdue) so clock
		// jitter/RPC latency never accumulates positive drift across cycles.
		anchor := expected
		if attemptedAt.After(anchor) && attemptedAt.Sub(anchor) > m.overdueGrace {
			anchor = attemptedAt
		}
		planned, err := m.newPlanFor(anchor, policy)
		if err != nil {
			return nil, err
		}
		enforceMinIntervalInPlaceFor(planned, attemptedAt.Add(minInterval), minInterval)
		m.applyWarmupToPlanForPolicy(ctx, schedule.AccountID, planned, attemptedAt, policy)
		return planned, nil
	}
	baseGap := remaining[0].Sub(expected)
	interval, _, err := m.pacingIntervalForBasePolicy(ctx, schedule.AccountID, baseGap, attemptedAt, policy)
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
			// violating minInterval from attemptedAt.
			target := expected.Add(interval)
			if floor := attemptedAt.Add(minInterval); target.Before(floor) {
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
			// minInterval from attemptedAt (zero cumulative forward drift).
			enforceMinIntervalInPlaceFor(remaining, attemptedAt.Add(minInterval), minInterval)
		}
		m.applyWarmupToPlanForPolicy(ctx, schedule.AccountID, remaining, attemptedAt, policy)
		return remaining, nil
	}
	enforceMinIntervalInPlaceFor(remaining, attemptedAt.Add(minInterval), minInterval)
	m.applyWarmupToPlanForPolicy(ctx, schedule.AccountID, remaining, attemptedAt, policy)
	return remaining, nil
}

func (m *Manager) shiftCurrentPlan(schedule domain.AliasCreationSchedule, expected, earliest time.Time) ([]time.Time, error) {
	return m.shiftCurrentPlanFor(schedule, expected, earliest, domain.DefaultCreationCadencePolicy())
}

func (m *Manager) shiftCurrentPlanFor(schedule domain.AliasCreationSchedule, expected, earliest time.Time, policy domain.CreationCadencePolicy) ([]time.Time, error) {
	minInterval := policy.EffectiveMinInterval()
	planned := append([]time.Time(nil), schedule.PlannedAt...)
	if len(planned) == 0 {
		return m.newPlanFor(earliest.Add(-minInterval), policy)
	}
	planned = futurePlanIncludingCurrent(planned, expected)
	if len(planned) == 0 || len(planned) > policy.HourlyLimit() || !validPlanFor(planned, minInterval) {
		return m.newPlanFor(earliest.Add(-minInterval), policy)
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
	return m.deferCurrentSlotToFor(schedule, expected, earliest, domain.DefaultCreationCadencePolicy())
}

func (m *Manager) deferCurrentSlotToFor(schedule domain.AliasCreationSchedule, expected, earliest time.Time, policy domain.CreationCadencePolicy) ([]time.Time, error) {
	minInterval := policy.EffectiveMinInterval()
	planned := append([]time.Time(nil), schedule.PlannedAt...)
	if len(planned) == 0 {
		return m.newPlanStartingAtFor(earliest, policy)
	}
	planned = futurePlanIncludingCurrent(planned, expected)
	if len(planned) == 0 || len(planned) > policy.HourlyLimit() || !validPlanFor(planned, minInterval) {
		return m.newPlanStartingAtFor(earliest, policy)
	}
	enforceMinIntervalInPlaceFor(planned, earliest, minInterval)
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
	return validPlanFor(planned, MinimumInterval)
}

func validPlanFor(planned []time.Time, minInterval time.Duration) bool {
	if len(planned) == 0 {
		return true
	}
	if minInterval <= 0 {
		minInterval = MinimumInterval
	}
	for index := 1; index < len(planned); index++ {
		if planned[index].Sub(planned[index-1]) < minInterval {
			return false
		}
	}
	return true
}

func (m *Manager) newPlan(anchor time.Time) ([]time.Time, error) {
	return m.newPlanFor(anchor, domain.DefaultCreationCadencePolicy())
}

func (m *Manager) newPlanFor(anchor time.Time, policy domain.CreationCadencePolicy) ([]time.Time, error) {
	m.randomMu.Lock()
	defer m.randomMu.Unlock()
	return generatePlanForPolicy(anchor, m.random, policy)
}

// newInitialPlan seeds a fresh cycle whose first deadline runs ~30s earlier
// (still strictly > MinimumInterval) so the last slot completes ~30s before
// the 60-minute boundary while every subsequent cycle spans a full 3600s.
func (m *Manager) newInitialPlan(anchor time.Time) ([]time.Time, error) {
	return m.newInitialPlanFor(anchor, domain.DefaultCreationCadencePolicy())
}

func (m *Manager) newInitialPlanFor(anchor time.Time, policy domain.CreationCadencePolicy) ([]time.Time, error) {
	planned, err := m.newPlanFor(anchor, policy)
	if err != nil {
		return nil, err
	}
	lead := initialPlanLead
	minFirst := anchor.UTC().Add(policy.EffectiveMinInterval() + 4*time.Second)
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
	return m.newPlanStartingAtFor(first, domain.DefaultCreationCadencePolicy())
}

func (m *Manager) newPlanStartingAtFor(first time.Time, policy domain.CreationCadencePolicy) ([]time.Time, error) {
	planned, err := m.newPlanFor(first, policy)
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
	return generatePlanForPolicy(anchor, random, domain.DefaultCreationCadencePolicy())
}

// generatePlanForPolicy spreads the policy's configured hourly deadlines across
// an hour using multi-round paired zero-sum random redistribution so
// consecutive intervals follow a natural human-like distribution while strictly
// keeping every gap >= policy.EffectiveMinInterval() (and respecting per-channel
// ChannelMinGap and half-hour sub-window limits when configured) and summing to
// CycleDuration.
func generatePlanForPolicy(anchor time.Time, random RandomSource, policy domain.CreationCadencePolicy) ([]time.Time, error) {
	if random == nil {
		return nil, errors.New("random source is required")
	}
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	count := policy.HourlyLimit()
	minInterval := policy.EffectiveMinInterval()
	if CycleDuration < time.Duration(count)*minInterval {
		return nil, errors.New("cycle duration is shorter than minimum intervals")
	}
	totalSeconds := int(CycleDuration / time.Second)
	baseSeconds := totalSeconds / count
	extraSeconds := totalSeconds - baseSeconds*count
	gaps := make([]time.Duration, count)
	for index := range gaps {
		sec := baseSeconds
		if index < extraSeconds {
			sec++
		}
		gaps[index] = time.Duration(sec) * time.Second
	}
	minGap := minInterval + 2*time.Second
	maxGap := 230 * time.Second
	if count > CreationsPerCycle {
		maxGap = max(
			time.Duration(baseSeconds+1)*time.Second,
			min(230*time.Second, time.Duration(baseSeconds*3/2)*time.Second),
		)
	} else if maxGap < time.Duration(baseSeconds+1)*time.Second {
		maxGap = time.Duration(baseSeconds+1) * time.Second
	}
	channelConstrained := policy.ChannelMinGap > 0 || policy.AccountHalfHour > 0 || policy.WebHalfHour > 0
	var slotChannels []string
	var minGaps []time.Duration
	var acctHalfHourMinSpan, webHalfHourMinSpan time.Duration
	if channelConstrained {
		slotChannels = scheduledSlotChannels(policy)
		minGaps = computeSlotMinGaps(slotChannels, minGap, policy.ChannelMinGap, baseSeconds)
		if err := ensureInitialGapsRespectMinGaps(gaps, minGaps); err != nil {
			return nil, err
		}
		if policy.WebHalfHour > 0 && policy.WebHalfHour*2 == policy.WebHourly {
			rebalanceEqualChannelSegments(
				gaps,
				minGaps,
				slotChannels,
				domain.AutoLoginChannelICloudWeb,
				minInterval,
				policy.ChannelMinGap,
				maxGap,
			)
		}
		const halfHourWindow = 30 * time.Minute
		const halfHourSlack = 15 * time.Second
		if policy.AccountHalfHour > 0 {
			if baseSpan, ok := channelHalfHourMinSpan(gaps, slotChannels, domain.AutoLoginChannelAppleAccount, policy.AccountHalfHour); ok {
				target := halfHourWindow
				if policy.AccountHalfHour*2 > policy.AccountHourly {
					target = halfHourWindow + halfHourSlack
				}
				if baseSpan < target {
					target = baseSpan
				}
				acctHalfHourMinSpan = target
			}
		}
		if policy.WebHalfHour > 0 {
			if baseSpan, ok := channelHalfHourMinSpan(gaps, slotChannels, domain.AutoLoginChannelICloudWeb, policy.WebHalfHour); ok {
				target := halfHourWindow
				if policy.WebHalfHour*2 > policy.WebHourly {
					target = halfHourWindow + halfHourSlack
				}
				if baseSpan < target {
					target = baseSpan
				}
				webHalfHourMinSpan = target
			}
		}
	}
	if minGap <= time.Duration(baseSeconds)*time.Second && count > 1 {
		const maxStepSeconds = 35
		rounds := count * 4
		for round := 0; round < rounds; round++ {
			src := random.IntN(count)
			if src < 0 || src >= count {
				return nil, fmt.Errorf("%w: %d", errInvalidRandom, src)
			}
			dstPick := random.IntN(count - 1)
			if dstPick < 0 || dstPick >= count-1 {
				return nil, fmt.Errorf("%w: %d", errInvalidRandom, dstPick)
			}
			dst := dstPick
			if dst >= src {
				dst++
			}
			srcFloor := minGap
			if len(minGaps) == count {
				srcFloor = minGaps[src]
			}
			canGive := int((gaps[src] - srcFloor) / time.Second)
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
			if channelConstrained {
				if acctHalfHourMinSpan > 0 {
					if span, ok := channelHalfHourMinSpan(gaps, slotChannels, domain.AutoLoginChannelAppleAccount, policy.AccountHalfHour); ok && span < acctHalfHourMinSpan {
						gaps[src] += delta
						gaps[dst] -= delta
						continue
					}
				}
				if webHalfHourMinSpan > 0 {
					if span, ok := channelHalfHourMinSpan(gaps, slotChannels, domain.AutoLoginChannelICloudWeb, policy.WebHalfHour); ok && span < webHalfHourMinSpan {
						gaps[src] += delta
						gaps[dst] -= delta
						continue
					}
				}
			}
		}
	}
	planned := make([]time.Time, count)
	next := anchor.UTC()
	for index, gap := range gaps {
		next = next.Add(gap)
		planned[index] = next
	}
	return planned, nil
}

func scheduledSlotChannels(policy domain.CreationCadencePolicy) []string {
	count := policy.HourlyLimit()
	channels := make([]string, count)
	baseCtx := context.Background()
	for slot := 0; slot < count; slot++ {
		channels[slot] = domain.ScheduledCreationChannel(domain.WithScheduledCreationSlotPolicy(baseCtx, slot, policy))
	}
	return channels
}

// computeSlotMinGaps derives per-slot minimum intervals so consecutive slots
// assigned to the same channel (including cross-cycle slot 0 following slot
// count-1) stay above ChannelMinGap plus execution phase headroom.
func computeSlotMinGaps(slotChannels []string, baseMinGap, channelMinGap time.Duration, baseSeconds int) []time.Duration {
	count := len(slotChannels)
	floors := make([]time.Duration, count)
	for i := range floors {
		floors[i] = baseMinGap
	}
	if channelMinGap <= 0 || count == 0 {
		return floors
	}
	const channelExecutionHeadroom = 4 * time.Second
	sameChannelFloor := max(baseMinGap, channelMinGap+channelExecutionHeadroom)
	assign := func(floor time.Duration) time.Duration {
		var total time.Duration
		for i := 0; i < count; i++ {
			prev := (i - 1 + count) % count
			if slotChannels[i] == slotChannels[prev] {
				floors[i] = floor
			} else {
				floors[i] = baseMinGap
			}
			total += floors[i]
		}
		return total
	}
	if assign(sameChannelFloor) > CycleDuration {
		clamped := max(baseMinGap, time.Duration(baseSeconds)*time.Second)
		if assign(clamped) > CycleDuration {
			assign(baseMinGap)
		}
	}
	return floors
}

func ensureInitialGapsRespectMinGaps(gaps, minGaps []time.Duration) error {
	if len(gaps) == 0 || len(gaps) != len(minGaps) {
		return nil
	}
	needsAdjust := false
	var floorSum time.Duration
	for i := range gaps {
		floorSum += minGaps[i]
		if gaps[i] < minGaps[i] {
			needsAdjust = true
		}
	}
	if !needsAdjust {
		return nil
	}
	if floorSum > CycleDuration {
		return errors.New("cycle duration is shorter than per-channel minimum intervals")
	}
	spare := CycleDuration - floorSum
	perSlot := spare / time.Duration(len(gaps))
	rem := spare - perSlot*time.Duration(len(gaps))
	for i := range gaps {
		gaps[i] = minGaps[i] + perSlot
	}
	if rem > 0 {
		// Distribute remaining nanoseconds (sub-second + remainder) exactly so
		// sum(gaps) == CycleDuration even when minInterval has fractional seconds.
		wholeRemSec := int(rem / time.Second)
		subSec := rem - time.Duration(wholeRemSec)*time.Second
		for i := 0; i < wholeRemSec; i++ {
			gaps[i%len(gaps)] += time.Second
		}
		if subSec > 0 {
			gaps[len(gaps)-1] += subSec
		}
	}
	return nil
}

// rebalanceEqualChannelSegments balances inter-slot segments for channel (such
// as 4 icloud_web slots with WebHalfHour=2 over an odd slot count like 31 or
// 29) so every rolling half-hour window spans >= 30m while preserving
// sum(gaps) == CycleDuration and hard minInterval/ChannelMinGap bounds. Equal
// segments are chosen whenever feasible; when an asymmetric slot segment
// exceeds CycleDuration/segCount (for example 25+4@120s with 8/7/7/7 segments),
// paired half-cycle targets (960/840/960/840s) keep every consecutive pair at
// exactly 1800s. When soft headroom (+2s/+4s) is infeasible, it relaxes only
// the extra headroom down to the hard minInterval/ChannelMinGap floors and
// clamps minGaps accordingly.
func rebalanceEqualChannelSegments(
	gaps, minGaps []time.Duration,
	channels []string,
	channel string,
	hardMinInterval, hardChannelMinGap, maxGap time.Duration,
) {
	n := len(gaps)
	if n == 0 || len(minGaps) != n || len(channels) != n {
		return
	}
	var positions []int
	for i, ch := range channels {
		if ch == channel {
			positions = append(positions, i)
		}
	}
	segCount := len(positions)
	if segCount < 2 {
		return
	}
	// Each segment k covers indices from (positions[k-1]+1)%n .. positions[k]
	// inclusive (wrapping around from the last channel slot to the first).
	segments := make([][]int, segCount)
	for k, end := range positions {
		start := (positions[(k-1+segCount)%segCount] + 1) % n
		idx := start
		for {
			segments[k] = append(segments[k], idx)
			if idx == end {
				break
			}
			idx = (idx + 1) % n
		}
	}
	computeSegmentTargets := func(floors []time.Duration) ([]time.Duration, bool) {
		segFloors := make([]time.Duration, segCount)
		segCaps := make([]time.Duration, segCount)
		for k, seg := range segments {
			for _, idx := range seg {
				segFloors[k] += floors[idx]
				segCaps[k] += maxGap
			}
			if segFloors[k] > segCaps[k] {
				return nil, false
			}
		}
		if segCount%2 != 0 {
			baseSeg := CycleDuration / time.Duration(segCount)
			remSeg := CycleDuration - baseSeg*time.Duration(segCount)
			targets := make([]time.Duration, segCount)
			for k := range targets {
				target := baseSeg
				if k == segCount-1 {
					target += remSeg
				}
				if target < segFloors[k] || target > segCaps[k] {
					return nil, false
				}
				targets[k] = target
			}
			return targets, true
		}
		// For even segCount == 2*h, every consecutive h-segment rolling window
		// spans >= CycleDuration/2 iff opposite segments match (T[g] == T[g+h])
		// and sum(T[0..h-1]) == CycleDuration/2. Water-filling from paired floors
		// yields equal segments whenever feasible and minimally skewed paired
		// targets when an asymmetric segment floor exceeds CycleDuration/segCount.
		h := segCount / 2
		halfCycle := CycleDuration / 2
		gFloor := make([]time.Duration, h)
		gCap := make([]time.Duration, h)
		var sumFloor, sumCap time.Duration
		for g := 0; g < h; g++ {
			gFloor[g] = max(segFloors[g], segFloors[g+h])
			gCap[g] = min(segCaps[g], segCaps[g+h])
			if gFloor[g] > gCap[g] {
				return nil, false
			}
			sumFloor += gFloor[g]
			sumCap += gCap[g]
		}
		if sumFloor > halfCycle || sumCap < halfCycle {
			return nil, false
		}
		gTarget := make([]time.Duration, h)
		copy(gTarget, gFloor)
		spare := halfCycle - sumFloor
		const maxDur = time.Duration(1<<63 - 1)
		for spare > 0 {
			minVal := maxDur
			nextLevel := maxDur
			for g := 0; g < h; g++ {
				if gTarget[g] >= gCap[g] {
					continue
				}
				if gTarget[g] < minVal {
					nextLevel = minVal
					minVal = gTarget[g]
				} else if gTarget[g] > minVal && gTarget[g] < nextLevel {
					nextLevel = gTarget[g]
				}
			}
			if minVal == maxDur {
				return nil, false
			}
			active := make([]int, 0, h)
			stepLimit := nextLevel
			for g := 0; g < h; g++ {
				if gTarget[g] == minVal && gTarget[g] < gCap[g] {
					active = append(active, g)
					if gCap[g] < stepLimit {
						stepLimit = gCap[g]
					}
				}
			}
			activeCount := time.Duration(len(active))
			maxRaise := stepLimit - minVal
			if stepLimit != maxDur && maxRaise <= spare/activeCount {
				for _, g := range active {
					gTarget[g] += maxRaise
				}
				spare -= maxRaise * activeCount
			} else {
				each := spare / activeCount
				rem := spare - each*activeCount
				for idx, g := range active {
					gTarget[g] += each
					if time.Duration(idx) < rem {
						gTarget[g]++
					}
				}
				spare = 0
			}
		}
		targets := make([]time.Duration, segCount)
		for g := 0; g < h; g++ {
			targets[g] = gTarget[g]
			targets[g+h] = gTarget[g]
		}
		return targets, true
	}
	buildCandidate := func(floors []time.Duration) ([]time.Duration, bool) {
		targets, ok := computeSegmentTargets(floors)
		if !ok {
			return nil, false
		}
		candidate := make([]time.Duration, n)
		for k, seg := range segments {
			target := targets[k]
			var floorSum, capSum time.Duration
			for _, idx := range seg {
				floorSum += floors[idx]
				capSum += maxGap
			}
			if target < floorSum || target > capSum {
				return nil, false
			}
			for _, idx := range seg {
				candidate[idx] = floors[idx]
			}
			spare := target - floorSum
			// First distribute whole seconds evenly without exceeding maxGap.
			wholeSec := int(spare / time.Second)
			subSec := spare - time.Duration(wholeSec)*time.Second
			for wholeSec > 0 {
				progressed := false
				for _, idx := range seg {
					if wholeSec == 0 {
						break
					}
					if candidate[idx]+time.Second <= maxGap {
						candidate[idx] += time.Second
						wholeSec--
						progressed = true
					}
				}
				if !progressed {
					break
				}
			}
			remaining := time.Duration(wholeSec)*time.Second + subSec
			for remaining > 0 {
				progressed := false
				for _, idx := range seg {
					if remaining == 0 {
						break
					}
					room := maxGap - candidate[idx]
					if room <= 0 {
						continue
					}
					add := min(room, remaining)
					candidate[idx] += add
					remaining -= add
					progressed = true
				}
				if !progressed {
					return nil, false
				}
			}
		}
		return candidate, true
	}

	if candidate, ok := buildCandidate(minGaps); ok {
		copy(gaps, candidate)
		return
	}
	// Soft headroom (+2s/+4s) exceeded a segment target; retry using hard
	// policy floors (minInterval / ChannelMinGap) and clamp minGaps to match.
	hardFloors := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		floor := hardMinInterval
		prev := (i - 1 + n) % n
		if hardChannelMinGap > 0 && channels[i] == channels[prev] && hardChannelMinGap > floor {
			floor = hardChannelMinGap
		}
		if floor > minGaps[i] {
			floor = minGaps[i]
		}
		hardFloors[i] = floor
	}
	if candidate, ok := buildCandidate(hardFloors); ok {
		copy(gaps, candidate)
		for i := range minGaps {
			if candidate[i] < minGaps[i] {
				minGaps[i] = candidate[i]
			}
		}
	}
}

func channelHalfHourMinSpan(gaps []time.Duration, channels []string, channel string, halfHourLimit int) (time.Duration, bool) {
	if halfHourLimit <= 0 || len(gaps) == 0 || len(gaps) != len(channels) {
		return 0, false
	}
	n := len(gaps)
	times := make([]time.Duration, 0, n*2)
	var cursor time.Duration
	for pass := 0; pass < 2; pass++ {
		for i := 0; i < n; i++ {
			cursor += gaps[i]
			if channels[i] == channel {
				times = append(times, cursor)
			}
		}
	}
	perCycle := len(times) / 2
	if perCycle < halfHourLimit {
		return 0, false
	}
	var minSpan time.Duration
	for i := 0; i < perCycle; i++ {
		span := times[i+halfHourLimit] - times[i]
		if i == 0 || span < minSpan {
			minSpan = span
		}
	}
	return minSpan, true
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
