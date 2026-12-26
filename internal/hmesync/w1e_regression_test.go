package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

// =============================================================================
// 1. [#66.1 P0] 15 分钟 caw-at 不误判根会话过期 + 自动登录优先免密刷新
// =============================================================================

func TestW1E_66_1_ShortLivedCawAtNotExpiredAndWakeUsesRootLifetime(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:          101,
		Email:       "root101@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}
	managed := apple.AccountSession{
		AppleID:         account.Email,
		Region:          apple.RegionGlobal,
		APIKey:          "api-key",
		SCNT:            "scnt-root",
		AuthenticatedAt: now.Add(-20 * time.Minute),
		RefreshedAt:     now.Add(-20 * time.Minute),
		// 15 分钟短生命周期 caw-at 已过期 5 分钟，但根会话 Cookie 仍在 8 小时有效期内。
		ExpiresAt: now.Add(-5 * time.Minute),
		Cookies: []apple.PersistentCookie{
			{Name: "myacinfo", Value: "root-cookie-val", Expires: now.Add(6 * time.Hour)},
		},
	}
	repo := &nativeFirstRenewalRepo{
		account:        account,
		hasAccountSess: true,
		accountSession: domain.AppleWebSession{
			AccountID:       account.ID,
			AppleID:         account.Email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, managed),
			LastValidatedAt: &now,
		},
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:  account.ID,
			Enabled:    true,
			Revision:   1,
			Region:     string(apple.RegionGlobal),
			CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
		},
		autoStates: map[string]domain.AccountAutoLoginState{},
	}
	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatal(err)
	}

	info, err := svc.GetAccountSession(context.Background(), account.ID)
	if err != nil {
		t.Fatalf("GetAccountSession: %v", err)
	}
	if info.Status != StatusAuthenticated {
		t.Fatalf("short-lived caw-at expiry with valid root cookie must remain %q, got %q (health=%q)",
			StatusAuthenticated, info.Status, info.Health)
	}

	wake := svc.nextAutomaticLoginWake(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount, info)
	wantRootDeadline := managed.RefreshedAt.Add(accountRootSessionLifetime)
	if !wake.Equal(wantRootDeadline) {
		t.Fatalf("nextAutomaticLoginWake = %s, want root deadline %s (must not wake at 15m caw-at)", wake, wantRootDeadline)
	}

	// 当根会话被服务端明确拒绝（RefreshRejected=true）时，必须立即判为 StatusExpired。
	managed.RefreshRejected = true
	repo.accountSession.Ciphertext = encodeTestAccountSession(t, managed)
	expiredInfo, err := svc.GetAccountSession(context.Background(), account.ID)
	if err != nil {
		t.Fatalf("GetAccountSession(rejected): %v", err)
	}
	if expiredInfo.Status != StatusExpired {
		t.Fatalf("RefreshRejected session must be %q, got %q", StatusExpired, expiredInfo.Status)
	}
}

type w1eSilentRefreshClient struct {
	stubAppleClient
	refreshFn func(context.Context, apple.AccountSession) (apple.AccountSession, error)
	signInFn  func(context.Context, string, string, apple.Region, *apple.AccountSession) (apple.AccountSession, bool, error)
	refreshes int
	signIns   int
}

func (c *w1eSilentRefreshClient) RefreshAccountSession(ctx context.Context, s apple.AccountSession) (apple.AccountSession, error) {
	c.refreshes++
	return c.refreshFn(ctx, s)
}

func (c *w1eSilentRefreshClient) SignInAccount(ctx context.Context, id, pw string, r apple.Region, prev *apple.AccountSession) (apple.AccountSession, bool, error) {
	c.signIns++
	return c.signInFn(ctx, id, pw, r, prev)
}

func (c *w1eSilentRefreshClient) VerifyAccountCode(context.Context, apple.AccountSession, string) (apple.AccountSession, error) {
	return apple.AccountSession{}, nil
}

func (c *w1eSilentRefreshClient) CreateAccountAlias(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error) {
	return apple.Alias{}, apple.AccountSession{}, nil
}

func TestW1E_66_1_AutoLoginPrefersSilentRefreshOverFullSRP(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:          102,
		Email:       "silent102@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}
	baseSession := func() apple.AccountSession {
		return apple.AccountSession{
			AppleID:         account.Email,
			Region:          apple.RegionGlobal,
			APIKey:          "key-old",
			SCNT:            "scnt-old",
			AuthenticatedAt: now.Add(-30 * time.Minute),
			RefreshedAt:     now.Add(-20 * time.Minute),
			ExpiresAt:       now.Add(-5 * time.Minute),
			Cookies:         []apple.PersistentCookie{{Name: "myacinfo", Value: "root", Expires: now.Add(6 * time.Hour)}},
		}
	}

	makeRepo := func(sess apple.AccountSession) *nativeFirstRenewalRepo {
		return &nativeFirstRenewalRepo{
			account:        account,
			hasAccountSess: true,
			accountSession: domain.AppleWebSession{
				AccountID:       account.ID,
				AppleID:         account.Email,
				Region:          string(apple.RegionGlobal),
				Authenticated:   true,
				Ciphertext:      encodeTestAccountSession(t, sess),
				LastValidatedAt: &now,
			},
			hasAutoCfg: true,
			autoCfg: domain.AccountAutoLoginConfig{
				AccountID: account.ID,
				Enabled:   true,
				Revision:  1,
				Region:    string(apple.RegionGlobal),
			},
			autoStates: map[string]domain.AccountAutoLoginState{},
		}
	}

	t.Run("silent_refresh_success_skips_srp", func(t *testing.T) {
		repo := makeRepo(baseSession())
		client := &w1eSilentRefreshClient{
			refreshFn: func(_ context.Context, s apple.AccountSession) (apple.AccountSession, error) {
				s.APIKey = "key-refreshed"
				s.RefreshedAt = now
				s.ExpiresAt = now.Add(15 * time.Minute)
				return s, nil
			},
			signInFn: func(context.Context, string, string, apple.Region, *apple.AccountSession) (apple.AccountSession, bool, error) {
				t.Fatal("SignInAccount must not be called when RefreshAccountSession succeeds")
				return apple.AccountSession{}, false, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		stamp, _ := svc.automaticSessionStamp(context.Background(), account.ID, domain.AutoLoginChannelAppleAccount)
		attempt := &automaticLoginAttempt{
			account:     account,
			config:      repo.autoCfg,
			channel:     domain.AutoLoginChannelAppleAccount,
			appleID:     account.Email,
			stamp:       stamp,
			generation:  svc.automaticAuthGeneration(account.ID),
			credentials: secure.AccountAutoLoginCredentials{Password: "secret"},
			manual:      true,
			appleCtx:    context.Background(),
		}
		if err := svc.startAutomaticLogin(context.Background(), attempt); err != nil {
			t.Fatalf("startAutomaticLogin: %v", err)
		}
		if client.refreshes != 1 || client.signIns != 0 {
			t.Fatalf("refreshes=%d signIns=%d, want 1 and 0", client.refreshes, client.signIns)
		}
	})

	t.Run("transient_refresh_failure_backs_off_without_srp", func(t *testing.T) {
		repo := makeRepo(baseSession())
		client := &w1eSilentRefreshClient{
			refreshFn: func(_ context.Context, s apple.AccountSession) (apple.AccountSession, error) {
				return s, &apple.Error{StatusCode: http.StatusServiceUnavailable, Kind: apple.ErrService}
			},
			signInFn: func(context.Context, string, string, apple.Region, *apple.AccountSession) (apple.AccountSession, bool, error) {
				t.Fatal("SignInAccount must not be called on transient 503 refresh outage")
				return apple.AccountSession{}, false, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		stamp, _ := svc.automaticSessionStamp(context.Background(), account.ID, domain.AutoLoginChannelAppleAccount)
		attempt := &automaticLoginAttempt{
			account:     account,
			config:      repo.autoCfg,
			channel:     domain.AutoLoginChannelAppleAccount,
			appleID:     account.Email,
			stamp:       stamp,
			generation:  svc.automaticAuthGeneration(account.ID),
			credentials: secure.AccountAutoLoginCredentials{Password: "secret"},
			manual:      true,
			appleCtx:    context.Background(),
		}
		err = svc.startAutomaticLogin(context.Background(), attempt)
		if err == nil {
			t.Fatal("expected transient refresh error returned")
		}
		if client.refreshes != 1 || client.signIns != 0 {
			t.Fatalf("refreshes=%d signIns=%d, want 1 and 0", client.refreshes, client.signIns)
		}
	})

	t.Run("explicit_invalid_session_falls_back_to_srp", func(t *testing.T) {
		repo := makeRepo(baseSession())
		client := &w1eSilentRefreshClient{
			refreshFn: func(_ context.Context, s apple.AccountSession) (apple.AccountSession, error) {
				return s, &apple.Error{StatusCode: http.StatusUnauthorized, Kind: apple.ErrInvalidSession}
			},
			signInFn: func(_ context.Context, id, _ string, r apple.Region, _ *apple.AccountSession) (apple.AccountSession, bool, error) {
				return apple.AccountSession{
					AppleID:         id,
					Region:          r,
					APIKey:          "key-new",
					SCNT:            "scnt-new",
					AuthenticatedAt: now,
					ExpiresAt:       now.Add(15 * time.Minute),
				}, false, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		stamp, _ := svc.automaticSessionStamp(context.Background(), account.ID, domain.AutoLoginChannelAppleAccount)
		attempt := &automaticLoginAttempt{
			account:     account,
			config:      repo.autoCfg,
			channel:     domain.AutoLoginChannelAppleAccount,
			appleID:     account.Email,
			stamp:       stamp,
			generation:  svc.automaticAuthGeneration(account.ID),
			credentials: secure.AccountAutoLoginCredentials{Password: "secret"},
			manual:      true,
			appleCtx:    context.Background(),
		}
		if err := svc.startAutomaticLogin(context.Background(), attempt); err != nil {
			t.Fatalf("startAutomaticLogin fallback: %v", err)
		}
		if client.refreshes != 1 || client.signIns != 1 {
			t.Fatalf("refreshes=%d signIns=%d, want 1 and 1", client.refreshes, client.signIns)
		}
	})
}

// =============================================================================
// 2. [#68.1 P1] accountOnly HTTP 412 不落 pending 且解除 1840 早退死锁
// =============================================================================

type w1eAccountOnlyRepo struct {
	*nativeFirstRenewalRepo
	pending       *domain.PendingAliasAPIKey
	intent        *store.HMECreationIntent
	intentCleared bool
	createCalls   int
	confirmCalls  int
	reviewCalls   int
}

func (r *w1eAccountOnlyRepo) CountEnabledAliasesByAccount(context.Context, int64) (int, error) {
	return 0, nil
}
func (r *w1eAccountOnlyRepo) GetPendingAutoAliasConfirmation(_ context.Context, _ int64) (domain.PendingAliasAPIKey, error) {
	if r.pending == nil {
		return domain.PendingAliasAPIKey{}, store.ErrNotFound
	}
	return *r.pending, nil
}
func (r *w1eAccountOnlyRepo) CreateAliasWithPendingAPIKey(_ context.Context, sess domain.AppleWebSession, alias domain.Alias, key string) (domain.Alias, domain.AppleWebSession, error) {
	r.createCalls++
	alias.ID = 901
	r.pending = &domain.PendingAliasAPIKey{Alias: alias, APIKeyCiphertext: key}
	return alias, sess, nil
}
func (r *w1eAccountOnlyRepo) ConfirmPendingAutoAlias(_ context.Context, sess domain.AppleWebSession, id int64) (domain.Alias, domain.AppleWebSession, error) {
	r.confirmCalls++
	if r.pending != nil && r.pending.ID == id {
		a := r.pending.Alias
		a.Enabled = true
		a.LastSyncError = ""
		r.pending = nil
		return a, sess, nil
	}
	return domain.Alias{}, sess, store.ErrNotFound
}
func (r *w1eAccountOnlyRepo) CreateAliasWithPendingAPIKeyForChannel(ctx context.Context, _ string, sess domain.AppleWebSession, alias domain.Alias, key string) (domain.Alias, domain.AppleWebSession, error) {
	return r.CreateAliasWithPendingAPIKey(ctx, sess, alias, key)
}
func (r *w1eAccountOnlyRepo) ConfirmPendingAutoAliasForChannel(ctx context.Context, _ string, sess domain.AppleWebSession, id int64) (domain.Alias, domain.AppleWebSession, error) {
	return r.ConfirmPendingAutoAlias(ctx, sess, id)
}
func (r *w1eAccountOnlyRepo) GetHMECreationIntent(context.Context, int64) (store.HMECreationIntent, error) {
	if r.intent == nil {
		return store.HMECreationIntent{}, store.ErrNotFound
	}
	return *r.intent, nil
}
func (r *w1eAccountOnlyRepo) ReserveHMECreationIntent(_ context.Context, _ domain.Account, intent store.HMECreationIntent) (store.HMECreationIntent, bool, error) {
	if r.intent != nil {
		return *r.intent, true, nil
	}
	intent.ID = "intent-77"
	intent.LeaseToken = "lease-77"
	r.intent = &intent
	return intent, false, nil
}
func (r *w1eAccountOnlyRepo) CheckpointHMECreationIntent(_ context.Context, intent store.HMECreationIntent, addr, remoteID string, started bool) error {
	if r.intent != nil {
		r.intent.Address = addr
		r.intent.RemoteID = remoteID
		r.intent.RemoteStarted = started
	}
	return nil
}
func (r *w1eAccountOnlyRepo) ReleaseHMECreationIntent(_ context.Context, _ store.HMECreationIntent) error {
	r.intent = nil
	r.intentCleared = true
	return nil
}
func (r *w1eAccountOnlyRepo) SetHMECreationIntentChannel(_ context.Context, _ store.HMECreationIntent, ch string) error {
	if r.intent != nil {
		r.intent.Channel = ch
	}
	return nil
}
func (r *w1eAccountOnlyRepo) SaveAliasCreationCandidateDetail(_ context.Context, _, id int64, channel, remoteID string) error {
	if r.pending != nil && r.pending.ID == id {
		r.pending.CreationChannel = channel
		r.pending.CreationRemoteID = remoteID
	}
	return nil
}
func (r *w1eAccountOnlyRepo) ReviewStaleAccountAliasCandidate(_ context.Context, _, id int64, _ string, _ time.Time) error {
	r.reviewCalls++
	if r.pending != nil && r.pending.ID == id {
		r.pending = nil
		return nil
	}
	return store.ErrNotFound
}
func (r *w1eAccountOnlyRepo) ListReviewPendingAliases(context.Context, int64) ([]domain.PendingAliasAPIKey, error) {
	return nil, nil
}
func (r *w1eAccountOnlyRepo) ConfirmReviewedAliasFromDirectory(context.Context, int64, string) (domain.Alias, error) {
	return domain.Alias{}, store.ErrNotFound
}

type w1ePendingKeyCipher struct{ plainSessionCipher }

func (w1ePendingKeyCipher) EncryptPendingAliasAPIKey(raw string) (string, error) {
	return "pk." + raw, nil
}
func (w1ePendingKeyCipher) EncryptHMEIntentAPIKey(_ int64, raw string) (string, error) {
	return "ik." + raw, nil
}

type w1eAccountOnlyClient struct {
	stubAppleClient
	listFn     func(context.Context, apple.AccountSession) (apple.ListResult, apple.AccountSession, error)
	createFn   func(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error)
	completeFn func(context.Context, apple.AccountSession, string, string, string) (apple.Alias, apple.AccountSession, error)
	detailFn   func(context.Context, apple.AccountSession, apple.Alias) (apple.Alias, apple.AccountSession, error)
}

func (c *w1eAccountOnlyClient) SignInAccount(context.Context, string, string, apple.Region, *apple.AccountSession) (apple.AccountSession, bool, error) {
	return apple.AccountSession{}, false, nil
}
func (c *w1eAccountOnlyClient) VerifyAccountCode(context.Context, apple.AccountSession, string) (apple.AccountSession, error) {
	return apple.AccountSession{}, nil
}
func (c *w1eAccountOnlyClient) CreateAccountAlias(ctx context.Context, s apple.AccountSession, label, note string) (apple.Alias, apple.AccountSession, error) {
	return c.createFn(ctx, s, label, note)
}
func (c *w1eAccountOnlyClient) ListAccountAliases(ctx context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
	return c.listFn(ctx, s)
}
func (c *w1eAccountOnlyClient) CompleteAccountAlias(ctx context.Context, s apple.AccountSession, hme, label, note string) (apple.Alias, apple.AccountSession, error) {
	return c.completeFn(ctx, s, hme, label, note)
}
func (c *w1eAccountOnlyClient) GetAccountAlias(ctx context.Context, s apple.AccountSession, a apple.Alias) (apple.Alias, apple.AccountSession, error) {
	return c.detailFn(ctx, s, a)
}
func (c *w1eAccountOnlyClient) CreateAlias(context.Context, apple.Session, string, string) (apple.Alias, apple.Session, error) {
	return apple.Alias{}, apple.Session{}, errors.New("web CreateAlias must not be called")
}

func TestW1E_68_1_AccountOnly412NotSwallowedAndPendingResumes(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:          201,
		Email:       "acc201@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}
	managed := apple.AccountSession{
		AppleID:         account.Email,
		Region:          apple.RegionGlobal,
		APIKey:          "key-201",
		SCNT:            "scnt-201",
		AuthenticatedAt: now.Add(-10 * time.Minute),
		RefreshedAt:     now.Add(-5 * time.Minute),
		ExpiresAt:       now.Add(10 * time.Minute),
		Cookies:         []apple.PersistentCookie{{Name: "myacinfo", Value: "root", Expires: now.Add(6 * time.Hour)}},
	}

	makeBaseRepo := func() *w1eAccountOnlyRepo {
		return &w1eAccountOnlyRepo{
			nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
				account:        account,
				hasAccountSess: true,
				hasWebSess:     false,
				accountSession: domain.AppleWebSession{
					AccountID:       account.ID,
					AppleID:         account.Email,
					Region:          string(apple.RegionGlobal),
					Authenticated:   true,
					Ciphertext:      encodeTestAccountSession(t, managed),
					LastValidatedAt: &now,
				},
				autoStates: map[string]domain.AccountAutoLoginState{},
			},
		}
	}

	t.Run("http_412_with_generated_hme_does_not_save_pending", func(t *testing.T) {
		repo := makeBaseRepo()
		client := &w1eAccountOnlyClient{
			listFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: account.Email,
					ForwardToEmails:   []string{account.Email},
				}, s, nil
			},
			createFn: func(_ context.Context, s apple.AccountSession, _, _ string) (apple.Alias, apple.AccountSession, error) {
				// 模拟 Step 1 generate 拿到了地址，Step 2 PUT /add/complete 返回 HTTP 412 且无 AnonymousID。
				return apple.Alias{HME: "gen412@icloud.com", Origin: "APPLE_ACCOUNT"}, s,
					&apple.Error{Op: "complete Hide My Email alias", StatusCode: http.StatusPreconditionFailed, Kind: apple.ErrCreationNotAllowed}
			},
		}
		svc, err := New(repo, w1ePendingKeyCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.CreateAlias(context.Background(), account.ID)
		if !errors.Is(err, ErrCreationNotAllowed) || Code(err) != CodeCreationNotAllowed {
			t.Fatalf("expected CodeCreationNotAllowed, got code=%q err=%v", Code(err), err)
		}
		if repo.createCalls != 0 || repo.pending != nil {
			t.Fatalf("HTTP 412 must never persist AnonymousID==\"\" pending alias: createCalls=%d pending=%+v", repo.createCalls, repo.pending)
		}
		if !repo.intentCleared {
			t.Fatal("expected creation intent released after HTTP 412")
		}
	})

	t.Run("account_only_resumes_idempotent_complete_account_alias", func(t *testing.T) {
		repo := makeBaseRepo()
		repo.pending = &domain.PendingAliasAPIKey{
			Alias: domain.Alias{
				ID:               501,
				AccountID:        account.ID,
				AccountEmail:     account.Email,
				Address:          "resume501@icloud.com",
				Label:            "晨光收件-TEST",
				CreationChannel:  "apple_account",
				CreationRemoteID: "",
				Enabled:          false,
				LastSyncError:    domain.AppleAliasConfirmationPending,
				CreatedAt:        now.Add(-5 * time.Minute),
			},
		}
		completedCalls := 0
		client := &w1eAccountOnlyClient{
			listFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: account.Email,
					ForwardToEmails:   []string{account.Email},
				}, s, nil
			},
			completeFn: func(_ context.Context, s apple.AccountSession, hme, label, _ string) (apple.Alias, apple.AccountSession, error) {
				completedCalls++
				return apple.Alias{
					HME:            hme,
					AnonymousID:    "anon-501",
					Label:          label,
					ForwardToEmail: account.Email,
					IsActive:       true,
					Origin:         "APPLE_ACCOUNT",
				}, s, nil
			},
			detailFn: func(_ context.Context, s apple.AccountSession, a apple.Alias) (apple.Alias, apple.AccountSession, error) {
				a.ForwardToEmail = account.Email
				a.IsActive = true
				return a, s, nil
			},
		}
		svc, err := New(repo, w1ePendingKeyCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.CreateAlias(context.Background(), account.ID)
		if err != nil {
			t.Fatalf("expected accountOnly idempotent resume to succeed, got %v", err)
		}
		if completedCalls != 1 || repo.confirmCalls != 1 || got.Address != "resume501@icloud.com" {
			t.Fatalf("completedCalls=%d confirmCalls=%d got=%+v", completedCalls, repo.confirmCalls, got)
		}
	})

	t.Run("account_only_clears_24h_stale_pending_via_review", func(t *testing.T) {
		repo := makeBaseRepo()
		repo.pending = &domain.PendingAliasAPIKey{
			Alias: domain.Alias{
				ID:               502,
				AccountID:        account.ID,
				AccountEmail:     account.Email,
				Address:          "stale502@icloud.com",
				Label:            "stale",
				CreationChannel:  "apple_account",
				CreationRemoteID: "",
				Enabled:          false,
				LastSyncError:    domain.AppleAliasConfirmationPending,
				CreatedAt:        now.Add(-26 * time.Hour),
			},
		}
		client := &w1eAccountOnlyClient{
			listFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: account.Email,
					ForwardToEmails:   []string{account.Email},
				}, s, nil
			},
			createFn: func(_ context.Context, s apple.AccountSession, label, _ string) (apple.Alias, apple.AccountSession, error) {
				return apple.Alias{
					HME:            "fresh503@icloud.com",
					AnonymousID:    "anon-503",
					Label:          label,
					ForwardToEmail: account.Email,
					IsActive:       true,
					Origin:         "APPLE_ACCOUNT",
				}, s, nil
			},
		}
		svc, err := New(repo, w1ePendingKeyCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.CreateAlias(context.Background(), account.ID)
		if err != nil {
			t.Fatalf("expected 24h stale pending review + new alias creation, got %v", err)
		}
		if repo.reviewCalls != 1 || got.Address != "fresh503@icloud.com" {
			t.Fatalf("reviewCalls=%d got=%+v", repo.reviewCalls, got)
		}
	})
}

// =============================================================================
// 3. [#68.2 P1] Native-First 休眠主号退池对账优先走 NativeHMEList
// =============================================================================

type w1eNativeRetirementBackend struct {
	NativeHMEBackend
	listCalls int
	list      apple.ListResult
}

func (b *w1eNativeRetirementBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}
func (b *w1eNativeRetirementBackend) NativeHMEDirectReady(context.Context, int64) (bool, error) {
	return true, nil
}
func (b *w1eNativeRetirementBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	b.listCalls++
	return b.list, nil
}

func TestW1E_68_2_NativeFirstRetirementReconcileUsesNativeList(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:          301,
		Email:       "native301@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo := &nativeFirstRenewalRepo{
		account:    account,
		hasWebSess: false, // 休眠主号无任何 Web 会话
		hasNative:  true,
		nativeSession: domain.NativeSession{
			AccountID:       account.ID,
			Status:          "authenticated",
			HasMMEToken:     true,
			AuthenticatedAt: &now,
			LastValidatedAt: &now,
		},
		autoStates: map[string]domain.AccountAutoLoginState{},
	}
	backend := &w1eNativeRetirementBackend{
		list: apple.ListResult{
			SelectedForwardTo: account.Email,
			ForwardToEmails:   []string{account.Email},
			Aliases: []apple.Alias{
				{HME: "retire301@icloud.com", AnonymousID: "anon-r301", ForwardToEmail: account.Email, IsActive: true},
			},
		},
	}
	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.nativeHME = backend
	})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := svc.retirementDirectory(context.Background(), account.ID)
	if err != nil {
		t.Fatalf("retirementDirectory on native-only account failed: %v", err)
	}
	if backend.listCalls != 1 {
		t.Fatalf("NativeHMEList calls = %d, want 1", backend.listCalls)
	}
	if !batch.valid {
		t.Fatal("expected valid native retirement directory")
	}
	if _, found := batch.directory["retire301@icloud.com"]; !found {
		t.Fatalf("expected retire301@icloud.com in directory, got %+v", batch.directory)
	}
}

// =============================================================================
// 4. [#65.3/.4 P1] 防封去重记账、EgressBreaker 熔断、非手动 Web 保活门禁与 Native 批量删节流
// =============================================================================

type w1eAntiBanGuard struct {
	mu          sync.Mutex
	panicStop   bool
	frozen      bool
	egressOpen  bool
	checkErr    error
	checkCalls  int
	riskRegions []string
	riskErrors  []error
}

func (g *w1eAntiBanGuard) IsPanicStopActive(context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.panicStop
}
func (g *w1eAntiBanGuard) IsAccountRiskFrozen(context.Context, int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.frozen
}
func (g *w1eAntiBanGuard) CheckAntiBanGuard(context.Context, domain.Account, bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkCalls++
	return g.checkErr
}
func (g *w1eAntiBanGuard) IsAccountEgressOpen(domain.Account) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.egressOpen
}
func (g *w1eAntiBanGuard) RecordAccountRiskOutcome(_ context.Context, _ domain.Account, region string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.riskRegions = append(g.riskRegions, region)
	g.riskErrors = append(g.riskErrors, err)
}

type w1eNativeDeleteRepo struct {
	*nativeFirstRenewalRepo
	mu      sync.Mutex
	aliases map[int64]domain.Alias
	deleted []int64
}

func (r *w1eNativeDeleteRepo) GetAlias(_ context.Context, id int64) (domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.aliases[id]
	if !ok {
		return domain.Alias{}, store.ErrNotFound
	}
	return a, nil
}
func (r *w1eNativeDeleteRepo) DeleteAlias(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.aliases, id)
	r.deleted = append(r.deleted, id)
	return nil
}

type w1eNativeDeleteBackend struct {
	NativeHMEBackend
	mu          sync.Mutex
	aliases     []apple.Alias
	deleteTimes []time.Time
	failOnIndex int // 1-based; 0 means no failure
	failErr     error
	deleteCalls int
}

func (b *w1eNativeDeleteBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}
func (b *w1eNativeDeleteBackend) NativeHMEDirectReady(context.Context, int64) (bool, error) {
	return true, nil
}
func (b *w1eNativeDeleteBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	copied := append([]apple.Alias(nil), b.aliases...)
	return apple.ListResult{SelectedForwardTo: "ndel@icloud.com", ForwardToEmails: []string{"ndel@icloud.com"}, Aliases: copied}, nil
}
func (b *w1eNativeDeleteBackend) NativeHMEDeactivate(_ context.Context, _ int64, anonID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.aliases {
		if b.aliases[i].AnonymousID == anonID {
			b.aliases[i].IsActive = false
		}
	}
	return nil
}
func (b *w1eNativeDeleteBackend) NativeHMEDelete(_ context.Context, _ int64, anonID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deleteCalls++
	b.deleteTimes = append(b.deleteTimes, time.Now())
	if b.failOnIndex > 0 && b.deleteCalls == b.failOnIndex {
		return b.failErr
	}
	next := b.aliases[:0]
	for _, a := range b.aliases {
		if a.AnonymousID != anonID {
			next = append(next, a)
		}
	}
	b.aliases = next
	return nil
}

func TestW1E_65_3_4_AntiBanSingleRecordWithRegionAndEgressAndNativeBatch(t *testing.T) {
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)

	t.Run("create_alias_risk_recorded_once_with_region", func(t *testing.T) {
		account := domain.Account{ID: 401, Email: "ab401@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail}
		managed := apple.AccountSession{
			AppleID: account.Email, Region: apple.RegionChina, APIKey: "k", SCNT: "s",
			AuthenticatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour),
			Cookies: []apple.PersistentCookie{{Name: "myacinfo", Value: "v", Expires: now.Add(6 * time.Hour)}},
		}
		repo := &w1eAccountOnlyRepo{
			nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
				account: account, hasAccountSess: true,
				accountSession: domain.AppleWebSession{
					AccountID: account.ID, AppleID: account.Email, Region: string(apple.RegionChina),
					Authenticated: true, Ciphertext: encodeTestAccountSession(t, managed), LastValidatedAt: &now,
				},
				autoStates: map[string]domain.AccountAutoLoginState{},
			},
		}
		guard := &w1eAntiBanGuard{}
		client := &w1eAccountOnlyClient{
			listFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{SelectedForwardTo: account.Email, ForwardToEmails: []string{account.Email}}, s, nil
			},
			createFn: func(_ context.Context, s apple.AccountSession, _, _ string) (apple.Alias, apple.AccountSession, error) {
				return apple.Alias{}, s, &apple.Error{StatusCode: http.StatusForbidden, ServiceCode: "-22421", Kind: apple.ErrService}
			},
		}
		svc, err := New(repo, w1ePendingKeyCipher{}, client, stubLocker{}, WithAntiBanGuard(guard), func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateAlias(context.Background(), account.ID); err == nil {
			t.Fatal("expected risk error from CreateAlias")
		}
		if len(guard.riskRegions) != 1 || guard.riskRegions[0] != string(apple.RegionChina) {
			t.Fatalf("risk must be recorded exactly once with real region %q, got %v", apple.RegionChina, guard.riskRegions)
		}
	})

	t.Run("egress_breaker_blocks_and_non_manual_web_keepalive_checks_guard", func(t *testing.T) {
		account := domain.Account{ID: 402, Email: "ab402@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail}
		web := apple.Session{AppleID: account.Email, Region: apple.RegionGlobal, DSID: "402", AuthenticatedAt: now}
		raw, _ := json.Marshal(web)
		repo := &nativeFirstRenewalRepo{
			account: account, hasWebSess: true,
			webSession: domain.AppleWebSession{
				AccountID: account.ID, AppleID: account.Email, Region: string(apple.RegionGlobal),
				Authenticated: true, Ciphertext: string(raw), LastValidatedAt: &now,
			},
			autoStates: map[string]domain.AccountAutoLoginState{},
		}
		guard := &w1eAntiBanGuard{egressOpen: true}
		validateCalls := 0
		client := &fakeForwardingWebClient{
			validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) {
				validateCalls++
				return s, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, WithAntiBanGuard(guard), func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		err = svc.keepAliveICloudWebSession(context.Background(), account.ID, nil)
		if !errors.Is(err, ErrEgressCircuitOpen) || Code(err) != CodeEgressCircuitOpen {
			t.Fatalf("expected CodeEgressCircuitOpen, got code=%q err=%v", Code(err), err)
		}
		if validateCalls != 0 || guard.checkCalls == 0 {
			t.Fatalf("validateCalls=%d checkCalls=%d, want 0 and >=1", validateCalls, guard.checkCalls)
		}
	})

	t.Run("native_batch_delete_paces_and_defers_after_rate_limit", func(t *testing.T) {
		origInterval := nativeAliasDeletionInterval
		nativeAliasDeletionInterval = 25 * time.Millisecond
		defer func() { nativeAliasDeletionInterval = origInterval }()

		account := domain.Account{ID: 403, Email: "ndel@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeNative}
		repo := &w1eNativeDeleteRepo{
			nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
				account: account, hasNative: true,
				nativeSession: domain.NativeSession{AccountID: account.ID, Status: "authenticated", HasMMEToken: true, AuthenticatedAt: &now, LastValidatedAt: &now},
				autoStates:    map[string]domain.AccountAutoLoginState{},
			},
			aliases: map[int64]domain.Alias{
				1: {ID: 1, AccountID: account.ID, Address: "a1@icloud.com", Enabled: true},
				2: {ID: 2, AccountID: account.ID, Address: "a2@icloud.com", Enabled: true},
				3: {ID: 3, AccountID: account.ID, Address: "a3@icloud.com", Enabled: true},
			},
		}
		backend := &w1eNativeDeleteBackend{
			aliases: []apple.Alias{
				{HME: "a1@icloud.com", AnonymousID: "id1", ForwardToEmail: account.Email, IsActive: true},
				{HME: "a2@icloud.com", AnonymousID: "id2", ForwardToEmail: account.Email, IsActive: true},
				{HME: "a3@icloud.com", AnonymousID: "id3", ForwardToEmail: account.Email, IsActive: true},
			},
			failOnIndex: 2,
			failErr:     &apple.Error{StatusCode: http.StatusTooManyRequests, Kind: apple.ErrRateLimited},
		}
		guard := &w1eAntiBanGuard{}
		svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, WithAntiBanGuard(guard), func(s *Service) {
			s.now = func() time.Time { return now }
			s.nativeHME = backend
		})
		if err != nil {
			t.Fatal(err)
		}
		outcomes, batchErr := svc.DeleteAliases(context.Background(), []int64{1, 2, 3})
		if batchErr != nil {
			t.Fatalf("unexpected batchErr: %v", batchErr)
		}
		if len(outcomes) != 3 {
			t.Fatalf("len(outcomes)=%d, want 3", len(outcomes))
		}
		if outcomes[0].Err != nil {
			t.Fatalf("item 0 failed: %v", outcomes[0].Err)
		}
		if !errors.Is(outcomes[1].Err, ErrRateLimited) {
			t.Fatalf("item 1 want ErrRateLimited, got %v", outcomes[1].Err)
		}
		if !errors.Is(outcomes[2].Err, ErrBatchDeferred) || Code(outcomes[2].Err) != CodeBatchDeferred {
			t.Fatalf("item 2 must be deferred after 429, got code=%q err=%v", Code(outcomes[2].Err), outcomes[2].Err)
		}
		if backend.deleteCalls != 2 {
			t.Fatalf("NativeHMEDelete calls = %d, want 2 (must stop before 3rd)", backend.deleteCalls)
		}
		if len(backend.deleteTimes) == 2 && backend.deleteTimes[1].Sub(backend.deleteTimes[0]) < 15*time.Millisecond {
			t.Fatalf("expected pacing between native deletes, got delta %v", backend.deleteTimes[1].Sub(backend.deleteTimes[0]))
		}
		if guard.checkCalls < 2 {
			t.Fatalf("expected anti-ban checks before native deletes, got %d", guard.checkCalls)
		}
	})
}

// =============================================================================
// 5. [#84.1 P2] 账号保活协程 panic 后 defer 释放全部槽位无死锁
// =============================================================================

type w1ePanicRenewalRepo struct {
	Repository
	mu        sync.Mutex
	accounts  map[int64]domain.Account
	sessions  map[int64]domain.AppleWebSession
	served501 bool
	served502 bool
}

func (r *w1ePanicRenewalRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.accounts[id]
	if !ok {
		return domain.Account{}, store.ErrNotFound
	}
	return a, nil
}
func (r *w1ePanicRenewalRepo) GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}
func (r *w1ePanicRenewalRepo) GetAppleAccountSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return domain.AppleWebSession{}, store.ErrNotFound
	}
	return s, nil
}
func (r *w1ePanicRenewalRepo) UpsertAppleAccountSession(_ context.Context, s domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	r.sessions[s.AccountID] = s
	if s.AccountID == 502 {
		r.served502 = true
	}
	r.mu.Unlock()
	return s, nil
}
func (r *w1ePanicRenewalRepo) DeleteAppleAccountSession(_ context.Context, id int64) error {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
	return nil
}
func (r *w1ePanicRenewalRepo) ListDueAppleAccountSessionIDs(_ context.Context, _ time.Time, _ int, _ int64) ([]int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.served501 {
		r.served501 = true
		return []int64{501, 502}, nil
	}
	if !r.served502 {
		return []int64{502}, nil
	}
	return nil, nil
}

type w1ePanicRenewalClient struct {
	stubAppleClient
	panicked atomic.Int32
	done     chan int64
}

func (c *w1ePanicRenewalClient) RefreshAccountSession(_ context.Context, s apple.AccountSession) (apple.AccountSession, error) {
	if s.AppleID == "panic501@icloud.com" {
		c.panicked.Add(1)
		panic("simulated adapter panic")
	}
	s.RefreshedAt = time.Now().UTC()
	s.ExpiresAt = s.RefreshedAt.Add(15 * time.Minute)
	select {
	case c.done <- 502:
	default:
	}
	return s, nil
}

func TestW1E_84_1_AccountRenewalPanicReleasesSemaphoreAndActiveSlot(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	mkSess := func(id int64, email string) domain.AppleWebSession {
		managed := apple.AccountSession{
			AppleID: email, Region: apple.RegionGlobal, APIKey: "k", SCNT: "s",
			AuthenticatedAt: now.Add(-time.Hour), RefreshedAt: now.Add(-30 * time.Minute),
			ExpiresAt: now.Add(-5 * time.Minute),
			Cookies:   []apple.PersistentCookie{{Name: "myacinfo", Value: "v", Expires: now.Add(6 * time.Hour)}},
		}
		return domain.AppleWebSession{
			AccountID: id, AppleID: email, Region: string(apple.RegionGlobal),
			Authenticated: true, Ciphertext: encodeTestAccountSession(t, managed), LastValidatedAt: &now,
		}
	}
	repo := &w1ePanicRenewalRepo{
		accounts: map[int64]domain.Account{
			501: {ID: 501, Email: "panic501@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail},
			502: {ID: 502, Email: "ok502@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail},
		},
		sessions: map[int64]domain.AppleWebSession{
			501: mkSess(501, "panic501@icloud.com"),
			502: mkSess(502, "ok502@icloud.com"),
		},
	}
	doneCh := make(chan int64, 2)
	client := &w1ePanicRenewalClient{done: doneCh}
	svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.autoLoginWait = func(context.Context, time.Duration) error { return nil }
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	exited := make(chan struct{})
	go func() {
		svc.runAccountSessionRenewal(ctx, nil, ticker.C)
		close(exited)
	}()

	select {
	case id := <-doneCh:
		if id != 502 {
			t.Fatalf("unexpected refreshed id=%d", id)
		}
		if client.panicked.Load() != 1 {
			t.Fatalf("expected account 501 worker to have panicked once, got %d", client.panicked.Load())
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for account 502 renewal after account 501 panicked")
	}
	cancel()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("runAccountSessionRenewal deadlocked on shutdown after worker panic")
	}
}

// =============================================================================
// 6. [P11-01 ~ P11-08] 状态机与一致性全面加固回归
// =============================================================================

type w1eTermsNoSilentClient struct {
	stubAppleClient
	acceptCalls int
}

func (c *w1eTermsNoSilentClient) SignIn(context.Context, string, string, apple.Region, *apple.Session) (apple.Session, bool, error) {
	return apple.Session{AppleID: "terms601@icloud.com", Region: apple.RegionGlobal}, false, apple.ErrTermsRequired
}
func (c *w1eTermsNoSilentClient) AcceptICloudTerms(context.Context, apple.Session, string) (apple.Session, error) {
	c.acceptCalls++
	return apple.Session{}, nil
}

type w1eVerifyCooldownClient struct {
	stubAppleClient
	webReqCalls int
	accReqCalls int
	returnEmpty bool
}

func (c *w1eVerifyCooldownClient) SignIn(_ context.Context, id, _ string, r apple.Region, _ *apple.Session) (apple.Session, bool, error) {
	return apple.Session{
		AppleID: id, Region: r, SCNT: "web-scnt", SessionID: "web-sid",
		WebVerification: &apple.WebVerification{Method: "device"},
	}, true, nil
}
func (c *w1eVerifyCooldownClient) RequestWebVerification(_ context.Context, s apple.Session, _ string, _ int64) (apple.Session, error) {
	c.webReqCalls++
	if c.returnEmpty {
		return apple.Session{}, errors.New("upstream error")
	}
	return s, nil
}
func (c *w1eVerifyCooldownClient) RequestAccountVerification(_ context.Context, s apple.AccountSession, _ string, _ int64) (apple.AccountSession, error) {
	c.accReqCalls++
	if c.returnEmpty {
		return apple.AccountSession{}, errors.New("upstream error")
	}
	return s, nil
}

type w1eWebMailRepo struct {
	*nativeFirstRenewalRepo
	mu                 sync.Mutex
	savedCursors       []string
	failCursorCommitAt int
	upsertCalls        int
}

func (r *w1eWebMailRepo) SaveAppleWebSessionIfCurrent(ctx context.Context, _ domain.Account, _ domain.AppleWebSession, next domain.AppleWebSession) (domain.AppleWebSession, error) {
	return r.UpsertAppleWebSession(ctx, next)
}
func (r *w1eWebMailRepo) UpsertAppleWebSession(_ context.Context, rec domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upsertCalls++
	var sess apple.Session
	if err := json.Unmarshal([]byte(rec.Ciphertext), &sess); err == nil {
		tid := ""
		if sess.WebMailCursor != nil {
			tid = sess.WebMailCursor.ThreadID
		}
		r.savedCursors = append(r.savedCursors, tid)
	}
	if r.failCursorCommitAt > 0 && r.upsertCalls == r.failCursorCommitAt {
		return domain.AppleWebSession{}, errors.New("transient db write error")
	}
	r.webSession = rec
	r.hasWebSess = true
	return rec, nil
}

type w1eWebMailClient struct {
	stubAppleClient
}

func (c *w1eWebMailClient) ReadMailboxMailWithOptions(_ context.Context, s apple.Session, _ apple.WebMailReadOptions) (apple.WebMailResult, apple.Session, error) {
	updated := s
	newCursor := &apple.WebMailCursor{ThreadID: "cursor-new"}
	newState := &apple.WebMailSyncState{InboxID: "state-new"}
	updated.WebMailCursor = newCursor
	updated.WebMailState = newState
	return apple.WebMailResult{
		NextCursor: newCursor,
		NextState:  newState,
	}, updated, nil
}

type w1eLockOrderChecker struct {
	svc    *Service
	acctID int64
	locked atomic.Bool
	t      *testing.T
}

func (l *w1eLockOrderChecker) WithAccountLock(_ context.Context, id int64, fn func() error) error {
	// 验证调用 WithAccountLock 时 operationLock 已被释放（能够立即无阻塞拿到 operation 槽位）。
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	rel, err := l.svc.acquireOperation(ctx, id)
	if err != nil {
		l.t.Errorf("AB-BA lock order violation: operationLock still held while acquiring AccountLock: %v", err)
		return err
	}
	rel()
	l.locked.Store(true)
	defer l.locked.Store(false)
	return fn()
}

func TestW1E_P11_StateMachineAndConsistency(t *testing.T) {
	now := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)

	t.Run("P11_01_no_silent_terms_accept_in_auto_login", func(t *testing.T) {
		account := domain.Account{ID: 601, Email: "terms601@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail}
		repo := &nativeFirstRenewalRepo{
			account:    account,
			hasAutoCfg: true,
			autoCfg:    domain.AccountAutoLoginConfig{AccountID: account.ID, Enabled: true, Revision: 1, Region: string(apple.RegionGlobal)},
			autoStates: map[string]domain.AccountAutoLoginState{},
		}
		client := &w1eTermsNoSilentClient{}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		attempt := &automaticLoginAttempt{
			account: account, config: repo.autoCfg, channel: domain.AutoLoginChannelICloudWeb,
			appleID: account.Email, credentials: secure.AccountAutoLoginCredentials{Password: "pw"}, manual: true, appleCtx: context.Background(),
			started: now,
			state: domain.AccountAutoLoginState{
				AccountID:      account.ID,
				Channel:        domain.AutoLoginChannelICloudWeb,
				ConfigRevision: repo.autoCfg.Revision,
				Status:         "logging_in",
			},
		}
		startErr := svc.startAutomaticLogin(context.Background(), attempt)
		if !errors.Is(startErr, ErrAccountActionRequired) {
			t.Fatalf("expected ErrAccountActionRequired on ErrTermsRequired, got %v", startErr)
		}
		if client.acceptCalls != 0 {
			t.Fatalf("auto login must NEVER silently accept Apple terms, got %d calls", client.acceptCalls)
		}
		svc.finishAutomaticLogin(context.Background(), attempt, startErr, nil)
		st := repo.autoStates[domain.AutoLoginChannelICloudWeb]
		if st.Status != "needs_action" || st.LastErrorCode != "APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED" {
			t.Fatalf("unexpected state after terms required: %+v", st)
		}
	})

	t.Run("P11_02_start_auth_2fa_preserves_existing_web_session", func(t *testing.T) {
		account := domain.Account{ID: 602, Email: "keep602@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
		existing := apple.Session{AppleID: account.Email, Region: apple.RegionGlobal, DSID: "602", AuthenticatedAt: now.Add(-time.Hour)}
		raw, _ := json.Marshal(existing)
		repo := &nativeFirstRenewalRepo{
			account: account, hasWebSess: true,
			webSession: domain.AppleWebSession{
				AccountID: account.ID, AppleID: account.Email, Region: string(apple.RegionGlobal),
				Authenticated: true, Ciphertext: string(raw), LastValidatedAt: &now,
			},
			autoStates: map[string]domain.AccountAutoLoginState{},
		}
		client := &w1eVerifyCooldownClient{}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := svc.StartAuth(context.Background(), 1, account.ID, account.Email, "secret", RegionGlobal)
		if err != nil || res.Status != StatusVerificationRequired {
			t.Fatalf("StartAuth = (%+v, %v), want verification_required", res, err)
		}
		if !repo.hasWebSess || !repo.webSession.Authenticated {
			t.Fatal("entering 2FA challenge must NOT destroy existing usable Web session")
		}
	})

	t.Run("P11_03_verification_resend_cooldown_and_empty_session_guard", func(t *testing.T) {
		curNow := now
		account := domain.Account{ID: 603, Email: "cool603@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
		repo := &nativeFirstRenewalRepo{account: account, autoStates: map[string]domain.AccountAutoLoginState{}}
		client := &w1eVerifyCooldownClient{}
		svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return curNow }
		})
		if err != nil {
			t.Fatal(err)
		}
		auth, err := svc.StartAuth(context.Background(), 1, account.ID, account.Email, "secret", RegionGlobal)
		if err != nil {
			t.Fatalf("StartAuth: %v", err)
		}
		if _, err := svc.RequestAuthCode(context.Background(), 1, account.ID, auth.ChallengeID, "device", 0); err != nil {
			t.Fatalf("first RequestAuthCode: %v", err)
		}
		// 5 秒内再次重发必须被 30s 最小冷却拦截。
		curNow = curNow.Add(5 * time.Second)
		if _, err := svc.RequestAuthCode(context.Background(), 1, account.ID, auth.ChallengeID, "device", 0); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("second RequestAuthCode within cooldown = %v, want ErrRateLimited", err)
		}
		// 超过 30 秒且上游返回空 session 时，不得覆盖原 challenge 的 SCNT/SessionID。
		curNow = curNow.Add(30 * time.Second)
		client.returnEmpty = true
		_, _ = svc.RequestAuthCode(context.Background(), 1, account.ID, auth.ChallengeID, "device", 0)
		svc.challengeMu.Lock()
		savedFlow := svc.challenges[auth.ChallengeID]
		svc.challengeMu.Unlock()
		if savedFlow.session.SCNT != "web-scnt" || savedFlow.session.SessionID != "web-sid" {
			t.Fatalf("empty failed response clobbered web challenge session: %+v", savedFlow.session)
		}

		// 同样验证 Account 通道发码冷却与防覆写。
		svc.challengeMu.Lock()
		if svc.accountAuthChallenges == nil {
			svc.accountAuthChallenges = make(map[int64]accountAuthChallenge)
		}
		svc.accountAuthChallenges[account.ID] = accountAuthChallenge{
			id: "acc-ch-1", owner: 1, identity: identityOf(account),
			session: apple.AccountSession{AppleID: account.Email, SCNT: "acc-scnt", SessionID: "acc-sid", Verification: &apple.WebVerification{Method: "device"}},
			expires: curNow.Add(10 * time.Minute),
		}
		svc.challengeMu.Unlock()
		client.returnEmpty = false
		if _, err := svc.RequestAccountAuthCode(context.Background(), 1, account.ID, "acc-ch-1", "device", 0); err != nil {
			t.Fatalf("first RequestAccountAuthCode: %v", err)
		}
		curNow = curNow.Add(5 * time.Second)
		if _, err := svc.RequestAccountAuthCode(context.Background(), 1, account.ID, "acc-ch-1", "device", 0); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("second RequestAccountAuthCode within cooldown = %v, want ErrRateLimited", err)
		}
		curNow = curNow.Add(30 * time.Second)
		client.returnEmpty = true
		_, _ = svc.RequestAccountAuthCode(context.Background(), 1, account.ID, "acc-ch-1", "device", 0)
		svc.challengeMu.Lock()
		savedAcc := svc.accountAuthChallenges[account.ID]
		svc.challengeMu.Unlock()
		if savedAcc.session.SCNT != "acc-scnt" || savedAcc.session.SessionID != "acc-sid" {
			t.Fatalf("empty failed response clobbered account challenge session: %+v", savedAcc.session)
		}
	})

	t.Run("P11_04_evict_cancel_keeps_evicting_until_old_flow_exits", func(t *testing.T) {
		svc, err := New(&nativeFirstRenewalRepo{}, plainSessionCipher{}, stubAppleClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		_, finishOld, err := svc.beginRuntimeFlow(context.Background(), 604)
		if err != nil {
			t.Fatalf("beginRuntimeFlow old: %v", err)
		}
		evictCtx, cancelEvict := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancelEvict()
		if err := svc.EvictRuntimeAccount(evictCtx, 604); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("EvictRuntimeAccount expected DeadlineExceeded, got %v", err)
		}
		// 旧 flow 尚未 finish 前，evicting 必须持续生效并拒绝新 flow（返回 ErrAccountChanged）。
		if _, _, err := svc.beginRuntimeFlow(context.Background(), 604); !errors.Is(err, ErrAccountChanged) {
			t.Fatalf("new flow must remain rejected while old flow has not converged, got %v", err)
		}
		// 旧 flow 退出后，后台收尾解除 evicting，新 flow 自动恢复可用。
		finishOld()
		deadline := time.Now().Add(time.Second)
		var finishNew func()
		for {
			_, finishNew, err = svc.beginRuntimeFlow(context.Background(), 604)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("new flow after old convergence failed: %v", err)
			}
			time.Sleep(5 * time.Millisecond)
		}
		finishNew()
	})

	t.Run("P11_05_finish_automatic_login_preserves_newer_success", func(t *testing.T) {
		account := domain.Account{ID: 605, Email: "rev605@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
		newerSuccess := now.Add(time.Minute)
		repo := &nativeFirstRenewalRepo{
			account:    account,
			hasAutoCfg: true,
			autoCfg:    domain.AccountAutoLoginConfig{AccountID: account.ID, Enabled: true, Revision: 2, Region: string(apple.RegionGlobal)},
			autoStates: map[string]domain.AccountAutoLoginState{
				domain.AutoLoginChannelICloudWeb: {
					AccountID:      account.ID,
					Channel:        domain.AutoLoginChannelICloudWeb,
					ConfigRevision: 2,
					Status:         "authenticated",
					LastSuccessAt:  &newerSuccess,
				},
			},
		}
		svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		staleAttempt := &automaticLoginAttempt{
			account: account,
			config:  domain.AccountAutoLoginConfig{AccountID: account.ID, Enabled: true, Revision: 1, Region: string(apple.RegionGlobal)},
			channel: domain.AutoLoginChannelICloudWeb,
			started: now,
		}
		svc.finishAutomaticLogin(context.Background(), staleAttempt, ErrUpstream, nil)
		got := repo.autoStates[domain.AutoLoginChannelICloudWeb]
		if got.Status != "authenticated" || got.ConfigRevision != 2 {
			t.Fatalf("stale finish clobbered newer state: %+v", got)
		}
	})

	t.Run("P11_06_failed_account_checkpoint_not_marked_authenticated_true", func(t *testing.T) {
		oldValidated := now.Add(-2 * time.Hour)
		account := domain.Account{ID: 606, Email: "ckpt606@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
		repo := &nativeFirstRenewalRepo{
			account:        account,
			hasAccountSess: true,
			accountSession: domain.AppleWebSession{
				AccountID: account.ID, AppleID: account.Email, Region: string(apple.RegionGlobal),
				Authenticated: true, LastValidatedAt: &oldValidated,
			},
			autoStates: map[string]domain.AccountAutoLoginState{},
		}
		svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		rejected := apple.AccountSession{
			AppleID: account.Email, Region: apple.RegionGlobal, APIKey: "k", SCNT: "s",
			AuthenticatedAt: oldValidated, RefreshedAt: oldValidated,
			RefreshRejected: true, RefreshFailures: 1,
		}
		if err := svc.saveAccountManagementSession(context.Background(), account.ID, rejected); err != nil {
			t.Fatalf("saveAccountManagementSession: %v", err)
		}
		if repo.accountSession.Authenticated {
			t.Fatal("RefreshRejected checkpoint must NOT persist Authenticated=true")
		}
		if repo.accountSession.LastValidatedAt != nil && repo.accountSession.LastValidatedAt.Equal(now) {
			t.Fatal("failed checkpoint must NOT advance LastValidatedAt to now")
		}
	})

	t.Run("P11_07_repair_terms_failure_does_not_forge_ready", func(t *testing.T) {
		svc, err := New(&nativeFirstRenewalRepo{}, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := svc.completeAccountRepairWebTerms(context.Background(), 607, "en_US", RegionGlobal, false, true)
		if err == nil {
			t.Fatal("expected error when setup client is unavailable")
		}
		if res.Status == "ready" || res.TermsAccepted {
			t.Fatalf("setup failure must NOT forge ready/TermsAccepted=true, got %+v", res)
		}
	})

	t.Run("P11_08_webmail_after_publish_retries_and_lock_order_safe", func(t *testing.T) {
		owner := domain.Account{
			ID: 608, Email: "wm608@icloud.com", Enabled: true,
			MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail,
			UpdatedAt: now,
		}
		ownerID := owner.ID
		receiver := domain.MailReceiver{
			ID: 88, Shared: true, Enabled: true,
			ReceiverType: domain.ReceiveModeWebmail, OwnerAccountID: &ownerID,
		}
		initSess := apple.Session{
			AppleID: owner.Email, Region: apple.RegionGlobal, DSID: "608",
			AuthenticatedAt: now.Add(-time.Hour),
			WebMailCursor:   &apple.WebMailCursor{ThreadID: "cursor-old"},
			WebMailState:    &apple.WebMailSyncState{InboxID: "state-old"},
		}
		raw, _ := json.Marshal(initSess)
		repo := &w1eWebMailRepo{
			nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
				account: owner, hasWebSess: true,
				webSession: domain.AppleWebSession{
					AccountID: owner.ID, AppleID: owner.Email, Region: string(apple.RegionGlobal),
					Authenticated: true, Ciphertext: string(raw), CreatedAt: now, UpdatedAt: now, LastValidatedAt: &now,
				},
				autoStates: map[string]domain.AccountAutoLoginState{},
			},
			// 第 1 次是 prePublish 保存，第 2 次（第一次 AfterPublish）故意失败，第 3 次（重试 AfterPublish）成功。
			failCursorCommitAt: 2,
		}
		checker := &w1eLockOrderChecker{acctID: owner.ID, t: t}
		svc, err := New(repo, plainSessionCipher{}, &w1eWebMailClient{}, checker, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatal(err)
		}
		checker.svc = svc

		res, err := svc.ReadSharedReceiverWebMailLocked(context.Background(), receiver, owner)
		if err != nil {
			t.Fatalf("ReadSharedReceiverWebMailLocked: %v", err)
		}
		// 归档发布前的 prePublish 保存绝不可提前推进游标。
		if len(repo.savedCursors) != 1 || repo.savedCursors[0] != "cursor-old" {
			t.Fatalf("prePublish must preserve prior cursor, got savedCursors=%v", repo.savedCursors)
		}
		// 第一次 AfterPublish 失败。
		if err := res.AfterPublish(context.Background()); err == nil {
			t.Fatal("expected first AfterPublish to fail with injected error")
		}
		// 第二次 AfterPublish 重试必须能重新执行并提交新游标（不得被 sync.Once 永久吞掉）。
		if err := res.AfterPublish(context.Background()); err != nil {
			t.Fatalf("second AfterPublish retry must succeed, got %v", err)
		}
		if len(repo.savedCursors) != 3 || repo.savedCursors[2] != "cursor-new" {
			t.Fatalf("expected retry to commit cursor-new, got savedCursors=%v", repo.savedCursors)
		}
	})
}
