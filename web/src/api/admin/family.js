import { apiRequest } from "../client.js";
import {
  firstDefined,
  integerAtLeast,
  listQuery,
  normalizeListPage,
} from "../helpers.js";
import {
  normalizeAccountFamilyStatus,
  normalizeAddFamilyMemberResult,
  normalizeFamilyCandidate,
  normalizeFamilyCandidateLiveCheck,
  normalizeFamilyInvitation,
  normalizeFamilyOverviewItem,
  normalizeGiftCardPrepare,
  normalizeGiftCardRedeem,
  normalizePurchaseAttempt,
  normalizeStoreSession,
} from "./normalizers.js";
import {
  normalizeFamilyOverviewSummary,
  normalizeUnifiedVerificationMeta,
} from "./shared.js";
import { FAMILY_SORT_KEYS, resolveSortQuery } from "../../utils/listSort.js";

export async function getAccountFamilyStatus(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family`,
    { method: "GET", signal: options.signal, ...(options.bypassCache ? { bypassCache: true } : {}) },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function refreshAccountFamilyStatus(accountId, csrfToken, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/refresh`,
    { method: "POST", body: {}, csrfToken, signal: options.signal },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function listFamilyOverview(options = {}) {
  const query = listQuery(options, {
    q: options.query ?? options.q,
    role: options.role && options.role !== "all" ? options.role : "",
    ...resolveSortQuery(options, FAMILY_SORT_KEYS),
  });
  const data = await apiRequest(`/family/overview?${query}`, {
    method: "GET",
    signal: options.signal,
  });
  const payload = data?.data || data || {};
  const page = normalizeListPage(payload, normalizeFamilyOverviewItem, ["items"], options);
  return {
    summary: normalizeFamilyOverviewSummary(
      firstDefined(payload, "summary", "Summary") || {},
    ),
    ...page,
  };
}

export async function createAccountFamily(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/create`,
    { method: "POST", body: {}, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function shareAccountFamilyStorage(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/share-storage`,
    { method: "POST", body: {}, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function enableAccountFamilyStorageSharing(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/enable-storage-sharing`,
    { method: "POST", body: {}, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function joinAccountFamilyStorage(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/join-storage`,
    { method: "POST", body: {}, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function leaveAccountFamily(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/leave`,
    { method: "POST", body: {}, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function joinOrganizerFamily(accountId, payload, csrfToken) {
  const useSaved = Boolean(
    payload?.use_saved_credentials ?? payload?.useSavedCredentials ?? true,
  );
  const useLocalCode = Boolean(
    payload?.use_local_device_code ?? payload?.useLocalDeviceCode ?? true,
  );
  const body = {
    organizer_account_id: Number(
      payload?.organizer_account_id ?? payload?.organizerAccountId,
    ),
    target_password: String(
      payload?.target_password ?? payload?.targetPassword ?? "",
    ),
    auto_join_storage: Boolean(
      payload?.auto_join_storage ?? payload?.autoJoinStorage ?? true,
    ),
    use_saved_credentials: useSaved,
    use_local_device_code: useLocalCode,
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/join-organizer`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAddFamilyMemberResult(data?.data || data || {});
}

export async function getAccountFamilyCandidates(accountId, options = {}) {
  const params = new URLSearchParams();
  if (options.checkTargetId) {
    params.set("check_target_id", String(options.checkTargetId));
  }
  const suffix = params.toString() ? `?${params.toString()}` : "";
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/candidates${suffix}`,
    {
      method: "GET",
      signal: options.signal,
      ...(options.checkTargetId ? { timeoutMs: 45_000 } : {}),
    },
  );
  const payload = data?.data || data || {};
  const listRaw = firstDefined(payload, "candidates", "Candidates");
  return {
    candidates: Array.isArray(listRaw) ? listRaw.map(normalizeFamilyCandidate) : [],
    liveCheck: normalizeFamilyCandidateLiveCheck(
      firstDefined(payload, "live_check", "liveCheck", "LiveCheck"),
    ),
  };
}

export async function addAccountFamilyMember(accountId, payload, csrfToken) {
  const useSaved = Boolean(
    payload?.use_saved_credentials ?? payload?.useSavedCredentials,
  );
  const useLocalCode = Boolean(
    payload?.use_local_device_code ?? payload?.useLocalDeviceCode,
  );
  const body = {
    target_account_id: Number(payload?.target_account_id ?? payload?.targetAccountId),
    target_password: String(payload?.target_password ?? payload?.targetPassword ?? ""),
    auto_join_storage: Boolean(
      payload?.auto_join_storage ?? payload?.autoJoinStorage ?? true,
    ),
    ...(useSaved ? { use_saved_credentials: true } : {}),
    ...(useLocalCode ? { use_local_device_code: true } : {}),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/members/add`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAddFamilyMemberResult(data?.data || data || {});
}

export async function requestAddAccountFamilyMemberCode(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    method: String(payload?.method ?? "trusted_device").trim() || "trusted_device",
  };
  const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
  if (body.method === "sms" && phoneId > 0) {
    body.phone_id = phoneId;
  } else if (body.method === "trusted_device") {
    body.phone_id = 0;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/members/add/code`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAddFamilyMemberResult(data?.data || data || {});
}

export async function verifyAddAccountFamilyMember(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    code: String(payload?.code ?? "").trim(),
  };
  const method = String(payload?.method ?? "").trim();
  if (method) {
    body.method = method;
  }
  const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
  if (method === "sms" && phoneId > 0) {
    body.phone_id = phoneId;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/members/add/verify`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAddFamilyMemberResult(data?.data || data || {});
}

export async function removeAccountFamilyMember(accountId, payload, csrfToken) {
  const body = {};
  const memberKey = String(
    payload?.member_key ?? payload?.memberKey ?? "",
  ).trim();
  const memberEmail = String(
    payload?.member_apple_id ?? payload?.memberAppleId ?? "",
  ).trim();
  const targetId = integerAtLeast(
    payload?.target_account_id ?? payload?.targetAccountId,
    1,
    0,
  );
  if (memberKey) {
    body.member_key = memberKey;
  } else if (memberEmail) {
    body.member_apple_id = memberEmail;
  }
  if (targetId > 0) {
    body.target_account_id = targetId;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/members/remove`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function updateAccountFamilyStorageSource(accountId, payload, csrfToken) {
  const rawSource =
    typeof payload === "string"
      ? payload
      : (payload?.storage_source ?? payload?.storageSource ?? payload?.source ?? "");
  const normalized = String(rawSource || "").trim().toLowerCase();
  const wireSource =
    normalized === "family" || normalized === "family_shared"
      ? "family_shared"
      : normalized === "personal" || normalized === "personal_free"
        ? "personal_free"
        : normalized;
  const body = {
    storage_source: wireSource,
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/storage-source`,
    { method: "PUT", body, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function listAccountFamilyInvitations(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/invitations`,
    { method: "GET", signal: options.signal },
  );
  const payload = data?.data || data || {};
  const items = Array.isArray(payload)
    ? payload
    : Array.isArray(firstDefined(payload, "items", "invitations", "Items"))
      ? firstDefined(payload, "items", "invitations", "Items")
      : [];
  return items.map(normalizeFamilyInvitation);
}

export async function createAccountFamilyInvitation(accountId, payload, csrfToken) {
  const body = {
    target_account_id: Number(payload?.target_account_id ?? payload?.targetAccountId),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/invitations`,
    { method: "POST", body, csrfToken },
  );
  return normalizeFamilyInvitation(data?.data || data || {});
}

export async function acceptAccountFamilyInvitation(accountId, payload, csrfToken) {
  const body = {};
  const invitationId = String(
    payload?.invitation_id ?? payload?.invitationId ?? "",
  ).trim();
  const invitationCode = String(
    payload?.invitation_code ?? payload?.invitationCode ?? "",
  ).trim();
  if (invitationId) {
    body.invitation_id = invitationId;
  } else if (invitationCode) {
    body.invitation_code = invitationCode;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/family/invitations/accept`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAccountFamilyStatus(data?.data || data || {});
}

export async function loginAccountStoreSession(accountId, payload, csrfToken) {
  const body = {};
  const useSaved = Boolean(
    payload?.use_saved_credentials ?? payload?.useSavedCredentials,
  );
  const useLocalCode = Boolean(
    payload?.use_local_device_code ?? payload?.useLocalDeviceCode,
  );
  const rawPassword = String(payload?.password ?? "");
  if (rawPassword || !useSaved) {
    body.password = rawPassword;
  }
  if (useSaved) {
    body.use_saved_credentials = true;
  }
  if (useLocalCode) {
    body.use_local_device_code = true;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/store-session`,
    { method: "POST", body, csrfToken },
  );
  const result = data?.data || data || {};
  const status = String(firstDefined(result, "status", "Status") || "");
  if (status === "two_factor_required") {
    return {
      ...normalizeUnifiedVerificationMeta(result),
      status,
      challengeId: String(
        firstDefined(result, "challenge_id", "challengeId", "ChallengeID") || "",
      ),
      expiresAt: firstDefined(result, "expires_at", "expiresAt", "ExpiresAt") || null,
      storeSession: null,
    };
  }
  return {
    ...normalizeUnifiedVerificationMeta(result),
    status: status || "authenticated",
    challengeId: "",
    expiresAt: null,
    storeSession: normalizeStoreSession(result),
  };
}

export async function requestAccountStoreSessionCode(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    method: String(payload?.method ?? "trusted_device").trim() || "trusted_device",
  };
  const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
  if (body.method === "sms" && phoneId > 0) {
    body.phone_id = phoneId;
  } else if (body.method === "trusted_device") {
    body.phone_id = 0;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/store-session/code`,
    { method: "POST", body, csrfToken },
  );
  const result = data?.data || data || {};
  return {
    ...normalizeUnifiedVerificationMeta(result),
    status: String(firstDefined(result, "status", "Status") || "two_factor_required"),
    challengeId: String(
      firstDefined(result, "challenge_id", "challengeId", "ChallengeID") || body.challenge_id,
    ),
    expiresAt: firstDefined(result, "expires_at", "expiresAt", "ExpiresAt") || null,
  };
}

export async function verifyAccountStoreSession(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    code: String(payload?.code ?? "").trim(),
  };
  const method = String(payload?.method ?? "").trim();
  if (method) {
    body.method = method;
  }
  const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
  if (method === "sms" && phoneId > 0) {
    body.phone_id = phoneId;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/store-session/verify`,
    { method: "POST", body, csrfToken },
  );
  return normalizeStoreSession(data?.data || data || {});
}

export function logoutAccountStoreSession(accountId, csrfToken) {
  return apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/store-session`,
    { method: "DELETE", csrfToken },
  );
}

export async function subscribeAccountICloudPlus(accountId, payload, csrfToken) {
  const body = {
    idempotency_key: String(
      payload?.idempotency_key ?? payload?.idempotencyKey ?? "",
    ).trim(),
    offer_name: String(payload?.offer_name ?? payload?.offerName ?? "").trim(),
    currency: String(payload?.currency ?? "").trim(),
    price_minor: integerAtLeast(payload?.price_minor ?? payload?.priceMinor, 0, 0),
    confirm_recurring: Boolean(
      payload?.confirm_recurring ?? payload?.confirmRecurring,
    ),
  };
  const termsVersion = String(
    payload?.expected_terms_version ?? payload?.expectedTermsVersion ?? "",
  ).trim();
  if (termsVersion) {
    body.expected_terms_version = termsVersion;
  }
  if (Boolean(payload?.accept_latest_terms ?? payload?.acceptLatestTerms)) {
    body.accept_latest_terms = true;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/subscribe`,
    { method: "POST", body, csrfToken },
  );
  return normalizePurchaseAttempt(data?.data || data || {});
}

export async function resumeAccountICloudPlusAutoRenew(accountId, payload, csrfToken) {
  const body = {
    idempotency_key: String(
      payload?.idempotency_key ?? payload?.idempotencyKey ?? "",
    ).trim(),
    confirm_recurring: Boolean(
      payload?.confirm_recurring ?? payload?.confirmRecurring,
    ),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/resume-auto-renew`,
    { method: "POST", body, csrfToken },
  );
  const result = data?.data || data || {};
  return {
    state: String(firstDefined(result, "state", "State") || ""),
    resumed: Boolean(
      firstDefined(result, "resumed", "Resumed") ??
        firstDefined(result, "state", "State") === "completed",
    ),
    subscription: firstDefined(result, "subscription", "Subscription") || null,
    errorCode: String(firstDefined(result, "error_code", "errorCode", "ErrorCode") || ""),
    errorMessage: String(
      firstDefined(result, "error_message", "errorMessage", "ErrorMessage") || "",
    ),
  };
}

export async function cancelAccountICloudPlusAutoRenew(accountId, payload, csrfToken) {
  const body = {
    idempotency_key: String(
      payload?.idempotency_key ?? payload?.idempotencyKey ?? "",
    ).trim(),
    confirm_cancel: Boolean(payload?.confirm_cancel ?? payload?.confirmCancel),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/cancel-auto-renew`,
    { method: "POST", body, csrfToken },
  );
  const result = data?.data || data || {};
  return {
    state: String(firstDefined(result, "state", "State") || ""),
    cancelled: Boolean(firstDefined(result, "cancelled", "Cancelled")),
    subscription: firstDefined(result, "subscription", "Subscription") || null,
    errorCode: String(firstDefined(result, "error_code", "errorCode", "ErrorCode") || ""),
    errorMessage: String(
      firstDefined(result, "error_message", "errorMessage", "ErrorMessage") || "",
    ),
  };
}

export async function resolveAccountICloudPlusPurchase(accountId, key, payload, csrfToken) {
  const body = {
    state: String(payload?.state ?? "").trim(),
    resolution_note: String(payload?.resolution_note ?? payload?.resolutionNote ?? "").trim(),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/purchases/${encodeURIComponent(key)}/resolve`,
    { method: "POST", body, csrfToken },
  );
  return data?.data || data || {};
}

export async function prepareAccountGiftCardRedeem(accountId, payload, csrfToken) {
  const body = {
    idempotency_key: String(payload?.idempotency_key ?? payload?.idempotencyKey ?? "").trim(),
    code: String(payload?.code ?? "").trim(),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/gift-card/prepare`,
    { method: "POST", body, csrfToken, timeoutMs: 45_000 },
  );
  return normalizeGiftCardPrepare(data?.data || data || {});
}

export async function redeemAccountGiftCard(accountId, payload, csrfToken) {
  const body = {
    idempotency_key: String(payload?.idempotency_key ?? payload?.idempotencyKey ?? "").trim(),
    code: String(payload?.code ?? "").trim(),
    submit_url: String(payload?.submit_url ?? payload?.submitUrl ?? "").trim(),
    confirm_redeem: Boolean(payload?.confirm_redeem ?? payload?.confirmRedeem),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/icloud-plus/gift-card/redeem`,
    { method: "POST", body, csrfToken, timeoutMs: 60_000 },
  );
  return normalizeGiftCardRedeem(data?.data || data || {});
}
