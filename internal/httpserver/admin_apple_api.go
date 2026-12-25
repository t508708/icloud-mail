package httpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

// HMESyncService is the Apple web-session and Hide My Email synchronization
// surface used by the admin API.
type HMESyncService interface {
	StartAuth(context.Context, int64, int64, string, string, apple.Region) (hmesync.AuthResult, error)
	VerifyAuth(context.Context, int64, int64, string, string) (hmesync.AuthResult, error)
	GetSession(context.Context, int64) (hmesync.SessionInfo, error)
	ClearAuth(context.Context, int64) error
	SyncAliases(context.Context, int64) (hmesync.SyncResult, error)
	DeleteAlias(context.Context, int64) error
}

type HMESyncKeepAliveService interface {
	KeepAliveAccountSession(context.Context, int64) error
}

// HMEBatchDeletionService is optional so existing embedders that implement
// HMESyncService remain source-compatible. The production HME service
// implements it and reports each item's result independently.
type HMEBatchDeletionService interface {
	DeleteAliases(context.Context, []int64) ([]hmesync.AliasDeletionOutcome, error)
}

type HMENativeAliasManagementService interface {
	HasNativeHME(context.Context, int64) (bool, error)
	PatchAliasMetadata(context.Context, int64, *string, *string) error
	DeactivateAlias(context.Context, int64) error
	ReactivateAlias(context.Context, int64) error
}

type adminAPIAppleAuthRequest struct {
	AppleID            string `json:"apple_id"`
	Password           string `json:"password"`
	Region             string `json:"region"`
	UseLocalDeviceCode bool   `json:"use_local_device_code,omitempty"`
}

type adminAPIAppleVerifyRequest struct {
	ChallengeID string `json:"challenge_id"`
	Code        string `json:"code"`
	Method      string `json:"verification_method,omitempty"`
	PhoneID     *int64 `json:"phone_id,omitempty"`
}

type adminAPIAppleSessionDTO struct {
	Status          string  `json:"status"`
	AppleID         string  `json:"apple_id"`
	Region          string  `json:"region"`
	AuthenticatedAt *string `json:"authenticated_at"`
	ExpiresAt       *string `json:"expires_at"`
	Health          string  `json:"health,omitempty"`
	LastRefreshedAt *string `json:"last_refreshed_at,omitempty"`
	NextRefreshAt   *string `json:"next_refresh_at,omitempty"`
	NextRetryAt     *string `json:"next_retry_at,omitempty"`
	RefreshFailures int     `json:"refresh_failures,omitempty"`
}

type adminAPIAppleAuthResultDTO struct {
	Status       string                       `json:"status"`
	ChallengeID  string                       `json:"challenge_id,omitempty"`
	AppleSession *adminAPIAppleSessionDTO     `json:"apple_session"`
	Verification *hmesync.WebVerificationInfo `json:"verification,omitempty"`
}

type adminAPIAppleSyncSummaryDTO struct {
	DirectorySource       string `json:"directory_source"`
	Total                 int    `json:"total"`
	CreatedCount          int    `json:"created_count"`
	ExistingCount         int    `json:"existing_count"`
	InactiveCount         int    `json:"inactive_count"`
	ImportedDisabledCount int    `json:"imported_disabled_count"`
	ConflictCount         int    `json:"conflict_count"`
	FilteredOutCount      int    `json:"filtered_out_count"`
	DirectoryWarning      string `json:"directory_warning,omitempty"`
	ReviewedCount         int    `json:"reviewed_count"`
	RemovedCount          int    `json:"removed_count"`
}

type adminAPIAppleCreatedAliasDTO struct {
	Alias             adminAPIAliasDTO `json:"alias"`
	APIKey            string           `json:"api_key"`
	MailAPIDirectLink string           `json:"mail_api_direct_link"`
}

type adminAPIAppleSyncResultDTO struct {
	adminAPIAccountDetailDTO
	DirectorySource string                         `json:"directory_source"`
	Summary         adminAPIAppleSyncSummaryDTO    `json:"summary"`
	Created         []adminAPIAppleCreatedAliasDTO `json:"created"`
	DetailStale     bool                           `json:"detail_stale,omitempty"`
}

func (s *Server) adminAPIStartAppleAuth(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}

	var input adminAPIAppleAuthRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	input.AppleID = strings.TrimSpace(input.AppleID)
	input.Region = strings.TrimSpace(input.Region)
	if input.Region == "" {
		input.Region = hmesync.RegionGlobal
	}
	if input.AppleID == "" || len(input.AppleID) > 320 || input.Password == "" || len(input.Password) > 1024 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请填写有效的 Apple ID 和密码")
		return
	}
	if input.Region != hmesync.RegionGlobal && input.Region != hmesync.RegionChina {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "Apple 服务区域无效")
		return
	}

	adminSession := mustSession(c)
	if input.UseLocalDeviceCode && !s.adminAPIRequireAccountPermission(c, accountID, adminPermissionApproveSignin) {
		input.Password = ""
		return
	}
	hme := s.hmeSyncSnapshot()
	if hme == nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_start", adminAPIAppleServiceUnavailable())
		return
	}
	var (
		result hmesync.AuthResult
		err    error
	)
	if input.UseLocalDeviceCode {
		if withOpts, ok := hme.(interface {
			StartAuthWithOptions(context.Context, int64, int64, string, string, apple.Region, bool) (hmesync.AuthResult, error)
		}); ok {
			result, err = withOpts.StartAuthWithOptions(
				c.Request.Context(), adminSession.AdminID, accountID,
				input.AppleID, input.Password, apple.Region(input.Region), true,
			)
		} else {
			result, err = hme.StartAuth(
				c.Request.Context(), adminSession.AdminID, accountID,
				input.AppleID, input.Password, apple.Region(input.Region),
			)
		}
	} else {
		result, err = hme.StartAuth(
			c.Request.Context(), adminSession.AdminID, accountID,
			input.AppleID, input.Password, apple.Region(input.Region),
		)
	}
	input.Password = ""
	if err != nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_start", s.classifyAdminAPIAppleError(err))
		return
	}
	status, valid := adminAPIAppleAuthHTTPStatus(result)
	if !valid {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_start", adminAPIAppleServiceUnavailable())
		return
	}
	s.audit(c, &adminSession.AdminID, adminSession.Username, "apple_auth_start", "account", strconv.FormatInt(accountID, 10), "success", result.Status)
	s.logAppleVerification(accountID, result, requestID(c))
	writeAdminAPIData(c, status, adminAPIAppleAuthResult(result))
}

func (s *Server) adminAPIVerifyAppleAuth(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}

	var input adminAPIAppleVerifyRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	input.ChallengeID = strings.TrimSpace(input.ChallengeID)
	input.Code = strings.TrimSpace(input.Code)
	if input.ChallengeID == "" || len(input.ChallengeID) > 256 || !adminAPISixDigitCode(input.Code) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "验证码请求信息无效")
		return
	}
	if input.Method != "" && input.Method != "sms" && input.Method != "device" || input.Method == "sms" && input.PhoneID == nil || input.PhoneID != nil && (*input.PhoneID < 0 || *input.PhoneID > 9007199254740991) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请选择本次登录提供的验证方式和手机号")
		return
	}

	adminSession := mustSession(c)
	hme := s.hmeSyncSnapshot()
	if hme == nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_verify", adminAPIAppleServiceUnavailable())
		return
	}
	var result hmesync.AuthResult
	var err error
	if input.Method != "" {
		service, ok := hme.(interface {
			VerifyAuthWithMethod(context.Context, int64, int64, string, string, string, int64) (hmesync.AuthResult, error)
		})
		if !ok {
			s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_verify", adminAPIAppleServiceUnavailable())
			return
		}
		phoneID := int64(0)
		if input.PhoneID != nil {
			phoneID = *input.PhoneID
		}
		result, err = service.VerifyAuthWithMethod(c.Request.Context(), adminSession.AdminID, accountID, input.ChallengeID, input.Code, input.Method, phoneID)
	} else {
		result, err = hme.VerifyAuth(c.Request.Context(), adminSession.AdminID, accountID, input.ChallengeID, input.Code)
	}
	input.Code = ""
	if err != nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_verify", s.classifyAdminAPIAppleError(err))
		return
	}
	status, valid := adminAPIAppleAuthHTTPStatus(result)
	if !valid || result.Status != hmesync.StatusAuthenticated {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_auth_verify", adminAPIAppleServiceUnavailable())
		return
	}
	s.audit(c, &adminSession.AdminID, adminSession.Username, "apple_auth_verify", "account", strconv.FormatInt(accountID, 10), "success", result.Status)
	writeAdminAPIData(c, status, adminAPIAppleAuthResult(result))
}

func (s *Server) adminAPIClearAppleAuth(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}
	adminSession := mustSession(c)
	hme := s.hmeSyncSnapshot()
	if hme == nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_session_clear", adminAPIAppleServiceUnavailable())
		return
	}
	if err := hme.ClearAuth(c.Request.Context(), accountID); err != nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "apple_session_clear", s.classifyAdminAPIAppleError(err))
		return
	}
	s.audit(c, &adminSession.AdminID, adminSession.Username, "apple_session_clear", "account", strconv.FormatInt(accountID, 10), "success", "")
	c.Status(http.StatusNoContent)
}

func (s *Server) adminAPISyncAppleAliases(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}
	adminSession := mustSession(c)
	hme := s.hmeSyncSnapshot()
	if hme == nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "sync_hme_aliases", adminAPIAppleServiceUnavailable())
		return
	}
	// Keep the fallback's credential snapshot separate from the final response
	// while preserving request and administrator grant context.
	fallbackPublication := cloneAdminContextForIsolatedPublication(c)
	detail, err := s.adminAPIAccountDetail(c.Request.Context(), accountID, fallbackPublication)
	if err != nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "sync_hme_aliases", s.classifyAdminAPIAppleError(err))
		return
	}
	result, err := hme.SyncAliases(c.Request.Context(), accountID)
	if err != nil {
		s.adminAPIFinishAppleFailure(c, adminSession, accountID, "sync_hme_aliases", s.classifyAdminAPIAppleError(err))
		return
	}
	created, err := s.adminAPIAppleCreatedAliases(result.Created, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	detailStale := false
	finalPublication := cloneAdminContextForIsolatedPublication(c)
	if refreshed, refreshErr := s.adminAPIAccountDetail(c.Request.Context(), accountID, finalPublication); refreshErr == nil {
		detail = refreshed
	} else {
		detailStale = true
		finalPublication = fallbackPublication
		s.logger.Warn("Apple 隐私邮箱同步成功后刷新账户详情失败，使用同步前快照",
			"request_id", requestID(c),
		)
	}
	if v, ok := finalPublication.Get(publicationAliasesKey); ok {
		for _, alias := range v.(map[int64]domain.Alias) {
			s.rememberPublicationAlias(c, alias)
		}
	}
	detail.AppleSession = adminAPIAppleSessionFromInfo(result.Session)
	summary := adminAPIAppleSyncSummary(result.Summary)
	auditDetail := "total=" + strconv.Itoa(summary.Total) +
		" created=" + strconv.Itoa(summary.CreatedCount) +
		" existing=" + strconv.Itoa(summary.ExistingCount) +
		" inactive=" + strconv.Itoa(summary.InactiveCount) +
		" imported_disabled=" + strconv.Itoa(summary.ImportedDisabledCount) +
		" filtered=" + strconv.Itoa(summary.FilteredOutCount)
	s.audit(c, &adminSession.AdminID, adminSession.Username, "sync_hme_aliases", "account", strconv.FormatInt(accountID, 10), "success", auditDetail)
	writeAdminAPIData(c, http.StatusOK, adminAPIAppleSyncResultDTO{
		adminAPIAccountDetailDTO: detail,
		DirectorySource:          result.DirectorySource,
		Summary:                  summary,
		Created:                  created,
		DetailStale:              detailStale,
	})
}

// cloneAdminContextForIsolatedPublication builds a detached gin.Context that
// carries the caller's request and administrator session/grant keys so account
// detail authorization works without leaking credential publication keys back
// onto the outer request.
func cloneAdminContextForIsolatedPublication(c *gin.Context) *gin.Context {
	isolated := &gin.Context{}
	if c == nil {
		return isolated
	}
	isolated.Request = c.Request
	for _, key := range []string{sessionKey, adminGrantSnapshotKey, "admin_grant_repository", requestIDKey} {
		if value, exists := c.Get(key); exists {
			isolated.Set(key, value)
		}
	}
	return isolated
}

func (s *Server) adminAPIAppleAccountExists(c *gin.Context, accountID int64) bool {
	account, err := s.adminLookupAccount(c, accountID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return false
	}
	if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeCustom {
		writeAdminAPIError(c, http.StatusConflict, "CUSTOM_MAILBOX_NO_APPLE", "自定义邮箱主号不支持 Apple 隐私邮箱操作")
		return false
	}
	return true
}

func (s *Server) adminAPIAppleSession(ctx context.Context, accountID int64) (*adminAPIAppleSessionDTO, error) {
	hme := s.hmeSyncSnapshot()
	if hme == nil {
		return nil, nil
	}
	info, err := hme.GetSession(ctx, accountID)
	if err == nil {
		return adminAPIAppleSessionFromInfoAt(info, s.now()), nil
	}
	if errors.Is(err, hmesync.ErrLoginRequired) {
		return &adminAPIAppleSessionDTO{Status: hmesync.StatusLoginRequired}, nil
	}
	if errors.Is(err, hmesync.ErrSessionExpired) {
		return &adminAPIAppleSessionDTO{Status: hmesync.StatusExpired}, nil
	}
	return nil, err
}

func adminAPIAppleSessionFromInfo(info hmesync.SessionInfo) *adminAPIAppleSessionDTO {
	return adminAPIAppleSessionFromInfoAt(info, time.Now())
}

func adminAPIFutureTime(value *time.Time, now time.Time) *string {
	if value == nil || !value.After(now) {
		return nil
	}
	return adminAPIOptionalTime(value)
}

func adminAPIAppleSessionFromInfoAt(info hmesync.SessionInfo, now time.Time) *adminAPIAppleSessionDTO {
	status := info.Status
	if status == "" {
		status = hmesync.StatusLoginRequired
	}
	return &adminAPIAppleSessionDTO{
		Status:          status,
		AppleID:         info.AppleID,
		Region:          info.Region,
		AuthenticatedAt: adminAPIOptionalTime(info.AuthenticatedAt),
		ExpiresAt:       adminAPIOptionalTime(info.ExpiresAt),
		Health:          info.Health,
		LastRefreshedAt: adminAPIOptionalTime(info.LastRefreshedAt),
		NextRefreshAt:   adminAPIFutureTime(info.NextRefreshAt, now),
		NextRetryAt:     adminAPIOptionalTime(info.NextRetryAt),
		RefreshFailures: info.RefreshFailures,
	}
}

func adminAPIAppleAuthResult(result hmesync.AuthResult) adminAPIAppleAuthResultDTO {
	result.Session.Status = result.Status
	return adminAPIAppleAuthResultDTO{
		Status:       result.Status,
		ChallengeID:  result.ChallengeID,
		AppleSession: adminAPIAppleSessionFromInfo(result.Session),
		Verification: result.Verification,
	}
}

func adminAPIAppleAuthHTTPStatus(result hmesync.AuthResult) (int, bool) {
	switch result.Status {
	case hmesync.StatusAuthenticated:
		return http.StatusOK, true
	case hmesync.StatusVerificationRequired:
		return http.StatusAccepted, result.ChallengeID != ""
	default:
		return 0, false
	}
}

func adminAPISixDigitCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for index := range code {
		if code[index] < '0' || code[index] > '9' {
			return false
		}
	}
	return true
}

func adminAPIAppleSyncSummary(summary hmesync.SyncSummary) adminAPIAppleSyncSummaryDTO {
	return adminAPIAppleSyncSummaryDTO{
		DirectorySource:       summary.DirectorySource,
		Total:                 summary.Total,
		CreatedCount:          summary.CreatedCount,
		ExistingCount:         summary.ExistingCount,
		InactiveCount:         summary.InactiveCount,
		ImportedDisabledCount: summary.ImportedDisabledCount,
		ConflictCount:         summary.ConflictCount,
		FilteredOutCount:      summary.FilteredOutCount,
		DirectoryWarning:      summary.DirectoryWarning,
		ReviewedCount:         summary.ReviewedCount,
		RemovedCount:          summary.RemovedCount,
	}
}

func (s *Server) adminAPIAppleCreatedAliases(created []hmesync.CreatedAlias, contexts ...*gin.Context) ([]adminAPIAppleCreatedAliasDTO, error) {
	result := make([]adminAPIAppleCreatedAliasDTO, 0, len(created))
	for _, item := range created {
		alias, err := s.adminAPIAliasFromDomain(item.Alias, contexts...)
		if err != nil {
			return nil, err
		}
		apiKey := strings.TrimSpace(item.APIKey)
		if apiKey == "" {
			apiKey = alias.APIKey
		}
		result = append(result, adminAPIAppleCreatedAliasDTO{
			Alias:             alias,
			APIKey:            apiKey,
			MailAPIDirectLink: alias.DirectLinkPath,
		})
	}
	return result, nil
}

type adminAPIAppleError struct {
	Status                    int
	Code                      string
	Message                   string
	RetryAfterSeconds         int64
	Details                   gin.H
	UpstreamOperation         string
	UpstreamStatus            int
	UpstreamServiceCode       string
	AccountFailureDiagnostics *apple.AccountFailureDiagnostics
	WebSessionDiagnostics     *apple.WebSessionDiagnostics
	AccountActionDiagnostics  *apple.AccountActionDiagnostics
}

func (s *Server) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func retryAfterSecondsFromDuration(delay time.Duration) int64 {
	if delay <= 0 {
		return 0
	}
	seconds := int64((delay + time.Second - 1) / time.Second)
	if seconds < 1 {
		return 1
	}
	return seconds
}

func retryAfterDuration(err error, now time.Time) time.Duration {
	if err == nil {
		return 0
	}
	delay := apple.RetryDelay(err)
	var nativeRetry *applenative.RetryError
	if errors.As(err, &nativeRetry) && nativeRetry != nil && nativeRetry.After > delay {
		delay = nativeRetry.After
	}
	if connDelay := hmesync.ConnectionRetryAfter(err, now); connDelay > delay {
		delay = connDelay
	}
	var budgetErr *store.AppleCreationBudgetError
	if errors.As(err, &budgetErr) && budgetErr != nil {
		if budgetDelay := budgetErr.RetryDelay(); budgetDelay > delay {
			delay = budgetDelay
		}
	}
	return delay
}

func writeRetryAfterSecondsHeader(c *gin.Context, seconds int64) {
	if c != nil && seconds > 0 {
		c.Header("Retry-After", strconv.FormatInt(seconds, 10))
	}
}

func (s *Server) writeRetryAfterHeader(c *gin.Context, err error) int64 {
	seconds := retryAfterSecondsFromDuration(retryAfterDuration(err, s.currentTime()))
	writeRetryAfterSecondsHeader(c, seconds)
	return seconds
}

func (s *Server) classifyAdminAPIAppleError(err error) adminAPIAppleError {
	return classifyAdminAPIAppleErrorAt(err, s.currentTime())
}

func adminAPIAppleServiceUnavailable() adminAPIAppleError {
	return adminAPIAppleError{
		Status:  http.StatusServiceUnavailable,
		Code:    "INTERNAL_ERROR",
		Message: "Apple 同步服务暂时不可用，请稍后再试",
	}
}

func classifyAdminAPIAppleError(err error) adminAPIAppleError {
	return classifyAdminAPIAppleErrorAt(err, time.Now())
}

func classifyAdminAPIAppleErrorAt(err error, now time.Time) (result adminAPIAppleError) {
	defer func() {
		var upstream *apple.Error
		if errors.As(err, &upstream) {
			result.UpstreamOperation = upstream.Op
			result.UpstreamStatus = upstream.StatusCode
			result.UpstreamServiceCode = upstream.ServiceCode
			result.AccountFailureDiagnostics = upstream.AccountFailure
			result.WebSessionDiagnostics = upstream.WebSession
			result.AccountActionDiagnostics = upstream.AccountAction
			if result.Code == hmesync.CodeAccountActionRequired && upstream.AccountAction != nil {
				switch upstream.AccountAction.Reason {
				case "terms_update":
					result.Message = "Apple 账户需要确认更新后的 iCloud 条款，完成后可继续连接"
				case "account_repair":
					result.Message = "Apple 账户需要完成账户修复，处理后可继续连接"
				}
			}
		}
		if result.Status == http.StatusTooManyRequests && result.RetryAfterSeconds == 0 {
			result.RetryAfterSeconds = retryAfterSecondsFromDuration(retryAfterDuration(err, now))
		}
	}()
	if errors.Is(err, context.DeadlineExceeded) {
		return adminAPIAppleError{Status: http.StatusGatewayTimeout, Code: hmesync.CodeUpstreamError, Message: "Apple 服务响应超时，请稍后再试"}
	}
	if apiErr, ok := classifyAppleAntiBanErrorAt(err, now); ok {
		return apiErr
	}
	var budgetErr *store.AppleCreationBudgetError
	if errors.As(err, &budgetErr) {
		secs := retryAfterSecondsFromDuration(budgetErr.RetryDelay())
		if secs < 1 {
			secs = 1
		}
		return adminAPIAppleError{
			Status:            http.StatusTooManyRequests,
			Code:              "APPLE_CREATION_BUDGET_WAIT",
			Message:           "创建间隔冷却中，请约 " + strconv.FormatInt(secs, 10) + " 秒后再试",
			RetryAfterSeconds: secs,
		}
	}
	if errors.Is(err, applenative.ErrCodeCooldown) {
		return adminAPIAppleError{Status: http.StatusTooManyRequests, Code: "APPLE_CODE_COOLDOWN", Message: "验证码请求处于冷却期，请稍后再试"}
	}
	if errors.Is(err, applenative.ErrRateLimited) {
		return adminAPIAppleError{Status: http.StatusTooManyRequests, Code: hmesync.CodeRateLimited, Message: "Apple 上游触发频率限制，请稍后再试"}
	}
	if errors.Is(err, applenative.ErrNativeSessionExpired) {
		return adminAPIAppleError{Status: http.StatusConflict, Code: hmesync.CodeSessionExpired, Message: "Apple 原生会话已过期，请刷新或重新登录"}
	}
	if errors.Is(err, applenative.ErrRiskBlocked) {
		return adminAPIAppleError{Status: http.StatusUnprocessableEntity, Code: hmesync.CodeSignInRestricted, Message: appleSignInRestrictedMessage}
	}
	code := hmesync.Code(err)
	if code == "" {
		switch {
		case errors.Is(err, hmesync.ErrLoginRequired):
			code = hmesync.CodeLoginRequired
		case errors.Is(err, hmesync.ErrSessionExpired), errors.Is(err, apple.ErrInvalidSession):
			code = hmesync.CodeSessionExpired
		case errors.Is(err, hmesync.ErrCredentialsInvalid):
			code = hmesync.CodeCredentialsInvalid
		case errors.Is(err, hmesync.ErrVerificationInvalid):
			code = hmesync.CodeVerificationInvalid
		case errors.Is(err, hmesync.ErrFlowExpired):
			code = hmesync.CodeFlowExpired
		case errors.Is(err, apple.ErrSignInRestricted), errors.Is(err, applenative.ErrSignInRestricted):
			code = hmesync.CodeSignInRestricted
		case errors.Is(err, apple.ErrAccountLocked), errors.Is(err, applenative.ErrAccountLocked):
			code = hmesync.CodeAccountLocked
		case errors.Is(err, applenative.ErrAccountRepairRequired):
			code = hmesync.CodeAccountActionRequired
		case errors.Is(err, apple.ErrHMEAuthentication):
			code = hmesync.CodeHMEAuthentication
		case errors.Is(err, hmesync.ErrAccountActionRequired):
			code = hmesync.CodeAccountActionRequired
		case errors.Is(err, hmesync.ErrHMEConnectionRetryWait):
			code = hmesync.CodeConnectionRetryWait
		case errors.Is(err, hmesync.ErrRateLimited), errors.Is(err, apple.ErrRateLimited), apple.IsRateLimited(err):
			code = hmesync.CodeRateLimited
		case errors.Is(err, hmesync.ErrAliasCapacity):
			code = hmesync.CodeAliasCapacity
		case errors.Is(err, hmesync.ErrCreationNotAllowed):
			code = hmesync.CodeCreationNotAllowed
		case errors.Is(err, hmesync.ErrAccountMismatch):
			code = hmesync.CodeAccountMismatch
		case errors.Is(err, hmesync.ErrAccountChanged):
			code = hmesync.CodeAccountChanged
		case errors.Is(err, hmesync.ErrAliasOwnershipConflict), errors.Is(err, store.ErrAliasOwnershipConflict):
			code = hmesync.CodeAliasOwnershipConflict
		case errors.Is(err, hmesync.ErrUpstream):
			code = hmesync.CodeUpstreamError
		case errors.Is(err, store.ErrNotFound):
			return adminAPIAppleError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "主号不存在"}
		default:
			return adminAPIAppleError{Status: http.StatusInternalServerError, Code: "INTERNAL_ERROR", Message: "请求处理失败，请稍后重试"}
		}
	}
	switch code {
	case hmesync.CodeHMEAuthentication:
		status := ""
		var upstream *apple.Error
		if errors.As(err, &upstream) && upstream.StatusCode > 0 {
			status = "（HTTP " + strconv.Itoa(upstream.StatusCode) + "）"
		}
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 账户验证已通过，但隐藏邮箱目录服务未接受此会话" + status + "。登录状态已保留，请先在对应区域的 iCloud 网页确认隐藏邮箱可以打开，再同步目录；区域与认证信息的诊断见该请求编号的操作日志"}
	case hmesync.CodeHMEUnavailable:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 登录已完成，但该账户当前未返回隐藏邮箱服务入口；请检查此账户是否已开通 iCloud+（或已加入共享 iCloud+ 家庭组）并启用隐藏邮箱。登录状态已保留"}
	case hmesync.CodeLoginRequired:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "请先连接 Apple 账户"}
	case hmesync.CodeAccountLoginRequired:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "请先登录 Apple Account 新通道"}
	case hmesync.CodeAccountSessionExpired:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple Account 管理会话已过期，请重新登录新通道"}
	case hmesync.CodeSessionExpired:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 会话已过期，请重新登录"}
	case hmesync.CodeCredentialsInvalid:
		return adminAPIAppleError{Status: http.StatusUnprocessableEntity, Code: code, Message: "Apple ID 或密码不正确"}
	case hmesync.CodeSignInRestricted:
		return adminAPIAppleError{Status: http.StatusUnprocessableEntity, Code: code, Message: appleSignInRestrictedMessage}
	case hmesync.CodeAccountLocked:
		return adminAPIAppleError{Status: http.StatusUnprocessableEntity, Code: code, Message: "该 Apple ID 因安全保护已被 Apple 临时锁定（错误码 -20209/-20210），系统已自动暂停重试；请先前往 iforgot.apple.com 或 appleid.apple.com 解锁后再试"}
	case hmesync.CodeVerificationInvalid:
		return adminAPIAppleError{Status: http.StatusUnprocessableEntity, Code: code, Message: "验证码不正确，请重新输入"}
	case hmesync.CodePhoneSelectionRequired:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 返回多个受信任手机号，请在目录连接登录页选择接收短信的手机号后继续"}
	case hmesync.CodeVerificationMethodUnavailable:
		return adminAPIAppleError{Status: http.StatusUnprocessableEntity, Code: code, Message: "所选验证方式或手机号未出现在本次 Apple 登录选项中，请重新选择"}
	case hmesync.CodeFlowExpired:
		return adminAPIAppleError{Status: http.StatusGone, Code: code, Message: "验证流程已过期，请重新登录"}
	case hmesync.CodeAccountActionRequired:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 账户需要完成条款确认或其他账户操作，请前往 Apple 官网处理后重试"}
	case hmesync.CodeConnectionRetryWait:
		return adminAPIAppleError{Status: http.StatusTooManyRequests, Code: code, Message: "本地自动连接冷却中，将在稍后自动重试"}
	case hmesync.CodeRateLimited:
		return adminAPIAppleError{Status: http.StatusTooManyRequests, Code: code, Message: "Apple 上游触发频率限制，请稍后再试"}
	case hmesync.CodeAliasCapacity:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 已明确返回隐藏邮箱数量达到上限，请先在 Apple 端整理不再使用的地址后再试；重新登录不会增加容量"}
	case hmesync.CodeCreationNotAllowed:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 暂未允许创建隐藏邮箱（HTTP 412），返回信息未明确说明原因；这不代表需要处理账户条款，请结合请求编号查看操作日志"}
	case hmesync.CodeAccountMismatch:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "Apple 登录账户或转发邮箱与该主号不匹配"}
	case hmesync.CodeAccountChanged:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "主号信息已发生变化，请重新操作"}
	case hmesync.CodeAliasOwnershipConflict:
		return adminAPIAppleError{Status: http.StatusConflict, Code: code, Message: "隐私邮箱已属于其他主号"}
	default:
		var upstream *apple.Error
		if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusServiceUnavailable || upstream.StatusCode == http.StatusTooManyRequests) {
			return adminAPIAppleError{
				Status:  http.StatusTooManyRequests,
				Code:    hmesync.CodeRateLimited,
				Message: "Apple 登录认证服务暂时繁忙或触发临时频率保护（HTTP " + strconv.Itoa(upstream.StatusCode) + "），请间隔几分钟后再试",
			}
		}
		if errors.As(err, &upstream) && strings.HasPrefix(upstream.Op, "request sms two-factor code") {
			return adminAPIAppleError{Status: http.StatusBadGateway, Code: hmesync.CodeUpstreamError, Message: "Apple 未确认短信验证码发送成功，请稍后重试；本次不会自动重复发送"}
		}
		if errors.As(err, &upstream) && strings.HasPrefix(upstream.Op, "request device two-factor code") {
			return adminAPIAppleError{Status: http.StatusBadGateway, Code: hmesync.CodeUpstreamError, Message: "Apple 未确认设备验证码发送成功，请检查受信任设备或使用手机号短信验证"}
		}
		if errors.As(err, &upstream) && upstream != nil {
			if upstream.StatusCode >= http.StatusBadRequest && upstream.StatusCode < http.StatusInternalServerError &&
				upstream.StatusCode != http.StatusRequestTimeout && upstream.StatusCode != http.StatusTooManyRequests {
				return adminAPIAppleError{
					Status:  http.StatusUnprocessableEntity,
					Code:    hmesync.CodeUpstreamError,
					Message: "Apple 拒绝了本次请求（HTTP " + strconv.Itoa(upstream.StatusCode) + "），请检查账号状态或操作日志",
				}
			}
			if upstream.StatusCode == http.StatusOK && upstream.Kind == apple.ErrService && adminAppleServiceCode(upstream.ServiceCode) != "" {
				return adminAPIAppleError{
					Status:  http.StatusUnprocessableEntity,
					Code:    hmesync.CodeUpstreamError,
					Message: "Apple 未接受此次操作，请检查账号状态或操作日志",
				}
			}
		}
		return adminAPIAppleError{Status: http.StatusBadGateway, Code: hmesync.CodeUpstreamError, Message: "Apple 服务暂时异常，请稍后再试"}
	}
}

func (s *Server) adminAPIFinishAppleFailure(
	c *gin.Context,
	adminSession domain.Session,
	accountID int64,
	action string,
	apiErr adminAPIAppleError,
) {
	var diagnostics any
	if apiErr.WebSessionDiagnostics != nil {
		diagnostics = *apiErr.WebSessionDiagnostics
	}
	if s.logger != nil {
		s.logger.Warn("Apple 管理操作失败",
			"account_id", accountID,
			"action", action,
			"code", apiErr.Code,
			"upstream_operation", apiErr.UpstreamOperation,
			"upstream_status", apiErr.UpstreamStatus,
			"upstream_service_code", apiErr.UpstreamServiceCode,
			"account_failure_diagnostics", apiErr.AccountFailureDiagnostics,
			"account_action_diagnostics", apiErr.AccountActionDiagnostics,
			"hme_request_diagnostics", diagnostics,
			"request_id", requestID(c),
		)
	}
	s.audit(c, &adminSession.AdminID, adminSession.Username, action, "account", strconv.FormatInt(accountID, 10), "failed", apiErr.Code)
	if apiErr.RetryAfterSeconds > 0 && c != nil && c.Writer.Header().Get("Retry-After") == "" {
		writeRetryAfterSecondsHeader(c, apiErr.RetryAfterSeconds)
	}
	if apiErr.AccountActionDiagnostics != nil {
		writeErrorEnvelopeEx(c, apiErr.Status, apiErr.Code, apiErr.Message, errorEnvelopeOptions{
			Details:    apiErr.Details,
			ErrorExtra: gin.H{"account_action": apiErr.AccountActionDiagnostics},
		})
		return
	}
	if len(apiErr.Details) > 0 {
		writeAdminAPIErrorDetails(c, apiErr.Status, apiErr.Code, apiErr.Message, apiErr.Details)
		return
	}
	writeAdminAPIError(c, apiErr.Status, apiErr.Code, apiErr.Message)
}

func (s *Server) auditAppleAliasDeleteFailure(
	c *gin.Context,
	adminSession domain.Session,
	aliasID int64,
	apiErr adminAPIAppleError,
) {
	s.logger.Warn("Apple alias deletion failed",
		"action", "delete",
		"alias_id", aliasID,
		"code", apiErr.Code,
		"request_id", requestID(c),
	)
	s.audit(c, &adminSession.AdminID, adminSession.Username, "delete", "alias", strconv.FormatInt(aliasID, 10), "failed", apiErr.Code)
}

func (s *Server) adminAPIFinishAppleAliasDeleteFailure(
	c *gin.Context,
	adminSession domain.Session,
	aliasID int64,
	apiErr adminAPIAppleError,
) {
	apiErr = adminAPIAppleAliasDeleteFailure(apiErr)
	s.auditAppleAliasDeleteFailure(c, adminSession, aliasID, apiErr)
	if apiErr.RetryAfterSeconds > 0 && c != nil && c.Writer.Header().Get("Retry-After") == "" {
		writeRetryAfterSecondsHeader(c, apiErr.RetryAfterSeconds)
	}
	if len(apiErr.Details) > 0 {
		writeAdminAPIErrorDetails(c, apiErr.Status, apiErr.Code, apiErr.Message, apiErr.Details)
		return
	}
	writeAdminAPIError(c, apiErr.Status, apiErr.Code, apiErr.Message)
}

func adminAPIAppleAliasDeleteFailure(apiErr adminAPIAppleError) adminAPIAppleError {
	message := strings.TrimRight(strings.TrimSpace(apiErr.Message), "。")
	if !strings.Contains(message, "本地记录已保留") {
		message += "；本地记录已保留，可稍后重试"
	}
	apiErr.Message = message
	return apiErr
}
