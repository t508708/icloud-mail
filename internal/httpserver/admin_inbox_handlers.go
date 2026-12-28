package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

func (s *Server) adminAPIDashboardSummary(c *gin.Context) {
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	now := s.now().UTC()
	recentSince := now.Add(-time.Hour)
	loc := s.cfg.Timezone
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc).UTC()

	cache := s.getDashboardSummaryCache()
	key := dashboardSummaryCacheKey{
		version:        cache.Version(),
		todayStartUnix: todayStart.Unix(),
		grantsKey:      grants.cacheKey(),
	}
	resp, err := cache.GetOrLoad(c.Request.Context(), key, now, func(ctx context.Context) (dashboardSummaryResponse, error) {
		summary, err := s.store.GetDashboardSummary(ctx, now, todayStart, recentSince)
		if err != nil {
			return dashboardSummaryResponse{}, err
		}
		standby, err := s.store.StandbyCapabilityStates(ctx, now)
		if err != nil {
			return dashboardSummaryResponse{}, err
		}
		sla, err := s.systemDaySLA(ctx, now)
		if err != nil {
			return dashboardSummaryResponse{}, err
		}
		return dashboardSummaryResponse{
			DashboardSummary:     summary,
			StandbyDegradedCount: standbyWarnings(standby),
			SLASummary:           sla,
		}, nil
	})
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, resp)
}

func (s *Server) adminAPIRunArchiveGC(c *gin.Context) {
	stats, cleanedTemp, cleanedSessions, err := s.store.RunArchiveMaintenance(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(
		c,
		&session.AdminID,
		session.Username,
		"archive_gc",
		"archive",
		"",
		"success",
		fmt.Sprintf("temp=%d sessions=%d", cleanedTemp, cleanedSessions),
	)
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"archive": store.DashboardArchiveStats{
			ContentBytes: stats.ContentBytes,
			ContentLimit: stats.ContentLimit,
			MessageCount: stats.MessageCount,
			EvictedCount: stats.EvictedCount,
		},
		"cleaned_temp_files": cleanedTemp,
		"cleaned_sessions":   cleanedSessions,
	})
}

func (s *Server) adminAPIInboxLookup(c *gin.Context) {
	rawAddress := strings.TrimSpace(c.Query("address"))
	if rawAddress == "" || utf8.RuneCountInString(rawAddress) > 320 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请输入有效的隐藏邮箱地址")
		return
	}
	alias, matchedTag, err := s.store.LookupAliasForInbox(c.Request.Context(), rawAddress)
	if errors.Is(err, store.ErrNotFound) || adminAPIAliasConfirmationPending(alias) {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "未找到对应的隐藏邮箱")
		return
	}
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if alias.AccountID <= 0 {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "未找到对应的隐藏邮箱")
		return
	}
	if !s.adminAPIRequireAccountPermission(c, alias.AccountID, adminPermissionView) {
		return
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	s.rememberPublicationAlias(c, alias)
	aliasDTO := s.buildInboxAliasDTO(c.Request.Context(), alias, true, grants.allows(alias.AccountID, adminPermissionManageKeys))
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"alias":       aliasDTO,
		"matched_tag": matchedTag,
	})
}

func (s *Server) adminAPIInboxSuggest(c *gin.Context) {
	limit, ok := adminAPIQueryInt(c, "limit", 12, 1, 30)
	if !ok {
		return
	}
	query := strings.TrimSpace(c.Query("q"))
	if utf8.RuneCountInString(query) > 200 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "检索词长度超出范围")
		return
	}
	accountIDs, ok := s.adminInboxAccountIDs(c)
	if !ok {
		return
	}
	aliases, err := s.store.SuggestInboxAliases(c.Request.Context(), query, limit, accountIDs)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items := make([]inboxSuggestItemDTO, 0, len(aliases))
	for _, alias := range aliases {
		items = append(items, inboxSuggestItemDTO{
			ID:               alias.ID,
			AccountID:        alias.AccountID,
			AccountEmail:     alias.AccountEmail,
			Address:          alias.Address,
			Label:            alias.Label,
			GroupName:        alias.GroupName,
			Enabled:          alias.Enabled && !alias.AccountDisabled,
			LatestReceivedAt: adminAPIOptionalTime(alias.LatestReceivedAt),
		})
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items})
}

func (s *Server) adminAPIAliasMessages(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	limit, ok := adminAPIQueryInt(c, "limit", defaultInboxMessageLimit, 1, maxInboxMessageLimit)
	if !ok {
		return
	}
	filter, ok := parseAdminInboxFilter(c)
	if !ok {
		return
	}
	allowRemoteImages := parseTruthyParam(c.Query("remote_images"))
	tag := strings.TrimPrefix(strings.TrimSpace(c.Query("tag")), "+")
	if utf8.RuneCountInString(tag) > 128 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "子地址标签长度超出范围")
		return
	}

	alias, err := s.store.GetAlias(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if adminAPIAliasConfirmationPending(alias) {
		writeAdminAPIAliasConfirmationPending(c)
		return
	}

	var messages []inboxMessageDTO
	var totalArchived int
	if filter.active() || filter.sort != "received_at" || filter.order != "desc" {
		messages, totalArchived, err = s.loadFilteredAdminInboxMessages(c.Request.Context(), alias, limit, tag, allowRemoteImages, filter)
	} else {
		messages, totalArchived, err = s.loadInboxPreviewMessages(c.Request.Context(), alias, limit, tag, allowRemoteImages)
	}
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	s.rememberPublicationAlias(c, alias)
	grants, grantErr := s.adminAPIGrantSnapshot(c)
	if grantErr != nil {
		s.writeAdminAPIInternalError(c, grantErr)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"alias":          s.buildInboxAliasDTO(c.Request.Context(), alias, true, grants.allows(alias.AccountID, adminPermissionManageKeys)),
		"messages":       messages,
		"total_archived": totalArchived,
		"sync_warning":   s.storageFullSyncWarning(c.Request.Context(), alias.AccountID, true),
	})
}

func (s *Server) adminAPISyncAliasMessages(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input struct {
		Limit        int    `json:"limit"`
		Tag          string `json:"tag"`
		RemoteImages bool   `json:"remote_images"`
	}
	if c.Request.ContentLength != 0 {
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
	}
	limit := input.Limit
	if limit < 1 {
		limit = defaultInboxMessageLimit
	}
	if limit > maxInboxMessageLimit {
		limit = maxInboxMessageLimit
	}
	tag := strings.TrimPrefix(strings.TrimSpace(input.Tag), "+")
	if utf8.RuneCountInString(tag) > 128 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "子地址标签长度超出范围")
		return
	}

	alias, err := s.store.GetAlias(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if adminAPIAliasConfirmationPending(alias) {
		writeAdminAPIAliasConfirmationPending(c)
		return
	}

	syncWarning := s.triggerOnDemandInboxSync(c.Request.Context(), alias, 35*time.Second, true)
	if refreshed, refreshErr := s.store.GetAlias(c.Request.Context(), id); refreshErr == nil {
		alias = refreshed
	}

	messages, totalArchived, err := s.loadInboxPreviewMessages(c.Request.Context(), alias, limit, tag, input.RemoteImages)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	auditResult := "success"
	if syncWarning != "" {
		auditResult = "degraded"
	}
	s.audit(c, &session.AdminID, session.Username, "inbox_sync", "alias", strconv.FormatInt(id, 10), auditResult, "")
	c.Header("Cache-Control", "no-store")
	s.rememberPublicationAlias(c, alias)
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"alias":          s.buildInboxAliasDTO(c.Request.Context(), alias, true),
		"messages":       messages,
		"total_archived": totalArchived,
		"sync_warning":   syncWarning,
	})
}

func (s *Server) buildInboxAliasDTO(ctx context.Context, alias domain.Alias, includeAdminFields bool, includeDerived ...bool) inboxAliasDTO {
	dto := inboxAliasDTO{
		ID:             alias.ID,
		Address:        alias.Address,
		Label:          alias.Label,
		Enabled:        alias.Enabled && !alias.AccountDisabled,
		AccountEnabled: !alias.AccountDisabled,
		LastSyncedAt:   adminAPIOptionalTime(alias.LastSyncedAt),
	}
	if includeAdminFields {
		dto.AccountID = alias.AccountID
		dto.AccountEmail = alias.AccountEmail
		dto.GroupID = alias.GroupID
		dto.GroupName = alias.GroupName
		dto.LatestReceivedAt = adminAPIOptionalTime(alias.LatestReceivedAt)
		if transport, err := s.store.GetAccountMailTransport(ctx, alias.AccountID); err == nil {
			dto.MailTransport = transport
		}
		if health, err := s.store.GetAccountStorageHealth(ctx, alias.AccountID); err == nil && health.Known {
			dto.StorageUsedBytes = health.UsedBytes
			dto.StorageTotalBytes = health.TotalBytes
			dto.StorageOverQuota = health.OverQuota
			if health.Full {
				dto.StorageWarningCode = "ICLOUD_STORAGE_FULL"
			}
		}
		showDerived := len(includeDerived) == 0 || includeDerived[0]
		if showDerived && alias.CredentialMode == domain.AliasCredentialModeV2 && !adminAPIAliasConfirmationPending(alias) {
			if otpToken, err := s.cipher.OTPToken(alias.ID, alias.APIKeyHash); err == nil {
				dto.OTPURLPath = (&url.URL{Path: "/api/v1/otp", RawQuery: (url.Values{"token": {otpToken}}).Encode()}).String()
			}
			if inboxToken, err := s.cipher.InboxToken(alias.ID, alias.APIKeyHash); err == nil {
				dto.InboxSharePath = (&url.URL{Path: "/inbox/view", RawQuery: (url.Values{"token": {inboxToken}}).Encode()}).String()
			}
		}
	}
	return dto
}

const (
	publicStorageFullWarningZH = "[ICLOUD_STORAGE_FULL] 邮箱存储空间已满，上游暂时无法接收新邮件，请联系管理员清理空间或扩容后重发。"
	adminQuarantinedWarningZH  = "主号当前处于风险隔离/暂停状态，暂无法实时拉取新邮件，请先检查账号风险状态（已展示本地归档）。"
	publicQuarantinedWarningZH = "邮箱收件通道暂时受限，当前已展示本地最新归档。"
	syncTimeoutWarningZH       = "实时同步等待超时，上游响应较慢，请稍后再试（当前已展示本地最新归档）。"
	syncDeferredWarningZH      = "上游同步正处于短时冷却窗口，请数秒后再试（当前已展示本地最新归档）。"
)

func formatStorageUsageBytes(used, total uint64) string {
	const gib = 1024 * 1024 * 1024
	if total >= gib {
		return fmt.Sprintf("%.1f GB / %.1f GB", float64(used)/float64(gib), float64(total)/float64(gib))
	}
	const mib = 1024 * 1024
	if total >= mib {
		return fmt.Sprintf("%.0f MB / %.0f MB", float64(used)/float64(mib), float64(total)/float64(mib))
	}
	return fmt.Sprintf("%d B / %d B", used, total)
}

func formatStorageFullSyncWarning(health store.AccountStorageHealth, isAdmin bool) string {
	if !health.Known || !health.Full {
		return ""
	}
	if !isAdmin {
		return publicStorageFullWarningZH
	}
	scope := "所属 iCloud 存储空间"
	if health.SharedPool {
		scope = "所属家庭共享 iCloud 存储空间"
	}
	if health.TotalBytes > 0 {
		return fmt.Sprintf("[ICLOUD_STORAGE_FULL] %s已满（已用 %s），Apple 会拒收新入站邮件，请清理空间或扩容后让发件方重发。", scope, formatStorageUsageBytes(health.UsedBytes, health.TotalBytes))
	}
	return fmt.Sprintf("[ICLOUD_STORAGE_FULL] %s已满，Apple 会拒收新入站邮件，请清理空间或扩容后让发件方重发。", scope)
}

func (s *Server) storageFullSyncWarning(ctx context.Context, accountID int64, isAdmin bool) string {
	if s == nil || s.store == nil || accountID <= 0 {
		return ""
	}
	health, err := s.store.GetAccountStorageHealth(ctx, accountID)
	if err != nil {
		return ""
	}
	return formatStorageFullSyncWarning(health, isAdmin)
}

func (s *Server) triggerOnDemandInboxSync(ctx context.Context, alias domain.Alias, timeout time.Duration, isAdmin bool) string {
	if !alias.Enabled || alias.AccountDisabled {
		return "该隐藏邮箱或所属主号当前已停用，仅展示本地已归档邮件。"
	}
	if s.demandAliasSync != nil {
		baseCtx := ctx
		if isAdmin {
			baseCtx = syncer.WithManualDemandSync(baseCtx)
		}
		syncCtx, cancel := context.WithTimeout(baseCtx, timeout)
		defer cancel()
		if err := s.demandAliasSync(syncCtx, alias.ID); err != nil {
			if ctx.Err() != nil {
				return ""
			}
			if strings.Contains(err.Error(), "WEB_MAIL_AUTH_REQUIRED") {
				return "主号 iCloud Web 网页收件会话已过期，请前往主号详情一键重连 iCloud Web（已展示本地归档）。"
			}
			if errors.Is(err, domain.ErrReceiveModeUnconfigured) || errors.Is(err, domain.ErrNativeMailUnavailable) {
				return "当前主号尚未开通 iCloud 邮件且未绑定外部转发收件器，仅展示本地已归档邮件。"
			}
			if errors.Is(err, domain.ErrIMAPAuthenticationPaused) || domain.IsIMAPAuthenticationFailure(err.Error()) {
				return "主号 IMAP 应用专用密码认证失败，请更新 16 位 Apple 专用密码或切换至免专用密码的原生设备收件模式（已展示本地归档）。"
			}
			if errors.Is(err, syncer.ErrAccountQuarantined) {
				if isAdmin {
					return adminQuarantinedWarningZH
				}
				return publicQuarantinedWarningZH
			}
			if errors.Is(err, syncer.ErrSyncDeferred) {
				if storageWarn := s.storageFullSyncWarning(ctx, alias.AccountID, isAdmin); storageWarn != "" {
					return storageWarn
				}
				return syncDeferredWarningZH
			}
			if errors.Is(err, context.DeadlineExceeded) {
				if storageWarn := s.storageFullSyncWarning(ctx, alias.AccountID, isAdmin); storageWarn != "" {
					return storageWarn
				}
				return syncTimeoutWarningZH
			}
			if storageWarn := s.storageFullSyncWarning(ctx, alias.AccountID, isAdmin); storageWarn != "" {
				return storageWarn
			}
			return "实时拉取上游新邮件暂未完成（可能处于冷却或连接受限），当前已展示本地最新归档。"
		}
		return s.storageFullSyncWarning(ctx, alias.AccountID, isAdmin)
	}
	if s.sync != nil {
		err := s.sync(alias.AccountID)
		if errors.Is(err, domain.ErrReceiveModeUnconfigured) || errors.Is(err, domain.ErrNativeMailUnavailable) {
			return "当前主号尚未开通 iCloud 邮件且未绑定外部转发收件器，仅展示本地已归档邮件。"
		}
		if err != nil && !errors.Is(err, syncer.ErrSyncPending) && !errors.Is(err, syncer.ErrSyncQueued) {
			if storageWarn := s.storageFullSyncWarning(ctx, alias.AccountID, isAdmin); storageWarn != "" {
				return storageWarn
			}
			return "触发主号后台同步未成功，当前已展示本地最新归档。"
		}
	}
	return s.storageFullSyncWarning(ctx, alias.AccountID, isAdmin)
}

func (s *Server) loadInboxPreviewMessages(
	ctx context.Context,
	alias domain.Alias,
	limit int,
	tag string,
	allowRemoteImages bool,
) ([]inboxMessageDTO, int, error) {
	scanLimit := limit
	normalizedTag := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(tag, "+")))
	if normalizedTag != "" {
		scanLimit = 20
	}
	archived, totalArchived, err := s.store.ListRecentArchivedMailboxMessages(ctx, alias.ID, scanLimit)
	if err != nil {
		return nil, 0, err
	}

	var latestFallback *domain.LatestMessage
	if latest, latestErr := s.store.GetLatestMessage(ctx, alias.ID); latestErr == nil {
		latestFallback = &latest
	}

	if len(archived) == 0 && latestFallback != nil {
		dto := s.previewFromLegacyLatestMessage(alias.Address, *latestFallback, allowRemoteImages)
		if normalizedTag != "" && !sliceContainsFold(dto.PlusTags, normalizedTag) {
			return []inboxMessageDTO{}, 1, nil
		}
		return []inboxMessageDTO{dto}, 1, nil
	}

	target := archived
	if normalizedTag == "" && len(target) > limit {
		target = target[:limit]
	}
	tasks := make([]archivedPreviewTask, len(target))
	for i, msg := range target {
		tasks[i] = archivedPreviewTask{
			rootAddress:       alias.Address,
			msg:               msg,
			latestFallback:    latestFallback,
			allowRemoteImages: allowRemoteImages,
		}
	}
	previews, err := s.buildArchivedPreviewsBatch(ctx, tasks)
	if err != nil {
		return nil, 0, err
	}

	result := make([]inboxMessageDTO, 0, min(len(previews), limit))
	picked := make([]int64, 0, cap(result))
	for i, dto := range previews {
		if normalizedTag != "" && !sliceContainsFold(dto.PlusTags, normalizedTag) {
			continue
		}
		picked = append(picked, target[i].ID)
		result = append(result, dto)
		if len(result) >= limit {
			break
		}
	}
	s.store.RecordMailJourneyClientPickedBatch(picked, alias.AccountID, alias.ID, s.now().UTC(), "admin inbox pickup")
	return result, totalArchived, nil
}
