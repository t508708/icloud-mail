import { getCurrentLocale, tt } from "../i18n/index.js";
import { ApiError, notifyUnauthorizedError, resolveLocalizedEnvelopeMessage } from "./client.js";
import { ADMIN_API_PREFIX } from "../utils/runtimePath.js";
import {
  POOL_ACCOUNTS_SORT_KEYS,
  POOL_CLIENTS_SORT_KEYS,
  POOL_LEASES_SORT_KEYS,
  POOL_MEMBERS_SORT_KEYS,
  POOL_SHARED_SORT_KEYS,
  appendSortParams,
} from "../utils/listSort.js";

function buildPoolSearchParams(entries = {}, sortOptions = {}, allowedSortKeys = []) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(entries)) {
    if (value !== "" && value !== undefined && value !== null) {
      params.set(key, String(value));
    }
  }
  appendSortParams(params, sortOptions, allowedSortKeys);
  return params.toString();
}

export function buildPoolMembersPath(options = {}) {
  const qs = buildPoolSearchParams(
    {
      state: options.state,
      q: options.q ?? options.query,
      limit: options.limit ?? 50,
      offset: options.offset ?? 0,
    },
    options,
    POOL_MEMBERS_SORT_KEYS,
  );
  return qs ? `/pool/members?${qs}` : "/pool/members";
}

export function buildPoolLeasesPath(options = {}) {
  const entries = {
    state: options.state,
    client_id: options.client_id ?? options.clientId,
    limit: options.limit ?? 50,
    offset: options.offset ?? 0,
  };
  const rawIncludeReleased = options.include_released ?? options.includeReleased;
  if (rawIncludeReleased !== undefined && rawIncludeReleased !== null && rawIncludeReleased !== "") {
    const enabled =
      typeof rawIncludeReleased === "string"
        ? rawIncludeReleased.trim().toLowerCase() === "true" || rawIncludeReleased.trim() === "1"
        : Boolean(rawIncludeReleased);
    entries.include_released = enabled ? "true" : "false";
  }
  const qs = buildPoolSearchParams(entries, options, POOL_LEASES_SORT_KEYS);
  return qs ? `/pool/leases?${qs}` : "/pool/leases";
}

export function buildPoolSharedMailboxesPath(clientId, options = {}) {
  const encodedClient = encodeURIComponent(String(clientId ?? "").trim());
  const qs = buildPoolSearchParams(
    {
      account_id: options.account_id ?? options.accountId,
      limit: options.limit ?? 50,
      offset: options.offset ?? 0,
    },
    options,
    POOL_SHARED_SORT_KEYS,
  );
  return `/pool/projects/${encodedClient}/mailboxes${qs ? `?${qs}` : ""}`;
}

export function buildPoolSharedMailboxesClaimPath(clientId) {
  const encodedClient = encodeURIComponent(String(clientId ?? "").trim());
  return `/pool/projects/${encodedClient}/mailboxes/claim`;
}

export function buildPoolAccountsPath(options = {}) {
  const qs = buildPoolSearchParams({}, options, POOL_ACCOUNTS_SORT_KEYS);
  return qs ? `/pool/accounts?${qs}` : "/pool/accounts";
}

export function buildPoolClientsPath(options = {}) {
  const qs = buildPoolSearchParams({}, options, POOL_CLIENTS_SORT_KEYS);
  return qs ? `/pool/clients?${qs}` : "/pool/clients";
}

export function normalizePoolUsageDays(days = 7) {
  const parsed = Number.parseInt(String(days ?? ""), 10);
  return Number.isFinite(parsed) && parsed >= 1 ? Math.min(90, parsed) : 7;
}

export function buildPoolUsageSummaryCsvPath(days = 7, options = {}) {
  const normalizedDays = normalizePoolUsageDays(days);
  const prefix = String(options.apiPrefix || ADMIN_API_PREFIX).replace(/\/+$/, "");
  return `${prefix}/pool/usage-summary.csv?days=${normalizedDays}`;
}

export async function downloadPoolUsageSummaryCsv(days = 7, options = {}) {
  const normalizedDays = normalizePoolUsageDays(days);
  const url = buildPoolUsageSummaryCsvPath(normalizedDays, options);
  const filename = `pool-usage-summary-${normalizedDays}d.csv`;
  const fetchFn = options.fetchImpl || globalThis.fetch;
  const activeLocale = getCurrentLocale();
  let response;
  try {
    response = await fetchFn(url, {
      method: "GET",
      headers: {
        Accept: "text/csv, application/json;q=0.9",
        "Accept-Language": activeLocale,
        "X-Locale": activeLocale,
        "X-UI-Locale": activeLocale,
      },
      credentials: "same-origin",
      signal: options.signal,
    });
  } catch (error) {
    if (options.signal?.aborted || error?.name === "AbortError") throw error;
    throw new ApiError({ status: 0, code: "NETWORK_ERROR", message: tt("无法连接到服务，请检查网络后重试。", "Unable to reach the server. Check your network and try again.") });
  }
  if (!response.ok) {
    let envelope = {};
    try {
      if ((response.headers?.get?.("content-type") || "").includes("application/json")) envelope = (await response.json())?.error || {};
    } catch { envelope = {}; }
    const fallbackMessage = tt("导出 CSV 对账单失败，请稍后重试。", "Failed to export CSV billing summary. Please try again.");
    const apiErr = new ApiError({
      status: response.status,
      code: envelope.code || (response.status === 401 ? "AUTH_REQUIRED" : "EXPORT_CSV_FAILED"),
      message: resolveLocalizedEnvelopeMessage(envelope, fallbackMessage, activeLocale),
      requestId: envelope.request_id || response.headers?.get?.("X-Request-ID") || "",
      details: envelope.details || null,
    });
    notifyUnauthorizedError(apiErr, {
      handleUnauthorized: options.handleUnauthorized !== false,
      treatBare401AsSession: true,
    });
    throw apiErr;
  }
  const rawBlob = await response.blob();
  const blob = rawBlob.type ? rawBlob : new Blob([rawBlob], { type: "text/csv;charset=utf-8" });
  const doc = options.documentRef ?? globalThis.document;
  const urlApi = options.urlApi ?? globalThis.URL;
  if (doc?.createElement && doc?.body && typeof urlApi?.createObjectURL === "function") {
    const objectUrl = urlApi.createObjectURL(blob);
    try {
      const anchor = doc.createElement("a");
      anchor.href = objectUrl;
      anchor.download = filename;
      doc.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
    } finally {
      setTimeout(() => urlApi.revokeObjectURL?.(objectUrl), 1000);
    }
  }
  return { url, filename, days: normalizedDays, blob };
}
