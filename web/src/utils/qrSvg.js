/**
 * 零外部依赖 ISO/IEC 18004 QR Code Model 2 编码器（EC Level M，Version 1–6，Byte 模式）
 * 用于将 QQ 群与 Telegram 群直链在本地实时渲染为高清晰矢量 SVG 二维码，
 * 无第三方外链请求、暗色/亮色模式零失真、换群链后二维码自动同步。
 */

const GF_EXP = new Uint8Array(512);
const GF_LOG = new Uint8Array(256);

(function initGaloisField() {
  let x = 1;
  for (let i = 0; i < 255; i += 1) {
    GF_EXP[i] = x;
    GF_LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }
  for (let i = 255; i < 512; i += 1) {
    GF_EXP[i] = GF_EXP[i - 255];
  }
})();

function gfMul(a, b) {
  if (a === 0 || b === 0) return 0;
  return GF_EXP[GF_LOG[a] + GF_LOG[b]];
}

function buildGeneratorPoly(degree) {
  let poly = new Uint8Array([1]);
  for (let i = 0; i < degree; i += 1) {
    const next = new Uint8Array(poly.length + 1);
    const factor = GF_EXP[i];
    for (let j = 0; j < poly.length; j += 1) {
      next[j] ^= poly[j];
      next[j + 1] ^= gfMul(poly[j], factor);
    }
    poly = next;
  }
  return poly;
}

function computeReedSolomon(data, ecLen) {
  const gen = buildGeneratorPoly(ecLen);
  const rem = new Uint8Array(ecLen);
  for (let i = 0; i < data.length; i += 1) {
    const factor = data[i] ^ rem[0];
    rem.copyWithin(0, 1);
    rem[ecLen - 1] = 0;
    if (factor !== 0) {
      for (let j = 0; j < ecLen; j += 1) {
        rem[j] ^= gfMul(gen[j + 1], factor);
      }
    }
  }
  return rem;
}

// ISO/IEC 18004 Table 9 — EC Level M (0b00), Versions 1–6 (all single-group uniform blocks)
const VERSION_SPECS = [
  { version: 1, size: 21, dataCodewords: 16, ecPerBlock: 10, blocks: 1, align: [] },
  { version: 2, size: 25, dataCodewords: 28, ecPerBlock: 16, blocks: 1, align: [6, 18] },
  { version: 3, size: 29, dataCodewords: 44, ecPerBlock: 26, blocks: 1, align: [6, 22] },
  { version: 4, size: 33, dataCodewords: 64, ecPerBlock: 18, blocks: 2, align: [6, 26] },
  { version: 5, size: 37, dataCodewords: 86, ecPerBlock: 24, blocks: 2, align: [6, 30] },
  { version: 6, size: 41, dataCodewords: 108, ecPerBlock: 16, blocks: 4, align: [6, 34] },
];

function encodeUtf8Bytes(text) {
  if (typeof TextEncoder !== "undefined") {
    return new TextEncoder().encode(String(text));
  }
  const encoded = unescape(encodeURIComponent(String(text)));
  const out = new Uint8Array(encoded.length);
  for (let i = 0; i < encoded.length; i += 1) {
    out[i] = encoded.charCodeAt(i);
  }
  return out;
}

function selectSpec(byteLength) {
  for (const spec of VERSION_SPECS) {
    // Byte mode header = 4 bits (mode) + 8 bits (count) = 12 bits; + data bytes * 8 <= dataCodewords * 8
    const maxBytes = spec.dataCodewords - 2;
    if (byteLength <= maxBytes) return spec;
  }
  return null;
}

function buildDataCodewords(bytes, totalDataCodewords) {
  const bits = [];
  const pushBits = (val, len) => {
    for (let i = len - 1; i >= 0; i -= 1) {
      bits.push((val >>> i) & 1);
    }
  };

  // Mode: Byte (0100), Length: 8 bits (for Version 1–9)
  pushBits(0b0100, 4);
  pushBits(bytes.length, 8);
  for (let i = 0; i < bytes.length; i += 1) {
    pushBits(bytes[i], 8);
  }

  const maxBits = totalDataCodewords * 8;
  const terminator = Math.min(4, maxBits - bits.length);
  pushBits(0, terminator);
  while (bits.length % 8 !== 0) bits.push(0);

  const codewords = new Uint8Array(totalDataCodewords);
  let byteIdx = 0;
  for (let i = 0; i < bits.length; i += 8) {
    let v = 0;
    for (let j = 0; j < 8; j += 1) v = (v << 1) | bits[i + j];
    codewords[byteIdx++] = v;
  }
  const padBytes = [0xec, 0x11];
  let padIdx = 0;
  while (byteIdx < totalDataCodewords) {
    codewords[byteIdx++] = padBytes[padIdx];
    padIdx ^= 1;
  }
  return codewords;
}

function interleaveBlocks(dataCodewords, spec) {
  const blockLen = spec.dataCodewords / spec.blocks;
  const dataBlocks = [];
  const ecBlocks = [];
  for (let b = 0; b < spec.blocks; b += 1) {
    const slice = dataCodewords.subarray(b * blockLen, (b + 1) * blockLen);
    dataBlocks.push(slice);
    ecBlocks.push(computeReedSolomon(slice, spec.ecPerBlock));
  }

  const out = new Uint8Array(spec.dataCodewords + spec.blocks * spec.ecPerBlock);
  let idx = 0;
  for (let i = 0; i < blockLen; i += 1) {
    for (let b = 0; b < spec.blocks; b += 1) {
      out[idx++] = dataBlocks[b][i];
    }
  }
  for (let i = 0; i < spec.ecPerBlock; i += 1) {
    for (let b = 0; b < spec.blocks; b += 1) {
      out[idx++] = ecBlocks[b][i];
    }
  }
  return out;
}

function createBaseMatrix(spec) {
  const n = spec.size;
  const modules = Array.from({ length: n }, () => new Uint8Array(n));
  const isFunction = Array.from({ length: n }, () => new Uint8Array(n));

  const setFn = (r, c, dark) => {
    if (r < 0 || r >= n || c < 0 || c >= n) return;
    modules[r][c] = dark ? 1 : 0;
    isFunction[r][c] = 1;
  };

  // Finder patterns + 1-module white separators
  const drawFinder = (top, left) => {
    for (let dr = -1; dr <= 7; dr += 1) {
      for (let dc = -1; dc <= 7; dc += 1) {
        const r = top + dr;
        const c = left + dc;
        if (r < 0 || r >= n || c < 0 || c >= n) continue;
        const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6;
        const dark =
          inOuter &&
          (dr === 0 ||
            dr === 6 ||
            dc === 0 ||
            dc === 6 ||
            (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4));
        setFn(r, c, dark);
      }
    }
  };
  drawFinder(0, 0);
  drawFinder(0, n - 7);
  drawFinder(n - 7, 0);

  // Timing patterns
  for (let i = 8; i < n - 8; i += 1) {
    const dark = i % 2 === 0;
    setFn(6, i, dark);
    setFn(i, 6, dark);
  }

  // Alignment patterns (Version 2–6)
  for (const rCenter of spec.align) {
    for (const cCenter of spec.align) {
      if (isFunction[rCenter][cCenter]) continue;
      for (let dr = -2; dr <= 2; dr += 1) {
        for (let dc = -2; dc <= 2; dc += 1) {
          const dist = Math.max(Math.abs(dr), Math.abs(dc));
          setFn(rCenter + dr, cCenter + dc, dist !== 1);
        }
      }
    }
  }

  // Reserve Format Information slots (actual bits filled per mask)
  for (let i = 0; i <= 8; i += 1) {
    if (i !== 6) {
      isFunction[8][i] = 1;
      isFunction[i][8] = 1;
    }
  }
  for (let i = 0; i < 8; i += 1) {
    isFunction[8][n - 1 - i] = 1;
  }
  for (let i = 0; i < 7; i += 1) {
    isFunction[n - 1 - i][8] = 1;
  }
  // Fixed dark module at (4*version + 9, 8) === (n - 8, 8)
  setFn(n - 8, 8, true);

  return { modules, isFunction };
}

function placeCodewords(modules, isFunction, codewords) {
  const n = modules.length;
  let bitIndex = 0;
  const totalBits = codewords.length * 8;
  let upward = true;

  for (let right = n - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let step = 0; step < n; step += 1) {
      const r = upward ? n - 1 - step : step;
      for (let dx = 0; dx < 2; dx += 1) {
        const c = right - dx;
        if (isFunction[r][c]) continue;
        let dark = 0;
        if (bitIndex < totalBits) {
          const byteVal = codewords[bitIndex >>> 3];
          dark = (byteVal >>> (7 - (bitIndex & 7))) & 1;
          bitIndex += 1;
        }
        modules[r][c] = dark;
      }
    }
    upward = !upward;
  }
}

function maskBit(maskPattern, r, c) {
  switch (maskPattern) {
    case 0: return ((r + c) & 1) === 0;
    case 1: return (r & 1) === 0;
    case 2: return c % 3 === 0;
    case 3: return (r + c) % 3 === 0;
    case 4: return (((r >> 1) + Math.floor(c / 3)) & 1) === 0;
    case 5: return ((r * c) & 1) + ((r * c) % 3) === 0;
    case 6: return ((((r * c) & 1) + ((r * c) % 3)) & 1) === 0;
    case 7: return ((((r + c) & 1) + ((r * c) % 3)) & 1) === 0;
    default: return false;
  }
}

function computeFormatBitsM(maskPattern) {
  // EC Level M = 0b00
  const data = maskPattern & 7;
  let rem = data << 10;
  for (let i = 14; i >= 10; i -= 1) {
    if ((rem >>> i) & 1) {
      rem ^= 0x537 << (i - 10);
    }
  }
  return ((data << 10) | rem) ^ 0x5412;
}

function writeFormatBits(modules, formatBits) {
  const n = modules.length;
  const bit = (idx) => (formatBits >>> idx) & 1;

  // Copy 1: around top-left finder
  modules[8][0] = bit(14);
  modules[8][1] = bit(13);
  modules[8][2] = bit(12);
  modules[8][3] = bit(11);
  modules[8][4] = bit(10);
  modules[8][5] = bit(9);
  modules[8][7] = bit(8);
  modules[8][8] = bit(7);
  modules[7][8] = bit(6);
  modules[5][8] = bit(5);
  modules[4][8] = bit(4);
  modules[3][8] = bit(3);
  modules[2][8] = bit(2);
  modules[1][8] = bit(1);
  modules[0][8] = bit(0);

  // Copy 2: bottom-left & top-right
  modules[n - 1][8] = bit(14);
  modules[n - 2][8] = bit(13);
  modules[n - 3][8] = bit(12);
  modules[n - 4][8] = bit(11);
  modules[n - 5][8] = bit(10);
  modules[n - 6][8] = bit(9);
  modules[n - 7][8] = bit(8);

  modules[8][n - 8] = bit(7);
  modules[8][n - 7] = bit(6);
  modules[8][n - 6] = bit(5);
  modules[8][n - 5] = bit(4);
  modules[8][n - 4] = bit(3);
  modules[8][n - 3] = bit(2);
  modules[8][n - 2] = bit(1);
  modules[8][n - 1] = bit(0);
}

function computePenalty(modules) {
  const n = modules.length;
  let penalty = 0;

  // Rule 1 & Rule 3 helper across a 1D line
  const evalLine = (getCell) => {
    let runColor = getCell(0);
    let runLen = 1;
    let patternBits = runColor;
    for (let i = 1; i < n; i += 1) {
      const c = getCell(i);
      if (c === runColor) {
        runLen += 1;
      } else {
        if (runLen >= 5) penalty += 3 + (runLen - 5);
        runColor = c;
        runLen = 1;
      }
      patternBits = ((patternBits << 1) | c) & 0x7ff;
      if (i >= 10 && (patternBits === 0x5d0 || patternBits === 0x05d)) {
        penalty += 40;
      }
    }
    if (runLen >= 5) penalty += 3 + (runLen - 5);
  };

  for (let r = 0; r < n; r += 1) evalLine((c) => modules[r][c]);
  for (let c = 0; c < n; c += 1) evalLine((r) => modules[r][c]);

  // Rule 2: 2x2 same-color blocks
  for (let r = 0; r < n - 1; r += 1) {
    for (let c = 0; c < n - 1; c += 1) {
      const v = modules[r][c];
      if (v === modules[r][c + 1] && v === modules[r + 1][c] && v === modules[r + 1][c + 1]) {
        penalty += 3;
      }
    }
  }

  // Rule 4: dark ratio balance
  let darkCount = 0;
  for (let r = 0; r < n; r += 1) {
    for (let c = 0; c < n; c += 1) {
      darkCount += modules[r][c];
    }
  }
  const darkPct = (darkCount * 100) / (n * n);
  penalty += Math.floor(Math.abs(darkPct - 50) / 5) * 10;

  return penalty;
}

export function encodeQrMatrix(text) {
  const raw = typeof text === "string" ? text.trim() : "";
  if (!raw) return null;
  const bytes = encodeUtf8Bytes(raw);
  const spec = selectSpec(bytes.length);
  if (!spec) return null;

  const dataCodewords = buildDataCodewords(bytes, spec.dataCodewords);
  const allCodewords = interleaveBlocks(dataCodewords, spec);
  const { modules: base, isFunction } = createBaseMatrix(spec);
  placeCodewords(base, isFunction, allCodewords);

  let bestMask = 0;
  let bestPenalty = Infinity;
  let bestMatrix = null;

  for (let mask = 0; mask < 8; mask += 1) {
    const candidate = base.map((row) => new Uint8Array(row));
    for (let r = 0; r < spec.size; r += 1) {
      for (let c = 0; c < spec.size; c += 1) {
        if (!isFunction[r][c] && maskBit(mask, r, c)) {
          candidate[r][c] ^= 1;
        }
      }
    }
    writeFormatBits(candidate, computeFormatBitsM(mask));
    const score = computePenalty(candidate);
    if (score < bestPenalty) {
      bestPenalty = score;
      bestMask = mask;
      bestMatrix = candidate;
    }
  }

  return {
    version: spec.version,
    size: spec.size,
    mask: bestMask,
    modules: bestMatrix,
  };
}

/**
 * 将文本渲染为紧凑 SVG 路径数据（含标准 4-module Quiet Zone），
 * 可直接绑定到 <svg :viewBox="qr.viewBox"><path :d="qr.path" /></svg>。
 */
export function buildQrSvgData(text, { margin = 4 } = {}) {
  const encoded = encodeQrMatrix(text);
  if (!encoded) return null;

  const { size, modules, version, mask } = encoded;
  const q = Math.max(0, Math.floor(margin));
  const total = size + q * 2;
  const parts = [];

  for (let r = 0; r < size; r += 1) {
    const row = modules[r];
    let c = 0;
    while (c < size) {
      if (!row[c]) {
        c += 1;
        continue;
      }
      const start = c;
      while (c < size && row[c]) c += 1;
      const run = c - start;
      parts.push(`M${start + q} ${r + q}h${run}v1h-${run}z`);
    }
  }

  return {
    version,
    size,
    mask,
    viewBox: `0 0 ${total} ${total}`,
    path: parts.join(""),
  };
}
