package hmesync

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func TestBackgroundAutoLoginRouteCooldownIsolationAndNoSemHold(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	svc, err := New(&nativeFirstRenewalRepo{}, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.bgAutoLoginMinSpacing = 0
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	const (
		routeA = "http://proxy-a.local:8080"
		routeB = "http://proxy-b.local:8080"
	)

	// 1) Route A hits a 60s 429 cooldown. While Route A waits for its cooldown,
	//    it must NOT hold bgAutoLoginSem, so Route B acquires the permit immediately.
	svc.deferBackgroundAutoLogin(routeA, 60*time.Second)

	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	routeADone := make(chan error, 1)
	go func() {
		releaseA, acquireErr := svc.acquireBackgroundAutoLoginPermit(ctxA, routeA)
		if acquireErr == nil && releaseA != nil {
			releaseA()
		}
		routeADone <- acquireErr
	}()

	// Give Route A a moment to enter its cooldown sleep before checking Route B.
	time.Sleep(25 * time.Millisecond)

	ctxB, cancelB := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelB()
	releaseB, err := svc.acquireBackgroundAutoLoginPermit(ctxB, routeB)
	if err != nil {
		t.Fatalf("route B blocked while route A was cooling down: %v", err)
	}
	releaseB()

	select {
	case errA := <-routeADone:
		t.Fatalf("route A should still be cooling down, exited early with err=%v", errA)
	default:
	}

	cancelA()
	if errA := <-routeADone; !errors.Is(errA, context.Canceled) {
		t.Fatalf("expected route A canceled while waiting cooldown, got %v", errA)
	}

	// 2) Race condition re-check: Route A passes the pre-sem check while sem is held,
	//    cooldown is recorded for Route A while it waits on sem, then sem is released.
	//    Route A must release sem immediately on re-check so Route B can acquire sem.
	svc2, err := New(&nativeFirstRenewalRepo{}, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.bgAutoLoginMinSpacing = 0
	})
	if err != nil {
		t.Fatalf("New svc2: %v", err)
	}
	svc2.bgAutoLoginSem <- struct{}{} // occupy sem

	ctxA2, cancelA2 := context.WithCancel(context.Background())
	defer cancelA2()
	routeA2Done := make(chan error, 1)
	go func() {
		releaseA, acquireErr := svc2.acquireBackgroundAutoLoginPermit(ctxA2, routeA)
		if acquireErr == nil && releaseA != nil {
			releaseA()
		}
		routeA2Done <- acquireErr
	}()

	// Let Route A reach the sem wait, then record cooldown and release sem.
	time.Sleep(25 * time.Millisecond)
	svc2.deferBackgroundAutoLogin(routeA, 60*time.Second)
	<-svc2.bgAutoLoginSem

	// Route B must be able to acquire sem promptly because Route A released it on re-check.
	ctxB2, cancelB2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelB2()
	releaseB2, err := svc2.acquireBackgroundAutoLoginPermit(ctxB2, routeB)
	if err != nil {
		t.Fatalf("route B blocked after route A post-sem cooldown re-check: %v", err)
	}
	releaseB2()

	cancelA2()
	if errA2 := <-routeA2Done; !errors.Is(errA2, context.Canceled) {
		t.Fatalf("expected route A2 canceled after releasing sem, got %v", errA2)
	}

	// 3) Foreground auth re-check: if foreground auth starts while a background
	//    waiter is blocked on sem, acquiring sem must release sem before sleeping.
	svc3, err := New(&nativeFirstRenewalRepo{}, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.bgAutoLoginMinSpacing = 0
	})
	if err != nil {
		t.Fatalf("New svc3: %v", err)
	}
	svc3.bgAutoLoginSem <- struct{}{}
	ctxFG, cancelFG := context.WithCancel(context.Background())
	defer cancelFG()
	fgDone := make(chan error, 1)
	go func() {
		release, acquireErr := svc3.acquireBackgroundAutoLoginPermit(ctxFG, routeB)
		if acquireErr == nil && release != nil {
			release()
		}
		fgDone <- acquireErr
	}()

	time.Sleep(25 * time.Millisecond)
	endFG := svc3.BeginForegroundAuth()
	<-svc3.bgAutoLoginSem

	// Wait briefly for the background goroutine to grab sem, see fgAuthActive > 0, and release sem.
	time.Sleep(25 * time.Millisecond)
	select {
	case svc3.bgAutoLoginSem <- struct{}{}:
		<-svc3.bgAutoLoginSem
	default:
		endFG()
		t.Fatal("background waiter held sem while sleeping for foreground auth")
	}
	endFG()
	cancelFG()
	<-fgDone
}

func TestBackgroundAutoLoginRouteCooldownRespectsSelfPrunesAndCaps(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	var waited []time.Duration

	svc, err := New(&nativeFirstRenewalRepo{}, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		s.autoLoginWait = func(_ context.Context, d time.Duration) error {
			clockMu.Lock()
			waited = append(waited, d)
			now = now.Add(d)
			clockMu.Unlock()
			return nil
		}
		s.bgAutoLoginMinSpacing = 0
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Route A gets a 60s cooldown; a shorter 20s defer must not shrink it.
	const routeA = "http://proxy-a.local:8080"
	svc.deferBackgroundAutoLogin(routeA, 60*time.Second)
	svc.deferBackgroundAutoLogin(routeA, 20*time.Second)

	releaseA, err := svc.acquireBackgroundAutoLoginPermit(context.Background(), routeA)
	if err != nil {
		t.Fatalf("acquireBackgroundAutoLoginPermit(routeA): %v", err)
	}
	releaseA()
	if len(waited) != 1 || waited[0] != 60*time.Second {
		t.Fatalf("route A waited = %v, want [60s]", waited)
	}
	svc.bgAutoLoginGateMu.Lock()
	_, stillPresent := svc.bgAutoLoginRouteCooldowns[routeA]
	svc.bgAutoLoginGateMu.Unlock()
	if stillPresent {
		t.Fatal("expired route A cooldown should have been lazily pruned")
	}

	// Empty / whitespace routeKey normalizes to "direct".
	waited = nil
	svc.deferBackgroundAutoLogin("   ", 45*time.Second)
	releaseDirect, err := svc.acquireBackgroundAutoLoginPermit(context.Background(), "")
	if err != nil {
		t.Fatalf("acquireBackgroundAutoLoginPermit(direct): %v", err)
	}
	releaseDirect()
	if len(waited) != 1 || waited[0] != 45*time.Second {
		t.Fatalf("direct waited = %v, want [45s]", waited)
	}

	// Lazy prune clears expired entries while retaining active ones.
	svc.deferBackgroundAutoLogin("http://expired-1.local:8080", 10*time.Second)
	svc.deferBackgroundAutoLogin("http://expired-2.local:8080", 20*time.Second)
	svc.deferBackgroundAutoLogin("http://active.local:8080", 120*time.Second)

	clockMu.Lock()
	now = now.Add(30 * time.Second)
	clockMu.Unlock()

	svc.deferBackgroundAutoLogin("http://newer.local:8080", 60*time.Second)
	svc.bgAutoLoginGateMu.Lock()
	if _, ok := svc.bgAutoLoginRouteCooldowns["http://expired-1.local:8080"]; ok {
		svc.bgAutoLoginGateMu.Unlock()
		t.Fatal("expired-1 should have been pruned")
	}
	if _, ok := svc.bgAutoLoginRouteCooldowns["http://expired-2.local:8080"]; ok {
		svc.bgAutoLoginGateMu.Unlock()
		t.Fatal("expired-2 should have been pruned")
	}
	if _, ok := svc.bgAutoLoginRouteCooldowns["http://active.local:8080"]; !ok {
		svc.bgAutoLoginGateMu.Unlock()
		t.Fatal("active route should still be present")
	}
	svc.bgAutoLoginRouteCooldowns = make(map[string]time.Time)
	svc.bgAutoLoginGateMu.Unlock()

	// Capacity cap (1024): inserting >1024 active routes evicts the earliest-expiring entries.
	const total = maxBgAutoLoginRouteCooldowns + 76
	for i := 0; i < total; i++ {
		key := fmt.Sprintf("http://route-%04d.local:8080", i)
		svc.deferBackgroundAutoLogin(key, time.Duration(i+10)*time.Second)
	}
	svc.bgAutoLoginGateMu.Lock()
	gotLen := len(svc.bgAutoLoginRouteCooldowns)
	_, oldestPresent := svc.bgAutoLoginRouteCooldowns["http://route-0000.local:8080"]
	_, boundaryEvicted := svc.bgAutoLoginRouteCooldowns["http://route-0075.local:8080"]
	_, boundaryKept := svc.bgAutoLoginRouteCooldowns["http://route-0076.local:8080"]
	_, newestKept := svc.bgAutoLoginRouteCooldowns[fmt.Sprintf("http://route-%04d.local:8080", total-1)]
	svc.bgAutoLoginGateMu.Unlock()

	if gotLen != maxBgAutoLoginRouteCooldowns {
		t.Fatalf("route cooldown map len = %d, want %d", gotLen, maxBgAutoLoginRouteCooldowns)
	}
	if oldestPresent || boundaryEvicted {
		t.Fatalf("earliest-expiring routes were not evicted: oldest=%v boundary75=%v", oldestPresent, boundaryEvicted)
	}
	if !boundaryKept || !newestKept {
		t.Fatalf("later-expiring routes were unexpectedly evicted: boundary76=%v newest=%v", boundaryKept, newestKept)
	}

	// Updating an existing entry at capacity does not evict another entry.
	svc.deferBackgroundAutoLogin("http://route-0076.local:8080", 2*time.Hour)
	svc.bgAutoLoginGateMu.Lock()
	gotLenAfterUpdate := len(svc.bgAutoLoginRouteCooldowns)
	svc.bgAutoLoginGateMu.Unlock()
	if gotLenAfterUpdate != maxBgAutoLoginRouteCooldowns {
		t.Fatalf("len after updating existing key = %d, want %d", gotLenAfterUpdate, maxBgAutoLoginRouteCooldowns)
	}
}

func TestFinishAutomaticLogin429DefersOnlyAccountRoute(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC)
	accountA := domain.Account{
		ID:          301,
		Email:       "route-a@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		Proxy: &domain.AccountProxyConfig{
			Enabled:            true,
			AccountID:          301,
			EndpointCiphertext: "http://alice:secret@proxy-a.local:8080",
		},
	}
	repo := &nativeFirstRenewalRepo{
		account:    accountA,
		autoCfg:    domain.AccountAutoLoginConfig{AccountID: 301, Enabled: true, Revision: 1, Region: "global"},
		autoStates: map[string]domain.AccountAutoLoginState{},
	}
	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	attempt := &automaticLoginAttempt{
		config:  repo.autoCfg,
		account: accountA,
		channel: domain.AutoLoginChannelICloudWeb,
		appleCtx: apple.WithAccountProxy(context.Background(), accountA.ID, netproxy.Config{
			Endpoint: "http://alice:secret@proxy-a.local:8080",
		}),
		state: domain.AccountAutoLoginState{
			AccountID:      301,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Failures:       1,
		},
	}
	svc.finishAutomaticLogin(context.Background(), attempt, &apple.Error{StatusCode: 429, Kind: apple.ErrRateLimited}, nil)

	wantRoute := "http://proxy-a.local:8080"
	svc.bgAutoLoginGateMu.Lock()
	untilA, hasA := svc.bgAutoLoginRouteCooldowns[wantRoute]
	_, hasDirect := svc.bgAutoLoginRouteCooldowns["direct"]
	svc.bgAutoLoginGateMu.Unlock()

	if !hasA || !untilA.Equal(now.Add(60*time.Second)) {
		t.Fatalf("route A cooldown = (%v, %v), want (%v, true)", untilA, hasA, now.Add(60*time.Second))
	}
	if hasDirect {
		t.Fatal("proxy route 429 must not cool down direct route")
	}

	// Broken proxy config falls back safely to "direct".
	brokenAccount := domain.Account{
		ID:          302,
		Email:       "broken@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		Proxy: &domain.AccountProxyConfig{
			Enabled:            true,
			AccountID:          302,
			EndpointCiphertext: "bad-ciphertext",
		},
	}
	brokenRepo := &nativeFirstRenewalRepo{
		account:    brokenAccount,
		autoCfg:    domain.AccountAutoLoginConfig{AccountID: 302, Enabled: true, Revision: 1, Region: "global"},
		autoStates: map[string]domain.AccountAutoLoginState{},
	}
	brokenSvc, err := New(brokenRepo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New brokenSvc: %v", err)
	}
	brokenAttempt := &automaticLoginAttempt{
		config:  brokenRepo.autoCfg,
		account: brokenAccount,
		channel: domain.AutoLoginChannelICloudWeb,
		state: domain.AccountAutoLoginState{
			AccountID:      302,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Failures:       1,
		},
	}
	brokenSvc.finishAutomaticLogin(context.Background(), brokenAttempt, &apple.Error{StatusCode: 429, Kind: apple.ErrRateLimited}, nil)
	brokenSvc.bgAutoLoginGateMu.Lock()
	untilDirect, hasFallbackDirect := brokenSvc.bgAutoLoginRouteCooldowns["direct"]
	brokenSvc.bgAutoLoginGateMu.Unlock()
	if !hasFallbackDirect || !untilDirect.Equal(now.Add(60*time.Second)) {
		t.Fatalf("fallback direct cooldown = (%v, %v), want (%v, true)", untilDirect, hasFallbackDirect, now.Add(60*time.Second))
	}
}

type recordingDemandRepo struct {
	*nativeFirstRenewalRepo
	demands    [][]store.AccountAutoLoginDemand
	applyState bool
}

func (r *recordingDemandRepo) RequestAccountAutoLoginDemand(_ context.Context, _ int64, revision int64, requests []store.AccountAutoLoginDemand, demandedAt time.Time) error {
	copied := append([]store.AccountAutoLoginDemand(nil), requests...)
	r.demands = append(r.demands, copied)
	if r.applyState {
		if r.autoStates == nil {
			r.autoStates = make(map[string]domain.AccountAutoLoginState)
		}
		for _, req := range requests {
			st := req.Expected
			st.ConfigRevision = revision
			ts := demandedAt
			st.DemandedAt = &ts
			if req.ResetBackoff {
				st.Status = "idle"
				st.Failures = 0
				st.LastErrorCode = ""
				st.NextAttemptAt = nil
			} else if req.BypassBackoff && (st.Status == "idle" || st.Status == "retry_wait" || st.Status == "authenticated") {
				if st.Status == "retry_wait" {
					st.Status = "idle"
				}
				st.NextAttemptAt = nil
			}
			r.autoStates[st.Channel] = st
		}
	}
	return nil
}

func newTestDemandService(t *testing.T, now time.Time, state domain.AccountAutoLoginState) (*Service, *recordingDemandRepo) {
	t.Helper()
	repo := &recordingDemandRepo{
		nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
			account: domain.Account{
				ID:          401,
				Email:       "demand401@icloud.com",
				Enabled:     true,
				MailboxType: domain.MailboxTypeICloud,
				ReceiveMode: domain.ReceiveModeWebmail,
			},
			autoCfg: domain.AccountAutoLoginConfig{
				AccountID:             401,
				Enabled:               true,
				Revision:              1,
				CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
				CredentialsCiphertext: "enc-cred",
			},
			hasAutoCfg: true,
			autoStates: map[string]domain.AccountAutoLoginState{
				state.Channel: state,
			},
		},
		applyState: true,
	}
	cipher := stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}
	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		func(s *Service) {
			s.now = func() time.Time { return now }
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc, repo
}

func TestRequestHMEConnectionManualDemandBypassesBackoffWithoutReset(t *testing.T) {
	now := time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)
	nextRetry := now.Add(10 * time.Minute)

	t.Run("manual_operation_demand_bypasses_retry_wait_without_resetting_backoff", func(t *testing.T) {
		state := domain.AccountAutoLoginState{
			AccountID:      401,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "retry_wait",
			Failures:       3,
			LastErrorCode:  "APPLE_UPSTREAM_ERROR",
			NextAttemptAt:  &nextRetry,
		}
		svc, repo := newTestDemandService(t, now, state)

		info, err := svc.requestHMEConnection(
			netproxy.WithManualEgress(context.Background()),
			0,
			401,
			domain.HMEIntentManage,
			domain.AutoLoginChannelICloudWeb,
			hmeOperationDemand,
		)
		if err != nil {
			t.Fatalf("manual operation demand should bypass retry_wait, got err=%v info=%+v", err, info)
		}
		if len(repo.demands) != 1 || len(repo.demands[0]) != 1 {
			t.Fatalf("recorded demands = %+v, want 1 demand with 1 channel", repo.demands)
		}
		got := repo.demands[0][0]
		if !got.BypassBackoff {
			t.Fatalf("expected BypassBackoff=true, got %+v", got)
		}
		if got.ResetBackoff {
			t.Fatalf("manual operation demand must NOT set ResetBackoff=true, got %+v", got)
		}
		if got.ResetAction {
			t.Fatalf("manual operation demand must NOT set ResetAction=true, got %+v", got)
		}
		saved := repo.autoStates[domain.AutoLoginChannelICloudWeb]
		if saved.Failures != 3 || saved.LastErrorCode != "APPLE_UPSTREAM_ERROR" {
			t.Fatalf("historical failure metadata must be preserved, got %+v", saved)
		}
	})

	t.Run("background_operation_demand_keeps_retry_wait_error", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ctx  context.Context
		}{
			{"plain_background", context.Background()},
			{"stripped_manual_egress", netproxy.WithoutManualEgress(netproxy.WithManualEgress(context.Background()))},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := domain.AccountAutoLoginState{
					AccountID:      401,
					Channel:        domain.AutoLoginChannelICloudWeb,
					ConfigRevision: 1,
					Status:         "retry_wait",
					Failures:       3,
					LastErrorCode:  "APPLE_UPSTREAM_ERROR",
					NextAttemptAt:  &nextRetry,
				}
				svc, repo := newTestDemandService(t, now, state)

				info, err := svc.requestHMEConnection(
					tc.ctx,
					0,
					401,
					domain.HMEIntentManage,
					domain.AutoLoginChannelICloudWeb,
					hmeOperationDemand,
				)
				if !errors.Is(err, ErrHMEConnectionRetryWait) {
					t.Fatalf("expected ErrHMEConnectionRetryWait, got err=%v", err)
				}
				if info.NextRetryAt == nil || !info.NextRetryAt.Equal(nextRetry) {
					t.Fatalf("NextRetryAt = %v, want %v", info.NextRetryAt, nextRetry)
				}
				if len(repo.demands) != 1 || len(repo.demands[0]) != 1 {
					t.Fatalf("recorded demands = %+v, want 1 demand", repo.demands)
				}
				got := repo.demands[0][0]
				if got.BypassBackoff || got.ResetBackoff || got.ResetAction {
					t.Fatalf("background demand must not bypass/reset backoff, got %+v", got)
				}
			})
		}
	})

	t.Run("manual_operation_demand_never_clears_needs_action", func(t *testing.T) {
		for _, code := range []string{CodeCredentialsInvalid, CodeAccountLocked} {
			state := domain.AccountAutoLoginState{
				AccountID:      401,
				Channel:        domain.AutoLoginChannelICloudWeb,
				ConfigRevision: 1,
				Status:         "needs_action",
				Failures:       2,
				LastErrorCode:  code,
			}
			svc, repo := newTestDemandService(t, now, state)

			_, err := svc.requestHMEConnection(
				netproxy.WithManualEgress(context.Background()),
				0,
				401,
				domain.HMEIntentManage,
				domain.AutoLoginChannelICloudWeb,
				hmeOperationDemand,
			)
			if !errors.Is(err, ErrHMEConnectionActionRequired) {
				t.Fatalf("code=%s: expected ErrHMEConnectionActionRequired, got %v", code, err)
			}
			if len(repo.demands) != 0 {
				t.Fatalf("code=%s: needs_action must not publish demand, got %+v", code, repo.demands)
			}
		}
	})

	t.Run("manual_operation_demand_does_not_bypass_active_login_states", func(t *testing.T) {
		for _, status := range []string{"logging_in", "waiting_code"} {
			state := domain.AccountAutoLoginState{
				AccountID:      401,
				Channel:        domain.AutoLoginChannelICloudWeb,
				ConfigRevision: 1,
				Status:         status,
				NextAttemptAt:  &nextRetry,
			}
			svc, repo := newTestDemandService(t, now, state)

			_, err := svc.requestHMEConnection(
				netproxy.WithManualEgress(context.Background()),
				0,
				401,
				domain.HMEIntentManage,
				domain.AutoLoginChannelICloudWeb,
				hmeOperationDemand,
			)
			if err != nil {
				t.Fatalf("status=%s: unexpected err=%v", status, err)
			}
			if len(repo.demands) != 1 || len(repo.demands[0]) != 1 {
				t.Fatalf("status=%s: recorded demands = %+v", status, repo.demands)
			}
			got := repo.demands[0][0]
			if got.BypassBackoff || got.ResetBackoff {
				t.Fatalf("status=%s: active login must not set BypassBackoff/ResetBackoff, got %+v", status, got)
			}
		}
	})

	t.Run("explicit_reconnect_still_uses_reset_backoff_not_bypass", func(t *testing.T) {
		state := domain.AccountAutoLoginState{
			AccountID:      401,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "retry_wait",
			Failures:       3,
			LastErrorCode:  "APPLE_UPSTREAM_ERROR",
			NextAttemptAt:  &nextRetry,
		}
		svc, repo := newTestDemandService(t, now, state)

		ctx, cancel := context.WithTimeout(netproxy.WithManualEgress(context.Background()), 30*time.Millisecond)
		defer cancel()
		_, _ = svc.requestHMEConnection(
			ctx,
			1,
			401,
			domain.HMEIntentManage,
			domain.AutoLoginChannelICloudWeb,
			hmeExplicitReconnect,
		)
		if len(repo.demands) != 1 || len(repo.demands[0]) != 1 {
			t.Fatalf("recorded demands = %+v, want 1 demand", repo.demands)
		}
		got := repo.demands[0][0]
		if !got.ResetBackoff || got.BypassBackoff {
			t.Fatalf("explicit reconnect must set ResetBackoff=true and BypassBackoff=false, got %+v", got)
		}
	})
}
