package autocreate

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

type trackCCodedError struct {
	code  string
	cause error
}

func (e trackCCodedError) Error() string          { return e.code }
func (e trackCCodedError) DiagnosticCode() string { return e.code }
func (e trackCCodedError) Unwrap() error          { return e.cause }

func TestTrackC_FlowLogPreservesHMEUnavailableAndConnectionRetryWait(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantCode  string
		wantClass string
	}{
		{
			name:      "coded_hme_unavailable",
			err:       trackCCodedError{code: "APPLE_HME_UNAVAILABLE"},
			wantCode:  "APPLE_HME_UNAVAILABLE",
			wantClass: "account_state",
		},
		{
			name:      "raw_apple_hme_unavailable",
			err:       apple.ErrHMEUnavailable,
			wantCode:  "APPLE_HME_UNAVAILABLE",
			wantClass: "account_state",
		},
		{
			name:      "coded_connection_retry_wait",
			err:       trackCCodedError{code: "HME_CONNECTION_RETRY_WAIT"},
			wantCode:  "HME_CONNECTION_RETRY_WAIT",
			wantClass: "session",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := diagnoseAliasCreationError(tc.err)
			if info.code != tc.wantCode {
				t.Fatalf("diagnoseAliasCreationError(%v).code = %q, want %q", tc.err, info.code, tc.wantCode)
			}
			if info.class != tc.wantClass {
				t.Fatalf("diagnoseAliasCreationError(%v).class = %q, want %q", tc.err, info.class, tc.wantClass)
			}
			if info.reason == "" || info.reason == defaultAliasCreationErrorReason {
				t.Fatalf("expected dedicated diagnostic reason for %q, got %q", tc.wantCode, info.reason)
			}
			if disableAliasCreationAfterError(tc.err) {
				t.Fatalf("disableAliasCreationAfterError(%q) must be false to keep schedule active", tc.wantCode)
			}
		})
	}
}

func TestTrackC_ProcessDueTriggersPostSlotChannelRecovery(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	due := now.Add(-5 * time.Second)

	t.Run("rereads_channels_after_creator_success_and_wakes_missing_web", func(t *testing.T) {
		repo := &precheckBackoffRepo{
			schedules: []domain.AliasCreationSchedule{
				{AccountID: 91, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			},
		}
		var (
			mu                sync.Mutex
			events            []string
			recoveredChannels []domain.CreationChannelAvailability
			nativeReady       atomic.Bool
		)
		nativeReady.Store(true)

		m, err := New(
			repo,
			func(_ context.Context, accountID int64) (domain.Alias, error) {
				mu.Lock()
				events = append(events, "creator_start")
				mu.Unlock()
				// Simulate native HME hitting 401 during the slot, writing authBypass,
				// and succeeding via apple_account while icloud_web is still absent.
				nativeReady.Store(false)
				mu.Lock()
				events = append(events, "creator_done")
				mu.Unlock()
				return domain.Alias{ID: 10, AccountID: accountID, Address: "post-slot@icloud.com"}, nil
			},
			nil,
			WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
				if nativeReady.Load() {
					return domain.CreationChannelAvailability{AppleNative: true, AppleAccount: true, ICloudWeb: false}, nil
				}
				return domain.CreationChannelAvailability{AppleNative: false, AppleAccount: true, ICloudWeb: false}, nil
			}),
			WithChannelRecovery(func(_ context.Context, _ int64, channels domain.CreationChannelAvailability) {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, "recovery")
				recoveredChannels = append(recoveredChannels, channels)
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }

		m.dispatchDue(context.Background())
		m.workerWG.Wait()

		mu.Lock()
		defer mu.Unlock()
		if len(events) != 3 || events[0] != "creator_start" || events[1] != "creator_done" || events[2] != "recovery" {
			t.Fatalf("expected recovery strictly AFTER creator finishes, got order %v", events)
		}
		if len(recoveredChannels) != 1 || recoveredChannels[0].AppleNative || !recoveredChannels[0].AppleAccount || recoveredChannels[0].ICloudWeb {
			t.Fatalf("unexpected post-slot channels passed to recovery: %+v", recoveredChannels)
		}
	})

	t.Run("rereads_channels_after_non_disabling_failure_and_wakes_recovery", func(t *testing.T) {
		repo := &precheckBackoffRepo{
			schedules: []domain.AliasCreationSchedule{
				{AccountID: 92, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			},
		}
		var (
			mu                sync.Mutex
			events            []string
			recoveredChannels []domain.CreationChannelAvailability
			nativeReady       atomic.Bool
		)
		nativeReady.Store(true)

		m, err := New(
			repo,
			func(context.Context, int64) (domain.Alias, error) {
				mu.Lock()
				events = append(events, "creator_fail")
				mu.Unlock()
				nativeReady.Store(false)
				return domain.Alias{}, trackCCodedError{code: "HME_CONNECTION_RETRY_WAIT"}
			},
			nil,
			WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
				if nativeReady.Load() {
					return domain.CreationChannelAvailability{AppleNative: true, AppleAccount: false, ICloudWeb: false}, nil
				}
				return domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false}, nil
			}),
			WithChannelRecovery(func(_ context.Context, _ int64, channels domain.CreationChannelAvailability) {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, "recovery")
				recoveredChannels = append(recoveredChannels, channels)
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }

		m.dispatchDue(context.Background())
		m.workerWG.Wait()

		mu.Lock()
		defer mu.Unlock()
		if len(events) != 2 || events[0] != "creator_fail" || events[1] != "recovery" {
			t.Fatalf("expected post-slot recovery after non-disabling failure, got %v", events)
		}
		if len(recoveredChannels) != 1 || recoveredChannels[0].AppleNative || recoveredChannels[0].AppleAccount || recoveredChannels[0].ICloudWeb {
			t.Fatalf("unexpected post-slot channels: %+v", recoveredChannels)
		}
	})

	t.Run("does_not_trigger_recovery_when_creation_disabled", func(t *testing.T) {
		repo := &precheckBackoffRepo{
			schedules: []domain.AliasCreationSchedule{
				{AccountID: 93, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			},
		}
		var recoveryCalls atomic.Int32
		var nativeReady atomic.Bool
		nativeReady.Store(true)

		m, err := New(
			repo,
			func(context.Context, int64) (domain.Alias, error) {
				nativeReady.Store(false)
				return domain.Alias{}, errors.Join(ErrCapacityReached)
			},
			nil,
			WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
				if nativeReady.Load() {
					return domain.CreationChannelAvailability{AppleNative: true}, nil
				}
				return domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false}, nil
			}),
			WithChannelRecovery(func(context.Context, int64, domain.CreationChannelAvailability) {
				recoveryCalls.Add(1)
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }

		m.dispatchDue(context.Background())
		m.workerWG.Wait()

		if recoveryCalls.Load() != 0 {
			t.Fatalf("expected 0 post-slot recovery calls when creation is disabled, got %d", recoveryCalls.Load())
		}
	})
}

type sessionErrorTrackingRepo struct {
	*precheckBackoffRepo
	mu              sync.Mutex
	disabledIDs     []int64
	clearedErrorIDs []int64
	rescheduled     [][]time.Time
}

func (r *sessionErrorTrackingRepo) DisableAliasCreation(_ context.Context, accountID int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disabledIDs = append(r.disabledIDs, accountID)
	return nil
}

func (r *sessionErrorTrackingRepo) ClearAliasCreationError(_ context.Context, accountID int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearedErrorIDs = append(r.clearedErrorIDs, accountID)
	return nil
}

func (r *sessionErrorTrackingRepo) RescheduleAliasCreation(_ context.Context, _ int64, _ time.Time, planned []time.Time, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rescheduled = append(r.rescheduled, append([]time.Time(nil), planned...))
	return true, nil
}

func TestTrackC_ProcessDueSessionErrorsKeepScheduleAndDeferHMEAuth(t *testing.T) {
	now := time.Date(2026, 12, 30, 1, 17, 0, 0, time.UTC)
	due := now.Add(-5 * time.Second)
	nextSlot := now.Add(3 * time.Minute)

	for _, code := range []string{"APPLE_HME_AUTH_FAILED", "APPLE_FLOW_EXPIRED", "APPLE_VERIFICATION_INVALID"} {
		t.Run(code, func(t *testing.T) {
			repo := &sessionErrorTrackingRepo{
				precheckBackoffRepo: &precheckBackoffRepo{
					schedules: []domain.AliasCreationSchedule{
						{AccountID: 79, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due, nextSlot}},
					},
				},
			}
			var recoveryCalls atomic.Int32
			var availReads atomic.Int32

			m, err := New(
				repo,
				func(context.Context, int64) (domain.Alias, error) {
					return domain.Alias{}, trackCCodedError{code: code}
				},
				nil,
				WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
					if availReads.Add(1) == 1 {
						return domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}, nil
					}
					return domain.CreationChannelAvailability{AppleAccount: false, ICloudWeb: false}, nil
				}),
				WithChannelRecovery(func(context.Context, int64, domain.CreationChannelAvailability) {
					recoveryCalls.Add(1)
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			m.clock = func() time.Time { return now }

			m.dispatchDue(context.Background())
			m.workerWG.Wait()

			repo.mu.Lock()
			disabled := len(repo.disabledIDs)
			resched := append([][]time.Time(nil), repo.rescheduled...)
			repo.mu.Unlock()

			if disabled != 0 {
				t.Fatalf("%s with channel auto-recovery must NOT disable schedule, got %d disables", code, disabled)
			}
			if recoveryCalls.Load() != 1 {
				t.Fatalf("%s expected 1 post-slot channel recovery call, got %d", code, recoveryCalls.Load())
			}
			if code == "APPLE_HME_AUTH_FAILED" {
				if len(resched) != 1 || len(resched[0]) == 0 || !resched[0][0].Equal(now.Add(creationGuardErrorDeferDelay)) {
					t.Fatalf("APPLE_HME_AUTH_FAILED expected 10m gentle defer to %v, got %v", now.Add(creationGuardErrorDeferDelay), resched)
				}
			}
		})
	}

	t.Run("hme_auth_failed_respects_longer_retry_after", func(t *testing.T) {
		repo := &sessionErrorTrackingRepo{
			precheckBackoffRepo: &precheckBackoffRepo{
				schedules: []domain.AliasCreationSchedule{
					{AccountID: 79, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due, nextSlot}},
				},
			},
		}
		longRetry := 25 * time.Minute
		m, err := New(
			repo,
			func(context.Context, int64) (domain.Alias, error) {
				return domain.Alias{}, trackCCodedError{
					code: "APPLE_HME_AUTH_FAILED",
					cause: &apple.Error{
						Kind:       apple.ErrInvalidSession,
						StatusCode: 421,
						RetryAfter: longRetry,
					},
				}
			},
			nil,
			WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
				return domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}, nil
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }

		m.dispatchDue(context.Background())
		m.workerWG.Wait()

		repo.mu.Lock()
		disabled := len(repo.disabledIDs)
		resched := append([][]time.Time(nil), repo.rescheduled...)
		repo.mu.Unlock()

		if disabled != 0 {
			t.Fatalf("expected schedule to remain enabled, got %d disables", disabled)
		}
		if len(resched) != 1 || len(resched[0]) == 0 || !resched[0][0].Equal(now.Add(longRetry)) {
			t.Fatalf("expected defer to honor Retry-After %v (%v), got %v", longRetry, now.Add(longRetry), resched)
		}
	})

	t.Run("manual_disable_clears_stale_error", func(t *testing.T) {
		repo := &sessionErrorTrackingRepo{
			precheckBackoffRepo: &precheckBackoffRepo{
				schedules: []domain.AliasCreationSchedule{
					{AccountID: 79, Enabled: true, LastError: "APPLE_SESSION_EXPIRED"},
				},
			},
		}
		m, err := New(repo, func(context.Context, int64) (domain.Alias, error) {
			return domain.Alias{}, nil
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }
		if _, err := m.SetEnabled(context.Background(), 79, false); err != nil {
			t.Fatalf("SetEnabled(false) failed: %v", err)
		}
		repo.mu.Lock()
		defer repo.mu.Unlock()
		if len(repo.disabledIDs) != 1 || len(repo.clearedErrorIDs) != 1 || repo.clearedErrorIDs[0] != 79 {
			t.Fatalf("manual SetEnabled(false) must disable and clear stale error, disabled=%v cleared=%v", repo.disabledIDs, repo.clearedErrorIDs)
		}
	})
}
