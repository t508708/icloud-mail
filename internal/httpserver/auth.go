package httpserver

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	loginCSRFCookieMissing      = "cookie_missing"
	loginCSRFFormTokenMissing   = "form_token_missing"
	loginCSRFTokenMismatch      = "token_mismatch"
	loginCSRFFetchSiteCrossSite = "fetch_site_cross_site"
	loginCSRFOriginInvalid      = "origin_invalid"
	loginCSRFOriginHostMismatch = "origin_host_mismatch"
)

func requestCookieCount(r *http.Request, name string) int {
	count := 0
	for _, cookie := range r.Cookies() {
		if cookie.Name == name {
			count++
		}
	}
	return count
}

func (s *Server) setSessionCookie(c *gin.Context, token string) {
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: token, Path: s.cfg.AdminPath, MaxAge: int(s.cfg.SessionTTL.Seconds()), HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteStrictMode})
}

func (s *Server) setSessionCookies(c *gin.Context, token string) {
	s.setSessionCookie(c, token)
	if s.cfg.EnableLegacyAdminAPICompat && s.cfg.AdminPath != "/admin" {
		http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: token, Path: "/admin", MaxAge: int(s.cfg.SessionTTL.Seconds()), HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteStrictMode})
	}
}

func (s *Server) clearSessionCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: "", Path: s.cfg.AdminPath, MaxAge: -1, HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteStrictMode})
}

func (s *Server) clearSessionCookies(c *gin.Context) {
	s.clearSessionCookie(c)
	if s.cfg.EnableLegacyAdminAPICompat && s.cfg.AdminPath != "/admin" {
		http.SetCookie(c.Writer, &http.Cookie{Name: sessionCookie, Value: "", Path: "/admin", MaxAge: -1, HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteStrictMode})
	}
}

func (s *Server) audit(c *gin.Context, adminID *int64, username, action, resourceType, resourceID, result, detail string) {
	if s == nil || s.store == nil || action == "key_rotation_status" || action == "key_rotation_inventory" {
		return
	}
	entry := domain.AuditLog{AdminID: adminID, Username: username, Action: action, ResourceType: resourceType, ResourceID: resourceID, Result: result, IP: c.ClientIP(), RequestID: requestID(c), Detail: detail, CreatedAt: time.Now().UTC()}
	// The action may already have committed when a client or gateway closes
	// its connection. Give the audit its own bounded persistence window.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	if _, err := s.store.CreateAuditLog(ctx, entry); err != nil && !errors.Is(err, store.ErrNotFound) {
		if s.logger != nil {
			s.logger.Error("写入操作记录失败", "error", err, "request_id", requestID(c))
		}
	}
	s.invalidateAuditRealtimeCaches(c, ctx, action, resourceType, resourceID)
}

// Remote work completes before acquiring the bounded publication permit.
func (s *Server) credentialRotationReadGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		s.publishCredentialResponse(c, false)
	}
}

// Administrator authorization is read again immediately before publication.
func (s *Server) adminAPICredentialRotationReadGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := c.Cookie(sessionCookie)
		if err != nil || raw == "" {
			s.clearSessionCookies(c)
			writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
			c.Abort()
			return
		}
		previous := mustSession(c)
		current, err := s.store.GetSessionByHash(c.Request.Context(), secure.HashToken(raw))
		if errors.Is(err, store.ErrNotFound) ||
			(err == nil && (current.AdminID != previous.AdminID ||
				current.PasswordVersion != previous.PasswordVersion)) {
			s.clearSessionCookies(c)
			writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
			c.Abort()
			return
		}
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			c.Abort()
			return
		}
		c.Set(sessionKey, current)
		s.publishCredentialResponse(c, true)
	}
}
