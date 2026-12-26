package hmesync

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type w1cAntiBanGuard struct {
	mu               sync.Mutex
	panicStop        bool
	riskFrozen       bool
	egressOpen       bool
	checkErr         error
	checkCalls       int
	lastCheckManual  bool
	egressCheckCalls int
}

func (g *w1cAntiBanGuard) IsPanicStopActive(context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.panicStop
}

func (g *w1cAntiBanGuard) IsAccountRiskFrozen(context.Context, int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.riskFrozen
}

func (g *w1cAntiBanGuard) CheckAntiBanGuard(ctx context.Context, _ domain.Account, _ bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checkCalls++
	g.lastCheckManual = netproxy.ManualEgress(ctx)
	return g.checkErr
}

func (g *w1cAntiBanGuard) IsAccountEgressOpen(domain.Account) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.egressCheckCalls++
	return g.egressOpen
}

func (g *w1cAntiBanGuard) snapshot() (checkCalls int, lastCheckManual bool, egressCheckCalls int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checkCalls, g.lastCheckManual, g.egressCheckCalls
}

func (g *w1cAntiBanGuard) RecordAccountRiskOutcome(context.Context, domain.Account, string, error) {}

type w1cThreadSafeRepo struct {
	*nativeFirstRenewalRepo
	mu      sync.Mutex
	demands [][]store.AccountAutoLoginDemand
}

func newW1CThreadSafeRepo(accountID int64, state domain.AccountAutoLoginState) *w1cThreadSafeRepo {
	return &w1cThreadSafeRepo{
		nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
			account: domain.Account{
				ID:          accountID,
				Email:       "w1c@icloud.com",
				Enabled:     true,
				MailboxType: domain.MailboxTypeICloud,
				ReceiveMode: domain.ReceiveModeWebmail,
			},
			autoCfg: domain.AccountAutoLoginConfig{
				AccountID:             accountID,
				Enabled:               true,
				Revision:              1,
				Region:                string(apple.RegionGlobal),
				CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
				CredentialsCiphertext: "enc-cred",
			},
			hasAutoCfg: true,
			autoStates: map[string]domain.AccountAutoLoginState{
				state.Channel: state,
			},
		},
	}
}

func (r *w1cThreadSafeRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetAccount(context.Background(), id)
}

func (r *w1cThreadSafeRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetNativeSession(context.Background(), id)
}

func (r *w1cThreadSafeRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetNativeDevice(context.Background(), id)
}

func (r *w1cThreadSafeRepo) GetAppleAccountSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetAppleAccountSession(context.Background(), id)
}

func (r *w1cThreadSafeRepo) UpsertAppleAccountSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.UpsertAppleAccountSession(context.Background(), row)
}

func (r *w1cThreadSafeRepo) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetAppleWebSession(context.Background(), id)
}

func (r *w1cThreadSafeRepo) UpsertAppleWebSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.webSession = row
	r.hasWebSess = true
	return row, nil
}

func (r *w1cThreadSafeRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetAccountAutoLoginConfig(context.Background(), id)
}

func (r *w1cThreadSafeRepo) ListEnabledAccountAutoLoginConfigs(_ context.Context) ([]domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.ListEnabledAccountAutoLoginConfigs(context.Background())
}

func (r *w1cThreadSafeRepo) GetAccountAutoLoginState(_ context.Context, id int64, channel string) (domain.AccountAutoLoginState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.GetAccountAutoLoginState(context.Background(), id, channel)
}

func (r *w1cThreadSafeRepo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nativeFirstRenewalRepo.SaveAccountAutoLoginState(context.Background(), state)
}

func (r *w1cThreadSafeRepo) RequestAccountAutoLoginDemand(_ context.Context, _ int64, revision int64, requests []store.AccountAutoLoginDemand, demandedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.demands = append(r.demands, append([]store.AccountAutoLoginDemand(nil), requests...))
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
	return nil
}

type w1cSignInClient struct {
	stubAppleClient
	mu             sync.Mutex
	calls          int
	manualFlags    []bool
	onSignInCalled func()
	gate           <-chan struct{}
}

func (c *w1cSignInClient) SignIn(ctx context.Context, appleID, _ string, region apple.Region, _ *apple.Session) (apple.Session, bool, error) {
	c.mu.Lock()
	c.calls++
	c.manualFlags = append(c.manualFlags, netproxy.ManualEgress(ctx))
	cb := c.onSignInCalled
	gate := c.gate
	c.mu.Unlock()

	if cb != nil {
		cb()
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return apple.Session{}, false, ctx.Err()
		}
	}
	return apple.Session{
		AppleID:                appleID,
		PrimaryEmail:           appleID,
		Region:                 region,
		DSID:                   "w1c-dsid",
		SessionToken:           "w1c-session-token",
		MailURL:                "https://p10-mailws.icloud.com",
		PremiumMailSettingsURL: "https://p10-maildomainws.icloud.com",
	}, false, nil
}

func (c *w1cSignInClient) snapshot() (int, []bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, append([]bool(nil), c.manualFlags...)
}

func newW1CService(t *testing.T, repo *w1cThreadSafeRepo, client AppleClient, guard AntiBanGuard, now time.Time) *Service {
	t.Helper()
	cipher := stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}
	opts := []Option{
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		func(s *Service) {
			s.now = func() time.Time { return now }
		},
	}
	if guard != nil {
		opts = append(opts, WithAntiBanGuard(guard))
	}
	svc, err := New(repo, cipher, client, stubLocker{}, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc
}

func TestAntiBanGuardManualEgressBypassesEgressBreakerKeepsHardStops(t *testing.T) {
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	account := domain.Account{ID: 701, Email: "w1c@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}

	t.Run("background_blocked_by_egress_breaker", func(t *testing.T) {
		guard := &w1cAntiBanGuard{egressOpen: true}
		repo := newW1CThreadSafeRepo(701, domain.AccountAutoLoginState{AccountID: 701, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1, Status: "idle"})
		svc := newW1CService(t, repo, &w1cSignInClient{}, guard, now)

		err := svc.checkAntiBanGuard(context.Background(), account, true)
		if !errors.Is(err, ErrEgressCircuitOpen) || Code(err) != CodeEgressCircuitOpen {
			t.Fatalf("expected EGRESS_CIRCUIT_OPEN for background ctx, got err=%v code=%s", err, Code(err))
		}
		if guard.lastCheckManual {
			t.Fatal("background ctx unexpectedly reported ManualEgress=true")
		}
		if guard.egressCheckCalls != 1 {
			t.Fatalf("egressCheckCalls = %d, want 1", guard.egressCheckCalls)
		}
	})

	t.Run("manual_bypasses_egress_breaker", func(t *testing.T) {
		guard := &w1cAntiBanGuard{egressOpen: true}
		repo := newW1CThreadSafeRepo(701, domain.AccountAutoLoginState{AccountID: 701, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1, Status: "idle"})
		svc := newW1CService(t, repo, &w1cSignInClient{}, guard, now)

		err := svc.checkAntiBanGuard(netproxy.WithManualEgress(context.Background()), account, true)
		if err != nil {
			t.Fatalf("manual ctx must skip local EgressBreaker, got err=%v", err)
		}
		if !guard.lastCheckManual {
			t.Fatal("manual ctx did not reach CheckAntiBanGuard with ManualEgress=true")
		}
		if guard.egressCheckCalls != 0 {
			t.Fatalf("manual ctx must not query IsAccountEgressOpen, got %d calls", guard.egressCheckCalls)
		}
	})

	t.Run("manual_still_respects_hard_stops", func(t *testing.T) {
		hardErr := wrapError("ANTI_BAN_PANIC_STOP", errors.New("panic stop active"), nil)
		guard := &w1cAntiBanGuard{egressOpen: true, checkErr: hardErr}
		repo := newW1CThreadSafeRepo(701, domain.AccountAutoLoginState{AccountID: 701, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1, Status: "idle"})
		svc := newW1CService(t, repo, &w1cSignInClient{}, guard, now)

		err := svc.checkAntiBanGuard(netproxy.WithManualEgress(context.Background()), account, true)
		if !errors.Is(err, hardErr) || Code(err) != "ANTI_BAN_PANIC_STOP" {
			t.Fatalf("manual ctx must preserve panic stop / hard blocks, got err=%v code=%s", err, Code(err))
		}
	})

	t.Run("manual_executeLoginChannel_propagates_ManualEgress_into_prepareLogin_and_client", func(t *testing.T) {
		guard := &w1cAntiBanGuard{egressOpen: true}
		repo := newW1CThreadSafeRepo(701, domain.AccountAutoLoginState{
			AccountID:      701,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "idle",
		})
		client := &w1cSignInClient{}
		svc := newW1CService(t, repo, client, guard, now)

		// Even if caller passes a plain background ctx, manual=true must inject ManualEgress.
		if err := svc.executeLoginChannel(context.Background(), repo.autoCfg, domain.AutoLoginChannelICloudWeb, nil, true, nil); err != nil {
			t.Fatalf("manual executeLoginChannel failed under open egress breaker: %v", err)
		}
		if !guard.lastCheckManual {
			t.Fatal("prepareLogin -> checkAntiBanGuard did not receive ManualEgress=true")
		}
		if client.calls != 1 || len(client.manualFlags) != 1 || !client.manualFlags[0] {
			t.Fatalf("client SignIn calls=%d manualFlags=%v, want 1 call with ManualEgress=true", client.calls, client.manualFlags)
		}
	})
}

func TestManualAutoLoginBypassesBgSemAndSpacingAndWakesQueued(t *testing.T) {
	now := time.Date(2026, 12, 26, 15, 30, 0, 0, time.UTC)

	t.Run("manual_true_bypasses_full_bgSem_and_30s_spacing", func(t *testing.T) {
		guard := &w1cAntiBanGuard{egressOpen: true}
		repo := newW1CThreadSafeRepo(702, domain.AccountAutoLoginState{
			AccountID:      702,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "idle",
		})
		client := &w1cSignInClient{}
		svc := newW1CService(t, repo, client, guard, now)

		// Saturate bgAutoLoginSem and arm 30s spacing.
		svc.bgAutoLoginSem <- struct{}{}
		defer func() { <-svc.bgAutoLoginSem }()
		svc.bgAutoLoginGateMu.Lock()
		svc.bgAutoLoginLastAt = now
		svc.bgAutoLoginGateMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		if err := svc.executeLoginChannel(ctx, repo.autoCfg, domain.AutoLoginChannelICloudWeb, nil, true, nil); err != nil {
			t.Fatalf("manual=true blocked by bgAutoLoginSem/spacing: %v", err)
		}
		if client.calls != 1 || !client.manualFlags[0] {
			t.Fatalf("expected 1 manual SignIn, got calls=%d flags=%v", client.calls, client.manualFlags)
		}
	})

	t.Run("explicit_reconnect_and_manual_operation_demand_bypass_bgSem_spacing_and_egress_breaker", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			call func(*Service) error
		}{
			{
				name: "hmeExplicitReconnect",
				call: func(s *Service) error {
					// Run RequestHMEConnection in background while we satisfy login via runAutomaticLoginChannel.
					done := make(chan error, 1)
					go func() {
						_, err := s.RequestHMEConnection(context.Background(), 1, 703, domain.HMEIntentWebmail)
						done <- err
					}()
					// Wait until demand & manual priority are registered, then run the account scheduler path.
					deadline := time.Now().Add(500 * time.Millisecond)
					for time.Now().Before(deadline) {
						s.bgAutoLoginGateMu.Lock()
						_, hasPrio := s.manualAutoLoginPriority[keepAliveRecoveryKey{accountID: 703, channel: domain.AutoLoginChannelICloudWeb}]
						s.bgAutoLoginGateMu.Unlock()
						if hasPrio {
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
					s.runAutomaticLoginChannel(context.Background(), s.repo.(*w1cThreadSafeRepo).autoCfg, domain.AutoLoginChannelICloudWeb, nil)
					select {
					case err := <-done:
						return err
					case <-time.After(2 * time.Second):
						return errors.New("RequestHMEConnection timed out waiting for completion")
					}
				},
			},
			{
				name: "hmeOperationDemand_with_ManualEgress",
				call: func(s *Service) error {
					if _, err := s.requestHMEConnection(
						netproxy.WithManualEgress(context.Background()),
						0,
						703,
						domain.HMEIntentManage,
						domain.AutoLoginChannelICloudWeb,
						hmeOperationDemand,
					); err != nil {
						return err
					}
					s.runAutomaticLoginChannel(context.Background(), s.repo.(*w1cThreadSafeRepo).autoCfg, domain.AutoLoginChannelICloudWeb, nil)
					return nil
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				guard := &w1cAntiBanGuard{egressOpen: true}
				repo := newW1CThreadSafeRepo(703, domain.AccountAutoLoginState{
					AccountID:      703,
					Channel:        domain.AutoLoginChannelICloudWeb,
					ConfigRevision: 1,
					Status:         "idle",
				})
				client := &w1cSignInClient{}
				svc := newW1CService(t, repo, client, guard, now)

				// Saturate bgAutoLoginSem and arm 30s spacing.
				svc.bgAutoLoginSem <- struct{}{}
				defer func() { <-svc.bgAutoLoginSem }()
				svc.bgAutoLoginGateMu.Lock()
				svc.bgAutoLoginLastAt = now
				svc.bgAutoLoginGateMu.Unlock()

				if err := tc.call(svc); err != nil {
					t.Fatalf("%s failed: %v", tc.name, err)
				}
				calls, flags := client.snapshot()
				if calls != 1 || len(flags) != 1 || !flags[0] {
					t.Fatalf("%s: SignIn calls=%d manualFlags=%v, want 1 call with ManualEgress=true", tc.name, calls, flags)
				}
				if _, lastManual, _ := guard.snapshot(); !lastManual {
					t.Fatalf("%s: anti-ban guard did not see ManualEgress=true", tc.name)
				}
			})
		}
	})

	t.Run("background_demand_still_blocked_by_bgSem", func(t *testing.T) {
		repo := newW1CThreadSafeRepo(704, domain.AccountAutoLoginState{
			AccountID:      704,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "idle",
		})
		client := &w1cSignInClient{}
		svc := newW1CService(t, repo, client, nil, now)

		if _, err := svc.requestHMEConnection(
			context.Background(),
			0,
			704,
			domain.HMEIntentManage,
			domain.AutoLoginChannelICloudWeb,
			hmeOperationDemand,
		); err != nil {
			t.Fatalf("background requestHMEConnection: %v", err)
		}

		// Saturate bgAutoLoginSem; background login must stay blocked until canceled.
		svc.bgAutoLoginSem <- struct{}{}
		defer func() { <-svc.bgAutoLoginSem }()
		svc.bgAutoLoginMinSpacing = 0

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		err := svc.executeLoginChannel(ctx, repo.autoCfg, domain.AutoLoginChannelICloudWeb, nil, false, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("background auto-login should stay gated by bgAutoLoginSem, got err=%v", err)
		}
		if client.calls != 0 {
			t.Fatalf("background auto-login unexpectedly invoked SignIn %d times while sem held", client.calls)
		}
	})

	t.Run("queued_waiter_wakes_and_promotes_without_holding_bgSem", func(t *testing.T) {
		repo := newW1CThreadSafeRepo(705, domain.AccountAutoLoginState{
			AccountID:      705,
			Channel:        domain.AutoLoginChannelICloudWeb,
			ConfigRevision: 1,
			Status:         "idle",
		})
		svc := newW1CService(t, repo, &w1cSignInClient{}, nil, now)

		// Occupy sem and arm 30s spacing so background waiter blocks immediately.
		svc.bgAutoLoginSem <- struct{}{}
		defer func() { <-svc.bgAutoLoginSem }()
		svc.bgAutoLoginGateMu.Lock()
		svc.bgAutoLoginLastAt = now
		svc.bgAutoLoginGateMu.Unlock()

		type permitResult struct {
			release  func()
			promoted bool
			err      error
		}
		done := make(chan permitResult, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		go func() {
			rel, promoted, err := svc.acquireBackgroundAutoLoginPermitForChannel(ctx, 705, domain.AutoLoginChannelICloudWeb, "direct")
			done <- permitResult{release: rel, promoted: promoted, err: err}
		}()

		// Wait until waiter registers its wake entry.
		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) {
			svc.bgAutoLoginGateMu.Lock()
			_, waiting := svc.manualAutoLoginWake[705]
			svc.bgAutoLoginGateMu.Unlock()
			if waiting {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		start := time.Now()
		svc.markManualAutoLoginPriority(705, []string{domain.AutoLoginChannelICloudWeb})

		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("expected promotion without error, got %v", res.err)
			}
			if !res.promoted {
				t.Fatal("expected promoted=true when manual priority wakes waiter")
			}
			if res.release != nil {
				t.Fatal("promoted manual waiter must not hold bgAutoLoginSem (release must be nil)")
			}
			if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
				t.Fatalf("promotion took too long: %v", elapsed)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("background waiter was not woken by markManualAutoLoginPriority")
		}
	})
}

func TestRequestHMEConnectionHighPrioritySameAccountMutex(t *testing.T) {
	now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
	demandedAt := now
	repo := newW1CThreadSafeRepo(706, domain.AccountAutoLoginState{
		AccountID:      706,
		Channel:        domain.AutoLoginChannelICloudWeb,
		ConfigRevision: 1,
		Status:         "idle",
		DemandedAt:     &demandedAt,
	})
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var signInCount atomic.Int32
	client := &w1cSignInClient{
		gate: release,
		onSignInCalled: func() {
			signInCount.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
		},
	}
	svc := newW1CService(t, repo, client, &w1cAntiBanGuard{egressOpen: true}, now)

	// Even with bgAutoLoginSem saturated and manual priority set, two concurrent
	// runs for the same account+channel must remain mutually exclusive.
	svc.bgAutoLoginSem <- struct{}{}
	defer func() { <-svc.bgAutoLoginSem }()
	svc.markManualAutoLoginPriority(706, []string{domain.AutoLoginChannelICloudWeb})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		svc.runAutomaticLoginChannel(context.Background(), repo.autoCfg, domain.AutoLoginChannelICloudWeb, nil)
	}()

	select {
	case <-started:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("first high-priority login did not start")
	}

	// Second concurrent attempt on the same account+channel must return immediately without duplicate SignIn.
	svc.markManualAutoLoginPriority(706, []string{domain.AutoLoginChannelICloudWeb})
	secondDone := make(chan struct{})
	go func() {
		svc.runAutomaticLoginChannel(context.Background(), repo.autoCfg, domain.AutoLoginChannelICloudWeb, nil)
		close(secondDone)
	}()

	select {
	case <-secondDone:
	case <-time.After(300 * time.Millisecond):
		close(release)
		t.Fatal("second same-account concurrent login should deduplicate via automaticLoginFlight")
	}

	close(release)
	wg.Wait()

	if got := signInCount.Load(); got != 1 {
		t.Fatalf("same-account SignIn calls = %d, want 1", got)
	}
}

func TestManualPriorityChannelOrderAndCrossChannelYield(t *testing.T) {
	now := time.Date(2026, 12, 26, 16, 30, 0, 0, time.UTC)
	svc := &Service{
		now:                   func() time.Time { return now },
		bgAutoLoginMinSpacing: 30 * time.Second,
	}

	// Default order starts with apple_account.
	gotDefault := svc.orderedAutomaticLoginChannels(88)
	if len(gotDefault) != 2 || gotDefault[0] != domain.AutoLoginChannelAppleAccount || gotDefault[1] != domain.AutoLoginChannelICloudWeb {
		t.Fatalf("default order = %v, want [apple_account icloud_web]", gotDefault)
	}

	// Manual priority for icloud_web reorders icloud_web ahead of apple_account.
	svc.markManualAutoLoginPriority(88, []string{domain.AutoLoginChannelICloudWeb})
	gotManual := svc.orderedAutomaticLoginChannels(88)
	if len(gotManual) != 2 || gotManual[0] != domain.AutoLoginChannelICloudWeb || gotManual[1] != domain.AutoLoginChannelAppleAccount {
		t.Fatalf("manual web order = %v, want [icloud_web apple_account]", gotManual)
	}

	// Consume the marker and verify active background apple_account yields
	// immediately when a manual icloud_web demand arrives mid-cooldown.
	if !svc.consumeManualAutoLoginPriority(88, domain.AutoLoginChannelICloudWeb) {
		t.Fatal("expected to consume manual priority")
	}
	svc.bgAutoLoginGateMu.Lock()
	svc.bgAutoLoginRouteCooldowns = map[string]time.Time{"route-hot": now.Add(60 * time.Second)}
	svc.bgAutoLoginGateMu.Unlock()

	yieldedCh := make(chan error, 1)
	go func() {
		release, promoted, err := svc.acquireBackgroundAutoLoginPermitForChannel(
			context.Background(), 88, domain.AutoLoginChannelAppleAccount, "route-hot",
		)
		if release != nil {
			release()
		}
		if promoted {
			yieldedCh <- errors.New("unexpected promotion for non-target apple_account channel")
			return
		}
		yieldedCh <- err
	}()

	time.Sleep(25 * time.Millisecond)
	start := time.Now()
	svc.markManualAutoLoginPriority(88, []string{domain.AutoLoginChannelICloudWeb})

	select {
	case err := <-yieldedCh:
		if !errors.Is(err, errBackgroundAutoLoginYielded) {
			t.Fatalf("apple_account permit err = %v, want errBackgroundAutoLoginYielded", err)
		}
		if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
			t.Fatalf("cross-channel yield took %v, expected immediate yield", elapsed)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("background apple_account remained head-of-line blocked instead of yielding to manual icloud_web")
	}
}
