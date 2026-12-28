package httpserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	stdmail "net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	defaultInboxMessageLimit = 5
	maxInboxMessageLimit     = 10
	inboxPreviewBodyBudget   = 512 << 10
	inboxSnippetMaxRunes     = 160
)

type inboxAliasDTO struct {
	ID                 int64   `json:"id"`
	AccountID          int64   `json:"account_id,omitempty"`
	AccountEmail       string  `json:"account_email,omitempty"`
	Address            string  `json:"address"`
	Label              string  `json:"label,omitempty"`
	GroupID            *int64  `json:"group_id,omitempty"`
	GroupName          string  `json:"group_name,omitempty"`
	Enabled            bool    `json:"enabled"`
	AccountEnabled     bool    `json:"account_enabled"`
	MailTransport      string  `json:"mail_transport,omitempty"`
	LastSyncedAt       *string `json:"last_synced_at"`
	LatestReceivedAt   *string `json:"latest_received_at,omitempty"`
	OTPURLPath         string  `json:"otp_url_path,omitempty"`
	InboxSharePath     string  `json:"inbox_share_path,omitempty"`
	StorageWarningCode string  `json:"storage_warning_code,omitempty"`
	StorageUsedBytes   uint64  `json:"storage_used_bytes,omitempty"`
	StorageTotalBytes  uint64  `json:"storage_total_bytes,omitempty"`
	StorageOverQuota   bool    `json:"storage_over_quota,omitempty"`
}

type inboxSuggestItemDTO struct {
	ID               int64   `json:"id"`
	AccountID        int64   `json:"account_id"`
	AccountEmail     string  `json:"account_email"`
	Address          string  `json:"address"`
	Label            string  `json:"label"`
	GroupName        string  `json:"group_name"`
	Enabled          bool    `json:"enabled"`
	LatestReceivedAt *string `json:"latest_received_at"`
}

type inboxMessageDTO struct {
	ID                  int64                 `json:"id"`
	MailboxUID          uint32                `json:"mailbox_uid"`
	MessageID           string                `json:"message_id"`
	Subject             string                `json:"subject"`
	From                []domain.MailAddress  `json:"from"`
	To                  []domain.MailAddress  `json:"to"`
	CC                  []domain.MailAddress  `json:"cc"`
	SentAt              *string               `json:"sent_at"`
	ReceivedAt          string                `json:"received_at"`
	OTP                 string                `json:"otp,omitempty"`
	Snippet             string                `json:"snippet"`
	TextBody            string                `json:"text_body"`
	SafeHTML            string                `json:"safe_html"`
	HasHTML             bool                  `json:"has_html"`
	RemoteImagesBlocked bool                  `json:"remote_images_blocked"`
	ContentState        string                `json:"content_state"`
	ContentBytes        int64                 `json:"content_bytes"`
	BodyTruncated       bool                  `json:"body_truncated"`
	Attachments         []domain.Attachment   `json:"attachments"`
	PlusTags            []string              `json:"plus_tags"`
	ThreadKey           string                `json:"thread_key"`
	OTPHighlight        inboxOTPHighlight     `json:"otp_highlight"`
	AttachmentsMeta     []inboxAttachmentMeta `json:"attachments_meta"`
	inReplyTo           string
	receivedAt          time.Time
}

func (s *Server) publicInboxMessages(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	alias, ok := s.authenticatePublicInboxToken(c)
	if !ok {
		return
	}
	release, ok := s.beginScopedMailboxPickupMode(c, alias.AccountID, alias.ID, "inbox", false)
	if !ok {
		return
	}
	defer release()

	options, valid := parseWebmailQuery(c)
	if !valid {
		return
	}
	tag := strings.TrimPrefix(strings.TrimSpace(c.Query("tag")), "+")
	if utf8.RuneCountInString(tag) > 128 {
		s.writeAPIError(c, http.StatusBadRequest, "INVALID_REQUEST", "tag 参数过长")
		return
	}
	allowRemoteImages := parseTruthyParam(c.Query("remote_images"))
	syncWarning := ""
	if !publicSilentRateLimited(c) && parseTruthyParam(c.DefaultQuery("sync", "1")) {
		syncWarning = s.triggerOnDemandInboxSync(c.Request.Context(), alias, 8*time.Second, false)
	} else {
		syncWarning = s.storageFullSyncWarning(c.Request.Context(), alias.AccountID, false)
	}
	alias, ok = s.authenticatePublicInboxToken(c)
	if !ok {
		return
	}
	limit := defaultInboxMessageLimit
	if options.filtered() || options.thread {
		limit = 20
	}
	messages, totalArchived, err := s.loadInboxPreviewMessages(c.Request.Context(), alias, limit, tag, allowRemoteImages)
	if err != nil {
		s.logger.Error("读取公开收件分享归档失败", "alias_id", alias.ID, "error", err, "request_id", requestID(c))
		s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "邮件归档暂不可用")
		return
	}
	state, pollHint := publicMailboxState(alias, messages, totalArchived)
	messages = prepareWebmailMessages(messages, options)
	if touchErr := s.store.TouchAliasAccess(c.Request.Context(), alias.ID, s.now().UTC()); touchErr != nil {
		s.logger.Warn("更新公开收件访问时间失败", "alias_id", alias.ID, "error", touchErr, "request_id", requestID(c))
	}
	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"alias":           s.buildInboxAliasDTO(c.Request.Context(), alias, false),
			"messages":        messages,
			"total_archived":  totalArchived,
			"sync_warning":    syncWarning,
			"mailbox_state":   state,
			"last_checked_at": adminAPITime(s.now().UTC()),
			"poll_hint_ms":    pollHint,
		},
	})
}

func (s *Server) authenticatePublicInboxToken(c *gin.Context) (domain.Alias, bool) {
	token, valid := publicInboxCredential(c.Request)
	if !valid {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "查件分享链接无效")
		return domain.Alias{}, false
	}
	aliasID, candidate := secure.InboxTokenAliasID(token)
	if !candidate {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "查件分享链接无效")
		return domain.Alias{}, false
	}
	alias, lookupErr := s.store.GetAlias(c.Request.Context(), aliasID)
	if errors.Is(lookupErr, store.ErrNotFound) {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "查件分享链接无效")
		return domain.Alias{}, false
	}
	if lookupErr != nil {
		s.logger.Error("查询收件分享令牌失败", "error", lookupErr, "request_id", requestID(c))
		s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "数据库暂不可用")
		return domain.Alias{}, false
	}
	if alias.CredentialMode != domain.AliasCredentialModeV2 ||
		!alias.Enabled || alias.AccountDisabled ||
		!s.cipher.VerifyInboxToken(token, aliasID, alias.APIKeyHash) {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "查件分享链接已失效或已轮换")
		return domain.Alias{}, false
	}
	s.rememberPublicationAlias(c, alias)
	return alias, true
}

func inboxProjectionCandidate(msg domain.ArchivedMailboxMessage, latest *domain.LatestMessage) bool {
	return latest != nil && latest.AliasID == msg.AliasID && latest.MessageID == msg.MessageID &&
		latest.InternalDate.Equal(msg.InternalDate) && !latest.BodyTruncated &&
		(latest.TextBody != "" || latest.HTMLBody != "") && len(latest.TextBody)+len(latest.HTMLBody) <= inboxPreviewBodyBudget
}

func (s *Server) previewFromArchivedMessageContext(ctx context.Context, rootAddress string, msg domain.ArchivedMailboxMessage, latestFallback *domain.LatestMessage, allowRemoteImages bool) (inboxMessageDTO, error) {
	cacheKey := emlPreviewCacheKey{
		MessageID:         msg.ID,
		AliasID:           msg.AliasID,
		ContentSHA256:     msg.ContentSHA256,
		ContentBytes:      msg.ContentBytes,
		ContentPath:       msg.ContentPath,
		AllowRemoteImages: allowRemoteImages,
	}
	if cache := s.previewCache(); cache != nil && cacheKey.ContentSHA256 != "" {
		if cached, ok := cache.Get(cacheKey); ok {
			otp := msg.OTP
			if !domain.IsSixDigitOTP(otp) {
				otp = cached.ExtractedOTP
			}
			plusTags := mail.ExtractPlusTags(rootAddress, cached.To, cached.CC)
			if plusTags == nil {
				plusTags = []string{}
			}
			return inboxMessageDTO{
				ID:                  msg.ID,
				MailboxUID:          msg.MailboxUID,
				MessageID:           cached.MessageID,
				inReplyTo:           cached.InReplyTo,
				Subject:             cached.Subject,
				From:                cached.From,
				To:                  cached.To,
				CC:                  cached.CC,
				SentAt:              cached.SentAt,
				ReceivedAt:          adminAPITime(msg.InternalDate),
				receivedAt:          msg.InternalDate,
				OTP:                 otp,
				Snippet:             cached.Snippet,
				TextBody:            cached.TextBody,
				SafeHTML:            cached.SafeHTML,
				HasHTML:             cached.HasHTML,
				RemoteImagesBlocked: cached.RemoteImagesBlocked,
				ContentState:        cached.ContentState,
				ContentBytes:        msg.ContentBytes,
				BodyTruncated:       cached.BodyTruncated,
				Attachments:         cached.Attachments,
				PlusTags:            plusTags,
			}, nil
		}
	}

	from := nonNilAddresses(msg.From)
	to := nonNilAddresses(msg.To)
	cc := nonNilAddresses(msg.CC)
	attachments := []domain.Attachment{}
	subject := msg.Subject
	messageID := msg.MessageID
	inReplyTo := ""
	sentAt := adminAPIOptionalTime(msg.HeaderDate)
	otp := msg.OTP
	var textBody, rawHTML string
	bodyTruncated := false
	contentState := msg.ContentState
	var projection *domain.LatestMessage
	var latestReadError error
	// Alias-local UIDs cannot identify the source message. Confirm the full
	// source tuple in SQL, but only for a likely hit or a missing MIME body.
	loadProjection := func() {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		latest, err := s.store.GetInboxSearchLatestMessage(readCtx, msg.ID, msg.AliasID)
		if err == nil {
			projection = &latest
		} else if !errors.Is(err, store.ErrNotFound) {
			latestReadError = err
		}
	}
	checked := inboxProjectionCandidate(msg, latestFallback)
	if checked {
		loadProjection()
	}
	parsedContent := false
	if file, err := s.store.OpenArchivedContentForPreview(msg); err == nil {
		if inboxProjectionCandidate(msg, projection) {
			// In-Reply-To is the only thread field missing from the projection.
			if header, err := stdmail.ReadMessage(io.LimitReader(file, 64<<10)); err == nil {
				if reply := header.Header.Get("In-Reply-To"); len(reply) <= 2<<10 {
					inReplyTo = strings.TrimSpace(reply)
				}
			}
			_ = file.Close()
		} else {
			parsed, parseErr := mail.ParseMIMEPreview(file, msg.ContentBytes, inboxPreviewBodyBudget)
			_ = file.Close()
			if parseErr == nil {
				parsedContent = true
				inReplyTo = parsed.InReplyTo
				if len(parsed.From) > 0 {
					from = parsed.From
				}
				if len(parsed.To) > 0 {
					to = parsed.To
				}
				if len(parsed.CC) > 0 {
					cc = parsed.CC
				}
				if parsed.Subject != "" {
					subject = parsed.Subject
				}
				if parsed.MessageID != "" {
					messageID = parsed.MessageID
				}
				if parsed.HeaderDate != nil {
					sentAt = adminAPIOptionalTime(parsed.HeaderDate)
				}
				if otp == "" && domain.IsSixDigitOTP(parsed.ExtractedOTP) {
					otp = parsed.ExtractedOTP
				}
				textBody = parsed.TextBody
				rawHTML = parsed.HTMLBody
				bodyTruncated = parsed.BodyTruncated
				if parsed.Attachments != nil {
					attachments = parsed.Attachments
				}
			}
		}
	}
	if parsedContent {
		latestReadError = nil
	} else if !checked {
		loadProjection()
	}
	if !parsedContent && projection != nil {
		textBody, rawHTML = projection.TextBody, projection.HTMLBody
		if len(projection.Attachments) > 0 {
			attachments = projection.Attachments
		}
		if textBody != "" || rawHTML != "" {
			contentState = "available"
		}
		bodyTruncated = projection.BodyTruncated
	}

	if !domain.IsSixDigitOTP(otp) {
		otp = mail.ExtractOTP(subject, textBody, rawHTML)
	}
	sanitized := sanitizeEmailHTML(rawHTML, allowRemoteImages)
	if textBody == "" && rawHTML != "" {
		textBody = strings.TrimSpace(plainTextFromHTML(rawHTML))
	}
	snippet := makeMailSnippet(textBody)
	if parsedContent && cacheKey.ContentSHA256 != "" {
		if cache := s.previewCache(); cache != nil {
			cache.Put(cacheKey, emlPreviewCachedValue{
				MessageID:           messageID,
				InReplyTo:           inReplyTo,
				Subject:             subject,
				From:                from,
				To:                  to,
				CC:                  cc,
				SentAt:              sentAt,
				ExtractedOTP:        otp,
				TextBody:            textBody,
				SafeHTML:            sanitized.HTML,
				HasHTML:             sanitized.HTML != "",
				RemoteImagesBlocked: sanitized.RemoteImagesBlocked,
				Snippet:             snippet,
				ContentState:        contentState,
				BodyTruncated:       bodyTruncated,
				Attachments:         attachments,
			})
		}
	}
	plusTags := mail.ExtractPlusTags(rootAddress, to, cc)
	if plusTags == nil {
		plusTags = []string{}
	}

	return inboxMessageDTO{
		ID:                  msg.ID,
		MailboxUID:          msg.MailboxUID,
		MessageID:           messageID,
		inReplyTo:           inReplyTo,
		Subject:             subject,
		From:                from,
		To:                  to,
		CC:                  cc,
		SentAt:              sentAt,
		ReceivedAt:          adminAPITime(msg.InternalDate),
		receivedAt:          msg.InternalDate,
		OTP:                 otp,
		Snippet:             snippet,
		TextBody:            textBody,
		SafeHTML:            sanitized.HTML,
		HasHTML:             sanitized.HTML != "",
		RemoteImagesBlocked: sanitized.RemoteImagesBlocked,
		ContentState:        contentState,
		ContentBytes:        msg.ContentBytes,
		BodyTruncated:       bodyTruncated,
		Attachments:         attachments,
		PlusTags:            plusTags,
	}, latestReadError
}

func (s *Server) previewFromLegacyLatestMessage(
	rootAddress string,
	latest domain.LatestMessage,
	allowRemoteImages bool,
) inboxMessageDTO {
	sanitized := sanitizeEmailHTML(latest.HTMLBody, allowRemoteImages)
	textBody := latest.TextBody
	if textBody == "" && latest.HTMLBody != "" {
		textBody = strings.TrimSpace(plainTextFromHTML(latest.HTMLBody))
	}
	otp := mail.ExtractOTP(latest.Subject, textBody, latest.HTMLBody)
	to := nonNilAddresses(latest.To)
	cc := nonNilAddresses(latest.CC)
	plusTags := mail.ExtractPlusTags(rootAddress, to, cc)
	if plusTags == nil {
		plusTags = []string{}
	}
	attachments := latest.Attachments
	if attachments == nil {
		attachments = []domain.Attachment{}
	}
	return inboxMessageDTO{
		ID:                  int64(latest.UID),
		MailboxUID:          latest.UID,
		MessageID:           latest.MessageID,
		Subject:             latest.Subject,
		From:                nonNilAddresses(latest.From),
		To:                  to,
		CC:                  cc,
		SentAt:              adminAPIOptionalTime(latest.HeaderDate),
		ReceivedAt:          adminAPITime(latest.InternalDate),
		receivedAt:          latest.InternalDate,
		OTP:                 otp,
		Snippet:             makeMailSnippet(textBody),
		TextBody:            textBody,
		SafeHTML:            sanitized.HTML,
		HasHTML:             sanitized.HTML != "",
		RemoteImagesBlocked: sanitized.RemoteImagesBlocked,
		ContentState:        "available",
		ContentBytes:        int64(len(latest.TextBody) + len(latest.HTMLBody)),
		Attachments:         attachments,
		PlusTags:            plusTags,
	}
}

func makeMailSnippet(text string) string {
	normalized := strings.TrimSpace(singleLinePlainText(text))
	if normalized == "" {
		return ""
	}
	runes := []rune(normalized)
	if len(runes) <= inboxSnippetMaxRunes {
		return normalized
	}
	return string(runes[:inboxSnippetMaxRunes]) + "…"
}

func nonNilAddresses(list []domain.MailAddress) []domain.MailAddress {
	if list == nil {
		return []domain.MailAddress{}
	}
	return list
}

func sliceContainsFold(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

func parseTruthyParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
