import { apiRequest } from "../client.js";
import { firstDefined, listFrom } from "../helpers.js";
import { isPlainObject } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";
import { normalizeUnifiedVerificationMeta } from "./shared.js";

function resolveMutationOptions(optionsOrCsrf = {}) {
  if (typeof optionsOrCsrf === "string") return { csrfToken: optionsOrCsrf, signal: undefined };
  if (optionsOrCsrf && typeof optionsOrCsrf === "object") {
    return { csrfToken: String(optionsOrCsrf.csrfToken || ""), signal: optionsOrCsrf.signal };
  }
  return { csrfToken: "", signal: undefined };
}

export function normalizeICloudAddressDraft(raw) {
  const trimmed = String(raw ?? "").trim().toLowerCase();
  if (!trimmed) return "";
  return trimmed.includes("@") ? trimmed : `${trimmed}@icloud.com`;
}

export function normalizeICloudMailSuggestion(raw = {}) {
  if (typeof raw === "string") return { patternId: "", pattern_id: "", email: raw.trim() };
  return normalizeRecord(raw, {
    patternId: F.trim("", "pattern_id", "id").dual(),
    email: F.trim("", "email", "address"),
  });
}

export function normalizeHMEForwardingTarget(raw = {}, selfContext = {}) {
  const selfOriginal = String(selfContext?.accountEmail || "").trim().toLowerCase();
  const selfLogin = String(selfContext?.appleLoginId || "").trim().toLowerCase();
  const selfICloud = String(selfContext?.icloudEmail || "").trim().toLowerCase();
  const inferKind = (addr) => {
    const lower = String(addr || "").trim().toLowerCase();
    if (!lower) return "other_email";
    if ((lower === selfOriginal || lower === selfLogin) && (lower !== selfICloud || selfOriginal === selfICloud)) {
      return "original_email";
    }
    return selfICloud && lower === selfICloud ? "icloud_email" : "other_email";
  };
  if (typeof raw === "string") {
    const email = raw.trim();
    return { email, kind: inferKind(email), selected: false };
  }
  return normalizeRecord(raw, {
    email: F.trim("", "email", "address"),
    kind: F.fn((v, _s, out) => String(v ?? "").trim() || inferKind(out.email), "kind", "type"),
    selected: F.bool(false, "selected", "active"),
  });
}

export function normalizeICloudMailSetup(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const verificationMeta = normalizeUnifiedVerificationMeta(src);
  const rec = normalizeRecord(src, {
    status: F.trim(""),
    autoVerified: F.bool(false).dual(),
    accountId: F.int(0).dual(),
    accountEmail: F.trim("").dual(),
    appleLoginId: F.fn((v, _s, out) => String(v ?? out.accountEmail).trim()).dual(),
    region: F.nonEmpty("global"),
    icloudActivated: F.bool(false).dual(),
    termsAccepted: F.bool(false).dual(),
    termsUpdateNeeded: F.bool(false).dual(),
    createdEmail: F.trim("").dual(),
    icloudEmail: F.fn((v, _s, out) => String(v ?? "").trim() || out.createdEmail).dual(),
    hasICloudMailbox: F.fn((v, _s, out) => (v !== undefined ? Boolean(v) : Boolean(out.icloudEmail)), "has_icloud_mailbox", "hasIcloudMailbox"),
    transport: F.trim(""),
    localCodeEligible: F.bool(false).dual(),
    savedCredentialsReady: F.bool(false).dual(),
    suggestions: () => listFrom(src, "suggestions", "Suggestions").map(normalizeICloudMailSuggestion).filter((i) => Boolean(i.email)),
    familySharedStorageActive: F.bool(false).dual(),
    hmeAvailable: F.bool(false).dual(),
    hmeTargets: (_s, out) =>
      listFrom(src, "hme_targets", "hmeTargets", "HMETargets", "targets")
        .map((item) => normalizeHMEForwardingTarget(item, { accountEmail: out.accountEmail, appleLoginId: out.appleLoginId, icloudEmail: out.icloudEmail }))
        .filter((i) => Boolean(i.email)),
    hmeSelectedForwardTo: F.fn(
      (v, _s, out) => String(v ?? "").trim() || out.hmeTargets.find((i) => i.selected)?.email || "",
      "hme_selected_forward_to",
      "selected_forward_to",
    ).dual(),
    hmeTargetsComplete: F.bool(false, "hme_targets_complete", "complete"),
    mailCreationState: F.str(""),
    candidateEmail: F.trim(""),
    hmeForwardStatus: F.str(""),
    hmeForwardTarget: F.trim(""),
    hmeForwardSyncPending: F.bool(false).dual(),
    hmeForwardSyncWarning: F.trim("").dual(),
    challengeId: F.trim("").dual(),
    phoneId: F.int(0, "phone_id", "selected_phone_id").dual(),
  });
  return {
    ...rec,
    hasIcloudMailbox: rec.hasICloudMailbox,
    has_icloud_mailbox: rec.hasICloudMailbox,
    hme_targets: rec.hmeTargets,
    phones: verificationMeta.trustedPhones,
    ...verificationMeta,
  };
}

export function normalizeICloudMailAvailability(raw = {}) {
  return normalizeRecord(raw, {
    email: F.trim(""),
    localPart: F.fn((v, _s, out) => String(v ?? (out.email.includes("@") ? out.email.split("@")[0] : out.email)).trim()).dual(),
    validFormat: F.fn((v, _s, out) => (v !== undefined ? Boolean(v) : Boolean(out.email))).dual(),
    available: F.bool(false),
    reason: F.trim("", "reason", "message"),
  });
}

export function normalizeAccountHMEForwarding(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  return normalizeRecord(src, {
    accountId: F.int(0).dual(),
    accountEmail: F.trim("").dual(),
    appleLoginId: F.trim(""),
    hmeForwardStatus: F.str(""),
    hmeForwardTarget: F.trim(""),
    icloudEmail: F.trim("").dual(),
    familySharedStorageActive: F.bool(false).dual(),
    hmeAvailable: F.bool(false).dual(),
    selectedForwardTo: F.fn((v, _s, out) => {
      const explicit = String(v ?? "").trim();
      if (explicit) return explicit;
      const list = listFrom(src, "targets", "Targets", "hme_targets", "hmeTargets")
        .map((item) => normalizeHMEForwardingTarget(item, { accountEmail: out.accountEmail, appleLoginId: out.appleLoginId, icloudEmail: out.icloudEmail }))
        .filter((i) => Boolean(i.email));
      return list.find((i) => i.selected)?.email || "";
    }, "selected_forward_to", "hme_selected_forward_to", "forward_to").dual(),
    targets: (_s, out) =>
      listFrom(src, "targets", "Targets", "hme_targets", "hmeTargets")
        .map((item) => normalizeHMEForwardingTarget(item, { accountEmail: out.accountEmail, appleLoginId: out.appleLoginId, icloudEmail: out.icloudEmail }))
        .filter((i) => Boolean(i.email))
        .map((item) => ({
          ...item,
          selected: out.selectedForwardTo ? item.email.toLowerCase() === out.selectedForwardTo.toLowerCase() : item.selected,
        })),
    hmeTargetsComplete: F.bool(false, "complete", "hme_targets_complete"),
  });
}

export async function getICloudMailSetup(accountId, { refresh = false, signal } = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/icloud-mail/setup?refresh=${refresh ? "true" : "false"}`, {
    method: "GET", signal, bypassCache: Boolean(refresh),
  });
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function activateICloudMailSetup(accountId, payload = {}, options = {}) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const src = payload && typeof payload === "object" ? payload : {};
  const body = {};
  if (src.password !== undefined && src.password !== "") body.password = String(src.password);
  const useSaved = firstDefined(src, "use_saved_credentials", "useSavedCredentials");
  if (useSaved !== undefined) body.use_saved_credentials = Boolean(useSaved);
  const useLocalCode = firstDefined(src, "use_local_device_code", "useLocalDeviceCode");
  if (useLocalCode !== undefined) body.use_local_device_code = Boolean(useLocalCode);
  if (src.locale !== undefined && String(src.locale).trim()) body.locale = String(src.locale).trim();

  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/icloud-mail/activate`, { method: "POST", body, csrfToken, signal });
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function verifyICloudMailActivation(accountId, payload = {}, options = {}) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const src = payload && typeof payload === "object" ? payload : {};
  const body = {};
  const action = firstDefined(src, "action", "Action");
  if (action !== undefined && String(action).trim()) body.action = String(action).trim();
  if (src.code !== undefined && String(src.code).trim() !== "") body.code = String(src.code).trim();
  if (src.method !== undefined && String(src.method).trim() !== "") body.method = String(src.method).trim();
  const phoneId = firstDefined(src, "phone_id", "phoneId");
  if (phoneId !== undefined && phoneId !== null && phoneId !== "" && Number.isFinite(Number(phoneId))) {
    body.phone_id = Math.trunc(Number(phoneId));
  }
  if (src.locale !== undefined && String(src.locale).trim()) body.locale = String(src.locale).trim();
  const challengeId = firstDefined(src, "challenge_id", "challengeId");
  if (challengeId !== undefined && String(challengeId).trim()) body.challenge_id = String(challengeId).trim();

  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/icloud-mail/activate/verify`, { method: "POST", body, csrfToken, signal });
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function checkICloudMailAvailability(accountId, email, options = {}) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const rawEmail = email && typeof email === "object" ? firstDefined(email, "email", "Email") ?? "" : email ?? "";
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/icloud-mail/check-availability`, {
    method: "POST", body: { email: String(rawEmail).trim() }, csrfToken, signal,
  });
  return normalizeICloudMailAvailability(data?.data || data || {});
}

export async function createICloudMailAddress(accountId, payload = {}, options = {}) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const src = typeof payload === "string" ? { email: payload } : payload && typeof payload === "object" ? payload : {};
  const body = { email: String(firstDefined(src, "email", "Email") ?? "").trim() };
  const patternId = firstDefined(src, "pattern_id", "patternId");
  if (patternId !== undefined && String(patternId).trim() !== "") body.pattern_id = String(patternId).trim();
  const setForward = firstDefined(src, "set_as_hme_forward_to", "setAsHmeForwardTo", "setAsHMEForwardTo");
  if (setForward !== undefined) body.set_as_hme_forward_to = Boolean(setForward);

  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/icloud-mail/create`, { method: "POST", body, csrfToken, signal });
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function getAccountHMEForwarding(accountId, { refresh = false, bypassCache = false, signal } = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/hme-forwarding?refresh=${refresh ? "true" : "false"}`, {
    method: "GET", signal, bypassCache: Boolean(refresh || bypassCache),
  });
  return normalizeAccountHMEForwarding(data?.data || data || {});
}

export async function updateAccountHMEForwarding(accountId, targetEmail, options = {}) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const resolved = targetEmail && typeof targetEmail === "object"
    ? firstDefined(targetEmail, "target_email", "targetEmail", "email") ?? ""
    : targetEmail ?? "";
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/hme-forwarding`, {
    method: "POST", body: { target_email: String(resolved).trim() }, csrfToken, signal,
  });
  return normalizeAccountHMEForwarding(data?.data || data || {});
}
