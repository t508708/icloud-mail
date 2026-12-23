// TransitionGroup still owns entry and exit. Batch the vertical move reads
// before any writes so each row doesn't force a separate style calculation.
const previous = new WeakMap();
const animations = new WeakMap();
const motionState = new WeakMap();

function stateFor(list) {
  if (motionState.has(list)) return motionState.get(list);
  const win = list.ownerDocument.defaultView;
  const state = { style: null, lastInsert: -Infinity };
  const invalidate = () => { state.style = null; };
  const resize = win.ResizeObserver ? new win.ResizeObserver(invalidate) : null;
  const theme = win.MutationObserver ? new win.MutationObserver(invalidate) : null;
  resize?.observe(list);
  theme?.observe(list.ownerDocument.documentElement, { attributes: true, attributeFilter: ["class", "data-theme", "data-lg-quality", "data-lg-intensity", "style"] });
  win.addEventListener?.("resize", invalidate);
  state.destroy = () => { resize?.disconnect(); theme?.disconnect(); win.removeEventListener?.("resize", invalidate); };
  motionState.set(list, state);
  return state;
}

function stopMove(row) {
  animations.get(row)?.cancel();
  animations.delete(row);
}

export const vRiverMove = {
  mounted: stateFor,
  beforeUpdate(list, { value, oldValue }) {
    previous.delete(list);
    if (value === oldValue || !list.animate) return;
    const state = stateFor(list);
    const oldIds = new Set((oldValue || []).map((item) => item.uid));
    const inserted = (value || []).filter((item) => !oldIds.has(item.uid)).length;
    const now = Date.now();
    const lowFrequency = now - state.lastInsert >= 350;
    if (inserted) state.lastInsert = now;
    if (inserted !== 1 || !lowFrequency) {
      for (const row of list.children) stopMove(row);
      return;
    }
    const win = list.ownerDocument.defaultView;
    if (win.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
      for (const row of list.children) stopMove(row);
      return;
    }
    const positions = new Map();
    const top = list.getBoundingClientRect().top;
    for (const row of list.children) {
      positions.set(row, row.getBoundingClientRect().top - top);
    }
    previous.set(list, positions);
    for (const row of positions.keys()) stopMove(row);
  },
  updated(list) {
    const positions = previous.get(list);
    if (!positions) return;
    previous.delete(list);
    const top = list.getBoundingClientRect().top;
    const moves = [];
    for (const row of list.children) {
      if (!positions.has(row) || row.classList.contains("lg-stream-leave-active")) continue;
      const dy = positions.get(row) - (row.getBoundingClientRect().top - top);
      if (dy) moves.push([row, dy]);
    }
    if (!moves.length) return;
    const win = list.ownerDocument.defaultView;
    const state = stateFor(list);
    if (!state.style) {
      const style = win.getComputedStyle(list);
      const duration = style.getPropertyValue("--lg-dur-stream").trim();
      const spring = style.getPropertyValue("--lg-ease-spring").trim();
      state.style = {
        ms: parseFloat(duration) * (duration.endsWith("ms") ? 1 : 1000),
        easing: win.CSS?.supports?.("animation-timing-function", spring)
          ? spring : style.getPropertyValue("--lg-ease-spring-fallback").trim() || "ease-out",
      };
    }
    const { ms, easing } = state.style;
    if (!Number.isFinite(ms) || ms <= 0) return;
    for (const [row, dy] of moves) {
      animations.set(row, row.animate([
        { transform: `translateY(${dy}px)` },
        { transform: "translateY(0)" },
      ], { duration: ms, easing }));
    }
  },
  beforeUnmount(list) {
    motionState.get(list)?.destroy();
    motionState.delete(list);
    previous.delete(list);
    for (const row of list.children) stopMove(row);
  },
};
