import { t, tt } from "../../i18n/index.js";

export function deriveFamilyPoolGroupKey(row) {
  const snap = row?.snapshot;
  if (!snap || (!snap.member && !snap.organizer) || !(Number(snap.storageBytes) > 0)) return "";
  const groupKey = snap.familyGroupKey || snap.family_group_key;
  if (groupKey) return `fg:${groupKey}`;
  const orgMember = Array.isArray(snap.members)
    ? snap.members.find((m) => m?.isOrganizer && (m.dsid || m.memberKey || m.localAccountId || m.appleId))
    : null;
  if (orgMember) return `org:${orgMember.dsid || orgMember.memberKey || orgMember.localAccountId || orgMember.appleId}`;
  if (snap.organizer && row?.accountId) return `org-acct:${row.accountId}`;
  const fallbackId = row?.accountId ?? row?.id ?? row?.email ?? "";
  return fallbackId ? `row:${fallbackId}` : `row:unknown:${snap.storageBytes}:${snap.membersCount || 0}`;
}

export function formatCapacity(bytes) {
  const value = Number(bytes) || 0;
  if (value <= 0) return "";
  const tib = 1024 ** 4;
  const gib = 1024 ** 3;
  const tbDec = 1000 ** 4;
  const gbDec = 1000 ** 3;
  if (value >= tib && value % tib === 0) return `${value / tib} TB`;
  if (value >= tbDec && value % tbDec === 0) return `${value / tbDec} TB`;
  if (value >= gib && value % gib === 0) return `${value / gib} GB`;
  if (value >= gbDec && value % gbDec === 0) return `${value / gbDec} GB`;
  if (value >= tib) {
    const amount = value / tib;
    return `${Number.isInteger(amount) ? amount : amount.toFixed(1)} TB`;
  }
  if (value >= gib) {
    const amount = value / gib;
    return `${Number.isInteger(amount) ? amount : amount.toFixed(1)} GB`;
  }
  if (value >= 1024 * 1024) {
    const mb = value / (1024 * 1024);
    return `${mb >= 10 ? Math.round(mb) : mb.toFixed(1)} MB`;
  }
  if (value >= 1024) return `${Math.round(value / 1024)} KB`;
  return `${Math.trunc(value)} B`;
}

const DIRTY_NAME_CHARS_RE = /[\u0000-\u001F\u007F-\u009F\u200B-\u200F\u202A-\u202E\u2060-\u206F\uFEFF\uFFFD]+/g;
const ASCII_NAME_PLACEHOLDERS = new Set(["none", "null", "nil", "n/a", "undefined", "-", "--"]);
const WHOLE_NAME_PLACEHOLDERS = new Set(["无", "无无", ...ASCII_NAME_PLACEHOLDERS]);
const SINGLE_HAN_RE = /^[\u4e00-\u9fff]$/;
export const PURE_HAN_RE = /^[\u4e00-\u9fff]+$/;

function cleanRawNameToken(raw) {
  return String(raw ?? "").replace(DIRTY_NAME_CHARS_RE, "").replace(/\s+/g, " ").trim();
}

function collapseDuplicateNameChars(text) {
  return String(text || "")
    .replace(/([^*.\d·])\1{2,}/gu, "$1")
    .replace(/^无{2,}(?=[\u4e00-\u9fff])/u, "无")
    .replace(/([\u4e00-\u9fff]{2,4})\1+/gu, "$1")
    .trim();
}

function mergeChineseNameParts(partA, partB) {
  if (!partA) return partB;
  if (!partB) return partA;
  if (partA === partB || partA.endsWith(partB)) return partA;
  if (partB.startsWith(partA)) return partB;
  if (partB.endsWith(partA) && partB.length > partA.length) return partB;
  if (partA.startsWith(partB) && partA.length > partB.length) return partA;
  return `${partA}${partB}`;
}

export function sanitizeMemberNameCandidate(raw) {
  const cleaned = cleanRawNameToken(raw);
  if (!cleaned || WHOLE_NAME_PLACEHOLDERS.has(cleaned.toLowerCase())) return "";
  const tokens = cleaned
    .split(" ")
    .map((tok) => tok.trim())
    .filter((tok) => tok && !ASCII_NAME_PLACEHOLDERS.has(tok.toLowerCase()));
  if (!tokens.length) return "";
  const deduped = tokens.filter((tok, idx) => idx === 0 || tok.toLowerCase() !== tokens[idx - 1].toLowerCase());
  const joined = deduped.every((tok) => PURE_HAN_RE.test(tok))
    ? deduped.reduce((acc, tok) => mergeChineseNameParts(acc, tok), "")
    : deduped.join(" ");
  const normalized = collapseDuplicateNameChars(joined);
  return !normalized || WHOLE_NAME_PLACEHOLDERS.has(normalized.toLowerCase()) ? "" : normalized;
}

function combineMemberFirstLastName(member) {
  const rawFirst = cleanRawNameToken(member?.first_name ?? member?.firstName ?? member?.given_name ?? member?.givenName);
  const rawLast = cleanRawNameToken(member?.last_name ?? member?.lastName ?? member?.family_name ?? member?.familyName);
  const first = ASCII_NAME_PLACEHOLDERS.has(rawFirst.toLowerCase()) ? "" : rawFirst;
  const last = ASCII_NAME_PLACEHOLDERS.has(rawLast.toLowerCase()) ? "" : rawLast;
  if (!first && !last) return "";
  if (!first) return sanitizeMemberNameCandidate(last);
  if (!last) return sanitizeMemberNameCandidate(first);
  if (PURE_HAN_RE.test(first) && PURE_HAN_RE.test(last)) {
    const merged = collapseDuplicateNameChars(mergeChineseNameParts(last, first));
    return WHOLE_NAME_PLACEHOLDERS.has(merged.toLowerCase()) ? "" : merged;
  }
  if (first.toLowerCase() === last.toLowerCase()) return sanitizeMemberNameCandidate(first);
  return sanitizeMemberNameCandidate(`${first} ${last}`);
}

function extractReadableEmailPrefix(email) {
  const raw = cleanRawNameToken(email);
  if (!raw) return "";
  const atIdx = raw.indexOf("@");
  const localPart = (atIdx > 0 ? raw.slice(0, atIdx) : raw).trim();
  return !localPart || localPart.includes("*") || localPart.length < 2 ? "" : localPart;
}

function extractEmailLocalHint(email) {
  const raw = cleanRawNameToken(email);
  if (!raw) return "";
  const atIdx = raw.indexOf("@");
  const localPart = (atIdx > 0 ? raw.slice(0, atIdx) : raw).trim();
  return localPart.length >= 2 ? localPart : "";
}

export function resolveMemberDisplayName(member) {
  if (!member || typeof member !== "object") return tt("家庭成员", "Member");
  const combinedFL = combineMemberFirstLastName(member);
  const rawCandidates = [
    member.disambiguated_name, member.disambiguatedName,
    member.full_name, member.fullName,
    member.display_name, member.displayName,
    member.local_name, member.localName,
    combinedFL, member.nickname, member.nickName, member.name,
  ];
  const validNames = [];
  for (const cand of rawCandidates) {
    const clean = sanitizeMemberNameCandidate(cand);
    if (clean && !validNames.includes(clean)) validNames.push(clean);
  }
  const email = cleanRawNameToken(
    member.localEmail || member.local_email || member.appleId || member.apple_id || member.email || member.appleIdMasked || member.apple_id_masked,
  );
  if (validNames.length > 0) {
    const withExplicitDisambig = validNames.find((n) => /[（(][^（）()]+[）)]/.test(n));
    if (withExplicitDisambig) return withExplicitDisambig;
    let primary = validNames[0];
    if (SINGLE_HAN_RE.test(primary)) {
      const richerContaining = validNames.find((n) => n.length >= 2 && n.includes(primary));
      if (richerContaining) return richerContaining;
      const richerAny = validNames.find((n) => n.length >= 2);
      if (richerAny) return richerAny;
      return extractReadableEmailPrefix(email) || primary;
    }
    if (PURE_HAN_RE.test(primary)) {
      const fullerHan = validNames.find(
        (n) => n !== primary && PURE_HAN_RE.test(n) && n.length > primary.length && n.length <= 6 && n.includes(primary),
      );
      if (fullerHan) primary = fullerHan;
    }
    return primary;
  }
  return email || tt("家庭成员", "Member");
}

export function resolveMemberPrimaryName(member) {
  return resolveMemberDisplayName(member);
}

function areNamesConfusable(nameA, nameB) {
  if (!nameA || !nameB) return false;
  if (nameA === nameB) return true;
  return Boolean(
    PURE_HAN_RE.test(nameA) &&
      PURE_HAN_RE.test(nameB) &&
      nameA.length >= 2 &&
      nameB.length >= 2 &&
      (nameA.startsWith(nameB) || nameB.startsWith(nameA)),
  );
}

const MEMBER_USAGE_BYTE_KEYS = Object.freeze([
  "storage_used_bytes", "storageUsedBytes", "used_bytes", "usedBytes",
  "usage_bytes", "usageBytes", "used_storage_bytes", "usedStorageBytes",
  "personal_used_bytes", "personalUsedBytes", "quotaUsedBytes", "memberUsedBytes", "member_used_bytes",
]);

function extractMemberUsageRawField(member) {
  if (!member || typeof member !== "object") return { hasValue: false, bytes: 0 };
  for (const key of MEMBER_USAGE_BYTE_KEYS) {
    const raw = member[key];
    if (raw === undefined || raw === null || raw === "") continue;
    const num = Number(raw);
    if (Number.isFinite(num) && num >= 0) return { hasValue: true, bytes: Math.trunc(num) };
  }
  return { hasValue: false, bytes: 0 };
}

export function resolveMemberUsageBytes(member) {
  return extractMemberUsageRawField(member).bytes;
}

export function resolveMemberDisambiguator(member, allMembers = [], index = 0) {
  if (!member || typeof member !== "object") return "";
  const explicitTag = String(member.memberTag || member.member_tag || "").trim();
  if (explicitTag) return explicitTag;
  const rawDisplay = resolveMemberPrimaryName(member);
  if (/[（(][^（）()]+[）)]/.test(rawDisplay)) return "";
  const primary = rawDisplay.toLowerCase();
  const list = Array.isArray(allMembers) ? allMembers : [];
  const confusablePeers = list.filter((peer) => peer && areNamesConfusable(primary, resolveMemberPrimaryName(peer).toLowerCase()));
  if (confusablePeers.length <= 1) return "";

  const emailCandidate = String(
    member.localEmail || member.local_email || member.appleId || member.apple_id || member.appleIdMasked || member.apple_id_masked || "",
  ).trim();
  const localHint = extractEmailLocalHint(emailCandidate);
  const peerHints = confusablePeers.map((p) =>
    extractEmailLocalHint(p.localEmail || p.local_email || p.appleId || p.apple_id || p.appleIdMasked || p.apple_id_masked || ""),
  );
  if (localHint && localHint.toLowerCase() !== primary && peerHints.filter((h) => h.toLowerCase() === localHint.toLowerCase()).length === 1) {
    return localHint;
  }
  const peerEmails = confusablePeers.map((p) => String(p.localEmail || p.appleId || p.appleIdMasked || "").trim());
  if (emailCandidate && emailCandidate.toLowerCase() !== primary && peerEmails.filter((e) => e === emailCandidate).length === 1) {
    return emailCandidate;
  }
  const localAcctId = Number(member.localAccountId ?? member.local_account_id) || 0;
  if (localAcctId > 0) return tt("账号 #{id}", "Acct #{id}", { id: localAcctId });
  const dsid = String(member.dsid || "").trim();
  if (dsid.length >= 4) {
    return localHint && localHint.toLowerCase() !== primary ? `${localHint} · ID ${dsid.slice(-4)}` : `ID ···${dsid.slice(-4)}`;
  }
  const mKey = String(member.memberKey || member.member_key || "").trim();
  if (mKey.length >= 4) return `#${mKey.slice(-4).toUpperCase()}`;
  return `#${index + 1}`;
}

const POOL_USED_BYTE_KEYS = Object.freeze([
  "storageUsedBytes", "storage_used_bytes",
  "total_used_bytes", "totalUsedBytes",
  "used_storage_bytes", "usedStorageBytes",
]);

const RAW_BACKEND_POOL_USED_KEYS = Object.freeze([
  "storage_used_bytes", "total_used_bytes", "used_storage_bytes",
]);

function extractPoolUsedRawField(snapshot, keys = POOL_USED_BYTE_KEYS) {
  if (!snapshot || typeof snapshot !== "object") return { hasValue: false, bytes: 0 };
  for (const key of keys) {
    const raw = snapshot[key];
    if (raw === undefined || raw === null || raw === "") continue;
    if (typeof raw === "boolean") continue;
    const num = Number(raw);
    if (Number.isFinite(num) && num >= 0) return { hasValue: true, bytes: Math.trunc(num) };
  }
  return { hasValue: false, bytes: 0 };
}

export function resolveQuotaAndPoolUsed(snapshotOrQuota) {
  if (typeof snapshotOrQuota === "number") {
    return {
      quotaBytes: Math.max(0, Number(snapshotOrQuota) || 0),
      poolUsedBytes: 0,
      poolUsedKnown: false,
    };
  }
  if (snapshotOrQuota && typeof snapshotOrQuota === "object") {
    const s = snapshotOrQuota;
    const quotaBytes = Math.max(
      0,
      Number(
        s.storageBytes ??
          s.storage_total_bytes ??
          s.storageTotalBytes ??
          s.storage_bytes ??
          s.total_bytes ??
          s.totalBytes ??
          s.quotaBytes,
      ) || 0,
    );
    const { bytes } = extractPoolUsedRawField(s);
    const explicitKnown =
      s.storageUsedKnown === true ||
      s.storage_used_known === true ||
      s.poolUsedKnown === true ||
      s.pool_used_known === true;
    const explicitUnknown =
      !explicitKnown &&
      (s.storageUsedKnown === false ||
        s.storage_used_known === false ||
        s.poolUsedKnown === false ||
        s.pool_used_known === false);
    const storageUnverified = s.storageKnown === false || s.storage_known === false;
    const rawBackendUsed = extractPoolUsedRawField(s, RAW_BACKEND_POOL_USED_KEYS);
    const poolUsedKnown = explicitKnown
      ? true
      : explicitUnknown
        ? false
        : bytes > 0 || (rawBackendUsed.hasValue && !storageUnverified);
    return {
      quotaBytes,
      poolUsedBytes: poolUsedKnown ? bytes : 0,
      poolUsedKnown,
    };
  }
  return { quotaBytes: 0, poolUsedBytes: 0, poolUsedKnown: false };
}

const PERSONAL_FREE_QUOTA_BYTES = 5 * 1024 * 1024 * 1024;

export function isPersonalStorageMember(member) {
  if (!member || member.isOrganizer || member.organizer) return false;
  const src = String(member.storageSource ?? member.storage_source ?? "").trim().toLowerCase();
  if (src === "personal" || src === "personal_free") return true;
  if (src === "family" || src === "family_shared") return false;
  return Boolean(
    member.uses_family_storage === false ||
      member.usesFamilyStorage === false ||
      member.storageParticipating === false ||
      member.storage_participating === false,
  );
}

export function resolveMemberUsageInfo(member, snapshotOrQuota = null) {
  const { hasValue, bytes } = extractMemberUsageRawField(member);
  const personalQuota = isPersonalStorageMember(member);
  const explicitText = String(member?.usageText ?? member?.usage_text ?? member?.usageLabel ?? "").trim();
  const explicitKnown = Boolean(
    member?.has_usage === true || member?.hasUsage === true || member?.usageKnown === true ||
      member?.usage_known === true,
  );
  const explicitUnknown =
    !explicitKnown &&
    Boolean(member?.has_usage === false || member?.hasUsage === false || member?.usageKnown === false || member?.usage_known === false);
  const known = Boolean(explicitKnown || bytes > 0 || explicitText || (hasValue && !explicitUnknown));
  const { quotaBytes: poolQuotaBytes, poolUsedBytes, poolUsedKnown } = resolveQuotaAndPoolUsed(snapshotOrQuota);
  const quotaBytes = personalQuota ? PERSONAL_FREE_QUOTA_BYTES : poolQuotaBytes;

  if (known) {
    const sharePercent = quotaBytes > 0 ? Math.min(100, Math.max(0, Number(((bytes / quotaBytes) * 100).toFixed(1)))) : 0;
    const meterPercent = quotaBytes > 0 ? (bytes > 0 ? Math.min(100, Math.max(2, (bytes / quotaBytes) * 100)) : 0) : 0;
    const shareLabel = quotaBytes > 0 ? (bytes > 0 && sharePercent < 0.1 ? "<0.1%" : `${sharePercent}%`) : "";
    if (bytes > 0) {
      const formatted = formatCapacity(bytes) || "0 MB";
      const usageText = personalQuota
        ? tt("个人空间已用 {used}", "Personal used {used}", { used: formatted })
        : t("accountsSec.family.memberUsageFmt", { used: formatted }, tt("已用 {used}", "Used {used}", { used: formatted }));
      return {
        bytes, known: true, isZero: false, usesPersonalQuota: personalQuota,
        shortText: personalQuota ? tt("个人 {used}", "Personal {used}", { used: formatted }) : formatted,
        text: usageText, quotaBytes, sharePercent, meterPercent, shareLabel, showMeter: quotaBytes > 0, tagType: "info",
      };
    }
    if (explicitText) {
      return {
        bytes: 0, known: true, isZero: true, usesPersonalQuota: personalQuota,
        shortText: explicitText, text: explicitText, quotaBytes, sharePercent: 0, meterPercent: 0,
        shareLabel, showMeter: quotaBytes > 0, tagType: "info",
      };
    }
    return {
      bytes: 0, known: true, isZero: true, usesPersonalQuota: personalQuota,
      shortText: "0 MB",
      text: personalQuota ? tt("个人空间已用 0 MB", "Personal used 0 MB") : tt("已用 0 MB", "Used 0 MB"),
      quotaBytes, sharePercent: 0, meterPercent: 0,
      shareLabel: quotaBytes > 0 ? "0%" : "", showMeter: quotaBytes > 0, tagType: "info",
    };
  }

  const fallbackText = personalQuota
    ? tt("使用个人免费 5 GB", "Using personal 5 GB")
    : poolUsedKnown && poolUsedBytes > 0
      ? tt("共享池已用 {total}（未拆分个人）", "Pool used {total} (no per-member split)", { total: formatCapacity(poolUsedBytes) || "0 MB" })
      : tt("未返回个人用量", "Usage unavailable");
  return {
    bytes: 0, known: false, isZero: false, usesPersonalQuota: personalQuota,
    shortText: "", text: fallbackText, quotaBytes, sharePercent: 0, meterPercent: 0, shareLabel: "", showMeter: false, tagType: "info",
  };
}

const MEMBER_REMAINING_BYTE_KEYS = Object.freeze([
  "remaining_bytes", "remainingBytes",
  "storage_available_bytes", "storageAvailableBytes",
  "available_bytes", "availableBytes",
]);

function extractMemberRemainingRawField(member) {
  if (!member || typeof member !== "object") return { hasValue: false, bytes: 0 };
  for (const key of MEMBER_REMAINING_BYTE_KEYS) {
    const raw = member[key];
    if (raw === undefined || raw === null || raw === "") continue;
    const num = Number(raw);
    if (Number.isFinite(num) && num >= 0) return { hasValue: true, bytes: Math.trunc(num) };
  }
  return { hasValue: false, bytes: 0 };
}

export function resolveMemberEmailLabel(member, fallbackEmail = "") {
  if (!member || typeof member !== "object") {
    return cleanRawNameToken(fallbackEmail) || "-";
  }
  const candidates = [
    member.localEmail,
    member.local_email,
    member.appleId,
    member.apple_id,
    member.email,
  ]
    .map((v) => cleanRawNameToken(v))
    .filter(Boolean);
  const exactEmail = candidates.find((v) => !v.includes("*"));
  if (exactEmail) return exactEmail;
  const selfFallback = (member.isSelf || member.self) ? cleanRawNameToken(fallbackEmail) : "";
  if (selfFallback) return selfFallback;
  const masked =
    candidates[0] ||
    cleanRawNameToken(member.appleIdMasked || member.apple_id_masked);
  if (masked) return masked;
  return resolveMemberDisplayName(member) || "-";
}

export function resolveMemberStorageMode(member, snapshot = null) {
  const src = String(member?.storageSource ?? member?.storage_source ?? "").trim().toLowerCase();
  let mode = "unknown";
  if (src === "personal" || src === "personal_free") {
    mode = "personal";
  } else if (src === "family" || src === "family_shared") {
    mode = "shared";
  } else if (
    member?.storageParticipating === false ||
    member?.storage_participating === false ||
    member?.uses_family_storage === false ||
    member?.usesFamilyStorage === false
  ) {
    mode = "personal";
  } else if (
    member?.storageParticipating === true ||
    member?.storage_participating === true ||
    member?.uses_family_storage === true ||
    member?.usesFamilyStorage === true
  ) {
    mode = "shared";
  } else if (member?.isOrganizer || member?.organizer) {
    if (snapshot?.storageEnabled && snapshot?.storageParticipating !== false) {
      mode = "shared";
    } else if (snapshot?.storageEnabled === false || snapshot?.storageKnown) {
      mode = "personal";
    }
  } else if (snapshot?.storageEnabled === true || snapshot?.storage_enabled === true) {
    mode = "shared";
  } else if (snapshot?.storageEnabled === false || snapshot?.storage_enabled === false) {
    mode = "personal";
  }

  if (mode === "shared") {
    return { mode, label: tt("共享空间", "Shared"), tagType: "success" };
  }
  if (mode === "personal") {
    return { mode, label: tt("个人空间", "Personal"), tagType: "info" };
  }
  return { mode: "unknown", label: tt("未知", "Unknown"), tagType: "info" };
}

export function resolveMemberRemainingCapacity(member, snapshot = null) {
  const explicit = extractMemberRemainingRawField(member);
  if (explicit.hasValue) {
    const shortText = explicit.bytes === 0 ? "0 MB" : (formatCapacity(explicit.bytes) || "0 MB");
    return {
      known: true,
      bytes: explicit.bytes,
      shortText,
      text: tt("剩余 {cap}", "{cap} left", { cap: shortText }),
    };
  }

  const { mode } = resolveMemberStorageMode(member, snapshot);
  if (mode === "shared") {
    const { quotaBytes, poolUsedBytes, poolUsedKnown } = resolveQuotaAndPoolUsed(snapshot);
    if (quotaBytes > 0 && poolUsedKnown) {
      const remaining = Math.max(0, quotaBytes - poolUsedBytes);
      const shortText = remaining === 0 ? "0 MB" : (formatCapacity(remaining) || "0 MB");
      return {
        known: true,
        bytes: remaining,
        shortText,
        text: tt("剩余 {cap}", "{cap} left", { cap: shortText }),
      };
    }
    if (quotaBytes > 0) {
      const unknownLabel = tt("余量未知", "Remaining unknown");
      return { known: false, bytes: null, shortText: unknownLabel, text: unknownLabel };
    }
    return { known: false, bytes: null, shortText: "-", text: "-" };
  }

  if (mode === "personal") {
    const personalQuota =
      Number(member?.storageTotalBytes ?? member?.storage_total_bytes ?? member?.quotaBytes) ||
      PERSONAL_FREE_QUOTA_BYTES;
    const usageInfo = resolveMemberUsageInfo(member, snapshot);
    if (usageInfo.known) {
      const remaining = Math.max(0, personalQuota - usageInfo.bytes);
      const shortText = remaining === 0 ? "0 MB" : (formatCapacity(remaining) || "0 MB");
      return {
        known: true,
        bytes: remaining,
        shortText,
        text: tt("剩余 {cap}", "{cap} left", { cap: shortText }),
      };
    }
    return { known: false, bytes: null, shortText: "-", text: "-" };
  }

  return { known: false, bytes: null, shortText: "-", text: "-" };
}
