// True Snell's Law (n=1.5) Rounded-Box SDF Refraction Engine: Central Finite-Difference, 127-Sample LUT, Dynamic Max-Scale & feBlend Screen Specular
import { tt } from "../i18n/index.js";
import { ADMIN_BASE_PATH } from "./runtimePath.js";
import { buildDualZoneSdfFilterElement } from "./liquidGlassFilterBuilder.js";
import { isMobilePresentationContext } from "./liquidGlassMobileProfile.js";
import { createBoundedLruMap, ensureSdfDefsContainer, initLensEntryReadiness, subscribeLensEntryReady, SDF_LENS_IDLE_LRU_LIMIT, SDF_LENS_LUT_CACHE_MAX } from "./liquidGlassLensCache.js";
import { EDGE_OPTICS_CHOICES, DEFAULT_EDGE_OPTICS, CHROMA_MODE_CHOICES, SDF_LENS_PILLOW_DOME_KAPPA, resolveEdgeOpticsLevel, resolveChromaMode, syncRootChromaMode, resolveIntensityOpticalProfile, computeMonotonicScaleCeiling, evaluateRoundedBoxSdf, evaluatePillowMeniscusNormal } from "./liquidGlassEdgeOptics.js";
export { isMobilePresentationContext, SDF_LENS_IDLE_LRU_LIMIT, SDF_LENS_PILLOW_DOME_KAPPA, EDGE_OPTICS_CHOICES, DEFAULT_EDGE_OPTICS, CHROMA_MODE_CHOICES, resolveEdgeOpticsLevel, resolveChromaMode, syncRootChromaMode, resolveIntensityOpticalProfile, computeMonotonicScaleCeiling, evaluateRoundedBoxSdf, evaluatePillowMeniscusNormal };

const SVG_NS = "http://www.w3.org/2000/svg";

export const SDF_LENS_SVG_ID = "lg-sdf-lens-defs";
export const SNELL_REFRACTIVE_INDEX_AIR = 1.0, SNELL_REFRACTIVE_INDEX_GLASS = 1.5;
export const SNELL_RADIAL_LUT_SAMPLES = 127, FINITE_DIFF_DELTA = 1e-3;
export const SDF_LENS_SCALE_MIN = 4, SDF_LENS_SCALE_MAX = 220, SDF_LENS_DEFAULT_SCALE = 64;
export const SDF_LENS_MAX_MONOTONIC_SLOPE = 0.96, SDF_LENS_FOCAL_MAX_MONOTONIC_SLOPE = 0.78, SDF_LENS_OUTER_LANDING_RATIO = 0.08;
export const SDF_LENS_MAX_ACTIVE_SLOTS = 6, SDF_LENS_MAX_AREA_PX = 2_400_000;
export const SDF_LENS_TEXTURE_MAX_PIXELS = 262_144, SDF_LENS_MAX_TEXTURE_DIM = 2560;
export const GLASS_INTENSITY_STORAGE_KEY = "icloud-admin-glass-intensity";
export const GLASS_INTENSITY_CHANGE_EVENT = "icloud:glass-intensity-change";
export const GLASS_INTENSITY_CHOICES = Object.freeze(["clear", "tinted", "solid"]);
export const DEFAULT_GLASS_INTENSITY = "clear";
const intensityStorageWindows = new WeakSet();

// An unset root keeps the original capability path until preferences are initialized.
export function readRootGlassIntensity(doc) {
  const root = doc?.documentElement;
  const value = root?.dataset?.lgIntensity || root?.getAttribute?.("data-lg-intensity");
  return GLASS_INTENSITY_CHOICES.includes(value) ? value : undefined;
}

export function shouldEnableSdfDisplacement({ tier = "high", width = 0, height = 0, maxAreaPx = SDF_LENS_MAX_AREA_PX } = {}) {
  // High & balanced (Retina DPR>=2.5) keep refraction; lite stays CSS-only.
  if (tier !== "high" && tier !== "balanced") return false;
  const area = Math.max(0, Number(width) || 0) * Math.max(0, Number(height) || 0);
  return area > 0 && area <= maxAreaPx;
}

// 4 Canonical Scene Archetypes derived from 416 Liquid Glass implementations (Light & Dark parity)
export const LIQUID_GLASS_ARCHETYPES = Object.freeze({
  button: Object.freeze({
    id: "button", get label() { return tt("按钮 / 控件镜片", "Button / Control"); },
    alpha: 0.10, lightFill: "rgba(255, 255, 255, 0.10)", darkFill: "rgba(8, 14, 26, 0.24)",
    targetScale: 38, specular: 0.42, insetShadow: 0.40, blurPx: 2.0, bezel: 11, radius: 10, opticalDepthPx: 50.7,
  }),
  nav: Object.freeze({
    id: "nav", get label() { return tt("导航栏 / 浮动顶栏", "Nav / Topbar"); },
    alpha: 0.10, lightFill: "rgba(255, 255, 255, 0.10)", darkFill: "rgba(8, 14, 26, 0.24)",
    targetScale: 64, specular: 0.44, insetShadow: 0.40, blurPx: 2.0, bezel: 18, radius: 16, opticalDepthPx: 85.3,
  }),
  card: Object.freeze({
    id: "card", get label() { return tt("摘要卡片 / 折射容器", "Card / Summary"); },
    alpha: 0.10, lightFill: "rgba(255, 255, 255, 0.10)", darkFill: "rgba(8, 14, 26, 0.24)",
    targetScale: 90, specular: 0.50, insetShadow: 0.40, blurPx: 2.0, bezel: 22, radius: 16, opticalDepthPx: 120.0,
  }),
  panel: Object.freeze({
    id: "panel", get label() { return tt("业务主面板 / 模态浮层", "Panel / Dialog"); },
    alpha: 0.14, lightFill: "rgba(255, 255, 255, 0.14)", darkFill: "rgba(12, 22, 42, 0.24)",
    targetScale: 84, specular: 0.50, insetShadow: 0.40, blurPx: 2.0, bezel: 22, radius: 16, opticalDepthPx: 112.0,
  }),
});

export const SDF_LENS_PRESETS = Object.freeze({
  button: LIQUID_GLASS_ARCHETYPES.button, pill: LIQUID_GLASS_ARCHETYPES.button, clear: LIQUID_GLASS_ARCHETYPES.button,
  nav: LIQUID_GLASS_ARCHETYPES.nav, sidebar: LIQUID_GLASS_ARCHETYPES.nav,
  topbar: Object.freeze({ ...LIQUID_GLASS_ARCHETYPES.nav, get label() { return LIQUID_GLASS_ARCHETYPES.nav.label; }, targetScale: 84, radius: 18, bezel: 16, specular: 0.46, blurPx: 2.6, opticalDepthPx: 112.0 }),
  drawer: Object.freeze({ ...LIQUID_GLASS_ARCHETYPES.panel, get label() { return LIQUID_GLASS_ARCHETYPES.panel.label; }, bezel: 20, radius: 18, specular: 0.44 }),
  cmdk: LIQUID_GLASS_ARCHETYPES.panel, panel: LIQUID_GLASS_ARCHETYPES.panel, modal: LIQUID_GLASS_ARCHETYPES.panel,
  card: LIQUID_GLASS_ARCHETYPES.card, sheet: LIQUID_GLASS_ARCHETYPES.card, subtle: LIQUID_GLASS_ARCHETYPES.card,
});

const clamp = (val, min, max) => Math.min(max, Math.max(min, val));

export function resolveArchetypePreset(presetName) {
  return SDF_LENS_PRESETS[presetName] || LIQUID_GLASS_ARCHETYPES.nav;
}

export function quantizeLensDimension(px, step = 2, minPx = 16, maxPx = SDF_LENS_MAX_TEXTURE_DIM) {
  const safeStep = Math.max(1, Math.trunc(Number(step) || 2));
  const raw = Number.isFinite(Number(px)) ? Number(px) : minPx;
  return Math.max(minPx, Math.round(clamp(raw, minPx, maxPx) / safeStep) * safeStep);
}

export function normalizeLensScale(scale, fallback = SDF_LENS_DEFAULT_SCALE) {
  const num = Number(scale);
  if (!Number.isFinite(num) || num === 0) return clamp(Math.abs(fallback), SDF_LENS_SCALE_MIN, SDF_LENS_SCALE_MAX);
  return Math.round(clamp(Math.abs(num), SDF_LENS_SCALE_MIN, SDF_LENS_SCALE_MAX));
}

export function clampBezelThickness(bezel, width, height) {
  const minDim = Math.max(4, Math.min(Number(width) || 4, Number(height) || 4));
  const maxBezel = Math.max(2, 0.38 * minDim);
  const raw = Number.isFinite(Number(bezel)) && Number(bezel) > 0 ? Number(bezel) : 22;
  return clamp(raw, Math.min(2, maxBezel), maxBezel);
}

// Central finite-difference derivative = (f(x + delta) - f(x - delta)) / (2 * delta) & normal = normalize(-derivative, 1)
export function computeFiniteDifferenceSurfaceNormal(heightFn, distanceFromSide, delta = FINITE_DIFF_DELTA) {
  const h = Math.max(1e-6, Number(delta) || FINITE_DIFF_DELTA);
  const derivative = (heightFn(distanceFromSide + h) - heightFn(distanceFromSide - h)) / (2 * h);
  const len = Math.hypot(-derivative, 1);
  return { derivative, nx: -derivative / len, ny: 1 / len };
}

// Snell's Law (n1 = 1.0, n2 = 1.5) ray refraction across broad parabolic meniscus convex glass profile
export function evaluateSnellRefractionProfile(normalizedInwardDepth, {
  n1 = SNELL_REFRACTIVE_INDEX_AIR,
  n2 = SNELL_REFRACTIVE_INDEX_GLASS,
  bezel = 22,
  opticalDepthPx = 133.2,
  delta = FINITE_DIFF_DELTA,
} = {}) {
  if (normalizedInwardDepth >= 1) {
    return { derivative: 0, normal: { nx: 0, ny: 1 }, theta1: 0, theta2: 0, displacementPx: 0, deflectionRatio: 0 };
  }
  const safeBezel = Math.max(2, Number(bezel) || 22);
  const crownHeight = safeBezel * 0.72;
  const heightFn = (d) => {
    if (d <= 0) return 0;
    if (d >= safeBezel) return crownHeight;
    const u = clamp(d / safeBezel, 0, 1);
    const inv = 1 - u;
    return crownHeight * (1 - inv * inv * inv);
  };

  const x = clamp(normalizedInwardDepth, 0.008, 1) * safeBezel;
  const rawSurf = computeFiniteDifferenceSurfaceNormal(heightFn, x, delta);
  const cappedDerivative = clamp(rawSurf.derivative, 0, 1.75);
  const nLen = Math.hypot(-cappedDerivative, 1);
  const normal = { nx: -cappedDerivative / nLen, ny: 1 / nLen };
  const sinTheta1 = clamp(Math.abs(normal.nx), 0, 0.999);
  const theta1 = Math.asin(sinTheta1);
  const safeN2 = Math.max(1.05, Number(n2) || SNELL_REFRACTIVE_INDEX_GLASS);
  const theta2 = Math.asin(clamp((n1 / safeN2) * sinTheta1, 0, 0.999));
  const localHeightRatio = 0.78 + 0.22 * (heightFn(x) / Math.max(1e-6, crownHeight));
  const displacementPx = Math.max(0, opticalDepthPx * localHeightRatio * Math.tan(theta1 - theta2));
  const edgeDeriv = 1.44;
  const edgeTheta1 = Math.asin(edgeDeriv / Math.hypot(edgeDeriv, 1));
  const edgeTheta2 = Math.asin((n1 / safeN2) * Math.sin(edgeTheta1));
  const peakRef = Math.max(1e-6, opticalDepthPx * 0.78 * Math.tan(edgeTheta1 - edgeTheta2));
  return { derivative: cappedDerivative, normal, theta1, theta2, displacementPx, deflectionRatio: clamp(displacementPx / peakRef, 0, 1) };
}

const snellLutMemoCache = createBoundedLruMap(SDF_LENS_LUT_CACHE_MAX);

// Precompute 127 radial displacement samples along bezel width [0, bezel]
export function buildSnellRadialDisplacementLut(bezel, options = {}) {
  const sampleCount = SNELL_RADIAL_LUT_SAMPLES;
  const presetKey = options.preset || "nav";
  const preset = resolveArchetypePreset(presetKey);
  const n1 = options.n1 ?? SNELL_REFRACTIVE_INDEX_AIR;
  const n2 = options.refractiveIndex ?? options.n2 ?? SNELL_REFRACTIVE_INDEX_GLASS;
  const targetScale = Number.isFinite(Number(options.scale)) && Number(options.scale) > 0 ? Number(options.scale) : preset.targetScale;
  const baseOpticalDepth = options.opticalDepthPx ?? (preset.opticalDepthPx * (targetScale / preset.targetScale));
  const calibrate = options.calibrateToTargetScale !== false;
  const memoKey = `${presetKey}|${bezel}|${n1}|${n2}|${targetScale}|${baseOpticalDepth}|${calibrate ? 1 : 0}`;
  const cachedLut = snellLutMemoCache.get(memoKey);
  if (cachedLut) return cachedLut;
  const lut = new Float64Array(sampleCount);

  let rawMax = 0;
  for (let i = 0; i < sampleCount; i += 1) {
    if (i === sampleCount - 1) {
      lut[i] = 0;
      continue;
    }
    const u = i / (sampleCount - 1);
    const sample = evaluateSnellRefractionProfile(u, { n1, n2, bezel, opticalDepthPx: baseOpticalDepth });
    lut[i] = sample.displacementPx;
    if (sample.displacementPx > rawMax) rawMax = sample.displacementPx;
  }

  const desiredMax = clamp(targetScale, SDF_LENS_SCALE_MIN, SDF_LENS_SCALE_MAX);
  if (rawMax > 1e-6 && calibrate) {
    const factor = desiredMax / rawMax;
    for (let i = 0; i < sampleCount; i += 1) lut[i] *= factor;
    rawMax = desiredMax;
  }
  const raw = Float64Array.from(lut);
  lut[sampleCount - 1] = 0;
  const stepPx = Math.max(1e-6, Number(bezel) || 18) / (sampleCount - 1);
  const isTopbar = presetKey === "topbar";
  const slopeCap = isTopbar ? SDF_LENS_MAX_MONOTONIC_SLOPE : SDF_LENS_FOCAL_MAX_MONOTONIC_SLOPE;
  const maxStepDelta = slopeCap * stepPx;
  for (let i = sampleCount - 2; i >= 0; i -= 1) {
    const rawDelta = raw[i] - raw[i + 1];
    lut[i] = rawDelta <= 0 ? lut[i + 1] : lut[i + 1] + maxStepDelta * Math.tanh(rawDelta / maxStepDelta);
  }
  if (!isTopbar) {
    for (let i = 0; i < sampleCount - 1; i += 1) {
      const u = i / (sampleCount - 1);
      if (u < SDF_LENS_OUTER_LANDING_RATIO) {
        const t = clamp(u / SDF_LENS_OUTER_LANDING_RATIO, 0, 1);
        lut[i] *= t * t * (3 - 2 * t);
      }
    }
  }
  rawMax = 0;
  for (let i = 0; i < sampleCount; i += 1) if (lut[i] > rawMax) rawMax = lut[i];
  const result = { lut, sampleCount, maxRadialDisplacement: rawMax };
  snellLutMemoCache.set(memoKey, result);
  return result;
}

export function detectLiquidLensCapability(env = {}) {
  const targetDoc = env.doc !== undefined ? env.doc : (typeof document !== "undefined" ? document : null);
  const intensity = GLASS_INTENSITY_CHOICES.includes(env.intensity) ? env.intensity : readRootGlassIntensity(targetDoc);
  if (intensity === "solid") return { mode: "disabled", supportsSvgBackdrop: false, engine: "solid" };
  const root = targetDoc?.documentElement;
  const tier = env.tier || env.performanceTier || root?.dataset?.lgQuality || root?.getAttribute?.("data-lg-quality");
  if (tier === "lite" || tier === "minimal") {
    return { mode: "disabled", supportsSvgBackdrop: false, engine: "disabled" };
  }
  const manualReduced = Boolean(env.manualReducedTransparency)
    || targetDoc?.documentElement?.getAttribute?.("data-lg-reduced-transparency") === "1";
  const reducedTransparency = manualReduced || (
    env.prefersReducedTransparency !== undefined
      ? Boolean(env.prefersReducedTransparency)
      : (typeof window !== "undefined" && typeof window.matchMedia === "function"
        && (Boolean(window.matchMedia("(prefers-reduced-transparency: reduce)").matches)
          || Boolean(window.matchMedia("(prefers-contrast: more)").matches)))
  );
  if (reducedTransparency) return { mode: "reduced-transparency", supportsSvgBackdrop: false, engine: "reduced" };

  const supportsBlur = env.supportsBackdropBlur !== undefined
    ? Boolean(env.supportsBackdropBlur)
    : (typeof CSS !== "undefined" && typeof CSS.supports === "function"
      && (CSS.supports("backdrop-filter", "blur(2px)") || CSS.supports("-webkit-backdrop-filter", "blur(2px)")));
  if (!supportsBlur) return { mode: "solid-fallback", supportsSvgBackdrop: false, engine: "unsupported" };

  const ua = String(env.userAgent ?? (typeof navigator !== "undefined" ? navigator.userAgent : "") ?? "");
  const uaData = env.userAgentData !== undefined ? env.userAgentData : (env.userAgent === undefined && typeof navigator !== "undefined" ? navigator.userAgentData : null);
  const isGecko = (/Firefox\/|FxiOS\/|Gecko\/\d/i.test(ua) && !/like Gecko/i.test(ua)) || /Firefox\//i.test(ua);
  const isIOS = /(iPhone|iPad|iPod|CriOS\/|EdgiOS\/|OPiOS\/)/i.test(ua) || Boolean(uaData && /^(iOS|iPadOS)$/i.test(String(uaData.platform || "")));
  const hasBlinkUa = /(Chrome|Chromium|HeadlessChrome|Edg|EdgA|OPR|Brave|Arc|Vivaldi|Electron)\//i.test(ua);
  const isPureWebKitUa = !hasBlinkUa && /AppleWebKit|Safari/i.test(ua);
  const supportsSvgBackdropUrl = env.supportsSvgBackdropUrl !== undefined ? Boolean(env.supportsSvgBackdropUrl) : (typeof CSS !== "undefined" && typeof CSS.supports === "function" && CSS.supports("backdrop-filter", "url(#lg-cap)"));
  let engine = "unknown";
  if (isGecko) engine = "gecko";
  else if (isIOS) engine = "webkit";
  else if (uaData && Array.isArray(uaData.brands) && uaData.brands.some((item) => /Chromium|Google Chrome|Microsoft Edge|Opera|Brave|Arc|Vivaldi|Electron/i.test(String(item?.brand || "")))) engine = "blink";
  else if (hasBlinkUa) engine = "blink";
  else if (isPureWebKitUa) engine = "webkit";
  else if (supportsSvgBackdropUrl && !/AppleWebKit|Safari|Firefox/i.test(ua) && /Chrome|Chromium|Edg|OPR|Brave|Arc|Vivaldi|Blink/i.test(ua)) engine = "blink";
  if (engine === "blink") return { mode: "chromium-sdf", supportsSvgBackdrop: true, engine: "blink" };
  return { mode: "optical-fallback", supportsSvgBackdrop: false, engine };
}

export function syncRootSdfCapabilityClass(doc, env) {
  const targetDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const classList = targetDoc?.documentElement?.classList;
  if (!classList) return false;
  const detected = detectLiquidLensCapability({ ...env, doc: targetDoc });
  const enabled = detected.engine === "blink" && detected.mode === "chromium-sdf";
  if (enabled) classList.add?.("lg-fx-sdf");
  else classList.remove?.("lg-fx-sdf");
  if (enabled || detected.mode === "optical-fallback") classList.add?.("lg-fx-optical");
  else classList.remove?.("lg-fx-optical");
  syncRootChromaMode(targetDoc, { capability: detected });
  return enabled;
}

function readStoredGlassIntensity(win, storage) {
  try {
    const store = storage !== undefined ? storage : win?.localStorage;
    const stored = store?.getItem?.(GLASS_INTENSITY_STORAGE_KEY);
    if (GLASS_INTENSITY_CHOICES.includes(stored)) return stored;
  } catch { /* storage optional */ }
  return undefined;
}

export function getGlassIntensity({ doc, win, storage } = {}) {
  const targetDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const targetWin = win !== undefined ? win : (typeof window !== "undefined" ? window : null);
  return readRootGlassIntensity(targetDoc) ?? readStoredGlassIntensity(targetWin, storage) ?? DEFAULT_GLASS_INTENSITY;
}

export function setGlassIntensity(nextValue, { doc, win, storage, persist = true, env } = {}) {
  const normalized = GLASS_INTENSITY_CHOICES.includes(nextValue) ? nextValue : DEFAULT_GLASS_INTENSITY;
  const targetDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const targetWin = win !== undefined ? win : (typeof window !== "undefined" ? window : null);
  const rootEl = targetDoc?.documentElement;
  if (rootEl) {
    rootEl.setAttribute?.("data-lg-intensity", normalized);
    if (rootEl.dataset && rootEl.dataset.lgIntensity !== normalized) rootEl.dataset.lgIntensity = normalized;
    const sysReduced = Boolean(targetWin && typeof targetWin.matchMedia === "function"
      && targetWin.matchMedia("(prefers-reduced-transparency: reduce)")?.matches);
    if (!sysReduced) rootEl.removeAttribute?.("data-lg-reduced-transparency");
  }
  if (persist) {
    try {
      const store = storage !== undefined ? storage : targetWin?.localStorage;
      store?.setItem?.(GLASS_INTENSITY_STORAGE_KEY, normalized);
    } catch { /* storage optional */ }
  }
  syncRootSdfCapabilityClass(targetDoc, env);
  if (targetWin && typeof targetWin.dispatchEvent === "function") {
    try {
      const EvCtor = typeof CustomEvent === "function" ? CustomEvent : Event;
      targetWin.dispatchEvent(new EvCtor(GLASS_INTENSITY_CHANGE_EVENT, { detail: { intensity: normalized } }));
      targetWin.dispatchEvent(new EvCtor("icloud:perf-tier-change", { detail: { intensity: normalized } }));
    } catch { /* ignore headless synthetic env */ }
  }
  return normalized;
}

export function applyGlassIntensity(nextValue, opts = {}) { return setGlassIntensity(nextValue, { ...opts, persist: false }); }
export function initializeGlassIntensity(opts = {}) {
  const win = opts.win !== undefined ? opts.win : (opts.doc?.defaultView || globalThis.window);
  const doc = opts.doc !== undefined ? opts.doc : (win?.document || globalThis.document);
  const context = { ...opts, doc, win };
  if (win?.addEventListener && !intensityStorageWindows.has(win)) {
    win.addEventListener("storage", (event) => {
      if (event.key !== GLASS_INTENSITY_STORAGE_KEY && event.key !== null) return;
      // The local root still has the old value. Read storage without consulting it.
      const latest = readStoredGlassIntensity(win, opts.storage) ?? DEFAULT_GLASS_INTENSITY;
      applyGlassIntensity(latest, context);
    });
    intensityStorageWindows.add(win);
  }
  // Another tab may have changed storage since the prepaint script ran.
  const initial = readStoredGlassIntensity(win, opts.storage) ?? readRootGlassIntensity(doc) ?? DEFAULT_GLASS_INTENSITY;
  return applyGlassIntensity(initial, context);
}

function setAttrs(el, attrs) { for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, String(v)); }
function lensMapNumber(value) { return String(value).replace(".", "_"); }

// URL of the backend-generated lens map PNG (see parseLensMapName in internal/httpserver/lens_map.go).
export function lensMapAssetUrl(kind, presetName, width, height, radius, bezel, scale, refractiveIndex, specular) {
  return `${ADMIN_BASE_PATH}/assets/lens/${kind}-${presetName}-${width}x${height}-r${lensMapNumber(radius)}-b${lensMapNumber(bezel)}-s${lensMapNumber(scale)}-n${lensMapNumber(refractiveIndex)}-sp${lensMapNumber(specular)}.png?v=22r5`;
}

export function createSdfLensRegistry({ doc, maxActiveSdfSlots = SDF_LENS_MAX_ACTIVE_SLOTS, maxIdleFilters = SDF_LENS_IDLE_LRU_LIMIT } = {}) {
  const entries = new Map();
  const idleLru = createBoundedLruMap(maxIdleFilters, (evicted) => evicted?.filterEl?.remove?.());
  const activeSlots = new Set();
  let nextSeq = 1;
  const resolveDoc = () => doc || (typeof document !== "undefined" ? document : null);
  const pruneSlots = () => { for (const node of activeSlots) if (node?.isConnected === false) activeSlots.delete(node); };
  const isHighPrioritySlot = (n) => Boolean(n?.classList?.contains?.("admin-topbar") || n?.classList?.contains?.("el-dialog") || n?.classList?.contains?.("el-drawer") || n?.classList?.contains?.("el-message-box") || n?.classList?.contains?.("cmdk-panel"));
  const claimSlot = (el, limit = maxActiveSdfSlots, claimOpts = {}) => {
    if (!el) return false;
    const targetDoc = resolveDoc();
    const root = targetDoc?.documentElement;
    const tier = root?.dataset?.lgQuality || root?.getAttribute?.("data-lg-quality");
    if (readRootGlassIntensity(targetDoc) === "solid" || tier === "lite" || tier === "minimal") {
      activeSlots.delete(el);
      return false;
    }
    pruneSlots();
    const cap = Math.min(SDF_LENS_MAX_ACTIVE_SLOTS, maxActiveSdfSlots,
      Number.isFinite(Number(limit)) ? Math.max(0, Math.floor(Number(limit))) : maxActiveSdfSlots);
    if (activeSlots.has(el)) return cap > 0 ? true : (activeSlots.delete(el), false);
    if (cap <= 0) return false;
    if (activeSlots.size >= cap && claimOpts?.preemptAuto) {
      let victim = null;
      for (const node of activeSlots) {
        if (node === el || !node?.hasAttribute?.("data-lg-lens-auto") || isHighPrioritySlot(node)) continue;
        victim = node;
        if (!node.__lgSdfLensState) break;
      }
      if (victim) {
        if (victim.__lgSdfLensState?.entry?.key) { release(victim.__lgSdfLensState.entry.key); victim.__lgSdfLensState.entry = null; }
        activeSlots.delete(victim);
        victim.setAttribute?.("data-lg-lens-mode", "gpu-glass");
        victim.removeAttribute?.("data-lg-lens-filter");
        victim.removeAttribute?.("data-lg-lens-scale");
        victim.style?.removeProperty?.("--lg-sdf-filter");
        if (typeof window !== "undefined" && typeof window.dispatchEvent === "function") {
          try { window.dispatchEvent(new CustomEvent("icloud:sdf-slot-preempted", { detail: { element: victim } })); } catch { /* noop */ }
        }
      }
    }
    if (activeSlots.size >= cap) return false;
    activeSlots.add(el);
    return true;
  };
  const releaseSlot = (el) => (el ? activeSlots.delete(el) : false);

  const ensureDefsContainer = (targetDoc) => ensureSdfDefsContainer(targetDoc, { svgId: SDF_LENS_SVG_ID, svgNs: SVG_NS, setAttrs });

  const round2 = (v) => { const r = Math.round(v * 100) / 100; return r === 0 ? 0 : r; };
  function acquire(rawOptions = {}) {
    const targetDoc = resolveDoc();
    const presetName = rawOptions.preset && SDF_LENS_PRESETS[rawOptions.preset] ? rawOptions.preset : "nav";
    const preset = resolveArchetypePreset(presetName);
    const isMobile = typeof rawOptions.mobile === "boolean" ? rawOptions.mobile : isMobilePresentationContext(targetDoc);
    const isDark = typeof rawOptions.dark === "boolean"
      ? rawOptions.dark
      : Boolean(targetDoc?.documentElement?.classList?.contains?.("dark") || targetDoc?.documentElement?.getAttribute?.("data-theme") === "dark");
    const edgeOptics = resolveEdgeOpticsLevel(rawOptions.edgeOptics, targetDoc);
    const domChroma = targetDoc?.documentElement?.getAttribute?.("data-lg-chroma-mode");
    const defaultChromaForSurface = edgeOptics === "vivid" ? (CHROMA_MODE_CHOICES.includes(domChroma) ? domChroma : "real") : (domChroma === "off" ? "off" : "sim");
    const chromaMode = CHROMA_MODE_CHOICES.includes(rawOptions.chromaMode) ? rawOptions.chromaMode : defaultChromaForSurface;
    const optical = resolveIntensityOpticalProfile(rawOptions.intensity || readRootGlassIntensity(targetDoc) || DEFAULT_GLASS_INTENSITY, presetName, { isMobile, isDark, edgeOptics, chromaMode, morph: Boolean(rawOptions.morph) });
    const width = quantizeLensDimension(rawOptions.width ?? 320, 2, 16, 16384);
    const height = quantizeLensDimension(rawOptions.height ?? 120, 2, 16, 16384);
    const requestedScale = round2(normalizeLensScale(rawOptions.scale ?? preset.targetScale));
    const bezel = round2(clampBezelThickness(rawOptions.bezel ?? preset.bezel, width, height));
    const radius = round2(clamp(Number(rawOptions.radius ?? preset.radius), 0, Math.min(width, height) * 0.5));
    const refractiveIndex = round2(clamp(Number(rawOptions.refractiveIndex ?? SNELL_REFRACTIVE_INDEX_GLASS), 1.1, 2.4));
    const specular = round2(clamp(Number(rawOptions.specular ?? preset.specular ?? 0.91), 0, 1));
    const dispKey = optical.dispersion > 0 ? `:d${optical.dispersion}` : ":d0";
    const dzKey = optical.dualZone ? `:dz${optical.centerBlur?.[0] ?? 0}-${optical.edgeBlur?.[0] ?? 0}` : `:sz${optical.edgeBlur?.[0] ?? optical.preBlur?.[0] ?? 0}`;
    const sgKey = optical.specularGain > 0 ? `:sg${optical.specularGain}` : ":sg0";
    const key = `${presetName}:${optical.intensity}:${width}x${height}:r${radius}:b${bezel}:s${requestedScale}:n${refractiveIndex}:sp${specular}${dispKey}${dzKey}${sgKey}${isDark ? ":dk" : ":lt"}${isMobile ? ":m" : ""}`;
    const existing = entries.get(key);
    if (existing) {
      existing.refCount += 1;
      if (!existing.ready && !existing._readyInFlight && Array.isArray(existing._readyUrls)) {
        initLensEntryReadiness(existing, existing._readyUrls, existing._readyTimeoutMs);
      }
      return existing;
    }

    const recycled = idleLru.take(key);
    if (recycled) {
      recycled.refCount = 1;
      const defs = ensureDefsContainer(targetDoc);
      if (targetDoc && defs && recycled.filterEl && !recycled.filterEl.parentNode) defs.appendChild(recycled.filterEl);
      if (!recycled.ready && !recycled._readyInFlight && Array.isArray(recycled._readyUrls)) {
        initLensEntryReadiness(recycled, recycled._readyUrls, recycled._readyTimeoutMs);
      }
      entries.set(key, recycled);
      return recycled;
    }

    // Mirror backend parseLensMapName dimension/clamp/2-decimal rounding before computing LUT peak & URL.
    const maxDim = SDF_LENS_MAX_TEXTURE_DIM;
    let mapWidth = width, mapHeight = height, rawMapRadius = radius, rawMapBezel = bezel;
    if (width * height > SDF_LENS_TEXTURE_MAX_PIXELS || width > maxDim || height > maxDim) {
      const texRatio = Math.min(1, Math.sqrt(SDF_LENS_TEXTURE_MAX_PIXELS / (width * height)), maxDim / width, maxDim / height);
      mapWidth = quantizeLensDimension(width * texRatio, 2, 16, maxDim);
      mapHeight = quantizeLensDimension(height * texRatio, 2, 16, maxDim);
      while ((mapWidth * mapHeight > SDF_LENS_TEXTURE_MAX_PIXELS || mapWidth > maxDim || mapHeight > maxDim) && (mapWidth > 16 || mapHeight > 16)) {
        if (mapWidth >= mapHeight && mapWidth > 16) mapWidth -= 2;
        else if (mapHeight > 16) mapHeight -= 2;
      }
      rawMapBezel = bezel * texRatio;
      rawMapRadius = radius * texRatio;
    }
    const mapBezel = round2(clampBezelThickness(rawMapBezel, mapWidth, mapHeight));
    const mapRadius = round2(clamp(rawMapRadius, 0, Math.min(mapWidth, mapHeight) * 0.5));
    const { lut: mapLut, maxRadialDisplacement: mapMaxRadialDisplacement } = buildSnellRadialDisplacementLut(mapBezel, { preset: presetName, scale: requestedScale, refractiveIndex });
    const { maxRadialDisplacement } = mapBezel === bezel
      ? { maxRadialDisplacement: mapMaxRadialDisplacement }
      : buildSnellRadialDisplacementLut(bezel, { preset: presetName, scale: requestedScale, refractiveIndex });
    const baseDynamicScale = maxRadialDisplacement > 1e-6 ? maxRadialDisplacement * 2 : 0;
    const rawDynamicScale = baseDynamicScale > 0 ? Number(clamp(baseDynamicScale * optical.scaleFactor, 0, SDF_LENS_SCALE_MAX * 2.5).toFixed(2)) : 0;
    const monotonicCeiling = presetName === "topbar"
      ? { maxScaleB: Infinity, maxDynamicScale: Infinity }
      : computeMonotonicScaleCeiling(mapLut, mapBezel, mapMaxRadialDisplacement, optical.dispersion, { width, height, mapWidth, mapHeight, radius: mapRadius, bezel: mapBezel, preset: presetName });
    const tierCapFactor = presetName === "topbar" ? 1 : (optical.intensity === "clear" ? 1 : (optical.intensity === "solid" ? 0.66 : 0.84));
    const tierCeilingScale = Number.isFinite(monotonicCeiling.maxDynamicScale) ? monotonicCeiling.maxDynamicScale * tierCapFactor : Infinity;
    const dynamicScale = rawDynamicScale > 0 ? Number(Math.min(rawDynamicScale, tierCeilingScale).toFixed(2)) : 0;
    const effectiveScaleFactor = baseDynamicScale > 1e-6 ? dynamicScale / baseDynamicScale : optical.scaleFactor;
    const rendered = {
      dataUrl: lensMapAssetUrl("d", presetName, mapWidth, mapHeight, mapRadius, mapBezel, requestedScale, refractiveIndex, specular),
      specularDataUrl: lensMapAssetUrl("s", presetName, mapWidth, mapHeight, mapRadius, mapBezel, requestedScale, refractiveIndex, specular),
      maxDisplacementPx: maxRadialDisplacement * effectiveScaleFactor,
      peakDisplacementPx: dynamicScale * (127 / 255),
    };
    const filterId = `lg-sdf-filter-${nextSeq++}`;
    let filterEl = null;
    const defs = ensureDefsContainer(targetDoc);
    if (targetDoc && defs) {
      filterEl = buildDualZoneSdfFilterElement({
        targetDoc, filterId, presetName, width, height, dynamicScale,
        maxMonotonicScaleB: monotonicCeiling.maxScaleB, optical, rendered,
      });
      defs.appendChild(filterEl);
    }

    const entry = {
      key, filterId, filterUrl: `url(#${filterId})`, width, height, mapWidth, mapHeight, radius, bezel,
      intensity: optical.intensity, preBlur: optical.preBlur, scale: dynamicScale,
      maxDisplacementPx: rendered.maxDisplacementPx, refractiveIndex, specular,
      dataUrl: rendered.dataUrl, specularDataUrl: rendered.specularDataUrl,
      peakDisplacementPx: rendered.peakDisplacementPx, refCount: 1, filterEl, ready: true,
    };
    initLensEntryReadiness(entry, optical.specularGain > 0.01 && rendered.specularDataUrl ? [rendered.dataUrl, rendered.specularDataUrl] : [rendered.dataUrl]);
    entries.set(key, entry);
    return entry;
  }

  function release(key) {
    const entry = entries.get(key);
    if (!entry) return false;
    entry.refCount -= 1;
    if (entry.refCount <= 0) {
      entry.refCount = 0;
      entries.delete(key);
      if (entry.ready) idleLru.set(key, entry);
      else entry.filterEl?.remove?.();
      return true;
    }
    return false;
  }

  return {
    acquire, release, claimSlot, releaseSlot,
    whenReady: (entry, callback, onFailure) => subscribeLensEntryReady(entry, callback, onFailure),
    hasSlot: (el) => activeSlots.has(el),
    activeSlotCount: () => (pruneSlots(), activeSlots.size),
    size: () => entries.size,
    cachedSize: () => idleLru.size(),
    getEntry: (key) => entries.get(key) || null,
    clear: () => { for (const entry of entries.values()) entry.filterEl?.remove?.(); entries.clear(); idleLru.clear(); activeSlots.clear(); },
  };
}

let defaultRegistry = null;
export function getDefaultSdfLensRegistry(doc) { return doc ? createSdfLensRegistry({ doc }) : (defaultRegistry ||= createSdfLensRegistry()); }
