package httpserver

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/service"
	"icloud-api/internal/store"
)

func (s *Server) adminSystemPacing(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	rows, err := s.store.ListAccountPacing(c.Request.Context(), s.now().UTC())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items := make([]service.AccountPacing, 0)
	summary := map[string]int{"total_accounts": 0, "accelerated": 0, "standard": 0, "cautious": 0, "cooldown": 0}
	for _, row := range rows {
		if !grants.allows(row.AccountID, adminPermissionView) {
			continue
		}
		items = append(items, row)
		summary["total_accounts"]++
		summary[row.PacingTier]++
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"summary": summary, "items": items})
}

func (s *Server) adminAccountPacing(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "account id must be positive")
		return
	}
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || (body.Mode != "auto" && body.Mode != "pinned_cautious" && body.Mode != "reset_window") {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "mode must be auto, pinned_cautious or reset_window")
		return
	}
	actor, now := mustSession(c), s.now().UTC()
	err = s.store.SetAccountPacing(c.Request.Context(), id, body.Mode, now, domain.AuditLog{
		AdminID: &actor.AdminID, Username: actor.Username, Action: "account.pacing.update",
		ResourceType: "account", ResourceID: strconv.FormatInt(id, 10), Result: "success", Detail: "mode=" + body.Mode,
		IP: c.ClientIP(), RequestID: c.GetString(requestIDKey),
	})
	if errors.Is(err, store.ErrNotFound) {
		writeAdminAPIError(c, 404, "NOT_FOUND", "account not found")
		return
	}
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	row, err := s.store.GetAccountPacing(c.Request.Context(), id, now)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, row)
}
