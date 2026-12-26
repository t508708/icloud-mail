import { tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { createLocalizedArray, isPlainObject, unwrapApiData } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";

export const COMMERCIAL_REPORT_PERIODS = Object.freeze(["7d", "30d", "month"]);

const FORMULA_INJECTION_RE = /^(?:[=+\-@]|[\t\r\n]|\s+[=+\-@\t\r\n])/;

function clampPct(value) {
  const num = Number(value);
  if (!Number.isFinite(num) || num <= 0) return 0;
  return num >= 100 ? 100 : Math.round(num * 100) / 100;
}

export function formatCommercialPct(value) {
  const pct = clampPct(value);
  if (pct === 0) return "0%";
  if (pct === 100) return "100%";
  return `${pct.toFixed(pct % 1 === 0 ? 0 : 2)}%`;
}

export function normalizeCommercialPeriod(period = "30d") {
  const raw = String(period ?? "").trim().toLowerCase();
  if (raw === "7" || raw === "7d") return "7d";
  if (raw === "month" || raw === "monthly" || raw === "current_month") return "month";
  return "30d";
}

export function sanitizeCsvFormulaCell(value) {
  if (value === null || value === undefined) return "";
  const text = String(value);
  return text && FORMULA_INJECTION_RE.test(text) ? `'${text}` : text;
}

export function escapeCommercialCsvCell(value) {
  const safe = sanitizeCsvFormulaCell(value);
  if (!safe) return "";
  return /[",\r\n]/.test(safe) ? `"${safe.replaceAll('"', '""')}"` : safe;
}

function resolveWebhookFailurePct(src, webhookFailed, webhookDeliveries) {
  const explicitPct = firstDefined(src, "webhook_failure_rate_pct", "webhookFailureRatePct", "failure_rate_pct", "failureRatePct");
  if (explicitPct !== undefined && explicitPct !== null && Number.isFinite(Number(explicitPct))) return clampPct(explicitPct);
  const rawRate = firstDefined(src, "webhook_failure_rate", "webhookFailureRate", "failure_rate", "failureRate");
  if (rawRate !== undefined && rawRate !== null && Number.isFinite(Number(rawRate))) {
    const num = Number(rawRate);
    if (num > 0 && num <= 1 && webhookDeliveries > 0 && webhookFailed > 0 && Math.abs(num - webhookFailed / webhookDeliveries) < 0.02) {
      return clampPct(num * 100);
    }
    return clampPct(num);
  }
  return webhookDeliveries > 0 && webhookFailed > 0 ? clampPct((webhookFailed / webhookDeliveries) * 100) : 0;
}

function resolveWebhookDeliveries(src, webhookFailed, fallback = 0) {
  const deliveredOnly = firstDefined(src, "webhook_delivered_in_window");
  if (deliveredOnly !== undefined && deliveredOnly !== null) return integerAtLeast(deliveredOnly, 0, 0) + webhookFailed;
  return integerAtLeast(
    firstDefined(src, "webhook_deliveries", "total_webhook_deliveries", "webhookDeliveries", "webhook_total", "webhookTotal", "webhook_attempts", "total_webhooks"),
    0,
    fallback,
  );
}

const COMMERCIAL_ITEM_SCHEMA = {
  claimCount: F.int(0, "claims_in_window", "claim_count", "claims", "total_claims"),
  commitCount: F.int(0, "commits_in_window", "commit_count", "commits", "total_commits"),
  releaseCount: F.int(0, "releases_in_window", "release_count", "releases"),
  otpDeliveredCount: F.int(0, "otp_delivered_count", "delivery_count", "deliveries", "otp_hits"),
  totalCalls: F.fn((v, _s, out) =>
    v !== undefined && v !== null
      ? integerAtLeast(v, 0, 0)
      : out.claimCount + out.commitCount + out.releaseCount + out.otpDeliveredCount,
    "claim_requests_in_window", "total_calls", "api_calls", "call_count", "request_count",
  ),
  activeLeases: F.int(0, "active_leases", "active_lease_count"),
  currentOccupiedAliases: F.int(0),
  peakActiveLeases: F.fn((v, _s, out) => Math.max(integerAtLeast(v, 0, out.activeLeases), out.activeLeases),
    "peak_alias_occupancy", "peak_active_leases", "alias_peak", "alias_occupancy_peak", "peak_leases", "max_active_leases",
  ),
  webhookFailed: F.int(0, "webhook_failed_in_window", "webhook_failed", "webhook_failures", "webhook_dead_letter", "dead_letter_count"),
  webhookDeliveries: (_s, out) => resolveWebhookDeliveries(_s, out.webhookFailed, 0),
  webhookFailureRatePct: (_s, out) => resolveWebhookFailurePct(_s, out.webhookFailed, out.webhookDeliveries),
  project: F.nonEmpty("-", "project", "client_name", "name"),
  enabled: F.notFalse(),
};

export function normalizePoolCommercialReport(raw = {}, fallbackPeriod = "30d") {
  const root = unwrapApiData(raw);
  const period = normalizeCommercialPeriod(firstDefined(root, "period", "window") || fallbackPeriod);
  const rawList = Array.isArray(raw) ? raw : Array.isArray(root) ? root : listFrom(root, "items", "clients", "rows", "projects");

  const draftItems = rawList.map((entry, idx) => {
    const src = isPlainObject(entry) ? entry : {};
    const rec = normalizeRecord(src, COMMERCIAL_ITEM_SCHEMA);
    const explicitShare = firstDefined(src, "resource_share_pct", "resourceSharePct", "estimated_resource_share_pct", "cost_share_pct", "costSharePct", "share_pct", "sharePct");
    const hasExplicitShare = explicitShare !== undefined && explicitShare !== null && Number.isFinite(Number(explicitShare));
    return {
      clientId: firstDefined(src, "client_id", "clientId", "id", "ID") ?? idx + 1,
      project: rec.project,
      enabled: rec.enabled,
      totalCalls: rec.totalCalls,
      claimCount: rec.claimCount,
      commitCount: rec.commitCount,
      otpDeliveredCount: rec.otpDeliveredCount,
      activeLeases: rec.activeLeases,
      currentOccupiedAliases: rec.currentOccupiedAliases,
      peakActiveLeases: rec.peakActiveLeases,
      webhookDeliveries: rec.webhookDeliveries,
      webhookFailed: rec.webhookFailed,
      webhookFailureRatePct: rec.webhookFailureRatePct,
      webhookFailureRateText: formatCommercialPct(rec.webhookFailureRatePct),
      hasExplicitShare,
      rawSharePct: hasExplicitShare ? clampPct(explicitShare) : 0,
      activityWeight: Math.max(0, rec.totalCalls + rec.peakActiveLeases * 2 + rec.webhookDeliveries),
    };
  });

  const anyExplicitShare = draftItems.some((item) => item.hasExplicitShare && item.rawSharePct > 0);
  const totalWeight = draftItems.reduce((sum, item) => sum + item.activityWeight, 0);

  const items = draftItems.map(({ hasExplicitShare: _h, rawSharePct, activityWeight, ...rest }) => {
    const resourceSharePct = anyExplicitShare ? rawSharePct : totalWeight > 0 ? clampPct((activityWeight / totalWeight) * 100) : 0;
    return { ...rest, resourceSharePct, resourceShareText: formatCommercialPct(resourceSharePct) };
  });

  const summaryRaw = (isPlainObject(root.summary) && root.summary) || (isPlainObject(root.totals) && root.totals) || {};
  const sumOf = (key) => items.reduce((acc, i) => acc + i[key], 0);

  const summary = normalizeRecord(summaryRaw, {
    totalClients: F.int(items.length, "client_count", "total_clients"),
    activeClients: F.int(items.filter((i) => i.enabled).length),
    totalCalls: F.int(sumOf("totalCalls"), "claim_requests_in_window", "total_calls", "api_calls"),
    totalClaims: F.int(sumOf("claimCount"), "claims_in_window", "total_claims"),
    totalCommits: F.int(sumOf("commitCount"), "commits_in_window", "total_commits"),
    peakActiveLeases: F.int(sumOf("peakActiveLeases"), "peak_alias_occupancy", "peak_active_leases", "alias_peak"),
    totalCurrentOccupiedAliases: F.int(sumOf("currentOccupiedAliases"), "current_occupied_aliases"),
    totalWebhookFailed: F.int(sumOf("webhookFailed"), "webhook_failed_in_window", "webhook_failed", "total_webhook_failed"),
    totalWebhookDeliveries: (s, out) => resolveWebhookDeliveries(s, out.totalWebhookFailed, sumOf("webhookDeliveries")),
    overallWebhookFailureRatePct: (s, out) => resolveWebhookFailurePct(s, out.totalWebhookFailed, out.totalWebhookDeliveries),
    overallWebhookFailureRateText: (_s, out) => formatCommercialPct(out.overallWebhookFailureRatePct),
  });

  return {
    period,
    generatedAt: String(firstDefined(root, "generated_at", "generatedAt", "checked_at", "checkedAt") || ""),
    windowStart: String(firstDefined(root, "window_start", "windowStart", "start_at", "startAt") || ""),
    windowEnd: String(firstDefined(root, "window_end", "windowEnd", "end_at", "endAt") || ""),
    summary,
    items,
  };
}

export const COMMERCIAL_CSV_HEADERS = createLocalizedArray([
  ["统计周期", "Period"],
  ["客户ID", "Client ID"],
  ["项目名称", "Project"],
  ["状态", "Status"],
  ["总调用量", "Total Calls"],
  ["领号次数", "Claims"],
  ["确认次数", "Commits"],
  ["峰值租约占用", "Peak Leases"],
  ["Webhook投递数", "Webhook Deliveries"],
  ["Webhook失败数", "Webhook Failures"],
  ["Webhook失败率(%)", "Webhook Failure Rate (%)"],
  ["预估资源占比(%)", "Est. Resource Share (%)"],
]);

export function serializeCommercialReportCsv(report, { includeBom = false } = {}) {
  const normalized = report && Array.isArray(report.items) && report.summary ? report : normalizePoolCommercialReport(report || {});
  const lines = [COMMERCIAL_CSV_HEADERS.map(escapeCommercialCsvCell).join(",")];
  for (const row of normalized.items) {
    lines.push(
      [
        normalized.period, row.clientId, row.project,
        row.enabled ? tt("启用", "Enabled") : tt("停用", "Disabled"),
        row.totalCalls, row.claimCount, row.commitCount, row.peakActiveLeases,
        row.webhookDeliveries, row.webhookFailed, row.webhookFailureRatePct, row.resourceSharePct,
      ].map(escapeCommercialCsvCell).join(","),
    );
  }
  const body = `${lines.join("\r\n")}\r\n`;
  return includeBom ? `\uFEFF${body}` : body;
}

export async function getPoolCommercialReport(params = {}, options = {}) {
  const period = normalizeCommercialPeriod(params?.period);
  const qs = new URLSearchParams({ period });
  if (params?.clientId !== undefined && params?.clientId !== null && String(params.clientId).trim() !== "") {
    qs.set("client_id", String(params.clientId).trim());
  }
  const data = await apiRequest(`/pool/commercial-report?${qs.toString()}`, { method: "GET", signal: options.signal });
  return normalizePoolCommercialReport(data, period);
}

export function downloadCommercialReportCsv(report, options = {}) {
  const normalized = report && Array.isArray(report.items) && report.summary ? report : normalizePoolCommercialReport(report || {}, options.period);
  const csvContent = serializeCommercialReportCsv(normalized, { includeBom: true });
  const filename = options.filename || `pool-commercial-report-${normalized.period}.csv`;
  const blob = new Blob([csvContent], { type: "text/csv;charset=utf-8" });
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
      queueMicrotask(() => urlApi.revokeObjectURL?.(objectUrl));
    }
  }
  return { filename, period: normalized.period, csv: csvContent, blob };
}
