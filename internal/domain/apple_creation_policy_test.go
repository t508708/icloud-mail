package domain

import (
	"context"
	"testing"
	"time"
)

func TestDefaultMatureCreationCadencePolicy(t *testing.T) {
	p := DefaultMatureCreationCadencePolicy()
	if err := p.Validate(); err != nil {
		t.Fatalf("DefaultMatureCreationCadencePolicy().Validate() failed: %v", err)
	}
	if p.Canary || p.IsDefault() || p.ProfileName() != "mature_optimal" {
		t.Fatalf("unexpected profile metadata: canary=%v default=%v profile=%q", p.Canary, p.IsDefault(), p.ProfileName())
	}
	if p.AccountHourly != 26 || p.AccountHalfHour != 14 || p.WebHourly != 4 || p.WebHalfHour != 2 ||
		p.HourlyLimit() != 30 || p.EffectiveDailyLimit() != 720 || p.EffectiveMinInterval() != 90*time.Second ||
		p.ChannelMinGap != DefaultCanaryChannelMinGap {
		t.Fatalf("unexpected mature policy: %+v", p)
	}

	parsed, err := ParseCreationPolicySpec(DefaultCreationMatureSpec, false)
	if err != nil {
		t.Fatalf("ParseCreationPolicySpec(%q) failed: %v", DefaultCreationMatureSpec, err)
	}
	if parsed != p {
		t.Fatalf("parsed default mature spec %+v != DefaultMatureCreationCadencePolicy %+v", parsed, p)
	}
	if DefaultCreationCadencePolicy().ProfileName() != "conservative" {
		t.Fatalf("default profile = %q, want conservative", DefaultCreationCadencePolicy().ProfileName())
	}
}

func TestParseCreationCanarySpecsValidAndFailClosed(t *testing.T) {
	policies, err := ParseCreationCanarySpecs("81:26+4@90s, 79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	if len(policies) != 2 {
		t.Fatalf("got %d policies, want 2", len(policies))
	}
	p81 := policies[81]
	if !p81.Canary || p81.ProfileName() != "canary" || p81.AccountHourly != 26 || p81.WebHourly != 4 || p81.HourlyLimit() != 30 ||
		p81.AccountHalfHour != 14 || p81.WebHalfHour != 2 || p81.EffectiveMinInterval() != 90*time.Second ||
		p81.EffectiveDailyLimit() != 720 || p81.ChannelMinGap != DefaultCanaryChannelMinGap {
		t.Fatalf("unexpected policy for 81: %+v", p81)
	}
	p79 := policies[79]
	if !p79.Canary || p79.AccountHourly != 27 || p79.WebHourly != 4 || p79.HourlyLimit() != 31 ||
		p79.AccountHalfHour != 15 || p79.WebHalfHour != 2 || p79.EffectiveMinInterval() != 88*time.Second ||
		p79.EffectiveDailyLimit() != 744 {
		t.Fatalf("unexpected policy for 79: %+v", p79)
	}

	invalidCases := []string{
		"0:26+4@90s",
		"81:28+4@90s", // exceeds MaxCanaryAccountHourlyLimit (27)
		"81:24+6@90s", // exceeds MaxCanaryWebHourlyLimit (5)
		"81:26+8@85s", // exceeds both web cap and min interval floor
		"81:27+5@88s", // exceeds MaxCanaryTotalHourlyLimit (31)
		"81:26+4@87s", // below MinCanaryGlobalInterval (88s)
		"81:26+4@0s",
		"81:26+4@-10s",
		"81:26+4@100000h", // duration multiplication overflow guard
		"81:27+4@115s",    // 31 * 117s > 3600s
		"81:26+4@90s,81:25+4@90s",
		"bad-entry",
		"81:24",
	}
	for _, raw := range invalidCases {
		if _, err := ParseCreationCanarySpecs(raw); err == nil {
			t.Fatalf("expected error for invalid spec %q", raw)
		}
	}

	// Direct Validate() calls must reject non-positive MinInterval on canary policies
	// and daily limits exceeding 24 * total or MaxCanaryDailyLimit.
	for _, badGap := range []time.Duration{0, -5 * time.Second} {
		p := CreationCadencePolicy{
			AccountHourly: 26,
			WebHourly:     4,
			WebOnlyHourly: 5,
			MinInterval:   badGap,
			Canary:        true,
		}
		if err := p.Validate(); err == nil {
			t.Fatalf("expected Validate() to reject canary MinInterval=%v", badGap)
		}
	}
	overDaily := DefaultMatureCreationCadencePolicy()
	overDaily.DailyLimit = 721
	if err := overDaily.Validate(); err == nil {
		t.Fatalf("expected Validate() to reject DailyLimit > 24*total")
	}
}

func TestWithScheduledCreationSlotPolicyDistribution(t *testing.T) {
	policies, err := ParseCreationCanarySpecs("81:26+4@90s,79:27+4@88s")
	if err != nil {
		t.Fatalf("ParseCreationCanarySpecs failed: %v", err)
	}
	for id, policy := range policies {
		acctCount, webCount := 0, 0
		for slot := 0; slot < policy.HourlyLimit(); slot++ {
			ctx := WithScheduledCreationSlotPolicy(context.Background(), slot, policy)
			switch ScheduledCreationChannel(ctx) {
			case "apple_account":
				acctCount++
			case "icloud_web":
				webCount++
			default:
				t.Fatalf("account %d slot %d unexpected channel %q", id, slot, ScheduledCreationChannel(ctx))
			}
		}
		if acctCount != policy.AccountHourly || webCount != policy.WebHourly {
			t.Fatalf("account %d distribution got %d+%d, want %d+%d", id, acctCount, webCount, policy.AccountHourly, policy.WebHourly)
		}
	}
}
