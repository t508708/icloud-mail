import { tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { normalizeMailJourney } from "../../utils/mailJourney.js";

export * from "../../utils/mailJourney.js";

function normalizeMessageIdParam(messageId) {
  if (typeof messageId === "number") {
    if (!Number.isInteger(messageId) || messageId <= 0) {
      throw new RangeError(tt("邮件 ID 必须为正整数。", "Message ID must be a positive integer."));
    }
    return String(messageId);
  }
  const normalized = String(messageId ?? "").trim();
  if (!normalized) {
    throw new TypeError(tt("查询邮件旅程需要提供有效的邮件 ID。", "A valid message ID is required to load the mail journey."));
  }
  if (/^-?\d+$/.test(normalized) && Number(normalized) <= 0) {
    throw new RangeError(tt("邮件 ID 必须为正整数。", "Message ID must be a positive integer."));
  }
  return normalized;
}

function normalizeTraceIdParam(traceId) {
  const normalized = String(traceId ?? "").trim();
  if (!normalized) {
    throw new TypeError(tt("查询邮件旅程需要提供有效的 Trace ID。", "A valid Trace ID is required to load the mail journey."));
  }
  return normalized;
}

export async function getMailMessageJourney(messageId, { signal } = {}) {
  const id = normalizeMessageIdParam(messageId);
  const data = await apiRequest(`/inbox/messages/${encodeURIComponent(id)}/journey`, {
    method: "GET",
    signal,
  });
  return normalizeMailJourney(data);
}

export async function getMailJourneyByTraceId(traceId, { signal } = {}) {
  const normalized = normalizeTraceIdParam(traceId);
  const params = new URLSearchParams({ trace_id: normalized });
  const data = await apiRequest(`/inbox/journey?${params.toString()}`, {
    method: "GET",
    signal,
  });
  return normalizeMailJourney(data);
}
