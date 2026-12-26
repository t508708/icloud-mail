import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { autoLoginPayload } from "./autoLogin.js";
import { useAuth } from "../stores/auth.js";
import {
  recordObservedAccountDevices,
  getDeviceCrossAccountShare,
} from "../components/aps/apsDeviceHelpers.js";
import {
  recordNavigationTransition,
  useNavigationContextState,
} from "./navigationContext.js";
import { openBatchCenter, setBatchCenterCounts, useBatchCenter } from "../stores/batchCenter.js";
import {
  setPendingApprovalNotificationCount,
  pushNotificationAlert,
  useNotificationStore,
} from "../stores/notifications.js";
import { reportIslandActivity, useActivityIsland } from "../stores/activityIsland.js";
import { normalizeAccountDetail } from "../api/admin/shared.js";
import { verifyAppleDeviceOnboard } from "../api/admin/accounts.js";
import { submitAuthChallenge } from "../api/admin/ops.js";
import { updateAntiBanPolicy } from "../api/modules/ops.js";
import { buildResourceGovernancePolicyPayload } from "../api/ops.js";
import { detectAdminBasePath, buildAppPublicPath } from "./runtimePath.js";
import { downloadPoolUsageSummaryCsv } from "../api/pool.js";
import { setUnauthorizedHandler } from "../api/client.js";
import {
  redactEndpointUrl,
  redactSensitiveText,
  buildRedactedDiagnosticText,
} from "./communityDiag.js";
import {
  buildInboxShareLink,
  localizeInboxSyncWarning,
  saveRecentInboxLookup,
  loadRecentInboxLookups,
} from "./inbox.js";
import {
  canAccessPaletteEntry,
  saveRecentPaletteVisit,
  loadRecentPaletteVisits,
} from "./glossaryCommandIndex.js";
import {
  isValidLoadedKeyId,
  buildKeyRotationCommandPreview,
} from "./keyRotationWizard.js";
import { deriveFamilyPoolGroupKey } from "../components/family/familyMemberCore.js";
import { locale, setLocale } from "../i18n/index.js";

function createMemoryStorage() {
  const map = new Map();
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    clear: () => map.clear(),
    _map: map,
  };
}

const WEB_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function readWebFile(relPath) {
  return fs.readFileSync(path.resolve(WEB_ROOT, relPath), "utf8");
}

test("#74-1 autoLoginPayload always emits explicit code_source when switching back to external_url", () => {
  const payload = autoLoginPayload({
    enabled: true,
    code_source: "external_url",
    code_source_url: "https://example.com/code",
    region: "global",
  });
  assert.equal(payload.code_source, "external_url");

  const emptyModePayload = autoLoginPayload({
    enabled: true,
    code_source: "",
    region: "global",
  });
  assert.equal(emptyModePayload.code_source, "trusted_device_local");
});

test("#74-3 & #37 P19-07 & #57 P19-04 auth clearSession/logout reset all 5 singletons and fail-closed canGlobal", async () => {
  const auth = useAuth();
  const prevFetch = globalThis.fetch;
  try {
    // 1. Unknown/unloaded permissions state must fail-closed even if username/csrfToken exist
    auth.state.username = "alice";
    auth.state.csrfToken = "csrf-1";
    auth.state.role = "";
    auth.state.permissions = null;
    assert.equal(auth.canGlobal("manage_keys"), false);
    assert.equal(auth.can("manage_keys"), false);

    // 2. Populate all 5 cross-session singletons
    const sharedDev = { deviceFingerprint: "FP-SHARED-1234", name: "MacBook Pro" };
    recordObservedAccountDevices(101, [sharedDev]);
    recordObservedAccountDevices(102, [sharedDev]);
    assert.equal(getDeviceCrossAccountShare(101, sharedDev).shared, true);

    recordNavigationTransition(
      { name: "account-detail", path: "/accounts/101", fullPath: "/accounts/101" },
      { name: "accounts", path: "/accounts", fullPath: "/accounts" },
    );
    assert.ok(useNavigationContextState().listSnapshots.accounts);

    openBatchCenter();
    setBatchCenterCounts({ activeCount: 3, deadLetterCount: 1 });
    assert.equal(useBatchCenter().state.activeCount, 3);
    assert.equal(useBatchCenter().state.drawerOpen, true);

    setPendingApprovalNotificationCount(4);
    pushNotificationAlert("Sensitive alert");
    assert.equal(useNotificationStore().state.pendingApprovalCount, 4);
    assert.equal(useNotificationStore().state.alertCount, 1);

    reportIslandActivity({ id: "job-1", label: "Running job", status: "running" });
    assert.equal(useActivityIsland().activeList.value.length, 1);

    // 3. logout must still clear local session and all 5 singletons when network fails
    globalThis.fetch = async () => {
      throw new Error("network down");
    };
    await assert.rejects(() => auth.logout(), (err) => err?.name === "ApiError");

    assert.equal(auth.state.username, "");
    assert.equal(auth.state.csrfToken, "");
    const shareAfterLogout = getDeviceCrossAccountShare(101, sharedDev);
    assert.equal(shareAfterLogout.shared, false);
    assert.deepEqual(shareAfterLogout.peerAccountIds, []);
    assert.deepEqual(useNavigationContextState().listSnapshots, {});
    assert.equal(useNavigationContextState().deepEntryOrigin, null);
    assert.equal(useBatchCenter().state.activeCount, 0);
    assert.equal(useBatchCenter().state.drawerOpen, false);
    assert.equal(useNotificationStore().state.pendingApprovalCount, 0);
    assert.equal(useNotificationStore().state.alertCount, 0);
    assert.equal(useNotificationStore().state.lastHeadline, "");
    assert.equal(useActivityIsland().activeList.value.length, 0);
  } finally {
    globalThis.fetch = prevFetch;
    auth.clearSession();
  }
});

test("#74-5a normalizeAccountDetail prefers alias_summary and ignores sync delta summary", () => {
  const detail = normalizeAccountDetail({
    account: { id: 7, email: "u@example.com", name: "U" },
    alias_summary: { total: 42, active_total: 40, disabled_total: 2 },
    summary: { synced_count: 3, created_count: 1, updated_count: 2 },
  });
  assert.equal(detail.aliasSummary?.activeTotal, 40);
  assert.equal(detail.aliasSummary?.disabledTotal, 2);

  const syncOnlyDetail = normalizeAccountDetail({
    account: { id: 8, email: "u2@example.com", name: "U2" },
    summary: { synced_count: 5, created_count: 2, updated_count: 3 },
  });
  assert.equal(syncOnlyDetail.aliasSummary, null);
});

test("#74-5b verifyAppleDeviceOnboard and submitAuthChallenge accept camelCase phoneId", async () => {
  const prevFetch = globalThis.fetch;
  const captured = [];
  try {
    globalThis.fetch = async (url, init = {}) => {
      captured.push({ url: String(url), body: JSON.parse(init.body || "{}") });
      return new Response(JSON.stringify({ ok: true, data: {} }), {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    };

    await verifyAppleDeviceOnboard(12, { code: "123456", method: "sms", phoneId: 9 }, "csrf-t");
    await submitAuthChallenge(34, { code: "654321", method: "sms", phoneId: 5 }, "csrf-t");

    assert.equal(captured[0].body.phone_id, 9);
    assert.equal(captured[1].body.phone_id, 5);
  } finally {
    globalThis.fetch = prevFetch;
  }
});

test("#74-5d detectAdminBasePath handles reverse proxy subpath and CSV export notifies 401 with localized error", async () => {
  const base = detectAdminBasePath({
    pathname: "/proxy/sub/admin/pool/accounts/admin-test",
    configBase: "",
  });
  assert.equal(base, "/proxy/sub/admin");
  assert.equal(
    buildAppPublicPath("/api/pool/status", { pathname: "/proxy/sub/admin/pool", configBase: "" }),
    "/proxy/sub/api/pool/status",
  );

  const prevFetch = globalThis.fetch;
  const prevLocale = locale.value;
  let unauthorizedCalled = 0;
  try {
    setLocale("en");
    setUnauthorizedHandler(() => {
      unauthorizedCalled += 1;
    });
    globalThis.fetch = async () =>
      new Response(
        JSON.stringify({
          error: {
            code: "unauthorized",
            message: "需要登录",
            message_zh: "需要登录",
            message_en: "Session expired, please sign in again",
          },
        }),
        { status: 401, headers: { "content-type": "application/json" } },
      );

    await assert.rejects(
      () => downloadPoolUsageSummaryCsv(7),
      (err) => {
        assert.equal(err.status, 401);
        assert.match(err.message, /Session expired/i);
        return true;
      },
    );
    assert.equal(unauthorizedCalled, 1);
  } finally {
    globalThis.fetch = prevFetch;
    setUnauthorizedHandler(null);
    setLocale(prevLocale);
  }
});

test("#56 P18-01 communityDiag redacts emails, JWTs, credentials, cookies, and sensitive URL params", () => {
  const url =
    "https://user:supersecret@mail.example.com/admin/api/v1/inbox/view?token=abc123SECRET&email=victim@example.com&page=2#frag";
  const cleanUrl = redactEndpointUrl(url);
  assert.doesNotMatch(cleanUrl, /supersecret|abc123SECRET|victim@example\.com|frag|\?/);
  assert.match(cleanUrl, /\/admin\/api\/v1\/inbox\/view$/);

  const syntheticKey = ["sk", "live", "1234567890abcdefghijklmnop"].join("_");
  const rawText =
    "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sig1234567890 " +
    "email=alice@example.com cookie=sid=secretcookie123456 password=MyPass!234 " +
    `api_key=${syntheticKey}`;
  const cleanText = redactSensitiveText(rawText);
  assert.doesNotMatch(
    cleanText,
    new RegExp(
      `alice@example\\.com|eyJhbGci|secretcookie123456|MyPass!234|${syntheticKey.slice(0, 18)}`,
    ),
  );

  const diag = buildRedactedDiagnosticText({
    status: 500,
    code: "err_sync",
    endpoint: url,
    summary: "Failed for bob@corp.test with token=tok_abcdefghijklmnopqrstuv",
    appleMsg: "cookie=my_apple_cookie_val",
  });
  assert.doesNotMatch(diag, /bob@corp\.test|tok_abcdefghijklmnopqrstuv|my_apple_cookie_val|abc123SECRET/);
});

test("#56 P18-03 & #36 P18-11/12 inbox share link validation, EN sync warning date, and anonymous lookup isolation", () => {
  assert.equal(
    buildInboxShareLink("/inbox/view?token=tok_valid_123", "https://app.example.com"),
    "https://app.example.com/inbox/view?token=tok_valid_123",
  );
  assert.throws(() => buildInboxShareLink("/admin/users?token=x", "https://app.example.com"), TypeError);
  assert.throws(
    () => buildInboxShareLink("/inbox/view?token=x&redirect=https://evil.test", "https://app.example.com"),
    TypeError,
  );
  assert.throws(() => buildInboxShareLink("/inbox/view?token=", "https://app.example.com"), TypeError);
  assert.throws(() => buildInboxShareLink("//evil.test/inbox/view?token=x", "https://app.example.com"), TypeError);
  assert.throws(() => buildInboxShareLink("/inbox\\view?token=x", "https://app.example.com"), TypeError);

  const prevLocale = locale.value;
  try {
    setLocale("en");
    const warning = localizeInboxSyncWarning(
      "Realtime IMAP sync failed, showing cached messages",
      "2026-06-15T10:20:30Z",
    );
    assert.ok(warning.length > 0);
    assert.doesNotMatch(warning, /Invalid Date|NaN|undefined/);
  } finally {
    setLocale(prevLocale);
  }

  const storage = createMemoryStorage();
  saveRecentInboxLookup(
    { address: "secret@icloud.com", accountId: 1 },
    storage,
    { adminBasePath: "/admin", username: "" },
  );
  assert.equal(storage._map.size, 0);
  assert.deepEqual(loadRecentInboxLookups(storage, { adminBasePath: "/admin", username: "" }), []);

  const savedUser = saveRecentInboxLookup(
    { address: "ok@icloud.com", accountId: 1 },
    storage,
    { adminBasePath: "/admin", username: "admin1" },
  );
  assert.equal(savedUser.length, 1);
  assert.equal(
    loadRecentInboxLookups(storage, { adminBasePath: "/admin", username: "admin2" }).length,
    0,
  );
});

test("#56 P18-04 glossaryCommandIndex strips sensitive query/params and fails closed without canFn", () => {
  assert.equal(canAccessPaletteEntry({ permissions: ["manage_keys"] }, undefined), false);
  assert.equal(canAccessPaletteEntry({ permissions: [] }, undefined), true);

  const storage = createMemoryStorage();
  saveRecentPaletteVisit(
    {
      id: "visit-1",
      title: "Secret Visit",
      to: {
        path: "/accounts/9?access_token=aaa&refresh_token=bbb&otp=123456&code=999&session=zzz&tab=aliases",
        query: { token: "bad", session_id: "bad2", view: "summary" },
        params: { secret: "dropme", id: "9" },
      },
    },
    storage,
    "admin",
  );
  const loaded = loadRecentPaletteVisits(storage, "admin");
  assert.equal(loaded.length, 1);
  const serialized = JSON.stringify(loaded[0]);
  assert.doesNotMatch(serialized, /access_token|refresh_token|123456|999|zzz|bad2|dropme/);
  assert.equal(loaded[0].to?.path, "/accounts/9");
  assert.equal(loaded[0].to?.query?.tab, "aliases");
  assert.equal(loaded[0].to?.query?.view, "summary");
});

test("#56 P18-02 keyRotationWizard rejects shell-unsafe key IDs and preserves active placeholder", () => {
  assert.equal(isValidLoadedKeyId("k2026q3"), true);
  assert.equal(isValidLoadedKeyId("k1'; rm -rf /; '"), false);
  assert.equal(isValidLoadedKeyId("bad key\nINJECT=1"), false);

  const preview = buildKeyRotationCommandPreview("k2026q4", {
    loadedKeyIds: ["primary", "k2026q2", "evil$(whoami)", "bad;id"],
    activeKeyId: "k2026q3",
  });
  assert.equal(preview.hasUnsafeServerKeyIds, true);
  assert.deepEqual(preview.rejectedKeyIds, ["evil$(whoami)", "bad;id"]);
  assert.doesNotMatch(preview.dotenvSnippet, /whoami|bad;id/);
  assert.match(preview.step1InlineSnippet, /k2026q3:<keep_existing_k2026q3_secret>/);
  assert.match(preview.step1InlineSnippet, /k2026q2:<keep_existing_k2026q2_secret>/);
  // File snippet must be commented out in combined dotenvSnippet so env & file are mutually exclusive
  const activeRingFileLines = preview.dotenvSnippet
    .split("\n")
    .filter((l) => /^ICLOUD_API_MASTER_KEY_RING_FILE=/.test(l.trim()));
  assert.equal(activeRingFileLines.length, 0);
});

test("#35 P17-02 deriveFamilyPoolGroupKey falls back to row:<id> when strong identifiers are absent", () => {
  const baseSnap = { member: true, storageBytes: 2 * 1024 ** 4, membersCount: 3 };
  assert.equal(deriveFamilyPoolGroupKey({ accountId: 42, snapshot: baseSnap }), "row:42");
  assert.equal(deriveFamilyPoolGroupKey({ id: 99, snapshot: baseSnap }), "row:99");
  assert.notEqual(
    deriveFamilyPoolGroupKey({ accountId: 42, snapshot: baseSnap }),
    deriveFamilyPoolGroupKey({ accountId: 43, snapshot: baseSnap }),
  );
});

test("#38 P20-07 updateAntiBanPolicy sends only provided fields and governance policy supports partial strict mode", async () => {
  const prevFetch = globalThis.fetch;
  let capturedBody = null;
  try {
    globalThis.fetch = async (_url, init = {}) => {
      capturedBody = JSON.parse(init.body || "{}");
      return new Response(JSON.stringify({ ok: true, data: {} }), {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    };
    await updateAntiBanPolicy({ panic_stop: true }, "csrf-1");
    assert.deepEqual(capturedBody, { panic_stop: true });
  } finally {
    globalThis.fetch = prevFetch;
  }

  const partial = buildResourceGovernancePolicyPayload(
    { auto_cleanup_enabled: true },
    { partial: true },
  );
  assert.deepEqual(partial, { auto_cleanup_enabled: true });
  const partialStringBool = buildResourceGovernancePolicyPayload(
    { auto_cleanup_enabled: "false" },
    { partial: true },
  );
  assert.equal(partialStringBool.auto_cleanup_enabled, false);
  const partialEmptyInt = buildResourceGovernancePolicyPayload(
    { disk_retention_days: "" },
    { partial: true },
  );
  assert.equal(partialEmptyInt.disk_retention_days, 0);
});

test("Source regression checks for Vue/composable critical fixes (#74/#37/#34/#35/#57)", () => {
  const onboard = readWebFile("src/components/DeviceOnboardForm.vue");
  assert.match(onboard, /401|403|404|410|422/);
  assert.match(onboard, /retryAfterMs|429/);

  const batchDrawer = readWebFile("src/components/batch/BatchJobCenterDrawer.vue");
  assert.match(batchDrawer, /createLiveRefresh/);
  assert.doesNotMatch(batchDrawer, /setInterval\s*\(/);

  const trusted = readWebFile("src/views/TrustedDevicesView.vue");
  assert.match(trusted, /alive\s*&&\s*pageActive/);
  assert.match(trusted, /ElMessageBox\.confirm/);

  const palette = readWebFile("src/components/GlobalCommandPalette.vue");
  assert.match(palette, /canGlobal\(["']manage_keys["']\)/);

  const authDialog = readWebFile("src/components/AppleAuthDialog.vue");
  assert.match(authDialog, /clearValidate\?\.\(\)/);

  const security = readWebFile("src/views/SecurityView.vue");
  assert.match(security, /antiBanLoaded/);

  const aliasPanel = readWebFile("src/components/AliasCreationPanel.vue");
  assert.match(aliasPanel, /stopping/);

  const accountDetail = readWebFile("src/views/AccountDetailView.vue");
  assert.match(accountDetail, /ElMessageBox/);

  const dashboard = readWebFile("src/views/DashboardView.vue");
  assert.doesNotMatch(dashboard, /action:\s*["']connect_all["']/);

  const familyOverview = readWebFile("src/views/FamilyOverviewView.vue");
  assert.match(familyOverview, /canManageFamilyStorageRow/);
  assert.match(familyOverview, /ElMessageBox\.confirm/);

  const unattributed = readWebFile("src/components/inbox/UnattributedInboxPanel.vue");
  assert.match(unattributed, /ElMessageBox\.confirm/);

  const accountsView = readWebFile("src/views/AccountsView.vue");
  assert.match(accountsView, /Promise\.allSettled/);

  const adminLayout = readWebFile("src/layouts/AdminLayout.vue");
  assert.match(adminLayout, /onRestore/);
});
