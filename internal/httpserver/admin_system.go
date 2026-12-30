package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const systemChallengeExpiryInterval = 5 * time.Second

const systemMaintenanceInterval = 60 * time.Second

type systemMaintenanceState struct {
	running   atomic.Bool
	nodes     atomic.Pointer[[]applenative.SidecarNodeDiagnostics]
	probeOnce sync.Once
	probes    *ttlSingleflightCache[struct{}, []applenative.SidecarNodeDiagnostics]
}

func (state *systemMaintenanceState) sidecarDiagnostics(ctx context.Context, now time.Time, probe func(context.Context) []applenative.SidecarNodeDiagnostics) ([]applenative.SidecarNodeDiagnostics, error) {
	state.probeOnce.Do(func() {
		state.probes = newTTLSingleflightCache[struct{}, []applenative.SidecarNodeDiagnostics](15*time.Second, 1)
	})
	return state.probes.GetOrLoad(ctx, struct{}{}, now, func(runCtx context.Context) ([]applenative.SidecarNodeDiagnostics, error) {
		probeCtx, cancel := context.WithTimeout(runCtx, 10*time.Second)
		defer cancel()
		nodes := probe(probeCtx)
		return nodes, probeCtx.Err()
	})
}

// Run under the service worker context so a scrape never waits for maintenance
// and an HTTP disconnect cannot interrupt a shared refresh.
func (s *Server) runSystemMaintenance(ctx context.Context) {
	state := &s.systemMaintenance
	if !state.running.CompareAndSwap(false, true) {
		return
	}
	defer state.running.Store(false)
	for ctx.Err() == nil {
		if s.familyService != nil {
			probe, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			nodes := s.familyService.SidecarDiagnostics(probe)
			// A timed-out pool can return a full slice of unavailable nodes.
			if probe.Err() == nil && len(nodes) > 0 {
				state.nodes.Store(&nodes)
			}
			cancel()
		}
		round, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := s.expireSystemChallenges(round); err != nil && ctx.Err() == nil {
			s.logger.Warn("过期验证码记录整理失败")
		}
		if round.Err() == nil {
			s.reconcileStaleCapabilities(round)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(systemMaintenanceInterval):
		}
	}
}

type systemChallengeExpiryThrottle struct {
	next sync.Map // *store.Store -> time.Time, zero while a write is in flight
}

var systemChallengeExpiry systemChallengeExpiryThrottle

func (t *systemChallengeExpiryThrottle) run(ctx context.Context, db *store.Store, now func() time.Time, expire func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current := now()
	if value, loaded := t.next.LoadOrStore(db, time.Time{}); loaded {
		next := value.(time.Time)
		if next.IsZero() || current.Before(next) || !t.next.CompareAndSwap(db, next, time.Time{}) {
			return nil
		}
	}
	t.next.Range(func(key, value any) bool {
		next := value.(time.Time)
		if !next.IsZero() && !current.Before(next) {
			t.next.CompareAndDelete(key, next)
		}
		return true
	})
	if err := expire(ctx); err != nil {
		t.next.Delete(db)
		return err
	}
	t.next.Store(db, now().Add(systemChallengeExpiryInterval))
	return nil
}

func (s *Server) expireSystemChallenges(ctx context.Context) error {
	return systemChallengeExpiry.run(ctx, s.store, s.now, s.store.ExpireSystemChallenges)
}

func (s *Server) registerAdminSystem(group *gin.RouterGroup) {
	group.GET("/inbox/messages/:id/journey", s.adminAPIGetMessageJourney)
	group.GET("/inbox/journey", s.adminAPIGetJourneyByTraceID)
	group.GET("/system/sla", s.adminSystemSLA)
	group.POST("/accounts/:id/self-heal/probe", s.adminAccountSelfHealProbe)
	group.GET("/system/pacing", s.adminSystemPacing)
	group.PATCH("/accounts/:id/pacing", s.adminAccountPacing)
	group.GET("/system/resource-governance", s.adminResourceGovernance)
	group.PUT("/system/resource-governance/policy", s.adminResourceGovernancePolicy)
	group.POST("/system/resource-governance/prune", s.adminResourceGovernancePrune)
	group.GET("/system/migrations", s.adminSystemMigrations)
	group.GET("/system/metrics", s.adminSystemMetrics)
	group.GET("/system/self-check", s.adminSystemSelfCheck)
	group.GET("/system/version", s.adminSystemVersion)
	group.POST("/system/version/check", s.adminSystemVersion)
	group.PUT("/system/version/config", s.adminSystemVersionConfig)
	group.POST("/system/version/update", s.adminSystemVersionUpdate)
	group.POST("/system/version/rollback", s.adminSystemVersionRollback)
	group.GET("/system/self-test", s.adminSystemSelfCheck)
	group.GET("/system/egress-health", s.adminSystemEgressHealth)
	group.POST("/system/egress-health/reset", s.adminSystemResetEgressHealth)
	group.GET("/system/antiban", s.adminSystemAntiBanOverview)
	group.GET("/system/antiban/risk-graph", s.adminSystemAntiBanRiskGraph)
	group.PUT("/system/antiban/policy", s.adminSystemUpdateAntiBanPolicy)
	group.GET("/system/antiban/default-proxy", s.adminSystemGetDefaultProxy)
	group.PUT("/system/antiban/default-proxy", s.adminSystemUpdateDefaultProxy)
	group.POST("/system/antiban/default-proxy/test", s.adminSystemTestDefaultProxy)
	group.POST("/accounts/:id/risk/unfreeze", s.adminAccountRiskUnfreeze)
	group.POST("/accounts/:id/warmup/exempt", s.adminAccountWarmupExempt)
	group.POST("/accounts/:id/antiban/family-observe/clear", s.adminAccountFamilyObserveClear)
	group.GET("/system/key-rotation/status", s.adminSystemKeyRotationStatus)
	group.GET("/system/key-rotation/inventory", s.adminSystemKeyInventory)
	group.POST("/system/key-rotation/start", s.adminSystemKeyRotationStart)
	group.POST("/system/key-rotation/reject-unkeyed-tokens", s.adminSystemSetRejectUnkeyedTokens)
	group.POST("/system/key-rotation/retire-primary", s.adminSystemRetirePrimaryKey)
}

func (s *Server) adminSystemMigrations(c *gin.Context) {
	if !s.adminSystemPermission(c, false) {
		return
	}
	health, err := s.store.DatabaseHealth(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items, err := s.store.ListSchemaMigrationRevisions(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	healthy := health.UnifiedRevision == health.ExpectedRevision && health.AppliedSteps == health.ExpectedRevision
	for i, item := range items {
		healthy = healthy && item.Revision == i+1
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"dialect": health.Dialect, "schema_version": health.SchemaVersion, "unified_revision": health.UnifiedRevision, "expected_revision": health.ExpectedRevision, "healthy": healthy, "items": items})
}

func (s *Server) adminSystemPermission(c *gin.Context, keys bool) bool {
	c.Header("Cache-Control", "no-store")
	permission := adminPermissionView
	if keys {
		permission = adminPermissionManageKeys
	}
	return s.adminAPIRequireAccountPermission(c, 0, permission)
}

func systemDimension(value string, allowed ...string) string {
	for _, v := range allowed {
		if value == v {
			return v
		}
	}
	return "other"
}

func systemGroupCounts(input map[string]map[string]int64, keys, states []string) map[string]map[string]int64 {
	out := map[string]map[string]int64{}
	for key, counts := range input {
		k := systemDimension(key, keys...)
		if out[k] == nil {
			out[k] = map[string]int64{}
		}
		for state, n := range counts {
			out[k][systemDimension(state, states...)] += n
		}
	}
	return out
}

func systemMetricsDimensions(m store.SystemObservability) store.SystemObservability {
	m.Capabilities = systemGroupCounts(m.Capabilities, []string{"device_aps", "gsa_native", "family", "store", "icloud_plus", "account_web", "icloud_web", "mail_receiver"}, []string{"not_configured", "standby", "ready", "refreshing", "backoff", "action_required", "revoked"})
	m.Challenges = systemGroupCounts(m.Challenges, []string{"native_login", "device_onboard", "store_login", "family_member_add", "account_web", "icloud_web", "aps_approval", "circle_pairing"}, []string{"pending", "consumed", "approved", "denied", "expired", "failed"})
	m.ChallengesPending = map[string]int64{}
	for purpose, counts := range m.Challenges {
		m.ChallengesPending[purpose] = counts["pending"]
	}
	m.Jobs = systemGroupCounts(m.Jobs, []string{"session_restore", "aps_heartbeat", "device_registration", "business_snapshot", "aps_certificate_rotation", "native_session_renewal", "commerce_maintenance", "plus_snapshot"}, []string{"pending", "running", "completed", "failed", "cancelled"})
	connections := map[string]int64{}
	for state, n := range m.APSConnections {
		connections[systemDimension(state, "disconnected", "connecting", "connected", "error")] += n
	}
	m.APSConnections = connections
	recent := map[string]store.CapabilityRecent{}
	for key, r := range m.CapabilityRecent {
		k := systemDimension(key, "device_aps", "gsa_native", "family", "store", "icloud_plus", "account_web", "icloud_web", "mail_receiver")
		dest := recent[k]
		dest.Total += r.Total
		dest.Ready += r.Ready
		if r.LastSuccessAt != nil && (dest.LastSuccessAt == nil || dest.LastSuccessAt.Before(*r.LastSuccessAt)) {
			dest.LastSuccessAt = r.LastSuccessAt
		}
		if dest.Total > 0 {
			dest.ReadyRate = float64(dest.Ready) / float64(dest.Total)
		}
		recent[k] = dest
	}
	m.CapabilityRecent = recent
	return m
}

func systemJobTotals(jobs map[string]map[string]int64) map[string]int64 {
	totals := map[string]int64{"pending": 0, "running": 0, "completed": 0, "failed": 0, "cancelled": 0}
	for _, counts := range jobs {
		for status, n := range counts {
			totals[status] += n
		}
	}
	return totals
}

func (s *Server) adminSystemMetrics(c *gin.Context) {
	if s.writeCanceledAdminRead(c) || !s.adminSystemPermission(c, false) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	m, err := s.store.SystemObservability(ctx, nil)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	m = systemMetricsDimensions(m)
	egress := []applefamily.EgressSnapshot{}
	if s.familyService != nil {
		egress = s.familyService.EgressHealth()
	}
	open := int64(0)
	for _, e := range egress {
		if e.State == "open" {
			open++
		}
	}
	var nodes []applenative.SidecarNodeDiagnostics
	if cached := s.systemMaintenance.nodes.Load(); cached != nil {
		nodes = *cached
	}
	refresh := s.poolRefreshSnapshot()
	if s.writeCanceledAdminRead(c) {
		return
	}
	if c.Query("format") == "prometheus" || strings.Contains(c.GetHeader("Accept"), "text/plain") {
		metrics := systemPrometheus(m, open, nodes...) + fmt.Sprintf("icloud_pool_refresh_failures_total %d\n", refresh.FailuresTotal)
		c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(metrics))
		return
	}
	jobs := systemJobTotals(m.Jobs)
	jobs["queued_due"], jobs["scheduled_periodic"] = m.QueuedDue, m.ScheduledPeriodic
	writeAdminAPIData(c, http.StatusOK, gin.H{"pool_refresh": refresh, "pool_retirement": s.poolRetirementSnapshot(),
		"capabilities": m.Capabilities, "challenges": m.Challenges, "challenges_pending": m.ChallengesPending, "jobs": jobs, "jobs_by_type": m.Jobs, "aps": gin.H{"connections": m.APSConnections, "connected": m.APSConnections["connected"], "disconnected": m.APSConnections["disconnected"], "error": m.APSConnections["error"], "expiring_soon": m.APSCertExpiring30Days}, "purchases_unknown": m.PurchasesUnknown, "unattributed_pending": m.UnattributedPending, "egress_open_circuits": open, "sidecar_nodes": systemSidecarNodes(nodes), "mail_sync": s.mailSyncMetrics()})
}

func prometheusLabel(value string) string {
	return strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\"", "\\\"").Replace(value)
}

func systemPrometheus(m store.SystemObservability, open int64, nodes ...applenative.SidecarNodeDiagnostics) string {
	var lines []string
	for _, group := range []struct {
		name, label string
		values      map[string]map[string]int64
	}{
		{"icloud_capability_sessions", "capability", m.Capabilities}, {"icloud_auth_challenges", "purpose", m.Challenges}, {"icloud_account_jobs", "job_type", m.Jobs},
	} {
		for key, counts := range group.values {
			for state, n := range counts {
				lines = append(lines, fmt.Sprintf("%s{%s=\"%s\",status=\"%s\"} %d", group.name, group.label, prometheusLabel(key), prometheusLabel(state), n))
			}
		}
	}
	for state, n := range m.APSConnections {
		lines = append(lines, fmt.Sprintf("icloud_aps_connections{state=\"%s\"} %d", prometheusLabel(state), n))
	}
	lines = append(lines, fmt.Sprintf("icloud_aps_cert_expiring_30d %d", m.APSCertExpiring30Days), fmt.Sprintf("icloud_purchases_unknown %d", m.PurchasesUnknown), fmt.Sprintf("icloud_egress_open_circuits %d", open))
	if m.UnattributedPending != nil {
		lines = append(lines, fmt.Sprintf("icloud_unattributed_pending %d", *m.UnattributedPending))
	}
	var active, max, rss, starts, evictions, timeouts, healthy int64
	for _, node := range nodes {
		d := node.Diagnostics
		nodeHealthy := int64(0)
		if node.Healthy {
			nodeHealthy = 1
		}
		for name, n := range map[string]int64{"workers_active": d.ADIWorkersActive, "workers_max": d.ADIWorkersMax, "workers_rss_bytes": d.ADIWorkersRSSBytes, "starts_total": d.StartsTotal, "evictions_total": d.EvictionsTotal, "timeouts_total": d.TimeoutsTotal, "healthy": nodeHealthy} {
			lines = append(lines, fmt.Sprintf("icloud_sidecar_%s{node=\"%s\"} %d", name, prometheusLabel(node.Node), n))
		}
		active += d.ADIWorkersActive
		max += d.ADIWorkersMax
		rss += d.ADIWorkersRSSBytes
		starts += d.StartsTotal
		evictions += d.EvictionsTotal
		timeouts += d.TimeoutsTotal
		if node.Healthy {
			healthy++
		}
	}
	for name, n := range map[string]int64{"workers_active": active, "workers_max": max, "workers_rss_bytes": rss, "starts_total": starts, "evictions_total": evictions, "timeouts_total": timeouts, "healthy_nodes": healthy, "nodes": int64(len(nodes))} {
		lines = append(lines, fmt.Sprintf("icloud_sidecar_%s %d", name, n))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

func systemSidecarNodes(nodes []applenative.SidecarNodeDiagnostics) []gin.H {
	items := make([]gin.H, 0, len(nodes))
	for _, n := range nodes {
		d := n.Diagnostics
		items = append(items, gin.H{"node": n.Node, "healthy": n.Healthy, "status": systemDimension(n.Status, "ok", "healthy", "unavailable", "error"), "adi_workers_active": d.ADIWorkersActive, "adi_workers_max": d.ADIWorkersMax, "adi_workers_rss_bytes": d.ADIWorkersRSSBytes, "starts_total": d.StartsTotal, "evictions_total": d.EvictionsTotal, "timeouts_total": d.TimeoutsTotal})
	}
	return items
}

type systemCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type remoteSystemRuntimeHealth interface {
	RemoteRuntimeHealth(context.Context) (applefamily.RuntimeHealth, error)
}

type adminSystemKeyLifecycleService interface {
	KeyRotationStatus(context.Context) (applefamily.KeyRotationStatus, error)
	StartKeyRotation(context.Context, int64) (applefamily.KeyRotationStatus, error)
	KeyInventory(context.Context) (store.CiphertextKeyInventory, error)
	SetRejectUnkeyedTokens(context.Context, bool) (bool, error)
	RetirePrimaryMasterKey(context.Context) (store.CiphertextKeyInventory, error)
}

var _ adminSystemKeyLifecycleService = (*applefamily.Service)(nil)

func systemRemoteRuntime(ctx context.Context, service any, db store.RuntimeObservability) (applefamily.RuntimeHealth, error) {
	r := applefamily.RuntimeHealth{Mode: "remote", Running: db.OwnedAccounts > 0 || db.RecentJobs > 0, OwnedAccounts: db.OwnedAccounts, UnhealthyLeases: db.UnhealthyLeases}
	if remote, ok := service.(remoteSystemRuntimeHealth); ok {
		live, err := remote.RemoteRuntimeHealth(ctx)
		if err != nil {
			r.Running = false
			return r, err
		}
		r.Running = live.Running
		if live.OwnedAccounts > r.OwnedAccounts {
			r.OwnedAccounts = live.OwnedAccounts
		}
		if live.UnhealthyLeases > r.UnhealthyLeases {
			r.UnhealthyLeases = live.UnhealthyLeases
		}
	}
	return r, nil
}

func systemOverall(local, apple []systemCheck) string {
	status := "healthy"
	for _, check := range local {
		if check.Status == "unhealthy" {
			return "unhealthy"
		}
		if check.Status != "healthy" && check.Status != "idle" {
			status = "degraded"
		}
	}
	for _, check := range apple {
		if check.Status != "healthy" && check.Status != "idle" && check.Status != "standby" && !strings.HasPrefix(check.Status, "standby_") {
			status = "degraded"
		}
	}
	return status
}

func (s *Server) adminSystemSelfCheck(c *gin.Context) {
	if !s.adminSystemPermission(c, false) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	local := []systemCheck{}
	refresh := s.poolRefreshSnapshot()
	refreshState := "healthy"
	if refresh.ConsecutiveFailures >= 3 {
		refreshState = "degraded"
	} else if refresh.LastSuccessAt == nil && refresh.FailuresTotal == 0 {
		refreshState = "idle"
	}
	local = append(local, systemCheck{"pool_refresh", refreshState, fmt.Sprintf("连续失败 %d 次", refresh.ConsecutiveFailures)})
	retirement := s.poolRetirementSnapshot()
	local = append(local, systemCheck{"pool_retirement", retirement.Status, fmt.Sprintf("累计跳过 %d 项", retirement.SkippedTotal)})
	recent := []systemCheck{}
	requirements, requirementsErr := s.store.SystemRequirements(ctx)
	if requirementsErr != nil {
		local = append(local, systemCheck{"account_requirements", "unhealthy", "账号收件配置读取失败"})
	}
	keyringState := "healthy"
	if s.cipher == nil {
		keyringState = "unhealthy"
	} else {
		encrypted, e := s.cipher.Encrypt("system-self-check")
		if e != nil {
			keyringState = "unhealthy"
		} else {
			plain, e := s.cipher.Decrypt(encrypted)
			if e != nil || plain != "system-self-check" {
				keyringState = "unhealthy"
			}
		}
	}
	local = append(local, systemCheck{"keyring", keyringState, "当前活动密钥本地加解密"})
	tokenState := "healthy"
	if (s.cfg.DeviceSidecarURL != "" || len(s.cfg.DeviceSidecarNodes) > 0) && strings.TrimSpace(s.cfg.DeviceSidecarToken) == "" {
		tokenState = "unhealthy"
	}
	if s.cfg.DeviceRuntimeMode == "remote" && len(strings.TrimSpace(s.cfg.DeviceRuntimeToken)) < 32 {
		tokenState = "unhealthy"
	}
	local = append(local, systemCheck{"internal_tokens", tokenState, "内部服务令牌配置状态"})
	health, err := s.store.DatabaseHealth(ctx)
	if err != nil {
		local = append(local, systemCheck{"database", "unhealthy", "数据库连接或版本读取失败"})
	} else {
		local = append(local, systemCheck{"database", "healthy", fmt.Sprintf("%s schema %d", health.Dialect, health.SchemaVersion)})
	}
	nodes := []applenative.SidecarNodeDiagnostics{}
	runtime := applefamily.RuntimeHealth{}
	var runtimeDB *store.RuntimeObservability
	if s.familyService == nil {
		state := "idle"
		if requirements.RuntimeAccounts > 0 {
			state = "degraded"
		}
		local = append(local, systemCheck{"runtime", state, "服务尚未配置"})
	} else {
		runtime = s.familyService.RuntimeHealth()
		if s.cfg.DeviceRuntimeMode == "remote" {
			db, dbErr := s.store.RuntimeObservability(ctx)
			if dbErr != nil {
				local = append(local, systemCheck{"runtime_storage", "unhealthy", "远端租约及任务记录读取失败"})
				runtime = applefamily.RuntimeHealth{Mode: "remote"}
			} else {
				runtimeDB = &db
				var rpcErr error
				runtime, rpcErr = systemRemoteRuntime(ctx, s.familyService, db)
				if rpcErr != nil {
					local = append(local, systemCheck{"runtime_rpc", "unhealthy", "远端运行进程健康接口未响应"})
				}
			}
		}
		state := "healthy"
		if !runtime.Running && requirements.RuntimeAccounts > 0 {
			state = "degraded"
		}
		if runtime.UnhealthyLeases > 0 {
			state = "unhealthy"
		}
		local = append(local, systemCheck{"runtime", state, fmt.Sprintf("运行模式 %s；持有账号 %d；异常租约 %d", runtime.Mode, runtime.OwnedAccounts, runtime.UnhealthyLeases)})
		leaseState := "healthy"
		if runtime.UnhealthyLeases > 0 {
			leaseState = "unhealthy"
		}
		local = append(local, systemCheck{"account_leases", leaseState, fmt.Sprintf("异常租约 %d", runtime.UnhealthyLeases)})
		schedulerState := "healthy"
		if !runtime.Running && requirements.RuntimeAccounts > 0 {
			schedulerState = "degraded"
		}
		if runtimeDB != nil && runtimeDB.OverdueJobs > 0 {
			schedulerState = "degraded"
		}
		local = append(local, systemCheck{"scheduler", schedulerState, "账号调度器运行状态"})
		nodes, err = s.systemMaintenance.sidecarDiagnostics(ctx, s.now(), s.familyService.SidecarDiagnostics)
		if err != nil {
			local = append(local, systemCheck{"sidecar", "degraded", "节点诊断未能及时完成"})
		} else if len(nodes) == 0 {
			state := "idle"
			detail := "内嵌原生引擎（未外挂节点）"
			if strings.EqualFold(strings.TrimSpace(s.cfg.StoreHTTPTransport), "sidecar") && requirements.RuntimeAccounts > 0 {
				state = "degraded"
				detail = "已要求外挂节点但尚未配置"
			}
			local = append(local, systemCheck{"sidecar", state, detail})
		}
		for _, node := range nodes {
			state := "healthy"
			if !node.Healthy {
				state = "unhealthy"
			}
			local = append(local, systemCheck{"sidecar:" + node.Node, state, "本地节点诊断"})
		}
	}
	m, err := s.store.SystemObservability(ctx, nil)
	if err != nil {
		recent = append(recent, systemCheck{"apple_capabilities", "degraded", "近期持久记录读取失败"})
	}
	standbyDetails, standbyErr := s.store.StandbyCapabilitySummaries(ctx, s.now())
	standby := make(map[string]string, len(standbyDetails))
	for key, summary := range standbyDetails {
		standby[key] = summary.Status
	}
	if standbyErr != nil {
		recent = append(recent, systemCheck{"standby", "degraded", "冷备通道记录读取失败"})
	}
	if err == nil {
		m = systemMetricsDimensions(m)
		requiredStates, statesErr := s.store.RequiredCapabilityStates(ctx)
		if statesErr != nil {
			recent = append(recent, systemCheck{"required_capabilities", "degraded", "收件所需能力读取失败"})
		}
		if len(m.Capabilities) == 0 {
			recent = append(recent, systemCheck{"apple_capabilities", "idle", "尚无按需能力记录"})
		}
		for key, count := range requirements.Capabilities {
			if count > 0 && m.Capabilities[key] == nil {
				m.Capabilities[key] = map[string]int64{}
			}
		}
		keys := make([]string, 0, len(m.Capabilities))
		for key := range m.Capabilities {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if key == "store" || key == "icloud_plus" {
				counts := m.Capabilities[key]
				state := "standby"
				detail := "按需待命（开通 iCloud+、礼品卡充值或商务操作时自动连接）"
				if counts["action_required"]+counts["revoked"] > 0 {
					state = "standby_degraded"
					detail = "存在凭据受限或需解锁的账号，请检查账号登录凭据"
				}
				recent = append(recent, systemCheck{key, state, detail})
				continue
			}
			state := systemCapabilityStatus(requirements.Capabilities[key], requiredStates[key])
			detail := "按当前收件配置读取已保存能力状态"
			if requirements.Capabilities[key] == 0 {
				state = standby[key]
				if state == "" {
					state = "standby_unconfigured"
				}
				if state == "standby_degraded" {
					detail = "冷备失活或超过 72 小时未经确认"
				}
			}
			recent = append(recent, systemCheck{key, state, detail})
			if requirements.Capabilities[key] > 0 && standby[key] == "standby_degraded" {
				recent = append(recent, systemCheck{key + "_standby", standby[key], "其他主号的同一冷备通道失活或超过 72 小时未经确认"})
			}
		}
	}
	sla, err := s.systemDaySLA(ctx, s.now())
	if err != nil {
		local = append(local, systemCheck{"sla", "degraded", "24 小时可用率读取失败"})
	}
	keepalive, keepaliveErr := s.store.WebKeepaliveSummary(ctx, s.now())
	keepaliveStatus := "disabled"
	if keepaliveErr != nil {
		local = append(local, systemCheck{"web_keepalive", "degraded", "网页保活记录读取失败"})
		keepaliveStatus = "unavailable"
	} else if keepalive.TotalCount > 0 {
		keepaliveStatus = "degraded"
		if keepalive.ActiveCount == keepalive.TotalCount {
			keepaliveStatus = "active"
		} else if keepalive.ActiveCount > 0 {
			keepaliveStatus = "standby_ready"
		}
	}
	standbyDegradedCount := standbyWarnings(standby)
	overall := systemOverall(local, recent)
	posture := systemPosture(overall, standbyDegradedCount, sla.Status == "warning")
	configWarnings := s.systemSelfCheckWarnings()
	writeAdminAPIData(c, http.StatusOK, gin.H{"overall_status": overall, "posture_level": posture, "standby_degraded_count": standbyDegradedCount, "warnings": configWarnings, "sla_warning": sla.Status == "warning", "web_keepalive_active_count": keepalive.ActiveCount, "web_keepalive_total_count": keepalive.TotalCount, "web_keepalive_status": keepaliveStatus, "web_keepalive_pending_accounts": keepalive.PendingAccounts, "local_infrastructure": local, "apple_recent": capabilityChecks(recent, standbyDetails), "apple_capabilities_recent": m.CapabilityRecent, "database": health, "runtime": runtime, "runtime_storage": runtimeDB, "sidecar_nodes": systemSidecarNodes(nodes)})
}

type systemConfigWarning struct {
	Category string `json:"category"`
	Code     string `json:"code"`
	Path     string `json:"path,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
}

func (s *Server) systemSelfCheckWarnings() []systemConfigWarning {
	out := make([]systemConfigWarning, 0)
	for _, issue := range config.AuditSecretFilePermissions(s.cfg) {
		out = append(out, systemConfigWarning{
			Category: "secret_file_permissions",
			Code:     "secret_file_permissions_too_open",
			Path:     issue.Path,
			Mode:     issue.Mode,
			Message:  issue.Message,
		})
	}
	for _, item := range config.AuditSecurityConfigWarnings(s.cfg) {
		out = append(out, systemConfigWarning{
			Category: "security_config",
			Code:     item.Code,
			Message:  item.Message,
			Detail:   item.Detail,
		})
	}
	return out
}

func systemCapabilityStatus(required int, counts map[string]int64) string {
	if required == 0 {
		if counts["action_required"]+counts["revoked"]+counts["backoff"] > 0 {
			return "standby_degraded"
		}
		return "idle"
	}
	if counts["ready"] < int64(required) {
		return "degraded"
	}
	return "healthy"
}

func (s *Server) adminSystemEgressHealth(c *gin.Context) {
	if !s.adminSystemPermission(c, false) {
		return
	}
	items := []applefamily.EgressSnapshot{}
	if s.familyService != nil {
		items = s.familyService.EgressHealth()
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items})
}

type antiBanFrozenAccountView struct {
	domain.AccountRiskState
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
}

func (s *Server) adminSystemAntiBanOverview(c *gin.Context) {
	if !s.adminSystemPermission(c, false) {
		return
	}
	if s.familyService == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	overview, err := s.familyService.AntiBanOverview(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	activeBreakers := overview.ActiveBreakers
	if activeBreakers == nil {
		activeBreakers = []applefamily.EgressSnapshot{}
	}
	frozenViews := make([]antiBanFrozenAccountView, 0, len(overview.FrozenAccounts))
	for _, st := range overview.FrozenAccounts {
		item := antiBanFrozenAccountView{AccountRiskState: st}
		item.Email, item.Name = overview.FrozenAccountLabel(st.AccountID)
		frozenViews = append(frozenViews, item)
	}
	protections := overview.Protections
	if protections == nil {
		protections = map[string]bool{}
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"policy":                      overview.Policy,
		"panic_stop":                  overview.Policy.PanicStop,
		"active_breakers":             activeBreakers,
		"egress_breakers":             activeBreakers,
		"frozen_accounts":             frozenViews,
		"direct_shared_account_count": overview.DirectSharedAccountCount,
		"direct_shared_count":         overview.DirectSharedAccountCount,
		"protections":                 protections,
		"risk_graph":                  overview.RiskGraph,
		"tls_profile":                 overview.TLSProfile,
		"default_proxy":               s.buildSystemDefaultProxyDTO(c.Request.Context()),
		"baseline": gin.H{
			"direct_shared_account_count": overview.DirectSharedAccountCount,
			"active_breaker_count":        len(activeBreakers),
			"frozen_account_count":        len(frozenViews),
			"dedicated_proxy_required":    overview.Policy.RequireDedicatedProxy,
			"shared_fallback_disabled":    true,
			"tls_profile":                 overview.TLSProfile,
			"warmup_enabled":              overview.Policy.WarmupEnabled,
			"protections":                 protections,
		},
	})
}

func (s *Server) adminSystemAntiBanRiskGraph(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminSystemPermission(c, false) {
		return
	}
	if s.familyService == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	graph, err := s.familyService.AntiBanRiskGraph(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, graph)
}

func (s *Server) adminSystemUpdateAntiBanPolicy(c *gin.Context) {
	if !s.adminSystemPermission(c, true) {
		return
	}
	input := domain.DefaultAntiBanPolicy()
	if s.familyService != nil {
		input = s.familyService.AntiBanPolicy(c.Request.Context())
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	admin := mustSession(c)
	if s.familyService == nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "antiban_policy_update", "system", domain.SystemSettingKeyAntiBanPolicy, "failed", "service_unavailable")
		}
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	updated, err := s.familyService.UpdateAntiBanPolicy(c.Request.Context(), input, admin.Username)
	if err != nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "antiban_policy_update", "system", domain.SystemSettingKeyAntiBanPolicy, "failed", "update_error")
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if updated.PanicStop {
		s.triggerPanicStopShutdown(c.Request.Context())
	}
	detail := fmt.Sprintf(
		"panic_stop=%t require_dedicated_proxy=%t threshold=%d window_sec=%d cooldown_sec=%d spacing_ms=%d cross_spacing_ms=%d block_cross_region=%t block_datacenter=%t warmup=%t stage0=%dh/%d stage1=%dh/%d reprovision_limit=%d",
		updated.PanicStop, updated.RequireDedicatedProxy, updated.EgressCascadeThreshold,
		updated.EgressCascadeWindowSec, updated.EgressCooldownSec, updated.SensitiveOpMinSpacingMs,
		updated.EgressCrossAccountSpacingMs, updated.BlockCrossRegionSensitive, updated.BlockDatacenterSensitive,
		updated.WarmupEnabled, updated.WarmupStage0Hours, updated.WarmupStage0HourlyLimit,
		updated.WarmupStage1Hours, updated.WarmupStage1HourlyLimit, updated.ReprovisionDailyLimit,
	)
	if s.store != nil {
		s.audit(c, &admin.AdminID, admin.Username, "antiban_policy_update", "system", domain.SystemSettingKeyAntiBanPolicy, "success", detail)
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"policy":                          updated,
		"panic_stop":                      updated.PanicStop,
		"panic_stop_reason":               updated.PanicStopReason,
		"require_dedicated_proxy":         updated.RequireDedicatedProxy,
		"egress_cascade_threshold":        updated.EgressCascadeThreshold,
		"egress_cascade_window_sec":       updated.EgressCascadeWindowSec,
		"egress_cooldown_sec":             updated.EgressCooldownSec,
		"sensitive_op_min_spacing_ms":     updated.SensitiveOpMinSpacingMs,
		"egress_cross_account_spacing_ms": updated.EgressCrossAccountSpacingMs,
		"block_cross_region_sensitive":    updated.BlockCrossRegionSensitive,
		"block_datacenter_sensitive":      updated.BlockDatacenterSensitive,
		"warmup_enabled":                  updated.WarmupEnabled,
		"warmup_stage0_hours":             updated.WarmupStage0Hours,
		"warmup_stage0_hourly_limit":      updated.WarmupStage0HourlyLimit,
		"warmup_stage1_hours":             updated.WarmupStage1Hours,
		"warmup_stage1_hourly_limit":      updated.WarmupStage1HourlyLimit,
		"reprovision_daily_limit":         updated.ReprovisionDailyLimit,
	})
}

func (s *Server) triggerPanicStopShutdown(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	targets := make([]any, 0, 4)
	if s.familyService != nil {
		targets = append(targets, s.familyService)
	}
	if s.mailSyncObserver != nil {
		targets = append(targets, s.mailSyncObserver)
	}
	if s.accountSyncReader != nil {
		targets = append(targets, s.accountSyncReader)
	}
	if hme := s.hmeSyncSnapshot(); hme != nil {
		targets = append(targets, hme)
	}
	invokeCancelAPS := func(v any) {
		switch t := v.(type) {
		case interface{ CancelAllAPSWorkers() }:
			t.CancelAllAPSWorkers()
		case interface{ CancelAllAPSWorkers() int }:
			t.CancelAllAPSWorkers()
		case interface{ CancelAllAPSWorkers(context.Context) }:
			t.CancelAllAPSWorkers(ctx)
		case interface{ CancelAllAPSWorkers(context.Context) int }:
			t.CancelAllAPSWorkers(ctx)
		}
	}
	invokeEvictIdle := func(v any) {
		switch t := v.(type) {
		case interface{ EvictAllIdleConnections() }:
			t.EvictAllIdleConnections()
		case interface{ EvictAllIdleConnections() int }:
			t.EvictAllIdleConnections()
		case interface{ EvictAllIdleConnections(context.Context) }:
			t.EvictAllIdleConnections(ctx)
		case interface{ EvictAllIdleConnections(context.Context) int }:
			t.EvictAllIdleConnections(ctx)
		}
	}
	seen := make([]any, 0, len(targets))
	for _, target := range targets {
		dup := false
		if t := reflect.TypeOf(target); t != nil && t.Comparable() {
			for _, prev := range seen {
				if pt := reflect.TypeOf(prev); pt != nil && pt.Comparable() && prev == target {
					dup = true
					break
				}
			}
		}
		if dup {
			continue
		}
		seen = append(seen, target)
		invokeCancelAPS(target)
		invokeEvictIdle(target)
	}
	s.evictDefaultEgressRuntime(ctx)
}

func (s *Server) adminSystemResetEgressHealth(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageAccount) {
		return
	}
	var input struct {
		Fingerprint string `json:"fingerprint"`
		All         bool   `json:"all"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	fingerprint := strings.TrimSpace(input.Fingerprint)
	if !input.All && fingerprint == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请指定出口指纹或选择解除全部熔断")
		return
	}
	admin := mustSession(c)
	target := fingerprint
	if input.All {
		target = "all"
	}
	if s.familyService == nil {
		s.audit(c, &admin.AdminID, admin.Username, "egress_breaker_reset", "system", target, "failed", "service_unavailable")
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	resetCount := s.familyService.ResetEgressBreaker(fingerprint, input.All)
	items := s.familyService.EgressHealth()
	if items == nil {
		items = []applefamily.EgressSnapshot{}
	}
	active := make([]applefamily.EgressSnapshot, 0, len(items))
	for _, snap := range items {
		if snap.State != "closed" || snap.TrippedByRisk {
			active = append(active, snap)
		}
	}
	s.audit(c, &admin.AdminID, admin.Username, "egress_breaker_reset", "system", target, "success", fmt.Sprintf("all=%t reset_count=%d", input.All, resetCount))
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"reset_count":     resetCount,
		"all":             input.All,
		"fingerprint":     fingerprint,
		"items":           items,
		"active_breakers": active,
	})
}

func (s *Server) adminAccountRiskUnfreeze(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	if _, err := s.store.GetAccount(c.Request.Context(), id); err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if s.familyService == nil {
		s.auditICloudPlus(c, id, "account_risk_unfreeze", "failed")
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	if err := s.familyService.UnfreezeAccountRisk(c.Request.Context(), id); err != nil {
		s.auditICloudPlus(c, id, "account_risk_unfreeze", "failed")
		s.writeAdminAPIInternalError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "account_risk_unfreeze", "success")
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"account_id": id,
		"unfrozen":   true,
	})
}

func (s *Server) adminAccountWarmupExempt(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	if s.store != nil {
		if _, err := s.store.GetAccount(c.Request.Context(), id); err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
	}
	var input struct {
		Exempt bool   `json:"exempt"`
		Reason string `json:"reason"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	reason := strings.TrimSpace(input.Reason)
	if utf8.RuneCountInString(reason) > 200 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "豁免原因不能超过 200 个字符")
		return
	}
	admin := mustSession(c)
	accountIDStr := strconv.FormatInt(id, 10)
	if s.familyService == nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "account_warmup_exempt", "account", accountIDStr, "failed", "service_unavailable")
		}
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	status, err := s.familyService.SetAccountWarmupExemption(c.Request.Context(), id, input.Exempt, reason, admin.Username)
	if err != nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "account_warmup_exempt", "account", accountIDStr, "failed", "update_error")
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if status.Exempt || status.Stage >= domain.WarmupStageSteady {
		if resolver := adminCreationPolicyResolver(s); resolver != nil {
			now := time.Now().UTC()
			if s.now != nil {
				now = s.now().UTC()
			}
			if eff, effErr := resolver.ResolveEffectiveCreationPolicy(c.Request.Context(), id, now); effErr == nil && eff.HourlyLimit() > 0 {
				status.HourlyLimit = eff.HourlyLimit()
			}
		}
	}
	detail := fmt.Sprintf("exempt=%t", input.Exempt)
	if reason != "" {
		detail += " reason=" + reason
	}
	if s.store != nil {
		s.audit(c, &admin.AdminID, admin.Username, "account_warmup_exempt", "account", accountIDStr, "success", detail)
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"account_id": id,
		"warmup":     status,
	})
}

func (s *Server) adminAccountFamilyObserveClear(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	if s.store != nil {
		if _, err := s.store.GetAccount(c.Request.Context(), id); err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
	}
	admin := mustSession(c)
	accountID := strconv.FormatInt(id, 10)
	if s.familyService == nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "account_family_observe_clear", "account", accountID, "failed", "service_unavailable")
		}
		writeAdminAPIError(c, http.StatusServiceUnavailable, "NATIVE_AUTH_UNAVAILABLE", "Apple 原生连接尚未就绪")
		return
	}
	if err := s.familyService.ClearFamilyRiskObservation(c.Request.Context(), id); err != nil {
		if s.store != nil {
			s.audit(c, &admin.AdminID, admin.Username, "account_family_observe_clear", "account", accountID, "failed", "clear_error")
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if s.store != nil {
		s.audit(c, &admin.AdminID, admin.Username, "account_family_observe_clear", "account", accountID, "success", "")
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"account_id": id,
		"cleared":    true,
	})
}

type keyRotationLifecycleJob struct {
	*applefamily.KeyRotationJobStatus
	StartedAt *time.Time `json:"started_at,omitempty"`
}

func keyRotationJobLifecycleDTO(job *applefamily.KeyRotationJobStatus) *keyRotationLifecycleJob {
	clean := keyRotationJobDTO(job)
	if clean == nil {
		return nil
	}
	result := &keyRotationLifecycleJob{KeyRotationJobStatus: clean}
	if !clean.StartedAt.IsZero() {
		result.StartedAt = &clean.StartedAt
	}
	return result
}

func keyRotationStatusLifecycleDTO(status applefamily.KeyRotationStatus) gin.H {
	result := keyRotationStatusDTO(status)
	result["job"] = keyRotationJobLifecycleDTO(status.Job)
	return result
}

func (s *Server) adminSystemKeyRotationStatus(c *gin.Context) {
	if !s.adminSystemPermission(c, true) {
		return
	}
	if s.familyService != nil {
		job, err := s.familyService.KeyRotationStatus(c.Request.Context())
		if err != nil {
			s.adminSystemRotationError(c, err)
			return
		}
		writeAdminAPIData(c, http.StatusOK, keyRotationStatusLifecycleDTO(job))
		return
	}
	writeAdminAPIError(c, http.StatusServiceUnavailable, "KEY_ROTATION_UNAVAILABLE", "换钥服务尚未配置")
}

func (s *Server) adminSystemKeyRotationStart(c *gin.Context) {
	if !s.adminSystemPermission(c, true) {
		return
	}
	var input struct{}
	if !decodeAdminAPIJSON(c, &input) {
		s.auditICloudPlus(c, 0, "key_rotation_start", "failed")
		return
	}
	if s.familyService == nil {
		s.auditICloudPlus(c, 0, "key_rotation_start", "failed")
		writeAdminAPIError(c, http.StatusServiceUnavailable, "KEY_ROTATION_UNAVAILABLE", "换钥服务尚未配置")
		return
	}
	job, err := s.familyService.StartKeyRotation(c.Request.Context(), mustSession(c).AdminID)
	if err != nil {
		s.auditICloudPlus(c, 0, "key_rotation_start", "failed")
		s.adminSystemRotationError(c, err)
		return
	}
	s.auditICloudPlus(c, 0, "key_rotation_start", "success")
	writeAdminAPIData(c, http.StatusAccepted, keyRotationStatusLifecycleDTO(job))
}

func (s *Server) adminSystemKeyInventory(c *gin.Context) {
	if !s.adminSystemPermission(c, true) {
		return
	}
	if s.familyService == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "KEY_ROTATION_UNAVAILABLE", "换钥服务尚未配置")
		return
	}
	inv, err := s.familyService.KeyInventory(c.Request.Context())
	if err != nil {
		s.adminSystemRotationError(c, err)
		return
	}
	status, err := s.familyService.KeyRotationStatus(c.Request.Context())
	if err != nil {
		s.adminSystemRotationError(c, err)
		return
	}
	stage, gates := systemKeyCutover(status, inv)
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"source":                           "keyring_configured",
		"key_source":                       "keyring_configured",
		"active_key_id":                    diagnosticKeyID(status.ActiveKeyID),
		"loaded_key_ids":                   keyRotationStatusDTO(status)["loaded_key_ids"],
		"v2_write_enabled":                 status.V2WriteEnabled,
		"reject_unkeyed_tokens":            status.RejectUnkeyedTokens,
		"configured_v2_write_enabled":      s.cfg.EnableV2CryptoWrites,
		"configured_reject_unkeyed_tokens": s.cfg.RejectUnkeyedTokens,
		"cutover_stage":                    stage,
		"gates":                            gates,
		"job":                              keyRotationJobLifecycleDTO(status.Job),
		"inventory":                        keyInventoryDTO(inv),
	})
}

func systemKeyCutover(status applefamily.KeyRotationStatus, inv store.CiphertextKeyInventory) (string, gin.H) {
	covered := inv.LegacyEnvelopeCount == 0 && inv.UnkeyedCount == 0 && inv.CorruptCount == 0
	stage := "stage4_primary_retired"
	switch {
	case !status.V2WriteEnabled:
		stage = "stage0_v1_compat"
	case inv.LegacyEnvelopeCount > 0 || inv.UnkeyedCount > 0 || inv.CorruptCount > 0:
		stage = "stage1_v2_reencrypting"
	case covered && !status.RejectUnkeyedTokens:
		stage = "stage2_v2_covered"
	case covered && status.RejectUnkeyedTokens && (inv.PrimaryCount > 0 || status.ActiveKeyID == secure.PrimaryKeyID || inv.BoundKeyID == "" || inv.BoundKeyID == secure.PrimaryKeyID):
		stage = "stage3_strict_keyed"
	}
	gates := gin.H{
		"can_start_reencrypt":       status.V2WriteEnabled && (status.Job == nil || (status.Job.Status != "running" && status.Job.Status != "queued")),
		"can_reject_unkeyed_tokens": status.V2WriteEnabled && covered,
		"can_retire_primary": status.V2WriteEnabled && status.RejectUnkeyedTokens && inv.ReadyToRetirePrimary &&
			status.ActiveKeyID != "" && status.ActiveKeyID != secure.PrimaryKeyID,
	}
	return stage, gates
}

func (s *Server) adminSystemSetRejectUnkeyedTokens(c *gin.Context) {
	if !s.adminSystemPermission(c, true) {
		return
	}
	var input struct {
		Reject bool `json:"reject"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		s.auditICloudPlus(c, 0, "key_rotation_reject_unkeyed_tokens", "failed")
		return
	}
	if s.familyService == nil {
		s.auditICloudPlus(c, 0, "key_rotation_reject_unkeyed_tokens", "failed")
		writeAdminAPIError(c, http.StatusServiceUnavailable, "KEY_ROTATION_UNAVAILABLE", "换钥服务尚未配置")
		return
	}
	reject, err := s.familyService.SetRejectUnkeyedTokens(c.Request.Context(), input.Reject)
	if err != nil {
		s.auditICloudPlus(c, 0, "key_rotation_reject_unkeyed_tokens", "failed")
		s.adminSystemRotationError(c, err)
		return
	}
	if s.cfg.RejectUnkeyedTokens && !reject {
		reject = true
		if s.cipher != nil {
			s.cipher.SetRejectUnkeyedTokens(true)
		}
	}
	s.auditICloudPlus(c, 0, "key_rotation_reject_unkeyed_tokens", "success")
	writeAdminAPIData(c, http.StatusOK, gin.H{"reject_unkeyed_tokens": reject})
}

func (s *Server) adminSystemRetirePrimaryKey(c *gin.Context) {
	if !s.adminSystemPermission(c, true) {
		return
	}
	var input struct{}
	if !decodeAdminAPIJSON(c, &input) {
		s.auditICloudPlus(c, 0, "key_rotation_retire_primary", "failed")
		return
	}
	if s.familyService == nil {
		s.auditICloudPlus(c, 0, "key_rotation_retire_primary", "failed")
		writeAdminAPIError(c, http.StatusServiceUnavailable, "KEY_ROTATION_UNAVAILABLE", "换钥服务尚未配置")
		return
	}
	inv, err := s.familyService.RetirePrimaryMasterKey(c.Request.Context())
	if err != nil {
		s.auditICloudPlus(c, 0, "key_rotation_retire_primary", "failed")
		if errors.Is(err, store.ErrPrimaryKeyRetirementBlocked) {
			writeErrorEnvelopeEx(c, http.StatusConflict, "PRIMARY_KEY_RETIREMENT_BLOCKED", "旧主密钥仍有残留引用或尚未启用无标识派生令牌拦截，禁止退役", errorEnvelopeOptions{Data: gin.H{"inventory": keyInventoryDTO(inv)}})
			return
		}
		s.adminSystemRotationError(c, err)
		return
	}
	s.auditICloudPlus(c, 0, "key_rotation_retire_primary", "success")
	writeAdminAPIData(c, http.StatusOK, gin.H{"inventory": keyInventoryDTO(inv)})
}

func (s *Server) adminSystemRotationError(c *gin.Context, err error) {
	if errors.Is(err, applefamily.ErrKeyRotationUnavailable) {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "KEY_ROTATION_UNAVAILABLE", "换钥服务尚未配置")
		return
	}
	if errors.Is(err, applefamily.ErrKeyRotationV2WriteDisabled) {
		writeAdminAPIError(c, http.StatusConflict, "V2_CRYPTO_WRITES_DISABLED", "请先启用新版加密写入并确认双读过渡服务就绪，再执行密钥轮换或退役")
		return
	}
	if errors.Is(err, store.ErrPrimaryKeyRetirementBlocked) {
		writeAdminAPIError(c, http.StatusConflict, "PRIMARY_KEY_RETIREMENT_BLOCKED", "旧主密钥已退役或仍有残留引用，禁止该操作")
		return
	}
	if errors.Is(err, applefamily.ErrKeyRotationTargetChanged) {
		writeAdminAPIError(c, http.StatusConflict, "KEY_ROTATION_TARGET_CHANGED", "活动密钥已更新，请重新发起")
		return
	}
	if errors.Is(err, store.ErrKeyRotationConflict) {
		writeAdminAPIError(c, http.StatusConflict, "KEY_ROTATION_CONFLICT", "已有换钥任务或进度已更新")
		return
	}
	if errors.Is(err, store.ErrKeyRotationInput) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "换钥参数无效")
		return
	}
	writeAdminAPIError(c, http.StatusInternalServerError, "KEY_ROTATION_FAILED", "密钥轮换服务暂时异常")
}
