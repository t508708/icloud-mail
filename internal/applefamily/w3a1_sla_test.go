package applefamily

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

type w3a1Repo struct {
	*fullGapsRepo
	accountsCalls, countCalls atomic.Int32
	failAccountsOnce          atomic.Bool
}

func (r *w3a1Repo) ListAccounts(ctx context.Context) ([]domain.Account, error) {
	r.accountsCalls.Add(1)
	if r.failAccountsOnce.CompareAndSwap(true, false) {
		return nil, errors.New("transient accounts read failure")
	}
	return r.fullGapsRepo.ListAccounts(ctx)
}

func (r *w3a1Repo) CountDirectSharedAccounts(ctx context.Context) (int, error) {
	r.countCalls.Add(1)
	return r.fullGapsRepo.CountDirectSharedAccounts(ctx)
}

func TestW3A1AntiBanCache(t *testing.T) {
	ctx := context.Background()
	r := &w3a1Repo{fullGapsRepo: newFullGapsRepo()}
	r.accounts = []domain.Account{{ID: 1, Email: "one@example.org", Name: "one"}, {ID: 2, Name: "two"}}
	for _, a := range r.accounts {
		r.riskStates[a.ID] = domain.AccountRiskState{AccountID: a.ID, State: domain.RiskStateFrozenLocked}
	}
	now := time.Now()
	s := &Service{repo: r, now: func() time.Time { return now }, breaker: NewEgressBreakerWithOptions(time.Now, EgressBreakerOptions{})}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ov, err := s.AntiBanOverview(ctx)
			email, name := ov.FrozenAccountLabel(1)
			if err != nil || email != "one@example.org" || name != "one" || len(ov.FrozenAccounts) != 2 {
				t.Errorf("labels: %s %s, %v", email, name, err)
			}
		}()
	}
	wg.Wait()
	if r.accountReads.Load() != 0 {
		t.Fatal("per-account read")
	}
	check := func(want int32, frozen int) {
		t.Helper()
		if _, err := s.AntiBanRiskGraph(ctx); err != nil {
			t.Fatal(err)
		}
		ov, err := s.AntiBanOverview(ctx)
		if err != nil || len(ov.FrozenAccounts) != frozen || r.accountsCalls.Load() != want || r.countCalls.Load() != want {
			t.Fatalf("want %d loads; got graph=%d overview=%d frozen=%d err=%v", want, r.accountsCalls.Load(), r.countCalls.Load(), len(ov.FrozenAccounts), err)
		}
	}
	now = now.Add(14 * time.Second)
	check(1, 2)
	now = now.Add(time.Second)
	check(2, 2)
	if _, err := s.UpdateAntiBanPolicy(ctx, domain.DefaultAntiBanPolicy(), "admin"); err != nil {
		t.Fatal(err)
	}
	check(3, 2)
	if err := s.UnfreezeAccountRisk(ctx, 1); err != nil {
		t.Fatal(err)
	}
	check(4, 1)
	s.ResetEgressBreaker("", true)
	check(5, 1)
	if _, err := s.SetAccountWarmupExemption(ctx, 1, true, "", "admin"); err != nil {
		t.Fatal(err)
	}
	check(6, 1)
	if err := s.ClearFamilyRiskObservation(ctx, 1); err != nil {
		t.Fatal(err)
	}
	check(7, 1)
	s.RecordAccountRiskOutcome(ctx, r.accounts[0], "", applenative.ErrAccountLocked)
	check(8, 2)

	// Mutating returned overview must not corrupt cached snapshot.
	ovMut, err := s.AntiBanOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ovMut.Protections["panic_stop"] = true
	ovMut.FrozenAccounts[0].ReasonCode = "MUTATED"
	ovClean, err := s.AntiBanOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ovClean.Protections["panic_stop"] || ovClean.FrozenAccounts[0].ReasonCode == "MUTATED" {
		t.Fatalf("cache was mutated via returned overview: protections=%v frozen=%+v", ovClean.Protections, ovClean.FrozenAccounts[0])
	}

	// Clock rollback must immediately invalidate cache and reload.
	now = now.Add(-5 * time.Second)
	check(9, 2)

	// Transient graph failure degrades once without caching the half-empty overview.
	now = now.Add(20 * time.Second)
	r.failAccountsOnce.Store(true)
	degradedOv, err := s.AntiBanOverview(ctx)
	if err != nil {
		t.Fatalf("degraded overview should succeed with frozen list fallback: %v", err)
	}
	if len(degradedOv.FrozenAccounts) != 2 {
		t.Fatalf("degraded overview lost frozen accounts: %d", len(degradedOv.FrozenAccounts))
	}
	if email, _ := degradedOv.FrozenAccountLabel(1); email != "" {
		t.Fatalf("expected empty frozen label on degraded snapshot, got %q", email)
	}
	recoveredOv, err := s.AntiBanOverview(ctx)
	if err != nil {
		t.Fatalf("recovered overview failed: %v", err)
	}
	if email, name := recoveredOv.FrozenAccountLabel(1); email != "one@example.org" || name != "one" {
		t.Fatalf("degraded overview was cached; failed to recover labels: email=%q name=%q", email, name)
	}
	if r.accountsCalls.Load() != 11 {
		t.Fatalf("expected 11 ListAccounts calls (9 + 1 failed + 1 recovered), got %d", r.accountsCalls.Load())
	}
}
