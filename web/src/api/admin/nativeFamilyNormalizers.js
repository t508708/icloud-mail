import { firstDefined } from "../helpers.js";
import { isPlainObject } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";
import { normalizeUnifiedVerificationMeta } from "./shared.js";
import { normalizeFamilyCapabilities } from "../../components/family/familyCapabilities.js";

function normalizeRoleValue(value) {
  return String(value || "").trim().toLowerCase() === "member" ? "member" : "primary";
}

function normalizeStorageSourceToken(value) {
  const s = String(value || "").trim().toLowerCase();
  if (s === "family" || s === "family_shared") return "family";
  if (s === "personal" || s === "personal_free") return "personal";
  return "";
}

const NATIVE_AUTH_STATUS_SCHEMA = {
  configured: F.bool(false),
  anisetteReady: F.bool(false),
  provider: F.nonEmpty("device_sidecar"),
  status: F.nonEmpty("login_required"),
  deviceProvisioned: F.bool(false),
  deviceIdHash: F.str(""),
  hasApsCredential: F.bool(false),
  hasMmeToken: F.bool(false),
  hasFamilyToken: F.bool(false),
  hasDeviceToken: F.fn((v, _src, out) => (v === undefined ? out.status === "authenticated" : Boolean(v))),
  hasSavedPassword: F.bool(false),
  delegateProfile: F.str(""),
  lastErrorCode: F.str(""),
  authenticatedAt: F.isoDate(null),
  lastValidatedAt: F.isoDate(null),
};

export function normalizeNativeAuthStatus(raw = {}) {
  return normalizeRecord(raw, NATIVE_AUTH_STATUS_SCHEMA);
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
  return tokens.filter((t, idx) => idx === 0 || t !== tokens[idx - 1]).join(" ");
}

function extractNonNegativeByteField(source, keys) {
  if (!source || typeof source !== "object") return { known: false, bytes: 0 };
  for (const key of keys) {
    const raw = source[key];
    if (raw === undefined || raw === null || raw === "" || typeof raw === "boolean") continue;
    const num = Number(raw);
    if (Number.isFinite(num) && num >= 0) return { known: true, bytes: Math.trunc(num) };
  }
  return { known: false, bytes: 0 };
}

const MEMBER_USAGE_KEYS = [
  "usage_bytes", "usageBytes", "UsageBytes", "storage_used_bytes", "storageUsedBytes",
  "used_storage_bytes", "usedStorageBytes", "used_bytes", "usedBytes", "personal_used_bytes", "personalUsedBytes",
];

const POOL_USAGE_KEYS = [
  "storage_used_bytes", "storageUsedBytes", "StorageUsedBytes", "used_storage_bytes",
  "usedStorageBytes", "total_used_bytes", "totalUsedBytes",
];

export function normalizeFamilyMember(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const usageField = extractNonNegativeByteField(src, MEMBER_USAGE_KEYS);
  const explicitKnown = firstDefined(src, "usage_known", "usageKnown", "UsageKnown", "has_usage", "hasUsage");
  const usageKnown = explicitKnown !== undefined && explicitKnown !== null ? Boolean(explicitKnown) : usageField.known;
  const usageBytes = usageKnown ? usageField.bytes : 0;

  return normalizeRecord(src, {
    appleId: F.str("", "apple_id", "email"),
    memberKey: F.str(""),
    memberTag: F.trim("", "member_tag", "disambiguator", "email_tail").dual(),
    displayName: F.fn((v) => sanitizeFamilyDisplayName(v), "disambiguated_name", "display_name"),
    appleIdMasked: F.str(""),
    roleLabel: F.str(""),
    roleLabelEn: F.str(""),
    storageSource: F.fn(normalizeStorageSourceToken),
    dsid: F.str(""),
    isOrganizer: F.bool(false, "is_organizer", "organizer"),
    isSelf: F.bool(false, "is_self", "self"),
    isChild: F.bool(false, "is_child", "child"),
    ageClassification: F.str(""),
    storageParticipating: F.fn((v) => (v === undefined || v === null ? null : Boolean(v))),
    storageUsedBytes: () => usageBytes,
    storage_used_bytes: () => usageBytes,
    usageBytes: () => usageBytes,
    usage_bytes: () => usageBytes,
    usageKnown: () => usageKnown,
    status: F.nonEmpty("joined"),
    localAccountId: F.fn((v) => (v !== undefined && v !== null && Number(v) > 0 ? Number(v) : null)),
    localEmail: F.str(""),
    localName: F.str(""),
    localRole: F.str(""),
  });
}

function resolveNormalizedStorageSourceFields(raw = {}, fallbackSnapshot = null) {
  const member = Boolean(firstDefined(raw, "member", "Member") ?? fallbackSnapshot?.member);
  const organizer = Boolean(firstDefined(raw, "organizer", "Organizer") ?? fallbackSnapshot?.organizer);
  const storageParticipating = Boolean(
    firstDefined(raw, "storage_participating", "storageParticipating", "StorageParticipating") ?? fallbackSnapshot?.storageParticipating,
  );
  const storageAvailable = Boolean(
    firstDefined(raw, "storage_available", "storageAvailable", "StorageAvailable") ?? fallbackSnapshot?.storageAvailable,
  );
  const storageEnabled = Boolean(
    firstDefined(raw, "storage_enabled", "storageEnabled", "StorageEnabled") ?? fallbackSnapshot?.storageEnabled,
  );
  let storageSource = normalizeStorageSourceToken(
    firstDefined(raw, "storage_source", "storageSource", "StorageSource") || fallbackSnapshot?.storageSource || "",
  );
  if (!storageSource) {
    if (member && !organizer) storageSource = storageParticipating && storageEnabled ? "family" : "personal";
    else if (organizer && storageParticipating && storageEnabled) storageSource = "family";
  }
  const rawCanSwitch = firstDefined(raw, "can_switch_storage_source", "canSwitchStorageSource", "CanSwitchStorageSource");
  const canSwitchStorageSource =
    rawCanSwitch !== undefined && rawCanSwitch !== null
      ? Boolean(rawCanSwitch)
      : Boolean(fallbackSnapshot?.canSwitchStorageSource ?? (member && !organizer && (storageAvailable || storageEnabled || storageParticipating)));

  return {
    storageSource,
    storage_source: storageSource,
    storageSourceLabel: String(firstDefined(raw, "storage_source_label", "storageSourceLabel", "StorageSourceLabel") || fallbackSnapshot?.storageSourceLabel || ""),
    storageSourceLabelEn: String(firstDefined(raw, "storage_source_label_en", "storageSourceLabelEn", "StorageSourceLabelEN") || fallbackSnapshot?.storageSourceLabelEn || ""),
    canSwitchStorageSource,
    can_switch_storage_source: canSwitchStorageSource,
  };
}

const FAMILY_SNAPSHOT_SCHEMA = {
  checkedAt: F.isoDate(null),
  stale: F.bool(false),
  member: F.bool(false),
  organizer: F.bool(false),
  eligible: F.bool(false),
  eligibilityKnown: F.bool(false),
  membersCount: F.int(0),
  organizersCount: F.int(0),
  selfCount: F.int(0),
  childrenCount: F.int(0),
  invitationsCount: F.int(0),
  pendingCount: F.int(0),
  storageKnown: F.bool(false),
  storageParticipating: F.bool(false),
  storageAvailable: F.bool(false),
  storageEnabled: F.bool(false),
  storageBytes: F.fn((_v, src) => {
    const total = firstDefined(src, "storage_total_bytes", "storageTotalBytes", "StorageTotalBytes");
    const totalNum = Number(total);
    if (Number.isFinite(totalNum) && totalNum > 0) return Math.trunc(totalNum);
    const bytes = firstDefined(src, "storage_bytes", "storageBytes", "StorageBytes");
    const bytesNum = Number(bytes);
    return Number.isFinite(bytesNum) && bytesNum > 0 ? Math.trunc(bytesNum) : 0;
  }),
  membersAccountedBytes: F.int(0, "members_accounted_bytes", "known_members_used_bytes"),
  sharedOrUnattributedBytes: F.int(0, "shared_or_other_used_bytes", "shared_or_unattributed_bytes", "organizer_or_unattributed_bytes"),
  familyGroupKey: F.str("", "family_group_key", "organizer_dsid"),
  storageSharedService: F.bool(false),
  purchaseSharingKnown: F.bool(false),
  purchaseSharingEnabled: F.bool(false),
  locationSharingKnown: F.bool(false),
  locationSharingEnabled: F.bool(false),
  apsTokenUsed: F.bool(false),
  lastErrorCode: F.str(""),
  members: F.fn((v) => (Array.isArray(v) ? v.map(normalizeFamilyMember).filter((m) => m.appleId || m.displayName) : [])),
};

export function normalizeFamilySnapshot(raw) {
  if (!isPlainObject(raw)) return null;
  const poolUsedField = extractNonNegativeByteField(raw, POOL_USAGE_KEYS);
  const explicitKnown = firstDefined(raw, "storage_used_known", "storageUsedKnown", "StorageUsedKnown", "pool_used_known", "poolUsedKnown");
  const storageUsedKnown = explicitKnown !== undefined && explicitKnown !== null ? Boolean(explicitKnown) : poolUsedField.known;
  const storageUsedBytes = storageUsedKnown ? poolUsedField.bytes : 0;
  return {
    ...normalizeRecord(raw, FAMILY_SNAPSHOT_SCHEMA),
    storageUsedBytes,
    storageUsedKnown,
    storage_used_known: storageUsedKnown,
    ...resolveNormalizedStorageSourceFields(raw),
  };
}

export function normalizeAccountFamilyStatus(raw = {}) {
  const source = isPlainObject(raw) ? raw : {};
  const snapshot = normalizeFamilySnapshot(firstDefined(source, "snapshot", "Snapshot"));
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
    ...normalizeRecord(source, {
      accountId: F.raw(null),
      accountRole: F.lower(""),
      nativeStatus: F.nonEmpty("login_required"),
      capabilities: F.fn((v) => normalizeFamilyCapabilities(v)),
    }),
    ...sourceFields,
    snapshot,
  };
}

export function normalizeFamilyOverviewItem(raw = {}) {
  const source = isPlainObject(raw) ? raw : {};
  const snapshotRaw = firstDefined(source, "snapshot", "Snapshot");
  const nativeRaw = firstDefined(source, "native", "Native", "native_auth", "nativeAuth");
  const nativeObj = isPlainObject(nativeRaw) ? normalizeNativeAuthStatus(nativeRaw) : null;

  return normalizeRecord(source, {
    accountId: F.raw(undefined, "account_id", "id"),
    name: F.str("", "name", "account_name"),
    email: F.str("", "email", "account_email"),
    accountRole: F.fn(normalizeRoleValue),
    enabled: F.fn((v) => Boolean(v ?? true), "enabled", "account_enabled"),
    proxyEnabled: F.fn((v, src) => Boolean(v ?? src?.proxy?.enabled)),
    nativeStatus: F.fn((v) => String(v || nativeObj?.status || "login_required")),
    deviceProvisioned: F.fn((v) => Boolean(v ?? nativeObj?.deviceProvisioned)),
    hasApsCredential: F.fn((v) => Boolean(v ?? nativeObj?.hasApsCredential)),
    hasMmeToken: F.fn((v) => Boolean(v ?? nativeObj?.hasMmeToken)),
    hasFamilyToken: F.fn((v) => Boolean(v ?? nativeObj?.hasFamilyToken)),
    lastErrorCode: F.fn((v) => String(v || nativeObj?.lastErrorCode || "")),
    membershipStatus: F.str(""),
    familyMembershipStatus: F.lower("", "family_membership_status", "membership_status"),
    familyGroupKey: F.fn((v) => String(v || firstDefined(snapshotRaw, "family_group_key", "familyGroupKey", "FamilyGroupKey") || "").trim()),
    familyOrganizerAccountId: F.fn((v) => Number(v) || 0),
    familyOrganizerEmail: F.trim(""),
    familyMembersCount: F.fn((v) => Number(v) || 0),
    storeCurrency: F.str(""),
    storeFrontPrefix: F.str(""),
    region: F.str(""),
    regionLabel: F.str(""),
    marketCode: F.upper(""),
    marketLabel: F.trim(""),
    regionMismatchReason: F.str(""),
    blockReason: F.str(""),
    capabilities: F.fn((v) => normalizeFamilyCapabilities(v)),
    snapshot: () => normalizeFamilySnapshot(snapshotRaw),
  });
}

const FAMILY_CANDIDATE_SCHEMA = {
  accountId: F.raw(null),
  name: F.str(""),
  email: F.str(""),
  aliasCount: F.int(0),
  disabledAliasCount: F.int(0),
  accountRole: F.fn(normalizeRoleValue),
  nativeStatus: F.nonEmpty("login_required"),
  inFamily: F.bool(false),
  hasSavedPassword: F.bool(false),
  eligibleLocal: F.bool(false),
  ineligibleReason: F.str(""),
  storeCurrency: F.str(""),
  storeFrontPrefix: F.str(""),
  region: F.str(""),
  regionLabel: F.str(""),
  marketCode: F.upper(""),
  marketLabel: F.trim(""),
  checkCode: F.trim(""),
  regionMismatch: F.bool(false),
  regionMismatchReason: F.str(""),
  blockReason: F.str(""),
};

export function normalizeFamilyCandidate(raw = {}) {
  return normalizeRecord(raw, FAMILY_CANDIDATE_SCHEMA);
}

const FAMILY_CANDIDATE_LIVE_CHECK_SCHEMA = {
  targetAccountId: F.raw(null),
  regionCompatible: F.bool(true),
  isValidICloudAccount: F.bool(false, "is_valid_icloud_account"),
  termsAccepted: F.bool(false),
  skipPaymentVerification: F.bool(false),
  pvkEnabled: F.bool(false),
  sendInvitationOnly: F.bool(false),
  canAddDirect: F.bool(false),
  checkCode: F.trim(""),
  organizerMarketLabel: F.trim(""),
  targetMarketLabel: F.trim(""),
  reason: F.str(""),
};

export function normalizeFamilyCandidateLiveCheck(raw) {
  return isPlainObject(raw) ? normalizeRecord(raw, FAMILY_CANDIDATE_LIVE_CHECK_SCHEMA) : null;
}

const FAMILY_INVITATION_SCHEMA = {
  invitationId: F.str("", "invitation_id", "id"),
  organizerAccountId: F.raw(null),
  organizerEmail: F.str(""),
  targetAccountId: F.raw(null),
  targetEmail: F.str(""),
  status: F.nonEmpty("pending"),
  createdAt: F.isoDate(null),
  expiresAt: F.isoDate(null),
};

export function normalizeFamilyInvitation(raw = {}) {
  return normalizeRecord(raw, FAMILY_INVITATION_SCHEMA);
}

export function normalizeAddFamilyMemberResult(raw = {}) {
  const source = isPlainObject(raw) ? raw : {};
  return {
    ...normalizeUnifiedVerificationMeta(source),
    ...normalizeRecord(source, {
      status: F.str(""),
      challengeId: F.str(""),
      targetAccountId: F.raw(null),
      targetEmail: F.str(""),
      expiresAt: F.isoDate(null),
      organizerFamily: F.fn((v) => (v ? normalizeAccountFamilyStatus(v) : null)),
      targetStorageJoined: F.bool(false),
      targetStorageError: F.str(""),
    }),
  };
}
