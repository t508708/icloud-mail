package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

type privilegeQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type adminPrivilegeState struct {
	AdminID      int64
	RoleTemplate string
	Disabled     bool
	Configured   bool
	Global       map[string]bool
	Scoped       map[int64]map[string]bool
}

func (st adminPrivilegeState) isLegacyUnconfigured() bool {
	return !st.Configured && len(st.Global) == 0 && len(st.Scoped) == 0
}

// grantedUnlistedAllows reports whether the admin's configured permissions
// grant permission on arbitrary accounts without an explicit override row.
// It ignores st.Disabled so disabled high-privilege targets cannot be modified
// or re-enabled by a lower-privilege actor.
func (st adminPrivilegeState) grantedUnlistedAllows(permission string) bool {
	if st.AdminID <= 0 || !validAccountGrantPermission(permission) {
		return false
	}
	if st.isLegacyUnconfigured() {
		return true
	}
	return st.Global[permission]
}

// grantedAllows reports whether the admin's configured permissions grant
// permission on accountID (0 for global endpoints, >0 for a specific account).
func (st adminPrivilegeState) grantedAllows(accountID int64, permission string) bool {
	if st.AdminID <= 0 || accountID < 0 || !validAccountGrantPermission(permission) {
		return false
	}
	if st.isLegacyUnconfigured() {
		return true
	}
	if accountID == 0 {
		if !st.Global[permission] {
			return false
		}
		for id, perms := range st.Scoped {
			if id > 0 && !perms[permission] {
				return false
			}
		}
		return true
	}
	if perms, exists := st.Scoped[accountID]; exists {
		return perms[permission]
	}
	return st.Global[permission]
}

func (st adminPrivilegeState) isFullSuperAdmin() bool {
	if st.AdminID <= 0 || st.Disabled || st.RoleTemplate != "super_admin" {
		return false
	}
	for _, p := range OperatorRoleTemplates["super_admin"] {
		if !st.grantedAllows(0, p) {
			return false
		}
	}
	return true
}

func clonePermissionMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		if v {
			out[k] = true
		}
	}
	return out
}

func (st adminPrivilegeState) withAccountGrantOverride(accountID int64, perms map[string]bool) adminPrivilegeState {
	next := adminPrivilegeState{
		AdminID:      st.AdminID,
		RoleTemplate: st.RoleTemplate,
		Disabled:     st.Disabled,
		Configured:   true,
		Global:       clonePermissionMap(st.Global),
		Scoped:       make(map[int64]map[string]bool, len(st.Scoped)+1),
	}
	for id, row := range st.Scoped {
		next.Scoped[id] = clonePermissionMap(row)
	}
	if accountID == 0 {
		next.Global = clonePermissionMap(perms)
	} else {
		next.Scoped[accountID] = clonePermissionMap(perms)
	}
	return next
}

// privilegeSubsetOf returns true iff every permission conferred by target
// (across global endpoints, all explicitly scoped accounts, and unlisted
// accounts inherited from account_id=0) is also held by actor.
func privilegeSubsetOf(target, actor adminPrivilegeState) bool {
	if actor.AdminID <= 0 || actor.Disabled {
		return false
	}
	if actor.isFullSuperAdmin() {
		return true
	}
	accountIDs := make(map[int64]struct{}, len(target.Scoped)+len(actor.Scoped))
	for id := range target.Scoped {
		if id > 0 {
			accountIDs[id] = struct{}{}
		}
	}
	for id := range actor.Scoped {
		if id > 0 {
			accountIDs[id] = struct{}{}
		}
	}
	for _, p := range OperatorRoleTemplates["super_admin"] {
		if target.grantedUnlistedAllows(p) && !actor.grantedUnlistedAllows(p) {
			return false
		}
		if target.grantedAllows(0, p) && !actor.grantedAllows(0, p) {
			return false
		}
		for id := range accountIDs {
			if target.grantedAllows(id, p) && !actor.grantedAllows(id, p) {
				return false
			}
		}
	}
	return true
}

func (s *Store) loadAdminPrivilegeState(ctx context.Context, q privilegeQuerier, adminID int64, forUpdate bool) (adminPrivilegeState, error) {
	st := adminPrivilegeState{
		Global: make(map[string]bool),
		Scoped: make(map[int64]map[string]bool),
	}
	query := `SELECT id, role_template, disabled, account_grants_configured FROM admins WHERE id = ?`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	if err := q.QueryRowContext(ctx, s.rebind(query), adminID).Scan(&st.AdminID, &st.RoleTemplate, &st.Disabled, &st.Configured); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return adminPrivilegeState{}, ErrNotFound
		}
		return adminPrivilegeState{}, err
	}
	rows, err := q.QueryContext(ctx, s.rebind(`SELECT account_id, permissions_json FROM account_grants WHERE admin_id = ? ORDER BY account_id`), adminID)
	if err != nil {
		return adminPrivilegeState{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var accountID int64
		var raw string
		if err := rows.Scan(&accountID, &raw); err != nil {
			return adminPrivilegeState{}, err
		}
		perms, err := accountGrantPermissions(raw)
		if err != nil {
			return adminPrivilegeState{}, err
		}
		if accountID == 0 {
			st.Global = perms
		} else if accountID > 0 {
			st.Scoped[accountID] = perms
		}
	}
	if err := rows.Err(); err != nil {
		return adminPrivilegeState{}, err
	}
	return st, nil
}

func (s *Store) loadActorAndTargetPrivileges(ctx context.Context, q privilegeQuerier, actorID, targetID int64, forUpdate bool) (actor adminPrivilegeState, target adminPrivilegeState, targetExists bool, err error) {
	if targetID <= 0 {
		actor, err = s.loadAdminPrivilegeState(ctx, q, actorID, forUpdate)
		if errors.Is(err, ErrNotFound) {
			return adminPrivilegeState{}, adminPrivilegeState{}, false, ErrSuperAdminRequired
		}
		return actor, adminPrivilegeState{}, false, err
	}
	if actorID == targetID {
		actor, err = s.loadAdminPrivilegeState(ctx, q, actorID, forUpdate)
		if err != nil {
			return adminPrivilegeState{}, adminPrivilegeState{}, false, err
		}
		return actor, actor, true, nil
	}
	// Always lock/read in ascending id order to prevent deadlocks under FOR UPDATE.
	if actorID < targetID {
		actor, err = s.loadAdminPrivilegeState(ctx, q, actorID, forUpdate)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return adminPrivilegeState{}, adminPrivilegeState{}, false, err
		}
		actorMissing := errors.Is(err, ErrNotFound)
		target, err = s.loadAdminPrivilegeState(ctx, q, targetID, forUpdate)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return adminPrivilegeState{}, adminPrivilegeState{}, false, err
		}
		targetExists = !errors.Is(err, ErrNotFound)
		if actorMissing {
			if !targetExists {
				return adminPrivilegeState{}, adminPrivilegeState{}, false, ErrNotFound
			}
			return adminPrivilegeState{}, target, true, ErrSuperAdminRequired
		}
		return actor, target, targetExists, nil
	}
	target, err = s.loadAdminPrivilegeState(ctx, q, targetID, forUpdate)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return adminPrivilegeState{}, adminPrivilegeState{}, false, err
	}
	targetExists = !errors.Is(err, ErrNotFound)
	actor, err = s.loadAdminPrivilegeState(ctx, q, actorID, forUpdate)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return adminPrivilegeState{}, adminPrivilegeState{}, false, err
	}
	if errors.Is(err, ErrNotFound) {
		if !targetExists {
			return adminPrivilegeState{}, adminPrivilegeState{}, false, ErrNotFound
		}
		return adminPrivilegeState{}, target, true, ErrSuperAdminRequired
	}
	return actor, target, targetExists, nil
}

func buildDesiredOperatorPrivilegeState(create bool, target adminPrivilegeState, in *AdminOperatorInput) (adminPrivilegeState, error) {
	if in == nil {
		return target, nil
	}
	nextRole := "custom"
	if !create {
		nextRole = target.RoleTemplate
	}
	replace := create
	if in.RoleTemplate != nil {
		nextRole = *in.RoleTemplate
		replace = true
	}
	replace = replace || in.ScopedAccountIDs != nil || in.GlobalPermissions != nil
	if _, ok := OperatorRoleTemplates[nextRole]; !ok || (in.GlobalPermissions != nil && nextRole != "custom") {
		return adminPrivilegeState{}, ErrDeviceFirstInput
	}
	if !replace {
		return target, nil
	}

	var scopes []int64
	if in.ScopedAccountIDs != nil {
		scopes = append([]int64(nil), (*in.ScopedAccountIDs)...)
	} else if !create {
		scopes = make([]int64, 0, len(target.Scoped))
		for id := range target.Scoped {
			if id > 0 {
				scopes = append(scopes, id)
			}
		}
		sort.Slice(scopes, func(i, j int) bool { return scopes[i] < scopes[j] })
	}
	perms := append([]string(nil), OperatorRoleTemplates[nextRole]...)
	if !create && nextRole == "custom" && in.RoleTemplate == nil && in.GlobalPermissions == nil {
		perms = perms[:0]
		for _, p := range OperatorRoleTemplates["super_admin"] {
			if target.Global[p] {
				perms = append(perms, p)
			}
		}
	}
	if in.GlobalPermissions != nil {
		perms = append([]string(nil), (*in.GlobalPermissions)...)
	}
	permSet := make(map[string]bool, len(perms))
	for _, p := range perms {
		if !validAccountGrantPermission(p) {
			return adminPrivilegeState{}, ErrDeviceFirstInput
		}
		permSet[p] = true
	}
	if nextRole == "client_portal" && len(scopes) == 0 {
		return adminPrivilegeState{}, ErrDeviceFirstInput
	}
	if nextRole == "super_admin" {
		scopes = nil
	}
	seen := make(map[int64]bool, len(scopes))
	for _, accountID := range scopes {
		if accountID <= 0 || seen[accountID] {
			return adminPrivilegeState{}, ErrDeviceFirstInput
		}
		seen[accountID] = true
	}

	desiredID := target.AdminID
	if desiredID <= 0 {
		desiredID = 1
	}
	desired := adminPrivilegeState{
		AdminID:      desiredID,
		RoleTemplate: nextRole,
		Configured:   true,
		Global:       make(map[string]bool),
		Scoped:       make(map[int64]map[string]bool, len(scopes)),
	}
	globalEmpty := nextRole == "client_portal" || ((nextRole == "support_readonly" || nextRole == "ops") && len(scopes) > 0)
	if !globalEmpty {
		desired.Global = clonePermissionMap(permSet)
	}
	for _, accountID := range scopes {
		desired.Scoped[accountID] = clonePermissionMap(permSet)
	}
	return desired, nil
}

func (s *Store) countFullSuperAdmins(ctx context.Context, q privilegeQuerier) (int, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM admins WHERE role_template='super_admin' AND disabled=FALSE ORDER BY id`)
	if err != nil {
		return 0, err
	}
	ids, err := collectBatchRows(rows, func(row rowScanner) (id int64, err error) {
		err = row.Scan(&id)
		return
	})
	if err != nil {
		return 0, err
	}
	count := 0
	for _, id := range ids {
		st, err := s.loadAdminPrivilegeState(ctx, q, id, false)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return 0, err
		}
		if st.isFullSuperAdmin() {
			count++
		}
	}
	return count, nil
}

func checkOperatorMutationState(actor adminPrivilegeState, target adminPrivilegeState, targetExists bool, create bool, in *AdminOperatorInput) error {
	if actor.AdminID <= 0 || actor.Disabled {
		return ErrSuperAdminRequired
	}
	if actor.isFullSuperAdmin() {
		return nil
	}
	if !actor.grantedAllows(0, "manage_keys") {
		return ErrSuperAdminRequired
	}
	if in != nil && in.RoleTemplate != nil && *in.RoleTemplate == "super_admin" {
		return ErrSuperAdminRequired
	}
	if !create && !targetExists {
		// Let MutateAdminOperator report ErrNotFound (404) for non-existent targets.
		return nil
	}
	if targetExists {
		if target.RoleTemplate == "super_admin" {
			return ErrSuperAdminRequired
		}
		if !privilegeSubsetOf(target, actor) {
			return ErrSuperAdminRequired
		}
	}
	if in != nil {
		desired, err := buildDesiredOperatorPrivilegeState(create, target, in)
		if err != nil {
			return err
		}
		if !privilegeSubsetOf(desired, actor) {
			return ErrSuperAdminRequired
		}
	}
	return nil
}

func (s *Store) checkOperatorMutationWithQuerier(ctx context.Context, q privilegeQuerier, actorID, targetID int64, in *AdminOperatorInput) error {
	if actorID <= 0 {
		return ErrSuperAdminRequired
	}
	actor, target, targetExists, err := s.loadActorAndTargetPrivileges(ctx, q, actorID, targetID, false)
	if err != nil {
		if errors.Is(err, ErrNotFound) && targetID > 0 {
			return nil
		}
		return err
	}
	return checkOperatorMutationState(actor, target, targetExists, targetID == 0, in)
}

func checkAccountGrantMutationState(actor, target adminPrivilegeState, accountID int64, newPerms map[string]bool) error {
	if actor.AdminID <= 0 || actor.Disabled {
		return ErrSuperAdminRequired
	}
	if actor.isFullSuperAdmin() {
		return nil
	}
	if !actor.grantedAllows(accountID, "manage_keys") {
		return ErrSuperAdminRequired
	}
	if !target.Configured && !actor.grantedAllows(0, "manage_keys") {
		return ErrSuperAdminRequired
	}
	if target.RoleTemplate == "super_admin" && actor.AdminID != target.AdminID {
		return ErrSuperAdminRequired
	}
	if !privilegeSubsetOf(target, actor) {
		return ErrSuperAdminRequired
	}
	desired := target.withAccountGrantOverride(accountID, newPerms)
	if !privilegeSubsetOf(desired, actor) {
		return ErrSuperAdminRequired
	}
	return nil
}

func (s *Store) checkAccountGrantMutationTx(ctx context.Context, tx *sql.Tx, actorID, targetID, accountID int64, newPerms map[string]bool) error {
	if actorID <= 0 || targetID <= 0 {
		return ErrDeviceFirstInput
	}
	actor, target, targetExists, err := s.loadActorAndTargetPrivileges(ctx, tx, actorID, targetID, false)
	if err != nil {
		return err
	}
	if !targetExists {
		return ErrNotFound
	}
	if err := checkAccountGrantMutationState(actor, target, accountID, newPerms); err != nil {
		return err
	}
	if target.isFullSuperAdmin() {
		desired := target.withAccountGrantOverride(accountID, newPerms)
		if !desired.isFullSuperAdmin() {
			fullSuperAdmins, err := s.countFullSuperAdmins(ctx, tx)
			if err != nil {
				return err
			}
			if fullSuperAdmins <= 1 {
				return ErrLastSuperAdmin
			}
		}
	}
	return nil
}
