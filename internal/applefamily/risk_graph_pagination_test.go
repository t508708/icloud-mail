package applefamily

import (
	"context"
	"fmt"
	"testing"
	"time"

	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type riskGraphPaginationRepo struct {
	*refinementAntiBanRepo
	totalRows   int
	pageCalls   int
	limitsSeen  []int
	offsetsSeen []int
}

func (r *riskGraphPaginationRepo) ListFamilyOverview(_ context.Context, _, _ string, limit, offset int) ([]store.FamilyOverviewRow, int, error) {
	r.pageCalls++
	r.limitsSeen = append(r.limitsSeen, limit)
	r.offsetsSeen = append(r.offsetsSeen, offset)
	if limit > 1000 {
		// Replicate store silent clamp that previously truncated accounts after row 20.
		limit = 20
	}
	if offset >= r.totalRows {
		return nil, r.totalRows, nil
	}
	end := offset + limit
	if end > r.totalRows {
		end = r.totalRows
	}
	rows := make([]store.FamilyOverviewRow, 0, end-offset)
	for i := offset; i < end; i++ {
		id := int64(i + 1)
		orgID := int64(1 + (i/5)*5)
		isOrg := id == orgID
		rows = append(rows, store.FamilyOverviewRow{
			AccountID: id,
			Email:     fmt.Sprintf("acct-%d@icloud.com", id),
			Enabled:   true,
			Snapshot: &domain.FamilySnapshot{
				AccountID:      id,
				FamilyGroupKey: fmt.Sprintf("fam-%d", (i/5)+1),
				Organizer:      isOrg,
				Member:         !isOrg,
				MembersCount:   5,
			},
		})
	}
	return rows, r.totalRows, nil
}

func TestBuildAntiBanRiskGraphPaginatesFamilyOverviewWithoutSilentLimitClamp(t *testing.T) {
	const totalAccounts = 525
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	base := newRefinementAntiBanRepo()
	for i := 0; i < totalAccounts; i++ {
		id := int64(i + 1)
		base.accounts[id] = domain.Account{
			ID:      id,
			Email:   fmt.Sprintf("acct-%d@icloud.com", id),
			Enabled: true,
		}
	}
	// Mark account #525 (on page 2) as frozen so family contagion for organizer #521 proves page 2 was merged.
	until := now.Add(2 * time.Hour)
	base.riskStates[totalAccounts] = domain.AccountRiskState{
		AccountID:   totalAccounts,
		State:       domain.RiskStateFrozenLocked,
		FrozenUntil: &until,
	}

	repo := &riskGraphPaginationRepo{
		refinementAntiBanRepo: base,
		totalRows:             totalAccounts,
	}
	svc := New(repo, nil, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer svc.Close()

	graph, err := svc.AntiBanRiskGraph(context.Background())
	if err != nil {
		t.Fatalf("AntiBanRiskGraph: %v", err)
	}

	if repo.pageCalls != 2 {
		t.Fatalf("expected 2 paginated ListFamilyOverview calls (500 + 25), got %d (limits=%v offsets=%v)", repo.pageCalls, repo.limitsSeen, repo.offsetsSeen)
	}
	for i, lim := range repo.limitsSeen {
		if lim != 500 {
			t.Fatalf("call %d used limit=%d, want 500 (must stay <= 1000 store cap)", i, lim)
		}
	}
	if len(repo.offsetsSeen) != 2 || repo.offsetsSeen[0] != 0 || repo.offsetsSeen[1] != 500 {
		t.Fatalf("unexpected offsets: %v", repo.offsetsSeen)
	}
	foundLateFamily := false
	for _, fc := range graph.FamilyContagion {
		if fc.OrganizerID == 521 && len(fc.FrozenMemberIDs) == 1 && fc.FrozenMemberIDs[0] == totalAccounts {
			foundLateFamily = true
			break
		}
	}
	if !foundLateFamily {
		t.Fatalf("expected family contagion for page-2 organizer 521 / frozen member 525, got %+v", graph.FamilyContagion)
	}
}
