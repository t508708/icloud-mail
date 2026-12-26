package applefamily

import (
	"context"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// AccountTreeMeta carries purely local account market/region and family
// organizer-member grouping metadata for list views (zero upstream I/O).
type AccountTreeMeta struct {
	MarketCode               string
	MarketLabel              string
	Region                   string
	RegionLabel              string
	FamilyMembershipStatus   string
	FamilyGroupKey           string
	FamilyOrganizerAccountID int64
	FamilyOrganizerEmail     string
	FamilyMembersCount       int
}

type localOrganizerInfo struct {
	accountID    int64
	email        string
	groupKey     string
	membersCount int
	checkedAt    time.Time
}

type localOrganizerIndex struct {
	capacity      organizerCapacitySummary
	overviewByID  map[int64]store.FamilyOverviewRow
	byGroupKey    map[string]localOrganizerInfo
	byMemberEmail map[string]localOrganizerInfo
}

func isZeroSnapshotTime(t time.Time) bool {
	return t.IsZero() || t.UnixNano() <= 0
}

func canFallbackToOrganizerMember(targetSnap *domain.FamilySnapshot, organizerCheckedAt time.Time) bool {
	if targetSnap == nil || isZeroSnapshotTime(targetSnap.CheckedAt) {
		return true
	}
	return !isZeroSnapshotTime(organizerCheckedAt) && organizerCheckedAt.After(targetSnap.CheckedAt)
}

func (s *Service) buildLocalOrganizerIndex(ctx context.Context, ids []int64) (localOrganizerIndex, error) {
	return s.buildLocalOrganizerIndexWithOptions(ctx, ids, false)
}

func (s *Service) buildLocalOrganizerIndexWithOptions(ctx context.Context, ids []int64, includeDisabledOrganizers bool) (localOrganizerIndex, error) {
	idx := localOrganizerIndex{
		capacity:      organizerCapacitySummary{Known: true},
		overviewByID:  make(map[int64]store.FamilyOverviewRow),
		byGroupKey:    make(map[string]localOrganizerInfo),
		byMemberEmail: make(map[string]localOrganizerInfo),
	}
	var rows []store.FamilyOverviewRow
	if repo, ok := s.repo.(interface {
		ListFamilyTreeRows(context.Context, []int64) ([]store.FamilyOverviewRow, error)
	}); ok {
		var err error
		rows, err = repo.ListFamilyTreeRows(ctx, ids)
		if err != nil {
			return idx, err
		}
	} else {
		const batch = 200
		for {
			page, total, err := s.repo.ListFamilyOverview(ctx, "", "all", batch, len(rows))
			if err != nil {
				return idx, err
			}
			rows = append(rows, page...)
			if len(page) == 0 || len(rows) >= total {
				break
			}
		}
	}
	for _, row := range rows {
		idx.overviewByID[row.AccountID] = row
		if (!includeDisabledOrganizers && !row.Enabled) || row.Snapshot == nil || !row.Snapshot.Organizer {
			continue
		}
		groupKey := familyGroupKey(*row.Snapshot, row.LoginID)
		membersCount := max(row.Snapshot.MembersCount, len(row.Snapshot.Members))
		idx.capacity.OrganizerCount++
		if membersCount >= 6 {
			idx.capacity.FullOrganizerCount++
		} else {
			idx.capacity.OpenOrganizerCount++
		}
		info := localOrganizerInfo{
			accountID:    row.AccountID,
			email:        row.Email,
			groupKey:     groupKey,
			membersCount: membersCount,
			checkedAt:    row.Snapshot.CheckedAt,
		}
		if groupKey != "" {
			if _, exists := idx.byGroupKey[groupKey]; !exists {
				idx.byGroupKey[groupKey] = info
			}
		}
		orgNormEmail := domain.NormalizeEmail(row.Email)
		orgNormLogin := domain.NormalizeEmail(row.LoginID)
		for _, member := range row.Snapshot.Members {
			if member.Organizer {
				continue
			}
			norm := domain.NormalizeEmail(member.AppleID)
			if norm == "" || strings.Contains(norm, "*") || norm == orgNormEmail || norm == orgNormLogin {
				continue
			}
			if cur, exists := idx.byMemberEmail[norm]; !exists || (!isZeroSnapshotTime(info.checkedAt) && (isZeroSnapshotTime(cur.checkedAt) || info.checkedAt.After(cur.checkedAt))) {
				idx.byMemberEmail[norm] = info
			}
		}
	}
	idx.capacity.AllFull = idx.capacity.OrganizerCount > 0 && idx.capacity.OpenOrganizerCount == 0
	return idx, nil
}

func (idx localOrganizerIndex) matchOrganizerForEmails(groupKey string, emails ...string) (localOrganizerInfo, bool) {
	if groupKey != "" {
		if info, ok := idx.byGroupKey[groupKey]; ok {
			return info, true
		}
	}
	for _, raw := range emails {
		if norm := domain.NormalizeEmail(raw); norm != "" {
			if info, ok := idx.byMemberEmail[norm]; ok {
				return info, true
			}
		}
	}
	return localOrganizerInfo{}, false
}

func applyOrganizerVisibility(orgID int64, orgEmail string, allowed func(int64) bool) (int64, string) {
	orgEmail = strings.TrimSpace(orgEmail)
	if orgID > 0 {
		if allowed == nil || !allowed(orgID) {
			if orgEmail != "" {
				return 0, maskedFamilyEmail(orgEmail)
			}
			return 0, ""
		}
		return orgID, orgEmail
	}
	if orgEmail != "" {
		return 0, maskedFamilyEmail(orgEmail)
	}
	return 0, ""
}

func externalOrganizerEmail(snapshot *domain.FamilySnapshot) string {
	if snapshot == nil {
		return ""
	}
	for _, member := range snapshot.Members {
		if member.Organizer && strings.TrimSpace(member.AppleID) != "" {
			return strings.TrimSpace(member.AppleID)
		}
	}
	return ""
}

func (s *Service) isAccountInLocalOrganizerRoster(ctx context.Context, account domain.Account) bool {
	if s == nil || s.repo == nil || account.ID <= 0 {
		return false
	}
	idx, _ := s.buildLocalOrganizerIndex(ctx, nil)
	info, ok := idx.matchOrganizerForEmails("", account.Email, accountAppleLoginID(account))
	return ok && info.accountID != account.ID
}

// ResolveAccountsTreeMeta resolves purely local market/region and family
// organizer-member grouping metadata for a batch of accounts without issuing
// any upstream network calls. Multi-admin visibility is enforced via allowed.
func (s *Service) ResolveAccountsTreeMeta(ctx context.Context, accounts []domain.Account, allowed func(int64) bool) map[int64]AccountTreeMeta {
	result, _ := s.resolveAccountsTreeMeta(ctx, accounts, allowed, false, false)
	return result
}

// ResolveAccountsTreeMetaStrict resolves local organizer-member grouping metadata
// including disabled organizers and propagates repository read errors.
func (s *Service) ResolveAccountsTreeMetaStrict(ctx context.Context, accounts []domain.Account, allowed func(int64) bool, includeDisabledOrganizers bool) (map[int64]AccountTreeMeta, error) {
	return s.resolveAccountsTreeMeta(ctx, accounts, allowed, includeDisabledOrganizers, true)
}

func (s *Service) resolveAccountsTreeMeta(ctx context.Context, accounts []domain.Account, allowed func(int64) bool, includeDisabledOrganizers, strictErrors bool) (map[int64]AccountTreeMeta, error) {
	result := make(map[int64]AccountTreeMeta, len(accounts))
	if s == nil || s.repo == nil || len(accounts) == 0 {
		return result, nil
	}
	ids := make([]int64, 0, len(accounts))
	for _, acc := range accounts {
		if acc.ID > 0 && domain.NormalizeMailboxType(acc.MailboxType) != domain.MailboxTypeCustom {
			ids = append(ids, acc.ID)
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	idx, err := s.buildLocalOrganizerIndexWithOptions(ctx, ids, includeDisabledOrganizers)
	if err != nil && strictErrors {
		return nil, err
	}
	reader, _ := s.marketReaderFor(ctx, ids)
	for _, acc := range accounts {
		if acc.ID <= 0 || domain.NormalizeMailboxType(acc.MailboxType) == domain.MailboxTypeCustom {
			continue
		}
		var hint *store.FamilyOverviewRow
		if row, ok := idx.overviewByID[acc.ID]; ok {
			rowCopy := row
			hint = &rowCopy
		}
		market := s.resolveMarketFrom(ctx, acc.ID, hint, reader)
		regionInfo := verifiedFamilyRegion{Partition: market.Partition}
		meta := AccountTreeMeta{
			MarketCode:             market.CountryCode,
			MarketLabel:            market.MarketLabel(),
			Region:                 regionInfo.Partition,
			RegionLabel:            regionInfo.ShortLabel(),
			FamilyMembershipStatus: "not_joined",
		}

		var snap *domain.FamilySnapshot
		if hint != nil {
			snap = hint.Snapshot
		} else if loaded, err := s.repo.GetFamilySnapshot(ctx, acc.ID); err == nil {
			snap = &loaded
		}

		loginID := accountAppleLoginID(acc)
		if snap != nil && snap.Organizer {
			meta.FamilyMembershipStatus = "organizer"
			meta.FamilyGroupKey = familyGroupKey(*snap, loginID)
			meta.FamilyMembersCount = max(snap.MembersCount, len(snap.Members))
		} else if snap != nil && snap.Member {
			meta.FamilyMembershipStatus = "member"
			meta.FamilyGroupKey = familyGroupKey(*snap, loginID)
			meta.FamilyMembersCount = max(snap.MembersCount, len(snap.Members))
			if org, ok := idx.matchOrganizerForEmails(meta.FamilyGroupKey, acc.Email, loginID); ok && org.accountID != acc.ID {
				if meta.FamilyGroupKey == "" {
					meta.FamilyGroupKey = org.groupKey
				}
				if meta.FamilyMembersCount == 0 {
					meta.FamilyMembersCount = org.membersCount
				}
				meta.FamilyOrganizerAccountID, meta.FamilyOrganizerEmail = applyOrganizerVisibility(org.accountID, org.email, allowed)
			} else if extEmail := externalOrganizerEmail(snap); extEmail != "" {
				meta.FamilyOrganizerAccountID, meta.FamilyOrganizerEmail = applyOrganizerVisibility(0, extEmail, allowed)
			}
		} else if org, ok := idx.matchOrganizerForEmails("", acc.Email, loginID); ok && org.accountID != acc.ID {
			// 若子号自身已有更新的“非家庭成员”快照（例如刚退组或刚从 Apple 刷新确认已退出），
			// 不允许被尚未刷新的陈旧组织者快照重新挂回旧主号归属。
			if canFallbackToOrganizerMember(snap, org.checkedAt) {
				meta.FamilyMembershipStatus = "member"
				meta.FamilyGroupKey = org.groupKey
				meta.FamilyMembersCount = org.membersCount
				meta.FamilyOrganizerAccountID, meta.FamilyOrganizerEmail = applyOrganizerVisibility(org.accountID, org.email, allowed)
			}
		}

		result[acc.ID] = meta
	}
	return result, nil
}
