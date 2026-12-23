import { tt } from "../i18n/index.js";

const CATALOG_DEFS = [
  { key: "device_aps", zh: "虚拟 Mac 与推送", en: "Virtual Mac & Push", subZh: "推送长连与受信", subEn: "Push & trust", route: "trusted-devices" },
  { key: "gsa_native", zh: "Apple 原生认证", en: "Apple Native Auth", subZh: "原生会话与续签", subEn: "Native session", route: "accounts" },
  { key: "icloud_plus", zh: "隐藏邮箱 (iCloud+)", en: "Hide My Email", subZh: "别名同步与创建", subEn: "Alias sync & create", route: "accounts" },
  { key: "mail_receiver", zh: "邮件接收通道", en: "Mail Receiver", subZh: "实时收件与投递", subEn: "Live mail delivery", route: "accounts" },
  { key: "family", zh: "Apple 家庭共享", en: "Family Sharing", subZh: "组织者与成员", subEn: "Organizer & members", route: "family" },
  { key: "store", zh: "App Store 订阅", en: "App Store Billing", subZh: "内购与账单会话", subEn: "Subscription & billing", route: "accounts" },
  { key: "account_web", zh: "账号网页会话", en: "Account Web Session", subZh: "account.apple.com", subEn: "account.apple.com", route: "accounts", standby: true },
  { key: "icloud_web", zh: "iCloud 网页会话", en: "iCloud Web Session", subZh: "icloud.com 会话", subEn: "icloud.com session", route: "accounts", standby: true },
];

export const CAPABILITY_CATALOG = Object.freeze(
  CATALOG_DEFS.map((d) =>
    Object.defineProperties(
      { key: d.key, route: d.route, ...(d.standby ? { standby: true } : {}) },
      {
        label: { enumerable: true, get: () => tt(d.zh, d.en) },
        subtitle: { enumerable: true, get: () => tt(d.subZh, d.subEn) },
      },
    ),
  ),
);

const STANDBY_FRESHNESS_MS = 72 * 3600 * 1000;
const ON_DEMAND_BUSINESS_CAPABILITIES = new Set(["store", "icloud_plus"]);

const CAPABILITY_BUCKET_FIELDS = [
  "ready", "standby_ready", "refreshing", "backoff", "action_required",
  "revoked", "error", "standby", "standby_degraded", "not_configured", "standby_unconfigured",
];

const toNonNegInt = (v) => {
  const n = Number(v);
  return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : 0;
};

function isStandbyCheckEntry(item) {
  if (typeof item?.standby === "boolean") return item.standby;
  const st = String(item?.status || "").trim().toLowerCase();
  return st === "standby" || st.startsWith("standby_") || st === "idle";
}

function adaptCapabilitySubtitle(baseSubtitle) {
  return String(baseSubtitle || "")
    .replace(/（按需冷备）$/u, "")
    .replace(/\s*\((?:on-demand standby|auto keepalive|standby)\)$/i, "")
    .trim();
}

function subtractCapabilityBuckets(totalBuckets = {}, partBuckets = {}) {
  const diff = {};
  for (const field of CAPABILITY_BUCKET_FIELDS) {
    diff[field] = Math.max(0, toNonNegInt(totalBuckets?.[field]) - toNonNegInt(partBuckets?.[field]));
  }
  return diff;
}

function resolveRoleCapabilityBuckets(key, fullBuckets, metrics, selfCheck, primaryCheck, companionCheck) {
  const pickObj = (v) => (v && typeof v === "object" && !Array.isArray(v) ? v : null);
  const reqExplicit =
    pickObj(metrics?.required_capabilities?.[key]) ||
    pickObj(selfCheck?.required_capabilities?.[key]) ||
    pickObj(fullBuckets?.required) ||
    pickObj(primaryCheck?.counts) ||
    pickObj(primaryCheck?.buckets);
  const stbExplicit =
    pickObj(metrics?.standby_capabilities?.[key]) ||
    pickObj(selfCheck?.standby_capabilities?.[key]) ||
    pickObj(fullBuckets?.optional) ||
    pickObj(fullBuckets?.standby_buckets) ||
    pickObj(companionCheck?.counts) ||
    pickObj(companionCheck?.buckets);
  if (!reqExplicit && !stbExplicit) return { hasRoleBuckets: false, reqBuckets: null, stbBuckets: null };
  return {
    hasRoleBuckets: true,
    reqBuckets: reqExplicit || subtractCapabilityBuckets(fullBuckets, stbExplicit),
    stbBuckets: stbExplicit || subtractCapabilityBuckets(fullBuckets, reqExplicit),
  };
}

export function buildCapabilityHeatmap(metrics = {}, selfCheck = null) {
  const rawCaps = metrics?.capabilities && typeof metrics.capabilities === "object" ? metrics.capabilities : {};
  const recentChecks = Array.isArray(selfCheck?.apple_recent)
    ? selfCheck.apple_recent
    : Array.isArray(metrics?.apple_recent)
      ? metrics.apple_recent
      : [];
  const recentCheckMap = new Map();
  for (const item of recentChecks) {
    const name = String(item?.name || item?.capability || item?.key || "").trim().toLowerCase();
    const st = String(item?.status || "").trim().toLowerCase();
    if (name && st) {
      recentCheckMap.set(name, { status: st, standby: isStandbyCheckEntry(item), counts: item?.counts || null, buckets: item?.buckets || null });
    }
  }
  const capRecentMap =
    (selfCheck?.apple_capabilities_recent && typeof selfCheck.apple_capabilities_recent === "object" ? selfCheck.apple_capabilities_recent : null) ||
    (metrics?.capability_recent && typeof metrics.capability_recent === "object" ? metrics.capability_recent : {});
  const nowMs = Date.now();

  return CAPABILITY_CATALOG.map((meta) => {
    const primaryCheck = recentCheckMap.get(meta.key) || null;
    const companionStandbyCheck = recentCheckMap.get(`${meta.key}_standby`) || null;
    const isStandby = primaryCheck ? primaryCheck.standby : Boolean(meta.standby);
    const primaryStatus = primaryCheck?.status || "";
    const b = rawCaps[meta.key] || {};
    const businessOptional = ON_DEMAND_BUSINESS_CAPABILITIES.has(meta.key);

    const rawReadyBucketCount = toNonNegInt(b.ready) + toNonNegInt(b.standby_ready);
    const rawBrokenBucketCount = toNonNegInt(b.action_required) + toNonNegInt(b.revoked) + toNonNegInt(b.error);
    const rawRecoveringBucketCount = toNonNegInt(b.refreshing) + toNonNegInt(b.backoff);
    const rawStandbyBucketCount = toNonNegInt(b.standby);
    const rawNotConfiguredBucketCount = toNonNegInt(b.not_configured) + toNonNegInt(b.standby_unconfigured);

    const { hasRoleBuckets, reqBuckets, stbBuckets } = resolveRoleCapabilityBuckets(
      meta.key, b, metrics, selfCheck, primaryCheck, companionStandbyCheck,
    );

    const primaryHealthy = !isStandby && ["healthy", "ok", "pass"].includes(primaryStatus);
    const lastSuccessRaw = capRecentMap?.[meta.key]?.last_success_at ?? capRecentMap?.[meta.key]?.lastSuccessAt ?? null;
    const lastSuccessMs = lastSuccessRaw ? Date.parse(String(lastSuccessRaw)) : NaN;

    let ready = 0, recovering = 0, broken = 0;
    let roleCountsAmbiguous = false, readyCountKnown = true, hideRatioBar = false, isPoolSessionScope = false;
    const hasAuthoritativeStatus = Boolean(primaryStatus || companionStandbyCheck?.status);
    let effectiveBrokenBucketCount = rawBrokenBucketCount;
    let effectiveRecoveringBucketCount = rawRecoveringBucketCount;
    let effectiveReadyBucketCount = rawReadyBucketCount;
    let brokenCountKnown = true, recoveringCountKnown = true, companionCountKnown = false;
    let standbyRevoked = 0, countStandbyDegraded = 0, standbyAccountUnready = 0;
    let companionStandbyDegraded = false, companionRevokedCount = 0, companionDegradedOnlyCount = 0, companionUnreadyCount = 0;
    let hasStandbyDegraded = false, staleOnlyStandbyDegraded = false;
    let standbyDormant = 0, notConfigured = 0, standbyDegradedCount = 0, standbyUnready = 0;
    let severity = "info", primarySeverity = "info", statusLabel = tt("按需待命", "Standby");
    let secondarySeverity = "", secondaryStatusLabel = "";
    let onDemandOptional = false;

    if (businessOptional) {
      // Store & iCloud+ are on-demand business channels: only explicit hard errors alert.
      // Standby, backoff, refreshing, unconfigured, missing-timestamp, or >72h idle stay non-warning.
      onDemandOptional = true;
      const hardStatusFailure = [primaryStatus, companionStandbyCheck?.status].some((st) =>
        ["action_required", "error", "revoked", "failed"].includes(st),
      );
      const roleHardBroken = hasRoleBuckets
        ? toNonNegInt(reqBuckets?.action_required) +
          toNonNegInt(reqBuckets?.revoked) +
          toNonNegInt(reqBuckets?.error) +
          toNonNegInt(stbBuckets?.action_required) +
          toNonNegInt(stbBuckets?.revoked) +
          toNonNegInt(stbBuckets?.error)
        : 0;
      const hardBrokenCount = Math.max(rawBrokenBucketCount, roleHardBroken);
      ready = rawReadyBucketCount;
      notConfigured = rawNotConfiguredBucketCount;
      effectiveReadyBucketCount = ready;
      effectiveRecoveringBucketCount = 0;

      if (hardBrokenCount > 0 || hardStatusFailure) {
        broken = hardBrokenCount > 0 ? hardBrokenCount : 1;
        brokenCountKnown = hardBrokenCount > 0;
        effectiveBrokenBucketCount = broken;
        severity = "err";
        primarySeverity = "err";
        statusLabel = hardBrokenCount > 0 ? tt(`${broken} 需介入`, `${broken} need action`) : tt("需介入", "Needs action");
      } else {
        effectiveBrokenBucketCount = 0;
        const readySignal =
          ready > 0 || ["healthy", "ok", "pass", "ready", "standby_ready"].includes(primaryStatus);
        severity = readySignal ? "ok" : "info";
        primarySeverity = severity;
        statusLabel = readySignal ? tt("在线就绪", "Ready") : tt("按需待命", "On Demand");
      }
    } else if (isStandby) {
      const sb = hasRoleBuckets ? stbBuckets : b;
      const hasAuthoritativeStandbyStatus = Boolean(primaryStatus || companionStandbyCheck?.status);
      const canTrustStandbyCounts = hasRoleBuckets || !hasAuthoritativeStandbyStatus;
      const recentStandbyDegraded = businessOptional
        ? [primaryStatus, companionStandbyCheck?.status].some((status) => ["action_required", "error", "revoked"].includes(status))
        : primaryStatus === "standby_degraded" || primaryStatus === "degraded" || companionStandbyCheck?.status === "standby_degraded";
      const rawSbReady = toNonNegInt(sb.ready) + toNonNegInt(sb.standby_ready);
      const rawSbRecovering = toNonNegInt(sb.refreshing);
      const rawSbRevoked = toNonNegInt(sb.revoked);
      const rawSbDegraded = toNonNegInt(sb.action_required) + toNonNegInt(sb.error) + (businessOptional ? 0 : toNonNegInt(sb.backoff)) + (businessOptional ? 0 : toNonNegInt(sb.standby_degraded));
      const staleStandbyReady = !businessOptional && rawSbReady > 0 && Number.isFinite(lastSuccessMs) && nowMs - lastSuccessMs > STANDBY_FRESHNESS_MS;

      const rawSbBrokenOnly = toNonNegInt(sb.action_required) + toNonNegInt(sb.revoked) + toNonNegInt(sb.error) + toNonNegInt(sb.standby_degraded);
      const rawSbRecovOnly = toNonNegInt(sb.refreshing) + toNonNegInt(sb.backoff);
      effectiveReadyBucketCount = rawSbReady;
      effectiveBrokenBucketCount = rawSbBrokenOnly;
      effectiveRecoveringBucketCount = rawSbRecovOnly;

      hasStandbyDegraded = hasAuthoritativeStandbyStatus ? recentStandbyDegraded : rawSbRevoked + rawSbDegraded > 0 || staleStandbyReady;

      if (!hasStandbyDegraded) {
        if (canTrustStandbyCounts) {
          ready = rawSbReady;
          recovering = rawSbRecovering;
          standbyDormant = toNonNegInt(sb.standby);
          notConfigured = toNonNegInt(sb.not_configured) + toNonNegInt(sb.standby_unconfigured);
        } else {
          roleCountsAmbiguous = true; readyCountKnown = false; hideRatioBar = true;
          standbyDormant = primaryStatus === "standby" ? 1 : 0;
        }
        [severity, statusLabel] =
          canTrustStandbyCounts && recovering > 0
            ? ["info", tt(`${recovering} 冷备刷新`, `${recovering} refreshing`)]
            : primaryStatus === "standby_ready" || ["healthy", "ok", "pass"].includes(primaryStatus)
              ? ["ok", tt("冷备就绪", "Keepalive ready")]
              : primaryStatus === "standby" || (canTrustStandbyCounts && standbyDormant > 0)
                ? ["info", canTrustStandbyCounts && standbyDormant > 0 ? tt(`${standbyDormant} 冷备休眠`, `${standbyDormant} standby`) : tt("冷备休眠", "Standby")]
                : canTrustStandbyCounts && ready > 0
                  ? ["ok", tt("冷备就绪", "Keepalive ready")]
                  : ["info", tt("冷备未启用", "Standby off")];
      } else if (canTrustStandbyCounts) {
        ready = rawSbReady;
        recovering = rawSbRecovering;
        standbyRevoked = rawSbRevoked;
        countStandbyDegraded = rawSbDegraded;
        standbyAccountUnready = standbyRevoked + countStandbyDegraded;
        staleOnlyStandbyDegraded = Boolean(rawSbBrokenOnly === 0 && rawSbRecovOnly === 0);
        standbyDormant = toNonNegInt(sb.standby);
        notConfigured = toNonNegInt(sb.not_configured) + toNonNegInt(sb.standby_unconfigured);
        standbyDegradedCount = countStandbyDegraded;
        standbyUnready = standbyAccountUnready + (staleOnlyStandbyDegraded ? 1 : 0);
        [severity, statusLabel] =
          standbyRevoked > 0
            ? ["warn", tt(`${standbyRevoked} 冷备已撤销`, `${standbyRevoked} revoked`)]
            : countStandbyDegraded > 0
              ? ["warn", tt(`${countStandbyDegraded} 冷备失活`, `${countStandbyDegraded} inactive`)]
              : ["warn", tt("冷备失活", "Standby inactive")];
      } else {
        roleCountsAmbiguous = true; readyCountKnown = false; hideRatioBar = true;
        staleOnlyStandbyDegraded = Boolean(rawBrokenBucketCount === 0 && rawRecoveringBucketCount === 0);
        standbyUnready = 1;
        [severity, statusLabel] = ["warn", tt("冷备失活", "Standby inactive")];
      }
      primarySeverity = severity;
    } else if (hasRoleBuckets) {
      ready = toNonNegInt(reqBuckets.ready);
      const reqBroken = toNonNegInt(reqBuckets.action_required) + toNonNegInt(reqBuckets.revoked) + toNonNegInt(reqBuckets.error);
      const reqRecovering = toNonNegInt(reqBuckets.refreshing) + toNonNegInt(reqBuckets.backoff);
      effectiveReadyBucketCount = ready;
      effectiveBrokenBucketCount = reqBroken;
      effectiveRecoveringBucketCount = reqRecovering;
      const reqUnreadyOther = toNonNegInt(reqBuckets.not_configured) + toNonNegInt(reqBuckets.standby);
      recovering = primaryHealthy ? 0 : reqRecovering;
      if (primaryHealthy) broken = 0;
      else if (reqBroken > 0) broken = reqBroken;
      else if (primaryStatus === "degraded" && reqRecovering === 0) {
        broken = Math.max(1, reqUnreadyOther);
        brokenCountKnown = reqUnreadyOther > 0;
      }
      notConfigured = toNonNegInt(reqBuckets.not_configured);

      companionRevokedCount = toNonNegInt(stbBuckets.revoked);
      companionDegradedOnlyCount =
        toNonNegInt(stbBuckets.action_required) + toNonNegInt(stbBuckets.error) + toNonNegInt(stbBuckets.backoff) + toNonNegInt(stbBuckets.standby_degraded);
      companionUnreadyCount = companionRevokedCount + companionDegradedOnlyCount;
      companionStandbyDegraded = companionStandbyCheck?.status === "standby_degraded" || companionUnreadyCount > 0;
      companionCountKnown = companionUnreadyCount > 0;
      hasStandbyDegraded = companionStandbyDegraded;
      standbyDegradedCount = companionDegradedOnlyCount;
      standbyUnready = companionStandbyDegraded ? Math.max(1, companionUnreadyCount) : 0;

      const companionBadgeText =
        companionRevokedCount > 0
          ? tt(`${companionRevokedCount} 冷备已撤销`, `${companionRevokedCount} standby revoked`)
          : companionDegradedOnlyCount > 0
            ? tt(`${companionDegradedOnlyCount} 冷备失活`, `${companionDegradedOnlyCount} standby inactive`)
            : tt("冷备失活", "Standby inactive");

      if (broken > 0 || recovering > 0) {
        primarySeverity = broken > 0 ? "err" : "warn";
        severity = primarySeverity;
        statusLabel =
          broken > 0
            ? brokenCountKnown ? tt(`${broken} 需介入`, `${broken} need action`) : tt("需介入", "Needs action")
            : tt(`${recovering} 恢复中`, `${recovering} recovering`);
        if (companionStandbyDegraded) {
          secondarySeverity = "warn";
          secondaryStatusLabel = companionBadgeText;
        }
      } else if (companionStandbyDegraded) {
        severity = "warn";
        primarySeverity = "warn";
        statusLabel =
          companionRevokedCount > 0
            ? tt(`就绪 · ${companionRevokedCount} 冷备已撤销`, `Ready · ${companionRevokedCount} standby revoked`)
            : companionDegradedOnlyCount > 0
              ? tt(`就绪 · ${companionDegradedOnlyCount} 冷备失活`, `Ready · ${companionDegradedOnlyCount} standby inactive`)
              : tt("就绪 · 旁路冷备失活", "Ready · Standby inactive");
      } else if (ready > 0 || primaryHealthy) {
        severity = "ok";
        primarySeverity = "ok";
        statusLabel = tt("在线就绪", "Ready");
      }
    } else {
      ready = toNonNegInt(b.ready);
      notConfigured = toNonNegInt(b.not_configured);
      companionStandbyDegraded = companionStandbyCheck?.status === "standby_degraded";
      hasStandbyDegraded = companionStandbyDegraded;

      if (!primaryHealthy && companionStandbyDegraded) {
        roleCountsAmbiguous = true; readyCountKnown = false; hideRatioBar = true; ready = 0; notConfigured = 0;
        const onlyRecoveringInPool =
          rawBrokenBucketCount === 0 && rawRecoveringBucketCount > 0 && toNonNegInt(b.not_configured) === 0 && toNonNegInt(b.standby) === 0;
        if (onlyRecoveringInPool) {
          recovering = 1; recoveringCountKnown = false; primarySeverity = "warn"; statusLabel = tt("恢复中", "Recovering");
        } else {
          broken = 1; brokenCountKnown = false; primarySeverity = "err"; statusLabel = tt("需介入", "Needs action");
        }
        severity = primarySeverity; secondarySeverity = "warn"; secondaryStatusLabel = tt("冷备失活", "Standby inactive");
        standbyUnready = 1;
      } else if (primaryHealthy && companionStandbyDegraded) {
        roleCountsAmbiguous = true; readyCountKnown = false; hideRatioBar = true; ready = 0; notConfigured = 0;
        standbyUnready = 1; severity = "warn"; primarySeverity = "warn";
        statusLabel = tt("就绪 · 旁路冷备失活", "Ready · Standby inactive");
      } else if (primaryStatus) {
        isPoolSessionScope = true; roleCountsAmbiguous = true; readyCountKnown = false; hideRatioBar = true; ready = 0; notConfigured = 0;
        if (primaryHealthy) {
          severity = "ok"; primarySeverity = "ok"; statusLabel = tt("在线就绪", "Ready");
        } else {
          const onlyRecov = rawBrokenBucketCount === 0 && rawRecoveringBucketCount > 0 && rawNotConfiguredBucketCount === 0 && rawStandbyBucketCount === 0;
          if (onlyRecov) {
            recovering = 1; recoveringCountKnown = false; severity = "warn"; primarySeverity = "warn"; statusLabel = tt("恢复中", "Recovering");
          } else {
            broken = 1; brokenCountKnown = false; severity = "err"; primarySeverity = "err"; statusLabel = tt("需介入", "Needs action");
          }
        }
      } else {
        recovering = rawRecoveringBucketCount;
        broken = rawBrokenBucketCount;
        if (broken > 0) {
          severity = "err"; primarySeverity = "err"; statusLabel = tt(`${broken} 需介入`, `${broken} need action`);
        } else if (recovering > 0) {
          severity = "warn"; primarySeverity = "warn"; statusLabel = tt(`${recovering} 恢复中`, `${recovering} recovering`);
        } else if (ready > 0) {
          severity = "ok"; primarySeverity = "ok"; statusLabel = tt("在线就绪", "Ready");
        }
      }
    }

    const activeBusinessOptional = businessOptional ? !broken : false;
    const effectiveStandbyTile = activeBusinessOptional ? true : isStandby;
    const standbyPending = effectiveStandbyTile ? standbyDormant : 0;
    const activeFaultOrUnready = businessOptional ? broken : effectiveStandbyTile ? standbyAccountUnready : broken;
    const configuredTotal = businessOptional
      ? ready + broken
      : ready + recovering + activeFaultOrUnready + standbyDormant;
    const denom = configuredTotal > 0 ? configuredTotal : 1;
    const warnSegmentCount = businessOptional
      ? 0
      : isStandby
        ? recovering + standbyAccountUnready
        : recovering + (companionStandbyDegraded ? Math.max(1, companionUnreadyCount) : 0);
    const suppressBar = businessOptional ? ready === 0 && broken === 0 : hideRatioBar || roleCountsAmbiguous;
    const poolTotal = rawReadyBucketCount + rawRecoveringBucketCount + rawBrokenBucketCount + rawStandbyBucketCount + rawNotConfiguredBucketCount;

    return {
      key: meta.key,
      label: meta.label,
      route: meta.route,
      subtitle: adaptCapabilitySubtitle(meta.subtitle),
      standby: effectiveStandbyTile,
      onDemandOptional,
      primaryStatus,
      hasRoleBuckets,
      hasAuthoritativeStatus,
      isPoolSessionScope,
      hideRatioBar: suppressBar,
      poolReady: rawReadyBucketCount,
      poolRecovering: rawRecoveringBucketCount,
      poolBroken: rawBrokenBucketCount,
      poolStandby: rawStandbyBucketCount,
      poolNotConfigured: rawNotConfiguredBucketCount,
      poolTotal,
      standbyDegraded: hasStandbyDegraded,
      standbyDegradedCount,
      standbyRevoked,
      standbyAccountUnready,
      companionStandbyDegraded,
      companionUnreadyCount,
      companionCountKnown,
      roleCountsAmbiguous,
      readyCountKnown,
      brokenCountKnown,
      recoveringCountKnown,
      staleOnlyStandbyDegraded,
      rawReadyBucketCount,
      rawBrokenBucketCount,
      rawRecoveringBucketCount,
      rawStandbyBucketCount,
      rawNotConfiguredBucketCount,
      effectiveReadyBucketCount,
      effectiveBrokenBucketCount,
      effectiveRecoveringBucketCount,
      ready,
      recovering,
      broken,
      standbyPending,
      standbyDormant,
      standbyUnready,
      notConfigured,
      configuredTotal,
      total: configuredTotal + notConfigured,
      severity,
      primarySeverity,
      statusLabel,
      secondarySeverity,
      secondaryStatusLabel,
      readyPct: !suppressBar && configuredTotal > 0 ? Math.round((ready / denom) * 100) : 0,
      warnPct: !suppressBar && configuredTotal > 0 ? Math.round((warnSegmentCount / denom) * 100) : 0,
      errPct: !suppressBar && !isStandby && configuredTotal > 0 ? Math.round((broken / denom) * 100) : 0,
      standbyPct: !suppressBar && isStandby && configuredTotal > 0 ? Math.round((standbyPending / denom) * 100) : 0,
    };
  });
}
