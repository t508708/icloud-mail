import { apiRequest } from "../client.js";
import { listFrom } from "../helpers.js";
import { TASKS_SORT_KEYS, appendSortParams } from "../../utils/listSort.js";

export async function getSystemMetrics(options = {}) {
  const data = await apiRequest("/system/metrics", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function getSystemSelfCheck(options = {}) {
  const data = await apiRequest("/system/self-check", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function listEgressHealth(options = {}) {
  const data = await apiRequest("/system/egress-health", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  const res = data?.data || data || {};
  return Array.isArray(res) ? res : listFrom(res, "items", "egresses");
}

export async function getAntiBanOverview(options = {}) {
  const data = await apiRequest("/system/antiban", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function getAntiBanRiskGraph(options = {}) {
  const data = await apiRequest("/system/antiban/risk-graph", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function updateAntiBanPolicy(payload, csrfToken) {
  const src = payload && typeof payload === "object" && !Array.isArray(payload) ? payload : {};
  const hasField = (key) => Object.prototype.hasOwnProperty.call(src, key) && src[key] !== undefined;
  const body = {};
  const assignBool = (key) => {
    if (hasField(key) && src[key] !== null) body[key] = Boolean(src[key]);
  };
  const assignNumber = (key) => {
    if (!hasField(key) || src[key] === null || typeof src[key] === "boolean") return;
    if (typeof src[key] === "string" && src[key].trim() === "") return;
    const num = Number(src[key]);
    if (Number.isFinite(num)) body[key] = num;
  };
  assignBool("panic_stop");
  if (hasField("panic_stop_reason") && src.panic_stop_reason !== null) {
    body.panic_stop_reason = String(src.panic_stop_reason).trim();
  }
  assignBool("require_dedicated_proxy");
  assignNumber("egress_cascade_threshold");
  assignNumber("egress_cascade_window_sec");
  assignNumber("egress_cooldown_sec");
  assignNumber("egress_cross_account_spacing_ms");
  assignNumber("sensitive_op_min_spacing_ms");
  assignBool("block_cross_region_sensitive");
  assignBool("block_datacenter_sensitive");
  assignBool("warmup_enabled");
  assignNumber("warmup_stage0_hours");
  assignNumber("warmup_stage0_hourly_limit");
  assignNumber("warmup_stage1_hours");
  assignNumber("warmup_stage1_hourly_limit");
  assignNumber("reprovision_daily_limit");
  const data = await apiRequest("/system/antiban/policy", {
    method: "PUT",
    body,
    csrfToken,
  });
  return data?.data || data || {};
}

export async function resetEgressHealth(payload, csrfToken) {
  const data = await apiRequest("/system/egress-health/reset", {
    method: "POST",
    body: {
      fingerprint: String(payload?.fingerprint ?? "").trim(),
      all: Boolean(payload?.all),
    },
    csrfToken,
  });
  return data?.data || data || {};
}

export async function unfreezeAccountRisk(accountId, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/risk/unfreeze`, {
    method: "POST",
    body: {},
    csrfToken,
  });
  return data?.data || data || {};
}

export async function listUnattributedMessages(params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.status) qs.set("status", String(params.status));
  if (params.limit) qs.set("limit", String(params.limit));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const data = await apiRequest(`/inbox/unattributed${suffix}`, { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  const res = data?.data || data || {};
  return Array.isArray(res) ? res : listFrom(res, "items", "messages");
}

export async function assignUnattributedMessage(messageId, payload, csrfToken) {
  const data = await apiRequest(`/inbox/unattributed/${encodeURIComponent(messageId)}/assign`, {
    method: "POST",
    body: {
      account_id: Number(payload?.account_id ?? payload?.accountId),
      ...(payload?.alias_id || payload?.aliasId ? { alias_id: Number(payload?.alias_id ?? payload?.aliasId) } : {}),
    },
    csrfToken,
  });
  return data?.data || data || {};
}

export function deleteUnattributedMessage(messageId, csrfToken) {
  return apiRequest(`/inbox/unattributed/${encodeURIComponent(messageId)}`, {
    method: "DELETE",
    csrfToken,
  });
}

export async function getKeyRotationStatus(options = {}) {
  const data = await apiRequest("/system/key-rotation/status", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function getKeyRotationInventory(options = {}) {
  const data = await apiRequest("/system/key-rotation/inventory", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function startKeyRotation(csrfToken) {
  const data = await apiRequest("/system/key-rotation/start", {
    method: "POST",
    body: {},
    csrfToken,
  });
  return data?.data || data || {};
}

export async function setRejectUnkeyedTokens(reject, csrfToken) {
  const data = await apiRequest("/system/key-rotation/reject-unkeyed-tokens", {
    method: "POST",
    body: { reject: Boolean(reject) },
    csrfToken,
  });
  return data?.data || data || {};
}

export async function retirePrimaryMasterKey(csrfToken) {
  const data = await apiRequest("/system/key-rotation/retire-primary", {
    method: "POST",
    body: {},
    csrfToken,
  });
  return data?.data || data || {};
}

export async function listBatchJobs(params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.status) qs.set("status", String(params.status));
  if (params.kind) qs.set("kind", String(params.kind));
  if (params.limit) qs.set("limit", String(params.limit));
  if (params.offset != null) qs.set("offset", String(params.offset));
  appendSortParams(qs, params, TASKS_SORT_KEYS);
  const data = await apiRequest(`/batch-jobs${qs.toString() ? `?${qs}` : ""}`, { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function createBatchJob(payload, csrfToken) {
  const data = await apiRequest("/batch-jobs", { method: "POST", body: payload, csrfToken });
  return data?.data || data || {};
}

export async function getBatchJob(jobId, params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.itemStatus) qs.set("item_status", String(params.itemStatus));
  if (params.limit) qs.set("limit", String(params.limit));
  if (params.offset != null) qs.set("offset", String(params.offset));
  const data = await apiRequest(`/batch-jobs/${encodeURIComponent(jobId)}${qs.toString() ? `?${qs}` : ""}`, { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function controlBatchJob(jobId, action, csrfToken) {
  const data = await apiRequest(`/batch-jobs/${encodeURIComponent(jobId)}/${encodeURIComponent(action)}`, { method: "POST", body: {}, csrfToken });
  return data?.data || data || {};
}

export async function listAdminOperators(options = {}) {
  const data = await apiRequest("/admin/operators", { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}

export async function createAdminOperator(payload, csrfToken) {
  const data = await apiRequest("/admin/operators", { method: "POST", body: payload, csrfToken });
  return data?.data || data || {};
}

export async function updateAdminOperator(operatorId, payload, csrfToken) {
  const data = await apiRequest(`/admin/operators/${encodeURIComponent(operatorId)}`, { method: "PATCH", body: payload, csrfToken });
  return data?.data || data || {};
}

export function deleteAdminOperator(operatorId, csrfToken) {
  return apiRequest(`/admin/operators/${encodeURIComponent(operatorId)}`, { method: "DELETE", csrfToken });
}

export async function getAccountsRoi(params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.disposition && params.disposition !== "all") qs.set("disposition", String(params.disposition));
  if (params.role && params.role !== "all") qs.set("role", String(params.role));
  if (params.q) qs.set("q", String(params.q).trim());
  if (params.sort) qs.set("sort", String(params.sort));
  const data = await apiRequest(`/accounts/roi${qs.toString() ? `?${qs}` : ""}`, { method: "GET", signal: options.signal, bypassCache: options.bypassCache });
  return data?.data || data || {};
}
