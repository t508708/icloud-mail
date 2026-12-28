import test from "node:test";
import assert from "node:assert/strict";
import { normalizeICloudPlusOverview } from "../api/admin/deviceAndStoreNormalizers.js";
import { normalizeFamilyCandidate } from "../api/admin/nativeFamilyNormalizers.js";
import { normalizeAccount } from "../api/admin/normalizers.js";
import {
  resolveManualRefreshFeedback,
  resolveStorageQuotaAlert,
} from "../components/family/icloudPlusHelpers.js";
import {
  localizeSyncWarning,
  resolveMailboxBannerState,
} from "../../../internal/httpserver/webmail_assets/webmailModel.js";

test("RC19 normalizers expose overQuota and hasSavedPassword", () => {
  const plus = normalizeICloudPlusOverview({
    storage: { available: true, over_quota: true, total_bytes: 500, used_bytes: 500 },
  });
  assert.equal(plus.storage.overQuota, true);

  const cand = normalizeFamilyCandidate({
    account_id: 12,
    email: "sub12@icloud.com",
    eligible_local: true,
    has_saved_password: true,
  });
  assert.equal(cand.hasSavedPassword, true);

  const acc = normalizeAccount({
    id: 12,
    email: "sub12@icloud.com",
    has_saved_password: true,
  });
  assert.equal(acc.hasSavedPassword, true);
});

test("RC19 resolveStorageQuotaAlert classifies full, near-full, and normal storage", () => {
  const full = resolveStorageQuotaAlert({
    available: true,
    overQuota: true,
    totalBytes: 53687091200,
    usedBytes: 53687091200,
  });
  assert.equal(full?.type, "error");
  assert.equal(full?.code, "ICLOUD_STORAGE_FULL");

  const nearFull = resolveStorageQuotaAlert({
    available: true,
    overQuota: false,
    totalBytes: 1000,
    usedBytes: 960,
  });
  assert.equal(nearFull?.type, "warning");

  const normal = resolveStorageQuotaAlert({
    available: true,
    overQuota: false,
    totalBytes: 1000,
    usedBytes: 400,
  });
  assert.equal(normal, null);
});

test("RC19 resolveManualRefreshFeedback distinguishes cached fallback from fresh success", () => {
  const cached = resolveManualRefreshFeedback({ cached: true, storage: { available: false } });
  assert.equal(cached.type, "warning");

  const partial = resolveManualRefreshFeedback({
    cached: false,
    storage: { available: false, error: "timeout" },
  });
  assert.equal(partial.type, "warning");

  const empty = resolveManualRefreshFeedback({
    cached: false,
    storage: { available: false },
  });
  assert.equal(empty.type, "info");

  const fresh = resolveManualRefreshFeedback({
    cached: false,
    storage: { available: true },
  });
  assert.equal(fresh.type, "success");
});

test("RC19 public webmail model prioritizes ICLOUD_STORAGE_FULL as error banner without stopping polling", () => {
  const warningZh =
    "[ICLOUD_STORAGE_FULL] 邮箱存储空间已满，上游暂时无法接收新邮件，请联系管理员清理空间或扩容后重发。";
  const localizedEn = localizeSyncWarning(warningZh, "en-US");
  assert.match(localizedEn, /ICLOUD_STORAGE_FULL/);

  const banner = resolveMailboxBannerState({
    messages: [],
    syncWarning: warningZh,
    isSyncing: false,
    lang: "zh-CN",
  });
  assert.equal(banner.phase, "storage_full");
  assert.equal(banner.tone, "err");
});
