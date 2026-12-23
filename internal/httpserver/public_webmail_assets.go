package httpserver

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

//go:embed webmail_assets/webmail.css webmail_assets/webmail-mail.css webmail_assets/webmail.js webmail_assets/webmailModel.js webmail_assets/webmailFrame.js
var webmailAssets embed.FS

const publicWebmailCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' https: http: data: cid:; connect-src 'self'; frame-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

func (s *Server) publicInboxViewScript(c *gin.Context) {
	s.serveWebmailAsset(c, "webmail.js")
}

func (s *Server) publicWebmailAsset(c *gin.Context) {
	s.serveWebmailAsset(c, strings.TrimPrefix(c.Request.URL.Path, "/inbox/assets/"))
}

func (s *Server) registerPublicWebmailAssets(router *gin.Engine) {
	for _, name := range []string{"webmail.css", "webmail-mail.css", "webmail.js", "webmailModel.js", "webmailFrame.js"} {
		router.GET("/inbox/assets/"+name, s.publicRateLimit("inbox"), s.publicWebmailAsset)
		router.HEAD("/inbox/assets/"+name, s.publicRateLimit("inbox"), s.publicWebmailAsset)
	}
}

func (s *Server) serveWebmailAsset(c *gin.Context, name string) {
	media := ""
	switch name {
	case "webmail.css", "webmail-mail.css":
		media = "text/css; charset=utf-8"
	case "webmail.js", "webmailModel.js", "webmailFrame.js":
		media = "application/javascript; charset=utf-8"
	default:
		c.Status(http.StatusNotFound)
		return
	}
	body, err := webmailAssets.ReadFile("webmail_assets/" + name)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	etag := fmt.Sprintf(`"%x"`, sha256.Sum256(body))
	c.Header("ETag", etag)
	c.Header("Cache-Control", "public, max-age=300, must-revalidate")
	c.Header("Content-Type", media)
	for _, candidate := range strings.Split(c.GetHeader("If-None-Match"), ",") {
		if candidate = strings.TrimSpace(candidate); candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
			c.Status(http.StatusNotModified)
			return
		}
	}
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, media, body)
}
