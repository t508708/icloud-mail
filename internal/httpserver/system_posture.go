package httpserver

import (
	"context"
	"strings"
	"time"

	"icloud-api/internal/store"
)

type dashboardSLA struct {
	Window              string   `json:"window"`
	Status              string   `json:"status"`
	AvailabilityPct     *float64 `json:"availability_pct"`
	EvaluatedAccounts   int      `json:"evaluated_accounts"`
	SampleCount24h      int      `json:"sample_count_24h"`
	SampleCount7d       int      `json:"sample_count_7d"`
	ExcludedSampleCount int      `json:"excluded_sample_count"`
	SampleBasisZH       string   `json:"sample_basis_zh"`
	SampleBasisEN       string   `json:"sample_basis_en"`
}

func (s *Server) systemDaySLA(ctx context.Context, now time.Time) (dashboardSLA, error) {
	w, err := s.store.AccountAvailability24h(ctx, now, s.cfg.MailOnDemandOnly)
	summary := dashboardSLA{Window: "24h", Status: "no_data", AvailabilityPct: w.AvailabilityPct, EvaluatedAccounts: w.EvaluatedAccounts, SampleCount24h: w.SampleCount, ExcludedSampleCount: w.ExcludedSampleCount, SampleBasisZH: w.SampleBasisZH, SampleBasisEN: w.SampleBasisEN}
	if w.EvaluatedAccounts > 0 && w.AvailabilityPct != nil {
		summary.Status = "healthy"
		if *w.AvailabilityPct < 95 {
			summary.Status = "warning"
		}
	}
	return summary, err
}

func standbyWarnings(states map[string]string) int {
	n := 0
	for _, state := range states {
		if state == "standby_degraded" {
			n++
		}
	}
	return n
}

func systemPosture(overall string, standbyDegraded int, slaWarning bool) string {
	if overall != "healthy" {
		return overall
	}
	if slaWarning {
		return "degraded"
	}
	if standbyDegraded > 0 {
		return "standby_warning"
	}
	return "healthy"
}

type capabilityCheck struct {
	systemCheck
	Standby    bool    `json:"standby,omitempty"`
	AccountIDs []int64 `json:"account_ids,omitempty"`
	ReasonCode string  `json:"reason_code,omitempty"`
}

func capabilityChecks(checks []systemCheck, standby map[string]store.StandbyCapabilitySummary) []capabilityCheck {
	out := make([]capabilityCheck, 0, len(checks))
	for _, c := range checks {
		check := capabilityCheck{systemCheck: c, Standby: c.Status == "standby" || strings.HasPrefix(c.Status, "standby_")}
		if c.Status == "standby_degraded" {
			summary := standby[strings.TrimSuffix(c.Name, "_standby")]
			check.AccountIDs, check.ReasonCode = summary.AccountIDs, summary.ReasonCode
		}
		out = append(out, check)
	}
	return out
}
