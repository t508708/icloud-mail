import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import {
  ACCOUNT_HEALTH_BUCKETS,
  accountHealthBucketLabel,
  normalizeAccountHealthBucket,
  normalizeAccountHealthSummary,
} from "./accountPoolHealth.js";
import { normalizeAccount } from "../api/admin/normalizers.js";
import { normalizeAccountReadiness } from "../api/admin/deviceAndStoreNormalizers.js";
import {
  formatSelfHealReasonCode,
  isSelfHealAccountLocked,
  normalizeAccountSelfHealItem,
  normalizeSelfHealTransition,
} from "../api/admin/slaSelfHealModel.js";
import { createSlaSelfHealPanelState } from "../api/admin/slaSelfHeal.js";
import { getCurrentLocale, setLocale } from "../i18n/index.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "../..");
const REPO_ROOT = path.resolve(WEB_ROOT, "..");

function readWebFile(relPath) {
  return fs.readFileSync(path.join(WEB_ROOT, relPath), "utf8");
}

test("ACCOUNT_HEALTH_BUCKETS exposes locked as 6th bucket between auth_invalid and disabled with bilingual labels", () => {
  const keys = ACCOUNT_HEALTH_BUCKETS.map((item) => item.key);
  assert.deepEqual(keys, [
    "healthy",
    "expiring",
    "throttled",
    "auth_invalid",
    "locked",
    "disabled",
  ]);
  const lockedBucket = ACCOUNT_HEALTH_BUCKETS.find((item) => item.key === "locked");
  assert.equal(lockedBucket?.tone, "err");

  const prevLocale = getCurrentLocale();
  try {
    setLocale("zh-CN");
    assert.equal(lockedBucket?.label, "已封禁");
    assert.equal(accountHealthBucketLabel("locked"), "已封禁");
    assert.equal(accountHealthBucketLabel("  LOCKED  "), "已封禁");

    setLocale("en-US");
    assert.equal(lockedBucket?.label, "Locked");
    assert.equal(accountHealthBucketLabel("locked"), "Locked");
  } finally {
    setLocale(prevLocale);
  }

  assert.equal(normalizeAccountHealthBucket("locked"), "locked");
  assert.equal(normalizeAccountHealthBucket(" LOCKED "), "locked");
  assert.equal(normalizeAccountHealthBucket("nonexistent_bucket"), "all");

  const summary = normalizeAccountHealthSummary({
    total: 9,
    counts: { healthy: 4, auth_invalid: 1, locked: 3, disabled: 1 },
    inspectable_account_ids: [11, 12],
  });
  assert.equal(summary.counts.locked, 3);
  const lockedTier = summary.tiers.find((tier) => tier.key === "locked");
  assert.equal(lockedTier?.count, 3);
  assert.equal(lockedTier?.tone, "err");
});

test("normalizeAccount preserves healthBucket string and normalizes riskState/accountLocked with fallback", () => {
  const lockedByRisk = normalizeAccount({
    id: 101,
    email: "locked1@example.test",
    health_bucket: "LOCKED",
    risk_state: "FROZEN_LOCKED",
    risk_reason_code: "  APPLE_ACCOUNT_LOCKED  ",
    risk_reason_detail: "  Apple ID has been permanently locked  ",
    enabled: false,
  });
  assert.equal(lockedByRisk.healthBucket, "locked");
  assert.equal(lockedByRisk.riskState, "frozen_locked");
  assert.equal(lockedByRisk.riskReasonCode, "APPLE_ACCOUNT_LOCKED");
  assert.equal(lockedByRisk.riskReasonDetail, "Apple ID has been permanently locked");
  assert.equal(lockedByRisk.accountLocked, true);

  const lockedByBucketOnly = normalizeAccount({
    id: 102,
    email: "locked2@example.test",
    healthBucket: "locked",
  });
  assert.equal(lockedByBucketOnly.healthBucket, "locked");
  assert.equal(lockedByBucketOnly.accountLocked, true);

  const lockedByExplicitBool = normalizeAccount({
    id: 103,
    email: "locked3@example.test",
    health_bucket: "healthy",
    account_locked: true,
  });
  assert.equal(lockedByExplicitBool.healthBucket, "healthy");
  assert.equal(lockedByExplicitBool.accountLocked, true);

  const explicitFalseWins = normalizeAccount({
    id: 104,
    email: "override@example.test",
    risk_state: "frozen_locked",
    accountLocked: false,
  });
  assert.equal(explicitFalseWins.accountLocked, false);

  const missingHealth = normalizeAccount({ id: 105, email: "normal@example.test" });
  assert.equal(missingHealth.healthBucket, "");
  assert.equal(missingHealth.riskState, "");
  assert.equal(missingHealth.riskReasonCode, "");
  assert.equal(missingHealth.riskReasonDetail, "");
  assert.equal(missingHealth.accountLocked, false);
});

test("normalizeAccountReadiness derives accountLocked and risk metadata accurately", () => {
  const byLifecycle = normalizeAccountReadiness({
    account_id: 201,
    lifecycle_state: "locked",
    risk_state: "frozen_locked",
    risk_reason_code: "APPLE_ACCOUNT_LOCKED",
    risk_reason_detail: "Account locked by Apple",
  });
  assert.equal(byLifecycle.lifecycleState, "locked");
  assert.equal(byLifecycle.riskState, "frozen_locked");
  assert.equal(byLifecycle.riskReasonCode, "APPLE_ACCOUNT_LOCKED");
  assert.equal(byLifecycle.riskReasonDetail, "Account locked by Apple");
  assert.equal(byLifecycle.accountLocked, true);

  const byRiskOnly = normalizeAccountReadiness({
    account_id: 202,
    lifecycle_state: "suspended",
    riskState: "FROZEN_LOCKED",
  });
  assert.equal(byRiskOnly.accountLocked, true);

  const byExplicitTrue = normalizeAccountReadiness({
    account_id: 203,
    lifecycle_state: "degraded",
    account_locked: true,
  });
  assert.equal(byExplicitTrue.accountLocked, true);

  const explicitFalse = normalizeAccountReadiness({
    account_id: 204,
    lifecycle_state: "locked",
    accountLocked: false,
  });
  assert.equal(explicitFalse.accountLocked, false);

  const healthy = normalizeAccountReadiness({
    account_id: 205,
    lifecycle_state: "ready",
  });
  assert.equal(healthy.accountLocked, false);
});

test("SLA self-heal normalizers and panel state mark APPLE_ACCOUNT_LOCKED rows non-actionable", () => {
  const prevLocale = getCurrentLocale();
  try {
    setLocale("zh-CN");
    assert.match(formatSelfHealReasonCode("APPLE_ACCOUNT_LOCKED"), /封禁|锁定/);
    setLocale("en-US");
    assert.match(formatSelfHealReasonCode("APPLE_ACCOUNT_LOCKED"), /locked/i);
  } finally {
    setLocale(prevLocale);
  }

  const lockedItem = normalizeAccountSelfHealItem({
    account_id: 301,
    account_email: "locked-sla@example.test",
    state: "manual_required",
    last_error_code: "APPLE_ACCOUNT_LOCKED",
  });
  assert.equal(lockedItem.account_locked, true);
  assert.equal(isSelfHealAccountLocked(lockedItem), true);

  const lockedTransition = normalizeSelfHealTransition(
    {
      id: 901,
      account_id: 301,
      from_state: "healthy",
      to_state: "manual_required",
      reason_code: "APPLE_ACCOUNT_LOCKED",
    },
    0,
  );
  assert.equal(lockedTransition.account_locked, true);
  assert.equal(isSelfHealAccountLocked(lockedTransition), true);

  const inheritedTransition = normalizeSelfHealTransition(
    {
      id: 902,
      account_id: 301,
      from_state: "quarantined",
      to_state: "manual_required",
    },
    1,
    lockedItem,
  );
  assert.equal(inheritedTransition.account_locked, true);

  const normalItem = normalizeAccountSelfHealItem({
    account_id: 302,
    account_email: "normal-sla@example.test",
    state: "manual_required",
    last_error_code: "auth_required",
  });
  assert.equal(normalItem.account_locked, false);
  assert.equal(isSelfHealAccountLocked(normalItem), false);

  const panel = createSlaSelfHealPanelState({
    auth: {
      can: () => true,
      canAccount: () => true,
      canAnyAccount: () => true,
    },
  });
  assert.equal(panel.isActionableRow(lockedItem), false);
  assert.equal(panel.canProbeRow(lockedItem), false);
  assert.equal(panel.isActionableRow(lockedTransition), false);
  assert.equal(panel.isActionableRow(normalItem), true);
  assert.equal(panel.canProbeRow(normalItem), true);
});

test("Locked terminal-state UI safeguards stay wired across views, cards, panels, and styles", () => {
  const css = readWebFile("src/styles/list-standard.css");
  assert.match(css, /\.list-status-pill--locked\b/, "list-standard.css must define .list-status-pill--locked");
  assert.match(
    css,
    /dark[\s\S]*\.list-status-pill--locked/,
    "list-standard.css must include dark-mode rules for .list-status-pill--locked",
  );

  const accountsSrc = readWebFile("src/views/AccountsView.vue");
  assert.match(accountsSrc, /VALID_HEALTH_FILTERS\s*=\s*new Set\([\s\S]*?"locked"/);
  assert.match(
    accountsSrc,
    /function shouldShowHealthBucketPill\(row\)\s*\{[\s\S]*?if\s*\(\s*isRowLocked\(row\)\s*\)\s*return\s+true[\s\S]*?isRowDisabled\(row\)/,
    "shouldShowHealthBucketPill must prioritize isRowLocked(row) before isRowDisabled(row)",
  );
  assert.match(accountsSrc, /list-status-pill--\$\{isRowLocked\(row\)\s*\?\s*'locked'/);
  assert.match(accountsSrc, /list-status-pill--\$\{isRowLocked\(account\)\s*\?\s*'locked'/);

  const expandSrc = readWebFile("src/components/accounts/AccountInlineExpandCard.vue");
  assert.match(expandSrc, /data-testid="inline-expand-locked-banner"/);
  assert.match(expandSrc, /!isLocked/);

  const readinessSrc = readWebFile("src/components/AccountReadinessCard.vue");
  assert.match(readinessSrc, /data-testid="readiness-locked-banner"/);
  assert.match(readinessSrc, /!isDisabled\s*&&\s*!isLocked/);
  assert.match(readinessSrc, /capStateLabel[\s\S]*?locked:\s*tt\("已封禁",\s*"Locked"\)/);
  assert.match(readinessSrc, /if\s*\(\s*isLocked\.value\s*\|\|\s*status\s*===\s*"locked"\s*\)[\s\S]*?repairAction:\s*null/);

  const connSrc = readWebFile("src/components/AppleConnectionPanel.vue");
  assert.match(connSrc, /data-testid="apple-connection-locked-banner"/);
  assert.match(connSrc, /accountLocked\s*:/);

  const slaSrc = readWebFile("src/components/observability/SlaSelfHealPanel.vue");
  assert.match(slaSrc, /isSelfHealAccountLocked/);
  assert.match(slaSrc, /账号已封禁（不可自愈）/);
  assert.match(slaSrc, /isLockedSlaRow\(row\)/);

  const detailSrc = readWebFile("src/views/AccountDetailView.vue");
  assert.match(detailSrc, /:account-locked="isAccountLocked"/);
  assert.match(detailSrc, /notifyAccountLockedReadOnly/);
  assert.match(
    detailSrc,
    /<AppleFamilyPanel[\s\S]*?:account-locked="isAccountLocked"/,
    "AccountDetailView must pass :account-locked to AppleFamilyPanel",
  );
  assert.match(detailSrc, /snapshotLocked/, "AccountDetailView connectAll must abort when snapshot turns locked");
  assert.match(detailSrc, /getAccountReadiness\(accountId,\s*\{\s*signal,\s*bypassCache:\s*true\s*\}\)/, "AccountDetailView connectAll must bypass cache when checking locked state");

  const familyPanelSrc = readWebFile("src/components/AppleFamilyPanel.vue");
  assert.match(familyPanelSrc, /data-testid="family-account-locked-banner"/);
  assert.match(familyPanelSrc, /if\s*\(\s*isLocked\.value\s*\|\|\s*nativeLoginDisabled\.value\s*\)\s*return/);
  assert.match(familyPanelSrc, /watch\(isLocked,/);
  assert.match(familyPanelSrc, /<AppleFamilyStorageBanner[\s\S]*?:account-locked="isLocked"/);

  const familyBannerSrc = readWebFile("src/components/AppleFamilyStorageBanner.vue");
  assert.match(familyBannerSrc, /accountLocked\s*:/);
  assert.match(familyBannerSrc, /v-if="!accountLocked"\s+class="apple-family-panel__actions"/);
});

test("Docker web-builder and package-lock.json harden optional native rolldown/lightningcss installs", () => {
  const dockerfile = fs.readFileSync(path.join(REPO_ROOT, "Dockerfile"), "utf8");
  assert.match(
    dockerfile,
    /npm ci --no-audit --no-fund --fetch-retries=5 --fetch-retry-mintimeout=2000 --registry="\$\{NPM_REGISTRY\}"/,
  );
  assert.match(dockerfile, /import\('rolldown'\)\.catch/);

  const lock = JSON.parse(readWebFile("package-lock.json"));
  const packages = lock?.packages || {};
  const checked = [];
  for (const [pkgPath, meta] of Object.entries(packages)) {
    const isTarget =
      pkgPath.includes("node_modules/@rolldown/binding-linux-") ||
      pkgPath.includes("node_modules/lightningcss-linux-");
    if (!isTarget) continue;
    checked.push(pkgPath);
    if (pkgPath.endsWith("-musl")) {
      assert.deepEqual(meta.libc, ["musl"], `${pkgPath} must declare libc: ["musl"]`);
    } else if (pkgPath.endsWith("-gnu") || pkgPath.endsWith("-gnueabihf")) {
      assert.deepEqual(meta.libc, ["glibc"], `${pkgPath} must declare libc: ["glibc"]`);
    }
  }
  assert.equal(checked.length, 12, "expected all 12 linux rolldown/lightningcss entries to be validated");
});
