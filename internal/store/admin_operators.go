package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"icloud-api/internal/domain"
	"strconv"
	"strings"
	"time"
)

var ErrLastSuperAdmin = errors.New("LAST_SUPER_ADMIN")
var ErrSelfModification = errors.New("SELF_MODIFICATION_FORBIDDEN")
var ErrSuperAdminRequired = errors.New("SUPER_ADMIN_REQUIRED")

type AdminOperatorInput struct {
	Username          string    `json:"username"`
	Email             *string   `json:"email"`
	PasswordHash      string    `json:"-"`
	RoleTemplate      *string   `json:"role_template"`
	Disabled          *bool     `json:"disabled"`
	PoolClientID      *string   `json:"pool_client_id"`
	ScopedAccountIDs  *[]int64  `json:"scoped_account_ids"`
	GlobalPermissions *[]string `json:"global_permissions"`
	RevokeSessions    bool      `json:"revoke_sessions"`
}
type OperatorScope struct {
	AccountID   int64    `json:"account_id"`
	Permissions []string `json:"permissions"`
}
type AdminOperator struct {
	ID                 int64           `json:"id"`
	Username           string          `json:"username"`
	Email              string          `json:"email"`
	EmailConfigured    bool            `json:"email_configured"`
	RoleTemplate       string          `json:"role_template"`
	Disabled           bool            `json:"disabled"`
	PoolClientID       string          `json:"pool_client_id"`
	GrantsConfigured   bool            `json:"grants_configured"`
	GlobalPermissions  []string        `json:"global_permissions"`
	ScopedGrants       []OperatorScope `json:"scoped_grants"`
	ActiveSessionCount int             `json:"active_session_count"`
	ActiveSessions     int             `json:"active_sessions"`
	LastLoginAt        *time.Time      `json:"last_login_at"`
	PasswordUpdatedAt  *time.Time      `json:"password_updated_at"`
	PasswordChangedAt  *time.Time      `json:"password_changed_at"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

var OperatorRoleTemplates = map[string][]string{"super_admin": {"view", "manage_account", "write_hme_family", "approve_signin", "manage_billing", "manage_keys"}, "ops": {"view", "manage_account", "write_hme_family", "approve_signin"}, "support_readonly": {"view"}, "client_portal": {"view"}, "custom": {}}

func operatorPermissions(raw string) ([]string, error) {
	allowed, err := accountGrantPermissions(raw)
	list := []string{}
	for _, p := range OperatorRoleTemplates["super_admin"] {
		if allowed[p] {
			list = append(list, p)
		}
	}
	return list, err
}
func (s *Store) ListAdminOperators(ctx context.Context) ([]AdminOperator, error) {
	rows, err := s.queryContext(ctx, `
		SELECT a.id, a.username, a.role_template, a.disabled, a.pool_client_id,
		       COALESCE(a.email,''), a.created_at, a.last_login_at, a.password_updated_at,
		       COALESCE(sessions.active_count,0)
		FROM admins a
		LEFT JOIN (
			SELECT admin_id, password_version, COUNT(*) AS active_count
			FROM admin_sessions WHERE expires_at>?
			GROUP BY admin_id, password_version
		) sessions ON sessions.admin_id=a.id AND sessions.password_version=a.password_version AND a.disabled=FALSE
		ORDER BY a.username, a.id`, timestamp(s.now()))
	if err != nil {
		return nil, err
	}
	items, err := collectBatchRows(rows, func(row rowScanner) (AdminOperator, error) {
		o := AdminOperator{GlobalPermissions: []string{}, ScopedGrants: []OperatorScope{}}
		var created int64
		var loginAt, passwordAt sql.NullInt64
		if err := row.Scan(&o.ID, &o.Username, &o.RoleTemplate, &o.Disabled, &o.PoolClientID,
			&o.Email, &created, &loginAt, &passwordAt, &o.ActiveSessionCount); err != nil {
			return o, err
		}
		o.CreatedAt = timeFromTimestamp(created)
		o.UpdatedAt = o.CreatedAt
		o.ActiveSessions = o.ActiveSessionCount
		if loginAt.Valid {
			v := timeFromTimestamp(loginAt.Int64)
			o.LastLoginAt = &v
		}
		if passwordAt.Valid {
			v := timeFromTimestamp(passwordAt.Int64)
			o.PasswordUpdatedAt = &v
			o.PasswordChangedAt = &v
		}
		o.EmailConfigured = strings.TrimSpace(o.Email) != ""
		return o, nil
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []AdminOperator{}
	}
	if len(items) == 0 {
		return items, nil
	}
	byID := make(map[int64]*AdminOperator, len(items))
	for i := range items {
		byID[items[i].ID] = &items[i]
	}
	rows, err = s.queryContext(ctx, `SELECT `+accountGrantColumns+` FROM account_grants ORDER BY admin_id, account_id`)
	if err != nil {
		return nil, err
	}
	grants, err := collectBatchRows(rows, func(row rowScanner) (AccountGrant, error) { return scanAccountGrant(row) })
	if err != nil {
		return nil, err
	}
	hasGrants := make(map[int64]bool, len(items))
	for _, g := range grants {
		o := byID[g.AdminID]
		if o == nil {
			continue
		}
		list, err := operatorPermissions(g.PermissionsJSON)
		if err != nil {
			return nil, err
		}
		hasGrants[g.AdminID] = true
		if g.AccountID == 0 {
			o.GlobalPermissions = list
		} else {
			o.ScopedGrants = append(o.ScopedGrants, OperatorScope{g.AccountID, list})
		}
		if g.UpdatedAt.After(o.UpdatedAt) {
			o.UpdatedAt = g.UpdatedAt
		}
	}
	rows, err = s.queryContext(ctx, `SELECT id, account_grants_configured FROM admins`)
	if err != nil {
		return nil, err
	}
	_, err = collectBatchRows(rows, func(row rowScanner) (int64, error) {
		var id int64
		var configured bool
		err := row.Scan(&id, &configured)
		if o := byID[id]; o != nil && err == nil {
			o.GrantsConfigured = configured
		}
		return id, err
	})
	if err != nil {
		return nil, err
	}
	for i := range items {
		o := &items[i]
		if !o.GrantsConfigured && !hasGrants[o.ID] {
			o.GlobalPermissions = append([]string{}, OperatorRoleTemplates["super_admin"]...)
		}
	}
	return items, nil
}

// Check both the current permissions and desired permissions against the
// actor's own privilege envelope (global + scoped), including deletes and
// password-only edits.
func (s *Store) CheckOperatorMutation(ctx context.Context, actorID, id int64, in *AdminOperatorInput) error {
	return s.checkOperatorMutationWithQuerier(ctx, s.db, actorID, id, in)
}

func (s *Store) MutateAdminOperator(ctx context.Context, actorID, id int64, in *AdminOperatorInput, audit domain.AuditLog) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(?)`, adminPrivilegeAdvisoryLock)
	if err != nil {
		return 0, err
	}
	if err := s.checkOperatorMutationWithQuerier(ctx, tx, actorID, id, in); err != nil {
		return 0, err
	}
	old := domain.Admin{RoleTemplate: "custom"}
	create := id == 0
	if create && in == nil {
		return 0, ErrDeviceFirstInput
	}
	if !create {
		old, err = scanAdmin(tx.QueryRowContext(ctx, s.rebind(`SELECT id,username,password_hash,password_version,created_at,role_template,disabled,pool_client_id FROM admins WHERE id=?`), id))
		if err != nil {
			return 0, err
		}
	}
	next := old
	replace := create
	if in != nil {
		if in.Email != nil {
			email := strings.TrimSpace(sanitizePostgresText(*in.Email))
			if len([]rune(email)) > 320 || strings.ContainsRune(email, 0) {
				return 0, ErrDeviceFirstInput
			}
			in.Email = &email
		}
		if in.RoleTemplate != nil {
			next.RoleTemplate = *in.RoleTemplate
			replace = true
		}
		if in.Disabled != nil {
			next.Disabled = *in.Disabled
		}
		if in.PoolClientID != nil {
			next.PoolClientID = *in.PoolClientID
		}
		replace = replace || in.ScopedAccountIDs != nil || in.GlobalPermissions != nil
		if _, ok := OperatorRoleTemplates[next.RoleTemplate]; !ok || len(next.PoolClientID) > 128 || strings.ContainsRune(next.PoolClientID, 0) || in.GlobalPermissions != nil && next.RoleTemplate != "custom" {
			return 0, ErrDeviceFirstInput
		}
	}
	if id == actorID && (in == nil || next.Disabled || replace || in.PoolClientID != nil) {
		return 0, ErrSelfModification
	}
	if !create && old.RoleTemplate == "super_admin" && !old.Disabled && (in == nil || next.Disabled || next.RoleTemplate != "super_admin") {
		oldPriv, privErr := s.loadAdminPrivilegeState(ctx, tx, old.ID, false)
		if privErr != nil {
			return 0, privErr
		}
		if oldPriv.isFullSuperAdmin() {
			n, countErr := s.countFullSuperAdmins(ctx, tx)
			if countErr != nil {
				return 0, countErr
			}
			if n <= 1 {
				return 0, ErrLastSuperAdmin
			}
		}
	}
	now := timestamp(s.now())
	rows, e := tx.QueryContext(ctx, s.rebind(`SELECT account_id FROM account_grants WHERE admin_id=? AND account_id>0 ORDER BY account_id`), id)
	if e != nil {
		return 0, e
	}
	scopes, e := collectBatchRows(rows, func(row rowScanner) (id int64, err error) {
		err = row.Scan(&id)
		return
	})
	if e != nil {
		return 0, e
	}
	if in == nil {
		_, err = s.txExecContext(ctx, tx, `DELETE FROM admins WHERE id=?`, id)
	} else {
		if create {
			if len(in.Username) < 2 || len(in.Username) > 64 || strings.TrimSpace(in.Username) != in.Username || strings.ContainsRune(in.Username, 0) || in.PasswordHash == "" {
				return 0, ErrDeviceFirstInput
			}
			email := ""
			if in.Email != nil {
				email = *in.Email
			}
			err = tx.QueryRowContext(ctx, s.rebind(`INSERT INTO admins(username,password_hash,password_version,created_at,password_updated_at,role_template,disabled,pool_client_id,email) VALUES(?,?,1,?,?,?,?,?,?) RETURNING id`), in.Username, in.PasswordHash, now, now, next.RoleTemplate, next.Disabled, next.PoolClientID, email).Scan(&id)
		} else {
			if in.PasswordHash != "" {
				_, err = s.txExecContext(ctx, tx, `UPDATE admins SET role_template=?,disabled=?,pool_client_id=?,password_hash=?,password_version=password_version+1,password_updated_at=? WHERE id=?`, next.RoleTemplate, next.Disabled, next.PoolClientID, in.PasswordHash, now, id)
			} else {
				_, err = s.txExecContext(ctx, tx, `UPDATE admins SET role_template=?,disabled=?,pool_client_id=?,password_version=password_version+1 WHERE id=?`, next.RoleTemplate, next.Disabled, next.PoolClientID, id)
			}
			if err == nil && in.Email != nil {
				_, err = s.txExecContext(ctx, tx, `UPDATE admins SET email=? WHERE id=?`, *in.Email, id)
			}
		}
		if err != nil {
			return 0, err
		}
		if replace {
			if in.ScopedAccountIDs != nil {
				scopes = *in.ScopedAccountIDs
			}
			perms := OperatorRoleTemplates[next.RoleTemplate]
			if !create && next.RoleTemplate == "custom" && in.RoleTemplate == nil && in.GlobalPermissions == nil {
				var raw string
				if err = tx.QueryRowContext(ctx, s.rebind(`SELECT permissions_json FROM account_grants WHERE admin_id=? AND account_id=0`), id).Scan(&raw); err != nil {
					return 0, err
				}
				if perms, err = operatorPermissions(raw); err != nil {
					return 0, err
				}
			}
			if in.GlobalPermissions != nil {
				perms = *in.GlobalPermissions
			}
			for _, p := range perms {
				if !validAccountGrantPermission(p) {
					return 0, ErrDeviceFirstInput
				}
			}
			if next.RoleTemplate == "client_portal" && len(scopes) == 0 {
				return 0, ErrDeviceFirstInput
			}
			if next.RoleTemplate == "super_admin" {
				scopes = nil
			}
			if _, err = s.txExecContext(ctx, tx, `DELETE FROM account_grants WHERE admin_id=?`, id); err != nil {
				return 0, err
			}
			if _, err = s.txExecContext(ctx, tx, `UPDATE admins SET account_grants_configured=TRUE WHERE id=?`, id); err != nil {
				return 0, err
			}
			accounts := append([]int64{0}, scopes...)
			seen := map[int64]bool{}
			for _, account := range accounts {
				if account < 0 || seen[account] {
					return 0, ErrDeviceFirstInput
				}
				seen[account] = true
				if account > 0 {
					var role string
					if err = tx.QueryRowContext(ctx, s.rebind(`SELECT account_role FROM accounts WHERE id=?`), account).Scan(&role); err != nil || role != "primary" {
						return 0, ErrDeviceFirstInput
					}
				}
				values := perms
				if account == 0 && (next.RoleTemplate == "client_portal" || (next.RoleTemplate == "support_readonly" || next.RoleTemplate == "ops") && len(scopes) > 0) {
					values = []string{}
				}
				raw, _ := json.Marshal(values)
				if _, err = s.txExecContext(ctx, tx, `INSERT INTO account_grants (`+accountGrantColumns+`) VALUES(?,?,?,?,?,?)`, account, id, string(raw), actorID, deviceFirstMillis(s.now()), deviceFirstMillis(s.now())); err != nil {
					return 0, err
				}
			}
		}
		if !create {
			_, err = s.txExecContext(ctx, tx, `DELETE FROM admin_sessions WHERE admin_id=?`, id)
		}
	}
	if err != nil {
		return 0, err
	}
	audit.AdminID = &actorID
	audit.ResourceType = "admin_operator"
	audit.ResourceID = strconv.FormatInt(id, 10)
	audit.Result = "success"
	audit.Detail = fmt.Sprintf("role=%s disabled=%t accounts=%v", next.RoleTemplate, next.Disabled, scopes)
	if _, err = s.createAuditLogTx(ctx, tx, audit); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.publishAuditEvent(audit)
	return id, nil
}
