package autocreate

import (
	"context"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestSkippedSlotTriggersChannelRecoveryWhenFallbackUnavailable(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	due := now.Add(-5 * time.Second)

	t.Run("web_and_account_both_unavailable_wakes_recovery", func(t *testing.T) {
		repo := &precheckBackoffRepo{
			schedules: []domain.AliasCreationSchedule{
				{AccountID: 29, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			},
		}
		var mu sync.Mutex
		var recoveredIDs []int64
		var recoveredChannels []domain.CreationChannelAvailability
		creatorCalled := false
		m, err := New(
			repo,
			func(context.Context, int64) (domain.Alias, error) {
				creatorCalled = true
				return domain.Alias{ID: 1, Address: "x@icloud.com"}, nil
			},
			nil,
			WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
				return domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false}, nil
			}),
			WithChannelRecovery(func(_ context.Context, accountID int64, channels domain.CreationChannelAvailability) {
				mu.Lock()
				defer mu.Unlock()
				recoveredIDs = append(recoveredIDs, accountID)
				recoveredChannels = append(recoveredChannels, channels)
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }

		m.dispatchDue(context.Background())
		m.workerWG.Wait()

		if creatorCalled {
			t.Fatal("expected skipped slot not to invoke creator")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(recoveredIDs) != 1 || recoveredIDs[0] != 29 {
			t.Fatalf("expected recovery for account 29, got %v", recoveredIDs)
		}
		if recoveredChannels[0].AppleAccount || recoveredChannels[0].ICloudWeb || recoveredChannels[0].AppleNative {
			t.Fatalf("unexpected channels passed to recovery: %+v", recoveredChannels[0])
		}
	})

	t.Run("native_ready_does_not_trigger_recovery", func(t *testing.T) {
		repo := &precheckBackoffRepo{
			schedules: []domain.AliasCreationSchedule{
				{AccountID: 30, Enabled: true, NextRunAt: &due, PlannedAt: []time.Time{due}},
			},
		}
		var recoveryCalls int
		creatorCalled := false
		m, err := New(
			repo,
			func(_ context.Context, accountID int64) (domain.Alias, error) {
				creatorCalled = true
				return domain.Alias{ID: 2, AccountID: accountID, Address: "native@icloud.com"}, nil
			},
			nil,
			WithChannelAvailability(func(context.Context, int64) (domain.CreationChannelAvailability, error) {
				return domain.CreationChannelAvailability{AppleNative: true}, nil
			}),
			WithChannelRecovery(func(context.Context, int64, domain.CreationChannelAvailability) {
				recoveryCalls++
			}),
		)
		if err != nil {
			t.Fatal(err)
		}
		m.clock = func() time.Time { return now }

		m.dispatchDue(context.Background())
		m.workerWG.Wait()

		if !creatorCalled {
			t.Fatal("expected native slot to invoke creator")
		}
		if recoveryCalls != 0 {
			t.Fatalf("expected 0 recovery calls when native is ready, got %d", recoveryCalls)
		}
	})
}
