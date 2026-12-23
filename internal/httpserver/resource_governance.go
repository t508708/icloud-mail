package httpserver

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type resourceGovernanceStore interface {
	GetMailArchivePolicy(ctx context.Context) (domain.MailArchivePolicy, error)
	SaveMailArchivePolicy(ctx context.Context, input domain.MailArchivePolicyInput, adminID int64) (domain.MailArchivePolicy, error)
	ArchiveGovernance(ctx context.Context) (store.ArchiveGovernanceSummary, error)
	PoolDashboardStats(ctx context.Context) (store.DashboardPoolStats, error)
	PoolResourceUsage(ctx context.Context, clientID string, days int, now time.Time) ([]store.PoolUsageSnapshot, error)
	RunManualArchivePrune(ctx context.Context, days int, now time.Time) (int64, int64, error)
}

type resourceGovernanceAuditRecorder interface {
	RecordAudit(adminID *int64, username, action, resourceType, resourceID, result, detail string)
}

func (s *Server) governanceStore() resourceGovernanceStore {
	if s != nil && s.resourceGovernance != nil {
		return s.resourceGovernance
	}
	return s.store
}

func (s *Server) auditResourceGovernance(c *gin.Context, adminID *int64, username, action, resourceType, resourceID, result, detail string) {
	if recorder, ok := s.governanceStore().(resourceGovernanceAuditRecorder); ok {
		recorder.RecordAudit(adminID, username, action, resourceType, resourceID, result, detail)
	}
	s.audit(c, adminID, username, action, resourceType, resourceID, result, detail)
}

func (s *Server) poolQuota(c *gin.Context) {
	now := s.now().UTC()
	items, err := s.store.PoolResourceUsage(c.Request.Context(), poolClient(c).ID, 7, now)
	if err != nil {
		s.poolError(c, err)
		return
	}
	if len(items) != 1 {
		s.poolError(c, fmt.Errorf("pool quota unavailable"))
		return
	}
	r := items[0]
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"data": gin.H{
		"client_id": r.ClientID, "name": r.ClientName, "enabled": r.Enabled, "rate_per_minute": r.RatePerMinute,
		"max_concurrent_leases": r.MaxConcurrentLeases, "active_leases": r.QuotaOccupiedLeases,
		"remaining_concurrent_leases": max(int64(r.MaxConcurrentLeases)-r.QuotaOccupiedLeases, 0),
		"daily_claim_quota":           r.DailyClaimQuota, "claimed_today": r.ClaimedToday, "remaining_daily_claims": max(int64(r.DailyClaimQuota)-r.ClaimedToday, 0),
		"total_committed": r.TotalCommitted, "shared_aliases": r.SharedAliases, "webhook_configured": r.WebhookConfigured,
		"webhook_deliveries_24h": r.WebhookDeliveries24h, "webhook_failed_24h": r.WebhookFailed24h, "checked_at": now,
	}})
}

func csvSafe(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}
	return value
}

func (s *Server) adminPoolUsageCSV(c *gin.Context) {
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionView) {
		return
	}
	days, err := strconv.Atoi(c.DefaultQuery("days", "7"))
	if err != nil || days < 1 || days > 90 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "days must be between 1 and 90")
		return
	}
	items, err := s.store.PoolResourceUsage(c.Request.Context(), "", days, s.now())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="pool-usage-summary-%dd.csv"`, days))
	c.Header("Cache-Control", "no-store")
	w := csv.NewWriter(c.Writer)
	w.UseCRLF = true
	_ = w.Write([]string{"client_id", "client_name", "enabled", "active_leases", "max_concurrent_leases", "claimed_today", "daily_claim_quota", "claims_in_window", "commits_in_window", "releases_in_window", "shared_aliases", "webhook_delivered_in_window", "webhook_failed_in_window"})
	for _, r := range items {
		row := []string{csvSafe(r.ClientID), csvSafe(r.ClientName), strconv.FormatBool(r.Enabled)}
		for _, n := range []int64{r.ActiveLeases, int64(r.MaxConcurrentLeases), r.ClaimedToday, int64(r.DailyClaimQuota), r.ClaimsInWindow, r.CommitsInWindow, r.ReleasesInWindow, r.SharedAliases, r.WebhookDeliveredInWindow, r.WebhookFailedInWindow} {
			row = append(row, strconv.FormatInt(n, 10))
		}
		if err = w.Write(row); err != nil {
			break
		}
	}
	w.Flush()
}

func (s *Server) adminResourceGovernance(c *gin.Context) {
	if !s.adminSystemPermission(c, false) {
		return
	}
	gov := s.governanceStore()
	policy, err := gov.GetMailArchivePolicy(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	archive, err := gov.ArchiveGovernance(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	pool, err := gov.PoolDashboardStats(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	usage, err := gov.PoolResourceUsage(c.Request.Context(), "", 7, s.now())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	clients := make([]any, 0, len(usage))
	for _, r := range usage {
		clients = append(clients, r.ClientResourceShare)
	}
	writeAdminAPIData(c, 200, gin.H{"archive": archive, "policy": policy, "clients": clients, "pool": pool, "pool_total_aliases": pool.PoolTotalAliases, "pool_used_aliases": pool.PoolUsedAliases, "pool_available_aliases": pool.PoolAvailableAliases, "pool_utilization_pct": pool.PoolUtilizationPct, "checked_at": s.now().UTC()})
}

func (s *Server) adminResourceGovernancePolicy(c *gin.Context) {
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageAccount) {
		return
	}
	var input domain.MailArchivePolicyInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	session := mustSession(c)
	gov := s.governanceStore()
	policy, err := gov.SaveMailArchivePolicy(c.Request.Context(), input, session.AdminID)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidMailArchivePolicy) {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	s.auditResourceGovernance(c, &session.AdminID, session.Username, "archive.policy_update", "system", domain.SystemSettingKeyMailArchivePolicy, "success", "")
	archive, err := gov.ArchiveGovernance(c.Request.Context())
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("保存邮件归档策略后刷新归档统计失败", "err", err)
		}
		writeAdminAPIData(c, http.StatusOK, gin.H{"policy": policy, "archive_refresh_error": true})
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"policy": policy, "archive": archive})
}

func (s *Server) adminResourceGovernancePrune(c *gin.Context) {
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageAccount) {
		return
	}
	var input struct {
		RetentionDays int `json:"retention_days"`
	}
	// Empty bodies are valid, including an empty chunked request.
	if c.Request.Body != nil {
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 4097))
		if err != nil || len(body) > 4096 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "invalid request body")
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			c.Request.Body = io.NopCloser(strings.NewReader(string(body)))
			if !decodeAdminAPIJSON(c, &input) {
				return
			}
		}
	}
	if input.RetentionDays < 0 || input.RetentionDays > 3650 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "retention_days must be between 0 and 3650")
		return
	}
	gov := s.governanceStore()
	days := input.RetentionDays
	if days == 0 {
		policy, policyErr := gov.GetMailArchivePolicy(c.Request.Context())
		if policyErr != nil {
			s.writeAdminAPIInternalError(c, policyErr)
			return
		}
		days = policy.DiskRetentionDays
	}
	count, freed, err := gov.RunManualArchivePrune(c.Request.Context(), days, s.now())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	archive, err := gov.ArchiveGovernance(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "archive.prune", "archive", "", "success", fmt.Sprintf("retention_days=%d evicted=%d freed_bytes=%d", days, count, freed))
	writeAdminAPIData(c, http.StatusOK, gin.H{"applied_retention_days": days, "retention_evicted_messages": count, "retention_freed_bytes": freed, "archive": archive})
}
