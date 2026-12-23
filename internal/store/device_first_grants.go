package store

import (
	"context"
	"encoding/json"
)

const accountGrantColumns = `account_id,admin_id,permissions_json,granted_by,created_at,updated_at`

func scanAccountGrant(row deviceFirstScanner) (AccountGrant, error) {
	var g AccountGrant
	var created, updated int64
	err := row.Scan(&g.AccountID, &g.AdminID, &g.PermissionsJSON, &g.GrantedBy, &created, &updated)
	g.CreatedAt, g.UpdatedAt = deviceFirstTime(created), deviceFirstTime(updated)
	return g, err
}

func (s *Store) GetAccountGrant(ctx context.Context, accountID, adminID int64) (AccountGrant, error) {
	return scanAccountGrant(s.queryRowContext(ctx, `SELECT `+accountGrantColumns+` FROM account_grants WHERE account_id=? AND admin_id=?`, accountID, adminID))
}

func (s *Store) ListAccountGrants(ctx context.Context, adminID int64) ([]AccountGrant, error) {
	rows, err := s.queryContext(ctx, `SELECT `+accountGrantColumns+` FROM account_grants WHERE admin_id=? ORDER BY account_id`, adminID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []AccountGrant{}
	for rows.Next() {
		g, err := scanAccountGrant(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, g)
	}
	return result, rows.Err()
}

func accountGrantPermissions(raw string) (map[string]bool, error) {
	var object map[string]bool
	if err := json.Unmarshal([]byte(raw), &object); err != nil || object == nil {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil || list == nil {
			return nil, ErrDeviceFirstInput
		}
		object = map[string]bool{}
		for _, permission := range list {
			object[permission] = true
		}
	}
	for permission := range object {
		if !validAccountGrantPermission(permission) {
			return nil, ErrDeviceFirstInput
		}
	}
	return object, nil
}

func validAccountGrantPermission(permission string) bool {
	switch permission {
	case "view", "manage_account", "write_hme_family", "approve_signin", "manage_billing", "manage_keys":
		return true
	}
	return false
}

func (s *Store) SetAccountGrant(ctx context.Context, g AccountGrant) error {
	return s.PutAccountGrant(ctx, g)
}

func (s *Store) PutAccountGrant(ctx context.Context, g AccountGrant) error {
	if g.AccountID < 0 || g.AdminID <= 0 || g.GrantedBy <= 0 {
		return ErrDeviceFirstInput
	}
	newPerms, err := accountGrantPermissions(g.PermissionsJSON)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize admin privilege mutations with a dedicated transaction-scoped
	// advisory lock instead of LOCK TABLE admins IN EXCLUSIVE MODE so FK
	// checks (ROW SHARE / FOR KEY SHARE) and session updates never block or
	// deadlock. Write admins (FOR NO KEY UPDATE) before locking accounts to
	// match rotateAllAliasCredentials (admins -> accounts) ordering.
	if _, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(?)`, adminPrivilegeAdvisoryLock); err != nil {
		return err
	}
	if err := s.checkAccountGrantMutationTx(ctx, tx, g.GrantedBy, g.AdminID, g.AccountID, newPerms); err != nil {
		return err
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE admins SET account_grants_configured=TRUE WHERE id=?`, g.AdminID)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	if g.AccountID > 0 {
		if err := s.lockAccountForUpdate(ctx, tx, g.AccountID); err != nil {
			return err
		}
	}
	now := deviceFirstMillis(s.now())
	_, err = s.txExecContext(ctx, tx, `INSERT INTO account_grants (`+accountGrantColumns+`) VALUES(?,?,?,?,?,?)
		ON CONFLICT(account_id,admin_id) DO UPDATE SET permissions_json=excluded.permissions_json,granted_by=excluded.granted_by,updated_at=excluded.updated_at`,
		g.AccountID, g.AdminID, g.PermissionsJSON, g.GrantedBy, now, now)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteAccountGrant(ctx context.Context, adminID, accountID int64) error {
	// Revocation keeps an override; removing it would restore global permissions.
	return s.PutAccountGrant(ctx, AccountGrant{AdminID: adminID, AccountID: accountID, PermissionsJSON: "[]", GrantedBy: adminID})
}

func (s *Store) AccountGrantsConfigured(ctx context.Context, adminID int64) (bool, error) {
	var configured bool
	err := s.queryRowContext(ctx, `SELECT account_grants_configured FROM admins WHERE id=?`, adminID).Scan(&configured)
	return configured, err
}

func (s *Store) CheckAccountGrant(ctx context.Context, accountID, adminID int64, permission string) (bool, error) {
	if accountID < 0 || adminID <= 0 || !validAccountGrantPermission(permission) {
		return false, ErrDeviceFirstInput
	}
	rows, err := s.ListAccountGrants(ctx, adminID)
	if err != nil {
		return false, err
	}
	// Read the sticky marker after the rows so initial configuration fails closed.
	configured, err := s.AccountGrantsConfigured(ctx, adminID)
	if err != nil {
		return false, err
	}
	var global, scoped map[string]bool
	globalRestricted := false
	for _, row := range rows {
		permissions, err := accountGrantPermissions(row.PermissionsJSON)
		if err != nil {
			return false, err
		}
		if row.AccountID == 0 {
			global = permissions
		}
		if row.AccountID == accountID {
			scoped = permissions
		}
		if row.AccountID > 0 && !permissions[permission] {
			globalRestricted = true
		}
	}
	if !configured && len(rows) == 0 {
		return true, nil
	}
	if accountID == 0 {
		return global[permission] && !globalRestricted, nil
	}
	if scoped != nil {
		return scoped[permission], nil
	}
	return global[permission], nil
}
