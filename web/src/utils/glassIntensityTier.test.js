import assert from "node:assert/strict";
import test from "node:test";
import { createLiquidLensDirective } from "../directives/liquidSdfLens.js";
import { evaluateLiveSdfSurfaceBudget, installGlobalLiquidGlassAutoLens } from "./liquidGlassAutoMount.js";
import { resolveIntensityOpticalProfile } from "./liquidGlassEdgeOptics.js";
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
  stored = "clear";
  send(GLASS_INTENSITY_STORAGE_KEY);
  stored = null;
  send(null);
  assert.deepEqual(changes, ["solid", "tinted", "clear", "tinted"]);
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
  for (const [tier, mode] of [["solid", "disabled"], ["tinted", "gpu-glass"], [undefined, "gpu-glass"], ["clear", "chromium-sdf"]]) {
    if (tier === undefined) root.removeAttribute("data-lg-intensity");
    else root.setAttribute("data-lg-intensity", tier);
    notify();
    for (const el of cards) {
      assert.equal(el.getAttribute("data-lg-lens-mode"), mode);
      assert.equal(el.style.getPropertyValue("--lg-sdf-filter"), tier === "clear" ? "url(#lens)" : "");
    }
    assert.equal(pool.registry.activeSlotCount(), tier === "clear" ? 2 : 0);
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
