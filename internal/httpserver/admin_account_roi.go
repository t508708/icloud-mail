package httpserver

import (
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

func (s *Server) adminAPIAccountROI(c *gin.Context) {
	disposition, order, q := c.DefaultQuery("disposition", "all"), c.DefaultQuery("sort", "roi_score_asc"), strings.ToLower(strings.TrimSpace(c.Query("q")))
	valid := func(value, choices string) bool { return strings.Contains("|"+choices+"|", "|"+value+"|") }
	role := c.DefaultQuery("role", "all")
	if !valid(role, "all|primary|member") || !valid(disposition, "all|healthy_core|throttled|low_yield|idle|action_required") || !valid(order, "roi_score_asc|roi_score_desc|messages_desc|aliases_desc|throttles_desc|age_desc") || len([]rune(q)) > 128 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "role、disposition、sort 或 q 参数有误")
		return
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	now := s.now().UTC()
	rows, err := s.store.ListAccountROI(c.Request.Context(), now)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if role != "all" {
		filtered := make([]store.AccountROI, 0)
		for _, row := range rows {
			if row.AccountRole == role {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	summary, items := accountROIView(rows, func(id int64) bool { return grants.allows(id, adminPermissionView) }, disposition, order, q)
	writeAdminAPIData(c, http.StatusOK, gin.H{"summary": summary, "items": items, "generated_at": now})
}
func accountROIView(rows []store.AccountROI, visible func(int64) bool, disposition, order, q string) (map[string]float64, []store.AccountROI) {
	summary := map[string]float64{}
	for _, key := range strings.Fields("total_accounts primary_accounts member_accounts enabled_accounts total_active_aliases total_lifetime_aliases_created total_pool_available total_messages_received total_verification_hits avg_availability_pct avg_roi_score throttled_accounts idle_accounts low_yield_accounts action_required_accounts disabled_accounts") {
		summary[key] = 0
	}
	items := make([]store.AccountROI, 0)
	for _, r := range rows {
		if !visible(r.AccountID) {
			continue
		}
		summary["total_accounts"]++
		if r.AccountRole == "member" {
			summary["member_accounts"]++
		} else {
			summary["primary_accounts"]++
		}
		if r.Enabled {
			summary["enabled_accounts"]++
			summary["avg_availability_pct"] += r.AvailabilityPct
			summary["avg_roi_score"] += float64(r.ROIScore)
			// 停用账号不计入均值与处置建议计数，避免残留警示。
			if r.Disposition != "healthy_core" {
				summary[r.Disposition+"_accounts"]++
			}
		} else {
			summary["disabled_accounts"]++
		}
		summary["total_active_aliases"] += float64(r.ActiveAliases)
		summary["total_lifetime_aliases_created"] += float64(r.LifetimeCreatedCount)
		summary["total_pool_available"] += float64(r.PoolAvailableCount)
		summary["total_messages_received"] += float64(r.TotalMessagesReceived)
		summary["total_verification_hits"] += float64(r.VerificationMessagesCount)
		if (disposition == "all" || r.Disposition == disposition) && (q == "" || strings.Contains(strings.ToLower(r.Name), q) || strings.Contains(strings.ToLower(r.Email), q)) {
			items = append(items, r)
		}
	}
	if n := summary["enabled_accounts"]; n > 0 {
		summary["avg_availability_pct"] /= n
		summary["avg_roi_score"] /= n
	}
	value := func(r store.AccountROI) float64 {
		switch order {
		case "roi_score_desc":
			return -float64(r.ROIScore)
		case "messages_desc":
			return -float64(r.TotalMessagesReceived)
		case "aliases_desc":
			return -float64(r.TotalAliases)
		case "throttles_desc":
			return -float64(r.ThrottleCount)
		case "age_desc":
			return -r.AgeDays
		default:
			return float64(r.ROIScore)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := value(items[i]), value(items[j])
		if a == b {
			if items[i].AccountRole != items[j].AccountRole {
				return items[i].AccountRole == "primary"
			}
			return items[i].AccountID < items[j].AccountID
		}
		return a < b
	})
	return summary, items
}
