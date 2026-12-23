package httpserver

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/statuspage"
	"icloud-api/internal/store"
)

func normalizePublicLocale(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return ""
	}
	if v == "en" || strings.HasPrefix(v, "en-") || strings.HasPrefix(v, "en_") {
		return "en-US"
	}
	if v == "zh" || strings.HasPrefix(v, "zh-") || strings.HasPrefix(v, "zh_") {
		return "zh-CN"
	}
	return ""
}

func parseAcceptLanguageLocale(header string) string {
	bestLang := ""
	bestQ := -1.0
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segments := strings.Split(part, ";")
		tag := normalizePublicLocale(segments[0])
		if tag == "" {
			continue
		}
		q := 1.0
		skip := false
		for _, seg := range segments[1:] {
			seg = strings.TrimSpace(seg)
			if strings.HasPrefix(strings.ToLower(seg), "q=") {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(seg[2:]), 64)
				if err != nil || parsed <= 0 {
					skip = true
					break
				}
				if parsed > 1.0 {
					parsed = 1.0
				}
				q = parsed
			}
		}
		if skip {
			continue
		}
		if q > bestQ {
			bestQ = q
			bestLang = tag
		}
	}
	return bestLang
}

func resolvePublicPageLocale(r *http.Request) string {
	if r == nil {
		return "zh-CN"
	}
	if r.URL != nil {
		if q := normalizePublicLocale(r.URL.Query().Get("lang")); q != "" {
			return q
		}
	}
	if h := parseAcceptLanguageLocale(r.Header.Get("Accept-Language")); h != "" {
		return h
	}
	return "zh-CN"
}

func buildPublicLangSwitchURL(basePath, rawQuery, targetLang string) string {
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		params = url.Values{}
	}
	params.Set("lang", targetLang)
	return basePath + "?" + params.Encode()
}

var (
	releaseVersionOnce   sync.Once
	cachedReleaseVersion string
)

func resolveReleaseVersion() string {
	releaseVersionOnce.Do(func() {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
			cachedReleaseVersion = info.Main.Version
			return
		}
		for _, candidate := range []string{"VERSION", "/app/VERSION", "../../VERSION"} {
			if raw, err := os.ReadFile(candidate); err == nil {
				if v := strings.TrimSpace(string(raw)); v != "" && !strings.ContainsAny(v, " \t\r\n") {
					if !strings.HasPrefix(v, "v") {
						v = "v" + v
					}
					cachedReleaseVersion = v
					return
				}
			}
		}
		cachedReleaseVersion = "development"
	})
	return cachedReleaseVersion
}

func loadChangelogMarkdown() string {
	for _, candidate := range []string{"CHANGELOG.md", "/app/CHANGELOG.md", "../../CHANGELOG.md"} {
		if raw, err := os.ReadFile(candidate); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			return string(raw)
		}
	}
	return "# Changelog\n\n## Unreleased\n- Service active.\n"
}

type publicStatusComponent struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Status string `json:"status"`
}
type publicServiceStatus struct {
	Status        string                  `json:"status"`
	Version       string                  `json:"version"`
	UptimeSeconds int64                   `json:"uptime_seconds"`
	CheckedAt     time.Time               `json:"checked_at"`
	Components    []publicStatusComponent `json:"components"`
	PoolSLA       store.PublicPoolSLA     `json:"pool_sla"`
	Community     publicCommunityInfo     `json:"community"`
}

// SetPublicStatusHandler supplies the independent page/script/feed renderer.
// Configure it before Router starts serving.
func (s *Server) SetPublicStatusHandler(handler http.Handler) { s.statusPageHandler = handler }

var (
	statusPageEnReplacer = strings.NewReplacer(
		`<html lang="zh-CN">`, `<html lang="en-US">`,
		`iCloud Mail · 公开服务状态`, `iCloud Mail · Public Service Status`,
		`iCloud Mail 发布与变更日志`, `iCloud Mail Releases & Changelog`,
		`iCloud Mail 服务状态`, `iCloud Mail Service Status`,
		`立即刷新`, `Refresh`,
		`Atom 变更订阅`, `Atom Feed`,
		`正在同步实时运行状态…`, `Syncing live status…`,
		`>检测中<`, `>Checking<`,
		`版本：`, `Version: `,
		`连续运行：`, `Uptime: `,
		`最近检查：`, `Last checked: `,
		`每 30 秒自动轮询`, `Auto-refreshes every 30s`,
		`核心基础设施组件`, `Core Infrastructure Components`,
		`PostgreSQL 数据库`, `PostgreSQL Database`,
		`邮件归档存储`, `Mail Archive Storage`,
		`公开只读 IMAPS`, `Public Read-Only IMAPS`,
		`AES-GCM 加密密钥环`, `AES-GCM Encryption Keyring`,
		`邮箱池 24h SLA 指标`, `Mailbox Pool 24h SLA Metrics`,
		`可分配库存邮箱 (available_aliases)`, `Available Aliases (available_aliases)`,
		`活跃租约水位 (active_leases)`, `Active Leases (active_leases)`,
		`24h Webhook 投递 (webhook_deliveries_24h)`, `24h Webhook Deliveries (webhook_deliveries_24h)`,
		`24h 投递成功率 (webhook_success_rate_24h)`, `24h Delivery Success Rate (webhook_success_rate_24h)`,
		`检测中…`, `Checking…`,
		`免敏公开状态数据源`, `Redacted public status source`,
		`发布动态订阅`, `Release feed`,
		`QQ 群 1105888476`, `QQ Group 1105888476`,
		`Telegram 群`, `Telegram Group`,
		`官方社区：`, `Community: `,
		`<script src="/status/status.js" defer></script>`, `<script src="/status/status.js?lang=en" defer></script>`,
	)
	statusScriptEnReplacer = strings.NewReplacer(
		`'天 '`, `'d '`,
		`'小时 '`, `'h '`,
		`'分 '`, `'m '`,
		`'分'`, `'m'`,
		`'秒'`, `'s'`,
		`toLocaleString('zh-CN'`, `toLocaleString('en-US'`,
		`'运行正常'`, `'Operational'`,
		`'健康'`, `'Healthy'`,
		`'降级关注'`, `'Degraded'`,
		`'异常'`, `'Outage'`,
		`'未知'`, `'Unknown'`,
		`'全部核心服务运行正常'`, `'All core services are operational'`,
		`'部分组件处于降级关注状态'`, `'Some components are degraded'`,
		`'近 24h 暂无投递 · 暂无数据'`, `'No deliveries in the last 24h · No data'`,
		`'当前无项目启用 Webhook 推送'`, `'No projects have webhooks enabled'`,
		`'未启用'`, `'Not enabled'`,
		`'—（暂无数据）'`, `'— (No data)'`,
		`'暂时无法拉取实时状态快照'`, `'Unable to fetch live status snapshot'`,
	)
)

const (
	legacyStatusSuccessCardHTML  = `<article class="card glass" data-sla="webhook_success_rate_24h"><span class="sla-label">24h 投递成功率 (webhook_success_rate_24h)</span><div id="sla-webhook_success_rate_24h" class="metric num">--</div></article>`
	patchedStatusSuccessCardHTML = `<article class="card glass" data-sla="webhook_success_rate_24h"><span class="sla-label">24h 投递成功率 (webhook_success_rate_24h)</span><div id="sla-webhook_success_rate_24h" class="metric num">—</div><span id="sla-webhook_success_rate_24h-note" class="sla-label">检测中…</span></article>`
	legacyStatusBadgeCSS         = `.badge { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; font-weight: 600; padding: 4px 10px; border-radius: 999px; background: rgba(148,163,184,.16); color: var(--muted); }`
	patchedStatusBadgeCSS        = `.badge { display: inline-flex; align-items: center; justify-content: center; min-width: 74px; gap: 6px; font-size: 12.5px; font-weight: 600; padding: 4px 10px; border-radius: 999px; background: rgba(148,163,184,.16); color: var(--muted); }`
	legacyStatusSLAScript        = "    var sla = (data && data.pool_sla) || {}, deliveries = Number(sla.webhook_deliveries_24h), enabledClients = Number(sla.webhook_enabled_clients), rate = Number(sla.webhook_success_rate_24h);\n    setText('sla-available_aliases', formatInt(sla.available_aliases));\n    setText('sla-active_leases', formatInt(sla.active_leases));\n    setText('sla-webhook_deliveries_24h', formatInt(sla.webhook_deliveries_24h));\n    if (!Number.isFinite(deliveries) || deliveries <= 0) {\n      setText('sla-webhook_success_rate_24h', Number.isFinite(enabledClients) && enabledClients === 0 ? '未启用' : '—');\n    } else {\n      setText('sla-webhook_success_rate_24h', Number.isFinite(rate) ? rate.toFixed(2) + '%' : '—');\n    }"
	patchedStatusSLAScript       = "    var sla = (data && data.pool_sla) || {}, rawDeliveries = sla.webhook_deliveries_24h, deliveries = (rawDeliveries === null || rawDeliveries === undefined || rawDeliveries === '') ? NaN : Number(rawDeliveries), rawEnabled = sla.webhook_enabled_clients, enabledClients = (rawEnabled === null || rawEnabled === undefined || rawEnabled === '') ? NaN : Number(rawEnabled), rawRate = sla.webhook_success_rate_24h, rate = (rawRate === null || rawRate === undefined || rawRate === '') ? NaN : Number(rawRate);\n    var hasDeliveries = Number.isFinite(deliveries) && deliveries > 0, noWebhookClients = Number.isFinite(enabledClients) && enabledClients === 0, noteEl = document.getElementById('sla-webhook_success_rate_24h-note');\n    setText('sla-available_aliases', formatInt(sla.available_aliases));\n    setText('sla-active_leases', formatInt(sla.active_leases));\n    setText('sla-webhook_deliveries_24h', formatInt(sla.webhook_deliveries_24h));\n    if (hasDeliveries && Number.isFinite(rate)) {\n      setText('sla-webhook_success_rate_24h', rate.toFixed(2) + '%');\n      if (noteEl) noteEl.textContent = '';\n    } else if (noWebhookClients) {\n      setText('sla-webhook_success_rate_24h', '未启用');\n      if (noteEl) noteEl.textContent = '当前无项目启用 Webhook 推送';\n    } else if (noteEl) {\n      setText('sla-webhook_success_rate_24h', '—');\n      noteEl.textContent = '近 24h 暂无投递 · 暂无数据';\n    } else {\n      setText('sla-webhook_success_rate_24h', '—（暂无数据）');\n    }"
)

func publicStatusPageHTML(lang string, rawQuery string) []byte {
	htmlBody := string(statuspage.PageHTML())
	htmlBody = strings.Replace(htmlBody, legacyStatusBadgeCSS, patchedStatusBadgeCSS, 1)
	htmlBody = strings.Replace(htmlBody, legacyStatusSuccessCardHTML, patchedStatusSuccessCardHTML, 1)
	targetLang, switchLabel := "en", "English"
	if lang == "en-US" {
		htmlBody = statusPageEnReplacer.Replace(htmlBody)
		targetLang, switchLabel = "zh", "简体中文"
	}
	switchHref := html.EscapeString(buildPublicLangSwitchURL("/status", rawQuery, targetLang))
	htmlBody = strings.Replace(
		htmlBody,
		`type="application/atom+xml">Atom Feed</a></div>`,
		`type="application/atom+xml">Atom Feed</a><a class="btn" href="`+switchHref+`">`+switchLabel+`</a></div>`,
		1,
	)
	htmlBody = strings.Replace(
		htmlBody,
		`type="application/atom+xml">Atom 变更订阅</a></div>`,
		`type="application/atom+xml">Atom 变更订阅</a><a class="btn" href="`+switchHref+`">`+switchLabel+`</a></div>`,
		1,
	)
	return []byte(htmlBody)
}

func publicStatusScriptJS(lang string) []byte {
	script := string(statuspage.ScriptJS())
	script = strings.Replace(script, legacyStatusSLAScript, patchedStatusSLAScript, 1)
	if lang == "en-US" {
		script = statusScriptEnReplacer.Replace(script)
	}
	return []byte(script)
}

func (s *Server) publicStatusAsset(c *gin.Context) {
	c.Header("Content-Security-Policy", statuspage.ContentSecurityPolicy())
	c.Header("Vary", "Accept-Language")
	c.Header("Cache-Control", "private, max-age=60")
	if s.statusPageHandler != nil {
		s.statusPageHandler.ServeHTTP(c.Writer, c.Request)
		return
	}
	lang := resolvePublicPageLocale(c.Request)
	switch c.Request.URL.Path {
	case "/status/status.js":
		c.Data(200, "application/javascript; charset=utf-8", publicStatusScriptJS(lang))
	case "/status/changelog.xml":
		feed, err := statuspage.BuildChangelogAtomXML(loadChangelogMarkdown(), "", s.now().UTC())
		if err != nil {
			msg := "生成变更订阅失败"
			if lang == "en-US" {
				msg = "Failed to generate changelog feed"
			}
			s.writeAPIError(c, http.StatusInternalServerError, "INTERNAL_ERROR", msg)
			return
		}
		c.Data(200, "application/atom+xml; charset=utf-8", feed)
	default:
		c.Data(200, "text/html; charset=utf-8", publicStatusPageHTML(lang, c.Request.URL.RawQuery))
	}
}

func (s *Server) publicServiceStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(200, s.publicStatusSnapshot(c.Request.Context()))
}

func (s *Server) publicStatusSnapshot(parent context.Context) publicServiceStatus {
	s.publicStatusMu.Lock()
	defer s.publicStatusMu.Unlock()
	now := s.now().UTC()
	if now.Before(s.publicStatusUntil) {
		return s.publicStatusCache
	}
	r := publicServiceStatus{Status: "ok", Version: resolveReleaseVersion(), UptimeSeconds: max(int64(now.Sub(s.startedAt).Seconds()), 0), CheckedAt: now, Community: s.publicCommunityPayload()}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	health, dbErr := s.store.DatabaseHealth(ctx)
	archive, archiveErr := s.store.ArchiveGovernance(ctx)
	pool, poolErr := s.store.PublicPoolStatus(ctx, now)
	r.PoolSLA = pool
	dbOK := dbErr == nil && health.SchemaVersion == 8 && health.UnifiedRevision == health.ExpectedRevision && health.AppliedSteps == health.ExpectedRevision && poolErr == nil
	for _, component := range []struct {
		name, label string
		healthy     bool
	}{
		{"database", "Database", dbOK},
		{"mail_archive", "Mail archive", archiveErr == nil && archive.Configured && archive.MissingMessages == 0},
		{"public_imaps", "IMAPS", s.ready != nil && s.ready()},
		{"crypto_keyring", "Encryption", s.cipher != nil && s.cipher.HasKey(s.cipher.ActiveKeyID())},
	} {
		status := "healthy"
		if !component.healthy {
			status = "degraded"
			r.Status = "degraded"
		}
		r.Components = append(r.Components, publicStatusComponent{component.name, component.label, status})
	}
	s.publicStatusCache = r
	s.publicStatusUntil = now.Add(5 * time.Second)
	return r
}
