import { ref } from "vue";
import { syncRootChromaMode } from "../utils/liquidGlassEdgeOptics.js";

export const PERFORMANCE_TIERS = Object.freeze(["high", "balanced", "lite"]);
export const PERF_TIER_STORAGE_KEY = "icloud-lg-quality";

const activeTier = ref("high");
let initialized = false;

function normalizeTier(raw) {
  const v = String(raw || "").trim().toLowerCase();
  if (v === "minimal") return "lite";
  return v === "high" || v === "balanced" || v === "lite" ? v : "";
}

function readStorageOverride(storage) {
  if (!storage || typeof storage.getItem !== "function") return "";
  try { return normalizeTier(storage.getItem(PERF_TIER_STORAGE_KEY)); } catch { return ""; }
}

function queryMediaFlag(win, mediaQuery) {
  if (!win || typeof win.matchMedia !== "function") return false;
  try { return Boolean(win.matchMedia(mediaQuery)?.matches); } catch { return false; }
}

export function evaluateHardwarePerformanceTier(env = {}) {
  const win = env.window !== undefined ? env.window : (typeof window !== "undefined" ? window : null);
  const nav = env.navigator !== undefined ? env.navigator : (typeof navigator !== "undefined" ? navigator : null);
  const storage = env.storage !== undefined ? env.storage : (win?.localStorage ?? (typeof localStorage !== "undefined" ? localStorage : null));

  const storedTier = normalizeTier(env.savedQuality) || readStorageOverride(storage);
  if (storedTier) return { tier: storedTier, source: "storage", locked: true };

  const reducedTransparency = env.prefersReducedTransparency !== undefined
    ? Boolean(env.prefersReducedTransparency)
    : queryMediaFlag(win, "(prefers-reduced-transparency: reduce)");
  if (reducedTransparency) return { tier: "lite", source: "a11y", locked: false };

  const rawCores = env.hardwareConcurrency !== undefined ? Number(env.hardwareConcurrency) : Number(nav?.hardwareConcurrency);
  const cores = Number.isFinite(rawCores) && rawCores > 0 ? rawCores : null;
  const rawMem = env.deviceMemory !== undefined ? Number(env.deviceMemory) : Number(nav?.deviceMemory);
  const memory = Number.isFinite(rawMem) && rawMem > 0 ? rawMem : null;
  const rawDpr = env.devicePixelRatio !== undefined ? Number(env.devicePixelRatio) : Number(win?.devicePixelRatio);
  const dpr = Number.isFinite(rawDpr) && rawDpr > 0 ? rawDpr : 1;

  if (
    (cores !== null && cores <= 1)
    || (memory !== null && memory <= 1)
    || (cores !== null && cores <= 2 && memory !== null && memory <= 2)
  ) {
    return { tier: "lite", source: "hardware", locked: false };
  }
  if ((cores !== null && cores <= 6) || (memory !== null && memory <= 4) || dpr >= 2.5) {
    return { tier: "balanced", source: "hardware", locked: false };
  }
  return { tier: "high", source: "hardware", locked: false };
}

export function applyPerformanceTierToDom(tier, doc) {
  const safeTier = normalizeTier(tier) || "high";
  const targetDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const root = targetDoc?.documentElement;
  if (root) {
    if (root.dataset) root.dataset.lgQuality = safeTier;
    root.setAttribute?.("data-lg-quality", safeTier);
    syncRootChromaMode(targetDoc, { tier: safeTier });
  }
  return safeTier;
}

export function initializePerformanceTier(env = {}) {
  const doc = env.document !== undefined ? env.document : (typeof document !== "undefined" ? document : null);
  const resolved = evaluateHardwarePerformanceTier(env);
  activeTier.value = resolved.tier;
  initialized = true;
  applyPerformanceTierToDom(resolved.tier, doc);
  return resolved.tier;
}

export function getPerformanceTier(env) {
  if (env && typeof env === "object") return evaluateHardwarePerformanceTier(env).tier;
  const domVal = typeof document !== "undefined"
    ? normalizeTier(document.documentElement?.dataset?.lgQuality || document.documentElement?.getAttribute?.("data-lg-quality"))
    : "";
  if (domVal) {
    if (activeTier.value !== domVal) activeTier.value = domVal;
    return domVal;
  }
  return initialized ? activeTier.value : evaluateHardwarePerformanceTier().tier;
}

export function isLowSpecTier(env) {
  return getPerformanceTier(env) === "lite";
}
