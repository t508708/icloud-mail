package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestGlobalReadOnlyRoutesExplicitPolicy(t *testing.T) {
	for _, route := range []string{"/audit", "/audit-logs", "/logs", "/dashboard/summary"} {
		policy := adminResourceRoutePolicy(http.MethodGet, route)
		if !policy.global {
			t.Fatalf("route %s must require global:true, got %+v", route, policy)
		}
		if len(policy.permissions) != 1 || policy.permissions[0] != adminPermissionView {
			t.Fatalf("route %s expected permission [view], got %+v", route, policy.permissions)
		}
	}
}

type memoryGrantRepo struct {
	configured map[int64]bool
	rows       map[int64][]store.AccountGrant
	setErr     error
	saved      []store.AccountGrant
}

func (m *memoryGrantRepo) ListAccountGrants(_ context.Context, adminID int64) ([]store.AccountGrant, error) {
	return append([]store.AccountGrant(nil), m.rows[adminID]...), nil
}

func (m *memoryGrantRepo) AccountGrantsConfigured(_ context.Context, adminID int64) (bool, error) {
	return m.configured[adminID], nil
}

func (m *memoryGrantRepo) SetAccountGrant(_ context.Context, g store.AccountGrant) error {
	if m.setErr != nil {
		return m.setErr
	}
	m.saved = append(m.saved, g)
	return nil
}

func (m *memoryGrantRepo) DeleteAccountGrant(ctx context.Context, adminID, accountID int64) error {
	return m.SetAccountGrant(ctx, store.AccountGrant{AdminID: adminID, AccountID: accountID, PermissionsJSON: "[]", GrantedBy: adminID})
}

func TestAdminGrantsAntiPrivilegeEscalationHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &memoryGrantRepo{
		configured: map[int64]bool{2: true, 3: true, 4: true},
		rows: map[int64][]store.AccountGrant{
			2: {{AdminID: 2, AccountID: 0, PermissionsJSON: `["view","manage_keys"]`}},
			3: {
				{AdminID: 3, AccountID: 0, PermissionsJSON: `["view"]`},
				{AdminID: 3, AccountID: 10, PermissionsJSON: `["view","manage_billing"]`},
			},
			4: {{AdminID: 4, AccountID: 0, PermissionsJSON: `["view"]`}},
		},
	}

	s := &Server{cfg: config.Config{AdminPath: "/admin"}}
	router := gin.New()
	protected := router.Group("/admin/api/v1")
	protected.Use(func(c *gin.Context) {
		c.Set(sessionKey, domain.Session{AdminID: 2, Username: "keys_ops"})
		c.Next()
	})
	s.registerAdminGrantRoutesWithRepository(protected, repo)

	// Actor #2 tries to overwrite target #3 (who holds manage_billing on account 10) -> 403.
	req := httptest.NewRequest(http.MethodPut, "/admin/api/v1/admin/grants", bytes.NewBufferString(`{"admin_id":3,"account_id":10,"permissions":["view"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("PUT against higher-priv target expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Actor #2 tries to DELETE target #3 on account 10 -> 403.
	req = httptest.NewRequest(http.MethodDelete, "/admin/api/v1/admin/grants", bytes.NewBufferString(`{"admin_id":3,"account_id":10}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE against higher-priv target expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Actor #2 mutates subset target #4 with subset permission -> 200.
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/admin/grants", bytes.NewBufferString(`{"admin_id":4,"account_id":10,"permissions":["view"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT against subset target expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Store-level ErrSuperAdminRequired must map to 403 PERMISSION_DENIED (never 500).
	repo.setErr = store.ErrSuperAdminRequired
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/admin/grants", bytes.NewBufferString(`{"admin_id":4,"account_id":10,"permissions":["view"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("store ErrSuperAdminRequired expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal 403 payload: %v", err)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["code"] != "PERMISSION_DENIED" {
		t.Fatalf("expected PERMISSION_DENIED, got %+v", payload)
	}

	// Store-level ErrLastSuperAdmin must map to 409 LAST_SUPER_ADMIN.
	repo.setErr = store.ErrLastSuperAdmin
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/admin/grants", bytes.NewBufferString(`{"admin_id":4,"account_id":10,"permissions":["view"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("store ErrLastSuperAdmin expected 409, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLoginUserLimiterIsolationAndThreshold(t *testing.T) {
	ipLimiter := newWindowLimiter(8, 10*time.Minute)
	userLimiter := newWindowLimiter(20, 10*time.Minute)

	key := store.NormalizeAdminUsername("  admin  ")
	if key != "admin" {
		t.Fatalf("unexpected normalized key: %q", key)
	}
	if store.NormalizeAdminUsername("  admin\x00 ") != store.NormalizeAdminUsername("admin\x00") {
		t.Fatalf("username normalization must stay consistent with sanitizePostgresText")
	}
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)

	// Blocked must be read-only and never consume slots before failures occur.
	for i := 0; i < 30; i++ {
		if userLimiter.blockedAt(key, now) {
			t.Fatalf("unexpected block before any failure on iteration %d", i)
		}
	}
	if len(userLimiter.items) != 0 {
		t.Fatalf("Blocked() must not allocate slots, got %d items", len(userLimiter.items))
	}

	// Simulate 20 failed password checks from 20 distinct IPs.
	for i := 1; i <= 20; i++ {
		ip := "10.0.0." + strconv.Itoa(i)
		if userLimiter.blockedAt(key, now) {
			t.Fatalf("should not block before 20th failure (attempt %d)", i)
		}
		if ipLimiter.allowAt(ip, now) != 0 {
			t.Fatalf("distinct IP %s should pass ipLimiter", ip)
		}
		// Failed password check records 1 attempt in userLimiter.
		if wait := userLimiter.allowAt(key, now); wait != 0 {
			t.Fatalf("20th failure record should still fit in window (attempt %d), wait=%v", i, wait)
		}
	}

	// 21st attempt (even from a brand new IP) must be blocked up front.
	if !userLimiter.blockedAt(key, now) {
		t.Fatalf("expected userLimiter to block 21st attempt after 20 failures")
	}
	// Separate instance isolation: ipLimiter and userLimiter do not share slot maps.
	if len(ipLimiter.items) != 20 || len(userLimiter.items) != 1 {
		t.Fatalf("expected isolated maps (ip=20, user=1), got ip=%d user=%d", len(ipLimiter.items), len(userLimiter.items))
	}
	// After window expires, Blocked clears automatically.
	if userLimiter.blockedAt(key, now.Add(10*time.Minute+time.Second)) {
		t.Fatalf("expected userLimiter block to expire after 10m")
	}
}

func TestCredentialExportPaginationFriendlyRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{
		credentialExportLimiter:     newWindowLimiter(10, 10*time.Minute),
		credentialExportPageLimiter: newWindowLimiter(300, time.Minute),
	}

	callAllow := func(isStart bool) int {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/aliases/export-credentials", nil)
		c.Request.RemoteAddr = "198.51.100.7:12345"
		c.Set(sessionKey, domain.Session{AdminID: 7, Username: "exporter"})
		if s.allowCredentialExportRequest(c, isStart) {
			return http.StatusOK
		}
		return rec.Code
	}

	// First 10 logical starts (offset == 0 or ids) are allowed.
	for i := 1; i <= 10; i++ {
		if code := callAllow(true); code != http.StatusOK {
			t.Fatalf("logical export start %d expected 200, got %d", i, code)
		}
	}
	// 11th logical start hits 429.
	if code := callAllow(true); code != http.StatusTooManyRequests {
		t.Fatalf("11th logical export start expected 429, got %d", code)
	}

	// Continuation pages (offset > 0) use the separate 300/min bucket and are NOT blocked.
	for i := 1; i <= 50; i++ {
		if code := callAllow(false); code != http.StatusOK {
			t.Fatalf("continuation page %d expected 200, got %d", i, code)
		}
	}
}

func TestSystemSelfCheckWarningsAreNonBlocking(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatalf("chmod key: %v", err)
		}
	}

	s := &Server{
		cfg: config.Config{
			GinMode:               "release",
			CookieSecure:          false,
			AllowRawAPIKeyInQuery: true,
			MasterKeyFile:         keyPath,
		},
	}

	warnings := s.systemSelfCheckWarnings()
	hasCode := func(code string) bool {
		for _, w := range warnings {
			if w.Code == code {
				return true
			}
		}
		return false
	}
	if !hasCode("release_cookie_insecure") || !hasCode("release_raw_api_key_in_query") {
		t.Fatalf("expected both release security warnings, got %+v", warnings)
	}
	if runtime.GOOS != "windows" && !hasCode("secret_file_permissions_too_open") {
		t.Fatalf("expected secret_file_permissions_too_open warning, got %+v", warnings)
	}

	// Verify overall_status and posture_level stay healthy independently of config warnings.
	overall := systemOverall([]systemCheck{{Name: "database", Status: "healthy"}}, nil)
	posture := systemPosture(overall, 0, false)
	if overall != "healthy" || posture != "healthy" {
		t.Fatalf("expected healthy overall/posture unaffected by warnings, got overall=%s posture=%s", overall, posture)
	}

	// Clean release config returns an empty non-nil slice so JSON renders [].
	if runtime.GOOS != "windows" {
		_ = os.Chmod(keyPath, 0o600)
	}
	cleanServer := &Server{
		cfg: config.Config{
			GinMode:               "release",
			CookieSecure:          true,
			AllowRawAPIKeyInQuery: false,
			MasterKeyFile:         keyPath,
		},
	}
	cleanWarnings := cleanServer.systemSelfCheckWarnings()
	rawJSON, err := json.Marshal(cleanWarnings)
	if err != nil {
		t.Fatalf("marshal clean warnings: %v", err)
	}
	if strings.TrimSpace(string(rawJSON)) != "[]" {
		t.Fatalf("expected empty JSON array [], got %s", string(rawJSON))
	}
}
