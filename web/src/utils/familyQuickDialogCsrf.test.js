import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { apiRequest, setCsrfTokenProvider } from "../api/client.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const webSrcRoot = path.resolve(__dirname, "..");

function walkSourceFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkSourceFiles(full, out);
    } else if (/\.(?:vue|js|mjs|ts)$/.test(entry.name) && !entry.name.endsWith(".test.js")) {
      out.push(full);
    }
  }
  return out;
}

test("web/src never accesses auth.csrfToken directly (must use auth.state.csrfToken)", () => {
  const files = walkSourceFiles(webSrcRoot);
  const offenders = [];
  for (const file of files) {
    const content = fs.readFileSync(file, "utf8");
    if (/\bauth\.csrfToken\b/.test(content)) {
      offenders.push(path.relative(webSrcRoot, file));
    }
  }
  assert.deepEqual(offenders, []);
});

test("AccountFamilyQuickDialog passes auth.state.csrfToken on all family mutations", () => {
  const dialogPath = path.join(webSrcRoot, "components/accounts/AccountFamilyQuickDialog.vue");
  const content = fs.readFileSync(dialogPath, "utf8");
  assert.equal(/\bauth\.csrfToken\b/.test(content), false);
  const matches = content.match(/\bauth\.state\.csrfToken\b/g) || [];
  assert.equal(matches.length, 10);
});

test("apiRequest automatically falls back to csrfTokenProvider on authenticated mutations only", async () => {
  const originalFetch = globalThis.fetch;
  const captured = [];
  globalThis.fetch = async (url, init) => {
    captured.push({ url, method: init.method, csrf: init.headers.get("X-CSRF-Token") });
    return new Response(JSON.stringify({ data: { ok: true } }), {
      status: 200,
      headers: { "content-type": "application/json" },
    });
  };
  setCsrfTokenProvider(() => "session-csrf-fallback");
  try {
    await apiRequest("/accounts/24/family/members/add", { method: "POST", body: { target_account_id: 2 } });
    await apiRequest("/accounts/24/family/storage", { method: "PUT", body: {}, csrfToken: "explicit-csrf" });
    await apiRequest("/accounts/24/family", { method: "GET", bypassCache: true });
    await apiRequest("/auth/login", { method: "POST", body: { username: "a", password: "b" } });
    await apiRequest("/auth/login/?from=retry#top", { method: "POST", body: { username: "a", password: "b" } });
    await apiRequest("/auth/login", { method: "POST", body: { username: "a", password: "b" }, csrfToken: "login-csrf" });
  } finally {
    setCsrfTokenProvider(null);
    globalThis.fetch = originalFetch;
  }

  assert.equal(captured.length, 6);
  assert.equal(captured[0].csrf, "session-csrf-fallback");
  assert.equal(captured[1].csrf, "explicit-csrf");
  assert.equal(captured[2].csrf, null);
  assert.equal(captured[3].csrf, null);
  assert.equal(captured[4].csrf, null);
  assert.equal(captured[5].csrf, "login-csrf");
});
