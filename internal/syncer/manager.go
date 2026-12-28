package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
)

type Repository interface {
	ListEnabledAccounts(context.Context) ([]domain.Account, error)
	GetAccount(context.Context, int64) (domain.Account, error)
	ListEnabledAliasesByAccount(context.Context, int64) ([]domain.Alias, error)
	ListMailboxSnapshotPositions(context.Context, int64) (map[int64]domain.MailboxSnapshotPosition, error)
	GetIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error)
	ApplyMailboxSync(context.Context, int64, time.Time, []domain.Alias, domain.MailboxSyncResult, time.Time) error
	RecordMailboxSyncFailure(context.Context, int64, time.Time, string, time.Time) error
}

type CredentialCipher interface {
	Decrypt(string) (string, error)
}

type MailFetcher interface {
	FetchIncremental(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error)
}

func withNativeRoute(ctx context.Context, repo, cipher any, account domain.Account, receiver *domain.MailReceiver) context.Context {
	var receiverID int64
	ownerID := account.ID
	if receiver != nil && receiver.Shared {
		if receiver.ReceiverType != domain.ReceiveModeNative || receiver.OwnerAccountID == nil {
			return ctx
		}
		receiverID, ownerID = receiver.ID, *receiver.OwnerAccountID
	} else if account.ReceiveMode != domain.ReceiveModeNative {
		return ctx
	}
	sessions, ok := repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	})
	decryptor, canDecrypt := cipher.(interface {
		DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error)
	})
	var region string
	if ok && canDecrypt {
		row, err := sessions.GetNativeSession(ctx, ownerID)
		if err == nil && row.Status == "authenticated" && row.AccountID == ownerID && row.AppleID != "" {
			secrets, err := decryptor.DecryptNativeSession(ownerID, row.SessionCiphertext, row.AppleID)
			if err == nil {
				region = secrets.AuthoritativeRegion()
				if secrets.GSAAppSession != nil {
					secrets.GSAAppSession.Clear()
				}
				clear(secrets.GSTokens)
				clear(secrets.ServiceDataURLs)
			}
		}
	}
	return mailfetch.WithNativeRoute(ctx, ownerID, receiverID, region)
}

func (m *Manager) archiveFetchContext(ctx context.Context, account domain.Account) context.Context {
	ctx = m.nativeMailAttempt(ctx, account)
	ctx = withNativeRoute(ctx, m.repo, m.cipher, account, nil)
	if repo, ok := m.repo.(interface {
		ApplyAccountWebMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error
	}); ok {
		ctx = mailfetch.WithJunkArchive(ctx, repo.ApplyAccountWebMailboxSync)
	}
	return ctx
}

// ErrSyncPending means one bounded batch committed successfully, while later
// mailbox UIDs remain for a subsequent sync. It is a continuation state, not a
// failed mailbox sync.
var ErrSyncPending = errors.New("mailbox sync batch committed; more messages remain")

// Limit the time one reader can occupy an account and a global receive slot.
const maxReceiveBatches = 4

func runReceiveBatches(ctx context.Context, batch func() error) error {
	for range maxReceiveBatches {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := batch(); !errors.Is(err, ErrSyncPending) {
			return err
		}
	}
	return ErrSyncPending
}

// ErrSyncDeferred means this run should stop without treating the sync as
// caught up or retrying immediately.
var ErrSyncDeferred = errors.New("mailbox sync deferred until a later cycle")

// ErrSyncQueued means a manual sync is running in the background, or an
// equivalent request for the same account is already queued.
var ErrSyncQueued = errors.New("mailbox sync queued")

var errRetryWindowElapsed = errors.New("automatic mailbox retry window elapsed")

const (
	maxPersistedSyncErrorRunes = 8000
	// The default sync budget is 70s. Keep transient recovery within a 15s
	// window so the default automatic cycle stays inside the external 90s limit.
	automaticIMAPRetryBudget     = 15 * time.Second
	defaultWebMailPrepareTimeout = 25 * time.Second
	forwardDrainAuthPauseWindow  = time.Hour
)

var defaultAutomaticIMAPRetryDelays = []time.Duration{time.Second, 3 * time.Second}

type accountLock struct {
	token chan struct{}
	refs  int
}

type activeMailboxSync struct {
	progress    domain.MailboxSyncProgress
	runID       string
	batch       int
	batchStart  time.Time
	uidValidity uint32
	initialUID  uint32
	targetUID   uint32
	cursorSet   bool
}

type syncFlowSeed struct {
	runID     string
	startedAt time.Time
}

type syncFlowSnapshot struct {
	runID        string
	batch        int
	stage        domain.MailboxSyncPhase
	percent      int
	startedAt    time.Time
	batchStarted time.Time
}

type AccountLockGuard interface {
	IsAccountLocked(context.Context, int64) bool
	RecordAccountLocked(context.Context, int64, error)
}

type Manager struct {
	lockGuard   AccountLockGuard
	workMu      sync.Mutex
	accountWork map[int64]map[*accountWork]struct{}
	repo        Repository
	cipher      CredentialCipher
	// DecryptAccountPassword optionally binds account IMAP password decryption to accountID.
	DecryptAccountPassword func(accountID int64, ct string) (string, error)
	// DecryptReceiverPassword optionally binds mail_receivers IMAP password decryption to receiverID.
	DecryptReceiverPassword    func(receiverID int64, ct string) (string, error)
	fetcher                    MailFetcher
	webMailFetcher             WebMailFetcher
	accountWebMailFetcher      AccountWebMailFetcher
	nativeMailMu               sync.Mutex
	nativeMailUnavailable      map[int64][32]byte
	forwardDrainWebMailFetcher ForwardDrainWebMailFetcher
	sharedWebMailFetcher       SharedWebMailFetcher
	webMailSessionPreparer     func(context.Context, int64) error
	webMailPrepareTimeout      time.Duration
	accountEvictionHook        func(int64)
	forwardDrainAuthMu         sync.Mutex
	forwardDrainAuthPaused     map[[32]byte]time.Time
	logger                     *slog.Logger
	interval                   time.Duration
	syncTimeout                time.Duration
	syncSlots                  *dynamicSemaphore
	withTimeout                func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	waitInterval               func(context.Context, time.Duration) bool
	retryDelays                []time.Duration
	retryBudget                time.Duration
	minimumFetchInterval       time.Duration
	fetchTimesMu               sync.Mutex
	fetchTimes                 map[int64]time.Time
	onDemandOnly               bool
	demandMu                   sync.Mutex
	demandFlights              map[int64]*aliasDemandFlight
	demandSlots                *dynamicSemaphore
	demandJobs                 sync.WaitGroup

	locksMu      sync.Mutex
	locks        map[int64]*accountLock
	imapLocks    map[int64]*accountLock
	webmailLocks map[int64]*accountLock
	stopping     atomic.Bool

	manualMu         sync.Mutex
	manualJobs       map[int64]syncFlowSeed
	manualDone       chan struct{}
	manualDoneClosed bool

	progressMu sync.RWMutex
	progress   map[int64]activeMailboxSync
	runSeq     atomic.Uint64
}

func defaultAdaptiveSyncConcurrency() int {
	return min(max(runtime.GOMAXPROCS(0)*4, 8), 64)
}

func demandSlotsForSyncConcurrency(concurrency int) int {
	return min(max(concurrency*3, 32), 1024)
}

func New(repo Repository, cipher CredentialCipher, fetcher MailFetcher, logger *slog.Logger, interval time.Duration, concurrency int) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	if concurrency <= 0 {
		concurrency = defaultAdaptiveSyncConcurrency()
	}
	return &Manager{
		repo:                   repo,
		cipher:                 cipher,
		fetcher:                fetcher,
		logger:                 logger,
		interval:               interval,
		syncTimeout:            2 * time.Minute,
		webMailPrepareTimeout:  defaultWebMailPrepareTimeout,
		syncSlots:              newDynamicSemaphore(concurrency),
		withTimeout:            context.WithTimeout,
		waitInterval:           waitForInterval,
		retryDelays:            append([]time.Duration(nil), defaultAutomaticIMAPRetryDelays...),
		retryBudget:            automaticIMAPRetryBudget,
		locks:                  make(map[int64]*accountLock),
		imapLocks:              make(map[int64]*accountLock),
		webmailLocks:           make(map[int64]*accountLock),
		forwardDrainAuthPaused: make(map[[32]byte]time.Time),
		manualJobs:             make(map[int64]syncFlowSeed),
		manualDone:             make(chan struct{}),
		progress:               make(map[int64]activeMailboxSync),
		fetchTimes:             make(map[int64]time.Time),
		demandSlots:            newDynamicSemaphore(demandSlotsForSyncConcurrency(concurrency)),
	}
}

// SetSyncConcurrency adjusts global IMAP sync slot concurrency at runtime
// without disturbing active slot holders. Values <= 0 restore the adaptive
// default based on GOMAXPROCS.
func (m *Manager) SetSyncConcurrency(n int) {
	if m == nil {
		return
	}
	if n <= 0 {
		n = defaultAdaptiveSyncConcurrency()
	}
	if m.syncSlots != nil {
		m.syncSlots.SetLimit(n)
	}
	if m.demandSlots != nil {
		m.demandSlots.SetLimit(demandSlotsForSyncConcurrency(n))
	}
}

// SetWebMailSessionPreparer installs a pre-fetch session preparer (e.g.
// EnsureHMEConnection) that is always invoked outside WithAccountIMAPSlot and
// syncSlots so Apple Web/HME refreshes cannot deadlock with SeenWorker or
// starve IMAP sync slots.
func (m *Manager) SetWebMailSessionPreparer(prepare func(context.Context, int64) error) {
	m.webMailSessionPreparer = prepare
}

// SetWebMailPrepareTimeout overrides the independent timeout for Webmail
// session preparation.
func (m *Manager) SetWebMailPrepareTimeout(timeout time.Duration) {
	if timeout > 0 {
		m.webMailPrepareTimeout = timeout
	}
}

// SetAccountEvictionHook installs an additional hook invoked when an account's
// mail connection is evicted (e.g. cancelling an active receiver worker).
func (m *Manager) SetAccountEvictionHook(hook func(int64)) {
	m.accountEvictionHook = hook
}

func (m *Manager) prepareWebMailSession(ctx context.Context, accountID int64) error {
	if m == nil || m.webMailSessionPreparer == nil || accountID < 1 {
		return nil
	}
	timeout := m.webMailPrepareTimeout
	if timeout <= 0 {
		timeout = defaultWebMailPrepareTimeout
	}
	if m.syncTimeout > 0 && m.syncTimeout < timeout {
		timeout = m.syncTimeout
	}
	prepCtx, cancel := m.withTimeout(ctx, timeout)
	defer cancel()
	return m.webMailSessionPreparer(prepCtx, accountID)
}

// AccountProgress returns a snapshot of the current process-local sync state.
// Completed and failed runs are removed; callers then use the persisted account
// sync status and timestamp for the terminal result.
func (m *Manager) AccountProgress(accountID int64) (domain.MailboxSyncProgress, bool) {
	m.progressMu.RLock()
	active, ok := m.progress[accountID]
	m.progressMu.RUnlock()
	if !ok {
		return domain.MailboxSyncProgress{}, false
	}
	return active.progress, true
}

func (m *Manager) SetSyncTimeout(timeout time.Duration) {
	if timeout > 0 {
		m.syncTimeout = timeout
	}
}

// SetOnDemandOnly disables the periodic fetch loop, not explicit user requests.
// Call before starting workers.
func (m *Manager) SetOnDemandOnly(enabled bool) { m.onDemandOnly = enabled }

// SetMinimumFetchInterval rate-limits mailbox fetch starts per primary account.
// It defaults to zero so tests and existing callers retain their current timing.
func (m *Manager) SetMinimumFetchInterval(interval time.Duration) {
	m.fetchTimesMu.Lock()
	m.minimumFetchInterval = max(interval, 0)
	m.fetchTimesMu.Unlock()
}

func (m *Manager) waitForFetchInterval(ctx context.Context, accountID int64) error {
	m.fetchTimesMu.Lock()
	delay := m.minimumFetchInterval - time.Since(m.fetchTimes[accountID])
	m.fetchTimesMu.Unlock()
	if delay > 0 && !waitForInterval(ctx, delay) {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.fetchTimesMu.Lock()
	if len(m.fetchTimes) >= 4096 {
		for id, at := range m.fetchTimes {
			if time.Since(at) >= max(m.minimumFetchInterval, time.Minute) {
				delete(m.fetchTimes, id)
			}
		}
		if len(m.fetchTimes) >= 4096 {
			for id := range m.fetchTimes {
				delete(m.fetchTimes, id)
				break
			}
		}
	}
	m.fetchTimes[accountID] = time.Now()
	m.fetchTimesMu.Unlock()
	return nil
}

// BeginShutdown prevents cancellation caused by process shutdown from being
// persisted as an account synchronization failure.
func (m *Manager) BeginShutdown() {
	m.manualMu.Lock()
	m.stopping.Store(true)
	m.closeManualDoneLocked()
	m.manualMu.Unlock()
	m.stopDemandFlights()
}

func (m *Manager) Run(ctx context.Context) {
	defer m.stopDemandFlights()
	defer m.waitForManualJobs()
	defer m.clearProgress(domain.MailboxSyncTriggerAutomatic)
	if m.onDemandOnly {
		<-ctx.Done()
		return
	}
	var continuations accountIDSet
	var retryQueue accountIDSet
	var retryCtx context.Context
	var cancelRetry context.CancelFunc
	retryAttempt := 0
	continuationBatches := 0
	clearRetryCycle := func() {
		if cancelRetry != nil {
			cancelRetry()
		}
		retryQueue = nil
		retryCtx = nil
		cancelRetry = nil
		retryAttempt = 0
	}
	defer clearRetryCycle()
	for {
		workCtx := ctx
		if retryCtx != nil {
			workCtx = retryCtx
		}
		// The worker context owns resource-wait timeouts. A short retry context
		// can stop a queued retry early and bounds mailbox recovery work.
		result := m.syncAllRoundDetailedWithContexts(ctx, workCtx, retryCtx, continuations)
		if ctx.Err() != nil {
			if cancelRetry != nil {
				cancelRetry()
			}
			return
		}
		retryQueue = mergeAccountIDSets(retryQueue, result.retryable)
		retryWindowDone := retryCtx != nil && retryWindowExpiredFromContext(retryCtx)
		if len(result.pending) > 0 && !retryWindowDone {
			if continuationBatches < 127 {
				continuationBatches++
				continuations = result.pending
				continue
			}
			m.deferContinuations(ctx, result.pending, "continue_batch_limit")
		}
		if retryWindowDone {
			m.deferContinuations(ctx, result.pending, "continue_batch")
		}
		continuations = nil

		if !retryWindowDone && len(retryQueue) > 0 && retryAttempt < len(m.retryDelays) {
			if retryCtx == nil {
				retryCtx, cancelRetry = context.WithTimeoutCause(ctx, m.retryBudget, errRetryWindowElapsed)
			}
			delay := m.retryDelays[retryAttempt]
			m.logger.Info(
				"瞬时 IMAP 连接失败，正在安排自动重试",
				"attempt", retryAttempt+1,
				"delay", delay,
				"account_count", len(retryQueue),
			)
			if m.waitInterval(retryCtx, delay) {
				retryAttempt++
				continuations = retryQueue
				retryQueue = nil
				continue
			}
			if ctx.Err() != nil || retryCtx.Err() == nil {
				if cancelRetry != nil {
					cancelRetry()
				}
				return
			}
		}

		clearRetryCycle()
		if !m.waitInterval(ctx, m.backgroundPollInterval()) {
			if cancelRetry != nil {
				cancelRetry()
			}
			return
		}
		continuationBatches = 0
	}
}

func (m *Manager) deferContinuations(ctx context.Context, continuations accountIDSet, operation string) {
	for accountID := range continuations {
		flow := m.ensureProgress(
			accountID,
			domain.MailboxSyncTriggerAutomatic,
			domain.MailboxSyncPhaseWaiting,
			2,
			m.newSyncFlowSeed(),
		)
		m.logSyncDeferred(
			ctx,
			accountID,
			domain.MailboxSyncTriggerAutomatic,
			flow,
			operation,
		)
		m.finishProgress(accountID, domain.MailboxSyncTriggerAutomatic)
	}
}

func waitForInterval(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (m *Manager) newSyncFlowSeed() syncFlowSeed {
	now := time.Now().UTC()
	sequence := m.runSeq.Add(1)
	return syncFlowSeed{
		runID:     fmt.Sprintf("sync-%016x-%08x", uint64(now.UnixNano()), sequence),
		startedAt: now,
	}
}

func (m *Manager) ensureProgress(
	accountID int64,
	trigger domain.MailboxSyncTrigger,
	phase domain.MailboxSyncPhase,
	percent int,
	seed syncFlowSeed,
) syncFlowSnapshot {
	now := time.Now().UTC()
	m.progressMu.Lock()
	active, ok := m.progress[accountID]
	if ok && active.progress.Trigger != trigger {
		m.progressMu.Unlock()
		return syncFlowSnapshot{
			runID:     seed.runID,
			batch:     1,
			stage:     phase,
			percent:   normalizedActivePercent(percent),
			startedAt: seed.startedAt,
		}
	}
	if !ok {
		if seed.runID == "" {
			seed = m.newSyncFlowSeed()
		}
		if seed.startedAt.IsZero() {
			seed.startedAt = now
		}
		active = activeMailboxSync{
			runID: seed.runID,
			progress: domain.MailboxSyncProgress{
				AccountID: accountID,
				Trigger:   trigger,
				StartedAt: seed.startedAt,
			},
		}
	}
	active.progress.Phase = phase
	if percent > active.progress.Percent {
		active.progress.Percent = normalizedActivePercent(percent)
	}
	active.progress.UpdatedAt = now
	m.progress[accountID] = active
	snapshot := syncFlowSnapshotFromActive(active, true)
	m.progressMu.Unlock()
	return snapshot
}

func (m *Manager) beginProgress(
	accountID int64,
	trigger domain.MailboxSyncTrigger,
	phase domain.MailboxSyncPhase,
	percent int,
	seed syncFlowSeed,
) syncFlowSnapshot {
	now := time.Now().UTC()
	m.progressMu.Lock()
	active, ok := m.progress[accountID]
	if !ok || active.progress.Trigger != trigger {
		if seed.runID == "" {
			seed = m.newSyncFlowSeed()
		}
		if seed.startedAt.IsZero() {
			seed.startedAt = now
		}
		active = activeMailboxSync{progress: domain.MailboxSyncProgress{
			AccountID: accountID,
			Trigger:   trigger,
			StartedAt: seed.startedAt,
		}, runID: seed.runID}
	}
	active.batch++
	active.batchStart = now
	active.progress.Phase = phase
	if percent > active.progress.Percent {
		active.progress.Percent = normalizedActivePercent(percent)
	}
	active.progress.UpdatedAt = now
	m.progress[accountID] = active
	snapshot := syncFlowSnapshotFromActive(active, false)
	m.progressMu.Unlock()
	return snapshot
}

func (m *Manager) reportProgress(accountID int64, trigger domain.MailboxSyncTrigger, update domain.MailboxSyncProgressUpdate) {
	m.progressMu.Lock()
	active, ok := m.progress[accountID]
	if !ok || active.progress.Trigger != trigger {
		m.progressMu.Unlock()
		return
	}
	active.progress.Phase = update.Phase
	if update.Percent > active.progress.Percent {
		active.progress.Percent = normalizedActivePercent(update.Percent)
	}
	active.progress.UpdatedAt = time.Now().UTC()
	m.progress[accountID] = active
	snapshot := syncFlowSnapshotFromActive(active, false)
	m.progressMu.Unlock()
	m.logSyncFlow(
		context.Background(),
		slog.LevelDebug,
		syncStageMessage(update.Phase),
		accountID,
		trigger,
		"stage_started",
		snapshot,
	)
}

func (m *Manager) reportCursorProgress(
	accountID int64,
	trigger domain.MailboxSyncTrigger,
	previous *domain.IMAPSyncState,
	result domain.MailboxSyncResult,
) (syncFlowSnapshot, bool) {
	now := time.Now().UTC()
	m.progressMu.Lock()
	active, ok := m.progress[accountID]
	if !ok || active.progress.Trigger != trigger {
		m.progressMu.Unlock()
		return syncFlowSnapshot{}, false
	}
	if !active.cursorSet || active.uidValidity != result.State.UIDValidity {
		active.uidValidity = result.State.UIDValidity
		active.initialUID = 0
		if previous != nil && previous.UIDValidity == result.State.UIDValidity {
			active.initialUID = previous.LastUID
		}
		active.targetUID = result.TargetUID
		active.cursorSet = true
	} else if result.TargetUID > active.targetUID {
		active.targetUID = result.TargetUID
	}

	percent := 95
	if result.HasMore && active.targetUID > active.initialUID {
		current := result.State.LastUID
		if current < active.initialUID {
			current = active.initialUID
		}
		completed := uint64(current - active.initialUID)
		total := uint64(active.targetUID - active.initialUID)
		if completed > total {
			completed = total
		}
		percent = 25 + int(completed*70/total)
	}
	if percent > active.progress.Percent {
		active.progress.Percent = normalizedActivePercent(percent)
	}
	active.progress.Phase = domain.MailboxSyncPhaseSaving
	active.progress.UpdatedAt = now
	m.progress[accountID] = active
	snapshot := syncFlowSnapshotFromActive(active, false)
	m.progressMu.Unlock()
	return snapshot, true
}

func syncFlowSnapshotFromActive(active activeMailboxSync, nextBatch bool) syncFlowSnapshot {
	batch := active.batch
	batchStarted := active.batchStart
	if nextBatch {
		batch++
		batchStarted = time.Time{}
	} else if batch < 1 {
		batch = 1
	}
	return syncFlowSnapshot{
		runID:        active.runID,
		batch:        batch,
		stage:        active.progress.Phase,
		percent:      active.progress.Percent,
		startedAt:    active.progress.StartedAt,
		batchStarted: batchStarted,
	}
}

func (m *Manager) currentSyncFlow(accountID int64, trigger domain.MailboxSyncTrigger) (syncFlowSnapshot, bool) {
	m.progressMu.RLock()
	active, ok := m.progress[accountID]
	m.progressMu.RUnlock()
	if !ok || active.progress.Trigger != trigger {
		return syncFlowSnapshot{}, false
	}
	return syncFlowSnapshotFromActive(active, false), true
}

func (m *Manager) finishProgress(accountID int64, trigger domain.MailboxSyncTrigger) {
	m.progressMu.Lock()
	defer m.progressMu.Unlock()
	if active, ok := m.progress[accountID]; ok && active.progress.Trigger == trigger {
		delete(m.progress, accountID)
	}
}

func (m *Manager) clearProgress(trigger domain.MailboxSyncTrigger) {
	m.progressMu.Lock()
	defer m.progressMu.Unlock()
	for accountID, active := range m.progress {
		if active.progress.Trigger == trigger {
			delete(m.progress, accountID)
		}
	}
}

func normalizedActivePercent(percent int) int {
	if percent < 0 {
		return 0
	}
	if percent > 100 {
		return 100
	}
	return percent
}

type failureRecorder struct {
	manager   *Manager
	parent    context.Context
	accountID int64
	version   time.Time
	account   *domain.Account
	fallback  context.Context
	cancel    context.CancelFunc
}

func newFailureRecorder(manager *Manager, parent context.Context, accountID int64, version time.Time) *failureRecorder {
	return &failureRecorder{manager: manager, parent: parent, accountID: accountID, version: version}
}

func (r *failureRecorder) close() {
	if r.cancel != nil {
		r.cancel()
	}
}

func (r *failureRecorder) statusContext() (context.Context, bool) {
	if r.parent.Err() == nil {
		return r.parent, false
	}
	if r.fallback == nil {
		r.fallback, r.cancel = r.manager.withTimeout(context.WithoutCancel(r.parent), 3*time.Second)
	}
	return r.fallback, true
}

func (r *failureRecorder) update(operation func(context.Context) error) error {
	statusCtx, fallback := r.statusContext()
	err := operation(statusCtx)
	if err != nil && !fallback && r.parent.Err() != nil {
		statusCtx, _ = r.statusContext()
		err = operation(statusCtx)
	}
	return err
}

func (r *failureRecorder) record(syncErr error) {
	if isAppleLock(syncErr) || r.manager.accountLocked(r.parent, r.accountID) {
		return
	}
	if r.manager.stopping.Load() || isEgressPacedError(syncErr) {
		return
	}
	var sensitive []string
	if r.account != nil {
		sensitive = append(sensitive, r.account.Email, r.account.IMAPUsername, r.account.PasswordCiphertext, r.account.AppleLoginID)
	}
	scrubbed := redactSyncErrorMessage(syncErr.Error(), sensitive...)
	messageRunes := []rune(strings.TrimSpace(scrubbed))
	if len(messageRunes) > maxPersistedSyncErrorRunes {
		messageRunes = messageRunes[:maxPersistedSyncErrorRunes]
	}
	message := string(messageRunes)
	now := time.Now().UTC()
	if err := r.update(func(ctx context.Context) error {
		if repo, ok := r.manager.repo.(interface {
			RecordObservedMailboxSyncFailure(context.Context, domain.Account, string, time.Time) error
		}); ok && r.account != nil {
			return repo.RecordObservedMailboxSyncFailure(ctx, *r.account, message, now)
		}
		return r.manager.repo.RecordMailboxSyncFailure(ctx, r.accountID, r.version, message, now)
	}); err != nil {
		r.manager.logger.Error("记录批量同步失败状态失败", "account_id", r.accountID, "error", err)
	}
}
