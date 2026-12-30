import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { createLiquidLensDirective } from "../directives/liquidSdfLens.js";
import { evaluateLiveSdfSurfaceBudget, installGlobalLiquidGlassAutoLens } from "./liquidGlassAutoMount.js";
import { computeOpticalDispersion, resolveIntensityOpticalProfile } from "./liquidGlassEdgeOptics.js";
import { resolveMobileOpticalProfile } from "./liquidGlassMobileProfile.js";
import {
  GLASS_INTENSITY_CHANGE_EVENT, GLASS_INTENSITY_STORAGE_KEY, applyGlassIntensity,
  createSdfLensRegistry, detectLiquidLensCapability, initializeGlassIntensity,
} from "./liquidGlassSdfLens.js";

const blink = { userAgent: "Chrome/132.0", supportsBackdropBlur: true, prefersReducedTransparency: false };

function element(ownerDocument, className = "") {
  const attrs = new Map();
  const styles = new Map();
  const classes = new Set(className.split(" ").filter(Boolean));
  return {
    nodeType: 1, tagName: "DIV", ownerDocument, isConnected: true, className, dataset: {},
    classList: {
      add: (name) => classes.add(name),
      remove: (name) => classes.delete(name),
      contains: (name) => classes.has(name),
    },
    style: {
      setProperty: (name, value) => styles.set(name, value),
      getPropertyValue: (name) => styles.get(name) || "",
      removeProperty: (name) => styles.delete(name),
    },
    setAttribute(name, value) {
      attrs.set(name, value);
      if (name === "data-lg-intensity") this.dataset.lgIntensity = value;
    },
    getAttribute: (name) => attrs.get(name) ?? null,
    hasAttribute: (name) => attrs.has(name),
    removeAttribute(name) {
      attrs.delete(name);
      if (name === "data-lg-intensity") delete this.dataset.lgIntensity;
    },
    matches: (selector) => selector.split(", ").some((s) => s === "." + className),
    querySelector: () => null,
    getBoundingClientRect: () => ({ width: 320, height: 160, top: 10, left: 0, right: 320, bottom: 170 }),
  };
}

function page(intensity) {
  const win = new EventTarget();
  const doc = { defaultView: win };
  const root = doc.documentElement = element(doc);
  const body = doc.body = element(doc);
  const change = (next) => applyGlassIntensity(next, { doc, win, env: blink });
  if (intensity) change(intensity);
  return { win, doc, root, body, change };
}

// Exercise the real slot pool, replacing only SVG creation and image decoding.
function lenses(doc, async = false) {
  const registry = createSdfLensRegistry({ doc, maxActiveSdfSlots: 30 });
  const pending = [];
  let requests = 0;
  let refs = 0;
  registry.acquire = () => {
    requests++;
    refs++;
    return { key: "same-key", ready: !async, filterId: "lens", filterUrl: "url(#lens)", scale: 74 };
  };
  registry.release = () => { refs--; };
  registry.whenReady = (entry, callback) => {
    pending.push(() => callback(entry));
    return () => {}; // A queued decoder completion can outlive cancellation.
  };
  return { registry, pending, requests: () => requests, refs: () => refs };
}

test("only solid suppresses Blink capability; explicit documents never inherit a global tier", () => {
  const solid = { mode: "disabled", engine: "solid", supportsSvgBackdrop: false };
  const { doc } = page("solid");
  assert.deepEqual(detectLiquidLensCapability({ ...blink, doc }), solid);
  assert.deepEqual(detectLiquidLensCapability({ ...blink, intensity: "solid", tier: "lite" }), solid);
  for (const intensity of ["clear", "tinted"]) {
    assert.equal(detectLiquidLensCapability({ ...blink, doc, intensity }).mode, "chromium-sdf");
  }
  const saved = globalThis.document;
  try {
    globalThis.document = doc;
    assert.deepEqual(detectLiquidLensCapability(blink), solid);
    assert.equal(detectLiquidLensCapability({ ...blink, doc: page().doc }).mode, "chromium-sdf");
  } finally {
    if (saved === undefined) delete globalThis.document;
    else globalThis.document = saved;
  }
  const modal = element(null, "el-dialog");
  modal.querySelector = () => ({ tagName: "TABLE" });
  assert.equal(evaluateLiveSdfSurfaceBudget({ el: modal, tier: "high", width: 640, height: 480 }), "chromium-sdf");
});

test("solid rejects and releases a claimed slot; clear and unset cap at six", () => {
  const doc = { documentElement: { dataset: {} } };
  const pool = createSdfLensRegistry({ doc, maxActiveSdfSlots: 30 });
  const nodes = Array.from({ length: 7 }, () => ({}));
  for (const intensity of [undefined, "clear"]) {
    doc.documentElement.dataset.lgIntensity = intensity;
    assert.deepEqual(nodes.map((node) => pool.claimSlot(node)), [true, true, true, true, true, true, false]);
    doc.documentElement.dataset.lgIntensity = "solid";
    for (const node of nodes) assert.equal(pool.claimSlot(node), false);
    assert.equal(pool.activeSlotCount(), 0);
  }
});

test("initialization listens before rereading storage and falls back to the prepaint tier", () => {
  for (const [stored, expected] of [["solid", "solid"], ["tinted", "tinted"], ["invalid", "clear"], [null, "clear"], [new Error("denied"), "clear"]]) {
    const { doc, root, win } = page("clear");
    const steps = [];
    const listen = win.addEventListener.bind(win);
    win.addEventListener = (type, listener) => {
      steps.push(type);
      listen(type, listener);
    };
    win.localStorage = {
      getItem(key) {
        steps.push(key);
        if (stored instanceof Error) throw stored;
        return stored;
      },
      setItem() { steps.push("write"); },
    };
    assert.equal(initializeGlassIntensity({ doc, win, env: blink }), expected);
    assert.deepEqual(steps, ["storage", GLASS_INTENSITY_STORAGE_KEY]);
    assert.equal(root.dataset.lgIntensity, expected);
    assert.equal(root.classList.contains("lg-fx-sdf"), expected !== "solid");
  }
});

test("storage changes sync once per window without writing back", () => {
  const { doc, root, win } = page();
  let stored = "clear";
  let writes = 0;
  win.localStorage = {
    getItem: (key) => key === GLASS_INTENSITY_STORAGE_KEY ? stored : null,
    setItem: () => { writes++; },
  };
  for (let i = 0; i < 2; i++) assert.equal(initializeGlassIntensity({ doc, win, env: blink }), "clear");
  const changes = [];
  win.addEventListener(GLASS_INTENSITY_CHANGE_EVENT, () => changes.push(root.dataset.lgIntensity));
  const send = (key) => win.dispatchEvent(Object.assign(new Event("storage"), { key }));
  stored = "solid";
  send("unrelated");
  send(GLASS_INTENSITY_STORAGE_KEY);
  assert.equal(root.classList.contains("lg-fx-sdf"), false);
  stored = "invalid";
  send(GLASS_INTENSITY_STORAGE_KEY);
  stored = "tinted";
  send(GLASS_INTENSITY_STORAGE_KEY);
  stored = null;
  send(null);
  assert.deepEqual(changes, ["solid", "clear", "tinted", "clear"]);
  assert.equal(writes, 0);
});

test("auto surfaces share one tinted mode, sleep in solid and wake on either live tier", () => {
  const { win, doc, root, body, change } = page("clear");
  const cards = Array.from({ length: 7 }, () => Object.assign(element(doc, "platter-card"), { parentElement: body }));
  body.querySelectorAll = (selector) => cards.filter((card) => card.matches(selector));
  const observers = new Set();
  class Observer {
    observe(target) { this.target = target; observers.add(target); }
    disconnect() { observers.delete(this.target); }
  }
  const pool = lenses(doc);
  const auto = installGlobalLiquidGlassAutoLens({
    win, doc, registry: pool.registry, capabilityEnv: blink, performanceTier: "high",
    viewportCulling: false, MutationObserverImpl: Observer,
  });
  const modes = () => cards.map((el) => el.getAttribute("data-lg-lens-mode"));
  for (const next of ["clear", "tinted", "solid", "clear", "tinted", "solid", "tinted"]) {
    const before = pool.requests();
    change(next);
    const live = next !== "solid";
    const slots = next === "clear" ? 6 : 0;
    assert.equal(auto.activeCount(), live ? 7 : 0);
    assert.equal(auto.observedCount(), live ? 7 : 0);
    assert.equal(pool.registry.activeSlotCount(), slots);
    assert.equal(pool.refs(), slots);
    assert.equal(root.classList.contains("lg-fx-sdf"), live);
    assert.equal(root.classList.contains("lg-fx-optical"), live);
    assert.equal(observers.has(body), live);
    assert.ok(observers.has(root));
    assert.deepEqual(modes(), cards.map((_, i) => i < slots ? "chromium-sdf" : live ? "gpu-glass" : null));
    if (slots === 0) {
      assert.equal(pool.requests(), before);
      assert.ok(cards.every((card) => !card.style.getPropertyValue("--lg-sdf-filter")));
    }
  }
  auto.destroy();
  change("clear");
  assert.equal(observers.size, 0);
  assert.equal(auto.activeCount(), 0);
  assert.equal(pool.registry.activeSlotCount(), 0);
});

test("pending auto textures cannot overwrite a new mode or release a newer request", () => {
  const { doc, win, body, change } = page("clear");
  const el = Object.assign(element(doc, "admin-topbar"), { parentElement: body });
  el.getBoundingClientRect = () => ({ width: 1024, height: 58 });
  body.querySelectorAll = (selector) => el.matches(selector) ? [el] : [];
  const pool = lenses(doc, true);
  const auto = installGlobalLiquidGlassAutoLens({
    doc, win, registry: pool.registry, capabilityEnv: blink, performanceTier: "high", viewportCulling: false,
  });
  assert.equal(pool.pending.length, 1);
  change("tinted");
  assert.equal(pool.refs(), 0);
  change("clear");
  pool.pending.shift()();
  assert.equal(pool.refs(), 1);
  assert.equal(el.style.getPropertyValue("--lg-sdf-filter"), "");
  pool.pending.shift()();
  assert.equal(el.style.getPropertyValue("--lg-sdf-filter"), "url(#lens)");
  change("solid");
  assert.equal(pool.refs(), 0);
  assert.equal(el.style.getPropertyValue("--lg-sdf-filter"), "");
  auto.destroy();
});

test("directives share root observation, deduplicate events and disconnect on last unmount", () => {
  const { doc, win, root, change } = page("clear");
  let notify;
  let observed = 0;
  let disconnected = 0;
  win.MutationObserver = class {
    constructor(callback) { notify = callback; }
    observe(target, options) {
      assert.equal(target, root);
      assert.deepEqual(options, { attributes: true, attributeFilter: ["data-lg-intensity"] });
      observed++;
    }
    disconnect() { disconnected++; }
  };
  const directive = createLiquidLensDirective(blink);
  const pool = lenses(doc);
  const cards = [element(doc, "login-panel"), element(doc, "platter-card")];
  for (const el of cards) directive.mounted(el, { value: { registry: pool.registry, viewportCulling: false } });
  assert.equal(observed, 1);
  assert.equal(pool.refs(), 2);
  for (const [tier, mode] of [["solid", "disabled"], ["tinted", "gpu-glass"], [undefined, "chromium-sdf"], ["clear", "chromium-sdf"]]) {
    if (tier === undefined) root.removeAttribute("data-lg-intensity");
    else root.setAttribute("data-lg-intensity", tier);
    notify();
    const usesSdf = tier === undefined || tier === "clear";
    for (const el of cards) {
      assert.equal(el.getAttribute("data-lg-lens-mode"), mode);
      assert.equal(el.style.getPropertyValue("--lg-sdf-filter"), usesSdf ? "url(#lens)" : "");
    }
    assert.equal(pool.registry.activeSlotCount(), usesSdf ? 2 : 0);
    assert.equal(root.classList.contains("lg-fx-optical"), tier !== "solid");
  }
  directive.beforeUnmount(cards[0]);
  assert.equal(disconnected, 0);
  change("tinted");
  assert.equal(pool.refs(), 0);
  notify();
  const before = pool.requests();
  change("clear");
  assert.equal(pool.requests(), before + 1);
  notify();
  assert.equal(pool.requests(), before + 1);
  directive.beforeUnmount(cards[1]);
  assert.equal(disconnected, 1);
  assert.equal(pool.refs(), 0);
  change("tinted");
  change("clear");
  assert.equal(pool.requests(), before + 1);
});

test("directive never commits stale decodes, including reuse of the same texture after switching back", () => {
  const { doc, change, root } = page("clear");
  const el = element(doc);
  const pool = lenses(doc, true);
  const directive = createLiquidLensDirective(blink);
  directive.mounted(el, { value: { registry: pool.registry, viewportCulling: false } });
  const filter = () => el.style.getPropertyValue("--lg-sdf-filter");
  for (const [next, mode] of [["tinted", "gpu-glass"], ["solid", "disabled"]]) {
    assert.equal(pool.pending.length, 1);
    el.setAttribute("data-lg-sdf-ready", "1");
    change(next);
    pool.pending.shift()();
    assert.equal(filter(), "");
    assert.equal(el.hasAttribute("data-lg-sdf-ready"), false);
    assert.equal(el.getAttribute("data-lg-lens-mode"), mode);
    assert.equal(pool.registry.activeSlotCount(), 0);
    assert.equal(pool.refs(), 0);
    change("clear");
  }
  const stale = pool.pending.shift();
  change("tinted");
  change("clear");
  stale();
  assert.equal(filter(), "");
  assert.equal(pool.refs(), 1);
  pool.pending.shift()();
  assert.equal(filter(), "url(#lens)");
  change("solid");
  assert.equal(filter(), "");
  change("tinted");
  assert.equal(el.getAttribute("data-lg-lens-mode"), "gpu-glass");
  change("clear");
  root.setAttribute("data-lg-intensity", "tinted");
  pool.pending.shift()();
  assert.equal(filter(), "");
  assert.equal(pool.registry.activeSlotCount(), 0);
  directive.beforeUnmount(el);
  change("clear");
  assert.equal(pool.requests(), 5);
  assert.equal(pool.refs(), 0);
});

test("topbar keeps clear optics and avoids a second blur on tinted desktop and mobile", () => {
  for (const [profile, clearBlur, clearGain, oldTintedGain] of [
    [(tier) => resolveIntensityOpticalProfile(tier, "topbar"), [1, 0.9], 0.83, 0.74],
    [(tier) => resolveMobileOpticalProfile(tier, true, false, false), [2.5, 2], 0.71, 0.62],
  ]) {
    const clear = profile("clear");
    const tinted = profile("tinted");
    assert.equal(clear.specularGain, clearGain);
    assert.ok(tinted.specularGain > 0 && tinted.specularGain < oldTintedGain);
    for (const key of ["preBlur", "centerBlur", "edgeBlur", "coreBlur"]) {
      assert.deepEqual(tinted[key], [0, 0]);
      assert.deepEqual(clear[key], clearBlur);
    }
  }
});

test("unset data-lg-intensity acquires full clear Snell optics instead of tinted fallback", () => {
  assert.deepEqual(resolveIntensityOpticalProfile(undefined, "card"), resolveIntensityOpticalProfile("clear", "card"));
  assert.equal(computeOpticalDispersion(), computeOpticalDispersion({ intensity: "clear" }));

  const { doc } = page();
  const byId = new Map();
  const makeNode = (tag) => {
    const attrs = new Map();
    const children = [];
    const node = {
      tagName: tag,
      parentNode: null,
      children,
      get firstChild() { return children[0] || null; },
      setAttribute(name, value) {
        attrs.set(name, String(value));
        if (name === "id") byId.set(String(value), node);
      },
      getAttribute: (name) => attrs.get(name) ?? null,
      appendChild(child) {
        child.parentNode = node;
        children.push(child);
        return child;
      },
      remove() {
        if (!node.parentNode) return;
        const idx = node.parentNode.children.indexOf(node);
        if (idx >= 0) node.parentNode.children.splice(idx, 1);
        node.parentNode = null;
      },
      querySelector(sel) { return children.find((c) => c.tagName === sel) || null; },
    };
    return node;
  };
  doc.body.children = [];
  doc.body.appendChild = (child) => { child.parentNode = doc.body; doc.body.children.push(child); return child; };
  doc.getElementById = (id) => byId.get(id) || null;
  doc.createElementNS = (_ns, tag) => makeNode(tag);

  const registry = createSdfLensRegistry({ doc });
  const unsetEntry = registry.acquire({ preset: "card", width: 320, height: 120 });
  const clearEntry = registry.acquire({ preset: "card", width: 320, height: 120, intensity: "clear" });
  const tintedEntry = registry.acquire({ preset: "card", width: 320, height: 120, intensity: "tinted" });

  assert.equal(unsetEntry.intensity, "clear");
  assert.equal(unsetEntry.key, clearEntry.key);
  assert.equal(unsetEntry.scale, clearEntry.scale);
  assert.equal(tintedEntry.intensity, "tinted");
  assert.notEqual(unsetEntry.key, tintedEntry.key);
  assert.ok(unsetEntry.scale > tintedEntry.scale);
  registry.clear();
});

test("SDF backdrop-filter rules evaluate --lg-sdf-filter directly on glass elements (never via :root/html custom properties)", () => {
  const stylesDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../styles");
  const cssFiles = fs.readdirSync(stylesDir).filter((name) => name.endsWith(".css")).sort();
  assert.ok(cssFiles.length > 0);

  const definedCustomProps = new Set();
  const strippedFiles = cssFiles.map((name) => {
    const stripped = fs.readFileSync(path.join(stylesDir, name), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
    for (const match of stripped.matchAll(/(--[a-zA-Z0-9_-]+)\s*:/g)) definedCustomProps.add(match[1]);
    return { name, stripped };
  });

  const splitTopLevel = (str, sepRe) => {
    const parts = [];
    let depth = 0, start = 0;
    for (let i = 0; i < str.length; i += 1) {
      const ch = str[i];
      if (ch === "(") depth += 1;
      else if (ch === ")" && depth > 0) depth -= 1;
      else if (depth === 0 && sepRe.test(ch)) {
        const piece = str.slice(start, i).trim();
        if (piece) parts.push(piece);
        start = i + 1;
      }
    }
    const tail = str.slice(start).trim();
    if (tail) parts.push(tail);
    return parts;
  };
  const stripNotPseudo = (sel) => {
    let out = "";
    for (let i = 0; i < sel.length; i += 1) {
      if (sel.slice(i, i + 5) === ":not(") {
        let depth = 1;
        i += 5;
        while (i < sel.length && depth > 0) {
          if (sel[i] === "(") depth += 1;
          else if (sel[i] === ")") depth -= 1;
          i += 1;
        }
        i -= 1;
      } else {
        out += sel[i];
      }
    }
    return out;
  };

  const exactSdfVarRe = /var\(\s*--lg-sdf-filter\s*(?=[,)])/;
  let directSdfBackdropCount = 0;
  for (const { name, stripped } of strippedFiles) {
    // Custom properties are resolved at the element where they are declared (e.g. :root/html),
    // where element-scoped --lg-sdf-filter does not exist, turning the token into guaranteed-invalid
    // and collapsing descendant backdrop-filter to "none" (CSS IACVT).
    const badCustomProps = stripped.match(/--[a-zA-Z0-9_-]+\s*:[^;{}]*var\(\s*--lg-sdf-filter\s*(?=[,)])[^;{}]*/g) || [];
    assert.deepEqual(badCustomProps, [], `${name} must never reference var(--lg-sdf-filter) inside a custom property declaration`);

    // Verify every active chromium-sdf rule's final effective backdrop-filter declaration
    // directly composes var(--lg-sdf-filter) and only references defined companion tokens.
    const blockRe = /([^{}@;]+)\{([^{}]+)\}/g;
    let m;
    while ((m = blockRe.exec(stripped)) !== null) {
      const selector = m[1].trim();
      const body = m[2];
      const positiveSelector = stripNotPseudo(selector);
      if (!positiveSelector.includes('[data-lg-lens-mode="chromium-sdf"]')) continue;
      if (/(?:\.lg-scrolling|\[data-lg-intensity="solid"\]|\[data-lg-quality="(?:lite|minimal)"\])/.test(positiveSelector)) continue;
      const targetsSdfSelf = splitTopLevel(positiveSelector, /,/).some((item) => {
        const compounds = splitTopLevel(item, /[\s>+~]/);
        const subject = compounds[compounds.length - 1] || "";
        return subject.includes('[data-lg-lens-mode="chromium-sdf"]');
      });
      if (!targetsSdfSelf) continue;

      const pickEffectiveDecl = (targetProp) => {
        let normalVal = null;
        let importantVal = null;
        for (const rawDecl of body.split(";")) {
          const colonIdx = rawDecl.indexOf(":");
          if (colonIdx === -1) continue;
          const prop = rawDecl.slice(0, colonIdx).trim().toLowerCase();
          if (prop !== targetProp) continue;
          const val = rawDecl.slice(colonIdx + 1).trim();
          if (/!\s*important\s*$/i.test(val)) {
            importantVal = val;
          } else {
            normalVal = val;
          }
        }
        return importantVal !== null ? importantVal : normalVal;
      };

      const finalBackdropVal = pickEffectiveDecl("backdrop-filter");
      const finalWebkitBackdropVal = pickEffectiveDecl("-webkit-backdrop-filter");
      if (finalBackdropVal === null) continue;
      assert.match(finalBackdropVal, exactSdfVarRe, `${name} selector "${selector}" must include exact var(--lg-sdf-filter) in final backdrop-filter`);
      const stdTokens = Array.from(finalBackdropVal.matchAll(/var\(\s*(--[a-zA-Z0-9_-]+)\s*(?=[,)])/g), (x) => x[1]);
      const stdCompanionTokens = stdTokens.filter((tok) => tok !== "--lg-sdf-filter");
      for (const tok of stdCompanionTokens) {
        assert.ok(definedCustomProps.has(tok), `${name} selector "${selector}" references undefined token ${tok} in backdrop-filter`);
      }
      assert.ok(finalWebkitBackdropVal !== null, `${name} selector "${selector}" must declare matching -webkit-backdrop-filter`);
      const webkitTokens = Array.from(finalWebkitBackdropVal.matchAll(/var\(\s*(--[a-zA-Z0-9_-]+)\s*(?=[,)])/g), (x) => x[1]);
      assert.ok(stdCompanionTokens.length > 0, `${name} selector "${selector}" must keep companion filter tokens alongside var(--lg-sdf-filter)`);
      assert.deepEqual(
        webkitTokens,
        stdCompanionTokens,
        `${name} selector "${selector}" -webkit-backdrop-filter tokens must match standard backdrop-filter companion tokens`,
      );
      directSdfBackdropCount += 1;
    }
  }
  // Covers liquid-glass.css (.lg-sdf-lens) + liquid-glass-tokens-2026.css (5 rules) + liquid-glass-audit-fixes.css (1 rule).
  assert.equal(directSdfBackdropCount, 7, `expected 7 direct chromium-sdf backdrop-filter rules, found ${directSdfBackdropCount}`);
});
