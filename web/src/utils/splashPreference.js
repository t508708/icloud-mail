export const SPLASH_ENABLED_STORAGE_KEY = "icloud-admin-splash-enabled";
export const SPLASH_SHOWN_SESSION_KEY = "icloud-admin-splash-shown-v1";
export const SPLASH_PREFERENCE_EVENT = "icloud:splash-preference-change";
export const SPLASH_DURATION_MS = 760;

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
    // Ignore storage quota or private browsing errors.
  }
}

export function isSplashEnabled() {
  if (typeof window === "undefined") return true;
  const raw = readStorage(window.localStorage, SPLASH_ENABLED_STORAGE_KEY);
  if (raw === null || raw === "") return true;
  return raw !== "0" && raw !== "false" && raw !== "off";
}

export function setSplashEnabled(enabled) {
  const next = Boolean(enabled);
  if (typeof window !== "undefined") {
    writeStorage(window.localStorage, SPLASH_ENABLED_STORAGE_KEY, next ? "1" : "0");
    window.dispatchEvent(new CustomEvent(SPLASH_PREFERENCE_EVENT, { detail: { enabled: next } }));
  }
  return next;
}

export function hasSplashPlayedThisSession() {
  if (typeof window === "undefined") return false;
  return readStorage(window.sessionStorage, SPLASH_SHOWN_SESSION_KEY) === "1";
}

export function markSplashPlayedThisSession() {
  if (typeof window === "undefined") return;
  writeStorage(window.sessionStorage, SPLASH_SHOWN_SESSION_KEY, "1");
}

export function shouldAutoPlaySplash() {
  if (typeof window === "undefined") return false;
  if (!isSplashEnabled()) return false;
  if (hasSplashPlayedThisSession()) return false;
  return true;
}
