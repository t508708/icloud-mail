package main

import (
	"context"
	"errors"
	"testing"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type stubMailEgressAccounts struct {
	accounts map[int64]domain.Account
	err      error
}

func (s *stubMailEgressAccounts) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if s.err != nil {
		return domain.Account{}, s.err
	}
	acc, ok := s.accounts[id]
	if !ok {
		return domain.Account{}, store.ErrNotFound
	}
	return acc, nil
}

type stubMailEgressAntiBan struct {
	panicStop       bool
	egressOpen      bool
	riskPauseErr    error
	checkCalls      int
	lastCheckedAcct domain.Account
}

func (s *stubMailEgressAntiBan) IsPanicStopActive(context.Context) bool {
	return s.panicStop
}

// Mirrors applefamily.Service.CheckAntiBanGuard semantics:
// panicStop -> riskPause -> (!ManualEgress(ctx) && egressOpen).
func (s *stubMailEgressAntiBan) CheckAntiBanGuard(ctx context.Context, account domain.Account, _ bool) error {
	s.checkCalls++
	s.lastCheckedAcct = account
	if s.panicStop {
		return applefamily.ErrAntiBanPanicStop
	}
	if s.riskPauseErr != nil {
		return s.riskPauseErr
	}
	if !netproxy.ManualEgress(ctx) && s.egressOpen {
		return applefamily.ErrEgressOpen
	}
	return nil
}

func TestMailEgressGuardCustomMailboxAndManualBypassAndPanicStop(t *testing.T) {
	accounts := &stubMailEgressAccounts{
		accounts: map[int64]domain.Account{
			1: {ID: 1, Email: "user@icloud.com", MailboxType: domain.MailboxTypeICloud},
			2: {ID: 2, Email: "selfhosted@example.org", MailboxType: domain.MailboxTypeCustom},
		},
	}

	t.Run("PanicStop blocks iCloud, Custom, and shared negative carrier and evicts idle connections", func(t *testing.T) {
		antiBan := &stubMailEgressAntiBan{panicStop: true}
		evictCalls := 0
		guard := newMailEgressGuard(accounts, antiBan, func() { evictCalls++ })

		for _, id := range []int64{1, 2, -77} {
			if err := guard(netproxy.WithManualEgress(context.Background()), id); !errors.Is(err, applefamily.ErrAntiBanPanicStop) {
				t.Fatalf("accountID=%d: expected ErrAntiBanPanicStop during PanicStop, got %v", id, err)
			}
		}
		if evictCalls != 3 {
			t.Fatalf("expected 3 idle connection evictions during PanicStop, got %d", evictCalls)
		}
		if antiBan.checkCalls != 0 {
			t.Fatalf("expected short-circuit before CheckAntiBanGuard during PanicStop, got %d calls", antiBan.checkCalls)
		}
	})

	t.Run("Custom mailbox bypasses Apple risk pause and egress breaker when PanicStop is off", func(t *testing.T) {
		antiBan := &stubMailEgressAntiBan{
			egressOpen:   true,
			riskPauseErr: errors.New("apple risk paused"),
		}
		guard := newMailEgressGuard(accounts, antiBan, nil)

		if err := guard(context.Background(), 2); err != nil {
			t.Fatalf("Custom mailbox must bypass Apple risk pause and egress breaker, got %v", err)
		}
		if antiBan.checkCalls != 0 {
			t.Fatalf("Custom mailbox must not call Apple CheckAntiBanGuard, got %d calls", antiBan.checkCalls)
		}
	})

	t.Run("iCloud mailbox honors ManualEgress bypass for egress breaker while keeping automatic block and risk pause", func(t *testing.T) {
		antiBan := &stubMailEgressAntiBan{egressOpen: true}
		guard := newMailEgressGuard(accounts, antiBan, nil)

		// Automatic sync is blocked when egress breaker is open.
		if err := guard(context.Background(), 1); !errors.Is(err, applefamily.ErrEgressOpen) {
			t.Fatalf("automatic iCloud sync must be blocked by open egress breaker, got %v", err)
		}
		// Manual emergency sync bypasses egress breaker (no redundant outer IsAccountEgressOpen check).
		if err := guard(netproxy.WithManualEgress(context.Background()), 1); err != nil {
			t.Fatalf("manual iCloud sync must bypass open egress breaker via CheckAntiBanGuard, got %v", err)
		}
		// Account risk pause still blocks even manual sync.
		riskErr := errors.New("apple risk paused")
		antiBan.riskPauseErr = riskErr
		if err := guard(netproxy.WithManualEgress(context.Background()), 1); !errors.Is(err, riskErr) {
			t.Fatalf("iCloud risk pause must still block manual sync, got %v", err)
		}
	})

	t.Run("shared carrier negative ID and missing account pass when PanicStop is off", func(t *testing.T) {
		antiBan := &stubMailEgressAntiBan{egressOpen: true}
		guard := newMailEgressGuard(accounts, antiBan, nil)

		if err := guard(context.Background(), -77); err != nil {
			t.Fatalf("shared carrier ID=-77 should pass when PanicStop is off, got %v", err)
		}
		if err := guard(context.Background(), 999); err != nil {
			t.Fatalf("missing account should pass without error, got %v", err)
		}
	})
}
