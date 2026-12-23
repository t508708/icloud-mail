package httpserver

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

func (s *Server) adminAPIListAuditLogs(c *gin.Context) {
	if _, ok := adminListSort(c, "audit"); !ok {
		return
	}
	limit, offset, ok := adminAPIListPage(c)
	if !ok {
		return
	}
	action := strings.TrimSpace(c.Query("action"))
	resourceType := strings.TrimSpace(c.Query("resource_type"))
	result := strings.TrimSpace(c.Query("result"))
	username := strings.TrimSpace(c.Query("username"))
	excludeRoutine := strings.EqualFold(strings.TrimSpace(c.Query("exclude_routine")), "true") || c.Query("exclude_routine") == "1" || strings.EqualFold(strings.TrimSpace(c.Query("hide_routine")), "true") || c.Query("hide_routine") == "1"
	var adminID *int64
	if raw := c.Query("admin_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "操作员编号无效")
			return
		}
		adminID = &id
	}
	if len([]rune(username)) > 128 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "操作员名称过长")
		return
	}
	if len([]rune(action)) > 64 || len([]rune(resourceType)) > 64 || len([]rune(result)) > 32 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "筛选参数长度超出范围")
		return
	}
	page, err := s.store.ListAuditLogsPage(c.Request.Context(), store.AuditLogFilter{
		AdminID: adminID, Username: username,
		Action: action, ResourceType: resourceType, Result: result,
		ExcludePoolAPI: c.Query("exclude_pool_api") == "1",
		ExcludeRoutine: excludeRoutine,
		Limit:          limit, Offset: offset,
	})
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items := make([]adminAPIAuditLogDTO, 0, len(page.Items))
	for _, log := range page.Items {
		items = append(items, adminAPIAuditLogFromDomain(log))
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"items": items, "pagination": adminAPIPagination(limit, offset, page.Total), "routine_hidden_count": page.RoutineHiddenCount,
	})
}
