package httpserver

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

type inboxOTPHighlight struct {
	Code        string  `json:"code"`
	Confidence  float64 `json:"confidence"`
	MatchedRule string  `json:"matched_rule"`
}

type inboxAttachmentMeta struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Inline      bool   `json:"inline"`
}

type webmailQuery struct {
	keyword, sender string
	hasOTP          *bool
	thread          bool
}

func (q webmailQuery) filtered() bool { return q.keyword != "" || q.sender != "" || q.hasOTP != nil }

// A single source also gives the public rate limiter the same token identity.
func publicInboxCredential(r *http.Request) (string, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", false
	}
	tokens, queryPresent := values["token"]
	if len(r.Header.Values("Authorization")) > 0 {
		if queryPresent {
			return "", false
		}
		token, ok := strictBearerToken(r)
		return token, ok && validAPIKey(token)
	}
	if len(tokens) != 1 || !validAPIKey(tokens[0]) {
		return "", false
	}
	return tokens[0], true
}

func localizePublicSyncWarning(warning, lang string) string {
	if lang != "en-US" || warning == "" {
		return warning
	}
	if strings.Contains(warning, "ICLOUD_STORAGE_FULL") {
		return "[ICLOUD_STORAGE_FULL] Mailbox storage is full and Apple cannot receive new incoming emails. Please contact the administrator to free space or upgrade storage, then resend."
	}
	switch warning {
	case "该隐藏邮箱或所属主号当前已停用，仅展示本地已归档邮件。":
		return "This alias or its parent account is disabled; showing locally archived messages only."
	case "主号 iCloud Web 网页收件会话已过期，请前往主号详情一键重连 iCloud Web（已展示本地归档）。":
		return "The parent account's iCloud Web session has expired. Please reconnect iCloud Web in account details (showing local archive)."
	case "当前主号尚未开通 iCloud 邮件且未绑定外部转发收件器，仅展示本地已归档邮件。":
		return "The parent account does not have iCloud Mail enabled or an external forwarder configured; showing locally archived messages only."
	case "主号 IMAP 应用专用密码认证失败，请更新 16 位 Apple 专用密码或切换至免专用密码的原生设备收件模式（已展示本地归档）。":
		return "IMAP app-specific password authentication failed. Please update the 16-character password or switch to native device sync (showing local archive)."
	case publicQuarantinedWarningZH:
		return "The inbox receiving channel is temporarily restricted; showing the latest local archive."
	case syncTimeoutWarningZH:
		return "Live sync timed out while waiting for upstream; showing the latest local archive."
	case syncDeferredWarningZH:
		return "Live sync is briefly throttled; please try again in a few seconds (showing local archive)."
	case "实时拉取上游新邮件暂未完成（可能处于冷却或连接受限），当前已展示本地最新归档。":
		return "Live upstream sync did not complete (possibly rate-limited or restricted); showing the latest local archive."
	case "触发主号后台同步未成功，当前已展示本地最新归档。":
		return "Failed to trigger background sync for the parent account; showing the latest local archive."
	default:
		return warning
	}
}

func parseWebmailQuery(c *gin.Context) (webmailQuery, bool) {
	q := webmailQuery{}
	values := c.Request.URL.Query()
	invalid := func() (webmailQuery, bool) {
		msg := "无效的收件筛选参数"
		if resolvePublicPageLocale(c.Request) == "en-US" {
			msg = "Invalid inbox filter parameters"
		}
		writeErrorEnvelopeEx(c, http.StatusBadRequest, "INVALID_REQUEST", msg, errorEnvelopeOptions{Abort: true})
		return webmailQuery{}, false
	}
	for _, key := range []string{"q", "sender", "has_otp", "thread"} {
		if len(values[key]) > 1 {
			return invalid()
		}
	}
	q.keyword = strings.ToLower(strings.TrimSpace(values.Get("q")))
	q.sender = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(values.Get("sender")), "."))
	if utf8.RuneCountInString(q.keyword) > 200 || len(q.sender) > 253 {
		return invalid()
	}
	if q.sender != "" {
		for _, label := range strings.Split(q.sender, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return invalid()
			}
			for _, ch := range label {
				if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
					return invalid()
				}
			}
		}
	}
	for _, key := range []string{"has_otp", "thread"} {
		if raw, present := values[key]; present {
			if raw[0] != "true" && raw[0] != "false" {
				return invalid()
			}
			value := raw[0] == "true"
			if key == "has_otp" {
				q.hasOTP = &value
			} else {
				q.thread = value
			}
		}
	}
	return q, true
}

func publicMailboxState(alias domain.Alias, messages []inboxMessageDTO, total int) (string, int) {
	if total == 0 {
		return "waiting", 3000
	}
	var latest time.Time
	if alias.LatestReceivedAt != nil {
		latest = *alias.LatestReceivedAt
	}
	if len(messages) > 0 {
		received := messages[0].receivedAt
		if received.IsZero() {
			received, _ = time.Parse(time.RFC3339Nano, messages[0].ReceivedAt)
		}
		if received.After(latest) {
			latest = received
		}
	}
	if alias.LastAccessedAt != nil && !latest.IsZero() && !alias.LastAccessedAt.Before(latest) {
		return "picked", 30000
	}
	return "received", 15000
}

func prepareWebmailMessages(messages []inboxMessageDTO, q webmailQuery) []inboxMessageDTO {
	ids := make(map[string]int, len(messages))
	roots := make([]int, len(messages))
	var root func(int) int
	root = func(i int) int {
		for roots[i] != i {
			i = roots[i]
		}
		return i
	}
	join := func(a, b int) {
		a, b = root(a), root(b)
		if messages[a].ThreadKey > messages[b].ThreadKey {
			a, b = b, a
		}
		roots[b] = a
	}
	for i := range messages {
		roots[i] = i
		m := &messages[i]
		subject := normalizeThreadSubject(m.Subject)
		identity := "subject:" + subject
		if subject == "" {
			identity = "message:" + strings.TrimSpace(m.MessageID)
			if m.inReplyTo != "" {
				identity = "message:" + strings.TrimSpace(m.inReplyTo)
			}
			if m.MessageID == "" && m.inReplyTo == "" {
				identity = fmt.Sprintf("uid:%d", m.MailboxUID)
			}
		}
		m.ThreadKey = threadDigest(identity)
		if m.MessageID != "" {
			ids[strings.TrimSpace(m.MessageID)] = i
		}
		m.SafeHTML = stripHTMLInlineStyleAttrs(m.SafeHTML)
		m.HasHTML = m.SafeHTML != ""
		m.OTPHighlight = describeInboxOTP(*m)
		m.AttachmentsMeta = make([]inboxAttachmentMeta, 0, len(m.Attachments))
		for _, a := range m.Attachments {
			m.AttachmentsMeta = append(m.AttachmentsMeta, inboxAttachmentMeta{a.Filename, a.ContentType, max(a.Size, 0), a.Inline})
		}
	}
	// Union reply links with normalized subjects; cycles terminate without recursion.
	subjects := make(map[string]int, len(messages))
	for i, m := range messages {
		if parent, exists := ids[strings.TrimSpace(m.inReplyTo)]; exists {
			join(i, parent)
		}
		if previous, exists := subjects[m.ThreadKey]; exists {
			join(i, previous)
		} else {
			subjects[m.ThreadKey] = i
		}
	}
	for i := range messages {
		messages[i].ThreadKey = messages[root(i)].ThreadKey
	}
	keywordTokens := strings.Fields(strings.ToLower(q.keyword))
	result := make([]inboxMessageDTO, 0, defaultInboxMessageLimit)
	for _, m := range messages {
		if q.hasOTP != nil && *q.hasOTP != (m.OTPHighlight.Code != "") {
			continue
		}
		if q.sender != "" {
			matched := false
			for _, from := range m.From {
				if at := strings.LastIndexByte(from.Email, '@'); at >= 0 && strings.EqualFold(from.Email[at+1:], q.sender) {
					matched = true
				}
			}
			if !matched {
				continue
			}
		}
		if len(keywordTokens) > 0 && !webmailMessageMatchesKeywords(m, keywordTokens) {
			continue
		}
		result = append(result, m)
		if len(result) == defaultInboxMessageLimit {
			break
		}
	}
	if q.thread {
		order := make(map[string]int, len(result))
		for i, m := range result {
			if _, exists := order[m.ThreadKey]; !exists {
				order[m.ThreadKey] = i
			}
		}
		sort.SliceStable(result, func(i, j int) bool { return order[result[i].ThreadKey] < order[result[j].ThreadKey] })
	}
	return result
}

func formatOptionalAddressesText(list []domain.MailAddress) string {
	if len(list) == 0 {
		return ""
	}
	formatted := formatAddressesText(list)
	if formatted == "未知发件人" {
		return ""
	}
	return formatted
}

func appendAttachmentSearchNames(b *strings.Builder, rawName string) {
	name := strings.TrimSpace(rawName)
	if name == "" {
		b.WriteString("\n未命名附件")
		return
	}
	b.WriteByte('\n')
	b.WriteString(name)
	normalized := strings.TrimSpace(strings.NewReplacer("/", " · ", "\\", " · ").Replace(name))
	if normalized != name {
		b.WriteByte(' ')
		b.WriteString(normalized)
	}
}

func webmailMessageMatchesKeywords(m inboxMessageDTO, tokens []string) bool {
	if len(tokens) == 0 {
		return true
	}
	subject := strings.TrimSpace(m.Subject)
	if subject == "" {
		subject = "(无主题)"
	}
	var b strings.Builder
	b.WriteString(subject)
	b.WriteByte('\n')
	b.WriteString(formatAddressesText(m.From))
	for _, addr := range m.From {
		if at := strings.LastIndexByte(addr.Email, '@'); at >= 0 && at+1 < len(addr.Email) {
			b.WriteByte(' ')
			b.WriteString(strings.TrimSuffix(strings.TrimSpace(addr.Email[at+1:]), "."))
		}
	}
	b.WriteByte('\n')
	b.WriteString(formatOptionalAddressesText(m.To))
	b.WriteByte('\n')
	b.WriteString(formatOptionalAddressesText(m.CC))
	b.WriteByte('\n')
	b.WriteString(m.OTP)
	b.WriteByte(' ')
	b.WriteString(m.OTPHighlight.Code)
	b.WriteByte('\n')
	b.WriteString(m.Snippet)
	b.WriteByte('\n')
	b.WriteString(m.TextBody)
	if m.SafeHTML != "" {
		b.WriteByte('\n')
		b.WriteString(plainTextFromHTML(m.SafeHTML))
	}
	for _, tag := range m.PlusTags {
		cleanTag := strings.TrimSpace(tag)
		if cleanTag == "" {
			continue
		}
		b.WriteByte(' ')
		b.WriteString(cleanTag)
		if !strings.HasPrefix(cleanTag, "+") {
			b.WriteString(" +")
			b.WriteString(cleanTag)
		}
	}
	if len(m.AttachmentsMeta) > 0 {
		for _, att := range m.AttachmentsMeta {
			appendAttachmentSearchNames(&b, att.Filename)
		}
	} else {
		for _, att := range m.Attachments {
			appendAttachmentSearchNames(&b, att.Filename)
		}
	}
	haystack := strings.ToLower(b.String())
	for _, tok := range tokens {
		if !strings.Contains(haystack, tok) {
			return false
		}
	}
	return true
}

func normalizeThreadSubject(subject string) string {
	subject = strings.ToLower(strings.Join(strings.Fields(subject), " "))
	for {
		stripped := false
		for _, prefix := range []string{"re:", "fw:", "fwd:", "回复:", "回复：", "转发:", "转发："} {
			if strings.HasPrefix(subject, prefix) {
				subject = strings.TrimSpace(strings.TrimPrefix(subject, prefix))
				stripped = true
				break
			}
		}
		if !stripped {
			return subject
		}
	}
}

func threadDigest(identity string) string {
	digest := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("th_%x", digest[:12])
}

func describeInboxOTP(m inboxMessageDTO) inboxOTPHighlight {
	if !domain.IsSixDigitOTP(m.OTP) {
		return inboxOTPHighlight{MatchedRule: "none"}
	}
	if mail.ExtractOTP(m.Subject, "", "") == m.OTP {
		return inboxOTPHighlight{m.OTP, 0.9, "subject_six_digit"}
	}
	if mail.ExtractOTP("", m.TextBody, "") == m.OTP {
		return inboxOTPHighlight{m.OTP, 0.85, "body_six_digit"}
	}
	return inboxOTPHighlight{m.OTP, 0.7, "archived_otp"}
}
