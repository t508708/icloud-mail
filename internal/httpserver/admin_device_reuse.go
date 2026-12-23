package httpserver

import (
	"github.com/gin-gonic/gin"

	"icloud-api/internal/store"
)

func (s *Server) adminDeviceReuse(c *gin.Context, accountID int64) (store.DeviceReuseSummary, error) {
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		return store.DeviceReuseSummary{}, err
	}
	var scope []int64
	if !grants.allows(0, adminPermissionView) {
		scope = make([]int64, 0)
		accounts, err := s.store.ListAccounts(c.Request.Context())
		if err != nil {
			return store.DeviceReuseSummary{}, err
		}
		for _, account := range accounts {
			if grants.allows(account.ID, adminPermissionView) {
				scope = append(scope, account.ID)
			}
		}
	}
	return s.store.DeviceReuse(c.Request.Context(), accountID, scope)
}

func deviceReusePenalty(sharedAccounts int) int {
	if sharedAccounts <= 1 {
		return 0
	}
	return min((sharedAccounts-1)*10, 40)
}

// External devices carry a smaller deduction than conflicting virtual identities.
func deviceIsolationPenalty(reuse store.DeviceReuseSummary) int {
	virtual := deviceReusePenalty(reuse.VirtualSharedAccountCount)
	external := min(max(0, reuse.ExternalSharedAccountCount-1)*2, 8)
	return min(virtual+external, 40)
}
