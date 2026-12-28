package applefamily

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

type CapabilityItem struct {
	Key      string `json:"key"`
	State    string `json:"state"`
	Allowed  bool   `json:"allowed"`
	Label    string `json:"label"`
	LabelEN  string `json:"label_en"`
	Status   string `json:"status"`
	StatusEN string `json:"status_en"`
	Reason   string `json:"reason,omitempty"`
	ReasonEN string `json:"reason_en,omitempty"`
}

type FamilyCapabilities struct {
	SavedRole                string           `json:"saved_role"`
	AppleRole                string           `json:"apple_role"`
	RoleMismatch             bool             `json:"role_mismatch"`
	RoleNotice               string           `json:"role_notice,omitempty"`
	RoleNoticeEN             string           `json:"role_notice_en,omitempty"`
	MemberCount              int              `json:"member_count"`
	MemberLimit              int              `json:"member_limit"`
	FamilyFull               bool             `json:"family_full"`
	OrganizerFamilyCount     int              `json:"organizer_family_count"`
	OpenOrganizerFamilyCount int              `json:"open_organizer_family_count"`
	AllOrganizerFamiliesFull bool             `json:"all_organizer_families_full"`
	CanJoinOrganizerFamily   bool             `json:"can_join_organizer_family"`
	JoinBlockedReason        string           `json:"join_blocked_reason,omitempty"`
	JoinBlockedReasonEN      string           `json:"join_blocked_reason_en,omitempty"`
	CanPurchasePlus          bool             `json:"can_purchase_plus"`
	CanManageFamily          bool             `json:"can_manage_family"`
	CanLeaveFamily           bool             `json:"can_leave_family"`
	StorageMode              string           `json:"storage_mode"`
	Items                    []CapabilityItem `json:"items"`
}

type organizerCapacitySummary struct {
	Known              bool
	OrganizerCount     int
	OpenOrganizerCount int
	FullOrganizerCount int
	AllFull            bool
}

func (s *Service) organizerCapacitySummary(ctx context.Context) (organizerCapacitySummary, error) {
	const batch = 200
	var summary organizerCapacitySummary
	summary.Known = true
	for offset := 0; ; offset += batch {
		rows, total, err := s.repo.ListFamilyOverview(ctx, "", "organizer", batch, offset)
		if err != nil {
			return organizerCapacitySummary{}, err
		}
		for _, row := range rows {
			if !row.Enabled || row.Snapshot == nil || !row.Snapshot.Organizer {
				continue
			}
			summary.OrganizerCount++
			count := max(row.Snapshot.MembersCount, len(row.Snapshot.Members))
			if count <= 0 {
				count = 1
			}
			if count >= 6 {
				summary.FullOrganizerCount++
			} else {
				summary.OpenOrganizerCount++
			}
		}
		if len(rows) == 0 || offset+len(rows) >= total {
			break
		}
	}
	summary.AllFull = summary.OrganizerCount > 0 && summary.OpenOrganizerCount == 0
	return summary, nil
}

func savedFamilyRole(role string) string {
	if domain.NormalizeAccountRole(role) == domain.AccountRoleMember {
		return domain.AccountRoleMember
	}
	return domain.AccountRolePrimary
}

func capability(key, label, en string) CapabilityItem {
	return CapabilityItem{Key: key, Label: label, LabelEN: en, State: "available", Allowed: true, Status: "可使用", StatusEN: "Available"}
}

func (item *CapabilityItem) stop(state, status, en, reason, reasonEN string) {
	item.State, item.Allowed, item.Status, item.StatusEN = state, false, status, en
	item.Reason, item.ReasonEN = reason, reasonEN
}

func calculateFamilyCapabilitiesWithCapacity(account domain.Account, native string, family *domain.FamilySnapshot, plus PlusOverview, capacity organizerCapacitySummary) *FamilyCapabilities {
	c := &FamilyCapabilities{
		SavedRole:                savedFamilyRole(account.AccountRole),
		AppleRole:                "unknown",
		MemberLimit:              6,
		StorageMode:              "unknown",
		OrganizerFamilyCount:     capacity.OrganizerCount,
		OpenOrganizerFamilyCount: capacity.OpenOrganizerCount,
		AllOrganizerFamiliesFull: capacity.AllFull,
	}
	if family != nil {
		c.MemberCount = max(family.MembersCount, len(family.Members))
		switch {
		case family.Organizer:
			c.AppleRole = "organizer"
		case family.Member:
			c.AppleRole = "member"
		default:
			c.AppleRole = "standalone"
		}
	}
	c.FamilyFull = c.MemberCount >= c.MemberLimit
	selfChild := false
	if family != nil {
		for _, m := range family.Members {
			if m.Self && m.Child {
				selfChild = true
				break
			}
		}
	}
	c.CanLeaveFamily = c.AppleRole == "member" && family != nil && family.Member && !family.Organizer && !selfChild
	c.RoleMismatch = c.SavedRole == "primary" && c.AppleRole == "member" || c.SavedRole == "member" && c.AppleRole == "organizer"
	if c.RoleMismatch {
		c.RoleNotice = "保存角色与 Apple 家庭角色不同，操作仍受 Apple 实际家庭身份限制"
		c.RoleNoticeEN = "The saved role differs from the Apple family role; actions remain subject to the actual Apple family identity"
	}
	if c.AppleRole == "standalone" {
		switch {
		case capacity.AllFull:
			c.CanJoinOrganizerFamily = false
			c.JoinBlockedReason = "现有主号家庭组均已满员（6/6），需先在主号移出成员腾出名额后再入组"
			c.JoinBlockedReasonEN = "All existing primary family groups are full (6/6); remove a member on a primary account first"
		case family != nil && family.EligibilityKnown && !family.Eligible:
			c.CanJoinOrganizerFamily = false
			c.JoinBlockedReason = "Apple 当前报告该账号暂不符合入组资格"
			c.JoinBlockedReasonEN = "Apple currently reports this account as ineligible to join a family"
		case capacity.Known && capacity.OrganizerCount == 0:
			c.CanJoinOrganizerFamily = false
			c.JoinBlockedReason = "当前尚无已建组的主号家庭组，请先在主号创建家庭组"
			c.JoinBlockedReasonEN = "No primary family group exists yet; create a family on a primary account first"
		case !account.Enabled:
			c.CanJoinOrganizerFamily = false
			c.JoinBlockedReason = "账号已停用，请先启用账号"
			c.JoinBlockedReasonEN = "Account is disabled; enable the account first"
		case native != "authenticated":
			c.CanJoinOrganizerFamily = false
			c.JoinBlockedReason = "请先完成原生设备登录"
			c.JoinBlockedReasonEN = "Complete Apple native sign-in first"
		default:
			c.CanJoinOrganizerFamily = true
		}
	}
	shared := family != nil && family.Member && !family.Organizer && family.StorageParticipating && family.StorageEnabled
	paid := plus.Subscription.Present || plus.Subscription.IsBundle || plus.Storage.PaidBytes >= applenative.Bytes50GB ||
		(!shared && plus.Storage.Available && plus.Storage.TotalBytes >= applenative.Bytes50GB)
	if family != nil && family.Organizer && (family.StorageBytes >= int64(applenative.Bytes50GB) || family.StorageEnabled || family.StorageSharedService) {
		paid = true
	}
	switch {
	case shared:
		c.StorageMode = "family_shared"
	case paid:
		c.StorageMode = "personal_paid"
	case plus.Storage.Available && plus.Storage.TotalBytes > 0 && plus.Storage.TotalBytes <= 5<<30:
		c.StorageMode = "personal_free"
	case family != nil && !family.Organizer && !family.StorageParticipating && (family.StorageKnown || family.StorageSource == "personal_free"):
		c.StorageMode = "personal_free"
	}
	if c.SavedRole == "member" {
		free := capability("use_free_storage", "使用个人免费 5 GB", "Use Personal Free 5 GB")
		join := capability("use_family_shared_storage", "使用家庭组共享订阅", "Use Family Shared Subscription")
		switch {
		case c.AppleRole == "organizer":
			free.stop("blocked", "当前是家庭组织者", "Currently the family organizer", "请先处理 Apple 家庭组织者身份", "Resolve the Apple family organizer role first")
			join.stop("blocked", free.Status, free.StatusEN, free.Reason, free.ReasonEN)
		case shared:
			free.Status, free.StatusEN = "可切回个人免费", "Ready to Switch"
			free.Reason = "调用 Apple 家庭接口退出共享方案，切回账号自带的 5 GB 个人免费空间"
			free.ReasonEN = "Calls Apple's family storage API to leave the shared plan and switch back to personal 5 GB free storage"
			join.stop("active", "当前生效（共用 50 GB）", "Currently active (shared 50 GB)", "", "")
		default:
			if c.StorageMode == "personal_free" {
				free.stop("active", "当前生效", "Currently active", "", "")
			} else {
				free.stop("disabled", "个人免费状态待确认", "Personal free storage is unconfirmed", "请先读取当前个人存储状态", "Read the current personal storage status first")
			}
			switch c.AppleRole {
			case "standalone":
				if capacity.AllFull {
					join.stop("blocked", "未入组（家庭组已满 6/6）", "Not in a family (full 6/6)", "该子号尚未加入家庭组，且现有主号家庭组均已满员（6/6），需先在主号移出成员腾位后再入组切换共享订阅", "This member account is not in a family, and all existing primary family groups are full (6/6). Remove a member first to free a slot")
				} else {
					join.stop("disabled", "未加入家庭组", "Not in a family", "该子号尚未加入家庭组，入组后方可切换使用家庭共享订阅", "This member account must join a family before using its shared subscription")
				}
			case "member":
				if !family.StorageAvailable {
					join.stop("disabled", "家庭共享尚未可用", "Family storage is not available", "请由家庭组织者开启存储共享", "Ask the family organizer to enable storage sharing")
				} else {
					join.Status, join.StatusEN = "可切换启用", "Ready to Switch"
				}
			default:
				join.stop("disabled", "家庭状态待确认", "Family status is unconfirmed", "请先读取 Apple 家庭状态", "Read the Apple family status first")
			}
		}
		c.Items = []CapabilityItem{free, join}
	} else {
		isPrimaryRole := c.AppleRole == "organizer" || c.AppleRole == "standalone"
		c.CanPurchasePlus, c.CanManageFamily = isPrimaryRole, isPrimaryRole
		purchase := capability("subscribe_50gb", "开通 iCloud+ 50 GB", "Subscribe to iCloud+ 50 GB")
		create := capability("create_family", "创建家庭组", "Create Family")
		share := capability("share_storage", "开启家庭存储共享", "Enable Family Storage Sharing")
		add := capability("add_member", "添加家庭成员", "Add Family Member")
		if paid {
			purchase.stop("completed", "已开通", "Already subscribed", "", "")
		} else if c.AppleRole == "member" {
			purchase.stop("blocked", "当前是家庭成员", "Currently a family member", "请先处理现有 Apple 家庭成员身份", "Resolve the existing Apple family membership first")
		} else if !isPrimaryRole {
			purchase.stop("disabled", "家庭状态待确认", "Family status is unconfirmed", "请先读取 Apple 家庭状态", "Read the Apple family status first")
		} else if plus.StoreSession.Status != "authenticated" {
			purchase.stop("disabled", "请先连接商店", "Connect the Store first", "连接商店并读取当前订阅与报价后开通", "Connect the Store and read the current subscription and price first")
		}
		switch c.AppleRole {
		case "organizer":
			create.stop("completed", "已建组", "Family created", "", "")
		case "member":
			create.stop("blocked", "已加入其他组织者的家庭", "Already in another organizer's family", "普通家庭成员需先处理现有家庭身份，再创建家庭组", "A family member must resolve the existing membership before creating a family")
		case "standalone":
			if family.EligibilityKnown && !family.Eligible {
				create.stop("disabled", "暂不符合建组资格", "Not eligible to create a family", "Apple 当前未授予建组资格", "Apple currently reports this account as ineligible")
			}
		default:
			create.stop("disabled", "家庭状态待确认", "Family status is unconfirmed", "请先读取 Apple 家庭状态", "Read the Apple family status first")
		}
		switch {
		case c.AppleRole == "organizer" && family.StorageParticipating && family.StorageEnabled:
			share.stop("completed", "已开启共享", "Sharing enabled", "", "")
		case c.AppleRole == "member":
			share.stop("blocked", "仅组织者可开启共享", "Only the organizer can enable sharing", "当前 Apple 身份是普通家庭成员", "The current Apple identity is a regular family member")
		case !paid:
			if c.AppleRole == "organizer" && !plus.Storage.Available && !plus.Subscription.Checked {
				share.stop("disabled", "套餐状态待同步", "iCloud+ status pending sync", "请先刷新套餐与存储同步已开通的 50 GB 状态；如尚未开通，请先开通 50 GB", "Refresh iCloud+ storage status to sync your 50 GB plan, or subscribe to 50 GB first")
			} else {
				share.stop("disabled", "请先开通 50 GB", "Subscribe to 50 GB first", "开通 iCloud+ 50 GB 后可开启家庭存储共享", "Subscribe to iCloud+ 50 GB before enabling family storage sharing")
			}
		}
		switch {
		case c.AppleRole == "organizer" && c.FamilyFull:
			add.stop("blocked", fmt.Sprintf("成员已满 %d/6", c.MemberCount), "Family is full (6/6)", "Apple 家庭组上限 6 人，当前已满员，需先移出成员腾出名额", "Apple families allow up to 6 people; remove a member to make room first")
		case c.AppleRole != "organizer":
			add.stop("disabled", "请先创建家庭组", "Create a family first", "只有 Apple 家庭组织者可以添加成员", "Only the Apple family organizer can add members")
		}
		c.Items = []CapabilityItem{purchase, create, share, add}
	}
	for i := range c.Items {
		item := &c.Items[i]
		if !item.Allowed {
			continue
		}
		if !account.Enabled {
			item.stop("disabled", "账号已停用", "Account disabled", "请先启用账号", "Enable the account first")
		} else if native != "authenticated" {
			item.stop("disabled", "请先完成原生登录", "Native sign-in required", "此操作需要已认证的 Apple 原生会话", "This action requires an authenticated Apple native session")
		}
	}
	return c
}

// Read only identity-bound compact storage data, never credentials or a network endpoint.
func (s *Service) savedCapabilityPlus(ctx context.Context, account domain.Account) (PlusOverview, error) {
	var result PlusOverview
	commerce, err := s.repo.GetAppleStoreSession(ctx, account.ID)
	if err != nil && !readinessMissing(err) {
		return result, err
	}
	if strings.EqualFold(commerce.AppleID, accountAppleLoginID(account)) {
		result.StoreSession = storeSessionDTO(commerce)
	}
	if repo, ok := s.repo.(plusSnapshotRepository); ok {
		row, err := repo.GetApplePlusSnapshot(ctx, account.ID)
		if err != nil && !readinessMissing(err) {
			return result, err
		}
		if err == nil && strings.EqualFold(row.AppleID, accountAppleLoginID(account)) && row.ProxyRevision == proxyRevision(account) && len(row.JSON) < 4096 {
			native, nativeErr := s.repo.GetNativeSession(ctx, account.ID)
			if nativeErr != nil && !readinessMissing(nativeErr) {
				return result, nativeErr
			}
			if row.NativeVersion == plusVersion(native.SessionCiphertext, native.Status) {
				var compact compactPlusSnapshot
				if json.Unmarshal([]byte(row.JSON), &compact) == nil {
					result.Storage, result.Plans = compact.Storage, compact.Plans
					if row.StoreVersion != "" && row.StoreVersion == plusVersion(commerce.Ciphertext, commerce.Status) {
						result.Subscription = compact.Subscription
					}
				}
			}
		}
	}
	return result, nil
}

func (s *Service) applyPlusCapabilities(ctx context.Context, id int64, result *PlusOverview) error {
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	result.AccountRole = savedFamilyRole(account.AccountRole)
	family := result.FamilySnapshot
	if family == nil {
		stored, readErr := s.repo.GetFamilySnapshot(ctx, id)
		if readErr != nil && !readinessMissing(readErr) {
			return readErr
		}
		if readErr == nil {
			family = &stored
		}
	}
	native := "login_required"
	if result.NativeAuthenticated {
		native = "authenticated"
	}
	capacity, err := s.organizerCapacitySummary(ctx)
	if err != nil {
		return err
	}
	result.Capabilities = calculateFamilyCapabilitiesWithCapacity(account, native, family, *result, capacity)
	if result.EffectiveTier == "unknown" && family != nil && family.Organizer && result.Capabilities.StorageMode == "personal_paid" {
		// Retain saved entitlement evidence without presenting stale family usage as fresh.
		result.EffectiveTier, result.EffectiveSource = "plus_50gb", "quota_entitlement"
		if max(family.StorageBytes, family.StorageTotalBytes) > int64(applenative.Bytes50GB) {
			result.EffectiveTier = "plus_higher"
		}
	}
	result.updateAvailableActions()
	return nil
}
