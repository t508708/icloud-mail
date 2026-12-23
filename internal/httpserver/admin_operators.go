package httpserver

import (
	"errors"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
	"net/http"
	"strconv"
)

func (s *Server) registerAdminOperators(protected *gin.RouterGroup) {
	for _, path := range []string{"/admin/operators", "/operators"} {
		s.registerAdminOperatorGroup(protected.Group(path))
	}
}
func (s *Server) registerAdminOperatorGroup(group *gin.RouterGroup) {
	group.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageKeys) {
			c.Abort()
			return
		}
		c.Next()
	})
	group.GET("", s.adminAPIListOperators)
	group.POST("", s.adminAPIMutateOperator)
	group.PATCH("/:id", s.adminAPIMutateOperator)
	group.DELETE("/:id", s.adminAPIMutateOperator)
}
func (s *Server) adminAPIListOperators(c *gin.Context) {
	items, err := s.store.ListAdminOperators(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	templates := []gin.H{}
	counts := map[string]int{}
	for _, item := range items {
		counts[item.RoleTemplate]++
	}
	for _, role := range [][3]string{{"super_admin", "Super administrator", "All permissions"}, {"ops", "Operations", "Account and sign-in operations"}, {"support_readonly", "Support", "Read-only access"}, {"client_portal", "Client portal", "Read assigned accounts"}, {"custom", "Custom", "Selected permissions"}} {
		templates = append(templates, gin.H{"key": role[0], "label": role[1], "description": role[2], "default_permissions": store.OperatorRoleTemplates[role[0]], "member_count": counts[role[0]]})
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items, "role_templates": templates})
}
func (s *Server) adminAPIMutateOperator(c *gin.Context) {
	id := int64(0)
	var err error
	if c.Request.Method != http.MethodPost {
		id, err = strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil || id <= 0 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "invalid operator id")
			return
		}
	}
	var input *store.AdminOperatorInput
	var password *string
	if c.Request.Method != http.MethodDelete {
		var body struct {
			store.AdminOperatorInput
			Username    *string `json:"username"`
			Password    *string `json:"password"`
			NewPassword *string `json:"new_password"`
		}
		if !decodeAdminAPIJSON(c, &body) {
			return
		}
		create := id == 0
		if create && (body.Username == nil || body.Password == nil || body.RoleTemplate == nil || body.Disabled != nil || body.NewPassword != nil || body.RevokeSessions) || !create && (body.Username != nil || body.Password != nil) {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "invalid operator fields")
			return
		}
		input = &body.AdminOperatorInput
		if body.Username != nil {
			input.Username = *body.Username
		}
		password = body.NewPassword
		if create {
			password = body.Password
		}
	}
	actor := mustSession(c)
	if err := s.store.CheckOperatorMutation(c.Request.Context(), actor.AdminID, id, input); err != nil {
		switch {
		case errors.Is(err, store.ErrSuperAdminRequired):
			s.adminAPIDenyResourcePermission(c, 0, "super_admin")
		case errors.Is(err, store.ErrDeviceFirstInput):
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "invalid operator configuration")
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	if password != nil {
		if len(*password) < 12 || len(*password) > 72 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "password length must be 12..72 bytes")
			return
		}
		hash, e := bcrypt.GenerateFromPassword([]byte(*password), 12)
		if e != nil {
			s.writeAdminAPIInternalError(c, e)
			return
		}
		input.PasswordHash = string(hash)
	}
	action := map[string]string{"POST": "operator.create", "PATCH": "operator.update", "DELETE": "operator.delete"}[c.Request.Method]
	s.eventPublicationMu.Lock()
	id, err = s.store.MutateAdminOperator(c.Request.Context(), actor.AdminID, id, input, domain.AuditLog{Username: actor.Username, Action: action, IP: c.ClientIP(), RequestID: requestID(c)})
	s.finishEventAuthChange()
	if err != nil {
		s.audit(c, &actor.AdminID, actor.Username, action, "admin_operator", c.Param("id"), "failed", "")
		switch {
		case errors.Is(err, store.ErrSuperAdminRequired):
			writeAdminAPIError(c, http.StatusForbidden, "PERMISSION_DENIED", "此操作需要超级管理员权限")
		case errors.Is(err, store.ErrLastSuperAdmin), errors.Is(err, store.ErrSelfModification):
			writeAdminAPIError(c, 409, err.Error(), err.Error())
		case errors.Is(err, store.ErrNotFound):
			writeAdminAPIError(c, 404, "NOT_FOUND", "operator not found")
		case errors.Is(err, store.ErrDeviceFirstInput):
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "invalid operator configuration")
		case adminAPIUniqueConstraint(err):
			writeAdminAPIError(c, 409, "OPERATOR_EXISTS", "operator username already exists")
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	if input == nil {
		c.Status(http.StatusNoContent)
		return
	}
	items, err := s.store.ListAdminOperators(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	for _, item := range items {
		if item.ID == id {
			status := map[string]int{"POST": http.StatusCreated, "PATCH": http.StatusOK}[c.Request.Method]
			writeAdminAPIData(c, status, item)
			return
		}
	}
	writeAdminAPIError(c, 404, "NOT_FOUND", "operator not found")
}
