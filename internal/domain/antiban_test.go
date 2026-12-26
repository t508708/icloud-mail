package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDefaultAntiBanPolicy(t *testing.T) {
	p := DefaultAntiBanPolicy()
	if p.PanicStop {
		t.Fatalf("expected PanicStop=false by default")
	}
	if p.RequireDedicatedProxy {
		t.Fatalf("expected RequireDedicatedProxy=false by default")
	}
	if p.EgressCascadeThreshold != 2 {
		t.Fatalf("unexpected threshold: %d", p.EgressCascadeThreshold)
	}
	if p.EgressCascadeWindowSec != 1800 {
		t.Fatalf("unexpected window: %d", p.EgressCascadeWindowSec)
	}
	if p.EgressCooldownSec != 1800 {
		t.Fatalf("unexpected cooldown: %d", p.EgressCooldownSec)
	}
	if p.SensitiveOpMinSpacingMs != 1000 {
		t.Fatalf("unexpected spacing: %d", p.SensitiveOpMinSpacingMs)
	}
	if p.EgressCrossAccountSpacingMs != 4000 {
		t.Fatalf("unexpected cross-account spacing: %d", p.EgressCrossAccountSpacingMs)
	}
	if p.BlockCrossRegionSensitive {
		t.Fatalf("expected BlockCrossRegionSensitive=false by default")
	}
	if p.BlockDatacenterSensitive {
		t.Fatalf("expected BlockDatacenterSensitive=false by default")
	}
	if !p.WarmupEnabled {
		t.Fatalf("expected WarmupEnabled=true by default")
	}
	if p.WarmupStage0Hours != 24 || p.WarmupStage0HourlyLimit != 4 {
		t.Fatalf("unexpected stage0 defaults: hours=%d limit=%d", p.WarmupStage0Hours, p.WarmupStage0HourlyLimit)
	}
	if p.WarmupStage1Hours != 72 || p.WarmupStage1HourlyLimit != 12 {
		t.Fatalf("unexpected stage1 defaults: hours=%d limit=%d", p.WarmupStage1Hours, p.WarmupStage1HourlyLimit)
	}
	if p.ReprovisionDailyLimit != 2 {
		t.Fatalf("unexpected reprovision daily limit: %d", p.ReprovisionDailyLimit)
	}
}

func TestAntiBanPolicyNormalize(t *testing.T) {
	longReason := strings.Repeat("a", 600)
	zero := (AntiBanPolicy{PanicStopReason: "  stop  "}).Normalize()
	if zero.PanicStopReason != "stop" {
		t.Fatalf("expected trimmed reason, got %q", zero.PanicStopReason)
	}
	if zero.EgressCascadeThreshold != 2 || zero.EgressCascadeWindowSec != 1800 || zero.EgressCooldownSec != 1800 || zero.SensitiveOpMinSpacingMs != 1000 {
		t.Fatalf("zero values should restore defaults: %+v", zero)
	}
	if zero.EgressCrossAccountSpacingMs != 4000 || zero.WarmupStage0Hours != 24 || zero.WarmupStage0HourlyLimit != 4 ||
		zero.WarmupStage1Hours != 72 || zero.WarmupStage1HourlyLimit != 12 || zero.ReprovisionDailyLimit != 2 {
		t.Fatalf("zero extended values should restore defaults: %+v", zero)
	}

	low := (AntiBanPolicy{
		PanicStopReason:             longReason,
		EgressCascadeThreshold:      -1,
		EgressCascadeWindowSec:      10,
		EgressCooldownSec:           10,
		SensitiveOpMinSpacingMs:     100,
		EgressCrossAccountSpacingMs: 100,
		WarmupStage0Hours:           -5,
		WarmupStage0HourlyLimit:     -2,
		WarmupStage1Hours:           10,
		WarmupStage1HourlyLimit:     -1,
		ReprovisionDailyLimit:       -3,
	}).Normalize()
	if len(low.PanicStopReason) != maxPanicStopReasonLen {
		t.Fatalf("expected reason length %d, got %d", maxPanicStopReasonLen, len(low.PanicStopReason))
	}
	if low.EgressCascadeThreshold != 2 {
		t.Fatalf("negative threshold should default to 2, got %d", low.EgressCascadeThreshold)
	}
	if low.EgressCascadeWindowSec != 300 || low.EgressCooldownSec != 300 || low.SensitiveOpMinSpacingMs != 500 || low.EgressCrossAccountSpacingMs != 500 {
		t.Fatalf("low values should clamp to minimums: %+v", low)
	}
	if low.WarmupStage0Hours != 24 || low.WarmupStage1Hours != 48 {
		t.Fatalf("stage1 <= stage0 should auto-adjust to stage0+24: stage0=%d stage1=%d", low.WarmupStage0Hours, low.WarmupStage1Hours)
	}
	if low.WarmupStage0HourlyLimit != 4 || low.WarmupStage1HourlyLimit != 12 || low.ReprovisionDailyLimit != 2 {
		t.Fatalf("negative extended limits should restore defaults: %+v", low)
	}

	high := (AntiBanPolicy{
		EgressCascadeThreshold:      99,
		EgressCascadeWindowSec:      999999,
		EgressCooldownSec:           999999,
		SensitiveOpMinSpacingMs:     25000,
		EgressCrossAccountSpacingMs: 99999,
		WarmupStage0Hours:           500,
		WarmupStage0HourlyLimit:     99,
		WarmupStage1Hours:           999,
		WarmupStage1HourlyLimit:     99,
		ReprovisionDailyLimit:       99,
	}).Normalize()
	if high.EgressCascadeThreshold != 10 || high.EgressCascadeWindowSec != 86400 || high.EgressCooldownSec != 86400 || high.SensitiveOpMinSpacingMs != 15000 {
		t.Fatalf("high values should clamp to maximums: %+v", high)
	}
	if high.EgressCrossAccountSpacingMs != 30000 || high.WarmupStage0Hours != 168 || high.WarmupStage0HourlyLimit != 23 ||
		high.WarmupStage1Hours != 336 || high.WarmupStage1HourlyLimit != 23 || high.ReprovisionDailyLimit != 10 {
		t.Fatalf("high extended values should clamp to maximums: %+v", high)
	}

	// Verify SensitiveOpMinSpacingMs above old 1500 cap is preserved up to 15000,
	// and Stage1 hours/limit auto-correction relative to Stage0.
	cross := (AntiBanPolicy{
		SensitiveOpMinSpacingMs: 9999,
		WarmupStage0Hours:       96,
		WarmupStage1Hours:       72,
		WarmupStage0HourlyLimit: 15,
		WarmupStage1HourlyLimit: 8,
	}).Normalize()
	if cross.SensitiveOpMinSpacingMs != 9999 {
		t.Fatalf("expected 9999ms spacing preserved, got %d", cross.SensitiveOpMinSpacingMs)
	}
	if cross.WarmupStage1Hours != 120 {
		t.Fatalf("expected stage1 hours adjusted to 96+24=120, got %d", cross.WarmupStage1Hours)
	}
	if cross.WarmupStage1HourlyLimit != 15 {
		t.Fatalf("expected stage1 hourly limit adjusted to >= stage0 (15), got %d", cross.WarmupStage1HourlyLimit)
	}
}

func TestAntiBanPolicyLegacyJSONBackwardCompatibility(t *testing.T) {
	legacyJSON := `{"panic_stop":true,"panic_stop_reason":"ops","require_dedicated_proxy":true,"egress_cascade_threshold":3,"egress_cascade_window_sec":900,"egress_cooldown_sec":1200,"sensitive_op_min_spacing_ms":1200}`
	p := DefaultAntiBanPolicy()
	if err := json.Unmarshal([]byte(legacyJSON), &p); err != nil {
		t.Fatalf("unmarshal legacy json: %v", err)
	}
	p = p.Normalize()
	if !p.PanicStop || p.PanicStopReason != "ops" || !p.RequireDedicatedProxy || p.EgressCascadeThreshold != 3 || p.SensitiveOpMinSpacingMs != 1200 {
		t.Fatalf("legacy fields lost: %+v", p)
	}
	if !p.WarmupEnabled || p.EgressCrossAccountSpacingMs != 4000 || p.WarmupStage0Hours != 24 || p.WarmupStage0HourlyLimit != 4 ||
		p.WarmupStage1Hours != 72 || p.WarmupStage1HourlyLimit != 12 || p.ReprovisionDailyLimit != 2 ||
		p.BlockCrossRegionSensitive || p.BlockDatacenterSensitive {
		t.Fatalf("legacy decode should keep defaults for omitted new fields: %+v", p)
	}

	explicitDisable := `{"warmup_enabled":false,"block_cross_region_sensitive":true,"block_datacenter_sensitive":true}`
	p2 := DefaultAntiBanPolicy()
	if err := json.Unmarshal([]byte(explicitDisable), &p2); err != nil {
		t.Fatalf("unmarshal explicit flags: %v", err)
	}
	p2 = p2.Normalize()
	if p2.WarmupEnabled || !p2.BlockCrossRegionSensitive || !p2.BlockDatacenterSensitive {
		t.Fatalf("explicit boolean flags should be preserved: %+v", p2)
	}
}

func TestAntiBanRiskGraphJSONContract(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	graph := AntiBanRiskGraph{
		GeneratedAt: now,
		EgressClusters: []EgressClusterRisk{{
			EgressKey:     "proxy:1.2.3.4",
			ExitIP:        "1.2.3.4",
			Subnet24:      "1.2.3.0/24",
			CountryCode:   "US",
			IPType:        ProxyIPTypeResidential,
			IsDirect:      false,
			AccountCount:  2,
			AccountIDs:    []int64{1, 2},
			AccountEmails: []string{"a@icloud.com", "b@icloud.com"},
			Severity:      RiskSeverityWarn,
		}},
		SubnetClusters: []EgressClusterRisk{},
		GeoMismatches: []GeoMismatchRisk{{
			AccountID:      1,
			Email:          "a@icloud.com",
			AccountRegion:  "US",
			AccountCountry: "US",
			ExitIP:         "5.6.7.8",
			ExitCountry:    "DE",
			ExitTimezone:   "Europe/Berlin",
			IPType:         ProxyIPTypeDatacenter,
			ASOrg:          "Example Hosting",
			MatchStatus:    GeoMatchStatusRegionMismatch,
			MatchDetail:    "country mismatch",
		}},
		ReprovisionAlerts: []ReprovisionAlert{{
			AccountID:  1,
			Email:      "a@icloud.com",
			Count7d:    3,
			Count24h:   2,
			LastReason: "unprovisioned",
			LastAt:     now,
			Severity:   RiskSeverityCritical,
		}},
		FamilyContagion: []FamilyContagionRisk{{
			OrganizerID:         10,
			OrganizerEmail:      "org@icloud.com",
			FrozenMemberIDs:     []int64{11},
			FrozenMemberEmails:  []string{"m@icloud.com"},
			BlastRadiusCount:    3,
			Severity:            RiskSeverityWarn,
			ObserveUntil:        &now,
			ObservingAccountIDs: []int64{12},
			ObserveReason:       "APPLE_ACCOUNT_LOCKED",
		}},
		HardwareClusters: []HardwareClusterRisk{{
			HardwareKey: "serial:****ABCD", Kind: "serial", AccountCount: 2,
			AccountIDs: []int64{1, 2}, AccountEmails: []string{"a@icloud.com", "b@icloud.com"},
			Severity: RiskSeverityCritical,
		}},
		VelocityAlerts: []SensitiveVelocityAlert{{
			AccountID: 2,
			Email:     "b@icloud.com",
			OpKind:    AntiBanEventKindSensitiveOp,
			Count24h:  15,
			LastAt:    now,
			Severity:  RiskSeverityWarn,
		}},
		WarmupSummary: WarmupSummary{
			Stage0Count: 1,
			Stage1Count: 2,
			Stage2Count: 3,
			ExemptCount: 4,
		},
	}

	raw, err := json.Marshal(graph)
	if err != nil {
		t.Fatalf("marshal risk graph: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal risk graph map: %v", err)
	}
	for _, key := range []string{
		"generated_at", "egress_clusters", "subnet_clusters", "geo_mismatches",
		"reprovision_alerts", "family_contagion", "hardware_clusters", "velocity_alerts", "warmup_summary",
	} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing expected top-level key %q in %s", key, string(raw))
		}
	}
	family := m["family_contagion"].([]any)[0].(map[string]any)
	if family["observe_until"] == nil || family["observing_account_ids"] == nil || family["observe_reason"] != "APPLE_ACCOUNT_LOCKED" {
		t.Fatalf("missing family observation data: %v", family)
	}
}

func TestAccountRiskStateIsFrozen(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	future := now.Add(time.Minute)

	cases := []struct {
		name  string
		state AccountRiskState
		want  bool
	}{
		{"empty state", AccountRiskState{}, false},
		{"healthy state", AccountRiskState{State: RiskStateHealthy}, false},
		{"healthy with future until", AccountRiskState{State: RiskStateHealthy, FrozenUntil: &future}, false},
		{"locked nil until", AccountRiskState{State: RiskStateFrozenLocked}, true},
		{"restricted future until", AccountRiskState{State: RiskStateFrozenRestricted, FrozenUntil: &future}, true},
		{"restricted expired until", AccountRiskState{State: RiskStateFrozenRestricted, FrozenUntil: &past}, false},
		{"unsupported device future", AccountRiskState{State: RiskStateFrozenUnsupportedDevice, FrozenUntil: &future}, true},
		{"exact expiry boundary", AccountRiskState{State: RiskStateCooldown, FrozenUntil: &now}, false},
	}
	for _, tc := range cases {
		if got := tc.state.IsFrozen(now); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestAntiBanPolicyNormalize_UTF8SafeTruncation(t *testing.T) {
	// 200 Chinese chars = 600 bytes (3 bytes each); 512 / 3 = 170 chars = 510 bytes.
	zh := strings.Repeat("禁", 200)
	gotZH := (AntiBanPolicy{PanicStopReason: "  " + zh + "  "}).Normalize().PanicStopReason
	if !utf8.ValidString(gotZH) {
		t.Fatalf("expected valid UTF-8 after truncation, got invalid bytes")
	}
	if len(gotZH) != 510 || utf8.RuneCountInString(gotZH) != 170 {
		t.Fatalf("expected 510 bytes / 170 runes, got %d bytes / %d runes", len(gotZH), utf8.RuneCountInString(gotZH))
	}

	// 510 ASCII bytes + 4-byte emoji: must not split the emoji across 512 bytes.
	mixed := strings.Repeat("a", 510) + "🚨tail"
	gotMixed := (AntiBanPolicy{PanicStopReason: mixed}).Normalize().PanicStopReason
	if !utf8.ValidString(gotMixed) {
		t.Fatalf("expected valid UTF-8 for emoji boundary")
	}
	if gotMixed != strings.Repeat("a", 510) {
		t.Fatalf("expected emoji not split at byte 512, got len=%d tail=%q", len(gotMixed), gotMixed[505:])
	}

	// Exact 512 bytes with multibyte ending must remain intact.
	exact := strings.Repeat("a", 509) + "中"
	gotExact := (AntiBanPolicy{PanicStopReason: exact}).Normalize().PanicStopReason
	if gotExact != exact || len(gotExact) != 512 {
		t.Fatalf("expected exact 512-byte valid UTF-8 preserved, got len=%d", len(gotExact))
	}
}
