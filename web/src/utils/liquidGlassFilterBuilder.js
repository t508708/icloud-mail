// Dual-Zone Spatial Defocus + Chromatic Dispersion + Topbar Meniscus Lip SVG Filter Builder
import { BEZEL_MASK_TABLE_VALUES } from "./liquidGlassEdgeOptics.js";

const SVG_NS = "http://www.w3.org/2000/svg";
const XLINK_NS = "http://www.w3.org/1999/xlink";

const round2 = (v) => {
  const r = Math.round(v * 100) / 100;
  return r === 0 ? 0 : r;
};

function setAttrs(el, attrs) {
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, String(v));
  }
}

export function buildDualZoneSdfFilterElement({
  targetDoc,
  filterId,
  presetName,
  width,
  height,
  dynamicScale,
  maxMonotonicScaleB,
  optical,
  rendered,
}) {
  const mk = (tag, attrs) => {
    const n = targetDoc.createElementNS
      ? targetDoc.createElementNS(SVG_NS, tag)
      : targetDoc.createElement(tag);
    if (attrs) setAttrs(n, attrs);
    return n;
  };

  const filterEl = mk("filter", {
    id: filterId,
    x: "0%",
    y: "0%",
    width: "100%",
    height: "100%",
    filterUnits: "objectBoundingBox",
    primitiveUnits: "userSpaceOnUse",
    "color-interpolation-filters": "sRGB",
  });

  const centerBlur = Array.isArray(optical?.centerBlur) ? optical.centerBlur : (optical?.preBlur || [0.7, 0.7]);
  const edgeBlur = Array.isArray(optical?.edgeBlur) ? optical.edgeBlur : (optical?.preBlur || centerBlur);
  const useDualZone = Boolean(optical?.dualZone)
    && (Math.abs(Number(centerBlur[0]) - Number(edgeBlur[0])) > 0.05 || Math.abs(Number(centerBlur[1]) - Number(edgeBlur[1])) > 0.05);

  const feMap = mk("feImage", {
    href: rendered.dataUrl,
    x: 0,
    y: 0,
    width,
    height,
    preserveAspectRatio: "none",
    result: "map",
  });
  feMap.setAttributeNS?.(XLINK_NS, "xlink:href", rendered.dataUrl);

  const dispersion = Math.max(0, Number(optical?.dispersion) || 0);
  const hasScaleBCap = Number.isFinite(Number(maxMonotonicScaleB)) && Number(maxMonotonicScaleB) > 0;
  const safeScaleBCap = hasScaleBCap ? Math.floor(Number(maxMonotonicScaleB) * 100) / 100 : Infinity;
  const scaleR = round2(dynamicScale * (1 - dispersion));
  const scaleB = Math.min(round2(dynamicScale * (1 + dispersion)), safeScaleBCap);

  // Build chromatic or single-channel displaced stream from a given source result name.
  const buildDisplacedStream = (srcName, outName) => {
    if (dispersion <= 0.0005) {
      return [
        mk("feDisplacementMap", { in: srcName, in2: "map", scale: dynamicScale, xChannelSelector: "R", yChannelSelector: "G", result: "dispG" }),
        mk("feComposite", { in: "dispG", in2: srcName, operator: "over", result: outName }),
      ];
    }
    return [
      mk("feDisplacementMap", { in: srcName, in2: "map", scale: dynamicScale, xChannelSelector: "R", yChannelSelector: "G", result: "dispG" }),
      mk("feDisplacementMap", { in: srcName, in2: "map", scale: scaleR, xChannelSelector: "R", yChannelSelector: "G", result: "dispR" }),
      mk("feDisplacementMap", { in: srcName, in2: "map", scale: scaleB, xChannelSelector: "R", yChannelSelector: "G", result: "dispB" }),
      mk("feComposite", { in: "dispR", in2: srcName, operator: "over", result: "dispRSafe" }),
      mk("feComposite", { in: "dispG", in2: srcName, operator: "over", result: "dispGSafe" }),
      mk("feComposite", { in: "dispB", in2: srcName, operator: "over", result: "dispBSafe" }),
      mk("feColorMatrix", { in: "dispRSafe", type: "matrix", values: "1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 0", result: "chR" }),
      mk("feColorMatrix", { in: "dispGSafe", type: "matrix", values: "0 0 0 0 0 0 1 0 0 0 0 0 0 0 0 0 0 0 1 0", result: "chG" }),
      mk("feColorMatrix", { in: "dispBSafe", type: "matrix", values: "0 0 0 0 0 0 0 0 0 0 0 0 1 0 0 0 0 0 1 0", result: "chB" }),
      mk("feComposite", { in: "chR", in2: "chG", operator: "arithmetic", k1: 0, k2: 1, k3: 1, k4: 0, result: "chRG" }),
      mk("feComposite", { in: "chRG", in2: "chB", operator: "arithmetic", k1: 0, k2: 1, k3: 1, k4: 0, result: outName }),
    ];
  };

  // Layer 3 (Tutorial Specular Highlight): Directional curved-bezel specular map composited with feBlend mode="screen".
  const specularGain = Math.max(0, Math.min(1.5, Number(optical?.specularGain ?? 0) || 0));
  const buildSpecularNodes = (baseResultName) => {
    if (!rendered?.specularDataUrl || specularGain <= 0.01) return [];
    const feSpecImg = mk("feImage", {
      href: rendered.specularDataUrl,
      x: 0,
      y: 0,
      width,
      height,
      preserveAspectRatio: "none",
      result: "specularMap",
    });
    feSpecImg.setAttributeNS?.(XLINK_NS, "xlink:href", rendered.specularDataUrl);
    const feSpecTune = mk("feComponentTransfer", { in: "specularMap", result: "specularLit" });
    const slopeStr = String(round2(specularGain));
    feSpecTune.appendChild(mk("feFuncR", { type: "linear", slope: slopeStr }));
    feSpecTune.appendChild(mk("feFuncG", { type: "linear", slope: slopeStr }));
    feSpecTune.appendChild(mk("feFuncB", { type: "linear", slope: slopeStr }));
    feSpecTune.appendChild(mk("feFuncA", { type: "linear", slope: slopeStr }));
    const feSpecBlend = mk("feBlend", {
      in: baseResultName,
      in2: "specularLit",
      mode: "screen",
      result: "litGlass",
    });
    return [feSpecImg, feSpecTune, feSpecBlend];
  };

  // Exact 256-entry edge-ring mask extracted directly from the displacement map PNG:
  // Only neutral code 128 (128/255 = 0.50196, flat interior) maps to 0.000 so card centers pass
  // untouched through baseSource with 0.000px sub-pixel resampling shift, while every displaced
  // bezel code (0..127 and 129..255) maps strictly to 1.000 without mid-bezel slope reversals.
  const bezelMaskTable = BEZEL_MASK_TABLE_VALUES;

  const buildBezelMaskNodes = () => {
    const feMaskTransfer = mk("feComponentTransfer", { in: "map", result: "edgeMaskRaw" });
    feMaskTransfer.appendChild(mk("feFuncR", { type: "table", tableValues: bezelMaskTable }));
    feMaskTransfer.appendChild(mk("feFuncG", { type: "table", tableValues: bezelMaskTable }));
    feMaskTransfer.appendChild(mk("feFuncB", { type: "discrete", tableValues: "0" }));
    feMaskTransfer.appendChild(mk("feFuncA", { type: "discrete", tableValues: "1" }));

    const feMaskAlpha = mk("feColorMatrix", {
      in: "edgeMaskRaw",
      type: "matrix",
      values: "0 0 0 0 1 0 0 0 0 1 0 0 0 0 1 1 1 0 0 0",
      result: "edgeMaskRawAlpha",
    });
    const feMaskSafe = mk("feComposite", {
      in: "edgeMaskRawAlpha",
      in2: "map",
      operator: "in",
      result: "edgeMaskAlpha",
    });
    return [feMaskTransfer, feMaskAlpha, feMaskSafe];
  };

  // Single-zone fast optical stream with zero-resampling center passthrough:
  // - Zero extra feGaussianBlur convolution (preserves silky 60fps scrolling);
  // - Extracts O(1) smooth edge mask from `map` so the flat interior (128/255 ≈ 0.502) stays 100%
  //   untouched `baseSource` (0.000px sub-pixel shift, razor-sharp crystal passthrough when preBlur=[0,0])
  //   while the bezel ring keeps full Snell refraction + directional `feBlend screen` specular highlight.
  if (!useDualZone) {
    const blurX = Number(edgeBlur[0]) || 0;
    const blurY = Number(edgeBlur[1]) || 0;
    const needsBlur = blurX > 0.01 || blurY > 0.01;
    const baseSource = needsBlur ? "preBlur" : "SourceGraphic";
    const primitives = [
      ...(needsBlur
        ? [
            mk("feGaussianBlur", {
              in: "SourceGraphic",
              stdDeviation: `${blurX} ${blurY}`,
              edgeMode: "duplicate",
              result: "preBlur",
            }),
          ]
        : []),
      feMap,
      ...buildDisplacedStream(baseSource, "edgeRefracted"),
      ...buildBezelMaskNodes(),
      mk("feComposite", { in: "edgeRefracted", in2: "edgeMaskAlpha", operator: "in", result: "edgeRing" }),
      mk("feComposite", { in: "edgeRing", in2: baseSource, operator: "over", result: "refracted" }),
      ...buildSpecularNodes("refracted"),
    ];
    for (const child of primitives) filterEl.appendChild(child);
    return filterEl;
  }

  // True Dual-Zone Optical Stream (when an optical profile explicitly opts into dualZone=true):
  // 1. Center zone gets gentle optional centerBlur;
  // 2. Outer bezel ring gets crisp near-zero edgeBlur + true Snell displacement + RGB chromatic dispersion;
  // 3. Bezel mask extracted from displacement map PNG feathers smoothly over centerBlur;
  // 4. Directional specular highlight arc overlays the composed glass via feBlend mode="screen".
  const edgeBlurX = Number(edgeBlur[0]) || 0;
  const edgeBlurY = Number(edgeBlur[1]) || 0;
  const needsEdgeBlur = edgeBlurX > 0.01 || edgeBlurY > 0.01;

  const feCenterBlur = mk("feGaussianBlur", {
    in: "SourceGraphic",
    stdDeviation: `${centerBlur[0]} ${centerBlur[1]}`,
    edgeMode: "duplicate",
    result: "centerBlur",
  });
  const feEdgeBlur = needsEdgeBlur
    ? mk("feGaussianBlur", {
        in: "SourceGraphic",
        stdDeviation: `${edgeBlurX} ${edgeBlurY}`,
        edgeMode: "duplicate",
        result: "edgePreBlur",
      })
    : null;
  const feMaskFeather = mk("feGaussianBlur", {
    in: "edgeMaskAlpha",
    stdDeviation: "2.2 2.2",
    edgeMode: "duplicate",
    result: "edgeMaskSoft",
  });

  const dualPrimitives = [
    feCenterBlur,
    ...(feEdgeBlur ? [feEdgeBlur] : []),
    feMap,
    ...buildDisplacedStream(feEdgeBlur ? "edgePreBlur" : "SourceGraphic", "edgeRefracted"),
    ...buildBezelMaskNodes(),
    feMaskFeather,
    mk("feComposite", { in: "edgeRefracted", in2: "edgeMaskSoft", operator: "in", result: "edgeRing" }),
    mk("feComposite", { in: "edgeRing", in2: "centerBlur", operator: "over", result: "refracted" }),
    ...buildSpecularNodes("refracted"),
  ];
  for (const child of dualPrimitives) filterEl.appendChild(child);
  return filterEl;
}
