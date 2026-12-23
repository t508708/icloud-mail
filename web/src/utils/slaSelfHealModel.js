import {
  formatSlaPercent,
  normalizeSystemSlaSummary,
  unwrapSlaEnvelope,
} from "../api/admin/slaSelfHealModel.js";
import { apiRequest } from "../api/client.js";
import { isEnglish, tt } from "../i18n/index.js";

function toNonNegInt(value) {
  if (value === null || value === undefined || value === "") return 0;
  const num = Number(value);
  return Number.isFinite(num) && num > 0 ? Math.trunc(num) : 0;
}

function toFinitePctOrNull(value) {
  if (value === null || value === undefined || value === "") return null;
  const num = Number(value);
  if (!Number.isFinite(num)) return null;
  return Math.round(Math.min(100, Math.max(0, num)) * 100) / 100;
}

function extractRawWindow(root, winKey) {
  const windowsObj =
    root?.windows && typeof root.windows === "object" && !Array.isArray(root.windows)
      ? root.windows
      : {};
  if (winKey === "24h") {
    return (
      windowsObj["24h"] ||
      windowsObj.h24 ||
      root?.window_24h ||
      root?.window24h ||
      root?.sla_24h ||
      root?.last_24h ||
      {}
    );
  }
  return (
    windowsObj["7d"] ||
    windowsObj.d7 ||
    root?.window_7d ||
    root?.window7d ||
    root?.sla_7d ||
    root?.last_7d ||
    {}
  );
}

const SAMPLE_BASIS_LABELS = {
  account_health: ["账号在线健康", "Account health"],
  active_accounts: ["活跃巡检账号", "Active accounts"],
  self_heal: ["自愈巡检样本", "Self-heal checks"],
  self_heal_probe: ["自愈探测巡检", "Self-heal probe"],
  online_probe: ["在线巡检样本", "Online probes"],
  heartbeat: ["在线心跳巡检", "Online heartbeat"],
  capability_check: ["能力在线巡检", "Capability checks"],
  delivery: ["新信入站投递", "Inbound deliveries"],
};

const ZH_TO_EN_SAMPLE_BASIS = Object.fromEntries(
  Object.values(SAMPLE_BASIS_LABELS).map(([zh, en]) => [zh, en]),
);

export function formatSlaSampleBasisBadge(sampleBasis, activeAccounts = 0, english = isEnglish.value) {
  const count = toNonNegInt(activeAccounts);
  if (count > 0) {
    return english ? `${count} active accounts` : `巡检 ${count} 账号`;
  }
  const clean = String(sampleBasis ?? "").trim();
  if (!clean) {
    return english ? "Online availability" : "在线可用率";
  }
  const key = clean.toLowerCase().replace(/[\s-]+/g, "_");
  const hit = SAMPLE_BASIS_LABELS[key];
  if (hit) return english ? hit[1] : hit[0];
  if (english && /[\u4e00-\u9fff]/.test(clean)) {
    return ZH_TO_EN_SAMPLE_BASIS[clean] || "Online probe";
  }
  if (!/^[a-z0-9_.:-]+$/i.test(clean)) return clean;
  return english ? "Online probe" : "在线巡检";
}

export function enrichNormalizedSlaSummary(normalizedSummary, rawPayload = {}) {
  const base =
    normalizedSummary && typeof normalizedSummary === "object"
      ? normalizedSummary
      : normalizeSystemSlaSummary(rawPayload);
  const root = unwrapSlaEnvelope(rawPayload);
  const raw24 = extractRawWindow(root, "24h");
  const raw7d = extractRawWindow(root, "7d");

  const rootActiveAccounts = toNonNegInt(
    root?.active_accounts ??
      root?.activeAccounts ??
      root?.monitored_accounts ??
      root?.monitoredAccounts ??
      base?.total_accounts ??
      base?.state_counts?.total,
  );
  const rootSampleBasis = String(
    root?.sample_basis ?? root?.sampleBasis ?? base?.sample_basis ?? "",
  ).trim();

  const win24Base = base?.windows?.["24h"] || {};
  const win7dBase = base?.windows?.["7d"] || {};

  const win24 = {
    ...win24Base,
    evaluated_accounts: toNonNegInt(
      raw24?.evaluated_accounts ?? raw24?.evaluatedAccounts ?? win24Base?.evaluated_accounts,
    ),
    active_accounts: toNonNegInt(
      raw24?.active_accounts ??
        raw24?.activeAccounts ??
        raw24?.evaluated_accounts ??
        raw24?.evaluatedAccounts ??
        raw24?.monitored_accounts ??
        raw24?.monitoredAccounts ??
        win24Base?.active_accounts ??
        win24Base?.evaluated_accounts ??
        rootActiveAccounts,
    ),
    heartbeat_samples: toNonNegInt(
      raw24?.heartbeat_samples ?? raw24?.heartbeatSamples ?? raw24?.probe_samples ?? win24Base?.heartbeat_samples,
    ),
    sample_basis: String(
      raw24?.sample_basis ??
        raw24?.sampleBasis ??
        raw24?.evaluation_basis ??
        raw24?.evaluationBasis ??
        win24Base?.sample_basis ??
        win24Base?.evaluation_basis ??
        rootSampleBasis,
    ).trim(),
    sample_basis_zh: String(
      raw24?.sample_basis_zh ?? raw24?.sampleBasisZh ?? win24Base?.sample_basis_zh ?? "",
    ).trim(),
    sample_basis_en: String(
      raw24?.sample_basis_en ?? raw24?.sampleBasisEn ?? win24Base?.sample_basis_en ?? "",
    ).trim(),
  };

  const win7d = {
    ...win7dBase,
    evaluated_accounts: toNonNegInt(
      raw7d?.evaluated_accounts ?? raw7d?.evaluatedAccounts ?? win7dBase?.evaluated_accounts,
    ),
    active_accounts: toNonNegInt(
      raw7d?.active_accounts ??
        raw7d?.activeAccounts ??
        raw7d?.evaluated_accounts ??
        raw7d?.evaluatedAccounts ??
        raw7d?.monitored_accounts ??
        raw7d?.monitoredAccounts ??
        win7dBase?.active_accounts ??
        win7dBase?.evaluated_accounts ??
        rootActiveAccounts,
    ),
    heartbeat_samples: toNonNegInt(
      raw7d?.heartbeat_samples ?? raw7d?.heartbeatSamples ?? raw7d?.probe_samples ?? win7dBase?.heartbeat_samples,
    ),
    sample_basis: String(
      raw7d?.sample_basis ??
        raw7d?.sampleBasis ??
        raw7d?.evaluation_basis ??
        raw7d?.evaluationBasis ??
        win7dBase?.sample_basis ??
        win7dBase?.evaluation_basis ??
        rootSampleBasis,
    ).trim(),
    sample_basis_zh: String(
      raw7d?.sample_basis_zh ?? raw7d?.sampleBasisZh ?? win7dBase?.sample_basis_zh ?? "",
    ).trim(),
    sample_basis_en: String(
      raw7d?.sample_basis_en ?? raw7d?.sampleBasisEn ?? win7dBase?.sample_basis_en ?? "",
    ).trim(),
  };

  return {
    ...base,
    active_accounts: rootActiveAccounts,
    sample_basis: rootSampleBasis,
    windows: {
      ...(base?.windows || {}),
      "24h": win24,
      "7d": win7d,
    },
  };
}

export async function fetchEnrichedSystemSlaSummary({ signal } = {}) {
  const data = await apiRequest("/system/sla", {
    method: "GET",
    signal,
  });
  return enrichNormalizedSlaSummary(normalizeSystemSlaSummary(data), data);
}

export function resolveSlaWindowDisplay(summary, winKey = "24h") {
  const english = Boolean(isEnglish.value);
  const root = unwrapSlaEnvelope(summary);
  const win = extractRawWindow(root, winKey);

  const deliverySamples = toNonNegInt(
    win?.delivery_samples ??
      win?.deliverySamples ??
      win?.sample_count ??
      win?.sampleCount ??
      (winKey === "24h"
        ? root?.sample_count_24h ?? root?.delivery_samples_24h
        : root?.sample_count_7d ?? root?.delivery_samples_7d) ??
      root?.delivery_samples,
  );

  const stateSum =
    toNonNegInt(root?.state_counts?.healthy ?? root?.healthy) +
    toNonNegInt(root?.state_counts?.quarantined ?? root?.quarantined) +
    toNonNegInt(root?.state_counts?.probing ?? root?.probing) +
    toNonNegInt(root?.state_counts?.manual_required ?? root?.manual_required);

  const activeAccounts = toNonNegInt(
    win?.active_accounts ??
      win?.activeAccounts ??
      win?.evaluated_accounts ??
      win?.evaluatedAccounts ??
      win?.monitored_accounts ??
      win?.monitoredAccounts ??
      root?.active_accounts ??
      root?.activeAccounts ??
      root?.monitored_accounts ??
      root?.monitoredAccounts ??
      root?.state_counts?.total ??
      root?.total_accounts ??
      (Array.isArray(root?.items) && root.items.length > 0 ? root.items.length : stateSum),
  );

  const probeOrHeartbeatSamples = toNonNegInt(
    win?.heartbeat_samples ??
      win?.heartbeatSamples ??
      win?.probe_samples ??
      win?.completed_probes ??
      root?.heartbeat_samples,
  );

  const sampleBasis = String(
    win?.sample_basis ??
      win?.sampleBasis ??
      win?.evaluation_basis ??
      win?.evaluationBasis ??
      root?.sample_basis ??
      root?.sampleBasis ??
      "",
  ).trim();

  const sampleBasisZh = String(
    win?.sample_basis_zh ?? win?.sampleBasisZh ?? root?.sample_basis_zh ?? root?.sampleBasisZh ?? "",
  ).trim();
  const sampleBasisEn = String(
    win?.sample_basis_en ?? win?.sampleBasisEn ?? root?.sample_basis_en ?? root?.sampleBasisEn ?? "",
  ).trim();
  const localizedBasis = english ? sampleBasisEn : (sampleBasisZh || sampleBasisEn);

  const rawPct =
    win?.availability_pct ??
    win?.availabilityPct ??
    (winKey === "24h"
      ? root?.availability_24h_pct ?? root?.availability_pct_24h ?? root?.availability24hPct
      : root?.availability_7d_pct ?? root?.availability_pct_7d ?? root?.availability7dPct) ??
    root?.availability_pct ??
    root?.availabilityPct;

  const pct = toFinitePctOrNull(rawPct);
  const explicitlyEmpty = root?.has_data === false;

  if (!explicitlyEmpty && deliverySamples > 0 && pct !== null) {
    return {
      hasAvailability: true,
      hasDeliverySamples: true,
      availabilityPct: pct,
      valueText: formatSlaPercent(pct),
      badgeText: tt(`样本 ${deliverySamples}`, `${deliverySamples} samples`),
      badgeTone: "lg-badge--info",
      subText: tt(`新信投递 ${deliverySamples} 封`, `${deliverySamples} deliveries`),
      basisText: localizedBasis,
      deliverySamples,
      activeAccounts,
      sampleBasis,
      sampleBasisZh,
      sampleBasisEn,
    };
  }

  const hasOnlineBasis =
    !explicitlyEmpty &&
    pct !== null &&
    (activeAccounts > 0 ||
      probeOrHeartbeatSamples > 0 ||
      Boolean(sampleBasis) ||
      Boolean(sampleBasisZh || sampleBasisEn) ||
      pct > 0);

  if (hasOnlineBasis) {
    const noLatencyNote =
      winKey === "24h"
        ? tt("近 24h 无新入站延迟样本", "No new inbound latency samples in 24h")
        : tt("近 7d 无新入站延迟样本", "No new inbound latency samples in 7d");
    return {
      hasAvailability: true,
      hasDeliverySamples: false,
      availabilityPct: pct,
      valueText: formatSlaPercent(pct),
      badgeText: formatSlaSampleBasisBadge(sampleBasis, activeAccounts, english),
      badgeTone: "lg-badge--info",
      subText: localizedBasis || noLatencyNote,
      basisText: "",
      deliverySamples: 0,
      activeAccounts,
      sampleBasis,
      sampleBasisZh,
      sampleBasisEn,
    };
  }

  return {
    hasAvailability: false,
    hasDeliverySamples: false,
    availabilityPct: null,
    valueText: tt("暂无样本", "No samples"),
    badgeText: tt("暂无样本", "No samples"),
    badgeTone: "lg-badge--warn",
    subText:
      winKey === "24h"
        ? tt("等待 24h 巡检与入站样本", "Awaiting 24h telemetry samples")
        : tt("等待 7d 巡检与入站样本", "Awaiting 7d telemetry samples"),
    basisText: "",
    deliverySamples: 0,
    activeAccounts,
    sampleBasis,
    sampleBasisZh,
    sampleBasisEn,
  };
}
