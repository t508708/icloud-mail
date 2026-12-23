import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { compileScript, compileTemplate, parse } from "@vue/compiler-sfc";
import postcss from "postcss";
import { createApprovalRefreshScheduler, isApprovalStreamSignal, isResyncStreamSignal, isViewSyncStreamSignal } from "../composables/useApprovalRealtimeSync.js";
import { createFrameEventBatcher, createStreamSignals } from "../composables/cockpit/cockpitStreamState.js";
import { createSdfLensRegistry } from "./liquidGlassSdfLens.js";
import { buildDualZoneSdfFilterElement } from "./liquidGlassFilterBuilder.js";
import { AUTO_LENS_SELECTOR_GROUPS, evaluateLiveSdfSurfaceBudget, isGpuGlassOnlySurface } from "./liquidGlassAutoMount.js";
import { vRiverMove } from "../components/cockpit/riverMove.js";
import { riskCountdown, riskDeadlineMs, trustedPhoneLabel } from "./securityRiskPresentation.js";
import { opsSecuritySectionEn, opsSecuritySectionZh } from "../i18n/locales/sections/opsSecurity.js";
import { resolveStreamBadge } from "../composables/cockpit/useRealtimeCockpitStream.js";

function fakeClock() {
  let now = 0, nextId = 0;
  const jobs = new Map();
  return {
    now: () => now,
    setTimeout(fn, delay) { const id = nextId++; jobs.set(id, { fn, at: now + delay }); return id; },
    clearTimeout(id) { jobs.delete(id); },
    async tick(ms) {
      const end = now + ms;
      for (;;) {
        const next = [...jobs].filter(([, job]) => job.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
        if (!next) break;
        now = next[1].at;
        jobs.delete(next[0]);
        next[1].fn();
        await new Promise(setImmediate);
      }
      now = end;
    },
  };
}
const background = { source: "sse", signal: { event: { kind: "mail_sync" } } };

test("approval classification excludes maintenance and examines every event in a batch", () => {
  for (const action of ["challenge", "approval", "aps_approval", "2fa", "auth_challenge", "trusted_device"]) {
    assert.equal(isApprovalStreamSignal({ event: { action } }), true, action);
  }
  for (const action of ["sync", "keepalive", "self_heal", "heal", "account", "device", "store", "icloud", "family", "readiness"]) {
    assert.equal(isApprovalStreamSignal({ event: { action } }), false, action);
    assert.equal(isViewSyncStreamSignal({ event: { action } }), true, action);
  }
  assert.equal(isApprovalStreamSignal({ type: "resync" }), false);
  assert.equal(isResyncStreamSignal({ type: "resync" }), true);
  assert.equal(isResyncStreamSignal({ event: { action: "mail_sync" } }), false);
  assert.equal(isViewSyncStreamSignal({ type: "resync" }), true);
  assert.equal(isApprovalStreamSignal({ events: [{ kind: "mail_sync" }, { category: "auth_challenge" }] }), true);
});

test("continuous background events refresh at most once per 2500ms without postponing forever", async () => {
  const clock = fakeClock(), starts = [];
  const scheduler = createApprovalRefreshScheduler(() => { starts.push(clock.now()); }, { timers: clock, now: clock.now });
  for (let i = 0; i < 100; i++) { scheduler.schedule(background); await clock.tick(100); }
  assert.deepEqual(starts, [2500, 5000, 7500, 10000]);
  scheduler.cancel();
});

test("an API mutation bypasses pending background delay and cannot be displaced by later SSE", async () => {
  const clock = fakeClock(), calls = [];
  const scheduler = createApprovalRefreshScheduler(meta => calls.push([clock.now(), meta.source]), { timers: clock, now: clock.now });
  scheduler.schedule(background);
  await clock.tick(50);
  scheduler.schedule({ source: "api-mutation" });
  await clock.tick(50);
  scheduler.schedule(background);
  await clock.tick(69);
  assert.deepEqual(calls, []);
  await clock.tick(1);
  assert.deepEqual(calls, [[170, "api-mutation"]]);
  await clock.tick(3000);
  assert.equal(calls.length, 1);
});

test("approval SSE and component actions each retain the short debounce", async () => {
  const clock = fakeClock(), calls = [];
  const scheduler = createApprovalRefreshScheduler(meta => calls.push(meta.source), { timers: clock, now: clock.now });
  scheduler.schedule({ source: "sse", signal: { event: { action: "approval_received" } } });
  await clock.tick(120);
  scheduler.schedule({ source: "inbox-action" });
  await clock.tick(120);
  assert.deepEqual(calls, ["sse", "inbox-action"]);
});

test("high-priority actions preempt slow in-flight background refreshes while merging concurrent high-priority events", async () => {
  const clock = fakeClock(), calls = [];
  const resolvers = [];
  const scheduler = createApprovalRefreshScheduler(meta => {
    calls.push([clock.now(), meta.source]);
    return new Promise(done => { resolvers.push(done); });
  }, { timers: clock, now: clock.now });
  scheduler.schedule(background);
  await clock.tick(2500);
  for (let i = 0; i < 20; i++) { scheduler.schedule(background); await clock.tick(200); }
  // High-priority api-mutation preempts the still-running background SSE refresh after short debounce
  scheduler.schedule({ source: "api-mutation" });
  await clock.tick(120);
  assert.deepEqual(calls, [[2500, "sse"], [6620, "api-mutation"]]);
  // While high-priority refresh is running, another high-priority event waits instead of stacking
  scheduler.schedule({ source: "sse", signal: { type: "resync" } });
  await clock.tick(200);
  assert.equal(calls.length, 2);
  // Stale background completion must not prematurely unlock the newer high-priority run
  resolvers[0]();
  await new Promise(setImmediate);
  await clock.tick(0);
  assert.equal(calls.length, 2);
  // Once the active high-priority run finishes, the queued resync fires immediately
  resolvers[1]();
  await new Promise(setImmediate);
  await clock.tick(0);
  assert.deepEqual(calls, [[2500, "sse"], [6620, "api-mutation"], [6820, "sse"]]);
  resolvers[2]();
  scheduler.cancel();
});

test("resync signal runs on the high-priority short debounce instead of 2500ms background throttle", async () => {
  const clock = fakeClock(), calls = [];
  const scheduler = createApprovalRefreshScheduler(meta => calls.push([clock.now(), meta.signal?.type]), { timers: clock, now: clock.now });
  scheduler.schedule({ source: "sse", signal: { type: "resync" } });
  await clock.tick(119);
  assert.deepEqual(calls, []);
  await clock.tick(1);
  assert.deepEqual(calls, [[120, "resync"]]);
  scheduler.cancel();
});

test("unmount cancellation drops queued work even while a request is settling", async () => {
  const clock = fakeClock(); let calls = 0, resolve;
  const scheduler = createApprovalRefreshScheduler(() => { calls++; return new Promise(done => { resolve = done; }); }, { timers: clock, now: clock.now });
  scheduler.schedule({ source: "account-update" });
  await clock.tick(120);
  scheduler.schedule(background);
  scheduler.cancel();
  resolve();
  await new Promise(setImmediate);
  await clock.tick(10000);
  assert.equal(calls, 1);
});

test("request rejection does not prevent a later manual refresh", async () => {
  const clock = fakeClock(); let calls = 0;
  const scheduler = createApprovalRefreshScheduler(() => { if (++calls === 1) throw Error("request failed"); }, { timers: clock, now: clock.now });
  scheduler.schedule({ source: "api-mutation" }); await clock.tick(120);
  scheduler.schedule({ source: "api-mutation" }); await clock.tick(120);
  assert.equal(calls, 2);
});

test("stream commits combine 200ms of events and drain exactly once", async () => {
  const clock = fakeClock(), flushes = [], drains = [];
  const batcher = createFrameEventBatcher({ batchMs: 200, timers: clock, onFlush: batch => flushes.push(batch), onDrain: batch => drains.push(batch) });
  batcher.push({ uid: "a" }); await clock.tick(100);
  batcher.push({ uid: "b" }); await clock.tick(99);
  assert.equal(flushes.length, 0);
  await clock.tick(1);
  assert.deepEqual(flushes, [[{ uid: "a" }, { uid: "b" }]]);
  assert.deepEqual(drains, flushes);
  batcher.push({ uid: "c" });
  assert.deepEqual(batcher.drain(), [{ uid: "c" }]);
  await clock.tick(300);
  assert.equal(flushes.length, 1);
  assert.equal(drains.length, 2);
  batcher.push({ uid: "d" }); batcher.clear(); await clock.tick(300);
  assert.equal(drains.length, 2);
});

test("batch notifications keep approval events visible among ordinary sync events", () => {
  const signals = createStreamSignals(), received = [];
  const off = signals.onStreamSignal(signal => received.push(signal));
  const events = [{ kind: "mail_sync" }, { category: "auth_challenge" }, { kind: "device_renewal" }];
  signals.notifyBatch(events);
  assert.equal(received.length, 1);
  assert.equal(received[0].event, events[1]);
  assert.equal(received[0].events, events);
  off();
});

test("global SDF slot cap stays at six even with larger caller overrides", () => {
  const registry = createSdfLensRegistry({ doc: { documentElement: { dataset: {} } }, maxActiveSdfSlots: 30 });
  const nodes = Array.from({ length: 7 }, () => ({ isConnected: true }));
  assert.deepEqual(nodes.map(node => registry.claimSlot(node, 40)), [true, true, true, true, true, true, false]);
  registry.releaseSlot(nodes[1]);
  assert.equal(registry.claimSlot(nodes[6], 40), true);
  assert.equal(evaluateLiveSdfSurfaceBudget({ el: { tagName: "TABLE" }, tier: "high", width: 1200, height: 700 }), "gpu-glass");
  assert.equal(AUTO_LENS_SELECTOR_GROUPS.some(g => g.group === "sidebar"), true);
  const modalWithTable = {
    tagName: "DIV",
    classList: { contains: cls => cls === "el-dialog" },
    matches: sel => sel.includes(".el-dialog"),
    querySelector: () => ({ tagName: "TABLE" }),
  };
  assert.equal(isGpuGlassOnlySurface(modalWithTable), false);
  assert.equal(evaluateLiveSdfSurfaceBudget({ el: modalWithTable, tier: "high", width: 640, height: 480 }), "chromium-sdf");
});

function riverFixture() {
  const counts = { geometry: 0, style: 0, animations: 0, disconnect: 0 };
  const observers = [];
  class Observer {
    constructor(callback) { this.callback = callback; observers.push(this); }
    observe() {}
    disconnect() { counts.disconnect++; }
  }
  const win = { ResizeObserver: Observer, MutationObserver: Observer, addEventListener() {}, removeEventListener() {},
    matchMedia: () => ({ matches: false }), getComputedStyle() { counts.style++; return { getPropertyValue: key => key === "--lg-dur-stream" ? "260ms" : "ease-out" }; } };
  const row = () => ({ top: 0, classList: { contains: () => false }, getBoundingClientRect() { counts.geometry++; return { top: this.top }; }, animate() { counts.animations++; return { cancel() {} }; } });
  const list = { animate() {}, children: [row()], ownerDocument: { defaultView: win, documentElement: {} }, getBoundingClientRect() { counts.geometry++; return { top: 0 }; } };
  return { counts, observers, list, row };
}

test("multi-event insertion skips both FLIP geometry passes", () => {
  const { list, counts } = riverFixture();
  vRiverMove.beforeUpdate(list, { oldValue: [{ uid: "old" }], value: [{ uid: "a" }, { uid: "b" }, { uid: "old" }] });
  vRiverMove.updated(list);
  assert.equal(counts.geometry, 0);
  assert.equal(counts.style, 0);
  vRiverMove.beforeUnmount(list);
});

test("single-event moves reuse computed CSS values until a theme or size change", t => {
  const { list, counts, observers } = riverFixture();
  let now = 1000;
  t.mock.method(Date, "now", () => now);
  let items = [{ uid: "old" }];
  const insert = () => {
    const next = [{ uid: String(now) }, ...items];
    vRiverMove.beforeUpdate(list, { oldValue: items, value: next });
    list.children[0].top += 20;
    vRiverMove.updated(list);
    items = next;
    now += 1000;
  };
  insert(); insert();
  assert.equal(counts.style, 1);
  assert.equal(counts.animations, 2);
  observers[1].callback();
  insert();
  assert.equal(counts.style, 2);
  vRiverMove.beforeUnmount(list);
  assert.equal(counts.disconnect, 2);
});

test("consecutive 200ms single-event batches skip FLIP while a quiet insertion still moves", t => {
  const { list, counts } = riverFixture();
  let now = 1000;
  t.mock.method(Date, "now", () => now);
  const insert = (oldValue, value) => {
    vRiverMove.beforeUpdate(list, { oldValue, value });
    list.children[0].top += 20;
    vRiverMove.updated(list);
  };
  insert([], [{ uid: "a" }]);
  const reads = counts.geometry;
  now += 200;
  insert([{ uid: "a" }], [{ uid: "b" }, { uid: "a" }]);
  now += 200;
  insert([{ uid: "b" }, { uid: "a" }], [{ uid: "c" }, { uid: "b" }, { uid: "a" }]);
  assert.equal(counts.geometry, reads);
  assert.equal(counts.animations, 1);
  now += 500;
  insert([{ uid: "c" }], [{ uid: "d" }, { uid: "c" }]);
  assert.equal(counts.animations, 2);
  vRiverMove.beforeUnmount(list);
  assert.equal(resolveStreamBadge().pulsing, false);
});

test("risk hold countdown accepts either deadline and never becomes negative", () => {
  const now = Date.parse("2026-12-21T00:00:00Z");
  assert.deepEqual(riskCountdown({ cooldown_until: "2026-12-24T00:00:00Z" }, now), { hours: 72, minutes: 0, seconds: 0, total: 259200 });
  assert.equal(riskCountdown({ frozen_until: new Date(now + 1001).toISOString() }, now).seconds, 2);
  assert.equal(riskCountdown({ frozen_until: new Date(now - 1).toISOString() }, now).total, 0);
  assert.equal(riskCountdown({}, now), null);
  assert.equal(riskDeadlineMs({ cooldown_until: "invalid" }), null);
  assert.equal(riskDeadlineMs({ frozen_until: (now + 1000) / 1000 }), now + 1000);
  assert.equal(riskDeadlineMs({ frozen_until: now + 1000 }), now + 1000);
  assert.equal(riskDeadlineMs({ frozen_until: "0001-01-01T00:00:00Z", cooldown_until: now + 1000 }), now + 1000);
});

test("phone labels preserve backend masking and normalize dial codes", () => {
  assert.equal(trustedPhoneLabel({ masked_sample: "+86 *** 1234" }), "+86 *** 1234");
  assert.equal(trustedPhoneLabel({ dial_code: "+86", last_digits: "1234" }), "+86 ••••1234");
  assert.equal(trustedPhoneLabel({ dial_code: "1", last_digits: "42" }), "+1 ••••42");
});

test("new risk messages are present in both languages", () => {
  const en = opsSecuritySectionEn.securitySec.antiBan.riskGraph;
  const zh = opsSecuritySectionZh.securitySec.antiBan.riskGraph;
  for (const key of ["phoneTitle", "phoneHint", "phoneEmpty", "phoneCandidate", "phoneLinked", "phoneSources", "phoneLastSeen", "frozenTitle", "frozenHint", "frozenRemaining", "frozenEnds", "frozenExpired", "unfreezeFailed"]) {
    assert.ok(en[key] && zh[key], key);
    assert.equal(/[\u4e00-\u9fff]/.test(en[key]), false, key);
  }
});

test("SDF texture interpolation and directional specular composition stay intact", () => {
  const doc = { createElementNS(ns, tag) { return {
    tag, attrs: {}, children: [],
    setAttribute(key, value) { this.attrs[key] = value; },
    setAttributeNS(ns, key, value) { this.attrs[key] = value; },
    appendChild(child) { this.children.push(child); },
  }; } };
  const filter = buildDualZoneSdfFilterElement({ targetDoc: doc, filterId: "focus", width: 400, height: 200,
    dynamicScale: 70, maxMonotonicScaleB: 80, optical: { centerBlur: [0, 0], edgeBlur: [0, 0], specularGain: 0.5 },
    rendered: { dataUrl: "/map.png", specularDataUrl: "/specular.png" } });
  const mask = filter.children.find(node => node.attrs.result === "edgeMaskRaw");
  for (const channel of mask.children.filter(node => ["feFuncR", "feFuncG"].includes(node.tag))) {
    assert.equal(channel.attrs.type, "table");
    const values = channel.attrs.tableValues.split(" ").map(Number);
    assert.equal(values.length, 256);
    assert.equal(values[128], 0);
  }
  const blend = filter.children.find(node => node.tag === "feBlend");
  assert.equal(blend.attrs.mode, "screen");
  assert.equal(blend.attrs.in2, "specularLit");
  assert.equal(filter.children.find(node => node.attrs.result === "refracted").attrs.in2, "SourceGraphic");
});

test("changed Vue scripts, templates and local imports parse without errors", () => {
  const files = ["App.vue", "layouts/AdminLayout.vue", "components/security/SystemVersionBadge.vue",
    "components/security/AntiBanRiskGraphPanel.vue", "views/AccountsView.vue", "views/ChallengesInboxView.vue",
    "views/DashboardView.vue", "views/ObservabilityView.vue", "views/SecurityView.vue"];
  for (const file of files) {
    const url = new URL(`../${file}`, import.meta.url);
    const { descriptor, errors } = parse(readFileSync(url, "utf8"), { filename: file });
    assert.deepEqual(errors, [], file);
    const script = compileScript(descriptor, { id: file });
    const template = compileTemplate({ source: descriptor.template.content, filename: file, id: file,
      compilerOptions: { bindingMetadata: script.bindings } });
    assert.deepEqual(template.errors, [], file);
    for (const { source } of Object.values(script.imports || {})) {
      if (source.startsWith(".")) assert.ok(existsSync(new URL(source, url)), `${file}: ${source}`);
    }
    for (const style of descriptor.styles) postcss.parse(style.content, { from: file });
  }
});

test("glass styles parse and fixed-column gradients conceal underlying text in both themes", () => {
  const names = ["index.css", "liquid-glass.css", "liquid-glass-pages.css", "liquid-glass-audit-fixes.css", "liquid-glass-tokens-2026.css"];
  const sheets = names.map(name => postcss.parse(readFileSync(new URL(`../styles/${name}`, import.meta.url), "utf8"), { from: name }));
  const tokens = sheets.at(-1);
  let fills = 0;
  tokens.walkDecls("--lg-table-fixed-glass-bg", declaration => {
    const alphas = [...declaration.value.matchAll(/rgba\([^,]+,[^,]+,[^,]+,\s*([\d.]+)\)/g)].map(match => Number(match[1]));
    assert.ok(alphas.length >= 2 && alphas.every(alpha => alpha >= 0.99), declaration.parent.selector);
    fills++;
  });
  assert.ok(fills >= 4);
  const fixedRule = tokens.nodes.find(node => node.type === "rule" && node.selector.includes(".pool-table td.is-sticky-left")
    && node.nodes.some(declaration => declaration.prop === "backdrop-filter"));
  assert.ok(fixedRule);
  for (const prop of ["backdrop-filter", "-webkit-backdrop-filter"]) {
    assert.ok(fixedRule.nodes.some(declaration => declaration.prop === prop && declaration.value === "none" && declaration.important));
  }
  const glass = sheets.map(sheet => sheet.toString()).join("\n");
  assert.doesNotMatch(glass, /lg-legacy-frosted-v1|lg-refract-rim|--lg-caustic-noise|--lg-lite-(?:surface|topbar|sidebar|modal)-bg/);
  const thumbRules = sheets.flatMap(sheet => {
    const rules = [];
    sheet.walkRules(".lg-segmented__thumb", rule => rules.push(rule));
    return rules;
  });
  assert.ok(thumbRules.length);
  for (const rule of thumbRules) for (const declaration of rule.nodes) {
    if (["transition", "will-change"].includes(declaration.prop)) assert.doesNotMatch(declaration.value, /\bwidth\b/);
  }
});
