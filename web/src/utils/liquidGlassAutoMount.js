// Global runtime auto-mounter for full-site Snell SDF Liquid Glass surfaces (one lens per DOM ancestor stack)
import { getPerformanceTier } from "../composables/usePerformanceTier.js";
import {
  DEFAULT_GLASS_INTENSITY, GLASS_INTENSITY_CHANGE_EVENT, SDF_LENS_MAX_ACTIVE_SLOTS, SDF_LENS_MAX_AREA_PX,
  getDefaultSdfLensRegistry, quantizeLensDimension, resolveArchetypePreset,
  readRootGlassIntensity, shouldEnableSdfDisplacement, syncRootSdfCapabilityClass,
} from "./liquidGlassSdfLens.js";
import {
  collectAutoLensCandidates, createFocalMutationFilter, createModalTransitionHandler, createViewportSurfaceCuller,
  hasOuterGlassAncestor, measureResizeBox, measureSurfaceBox,
  nodeHasAnyClass, resolveSurfaceRadius, writeSdfSurfaceAttributes,
} from "./liquidGlassViewportCuller.js";

export const AUTO_LENS_MIN_WIDTH_PX = 96;
export const AUTO_LENS_MIN_HEIGHT_PX = 30;
export const AUTO_LENS_SDF_MAX_AREA_PX = 650_000;
export const AUTO_LENS_MODAL_MAX_AREA_PX = 1_100_000;
export const AUTO_LENS_DRAWER_MAX_AREA_PX = 1_200_000;
export const AUTO_LENS_SDF_MAX_WIDTH_PX = 2560;
export const AUTO_LENS_SDF_MAX_HEIGHT_PX = 1600;
export const AUTO_LENS_SDF_MAX_COUNT = Math.min(6, SDF_LENS_MAX_ACTIVE_SLOTS);
export const AUTO_LENS_QUANTIZE_STEP_PX = 16;

export const AUTO_LENS_SELECTOR_GROUPS = Object.freeze([
  Object.freeze({
    group: "topbar", preset: "topbar", scale: 124, bezel: 16, specular: 0.56,
    maxSdfAreaPx: 380_000, maxSdfWidthPx: 2560, maxSdfHeightPx: 132,
    selector: ".admin-topbar",
  }),
  Object.freeze({
    group: "sidebar", preset: "sidebar", scale: 68, bezel: 18, specular: 0.52,
    maxSdfAreaPx: 520_000, maxSdfWidthPx: 420, maxSdfHeightPx: 1600,
    selector: ".admin-sidebar.lg-ios26-sidebar",
  }),
  Object.freeze({
    group: "modal", preset: "modal", scale: 70, bezel: 22, specular: 0.52,
    maxSdfAreaPx: AUTO_LENS_MODAL_MAX_AREA_PX, maxSdfWidthPx: 1600, maxSdfHeightPx: 1100,
    selector: ".el-dialog, .el-message-box, .cmdk-panel, .cmdk-dialog",
  }),
  Object.freeze({
    group: "drawer", preset: "drawer", scale: 68, bezel: 20, specular: 0.50,
    maxSdfAreaPx: AUTO_LENS_DRAWER_MAX_AREA_PX, maxSdfWidthPx: 1600, maxSdfHeightPx: 1440,
    selector: ".el-drawer",
  }),
  Object.freeze({
    group: "masthead", preset: "nav", scale: 70, bezel: 20, specular: 0.52,
    maxSdfAreaPx: 680_000, maxSdfWidthPx: 2560, maxSdfHeightPx: 420,
    selector: [
      ".cockpit-masthead", ".section-header.lg-section-header", ".pool-commercial-bar",
      ".security-header", ".account-detail-header", ".cockpit-priority",
      ".cockpit-shortcuts", ".cockpit-capability-drillbar", ".family-filter-bar", ".tasks-runtime-strip",
    ].join(", "),
  }),
  Object.freeze({
    group: "card", preset: "card", scale: 74, bezel: 22, specular: 0.54,
    maxSdfAreaPx: 540_000, maxSdfWidthPx: 1440, maxSdfHeightPx: 560,
    selector: [
      ".platter-card", ".lg-crystal-card", ".ops-card", ".family-summary-card",
      ".tasks-kpi-card", ".observability-view__kpi", ".security-policy-card", ".td-posture-card",
      ".challenges-tip-card", ".pacing-card", ".gov-card", ".intent-card",
      ".td-page__card", ".td-card", ".aps-cert-section", ".aps-devices-card", ".aps-approvals", ".pool-api",
    ].join(", "),
  }),
  Object.freeze({
    group: "panel", preset: "panel", scale: 72, bezel: 22, specular: 0.50,
    maxSdfAreaPx: AUTO_LENS_SDF_MAX_AREA_PX, maxSdfWidthPx: 2560, maxSdfHeightPx: 1600,
    selector: [
      ".form-panel", ".lg-crystal-panel", ".sla-panel", ".egress-panel",
      ".cutover-panel", ".apple-connection-panel", ".apple-family-panel:not(.apple-family-panel--flat)",
      ".icloud-plus-panel", ".auto-creation-panel", ".creation-job-panel",
      ".forwarding-panel", ".challenges-recent-panel",
    ].join(", "),
  }),
]);

export const ALL_FOCAL_LENS_SELECTOR = AUTO_LENS_SELECTOR_GROUPS.map((g) => g.selector).join(", ");
const ALL_FOCAL_CLASS_SET = Object.freeze(new Set(
  Array.from(ALL_FOCAL_LENS_SELECTOR.replace(/:not\([^)]*\)/g, "").matchAll(/\.([a-zA-Z0-9_-]+)/g), (m) => m[1]),
));
const SCROLL_NOISE_ANCESTOR_SELECTOR = "tbody, thead, tr, td, th, .el-table, .el-table__body-wrapper, .virtual-data-table, .virtual-table__viewport, .el-table-v2, .alias-rows-table, .alias-mobile-list, .inbox-list-pane, .pool-table-scroll, .cockpit-river, .cockpit-river__viewport, .cockpit-river__list, .rolling-digits, .lg-rolling-digits, .el-popper, .el-overlay-message, .alias-shared-popover";
const PREEMPT_GROUPS = new Set(["modal", "drawer", "topbar", "sidebar"]);
const SDF_FOCUS_GROUPS = new Set(["topbar", "sidebar", "modal", "drawer", "card"]);
const SDF_FOCUS_CARD_SELECTOR = ".platter-card, .tasks-kpi-card, .observability-view__kpi, .family-summary-card, [data-lg-focus]";

const GPU_GLASS_ONLY_CLASSES = Object.freeze([
  "data-panel", "tasks-panel", "inbox-global-panel", "inbox-detail-pane",
  "sync-log-table-panel", "rbac-table-panel", "loading-panel",
  "lg-control-bar", "list-sticky-toolbar", "alias-selection-toolbar", "inbox-search-row",
  "td-page__toolbar", "system-ops-view__toolbar", "detail-workspace-bar", "account-health-bar",
  "list-pagination", "list-sort-bar", "matrix-tile", "telemetry-pill", "river-item",
  "mobile-record", "challenges-empty-compact", "el-table", "virtual-data-table",
  "el-table-v2", "alias-rows-table", "alias-mobile-list", "pool-table-scroll", "inbox-list-pane",
]);
const GPU_GLASS_SELF_SELECTOR = `table, ${GPU_GLASS_ONLY_CLASSES.map((c) => `.${c}`).join(", ")}`;
const FOCAL_MODAL_EXEMPT_CLASSES = Object.freeze(["el-dialog", "el-drawer", "el-message-box", "cmdk-panel", "cmdk-dialog"]);
const FOCAL_MODAL_EXEMPT_SELECTOR = FOCAL_MODAL_EXEMPT_CLASSES.map((c) => `.${c}`).join(", ");
const OUTER_GLASS_CONTAINER_CLASSES = Object.freeze([
  "lg-crystal-panel", "lg-crystal-card", "lg-crystal-bar", "data-panel", "form-panel",
  "tasks-panel", "apple-connection-panel", "icloud-plus-panel", "security-policy-card", "sla-panel", "ops-card",
]);

function isGpuGlassSelfOnly(el) {
  if (!el) return false;
  if (typeof el.matches === "function") {
    try { if (el.matches(GPU_GLASS_SELF_SELECTOR)) return true; } catch { /* fallback below */ }
  }
  return String(el.tagName || "").toUpperCase() === "TABLE" || nodeHasAnyClass(el, GPU_GLASS_ONLY_CLASSES);
}

export function isGpuGlassOnlySurface(el) {
  if (!el) return false;
  if (typeof el.matches === "function") {
    try { if (el.matches(FOCAL_MODAL_EXEMPT_SELECTOR)) return false; } catch { /* fallback below */ }
  }
  return !nodeHasAnyClass(el, FOCAL_MODAL_EXEMPT_CLASSES) && isGpuGlassSelfOnly(el);
}

export function evaluateLiveSdfSurfaceBudget({
  el, tier, width, height,
  maxAreaPx = AUTO_LENS_SDF_MAX_AREA_PX,
  maxWidthPx = AUTO_LENS_SDF_MAX_WIDTH_PX,
  maxHeightPx = AUTO_LENS_SDF_MAX_HEIGHT_PX,
} = {}) {
  const w = Number(width) || 0;
  const h = Number(height) || 0;
  if ((tier !== "high" && tier !== "balanced") || w <= 0 || h <= 0) return "disabled";
  const cappedArea = Math.min(maxAreaPx, SDF_LENS_MAX_AREA_PX);
  if (
    w > maxWidthPx || h > maxHeightPx || isGpuGlassOnlySurface(el)
    || !shouldEnableSdfDisplacement({ tier, width: w, height: h, maxAreaPx: cappedArea })
  ) {
    return "gpu-glass";
  }
  return "chromium-sdf";
}

export function installGlobalLiquidGlassAutoLens(options = {}) {
  const targetDoc = options.doc || (typeof document !== "undefined" ? document : null);
  const targetWin = options.win || targetDoc?.defaultView || (typeof window !== "undefined" ? window : null);
  if (!targetDoc || !targetDoc.body) {
    return { syncNow: () => 0, destroy: () => {}, activeCount: () => 0, observedCount: () => 0 };
  }
  const activeRegistry = options.registry || getDefaultSdfLensRegistry();
  const managed = new Map();
  const observed = new Set();
  const observedMeta = new Map();
  const pendingResizeTargets = new Map();
  let frameHandle = 0;
  let resizeFrameHandle = 0;
  let lastSyncActive = false;
  let destroyed = false;
  const allowsSdf = () => (readRootGlassIntensity(targetDoc) || DEFAULT_GLASS_INTENSITY) === "clear";
  const currentTier = () => options.performanceTier || getPerformanceTier();
  const mediaQueries = ["(prefers-reduced-transparency: reduce)", "(prefers-contrast: more)"]
    .map((query) => targetWin?.matchMedia?.(query)).filter(Boolean);

  const ResizeCtor = options.ResizeObserverImpl || (typeof ResizeObserver === "function" ? ResizeObserver : null);
  const MutationCtor = options.MutationObserverImpl || (typeof MutationObserver === "function" ? MutationObserver : null);

  function cancelPendingReady(state) {
    if (!state) return;
    if (typeof state.cancelPendingReady === "function") {
      try { state.cancelPendingReady(); } catch { /* ignore */ }
      state.cancelPendingReady = null;
    }
    if (state.pendingKey) {
      activeRegistry.release(state.pendingKey);
      state.pendingKey = "";
    }
  }

  function getOrCreateState(el, cfg) {
    let state = managed.get(el);
    if (!state) {
      state = {
        key: "", pendingKey: "", cancelPendingReady: null, mountSeq: 0,
        group: cfg.group, cfg, mode: "", qW: 0, qH: 0,
        radius: resolveArchetypePreset(cfg.preset).radius,
      };
      managed.set(el, state);
    } else {
      state.group = cfg.group;
      state.cfg = cfg;
    }
    return state;
  }

  function hibernateOffscreenElement(el, cfg = null) {
    const state = managed.get(el) || (cfg ? getOrCreateState(el, cfg) : null);
    if (state?.mode === "offscreen" && el.getAttribute?.("data-lg-offscreen") === "1") return;
    if (state) {
      state.mountSeq = (state.mountSeq || 0) + 1;
      cancelPendingReady(state);
      if (state.key) { activeRegistry.release(state.key); state.key = ""; }
      state.mode = "offscreen";
    }
    activeRegistry.releaseSlot?.(el);
    el.removeAttribute?.("data-lg-lens-filter");
    el.removeAttribute?.("data-lg-lens-scale");
    el.style?.removeProperty?.("--lg-sdf-filter");
    if (el.getAttribute?.("data-lg-offscreen") !== "1") el.setAttribute?.("data-lg-offscreen", "1");
  }

  const viewportCuller = options.viewportCulling === false
    ? { isSupported: false, observe() {}, unobserve() {}, prune() {}, isOffscreen: () => false, destroy() {} }
    : createViewportSurfaceCuller({
      win: targetWin,
      IntersectionObserverImpl: options.IntersectionObserverImpl,
      onVisibilityChange(changedEls) {
        if (!lastSyncActive || !Array.isArray(changedEls) || changedEls.length === 0) return;
        for (let i = 0; i < changedEls.length; i += 1) {
          const el = changedEls[i];
          if (!el || el.__lgSdfLensState) continue;
          if (viewportCuller.isOffscreen(el)) {
            hibernateOffscreenElement(el);
          } else {
            const meta = observedMeta.get(el);
            if (meta) { meta.qW = 0; meta.qH = 0; }
          }
        }
        scheduleSync(true);
      },
    });

  function isElementConnected(el) {
    if (!el) return false;
    return el.isConnected !== undefined ? Boolean(el.isConnected) : targetDoc.body.contains?.(el) !== false;
  }

  function releaseAutoElement(el, state, unobserve = false) {
    if (state) {
      state.mountSeq = (state.mountSeq || 0) + 1;
      cancelPendingReady(state);
      if (state.key) { activeRegistry.release(state.key); state.key = ""; }
    }
    activeRegistry.releaseSlot?.(el);
    el.removeAttribute?.("data-lg-sdf-ready");
    el.removeAttribute?.("data-lg-lens-auto");
    el.removeAttribute?.("data-lg-lens-filter");
    el.removeAttribute?.("data-lg-lens-scale");
    el.removeAttribute?.("data-lg-lens-dormant");
    el.removeAttribute?.("data-lg-offscreen");
    if (!el.__lgSdfLensState) {
      el.removeAttribute?.("data-lg-lens-mode");
      el.style?.removeProperty?.("--lg-sdf-filter");
    }
    managed.delete(el);
    if (unobserve && observed.has(el)) {
      resizeObserver?.unobserve?.(el);
      viewportCuller.unobserve(el);
      observed.delete(el);
      observedMeta.delete(el);
      pendingResizeTargets.delete(el);
    }
  }

  function pruneObserved(keepSet) {
    for (const el of [...observed]) {
      if (!keepSet.has(el) || !isElementConnected(el) || el.__lgSdfLensState) {
        resizeObserver?.unobserve?.(el);
        viewportCuller.unobserve(el);
        observed.delete(el);
        observedMeta.delete(el);
        pendingResizeTargets.delete(el);
      }
    }
    viewportCuller.prune(keepSet);
  }

  function clearAllManaged(unobserve = false) {
    for (const [el, state] of [...managed.entries()]) releaseAutoElement(el, state, unobserve);
    if (unobserve) pruneObserved(new Set());
  }

  function applyGpuGlassToElement(el, cfg, { qW = 0, qH = 0, radius } = {}) {
    const state = getOrCreateState(el, cfg);
    state.mountSeq += 1;
    cancelPendingReady(state);
    if (state.key) { activeRegistry.release(state.key); state.key = ""; }
    activeRegistry.releaseSlot?.(el);
    const alreadyGpuGlass = state.mode === "gpu-glass"
      && el.getAttribute?.("data-lg-lens-mode") === "gpu-glass"
      && el.getAttribute?.("data-lg-lens-auto") === cfg.group
      && !el.hasAttribute?.("data-lg-offscreen");
    state.mode = "gpu-glass";
    state.qW = qW;
    state.qH = qH;
    if (Number.isFinite(radius)) state.radius = radius;
    if (!alreadyGpuGlass) {
      el.removeAttribute?.("data-lg-sdf-ready");
      el.removeAttribute?.("data-lg-offscreen");
      el.setAttribute?.("data-lg-lens-auto", cfg.group);
      el.setAttribute?.("data-lg-lens-mode", "gpu-glass");
      el.removeAttribute?.("data-lg-lens-filter");
      el.removeAttribute?.("data-lg-lens-scale");
      el.style?.removeProperty?.("--lg-sdf-filter");
    }
  }

  function applySdfToElement(el, cfg, { qW, qH, radius }) {
    const state = getOrCreateState(el, cfg);
    state.radius = radius;
    if (el.hasAttribute?.("data-lg-offscreen")) el.removeAttribute?.("data-lg-offscreen");
    const nextEntry = activeRegistry.acquire({
      preset: cfg.preset, width: qW, height: qH, scale: cfg.scale, bezel: cfg.bezel,
      radius, specular: cfg.specular, morph: el.getAttribute?.("data-lg-morph-chroma") === "active",
    });

    const domStillBound = el.getAttribute?.("data-lg-lens-mode") === "chromium-sdf"
      && el.getAttribute?.("data-lg-lens-filter") === nextEntry.filterId
      && Boolean(el.style?.getPropertyValue?.("--lg-sdf-filter"));

    if (state.key && state.key === nextEntry.key && state.mode === "chromium-sdf") {
      state.qW = qW; state.qH = qH;
      activeRegistry.release(nextEntry.key);
      if (state.pendingKey) { state.mountSeq += 1; cancelPendingReady(state); }
      if (!domStillBound) writeSdfSurfaceAttributes(el, cfg.group, nextEntry);
      return;
    }

    if (state.pendingKey && state.pendingKey === nextEntry.key && nextEntry.ready === false) {
      activeRegistry.release(nextEntry.key);
      return;
    }

    state.mountSeq += 1;
    const seq = state.mountSeq;
    cancelPendingReady(state);

    if (nextEntry.ready !== false || typeof activeRegistry.whenReady !== "function") {
      const prevKey = state.key;
      state.qW = qW; state.qH = qH; state.key = nextEntry.key; state.mode = "chromium-sdf";
      writeSdfSurfaceAttributes(el, cfg.group, nextEntry);
      if (prevKey && prevKey !== nextEntry.key) activeRegistry.release(prevKey);
      return;
    }

    // Double-buffered async swap: keep previous SDF filter live (or gpu-glass on first mount) until texture decode completes.
    state.pendingKey = nextEntry.key;
    if (!state.key) {
      state.mode = "gpu-glass";
      if (el.getAttribute?.("data-lg-lens-auto") !== cfg.group) el.setAttribute?.("data-lg-lens-auto", cfg.group);
      if (el.getAttribute?.("data-lg-lens-mode") !== "gpu-glass") el.setAttribute?.("data-lg-lens-mode", "gpu-glass");
    }

    let committedSync = false;
    const cancelFn = activeRegistry.whenReady(nextEntry, (readyEntry) => {
      if (state.mountSeq !== seq || state.pendingKey !== nextEntry.key || managed.get(el) !== state) return;
      if (!isElementConnected(el) || viewportCuller.isOffscreen(el) || !allowsSdf()) {
        state.pendingKey = ""; state.cancelPendingReady = null; activeRegistry.release(nextEntry.key);
        if (!state.key) activeRegistry.releaseSlot?.(el);
        return;
      }
      committedSync = true;
      const prevKey = state.key;
      state.pendingKey = ""; state.cancelPendingReady = null;
      state.qW = qW; state.qH = qH; state.key = nextEntry.key; state.mode = "chromium-sdf";
      writeSdfSurfaceAttributes(el, cfg.group, readyEntry || nextEntry);
      if (prevKey && prevKey !== nextEntry.key) activeRegistry.release(prevKey);
    }, () => {
      if (state.mountSeq !== seq || state.pendingKey !== nextEntry.key) return;
      state.pendingKey = ""; state.cancelPendingReady = null;
      const m = observedMeta.get(el);
      if (m) { m.qW = state.qW || 0; m.qH = state.qH || 0; }
      activeRegistry.release(nextEntry.key);
      if (!state.key) activeRegistry.releaseSlot?.(el);
    });
    if (!committedSync && state.mountSeq === seq && state.pendingKey === nextEntry.key) {
      state.cancelPendingReady = typeof cancelFn === "function" ? cancelFn : null;
    }
  }

  function claimSdfSlot(el, cfg, limits, fallbackOk = true) {
    return typeof activeRegistry.claimSlot === "function"
      ? activeRegistry.claimSlot(el, limits.maxSdfCount, { preemptAuto: PREEMPT_GROUPS.has(cfg.group) })
      : fallbackOk;
  }

  function quantizeEligibleBox(box) {
    const eligibleSize = box.width >= AUTO_LENS_MIN_WIDTH_PX && box.height >= AUTO_LENS_MIN_HEIGHT_PX;
    return {
      eligibleSize,
      qW: eligibleSize ? quantizeLensDimension(box.width, AUTO_LENS_QUANTIZE_STEP_PX, 16, 16384) : 0,
      qH: eligibleSize ? quantizeLensDimension(box.height, AUTO_LENS_QUANTIZE_STEP_PX, 16, 16384) : 0,
    };
  }

  function resolveBudgetLimits() {
    const numOr = (val, fallback) => (Number.isFinite(Number(val)) ? Math.max(0, Number(val)) : fallback);
    const count = Math.floor(numOr(options.maxSdfCount, AUTO_LENS_SDF_MAX_COUNT));
    return {
      maxSdfCount: Math.min(count, SDF_LENS_MAX_ACTIVE_SLOTS),
      maxSdfWidthPx: numOr(options.maxSdfWidthPx, AUTO_LENS_SDF_MAX_WIDTH_PX),
      maxSdfHeightPx: numOr(options.maxSdfHeightPx, AUTO_LENS_SDF_MAX_HEIGHT_PX),
    };
  }

  function isElementEligibleSdf(el, cfg, box, tier, limits) {
    if (!allowsSdf()) return false;
    if (!SDF_FOCUS_GROUPS.has(cfg.group)) return false;
    if (el && cfg.group === "card" && !el.matches?.(SDF_FOCUS_CARD_SELECTOR)) return false;
    if (cfg.group !== "modal" && cfg.group !== "drawer" && el?.querySelector?.("table, .el-table, .el-table-v2, .virtual-data-table, .virtual-table__viewport, .cockpit-river, .pool-table-scroll, .inbox-list-pane, .alias-mobile-list")) return false;
    return evaluateLiveSdfSurfaceBudget({
      el, tier, width: box.width, height: box.height,
      maxAreaPx: Math.min(cfg.maxSdfAreaPx || AUTO_LENS_SDF_MAX_AREA_PX, SDF_LENS_MAX_AREA_PX),
      maxWidthPx: Number.isFinite(Number(options.maxSdfWidthPx)) ? limits.maxSdfWidthPx : (cfg.maxSdfWidthPx || limits.maxSdfWidthPx),
      maxHeightPx: Number.isFinite(Number(options.maxSdfHeightPx)) ? limits.maxSdfHeightPx : (cfg.maxSdfHeightPx || limits.maxSdfHeightPx),
    }) === "chromium-sdf";
  }

  function isActiveGlassTier(tier) {
    return tier === "high" || tier === "balanced";
  }

  function observeSurface(el, initialRect) {
    if (observed.has(el)) return;
    observed.add(el);
    resizeObserver?.observe?.(el);
    viewportCuller.observe(el, initialRect);
  }

  function syncNow() {
    if (destroyed) return 0;
    if (resizeFrameHandle && targetWin?.cancelAnimationFrame) {
      targetWin.cancelAnimationFrame(resizeFrameHandle);
      resizeFrameHandle = 0;
    }
    if (pendingResizeTargets.size > 0) {
      for (const [el, box] of pendingResizeTargets.entries()) {
        const meta = observedMeta.get(el);
        if (!meta || meta.skip) continue;
        if (!isElementConnected(el) || !box || box.width <= 0 || box.height <= 0) {
          observedMeta.set(el, { ...meta, box: box || { width: 0, height: 0 }, qW: 0, qH: 0, eligibleSize: false });
          continue;
        }
        const { eligibleSize, qW, qH } = quantizeEligibleBox(box);
        const radius = meta.radius > 0
          ? meta.radius
          : resolveSurfaceRadius(el, targetWin, resolveArchetypePreset(meta.cfg.preset).radius);
        observedMeta.set(el, { ...meta, box, qW, qH, eligibleSize, radius });
      }
      pendingResizeTargets.clear();
    }
    const tier = currentTier();
    const capability = { ...options.capabilityEnv, tier };
    const intensity = readRootGlassIntensity(targetDoc) || DEFAULT_GLASS_INTENSITY;
    capability.intensity = intensity;
    if (mediaQueries.length && capability.prefersReducedTransparency === undefined) {
      capability.prefersReducedTransparency = mediaQueries.some((query) => query.matches);
    }
    const enabled = syncRootSdfCapabilityClass(targetDoc, capability);
    lastRootOpticalKey = readRootOpticalKey();
    if (!enabled || !isActiveGlassTier(tier)) {
      setSurfaceTracking(false);
      clearAllManaged(true);
      return 0;
    }
    setSurfaceTracking(true);

    // Phase 1 (Pure Read): single-pass DOM collection + cached geometry reuse, zero DOM writes.
    const candidateMap = collectAutoLensCandidates(
      targetDoc.body, AUTO_LENS_SELECTOR_GROUPS, ALL_FOCAL_LENS_SELECTOR, isElementConnected,
    );
    const candidateSet = new Set(candidateMap.keys());
    const limits = resolveBudgetLimits();
    const measured = [];
    const newObserveList = [];

    for (const [el, cfg] of candidateMap.entries()) {
      const wasObserved = observed.has(el);
      const initialRect = !wasObserved && viewportCuller.isSupported ? el.getBoundingClientRect?.() : undefined;
      if (!wasObserved) newObserveList.push({ el, initialRect });
      if (hasOuterGlassAncestor(el, candidateSet, targetDoc.body, OUTER_GLASS_CONTAINER_CLASSES)) {
        observedMeta.set(el, { cfg, skip: true, box: null, qW: 0, qH: 0, eligibleSize: false, radius: 0 });
        measured.push({ el, cfg, skip: true, offscreen: false });
        continue;
      }
      if (wasObserved && viewportCuller.isOffscreen(el)) {
        measured.push({ el, cfg, skip: false, offscreen: true });
        continue;
      }
      const existingMeta = observedMeta.get(el);
      if (wasObserved && existingMeta && existingMeta.skip === false && existingMeta.qW > 0 && existingMeta.qH > 0 && existingMeta.box) {
        measured.push({
          el, cfg, skip: false, offscreen: false,
          box: existingMeta.box, qW: existingMeta.qW, qH: existingMeta.qH,
          radius: existingMeta.radius, eligibleSize: true,
        });
        continue;
      }
      const box = measureSurfaceBox(el, initialRect);
      const { eligibleSize, qW, qH } = quantizeEligibleBox(box);
      const radius = eligibleSize
        ? (existingMeta?.radius > 0 ? existingMeta.radius : resolveSurfaceRadius(el, targetWin, resolveArchetypePreset(cfg.preset).radius))
        : 0;
      observedMeta.set(el, { cfg, skip: false, box, qW, qH, eligibleSize, radius });
      measured.push({ el, cfg, skip: false, offscreen: false, box, qW, qH, radius, eligibleSize });
    }

    // Phase 2 (Pure Write): prune disconnected nodes, attach observers, hibernate offscreen, commit SDF / gpu-glass.
    pruneObserved(candidateSet);
    for (const [el, state] of [...managed.entries()]) {
      const connected = isElementConnected(el);
      if (!connected || !candidateSet.has(el) || el.__lgSdfLensState) releaseAutoElement(el, state, !connected);
    }
    for (const { el, initialRect } of newObserveList) observeSurface(el, initialRect);

    // Release excess slots before reclaiming in group order, including pending textures.
    let remaining = limits.maxSdfCount;
    for (let i = 0; i < measured.length; i += 1) {
      const item = measured[i];
      if (!item.skip && viewportCuller.isOffscreen(item.el)) item.offscreen = true;
      item.eligibleSdf = remaining > 0 && !item.skip && !item.offscreen && item.eligibleSize && isElementEligibleSdf(item.el, item.cfg, item.box, tier, limits);
      if (item.eligibleSdf) remaining -= 1;
      const prev = managed.get(item.el);
      if (!item.eligibleSdf && (prev?.mode === "chromium-sdf" || prev?.pendingKey)) activeRegistry.releaseSlot?.(item.el);
    }

    for (let i = 0; i < measured.length; i += 1) {
      const { el, cfg, skip, offscreen, qW, qH, radius, eligibleSize, eligibleSdf } = measured[i];
      if (skip) { if (managed.has(el)) releaseAutoElement(el, managed.get(el), false); continue; }
      if (offscreen) { hibernateOffscreenElement(el, cfg); continue; }
      if (!eligibleSize) { if (managed.has(el)) releaseAutoElement(el, managed.get(el), false); continue; }
      if (!eligibleSdf || !claimSdfSlot(el, cfg, limits)) {
        applyGpuGlassToElement(el, cfg, { qW, qH, radius });
        continue;
      }
      applySdfToElement(el, cfg, { qW, qH, radius });
    }
    return managed.size;
  }

  function planResizedElement(el, rawBox, tier, limits) {
    if (!el) return null;
    const connected = isElementConnected(el);
    if (!connected || el.__lgSdfLensState) {
      return { el, action: "release", unobserve: !connected };
    }
    const meta = observedMeta.get(el);
    const existing = managed.get(el);
    let cfg = existing?.cfg || meta?.cfg;
    let box = rawBox;
    let needsObserve = false;
    let initialRect;
    if (!box) {
      // Modal animation can precede discovery. Reuse layout size during CSS transforms.
      if (!cfg && nodeHasAnyClass(el, FOCAL_MODAL_EXEMPT_CLASSES)) {
        if (hasOuterGlassAncestor(el, observed, targetDoc.body, OUTER_GLASS_CONTAINER_CLASSES)) return null;
        const group = el.classList.contains("el-drawer") ? "drawer" : "modal";
        cfg = AUTO_LENS_SELECTOR_GROUPS.find((entry) => entry.group === group);
        initialRect = el.getBoundingClientRect?.();
        box = measureSurfaceBox(el, initialRect);
        needsObserve = !observed.has(el);
      }
      box ??= meta?.eligibleSize ? meta.box : measureSurfaceBox(el);
    }
    if (!cfg || meta?.skip) return null;

    const offscreen = viewportCuller.isOffscreen(el);
    if (offscreen || box.width <= 0 || box.height <= 0) {
      return {
        el,
        action: offscreen ? "hibernate" : "release_if_managed",
        cfg,
        existing,
        box,
        radius: existing?.radius || meta?.radius || 0,
        needsObserve,
        initialRect,
      };
    }

    const { eligibleSize, qW, qH } = quantizeEligibleBox(box);
    const radius = existing?.radius || meta?.radius || resolveArchetypePreset(cfg.preset).radius;
    if (!eligibleSize) {
      return {
        el,
        action: "release_ineligible",
        cfg,
        existing,
        box,
        qW,
        qH,
        radius,
        needsObserve,
        initialRect,
      };
    }

    const eligibleSdf = isElementEligibleSdf(el, cfg, box, tier, limits);
    return {
      el,
      action: "apply",
      cfg,
      existing,
      box,
      qW,
      qH,
      radius,
      eligibleSdf,
      needsObserve,
      initialRect,
    };
  }

  function commitResizedPlan(plan, limits) {
    const { el, action, cfg, existing, box, qW, qH, radius, eligibleSdf, needsObserve, initialRect } = plan;
    if (needsObserve) observeSurface(el, initialRect);
    if (action === "release") {
      if (managed.has(el)) releaseAutoElement(el, managed.get(el), plan.unobserve);
      else if (plan.unobserve) {
        resizeObserver?.unobserve?.(el);
        viewportCuller.unobserve(el);
        observed.delete(el);
        observedMeta.delete(el);
      }
      return;
    }
    const isOffscreen = action === "hibernate" || (needsObserve && viewportCuller.isOffscreen(el));
    if (isOffscreen) {
      observedMeta.set(el, { cfg, skip: false, box, qW: 0, qH: 0, eligibleSize: false, radius });
      hibernateOffscreenElement(el, cfg);
      return;
    }
    if (action === "release_if_managed") {
      observedMeta.set(el, { cfg, skip: false, box, qW: 0, qH: 0, eligibleSize: false, radius });
      if (existing) releaseAutoElement(el, existing, false);
      return;
    }
    if (action === "release_ineligible") {
      observedMeta.set(el, { cfg, skip: false, box, qW, qH, eligibleSize: false, radius });
      if (existing) releaseAutoElement(el, existing, false);
      return;
    }
    observedMeta.set(el, { cfg, skip: false, box, qW, qH, eligibleSize: true, radius });
    const fallbackOk = existing?.mode === "chromium-sdf" || Boolean(existing?.pendingKey) || managed.size < limits.maxSdfCount;
    if (!eligibleSdf || !claimSdfSlot(el, cfg, limits, fallbackOk)) applyGpuGlassToElement(el, cfg, { qW, qH, radius });
    else applySdfToElement(el, cfg, { qW, qH, radius });
  }

  function flushPendingResizes() {
    resizeFrameHandle = 0;
    if (pendingResizeTargets.size === 0) return;
    const batch = [...pendingResizeTargets.entries()];
    pendingResizeTargets.clear();
    if (!lastSyncActive) return;
    const tier = currentTier();
    if (!isActiveGlassTier(tier)) { setSurfaceTracking(false); clearAllManaged(true); return; }
    const limits = resolveBudgetLimits();
    // Phase 1 (Pure Read): batch all geometry/layout measurements before any DOM mutation.
    const plans = [];
    for (let i = 0; i < batch.length; i += 1) {
      const plan = planResizedElement(batch[i][0], batch[i][1], tier, limits);
      if (plan) plans.push(plan);
    }
    // Phase 2 (Pure Write): commit observers, attributes, and SDF filter styles in one pass.
    for (let i = 0; i < plans.length; i += 1) {
      commitResizedPlan(plans[i], limits);
    }
  }

  const getRaf = () => (
    targetWin && typeof targetWin.requestAnimationFrame === "function"
      ? targetWin.requestAnimationFrame.bind(targetWin)
      : (fn) => { fn(); return 0; }
  );

  function scheduleResizeFlush() {
    if (resizeFrameHandle) return;
    resizeFrameHandle = options.scheduler
      ? options.scheduler(() => flushPendingResizes())
      : getRaf()(() => flushPendingResizes());
  }

  function handleResizeEntries(entries) {
    if (!lastSyncActive || !Array.isArray(entries) || entries.length === 0) return;
    let hasDirty = false;
    for (let i = 0; i < entries.length; i += 1) {
      const entry = entries[i];
      const el = entry?.target;
      if (!el || el.__lgSdfLensState) continue;
      if (!isElementConnected(el)) { pendingResizeTargets.set(el, { width: 0, height: 0 }); hasDirty = true; continue; }
      const meta = observedMeta.get(el);
      const state = managed.get(el);
      if (meta?.skip) continue;
      const box = measureResizeBox(el, entry);
      const { eligibleSize: nextEligible, qW: nextQW, qH: nextQH } = quantizeEligibleBox(box);
      const prevQW = state?.qW ?? meta?.qW ?? 0;
      const prevQH = state?.qH ?? meta?.qH ?? 0;
      const prevEligible = meta ? Boolean(meta.eligibleSize) : Boolean(state);
      if (nextEligible === prevEligible && nextQW === prevQW && nextQH === prevQH && !pendingResizeTargets.has(el)) {
        if (!nextEligible || !meta?.box) continue;
        const tier = currentTier();
        const limits = resolveBudgetLimits();
        if (isElementEligibleSdf(null, meta.cfg, box, tier, limits) === isElementEligibleSdf(null, meta.cfg, meta.box, tier, limits)) continue;
      }
      pendingResizeTargets.set(el, box);
      hasDirty = true;
    }
    if (hasDirty) scheduleResizeFlush();
  }

  let throttleTimer = 0;
  function queueSyncFrame() {
    throttleTimer = 0;
    const schedule = options.scheduler || getRaf();
    frameHandle = schedule(() => { frameHandle = 0; syncNow(); });
  }

  function scheduleSync(urgent = false) {
    if (destroyed || frameHandle || (throttleTimer && !urgent)) return;
    if (throttleTimer) targetWin.clearTimeout(throttleTimer);
    if (!urgent && !options.scheduler && targetWin?.setTimeout) {
      throttleTimer = targetWin.setTimeout(queueSyncFrame, 60);
    } else queueSyncFrame();
  }

  const hasRelevantFocalMutation = createFocalMutationFilter({
    allFocalSelector: ALL_FOCAL_LENS_SELECTOR,
    allFocalClassSet: ALL_FOCAL_CLASS_SET,
    scrollNoiseSelector: SCROLL_NOISE_ANCESTOR_SELECTOR,
    isManaged: (node) => managed.has(node),
  });
  const TRIVIAL_TAG_RE = /^(?:TR|TH|TD|TBODY|THEAD|TFOOT|SPAN|I|B|EM|STRONG|SMALL|SVG|PATH|USE|BR|HR|IMG|INPUT|LABEL|A|P|CODE|TIME)$/i;
  const MUTATION_NOISE_SELECTOR = `${SCROLL_NOISE_ANCESTOR_SELECTOR}, .el-tooltip, [role='tooltip']`;
  const isModalNode = (node) => Boolean(node?.nodeType === 1 && nodeHasAnyClass(node, FOCAL_MODAL_EXEMPT_CLASSES));

  function hasStructuralGlassMutation(mutations) {
    if (!Array.isArray(mutations) || mutations.length === 0) return false;
    const isScrolling = Boolean(targetDoc.documentElement?.classList?.contains?.("lg-scrolling"));
    const candidates = [];
    for (let i = 0; i < mutations.length; i += 1) {
      const mutation = mutations[i];
      if (mutation?.type !== "childList") continue;
      const added = mutation.addedNodes;
      const removed = mutation.removedNodes;
      if ((!added || added.length === 0) && (!removed || removed.length === 0)) continue;
      const target = mutation.target;
      if (target && typeof target.closest === "function") {
        try {
          if (target.closest(MUTATION_NOISE_SELECTOR)) continue;
        } catch { /* ignore malformed test DOM nodes */ }
      }
      let hasElementCandidate = false;
      for (const list of [added, removed]) {
        if (!list) continue;
        for (let j = 0; j < list.length; j += 1) {
          const node = list[j];
          if (!node || node.nodeType !== 1) continue;
          if (managed.has(node) || node.__lgSdfLensState) {
            if (!isScrolling || isModalNode(node)) return true;
            continue;
          }
          if (TRIVIAL_TAG_RE.test(node.tagName)) continue;
          if (isScrolling) {
            if (isModalNode(node)) return true;
            continue;
          }
          const cls = typeof node.className === "string" ? node.className : "";
          if (cls && (cls.includes("el-tooltip") || cls.includes("el-popper") || cls.includes("river-item") || cls.includes("mobile-record"))) continue;
          hasElementCandidate = true;
        }
      }
      if (hasElementCandidate) candidates.push(mutation);
    }
    if (candidates.length === 0) return false;
    return hasRelevantFocalMutation(candidates);
  }

  const resizeObserver = ResizeCtor ? new ResizeCtor((entries) => handleResizeEntries(entries)) : null;
  const mutationObserver = MutationCtor
    ? new MutationCtor((mutations) => {
      if (frameHandle || throttleTimer) return;
      if (hasStructuralGlassMutation(mutations)) scheduleSync();
    })
    : null;

  const opticalAttrs = ["data-lg-quality", "data-theme", "data-lg-intensity", "data-lg-edge-optics", "data-lg-chroma-mode", "data-lg-reduced-transparency"];
  const readRootOpticalKey = () => {
    const root = targetDoc.documentElement;
    if (!root) return "";
    const isDark = root.classList?.contains?.("dark") ? "1" : "0";
    return [isDark, ...opticalAttrs.map((name) => root.getAttribute?.(name))].join("|");
  };
  let lastRootOpticalKey = readRootOpticalKey();
  const rootObserver = MutationCtor && targetDoc.documentElement
    ? new MutationCtor(() => {
      const nextKey = readRootOpticalKey();
      if (nextKey === lastRootOpticalKey) return;
      lastRootOpticalKey = nextKey;
      scheduleSync(true);
    })
    : null;
  rootObserver?.observe?.(targetDoc.documentElement, {
    attributes: true,
    attributeFilter: ["class", ...opticalAttrs],
  });

  const onStateChange = () => scheduleSync();
  const onIntensityChange = () => syncNow();
  const onTierChange = (event) => {
    if (!event?.detail?.intensity || event.detail.tier) scheduleSync(true);
  };
  const onSlotPreempted = (ev) => {
    const preemptedEl = ev?.detail?.element;
    if (preemptedEl && managed.has(preemptedEl)) {
      const prev = managed.get(preemptedEl);
      prev.mountSeq = (prev.mountSeq || 0) + 1;
      cancelPendingReady(prev);
      if (prev.key) { activeRegistry.release(prev.key); prev.key = ""; }
      prev.mode = "gpu-glass";
    }
  };
  const onLabToggle = (ev) => { if (ev?.detail?.open) syncNow(); else scheduleSync(); };

  const { onModalTransition, clearActiveMorph } = createModalTransitionHandler({
    win: targetWin, modalClasses: FOCAL_MODAL_EXEMPT_CLASSES, isStatic: () => !isActiveGlassTier(currentTier()),
    refresh(el) {
      if (!isActiveGlassTier(currentTier())) return;
      if (frameHandle || throttleTimer) return scheduleSync(true);
      if (!pendingResizeTargets.has(el)) pendingResizeTargets.set(el, null);
      scheduleResizeFlush();
    },
  });

  // Keep root and preference listeners alive when solid pauses body observation.
  const winEvents = [
    ["icloud:perf-tier-change", onTierChange], [GLASS_INTENSITY_CHANGE_EVENT, onIntensityChange],
    ["icloud:sdf-slot-released", onStateChange], ["icloud:sdf-slot-preempted", onSlotPreempted],
    ["icloud:lens-lab-toggle", onLabToggle],
  ];
  targetDoc.documentElement?.classList?.remove?.("lg-scrolling");
  function setSurfaceTracking(enabled) {
    if (lastSyncActive === enabled) return;
    lastSyncActive = enabled;
    if (enabled) mutationObserver?.observe?.(targetDoc.body, { childList: true, subtree: true });
    else { mutationObserver?.disconnect?.(); clearActiveMorph(); }
    const listen = enabled ? "addEventListener" : "removeEventListener";
    for (const type of ["animationstart", "transitionrun"]) targetDoc[listen]?.(type, onModalTransition, true);
  }
  for (const [ev, fn] of winEvents) targetWin?.addEventListener?.(ev, fn);
  for (const query of mediaQueries) query.addEventListener?.("change", syncNow);

  syncNow();

  return {
    syncNow, scheduleSync,
    activeCount: () => managed.size,
    observedCount: () => observed.size,
    destroy() {
      destroyed = true;
      if (throttleTimer && targetWin?.clearTimeout) targetWin.clearTimeout(throttleTimer);
      throttleTimer = 0;
      setSurfaceTracking(false);
      targetDoc.documentElement?.classList?.remove?.("lg-scrolling");
      if (frameHandle && targetWin?.cancelAnimationFrame) targetWin.cancelAnimationFrame(frameHandle);
      if (resizeFrameHandle && targetWin?.cancelAnimationFrame) targetWin.cancelAnimationFrame(resizeFrameHandle);
      frameHandle = 0; resizeFrameHandle = 0;
      pendingResizeTargets.clear(); observedMeta.clear();
      for (const [ev, fn] of winEvents) targetWin?.removeEventListener?.(ev, fn);
      for (const query of mediaQueries) query.removeEventListener?.("change", syncNow);
      rootObserver?.disconnect?.(); resizeObserver?.disconnect?.(); viewportCuller.destroy();
      observed.clear(); clearAllManaged(false);
    },
  };
}
