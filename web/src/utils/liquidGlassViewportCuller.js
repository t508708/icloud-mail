// Shared IntersectionObserver viewport culler + single-pass DOM candidate collector & pure DOM helpers
const DEFAULT_ROOT_MARGIN = "280px 0px 280px 0px";
const VERTICAL_PREWARM_PX = 280;
const HORIZONTAL_PREWARM_PX = 120;

export function createViewportSurfaceCuller({
  win,
  IntersectionObserverImpl,
  rootMargin = DEFAULT_ROOT_MARGIN,
  onVisibilityChange,
} = {}) {
  const IOCtor = IntersectionObserverImpl
    || (win && typeof win.IntersectionObserver === "function" ? win.IntersectionObserver : null);

  if (typeof IOCtor !== "function") {
    return {
      isSupported: false,
      observe() {},
      unobserve() {},
      prune() {},
      isOffscreen: () => false,
      destroy() {},
    };
  }

  const observed = new Set();
  const offscreenSet = new Set();
  let observer = null;

  function isInitialRectOffscreen(el, initialRect) {
    const vh = Number(win?.innerHeight) || 0;
    if (vh <= 0) return false;
    const rect = initialRect ?? el.getBoundingClientRect?.();
    if (!rect) return false;
    const w = Number(rect.width) || 0;
    const h = Number(rect.height) || 0;
    if (w === 0 && h === 0) return false;
    const vw = Number(win?.innerWidth) || 1920;
    if (typeof rect.bottom === "number" && rect.bottom < -VERTICAL_PREWARM_PX) return true;
    if (typeof rect.top === "number" && rect.top > vh + VERTICAL_PREWARM_PX) return true;
    if (typeof rect.right === "number" && rect.right < -HORIZONTAL_PREWARM_PX) return true;
    if (typeof rect.left === "number" && rect.left > vw + HORIZONTAL_PREWARM_PX) return true;
    return false;
  }

  function applyOffscreenFlag(el, nextOff) {
    if (nextOff) {
      offscreenSet.add(el);
      if (el.getAttribute?.("data-lg-offscreen") !== "1") el.setAttribute?.("data-lg-offscreen", "1");
    } else {
      offscreenSet.delete(el);
      if (el.hasAttribute?.("data-lg-offscreen") || el.getAttribute?.("data-lg-offscreen") !== null) {
        el.removeAttribute?.("data-lg-offscreen");
      }
    }
  }

  function ensureObserver() {
    if (!observer) {
      observer = new IOCtor((entries) => {
        if (!Array.isArray(entries) || entries.length === 0) return;
        const changed = [];
        for (let i = 0; i < entries.length; i += 1) {
          const entry = entries[i];
          const target = entry?.target;
          if (!target || !observed.has(target)) continue;
          const rect = entry.boundingClientRect;
          const nextOff = !entry.isIntersecting && !(rect?.width === 0 && rect.height === 0);
          const prevOff = offscreenSet.has(target);
          applyOffscreenFlag(target, nextOff);
          if (nextOff !== prevOff) changed.push(target);
        }
        if (changed.length > 0 && typeof onVisibilityChange === "function") onVisibilityChange(changed);
      }, { root: null, rootMargin, threshold: 0 });
    }
    return observer;
  }

  function observe(el, initialRect) {
    if (!el || observed.has(el)) return;
    observed.add(el);
    if (isInitialRectOffscreen(el, initialRect)) applyOffscreenFlag(el, true);
    ensureObserver().observe(el);
  }

  function unobserve(el) {
    if (!el) return;
    if (observed.has(el)) {
      observed.delete(el);
      observer?.unobserve?.(el);
    }
    if (offscreenSet.has(el)) offscreenSet.delete(el);
    el.removeAttribute?.("data-lg-offscreen");
  }

  function prune(keepSet) {
    for (const el of [...observed]) {
      if (!keepSet || !keepSet.has(el)) unobserve(el);
    }
  }

  function destroy() {
    for (const el of offscreenSet) el.removeAttribute?.("data-lg-offscreen");
    observer?.disconnect?.();
    observer = null;
    observed.clear();
    offscreenSet.clear();
  }

  return { isSupported: true, observe, unobserve, prune, isOffscreen: (el) => offscreenSet.has(el), destroy };
}

export function collectAutoLensCandidates(bodyEl, selectorGroups, allSelector, isConnectedFn) {
  const candidateMap = new Map();
  if (!bodyEl || typeof bodyEl.querySelectorAll !== "function") return candidateMap;

  const allNodes = Array.from(bodyEl.querySelectorAll(allSelector) || []);
  if (allNodes.length === 0) return candidateMap;
  const canMatch = allNodes.some((n) => n && typeof n.matches === "function");

  if (canMatch) {
    const buckets = selectorGroups.map(() => []);
    for (let i = 0; i < allNodes.length; i += 1) {
      const node = allNodes[i];
      if (!node || node.__lgSdfLensState || !isConnectedFn(node)) continue;
      if (node.classList?.contains?.("lg-crystal-tray") || typeof node.matches !== "function") continue;
      for (let g = 0; g < selectorGroups.length; g += 1) {
        try {
          if (node.matches(selectorGroups[g].selector)) {
            buckets[g].push(node);
            break;
          }
        } catch { /* ignore invalid selector match */ }
      }
    }
    for (let g = 0; g < buckets.length; g += 1) {
      const cfg = selectorGroups[g];
      for (let j = 0; j < buckets[g].length; j += 1) {
        if (!candidateMap.has(buckets[g][j])) candidateMap.set(buckets[g][j], cfg);
      }
    }
    return candidateMap;
  }

  for (let g = 0; g < selectorGroups.length; g += 1) {
    const cfg = selectorGroups[g];
    for (const node of bodyEl.querySelectorAll(cfg.selector) || []) {
      if (!node || node.__lgSdfLensState || !isConnectedFn(node)) continue;
      if (node.classList?.contains?.("lg-crystal-tray")) continue;
      if (!candidateMap.has(node)) candidateMap.set(node, cfg);
    }
  }
  return candidateMap;
}

export function measureSurfaceBox(el, rect = el.getBoundingClientRect?.()) {
  if (rect && rect.width > 0 && rect.height > 0) return { width: rect.width, height: rect.height };
  return { width: Number(el.offsetWidth) || 0, height: Number(el.offsetHeight) || 0 };
}

export function measureResizeBox(el, entry) {
  if (entry) {
    const borderBox = Array.isArray(entry.borderBoxSize) ? entry.borderBoxSize[0] : entry.borderBoxSize;
    if (borderBox && borderBox.inlineSize >= 0 && borderBox.blockSize >= 0) {
      return { width: borderBox.inlineSize, height: borderBox.blockSize };
    }
    if (entry.contentRect && entry.contentRect.width >= 0 && entry.contentRect.height >= 0) {
      return { width: entry.contentRect.width, height: entry.contentRect.height };
    }
  }
  return measureSurfaceBox(el);
}

export function resolveSurfaceRadius(el, win, fallbackRadius) {
  if (win && typeof win.getComputedStyle === "function") {
    try {
      const parsed = parseFloat(win.getComputedStyle(el).borderTopLeftRadius || "");
      if (Number.isFinite(parsed) && parsed >= 0) return parsed;
    } catch { /* ignore style lookup failure */ }
  }
  return fallbackRadius;
}

export function nodeHasAnyClass(node, classNames) {
  const cls = node?.classList;
  if (typeof cls?.contains === "function") return classNames.some((name) => cls.contains(name));
  const raw = typeof node?.className === "string" ? node.className : String(node?.getAttribute?.("class") || "");
  if (!raw) return false;
  const tokens = raw.split(/\s+/);
  return classNames.some((name) => tokens.includes(name));
}

export function createModalTransitionHandler({ win, modalClasses, isStatic, refresh }) {
  const wrappers = ["el-overlay-dialog", "el-message-box__wrapper", "el-drawer__container"];
  let active = null;
  let timer = 0;
  function clearActiveMorph() {
    if (timer) win?.clearTimeout?.(timer);
    timer = 0;
    active?.removeAttribute?.("data-lg-morph-chroma");
    active = null;
  }
  function onModalTransition(ev) {
    if (ev.type === "transitionrun" && ev.propertyName && ev.propertyName !== "opacity" && ev.propertyName !== "transform") return;
    let surface = ev.target;
    if (!surface?.classList) return;
    if (surface.classList.contains("el-overlay") || surface.classList.contains("cmdk-backdrop")) {
      surface = surface.firstElementChild;
    }
    if (nodeHasAnyClass(surface, wrappers)) {
      surface = surface.firstElementChild;
    }
    if (!nodeHasAnyClass(surface, modalClasses) || surface.isConnected === false || surface.__lgSdfLensState) return;
    if (ev.type === "animationstart" && !isStatic()) {
      const previous = active;
      clearActiveMorph();
      if (previous && previous !== surface) refresh(previous);
      active = surface;
      surface.setAttribute?.("data-lg-morph-chroma", "active");
      timer = win?.setTimeout?.(() => {
        clearActiveMorph();
        refresh(surface);
      }, 240);
    }
    refresh(surface);
  }
  return { onModalTransition, clearActiveMorph };
}

export function hasOuterGlassAncestor(el, candidateSet, stopNode, outerContainerClasses) {
  let cur = el?.parentElement || el?.parentNode || null;
  while (cur && cur !== stopNode) {
    if (cur.classList?.contains?.("lg-crystal-tray")) {
      cur = cur.parentElement || cur.parentNode || null;
      continue;
    }
    if (cur.__lgSdfLensState || candidateSet.has(cur)) return true;
    const mode = cur.getAttribute?.("data-lg-lens-mode");
    if (mode === "chromium-sdf" || mode === "gpu-glass") return true;
    if (nodeHasAnyClass(cur, outerContainerClasses)) return true;
    cur = cur.parentElement || cur.parentNode || null;
  }
  return false;
}

export function writeSdfSurfaceAttributes(el, group, entry) {
  el.setAttribute?.("data-lg-lens-auto", group);
  el.setAttribute?.("data-lg-lens-mode", "chromium-sdf");
  el.setAttribute?.("data-lg-lens-filter", entry.filterId);
  el.setAttribute?.("data-lg-lens-scale", String(entry.scale));
  el.style?.setProperty?.("--lg-sdf-filter", entry.filterUrl);
}

export function createFocalMutationFilter({ allFocalSelector, allFocalClassSet, scrollNoiseSelector, isManaged }) {
  function hasElement(nodes) {
    for (let i = 0; i < nodes.length; i += 1) {
      const node = nodes[i];
      if (node && (node.nodeType === 1 || node.nodeType === undefined)) return true;
    }
    return false;
  }

  function nodeTouchesFocalSurface(node) {
    if (!node || (node.nodeType !== 1 && node.nodeType !== undefined)) return false;
    if (isManaged(node) || node.__lgSdfLensState) return true;
    const rawCls = typeof node.className === "string" ? node.className : String(node.getAttribute?.("class") || "");
    if (rawCls && (rawCls.includes("river-item") || rawCls.includes("mobile-record") || rawCls.includes("telemetry-pill"))) {
      return false;
    }
    if (/^(?:TR|TH|TD|TBODY|THEAD|TFOOT)$/i.test(node.tagName)) return false;
    if (typeof node.matches === "function") {
      try { if (node.matches(allFocalSelector)) return true; } catch { /* fallback */ }
    }
    if (typeof node.querySelector === "function") {
      try { if (node.querySelector(allFocalSelector)) return true; } catch { /* fallback */ }
    }
    if (rawCls) {
      for (const token of rawCls.split(/\s+/)) {
        if (token && allFocalClassSet.has(token)) return true;
      }
    }
    return false;
  }

  return function hasRelevantFocalMutation(mutations) {
    if (!Array.isArray(mutations) || mutations.length === 0) return true;
    for (let i = 0; i < mutations.length; i += 1) {
      const m = mutations[i];
      const added = m?.addedNodes || [];
      const removed = m?.removedNodes || [];
      if (!hasElement(added) && !hasElement(removed)) continue;
      const target = m?.target;
      if (target && typeof target.closest === "function") {
        try { if (target.closest(scrollNoiseSelector)) continue; } catch { /* ignore */ }
      }
      for (let j = 0; j < added.length; j += 1) if (nodeTouchesFocalSurface(added[j])) return true;
      for (let j = 0; j < removed.length; j += 1) if (nodeTouchesFocalSurface(removed[j])) return true;
    }
    return false;
  };
}
