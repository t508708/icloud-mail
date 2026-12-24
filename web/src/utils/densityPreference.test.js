import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  DENSITY_CHANGE_EVENT,
  DENSITY_CHOICES,
  DENSITY_STORAGE_KEY,
  getDensityPreference,
  getResolvedDensity,
  initializeDensityPreference,
  normalizeDensityPreference,
  resolveEffectiveDensity,
  setDensityPreference,
} from "./densityPreference.js";

test("density constants and normalization cover the four choices", () => {
  assert.equal(DENSITY_STORAGE_KEY, "icloud-admin-density");
  assert.equal(DENSITY_CHANGE_EVENT, "icloud:density-change");
  assert.deepEqual(DENSITY_CHOICES, ["auto", "compact", "standard", "comfortable"]);
  assert.equal(normalizeDensityPreference("compact"), "compact");
  assert.equal(normalizeDensityPreference("standard"), "standard");
  assert.equal(normalizeDensityPreference("comfortable"), "comfortable");
  assert.equal(normalizeDensityPreference("auto"), "auto");
  assert.equal(normalizeDensityPreference("invalid"), "auto");
  assert.equal(normalizeDensityPreference(null), "auto");
});

test("resolveEffectiveDensity honors explicit overrides and auto thresholds", () => {
  assert.equal(resolveEffectiveDensity("compact", 2560, 1440), "compact");
  assert.equal(resolveEffectiveDensity("standard", 1440, 864), "standard");
  assert.equal(resolveEffectiveDensity("comfortable", 1280, 720), "comfortable");

  // 1K & narrow desktop viewports (>= 901px) auto-resolve to compact
  assert.equal(resolveEffectiveDensity("auto", 1536, 864), "compact");
  assert.equal(resolveEffectiveDensity("auto", 1680, 1050), "compact");
  assert.equal(resolveEffectiveDensity("auto", 1920, 1080), "compact");
  assert.equal(resolveEffectiveDensity("auto", 1921, 860), "compact");
  assert.equal(resolveEffectiveDensity("auto", 1024, 768), "compact");
  assert.equal(resolveEffectiveDensity("auto", 901, 900), "compact");

  // 2K / tall desktop and mobile/tablet drawer viewports (<= 900px) resolve to standard
  assert.equal(resolveEffectiveDensity("auto", 1921, 861), "standard");
  assert.equal(resolveEffectiveDensity("auto", 2048, 982), "standard");
  assert.equal(resolveEffectiveDensity("auto", 2560, 1440), "standard");
  assert.equal(resolveEffectiveDensity("auto", 900, 700), "standard");
  assert.equal(resolveEffectiveDensity("auto", 390, 844), "standard");
});

test("setDensityPreference and resize listener sync document dataset and dispatch events", async () => {
  const store = new Map();
  const listeners = new Map();
  const dispatched = [];
  const root = { dataset: {} };

  const prevWindow = globalThis.window;
  const prevDocument = globalThis.document;
  const prevCustomEvent = globalThis.CustomEvent;

  globalThis.CustomEvent = class MockCustomEvent {
    constructor(type, init = {}) {
      this.type = type;
      this.detail = init.detail;
    }
  };
  globalThis.document = { documentElement: root };
  globalThis.window = {
    innerWidth: 1536,
    innerHeight: 864,
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
    },
    addEventListener: (type, fn) => {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener: (type, fn) => {
      listeners.get(type)?.delete(fn);
    },
    dispatchEvent: (event) => {
      dispatched.push(event);
      for (const fn of listeners.get(event.type) || []) fn(event);
      return true;
    },
  };

  try {
    const initResult = initializeDensityPreference();
    assert.deepEqual(initResult, { preference: "auto", resolved: "compact" });
    assert.equal(root.dataset.uiDensity, "auto");
    assert.equal(root.dataset.uiDensityResolved, "compact");
    assert.equal(getDensityPreference(), "auto");
    assert.equal(getResolvedDensity(), "compact");

    // Crossing both thresholds updates resolved density after debounce.
    globalThis.window.innerWidth = 1921;
    globalThis.window.innerHeight = 861;
    for (const fn of listeners.get("resize") || []) fn();
    await new Promise((resolve) => setTimeout(resolve, 160));
    assert.equal(root.dataset.uiDensity, "auto");
    assert.equal(root.dataset.uiDensityResolved, "standard");

    // Explicit lock persists and overrides viewport size
    const manual = setDensityPreference("comfortable");
    assert.deepEqual(manual, { preference: "comfortable", resolved: "comfortable" });
    assert.equal(store.get(DENSITY_STORAGE_KEY), "comfortable");
    assert.equal(root.dataset.uiDensity, "comfortable");
    assert.equal(root.dataset.uiDensityResolved, "comfortable");
    assert.ok(dispatched.some((e) => e.type === DENSITY_CHANGE_EVENT && e.detail.resolved === "comfortable"));

    // Storage event from another tab re-syncs dataset
    store.set(DENSITY_STORAGE_KEY, "compact");
    for (const fn of listeners.get("storage") || []) fn({ key: DENSITY_STORAGE_KEY });
    assert.equal(root.dataset.uiDensity, "compact");
    assert.equal(root.dataset.uiDensityResolved, "compact");
  } finally {
    globalThis.window = prevWindow;
    globalThis.document = prevDocument;
    globalThis.CustomEvent = prevCustomEvent;
  }
});

test("Vue scoped styles never place trailing selectors after :global(...)", () => {
  const srcRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
  const violations = [];
  const walk = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.isFile() && entry.name.endsWith(".vue")) {
        const content = fs.readFileSync(full, "utf8");
        const scopedBlocks = content.matchAll(/<style\b[^>]*\bscoped\b[^>]*>([\s\S]*?)<\/style>/gi);
        for (const match of scopedBlocks) {
          const css = match[1];
          let idx = 0;
          while ((idx = css.indexOf(":global(", idx)) !== -1) {
            let depth = 0;
            let pos = idx + ":global".length;
            for (; pos < css.length; pos++) {
              if (css[pos] === "(") depth++;
              else if (css[pos] === ")") {
                depth--;
                if (depth === 0) {
                  pos++;
                  break;
                }
              }
            }
            const trailing = css.slice(pos).match(/^[^\r\n,{]+/);
            if (trailing && trailing[0].trim()) {
              violations.push(`${path.relative(srcRoot, full)}: ${css.slice(idx, pos + trailing[0].length).trim()}`);
            }
            idx = pos;
          }
        }
      }
    }
  };
  walk(srcRoot);
  assert.deepEqual(violations, []);
});
