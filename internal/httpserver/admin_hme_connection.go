package httpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

type hmeConnectionService interface {
	GetHMEConnection(context.Context, int64) (domain.HMEConnectionInfo, error)
	RequestHMEConnection(context.Context, int64, int64, domain.HMEConnectionIntent) (domain.HMEConnectionInfo, error)
}

func (s *Server) adminAPIGetHMEConnection(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}
	service, ok := s.hmeSyncSnapshot().(hmeConnectionService)
	if !ok {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "HME_CONNECTION_UNAVAILABLE", "HME 连接服务尚未就绪")
		return
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if s.familyService != nil && grants.allows(accountID, adminPermissionApproveSignin) {
		if localStatus, lErr := s.familyService.GetLocalDeviceStatus(c.Request.Context(), accountID); lErr == nil && localStatus.NativeSessionStatus == "authenticated" {
			if !localStatus.OnboardingCompleted {
				_, _ = s.familyService.MigrateLegacyTrustedDevice(c.Request.Context(), accountID)
			}
			_, _ = s.familyService.PromotePendingAutoLogin(c.Request.Context(), accountID)
		}
	}
	info, err := service.GetHMEConnection(c.Request.Context(), accountID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, info)
}

func (s *Server) adminAPIRequestHMEConnection(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}
	var input struct {
		Intent domain.HMEConnectionIntent `json:"intent"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if !domain.ValidHMEConnectionIntent(input.Intent) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "intent 应为 connect、sync、create、manage 或 webmail")
		return
	}
	service, ok := s.hmeSyncSnapshot().(hmeConnectionService)
	if !ok {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "HME_CONNECTION_UNAVAILABLE", "HME 连接服务尚未就绪")
		return
	}
	ctx, ok := s.adminHMEReconnectContext(c, accountID)
	if !ok {
		return
	}
	admin := mustSession(c)
	info, err := service.RequestHMEConnection(ctx, admin.AdminID, accountID, input.Intent)
	status, code, message := http.StatusAccepted, "", ""
	switch {
	case err == nil && info.Satisfies(input.Intent):
		status = http.StatusOK
	case err == nil:
	case errors.Is(err, hmesync.ErrHMEConnectionActionRequired):
		status, code, message = http.StatusConflict, "HME_CONNECTION_ACTION_REQUIRED", "HME 连接需要处理登录提示"
		if info.RequiredAction != nil {
			message = info.RequiredAction.Message
		}
	case errors.Is(err, hmesync.ErrHMEConnectionRetryWait):
		status, code, message = http.StatusTooManyRequests, "HME_CONNECTION_RETRY_WAIT", "本地自动连接冷却中，将在稍后自动重试"
		retry := int64(0)
		if info.NextRetryAt != nil {
			retry = retryAfterSecondsFromDuration(info.NextRetryAt.Sub(s.currentTime()))
		}
		if retry == 0 {
			retry = retryAfterSecondsFromDuration(retryAfterDuration(err, s.currentTime()))
		}
		if retry < 1 {
			retry = 1
		}
		writeRetryAfterSecondsHeader(c, retry)
	case errors.Is(err, hmesync.ErrHMEConnectionIntentInvalid):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "HME 连接用途无效")
		return
	case errors.Is(err, hmesync.ErrAccountChanged):
		status, code, message = http.StatusConflict, hmesync.CodeAccountChanged, "账户连接状态已更新，请刷新后重新连接"
	case errors.Is(err, context.Canceled) || c.Request.Context().Err() != nil:
		return
	default:
		if !errors.Is(err, store.ErrNotFound) {
			if apiErr := s.classifyAdminAPIAppleError(err); apiErr.Status != http.StatusInternalServerError {
				var accountAction any
				if apiErr.AccountActionDiagnostics != nil {
					accountAction = apiErr.AccountActionDiagnostics
				}
				s.audit(c, &admin.AdminID, admin.Username, "hme_connection", "account", strconv.FormatInt(accountID, 10), "failed", apiErr.Code)
				writeMappedAppleError(c, apiErr.Status, apiErr.Code, apiErr.Message, apiErr.Details, apiErr.RetryAfterSeconds, accountAction)
				return
			}
		}
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	s.audit(c, &admin.AdminID, admin.Username, "hme_connection", "account", strconv.FormatInt(accountID, 10), info.State, "intent="+input.Intent)
	if code != "" {
		writeErrorEnvelopeEx(c, status, code, message, errorEnvelopeOptions{Data: info})
		return
	}
	writeAdminAPIData(c, status, info)
}

func (s *Server) adminHMEReconnectContext(c *gin.Context, accountID int64) (context.Context, bool) {
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return nil, false
	}
	ctx := c.Request.Context()
	canApprove := grants.allows(accountID, adminPermissionApproveSignin)
	// Device migration can advance the config revision. Bind the resulting version.
	if s.familyService != nil && canApprove {
		if status, err := s.familyService.GetLocalDeviceStatus(ctx, accountID); err == nil && status.NativeSessionStatus == "authenticated" {
			if !status.OnboardingCompleted {
				_, _ = s.familyService.MigrateLegacyTrustedDevice(ctx, accountID)
			}
			_, _ = s.familyService.PromotePendingAutoLogin(ctx, accountID)
		}
	}
	var (
		config domain.AccountAutoLoginConfig
	)
	if s.store != nil {
		config, err = s.store.GetAccountAutoLoginConfig(ctx, accountID)
	} else {
		err = store.ErrNotFound
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.writeAdminAPIInternalError(c, err)
		return nil, false
	}
	if domain.NormalizeAutoLoginCodeSource(config.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal &&
		(config.Enabled || config.CredentialsCiphertext != "") && !canApprove {
		s.adminAPIDenyResourcePermission(c, accountID, adminPermissionApproveSignin)
		return nil, false
	}
	if !s.adminAPIRequireAutoLoginPermission(c, &config) {
		return nil, false
	}
	return hmesync.WithHMEConfigRevision(ctx, config.Revision, canApprove), true
}
