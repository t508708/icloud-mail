import { computed, ref } from "vue";

export const THEME_STORAGE_KEY = "icloud-admin-theme";
export const THEME_SESSION_KEY = "icloud-admin-theme-session";
export const THEME_CHOICES = ["light", "dark", "system"];

const preference = ref("system");
const systemDark = ref(false);
let tabLockedPreference = "";
let initialized = false;
let applyingDomTheme = false;
let domSyncObserver = null;
let mediaQuery;
let themeSwitchCleanupTimer = 0;

function clearThemeSwitchingClass() {
  if (themeSwitchCleanupTimer) {
    clearTimeout(themeSwitchCleanupTimer);
    themeSwitchCleanupTimer = 0;
  }
  if (typeof document === "undefined" || !document.documentElement) return;
  const cl = document.documentElement.classList;
  if (cl && typeof cl.remove === "function") {
    cl.remove("theme-switching");
  }
}

function scheduleThemeSwitchingRelease(delayMs = 80) {
  if (themeSwitchCleanupTimer) {
    clearTimeout(themeSwitchCleanupTimer);
    themeSwitchCleanupTimer = 0;
  }
  if (typeof window === "undefined") {
    clearThemeSwitchingClass();
    return;
  }
  const release = () => {
    themeSwitchCleanupTimer = 0;
    clearThemeSwitchingClass();
  };
  if (typeof window.requestAnimationFrame === "function" && delayMs <= 80) {
    window.requestAnimationFrame(() => {
      window.requestAnimationFrame(release);
    });
    themeSwitchCleanupTimer = setTimeout(release, 160);
    return;
  }
  themeSwitchCleanupTimer = setTimeout(release, delayMs);
}

function readSessionPreference() {
  try {
    const value = window.sessionStorage?.getItem?.(THEME_SESSION_KEY);
    return value === "light" || value === "dark" ? value : "";
  } catch {
    return "";
  }
}

function writeSessionPreference(value) {
  try {
    if (value === "light" || value === "dark") {
      window.sessionStorage?.setItem?.(THEME_SESSION_KEY, value);
    } else {
      window.sessionStorage?.removeItem?.(THEME_SESSION_KEY);
    }
  } catch {
    // sessionStorage is optional
  }
}

function readStoredPreference() {
  try {
    const value = window.localStorage.getItem(THEME_STORAGE_KEY);
    return THEME_CHOICES.includes(value) ? value : "system";
  } catch {
    return "system";
  }
}

function applyTheme({ holdSwitchClass = false } = {}) {
  if (typeof document === "undefined" || !document.documentElement) return;
  const dark = resolvedTheme.value === "dark";
  const nextTheme = dark ? "dark" : "light";
  const root = document.documentElement;
  const cl = root.classList;
  const prevTheme = root.dataset?.theme;
  const prevDark = typeof cl?.contains === "function" ? cl.contains("dark") : null;
  const themeChanged =
    (prevTheme === "light" || prevTheme === "dark")
      ? (prevTheme !== nextTheme || (prevDark !== null && prevDark !== dark))
      : (prevDark !== null && prevDark !== dark);

  applyingDomTheme = true;
  try {
    if ((themeChanged || holdSwitchClass) && cl && typeof cl.add === "function") {
      cl.add("theme-switching");
    }
    if (root.dataset && root.dataset.theme !== nextTheme) {
      root.dataset.theme = nextTheme;
    }
    if (cl && typeof cl.toggle === "function") {
      const hasContains = typeof cl.contains === "function";
      if (!hasContains || cl.contains("dark") !== dark) {
        cl.toggle("dark", dark);
      }
    }
    if (root.style) {
      root.style.colorScheme = nextTheme;
      root.style.backgroundColor = "";
    }
    if ((themeChanged || holdSwitchClass) && typeof window !== "undefined" && typeof window.getComputedStyle === "function") {
      void window.getComputedStyle(root).color;
    }
  } finally {
    applyingDomTheme = false;
  }
  if (themeChanged && !holdSwitchClass) {
    scheduleThemeSwitchingRelease();
  }
}

const resolvedTheme = computed(() =>
  preference.value === "system" ? (systemDark.value ? "dark" : "light") : preference.value,
);

function prefersReducedMotion() {
  return typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia("(prefers-reduced-motion: reduce)").matches
    : false;
}

function resolveRippleOrigin(originEvent) {
  if (typeof window === "undefined") return null;
  if (originEvent && typeof originEvent.clientX === "number" && typeof originEvent.clientY === "number" && (originEvent.clientX > 0 || originEvent.clientY > 0)) {
    return { x: originEvent.clientX, y: originEvent.clientY };
  }
  const target = originEvent?.currentTarget || originEvent?.target;
  if (target && typeof target.getBoundingClientRect === "function") {
    const rect = target.getBoundingClientRect();
    if (rect.width > 0 || rect.height > 0) {
      return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
    }
  }
  return { x: window.innerWidth - 64, y: 28 };
}

function applyThemeWithRipple(prevResolved, nextResolved, originEvent) {
  const canAnimate =
    Boolean(originEvent) &&
    prevResolved !== nextResolved &&
    typeof document !== "undefined" &&
    typeof document.startViewTransition === "function" &&
    typeof document.documentElement?.animate === "function" &&
    !prefersReducedMotion();

  if (!canAnimate) {
    applyTheme();
    return;
  }

  const origin = resolveRippleOrigin(originEvent);
  try {
    const transition = document.startViewTransition(() => {
      applyTheme({ holdSwitchClass: true });
    });
    scheduleThemeSwitchingRelease(640);
    if (transition && transition.finished && typeof transition.finished.finally === "function") {
      transition.finished.finally(() => {
        clearThemeSwitchingClass();
      });
    }
    if (transition && transition.ready && typeof transition.ready.then === "function") {
      transition.ready
        .then(() => {
          const x = origin?.x ?? window.innerWidth / 2;
          const y = origin?.y ?? window.innerHeight / 2;
          const maxRadius = Math.hypot(
            Math.max(x, window.innerWidth - x),
            Math.max(y, window.innerHeight - y),
          );
          document.documentElement.animate(
            {
              clipPath: [
                `circle(0px at ${x}px ${y}px)`,
                `circle(${Math.ceil(maxRadius)}px at ${x}px ${y}px)`,
              ],
            },
            {
              duration: 420,
              easing: "cubic-bezier(0.22, 1, 0.36, 1)",
              pseudoElement: "::view-transition-new(root)",
            },
          );
        })
        .catch(() => {
          // 静默降级：View Transition 被取消时不抛错
        });
    }
  } catch {
    applyTheme();
  }
}

function observeTheme() {
  if (
    typeof MutationObserver === "function" &&
    typeof document !== "undefined" &&
    document.documentElement &&
    !domSyncObserver
  ) {
    domSyncObserver = new MutationObserver((records) => {
      if (applyingDomTheme || !document.documentElement) return;
      const root = document.documentElement;
      for (const rec of records) {
        if (rec.attributeName === "class" && typeof root.classList?.contains === "function") {
          const domHasDark = root.classList.contains("dark");
          const expectedDark = resolvedTheme.value === "dark";
          if (domHasDark !== expectedDark) {
            preference.value = domHasDark ? "dark" : "light";
            tabLockedPreference = preference.value;
            writeSessionPreference(tabLockedPreference);
            applyTheme();
            return;
          }
        } else if (rec.attributeName === "data-theme") {
          const attr = typeof root.getAttribute === "function" ? root.getAttribute("data-theme") : root.dataset?.theme;
          if ((attr === "light" || attr === "dark") && attr !== resolvedTheme.value) {
            preference.value = attr;
            tabLockedPreference = attr;
            writeSessionPreference(tabLockedPreference);
            applyTheme();
            return;
          }
        }
      }
    });
    domSyncObserver.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["class", "data-theme"],
    });
  }
}

export function setTheme(value, originEvent = null) {
  if (!THEME_CHOICES.includes(value)) return;
  const prevResolved = resolvedTheme.value;
  preference.value = value;
  const nextResolved = resolvedTheme.value;
  tabLockedPreference = value === "light" || value === "dark" ? value : "";
  writeSessionPreference(tabLockedPreference);
  try { window.localStorage.setItem(THEME_STORAGE_KEY, value); } catch { /* storage is optional */ }
  applyThemeWithRipple(prevResolved, nextResolved, originEvent);
  observeTheme();
}

function onSystemThemeChange(event) {
  systemDark.value = Boolean(event.matches);
  if (preference.value === "system") applyTheme();
}

function onThemeStorage(event) {
  if (event?.storageArea && window.sessionStorage && event.storageArea === window.sessionStorage) return;
  if (event.key !== null && event.key !== THEME_STORAGE_KEY) return;
  if (tabLockedPreference === "light" || tabLockedPreference === "dark") return;
  preference.value = THEME_CHOICES.includes(event.newValue) ? event.newValue : "system";
  applyTheme();
}

export function disposeTheme() {
  clearThemeSwitchingClass();
  domSyncObserver?.disconnect();
  domSyncObserver = null;
  mediaQuery?.removeEventListener?.("change", onSystemThemeChange);
  mediaQuery = null;
  if (initialized) window.removeEventListener?.("storage", onThemeStorage);
  initialized = false;
}

if (import.meta.hot) import.meta.hot.dispose(disposeTheme);

export function initializeTheme() {
  if (initialized || typeof window === "undefined") return;
  initialized = true;
  const sessionPref = readSessionPreference();
  if (sessionPref) {
    preference.value = sessionPref;
    tabLockedPreference = sessionPref;
  } else {
    const stored = readStoredPreference();
    preference.value = stored;
    tabLockedPreference = stored === "light" || stored === "dark" ? stored : "";
    if (tabLockedPreference) writeSessionPreference(tabLockedPreference);
  }
  mediaQuery = window.matchMedia?.("(prefers-color-scheme: dark)");
  systemDark.value = Boolean(mediaQuery?.matches);
  mediaQuery?.addEventListener?.("change", onSystemThemeChange);
  window.addEventListener("storage", onThemeStorage);
  applyTheme();
  observeTheme();
}

export function useTheme() {
  initializeTheme();
  return { preference, resolvedTheme, setTheme };
}
