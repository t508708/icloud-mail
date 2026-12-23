import { tt } from "../../i18n/index.js";

export const FAMILY_MEMBER_LIMIT = 6;
const BYTES_50GB = 50 * 1024 ** 3;

export function normalizeSavedRole(role) {
  return String(role || "").trim().toLowerCase() === "member" ? "member" : "primary";
}

export function normalizeCapabilityItem(raw = {}) {
  const src = raw && typeof raw === "object" ? raw : {};
  return {
    key: String(src.key ?? src.Key ?? "").trim(),
    state: String(src.state ?? src.State ?? "disabled").trim(),
    allowed: Boolean(src.allowed ?? src.Allowed),
    label: String(src.label ?? src.Label ?? "").trim(),
    labelEn: String(src.label_en ?? src.labelEn ?? src.LabelEN ?? "").trim(),
    status: String(src.status ?? src.Status ?? "").trim(),
    statusEn: String(src.status_en ?? src.statusEn ?? src.StatusEN ?? "").trim(),
    reason: String(src.reason ?? src.Reason ?? "").trim(),
    reasonEn: String(src.reason_en ?? src.reasonEn ?? src.ReasonEN ?? "").trim(),
  };
}

export function normalizeFamilyCapabilities(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const itemsRaw = Array.isArray(raw.items ?? raw.Items) ? (raw.items ?? raw.Items) : [];
  const memberLimit = Number(raw.member_limit ?? raw.memberLimit ?? raw.MemberLimit) || FAMILY_MEMBER_LIMIT;
  const memberCount = Math.max(0, Number(raw.member_count ?? raw.memberCount ?? raw.MemberCount) || 0);
  const organizerFamilyCount = Math.max(0, Number(raw.organizer_family_count ?? raw.organizerFamilyCount ?? raw.OrganizerFamilyCount) || 0);
  const openOrganizerFamilyCount = Math.max(0, Number(raw.open_organizer_family_count ?? raw.openOrganizerFamilyCount ?? raw.OpenOrganizerFamilyCount) || 0);
  const allOrganizerFamiliesFull = Boolean(
    raw.all_organizer_families_full ??
      raw.allOrganizerFamiliesFull ??
      raw.AllOrganizerFamiliesFull ??
      (organizerFamilyCount > 0 && openOrganizerFamilyCount === 0),
  );
  const savedRole = normalizeSavedRole(raw.saved_role ?? raw.savedRole ?? raw.SavedRole);
  const rawCanJoin = raw.can_join_organizer_family ?? raw.canJoinOrganizerFamily ?? raw.CanJoinOrganizerFamily;
  return {
    savedRole,
    appleRole: String(raw.apple_role ?? raw.appleRole ?? raw.AppleRole ?? "unknown").trim() || "unknown",
    roleMismatch: Boolean(raw.role_mismatch ?? raw.roleMismatch ?? raw.RoleMismatch),
    roleNotice: String(raw.role_notice ?? raw.roleNotice ?? raw.RoleNotice ?? "").trim(),
    roleNoticeEn: String(raw.role_notice_en ?? raw.roleNoticeEn ?? raw.RoleNoticeEN ?? "").trim(),
    memberCount,
    memberLimit,
    familyFull: Boolean(raw.family_full ?? raw.familyFull ?? raw.FamilyFull ?? (memberCount >= memberLimit)),
    organizerFamilyCount,
    openOrganizerFamilyCount,
    allOrganizerFamiliesFull,
    canJoinOrganizerFamily: rawCanJoin === undefined ? !allOrganizerFamiliesFull : Boolean(rawCanJoin),
    joinBlockedReason: String(raw.join_blocked_reason ?? raw.joinBlockedReason ?? raw.JoinBlockedReason ?? "").trim(),
    joinBlockedReasonEn: String(raw.join_blocked_reason_en ?? raw.joinBlockedReasonEn ?? raw.JoinBlockedReasonEN ?? "").trim(),
    canPurchasePlus: Boolean(raw.can_purchase_plus ?? raw.canPurchasePlus ?? raw.CanPurchasePlus ?? (savedRole === "primary")),
    canManageFamily: Boolean(raw.can_manage_family ?? raw.canManageFamily ?? raw.CanManageFamily ?? (savedRole === "primary")),
    storageMode: String(raw.storage_mode ?? raw.storageMode ?? raw.StorageMode ?? "unknown").trim() || "unknown",
    items: itemsRaw.map(normalizeCapabilityItem).filter((item) => item.key),
  };
}

export function pickCapabilityText(zh, en) {
  return tt(zh || en || "", en || zh || "");
}

export function capabilityTagType(state) {
  if (state === "completed" || state === "active") return "success";
  if (state === "available") return "primary";
  if (state === "blocked") return "warning";
  return "info";
}

function resolveAppleRole(snapshot) {
  if (!snapshot) return "unknown";
  if (snapshot.member && snapshot.organizer) return "organizer";
  if (snapshot.member) return "member";
  return "standalone";
}

function resolveMemberCount(snapshot) {
  if (!snapshot?.member) return 0;
  const direct = Number(snapshot.membersCount) || 0;
  const listLen = Array.isArray(snapshot.members) ? snapshot.members.length : 0;
  return Math.max(direct, listLen, 1);
}

function resolvePrimaryPaidStatus({ snapshot, overview }) {
  const paidBytes = Number(overview?.storage?.paidBytes) || 0;
  const totalBytes = Number(overview?.storage?.totalBytes) || 0;
  const snapBytes = Number(snapshot?.storageBytes) || 0;
  if (overview?.subscription?.present) {
    return { paid: true, higher: overview?.effectiveTier === "plus_higher" };
  }
  if (overview?.effectiveTier === "plus_higher") return { paid: true, higher: true };
  if (overview?.effectiveTier === "plus_50gb") return { paid: true, higher: false };
  if (paidBytes >= BYTES_50GB) return { paid: true, higher: paidBytes > BYTES_50GB };
  if (totalBytes >= BYTES_50GB && overview?.effectiveSource !== "family_shared") {
    return { paid: true, higher: totalBytes > BYTES_50GB };
  }
  if (snapshot?.organizer && (snapshot?.storageSharedService || snapshot?.storageEnabled || snapBytes >= BYTES_50GB)) {
    return { paid: true, higher: snapBytes > BYTES_50GB };
  }
  return { paid: false, higher: false };
}

function buildFallbackCapabilities({
  accountRole = "primary",
  snapshot = null,
  overview = null,
  nativeAuthenticated = false,
} = {}) {
  const savedRole = normalizeSavedRole(accountRole);
  const appleRole = resolveAppleRole(snapshot);
  const memberCount = resolveMemberCount(snapshot);
  const familyFull = appleRole === "organizer" && memberCount >= FAMILY_MEMBER_LIMIT;

  if (savedRole === "member") {
    const roleMismatch = appleRole === "organizer";
    const isJoined = appleRole === "member";
    const sharingActive = Boolean(isJoined && snapshot?.storageParticipating && snapshot?.storageEnabled);
    const sharingAvailable = Boolean(isJoined && snapshot?.storageAvailable);
    const storageMode = roleMismatch
      ? (snapshot?.storageEnabled ? "family_shared" : "personal_free")
      : (sharingActive ? "family_shared" : (snapshot || overview?.storage?.available ? "personal_free" : "unknown"));

    const freeItem = roleMismatch
      ? {
          key: "use_free_storage",
          state: "blocked",
          allowed: false,
          label: tt("使用个人免费 5 GB", "Use Personal Free 5 GB"),
          labelEn: "Use Personal Free 5 GB",
          status: tt("角色不符（Apple 为组织者）", "Role Mismatch (Organizer)"),
          statusEn: "Role Mismatch (Organizer)",
          reason: tt("Apple 端为组织者，请先改为主号角色。", "This account is an Organizer on Apple. Switch role to Primary first."),
          reasonEn: "This account is an Organizer on Apple. Switch role to Primary first.",
        }
      : sharingActive
        ? {
            key: "use_free_storage",
            state: nativeAuthenticated ? "available" : "disabled",
            allowed: Boolean(nativeAuthenticated),
            label: tt("使用个人免费 5 GB", "Use Personal Free 5 GB"),
            labelEn: "Use Personal Free 5 GB",
            status: nativeAuthenticated ? tt("可切回免费", "Can Switch") : tt("需登录设备", "Device Login Needed"),
            statusEn: nativeAuthenticated ? "Can Switch" : "Device Login Needed",
            reason: nativeAuthenticated
              ? tt("退出家庭共享，切回个人 5 GB 免费空间。", "Leave shared storage and switch back to personal 5 GB.")
              : tt("请先登录设备后再切换。", "Sign in on a trusted device first."),
            reasonEn: nativeAuthenticated
              ? "Leave shared storage and switch back to personal 5 GB."
              : "Sign in on a trusted device first.",
          }
        : {
            key: "use_free_storage",
            state: "active",
            allowed: false,
            label: tt("使用个人免费 5 GB", "Use Personal Free 5 GB"),
            labelEn: "Use Personal Free 5 GB",
            status: tt("使用中", "Active"),
            statusEn: "Active",
            reason: "",
            reasonEn: "",
          };

    let familyItem;
    if (roleMismatch) {
      familyItem = {
        key: "use_family_shared_storage",
        state: "blocked",
        allowed: false,
        label: tt("使用家庭共享空间", "Use Family Storage"),
        labelEn: "Use Family Storage",
        status: tt("角色不符（Apple 为组织者）", "Role Mismatch (Organizer)"),
        statusEn: "Role Mismatch (Organizer)",
        reason: tt("Apple 端为组织者，请先改为主号。", "This account is an Organizer on Apple. Switch role to Primary first."),
        reasonEn: "This account is an Organizer on Apple. Switch role to Primary first.",
      };
    } else if (sharingActive) {
      familyItem = {
        key: "use_family_shared_storage",
        state: "active",
        allowed: false,
        label: tt("使用家庭共享空间", "Use Family Storage"),
        labelEn: "Use Family Storage",
        status: tt("使用中（共享 50 GB）", "Active (50 GB)"),
        statusEn: "Active (50 GB)",
        reason: "",
        reasonEn: "",
      };
    } else if (!isJoined) {
      familyItem = {
        key: "use_family_shared_storage",
        state: "disabled",
        allowed: false,
        label: tt("使用家庭共享空间", "Use Family Storage"),
        labelEn: "Use Family Storage",
        status: tt("未入组", "Not Joined"),
        statusEn: "Not Joined",
        reason: tt("先加入家庭组，才能使用共享空间。", "Join a family group first to use shared storage."),
        reasonEn: "Join a family group first to use shared storage.",
      };
    } else if (!sharingAvailable) {
      familyItem = {
        key: "use_family_shared_storage",
        state: "disabled",
        allowed: false,
        label: tt("使用家庭共享空间", "Use Family Storage"),
        labelEn: "Use Family Storage",
        status: tt("主号未开启共享", "Sharing Off"),
        statusEn: "Sharing Off",
        reason: tt("主号还没开启共享，请先在主号开启。", "Organizer hasn't enabled storage sharing yet."),
        reasonEn: "Organizer hasn't enabled storage sharing yet.",
      };
    } else {
      familyItem = {
        key: "use_family_shared_storage",
        state: nativeAuthenticated ? "available" : "disabled",
        allowed: Boolean(nativeAuthenticated),
        label: tt("使用家庭共享空间", "Use Family Storage"),
        labelEn: "Use Family Storage",
        status: nativeAuthenticated ? tt("可开启", "Available") : tt("需登录设备", "Device Login Needed"),
        statusEn: nativeAuthenticated ? "Available" : "Device Login Needed",
        reason: nativeAuthenticated ? "" : tt("请先登录设备后再切换。", "Sign in on a trusted device first."),
        reasonEn: nativeAuthenticated ? "" : "Sign in on a trusted device first.",
      };
    }

    return {
      savedRole: "member",
      appleRole,
      roleMismatch,
      roleNotice: roleMismatch
        ? tt("当前标为子号，但 Apple 端是组织者，请先改角色。", "Saved as Member, but Apple shows Organizer. Update role first.")
        : "",
      roleNoticeEn: roleMismatch
        ? "Saved as Member, but Apple shows Organizer. Update role first."
        : "",
      memberCount,
      memberLimit: FAMILY_MEMBER_LIMIT,
      familyFull,
      organizerFamilyCount: 0,
      openOrganizerFamilyCount: 0,
      allOrganizerFamiliesFull: false,
      canJoinOrganizerFamily: appleRole === "standalone" && Boolean(nativeAuthenticated) && !(snapshot?.eligibilityKnown && !snapshot?.eligible),
      joinBlockedReason: "",
      joinBlockedReasonEn: "",
      canPurchasePlus: false,
      canManageFamily: false,
      storageMode,
      items: [freeItem, familyItem],
    };
  }

  // savedRole === "primary"
  const roleMismatch = appleRole === "member";
  const { paid, higher } = resolvePrimaryPaidStatus({ snapshot, overview });
  const isOrg = appleRole === "organizer";
  const isShared = Boolean(isOrg && snapshot?.storageParticipating && snapshot?.storageEnabled);
  const storageMode = isShared
    ? "family_shared"
    : paid
      ? "personal_paid"
      : (snapshot || overview?.storage?.available ? "personal_free" : "unknown");

  const subscribeItem = roleMismatch
    ? {
        key: "subscribe_50gb",
        state: "blocked",
        allowed: false,
        label: tt("开通 iCloud+ 50 GB", "Get iCloud+ 50 GB"),
        labelEn: "Get iCloud+ 50 GB",
        status: tt("已在他人家庭中", "In Another Family"),
        statusEn: "In Another Family",
        reason: tt("Apple 端是其他家庭成员，无法作为主号开通。", "Already in another Apple family; cannot subscribe as Primary."),
        reasonEn: "Already in another Apple family; cannot subscribe as Primary.",
      }
    : paid
      ? {
          key: "subscribe_50gb",
          state: "completed",
          allowed: false,
          label: tt("开通 iCloud+ 50 GB", "Get iCloud+ 50 GB"),
          labelEn: "Get iCloud+ 50 GB",
          status: higher ? tt("已开通更高套餐", "Higher Plan Active") : tt("已开通 50 GB", "50 GB Active"),
          statusEn: higher ? "Higher Plan Active" : "50 GB Active",
          reason: "",
          reasonEn: "",
        }
      : {
          key: "subscribe_50gb",
          state: nativeAuthenticated ? "available" : "disabled",
          allowed: Boolean(nativeAuthenticated),
          label: tt("开通 iCloud+ 50 GB", "Get iCloud+ 50 GB"),
          labelEn: "Get iCloud+ 50 GB",
          status: nativeAuthenticated ? tt("可开通", "Available") : tt("需登录设备", "Device Login Needed"),
          statusEn: nativeAuthenticated ? "Available" : "Device Login Needed",
          reason: nativeAuthenticated
            ? tt("前往 iCloud+ 页签开通 50 GB。", "Open the iCloud+ tab to subscribe to 50 GB.")
            : tt("请先登录设备，再开通 50 GB。", "Sign in on a trusted device first."),
          reasonEn: nativeAuthenticated
            ? "Open the iCloud+ tab to subscribe to 50 GB."
            : "Sign in on a trusted device first.",
        };

  let createItem;
  if (isOrg) {
    createItem = {
      key: "create_family",
      state: "completed",
      allowed: false,
      label: tt("创建家庭组", "Create Family"),
      labelEn: "Create Family",
      status: tt("已创建", "Created"),
      statusEn: "Created",
      reason: "",
      reasonEn: "",
    };
  } else if (roleMismatch) {
    createItem = {
      key: "create_family",
      state: "blocked",
      allowed: false,
      label: tt("创建家庭组", "Create Family"),
      labelEn: "Create Family",
      status: tt("已在他人家庭中", "In Another Family"),
      statusEn: "In Another Family",
      reason: tt("请先退出原家庭，再作为主号建组。", "Leave the current family before creating one."),
      reasonEn: "Leave the current family before creating one.",
    };
  } else if (snapshot?.eligibilityKnown && !snapshot?.eligible) {
    createItem = {
      key: "create_family",
      state: "disabled",
      allowed: false,
      label: tt("创建家庭组", "Create Family"),
      labelEn: "Create Family",
      status: tt("暂不可建组", "Ineligible"),
      statusEn: "Ineligible",
      reason: tt("Apple 暂不允许此账号建组。", "Apple reports this account cannot create a family right now."),
      reasonEn: "Apple reports this account cannot create a family right now.",
    };
  } else {
    createItem = {
      key: "create_family",
      state: nativeAuthenticated && snapshot ? "available" : "disabled",
      allowed: Boolean(nativeAuthenticated && snapshot),
      label: tt("创建家庭组", "Create Family"),
      labelEn: "Create Family",
      status: nativeAuthenticated && snapshot ? tt("可创建", "Available") : tt("需刷新状态", "Refresh Needed"),
      statusEn: nativeAuthenticated && snapshot ? "Available" : "Refresh Needed",
      reason: nativeAuthenticated && snapshot ? "" : tt("请先登录设备并刷新状态。", "Sign in on a trusted device and refresh status."),
      reasonEn: nativeAuthenticated && snapshot ? "" : "Sign in on a trusted device and refresh status.",
    };
  }

  let shareItem;
  if (isShared) {
    shareItem = {
      key: "share_storage",
      state: "completed",
      allowed: false,
      label: tt("共享家庭空间", "Share Family Storage"),
      labelEn: "Share Family Storage",
      status: tt("已开启", "Sharing On"),
      statusEn: "Sharing On",
      reason: "",
      reasonEn: "",
    };
  } else if (roleMismatch) {
    shareItem = {
      key: "share_storage",
      state: "blocked",
      allowed: false,
      label: tt("共享家庭空间", "Share Family Storage"),
      labelEn: "Share Family Storage",
      status: tt("非组织者", "Not Organizer"),
      statusEn: "Not Organizer",
      reason: tt("非家庭组织者，无法开启共享。", "Only a Family Organizer can enable sharing."),
      reasonEn: "Only a Family Organizer can enable sharing.",
    };
  } else if (!paid) {
    shareItem = {
      key: "share_storage",
      state: "disabled",
      allowed: false,
      label: tt("共享家庭空间", "Share Family Storage"),
      labelEn: "Share Family Storage",
      status: tt("需先开通 50 GB", "Needs 50 GB"),
      statusEn: "Needs 50 GB",
      reason: tt("请先开通 50 GB 套餐，再开启共享。", "Subscribe to 50 GB on this primary account first."),
      reasonEn: "Subscribe to 50 GB on this primary account first.",
    };
  } else {
    shareItem = {
      key: "share_storage",
      state: nativeAuthenticated ? "available" : "disabled",
      allowed: Boolean(nativeAuthenticated),
      label: tt("共享家庭空间", "Share Family Storage"),
      labelEn: "Share Family Storage",
      status: isOrg ? tt("可开启", "Ready") : tt("可建组并共享", "Create & Share"),
      statusEn: isOrg ? "Ready" : "Create & Share",
      reason: nativeAuthenticated ? "" : tt("请先登录设备。", "Sign in on a trusted device first."),
      reasonEn: nativeAuthenticated ? "" : "Sign in on a trusted device first.",
    };
  }

  let addMemberItem;
  if (roleMismatch) {
    addMemberItem = {
      key: "add_member",
      state: "blocked",
      allowed: false,
      label: tt("添加成员", "Add Member"),
      labelEn: "Add Member",
      status: tt("非组织者", "Not Organizer"),
      statusEn: "Not Organizer",
      reason: tt("非家庭组织者，无法添加成员。", "Only a Family Organizer can add members."),
      reasonEn: "Only a Family Organizer can add members.",
    };
  } else if (!isOrg) {
    addMemberItem = {
      key: "add_member",
      state: "disabled",
      allowed: false,
      label: tt("添加成员", "Add Member"),
      labelEn: "Add Member",
      status: tt("需先建组", "Create Family First"),
      statusEn: "Create Family First",
      reason: tt("先建家庭组，最多可加 5 名成员（共 6 人）。", "Create a family first (up to 6 people total)."),
      reasonEn: "Create a family first (up to 6 people total).",
    };
  } else if (familyFull) {
    addMemberItem = {
      key: "add_member",
      state: "blocked",
      allowed: false,
      label: tt("添加成员", "Add Member"),
      labelEn: "Add Member",
      status: tt(`已满 ${memberCount}/${FAMILY_MEMBER_LIMIT}`, `Full (${memberCount}/${FAMILY_MEMBER_LIMIT})`),
      statusEn: `Full (${memberCount}/${FAMILY_MEMBER_LIMIT})`,
      reason: tt("家庭组最多 6 人，请先移出成员。", "Limit is 6 members. Remove one first."),
      reasonEn: "Limit is 6 members. Remove one first.",
    };
  } else {
    addMemberItem = {
      key: "add_member",
      state: nativeAuthenticated ? "available" : "disabled",
      allowed: Boolean(nativeAuthenticated),
      label: tt("添加成员", "Add Member"),
      labelEn: "Add Member",
      status: tt(`可添加（${memberCount}/${FAMILY_MEMBER_LIMIT}）`, `Open (${memberCount}/${FAMILY_MEMBER_LIMIT})`),
      statusEn: `Open (${memberCount}/${FAMILY_MEMBER_LIMIT})`,
      reason: nativeAuthenticated ? "" : tt("请先登录设备。", "Sign in on a trusted device first."),
      reasonEn: nativeAuthenticated ? "" : "Sign in on a trusted device first.",
    };
  }

  return {
    savedRole: "primary",
    appleRole,
    roleMismatch,
    roleNotice: roleMismatch
      ? tt("当前标为主号，但 Apple 端是普通成员，建组与共享已禁用。", "Saved as Primary, but Apple shows Member. Organizer actions disabled.")
      : "",
    roleNoticeEn: roleMismatch
      ? "Saved as Primary, but Apple shows Member. Organizer actions disabled."
      : "",
    memberCount,
    memberLimit: FAMILY_MEMBER_LIMIT,
    familyFull,
    organizerFamilyCount: 0,
    openOrganizerFamilyCount: 0,
    allOrganizerFamiliesFull: false,
    canJoinOrganizerFamily: appleRole === "standalone" && Boolean(nativeAuthenticated) && !(snapshot?.eligibilityKnown && !snapshot?.eligible),
    joinBlockedReason: "",
    joinBlockedReasonEn: "",
    canPurchasePlus: !roleMismatch,
    canManageFamily: !roleMismatch,
    storageMode,
    items: [subscribeItem, createItem, shareItem, addMemberItem],
  };
}

export function resolveAccountFamilyCapabilities({
  accountRole = "primary",
  snapshot = null,
  overview = null,
  nativeAuthenticated = false,
  serverCapabilities = null,
} = {}) {
  const normalizedRole = normalizeSavedRole(accountRole);
  const normalizedServer = normalizeFamilyCapabilities(serverCapabilities);
  if (normalizedServer && normalizedServer.savedRole === normalizedRole && normalizedServer.items.length > 0) {
    return normalizedServer;
  }
  return buildFallbackCapabilities({
    accountRole: normalizedRole,
    snapshot,
    overview,
    nativeAuthenticated,
  });
}

export function findCapabilityItem(capabilities, key) {
  if (!capabilities || !Array.isArray(capabilities.items)) return null;
  return capabilities.items.find((item) => item.key === key) || null;
}

export function resolveFamilyRolePresentation({ snapshot = null, capabilities = null } = {}) {
  const caps = capabilities ? normalizeFamilyCapabilities(capabilities) : null;
  const allFull = Boolean(!snapshot?.member && caps?.allOrganizerFamiliesFull);
  if (!snapshot) {
    return {
      label: tt("家庭未检查", "Family Unchecked"),
      overviewLabel: tt("未检查", "Unchecked"),
      tagType: "info",
      eligibilityLabel: tt("未检查", "Unchecked"),
      memberCellNote: tt("待检查", "Unverified"),
      fullBlocked: false,
    };
  }
  if (snapshot.member && snapshot.organizer) {
    return {
      label: tt("家庭组织者", "Family Organizer"),
      overviewLabel: tt("家庭组织者", "Family Organizer"),
      tagType: "success",
      eligibilityLabel: tt("已在家庭组中", "In family"),
      memberCellNote: "",
      fullBlocked: false,
    };
  }
  if (snapshot.member) {
    return {
      label: tt("家庭成员", "Family Member"),
      overviewLabel: tt("家庭成员", "Family Member"),
      tagType: "primary",
      eligibilityLabel: tt("已在家庭组中", "In family"),
      memberCellNote: "",
      fullBlocked: false,
    };
  }
  if (allFull) {
    const eligibleNote = snapshot.eligibilityKnown && !snapshot.eligible
      ? tt("不满足条件，且主号家庭已满 6/6", "Ineligible, and all primary families are full (6/6)")
      : tt("符合条件，但主号家庭已满 6/6，请先移出成员", "Eligible, but all primary families are full (6/6). Remove a member first.");
    return {
      label: tt("未入组 · 已满 6/6", "Standalone · Full 6/6"),
      overviewLabel: tt("未入组 · 已满 6/6", "Standalone · Full 6/6"),
      tagType: "warning",
      eligibilityLabel: eligibleNote,
      memberCellNote: tt("未入组 · 已满 6/6", "Standalone · Full 6/6"),
      fullBlocked: true,
    };
  }
  if (snapshot.eligibilityKnown && snapshot.eligible) {
    return {
      label: tt("未入组 · 可加入", "Standalone · Eligible"),
      overviewLabel: tt("未入组 · 可加入", "Standalone · Eligible"),
      tagType: "info",
      eligibilityLabel: tt("符合入组资格", "Eligible"),
      memberCellNote: tt("未入组", "Not in Family"),
      fullBlocked: false,
    };
  }
  if (snapshot.eligibilityKnown && !snapshot.eligible) {
    return {
      label: tt("未入组 · 暂不满足", "Standalone · Ineligible"),
      overviewLabel: tt("未入组 · 暂不满足", "Standalone · Ineligible"),
      tagType: "warning",
      eligibilityLabel: tt("暂不满足条件", "Not eligible"),
      memberCellNote: tt("未入组", "Not in Family"),
      fullBlocked: false,
    };
  }
  return {
    label: tt("未入组", "Not in a Family"),
    overviewLabel: tt("未入组", "Not in a Family"),
    tagType: "info",
    eligibilityLabel: tt("待确认", "Pending"),
    memberCellNote: tt("未入组", "Not in Family"),
    fullBlocked: false,
  };
}

export function resolveStandaloneJoinCapabilities({ snapshot = null, capabilities = null, invitations = [] } = {}) {
  const caps = capabilities ? normalizeFamilyCapabilities(capabilities) : null;
  const inFamily = Boolean(snapshot?.member);
  const allFull = Boolean(!inFamily && caps?.allOrganizerFamiliesFull);
  const hasPendingInvite = Array.isArray(invitations) && invitations.some((inv) => inv?.status === "pending");
  const serverReason = pickCapabilityText(caps?.joinBlockedReason, caps?.joinBlockedReasonEn);
  const fullReason = serverReason || tt("主号家庭均已满 6/6，请先移出成员", "All primary families are full (6/6). Remove a member first.");
  const joinDisabled = Boolean(inFamily || allFull || (caps && !caps.canJoinOrganizerFamily));
  const joinReason = allFull
    ? fullReason
    : (joinDisabled ? serverReason : "");
  // 手动输入外部 Apple 家庭邀请码（AcceptExternalFamilyInvitation）独立于本地主号家庭容量，
  // 仅当账号本身已在家庭组内时禁用，避免本地满员误封外部邀请码。
  const acceptDisabled = Boolean(inFamily);
  const acceptExternalOnly = Boolean(allFull && !inFamily && !hasPendingInvite);
  const acceptReason = acceptExternalOnly
    ? tt("本地家庭已满 6/6，仍可手动输入外部邀请码", "Local families are full (6/6). External invite codes still work.")
    : "";
  return {
    allFull,
    joinDisabled,
    joinReason,
    acceptDisabled,
    acceptExternalOnly,
    acceptReason,
  };
}

export function canPurchasePrimary50GB({
  capabilities = null,
  overview = null,
  plan50GB = null,
  canResume50GB = false,
  hasActivePaidEntitlement = false,
  isUsingFamilySharedStorage = false,
} = {}) {
  if (!capabilities || capabilities.savedRole === "member") return false;
  if (!capabilities.canPurchasePlus || capabilities.roleMismatch) return false;
  const subCap = findCapabilityItem(capabilities, "subscribe_50gb");
  if (subCap && !subCap.allowed) return false;
  if (canResume50GB) return false;
  const actions = overview?.availableActions || [];
  if (actions.includes("subscribe_50gb") && plan50GB) return true;
  if (overview?.hasServerAvailableActions || !plan50GB?.supportedForPurchase) return false;
  const sub = overview?.subscription;
  if (sub?.present && sub.autoRenewEnabled) return false;
  if (!sub?.present && hasActivePaidEntitlement && !isUsingFamilySharedStorage) return false;
  return true;
}
