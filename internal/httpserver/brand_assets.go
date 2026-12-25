package httpserver

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

//go:embed brand_assets/favicon.ico brand_assets/favicon.svg brand_assets/apple-touch-icon.png
var brandAssets embed.FS

func (s *Server) registerBrandAssetRoutes(router *gin.Engine) {
	prefixes := []string{""}
	if s.adminSPA != nil && s.cfg.AdminPath != "" {
		prefixes = append(prefixes, s.cfg.AdminPath)
	}
	for name, media := range map[string]string{
		"favicon.ico":          "image/x-icon",
		"favicon.svg":          "image/svg+xml; charset=utf-8",
		"apple-touch-icon.png": "image/png",
	} {
		body, err := brandAssets.ReadFile("brand_assets/" + name)
		if err != nil {
			handler := func(c *gin.Context) {
				c.Status(http.StatusServiceUnavailable)
			}
			for _, prefix := range prefixes {
				router.GET(prefix+"/"+name, handler)
				router.HEAD(prefix+"/"+name, handler)
			}
			continue
		}
		handler := brandAssetHandler(media, body)
		for _, prefix := range prefixes {
			router.GET(prefix+"/"+name, handler)
			router.HEAD(prefix+"/"+name, handler)
		}
	}
}

func brandAssetHandler(media string, body []byte) gin.HandlerFunc {
	sum := sha256.Sum256(body)
	etag := fmt.Sprintf(`"%x"`, sum[:16])
	length := strconv.Itoa(len(body))
	return func(c *gin.Context) {
		c.Header("Pragma", "")
		c.Header("Cache-Control", "public, max-age=86400")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Type", media)
		c.Header("ETag", etag)
		for _, candidate := range strings.Split(c.GetHeader("If-None-Match"), ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
				c.Status(http.StatusNotModified)
				return
			}
		}
		c.Header("Content-Length", length)
		if c.Request.Method == http.MethodHead {
			c.Status(http.StatusOK)
			return
		}
		c.Data(http.StatusOK, media, body)
	}
}
