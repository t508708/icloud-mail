import { tt as defaultTt } from "../i18n/index.js";
import { formatTime } from "./format.js";

export const IMMEDIATE_START_THRESHOLD_MS = 1000;

const TERMINAL_JOB_STATUSES = new Set([
  "completed",
  "succeeded",
  "failed",
  "cancelled",
  "canceled",
  "partial_failed",
  "dead_letter",
  "interrupted",
  "timeout",
]);

export function pickJobTs(job, ...keys) {
  if (!job || typeof job !== "object") return "";
  for (const key of keys) {
    const val = job[key];
    if (val !== undefined && val !== null && String(val).trim() !== "") {
      return val;
    }
  }
  return "";
}

export function isQueuedJob(status) {
  const s = String(status || "").trim().toLowerCase();
  return s === "queued" || s === "pending";
}

export function isCompletedJob(status) {
  const s = String(status || "").trim().toLowerCase();
  return s === "completed" || s === "succeeded";
}

export function isTerminalJob(status) {
  const s = String(status || "").trim().toLowerCase();
  return TERMINAL_JOB_STATUSES.has(s);
}

export function resolveJobCreatedAt(job) {
  return pickJobTs(job, "created_at", "createdAt");
}

export function resolveJobStartedAt(job) {
  // Strictly read genuine started_at/startedAt; never fabricate from created_at.
  return pickJobTs(job, "started_at", "startedAt");
}

export function resolveJobFinishedAt(job) {
  const direct = pickJobTs(job, "finished_at", "finishedAt", "completed_at", "completedAt");
  if (direct) return direct;
  return isTerminalJob(job?.status) ? pickJobTs(job, "updated_at", "updatedAt") : "";
}

export function resolveJobUpdatedAt(job) {
  return (
    pickJobTs(job, "updated_at", "updatedAt") ||
    resolveJobFinishedAt(job) ||
    resolveJobStartedAt(job) ||
    resolveJobCreatedAt(job)
  );
}

export function formatQueueWaitSuffix(waitMs, tt = defaultTt) {
  if (!Number.isFinite(waitMs) || waitMs < IMMEDIATE_START_THRESHOLD_MS) return "";
  const totalSec = Math.max(1, Math.round(waitMs / 1000));
  if (totalSec < 60) {
    return tt("（排队 {s}s）", " (Queued {s}s)", { s: totalSec });
  }
  if (totalSec < 3600) {
    const m = Math.floor(totalSec / 60);
    const s = totalSec % 60;
    return s > 0
      ? tt("（排队 {m}m{s}s）", " (Queued {m}m {s}s)", { m, s })
      : tt("（排队 {m}m）", " (Queued {m}m)", { m });
  }
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  return m > 0
    ? tt("（排队 {h}h{m}m）", " (Queued {h}h {m}m)", { h, m })
    : tt("（排队 {h}h）", " (Queued {h}h)", { h });
}

export function classifyTaskStartTiming(job) {
  const startedRaw = resolveJobStartedAt(job);
  if (!startedRaw) {
    let missingState = "pending";
    if (isCompletedJob(job?.status)) {
      missingState = "legacy_unrecorded";
    } else if (isTerminalJob(job?.status)) {
      missingState = "not_started";
    }
    return {
      state: missingState,
      startedAt: "",
      createdAt: resolveJobCreatedAt(job),
      deltaMs: null,
    };
  }
  const createdRaw = resolveJobCreatedAt(job);
  const startedMs = Date.parse(String(startedRaw));
  const createdMs = createdRaw ? Date.parse(String(createdRaw)) : NaN;
  if (Number.isFinite(startedMs) && Number.isFinite(createdMs)) {
    const deltaMs = startedMs - createdMs;
    if (Math.abs(deltaMs) < IMMEDIATE_START_THRESHOLD_MS) {
      return {
        state: "immediate",
        startedAt: startedRaw,
        createdAt: createdRaw,
        deltaMs,
      };
    }
    if (deltaMs >= IMMEDIATE_START_THRESHOLD_MS) {
      return {
        state: "queued_then_started",
        startedAt: startedRaw,
        createdAt: createdRaw,
        deltaMs,
      };
    }
  }
  return {
    state: "started",
    startedAt: startedRaw,
    createdAt: createdRaw,
    deltaMs: null,
  };
}

export function formatTaskCreatedLabel(job, { emptyPlaceholder = "—", formatFn = formatTime } = {}) {
  const created = resolveJobCreatedAt(job);
  return created ? formatFn(created, { seconds: true }) : emptyPlaceholder;
}

export function formatTaskStartedLabel(
  job,
  {
    tt = defaultTt,
    formatFn = formatTime,
    notStartedLabel,
    legacyUnrecordedLabel,
    pendingLabel,
    includeQueueWait = true,
  } = {},
) {
  const timing = classifyTaskStartTiming(job);
  if (timing.state === "legacy_unrecorded") {
    return legacyUnrecordedLabel || tt("历史未记录", "Not recorded");
  }
  if (timing.state === "not_started") {
    return notStartedLabel || tt("未启动", "Not started");
  }
  if (timing.state === "pending") {
    return pendingLabel || tt("待启动", "Pending");
  }
  const baseText = formatFn(timing.startedAt, { seconds: true });
  if (timing.state === "immediate") {
    return `${baseText}${tt("（创建即启动）", " (Immediate start)")}`;
  }
  if (timing.state === "queued_then_started" && includeQueueWait) {
    return `${baseText}${formatQueueWaitSuffix(timing.deltaMs, tt)}`;
  }
  return baseText;
}

export function formatTaskFinishedLabel(
  job,
  {
    tt = defaultTt,
    formatFn = formatTime,
    emptyPlaceholder = "—",
  } = {},
) {
  const finished = resolveJobFinishedAt(job);
  if (finished) {
    return formatFn(finished, { seconds: true });
  }
  if (isTerminalJob(job?.status)) {
    return emptyPlaceholder;
  }
  return isQueuedJob(job?.status) ? tt("排队中", "Queued") : tt("进行中", "In progress");
}

export function extractClockHm(tsValue, formatFn = formatTime) {
  if (!tsValue) return "";
  const formatted = formatFn(tsValue, { seconds: false });
  const m = String(formatted || "").match(/\b(\d{2}:\d{2})\b/);
  return m ? m[1] : "";
}
