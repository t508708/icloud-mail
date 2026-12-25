import { apiRequest } from "../client.js";
import {
  firstDefined,
  integerAtLeast,
  listFrom,
  listQuery,
  normalizeListPage,
} from "../helpers.js";
import { MAX_PAGE_SIZE } from "../../utils/pagination.js";
import {
  buildRuntimeLogQuery,
  chronologicalRuntimeLogs,
  mergeRuntimeLogs,
  normalizeRuntimeLogPage,
} from "../../utils/runtimeLogs.js";
import {
  normalizeAuditLog,
  normalizeAuthChallenge,
} from "./normalizers.js";
import {
  collectOffsetPages,
  normalizeUnifiedVerificationMeta,
} from "./shared.js";
import {
  AUDIT_SORT_KEYS,
  CHALLENGES_SORT_KEYS,
  RUNTIME_LOGS_SORT_KEYS,
  appendSortParams,
  resolveSortQuery,
} from "../../utils/listSort.js";

export async function getAuditLogs(options = {}) {
  const query = listQuery(options, {
    admin_id: options.adminId,
    username: options.username,
    action: options.action,
    resource_type: options.resourceType,
    result: options.result,
    request_id: options.requestId || undefined,
    exclude_pool_api: options.excludePoolApi ? "1" : undefined,
    exclude_routine: options.excludeRoutine ? "1" : undefined,
    ...resolveSortQuery(options, AUDIT_SORT_KEYS),
  });
  const data = await apiRequest(`/audit?${query}`, {
    signal: options.signal,
    bypassCache: options.bypassCache,
  });
  return normalizeListPage(
    data,
    normalizeAuditLog,
    ["audit", "audit_logs", "logs", "items"],
    options,
  );
}

export function getAllAuditLogs(options = {}) {
  return collectOffsetPages(
    (pageOptions) => getAuditLogs({ ...options, ...pageOptions }),
    options,
  );
}

export function getDashboardSummary(options = {}) {
  return apiRequest("/dashboard/summary", { signal: options.signal, bypassCache: options.bypassCache });
}

export function runArchiveGC(csrfToken) {
  return apiRequest("/archive/gc", {
    method: "POST",
    body: {},
    csrfToken,
  });
}

export async function getRuntimeLogs(options = {}) {
  const baseQuery = buildRuntimeLogQuery(options);
  const { sort, order } = resolveSortQuery(options, RUNTIME_LOGS_SORT_KEYS);
  const sortSuffix = sort
    ? `sort=${encodeURIComponent(sort)}&order=${encodeURIComponent(order)}`
    : "";
  const query = [baseQuery, sortSuffix].filter(Boolean).join("&");
  const data = await apiRequest(`/logs${query ? `?${query}` : ""}`, {
    signal: options.signal,
    bypassCache: options.bypassCache,
  });
  return normalizeRuntimeLogPage(data || {});
}

export function getAllRuntimeLogs(options = {}) {
  return collectOffsetPages(
    (pageOptions) => getRuntimeLogs({ ...options, ...pageOptions }),
    options,
  );
}

const RUNTIME_LEVEL_RANK = Object.freeze({ debug: 1, info: 2, warn: 3, error: 4 });
const ISO_NANO_RE = /^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:?\d{2})?$/i;

export function parsePreciseTimestampNs(raw) {
  const str = String(raw ?? "").trim();
  if (!str) return null;
  const match = ISO_NANO_RE.exec(str);
  if (match) {
    const wholeSecMs = Date.parse(`${match[1].replace(" ", "T")}${match[3] || "Z"}`);
    if (Number.isFinite(wholeSecMs)) {
      const sec = BigInt(Math.trunc(wholeSecMs / 1000));
      const nanos = BigInt((match[2] || "").slice(0, 9).padEnd(9, "0") || "0");
      return sec * 1_000_000_000n + nanos;
    }
  }
  const fallbackMs = Date.parse(str);
  return Number.isFinite(fallbackMs) ? BigInt(Math.trunc(fallbackMs)) * 1_000_000n : null;
}

export function sortMergedRuntimeLogs(logs = [], options = {}) {
  const { sort, order } = resolveSortQuery(options, RUNTIME_LOGS_SORT_KEYS);
  if (!sort) {
    return [...logs].sort((a, b) => (Number(b?.id) || 0) - (Number(a?.id) || 0));
  }
  const dir = order === "desc" ? -1 : 1;
  return [...logs].sort((a, b) => {
    const ida = Number(a?.id) || 0;
    const idb = Number(b?.id) || 0;
    let cmp = Math.sign(ida - idb);
    if (sort === "level") {
      const ra = RUNTIME_LEVEL_RANK[String(a?.level || "").toLowerCase()] || 0;
      const rb = RUNTIME_LEVEL_RANK[String(b?.level || "").toLowerCase()] || 0;
      cmp = Math.sign(ra - rb);
    } else if (sort === "time") {
      const ta = parsePreciseTimestampNs(a?.time ?? a?.createdAt);
      const tb = parsePreciseTimestampNs(b?.time ?? b?.createdAt);
      if (ta !== null && tb !== null) {
        cmp = ta < tb ? -1 : ta > tb ? 1 : 0;
      } else if (ta !== null || tb !== null) {
        cmp = ta === null ? -1 : 1;
      } else {
        cmp = 0;
      }
    }
    if (cmp !== 0) return cmp * dir;
    return ida - idb;
  });
}

async function getRuntimeLogPrefix(level, filters, count) {
  const items = [];
  let page;
  do {
    page = await getRuntimeLogs({
      ...filters, level, offset: items.length, limit: Math.min(MAX_PAGE_SIZE, count - items.length),
    });
    items.push(...page.items);
  } while (page.hasMore && page.items.length && items.length < count && items.length < page.total);
  return { ...page, items };
}

export async function getWarnAndErrorRuntimeLogsPage(options = {}) {
  const { limit, offset, all, ...filters } = options;
  const start = Math.max(0, Math.trunc(Number(offset) || 0));
  const end = start + Math.max(1, Math.trunc(Number(limit) || MAX_PAGE_SIZE));
  // Neither sorted input can contribute more than end rows to the merged prefix.
  const [errors, warnings] = await Promise.all(
    ["error", "warn"].map((level) => getRuntimeLogPrefix(level, filters, all ? Infinity : end)),
  );
  const sorted = sortMergedRuntimeLogs(mergeRuntimeLogs(errors.items, warnings.items), filters);
  const total = all ? sorted.length : errors.total + warnings.total;
  return {
    items: all ? sorted : sorted.slice(start, end),
    total,
    hasMore: !all && end < total,
    bufferCapacity: Math.max(errors.bufferCapacity, warnings.bufferCapacity),
    isRingBufferFull: errors.isRingBufferFull || warnings.isRingBufferFull,
  };
}

async function getRuntimeLogFlow(runFilter, options = {}) {
  if (!Object.values(runFilter).some(Boolean)) return [];
  const maximum = 2000;
  const seenCursors = new Set();
  let beforeId = "";
  let items = [];

  while (items.length < maximum) {
    const page = await getRuntimeLogs({
      accountId: options.accountId,
      beforeId,
      limit: MAX_PAGE_SIZE,
      signal: options.signal,
      bypassCache: options.bypassCache,
      ...runFilter,
    });
    items = mergeRuntimeLogs(items, page.items).slice(0, maximum);

    const nextCursor = String(page.nextBeforeId ?? "").trim();
    if (!page.hasMore || !nextCursor || seenCursors.has(nextCursor)) break;
    seenCursors.add(nextCursor);
    beforeId = nextCursor;
  }

  return chronologicalRuntimeLogs(items);
}

export function getRuntimeLogRun(syncRunId, options = {}) {
  const normalizedRunId = String(syncRunId ?? "").trim();
  return getRuntimeLogFlow({ syncRunId: normalizedRunId }, options);
}

export function getAutoCreateLogRun(autoCreateRunId, options = {}) {
  const normalizedRunId = String(autoCreateRunId ?? "").trim();
  return getRuntimeLogFlow({ autoCreateRunId: normalizedRunId }, options);
}

export async function listAuthChallenges(params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.status) qs.set("status", String(params.status));
  if (params.accountId) qs.set("account_id", String(params.accountId));
  if (params.purpose) qs.set("purpose", String(params.purpose));
  if (params.limit) qs.set("limit", String(params.limit));
  if (params.offset != null) qs.set("offset", String(params.offset));
  appendSortParams(qs, params, CHALLENGES_SORT_KEYS);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const data = await apiRequest(`/challenges${suffix}`, {
    method: "GET",
    signal: options.signal,
    bypassCache: options.bypassCache,
  });
  const res = data?.data || data || {};
  const items = Array.isArray(res) ? res : listFrom(res, "items", "challenges");
  return {
    items: items.map(normalizeAuthChallenge),
    pendingCount: integerAtLeast(firstDefined(res, "pending_count", "pendingCount"), 0, items.filter((i) => i?.status === "pending").length),
  };
}

export async function requestAuthChallengeCode(challengeId, payload, csrfToken) {
  const body = {
    method: String(payload?.method ?? "trusted_device").trim() || "trusted_device",
  };
  const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
  if (body.method === "sms" && phoneId > 0) {
    body.phone_id = phoneId;
  } else if (body.method === "trusted_device") {
    body.phone_id = 0;
  }
  const data = await apiRequest(`/challenges/${encodeURIComponent(challengeId)}/code`, {
    method: "POST",
    body,
    csrfToken,
  });
  const res = data?.data || data || {};
  return {
    ...normalizeUnifiedVerificationMeta(res),
    status: String(firstDefined(res, "status", "Status") || ""),
    challengeId: String(firstDefined(res, "challenge_id", "challengeId", "ChallengeID") || challengeId),
    expiresAt: firstDefined(res, "expires_at", "expiresAt", "ExpiresAt") || null,
  };
}

export async function submitAuthChallenge(challengeId, payload, csrfToken) {
  const body = {
    code: String(payload?.code ?? "").trim(),
    use_local_device_code: Boolean(payload?.use_local_device_code ?? payload?.useLocalDeviceCode),
    method: String(payload?.method ?? "trusted_device").trim(),
  };
  const rawPhoneId = payload?.phone_id ?? payload?.phoneId;
  if (body.method === "sms" && rawPhoneId != null && rawPhoneId !== "") {
    const parsedPhoneId = Number(rawPhoneId);
    if (Number.isFinite(parsedPhoneId)) {
      body.phone_id = parsedPhoneId;
    }
  }
  const data = await apiRequest(`/challenges/${encodeURIComponent(challengeId)}/submit`, {
    method: "POST",
    body,
    csrfToken,
  });
  return data?.data || data || {};
}

export async function approveAuthChallenge(challengeId, csrfToken) {
  const data = await apiRequest(`/challenges/${encodeURIComponent(challengeId)}/approve`, {
    method: "POST",
    body: {},
    csrfToken,
  });
  return data?.data || data || {};
}

export async function denyAuthChallenge(challengeId, csrfToken) {
  const data = await apiRequest(`/challenges/${encodeURIComponent(challengeId)}/deny`, {
    method: "POST",
    body: {},
    csrfToken,
  });
  return data?.data || data || {};
}

export async function listAdminSessions(options = {}) {
  const data = await apiRequest("/auth/sessions", {
    method: "GET",
    signal: options.signal,
    bypassCache: options.bypassCache,
  });
  const res = data?.data || data || {};
  const items = Array.isArray(res) ? res : listFrom(res, "items", "sessions");
  return items.map((item) => ({
    id: String(firstDefined(item, "id", "session_id", "sessionId") || ""),
    current: Boolean(firstDefined(item, "current", "is_current", "isCurrent")),
    createdAt: firstDefined(item, "created_at", "createdAt") || null,
    lastSeenAt: firstDefined(item, "last_seen_at", "lastSeenAt", "updated_at", "updatedAt") || null,
    expiresAt: firstDefined(item, "expires_at", "expiresAt") || null,
    ip: String(firstDefined(item, "ip", "client_ip", "remote_ip") || ""),
    userAgent: String(firstDefined(item, "user_agent", "userAgent") || ""),
  }));
}

export async function revokeAdminSession(sessionId, csrfToken) {
  const id = String(sessionId ?? "").trim();
  const data = await apiRequest(`/auth/sessions/${encodeURIComponent(id)}`, {
    method: "DELETE",
    csrfToken,
  });
  return data?.data || data || {};
}
