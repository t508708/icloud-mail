import { getCurrentLocale, t } from "../i18n/index.js";
import { ADMIN_API_PREFIX } from "../utils/runtimePath.js";
import {
  DEFAULT_GET_TIMEOUT_MS, DEFAULT_MUTATION_TIMEOUT_MS, DIAGNOSTIC_SLOW_GET_TIMEOUT_MS, MEDIUM_SLOW_GET_TIMEOUT_MS,
  cachedJsonFetch, clearApiCache, executeWithSwr, getApiCachePrincipal, getApiCacheStats,
  invalidateApiCache, invalidateMutation, isSwrCacheableRequest, isSwrDedupeableRequest,
  isSwrMutationMethod, onSwrRevalidate, resolveRequestTimeoutMs, setApiCachePrincipal,
} from "./swrCache.js";

export {
  DEFAULT_GET_TIMEOUT_MS, DEFAULT_MUTATION_TIMEOUT_MS, DIAGNOSTIC_SLOW_GET_TIMEOUT_MS, MEDIUM_SLOW_GET_TIMEOUT_MS,
  cachedJsonFetch, clearApiCache, getApiCachePrincipal, getApiCacheStats,
  invalidateApiCache, isSwrCacheableRequest, isSwrDedupeableRequest, onSwrRevalidate, resolveRequestTimeoutMs, setApiCachePrincipal,
};

let unauthorizedHandler = null;
let csrfTokenProvider = null;
if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
  window.addEventListener("icloud:locale-change", () => clearApiCache("locale-change"));
}

export class ApiError extends Error {
  constructor({ status, code, message, requestId, fields, details, data, retryAfterSeconds, occurredAt }) {
    super(message || t("errors.requestFailed"));
    this.name = "ApiError";
    this.status = status;
    this.code = code || "REQUEST_FAILED";
    this.requestId = requestId || "";
    this.fields = fields || null;
    this.details = details || null;
    this.data = data ?? null;
    this.retryAfterSeconds = Number.isFinite(retryAfterSeconds) && retryAfterSeconds > 0 ? Math.ceil(retryAfterSeconds) : null;
    this.occurredAt = occurredAt || new Date().toISOString();
  }
}

function parseRetryAfterSeconds(rawValue) {
  if (!rawValue) return null;
  const trimmed = String(rawValue).trim();
  if (!trimmed) return null;
  if (/^\d+$/.test(trimmed)) {
    const seconds = Number.parseInt(trimmed, 10);
    return seconds > 0 ? seconds : null;
  }
  const dateMs = Date.parse(trimmed);
  if (Number.isFinite(dateMs)) {
    const diffSec = Math.ceil((dateMs - Date.now()) / 1000);
    return diffSec > 0 ? diffSec : null;
  }
  return null;
}

export function setUnauthorizedHandler(handler) {
  unauthorizedHandler = typeof handler === "function" ? handler : null;
}

export function setCsrfTokenProvider(provider) {
  csrfTokenProvider = typeof provider === "function" ? provider : null;
}

const NON_SESSION_AUTH_ERRORS = new Set([
  "CURRENT_PASSWORD_INVALID",
  "INVALID_CREDENTIALS",
  "NATIVE_SESSION_EXPIRED",
  "APPLE_CREDENTIALS_INVALID",
  "APPLE_SESSION_EXPIRED",
  "APPLE_HME_AUTH_FAILED",
  "APPLE_STORE_EXPIRED",
]);

export function notifyUnauthorizedError(error, { handleUnauthorized = true, treatBare401AsSession = false } = {}) {
  if (!error || Number(error.status) !== 401) return;
  if (!NON_SESSION_AUTH_ERRORS.has(error.code)) {
    clearApiCache("unauthorized");
  }
  const sessionInvalid =
    error.code === "AUTH_REQUIRED" ||
    error.code === "SESSION_EXPIRED" ||
    (treatBare401AsSession && !NON_SESSION_AUTH_ERRORS.has(error.code));
  if (sessionInvalid && handleUnauthorized && unauthorizedHandler) {
    unauthorizedHandler(error);
  }
}

export function resolveLocalizedEnvelopeMessage(envelope = {}, fallbackMessage = "", activeLocale = getCurrentLocale()) {
  const localizedMsg = String(activeLocale || "").toLowerCase().startsWith("en")
    ? envelope?.message_en || envelope?.message
    : envelope?.message_zh || envelope?.message;
  return resolveEnvelopeErrorMessage(localizedMsg, envelope?.details, fallbackMessage);
}

async function parsePayload(response) {
  if (response.status === 204) return null;
  const contentType = response.headers.get("content-type") || "";
  if (contentType.includes("application/json")) return response.json();
  const text = await response.text();
  if (contentType.includes("text/html") || /^\s*<(?:!doctype\s+html|html)(?:\s|>)/i.test(text)) return null;
  return text ? { error: { message: text } } : null;
}

const HTML_ERROR_PREFIX_RE = /^\s*<(?:!doctype\s+html|html|head|body)\b/i;
const HTTP_STATUS_PLACEHOLDER_RE = /^(?:\d{3}\s+)?(?:bad gateway|service unavailable|gateway time-?out|internal server error)$/i;
const GENERIC_ENVELOPE_MESSAGES = new Set([
  "服务暂时不可用，请稍后重试。", "服务暂时不可用", "请求处理失败，请稍后重试。",
  "Service is temporarily unavailable.", "Service is temporarily unavailable", "Request could not be completed.",
]);
const isGenericEnvelopeMessage = (msg) => !msg || GENERIC_ENVELOPE_MESSAGES.has(msg) || HTTP_STATUS_PLACEHOLDER_RE.test(msg);

function resolveEnvelopeErrorMessage(localizedMsg, details, fallbackMessage) {
  const cleanMsg = typeof localizedMsg === "string" ? localizedMsg.trim() : "";
  const safeMsg = cleanMsg && HTML_ERROR_PREFIX_RE.test(cleanMsg) ? "" : cleanMsg;
  if (isGenericEnvelopeMessage(safeMsg) && details && typeof details === "object") {
    const appleMsg = String(details.apple_message ?? details.appleMessage ?? "").trim();
    if (appleMsg && !HTML_ERROR_PREFIX_RE.test(appleMsg) && !isGenericEnvelopeMessage(appleMsg)) return appleMsg;
    const summaryMsg = String(details.summary ?? "").trim();
    if (summaryMsg && !HTML_ERROR_PREFIX_RE.test(summaryMsg) && !isGenericEnvelopeMessage(summaryMsg)) return summaryMsg;
  }
  return safeMsg || fallbackMessage;
}

function fallbackHTTPError(status) {
  if (status === 504) return { code: "GATEWAY_TIMEOUT", message: t("errors.gatewayTimeout") };
  if (status >= 500) return { code: "SERVICE_UNAVAILABLE", message: t("errors.serviceUnavailable") };
  return {};
}

// Bound both header and body waits. Abort the transport without replaying writes.
export async function apiRequest(path, options = {}) {
  const method = String(options.method || "GET").toUpperCase();
  if (isSwrMutationMethod(method)) {
    try {
      const data = await performTimedRequest(path, options);
      invalidateMutation(method, path);
      if (typeof window !== "undefined") {
        window.dispatchEvent(new CustomEvent("icloud:api-mutation", { detail: { method, path } }));
      }
      return data;
    } catch (error) {
      if (!(error instanceof ApiError && error.status === 401)) {
        invalidateApiCache({ method, path, reason: "mutation-failed" });
      }
      throw error;
    }
  }

  return executeWithSwr(
    `${ADMIN_API_PREFIX}${path}`,
    (sig) => performTimedRequest(path, { ...options, signal: sig }),
    {
      method,
      path,
      signal: options.signal,
      bypassCache: options.bypassCache,
      bypassDedupe: options.bypassDedupe,
      cache: options.cache,
      freshTtlMs: options.freshTtlMs,
      staleTtlMs: options.staleTtlMs,
      revalidateFetcher: () => performTimedRequest(path, { ...options, signal: undefined }),
    },
  );
}

async function performTimedRequest(path, options = {}) {
  const upstream = options.signal;
  if (upstream?.aborted) {
    throw new DOMException("Request aborted", "AbortError");
  }
  const timeoutMs = resolveRequestTimeoutMs(path, options);
  const controller = new AbortController();
  const abort = () => controller.abort(upstream.reason);
  upstream?.addEventListener("abort", abort, { once: true });
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, timeoutMs);
  try {
    return await requestWithSignal(path, { ...options, signal: controller.signal });
  } catch (error) {
    if (timedOut) {
      throw new ApiError({
        status: 0,
        code: "REQUEST_TIMEOUT",
        message: t("errors.requestTimeout"),
      });
    }
    throw error;
  } finally {
    clearTimeout(timer);
    upstream?.removeEventListener("abort", abort);
  }
}

async function requestWithSignal(path, options = {}) {
  const { method = "GET", body, csrfToken = "", signal, handleUnauthorized = true } = options;
  const activeLocale = getCurrentLocale();
  const headers = new Headers({
    Accept: "application/json",
    "Accept-Language": activeLocale,
    "X-Locale": activeLocale,
    "X-UI-Locale": activeLocale,
  });
  if (body !== undefined) headers.set("Content-Type", "application/json");
  const normalizedMethod = String(method || "GET").toUpperCase();
  const normalizedPath = String(path || "").split(/[?#]/)[0].replace(/\/+$/, "");
  const resolvedCsrfToken =
    csrfToken ||
    (isSwrMutationMethod(normalizedMethod) && normalizedPath !== "/auth/login" && csrfTokenProvider
      ? String(csrfTokenProvider() || "")
      : "");
  if (resolvedCsrfToken) headers.set("X-CSRF-Token", resolvedCsrfToken);

  let response;
  try {
    response = await fetch(`${ADMIN_API_PREFIX}${path}`, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: "same-origin",
      signal,
    });
  } catch (error) {
    if (signal?.aborted) throw new DOMException("Request aborted", "AbortError");
    if (error?.name === "AbortError") throw error;
    throw new ApiError({ status: 0, code: "NETWORK_ERROR", message: t("errors.networkError") });
  }

  let payload = null;
  try {
    payload = await parsePayload(response);
  } catch {
    if (signal?.aborted) throw new DOMException("Request aborted", "AbortError");
    throw new ApiError({
      status: response.status,
      code: "INVALID_RESPONSE",
      message: t("errors.invalidResponse"),
      requestId: response.headers.get("X-Request-ID") || "",
    });
  }

  if (!response.ok) {
    const envelope = payload?.error || {};
    const fallback = fallbackHTTPError(response.status);
    const error = new ApiError({
      status: response.status,
      code: envelope.code || fallback.code,
      message: resolveLocalizedEnvelopeMessage(envelope, fallback.message, activeLocale),
      requestId: envelope.request_id || response.headers.get("X-Request-ID") || "",
      fields: envelope.fields,
      details: envelope.details || null,
      data: payload?.data ?? null,
      retryAfterSeconds: parseRetryAfterSeconds(response.headers.get("Retry-After")),
    });
    notifyUnauthorizedError(error, { handleUnauthorized });
    throw error;
  }

  return payload?.data ?? null;
}
