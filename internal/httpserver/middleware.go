package httpserver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const (
	requestIDKey  = "request_id"
	sessionKey    = "admin_session"
	bindingKey    = "mailbox_binding"
	sessionCookie = "icloud_admin_session"
)

type limiterEntry struct {
	count int
	reset time.Time
	seq   uint64
}

const (
	windowLimiterShards          = 64
	defaultWindowLimiterMaxItems = 8192
)

type windowLimiterShard struct {
	mu          sync.Mutex
	seq         uint64
	nextCleanup time.Time
	items       map[string]limiterEntry
}

type windowLimiter struct {
	limit    int
	window   time.Duration
	maxItems int
	shards   [windowLimiterShards]windowLimiterShard
	// items tracks live keys across all shards so len(l.items) works in O(1)
	// without reintroducing a global map mutex.
	items chan struct{}
}

type requestSample struct {
	at         time.Time
	suppressed int
}
type requestSampler struct {
	mu          sync.Mutex
	items       map[string]requestSample
	max         int
	nextCleanup time.Time
}

func newRequestSampler() *requestSampler {
	return &requestSampler{items: make(map[string]requestSample), max: 2048}
}
func (s *requestSampler) allow(key string, now time.Time) (bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !now.Before(s.nextCleanup) {
		for k, v := range s.items {
			if now.Sub(v.at) >= 5*time.Minute && k != key {
				delete(s.items, k)
			}
		}
		s.nextCleanup = now.Add(time.Minute)
	}
	v, ok := s.items[key]
	if ok && now.Sub(v.at) < time.Minute {
		v.suppressed++
		s.items[key] = v
		return false, 0
	}
	if !ok && len(s.items) >= s.max {
		return false, 0
	}
	n := v.suppressed
	s.items[key] = requestSample{at: now}
	return true, n
}

var routeAccountID = regexp.MustCompile(`/accounts/([0-9]+)`)

var httpOperations = map[string]string{
	"GET /auth/csrf": "准备后台登录", "POST /auth/login": "登录后台", "GET /auth/session": "确认后台登录状态", "POST /auth/logout": "退出后台", "PUT /auth/password": "修改管理员密码",
	"POST /accounts/:id/sync":           "请求同步主号邮件",
	"GET /accounts/:id/auto-login":      "读取自动保活配置与状态",
	"GET /accounts/:id/hme-connection":  "读取 HME 连接状态",
	"POST /accounts/:id/hme-connection": "连接 HME 服务",
	"PUT /accounts/:id/mail-transport":  "切换邮件接收通道",
	"POST /accounts/:id/apple-auth":     "登录 iCloud Web 通道", "POST /accounts/:id/apple-auth/verify": "验证 iCloud Web 登录", "DELETE /accounts/:id/apple-auth": "退出 iCloud Web 通道",
	"POST /accounts/:id/apple-auth/code":         "发送 iCloud Web 登录验证码",
	"POST /accounts/:id/apple-account-auth/code": "发送 Apple Account 登录验证码",
	"GET /accounts/:id/apple-account-auth":       "读取 Apple Account 登录状态", "POST /accounts/:id/apple-account-auth": "登录 Apple Account 通道", "POST /accounts/:id/apple-account-auth/verify": "验证 Apple Account 登录", "DELETE /accounts/:id/apple-account-auth": "退出 Apple Account 通道",
	"PUT /accounts/:id/aliases/auto-create": "设置自动创建计划", "POST /accounts/:id/aliases/create-now": "手动创建隐私邮箱", "POST /accounts/:id/aliases/creation-job/stop": "停止批量创建",
	"POST /accounts/:id/aliases": "登记已有邮箱", "POST /accounts/:id/aliases/random": "生成自定义邮箱", "POST /accounts/:id/aliases/batch": "批量生成自定义邮箱", "POST /accounts/:id/aliases/sync": "同步 Apple 隐私邮箱目录",
	"GET /groups": "读取邮箱分组", "POST /groups": "创建邮箱分组", "PATCH /groups/:id": "重命名邮箱分组", "DELETE /groups/:id": "删除邮箱分组",
	"PATCH /aliases/group": "批量移动邮箱分组", "PATCH /aliases/:id/group": "移动邮箱分组", "DELETE /aliases/batch": "提交 Apple 批量永久删除", "GET /aliases/batch/jobs/latest": "恢复最近批量删除任务", "GET /aliases/batch/jobs/:jobID": "读取批量删除进度",
	"POST /aliases/rotate-all-credentials": "轮换全部邮箱凭据", "POST /aliases/:id/rotate-key": "轮换单邮箱 API Key", "POST /aliases/:id/rotate-credentials": "轮换单邮箱完整凭据", "GET /audit": "读取管理操作记录",
	"GET /pool/leases/:leaseID/code": "查询领取邮箱验证码", "POST /pool/leases/:leaseID/commit": "确认使用领取邮箱", "POST /pool/leases/:leaseID/release": "释放领取邮箱并轮换凭据", "POST /pool/leases/:leaseID/renew": "续期领取邮箱",
	"GET /pool/capabilities": "查询邮箱池接口能力", "POST /pool/leases/commit": "批量确认使用领取邮箱",
	"POST /oauth2/v2.0/token": "换取 IMAP OAuth 访问凭据", "GET /docs": "查看 API 文档",
	"GET /accounts": "读取主号列表", "POST /accounts": "创建主号", "POST /accounts/proxy-test": "检查主号代理", "GET /accounts/:id": "读取主号详情", "PUT /accounts/:id": "更新主号", "DELETE /accounts/:id": "删除主号",
	"GET /aliases": "读取隐私邮箱列表", "POST /aliases": "创建隐私邮箱", "GET /aliases/:id": "读取隐私邮箱", "PATCH /aliases/:id": "更新隐私邮箱", "DELETE /aliases/:id": "删除隐私邮箱",
	"GET /accounts/:id/aliases/creation-job": "读取批量创建进度", "POST /accounts/:id/aliases/creation-job": "提交批量创建",
	"GET /otp": "查询验证码", "GET /inbox": "查询收件预览", "GET /inbox/view": "查看收件分享页", "GET /mail/latest": "获取最新邮件", "GET /mail/recent": "获取最近邮件", "POST /pool/claim": "领取邮箱",
	"GET /dashboard/summary": "读取运行概览", "POST /archive/gc": "整理邮件归档与缓存", "GET /inbox/lookup": "检索隐藏邮箱收件", "GET /inbox/suggest": "联想隐藏邮箱列表", "GET /aliases/:id/messages": "读取最近五封邮件", "POST /aliases/:id/messages/sync": "按需同步隐藏邮箱最近邮件",
	"GET /logs": "读取日志", "GET /health": "健康检查", "GET /healthz": "健康检查",
	"GET /pool/accounts": "读取邮箱池主号", "PUT /pool/accounts/:id": "更新邮箱池主号", "POST /pool/accounts/:id/enroll-missing": "补入主号未入池邮箱", "POST /pool/accounts/auto-enroll-all": "全量开启主号自动入池", "GET /pool/members": "读取邮箱池成员", "POST /pool/members": "添加邮箱池成员", "PATCH /pool/members/:id": "更新邮箱池成员", "GET /pool/leases": "读取邮箱池租约", "GET /pool/leases/:leaseID": "读取邮箱池租约详情", "GET /pool/clients": "读取邮箱池客户端", "POST /pool/clients": "创建邮箱池客户端", "POST /pool/clients/:clientID/key": "复制项目密钥", "PATCH /pool/clients/:clientID": "更新邮箱池客户端", "DELETE /pool/clients/:clientID": "删除邮箱池客户端",
	"PUT /pool/clients/:clientID/policy": "更新项目配额与 Webhook 策略", "POST /pool/clients/:clientID/webhook/test": "发送项目 Webhook 测试事件", "GET /pool/clients/:clientID/webhook/deliveries": "读取项目 Webhook 投递记录", "GET /pool/usage-summary": "读取邮箱池项目用量汇总",
	"GET /accounts/:id/doctor": "读取托管设备六层诊断证据", "POST /accounts/:id/goals/:goal": "执行目标驱动原生自动恢复",
	"GET /receivers": "读取独立收件器列表", "POST /receivers": "新建独立收件器", "PUT /receivers/:id": "更新独立收件器", "DELETE /receivers/:id": "删除独立收件器", "POST /receivers/:id/test": "测试独立收件器连接",
}

func httpOperation(path, method string) string {
	p := strings.TrimSuffix(path, "/")
	for _, prefix := range []string{"/api/v1", "/admin/api/v1"} {
		if i := strings.Index(p, prefix); i >= 0 {
			p = p[i+len(prefix):]
			break
		}
	}
	if op, ok := httpOperations[method+" "+p]; ok {
		return op
	}
	return additionalHTTPOperation(p, method)
}

func newWindowLimiter(limit int, window time.Duration) *windowLimiter {
	return &windowLimiter{
		limit:    limit,
		window:   window,
		maxItems: defaultWindowLimiterMaxItems,
		items:    make(chan struct{}, defaultWindowLimiterMaxItems+windowLimiterShards),
	}
}

func (l *windowLimiter) perShardLimit() int {
	maxItems := l.maxItems
	if maxItems <= 0 {
		maxItems = defaultWindowLimiterMaxItems
	}
	return max(1, maxItems/windowLimiterShards)
}

func (l *windowLimiter) incItemCount() {
	if l.items == nil {
		return
	}
	select {
	case l.items <- struct{}{}:
	default:
	}
}

func (l *windowLimiter) decItemCount() {
	if l.items == nil {
		return
	}
	select {
	case <-l.items:
	default:
	}
}

func (l *windowLimiter) Allow(key string) bool {
	return l.allowAt(key, time.Now()) == 0
}

func (l *windowLimiter) Blocked(key string) bool {
	return l.blockedAt(key, time.Now())
}

func (l *windowLimiter) blockedAt(key string, now time.Time) bool {
	if l == nil {
		return false
	}
	sh := &l.shards[publicShard(key)]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	entry, exists := sh.items[key]
	if !exists || !entry.reset.After(now) {
		return false
	}
	return entry.count >= l.limit
}

func (l *windowLimiter) sweepExpiredLocked(sh *windowLimiterShard, now time.Time) {
	for itemKey, item := range sh.items {
		if !item.reset.After(now) {
			delete(sh.items, itemKey)
			l.decItemCount()
		}
	}
}

func (l *windowLimiter) allowAt(key string, now time.Time) time.Duration {
	sh := &l.shards[publicShard(key)]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.nextCleanup.IsZero() || !now.Before(sh.nextCleanup) {
		l.sweepExpiredLocked(sh, now)
		cleanupInterval := min(l.window, time.Minute)
		if cleanupInterval <= 0 {
			cleanupInterval = time.Minute
		}
		sh.nextCleanup = now.Add(cleanupInterval)
	}
	entry, exists := sh.items[key]
	shardCap := l.perShardLimit()
	evicted := false
	if !exists && len(sh.items) >= shardCap {
		l.sweepExpiredLocked(sh, now)
		if len(sh.items) >= shardCap {
			if l.limit <= 0 {
				return max(l.window, time.Second)
			}
			var oldestKey string
			var oldest limiterEntry
			found := false
			for itemKey, item := range sh.items {
				earlier := item.reset.Before(oldest.reset) || (item.reset.Equal(oldest.reset) && item.seq < oldest.seq)
				if !found || item.count < oldest.count || (item.count == oldest.count && earlier) {
					oldestKey = itemKey
					oldest = item
					found = true
				}
			}
			if !found {
				return max(l.window, time.Second)
			}
			delete(sh.items, oldestKey)
			evicted = true
		}
	}
	if !entry.reset.After(now) {
		sh.seq++
		entry = limiterEntry{reset: now.Add(l.window), seq: sh.seq}
	}
	if entry.count >= l.limit {
		if evicted {
			l.decItemCount()
		}
		return max(entry.reset.Sub(now), time.Millisecond)
	}
	entry.count++
	if sh.items == nil {
		sh.items = make(map[string]limiterEntry)
	}
	sh.items[key] = entry
	if !exists && !evicted {
		l.incItemCount()
	}
	return 0
}

func quietInspection(path string) bool {
	_, route, ok := strings.Cut(path, "/api/v1/")
	if !ok {
		return false
	}
	switch route {
	case "events/recent", "system/metrics", "system/self-check", "system/self-test",
		"system/key-rotation/status", "system/key-rotation/inventory":
		return true
	}
	return false
}

func sampledSuccessPostRoute(fullPath string) bool {
	switch fullPath {
	case "/api/v1/pool/claim",
		"/api/v1/pool/intents",
		"/api/v1/pool/leases/commit",
		"/api/v1/pool/leases/:leaseID/commit",
		"/api/v1/pool/leases/:leaseID/renew",
		"/api/v1/pool/leases/:leaseID/release",
		"/oauth2/v2.0/token":
		return true
	}
	return false
}

func (s *Server) requestContext() gin.HandlerFunc {
	sampler := newRequestSampler()
	return func(c *gin.Context) {
		requestID, err := secure.RandomToken(12)
		if err != nil {
			requestID = "request-id-unavailable"
		}
		c.Set(requestIDKey, requestID)
		c.Request = c.Request.WithContext(domain.WithMailboxRequestID(c.Request.Context(), requestID))
		c.Header("X-Request-ID", requestID)
		started := time.Now()
		c.Next()
		status := c.Writer.Status()
		duration := time.Since(started)
		if c.Request.Method == http.MethodGet && status >= 200 && status < 300 && duration < time.Second && quietInspection(c.FullPath()) {
			return
		}
		operation := httpOperation(c.FullPath(), c.Request.Method)
		if c.FullPath() == "" {
			operation = "访问未匹配路由"
		} else if c.FullPath() == s.cfg.AdminPath+"/assets/*filepath" {
			operation = "读取后台静态资源"
		} else if c.FullPath() == s.cfg.AdminPath || c.FullPath() == s.cfg.AdminPath+"/" || c.FullPath() == "/" {
			operation = "打开后台页面"
		}
		if status >= 200 && status < 400 && duration < time.Second && (operation == "健康检查" || operation == "读取日志" || strings.HasPrefix(c.Request.URL.Path, s.cfg.AdminPath+"/assets/")) {
			return
		}
		isSSE := strings.HasSuffix(c.Request.URL.Path, "/events/stream") ||
			strings.Contains(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream") ||
			strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/event-stream")
		isSlow := !isSSE && duration >= 3*time.Second
		attrs := []any{"method", c.Request.Method, "path", s.redactedRequestPath(c.Request.URL.Path), "status", status, "duration_ms", duration.Milliseconds(), "is_slow", isSlow, "request_id", requestID, "operation", operation}
		// GET collection/status endpoints are sampled per route and main account.
		key := c.FullPath() + " " + c.Request.Method
		if m := routeAccountID.FindStringSubmatch(c.Request.URL.Path); len(m) > 1 {
			key += " " + m[1]
			if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && id > 0 {
				attrs = append(attrs, "account_id", id)
			}
		} else if binding, ok := c.Get(bindingKey); ok {
			if mailbox, ok := binding.(domain.MailboxBinding); ok {
				attrs = append(attrs, "account_id", mailbox.Account.ID, "alias_id", mailbox.Alias.ID)
				key += " " + strconv.FormatInt(mailbox.Account.ID, 10)
			}
		}
		_, pickupReasonPresent := c.Get("pickup_limit_reason")
		pickupBusy := status == http.StatusServiceUnavailable && pickupReasonPresent
		if status == http.StatusTooManyRequests || pickupBusy {
			category := " rate_limited"
			if pickupBusy {
				category = " pickup_busy"
			}
			key = c.FullPath() + category
			if reason, ok := c.Get("pickup_limit_reason"); ok {
				attrs = append(attrs, "limit_reason", reason, "retry_after_ms", c.Writer.Header().Get("X-Retry-After-Ms"))
				key += " " + fmt.Sprint(reason)
			}
		}
		sampledSuccess := status < http.StatusBadRequest && duration < time.Second &&
			(c.Request.Method == http.MethodGet || (c.Request.Method == http.MethodPost && sampledSuccessPostRoute(c.FullPath())))
		if duration < 3*time.Second && (status == http.StatusTooManyRequests || pickupBusy || sampledSuccess) {
			if ok, suppressed := sampler.allow(key, time.Now()); !ok {
				return
			} else if suppressed > 0 {
				attrs = append(attrs, "suppressed_count", suppressed)
			}
		}
		clientCanceled := c.GetBool("client_canceled") || (c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled))
		if pickupBusy {
			s.logger.Warn(operation, attrs...)
		} else if status >= 500 && !clientCanceled {
			s.logger.Error(operation, attrs...)
		} else if status >= 400 && status != http.StatusTooManyRequests && !clientCanceled {
			s.logger.Warn(operation, attrs...)
		} else {
			s.logger.Info(operation, attrs...)
		}
	}
}

func (s *Server) securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		if pathWithin(c.Request.URL.Path, s.cfg.AdminPath) ||
			pathWithin(c.Request.URL.Path, legacyAdminAPIBasePath) {
			c.Header("Cache-Control", "no-store, private")
			c.Header("Pragma", "no-cache")
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		c.Header("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; font-src 'self' data:; connect-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'self'")
		if c.Request.URL.Path == "/inbox/view" || c.Request.URL.Path == "/inbox/view.js" || strings.HasPrefix(c.Request.URL.Path, "/inbox/assets/") {
			c.Header("Content-Security-Policy", publicWebmailCSP)
		}
		c.Next()
	}
}

func sameOrigin(r *http.Request) bool {
	return originFailureReason(r) == ""
}

func originFailureReason(r *http.Request) string {
	if fetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); strings.EqualFold(fetchSite, "cross-site") {
		return loginCSRFFetchSiteCrossSite
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return ""
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" ||
		(!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) ||
		parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return loginCSRFOriginInvalid
	}
	if !strings.EqualFold(parsed.Host, r.Host) {
		return loginCSRFOriginHostMismatch
	}
	return ""
}

func validAPIKey(token string) bool {
	const (
		prefix       = "icm_"
		secretLength = 43
	)
	if !strings.HasPrefix(token, prefix) {
		return false
	}
	if len(token) == len(prefix)+secretLength {
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(token[len(prefix):])
		if err == nil && len(decoded) == 32 {
			return true
		}
	}
	_, _, keyed, ok := secure.InspectDerivedToken(token)
	return ok && keyed
}

// apiKeyAuth authenticates the original Bearer API Key contract. It is kept
// separate from the v2 OTP parser so old clients retain their exact header
// shape and error behavior.
func (s *Server) apiKeyAuth() gin.HandlerFunc {
	return s.apiKeyAuthWithToken(func(c *gin.Context) (string, bool) {
		scheme, token, ok := strings.Cut(c.GetHeader("Authorization"), " ")
		return token, ok && strings.EqualFold(scheme, "Bearer")
	}, false)
}

// recentMailCredential rejects ambiguous credentials before authentication or rate accounting.
func recentMailCredential(r *http.Request) (token string, query bool, ok bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", false, false
	}
	keys, hasQuery := values["api_key"]
	auth, apiKey := r.Header.Values("Authorization"), r.Header.Values("X-API-Key")
	sources := 0
	if len(auth) > 0 {
		sources++
	}
	if len(apiKey) > 0 {
		sources++
	}
	if hasQuery {
		sources++
	}
	if sources != 1 || len(auth) > 1 || len(apiKey) > 1 || hasQuery && len(keys) != 1 {
		return "", false, false
	}
	if hasQuery {
		return keys[0], true, true
	}
	if len(apiKey) == 1 {
		return apiKey[0], false, true
	}
	token, ok = strictBearerToken(r)
	return token, false, ok
}

func (s *Server) apiKeyQueryAuth() gin.HandlerFunc {
	return s.apiKeyAuthWithToken(func(c *gin.Context) (string, bool) {
		token, query, ok := recentMailCredential(c.Request)
		c.Set("recent_mail_query", query)
		return token, ok
	}, true)
}

func (s *Server) apiKeyAuthWithToken(
	tokenFromRequest func(*gin.Context) (string, bool),
	allowDirectLinkToken bool,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		token, ok := tokenFromRequest(c)
		if !ok || !validAPIKey(token) {
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "API Key 无效")
			c.Abort()
			return
		}
		binding, err := s.mailboxBindingForToken(c, token, allowDirectLinkToken)
		if s.writeColdAuthError(c, err) {
			return
		}
		if errors.Is(err, store.ErrNotFound) || (err == nil && (!binding.Alias.Enabled || !binding.Account.Enabled)) {
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "API Key 无效")
			c.Abort()
			return
		}
		if err != nil {
			s.logger.Error("查询 API Key 绑定失败", "error", err, "request_id", requestID(c))
			s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "数据库暂不可用")
			c.Abort()
			return
		}
		c.Set(bindingKey, binding)
		if c.GetBool("recent_mail_raw_query") {
			c.Header("Deprecation", "true")
			c.Header("Sunset", "Tue, 05 Jan 2027 00:00:00 GMT")
		}
		c.Next()
	}
}

func (s *Server) mailboxBindingForToken(c *gin.Context, token string, allowDirectLinkToken bool) (domain.MailboxBinding, error) {
	coldGate := s.coldAuthGateFunc(c)
	if allowDirectLinkToken && s.cipher != nil {
		if aliasID, candidate := secure.RecentMailTokenAliasID(token); candidate {
			alias, err := s.store.GetAliasAuthMetaWithColdGate(c.Request.Context(), aliasID, coldGate)
			switch {
			case err == nil && alias.CredentialMode == domain.AliasCredentialModeV2 &&
				s.cipher.VerifyRecentMailToken(token, aliasID, alias.APIKeyHash):
				return s.store.GetMailboxBindingByAPIKeyHashWithColdGate(c.Request.Context(), alias.APIKeyHash, coldGate)
			case err != nil && !errors.Is(err, store.ErrNotFound):
				return domain.MailboxBinding{}, err
			}
		}
		if aliasID, candidate := secure.DirectLinkTokenAliasID(token); candidate {
			alias, err := s.store.GetAliasAuthMetaWithColdGate(c.Request.Context(), aliasID, coldGate)
			switch {
			case err == nil && alias.CredentialMode == domain.AliasCredentialModeLegacy &&
				s.cipher.VerifyDirectLinkToken(token, aliasID, alias.APIKeyHash):
				return s.store.GetMailboxBindingByAPIKeyHashWithColdGate(c.Request.Context(), alias.APIKeyHash, coldGate)
			case err != nil && !errors.Is(err, store.ErrNotFound):
				return domain.MailboxBinding{}, err
			}
		}
	}
	if c.GetBool("recent_mail_query") {
		if !s.cfg.AllowRawAPIKeyInQuery {
			return domain.MailboxBinding{}, store.ErrNotFound
		}
		c.Set("recent_mail_raw_query", true)
	}
	return s.store.GetMailboxBindingByAPIKeyHashWithColdGate(c.Request.Context(), secure.HashToken(token), coldGate)
}

func mustSession(c *gin.Context) domain.Session {
	value, _ := c.Get(sessionKey)
	session, _ := value.(domain.Session)
	return session
}

func mustBinding(c *gin.Context) domain.MailboxBinding {
	value, _ := c.Get(bindingKey)
	binding, _ := value.(domain.MailboxBinding)
	return binding
}

func requestID(c *gin.Context) string {
	value, _ := c.Get(requestIDKey)
	requestID, _ := value.(string)
	return requestID
}

// writeErrorEnvelope is the single writer for the API error contract:
// {"error":{"code","message","request_id"[,"details"]}}. Every error
// response in the server goes through here (wave15 contract freeze);
// OAuth2 token errors and HTML error pages are the documented
// exceptions and keep their own shapes.
func writeErrorEnvelope(c *gin.Context, status int, code, message string, details gin.H) {
	writeErrorEnvelopeEx(c, status, code, message, errorEnvelopeOptions{Details: details})
}

// errorEnvelopeOptions covers the documented envelope extensions:
// Details lands at error.details; ErrorExtra merges extra keys into
// the error object (e.g. error.account_action diagnostics); Data adds
// a top-level "data" sibling for the two hybrid responses whose
// clients read state alongside the error; Abort uses
// AbortWithStatusJSON for middleware-style rejections.
type errorEnvelopeOptions struct {
	Details    gin.H
	ErrorExtra gin.H
	Data       any
	Abort      bool
}

func writeErrorEnvelopeEx(c *gin.Context, status int, code, message string, opts errorEnvelopeOptions) {
	msgZH, msgEN := localizeAPIErrorMessage(code, message)
	outMsg := message
	if requestPrefersEnglish(c) {
		outMsg = msgEN
	}
	errBody := gin.H{
		"code":       code,
		"message":    outMsg,
		"message_zh": msgZH,
		"message_en": msgEN,
		"request_id": requestID(c),
	}
	if opts.Details != nil {
		errBody["details"] = opts.Details
	}
	for key, value := range opts.ErrorExtra {
		errBody[key] = value
	}
	body := gin.H{"error": errBody}
	if opts.Data != nil {
		body["data"] = opts.Data
	}
	if opts.Abort {
		c.AbortWithStatusJSON(status, body)
		return
	}
	c.JSON(status, body)
}

func (s *Server) writeAPIError(c *gin.Context, status int, code, message string) {
	if status == http.StatusUnauthorized && s.enforcePublicAuthFailureLimit(c) {
		return
	}
	writeErrorEnvelope(c, status, code, message, nil)
}
