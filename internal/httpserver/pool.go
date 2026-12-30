package httpserver

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func poolNoStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Next()
}

func (s *Server) poolAuth() gin.HandlerFunc {
	return s.poolAuthWith(nil)
}

func (s *Server) authenticatePoolRequest(c *gin.Context, token string) (store.PoolClient, error) {
	return s.store.AuthenticatePoolClientWithColdGate(c.Request.Context(), token, s.coldAuthGateFunc(c))
}

func (s *Server) poolAuthWith(authenticate func(context.Context, string) (store.PoolClient, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		token, ok := strictBearerToken(c.Request)
		var client store.PoolClient
		err := store.ErrNotFound
		if ok && strings.HasPrefix(token, "pool_") {
			if authenticate != nil {
				client, err = authenticate(c.Request.Context(), token)
			} else {
				client, err = s.authenticatePoolRequest(c, token)
			}
			if s.writeColdAuthError(c, err) {
				return
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			if retry := s.externalAPILimiter.allowAt(c.ClientIP(), s.now()); retry > 0 {
				c.Header("Retry-After", strconv.FormatInt(retrySeconds(retry), 10))
				s.writeAPIError(c, 429, "RATE_LIMITED", "请求过于频繁")
				c.Abort()
				return
			}
			s.writeAPIError(c, 401, "INVALID_POOL_KEY", "项目 Key 无效")
			c.Abort()
			return
		}
		if errors.Is(err, store.ErrPoolClientExpired) {
			s.writeAPIError(c, 401, "POOL_KEY_EXPIRED", "项目 Key 已过期")
			c.Abort()
			return
		}
		if err != nil {
			s.poolError(c, err)
			c.Abort()
			return
		}
		pickup := c.Request.Method == http.MethodGet && c.FullPath() == "/api/v1/pool/leases/:leaseID/code"
		if !pickup {
			lifecycleOp := false
			if c.Request.Method == http.MethodPost {
				switch c.FullPath() {
				case "/api/v1/pool/leases/:leaseID/commit", "/api/v1/pool/leases/commit",
					"/api/v1/pool/leases/:leaseID/release", "/api/v1/pool/leases/:leaseID/renew":
					lifecycleOp = true
				}
			}
			if allowed, retry := s.allowPoolClientRequest(client, lifecycleOp); !allowed {
				c.Header("Retry-After", strconv.FormatInt(retrySeconds(retry), 10))
				millis := max(1, (retry+time.Millisecond-1)/time.Millisecond)
				c.Header("X-Retry-After-Ms", strconv.FormatInt(int64(millis), 10))
				c.Header("X-RateLimit-Reason", "pool_client_rate")
				s.writeAPIError(c, 429, "RATE_LIMITED", "该项目 Key 请求频率已达上限")
				c.Abort()
				return
			}
		}
		c.Set("pool_client", client)
		c.Next()
	}
}

func poolClient(c *gin.Context) store.PoolClient { return c.MustGet("pool_client").(store.PoolClient) }

func (s *Server) registerPoolRoutes(api *gin.RouterGroup) {
	api.Use(s.publicRateLimit("pool"))
	api.Use(s.credentialRotationReadGuard())
	api.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })
	// Upstream reads must not hold the pool-wide mutation lock while waiting.
	api.GET("/leases/:leaseID/code", s.poolAuth(), s.poolLeaseCode)
	api.Use(s.poolAuth())
	api.GET("/capabilities", poolNoStore, func(c *gin.Context) {
		c.JSON(200, gin.H{"data": gin.H{"batch_commit_max": 50}})
	})
	api.GET("/leases", poolNoStore, s.poolListLeases)
	api.GET("/leases/:leaseID", poolNoStore, s.poolGetLease)
	api.POST("/claim", s.poolClaim)
	api.POST("/intents", s.poolCreateIntent)
	api.GET("/intents/:intent_id", s.poolGetIntent)
	api.POST("/leases/commit", poolNoStore, s.poolCommitLeases)
	api.POST("/leases/:leaseID/commit", poolNoStore, s.poolLeaseAction("commit", false))
	api.POST("/leases/:leaseID/release", s.poolLeaseAction("release", false))
	api.POST("/leases/:leaseID/renew", poolNoStore, s.poolLeaseAction("renew", false))
}

func (s *Server) registerAdminPoolRoutes(api *gin.RouterGroup) {
	api.GET("/accounts", poolNoStore, s.adminPoolAccounts)
	api.PUT("/accounts/:id", poolNoStore, s.adminSetPoolAccount)
	api.POST("/accounts/:id/enroll-missing", poolNoStore, s.adminEnrollAccountMissingPoolAliases)
	api.POST("/accounts/auto-enroll-all", poolNoStore, s.adminEnableAllPoolAccountsAutoEnroll)
	api.GET("/members", poolNoStore, s.adminPoolMembers)
	api.POST("/members", poolNoStore, s.adminEnrollPoolMembers)
	api.PATCH("/members/:id", poolNoStore, s.adminSetPoolMember)
	api.GET("/leases", poolNoStore, s.adminPoolLeases)
	api.POST("/leases/:leaseID/release", s.poolLeaseAction("release", true))
	api.POST("/leases/:leaseID/commit", poolNoStore, s.poolLeaseAction("commit", true))
	api.GET("/clients", poolNoStore, s.adminPoolClients)
	api.POST("/clients", poolNoStore, s.adminCreatePoolClient)
	api.PATCH("/clients/:clientID", poolNoStore, s.adminUpdatePoolClient)
	api.POST("/clients/:clientID/key", poolNoStore, s.adminIssuePoolClientKey)
	api.DELETE("/clients/:clientID", poolNoStore, s.adminDeletePoolClient)
	api.PUT("/clients/:clientID/policy", poolNoStore, s.adminUpdatePoolClientPolicy)
	api.POST("/clients/:clientID/webhook/test", s.adminTestPoolClientWebhook)
	api.GET("/clients/:clientID/webhook/deliveries", s.adminListPoolClientWebhookDeliveries)
	api.GET("/webhooks/deliveries", s.adminWebhookDeliveries)
	api.POST("/webhooks/deliveries/:id/replay", s.adminReplayWebhookDelivery)
	api.GET("/usage-summary", s.adminPoolUsageSummary)
	api.GET("/usage-summary.csv", s.adminPoolUsageCSV)
	api.GET("/intents/stats", s.adminPoolIntentStats)
	api.GET("/commercial-report", s.adminPoolCommercialReport)
	api.GET("/projects/:clientID/mailboxes", poolNoStore, s.adminPoolProjectMailboxes)
	api.POST("/projects/:clientID/mailboxes", poolNoStore, s.adminLinkPoolProjectMailboxes)
	api.POST("/projects/:clientID/mailboxes/claim", poolNoStore, s.adminClaimPoolProjectMailboxes)
	api.DELETE("/projects/:clientID/mailboxes/:aliasID", s.adminUnlinkPoolProjectMailbox)
}

func (s *Server) poolError(c *gin.Context, err error) {
	status, code, message := 503, "POOL_UNAVAILABLE", "邮箱池暂不可用"
	switch {
	case errors.Is(err, store.ErrPoolBusy):
		c.Header("Retry-After", "1")
		status, code, message = http.StatusServiceUnavailable, "POOL_BUSY", "邮箱池并发繁忙，请稍后重试"
	case errors.Is(err, store.ErrPoolInput):
		status, code, message = 400, "INVALID_POOL_REQUEST", "请检查数量、项目名称、领取时间和请求编号"
	case errors.Is(err, store.ErrNotFound):
		status, code, message = 404, "NOT_FOUND", "记录不存在"
	case errors.Is(err, store.ErrPoolEmpty):
		status, code, message = 409, "POOL_EMPTY", "空闲邮箱数量不足"
	case errors.Is(err, store.ErrPoolQuotaExceeded):
		status, code, message = 429, "POOL_QUOTA_EXCEEDED", "该项目每日领取额度或并发活跃租约数已达上限"
	case errors.Is(err, store.ErrPoolClientUnauthorized):
		status, code, message = http.StatusUnauthorized, "INVALID_POOL_KEY", "项目 Key 无效"
	case errors.Is(err, store.ErrPoolClientExpired):
		status, code, message = 401, "POOL_KEY_EXPIRED", "项目 Key 已过期"
	case errors.Is(err, store.ErrPoolRequestConflict):
		status, code, message = 409, "IDEMPOTENCY_CONFLICT", "请求编号已用于其他参数，请使用原参数重试"
	case errors.Is(err, store.ErrPoolConflict):
		status, code, message = 409, "POOL_CONFLICT", "邮箱状态已变化，请刷新后操作"
	case errors.Is(err, store.ErrPoolClientHasLeases):
		status, code, message = 409, "POOL_CLIENT_HAS_LEASES", "项目仍有分配记录，请先释放或结束租约"
	case errors.Is(err, store.ErrPoolKeyNotStored):
		status, code, message = 409, "POOL_KEY_NOT_STORED", "旧项目没有保存密钥原文。请使用「轮换密钥」生成可复制的新密钥，轮换后旧密钥会立即失效。"
	case errors.Is(err, store.ErrPoolClosed):
		status, code, message = 409, "LEASE_CLOSED", "领取已结束或到期"
	case errors.Is(err, store.ErrPublicationDraining):
		status, code, message = 409, "CREDENTIAL_ROTATION_IN_PROGRESS", "凭据更新正在进行，请稍后重试"
	default:
		s.logger.Error("邮箱池操作失败", "error", err, "request_id", requestID(c))
	}
	s.writeAPIError(c, status, code, message)
}

func poolPagination(c *gin.Context) (int, int) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	if offset > 1000000 {
		offset = 1000000
	}
	return limit, offset
}

type poolClaimStore interface {
	ClaimPool(ctx context.Context, clientID string, input store.PoolClaim) ([]store.PoolLease, error)
	PoolLeaseAliases(ctx context.Context, leases []store.PoolLease) (map[int64]domain.Alias, error)
	NotifyPoolMaintenance()
}

var poolClaimStoreOverrides sync.Map

func (s *Server) claimStore() poolClaimStore {
	if s != nil {
		if override, ok := poolClaimStoreOverrides.Load(s); ok {
			return override.(poolClaimStore)
		}
		return s.store
	}
	return nil
}

func (s *Server) poolClaim(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	client := poolClient(c)
	defaultTTL := 1800
	if client.Mode == store.PoolClientModeShared {
		defaultTTL = 0
	}
	input := store.PoolClaim{Count: 1, TTLSeconds: defaultTTL}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	clientID := client.ID
	input.TokenHash = client.TokenHash
	input.Mode = client.Mode
	claimStore := s.claimStore()
	var (
		leases       []store.PoolLease
		err          error
		finishDrains []func()
	)
	releaseDrains := func() {
		for i := len(finishDrains) - 1; i >= 0; i-- {
			finishDrains[i]()
		}
		finishDrains = nil
	}
	defer releaseDrains()
	drainedScopes := make(map[string]struct{})
	for attempt := 0; attempt < 3; attempt++ {
		leases, err = claimStore.ClaimPool(c.Request.Context(), clientID, input)
		var busyErr *store.PoolAliasPublishBusyError
		if errors.As(err, &busyErr) && busyErr.AliasID > 0 && attempt < 2 {
			scope := "alias:" + strconv.FormatInt(busyErr.AliasID, 10)
			if _, already := drainedScopes[scope]; already {
				if waitErr := s.waitPublicationDrain(c.Request.Context(), scope); waitErr != nil {
					err = waitErr
					break
				}
				continue
			}
			finishDrain, drained := s.drainCredentialPublicationScopes(c, false, scope)
			if !drained {
				return
			}
			drainedScopes[scope] = struct{}{}
			finishDrains = append(finishDrains, finishDrain)
			continue
		}
		break
	}
	releaseDrains()
	if err != nil {
		s.poolError(c, err)
		return
	}
	aliases, err := claimStore.PoolLeaseAliases(c.Request.Context(), leases)
	if err != nil {
		s.poolError(c, err)
		return
	}
	result := make([]gin.H, 0, len(leases))
	for _, lease := range leases {
		v, err := s.poolLeasePayloadWithAlias(c, lease, aliases[lease.AliasID])
		if err != nil {
			s.poolError(c, err)
			return
		}
		result = append(result, v)
	}
	if s.armAccount != nil || s.prewarmAccount != nil {
		armed := make(map[int64]bool)
		for _, alias := range aliases {
			if id := alias.AccountID; id > 0 && !armed[id] {
				armed[id] = true
				if s.armAccount != nil {
					s.armAccount(id, 90*time.Second)
				}
				if s.prewarmAccount != nil {
					s.prewarmAccount(id)
				}
			}
		}
	}
	claimStore.NotifyPoolMaintenance()
	s.invalidateDashboardSummaryCache()
	s.audit(c, nil, poolClient(c).Project, "pool_claim", "pool_request", input.RequestID, "success", "")
	c.Set(publicationCommittedKey, true)
	c.JSON(200, gin.H{"data": gin.H{"leases": result}})
}

func (s *Server) poolLeasePayload(c *gin.Context, lease store.PoolLease) (gin.H, error) {
	aliases, err := s.store.PoolLeaseAliases(c.Request.Context(), []store.PoolLease{lease})
	if err != nil {
		return nil, err
	}
	return s.poolLeasePayloadWithAlias(c, lease, aliases[lease.AliasID])
}

func (s *Server) poolLeasePayloadWithAlias(c *gin.Context, lease store.PoolLease, alias domain.Alias) (gin.H, error) {
	if strings.TrimSpace(lease.GroupName) != "" {
		lease.GroupLabel = lease.GroupName
		lease.GroupLabelEN = lease.GroupName
	} else {
		lease.GroupLabel = "公共默认池"
		lease.GroupLabelEN = "Default Shared Pool"
	}
	result := gin.H{"lease": lease}
	if lease.AliasID == 0 || lease.State != "used" && (lease.State != "leased" || !s.now().Before(lease.ExpiresAt)) {
		return result, nil
	}
	if !alias.Enabled || alias.AccountDisabled || alias.CredentialMode != domain.AliasCredentialModeV2 {
		return result, nil
	}
	if strings.TrimSpace(alias.GroupName) != "" {
		lease.GroupName = alias.GroupName
		lease.GroupLabel = alias.GroupName
		lease.GroupLabelEN = alias.GroupName
		result["lease"] = lease
	}
	if lease.LeaseMode == store.PoolClientModeShared {
		if s.cipher == nil {
			return nil, errors.New("cipher unavailable for shared project otp token")
		}
		projectToken, err := s.cipher.ProjectOTPToken(alias.ID, alias.APIKeyHash, lease.ClientID)
		if err != nil {
			return nil, err
		}
		projectOTPPath := (&url.URL{Path: "/api/v1/otp", RawQuery: (url.Values{"token": {projectToken}}).Encode()}).String()
		s.rememberPublicationAlias(c, alias)
		s.rememberPublicationLease(c, lease)
		result["mailbox"] = gin.H{
			"alias_id":           alias.ID,
			"email":              alias.Address,
			"credential_version": alias.CredentialVersion,
			"otp_path":           projectOTPPath,
			"code_path":          "/api/v1/pool/leases/" + lease.ID + "/code",
		}
		return result, nil
	}
	dto, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		return nil, err
	}
	s.rememberPublicationAlias(c, alias)
	s.rememberPublicationLease(c, lease)
	result["mailbox"] = gin.H{"alias_id": alias.ID, "email": alias.Address, "api_key": dto.APIKey,
		"imap_password": dto.IMAPPassword, "client_id": dto.ClientID, "refresh_token": dto.RefreshToken,
		"credential_version": dto.CredentialVersion, "otp_path": dto.OTPURLPath,
		"code_path": "/api/v1/pool/leases/" + lease.ID + "/code", "oauth_token_path": "/oauth2/v2.0/token",
		"imap_host": s.cfg.PublicIMAPServerName, "imap_port": 1993, "imap_tls": true}
	return result, nil
}

func (s *Server) poolListLeases(c *gin.Context) {
	limit, offset := poolPagination(c)
	page, err := s.store.ListPoolLeasesWithOptions(c.Request.Context(), poolClient(c).ID, c.Query("state"), limit, offset, c.Query("include_orphaned") == "true" || c.Query("include_retired") == "true")
	if err != nil {
		s.poolError(c, err)
		return
	}
	c.JSON(200, gin.H{"data": page})
}

func (s *Server) poolGetLease(c *gin.Context) {
	v, err := s.store.GetPoolLease(c.Request.Context(), c.Param("leaseID"), poolClient(c).ID)
	if err != nil {
		s.poolError(c, err)
		return
	}
	result, err := s.poolLeasePayload(c, v)
	if err != nil {
		s.poolError(c, err)
		return
	}
	c.JSON(200, gin.H{"data": result})
}

func (s *Server) poolLeaseAction(action string, admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		clientID := ""
		actor := ""
		var adminID *int64
		if admin {
			session := mustSession(c)
			actor = session.Username
			adminID = &session.AdminID
		} else {
			clientID = poolClient(c).ID
			actor = poolClient(c).Project
		}
		input := struct {
			TTLSeconds int `json:"ttl_seconds"`
		}{TTLSeconds: 1800}
		if action == "renew" && !decodeAdminAPIJSON(c, &input) {
			return
		}
		leaseID := c.Param("leaseID")
		if action == "release" || action == "expire" {
			aliasID, state, inspectErr := s.store.InspectPoolLeaseAliasID(c.Request.Context(), clientID, leaseID)
			if inspectErr != nil {
				s.poolError(c, inspectErr)
				return
			}
			if state == "leased" && aliasID > 0 {
				finishDrain, drained := s.drainCredentialPublicationScopes(c, admin, "alias:"+strconv.FormatInt(aliasID, 10))
				if !drained {
					return
				}
				defer finishDrain()
			}
		}
		v, err := s.store.ActPoolLease(c.Request.Context(), leaseID, clientID, action, input.TTLSeconds)
		if err != nil {
			s.poolError(c, err)
			return
		}
		if action == "release" || action == "expire" {
			c.Set(publicationCommittedKey, true)
		}
		s.store.NotifyPoolMaintenance()
		auditAction := action
		if admin && action == "release" && v.State == "retired" {
			auditAction = "retire"
		}
		s.invalidateDashboardSummaryCache()
		s.audit(c, adminID, actor, "pool_"+auditAction, "pool_lease", v.ID, "success", "")
		c.JSON(200, gin.H{"data": v})
	}
}

func (s *Server) poolLeaseCode(c *gin.Context) {
	v, err := s.store.GetPoolLease(c.Request.Context(), c.Param("leaseID"), poolClient(c).ID)
	if err != nil {
		s.poolError(c, err)
		return
	}
	if v.AliasID == 0 || v.State != "used" && (v.State != "leased" || !s.now().Before(v.ExpiresAt)) {
		s.poolError(c, store.ErrPoolClosed)
		return
	}
	alias, err := s.getAliasLightCached(c.Request.Context(), v.AliasID)
	if err != nil {
		s.poolError(c, err)
		return
	}
	account, err := s.getAccountLightCached(c.Request.Context(), alias.AccountID)
	if err != nil {
		s.poolError(c, err)
		return
	}
	if !alias.Enabled || !account.Enabled {
		s.poolError(c, store.ErrPoolClosed)
		return
	}
	s.rememberPublicationAlias(c, alias)
	s.rememberPublicationLease(c, v)
	after := v.CreatedAt
	if raw := c.Query("after"); raw != "" {
		parsed, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			s.poolError(c, store.ErrPoolInput)
			return
		}
		if parsed.After(after) {
			after = parsed
		}
	}
	wait, err := poolCodeWait(c)
	if err != nil {
		s.poolError(c, err)
		return
	}
	waiting := wait > 0 && s.sharedMailboxReceiver && s.mailboxChanges != nil
	release, ok := s.beginMailboxPickupMode(c, account.ID, alias.ID, waiting)
	if !ok {
		return
	}
	defer release()
	if publicSilentRateLimited(c) {
		s.writePoolCodeIfReady(c, v, alias, account, after, true)
		return
	}
	waitCtx := c.Request.Context()
	if wait > 0 {
		if s.armAccount != nil {
			s.armAccount(account.ID, max(90*time.Second, wait*2))
		}
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(waitCtx, wait)
		defer cancel()
	}
	if s.demandAliasSync != nil {
		if err := s.syncDemandMailbox(waitCtx, alias.ID, account.ID); err != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			if wait > 0 && waitCtx.Err() != nil {
				s.writePoolCodeIfReady(c, v, alias, account, after, true)
				return
			}
			c.Header("Retry-After", "3")
			s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "本次按需取件尚未完成，请稍后刷新取件地址")
			return
		}
	} else {
		s.requestMailboxSync(alias.AccountID, s.now())
	}
	var lastClosedChanged <-chan struct{}
	for {
		if c.Request.Context().Err() != nil {
			return
		}
		var changed <-chan struct{}
		var nextCheck time.Duration
		if wait > 0 && s.mailboxChanges != nil && s.demandAliasSync != nil && waitCtx.Err() == nil {
			// Subscribe before checking the archive to avoid a lost commit between
			// the local read and the start of the wait.
			changed, nextCheck = s.mailboxChanges(account.ID)
			if changed != nil && changed == lastClosedChanged {
				changed = nil
			}
		}
		if s.writePoolCodeIfReady(c, v, alias, account, after, changed == nil) {
			return
		}
		// A defensive floor also bounds a stale or custom notification hook.
		timer := time.NewTimer(max(nextCheck, 50*time.Millisecond))
		resume := s.suspendPickupExecutionSlot(c)
		wokeByChange := false
		select {
		case <-waitCtx.Done():
		case <-changed:
			wokeByChange = true
			lastClosedChanged = changed
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		if waitCtx.Err() != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			if !s.resumePickupExecutionSlot(c, resume) {
				return
			}
			continue
		}
		if !s.resumePickupExecutionSlot(c, resume) {
			return
		}
		if wokeByChange {
			// A mailbox change already committed to the archive; re-read directly
			// instead of triggering a redundant demand sync storm.
			continue
		}
		if err := s.syncDemandMailbox(waitCtx, alias.ID, account.ID); err != nil {
			if waitCtx.Err() != nil && c.Request.Context().Err() == nil {
				s.writePoolCodeIfReady(c, v, alias, account, after, true)
			} else if c.Request.Context().Err() == nil {
				c.Header("Retry-After", "3")
				s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "本次按需取件尚未完成，请稍后刷新取件地址")
			}
			return
		}
	}
}

func poolCodeWait(c *gin.Context) (time.Duration, error) {
	values, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		return 0, store.ErrPoolInput
	}
	raw, exists := values["wait_seconds"]
	if !exists {
		return 0, nil
	}
	if len(raw) != 1 || raw[0] == "" || strings.Trim(raw[0], "0123456789") != "" {
		return 0, store.ErrPoolInput
	}
	seconds, err := strconv.Atoi(raw[0])
	if err != nil || seconds > 15 {
		return 0, store.ErrPoolInput
	}
	return time.Duration(seconds) * time.Second, nil
}

func (s *Server) writePoolCodeIfReady(c *gin.Context, v store.PoolLease, alias domain.Alias, account domain.Account, after time.Time, final bool) bool {
	// Revalidate after the network wait, then serialize only the local response
	// against pool key rotation and lease changes.
	s.credentialRotationMu.RLock()
	defer s.credentialRotationMu.RUnlock()
	token, _ := strictBearerToken(c.Request)
	currentClient, err := s.authenticatePoolRequest(c, token)
	if s.writeColdAuthError(c, err) {
		return true
	}
	if errors.Is(err, store.ErrNotFound) || err == nil && currentClient.ID != poolClient(c).ID {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_POOL_KEY", "项目 Key 已更新或停用")
		return true
	}
	if err != nil {
		s.poolError(c, err)
		return true
	}
	currentLease, err := s.store.GetPoolLease(c.Request.Context(), v.ID, currentClient.ID)
	if err != nil || currentLease.AliasID != alias.ID || currentLease.State != "used" && (currentLease.State != "leased" || !s.now().Before(currentLease.ExpiresAt)) {
		s.poolError(c, store.ErrPoolClosed)
		return true
	}
	currentAlias, aliasErr := s.getAliasLightCached(c.Request.Context(), alias.ID)
	currentAccount, accountErr := s.getAccountLightCached(c.Request.Context(), alias.AccountID)
	if aliasErr != nil || accountErr != nil || !currentAlias.Enabled || !currentAccount.Enabled || currentAlias.AccountID != account.ID {
		s.poolError(c, store.ErrPoolClosed)
		return true
	}
	filter := store.OTPQueryFilter{
		After:                &after,
		ProjectSenderFilter:  currentClient.SenderFilter,
		ProjectSubjectFilter: currentClient.SubjectFilter,
		SenderFilter:         strings.TrimSpace(c.Query("sender")),
		SubjectFilter:        mergeQueryFilter(c.Query("subject"), c.Query("keyword")),
		Tag:                  strings.TrimPrefix(strings.TrimSpace(c.Query("tag")), "+"),
		Limit:                1,
	}
	if filter.Tag == "" {
		if rawTo := strings.TrimSpace(c.Query("to")); rawTo != "" {
			filter.Tag = extractSubaddressTag(currentAlias.Address, rawTo)
		}
	}
	record, err := s.store.GetLatestAliasOTPFiltered(c.Request.Context(), alias.ID, currentAlias.Address, filter)
	if errors.Is(err, store.ErrNotFound) {
		if final {
			c.JSON(200, gin.H{"data": gin.H{"success": false, "code": "no_code", "retryable": true, "email": alias.Address}})
		}
		return final
	}
	if err != nil {
		s.poolError(c, err)
		return true
	}
	s.store.RecordMailJourneyOTPPicked(alias.ID, []domain.OTPRecord{record}, s.now().UTC())
	c.JSON(200, gin.H{"data": gin.H{"success": true, "otp": record.OTP, "time": record.Time.UTC().Format(time.RFC3339Nano), "email": alias.Address}})
	return true
}

func (s *Server) adminPoolAccounts(c *gin.Context) {
	if _, ok := adminListSort(c, "pool/accounts"); !ok {
		return
	}
	rows, err := s.store.ListPoolAccounts(c.Request.Context())
	if err != nil {
		s.poolError(c, err)
		return
	}
	var schedules map[int64]domain.AliasCreationSchedule
	if s.autoCreate != nil && len(rows) > 0 {
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.AccountID)
		}
		if batch, ok := s.autoCreate.(interface {
			GetSchedules(context.Context, []int64) (map[int64]domain.AliasCreationSchedule, error)
		}); ok {
			schedules, err = batch.GetSchedules(c.Request.Context(), ids)
		} else {
			schedules, err = s.store.ListAliasCreationSchedulesByAccountIDs(c.Request.Context(), ids)
		}
		if err != nil {
			s.poolError(c, err)
			return
		}
	}
	result := make([]gin.H, 0, len(rows))
	for _, v := range rows {
		row := gin.H{
			"account_id":          v.AccountID,
			"email":               v.Email,
			"enabled":             v.Enabled,
			"auto_enroll":         v.AutoEnroll,
			"target":              v.Target,
			"available":           v.Available,
			"used":                v.Used,
			"leased":              v.Leased,
			"paused":              v.Paused,
			"suspended":           v.Suspended,
			"in_pool_total":       v.InPoolTotal,
			"total_aliases":       v.TotalAliases,
			"unenrolled_eligible": v.UnenrolledEligible,
		}
		if s.autoCreate != nil {
			schedule := schedules[v.AccountID]
			row["auto_create"] = schedule.Enabled
			row["next_run_at"] = schedule.NextRunAt
			row["last_error"] = schedule.LastError
			row["creation_status"] = adminAPIAutoCreationFromSchedule(schedule, "").Status
		}
		result = append(result, row)
	}
	c.JSON(200, gin.H{"data": result})
}

func (s *Server) adminSetPoolAccount(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input struct {
		AutoEnroll     bool  `json:"auto_enroll"`
		Target         int   `json:"target"`
		EnrollExisting *bool `json:"enroll_existing"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	enrollExisting := true
	if input.EnrollExisting != nil {
		enrollExisting = *input.EnrollExisting
	}
	enrolled, err := s.store.SetPoolAccountAndEnroll(c.Request.Context(), id, input.AutoEnroll, input.Target, enrollExisting)
	if err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_settings", "account", strconv.FormatInt(id, 10), "success", strconv.Itoa(enrolled))
	c.JSON(200, gin.H{"data": gin.H{"saved": true, "enrolled_count": enrolled}})
}

func (s *Server) adminEnrollAccountMissingPoolAliases(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	enrolled, err := s.store.EnrollAccountUnenrolledPoolAliases(c.Request.Context(), id)
	if err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_enroll_missing", "account", strconv.FormatInt(id, 10), "success", strconv.Itoa(enrolled))
	c.JSON(200, gin.H{"data": gin.H{"account_id": id, "enrolled_count": enrolled}})
}

func (s *Server) adminEnableAllPoolAccountsAutoEnroll(c *gin.Context) {
	accountsUpdated, aliasesEnrolled, err := s.store.EnableAllPoolAccountsAutoEnroll(c.Request.Context())
	if err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_auto_enroll_all", "pool", "", "success", strconv.Itoa(accountsUpdated)+":"+strconv.Itoa(aliasesEnrolled))
	c.JSON(200, gin.H{"data": gin.H{"accounts_updated": accountsUpdated, "enrolled_count": aliasesEnrolled}})
}

func (s *Server) adminPoolMembers(c *gin.Context) {
	if _, ok := adminListSort(c, "pool/members"); !ok {
		return
	}
	limit, offset := poolPagination(c)
	page, err := s.store.ListPoolMembers(c.Request.Context(), c.Query("state"), c.Query("q"), limit, offset)
	if err != nil {
		s.poolError(c, err)
		return
	}
	c.JSON(200, gin.H{"data": page})
}
func (s *Server) adminPoolLeases(c *gin.Context) {
	if _, ok := adminListSort(c, "pool/leases"); !ok {
		return
	}
	limit, offset := poolPagination(c)
	rawIncludeReleased := strings.TrimSpace(c.Query("include_released"))
	includeReleased := rawIncludeReleased != "false" && rawIncludeReleased != "0"
	includeOrphaned := c.Query("include_orphaned") == "true" || c.Query("include_retired") == "true"
	page, err := s.store.ListPoolLeasesFiltered(c.Request.Context(), c.Query("client_id"), c.Query("state"), limit, offset, includeReleased, includeOrphaned)
	if err != nil {
		s.poolError(c, err)
		return
	}
	c.JSON(200, gin.H{"data": page})
}
func (s *Server) adminEnrollPoolMembers(c *gin.Context) {
	var input struct {
		AliasIDs []int64 `json:"alias_ids"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if err := s.store.EnrollPoolAliases(c.Request.Context(), input.AliasIDs); err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_enroll", "pool", "", "success", strconv.Itoa(len(input.AliasIDs)))
	c.JSON(200, gin.H{"data": gin.H{"saved": true}})
}
func (s *Server) adminSetPoolMember(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input struct {
		State string `json:"state"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if err := s.store.SetPoolMember(c.Request.Context(), id, input.State); err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_member_update", "alias", strconv.FormatInt(id, 10), "success", input.State)
	c.JSON(200, gin.H{"data": gin.H{"saved": true}})
}
func (s *Server) adminPoolClients(c *gin.Context) {
	if _, ok := adminListSort(c, "pool/clients"); !ok {
		return
	}
	rows, err := s.store.ListPoolClients(c.Request.Context())
	if err != nil {
		s.poolError(c, err)
		return
	}
	c.JSON(200, gin.H{"data": rows})
}
func (s *Server) adminCreatePoolClient(c *gin.Context) {
	var input struct {
		Project       string `json:"project"`
		Mode          string `json:"mode"`
		SenderFilter  string `json:"sender_filter"`
		SubjectFilter string `json:"subject_filter"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	client, token, err := s.store.CreatePoolClientWithRulesAndMode(c.Request.Context(), input.Project, input.SenderFilter, input.SubjectFilter, input.Mode)
	if err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_client_create", "pool_client", client.ID, "success", "")
	c.JSON(201, gin.H{"data": gin.H{"client": client, "api_key": token}})
}
func (s *Server) adminUpdatePoolClient(c *gin.Context) {
	var input struct {
		Enabled       bool    `json:"enabled"`
		Rotate        bool    `json:"rotate"`
		Mode          *string `json:"mode"`
		SenderFilter  *string `json:"sender_filter"`
		SubjectFilter *string `json:"subject_filter"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	clientID := c.Param("clientID")
	if input.Rotate || !input.Enabled {
		finishDrain, drained := s.drainCredentialPublications(c, "client:"+clientID)
		if !drained {
			return
		}
		defer finishDrain()
		c.Set(publicationCommittedKey, true)
	}
	token, err := s.store.UpdatePoolClientWithRulesAndMode(c.Request.Context(), clientID, input.Enabled, input.Rotate, input.SenderFilter, input.SubjectFilter, input.Mode)
	if err != nil {
		s.poolError(c, err)
		return
	}
	updatedClient, _ := s.store.GetPoolClient(c.Request.Context(), clientID)
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_client_update", "pool_client", clientID, "success", "")
	c.JSON(200, gin.H{"data": gin.H{"api_key": token, "client": updatedClient}})
}

func (s *Server) adminIssuePoolClientKey(c *gin.Context) {
	clientID := strings.TrimSpace(c.Param("clientID"))
	finishDrain, drained := s.drainCredentialPublications(c, "client:"+clientID)
	if !drained {
		return
	}
	defer finishDrain()
	c.Set(publicationCommittedKey, true)
	token, err := s.store.PoolClientToken(c.Request.Context(), clientID)
	if err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_client_key_reveal", "pool_client", clientID, "success", "")
	c.JSON(200, gin.H{"data": gin.H{"api_key": token}})
}

func (s *Server) adminDeletePoolClient(c *gin.Context) {
	clientID := strings.TrimSpace(c.Param("clientID"))
	finishDrain, drained := s.drainCredentialPublications(c, "client:"+clientID)
	if !drained {
		return
	}
	defer finishDrain()
	c.Set(publicationCommittedKey, true)
	if err := s.store.DeletePoolClient(c.Request.Context(), clientID); err != nil {
		s.poolError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "pool_client_delete", "pool_client", clientID, "success", "")
	c.JSON(200, gin.H{"data": gin.H{"deleted": true, "client_id": clientID}})
}

const (
	poolMaintenanceMinInterval    = 5 * time.Second
	poolMaintenanceIdleInterval   = 5 * time.Minute
	poolIntermediateSweepInterval = 10 * time.Minute
)

func computePoolMaintenanceWait(now time.Time, nextExpiry time.Time, hasNextExpiry bool, lastSkipped int, lastErr error) time.Duration {
	if lastErr != nil || lastSkipped > 0 {
		return poolMaintenanceMinInterval
	}
	if !hasNextExpiry {
		return poolMaintenanceIdleInterval
	}
	wait := nextExpiry.Sub(now)
	if wait < poolMaintenanceMinInterval {
		return poolMaintenanceMinInterval
	}
	if wait > poolMaintenanceIdleInterval {
		return poolMaintenanceIdleInterval
	}
	return wait
}

func (s *Server) currentTimeUTC() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) RunPoolMaintenance(ctx context.Context) {
	archiveDone := make(chan struct{})
	go func() {
		defer close(archiveDone)
		s.runArchiveMaintenanceLoop(ctx)
	}()
	defer func() { <-archiveDone }()
	systemDone := make(chan struct{})
	go func() {
		defer close(systemDone)
		s.runSystemMaintenance(ctx)
	}()
	defer func() { <-systemDone }()
	backfillDone := make(chan struct{})
	go func() {
		defer close(backfillDone)
		if err := s.store.BackfillInboxSearch(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("收件箱搜索正文回填失败")
		}
	}()
	defer func() { <-backfillDone }()
	s.runPoolRefreshLoop(
		ctx,
		s.store.PoolMaintenanceWake(),
		func(round context.Context) (int, error) {
			if err := s.credentialRotationMu.RLockContext(round); err != nil {
				if ctx.Err() == nil {
					s.recordPoolRefresh(0, err)
				}
				return 0, err
			}
			defer s.credentialRotationMu.RUnlock()
			skipped, err := s.store.RefreshPoolWithStats(round)
			if ctx.Err() == nil {
				s.recordPoolRefresh(skipped, err)
				if err != nil {
					s.logger.Error("邮箱池回收失败", "reason", s.poolRefreshSnapshot().LastError)
				}
			}
			return skipped, err
		},
		func(round context.Context) (time.Time, bool, error) {
			return s.store.NextPoolLeaseExpiry(round)
		},
		func(gcCtx context.Context, now time.Time) {
			if report, err := s.store.SweepIntermediateStates(gcCtx, now); err != nil && ctx.Err() == nil {
				s.logger.Warn("中间态清扫失败", "error", err)
			} else if report != (store.IntermediateStateSweepReport{}) {
				s.logger.Info("中间态清扫完成",
					"challenges_expired", report.ChallengesExpired,
					"pending_keys_deleted", report.PendingKeysDeleted,
					"aliases_timed_out", report.AliasesTimedOut,
					"creation_intents_deleted", report.CreationIntentsDeleted,
					"mail_setup_reset", report.MailSetupReset,
					"auto_login_unfrozen", report.AutoLoginUnfrozen)
				if report.AutoLoginUnfrozen > 0 {
					if notifier, ok := s.hmeSyncSnapshot().(interface{ NotifyAutomaticLogin(int64) }); ok {
						if configs, listErr := s.store.ListEnabledAccountAutoLoginConfigs(gcCtx); listErr == nil {
							for _, cfg := range configs {
								notifier.NotifyAutomaticLogin(cfg.AccountID)
							}
						}
					}
				}
			}
		},
	)
}

func (s *Server) runPoolRefreshLoop(
	ctx context.Context,
	wakeCh <-chan struct{},
	refresh func(context.Context) (int, error),
	nextExpiryFn func(context.Context) (time.Time, bool, error),
	sweep func(context.Context, time.Time),
) {
	var lastIntermediateSweep time.Time
	timer := time.NewTimer(poolMaintenanceIdleInterval)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		var (
			roundSkipped int
			roundErr     error
			nextExpiry   time.Time
			hasExpiry    bool
		)
		func() {
			round, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			roundSkipped, roundErr = refresh(round)
			if roundErr == nil && roundSkipped == 0 && ctx.Err() == nil && nextExpiryFn != nil {
				expiry, ok, expiryErr := nextExpiryFn(round)
				if expiryErr == nil {
					nextExpiry, hasExpiry = expiry, ok
				} else {
					roundErr = expiryErr
				}
			}
		}()
		// Run intermediate-state sweep on startup and every 10 minutes
		// alongside bounded archive maintenance so stale intents/auto-login rows heal promptly.
		now := s.currentTimeUTC()
		if sweep != nil && (lastIntermediateSweep.IsZero() || now.Sub(lastIntermediateSweep) >= poolIntermediateSweepInterval) {
			lastIntermediateSweep = now
			gcCtx, cancelGC := context.WithTimeout(ctx, 15*time.Second)
			sweep(gcCtx, now)
			cancelGC()
		}
		wait := computePoolMaintenanceWait(s.currentTimeUTC(), nextExpiry, hasExpiry, roundSkipped, roundErr)
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-wakeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
}

func (s *Server) runArchiveMaintenanceLoop(ctx context.Context) {
	run := func() {
		maintenanceCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		if _, _, _, acquired, err := s.store.TryRunArchiveMaintenance(maintenanceCtx); err != nil && ctx.Err() == nil {
			s.logger.Warn("定期整理邮件归档失败", "error", err)
		} else if !acquired && ctx.Err() == nil {
			s.logger.Debug("邮件归档整理正在运行，跳过本轮")
		}
	}
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
