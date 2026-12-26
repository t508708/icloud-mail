import { tt } from "../../i18n/index.js";
import { eventOutcome, isVerificationActivity, verificationFailed } from "../../utils/cockpitEventOutcome.js";
import { createLocalizedLookup, toNonNegInt } from "../../utils/coerce.js";
import { ADMIN_API_PREFIX } from "../../utils/runtimePath.js";
import { apiRequest } from "../client.js";
import { F, normalizeRecord } from "./schema.js";

const resolveKindBadge = createLocalizedLookup({
  mail_sync: ["同步引擎", "Mail Sync"],
  alias_create: ["自动创建", "Auto Create"],
  aps_push: ["APS 推送", "APS Push"],
  device_renewal: ["设备续期", "Device Renewal"],
  pool_pickup: ["池化取件", "Pool Pickup"],
  auth_challenge: ["认证待办", "Verification"],
  audit: ["审计", "Audit"],
  alert: ["预警", "Alert"],
  runtime: ["运行时", "Event"],
});

function normalizeSeverity(rawSeverity, kind) {
  const s = String(rawSeverity || "").trim().toLowerCase();
  if (s === "error" || s === "err" || s === "danger" || s === "fail") return "err";
  if (s === "warn" || s === "warning" || s === "degraded") return "warn";
  if (s === "ok" || s === "healthy" || s === "pass") return "ok";
  return kind === "audit" && !s ? "ok" : "info";
}

function resolveDefaultRoute(kind, accountId) {
  if (kind === "audit") return { name: "records", query: { tab: "audit" } };
  if (kind === "auth_challenge") return { name: "approvals" };
  if (kind === "aps_push" || kind === "device_renewal") return { name: "devices" };
  if (kind === "pool_pickup") return { name: "pool" };
  return accountId > 0
    ? { name: "records", query: { tab: "runtime", account_id: String(accountId) } }
    : { name: "records", query: { tab: "runtime" } };
}

export function formatMinuteBucketLabel(ts) {
  const num = Number(ts);
  const safeMs = Number.isFinite(num) ? num : Date.parse(String(ts || "")) || 0;
  return new Date(safeMs).toISOString().slice(11, 16);
}

export function formatBucketMinuteLocal(utcMinute, refNowMs = Date.now()) {
  const text = String(utcMinute || "").trim();
  const match = /^(\d{2}):(\d{2})$/.exec(text);
  if (!match) return text || "--:--";
  const ref = new Date(Number(refNowMs) || Date.now());
  let utcMs = Date.UTC(ref.getUTCFullYear(), ref.getUTCMonth(), ref.getUTCDate(), Number(match[1]), Number(match[2]));
  if (utcMs - ref.getTime() > 12 * 3600_000) utcMs -= 24 * 3600_000;
  const local = new Date(utcMs);
  const pad2 = (n) => String(n).padStart(2, "0");
  return `${pad2(local.getHours())}:${pad2(local.getMinutes())}`;
}

const BUS_THROUGHPUT_KINDS = new Set([
  "mail_sync", "alias_create", "aps_push", "auth_challenge", "device_renewal", "pool_pickup", "audit",
]);

export function classifyEventForThroughput(event) {
  if (!event || typeof event !== "object") return null;
  const kind = String(event.kind || "").trim().toLowerCase();
  if (kind === "auth_challenge") return verificationFailed(event) ? "errors" : null;
  const outcome = eventOutcome(event);
  if (kind === "audit" && outcome) return outcome === "failure" ? "errors" : null;
  const hasRawSev = event.rawSeverity !== undefined && event.rawSeverity !== null;
  const sev = String(hasRawSev ? event.rawSeverity : event.severity || "").trim().toLowerCase();
  if (sev === "error" || (!hasRawSev && sev === "err")) return "errors";
  if (sev === "info" && kind === "mail_sync") return "sync_ok";
  if (sev === "info" && kind === "alias_create") return "alias_created";
  return null;
}

export function isEventCountedInThroughput(event, { legacyLogs = false } = {}) {
  if (!event || typeof event !== "object") return false;
  if (legacyLogs) return classifyLegacyLogForThroughput(event) !== null;
  const kind = String(event.kind || "").trim().toLowerCase();
  return BUS_THROUGHPUT_KINDS.has(kind) || classifyEventForThroughput(event) !== null;
}

export function classifyLegacyLogForThroughput(event) {
  if (!event || typeof event !== "object") return null;
  const kind = String(event.kind || "").trim().toLowerCase();
  if (isVerificationActivity(event)) return verificationFailed(event) ? "errors" : null;
  const outcome = eventOutcome(event);
  if (kind === "audit" && outcome) return outcome === "failure" ? "errors" : null;
  const sev = String(event.rawSeverity ?? event.severity ?? "").trim().toLowerCase();
  if (sev === "err" || sev === "error") return "errors";
  if (sev !== "info") return null;
  const badge = String(event.badge || "").trim();
  const text = `${event.title || ""} ${event.meta || ""}`;
  if (kind === "alias_create" || badge === "自动创建" || /创建.*邮箱|新建.*邮箱|alias[._-]create|hme[._-]create/i.test(text)) {
    return "alias_created";
  }
  if (kind === "mail_sync" || ["同步引擎", "邮件同步", "收件同步", "Mail Sync"].includes(badge)) return "sync_ok";
  return null;
}

export function parseServerTimestampMs(rawTime) {
  if (typeof rawTime === "number" && Number.isFinite(rawTime) && rawTime > 0) return Math.trunc(rawTime);
  if (typeof rawTime === "string" && rawTime.trim()) {
    const parsed = Date.parse(rawTime.trim());
    if (Number.isFinite(parsed) && parsed > 0) return parsed;
  }
  return 0;
}

export function parseMinuteLabelToEpochMinute(minuteLabel, anchorEpochMin) {
  const match = /^(\d{2}):(\d{2})$/.exec(String(minuteLabel || "").trim());
  if (!match || !Number.isFinite(anchorEpochMin)) return null;
  const anchorDate = new Date(anchorEpochMin * 60_000);
  let candidateMin = Math.floor(
    Date.UTC(anchorDate.getUTCFullYear(), anchorDate.getUTCMonth(), anchorDate.getUTCDate(), Number(match[1]), Number(match[2])) / 60_000,
  );
  if (candidateMin - anchorEpochMin > 720) candidateMin -= 1440;
  else if (anchorEpochMin - candidateMin > 720) candidateMin += 1440;
  return candidateMin;
}

function emptyMinuteBucket(epochMinute) {
  return {
    epochMinute,
    minute: formatMinuteBucketLabel(epochMinute * 60_000),
    events: 0,
    sync_ok: 0,
    alias_created: 0,
    errors: 0,
  };
}

function normalizeRawBucketCounts(b) {
  const sync_ok = toNonNegInt(b.sync_ok ?? b.syncOk);
  const alias_created = toNonNegInt(b.alias_created ?? b.aliasCreated);
  const errors = toNonNegInt(b.errors ?? b.error_count ?? b.errorCount);
  const events = Math.max(toNonNegInt(b.events ?? b.total), sync_ok + alias_created + errors);
  return { events, sync_ok, alias_created, errors };
}

export function rebuildThroughputWindow(rawThroughput, { windowMinutes = 15, nowMs = Date.now() } = {}) {
  const safeWindow = Math.max(1, Math.min(60, toNonNegInt(rawThroughput?.window_minutes ?? rawThroughput?.windowMinutes ?? windowMinutes, 15) || 15));
  const safeNowMs = Number.isFinite(Number(nowMs)) && Number(nowMs) > 0 ? Number(nowMs) : Date.now();
  const currentEpochMin = Math.floor(safeNowMs / 60_000);
  const startEpochMin = currentEpochMin - (safeWindow - 1);
  const sourceBuckets = Array.isArray(rawThroughput?.buckets) ? rawThroughput.buckets : Array.isArray(rawThroughput?.buckets_15m) ? rawThroughput.buckets_15m : [];

  const byEpochMin = new Map();
  let prevResolvedMin = null;
  for (let i = sourceBuckets.length - 1; i >= 0; i -= 1) {
    const b = sourceBuckets[i];
    if (!b || typeof b !== "object") continue;
    let epochMin = Number.isInteger(b.epochMinute) && b.epochMinute > 0
      ? b.epochMinute
      : parseMinuteLabelToEpochMinute(b.minute, prevResolvedMin !== null ? prevResolvedMin : currentEpochMin);
    if (epochMin === null) continue;
    if (prevResolvedMin !== null && epochMin > prevResolvedMin) epochMin -= 1440;
    prevResolvedMin = epochMin;
    if (epochMin < startEpochMin || epochMin > currentEpochMin || byEpochMin.has(epochMin)) continue;
    byEpochMin.set(epochMin, {
      epochMinute: epochMin,
      minute: formatMinuteBucketLabel(epochMin * 60_000),
      ...normalizeRawBucketCounts(b),
    });
  }

  const buckets = Array.from({ length: safeWindow }, (_, idx) => byEpochMin.get(startEpochMin + idx) || emptyMinuteBucket(startEpochMin + idx));
  return {
    ...(rawThroughput && typeof rawThroughput === "object" ? rawThroughput : {}),
    window_minutes: safeWindow,
    windowMinutes: safeWindow,
    source: rawThroughput?.source || "server",
    buckets,
    buckets_15m: buckets,
  };
}

export function resolveIncrementalCursor({ cursorSeq = 0, requestSinceSeq = 0, requestLimit = 36, serverLatestSeq = 0, items = [] } = {}) {
  const safeCursor = toNonNegInt(cursorSeq, 0);
  const safeReqSince = toNonNegInt(requestSinceSeq, 0);
  const safeLimit = Math.max(1, toNonNegInt(requestLimit, 36));
  const list = Array.isArray(items) ? items : [];
  let maxItemSeq = 0;
  for (const item of list) {
    const seq = toNonNegInt(item?.seq, 0);
    if (seq > maxItemSeq) maxItemSeq = seq;
  }
  const safeLatest = Math.max(toNonNegInt(serverLatestSeq, 0), maxItemSeq);

  if (safeReqSince === 0) {
    return { nextCursorSeq: Math.max(safeCursor, maxItemSeq, safeLatest), serverLatestSeq: safeLatest, hasMoreBacklog: false, serverReset: false };
  }
  if (safeLatest < safeReqSince) {
    const hasMore = list.length >= safeLimit && maxItemSeq < safeLatest && maxItemSeq > 0;
    return { nextCursorSeq: hasMore ? maxItemSeq : Math.max(maxItemSeq, safeLatest), serverLatestSeq: safeLatest, hasMoreBacklog: hasMore, serverReset: true };
  }
  if (list.length >= safeLimit && maxItemSeq < safeLatest) {
    return { nextCursorSeq: Math.max(safeCursor, maxItemSeq), serverLatestSeq: safeLatest, hasMoreBacklog: maxItemSeq > safeReqSince, serverReset: false };
  }
  return { nextCursorSeq: Math.max(safeCursor, maxItemSeq, safeLatest), serverLatestSeq: safeLatest, hasMoreBacklog: false, serverReset: false };
}

export function aggregateThroughputBuckets(events = [], { windowMinutes = 15, nowMs = Date.now(), legacyLogs = false } = {}) {
  const safeWindow = Math.max(1, Math.min(60, toNonNegInt(windowMinutes, 15) || 15));
  const currentEpochMin = Math.floor((Number(nowMs) || Date.now()) / 60_000);
  const startEpochMin = currentEpochMin - (safeWindow - 1);
  const buckets = Array.from({ length: safeWindow }, (_, idx) => emptyMinuteBucket(startEpochMin + idx));
  const classify = legacyLogs ? classifyLegacyLogForThroughput : classifyEventForThroughput;
  const seenUids = new Set();
  for (const ev of Array.isArray(events) ? events : []) {
    if (!ev || typeof ev !== "object" || (ev.uid && seenUids.has(ev.uid))) continue;
    if (ev.uid) seenUids.add(ev.uid);
    const counted = isEventCountedInThroughput(ev, { legacyLogs });
    const metricKey = classify(ev);
    const rawTime = Number(ev.sortTime) > 0 ? Number(ev.sortTime) : Date.parse(String(ev.occurred_at || ev.timestamp || ""));
    if (!counted || !Number.isFinite(rawTime) || rawTime <= 0) continue;
    const slotIndex = Math.floor(rawTime / 60_000) - startEpochMin;
    if (slotIndex >= 0 && slotIndex < buckets.length) {
      buckets[slotIndex].events += 1;
      if (metricKey) buckets[slotIndex][metricKey] += 1;
    }
  }
  return { window_minutes: safeWindow, windowMinutes: safeWindow, source: "local", buckets, buckets_15m: buckets };
}

export function summarizeThroughput(rawThroughput, { windowMinutes = 15, nowMs = Date.now() } = {}) {
  const candidateBuckets = Array.isArray(rawThroughput?.buckets) ? rawThroughput.buckets : Array.isArray(rawThroughput?.buckets_15m) ? rawThroughput.buckets_15m : null;
  const normalized = candidateBuckets && candidateBuckets.length > 0 ? { ...rawThroughput, buckets: candidateBuckets } : aggregateThroughputBuckets([], { windowMinutes, nowMs });
  let totalSyncOk = 0, totalAliasCreated = 0, totalErrors = 0, totalOther = 0, totalEvents = 0, peakPerMinute = 1;
  const buckets = normalized.buckets.map((b) => {
    const { events: total, sync_ok, alias_created, errors } = normalizeRawBucketCounts(b);
    const other = Math.max(0, total - (sync_ok + alias_created + errors));
    totalSyncOk += sync_ok;
    totalAliasCreated += alias_created;
    totalErrors += errors;
    totalOther += other;
    totalEvents += total;
    if (total > peakPerMinute) peakPerMinute = total;
    return { minute: String(b.minute || ""), events: total, sync_ok, alias_created, errors, other, total };
  });
  return {
    windowMinutes: toNonNegInt(normalized.window_minutes ?? normalized.windowMinutes, windowMinutes) || 15,
    source: normalized.source || "server",
    buckets, totalSyncOk, totalAliasCreated, totalErrors, totalOther, totalEvents, peakPerMinute,
  };
}

const STREAM_EVENT_SCHEMA = {
  id: F.raw(null, "id", "event_id"),
  seq: F.int(0),
  kind: F.nonEmpty("runtime"),
  category: F.trim(""),
  rawSeverity: F.fn((v) => {
    const token = String(v ?? "").trim().toLowerCase();
    return token === "err" ? "error" : token || "info";
  }, "rawSeverity", "severity"),
  severity: F.fn((v, _s, out) => normalizeSeverity(v ?? out.rawSeverity, out.kind)),
  repeat_count: F.fn((v) => Math.max(1, toNonNegInt(v, 1) || 1)).dual(),
  account_id: F.int(0).dual(),
  occurred_at: F.isoDate(null, "occurred_at", "timestamp", "time", "createdAt"),
  timestamp: (_s, out) => out.occurred_at,
  sortTime: F.fn((v, _s, out) => (Number.isFinite(Number(v)) && Number(v) > 0 ? Number(v) : Date.parse(String(out.occurred_at || "")) || 0)),
  uid: F.fn((v, src, out) => String(v || (out.seq > 0 ? `ev-${out.seq}` : `${out.kind}-${out.sortTime}-${src.title || ""}`)).trim()),
  actor: F.trim("", "actor", "username", "operator", "admin_username"),
  target: F.fn((v, _s, out) => String(v || (out.account_id > 0 ? `account:${out.account_id}` : "")).trim(), "target", "resource_id"),
  action: F.trim("", "action", "operation"),
  operation: F.trim(""),
  result: F.trim(""),
  errorCode: F.trim(""),
  reason: F.trim(""),
  resource_type: F.trim(""),
  resource_id: F.raw(null),
  badge: F.fn((v, _s, out) =>
    String(v || "").trim() || (out.severity === "err" ? tt("错误", "Error") : out.severity === "warn" ? tt("预警", "Alert") : resolveKindBadge(out.kind, ["实时事件", "Event"])),
  ),
  badge_en: F.trim(""),
  summary: F.trim("", "summary", "summary_zh"),
  summary_en: F.trim("", "summary_en", "title_en"),
  title: F.fn((v, _s, out) => String(out.summary || v || tt("系统实时事件", "System event")), "title", "message", "operation", "action"),
  title_en: (_s, out) => out.summary_en,
  meta: F.fn((v, _s, out) => String(v || "").trim() || (out.account_id > 0 ? tt(`账号 #${out.account_id}`, `Account #${out.account_id}`) : "")),
  meta_en: F.trim(""),
  route: (_s, out) => {
    const r = _s.route && typeof _s.route === "object" ? _s.route : null;
    const t = _s.to && (typeof _s.to === "object" || typeof _s.to === "string") ? _s.to : null;
    return r || t || resolveDefaultRoute(out.kind, out.account_id);
  },
  to: (_s, out) => out.route,
};

export function normalizeCockpitStreamEvent(raw = {}) {
  if (!raw || typeof raw !== "object") return null;
  return normalizeRecord(raw, STREAM_EVENT_SCHEMA);
}

export function normalizeCockpitThroughput(rawThroughput, fallbackBuckets15m = null) {
  const sourceObj = Array.isArray(rawThroughput)
    ? { window_minutes: 15, buckets: rawThroughput }
    : rawThroughput && typeof rawThroughput === "object"
      ? rawThroughput
      : Array.isArray(fallbackBuckets15m)
        ? { window_minutes: 15, buckets: fallbackBuckets15m }
        : null;
  if (!sourceObj) return null;
  const rawBuckets = Array.isArray(sourceObj.buckets) ? sourceObj.buckets : Array.isArray(sourceObj.buckets_15m) ? sourceObj.buckets_15m : Array.isArray(fallbackBuckets15m) ? fallbackBuckets15m : null;
  if (!rawBuckets) return null;
  const windowMinutes = Math.max(1, toNonNegInt(sourceObj.window_minutes ?? sourceObj.windowMinutes, 15));
  const buckets = rawBuckets
    .filter((b) => b && typeof b === "object")
    .map((b) => ({
      ...(Number.isInteger(b.epochMinute) ? { epochMinute: b.epochMinute } : {}),
      minute: String(b.minute ?? ""),
      ...normalizeRawBucketCounts(b),
    }));
  return { window_minutes: windowMinutes, windowMinutes, buckets, buckets_15m: buckets };
}

export function buildCockpitEventStreamUrl({ sinceSeq = 0, since_seq, apiPrefix, adminPath } = {}) {
  const normalizedAdminPath = String(adminPath ?? "").trim().replace(/\/+$/, "");
  const prefix = normalizedAdminPath
    ? `${normalizedAdminPath.startsWith("/") ? normalizedAdminPath : `/${normalizedAdminPath}`}/api/v1`
    : String(apiPrefix || ADMIN_API_PREFIX).replace(/\/+$/, "");
  const seq = toNonNegInt(sinceSeq ?? since_seq, 0);
  return seq > 0 ? `${prefix}/events/stream?${new URLSearchParams({ since_seq: String(seq) }).toString()}` : `${prefix}/events/stream`;
}

export async function getRecentCockpitEvents({ limit = 50, sinceSeq = 0, since_seq, signal } = {}) {
  const safeLimit = Math.max(1, Math.min(200, toNonNegInt(limit, 50) || 50));
  const params = new URLSearchParams({ limit: String(safeLimit), since_seq: String(toNonNegInt(sinceSeq ?? since_seq, 0)) });
  const data = await apiRequest(`/events/recent?${params.toString()}`, { method: "GET", signal });
  const res = data?.data || data || {};
  const rawItems = Array.isArray(res.items) ? res.items : Array.isArray(res) ? res : [];
  const items = rawItems.map(normalizeCockpitStreamEvent).filter(Boolean);
  let latestSeq = toNonNegInt(res.latest_seq ?? res.latestSeq, 0);
  for (const item of items) if (item.seq > latestSeq) latestSeq = item.seq;
  const throughput = normalizeCockpitThroughput(res.throughput, res.buckets_15m ?? res.buckets15m);
  return {
    latest_seq: latestSeq, latestSeq,
    resync: Boolean(res.resync),
    server_time: res.server_time ?? res.time ?? null,
    items, throughput,
    buckets_15m: throughput?.buckets || [],
  };
}
