export function isMobilePresentationContext(targetDoc) {
  const doc = targetDoc || (typeof document !== "undefined" ? document : null);
  const w = Number((doc?.defaultView || (typeof window !== "undefined" ? window : null))?.innerWidth);
  return Number.isFinite(w) && w > 0 && w <= 900;
}

export function resolveMobileOpticalProfile(intensity, isTopbar, isDrawer, isOverlay, opts = {}) {
  const dispersion = Number.isFinite(Number(opts?.dispersion)) ? Number(opts.dispersion) : 0;
  const isDark = Boolean(opts?.isDark);
  const specBase = intensity === "clear"
    ? (isDark ? 0.56 : 0.68)
    : (intensity === "solid" ? (isDark ? 0.38 : 0.48) : (isDark ? 0.48 : 0.60));
  const specularGain = Number((isTopbar ? specBase * 1.04 : (isDrawer || isOverlay ? specBase * 0.92 : specBase)).toFixed(2));

  // Mobile crystal-clarity single-zone profiles (dualZone: false saves GPU convolution passes):
  // Replaces heavy 18.5-27.5px frost with airy, readable translucency while keeping clean bezel refraction.
  if (intensity === "clear") {
    if (isTopbar) {
      return { intensity, scaleFactor: 1.28, dispersion, specularGain, dualZone: false, preBlur: [2.5, 2.0], centerBlur: [2.5, 2.0], edgeBlur: [2.5, 2.0], coreBlur: [2.5, 2.0] };
    }
    if (isDrawer || isOverlay) {
      return { intensity, scaleFactor: isDrawer ? 1.00 : 1.04, dispersion, specularGain, dualZone: false, preBlur: [5.5, 5.5], centerBlur: [5.5, 5.5], edgeBlur: [5.5, 5.5], coreBlur: [5.5, 5.5] };
    }
    return { intensity, scaleFactor: 1.24, dispersion, specularGain, dualZone: false, preBlur: [0, 0], centerBlur: [0, 0], edgeBlur: [0, 0], coreBlur: [0, 0] };
  }
  if (intensity === "solid") {
    if (isTopbar) {
      return { intensity, scaleFactor: 0.96, dispersion, specularGain, dualZone: false, preBlur: [5.8, 4.8], centerBlur: [5.8, 4.8], edgeBlur: [5.8, 4.8], coreBlur: [5.8, 4.8] };
    }
    if (isDrawer || isOverlay) {
      return { intensity, scaleFactor: 0.76, dispersion, specularGain, dualZone: false, preBlur: [10.0, 10.0], centerBlur: [10.0, 10.0], edgeBlur: [10.0, 10.0], coreBlur: [10.0, 10.0] };
    }
    return { intensity, scaleFactor: 0.86, dispersion, specularGain, dualZone: false, preBlur: [1.6, 1.6], centerBlur: [1.6, 1.6], edgeBlur: [1.6, 1.6], coreBlur: [1.6, 1.6] };
  }
  if (isTopbar) {
    return { intensity: "tinted", scaleFactor: 1.14, dispersion, specularGain, dualZone: false, preBlur: [4.0, 3.2], centerBlur: [4.0, 3.2], edgeBlur: [4.0, 3.2], coreBlur: [4.0, 3.2] };
  }
  if (isDrawer || isOverlay) {
    return { intensity: "tinted", scaleFactor: isDrawer ? 0.88 : 0.90, dispersion, specularGain, dualZone: false, preBlur: [7.5, 7.5], centerBlur: [7.5, 7.5], edgeBlur: [7.5, 7.5], coreBlur: [7.5, 7.5] };
  }
  return { intensity: "tinted", scaleFactor: 1.06, dispersion, specularGain, dualZone: false, preBlur: [0.4, 0.4], centerBlur: [0.4, 0.4], edgeBlur: [0.4, 0.4], coreBlur: [0.4, 0.4] };
}
