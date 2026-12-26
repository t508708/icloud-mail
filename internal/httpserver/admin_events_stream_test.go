package httpserver

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/events"
	"icloud-api/internal/secure"
)

type deadlineResponseRecorder struct {
	mu sync.Mutex
	*httptest.ResponseRecorder
}

func (d *deadlineResponseRecorder) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ResponseRecorder.Write(p)
}

func (d *deadlineResponseRecorder) BodyString() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ResponseRecorder.Body.String()
}

func (d *deadlineResponseRecorder) SetWriteDeadline(time.Time) error {
	return nil
}

func newTestEventsStreamServer() *Server {
	return &Server{
		shutdown:          make(chan struct{}),
		logger:            slog.New(slog.DiscardHandler),
		operationalEvents: events.New(),
		now:               time.Now,
	}
}

func TestAdminEventsStreamInitialAuthAndPermissionErrorsWriteJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("initial_missing_session_cookie_returns_401_json", func(t *testing.T) {
		srv := newTestEventsStreamServer()
		rec := &deadlineResponseRecorder{ResponseRecorder: httptest.NewRecorder()}
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/events/stream", nil)
		c.Set(sessionKey, domain.Session{AdminID: 1, Username: "admin", PasswordVersion: 1})

		heartbeat := make(chan time.Time)
		srv.adminEventsStreamWithHeartbeat(c, heartbeat)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized, got %d body=%q", rec.Code, rec.Body.String())
		}
		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("expected JSON error body, got %q err=%v", rec.Body.String(), err)
		}
		if payload.Error.Code != "SESSION_EXPIRED" {
			t.Fatalf("expected SESSION_EXPIRED error code, got %q body=%s", payload.Error.Code, rec.Body.String())
		}
	})

	t.Run("initial_missing_view_permission_returns_403_json", func(t *testing.T) {
		srv := newTestEventsStreamServer()
		now := srv.now()
		rawToken := "valid-token-no-view"
		sess := domain.Session{
			AdminID:         2,
			Username:        "no-view",
			PasswordVersion: 1,
			ExpiresAt:       now.Add(time.Hour),
		}
		noViewGrants := &adminGrantSnapshot{
			adminID:     2,
			configured:  true,
			permissions: map[int64]map[string]bool{},
		}
		rev := srv.eventAuthRevision.Load()
		srv.getEventAuthCache().Set(string(secure.HashToken(rawToken)), rev, sess, noViewGrants, now)

		rec := &deadlineResponseRecorder{ResponseRecorder: httptest.NewRecorder()}
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: rawToken})
		c.Request = req
		c.Set(sessionKey, sess)

		heartbeat := make(chan time.Time)
		srv.adminEventsStreamWithHeartbeat(c, heartbeat)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden, got %d body=%q", rec.Code, rec.Body.String())
		}
		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("expected JSON error body, got %q err=%v", rec.Body.String(), err)
		}
		if payload.Error.Code != "FORBIDDEN" {
			t.Fatalf("expected FORBIDDEN error code, got %q body=%s", payload.Error.Code, rec.Body.String())
		}
	})

	t.Run("initial_authorized_streams_sse_and_midstream_revocation_exits_cleanly", func(t *testing.T) {
		srv := newTestEventsStreamServer()
		now := srv.now()
		rawToken := "valid-token-with-view"
		sess := domain.Session{
			AdminID:         3,
			Username:        "viewer",
			PasswordVersion: 1,
			ExpiresAt:       now.Add(time.Hour),
		}
		viewGrants := &adminGrantSnapshot{
			adminID:    3,
			configured: true,
			permissions: map[int64]map[string]bool{
				0: {adminPermissionView: true},
			},
		}
		rev := srv.eventAuthRevision.Load()
		srv.getEventAuthCache().Set(string(secure.HashToken(rawToken)), rev, sess, viewGrants, now)

		rec := &deadlineResponseRecorder{ResponseRecorder: httptest.NewRecorder()}
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: rawToken})
		c.Request = req
		c.Set(sessionKey, sess)

		heartbeat := make(chan time.Time, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.adminEventsStreamWithHeartbeat(c, heartbeat)
		}()

		// Wait briefly for initial SSE handshake to flush, then revoke session/grant
		// mid-stream and trigger heartbeat re-evaluation without corrupting SSE stream.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(rec.BodyString(), ": connected\n\n") {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !strings.Contains(rec.BodyString(), ": connected\n\n") {
			close(srv.shutdown)
			<-done
			t.Fatalf("expected initial SSE connected comment, got status=%d body=%q", rec.Code, rec.BodyString())
		}

		// Revoke credentials mid-stream: strip cookie and bump revision so cachedEventAuthorization fails.
		req.Header.Del("Cookie")
		srv.eventAuthRevision.Add(1)
		srv.getEventAuthCache().Clear()
		heartbeat <- time.Now()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			close(srv.shutdown)
			<-done
			t.Fatal("expected SSE stream to terminate after mid-stream auth revocation")
		}

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for established SSE stream, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("expected text/event-stream content type, got %q", ct)
		}
		if strings.Contains(rec.Body.String(), "SESSION_EXPIRED") || strings.Contains(rec.Body.String(), "FORBIDDEN") {
			t.Fatalf("mid-stream revocation must not write JSON error into SSE stream: %q", rec.Body.String())
		}
	})
}
