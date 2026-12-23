package domain

import (
	"testing"
	"time"
)

func TestUnifiedCreationLedgerConstants(t *testing.T) {
	if AppleCreationHourlyLimit != 23 {
		t.Fatalf("AppleCreationHourlyLimit = %d, want 23", AppleCreationHourlyLimit)
	}
	if AppleCreationProbeHourlyLimit != AppleCreationHourlyLimit {
		t.Fatalf("AppleCreationProbeHourlyLimit = %d, want %d", AppleCreationProbeHourlyLimit, AppleCreationHourlyLimit)
	}
	if AppleCreationProbeDailyLimit != AppleCreationDailyLimit {
		t.Fatalf("AppleCreationProbeDailyLimit = %d, want %d", AppleCreationProbeDailyLimit, AppleCreationDailyLimit)
	}
	if AppleCreationDailyLimit != 552 {
		t.Fatalf("AppleCreationDailyLimit = %d, want 552", AppleCreationDailyLimit)
	}
}

func TestEvaluatePacingCapsAtStandardWithoutAcceleration(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	healthy := EvaluatePacing(AccountPacing{
		Mode: "auto",
		Last24h: PacingWindow{
			SuccessCount:     10,
			SyncSuccessCount: 10,
		},
		Last7d: PacingWindow{
			SuccessCount:     30,
			SyncSuccessCount: 10,
		},
	}, now)
	if healthy.PacingTier != "standard" {
		t.Fatalf("healthy tier = %q, want standard", healthy.PacingTier)
	}
	if healthy.IntervalMultiplier != 1 {
		t.Fatalf("healthy multiplier = %v, want 1", healthy.IntervalMultiplier)
	}
	if got := EffectivePacingMultiplier(healthy); got != 1 {
		t.Fatalf("EffectivePacingMultiplier(healthy) = %v, want 1", got)
	}
	if got := EffectivePacingMultiplier(AccountPacing{
		PacingTier:         "standard",
		HealthScore:        88,
		IntervalMultiplier: 0.85,
		Last24h:            PacingWindow{SuccessCount: 5},
	}); got != 1 {
		t.Fatalf("EffectivePacingMultiplier(0.85) = %v, want 1", got)
	}

	cautious := EvaluatePacing(AccountPacing{
		Mode:    "auto",
		Last24h: PacingWindow{ThrottleCount: 1},
		Last7d:  PacingWindow{ThrottleCount: 1},
	}, now)
	if cautious.PacingTier != "cautious" || cautious.IntervalMultiplier != 1.5 {
		t.Fatalf("cautious = (%s, %v), want (cautious, 1.5)", cautious.PacingTier, cautious.IntervalMultiplier)
	}

	cooldown := EvaluatePacing(AccountPacing{
		Mode:    "auto",
		Last24h: PacingWindow{ThrottleCount: 2},
		Last7d:  PacingWindow{ThrottleCount: 2},
	}, now)
	if cooldown.PacingTier != "cooldown" || cooldown.IntervalMultiplier != 2.5 {
		t.Fatalf("cooldown = (%s, %v), want (cooldown, 2.5)", cooldown.PacingTier, cooldown.IntervalMultiplier)
	}
}
