package httpserver

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/store"
	"icloud-api/internal/webhook"
)

type poolClientRateWindow struct {
	limit       int
	windowStart time.Time
	count       int
}

const maxPoolClientRateEntries = 4096

func (s *Server) allowPoolClientRequest(client store.PoolClient) bool {
	rate := client.RequestRate
	if rate <= 0 {
		if s.externalAPILimiter != nil {
			rate = s.externalAPILimiter.limit
		} else {
			rate = 300
		}
	}
	if rate <= 0 {
		return false
	}
	now := s.now()
	s.poolClientRateMu.Lock()
	defer s.poolClientRateMu.Unlock()
	if s.poolClientRates == nil {
		s.poolClientRates = make(map[string]poolClientRateWindow)
	}
	entry, exists := s.poolClientRates[client.ID]
	if !exists && len(s.poolClientRates) >= maxPoolClientRateEntries {
		// Sweep only expired windows; NEVER evict an active window, otherwise an exhausted
		// key could reset its quota by churning >4096 sibling keys within the same minute.
		for k, item := range s.poolClientRates {
			if now.Sub(item.windowStart) >= time.Minute {
				delete(s.poolClientRates, k)
			}
		}
		if len(s.poolClientRates) >= maxPoolClientRateEntries {
			// Capacity saturated by >=4096 distinct active keys in the current 1-minute window; fail closed.
			return false
		}
	}
	if !exists || entry.windowStart.IsZero() || now.Sub(entry.windowStart) >= time.Minute || entry.limit != rate {
		entry = poolClientRateWindow{limit: rate, windowStart: now, count: 0}
	}
	if entry.count >= rate {
		s.poolClientRates[client.ID] = entry
		return false
	}
	entry.count++
	s.poolClientRates[client.ID] = entry
	return true
}

func (s *Server) adminUpdatePoolClientPolicy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageKeys) {
		return
	}
	clientID := strings.TrimSpace(c.Param("clientID"))
	if clientID == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "项目标识不能为空")
		return
	}
	var input struct {
		ExpiresAt          *string `json:"expires_at"`
		RequestRate        int     `json:"request_rate"`
		DailyClaimLimit    int     `json:"daily_claim_limit"`
		ActiveLeaseLimit   int     `json:"active_lease_limit"`
		DailyDeliveryLimit int     `json:"daily_delivery_limit"`
		WebhookEnabled     bool    `json:"webhook_enabled"`
		WebhookURL         string  `json:"webhook_url"`
		WebhookSecret      *string `json:"webhook_secret"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}

	var parsedExpires *time.Time
	if input.ExpiresAt != nil && strings.TrimSpace(*input.ExpiresAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*input.ExpiresAt))
		if err != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "到期时间格式无效，需为 RFC3339 时间")
			return
		}
		utc := t.UTC()
		parsedExpires = &utc
	}

	rawURL := strings.TrimSpace(input.WebhookURL)
	if rawURL != "" {
		if _, err := webhook.ValidateTargetURL(rawURL, s.allowInsecureWebhookTest); err != nil {
			msg := "Webhook 地址必须使用 HTTPS 标准端口（443/8443）且指向公网主机"
			if errors.Is(err, webhook.ErrBlockedWebhookAddress) {
				msg = "Webhook 目标地址被安全策略拦截（禁止内网、环回或元数据地址）"
			}
			writeAdminAPIError(c, http.StatusBadRequest, "WEBHOOK_URL_INVALID", msg)
			return
		}
	} else if input.WebhookEnabled {
		writeAdminAPIError(c, http.StatusBadRequest, "WEBHOOK_URL_REQUIRED", "启用 Webhook 推送时必须填写有效的接收地址")
		return
	}

	var encryptedSecret *string
	if input.WebhookSecret != nil {
		secret := strings.TrimSpace(*input.WebhookSecret)
		*input.WebhookSecret = ""
		if secret != "" {
			if len(secret) < 12 || len(secret) > 256 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "Webhook 签名密钥长度需在 12 到 256 字节之间")
				return
			}
			cipherText, err := s.cipher.EncryptWebhookSecret(clientID, secret)
			if err != nil {
				s.writeAdminAPIInternalError(c, err)
				return
			}
			encryptedSecret = &cipherText
		}
	}

	updated, err := s.store.UpdatePoolClientPolicy(c.Request.Context(), clientID, store.PoolClientPolicyInput{
		ExpiresAt:               parsedExpires,
		RequestRate:             input.RequestRate,
		DailyClaimLimit:         input.DailyClaimLimit,
		ActiveLeaseLimit:        input.ActiveLeaseLimit,
		DailyDeliveryLimit:      input.DailyDeliveryLimit,
		WebhookEnabled:          input.WebhookEnabled,
		WebhookURL:              rawURL,
		WebhookSecretCiphertext: encryptedSecret,
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "项目不存在")
			return
		}
		if errors.Is(err, store.ErrPoolQuotaExceeded) {
			writeAdminAPIError(c, http.StatusTooManyRequests, "WEBHOOK_QUEUE_FULL", "当前待发送测试事件或队列已满，请等待投递完成后重试")
			return
		}
		if errors.Is(err, store.ErrPoolInput) {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请检查配额、速率与 Webhook 参数范围")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	sess := mustSession(c)
	s.audit(c, &sess.AdminID, sess.Username, "pool_client_policy", "pool_client", clientID, "success", "")
	writeAdminAPIData(c, http.StatusOK, updated)
}

func (s *Server) adminTestPoolClientWebhook(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageKeys) {
		return
	}
	clientID := strings.TrimSpace(c.Param("clientID"))
	delivery, err := s.store.EnqueueWebhookTestEvent(c.Request.Context(), clientID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "项目不存在")
			return
		}
		if errors.Is(err, store.ErrPoolClosed) || errors.Is(err, store.ErrPoolClientExpired) {
			writeAdminAPIError(c, http.StatusConflict, "POOL_CLIENT_INACTIVE", "项目已停用或凭证已到期，无法发送测试事件")
			return
		}
		if errors.Is(err, store.ErrPoolQuotaExceeded) {
			writeAdminAPIError(c, http.StatusTooManyRequests, "WEBHOOK_QUEUE_FULL", "当前待发送测试事件或队列已满，请等待投递完成后重试")
			return
		}
		if errors.Is(err, store.ErrPoolInput) {
			writeAdminAPIError(c, http.StatusBadRequest, "WEBHOOK_URL_REQUIRED", "请先保存有效的 Webhook URL 后再发送测试")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	s.WakeWebhookDispatcher()
	writeAdminAPIData(c, http.StatusAccepted, delivery)
}

func (s *Server) adminListPoolClientWebhookDeliveries(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageKeys) {
		return
	}
	clientID := strings.TrimSpace(c.Param("clientID"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	items, err := s.store.ListPoolWebhookDeliveries(c.Request.Context(), clientID, limit)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items})
}

func (s *Server) adminPoolUsageSummary(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAnyAccountPermission(c, 0, adminPermissionView, adminPermissionManageKeys) {
		return
	}
	days, _ := strconv.Atoi(c.DefaultQuery("days", "7"))
	clientID := strings.TrimSpace(c.Query("client_id"))
	payload, err := s.store.GetPoolUsageSummaryWithProjects(c.Request.Context(), clientID, days)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"items":          payload.Items,
		"days":           payload.Days,
		"pool_available": payload.PoolAvailable,
		"projects":       payload.Projects,
	})
}
