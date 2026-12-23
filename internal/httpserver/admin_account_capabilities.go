package httpserver

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var validAccountCapabilities = map[string]struct{}{
	"device_aps":    {},
	"gsa_native":    {},
	"family":        {},
	"store":         {},
	"icloud_plus":   {},
	"account_web":   {},
	"icloud_web":    {},
	"mail_receiver": {},
}

var validAccountCapabilityStates = map[string]struct{}{
	"":               {},
	"all":            {},
	"broken":         {},
	"recovering":     {},
	"ready":          {},
	"standby":        {},
	"not_configured": {},
}

type adminAPIAccountCapabilityDTO struct {
	Capability       string  `json:"capability"`
	Status           string  `json:"status"`
	Bucket           string  `json:"bucket"`
	LastErrorCode    string  `json:"last_error_code,omitempty"`
	LastErrorMessage string  `json:"last_error_message,omitempty"`
	LastSuccessAt    *string `json:"last_success_at,omitempty"`
}

func parseAccountCapabilityQuery(c *gin.Context) (capability, state string, apsExpiring bool, errMsg string) {
	if vals, present := c.GetQueryArray("capability"); present {
		if len(vals) != 1 {
			return "", "", false, "capability 参数格式无效"
		}
		capability = strings.ToLower(strings.TrimSpace(vals[0]))
		if capability != "" {
			if _, ok := validAccountCapabilities[capability]; !ok {
				return "", "", false, "capability 必须为有效的协议能力标识"
			}
		}
	}
	if vals, present := c.GetQueryArray("capability_state"); present {
		if len(vals) != 1 {
			return "", "", false, "capability_state 参数格式无效"
		}
		state = strings.ToLower(strings.TrimSpace(vals[0]))
		if _, ok := validAccountCapabilityStates[state]; !ok {
			return "", "", false, "capability_state 必须为 broken、recovering、ready、standby、not_configured 或 all"
		}
	}
	if vals, present := c.GetQueryArray("aps_expiring"); present {
		if len(vals) != 1 {
			return "", "", false, "aps_expiring 参数格式无效"
		}
		switch strings.ToLower(strings.TrimSpace(vals[0])) {
		case "", "0", "false":
			apsExpiring = false
		case "1", "true":
			apsExpiring = true
		default:
			return "", "", false, "aps_expiring 必须为 1、0、true 或 false"
		}
	}
	return capability, state, apsExpiring, ""
}

func capabilityStateBucket(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ready":
		return "ready"
	case "standby":
		return "standby"
	case "refreshing", "backoff":
		return "recovering"
	case "action_required", "revoked":
		return "broken"
	default:
		return "not_configured"
	}
}

func matchesCapabilityStateFilter(bucket, filter string) bool {
	if filter == "" || filter == "all" {
		return true
	}
	return bucket == filter
}

func buildAccountCapabilityFocusDTO(capability string, session store.CapabilitySession, present bool) *adminAPIAccountCapabilityDTO {
	status := "not_configured"
	if present && strings.TrimSpace(session.Status) != "" {
		status = strings.TrimSpace(session.Status)
	}
	dto := &adminAPIAccountCapabilityDTO{
		Capability:       capability,
		Status:           status,
		Bucket:           capabilityStateBucket(status),
		LastErrorCode:    strings.TrimSpace(session.LastErrorCode),
		LastErrorMessage: strings.TrimSpace(session.LastErrorMessage),
	}
	if !session.LastSuccessAt.IsZero() {
		formatted := session.LastSuccessAt.UTC().Format(time.RFC3339)
		dto.LastSuccessAt = &formatted
	}
	if dto.LastErrorMessage == "" && dto.Bucket == "broken" {
		switch dto.LastErrorCode {
		case "ACCOUNT_WEB_SESSION_REQUIRED":
			dto.LastErrorMessage = "Apple Account 网页会话需重新连接或验证"
		case "ICLOUD_WEB_SESSION_REQUIRED":
			dto.LastErrorMessage = "iCloud 网页会话需连接（或该主号尚未开通 iCloud+ 隐藏邮箱）"
		case "STORE_SESSION_EXPIRED", "STORE_LOGIN_FAILED":
			dto.LastErrorMessage = "App Store 订阅会话已过期，可按需一键重连"
		default:
			dto.LastErrorMessage = "该协议通道需介入恢复"
		}
	}
	return dto
}

const capReconcileWatermarkTTL = time.Minute

type capReconcileWatermark struct {
	latestSourceNs int64
	expiresAt      time.Time
}

func (s *Server) reconcileStaleCapabilities(ctx context.Context) {
	if s == nil || s.store == nil || s.familyService == nil {
		return
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	if !s.capReconcileMu.TryLock() {
		return
	}
	defer s.capReconcileMu.Unlock()
	if now.Before(s.capReconcileNext) {
		return
	}
	s.capReconcileNext = now.Add(30 * time.Second)
	candidates, err := s.store.ListStaleCapabilityAccountIDs(ctx, now)
	if err != nil || len(candidates) == 0 {
		return
	}
	for _, candidate := range candidates {
		if prev, ok := s.capReconcileWatermarks.Load(candidate.AccountID); ok {
			if watermark, valid := prev.(capReconcileWatermark); valid &&
				watermark.latestSourceNs >= candidate.LatestSourceNs &&
				now.Before(watermark.expiresAt) {
				continue
			}
		}
		if _, err := s.familyService.GetAccountReadiness(ctx, candidate.AccountID); err == nil {
			s.capReconcileWatermarks.Store(candidate.AccountID, capReconcileWatermark{
				latestSourceNs: candidate.LatestSourceNs,
				expiresAt:      now.Add(capReconcileWatermarkTTL),
			})
		}
	}
}

func accountSupportsCapabilities(a domain.Account) bool {
	return effectiveMailboxType(a.MailboxType) != domain.MailboxTypeCustom
}

func (s *Server) invalidateCapabilityReconcile(accountID int64) {
	if s == nil {
		return
	}
	if accountID > 0 {
		s.capReconcileWatermarks.Delete(accountID)
	} else {
		s.capReconcileWatermarks.Range(func(key, _ any) bool {
			s.capReconcileWatermarks.Delete(key)
			return true
		})
	}
	s.capReconcileMu.Lock()
	s.capReconcileNext = time.Time{}
	s.capReconcileMu.Unlock()
}

func (s *Server) invalidateAccountRealtimeCaches(ctx context.Context, accountID int64) {
	if s == nil {
		return
	}
	s.invalidateCapabilityReconcile(accountID)
	s.challengeCounts.last.Store(nil)
	s.publicStatusMu.Lock()
	s.publicStatusUntil = time.Time{}
	s.publicStatusMu.Unlock()
	if accountID > 0 && s.familyService != nil {
		readyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_, _ = s.familyService.GetAccountReadiness(readyCtx, accountID)
		cancel()
	}
}

func (s *Server) invalidateAuditRealtimeCaches(c *gin.Context, ctx context.Context, action, resourceType, resourceID string) {
	if s == nil {
		return
	}
	switch action {
	case "login", "logout", "change_password", "resource_authorization", "reveal_credentials", "alias_auto_create_keys_read":
		return
	}
	var accountID int64
	switch strings.TrimSpace(resourceType) {
	case "account", "device", "family", "session":
		if parsed, err := strconv.ParseInt(strings.TrimSpace(resourceID), 10, 64); err == nil && parsed > 0 {
			accountID = parsed
		}
	}
	if accountID <= 0 && c != nil {
		for _, paramName := range []string{"id", "account_id"} {
			if raw := strings.TrimSpace(c.Param(paramName)); raw != "" {
				if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
					if resourceType == "account" || resourceType == "device" || resourceType == "family" || resourceType == "challenge" || resourceType == "session" || strings.Contains(c.FullPath(), "/accounts/:id") {
						accountID = parsed
						break
					}
				}
			}
		}
	}
	s.invalidateAccountRealtimeCaches(ctx, accountID)
}
