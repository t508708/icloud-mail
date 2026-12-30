package httpserver

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"icloud-api/internal/autocreate"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func aliasActivityTime(alias domain.Alias) *time.Time {
	if alias.LatestReceivedAt != nil {
		return alias.LatestReceivedAt
	}
	if !alias.UpdatedAt.IsZero() {
		value := alias.UpdatedAt
		return &value
	}
	if !alias.CreatedAt.IsZero() {
		value := alias.CreatedAt
		return &value
	}
	return nil
}

func aliasDTOAccountReceiveMode(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return domain.ReceiveModeNative
	}
	if mode := domain.NormalizeReceiveMode(raw); mode != "" {
		return mode
	}
	return domain.ReceiveModeNative
}

func (s *Server) adminAPIAliasFromDomain(alias domain.Alias, contexts ...*gin.Context) (adminAPIAliasDTO, error) {
	for _, c := range contexts {
		if adminAPIAliasSummaryRequested(c) {
			return s.adminAPIAliasSummary(c, alias)
		}
	}
	for _, c := range contexts {
		s.rememberPublicationAlias(c, alias)
	}
	receiveMode := aliasDTOAccountReceiveMode(alias.AccountReceiveMode)
	dto := adminAPIAliasDTO{
		ID:                alias.ID,
		AccountID:         alias.AccountID,
		AccountEmail:      alias.AccountEmail,
		Address:           alias.Address,
		Label:             alias.Label,
		GroupID:           alias.GroupID,
		GroupName:         alias.GroupName,
		APIKeyPrefix:      alias.APIKeyPrefix,
		CredentialMode:    alias.CredentialMode,
		CredentialVersion: alias.CredentialVersion,
		Enabled:           alias.Enabled && !alias.AccountDisabled,
		ConfiguredEnabled: alias.Enabled,
		AccountEnabled:    !alias.AccountDisabled,
		LastSyncStatus:    alias.LastSyncStatus,
		LastSyncError:     adminAPISyncErrorSummary(alias.LastSyncError),
		LastSyncErrorLog:  alias.LastSyncError,
		LastSyncedAt:      adminAPIOptionalTime(alias.LastSyncedAt),
		LastAccessedAt:    adminAPIOptionalTime(alias.LastAccessedAt),
		LatestReceivedAt:  adminAPIOptionalTime(alias.LatestReceivedAt),
		CreatedAt:         adminAPITime(alias.CreatedAt),
		UpdatedAt:         adminAPITime(alias.UpdatedAt),
		LastActivityAt:    adminAPIOptionalTime(aliasActivityTime(alias)),
		DirectorySyncedAt: adminAPIOptionalTime(alias.LastSyncedAt),
		SyncTimeScope:     "account_batch",

		AccountReceiveMode: receiveMode,
		AccountReceiverID:  alias.AccountReceiverID,
	}
	adminAPIAliasCredentialAvailability(&dto, alias)
	dto.CanRevealCredentials = true
	for _, c := range contexts {
		if mustSession(c).AdminID > 0 {
			grants, err := s.adminAPIGrantSnapshot(c)
			if err != nil {
				return adminAPIAliasDTO{}, err
			}
			dto.CanRevealCredentials = grants.allows(alias.AccountID, adminPermissionManageKeys)
		}
	}
	if adminAPIAliasConfirmationPending(alias) {
		// Apple has not published this address yet. Do not expose any usable
		// direct link, even if credential material was staged transactionally.
		return dto, nil
	}
	if alias.CredentialMode == domain.AliasCredentialModeLegacy {
		// Credential mode is the compatibility boundary. A legacy row may still
		// contain stale ciphertext or OAuth/hash columns from an interrupted
		// migration; those columns must never turn the row into a v2 credential
		// bundle or expose secrets through the administrator API.
		token, err := s.cipher.DirectLinkToken(alias.ID, alias.APIKeyHash)
		if err != nil {
			return adminAPIAliasDTO{}, fmt.Errorf("生成隐私邮箱兼容直达链接: %w", err)
		}
		query := url.Values{"api_key": {token}}
		legacyDirectLink := (&url.URL{Path: "/api/v1/mail/recent", RawQuery: query.Encode()}).String()
		dto.DirectLinkPath = legacyDirectLink
		dto.LegacyDirectLink = legacyDirectLink
		dto.OTPURLPath = legacyDirectLink
		return dto, nil
	}
	recentToken, err := s.cipher.RecentMailToken(alias.ID, alias.APIKeyHash)
	if err != nil {
		return adminAPIAliasDTO{}, fmt.Errorf("生成隐私邮箱最近邮件链接: %w", err)
	}
	recentQuery := url.Values{"api_key": {recentToken}}
	recentLink := (&url.URL{Path: "/api/v1/mail/recent", RawQuery: recentQuery.Encode()}).String()
	dto.DirectLinkPath = recentLink
	dto.LegacyDirectLink = recentLink

	credentials, err := s.cipher.DecryptAliasCredentials(alias.ID, alias.CredentialCiphertext)
	if err != nil {
		return adminAPIAliasDTO{}, fmt.Errorf("解密隐私邮箱凭证: %w", err)
	}
	otpToken, err := s.cipher.OTPToken(alias.ID, alias.APIKeyHash)
	if err != nil {
		return adminAPIAliasDTO{}, fmt.Errorf("生成隐私邮箱验证码链接: %w", err)
	}
	otpQuery := url.Values{"token": {otpToken}}
	dto.OTPURLPath = (&url.URL{Path: "/api/v1/otp", RawQuery: otpQuery.Encode()}).String()
	if inboxToken, inboxErr := s.cipher.InboxToken(alias.ID, alias.APIKeyHash); inboxErr == nil {
		dto.InboxSharePath = (&url.URL{Path: "/inbox/view", RawQuery: (url.Values{"token": {inboxToken}}).Encode()}).String()
	}
	dto.APIKey = credentials.APIKey
	dto.IMAPPassword = credentials.IMAPPassword
	dto.ClientID = credentials.ClientID
	dto.RefreshToken = credentials.RefreshToken
	return dto, nil
}

func adminAPISyncErrorSummary(message string) string {
	const maxRunes = 240
	runes := []rune(strings.TrimSpace(message))
	if len(runes) > maxRunes {
		runes = runes[:maxRunes]
	}
	return string(runes)
}

func adminAPIAliasConfirmationPending(alias domain.Alias) bool {
	return !alias.Enabled && strings.TrimSpace(alias.LastSyncError) == domain.AppleAliasConfirmationPending
}

func adminAPIAuditLogFromDomain(log domain.AuditLog) adminAPIAuditLogDTO {
	detail := redactAuditDetail(log.Detail)
	reason := ""
	if log.Action == "login" {
		reason = detail
		switch log.Detail {
		case loginCSRFCookieMissing, loginCSRFFormTokenMissing, loginCSRFTokenMismatch,
			loginCSRFFetchSiteCrossSite, loginCSRFOriginInvalid, loginCSRFOriginHostMismatch:
			reason = log.Detail
		}
		if reason == "" {
			reason = log.Result
		}
	}
	result := strings.TrimSpace(log.Result)
	if result == "" {
		result = "recorded"
	}
	label, labelEN := auditActionLabels(log.Action)
	return adminAPIAuditLogDTO{
		IP: maskedAuditIP(log.IP), Reason: reason,
		IsProbe: strings.Contains(strings.ToLower(log.Username+" "+log.Detail), "probe_recovery_user"),
		AdminID: log.AdminID, Detail: detail,
		ID:       log.ID,
		Username: log.Username,
		Action:   log.Action, ActionLabel: label, ActionLabelEN: labelEN,
		ResourceType: log.ResourceType,
		ResourceID:   log.ResourceID,
		Result:       result,
		RequestID:    log.RequestID,
		CreatedAt:    adminAPITime(log.CreatedAt),
	}
}

func auditActionLabels(action string) (string, string) {
	labels := map[string][2]string{
		"login":                              {"管理员登录", "Administrator login"},
		"admin.login":                        {"管理员登录", "Administrator login"},
		"logout":                             {"管理员退出登录", "Administrator logout"},
		"admin.logout":                       {"管理员退出登录", "Administrator logout"},
		"auth.login":                         {"认证登录", "Authentication login"},
		"auth.logout":                        {"认证退出", "Authentication logout"},
		"sync":                               {"账号同步", "Account synchronization"},
		"operator.create":                    {"创建操作员", "Create operator"},
		"operator.update":                    {"更新操作员", "Update operator"},
		"operator.delete":                    {"删除操作员", "Delete operator"},
		"apple_family_switch_storage_source": {"切换家庭存储来源", "Switch family storage source"},
		"apple_family_join_storage":          {"加入家庭共享存储", "Join family shared storage"},
		"apple_family_leave_storage":         {"退出家庭共享存储", "Leave family shared storage"},
		"apple_family_leave":                 {"退出家庭组", "Leave family group"},
		"apple_family_member_remove":         {"移除家庭成员", "Remove family member"},
		"antiban_policy_update":              {"更新防封护栏策略", "Update anti-ban guard policy"},
		"archive.policy_update":              {"更新邮件归档策略", "Update mail archive policy"},
		"archive.prune":                      {"清理历史邮件归档", "Prune archived mail content"},
		"egress_breaker_reset":               {"解除出口熔断", "Reset egress circuit breaker"},
		"account_risk_unfreeze":              {"解除账号风控冻结", "Unfreeze account risk state"},
		"account_warmup_exempt":              {"设置主号预热豁免", "Update account warmup exemption"},
		"account_family_observe_clear":       {"解除家庭组观察冷却", "Clear family risk observation"},
		"alias.create":                       {"创建隐私邮箱", "Create private relay address"},
		"alias.delete":                       {"删除隐私邮箱", "Delete private relay address"},
		"pool_claim":                         {"申领池邮箱", "Claim pool address"},
		"pool_commit":                        {"确认池邮箱", "Commit pool address"},
	}
	if value, ok := labels[action]; ok {
		return value[0], value[1]
	}
	clean := strings.NewReplacer("_", " ", ".", " ", "-", " ").Replace(strings.TrimSpace(action))
	if clean == "" {
		clean = "audit event"
	}
	return "系统操作", "System operation"
}

func adminAPITime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func adminAPIOptionalTime(value *time.Time) *string {
	if value == nil || value.IsZero() {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339)
	return &formatted
}

func adminAPIAutoCreationFromSchedule(schedule domain.AliasCreationSchedule, appleStatus string, pendingCount ...int) *adminAPIAutoCreationDTO {
	plannedTimes := make([]string, 0, len(schedule.PlannedAt))
	for _, planned := range schedule.PlannedAt {
		plannedTimes = append(plannedTimes, adminAPITime(planned))
	}
	var plannedAt *string
	if len(plannedTimes) > 0 {
		first := plannedTimes[0]
		plannedAt = &first
	}
	status := "disabled"
	if schedule.Enabled {
		switch {
		case autocreate.IsRateLimitStatus(schedule.LastError):
			status = "cooldown"
		case schedule.LastError != "":
			status = "error"
		case appleStatus == hmesync.StatusLoginRequired || appleStatus == hmesync.StatusExpired:
			status = "login_required"
		case schedule.NextRunAt == nil:
			status = "paused"
		default:
			status = "scheduled"
		}
	}
	count := 0
	if len(pendingCount) > 0 {
		count = pendingCount[0]
	}
	return &adminAPIAutoCreationDTO{
		Enabled:          schedule.Enabled,
		Status:           status,
		PlannedAt:        plannedAt,
		PlannedTimes:     plannedTimes,
		NextRunAt:        adminAPIOptionalTime(schedule.NextRunAt),
		LastAttemptedAt:  adminAPIOptionalTime(schedule.LastAttemptedAt),
		LastCreatedAt:    adminAPIOptionalTime(schedule.LastCreatedAt),
		LastAliasAddress: schedule.LastAliasAddress,
		LastError:        schedule.LastError,
		PendingKeyCount:  count,
	}
}

type creationPolicyResolver interface {
	ResolveEffectiveCreationPolicy(context.Context, int64, time.Time) (domain.CreationCadencePolicy, error)
}

type creationPolicyInspector interface {
	InspectEffectiveCreationPolicy(context.Context, int64, time.Time) (store.CreationPolicyResolution, error)
}

var adminCreationPolicyResolver = func(s *Server) creationPolicyResolver {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store
}

func (s *Server) applyEffectiveCreationPolicyToDTO(ctx context.Context, accountID int64, dto *adminAPIAutoCreationDTO) {
	if dto == nil || accountID < 1 {
		return
	}
	resolver := adminCreationPolicyResolver(s)
	if resolver == nil {
		return
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	var policy domain.CreationCadencePolicy
	var reason string
	var recoverAt *time.Time
	if inspector, ok := resolver.(creationPolicyInspector); ok {
		res, err := inspector.InspectEffectiveCreationPolicy(ctx, accountID, now)
		if err != nil {
			policy = domain.DefaultCreationCadencePolicy()
		} else {
			policy = res.Policy
			reason = res.Reason
			recoverAt = res.RecoverAt
		}
	} else {
		resolved, err := resolver.ResolveEffectiveCreationPolicy(ctx, accountID, now)
		if err != nil {
			policy = domain.DefaultCreationCadencePolicy()
		} else {
			policy = resolved
		}
	}
	dto.HourlyLimit = policy.HourlyLimit()
	dto.DailyLimit = policy.EffectiveDailyLimit()
	dto.AccountHourlyLimit = policy.AccountHourly
	dto.WebHourlyLimit = policy.WebHourly
	dto.MinIntervalSeconds = int(policy.EffectiveMinInterval().Seconds())
	dto.PolicyTier = policy.ProfileName()
	dto.PolicyReason = reason
	dto.PolicyRecoverAt = adminAPIOptionalTime(recoverAt)
}

func (s *Server) adminAPIAliasesFromDomain(aliases []domain.Alias, contexts ...*gin.Context) ([]adminAPIAliasDTO, error) {
	result := make([]adminAPIAliasDTO, 0, len(aliases))
	ids := make([]int64, 0, len(aliases))
	for _, alias := range aliases {
		dto, err := s.adminAPIAliasFromDomain(alias, contexts...)
		if err != nil {
			return nil, err
		}
		result = append(result, dto)
		if alias.ID > 0 {
			ids = append(ids, alias.ID)
		}
	}
	if len(ids) > 0 && s.store != nil {
		ctx := context.Background()
		for _, c := range contexts {
			if c != nil && c.Request != nil {
				ctx = c.Request.Context()
				break
			}
		}
		if statuses, err := s.store.LookupAliasPoolStatuses(ctx, ids); err == nil && len(statuses) > 0 {
			for i := range result {
				st, ok := statuses[result[i].ID]
				if !ok || st.State == "" {
					continue
				}
				result[i].InPool = true
				result[i].PoolState = st.State
				result[i].PoolStatusLabel, result[i].PoolStatusLabelEN = store.PoolMemberStatusLabels(
					st.State,
					result[i].AccountEnabled,
					result[i].ConfiguredEnabled,
					st.Assignable,
				)
			}
		}
	}
	return result, nil
}

func (s *Server) adminAPILoginRequestGate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !s.loginRequestLimiter.Allow(c.ClientIP()) {
			writeAdminAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "登录请求过于频繁，请稍后再试")
			c.Abort()
			return
		}
		c.Next()
	}
}

func (s *Server) adminAPIAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := c.Cookie(sessionCookie)
		if err != nil || raw == "" {
			writeAdminAPIError(c, http.StatusUnauthorized, "AUTH_REQUIRED", "请先登录")
			c.Abort()
			return
		}
		session, err := s.store.GetSessionByHash(c.Request.Context(), secure.HashToken(raw))
		if errors.Is(err, store.ErrNotFound) {
			s.clearSessionCookies(c)
			writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已过期")
			c.Abort()
			return
		}
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			c.Abort()
			return
		}
		c.Set(sessionKey, session)
		c.Next()
	}
}

// Select credential responses by their registered route, including legacy mounts.
// Summary DTOs omit credentials; key queues still contain raw keys in summary mode.
func (s *Server) adminAPICredentialPublicationRoutes() gin.HandlerFunc {
	guard := s.adminAPICredentialRotationReadGuard()
	return func(c *gin.Context) {
		if !adminAPICredentialPublicationRequired(c) {
			c.Next()
			return
		}
		guard(c)
	}
}

func adminAPICredentialPublicationRequired(c *gin.Context) bool {
	route := c.FullPath()
	if index := strings.LastIndex(route, "/api/v1"); index >= 0 {
		route = route[index+len("/api/v1"):]
	}
	switch c.Request.Method {
	case http.MethodGet:
		switch route {
		case "/accounts/:id", "/aliases", "/aliases/:id":
			return !adminAPIAliasSummaryRequested(c)
		case "/pool/projects/:clientID/mailboxes":
			return true
		}
	case http.MethodPost:
		switch route {
		case "/accounts/:id/sync", "/accounts/:id/aliases", "/accounts/:id/aliases/create-now",
			"/accounts/:id/aliases/random", "/accounts/:id/aliases/batch",
			"/accounts/:id/aliases/sync", "/aliases/export-credentials", "/aliases/:id/reveal",
			"/aliases/:id/rotate-key", "/aliases/:id/rotate-credentials", "/aliases/:id/messages/sync", "/pool/clients", "/pool/clients/:clientID/key",
			"/pool/projects/:clientID/mailboxes/claim":
			return true
		}
	case http.MethodPatch:
		return route == "/aliases/:id" || route == "/aliases/:id/group" || route == "/pool/clients/:clientID"
	case http.MethodDelete:
		return route == "/pool/clients/:clientID"
	}
	return false
}

func (s *Server) adminAPICSRF() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		session := mustSession(c)
		provided := c.GetHeader(adminAPICSRFHeader)
		validToken := len(provided) == len(session.CSRF) && subtle.ConstantTimeCompare([]byte(provided), []byte(session.CSRF)) == 1
		if !validToken || !sameOrigin(c.Request) {
			writeAdminAPIError(c, http.StatusForbidden, "CSRF_INVALID", "请求校验失败，请刷新页面后重试")
			c.Abort()
			return
		}
		c.Next()
	}
}

func (s *Server) adminAPILoginCSRF(basePath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, err := c.Cookie(adminAPILoginCSRFCookie)
		if err != nil || len(token) != 32 {
			token, err = secure.RandomToken(24)
			if err != nil {
				s.writeAdminAPIInternalError(c, err)
				return
			}
		}
		http.SetCookie(c.Writer, &http.Cookie{
			Name: adminAPILoginCSRFCookie, Value: token, Path: basePath + "/auth", MaxAge: 600,
			HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
		})
		writeAdminAPIData(c, http.StatusOK, gin.H{"csrf_token": token, "expires_in": 600})
	}
}

func (s *Server) adminAPILogin(basePath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		provided := c.GetHeader(adminAPICSRFHeader)
		if reason := adminAPILoginCSRFFailureReason(c.Request, provided); reason != "" {
			s.audit(c, nil, "", "login", "admin", "", "failed", reason)
			s.logger.Warn("后台 API 登录请求校验失败",
				"reason", reason,
				"cookie_count", requestCookieCount(c.Request, adminAPILoginCSRFCookie),
				"request_id", requestID(c),
			)
			writeAdminAPIError(c, http.StatusForbidden, "CSRF_INVALID", "请求校验失败，请重新获取登录校验信息")
			return
		}
		var input adminAPILoginRequest
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		username := store.NormalizeAdminUsername(input.Username)
		if username == "" || len(username) > 128 || len(input.Password) > 72 {
			s.audit(c, nil, username, "login", "admin", "", "failed", "invalid_credentials")
			writeAdminAPIError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "用户名或密码错误")
			return
		}
		if s.loginUserLimiter != nil && s.loginUserLimiter.Blocked(username) {
			s.audit(c, nil, username, "login", "admin", "", "failed", "rate_limited")
			writeAdminAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "尝试次数过多，请稍后再试")
			return
		}
		if !s.loginLimiter.Allow(c.ClientIP()) {
			s.audit(c, nil, username, "login", "admin", "", "failed", "rate_limited")
			writeAdminAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "尝试次数过多，请稍后再试")
			return
		}

		admin, lookupErr := s.store.GetAdminByUsername(c.Request.Context(), username)
		if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
			s.writeAdminAPIInternalError(c, lookupErr)
			return
		}
		hash := []byte("$2a$12$MmRQk4bYUn7nFdy4xTqIBuUqhgjYuSmkwJtQA4n.IqQvEp4zrC23e")
		if lookupErr == nil {
			hash = []byte(admin.PasswordHash)
		}
		bcryptErr := bcrypt.CompareHashAndPassword(hash, []byte(input.Password))
		passwordOK := bcryptErr == nil
		if lookupErr != nil || !passwordOK {
			if lookupErr == nil && errors.Is(bcryptErr, bcrypt.ErrMismatchedHashAndPassword) && s.loginUserLimiter != nil {
				s.loginUserLimiter.Allow(username)
			}
			s.audit(c, nil, username, "login", "admin", "", "failed", "invalid_credentials")
			writeAdminAPIError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "用户名或密码错误")
			return
		}
		if admin.Disabled {
			s.audit(c, &admin.ID, username, "login", "admin", "", "disabled", "account_disabled")
			writeAdminAPIError(c, http.StatusForbidden, "ACCOUNT_DISABLED", "操作员已停用")
			return
		}
		if _, err := s.store.DeleteExpiredSessions(c.Request.Context()); err != nil {
			s.logger.Warn("清理过期后台会话失败", "error", err, "request_id", requestID(c))
		}

		rawToken, err := secure.RandomToken(32)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		csrf, err := secure.RandomToken(24)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		session := domain.Session{
			AdminID:         admin.ID,
			Username:        admin.Username,
			PasswordVersion: admin.PasswordVersion,
			CSRF:            csrf,
			ExpiresAt:       time.Now().UTC().Add(s.cfg.SessionTTL),
		}
		if err := s.store.CreateSessionWithMetadata(c.Request.Context(), secure.HashToken(rawToken), session, c.ClientIP(), c.Request.UserAgent()); err != nil {
			if errors.Is(err, store.ErrCredentialsChanged) {
				s.audit(c, &admin.ID, admin.Username, "login", "admin", "", "failed", "credentials_changed")
				writeAdminAPIError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "用户名或密码错误")
				return
			}
			s.writeAdminAPIInternalError(c, err)
			return
		}
		s.setSessionCookies(c, rawToken)
		s.clearAdminAPILoginCSRFCookie(c, basePath)
		s.audit(c, &admin.ID, admin.Username, "login", "admin", "", "success", "authenticated")
		dto, err := s.buildAdminAPISessionDTO(c.Request.Context(), session)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		writeAdminAPIData(c, http.StatusOK, dto)
	}
}

func adminAPILoginCSRFFailureReason(r *http.Request, provided string) string {
	if reason := originFailureReason(r); reason != "" {
		return reason
	}
	if provided == "" {
		return loginCSRFFormTokenMissing
	}
	found := false
	for _, cookie := range r.Cookies() {
		if cookie.Name != adminAPILoginCSRFCookie || cookie.Value == "" {
			continue
		}
		if len(cookie.Value) == len(provided) && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(provided)) == 1 {
			found = true
		}
	}
	if !found {
		for _, cookie := range r.Cookies() {
			if cookie.Name == adminAPILoginCSRFCookie && cookie.Value != "" {
				return loginCSRFTokenMismatch
			}
		}
		return loginCSRFCookieMissing
	}
	return ""
}

func (s *Server) clearAdminAPILoginCSRFCookie(c *gin.Context, basePath string) {
	for _, path := range []string{basePath + "/auth", "/admin", "/"} {
		http.SetCookie(c.Writer, &http.Cookie{Name: adminAPILoginCSRFCookie, Value: "", Path: path, MaxAge: -1, HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode})
	}
}

func (s *Server) adminAPISession(c *gin.Context) {
	dto, err := s.buildAdminAPISessionDTO(c.Request.Context(), mustSession(c))
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, dto)
}

func (s *Server) adminAPILogout(_ string) gin.HandlerFunc {
	return func(c *gin.Context) {
		session := mustSession(c)
		raw, err := c.Cookie(sessionCookie)
		if err == nil && raw != "" {
			s.eventPublicationMu.Lock()
			err = s.store.DeleteSession(c.Request.Context(), secure.HashToken(raw))
			s.finishEventAuthChange()
			if err != nil {
				s.audit(c, &session.AdminID, session.Username, "logout", "admin", "", "failed", "")
				s.writeAdminAPIInternalError(c, err)
				return
			}
		}
		s.audit(c, &session.AdminID, session.Username, "logout", "admin", "", "success", "")
		s.clearSessionCookies(c)
		c.Set(publicationCommittedKey, true)
		c.Status(http.StatusNoContent)
	}
}

func (s *Server) adminAPIChangePassword(_ string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var input adminAPIPasswordRequest
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		session := mustSession(c)
		admin, err := s.store.GetAdminByID(c.Request.Context(), session.AdminID)
		if errors.Is(err, store.ErrNotFound) {
			s.clearSessionCookies(c)
			writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
			return
		}
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		if bcrypt.CompareHashAndPassword([]byte(admin.PasswordHash), []byte(input.CurrentPassword)) != nil {
			writeAdminAPIError(c, http.StatusUnauthorized, "CURRENT_PASSWORD_INVALID", "当前密码不正确")
			return
		}
		if len(input.NewPassword) < 12 || len(input.NewPassword) > 72 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "新密码长度需要在 12 到 72 字节之间")
			return
		}
		if input.NewPassword != input.ConfirmPassword {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "两次填写的新密码不一致")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(input.NewPassword), 12)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		s.eventPublicationMu.Lock()
		err = s.store.ChangeAdminPasswordAndRevokeSessions(c.Request.Context(), admin.ID, admin.PasswordVersion, string(hash))
		s.finishEventAuthChange()
		if err != nil {
			if errors.Is(err, store.ErrCredentialsChanged) {
				s.clearSessionCookies(c)
				writeAdminAPIError(c, http.StatusConflict, "CREDENTIALS_CHANGED", "登录凭据已在其他请求中更新，请重新登录")
				return
			}
			s.writeAdminAPIInternalError(c, err)
			return
		}
		s.audit(c, &admin.ID, admin.Username, "change_password", "admin", "", "success", "")
		s.clearSessionCookies(c)
		c.Set(publicationCommittedKey, true)
		writeAdminAPIData(c, http.StatusOK, gin.H{"reauthentication_required": true})
	}
}

func effectiveMailboxType(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return domain.MailboxTypeICloud
	}
	if normalized := domain.NormalizeMailboxType(raw); normalized != "" {
		return normalized
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

func (s *Server) adminAPIListAccounts(c *gin.Context) {
	accountRole := c.Query("account_role")
	_, rolePresent := c.Request.URL.Query()["account_role"]
	if rolePresent && !domain.ValidAccountRole(accountRole) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account_role 必须为 primary 或 member")
		return
	}
	mailboxType := strings.ToLower(strings.TrimSpace(c.Query("mailbox_type")))
	if mailboxType != "" && mailboxType != domain.MailboxTypeICloud && mailboxType != domain.MailboxTypeCustom {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "mailbox_type 必须为 icloud 或 custom")
		return
	}
	limit, offset, ok := adminAPIListPage(c)
	if !ok {
		return
	}
	query := strings.TrimSpace(c.Query("query"))
	if len([]rune(query)) > adminAPIMaxListQueryRunes {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "query 参数不能超过 200 个字符")
		return
	}
	s.adminAPIListAccountsByHealth(c, accountRole, mailboxType, query, limit, offset)
}

func (s *Server) adminAPICreateAccount(basePath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var input adminAPICreateAccountRequest
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		host, port, message := adminAPIIMAPEndpointInput(input.IMAPHost, input.IMAPPort)
		if message != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
			return
		}
		mailboxType, emailSuffix, mailboxMessage := adminAPIMailboxInput(
			input.MailboxType, input.AccountType, input.Provider, input.EmailSuffix, input.CustomEmail,
			domain.Account{}, true,
		)
		if mailboxMessage != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", mailboxMessage)
			return
		}
		inputBase := domain.Account{Enabled: true, MailboxType: mailboxType, EmailSuffix: emailSuffix}
		if message := adminAPIAccountRoleInput(input.AccountRole, &inputBase); message != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
			return
		}
		if message := adminAPIAccountReceiveIdentityInput(input.AppleLoginID, input.ReceiveMode, &inputBase); message != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
			return
		}
		account, password, message := adminAPIAccountInputWithMailbox(
			input.Name, input.Email, input.IMAPUsername, input.IMAPPassword,
			host, port, inputBase,
		)
		if message != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
			return
		}
		var err error
		if password != "" {
			account.PasswordCiphertext, err = s.cipher.Encrypt(password)
			if err != nil {
				s.writeAdminAPIInternalError(c, err)
				return
			}
		}
		account.AutoLogin, message, err = s.prepareAccountAutoLogin(c.Request.Context(), input.AutoLogin, account, domain.Account{})
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		if message != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
			return
		}
		if !s.adminAPIRequireAutoLoginPermission(c, account.AutoLogin) {
			return
		}
		account.Proxy, message, err = s.prepareAccountProxy(input.Proxy, domain.Account{})
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		if message != "" {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
			return
		}
		created, err := s.store.CreateAccount(c.Request.Context(), account)
		if err != nil {
			if errors.Is(err, store.ErrAliasIdentityConflict) || adminAPIUniqueConstraint(err) {
				writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_EXISTS", "这个主号已经存在")
				return
			}
			s.writeAdminAPIInternalError(c, err)
			return
		}
		probeAccountProxyEgressIfEnabled(s.familyService, created, true)
		s.notifyAutomaticLogin(created.ID)
		session := mustSession(c)
		s.audit(c, &session.AdminID, session.Username, "create", "account", strconv.FormatInt(created.ID, 10), "success", "")
		c.Header("Location", fmt.Sprintf("%s/accounts/%d", basePath, created.ID))
		writeAdminAPIData(c, http.StatusCreated, adminAPIAccountFromDomain(created))
	}
}
