import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";

export function normalizeMailReceiver(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    id: firstDefined(src, "id", "ID") ?? null,
    name: String(firstDefined(src, "name", "Name") || ""),
    email: String(firstDefined(src, "email", "Email") || ""),
    receiverType: String(firstDefined(src, "receiver_type", "receiverType", "ReceiverType") || "imap"),
    imapHost: String(firstDefined(src, "imap_host", "imapHost", "IMAPHost") || ""),
    imapPort: integerAtLeast(firstDefined(src, "imap_port", "imapPort", "IMAPPort"), 1, 993),
    imapUsername: String(firstDefined(src, "imap_username", "imapUsername", "IMAPUsername") || ""),
    enabled: firstDefined(src, "enabled", "Enabled") !== false,
    shared: Boolean(firstDefined(src, "shared", "Shared")),
    ownerAccountId: firstDefined(src, "owner_account_id", "ownerAccountId", "OwnerAccountID") ?? null,
    boundCount: integerAtLeast(
      firstDefined(src, "bound_account_count", "boundAccountCount", "bound_count", "boundCount", "BoundCount"),
      0,
      0,
    ),
    healthStatus: String(firstDefined(src, "health_status", "healthStatus", "HealthStatus") || "idle"),
    lastErrorMessage: String(firstDefined(src, "last_error_message", "lastErrorMessage", "LastErrorMessage") || ""),
  };
}

export function normalizeForwardRoute(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    id: firstDefined(src, "id", "ID") ?? null,
    accountId: firstDefined(src, "account_id", "accountId", "AccountID") ?? null,
    targetEmail: String(firstDefined(src, "target_email", "targetEmail", "TargetEmail") || ""),
    receiverId: firstDefined(src, "receiver_id", "receiverId", "ReceiverID") ?? null,
    state: String(firstDefined(src, "state", "State") || "draft"),
    previousTargetEmail: String(firstDefined(src, "previous_target_email", "previousTargetEmail", "PreviousTargetEmail") || ""),
    verifiedAt: firstDefined(src, "verified_at", "verifiedAt", "VerifiedAt") || null,
    activatedAt: firstDefined(src, "activated_at", "activatedAt", "ActivatedAt") || null,
    drainUntil: firstDefined(src, "drain_until", "drainUntil", "DrainUntil") || null,
    lastErrorMessage: String(firstDefined(src, "last_error_message", "lastErrorMessage", "LastErrorMessage") || ""),
  };
}

export async function listMailReceivers(options = {}) {
  const data = await apiRequest("/receivers", { method: "GET", signal: options.signal });
  const res = data?.data || data || {};
  const items = Array.isArray(res) ? res : listFrom(res, "items", "receivers");
  return items.map(normalizeMailReceiver);
}

export async function createMailReceiver(payload, csrfToken) {
  const data = await apiRequest("/receivers", { method: "POST", body: payload, csrfToken });
  return normalizeMailReceiver(data?.data || data || {});
}

export async function updateMailReceiver(receiverId, payload, csrfToken) {
  const data = await apiRequest(`/receivers/${encodeURIComponent(receiverId)}`, { method: "PUT", body: payload, csrfToken });
  return normalizeMailReceiver(data?.data || data || {});
}

export function deleteMailReceiver(receiverId, csrfToken) {
  return apiRequest(`/receivers/${encodeURIComponent(receiverId)}`, { method: "DELETE", csrfToken });
}

export async function bindAccountMailReceiver(accountId, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/receiver`, {
    method: "PUT",
    body: payload,
    csrfToken,
  });
  return data?.data || data || {};
}

export async function getAccountForwardRoutes(accountId, options = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/forward-routes`, {
    method: "GET",
    signal: options.signal,
    bypassCache: Boolean(options.bypassCache),
  });
  const res = data?.data || data || {};
  const rawTargets = firstDefined(res, "hme_available_targets", "hmeAvailableTargets");
  return {
    accountEmail: String(firstDefined(res, "account_email", "accountEmail") || "").trim(),
    icloudEmail: String(firstDefined(res, "icloud_email", "icloudEmail") || "").trim(),
    receiveMode: String(firstDefined(res, "receive_mode", "receiveMode") || "none"),
    receiver: res.receiver ? normalizeMailReceiver(res.receiver) : null,
    hmeForwardTo: String(firstDefined(res, "hme_forward_to", "hmeForwardTo") || ""),
    hmeAvailableTargets: Array.isArray(rawTargets) ? rawTargets.map(String) : [],
    hmeTargetsKnown: Boolean(firstDefined(res, "hme_targets_known", "hmeTargetsKnown")),
    hmeTargetsComplete: Boolean(firstDefined(res, "hme_targets_complete", "hmeTargetsComplete", "complete")),
    hmeSource: String(firstDefined(res, "hme_source", "hmeSource") || ""),
    hmeRefreshedAt: firstDefined(res, "hme_refreshed_at", "hmeRefreshedAt") || null,
    routes: listFrom(res, "routes", "items").map(normalizeForwardRoute),
  };
}

export async function beginAccountReachableEmail(accountId, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/reachable-emails/begin`, {
    method: "POST",
    body: payload,
    csrfToken,
  });
  const res = data?.data || data || {};
  return {
    status: String(firstDefined(res, "status", "Status") || ""),
    challengeId: String(firstDefined(res, "challenge_id", "challengeId") || ""),
    route: res.route ? normalizeForwardRoute(res.route) : null,
  };
}

export async function verifyAccountReachableEmail(accountId, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/reachable-emails/verify`, {
    method: "POST",
    body: payload,
    csrfToken,
  });
  const res = data?.data || data || {};
  return {
    status: String(firstDefined(res, "status", "Status") || ""),
    route: res.route ? normalizeForwardRoute(res.route) : null,
  };
}

export async function switchAccountForwardRoute(accountId, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/forward-routes/switch`, {
    method: "POST",
    body: payload,
    csrfToken,
  });
  const res = data?.data || data || {};
  return {
    status: String(firstDefined(res, "status", "Status") || ""),
    route: res.route ? normalizeForwardRoute(res.route) : null,
    hmeForwardTo: String(firstDefined(res, "hme_forward_to", "hmeForwardTo") || ""),
  };
}

export function normalizeHasAttachmentParam(value) {
  if (value === true) return "true";
  if (value === false) return "false";
  if (typeof value === "string") {
    const clean = value.trim().toLowerCase();
    if (clean === "true" || clean === "with" || clean === "1") return "true";
    if (clean === "false" || clean === "without" || clean === "0") return "false";
  }
  return "";
}

export function buildAliasMessagesQuery(options = {}) {
  const limitNum = Number(options.limit);
  const safeLimit = Number.isFinite(limitNum) && limitNum >= 1 ? Math.trunc(limitNum) : 5;
  const remoteFlag = Boolean(options.remoteImages ?? options.remote_images);
  const params = new URLSearchParams({
    limit: String(safeLimit),
    remote_images: remoteFlag ? "1" : "0",
  });
  const cleanTag = String(options.tag ?? "").trim().replace(/^\++/, "");
  if (cleanTag) {
    params.set("tag", cleanTag);
  }
  const rawQuery = options.q ?? options.query ?? "";
  const cleanQuery = String(rawQuery).replace(/[\u0000-\u001F\u007F]+/g, " ").trim();
  if (cleanQuery) {
    params.set("q", cleanQuery);
  }
  const rawHasAttachment =
    options.hasAttachment !== undefined ? options.hasAttachment : options.has_attachment;
  const hasAttachment = normalizeHasAttachmentParam(rawHasAttachment);
  if (hasAttachment) {
    params.set("has_attachment", hasAttachment);
  }
  return params.toString();
}

export function getAliasMessages(aliasId, options = {}) {
  const query = buildAliasMessagesQuery(options);
  return apiRequest(`/aliases/${encodeURIComponent(aliasId)}/messages?${query}`, {
    method: "GET",
    signal: options.signal,
  });
}
