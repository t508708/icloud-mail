package httpserver

import (
	"context"

	"icloud-api/internal/hmesync"
)

func safeAccountSessionInfo(ctx context.Context, raw any, accountID int64) (info hmesync.SessionInfo, ok bool) {
	service, hasMethod := raw.(interface {
		GetAccountSession(context.Context, int64) (hmesync.SessionInfo, error)
	})
	if !hasMethod || service == nil {
		return hmesync.SessionInfo{}, false
	}
	defer func() {
		if recover() != nil {
			info, ok = hmesync.SessionInfo{}, false
		}
	}()
	got, err := service.GetAccountSession(ctx, accountID)
	if err != nil {
		return hmesync.SessionInfo{}, false
	}
	return got, true
}

func mergeWebKeepaliveSessionInfo(hmeInfo hmesync.SessionInfo, hmeOK bool, acctInfo hmesync.SessionInfo, acctOK bool) (hmesync.SessionInfo, bool) {
	if !hmeOK && !acctOK {
		return hmesync.SessionInfo{}, false
	}
	if !acctOK {
		return hmeInfo, true
	}
	if !hmeOK {
		return acctInfo, true
	}

	hmeAuthed := hmeInfo.Status == hmesync.StatusAuthenticated
	acctAuthed := acctInfo.Status == hmesync.StatusAuthenticated
	if acctAuthed && !hmeAuthed {
		return acctInfo, true
	}
	if hmeAuthed && !acctAuthed {
		return hmeInfo, true
	}
	if !hmeAuthed && !acctAuthed {
		merged := hmeInfo
		if acctInfo.LastRefreshedAt != nil && (merged.LastRefreshedAt == nil || acctInfo.LastRefreshedAt.After(*merged.LastRefreshedAt)) {
			merged.LastRefreshedAt = acctInfo.LastRefreshedAt
		}
		if merged.NextRefreshAt == nil && acctInfo.NextRefreshAt != nil {
			merged.NextRefreshAt = acctInfo.NextRefreshAt
		}
		return merged, true
	}

	// Both iCloud Web (HME) and Apple Account web sessions are authenticated: prefer the most recently refreshed channel.
	primary, secondary := hmeInfo, acctInfo
	if acctInfo.LastRefreshedAt != nil && (hmeInfo.LastRefreshedAt == nil || acctInfo.LastRefreshedAt.After(*hmeInfo.LastRefreshedAt)) {
		primary, secondary = acctInfo, hmeInfo
	}
	merged := primary
	if merged.Health == "" {
		merged.Health = secondary.Health
	}
	if merged.LastRefreshedAt == nil {
		merged.LastRefreshedAt = secondary.LastRefreshedAt
	}
	primaryNextValid := merged.NextRefreshAt != nil && (merged.LastRefreshedAt == nil || merged.NextRefreshAt.After(*merged.LastRefreshedAt))
	secondaryNextValid := secondary.NextRefreshAt != nil && (merged.LastRefreshedAt == nil || secondary.NextRefreshAt.After(*merged.LastRefreshedAt))
	if !primaryNextValid && secondaryNextValid {
		merged.NextRefreshAt = secondary.NextRefreshAt
	}
	return merged, true
}

func safeWebKeepaliveSessionInfo(ctx context.Context, raw any, accountID int64) (hmesync.SessionInfo, bool) {
	hmeInfo, hmeOK := safeHMESessionInfo(ctx, raw, accountID)
	acctInfo, acctOK := safeAccountSessionInfo(ctx, raw, accountID)
	return mergeWebKeepaliveSessionInfo(hmeInfo, hmeOK, acctInfo, acctOK)
}
