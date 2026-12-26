package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/store"
)

const (
	adminPermissionView           = "view"
	adminPermissionManageAccount  = "manage_account"
	adminPermissionWriteHMEFamily = "write_hme_family"
	adminPermissionApproveSignin  = "approve_signin"
	adminPermissionManageBilling  = "manage_billing"
	adminPermissionManageKeys     = "manage_keys"
	adminGrantSnapshotKey         = "admin_resource_grants"
)

// A configured administrator with no rows remains configured; deleting the
// last row must never restore legacy access. Account zero grants the named
// permissions across accounts, without implying any additional permissions.
type adminGrantRepository interface {
	ListAccountGrants(context.Context, int64) ([]store.AccountGrant, error)
	AccountGrantsConfigured(context.Context, int64) (bool, error)
	SetAccountGrant(context.Context, store.AccountGrant) error
	DeleteAccountGrant(context.Context, int64, int64) error
}

type adminGrantSnapshot struct {
	adminID     int64
	configured  bool
	permissions map[int64]map[string]bool
	rows        []store.AccountGrant
}

func validAdminPermission(permission string) bool {
	switch permission {
	case adminPermissionView, adminPermissionManageAccount, adminPermissionWriteHMEFamily,
		adminPermissionApproveSignin, adminPermissionManageBilling, adminPermissionManageKeys:
		return true
	}
	return false
}

func loadAdminGrantSnapshot(ctx context.Context, repository adminGrantRepository, adminID int64) (*adminGrantSnapshot, error) {
	return refreshAdminGrantSnapshot(ctx, repository, adminID, nil)
}

func refreshAdminGrantSnapshot(ctx context.Context, repository adminGrantRepository, adminID int64, previous *adminGrantSnapshot) (*adminGrantSnapshot, error) {
	if repository == nil || adminID <= 0 {
		return nil, errors.New("administrator grants repository or session unavailable")
	}
	rows, err := repository.ListAccountGrants(ctx, adminID)
	if err != nil {
		return nil, err
	}
	// Read the sticky marker last so first-time configuration during the list
	// read can only restrict access, rather than accidentally restore legacy mode.
	configured := len(rows) != 0
	if !configured {
		configured, err = repository.AccountGrantsConfigured(ctx, adminID)
		if err != nil {
			return nil, err
		}
	}
	// Compare the full ordered grant revision. Multiple writes can share a timestamp.
	if previous != nil && previous.adminID == adminID && previous.configured == configured && slices.Equal(previous.rows, rows) {
		return previous, nil
	}
	snapshot := &adminGrantSnapshot{adminID: adminID, configured: configured, permissions: make(map[int64]map[string]bool), rows: rows}
	for _, row := range rows {
		if row.AdminID != adminID || row.AccountID < 0 {
			return nil, errors.New("invalid administrator grant owner or account")
		}
		permissions, err := decodeAdminGrantPermissions(row.PermissionsJSON)
		if err != nil {
			return nil, err
		}
		if _, duplicate := snapshot.permissions[row.AccountID]; duplicate {
			return nil, errors.New("duplicate administrator account grants")
		}
		snapshot.permissions[row.AccountID] = permissions
	}
	return snapshot, nil
}

func (snapshot *adminGrantSnapshot) allows(accountID int64, permission string) bool {
	if snapshot == nil || snapshot.adminID <= 0 || accountID < 0 || !validAdminPermission(permission) {
		return false
	}
	if !snapshot.configured {
		return true
	}
	if accountID == 0 {
		if !snapshot.permissions[0][permission] {
			return false
		}
		// A global response includes every account; explicit account-level
		// restrictions must force aggregate handlers through their filter path.
		for id, permissions := range snapshot.permissions {
			if id > 0 && !permissions[permission] {
				return false
			}
		}
		return true
	}
	if permissions, exists := snapshot.permissions[accountID]; exists {
		return permissions[permission]
	}
	return snapshot.permissions[0][permission]
}

// cacheKey returns a deterministic RBAC visibility signature so short-TTL read
// caches never mix data across administrators with different account grants.
func (snapshot *adminGrantSnapshot) cacheKey() string {
	if snapshot == nil || snapshot.adminID <= 0 {
		return "none"
	}
	if !snapshot.configured {
		return "unrestricted"
	}
	accountIDs := make([]int64, 0, len(snapshot.permissions))
	for id := range snapshot.permissions {
		accountIDs = append(accountIDs, id)
	}
	sort.Slice(accountIDs, func(i, j int) bool { return accountIDs[i] < accountIDs[j] })
	var b strings.Builder
	b.WriteString("rbac:")
	b.WriteString(strconv.FormatInt(snapshot.adminID, 10))
	for _, id := range accountIDs {
		b.WriteByte('|')
		b.WriteString(strconv.FormatInt(id, 10))
		b.WriteByte('=')
		perms := snapshot.permissions[id]
		names := make([]string, 0, len(perms))
		for p, allowed := range perms {
			if allowed {
				names = append(names, p)
			}
		}
		sort.Strings(names)
		b.WriteString(strings.Join(names, ","))
	}
	return b.String()
}

func decodeAdminGrantPermissions(raw string) (map[string]bool, error) {
	var permissions map[string]bool
	if err := json.Unmarshal([]byte(raw), &permissions); err != nil || permissions == nil {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil || list == nil {
			return nil, errors.New("invalid persisted administrator permissions")
		}
		permissions = make(map[string]bool)
		for _, permission := range list {
			permissions[permission] = true
		}
	}
	for permission := range permissions {
		if !validAdminPermission(permission) {
			return nil, errors.New("unknown persisted administrator permission")
		}
	}
	return permissions, nil
}

func (s *Server) adminAPIGrantSnapshot(c *gin.Context) (*adminGrantSnapshot, error) {
	if c == nil || c.Request == nil {
		return &adminGrantSnapshot{}, nil
	}
	adminID := mustSession(c).AdminID
	if value, exists := c.Get(adminGrantSnapshotKey); exists {
		if snapshot, ok := value.(*adminGrantSnapshot); ok && snapshot != nil && snapshot.adminID == adminID {
			return snapshot, nil
		}
	}
	repository, _ := any(s.store).(adminGrantRepository)
	snapshot, err := loadAdminGrantSnapshot(c.Request.Context(), repository, adminID)
	if err == nil {
		c.Set(adminGrantSnapshotKey, snapshot)
		c.Set("admin_grant_repository", repository)
	}
	return snapshot, err
}

// adminAPICanViewAccount is intended for filtering aggregate account responses.
// Callers must stop building a response when err is non-nil.
func (s *Server) adminAPICanViewAccount(c *gin.Context, accountID int64) (bool, error) {
	if accountID <= 0 {
		return false, nil
	}
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		return false, err
	}
	return snapshot.allows(accountID, adminPermissionView), nil
}

// Automatic Store code generation requires both billing and sign-in approval.
func (s *Server) adminAPIRequireStoreLoginOptions(c *gin.Context, accountID int64, localCode bool) bool {
	if !s.adminAPIRequireAccountPermission(c, accountID, adminPermissionManageBilling) {
		return false
	}
	if s.familyService != nil {
		if ready, err := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), accountID); err == nil {
			localCode = localCode || ready
		}
	}
	return !localCode || s.adminAPIRequireAccountPermission(c, accountID, adminPermissionApproveSignin)
}

// Challenge handlers obtain accountID from the persisted challenge.
func (s *Server) adminAPIRequireAccountPermission(c *gin.Context, accountID int64, permission string) bool {
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		c.Abort()
		return false
	}
	if !snapshot.allows(accountID, permission) {
		s.adminAPIDenyResourcePermission(c, accountID, permission)
		return false
	}
	return true
}

func (s *Server) adminAPIRequireAnyAccountPermission(c *gin.Context, accountID int64, permissions ...string) bool {
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		c.Abort()
		return false
	}
	for _, p := range permissions {
		if snapshot.allows(accountID, p) {
			return true
		}
	}
	denied := "unknown"
	if len(permissions) > 0 {
		denied = strings.Join(permissions, "|")
	}
	s.adminAPIDenyResourcePermission(c, accountID, denied)
	return false
}

func (s *Server) adminAPIDenyResourcePermission(c *gin.Context, accountID int64, permission string) {
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "resource_authorization", "account", strconv.FormatInt(accountID, 10), "denied", "permission="+permission)
	writeAdminAPIError(c, http.StatusForbidden, "PERMISSION_DENIED", "当前管理员未获此项资源权限")
	c.Abort()
}

func (s *Server) registerAdminGrantRoutes(protected *gin.RouterGroup) {
	repository, _ := any(s.store).(adminGrantRepository)
	s.registerAdminGrantRoutesWithRepository(protected, repository)
}

func (s *Server) registerAdminGrantRoutesWithRepository(protected *gin.RouterGroup, repository adminGrantRepository) {
	grants := protected.Group("/admin/grants")
	// Keep the configuration routes protected even when mounted separately.
	grants.Use(func(c *gin.Context) {
		snapshot, err := loadAdminGrantSnapshot(c.Request.Context(), repository, mustSession(c).AdminID)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			c.Abort()
			return
		}
		c.Set(adminGrantSnapshotKey, snapshot)
		c.Set("admin_grant_repository", repository)
		c.Header("Cache-Control", "no-store")
		c.Next()
	})
	grants.GET("", func(c *gin.Context) {
		accountID, err := strconv.ParseInt(c.Query("account_id"), 10, 64)
		if err != nil || accountID < 0 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account_id 应为非负整数")
			return
		}
		if !s.adminAPIRequireAccountPermission(c, accountID, adminPermissionManageKeys) {
			return
		}
		filterAdminID := mustSession(c).AdminID
		if raw, exists := c.GetQuery("admin_id"); exists {
			filterAdminID, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || filterAdminID <= 0 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "admin_id 应为正整数")
				return
			}
		}
		rows, err := repository.ListAccountGrants(c.Request.Context(), filterAdminID)
		if err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		type grantDTO struct {
			AdminID         int64     `json:"admin_id"`
			AccountID       int64     `json:"account_id"`
			Permissions     []string  `json:"permissions"`
			PermissionsJSON string    `json:"permissions_json"`
			GrantedBy       int64     `json:"granted_by"`
			CreatedAt       time.Time `json:"created_at"`
			UpdatedAt       time.Time `json:"updated_at"`
		}
		items := make([]grantDTO, 0, len(rows))
		for _, row := range rows {
			if row.AdminID != filterAdminID || row.AccountID < 0 {
				s.writeAdminAPIInternalError(c, errors.New("invalid account grant resource"))
				return
			}
			if row.AccountID != accountID {
				continue
			}
			allowed, err := decodeAdminGrantPermissions(row.PermissionsJSON)
			if err != nil {
				s.writeAdminAPIInternalError(c, err)
				return
			}
			permissions := make([]string, 0, len(allowed))
			for permission, enabled := range allowed {
				if enabled {
					permissions = append(permissions, permission)
				}
			}
			sort.Strings(permissions)
			items = append(items, grantDTO{AdminID: row.AdminID, AccountID: accountID, Permissions: permissions, PermissionsJSON: row.PermissionsJSON, GrantedBy: row.GrantedBy, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].AdminID < items[j].AdminID })
		writeAdminAPIData(c, http.StatusOK, gin.H{"account_id": accountID, "items": items})
	})
	grants.PUT("", func(c *gin.Context) {
		var input struct {
			AdminID     int64    `json:"admin_id"`
			AccountID   *int64   `json:"account_id"`
			Permissions []string `json:"permissions"`
		}
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		if input.AdminID <= 0 || input.AccountID == nil || *input.AccountID < 0 || input.Permissions == nil || len(input.Permissions) > 6 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请填写管理员、账号和权限数组")
			return
		}
		if !s.adminAPIRequireAccountPermission(c, *input.AccountID, adminPermissionManageKeys) {
			return
		}
		if !s.adminAPIAuthorizeGrantSubject(c, repository, input.AdminID) {
			return
		}
		seen := make(map[string]bool)
		for _, permission := range input.Permissions {
			if !validAdminPermission(permission) || seen[permission] {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "权限名称无效或重复")
				return
			}
			seen[permission] = true
			if !s.adminAPIRequireAccountPermission(c, *input.AccountID, permission) {
				return
			}
		}
		sort.Strings(input.Permissions)
		permissions, _ := json.Marshal(input.Permissions)
		actor := mustSession(c)
		grant := store.AccountGrant{AdminID: input.AdminID, AccountID: *input.AccountID, PermissionsJSON: string(permissions), GrantedBy: actor.AdminID}
		if err := s.setEventAccountGrant(c.Request.Context(), repository, grant); err != nil {
			s.auditAdminGrantMutation(c, input.AdminID, *input.AccountID, "grant_put", "failed")
			s.writeAdminGrantMutationError(c, *input.AccountID, err)
			return
		}
		s.auditAdminGrantMutation(c, input.AdminID, *input.AccountID, "grant_put", "success")
		c.Set(publicationCommittedKey, true)
		writeAdminAPIData(c, http.StatusOK, gin.H{"admin_id": input.AdminID, "account_id": *input.AccountID, "permissions": input.Permissions, "granted_by": actor.AdminID})
	})
	grants.DELETE("", func(c *gin.Context) {
		var input struct {
			AdminID   int64  `json:"admin_id"`
			AccountID *int64 `json:"account_id"`
		}
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		if input.AdminID <= 0 || input.AccountID == nil || *input.AccountID < 0 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请填写管理员和账号")
			return
		}
		if !s.adminAPIRequireAccountPermission(c, *input.AccountID, adminPermissionManageKeys) {
			return
		}
		if !s.adminAPIAuthorizeGrantSubject(c, repository, input.AdminID) {
			return
		}
		// Keep an explicit denial so revocation never restores global inheritance.
		grant := store.AccountGrant{AdminID: input.AdminID, AccountID: *input.AccountID, PermissionsJSON: "[]", GrantedBy: mustSession(c).AdminID}
		if err := s.setEventAccountGrant(c.Request.Context(), repository, grant); err != nil {
			s.auditAdminGrantMutation(c, input.AdminID, *input.AccountID, "grant_delete", "failed")
			s.writeAdminGrantMutationError(c, *input.AccountID, err)
			return
		}
		if *input.AccountID == 0 {
			rows, listErr := repository.ListAccountGrants(c.Request.Context(), input.AdminID)
			if listErr != nil {
				s.auditAdminGrantMutation(c, input.AdminID, 0, "grant_delete", "failed")
				s.writeAdminAPIStoreReadError(c, listErr)
				return
			}
			for _, row := range rows {
				if row.AccountID <= 0 {
					continue
				}
				denial := store.AccountGrant{AdminID: input.AdminID, AccountID: row.AccountID, PermissionsJSON: "[]", GrantedBy: mustSession(c).AdminID}
				if err := s.setEventAccountGrant(c.Request.Context(), repository, denial); err != nil {
					s.auditAdminGrantMutation(c, input.AdminID, row.AccountID, "grant_delete", "failed")
					s.writeAdminGrantMutationError(c, row.AccountID, err)
					return
				}
			}
		}
		s.auditAdminGrantMutation(c, input.AdminID, *input.AccountID, "grant_delete", "success")
		c.Set(publicationCommittedKey, true)
		c.Status(http.StatusNoContent)
	})
}

func (s *Server) writeAdminGrantMutationError(c *gin.Context, accountID int64, err error) {
	switch {
	case errors.Is(err, store.ErrSuperAdminRequired):
		s.adminAPIDenyResourcePermission(c, accountID, "super_admin")
	case errors.Is(err, store.ErrLastSuperAdmin):
		writeAdminAPIError(c, http.StatusConflict, err.Error(), "至少需要保留一位完整权限的超级管理员")
	case errors.Is(err, store.ErrDeviceFirstInput):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "权限配置参数无效")
	default:
		s.writeAdminAPIStoreReadError(c, err)
	}
}

func (s *Server) setEventAccountGrant(ctx context.Context, repository adminGrantRepository, grant store.AccountGrant) error {
	if err := s.eventPublicationMu.LockContext(ctx); err != nil {
		return err
	}
	defer s.finishEventAuthChange()
	return repository.SetAccountGrant(ctx, grant)
}

func (snapshot *adminGrantSnapshot) unlistedAccountAllows(permission string) bool {
	if snapshot == nil || snapshot.adminID <= 0 || !validAdminPermission(permission) {
		return false
	}
	if !snapshot.configured {
		return true
	}
	return snapshot.permissions[0][permission]
}

func grantSnapshotSubsetOf(subject, actor *adminGrantSnapshot) bool {
	if actor == nil || actor.adminID <= 0 {
		return false
	}
	if !actor.configured {
		return true
	}
	if subject == nil || subject.adminID <= 0 {
		return false
	}
	accountIDs := make(map[int64]struct{}, len(subject.permissions)+len(actor.permissions))
	for id := range subject.permissions {
		if id > 0 {
			accountIDs[id] = struct{}{}
		}
	}
	for id := range actor.permissions {
		if id > 0 {
			accountIDs[id] = struct{}{}
		}
	}
	for _, permission := range store.OperatorRoleTemplates["super_admin"] {
		if subject.unlistedAccountAllows(permission) && !actor.unlistedAccountAllows(permission) {
			return false
		}
		if subject.allows(0, permission) && !actor.allows(0, permission) {
			return false
		}
		for id := range accountIDs {
			if subject.allows(id, permission) && !actor.allows(id, permission) {
				return false
			}
		}
	}
	return true
}

func (s *Server) adminAPIAuthorizeGrantSubject(c *gin.Context, repository adminGrantRepository, adminID int64) bool {
	actor, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	subject, err := loadAdminGrantSnapshot(c.Request.Context(), repository, adminID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return false
	}
	// First configuration changes the subject's authority across all accounts.
	// An account-scoped key manager may only edit already restricted subjects.
	if !subject.configured && !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageKeys) {
		return false
	}
	if !grantSnapshotSubsetOf(subject, actor) {
		s.adminAPIDenyResourcePermission(c, 0, "super_admin")
		return false
	}
	return true
}

func (s *Server) auditAdminGrantMutation(c *gin.Context, subjectAdminID, accountID int64, action, result string) {
	actor := mustSession(c)
	s.audit(c, &actor.AdminID, actor.Username, action, "account_grant", strconv.FormatInt(accountID, 10), result,
		"initiator_admin_id="+strconv.FormatInt(actor.AdminID, 10)+"; subject_admin_id="+strconv.FormatInt(subjectAdminID, 10))
}

func (s *Server) adminAPIResourceAuthorizationWithRepository(repository any) gin.HandlerFunc {
	grants, _ := repository.(adminGrantRepository)
	return func(c *gin.Context) {
		if mustSession(c).AdminID <= 0 {
			writeAdminAPIError(c, http.StatusUnauthorized, "AUTH_REQUIRED", "请先登录")
			c.Abort()
			return
		}
		snapshot, err := loadAdminGrantSnapshot(c.Request.Context(), grants, mustSession(c).AdminID)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			c.Abort()
			return
		}
		c.Set(adminGrantSnapshotKey, snapshot)
		c.Set("admin_grant_repository", grants)
		if !snapshot.configured {
			c.Next()
			return
		}
		policy := adminResourceRoutePolicy(c.Request.Method, c.FullPath())
		policy = adminAPIAliasCredentialPolicy(c, policy)
		if policy.public {
			c.Next()
			return
		}
		var challengeAccountID int64
		if policy.challenge {
			var ok bool
			challengeAccountID, policy.permissions, ok = s.adminAPIChallengeGrantPolicy(c, repository)
			if !ok {
				return
			}
		}
		if len(policy.permissions) == 0 {
			s.adminAPIDenyResourcePermission(c, 0, "unmapped_route")
			return
		}
		accountID := challengeAccountID
		if policy.account || policy.alias {
			var ok bool
			accountID, ok = adminAPIParseID(c)
			if !ok {
				c.Abort()
				return
			}
			if policy.alias {
				alias, err := s.store.GetAlias(c.Request.Context(), accountID)
				if err != nil {
					s.writeAdminAPIStoreReadError(c, err)
					c.Abort()
					return
				}
				accountID = alias.AccountID
			}
		}
		if policy.global {
			accountID = 0
		}
		if policy.anyPermission {
			matchedAny := false
			for _, permission := range policy.permissions {
				allowed := snapshot.allows(accountID, permission)
				if policy.globalFallback && !allowed {
					// A global grant still admits aggregate reads; the handler
					// filters explicitly revoked accounts from its response.
					allowed = snapshot.permissions[0][permission]
				}
				if policy.aggregate && !allowed {
					for candidate := range snapshot.permissions {
						if snapshot.allows(candidate, permission) {
							allowed = true
							break
						}
					}
				}
				if allowed {
					matchedAny = true
					break
				}
			}
			if !matchedAny {
				s.adminAPIDenyResourcePermission(c, accountID, strings.Join(policy.permissions, "|"))
				return
			}
		} else {
			for _, permission := range policy.permissions {
				allowed := snapshot.allows(accountID, permission)
				if policy.globalFallback && !allowed {
					// A global grant still admits aggregate reads; the handler
					// filters explicitly revoked accounts from its response.
					allowed = snapshot.permissions[0][permission]
				}
				if policy.aggregate && !allowed {
					for candidate := range snapshot.permissions {
						if snapshot.allows(candidate, permission) {
							allowed = true
							break
						}
					}
				}
				if !allowed {
					s.adminAPIDenyResourcePermission(c, accountID, permission)
					return
				}
			}
		}
		if policy.target && !s.adminAPIAuthorizeGrantTarget(c, snapshot, policy.permissions[0]) {
			return
		}
		c.Next()
	}
}
