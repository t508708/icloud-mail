export const DENSITY_STORAGE_KEY = "icloud-admin-density";
export const DENSITY_CHOICES = Object.freeze(["auto", "compact", "standard", "comfortable"]);
export const DENSITY_CHANGE_EVENT = "icloud:density-change";
export const DENSITY_COMPACT_MAX_WIDTH = 1920;
export const DENSITY_COMPACT_MAX_HEIGHT = 860;
export const DENSITY_DESKTOP_MIN_WIDTH = 901;
const RESIZE_DEBOUNCE_MS = 120;

let initialized = false;
let resizeTimer = 0;

function readStorage(storage, key) {
  try {
    return storage?.getItem(key) ?? null;
  } catch {
    return null;
  }
}

function writeStorage(storage, key, value) {
  try {
    storage?.setItem(key, value);
  } catch {
    // Ignore storage quota or private browsing restrictions.
  }
}

export function normalizeDensityPreference(value) {
  return DENSITY_CHOICES.includes(value) ? value : "auto";
}

export function resolveEffectiveDensity(preference, width, height) {
  const pref = normalizeDensityPreference(preference);
  if (pref !== "auto") return pref;
  const w = Number(width) || 0;
  const h = Number(height) || 0;
  if (w >= DENSITY_DESKTOP_MIN_WIDTH && (w <= DENSITY_COMPACT_MAX_WIDTH || h <= DENSITY_COMPACT_MAX_HEIGHT)) {
    return "compact";
  }
  return "standard";
}

export function getDensityPreference() {
  if (typeof window === "undefined") return "auto";
  const raw = readStorage(window.localStorage, DENSITY_STORAGE_KEY);
  return normalizeDensityPreference(raw);
}

export function getResolvedDensity(preference = getDensityPreference()) {
  if (typeof window === "undefined") return resolveEffectiveDensity(preference, 0, 0);
  return resolveEffectiveDensity(preference, window.innerWidth, window.innerHeight);
}

function applyDensityToDocument(preference, resolved, { dispatch = true } = {}) {
  if (typeof document !== "undefined" && document.documentElement) {
    document.documentElement.dataset.uiDensity = preference;
    document.documentElement.dataset.uiDensityResolved = resolved;
  }
  if (dispatch && typeof window !== "undefined" && typeof window.dispatchEvent === "function") {
    window.dispatchEvent(new CustomEvent(DENSITY_CHANGE_EVENT, {
      detail: { preference, resolved },
    }));
  }
}

export function setDensityPreference(value) {
  const preference = normalizeDensityPreference(value);
  const resolved = getResolvedDensity(preference);
  if (typeof window !== "undefined") {
    writeStorage(window.localStorage, DENSITY_STORAGE_KEY, preference);
  }
  applyDensityToDocument(preference, resolved, { dispatch: true });
  return { preference, resolved };
}

function syncDensityOnEnvironmentChange() {
  const preference = getDensityPreference();
  const resolved = getResolvedDensity(preference);
  const root = typeof document !== "undefined" ? document.documentElement : null;
  if (root && root.dataset.uiDensity === preference && root.dataset.uiDensityResolved === resolved) {
    return;
  }
  applyDensityToDocument(preference, resolved, { dispatch: true });
}

function handleResize() {
  if (resizeTimer) clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => {
    resizeTimer = 0;
    syncDensityOnEnvironmentChange();
  }, RESIZE_DEBOUNCE_MS);
}

function handleStorage(event) {
  if (event && event.key !== null && event.key !== DENSITY_STORAGE_KEY) return;
  syncDensityOnEnvironmentChange();
}

export function initializeDensityPreference() {
  const preference = getDensityPreference();
  const resolved = getResolvedDensity(preference);
  applyDensityToDocument(preference, resolved, { dispatch: true });
  if (!initialized && typeof window !== "undefined") {
    initialized = true;
    window.addEventListener("resize", handleResize, { passive: true });
    window.addEventListener("storage", handleStorage);
  }
  return { preference, resolved };
}
