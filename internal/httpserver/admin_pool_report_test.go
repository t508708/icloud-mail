package httpserver

import (
	"testing"
	"time"

	"icloud-api/internal/store"
)

func TestBuildCommercialReportWindowAndActivityUnits(t *testing.T) {
	now := time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC)
	items := []store.CommercialPoolUsage{
		{
			PoolUsageSnapshot: store.PoolUsageSnapshot{
				ClientResourceShare: store.ClientResourceShare{
					ClientID:      "c1",
					ClientName:    "chatgpt",
					Enabled:       true,
					ActiveLeases:  9,
					SharedAliases: 5,
				},
				ClaimsInWindow:           12,
				CommitsInWindow:          8,
				WebhookDeliveredInWindow: 4,
				WebhookFailedInWindow:    1,
			},
			ClaimRequestsInWindow:  15,
			PeakAliasOccupancy:     6,
			CurrentOccupiedAliases: 11,
		},
		{
			PoolUsageSnapshot: store.PoolUsageSnapshot{
				ClientResourceShare: store.ClientResourceShare{
					ClientID:      "c2",
					ClientName:    "github",
					Enabled:       true,
					ActiveLeases:  100,
					SharedAliases: 50,
				},
			},
			CurrentOccupiedAliases: 3,
		},
	}

	report := buildCommercialReport("month", now, items)
	wantStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if !report.WindowStart.Equal(wantStart) || !report.WindowEnd.Equal(now) {
		t.Fatalf("month window = [%v, %v], want [%v, %v]", report.WindowStart, report.WindowEnd, wantStart, now)
	}
	if report.Clients[0].ActivityUnits != 24 || report.Clients[1].ActivityUnits != 0 {
		t.Fatalf("activity units must be pure flow, got c1=%d c2=%d", report.Clients[0].ActivityUnits, report.Clients[1].ActivityUnits)
	}
	if report.Totals.ActivityUnits != 24 || report.Totals.CurrentOccupiedAliases != 14 {
		t.Fatalf("unexpected totals: %+v", report.Totals)
	}
	if report.Clients[0].ResourceSharePct != 100 {
		t.Fatalf("expected c1 share=100, got %v", report.Clients[0].ResourceSharePct)
	}

	report7d := buildCommercialReport("7d", now, nil)
	if want := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC); !report7d.WindowStart.Equal(want) {
		t.Fatalf("7d window start = %v, want %v", report7d.WindowStart, want)
	}
	report30d := buildCommercialReport("30d", now, nil)
	if want := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC); !report30d.WindowStart.Equal(want) {
		t.Fatalf("30d window start = %v, want %v", report30d.WindowStart, want)
	}
}
