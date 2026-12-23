import { tt } from "../i18n/index.js";

function createStageDef({
  stage,
  order,
  label,
  labelEn,
  description,
  descriptionEn,
  emptyDetail,
  emptyDetailEn,
  optional,
}) {
  const entry = { stage, order, labelEn, descriptionEn, emptyDetailEn, optional };
  Object.defineProperties(entry, {
    label: { enumerable: true, configurable: false, get: () => tt(label, labelEn) },
    description: { enumerable: true, configurable: false, get: () => tt(description, descriptionEn) },
    emptyDetail: { enumerable: true, configurable: false, get: () => tt(emptyDetail, emptyDetailEn) },
  });
  return Object.freeze(entry);
}

export const MAIL_JOURNEY_STAGE_DEFS = Object.freeze([
  createStageDef({
    stage: "upstream_received",
    order: 1,
    label: "收到邮件",
    labelEn: "Mail Received",
    description: "从 Apple 邮件服务器或推送拉取邮件",
    descriptionEn: "Fetched from Apple mail or push feed",
    emptyDetail: "暂无收信时间记录",
    emptyDetailEn: "No receipt time recorded yet",
    optional: false,
  }),
  createStageDef({
    stage: "archived_parsed",
    order: 2,
    label: "保存并解析",
    labelEn: "Save & Parse",
    description: "检查邮件内容、匹配收件人并保存",
    descriptionEn: "Checked content, matched recipient, and saved",
    emptyDetail: "尚未完成解析与保存",
    emptyDetailEn: "Not parsed and saved yet",
    optional: false,
  }),
  createStageDef({
    stage: "otp_extracted",
    order: 3,
    label: "提取验证码",
    labelEn: "Extract Code",
    description: "从邮件中识别验证码与类型",
    descriptionEn: "Detected OTP code and mail type",
    emptyDetail: "未提取到验证码或邮件类型",
    emptyDetailEn: "No code or mail type detected",
    optional: false,
  }),
  createStageDef({
    stage: "client_picked",
    order: 4,
    label: "已读取",
    labelEn: "Read",
    description: "接口（/code、/mail/recent）或管理台首次读取",
    descriptionEn: "First read via /code, /mail/recent, or console",
    emptyDetail: "尚未被接口或管理台读取",
    emptyDetailEn: "Not read by API or console yet",
    optional: false,
  }),
  createStageDef({
    stage: "webhook_dispatched",
    order: 5,
    label: "回调推送",
    labelEn: "Webhook Push",
    description: "Webhook 推送状态码与重试次数",
    descriptionEn: "Webhook delivery status and retries",
    emptyDetail: "未配置或未触发 Webhook 推送",
    emptyDetailEn: "Webhook not configured or not sent",
    optional: false,
  }),
  createStageDef({
    stage: "unattributed_resolved",
    order: 6,
    label: "手动匹配",
    labelEn: "Manual Match",
    description: "未自动识别时的人工指定记录（可选）",
    descriptionEn: "Manual assignment when auto-match missed (optional)",
    emptyDetail: "已自动匹配，无需手动处理",
    emptyDetailEn: "Auto-matched directly",
    optional: true,
  }),
]);

export function toOptionalPositiveInt(value) {
  if (value === null || value === undefined || value === "") return null;
  const num = Number(value);
  return Number.isInteger(num) && num > 0 ? num : null;
}

export function toOptionalNonNegativeMs(value) {
  if (value === null || value === undefined || value === "") return null;
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.round(num) : null;
}

export function isValidMailJourneyTraceId(value) {
  const trimmed = String(value ?? "").trim();
  return /^mjt_[A-Za-z0-9_-]{1,128}$/.test(trimmed);
}

export function formatJourneyTotalMs(value) {
  const ms = toOptionalNonNegativeMs(value);
  if (ms === null) return "—";
  if (ms < 1000) return `${ms} ms`;
  return `${ms} ms (${(ms / 1000).toFixed(2)} s)`;
}

export function formatJourneyDeltaMs(value) {
  const ms = toOptionalNonNegativeMs(value);
  if (ms === null) return "—";
  return ms === 0 ? "0 ms" : `+${ms} ms`;
}

export function resolveJourneyStageStatusMeta(status, { recorded = true, optional = false } = {}) {
  if (!recorded) {
    return optional
      ? { status: "not_applicable", tone: "muted", label: tt("未经过", "Bypassed"), badgeClass: "" }
      : { status: "pending", tone: "muted", label: tt("待触发", "Pending"), badgeClass: "" };
  }
  const normalized = String(status ?? "").trim().toLowerCase();
  if (["ok", "completed", "succeeded", "success", "pass", "matched", "delivered", "resolved"].includes(normalized)) {
    return { status: normalized || "ok", tone: "ok", label: tt("已完成", "Completed"), badgeClass: "lg-badge--ok" };
  }
  if (["failed", "error", "rejected", "dead_letter", "timeout"].includes(normalized)) {
    return { status: normalized, tone: "danger", label: tt("异常", "Error"), badgeClass: "lg-badge--err" };
  }
  if (["warning", "warn", "degraded", "retrying", "partial", "unmatched"].includes(normalized)) {
    return { status: normalized, tone: "warn", label: tt("告警", "Warning"), badgeClass: "lg-badge--warn" };
  }
  if (["running", "in_progress", "queued", "probing", "processing"].includes(normalized)) {
    return { status: normalized, tone: "info", label: tt("进行中", "In Progress"), badgeClass: "lg-badge--info" };
  }
  if (["skipped", "not_applicable", "none", "no_otp", "disabled"].includes(normalized)) {
    return { status: normalized, tone: "muted", label: tt("已跳过", "Skipped"), badgeClass: "" };
  }
  if (normalized === "pending") {
    return { status: "pending", tone: "muted", label: tt("待触发", "Pending"), badgeClass: "" };
  }
  return {
    status: normalized || "ok",
    tone: "info",
    label: status ? String(status) : tt("已记录", "Recorded"),
    badgeClass: "lg-badge--info",
  };
}

export function normalizeJourneyEvent(rawStage) {
  if (!rawStage || typeof rawStage !== "object") return null;
  const stage = String(
    rawStage.stage ?? rawStage.event_stage ?? rawStage.event_type ?? rawStage.event ?? "",
  ).trim();
  if (!stage) return null;
  const event = {
    stage,
    status: String(rawStage.status ?? rawStage.state ?? "ok").trim(),
    occurred_at: String(
      rawStage.occurred_at ?? rawStage.occurredAt ?? rawStage.created_at ?? rawStage.createdAt ?? "",
    ).trim(),
    delta_ms: toOptionalNonNegativeMs(
      rawStage.delta_ms ?? rawStage.deltaMs ?? rawStage.duration_ms ?? rawStage.durationMs,
    ),
    detail: String(rawStage.detail ?? rawStage.message ?? rawStage.summary ?? "").trim(),
  };
  const httpStatus = toOptionalPositiveInt(rawStage.http_status ?? rawStage.httpStatus);
  if (httpStatus !== null) {
    event.http_status = httpStatus;
  }
  const attempts = toOptionalPositiveInt(
    rawStage.attempts ?? rawStage.attempt_count ?? rawStage.attemptCount,
  );
  if (attempts !== null) {
    event.attempts = attempts;
  }
  return event;
}

export const normalizeMailJourneyStage = normalizeJourneyEvent;

function extractRawJourneyStageList(source) {
  if (Array.isArray(source)) return source;
  if (!source || typeof source !== "object") return [];
  if (Array.isArray(source.stages) && source.stages.length > 0) return source.stages;
  if (Array.isArray(source.events) && source.events.length > 0) return source.events;
  if (Array.isArray(source.stages)) return source.stages;
  if (Array.isArray(source.events)) return source.events;
  return [];
}

export function buildMailJourneyTimeline(journeyOrStages) {
  const rawStages = extractRawJourneyStageList(journeyOrStages);

  const stageBuckets = new Map();
  for (const item of rawStages) {
    const normalized = normalizeJourneyEvent(item);
    if (!normalized) continue;
    const prev = stageBuckets.get(normalized.stage);
    stageBuckets.set(normalized.stage, {
      latest: normalized,
      count: (prev?.count || 0) + 1,
    });
  }

  return MAIL_JOURNEY_STAGE_DEFS.map((def) => {
    const bucket = stageBuckets.get(def.stage);
    const matched = bucket?.latest || null;
    const recorded = Boolean(matched);
    const statusMeta = resolveJourneyStageStatusMeta(matched?.status, {
      recorded,
      optional: def.optional,
    });
    const row = {
      stage: def.stage,
      order: def.order,
      label: def.label,
      description: def.description,
      optional: def.optional,
      recorded,
      status: statusMeta.status,
      tone: statusMeta.tone,
      statusLabel: statusMeta.label,
      badgeClass: statusMeta.badgeClass,
      occurred_at: matched?.occurred_at || "",
      delta_ms: matched ? matched.delta_ms : null,
      deltaLabel: matched ? formatJourneyDeltaMs(matched.delta_ms) : "—",
      detail: matched?.detail || def.emptyDetail,
      eventCount: bucket?.count || 0,
      http_status: matched?.http_status ?? null,
      attempts: matched?.attempts ?? null,
    };
    return row;
  });
}

export function normalizeMailJourney(raw) {
  if (!raw || typeof raw !== "object") return null;
  const src =
    raw.data && typeof raw.data === "object" && !Array.isArray(raw.data)
      ? raw.data
      : raw;
  const stages = extractRawJourneyStageList(src)
    .map(normalizeJourneyEvent)
    .filter(Boolean);
  const events = Array.isArray(src.events)
    ? src.events.map(normalizeJourneyEvent).filter(Boolean)
    : stages;
  return {
    trace_id: String(src.trace_id ?? src.traceId ?? "").trim(),
    message_id: toOptionalPositiveInt(src.message_id ?? src.messageId),
    account_id: toOptionalPositiveInt(src.account_id ?? src.accountId),
    alias_id: toOptionalPositiveInt(src.alias_id ?? src.aliasId),
    subject: String(src.subject ?? "").trim(),
    from_addr: String(src.from_addr ?? src.fromAddr ?? "").trim(),
    total_e2e_ms: toOptionalNonNegativeMs(src.total_e2e_ms ?? src.totalE2eMs),
    otp_matched: Boolean(src.otp_matched ?? src.otpMatched ?? false),
    stages,
    events,
    timeline: buildMailJourneyTimeline(stages),
  };
}
