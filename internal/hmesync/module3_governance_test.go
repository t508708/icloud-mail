package hmesync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type stubAntiBanGuard struct {
	panicStop  bool
	frozen     map[int64]bool
	checkErr   error
	recorded   []error
	regions    []string
	riskState  domain.AccountRiskState
	manualSeen bool
}

func (g *stubAntiBanGuard) AccountRiskState(context.Context, int64) (domain.AccountRiskState, error) {
	return g.riskState, nil
}

func (g *stubAntiBanGuard) IsPanicStopActive(context.Context) bool { return g.panicStop }
func (g *stubAntiBanGuard) IsAccountRiskFrozen(_ context.Context, id int64) bool {
	return g.frozen[id]
}
func (g *stubAntiBanGuard) CheckAntiBanGuard(ctx context.Context, _ domain.Account, _ bool) error {
	g.manualSeen = netproxy.ManualEgress(ctx)
	return g.checkErr
}
func (g *stubAntiBanGuard) RecordAccountRiskOutcome(_ context.Context, _ domain.Account, region string, err error) {
	g.regions = append(g.regions, region)
	g.recorded = append(g.recorded, err)
}

type stubAutoLoginRepo struct {
	Repository
	automaticLoginRepository
	account domain.Account
	cfg     domain.AccountAutoLoginConfig
	states  map[string]domain.AccountAutoLoginState
	claims  int
}

func (r *stubAutoLoginRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}
func (r *stubAutoLoginRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	if r.cfg.AccountID == id {
		return r.cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}
func (r *stubAutoLoginRepo) GetAccountAutoLoginState(_ context.Context, _ int64, channel string) (domain.AccountAutoLoginState, error) {
	if st, ok := r.states[channel]; ok {
		return st, nil
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}
func (r *stubAutoLoginRepo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	if r.states == nil {
		r.states = make(map[string]domain.AccountAutoLoginState)
	}
	r.states[state.Channel] = state
	return nil
}
func (r *stubAutoLoginRepo) GetNativeSession(context.Context, int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}
func (r *stubAutoLoginRepo) GetNativeDevice(context.Context, int64) (domain.NativeDevice, error) {
	return domain.NativeDevice{}, store.ErrNotFound
}
func (r *stubAutoLoginRepo) ClaimAppleCreationAttempt(_ context.Context, _ int64, now time.Time) error {
	r.claims++
	return &store.AppleCreationBudgetError{Until: now.Add(time.Minute), Now: now}
}
func (r *stubAutoLoginRepo) PauseAppleCreation(context.Context, int64, time.Time) error {
	return nil
}
func (r *stubAutoLoginRepo) CountEnabledAliasesByAccount(context.Context, int64) (int, error) {
	return 0, nil
}
func (r *stubAutoLoginRepo) GetPendingAutoAliasConfirmation(context.Context, int64) (domain.PendingAliasAPIKey, error) {
	return domain.PendingAliasAPIKey{}, store.ErrNotFound
}
func (r *stubAutoLoginRepo) CreateAliasWithPendingAPIKey(context.Context, domain.AppleWebSession, domain.Alias, string) (domain.Alias, domain.AppleWebSession, error) {
	return domain.Alias{}, domain.AppleWebSession{}, nil
}
func (r *stubAutoLoginRepo) ConfirmPendingAutoAlias(context.Context, domain.AppleWebSession, int64) (domain.Alias, domain.AppleWebSession, error) {
	return domain.Alias{}, domain.AppleWebSession{}, nil
}
func (r *stubAutoLoginRepo) GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

type stubSessionCipher struct {
	SessionCipher
}

func (stubSessionCipher) Encrypt(s string) (string, error) { return "enc:" + s, nil }
func (stubSessionCipher) Decrypt(s string) (string, error) {
	if s == "bad" {
		return "", errors.New("decrypt failed")
	}
	return strings.TrimPrefix(s, "enc:"), nil
}

type stubAppleClient struct{ AppleClient }

type stubLocker struct{ AccountLocker }

func (stubLocker) WithAccountLock(_ context.Context, _ int64, fn func() error) error { return fn() }

func TestClassifyAndFinishAutoLoginRiskStopsRetries(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"code_-22421", &apple.Error{ServiceCode: "-22421"}, applenative.ErrRiskBlocked},
		{"code_-20283", &apple.Error{ServiceCode: "-20283"}, applenative.ErrSignInRestricted},
		{"http_403", &apple.Error{StatusCode: 403}, nil},
		{"http_421", &apple.Error{StatusCode: 421}, nil},
		{"gsa_status_-22421", &applenative.GSAStatusError{Code: -22421}, applenative.ErrRiskBlocked},
		{"gsa_auth_403", &applenative.GSAAuthError{HTTPStatus: 403}, nil},
		{"gsa_review", applenative.ErrGSALoginReview, nil},
		{"locked", apple.ErrAccountLocked, applenative.ErrAccountLocked},
		{"restricted", applenative.ErrSignInRestricted, applenative.ErrSignInRestricted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			normalized, ok := classifyAutoLoginRiskError(tc.err)
			if tc.want == nil {
				if ok || normalized != nil {
					t.Fatalf("unexpected account risk: %v", normalized)
				}
				return
			}
			if !ok || !errors.Is(normalized, tc.want) {
				t.Fatalf("classifyAutoLoginRiskError(%v) = (%v, %v), want %v", tc.err, normalized, ok, tc.want)
			}
			repo := &stubAutoLoginRepo{
				account: domain.Account{ID: 7, Enabled: true, MailboxType: domain.MailboxTypeICloud},
				cfg:     domain.AccountAutoLoginConfig{AccountID: 7, Enabled: true, Revision: 1, Region: "global"},
				states:  make(map[string]domain.AccountAutoLoginState),
			}
			deadline := time.Now().Add(72 * time.Hour)
			guard := &stubAntiBanGuard{riskState: domain.AccountRiskState{State: domain.RiskStateFrozenRestricted, FrozenUntil: &deadline}}
			svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, WithAntiBanGuard(guard))
			if err != nil {
				t.Fatalf("New failed: %v", err)
			}
			attempt := &automaticLoginAttempt{
				config:  repo.cfg,
				account: repo.account,
				channel: domain.AutoLoginChannelICloudWeb,
				state: domain.AccountAutoLoginState{
					AccountID:      7,
					Channel:        domain.AutoLoginChannelICloudWeb,
					ConfigRevision: 1,
					Failures:       1,
				},
			}
			svc.finishAutomaticLogin(context.Background(), attempt, tc.err, nil)
			st := repo.states[domain.AutoLoginChannelICloudWeb]
			if st.Status != "retry_wait" || st.NextAttemptAt != nil || st.LastErrorCode != "ACCOUNT_RISK_FROZEN" {
				t.Fatalf("expected account-level pause, got %+v", st)
			}
			if _, exists := repo.states[domain.AutoLoginChannelAppleAccount]; exists {
				t.Fatal("account risk should not permanently disable sibling channel")
			}
			if _, next, err := svc.nextAutomaticLogin(context.Background(), 7); err != nil || !next.Equal(deadline) {
				t.Fatalf("next login = %v, %v; want %v", next, err, deadline)
			}
			if len(guard.recorded) != 1 || !errors.Is(guard.recorded[0], tc.want) {
				t.Fatalf("expected recorded risk %v, got %v", tc.want, guard.recorded)
			}
		})
	}
}

func TestStrictAutoLoginProxyAndRenewalEligibility(t *testing.T) {
	if accountRenewalMaxConcurrency != 2 {
		t.Fatalf("accountRenewalMaxConcurrency = %d, want 2", accountRenewalMaxConcurrency)
	}
	repo := &stubAutoLoginRepo{
		account: domain.Account{
			ID:          11,
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
			Proxy:       &domain.AccountProxyConfig{Enabled: true, AccountID: 11, EndpointCiphertext: "bad"},
		},
		cfg: domain.AccountAutoLoginConfig{AccountID: 11, Enabled: true, Revision: 1},
	}
	guard := &stubAntiBanGuard{}
	svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, WithAntiBanGuard(guard))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if _, err := svc.strictAutoLoginProxy(context.Background(), repo.account); err == nil {
		t.Fatal("expected strictAutoLoginProxy to reject undecryptable proxy without direct fallback")
	}
	if eligible, err := svc.accountEligibleForBackgroundWebRenewal(context.Background(), 11); err != nil || eligible {
		t.Fatalf("pure native account must skip background web renewal, got (%v, %v)", eligible, err)
	}
	repo.account.Enabled = false
	repo.account.ReceiveMode = domain.ReceiveModeWebmail
	if eligible, err := svc.accountEligibleForBackgroundWebRenewal(context.Background(), 11); err != nil || eligible {
		t.Fatalf("disabled account must skip background web renewal, got (%v, %v)", eligible, err)
	}
	repo.account.Enabled = true
	guard.panicStop = true
	if eligible, err := svc.accountEligibleForBackgroundWebRenewal(context.Background(), 11); err != nil || eligible {
		t.Fatalf("panic stop must skip background web renewal, got (%v, %v)", eligible, err)
	}
	guard.panicStop = false
	guard.frozen = map[int64]bool{11: true}
	if eligible, err := svc.accountEligibleForBackgroundWebRenewal(context.Background(), 11); err != nil || eligible {
		t.Fatalf("frozen account must skip background web renewal, got (%v, %v)", eligible, err)
	}
	guard.frozen = nil
	if eligible, err := svc.accountEligibleForBackgroundWebRenewal(context.Background(), 11); err != nil || !eligible {
		t.Fatalf("enabled webmail account should remain eligible, got (%v, %v)", eligible, err)
	}
}

func TestProbeAliasBypassesLocalBudgetLedger(t *testing.T) {
	repo := &stubAutoLoginRepo{
		account: domain.Account{
			ID:          21,
			Email:       "user@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
	}
	type probeClient struct {
		stubAppleClient
		AutoAliasClient
	}
	guard := &stubAntiBanGuard{}
	svc, err := New(repo, stubSessionCipher{}, probeClient{}, stubLocker{}, WithAntiBanGuard(guard))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	svc.SetNativeHMEBackend(stubNativeHMEBackend{})

	// Manual probe must bypass local creation budget/429 limits so operators can
	// verify dual channels at any time without being blocked by local rate gates.
	_, err = svc.ProbeAliasWithChannel(context.Background(), 21, "auto")
	var budgetErr *store.AppleCreationBudgetError
	if errors.As(err, &budgetErr) {
		t.Fatalf("manual probe must not be blocked by local budget, got %v", err)
	}
	if repo.claims != 0 {
		t.Fatalf("expected manual probe not to consume automatic budget ledger, got %d", repo.claims)
	}
	if !guard.manualSeen {
		t.Fatal("manual creation did not reach the guard with interactive admission")
	}

	// Verify CHN-country accounts hosted on global icloud.com keep global partition.
	secrets := domain.NativeSessionSecrets{
		ServiceDataURLs: map[string]string{
			"nativeCountry": "CN",
			"hme":           "https://p68-maildomainws.icloud.com",
		},
	}
	if got := secrets.AuthoritativeRegion(); got != "global" {
		t.Fatalf("expected global partition from .icloud.com host despite CN country, got %q", got)
	}
}

type stubNativeHMEBackend struct{ NativeHMEBackend }

func (stubNativeHMEBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}

type countingAccountLocker struct {
	calls int
}

func (l *countingAccountLocker) WithAccountLock(_ context.Context, _ int64, fn func() error) error {
	l.calls++
	return fn()
}

type selfHealGuardedCreationRepo struct {
	*stubAutoLoginRepo
	selfHealState string
}

func (r *selfHealGuardedCreationRepo) GetAccountSelfHealState(context.Context, int64) (string, error) {
	return r.selfHealState, nil
}

func (r *selfHealGuardedCreationRepo) GetPendingAutoAliasConfirmationForChannel(context.Context, int64, string) (domain.PendingAliasAPIKey, error) {
	return domain.PendingAliasAPIKey{}, store.ErrNotFound
}

func (r *selfHealGuardedCreationRepo) CountAliasCreationOccupancy(context.Context, int64) (int, error) {
	return 0, nil
}

func (r *selfHealGuardedCreationRepo) CreateNativeAliasCandidate(context.Context, domain.Account, domain.Alias, string) (domain.Alias, error) {
	return domain.Alias{}, nil
}

func (r *selfHealGuardedCreationRepo) ConfirmNativeAliasCandidate(context.Context, domain.Account, int64) (domain.Alias, error) {
	return domain.Alias{}, nil
}

func (r *selfHealGuardedCreationRepo) SaveAliasCreationCandidateDetail(context.Context, int64, int64, string, string) error {
	return nil
}

type trackingNativeHMEBackend struct {
	NativeHMEBackend
	available bool
	listCalls int
}

func (b *trackingNativeHMEBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return b.available, nil
}

func (b *trackingNativeHMEBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	b.listCalls++
	return apple.ListResult{}, errors.New("unexpected remote NativeHMEList")
}

type selfHealTestCipher struct {
	stubSessionCipher
}

func (selfHealTestCipher) EncryptPendingAliasAPIKey(raw string) (string, error) {
	return "key:" + raw, nil
}

func TestScheduledCreationRechecksSelfHealUnderAccountLockAndExemptsManual(t *testing.T) {
	type probeClient struct {
		stubAppleClient
		AutoAliasClient
	}

	for _, nativePath := range []bool{false, true} {
		modeName := "web_path"
		if nativePath {
			modeName = "native_path"
		}
		t.Run(modeName, func(t *testing.T) {
			for _, isolatedState := range []string{"quarantined", "probing", "manual_required"} {
				repo := &selfHealGuardedCreationRepo{
					stubAutoLoginRepo: &stubAutoLoginRepo{
						account: domain.Account{
							ID:          77,
							Email:       "guarded@icloud.com",
							Enabled:     true,
							MailboxType: domain.MailboxTypeICloud,
							ReceiveMode: domain.ReceiveModeNative,
						},
					},
					selfHealState: isolatedState,
				}
				locker := &countingAccountLocker{}
				nativeBackend := &trackingNativeHMEBackend{available: nativePath}
				svc, err := New(repo, selfHealTestCipher{}, probeClient{}, locker)
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				if nativePath {
					svc.SetNativeHMEBackend(nativeBackend)
				}

				// 1. Scheduled auto-creation must acquire account lock, re-check self-heal, and return ACCOUNT_SELF_HEAL_ISOLATED.
				schedCtx := domain.WithScheduledCreationSlot(context.Background(), 0)
				_, err = svc.createAliasOnChannel(schedCtx, 77, "auto", false)
				if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
					t.Fatalf("state=%s expected ErrSelfHealIsolated/ACCOUNT_SELF_HEAL_ISOLATED, got err=%v code=%q", isolatedState, err, Code(err))
				}
				if locker.calls == 0 {
					t.Fatalf("state=%s expected WithAccountLock to be acquired during self-heal re-check", isolatedState)
				}
				if nativeBackend.listCalls != 0 || repo.claims != 0 {
					t.Fatalf("state=%s isolated scheduled creation must not touch remote or budget: listCalls=%d claims=%d", isolatedState, nativeBackend.listCalls, repo.claims)
				}

				// 2. Manual creation (both ProbeAliasWithChannel and unscheduled manual createAliasOnChannel) must NOT be blocked by self-heal isolation.
				_, manualErr := svc.ProbeAliasWithChannel(context.Background(), 77, "auto")
				if errors.Is(manualErr, ErrSelfHealIsolated) || Code(manualErr) == CodeSelfHealIsolated {
					t.Fatalf("state=%s manual ProbeAliasWithChannel must never be blocked by self-heal isolation, got %v", isolatedState, manualErr)
				}
				if nativePath {
					if nativeBackend.listCalls != 1 {
						t.Fatalf("state=%s expected manual native probe to pass self-heal check and reach NativeHMEList, listCalls=%d err=%v", isolatedState, nativeBackend.listCalls, manualErr)
					}
				} else if !errors.Is(manualErr, ErrLoginRequired) {
					t.Fatalf("state=%s expected manual web probe to pass self-heal check and reach session load (ErrLoginRequired), got %v", isolatedState, manualErr)
				}
				_, unscheduledErr := svc.createAliasOnChannel(context.Background(), 77, "auto", false)
				if errors.Is(unscheduledErr, ErrSelfHealIsolated) || Code(unscheduledErr) == CodeSelfHealIsolated {
					t.Fatalf("state=%s unscheduled manual createAliasOnChannel must never be blocked by self-heal isolation, got %v", isolatedState, unscheduledErr)
				}
			}
		})
	}
}

type midFlightNativeRepo struct {
	*selfHealGuardedCreationRepo
	pending            *domain.PendingAliasAPIKey
	scheduledClaims    int
	releasedClaims     int
	claimIsolatedState bool
}

func (r *midFlightNativeRepo) GetPendingAutoAliasConfirmationForChannel(_ context.Context, _ int64, channel string) (domain.PendingAliasAPIKey, error) {
	if r.pending != nil && (channel == "" || r.pending.CreationChannel == channel) {
		return *r.pending, nil
	}
	return domain.PendingAliasAPIKey{}, store.ErrNotFound
}

func (r *midFlightNativeRepo) ClaimScheduledAppleCreationAttempt(_ context.Context, _ int64, _ time.Time) error {
	r.scheduledClaims++
	if r.claimIsolatedState || r.selfHealState == "quarantined" || r.selfHealState == "probing" || r.selfHealState == "manual_required" {
		return store.ErrSelfHealIsolated
	}
	return nil
}

func (r *midFlightNativeRepo) ReleaseAppleCreationAttempt(_ context.Context, _ int64, _ time.Time) error {
	r.releasedClaims++
	return nil
}

type midFlightNativeBackend struct {
	NativeHMEBackend
	onList        func() (apple.ListResult, error)
	onGenerate    func() (apple.Alias, error)
	updateCalls   int
	reserveCalls  int
	generateCalls int
}

func (b *midFlightNativeBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}
func (b *midFlightNativeBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	return b.onList()
}
func (b *midFlightNativeBackend) NativeHMEUpdateForwardTo(context.Context, int64, string) error {
	b.updateCalls++
	return nil
}
func (b *midFlightNativeBackend) NativeHMEReserve(context.Context, int64, string, string, string) (apple.Alias, error) {
	b.reserveCalls++
	return apple.Alias{}, nil
}
func (b *midFlightNativeBackend) NativeHMEGenerate(context.Context, int64) (apple.Alias, error) {
	b.generateCalls++
	if b.onGenerate != nil {
		return b.onGenerate()
	}
	return apple.Alias{}, nil
}

func TestScheduledCreationMidFlightIsolationAndReconcileLegacyGuard(t *testing.T) {
	type probeClient struct {
		stubAppleClient
		AutoAliasClient
	}
	schedCtx := domain.WithScheduledCreationSlot(context.Background(), 0)

	t.Run("mid_flight_isolation_blocks_update_forward_to", func(t *testing.T) {
		repo := &midFlightNativeRepo{
			selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
				stubAutoLoginRepo: &stubAutoLoginRepo{
					account: domain.Account{
						ID: 81, Email: "u81@icloud.com", Enabled: true,
						MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeNative,
					},
				},
				selfHealState: "healthy",
			},
		}
		backend := &midFlightNativeBackend{
			onList: func() (apple.ListResult, error) {
				// Account becomes quarantined while NativeHMEList is in flight.
				repo.selfHealState = "quarantined"
				return apple.ListResult{ForwardToEmails: []string{"u81@icloud.com"}}, nil
			},
		}
		svc, err := New(repo, selfHealTestCipher{}, probeClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		svc.SetNativeHMEBackend(backend)

		_, err = svc.createAliasOnChannel(schedCtx, 81, "auto", false)
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("expected CodeSelfHealIsolated before NativeHMEUpdateForwardTo, got err=%v code=%q", err, Code(err))
		}
		if backend.updateCalls != 0 {
			t.Fatalf("NativeHMEUpdateForwardTo must not be called after mid-flight isolation, got %d", backend.updateCalls)
		}
	})

	t.Run("mid_flight_isolation_blocks_native_reserve_without_pending_wrap", func(t *testing.T) {
		repo := &midFlightNativeRepo{
			selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
				stubAutoLoginRepo: &stubAutoLoginRepo{
					account: domain.Account{
						ID: 82, Email: "u82@icloud.com", Enabled: true,
						MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeNative,
					},
				},
				selfHealState: "healthy",
			},
			pending: &domain.PendingAliasAPIKey{
				Alias: domain.Alias{ID: 501, AccountID: 82, Address: "cand@icloud.com", CreationChannel: "apple_native"},
			},
		}
		backend := &midFlightNativeBackend{
			onList: func() (apple.ListResult, error) {
				repo.selfHealState = "probing"
				return apple.ListResult{SelectedForwardTo: "u82@icloud.com", ForwardToEmails: []string{"u82@icloud.com"}}, nil
			},
		}
		svc, err := New(repo, selfHealTestCipher{}, probeClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		svc.SetNativeHMEBackend(backend)

		_, err = svc.createAliasOnChannel(schedCtx, 82, "auto", false)
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("expected unwrapped CodeSelfHealIsolated before NativeHMEReserve, got err=%v code=%q", err, Code(err))
		}
		if backend.reserveCalls != 0 {
			t.Fatalf("NativeHMEReserve must not be called after mid-flight isolation, got %d", backend.reserveCalls)
		}
	})

	t.Run("mid_flight_isolation_blocks_native_generate_via_scheduled_budget_claim", func(t *testing.T) {
		repo := &midFlightNativeRepo{
			selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
				stubAutoLoginRepo: &stubAutoLoginRepo{
					account: domain.Account{
						ID: 83, Email: "u83@icloud.com", Enabled: true,
						MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeNative,
					},
				},
				selfHealState: "healthy",
			},
		}
		backend := &midFlightNativeBackend{
			onList: func() (apple.ListResult, error) {
				repo.selfHealState = "manual_required"
				return apple.ListResult{SelectedForwardTo: "u83@icloud.com", ForwardToEmails: []string{"u83@icloud.com"}}, nil
			},
		}
		svc, err := New(repo, selfHealTestCipher{}, probeClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		svc.SetNativeHMEBackend(backend)

		_, err = svc.createAliasOnChannel(schedCtx, 83, "auto", false)
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("expected CodeSelfHealIsolated before NativeHMEGenerate, got err=%v code=%q", err, Code(err))
		}
		if repo.scheduledClaims != 1 || backend.generateCalls != 0 {
			t.Fatalf("expected atomic scheduled claim rejection without NativeHMEGenerate, claims=%d gen=%d", repo.scheduledClaims, backend.generateCalls)
		}
	})

	t.Run("reconcile_native_candidate_legacy_blocks_scheduled_isolated_and_exempts_manual", func(t *testing.T) {
		repo := &midFlightNativeRepo{
			selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
				stubAutoLoginRepo: &stubAutoLoginRepo{
					account: domain.Account{
						ID: 84, Email: "u84@icloud.com", Enabled: true,
						MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail,
					},
				},
				selfHealState: "quarantined",
			},
			pending: &domain.PendingAliasAPIKey{
				Alias: domain.Alias{ID: 601, AccountID: 84, Address: "legacy-native@icloud.com", CreationChannel: domain.ReceiveModeNative},
			},
		}
		svc, err := New(repo, selfHealTestCipher{}, probeClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		// Scheduled auto-creation with a pending native candidate must stop with unwrapped CodeSelfHealIsolated.
		_, err = svc.createAliasOnChannel(schedCtx, 84, "auto", false)
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("expected unwrapped CodeSelfHealIsolated from reconcileNativeCandidateLegacy, got err=%v code=%q", err, Code(err))
		}
		// Manual probe must bypass self-heal isolation and proceed to legacy directory reconciliation.
		_, manualErr := svc.ProbeAliasWithChannel(context.Background(), 84, "auto")
		if errors.Is(manualErr, ErrSelfHealIsolated) || Code(manualErr) == CodeSelfHealIsolated {
			t.Fatalf("manual probe must bypass reconcileNativeCandidateLegacy self-heal guard, got %v", manualErr)
		}
	})

	t.Run("mid_flight_isolation_blocks_native_reserve_after_generate_keeping_candidate_and_budget", func(t *testing.T) {
		repo := &midFlightNativeRepo{
			selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
				stubAutoLoginRepo: &stubAutoLoginRepo{
					account: domain.Account{
						ID: 85, Email: "u85@icloud.com", Enabled: true,
						MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeNative,
					},
				},
				selfHealState: "healthy",
			},
		}
		backend := &midFlightNativeBackend{
			onList: func() (apple.ListResult, error) {
				return apple.ListResult{SelectedForwardTo: "u85@icloud.com", ForwardToEmails: []string{"u85@icloud.com"}}, nil
			},
			onGenerate: func() (apple.Alias, error) {
				// Account becomes quarantined while NativeHMEGenerate is in flight.
				repo.selfHealState = "quarantined"
				return apple.Alias{HME: "gen85@icloud.com"}, nil
			},
		}
		svc, err := New(&pendingCandidateMidFlightRepo{midFlightNativeRepo: repo}, selfHealTestCipher{}, probeClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		svc.SetNativeHMEBackend(backend)

		_, err = svc.createAliasOnChannel(schedCtx, 85, "auto", false)
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("expected unwrapped CodeSelfHealIsolated before post-generate NativeHMEReserve, got err=%v code=%q", err, Code(err))
		}
		if backend.generateCalls != 1 || backend.reserveCalls != 0 {
			t.Fatalf("expected 1 generate and 0 reserve calls, got gen=%d reserve=%d", backend.generateCalls, backend.reserveCalls)
		}
		if repo.releasedClaims != 0 {
			t.Fatalf("must not release consumed budget after remote NativeHMEGenerate already ran, released=%d", repo.releasedClaims)
		}
	})

	t.Run("create_alias_with_channel_short_circuits_isolated_scheduled_before_demand", func(t *testing.T) {
		repo := &midFlightNativeRepo{
			selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
				stubAutoLoginRepo: &stubAutoLoginRepo{
					account: domain.Account{
						ID: 86, Email: "u86@icloud.com", Enabled: true,
						MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail,
					},
				},
				selfHealState: "quarantined",
			},
		}
		svc, err := New(repo, selfHealTestCipher{}, probeClient{}, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.CreateAliasWithChannel(schedCtx, 86, "auto")
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("CreateAliasWithChannel scheduled isolated expected CodeSelfHealIsolated, got err=%v code=%q", err, Code(err))
		}
	})

	t.Run("dual_channel_loop_blocks_second_channel_on_mid_flight_isolation_and_exempts_manual_web_only", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
		repo := &channelBudgetMidFlightRepo{
			midFlightNativeRepo: &midFlightNativeRepo{
				selfHealGuardedCreationRepo: &selfHealGuardedCreationRepo{
					stubAutoLoginRepo: &stubAutoLoginRepo{
						account: domain.Account{
							ID: 87, Email: "u87@icloud.com", Enabled: true,
							MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeWebmail,
						},
					},
					selfHealState: "healthy",
				},
			},
		}
		client := &dualChannelMidFlightClient{
			onWebCreate: func() (apple.Alias, error) {
				repo.selfHealState = "quarantined"
				return apple.Alias{}, &apple.Error{Op: "create alias", Kind: apple.ErrService, StatusCode: 429}
			},
		}
		svc, err := New(repo, selfHealTestCipher{}, client, stubLocker{})
		if err != nil {
			t.Fatal(err)
		}
		svc.now = func() time.Time { return now }
		webSlotCtx := domain.WithScheduledCreationSlot(context.Background(), 5)
		if domain.ScheduledCreationChannel(webSlotCtx) != "icloud_web" {
			t.Fatalf("test setup expected icloud_web scheduled slot, got %q", domain.ScheduledCreationChannel(webSlotCtx))
		}
		webSess := apple.Session{
			AppleID: "u87@icloud.com",
			Account: &apple.AccountSession{
				AppleID:   "u87@icloud.com",
				APIKey:    "k1",
				UpdatedAt: now,
			},
		}
		_, _, err = svc.createRemoteAliasWithModeContext(webSlotCtx, webSlotCtx, 87, webSess, client, "auto", false)
		if !errors.Is(err, ErrSelfHealIsolated) || Code(err) != CodeSelfHealIsolated {
			t.Fatalf("expected CodeSelfHealIsolated before second channel switch, got err=%v code=%q", err, Code(err))
		}
		if !remoteCreationDefinitelyFailed(err) {
			t.Fatalf("ErrSelfHealIsolated must be treated as remoteCreationDefinitelyFailed so intent is released")
		}
		if client.webCalls != 1 || client.accountCalls != 0 || repo.channelClaims != 1 {
			t.Fatalf("expected 1 web call, 0 account calls, 1 channel claim; got web=%d acct=%d claims=%d",
				client.webCalls, client.accountCalls, repo.channelClaims)
		}

		// Manual unscheduled auto creation with acctReady=false sets WithWebOnlyCreation internally;
		// isolation check MUST use originCtx and NOT treat this manual call as scheduled.
		now = now.Add(2 * time.Hour)
		client.webCalls = 0
		client.onWebCreate = func() (apple.Alias, error) {
			return apple.Alias{HME: "manual87@icloud.com"}, nil
		}
		manualSess := apple.Session{AppleID: "u87@icloud.com"}
		created, _, manualErr := svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 87, manualSess, client, "auto", false)
		if manualErr != nil || created.HME != "manual87@icloud.com" {
			t.Fatalf("manual unscheduled auto creation under WithWebOnlyCreation must not be blocked by self-heal, got created=%+v err=%v", created, manualErr)
		}
	})
}

type pendingCandidateMidFlightRepo struct {
	*midFlightNativeRepo
}

func (r *pendingCandidateMidFlightRepo) CreateNativeAliasCandidate(_ context.Context, _ domain.Account, alias domain.Alias, _ string) (domain.Alias, error) {
	alias.ID = 701
	alias.LastSyncError = domain.AppleAliasConfirmationPending
	return alias, nil
}

type channelBudgetMidFlightRepo struct {
	*midFlightNativeRepo
	channelClaims int
}

func (r *channelBudgetMidFlightRepo) ClaimAppleChannelCreationAttempt(context.Context, int64, string, time.Time) error {
	r.channelClaims++
	return nil
}

func (r *channelBudgetMidFlightRepo) PauseAppleChannelCreation(context.Context, int64, string, time.Time) error {
	return nil
}

type dualChannelMidFlightClient struct {
	stubAppleClient
	AutoAliasClient
	onWebCreate  func() (apple.Alias, error)
	webCalls     int
	accountCalls int
}

func (c *dualChannelMidFlightClient) CreateAlias(_ context.Context, session apple.Session, _, _ string) (apple.Alias, apple.Session, error) {
	c.webCalls++
	if c.onWebCreate != nil {
		a, err := c.onWebCreate()
		return a, session, err
	}
	return apple.Alias{}, session, nil
}

func (c *dualChannelMidFlightClient) CreateAccountAlias(_ context.Context, session apple.AccountSession, _, _ string) (apple.Alias, apple.AccountSession, error) {
	c.accountCalls++
	return apple.Alias{}, session, nil
}
