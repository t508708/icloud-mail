package httpserver

import (
	"testing"

	"icloud-api/internal/store"
)

func TestAccountROIViewSkipsDisabledInDispositionStats(t *testing.T) {
	rows := []store.AccountROI{
		{AccountID: 1, AccountRole: "primary", Enabled: true, Disposition: "healthy_core", ROIScore: 80, AvailabilityPct: 100},
		{AccountID: 2, AccountRole: "member", Enabled: true, Disposition: "idle", ROIScore: 40, AvailabilityPct: 50},
		{AccountID: 3, AccountRole: "primary", Enabled: false, Disposition: "action_required", ROIScore: 0, AvailabilityPct: 0},
	}
	summary, items := accountROIView(rows, func(int64) bool { return true }, "all", "roi_score_desc", "")
	if len(items) != 3 {
		t.Fatalf("disabled accounts should stay listed, got %d items", len(items))
	}
	if summary["total_accounts"] != 3 || summary["enabled_accounts"] != 2 || summary["disabled_accounts"] != 1 {
		t.Fatalf("unexpected totals: %#v", summary)
	}
	if summary["action_required_accounts"] != 0 {
		t.Fatalf("disabled account must not count as action_required: %#v", summary)
	}
	if summary["idle_accounts"] != 1 {
		t.Fatalf("enabled idle account should count: %#v", summary)
	}
	if summary["avg_roi_score"] != 60 || summary["avg_availability_pct"] != 75 {
		t.Fatalf("averages must only use enabled accounts: %#v", summary)
	}
}
