import {
  PURE_HAN_RE,
  deriveFamilyPoolGroupKey,
  resolveMemberDisplayName,
  resolveMemberUsageInfo,
  sanitizeMemberNameCandidate,
} from "./familyMemberCore.js";

const MASK_COLLISION_SUFFIX_RE = /\[\w+\]@/i;
const PARENTHETICAL_TAG_RE = /[（(][^（）()]+[）)]/;

function extractMemberIdentity(member) {
  if (!member || typeof member !== "object") {
    return { acctId: 0, dsid: "", exactEmail: "", maskKey: "", strongKeys: [] };
  }
  const acctId = Number(member.localAccountId ?? member.local_account_id) || 0;
  const dsid = String(member.dsid ?? member.dsid_key ?? "").trim();
  const emailCandidates = [
    member.localEmail,
    member.local_email,
    member.appleId,
    member.apple_id,
    member.email,
  ]
    .map((v) => String(v || "").trim().toLowerCase())
    .filter(Boolean);
  const exactEmail = emailCandidates.find((v) => !v.includes("*")) || "";
  const strongKeys = [];
  if (acctId > 0) strongKeys.push(`acct:${acctId}`);
  if (dsid) strongKeys.push(`dsid:${dsid}`);
  if (exactEmail) strongKeys.push(`email:${exactEmail}`);

  const rawMaskedField = String(member.appleIdMasked ?? member.apple_id_masked ?? "").trim().toLowerCase();
  const fallbackMasked = emailCandidates.find((v) => v.includes("*")) || "";
  const hasCollisionSuffix = [...emailCandidates, rawMaskedField].some((v) => MASK_COLLISION_SUFFIX_RE.test(v));
  const masked = rawMaskedField || fallbackMasked;
  const isOrg = Boolean(member.isOrganizer || member.organizer);
  const maskKey =
    !hasCollisionSuffix && masked && masked.includes("*") && !MASK_COLLISION_SUFFIX_RE.test(masked)
      ? `mask:${masked}|org:${isOrg ? "1" : "0"}`
      : "";

  return { acctId, dsid, exactEmail, maskKey, strongKeys };
}

function pickCanonicalMemberName(existingName, candidateName, candidateIsSelf = false) {
  if (!existingName) return candidateName;
  if (!candidateName || existingName === candidateName) return existingName;
  if (PARENTHETICAL_TAG_RE.test(candidateName) && !PARENTHETICAL_TAG_RE.test(existingName)) return candidateName;
  if (
    PURE_HAN_RE.test(existingName) &&
    PURE_HAN_RE.test(candidateName) &&
    candidateName.length > existingName.length &&
    candidateName.includes(existingName)
  ) {
    return candidateName;
  }
  if (candidateIsSelf && candidateName.length >= 2 && !candidateName.includes("@") && !PARENTHETICAL_TAG_RE.test(existingName)) {
    return candidateName;
  }
  return existingName;
}

function resolveRowGroupBucketKey(row, rowIdx) {
  const snap = row?.snapshot;
  const derived = deriveFamilyPoolGroupKey(row);
  if (derived) return derived;
  const explicit = String(snap?.familyGroupKey || snap?.family_group_key || "").trim();
  if (explicit) return `fg:${explicit}`;
  const org = Array.isArray(snap?.members)
    ? snap.members.find((m) => m?.isOrganizer && (m.dsid || m.memberKey || m.appleId || m.email))
    : null;
  if (org) return `org:${org.dsid || org.memberKey || org.appleId || org.email}`;
  return `row:${rowIdx}`;
}

function enrichRowMemberIfSelf(member, row, rowEmail, rowNameClean, groupRowCount) {
  const mEmail = String(member?.localEmail || member?.appleId || member?.apple_id || member?.email || "").trim().toLowerCase();
  const isSelf = Boolean(
    member?.isSelf ||
      member?.self ||
      (row?.accountId && Number(member?.localAccountId ?? member?.local_account_id) === Number(row.accountId)) ||
      (rowEmail && mEmail && !mEmail.includes("*") && rowEmail === mEmail) ||
      (row?.snapshot?.organizer && member?.isOrganizer && groupRowCount === 1),
  );
  if (!isSelf) return { enriched: member, isSelf: false };
  return {
    isSelf: true,
    enriched: {
      ...member,
      localAccountId: member.localAccountId ?? (row?.accountId ? Number(row.accountId) : undefined),
      localEmail: member.localEmail || row?.email,
      localName: member.localName || rowNameClean || undefined,
    },
  };
}

function collectAmbiguousMaskKeys(groupRows) {
  const ambiguous = new Set();
  const maskStrongFingerprints = new Map();
  for (const row of groupRows) {
    const rowEmail = String(row?.email || "").trim().toLowerCase();
    const rowNameClean = sanitizeMemberNameCandidate(row?.name);
    const members = Array.isArray(row?.snapshot?.members) ? row.snapshot.members : [];
    const seenInRow = new Map();
    for (const rawMember of members) {
      const { enriched } = enrichRowMemberIfSelf(rawMember, row, rowEmail, rowNameClean, groupRows.length);
      const id = extractMemberIdentity(enriched);
      if (!id.maskKey) continue;
      const nextCount = (seenInRow.get(id.maskKey) || 0) + 1;
      seenInRow.set(id.maskKey, nextCount);
      if (nextCount > 1) ambiguous.add(id.maskKey);

      let fp = maskStrongFingerprints.get(id.maskKey);
      if (!fp) {
        fp = { acctIds: new Set(), dsids: new Set(), exactEmails: new Set() };
        maskStrongFingerprints.set(id.maskKey, fp);
      }
      if (id.acctId > 0) fp.acctIds.add(id.acctId);
      if (id.dsid) fp.dsids.add(id.dsid);
      if (id.exactEmail) fp.exactEmails.add(id.exactEmail);
      if (fp.acctIds.size > 1 || fp.dsids.size > 1 || fp.exactEmails.size > 1) {
        ambiguous.add(id.maskKey);
      }
    }
  }
  return ambiguous;
}

function isEntryCompatible(entry, identity, rowIdx, slotId) {
  if (!entry) return false;
  if (entry.rowSlots.has(rowIdx) && entry.rowSlots.get(rowIdx) !== slotId) return false;
  if (identity.acctId > 0 && entry.acctIds.size > 0 && !entry.acctIds.has(identity.acctId)) return false;
  if (identity.dsid && entry.dsids.size > 0 && !entry.dsids.has(identity.dsid)) return false;
  if (identity.exactEmail && entry.exactEmails.size > 0 && !entry.exactEmails.has(identity.exactEmail)) return false;
  return true;
}

export function reconcileFamilyOverviewItems(items) {
  if (!Array.isArray(items) || items.length === 0) return Array.isArray(items) ? items : [];
  const groupBuckets = new Map();
  items.forEach((row, idx) => {
    const snap = row?.snapshot;
    const members = Array.isArray(snap?.members) ? snap.members : [];
    const status = String(row?.familyMembershipStatus || row?.membershipStatus || "").trim().toLowerCase();
    const inFamily = status
      ? (status === "organizer" || status === "member")
      : Boolean(snap?.member || snap?.organizer);
    if (!inFamily || !members.length) return;
    const groupKey = resolveRowGroupBucketKey(row, idx);
    if (!groupBuckets.has(groupKey)) groupBuckets.set(groupKey, []);
    groupBuckets.get(groupKey).push(row);
  });

  for (const groupRows of groupBuckets.values()) {
    const ambiguousMaskKeys = collectAmbiguousMaskKeys(groupRows);
    const canonicalByKey = new Map();
    const boundEntries = new Map();
    const rowSelfEmails = new Map();
    for (const row of groupRows) {
      if (row?.accountId && row?.email) rowSelfEmails.set(Number(row.accountId), String(row.email).trim().toLowerCase());
    }

    groupRows.forEach((row, rowIdx) => {
      const rowEmail = String(row?.email || "").trim().toLowerCase();
      const rowNameClean = sanitizeMemberNameCandidate(row?.name);
      const members = Array.isArray(row?.snapshot?.members) ? row.snapshot.members : [];
      members.forEach((m, memberIdx) => {
        const slotId = String(m?.memberKey || m?.member_key || `${rowIdx}#${memberIdx}`);
        const { enriched, isSelf } = enrichRowMemberIfSelf(m, row, rowEmail, rowNameClean, groupRows.length);
        const identity = extractMemberIdentity(enriched);
        const matchKeys = [
          ...identity.strongKeys,
          ...(identity.maskKey && !ambiguousMaskKeys.has(identity.maskKey) ? [identity.maskKey] : []),
        ];

        let entry = null;
        for (const k of matchKeys) {
          const candidate = canonicalByKey.get(k);
          if (candidate && isEntryCompatible(candidate, identity, rowIdx, slotId)) {
            entry = candidate;
            break;
          }
        }
        if (!entry) {
          entry = {
            name: "",
            knownBytes: null,
            localEmail: "",
            acctIds: new Set(),
            dsids: new Set(),
            exactEmails: new Set(),
            rowSlots: new Map(),
          };
        }
        entry.rowSlots.set(rowIdx, slotId);
        if (identity.acctId > 0) entry.acctIds.add(identity.acctId);
        if (identity.dsid) entry.dsids.add(identity.dsid);
        if (identity.exactEmail) entry.exactEmails.add(identity.exactEmail);

        const name = pickCanonicalMemberName(resolveMemberDisplayName(enriched), isSelf ? rowNameClean : "", false);
        const usageInfo = resolveMemberUsageInfo(enriched, row.snapshot);
        entry.name = pickCanonicalMemberName(entry.name, name, isSelf);
        if (usageInfo.known && (entry.knownBytes === null || usageInfo.bytes > entry.knownBytes)) {
          entry.knownBytes = usageInfo.bytes;
        }
        if (identity.acctId > 0 && rowSelfEmails.has(identity.acctId)) {
          entry.localEmail = rowSelfEmails.get(identity.acctId);
        }
        for (const k of matchKeys) {
          if (!canonicalByKey.has(k)) canonicalByKey.set(k, entry);
        }
        boundEntries.set(`${rowIdx}:${memberIdx}`, entry);
      });
    });

    groupRows.forEach((row, rowIdx) => {
      const members = Array.isArray(row?.snapshot?.members) ? row.snapshot.members : [];
      row.snapshot.members = members.map((m, memberIdx) => {
        const entry = boundEntries.get(`${rowIdx}:${memberIdx}`);
        if (!entry) return m;
        const patch = { ...m };
        if (entry.name && !PARENTHETICAL_TAG_RE.test(String(patch.disambiguatedName || patch.disambiguated_name || ""))) {
          patch.displayName = entry.name;
          patch.fullName = entry.name;
        }
        if (entry.localEmail && !patch.localEmail) patch.localEmail = entry.localEmail;
        const curUsage = resolveMemberUsageInfo(patch, row.snapshot);
        if (!curUsage.known && entry.knownBytes !== null) {
          patch.storageUsedBytes = entry.knownBytes;
          patch.storage_used_bytes = entry.knownBytes;
          patch.usageKnown = true;
        }
        return patch;
      });
    });
  }
  return items;
}
