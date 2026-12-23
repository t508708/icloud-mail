package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type recordedGovernanceAudit struct {
	adminID      int64
	username     string
	action       string
	resourceType string
	resourceID   string
	result       string
	detail       string
}

type fakeResourceGovernanceStore struct {
	policy         domain.MailArchivePolicy
	archive        store.ArchiveGovernanceSummary
	pool           store.DashboardPoolStats
	usage          []store.PoolUsageSnapshot
	saveErr        error
	archiveErr     error
	pruneErr       error
	lastAdminID    int64
	lastSaveInput  domain.MailArchivePolicyInput
	lastPruneDays  int
	saveCalls      int
	pruneCalls     int
	archiveInvalid bool
	audits         []recordedGovernanceAudit
	callOrder      []string
}

func (f *fakeResourceGovernanceStore) RecordAudit(adminID *int64, username, action, resourceType, resourceID, result, detail string) {
	f.callOrder = append(f.callOrder, "audit")
	var id int64
	if adminID != nil {
		id = *adminID
	}
	f.audits = append(f.audits, recordedGovernanceAudit{
		adminID:      id,
		username:     username,
		action:       action,
		resourceType: resourceType,
		resourceID:   resourceID,
		result:       result,
		detail:       detail,
	})
}

func (f *fakeResourceGovernanceStore) GetMailArchivePolicy(context.Context) (domain.MailArchivePolicy, error) {
	return f.policy, nil
}

func (f *fakeResourceGovernanceStore) SaveMailArchivePolicy(_ context.Context, input domain.MailArchivePolicyInput, adminID int64) (domain.MailArchivePolicy, error) {
	f.callOrder = append(f.callOrder, "save")
	f.saveCalls++
	f.lastAdminID = adminID
	f.lastSaveInput = input
	if f.saveErr != nil {
		return f.policy, f.saveErr
	}
	next := f.policy.Apply(input)
	if err := next.Validate(); err != nil {
		return next, err
	}
	next.UpdatedAt = time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC)
	f.policy = next
	f.archive.Configured = true
	f.archive.MaxBytes = next.DiskLimitBytes
	f.archive.RetentionDays = next.DiskRetentionDays
	f.archiveInvalid = true
	return next, nil
}

func (f *fakeResourceGovernanceStore) ArchiveGovernance(context.Context) (store.ArchiveGovernanceSummary, error) {
	f.callOrder = append(f.callOrder, "archive")
	if f.archiveErr != nil {
		return store.ArchiveGovernanceSummary{}, f.archiveErr
	}
	return f.archive, nil
}

func (f *fakeResourceGovernanceStore) PoolDashboardStats(context.Context) (store.DashboardPoolStats, error) {
	return f.pool, nil
}

func (f *fakeResourceGovernanceStore) PoolResourceUsage(context.Context, string, int, time.Time) ([]store.PoolUsageSnapshot, error) {
	return f.usage, nil
}

func (f *fakeResourceGovernanceStore) RunManualArchivePrune(_ context.Context, days int, _ time.Time) (int64, int64, error) {
	f.pruneCalls++
	f.lastPruneDays = days
	if f.pruneErr != nil {
		return 0, 0, f.pruneErr
	}
	f.archiveInvalid = true
	return 7, 4096, nil
}

func newResourceGovernanceTestRouter(s *Server, adminID int64, snapshot *adminGrantSnapshot) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/admin/api/v1")
	g.Use(func(c *gin.Context) {
		c.Set(sessionKey, domain.Session{AdminID: adminID, Username: "ops-admin"})
		if snapshot != nil {
			cp := *snapshot
			cp.adminID = adminID
			c.Set(adminGrantSnapshotKey, &cp)
		}
		c.Next()
	})
	s.registerAdminSystem(g)
	return r
}

func TestResourceGovernanceRoutePolicyAndLabels(t *testing.T) {
	cases := []struct {
		method string
		route  string
		perm   string
	}{
		{http.MethodGet, "/system/resource-governance", adminPermissionView},
		{http.MethodPut, "/system/resource-governance/policy", adminPermissionManageAccount},
		{http.MethodPost, "/system/resource-governance/prune", adminPermissionManageAccount},
	}
	for _, tc := range cases {
		p := adminResourceRoutePolicy(tc.method, tc.route)
		if !p.global || !slices.Equal(p.permissions, []string{tc.perm}) {
			t.Fatalf("%s %s route policy mismatch: %+v", tc.method, tc.route, p)
		}
	}
	if got := additionalHTTPOperation("/system/resource-governance/policy", http.MethodPut); got == "" {
		t.Fatalf("missing operation label for PUT /system/resource-governance/policy")
	}
	for _, action := range []string{"archive.policy_update", "archive.prune"} {
		zh, en := auditActionLabels(action)
		if zh == "系统操作" || en == "System operation" {
			t.Fatalf("missing auditActionLabels for %s: zh=%q en=%q", action, zh, en)
		}
	}
}

func TestResourceGovernanceGETIncludesPolicyAndZeroDiskLimit(t *testing.T) {
	fixedNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	policy := domain.DefaultMailArchivePolicy(0, 30)
	policy.UpdatedAt = fixedNow
	mock := &fakeResourceGovernanceStore{
		policy: policy,
		archive: store.ArchiveGovernanceSummary{
			Configured:    true,
			MaxBytes:      0,
			UsedBytes:     2048,
			RetentionDays: 30,
		},
	}
	s := &Server{
		now:                func() time.Time { return fixedNow },
		logger:             slog.New(slog.DiscardHandler),
		resourceGovernance: mock,
	}
	router := newResourceGovernanceTestRouter(s, 11, newRestrictedSnapshot(adminPermissionView))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/resource-governance", nil)
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /system/resource-governance status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected Cache-Control=no-store, got %q", got)
	}

	var resp struct {
		Data struct {
			Policy  map[string]any `json:"policy"`
			Archive struct {
				Configured bool  `json:"configured"`
				MaxBytes   int64 `json:"max_bytes"`
				UsedBytes  int64 `json:"used_bytes"`
			} `json:"archive"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	requiredKeys := []string{
		"auto_cleanup_enabled",
		"disk_limit_bytes",
		"disk_retention_days",
		"metadata_retention_days",
		"keep_latest_per_alias",
		"clear_evicted_search_body",
		"batch_job_retention_days",
		"unattributed_retention_days",
		"orphan_file_gc_enabled",
		"updated_at",
	}
	for _, k := range requiredKeys {
		if _, ok := resp.Data.Policy[k]; !ok {
			t.Fatalf("missing policy key %q in GET /system/resource-governance response: %v", k, resp.Data.Policy)
		}
	}
	if !resp.Data.Archive.Configured || resp.Data.Archive.MaxBytes != 0 {
		t.Fatalf("expected archive configured=true max_bytes=0 when disk_limit_bytes=0, got %+v", resp.Data.Archive)
	}
}

func TestResourceGovernancePUTPolicyAuthValidationCacheAndResponse(t *testing.T) {
	fixedNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	base := domain.DefaultMailArchivePolicy(256<<20, 30)
	base.UpdatedAt = fixedNow

	// 1. Missing manage_account permission -> 403.
	mock := &fakeResourceGovernanceStore{policy: base}
	s := &Server{now: func() time.Time { return fixedNow }, logger: slog.New(slog.DiscardHandler), resourceGovernance: mock}
	viewOnlyRouter := newResourceGovernanceTestRouter(s, 9, newRestrictedSnapshot(adminPermissionView))
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/resource-governance/policy", bytes.NewBufferString(`{"disk_limit_bytes":0}`))
	req.Header.Set("Content-Type", "application/json")
	viewOnlyRouter.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without manage_account, got %d body=%s", w.Code, w.Body.String())
	}

	// 2. Out-of-range value -> 400 VALIDATION_FAILED.
	adminRouter := newResourceGovernanceTestRouter(s, 42, newRestrictedSnapshot(adminPermissionView, adminPermissionManageAccount))
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/resource-governance/policy", bytes.NewBufferString(`{"disk_limit_bytes":1024}`))
	req.Header.Set("Content-Type", "application/json")
	adminRouter.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range disk_limit_bytes, got %d body=%s", w.Code, w.Body.String())
	}
	var errResp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil || errResp.Error.Code != "VALIDATION_FAILED" {
		t.Fatalf("expected VALIDATION_FAILED error code, got %s", w.Body.String())
	}

	// 3. Real DB error must return 500 rather than 400.
	mock.saveErr = errors.New("postgres connection lost")
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/resource-governance/policy", bytes.NewBufferString(`{"disk_limit_bytes":0}`))
	req.Header.Set("Content-Type", "application/json")
	adminRouter.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on DB failure, got %d body=%s", w.Code, w.Body.String())
	}
	mock.saveErr = nil

	// 4. Valid update passes session.AdminID, invalidates cache, and returns {policy, archive}.
	body := `{"auto_cleanup_enabled":false,"disk_limit_bytes":0,"disk_retention_days":15,"metadata_retention_days":90,"keep_latest_per_alias":10,"clear_evicted_search_body":false,"batch_job_retention_days":60,"unattributed_retention_days":21,"orphan_file_gc_enabled":false}`
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/resource-governance/policy", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	adminRouter.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid PUT policy, got %d body=%s", w.Code, w.Body.String())
	}
	if mock.lastAdminID != 42 || !mock.archiveInvalid {
		t.Fatalf("expected adminID=42 and cache invalidated, got adminID=%d invalidated=%v", mock.lastAdminID, mock.archiveInvalid)
	}
	var okResp struct {
		Data struct {
			Policy  domain.MailArchivePolicy       `json:"policy"`
			Archive store.ArchiveGovernanceSummary `json:"archive"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &okResp); err != nil {
		t.Fatalf("unmarshal PUT policy response: %v", err)
	}
	if okResp.Data.Policy.AutoCleanupEnabled || okResp.Data.Policy.DiskLimitBytes != 0 ||
		okResp.Data.Policy.DiskRetentionDays != 15 || okResp.Data.Policy.MetadataRetentionDays != 90 ||
		okResp.Data.Policy.KeepLatestPerAlias != 10 || okResp.Data.Policy.ClearEvictedSearchBody ||
		okResp.Data.Policy.BatchJobRetentionDays != 60 || okResp.Data.Policy.UnattributedRetentionDays != 21 ||
		okResp.Data.Policy.OrphanFileGCEnabled {
		t.Fatalf("unexpected returned policy: %+v", okResp.Data.Policy)
	}
	if !okResp.Data.Archive.Configured || okResp.Data.Archive.MaxBytes != 0 || okResp.Data.Archive.RetentionDays != 15 {
		t.Fatalf("unexpected returned archive summary: %+v", okResp.Data.Archive)
	}
}

func TestResourceGovernancePOSTPruneDefaultRetentionDays(t *testing.T) {
	fixedNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	policy := domain.DefaultMailArchivePolicy(128<<20, 45)
	mock := &fakeResourceGovernanceStore{
		policy: policy,
		archive: store.ArchiveGovernanceSummary{
			Configured:    true,
			MaxBytes:      128 << 20,
			RetentionDays: 45,
		},
	}
	s := &Server{now: func() time.Time { return fixedNow }, logger: slog.New(slog.DiscardHandler), resourceGovernance: mock}
	router := newResourceGovernanceTestRouter(s, 7, newRestrictedSnapshot(adminPermissionView, adminPermissionManageAccount))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/system/resource-governance/prune", bytes.NewBufferString(`{"retention_days":0}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /system/resource-governance/prune status=%d body=%s", w.Code, w.Body.String())
	}
	if mock.pruneCalls != 1 || mock.lastPruneDays != 45 || !mock.archiveInvalid {
		t.Fatalf("expected prune with policy retention_days=45 and cache invalidation, got calls=%d days=%d invalidated=%v",
			mock.pruneCalls, mock.lastPruneDays, mock.archiveInvalid)
	}
	var resp struct {
		Data struct {
			AppliedRetentionDays int                            `json:"applied_retention_days"`
			Evicted              int64                          `json:"retention_evicted_messages"`
			Freed                int64                          `json:"retention_freed_bytes"`
			Archive              store.ArchiveGovernanceSummary `json:"archive"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal prune response: %v", err)
	}
	if resp.Data.AppliedRetentionDays != 45 || resp.Data.Evicted != 7 || resp.Data.Freed != 4096 || resp.Data.Archive.MaxBytes != 128<<20 {
		t.Fatalf("unexpected prune response: %+v", resp.Data)
	}
}

type captureGovernanceLogHandler struct {
	records []slog.Record
}

func (h *captureGovernanceLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureGovernanceLogHandler) Handle(_ context.Context, r slog.Record) error {
	h.records = append(h.records, r.Clone())
	return nil
}
func (h *captureGovernanceLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureGovernanceLogHandler) WithGroup(string) slog.Handler      { return h }

func TestResourceGovernancePUTPolicyAuditAndArchiveRefreshError(t *testing.T) {
	fixedNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	base := domain.DefaultMailArchivePolicy(256<<20, 30)
	base.UpdatedAt = fixedNow

	mock := &fakeResourceGovernanceStore{
		policy:     base,
		archiveErr: errors.New("archive stats unavailable"),
	}
	logHandler := &captureGovernanceLogHandler{}
	s := &Server{
		now:                func() time.Time { return fixedNow },
		logger:             slog.New(logHandler),
		resourceGovernance: mock,
	}
	router := newResourceGovernanceTestRouter(s, 42, newRestrictedSnapshot(adminPermissionView, adminPermissionManageAccount))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/resource-governance/policy", bytes.NewBufferString(`{"disk_limit_bytes":0,"disk_retention_days":21}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 when archive refresh fails after save, got %d body=%s", w.Code, w.Body.String())
	}
	if !slices.Equal(mock.callOrder, []string{"save", "audit", "archive"}) {
		t.Fatalf("expected save -> audit -> archive order, got %v", mock.callOrder)
	}
	if len(mock.audits) != 1 {
		t.Fatalf("expected 1 audit record written immediately after save, got %d", len(mock.audits))
	}
	gotAudit := mock.audits[0]
	if gotAudit.adminID != 42 || gotAudit.username != "ops-admin" ||
		gotAudit.action != "archive.policy_update" || gotAudit.resourceType != "system" ||
		gotAudit.resourceID != domain.SystemSettingKeyMailArchivePolicy || gotAudit.result != "success" {
		t.Fatalf("unexpected audit record: %+v", gotAudit)
	}

	var rawResp struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rawResp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if flag, ok := rawResp.Data["archive_refresh_error"].(bool); !ok || !flag {
		t.Fatalf("expected archive_refresh_error=true, got %v", rawResp.Data)
	}
	if _, hasArchive := rawResp.Data["archive"]; hasArchive {
		t.Fatalf("expected no archive field on refresh error, got %v", rawResp.Data["archive"])
	}

	var typedResp struct {
		Data struct {
			Policy              domain.MailArchivePolicy `json:"policy"`
			ArchiveRefreshError bool                     `json:"archive_refresh_error"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &typedResp); err != nil {
		t.Fatalf("unmarshal typed response: %v", err)
	}
	if typedResp.Data.Policy.DiskLimitBytes != 0 || typedResp.Data.Policy.DiskRetentionDays != 21 || !typedResp.Data.ArchiveRefreshError {
		t.Fatalf("unexpected response payload: %+v", typedResp.Data)
	}

	warnFound := false
	for _, rec := range logHandler.records {
		if rec.Level == slog.LevelWarn && rec.Message == "保存邮件归档策略后刷新归档统计失败" {
			warnFound = true
			break
		}
	}
	if !warnFound {
		t.Fatalf("expected warning log for archive refresh failure, got %d records", len(logHandler.records))
	}
}
