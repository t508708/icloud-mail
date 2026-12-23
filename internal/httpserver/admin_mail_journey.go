package httpserver

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

func (s *Server) writeVisibleMailJourney(c *gin.Context, journey store.MailJourney) {
	allowed, err := s.adminAPICanViewAccount(c, journey.AccountID)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if !allowed {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
		return
	}
	c.Header("Cache-Control", "no-store")
	writeAdminAPIData(c, http.StatusOK, journey)
}

func (s *Server) adminAPIGetMessageJourney(c *gin.Context) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || id < 1 {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
		return
	}
	journey, err := s.store.GetMailJourneyByMessageID(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	s.writeVisibleMailJourney(c, journey)
}

func (s *Server) adminAPIGetJourneyByTraceID(c *gin.Context) {
	traceID := strings.TrimSpace(c.Query("trace_id"))
	if len(traceID) != len("mjt_")+24 || !strings.HasPrefix(traceID, "mjt_") {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
		return
	}
	journey, err := s.store.GetMailJourneyByTraceID(c.Request.Context(), traceID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	s.writeVisibleMailJourney(c, journey)
}
