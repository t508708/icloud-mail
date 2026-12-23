import { tt } from "../../i18n/index.js";
import { ApiError, apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";

export const DEFAULT_WEBHOOK_DELIVERY_LIMIT = 50;
export const MAX_WEBHOOK_DELIVERY_LIMIT = 200;
export const REPLAYABLE_WEBHOOK_STATUSES = Object.freeze(["dead_letter"]);

function firstNonEmptyString(...candidates) {
  for (const candidate of candidates) {
    if (candidate != null && String(candidate).trim() !== "") {
      return String(candidate).trim();
    }
  }
  return "";
}

export function isReplayableWebhookStatus(statusOrDelivery) {
  if (
    statusOrDelivery &&
    typeof statusOrDelivery === "object" &&
    !Array.isArray(statusOrDelivery)
  ) {
    if (typeof statusOrDelivery.can_replay === "boolean") {
      return statusOrDelivery.can_replay;
    }
    if (typeof statusOrDelivery.canReplay === "boolean") {
      return statusOrDelivery.canReplay;
    }
    const itemStatus = String(statusOrDelivery.status ?? statusOrDelivery.state ?? "")
      .trim()
      .toLowerCase();
    return REPLAYABLE_WEBHOOK_STATUSES.includes(itemStatus);
  }
  const normalized = String(statusOrDelivery ?? "").trim().toLowerCase();
  return REPLAYABLE_WEBHOOK_STATUSES.includes(normalized);
}

export function normalizePoolWebhookDelivery(raw = {}, fallback = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const fb = fallback && typeof fallback === "object" ? fallback : {};

  const id =
    firstDefined(src, "id", "ID", "delivery_id", "deliveryId") ??
    firstDefined(fb, "id", "deliveryId") ??
    null;
  const deliveryId = firstNonEmptyString(
    src.event_id,
    src.eventId,
    src.delivery_id,
    src.deliveryId,
    fb.deliveryId,
    id,
  );
  const clientId =
    firstDefined(src, "client_id", "clientId") ??
    firstDefined(fb, "clientId", "client_id") ??
    null;
  const project = String(
    firstDefined(src, "project", "client_name", "clientName", "project_name") ??
      firstDefined(fb, "project") ??
      "",
  );
  const event = String(
    firstDefined(src, "event", "event_type", "eventType") ??
      firstDefined(fb, "event") ??
      "",
  );
  const targetUrl = String(
    firstDefined(src, "target_url", "targetUrl", "webhook_url", "webhookUrl", "url") ??
      firstDefined(fb, "targetUrl") ??
      "",
  );
  const status = String(
    firstDefined(src, "status", "state") ?? firstDefined(fb, "status") ?? "pending",
  )
    .trim()
    .toLowerCase();
  const httpStatus = integerAtLeast(
    firstDefined(
      src,
      "http_status",
      "httpStatus",
      "status_code",
      "statusCode",
      "response_status",
    ) ?? firstDefined(fb, "httpStatus"),
    0,
    0,
  );
  const durationMs = integerAtLeast(
    firstDefined(src, "duration_ms", "durationMs", "latency_ms", "latencyMs", "elapsed_ms") ??
      firstDefined(fb, "durationMs"),
    0,
    0,
  );
  const attempts = integerAtLeast(
    firstDefined(
      src,
      "attempts",
      "attempt_count",
      "attemptCount",
      "retry_count",
      "retryCount",
    ) ?? firstDefined(fb, "attempts"),
    0,
    0,
  );
  const maxAttempts = integerAtLeast(
    firstDefined(src, "max_attempts", "maxAttempts") ?? firstDefined(fb, "maxAttempts"),
    0,
    0,
  );
  const errorSummary = String(
    firstDefined(
      src,
      "error_summary",
      "errorSummary",
      "last_error",
      "lastError",
      "error_message",
      "error",
    ) ?? (status === "delivered" ? "" : (firstDefined(fb, "errorSummary") ?? "")),
  );
  const signature = String(
    firstDefined(src, "signature", "signature_header", "x_icloudmail_signature") ??
      firstDefined(fb, "signature") ??
      "",
  );
  const createdAt =
    firstDefined(src, "created_at", "createdAt") ?? firstDefined(fb, "createdAt") ?? null;
  const updatedAt =
    firstDefined(
      src,
      "updated_at",
      "updatedAt",
      "delivered_at",
      "deliveredAt",
      "last_attempt_at",
      "lastAttemptAt",
    ) ??
    firstDefined(fb, "updatedAt") ??
    createdAt;
  const replayedAt =
    firstDefined(src, "replayed_at", "replayedAt") ?? firstDefined(fb, "replayedAt") ?? null;
  const explicitCanReplay =
    typeof src.can_replay === "boolean"
      ? src.can_replay
      : typeof src.canReplay === "boolean"
        ? src.canReplay
        : typeof fb.can_replay === "boolean"
          ? fb.can_replay
          : typeof fb.canReplay === "boolean"
            ? fb.canReplay
            : null;
  const canReplay =
    explicitCanReplay !== null ? explicitCanReplay : isReplayableWebhookStatus(status);

  return {
    id,
    deliveryId,
    clientId,
    client_id: clientId,
    project,
    event,
    targetUrl,
    status,
    canReplay,
    can_replay: canReplay,
    httpStatus,
    http_status: httpStatus,
    durationMs,
    duration_ms: durationMs,
    attempts,
    maxAttempts,
    errorSummary,
    error_summary: errorSummary,
    signature,
    createdAt,
    updatedAt,
    replayedAt,
  };
}

export function normalizePoolWebhookSummary(rawSummary, items = []) {
  const src =
    rawSummary && typeof rawSummary === "object" && !Array.isArray(rawSummary)
      ? rawSummary
      : {};
  const countByStatus = (target) =>
    items.reduce((acc, item) => (item?.status === target ? acc + 1 : acc), 0);

  const deadLetter = integerAtLeast(
    firstDefined(src, "dead_letter", "deadLetter", "dead_letter_count", "deadLetterCount"),
    0,
    countByStatus("dead_letter"),
  );
  const failed = integerAtLeast(
    firstDefined(src, "failed", "failed_count", "failedCount"),
    0,
    countByStatus("failed"),
  );
  const delivered = integerAtLeast(
    firstDefined(src, "delivered", "delivered_count", "deliveredCount"),
    0,
    countByStatus("delivered"),
  );
  const pending = integerAtLeast(
    firstDefined(src, "pending", "retrying", "pending_count", "pendingCount"),
    0,
    items.reduce(
      (acc, item) =>
        item?.status && !["dead_letter", "failed", "delivered"].includes(item.status)
          ? acc + 1
          : acc,
      0,
    ),
  );
  const statusTotal = deadLetter + failed + delivered + pending;
  const total = integerAtLeast(
    firstDefined(src, "total", "Total", "total_count", "totalCount"),
    0,
    Math.max(items.length, statusTotal),
  );

  return {
    total,
    deadLetter,
    dead_letter: deadLetter,
    failed,
    delivered,
    pending,
  };
}

export function buildWebhookDeliveriesQuery(params = {}) {
  const rawLimit = params?.limit;
  const hasExplicitLimit =
    rawLimit !== undefined && rawLimit !== null && String(rawLimit).trim() !== "";
  const parsedLimit = Number(rawLimit);
  const limit =
    hasExplicitLimit && Number.isFinite(parsedLimit)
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

  const data = await apiRequest(`/pool/webhooks/deliveries?${qs.toString()}`, {
    method: "GET",
    signal: options?.signal,
  });

  const unwrapped =
    data?.data && typeof data.data === "object" && !Array.isArray(data.data)
      ? data.data
      : (data ?? {});
  const rawItems = Array.isArray(unwrapped)
    ? unwrapped
    : listFrom(unwrapped, "items", "deliveries", "records");
  const items = rawItems.map((item) => normalizePoolWebhookDelivery(item));
  const total = integerAtLeast(
    firstDefined(unwrapped, "total", "Total", "count"),
    0,
    items.length,
  );
  const hasSummaryObject =
    Boolean(unwrapped) &&
    typeof unwrapped.summary === "object" &&
    unwrapped.summary !== null &&
    !Array.isArray(unwrapped.summary);
  const summarySource = hasSummaryObject
    ? unwrapped.summary
    : unwrapped && typeof unwrapped === "object" && !Array.isArray(unwrapped)
      ? {
          ...unwrapped,
          total: firstDefined(unwrapped, "summary_total", "summaryTotal"),
        }
      : {};
  const summary = normalizePoolWebhookSummary(summarySource, items);

  return {
    items,
    total,
    limit,
    offset,
    summary,
  };
}

export async function replayPoolWebhookDelivery(id, options = {}) {
  const normalizedId = String(id ?? "").trim();
  if (!normalizedId) {
    throw new ApiError({
      status: 400,
      code: "INVALID_DELIVERY_ID",
      message: tt("缺少待重放的投递记录编号。", "Missing delivery ID to replay."),
    });
  }
  const csrfToken =
    typeof options === "string" ? options : String(options?.csrfToken ?? "");
  const signal = typeof options === "object" ? options?.signal : undefined;
  const body =
    typeof options === "object" && options?.body !== undefined ? options.body : {};

  const data = await apiRequest(
    `/pool/webhooks/deliveries/${encodeURIComponent(normalizedId)}/replay`,
    {
      method: "POST",
      body,
      csrfToken,
      signal,
    },
  );
  const raw =
    data?.delivery ||
    data?.item ||
    (data?.data && typeof data.data === "object" ? data.data : data) ||
    {};
  return normalizePoolWebhookDelivery(raw, {
    id: typeof id === "number" ? id : normalizedId,
  });
}

export function sanitizePoolApiKey(rawKey) {
  return String(rawKey ?? "")
    .trim()
    .replace(/^Bearer\s+/i, "")
    .trim();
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
  return {
    Accept: "application/json",
    "Content-Type": "application/json",
    Authorization: `Bearer ${cleanKey}`,
  };
}

export function buildSandboxRequestPayload(input = {}) {
  const rawMode =
    typeof input === "string"
      ? input
      : input && typeof input === "object"
        ? input.mode
        : "";
  const normalized = String(rawMode ?? "").trim().toLowerCase();
  return {
    mode: normalized === "webhook" ? "webhook" : "lease",
  };
}

function pickHeaderCaseInsensitive(bag, headerName) {
  if (!bag || typeof bag !== "object") return "";
  const lower = headerName.toLowerCase();
  for (const [k, v] of Object.entries(bag)) {
    if (String(k).toLowerCase() === lower && v != null && String(v).trim() !== "") {
      return String(v).trim();
    }
  }
  return "";
}

export function extractSandboxSignatureHeaders(payload = {}, responseHeaders = null) {
  const src = payload && typeof payload === "object" ? payload : {};
  const headerBag =
    src.signature_headers ||
    src.signatureHeaders ||
    src.webhook_headers ||
    src.webhookHeaders ||
    src.headers ||
    src.delivery?.headers ||
    {};
  const readHeader = (name, ...fallbackFields) => {
    const fromBag = pickHeaderCaseInsensitive(headerBag, name);
    if (fromBag) return fromBag;
    const fromField = firstDefined(src, ...fallbackFields);
    if (fromField != null && String(fromField).trim() !== "") {
      return String(fromField).trim();
    }
    if (responseHeaders && typeof responseHeaders.get === "function") {
      const fromHttp = responseHeaders.get(name);
      if (fromHttp) return String(fromHttp).trim();
    }
    return "";
  };

  return {
    "X-ICloudMail-Signature": readHeader(
      "X-ICloudMail-Signature",
      "signature",
      "x_icloudmail_signature",
    ),
    "X-ICloudMail-Timestamp": readHeader(
      "X-ICloudMail-Timestamp",
      "timestamp",
      "x_icloudmail_timestamp",
    ),
    "X-ICloudMail-Event": readHeader(
      "X-ICloudMail-Event",
      "event",
      "event_type",
      "eventType",
    ),
    "X-ICloudMail-Delivery-ID": firstNonEmptyString(
      src.event_id,
      src.eventId,
      pickHeaderCaseInsensitive(headerBag, "X-ICloudMail-Delivery-ID"),
      pickHeaderCaseInsensitive(headerBag, "X-ICloudMail-Event-ID"),
      responseHeaders?.get?.("X-ICloudMail-Delivery-ID"),
      src.delivery_id,
      src.deliveryId,
    ),
  };
}

export async function simulatePoolSandbox(poolApiKey, payload = {}, options = {}) {
  const headers = buildSandboxRequestHeaders(poolApiKey);
  const signal = options?.signal;
  if (signal?.aborted) {
    throw new DOMException("Request aborted", "AbortError");
  }

  const fetchImpl = options?.fetchImpl ?? globalThis.fetch;
  if (typeof fetchImpl !== "function") {
    throw new ApiError({
      status: 0,
      code: "FETCH_UNAVAILABLE",
      message: tt("当前运行环境不支持 fetch 请求。", "Fetch is not available in this environment."),
    });
  }

  const endpoint = options?.endpoint || "/api/v1/pool/sandbox/simulate";
  const requestBody = buildSandboxRequestPayload(payload);

  let response;
  try {
    response = await fetchImpl(endpoint, {
      method: "POST",
      headers,
      body: JSON.stringify(requestBody),
      credentials: "omit",
      cache: "no-store",
      signal,
    });
  } catch (err) {
    if (signal?.aborted || err?.name === "AbortError") {
      throw new DOMException("Request aborted", "AbortError");
    }
    throw new ApiError({
      status: 0,
      code: "NETWORK_ERROR",
      message: tt("无法连接沙箱联调接口，请检查网络后重试。", "Unable to reach the sandbox endpoint. Check your network and try again."),
    });
  }

  let parsed = null;
  if (response.status !== 204) {
    const contentType = response.headers?.get?.("content-type") || "";
    if (contentType.includes("application/json")) {
      parsed = await response.json().catch(() => null);
    } else {
      const text = await response.text().catch(() => "");
      if (text) {
        try {
          parsed = JSON.parse(text);
        } catch {
          parsed = { error: { message: text } };
        }
      }
    }
  }

  if (!response.ok) {
    const envelope = parsed?.error || {};
    throw new ApiError({
      status: response.status,
      code: envelope.code || "SANDBOX_REQUEST_FAILED",
      message: envelope.message || tt(`沙箱模拟请求失败（HTTP ${response.status}）`, `Sandbox request failed (HTTP ${response.status})`),
      requestId:
        envelope.request_id || response.headers?.get?.("X-Request-ID") || "",
      fields: envelope.fields || null,
      details: envelope.details || null,
      data: parsed?.data ?? parsed ?? null,
    });
  }

  const unwrapped =
    parsed?.data && typeof parsed.data === "object" && !Array.isArray(parsed.data)
      ? parsed.data
      : (parsed ?? {});
  const signatureHeaders = extractSandboxSignatureHeaders(unwrapped, response.headers);

  return {
    status: response.status,
    requestHeaders: headers,
    requestBody,
    data: unwrapped,
    raw: parsed ?? unwrapped,
    signatureHeaders,
  };
}
