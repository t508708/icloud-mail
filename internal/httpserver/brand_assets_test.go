package httpserver

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/config"
	"icloud-api/internal/domain"
)

func TestBrandAssetRoutes(t *testing.T) {
	const adminPath = "/private-console-437"
	s := &Server{
		cfg:    config.Config{AdminPath: adminPath, GinMode: gin.TestMode},
		logger: slog.New(slog.DiscardHandler),
		now:    time.Now,
		adminSPA: &adminSPA{
			index: []byte("<html>SPA fallback</html>"),
			assets: fstest.MapFS{
				"index-abc.js": &fstest.MapFile{Data: []byte(expectedCommunityFNV32 + " COMMUNITY_INTEGRITY_FAILED")},
			},
		},
	}
	router, err := s.Router()
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, match string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if match != "" {
			req.Header.Set("If-None-Match", match)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	for name, media := range map[string]string{
		"favicon.ico":          "image/x-icon",
		"favicon.svg":          "image/svg+xml; charset=utf-8",
		"apple-touch-icon.png": "image/png",
	} {
		want, err := brandAssets.ReadFile("brand_assets/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, prefix := range []string{"", adminPath} {
			path := prefix + "/" + name
			t.Run(path, func(t *testing.T) {
				get := request(http.MethodGet, path, "")
				if get.Body.Len() == 0 || !bytes.Equal(get.Body.Bytes(), want) || bytes.Contains(get.Body.Bytes(), []byte("<html")) {
					t.Fatalf("unexpected icon content, status %d", get.Code)
				}
				tag := get.Header().Get("ETag")
				if len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
					t.Fatalf("expected strong ETag, got %q", tag)
				}
				head := request(http.MethodHead, path, "")
				if head.Body.Len() != 0 {
					t.Fatal("HEAD returned a body")
				}
				for _, w := range []*httptest.ResponseRecorder{get, head} {
					h := w.Header()
					if w.Code != http.StatusOK || h.Get("Content-Type") != media || h.Get("ETag") != tag ||
						h.Get("Cache-Control") != "public, max-age=86400" || h.Get("X-Content-Type-Options") != "nosniff" ||
						h.Get("Content-Length") != strconv.Itoa(len(want)) {
						t.Fatalf("status %d, headers %v", w.Code, h)
					}
				}
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					w := request(method, path, tag)
					if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != tag {
						t.Fatalf("conditional %s: status %d, body length %d", method, w.Code, w.Body.Len())
					}
				}
			})
		}
	}

	for page, body := range map[string]string{
		"docs":   request(http.MethodGet, "/docs/", "").Body.String(),
		"status": request(http.MethodGet, "/status", "").Body.String(),
		"inbox":  string(renderPublicInboxHTMLForLang(domain.Alias{Address: "user@example.org"}, "", "", nil, 0, "", false, "zh-CN", "")),
		"error":  string(renderPublicInboxErrorHTMLForLang("zh-CN", "Error", "Unavailable", "")),
	} {
		head, _, ok := strings.Cut(body, "</head>")
		if !ok || strings.Contains(body, adminPath) {
			t.Errorf("%s: invalid public page or exposed admin path", page)
		}
		for _, name := range []string{"favicon.ico", "favicon.svg", "apple-touch-icon.png"} {
			if !strings.Contains(head, `href="/`+name+`"`) {
				t.Errorf("%s: missing public link for %s", page, name)
			}
		}
	}
}

func TestBrandAssetWithoutSPA(t *testing.T) {
	s := &Server{cfg: config.Config{AdminPath: "/private"}}
	router := gin.New()
	s.registerBrandAssetRoutes(router)
	for path, status := range map[string]int{"/favicon.ico": http.StatusOK, "/private/favicon.ico": http.StatusNotFound} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != status {
			t.Errorf("%s: got %d, want %d", path, w.Code, status)
		}
	}
}
