package applefamily

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

type readOnlyProbeGuardRepo struct {
	*fakeAntiBanRepo
	account            domain.Account
	nativeSessionReads atomic.Int32
	antiBanWriteCalls  atomic.Int32
}

func (r *readOnlyProbeGuardRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	acc := r.account
	if acc.ID == 0 {
		acc.ID = id
	}
	return acc, nil
}

func (r *readOnlyProbeGuardRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	r.nativeSessionReads.Add(1)
	return domain.NativeSession{}, errors.New("should not read native session when blocked by anti-ban guard")
}

func (r *readOnlyProbeGuardRepo) UpsertAccountRiskState(_ context.Context, _ domain.AccountRiskState) error {
	r.antiBanWriteCalls.Add(1)
	return errors.New("read-only probe must not write risk state")
}

func (r *readOnlyProbeGuardRepo) SaveAntiBanPolicy(_ context.Context, _ domain.AntiBanPolicy, _ string) error {
	r.antiBanWriteCalls.Add(1)
	return errors.New("read-only probe must not write policy")
}

func newTestProbeCipher(t *testing.T) *secure.Cipher {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	c, err := secure.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return c
}

func TestProbeNativeHMEChannelsHonorsPanicStopRiskFreezeAndReadOnlyInit(t *testing.T) {
	ctx := context.Background()
	cipher := newTestProbeCipher(t)

	t.Run("panic_stop_blocks_before_outbound_and_zero_writes", func(t *testing.T) {
		base := newFakeAntiBanRepo()
		base.hasPolicy = true
		base.policy = domain.AntiBanPolicy{PanicStop: true}
		repo := &readOnlyProbeGuardRepo{
			fakeAntiBanRepo: base,
			account:         domain.Account{ID: 81, Enabled: true, MailboxType: domain.MailboxTypeICloud},
		}
		svc := NewReadOnly(repo, cipher, config.Config{}, nil)
		defer svc.Close()

		_, err := svc.ProbeNativeHMEChannels(ctx, 81, applenative.HMEProbeOptions{Mode: applenative.HMEProbeModeReadOnly})
		if !errors.Is(err, ErrAntiBanPanicStop) {
			t.Fatalf("expected ErrAntiBanPanicStop, got %v", err)
		}
		if repo.nativeSessionReads.Load() != 0 {
			t.Fatalf("panic stop must abort before reading session/outbound, reads=%d", repo.nativeSessionReads.Load())
		}
		if repo.antiBanWriteCalls.Load() != 0 {
			t.Fatalf("read-only probe must never write DB, writes=%d", repo.antiBanWriteCalls.Load())
		}
	})

	t.Run("frozen_account_blocks_before_outbound_and_zero_writes", func(t *testing.T) {
		base := newFakeAntiBanRepo()
		future := time.Now().UTC().Add(2 * time.Hour)
		base.riskStates[81] = domain.AccountRiskState{
			AccountID:   81,
			State:       domain.RiskStateFrozenLocked,
			FrozenUntil: &future,
		}
		repo := &readOnlyProbeGuardRepo{
			fakeAntiBanRepo: base,
			account:         domain.Account{ID: 81, Enabled: true, MailboxType: domain.MailboxTypeICloud},
		}
		svc := NewReadOnly(repo, cipher, config.Config{}, nil)
		defer svc.Close()

		_, err := svc.ProbeNativeHMEChannels(ctx, 81, applenative.HMEProbeOptions{Mode: applenative.HMEProbeModeReadOnly})
		if !errors.Is(err, ErrAccountRiskFrozen) {
			t.Fatalf("expected ErrAccountRiskFrozen, got %v", err)
		}
		if repo.nativeSessionReads.Load() != 0 || repo.antiBanWriteCalls.Load() != 0 {
			t.Fatalf("frozen account probe must abort before outbound with 0 writes, reads=%d writes=%d",
				repo.nativeSessionReads.Load(), repo.antiBanWriteCalls.Load())
		}
	})

	t.Run("disabled_account_rejected_before_outbound", func(t *testing.T) {
		base := newFakeAntiBanRepo()
		repo := &readOnlyProbeGuardRepo{
			fakeAntiBanRepo: base,
			account:         domain.Account{ID: 81, Enabled: false, MailboxType: domain.MailboxTypeICloud},
		}
		svc := NewReadOnly(repo, cipher, config.Config{}, nil)
		defer svc.Close()

		if _, err := svc.ProbeNativeHMEChannels(ctx, 81, applenative.HMEProbeOptions{Mode: applenative.HMEProbeModeReadOnly}); err == nil {
			t.Fatalf("expected error for disabled account")
		}
		if repo.nativeSessionReads.Load() != 0 {
			t.Fatalf("disabled account must abort before reading session")
		}
	})
}
