package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type mockAdminRow struct {
	id           int64
	roleTemplate string
	disabled     bool
	configured   bool
	grants       map[int64]string
}

func newPrivilegeStubStore(t *testing.T, admins map[int64]*mockAdminRow, opLog *[]string) *Store {
	t.Helper()
	conn := &stubConn{}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "SELECT id, role_template, disabled, account_grants_configured FROM admins WHERE id ="):
			if strings.Contains(query, "FOR UPDATE") && opLog != nil {
				*opLog = append(*opLog, "FOR_UPDATE_ADMINS")
			}
			id := args[0].Value.(int64)
			row, ok := admins[id]
			if !ok {
				return &stubRows{cols: []string{"id", "role_template", "disabled", "account_grants_configured"}}, nil
			}
			return &stubRows{
				cols: []string{"id", "role_template", "disabled", "account_grants_configured"},
				data: [][]driver.Value{{row.id, row.roleTemplate, row.disabled, row.configured}},
			}, nil
		case strings.Contains(query, "SELECT account_id, permissions_json FROM account_grants WHERE admin_id ="):
			id := args[0].Value.(int64)
			row, ok := admins[id]
			if !ok {
				return &stubRows{cols: []string{"account_id", "permissions_json"}}, nil
			}
			var data [][]driver.Value
			if raw, exists := row.grants[0]; exists {
				data = append(data, []driver.Value{int64(0), raw})
			}
			for accID, raw := range row.grants {
				if accID > 0 {
					data = append(data, []driver.Value{accID, raw})
				}
			}
			return &stubRows{cols: []string{"account_id", "permissions_json"}, data: data}, nil
		case strings.Contains(query, "SELECT id FROM admins WHERE role_template='super_admin' AND disabled=FALSE"):
			var ids []int64
			for id, row := range admins {
				if row.roleTemplate == "super_admin" && !row.disabled {
					ids = append(ids, id)
				}
			}
			for i := 0; i < len(ids); i++ {
				for j := i + 1; j < len(ids); j++ {
					if ids[j] < ids[i] {
						ids[i], ids[j] = ids[j], ids[i]
					}
				}
			}
			data := make([][]driver.Value, 0, len(ids))
			for _, id := range ids {
				data = append(data, []driver.Value{id})
			}
			return &stubRows{cols: []string{"id"}, data: data}, nil
		case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
			if opLog != nil {
				*opLog = append(*opLog, "LOCK_ACCOUNT")
			}
			return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
		default:
			return nil, sql.ErrNoRows
		}
	}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(query, "LOCK TABLE") && opLog != nil {
			*opLog = append(*opLog, "LOCK_TABLE_ADMINS")
		}
		if strings.Contains(query, "pg_advisory_xact_lock") && opLog != nil {
			if len(args) == 1 && args[0].Value == adminPrivilegeAdvisoryLock {
				*opLog = append(*opLog, "ADVISORY_LOCK")
			} else {
				*opLog = append(*opLog, "ADVISORY_LOCK_WRONG_KEY")
			}
		}
		if strings.Contains(query, "UPDATE admins SET account_grants_configured=TRUE") {
			if opLog != nil {
				*opLog = append(*opLog, "UPDATE_ADMINS")
			}
			id := args[0].Value.(int64)
			if row, ok := admins[id]; ok {
				row.configured = true
				return driver.RowsAffected(1), nil
			}
			return driver.RowsAffected(0), nil
		}
		if strings.Contains(query, "INSERT INTO account_grants") {
			if opLog != nil {
				*opLog = append(*opLog, "INSERT_GRANT")
			}
			accID := args[0].Value.(int64)
			adminID := args[1].Value.(int64)
			raw := args[2].Value.(string)
			if row, ok := admins[adminID]; ok {
				if row.grants == nil {
					row.grants = map[int64]string{}
				}
				row.grants[accID] = raw
			}
			return driver.RowsAffected(1), nil
		}
		return driver.RowsAffected(1), nil
	}
	s := newStubStore(conn, time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
	t.Cleanup(func() { _ = s.db.Close() })
	return s
}

func TestOperatorMutationPrivilegeEscalationGuard(t *testing.T) {
	ctx := context.Background()
	admins := map[int64]*mockAdminRow{
		1: {id: 1, roleTemplate: "super_admin", configured: false},
		2: {
			id: 2, roleTemplate: "custom", configured: true,
			grants: map[int64]string{0: `["view","manage_keys"]`},
		},
		3: {
			id: 3, roleTemplate: "ops", configured: true,
			grants: map[int64]string{0: `["view","manage_account","write_hme_family","approve_signin"]`},
		},
		4: {
			id: 4, roleTemplate: "support_readonly", configured: true,
			grants: map[int64]string{0: `["view"]`},
		},
		5: {
			id: 5, roleTemplate: "custom", disabled: true, configured: true,
			grants: map[int64]string{0: `["view","manage_billing"]`},
		},
		6: {
			id: 6, roleTemplate: "custom", configured: true,
			grants: map[int64]string{0: `[]`, 10: `["view","manage_keys"]`},
		},
	}
	s := newPrivilegeStubStore(t, admins, nil)

	roleOps := "ops"
	roleSupport := "support_readonly"
	roleCustom := "custom"
	billingPerms := []string{"view", "manage_billing"}
	viewOnly := []string{"view"}

	// Non-super-admin with manage_keys cannot create an operator with ops template (contains approve_signin).
	if err := s.CheckOperatorMutation(ctx, 2, 0, &AdminOperatorInput{RoleTemplate: &roleOps}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired when creating ops as manage_keys-only actor, got %v", err)
	}
	// Non-super-admin cannot create custom operator with manage_billing.
	if err := s.CheckOperatorMutation(ctx, 2, 0, &AdminOperatorInput{RoleTemplate: &roleCustom, GlobalPermissions: &billingPerms}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired when creating custom billing operator, got %v", err)
	}
	// Non-super-admin can create support_readonly (view ⊆ {view, manage_keys}).
	if err := s.CheckOperatorMutation(ctx, 2, 0, &AdminOperatorInput{RoleTemplate: &roleSupport}); err != nil {
		t.Fatalf("expected subset template creation to succeed, got %v", err)
	}
	// Non-super-admin cannot modify/delete/reset-password on higher-privilege ops target (#3).
	if err := s.CheckOperatorMutation(ctx, 2, 3, &AdminOperatorInput{}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired modifying higher-priv operator, got %v", err)
	}
	if err := s.CheckOperatorMutation(ctx, 2, 3, nil); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired deleting higher-priv operator, got %v", err)
	}
	// Non-super-admin cannot re-enable or edit a disabled operator whose grants exceed actor (#5).
	enabled := false
	if err := s.CheckOperatorMutation(ctx, 2, 5, &AdminOperatorInput{Disabled: &enabled}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired editing disabled higher-priv operator, got %v", err)
	}
	// Account-scoped actor (#6: only account 10) cannot edit global support_readonly (#4).
	if err := s.CheckOperatorMutation(ctx, 6, 4, &AdminOperatorInput{}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired when scoped actor edits global target, got %v", err)
	}
	// Non-super-admin (#2) can edit subset operator (#4) keeping subset permissions.
	if err := s.CheckOperatorMutation(ctx, 2, 4, &AdminOperatorInput{RoleTemplate: &roleCustom, GlobalPermissions: &viewOnly}); err != nil {
		t.Fatalf("expected subset edit to succeed, got %v", err)
	}
	// Actor whose manage_keys was concurrently revoked cannot mutate operators even if subset matches.
	admins[7] = &mockAdminRow{
		id: 7, roleTemplate: "custom", configured: true,
		grants: map[int64]string{0: `["view"]`},
	}
	if err := s.CheckOperatorMutation(ctx, 7, 4, &AdminOperatorInput{}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired when actor lacks global manage_keys, got %v", err)
	}
	// Full super_admin (#1) can mutate any operator.
	if err := s.CheckOperatorMutation(ctx, 1, 3, &AdminOperatorInput{RoleTemplate: &roleOps}); err != nil {
		t.Fatalf("expected super_admin to pass, got %v", err)
	}
}

func TestPutAccountGrantPrivilegeEscalationGuard(t *testing.T) {
	ctx := context.Background()
	var opLog []string
	admins := map[int64]*mockAdminRow{
		1: {id: 1, roleTemplate: "super_admin", configured: false},
		2: {
			id: 2, roleTemplate: "custom", configured: true,
			grants: map[int64]string{0: `["view","manage_keys"]`},
		},
		3: {
			id: 3, roleTemplate: "custom", configured: true,
			grants: map[int64]string{0: `["view"]`, 10: `["view","manage_billing"]`},
		},
		4: {
			id: 4, roleTemplate: "support_readonly", configured: true,
			grants: map[int64]string{0: `["view"]`},
		},
		5: {
			id: 5, roleTemplate: "custom", configured: true,
			grants: map[int64]string{0: `[]`, 10: `["view","manage_keys"]`},
		},
	}
	s := newPrivilegeStubStore(t, admins, &opLog)

	// Actor #2 (global view+manage_keys) cannot overwrite or revoke target #3 who holds manage_billing on account 10.
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 3, AccountID: 10, PermissionsJSON: `[]`, GrantedBy: 2,
	}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired revoking target with manage_billing, got %v", err)
	}
	// Verify transaction uses advisory lock without LOCK TABLE or admins FOR UPDATE.
	if len(opLog) != 1 || opLog[0] != "ADVISORY_LOCK" {
		t.Fatalf("expected advisory lock only on rejected mutation, got %v", opLog)
	}

	// Actor #5 (account 10 only) cannot overwrite global target #4 (who has view on unlisted accounts).
	opLog = nil
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 4, AccountID: 10, PermissionsJSON: `["view"]`, GrantedBy: 5,
	}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired when scoped actor edits global target, got %v", err)
	}
	if len(opLog) != 1 || opLog[0] != "ADVISORY_LOCK" {
		t.Fatalf("expected advisory lock only on rejected scoped mutation, got %v", opLog)
	}

	// Actor #2 cannot grant manage_billing to subset target #4.
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 4, AccountID: 0, PermissionsJSON: `["view","manage_billing"]`, GrantedBy: 2,
	}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired granting privilege actor lacks, got %v", err)
	}

	// Actor #2 cannot touch super_admin (#1).
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 1, AccountID: 0, PermissionsJSON: `["view"]`, GrantedBy: 2,
	}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired editing super_admin grants, got %v", err)
	}

	// Actor #2 can grant subset permission to subset target #4, with strict
	// ADVISORY_LOCK -> UPDATE_ADMINS -> LOCK_ACCOUNT -> INSERT_GRANT ordering.
	opLog = nil
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 4, AccountID: 10, PermissionsJSON: `["view","manage_keys"]`, GrantedBy: 2,
	}); err != nil {
		t.Fatalf("expected valid subset grant to succeed, got %v", err)
	}
	wantOps := []string{"ADVISORY_LOCK", "UPDATE_ADMINS", "LOCK_ACCOUNT", "INSERT_GRANT"}
	if strings.Join(opLog, ",") != strings.Join(wantOps, ",") {
		t.Fatalf("unexpected PutAccountGrant lock/write order: got %v, want %v", opLog, wantOps)
	}

	// Actor whose manage_keys was concurrently revoked cannot mutate grants even on subset target.
	admins[6] = &mockAdminRow{
		id: 6, roleTemplate: "custom", configured: true,
		grants: map[int64]string{0: `["view"]`},
	}
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 4, AccountID: 10, PermissionsJSON: `["view"]`, GrantedBy: 6,
	}); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("expected ErrSuperAdminRequired when actor lacks manage_keys on scope, got %v", err)
	}

	// Sole remaining full super_admin (#1) cannot restrict its own privileges via /admin/grants.
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 1, AccountID: 0, PermissionsJSON: `["view"]`, GrantedBy: 1,
	}); !errors.Is(err, ErrLastSuperAdmin) {
		t.Fatalf("expected ErrLastSuperAdmin when restricting sole full super_admin, got %v", err)
	}

	// Adding a second full super_admin allows restricting one of them.
	admins[8] = &mockAdminRow{id: 8, roleTemplate: "super_admin", configured: false}
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 8, AccountID: 10, PermissionsJSON: `["view"]`, GrantedBy: 1,
	}); err != nil {
		t.Fatalf("expected restricting one of two full super_admins to succeed, got %v", err)
	}

	// Full super_admin (#1) can update any target (#3).
	if err := s.PutAccountGrant(ctx, AccountGrant{
		AdminID: 3, AccountID: 10, PermissionsJSON: `["view"]`, GrantedBy: 1,
	}); err != nil {
		t.Fatalf("expected super_admin grant mutation to succeed, got %v", err)
	}
}

func TestNormalizeAdminUsernameAndResolveDBMaxOpenConns(t *testing.T) {
	if got := NormalizeAdminUsername("  admin  "); got != "admin" {
		t.Fatalf("NormalizeAdminUsername got %q, want %q", got, "admin")
	}
	if got := NormalizeAdminUsername("  admin\x00  "); got != "admin\uFFFD" {
		t.Fatalf("NormalizeAdminUsername with NUL got %q, want %q", got, "admin\uFFFD")
	}
	t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "")
	if got := resolveDBMaxOpenConns(0); got != defaultDBMaxOpenConns {
		t.Fatalf("resolveDBMaxOpenConns(0) = %d, want %d", got, defaultDBMaxOpenConns)
	}
	if got := resolveDBMaxOpenConns(128); got != 128 {
		t.Fatalf("resolveDBMaxOpenConns(128) = %d, want 128", got)
	}
	if got := resolveDBMaxOpenConns(999); got != defaultDBMaxOpenConns {
		t.Fatalf("resolveDBMaxOpenConns(999) = %d, want %d", got, defaultDBMaxOpenConns)
	}
	t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "32")
	if got := resolveDBMaxOpenConns(0); got != 32 {
		t.Fatalf("resolveDBMaxOpenConns(0 with env=32) = %d, want 32", got)
	}
}

func TestMutateAdminOperatorPreservesPasswordHashWhenNotRotatingPassword(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	var updateSQLs []string
	conn := &stubConn{}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "SELECT id, role_template, disabled, account_grants_configured FROM admins WHERE id ="):
			id := args[0].Value.(int64)
			if id == 1 {
				return &stubRows{
					cols: []string{"id", "role_template", "disabled", "account_grants_configured"},
					data: [][]driver.Value{{int64(1), "super_admin", false, false}},
				}, nil
			}
			return &stubRows{
				cols: []string{"id", "role_template", "disabled", "account_grants_configured"},
				data: [][]driver.Value{{int64(2), "ops", false, true}},
			}, nil
		case strings.Contains(query, "SELECT account_id, permissions_json FROM account_grants WHERE admin_id ="):
			if args[0].Value.(int64) == 1 {
				return &stubRows{cols: []string{"account_id", "permissions_json"}}, nil
			}
			return &stubRows{
				cols: []string{"account_id", "permissions_json"},
				data: [][]driver.Value{{int64(0), `["view"]`}},
			}, nil
		case strings.Contains(query, "SELECT id,username,password_hash,password_version,created_at,role_template,disabled,pool_client_id FROM admins WHERE id="):
			return &stubRows{
				cols: []string{"id", "username", "password_hash", "password_version", "created_at", "role_template", "disabled", "pool_client_id"},
				data: [][]driver.Value{{int64(2), "op2", "old-hash-value", int64(3), timestamp(now), "ops", false, ""}},
			}, nil
		case strings.Contains(query, "SELECT account_id FROM account_grants WHERE admin_id="):
			return &stubRows{cols: []string{"account_id"}}, nil
		case strings.Contains(query, "INSERT INTO audit_logs"):
			return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
		default:
			return &stubRows{}, nil
		}
	}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(query, "UPDATE admins SET role_template=") {
			updateSQLs = append(updateSQLs, query)
		}
		return driver.RowsAffected(1), nil
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	// 1. Non-password update must NOT touch password_hash or password_updated_at.
	disabled := true
	if _, err := s.MutateAdminOperator(ctx, 1, 2, &AdminOperatorInput{Disabled: &disabled}, domain.AuditLog{Action: "admin.operator.update"}); err != nil {
		t.Fatalf("non-password MutateAdminOperator failed: %v", err)
	}
	if len(updateSQLs) != 1 {
		t.Fatalf("expected 1 UPDATE admins query, got %d: %v", len(updateSQLs), updateSQLs)
	}
	if strings.Contains(updateSQLs[0], "password_hash") || strings.Contains(updateSQLs[0], "password_updated_at") {
		t.Fatalf("non-password update must not write password_hash/password_updated_at: %s", updateSQLs[0])
	}
	if !strings.Contains(updateSQLs[0], "password_version=password_version+1") {
		t.Fatalf("non-password update must still bump password_version: %s", updateSQLs[0])
	}

	// 2. Password update must atomically update both password_hash and password_updated_at.
	updateSQLs = nil
	if _, err := s.MutateAdminOperator(ctx, 1, 2, &AdminOperatorInput{PasswordHash: "new-hash-value"}, domain.AuditLog{Action: "admin.operator.update"}); err != nil {
		t.Fatalf("password MutateAdminOperator failed: %v", err)
	}
	if len(updateSQLs) != 1 {
		t.Fatalf("expected 1 UPDATE admins query on password change, got %d", len(updateSQLs))
	}
	if !strings.Contains(updateSQLs[0], "password_hash=") || !strings.Contains(updateSQLs[0], "password_updated_at=") {
		t.Fatalf("password update must write password_hash and password_updated_at: %s", updateSQLs[0])
	}
}
