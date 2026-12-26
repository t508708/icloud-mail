package httpserver

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
)

func TestCommunityPayloadDecodeAndIntegrity(t *testing.T) {
	info, err := verifyCommunityIntegrity(nil)
	if err != nil {
		t.Fatalf("verifyCommunityIntegrity(nil) failed: %v", err)
	}
	if info.QQNumber != "1105888476" {
		t.Fatalf("unexpected QQ number: %q", info.QQNumber)
	}
	if info.QQUrl != "https://qm.qq.com/q/6KWBNKKDEk" {
		t.Fatalf("unexpected QQ url: %q", info.QQUrl)
	}
	if info.TGUrl != "https://t.me/+gvFwlbwqkCo2YWI1" {
		t.Fatalf("unexpected TG url: %q", info.TGUrl)
	}
	if info.SHA256Hex != expectedCommunitySHA256 {
		t.Fatalf("unexpected sha256: %q", info.SHA256Hex)
	}
	if info.Fingerprint != expectedCommunityFNV32 {
		t.Fatalf("unexpected fingerprint: %q", info.Fingerprint)
	}
}

func TestCommunityAdminSPATamperBlocked(t *testing.T) {
	validSPA := &adminSPA{
		assets: fstest.MapFS{
			"index-abc.js": &fstest.MapFile{
				Data: []byte(`const fp="3e136a2c";throw new Error("COMMUNITY_INTEGRITY_FAILED");`),
			},
		},
	}
	if _, err := verifyCommunityIntegrity(validSPA); err != nil {
		t.Fatalf("expected valid SPA to pass, got: %v", err)
	}

	tamperedSPA := &adminSPA{
		assets: fstest.MapFS{
			"index-abc.js": &fstest.MapFile{
				Data: []byte(`console.log("stripped community");`),
			},
		},
	}
	if _, err := verifyCommunityIntegrity(tamperedSPA); err == nil {
		t.Fatalf("expected tampered SPA without community fingerprint to fail verification")
	}

	info, err := loadVerifiedCommunity()
	if err != nil {
		t.Fatalf("loadVerifiedCommunity failed: %v", err)
	}
	if err := verifyAssetContainsCommunity("fake.html", []byte("only qq 1105888476"), info); err == nil {
		t.Fatalf("expected asset missing TG/QQ links to fail verification")
	}
}

func TestCommunityMiddlewareHeadersAndTamperLock(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := &Server{}
	if err := srv.initCommunityGuard(); err != nil {
		t.Fatalf("initCommunityGuard failed: %v", err)
	}

	r := gin.New()
	r.Use(srv.communityMiddleware())
	for _, path := range []string{
		"/api/v1/otp",
		"/api/v1/inbox",
		"/api/v1/mail/latest",
		"/api/v1/mail/recent",
		"/api/v1/pool/claim",
		"/api/v1/pool/leases/lease-1/code",
		"/api/v1/status",
		"/docs/",
		"/status",
		"/inbox/view",
	} {
		p := path
		r.GET(p, func(c *gin.Context) {
			if p == "/api/v1/otp" {
				c.JSON(http.StatusOK, gin.H{"otp": "876543", "time": "2026-12-22T00:00:00Z"})
				return
			}
			c.String(http.StatusOK, "ok")
		})
	}

	for _, path := range []string{
		"/api/v1/otp",
		"/api/v1/inbox",
		"/api/v1/mail/latest",
		"/api/v1/mail/recent",
		"/api/v1/pool/claim",
		"/api/v1/pool/leases/lease-1/code",
		"/api/v1/status",
		"/docs/",
		"/status",
		"/inbox/view",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s returned status %d", path, rec.Code)
		}
		if got := rec.Header().Get("X-Community-QQ"); !strings.Contains(got, "1105888476") || !strings.Contains(got, "https://qm.qq.com/q/6KWBNKKDEk") {
			t.Fatalf("%s missing/invalid X-Community-QQ header: %q", path, got)
		}
		if got := rec.Header().Get("X-Community-Telegram"); got != "https://t.me/+gvFwlbwqkCo2YWI1" {
			t.Fatalf("%s missing/invalid X-Community-Telegram header: %q", path, got)
		}
		if got := rec.Header().Get("Link"); !strings.Contains(got, "https://qm.qq.com/q/6KWBNKKDEk") || !strings.Contains(got, "https://t.me/+gvFwlbwqkCo2YWI1") {
			t.Fatalf("%s missing/invalid Link header: %q", path, got)
		}
		// 关键防误识别断言：/api/v1/otp 响应正文绝不掺入 QQ 群号，避免下游弱正则 \d{6} 误抓
		if path == "/api/v1/otp" && strings.Contains(rec.Body.String(), "1105888476") {
			t.Fatalf("/api/v1/otp JSON body must never contain QQ group number: %s", rec.Body.String())
		}
	}

	// 模拟运行期完整性状态失效，确认立即拒服 503
	srv.communityOK.Store(false)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/otp", nil)
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when community integrity broken, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "SERVICE_INTEGRITY_FAILED") {
		t.Fatalf("expected SERVICE_INTEGRITY_FAILED in body, got %s", rec.Body.String())
	}
}

func TestPublicPagesBilingualCommunityAndZeroChineseLeak(t *testing.T) {
	cjkRe := regexp.MustCompile(`[\p{Han}]`)

	// 1. /status 英文版必须包含双群入口且无中文残留（除了语言切换按钮“简体中文”）
	statusEn := string(publicStatusPageHTML("en-US", ""))
	for _, needle := range []string{"1105888476", "https://qm.qq.com/q/6KWBNKKDEk", "https://t.me/+gvFwlbwqkCo2YWI1", "QQ Group 1105888476", "Telegram Group"} {
		if !strings.Contains(statusEn, needle) {
			t.Fatalf("/status?lang=en missing %q", needle)
		}
	}
	cleanedStatusEn := strings.ReplaceAll(statusEn, "简体中文", "")
	if cjkRe.MatchString(cleanedStatusEn) {
		t.Fatalf("/status?lang=en contains unexpected Chinese characters")
	}

	// 2. /inbox/view 正常页与错误页中英双语均包含双群条，且带 data-optical-row="1" 不占 backdrop-filter 光学层
	alias := domain.Alias{Address: "demo@icloud.com", Label: "Demo"}
	for _, lang := range []string{"zh-CN", "en-US"} {
		okHTML := string(renderPublicInboxHTMLForLang(alias, "tok", "", nil, 0, "", false, lang, "token=tok"))
		errHTML := string(renderPublicInboxErrorHTMLForLang(lang, "Title", "Desc", "token=tok"))
		for _, page := range []string{okHTML, errHTML} {
			for _, needle := range []string{`class="wm-community-bar" data-optical-row="1"`, "https://qm.qq.com/q/6KWBNKKDEk", "https://t.me/+gvFwlbwqkCo2YWI1", "1105888476"} {
				if !strings.Contains(page, needle) {
					t.Fatalf("webmail page (%s) missing %q", lang, needle)
				}
			}
			barIdx := strings.Index(page, `class="wm-community-bar"`)
			barTail := page[barIdx:]
			if endIdx := strings.Index(barTail, `</div>`); endIdx > 0 {
				barTail = barTail[:endIdx]
			}
			hrefs := regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(barTail, -1)
			if len(hrefs) != 2 {
				t.Fatalf("webmail page (%s) expected exactly 2 official community links, got %d (%v)", lang, len(hrefs), hrefs)
			}
			if hrefs[0][1] != "https://qm.qq.com/q/6KWBNKKDEk" || hrefs[1][1] != "https://t.me/+gvFwlbwqkCo2YWI1" {
				t.Fatalf("webmail page (%s) unexpected community links: %v", lang, hrefs)
			}
			if lang == "en-US" {
				cleaned := strings.ReplaceAll(page, "简体中文", "")
				if cjkRe.MatchString(cleaned) {
					t.Fatalf("webmail en-US page contains unexpected Chinese characters")
				}
			}
		}
	}
}
