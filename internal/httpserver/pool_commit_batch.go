package httpserver

import (
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

func (s *Server) poolCommitLeases(c *gin.Context) {
	var input struct {
		LeaseIDs []string `json:"lease_ids"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	client := poolClient(c)
	leases, err := s.store.CommitPoolLeases(c.Request.Context(), client.ID, input.LeaseIDs)
	if err != nil {
		s.poolError(c, err)
		return
	}
	if len(leases) > 0 {
		resourceID := leases[0].ID
		if len(leases) > 1 {
			resourceID = fmt.Sprintf("batch:%d", len(leases))
		}
		const maxSummaryIDs = 8
		summaryIDs := make([]string, 0, min(len(leases), maxSummaryIDs))
		for i := 0; i < len(leases) && i < maxSummaryIDs; i++ {
			summaryIDs = append(summaryIDs, leases[i].ID)
		}
		detail := fmt.Sprintf("count=%d client_id=%s lease_ids=%s", len(leases), client.ID, strings.Join(summaryIDs, ","))
		if len(leases) > len(summaryIDs) {
			detail += fmt.Sprintf(" (+%d more)", len(leases)-len(summaryIDs))
		}
		s.audit(c, nil, client.Project, "pool_commit", "pool_lease", resourceID, "success", detail)
	}
	c.JSON(200, gin.H{"data": gin.H{"leases": leases}})
}
