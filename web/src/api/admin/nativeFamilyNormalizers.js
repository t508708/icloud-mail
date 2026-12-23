import {
  firstDefined,
  integerAtLeast,
  listFrom,
} from "../helpers.js";
import { normalizeUnifiedVerificationMeta } from "./shared.js";
import { normalizeFamilyCapabilities } from "../../components/family/familyCapabilities.js";

function normalizeRoleValue(value) {
  return String(value || "").trim().toLowerCase() === "member" ? "member" : "primary";
}

export function normalizeNativeAuthStatus(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const status = String(firstDefined(source, "status", "Status") || "login_required");
  const rawDeviceToken = firstDefined(source, "has_device_token", "hasDeviceToken", "HasDeviceToken");
  return {
    configured: Boolean(firstDefined(source, "configured", "Configured")),
    anisetteReady: Boolean(
      firstDefined(source, "anisette_ready", "anisetteReady", "AnisetteReady"),
    ),
    provider: String(firstDefined(source, "provider", "Provider") || "remote_v3"),
    status,
    deviceProvisioned: Boolean(
      firstDefined(source, "device_provisioned", "deviceProvisioned", "DeviceProvisioned"),
    ),
    deviceIdHash: String(
      firstDefined(source, "device_id_hash", "deviceIdHash", "DeviceIdHash") || "",
    ),
    hasApsCredential: Boolean(
      firstDefined(source, "has_aps_credential", "hasApsCredential", "HasAPSCredential"),
    ),
    hasMmeToken: Boolean(
      firstDefined(source, "has_mme_token", "hasMmeToken", "HasMMEToken"),
    ),
    hasFamilyToken: Boolean(
      firstDefined(source, "has_family_token", "hasFamilyToken", "HasFamilyToken"),
    ),
    hasDeviceToken:
      rawDeviceToken === undefined ? status === "authenticated" : Boolean(rawDeviceToken),
    hasSavedPassword: Boolean(
      firstDefined(source, "has_saved_password", "hasSavedPassword", "HasSavedPassword"),
    ),
    delegateProfile: String(
      firstDefined(source, "delegate_profile", "delegateProfile", "DelegateProfile") || "",
    ),
    lastErrorCode: String(
      firstDefined(source, "last_error_code", "lastErrorCode", "LastErrorCode") || "",
    ),
    authenticatedAt:
      firstDefined(source, "authenticated_at", "authenticatedAt", "AuthenticatedAt") || null,
    lastValidatedAt:
      firstDefined(source, "last_validated_at", "lastValidatedAt", "LastValidatedAt") || null,
  };
}

const PLACEHOLDER_NAME_TOKENS = new Set(["无", "无无", "none", "null", "nil", "-", "n/a"]);

export function sanitizeFamilyDisplayName(rawName) {
  const raw = String(rawName || "").trim();
  if (!raw) return "";
  const tokens = raw
    .split(/\s+/)
    .map((t) => t.trim())
    .filter((t) => t && !PLACEHOLDER_NAME_TOKENS.has(t.toLowerCase()));
  if (tokens.length === 0) return "";
  const deduped = tokens.filter((t, idx) => idx === 0 || t !== tokens[idx - 1]);
  return deduped.join(" ");
}

function extractNonNegativeByteField(source, keys) {
  if (!source || typeof source !== "object") return { known: false, bytes: 0 };
  for (const key of keys) {
    const raw = source[key];
    if (raw === undefined || raw === null || raw === "") continue;
    if (typeof raw === "boolean") continue;
    const num = Number(raw);
    if (Number.isFinite(num) && num >= 0) {
      return { known: true, bytes: Math.trunc(num) };
    }
  }
  return { known: false, bytes: 0 };
}

export function normalizeFamilyMember(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const localIdRaw = firstDefined(
    source,
    "local_account_id",
    "localAccountId",
    "LocalAccountID",
  );
  const storagePartRaw = firstDefined(
    source,
    "storage_participating",
    "storageParticipating",
    "StorageParticipating",
  );
  const rawDisplayName = String(
    firstDefined(
      source,
      "disambiguated_name",
      "disambiguatedName",
      "DisambiguatedName",
      "display_name",
      "displayName",
      "DisplayName",
    ) || "",
  );
  const memberUsageField = extractNonNegativeByteField(source, [
    "usage_bytes",
    "usageBytes",
    "UsageBytes",
    "storage_used_bytes",
    "storageUsedBytes",
    "used_storage_bytes",
    "usedStorageBytes",
    "used_bytes",
    "usedBytes",
    "personal_used_bytes",
    "personalUsedBytes",
  ]);
  const explicitUsageKnown = firstDefined(
    source,
    "usage_known",
    "usageKnown",
    "UsageKnown",
    "has_usage",
    "hasUsage",
  );
  const usageKnown =
    explicitUsageKnown !== undefined && explicitUsageKnown !== null
      ? Boolean(explicitUsageKnown)
      : memberUsageField.known;
  const usageBytes = usageKnown ? memberUsageField.bytes : 0;
  const memberTag = String(
    firstDefined(
      source,
      "member_tag",
      "memberTag",
      "MemberTag",
      "disambiguator",
      "Disambiguator",
      "email_tail",
      "emailTail",
    ) || "",
  ).trim();
  return {
    appleId: String(
      firstDefined(source, "apple_id", "appleId", "AppleID", "email", "Email") || "",
    ),
    memberKey: String(
      firstDefined(source, "member_key", "memberKey", "MemberKey") || "",
    ),
    memberTag,
    member_tag: memberTag,
    displayName: sanitizeFamilyDisplayName(rawDisplayName),
    appleIdMasked: String(
      firstDefined(source, "apple_id_masked", "appleIdMasked", "AppleIDMasked") || "",
    ),
    roleLabel: String(firstDefined(source, "role_label", "roleLabel", "RoleLabel") || ""),
    roleLabelEn: String(
      firstDefined(source, "role_label_en", "roleLabelEn", "RoleLabelEN") || "",
    ),
    storageSource: (() => {
      const s = String(
        firstDefined(source, "storage_source", "storageSource", "StorageSource") || "",
      )
        .trim()
        .toLowerCase();
      if (s === "family" || s === "family_shared") return "family";
      if (s === "personal" || s === "personal_free") return "personal";
      return "";
    })(),
    dsid: String(firstDefined(source, "dsid", "DSID") || ""),
    isOrganizer: Boolean(
      firstDefined(source, "is_organizer", "isOrganizer", "IsOrganizer", "organizer", "Organizer"),
    ),
    isSelf: Boolean(firstDefined(source, "is_self", "isSelf", "IsSelf", "self", "Self")),
    isChild: Boolean(firstDefined(source, "is_child", "isChild", "IsChild", "child", "Child")),
    ageClassification: String(
      firstDefined(source, "age_classification", "ageClassification", "AgeClassification") || "",
    ),
    storageParticipating:
      storagePartRaw === undefined || storagePartRaw === null
        ? null
        : Boolean(storagePartRaw),
    storageUsedBytes: usageBytes,
    storage_used_bytes: usageBytes,
    usageBytes,
    usage_bytes: usageBytes,
    usageKnown,
    status: String(firstDefined(source, "status", "Status") || "joined"),
    localAccountId:
      localIdRaw !== undefined && localIdRaw !== null && Number(localIdRaw) > 0
        ? Number(localIdRaw)
        : null,
    localEmail: String(
      firstDefined(source, "local_email", "localEmail", "LocalEmail") || "",
    ),
    localName: String(
      firstDefined(source, "local_name", "localName", "LocalName") || "",
    ),
    localRole: String(
      firstDefined(source, "local_role", "localRole", "LocalRole") || "",
    ),
  };
}

export function normalizeFamilySnapshot(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return null;
  }
  const membersRaw = firstDefined(raw, "members", "Members");
  const poolUsedField = extractNonNegativeByteField(raw, [
    "storage_used_bytes",
    "storageUsedBytes",
    "StorageUsedBytes",
    "used_storage_bytes",
    "usedStorageBytes",
    "total_used_bytes",
    "totalUsedBytes",
  ]);
  const explicitPoolUsedKnown = firstDefined(
    raw,
    "storage_used_known",
    "storageUsedKnown",
    "StorageUsedKnown",
    "pool_used_known",
    "poolUsedKnown",
  );
  const storageUsedKnown =
    explicitPoolUsedKnown !== undefined && explicitPoolUsedKnown !== null
      ? Boolean(explicitPoolUsedKnown)
      : poolUsedField.known;
  const storageUsedBytes = storageUsedKnown ? poolUsedField.bytes : 0;
  return {
    checkedAt: firstDefined(raw, "checked_at", "checkedAt", "CheckedAt") || null,
    stale: Boolean(firstDefined(raw, "stale", "Stale")),
    member: Boolean(firstDefined(raw, "member", "Member")),
    organizer: Boolean(firstDefined(raw, "organizer", "Organizer")),
    eligible: Boolean(firstDefined(raw, "eligible", "Eligible")),
    eligibilityKnown: Boolean(
      firstDefined(raw, "eligibility_known", "eligibilityKnown", "EligibilityKnown"),
    ),
    membersCount: integerAtLeast(
      firstDefined(raw, "members_count", "membersCount", "MembersCount"),
      0,
      0,
    ),
    organizersCount: integerAtLeast(
      firstDefined(raw, "organizers_count", "organizersCount", "OrganizersCount"),
      0,
      0,
    ),
    selfCount: integerAtLeast(
      firstDefined(raw, "self_count", "selfCount", "SelfCount"),
      0,
      0,
    ),
    childrenCount: integerAtLeast(
      firstDefined(raw, "children_count", "childrenCount", "ChildrenCount"),
      0,
      0,
    ),
    invitationsCount: integerAtLeast(
      firstDefined(raw, "invitations_count", "invitationsCount", "InvitationsCount"),
      0,
      0,
    ),
    pendingCount: integerAtLeast(
      firstDefined(raw, "pending_count", "pendingCount", "PendingCount"),
      0,
      0,
    ),
    storageKnown: Boolean(
      firstDefined(raw, "storage_known", "storageKnown", "StorageKnown"),
    ),
    storageParticipating: Boolean(
      firstDefined(
        raw,
        "storage_participating",
        "storageParticipating",
        "StorageParticipating",
      ),
    ),
    storageAvailable: Boolean(
      firstDefined(raw, "storage_available", "storageAvailable", "StorageAvailable"),
    ),
    storageEnabled: Boolean(
      firstDefined(raw, "storage_enabled", "storageEnabled", "StorageEnabled"),
    ),
    storageBytes:
      integerAtLeast(
        firstDefined(raw, "storage_total_bytes", "storageTotalBytes", "StorageTotalBytes"),
        0,
        0,
      ) ||
      integerAtLeast(
        firstDefined(raw, "storage_bytes", "storageBytes", "StorageBytes"),
        0,
        0,
      ),
    storageUsedBytes,
    storageUsedKnown,
    storage_used_known: storageUsedKnown,
    membersAccountedBytes: integerAtLeast(
      firstDefined(
        raw,
        "members_accounted_bytes",
        "membersAccountedBytes",
        "known_members_used_bytes",
        "knownMembersUsedBytes",
      ),
      0,
      0,
    ),
    sharedOrUnattributedBytes: integerAtLeast(
      firstDefined(
        raw,
        "shared_or_other_used_bytes",
        "sharedOrOtherUsedBytes",
        "shared_or_unattributed_bytes",
        "sharedOrUnattributedBytes",
        "organizer_or_unattributed_bytes",
      ),
      0,
      0,
    ),
    familyGroupKey: String(
      firstDefined(raw, "family_group_key", "familyGroupKey", "organizer_dsid", "organizerDsid") || "",
    ),
    storageSharedService: Boolean(
      firstDefined(
        raw,
        "storage_shared_service",
        "storageSharedService",
        "StorageSharedService",
      ),
    ),
    purchaseSharingKnown: Boolean(
      firstDefined(
        raw,
        "purchase_sharing_known",
        "purchaseSharingKnown",
        "PurchaseSharingKnown",
      ),
    ),
    purchaseSharingEnabled: Boolean(
      firstDefined(
        raw,
        "purchase_sharing_enabled",
        "purchaseSharingEnabled",
        "PurchaseSharingEnabled",
      ),
    ),
    locationSharingKnown: Boolean(
      firstDefined(
        raw,
        "location_sharing_known",
        "locationSharingKnown",
        "LocationSharingKnown",
      ),
    ),
    locationSharingEnabled: Boolean(
      firstDefined(
        raw,
        "location_sharing_enabled",
        "locationSharingEnabled",
        "LocationSharingEnabled",
      ),
    ),
    apsTokenUsed: Boolean(
      firstDefined(raw, "aps_token_used", "apsTokenUsed", "APSTokenUsed"),
    ),
    lastErrorCode: String(
      firstDefined(raw, "last_error_code", "lastErrorCode", "LastErrorCode") || "",
    ),
    ...resolveNormalizedStorageSourceFields(raw),
    members: Array.isArray(membersRaw)
      ? membersRaw.map(normalizeFamilyMember).filter((m) => m.appleId || m.displayName)
      : [],
  };
}

function resolveNormalizedStorageSourceFields(raw = {}, fallbackSnapshot = null) {
  const member = Boolean(firstDefined(raw, "member", "Member") ?? fallbackSnapshot?.member);
  const organizer = Boolean(firstDefined(raw, "organizer", "Organizer") ?? fallbackSnapshot?.organizer);
  const storageParticipating = Boolean(
    firstDefined(raw, "storage_participating", "storageParticipating", "StorageParticipating") ??
      fallbackSnapshot?.storageParticipating,
  );
  const storageAvailable = Boolean(
    firstDefined(raw, "storage_available", "storageAvailable", "StorageAvailable") ??
      fallbackSnapshot?.storageAvailable,
  );
  const storageEnabled = Boolean(
    firstDefined(raw, "storage_enabled", "storageEnabled", "StorageEnabled") ??
      fallbackSnapshot?.storageEnabled,
  );
  const rawSource = String(
    firstDefined(raw, "storage_source", "storageSource", "StorageSource") ||
      fallbackSnapshot?.storageSource ||
      "",
  )
    .trim()
    .toLowerCase();
  let storageSource = "";
  if (rawSource === "family" || rawSource === "family_shared") {
    storageSource = "family";
  } else if (rawSource === "personal" || rawSource === "personal_free") {
    storageSource = "personal";
  } else if (member && !organizer) {
    storageSource = storageParticipating && storageEnabled ? "family" : "personal";
  } else if (organizer && storageParticipating && storageEnabled) {
    storageSource = "family";
  }
  const storageSourceLabel = String(
    firstDefined(raw, "storage_source_label", "storageSourceLabel", "StorageSourceLabel") ||
      fallbackSnapshot?.storageSourceLabel ||
      "",
  );
  const storageSourceLabelEn = String(
    firstDefined(raw, "storage_source_label_en", "storageSourceLabelEn", "StorageSourceLabelEN") ||
      fallbackSnapshot?.storageSourceLabelEn ||
      "",
  );
  const rawCanSwitch = firstDefined(
    raw,
    "can_switch_storage_source",
    "canSwitchStorageSource",
    "CanSwitchStorageSource",
  );
  const canSwitchStorageSource =
    rawCanSwitch !== undefined && rawCanSwitch !== null
      ? Boolean(rawCanSwitch)
      : Boolean(
          fallbackSnapshot?.canSwitchStorageSource ??
            (member && !organizer && (storageAvailable || storageEnabled || storageParticipating)),
        );
  return {
    storageSource,
    storage_source: storageSource,
    storageSourceLabel,
    storageSourceLabelEn,
    canSwitchStorageSource,
    can_switch_storage_source: canSwitchStorageSource,
  };
}

export function normalizeAccountFamilyStatus(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const snapshotRaw = firstDefined(source, "snapshot", "Snapshot");
  const snapshot = normalizeFamilySnapshot(snapshotRaw);
  const sourceFields = resolveNormalizedStorageSourceFields(source, snapshot);
  if (snapshot && !snapshot.storageSource && sourceFields.storageSource) {
    snapshot.storageSource = sourceFields.storageSource;
    snapshot.storage_source = sourceFields.storageSource;
  }
  if (snapshot && sourceFields.canSwitchStorageSource) {
    snapshot.canSwitchStorageSource = true;
    snapshot.can_switch_storage_source = true;
  }
  return {
    accountId: firstDefined(source, "account_id", "accountId", "AccountID") ?? null,
    accountRole: String(firstDefined(source, "account_role", "accountRole", "AccountRole") || "").trim().toLowerCase(),
    nativeStatus: String(
      firstDefined(source, "native_status", "nativeStatus", "NativeStatus") ||
        "login_required",
    ),
    ...sourceFields,
    capabilities: normalizeFamilyCapabilities(firstDefined(source, "capabilities", "Capabilities")),
    snapshot,
  };
}

export function normalizeFamilyOverviewItem(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const snapshotRaw = firstDefined(source, "snapshot", "Snapshot");
  const nativeRaw = firstDefined(source, "native", "Native", "native_auth", "nativeAuth");
  const nativeObj =
    nativeRaw && typeof nativeRaw === "object" && !Array.isArray(nativeRaw)
      ? normalizeNativeAuthStatus(nativeRaw)
      : null;

  return {
    accountId: firstDefined(source, "account_id", "accountId", "AccountID", "id", "ID"),
    name: String(
      firstDefined(source, "name", "Name", "account_name", "accountName") || "",
    ),
    email: String(
      firstDefined(source, "email", "Email", "account_email", "accountEmail") || "",
    ),
    accountRole: normalizeRoleValue(
      firstDefined(source, "account_role", "accountRole", "AccountRole"),
    ),
    enabled: Boolean(
      firstDefined(source, "enabled", "Enabled", "account_enabled", "accountEnabled") ?? true,
    ),
    proxyEnabled: Boolean(
      firstDefined(source, "proxy_enabled", "proxyEnabled", "ProxyEnabled") ??
        source?.proxy?.enabled,
    ),
    nativeStatus: String(
      firstDefined(source, "native_status", "nativeStatus", "NativeStatus") ||
        nativeObj?.status ||
        "login_required",
    ),
    deviceProvisioned: Boolean(
      firstDefined(source, "device_provisioned", "deviceProvisioned", "DeviceProvisioned") ??
        nativeObj?.deviceProvisioned,
    ),
    hasApsCredential: Boolean(
      firstDefined(source, "has_aps_credential", "hasApsCredential", "HasAPSCredential") ??
        nativeObj?.hasApsCredential,
    ),
    hasMmeToken: Boolean(
      firstDefined(source, "has_mme_token", "hasMmeToken", "HasMMEToken") ??
        nativeObj?.hasMmeToken,
    ),
    hasFamilyToken: Boolean(
      firstDefined(source, "has_family_token", "hasFamilyToken", "HasFamilyToken") ??
        nativeObj?.hasFamilyToken,
    ),
    lastErrorCode: String(
      firstDefined(source, "last_error_code", "lastErrorCode", "LastErrorCode") ||
        nativeObj?.lastErrorCode ||
        "",
    ),
    membershipStatus: String(
      firstDefined(source, "membership_status", "membershipStatus", "MembershipStatus") || "",
    ),
    familyMembershipStatus: String(
      firstDefined(
        source,
        "family_membership_status",
        "familyMembershipStatus",
        "FamilyMembershipStatus",
        "membership_status",
        "membershipStatus",
        "MembershipStatus",
      ) || "",
    )
      .trim()
      .toLowerCase(),
    familyGroupKey: String(
      firstDefined(
        source,
        "family_group_key",
        "familyGroupKey",
        "FamilyGroupKey",
      ) ||
        firstDefined(snapshotRaw, "family_group_key", "familyGroupKey", "FamilyGroupKey") ||
        "",
    ).trim(),
    familyOrganizerAccountId:
      Number(
        firstDefined(
          source,
          "family_organizer_account_id",
          "familyOrganizerAccountId",
          "FamilyOrganizerAccountID",
        ),
      ) || 0,
    familyOrganizerEmail: String(
      firstDefined(
        source,
        "family_organizer_email",
        "familyOrganizerEmail",
        "FamilyOrganizerEmail",
      ) || "",
    ).trim(),
    familyMembersCount:
      Number(
        firstDefined(
          source,
          "family_members_count",
          "familyMembersCount",
          "FamilyMembersCount",
        ),
      ) || 0,
    storeCurrency: String(
      firstDefined(source, "store_currency", "storeCurrency", "StoreCurrency") || "",
    ),
    storeFrontPrefix: String(
      firstDefined(source, "store_front_prefix", "storeFrontPrefix", "StoreFrontPrefix") || "",
    ),
    region: String(firstDefined(source, "region", "Region") || ""),
    regionLabel: String(
      firstDefined(source, "region_label", "regionLabel", "RegionLabel") || "",
    ),
    marketCode: String(
      firstDefined(source, "market_code", "marketCode", "MarketCode") || "",
    ).trim().toUpperCase(),
    marketLabel: String(
      firstDefined(source, "market_label", "marketLabel", "MarketLabel") || "",
    ).trim(),
    regionMismatchReason: String(
      firstDefined(source, "region_mismatch_reason", "regionMismatchReason", "RegionMismatchReason") || "",
    ),
    blockReason: String(
      firstDefined(source, "block_reason", "blockReason", "BlockReason") || "",
    ),
    capabilities: normalizeFamilyCapabilities(firstDefined(source, "capabilities", "Capabilities")),
    snapshot: normalizeFamilySnapshot(snapshotRaw),
  };
}

export function normalizeFamilyCandidate(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    accountId: firstDefined(source, "account_id", "accountId", "AccountID") ?? null,
    name: String(firstDefined(source, "name", "Name") || ""),
    email: String(firstDefined(source, "email", "Email") || ""),
    accountRole: normalizeRoleValue(
      firstDefined(source, "account_role", "accountRole", "AccountRole"),
    ),
    nativeStatus: String(
      firstDefined(source, "native_status", "nativeStatus", "NativeStatus") ||
        "login_required",
    ),
    inFamily: Boolean(firstDefined(source, "in_family", "inFamily", "InFamily")),
    eligibleLocal: Boolean(
      firstDefined(source, "eligible_local", "eligibleLocal", "EligibleLocal"),
    ),
    ineligibleReason: String(
      firstDefined(source, "ineligible_reason", "ineligibleReason", "IneligibleReason") || "",
    ),
    storeCurrency: String(
      firstDefined(source, "store_currency", "storeCurrency", "StoreCurrency") || "",
    ),
    storeFrontPrefix: String(
      firstDefined(source, "store_front_prefix", "storeFrontPrefix", "StoreFrontPrefix") || "",
    ),
    region: String(firstDefined(source, "region", "Region") || ""),
    regionLabel: String(
      firstDefined(source, "region_label", "regionLabel", "RegionLabel") || "",
    ),
    marketCode: String(
      firstDefined(source, "market_code", "marketCode", "MarketCode") || "",
    ).trim().toUpperCase(),
    marketLabel: String(
      firstDefined(source, "market_label", "marketLabel", "MarketLabel") || "",
    ).trim(),
    checkCode: String(
      firstDefined(source, "check_code", "checkCode", "CheckCode") || "",
    ).trim(),
    regionMismatch: Boolean(
      firstDefined(source, "region_mismatch", "regionMismatch", "RegionMismatch"),
    ),
    regionMismatchReason: String(
      firstDefined(source, "region_mismatch_reason", "regionMismatchReason", "RegionMismatchReason") || "",
    ),
    blockReason: String(
      firstDefined(source, "block_reason", "blockReason", "BlockReason") || "",
    ),
  };
}

export function normalizeFamilyCandidateLiveCheck(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return null;
  }
  const rawRegionCompatible = firstDefined(
    raw,
    "region_compatible",
    "regionCompatible",
    "RegionCompatible",
  );
  return {
    targetAccountId:
      firstDefined(raw, "target_account_id", "targetAccountId", "TargetAccountID") ?? null,
    regionCompatible: rawRegionCompatible === undefined ? true : Boolean(rawRegionCompatible),
    isValidICloudAccount: Boolean(
      firstDefined(
        raw,
        "is_valid_icloud_account",
        "isValidICloudAccount",
        "IsValidICloudAccount",
      ),
    ),
    termsAccepted: Boolean(
      firstDefined(raw, "terms_accepted", "termsAccepted", "TermsAccepted"),
    ),
    skipPaymentVerification: Boolean(
      firstDefined(
        raw,
        "skip_payment_verification",
        "skipPaymentVerification",
        "SkipPaymentVerification",
      ),
    ),
    pvkEnabled: Boolean(firstDefined(raw, "pvk_enabled", "pvkEnabled", "PVKEnabled")),
    sendInvitationOnly: Boolean(
      firstDefined(raw, "send_invitation_only", "sendInvitationOnly", "SendInvitationOnly"),
    ),
    canAddDirect: Boolean(
      firstDefined(raw, "can_add_direct", "canAddDirect", "CanAddDirect"),
    ),
    checkCode: String(firstDefined(raw, "check_code", "checkCode", "CheckCode") || "").trim(),
    organizerMarketLabel: String(
      firstDefined(raw, "organizer_market_label", "organizerMarketLabel", "OrganizerMarketLabel") ||
        "",
    ).trim(),
    targetMarketLabel: String(
      firstDefined(raw, "target_market_label", "targetMarketLabel", "TargetMarketLabel") || "",
    ).trim(),
    reason: String(firstDefined(raw, "reason", "Reason") || ""),
  };
}

export function normalizeFamilyInvitation(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    invitationId: String(
      firstDefined(source, "invitation_id", "invitationId", "InvitationID", "id", "ID") || "",
    ),
    organizerAccountId:
      firstDefined(
        source,
        "organizer_account_id",
        "organizerAccountId",
        "OrganizerAccountID",
      ) ?? null,
    organizerEmail: String(
      firstDefined(source, "organizer_email", "organizerEmail", "OrganizerEmail") || "",
    ),
    targetAccountId:
      firstDefined(source, "target_account_id", "targetAccountId", "TargetAccountID") ?? null,
    targetEmail: String(
      firstDefined(source, "target_email", "targetEmail", "TargetEmail") || "",
    ),
    status: String(firstDefined(source, "status", "Status") || "pending"),
    createdAt: firstDefined(source, "created_at", "createdAt", "CreatedAt") || null,
    expiresAt: firstDefined(source, "expires_at", "expiresAt", "ExpiresAt") || null,
  };
}

export function normalizeAddFamilyMemberResult(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const organizerFamilyRaw = firstDefined(
    source,
    "organizer_family",
    "organizerFamily",
    "OrganizerFamily",
  );
  return {
    ...normalizeUnifiedVerificationMeta(source),
    status: String(firstDefined(source, "status", "Status") || ""),
    challengeId: String(
      firstDefined(source, "challenge_id", "challengeId", "ChallengeID") || "",
    ),
    targetAccountId:
      firstDefined(source, "target_account_id", "targetAccountId", "TargetAccountID") ?? null,
    targetEmail: String(
      firstDefined(source, "target_email", "targetEmail", "TargetEmail") || "",
    ),
    expiresAt: firstDefined(source, "expires_at", "expiresAt", "ExpiresAt") || null,
    organizerFamily: organizerFamilyRaw
      ? normalizeAccountFamilyStatus(organizerFamilyRaw)
      : null,
    targetStorageJoined: Boolean(
      firstDefined(
        source,
        "target_storage_joined",
        "targetStorageJoined",
        "TargetStorageJoined",
      ),
    ),
    targetStorageError: String(
      firstDefined(
        source,
        "target_storage_error",
        "targetStorageError",
        "TargetStorageError",
      ) || "",
    ),
  };
}

