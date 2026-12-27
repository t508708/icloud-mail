package httpserver

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

const (
	recentMailWindow           = time.Hour
	minDegradedFreshnessWindow = 5 * time.Minute
)

type recentMailResponse struct {
	Data recentMailData `json:"data"`
}

type recentMailData struct {
	Address string `json:"address"`
	Subject string `json:"subject"`
	Snippet string `json:"snippet"`
	SentAt  string `json:"sent_at"`
}

// effectiveLastSyncedAt reconciles alias freshness with W1-A empty-sync
// advancement: account.LastSyncedAt may advance alias freshness ONLY when the
// account completed a full catch-up (status == ok); pending pagination backlog
// must never advance freshness.
func effectiveLastSyncedAt(binding domain.MailboxBinding) *time.Time {
	effective := binding.Alias.LastSyncedAt
	if binding.Account.LastSyncStatus == domain.SyncStatusOK && binding.Account.LastSyncedAt != nil {
		if effective == nil || binding.Account.LastSyncedAt.After(*effective) {
			effective = binding.Account.LastSyncedAt
		}
	}
	return effective
}

func aliasSnapshotFreshlySynced(binding domain.MailboxBinding) bool {
	if binding.Account.LastSyncStatus == domain.SyncStatusError || binding.Alias.LastSyncStatus == domain.SyncStatusError {
		return false
	}
	if binding.Alias.LastSyncStatus == domain.SyncStatusOK {
		return true
	}
	return binding.Account.LastSyncStatus == domain.SyncStatusOK && binding.Account.LastSyncedAt != nil
}

// availableMailboxSnapshot preserves the v1 freshness contract while using
// the durable legacy latest_messages row loaded after the demand refresh.
func (s *Server) availableMailboxSnapshot(c *gin.Context, allowDegraded bool) (domain.MailboxBinding, time.Time, bool) {
	initialBinding := mustBinding(c)
	binding := initialBinding
	var syncErr error
	if !publicSilentRateLimited(c) {
		var handled bool
		binding, syncErr, handled = s.refreshDemandMailboxForSnapshot(c, initialBinding)
		if handled {
			return domain.MailboxBinding{}, time.Time{}, false
		}
	} else if binding.Account.ReceiveMode == domain.ReceiveModeNone {
		s.writeAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
		return domain.MailboxBinding{}, time.Time{}, false
	}
	binding.Message = nil
	message, err := s.legacyStore().GetLatestMessage(c.Request.Context(), binding.Alias.ID)
	if err == nil {
		binding.Message = &message
	} else if !errors.Is(err, store.ErrNotFound) {
		s.logger.Error("读取最新邮件失败", "alias_id", binding.Alias.ID, "error", err, "request_id", requestID(c))
		s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "数据库暂不可用")
		return domain.MailboxBinding{}, time.Time{}, false
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	if err := s.legacyStore().TouchAliasAccess(c.Request.Context(), binding.Alias.ID, now); err != nil {
		s.logger.Warn("更新 API 最近访问时间失败", "alias_id", binding.Alias.ID, "error", err, "request_id", requestID(c))
	}
	staleAfter := 3 * s.cfg.PollInterval
	minimumFreshness := s.cfg.SyncTimeout + 2*s.cfg.PollInterval
	if minimumFreshness > staleAfter {
		staleAfter = minimumFreshness
	}
	if syncErr != nil {
		degradedWindow := max(staleAfter, minDegradedFreshnessWindow)
		var degradedSyncedAt *time.Time
		if aliasSnapshotFreshlySynced(binding) {
			degradedSyncedAt = effectiveLastSyncedAt(binding)
		} else if aliasSnapshotFreshlySynced(initialBinding) {
			degradedSyncedAt = effectiveLastSyncedAt(initialBinding)
		}
		authFailed := domain.IsIMAPAuthenticationFailure(syncErr.Error()) ||
			domain.IsIMAPAuthenticationFailure(binding.Account.LastSyncError) ||
			domain.IsIMAPAuthenticationFailure(binding.Alias.LastSyncError)
		if allowDegraded &&
			binding.Message != nil &&
			degradedSyncedAt != nil &&
			!degradedSyncedAt.After(now) &&
			now.Sub(*degradedSyncedAt) <= degradedWindow &&
			!authFailed {
			c.Header("X-Mail-Sync-Degraded", "true")
			return binding, now, true
		}
		c.Header("Retry-After", "2")
		s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "本次按需取件尚未完成，请稍后刷新取件地址")
		return domain.MailboxBinding{}, time.Time{}, false
	}
	syncedAt := effectiveLastSyncedAt(binding)
	watchHealthy := s.mailboxWatchHealthy != nil && s.mailboxWatchHealthy(binding.Account.ID)
	if !aliasSnapshotFreshlySynced(binding) || syncedAt == nil ||
		syncedAt.After(now) || (!publicSilentRateLimited(c) && !watchHealthy && now.Sub(*syncedAt) > staleAfter) {
		s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "邮箱同步暂不可用")
		return domain.MailboxBinding{}, time.Time{}, false
	}
	return binding, now, true
}

func (s *Server) latestMail(c *gin.Context) {
	initial := mustBinding(c)
	release, ok := s.beginMailboxPickup(c, initial.Account.ID, initial.Alias.ID)
	if !ok {
		return
	}
	defer release()
	binding, now, ok := s.availableMailboxSnapshot(c, true)
	if !ok {
		return
	}
	if binding.Message == nil {
		s.writeAPIError(c, http.StatusNotFound, "MAIL_NOT_FOUND", "尚未收到邮件")
		return
	}
	message := binding.Message
	s.legacyStore().RecordMailJourneyLatestPicked(binding.Alias.ID, *message, now)
	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"alias": binding.Alias.Address,
			"message": gin.H{
				"id":              fmt.Sprintf("%d-%d", message.UIDValidity, message.UID),
				"message_id":      message.MessageID,
				"received_at":     message.InternalDate.UTC().Format(time.RFC3339),
				"sent_at":         formatRFC3339(message.HeaderDate),
				"from":            message.From,
				"to":              message.To,
				"cc":              message.CC,
				"subject":         message.Subject,
				"text":            message.TextBody,
				"html":            message.HTMLBody,
				"attachments":     message.Attachments,
				"has_attachments": len(message.Attachments) > 0,
				"body_truncated":  message.BodyTruncated,
			},
			"synced_at": message.SyncedAt.UTC().Format(time.RFC3339),
			"stale":     false,
		},
	})
}

func (s *Server) recentMail(c *gin.Context) {
	initial := mustBinding(c)
	release, ok := s.beginMailboxPickup(c, initial.Account.ID, initial.Alias.ID)
	if !ok {
		return
	}
	defer release()
	binding, now, ok := s.availableMailboxSnapshot(c, false)
	if !ok {
		return
	}
	message := binding.Message
	if message == nil || message.InternalDate.IsZero() ||
		message.InternalDate.Before(now.Add(-recentMailWindow)) || message.InternalDate.After(now) {
		s.writeAPIError(c, http.StatusNotFound, "MAIL_NOT_FOUND", "最近一小时内没有邮件")
		return
	}
	content := message.TextBody
	if strings.TrimSpace(content) == "" {
		content = plainTextFromHTML(message.HTMLBody)
	} else {
		content = singleLinePlainText(content)
	}
	location := s.cfg.Timezone
	if location == nil {
		location = time.Local
	}
	sentAt := message.InternalDate
	if message.HeaderDate != nil && !message.HeaderDate.IsZero() {
		sentAt = *message.HeaderDate
	}
	lastSyncedAt := time.Time{}
	if syncedAt := effectiveLastSyncedAt(binding); syncedAt != nil {
		lastSyncedAt = *syncedAt
	} else if binding.Alias.LastSyncedAt != nil {
		lastSyncedAt = *binding.Alias.LastSyncedAt
	}
	if _, ok := s.acquireCredentialPublication(c, false); !ok {
		return
	}
	consumed, err := s.legacyStore().ConsumeLatestMessage(c.Request.Context(), binding.Alias.ID,
		binding.Alias.APIKeyHash, lastSyncedAt, message.SyncedAt,
		message.UIDValidity, message.UID, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeAPIError(c, http.StatusNotFound, "MAIL_NOT_FOUND", "最近一小时内没有邮件")
			return
		}
		s.logger.Error("消费直达邮件失败", "alias_id", binding.Alias.ID, "error", err, "request_id", requestID(c))
		s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "数据库暂不可用")
		return
	}
	if !consumed {
		s.writeAPIError(c, http.StatusNotFound, "MAIL_NOT_FOUND", "最近一小时内没有邮件")
		return
	}
	if s.seenNotify != nil {
		s.seenNotify()
	}
	s.legacyStore().RecordMailJourneyLatestPicked(binding.Alias.ID, *message, now)
	c.JSON(http.StatusOK, recentMailResponse{Data: recentMailData{
		Address: binding.Alias.Address,
		Subject: message.Subject,
		Snippet: content,
		SentAt:  sentAt.In(location).Format(time.RFC3339),
	}})
}

func formatRFC3339(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339)
}
