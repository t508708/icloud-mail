package httpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/events"
	"icloud-api/internal/secure"
)

func (s *Server) registerAdminEvents(api *gin.RouterGroup) {
	group := api.Group("/events", s.adminAPIAuth())
	group.GET("/recent", s.adminEventsRecent)
	group.GET("/stream", s.adminEventsStream)
}

func eventCursor(c *gin.Context) (uint64, bool) {
	query, err := c.Request.URL.Query(), c.Request.ParseForm()
	if err != nil || len(query["since_seq"]) > 1 || len(c.Request.Header.Values("Last-Event-ID")) > 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "事件序号无效")
		return 0, false
	}
	raw := query.Get("since_seq")
	if _, exists := query["since_seq"]; !exists {
		raw = c.GetHeader("Last-Event-ID")
	}
	if raw == "" {
		return 0, true
	}
	seq, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "事件序号无效")
		return 0, false
	}
	return seq, true
}

func (s *Server) finishEventAuthChange() {
	s.eventAuthRevision.Add(1)
	s.getEventAuthCache().Clear()
	s.invalidateAdminReadCaches()
	s.eventPublicationMu.Unlock()
}

// cachedEventAuthorization validates the caller's session and grant snapshot
// outside eventPublicationMu / credentialRotationMu using a short-TTL cache
// bound to s.eventAuthRevision. Local logout/password/grant mutations bump
// eventAuthRevision and clear the cache immediately.
func (s *Server) cachedEventAuthorization(c *gin.Context, previous *adminGrantSnapshot) (*adminGrantSnapshot, domain.Session, uint64, error) {
	raw, err := c.Cookie(sessionCookie)
	if err != nil {
		return nil, domain.Session{}, 0, err
	}
	initial := mustSession(c)
	sessionHash := secure.HashToken(raw)
	sessionKey := string(sessionHash)
	now := s.now()
	rev := s.eventAuthRevision.Load()
	cache := s.getEventAuthCache()
	if cachedSession, cachedGrants, ok := cache.Get(sessionKey, rev, initial.AdminID, initial.PasswordVersion, now); ok {
		return cachedGrants, cachedSession, rev, nil
	}
	ctx := c.Request.Context()
	grants, err := refreshAdminGrantSnapshot(ctx, s.store, initial.AdminID, previous)
	if err != nil {
		return nil, domain.Session{}, 0, err
	}
	session, err := s.store.GetSessionByHash(ctx, sessionHash)
	if err != nil {
		return nil, domain.Session{}, 0, err
	}
	now = s.now()
	if session.AdminID != initial.AdminID || session.PasswordVersion != initial.PasswordVersion || !session.ExpiresAt.After(now) {
		return nil, domain.Session{}, 0, fmt.Errorf("session expired or changed")
	}
	if s.eventAuthRevision.Load() == rev {
		cache.Set(sessionKey, rev, session, grants, now)
	}
	return grants, session, rev, nil
}

func eventsAllowed(grants *adminGrantSnapshot, accountID int64) bool {
	return grants.allows(accountID, adminPermissionView)
}

func eventsHasView(grants *adminGrantSnapshot) bool {
	if eventsAllowed(grants, 0) {
		return true
	}
	for id := range grants.permissions {
		if id > 0 && eventsAllowed(grants, id) {
			return true
		}
	}
	// A global grant with explicit account denials still grants other accounts.
	return grants.permissions[0][adminPermissionView]
}

func (s *Server) adminEventsRecent(c *gin.Context) {
	since, ok := eventCursor(c)
	if !ok {
		return
	}
	limit, ok := adminAPIQueryInt(c, "limit", 50, 1, events.Capacity)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var (
		grants  *adminGrantSnapshot
		snap    events.Snapshot
		snapOK  bool
		authRev uint64
	)
	for attempt := 0; attempt < 2; attempt++ {
		var err error
		grants, _, authRev, err = s.cachedEventAuthorization(c, grants)
		if err != nil {
			writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
			return
		}
		if !eventsHasView(grants) {
			writeAdminAPIError(c, http.StatusForbidden, "FORBIDDEN", "缺少查看权限")
			return
		}
		if err := s.credentialRotationMu.RLockContext(ctx); err != nil {
			return
		}
		if err := s.eventPublicationMu.RLockContext(ctx); err != nil {
			s.credentialRotationMu.RUnlock()
			return
		}
		revMatched := s.eventAuthRevision.Load() == authRev
		if revMatched {
			snap = s.operationalEvents.Snapshot(since, limit, s.now(), func(id int64) bool { return eventsAllowed(grants, id) })
			snapOK = true
		}
		s.eventPublicationMu.RUnlock()
		s.credentialRotationMu.RUnlock()
		if revMatched {
			break
		}
	}
	if !snapOK {
		writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
		return
	}
	c.Header("Cache-Control", "no-store")
	writeAdminAPIData(c, http.StatusOK, snap)
}

func (s *Server) adminEventsStream(c *gin.Context) {
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	s.adminEventsStreamWithHeartbeat(c, heartbeat.C)
}

func (s *Server) adminEventsStreamWithHeartbeat(c *gin.Context, heartbeat <-chan time.Time) {
	since, ok := eventCursor(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	controller := http.NewResponseController(c.Writer)
	var grants *adminGrantSnapshot
	var sub *events.Subscription
	var session domain.Session
	var authRevision uint64
	var checkedAt time.Time
	send := func(idle bool) bool {
		var (
			frameBuf  bytes.Buffer
			initial   bool
			errStatus int
			errCode   string
			errMsg    string
		)
		// Perform all DB session/grant refreshes OUTSIDE the publication and
		// credential-rotation read locks. Inside the read locks we only check
		// the atomic eventAuthRevision and assemble the in-memory SSE frame
		// buffer, preventing high-frequency streams from starving writers.
		lockOK := false
		for attempt := 0; attempt < 2; attempt++ {
			now := s.now()
			curRev := s.eventAuthRevision.Load()
			if grants == nil || authRevision != curRev || !session.ExpiresAt.After(now) || !now.Before(checkedAt.Add(eventAuthCacheTTL)) {
				current, currentSession, loadedRev, err := s.cachedEventAuthorization(c, grants)
				if err != nil || !eventsHasView(current) {
					if sub == nil {
						if err != nil {
							errStatus, errCode, errMsg = http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效"
						} else {
							errStatus, errCode, errMsg = http.StatusForbidden, "FORBIDDEN", "缺少查看权限"
						}
					}
					return false
				}
				grants = current
				session = currentSession
				authRevision = loadedRev
				checkedAt = s.now()
			}
			frameBuf.Reset()
			retryAuth := false
			stepOK := func() bool {
				if err := s.credentialRotationMu.RLockContext(ctx); err != nil {
					return false
				}
				defer s.credentialRotationMu.RUnlock()
				if err := s.eventPublicationMu.RLockContext(ctx); err != nil {
					return false
				}
				defer s.eventPublicationMu.RUnlock()
				if s.eventAuthRevision.Load() != authRevision {
					retryAuth = true
					return false
				}
				if !session.ExpiresAt.After(s.now()) {
					if sub == nil {
						errStatus, errCode, errMsg = http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效"
					}
					return false
				}
				initial = sub == nil
				if initial {
					var err error
					sub, err = s.operationalEvents.Subscribe()
					if err != nil {
						errStatus, errCode, errMsg = http.StatusServiceUnavailable, "UNAVAILABLE", "事件订阅已满，请稍后重试"
						return false
					}
					frameBuf.WriteString(": connected\n\n")
				}
				if idle {
					return appendOperationalFrame(&frameBuf, "heartbeat", 0, struct {
						Time time.Time `json:"time"`
					}{s.now().UTC()}) == nil
				}
				snapshot := s.operationalEvents.Replay(since, func(id int64) bool { return eventsAllowed(grants, id) })
				since = snapshot.LatestSeq
				if snapshot.Resync {
					return appendOperationalFrame(&frameBuf, "resync", 0, gin.H{"resync": true}) == nil
				}
				for _, event := range snapshot.Items {
					if ctx.Err() != nil || !session.ExpiresAt.After(s.now()) {
						return false
					}
					if err := appendOperationalFrame(&frameBuf, "cockpit_event", event.Seq, event); err != nil {
						return false
					}
				}
				return true
			}()
			if stepOK {
				lockOK = true
				break
			}
			if retryAuth {
				checkedAt = time.Time{}
				continue
			}
			break
		}
		if !lockOK {
			if errStatus != 0 {
				writeAdminAPIError(c, errStatus, errCode, errMsg)
			}
			return false
		}
		if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			if initial {
				writeAdminAPIError(c, http.StatusServiceUnavailable, "UNAVAILABLE", "当前连接不支持受控事件流")
			}
			return false
		}
		if initial {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache, no-transform")
			c.Header("X-Accel-Buffering", "no")
		}
		if frameBuf.Len() > 0 {
			if _, err := c.Writer.Write(frameBuf.Bytes()); err != nil {
				return false
			}
		}
		return controller.Flush() == nil
	}
	defer func() {
		if sub != nil {
			sub.Close()
		}
		_ = controller.SetWriteDeadline(time.Time{})
	}()
	idle := false
	for send(idle) {
		select {
		case <-s.shutdown:
			return
		case <-ctx.Done():
			return
		case <-sub.Wake():
			idle = false
		case _, ok := <-heartbeat:
			if !ok {
				return
			}
			idle = true
		}
	}
}

func appendOperationalFrame(buf *bytes.Buffer, kind string, seq uint64, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if seq > 0 {
		if _, err = fmt.Fprintf(buf, "id: %d\n", seq); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(buf, "event: %s\ndata: %s\n\n", kind, data)
	return err
}
