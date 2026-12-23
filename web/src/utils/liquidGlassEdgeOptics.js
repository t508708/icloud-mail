import { resolveMobileOpticalProfile } from "./liquidGlassMobileProfile.js";
// Shared Glass Edge Optics (Highlight Arc Presets + Chromatic Dispersion Tables & Downgrade Controller)
export const EDGE_OPTICS_CHOICES = Object.freeze(["subtle", "standard", "vivid"]);
export const DEFAULT_EDGE_OPTICS = "standard";
export const CHROMA_MODE_CHOICES = Object.freeze(["real", "sim", "off"]);
export const SDF_LENS_PILLOW_DOME_KAPPA = 0.86;

const clampNum = (val, min, max) => Math.min(max, Math.max(min, val));

export function evaluateRoundedBoxSdf(px, py, halfW, halfH, radius) {
  const r = clampNum(Number(radius) || 0, 0, Math.min(halfW, halfH));
  const bx = Math.max(0, halfW - r);
  const by = Math.max(0, halfH - r);
  const ax = Math.abs(px) - bx;
  const ay = Math.abs(py) - by;
  const mx = Math.max(ax, 0);
  const my = Math.max(ay, 0);
  const outLen = Math.hypot(mx, my);
  const distance = outLen + Math.min(Math.max(ax, ay), 0) - r;

  const sx = px > 0 ? 1 : (px < 0 ? -1 : 0);
  const sy = py > 0 ? 1 : (py < 0 ? -1 : 0);
  let nx = 0, ny = 0;
  if (outLen > 1e-6) { nx = (sx * mx) / outLen; ny = (sy * my) / outLen; }
  else if (ax > ay) nx = sx;
  else if (ay > ax) ny = sy;
  else if (sx !== 0 || sy !== 0) { const inv = 1 / Math.hypot(sx || 1, sy || 1); nx = sx * inv; ny = sy * inv; }
  return { distance, nx, ny };
}

export function evaluatePillowMeniscusNormal(px, py, halfW, halfH, nx, ny, u) {
  if (u >= 1) return { mx: nx, my: ny };
  const domeWeight = 0.5 * (1 + Math.cos(Math.PI * clampNum(u, 0, 1)));
  const sw = Math.max(1, halfW), sh = Math.max(1, halfH);
  const wingX = Math.min(sw, Math.max(28, sh * 2.15)), wingY = Math.min(sh, Math.max(28, sw * 2.15));
  const fx = Math.max(0, sw - wingX), fy = Math.max(0, sh - wingY);
  const tx = Math.abs(px) > fx ? clampNum((Math.abs(px) - fx) / Math.max(1, wingX), 0, 1) : 0;
  const ty = Math.abs(py) > fy ? clampNum((Math.abs(py) - fy) / Math.max(1, wingY), 0, 1) : 0;
  const xi = tx > 0 ? Math.sign(px) * tx * tx * (3 - 2 * tx) : 0;
  const eta = ty > 0 ? Math.sign(py) * ty * ty * (3 - 2 * ty) : 0;
  const rawX = nx + SDF_LENS_PILLOW_DOME_KAPPA * xi * domeWeight * Math.abs(ny);
  const rawY = ny + SDF_LENS_PILLOW_DOME_KAPPA * eta * domeWeight * Math.abs(nx);
  const mag = Math.hypot(rawX, rawY);
  return mag <= 1e-6 ? { mx: nx, my: ny } : { mx: rawX / mag, my: rawY / mag };
}

// Physical dispersion ratios per edge-optics tier, glass intensity, and surface role:
// - card (KPI / masthead / focal cards): refined physical RGB micro-dispersion across all 3 tiers (never magenta/neon bloom; solid stays > 0)
// - topbar: bounded <= 0.025 to preserve R3 zero bottom chromatic ghost-line guarantee
// - overlay (modal / drawer): applied ONLY inside the outer bezel ring via dual-zone mask (center text zone stays pure anti-bleed blur)
const DESKTOP_DISPERSION_TABLE = Object.freeze({
  subtle: Object.freeze({
    clear: Object.freeze({ card: 0.032, topbar: 0.012, overlay: 0.016 }),
    tinted: Object.freeze({ card: 0.024, topbar: 0.009, overlay: 0.012 }),
    solid: Object.freeze({ card: 0.012, topbar: 0.006, overlay: 0.008 }),
  }),
  standard: Object.freeze({
    clear: Object.freeze({ card: 0.048, topbar: 0.018, overlay: 0.024 }),
    tinted: Object.freeze({ card: 0.036, topbar: 0.014, overlay: 0.018 }),
    solid: Object.freeze({ card: 0.018, topbar: 0.010, overlay: 0.012 }),
  }),
  vivid: Object.freeze({
    clear: Object.freeze({ card: 0.066, topbar: 0.024, overlay: 0.034 }),
    tinted: Object.freeze({ card: 0.050, topbar: 0.019, overlay: 0.025 }),
    solid: Object.freeze({ card: 0.026, topbar: 0.014, overlay: 0.017 }),
  }),
});

const MOBILE_DISPERSION_TABLE = Object.freeze({
  subtle: Object.freeze({
    clear: Object.freeze({ card: 0.024, topbar: 0.009, overlay: 0.012 }),
    tinted: Object.freeze({ card: 0.018, topbar: 0.007, overlay: 0.009 }),
    solid: Object.freeze({ card: 0.009, topbar: 0.005, overlay: 0.006 }),
  }),
  standard: Object.freeze({
    clear: Object.freeze({ card: 0.036, topbar: 0.014, overlay: 0.018 }),
    tinted: Object.freeze({ card: 0.026, topbar: 0.011, overlay: 0.014 }),
    solid: Object.freeze({ card: 0.014, topbar: 0.008, overlay: 0.009 }),
  }),
  vivid: Object.freeze({
    clear: Object.freeze({ card: 0.052, topbar: 0.019, overlay: 0.026 }),
    tinted: Object.freeze({ card: 0.038, topbar: 0.015, overlay: 0.020 }),
    solid: Object.freeze({ card: 0.020, topbar: 0.011, overlay: 0.013 }),
  }),
});

export function resolveEdgeOpticsLevel(rawLevel, targetDoc) {
  if (EDGE_OPTICS_CHOICES.includes(rawLevel)) return rawLevel;
  const domVal = targetDoc?.documentElement?.getAttribute?.("data-lg-edge-optics");
  if (EDGE_OPTICS_CHOICES.includes(domVal)) return domVal;
  return DEFAULT_EDGE_OPTICS;
}

export function computeOpticalDispersion({
  intensity = "tinted",
  isTopbar = false,
  isDrawer = false,
  isOverlay = false,
  isMobile = false,
  edgeOptics = DEFAULT_EDGE_OPTICS,
  chromaMode = "real",
  morph = false,
} = {}) {
  if (chromaMode === "sim" || chromaMode === "off") return 0;
  const level = EDGE_OPTICS_CHOICES.includes(edgeOptics) ? edgeOptics : DEFAULT_EDGE_OPTICS;
  const tierKey = intensity === "clear" || intensity === "solid" ? intensity : "tinted";
  const role = isTopbar ? "topbar" : (isDrawer || isOverlay ? "overlay" : "card");
  const table = isMobile ? MOBILE_DISPERSION_TABLE : DESKTOP_DISPERSION_TABLE;
  const baseDisp = table[level][tierKey][role] || 0;
  if (baseDisp <= 0) return 0;
  const morphFactor = morph ? (intensity === "clear" && !isMobile ? 1.55 : 1.45) : 1;
  const maxDisp = isDrawer || isOverlay ? (morph ? 0.095 : 0.068) : (isTopbar ? 0.025 : (isMobile ? 0.16 : 0.18));
  return Math.min(maxDisp, Math.round(baseDisp * morphFactor * 10000) / 10000);
}

export function resolveChromaMode({ doc, intensity, tier, capability } = {}) {
  const targetDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const rootEl = targetDoc?.documentElement;
  const effectiveTier = tier || rootEl?.getAttribute?.("data-lg-quality") || "high";
  if (effectiveTier === "lite") return "sim";
  if (capability) {
    if (capability.engine === "blink" && capability.mode === "chromium-sdf") return "real";
    if (capability.mode === "optical-fallback") return "sim";
    return "off";
  }
  if (rootEl?.classList?.contains?.("lg-fx-sdf")) return "real";
  if (rootEl?.classList?.contains?.("lg-fx-optical")) return "sim";
  return "off";
}

export function syncRootChromaMode(doc, opts = {}) {
  const targetDoc = doc !== undefined ? doc : (typeof document !== "undefined" ? document : null);
  const rootEl = targetDoc?.documentElement;
  const mode = resolveChromaMode({ ...opts, doc: targetDoc });
  if (rootEl) {
    rootEl.setAttribute?.("data-lg-chroma-mode", mode);
    if (!EDGE_OPTICS_CHOICES.includes(rootEl.getAttribute?.("data-lg-edge-optics"))) {
      rootEl.setAttribute?.("data-lg-edge-optics", DEFAULT_EDGE_OPTICS);
    }
  }
  return mode;
}

export function resolveIntensityOpticalProfile(rawIntensity, presetName = "card", opts = {}) {
  const intensity = rawIntensity === "clear" || rawIntensity === "solid" ? rawIntensity : "tinted";
  const isTopbar = presetName === "topbar", isDrawer = presetName === "drawer";
  const isOverlay = presetName === "modal" || presetName === "cmdk";
  const isDark = Boolean(opts?.isDark);
  const edgeOptics = EDGE_OPTICS_CHOICES.includes(opts?.edgeOptics) ? opts.edgeOptics : DEFAULT_EDGE_OPTICS;
  const chromaMode = CHROMA_MODE_CHOICES.includes(opts?.chromaMode) ? opts.chromaMode : "real";
  const morph = Boolean(opts?.morph);
  const dispersion = computeOpticalDispersion({ intensity, isTopbar, isDrawer, isOverlay, isMobile: Boolean(opts?.isMobile), edgeOptics, chromaMode, morph });
  if (opts?.isMobile) return resolveMobileOpticalProfile(intensity, isTopbar, isDrawer, isOverlay, { dispersion, isDark });

  // Tutorial Layer 3 directional screen specular gain (crystal-clear glass highlights so zero-blur interiors stay unmistakably glass).
  const specBase = intensity === "clear"
    ? (isDark ? 0.64 : 0.78)
    : (intensity === "solid" ? (isDark ? 0.46 : 0.58) : (isDark ? 0.56 : 0.70));
  const specularGain = Number((isTopbar ? specBase * 1.06 : (isDrawer || isOverlay ? specBase * 0.94 : specBase)).toFixed(2));

  // Crystal-Clarity Single-Zone Optical Pipeline (zero center resampling + crisp bezel Snell refraction):
  // - clear & tinted cards/panels/sidebar run at preBlur=[0, 0] with 0.000px center passthrough (differentiated via CSS glass glaze, bezel refraction & specular);
  // - solid cards/panels/sidebar stay at ultra-light 1.4px velvet frost (never opaque fog);
  // - dualZone remains false across desktop profiles for silky 60fps scrolling.
  if (intensity === "clear") {
    if (isTopbar) {
      return { intensity, scaleFactor: 1.16, dispersion, specularGain, dualZone: false, preBlur: [1.0, 0.9], centerBlur: [1.0, 0.9], edgeBlur: [1.0, 0.9], coreBlur: [1.0, 0.9] };
    }
    if (isDrawer || isOverlay) {
      const cBlur = isDrawer ? [2.2, 2.2] : [2.6, 2.6];
      return { intensity, scaleFactor: 1.06, dispersion, specularGain, dualZone: false, preBlur: cBlur, centerBlur: cBlur, edgeBlur: cBlur, coreBlur: cBlur };
    }
    return { intensity, scaleFactor: 1.18, dispersion, specularGain, dualZone: false, preBlur: [0, 0], centerBlur: [0, 0], edgeBlur: [0, 0], coreBlur: [0, 0] };
  }

  if (intensity === "solid") {
    if (isTopbar) {
      return { intensity, scaleFactor: 0.96, dispersion, specularGain, dualZone: false, preBlur: [3.0, 2.6], centerBlur: [3.0, 2.6], edgeBlur: [3.0, 2.6], coreBlur: [3.0, 2.6] };
    }
    if (isDrawer || isOverlay) {
      const cBlur = isDrawer ? [5.2, 5.2] : [5.6, 5.6];
      return { intensity, scaleFactor: 0.82, dispersion, specularGain, dualZone: false, preBlur: cBlur, centerBlur: cBlur, edgeBlur: cBlur, coreBlur: cBlur };
    }
    // Light velvet frost (1.1px) + crisp refraction + distinct tint separation (never heavy fog).
    return { intensity, scaleFactor: 0.86, dispersion, specularGain, dualZone: false, preBlur: [1.1, 1.1], centerBlur: [1.1, 1.1], edgeBlur: [1.1, 1.1], coreBlur: [1.1, 1.1] };
  }

  // Default Standard ('tinted') tier: 0px crystal center passthrough + refined narrow-bezel refraction + directional screen specular.
  if (isTopbar) {
    return { intensity: "tinted", scaleFactor: 1.06, dispersion, specularGain, dualZone: false, preBlur: [1.6, 1.4], centerBlur: [1.6, 1.4], edgeBlur: [1.6, 1.4], coreBlur: [1.6, 1.4] };
  }
  if (isDrawer || isOverlay) {
    const cBlur = isDrawer ? [3.4, 3.4] : [3.8, 3.8];
    return { intensity: "tinted", scaleFactor: 0.94, dispersion, specularGain, dualZone: false, preBlur: cBlur, centerBlur: cBlur, edgeBlur: cBlur, coreBlur: cBlur };
  }
  return { intensity: "tinted", scaleFactor: 1.04, dispersion, specularGain, dualZone: false, preBlur: [0, 0], centerBlur: [0, 0], edgeBlur: [0, 0], coreBlur: [0, 0] };
}

// Exact 256-entry SVG feComponentTransfer type="table" lookup matching 8-bit PNG codes 0..255:
// Neutral code 128 (128/255 = 0.50196, flat interior) maps strictly to 0 so card centers pass
// untouched through baseSource with 0.000px sub-pixel resampling shift, while every non-neutral
// bezel code (0..127 and 129..255) maps to 1 so mask transitions never inject an inner slope
// reversal inside the refractive rim.
export const BEZEL_MASK_TABLE_ARRAY = Object.freeze(
  Array.from({ length: 256 }, (_, code) => (code === 128 ? 0 : 1)),
);
export const BEZEL_MASK_TABLE_VALUES = BEZEL_MASK_TABLE_ARRAY.join(" ");

export function evaluateBezelMaskTable(u) {
  const clamped = Math.min(1, Math.max(0, Number(u) || 0));
  const pos = clamped * 255;
  const i0 = Math.min(255, Math.floor(pos));
  const i1 = Math.min(255, i0 + 1);
  const t = pos - i0;
  return BEZEL_MASK_TABLE_ARRAY[i0] * (1 - t) + BEZEL_MASK_TABLE_ARRAY[i1] * t;
}

// Compute tight monotonic upper bounds for blue-channel scaleB and green-channel dynamicScale,
// jointly accounting for continuous LUT downward slope on the actual encoded mapBezel, 8-bit PNG
// quantization rounding steps AND bezel-mask composite effective displacement across pixel-center
// (+0.5) and edge (0) lattices on +/- edges, bilinear texture-to-screen magnification step
// (mapWidth/width, mapHeight/height), and chromatic dispersion (1 + dispersion).
const MONOTONIC_CEILING_CACHE_MAX = 96;
const monotonicCeilingCache = new Map();

export function computeMonotonicScaleCeiling(lut, bezel, maxRadialDisplacement, dispersion = 0, sampling = null) {
  const safeBezel = Math.max(1e-6, Number(bezel) || 18);
  const safeMax = Number(maxRadialDisplacement) || 0;
  const disp = Math.max(0, Number(dispersion) || 0);
  if (!lut || lut.length < 2 || safeMax <= 1e-6) {
    return { maxScaleB: Infinity, maxDynamicScale: Infinity, maxContinuousSlope: 0, maxQuantizedCodeDrop: 0, texStep: 1 };
  }
  const width = Number(sampling?.width) || 0;
  const height = Number(sampling?.height) || 0;
  const mapWidth = Number(sampling?.mapWidth) || width;
  const mapHeight = Number(sampling?.mapHeight) || height;
  const stepX = width > 0 && mapWidth > 0 ? mapWidth / width : 1;
  const stepY = height > 0 && mapHeight > 0 ? mapHeight / height : 1;
  const texStep = Math.max(1e-6, stepX, stepY);
  const sRad = sampling?.radius !== undefined ? Number(sampling.radius) : -1;
  const sBez = sampling?.bezel !== undefined ? Number(sampling.bezel) : -1;
  const cacheKey = `${safeBezel}|${safeMax.toFixed(4)}|${disp}|${texStep.toFixed(4)}|${lut.length}|${lut[0]?.toFixed(4)}|${lut[lut.length >> 1]?.toFixed(4)}|${lut[lut.length >> 2]?.toFixed(4)}|${width}|${height}|${mapWidth}|${mapHeight}|${sRad}|${sBez}|${sampling?.preset || ""}`;
  const cached = monotonicCeilingCache.get(cacheKey);
  if (cached) return cached;
  const samples = lut.length - 1;
  const dd = safeBezel / samples;
  let maxContinuousSlope = 0;
  for (let i = 0; i < samples; i += 1) {
    const slope = (lut[i] - lut[i + 1]) / dd;
    if (slope > maxContinuousSlope) maxContinuousSlope = slope;
  }
  const sampleLut = (u) => {
    if (u >= 1) return 0;
    const scaled = Math.min(1, Math.max(0, u)) * samples;
    const i0 = Math.min(samples, Math.floor(scaled));
    const i1 = Math.min(samples, i0 + 1);
    return lut[i0] * (1 - (scaled - i0)) + lut[i1] * (scaled - i0);
  };
  const maskedEffOffset = (codeFloat) => evaluateBezelMaskTable(codeFloat / 255) * (codeFloat - 127.5);
  let maxQuantizedCodeDrop = 0;
  let maxMaskedScreenDrop = 0;
  const maxPx = Math.ceil(safeBezel) + 1;
  for (const offset of [0.5, 0]) {
    for (const sign of [1, -1]) {
      const codes = [];
      for (let px = 0; px <= maxPx; px += 1) {
        const d = px + offset;
        const dispPx = d < safeBezel ? sampleLut(d / safeBezel) : 0;
        const code = dispPx === 0 ? 128 : Math.min(255, Math.max(0, Math.round(128 + sign * (dispPx / safeMax) * 127)));
        codes.push(code);
        if (px > 0) {
          const prevCode = codes[px - 1];
          const rawDrop = sign > 0 ? (prevCode - code) : (code - prevCode);
          if (rawDrop > maxQuantizedCodeDrop) maxQuantizedCodeDrop = rawDrop;
          const maskedDrop = sign > 0
            ? (maskedEffOffset(prevCode) - maskedEffOffset(code))
            : (maskedEffOffset(code) - maskedEffOffset(prevCode));
          if (maskedDrop > maxQuantizedCodeDrop) maxQuantizedCodeDrop = maskedDrop;
        }
      }
      // Also verify bilinear-magnified screen steps across the actual map->screen lattice
      if (texStep < 0.9999) {
        const screenSpan = Math.ceil(safeBezel / texStep) + 2;
        const sampleCodeBilinear = (mCoord) => {
          const clamped = Math.min(codes.length - 1, Math.max(0, mCoord));
          const i0 = Math.floor(clamped);
          const i1 = Math.min(codes.length - 1, i0 + 1);
          const t = clamped - i0;
          return codes[i0] * (1 - t) + codes[i1] * t;
        };
        let prevEff = null;
        for (let sx = 0; sx <= screenSpan; sx += 1) {
          const c = sampleCodeBilinear((sx + offset) * texStep);
          const eff = maskedEffOffset(c);
          if (prevEff !== null) {
            const drop = sign > 0 ? (prevEff - eff) : (eff - prevEff);
            if (drop > maxMaskedScreenDrop) maxMaskedScreenDrop = drop;
          }
          prevEff = eff;
        }
      }
    }
  }
  let max2dScreenDrop = 0;
  const has2dGeometry = mapWidth >= 4 && mapHeight >= 4 && sampling?.radius !== undefined;
  if (has2dGeometry) {
    const mW = Math.max(4, Math.round(mapWidth));
    const mH = Math.max(4, Math.round(mapHeight));
    const sW = width > 0 ? width : mW;
    const sH = height > 0 ? height : mH;
    const halfW = mW * 0.5;
    const halfH = mH * 0.5;
    const mapBezel = Math.max(1e-6, Number(sampling?.bezel) || safeBezel);
    const mapRadius = clampNum(Number(sampling.radius) || 0, 0, Math.min(halfW, halfH));
    const normalRadius = Math.min(Math.min(halfW, halfH), Math.max(mapRadius, mapBezel));
    const useSmoothNormal = normalRadius > mapRadius + 1e-6;
    const isDrawer = sampling?.preset === "drawer";
    const cornerW = Math.min(Math.ceil(mW / 2), Math.ceil(mapBezel + normalRadius) + 3);
    const baseCornerH = Math.ceil(mapBezel + normalRadius) + 3;
    const cornerH = Math.min(Math.ceil(mH / 2), isDrawer ? Math.max(baseCornerH, Math.ceil(mapBezel * 1.85) + 3) : baseCornerH);
    const cellCount = cornerW * cornerH;

    // 4-quadrant symmetric 8-bit displacement code buffers (TL=(rPos,gPos), TR=(rNeg,gPos), BL=(rPos,gNeg), BR=(rNeg,gNeg)).
    const rPos = new Uint8Array(cellCount);
    const rNeg = new Uint8Array(cellCount);
    const gPos = new Uint8Array(cellCount);
    const gNeg = new Uint8Array(cellCount);
    const rPosTop = isDrawer ? new Uint8Array(cellCount) : rPos;
    const rNegTop = isDrawer ? new Uint8Array(cellCount) : rNeg;
    const gPosTop = isDrawer ? new Uint8Array(cellCount) : gPos;
    const invSafeMax127 = 127 / safeMax;
    const drawerZEnd = mapBezel * 1.15;
    const drawerFSpan = Math.max(10, mapBezel * 0.65);

    for (let iy = 0; iy < cornerH; iy += 1) {
      const yPosTop = iy + 0.5;
      const py = yPosTop - halfH;
      const yPosBot = mH - 1 - iy + 0.5;
      let topFadeTop = 1;
      let topFadeBot = 1;
      if (isDrawer) {
        const tT = clampNum((yPosTop - drawerZEnd) / drawerFSpan, 0, 1);
        topFadeTop = tT * tT * (3 - 2 * tT);
        const tB = clampNum((yPosBot - drawerZEnd) / drawerFSpan, 0, 1);
        topFadeBot = tB * tB * (3 - 2 * tB);
      }
      const rowOff = iy * cornerW;
      for (let ix = 0; ix < cornerW; ix += 1) {
        const px = ix + 0.5 - halfW;
        const sdf = evaluateRoundedBoxSdf(px, py, halfW, halfH, mapRadius);
        const distanceFromSide = -sdf.distance;
        const idx = rowOff + ix;
        if (distanceFromSide < mapBezel) {
          const normU = distanceFromSide >= 0 ? distanceFromSide / mapBezel : 0;
          const radialDisp = distanceFromSide >= 0 ? sampleLut(normU) : lut[0] * Math.exp(-sdf.distance / 1.8);
          let nx = sdf.nx;
          let ny = sdf.ny;
          if (useSmoothNormal) {
            const sn = evaluateRoundedBoxSdf(px, py, halfW, halfH, normalRadius);
            nx = sn.nx;
            ny = sn.ny;
          }
          const { mx, my } = evaluatePillowMeniscusNormal(px, py, halfW, halfH, nx, ny, normU);
          const dxBase = -mx * radialDisp;
          const dyBase = -my * radialDisp;
          const dxBot = dxBase * topFadeBot;
          const dyBot = dyBase * topFadeBot;
          if (dxBot === 0 && dyBot === 0) {
            rPos[idx] = 128; rNeg[idx] = 128; gPos[idx] = 128; gNeg[idx] = 128;
          } else {
            const qx = dxBot * invSafeMax127;
            const qy = dyBot * invSafeMax127;
            rPos[idx] = clampNum(Math.round(128 + qx), 0, 255);
            rNeg[idx] = clampNum(Math.round(128 - qx), 0, 255);
            gPos[idx] = clampNum(Math.round(128 + qy), 0, 255);
            gNeg[idx] = clampNum(Math.round(128 - qy), 0, 255);
          }
          if (isDrawer) {
            const dxTop = dxBase * topFadeTop;
            const dyTop = dyBase * topFadeTop;
            if (dxTop === 0 && dyTop === 0) {
              rPosTop[idx] = 128; rNegTop[idx] = 128; gPosTop[idx] = 128;
            } else {
              const qxT = dxTop * invSafeMax127;
              const qyT = dyTop * invSafeMax127;
              rPosTop[idx] = clampNum(Math.round(128 + qxT), 0, 255);
              rNegTop[idx] = clampNum(Math.round(128 - qxT), 0, 255);
              gPosTop[idx] = clampNum(Math.round(128 + qyT), 0, 255);
            }
          }
        } else {
          rPos[idx] = 128; rNeg[idx] = 128; gPos[idx] = 128; gNeg[idx] = 128;
          if (isDrawer) { rPosTop[idx] = 128; rNegTop[idx] = 128; gPosTop[idx] = 128; }
        }
      }
    }

    // Precompute screen-to-corner bilinear lookup indices for exact screen-lattice scanning.
    const scW = Math.min(Math.ceil(sW / 2), Math.max(2, Math.floor((cornerW - 1) * (sW / mW))));
    const scH = Math.min(Math.ceil(sH / 2), Math.max(2, Math.floor((cornerH - 1) * (sH / mH))));
    const x0Arr = new Int32Array(scW);
    const x1Arr = new Int32Array(scW);
    const fxArr = new Float64Array(scW);
    for (let sx = 0; sx < scW; sx += 1) {
      const u = clampNum(((sx + 0.5) / sW) * mW - 0.5, 0, cornerW - 1);
      const x0 = Math.floor(u);
      x0Arr[sx] = x0;
      x1Arr[sx] = Math.min(cornerW - 1, x0 + 1);
      fxArr[sx] = u - x0;
    }
    const y0Arr = new Int32Array(scH);
    const y1Arr = new Int32Array(scH);
    const fyArr = new Float64Array(scH);
    for (let sy = 0; sy < scH; sy += 1) {
      const v = clampNum(((sy + 0.5) / sH) * mH - 0.5, 0, cornerH - 1);
      const y0 = Math.floor(v);
      y0Arr[sy] = y0 * cornerW;
      y1Arr[sy] = Math.min(cornerH - 1, y0 + 1) * cornerW;
      fyArr[sy] = v - y0;
    }

    const scanQuadrant = (rGrid, gGrid, reverseX, reverseY) => {
      // Single pass per quadrant tracking both horizontal (prevX) and vertical (prevYRow) neighbor drops.
      const prevEffY = new Float64Array(scW);
      const prevRawY = new Float64Array(scW);
      for (let yi = 0; yi < scH; yi += 1) {
        const sy = reverseY ? (scH - 1 - yi) : yi;
        const row0 = y0Arr[sy];
        const row1 = y1Arr[sy];
        const fy = fyArr[sy];
        const oneMinusFy = 1 - fy;
        let prevEffX = 0;
        let prevRawX = 0;
        for (let xi = 0; xi < scW; xi += 1) {
          const sx = reverseX ? (scW - 1 - xi) : xi;
          const x0 = x0Arr[sx];
          const x1 = x1Arr[sx];
          const fx = fxArr[sx];
          const oneMinusFx = 1 - fx;
          const i00 = row0 + x0;
          const i10 = row0 + x1;
          const i01 = row1 + x0;
          const i11 = row1 + x1;
          const rVal = (rGrid[i00] * oneMinusFx + rGrid[i10] * fx) * oneMinusFy
            + (rGrid[i01] * oneMinusFx + rGrid[i11] * fx) * fy;
          const gVal = (gGrid[i00] * oneMinusFx + gGrid[i10] * fx) * oneMinusFy
            + (gGrid[i01] * oneMinusFx + gGrid[i11] * fx) * fy;
          // Exact identity for 256-entry table (0 at code 128, 1 elsewhere): evaluateBezelMaskTable(c/255) === min(1, |c - 128|)
          const alpha2d = Math.min(1, Math.abs(rVal - 128) + Math.abs(gVal - 128));
          const effX = alpha2d * (rVal - 127.5);
          const effY = alpha2d * (gVal - 127.5);
          if (xi > 0) {
            const dropX = prevEffX - effX;
            if (dropX > max2dScreenDrop) max2dScreenDrop = dropX;
            const rawDropX = prevRawX - rVal;
            if (rawDropX > max2dScreenDrop) max2dScreenDrop = rawDropX;
          }
          if (yi > 0) {
            const dropY = prevEffY[xi] - effY;
            if (dropY > max2dScreenDrop) max2dScreenDrop = dropY;
            const rawDropY = prevRawY[xi] - gVal;
            if (rawDropY > max2dScreenDrop) max2dScreenDrop = rawDropY;
          }
          prevEffX = effX;
          prevRawX = rVal;
          prevEffY[xi] = effY;
          prevRawY[xi] = gVal;
        }
      }
    };

    // Scan all 4 quadrants: TL (+,+), TR (-,+), BL (+,-), BR (-,-)
    scanQuadrant(rPosTop, gPosTop, false, false);
    scanQuadrant(rNegTop, gPosTop, true, false);
    scanQuadrant(rPos, gNeg, false, true);
    scanQuadrant(rNeg, gNeg, true, true);
  }

  const baseDynamicScale = safeMax * 2;
  const maxScaleBContinuous = maxContinuousSlope > 1e-6 ? (0.985 / (maxContinuousSlope * texStep)) * baseDynamicScale : Infinity;
  const effectiveCodeDrop = Math.max(maxQuantizedCodeDrop * texStep, maxMaskedScreenDrop, max2dScreenDrop);
  let maxScaleBQuantized = effectiveCodeDrop > 0 ? Math.floor((255 / effectiveCodeDrop) * 100) / 100 : Infinity;
  while (Number.isFinite(maxScaleBQuantized) && maxScaleBQuantized > 0 && maxScaleBQuantized * effectiveCodeDrop >= 255 - 1e-6) {
    maxScaleBQuantized = Math.max(0, Math.round((maxScaleBQuantized - 0.01) * 100) / 100);
  }
  const rawMaxScaleB = Math.min(maxScaleBContinuous, maxScaleBQuantized);
  const maxScaleB = Number.isFinite(rawMaxScaleB) ? Math.floor(rawMaxScaleB * 100) / 100 : Infinity;
  let maxDynamicScale = Number.isFinite(maxScaleB) ? Math.floor((maxScaleB / (1 + disp)) * 100) / 100 : Infinity;
  while (Number.isFinite(maxDynamicScale) && maxDynamicScale > 0 && Math.round(maxDynamicScale * (1 + disp) * 100) / 100 > maxScaleB) {
    maxDynamicScale = Math.round((maxDynamicScale - 0.01) * 100) / 100;
  }
  const result = { maxScaleB, maxDynamicScale, maxContinuousSlope, maxQuantizedCodeDrop, max2dScreenDrop, texStep };
  if (monotonicCeilingCache.size >= MONOTONIC_CEILING_CACHE_MAX) {
    monotonicCeilingCache.delete(monotonicCeilingCache.keys().next().value);
  }
  monotonicCeilingCache.set(cacheKey, result);
  return result;
}
