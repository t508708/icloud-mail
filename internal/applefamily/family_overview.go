package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"icloud-api/internal/domain"
)

func familyMemberKey(accountID int64, appleID string) string {
	appleID = domain.NormalizeEmail(appleID)
	if accountID <= 0 || appleID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(strconv.FormatInt(accountID, 10) + "\x00" + appleID))
	return hex.EncodeToString(sum[:])
}

func (s *Service) familyMemberIdentityForKey(ctx context.Context, accountID int64, key string) (string, error) {
	if len(key) != sha256.Size*2 {
		return "", ErrFamilyTargetInvalid
	}
	if _, err := hex.DecodeString(key); err != nil {
		return "", ErrFamilyTargetInvalid
	}
	snapshot, err := s.repo.GetFamilySnapshot(ctx, accountID)
	if err != nil {
		if readinessMissing(err) {
			return "", ErrFamilyTargetInvalid
		}
		return "", err
	}
	identity, count := "", 0
	for _, member := range domain.NormalizeFamilyMembers(snapshot.Members) {
		if familyMemberKey(accountID, member.AppleID) == key {
			identity = member.AppleID
			count++
		}
	}
	if count != 1 {
		return "", ErrFamilyTargetInvalid
	}
	return identity, nil
}

type familyIdentityVisibilityKey struct{}

// WithFamilyIdentityVisibility applies the authenticated caller's account permissions.
// Without an explicit permission predicate, all member identities remain masked.
func WithFamilyIdentityVisibility(ctx context.Context, allowed func(int64) bool) context.Context {
	return context.WithValue(ctx, familyIdentityVisibilityKey{}, allowed)
}

func maskedFamilyEmail(email string) string {
	local, host, ok := strings.Cut(email, "@")
	if !ok || local == "" || host == "" {
		return "***"
	}
	runes := []rune(local)
	left, right := 3, 2
	if len(runes) <= 5 {
		left, right = 1, 1
	}
	if len(runes) <= 2 {
		right = 0
	}
	return string(runes[:left]) + "***" + string(runes[len(runes)-right:]) + "@" + host
}

func familyStorageLabels(source string) (string, string) {
	if source == "family_shared" {
		return "家庭共享订阅", "Family shared storage"
	}
	if source == "unknown" {
		return "共享状态未知", "Storage source unknown"
	}
	return "个人免费空间", "Personal free storage"
}

func familyMemberRole(member domain.FamilyMember) (string, string) {
	if member.Organizer {
		return "组织者", "Organizer"
	}
	return "成员", "Member"
}

func familySnapshotForViewer(snapshot domain.FamilySnapshot, allowed func(int64) bool) domain.FamilySnapshot {
	snapshot.MembershipStatus = "not_joined"
	if snapshot.Member {
		snapshot.MembershipStatus = "member"
	}
	if snapshot.Organizer {
		snapshot.MembershipStatus = "organizer"
	}
	snapshot.StorageTotalBytes = max(snapshot.StorageTotalBytes, snapshot.StorageBytes)
	if key := familyGroupKey(snapshot, ""); key != "" {
		snapshot.FamilyGroupKey = key
	}
	snapshot.SharedOrUnattributedBytes = nil
	snapshot.SharedOrOtherUsedBytes = nil
	// Complete related roster names before masking email identities or counting conflicts.
	snapshot.Members = domain.NormalizeFamilyMembers(snapshot.Members)
	snapshot.ManagedMemberCount, snapshot.KnownMembersUsedBytes = 0, 0
	if snapshot.Organizer {
		snapshot.StorageSource = "family_shared"
		if snapshot.StorageEnabled {
			snapshot.StorageParticipating = true
		}
	} else if !snapshot.Member {
		snapshot.StorageSource = "personal_free"
		snapshot.StorageParticipating = false
	} else if snapshot.StorageKnown {
		if snapshot.StorageParticipating && snapshot.StorageEnabled {
			snapshot.StorageSource = "family_shared"
		} else {
			snapshot.StorageSource = "personal_free"
			snapshot.StorageParticipating = false
		}
	} else {
		if snapshot.StorageSource != "family_shared" && snapshot.StorageSource != "personal_free" {
			snapshot.StorageSource = "personal_free"
			if snapshot.StorageParticipating && snapshot.StorageEnabled {
				snapshot.StorageSource = "family_shared"
			}
		}
		if snapshot.StorageSource == "personal_free" {
			snapshot.StorageParticipating = false
		} else if snapshot.StorageSource == "family_shared" && snapshot.StorageEnabled {
			snapshot.StorageParticipating = true
		}
	}
	snapshot.StorageSourceLabel, snapshot.StorageSourceLabelEN = familyStorageLabels(snapshot.StorageSource)
	snapshot.CanSwitchStorageSource = snapshot.Member && !snapshot.Organizer
	masks := make(map[string]int)
	names := make(map[string]int)
	for _, member := range snapshot.Members {
		if member.AppleID != "" {
			masks[maskedFamilyEmail(member.AppleID)]++
		}
		name := familyDisplayNameKey(member.DisplayName)
		if name != "" {
			names[name]++
		}
	}
	for i := range snapshot.Members {
		member := &snapshot.Members[i]
		if member.LocalAccountID > 0 || member.Self {
			snapshot.ManagedMemberCount++
		}
		original := member.AppleID
		if member.Organizer {
			member.StorageSource = "family_shared"
		} else if (member.Self || (snapshot.AccountID > 0 && member.LocalAccountID == snapshot.AccountID)) && snapshot.StorageSource != "" {
			member.StorageSource = snapshot.StorageSource
			part := snapshot.StorageSource == "family_shared"
			member.StorageParticipating = &part
		} else if member.StorageSource == "family_shared" || member.StorageSource == "personal_free" {
			// Preserve cross-account hydrated storage source from store.hydrateFamilySnapshotsUsage.
		} else if member.StorageParticipating != nil {
			if *member.StorageParticipating {
				member.StorageSource = "family_shared"
			} else {
				member.StorageSource = "personal_free"
			}
		} else if snapshot.StorageEnabled || snapshot.StorageTotalBytes > 0 {
			// 成员是否参与家庭共享存储未知：保持未知，不推断为 family_shared。
			member.StorageSource = "unknown"
		} else {
			member.StorageSource = "personal_free"
		}
		if member.StorageSource == "family_shared" {
			if n := member.StorageUsedBytes; n != nil && *n > 0 && *n <= (1<<63-1)-snapshot.KnownMembersUsedBytes {
				snapshot.KnownMembersUsedBytes += *n
			}
		}
		member.StorageSourceLabel, member.StorageSourceLabelEN = familyStorageLabels(member.StorageSource)
		member.RoleLabel, member.RoleLabelEN = familyMemberRole(*member)
		member.AppleIDMasked = maskedFamilyEmail(original)
		member.PoolOnlyUsage = member.StorageUsedBytes == nil && member.StorageSource == "family_shared" && snapshot.StorageUsedBytes != nil && *snapshot.StorageUsedBytes > 0
		member.UsedBytes = nil
		if member.StorageUsedBytes != nil {
			n := *member.StorageUsedBytes
			member.UsedBytes = &n
		}
		if original != "" {
			member.MemberKey = familyMemberKey(snapshot.AccountID, original)
			identityAccountID := member.LocalAccountID
			if member.Self {
				identityAccountID = snapshot.AccountID
			}
			if identityAccountID > 0 && allowed != nil && allowed(identityAccountID) {
				continue
			}
			if allowed != nil {
				member.LocalAccountID, member.LocalRole = 0, ""
			}
			member.AppleID = maskedFamilyEmail(original)
			if masks[member.AppleID] > 1 && member.MemberKey != "" {
				local, host, ok := strings.Cut(member.AppleID, "@")
				if ok {
					member.AppleID = local + "[" + member.MemberKey[:6] + "]@" + host
				}
			}
			local, _, _ := strings.Cut(original, "@")
			if strings.Contains(strings.ToLower(member.DisplayName), strings.ToLower(original)) || strings.EqualFold(member.DisplayName, local) {
				member.DisplayName = member.AppleID
			}
		}
	}
	for i := range snapshot.Members {
		member := &snapshot.Members[i]
		member.DisambiguatedName = member.DisplayName
		nameKey := familyDisplayNameKey(member.DisplayName)
		conflict := names[nameKey] > 1
		if !conflict && utf8.RuneCountInString(nameKey) >= 2 && !strings.Contains(nameKey, "@") {
			for other := range names {
				if other != nameKey && !strings.Contains(other, "@") && utf8.RuneCountInString(other) >= 2 && (strings.HasPrefix(other, nameKey) || strings.HasPrefix(nameKey, other)) {
					conflict = true
					break
				}
			}
		}
		if conflict && utf8.RuneCountInString(nameKey) >= 2 && !strings.Contains(nameKey, "@") {
			member.DisambiguatedName = member.DisplayName + "（" + member.RoleLabel + " · " + member.AppleIDMasked + "）"
			member.DisplayName = member.DisambiguatedName
		}
	}
	snapshot.ExternalMemberCount = max(snapshot.MembersCount, len(snapshot.Members)) - snapshot.ManagedMemberCount
	if snapshot.StorageUsedBytes != nil {
		rest := max(0, *snapshot.StorageUsedBytes-snapshot.KnownMembersUsedBytes)
		snapshot.SharedOrUnattributedBytes = &rest
		snapshot.SharedOrOtherUsedBytes = &rest
	}
	snapshot.MembersAccountedBytes = snapshot.KnownMembersUsedBytes
	return snapshot
}

func familyDisplayNameKey(name string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, name))
}

func familyGroupKey(snapshot domain.FamilySnapshot, login string) string {
	if !snapshot.Member && !snapshot.Organizer {
		return ""
	}
	organizer := ""
	if snapshot.Organizer {
		organizer = login
	}
	for _, m := range snapshot.Members {
		if m.Organizer && m.AppleID != "" {
			organizer = m.AppleID
			break
		}
	}
	if organizer == "" {
		return snapshot.FamilyGroupKey
	}
	sum := sha256.Sum256([]byte(domain.NormalizeEmail(organizer)))
	return hex.EncodeToString(sum[:])
}

func (s *Service) familyResponse(ctx context.Context, snapshot domain.FamilySnapshot, login string) domain.FamilySnapshot {
	snapshot = s.enrichFamilyMembers(ctx, snapshot)
	snapshot.FamilyGroupKey = familyGroupKey(snapshot, login)
	allowed, _ := ctx.Value(familyIdentityVisibilityKey{}).(func(int64) bool)
	return familySnapshotForViewer(snapshot, allowed)
}

func (s *Service) plusFamilyResponse(ctx context.Context, result *PlusOverview, account domain.Account) error {
	family, err := s.repo.GetFamilySnapshot(ctx, account.ID)
	if readinessMissing(err) {
		result.FamilySnapshot = nil
		return nil
	}
	if err != nil {
		return err
	}
	if s.now().Sub(family.CheckedAt) >= 15*time.Minute {
		result.FamilySnapshot = nil
		return nil
	}
	loginEmail := domain.NormalizeEmail(accountAppleLoginID(account))
	if !family.Organizer && family.StorageSource == "personal_free" {
		// Keep cross-account hydrated shared family pool usage on family.StorageUsedBytes/StorageTotalBytes,
		// and only update the personal_free member's own usage from result.Storage.
		family.StorageTotalBytes = max(family.StorageTotalBytes, family.StorageBytes)
		hasFreshStorage := result.Storage.Available && result.Storage.TotalBytes <= 1<<63-1 && result.Storage.UsedBytes <= 1<<63-1
		isPersonalQuota := hasFreshStorage && ((result.Storage.TotalBytes > 0 && result.Storage.TotalBytes <= 5<<30) ||
			(family.StorageTotalBytes > 5<<30 && result.Storage.TotalBytes > 0 && int64(result.Storage.TotalBytes) < family.StorageTotalBytes))
		for i := range family.Members {
			if family.Members[i].Self || (loginEmail != "" && domain.NormalizeEmail(family.Members[i].AppleID) == loginEmail) {
				if !result.Storage.Available {
					family.Members[i].StorageUsedBytes = nil
				} else if isPersonalQuota {
					used := int64(result.Storage.UsedBytes)
					family.Members[i].StorageUsedBytes = &used
				}
				break
			}
		}
	} else if result.Storage.Available && result.Storage.TotalBytes <= 1<<63-1 && result.Storage.UsedBytes <= 1<<63-1 {
		used := int64(result.Storage.UsedBytes)
		family.StorageTotalBytes = max(family.StorageTotalBytes, family.StorageBytes)
		domain.ApplyFamilyStorageUsage(&family, int64(result.Storage.TotalBytes), &used, result.Storage.MemberUsage)
	}
	family = s.familyResponse(ctx, family, accountAppleLoginID(account))
	result.FamilySnapshot = &family
	return nil
}

func (s *Service) enrichFamilyMembers(ctx context.Context, snapshot domain.FamilySnapshot) domain.FamilySnapshot {
	snapshot.Members = domain.NormalizeFamilyMembers(snapshot.Members)
	// Persisted associations may outlive a deleted or reassigned account.
	for i := range snapshot.Members {
		snapshot.Members[i].LocalAccountID, snapshot.Members[i].LocalRole = 0, ""
	}
	if repo, ok := s.repo.(interface {
		ResolveFamilyMembers(context.Context, []domain.FamilyMember) ([]domain.FamilyMember, error)
	}); ok {
		if members, err := repo.ResolveFamilyMembers(ctx, snapshot.Members); err == nil {
			snapshot.Members = members
		}
	}
	return snapshot
}

func (s *Service) invalidateFamilyRelatedState(ctx context.Context, snapshot domain.FamilySnapshot, accountIDs ...int64) error {
	if repo, ok := s.repo.(interface {
		InvalidateFamilyRelatedState(context.Context, ...int64) error
	}); ok {
		accountIDs = append(accountIDs, snapshot.AccountID)
		for _, member := range snapshot.Members {
			accountIDs = append(accountIDs, member.LocalAccountID)
		}
		return repo.InvalidateFamilyRelatedState(ctx, accountIDs...)
	}
	return nil
}
