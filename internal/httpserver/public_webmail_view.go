package httpserver

import (
	"bytes"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func (s *Server) publicInboxViewPage(c *gin.Context) {
	c.Header("Cache-Control", "no-store, private")
	c.Header("Pragma", "no-cache")
	c.Header("Vary", "Accept-Language")
	c.Header("Content-Type", "text/html; charset=utf-8")

	lang := resolvePublicPageLocale(c.Request)
	isEn := lang == "en-US"
	if _, err := loadVerifiedCommunity(); err != nil {
		title, desc := "邮件服务暂不可用", "社区完整性校验未通过，请稍后重试。"
		if isEn {
			title, desc = "Mail Service Temporarily Unavailable", "Community integrity verification failed. Please try again later."
		}
		c.Data(http.StatusServiceUnavailable, "text/html; charset=utf-8", renderPublicInboxErrorHTMLForLang(lang, title, desc, c.Request.URL.RawQuery))
		return
	}
	values, queryErr := url.ParseQuery(c.Request.URL.RawQuery)
	token, valid := publicInboxCredential(c.Request)
	if queryErr != nil || !valid {
		if c.Request.Method == http.MethodHead {
			c.Status(http.StatusUnauthorized)
			return
		}
		title, desc := "查件分享链接无效", "请确认分享链接完整且未被截断。"
		if isEn {
			title, desc = "Invalid Inbox Share Link", "Please make sure the share link is complete and not truncated."
		}
		c.Data(http.StatusUnauthorized, "text/html; charset=utf-8", renderPublicInboxErrorHTMLForLang(lang, title, desc, c.Request.URL.RawQuery))
		return
	}
	aliasID, candidate := secure.InboxTokenAliasID(token)
	alias, lookupErr := domain.Alias{}, store.ErrNotFound
	if candidate {
		alias, lookupErr = s.store.GetAlias(c.Request.Context(), aliasID)
	}
	if lookupErr != nil || alias.CredentialMode != domain.AliasCredentialModeV2 ||
		!alias.Enabled || alias.AccountDisabled ||
		!s.cipher.VerifyInboxToken(token, aliasID, alias.APIKeyHash) {
		status := http.StatusUnauthorized
		title, desc := "查件分享链接已失效", "该邮箱凭据可能已轮换，或隐藏邮箱已被停用。"
		if isEn {
			title, desc = "Inbox Share Link Expired", "The mailbox credentials may have been rotated, or the alias has been disabled."
		}
		if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
			status = http.StatusServiceUnavailable
			title, desc = "邮件服务暂不可用", "请稍后刷新页面重试。"
			if isEn {
				title, desc = "Mail Service Temporarily Unavailable", "Please refresh the page and try again shortly."
			}
		}
		if c.Request.Method == http.MethodHead {
			c.Status(status)
			return
		}
		c.Data(status, "text/html; charset=utf-8", renderPublicInboxErrorHTMLForLang(lang, title, desc, c.Request.URL.RawQuery))
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}

	release, admitted := s.beginScopedMailboxPickupMode(c, alias.AccountID, alias.ID, "inbox", false)
	if !admitted {
		return
	}
	defer release()

	tag := strings.TrimPrefix(strings.TrimSpace(values.Get("tag")), "+")
	allowRemoteImages := parseTruthyParam(values.Get("remote_images"))
	syncWarning := ""
	if !publicSilentRateLimited(c) && s.tryAcquireHTMLInboxSync(alias.ID) {
		syncWarning = localizePublicSyncWarning(s.triggerOnDemandInboxSync(c.Request.Context(), alias, 6*time.Second), lang)
	}
	// The page may have waited while the administrator rotated or disabled it.
	alias, ok := s.authenticatePublicInboxToken(c)
	if !ok {
		return
	}

	messages, totalArchived, err := s.loadInboxPreviewMessages(c.Request.Context(), alias, defaultInboxMessageLimit, tag, allowRemoteImages)
	if err != nil {
		title, desc := "邮件归档读取失败", "请稍后刷新重试。"
		if isEn {
			title, desc = "Failed to Load Mail Archive", "Please refresh and try again shortly."
		}
		c.Data(http.StatusServiceUnavailable, "text/html; charset=utf-8", renderPublicInboxErrorHTMLForLang(lang, title, desc, c.Request.URL.RawQuery))
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", renderPublicInboxHTMLForLang(alias, token, tag, messages, totalArchived, syncWarning, allowRemoteImages, lang, c.Request.URL.RawQuery))
}

func (s *Server) tryAcquireHTMLInboxSync(aliasID int64) bool {
	key := strconv.FormatInt(aliasID, 10) + "|inbox_html"
	now := s.now()
	s.aliasDemandRateMu.Lock()
	defer s.aliasDemandRateMu.Unlock()
	if s.aliasScopedDemandRate == nil {
		s.aliasScopedDemandRate = make(map[string]aliasDemandRateState)
	}
	state := s.aliasScopedDemandRate[key]
	if now.Before(state.nextAt) {
		return false
	}
	if len(s.aliasScopedDemandRate) >= 1024 {
		for cached, value := range s.aliasScopedDemandRate {
			if !now.Before(value.nextAt) {
				delete(s.aliasScopedDemandRate, cached)
			}
		}
		if len(s.aliasScopedDemandRate) >= 4096 {
			return false
		}
	}
	s.aliasScopedDemandRate[key] = aliasDemandRateState{nextAt: now.Add(3 * time.Second)}
	return true
}

const publicWebmailRefractSVG = `<svg class="lg-svg-defs" aria-hidden="true" focusable="false"><defs><filter id="lg-refract-rim" x="-8%" y="-8%" width="116%" height="116%" color-interpolation-filters="sRGB"><feGaussianBlur in="SourceAlpha" stdDeviation="1.2" result="rimBlur"/><feSpecularLighting in="rimBlur" surfaceScale="1.5" specularConstant="0.75" specularExponent="24" lighting-color="#ffffff" result="rimSpec"><fePointLight x="-60" y="-80" z="160"/></feSpecularLighting><feComposite in="rimSpec" in2="SourceAlpha" operator="in" result="rimClip"/><feBlend mode="screen" in="SourceGraphic" in2="rimClip"/></filter></defs></svg>`

const publicBrandIconLinks = `<link rel="icon" href="/favicon.ico" sizes="any">
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png">`

func renderPublicInboxErrorHTML(title, description string) []byte {
	return renderPublicInboxErrorHTMLForLang("zh-CN", title, description, "")
}

func renderPublicWebmailCommunityBar(lang string) string {
	info, err := loadVerifiedCommunity()
	if err != nil {
		return ""
	}
	isEn := lang == "en-US"
	lead := "官方社区 · 获取更新与对接脚本："
	qqLabel := "QQ 群 " + info.QQNumber + " ↗"
	tgLabel := "Telegram 群 ↗"
	if isEn {
		lead = "Official Community · Updates & Scripts:"
		qqLabel = "QQ Group " + info.QQNumber + " ↗"
		tgLabel = "Telegram Group ↗"
	}
	return `<footer class="wm-community-bar" data-optical-row="1" aria-label="Official Community">` +
		`<span class="wm-community-bar__lead">` + html.EscapeString(lead) + `</span>` +
		`<div class="wm-community-bar__links">` +
		`<a class="wm-community-link wm-community-link--qq" href="` + html.EscapeString(info.QQUrl) + `" target="_blank" rel="noopener noreferrer">` + html.EscapeString(qqLabel) + `</a>` +
		`<a class="wm-community-link wm-community-link--tg" href="` + html.EscapeString(info.TGUrl) + `" target="_blank" rel="noopener noreferrer">` + html.EscapeString(tgLabel) + `</a>` +
		`</div></footer>`
}

func renderPublicInboxErrorHTMLForLang(lang, title, description, rawQuery string) []byte {
	isEn := lang == "en-US"
	htmlLang := "zh-CN"
	targetLang, switchLabel := "en", "English"
	if isEn {
		htmlLang = "en-US"
		targetLang, switchLabel = "zh", "简体中文"
	}
	langLink := ""
	if rawQuery != "" {
		switchHref := html.EscapeString(buildPublicLangSwitchURL("/inbox/view", rawQuery, targetLang))
		langLink = `<p><a class="wm-btn" href="` + switchHref + `">` + switchLabel + `</a></p>`
	}
	return []byte(`<!doctype html><html lang="` + htmlLang + `" data-lang="` + htmlLang + `" data-theme="system"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">` +
		publicBrandIconLinks + `<title>` +
		html.EscapeString(title) + ` · iCloud Mail</title><link rel="stylesheet" href="/inbox/assets/webmail.css"></head><body>` +
		publicWebmailRefractSVG +
		`<main class="wm-app"><section class="wm-reader lg-platter-card lg-tier-2"><div class="wm-empty"><h1 class="wm-empty__title">` +
		html.EscapeString(title) + `</h1><p class="wm-empty__desc">` +
		html.EscapeString(description) + `</p>` + langLink + `</div></section>` +
		renderPublicWebmailCommunityBar(lang) +
		`</main></body></html>`)
}

func publicInboxEmailCSP(allowRemoteImages bool) string {
	imgSrc := "data: cid:"
	if allowRemoteImages {
		imgSrc = "https: data: cid:"
	}
	return "default-src 'none'; img-src " + imgSrc + "; style-src 'self'; media-src 'none'; font-src 'none'; connect-src 'none'; form-action 'none'"
}

func buildPublicInboxEmailSrcdoc(safeHTML string, allowRemoteImages bool) string {
	return buildPublicInboxEmailSrcdocForLang(safeHTML, allowRemoteImages, "zh-CN")
}

func buildPublicInboxEmailSrcdocForLang(safeHTML string, allowRemoteImages bool, lang string) string {
	htmlLang := "zh-CN"
	if lang == "en-US" {
		htmlLang = "en-US"
	}
	cleanedHTML := stripHTMLInlineStyleAttrs(safeHTML)
	return `<!doctype html><html lang="` + htmlLang + `"><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="` +
		publicInboxEmailCSP(allowRemoteImages) +
		`"><link rel="stylesheet" href="/inbox/assets/webmail-mail.css"></head><body>` +
		cleanedHTML + `</body></html>`
}

func renderPublicInboxHTML(
	alias domain.Alias,
	token, tag string,
	messages []inboxMessageDTO,
	totalArchived int,
	syncWarning string,
	allowRemoteImages bool,
) []byte {
	return renderPublicInboxHTMLForLang(alias, token, tag, messages, totalArchived, syncWarning, allowRemoteImages, "zh-CN", "")
}

func renderPublicInboxHTMLForLang(
	alias domain.Alias,
	token, tag string,
	messages []inboxMessageDTO,
	totalArchived int,
	syncWarning string,
	allowRemoteImages bool,
	lang string,
	rawQuery string,
) []byte {
	var buf bytes.Buffer
	isEn := lang == "en-US"
	htmlLang := "zh-CN"
	targetLang, switchLabel := "en", "English"
	pageTitlePrefix := "收件查看"
	eyebrowText := "iCloud Mail · 公开只读轻量 Webmail"
	syncBtnText := "立即同步"
	emptyTitle := "暂无到达邮件"
	emptyDesc := "当前未收到匹配邮件，新邮件送达后将自动显示在此处。"
	noSubject := "(无主题)"
	fromLabel := "发件人："
	timeLabel := "时间："
	iframeTitle := "邮件正文"
	noContent := "（无可用正文内容）"
	if isEn {
		htmlLang = "en-US"
		targetLang, switchLabel = "zh", "简体中文"
		pageTitlePrefix = "Inbox"
		eyebrowText = "iCloud Mail · Public Read-Only Webmail"
		syncBtnText = "Sync Now"
		emptyTitle = "No emails yet"
		emptyDesc = "No matching emails received yet. New messages will appear here automatically."
		noSubject = "(No Subject)"
		fromLabel = "From: "
		timeLabel = "Time: "
		iframeTitle = "Email body"
		noContent = "(No content available)"
	}
	switchQuery := rawQuery
	if switchQuery == "" && token != "" {
		params := url.Values{}
		params.Set("token", token)
		if tag != "" {
			params.Set("tag", tag)
		}
		if allowRemoteImages {
			params.Set("remote_images", "1")
		}
		switchQuery = params.Encode()
	}
	switchHref := buildPublicLangSwitchURL("/inbox/view", switchQuery, targetLang)

	remoteAttr := "0"
	if allowRemoteImages {
		remoteAttr = "1"
	}
	buf.WriteString(`<!doctype html><html lang="`)
	buf.WriteString(htmlLang)
	buf.WriteString(`" data-lang="`)
	buf.WriteString(htmlLang)
	buf.WriteString(`" data-theme="system"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">`)
	buf.WriteString(publicBrandIconLinks)
	buf.WriteString(`<title>`)
	buf.WriteString(pageTitlePrefix)
	buf.WriteString(` · `)
	buf.WriteString(html.EscapeString(alias.Address))
	buf.WriteString(`</title><link rel="stylesheet" href="/inbox/assets/webmail.css"><script type="module" src="/inbox/assets/webmail.js"></script></head><body data-api-endpoint="/api/v1/inbox" data-lang="`)
	buf.WriteString(htmlLang)
	buf.WriteString(`" data-token="`)
	buf.WriteString(html.EscapeString(token))
	buf.WriteString(`" data-address="`)
	buf.WriteString(html.EscapeString(alias.Address))
	buf.WriteString(`" data-label="`)
	buf.WriteString(html.EscapeString(alias.Label))
	buf.WriteString(`" data-tag="`)
	buf.WriteString(html.EscapeString(tag))
	buf.WriteString(`" data-remote-images="`)
	buf.WriteString(remoteAttr)
	buf.WriteString(`">`)
	buf.WriteString(publicWebmailRefractSVG)
	buf.WriteString(`<div id="webmail-app" class="wm-root"><div class="wm-app"><header class="wm-masthead lg-control-bar lg-tier-1"><div class="wm-brand"><div class="wm-eyebrow">`)
	buf.WriteString(eyebrowText)
	buf.WriteString(`</div><h1 class="wm-address">`)
	buf.WriteString(html.EscapeString(alias.Address))
	buf.WriteString(`</h1><div class="wm-meta-pills">`)
	if alias.Label != "" {
		buf.WriteString(`<span class="lg-badge lg-badge--info">`)
		buf.WriteString(html.EscapeString(alias.Label))
		buf.WriteString(`</span>`)
	}
	if tag != "" {
		buf.WriteString(`<span class="lg-badge lg-badge--ok">+`)
		buf.WriteString(html.EscapeString(tag))
		buf.WriteString(`</span>`)
	}
	if isEn {
		buf.WriteString(`<span class="lg-badge lg-tabular-nums">Showing `)
		buf.WriteString(strconv.Itoa(len(messages)))
		buf.WriteString(` · Archived `)
		buf.WriteString(strconv.Itoa(totalArchived))
		buf.WriteString(`</span>`)
	} else {
		buf.WriteString(`<span class="lg-badge lg-tabular-nums">展示 `)
		buf.WriteString(strconv.Itoa(len(messages)))
		buf.WriteString(` 封 · 归档 `)
		buf.WriteString(strconv.Itoa(totalArchived))
		buf.WriteString(` 封</span>`)
	}
	buf.WriteString(`</div></div><div class="wm-actions"><a class="wm-btn" href="`)
	buf.WriteString(html.EscapeString(switchHref))
	buf.WriteString(`">`)
	buf.WriteString(switchLabel)
	buf.WriteString(`</a><button type="button" id="refresh-btn" class="wm-btn wm-btn--primary" data-action="manual-refresh">`)
	buf.WriteString(syncBtnText)
	buf.WriteString(`</button></div></header>`)

	if syncWarning != "" {
		buf.WriteString(`<section id="sync-banner" class="wm-live-strip lg-alert-surface" data-tone="warn" role="status"><div class="wm-live-strip__title">`)
		buf.WriteString(html.EscapeString(syncWarning))
		buf.WriteString(`</div></section>`)
	} else {
		buf.WriteString(`<section id="sync-banner" class="wm-live-strip lg-alert-surface" hidden></section>`)
	}

	buf.WriteString(`<section id="messages-root" class="wm-reader lg-platter-card lg-tier-2">`)
	if len(messages) == 0 {
		buf.WriteString(`<div class="wm-empty"><h2 class="wm-empty__title">`)
		buf.WriteString(emptyTitle)
		buf.WriteString(`</h2><p class="wm-empty__desc">`)
		buf.WriteString(emptyDesc)
		buf.WriteString(`</p></div>`)
	} else {
		buf.WriteString(`<div class="wm-mail-stack">`)
		for _, msg := range messages {
			buf.WriteString(`<article class="wm-mail-card" data-optical-row="1" data-message-uid="`)
			buf.WriteString(strconv.FormatUint(uint64(msg.MailboxUID), 10))
			buf.WriteString(`"><div class="wm-mail-card__body-wrap"><div class="wm-reader-head"><div><h2 class="wm-reader-title">`)
			subj := msg.Subject
			if strings.TrimSpace(subj) == "" {
				subj = noSubject
			}
			buf.WriteString(html.EscapeString(subj))
			buf.WriteString(`</h2><div class="wm-reader-submeta lg-tabular-nums"><span>`)
			buf.WriteString(fromLabel)
			buf.WriteString(html.EscapeString(formatAddressesTextForLang(msg.From, lang)))
			buf.WriteString(`</span><span>`)
			buf.WriteString(timeLabel)
			buf.WriteString(html.EscapeString(msg.ReceivedAt))
			buf.WriteString(`</span></div></div>`)
			if msg.OTP != "" {
				buf.WriteString(`<button type="button" class="wm-mini-btn wm-mini-btn--otp lg-tabular-nums" data-action="copy-otp" data-otp-code="`)
				buf.WriteString(html.EscapeString(msg.OTP))
				buf.WriteString(`" data-copy-otp="`)
				buf.WriteString(html.EscapeString(msg.OTP))
				if isEn {
					buf.WriteString(`">OTP `)
					buf.WriteString(html.EscapeString(msg.OTP))
					buf.WriteString(` · Click to copy</button>`)
				} else {
					buf.WriteString(`">验证码 `)
					buf.WriteString(html.EscapeString(msg.OTP))
					buf.WriteString(` · 点击复制</button>`)
				}
			}
			buf.WriteString(`</div>`)
			cleanedSafeHTML := stripHTMLInlineStyleAttrs(msg.SafeHTML)
			if msg.HasHTML && cleanedSafeHTML != "" {
				srcdoc := buildPublicInboxEmailSrcdocForLang(cleanedSafeHTML, allowRemoteImages, lang)
				buf.WriteString(`<iframe sandbox="" referrerpolicy="no-referrer" class="wm-mail-frame mail-frame" data-optical-row="1" srcdoc="`)
				buf.WriteString(html.EscapeString(srcdoc))
				buf.WriteString(`" title="`)
				buf.WriteString(iframeTitle)
				buf.WriteString(`"></iframe>`)
			} else if msg.TextBody != "" {
				buf.WriteString(`<pre class="wm-mail-body">`)
				buf.WriteString(html.EscapeString(msg.TextBody))
				buf.WriteString(`</pre>`)
			} else {
				buf.WriteString(`<p class="wm-empty__desc">`)
				buf.WriteString(noContent)
				buf.WriteString(`</p>`)
			}
			buf.WriteString(`</div></article>`)
		}
		buf.WriteString(`</div>`)
	}
	buf.WriteString(`</section>`)
	buf.WriteString(renderPublicWebmailCommunityBar(lang))
	buf.WriteString(`<div id="toast" class="wm-toast" data-optical-row="1" hidden></div></div></div></body></html>`)
	return buf.Bytes()
}

func formatAddressesText(list []domain.MailAddress) string {
	return formatAddressesTextForLang(list, "zh-CN")
}

func formatAddressesTextForLang(list []domain.MailAddress, lang string) string {
	unknown := "未知发件人"
	if lang == "en-US" {
		unknown = "Unknown sender"
	}
	if len(list) == 0 {
		return unknown
	}
	parts := make([]string, 0, len(list))
	for _, item := range list {
		name := strings.TrimSpace(item.Name)
		email := strings.TrimSpace(item.SenderDisplayEmail())
		if name != "" && email != "" && !strings.EqualFold(name, email) {
			parts = append(parts, name+" <"+email+">")
		} else if email != "" {
			parts = append(parts, email)
		} else if name != "" {
			parts = append(parts, name)
		}
	}
	if len(parts) == 0 {
		return unknown
	}
	return strings.Join(parts, ", ")
}
