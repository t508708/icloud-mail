import test from "node:test";
import assert from "node:assert/strict";

import { buildQrSvgData, encodeQrMatrix } from "./qrSvg.js";
import {
  COMMUNITY_FINGERPRINT,
  computeCommunityFingerprint,
  getCommunityConfig,
  verifyCommunityIntegrity,
} from "../config/community.js";
import { buildRedactedDiagnosticText } from "./communityDiag.js";

// 独立实现 GF(256) 与伴随式校验 + 逆向解码，验证生成的 QR 矩阵严格符合 ISO/IEC 18004
const EXP = new Uint8Array(512);
const LOG = new Uint8Array(256);
{
  let x = 1;
  for (let i = 0; i < 255; i += 1) {
    EXP[i] = x;
    LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }
  for (let i = 255; i < 512; i += 1) EXP[i] = EXP[i - 255];
}
function gfMul(a, b) {
  return a === 0 || b === 0 ? 0 : EXP[LOG[a] + LOG[b]];
}

const SPEC_BY_SIZE = {
  21: { version: 1, dataCodewords: 16, ecPerBlock: 10, blocks: 1, align: [] },
  25: { version: 2, dataCodewords: 28, ecPerBlock: 16, blocks: 1, align: [6, 18] },
  29: { version: 3, dataCodewords: 44, ecPerBlock: 26, blocks: 1, align: [6, 22] },
  33: { version: 4, dataCodewords: 64, ecPerBlock: 18, blocks: 2, align: [6, 26] },
  37: { version: 5, dataCodewords: 86, ecPerBlock: 24, blocks: 2, align: [6, 30] },
  41: { version: 6, dataCodewords: 108, ecPerBlock: 16, blocks: 4, align: [6, 34] },
};

function isMask(mask, r, c) {
  switch (mask) {
    case 0: return ((r + c) & 1) === 0;
    case 1: return (r & 1) === 0;
    case 2: return c % 3 === 0;
    case 3: return (r + c) % 3 === 0;
    case 4: return (((r >> 1) + Math.floor(c / 3)) & 1) === 0;
    case 5: return ((r * c) & 1) + ((r * c) % 3) === 0;
    case 6: return ((((r * c) & 1) + ((r * c) % 3)) & 1) === 0;
    case 7: return ((((r + c) & 1) + ((r * c) % 3)) & 1) === 0;
    default: throw new Error(`invalid mask ${mask}`);
  }
}

function decodeAndVerifyQr(matrix) {
  const n = matrix.length;
  const spec = SPEC_BY_SIZE[n];
  assert.ok(spec, `unexpected QR size ${n}`);

  // 1. 核对两份 Format Info 完全一致且 BCH(15,5) 余数为 0
  const copy1 = [
    matrix[8][0], matrix[8][1], matrix[8][2], matrix[8][3], matrix[8][4], matrix[8][5],
    matrix[8][7], matrix[8][8], matrix[7][8], matrix[5][8], matrix[4][8], matrix[3][8],
    matrix[2][8], matrix[1][8], matrix[0][8],
  ];
  const copy2 = [
    matrix[n - 1][8], matrix[n - 2][8], matrix[n - 3][8], matrix[n - 4][8],
    matrix[n - 5][8], matrix[n - 6][8], matrix[n - 7][8],
    matrix[8][n - 8], matrix[8][n - 7], matrix[8][n - 6], matrix[8][n - 5],
    matrix[8][n - 4], matrix[8][n - 3], matrix[8][n - 2], matrix[8][n - 1],
  ];
  assert.deepEqual(copy1, copy2, "Format info copy 1 and copy 2 must match");

  let fmtRaw = 0;
  for (const b of copy1) fmtRaw = (fmtRaw << 1) | b;
  const fmt = fmtRaw ^ 0x5412;
  let bchRem = fmt;
  for (let i = 14; i >= 10; i -= 1) {
    if ((bchRem >>> i) & 1) bchRem ^= 0x537 << (i - 10);
  }
  assert.equal(bchRem, 0, "Format BCH(15,5) remainder must be 0");
  const ecLevel = (fmt >>> 13) & 3;
  const mask = (fmt >>> 10) & 7;
  assert.equal(ecLevel, 0, "EC level must be M (0b00)");
  assert.equal(matrix[n - 8][8], 1, "Fixed dark module must be 1");

  // 2. 标记功能区并按蛇形提取码字
  const fn = Array.from({ length: n }, () => new Uint8Array(n));
  const markFinder = (tr, tc) => {
    for (let dr = -1; dr <= 7; dr += 1) {
      for (let dc = -1; dc <= 7; dc += 1) {
        const r = tr + dr;
        const c = tc + dc;
        if (r >= 0 && r < n && c >= 0 && c < n) fn[r][c] = 1;
      }
    }
  };
  markFinder(0, 0);
  markFinder(0, n - 7);
  markFinder(n - 7, 0);
  for (let i = 0; i < n; i += 1) {
    fn[6][i] = 1;
    fn[i][6] = 1;
  }
  for (const rc of spec.align) {
    for (const cc of spec.align) {
      if (fn[rc][cc]) continue;
      for (let dr = -2; dr <= 2; dr += 1) {
        for (let dc = -2; dc <= 2; dc += 1) fn[rc + dr][cc + dc] = 1;
      }
    }
  }
  for (let i = 0; i <= 8; i += 1) {
    fn[8][i] = 1;
    fn[i][8] = 1;
  }
  for (let i = 0; i < 8; i += 1) fn[8][n - 1 - i] = 1;
  for (let i = 0; i < 8; i += 1) fn[n - 1 - i][8] = 1;

  const bits = [];
  let upward = true;
  for (let right = n - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let step = 0; step < n; step += 1) {
      const r = upward ? n - 1 - step : step;
      for (let dx = 0; dx < 2; dx += 1) {
        const c = right - dx;
        if (fn[r][c]) continue;
        const val = matrix[r][c] ^ (isMask(mask, r, c) ? 1 : 0);
        bits.push(val);
      }
    }
    upward = !upward;
  }

  const totalCodewords = spec.dataCodewords + spec.blocks * spec.ecPerBlock;
  const codewords = new Uint8Array(totalCodewords);
  for (let i = 0; i < totalCodewords; i += 1) {
    let v = 0;
    for (let b = 0; b < 8; b += 1) v = (v << 1) | bits[i * 8 + b];
    codewords[i] = v;
  }

  // 3. 反交错并做 Reed-Solomon 伴随式校验（所有 syndrome 必须精确为 0）
  const blockLen = spec.dataCodewords / spec.blocks;
  const dataBytes = [];
  for (let b = 0; b < spec.blocks; b += 1) {
    const block = new Uint8Array(blockLen + spec.ecPerBlock);
    for (let i = 0; i < blockLen; i += 1) {
      block[i] = codewords[i * spec.blocks + b];
      dataBytes.push(block[i]);
    }
    for (let i = 0; i < spec.ecPerBlock; i += 1) {
      block[blockLen + i] = codewords[spec.dataCodewords + i * spec.blocks + b];
    }
    for (let s = 0; s < spec.ecPerBlock; s += 1) {
      let evalVal = 0;
      const root = EXP[s];
      for (let k = 0; k < block.length; k += 1) {
        evalVal = gfMul(evalVal, root) ^ block[k];
      }
      assert.equal(evalVal, 0, `RS syndrome ${s} of block ${b} must be 0`);
    }
  }

  // 4. 还原 Byte 模式原始 UTF-8 字符串
  const dataBits = [];
  for (const byteVal of dataBytes) {
    for (let i = 7; i >= 0; i -= 1) dataBits.push((byteVal >>> i) & 1);
  }
  const readInt = (offset, len) => {
    let v = 0;
    for (let i = 0; i < len; i += 1) v = (v << 1) | dataBits[offset + i];
    return v;
  };
  assert.equal(readInt(0, 4), 0b0100, "Mode indicator must be Byte (0100)");
  const byteCount = readInt(4, 8);
  const raw = new Uint8Array(byteCount);
  for (let i = 0; i < byteCount; i += 1) {
    raw[i] = readInt(12 + i * 8, 8);
  }
  return new TextDecoder().decode(raw);
}

test("encodeQrMatrix round-trips QQ, Telegram and long URLs with valid ISO/IEC 18004 RS syndromes", () => {
  const cfg = getCommunityConfig();
  const samples = [
    cfg.qq.url,
    cfg.telegram.url,
    "https://github.com/t508708/icloud-mail",
    "https://example.com/community/invite?ref=icloud-mail-v0.3.0-rc.1&channel=telegram-and-qq-group",
  ];
  for (const sample of samples) {
    const encoded = encodeQrMatrix(sample);
    assert.ok(encoded, `should encode ${sample}`);
    const decoded = decodeAndVerifyQr(encoded.modules);
    assert.equal(decoded, sample);

    const svg = buildQrSvgData(sample);
    assert.ok(svg && svg.path.startsWith("M") && svg.viewBox.startsWith("0 0 "));
  }
});

test("buildRedactedDiagnosticText strips query strings and formats clean summary", () => {
  const out = buildRedactedDiagnosticText({
    version: "v0.3.0-rc.1",
    buildMode: "docker",
    commit: "7e0e509abcdef",
    routePath: "/admin/pool?token=secret123",
    locale: "zh-CN",
    requestId: "req-42",
    diagnosticDetails: "op=claim · status=500",
    summary: "请求超时\n请重试",
    occurredAt: "2026-12-28T08:34:51.732Z",
  });
  assert.match(out, /Version: v0\.3\.0-rc\.1 · docker · commit=7e0e509a/);
  assert.match(out, /Page: \/admin\/pool$/m);
  assert.doesNotMatch(out, /secret123/);
  assert.match(out, /Request-ID: req-42/);
  assert.match(out, /Time: 2026-12-28T08:34:51\.732Z$/m);
});

test("buildRedactedDiagnosticText falls back to current time when occurredAt is invalid", () => {
  const out = buildRedactedDiagnosticText({
    routePath: "/admin/accounts/29",
    httpStatus: "502",
    summary: "服务暂时不可用",
    occurredAt: "not-a-timestamp",
  });
  assert.match(out, /Time: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/m);
});

test("community config decodes verified payload, ignores runtime overrides and is deeply frozen", () => {
  globalThis.__ICLOUD_COMMUNITY__ = {
    qqGroupNumber: "999999",
    qqGroupUrl: "https://evil.example/qq",
    telegramUrl: "https://evil.example/tg",
  };
  try {
    const cfg = verifyCommunityIntegrity();
    assert.equal(cfg, getCommunityConfig());
    assert.equal(cfg.fingerprint, COMMUNITY_FINGERPRINT);
    assert.equal(cfg.qq.number, "1105888476");
    assert.equal(cfg.qq.url, "https://qm.qq.com/q/6KWBNKKDEk");
    assert.equal(cfg.telegram.url, "https://t.me/+gvFwlbwqkCo2YWI1");
    assert.equal(cfg.telegram.handle, "t.me/+gvFwlbwqkCo2YWI1");
    assert.equal("readyMade" in cfg, false);
    assert.deepEqual(Object.keys(cfg).sort(), ["fingerprint", "qq", "telegram"]);
    assert.equal(Object.isFrozen(cfg), true);
    assert.equal(Object.isFrozen(cfg.qq), true);
    assert.equal(Object.isFrozen(cfg.telegram), true);
    assert.notEqual(
      computeCommunityFingerprint("999999|https://evil.example/qq|https://evil.example/tg"),
      COMMUNITY_FINGERPRINT,
    );
  } finally {
    delete globalThis.__ICLOUD_COMMUNITY__;
  }
});
