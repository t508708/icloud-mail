import { tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";

export const COMMERCIAL_REPORT_PERIODS = Object.freeze(["7d", "30d", "month"]);

const FORMULA_INJECTION_RE = /^(?:[=+\-@]|[\t\r\n]|\s+[=+\-@\t\r\n])/;

function clampPct(value) {
  const num = Number(value);
  if (!Number.isFinite(num) || num <= 0) return 0;
  if (num >= 100) return 100;
  return Math.round(num * 100) / 100;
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
  if (!text) return "";
  if (FORMULA_INJECTION_RE.test(text)) {
    return `'${text}`;
  }
  return text;
}

export function escapeCommercialCsvCell(value) {
  const safe = sanitizeCsvFormulaCell(value);
  if (!safe) return "";
  if (/[",\r\n]/.test(safe)) {
    return `"${safe.replaceAll('"', '""')}"`;
  }
  return safe;
}

function resolveWebhookFailurePct(src, webhookFailed, webhookDeliveries) {
  const explicitPct = firstDefined(
    src,
    "webhook_failure_rate_pct",
    "webhookFailureRatePct",
    "failure_rate_pct",
    "failureRatePct",
  );
  if (explicitPct !== undefined && explicitPct !== null && Number.isFinite(Number(explicitPct))) {
    return clampPct(explicitPct);
  }
  const rawRate = firstDefined(
    src,
    "webhook_failure_rate",
    "webhookFailureRate",
    "failure_rate",
    "failureRate",
  );
  if (rawRate !== undefined && rawRate !== null && Number.isFinite(Number(rawRate))) {
    const num = Number(rawRate);
    if (
      num > 0 &&
      num <= 1 &&
      webhookDeliveries > 0 &&
      webhookFailed > 0 &&
      Math.abs(num - webhookFailed / webhookDeliveries) < 0.02
    ) {
      return clampPct(num * 100);
    }
    return clampPct(num);
  }
  if (webhookDeliveries > 0 && webhookFailed > 0) {
    return clampPct((webhookFailed / webhookDeliveries) * 100);
  }
  return 0;
}

export function normalizePoolCommercialReport(raw = {}, fallbackPeriod = "30d") {
  const root =
    raw && typeof raw === "object" && !Array.isArray(raw)
      ? raw.data && typeof raw.data === "object" && !Array.isArray(raw.data)
        ? raw.data
        : raw
      : {};

  const period = normalizeCommercialPeriod(firstDefined(root, "period", "window") || fallbackPeriod);
  const rawList = Array.isArray(raw)
    ? raw
    : Array.isArray(root)
      ? root
      : listFrom(root, "items", "clients", "rows", "projects");

  const draftItems = rawList.map((entry, idx) => {
    const src = entry && typeof entry === "object" ? entry : {};
    const claimCount = integerAtLeast(
      firstDefined(src, "claims_in_window", "claim_count", "claimCount", "claims", "total_claims", "totalClaims"),
      0,
      0,
    );
    const commitCount = integerAtLeast(
      firstDefined(src, "commits_in_window", "commit_count", "commitCount", "commits", "total_commits", "totalCommits"),
      0,
      0,
    );
    const releaseCount = integerAtLeast(
      firstDefined(src, "releases_in_window", "release_count", "releaseCount", "releases"),
      0,
      0,
    );
    const otpDeliveredCount = integerAtLeast(
      firstDefined(
        src,
        "otp_delivered_count",
        "otpDeliveredCount",
        "delivery_count",
        "deliveryCount",
        "deliveries",
        "otp_hits",
      ),
      0,
      0,
    );
    const explicitCalls = firstDefined(
      src,
      "claim_requests_in_window",
      "total_calls",
      "totalCalls",
      "api_calls",
      "apiCalls",
      "call_count",
      "callCount",
      "request_count",
      "requestCount",
    );
    const totalCalls =
      explicitCalls !== undefined && explicitCalls !== null
        ? integerAtLeast(explicitCalls, 0, 0)
        : claimCount + commitCount + releaseCount + otpDeliveredCount;

    const activeLeases = integerAtLeast(
      firstDefined(src, "active_leases", "activeLeases", "active_lease_count", "activeLeaseCount"),
      0,
      0,
    );
    const currentOccupiedAliases = integerAtLeast(
      firstDefined(src, "current_occupied_aliases", "currentOccupiedAliases"),
      0,
      0,
    );
    const peakActiveLeases = integerAtLeast(
      firstDefined(
        src,
        "peak_alias_occupancy",
        "peak_active_leases",
        "peakActiveLeases",
        "alias_peak",
        "aliasPeak",
        "alias_occupancy_peak",
        "peak_leases",
        "peakLeases",
        "max_active_leases",
      ),
      0,
      activeLeases,
    );
    const webhookFailed = integerAtLeast(
      firstDefined(
        src,
        "webhook_failed_in_window",
        "webhook_failed",
        "webhookFailed",
        "webhook_failures",
        "webhookFailures",
        "webhook_dead_letter",
        "dead_letter_count",
      ),
      0,
      0,
    );
    const deliveredOnly = firstDefined(src, "webhook_delivered_in_window");
    const webhookDeliveries =
      deliveredOnly !== undefined && deliveredOnly !== null
        ? integerAtLeast(deliveredOnly, 0, 0) + webhookFailed
        : integerAtLeast(
            firstDefined(
              src,
              "webhook_deliveries",
              "webhookDeliveries",
              "webhook_total",
              "webhookTotal",
              "webhook_attempts",
              "total_webhooks",
            ),
            0,
            0,
          );
    const webhookFailureRatePct = resolveWebhookFailurePct(src, webhookFailed, webhookDeliveries);
    const explicitShare = firstDefined(
      src,
      "resource_share_pct",
      "resourceSharePct",
      "estimated_resource_share_pct",
      "cost_share_pct",
      "costSharePct",
      "share_pct",
      "sharePct",
    );
    const hasExplicitShare =
      explicitShare !== undefined && explicitShare !== null && Number.isFinite(Number(explicitShare));
    const activityWeight = Math.max(0, totalCalls + peakActiveLeases * 2 + webhookDeliveries);

    return {
      clientId: firstDefined(src, "client_id", "clientId", "id", "ID") ?? idx + 1,
      project: String(firstDefined(src, "project", "client_name", "clientName", "name") || "-").trim() || "-",
      enabled: firstDefined(src, "enabled", "Enabled") !== false,
      totalCalls,
      claimCount,
      commitCount,
      otpDeliveredCount,
      activeLeases,
      currentOccupiedAliases,
      peakActiveLeases: Math.max(peakActiveLeases, activeLeases),
      webhookDeliveries,
      webhookFailed,
      webhookFailureRatePct,
      webhookFailureRateText: formatCommercialPct(webhookFailureRatePct),
      hasExplicitShare,
      rawSharePct: hasExplicitShare ? clampPct(explicitShare) : 0,
      activityWeight,
    };
  });

  const anyExplicitShare = draftItems.some((item) => item.hasExplicitShare && item.rawSharePct > 0);
  const totalWeight = draftItems.reduce((sum, item) => sum + item.activityWeight, 0);

  const items = draftItems.map((item) => {
    const resourceSharePct = anyExplicitShare
      ? item.rawSharePct
      : totalWeight > 0
        ? clampPct((item.activityWeight / totalWeight) * 100)
        : 0;
    return {
      clientId: item.clientId,
      project: item.project,
      enabled: item.enabled,
      totalCalls: item.totalCalls,
      claimCount: item.claimCount,
      commitCount: item.commitCount,
      otpDeliveredCount: item.otpDeliveredCount,
      activeLeases: item.activeLeases,
      currentOccupiedAliases: item.currentOccupiedAliases,
      peakActiveLeases: item.peakActiveLeases,
      webhookDeliveries: item.webhookDeliveries,
      webhookFailed: item.webhookFailed,
      webhookFailureRatePct: item.webhookFailureRatePct,
      webhookFailureRateText: item.webhookFailureRateText,
      resourceSharePct,
      resourceShareText: formatCommercialPct(resourceSharePct),
    };
  });

  const summaryRaw =
    (root.summary && typeof root.summary === "object" ? root.summary : null) ||
    (root.totals && typeof root.totals === "object" ? root.totals : {});

  const sumCalls = items.reduce((acc, i) => acc + i.totalCalls, 0);
  const sumClaims = items.reduce((acc, i) => acc + i.claimCount, 0);
  const sumCommits = items.reduce((acc, i) => acc + i.commitCount, 0);
  const sumPeakLeases = items.reduce((acc, i) => acc + i.peakActiveLeases, 0);
  const sumCurrentOccupiedAliases = items.reduce((acc, i) => acc + i.currentOccupiedAliases, 0);
  const sumWebhookDeliveries = items.reduce((acc, i) => acc + i.webhookDeliveries, 0);
  const sumWebhookFailed = items.reduce((acc, i) => acc + i.webhookFailed, 0);

  const totalCalls = integerAtLeast(
    firstDefined(summaryRaw, "claim_requests_in_window", "total_calls", "totalCalls", "api_calls"),
    0,
    sumCalls,
  );
  const totalWebhookFailed = integerAtLeast(
    firstDefined(summaryRaw, "webhook_failed_in_window", "webhook_failed", "total_webhook_failed", "webhookFailed"),
    0,
    sumWebhookFailed,
  );
  const summaryDeliveredOnly = firstDefined(summaryRaw, "webhook_delivered_in_window");
  const totalWebhookDeliveries =
    summaryDeliveredOnly !== undefined && summaryDeliveredOnly !== null
      ? integerAtLeast(summaryDeliveredOnly, 0, 0) + totalWebhookFailed
      : integerAtLeast(
          firstDefined(summaryRaw, "webhook_deliveries", "total_webhook_deliveries", "webhookDeliveries"),
          0,
          sumWebhookDeliveries,
        );
  const overallWebhookFailureRatePct = resolveWebhookFailurePct(
    summaryRaw,
    totalWebhookFailed,
    totalWebhookDeliveries,
  );

  return {
    period,
    generatedAt: String(firstDefined(root, "generated_at", "generatedAt", "checked_at", "checkedAt") || ""),
    windowStart: String(firstDefined(root, "window_start", "windowStart", "start_at", "startAt") || ""),
    windowEnd: String(firstDefined(root, "window_end", "windowEnd", "end_at", "endAt") || ""),
    summary: {
      totalClients: integerAtLeast(firstDefined(summaryRaw, "client_count", "total_clients", "totalClients"), 0, items.length),
      activeClients: integerAtLeast(
        firstDefined(summaryRaw, "active_clients", "activeClients"),
        0,
        items.filter((i) => i.enabled).length,
      ),
      totalCalls,
      totalClaims: integerAtLeast(firstDefined(summaryRaw, "claims_in_window", "total_claims", "totalClaims"), 0, sumClaims),
      totalCommits: integerAtLeast(firstDefined(summaryRaw, "commits_in_window", "total_commits", "totalCommits"), 0, sumCommits),
      peakActiveLeases: integerAtLeast(
        firstDefined(summaryRaw, "peak_alias_occupancy", "peak_active_leases", "peakActiveLeases", "alias_peak"),
        0,
        sumPeakLeases,
      ),
      totalCurrentOccupiedAliases: integerAtLeast(
        firstDefined(summaryRaw, "current_occupied_aliases", "currentOccupiedAliases"),
        0,
        sumCurrentOccupiedAliases,
      ),
      totalWebhookDeliveries,
      totalWebhookFailed,
      overallWebhookFailureRatePct,
      overallWebhookFailureRateText: formatCommercialPct(overallWebhookFailureRatePct),
    },
    items,
  };
}

const COMMERCIAL_CSV_HEADER_ENTRIES = [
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
];

function createLocalizedCommercialCsvHeaders() {
  const headers = new Array(COMMERCIAL_CSV_HEADER_ENTRIES.length);
  COMMERCIAL_CSV_HEADER_ENTRIES.forEach(([zh, en], index) => {
    Object.defineProperty(headers, index, {
      enumerable: true,
      configurable: false,
      get() {
        return tt(zh, en);
      },
    });
  });
  return Object.freeze(headers);
}

export const COMMERCIAL_CSV_HEADERS = createLocalizedCommercialCsvHeaders();

export function serializeCommercialReportCsv(report, { includeBom = false } = {}) {
  const normalized =
    report && Array.isArray(report.items) && report.summary
      ? report
      : normalizePoolCommercialReport(report || {});

  const lines = [COMMERCIAL_CSV_HEADERS.map(escapeCommercialCsvCell).join(",")];
  for (const row of normalized.items) {
    const cells = [
      normalized.period,
      row.clientId,
      row.project,
      row.enabled ? tt("启用", "Enabled") : tt("停用", "Disabled"),
      row.totalCalls,
      row.claimCount,
      row.commitCount,
      row.peakActiveLeases,
      row.webhookDeliveries,
      row.webhookFailed,
      row.webhookFailureRatePct,
      row.resourceSharePct,
    ];
    lines.push(cells.map(escapeCommercialCsvCell).join(","));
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
  const data = await apiRequest(`/pool/commercial-report?${qs.toString()}`, {
    method: "GET",
    signal: options.signal,
  });
  return normalizePoolCommercialReport(data, period);
}

export function downloadCommercialReportCsv(report, options = {}) {
  const normalized =
    report && Array.isArray(report.items) && report.summary
      ? report
      : normalizePoolCommercialReport(report || {}, options.period);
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
