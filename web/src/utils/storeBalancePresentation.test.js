import test from "node:test";
import assert from "node:assert/strict";
import { normalizeICloudPlusOverview, normalizeStoreSession } from "../api/admin/deviceAndStoreNormalizers.js";
import { isZeroStoreBalance, resolveStoreBalancePresentation } from "../components/family/icloudPlusHelpers.js";
import { locale } from "../i18n/index.js";

const observedAt = "2026-12-27T18:50:00Z";
const session = {
  status: "authenticated",
  balance_display: "$12.34",
  balance_known: true,
  balance_observed_at: observedAt,
};
const emptyBalance = { balanceDisplay: "", balanceKnown: false, balanceObservedAt: null };

function assertSubset(actual, expected) {
  for (const [k, v] of Object.entries(expected)) {
    assert.deepEqual(actual?.[k], v, `mismatch on key ${k}`);
  }
}

test("Store balance normalization uses the connected session when the overview has no balance fields", () => {
  const balance = { balanceDisplay: "$12.34", balanceKnown: true, balanceObservedAt: observedAt };
  assertSubset(normalizeStoreSession(session), balance);
  assertSubset(normalizeICloudPlusOverview({ store_session: session }), balance);
});

test("Store balance normalization prefers the overview's zero balance and falls back per field", () => {
  const overview = normalizeICloudPlusOverview({ storeSession: session, balance_display: "0,00 €", balance_known: true });
  assertSubset(overview, { balanceDisplay: "0,00 €", balanceKnown: true, balanceObservedAt: observedAt });
});

test("Store balance normalization preserves explicit empty, false and null values over an older session", () => {
  const overview = normalizeICloudPlusOverview({ storeSession: session, ...emptyBalance });
  assertSubset(overview, emptyBalance);
  assertSubset(resolveStoreBalancePresentation(overview), { state: "pending", observedAt: null });
});

test("Store balance normalization keeps an older session without a reading distinct from zero", () => {
  const overview = normalizeICloudPlusOverview({ store_session: { status: "authenticated" } });
  assertSubset(overview, emptyBalance);
  assertSubset(overview.storeSession, emptyBalance);
});

test("Store balance normalization clears both stale readings after disconnect", () => {
  const overview = normalizeICloudPlusOverview({ ...session, store_session: { ...session, status: "expired" } });
  assertSubset(overview, emptyBalance);
  assertSubset(overview.storeSession, emptyBalance);
});

test("isZeroStoreBalance recognizes zero balances and rejects positive/negative/invalid strings", () => {
  for (const value of ["$0.00", "¥0.00", "¥0", "0円", "HK$0.00", "0,00 €", "USD 0.00"]) {
    assert.equal(isZeroStoreBalance(value), true, `expected zero for ${value}`);
  }
  for (const value of ["$12.34", "0,01 €", "-$0.00", "-0.00", "\u2212$0.00", "", "USD", null]) {
    assert.equal(isZeroStoreBalance(value), false, `expected non-zero for ${String(value)}`);
  }
});

test("resolveStoreBalancePresentation handles unauthenticated, positive, zero, and pending states", () => {
  const connected = { storeSession: { status: "authenticated" }, balanceKnown: true, balanceObservedAt: observedAt };

  assert.deepEqual(resolveStoreBalancePresentation({ ...connected, storeSession: null, balanceDisplay: "$5" }), {
    state: "unauthenticated",
    tagType: "info",
    display: "",
    compactLabel: "",
    detailLabel: "连接商店后可见",
    isZero: false,
    observedAt: null,
  });

  assert.deepEqual(resolveStoreBalancePresentation({ ...connected, balanceDisplay: "$12.34" }), {
    state: "positive",
    tagType: "success",
    display: "$12.34",
    compactLabel: "余额：$12.34",
    detailLabel: "$12.34",
    isZero: false,
    observedAt,
  });

  const zeroOverview = { ...connected, balanceDisplay: "$0.00" };
  assert.deepEqual(resolveStoreBalancePresentation(zeroOverview), {
    state: "zero",
    tagType: "info",
    display: "$0.00",
    compactLabel: "余额：$0.00（无余额）",
    detailLabel: "$0.00（无余额）",
    isZero: true,
    observedAt,
  });

  const previous = locale.value;
  try {
    locale.value = "en-US";
    assertSubset(resolveStoreBalancePresentation(zeroOverview), {
      compactLabel: "Balance: $0.00 (Zero)",
      detailLabel: "$0.00 (Zero balance)",
    });
  } finally {
    locale.value = previous;
  }

  for (const [balanceKnown, balanceDisplay] of [[false, "$0.00"], [true, "  "]]) {
    assertSubset(resolveStoreBalancePresentation({ ...connected, balanceKnown, balanceDisplay }), {
      state: "pending",
      tagType: "warning",
      display: "",
      compactLabel: "余额：待同步",
      detailLabel: "待同步（重新连接商店获取）",
      isZero: false,
    });
  }
});
