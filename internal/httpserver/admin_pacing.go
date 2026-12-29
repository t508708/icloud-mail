package httpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/service"
	"icloud-api/internal/store"
)

type accountPacingPolicyEnricher interface {
	EnrichAccountPacingForPolicy(context.Context, domain.AccountPacing, time.Time) domain.AccountPacing
}

type accountPacingPolicyBatchEnricher interface {
	EnrichAccountPacingBatch(context.Context, []domain.AccountPacing, time.Time) []domain.AccountPacing
}

type adminPacingStore interface {
	ListAccountPacing(context.Context, time.Time) ([]domain.AccountPacing, error)
	GetAccountPacing(context.Context, int64, time.Time) (domain.AccountPacing, error)
	SetAccountPacing(context.Context, int64, string, time.Time, domain.AuditLog) error
}

var adminPacingStoreProvider = func(s *Server) adminPacingStore {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store
}

func enrichAccountPacingForPolicy(ctx context.Context, st adminPacingStore, row domain.AccountPacing, now time.Time) domain.AccountPacing {
	if enricher, ok := any(st).(accountPacingPolicyEnricher); ok {
		return enricher.EnrichAccountPacingForPolicy(ctx, row, now)
	}
	return row
}

func enrichAccountPacingBatchForPolicy(ctx context.Context, st adminPacingStore, rows []domain.AccountPacing, now time.Time) []domain.AccountPacing {
	if len(rows) == 0 {
		return rows
	}
	if batchEnricher, ok := any(st).(accountPacingPolicyBatchEnricher); ok {
		return batchEnricher.EnrichAccountPacingBatch(ctx, rows, now)
	}
	out := make([]domain.AccountPacing, len(rows))
	for i, row := range rows {
		out[i] = enrichAccountPacingForPolicy(ctx, st, row, now)
	}
	return out
}

func (s *Server) adminSystemPacing(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	ctx, now := c.Request.Context(), s.now().UTC()
	st := adminPacingStoreProvider(s)
	rows, err := st.ListAccountPacing(ctx, now)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	visible := make([]domain.AccountPacing, 0, len(rows))
	for _, row := range rows {
		if !grants.allows(row.AccountID, adminPermissionView) {
			continue
		}
		visible = append(visible, row)
	}
	enriched := enrichAccountPacingBatchForPolicy(ctx, st, visible, now)
	items := make([]service.AccountPacing, 0, len(enriched))
	summary := map[string]int{"total_accounts": 0, "accelerated": 0, "standard": 0, "cautious": 0, "cooldown": 0}
	for _, row := range enriched {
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
	ctx, actor, now := c.Request.Context(), mustSession(c), s.now().UTC()
	st := adminPacingStoreProvider(s)
	err = st.SetAccountPacing(ctx, id, body.Mode, now, domain.AuditLog{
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
	row, err := st.GetAccountPacing(ctx, id, now)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	row = enrichAccountPacingForPolicy(ctx, st, row, now)
	writeAdminAPIData(c, http.StatusOK, row)
}
