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

const { normalizeNativeAuthError } = await import("./twoFactorCopy.js");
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
