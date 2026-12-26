import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import module from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

// Allow running under bare git worktrees without web/node_modules while still
// preferring the real vue package whenever node_modules is installed.
if (typeof module.registerHooks === "function") {
  const vueFallbackSource = `
export function ref(initialValue) {
  return { value: initialValue };
}
export function computed(getter) {
  return {
    get value() {
      return getter();
    },
  };
}
`;
  const vueFallbackUrl = `data:text/javascript;charset=utf-8,${encodeURIComponent(vueFallbackSource)}`;
  module.registerHooks({
    resolve(specifier, context, nextResolve) {
      try {
        return nextResolve(specifier, context);
      } catch (err) {
        if (specifier === "vue") {
          return { shortCircuit: true, url: vueFallbackUrl };
        }
        throw err;
      }
    },
  });
}

const { normalizeNativeAuthError, resolveActionableApiErrorMessage } = await import("./twoFactorCopy.js");
const { setLocale } = await import("../i18n/index.js");
const {
  extractMailboxBootstrapWarning,
  normalizeNativeAuthActionResult,
  normalizeUnifiedVerificationMeta,
} = await import("../api/admin/shared.js");

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test("normalizeNativeAuthError distinguishes HME_CONNECTION_RETRY_WAIT from APPLE_RATE_LIMITED", () => {
  setLocale("zh-CN");

  const cooldownWithSec = normalizeNativeAuthError({
    code: "HME_CONNECTION_RETRY_WAIT",
    status: 429,
    retryAfterSeconds: 28,
    message: "raw",
  });
  assert.match(cooldownWithSec.message, /本地自动连接冷却中/);
  assert.match(cooldownWithSec.message, /约 28 秒后自动重试/);
  assert.doesNotMatch(cooldownWithSec.message, /Apple/);

  const cooldownNoSec = normalizeNativeAuthError({
    code: "HME_CONNECTION_RETRY_WAIT",
    status: 429,
    message: "raw",
  });
  assert.match(cooldownNoSec.message, /本地自动连接冷却中/);
  assert.match(cooldownNoSec.message, /将在稍后自动重试/);
  assert.doesNotMatch(cooldownNoSec.message, /Apple/);

  const rateLimited = normalizeNativeAuthError({
    code: "APPLE_RATE_LIMITED",
    status: 429,
    retryAfterSeconds: 45,
    message: "raw",
  });
  assert.match(rateLimited.message, /Apple 限制了此账号或代理的请求频率/);
  assert.match(rateLimited.message, /约 45 秒后重试/);

  setLocale("en-US");
  const enCooldown = normalizeNativeAuthError({
    code: "HME_CONNECTION_RETRY_WAIT",
    status: 429,
    retryAfterSeconds: 12,
    message: "raw",
  });
  assert.match(enCooldown.message, /Local auto-connection cooldown/i);
  assert.match(enCooldown.message, /12s/);
  assert.doesNotMatch(enCooldown.message, /Apple/i);

  const enRate = normalizeNativeAuthError({
    code: "APPLE_RATE_LIMITED",
    status: 429,
    retryAfterSeconds: 45,
    message: "raw",
  });
  assert.match(enRate.message, /Apple rate-limited/i);

  setLocale("zh-CN");
});

test("shared normalizers preserve mailboxBootstrapWarning from top-level and nested verification", () => {
  const fromSnake = normalizeNativeAuthActionResult({
    status: "authenticated",
    mailbox_bootstrap_warning: "首邮开通触发限流，已跳过",
  });
  assert.equal(fromSnake.mailboxBootstrapWarning, "首邮开通触发限流，已跳过");

  const fromCamel = normalizeNativeAuthActionResult({
    status: "authenticated",
    mailboxBootstrapWarning: "Deferred mailbox activation",
  });
  assert.equal(fromCamel.mailboxBootstrapWarning, "Deferred mailbox activation");

  const fromNestedVerification = normalizeNativeAuthActionResult({
    status: "authenticated",
    verification: {
      mailbox_bootstrap_warning: "来自 verification 的延迟开通提醒",
    },
  });
  assert.equal(
    fromNestedVerification.mailboxBootstrapWarning,
    "来自 verification 的延迟开通提醒",
  );

  assert.equal(
    extractMailboxBootstrapWarning({
      verification: { mailboxBootstrapWarning: "nested camel" },
    }),
    "nested camel",
  );
  assert.equal(
    normalizeUnifiedVerificationMeta({
      mailbox_bootstrap_warning: "unified warning",
    }).mailboxBootstrapWarning,
    "unified warning",
  );
});

test("DeviceOnboardForm and useTrustedDeviceNativeLogin read both top-level and verification mailboxBootstrapWarning", () => {
  const onboardPath = path.resolve(__dirname, "../components/DeviceOnboardForm.vue");
  const onboardSrc = fs.readFileSync(onboardPath, "utf8");
  assert.match(onboardSrc, /res\?\.mailboxBootstrapWarning/);
  assert.match(onboardSrc, /res\?\.mailbox_bootstrap_warning/);
  assert.match(onboardSrc, /res\?\.verification\?\.mailboxBootstrapWarning/);
  assert.match(onboardSrc, /res\?\.verification\?\.mailbox_bootstrap_warning/);
  assert.match(onboardSrc, /v-if="mailboxBootstrapWarning"/);

  const loginComposablePath = path.resolve(
    __dirname,
    "../composables/devices/useTrustedDeviceNativeLogin.js",
  );
  const composableSrc = fs.readFileSync(loginComposablePath, "utf8");
  assert.match(composableSrc, /res\?\.mailboxBootstrapWarning/);
  assert.match(composableSrc, /res\?\.mailbox_bootstrap_warning/);
  assert.match(composableSrc, /res\?\.verification\?\.mailboxBootstrapWarning/);
  assert.match(composableSrc, /res\?\.verification\?\.mailbox_bootstrap_warning/);
  assert.match(composableSrc, /handleMailboxBootstrapWarning\(res\)/);
});

test("resolveActionableApiErrorMessage preserves specific anti-ban details and handles i18n fallbacks", () => {
  setLocale("zh-CN");

  const detailedEgress = resolveActionableApiErrorMessage({
    code: "EGRESS_CIRCUIT_OPEN",
    message:
      "当前出口已暂缓请求（共享出口触发 Apple 频率限制），约 5 分钟后自动恢复，可在系统设置 → 防封熔断面板一键解除或切换代理",
    details: { reason: "shared_rate_limit", scope: "shared", retry_after_seconds: 300 },
  });
  assert.match(detailedEgress, /共享出口触发 Apple 频率限制/);
  assert.match(detailedEgress, /约 5 分钟后自动恢复/);
  assert.match(detailedEgress, /一键解除或切换代理/);

  const detailedRiskFrozen = resolveActionableApiErrorMessage({
    code: "ACCOUNT_RISK_FROZEN",
    message: "该账号因触发风控保护已冻结，请先确认安全后手动解冻（约 2 分钟后自动恢复）",
    details: { retry_after_seconds: 120 },
  });
  assert.match(detailedRiskFrozen, /约 2 分钟后自动恢复/);

  const detailedSelfHealCooldown = resolveActionableApiErrorMessage({
    code: "SELF_HEAL_COOLDOWN",
    message: "手动探针冷却中，请约 42 秒后再试",
    details: { retry_after_seconds: 42 },
  });
  assert.equal(detailedSelfHealCooldown, "手动探针冷却中，请约 42 秒后再试");

  const genericSelfHealCooldown = resolveActionableApiErrorMessage({
    code: "SELF_HEAL_COOLDOWN",
    message: "account probe cooldown is active",
  });
  assert.equal(genericSelfHealCooldown, "手动探针冷却中，请稍后再试");

  const isolatedZh = resolveActionableApiErrorMessage({
    code: "ACCOUNT_SELF_HEAL_ISOLATED",
    message: "",
  });
  assert.match(isolatedZh, /自愈隔离状态/);
  assert.match(isolatedZh, /探针恢复/);

  const bareEgressWithSeconds = resolveActionableApiErrorMessage({
    code: "EGRESS_CIRCUIT_OPEN",
    message: "当前出口暂缓请求，请稍后重试",
    details: { retry_after_seconds: 25 },
  });
  assert.match(bareEgressWithSeconds, /25 秒/);

  setLocale("en-US");

  const enDetailedFromZhRaw = resolveActionableApiErrorMessage({
    code: "EGRESS_CIRCUIT_OPEN",
    message: "当前出口已暂缓请求（代理出口连续网络异常），约 45 秒后自动恢复",
    details: { reason: "network", scope: "shared", retry_after_seconds: 45 },
  });
  assert.match(enDetailedFromZhRaw, /Requests from this proxy exit are paused/i);
  assert.match(enDetailedFromZhRaw, /45s/);
  assert.doesNotMatch(enDetailedFromZhRaw, /[\u4e00-\u9fff]/);

  const enCooldownFromZhRaw = resolveActionableApiErrorMessage({
    code: "SELF_HEAL_COOLDOWN",
    message: "手动探针冷却中，请约 30 秒后再试",
    details: { retry_after_seconds: 30 },
  });
  assert.match(enCooldownFromZhRaw, /Account probe cooldown is active/i);
  assert.match(enCooldownFromZhRaw, /30s/);

  const enIsolated = resolveActionableApiErrorMessage({
    code: "ACCOUNT_SELF_HEAL_ISOLATED",
    message: "该账号当前处于自愈隔离状态，请确认代理或账号状态后使用「探针恢复」或手动重试",
  });
  assert.match(enIsolated, /isolated by self-heal protection/i);

  setLocale("zh-CN");
});

test("normalizeNativeAuthError maps INVALID_CREDENTIALS and APPLE_RISK_BLOCKED without blaming proxy", () => {
  setLocale("zh-CN");

  const invalidCred = normalizeNativeAuthError({
    code: "INVALID_CREDENTIALS",
    status: 401,
    message: "raw",
    details: { apple_error_code: "-22406", stage: "gsa_complete" },
  });
  assert.match(invalidCred.message, /Apple ID 或密码未通过认证/);
  assert.match(invalidCred.message, /-22406/);
  assert.doesNotMatch(invalidCred.message, /代理/);

  const riskBlocked = normalizeNativeAuthError({
    code: "APPLE_RISK_BLOCKED",
    status: 422,
    message: "raw",
    details: { apple_error_code: "-28044" },
  });
  assert.match(riskBlocked.message, /风控保护/);
  assert.match(riskBlocked.message, /-28044/);

  const loginReview = normalizeNativeAuthError({
    code: "APPLE_LOGIN_REVIEW_REQUIRED",
    status: 422,
    message: "raw",
    details: { apple_error_code: "-22421" },
  });
  assert.match(loginReview.message, /登录安全审核/);

  setLocale("en-US");
  const enInvalidCred = normalizeNativeAuthError({
    code: "INVALID_CREDENTIALS",
    status: 401,
    message: "raw",
    details: { apple_error_code: "-22406" },
  });
  assert.match(enInvalidCred.message, /Apple ID or password was rejected/i);
  assert.match(enInvalidCred.message, /-22406/);
  assert.doesNotMatch(enInvalidCred.message, /proxy/i);

  setLocale("zh-CN");
});
