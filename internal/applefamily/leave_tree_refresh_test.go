package applefamily

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type staleOrgTreeRepo struct {
	Repository
	accounts map[int64]domain.Account
	rows     []store.FamilyOverviewRow
}

func (r *staleOrgTreeRepo) ListFamilyTreeRows(_ context.Context, _ []int64) ([]store.FamilyOverviewRow, error) {
	return r.rows, nil
}

func (r *staleOrgTreeRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if acc, ok := r.accounts[id]; ok {
		return acc, nil
	}
	return domain.Account{}, sql.ErrNoRows
}

func (r *staleOrgTreeRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, sql.ErrNoRows
}

func TestResolveAccountsTreeMeta_DoesNotOverrideFreshNonMemberWithStaleOrganizer(t *testing.T) {
	now := time.Now().UTC()
	orgChecked := now.Add(-10 * time.Minute)
	memberChecked := now.Add(-5 * time.Second)

	orgSnap := domain.FamilySnapshot{
		AccountID:    29,
		Member:       true,
		Organizer:    true,
		MembersCount: 2,
		CheckedAt:    orgChecked,
		Members: []domain.FamilyMember{
			{AppleID: "org@example.com", Organizer: true, Self: true},
			{AppleID: "left-member@example.com", Organizer: false, Self: false},
		},
	}
	leftSnap := domain.FamilySnapshot{
		AccountID: 35,
		Member:    false,
		Organizer: false,
		CheckedAt: memberChecked,
	}

	svc := &Service{
		repo: &staleOrgTreeRepo{
			accounts: map[int64]domain.Account{
				29: {ID: 29, Email: "org@example.com", Enabled: true},
				35: {ID: 35, Email: "left-member@example.com", Enabled: true},
			},
			rows: []store.FamilyOverviewRow{
				{AccountID: 29, Email: "org@example.com", LoginID: "org@example.com", Enabled: true, Snapshot: &orgSnap},
				{AccountID: 35, Email: "left-member@example.com", LoginID: "left-member@example.com", Enabled: true, Snapshot: &leftSnap},
			},
		},
	}

	accounts := []domain.Account{
		{ID: 29, Email: "org@example.com", Enabled: true},
		{ID: 35, Email: "left-member@example.com", Enabled: true},
	}
	meta := svc.ResolveAccountsTreeMeta(context.Background(), accounts, func(int64) bool { return true })
	got := meta[35]
	if got.FamilyMembershipStatus != "not_joined" {
		t.Fatalf("expected fresh non-member to stay not_joined despite stale organizer snapshot, got %+v", got)
	}
	if got.FamilyOrganizerAccountID != 0 || got.FamilyOrganizerEmail != "" {
		t.Fatalf("expected organizer attribution cleared for freshly left member, got %+v", got)
	}
}

type roleSyncFakeRepo struct {
	Repository
	account     domain.Account
	saved       domain.FamilySnapshot
	syncedRoles []string
	syncErr     error
	overview    []store.FamilyOverviewRow
}

func (r *roleSyncFakeRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}

func (r *roleSyncFakeRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, sql.ErrNoRows
}

func (r *roleSyncFakeRepo) GetNativeDevice(_ context.Context, _ int64) (domain.NativeDevice, error) {
	return domain.NativeDevice{}, sql.ErrNoRows
}

func (r *roleSyncFakeRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, sql.ErrNoRows
}

func (r *roleSyncFakeRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, sql.ErrNoRows
}

func (r *roleSyncFakeRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return r.saved, nil
}

func (r *roleSyncFakeRepo) SaveFamilySnapshotForIdentity(_ context.Context, snap domain.FamilySnapshot, _ string) error {
	r.saved = snap
	return nil
}

func (r *roleSyncFakeRepo) UpdateAccountRoleIfChanged(_ context.Context, _ int64, role string) (bool, error) {
	r.syncedRoles = append(r.syncedRoles, role)
	if r.syncErr != nil {
		return false, r.syncErr
	}
	if r.account.AccountRole == role {
		return false, nil
	}
	r.account.AccountRole = role
	return true, nil
}

func (r *roleSyncFakeRepo) ListFamilyOverview(_ context.Context, _ string, _ string, _ int, _ int) ([]store.FamilyOverviewRow, int, error) {
	return r.overview, len(r.overview), nil
}

func (r *roleSyncFakeRepo) FamilyOverviewCounts(_ context.Context, _ time.Time) (store.FamilyOverviewCounts, error) {
	return store.FamilyOverviewCounts{}, nil
}

func (r *roleSyncFakeRepo) ListFamilyTreeRows(_ context.Context, _ []int64) ([]store.FamilyOverviewRow, error) {
	return r.overview, nil
}

func TestSaveFamilySnapshot_SyncsAccountRole(t *testing.T) {
	tests := []struct {
		name     string
		initial  string
		snap     domain.FamilySnapshot
		wantRole string
		wantCall string
	}{
		{
			name:     "organizer syncs to primary",
			initial:  domain.AccountRoleMember,
			snap:     domain.FamilySnapshot{Member: true, Organizer: true},
			wantRole: domain.AccountRolePrimary,
			wantCall: domain.AccountRolePrimary,
		},
		{
			name:     "member syncs to member",
			initial:  domain.AccountRolePrimary,
			snap:     domain.FamilySnapshot{Member: true, Organizer: false},
			wantRole: domain.AccountRoleMember,
			wantCall: domain.AccountRoleMember,
		},
		{
			name:     "left member reverts to primary",
			initial:  domain.AccountRoleMember,
			snap:     domain.FamilySnapshot{Member: false, Organizer: false},
			wantRole: domain.AccountRolePrimary,
			wantCall: domain.AccountRolePrimary,
		},
		{
			name:     "standalone primary stays primary",
			initial:  domain.AccountRolePrimary,
			snap:     domain.FamilySnapshot{Member: false, Organizer: false},
			wantRole: domain.AccountRolePrimary,
			wantCall: domain.AccountRolePrimary,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &roleSyncFakeRepo{
				account: domain.Account{ID: 42, Email: "u@icloud.com", AccountRole: tc.initial, Enabled: true},
			}
			svc := &Service{repo: repo, now: time.Now}
			if _, err := svc.saveFamilySnapshot(context.Background(), repo.account, tc.snap, 0); err != nil {
				t.Fatalf("saveFamilySnapshot failed: %v", err)
			}
			if len(repo.syncedRoles) != 1 || repo.syncedRoles[0] != tc.wantCall {
				t.Fatalf("expected synced role [%s], got %v", tc.wantCall, repo.syncedRoles)
			}
			if repo.account.AccountRole != tc.wantRole {
				t.Fatalf("expected final role %s, got %s", tc.wantRole, repo.account.AccountRole)
			}
		})
	}

	t.Run("role sync error does not fail snapshot save", func(t *testing.T) {
		repo := &roleSyncFakeRepo{
			account: domain.Account{ID: 43, Email: "e@icloud.com", AccountRole: domain.AccountRolePrimary, Enabled: true},
			syncErr: sql.ErrConnDone,
		}
		svc := &Service{repo: repo, now: time.Now}
		if _, err := svc.saveFamilySnapshot(context.Background(), repo.account, domain.FamilySnapshot{Member: true}, 0); err != nil {
			t.Fatalf("expected role sync error to be swallowed, got %v", err)
		}
	})
}

func TestListFamilyOverview_DoesNotOverrideFreshNonMemberWithStaleOrganizer(t *testing.T) {
	now := time.Now().UTC()
	orgSnap := domain.FamilySnapshot{
		AccountID:    29,
		Member:       true,
		Organizer:    true,
		MembersCount: 2,
		CheckedAt:    now.Add(-10 * time.Minute),
		Members: []domain.FamilyMember{
			{AppleID: "org@example.com", Organizer: true, Self: true},
			{AppleID: "left-member@example.com"},
			{AppleID: "epoch-zero@example.com"},
		},
	}
	leftSnap := domain.FamilySnapshot{
		AccountID: 35,
		Member:    false,
		CheckedAt: now.Add(-5 * time.Second),
	}
	epochZeroSnap := domain.FamilySnapshot{
		AccountID: 36,
		Member:    false,
		CheckedAt: time.Unix(0, 0).UTC(),
	}
	repo := &roleSyncFakeRepo{
		overview: []store.FamilyOverviewRow{
			{AccountID: 29, Email: "org@example.com", LoginID: "org@example.com", Enabled: true, Snapshot: &orgSnap},
			{AccountID: 35, Email: "left-member@example.com", LoginID: "left-member@example.com", Enabled: true, Snapshot: &leftSnap},
			{AccountID: 36, Email: "epoch-zero@example.com", LoginID: "epoch-zero@example.com", Enabled: true, Snapshot: &epochZeroSnap},
		},
	}
	svc := &Service{repo: repo, now: time.Now}
	overview, err := svc.ListFamilyOverview(context.Background(), "", "all", 20, 0)
	if err != nil {
		t.Fatalf("ListFamilyOverview failed: %v", err)
	}
	byID := map[int64]OverviewItem{}
	for _, item := range overview.Items {
		byID[item.AccountID] = item
	}
	if byID[35].MembershipStatus != "not_joined" {
		t.Fatalf("expected fresh non-member to stay not_joined, got %+v", byID[35])
	}
	if byID[36].MembershipStatus != "member" {
		t.Fatalf("expected unix-epoch-zero snapshot to allow organizer fallback, got %+v", byID[36])
	}
}
