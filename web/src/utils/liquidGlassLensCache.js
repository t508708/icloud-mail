export const SDF_LENS_LUT_CACHE_MAX = 64;
export const SDF_LENS_IDLE_LRU_LIMIT = 64;
export const SDF_LENS_PRELOAD_TIMEOUT_MS = 2500;

const decodedLensImageUrls = new Set();
const inflightLensImageLoads = new Map();

export function isAsyncLensImageUrl(url) {
  if (typeof Image !== "function") return false;
  if (typeof url !== "string" || !url) return false;
  return !url.startsWith("data:") && !url.startsWith("blob:");
}

export function preloadLensImageUrl(url, timeoutMs = SDF_LENS_PRELOAD_TIMEOUT_MS) {
  if (!isAsyncLensImageUrl(url) || decodedLensImageUrls.has(url)) {
    return Promise.resolve(true);
  }
  const inflight = inflightLensImageLoads.get(url);
  if (inflight) return inflight;

  const promise = new Promise((resolve) => {
    let settled = false;
    let loadHandled = false;
    const finish = (ok) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (ok) decodedLensImageUrls.add(url);
      inflightLensImageLoads.delete(url);
      resolve(ok);
    };
    const timer = setTimeout(() => finish(false), Math.max(100, Number(timeoutMs) || SDF_LENS_PRELOAD_TIMEOUT_MS));
    timer?.unref?.();

    try {
      const img = new Image();
      const handleLoaded = () => {
        if (loadHandled || settled) return;
        loadHandled = true;
        if (typeof img.decode === "function") {
          Promise.resolve(img.decode()).then(() => finish(true), () => finish(false));
        } else {
          finish(true);
        }
      };
      img.decoding = "async";
      img.onload = handleLoaded;
      img.onerror = () => finish(false);
      img.src = url;
      if (img.complete && Number(img.naturalWidth) > 0) {
        handleLoaded();
      }
    } catch {
      finish(false);
    }
  });

  inflightLensImageLoads.set(url, promise);
  return promise;
}

export function initLensEntryReadiness(entry, urls, timeoutMs = SDF_LENS_PRELOAD_TIMEOUT_MS) {
  const asyncUrls = (Array.isArray(urls) ? urls : []).filter((u) => isAsyncLensImageUrl(u));
  entry._readyUrls = asyncUrls;
  entry._readyTimeoutMs = timeoutMs;
  if (asyncUrls.length === 0 || asyncUrls.every((u) => decodedLensImageUrls.has(u))) {
    entry.ready = true;
    entry._readyInFlight = false;
    return entry;
  }
  entry.ready = false;
  if (!entry._readyListeners) {
    entry._readyListeners = new Set();
  }
  if (entry._readyInFlight) {
    return entry;
  }
  entry._readyInFlight = true;
  const listeners = entry._readyListeners;
  Promise.all(asyncUrls.map((u) => preloadLensImageUrl(u, timeoutMs))).then((results) => {
    entry._readyInFlight = false;
    const allOk = results.every(Boolean);
    const pending = [...listeners];
    listeners.clear();
    if (allOk) {
      entry.ready = true;
      for (const item of pending) {
        try { item.onReady?.(entry); } catch { /* listener error isolated */ }
      }
      return;
    }
    entry.ready = false;
    for (const item of pending) {
      try { item.onFailure?.(entry); } catch { /* listener error isolated */ }
    }
  });
  return entry;
}

export function subscribeLensEntryReady(entry, callback, onFailure = null) {
  if (!entry || typeof callback !== "function") return () => {};
  if (entry.ready) {
    callback(entry);
    return () => {};
  }
  if (!entry._readyInFlight && Array.isArray(entry._readyUrls) && entry._readyUrls.length > 0) {
    initLensEntryReadiness(entry, entry._readyUrls, entry._readyTimeoutMs);
    if (entry.ready) {
      callback(entry);
      return () => {};
    }
  }
  if (!entry._readyListeners) {
    entry._readyListeners = new Set();
  }
  const listeners = entry._readyListeners;
  const item = { onReady: callback, onFailure: typeof onFailure === "function" ? onFailure : null };
  listeners.add(item);
  let cancelled = false;
  return () => {
    if (cancelled) return;
    cancelled = true;
    listeners.delete(item);
  };
}

export function ensureSdfDefsContainer(targetDoc, { svgId, svgNs, setAttrs }) {
  if (!targetDoc || !targetDoc.body) return null;
  let svg = targetDoc.getElementById?.(svgId) || null;
  if (!svg) {
    const mk = (tag) => (targetDoc.createElementNS ? targetDoc.createElementNS(svgNs, tag) : targetDoc.createElement(tag));
    svg = mk("svg");
    setAttrs(svg, { id: svgId, class: "lg-svg-defs", "aria-hidden": "true", width: "0", height: "0" });
    svg.appendChild(mk("defs"));
    targetDoc.body.appendChild(svg);
  }
  return svg.querySelector?.("defs") || svg.firstChild;
}

export function createBoundedLruMap(maxEntries, onEvict = null) {
  const cap = Number.isFinite(Number(maxEntries)) ? Math.max(0, Math.trunc(Number(maxEntries))) : 0;
  const store = new Map();
  return {
    get(key) {
      if (!store.has(key)) return undefined;
      const value = store.get(key);
      store.delete(key);
      store.set(key, value);
      return value;
    },
    take(key) {
      if (!store.has(key)) return undefined;
      const value = store.get(key);
      store.delete(key);
      return value;
    },
    set(key, value) {
      if (cap <= 0) {
        onEvict?.(value, key);
        return;
      }
      if (store.has(key)) store.delete(key);
      while (store.size >= cap) {
        const oldestKey = store.keys().next().value;
        if (oldestKey === undefined) break;
        const evicted = store.get(oldestKey);
        store.delete(oldestKey);
        onEvict?.(evicted, oldestKey);
      }
      store.set(key, value);
    },
    size: () => store.size,
    clear() {
      if (onEvict) {
        for (const [k, v] of store.entries()) onEvict(v, k);
      }
      store.clear();
    },
  };
}
