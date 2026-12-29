package hmesync

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

func newFinishLoginHardeningHarness(t *testing.T, now time.Time, rev int64, guard *stubAntiBanGuard) (*Service, *stubAutoLoginRepo) {
	t.Helper()
	repo := &stubAutoLoginRepo{
		account: domain.Account{
			ID:          701,
			Email:       "hardening701@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
		},
		cfg: domain.AccountAutoLoginConfig{
			AccountID: 701,
			Enabled:   true,
			Revision:  rev,
			Region:    "global",
		},
		states: make(map[string]domain.AccountAutoLoginState),
	}
	opts := []Option{
		func(s *Service) {
			s.now = func() time.Time { return now }
		},
	}
	if guard != nil {
		opts = append(opts, WithAntiBanGuard(guard))
	}
	svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(svc.Close)
	return svc, repo
}

func makeBadCredentialsError(serviceCode string, retryAfter time.Duration) error {
	return mapAppleError(&apple.Error{
		Op:          "sign in",
		Kind:        apple.ErrAuthentication,
		StatusCode:  403,
		ServiceCode: serviceCode,
		RetryAfter:  retryAfter,
	}, false)
}

func TestTransientBadCredentialsDeferredOnceOnSameRevision(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	prevSuccess := now.Add(-2 * time.Hour)
	ch := domain.AutoLoginChannelICloudWeb

	t.Run("same_revision_prior_success_first_20101_defers", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 3, nil)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 3,
			Status:         "authenticated",
			LastSuccessAt:  &prevSuccess,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 1
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError("-20101", 0), nil)

		got := repo.states[ch]
		if got.Status != "retry_wait" {
			t.Fatalf("status = %q, want retry_wait (state=%+v)", got.Status, got)
		}
		if got.LastErrorCode != CodeCredentialsInvalid {
			t.Fatalf("last_error_code = %q, want %q", got.LastErrorCode, CodeCredentialsInvalid)
		}
		if got.NextAttemptAt == nil || got.NextAttemptAt.Before(now.Add(15*time.Minute)) {
			t.Fatalf("next_attempt_at = %v, want >= %v", got.NextAttemptAt, now.Add(15*time.Minute))
		}
	})

	t.Run("same_revision_prior_success_first_20101_respects_longer_retry_after", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 3, nil)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 3,
			Status:         "authenticated",
			LastSuccessAt:  &prevSuccess,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 1
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError(" -20101 ", 30*time.Minute), nil)

		got := repo.states[ch]
		if got.Status != "retry_wait" || got.LastErrorCode != CodeCredentialsInvalid {
			t.Fatalf("unexpected state: %+v", got)
		}
		if got.NextAttemptAt == nil || got.NextAttemptAt.Before(now.Add(30*time.Minute)) {
			t.Fatalf("next_attempt_at = %v, want >= %v", got.NextAttemptAt, now.Add(30*time.Minute))
		}
	})

	t.Run("same_revision_prior_success_second_20101_needs_action", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 3, nil)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 3,
			Status:         "retry_wait",
			Failures:       1,
			LastSuccessAt:  &prevSuccess,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 2
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError("-20101", 0), nil)

		got := repo.states[ch]
		if got.Status != "needs_action" || got.LastErrorCode != CodeCredentialsInvalid || got.NextAttemptAt != nil {
			t.Fatalf("second -20101 must transition to needs_action with nil NextAttemptAt, got %+v", got)
		}
	})

	t.Run("first_login_without_last_success_needs_action", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 1, nil)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 1,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 1
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError("-20101", 0), nil)

		got := repo.states[ch]
		if got.Status != "needs_action" || got.LastErrorCode != CodeCredentialsInvalid || got.NextAttemptAt != nil {
			t.Fatalf("first login -20101 must immediately set needs_action, got %+v", got)
		}
	})

	t.Run("zero_last_success_needs_action", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 1, nil)
		zero := time.Time{}
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 1,
			LastSuccessAt:  &zero,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 1
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError("-20101", 0), nil)

		got := repo.states[ch]
		if got.Status != "needs_action" || got.NextAttemptAt != nil {
			t.Fatalf("zero LastSuccessAt must immediately set needs_action, got %+v", got)
		}
	})

	t.Run("config_revision_changed_needs_action", func(t *testing.T) {
		svc, repo := newFinishLoginHardeningHarness(t, now, 4, nil)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 3, // previous revision succeeded, current config is revision 4
			Status:         "authenticated",
			LastSuccessAt:  &prevSuccess,
		}
		state := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 4,
			Status:         "logging_in",
			Failures:       1,
			LastAttemptAt:  &now,
			LastSuccessAt:  &prevSuccess,
		}

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError("-20101", 0), nil)

		got := repo.states[ch]
		if got.Status != "needs_action" || got.LastErrorCode != CodeCredentialsInvalid || got.NextAttemptAt != nil {
			t.Fatalf("revision-changed -20101 must immediately set needs_action, got %+v", got)
		}
	})
}

func TestTransientBadCredentialsNeverDefersRiskLockOrOtherCodes(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	prevSuccess := now.Add(-time.Hour)
	ch := domain.AutoLoginChannelICloudWeb

	t.Run("locked_20209_never_deferred", func(t *testing.T) {
		guard := &stubAntiBanGuard{
			riskState: domain.AccountRiskState{State: domain.RiskStateFrozenLocked},
		}
		svc, repo := newFinishLoginHardeningHarness(t, now, 2, guard)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 2,
			Status:         "authenticated",
			LastSuccessAt:  &prevSuccess,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 1
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		lockedErr := mapAppleError(&apple.Error{
			Op:          "sign in",
			Kind:        apple.ErrAccountLocked,
			StatusCode:  403,
			ServiceCode: "-20209",
		}, false)
		svc.finishAutomaticLogin(context.Background(), attempt, lockedErr, nil)

		got := repo.states[ch]
		if got.Status != "needs_action" || got.LastErrorCode != CodeAccountLocked || got.NextAttemptAt != nil {
			t.Fatalf("locked -20209 must never defer, got %+v", got)
		}
		if len(guard.recorded) != 1 {
			t.Fatalf("expected 1 recorded anti-ban risk event, got %d", len(guard.recorded))
		}
	})

	t.Run("compound_20101_with_risk_error_never_deferred", func(t *testing.T) {
		deadline := now.Add(72 * time.Hour)
		guard := &stubAntiBanGuard{
			riskState: domain.AccountRiskState{
				State:       domain.RiskStateFrozenRestricted,
				FrozenUntil: &deadline,
			},
		}
		svc, repo := newFinishLoginHardeningHarness(t, now, 2, guard)
		prev := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 2,
			Status:         "authenticated",
			LastSuccessAt:  &prevSuccess,
		}
		state := prev
		state.Status = "logging_in"
		state.Failures = 1
		state.LastAttemptAt = &now

		attempt := &automaticLoginAttempt{
			account:       repo.account,
			config:        repo.cfg,
			channel:       ch,
			started:       now,
			state:         state,
			previousState: prev,
		}
		compoundErr := errors.Join(makeBadCredentialsError("-20101", 0), applenative.ErrRiskBlocked)
		svc.finishAutomaticLogin(context.Background(), attempt, compoundErr, nil)

		got := repo.states[ch]
		if got.Status != "retry_wait" || got.LastErrorCode != "ACCOUNT_RISK_FROZEN" || got.NextAttemptAt != nil {
			t.Fatalf("compound risk + -20101 must follow risk freeze path, got %+v", got)
		}
		if len(guard.recorded) != 1 {
			t.Fatalf("expected 1 recorded anti-ban risk event, got %d", len(guard.recorded))
		}
	})

	t.Run("non_20101_credentials_error_never_deferred", func(t *testing.T) {
		for _, code := range []string{"-22406", "", "-20970"} {
			svc, repo := newFinishLoginHardeningHarness(t, now, 2, nil)
			prev := domain.AccountAutoLoginState{
				AccountID:      repo.account.ID,
				Channel:        ch,
				ConfigRevision: 2,
				Status:         "authenticated",
				LastSuccessAt:  &prevSuccess,
			}
			state := prev
			state.Status = "logging_in"
			state.Failures = 1
			state.LastAttemptAt = &now

			attempt := &automaticLoginAttempt{
				account:       repo.account,
				config:        repo.cfg,
				channel:       ch,
				started:       now,
				state:         state,
				previousState: prev,
			}
			svc.finishAutomaticLogin(context.Background(), attempt, makeBadCredentialsError(code, 0), nil)

			got := repo.states[ch]
			if got.Status != "needs_action" || got.NextAttemptAt != nil {
				t.Fatalf("service code %q must immediately set needs_action, got %+v", code, got)
			}
		}
	})

	t.Run("excluded_sentinels_joined_with_20101_never_deferred", func(t *testing.T) {
		excluded := []struct {
			name string
			err  error
		}{
			{"apple_locked", apple.ErrAccountLocked},
			{"native_locked", applenative.ErrAccountLocked},
			{"apple_signin_restricted", apple.ErrSignInRestricted},
			{"native_signin_restricted", applenative.ErrSignInRestricted},
			{"security_questions", apple.ErrSecurityQuestionsPaused},
			{"account_action", ErrAccountActionRequired},
			{"account_mismatch", ErrAccountMismatch},
			{"terms_required", apple.ErrTermsRequired},
			{"gsa_login_review", applenative.ErrGSALoginReview},
		}
		baseAttempt := automaticLoginAttempt{
			config: domain.AccountAutoLoginConfig{AccountID: 701, Enabled: true, Revision: 2},
			previousState: domain.AccountAutoLoginState{
				AccountID:      701,
				Channel:        ch,
				ConfigRevision: 2,
				Status:         "authenticated",
				LastSuccessAt:  &prevSuccess,
			},
		}
		baseState := domain.AccountAutoLoginState{
			AccountID:      701,
			Channel:        ch,
			ConfigRevision: 2,
			Failures:       1,
		}
		for _, tc := range excluded {
			joined := errors.Join(makeBadCredentialsError("-20101", 0), tc.err)
			_, isRisk := classifyAutoLoginRiskError(joined)
			if shouldDeferTransientBadCredentials(baseAttempt, baseState, joined, isRisk) {
				t.Fatalf("case %s must never be deferred", tc.name)
			}
		}
	})
}

func TestSessionConflictBoundedRetry(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ch := domain.AutoLoginChannelAppleAccount
	conflictErr := mapAppleError(&apple.Error{
		Op:          "sign in",
		Kind:        apple.ErrService,
		StatusCode:  409,
		ServiceCode: "-900007",
	}, false)

	t.Run("attempts_1_to_3_stay_retry_wait_and_4th_becomes_needs_action", func(t *testing.T) {
		for failures := 1; failures <= 5; failures++ {
			svc, repo := newFinishLoginHardeningHarness(t, now, 1, nil)
			state := domain.AccountAutoLoginState{
				AccountID:      repo.account.ID,
				Channel:        ch,
				ConfigRevision: 1,
				Status:         "logging_in",
				Failures:       failures,
				LastAttemptAt:  &now,
			}
			attempt := &automaticLoginAttempt{
				account: repo.account,
				config:  repo.cfg,
				channel: ch,
				started: now,
				state:   state,
			}
			svc.finishAutomaticLogin(context.Background(), attempt, conflictErr, nil)

			got := repo.states[ch]
			if failures <= 3 {
				if got.Status != "retry_wait" || got.NextAttemptAt == nil {
					t.Fatalf("failures=%d: expected retry_wait with non-nil NextAttemptAt, got %+v", failures, got)
				}
				if got.NextAttemptAt.Before(now.Add(5 * time.Minute)) {
					t.Fatalf("failures=%d: next_attempt_at=%v should be >= now+5m", failures, got.NextAttemptAt)
				}
			} else {
				if got.Status != "needs_action" || got.NextAttemptAt != nil {
					t.Fatalf("failures=%d: expected needs_action with nil NextAttemptAt, got %+v", failures, got)
				}
			}
		}
	})

	t.Run("session_conflict_with_risk_freeze_does_not_overwrite_freeze", func(t *testing.T) {
		deadline := now.Add(48 * time.Hour)
		guard := &stubAntiBanGuard{
			riskState: domain.AccountRiskState{
				State:       domain.RiskStateFrozenRestricted,
				FrozenUntil: &deadline,
			},
		}
		svc, repo := newFinishLoginHardeningHarness(t, now, 1, guard)
		state := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 1,
			Status:         "logging_in",
			Failures:       4,
			LastAttemptAt:  &now,
		}
		attempt := &automaticLoginAttempt{
			account: repo.account,
			config:  repo.cfg,
			channel: ch,
			started: now,
			state:   state,
		}
		joined := errors.Join(applenative.ErrRiskBlocked, conflictErr)
		svc.finishAutomaticLogin(context.Background(), attempt, joined, nil)

		got := repo.states[ch]
		if got.Status != "retry_wait" || got.LastErrorCode != "ACCOUNT_RISK_FROZEN" || got.NextAttemptAt != nil {
			t.Fatalf("risk freeze must not be overwritten by -900007 handler, got %+v", got)
		}
	})

	t.Run("session_conflict_with_permanent_lock_preserves_lock_state", func(t *testing.T) {
		demand := now.Add(-time.Minute)
		guard := &stubAntiBanGuard{
			riskState: domain.AccountRiskState{
				State: domain.RiskStateFrozenLocked,
			},
		}
		svc, repo := newFinishLoginHardeningHarness(t, now, 1, guard)
		state := domain.AccountAutoLoginState{
			AccountID:      repo.account.ID,
			Channel:        ch,
			ConfigRevision: 1,
			Status:         "logging_in",
			Failures:       4,
			LastAttemptAt:  &now,
			DemandedAt:     &demand,
		}
		attempt := &automaticLoginAttempt{
			account: repo.account,
			config:  repo.cfg,
			channel: ch,
			started: now,
			state:   state,
		}
		joined := errors.Join(apple.ErrAccountLocked, conflictErr)
		svc.finishAutomaticLogin(context.Background(), attempt, joined, nil)

		got := repo.states[ch]
		if got.Status != "needs_action" || got.LastErrorCode != CodeAccountLocked || got.NextAttemptAt != nil || got.DemandedAt != nil {
			t.Fatalf("permanent lock must be preserved when combined with -900007, got %+v", got)
		}
	})
}
