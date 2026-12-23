package httpserver

import (
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func (s *Server) adminAPIListOwnSessions(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	raw, _ := c.Cookie(sessionCookie)
	items, err := s.store.ListOwnAdminSessions(c.Request.Context(), mustSession(c).AdminID, secure.HashToken(raw))
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items})
}

func (s *Server) adminAPIRevokeOwnSession(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id := c.Param("id")
	if b, err := hex.DecodeString(id); err != nil || len(b) != 16 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "invalid session id")
		return
	}
	raw, _ := c.Cookie(sessionCookie)
	s.eventPublicationMu.Lock()
	err := s.store.RevokeOwnAdminSession(c.Request.Context(), mustSession(c).AdminID, secure.HashToken(raw), id)
	s.finishEventAuthChange()
	switch {
	case errors.Is(err, store.ErrCurrentAdminSession):
		writeAdminAPIError(c, 409, "CURRENT_SESSION", "use logout for the current session")
	case errors.Is(err, store.ErrCredentialsChanged):
		writeAdminAPIError(c, 401, "SESSION_EXPIRED", "session expired")
	case errors.Is(err, store.ErrNotFound):
		writeAdminAPIError(c, 404, "NOT_FOUND", "session not found")
	case err != nil:
		s.writeAdminAPIInternalError(c, err)
	default:
		c.Status(http.StatusNoContent)
	}
}
