import { getCurrentLocale } from "../i18n/index.js";

export const BUILTIN_INTENT_SERVICES = Object.freeze([
  "chatgpt",
  "claude",
  "github",
  "apple",
  "google",
  "stripe",
  "cursor",
  "vercel",
  "notion",
  "discord",
  "telegram",
  "x",
  "custom",
]);

const BUILTIN_SERVICE_SET = new Set(BUILTIN_INTENT_SERVICES);

export const INTENT_SERVICE_ALIASES = Object.freeze({
  openai: "chatgpt",
  anthropic: "claude",
  twitter: "x",
});

const CUSTOM_SERVICE_DOMAIN_HINTS = Object.freeze({
  deepseek: "deepseek.com",
  microsoft: "microsoft.com",
  outlook: "microsoft.com",
  tiktok: "tiktok.com",
  linear: "linear.app",
  gitlab: "gitlab.com",
  slack: "slack.com",
});

export const INTENT_SERVICE_PRESETS = Object.freeze([
  { key: "chatgpt", label: "ChatGPT", defaultSender: "openai.com", defaultKeyword: "code" },
  { key: "claude", label: "Claude", defaultSender: "anthropic.com", defaultKeyword: "verification" },
  { key: "github", label: "GitHub", defaultSender: "github.com", defaultKeyword: "verification" },
  { key: "apple", label: "Apple", defaultSender: "id.apple.com", defaultKeyword: "verification" },
  { key: "google", label: "Google", defaultSender: "accounts.google.com", defaultKeyword: "verification" },
  { key: "stripe", label: "Stripe", defaultSender: "stripe.com", defaultKeyword: "verification" },
  { key: "cursor", label: "Cursor", defaultSender: "cursor.com", defaultKeyword: "code" },
  { key: "vercel", label: "Vercel", defaultSender: "vercel.com", defaultKeyword: "verification" },
  { key: "notion", label: "Notion", defaultSender: "notion.so", defaultKeyword: "login" },
  { key: "discord", label: "Discord", defaultSender: "discord.com", defaultKeyword: "discord" },
  { key: "telegram", label: "Telegram", defaultSender: "telegram.org", defaultKeyword: "code" },
  { key: "x", label: "X / Twitter", defaultSender: "x.com", defaultKeyword: "confirmation code" },
  { key: "custom", label: "Custom（自定义）", labelEn: "Custom", defaultSender: "example.com", defaultKeyword: "code" },
]);

export function getLocalizedIntentServicePresets(activeLocale = getCurrentLocale()) {
  const en = activeLocale === "en-US";
  return INTENT_SERVICE_PRESETS.map((item) => ({
    ...item,
    label: en && item.labelEn ? item.labelEn : item.label,
  }));
}

export const CORE_INTENT_SERVICE_KEYS = Object.freeze([
  "chatgpt",
  "claude",
  "github",
  "apple",
  "google",
  "stripe",
]);

const PRESET_BY_KEY = new Map(INTENT_SERVICE_PRESETS.map((item) => [item.key, item]));

export const INTENT_SNIPPET_LANGUAGES = Object.freeze([
  { key: "curl", label: "cURL" },
  { key: "python", label: "Python" },
  { key: "nodejs", label: "Node.js" },
  { key: "go", label: "Go" },
]);

function clampInteger(value, min, max, fallback) {
  if (value === undefined || value === null || value === "") {
    return fallback;
  }
  const num = Number(value);
  if (!Number.isFinite(num)) {
    return fallback;
  }
  const truncated = Math.trunc(num);
  return Math.min(max, Math.max(min, truncated));
}

function stripControlChars(value) {
  return String(value ?? "").replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/g, "");
}

function sanitizeIntentBaseUrl(rawBaseUrl) {
  const trimmed = stripControlChars(rawBaseUrl).trim().replace(/\/+$/, "");
  if (!trimmed) {
    return "https://mail.example.com";
  }
  if (!/^https?:\/\//i.test(trimmed)) {
    return "https://mail.example.com";
  }
  const schemeMatch = trimmed.match(/^(https?:\/\/)(.+)$/i);
  if (!schemeMatch || !schemeMatch[2]) {
    return "https://mail.example.com";
  }
  return `${schemeMatch[1].toLowerCase()}${schemeMatch[2]}`;
}

function sanitizeSafeToken(value, fallback, maxLen = 64) {
  const cleaned = stripControlChars(value).trim().slice(0, maxLen);
  return cleaned || fallback;
}

function normalizeSnippetLang(rawLang) {
  const v = String(rawLang ?? "curl").trim().toLowerCase();
  if (v === "python" || v === "py") return "python";
  if (v === "nodejs" || v === "node" || v === "node.js" || v === "js" || v === "javascript") {
    return "nodejs";
  }
  if (v === "go" || v === "golang") return "go";
  return "curl";
}

export function resolveIntentServiceLabel(serviceKey) {
  const raw = String(serviceKey ?? "").trim().toLowerCase();
  if (!raw) return "Custom";
  const canonical = INTENT_SERVICE_ALIASES[raw] || raw;
  const preset = PRESET_BY_KEY.get(canonical);
  if (preset) {
    return preset.key === "custom" ? "Custom" : preset.label;
  }
  return canonical.charAt(0).toUpperCase() + canonical.slice(1);
}

export function resolveIntentServiceTarget({
  service = "chatgpt",
  senderDomain = "",
  subjectKeyword = "",
} = {}) {
  const cleanedRaw = stripControlChars(service).trim();
  const lowered = cleanedRaw.toLowerCase();
  const canonical = INTENT_SERVICE_ALIASES[lowered] || lowered || "chatgpt";
  const cleanSender = sanitizeSafeToken(senderDomain, "", 120);
  const cleanKeyword = sanitizeSafeToken(subjectKeyword, "", 120);

  if (BUILTIN_SERVICE_SET.has(canonical) && canonical !== "custom") {
    return {
      service: canonical,
      senderDomain: cleanSender,
      subjectKeyword: cleanKeyword,
      isBuiltin: true,
    };
  }

  if (canonical === "custom") {
    return {
      service: "custom",
      senderDomain: cleanSender || (cleanKeyword ? "" : "example.com"),
      subjectKeyword: cleanKeyword,
      isBuiltin: true,
    };
  }

  let fallbackDomain = cleanSender || CUSTOM_SERVICE_DOMAIN_HINTS[canonical] || "";
  if (!fallbackDomain) {
    if (/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$/.test(canonical)) {
      fallbackDomain = canonical;
    } else {
      const domainSlug = canonical.replace(/[^a-z0-9-]/g, "").replace(/^-+|-+$/g, "").slice(0, 32);
      fallbackDomain = domainSlug ? `${domainSlug}.com` : "example.com";
    }
  }

  return {
    service: "custom",
    senderDomain: fallbackDomain,
    subjectKeyword: cleanKeyword,
    isBuiltin: false,
  };
}

export function shellSingleQuote(value, { preserveNewlines = false } = {}) {
  const raw = String(value ?? "");
  const safe = preserveNewlines
    ? raw.replace(/[\u0000-\u0009\u000b-\u001f\u007f-\u009f\u2028\u2029]+/g, "")
    : stripControlChars(raw);
  return `'${safe.replace(/'/g, "'\\''")}'`;
}

function escapeCodeDoubleQuoted(value) {
  const str = String(value ?? "");
  let out = '"';
  for (let i = 0; i < str.length; i += 1) {
    const ch = str[i];
    const code = str.charCodeAt(i);
    if (ch === "\\") out += "\\\\";
    else if (ch === '"') out += '\\"';
    else if (ch === "\n") out += "\\n";
    else if (ch === "\r") out += "\\r";
    else if (ch === "\t") out += "\\t";
    else if (ch === "<") out += "\\u003c";
    else if (ch === ">") out += "\\u003e";
    else if (code < 0x20 || (code >= 0x7f && code <= 0x9f) || code === 0x2028 || code === 0x2029) {
      out += `\\u${code.toString(16).padStart(4, "0")}`;
    } else {
      out += ch;
    }
  }
  out += '"';
  return out;
}

function safeJsonBlock(payloadObj, indent = 2) {
  return JSON.stringify(payloadObj, null, indent)
    .replace(/\u2028/g, "\\u2028")
    .replace(/\u2029/g, "\\u2029")
    .replace(/</g, "\\u003c")
    .replace(/>/g, "\\u003e");
}

export function buildIntentApiSnippet({
  lang = "curl",
  baseUrl = "https://mail.example.com",
  service = "chatgpt",
  waitSeconds = 10,
  ttlSeconds = 300,
  autoRelease = true,
  senderDomain = "",
  subjectKeyword = "",
  freshOnly = true,
  apiKey = "pool_YOUR_PROJECT_KEY",
  requestId = "",
} = {}) {
  const normalizedLang = normalizeSnippetLang(lang);
  const safeBaseUrl = sanitizeIntentBaseUrl(baseUrl);
  const endpointUrl = `${safeBaseUrl}/api/v1/pool/intents`;
  const target = resolveIntentServiceTarget({ service, senderDomain, subjectKeyword });
  const safeWaitSeconds = clampInteger(waitSeconds, 0, 15, 10);
  const safeTtlSeconds = clampInteger(ttlSeconds, 60, 86400, 300);
  const safeAutoRelease = autoRelease === undefined ? true : Boolean(autoRelease);
  const safeFreshOnly = freshOnly === undefined ? true : Boolean(freshOnly);
  const safeApiKey = sanitizeSafeToken(apiKey, "pool_YOUR_PROJECT_KEY", 128);
  const slugSource = target.isBuiltin ? target.service : String(service || "custom");
  const slugForReqId = stripControlChars(slugSource).toLowerCase().replace(/[^a-z0-9_-]/g, "").slice(0, 24) || "task";
  const safeRequestId = sanitizeSafeToken(requestId, `req-${slugForReqId}-001`, 96);

  const payload = {
    service: target.service,
    ...(target.senderDomain ? { sender_domain: target.senderDomain } : {}),
    ...(target.subjectKeyword ? { subject_keyword: target.subjectKeyword } : {}),
    fresh_only: safeFreshOnly,
    ttl_seconds: safeTtlSeconds,
    wait_seconds: safeWaitSeconds,
    auto_release_on_code: safeAutoRelease,
    request_id: safeRequestId,
  };

  if (normalizedLang === "curl") {
    const jsonBody = safeJsonBlock(payload, 2);
    const pollUrl = `${safeBaseUrl}/api/v1/pool/intents/INTENT_ID?wait_seconds=${Math.max(1, safeWaitSeconds || 5)}`;
    const pollComment =
      getCurrentLocale() === "en-US"
        ? `# If status="waiting", continue polling GET ${shellSingleQuote(pollUrl)}`
        : `# 若返回 status="waiting"，可继续轮询 GET ${shellSingleQuote(pollUrl)}`;
    return [
      `curl -X POST ${shellSingleQuote(endpointUrl)} \\`,
      `  -H ${shellSingleQuote(`Authorization: Bearer ${safeApiKey}`)} \\`,
      "  -H 'Content-Type: application/json' \\",
      `  -d ${shellSingleQuote(jsonBody, { preserveNewlines: true })}`,
      pollComment,
    ].join("\n");
  }

  if (normalizedLang === "python") {
    const pyLines = [
      `        "service": ${escapeCodeDoubleQuoted(payload.service)},`,
      ...(payload.sender_domain
        ? [`        "sender_domain": ${escapeCodeDoubleQuoted(payload.sender_domain)},`]
        : []),
      ...(payload.subject_keyword
        ? [`        "subject_keyword": ${escapeCodeDoubleQuoted(payload.subject_keyword)},`]
        : []),
      `        "fresh_only": ${payload.fresh_only ? "True" : "False"},`,
      `        "ttl_seconds": ${payload.ttl_seconds},`,
      `        "wait_seconds": ${payload.wait_seconds},`,
      `        "auto_release_on_code": ${payload.auto_release_on_code ? "True" : "False"},`,
      `        "request_id": ${escapeCodeDoubleQuoted(payload.request_id)},`,
    ];
    const clientTimeout = Math.max(10, safeWaitSeconds + 10);
    return [
      "import requests",
      "",
      `BASE_URL = ${escapeCodeDoubleQuoted(safeBaseUrl)}`,
      `HEADERS = {"Authorization": "Bearer " + ${escapeCodeDoubleQuoted(safeApiKey)}}`,
      "",
      "resp = requests.post(",
      '    BASE_URL + "/api/v1/pool/intents",',
      "    headers=HEADERS,",
      "    json={",
      ...pyLines,
      "    },",
      `    timeout=${clientTimeout},`,
      ")",
      "resp.raise_for_status()",
      'intent = resp.json().get("data") or resp.json()',
      'if intent.get("status") == "fulfilled":',
      '    print("OTP:", intent["otp_code"], "Address:", intent["address"])',
      "else:",
      '    print("Waiting:", intent["address"], "Poll:", intent.get("status_url"))',
    ].join("\n");
  }

  if (normalizedLang === "nodejs") {
    const bodyJsonIndented = safeJsonBlock(payload, 2)
      .split("\n")
      .map((line, idx) => (idx === 0 ? line : `  ${line}`))
      .join("\n");
    return [
      `const baseUrl = ${escapeCodeDoubleQuoted(safeBaseUrl)};`,
      `const apiKey = ${escapeCodeDoubleQuoted(safeApiKey)};`,
      "",
      'const res = await fetch(baseUrl + "/api/v1/pool/intents", {',
      '  method: "POST",',
      "  headers: {",
      '    Authorization: "Bearer " + apiKey,',
      '    "Content-Type": "application/json",',
      "  },",
      `  body: JSON.stringify(${bodyJsonIndented}),`,
      "});",
      "if (!res.ok) throw new Error(`HTTP ${res.status}`);",
      "const body = await res.json();",
      "const intent = body.data ?? body;",
      'if (intent.status === "fulfilled") {',
      '  console.log("OTP:", intent.otp_code, "Address:", intent.address);',
      "} else {",
      '  console.log("Waiting:", intent.address, "Poll:", intent.status_url);',
      "}",
    ].join("\n");
  }

  const goFields = [
    `\t\t"service":              ${escapeCodeDoubleQuoted(payload.service)},`,
    ...(payload.sender_domain
      ? [`\t\t"sender_domain":        ${escapeCodeDoubleQuoted(payload.sender_domain)},`]
      : []),
    ...(payload.subject_keyword
      ? [`\t\t"subject_keyword":      ${escapeCodeDoubleQuoted(payload.subject_keyword)},`]
      : []),
    `\t\t"fresh_only":           ${payload.fresh_only ? "true" : "false"},`,
    `\t\t"ttl_seconds":          ${payload.ttl_seconds},`,
    `\t\t"wait_seconds":         ${payload.wait_seconds},`,
    `\t\t"auto_release_on_code": ${payload.auto_release_on_code ? "true" : "false"},`,
    `\t\t"request_id":           ${escapeCodeDoubleQuoted(payload.request_id)},`,
  ];
  const goTimeoutSec = Math.max(10, safeWaitSeconds + 10);
  return [
    "package main",
    "",
    "import (",
    '\t"bytes"',
    '\t"encoding/json"',
    '\t"fmt"',
    '\t"io"',
    '\t"net/http"',
    '\t"time"',
    ")",
    "",
    "func main() {",
    "\tpayload, _ := json.Marshal(map[string]any{",
    ...goFields,
    "\t})",
    `\treq, err := http.NewRequest(http.MethodPost, ${escapeCodeDoubleQuoted(endpointUrl)}, bytes.NewReader(payload))`,
    "\tif err != nil {",
    "\t\tpanic(err)",
    "\t}",
    `\treq.Header.Set("Authorization", "Bearer "+${escapeCodeDoubleQuoted(safeApiKey)})`,
    '\treq.Header.Set("Content-Type", "application/json")',
    "",
    `\tclient := &http.Client{Timeout: ${goTimeoutSec} * time.Second}`,
    "\tresp, err := client.Do(req)",
    "\tif err != nil {",
    "\t\tpanic(err)",
    "\t}",
    "\tdefer resp.Body.Close()",
    "\traw, _ := io.ReadAll(resp.Body)",
    '\tfmt.Printf("status=%d body=%s\\n", resp.StatusCode, raw)',
    "}",
  ].join("\n");
}
