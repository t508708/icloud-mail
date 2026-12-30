package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

func (s *Store) archiveMaintenanceGateChan() chan struct{} {
	s.archiveMaintenanceInit.Do(func() {
		if s.archiveMaintenanceGate == nil {
			s.archiveMaintenanceGate = make(chan struct{}, 1)
		}
	})
	return s.archiveMaintenanceGate
}

func (s *Store) acquireArchiveMaintenanceLock(ctx context.Context) error {
	gate := s.archiveMaintenanceGateChan()
	select {
	case gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) tryArchiveMaintenanceLock() bool {
	gate := s.archiveMaintenanceGateChan()
	select {
	case gate <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Store) releaseArchiveMaintenanceLock() {
	select {
	case <-s.archiveMaintenanceGateChan():
	default:
	}
}

// GetDashboardSummary aggregates real-time operational health across accounts,
// aliases, mailbox pool, and disk archive storage.
func (s *Store) GetDashboardSummary(ctx context.Context, now, todayStart, recentSince time.Time) (DashboardSummary, error) {
	summary := DashboardSummary{
		AttentionAccounts: []AttentionAccount{},
		GeneratedAt:       now.UTC(),
	}

	// 1. Account statistics & attention radar
	rows, err := s.queryContext(ctx, `
		SELECT a.id, a.name, a.email, a.enabled, a.last_sync_status, a.last_sync_error,
		       a.last_synced_at, a.created_at,
 EXISTS(SELECT 1 FROM capability_sessions cs WHERE cs.account_id=a.id AND cs.status IN ('action_required','error','revoked','broken')
        AND (cs.capability IN ('gsa_native','native','device_aps','mail_receiver')
             OR (cs.capability='icloud_web' AND COALESCE(a.receive_mode,'')='webmail')
             OR (cs.capability='account_web' AND COALESCE(ns.status,'')<>'authenticated'))),
 COALESCE(ms.mailbox_type, 'icloud'),
		       COALESCE(a.receive_mode, ''),
		       a.receiver_id IS NOT NULL,
		       COALESCE(ws.authenticated, FALSE),
		       COALESCE(acs.authenticated, FALSE),
		       COALESCE(ns.status = 'authenticated', FALSE),
		       COALESCE(sch.enabled, FALSE),
		       COALESCE(px.enabled, FALSE),
		       EXISTS (
		           SELECT 1 FROM account_auto_login_states als
		           WHERE als.account_id = a.id AND als.status = 'needs_action'
		             AND (
		                 COALESCE(ns.status = 'authenticated', FALSE) = FALSE
		                 OR als.demanded_at IS NOT NULL
		                 OR (als.channel = 'icloud_web' AND COALESCE(a.receive_mode, '') = 'webmail')
		             )
		       )
		FROM accounts a
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		LEFT JOIN apple_web_sessions ws ON ws.account_id = a.id
		LEFT JOIN apple_account_sessions acs ON acs.account_id = a.id
		LEFT JOIN apple_native_sessions ns ON ns.account_id = a.id
		LEFT JOIN alias_creation_schedules sch ON sch.account_id = a.id
		LEFT JOIN account_proxy_configs px ON px.account_id = a.id
		ORDER BY a.id`)
	if err != nil {
		return summary, fmt.Errorf("dashboard account query: %w", err)
	}
	for rows.Next() {
		var id, createdAt int64
		var lastSynced sql.NullInt64
		var capabilityAbnormal bool
		var name, email, syncStatus, syncErr, mailboxType, receiveMode string
		var enabled, hasReceiver, webAuth, acctAuth, nativeAuth, autoCreate, proxyOn, autoLoginNeedsAction bool
		if scanErr := rows.Scan(&id, &name, &email, &enabled, &syncStatus, &syncErr, &lastSynced, &createdAt, &capabilityAbnormal, &mailboxType, &receiveMode, &hasReceiver, &webAuth, &acctAuth, &nativeAuth, &autoCreate, &proxyOn, &autoLoginNeedsAction); scanErr != nil {
			_ = rows.Close()
			return summary, scanErr
		}
		summary.Accounts.Total++
		if !enabled {
			summary.Accounts.Disabled++
			continue
		}
		summary.Accounts.Enabled++
		if proxyOn {
			summary.Accounts.ProxyEnabled++
		}
		if autoCreate {
			summary.Accounts.AutoCreateEnabled++
		}
		normReceive := domain.NormalizeReceiveMode(receiveMode)
		if !hasReceiver && (normReceive == domain.ReceiveModeNone || (normReceive == domain.ReceiveModeNative && nativeAuth)) {
			syncErr = ""
			syncStatus = domain.SyncStatusOK
		}
		// Sync staleness is intentionally not computed here: in on-demand
		// mode a quiet account is idle, not failing, so elapsed time since
		// the last sync must never raise attention or block the healthy
		// count (user ruling 2026-12-08). Only failure evidence below
		// (sync errors, auth pauses, capability action) counts.
		isICloud := domain.NormalizeMailboxType(mailboxType) == domain.MailboxTypeICloud
		if isICloud && (webAuth || nativeAuth) {
			summary.Accounts.AppleWebConnected++
		}
		if isICloud && (acctAuth || nativeAuth) {
			summary.Accounts.AppleAccountConnected++
		}
		if domain.IsIMAPAuthenticationFailure(syncErr) {
			summary.Accounts.IMAPAuthPaused++
			if len(summary.AttentionAccounts) < 12 {
				summary.AttentionAccounts = append(summary.AttentionAccounts, AttentionAccount{
					ID:     id,
					Name:   name,
					Email:  email,
					Reason: "imap_auth_paused",
					Detail: "IMAP 收件认证已暂停，请更新 Apple App 专用密码",
				})
			}
		} else {
			if (syncStatus == domain.SyncStatusOK || syncErr == "") && !capabilityAbnormal && !autoLoginNeedsAction {
				summary.Accounts.IMAPHealthy++
			}
			if syncErr != "" && len(summary.AttentionAccounts) < 12 {
				summary.AttentionAccounts = append(summary.AttentionAccounts, AttentionAccount{
					ID:     id,
					Name:   name,
					Email:  email,
					Reason: "sync_error",
					Detail: "收件同步存在异常：" + truncate(syncErr, 96),
				})
			} else if capabilityAbnormal && len(summary.AttentionAccounts) < 12 {
				summary.AttentionAccounts = append(summary.AttentionAccounts, AttentionAccount{ID: id, Name: name, Email: email, Reason: "capability_action_required", Detail: "账号能力异常或需人工介入，请打开账号连接详情"})
			} else if isICloud && autoLoginNeedsAction && len(summary.AttentionAccounts) < 12 {
				summary.AttentionAccounts = append(summary.AttentionAccounts, AttentionAccount{
					ID:     id,
					Name:   name,
					Email:  email,
					Reason: "auto_login_action",
					Detail: "自动保活连续受阻已暂停自动重登，请检查 Apple 凭据或接码服务",
				})
			} else if isICloud && !webAuth && !nativeAuth && len(summary.AttentionAccounts) < 12 {
				summary.AttentionAccounts = append(summary.AttentionAccounts, AttentionAccount{
					ID:     id,
					Name:   name,
					Email:  email,
					Reason: "apple_auth_required",
					Detail: "iCloud 目录与原生设备均未连接，请前往主号完成连接",
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return summary, fmt.Errorf("dashboard account rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return summary, fmt.Errorf("dashboard account close: %w", err)
	}

	// 2. Alias & creation metrics
	keepalive, err := s.WebKeepaliveSummary(ctx, now)
	if err != nil {
		return summary, fmt.Errorf("dashboard web keepalive: %w", err)
	}
	summary.Accounts.WebKeepaliveActive = keepalive.ActiveCount
	summary.Accounts.WebKeepaliveTotal = keepalive.TotalCount

	if err := s.queryRowContext(ctx, `
		WITH biz_mail AS (
			SELECT am.alias_id,
			       BOOL_OR(m.internal_date >= ? AND m.internal_date <= ?) AS has_mail_24h
			FROM alias_messages am
			JOIN archived_messages m ON m.id = am.message_id
			WHERE `+aliasBusinessMailSubjectFilter+`
			GROUP BY am.alias_id
		)
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN al.enabled = TRUE AND ac.enabled = TRUE THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN bm.alias_id IS NOT NULL THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN COALESCE(bm.has_mail_24h, FALSE) THEN 1 ELSE 0 END), 0)
		FROM aliases al
		JOIN accounts ac ON ac.id = al.account_id
		LEFT JOIN biz_mail bm ON bm.alias_id = al.id
		WHERE COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'`,
		timestamp(now.Add(-24*time.Hour)), timestamp(now),
	).Scan(&summary.Aliases.Total, &summary.Aliases.Enabled, &summary.Aliases.WithMail, &summary.Aliases.WithMail24h); err != nil {
		return summary, fmt.Errorf("dashboard alias stats: %w", err)
	}
	summary.Aliases.Disabled = summary.Aliases.Total - summary.Aliases.Enabled
	creationSince := recentSince.UTC()
	if todayStart.Before(creationSince) {
		creationSince = todayStart.UTC()
	}
	if err := s.queryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE created_at >= ?),
		       COUNT(*) FILTER (WHERE created_at >= ?)
		FROM apple_alias_creation_events WHERE created_at >= ?`,
		timestamp(recentSince.UTC()), timestamp(todayStart.UTC()), timestamp(creationSince),
	).Scan(&summary.Aliases.CreatedLastHour, &summary.Aliases.CreatedToday); err != nil {
		return summary, fmt.Errorf("dashboard daily alias creation stats: %w", err)
	}

	// 3. Pool metrics
	summary.Pool, err = s.PoolDashboardStats(ctx)
	if err != nil {
		return summary, err
	}

	// 4. Archive storage metrics
	archiveStats, err := s.MailArchiveStats(ctx)
	if err != nil {
		return summary, fmt.Errorf("dashboard archive stats: %w", err)
	}
	summary.Archive = DashboardArchiveStats{
		ContentBytes: archiveStats.ContentBytes,
		ContentLimit: archiveStats.ContentLimit,
		MessageCount: archiveStats.MessageCount,
		EvictedCount: archiveStats.EvictedCount,
	}
	return summary, nil
}

// PoolDashboardStats supplies the same pool counters to both admin summaries.
func (s *Store) PoolDashboardStats(ctx context.Context) (stats DashboardPoolStats, err error) {
	var totalAliases int
	if err = s.queryRowContext(ctx, `
		WITH unhealthy_accounts AS (
			SELECT DISTINCT account_id FROM account_self_heal WHERE state <> 'healthy'
		), consumed_addrs AS (
			SELECT DISTINCT lower(trim(address_normalized)) AS address FROM pool_consumed_addresses
		), consumed_lease_addresses AS (
			SELECT DISTINCT lower(trim(address)) AS address FROM pool_leases
			WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')
		), active_lease_aliases AS (
			SELECT DISTINCT alias_id FROM pool_leases
			WHERE alias_id IS NOT NULL AND lease_mode='exclusive' AND (state='used' OR (state='leased' AND expires_at>?))
		), shared_aliases AS (
			SELECT DISTINCT alias_id FROM pool_project_aliases
			UNION
			SELECT DISTINCT alias_id FROM pool_leases WHERE alias_id IS NOT NULL AND lease_mode='shared'
		)
		SELECT (SELECT COUNT(*) FROM aliases al WHERE COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'),
		       COUNT(*) FILTER (WHERE m.state = 'available' AND al.enabled=TRUE AND a.enabled=TRUE
		           AND al.pool_track IN ('unclaimed','exclusive')
		           AND al.credential_mode='v2' AND al.credential_version>0
		           AND ua.account_id IS NULL AND ca.alias_id IS NULL AND sa.alias_id IS NULL
		           AND c.address IS NULL AND cla.address IS NULL),
		       COUNT(*) FILTER (WHERE m.state = 'leased'),
		       COUNT(*) FILTER (WHERE m.state = 'used'),
		       COUNT(*) FILTER (WHERE m.state = 'paused')
		FROM pool_members m
		JOIN aliases al ON al.id = m.alias_id
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		LEFT JOIN unhealthy_accounts ua ON ua.account_id = a.id
		LEFT JOIN active_lease_aliases ca ON ca.alias_id = m.alias_id
		LEFT JOIN shared_aliases sa ON sa.alias_id = m.alias_id
		LEFT JOIN consumed_addrs c ON c.address = lower(trim(al.address))
		LEFT JOIN consumed_lease_addresses cla ON cla.address = lower(trim(al.address))
		WHERE (ms.mailbox_type IS NULL OR ms.mailbox_type = 'icloud')`,
		timestamp(s.now()),
	).Scan(&totalAliases, &stats.Available, &stats.Leased, &stats.Used, &stats.Paused); err != nil {
		return stats, fmt.Errorf("dashboard pool member stats: %w", err)
	}
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_suspended_members`).Scan(&stats.Suspended); err != nil {
		return stats, fmt.Errorf("dashboard pool suspended member stats: %w", err)
	}
	stats.ExcludedOrUnpooled = max(totalAliases-stats.Available-stats.Leased-stats.Used-stats.Paused, 0)
	stats.PoolTotalAliases = totalAliases
	stats.PoolUsedAliases = stats.Used
	stats.PoolAvailableAliases = stats.Available
	if stats.PoolTotalAliases > 0 {
		stats.PoolUtilizationPct = math.Round(float64(stats.PoolUsedAliases)/float64(stats.PoolTotalAliases)*1000) / 10
	}
	if occupied := stats.Available + stats.Leased + stats.Used; occupied > 0 {
		stats.UtilizationPct = math.Round(float64(stats.Used)/float64(occupied)*10000) / 100
	}
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_leases WHERE lease_mode='shared' AND state='used'`).Scan(&stats.SharedLinks); err != nil {
		return stats, fmt.Errorf("dashboard shared pool link stats: %w", err)
	}
	if err = s.queryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN enabled = TRUE THEN 1 ELSE 0 END), 0)
		FROM pool_clients WHERE deleted_at=0`,
	).Scan(&stats.ProjectsTotal, &stats.ProjectsEnabled); err != nil {
		return stats, fmt.Errorf("dashboard pool project stats: %w", err)
	}
	return stats, nil
}

// RunArchiveMaintenance evicts over-quota mail bodies in batches, removes stale
// orphan temporary files in .tmp, and purges expired admin sessions.
func (s *Store) RunArchiveMaintenance(ctx context.Context) (ArchiveStats, int, int64, error) {
	if err := s.acquireArchiveMaintenanceLock(ctx); err != nil {
		return ArchiveStats{}, 0, 0, err
	}
	defer s.releaseArchiveMaintenanceLock()
	stats, cleaned, sessions, err := s.runArchiveMaintenanceLocked(ctx, true)
	if err == nil {
		s.InvalidateArchiveGovernance()
	}
	return stats, cleaned, sessions, err
}

func (s *Store) TryRunArchiveMaintenance(ctx context.Context) (ArchiveStats, int, int64, bool, error) {
	if !s.tryArchiveMaintenanceLock() {
		return ArchiveStats{}, 0, 0, false, nil
	}
	defer s.releaseArchiveMaintenanceLock()
	round := s.archiveMaintenanceRounds.Add(1)
	stats, cleaned, sessions, err := s.runArchiveMaintenanceLocked(ctx, round%6 == 0)
	if err == nil {
		s.InvalidateArchiveGovernance()
	}
	return stats, cleaned, sessions, true, err
}

// RunManualArchivePrune serializes manual retention/limit pruning with
// periodic archive maintenance while honoring ctx cancellation while waiting.
func (s *Store) RunManualArchivePrune(ctx context.Context, days int, now time.Time) (count, freed int64, err error) {
	if err := s.acquireArchiveMaintenanceLock(ctx); err != nil {
		return 0, 0, err
	}
	defer s.releaseArchiveMaintenanceLock()
	count, freed, err = s.EnforceMailArchiveRetention(ctx, days, now)
	if err == nil {
		err = s.EnforceMailArchiveLimit(ctx)
	}
	if err == nil {
		err = s.ReconcileMailArchive(ctx)
	}
	if err == nil {
		s.InvalidateArchiveGovernance()
	}
	return count, freed, err
}

func (s *Store) runArchiveMaintenanceLocked(ctx context.Context, runOrphanScan bool) (ArchiveStats, int, int64, error) {
	policy := s.mailArchivePolicySnapshot()
	if policy.AutoCleanupEnabled {
		if _, _, err := s.EnforceMailArchiveRetention(ctx, policy.DiskRetentionDays, s.now()); err != nil {
			return ArchiveStats{}, 0, 0, err
		}
		if policy.ClearEvictedSearchBody {
			if err := s.ClearEvictedSearchBody(ctx, s.now().Add(-24*time.Hour)); err != nil {
				return ArchiveStats{}, 0, 0, err
			}
		}
		if policy.MetadataRetentionDays > 0 {
			if err := s.PruneArchivedMetadata(ctx, policy.MetadataRetentionDays, policy.KeepLatestPerAlias); err != nil {
				return ArchiveStats{}, 0, 0, err
			}
		}
		if err := s.EnforceMailArchiveLimit(ctx); err != nil {
			return ArchiveStats{}, 0, 0, err
		}
		if err := s.PruneTerminalBatchJobs(ctx, policy.BatchJobRetentionDays); err != nil {
			return ArchiveStats{}, 0, 0, err
		}
		if err := s.PruneUnattributedMessages(ctx, policy.UnattributedRetentionDays); err != nil {
			return ArchiveStats{}, 0, 0, err
		}
		if err := s.cleanUnattributedArchive(ctx, time.Duration(policy.UnattributedRetentionDays)*24*time.Hour); err != nil {
			return ArchiveStats{}, 0, 0, err
		}
		if policy.OrphanFileGCEnabled && runOrphanScan {
			if err := s.reconcileArchiveEvictionIntents(ctx); err != nil {
				return ArchiveStats{}, 0, 0, err
			}
			if err := s.reconcileArchiveFileGCIntents(ctx); err != nil {
				return ArchiveStats{}, 0, 0, err
			}
			if err := s.ScanOrphanArchiveFiles(ctx); err != nil {
				return ArchiveStats{}, 0, 0, err
			}
		}
	}
	for _, prune := range []func(context.Context) error{
		s.PrunePoolHistory, s.pruneTerminalAccountJobs, s.pruneOrphanArchives,
		func(ctx context.Context) error { return s.PruneAuditLogs(ctx, 90*24*time.Hour) },
	} {
		if err := prune(ctx); err != nil {
			return ArchiveStats{}, 0, 0, err
		}
	}
	cleanedTemp := s.cleanStaleArchiveTempFiles(30 * time.Minute)
	cleanedSessions, _ := s.DeleteExpiredSessions(ctx)
	stats, err := s.MailArchiveStats(ctx)
	return stats, cleanedTemp, cleanedSessions, err
}

func (s *Store) cleanStaleArchiveTempFiles(maxAge time.Duration) int {
	tempDir := s.MailArchiveTempDir()
	if tempDir == "" {
		return 0
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return 0
	}
	now := s.now()
	cutoff := now.Add(-maxAge)
	resetCutoff := now.Add(-2 * time.Hour)
	cleaned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			if id, ok := archiveQuarantineAccountID(entry.Name()); ok && s.cleanStaleArchiveReset(id, filepath.Join(tempDir, entry.Name()), resetCutoff) {
				cleaned++
			}
			continue
		}
		if strings.HasPrefix(entry.Name(), archiveSourceResetPrefix) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || info.ModTime().After(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(tempDir, entry.Name())) == nil {
			cleaned++
		}
	}
	return cleaned
}

func (s *Store) cleanStaleArchiveReset(accountID int64, root string, cutoff time.Time) bool {
	s.mailArchiveLocksMu.Lock()
	active := s.mailArchiveAccountLocks[accountID] != nil
	s.mailArchiveLocksMu.Unlock()
	if active {
		return false
	}
	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
		return false
	}
	// A rolled-back reset may still need its files for startup recovery.
	original := filepath.Join(s.mailArchiveDir, fmt.Sprintf("account-%d", accountID))
	live, statErr := os.Lstat(original)
	if os.IsNotExist(statErr) {
		if s.db == nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var referenced bool
		if err := s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM archived_messages WHERE account_id = ?)`, accountID).Scan(&referenced); err != nil || referenced {
			return false
		}
	} else if statErr != nil || !live.IsDir() {
		return false
	}
	return os.RemoveAll(root) == nil
}
