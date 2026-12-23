import { reactive } from "vue";

const HANDOFF_TTL_MS = 2200;

const state = reactive({
  accountId: null,
  label: "",
  role: "",
  sourceRect: null,
  createdAt: 0,
});

export function beginAccountSharedTransition({ accountId, label, role = "", sourceEl = null } = {}) {
  const id = Number(accountId);
  if (!Number.isFinite(id) || id <= 0) return;
  let sourceRect = null;
  if (sourceEl && typeof sourceEl.getBoundingClientRect === "function") {
    const r = sourceEl.getBoundingClientRect();
    if (r.width > 0 && r.height > 0) {
      sourceRect = { left: r.left, top: r.top, width: r.width, height: r.height };
    }
  }
  state.accountId = id;
  state.label = String(label || "").trim();
  state.role = String(role || "").trim();
  state.sourceRect = sourceRect;
  state.createdAt = Date.now();
}

export function consumeAccountSharedTransition(accountId) {
  const id = Number(accountId);
  if (!state.accountId || state.accountId !== id) return null;
  const expired = Date.now() - state.createdAt > HANDOFF_TTL_MS;
  const snapshot = expired
    ? null
    : {
        accountId: state.accountId,
        label: state.label,
        role: state.role,
        sourceRect: state.sourceRect,
      };
  state.accountId = null;
  state.label = "";
  state.role = "";
  state.sourceRect = null;
  state.createdAt = 0;
  return snapshot;
}

export function playSharedFlightGhost(sourceRect, targetEl, label) {
  if (typeof document === "undefined" || !sourceRect || !targetEl || typeof targetEl.getBoundingClientRect !== "function") {
    return;
  }
  if (typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
    return;
  }
  const targetRect = targetEl.getBoundingClientRect();
  if (targetRect.width <= 0 || targetRect.height <= 0) return;
  const ghost = document.createElement("div");
  ghost.className = "lg-shared-flight-ghost";
  ghost.setAttribute("aria-hidden", "true");
  ghost.textContent = String(label || "");
  ghost.style.left = `${Math.round(sourceRect.left)}px`;
  ghost.style.top = `${Math.round(sourceRect.top)}px`;
  document.body.appendChild(ghost);
  const dx = Math.round(targetRect.left - sourceRect.left);
  const dy = Math.round(targetRect.top - sourceRect.top);
  const cleanup = () => {
    if (ghost.parentNode) ghost.parentNode.removeChild(ghost);
  };
  if (typeof ghost.animate === "function") {
    const anim = ghost.animate(
      [
        { transform: "translate3d(0, 0, 0) scale(0.96)", opacity: 0.94 },
        { transform: `translate3d(${dx}px, ${dy}px, 0) scale(1.03)`, opacity: 0.98, offset: 0.72 },
        { transform: `translate3d(${dx}px, ${dy}px, 0) scale(1)`, opacity: 0 },
      ],
      { duration: 300, easing: "cubic-bezier(0.22, 1.12, 0.36, 1)", fill: "forwards" }
    );
    anim.onfinish = cleanup;
    anim.oncancel = cleanup;
  } else {
    setTimeout(cleanup, 320);
  }
}
