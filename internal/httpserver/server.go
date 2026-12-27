package httpserver

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/events"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
	"icloud-api/internal/webhook"
)

//go:embed docs.html
var publicDocsAssets embed.FS

type Server struct {
	shutdown             chan struct{}
	shutdownOnce         sync.Once
	store                *store.Store
	accountBatchStore    adminAccountBatchStore
	batchFamilyTarget    any
	resourceGovernance   resourceGovernanceStore
	systemDefaultProxy   systemDefaultProxyStore
	cipher               *secure.Cipher
	cfg                  config.Config
	logger               *slog.Logger
	applicationLogs      ApplicationLogSource
	operationalEvents    *events.Bus
	now                  func() time.Time
	startedAt            time.Time
	publicStatusMu       sync.Mutex
	publicStatusCache    publicServiceStatus
	publicStatusUntil    time.Time
	systemMaintenance    systemMaintenanceState
	challengeCounts      challengeCountCache
	statusPageHandler    http.Handler
	sync                 func(int64) error
	manualSync           func(int64) error
	accountSyncReader    accountSyncReader
	accountSyncDetail    func(context.Context, int64, *gin.Context) (adminAPIAccountDetailDTO, error)
	selfHealProbe        func(context.Context, int64) error
	selfHealProbeAccount func(context.Context, int64, bool) (store.AccountSelfHeal, error)
	syncProgress         func(int64) (domain.MailboxSyncProgress, bool)
	mailSyncObserver     MailSyncObserver
	mailboxWatchHealthy  func(int64) bool
	hmeSync              HMESyncService
	hmeSyncMu            sync.RWMutex
	familyService        *applefamily.Service
	autoCreate           AliasAutoCreationService
	lockAccount          func(context.Context, int64, func() error) error
	accountRuntimeEvict  func(context.Context, int64) error
	batchEvictSemOnce    sync.Once
	batchEvictSem        chan struct{}
	batchEvictQueueMu    sync.Mutex
	batchEvictQueue      chan batchEvictTask
	batchEvictWorkers    int
	defaultEgressEvict   func(context.Context)
	seenNotify           func()
	ready                func() bool
	adminSPA             *adminSPA
	pickupExecution      *AdaptiveLimiter
	pickupWaiters        *WaiterLimiter
	armAccount           func(int64, time.Duration)
	prewarmAccount       func(int64)
	coldAuthLimiter      *windowLimiter
	coldAuthCleanLimiter *windowLimiter
	coldAuthSem          chan struct{}

	mailSyncWakeMu            sync.Mutex
	mailSyncWake              map[int64]time.Time
	credentialRotationMu      ctxRWMutex
	eventPublicationMu        ctxRWMutex
	eventAuthRevision         atomic.Uint64
	publicationDrainMu        sync.RWMutex
	publicationDrains         map[string]int
	readCacheInitOnce         sync.Once
	emlPreviewCache           *emlPreviewCache
	dashboardSummaryCache     *ttlSingleflightCache[dashboardSummaryCacheKey, dashboardSummaryResponse]
	accountHealthSummaryCache *ttlSingleflightCache[accountHealthSummaryCacheKey, adminAccountHealthSummary]
	eventAuthCache            *eventAuthCache
	pickupGateMu              sync.RWMutex
	pickupGate                *pickupAdmissionGate

	poolRefreshMu           sync.Mutex
	poolRefresh             poolRefreshHealth
	manualAliasMu           sync.Mutex
	batchMu                 sync.Mutex
	batchWakeOnce           sync.Once
	batchWake               chan struct{}
	manualAliasesRunning    map[int64]bool
	manualProbesRunning     map[int64]bool
	demandAliasSync         func(context.Context, int64) error
	mailboxChanges          func(int64) (<-chan struct{}, time.Duration)
	sharedMailboxReceiver   bool
	aliasDemandShards       [64]aliasDemandShard
	accountPickupShards     [64]accountPickupShard
	aliasCreationJobs       aliasCreationJobRuntime
	aliasDeletionJobs       aliasDeletionJobRuntime
	poolAliasRetirementJobs poolAliasRetirementJobRuntime

	loginLimiter                *windowLimiter
	loginUserLimiter            *windowLimiter
	loginRequestLimiter         *windowLimiter
	credentialRotationLimiter   *windowLimiter
	credentialExportLimiter     *windowLimiter
	credentialExportPageLimiter *windowLimiter
	externalAPILimiter          *windowLimiter
	publicRates                 publicRateLimiter
	poolClientRateMu            sync.Mutex
	poolClientRates             map[string]poolClientRateBucket
	capReconcileWatermarks      sync.Map
	capReconcileMu              sync.Mutex
	capReconcileNext            time.Time
	webhookDispatcher           *webhook.Dispatcher
	allowInsecureWebhookTest    bool
	oauthTokenHash              []byte
	oauthTokenConfigured        bool
	communityInfo               verifiedCommunityInfo
	communityOK                 atomic.Bool
}

// SetHMESyncService configures Apple Hide My Email authentication and
// directory synchronization. It must be called before Router starts serving.
func (s *Server) SetHMESyncService(service HMESyncService) {
	s.hmeSyncMu.Lock()
	defer s.hmeSyncMu.Unlock()
	s.hmeSync = service
}

func (s *Server) hmeSyncSnapshot() HMESyncService {
	s.hmeSyncMu.RLock()
	defer s.hmeSyncMu.RUnlock()
	return s.hmeSync
}

func (s *Server) SetAppleFamilyService(service *applefamily.Service) {
	s.familyService = service
	if service != nil {
		service.SetAutomaticLoginNotifier(s.notifyAutomaticLogin)
	}
}

// AliasAutoCreationService supplies the durable per-account scheduler to the
// administrator API. It is optional so embedders that do not run the worker
// can still use the rest of the server.
type AliasAutoCreationService interface {
	GetSchedule(context.Context, int64) (domain.AliasCreationSchedule, error)
	SetEnabled(context.Context, int64, bool) (domain.AliasCreationSchedule, error)
}

func (s *Server) SetAliasAutoCreationService(service AliasAutoCreationService) {
	s.autoCreate = service
}

// SetAutoCreationService is an alias retained for embedders using the shorter
// name introduced during the worker integration.
func (s *Server) SetAutoCreationService(service AliasAutoCreationService) {
	s.SetAliasAutoCreationService(service)
}

type adminSPA struct {
	index        []byte
	preloads     map[string]string
	assets       fs.FS
	assetHandler http.Handler
}

// SetAccountLocker makes account mutations share the sync manager's keyed
// lock. It must be configured before Router starts serving requests.
func (s *Server) SetAccountLocker(locker func(context.Context, int64, func() error) error) {
	s.lockAccount = locker
}

// SetDefaultEgressEvictor installs the callback invoked after the global
// fallback proxy changes so existing connection pools are evicted.
func (s *Server) SetDefaultEgressEvictor(evictor func(context.Context)) {
	s.defaultEgressEvict = evictor
}

func (s *Server) evictDefaultEgressRuntime(ctx context.Context) {
	if s == nil || s.defaultEgressEvict == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	evictCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	s.defaultEgressEvict(evictCtx)
}

// SetAccountRuntimeEvictor 在开始接收请求前设置账号变更后的设备交接操作。
func (s *Server) SetAccountRuntimeEvictor(evictor func(context.Context, int64) error) {
	s.accountRuntimeEvict = evictor
}

const (
	adminBatchEvictConcurrency = 4
	adminBatchEvictQueueSize   = 256
)

var (
	singleAccountRemoteEvictTimeout = 35 * time.Second
	batchAccountRemoteEvictTimeout  = 3 * time.Second
	batchAccountTotalSyncTimeout    = 10 * time.Second
	batchAccountAsyncEvictTimeout   = 30 * time.Second
)

func (s *Server) batchEvictSemaphore() chan struct{} {
	s.batchEvictSemOnce.Do(func() {
		if s.batchEvictSem == nil {
			s.batchEvictSem = make(chan struct{}, adminBatchEvictConcurrency)
		}
	})
	return s.batchEvictSem
}

func (s *Server) enqueueBatchEvictAsync(accountID int64) bool {
	if s == nil || s.accountRuntimeEvict == nil || s.serverShuttingDown() {
		return false
	}
	sem := s.batchEvictSemaphore()
	asyncTimeout := batchAccountAsyncEvictTimeout
	if asyncTimeout <= 0 {
		asyncTimeout = 10 * time.Second
	}
	s.batchEvictQueueMu.Lock()
	if s.batchEvictQueue == nil {
		s.batchEvictQueue = make(chan batchEvictTask, adminBatchEvictQueueSize)
	}
	queue := s.batchEvictQueue
	var enqueued bool
	select {
	case queue <- batchEvictTask{accountID: accountID, timeout: asyncTimeout}:
		enqueued = true
	default:
		enqueued = false
	}
	startWorker := enqueued && s.batchEvictWorkers < cap(sem)
	if startWorker {
		s.batchEvictWorkers++
	}
	s.batchEvictQueueMu.Unlock()

	if !enqueued {
		return false
	}
	if startWorker {
		evictFn := s.accountRuntimeEvict
		logger := s.logger
		go func() {
			counted := true
			defer func() {
				if counted {
					s.batchEvictQueueMu.Lock()
					if s.batchEvictWorkers > 0 {
						s.batchEvictWorkers--
					}
					s.batchEvictQueueMu.Unlock()
				}
			}()
			for {
				if s.serverShuttingDown() {
					return
				}
				var task batchEvictTask
				select {
				case task = <-queue:
				default:
					s.batchEvictQueueMu.Lock()
					select {
					case task = <-queue:
						s.batchEvictQueueMu.Unlock()
					default:
						if s.batchEvictWorkers > 0 {
							s.batchEvictWorkers--
						}
						counted = false
						s.batchEvictQueueMu.Unlock()
						return
					}
				}
				if s.shutdown != nil {
					select {
					case sem <- struct{}{}:
					case <-s.shutdown:
						return
					}
				} else {
					sem <- struct{}{}
				}
				bgCtx, bgCancel := s.batchEvictBackgroundContext(task.timeout)
				if err := evictFn(bgCtx, task.accountID); err != nil && logger != nil {
					logger.Warn("批量删号后台补驱逐失败", "account_id", task.accountID, "error", err)
				}
				bgCancel()
				<-sem
			}
		}()
	}
	return true
}

type batchEvictTask struct {
	accountID int64
	timeout   time.Duration
}

func (s *Server) serverShuttingDown() bool {
	if s == nil || s.shutdown == nil {
		return false
	}
	select {
	case <-s.shutdown:
		return true
	default:
		return false
	}
}

func (s *Server) batchEvictBackgroundContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	bgCtx, cancel := context.WithTimeout(context.Background(), timeout)
	if s == nil || s.shutdown == nil {
		return bgCtx, cancel
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-s.shutdown:
			cancel()
		case <-done:
		}
	}()
	return bgCtx, func() {
		cancel()
		close(done)
	}
}

func (s *Server) evictAccountRuntime(ctx context.Context, accountID int64) error {
	_, err := s.evictAccountRuntimeWithReceivers(ctx, accountID, nil, false)
	return err
}

func (s *Server) evictAccountRuntimeWithReceivers(ctx context.Context, accountID int64, receiverIDs []int64, batchMode bool) (bool, error) {
	return s.evictAccountRuntimeWithReceiversBudget(ctx, accountID, receiverIDs, batchMode, batchAccountRemoteEvictTimeout)
}

func (s *Server) evictAccountRuntimeWithReceiversBudget(ctx context.Context, accountID int64, receiverIDs []int64, batchMode bool, syncTimeout time.Duration) (bool, error) {
	if s.mailSyncObserver != nil {
		if evictor, ok := any(s.mailSyncObserver).(mailSyncReceiverEvictor); ok {
			evictor.EvictAccountConnectionWithReceivers(accountID, receiverIDs)
		} else {
			s.mailSyncObserver.EvictAccountConnection(accountID)
		}
	}
	if s.accountRuntimeEvict == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !batchMode {
		// 账号已经保存，客户端断开后仍等待设备进程确认停止旧连接。
		evictCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleAccountRemoteEvictTimeout)
		defer cancel()
		if err := s.accountRuntimeEvict(evictCtx, accountID); err != nil {
			return true, err
		}
		return false, nil
	}

	var evictErr error
	if syncTimeout > 0 {
		evictCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTimeout)
		evictErr = s.accountRuntimeEvict(evictCtx, accountID)
		cancel()
		if evictErr == nil {
			return false, nil
		}
	}

	if s.serverShuttingDown() {
		if s.logger != nil {
			s.logger.Warn("服务停机中，跳过批量删号后台补驱逐", "account_id", accountID, "error", evictErr)
		}
		return true, nil
	}

	if !s.enqueueBatchEvictAsync(accountID) && s.logger != nil {
		s.logger.Warn("批量删号后台补驱逐队列已满，已跳过异步重试", "account_id", accountID, "error", evictErr)
	}
	return true, nil
}

// SetSeenNotifier wakes the durable IMAP flag worker after a legacy direct
// link consumes a message. It is optional for embedders without that worker.
func (s *Server) SetSeenNotifier(notify func()) {
	s.seenNotify = notify
}

// SetManualSync installs the interactive single-account sync callback,
// keeping manual triggers isolated from detached background/batch sync paths.
func (s *Server) SetManualSync(fn func(int64) error) {
	s.manualSync = fn
}

// SetSyncProgressProvider exposes the sync manager's in-memory activity to
// administrator API reads. Progress is intentionally runtime state; durable
// success and failure remain on the account record.
func (s *Server) SetSyncProgressProvider(provider func(int64) (domain.MailboxSyncProgress, bool)) {
	s.syncProgress = provider
}

// SetReadinessChecker adds process-level dependencies, such as the public
// IMAPS listener, to /healthz. It must be configured before Router is served.
func (s *Server) SetReadinessChecker(checker func() bool) {
	s.ready = checker
}

// SetWebhookDispatcher wires the asynchronous outbox sender so test/live events wake immediately.
func (s *Server) SetWebhookDispatcher(dispatcher *webhook.Dispatcher) {
	s.webhookDispatcher = dispatcher
}

// WakeWebhookDispatcher triggers a non-blocking outbox delivery pass when configured.
func (s *Server) WakeWebhookDispatcher() {
	if s.webhookDispatcher != nil {
		s.webhookDispatcher.Wake()
	}
}

func (s *Server) withAccountLock(ctx context.Context, accountID int64, operation func() error) error {
	if s.lockAccount == nil {
		return operation()
	}
	return s.lockAccount(ctx, accountID, operation)
}

// SetMailboxWatchHealth must be called before serving requests. A healthy IDLE
// subscription already keeps the archive current; only outages need API wakes.
func (s *Server) SetMailboxWatchHealth(healthy func(int64) bool) {
	s.mailboxWatchHealthy = healthy
}

func (s *Server) SetAccountArmer(fn func(int64, time.Duration)) { s.armAccount = fn }

func (s *Server) SetAccountPrewarmer(fn func(int64)) { s.prewarmAccount = fn }

func (s *Server) SetAliasDemandSync(sync func(context.Context, int64) error) {
	s.demandAliasSync = sync
}

// SetSharedMailboxReceiver keeps HTTP waiters separate from upstream slots.
// The receiver itself must bound and serialize real work per primary account.
func (s *Server) SetSharedMailboxReceiver(sync func(context.Context, int64) error) {
	s.demandAliasSync = sync
	s.sharedMailboxReceiver = true
}

// SetMailboxChanges enables optional, bounded Pool waits on shared commits.
// The hook never starts a receiver or performs network IO itself.
func (s *Server) SetMailboxChanges(changes func(int64) (<-chan struct{}, time.Duration)) {
	s.mailboxChanges = changes
}

// requestMailboxSync is the compatibility path used when on-demand-only mode
// is disabled. It coalesces external polling into a bounded background sync.
func (s *Server) requestMailboxSync(accountID int64, now time.Time) {
	if s == nil || s.sync == nil || accountID < 1 {
		return
	}
	if s.mailboxWatchHealthy != nil && s.mailboxWatchHealthy(accountID) {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	const cooldown = 10 * time.Second
	s.mailSyncWakeMu.Lock()
	if s.mailSyncWake == nil {
		s.mailSyncWake = make(map[int64]time.Time)
	}
	if last, ok := s.mailSyncWake[accountID]; ok && !now.Before(last) && now.Sub(last) < cooldown {
		s.mailSyncWakeMu.Unlock()
		return
	}
	s.mailSyncWake[accountID] = now
	s.mailSyncWakeMu.Unlock()
	syncFn := s.sync
	logger := s.logger
	go func() {
		err := syncFn(accountID)
		if err == nil || errors.Is(err, syncer.ErrSyncQueued) || errors.Is(err, syncer.ErrSyncPending) {
			return
		}
		if logger != nil {
			logger.Warn("外部邮件查询触发同步未入队", "account_id", accountID, "error", err)
		}
	}()
}

func (s *Server) recovery() gin.HandlerFunc {
	// Gin's default recovery dumps the request line, which would expose a
	// query-string API key. Keep diagnostics at path/request-ID granularity.
	return gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, _ any) {
		s.logger.Error("HTTP 请求异常", "path", s.redactedRequestPath(c.Request.URL.Path), "request_id", requestID(c))
		c.AbortWithStatus(http.StatusInternalServerError)
	})
}

func New(st *store.Store, cipher *secure.Cipher, cfg config.Config, logger *slog.Logger, syncFn func(int64) error) (*Server, error) {
	if err := config.NormalizePublicRateLimit(&cfg); err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("数据存储未配置")
	}
	if cipher == nil {
		return nil, fmt.Errorf("凭据加密器未配置")
	}
	if logger == nil {
		logger = slog.Default()
	}
	spa, err := loadAdminSPA(cfg.WebRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.AdminPath) == "" {
		// Direct unit embedders do not run the process bootstrap. Production
		// startup always replaces this fixture prefix from the keys volume.
		cfg.AdminPath = "/00000000000000000000000000000000/admin"
	}
	cfg.AdminPath, err = secure.NormalizeAdminPath(cfg.AdminPath)
	if err != nil {
		return nil, fmt.Errorf("配置管理路径: %w", err)
	}
	oauthTokenConfigured := strings.TrimSpace(cfg.OAuthToken) != ""
	oauthTokenHash := secure.HashToken(cfg.OAuthToken)
	cfg.OAuthToken = ""
	eventBus := events.New()
	var dbStats func() sql.DBStats
	if st != nil {
		st.SetEventBus(eventBus)
		dbStats = st.DBStats
	}
	waiters := NewWaiterLimiter()
	server := &Server{
		shutdown:                    make(chan struct{}),
		batchEvictSem:               make(chan struct{}, adminBatchEvictConcurrency),
		store:                       st,
		cipher:                      cipher,
		cfg:                         cfg,
		logger:                      logger,
		operationalEvents:           eventBus,
		now:                         time.Now,
		startedAt:                   time.Now(),
		sync:                        syncFn,
		adminSPA:                    spa,
		loginLimiter:                newWindowLimiter(8, 10*time.Minute),
		loginUserLimiter:            newWindowLimiter(20, 10*time.Minute),
		loginRequestLimiter:         newWindowLimiter(60, time.Minute),
		credentialRotationLimiter:   newWindowLimiter(5, 15*time.Minute),
		credentialExportLimiter:     newWindowLimiter(10, 10*time.Minute),
		credentialExportPageLimiter: newWindowLimiter(300, time.Minute),
		externalAPILimiter:          newWindowLimiter(300, time.Minute),
		oauthTokenHash:              oauthTokenHash,
		oauthTokenConfigured:        oauthTokenConfigured,
		pickupWaiters:               waiters,
		coldAuthLimiter:             newWindowLimiter(120, time.Minute),
		coldAuthCleanLimiter:        newWindowLimiter(3000, time.Minute),
		coldAuthSem:                 make(chan struct{}, 32),
	}
	server.pickupExecution = startAdaptiveLimiter(dbStats, server.shutdown, waiters)
	return server, nil
}

func loadAdminSPA(webRoot string) (*adminSPA, error) {
	webRoot = strings.TrimSpace(webRoot)
	if webRoot == "" {
		return nil, nil
	}

	root := os.DirFS(webRoot)
	index, err := fs.ReadFile(root, "index.html")
	if err != nil {
		return nil, fmt.Errorf("读取 Vue 管理端首页 %q: %w", webRoot, err)
	}
	if len(index) == 0 {
		return nil, fmt.Errorf("Vue 管理端首页 %q 为空", webRoot)
	}
	assetInfo, err := fs.Stat(root, "assets")
	if err != nil {
		return nil, fmt.Errorf("读取 Vue 管理端资源目录 %q: %w", webRoot, err)
	}
	if !assetInfo.IsDir() {
		return nil, fmt.Errorf("Vue 管理端资源路径 %q 不是目录", webRoot)
	}
	assets, err := fs.Sub(root, "assets")
	if err != nil {
		return nil, fmt.Errorf("打开 Vue 管理端资源目录 %q: %w", webRoot, err)
	}
	return &adminSPA{
		index:        index,
		preloads:     adminRoutePreloads(root),
		assets:       assets,
		assetHandler: http.FileServer(http.FS(assets)),
	}, nil
}

func (s *Server) Router() (*gin.Engine, error) {
	if err := s.initCommunityGuard(); err != nil {
		return nil, fmt.Errorf("服务完整性校验失败: %w", err)
	}
	gin.SetMode(s.cfg.GinMode)
	router := gin.New()
	if err := router.SetTrustedProxies(s.cfg.TrustedProxies); err != nil {
		return nil, fmt.Errorf("配置受信代理: %w", err)
	}
	// Health probes must remain available while the community asset guard is
	// being repaired; register before the guarded middleware chain.
	router.GET("/healthz", s.health)
	router.Use(s.requestContext(), s.securityHeaders(), s.communityMiddleware(), s.recovery(), s.pickupAdmission())

	router.GET("/metrics", s.publicRateLimit("metrics"), s.metrics)
	router.GET("/api/v1/status", s.publicRateLimit("status"), s.publicServiceStatus)
	for _, path := range []string{"/status", "/status/status.js", "/status/changelog.xml"} {
		router.GET(path, s.publicStatusAsset)
	}
	router.GET("/api/v1/pool/quota", s.publicRateLimit("pool_quota"), s.credentialRotationReadGuard(), s.poolAuth(), s.poolQuota)
	router.POST("/api/v1/pool/sandbox/simulate", s.publicRateLimit("pool_sandbox"), s.credentialRotationReadGuard(), s.poolAuth(), s.poolSandboxSimulate)
	rootRedirect := func(c *gin.Context) { c.Redirect(http.StatusFound, "/docs/") }
	router.GET("/", rootRedirect)
	router.HEAD("/", rootRedirect)
	router.GET("/docs", func(c *gin.Context) { c.Redirect(http.StatusPermanentRedirect, "/docs/") })
	router.HEAD("/docs", func(c *gin.Context) { c.Redirect(http.StatusPermanentRedirect, "/docs/") })
	router.GET("/docs/", s.publicDocs)
	router.HEAD("/docs/", s.publicDocs)

	publicCredentialGuard := s.credentialRotationReadGuard()
	router.GET("/api/v1/otp", s.publicRateLimit("otp"), publicCredentialGuard, s.otpHistory)
	router.GET("/api/v1/inbox", s.publicRateLimit("inbox"), publicCredentialGuard, s.publicInboxMessages)
	router.GET("/inbox/view", s.publicRateLimit("inbox"), publicCredentialGuard, s.publicInboxViewPage)
	router.HEAD("/inbox/view", s.publicRateLimit("inbox"), publicCredentialGuard, s.publicInboxViewPage)
	router.GET("/inbox/view.js", s.publicRateLimit("inbox"), s.publicInboxViewScript)
	router.HEAD("/inbox/view.js", s.publicRateLimit("inbox"), s.publicInboxViewScript)
	s.registerPublicWebmailAssets(router)
	s.registerBrandAssetRoutes(router)
	s.registerPoolRoutes(router.Group("/api/v1/pool"))
	legacyAPI := router.Group("/api/v1")
	legacyAPI.GET("/mail/latest", s.publicRateLimit("latest_mail"), publicCredentialGuard, s.apiKeyAuth(), s.latestMail)
	recentAuth := s.apiKeyQueryAuth()
	legacyAPI.GET("/mail/recent", s.publicRateLimit("recent_mail"), publicCredentialGuard, recentAuth, s.recentMail)
	legacyAPI.GET("/mail/recent/", s.publicRateLimit("recent_mail"), publicCredentialGuard, recentAuth, s.recentMail)
	externalAuth := s.oauthTokenAuth()
	legacyAPI.POST("/aliases", publicCredentialGuard, externalAuth, s.createExternalAlias)
	legacyAPI.POST("/aliases/", publicCredentialGuard, externalAuth, s.createExternalAlias)
	router.POST("/oauth2/v2.0/token", s.publicRateLimit("oauth_token"), publicCredentialGuard, s.issueIMAPAccessToken)

	adminAPI := router.Group(s.cfg.AdminPath + "/api/v1")
	s.registerAdminAPIRoutes(adminAPI)
	s.registerAdminEvents(adminAPI)
	if s.cfg.EnableLegacyAdminAPICompat && adminAPI.BasePath() != legacyAdminAPIBasePath {
		legacyAdminAPI := router.Group(legacyAdminAPIBasePath)
		s.registerAdminAPIRoutes(legacyAdminAPI)
		s.registerAdminEvents(legacyAdminAPI)
	}

	if s.adminSPA != nil {
		s.registerAdminSPA(router)
	}

	router.NoRoute(s.notFound)
	return router, nil
}

func (s *Server) registerAdminSPA(router *gin.Engine) {
	redirect := func(c *gin.Context) {
		c.Redirect(http.StatusPermanentRedirect, s.cfg.AdminPath+"/")
	}
	router.GET(s.cfg.AdminPath, redirect)
	router.HEAD(s.cfg.AdminPath, redirect)
	router.GET(s.cfg.AdminPath+"/", s.serveAdminIndex)
	router.HEAD(s.cfg.AdminPath+"/", s.serveAdminIndex)
	router.GET(s.cfg.AdminPath+"/assets", s.pageNotFound)
	router.HEAD(s.cfg.AdminPath+"/assets", s.pageNotFound)
	router.GET(s.cfg.AdminPath+"/assets/*filepath", s.serveAdminAsset)
	router.HEAD(s.cfg.AdminPath+"/assets/*filepath", s.serveAdminAsset)
}

func (s *Server) serveAdminIndex(c *gin.Context) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Cache-Control", "no-store, private, no-transform")
	c.Header("CDN-Cache-Control", "no-store")
	c.Writer.Header().Add("Vary", "Cookie")
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	baseElement := `<base href="` + s.cfg.AdminPath + `/">`
	index := strings.Replace(string(s.adminSPA.index), `<base href="./">`, baseElement, 1)
	if hints := s.adminSPA.preloads[adminViewForPathAndQuery(strings.TrimPrefix(c.Request.URL.Path, s.cfg.AdminPath), c.Request.URL.Query())]; hints != "" {
		index = strings.Replace(index, "</head>", hints+"</head>", 1)
	}
	if bootstrap := s.adminSessionBootstrap(c); bootstrap != "" {
		index = strings.Replace(index, "</head>", bootstrap+"</head>", 1)
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(index))
}

func (s *Server) serveAdminAsset(c *gin.Context) {
	name := strings.TrimPrefix(c.Param("filepath"), "/")
	if name == "" || !fs.ValidPath(name) {
		s.pageNotFound(c)
		return
	}
	// Liquid Glass lens maps are generated on demand (see lens_map.go);
	// they are a pure function of the lens geometry in the file name.
	if strings.HasPrefix(name, "lens/") {
		s.serveLensMap(c, strings.TrimPrefix(name, "lens/"))
		return
	}
	info, err := fs.Stat(s.adminSPA.assets, name)
	if err != nil || !info.Mode().IsRegular() {
		s.pageNotFound(c)
		return
	}
	c.Writer.Header().Del("Pragma")
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	http.StripPrefix(s.cfg.AdminPath+"/assets", s.adminSPA.assetHandler).ServeHTTP(c.Writer, c.Request)
}

func (s *Server) notFound(c *gin.Context) {
	requestPath := c.Request.URL.Path
	if pathWithin(requestPath, "/api") || pathWithin(requestPath, "/oauth2") ||
		pathWithin(requestPath, s.cfg.AdminPath+"/api") ||
		pathWithin(requestPath, legacyAdminAPIBasePath) {
		c.Header("Cache-Control", "no-store")
		s.writeAPIError(c, http.StatusNotFound, "NOT_FOUND", "接口不存在")
		return
	}
	if s.adminSPA != nil &&
		(c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) &&
		strings.HasPrefix(requestPath, s.cfg.AdminPath+"/") &&
		!pathWithin(requestPath, s.cfg.AdminPath+"/assets") {
		s.serveAdminIndex(c)
		return
	}
	s.pageNotFound(c)
}

func (s *Server) publicDocs(c *gin.Context) {
	content, err := publicDocsAssets.ReadFile("docs.html")
	if err != nil {
		s.writeAPIError(c, http.StatusInternalServerError, "DOCS_UNAVAILABLE", "文档暂不可用")
		return
	}
	c.Header("Cache-Control", "public, max-age=300")
	c.Header("Content-Type", "text/html; charset=utf-8")
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", content)
}

func pathWithin(requestPath, prefix string) bool {
	return requestPath == prefix || strings.HasPrefix(requestPath, prefix+"/")
}

func (s *Server) redactedRequestPath(requestPath string) string {
	if s != nil && s.cfg.AdminPath != "" && pathWithin(requestPath, s.cfg.AdminPath) {
		return "/<admin-prefix>/admin" + strings.TrimPrefix(requestPath, s.cfg.AdminPath)
	}
	if pathWithin(requestPath, legacyAdminAPIBasePath) {
		return "/<legacy-admin-api>" + strings.TrimPrefix(requestPath, legacyAdminAPIBasePath)
	}
	return requestPath
}

func (s *Server) pageNotFound(c *gin.Context) {
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusNotFound)
		return
	}
	c.String(http.StatusNotFound, "页面不存在")
}

func (s *Server) health(c *gin.Context) {
	ctx := c.Request.Context()
	if err := s.store.PingContext(ctx); err != nil {
		s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "数据库不可用")
		return
	}
	if s.ready != nil && !s.ready() {
		s.writeAPIError(c, http.StatusServiceUnavailable, "SERVICE_STARTING", "服务尚未就绪")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
