package httpserver

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

type commercialReportTotals struct {
	ClaimRequestsInWindow    int64   `json:"claim_requests_in_window"`
	PeakAliasOccupancy       int64   `json:"peak_alias_occupancy"`
	CurrentOccupiedAliases   int64   `json:"current_occupied_aliases"`
	ClientCount              int     `json:"client_count"`
	ActiveLeases             int64   `json:"active_leases"`
	SharedAliases            int64   `json:"shared_aliases"`
	ClaimsInWindow           int64   `json:"claims_in_window"`
	CommitsInWindow          int64   `json:"commits_in_window"`
	ReleasesInWindow         int64   `json:"releases_in_window"`
	WebhookDeliveredInWindow int64   `json:"webhook_delivered_in_window"`
	WebhookFailedInWindow    int64   `json:"webhook_failed_in_window"`
	WebhookFailureRatePct    float64 `json:"webhook_failure_rate_pct"`
	ActivityUnits            int64   `json:"activity_units"`
}

type commercialReportClient struct {
	ClaimRequestsInWindow    int64   `json:"claim_requests_in_window"`
	PeakAliasOccupancy       int64   `json:"peak_alias_occupancy"`
	CurrentOccupiedAliases   int64   `json:"current_occupied_aliases"`
	ClientID                 string  `json:"client_id"`
	ClientName               string  `json:"client_name"`
	Enabled                  bool    `json:"enabled"`
	ActiveLeases             int64   `json:"active_leases"`
	SharedAliases            int64   `json:"shared_aliases"`
	ClaimsInWindow           int64   `json:"claims_in_window"`
	CommitsInWindow          int64   `json:"commits_in_window"`
	ReleasesInWindow         int64   `json:"releases_in_window"`
	WebhookDeliveredInWindow int64   `json:"webhook_delivered_in_window"`
	WebhookFailedInWindow    int64   `json:"webhook_failed_in_window"`
	WebhookFailureRatePct    float64 `json:"webhook_failure_rate_pct"`
	ActivityUnits            int64   `json:"activity_units"`
	ResourceSharePct         float64 `json:"resource_share_pct"`
}

type commercialReport struct {
	Period      string                   `json:"period"`
	WindowStart time.Time                `json:"window_start"`
	WindowEnd   time.Time                `json:"window_end"`
	GeneratedAt time.Time                `json:"generated_at"`
	Totals      commercialReportTotals   `json:"totals"`
	Clients     []commercialReportClient `json:"clients"`
}

func commercialReportPeriod(raw string, now time.Time) (string, int, bool) {
	switch raw {
	case "7d":
		return raw, 7, true
	case "30d":
		return raw, 30, true
	case "month":
		return raw, now.UTC().Day(), true
	default:
		return "", 0, false
	}
}

func buildCommercialReport(period string, now time.Time, items []store.CommercialPoolUsage) commercialReport {
	now = now.UTC()
	_, days, ok := commercialReportPeriod(period, now)
	if !ok || days < 1 {
		days = 30
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	windowStart := today.AddDate(0, 0, 1-days)
	report := commercialReport{Period: period, WindowStart: windowStart, WindowEnd: now, GeneratedAt: now, Clients: make([]commercialReportClient, 0, len(items))}
	for _, item := range items {
		client := commercialReportClient{
			ClaimRequestsInWindow: item.ClaimRequestsInWindow, PeakAliasOccupancy: item.PeakAliasOccupancy,
			CurrentOccupiedAliases: item.CurrentOccupiedAliases,
			ClientID:               item.ClientID, ClientName: item.ClientName, Enabled: item.Enabled,
			ActiveLeases: item.ActiveLeases, SharedAliases: item.SharedAliases,
			ClaimsInWindow: item.ClaimsInWindow, CommitsInWindow: item.CommitsInWindow, ReleasesInWindow: item.ReleasesInWindow,
			WebhookDeliveredInWindow: item.WebhookDeliveredInWindow, WebhookFailedInWindow: item.WebhookFailedInWindow,
		}
		client.ActivityUnits = client.ClaimsInWindow + client.CommitsInWindow + client.WebhookDeliveredInWindow
		denominator := client.WebhookDeliveredInWindow + client.WebhookFailedInWindow
		if denominator > 0 {
			client.WebhookFailureRatePct = float64(client.WebhookFailedInWindow) / float64(denominator) * 100
		}
		report.Clients = append(report.Clients, client)
		report.Totals.ClientCount++
		report.Totals.ClaimRequestsInWindow += client.ClaimRequestsInWindow
		report.Totals.PeakAliasOccupancy += client.PeakAliasOccupancy
		report.Totals.CurrentOccupiedAliases += client.CurrentOccupiedAliases
		report.Totals.ActiveLeases += client.ActiveLeases
		report.Totals.SharedAliases += client.SharedAliases
		report.Totals.ClaimsInWindow += client.ClaimsInWindow
		report.Totals.CommitsInWindow += client.CommitsInWindow
		report.Totals.ReleasesInWindow += client.ReleasesInWindow
		report.Totals.WebhookDeliveredInWindow += client.WebhookDeliveredInWindow
		report.Totals.WebhookFailedInWindow += client.WebhookFailedInWindow
		report.Totals.ActivityUnits += client.ActivityUnits
	}
	if total := report.Totals.WebhookDeliveredInWindow + report.Totals.WebhookFailedInWindow; total > 0 {
		report.Totals.WebhookFailureRatePct = float64(report.Totals.WebhookFailedInWindow) / float64(total) * 100
	}
	if report.Totals.ActivityUnits > 0 {
		for i := range report.Clients {
			report.Clients[i].ResourceSharePct = float64(report.Clients[i].ActivityUnits) / float64(report.Totals.ActivityUnits) * 100
		}
	}
	return report
}

func (s *Server) adminPoolCommercialReport(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.adminAPIRequireAccountPermission(c, 0, adminPermissionView) {
		return
	}
	now := s.now().UTC()
	period, days, ok := commercialReportPeriod(c.DefaultQuery("period", "30d"), now)
	if !ok {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "period must be 7d, 30d, or month")
		return
	}
	format := c.DefaultQuery("format", "json")
	if format != "json" && format != "csv" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "format must be json or csv")
		return
	}
	items, err := s.store.CommercialPoolUsage(c.Request.Context(), days, now)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	report := buildCommercialReport(period, now, items)
	if format == "json" {
		writeAdminAPIData(c, http.StatusOK, report)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="commercial-report-%s.csv"`, period))
	c.Header("Cache-Control", "no-store")
	w := csv.NewWriter(c.Writer)
	w.UseCRLF = true
	_ = w.Write([]string{"client_id", "client_name", "enabled", "active_leases", "shared_aliases", "claims_in_window", "commits_in_window", "releases_in_window", "webhook_delivered_in_window", "webhook_failed_in_window", "webhook_failure_rate_pct", "activity_units", "resource_share_pct", "claim_requests_in_window", "peak_alias_occupancy", "current_occupied_aliases"})
	for _, item := range report.Clients {
		_ = w.Write([]string{csvSafe(item.ClientID), csvSafe(item.ClientName), strconv.FormatBool(item.Enabled), strconv.FormatInt(item.ActiveLeases, 10), strconv.FormatInt(item.SharedAliases, 10), strconv.FormatInt(item.ClaimsInWindow, 10), strconv.FormatInt(item.CommitsInWindow, 10), strconv.FormatInt(item.ReleasesInWindow, 10), strconv.FormatInt(item.WebhookDeliveredInWindow, 10), strconv.FormatInt(item.WebhookFailedInWindow, 10), strconv.FormatFloat(item.WebhookFailureRatePct, 'f', 2, 64), strconv.FormatInt(item.ActivityUnits, 10), strconv.FormatFloat(item.ResourceSharePct, 'f', 2, 64), strconv.FormatInt(item.ClaimRequestsInWindow, 10), strconv.FormatInt(item.PeakAliasOccupancy, 10), strconv.FormatInt(item.CurrentOccupiedAliases, 10)})
	}
	w.Flush()
}
