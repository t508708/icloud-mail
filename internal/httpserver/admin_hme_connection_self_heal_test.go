package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type selfHealTestHMERepo struct {
	hmesync.Repository
	account   domain.Account
	cfg       domain.AccountAutoLoginConfig
	states    map[string]domain.AccountAutoLoginState
	demandErr error
}

func (r *selfHealTestHMERepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *selfHealTestHMERepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	if r.cfg.AccountID == id {
		return r.cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *selfHealTestHMERepo) ListEnabledAccountAutoLoginConfigs(context.Context) ([]domain.AccountAutoLoginConfig, error) {
	return []domain.AccountAutoLoginConfig{r.cfg}, nil
}

func (r *selfHealTestHMERepo) GetAccountAutoLoginState(_ context.Context, _ int64, channel string) (domain.AccountAutoLoginState, error) {
	if st, ok := r.states[channel]; ok {
		return st, nil
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}

func (r *selfHealTestHMERepo) SaveAccountAutoLoginState(_ context.Context, st domain.AccountAutoLoginState) error {
	if r.states == nil {
		r.states = make(map[string]domain.AccountAutoLoginState)
	}
	r.states[st.Channel] = st
	return nil
}

func (r *selfHealTestHMERepo) RequestAccountAutoLoginDemand(context.Context, int64, int64, []store.AccountAutoLoginDemand, time.Time) error {
	return r.demandErr
}

func (r *selfHealTestHMERepo) GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *selfHealTestHMERepo) GetNativeSession(context.Context, int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *selfHealTestHMERepo) GetNativeDevice(context.Context, int64) (domain.NativeDevice, error) {
	return domain.NativeDevice{}, store.ErrNotFound
}

type selfHealTestLocker struct{}

func (selfHealTestLocker) WithAccountLock(_ context.Context, _ int64, fn func() error) error {
	return fn()
}

type selfHealTestAppleClient struct {
	hmesync.AppleClient
}

type spyNativeAuthHealerHMESync struct {
	stubDemandHMESync
	healCalls []struct {
		accountID        int64
		verifiedRevision int64
	}
	healErr error
}

func (s *spyNativeAuthHealerHMESync) HealAutoLoginStatesOnNativeAuth(_ context.Context, accountID, verifiedRevision int64) error {
	s.healCalls = append(s.healCalls, struct {
		accountID        int64
		verifiedRevision int64
	}{accountID: accountID, verifiedRevision: verifiedRevision})
	return s.healErr
}

func TestAdminHMEConnectionSelfHealInvalidAutoLoginStateMapsTo409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)

	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	account := domain.Account{
		ID:          95,
		Email:       "u95@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}
	ct, err := cipher.EncryptAccountAutoLoginV2(account.ID, account.LoginID(), secure.AccountAutoLoginCredentials{
		Password:   "secret-95",
		CodeURL:    "https://codes.example.com/u95",
		CodeSource: domain.AutoLoginCodeSourceURL,
	})
	if err != nil {
		t.Fatalf("EncryptAccountAutoLoginV2: %v", err)
	}
	repo := &selfHealTestHMERepo{
		account: account,
		cfg: domain.AccountAutoLoginConfig{
			AccountID:             account.ID,
			Enabled:               true,
			Region:                "global",
			CodeSource:            domain.AutoLoginCodeSourceURL,
			CredentialsCiphertext: ct,
			Revision:              2,
		},
		states:    map[string]domain.AccountAutoLoginState{},
		demandErr: store.ErrInvalidAutoLoginState,
	}
	hmeSvc, err := hmesync.New(repo, cipher, selfHealTestAppleClient{}, selfHealTestLocker{})
	if err != nil {
		t.Fatalf("hmesync.New: %v", err)
	}
	t.Cleanup(hmeSvc.Close)

	srv := &Server{
		cipher:  cipher,
		hmeSync: hmeSvc,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:     func() time.Time { return now },
	}
	router := gin.New()
	group := router.Group("/admin/api/v1")
	group.Use(func(c *gin.Context) {
		c.Set(sessionKey, domain.Session{AdminID: 1, Username: "root"})
		c.Set(adminGrantSnapshotKey, &adminGrantSnapshot{adminID: 1, configured: false})
		c.Set("test_account_lookup", func(ctx context.Context, id int64) (domain.Account, error) {
			return repo.GetAccount(ctx, id)
		})
		c.Next()
	})
	group.POST("/accounts/:id/hme-connection", srv.adminAPIRequestHMEConnection)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/95/hme-connection", bytes.NewBufferString(`{"intent":"webmail"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 Conflict (body=%s)", rec.Code, rec.Body.String())
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
	}
	if payload.Error.Code != hmesync.CodeAccountChanged {
		t.Fatalf("error.code = %q, want %q", payload.Error.Code, hmesync.CodeAccountChanged)
	}
}

func TestAdminHMEConnectionSelfHealContextCanceledDoesNotWrite500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 29, 18, 10, 0, 0, time.UTC)

	account := domain.Account{
		ID:          96,
		Email:       "u96@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}

	t.Run("service_returns_context_canceled", func(t *testing.T) {
		srv := &Server{
			hmeSync: &stubHMEConnectionRetryService{err: context.Canceled},
			logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:     func() time.Time { return now },
		}
		router := gin.New()
		group := router.Group("/admin/api/v1")
		group.Use(func(c *gin.Context) {
			c.Set(sessionKey, domain.Session{AdminID: 1, Username: "root"})
			c.Set(adminGrantSnapshotKey, &adminGrantSnapshot{adminID: 1, configured: false})
			c.Set("test_account_lookup", func(context.Context, int64) (domain.Account, error) {
				return account, nil
			})
			c.Next()
		})
		group.POST("/accounts/:id/hme-connection", srv.adminAPIRequestHMEConnection)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/96/hme-connection", bytes.NewBufferString(`{"intent":"connect"}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)

		if rec.Code == http.StatusInternalServerError {
			t.Fatalf("context.Canceled must not write 500, got body=%s", rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("context.Canceled should return without error body, got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("request_context_canceled_during_call", func(t *testing.T) {
		srv := &Server{
			hmeSync: &stubHMEConnectionRetryService{err: errors.New("connection aborted")},
			logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:     func() time.Time { return now },
		}
		router := gin.New()
		group := router.Group("/admin/api/v1")
		group.Use(func(c *gin.Context) {
			c.Set(sessionKey, domain.Session{AdminID: 1, Username: "root"})
			c.Set(adminGrantSnapshotKey, &adminGrantSnapshot{adminID: 1, configured: false})
			c.Set("test_account_lookup", func(context.Context, int64) (domain.Account, error) {
				return account, nil
			})
			c.Next()
		})
		group.POST("/accounts/:id/hme-connection", srv.adminAPIRequestHMEConnection)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/96/hme-connection", bytes.NewBufferString(`{"intent":"connect"}`)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)

		if rec.Code == http.StatusInternalServerError {
			t.Fatalf("canceled request context must not write 500, got body=%s", rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("canceled request context should return without error body, got %d %s", rec.Code, rec.Body.String())
		}
	})
}

func TestAdminHMEConnectionSelfHealSupersededByNativeUsesAuthenticatedAt(t *testing.T) {
	t1 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute) // native real AuthenticatedAt
	t3 := t2.Add(10 * time.Minute) // newer channel demand/attempt
	t4 := t3.Add(10 * time.Minute) // later sub-token validation/updated_at refresh

	nativeSess := domain.NativeSession{
		Status:          "authenticated",
		AuthenticatedAt: &t2,
		LastValidatedAt: &t4,
		UpdatedAt:       t4,
	}

	if !isAutoLoginChannelSupersededByNative(domain.AutoLoginChannelICloudWeb, false, true, nativeSess, domain.AccountAutoLoginState{
		DemandedAt:    &t1,
		LastAttemptAt: &t1,
	}) {
		t.Fatalf("older demand & attempt before native AuthenticatedAt should be superseded")
	}
	if isAutoLoginChannelSupersededByNative(domain.AutoLoginChannelICloudWeb, false, true, nativeSess, domain.AccountAutoLoginState{
		DemandedAt:    &t3,
		LastAttemptAt: &t1,
	}) {
		t.Fatalf("newer demand after native AuthenticatedAt must not be hidden by later LastValidatedAt/UpdatedAt")
	}
	if isAutoLoginChannelSupersededByNative(domain.AutoLoginChannelICloudWeb, false, true, nativeSess, domain.AccountAutoLoginState{
		DemandedAt:    &t1,
		LastAttemptAt: &t3,
	}) {
		t.Fatalf("newer channel attempt after native AuthenticatedAt must not be hidden by sub-token refresh")
	}
	if isAutoLoginChannelSupersededByNative(domain.AutoLoginChannelICloudWeb, true, true, nativeSess, domain.AccountAutoLoginState{
		DemandedAt:    &t1,
		LastAttemptAt: &t1,
	}) {
		t.Fatalf("webmail mode must not hide icloud_web channel state")
	}
	if isAutoLoginChannelSupersededByNative(domain.AutoLoginChannelICloudWeb, false, true, domain.NativeSession{
		Status:    "authenticated",
		UpdatedAt: t4,
	}, domain.AccountAutoLoginState{DemandedAt: &t1}) {
		t.Fatalf("missing native AuthenticatedAt must conservatively not hide demanded channel error")
	}
}

func TestAdminHMEConnectionSelfHealWriteNativeAuthResultGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 29, 18, 20, 0, 0, time.UTC)

	t.Run("heals_only_when_authenticated_and_verified_config_revision_positive", func(t *testing.T) {
		spy := &spyNativeAuthHealerHMESync{}
		srv := &Server{
			hmeSync: spy,
			logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:     func() time.Time { return now },
		}

		// Case 1: VerifiedAutoLoginConfigRevision == 0 (e.g. reused session / sync_device_registration) -> must not heal.
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/78/apple-native-auth", nil)
		c.Set(sessionKey, domain.Session{AdminID: 1, Username: "root"})
		srv.writeNativeAuthResult(c, 78, "apple_native_login", applefamily.NativeAuthResult{Status: "authenticated"}, nil)
		if rec.Code != http.StatusOK || len(spy.healCalls) != 0 {
			t.Fatalf("zero verified revision should return 200 without healing: code=%d calls=%+v", rec.Code, spy.healCalls)
		}

		// Case 2: cross-request 2FA verify with VerifiedAutoLoginConfigRevision=5 -> heals once, error does not block 200.
		spy.healErr = errors.New("transient heal error")
		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/78/apple-native-auth/verify", nil)
		c2.Set(sessionKey, domain.Session{AdminID: 1, Username: "root"})
		srv.writeNativeAuthResult(c2, 78, "apple_native_verify", applefamily.NativeAuthResult{
			Status:                          "authenticated",
			VerifiedAutoLoginConfigRevision: 5,
		}, nil)
		if rec2.Code != http.StatusOK {
			t.Fatalf("heal error must not block native auth 200 response: code=%d body=%s", rec2.Code, rec2.Body.String())
		}
		if len(spy.healCalls) != 1 || spy.healCalls[0].accountID != 78 || spy.healCalls[0].verifiedRevision != 5 {
			t.Fatalf("expected 1 heal call for account 78 with revision=5, got %+v", spy.healCalls)
		}
	})
}
