package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type w1cStubHMESync struct {
	mu          sync.Mutex
	manualFlags []bool
	channels    []string
	done        chan struct{}
	once        sync.Once
}

func (w *w1cStubHMESync) StartAuth(context.Context, int64, int64, string, string, apple.Region) (hmesync.AuthResult, error) {
	return hmesync.AuthResult{}, nil
}
func (w *w1cStubHMESync) VerifyAuth(context.Context, int64, int64, string, string) (hmesync.AuthResult, error) {
	return hmesync.AuthResult{}, nil
}
func (w *w1cStubHMESync) GetSession(context.Context, int64) (hmesync.SessionInfo, error) {
	return hmesync.SessionInfo{}, nil
}
func (w *w1cStubHMESync) ClearAuth(context.Context, int64) error { return nil }
func (w *w1cStubHMESync) SyncAliases(context.Context, int64) (hmesync.SyncResult, error) {
	return hmesync.SyncResult{}, nil
}
func (w *w1cStubHMESync) DeleteAlias(context.Context, int64) error { return nil }

func (w *w1cStubHMESync) ProbeAliasWithChannel(ctx context.Context, accountID int64, channel string) (domain.Alias, error) {
	w.mu.Lock()
	w.manualFlags = append(w.manualFlags, netproxy.ManualEgress(ctx))
	w.channels = append(w.channels, channel)
	w.mu.Unlock()
	if w.done != nil {
		w.once.Do(func() { close(w.done) })
	}
	return domain.Alias{
		ID:        9001,
		AccountID: accountID,
		Address:   "w1c-probe@icloud.com",
	}, nil
}

func TestAliasCreationJobManualEgressVsScheduled(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origEnsure := aliasCreationJobEnsureFunc
	origInterrupt := aliasCreationJobInterruptFunc
	origGetAccount := aliasCreationJobGetAccountFunc
	origCreate := aliasCreationJobCreateFunc
	origSave := aliasCreationJobSaveFunc
	defer func() {
		aliasCreationJobEnsureFunc = origEnsure
		aliasCreationJobInterruptFunc = origInterrupt
		aliasCreationJobGetAccountFunc = origGetAccount
		aliasCreationJobCreateFunc = origCreate
		aliasCreationJobSaveFunc = origSave
	}()

	aliasCreationJobEnsureFunc = func(*Server, context.Context) error { return nil }
	aliasCreationJobInterruptFunc = func(*Server, context.Context) error { return nil }
	aliasCreationJobGetAccountFunc = func(_ *Server, _ context.Context, id int64) (domain.Account, error) {
		return domain.Account{
			ID:          id,
			Email:       "admin-job@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
		}, nil
	}
	aliasCreationJobCreateFunc = func(*Server, context.Context, store.AliasCreationJob) error { return nil }
	aliasCreationJobSaveFunc = func(*Server, context.Context, store.AliasCreationJob) error { return nil }

	newTestServer := func(t *testing.T, creator *w1cStubHMESync) (*Server, context.CancelFunc) {
		t.Helper()
		s := &Server{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:    func() time.Time { return time.Now().UTC() },
		}
		s.SetHMESyncService(creator)
		rootCtx, cancel := context.WithCancel(context.Background())
		if err := s.StartAliasCreationJobs(rootCtx); err != nil {
			cancel()
			t.Fatalf("StartAliasCreationJobs: %v", err)
		}
		return s, cancel
	}

	t.Run("admin_manual_job_preserves_ManualEgress", func(t *testing.T) {
		creator := &w1cStubHMESync{done: make(chan struct{})}
		s, cancel := newTestServer(t, creator)
		defer func() {
			cancel()
			s.RunAliasCreationJobs()
		}()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Params = gin.Params{{Key: "id", Value: "88"}}
		req := httptest.NewRequest(http.MethodPost, "/api/admin/accounts/88/aliases/creation-job", bytes.NewBufferString(`{"count":1,"channel":"icloud_web"}`))
		req.Header.Set("Content-Type", "application/json")
		c.Request = req

		s.adminAPIStartAliasCreationJob(c)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202, body=%s", rec.Code, rec.Body.String())
		}

		select {
		case <-creator.done:
		case <-time.After(time.Second):
			t.Fatal("manual alias creation job did not invoke ProbeAliasWithChannel")
		}
		s.aliasCreationJobs.wg.Wait()

		creator.mu.Lock()
		defer creator.mu.Unlock()
		if len(creator.manualFlags) != 1 || !creator.manualFlags[0] {
			t.Fatalf("admin manual job manualFlags = %v, want [true]", creator.manualFlags)
		}
	})

	t.Run("scheduled_channel_request_strips_ManualEgress", func(t *testing.T) {
		creator := &w1cStubHMESync{done: make(chan struct{})}
		s, cancel := newTestServer(t, creator)
		defer func() {
			cancel()
			s.RunAliasCreationJobs()
		}()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Params = gin.Params{{Key: "id", Value: "89"}}
		reqCtx := domain.WithWebOnlyCreation(netproxy.WithManualEgress(context.Background()))
		req := httptest.NewRequest(http.MethodPost, "/api/admin/accounts/89/aliases/creation-job", bytes.NewBufferString(`{"count":1,"channel":"icloud_web"}`)).WithContext(reqCtx)
		req.Header.Set("Content-Type", "application/json")
		c.Request = req

		s.adminAPIStartAliasCreationJob(c)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202, body=%s", rec.Code, rec.Body.String())
		}

		select {
		case <-creator.done:
		case <-time.After(time.Second):
			t.Fatal("scheduled alias creation job did not invoke ProbeAliasWithChannel")
		}
		s.aliasCreationJobs.wg.Wait()

		creator.mu.Lock()
		defer creator.mu.Unlock()
		if len(creator.manualFlags) != 1 || creator.manualFlags[0] {
			t.Fatalf("scheduled job manualFlags = %v, want [false]", creator.manualFlags)
		}
	})

	t.Run("background_waitCtx_without_ManualEgress_remains_non_manual", func(t *testing.T) {
		creator := &w1cStubHMESync{done: make(chan struct{})}
		s, cancel := newTestServer(t, creator)
		defer func() {
			cancel()
			s.RunAliasCreationJobs()
		}()

		s.aliasCreationJobs.mu.Lock()
		baseCtx := s.aliasCreationJobs.ctx
		s.aliasCreationJobs.wg.Add(1)
		s.aliasCreationJobs.mu.Unlock()

		job := store.AliasCreationJob{ID: "bg-job-1", AccountID: 90, Target: 1, Channel: "auto", Status: "running"}
		go s.runAliasCreationJob(baseCtx, creator, job)

		select {
		case <-creator.done:
		case <-time.After(time.Second):
			t.Fatal("background runAliasCreationJob did not invoke ProbeAliasWithChannel")
		}
		s.aliasCreationJobs.wg.Wait()

		creator.mu.Lock()
		defer creator.mu.Unlock()
		if len(creator.manualFlags) != 1 || creator.manualFlags[0] {
			t.Fatalf("background waitCtx manualFlags = %v, want [false]", creator.manualFlags)
		}
	})
}

func TestPoolIntentEventDrivenWakeFallbackAndAuthRevalidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	if poolIntentFallbackPollInterval != 5*time.Second {
		t.Fatalf("poolIntentFallbackPollInterval = %v, want 5s", poolIntentFallbackPollInterval)
	}
	if poolIntentAuthRevalidateInterval != 10*time.Second {
		t.Fatalf("poolIntentAuthRevalidateInterval = %v, want 10s", poolIntentAuthRevalidateInterval)
	}

	origFallback := poolIntentFallbackPollInterval
	origRevalidate := poolIntentAuthRevalidateInterval
	origAuth := poolIntentAuthClientFunc
	origLease := poolIntentGetLeaseFunc
	origAlias := poolIntentGetAliasFunc
	origResolve := poolIntentResolveFunc
	defer func() {
		poolIntentFallbackPollInterval = origFallback
		poolIntentAuthRevalidateInterval = origRevalidate
		poolIntentAuthClientFunc = origAuth
		poolIntentGetLeaseFunc = origLease
		poolIntentGetAliasFunc = origAlias
		poolIntentResolveFunc = origResolve
	}()

	poolIntentGetLeaseFunc = func(_ *Server, _ context.Context, leaseID, clientID string) (store.PoolLease, error) {
		return store.PoolLease{ID: leaseID, ClientID: clientID, AliasID: 501}, nil
	}
	poolIntentGetAliasFunc = func(_ *Server, _ context.Context, aliasID int64) (domain.Alias, error) {
		return domain.Alias{ID: aliasID, AccountID: 77}, nil
	}

	newPoolContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodGet, "/api/pool/intents/intent-1?wait_seconds=4", nil)
		req.Header.Set("Authorization", "Bearer test-pool-token")
		c.Request = req
		c.Set("pool_client", store.PoolClient{ID: "client-1", Project: "test-client", Enabled: true})
		return c, rec
	}

	t.Run("wakes_immediately_on_mailbox_change_and_caches_auth_within_10s", func(t *testing.T) {
		poolIntentFallbackPollInterval = 5 * time.Second
		poolIntentAuthRevalidateInterval = 10 * time.Second

		var authCalls atomic.Int32
		var resolveCalls atomic.Int32
		poolIntentAuthClientFunc = func(_ *Server, _ context.Context, token string) (store.PoolClient, error) {
			if token != "test-pool-token" {
				return store.PoolClient{}, store.ErrNotFound
			}
			authCalls.Add(1)
			return store.PoolClient{ID: "client-1", Project: "test-client", Enabled: true}, nil
		}
		poolIntentResolveFunc = func(_ *Server, _ context.Context, _ string, intentID string) (store.PoolIntent, error) {
			n := resolveCalls.Add(1)
			if n >= 3 {
				return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "code_ready", OTPCode: "123456"}, nil
			}
			return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "waiting"}, nil
		}

		var chMu sync.Mutex
		currentCh := make(chan struct{})
		subscribed := make(chan struct{}, 8)
		s := &Server{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:    func() time.Time { return time.Now().UTC() },
			mailboxChanges: func(accountID int64) (<-chan struct{}, time.Duration) {
				if accountID != 77 {
					return nil, 0
				}
				chMu.Lock()
				ch := currentCh
				chMu.Unlock()
				select {
				case subscribed <- struct{}{}:
				default:
				}
				return ch, 0
			},
		}
		triggerChange := func() {
			chMu.Lock()
			old := currentCh
			currentCh = make(chan struct{})
			chMu.Unlock()
			close(old)
		}

		c, rec := newPoolContext()
		start := time.Now()
		done := make(chan struct{})
		go func() {
			s.waitPoolIntent(c, store.PoolIntent{ID: "intent-1", LeaseID: "lease-1", Status: "waiting"}, 4*time.Second, false)
			close(done)
		}()

		// Two event-driven wakeups should resolve well under 1s (5s fallback never fires).
		for i := 0; i < 2; i++ {
			select {
			case <-subscribed:
			case <-time.After(500 * time.Millisecond):
				t.Fatalf("waitPoolIntent did not subscribe before change #%d", i+1)
			}
			time.Sleep(15 * time.Millisecond)
			triggerChange()
		}

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("waitPoolIntent did not wake immediately on mailboxChanges")
		}

		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("event-driven wakeup took %v, expected <1s (must not wait for 5s fallback)", elapsed)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200, body=%s", rec.Code, rec.Body.String())
		}
		var out store.PoolIntent
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if out.Status != "code_ready" || out.OTPCode != "123456" {
			t.Fatalf("resolved intent = %+v, want status=code_ready otp_code=123456", out)
		}
		if got := authCalls.Load(); got != 3 {
			t.Fatalf("AuthenticatePoolClient calls = %d, want 3 (initial + 2 event wakeups before delivery)", got)
		}
		if got := resolveCalls.Load(); got != 3 {
			t.Fatalf("ResolvePoolIntent calls = %d, want 3", got)
		}
	})

	t.Run("revoked_client_blocked_immediately_on_changed_wakeup", func(t *testing.T) {
		poolIntentFallbackPollInterval = 5 * time.Second
		poolIntentAuthRevalidateInterval = 10 * time.Second

		var authCalls atomic.Int32
		var resolveCalls atomic.Int32
		poolIntentAuthClientFunc = func(_ *Server, _ context.Context, _ string) (store.PoolClient, error) {
			if authCalls.Add(1) == 1 {
				return store.PoolClient{ID: "client-1", Project: "test-client", Enabled: true}, nil
			}
			return store.PoolClient{}, store.ErrNotFound
		}
		poolIntentResolveFunc = func(_ *Server, _ context.Context, _ string, intentID string) (store.PoolIntent, error) {
			if resolveCalls.Add(1) >= 2 {
				return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "code_ready", OTPCode: "999999"}, nil
			}
			return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "waiting"}, nil
		}

		changedCh := make(chan struct{})
		subscribed := make(chan struct{}, 2)
		s := &Server{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:    func() time.Time { return time.Now().UTC() },
			mailboxChanges: func(int64) (<-chan struct{}, time.Duration) {
				select {
				case subscribed <- struct{}{}:
				default:
				}
				return changedCh, 0
			},
		}

		c, rec := newPoolContext()
		done := make(chan struct{})
		go func() {
			s.waitPoolIntent(c, store.PoolIntent{ID: "intent-revoked", LeaseID: "lease-1", Status: "waiting"}, 4*time.Second, false)
			close(done)
		}()

		<-subscribed
		time.Sleep(15 * time.Millisecond)
		close(changedCh)
		<-done

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked client must receive 401 on wakeup instead of OTP delivery, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := resolveCalls.Load(); got != 1 {
			t.Fatalf("ResolvePoolIntent must not run after revoked auth on wakeup, got %d calls", got)
		}
	})

	t.Run("fallback_timer_wakes_when_no_change_event_fires", func(t *testing.T) {
		poolIntentFallbackPollInterval = 50 * time.Millisecond
		poolIntentAuthRevalidateInterval = 10 * time.Second

		var authCalls atomic.Int32
		var resolveCalls atomic.Int32
		poolIntentAuthClientFunc = func(_ *Server, _ context.Context, _ string) (store.PoolClient, error) {
			authCalls.Add(1)
			return store.PoolClient{ID: "client-1", Project: "test-client", Enabled: true}, nil
		}
		poolIntentResolveFunc = func(_ *Server, _ context.Context, _ string, intentID string) (store.PoolIntent, error) {
			if resolveCalls.Add(1) >= 2 {
				return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "code_ready", OTPCode: "654321"}, nil
			}
			return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "waiting"}, nil
		}

		neverClosed := make(chan struct{})
		s := &Server{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:    func() time.Time { return time.Now().UTC() },
			mailboxChanges: func(int64) (<-chan struct{}, time.Duration) {
				return neverClosed, 0
			},
		}

		c, rec := newPoolContext()
		s.waitPoolIntent(c, store.PoolIntent{ID: "intent-2", LeaseID: "lease-1", Status: "waiting"}, 2*time.Second, false)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200, body=%s", rec.Code, rec.Body.String())
		}
		var out store.PoolIntent
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if out.Status != "code_ready" || out.OTPCode != "654321" {
			t.Fatalf("resolved intent = %+v, want code_ready/654321", out)
		}
		if got := authCalls.Load(); got != 2 {
			t.Fatalf("AuthenticatePoolClient calls = %d, want 2 (initial + pre-delivery check)", got)
		}
	})

	t.Run("revalidates_auth_on_interval_and_disconnects_revoked_client", func(t *testing.T) {
		// Keep fallback long (5s) and auth revalidation short (80ms) to prove
		// waitDelay caps to authRemaining and revokes promptly without waiting 5s.
		poolIntentFallbackPollInterval = 5 * time.Second
		poolIntentAuthRevalidateInterval = 80 * time.Millisecond

		var authCalls atomic.Int32
		poolIntentAuthClientFunc = func(_ *Server, _ context.Context, _ string) (store.PoolClient, error) {
			if authCalls.Add(1) == 1 {
				return store.PoolClient{ID: "client-1", Project: "test-client", Enabled: true}, nil
			}
			return store.PoolClient{}, store.ErrNotFound
		}
		poolIntentResolveFunc = func(_ *Server, _ context.Context, _ string, intentID string) (store.PoolIntent, error) {
			return store.PoolIntent{ID: intentID, LeaseID: "lease-1", Status: "waiting"}, nil
		}

		neverClosed := make(chan struct{})
		s := &Server{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:    func() time.Time { return time.Now().UTC() },
			mailboxChanges: func(int64) (<-chan struct{}, time.Duration) {
				return neverClosed, 0
			},
		}

		c, rec := newPoolContext()
		start := time.Now()
		s.waitPoolIntent(c, store.PoolIntent{ID: "intent-3", LeaseID: "lease-1", Status: "waiting"}, 3*time.Second, false)
		elapsed := time.Since(start)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 after revocation, body=%s", rec.Code, rec.Body.String())
		}
		if elapsed >= time.Second {
			t.Fatalf("revoked client disconnect took %v, expected prompt revalidation (~80ms)", elapsed)
		}
		if got := authCalls.Load(); got != 2 {
			t.Fatalf("AuthenticatePoolClient calls = %d, want 2 (initial + 1 revalidation)", got)
		}
	})
}
