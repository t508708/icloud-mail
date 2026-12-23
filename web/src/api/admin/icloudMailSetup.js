import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { normalizeUnifiedVerificationMeta } from "./shared.js";

function resolveMutationOptions(optionsOrCsrf = {}) {
  if (typeof optionsOrCsrf === "string") {
    return { csrfToken: optionsOrCsrf, signal: undefined };
  }
  if (optionsOrCsrf && typeof optionsOrCsrf === "object") {
    return {
      csrfToken: String(optionsOrCsrf.csrfToken || ""),
      signal: optionsOrCsrf.signal,
    };
  }
  return { csrfToken: "", signal: undefined };
}

export function normalizeICloudAddressDraft(raw) {
  const trimmed = String(raw ?? "").trim().toLowerCase();
  if (!trimmed) return "";
  if (trimmed.includes("@")) return trimmed;
  return `${trimmed}@icloud.com`;
}

export function normalizeICloudMailSuggestion(raw = {}) {
  if (typeof raw === "string") {
    const email = raw.trim();
    return { patternId: "", pattern_id: "", email };
  }
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const patternId = String(
    firstDefined(src, "pattern_id", "patternId", "PatternID", "id") ?? "",
  ).trim();
  const email = String(
    firstDefined(src, "email", "Email", "address", "Address") ?? "",
  ).trim();
  return {
    patternId,
    pattern_id: patternId,
    email,
  };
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
    if (selfICloud && lower === selfICloud) return "icloud_email";
    return "other_email";
  };
  if (typeof raw === "string") {
    const email = raw.trim();
    return {
      email,
      kind: inferKind(email),
      selected: false,
    };
  }
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const email = String(
    firstDefined(src, "email", "Email", "address", "Address") ?? "",
  ).trim();
  const rawKind = String(
    firstDefined(src, "kind", "Kind", "type", "Type") ?? "",
  ).trim();
  const kind = rawKind || inferKind(email);
  const selected = Boolean(firstDefined(src, "selected", "Selected", "active", "Active"));
  return {
    email,
    kind,
    selected,
  };
}

export function normalizeICloudMailSetup(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const verificationMeta = normalizeUnifiedVerificationMeta(src);

  const accountId = integerAtLeast(
    firstDefined(src, "account_id", "accountId", "AccountID"),
    0,
    0,
  );
  const accountEmail = String(
    firstDefined(src, "account_email", "accountEmail", "AccountEmail") ?? "",
  ).trim();
  const appleLoginId = String(
    firstDefined(src, "apple_login_id", "appleLoginId", "AppleLoginID") ?? accountEmail,
  ).trim();
  const region = String(
    firstDefined(src, "region", "Region") ?? "global",
  ).trim() || "global";
  const status = String(
    firstDefined(src, "status", "Status") ?? "",
  ).trim();

  const icloudActivated = Boolean(
    firstDefined(src, "icloud_activated", "icloudActivated", "ICloudActivated"),
  );
  const termsAccepted = Boolean(
    firstDefined(src, "terms_accepted", "termsAccepted", "TermsAccepted"),
  );
  const termsUpdateNeeded = Boolean(
    firstDefined(src, "terms_update_needed", "termsUpdateNeeded", "TermsUpdateNeeded"),
  );
  const icloudEmail = String(
    firstDefined(src, "icloud_email", "icloudEmail", "ICloudEmail") ?? "",
  ).trim();
  const createdEmail = String(
    firstDefined(src, "created_email", "createdEmail", "CreatedEmail") ?? "",
  ).trim();
  const hasICloudMailboxRaw = firstDefined(
    src,
    "has_icloud_mailbox",
    "hasICloudMailbox",
    "hasIcloudMailbox",
    "HasICloudMailbox",
  );
  const hasICloudMailbox =
    hasICloudMailboxRaw !== undefined ? Boolean(hasICloudMailboxRaw) : Boolean(icloudEmail || createdEmail);
  const resolvedICloudEmail = icloudEmail || createdEmail;

  const transport = String(
    firstDefined(src, "transport", "Transport") ?? "",
  ).trim();
  const localCodeEligible = Boolean(
    firstDefined(src, "local_code_eligible", "localCodeEligible", "LocalCodeEligible"),
  );
  const savedCredentialsReady = Boolean(
    firstDefined(
      src,
      "saved_credentials_ready",
      "savedCredentialsReady",
      "SavedCredentialsReady",
    ),
  );
  const autoVerified = Boolean(
    firstDefined(src, "auto_verified", "autoVerified", "AutoVerified"),
  );

  const suggestions = listFrom(src, "suggestions", "Suggestions")
    .map(normalizeICloudMailSuggestion)
    .filter((item) => Boolean(item.email));

  const familySharedStorageActive = Boolean(
    firstDefined(
      src,
      "family_shared_storage_active",
      "familySharedStorageActive",
      "FamilySharedStorageActive",
    ),
  );
  const hmeAvailable = Boolean(
    firstDefined(src, "hme_available", "hmeAvailable", "HMEAvailable"),
  );
  const hmeTargets = listFrom(src, "hme_targets", "hmeTargets", "HMETargets", "targets")
    .map((item) =>
      normalizeHMEForwardingTarget(item, {
        accountEmail,
        appleLoginId,
        icloudEmail: resolvedICloudEmail,
      }),
    )
    .filter((item) => Boolean(item.email));
  const hmeForwardSyncPending = Boolean(
    firstDefined(
      src,
      "hme_forward_sync_pending",
      "hmeForwardSyncPending",
      "HMEForwardSyncPending",
    ),
  );
  const hmeForwardSyncWarning = String(
    firstDefined(
      src,
      "hme_forward_sync_warning",
      "hmeForwardSyncWarning",
      "HMEForwardSyncWarning",
    ) ?? "",
  ).trim();
  const explicitSelectedForwardTo = String(
    firstDefined(
      src,
      "hme_selected_forward_to",
      "hmeSelectedForwardTo",
      "HMESelectedForwardTo",
      "selected_forward_to",
      "selectedForwardTo",
    ) ?? "",
  ).trim();
  const hmeSelectedForwardTo =
    explicitSelectedForwardTo ||
    hmeTargets.find((item) => item.selected)?.email ||
    "";

  const phoneIdRaw = firstDefined(
    src,
    "phone_id",
    "phoneId",
    "PhoneID",
    "selected_phone_id",
    "selectedPhoneId",
  );
  const phoneId = integerAtLeast(phoneIdRaw, 0, 0);
  const challengeId = String(
    firstDefined(src, "challenge_id", "challengeId", "ChallengeID") ?? "",
  ).trim();

  return {
    status,
    autoVerified,
    auto_verified: autoVerified,
    accountId,
    account_id: accountId,
    accountEmail,
    account_email: accountEmail,
    appleLoginId,
    apple_login_id: appleLoginId,
    region,
    icloudActivated,
    icloud_activated: icloudActivated,
    termsAccepted,
    terms_accepted: termsAccepted,
    termsUpdateNeeded,
    terms_update_needed: termsUpdateNeeded,
    hasICloudMailbox,
    hasIcloudMailbox: hasICloudMailbox,
    has_icloud_mailbox: hasICloudMailbox,
    icloudEmail: resolvedICloudEmail,
    icloud_email: resolvedICloudEmail,
    createdEmail,
    created_email: createdEmail,
    transport,
    localCodeEligible,
    local_code_eligible: localCodeEligible,
    savedCredentialsReady,
    saved_credentials_ready: savedCredentialsReady,
    suggestions,
    familySharedStorageActive,
    family_shared_storage_active: familySharedStorageActive,
    hmeAvailable,
    hme_available: hmeAvailable,
    hmeSelectedForwardTo,
    hme_selected_forward_to: hmeSelectedForwardTo,
    hmeTargets,
    hme_targets: hmeTargets,
    hmeTargetsComplete: Boolean(firstDefined(src, "hme_targets_complete", "hmeTargetsComplete", "complete")),
    mailCreationState: String(firstDefined(src, "mail_creation_state", "mailCreationState") || ""),
    candidateEmail: String(firstDefined(src, "candidate_email", "candidateEmail") || "").trim(),
    hmeForwardStatus: String(firstDefined(src, "hme_forward_status", "hmeForwardStatus") || ""),
    hmeForwardTarget: String(firstDefined(src, "hme_forward_target", "hmeForwardTarget") || "").trim(),
    hmeForwardSyncPending,
    hme_forward_sync_pending: hmeForwardSyncPending,
    hmeForwardSyncWarning,
    hme_forward_sync_warning: hmeForwardSyncWarning,
    challengeId,
    challenge_id: challengeId,
    phoneId,
    phone_id: phoneId,
    phones: verificationMeta.trustedPhones,
    ...verificationMeta,
  };
}

export function normalizeICloudMailAvailability(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const email = String(firstDefined(src, "email", "Email") ?? "").trim();
  const localPart = String(
    firstDefined(src, "local_part", "localPart", "LocalPart") ??
      (email.includes("@") ? email.split("@")[0] : email),
  ).trim();
  const validFormatRaw = firstDefined(src, "valid_format", "validFormat", "ValidFormat");
  const validFormat = validFormatRaw !== undefined ? Boolean(validFormatRaw) : Boolean(email);
  const available = Boolean(firstDefined(src, "available", "Available"));
  const reason = String(
    firstDefined(src, "reason", "Reason", "message", "Message") ?? "",
  ).trim();

  return {
    email,
    localPart,
    local_part: localPart,
    validFormat,
    valid_format: validFormat,
    available,
    reason,
  };
}

export function normalizeAccountHMEForwarding(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const appleLoginId = String(firstDefined(src, "apple_login_id", "appleLoginId") || "").trim();
  const accountId = integerAtLeast(
    firstDefined(src, "account_id", "accountId", "AccountID"),
    0,
    0,
  );
  const accountEmail = String(
    firstDefined(src, "account_email", "accountEmail", "AccountEmail") ?? "",
  ).trim();
  const icloudEmail = String(
    firstDefined(src, "icloud_email", "icloudEmail", "ICloudEmail") ?? "",
  ).trim();
  const familySharedStorageActive = Boolean(
    firstDefined(
      src,
      "family_shared_storage_active",
      "familySharedStorageActive",
      "FamilySharedStorageActive",
    ),
  );
  const hmeAvailable = Boolean(
    firstDefined(src, "hme_available", "hmeAvailable", "HMEAvailable"),
  );
  const targets = listFrom(src, "targets", "Targets", "hme_targets", "hmeTargets")
    .map((item) =>
      normalizeHMEForwardingTarget(item, {
        accountEmail,
        appleLoginId,
        icloudEmail,
      }),
    )
    .filter((item) => Boolean(item.email));
  const explicitSelected = String(
    firstDefined(
      src,
      "selected_forward_to",
      "selectedForwardTo",
      "SelectedForwardTo",
      "hme_selected_forward_to",
      "hmeSelectedForwardTo",
      "forward_to",
      "forwardTo",
    ) ?? "",
  ).trim();
  const selectedForwardTo =
    explicitSelected || targets.find((item) => item.selected)?.email || "";

  const normalizedTargets = targets.map((item) => ({
    ...item,
    selected: selectedForwardTo
      ? item.email.toLowerCase() === selectedForwardTo.toLowerCase()
      : item.selected,
  }));

  return {
    accountId,
    account_id: accountId,
    accountEmail,
    account_email: accountEmail,
    appleLoginId,
    hmeForwardStatus: String(firstDefined(src, "hme_forward_status", "hmeForwardStatus") || ""),
    hmeForwardTarget: String(firstDefined(src, "hme_forward_target", "hmeForwardTarget") || "").trim(),
    icloudEmail,
    icloud_email: icloudEmail,
    familySharedStorageActive,
    family_shared_storage_active: familySharedStorageActive,
    hmeAvailable,
    hme_available: hmeAvailable,
    selectedForwardTo,
    selected_forward_to: selectedForwardTo,
    targets: normalizedTargets,
    hmeTargetsComplete: Boolean(firstDefined(src, "complete", "hme_targets_complete", "hmeTargetsComplete")),
  };
}

export async function getICloudMailSetup(
  accountId,
  { refresh = false, signal } = {},
) {
  const query = `?refresh=${refresh ? "true" : "false"}`;
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-mail/setup${query}`,
    {
      method: "GET",
      signal,
      bypassCache: Boolean(refresh),
    },
  );
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function activateICloudMailSetup(
  accountId,
  payload = {},
  options = {},
) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const src = payload && typeof payload === "object" ? payload : {};
  const body = {};
  if (src.password !== undefined && src.password !== "") {
    body.password = String(src.password);
  }
  const useSaved = firstDefined(src, "use_saved_credentials", "useSavedCredentials");
  if (useSaved !== undefined) {
    body.use_saved_credentials = Boolean(useSaved);
  }
  const useLocalCode = firstDefined(src, "use_local_device_code", "useLocalDeviceCode");
  if (useLocalCode !== undefined) {
    body.use_local_device_code = Boolean(useLocalCode);
  }
  if (src.locale !== undefined && String(src.locale).trim()) {
    body.locale = String(src.locale).trim();
  }

  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-mail/activate`,
    {
      method: "POST",
      body,
      csrfToken,
      signal,
    },
  );
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function verifyICloudMailActivation(
  accountId,
  payload = {},
  options = {},
) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const src = payload && typeof payload === "object" ? payload : {};
  const body = {};
  const action = firstDefined(src, "action", "Action");
  if (action !== undefined && String(action).trim()) {
    body.action = String(action).trim();
  }
  if (src.code !== undefined && String(src.code).trim() !== "") {
    body.code = String(src.code).trim();
  }
  if (src.method !== undefined && String(src.method).trim() !== "") {
    body.method = String(src.method).trim();
  }
  const phoneId = firstDefined(src, "phone_id", "phoneId");
  if (phoneId !== undefined && phoneId !== null && phoneId !== "") {
    const parsedPhoneId = Number(phoneId);
    if (Number.isFinite(parsedPhoneId)) {
      body.phone_id = Math.trunc(parsedPhoneId);
    }
  }
  if (src.locale !== undefined && String(src.locale).trim()) {
    body.locale = String(src.locale).trim();
  }
  const challengeId = firstDefined(src, "challenge_id", "challengeId");
  if (challengeId !== undefined && String(challengeId).trim()) {
    body.challenge_id = String(challengeId).trim();
  }

  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-mail/activate/verify`,
    {
      method: "POST",
      body,
      csrfToken,
      signal,
    },
  );
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function checkICloudMailAvailability(
  accountId,
  email,
  options = {},
) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const rawEmail =
    email && typeof email === "object"
      ? firstDefined(email, "email", "Email") ?? ""
      : email ?? "";
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-mail/check-availability`,
    {
      method: "POST",
      body: { email: String(rawEmail).trim() },
      csrfToken,
      signal,
    },
  );
  return normalizeICloudMailAvailability(data?.data || data || {});
}

export async function createICloudMailAddress(
  accountId,
  payload = {},
  options = {},
) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const src =
    typeof payload === "string"
      ? { email: payload }
      : payload && typeof payload === "object"
        ? payload
        : {};
  const body = {
    email: String(firstDefined(src, "email", "Email") ?? "").trim(),
  };
  const patternId = firstDefined(src, "pattern_id", "patternId");
  if (patternId !== undefined && String(patternId).trim() !== "") {
    body.pattern_id = String(patternId).trim();
  }
  const setAsHmeForwardTo = firstDefined(
    src,
    "set_as_hme_forward_to",
    "setAsHmeForwardTo",
    "setAsHMEForwardTo",
  );
  if (setAsHmeForwardTo !== undefined) {
    body.set_as_hme_forward_to = Boolean(setAsHmeForwardTo);
  }

  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-mail/create`,
    {
      method: "POST",
      body,
      csrfToken,
      signal,
    },
  );
  return normalizeICloudMailSetup(data?.data || data || {});
}

export async function getAccountHMEForwarding(
  accountId,
  { refresh = false, bypassCache = false, signal } = {},
) {
  const query = `?refresh=${refresh ? "true" : "false"}`;
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/hme-forwarding${query}`,
    {
      method: "GET",
      signal,
      bypassCache: Boolean(refresh || bypassCache),
    },
  );
  return normalizeAccountHMEForwarding(data?.data || data || {});
}

export async function updateAccountHMEForwarding(
  accountId,
  targetEmail,
  options = {},
) {
  const { csrfToken, signal } = resolveMutationOptions(options);
  const resolvedTarget =
    targetEmail && typeof targetEmail === "object"
      ? firstDefined(targetEmail, "target_email", "targetEmail", "email") ?? ""
      : targetEmail ?? "";
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/hme-forwarding`,
    {
      method: "POST",
      body: { target_email: String(resolvedTarget).trim() },
      csrfToken,
      signal,
    },
  );
  return normalizeAccountHMEForwarding(data?.data || data || {});
}
