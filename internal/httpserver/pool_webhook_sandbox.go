package httpserver

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

func (s *Server) adminWebhookDeliveries(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionView) {
		return
	}
	limit, e1 := strconv.Atoi(c.DefaultQuery("limit", "50"))
	offset, e2 := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if e1 != nil || e2 != nil {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "分页参数无效")
		return
	}
	page, err := s.store.ListWebhookDeliveries(c.Request.Context(), strings.TrimSpace(c.Query("client_id")), c.Query("status"), limit, offset)
	if errors.Is(err, store.ErrPoolInput) {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "分页参数或投递状态无效")
		return
	}
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	writeAdminAPIData(c, 200, page)
}

func (s *Server) adminReplayWebhookDelivery(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionManageAccount) {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "投递编号无效")
		return
	}
	err = s.store.ReplayWebhookDelivery(c.Request.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeAdminAPIError(c, 404, "NOT_FOUND", "投递记录不存在")
		return
	case errors.Is(err, store.ErrWebhookReplayConflict):
		writeAdminAPIError(c, 409, "WEBHOOK_REPLAY_CONFLICT", "仅已结束的失败投递可重放")
		return
	case errors.Is(err, store.ErrPoolClosed):
		writeAdminAPIError(c, 409, "WEBHOOK_REPLAY_BLOCKED", "项目或邮箱访问权限已变更")
		return
	case errors.Is(err, store.ErrPoolQuotaExceeded):
		writeAdminAPIError(c, 429, "WEBHOOK_QUEUE_FULL", "当前投递队列已满")
		return
	case err != nil:
		s.writeAdminAPIInternalError(c, err)
		return
	}
	sess := mustSession(c)
	s.audit(c, &sess.AdminID, sess.Username, "webhook.replay", "webhook_delivery", strconv.FormatInt(id, 10), "success", "")
	s.WakeWebhookDispatcher()
	writeAdminAPIData(c, http.StatusAccepted, gin.H{"id": id, "status": "pending"})
}

func (s *Server) poolSandboxSimulate(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var input *struct {
		Mode *string `json:"mode"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input == nil {
		s.writeAPIError(c, 400, "INVALID_POOL_REQUEST", "请求体应为 JSON 对象")
		return
	}
	mode := "lease"
	if input.Mode != nil {
		mode = *input.Mode
	}
	if mode != "lease" && mode != "webhook" {
		s.writeAPIError(c, 400, "INVALID_POOL_REQUEST", "mode 应为 lease 或 webhook")
		return
	}
	if mode == "webhook" {
		delivery, err := s.store.EnqueueSandboxWebhook(c.Request.Context(), poolClient(c).ID)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrPoolInput):
				s.writeAPIError(c, 400, "WEBHOOK_NOT_CONFIGURED", "请先启用 Webhook 并保存地址和签名密钥")
			case errors.Is(err, store.ErrPoolQuotaExceeded):
				s.writeAPIError(c, 429, "WEBHOOK_QUEUE_FULL", "待发送演练事件或投递队列已满")
			case errors.Is(err, store.ErrPoolClosed), errors.Is(err, store.ErrPoolClientExpired):
				s.writeAPIError(c, 409, "POOL_CLIENT_INACTIVE", "项目已停用或凭据已到期")
			default:
				s.poolError(c, err)
			}
			return
		}
		s.WakeWebhookDispatcher()
		c.JSON(http.StatusAccepted, gin.H{"data": gin.H{"sandbox": true, "mode": "webhook", "delivery_id": delivery.ID, "event_id": delivery.EventID, "status": "pending"}})
		return
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		s.writeAPIError(c, 503, "POOL_UNAVAILABLE", "演练响应暂不可用")
		return
	}
	id := "sbx_" + hex.EncodeToString(token[:])
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"sandbox": true, "mode": "lease", "lease_id": id, "address": id + "@example.invalid", "otp_code": "849201", "expires_at": time.Now().UTC().Add(5 * time.Minute)}})
}
