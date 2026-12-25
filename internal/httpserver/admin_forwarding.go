package httpserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/store"
)

func (s *Server) registerAdminForwarding(group *gin.RouterGroup) {
	group.GET("/accounts/:id/forward-routes", s.adminGetForwardRoutes)
	group.POST("/accounts/:id/reachable-emails/begin", s.adminBeginReachableEmail)
	group.POST("/accounts/:id/reachable-emails/verify", s.adminVerifyReachableEmail)
	group.POST("/accounts/:id/forward-routes/switch", s.adminSwitchForwardRoute)
	group.GET("/inbox/messages", s.adminAPIInboxMessages)
}

func (s *Server) forwardingAccountID(c *gin.Context, permission string) (int64, bool) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
	if !ok || !s.adminAPIRequireAccountPermission(c, id, permission) {
		return 0, false
	}
	return id, true
}

func (s *Server) adminGetForwardRoutes(c *gin.Context) {
	id, ok := s.forwardingAccountID(c, adminPermissionView)
	if !ok {
		return
	}
	result, err := s.familyService.GetForwardingStatus(c.Request.Context(), id)
	if err != nil {
		s.writeForwardingError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminBeginReachableEmail(c *gin.Context) {
	id, ok := s.forwardingAccountID(c, adminPermissionManageAccount)
	if !ok {
		return
	}
	var input struct {
		TargetEmail string `json:"target_email"`
		Password    string `json:"password"`
		ReceiverID  *int64 `json:"receiver_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	if input.ReceiverID != nil && *input.ReceiverID > 0 {
		if !s.adminAPIReceiverOwnerPermission(c, *input.ReceiverID, adminPermissionManageAccount) {
			return
		}
	}
	if ready, err := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), id); err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	} else if (ready || len(password) == 0) && !s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin) {
		return
	}
	s.markExplicitManagementDemand(id)
	result, err := s.familyService.BeginReachableEmail(c.Request.Context(), id, mustSession(c).AdminID, applefamily.ReachableBeginInput{TargetEmail: input.TargetEmail, Password: password, ReceiverID: input.ReceiverID})
	if err != nil {
		s.auditICloudPlus(c, id, "reachable_email_begin", "failed")
		s.writeForwardingError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "reachable_email_begin", result.Status)
	status := http.StatusOK
	if result.Status == "two_factor_required" {
		status = http.StatusAccepted
	}
	writeAdminAPIData(c, status, result)
}

func (s *Server) adminVerifyReachableEmail(c *gin.Context) {
	id, ok := s.forwardingAccountID(c, adminPermissionManageAccount)
	if !ok {
		return
	}
	var input struct {
		RouteID int64  `json:"route_id"`
		Code    string `json:"code"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	defer func() { input.Code = "" }()
	if input.RouteID < 1 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "请选择转发记录")
		return
	}
	s.markExplicitManagementDemand(id)
	result, err := s.familyService.VerifyReachableEmail(c.Request.Context(), id, mustSession(c).AdminID, input.RouteID, input.Code)
	if err != nil {
		s.auditICloudPlus(c, id, "reachable_email_verify", "failed")
		s.writeForwardingError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "reachable_email_verify", "verified")
	writeAdminAPIData(c, http.StatusOK, gin.H{"status": "verified", "route": result})
}

func (s *Server) adminSwitchForwardRoute(c *gin.Context) {
	id, ok := s.forwardingAccountID(c, adminPermissionManageAccount)
	if !ok {
		return
	}
	var input struct {
		RouteID      int64  `json:"route_id"`
		TargetEmail  string `json:"target_email"`
		ReceiverID   *int64 `json:"receiver_id"`
		DrainMinutes int    `json:"drain_minutes"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	adminID := mustSession(c).AdminID
	grantRepo := s.adminForwardingGrantRepository(c)
	if input.ReceiverID != nil && *input.ReceiverID > 0 {
		if err := s.checkForwardReceiverPermission(c.Request.Context(), grantRepo, adminID, *input.ReceiverID, adminPermissionManageAccount); err != nil {
			s.auditICloudPlus(c, id, "forward_route_switch", "failed")
			s.writeForwardingError(c, err)
			return
		}
	}
	result, err := s.familyService.SwitchForwardRoute(c.Request.Context(), id, applefamily.ForwardSwitchInput{
		RouteID:      input.RouteID,
		TargetEmail:  input.TargetEmail,
		ReceiverID:   input.ReceiverID,
		DrainMinutes: input.DrainMinutes,
		AuthorizeReceiver: func(ctx context.Context, currentAccountReceiverID *int64, targetReceiverID *int64) error {
			snapshot, err := loadAdminGrantSnapshot(ctx, grantRepo, adminID)
			if err != nil {
				return err
			}
			sameReceiver := currentAccountReceiverID != nil && targetReceiverID != nil && *currentAccountReceiverID == *targetReceiverID
			if currentAccountReceiverID != nil && *currentAccountReceiverID > 0 && !sameReceiver {
				if err := s.checkForwardReceiverSnapshotPermission(ctx, snapshot, *currentAccountReceiverID, adminPermissionManageAccount); err != nil {
					return err
				}
			}
			if targetReceiverID != nil && *targetReceiverID > 0 {
				if err := s.checkForwardReceiverSnapshotPermission(ctx, snapshot, *targetReceiverID, adminPermissionManageAccount); err != nil {
					return err
				}
			}
			return nil
		},
	})
	if err != nil {
		s.auditICloudPlus(c, id, "forward_route_switch", "failed")
		s.writeForwardingError(c, err)
		return
	}
	s.auditICloudPlus(c, id, "forward_route_switch", "active")
	writeAdminAPIData(c, http.StatusOK, gin.H{"status": "active", "route": result})
}

func (s *Server) adminForwardingGrantRepository(c *gin.Context) adminGrantRepository {
	if value, exists := c.Get("admin_grant_repository"); exists {
		if repo, ok := value.(adminGrantRepository); ok && repo != nil {
			return repo
		}
	}
	repo, _ := any(s.store).(adminGrantRepository)
	return repo
}

func (s *Server) checkForwardReceiverPermission(ctx context.Context, grantRepo adminGrantRepository, adminID, receiverID int64, permission string) error {
	snapshot, err := loadAdminGrantSnapshot(ctx, grantRepo, adminID)
	if err != nil {
		return err
	}
	return s.checkForwardReceiverSnapshotPermission(ctx, snapshot, receiverID, permission)
}

func (s *Server) checkForwardReceiverSnapshotPermission(ctx context.Context, snapshot *adminGrantSnapshot, receiverID int64, permission string) error {
	receiver, err := s.adminAPIReceiverStore().GetMailReceiver(ctx, receiverID)
	if err != nil {
		return err
	}
	if receiver.OwnerAccountID == nil && !snapshot.allows(0, permission) {
		return applefamily.ErrForwardReceiverForbidden
	}
	ids, err := s.adminAPIReceiverPermissionIDs(ctx, receiver)
	if err != nil {
		return err
	}
	for _, accountID := range ids {
		if !snapshot.allows(accountID, permission) {
			return applefamily.ErrForwardReceiverForbidden
		}
	}
	return nil
}

func (s *Server) writeForwardingError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, applefamily.ErrForwardReceiverForbidden):
		writeAdminAPIError(c, http.StatusForbidden, "FORBIDDEN", "当前管理员缺少该操作权限")
	case errors.Is(err, applefamily.ErrForwardPasswordRequired):
		writeAdminAPIError(c, http.StatusUnprocessableEntity, "PASSWORD_REQUIRED", "未找到已保存的账号密码，请输入该 Apple 账号登录密码后重试")
	case errors.Is(err, store.ErrNotFound):
		writeAdminAPIError(c, 404, "NOT_FOUND", "转发记录或收件器不存在")
	case errors.Is(err, store.ErrReceiverInUse):
		writeAdminAPIError(c, 409, "RECEIVER_IN_USE", "收件器已有主号使用")
	case errors.Is(err, store.ErrReceiverDisabled):
		writeAdminAPIError(c, 409, "RECEIVER_DISABLED", "请先启用收件器")
	case errors.Is(err, applefamily.ErrForwardTarget), errors.Is(err, store.ErrForwardRouteState):
		writeAdminAPIError(c, 409, "FORWARD_TARGET_NOT_READY", "请先完成目标邮箱验证并选择可用收件器")
	case errors.Is(err, applefamily.ErrForwardUnconfirmed):
		s.logAdminUpstreamError(c, "forwarding", 502, "FORWARD_SWITCH_UNCONFIRMED", err)
		writeAdminAPIError(c, 502, "FORWARD_SWITCH_UNCONFIRMED", "Apple 尚未确认转发目标，稍后可重新读取")
	case errors.Is(err, applefamily.ErrChallengeExpired):
		writeAdminAPIError(c, 410, "APPLE_CHALLENGE_EXPIRED", "验证会话已过期，请重新发起")
	case errors.Is(err, apple.ErrTwoFactorCode):
		writeAdminAPIError(c, 422, "INVALID_VERIFICATION_CODE", "邮箱验证码无效，请核对后重试")
	case errors.Is(err, applefamily.ErrAuthRequired), errors.Is(err, applefamily.ErrAccountUnavailable):
		s.adminFamilyRefreshError(c, err)
	default:
		apiErr := s.classifyAdminAPIAppleError(err)
		if apiErr.Status == http.StatusTooManyRequests {
			if s.writeRetryAfterHeader(c, err) == 0 && apiErr.RetryAfterSeconds > 0 {
				writeRetryAfterSecondsHeader(c, apiErr.RetryAfterSeconds)
			}
		}
		s.logAdminUpstreamError(c, "forwarding", apiErr.Status, apiErr.Code, err)
		writeAdminAPIError(c, apiErr.Status, apiErr.Code, apiErr.Message)
	}
}
