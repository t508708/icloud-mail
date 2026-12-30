import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { normalizeRecord, F } from "../api/admin/schema.js";
import { normalizeNativeAuthStatus } from "../api/admin/nativeFamilyNormalizers.js";
import { installCommunityDomGuard } from "../config/community.js";
import {
  applyLoadedAccountToForm,
  createInitialAccountFormState,
} from "../composables/account-form/useAccountFormValidation.js";
import { useAbortableSlot, useAsyncAction } from "../composables/useAsyncAction.js";
import { useManagedPolling } from "../composables/useManagedPolling.js";
import { getCurrentLocale, setLocale, t, useI18n } from "../i18n/index.js";
import { autoLoginPayload, normalizeAutoLoginConfig } from "./autoLogin.js";
import {
  createLocalizedLookup,
  createLocalizedMap,
  toNonNegInt,
  toNonNegIntOrNull,
} from "./coerce.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "../..");

function readWebFile(relPath) {
  return fs.readFileSync(path.join(WEB_ROOT, relPath), "utf8");
}

test("[P1-8] account-switch reset & cross-account mutation guards stay wired in Vue panels", () => {
  const connSrc = readWebFile("src/components/AppleConnectionPanel.vue");
  assert.match(
    connSrc,
    /watch\(\s*\(\)\s*=>\s*props\.accountId[\s\S]*?localCodeLoading\.value\s*=\s*false/,
    "AppleConnectionPanel must reset localCodeLoading on account switch",
  );

  const detailSrc = readWebFile("src/views/AccountDetailView.vue");
  assert.match(
    detailSrc,
    /watch\([\s\S]*?appleLocalCodeFilling\.value\s*=\s*false/,
    "AccountDetailView must reset appleLocalCodeFilling on route/account switch",
  );

  const familySrc = readWebFile("src/components/AppleFamilyPanel.vue");
  for (const fnName of ["setWarmupExempt", "clearFamilyObserve"]) {
    const startIdx = familySrc.indexOf(`async function ${fnName}`);
    assert.ok(startIdx >= 0, `AppleFamilyPanel should define async function ${fnName}`);
    const slice = familySrc.slice(startIdx, startIdx + 1600);
    assert.match(slice, /const\s+targetAccountId\s*=\s*props\.accountId/, `${fnName} must snapshot targetAccountId`);
    assert.match(slice, /const\s+valid\s*=\s*createGuard\(\)/, `${fnName} must create generation guard`);
    assert.ok((slice.match(/if\s*\(\s*!valid\(\)\s*\)\s*return/g) || []).length >= 2, `${fnName} must guard after each await`);
  }
  assert.match(
    familySrc,
    /watch\(\s*\(\)\s*=>\s*props\.accountId[\s\S]*?warmupActionLoading\.value\s*=\s*false[\s\S]*?familyObserveLoading\.value\s*=\s*false/,
    "AppleFamilyPanel must reset warmupActionLoading and familyObserveLoading on account switch",
  );
  for (const fnName of ["submitNativeLogin", "submitNativeVerification"]) {
    const startIdx = familySrc.indexOf(`async function ${fnName}`);
    assert.ok(startIdx >= 0, `AppleFamilyPanel should define async function ${fnName}`);
    const nextFnIdx = familySrc.indexOf("\nasync function ", startIdx + 1);
    const slice = familySrc.slice(startIdx, nextFnIdx > startIdx ? nextFnIdx : startIdx + 3000);
    assert.match(
      slice,
      /await\s+loadLocalState\([\s\S]*?if\s*\(\s*!valid\(\)\s*\)\s*return/,
      `${fnName} must check valid() after await loadLocalState()`,
    );
  }
});

test("[P1-8] useAsyncAction aborts post-confirm mutation on reset() and useAbortableSlot cancels stale calls", async () => {
  let resolveConfirm;
  let submitted = false;
  const action = useAsyncAction({
    confirmBox: () =>
      new Promise((resolve) => {
        resolveConfirm = resolve;
      }),
  });

  const pending = action.run(
    async () => {
      submitted = true;
      return "mutated";
    },
    { confirm: { message: "Confirm?", title: "Title" }, fallbackValue: "aborted" },
  );

  assert.equal(action.loading.value, true);
  action.reset(); // simulate account switch while confirm dialog is open
  assert.equal(action.loading.value, false);
  resolveConfirm("confirm");
  const outcome = await pending;
  assert.equal(outcome, "aborted");
  assert.equal(submitted, false);
  assert.equal(action.loading.value, false);

  const slot = useAbortableSlot();
  let firstSignal = null;
  let resolveFirst;
  const p1 = slot.run(
    ({ signal }) => {
      firstSignal = signal;
      return new Promise((resolve) => {
        resolveFirst = resolve;
      });
    },
    { fallbackValue: "stale" },
  );
  const p2 = slot.run(async ({ signal }) => (signal.aborted ? "bad" : "fresh"), { fallbackValue: "stale" });

  assert.equal(firstSignal.aborted, true, "second call must abort first signal");
  resolveFirst("late-response");
  assert.equal(await p1, "stale");
  assert.equal(await p2, "fresh");
  assert.equal(slot.loading.value, false);
});

test("[PERF #24] installCommunityDomGuard uses single MutationObserver scoped to narrow observeRoots", () => {
  const prevWindow = globalThis.window;
  const prevDocument = globalThis.document;
  const prevObserver = globalThis.MutationObserver;

  const observerInstances = [];
  class FakeMutationObserver {
    constructor(cb) {
      this.cb = cb;
      this.observed = [];
      this.disconnected = 0;
      observerInstances.push(this);
    }
    observe(target, opts) {
      this.observed.push({ target, opts });
    }
    disconnect() {
      this.disconnected += 1;
    }
  }

  const fakeBody = { nodeType: 1, tagName: "BODY", parentElement: null };
  const fakeShell = { nodeType: 1, tagName: "DIV", parentElement: fakeBody };
  const fakeTopbar = { nodeType: 1, tagName: "HEADER", parentElement: fakeShell };
  const fakeSidebar = { nodeType: 1, tagName: "ASIDE", parentElement: fakeShell };

  globalThis.MutationObserver = FakeMutationObserver;
  globalThis.window = {
    innerWidth: 1280,
    innerHeight: 800,
    addEventListener() {},
    removeEventListener() {},
    getComputedStyle: () => ({ display: "block", visibility: "visible", opacity: "1", pointerEvents: "auto" }),
  };
  globalThis.document = {
    hidden: false,
    body: fakeBody,
    addEventListener() {},
    removeEventListener() {},
    querySelectorAll(sel) {
      if (sel === ".admin-topbar") return [fakeTopbar];
      if (sel === ".admin-sidebar") return [fakeSidebar];
      return [];
    },
  };

  try {
    const stop = installCommunityDomGuard({
      rules: [
        { selectors: [".topbar-link"], expectedHrefs: ["https://example.test/1"] },
        { selectors: [".sidebar-link"], expectedHrefs: ["https://example.test/2"] },
      ],
      observeRoots: [".admin-topbar", ".admin-sidebar"],
      initialDelayMs: 60_000,
      intervalMs: 60_000,
    });

    assert.equal(observerInstances.length, 1, "must merge rules into a single MutationObserver");
    const obs = observerInstances[0];
    const bodySubtreeCall = obs.observed.find((item) => item.target === fakeBody && item.opts?.subtree === true);
    assert.equal(bodySubtreeCall, undefined, "must not attach subtree:true observer to document.body");
    assert.ok(obs.observed.some((item) => item.target === fakeTopbar && item.opts?.subtree === true));
    assert.ok(obs.observed.some((item) => item.target === fakeSidebar && item.opts?.subtree === true));

    const prevDisconnects = obs.disconnected;
    stop();
    assert.equal(obs.disconnected, prevDisconnects + 1, "stop() must disconnect observer");
  } finally {
    if (prevWindow === undefined) delete globalThis.window;
    else globalThis.window = prevWindow;
    if (prevDocument === undefined) delete globalThis.document;
    else globalThis.document = prevDocument;
    if (prevObserver === undefined) delete globalThis.MutationObserver;
    else globalThis.MutationObserver = prevObserver;
  }
});

test("[PERF #25] i18n flat bundle lookup handles locale switch, deep keys, zero params, and fallback", () => {
  const initial = getCurrentLocale();
  try {
    const { t: scopedT } = useI18n();
    setLocale("zh-CN");
    const zhNav = t("nav.dashboard");
    assert.ok(zhNav && zhNav !== "nav.dashboard");
    assert.equal(scopedT("nav.dashboard"), zhNav);

    setLocale("en-US");
    const enNav = t("nav.dashboard");
    assert.ok(enNav && enNav !== "nav.dashboard");
    assert.notEqual(enNav, zhNav);
    assert.equal(scopedT("nav.dashboard"), enNav);

    assert.equal(t("nonexistent.deep.key", { n: 0 }, "Fallback {n}"), "Fallback 0");
    assert.equal(t("nonexistent.deep.key"), "nonexistent.deep.key");
  } finally {
    setLocale(initial);
  }
});

test("[Dead B1 + Native A5~A10] legacy theme-init scripts removed & native-first defaults aligned", () => {
  for (const legacy of ["theme-init-v2.js", "theme-init-v3.js", "theme-init-v4.js", "theme-init-v5.js"]) {
    assert.equal(fs.existsSync(path.join(WEB_ROOT, "public/assets", legacy)), false, `${legacy} must be deleted`);
  }
  assert.equal(fs.existsSync(path.join(WEB_ROOT, "public/assets/theme-init-v6.js")), true, "theme-init-v6.js must remain");

  const viteCfg = readWebFile("vite.config.js");
  assert.match(viteCfg, /theme-init-v6/);
  assert.doesNotMatch(viteCfg, /theme-init-v\[2-6\]|theme-init-v2|theme-init-v3|theme-init-v4|theme-init-v5/);

  const nativeStatus = normalizeNativeAuthStatus({});
  assert.equal(nativeStatus.provider, "device_sidecar");

  const cfg = normalizeAutoLoginConfig({
    enabled: true,
    region: "global",
    password_configured: true,
    code_url_configured: false,
  });
  assert.equal(cfg.codeSource, "trusted_device_local");
  assert.equal(autoLoginPayload({ mailboxType: "icloud", autoLoginEnabled: true }).code_source, "trusted_device_local");

  const initialForm = createInitialAccountFormState();
  assert.equal(initialForm.receiveMode, "apple_native");
  assert.equal(initialForm.autoLoginCodeSource, "trusted_device_local");

  const customForm = createInitialAccountFormState();
  const proxy = { configured: false, upstreamConfigured: false };
  applyLoadedAccountToForm(
    { name: "c", email: "c@x.com", mailboxType: "custom", imapHost: "imap.x.com", imapPort: 993, imapUsername: "u", enabled: true, proxy: { enabled: false } },
    customForm,
    proxy,
  );
  assert.equal(customForm.receiveMode, "imap");
});

test("[Refactor #2 & #5] normalizeRecord & coerce localized maps preserve contracts", () => {
  const normalized = normalizeRecord(
    {
      AccountID: 42,
      HTTPStatus: "200",
      isActive: true,
      createdAt: "2026-01-01T00:00:00Z",
    },
    {
      accountId: F.posIntOrNull().dual(),
      httpStatus: F.int(0),
      isActive: F.bool(false),
      createdAt: F.isoDate(null),
      fallbackField: F.str("default"),
      computed: F.fn((_v, _src, out) => `${out.accountId}:${out.httpStatus}`),
    },
    { fallback: { fallback_field: "from-fallback" } },
  );

  assert.equal(normalized.accountId, 42);
  assert.equal(normalized.account_id, 42);
  assert.equal(normalized.httpStatus, 200);
  assert.equal(normalized.isActive, true);
  assert.equal(normalized.createdAt, "2026-01-01T00:00:00Z");
  assert.equal(normalized.fallbackField, "from-fallback");
  assert.equal(normalized.computed, "42:200");

  assert.equal(toNonNegInt("19.8"), 19);
  assert.equal(toNonNegInt(-3, 7), 7);
  assert.equal(toNonNegIntOrNull(""), null);
  assert.equal(toNonNegIntOrNull(0), 0);

  const initial = getCurrentLocale();
  try {
    const dict = createLocalizedMap({ ok: ["正常", "OK"] }, { healthy: "ok" });
    const lookup = createLocalizedLookup({ ok: ["正常", "OK"] }, { healthy: "ok" });
    setLocale("zh-CN");
    assert.equal(dict.ok, "正常");
    assert.equal(dict.healthy, "正常");
    assert.equal(lookup("healthy"), "正常");
    setLocale("en-US");
    assert.equal(dict.ok, "OK");
    assert.equal(dict.healthy, "OK");
    assert.equal(lookup("healthy"), "OK");
    assert.equal(lookup("missing", ["兜底", "Fallback"]), "Fallback");
  } finally {
    setLocale(initial);
  }
});

test("[Refactor #13] useManagedPolling manages pause/resume, gates, abort slots, and dispose", () => {
  let cleaned = 0;
  const polling = useManagedPolling(async () => {}, { intervalMs: 60_000, keepAlive: true });
  const gate = polling.createGate();
  const token = gate.begin();
  const slot = polling.createAbortSlot();
  const ctrl = slot.next();
  polling.onCleanup(() => {
    cleaned += 1;
  });

  polling.pause();
  assert.equal(polling.isSuspended(), true);
  polling.resume();
  assert.equal(polling.isSuspended(), false);
  assert.equal(gate.isCurrent(token), true);
  assert.equal(ctrl.signal.aborted, false);

  polling.dispose();
  assert.equal(polling.isAlive(), false);
  assert.equal(ctrl.signal.aborted, true, "dispose() must abort active AbortController");
  assert.equal(gate.isCurrent(token), false, "dispose() must deactivate registered gates");
  assert.equal(cleaned, 1, "dispose() must execute registered cleanup hooks");
});
