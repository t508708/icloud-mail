import { isEnglishLocale, tt } from "../i18n/index.js";
import { localizePair, toNonNegInt, toPosIntOrNull } from "./coerce.js";
import { DEFAULT_PAGE_SIZE, MAX_PAGE_SIZE } from "./pagination.js";

const LEVEL_ALIASES = { warning: "warn", fatal: "error", trace: "debug" };

const SYNC_STAGE_LABELS = Object.freeze({
  queued: ["等待开始", "Queued"],
  waiting: ["等待同步资源", "Waiting for slot"],
  preparing: ["准备同步数据", "Preparing sync"],
  connecting: ["连接邮箱服务器", "Connecting to server"],
  authenticating: ["验证邮箱账户", "Authenticating mailbox"],
  scanning: ["扫描邮箱", "Scanning mailbox"],
  fetching: ["获取邮件", "Fetching messages"],
  reading: ["读取邮件", "Reading messages"],
  validating: ["核对邮件状态", "Validating state"],
  saving: ["保存同步结果", "Saving results"],
  completed: ["同步完成", "Sync completed"],
  deferred: ["等待下一轮同步", "Deferred to next cycle"],
  failed: ["同步失败", "Sync failed"],
  cancelled: ["同步已取消", "Sync cancelled"],
});

const AUTO_CREATE_STAGE_LABELS = Object.freeze({
  preparing: ["准备自动创建", "Preparing"],
  checking_account: ["检查主号状态", "Checking account"],
  checking_capacity: ["检查容量和任务", "Checking quota"],
  loading_session: ["读取登录状态", "Loading session"],
  validating_session: ["验证登录状态", "Validating session"],
  checking_forwarding: ["核对转发邮箱", "Checking forwarding"],
  initializing_forwarding: ["设置转发邮箱", "Setting forwarding"],
  preparing_key: ["准备 API Key", "Preparing API key"],
  reserving: ["向 Apple 申请邮箱", "Requesting alias"],
  saving_candidate: ["保存待确认邮箱", "Saving pending alias"],
  confirming: ["确认邮箱已创建", "Confirming alias"],
  reconciling: ["核对 Apple 邮箱列表", "Checking Apple list"],
  saving_result: ["保存创建结果", "Saving result"],
  completed: ["自动创建完成", "Completed"],
  failed: ["自动创建失败", "Failed"],
  cancelled: ["自动创建已取消", "Cancelled"],
  cooldown: ["限流暂停等待", "Waiting (rate limit)"],
});

const SYNC_TRIGGER_LABELS = Object.freeze({
  manual: ["手动同步", "Manual sync"],
  automatic: ["自动同步", "Auto sync"],
});

const FLOW_ATTRIBUTE_NAMES = new Set([
  "account_id", "request_id", "sync_run_id", "sync_batch", "sync_stage", "sync_percent", "sync_event",
  "auto_create_run_id", "auto_create_stage", "auto_create_percent", "auto_create_event", "trigger",
  "error_context", "error", "error_detail", "failed_stage", "failed_operation", "error_code", "error_class",
  "cause_category", "http_status", "retryable", "upstream_retryable", "elapsed_ms", "batch_elapsed_ms",
  "schedule_action", "scheduled_for", "attempted_at", "next_run_at", "remote_side_effect_possible",
  "pending_confirmation", "failure_state_recorded", "auto_creation_disabled", "result_state_recorded",
  "operation", "service_code_present", "service_code_fingerprint", "confirmation_attempt",
]);

function firstDefined(object, ...keys) {
  for (const key of keys) {
    if (object && object[key] !== undefined) return object[key];
  }
  return undefined;
}

function objectValue(value) {
  return value && typeof value === "object" && !Array.isArray(value) ? { ...value } : {};
}

function normalizedToken(value) {
  return String(value ?? "").trim().toLowerCase().replaceAll("-", "_");
}

function normalizedAttributeName(value) {
  return String(value ?? "")
    .trim()
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2")
    .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
    .replaceAll("-", "_")
    .toLowerCase();
}

function attributeLeaf(value) {
  const text = String(value ?? "");
  let leafStart = 0;
  let escaped = false;
  for (let index = 0; index < text.length; index += 1) {
    const ch = text[index];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === "\\") {
      escaped = true;
      continue;
    }
    if (ch === ".") leafStart = index + 1;
  }
  return text.slice(leafStart).replaceAll("\\.", ".").replaceAll("\\\\", "\\");
}

function isMeaningful(value) {
  return value !== undefined && value !== null && !(typeof value === "string" && value.trim() === "");
}

function firstMeaningful(...values) {
  for (const value of values) {
    if (isMeaningful(value)) return value;
  }
  return undefined;
}

function attributeValue(attributes, ...names) {
  for (const name of names) {
    const exact = firstDefined(attributes, name);
    if (isMeaningful(exact)) return exact;
    const normalizedName = normalizedAttributeName(name);
    const matchingKey = Object.keys(attributes).find(
      (key) => normalizedAttributeName(attributeLeaf(key)) === normalizedName && isMeaningful(attributes[key]),
    );
    if (matchingKey !== undefined) return attributes[matchingKey];
  }
  return undefined;
}

function normalizedNullableNumber(value, { minimum = 0, maximum } = {}) {
  if (value === null || value === undefined || value === "" || typeof value === "boolean") return null;
  const num = Number(value);
  if (!Number.isFinite(num)) return null;
  const bounded = Math.max(minimum, num);
  return maximum === undefined ? bounded : Math.min(maximum, bounded);
}

function normalizedNullableInteger(value, options = {}) {
  const num = normalizedNullableNumber(value, options);
  return num === null ? null : Math.trunc(num);
}

function normalizedNullableBoolean(value) {
  if (value === null || value === undefined || value === "") return null;
  if (typeof value === "boolean") return value;
  const norm = String(value).trim().toLowerCase();
  if (norm === "true" || norm === "1" || norm === "yes") return true;
  if (norm === "false" || norm === "0" || norm === "no") return false;
  return null;
}

const normalizedDiagnosticCode = (v) => String(v ?? "").trim().toUpperCase();
const normalizedNullableText = (v) => (v === null || v === undefined ? "" : String(v).trim());
const strOrEmpty = (v) => String(v ?? "");

// Declarative field specs: [outputKey, snakeKey, transform, extraRawOrAttrKeys?]
function buildKeyAliases(snakeKey, extra = []) {
  const parts = snakeKey.split("_");
  const camel = parts[0] + parts.slice(1).map((p) => p[0].toUpperCase() + p.slice(1)).join("");
  const pascal = parts
    .map((p) => (p === "id" ? "ID" : p === "http" ? "HTTP" : p[0].toUpperCase() + p.slice(1)))
    .join("");
  return Array.from(new Set([snakeKey, camel, pascal, ...extra]));
}

const RUNTIME_LOG_FIELDS = [
  ["accountId", "account_id", (v) => v ?? null],
  ["requestId", "request_id", strOrEmpty],
  ["syncRunId", "sync_run_id", strOrEmpty],
  ["syncStage", "sync_stage", normalizedToken],
  ["syncBatch", "sync_batch", (v) => normalizedNullableNumber(v, { minimum: 1 })],
  ["syncPercent", "sync_percent", (v) => normalizedNullableNumber(v, { minimum: 0, maximum: 100 })],
  ["syncEvent", "sync_event", normalizedToken],
  ["autoCreateRunId", "auto_create_run_id", strOrEmpty, ["AutoCreateRunId"]],
  ["autoCreateStage", "auto_create_stage", normalizedToken],
  ["autoCreatePercent", "auto_create_percent", (v) => normalizedNullableNumber(v, { minimum: 0, maximum: 100 })],
  ["autoCreateEvent", "auto_create_event", normalizedToken],
  ["syncTrigger", "trigger", normalizedToken],
  ["errorContext", "error_context", strOrEmpty],
  ["failedStage", "failed_stage", normalizedToken],
  ["failedOperation", "failed_operation", normalizedToken],
  ["errorCode", "error_code", normalizedDiagnosticCode],
  ["errorClass", "error_class", normalizedToken],
  ["causeCategory", "cause_category", normalizedToken],
  ["httpStatus", "http_status", (v) => normalizedNullableInteger(v, { minimum: 100, maximum: 599 })],
  ["retryable", "retryable", normalizedNullableBoolean],
  ["upstreamRetryable", "upstream_retryable", normalizedNullableBoolean],
  ["elapsedMs", "elapsed_ms", normalizedNullableInteger],
  ["batchElapsedMs", "batch_elapsed_ms", normalizedNullableInteger],
  ["scheduleAction", "schedule_action", normalizedToken],
  ["scheduledFor", "scheduled_for", normalizedNullableText],
  ["attemptedAt", "attempted_at", normalizedNullableText],
  ["nextRunAt", "next_run_at", normalizedNullableText],
  ["remoteSideEffectPossible", "remote_side_effect_possible", normalizedNullableBoolean],
  ["pendingConfirmation", "pending_confirmation", normalizedNullableBoolean],
  ["failureStateRecorded", "failure_state_recorded", normalizedNullableBoolean],
  ["autoCreationDisabled", "auto_creation_disabled", normalizedNullableBoolean],
  ["resultStateRecorded", "result_state_recorded", normalizedNullableBoolean],
  ["operation", "operation", normalizedNullableText],
  ["serviceCodePresent", "service_code_present", normalizedNullableBoolean],
  ["serviceCodeFingerprint", "service_code_fingerprint", normalizedNullableText],
  ["confirmationAttempt", "confirmation_attempt", (v) => normalizedNullableInteger(v, { minimum: 1 })],
].map(([outKey, snakeKey, transform, extra]) => [outKey, buildKeyAliases(snakeKey, extra), transform]);

export function normalizeRuntimeLogLevel(value) {
  const normalized = String(value || "info").trim().toLowerCase();
  return LEVEL_ALIASES[normalized] || normalized || "info";
}

function normalizeRuntimeLog(raw = {}) {
  const attributes = objectValue(firstDefined(raw, "attributes", "Attributes", "fields", "Fields"));
  const out = {
    id: firstDefined(raw, "id", "ID"),
    time: firstDefined(raw, "time", "Time", "created_at", "createdAt", "CreatedAt", "timestamp", "Timestamp") || null,
    level: normalizeRuntimeLogLevel(firstDefined(raw, "level", "Level")),
    message: String(firstDefined(raw, "message", "Message") || ""),
    source: String(firstDefined(raw, "source", "Source") || "system"),
  };

  for (const [outKey, keys, transform] of RUNTIME_LOG_FIELDS) {
    const val = firstMeaningful(firstDefined(raw, ...keys), attributeValue(attributes, ...keys));
    out[outKey] = transform(val);
  }

  out.errorDetail = String(
    firstMeaningful(
      firstDefined(raw, "error", "Error", "error_detail", "errorDetail", "ErrorDetail"),
      attributeValue(attributes, "error", "Error", "error_detail", "errorDetail", "ErrorDetail"),
      firstDefined(raw, "error_context", "errorContext", "ErrorContext"),
      attributeValue(attributes, "error_context", "errorContext", "ErrorContext"),
    ) ?? "",
  );
  out.attributes = attributes;
  return out;
}

export function normalizeRuntimeLogPage(data = {}) {
  const rawItems = Array.isArray(data) ? data : Array.isArray(data?.items) ? data.items : [];
  const pagination = data && !Array.isArray(data) && typeof data.pagination === "object" ? data.pagination || {} : {};
  const nextBeforeId = firstDefined(data, "next_before_id", "nextBeforeId", "NextBeforeID");
  const hasMore = Boolean(
    firstDefined(pagination, "has_more", "hasMore", "HasMore") ?? firstDefined(data, "has_more", "hasMore", "HasMore"),
  );
  const limit =
    toPosIntOrNull(firstDefined(pagination, "limit", "Limit") ?? firstDefined(data, "limit", "Limit")) ??
    (rawItems.length || DEFAULT_PAGE_SIZE);
  const offset = toNonNegInt(firstDefined(pagination, "offset", "Offset") ?? firstDefined(data, "offset", "Offset"), 0);
  const rawTotal = firstDefined(pagination, "total", "Total") ?? firstDefined(data, "total", "Total");
  const parsedTotal = Number(rawTotal);
  const total =
    rawTotal !== null && rawTotal !== undefined && rawTotal !== "" && Number.isFinite(parsedTotal) && parsedTotal >= 0
      ? Math.trunc(parsedTotal)
      : offset + rawItems.length + (hasMore ? 1 : 0);
  const bufferCapacity =
    toPosIntOrNull(firstDefined(data, "buffer_capacity", "bufferCapacity", "BufferCapacity")) ?? 0;
  const isRingBufferFull = Boolean(
    firstDefined(data, "is_ring_buffer_full", "isRingBufferFull", "IsRingBufferFull"),
  );

  return {
    items: rawItems.map(normalizeRuntimeLog),
    hasMore,
    nextBeforeId: nextBeforeId ?? null,
    total,
    limit,
    offset,
    bufferCapacity,
    isRingBufferFull,
  };
}

export function buildRuntimeLogQuery(options = {}) {
  const parameters = new URLSearchParams();
  const level = normalizeRuntimeLogLevel(options.level || "");
  const query = String(options.query || "").trim();
  const accountId = String(options.accountId ?? "").trim();
  const rawLimit = Number(options.limit);
  const limit = Number.isFinite(rawLimit)
    ? Math.min(MAX_PAGE_SIZE, Math.max(1, Math.trunc(rawLimit)))
    : DEFAULT_PAGE_SIZE;
  const rawOffset = Number(options.offset);
  const offset = Number.isFinite(rawOffset) ? Math.min(1_000_000, Math.max(0, Math.trunc(rawOffset))) : 0;
  const beforeId = String(options.beforeId ?? "").trim();
  const syncRunId = String(options.syncRunId ?? "").trim();
  const autoCreateRunId = String(options.autoCreateRunId ?? "").trim();
  const category = String(options.category ?? "").trim().toLowerCase();

  if (category === "sync" || category === "runtime") parameters.set("category", category);
  if (level && options.level) parameters.set("level", level);
  if (query) parameters.set("query", query);
  if (accountId) parameters.set("account_id", accountId);
  if (syncRunId) parameters.set("sync_run_id", syncRunId);
  if (autoCreateRunId) parameters.set("auto_create_run_id", autoCreateRunId);
  parameters.set("limit", String(limit));
  if (offset > 0) parameters.set("offset", String(offset));
  if (beforeId) parameters.set("before_id", beforeId);
  return parameters.toString();
}

function lookupStageOrTrigger(dict, rawValue, fallbackZh, fallbackEn) {
  const normalized = normalizedToken(rawValue);
  if (!normalized) return tt(fallbackZh, fallbackEn);
  if (Object.hasOwn(dict, normalized)) return localizePair(dict[normalized]);
  if (isEnglishLocale() && /[\u4e00-\u9fff]/.test(normalized)) return fallbackEn;
  return normalized.replaceAll("_", " ");
}

export function runtimeLogSyncStageLabel(stage) {
  return lookupStageOrTrigger(SYNC_STAGE_LABELS, stage, "同步步骤", "Sync step");
}

export function runtimeLogAutoCreateStageLabel(stage) {
  return lookupStageOrTrigger(AUTO_CREATE_STAGE_LABELS, stage, "自动创建步骤", "Auto-create step");
}

export function runtimeLogSyncTriggerLabel(trigger) {
  return lookupStageOrTrigger(SYNC_TRIGGER_LABELS, trigger, "邮件同步", "Mail sync");
}

export function runtimeLogLevelMeta(level) {
  switch (normalizeRuntimeLogLevel(level)) {
    case "error":
      return { label: tt("错误", "Error"), type: "danger" };
    case "warn":
      return { label: tt("警告", "Warn"), type: "warning" };
    case "debug":
      return { label: tt("调试", "Debug"), type: "info" };
    case "info":
      return { label: tt("信息", "Info"), type: "primary" };
    default:
      return { label: String(level || tt("未知", "UNKNOWN")).toUpperCase(), type: "info" };
  }
}

function runtimeLogIdentity(log) {
  if (log?.id !== undefined && log?.id !== null && String(log.id) !== "") return `id:${log.id}`;
  return [log?.time, log?.level, log?.source, log?.message].join("\u0000");
}

export function mergeRuntimeLogs(primary = [], secondary = []) {
  const seen = new Set();
  const merged = [];
  for (const log of [...primary, ...secondary]) {
    const identity = runtimeLogIdentity(log);
    if (seen.has(identity)) continue;
    seen.add(identity);
    merged.push(log);
  }
  return merged;
}

export function chronologicalRuntimeLogs(logs = []) {
  return mergeRuntimeLogs(logs, [])
    .map((log, index) => ({ log, index }))
    .sort((left, right) => {
      const leftTime = Date.parse(left.log?.time || "");
      const rightTime = Date.parse(right.log?.time || "");
      if (Number.isFinite(leftTime) && Number.isFinite(rightTime) && leftTime !== rightTime) return leftTime - rightTime;
      const leftID = Number(left.log?.id);
      const rightID = Number(right.log?.id);
      if (Number.isFinite(leftID) && Number.isFinite(rightID) && leftID !== rightID) return leftID - rightID;
      return left.index - right.index;
    })
    .map(({ log }) => log);
}

export function normalizeRuntimeApiPath(rawPath) {
  const str = String(rawPath ?? "").trim();
  if (!str) return "";
  return str
    .replaceAll("<admin-prefix>/", "/admin/")
    .replaceAll("<admin-prefix>", "/admin")
    .replace(/(^|[^:])\/{2,}/g, "$1/");
}

export function sanitizeRuntimeLogText(text) {
  const raw = String(text ?? "");
  if (!raw) return "";
  return raw
    .replaceAll("<admin-prefix>/", "/admin/")
    .replaceAll("<admin-prefix>", "/admin")
    .replace(
      /\/+(?:api\/+(?:v\d+|admin)|admin|healthz|readyz|livez|metrics)[A-Za-z0-9/_.:-]*/gi,
      (matched) => normalizeRuntimeApiPath(matched),
    );
}

const SOURCE_MATCHERS = [
  [(s) => !s || s === "system", ["系统", "System"]],
  [(s) => s.includes("http"), ["接口服务", "API Service"]],
  [(s) => s.includes("applefamily") || s.includes("family"), ["家庭与订阅", "Family & Billing"]],
  [(s) => s.includes("autocreate") || s.includes("auto_create"), ["自动创建", "Auto-Create"]],
  [(s) => s.includes("pool"), ["邮箱池", "Mailbox Pool"]],
  [(s) => s.includes("aps") || s.includes("device"), ["设备与推送", "Device & Push"]],
  [(s) => s.includes("mail") || s.includes("imap") || s.includes("sync"), ["邮件同步", "Mail Sync"]],
  [(s) => s.includes("batch") || s.includes("worker"), ["批量任务", "Batch Jobs"]],
];

export function formatRuntimeLogSourceLabel(source) {
  const raw = String(source || "system").trim().toLowerCase();
  for (const [match, pair] of SOURCE_MATCHERS) {
    if (match(raw)) return localizePair(pair);
  }
  const cleaned = sanitizeRuntimeLogText(String(source || "system").trim()).replaceAll("_", " ");
  return isEnglishLocale() && /[\u4e00-\u9fff]/.test(cleaned) ? "System Service" : cleaned;
}

function extractRawRequestPath(log) {
  const attrs = objectValue(log?.attributes);
  const attrPath =
    attributeValue(attrs, "path", "url", "uri", "route", "endpoint", "target_path") ||
    firstMeaningful(log?.path, log?.url, log?.uri, log?.route, log?.endpoint);
  if (attrPath) return normalizeRuntimeApiPath(sanitizeRuntimeLogText(String(attrPath)));
  const msg = sanitizeRuntimeLogText(log?.message || "");
  const match = msg.match(/\/+(?:api\/+(?:v\d+|admin)|admin|healthz|readyz|livez|metrics)[A-Za-z0-9/_.-]*/i);
  return match ? normalizeRuntimeApiPath(match[0]) : "";
}

export const getRuntimeLogRawPath = extractRawRequestPath;

export function describeRuntimeApiAction(logOrPath, explicitMethod = "") {
  if (!logOrPath) return "";
  if (typeof logOrPath === "string") {
    const cleanPath = normalizeRuntimeApiPath(logOrPath);
    if (!cleanPath) return "";
    const mod = describeModuleFromApiPath(cleanPath);
    const methodStr = String(explicitMethod || "").trim().toUpperCase();
    return methodStr ? `${describeMethodVerb(methodStr)} · ${mod}` : mod;
  }
  const rawPath = extractRawRequestPath(logOrPath);
  if (!rawPath) return "";
  const attrs = objectValue(logOrPath?.attributes);
  const rawMsg = sanitizeRuntimeLogText(logOrPath?.message || "").trim();
  const method =
    String(
      explicitMethod ||
        attributeValue(attrs, "method", "http_method") ||
        logOrPath?.method ||
        logOrPath?.httpMethod ||
        "",
    )
      .trim()
      .toUpperCase() || (rawMsg.match(/\b(GET|POST|PUT|PATCH|DELETE|HEAD)\b/i)?.[1] || "").toUpperCase();
  const mod = describeModuleFromApiPath(rawPath);
  return method ? `${describeMethodVerb(method)} · ${mod}` : mod;
}

const ROUTINE_PROBE_RE =
  /(?:\b(?:healthz|readyz|livez)\b|\/(?:healthz|readyz|livez|metrics)|health_probe|self[-_]check|system-self-check|(?:readiness|liveness) probe)/;

export function isRoutineProbeRuntimeLog(log) {
  if (!log || typeof log !== "object" || normalizeRuntimeLogLevel(log.level) === "error") return false;
  const haystack = `${extractRawRequestPath(log)} ${String(log.path || "")} ${String(log.message || "")} ${String(log.operation || "")}`.toLowerCase();
  return ROUTINE_PROBE_RE.test(haystack);
}

const API_PATH_MODULES = [
  [/healthz|readyz|self-check/, ["健康检查", "Health Check"]],
  [/\/sla/, ["收信与自动恢复", "Mail & Recovery"]],
  [/\/pacing/, ["请求频率", "Request Pace"]],
  [/\/egress/, ["代理检测", "Proxy Check"]],
  [/\/resource-governance/, ["存储与邮箱池", "Storage & Pool"]],
  [/\/metrics/, ["运行指标", "Metrics"]],
  [/\/key-rotation|\/crypto/, ["加密密钥", "Encryption Keys"]],
  [/\/operators/, ["操作员权限", "Operators"]],
  [/\/challenges/, ["待办验证", "Verifications"]],
  [/\/batch|\/jobs/, ["批量任务", "Batch Tasks"]],
  [/\/audit/, ["操作记录", "Audit Trail"]],
  [/\/logs/, ["运行日志", "Runtime Logs"]],
  [/\/pool/, ["邮箱池", "Mailbox Pool"]],
  [/\/inbox|\/messages|\/mail/, ["收件箱", "Inbox & Mail"]],
  [/\/family/, ["家庭共享", "Family Sharing"]],
  [/\/devices|\/aps/, ["受信任设备", "Trusted Devices"]],
  [/\/aliases|\/hme/, ["隐私邮箱", "Hide My Email"]],
  [/\/accounts/, ["账号管理", "Accounts"]],
  [/\/session|\/login|\/logout|\/password/, ["登录会话", "Sign-In"]],
];

function describeModuleFromApiPath(path) {
  const lower = String(path || "").toLowerCase();
  if (!lower) return tt("后台服务", "Admin API");
  for (const [pattern, pair] of API_PATH_MODULES) {
    if (pattern.test(lower)) return localizePair(pair);
  }
  return tt("后台接口", "Admin Service");
}

function describeMethodVerb(method) {
  const m = String(method || "").trim().toUpperCase();
  if (m === "GET" || m === "HEAD") return tt("查询", "Query");
  if (m === "POST") return tt("执行", "Execute");
  if (m === "PUT" || m === "PATCH") return tt("更新", "Update");
  if (m === "DELETE") return tt("删除", "Delete");
  return tt("调用", "Request");
}

const COMMON_BILINGUAL_PHRASES = [
  [/context deadline exceeded|client\.timeout exceeded|i\/o timeout|operation timed out/i, "请求超时，对方响应太慢", "Request timed out"],
  [/connection refused/i, "连接被拒绝", "Connection refused"],
  [/connection reset by peer|broken pipe/i, "连接中途断开", "Connection reset"],
  [/unexpected eof|\beof\b|connection closed/i, "连接意外关闭", "Connection closed"],
  [/tls handshake timeout|certificate|x509/i, "安全连接或证书出错", "TLS or certificate error"],
  [/no such host|dns|lookup .* failed/i, "域名解析失败", "DNS lookup failed"],
  [/too many requests|rate limit|http 429|\b429\b/i, "请求太频繁（429）", "Rate limited (429)"],
  [/authentication failed|invalid credentials|unauthorized|\b401\b/i, "登录已失效或密码错误", "Sign-in expired or invalid"],
  [/forbidden|\b403\b/i, "没有访问权限（403）", "Access denied (403)"],
  [/session expired/i, "登录已过期", "Session expired"],
  [/mailbox sync completed|mail sync completed|sync completed|同步完成/i, "邮件同步完成", "Mail sync done"],
  [/mailbox sync started|mail sync started|sync started|开始同步/i, "开始同步邮件", "Mail sync started"],
  [/主号同步失败|account sync failed/i, "账号同步失败", "Account sync failed"],
  [/邮件同步失败|mailbox sync failed|mail sync failed|sync failed/i, "邮件同步失败", "Mail sync failed"],
  [/no new messages|暂无新邮件/i, "没有新邮件", "No new mail"],
  [/aps connected|推送通道已连接/i, "推送已连接", "Push connected"],
  [/aps disconnected|推送通道已断开/i, "推送已断开", "Push disconnected"],
  [/reconcile completed|对账完成/i, "列表核对完成", "Check completed"],
];

function stripInlineApiPaths(text) {
  return sanitizeRuntimeLogText(String(text || ""))
    .replace(
      /\b(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(\/+(?:api|admin|healthz|readyz|livez|metrics)[^\s,;)"']*)/gi,
      (_, method, p) => `${describeMethodVerb(method)} · ${describeModuleFromApiPath(normalizeRuntimeApiPath(p))}`,
    )
    .replace(
      /\/+(?:api\/+(?:v\d+|admin)|admin)\/+[A-Za-z0-9/_.:-]+/gi,
      (p) => describeModuleFromApiPath(normalizeRuntimeApiPath(p)),
    )
    .replace(/\s{2,}/g, " ")
    .trim();
}

export function formatRuntimeLogErrorText(rawError) {
  const english = isEnglishLocale();
  const clean = stripInlineApiPaths(sanitizeRuntimeLogText(rawError));
  if (!clean) return "";
  for (const [pattern, zh, en] of COMMON_BILINGUAL_PHRASES) {
    if (pattern.test(clean)) return english ? en : zh;
  }
  return english && /[\u4e00-\u9fff]/.test(clean) ? "Run failed (open details for trace)" : clean;
}

export function formatRuntimeLogListMessage(log) {
  if (!log || typeof log !== "object") return "-";
  const english = isEnglishLocale();
  const attrs = objectValue(log.attributes);
  const rawMsg = sanitizeRuntimeLogText(log.message || "").trim();
  const rawPath = extractRawRequestPath(log);
  const method =
    String(attributeValue(attrs, "method", "http_method") || "").toUpperCase() ||
    (rawMsg.match(/\b(GET|POST|PUT|PATCH|DELETE)\b/i)?.[1] || "").toUpperCase();
  const status = log.httpStatus ?? attributeValue(attrs, "status", "http_status");

  const looksLikeHttpLog =
    Boolean(rawPath) &&
    (String(log.source || "").toLowerCase().includes("http") ||
      /^(?:http\s+)?request\s+(?:completed|failed|handled|started)/i.test(rawMsg) ||
      /^(?:GET|POST|PUT|PATCH|DELETE)\s+\//i.test(rawMsg));

  if (looksLikeHttpLog) {
    const mod = describeModuleFromApiPath(rawPath);
    const verb = describeMethodVerb(method);
    const statusNum = Number(status);
    if (Number.isFinite(statusNum) && statusNum >= 400) {
      return tt(`${verb} · ${mod}（HTTP ${statusNum}）`, `${verb} · ${mod} (HTTP ${statusNum})`);
    }
    return `${verb} · ${mod}`;
  }

  if (rawMsg) {
    const stripped = stripInlineApiPaths(rawMsg);
    for (const [pattern, zh, en] of COMMON_BILINGUAL_PHRASES) {
      if (pattern.test(stripped)) return english ? en : zh;
    }
    if (english && /[\u4e00-\u9fff]/.test(stripped)) {
      if (log.autoCreateStage) return runtimeLogAutoCreateStageLabel(log.autoCreateStage);
      if (log.syncStage) return runtimeLogSyncStageLabel(log.syncStage);
      return `${formatRuntimeLogSourceLabel(log.source)} event`;
    }
    return stripped;
  }

  if (log.autoCreateStage) return runtimeLogAutoCreateStageLabel(log.autoCreateStage);
  if (log.syncStage) return runtimeLogSyncStageLabel(log.syncStage);
  if (rawPath) return describeModuleFromApiPath(rawPath);
  return formatRuntimeLogSourceLabel(log.source);
}

const RUNTIME_OPERATION_CODE_LABELS = Object.freeze({
  reserve_alias: ["申请创建邮箱", "Request alias"],
  confirm_alias: ["确认邮箱创建", "Confirm alias"],
  create_alias: ["创建隐私邮箱", "Create alias"],
  delete_alias: ["删除隐私邮箱", "Delete alias"],
  deactivate_alias: ["停用隐私邮箱", "Pause alias"],
  reactivate_alias: ["重新启用邮箱", "Resume alias"],
  update_alias: ["更新邮箱信息", "Update alias"],
  list_aliases: ["读取邮箱列表", "List aliases"],
  list_aliases_and_check_forwarding: ["读取列表并核对转发", "List & check forwarding"],
  initialize_forwarding_target: ["设置转发邮箱", "Set forwarding"],
  update_hide_my_email_forwarding_target: ["修改转发邮箱", "Update forwarding"],
  prepare_api_key: ["准备 API Key", "Prepare API key"],
  correct_schedule_after_claim: ["更新后续计划", "Update schedule"],
  disable_creation_schedule: ["关闭自动创建", "Stop auto-create"],
  claim_schedule_slot: ["开始自动创建", "Start auto-create"],
  list_due_schedules: ["检查到期计划", "Check due plans"],
  alias_demand_sync: ["同步单个邮箱", "Sync single alias"],
  alias_sync: ["同步邮箱列表", "Sync alias list"],
  apple_account_session_checkpoint: ["保存网页登录状态", "Save web session"],
  apple_account_session_renew: ["续期网页登录", "Renew web session"],
  apple_session_projection_backfill: ["补全续期记录", "Update renewal record"],
  apple_account_session_renew_list: ["读取续期计划", "Load renewal plans"],
  apple_auto_login: ["自动重新登录", "Auto sign-in"],
  apple_auto_login_restore: ["恢复自动登录", "Restore auto sign-in"],
  validate_apple_session: ["检查登录状态", "Check sign-in"],
  refresh_apple_session: ["刷新登录状态", "Refresh sign-in"],
  device_onboard: ["添加虚拟设备", "Add virtual device"],
  device_onboard_verify: ["验证新设备", "Verify new device"],
  pool_retirement_reconcile: ["核对停用记录", "Check retired record"],
  active_mail_watch_retry: ["重试实时收信", "Retry mail watch"],
  active_mail_sleep: ["空闲暂停收信", "Pause idle watch"],
  active_mail_wake: ["恢复实时收信", "Resume mail watch"],
  active_mail_sync: ["同步新邮件", "Sync new mail"],
  forward_drain: ["处理旧转发邮件", "Process old forwards"],
  fetch: ["拉取邮件", "Fetch mail"],
  fetch_incremental: ["拉取新邮件", "Fetch new mail"],
  scan: ["扫描收件箱", "Scan inbox"],
  query: ["读取数据", "Read data"],
  exec: ["保存数据", "Save data"],
  wait_account_lock: ["等待前序任务", "Waiting for task"],
  account_no_longer_enabled: ["账号已停用", "Account disabled"],
  unknown: ["其他操作", "Other operation"],
});

const OPERATION_KEYWORD_FALLBACKS = [
  [/alias|forwarding|hme/, ["隐私邮箱操作", "Alias action"]],
  [/session|auth|login|token/, ["登录操作", "Sign-in action"]],
  [/mail|fetch|scan|imap|sync/, ["邮件同步", "Mail sync"]],
  [/pool|lease|retire|claim/, ["邮箱池操作", "Pool action"]],
  [/schedule|plan|batch|job/, ["任务操作", "Task action"]],
  [/device|aps/, ["设备操作", "Device action"]],
  [/key|crypto|rotate/, ["密钥操作", "Key action"]],
  [/query|tx|db|store/, ["数据读写", "Data action"]],
];

export function runtimeLogOperationLabel(value) {
  const english = isEnglishLocale();
  const raw = String(value ?? "").trim();
  if (!raw || raw === "-") return "-";
  if (raw.includes("/")) {
    const normPath = normalizeRuntimeApiPath(raw);
    return describeRuntimeApiAction(normPath) || sanitizeRuntimeLogText(normPath);
  }
  const key = raw
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2")
    .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
    .toLowerCase()
    .replace(/[\s.:-]+/g, "_")
    .replace(/^_+|_+$/g, "");
  if (Object.hasOwn(RUNTIME_OPERATION_CODE_LABELS, key)) {
    return english ? RUNTIME_OPERATION_CODE_LABELS[key][1] : RUNTIME_OPERATION_CODE_LABELS[key][0];
  }
  if (!english && /[\u4e00-\u9fff]/.test(raw)) return sanitizeRuntimeLogText(raw);
  if (/^[a-z][a-z0-9_.: -]*$/i.test(raw)) {
    for (const [pattern, pair] of OPERATION_KEYWORD_FALLBACKS) {
      if (pattern.test(key)) return localizePair(pair);
    }
    return tt("后台操作", "Service action");
  }
  if (english && /[\u4e00-\u9fff]/.test(raw)) return "Service action";
  return sanitizeRuntimeLogText(raw);
}

export function runtimeLogAttributesText(attributes) {
  const normalized = objectValue(attributes);
  return Object.keys(normalized).length ? sanitizeRuntimeLogText(JSON.stringify(normalized, null, 2)) : "";
}

export function runtimeLogFlowContextText(log) {
  const attributes = objectValue(log?.attributes);
  const context = {};
  for (const [key, value] of Object.entries(attributes)) {
    if (!FLOW_ATTRIBUTE_NAMES.has(normalizedAttributeName(attributeLeaf(key)))) {
      context[key] = value;
    }
  }
  return runtimeLogAttributesText(context);
}
