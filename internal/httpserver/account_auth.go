package httpserver

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/hmesync"
)

type appleAccountAuthService interface {
	StartAccountAuth(context.Context, int64, int64, string, string, apple.Region) (hmesync.AuthResult, error)
	VerifyAccountAuth(context.Context, int64, int64, string, string) (hmesync.AuthResult, error)
	GetAccountSession(context.Context, int64) (hmesync.SessionInfo, error)
	ClearAccountAuth(context.Context, int64) error
}

func (s *Server) adminAPIAccountAuth(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, id) {
		return
	}
	c.Header("Cache-Control", "no-store")
	admin := mustSession(c)
	var startInput adminAPIAppleAuthRequest
	isStartAuth := c.Request.Method == http.MethodPost && !strings.HasSuffix(c.Request.URL.Path, "/verify")
	if isStartAuth {
		if !decodeAdminAPIJSON(c, &startInput) {
			return
		}
		startInput.AppleID = strings.TrimSpace(startInput.AppleID)
		if startInput.Region == "" {
			startInput.Region = "global"
		}
		if startInput.AppleID == "" || len(startInput.AppleID) > 320 || startInput.Password == "" || len(startInput.Password) > 1024 || startInput.Region != "global" && startInput.Region != "cn" {
			startInput.Password = ""
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "请检查 Apple ID、密码与区域")
			return
		}
		if startInput.UseLocalDeviceCode && !s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin) {
			startInput.Password = ""
			return
		}
	}
	hme := s.hmeSyncSnapshot()
	service, ok := hme.(appleAccountAuthService)
	if !ok {
		startInput.Password = ""
		writeAdminAPIError(c, 503, "APPLE_SERVICE_UNAVAILABLE", "Apple Account 服务暂未就绪")
		return
	}
	var result hmesync.AuthResult
	var err error
	action := "apple_account_auth"
	switch c.Request.Method {
	case http.MethodGet:
		info, readErr := service.GetAccountSession(c.Request.Context(), id)
		if readErr != nil {
			s.adminAPIFinishAppleFailure(c, admin, id, action, classifyAccountAuthError(readErr))
			return
		}
		writeAdminAPIData(c, 200, gin.H{"apple_session": adminAPIAppleSessionFromInfo(info)})
		return
	case http.MethodDelete:
		err = service.ClearAccountAuth(c.Request.Context(), id)
		action = "apple_account_logout"
	default:
		if strings.HasSuffix(c.Request.URL.Path, "/verify") {
			var in adminAPIAppleVerifyRequest
			if !decodeAdminAPIJSON(c, &in) {
				return
			}
			if in.ChallengeID == "" || len(in.ChallengeID) > 256 || !adminAPISixDigitCode(in.Code) {
				writeAdminAPIError(c, 400, "VALIDATION_FAILED", "请填写六位验证码")
				return
			}
			if in.Method != "" && in.Method != "sms" && in.Method != "device" || in.Method == "sms" && in.PhoneID == nil || in.PhoneID != nil && (*in.PhoneID < 0 || *in.PhoneID > 9007199254740991) {
				writeAdminAPIError(c, 400, "VALIDATION_FAILED", "请选择本次登录提供的验证方式和手机号")
				return
			}
			if in.Method != "" {
				selected, ok := hme.(interface {
					VerifyAccountAuthWithMethod(context.Context, int64, int64, string, string, string, int64) (hmesync.AuthResult, error)
				})
				if !ok {
					writeAdminAPIError(c, 503, "APPLE_SERVICE_UNAVAILABLE", "Apple Account 服务暂未就绪")
					return
				}
				phoneID := int64(0)
				if in.PhoneID != nil {
					phoneID = *in.PhoneID
				}
				result, err = selected.VerifyAccountAuthWithMethod(c.Request.Context(), admin.AdminID, id, in.ChallengeID, in.Code, in.Method, phoneID)
			} else {
				result, err = service.VerifyAccountAuth(c.Request.Context(), admin.AdminID, id, in.ChallengeID, in.Code)
			}
			in.Code = ""
			action = "apple_account_verify"
		} else {
			if startInput.UseLocalDeviceCode {
				if withOpts, ok := hme.(interface {
					StartAccountAuthWithOptions(context.Context, int64, int64, string, string, apple.Region, bool) (hmesync.AuthResult, error)
				}); ok {
					result, err = withOpts.StartAccountAuthWithOptions(c.Request.Context(), admin.AdminID, id, startInput.AppleID, startInput.Password, apple.Region(startInput.Region), true)
				} else {
					result, err = service.StartAccountAuth(c.Request.Context(), admin.AdminID, id, startInput.AppleID, startInput.Password, apple.Region(startInput.Region))
				}
			} else {
				result, err = service.StartAccountAuth(c.Request.Context(), admin.AdminID, id, startInput.AppleID, startInput.Password, apple.Region(startInput.Region))
			}
			startInput.Password = ""
		}
	}
	if err != nil {
		s.adminAPIFinishAppleFailure(c, admin, id, action, classifyAccountAuthError(err))
		return
	}
	s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(id, 10), "success", result.Status)
	s.logAppleVerificationChannel(id, result, requestID(c), "apple_account")
	if c.Request.Method == http.MethodDelete {
		c.Status(http.StatusNoContent)
		return
	}
	status, valid := adminAPIAppleAuthHTTPStatus(result)
	if !valid {
		writeAdminAPIError(c, 502, "APPLE_UPSTREAM_ERROR", "Apple Account 登录结果待确认")
		return
	}
	writeAdminAPIData(c, status, adminAPIAppleAuthResult(result))
}

func classifyAccountAuthError(err error) adminAPIAppleError {
	switch hmesync.Code(err) {
	case hmesync.CodeAccountLoginRequired:
		return adminAPIAppleError{Status: 409, Code: hmesync.CodeAccountLoginRequired, Message: "请先登录 Apple Account 新通道"}
	case hmesync.CodeAccountSessionExpired:
		return adminAPIAppleError{Status: 409, Code: hmesync.CodeAccountSessionExpired, Message: "Apple Account 管理会话已过期，请重新登录新通道"}
	default:
		return classifyAdminAPIAppleError(err)
	}
}
