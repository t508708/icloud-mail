export const SPLASH_TRIGGER_EVENT = "icloud:login-transition-splash";
export const SPLASH_ADMIN_READY_EVENT = "icloud:admin-ready-for-splash";
export const SPLASH_LOGIN_READY_EVENT = "icloud:login-ready-for-splash";
export const SPLASH_CANCEL_EVENT = "icloud:cancel-transition-splash";

export const SPLASH_MIN_DURATION_MS = 950;
export const SPLASH_LOGOUT_MIN_DURATION_MS = 750;
export const SPLASH_MAX_DURATION_MS = 3200;

let splashSeq = 0;
let pendingSplash = null;
let activeSplash = null;

function dispatchSplashEvent(eventName, detail) {
  if (typeof window === "undefined" || typeof window.dispatchEvent !== "function") {
    return;
  }
  const EventCtor =
    typeof globalThis.CustomEvent === "function"
      ? globalThis.CustomEvent
      : window.CustomEvent;
  if (typeof EventCtor !== "function") {
    return;
  }
  window.dispatchEvent(new EventCtor(eventName, { detail }));
}

export function triggerTransitionSplash(mode, detail = {}) {
  const normalizedMode = mode === "logout" ? "logout" : "login";
  const safeDetail = detail && typeof detail === "object" ? detail : {};
  const token = ++splashSeq;
  const triggeredAt = Date.now();
  const minDurationMs =
    normalizedMode === "logout"
      ? SPLASH_LOGOUT_MIN_DURATION_MS
      : SPLASH_MIN_DURATION_MS;
  const payload = {
    ...safeDetail,
    mode: normalizedMode,
    token,
    username: typeof safeDetail.username === "string" ? safeDetail.username : "",
    source: typeof safeDetail.source === "string" ? safeDetail.source : "",
    triggeredAt,
    minDurationMs,
  };
  pendingSplash = payload;
  activeSplash = payload;
  dispatchSplashEvent(SPLASH_TRIGGER_EVENT, payload);
  return payload;
}

export function triggerLoginTransitionSplash(detail = {}) {
  return triggerTransitionSplash("login", detail);
}

export function triggerLogoutTransitionSplash(detail = {}) {
  return triggerTransitionSplash("logout", detail);
}

export function consumePendingTransitionSplash() {
  const payload = pendingSplash;
  pendingSplash = null;
  return payload;
}

export const consumePendingLoginSplash = consumePendingTransitionSplash;

export function getActiveTransitionSplash() {
  return activeSplash;
}

export function notifyAdminReadyForSplash(detail = {}) {
  const safeDetail = detail && typeof detail === "object" ? detail : {};
  const eventToken = Number(safeDetail.token);
  const payload = {
    ...safeDetail,
    mode: "login",
    readyAt: Date.now(),
  };
  if (
    activeSplash?.mode === "login" &&
    (!Number.isFinite(eventToken) || eventToken <= 0 || eventToken === activeSplash.token)
  ) {
    activeSplash = null;
  }
  dispatchSplashEvent(SPLASH_ADMIN_READY_EVENT, payload);
  return payload;
}

export function notifyLoginReadyForSplash(detail = {}) {
  const safeDetail = detail && typeof detail === "object" ? detail : {};
  const eventToken = Number(safeDetail.token);
  const payload = {
    ...safeDetail,
    mode: "logout",
    readyAt: Date.now(),
  };
  if (
    activeSplash?.mode === "logout" &&
    (!Number.isFinite(eventToken) || eventToken <= 0 || eventToken === activeSplash.token)
  ) {
    activeSplash = null;
  }
  dispatchSplashEvent(SPLASH_LOGIN_READY_EVENT, payload);
  return payload;
}

export function cancelTransitionSplash(reason = "", options = {}) {
  const opts =
    reason && typeof reason === "object"
      ? reason
      : options && typeof options === "object"
        ? options
        : {};
  const normalizedReason =
    typeof reason === "string"
      ? reason
      : typeof opts.reason === "string"
        ? opts.reason
        : String(opts.reason || "");
  const rawToken = Number(opts.token);
  const expectedToken = Number.isFinite(rawToken) && rawToken > 0 ? rawToken : 0;

  if (expectedToken > 0) {
    const currentToken = activeSplash?.token || pendingSplash?.token || 0;
    if (currentToken > 0 && currentToken !== expectedToken) {
      return null;
    }
    if (pendingSplash?.token === expectedToken) {
      pendingSplash = null;
    }
    if (activeSplash?.token === expectedToken) {
      activeSplash = null;
    }
  } else {
    pendingSplash = null;
    activeSplash = null;
  }

  const payload = {
    reason: normalizedReason,
    ...(expectedToken > 0 ? { token: expectedToken } : {}),
    cancelledAt: Date.now(),
  };
  dispatchSplashEvent(SPLASH_CANCEL_EVENT, payload);
  return payload;
}
