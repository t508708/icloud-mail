package hmesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type selfHealAutoLoginRepo struct {
	Repository
	automaticLoginRepository
	account       domain.Account
	cfg           domain.AccountAutoLoginConfig
	states        map[string]domain.AccountAutoLoginState
	webSession    *domain.AppleWebSession
	nativeSession *domain.NativeSession
	saveErr       error
	demandErr     error
	healCalls     int
	saveCalls     int
	beforeHeal    func(expected domain.AccountAutoLoginState)
}

func (r *selfHealAutoLoginRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *selfHealAutoLoginRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	if r.cfg.AccountID == id {
		return r.cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *selfHealAutoLoginRepo) GetAccountAutoLoginState(_ context.Context, _ int64, channel string) (domain.AccountAutoLoginState, error) {
	if st, ok := r.states[channel]; ok {
		return st, nil
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}

func (r *selfHealAutoLoginRepo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	r.saveCalls++
	if r.saveErr != nil {
		return r.saveErr
	}
	if r.states == nil {
		r.states = make(map[string]domain.AccountAutoLoginState)
	}
	r.states[state.Channel] = state
	return nil
}

func (r *selfHealAutoLoginRepo) HealAccountAutoLoginStateIfMatched(_ context.Context, expected, next domain.AccountAutoLoginState) (bool, error) {
	r.healCalls++
	if r.beforeHeal != nil {
		r.beforeHeal(expected)
	}
	current, ok := r.states[expected.Channel]
	if !ok || !sameAutoLoginStateSnapshot(current, expected) {
		return false, nil
	}
	r.states[next.Channel] = next
	return true, nil
}

func (r *selfHealAutoLoginRepo) RequestAccountAutoLoginDemand(_ context.Context, _ int64, _ int64, _ []store.AccountAutoLoginDemand, _ time.Time) error {
	return r.demandErr
}

func (r *selfHealAutoLoginRepo) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	if r.webSession != nil && r.webSession.AccountID == id {
		return *r.webSession, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *selfHealAutoLoginRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	if r.nativeSession != nil && r.nativeSession.AccountID == id {
		return *r.nativeSession, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *selfHealAutoLoginRepo) GetNativeDevice(context.Context, int64) (domain.NativeDevice, error) {
	return domain.NativeDevice{}, store.ErrNotFound
}

func (r *selfHealAutoLoginRepo) ListAliasCreationSchedules(context.Context) ([]domain.AliasCreationSchedule, error) {
	return nil, nil
}

func (r *selfHealAutoLoginRepo) GetAliasCreationSchedule(context.Context, int64) (domain.AliasCreationSchedule, error) {
	return domain.AliasCreationSchedule{}, store.ErrNotFound
}

// selfHealFallbackRepo deliberately omits HealAccountAutoLoginStateIfMatched
// to exercise the lock+snapshot fallback path.
type selfHealFallbackRepo struct {
	Repository
	automaticLoginRepository
	account    domain.Account
	cfg        domain.AccountAutoLoginConfig
	states     map[string]domain.AccountAutoLoginState
	saveCalls  int
	beforeSave func(state domain.AccountAutoLoginState)
}

func (r *selfHealFallbackRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *selfHealFallbackRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	if r.cfg.AccountID == id {
		return r.cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *selfHealFallbackRepo) GetAccountAutoLoginState(_ context.Context, _ int64, channel string) (domain.AccountAutoLoginState, error) {
	if st, ok := r.states[channel]; ok {
		return st, nil
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}

func (r *selfHealFallbackRepo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	r.saveCalls++
	if r.beforeSave != nil {
		r.beforeSave(state)
	}
	if r.states == nil {
		r.states = make(map[string]domain.AccountAutoLoginState)
	}
	r.states[state.Channel] = state
	return nil
}

func TestAutoLoginSelfHealRecordInteractiveAuthClearsCredentialsInvalidAndDemand(t *testing.T) {
	now := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
	oldDemand := now.Add(-15 * time.Minute)
	nextRetry := now.Add(30 * time.Minute)
	ch := domain.AutoLoginChannelICloudWeb

	t.Run("clears_credentials_invalid_and_demand", func(t *testing.T) {
		repo := &selfHealAutoLoginRepo{
			account: domain.Account{ID: 78, Email: "u78@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 78, Enabled: true, Revision: 3, Region: "global"},
			states: map[string]domain.AccountAutoLoginState{
				ch: {
					AccountID:      78,
					Channel:        ch,
					ConfigRevision: 3,
					Status:         "needs_action",
					Failures:       3,
					LastErrorCode:  CodeCredentialsInvalid,
					NextAttemptAt:  &nextRetry,
					DemandedAt:     &oldDemand,
				},
			},
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.recordInteractiveAuth(context.Background(), 78, 3, ch, nil); err != nil {
			t.Fatalf("recordInteractiveAuth: %v", err)
		}
		got := repo.states[ch]
		if got.Status != "authenticated" || got.Failures != 0 || got.LastErrorCode != "" ||
			got.NextAttemptAt != nil || got.DemandedAt != nil ||
			got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(now) {
			t.Fatalf("unexpected healed state after interactive auth: %+v", got)
		}
	})

	t.Run("not_found_and_config_changed_are_benign", func(t *testing.T) {
		repo := &selfHealAutoLoginRepo{
			account: domain.Account{ID: 79, Email: "u79@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 79, Enabled: true, Revision: 1, Region: "global"},
			states:  map[string]domain.AccountAutoLoginState{},
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.recordInteractiveAuth(context.Background(), 79, 1, ch, nil); err != nil {
			t.Fatalf("missing state should return nil, got %v", err)
		}
		if repo.saveCalls != 0 {
			t.Fatalf("missing state should not write, saveCalls=%d", repo.saveCalls)
		}

		repo.states[ch] = domain.AccountAutoLoginState{
			AccountID: 79, Channel: ch, ConfigRevision: 1, Status: "needs_action", LastErrorCode: CodeCredentialsInvalid, Failures: 1,
		}
		repo.saveErr = store.ErrAutoLoginConfigChanged
		if err := svc.recordInteractiveAuth(context.Background(), 79, 1, ch, nil); err != nil {
			t.Fatalf("ErrAutoLoginConfigChanged must be swallowed on interactive auth, got %v", err)
		}
	})
}

func TestAutoLoginSelfHealOnNativeAuth(t *testing.T) {
	now := time.Date(2026, 12, 29, 16, 10, 0, 0, time.UTC)
	oldDemand := now.Add(-10 * time.Minute)
	newDemand := now.Add(-1 * time.Minute)
	lastAttempt := now.Add(-12 * time.Minute)

	t.Run("verified_true_resets_credentials_errors_to_idle_and_clears_demand", func(t *testing.T) {
		repo := &selfHealAutoLoginRepo{
			account: domain.Account{ID: 81, Email: "u81@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 81, Enabled: true, Revision: 4, Region: "global"},
			states: map[string]domain.AccountAutoLoginState{
				domain.AutoLoginChannelAppleAccount: {
					AccountID:      81,
					Channel:        domain.AutoLoginChannelAppleAccount,
					ConfigRevision: 4,
					Status:         "needs_action",
					Failures:       2,
					LastErrorCode:  CodeCredentialsInvalid,
					LastAttemptAt:  &lastAttempt,
					DemandedAt:     &oldDemand,
				},
				domain.AutoLoginChannelICloudWeb: {
					AccountID:      81,
					Channel:        domain.AutoLoginChannelICloudWeb,
					ConfigRevision: 4,
					Status:         "needs_action",
					Failures:       1,
					LastErrorCode:  codeAutoLoginCredentials,
					LastAttemptAt:  &lastAttempt,
					DemandedAt:     &oldDemand,
				},
			},
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.HealAutoLoginStatesOnNativeAuth(context.Background(), 81, 4); err != nil {
			t.Fatalf("HealAutoLoginStatesOnNativeAuth: %v", err)
		}
		if repo.healCalls != 2 {
			t.Fatalf("expected 2 CAS heal calls, got %d", repo.healCalls)
		}
		for _, ch := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
			got := repo.states[ch]
			if got.Status != "idle" || got.Failures != 0 || got.LastErrorCode != "" || got.NextAttemptAt != nil || got.DemandedAt != nil {
				t.Fatalf("channel %s not reset to clean idle: %+v", ch, got)
			}
		}
		events := svc.takeAutomaticLoginEvents()
		if _, notified := events[81]; !notified {
			t.Fatalf("expected NotifyAutomaticLogin(81) after heal")
		}
	})

	t.Run("preserves_concurrent_new_demand_via_cas", func(t *testing.T) {
		ch := domain.AutoLoginChannelICloudWeb
		repo := &selfHealAutoLoginRepo{
			account: domain.Account{ID: 82, Email: "u82@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 82, Enabled: true, Revision: 2, Region: "global"},
			states: map[string]domain.AccountAutoLoginState{
				ch: {
					AccountID:      82,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "needs_action",
					Failures:       2,
					LastErrorCode:  CodeCredentialsInvalid,
					LastAttemptAt:  &lastAttempt,
					DemandedAt:     &oldDemand,
				},
			},
		}
		repo.beforeHeal = func(expected domain.AccountAutoLoginState) {
			st := repo.states[expected.Channel]
			st.DemandedAt = &newDemand
			repo.states[expected.Channel] = st
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.HealAutoLoginStatesOnNativeAuth(context.Background(), 82, 2); err != nil {
			t.Fatalf("HealAutoLoginStatesOnNativeAuth: %v", err)
		}
		got := repo.states[ch]
		if got.Status != "needs_action" || got.DemandedAt == nil || !got.DemandedAt.Equal(newDemand) {
			t.Fatalf("concurrent new demand must be preserved, got %+v", got)
		}
	})

	t.Run("never_clears_account_locked", func(t *testing.T) {
		ch := domain.AutoLoginChannelICloudWeb
		repo := &selfHealAutoLoginRepo{
			account: domain.Account{ID: 83, Email: "u83@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 83, Enabled: true, Revision: 2, Region: "global"},
			states: map[string]domain.AccountAutoLoginState{
				ch: {
					AccountID:      83,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "needs_action",
					Failures:       1,
					LastErrorCode:  CodeAccountLocked,
				},
			},
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.HealAutoLoginStatesOnNativeAuth(context.Background(), 83, 2); err != nil {
			t.Fatalf("HealAutoLoginStatesOnNativeAuth: %v", err)
		}
		got := repo.states[ch]
		if repo.healCalls != 0 || got.Status != "needs_action" || got.LastErrorCode != CodeAccountLocked {
			t.Fatalf("APPLE_ACCOUNT_LOCKED must never be cleared: healCalls=%d state=%+v", repo.healCalls, got)
		}
	})

	t.Run("zero_or_mismatched_revision_is_noop", func(t *testing.T) {
		ch := domain.AutoLoginChannelICloudWeb
		repo := &selfHealAutoLoginRepo{
			account: domain.Account{ID: 84, Email: "u84@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 84, Enabled: true, Revision: 2, Region: "global"},
			states: map[string]domain.AccountAutoLoginState{
				ch: {
					AccountID:      84,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "needs_action",
					Failures:       2,
					LastErrorCode:  CodeCredentialsInvalid,
					DemandedAt:     &oldDemand,
				},
			},
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.HealAutoLoginStatesOnNativeAuth(context.Background(), 84, 0); err != nil {
			t.Fatalf("HealAutoLoginStatesOnNativeAuth(0): %v", err)
		}
		if err := svc.HealAutoLoginStatesOnNativeAuth(context.Background(), 84, 1); err != nil {
			t.Fatalf("HealAutoLoginStatesOnNativeAuth(1): %v", err)
		}
		got := repo.states[ch]
		if repo.healCalls != 0 || repo.saveCalls != 0 || got.Status != "needs_action" || got.LastErrorCode != CodeCredentialsInvalid {
			t.Fatalf("zero/mismatched verifiedConfigRevision must be a strict no-op, got %+v", got)
		}
	})

	t.Run("fallback_without_cas_interface_heals_cleanly", func(t *testing.T) {
		ch := domain.AutoLoginChannelICloudWeb
		repo := &selfHealFallbackRepo{
			account: domain.Account{ID: 85, Email: "u85@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
			cfg:     domain.AccountAutoLoginConfig{AccountID: 85, Enabled: true, Revision: 2, Region: "global"},
			states: map[string]domain.AccountAutoLoginState{
				ch: {
					AccountID:      85,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "needs_action",
					Failures:       2,
					LastErrorCode:  CodeCredentialsInvalid,
					DemandedAt:     &oldDemand,
				},
			},
		}
		svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(svc.Close)

		if err := svc.HealAutoLoginStatesOnNativeAuth(context.Background(), 85, 2); err != nil {
			t.Fatalf("fallback HealAutoLoginStatesOnNativeAuth: %v", err)
		}
		got := repo.states[ch]
		if repo.saveCalls != 1 || got.Status != "idle" || got.LastErrorCode != "" || got.DemandedAt != nil {
			t.Fatalf("fallback heal failed: saveCalls=%d state=%+v", repo.saveCalls, got)
		}
	})
}

func TestAutoLoginSelfHealNextAutomaticLoginRecoversStaleRowWithoutDemand(t *testing.T) {
	now := time.Date(2026, 12, 29, 17, 0, 0, 0, time.UTC)
	failedAt := now.Add(-20 * time.Minute)
	authedAt := now.Add(-5 * time.Minute)
	ch := domain.AutoLoginChannelICloudWeb

	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x44}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	webPayload, err := json.Marshal(apple.Session{
		AppleID:         "u78@icloud.com",
		Region:          apple.RegionGlobal,
		SessionToken:    "valid-session-token",
		AuthenticatedAt: authedAt,
	})
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	webCiphertext, err := cipher.EncryptAppleSessionForAccount(78, "u78@icloud.com", LocalCodePurposeICloudWeb, string(webPayload))
	if err != nil {
		t.Fatalf("EncryptAppleSessionForAccount: %v", err)
	}

	repo := &selfHealAutoLoginRepo{
		account: domain.Account{
			ID:          78,
			Email:       "u78@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
		cfg: domain.AccountAutoLoginConfig{
			AccountID:  78,
			Enabled:    true,
			Revision:   3,
			Region:     "global",
			CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
		},
		nativeSession: &domain.NativeSession{
			AccountID:       78,
			AppleID:         "u78@icloud.com",
			Status:          "authenticated",
			HasMMEToken:     true,
			AuthenticatedAt: &authedAt,
		},
		webSession: &domain.AppleWebSession{
			AccountID:     78,
			AppleID:       "u78@icloud.com",
			Region:        string(apple.RegionGlobal),
			Authenticated: true,
			Ciphertext:    webCiphertext,
			UpdatedAt:     authedAt,
		},
		states: map[string]domain.AccountAutoLoginState{
			ch: {
				AccountID:      78,
				Channel:        ch,
				ConfigRevision: 3,
				Status:         "needs_action",
				Failures:       2,
				LastErrorCode:  CodeCredentialsInvalid,
				LastAttemptAt:  &failedAt,
				DemandedAt:     nil, // no pending demand: automaticWebChannelEnabled skips!
			},
		},
	}

	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(svc.Close)

	// Confirm channel is indeed disabled/skipped under healthy native standby with no demand.
	enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.cfg, ch)
	if err != nil || enabled {
		t.Fatalf("expected automaticWebChannelEnabled=false for healthy native without demand, got (%v, %v)", enabled, err)
	}

	if _, _, err := svc.nextAutomaticLogin(context.Background(), 78); err != nil {
		t.Fatalf("nextAutomaticLogin: %v", err)
	}
	if repo.healCalls != 1 {
		t.Fatalf("expected 1 CAS heal call, got %d", repo.healCalls)
	}
	got := repo.states[ch]
	if got.Status != "authenticated" || got.Failures != 0 || got.LastErrorCode != "" ||
		got.NextAttemptAt != nil || got.DemandedAt != nil ||
		got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(authedAt) {
		t.Fatalf("stale row not self-healed by nextAutomaticLogin: %+v", got)
	}

	t.Run("preserves_demand_newer_than_authenticated_at", func(t *testing.T) {
		freshDemand := authedAt.Add(2 * time.Minute)
		repo.healCalls = 0
		repo.states[ch] = domain.AccountAutoLoginState{
			AccountID:      78,
			Channel:        ch,
			ConfigRevision: 3,
			Status:         "needs_action",
			Failures:       2,
			LastErrorCode:  CodeCredentialsInvalid,
			LastAttemptAt:  &failedAt,
			DemandedAt:     &freshDemand,
		}
		if _, _, err := svc.nextAutomaticLogin(context.Background(), 78); err != nil {
			t.Fatalf("nextAutomaticLogin(freshDemand): %v", err)
		}
		got := repo.states[ch]
		if repo.healCalls != 1 || got.Status != "authenticated" || got.LastErrorCode != "" ||
			got.DemandedAt == nil || !got.DemandedAt.Equal(freshDemand) {
			t.Fatalf("demand newer than AuthenticatedAt must be preserved on self-heal: healCalls=%d state=%+v", repo.healCalls, got)
		}
	})

	t.Run("does_not_heal_account_locked_or_signin_restricted", func(t *testing.T) {
		for _, protectedCode := range []string{CodeAccountLocked, CodeSignInRestricted} {
			repo.healCalls = 0
			repo.states[ch] = domain.AccountAutoLoginState{
				AccountID:      78,
				Channel:        ch,
				ConfigRevision: 3,
				Status:         "needs_action",
				Failures:       2,
				LastErrorCode:  protectedCode,
				LastAttemptAt:  &failedAt,
			}
			if _, _, err := svc.nextAutomaticLogin(context.Background(), 78); err != nil {
				t.Fatalf("nextAutomaticLogin(%s): %v", protectedCode, err)
			}
			if repo.healCalls != 0 || repo.states[ch].LastErrorCode != protectedCode {
				t.Fatalf("protected code %s must not be self-healed: healCalls=%d state=%+v", protectedCode, repo.healCalls, repo.states[ch])
			}
		}
	})
}

func TestAutoLoginSelfHealUnknown401And403CappedAtThreeFailures(t *testing.T) {
	now := time.Date(2026, 12, 29, 17, 30, 0, 0, time.UTC)
	ch := domain.AutoLoginChannelICloudWeb

	cases := []struct {
		name   string
		op     string
		status int
		capped bool
	}{
		{"srp_complete_401", "complete SRP sign in", http.StatusUnauthorized, true},
		{"srp_complete_403", "complete SRP sign in", http.StatusForbidden, true},
		{"account_api_401", "account API", http.StatusUnauthorized, true},
		{"account_api_403", "account API", http.StatusForbidden, true},
		{"signin_complete_path_403", "POST /appleauth/auth/signin/complete", http.StatusForbidden, true},
		{"unrelated_op_403_not_capped", "list Hide My Email aliases", http.StatusForbidden, false},
		{"srp_complete_502_not_capped", "complete SRP sign in", http.StatusBadGateway, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamErr := mapAppleError(&apple.Error{
				Op:         tc.op,
				Kind:       apple.ErrService,
				StatusCode: tc.status,
			}, false)

			svc, repo := newFinishLoginHardeningHarness(t, now, 2, nil)
			for failures := 1; failures <= 3; failures++ {
				attemptNow := now.Add(time.Duration(failures) * time.Minute)
				state := domain.AccountAutoLoginState{
					AccountID:      repo.account.ID,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "logging_in",
					Failures:       failures,
					LastAttemptAt:  &attemptNow,
				}
				attempt := &automaticLoginAttempt{
					account: repo.account,
					config:  repo.cfg,
					channel: ch,
					started: attemptNow,
					state:   state,
				}
				svc.finishAutomaticLogin(context.Background(), attempt, upstreamErr, nil)

				got := repo.states[ch]
				if tc.capped && failures >= 3 {
					if got.Status != "needs_action" || got.NextAttemptAt != nil {
						t.Fatalf("failures=%d: expected capped needs_action with nil NextAttemptAt, got %+v", failures, got)
					}
					if got.LastErrorCode != CodeUpstreamError {
						t.Fatalf("failures=%d: last_error_code=%q want %q", failures, got.LastErrorCode, CodeUpstreamError)
					}
					if !store.IsReconnectableAutoLoginAction(got) {
						t.Fatalf("capped unknown 401/403 must remain reconnectable, got %+v", got)
					}
				} else {
					if got.Status != "retry_wait" || got.NextAttemptAt == nil {
						t.Fatalf("failures=%d: expected retry_wait with NextAttemptAt, got %+v", failures, got)
					}
				}
			}
		})
	}

	t.Run("non_auth_errors_reset_consecutive_unknown_rejection_streak", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 2, nil)
		err502 := mapAppleError(&apple.Error{
			Op:         "complete SRP sign in",
			Kind:       apple.ErrService,
			StatusCode: http.StatusBadGateway,
		}, false)
		err401 := mapAppleError(&apple.Error{
			Op:         "complete SRP sign in",
			Kind:       apple.ErrService,
			StatusCode: http.StatusUnauthorized,
		}, false)
		// 401 -> 401 -> 502 -> 401: the 502 resets streak so the following 401 is streak=1 (retry_wait).
		for i, stepErr := range []error{err401, err401, err502, err401} {
			attemptNow := now.Add(time.Duration(i+1) * time.Minute)
			attempt := &automaticLoginAttempt{
				account: repo.account,
				config:  repo.cfg,
				channel: ch,
				started: attemptNow,
				state: domain.AccountAutoLoginState{
					AccountID:      repo.account.ID,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "logging_in",
					Failures:       i + 1,
					LastAttemptAt:  &attemptNow,
				},
			}
			svc.finishAutomaticLogin(context.Background(), attempt, stepErr, nil)
		}
		got := repo.states[ch]
		if got.Status != "retry_wait" || got.NextAttemptAt == nil {
			t.Fatalf("unknown 401 after 401->401->502 must reset streak and stay retry_wait, got %+v", got)
		}
	})

	t.Run("no_provider_pause_resets_consecutive_unknown_rejection_streak", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 2, nil)
		err401 := mapAppleError(&apple.Error{
			Op:         "complete SRP sign in",
			Kind:       apple.ErrService,
			StatusCode: http.StatusUnauthorized,
		}, false)
		noProviderErr := wrapError(codeAutoLoginNoProvider, ErrAccountActionRequired, nil)
		steps := []struct {
			err           error
			remoteStarted bool
		}{
			{err401, true},
			{err401, true},
			{noProviderErr, false},
			{err401, true},
		}
		for i, step := range steps {
			attemptNow := now.Add(time.Duration(i+1) * time.Minute)
			attempt := &automaticLoginAttempt{
				account:       repo.account,
				config:        repo.cfg,
				channel:       ch,
				started:       attemptNow,
				remoteStarted: step.remoteStarted,
				state: domain.AccountAutoLoginState{
					AccountID:      repo.account.ID,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "logging_in",
					Failures:       i + 1,
					LastAttemptAt:  &attemptNow,
				},
			}
			svc.finishAutomaticLogin(context.Background(), attempt, step.err, nil)
		}
		got := repo.states[ch]
		if got.Status != "retry_wait" || got.NextAttemptAt == nil {
			t.Fatalf("unknown 401 after 401->401->no_provider must reset streak and stay retry_wait, got %+v", got)
		}
	})

	t.Run("known_session_conflict_900007_with_401_keeps_4_failure_rule", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 2, nil)
		conflict401 := mapAppleError(&apple.Error{
			Op:          "complete SRP sign in",
			Kind:        apple.ErrService,
			StatusCode:  http.StatusUnauthorized,
			ServiceCode: "-900007",
		}, false)
		for failures := 1; failures <= 4; failures++ {
			attemptNow := now.Add(time.Duration(failures) * time.Minute)
			attempt := &automaticLoginAttempt{
				account: repo.account,
				config:  repo.cfg,
				channel: ch,
				started: attemptNow,
				state: domain.AccountAutoLoginState{
					AccountID:      repo.account.ID,
					Channel:        ch,
					ConfigRevision: 2,
					Status:         "logging_in",
					Failures:       failures,
					LastAttemptAt:  &attemptNow,
				},
			}
			svc.finishAutomaticLogin(context.Background(), attempt, conflict401, nil)
			got := repo.states[ch]
			if failures < 4 && got.Status != "retry_wait" {
				t.Fatalf("-900007 at failure %d must keep retry_wait until 4, got %+v", failures, got)
			}
			if failures == 4 && got.Status != "needs_action" {
				t.Fatalf("-900007 at failure 4 must become needs_action, got %+v", got)
			}
		}
	})

	t.Run("risk_error_with_403_follows_risk_freeze_path", func(t *testing.T) {
		deadline := now.Add(24 * time.Hour)
		guard := &stubAntiBanGuard{
			riskState: domain.AccountRiskState{State: domain.RiskStateFrozenRestricted, FrozenUntil: &deadline},
		}
		svc, repo := newFinishLoginHardeningHarness(t, now, 2, guard)
		state := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 2,
			Status:         "logging_in",
			Failures:       3,
			LastAttemptAt:  &now,
		}
		attempt := &automaticLoginAttempt{
			account: repo.account,
			config:  repo.cfg,
			channel: ch,
			started: now,
			state:   state,
		}
		joined := errors.Join(applenative.ErrRiskBlocked, mapAppleError(&apple.Error{
			Op:         "complete SRP sign in",
			Kind:       apple.ErrService,
			StatusCode: http.StatusForbidden,
		}, false))
		svc.finishAutomaticLogin(context.Background(), attempt, joined, nil)
		got := repo.states[ch]
		if got.Status != "retry_wait" || got.LastErrorCode != "ACCOUNT_RISK_FROZEN" || got.NextAttemptAt != nil {
			t.Fatalf("risk error must not be overwritten by 401/403 cap: %+v", got)
		}
	})
}

func TestAutoLoginSelfHealRequestHMEConnectionMapsInvalidStateToAccountChanged(t *testing.T) {
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	account := domain.Account{
		ID:          91,
		Email:       "u91@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}
	ct, err := cipher.EncryptAccountAutoLoginV2(account.ID, account.LoginID(), secure.AccountAutoLoginCredentials{
		Password:   "pass-91",
		CodeURL:    "https://codes.example.com/u91",
		CodeSource: domain.AutoLoginCodeSourceURL,
	})
	if err != nil {
		t.Fatalf("EncryptAccountAutoLoginV2: %v", err)
	}
	repo := &selfHealAutoLoginRepo{
		account: account,
		cfg: domain.AccountAutoLoginConfig{
			AccountID:             account.ID,
			Enabled:               true,
			Region:                "global",
			CodeSource:            domain.AutoLoginCodeSourceURL,
			CredentialsCiphertext: ct,
			Revision:              1,
		},
		states:    map[string]domain.AccountAutoLoginState{},
		demandErr: store.ErrInvalidAutoLoginState,
	}
	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(svc.Close)

	_, err = svc.RequestHMEConnection(context.Background(), 1, account.ID, domain.HMEIntentWebmail)
	if !errors.Is(err, ErrAccountChanged) || Code(err) != CodeAccountChanged {
		t.Fatalf("expected ErrAccountChanged / %s for ErrInvalidAutoLoginState, got %v (code=%q)", CodeAccountChanged, err, Code(err))
	}
}
