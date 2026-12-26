import { tt } from "../../i18n/index.js";
import { ApiError, apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { isPlainObject, unwrapApiData } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";

export const DEFAULT_WEBHOOK_DELIVERY_LIMIT = 50;
export const MAX_WEBHOOK_DELIVERY_LIMIT = 200;
export const REPLAYABLE_WEBHOOK_STATUSES = Object.freeze(["dead_letter"]);

function firstNonEmptyString(...candidates) {
  for (const candidate of candidates) {
    if (candidate != null && String(candidate).trim() !== "") return String(candidate).trim();
  }
  return "";
}

export function isReplayableWebhookStatus(statusOrDelivery) {
  if (isPlainObject(statusOrDelivery)) {
    if (typeof statusOrDelivery.can_replay === "boolean") return statusOrDelivery.can_replay;
    if (typeof statusOrDelivery.canReplay === "boolean") return statusOrDelivery.canReplay;
    const itemStatus = String(statusOrDelivery.status ?? statusOrDelivery.state ?? "").trim().toLowerCase();
    return REPLAYABLE_WEBHOOK_STATUSES.includes(itemStatus);
  }
  return REPLAYABLE_WEBHOOK_STATUSES.includes(String(statusOrDelivery ?? "").trim().toLowerCase());
}

const WEBHOOK_DELIVERY_SCHEMA = {
  id: F.raw(null, "id", "delivery_id"),
  deliveryId: F.fn((_v, src, out, fb) =>
    firstNonEmptyString(src.event_id, src.eventId, src.delivery_id, src.deliveryId, fb?.deliveryId, out.id),
  ),
  clientId: F.raw(null).dual(),
  project: F.str("", "project", "client_name", "project_name"),
  event: F.str("", "event", "event_type"),
  targetUrl: F.str("", "target_url", "webhook_url", "url"),
  status: F.lowerRaw("pending", "status", "state"),
  canReplay: F.fn((_v, src, out, fb) => {
    for (const obj of [src, fb]) {
      if (!obj) continue;
      if (typeof obj.can_replay === "boolean") return obj.can_replay;
      if (typeof obj.canReplay === "boolean") return obj.canReplay;
    }
    return isReplayableWebhookStatus(out.status);
  }).dual(),
  httpStatus: F.int(0, "http_status", "status_code", "response_status").dual(),
  durationMs: F.int(0, "duration_ms", "latency_ms", "elapsed_ms").dual(),
  attempts: F.int(0, "attempts", "attempt_count", "retry_count"),
  maxAttempts: F.int(0),
  errorSummary: F.fn((_v, src, out, fb) => {
    const val = firstDefined(src, "error_summary", "errorSummary", "last_error", "lastError", "error_message", "error");
    return String(val ?? (out.status === "delivered" ? "" : (firstDefined(fb || {}, "errorSummary") ?? "")));
  }).dual(),
  signature: F.str("", "signature", "signature_header", "x_icloudmail_signature"),
  createdAt: F.raw(null),
  updatedAt: F.fn((v, _s, out) => v ?? out.createdAt, "updated_at", "delivered_at", "last_attempt_at"),
  replayedAt: F.raw(null),
};

export function normalizePoolWebhookDelivery(raw = {}, fallback = {}) {
  return normalizeRecord(raw, WEBHOOK_DELIVERY_SCHEMA, { fallback });
}

export function normalizePoolWebhookSummary(rawSummary, items = []) {
  const countBy = (target) => items.reduce((acc, item) => (item?.status === target ? acc + 1 : acc), 0);
  const pendingFallback = items.reduce(
    (acc, item) => (item?.status && !["dead_letter", "failed", "delivered"].includes(item.status) ? acc + 1 : acc),
    0,
  );
  return normalizeRecord(rawSummary, {
    deadLetter: F.int(countBy("dead_letter"), "dead_letter", "dead_letter_count").dual(),
    failed: F.int(countBy("failed"), "failed", "failed_count"),
    delivered: F.int(countBy("delivered"), "delivered", "delivered_count"),
    pending: F.int(pendingFallback, "pending", "retrying", "pending_count"),
    total: F.fn((v, _s, out) => integerAtLeast(v, 0, Math.max(items.length, out.deadLetter + out.failed + out.delivered + out.pending)), "total", "total_count"),
  });
}

export function buildWebhookDeliveriesQuery(params = {}) {
  const rawLimit = params?.limit;
  const hasExplicitLimit = rawLimit !== undefined && rawLimit !== null && String(rawLimit).trim() !== "";
  const parsedLimit = Number(rawLimit);
  const limit = hasExplicitLimit && Number.isFinite(parsedLimit)
    ? Math.min(MAX_WEBHOOK_DELIVERY_LIMIT, Math.max(1, Math.trunc(parsedLimit)))
    : DEFAULT_WEBHOOK_DELIVERY_LIMIT;
  const offset = Math.min(1_000_000, integerAtLeast(params?.offset, 0, 0));
  const clientId = String(params?.client_id ?? params?.clientId ?? "").trim();
  const status = String(params?.status ?? "").trim().toLowerCase();

  const qs = new URLSearchParams();
  if (clientId) qs.set("client_id", clientId);
  if (status && status !== "all") qs.set("status", status);
  qs.set("limit", String(limit));
  qs.set("offset", String(offset));
  return { qs, limit, offset, clientId, status };
}

export async function listPoolWebhookDeliveries(params = {}, options = {}) {
  const { qs, limit, offset } = buildWebhookDeliveriesQuery(params);
  const data = await apiRequest(`/pool/webhooks/deliveries?${qs.toString()}`, { method: "GET", signal: options?.signal });
  const unwrapped = isPlainObject(data?.data) ? data.data : (data ?? {});
  const rawItems = Array.isArray(unwrapped) ? unwrapped : listFrom(unwrapped, "items", "deliveries", "records");
  const items = rawItems.map((item) => normalizePoolWebhookDelivery(item));
  const total = integerAtLeast(firstDefined(unwrapped, "total", "Total", "count"), 0, items.length);
  const summarySource = isPlainObject(unwrapped?.summary)
    ? unwrapped.summary
    : isPlainObject(unwrapped)
      ? { ...unwrapped, total: firstDefined(unwrapped, "summary_total", "summaryTotal") }
      : {};
  return { items, total, limit, offset, summary: normalizePoolWebhookSummary(summarySource, items) };
}

export async function replayPoolWebhookDelivery(id, options = {}) {
  const normalizedId = String(id ?? "").trim();
  if (!normalizedId) {
    throw new ApiError({ status: 400, code: "INVALID_DELIVERY_ID", message: tt("缺少待重放的投递记录编号。", "Missing delivery ID to replay.") });
  }
  const csrfToken = typeof options === "string" ? options : String(options?.csrfToken ?? "");
  const signal = typeof options === "object" ? options?.signal : undefined;
  const body = typeof options === "object" && options?.body !== undefined ? options.body : {};
  const data = await apiRequest(`/pool/webhooks/deliveries/${encodeURIComponent(normalizedId)}/replay`, {
    method: "POST", body, csrfToken, signal,
  });
  const raw = data?.delivery || data?.item || unwrapApiData(data);
  return normalizePoolWebhookDelivery(raw, { id: typeof id === "number" ? id : normalizedId });
}

export function sanitizePoolApiKey(rawKey) {
  return String(rawKey ?? "").trim().replace(/^Bearer\s+/i, "").trim();
}

export function buildSandboxRequestHeaders(poolApiKey) {
  const cleanKey = sanitizePoolApiKey(poolApiKey);
  if (!cleanKey || !cleanKey.startsWith("pool_") || cleanKey.length <= 5) {
    throw new ApiError({
      status: 400,
      code: "INVALID_POOL_API_KEY",
      message: tt("请填入以 pool_ 开头的有效项目 API Key。", "Enter a valid project API key starting with pool_."),
    });
  }
  return { Accept: "application/json", "Content-Type": "application/json", Authorization: `Bearer ${cleanKey}` };
}

export function buildSandboxRequestPayload(input = {}) {
  const rawMode = typeof input === "string" ? input : input && typeof input === "object" ? input.mode : "";
  return { mode: String(rawMode ?? "").trim().toLowerCase() === "webhook" ? "webhook" : "lease" };
}

function pickHeaderCaseInsensitive(bag, headerName) {
  if (!bag || typeof bag !== "object") return "";
  const lower = headerName.toLowerCase();
  for (const [k, v] of Object.entries(bag)) {
    if (String(k).toLowerCase() === lower && v != null && String(v).trim() !== "") return String(v).trim();
  }
  return "";
}

export function extractSandboxSignatureHeaders(payload = {}, responseHeaders = null) {
  const src = payload && typeof payload === "object" ? payload : {};
  const headerBag =
    src.signature_headers || src.signatureHeaders || src.webhook_headers || src.webhookHeaders || src.headers || src.delivery?.headers || {};
  const readHeader = (name, ...fallbackFields) => {
    const fromBag = pickHeaderCaseInsensitive(headerBag, name);
    if (fromBag) return fromBag;
    const fromField = firstDefined(src, ...fallbackFields);
    if (fromField != null && String(fromField).trim() !== "") return String(fromField).trim();
    const fromHttp = responseHeaders?.get?.(name);
    return fromHttp ? String(fromHttp).trim() : "";
  };
  return {
    "X-ICloudMail-Signature": readHeader("X-ICloudMail-Signature", "signature", "x_icloudmail_signature"),
    "X-ICloudMail-Timestamp": readHeader("X-ICloudMail-Timestamp", "timestamp", "x_icloudmail_timestamp"),
    "X-ICloudMail-Event": readHeader("X-ICloudMail-Event", "event", "event_type", "eventType"),
    "X-ICloudMail-Delivery-ID": firstNonEmptyString(
      src.event_id, src.eventId,
      pickHeaderCaseInsensitive(headerBag, "X-ICloudMail-Delivery-ID"),
      pickHeaderCaseInsensitive(headerBag, "X-ICloudMail-Event-ID"),
      responseHeaders?.get?.("X-ICloudMail-Delivery-ID"),
      src.delivery_id, src.deliveryId,
    ),
  };
}

export async function simulatePoolSandbox(poolApiKey, payload = {}, options = {}) {
  const headers = buildSandboxRequestHeaders(poolApiKey);
  const signal = options?.signal;
  if (signal?.aborted) throw new DOMException("Request aborted", "AbortError");
  const fetchImpl = options?.fetchImpl ?? globalThis.fetch;
  if (typeof fetchImpl !== "function") {
    throw new ApiError({ status: 0, code: "FETCH_UNAVAILABLE", message: tt("当前运行环境不支持 fetch 请求。", "Fetch is not available in this environment.") });
  }
  const endpoint = options?.endpoint || "/api/v1/pool/sandbox/simulate";
  const requestBody = buildSandboxRequestPayload(payload);

  let response;
  try {
    response = await fetchImpl(endpoint, {
      method: "POST", headers, body: JSON.stringify(requestBody), credentials: "omit", cache: "no-store", signal,
    });
  } catch (err) {
    if (signal?.aborted || err?.name === "AbortError") throw new DOMException("Request aborted", "AbortError");
    throw new ApiError({ status: 0, code: "NETWORK_ERROR", message: tt("无法连接沙箱联调接口，请检查网络后重试。", "Unable to reach the sandbox endpoint. Check your network and try again.") });
  }

  let parsed = null;
  if (response.status !== 204) {
    const contentType = response.headers?.get?.("content-type") || "";
    if (contentType.includes("application/json")) {
      parsed = await response.json().catch(() => null);
    } else {
      const text = await response.text().catch(() => "");
      if (text) {
        try { parsed = JSON.parse(text); } catch { parsed = { error: { message: text } }; }
      }
    }
  }

  if (!response.ok) {
    const envelope = parsed?.error || {};
    throw new ApiError({
      status: response.status,
      code: envelope.code || "SANDBOX_REQUEST_FAILED",
      message: envelope.message || tt(`沙箱模拟请求失败（HTTP ${response.status}）`, `Sandbox request failed (HTTP ${response.status})`),
      requestId: envelope.request_id || response.headers?.get?.("X-Request-ID") || "",
      fields: envelope.fields || null,
      details: envelope.details || null,
      data: parsed?.data ?? parsed ?? null,
    });
  }

  const unwrapped = unwrapApiData(parsed);
  return {
    status: response.status,
    requestHeaders: headers,
    requestBody,
    data: unwrapped,
    raw: parsed ?? unwrapped,
    signatureHeaders: extractSandboxSignatureHeaders(unwrapped, response.headers),
  };
}
