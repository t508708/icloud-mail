package hmesync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

type trackC2NativeBackend struct {
	NativeHMEBackend
	mu           sync.Mutex
	available    bool
	omitted      bool
	directReady  bool
	version      string
	listFn       func(context.Context, int64) (apple.ListResult, error)
	generateFn   func(context.Context, int64) (apple.Alias, error)
	reserveFn    func(context.Context, int64, string, string, string) (apple.Alias, error)
	refreshFn    func(context.Context, int64) (bool, error)
	listCalls    int
	refreshCalls int
}

func (b *trackC2NativeBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.available, nil
}

func (b *trackC2NativeBackend) NativeHMEDirectReady(context.Context, int64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.directReady, nil
}

func (b *trackC2NativeBackend) NativeHMEOmitted(context.Context, int64) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.omitted, nil
}

func (b *trackC2NativeBackend) NativeHMESessionVersion(context.Context, int64) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.version == "" {
		return "v1", nil
	}
	return b.version, nil
}

func (b *trackC2NativeBackend) RefreshNativeHMEOnDemand(ctx context.Context, id int64) (bool, error) {
	b.mu.Lock()
	b.refreshCalls++
	fn := b.refreshFn
	b.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return true, nil
}

func (b *trackC2NativeBackend) NativeHMEList(ctx context.Context, id int64) (apple.ListResult, error) {
	b.mu.Lock()
	b.listCalls++
	fn := b.listFn
	b.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return apple.ListResult{}, nil
}

func (b *trackC2NativeBackend) NativeHMEGenerate(ctx context.Context, id int64) (apple.Alias, error) {
	b.mu.Lock()
	fn := b.generateFn
	b.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return apple.Alias{}, nil
}

func (b *trackC2NativeBackend) NativeHMEReserve(ctx context.Context, id int64, hme, label, note string) (apple.Alias, error) {
	b.mu.Lock()
	fn := b.reserveFn
	b.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, hme, label, note)
	}
	return apple.Alias{}, nil
}

type trackC2BudgetRepo struct {
	*autoChannelExpiryRepo
	budgetMu      sync.Mutex
	claimedTimes  []time.Time
	releasedTimes []time.Time
	candidateByID map[int64]domain.Alias
}

func (r *trackC2BudgetRepo) ClaimAppleCreationAttempt(_ context.Context, _ int64, now time.Time) error {
	r.budgetMu.Lock()
	defer r.budgetMu.Unlock()
	r.claimedTimes = append(r.claimedTimes, now)
	return nil
}

func (r *trackC2BudgetRepo) ReleaseAppleCreationAttempt(_ context.Context, _ int64, claimedAt time.Time) error {
	r.budgetMu.Lock()
	defer r.budgetMu.Unlock()
	r.releasedTimes = append(r.releasedTimes, claimedAt)
	return nil
}

func (r *trackC2BudgetRepo) PauseAppleCreation(context.Context, int64, time.Time) error {
	return nil
}

func (r *trackC2BudgetRepo) CreateNativeAliasCandidate(_ context.Context, _ domain.Account, alias domain.Alias, _ string) (domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextAliasID++
	alias.ID = r.nextAliasID
	alias.Enabled = false
	alias.LastSyncError = domain.AppleAliasConfirmationPending
	if r.aliases == nil {
		r.aliases = make(map[int64]domain.Alias)
	}
	r.aliases[alias.ID] = alias
	if r.candidateByID == nil {
		r.candidateByID = make(map[int64]domain.Alias)
	}
	r.candidateByID[alias.ID] = alias
	return alias, nil
}

func newTrackC2Repo(accountID int64, email string, now time.Time) *trackC2BudgetRepo {
	base := &autoChannelExpiryRepo{
		account: domain.Account{
			ID:           accountID,
			Email:        email,
			AppleLoginID: email,
			MailboxType:  domain.MailboxTypeICloud,
			ReceiveMode:  domain.ReceiveModeNative,
			Enabled:      true,
		},
		nativeSession: domain.NativeSession{
			AccountID: accountID,
			AppleID:   email,
			Status:    "authenticated",
		},
		hasNative: true,
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:             accountID,
			Enabled:               true,
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: "enc-auto-login",
			Region:                string(apple.RegionGlobal),
			Revision:              1,
		},
		hasAutoCfg: true,
		autoStates: make(map[string]domain.AccountAutoLoginState),
		aliases:    make(map[int64]domain.Alias),
	}
	return &trackC2BudgetRepo{autoChannelExpiryRepo: base}
}

func TestTrackC_MaildomainwsAuthBypassFallbackAndOnDemandProbe(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const (
		accountID = int64(81)
		email     = "trackc-bypass@icloud.com"
	)

	for _, status := range []int{http.StatusUnauthorized, http.StatusMisdirectedRequest, 450} {
		t.Run(fmt.Sprintf("status_%d_auth_bypass_same_slot_fallback", status), func(t *testing.T) {
			currentNow := now
			repo := newTrackC2Repo(accountID, email, currentNow)
			prevAuth := currentNow.Add(-5 * time.Minute)
			managed := apple.AccountSession{
				AppleID:         email,
				Region:          apple.RegionGlobal,
				APIKey:          "acc-key",
				SCNT:            "scnt",
				TrustToken:      "trust",
				SessionToken:    "tok",
				SessionID:       "sid",
				AuthenticatedAt: prevAuth,
				RefreshedAt:     prevAuth,
				ExpiresAt:       currentNow.Add(time.Hour),
			}
			repo.accountSession = domain.AppleWebSession{
				AccountID:       accountID,
				AppleID:         email,
				Region:          string(apple.RegionGlobal),
				Authenticated:   true,
				Ciphertext:      encodeTestAccountSession(t, managed),
				LastValidatedAt: &prevAuth,
			}
			repo.hasAccountSess = true

			accCreated := false
			client := &autoChannelExpiryClient{
				listAccountAliasesFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
					res := apple.ListResult{SelectedForwardTo: email}
					if accCreated {
						res.Aliases = []apple.Alias{{HME: "bypass-fallback@icloud.com", IsActive: true, ForwardToEmail: email}}
					}
					return res, s, nil
				},
				createAccountAliasFn: func(_ context.Context, s apple.AccountSession, label, _ string) (apple.Alias, apple.AccountSession, error) {
					accCreated = true
					return apple.Alias{HME: "bypass-fallback@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
				},
			}
			svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, client, currentNow)
			svc.repo = repo
			svc.now = func() time.Time { return currentNow }

			endpointErr := &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: status}
			backend := &trackC2NativeBackend{
				available:   true,
				directReady: true,
				version:     "ver-1",
				listFn: func(context.Context, int64) (apple.ListResult, error) {
					return apple.ListResult{}, endpointErr
				},
			}
			svc.SetNativeHMEBackend(backend)

			// Even with an authenticated native session (allowNativeWebFallback == false),
			// pure maildomainws 401/421/450 writes a 6h authBypass pause and falls back in the same slot.
			alias, err := svc.CreateAutoAlias(context.Background(), accountID)
			if err != nil {
				t.Fatalf("expected same-slot fallback after maildomainws HTTP %d, got err=%v", status, err)
			}
			if !accCreated || alias.Address != "bypass-fallback@icloud.com" {
				t.Fatalf("expected apple_account fallback alias, got accCreated=%v alias=%+v", accCreated, alias)
			}
			if !svc.nativeHMEHasAuthBypass(context.Background(), accountID) {
				t.Fatal("expected nativeHMEHasAuthBypass to be true after fallback")
			}
			if !svc.nativeHMEBypassed(context.Background(), accountID) {
				t.Fatal("expected nativeHMEBypassed to be true after fallback")
			}
			if ready, err := svc.HasNativeHME(context.Background(), accountID); err != nil || ready {
				t.Fatalf("expected HasNativeHME=false during 6h authBypass pause, got ready=%v err=%v", ready, err)
			}

			// Verify 6h TTL boundary.
			currentNow = now.Add(6*time.Hour - time.Minute)
			if !svc.nativeHMEHasAuthBypass(context.Background(), accountID) {
				t.Fatal("authBypass should still be active at 5h59m")
			}
			currentNow = now.Add(6*time.Hour + time.Minute)
			if svc.nativeHMEHasAuthBypass(context.Background(), accountID) {
				t.Fatal("authBypass should expire after 6h")
			}
		})
	}

	t.Run("true_native_session_expired_never_triggers_auth_bypass", func(t *testing.T) {
		for _, err := range []error{
			applenative.ErrNativeSessionExpired,
			domain.ErrNativeAuthRequired,
			&apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized, Err: applenative.ErrNativeSessionExpired},
			&applenative.NativeSessionRecoveryError{Cause: &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized}},
		} {
			if isNativeHMEEndpointAuthRejected(err) {
				t.Fatalf("error %v must NOT be classified as pure maildomainws endpoint auth rejection", err)
			}
		}
	})

	t.Run("discoverNativeHMEOnDemand_probes_list_when_auth_bypass_active", func(t *testing.T) {
		currentNow := now
		repo := newTrackC2Repo(accountID, email, currentNow)
		svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, &autoChannelExpiryClient{}, currentNow)
		svc.repo = repo
		svc.now = func() time.Time { return currentNow }

		stillRejected := true
		backend := &trackC2NativeBackend{
			available:   true,
			directReady: true,
			version:     "ver-probe",
			listFn: func(context.Context, int64) (apple.ListResult, error) {
				if stillRejected {
					return apple.ListResult{}, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized}
				}
				return apple.ListResult{SelectedForwardTo: email}, nil
			},
			refreshFn: func(context.Context, int64) (bool, error) {
				t.Error("RefreshNativeHMEOnDemand must not be called while authBypass is active")
				return true, nil
			},
		}
		svc.SetNativeHMEBackend(backend)
		svc.storeNativeHMEAuthBypass(context.Background(), accountID, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized})

		// Advance 5h and probe while maildomainws still rejects: must renew authBypass without invalidating.
		currentNow = now.Add(5 * time.Hour)
		if err := svc.discoverNativeHMEOnDemand(context.Background(), accountID); err != nil {
			t.Fatalf("discoverNativeHMEOnDemand while still rejected should return nil, got %v", err)
		}
		if backend.refreshCalls != 0 || backend.listCalls != 1 {
			t.Fatalf("expected 1 live NativeHMEList probe and 0 RefreshNativeHMEOnDemand calls, got list=%d refresh=%d", backend.listCalls, backend.refreshCalls)
		}
		// Must have renewed TTL by another 6h from currentNow (i.e. valid at now+10h).
		currentNow = now.Add(10 * time.Hour)
		if !svc.nativeHMEHasAuthBypass(context.Background(), accountID) {
			t.Fatal("expected authBypass pause to be renewed after live probe still returned 401")
		}

		// Now maildomainws recovers: probe succeeds and clears authBypass.
		stillRejected = false
		if err := svc.discoverNativeHMEOnDemand(context.Background(), accountID); err != nil {
			t.Fatalf("discoverNativeHMEOnDemand on recovery failed: %v", err)
		}
		if svc.nativeHMEHasAuthBypass(context.Background(), accountID) {
			t.Fatal("expected authBypass to be cleared once NativeHMEList probe succeeds")
		}
	})

	t.Run("rememberMissingNativeHME_uses_30m_ttl", func(t *testing.T) {
		currentNow := now
		repo := newTrackC2Repo(accountID, email, currentNow)
		svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, &autoChannelExpiryClient{}, currentNow)
		svc.now = func() time.Time { return currentNow }
		svc.SetNativeHMEBackend(&trackC2NativeBackend{available: true, version: "ver-miss"})

		svc.rememberMissingNativeHME(context.Background(), accountID)
		currentNow = now.Add(29 * time.Minute)
		if !svc.nativeHMEBypassed(context.Background(), accountID) {
			t.Fatal("expected missing native HME pause to stay active at 29m")
		}
		currentNow = now.Add(31 * time.Minute)
		if svc.nativeHMEBypassed(context.Background(), accountID) {
			t.Fatal("expected missing native HME pause to expire after 30m")
		}
	})
}

func TestTrackC_NeverFallbackAfterBudgetClaimedOrConfirmationPending(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const (
		accountID = int64(82)
		email     = "trackc-nodup@icloud.com"
	)

	repo := newTrackC2Repo(accountID, email, now)
	prevAuth := now.Add(-5 * time.Minute)
	managed := apple.AccountSession{
		AppleID:         email,
		Region:          apple.RegionGlobal,
		APIKey:          "acc-key",
		SCNT:            "scnt",
		TrustToken:      "trust",
		SessionToken:    "tok",
		SessionID:       "sid",
		AuthenticatedAt: prevAuth,
		RefreshedAt:     prevAuth,
		ExpiresAt:       now.Add(time.Hour),
	}
	repo.accountSession = domain.AppleWebSession{
		AccountID:       accountID,
		AppleID:         email,
		Region:          string(apple.RegionGlobal),
		Authenticated:   true,
		Ciphertext:      encodeTestAccountSession(t, managed),
		LastValidatedAt: &prevAuth,
	}
	repo.hasAccountSess = true

	legacyCreateCalls := 0
	client := &autoChannelExpiryClient{
		createAccountAliasFn: func(_ context.Context, s apple.AccountSession, label, _ string) (apple.Alias, apple.AccountSession, error) {
			legacyCreateCalls++
			return apple.Alias{HME: "dup-acc@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
		},
		createAliasFn: func(_ context.Context, s apple.Session, label, _ string) (apple.Alias, apple.Session, error) {
			legacyCreateCalls++
			return apple.Alias{HME: "dup-web@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
		},
	}
	svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, client, now)
	svc.repo = repo

	// NativeHMEList and NativeHMEGenerate succeed (budget claimed + remote candidate generated),
	// then NativeHMEReserve and the readback NativeHMEList hit 401 -> ErrAliasConfirmationPending.
	listCall := 0
	backend := &trackC2NativeBackend{
		available:   true,
		directReady: true,
		version:     "ver-nodup",
		listFn: func(context.Context, int64) (apple.ListResult, error) {
			listCall++
			if listCall == 1 {
				return apple.ListResult{SelectedForwardTo: email}, nil
			}
			return apple.ListResult{}, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized}
		},
		generateFn: func(context.Context, int64) (apple.Alias, error) {
			return apple.Alias{HME: "generated-once@icloud.com"}, nil
		},
		reserveFn: func(context.Context, int64, string, string, string) (apple.Alias, error) {
			return apple.Alias{HME: "generated-once@icloud.com"}, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized}
		},
	}
	svc.SetNativeHMEBackend(backend)

	_, err := svc.CreateAutoAlias(context.Background(), accountID)
	if err == nil {
		t.Fatal("expected ErrAliasConfirmationPending when reserve hits 401 after generation")
	}
	if !errors.Is(err, ErrAliasConfirmationPending) || Code(err) != CodeAliasConfirmationPending {
		t.Fatalf("expected ErrAliasConfirmationPending, got err=%v code=%q", err, Code(err))
	}
	if legacyCreateCalls != 0 {
		t.Fatalf("must NEVER fall back to legacy Web/Account creation after native generation/budget claim (got %d calls)", legacyCreateCalls)
	}
	if svc.nativeHMEHasAuthBypass(context.Background(), accountID) {
		t.Fatal("must not write authBypass when returning ErrAliasConfirmationPending")
	}
	if len(repo.claimedTimes) != 1 || len(repo.releasedTimes) != 0 {
		t.Fatalf("expected 1 claimed budget attempt and 0 released after remote generation started, got claimed=%d released=%d", len(repo.claimedTimes), len(repo.releasedTimes))
	}
}

func TestTrackC_EnsureHMEOperationWakesWebUnderAuthBypass(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const (
		accountID = int64(83)
		email     = "trackc-ensure@icloud.com"
	)

	t.Run("auth_bypass_queues_web_connection_demand_instead_of_early_nil", func(t *testing.T) {
		repo := newTrackC2Repo(accountID, email, now)
		svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, &autoChannelExpiryClient{}, now)
		svc.repo = repo
		svc.SetNativeHMEBackend(&trackC2NativeBackend{
			available:   true,
			directReady: true,
			version:     "ver-ensure",
		})
		svc.storeNativeHMEAuthBypass(context.Background(), accountID, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized})

		ensureCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		err := svc.ensureHMEOperation(ensureCtx, accountID, domain.HMEIntentCreate, "auto")
		if err == nil {
			t.Fatal("expected ensureHMEOperation not to return early nil when Web/Account channels are missing under authBypass")
		}
		if len(repo.demands) == 0 {
			t.Fatal("expected ensureHMEOperation to queue connection demand under authBypass")
		}
		// pause.cause (APPLE_HME_AUTH_FAILED) must NOT pollute the returned error.
		if errors.Is(err, apple.ErrHMEAuthentication) || Code(err) == CodeHMEAuthentication {
			t.Fatalf("authBypass pause.cause must not overwrite/join operation error, got %v (code=%q)", err, Code(err))
		}
	})

	t.Run("auth_bypass_does_not_overwrite_ready_web_channel_success", func(t *testing.T) {
		repo := newTrackC2Repo(accountID, email, now)
		prevAuth := now.Add(-5 * time.Minute)
		managed := apple.AccountSession{
			AppleID:         email,
			Region:          apple.RegionGlobal,
			APIKey:          "acc-key",
			SCNT:            "scnt",
			TrustToken:      "trust",
			SessionToken:    "tok",
			SessionID:       "sid",
			AuthenticatedAt: prevAuth,
			RefreshedAt:     prevAuth,
			ExpiresAt:       now.Add(time.Hour),
		}
		repo.accountSession = domain.AppleWebSession{
			AccountID:       accountID,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, managed),
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true

		svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, &autoChannelExpiryClient{}, now)
		svc.repo = repo
		svc.SetNativeHMEBackend(&trackC2NativeBackend{
			available:   true,
			directReady: true,
			version:     "ver-ready",
		})
		svc.storeNativeHMEAuthBypass(context.Background(), accountID, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized})

		if err := svc.ensureHMEOperation(context.Background(), accountID, domain.HMEIntentCreate, "auto"); err != nil {
			t.Fatalf("expected ensureHMEOperation to succeed when apple_account is ready under authBypass, got %v", err)
		}
	})

	t.Run("auth_bypass_preserves_retry_wait_without_hme_auth_failed_pollution", func(t *testing.T) {
		repo := newTrackC2Repo(accountID, email, now)
		retryAt := now.Add(15 * time.Minute)
		repo.autoStates[domain.AutoLoginChannelAppleAccount] = domain.AccountAutoLoginState{
			AccountID:      accountID,
			Channel:        domain.AutoLoginChannelAppleAccount,
			ConfigRevision: 1,
			Status:         "backoff",
			NextAttemptAt:  &retryAt,
		}
		repo.autoStates[domain.AutoLoginChannelICloudWeb] = domain.AccountAutoLoginState{
			AccountID:      accountID,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "backoff",
			NextAttemptAt:  &retryAt,
		}

		svc := newAutoExpiryTestService(t, repo.autoChannelExpiryRepo, &autoChannelExpiryClient{}, now)
		svc.repo = repo
		svc.SetNativeHMEBackend(&trackC2NativeBackend{
			available:   true,
			directReady: true,
			version:     "ver-wait",
		})
		svc.storeNativeHMEAuthBypass(context.Background(), accountID, &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: http.StatusUnauthorized})

		err := svc.ensureHMEOperation(context.Background(), accountID, domain.HMEIntentCreate, "auto")
		if !errors.Is(err, ErrHMEConnectionRetryWait) || Code(err) != CodeConnectionRetryWait {
			t.Fatalf("expected HME_CONNECTION_RETRY_WAIT, got err=%v code=%q", err, Code(err))
		}
		if errors.Is(err, apple.ErrHMEAuthentication) {
			t.Fatalf("authBypass pause.cause must not pollute HME_CONNECTION_RETRY_WAIT: %v", err)
		}
	})
}
