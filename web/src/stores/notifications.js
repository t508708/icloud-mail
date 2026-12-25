import { computed, reactive } from "vue";

const state = reactive({
  pendingApprovalCount: 0,
  alertCount: 0,
  initialized: false,
  ringing: false,
  badgePopping: false,
  ringSeq: 0,
  lastHeadline: "",
});

let ringTimer = null;
let popTimer = null;

function prefersReducedMotion() {
  return typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia("(prefers-reduced-motion: reduce)").matches
    : false;
}

function triggerOneShotRing() {
  state.ringSeq += 1;
  if (prefersReducedMotion()) return;
  if (ringTimer) clearTimeout(ringTimer);
  if (popTimer) clearTimeout(popTimer);
  state.ringing = false;
  state.badgePopping = false;
  const start = () => {
    state.ringing = true;
    state.badgePopping = true;
    ringTimer = setTimeout(() => {
      state.ringing = false;
      ringTimer = null;
    }, 560);
    popTimer = setTimeout(() => {
      state.badgePopping = false;
      popTimer = null;
    }, 380);
  };
  if (typeof requestAnimationFrame === "function") {
    requestAnimationFrame(start);
  } else {
    start();
  }
}

export function setPendingApprovalNotificationCount(nextCount, headline = "") {
  const safe = Math.max(0, Number(nextCount) || 0);
  const prevTotal = state.pendingApprovalCount + state.alertCount;
  state.pendingApprovalCount = safe;
  if (headline) state.lastHeadline = String(headline);
  const nextTotal = state.pendingApprovalCount + state.alertCount;
  if (state.initialized && nextTotal > prevTotal) {
    triggerOneShotRing();
  }
  state.initialized = true;
}

export function pushNotificationAlert(headline = "", delta = 1) {
  const safeDelta = Math.max(1, Number(delta) || 1);
  state.alertCount += safeDelta;
  if (headline) state.lastHeadline = String(headline);
  state.initialized = true;
  triggerOneShotRing();
}

export function clearNotificationAlerts() {
  state.alertCount = 0;
}

export function resetNotificationStore() {
  if (ringTimer) {
    clearTimeout(ringTimer);
    ringTimer = null;
  }
  if (popTimer) {
    clearTimeout(popTimer);
    popTimer = null;
  }
  state.pendingApprovalCount = 0;
  state.alertCount = 0;
  state.initialized = false;
  state.ringing = false;
  state.badgePopping = false;
  state.lastHeadline = "";
}

export function useNotificationStore() {
  const totalCount = computed(() => state.pendingApprovalCount + state.alertCount);
  return {
    state,
    totalCount,
    setPendingApprovalNotificationCount,
    pushNotificationAlert,
    clearNotificationAlerts,
    resetNotificationStore,
  };
}
