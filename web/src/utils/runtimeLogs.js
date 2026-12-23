import { isEnglishLocale, tt } from "../i18n/index.js";
import {
  DEFAULT_PAGE_SIZE,
  MAX_PAGE_SIZE,
} from "./pagination.js";

const LEVEL_ALIASES = {
  warning: "warn",
  fatal: "error",
  trace: "debug",
};

const SYNC_STAGE_LABELS = Object.freeze({
  queued: "等待开始",
  waiting: "等待同步资源",
  preparing: "准备同步数据",
  connecting: "连接邮箱服务器",
  authenticating: "验证邮箱账户",
  scanning: "扫描邮箱",
  fetching: "获取邮件",
  reading: "读取邮件",
  validating: "核对邮件状态",
  saving: "保存同步结果",
  completed: "同步完成",
  deferred: "等待下一轮同步",
  failed: "同步失败",
  cancelled: "同步已取消",
});

const SYNC_STAGE_LABELS_EN = Object.freeze({
  queued: "Queued",
  waiting: "Waiting for slot",
  preparing: "Preparing sync",
  connecting: "Connecting to server",
  authenticating: "Authenticating mailbox",
  scanning: "Scanning mailbox",
  fetching: "Fetching messages",
  reading: "Reading messages",
  validating: "Validating state",
  saving: "Saving results",
  completed: "Sync completed",
  deferred: "Deferred to next cycle",
  failed: "Sync failed",
  cancelled: "Sync cancelled",
});

const AUTO_CREATE_STAGE_LABELS = Object.freeze({
  preparing: "准备自动创建",
  checking_account: "检查主号状态",
  checking_capacity: "检查容量和任务",
  loading_session: "读取登录状态",
  validating_session: "验证登录状态",
  checking_forwarding: "核对转发邮箱",
  initializing_forwarding: "设置转发邮箱",
  preparing_key: "准备 API Key",
  reserving: "向 Apple 申请邮箱",
  saving_candidate: "保存待确认邮箱",
  confirming: "确认邮箱已创建",
  reconciling: "核对 Apple 邮箱列表",
  saving_result: "保存创建结果",
  completed: "自动创建完成",
  failed: "自动创建失败",
  cancelled: "自动创建已取消",
  cooldown: "限流暂停等待",
});

const AUTO_CREATE_STAGE_LABELS_EN = Object.freeze({
  preparing: "Preparing",
  checking_account: "Checking account",
  checking_capacity: "Checking quota",
  loading_session: "Loading session",
  validating_session: "Validating session",
  checking_forwarding: "Checking forwarding",
  initializing_forwarding: "Setting forwarding",
  preparing_key: "Preparing API key",
  reserving: "Requesting alias",
  saving_candidate: "Saving pending alias",
  confirming: "Confirming alias",
  reconciling: "Checking Apple list",
  saving_result: "Saving result",
  completed: "Completed",
  failed: "Failed",
  cancelled: "Cancelled",
  cooldown: "Waiting (rate limit)",
});

const SYNC_TRIGGER_LABELS = Object.freeze({
  manual: "手动同步",
  automatic: "自动同步",
});

const SYNC_TRIGGER_LABELS_EN = Object.freeze({
  manual: "Manual sync",
  automatic: "Auto sync",
});

const FLOW_ATTRIBUTE_NAMES = new Set([
  "account_id",
  "request_id",
  "sync_run_id",
  "sync_batch",
  "sync_stage",
  "sync_percent",
  "sync_event",
  "auto_create_run_id",
  "auto_create_stage",
  "auto_create_percent",
  "auto_create_event",
  "trigger",
  "error_context",
  "error",
  "error_detail",
  "failed_stage",
  "failed_operation",
  "error_code",
  "error_class",
  "cause_category",
  "http_status",
  "retryable",
  "upstream_retryable",
  "elapsed_ms",
  "batch_elapsed_ms",
  "schedule_action",
  "scheduled_for",
  "attempted_at",
  "next_run_at",
  "remote_side_effect_possible",
  "pending_confirmation",
  "failure_state_recorded",
  "auto_creation_disabled",
  "result_state_recorded",
  "operation",
  "service_code_present",
  "service_code_fingerprint",
  "confirmation_attempt",
]);

function firstDefined(object, ...keys) {
  for (const key of keys) {
    if (object && object[key] !== undefined) {
      return object[key];
    }
  }
  return undefined;
}

function objectValue(value) {
  return value && typeof value === "object" && !Array.isArray(value)
    ? { ...value }
    : {};
}

function normalizedToken(value) {
  return String(value ?? "")
    .trim()
    .toLowerCase()
    .replaceAll("-", "_");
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
    const character = text[index];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (character === "\\") {
      escaped = true;
      continue;
    }
    if (character === ".") leafStart = index + 1;
  }
  return text
    .slice(leafStart)
    .replaceAll("\\.", ".")
    .replaceAll("\\\\", "\\");
}

function isMeaningful(value) {
  return (
    value !== undefined &&
    value !== null &&
    !(typeof value === "string" && value.trim() === "")
  );
}

function firstMeaningful(...values) {
  for (const value of values) {
    if (!isMeaningful(value)) continue;
    return value;
  }
  return undefined;
}

function valueWithAttributeFallback(value, attributes, ...names) {
  return firstMeaningful(value, attributeValue(attributes, ...names));
}

function attributeValue(attributes, ...names) {
  for (const name of names) {
    const exact = firstDefined(attributes, name);
    if (isMeaningful(exact)) return exact;

    const normalizedName = normalizedAttributeName(name);
    const matchingKey = Object.keys(attributes).find((key) => {
      const leaf = attributeLeaf(key);
      return (
        normalizedAttributeName(leaf) === normalizedName &&
        isMeaningful(attributes[key])
      );
    });
    if (matchingKey !== undefined) return attributes[matchingKey];
  }
  return undefined;
}

function normalizedNullableNumber(value, { minimum = 0, maximum } = {}) {
  if (value === null || value === undefined || value === "" || typeof value === "boolean") {
    return null;
  }
  const number = Number(value);
  if (!Number.isFinite(number)) return null;
  const bounded = Math.max(minimum, number);
  return maximum === undefined ? bounded : Math.min(maximum, bounded);
}

function normalizedNullableInteger(value, options = {}) {
  const number = normalizedNullableNumber(value, options);
  return number === null ? null : Math.trunc(number);
}

function normalizedNullableBoolean(value) {
  if (value === null || value === undefined || value === "") return null;
  if (typeof value === "boolean") return value;
  const normalized = String(value).trim().toLowerCase();
  if (["true", "1", "yes"].includes(normalized)) return true;
  if (["false", "0", "no"].includes(normalized)) return false;
  return null;
}

function normalizedDiagnosticCode(value) {
  const normalized = String(value ?? "").trim();
  return normalized ? normalized.toUpperCase() : "";
}

function normalizedNullableText(value) {
  return value === null || value === undefined ? "" : String(value).trim();
}

export function normalizeRuntimeLogLevel(value) {
  const normalized = String(value || "info").trim().toLowerCase();
  return LEVEL_ALIASES[normalized] || normalized || "info";
}

export function normalizeRuntimeLog(raw = {}) {
  const attributes = objectValue(
    firstDefined(raw, "attributes", "Attributes", "fields", "Fields"),
  );
  const accountId = firstDefined(
    raw,
    "account_id",
    "accountId",
    "AccountID",
  );
  const requestId = firstDefined(
    raw,
    "request_id",
    "requestId",
    "RequestID",
  );
  const syncRunId = firstDefined(
    raw,
    "sync_run_id",
    "syncRunId",
    "SyncRunID",
  );
  const syncStage = firstDefined(raw, "sync_stage", "syncStage", "SyncStage");
  const syncBatch = firstDefined(raw, "sync_batch", "syncBatch", "SyncBatch");
  const syncPercent = firstDefined(
    raw,
    "sync_percent",
    "syncPercent",
    "SyncPercent",
  );
  const syncEvent = firstDefined(raw, "sync_event", "syncEvent", "SyncEvent");
  const autoCreateRunId = firstDefined(
    raw,
    "auto_create_run_id",
    "autoCreateRunId",
    "AutoCreateRunID",
    "AutoCreateRunId",
  );
  const autoCreateStage = firstDefined(
    raw,
    "auto_create_stage",
    "autoCreateStage",
    "AutoCreateStage",
  );
  const autoCreatePercent = firstDefined(
    raw,
    "auto_create_percent",
    "autoCreatePercent",
    "AutoCreatePercent",
  );
  const autoCreateEvent = firstDefined(
    raw,
    "auto_create_event",
    "autoCreateEvent",
    "AutoCreateEvent",
  );
  const syncTrigger = firstDefined(raw, "trigger", "Trigger");
  const errorContext = firstDefined(
    raw,
    "error_context",
    "errorContext",
    "ErrorContext",
  );
  const failedStage = firstDefined(
    raw,
    "failed_stage",
    "failedStage",
    "FailedStage",
  );
  const errorDetail = firstDefined(
    raw,
    "error",
    "Error",
    "error_detail",
    "errorDetail",
    "ErrorDetail",
  );
  const failedOperation = firstDefined(
    raw,
    "failed_operation",
    "failedOperation",
    "FailedOperation",
  );
  const errorCode = firstDefined(raw, "error_code", "errorCode", "ErrorCode");
  const errorClass = firstDefined(
    raw,
    "error_class",
    "errorClass",
    "ErrorClass",
  );
  const causeCategory = firstDefined(
    raw,
    "cause_category",
    "causeCategory",
    "CauseCategory",
  );
  const httpStatus = firstDefined(
    raw,
    "http_status",
    "httpStatus",
    "HTTPStatus",
  );
  const retryable = firstDefined(raw, "retryable", "Retryable");
  const upstreamRetryable = firstDefined(
    raw,
    "upstream_retryable",
    "upstreamRetryable",
    "UpstreamRetryable",
  );
  const elapsedMs = firstDefined(raw, "elapsed_ms", "elapsedMs", "ElapsedMs");
  const batchElapsedMs = firstDefined(
    raw,
    "batch_elapsed_ms",
    "batchElapsedMs",
    "BatchElapsedMs",
  );
  const scheduleAction = firstDefined(
    raw,
    "schedule_action",
    "scheduleAction",
    "ScheduleAction",
  );
  const scheduledFor = firstDefined(
    raw,
    "scheduled_for",
    "scheduledFor",
    "ScheduledFor",
  );
  const attemptedAt = firstDefined(
    raw,
    "attempted_at",
    "attemptedAt",
    "AttemptedAt",
  );
  const nextRunAt = firstDefined(raw, "next_run_at", "nextRunAt", "NextRunAt");
  const remoteSideEffectPossible = firstDefined(
    raw,
    "remote_side_effect_possible",
    "remoteSideEffectPossible",
    "RemoteSideEffectPossible",
  );
  const pendingConfirmation = firstDefined(
    raw,
    "pending_confirmation",
    "pendingConfirmation",
    "PendingConfirmation",
  );
  const failureStateRecorded = firstDefined(
    raw,
    "failure_state_recorded",
    "failureStateRecorded",
    "FailureStateRecorded",
  );
  const autoCreationDisabled = firstDefined(
    raw,
    "auto_creation_disabled",
    "autoCreationDisabled",
    "AutoCreationDisabled",
  );
  const resultStateRecorded = firstDefined(
    raw,
    "result_state_recorded",
    "resultStateRecorded",
    "ResultStateRecorded",
  );
  const operation = firstDefined(raw, "operation", "Operation");
  const serviceCodePresent = firstDefined(
    raw,
    "service_code_present",
    "serviceCodePresent",
    "ServiceCodePresent",
  );
  const serviceCodeFingerprint = firstDefined(
    raw,
    "service_code_fingerprint",
    "serviceCodeFingerprint",
    "ServiceCodeFingerprint",
  );
  const confirmationAttempt = firstDefined(
    raw,
    "confirmation_attempt",
    "confirmationAttempt",
    "ConfirmationAttempt",
  );

  return {
    id: firstDefined(raw, "id", "ID"),
    time:
      firstDefined(
        raw,
        "time",
        "Time",
        "created_at",
        "createdAt",
        "CreatedAt",
        "timestamp",
        "Timestamp",
      ) || null,
    level: normalizeRuntimeLogLevel(firstDefined(raw, "level", "Level")),
    message: String(firstDefined(raw, "message", "Message") || ""),
    source: String(firstDefined(raw, "source", "Source") || "system"),
    accountId:
      valueWithAttributeFallback(
        accountId,
        attributes,
        "account_id",
        "accountId",
        "AccountID",
      ) ?? null,
    requestId: String(
      valueWithAttributeFallback(
        requestId,
        attributes,
        "request_id",
        "requestId",
        "RequestID",
      ) ?? "",
    ),
    syncRunId: String(
      valueWithAttributeFallback(
        syncRunId,
        attributes,
        "sync_run_id",
        "syncRunId",
        "SyncRunID",
      ) ?? "",
    ),
    syncStage: normalizedToken(
      valueWithAttributeFallback(
        syncStage,
        attributes,
        "sync_stage",
        "syncStage",
        "SyncStage",
      ),
    ),
    syncBatch: normalizedNullableNumber(
      valueWithAttributeFallback(
        syncBatch,
        attributes,
        "sync_batch",
        "syncBatch",
        "SyncBatch",
      ),
      { minimum: 1 },
    ),
    syncPercent: normalizedNullableNumber(
      valueWithAttributeFallback(
        syncPercent,
        attributes,
        "sync_percent",
        "syncPercent",
        "SyncPercent",
      ),
      { minimum: 0, maximum: 100 },
    ),
    syncEvent: normalizedToken(
      valueWithAttributeFallback(
        syncEvent,
        attributes,
        "sync_event",
        "syncEvent",
        "SyncEvent",
      ),
    ),
    autoCreateRunId: String(
      valueWithAttributeFallback(
        autoCreateRunId,
        attributes,
        "auto_create_run_id",
        "autoCreateRunId",
        "AutoCreateRunID",
        "AutoCreateRunId",
      ) ?? "",
    ),
    autoCreateStage: normalizedToken(
      valueWithAttributeFallback(
        autoCreateStage,
        attributes,
        "auto_create_stage",
        "autoCreateStage",
        "AutoCreateStage",
      ),
    ),
    autoCreatePercent: normalizedNullableNumber(
      valueWithAttributeFallback(
        autoCreatePercent,
        attributes,
        "auto_create_percent",
        "autoCreatePercent",
        "AutoCreatePercent",
      ),
      { minimum: 0, maximum: 100 },
    ),
    autoCreateEvent: normalizedToken(
      valueWithAttributeFallback(
        autoCreateEvent,
        attributes,
        "auto_create_event",
        "autoCreateEvent",
        "AutoCreateEvent",
      ),
    ),
    syncTrigger: normalizedToken(
      valueWithAttributeFallback(syncTrigger, attributes, "trigger", "Trigger"),
    ),
    errorContext: String(
      valueWithAttributeFallback(
        errorContext,
        attributes,
        "error_context",
        "errorContext",
        "ErrorContext",
      ) ?? "",
    ),
    failedStage: normalizedToken(
      valueWithAttributeFallback(
        failedStage,
        attributes,
        "failed_stage",
        "failedStage",
        "FailedStage",
      ),
    ),
    errorDetail: String(
      firstMeaningful(
        errorDetail,
        attributeValue(
          attributes,
          "error",
          "Error",
          "error_detail",
          "errorDetail",
          "ErrorDetail",
        ),
        errorContext,
        attributeValue(
          attributes,
          "error_context",
          "errorContext",
          "ErrorContext",
        ),
      ) ?? "",
    ),
    failedOperation: normalizedToken(
      valueWithAttributeFallback(
        failedOperation,
        attributes,
        "failed_operation",
        "failedOperation",
        "FailedOperation",
      ),
    ),
    errorCode: normalizedDiagnosticCode(
      valueWithAttributeFallback(
        errorCode,
        attributes,
        "error_code",
        "errorCode",
        "ErrorCode",
      ),
    ),
    errorClass: normalizedToken(
      valueWithAttributeFallback(
        errorClass,
        attributes,
        "error_class",
        "errorClass",
        "ErrorClass",
      ),
    ),
    causeCategory: normalizedToken(
      valueWithAttributeFallback(
        causeCategory,
        attributes,
        "cause_category",
        "causeCategory",
        "CauseCategory",
      ),
    ),
    httpStatus: normalizedNullableInteger(
      valueWithAttributeFallback(
        httpStatus,
        attributes,
        "http_status",
        "httpStatus",
        "HTTPStatus",
      ),
      { minimum: 100, maximum: 599 },
    ),
    retryable: normalizedNullableBoolean(
      valueWithAttributeFallback(retryable, attributes, "retryable", "Retryable"),
    ),
    upstreamRetryable: normalizedNullableBoolean(
      valueWithAttributeFallback(
        upstreamRetryable,
        attributes,
        "upstream_retryable",
        "upstreamRetryable",
        "UpstreamRetryable",
      ),
    ),
    elapsedMs: normalizedNullableInteger(
      valueWithAttributeFallback(
        elapsedMs,
        attributes,
        "elapsed_ms",
        "elapsedMs",
        "ElapsedMs",
      ),
    ),
    batchElapsedMs: normalizedNullableInteger(
      valueWithAttributeFallback(
        batchElapsedMs,
        attributes,
        "batch_elapsed_ms",
        "batchElapsedMs",
        "BatchElapsedMs",
      ),
    ),
    scheduleAction: normalizedToken(
      valueWithAttributeFallback(
        scheduleAction,
        attributes,
        "schedule_action",
        "scheduleAction",
        "ScheduleAction",
      ),
    ),
    scheduledFor: normalizedNullableText(
      valueWithAttributeFallback(
        scheduledFor,
        attributes,
        "scheduled_for",
        "scheduledFor",
        "ScheduledFor",
      ),
    ),
    attemptedAt: normalizedNullableText(
      valueWithAttributeFallback(
        attemptedAt,
        attributes,
        "attempted_at",
        "attemptedAt",
        "AttemptedAt",
      ),
    ),
    nextRunAt: normalizedNullableText(
      valueWithAttributeFallback(
        nextRunAt,
        attributes,
        "next_run_at",
        "nextRunAt",
        "NextRunAt",
      ),
    ),
    remoteSideEffectPossible: normalizedNullableBoolean(
      valueWithAttributeFallback(
        remoteSideEffectPossible,
        attributes,
        "remote_side_effect_possible",
        "remoteSideEffectPossible",
        "RemoteSideEffectPossible",
      ),
    ),
    pendingConfirmation: normalizedNullableBoolean(
      valueWithAttributeFallback(
        pendingConfirmation,
        attributes,
        "pending_confirmation",
        "pendingConfirmation",
        "PendingConfirmation",
      ),
    ),
    failureStateRecorded: normalizedNullableBoolean(
      valueWithAttributeFallback(
        failureStateRecorded,
        attributes,
        "failure_state_recorded",
        "failureStateRecorded",
        "FailureStateRecorded",
      ),
    ),
    autoCreationDisabled: normalizedNullableBoolean(
      valueWithAttributeFallback(
        autoCreationDisabled,
        attributes,
        "auto_creation_disabled",
        "autoCreationDisabled",
        "AutoCreationDisabled",
      ),
    ),
    resultStateRecorded: normalizedNullableBoolean(
      valueWithAttributeFallback(
        resultStateRecorded,
        attributes,
        "result_state_recorded",
        "resultStateRecorded",
        "ResultStateRecorded",
      ),
    ),
    operation: normalizedNullableText(
      valueWithAttributeFallback(operation, attributes, "operation", "Operation"),
    ),
    serviceCodePresent: normalizedNullableBoolean(
      valueWithAttributeFallback(
        serviceCodePresent,
        attributes,
        "service_code_present",
        "serviceCodePresent",
        "ServiceCodePresent",
      ),
    ),
    serviceCodeFingerprint: normalizedNullableText(
      valueWithAttributeFallback(
        serviceCodeFingerprint,
        attributes,
        "service_code_fingerprint",
        "serviceCodeFingerprint",
        "ServiceCodeFingerprint",
      ),
    ),
    confirmationAttempt: normalizedNullableInteger(
      valueWithAttributeFallback(
        confirmationAttempt,
        attributes,
        "confirmation_attempt",
        "confirmationAttempt",
        "ConfirmationAttempt",
      ),
      { minimum: 1 },
    ),
    attributes,
  };
}

export function normalizeRuntimeLogPage(data = {}) {
  const rawItems = Array.isArray(data)
    ? data
    : Array.isArray(data?.items)
      ? data.items
      : [];
  const pagination =
    data && !Array.isArray(data) && typeof data.pagination === "object"
      ? data.pagination || {}
      : {};
  const nextBeforeId = firstDefined(
    data,
    "next_before_id",
    "nextBeforeId",
    "NextBeforeID",
  );
  const hasMore = Boolean(
    firstDefined(pagination, "has_more", "hasMore", "HasMore") ??
      firstDefined(data, "has_more", "hasMore", "HasMore"),
  );
  const rawLimit = Number(
    firstDefined(pagination, "limit", "Limit") ??
      firstDefined(data, "limit", "Limit"),
  );
  const limit = Number.isFinite(rawLimit) && rawLimit > 0
    ? Math.trunc(rawLimit)
    : rawItems.length || DEFAULT_PAGE_SIZE;
  const rawOffset = Number(
    firstDefined(pagination, "offset", "Offset") ??
      firstDefined(data, "offset", "Offset"),
  );
  const offset = Number.isFinite(rawOffset) && rawOffset >= 0
    ? Math.trunc(rawOffset)
    : 0;
  const rawTotal = Number(
    firstDefined(pagination, "total", "Total") ??
      firstDefined(data, "total", "Total"),
  );
  const total = Number.isFinite(rawTotal) && rawTotal >= 0
    ? Math.trunc(rawTotal)
    : offset + rawItems.length + (hasMore ? 1 : 0);
  const rawCapacity = Number(
    firstDefined(data, "buffer_capacity", "bufferCapacity", "BufferCapacity"),
  );
  const bufferCapacity = Number.isFinite(rawCapacity) && rawCapacity > 0
    ? Math.trunc(rawCapacity)
    : 0;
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
  const offset = Number.isFinite(rawOffset)
    ? Math.min(1_000_000, Math.max(0, Math.trunc(rawOffset)))
    : 0;
  const beforeId = String(options.beforeId ?? "").trim();
  const syncRunId = String(options.syncRunId ?? "").trim();
  const autoCreateRunId = String(options.autoCreateRunId ?? "").trim();
  const category = String(options.category ?? "").trim().toLowerCase();

  if (category === "sync" || category === "runtime") {
    parameters.set("category", category);
  }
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

export function runtimeLogSyncStageLabel(stage) {
  const normalized = normalizedToken(stage);
  if (!normalized) return tt("同步步骤", "Sync step");
  const english = isEnglishLocale();
  const dict = english ? SYNC_STAGE_LABELS_EN : SYNC_STAGE_LABELS;
  if (dict[normalized]) return dict[normalized];
  if (english && /[\u4e00-\u9fff]/.test(normalized)) return "Sync step";
  return normalized.replaceAll("_", " ");
}

export function runtimeLogAutoCreateStageLabel(stage) {
  const normalized = normalizedToken(stage);
  if (!normalized) return tt("自动创建步骤", "Auto-create step");
  const english = isEnglishLocale();
  const dict = english ? AUTO_CREATE_STAGE_LABELS_EN : AUTO_CREATE_STAGE_LABELS;
  if (dict[normalized]) return dict[normalized];
  if (english && /[\u4e00-\u9fff]/.test(normalized)) return "Auto-create step";
  return normalized.replaceAll("_", " ");
}

export function runtimeLogSyncTriggerLabel(trigger) {
  const normalized = normalizedToken(trigger);
  if (!normalized) return tt("邮件同步", "Mail sync");
  const english = isEnglishLocale();
  const dict = english ? SYNC_TRIGGER_LABELS_EN : SYNC_TRIGGER_LABELS;
  if (dict[normalized]) return dict[normalized];
  if (english && /[\u4e00-\u9fff]/.test(normalized)) return "Mail sync";
  return normalized.replaceAll("_", " ");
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
  if (log?.id !== undefined && log?.id !== null && String(log.id) !== "") {
    return `id:${log.id}`;
  }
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
      if (Number.isFinite(leftTime) && Number.isFinite(rightTime) && leftTime !== rightTime) {
        return leftTime - rightTime;
      }

      const leftID = Number(left.log?.id);
      const rightID = Number(right.log?.id);
      if (Number.isFinite(leftID) && Number.isFinite(rightID) && leftID !== rightID) {
        return leftID - rightID;
      }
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

export function formatRuntimeLogSourceLabel(source) {
  const raw = String(source || "system").trim().toLowerCase();
  if (!raw || raw === "system") return tt("系统", "System");
  if (raw === "httpserver" || raw.includes("httpserver") || raw.includes("http")) {
    return tt("接口服务", "API Service");
  }
  if (raw.includes("applefamily") || raw.includes("family")) {
    return tt("家庭与订阅", "Family & Billing");
  }
  if (raw.includes("autocreate") || raw.includes("auto_create")) {
    return tt("自动创建", "Auto-Create");
  }
  if (raw.includes("pool")) return tt("邮箱池", "Mailbox Pool");
  if (raw.includes("aps") || raw.includes("device")) {
    return tt("设备与推送", "Device & Push");
  }
  if (raw.includes("mail") || raw.includes("imap") || raw.includes("sync")) {
    return tt("邮件同步", "Mail Sync");
  }
  if (raw.includes("batch") || raw.includes("worker")) {
    return tt("批量任务", "Batch Jobs");
  }
  const cleaned = sanitizeRuntimeLogText(String(source || "system").trim()).replaceAll("_", " ");
  if (isEnglishLocale() && /[\u4e00-\u9fff]/.test(cleaned)) {
    return "System Service";
  }
  return cleaned;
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

export function getRuntimeLogRawPath(log) {
  return extractRawRequestPath(log);
}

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
      .toUpperCase() ||
    (rawMsg.match(/\b(GET|POST|PUT|PATCH|DELETE|HEAD)\b/i)?.[1] || "").toUpperCase();
  const mod = describeModuleFromApiPath(rawPath);
  return method ? `${describeMethodVerb(method)} · ${mod}` : mod;
}

export function isRoutineProbeRuntimeLog(log) {
  if (!log || typeof log !== "object") return false;
  if (normalizeRuntimeLogLevel(log.level) === "error") return false;
  const path = `${extractRawRequestPath(log)} ${String(log.path || "")}`.toLowerCase();
  const msg = String(log.message || "").toLowerCase();
  const op = String(log.operation || "").toLowerCase();
  const haystack = `${path} ${msg} ${op}`;
  return (
    /\b(?:healthz|readyz|livez)\b/.test(haystack) ||
    haystack.includes("/healthz") ||
    haystack.includes("/readyz") ||
    haystack.includes("/livez") ||
    haystack.includes("/metrics") ||
    haystack.includes("health_probe") ||
    haystack.includes("self-check") ||
    haystack.includes("self_check") ||
    haystack.includes("system-self-check") ||
    haystack.includes("readiness probe") ||
    haystack.includes("liveness probe")
  );
}

export function isSyncRelatedRuntimeLog(log) {
  if (!log || typeof log !== "object") return false;
  if (isRoutineProbeRuntimeLog(log)) return false;
  if (
    log.syncRunId ||
    log.autoCreateRunId ||
    log.syncStage ||
    log.autoCreateStage ||
    log.syncEvent ||
    log.autoCreateEvent ||
    log.syncTrigger
  ) {
    return true;
  }
  const source = String(log.source || "").toLowerCase();
  const op = String(log.operation || "").toLowerCase();
  const msg = String(log.message || "").toLowerCase();
  if (source.includes("httpserver")) {
    const path = extractRawRequestPath(log).toLowerCase();
    const attrs = objectValue(log.attributes);
    const method = String(attributeValue(attrs, "method", "http_method") || "").toUpperCase();
    if (method === "GET") return false;
    return /\/(?:sync|inbox\/sync|aliases\/sync)/.test(path);
  }
  return /(?:mail|imap|hme|alias|sync|aps|autocreate|auto_create|fetch|inbox|reconcil|同步|收信|邮件|对账)/i.test(
    `${source} ${op} ${msg}`,
  );
}

function describeModuleFromApiPath(path) {
  const lower = String(path || "").toLowerCase();
  if (!lower) return tt("后台服务", "Admin API");
  if (lower.includes("healthz") || lower.includes("readyz") || lower.includes("self-check")) {
    return tt("健康检查", "Health Check");
  }
  if (lower.includes("/sla")) return tt("收信与自动恢复", "Mail & Recovery");
  if (lower.includes("/pacing")) return tt("请求频率", "Request Pace");
  if (lower.includes("/egress")) return tt("代理检测", "Proxy Check");
  if (lower.includes("/resource-governance")) return tt("存储与邮箱池", "Storage & Pool");
  if (lower.includes("/metrics")) return tt("运行指标", "Metrics");
  if (lower.includes("/key-rotation") || lower.includes("/crypto")) {
    return tt("加密密钥", "Encryption Keys");
  }
  if (lower.includes("/operators")) return tt("操作员权限", "Operators");
  if (lower.includes("/challenges")) return tt("待办验证", "Verifications");
  if (lower.includes("/batch") || lower.includes("/jobs")) return tt("批量任务", "Batch Tasks");
  if (lower.includes("/audit")) return tt("操作记录", "Audit Trail");
  if (lower.includes("/logs")) return tt("运行日志", "Runtime Logs");
  if (lower.includes("/pool")) return tt("邮箱池", "Mailbox Pool");
  if (lower.includes("/inbox") || lower.includes("/messages") || lower.includes("/mail")) {
    return tt("收件箱", "Inbox & Mail");
  }
  if (lower.includes("/family")) return tt("家庭共享", "Family Sharing");
  if (lower.includes("/devices") || lower.includes("/aps")) return tt("受信任设备", "Trusted Devices");
  if (lower.includes("/aliases") || lower.includes("/hme")) return tt("隐私邮箱", "Hide My Email");
  if (lower.includes("/accounts")) return tt("账号管理", "Accounts");
  if (lower.includes("/session") || lower.includes("/login") || lower.includes("/logout") || lower.includes("/password")) {
    return tt("登录会话", "Sign-In");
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
    if (pattern.test(clean)) {
      return english ? en : zh;
    }
  }
  if (english && /[\u4e00-\u9fff]/.test(clean)) {
    return "Run failed (open details for trace)";
  }
  return clean;
}

// List-view summary formatter (#24 + #32): removes raw /api/v1/... paths from list rows and translates raw messages.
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
      return tt(
        `${verb} · ${mod}（HTTP ${statusNum}）`,
        `${verb} · ${mod} (HTTP ${statusNum})`,
      );
    }
    return tt(`${verb} · ${mod}`, `${verb} · ${mod}`);
  }

  if (rawMsg) {
    const stripped = stripInlineApiPaths(rawMsg);
    for (const [pattern, zh, en] of COMMON_BILINGUAL_PHRASES) {
      if (pattern.test(stripped)) {
        return english ? en : zh;
      }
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
  const hit = RUNTIME_OPERATION_CODE_LABELS[key];
  if (hit) return english ? hit[1] : hit[0];
  if (!english && /[\u4e00-\u9fff]/.test(raw)) {
    return sanitizeRuntimeLogText(raw);
  }
  if (/^[a-z][a-z0-9_.: -]*$/i.test(raw)) {
    if (key.includes("alias") || key.includes("forwarding") || key.includes("hme")) {
      return tt("隐私邮箱操作", "Alias action");
    }
    if (key.includes("session") || key.includes("auth") || key.includes("login") || key.includes("token")) {
      return tt("登录操作", "Sign-in action");
    }
    if (key.includes("mail") || key.includes("fetch") || key.includes("scan") || key.includes("imap") || key.includes("sync")) {
      return tt("邮件同步", "Mail sync");
    }
    if (key.includes("pool") || key.includes("lease") || key.includes("retire") || key.includes("claim")) {
      return tt("邮箱池操作", "Pool action");
    }
    if (key.includes("schedule") || key.includes("plan") || key.includes("batch") || key.includes("job")) {
      return tt("任务操作", "Task action");
    }
    if (key.includes("device") || key.includes("aps")) {
      return tt("设备操作", "Device action");
    }
    if (key.includes("key") || key.includes("crypto") || key.includes("rotate")) {
      return tt("密钥操作", "Key action");
    }
    if (key.includes("query") || key.includes("tx") || key.includes("db") || key.includes("store")) {
      return tt("数据读写", "Data action");
    }
    return tt("后台操作", "Service action");
  }
  if (english && /[\u4e00-\u9fff]/.test(raw)) {
    return "Service action";
  }
  return sanitizeRuntimeLogText(raw);
}

export function runtimeLogAttributesText(attributes) {
  const normalized = objectValue(attributes);
  if (!Object.keys(normalized).length) return "";
  return sanitizeRuntimeLogText(JSON.stringify(normalized, null, 2));
}

export function runtimeLogFlowContextText(log) {
  const attributes = objectValue(log?.attributes);
  const context = {};
  for (const [key, value] of Object.entries(attributes)) {
    const attributeName = normalizedAttributeName(attributeLeaf(key));
    if (!FLOW_ATTRIBUTE_NAMES.has(attributeName)) {
      context[key] = value;
    }
  }
  return runtimeLogAttributesText(context);
}
