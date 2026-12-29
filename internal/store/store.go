package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/events"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var (
	// ErrNotFound is returned when a requested row does not exist.
	ErrNotFound                 = sql.ErrNoRows
	ErrInvalidPostgresURL       = errors.New("PostgreSQL URL must use postgres:// or postgresql://")
	ErrAliasLimit               = errors.New("enabled alias limit reached")
	ErrAliasConfirmationPending = errors.New("alias is awaiting Apple confirmation")
	ErrAliasCredentialMode      = errors.New("alias credential mode does not support this operation")
	ErrAliasOwnershipConflict   = errors.New("alias address belongs to another account")
	ErrAliasIdentityConflict    = errors.New("alias address conflicts with account identity")
	ErrAliasSuffixMismatch      = errors.New("alias address does not match custom mailbox suffix")
	ErrMailGroupNameRequired    = errors.New("mail group name is required")
	ErrMailGroupNameTooLong     = errors.New("mail group name is too long")
	ErrMailGroupNameExists      = errors.New("mail group name already exists")
	ErrMailGroupNotFound        = errors.New("mail group not found")
	ErrAccountIdentityLocked    = errors.New("account identity is locked by aliases")
	ErrAccountDisabled          = errors.New("primary account is disabled")
	ErrCustomMailboxRequired    = errors.New("custom mailbox is required")
	ErrICloudMailboxRequired    = errors.New("iCloud mailbox is required")
	ErrCredentialsChanged       = errors.New("administrator credentials changed")
)

const (
	addressNamespaceAdvisoryLock = int64(0x49434c4f55444144)
	adminPrivilegeAdvisoryLock   = int64(0x49434c4f55444150)
	defaultDBMaxOpenConns        = 64
	minDBMaxOpenConns            = 4
	maxDBMaxOpenConns            = 256
)

// Store owns the application's persistence layer.
type Store struct {
	runtimeInstanceID                   string
	runtimeHeartbeatStarted             atomic.Bool
	activeRuntimeInstances              atomic.Int32
	fastPathEpoch                       atomic.Uint64
	fastPathHeldInPG                    atomic.Bool
	localPublish                        localPublishGuard
	stopRuntime                         func() error
	operationalEvents                   atomic.Pointer[events.Bus]
	db                                  *sql.DB
	now                                 func() time.Time
	credentialFactory                   func(aliasID, version int64) (domain.AliasCredentialMaterial, error)
	credentialReuseFactory              func(aliasID, version int64, pendingCiphertext string) (domain.AliasCredentialMaterial, error)
	credentialRevealFactory             func(aliasID int64, credentialCiphertext string) (string, error)
	credentialPendingKeyRotationFactory func(
		aliasID int64,
		credentialCiphertext string,
	) (string, error)
	credentialAPIKeyRotationFactory func(
		aliasID, version int64,
		credentialCiphertext, apiKey string,
	) (domain.AliasCredentialMaterial, error)
	rowCipher                   RowCipher
	mailArchiveDir              string
	mailArchivePolicyMu         sync.Mutex
	mailArchiveDefaults         atomic.Pointer[domain.MailArchivePolicy]
	mailArchivePolicy           atomic.Pointer[domain.MailArchivePolicy]
	archiveEvictPolicyMu        sync.RWMutex
	mailArchivePolicyGen        atomic.Uint64
	orphanArchiveCursorMu       sync.Mutex
	orphanArchiveCursor         string
	mailArchiveLocksMu          sync.Mutex
	unattributedArchiveMu       sync.Mutex
	mailArchiveAccountLocks     map[int64]*archiveAccountLock
	archiveDirs                 sync.Map
	archiveRevMu                sync.Mutex
	archiveRevNext              int64
	archiveRevMax               int64
	archiveUsageMu              sync.Mutex
	archiveUsageKnown           atomic.Bool
	archiveUsedBytes            atomic.Int64
	archiveMaintenanceGate      chan struct{}
	archiveMaintenanceInit      sync.Once
	archiveMaintenanceRounds    atomic.Int64
	archiveHashMu               sync.Mutex
	archiveHashCache            map[string]archiveHashCacheEntry
	archiveHashOrder            []string
	archiveDirSync              sync.Map
	webhookActivity             atomic.Pointer[webhookActivity]
	mailboxCache                mailboxHotCache
	pubGenFlightMu              sync.Mutex
	pubGenFlight                *pubGenCall
	aliasAccess                 aliasAccessWriter
	slowQueryThresholdNS        atomic.Int64
	slowQueryLogger             atomic.Pointer[slog.Logger]
	mailboxChangesMu            sync.Mutex
	mailboxChanges              map[int64]chan struct{}
	mailJourneyMu               sync.Mutex
	mailJourneyQueue            chan func(context.Context)
	mailJourneyDone             chan struct{}
	mailJourneyCancel           context.CancelFunc
	mailJourneyClosed           bool
	poolEnrollDirty             atomic.Bool
	poolEnrollLastFullAt        atomic.Int64
	poolWakeMu                  sync.Mutex
	poolWake                    chan struct{}
	aliasScheduleWakeMu         sync.Mutex
	aliasScheduleWake           chan struct{}
	webhookDeliveryWakeMu       sync.Mutex
	webhookDeliveryWake         chan struct{}
	archiveCleanupMu            sync.Mutex
	archiveCleanupWake          chan struct{}
	archiveCleanupClose         chan struct{}
	archiveCleanupCancel        context.CancelFunc
	archiveCleanupDone          chan struct{}
	archiveCleanupClosed        bool
	archiveCleanupPendingBytes  atomic.Int64
	analyzeCancel               context.CancelFunc
	analyzeDone                 chan struct{}
	creationCanaryMu            sync.RWMutex
	creationCanaryPolicies      map[int64]domain.CreationCadencePolicy
	defaultMatureCreationPolicy *domain.CreationCadencePolicy
}

// Open opens a PostgreSQL database and applies all migrations.
func Open(dataSource string) (*Store, error) {
	return OpenContext(context.Background(), dataSource)
}

// OpenContext is Open with a caller-provided context for setup and migration.
func OpenContext(ctx context.Context, dataSource string) (*Store, error) {
	return OpenContextWithMaxConns(ctx, dataSource, 0)
}

// OpenContextWithMaxConns opens a PostgreSQL store with an explicit connection
// pool cap (4..256). Values of 0 fall back to ICLOUD_API_DB_MAX_OPEN_CONNS or
// the default (64); out-of-range explicit values also fall back to 64.
func OpenContextWithMaxConns(ctx context.Context, dataSource string, maxOpenConns int) (*Store, error) {
	dataSource = strings.TrimSpace(dataSource)
	if !hasPostgresScheme(dataSource) {
		return nil, errors.New("postgres data source URL is required")
	}
	postgresURL, err := normalizePostgresURL(dataSource)
	if err != nil {
		return nil, err
	}
	return openPostgres(ctx, postgresURL, maxOpenConns)
}

// OpenReadOnlyContext opens a strictly read-only PostgreSQL store for manual
// diagnostic CLIs. Every session enforces default_transaction_read_only=on and
// skips migrations, runtime heartbeats, background ANALYZE, and LISTEN hubs.
func OpenReadOnlyContext(ctx context.Context, dataSource string) (*Store, error) {
	dataSource = strings.TrimSpace(dataSource)
	if !hasPostgresScheme(dataSource) {
		return nil, errors.New("postgres data source URL is required")
	}
	postgresURL, err := normalizePostgresURL(dataSource)
	if err != nil {
		return nil, err
	}
	pgxCfg, err := pgx.ParseConfig(postgresURL)
	if err != nil {
		return nil, fmt.Errorf("parse read-only postgres config: %w", err)
	}
	if pgxCfg.RuntimeParams == nil {
		pgxCfg.RuntimeParams = make(map[string]string)
	}
	pgxCfg.RuntimeParams["default_transaction_read_only"] = "on"
	if _, explicitJIT := pgxCfg.RuntimeParams["jit"]; !explicitJIT {
		pgxCfg.RuntimeParams["jit"] = "off"
	}
	db := stdlib.OpenDB(*pgxCfg)
	db.SetMaxOpenConns(minDBMaxOpenConns)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping read-only postgres: %w", err)
	}
	return newStore(db), nil
}

func resolveDBMaxOpenConns(explicit int) int {
	if explicit >= minDBMaxOpenConns && explicit <= maxDBMaxOpenConns {
		return explicit
	}
	if explicit != 0 {
		return defaultDBMaxOpenConns
	}
	if raw := strings.TrimSpace(os.Getenv("ICLOUD_API_DB_MAX_OPEN_CONNS")); raw != "" {
		if parsed, parseErr := strconv.Atoi(raw); parseErr == nil && parsed >= minDBMaxOpenConns && parsed <= maxDBMaxOpenConns {
			return parsed
		}
	}
	return defaultDBMaxOpenConns
}

func openPostgres(ctx context.Context, dataSource string, maxOpenConns int) (*Store, error) {
	pgxCfg, err := pgx.ParseConfig(dataSource)
	if err != nil {
		return nil, fmt.Errorf("parse postgres config: %w", err)
	}
	if pgxCfg.RuntimeParams == nil {
		pgxCfg.RuntimeParams = make(map[string]string)
	}
	if _, explicitJIT := pgxCfg.RuntimeParams["jit"]; !explicitJIT {
		// Disable LLVM JIT by default for OLTP workloads; unanalyzed empty 1:1 extension tables
		// otherwise inflate cost estimates and add ~200ms JIT compilation overhead per query.
		pgxCfg.RuntimeParams["jit"] = "off"
	}
	// Resolve URL aliases, defaults and parameter order without retaining passwords.
	normHost := normalizePostgresCacheHost(pgxCfg.Host)
	primarySchema, wildcardSchema := primarySearchSchema(pgxCfg.RuntimeParams["search_path"])
	schemaKey := primarySchema
	if wildcardSchema {
		schemaKey = strings.TrimSpace(pgxCfg.RuntimeParams["search_path"])
	}
	key := sharedMailboxEpochKey{
		host:     normHost,
		database: pgxCfg.Database,
		schema:   schemaKey,
		port:     pgxCfg.Port,
	}
	shared, releaseShared := acquireSharedMailboxEpoch(key)
	pgxCfg.Tracer = newMailboxWriteTracer(shared)
	db := stdlib.OpenDB(*pgxCfg)
	maxOpen := resolveDBMaxOpenConns(maxOpenConns)
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)

	s := newStore(db)
	s.mailboxCache.shared = shared
	s.mailboxCache.releaseFn = releaseShared
	if err := s.Migrate(ctx); err != nil {
		s.mailboxCache.close()
		_ = db.Close()
		return nil, err
	}
	releaseHub := acquireMailboxNotifyHub(
		ctx,
		mailboxDBEndpointKey{host: normHost, database: pgxCfg.Database, port: pgxCfg.Port},
		pgxCfg,
		primarySchema,
		wildcardSchema,
		shared,
	)
	s.mailboxCache.releaseFn = func() {
		releaseHub()
		releaseShared()
	}
	if err := s.startRuntimeHeartbeat(ctx); err != nil {
		s.mailboxCache.close()
		_ = db.Close()
		return nil, fmt.Errorf("register runtime instance: %w", err)
	}
	s.startBackgroundAnalyze()
	return s, nil
}

const (
	defaultSlowQueryThresholdMS = 1500
	startupAnalyzeInitialDelay  = 5 * time.Second
	startupAnalyzeTableSpacing  = 300 * time.Millisecond
	startupAnalyzeTableTimeout  = 10 * time.Second
)

var startupAnalyzeTables = [...]string{
	"accounts",
	"aliases",
	"account_mailbox_settings",
	"account_mail_transports",
	"account_proxy_configs",
	"hme_forwarding_snapshots",
	"pool_clients",
	"pool_members",
	"pool_leases",
	"pool_webhook_deliveries",
	"audit_logs",
	"pool_requests",
	"pool_consumed_addresses",
	"account_runtime_leases",
	"account_jobs",
	"archived_messages",
	"alias_messages",
	"apple_alias_creation_events",
	"apple_alias_creation_candidates",
	"pending_alias_api_keys",
	"alias_receive_revisions",
	"apple_creation_attempts",
	"pool_alias_retirement_jobs",
	"pool_alias_retirement_job_items",
	"auth_challenges",
	"apple_native_sessions",
	"apple_aps_devices",
	"latest_messages",
	"account_pacing_events",
	"account_auto_login_configs",
	"apple_account_sessions",
	"apple_web_sessions",
	"device_generations",
	"capability_sessions",
}

func (s *Store) startBackgroundAnalyze() {
	analyzeCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.analyzeCancel = cancel
	s.analyzeDone = done
	go func() {
		defer close(done)
		timer := time.NewTimer(startupAnalyzeInitialDelay)
		select {
		case <-analyzeCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		for i, table := range startupAnalyzeTables {
			if analyzeCtx.Err() != nil {
				return
			}
			tableCtx, stop := context.WithTimeout(analyzeCtx, startupAnalyzeTableTimeout)
			_, _ = s.db.ExecContext(tableCtx, "ANALYZE "+table)
			stop()
			if i+1 < len(startupAnalyzeTables) {
				pause := time.NewTimer(startupAnalyzeTableSpacing)
				select {
				case <-analyzeCtx.Done():
					pause.Stop()
					return
				case <-pause.C:
				}
			}
		}
	}()
}

func newStore(db *sql.DB) *Store {
	s := &Store{
		runtimeInstanceID: uuid.NewString(),
		db:                db,
		now:               func() time.Time { return time.Now().UTC() },
	}
	policy := domain.DefaultMailArchivePolicy(0, 0)
	s.mailArchiveDefaults.Store(&policy)
	s.mailArchivePolicy.Store(&policy)
	s.poolEnrollDirty.Store(true)
	return s
}

func (s *Store) markPoolEnrollDirty() {
	if s == nil {
		return
	}
	s.poolEnrollDirty.Store(true)
	s.NotifyPoolMaintenance()
}

// PoolMaintenanceWake returns a buffered-1 channel signaled when pool
// auto-enrollment inputs or active leases change.
func (s *Store) PoolMaintenanceWake() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.poolWakeMu.Lock()
	if s.poolWake == nil {
		s.poolWake = make(chan struct{}, 1)
	}
	ch := s.poolWake
	s.poolWakeMu.Unlock()
	return ch
}

// NotifyPoolMaintenance delivers a non-blocking coalesced wakeup signal to
// the pool maintenance scheduler.
func (s *Store) NotifyPoolMaintenance() {
	if s == nil {
		return
	}
	s.poolWakeMu.Lock()
	if s.poolWake == nil {
		s.poolWake = make(chan struct{}, 1)
	}
	ch := s.poolWake
	s.poolWakeMu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// AliasCreationScheduleWake returns a buffered-1 channel signaled when an
// automatic alias creation schedule is enabled, rescheduled, or unblocked.
func (s *Store) AliasCreationScheduleWake() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.aliasScheduleWakeMu.Lock()
	if s.aliasScheduleWake == nil {
		s.aliasScheduleWake = make(chan struct{}, 1)
	}
	ch := s.aliasScheduleWake
	s.aliasScheduleWakeMu.Unlock()
	return ch
}

// NotifyAliasCreationSchedules delivers a non-blocking coalesced wakeup signal
// to the automatic alias creation scheduler.
func (s *Store) NotifyAliasCreationSchedules() {
	if s == nil {
		return
	}
	s.aliasScheduleWakeMu.Lock()
	if s.aliasScheduleWake == nil {
		s.aliasScheduleWake = make(chan struct{}, 1)
	}
	ch := s.aliasScheduleWake
	s.aliasScheduleWakeMu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// WebhookDeliveryWake returns a buffered-1 channel signaled when a webhook
// delivery is enqueued, replayed, released, or scheduled for retry.
func (s *Store) WebhookDeliveryWake() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.webhookDeliveryWakeMu.Lock()
	if s.webhookDeliveryWake == nil {
		s.webhookDeliveryWake = make(chan struct{}, 1)
	}
	ch := s.webhookDeliveryWake
	s.webhookDeliveryWakeMu.Unlock()
	return ch
}

// NotifyWebhookDeliveries delivers a non-blocking coalesced wakeup signal to
// the webhook outbox dispatcher.
func (s *Store) NotifyWebhookDeliveries() {
	if s == nil {
		return
	}
	s.webhookDeliveryWakeMu.Lock()
	if s.webhookDeliveryWake == nil {
		s.webhookDeliveryWake = make(chan struct{}, 1)
	}
	ch := s.webhookDeliveryWake
	s.webhookDeliveryWakeMu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Store) triggerArchiveCleanupAsync(addedBytes int64) {
	if s == nil || s.db == nil || addedBytes <= 0 {
		return
	}
	s.archiveCleanupMu.Lock()
	if s.archiveCleanupClosed {
		s.archiveCleanupMu.Unlock()
		return
	}
	if s.archiveCleanupWake == nil {
		wake := make(chan struct{}, 1)
		closeCh := make(chan struct{})
		done := make(chan struct{})
		runCtx, cancel := context.WithCancel(context.Background())
		s.archiveCleanupWake = wake
		s.archiveCleanupClose = closeCh
		s.archiveCleanupCancel = cancel
		s.archiveCleanupDone = done
		go s.runArchiveCleanupWorker(runCtx, wake, closeCh, done)
	}
	wake := s.archiveCleanupWake
	s.archiveCleanupPendingBytes.Add(addedBytes)
	s.archiveCleanupMu.Unlock()

	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Store) runArchiveCleanupWorker(runCtx context.Context, wake <-chan struct{}, closeCh <-chan struct{}, done chan struct{}) {
	defer close(done)
	for {
		select {
		case <-closeCh:
			return
		case <-wake:
		}
		select {
		case <-closeCh:
			return
		default:
		}
		addedBytes := s.archiveCleanupPendingBytes.Swap(0)
		if addedBytes <= 0 {
			continue
		}
		cleanupCtx, cancel := context.WithTimeout(runCtx, 30*time.Second)
		err := s.enforceMailArchiveLimitAfterSync(cleanupCtx, addedBytes)
		cancel()
		if err != nil && runCtx.Err() == nil {
			if logger := s.slowQueryLogger.Load(); logger != nil {
				logger.Warn("async mailbox archive limit enforcement failed", "event", "archive_cleanup_failed", "error", err)
			}
		}
	}
}

func (s *Store) closeArchiveCleanupWorker() {
	if s == nil {
		return
	}
	s.archiveCleanupMu.Lock()
	if s.archiveCleanupClosed {
		done := s.archiveCleanupDone
		s.archiveCleanupMu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.archiveCleanupClosed = true
	closeCh := s.archiveCleanupClose
	cancel := s.archiveCleanupCancel
	done := s.archiveCleanupDone
	s.archiveCleanupMu.Unlock()

	if closeCh != nil {
		close(closeCh)
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Store) mailArchiveDefaultSnapshot() domain.MailArchivePolicy {
	if s == nil {
		return domain.DefaultMailArchivePolicy(0, 0)
	}
	if defaults := s.mailArchiveDefaults.Load(); defaults != nil {
		return *defaults
	}
	return s.mailArchivePolicySnapshot()
}

func (s *Store) setMailArchiveDefaults(policy domain.MailArchivePolicy) {
	policy.UpdatedAt = policy.UpdatedAt.UTC()
	s.mailArchiveDefaults.Store(&policy)
}

func (s *Store) mailArchivePolicySnapshot() domain.MailArchivePolicy {
	if s == nil {
		return domain.DefaultMailArchivePolicy(0, 0)
	}
	if policy := s.mailArchivePolicy.Load(); policy != nil {
		return *policy
	}
	return domain.DefaultMailArchivePolicy(0, 0)
}

func sameMailArchivePolicyConfig(a, b domain.MailArchivePolicy) bool {
	return a.AutoCleanupEnabled == b.AutoCleanupEnabled &&
		a.DiskLimitBytes == b.DiskLimitBytes &&
		a.DiskRetentionDays == b.DiskRetentionDays &&
		a.MetadataRetentionDays == b.MetadataRetentionDays &&
		a.KeepLatestPerAlias == b.KeepLatestPerAlias &&
		a.ClearEvictedSearchBody == b.ClearEvictedSearchBody &&
		a.BatchJobRetentionDays == b.BatchJobRetentionDays &&
		a.UnattributedRetentionDays == b.UnattributedRetentionDays &&
		a.OrphanFileGCEnabled == b.OrphanFileGCEnabled
}

func (s *Store) setMailArchivePolicy(policy domain.MailArchivePolicy) {
	policy.UpdatedAt = policy.UpdatedAt.UTC()
	if prev := s.mailArchivePolicy.Load(); prev != nil && *prev == policy {
		return
	}
	s.archiveEvictPolicyMu.Lock()
	defer s.archiveEvictPolicyMu.Unlock()
	prev := s.mailArchivePolicy.Load()
	if prev != nil && *prev == policy {
		return
	}
	s.mailArchivePolicy.Store(&policy)
	if prev == nil || !sameMailArchivePolicyConfig(*prev, policy) {
		s.mailArchivePolicyGen.Add(1)
	}
}

func (s *Store) mailArchivePolicyLimitSnapshot() (int64, uint64) {
	if s == nil {
		return 0, 0
	}
	s.archiveEvictPolicyMu.RLock()
	defer s.archiveEvictPolicyMu.RUnlock()
	return s.mailArchivePolicySnapshot().DiskLimitBytes, s.mailArchivePolicyGen.Load()
}

func (s *Store) archiveEvictionPolicyCurrentLocked(limit int64, gen uint64) bool {
	if s == nil || limit < 1 {
		return false
	}
	return s.mailArchivePolicyGen.Load() == gen && s.mailArchivePolicySnapshot().DiskLimitBytes == limit
}

func (s *Store) archiveEvictionPolicyCurrent(limit int64, gen uint64) bool {
	if s == nil || limit < 1 {
		return false
	}
	s.archiveEvictPolicyMu.RLock()
	defer s.archiveEvictPolicyMu.RUnlock()
	return s.archiveEvictionPolicyCurrentLocked(limit, gen)
}

// SetSlowQueryLogger enables redacted structured slow-query diagnostics. Query
// text and arguments are deliberately excluded because they can contain mail
// content or credentials.
func (s *Store) SetSlowQueryLogger(thresholdMS int, logger *slog.Logger) {
	s.slowQueryLogger.Store(logger)
	if logger == nil || thresholdMS <= 0 {
		s.slowQueryThresholdNS.Store(0)
		return
	}
	if thresholdMS < defaultSlowQueryThresholdMS && strings.TrimSpace(os.Getenv("ICLOUD_DB_SLOW_QUERY_MS")) == "" {
		thresholdMS = defaultSlowQueryThresholdMS
	}
	s.slowQueryThresholdNS.Store(int64(time.Duration(thresholdMS) * time.Millisecond))
}

func slowQueryCaller() string {
	var pcs [16]uintptr
	n := runtime.Callers(1, pcs[:])
	if n == 0 {
		return "unknown"
	}
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		fn := trimSlowQueryCaller(frame.Function)
		if fn != "" && !isSlowQueryInternalFrame(fn) {
			return fn
		}
		if !more {
			break
		}
	}
	return "unknown"
}

func trimSlowQueryCaller(full string) string {
	if full == "" {
		return ""
	}
	if slash := strings.LastIndexByte(full, '/'); slash >= 0 && slash+1 < len(full) {
		return full[slash+1:]
	}
	return full
}

func isSlowQueryInternalFrame(fn string) bool {
	if strings.HasPrefix(fn, "runtime.") {
		return true
	}
	for _, internal := range [...]string{
		"store.slowQueryCaller",
		"store.(*Store).recordSlowQuery",
		"store.(*Store).execContext",
		"store.(*Store).queryContext",
		"store.(*Store).queryRowContext",
		"store.(*Store).txExecContext",
		"store.(*Store).txQueryContext",
		"store.(*Store).txQueryRowContext",
	} {
		if fn == internal || strings.HasPrefix(fn, internal+".") {
			return true
		}
	}
	return false
}

func (s *Store) recordSlowQuery(start time.Time, operation string) {
	duration := time.Since(start)
	threshold := time.Duration(s.slowQueryThresholdNS.Load())
	if threshold > 0 && duration >= threshold {
		if logger := s.slowQueryLogger.Load(); logger != nil {
			logger.Warn("database slow query", "event", "slow_query", "operation", operation, "duration_ms", duration.Milliseconds(), "threshold_ms", threshold.Milliseconds(), "dialect", "postgres", "caller", slowQueryCaller())
		}
	}
}

// PingContext checks connectivity without exposing a writable handle.
func (s *Store) PingContext(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// Observe the driver's commit result, including transactions using raw sql.Tx
// helpers and autocommit writes with RETURNING. Rollbacks do not publish data.
type mailboxWriteTraceState struct {
	mu           sync.Mutex
	pending      map[*pgx.Conn]bool
	policyClient map[*pgx.Conn]string
}

type mailboxWriteTracer struct {
	shared *sharedMailboxEpoch
	state  *mailboxWriteTraceState
}

type mailboxWriteRelevantKey struct{}

func newMailboxWriteTracer(shared *sharedMailboxEpoch) *mailboxWriteTracer {
	return &mailboxWriteTracer{shared: shared, state: &mailboxWriteTraceState{
		pending: make(map[*pgx.Conn]bool), policyClient: make(map[*pgx.Conn]string),
	}}
}

var mailboxCoreWriteTableSet = map[string]struct{}{
	"accounts":                 {},
	"aliases":                  {},
	"account_mailbox_settings": {},
	"account_mail_transports":  {},
	"account_proxy_configs":    {},
	"hme_forwarding_snapshots": {},
	"mail_groups":              {},
	"pool_accounts":            {},
	"pool_clients":             {},
	"pool_project_aliases":     {},
}

func isSQLIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// Keep quoted identifiers distinct from keywords. Ignore SQL inside comments,
// literals and function bodies, including nested PostgreSQL block comments.
func mailboxSQLToken(q string) (string, string) {
	for len(q) != 0 {
		switch {
		case strings.HasPrefix(q, "--"):
			_, q, _ = strings.Cut(q, "\n")
		case strings.HasPrefix(q, "/*"):
			q = q[2:]
			for depth := 1; depth > 0 && len(q) > 0; {
				switch {
				case strings.HasPrefix(q, "/*"):
					depth++
					q = q[2:]
				case strings.HasPrefix(q, "*/"):
					depth--
					q = q[2:]
				default:
					q = q[1:]
				}
			}
		case q[0] == '$':
			if end := postgresDollarDelimiterEnd(q, 0); end > 0 {
				_, q, _ = strings.Cut(q[end:], q[:end])
				return "?", q
			}
			return "$", q[1:]
		case q[0] == '\'' || q[0] == '"' || strings.HasPrefix(q, "E'") || strings.HasPrefix(q, "e'"):
			escape := q[0] == 'E' || q[0] == 'e'
			if escape {
				q = q[1:]
			}
			for i := 1; i < len(q); i++ {
				if escape && q[i] == '\\' {
					i++
					continue
				}
				if q[i] != q[0] {
					continue
				}
				if i+1 < len(q) && q[i+1] == q[0] {
					i++
					continue
				}
				return q[:i+1], q[i+1:]
			}
			return "", ""
		case isSQLIdentByte(q[0]):
			i := 1
			for i < len(q) && (isSQLIdentByte(q[i]) || q[i] == '$') {
				i++
			}
			return q[:i], q[i:]
		case q[0] <= ' ':
			q = q[1:]
		default:
			return q[:1], q[1:]
		}
	}
	return "", ""
}

func mailboxCoreWriteSQL(query string) bool {
	for len(query) > 0 {
		verb, rest := mailboxSQLToken(query)
		query = rest
		switch {
		case strings.EqualFold(verb, "insert"), strings.EqualFold(verb, "delete"):
			prep, after := mailboxSQLToken(rest)
			if !(strings.EqualFold(verb, "insert") && strings.EqualFold(prep, "into") ||
				strings.EqualFold(verb, "delete") && strings.EqualFold(prep, "from")) {
				continue
			}
			rest = after
		case strings.EqualFold(verb, "update"):
		default:
			continue
		}
		table, rest := mailboxSQLToken(rest)
		if strings.EqualFold(table, "only") {
			table, rest = mailboxSQLToken(rest)
		}
		for {
			dot, after := mailboxSQLToken(rest)
			if dot != "." {
				break
			}
			table, rest = mailboxSQLToken(after)
		}
		if _, ok := mailboxCoreWriteTableSet[strings.ToLower(strings.Trim(table, `"`))]; ok {
			return true
		}
	}
	return false
}

type mailboxWriteTraceMeta struct {
	relevant     bool
	txEnd        bool
	policyClient string
}

func isMailboxTxEndSQL(query string) bool {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return false
	}
	first := trimmed
	if idx := strings.IndexAny(trimmed, " \t\r\n;"); idx >= 0 {
		first = trimmed[:idx]
	}
	return strings.EqualFold(first, "commit") || strings.EqualFold(first, "rollback")
}

func (mailboxWriteTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	meta := mailboxWriteTraceMeta{
		relevant: !scopedMailboxInvalidation(ctx) && mailboxCoreWriteSQL(data.SQL),
		txEnd:    isMailboxTxEndSQL(data.SQL),
	}
	// Both UpdatePoolClientPolicy variants bind a single client ID last.
	if meta.relevant && strings.HasPrefix(strings.TrimSpace(data.SQL), "UPDATE pool_clients SET") {
		n := len(data.Args)
		if (n == 9 || n == 10) && strings.Contains(data.SQL, "webhook_policy_version = $"+strconv.Itoa(n-1)) &&
			strings.HasSuffix(strings.TrimSpace(data.SQL), "WHERE id = $"+strconv.Itoa(n)) {
			meta.policyClient, _ = data.Args[n-1].(string)
		}
	}
	return context.WithValue(ctx, mailboxWriteRelevantKey{}, meta)
}

func (st *mailboxWriteTraceState) clearLocked(conn *pgx.Conn) {
	delete(st.pending, conn)
	delete(st.policyClient, conn)
}

func (t mailboxWriteTracer) pruneClosedPendingLocked() {
	if len(t.state.pending) <= 64 {
		return
	}
	for c := range t.state.pending {
		if c == nil || c.IsClosed() {
			t.state.clearLocked(c)
		}
	}
}

func (t mailboxWriteTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	meta, _ := ctx.Value(mailboxWriteRelevantKey{}).(mailboxWriteTraceMeta)
	if data.Err != nil {
		if meta.txEnd || conn == nil || conn.IsClosed() {
			t.state.mu.Lock()
			t.state.clearLocked(conn)
			t.pruneClosedPendingLocked()
			t.state.mu.Unlock()
		}
		return
	}
	tag := data.CommandTag
	t.state.mu.Lock()
	defer t.state.mu.Unlock()
	if tag.String() == "COMMIT" {
		if t.state.pending[conn] {
			t.shared.bumpGlobal()
		} else if id := t.state.policyClient[conn]; id != "" {
			t.shared.bumpClient(id)
		}
		t.state.clearLocked(conn)
		return
	}
	if tag.String() == "ROLLBACK" {
		t.state.clearLocked(conn)
		return
	}
	if !meta.relevant || !(tag.Insert() || tag.Update() || tag.Delete() || tag.Select()) {
		return
	}
	autocommit := conn != nil && conn.PgConn() != nil && conn.PgConn().TxStatus() == 'I'
	if id := meta.policyClient; id != "" && tag.Update() && tag.RowsAffected() == 1 {
		t.shared.bumpClient(id)
		if conn != nil && !autocommit {
			prev := t.state.policyClient[conn]
			t.state.pending[conn] = t.state.pending[conn] || (prev != "" && prev != id)
			t.state.policyClient[conn] = id
			t.pruneClosedPendingLocked()
		}
	} else if autocommit {
		t.shared.bumpGlobal()
	} else if conn != nil {
		t.state.pending[conn] = true
		t.pruneClosedPendingLocked()
	}
}

const (
	runtimeHeartbeatInterval   = 15 * time.Second
	runtimeHeartbeatPruneEvery = 40 // ~10m between 24h stale-instance purges
)

func (s *Store) IsSingleRuntimeInstance() bool {
	return s.fastPathSelfHeld()
}

func (s *Store) releaseFastPathInPG(ctx context.Context) error {
	_, err := s.db.ExecContext(WithScopedMailboxInvalidation(ctx),
		`UPDATE credential_publish_fastpath_lease
		SET holder_id = '', lease_until = to_timestamp(0), revoked = FALSE
		WHERE id = 1 AND holder_id = $1`, s.runtimeInstanceID)
	if err == nil {
		s.fastPathHeldInPG.Store(false)
	}
	return err
}

func (s *Store) drainAndReleaseLocalFastPath() {
	drainCtx, drainStop := context.WithTimeout(context.Background(), fastPathWriteMax+500*time.Millisecond)
	drainErr := s.WaitLocalPublishDrain(drainCtx, []string{"*"})
	drainStop()
	if drainErr == nil {
		relCtx, relStop := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.releaseFastPathInPG(relCtx)
		relStop()
	}
}

func (s *Store) syncFastPathOnce(ctx context.Context, wake chan<- struct{}) {
	shared := s.mailboxCache.shared
	// Never renew when LISTEN is not ready; drain and release any held PG
	// lease once, then wait quietly for reconnect or the next 5s tick.
	if shared == nil || !shared.isListening() {
		s.activeRuntimeInstances.Store(0)
		s.invalidateLocalFastPath()
		if s.fastPathHeldInPG.Load() {
			s.drainAndReleaseLocalFastPath()
		}
		return
	}
	gen := s.fastPathEpoch.Load()
	reqStart := time.Now()
	scopedCtx := WithScopedMailboxInvalidation(ctx)
	tx, err := s.db.BeginTx(scopedCtx, nil)
	if err != nil {
		s.activeRuntimeInstances.Store(0)
		s.invalidateLocalFastPath()
		return
	}
	defer tx.Rollback()

	// Statement 1: lock the single lease row FOR UPDATE to serialize
	// strictly against BeginPublicationDrain on every peer.
	var prevHolder string
	var prevActive, prevRevoked bool
	err = tx.QueryRowContext(scopedCtx,
		`SELECT holder_id, lease_until > clock_timestamp(), revoked
		FROM credential_publish_fastpath_lease
		WHERE id = 1 FOR UPDATE`).Scan(&prevHolder, &prevActive, &prevRevoked)
	if err != nil {
		s.activeRuntimeInstances.Store(0)
		s.invalidateLocalFastPath()
		return
	}
	s.fastPathHeldInPG.Store(prevHolder == s.runtimeInstanceID)

	// Statement 2: read active instances and drains in a fresh READ
	// COMMITTED snapshot AFTER acquiring the row lock so any preceding
	// BeginPublicationDrain commit is guaranteed visible.
	var activeCount int32
	var selfAlive, hasDrain bool
	err = tx.QueryRowContext(scopedCtx, `WITH active AS (
			SELECT count(*) AS cnt, COALESCE(bool_or(instance_id = $1), FALSE) AS self_alive
			FROM runtime_instances
			WHERE heartbeat_at > clock_timestamp() - ($2 * interval '1 second') AND stopped_at IS NULL
		)
		SELECT
			(SELECT cnt FROM active),
			(SELECT self_alive FROM active),
			EXISTS(
				SELECT 1 FROM credential_publish_drains
				WHERE expires_at > LEAST($3::bigint, (EXTRACT(EPOCH FROM clock_timestamp()) * 1000000000)::bigint)
			)`,
		s.runtimeInstanceID,
		int64((3*runtimeHeartbeatInterval)/time.Second),
		time.Now().UnixNano(),
	).Scan(&activeCount, &selfAlive, &hasDrain)
	if err != nil {
		s.activeRuntimeInstances.Store(0)
		s.invalidateLocalFastPath()
		return
	}
	s.activeRuntimeInstances.Store(activeCount)

	// Only an UNEXPIRED, unrevoked self-held lease qualifies for renewal.
	// An expired self-held lease MUST follow fresh-grant rules (!hasDrain).
	selfValidRenew := prevHolder == s.runtimeInstanceID && prevActive && !prevRevoked
	freshGrant := !hasDrain && (prevHolder == "" || !prevActive)
	canAcquire := activeCount == 1 && selfAlive && (selfValidRenew || freshGrant) &&
		shared.isListening() && s.fastPathEpoch.Load() == gen

	if canAcquire {
		if _, err = tx.ExecContext(scopedCtx,
			`UPDATE credential_publish_fastpath_lease
			SET holder_id = $1,
				lease_until = clock_timestamp() + ($2 * interval '1 second'),
				revoked = FALSE
			WHERE id = 1`,
			s.runtimeInstanceID,
			int64(fastPathLeaseTTL/time.Second),
		); err != nil {
			s.invalidateLocalFastPath()
			return
		}
		// Mark conservatively before Commit so an ambiguous commit timeout still
		// triggers an idempotent release on subsequent disconnect.
		s.fastPathHeldInPG.Store(true)
		if err = tx.Commit(); err != nil {
			s.invalidateLocalFastPath()
			return
		}
		validUntil := reqStart.Add(fastPathLeaseTTL - fastPathSafetyMargin)
		if !s.localPublish.grantFastPathIfEpochMatches(shared, &s.fastPathEpoch, gen, validUntil) {
			if shared.isListening() {
				if wake != nil {
					select {
					case wake <- struct{}{}:
					default:
					}
				}
			} else {
				s.drainAndReleaseLocalFastPath()
			}
		}
		return
	}

	_ = tx.Rollback()
	s.invalidateLocalFastPath()
	if prevHolder == s.runtimeInstanceID {
		s.drainAndReleaseLocalFastPath()
	} else if prevHolder != "" && prevHolder != s.runtimeInstanceID && prevActive && !prevRevoked {
		s.revokeForeignFastPathLease(ctx, prevHolder)
	}
}

func (s *Store) startRuntimeHeartbeat(ctx context.Context) error {
	started := s.now().UTC()
	wake := make(chan struct{}, 1)
	shared := s.mailboxCache.shared
	if shared != nil {
		shared.runtimeWatchers.Store(s, wake)
	}
	heartbeat := func(ctx context.Context, pruneExpired bool) error {
		// Re-register after a long outage. A SELECT command tag keeps this
		// periodic write from invalidating the shared mailbox cache.
		var alive bool
		if pruneExpired {
			return s.db.QueryRowContext(ctx, `WITH expired AS (
				DELETE FROM runtime_instances WHERE instance_id <> $1 AND heartbeat_at < now() - interval '24 hours'
			), refreshed AS (
				INSERT INTO runtime_instances(instance_id, started_at, heartbeat_at) VALUES ($1, $2, now())
				ON CONFLICT(instance_id) DO UPDATE SET heartbeat_at = excluded.heartbeat_at
				WHERE runtime_instances.stopped_at IS NULL RETURNING true
			) SELECT * FROM refreshed`, s.runtimeInstanceID, started).Scan(&alive)
		}
		return s.db.QueryRowContext(ctx, `WITH refreshed AS (
			INSERT INTO runtime_instances(instance_id, started_at, heartbeat_at) VALUES ($1, $2, now())
			ON CONFLICT(instance_id) DO UPDATE SET heartbeat_at = excluded.heartbeat_at
			WHERE runtime_instances.stopped_at IS NULL RETURNING true
		) SELECT * FROM refreshed`, s.runtimeInstanceID, started).Scan(&alive)
	}
	if err := heartbeat(ctx, true); err != nil {
		if shared != nil {
			shared.runtimeWatchers.Delete(s)
		}
		return err
	}
	s.runtimeHeartbeatStarted.Store(true)
	s.syncFastPathOnce(ctx, wake)
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(fastPathRenewInterval)
		defer ticker.Stop()
		heartbeatStride := max(1, int(runtimeHeartbeatInterval/fastPathRenewInterval))
		ticks := 0
		hbTicks := 0
		for {
			select {
			case <-runCtx.Done():
				return
			case <-wake:
				refreshCtx, stop := context.WithTimeout(runCtx, 3*time.Second)
				s.syncFastPathOnce(refreshCtx, wake)
				stop()
			case <-ticker.C:
				ticks++
				pulseCtx, stop := context.WithTimeout(runCtx, 3*time.Second)
				if ticks%heartbeatStride == 0 {
					hbTicks++
					if err := heartbeat(pulseCtx, hbTicks%runtimeHeartbeatPruneEvery == 0); err != nil {
						s.activeRuntimeInstances.Store(0)
						s.invalidateLocalFastPath()
						stop()
						continue
					}
				}
				s.syncFastPathOnce(pulseCtx, wake)
				stop()
			}
		}
	}()
	s.stopRuntime = sync.OnceValue(func() error {
		cancel()
		<-done
		if shared != nil {
			shared.runtimeWatchers.Delete(s)
		}
		s.activeRuntimeInstances.Store(0)
		s.invalidateLocalFastPath()
		drainCtx, drainStop := context.WithTimeout(context.Background(), fastPathWriteMax+500*time.Millisecond)
		drainErr := s.WaitLocalPublishDrain(drainCtx, []string{"*"})
		drainStop()
		stopCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		var releaseErr error
		if drainErr == nil {
			releaseErr = s.releaseFastPathInPG(stopCtx)
		}
		_, stopRowErr := s.db.ExecContext(stopCtx, `UPDATE runtime_instances SET stopped_at = now() WHERE instance_id = $1`, s.runtimeInstanceID)
		return errors.Join(drainErr, releaseErr, stopRowErr)
	})
	return nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	var stopErr error
	if s.analyzeCancel != nil {
		s.analyzeCancel()
		if s.analyzeDone != nil {
			<-s.analyzeDone
		}
	}
	if s.stopRuntime != nil {
		stopErr = s.stopRuntime()
	}
	s.closeArchiveCleanupWorker()
	s.closeMailJourneyRecorder()
	accessErr := s.closeAliasAccessWriter()
	s.mailboxCache.close()
	return errors.Join(stopErr, accessErr, s.db.Close())
}

// DBStats returns the current database/sql pool statistics for adaptive
// admission and backpressure controllers.
func (s *Store) DBStats() sql.DBStats {
	if s == nil || s.db == nil {
		return sql.DBStats{}
	}
	return s.db.Stats()
}

// ValidatePostgresURL verifies that dataSource uses the URL form supported by
// OpenContext. It does not connect to the database.
func ValidatePostgresURL(dataSource string) error {
	_, err := normalizePostgresURL(dataSource)
	return err
}

func hasPostgresScheme(dataSource string) bool {
	dataSource = strings.TrimSpace(dataSource)
	separator := strings.IndexByte(dataSource, ':')
	if separator <= 0 {
		return false
	}
	scheme := dataSource[:separator]
	return strings.EqualFold(scheme, "postgres") || strings.EqualFold(scheme, "postgresql")
}

func normalizePostgresURL(dataSource string) (string, error) {
	dataSource = strings.TrimSpace(dataSource)
	separator := strings.IndexByte(dataSource, ':')
	if separator <= 0 {
		return "", ErrInvalidPostgresURL
	}

	scheme := strings.ToLower(dataSource[:separator])
	if scheme != "postgres" && scheme != "postgresql" {
		return "", ErrInvalidPostgresURL
	}
	if len(dataSource) < separator+3 || dataSource[separator+1:separator+3] != "//" {
		return "", ErrInvalidPostgresURL
	}

	parsed, err := url.Parse(dataSource)
	if err != nil || parsed.Opaque != "" || !strings.EqualFold(parsed.Scheme, scheme) {
		return "", ErrInvalidPostgresURL
	}
	return scheme + dataSource[separator:], nil
}

func (s *Store) execContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if s.slowQueryThresholdNS.Load() > 0 {
		defer s.recordSlowQuery(time.Now(), "exec")
	}
	result, err := s.db.ExecContext(ctx, s.rebind(query), args...)
	if err == nil && !scopedMailboxInvalidation(ctx) && mailboxCoreWriteSQL(query) {
		s.mailboxCache.bump()
	}
	return result, err
}

func (s *Store) queryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if s.slowQueryThresholdNS.Load() > 0 {
		defer s.recordSlowQuery(time.Now(), "query")
	}
	return s.db.QueryContext(ctx, s.rebind(query), args...)
}

func (s *Store) queryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if s.slowQueryThresholdNS.Load() > 0 {
		defer s.recordSlowQuery(time.Now(), "query_row")
	}
	return s.db.QueryRowContext(ctx, s.rebind(query), args...)
}

func (s *Store) txExecContext(ctx context.Context, tx *sql.Tx, query string, args ...any) (sql.Result, error) {
	if s.slowQueryThresholdNS.Load() > 0 {
		defer s.recordSlowQuery(time.Now(), "tx_exec")
	}
	return tx.ExecContext(ctx, s.rebind(query), args...)
}

func (s *Store) txQueryContext(ctx context.Context, tx *sql.Tx, query string, args ...any) (*sql.Rows, error) {
	if s.slowQueryThresholdNS.Load() > 0 {
		defer s.recordSlowQuery(time.Now(), "tx_query")
	}
	return tx.QueryContext(ctx, s.rebind(query), args...)
}

func (s *Store) txQueryRowContext(ctx context.Context, tx *sql.Tx, query string, args ...any) *sql.Row {
	if s.slowQueryThresholdNS.Load() > 0 {
		defer s.recordSlowQuery(time.Now(), "tx_query_row")
	}
	return tx.QueryRowContext(ctx, s.rebind(query), args...)
}

func (s *Store) beginAddressNamespaceTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	if err := s.lockAddressNamespaceTx(ctx, tx); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("lock address namespace: %w", err)
	}
	return tx, nil
}

// lockAddressNamespaceTx serializes the cross-table address namespace shared
// by accounts.email and custom-generated aliases.address. Callers must acquire
// this lock before any account row lock so account updates and custom alias
// generation cannot deadlock while enforcing the shared identity invariant.
func (s *Store) lockAddressNamespaceTx(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock($1)`, addressNamespaceAdvisoryLock)
	return err
}

// lockAccountForUpdate serializes account-scoped writes across application
// processes for the lifetime of the transaction.
func (s *Store) lockAccountForUpdate(ctx context.Context, tx *sql.Tx, accountID int64) error {
	_, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	return err
}

func (s *Store) lockAccountVersionForUpdate(ctx context.Context, tx *sql.Tx, accountID int64) (int64, error) {
	var version int64
	err := s.txQueryRowContext(ctx, tx, `SELECT updated_at FROM accounts WHERE id = $1 FOR UPDATE`, accountID).Scan(&version)
	if err == nil {
		recordArchiveAccountLock(tx, accountID)
	}
	return version, err
}

func (s *Store) nextAccountVersion(current int64) (int64, error) {
	candidate := timestamp(s.now())
	if candidate > current {
		return candidate, nil
	}
	if current == int64(^uint64(0)>>1) {
		return 0, errors.New("account version is exhausted")
	}
	return current + 1, nil
}

func (s *Store) bumpAccountVersionTx(ctx context.Context, tx *sql.Tx, accountID, current int64) (int64, error) {
	next, err := s.nextAccountVersion(current)
	if err != nil {
		return 0, err
	}
	result, err := s.txExecContext(ctx, tx, `
		UPDATE accounts SET updated_at = ?
		WHERE id = ? AND updated_at = ?`, next, accountID, current)
	if err != nil {
		return 0, err
	}
	if err := requireAffected(result, "account"); err != nil {
		return 0, err
	}
	return next, nil
}

const (
	rebindCacheMaxEntries  = 4096
	rebindCacheMaxQueryLen = 8192
)

var (
	rebindCache     sync.Map
	rebindCacheSize atomic.Int32
)

func (s *Store) rebind(query string) string {
	if strings.IndexByte(query, '?') < 0 {
		return query
	}
	return cachedRebindPostgres(query)
}

func cachedRebindPostgres(query string) string {
	if strings.IndexByte(query, '?') < 0 {
		return query
	}
	if len(query) > rebindCacheMaxQueryLen {
		return rebindPostgres(query)
	}
	if cached, ok := rebindCache.Load(query); ok {
		return cached.(string)
	}
	rebound := rebindPostgres(query)
	for {
		current := rebindCacheSize.Load()
		if current >= rebindCacheMaxEntries {
			return rebound
		}
		if rebindCacheSize.CompareAndSwap(current, current+1) {
			if actual, loaded := rebindCache.LoadOrStore(query, rebound); loaded {
				rebindCacheSize.Add(-1)
				return actual.(string)
			}
			return rebound
		}
	}
}

// rebindPostgres replaces placeholders while leaving quoted text, identifiers,
// dollar-quoted bodies, and comments untouched.
func rebindPostgres(query string) string {
	var result strings.Builder
	result.Grow(len(query) + 8)
	placeholder := 1

	for index := 0; index < len(query); {
		switch query[index] {
		case '\'':
			start := index
			escapeString := start > 0 && (query[start-1] == 'E' || query[start-1] == 'e')
			index++
			for index < len(query) {
				if escapeString && query[index] == '\\' && index+1 < len(query) {
					index += 2
					continue
				}
				if query[index] == '\'' {
					index++
					if index < len(query) && query[index] == '\'' {
						index++
						continue
					}
					break
				}
				index++
			}
			result.WriteString(query[start:index])
		case '"':
			start := index
			index++
			for index < len(query) {
				if query[index] == '"' {
					index++
					if index < len(query) && query[index] == '"' {
						index++
						continue
					}
					break
				}
				index++
			}
			result.WriteString(query[start:index])
		case '-':
			if index+1 < len(query) && query[index+1] == '-' {
				end := strings.IndexByte(query[index+2:], '\n')
				if end < 0 {
					result.WriteString(query[index:])
					return result.String()
				}
				end += index + 3
				result.WriteString(query[index:end])
				index = end
				continue
			}
			result.WriteByte(query[index])
			index++
		case '/':
			if index+1 < len(query) && query[index+1] == '*' {
				end := strings.Index(query[index+2:], "*/")
				if end < 0 {
					result.WriteString(query[index:])
					return result.String()
				}
				end += index + 4
				result.WriteString(query[index:end])
				index = end
				continue
			}
			result.WriteByte(query[index])
			index++
		case '$':
			delimiterEnd := postgresDollarDelimiterEnd(query, index)
			if delimiterEnd < 0 {
				result.WriteByte(query[index])
				index++
				continue
			}
			delimiter := query[index:delimiterEnd]
			closingOffset := strings.Index(query[delimiterEnd:], delimiter)
			if closingOffset < 0 {
				result.WriteString(query[index:])
				return result.String()
			}
			end := delimiterEnd + closingOffset + len(delimiter)
			result.WriteString(query[index:end])
			index = end
		case '?':
			fmt.Fprintf(&result, "$%d", placeholder)
			placeholder++
			index++
		default:
			result.WriteByte(query[index])
			index++
		}
	}
	return result.String()
}

func postgresDollarDelimiterEnd(query string, start int) int {
	if start+1 >= len(query) {
		return -1
	}
	if query[start+1] == '$' {
		return start + 2
	}
	first := query[start+1]
	if first != '_' && (first < 'A' || first > 'Z') && (first < 'a' || first > 'z') {
		return -1
	}
	for index := start + 2; index < len(query); index++ {
		character := query[index]
		if character == '$' {
			return index + 1
		}
		if character != '_' && (character < 'A' || character > 'Z') &&
			(character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return -1
		}
	}
	return -1
}

func timestamp(t time.Time) int64 { return t.UTC().UnixNano() }

func timeFromTimestamp(value int64) time.Time {
	return time.Unix(0, value).UTC()
}

func nullableTimestamp(value *time.Time) any {
	if value == nil {
		return nil
	}
	return timestamp(*value)
}

func timePtr(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	t := timeFromTimestamp(value.Int64)
	return &t
}
