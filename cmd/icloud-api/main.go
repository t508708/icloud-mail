package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applog"
	"icloud-api/internal/autocreate"
	"icloud-api/internal/config"
	"icloud-api/internal/deviceruntime"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/httpserver"
	mailfetch "icloud-api/internal/mail"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/publicimap"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
	"icloud-api/internal/systemupdate"
	"icloud-api/internal/webhook"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = run()
	case len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "version"):
		fmt.Println(systemupdate.Version)
	case len(os.Args) == 2 && os.Args[1] == "keygen":
		err = printKey()
	case len(os.Args) == 2 && os.Args[1] == "verify-startup":
		err = runStartupVerification()
	case len(os.Args) == 3 && os.Args[1] == "admin" && os.Args[2] == "reset":
		err = runAdminReset()
	case len(os.Args) == 4 && os.Args[1] == "native" && os.Args[2] == "reset-imap-denial":
		err = runNativeResetIMAPDenial(os.Args[3])
	case len(os.Args) >= 3 && os.Args[1] == "native" && os.Args[2] == "probe-hme-channels":
		err = runNativeProbeHMEChannels(os.Args[3:])
	case len(os.Args) >= 3 && os.Args[1] == "maintenance" && os.Args[2] == "compact-latest-messages":
		err = runCompactLatestMessages(os.Args[3:])
	default:
		err = fmt.Errorf("未知命令；可用命令：--version、version、keygen、verify-startup、admin reset、native reset-imap-denial <account-id>、native probe-hme-channels --account-id <id> [--mode readonly|single-create]、maintenance compact-latest-messages")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// consoleLogLevel maps ICLOUD_API_LOG_LEVEL to a slog level. Unknown values
// fall back to INFO; config.Load already rejects them at startup.
func consoleLogLevel(name string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// runtimeLoggers returns the application logger and the lifecycle logger. Both
// write structured JSON to stdout, the deployment log of record, at the
// configured level (INFO by default, so security and operations warnings such
// as key generation, permission and rate-limit warnings are not lost). The
// in-memory ring behind the administrator UI always receives every record.
func runtimeLoggers(out io.Writer, ring *applog.Handler, level slog.Level) (*slog.Logger, *slog.Logger) {
	newLogger := func(console slog.Level) *slog.Logger {
		handler := slog.NewJSONHandler(out, &slog.HandlerOptions{Level: console})
		return slog.New(applog.Tee(applog.WrapRedactingHandler(handler), ring))
	}
	// Start-up and shutdown lines stay visible at every level, as before.
	return newLogger(level), newLogger(min(level, slog.LevelInfo))
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("读取配置: %w", err)
	}
	if cfg.DeviceRuntimeMode == "worker" {
		return deviceruntime.Run(cfg)
	}
	applicationLogs := applog.New(2000)
	logger, lifecycle := runtimeLoggers(os.Stdout, applicationLogs, consoleLogLevel(cfg.LogLevel))
	slog.SetDefault(logger)
	if _, permErr := config.EnforceSecretFilePermissions(cfg, false, logger); permErr != nil {
		return fmt.Errorf("密钥文件权限校验失败: %w", permErr)
	}
	config.LogSecurityConfigWarnings(cfg, logger)
	if summary := netproxy.DefaultEgressSummary(netproxy.DefaultEgress()); summary != "" {
		lifecycle.Info("已启用全局默认 Apple 兜底代理（单账号独立代理优先）", "default_proxy", summary)
	}
	if cfg.CNIMAPDirect {
		lifecycle.Info("已启用国区 *.icloud.com.cn IMAP 直连分流（单账号独立代理仍优先）", "cn_imap_direct", true)
	}
	adminPath, adminPathCreated, err := secure.LoadOrCreateAdminPath(cfg.AdminPathFile, cfg.AdminPath)
	if err != nil {
		return fmt.Errorf("初始化管理路径: %w", err)
	}
	cfg.AdminPath = adminPath
	if adminPathCreated {
		logger.Warn("已生成随机管理路径，请通过 keys 卷中的 admin-path 文件读取")
	}

	db, cipher, keyCreated, err := openInitializedStore(context.Background(), cfg)
	if err != nil {
		return err
	}
	db.SetSlowQueryLogger(cfg.DBSlowQueryMS, logger)
	db.SetDefaultMatureCreationPolicy(cfg.CreationMaturePolicy)
	db.SetCreationCanaryPolicies(cfg.CreationCanaryPolicies)
	closeDBOnReturn := true
	defer func() {
		if closeDBOnReturn {
			_ = db.Close()
		}
	}()
	if keyCreated {
		logger.Warn("已生成本机主密钥文件，请与数据库一起安全备份", "path", cfg.MasterKeyFile)
	}
	if err := bootstrapAdmin(context.Background(), db, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		return err
	}
	if storedDefaultProxy, proxyLoadErr := db.GetSystemDefaultProxyConfig(context.Background()); proxyLoadErr != nil {
		logger.Warn("启动加载后台默认兜底代理失败，将继续使用环境变量基线", "error", proxyLoadErr)
	} else if storedDefaultProxy.Enabled && storedDefaultProxy.EndpointCiphertext != "" {
		endpoint, epErr := cipher.DecryptSystemProxyValue("endpoint", storedDefaultProxy.EndpointCiphertext)
		var upstream string
		var upErr error
		if epErr == nil && storedDefaultProxy.UpstreamCiphertext != "" {
			upstream, upErr = cipher.DecryptSystemProxyValue("upstream", storedDefaultProxy.UpstreamCiphertext)
		}
		if epErr != nil || upErr != nil {
			logger.Warn("解密后台默认兜底代理失败，将继续使用环境变量基线")
		} else if parsedDefault, parseErr := netproxy.ParseDefaultEgress(endpoint, upstream, netproxy.DefaultPolicy()); parseErr != nil {
			logger.Warn("校验后台默认兜底代理失败，将继续使用环境变量基线", "error", parseErr)
		} else {
			netproxy.SetAdminDefaultEgress(parsedDefault)
			lifecycle.Info("已从数据库加载并启用全局默认兜底代理", "default_proxy", netproxy.DefaultEgressSummary(parsedDefault))
		}
	}
	if cfg.AdminPassword != "" {
		matches, err := configuredAdminMatches(context.Background(), db, cfg.AdminUsername, cfg.AdminPassword)
		if err != nil {
			logger.Warn("检查管理员环境变量失败，将继续启动", "error", err)
		} else if !matches {
			logger.Warn(
				"环境变量中的管理员凭据与持久化数据库不一致；修改 .env 不会覆盖已有管理员",
				"configured_username", cfg.AdminUsername,
				"recovery_command", "docker compose run --rm --no-deps icloud-api admin reset",
			)
		}
	}
	cfg.AdminPassword = ""

	fetcher := mailfetch.NewFetcher()
	defer fetcher.Close()
	fetcher.ProxyAccountDecrypt = cipher.DecryptAccountProxyValue
	fetcher.ProxyDecrypt = cipher.Decrypt
	fetcher.IMAPTimeout = cfg.IMAPTimeout
	fetcher.MaxMessageBytes = int(cfg.MaxMessageBytes)
	fetcher.MaxBodyBytes = int(cfg.MaxBodyBytes)
	fetcher.AllowWeakRecipientHeaders = cfg.AllowWeakRecipientHeaders
	fetcher.CNIMAPDirect = cfg.CNIMAPDirect
	fetcher.ArchiveTempDir = db.MailArchiveTempDir()
	fetcher.MaxIncrementalCandidates = 128

	signalContext, stopSignal := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignal()
	requestContext, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	workerContext, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()
	syncInterval := cfg.PollInterval
	if cfg.IMAPIdleEnabled {
		syncInterval = cfg.IMAPFallbackInterval
	}
	manager := syncer.New(db, cipher, fetcher, logger, syncInterval, cfg.SyncConcurrency)
	manager.DecryptAccountPassword = cipher.DecryptAccountPassword
	manager.DecryptReceiverPassword = cipher.DecryptReceiverPassword
	manager.SetSyncTimeout(cfg.SyncTimeout)
	// HTTP admission already limits each alias to one on-demand read every two
	// seconds. Keep the shared Apple mailbox cadence aligned with that window:
	// a longer account-level delay makes a just-arrived OTP wait in the server
	// until downstream jobs time out.
	manager.SetMinimumFetchInterval(2 * time.Second)
	manager.SetOnDemandOnly(cfg.MailOnDemandOnly)
	watchMailbox := manager.WrapMailboxWatch(fetcher.WatchMailbox)
	mailboxEvents := syncer.NewMailboxEvents(db, cipher, watchMailbox, func(ctx context.Context, accountID int64) error {
		for batch := 0; batch < 128; batch++ {
			err := manager.SyncAccountFromNotification(ctx, accountID)
			if !errors.Is(err, syncer.ErrSyncPending) {
				return err
			}
		}
		logger.Warn("通知同步达到续批上限，等待后续周期", "account_id", accountID, "operation", "continue_batch_limit")
		return syncer.ErrSyncDeferred
	}, logger)
	mailboxEvents.DecryptAccountPassword = cipher.DecryptAccountPassword
	mailboxEvents.DecryptReceiverPassword = cipher.DecryptReceiverPassword
	mailboxEvents.SetNativeMailFallback(manager.NativeMailFallback)
	mailboxEvents.SetConnectionEvictor(manager.EvictAccountConnection)
	appleClient, err := apple.NewClient(apple.Config{})
	if err != nil {
		return fmt.Errorf("初始化 Apple 客户端: %w", err)
	}
	hmeService, err := hmesync.New(db, cipher, appleClient, manager, hmesync.WithTrustedDeviceCodeContext(trustedDeviceVerificationContext))
	if err != nil {
		return fmt.Errorf("初始化隐私邮箱同步服务: %w", err)
	}
	defer hmeService.Close()
	// Prepare Webmail sessions outside syncSlots and WithAccountIMAPSlot so
	// auto-login polling cannot deadlock with SeenWorker or starve IMAP slots.
	manager.SetWebMailSessionPreparer(func(ctx context.Context, accountID int64) error {
		return hmeService.EnsureHMEConnection(ctx, accountID, domain.HMEIntentWebmail)
	})
	manager.SetWebMailFetcher(func(ctx context.Context, account domain.Account, alias domain.Alias, known []domain.Alias) (domain.MailboxSyncResult, error) {
		remote, err := hmeService.ReadAliasWebMailLocked(ctx, account, alias)
		if err != nil {
			return domain.MailboxSyncResult{}, err
		}
		return fetcher.ArchiveWebMail(ctx, account, alias, known, remote)
	})
	manager.SetSharedWebMailFetcher(func(ctx context.Context, receiver domain.MailReceiver, owner domain.Account, aliases []domain.Alias, previous *domain.IMAPSyncState) (mailfetch.SharedReceiverBatch, error) {
		remote, err := hmeService.ReadSharedReceiverWebMailLocked(ctx, receiver, owner)
		if err != nil {
			return mailfetch.SharedReceiverBatch{}, err
		}
		return fetcher.ArchiveSharedWebMail(ctx, receiver, aliases, previous, remote)
	})
	manager.SetAccountWebMailFetcher(func(ctx context.Context, account domain.Account, aliases []domain.Alias) (domain.MailboxSyncResult, error) {
		remote, err := hmeService.ReadAccountWebMailLocked(ctx, account)
		if err != nil {
			return domain.MailboxSyncResult{}, err
		}
		return fetcher.ArchiveAccountWebMail(ctx, account, aliases, remote)
	})
	manager.SetForwardDrainWebMailFetcher(func(ctx context.Context, receiver domain.MailReceiver, account domain.Account, aliases []domain.Alias) (domain.MailboxSyncResult, error) {
		remote, err := hmeService.ReadReceiverAccountWebMailLocked(ctx, receiver, account)
		if err != nil {
			return domain.MailboxSyncResult{}, err
		}
		return fetcher.ArchiveAccountWebMail(ctx, account, aliases, remote)
	})
	autoManager, err := autocreate.New(
		db,
		func(ctx context.Context, accountID int64) (domain.Alias, error) {
			alias, createErr := hmeService.CreateAutoAlias(ctx, accountID)
			if errors.Is(createErr, store.ErrAliasLimit) {
				return domain.Alias{}, fmt.Errorf("%w: %w", autocreate.ErrCapacityReached, createErr)
			}
			return alias, createErr
		},
		logger,
		autocreate.WithChannelAvailability(hmeService.CreationChannelAvailability),
		autocreate.WithChannelRecovery(hmeService.DemandScheduledCreationRecovery),
		autocreate.WithCreationPolicyResolver(db.ResolveEffectiveCreationPolicy),
	)
	if err != nil {
		return fmt.Errorf("初始化隐私邮箱自动创建服务: %w", err)
	}
	if err := autoManager.UpgradeCadence(workerContext); err != nil {
		return fmt.Errorf("更新隐私邮箱定时创建频率: %w", err)
	}
	if cfg.CreationMaturePolicy != nil {
		mp := *cfg.CreationMaturePolicy
		lifecycle.Info(
			"已启用成熟健康号默认最佳隐私邮箱创建速率（新号<72h或触发风控/冷却自动回落保守 23/h）",
			"operation", "creation_mature_init",
			"profile", mp.ProfileName(),
			"spec", fmt.Sprintf("%d+%d@%ds", mp.AccountHourly, mp.WebHourly, int(mp.EffectiveMinInterval().Seconds())),
			"hourly_limit", mp.HourlyLimit(),
			"daily_limit", mp.EffectiveDailyLimit(),
		)
	} else {
		lifecycle.Info(
			"成熟健康号默认提速已关闭，未配置单号灰度的账号保持保守 23/h 创建速率",
			"operation", "creation_mature_init",
			"profile", "conservative",
			"raw_spec", cfg.CreationMatureSpecRaw,
		)
	}
	if len(cfg.CreationCanaryPolicies) > 0 {
		canaryIDs := make([]int64, 0, len(cfg.CreationCanaryPolicies))
		for id := range cfg.CreationCanaryPolicies {
			canaryIDs = append(canaryIDs, id)
		}
		sort.Slice(canaryIDs, func(i, j int) bool { return canaryIDs[i] < canaryIDs[j] })
		summary := make([]string, 0, len(canaryIDs))
		for _, id := range canaryIDs {
			p := cfg.CreationCanaryPolicies[id]
			summary = append(summary, fmt.Sprintf("%d:%d+%d@%ds", id, p.AccountHourly, p.WebHourly, int(p.EffectiveMinInterval().Seconds())))
		}
		lifecycle.Info(
			"已启用账号级隐私邮箱创建灰度覆盖策略（高于成熟默认档，未通过动态防封门禁仍自动回落保守 23/h）",
			"operation", "creation_canary_init",
			"canary_account_ids", canaryIDs,
			"canary_specs", strings.Join(summary, ","),
		)
	}
	if cfg.CreationMaturePolicy != nil || len(cfg.CreationCanaryPolicies) > 0 {
		if err := autoManager.RefreshEffectiveSchedules(workerContext); err != nil {
			logger.Warn("启动平滑刷新自动创建计划失败，将在下次调度时自动对齐", "error", err)
		}
	}
	seenWorker := syncer.NewSeenWorker(db, cipher, fetcher, manager, logger, time.Minute)
	seenWorker.DecryptAccountPassword = cipher.DecryptAccountPassword
	seenWorker.DecryptReceiverPassword = cipher.DecryptReceiverPassword
	seenWorker.SetOperationTimeout(seenOperationTimeout(cfg.IMAPTimeout))
	publicIMAPCertFile := cfg.PublicIMAPTLSCertFile
	publicIMAPKeyFile := cfg.PublicIMAPTLSKeyFile
	generatePublicIMAPCertificate := publicIMAPCertFile == "" && publicIMAPKeyFile == ""
	if generatePublicIMAPCertificate {
		keysDirectory := filepath.Dir(cfg.AdminPathFile)
		publicIMAPCertFile = filepath.Join(keysDirectory, "public-imap-cert.pem")
		publicIMAPKeyFile = filepath.Join(keysDirectory, "public-imap-key.pem")
	}
	publicIMAPCertificates, publicIMAPCertificateCreated, err := publicimap.NewCertificateReloader(
		publicIMAPCertFile,
		publicIMAPKeyFile,
		cfg.PublicIMAPServerName,
		generatePublicIMAPCertificate,
		logger,
	)
	if err != nil {
		return fmt.Errorf("初始化 IMAPS TLS: %w", err)
	}
	defer publicIMAPCertificates.Close()
	if publicIMAPCertificateCreated {
		logger.Warn("已生成持久化本地 IMAPS 证书，请在客户端信任 keys 卷中的 public-imap-cert.pem")
	}
	publicIMAPService, err := publicimap.NewService(db, cipher, publicIMAPCertificates.TLSConfig(), imapLogAdapter{logger: logger})
	if err != nil {
		return fmt.Errorf("初始化 IMAPS 服务: %w", err)
	}
	defer publicIMAPService.Close()
	web, err := httpserver.New(db, cipher, cfg, logger, func(accountID int64) error {
		return manager.QueueAccountSync(netproxy.WithoutManualEgress(workerContext), accountID)
	})
	if err != nil {
		return fmt.Errorf("初始化 HTTP 服务: %w", err)
	}
	web.SetManualSync(func(id int64) error {
		return manager.QueueAccountSync(netproxy.WithManualEgress(workerContext), id)
	})
	web.SetAccountLocker(manager.WithAccountLock)
	web.SetSelfHealProbe(func(ctx context.Context, accountID int64) error {
		err := manager.SyncAccountWithTimeout(ctx, accountID)
		if errors.Is(err, syncer.ErrSyncPending) {
			return nil
		}
		return err
	})
	webhookDispatcher := webhook.NewDispatcher(db, webhook.Config{
		Logger:              logger,
		DecryptClientSecret: cipher.DecryptWebhookSecret,
		DecryptSecret:       cipher.Decrypt,
	})
	webhookDispatcher.Start(workerContext)
	defer webhookDispatcher.Stop()
	web.SetWebhookDispatcher(webhookDispatcher)
	web.SetApplicationLogSource(applicationLogs)
	web.SetSyncProgressProvider(manager.AccountProgress)
	web.SetMailSyncObserver(mailSyncObserverAdapter{fetcher: fetcher, manager: manager})
	if cfg.IMAPIdleEnabled && !cfg.MailOnDemandOnly {
		web.SetMailboxWatchHealth(mailboxEvents.Healthy)
	}
	if cfg.MailOnDemandOnly {
		web.SetAliasDemandSync(manager.SyncAliasOnDemand)
		publicIMAPService.SetAliasDemandSync(manager.SyncAliasOnDemand)
	}
	var activeReceiver *syncer.ActiveReceiver
	publicIMAPService.SetMailboxChanges(db.MailboxChanges)
	web.SetMailboxChanges(db.MailboxChanges)
	if cfg.MailOnDemandOnly && cfg.IMAPIdleEnabled {
		activeReceiver = syncer.NewActiveReceiver(workerContext, manager, watchMailbox)
		defer activeReceiver.Close()
		manager.SetAccountEvictionHook(activeReceiver.CancelAccount)
		web.SetMailboxWatchHealth(activeReceiver.Healthy)
		web.SetAccountArmer(activeReceiver.ArmAccount)
		web.SetAccountPrewarmer(activeReceiver.PrewarmAccount)
		web.SetSharedMailboxReceiver(activeReceiver.SyncAlias)
		publicIMAPService.SetAliasDemandSync(activeReceiver.SyncAlias)
		combinedMailboxChanges := combineMailboxChanges(workerContext, db.MailboxChanges, activeReceiver.MailboxChanges)
		web.SetMailboxChanges(combinedMailboxChanges)
		publicIMAPService.SetMailboxChanges(combinedMailboxChanges)
	}
	if cfg.MailOnDemandOnly {
		logger.Info("邮件收取使用按需模式", "operation", "mail_demand_mode", "periodic_fetch", false,
			"active_account_receiver", activeReceiver != nil)
	}
	web.SetHMESyncService(hmeService)
	familyService := applefamily.New(db, cipher, cfg,
		applefamily.NewRemoteAnisetteHeaders(cfg.AnisetteServers, cfg.NativeTimeout))
	defer familyService.Close()
	fetcher.SetNativeAuthProvider(familyService)
	mailEgressGuard := newMailEgressGuard(db, familyService, fetcher.EvictAllIdleConnections)
	fetcher.SetEgressGuard(mailEgressGuard)
	fetcher.SetEgressBreakerStateFunc(familyService.EgressBreakerRouteState)
	seenWorker.SetEgressGuard(mailEgressGuard)
	hmeService.SetAntiBanGuard(familyService)
	manager.SetAccountLockGuard(familyService)
	mailboxEvents.SetAccountLockManager(manager)
	familyService.SetAccountLockedHook(func(id int64) {
		manager.EvictLockedAccount(id)
		hmeService.EvictLockedAccount(id)
	})
	if err := familyService.ReconcileLockedAccounts(workerContext); err != nil {
		logger.Warn("locked account reconciliation failed", "error", err)
	}
	familyService.SetAccountRiskWake(hmeService.NotifyAutomaticLogin)
	autoManager.SetEgressRouteResolver(hmeService.BackgroundEgressRoute)
	autoManager.SetCreationGuard(func(ctx context.Context, accountID int64) error {
		if familyService.IsPanicStopActive(ctx) {
			return applefamily.ErrAntiBanPanicStop
		}
		state, stateErr := db.GetAccountSelfHealState(ctx, accountID)
		if stateErr != nil && !errors.Is(stateErr, store.ErrNotFound) {
			return fmt.Errorf("read account self-heal state: %w", stateErr)
		}
		if stateErr == nil {
			switch state {
			case "quarantined", "probing", "manual_required":
				return autocreate.ErrSelfHealIsolated
			}
		}
		account, err := db.GetAccount(ctx, accountID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				logger.Warn("自动创建防封守卫未找到账号，已拒绝本次创建", "account_id", accountID)
			}
			return fmt.Errorf("read account for creation guard: %w", err)
		}
		if err := familyService.CheckAntiBanGuard(ctx, account, true); err != nil {
			return err
		}
		if familyService.IsAccountEgressOpen(account) {
			return applefamily.ErrEgressOpen
		}
		return nil
	})
	autoManager.SetWarmupProvider(familyService)
	go familyService.RunProxyEgressProbeLoop(workerContext, 6*time.Hour)
	restoreBreakerCtx, restoreBreakerCancel := context.WithTimeout(workerContext, 10*time.Second)
	if restoredBreakers, restoreErr := familyService.RestoreEgressBreakerStates(restoreBreakerCtx); restoreErr != nil {
		logger.Warn("启动期恢复持久化出口熔断状态失败", "err", restoreErr)
	} else if restoredBreakers > 0 {
		logger.Info("已完成持久化出口熔断状态恢复", "restored_breakers", restoredBreakers)
	}
	restoreBreakerCancel()
	configureDeviceFirst(hmeService, familyService)
	if cfg.DeviceRuntimeMode != "remote" {
		if err := familyService.StartRuntime(workerContext); err != nil {
			return fmt.Errorf("启动 Apple 设备运行服务: %w", err)
		}
	} else {
		web.SetAccountRuntimeEvictor(func(ctx context.Context, accountID int64) error {
			return applefamily.EvictRemoteRuntimeAccount(ctx, cfg.DeviceRuntimeURL, cfg.DeviceRuntimeToken, accountID)
		})
	}
	web.SetAppleFamilyService(familyService)
	web.SetDefaultEgressEvictor(func(ctx context.Context) {
		appleClient.EvictAllTransports()
		fetcher.EvictAllIdleConnections()
		familyService.EvictDefaultEgressTransports(ctx)
	})
	if cfg.DeviceRuntimeMode != "remote" {
		migrateCtx, migrateCancel := context.WithTimeout(workerContext, 30*time.Second)
		migratedCount := familyService.MigrateLegacyTrustedDevices(migrateCtx)
		regionsFixed, demandsCleared, reconcileErr := db.ReconcileAuthoritativeAutoLoginState(migrateCtx)
		nativeRegionsFixed := familyService.ReconcileAuthoritativeRegions(migrateCtx)
		migrateCancel()
		if migratedCount > 0 {
			logger.Info("已完成历史虚拟受信任设备代次自愈迁移", "migrated_accounts", migratedCount)
		}
		if reconcileErr != nil {
			logger.Warn("启动期自动登录区域与需求自愈出现异常", "err", reconcileErr)
		} else if regionsFixed > 0 || nativeRegionsFixed > 0 || demandsCleared > 0 {
			logger.Info("已完成自动登录权威区域对齐与纯原生通道残留需求清理",
				"session_regions_fixed", regionsFixed,
				"native_regions_fixed", nativeRegionsFixed,
				"legacy_demands_cleared", demandsCleared)
		}
	}
	if err := web.StartAliasCreationJobs(workerContext); err != nil {
		return fmt.Errorf("初始化后台隐私邮箱创建任务: %w", err)
	}
	if err := web.StartAliasDeletionJobs(workerContext); err != nil {
		return fmt.Errorf("初始化后台隐私邮箱删除任务: %w", err)
	}
	if err := web.StartPoolAliasRetirementJobs(workerContext); err != nil {
		return fmt.Errorf("初始化邮箱池退休删除任务: %w", err)
	}
	web.SetAliasAutoCreationService(autoManager)
	web.SetSeenNotifier(seenWorker.Notify)
	web.SetReadinessChecker(publicIMAPService.Ready)
	router, err := web.Router()
	if err != nil {
		return err
	}
	var handler http.Handler = router
	if cfg.DeviceRuntimeMode == "remote" {
		handler, err = applefamily.NewRuntimeProxy(cfg.DeviceRuntimeURL, cfg.DeviceRuntimeToken, cfg.AdminPath, router)
		if err != nil {
			return err
		}
	}
	drainingRouter := newDrainingHandler(handler)
	httpService := &http.Server{
		Addr:              cfg.Addr,
		Handler:           drainingRouter,
		BaseContext:       func(net.Listener) context.Context { return requestContext },
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    64 << 10,
	}
	if err := publicIMAPService.Listen(cfg.PublicIMAPAddr); err != nil {
		return fmt.Errorf("启动 IMAPS 监听器: %w", err)
	}

	var background sync.WaitGroup
	background.Add(9)
	go func() { defer background.Done(); web.StartBatchJobWorker(workerContext) }()
	go func() {
		defer background.Done()
		<-workerContext.Done()
		fetcher.Close()
	}()
	if activeReceiver != nil {
		background.Add(1)
		go func() { defer background.Done(); <-workerContext.Done(); activeReceiver.Close() }()
	}
	if cfg.DeviceRuntimeMode != "remote" {
		background.Add(2)
		go func() {
			defer background.Done()
			hmeService.RunAccountSessionRenewal(workerContext, logger)
		}()
		go func() {
			defer background.Done()
			hmeService.RunAutomaticLogin(workerContext, logger)
		}()
	}
	if cfg.IMAPIdleEnabled && !cfg.MailOnDemandOnly {
		background.Add(1)
		go func() {
			defer background.Done()
			mailboxEvents.Run(workerContext)
		}()
	}
	go func() {
		defer background.Done()
		web.RunAliasCreationJobs()
	}()
	go func() {
		defer background.Done()
		web.RunPoolMaintenance(workerContext)
	}()
	go func() {
		defer background.Done()
		web.RunAliasDeletionJobs()
	}()
	go func() {
		defer background.Done()
		web.RunPoolAliasRetirementJobs()
	}()
	go func() {
		defer background.Done()
		manager.Run(workerContext)
	}()
	go func() {
		defer background.Done()
		seenWorker.Run(workerContext)
	}()
	go func() {
		defer background.Done()
		autoManager.Run(workerContext)
	}()
	backgroundDone := make(chan struct{})
	go func() {
		background.Wait()
		close(backgroundDone)
	}()

	type serverResult struct {
		name string
		err  error
	}
	serverErrors := make(chan serverResult, 2)
	go func() {
		serverErrors <- serverResult{name: "HTTP", err: httpService.ListenAndServe()}
	}()
	go func() {
		serverErrors <- serverResult{name: "IMAPS", err: publicIMAPService.Serve()}
	}()
	lifecycle.Info(
		"服务已启动",
		"http_address", cfg.Addr,
		"imaps_address", publicIMAPService.Address(),
		"admin", "http://"+cfg.Addr+"/<admin-prefix>/admin/",
	)

	var serveErr error
	select {
	case result := <-serverErrors:
		if result.err != nil && !errors.Is(result.err, http.ErrServerClosed) && !errors.Is(result.err, net.ErrClosed) {
			serveErr = fmt.Errorf("%s 服务异常退出: %w", result.name, result.err)
		} else {
			serveErr = fmt.Errorf("%s 服务意外停止", result.name)
		}
	case <-signalContext.Done():
	}
	shutdownContext, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	web.BeginShutdown()
	requestDone := drainingRouter.Stop()
	publicIMAPCloseErr := publicIMAPService.Close()
	stopSignal()
	shutdownErr := shutdownHTTPAndWaitForBackground(
		shutdownContext,
		httpService,
		requestDone,
		backgroundDone,
		cancelRequests,
		func() {
			manager.BeginShutdown()
			cancelWorkers()
		},
	)
	if !channelsClosed(requestDone, backgroundDone) {
		// Do not close the shared database while an owner is still running. The
		// process will exit on the returned error; if it remains alive, close the
		// handle after both owners release it.
		closeDBOnReturn = false
		go func() {
			<-requestDone
			<-backgroundDone
			_ = db.Close()
		}()
	}
	if err := errors.Join(serveErr, publicIMAPCloseErr, shutdownErr); err != nil {
		return err
	}
	lifecycle.Info("服务已关闭")
	return nil
}

type imapLogAdapter struct {
	logger *slog.Logger
}

type mailSyncObserverAdapter struct {
	fetcher *mailfetch.Fetcher
	manager *syncer.Manager
}

func (a mailSyncObserverAdapter) ConnectionMetrics() mailfetch.ConnectionMetrics {
	return a.fetcher.ConnectionMetrics()
}

func (a mailSyncObserverAdapter) EvictAccountConnection(accountID int64) {
	a.manager.EvictAccountConnection(accountID)
}

func (a mailSyncObserverAdapter) EvictAccountConnectionWithReceivers(accountID int64, receiverIDs []int64) {
	a.manager.EvictAccountConnectionWithReceivers(accountID, receiverIDs)
}

func (adapter imapLogAdapter) Printf(format string, arguments ...any) {
	if adapter.logger != nil {
		adapter.logger.Warn("IMAPS 协议错误", "error", fmt.Sprintf(format, arguments...))
	}
}

func seenOperationTimeout(imapTimeout time.Duration) time.Duration {
	const (
		minimum = 2 * time.Minute
		maximum = 5 * time.Minute
		stages  = 6
		grace   = 10 * time.Second
	)
	if imapTimeout <= (minimum-grace)/stages {
		return minimum
	}
	if imapTimeout >= (maximum-grace)/stages {
		return maximum
	}
	return stages*imapTimeout + grace
}

type httpShutdowner interface {
	Shutdown(context.Context) error
	Close() error
}

func shutdownHTTPAndWaitForBackground(
	ctx context.Context,
	service httpShutdowner,
	requestDone <-chan struct{},
	backgroundDone <-chan struct{},
	cancelRequests context.CancelFunc,
	stopBackground ...context.CancelFunc,
) error {
	drainContext := ctx
	if len(stopBackground) > 0 {
		// Reserve a final window for workers after requests release their dependencies.
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			finishWindow := min(5*time.Second, remaining/5)
			var cancelDrain context.CancelFunc
			drainContext, cancelDrain = context.WithDeadline(ctx, deadline.Add(-finishWindow))
			defer cancelDrain()
		}
	}
	var shutdownErr error
	forcedClose := false
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- service.Shutdown(drainContext)
	}()
	select {
	case err := <-shutdownDone:
		if err != nil {
			shutdownErr = fmt.Errorf("关闭 HTTP 服务: %w", err)
		}
	case <-drainContext.Done():
		shutdownErr = fmt.Errorf("关闭 HTTP 服务: %w", drainContext.Err())
		forcedClose = true
		if cancelRequests != nil {
			cancelRequests()
		}
		if closeErr := service.Close(); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("强制关闭 HTTP 服务: %w", closeErr))
		}
	}
	if shutdownErr != nil && !forcedClose {
		// Shutdown may have returned a non-context error before the deadline;
		// close active connections before waiting for the ownership markers.
		if cancelRequests != nil {
			cancelRequests()
		}
		if closeErr := service.Close(); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
			shutdownErr = errors.Join(shutdownErr, fmt.Errorf("强制关闭 HTTP 服务: %w", closeErr))
		}
	}
	requestErr := waitForOwnedTasks(drainContext, "HTTP 请求", requestDone)
	if cancelRequests != nil {
		cancelRequests()
	}
	for _, stop := range stopBackground {
		if stop != nil {
			stop()
		}
	}
	return errors.Join(
		shutdownErr,
		requestErr,
		waitForOwnedTasks(ctx, "HTTP 请求", requestDone),
		waitForOwnedTasks(ctx, "后台任务", backgroundDone),
	)
}

func waitForOwnedTasks(ctx context.Context, name string, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	return fmt.Errorf("等待%s结束: %w", name, ctx.Err())
}

func channelsClosed(channels ...<-chan struct{}) bool {
	for _, channel := range channels {
		select {
		case <-channel:
		default:
			return false
		}
	}
	return true
}

type drainingHandler struct {
	handler http.Handler

	mu        sync.Mutex
	accepting bool
	active    int
	done      chan struct{}
}

func newDrainingHandler(handler http.Handler) *drainingHandler {
	return &drainingHandler{
		handler:   handler,
		accepting: true,
		done:      make(chan struct{}),
	}
}

func (h *drainingHandler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	h.mu.Lock()
	if !h.accepting {
		h.mu.Unlock()
		response.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	h.active++
	h.mu.Unlock()

	defer h.finishRequest()
	h.handler.ServeHTTP(response, request)
}

func (h *drainingHandler) Stop() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.accepting {
		h.accepting = false
		if h.active == 0 {
			close(h.done)
		}
	}
	return h.done
}

func (h *drainingHandler) finishRequest() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.active--
	if !h.accepting && h.active == 0 {
		close(h.done)
	}
}

type startupStore interface {
	VerifyMasterKeyWithValidator(
		context.Context,
		[]byte,
		store.MasterKeyCipherValidator,
	) error
}

type mailEgressAccountReader interface {
	GetAccount(context.Context, int64) (domain.Account, error)
}

type mailEgressAntiBanChecker interface {
	IsPanicStopActive(context.Context) bool
	CheckAntiBanGuard(context.Context, domain.Account, bool) error
}

func newMailEgressGuard(
	accounts mailEgressAccountReader,
	antiBan mailEgressAntiBanChecker,
	evictIdle func(),
) func(context.Context, int64) error {
	return func(ctx context.Context, accountID int64) error {
		if antiBan != nil && antiBan.IsPanicStopActive(ctx) {
			if evictIdle != nil {
				evictIdle()
			}
			return applefamily.ErrAntiBanPanicStop
		}
		if accountID < 1 || accounts == nil || antiBan == nil {
			return nil
		}
		account, err := accounts.GetAccount(ctx, accountID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return fmt.Errorf("read account for mail egress guard: %w", err)
		}
		if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeCustom {
			return nil
		}
		if err := antiBan.CheckAntiBanGuard(ctx, account, false); err != nil {
			return err
		}
		return nil
	}
}
