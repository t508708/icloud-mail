package applefamily

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestDirectRiskIsolationAndLegacyRestore(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	for id, risk := range []error{applenative.ErrRiskBlocked, applenative.ErrSignInRestricted, apple.ErrAccountLocked} {
		identity := EgressIdentity{AccountID: int64(id + 1)}
		p, err := b.Begin(identity)
		if err != nil {
			t.Fatal(err)
		}
		b.Observe(p, risk)
		if !b.IsOpen(identity) || b.IsOpen(EgressIdentity{AccountID: 99}) {
			t.Fatalf("risk %v affected the wrong account", risk)
		}
	}
	records := b.ExportPersistedStates()
	until := now.Add(time.Hour)
	for i := range records {
		if records[i].EgressKey != "direct" {
			continue
		}
		legacy, _ := json.Marshal(PersistedEgressState{EgressKey: "direct", Reason: "risk_lock_cascade", TrippedByRisk: true, OpenUntil: &until})
		records[i].StateJSON, records[i].OpenUntil, records[i].TrippedByRisk = string(legacy), &until, true
	}
	restored := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	cleaned := false
	restored.SetOnStateChange(func(_ context.Context, key, _ string, deadline *time.Time, risk bool, _ int) {
		if key == "direct" && deadline == nil && !risk {
			cleaned = true
		}
	})
	restored.RestorePersistedStates(records)
	if !cleaned || restored.IsOpen(EgressIdentity{AccountID: 99}) || !restored.IsOpen(EgressIdentity{AccountID: 3}) {
		t.Fatal("legacy direct cascade was not cleared independently of account circuit")
	}
}

func TestManualEgressBypassesSharedRateCooldownAndPreservesIt(t *testing.T) {
	now := time.Now()
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	s := &Service{repo: newFakeAntiBanRepo(), breaker: b, now: func() time.Time { return now }}
	for _, id := range []int64{1, 2} {
		b.RecordRiskEvent(EgressIdentity{AccountID: id}, apple.ErrRateLimited)
	}
	account := domain.Account{ID: 3, MailboxType: domain.MailboxTypeICloud}
	if _, _, err := s.guardEgress(context.Background(), account); !errors.Is(err, ErrEgressOpen) {
		t.Fatalf("background: %v", err)
	}
	ctx := netproxy.WithManualEgress(context.Background())
	_, finish, err := s.guardEgress(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	finish(nil)
	if !b.IsOpen(EgressIdentity{AccountID: 4}) {
		t.Fatal("manual success cleared shared cooldown")
	}
	s.RecordAccountRiskOutcome(ctx, account, "", apple.ErrAccountLocked)
	if _, _, err := s.guardEgress(ctx, account); !errors.Is(err, ErrAccountRiskFrozen) {
		t.Fatalf("manual locked account: %v", err)
	}
}

func TestStoreVerificationRiskPassesThrough(t *testing.T) {
	for _, err := range []error{apple.ErrAccountLocked, applenative.ErrSignInRestricted, &applenative.GSAAuthError{AppleErrorCode: "-22421", HTTPStatus: 403}} {
		if !storeVerificationSourceError(err) {
			t.Fatalf("risk was swallowed: %v", err)
		}
	}
	for _, err := range []error{applenative.ErrGSALoginReview, &applenative.GSAAuthError{HTTPStatus: 403, Err: applenative.ErrRiskBlocked}} {
		if storeVerificationSourceError(err) {
			t.Fatalf("unexpected account freeze evidence: %v", err)
		}
	}
}
