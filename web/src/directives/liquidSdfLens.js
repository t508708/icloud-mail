// Vue directive v-liquid-lens: Responsive Snell SDF displacement + feBlend(screen) binding with ResizeObserver + rAF batching
import {
  DEFAULT_GLASS_INTENSITY,
  GLASS_INTENSITY_CHANGE_EVENT,
  SDF_LENS_MAX_AREA_PX,
  SDF_LENS_PRESETS,
  detectLiquidLensCapability,
  getDefaultSdfLensRegistry,
  quantizeLensDimension,
  readRootGlassIntensity,
  resolveArchetypePreset,
  syncRootSdfCapabilityClass,
} from "../utils/liquidGlassSdfLens.js";
import {
  AUTO_LENS_QUANTIZE_STEP_PX,
  AUTO_LENS_SDF_MAX_AREA_PX,
  AUTO_LENS_SDF_MAX_HEIGHT_PX,
  AUTO_LENS_SDF_MAX_WIDTH_PX,
  evaluateLiveSdfSurfaceBudget,
} from "../utils/liquidGlassAutoMount.js";
import { getPerformanceTier } from "../composables/usePerformanceTier.js";
import { createViewportSurfaceCuller } from "../utils/liquidGlassViewportCuller.js";

const sharedDirectiveCullers = new WeakMap();
const sharedIntensityObservers = new WeakMap();

function observeRootIntensity(doc, onChange) {
  const Observer = doc?.defaultView?.MutationObserver || globalThis.MutationObserver;
  if (!doc?.documentElement || typeof Observer !== "function") return;
  let shared = sharedIntensityObservers.get(doc);
  if (!shared) {
    const listeners = new Set();
    const observer = new Observer(() => {
      for (const notify of listeners) notify();
    });
    observer.observe(doc.documentElement, { attributes: true, attributeFilter: ["data-lg-intensity"] });
    shared = { observer, listeners };
    sharedIntensityObservers.set(doc, shared);
  }
  shared.listeners.add(onChange);
  return () => {
    shared.listeners.delete(onChange);
    if (shared.listeners.size === 0) {
      shared.observer.disconnect();
      sharedIntensityObservers.delete(doc);
    }
  };
}

function getSharedDirectiveCuller(win) {
  if (!win || typeof win.IntersectionObserver !== "function") return null;
  let culler = sharedDirectiveCullers.get(win);
  if (!culler) {
    culler = createViewportSurfaceCuller({
      win,
      onVisibilityChange(changedEls) {
        for (let i = 0; i < changedEls.length; i += 1) {
          const el = changedEls[i];
          const state = el?.__lgSdfLensState;
          if (state && typeof state.onViewportChange === "function") {
            state.onViewportChange(culler.isOffscreen(el));
          }
        }
      },
    });
    sharedDirectiveCullers.set(win, culler);
  }
  return culler;
}

function normalizeBindingOptions(rawValue) {
  if (!rawValue || rawValue === true) {
    return { preset: "nav", disabled: false };
  }
  if (typeof rawValue === "string") {
    return { preset: SDF_LENS_PRESETS[rawValue] ? rawValue : "nav", disabled: false };
  }
  if (typeof rawValue === "object") {
    return {
      preset: rawValue.preset && SDF_LENS_PRESETS[rawValue.preset] ? rawValue.preset : "nav",
      scale: rawValue.scale,
      bezel: rawValue.bezel,
      radius: rawValue.radius,
      refractiveIndex: rawValue.refractiveIndex,
      specular: rawValue.specular,
      modeOverride: rawValue.modeOverride || "",
      priority: rawValue.priority || "",
      disabled: Boolean(rawValue.disabled),
      registry: rawValue.registry || null,
      capabilityEnv: rawValue.capabilityEnv || undefined,
      performanceTier: rawValue.performanceTier || "",
      maxAreaPx: rawValue.maxAreaPx,
      maxWidthPx: rawValue.maxWidthPx,
      maxHeightPx: rawValue.maxHeightPx,
      enforceBudget: rawValue.enforceBudget,
      scheduler: rawValue.scheduler || null,
      cancelScheduler: rawValue.cancelScheduler || null,
      ResizeObserverImpl: rawValue.ResizeObserverImpl || null,
      IntersectionObserverImpl: rawValue.IntersectionObserverImpl || null,
      viewportCulling: rawValue.viewportCulling,
    };
  }
  return { preset: "nav", disabled: false };
}

function areLensOptionsEqual(a, b) {
  if (a === b) return true;
  if (!a || !b) return false;
  return (
    a.preset === b.preset
    && a.scale === b.scale
    && a.bezel === b.bezel
    && a.radius === b.radius
    && a.refractiveIndex === b.refractiveIndex
    && a.specular === b.specular
    && a.modeOverride === b.modeOverride
    && a.priority === b.priority
    && a.disabled === b.disabled
    && a.registry === b.registry
    && a.capabilityEnv === b.capabilityEnv
    && a.performanceTier === b.performanceTier
    && a.maxAreaPx === b.maxAreaPx
    && a.maxWidthPx === b.maxWidthPx
    && a.maxHeightPx === b.maxHeightPx
    && a.enforceBudget === b.enforceBudget
  );
}

function measureElementBox(el, observerEntry) {
  if (observerEntry) {
    const borderBox = Array.isArray(observerEntry.borderBoxSize)
      ? observerEntry.borderBoxSize[0]
      : observerEntry.borderBoxSize;
    if (borderBox && borderBox.inlineSize > 0 && borderBox.blockSize > 0) {
      return { width: borderBox.inlineSize, height: borderBox.blockSize };
    }
    if (observerEntry.contentRect && observerEntry.contentRect.width > 0 && observerEntry.contentRect.height > 0) {
      return { width: observerEntry.contentRect.width, height: observerEntry.contentRect.height };
    }
  }
  if (typeof el.getBoundingClientRect === "function") {
    const rect = el.getBoundingClientRect();
    if (rect && rect.width > 0 && rect.height > 0) {
      return { width: rect.width, height: rect.height };
    }
  }
  return {
    width: Number(el.offsetWidth) || Number(el.clientWidth) || 320,
    height: Number(el.offsetHeight) || Number(el.clientHeight) || 120,
  };
}

function resolveComputedBorderRadius(el, explicitRadius, presetName) {
  if (Number.isFinite(Number(explicitRadius))) return Number(explicitRadius);
  if (typeof window !== "undefined" && typeof window.getComputedStyle === "function") {
    try {
      const parsed = parseFloat(window.getComputedStyle(el).borderTopLeftRadius || "");
      if (Number.isFinite(parsed) && parsed > 0) return parsed;
    } catch {
      // fall through to preset
    }
  }
  return resolveArchetypePreset(presetName).radius;
}

export function createLiquidLensDirective(defaultEnv) {
  function useFallback(state, mode) {
    releaseCurrentKey(state);
    state.activeMode = mode;
    state.el.style?.removeProperty?.("--lg-sdf-filter");
    state.el.setAttribute?.("data-lg-lens-mode", mode);
  }

  function syncElementLens(state, latestEntry) {
    const { el, options } = state;
    if (!el) return;

    if (el.isConnected === false) {
      releaseCurrentKey(state);
      el.style?.removeProperty?.("--lg-sdf-filter");
      return;
    }

    if (options.disabled) {
      useFallback(state, "disabled");
      return;
    }

    const env = options.capabilityEnv || defaultEnv;
    const doc = el.ownerDocument || env?.doc;
    const intensity = readRootGlassIntensity(doc) || DEFAULT_GLASS_INTENSITY;
    const detected = detectLiquidLensCapability({ ...env, doc });
    let activeMode = options.modeOverride || detected.mode;
    if (intensity === "solid") activeMode = "disabled";
    else if (intensity === "tinted" && options.modeOverride !== "chromium-sdf") activeMode = "gpu-glass";

    if (intensity === "solid") {
      syncRootSdfCapabilityClass(doc, { ...env, intensity });
    } else if (detected.engine === "blink" && detected.mode === "chromium-sdf") {
      // Unlocks the Chromium-only rich rim layer in liquid-glass.css
      // (html.lg-fx-sdf). Strictly gated on real Blink engine detection
      // so Lens Lab modeOverride="chromium-sdf" can never leak lg-fx-sdf
      // onto <html> in WebKit/iOS WebView (where mask-composite whites out).
      el.ownerDocument?.documentElement?.classList?.add?.("lg-fx-sdf");
    } else {
      el.ownerDocument?.documentElement?.classList?.remove?.("lg-fx-sdf");
    }

    if (activeMode !== "chromium-sdf") {
      useFallback(state, activeMode);
      return;
    }

    if (options.modeOverride !== "chromium-sdf" && state.culler?.isOffscreen(el)) {
      if (el.getAttribute?.("data-lg-offscreen") !== "1") el.setAttribute?.("data-lg-offscreen", "1");
      releaseCurrentKey(state);
      el.style?.removeProperty?.("--lg-sdf-filter");
      return;
    }
    if (el.hasAttribute?.("data-lg-offscreen")) el.removeAttribute?.("data-lg-offscreen");

    const box = measureElementBox(el, latestEntry);
    const enforceBudget = options.modeOverride !== "chromium-sdf" && (
      options.enforceBudget === true
      || defaultEnv?.enforceBudget === true
      || Boolean(options.performanceTier || defaultEnv?.performanceTier)
      || options.maxAreaPx !== undefined
      || defaultEnv?.maxAreaPx !== undefined
      || !defaultEnv
      || typeof document !== "undefined"
    );
    const registry = options.registry || getDefaultSdfLensRegistry();
    if (state.slotRegistry && state.slotRegistry !== registry) {
      state.slotRegistry.releaseSlot?.(el);
      state.slotRegistry = null;
    }
    if (enforceBudget) {
      const tier = options.performanceTier || defaultEnv?.performanceTier || getPerformanceTier();
      const isOverlay = options.preset === "panel" || options.preset === "modal" || options.preset === "cmdk";
      const isTopbar = options.preset === "topbar";
      const defaultArea = isOverlay ? 655_360 : (isTopbar ? 340_000 : Math.min(AUTO_LENS_SDF_MAX_AREA_PX, SDF_LENS_MAX_AREA_PX));
      const defaultMaxWidth = isOverlay ? 1440 : AUTO_LENS_SDF_MAX_WIDTH_PX;
      const defaultMaxHeight = isOverlay ? 980 : (isTopbar ? 132 : AUTO_LENS_SDF_MAX_HEIGHT_PX);
      const maxAreaPx = options.maxAreaPx ?? defaultEnv?.maxAreaPx ?? defaultArea;
      const maxWidthPx = options.maxWidthPx ?? defaultEnv?.maxWidthPx ?? defaultMaxWidth;
      const maxHeightPx = options.maxHeightPx ?? defaultEnv?.maxHeightPx ?? defaultMaxHeight;
      const budgetMode = evaluateLiveSdfSurfaceBudget({
        el,
        tier,
        width: box.width,
        height: box.height,
        maxAreaPx,
        maxWidthPx,
        maxHeightPx,
      });
      if (budgetMode !== "chromium-sdf") {
        useFallback(state, budgetMode);
        return;
      }
    }
    // Every live chromium-sdf path (including Lens Lab modeOverride) claims from the shared slot pool; explicit directive preempts auto-mounted slots.
    if (typeof registry.claimSlot === "function") {
      const claimed = registry.claimSlot(el, options.maxSdfCount, { preemptAuto: true });
      if (!claimed) {
        useFallback(state, "gpu-glass");
        return;
      }
      state.slotRegistry = registry;
    }

    const qW = quantizeLensDimension(box.width, AUTO_LENS_QUANTIZE_STEP_PX, 16, 16384);
    const qH = quantizeLensDimension(box.height, AUTO_LENS_QUANTIZE_STEP_PX, 16, 16384);
    const radius = Number.isFinite(Number(options.radius))
      ? Number(options.radius)
      : (state.cachedRadius !== null ? state.cachedRadius : (state.cachedRadius = resolveComputedBorderRadius(el, options.radius, options.preset)));
    const acquired = registry.acquire({
      preset: options.preset,
      width: qW,
      height: qH,
      scale: options.scale,
      bezel: options.bezel,
      radius,
      refractiveIndex: options.refractiveIndex,
      specular: options.specular,
    });

    // Case A: matches currently mounted key
    if (state.activeKey && state.activeKey === acquired.key && state.activeRegistry === registry && state.activeMode === "chromium-sdf") {
      state.lastQW = qW;
      state.lastQH = qH;
      registry.release(acquired.key);
      if (state.pendingKey) {
        state.mountSeq += 1;
        cancelPendingReady(state);
      }
      return;
    }

    // Case B: already waiting on whenReady decode for this exact key
    if (state.pendingKey && state.pendingKey === acquired.key && state.pendingRegistry === registry && acquired.ready === false) {
      registry.release(acquired.key);
      return;
    }

    // Case C: new candidate entry — bump monotonic sequence & cancel any stale pending decode
    state.mountSeq += 1;
    const seq = state.mountSeq;
    cancelPendingReady(state);

    const needsAsyncReady = acquired.ready === false && typeof registry.whenReady === "function";
    if (!needsAsyncReady) {
      const prevKey = state.activeKey;
      const prevRegistry = state.activeRegistry;
      state.lastQW = qW;
      state.lastQH = qH;
      state.activeKey = acquired.key;
      state.activeMode = "chromium-sdf";
      state.activeRegistry = registry;
      el.setAttribute?.("data-lg-lens-mode", "chromium-sdf");
      el.setAttribute?.("data-lg-lens-filter", acquired.filterId);
      el.setAttribute?.("data-lg-lens-scale", String(acquired.scale));
      el.style?.setProperty?.("--lg-sdf-filter", acquired.filterUrl);
      if (prevKey && (prevKey !== acquired.key || prevRegistry !== registry)) {
        prevRegistry?.release?.(prevKey);
      }
      return;
    }

    // Double-buffered async swap: keep previous SDF filter (or gpu-glass on first mount) until texture decode completes.
    state.pendingKey = acquired.key;
    state.pendingRegistry = registry;
    // Track the requested pipeline while the DOM displays the temporary GPU surface.
    state.activeMode = "chromium-sdf";
    if (!state.activeKey) {
      if (el.getAttribute?.("data-lg-lens-mode") !== "gpu-glass") {
        el.setAttribute?.("data-lg-lens-mode", "gpu-glass");
      }
    }

    let committedSync = false;
    const cancelFn = registry.whenReady(acquired, (readyEntry) => {
      if (state.mountSeq !== seq || state.pendingKey !== acquired.key || state.pendingRegistry !== registry) return;
      if (el.isConnected === false || el.__lgSdfLensState !== state || state.activeMode !== "chromium-sdf") {
        releaseCurrentKey(state);
        return;
      }
      const current = readRootGlassIntensity(el.ownerDocument || doc) || DEFAULT_GLASS_INTENSITY;
      if (current === "tinted" || current === "solid") {
        useFallback(state, current === "solid" ? "disabled" : "gpu-glass");
        return;
      }
      committedSync = true;
      const resolved = readyEntry || acquired;
      const prevKey = state.activeKey;
      const prevRegistry = state.activeRegistry;
      state.lastQW = qW;
      state.lastQH = qH;
      state.pendingKey = "";
      state.pendingRegistry = null;
      state.cancelPendingReady = null;
      state.activeKey = acquired.key;
      state.activeMode = "chromium-sdf";
      state.activeRegistry = registry;
      el.setAttribute?.("data-lg-lens-mode", "chromium-sdf");
      el.setAttribute?.("data-lg-lens-filter", resolved.filterId);
      el.setAttribute?.("data-lg-lens-scale", String(resolved.scale));
      el.style?.setProperty?.("--lg-sdf-filter", resolved.filterUrl);
      if (prevKey && (prevKey !== acquired.key || prevRegistry !== registry)) {
        prevRegistry?.release?.(prevKey);
      }
    }, () => {
      if (state.mountSeq !== seq || state.pendingKey !== acquired.key || state.pendingRegistry !== registry) return;
      state.pendingKey = "";
      state.pendingRegistry = null;
      state.cancelPendingReady = null;
      registry.release(acquired.key);
      if (!state.activeKey && state.slotRegistry) {
        state.slotRegistry.releaseSlot?.(el);
        state.slotRegistry = null;
      }
    });
    if (!committedSync && state.mountSeq === seq && state.pendingKey === acquired.key) {
      state.cancelPendingReady = typeof cancelFn === "function" ? cancelFn : null;
    }
  }

  function cancelPendingReady(state) {
    if (!state) return;
    if (typeof state.cancelPendingReady === "function") {
      try { state.cancelPendingReady(); } catch { /* ignore */ }
      state.cancelPendingReady = null;
    }
    if (state.pendingKey) {
      state.pendingRegistry?.release?.(state.pendingKey);
      state.pendingKey = "";
      state.pendingRegistry = null;
    }
  }

  function releaseCurrentKey(state, notifySlotRelease = true) {
    state.mountSeq = (state.mountSeq || 0) + 1;
    cancelPendingReady(state);
    if (state.activeKey && state.activeRegistry) {
      state.activeRegistry.release(state.activeKey);
      state.activeKey = "";
      state.activeRegistry = null;
    }
    const releasedSlot = Boolean(state.slotRegistry?.releaseSlot?.(state.el));
    state.slotRegistry = null;
    state.activeMode = "";
    state.lastQW = 0;
    state.lastQH = 0;
    state.el?.removeAttribute?.("data-lg-lens-filter");
    state.el?.removeAttribute?.("data-lg-lens-scale");
    state.el?.removeAttribute?.("data-lg-sdf-ready");
    if (releasedSlot && notifySlotRelease && typeof window !== "undefined" && typeof window.dispatchEvent === "function") {
      try {
        window.dispatchEvent(new CustomEvent("icloud:sdf-slot-released"));
      } catch {
        // ignore environments without CustomEvent
      }
    }
  }

  function scheduleSync(state, observerEntry = null) {
    state.pendingEntry = observerEntry || state.pendingEntry;
    if (state.frameHandle) return;
    const schedule = state.options.scheduler
      || (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function"
        ? window.requestAnimationFrame.bind(window)
        : (fn) => { fn(); return 0; });
    state.frameHandle = schedule(() => {
      state.frameHandle = 0;
      const entry = state.pendingEntry;
      state.pendingEntry = null;
      syncElementLens(state, entry);
    });
  }

  function cancelPending(state) {
    if (!state.frameHandle) return;
    const cancel = state.options.cancelScheduler
      || (typeof window !== "undefined" && typeof window.cancelAnimationFrame === "function"
        ? window.cancelAnimationFrame.bind(window)
        : null);
    if (cancel) cancel(state.frameHandle);
    state.frameHandle = 0;
  }

  return {
    mounted(el, binding) {
      if (!el) return;
      const options = normalizeBindingOptions(binding?.value);
      const hostWin = el.ownerDocument?.defaultView || (typeof window !== "undefined" ? window : null);
      const state = {
        el,
        hostWin,
        options,
        activeMode: "",
        activeKey: "",
        activeRegistry: null,
        pendingKey: "",
        pendingRegistry: null,
        cancelPendingReady: null,
        mountSeq: 0,
        lastQW: 0,
        lastQH: 0,
        cachedRadius: null,
        slotRegistry: null,
        observer: null,
        culler: null,
        ownsCuller: false,
        onViewportChange: null,
        onTierChange: null,
        frameHandle: 0,
        pendingEntry: null,
      };
      el.__lgSdfLensState = state;

      if (options.viewportCulling !== false) {
        state.onViewportChange = (isOff) => {
          if (el.isConnected === false || el.__lgSdfLensState !== state) return;
          if (state.options.modeOverride === "chromium-sdf") return;
          if (isOff) {
            el.setAttribute?.("data-lg-offscreen", "1");
            releaseCurrentKey(state);
            el.style?.removeProperty?.("--lg-sdf-filter");
          } else {
            el.removeAttribute?.("data-lg-offscreen");
            syncElementLens(state, null);
          }
        };
        if (options.IntersectionObserverImpl) {
          state.culler = createViewportSurfaceCuller({
            win: hostWin,
            IntersectionObserverImpl: options.IntersectionObserverImpl,
            onVisibilityChange(changedEls) {
              for (let i = 0; i < changedEls.length; i += 1) {
                if (changedEls[i] === el) state.onViewportChange(state.culler.isOffscreen(el));
              }
            },
          });
          state.ownsCuller = true;
        } else {
          state.culler = getSharedDirectiveCuller(hostWin);
        }
        state.culler?.observe?.(el);
      }

      syncElementLens(state, null);

      let lastIntensity = readRootGlassIntensity(el.ownerDocument) || DEFAULT_GLASS_INTENSITY;
      state.onIntensityChange = () => {
        // The synchronous preference event and the observer can report the same write.
        const intensity = readRootGlassIntensity(el.ownerDocument) || DEFAULT_GLASS_INTENSITY;
        if (intensity === lastIntensity) return;
        lastIntensity = intensity;
        cancelPending(state);
        syncRootSdfCapabilityClass(el.ownerDocument, state.options.capabilityEnv || defaultEnv);
        syncElementLens(state, null);
      };
      state.stopIntensityObserver = observeRootIntensity(el.ownerDocument, state.onIntensityChange);

      if (typeof hostWin?.addEventListener === "function") {
        state.onTierChange = (event) => {
          // setGlassIntensity also emits a compatibility perf event after the immediate sync.
          if (!event?.detail?.intensity || event.detail.tier) scheduleSync(state, null);
        };
        state.onLabToggle = (ev) => {
          if (ev?.detail?.open) {
            cancelPending(state);
            syncElementLens(state, null);
          } else {
            scheduleSync(state, null);
          }
        };
        hostWin.addEventListener("icloud:perf-tier-change", state.onTierChange);
        hostWin.addEventListener(GLASS_INTENSITY_CHANGE_EVENT, state.onIntensityChange);
        hostWin.addEventListener("icloud:lens-lab-toggle", state.onLabToggle);
      }

      const ObserverCtor = options.ResizeObserverImpl
        || (typeof ResizeObserver === "function" ? ResizeObserver : null);
      if (ObserverCtor) {
        state.observer = new ObserverCtor((entries) => {
          const entry = Array.isArray(entries) && entries.length > 0 ? entries[entries.length - 1] : null;
          if (entry && el.isConnected !== false && (state.activeKey || state.pendingKey)) {
            const box = measureElementBox(el, entry);
            const nextQW = quantizeLensDimension(box.width, AUTO_LENS_QUANTIZE_STEP_PX, 16, 16384);
            const nextQH = quantizeLensDimension(box.height, AUTO_LENS_QUANTIZE_STEP_PX, 16, 16384);
            if (nextQW === state.lastQW && nextQH === state.lastQH) {
              return;
            }
          }
          scheduleSync(state, entry);
        });
        state.observer.observe(el);
      }
    },
    updated(el, binding) {
      const state = el?.__lgSdfLensState;
      if (!state) return;
      const nextOptions = normalizeBindingOptions(binding?.value);
      if (areLensOptionsEqual(state.options, nextOptions)) return;
      if (state.options.radius !== nextOptions.radius || state.options.preset !== nextOptions.preset) {
        state.cachedRadius = null;
      }
      state.options = nextOptions;
      cancelPending(state);
      syncElementLens(state, null);
    },
    beforeUnmount(el) {
      const state = el?.__lgSdfLensState;
      if (!state) return;
      cancelPending(state);
      state.stopIntensityObserver?.();
      if (state.onTierChange && typeof state.hostWin?.removeEventListener === "function") {
        state.hostWin.removeEventListener("icloud:perf-tier-change", state.onTierChange);
        state.hostWin.removeEventListener(GLASS_INTENSITY_CHANGE_EVENT, state.onIntensityChange);
        if (state.onLabToggle) state.hostWin.removeEventListener("icloud:lens-lab-toggle", state.onLabToggle);
        state.onTierChange = null;
        state.onIntensityChange = null;
        state.onLabToggle = null;
      }
      state.observer?.disconnect?.();
      state.observer = null;
      if (state.culler) {
        if (state.ownsCuller) state.culler.destroy();
        else state.culler.unobserve(el);
        state.culler = null;
        state.ownsCuller = false;
      }
      state.onViewportChange = null;
      el.removeAttribute?.("data-lg-lens-dormant");
      el.removeAttribute?.("data-lg-offscreen");
      releaseCurrentKey(state);
      el.style?.removeProperty?.("--lg-sdf-filter");
      delete el.__lgSdfLensState;
    },
  };
}

export const vLiquidLens = createLiquidLensDirective();
export default vLiquidLens;
