package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type fakeLegacyMailStore struct {
	mu       sync.Mutex
	identity domain.MailboxBinding
	idErr    error
	msg      *domain.LatestMessage
	msgErr   error
	selfHeal store.AccountSelfHeal
	touched  int
	picked   int
}

func (f *fakeLegacyMailStore) GetAccountSelfHeal(context.Context, int64) (store.AccountSelfHeal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.selfHeal.State == "" {
		return store.AccountSelfHeal{State: "healthy"}, nil
	}
	return f.selfHeal, nil
}

func (f *fakeLegacyMailStore) GetMailboxIdentityByAPIKeyHash(context.Context, []byte) (domain.MailboxBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.idErr != nil {
		return domain.MailboxBinding{}, f.idErr
	}
	return f.identity, nil
}

func (f *fakeLegacyMailStore) GetLatestMessage(context.Context, int64) (domain.LatestMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.msgErr != nil {
		return domain.LatestMessage{}, f.msgErr
	}
	if f.msg == nil {
		return domain.LatestMessage{}, store.ErrNotFound
	}
	return *f.msg, nil
}

func (f *fakeLegacyMailStore) TouchAliasAccess(context.Context, int64, time.Time) error {
	f.mu.Lock()
	f.touched++
	f.mu.Unlock()
	return nil
}

func (f *fakeLegacyMailStore) RecordMailJourneyLatestPicked(int64, domain.LatestMessage, time.Time) {
	f.mu.Lock()
	f.picked++
	f.mu.Unlock()
}

func (f *fakeLegacyMailStore) ConsumeLatestMessage(context.Context, int64, []byte, time.Time, time.Time, uint32, uint32, time.Time) (bool, error) {
	return true, nil
}

func newTestLegacyMailServer(t *testing.T, now time.Time, st *fakeLegacyMailStore) *Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	srv := &Server{
		cfg: config.Config{
			PollInterval: 30 * time.Second,
			SyncTimeout:  30 * time.Second,
		},
		logger: slog.New(slog.DiscardHandler),
		now:    func() time.Time { return now },
	}
	legacyMailStoreOverrides.Store(srv, st)
	t.Cleanup(func() { legacyMailStoreOverrides.Delete(srv) })
	return srv
}

func invokeLatestMail(srv *Server, binding domain.MailboxBinding, reqCtx context.Context) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mail/latest", nil)
	if reqCtx != nil {
		req = req.WithContext(reqCtx)
	}
	c.Request = req
	c.Set(bindingKey, binding)
	srv.latestMail(c)
	return rec
}

func TestLegacyMailEffectiveLastSyncedAtW1AContract(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-15 * time.Minute)
	freshTime := now.Add(-10 * time.Second)
	keyHash := []byte("alias-key-hash-1")

	sampleMsg := &domain.LatestMessage{
		UIDValidity:  101,
		UID:          202,
		MessageID:    "<code@example.com>",
		InternalDate: now.Add(-30 * time.Second),
		Subject:      "Code 123456",
		TextBody:     "Your verification code is 123456",
		SyncedAt:     oldTime,
	}

	t.Run("account_ok_advances_alias_freshness_after_w1a_empty_sync", func(t *testing.T) {
		binding := domain.MailboxBinding{
			Account: domain.Account{
				ID:             1,
				Enabled:        true,
				ReceiveMode:    domain.ReceiveModeIMAP,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncedAt:   &freshTime,
			},
			Alias: domain.Alias{
				ID:             10,
				AccountID:      1,
				Address:        "a1@icloud.com",
				Enabled:        true,
				APIKeyHash:     keyHash,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncedAt:   &oldTime,
			},
		}
		st := &fakeLegacyMailStore{identity: binding, msg: sampleMsg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return nil })

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 when account.LastSyncStatus==ok advances freshness, got %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Mail-Sync-Degraded"); got != "" {
			t.Fatalf("expected no X-Mail-Sync-Degraded header on clean sync, got %q", got)
		}
	})

	t.Run("new_pending_alias_is_fresh_when_account_ok", func(t *testing.T) {
		binding := domain.MailboxBinding{
			Account: domain.Account{
				ID:             1,
				Enabled:        true,
				ReceiveMode:    domain.ReceiveModeIMAP,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncedAt:   &freshTime,
			},
			Alias: domain.Alias{
				ID:             11,
				AccountID:      1,
				Address:        "new@icloud.com",
				Enabled:        true,
				APIKeyHash:     keyHash,
				LastSyncStatus: domain.SyncStatusPending,
				LastSyncedAt:   nil,
			},
		}
		st := &fakeLegacyMailStore{identity: binding, msg: nil}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return nil })

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 MAIL_NOT_FOUND (not 503) for new alias under ok account, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("account_pending_must_never_advance_freshness", func(t *testing.T) {
		binding := domain.MailboxBinding{
			Account: domain.Account{
				ID:             1,
				Enabled:        true,
				ReceiveMode:    domain.ReceiveModeIMAP,
				LastSyncStatus: domain.SyncStatusPending,
				LastSyncedAt:   &freshTime,
			},
			Alias: domain.Alias{
				ID:             12,
				AccountID:      1,
				Address:        "backlog@icloud.com",
				Enabled:        true,
				APIKeyHash:     keyHash,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncedAt:   &oldTime,
			},
		}
		if eff := effectiveLastSyncedAt(binding); eff == nil || !eff.Equal(oldTime) {
			t.Fatalf("account pending must not advance effectiveLastSyncedAt, got %v want %v", eff, oldTime)
		}
		st := &fakeLegacyMailStore{identity: binding, msg: sampleMsg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return nil })

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 SYNC_UNAVAILABLE when account is pending and alias timestamp is stale, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("alias_error_is_never_treated_as_fresh", func(t *testing.T) {
		binding := domain.MailboxBinding{
			Account: domain.Account{
				ID:             1,
				Enabled:        true,
				ReceiveMode:    domain.ReceiveModeIMAP,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncedAt:   &freshTime,
			},
			Alias: domain.Alias{
				ID:             13,
				AccountID:      1,
				Address:        "err@icloud.com",
				Enabled:        true,
				APIKeyHash:     keyHash,
				LastSyncStatus: domain.SyncStatusError,
				LastSyncedAt:   &freshTime,
			},
		}
		st := &fakeLegacyMailStore{identity: binding, msg: sampleMsg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return nil })

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when alias.LastSyncStatus==error, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestAliasDemandSyncBudgetBoundsForegroundLatency(t *testing.T) {
	prevBudget := demandMailboxSyncBudget
	demandMailboxSyncBudget = 80 * time.Millisecond
	t.Cleanup(func() { demandMailboxSyncBudget = prevBudget })

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-1 * time.Minute)
	keyHash := []byte("alias-key-hash-budget")
	binding := domain.MailboxBinding{
		Account: domain.Account{
			ID:             2,
			Enabled:        true,
			ReceiveMode:    domain.ReceiveModeIMAP,
			LastSyncStatus: domain.SyncStatusOK,
			LastSyncedAt:   &recent,
		},
		Alias: domain.Alias{
			ID:             20,
			AccountID:      2,
			Address:        "budget@icloud.com",
			Enabled:        true,
			APIKeyHash:     keyHash,
			LastSyncStatus: domain.SyncStatusOK,
			LastSyncedAt:   &recent,
		},
	}
	msg := &domain.LatestMessage{
		UIDValidity:  1,
		UID:          2,
		InternalDate: recent,
		Subject:      "OTP 999888",
		TextBody:     "999888",
		SyncedAt:     recent,
	}
	st := &fakeLegacyMailStore{identity: binding, msg: msg}
	srv := newTestLegacyMailServer(t, now, st)
	srv.SetAliasDemandSync(func(ctx context.Context, _ int64) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			return nil
		}
	})

	started := time.Now()
	rec := invokeLatestMail(srv, binding, context.Background())
	elapsed := time.Since(started)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("foreground demand sync took %v, expected bounded ~80ms budget", elapsed)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected bounded degraded 200 after 80ms budget timeout with fresh mail, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Mail-Sync-Degraded"); got != "true" {
		t.Fatalf("X-Mail-Sync-Degraded = %q, want true", got)
	}
}

func TestMailLatestDegradedFreshnessWindow(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	withinWindow := now.Add(-2 * time.Minute)
	tooOld := now.Add(-2 * time.Hour)
	keyHash := []byte("alias-key-hash-degrade")
	msg := &domain.LatestMessage{
		UIDValidity:  5,
		UID:          9,
		InternalDate: withinWindow,
		Subject:      "Code 654321",
		TextBody:     "654321",
		SyncedAt:     withinWindow,
	}

	makeBinding := func(syncedAt *time.Time, status string) domain.MailboxBinding {
		return domain.MailboxBinding{
			Account: domain.Account{
				ID:             3,
				Enabled:        true,
				ReceiveMode:    domain.ReceiveModeIMAP,
				LastSyncStatus: status,
				LastSyncedAt:   syncedAt,
			},
			Alias: domain.Alias{
				ID:             30,
				AccountID:      3,
				Address:        "degrade@icloud.com",
				Enabled:        true,
				APIKeyHash:     keyHash,
				LastSyncStatus: status,
				LastSyncedAt:   syncedAt,
			},
		}
	}

	t.Run("transient_timeout_within_5m_window_degrades_to_200", func(t *testing.T) {
		binding := makeBinding(&withinWindow, domain.SyncStatusOK)
		st := &fakeLegacyMailStore{identity: binding, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return errors.New("read tcp 10.0.0.1:993: i/o timeout")
		})

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected degraded 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Mail-Sync-Degraded") != "true" {
			t.Fatalf("missing X-Mail-Sync-Degraded: true header, got %q", rec.Header().Get("X-Mail-Sync-Degraded"))
		}
		var payload struct {
			Data struct {
				Message struct {
					Subject string `json:"subject"`
				} `json:"message"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if payload.Data.Message.Subject != "Code 654321" {
			t.Fatalf("unexpected message subject %q", payload.Data.Message.Subject)
		}
	})

	t.Run("transient_timeout_beyond_window_returns_503_not_stale_code", func(t *testing.T) {
		binding := makeBinding(&tooOld, domain.SyncStatusOK)
		st := &fakeLegacyMailStore{identity: binding, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return context.DeadlineExceeded
		})

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for stale mail beyond bounded window, got %d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Mail-Sync-Degraded") != "" {
			t.Fatalf("must not set X-Mail-Sync-Degraded on 503 response")
		}
	})

	t.Run("transient_timeout_with_no_stored_message_returns_503", func(t *testing.T) {
		binding := makeBinding(&withinWindow, domain.SyncStatusOK)
		st := &fakeLegacyMailStore{identity: binding, msg: nil}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return context.DeadlineExceeded
		})

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when no cached message exists on sync failure, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("revoked_credentials_during_timeout_return_401", func(t *testing.T) {
		binding := makeBinding(&withinWindow, domain.SyncStatusOK)
		revoked := binding
		revoked.Alias.Enabled = false
		st := &fakeLegacyMailStore{identity: revoked, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return context.DeadlineExceeded
		})

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 when alias disabled during sync timeout, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("auth_failure_never_degrades_to_200", func(t *testing.T) {
		binding := makeBinding(&withinWindow, domain.SyncStatusOK)
		st := &fakeLegacyMailStore{identity: binding, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return errors.New("login IMAP account: AUTHENTICATIONFAILED")
		})

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on IMAP auth failure, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("alias_auth_error_never_degrades_to_200", func(t *testing.T) {
		binding := makeBinding(&withinWindow, domain.SyncStatusOK)
		binding.Alias.LastSyncError = "login IMAP account: AUTHENTICATIONFAILED"
		st := &fakeLegacyMailStore{identity: binding, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return context.DeadlineExceeded
		})

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when alias.LastSyncError is auth failure, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("recent_mail_never_degrades_to_200_on_sync_timeout", func(t *testing.T) {
		binding := makeBinding(&withinWindow, domain.SyncStatusOK)
		st := &fakeLegacyMailStore{identity: binding, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error {
			return context.DeadlineExceeded
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/mail/recent", nil)
		c.Set(bindingKey, binding)
		srv.recentMail(c)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected recentMail to return 503 on sync timeout instead of consuming degraded cache, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("healthy_on_demand_watch_callback_keeps_mailbox_available", func(t *testing.T) {
		binding := makeBinding(&tooOld, domain.SyncStatusOK)
		st := &fakeLegacyMailStore{identity: binding, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetMailboxWatchHealth(func(accountID int64) bool { return accountID == 3 })
		srv.SetAliasDemandSync(func(context.Context, int64) error { return nil })

		rec := invokeLatestMail(srv, binding, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 when on-demand watch health callback reports healthy, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestAliasDemandSyncBudgetDefaultAndClientCancel(t *testing.T) {
	if demandMailboxSyncBudget != 20*time.Second {
		t.Fatalf("demandMailboxSyncBudget = %v, want 20s", demandMailboxSyncBudget)
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-15 * time.Second)
	binding := domain.MailboxBinding{
		Account: domain.Account{
			ID:             4,
			Enabled:        true,
			ReceiveMode:    domain.ReceiveModeIMAP,
			LastSyncStatus: domain.SyncStatusOK,
			LastSyncedAt:   &fresh,
		},
		Alias: domain.Alias{
			ID:             40,
			AccountID:      4,
			Address:        "cancel@icloud.com",
			Enabled:        true,
			APIKeyHash:     []byte("alias-key-hash-cancel"),
			LastSyncStatus: domain.SyncStatusOK,
			LastSyncedAt:   &fresh,
		},
	}
	st := &fakeLegacyMailStore{identity: binding, msg: nil}
	srv := newTestLegacyMailServer(t, now, st)
	srv.SetAliasDemandSync(func(ctx context.Context, _ int64) error {
		<-ctx.Done()
		return ctx.Err()
	})

	reqCtx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(40*time.Millisecond, cancel)

	started := time.Now()
	rec := invokeLatestMail(srv, binding, reqCtx)
	elapsed := time.Since(started)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("client cancel took %v, expected immediate abort well under 20s budget", elapsed)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on client cancel, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestMailLatestAccountErrorWithResidualAliasOKReturns503(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	freshTime := now.Add(-15 * time.Second)
	keyHash := []byte("alias-key-hash-acct-err")

	makeResidualBinding := func() domain.MailboxBinding {
		return domain.MailboxBinding{
			Account: domain.Account{
				ID:             5,
				Enabled:        true,
				ReceiveMode:    domain.ReceiveModeIMAP,
				LastSyncStatus: domain.SyncStatusError,
				LastSyncedAt:   &freshTime,
			},
			Alias: domain.Alias{
				ID:             50,
				AccountID:      5,
				Address:        "residual-ok@icloud.com",
				Enabled:        true,
				APIKeyHash:     keyHash,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncedAt:   &freshTime,
			},
		}
	}

	binding := makeResidualBinding()
	if aliasSnapshotFreshlySynced(binding) {
		t.Fatalf("aliasSnapshotFreshlySynced must return false when account.LastSyncStatus==error even if alias.LastSyncStatus==ok")
	}

	t.Run("empty_snapshot_returns_503_not_404", func(t *testing.T) {
		b := makeResidualBinding()
		st := &fakeLegacyMailStore{identity: b, msg: nil}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return nil })

		rec := invokeLatestMail(srv, b, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 SYNC_UNAVAILABLE (never 404) when account is error and alias is residual ok, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("empty_snapshot_with_transient_error_returns_503_not_404", func(t *testing.T) {
		b := makeResidualBinding()
		st := &fakeLegacyMailStore{identity: b, msg: nil}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return context.DeadlineExceeded })

		rec := invokeLatestMail(srv, b, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on transient sync error with empty snapshot, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cached_message_does_not_degrade_when_account_already_error", func(t *testing.T) {
		b := makeResidualBinding()
		msg := &domain.LatestMessage{
			UIDValidity:  7,
			UID:          8,
			InternalDate: freshTime,
			Subject:      "Old Code",
			TextBody:     "111222",
			SyncedAt:     freshTime,
		}
		st := &fakeLegacyMailStore{identity: b, msg: msg}
		srv := newTestLegacyMailServer(t, now, st)
		srv.SetAliasDemandSync(func(context.Context, int64) error { return context.DeadlineExceeded })

		rec := invokeLatestMail(srv, b, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when account is already in error state, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}
