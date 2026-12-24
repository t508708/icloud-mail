import { computed, getCurrentInstance, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { tt } from "../i18n/index.js";
import { CAPABILITY_CATALOG, buildCapabilityHeatmap } from "../utils/capabilityHeatmap.js";
import { DENSITY_CHANGE_EVENT } from "../utils/densityPreference.js";
import { getPerformanceTier, isLowSpecTier } from "./usePerformanceTier.js";

export { CAPABILITY_CATALOG, buildCapabilityHeatmap };

const toNonNegInt = (v) => { const n = Number(v); return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : 0; };

export function prefersReducedMotion() {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" && Boolean(window.matchMedia("(prefers-reduced-motion: reduce)").matches);
}

export function prefersReducedTransparency() {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" && Boolean(window.matchMedia("(prefers-reduced-transparency: reduce)").matches);
}

export function useLiquidStagger(index = 0, stepMs = 45) {
  return { "--lg-stagger-delay": `${Math.max(0, Math.min(8, Math.trunc(Number(index) || 0))) * stepMs}ms` };
}

export function useLiquidPress({ sweepMs = 320 } = {}) {
  const sweeping = ref(false);
  let sweepTimer = null;
  function triggerPress() {
    if (prefersReducedMotion()) return;
    sweeping.value = true;
    if (sweepTimer) clearTimeout(sweepTimer);
    sweepTimer = setTimeout(() => { sweeping.value = false; }, Math.max(80, Math.trunc(Number(sweepMs) || 320)));
  }
  if (getCurrentInstance()) {
    onBeforeUnmount(() => { if (sweepTimer) clearTimeout(sweepTimer); });
  }
  return {
    sweeping,
    pressClasses: computed(() => ({ "lg-motion-press": true, "is-sweeping": sweeping.value })),
    triggerPress,
  };
}

export function createLiquidSpecularDirective(defaultEnv) {
  return {
    mounted(el, binding) {
      if (!el) return;
      const env = binding?.value && typeof binding.value === "object" ? binding.value : defaultEnv;
      const reduced = env?.prefersReducedMotion !== undefined
        ? Boolean(env.prefersReducedMotion)
        : (prefersReducedMotion() || prefersReducedTransparency());
      const tier = env?.tier || getPerformanceTier(env);
      if (reduced || tier === "lite" || (!env?.tier && isLowSpecTier())) {
        el.setAttribute?.("data-lg-specular", "off");
        return;
      }
      el.setAttribute?.("data-lg-specular", "static");
    },
    beforeUnmount(el) {
      el?.removeAttribute?.("data-lg-specular");
    },
  };
}

export const vLiquidSpecular = createLiquidSpecularDirective();

export function computeDropletKinematics(prevX, nextX, width) {
  const from = Number(prevX);
  const to = Number(nextX);
  if (!Number.isFinite(from) || !Number.isFinite(to)) {
    return { moved: false, stretchX: 1, squashY: 1 };
  }
  const travel = Math.abs(to - from);
  if (travel < 2) {
    return { moved: false, stretchX: 1, squashY: 1 };
  }
  // Apple-restrained smooth glide: zero stretch/squash distortion, pure damped translation.
  return { moved: true, stretchX: 1, squashY: 1 };
}

export function useLiquidSegmented(trackRef, activeKeyRef) {
  const thumbStyle = ref({
    "--lg-seg-x": "3px",
    "--lg-seg-w": "0px",
    "--lg-droplet-stretch-x": "1",
    "--lg-droplet-squash-y": "1",
    opacity: "0",
  });
  const dropletState = ref("idle");
  let resizeObserver = null;
  let dropletTimer = null;
  let dropletFrame = null;
  let dropletReadyFrame = null;
  let densityFrame = null;
  let lastX = null;
  let lastWidth = 0;
  let thumbAnimation = null;
  let syncSeq = 0;

  function applyThumbDropletAttr(state) {
    const thumbEl = trackRef.value?.querySelector?.(".lg-segmented__thumb");
    if (!thumbEl) return;
    if (dropletFrame !== null) cancelAnimationFrame(dropletFrame);
    if (dropletReadyFrame !== null) cancelAnimationFrame(dropletReadyFrame);
    dropletFrame = dropletReadyFrame = null;
    if (state === "moving") {
      if (thumbEl.getAttribute("data-droplet-state") === "moving") {
        thumbEl.setAttribute("data-droplet-state", "idle");
        dropletFrame = requestAnimationFrame(() => {
          dropletFrame = null;
          dropletReadyFrame = requestAnimationFrame(() => {
            dropletReadyFrame = null;
            thumbEl.setAttribute("data-droplet-state", "moving");
          });
        });
        return;
      }
      thumbEl.setAttribute("data-droplet-state", "moving");
      return;
    }
    thumbEl.setAttribute("data-droplet-state", "idle");
  }

  function syncThumb(options = {}) {
    const seq = ++syncSeq;
    thumbAnimation?.cancel();
    thumbAnimation = null;
    const animateDroplet = Boolean(options?.animateDroplet);
    const activeBtn = trackRef.value?.querySelector('[data-seg-active="true"]');
    if (!activeBtn) {
      thumbStyle.value = {
        "--lg-seg-x": "3px",
        "--lg-seg-w": "0px",
        "--lg-droplet-stretch-x": "1",
        "--lg-droplet-squash-y": "1",
        opacity: "0",
      };
      dropletState.value = "idle";
      applyThumbDropletAttr("idle");
      lastX = null;
      lastWidth = 0;
      return;
    }
    const x = Math.max(0, activeBtn.offsetLeft);
    const w = Math.max(0, activeBtn.offsetWidth);
    const kinematics = animateDroplet && lastX !== null && !prefersReducedMotion()
      ? computeDropletKinematics(lastX, x, w)
      : { moved: false, stretchX: 1, squashY: 1 };
    const fromX = lastX;
    const fromWidth = lastWidth;

    thumbStyle.value = {
      "--lg-seg-x": `${x}px`,
      "--lg-seg-w": `${w}px`,
      "--lg-droplet-stretch-x": "1",
      "--lg-droplet-squash-y": "1",
      opacity: w > 0 ? "1" : "0",
    };
    lastX = x;
    lastWidth = w;
    if (
      animateDroplet &&
      fromX !== null &&
      fromWidth > 0 &&
      w > 0 &&
      Math.abs(fromWidth - w) > 0.5 &&
      !prefersReducedMotion()
    ) {
      // Set final layout width once; glide width & position smoothly on compositor with zero overshoot.
      void nextTick(() => {
        if (seq !== syncSeq) return;
        const thumb = trackRef.value?.querySelector?.(".lg-segmented__thumb");
        thumbAnimation = thumb?.animate?.([
          { transform: `translate3d(${fromX}px, 0, 0) scaleX(${fromWidth / w})` },
          { transform: `translate3d(${x}px, 0, 0) scaleX(1)` },
        ], { duration: 200, easing: "cubic-bezier(0.22, 1, 0.36, 1)" });
      });
    }

    if (kinematics.moved) {
      dropletState.value = "moving";
      applyThumbDropletAttr("moving");
      if (dropletTimer) clearTimeout(dropletTimer);
      dropletTimer = setTimeout(() => {
        dropletState.value = "idle";
        applyThumbDropletAttr("idle");
      }, 210);
    } else {
      dropletState.value = "idle";
      applyThumbDropletAttr("idle");
    }
  }

  function handleDensityChange() {
    if (densityFrame !== null) cancelAnimationFrame(densityFrame);
    void nextTick(() => {
      densityFrame = requestAnimationFrame(() => {
        densityFrame = null;
        syncThumb({ animateDroplet: false });
      });
    });
  }

  watch(activeKeyRef, () => void nextTick(() => syncThumb({ animateDroplet: true })), { flush: "post" });
  onMounted(() => {
    void nextTick(() => syncThumb({ animateDroplet: false }));
    if (typeof ResizeObserver === "function" && trackRef.value) {
      resizeObserver = new ResizeObserver(() => syncThumb({ animateDroplet: false }));
      resizeObserver.observe(trackRef.value);
    }
    if (typeof window !== "undefined") {
      window.addEventListener(DENSITY_CHANGE_EVENT, handleDensityChange);
    }
  });
  onBeforeUnmount(() => {
    syncSeq++;
    thumbAnimation?.cancel();
    if (dropletTimer) clearTimeout(dropletTimer);
    if (dropletFrame !== null) cancelAnimationFrame(dropletFrame);
    if (dropletReadyFrame !== null) cancelAnimationFrame(dropletReadyFrame);
    if (densityFrame !== null) cancelAnimationFrame(densityFrame);
    dropletTimer = null;
    densityFrame = null;
    resizeObserver?.disconnect();
    if (typeof window !== "undefined") {
      window.removeEventListener(DENSITY_CHANGE_EVENT, handleDensityChange);
    }
  });
  return { thumbStyle, dropletState, syncThumb };
}

export function liquidBadgeTone(severity) {
  const s = String(severity || "").toLowerCase();
  if (["ok", "healthy", "pass", "ready"].includes(s)) return "lg-badge--ok";
  if (["warn", "warning", "degraded", "backoff", "refreshing"].includes(s)) return "lg-badge--warn";
  if (["err", "error", "danger", "unhealthy", "fail", "action_required", "revoked"].includes(s)) return "lg-badge--err";
  return "lg-badge--info";
}

export function useLiquidScrollMask(containerRef) {
  const showTop = ref(false), showBottom = ref(false);
  let resizeObserver = null;
  let scrollRafId = 0;
  function updateMask() {
    const el = containerRef.value;
    if (!el) return;
    showTop.value = el.scrollTop > 6;
    showBottom.value = el.scrollHeight - el.clientHeight - el.scrollTop > 6;
  }
  function scheduleMaskUpdate() {
    if (scrollRafId) return;
    if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
      scrollRafId = window.requestAnimationFrame(() => {
        scrollRafId = 0;
        updateMask();
      });
    } else {
      updateMask();
    }
  }
  onMounted(() => {
    updateMask();
    const el = containerRef.value;
    if (el) {
      el.addEventListener("scroll", scheduleMaskUpdate, { passive: true });
      if (typeof ResizeObserver === "function") { resizeObserver = new ResizeObserver(scheduleMaskUpdate); resizeObserver.observe(el); }
    }
  });
  onBeforeUnmount(() => {
    if (scrollRafId && typeof window !== "undefined" && typeof window.cancelAnimationFrame === "function") {
      window.cancelAnimationFrame(scrollRafId);
    }
    scrollRafId = 0;
    containerRef.value?.removeEventListener("scroll", scheduleMaskUpdate);
    resizeObserver?.disconnect();
  });
  return { scrollMaskAttrs: computed(() => ({ "data-scroll-top": showTop.value ? "1" : "0", "data-scroll-bottom": showBottom.value ? "1" : "0" })), updateMask };
}

const BUSINESS_OR_DISABLED_STANDBY_RE = /^(?:store|apple_store_session|icloud_plus|hme_alias)(?:_standby)?$/i;

export function isBusinessOrDisabledStandbySelfCheck(selfCheck = null) {
  const recentChecks = Array.isArray(selfCheck?.apple_recent) ? selfCheck.apple_recent : [];
  const degradedItems = recentChecks.filter(
    (item) => String(item?.status || "").trim().toLowerCase() === "standby_degraded",
  );
  if (degradedItems.length === 0) return false;
  return degradedItems.every((item) => {
    const name = String(item?.name || item?.capability || item?.key || "").trim();
    return (
      BUSINESS_OR_DISABLED_STANDBY_RE.test(name) ||
      item?.enabled === false ||
      item?.enabled === 0 ||
      item?.account_enabled === false ||
      item?.account_enabled === 0
    );
  });
}

export function resolveSelfCheckDisplay({ selfCheck = null, selfCheckState = "loading" } = {}) {
  if (selfCheckState === "loading") return { ok: false, tone: "lg-badge--info", label: tt("检查中", "Checking") };
  if (selfCheckState === "unavailable") return { ok: false, tone: "lg-badge--warn", label: tt("暂不可用", "Unavailable") };
  if (selfCheckState === "stale") return { ok: false, tone: "lg-badge--warn", label: tt("快照（刷新受限）", "Snapshot (stale)") };
  const raw = String(selfCheck?.overall_status || "").trim().toLowerCase();
  const posture = String(selfCheck?.posture_level || "").trim().toLowerCase();
  const slaWarn = Boolean(selfCheck?.sla_warning) || String(selfCheck?.sla_24h?.status || "").trim().toLowerCase() === "warning";
  const businessOnlyStandby = isBusinessOrDisabledStandbySelfCheck(selfCheck);
  const labels = {
    healthy: tt("全部健康", "Healthy"),
    ok: tt("正常", "OK"),
    pass: tt("通过", "Passed"),
    degraded: tt("局部降级", "Degraded"),
    warning: tt("存在预警", "Warning"),
    standby_warning: tt("冷备通道失活", "Standby inactive"),
    unhealthy: tt("存在异常", "Unhealthy"),
    error: tt("检查异常", "Error"),
    fail: tt("未通过", "Failed"),
  };
  if (raw === "healthy" || raw === "ok" || raw === "pass" || (raw === "standby_warning" && businessOnlyStandby)) {
    if (posture === "degraded" || slaWarn) {
      return { ok: false, tone: "lg-badge--warn", label: slaWarn ? tt("24h 可用率预警", "24h SLA warning") : tt("局部降级", "Degraded") };
    }
    if ((posture === "standby_warning" || toNonNegInt(selfCheck?.standby_degraded_count) > 0) && !businessOnlyStandby) {
      return { ok: false, tone: "lg-badge--warn", label: tt("冷备通道失活", "Standby inactive") };
    }
    if (
      posture &&
      posture !== "healthy" &&
      posture !== "ok" &&
      posture !== "pass" &&
      !(posture === "standby_warning" && businessOnlyStandby)
    ) {
      return { ok: false, tone: liquidBadgeTone(posture), label: labels[posture] || posture };
    }
    return { ok: true, tone: "lg-badge--ok", label: raw === "standby_warning" ? labels.healthy : labels[raw] };
  }
  if (!raw) return { ok: false, tone: "lg-badge--warn", label: tt("状态未知", "Unknown") };
  return { ok: false, tone: liquidBadgeTone(raw), label: labels[raw] || raw };
}

export function resolveOverallPosture({ attentionCount = 0, counts = {}, selfCheck = null, selfCheckState = "loading" } = {}) {
  const safeAttention = toNonNegInt(attentionCount), capBroken = toNonNegInt(counts?.capabilityBrokenCount);
  const totalCount = toNonNegInt(counts?.totalCount), suffix = counts?.anyCapped ? "+" : "";
  if (safeAttention > 0 || capBroken > 0) {
    const n = totalCount || safeAttention || capBroken;
    return { ok: false, tone: "lg-badge--err", text: tt(`${n}${suffix} 项异常与待办需介入`, `${n}${suffix} issues need action`) };
  }
  if (totalCount > 0) {
    return { ok: false, tone: "lg-badge--warn", text: tt(`${totalCount}${suffix} 项异常与待办需介入`, `${totalCount}${suffix} items need action`) };
  }
  const sc = resolveSelfCheckDisplay({ selfCheck, selfCheckState });
  if (!sc.ok) {
    if (sc.tone === "lg-badge--err") return { ok: false, tone: "lg-badge--err", text: tt(`自检异常（${sc.label}）`, `Alert (${sc.label})`) };
    return {
      ok: false,
      tone: sc.tone === "lg-badge--info" ? "lg-badge--info" : "lg-badge--warn",
      text: selfCheckState === "loading" ? tt("正在同步全局态势", "Syncing status…") : tt(`自检：${sc.label}`, sc.label),
    };
  }
  if (counts?.anyUnknown) return { ok: false, tone: "lg-badge--warn", text: tt("部分观测受限", "Partial visibility") };
  const recentChecks = Array.isArray(selfCheck?.apple_recent) ? selfCheck.apple_recent : [];
  const hasStandbyRecent = recentChecks.some((item) => {
    const name = String(item?.name || item?.capability || item?.key || "").trim();
    if (/^(?:store|icloud_plus)(?:_standby)?$/i.test(name)) return false;
    return item?.standby === true || /^standby(?:\b|_)/i.test(String(item?.status || "").trim());
  });
  if (hasStandbyRecent) {
    return { ok: true, tone: "lg-badge--info", text: tt("核心正常 · 冷备待命", "Core Healthy · Standby Idle") };
  }
  return { ok: true, tone: "lg-badge--ok", text: tt("全域运行平稳", "All Systems Healthy") };
}

export function resolveCockpitCounts({ attentionCount = 0, metrics = null, metricsOk = false, selfCheck = null, challengesRes = null, challengesOk = false, unattributedRes = null, unattributedOk = false, pageLimit = 8 } = {}) {
  const safeAttention = toNonNegInt(attentionCount);
  let challengesCount = 0, challengesCapped = false, challengesKnown = false;
  if (metricsOk && metrics?.challenges_pending && typeof metrics.challenges_pending === "object") {
    challengesCount = Object.values(metrics.challenges_pending).reduce((s, v) => s + toNonNegInt(v), 0);
    challengesKnown = true;
  } else if (challengesOk) {
    const itemsLen = Array.isArray(challengesRes?.items) ? challengesRes.items.length : 0;
    const explicitPending = toNonNegInt(challengesRes?.pendingCount);
    if (explicitPending > itemsLen) challengesCount = explicitPending;
    else if (itemsLen > pageLimit) { challengesCount = pageLimit; challengesCapped = true; }
    else challengesCount = explicitPending;
    challengesKnown = true;
  }
  let unattributedCount = 0, unattributedCapped = false, unattributedKnown = false;
  if (metricsOk && metrics?.unattributed_pending != null) {
    unattributedCount = toNonNegInt(metrics.unattributed_pending);
    unattributedKnown = true;
  } else if (unattributedOk) {
    const itemsLen = Array.isArray(unattributedRes) ? unattributedRes.length : 0;
    if (itemsLen > pageLimit) { unattributedCount = pageLimit; unattributedCapped = true; }
    else unattributedCount = itemsLen;
    unattributedKnown = true;
  }
  const heatTiles = metricsOk && metrics?.capabilities && typeof metrics.capabilities === "object"
    ? buildCapabilityHeatmap(metrics, selfCheck)
    : [];
  const coreBrokenTiles = heatTiles.filter((tile) => !tile.standby && toNonNegInt(tile.broken) > 0);
  const capabilityBrokenCount = coreBrokenTiles.reduce((s, tile) => s + toNonNegInt(tile.broken), 0);
  const effectiveAttention = safeAttention > 0 ? safeAttention : coreBrokenTiles.length;
  const totalCount = effectiveAttention + challengesCount + unattributedCount;
  const anyCapped = challengesCapped || unattributedCapped, anyUnknown = !challengesKnown || !unattributedKnown;
  return {
    capabilityBrokenCount,
    challengesCount, challengesCapped, challengesText: challengesCapped ? `${challengesCount}+` : String(challengesCount),
    unattributedCount, unattributedCapped, unattributedText: unattributedCapped ? `${unattributedCount}+` : String(unattributedCount),
    totalCount, anyCapped, anyUnknown,
    totalBadgeText: tt(`${totalCount}${anyCapped ? "+" : ""} 项待介入`, `${totalCount}${anyCapped ? "+" : ""} action items`),
    degradedNotice: anyUnknown ? tt("部分待办队列状态暂不可读（权限受限或网络波动），请前往对应页面核查。", "Some queue counts are temporarily unavailable. Check the target page directly.") : "",
  };
}

const isForbiddenReason = (r) => Number(r?.status || r?.statusCode || 0) === 403 || ["FORBIDDEN", "PERMISSION_DENIED"].includes(String(r?.code || "").toUpperCase());

export function resolveRiverSync({ logsSettled, auditSettled, prevRuntimeItems = [], prevAuditItems = [] } = {}) {
  const logsOk = logsSettled?.status === "fulfilled", auditOk = auditSettled?.status === "fulfilled";
  const runtimeItems = logsOk ? (logsSettled.value?.items || []) : prevRuntimeItems;
  const auditItems = auditOk ? (auditSettled.value?.items || []) : prevAuditItems;
  if (logsOk && auditOk) return { runtimeItems, auditItems, notice: "", degraded: false };
  if (!logsOk && !auditOk) {
    const bothForbidden = isForbiddenReason(logsSettled?.reason) && isForbiddenReason(auditSettled?.reason);
    const hasSnapshot = runtimeItems.length > 0 || auditItems.length > 0;
    return {
      runtimeItems, auditItems, degraded: true,
      notice: bothForbidden
        ? tt("当前操作员角色未开放运行日志与操作审计读取权限。", "Current role does not have log or audit read permissions.")
        : hasSnapshot
          ? tt("日志与审计接口暂时异常，当前保留最近一次成功快照。", "Logs temporarily unavailable; showing latest snapshot.")
          : tt("日志与审计接口暂时不可用（服务繁忙或网络波动），稍后自动重试。", "Logs temporarily unavailable; retrying shortly."),
    };
  }
  const failedLabel = !logsOk ? tt("运行日志", "Runtime logs") : tt("操作审计", "Audit logs");
  const failedReason = !logsOk ? logsSettled?.reason : auditSettled?.reason;
  return {
    runtimeItems, auditItems, degraded: true,
    notice: isForbiddenReason(failedReason)
      ? tt(`当前角色未开放${failedLabel}读取权限，仅展示另一路实时动态。`, `${failedLabel} permission not granted; showing remaining feed.`)
      : tt(`${failedLabel}刷新暂时受限，已保留最近快照并继续展示另一路动态。`, `${failedLabel} refresh limited; keeping latest snapshot.`),
  };
}

export function humanizeLogSource(log = {}) {
  if (log?.syncStage) return { badge: tt("邮件同步", "Mail Sync"), rawLocation: String(log.source || "") };
  if (log?.autoCreateStage) return { badge: tt("自动创建", "Auto Create"), rawLocation: String(log.source || "") };
  const raw = String(log?.source || "").trim();
  if (!raw) return { badge: tt("运行时", "Runtime"), rawLocation: "" };
  if (raw.includes("/") || raw.includes(".go") || raw.includes(":")) {
    const l = raw.toLowerCase();
    const badge = l.includes("httpserver")
      ? tt("接口网关", "API Gateway")
      : l.includes("sync") || l.includes("mail") || l.includes("imap")
        ? tt("收件同步", "Mail Sync")
        : l.includes("apple") || l.includes("hme") || l.includes("aps")
          ? tt("Apple 通道", "Apple Channel")
          : l.includes("pool")
            ? tt("邮箱池", "Pool")
            : l.includes("store")
              ? tt("存储引擎", "Storage")
              : tt("运行服务", "Service");
    return { badge, rawLocation: raw };
  }
  return { badge: raw.length > 10 ? `${raw.slice(0, 8)}…` : raw, rawLocation: "" };
}

export function buildCockpitEventFeed({ runtimeLogs = [], auditLogs = [], limit = 24 } = {}) {
  const events = [];
  for (const log of Array.isArray(runtimeLogs) ? runtimeLogs : []) {
    if (!log) continue;
    const level = String(log.level || "info").toLowerCase(), severity = level === "error" ? "err" : level === "warn" ? "warn" : "info";
    const ts = Date.parse(log.time || "") || 0, { badge: sourceBadge } = humanizeLogSource(log);
    const runtimeQuery = { tab: "runtime", ...(severity === "err" || severity === "warn" ? { level } : {}) };
    events.push({
      uid: `rt-${log.id ?? `${ts}-${log.message}`}`,
      kind: severity === "err" || severity === "warn" ? "alert" : "runtime",
      severity,
      badge: severity === "err" ? tt("错误", "Error") : severity === "warn" ? tt("预警", "Alert") : sourceBadge,
      title: String(log.message || tt("系统运行事件", "System event")),
      meta: [log.accountId ? tt(`账号 #${log.accountId}`, `Account #${log.accountId}`) : "", log.errorCode || ""].filter(Boolean).join(" · "),
      timestamp: log.time || null,
      sortTime: ts,
      to: log.accountId ? { name: "account-detail", params: { id: log.accountId } } : { name: "records", query: runtimeQuery },
    });
  }
  for (const audit of Array.isArray(auditLogs) ? auditLogs : []) {
    if (!audit) continue;
    const failed = ["failed", "denied"].includes(String(audit.result || "").toLowerCase()), ts = Date.parse(audit.createdAt || "") || 0;
    const acctResId = audit.resourceType === "account" && Number(audit.resourceId) > 0 ? Number(audit.resourceId) : 0;
    const auditTo = acctResId && failed
      ? { name: "account-detail", params: { id: acctResId } }
      : { name: "records", query: { tab: "audit", ...(audit.requestId ? { request_id: String(audit.requestId) } : {}), ...(audit.username ? { username: String(audit.username) } : {}) } };
    const actor = audit.username || tt("管理员", "admin");
    const targetRef = audit.resourceType ? `${audit.resourceType}${audit.resourceId ? `:${audit.resourceId}` : ""}` : "";
    events.push({
      uid: `au-${audit.id ?? `${ts}-${audit.action}`}`,
      kind: "audit",
      severity: failed ? "warn" : "ok",
      badge: tt("审计", "Audit"),
      actor,
      action: String(audit.action || ""),
      target: targetRef,
      result: String(audit.result || "success"),
      resource_type: String(audit.resourceType || ""),
      resource_id: audit.resourceId ?? null,
      title: audit.summary || tt(`${actor} 执行 ${audit.action || "系统操作"}`, `${actor} ${audit.action || "performed action"}`),
      meta: [audit.resourceType ? `${audit.resourceType}${audit.resourceId ? ` #${audit.resourceId}` : ""}` : "", audit.result || ""].filter(Boolean).join(" · "),
      timestamp: audit.createdAt || null,
      sortTime: ts,
      to: auditTo,
    });
  }
  return events.sort((a, b) => b.sortTime - a.sortTime).slice(0, Math.max(1, Math.trunc(limit)));
}
