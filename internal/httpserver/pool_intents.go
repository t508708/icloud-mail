package httpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var (
	poolIntentFallbackPollInterval   = 5 * time.Second
	poolIntentAuthRevalidateInterval = 10 * time.Second
	poolIntentAuthClientFunc         = func(s *Server, ctx context.Context, token string) (store.PoolClient, error) {
		return s.store.AuthenticatePoolClient(ctx, token)
	}
	poolIntentGetLeaseFunc = func(s *Server, ctx context.Context, leaseID, clientID string) (store.PoolLease, error) {
		return s.store.GetPoolLease(ctx, leaseID, clientID)
	}
	poolIntentGetAliasFunc = func(s *Server, ctx context.Context, aliasID int64) (domain.Alias, error) {
		return s.getAliasLightCached(ctx, aliasID)
	}
	poolIntentResolveFunc = func(s *Server, ctx context.Context, clientID, intentID string) (store.PoolIntent, error) {
		return s.store.ResolvePoolIntent(ctx, clientID, intentID)
	}
)

func (s *Server) mutatePoolIntent(c *gin.Context, operation func() error) bool {
	var finishDrains []func()
	releaseDrains := func() {
		for i := len(finishDrains) - 1; i >= 0; i-- {
			finishDrains[i]()
		}
		finishDrains = nil
	}
	defer releaseDrains()
	drainedScopes := make(map[string]struct{})
	for attempt := 0; attempt < 3; attempt++ {
		err := operation()
		if err == nil {
			releaseDrains()
			return true
		}
		var busy *store.PoolAliasPublishBusyError
		if errors.As(err, &busy) && busy.AliasID > 0 && attempt < 2 {
			scope := "alias:" + strconv.FormatInt(busy.AliasID, 10)
			if _, already := drainedScopes[scope]; already {
				if waitErr := s.waitPublicationDrain(c.Request.Context(), scope); waitErr != nil {
					s.poolError(c, waitErr)
					return false
				}
				continue
			}
			finish, ok := s.drainCredentialPublicationScopes(c, false, scope)
			if !ok {
				return false
			}
			drainedScopes[scope] = struct{}{}
			finishDrains = append(finishDrains, finish)
			continue
		}
		s.poolError(c, err)
		return false
	}
	return false
}

func (s *Server) poolCreateIntent(c *gin.Context) {
	input := struct {
		store.PoolIntentRequest
		WaitSeconds int `json:"wait_seconds"`
	}{PoolIntentRequest: store.PoolIntentRequest{FreshOnly: true, TTLSeconds: 300, AutoReleaseOnCode: true}}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.WaitSeconds < 0 || input.WaitSeconds > 15 {
		s.poolError(c, store.ErrPoolInput)
		return
	}
	// Cross-tenant isolation: clients may not disable FreshOnly to read
	// messages that arrived before this intent/lease boundary.
	input.FreshOnly = true
	releaseAdmission, ok := s.acquirePickupAdmission(c, input.WaitSeconds > 0)
	if !ok {
		return
	}
	defer releaseAdmission()
	var intent store.PoolIntent
	if !s.mutatePoolIntent(c, func() (err error) {
		intent, err = s.store.CreatePoolIntent(c.Request.Context(), poolClient(c).ID, input.PoolIntentRequest)
		return err
	}) {
		return
	}
	s.invalidateDashboardSummaryCache()
	s.waitPoolIntent(c, intent, time.Duration(input.WaitSeconds)*time.Second, true)
}

func (s *Server) poolGetIntent(c *gin.Context) {
	wait, err := poolCodeWait(c)
	if err != nil {
		s.poolError(c, err)
		return
	}
	intent, err := s.store.GetPoolIntent(c.Request.Context(), poolClient(c).ID, c.Param("intent_id"))
	if err != nil {
		s.poolError(c, err)
		return
	}
	s.waitPoolIntent(c, intent, wait, false)
}

func (s *Server) waitPoolIntent(c *gin.Context, intent store.PoolIntent, wait time.Duration, createdNow bool) {
	if wait > 0 && intent.Status == "waiting" {
		releaseAdmission, ok := s.acquirePickupWaitAdmission(c)
		if !ok {
			return
		}
		defer releaseAdmission()
	}
	var aliasID, accountID int64
	if intent.Status == "waiting" {
		lease, err := poolIntentGetLeaseFunc(s, c.Request.Context(), intent.LeaseID, poolClient(c).ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.poolError(c, err)
			return
		}
		if err == nil && lease.AliasID > 0 {
			alias, err := poolIntentGetAliasFunc(s, c.Request.Context(), lease.AliasID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.poolError(c, err)
				return
			}
			if err == nil {
				aliasID, accountID = alias.ID, alias.AccountID
			}
		}
	}
	if wait > 0 && aliasID > 0 {
		if createdNow {
			// The intent and lease were just committed for this POST. If the
			// assigned primary account is already at its pickup concurrency cap
			// or rate-limited, defer inline waiting and return the created intent
			// with Retry-After instead of 503/429 so the client never loses intent_id
			// or leaks the newly created lease.
			release, reason, retry, ok := s.tryBeginMailboxPickupMode(c, accountID, aliasID, s.sharedMailboxReceiver)
			if !ok {
				retry = max(retry, time.Second)
				c.Header("Retry-After", strconv.FormatInt(int64((retry+time.Second-1)/time.Second), 10))
				c.Header("X-Pickup-Wait-Deferred", reason)
				c.JSON(http.StatusOK, intent)
				return
			}
			defer release()
		} else {
			release, ok := s.beginMailboxPickupMode(c, accountID, aliasID, s.sharedMailboxReceiver)
			if !ok {
				return
			}
			defer release()
		}
	}
	if s.armAccount != nil && accountID > 0 && (createdNow || wait > 0) {
		s.armAccount(accountID, max(90*time.Second, wait*2))
	}
	waitCtx := c.Request.Context()
	if wait > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(waitCtx, wait)
		defer cancel()
	}
	token, _ := strictBearerToken(c.Request)
	expectedClientID := poolClient(c).ID
	authenticate := func() (store.PoolClient, bool) {
		client, err := poolIntentAuthClientFunc(s, c.Request.Context(), token)
		if errors.Is(err, store.ErrNotFound) || (err == nil && client.ID != expectedClientID) {
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_POOL_KEY", "项目 Key 已更新或停用")
			return store.PoolClient{}, false
		}
		if err != nil {
			s.poolError(c, err)
			return store.PoolClient{}, false
		}
		return client, true
	}
	if c.Request.Context().Err() != nil {
		return
	}
	client, ok := authenticate()
	if !ok {
		return
	}
	lastAuthAt := s.currentTime()
	initialAuthFresh := true
	forceAuth := false
	firstIter := true
	var lastClosedChanged <-chan struct{}
	fallbackTimer := time.NewTimer(poolIntentFallbackPollInterval)
	if !fallbackTimer.Stop() {
		select {
		case <-fallbackTimer.C:
		default:
		}
	}
	defer fallbackTimer.Stop()
	for {
		if c.Request.Context().Err() != nil {
			return
		}
		authCheckedThisIter := initialAuthFresh
		initialAuthFresh = false
		if now := s.currentTime(); forceAuth || now.Sub(lastAuthAt) >= poolIntentAuthRevalidateInterval {
			refreshed, authOK := authenticate()
			if !authOK {
				return
			}
			client = refreshed
			lastAuthAt = s.currentTime()
			forceAuth = false
			authCheckedThisIter = true
		}
		// Subscribe before the read so an archive commit cannot be lost between them.
		var changed <-chan struct{}
		if s.mailboxChanges != nil && accountID > 0 {
			changed, _ = s.mailboxChanges(accountID)
		} else if s.store != nil {
			changed, _ = s.store.MailboxChanges(accountID)
		}
		if changed != nil && changed == lastClosedChanged {
			changed = nil
		}
		if !s.mutatePoolIntent(c, func() (err error) {
			intent, err = poolIntentResolveFunc(s, c.Request.Context(), client.ID, intent.ID)
			return err
		}) {
			return
		}
		if publicSilentRateLimited(c) {
			c.JSON(http.StatusOK, intent)
			return
		}
		if wait == 0 && intent.Status == "waiting" {
			s.requestMailboxSync(accountID, s.currentTime())
		}
		if intent.Status != "waiting" || wait == 0 || waitCtx.Err() != nil {
			if intent.Status != "waiting" && !authCheckedThisIter {
				if _, authOK := authenticate(); !authOK {
					return
				}
			}
			c.JSON(http.StatusOK, intent)
			return
		}
		watchUnhealthy := s.mailboxWatchHealthy != nil && accountID > 0 && !s.mailboxWatchHealthy(accountID)
		shouldSync := firstIter || changed == nil || watchUnhealthy
		firstIter = false
		if shouldSync {
			if s.demandAliasSync != nil && aliasID > 0 {
				if err := s.demandAliasSync(waitCtx, aliasID); err != nil && waitCtx.Err() == nil {
					c.Header("Retry-After", "3")
					if createdNow {
						c.Header("X-Pickup-Wait-Deferred", "sync_unavailable")
						c.JSON(http.StatusOK, intent)
						return
					}
					s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "取件尚未完成，请稍后读取意图单")
					return
				}
			} else {
				s.requestMailboxSync(accountID, s.currentTime())
			}
		}
		if waitCtx.Err() != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			continue
		}
		// Refresh auth baseline if this iteration consumed the revalidation
		// window so we never spin with waitDelay == 0 while holding an execution slot.
		if s.currentTime().Sub(lastAuthAt) >= poolIntentAuthRevalidateInterval {
			refreshed, authOK := authenticate()
			if !authOK {
				return
			}
			client = refreshed
			lastAuthAt = s.currentTime()
		}
		waitDelay := poolIntentFallbackPollInterval
		if authRemaining := poolIntentAuthRevalidateInterval - s.currentTime().Sub(lastAuthAt); authRemaining > 0 && authRemaining < waitDelay {
			waitDelay = authRemaining
		}
		if waitDelay <= 0 {
			waitDelay = 50 * time.Millisecond
		}
		fallbackTimer.Reset(waitDelay)
		resume := s.suspendPickupExecutionSlot(c)
		select {
		case <-waitCtx.Done():
			forceAuth = true
			if !fallbackTimer.Stop() {
				select {
				case <-fallbackTimer.C:
				default:
				}
			}
		case <-changed:
			forceAuth = true
			lastClosedChanged = changed
			if !fallbackTimer.Stop() {
				select {
				case <-fallbackTimer.C:
				default:
				}
			}
		case <-fallbackTimer.C:
		}
		if waitCtx.Err() != nil {
			if c.Request.Context().Err() != nil {
				return
			}
			// Re-acquire an AdaptiveLimiter slot before performing the final
			// transactional ResolvePoolIntent; under real congestion, return
			// the latest confirmed snapshot instead of bypassing admission.
			if !s.tryResumePickupExecutionSlot(c, resume, min(s.pickupResumeTimeout(), 500*time.Millisecond)) {
				c.JSON(http.StatusOK, intent)
				return
			}
			continue
		}
		if !s.resumePickupExecutionSlot(c, resume) {
			return
		}
	}
}

func (s *Server) adminPoolIntentStats(c *gin.Context) {
	if !s.adminAPIRequireAnyAccountPermission(c, 0, adminPermissionView, adminPermissionManageKeys) {
		return
	}
	overview, err := s.store.PoolIntentOverview(c.Request.Context(), s.now().UTC())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"items":             overview.Items,
		"observed_services": overview.ObservedServices,
		"summary":           overview.Summary,
		"window":            overview.Summary.Window,
		"updated_at":        overview.Summary.UpdatedAt,
	})
}
