import { isEnglish, tt } from "../i18n/index.js";
import { formatTime } from "./format.js";
import { extractFirstHeaderRecipient, validHmeSenderAddress } from "./inboxRecipientHeaders.js";

export { validHmeSenderAddress };

export const RECENT_INBOX_LOOKUPS_STORAGE_KEY = "icloud-admin-recent-inbox-lookups";
export const MAX_RECENT_INBOX_LOOKUPS = 8;

/**
 * Parse an email address that may include a +tag subaddress (e.g. foo+chatgpt@icloud.com).
 */
export function parsePlusTagAddress(input) {
  const normalized = String(input ?? "").trim().toLowerCase();
  if (!normalized) {
    return { normalized: "", rootAddress: "", tag: "" };
  }

  const atIndex = normalized.lastIndexOf("@");
  if (atIndex <= 0 || atIndex === normalized.length - 1) {
    return { normalized, rootAddress: normalized, tag: "" };
  }

  const local = normalized.slice(0, atIndex);
  const domain = normalized.slice(atIndex + 1);
  const plusIndex = local.indexOf("+");
  if (plusIndex <= 0) {
    return { normalized, rootAddress: normalized, tag: "" };
  }

  const baseLocal = local.slice(0, plusIndex);
  const tag = local.slice(plusIndex + 1);
  return {
    normalized,
    rootAddress: `${baseLocal}@${domain}`,
    tag,
  };
}

const APPLE_HME_DOMAINS = new Set(["icloud.com", "me.com", "icloud.com.cn"]);

/**
 * Safely decode bare `_at_` encoded sender tokens when `@` is absent
 * (e.g. `noreply_at_tm_openai_com_s82z54a7sr6w1c` or `support_at_github_com` -> `support@github.com`).
 */
export function decodeAtEncodedAddress(rawInput) {
  const trimmed = String(rawInput ?? "").trim();
  if (!trimmed || !/_at_/i.test(trimmed)) return trimmed;

  const decodeBareToken = (token) => {
    const clean = String(token ?? "").trim();
    if (!clean || clean.includes("@") || /\s/.test(clean)) return clean;
    const lower = clean.toLowerCase();
    const at = lower.lastIndexOf("_at_");
    if (at < 1) return clean;
    const localPart = lower.slice(0, at);
    const tail = lower.slice(at + 4);
    if (!tail) return clean;
    if (tail.includes(".")) {
      const dotParts = tail.split("_").filter(Boolean);
      while (
        dotParts.length > 1 &&
        /[0-9]/.test(dotParts[dotParts.length - 1]) &&
        /^[a-z0-9]+$/.test(dotParts[dotParts.length - 1]) &&
        !dotParts[dotParts.length - 1].includes(".")
      ) {
        dotParts.pop();
      }
      const dotDomain = dotParts.join("_");
      const dotTld = dotDomain.slice(dotDomain.lastIndexOf(".") + 1);
      const dotRestored = `${localPart}@${dotDomain}`;
      if (/^[a-z]{2,24}$/.test(dotTld) && validHmeSenderAddress(dotRestored)) {
        return dotRestored;
      }
    }
    const labels = tail.split("_").filter(Boolean);
    if (labels.length < 2) return clean;
    for (let extra = 0; extra < 3 && labels.length > 2; extra += 1) {
      const last = labels[labels.length - 1];
      if (!/[0-9]/.test(last) || !/^[a-z0-9]+$/.test(last)) break;
      labels.pop();
    }
    const domain = labels.join(".");
    const tld = domain.slice(domain.lastIndexOf(".") + 1);
    const restored = `${localPart}@${domain}`;
    return /^[a-z]{2,24}$/.test(tld) && validHmeSenderAddress(restored) ? restored : clean;
  };

  const angleMatch = trimmed.match(/^(.*?)<\s*([^<>\s]+)\s*>$/);
  if (angleMatch) {
    const rawDisplay = angleMatch[1].trim();
    const rawToken = angleMatch[2].trim();
    if (!rawToken.includes("@")) {
      const decodedToken = decodeBareToken(rawToken);
      const cleanDisplay = cleanPartyDisplayName(rawDisplay);
      if (cleanDisplay && cleanDisplay.toLowerCase() !== decodedToken.toLowerCase()) {
        return `${cleanDisplay} <${decodedToken}>`;
      }
      return decodedToken;
    }
  }

  return decodeBareToken(trimmed);
}

/**
 * Mirrors backend `domain.NormalizeAppleHMESender(addr, hmeSender)` 1:1,
 * with fallback for non-Apple domains or bare `_at_` tokens.
 */
export function normalizeAppleHMESender(address, hmeSender = "") {
  const original = String(address ?? "").trim().toLowerCase();
  const split = original.indexOf("@");
  if (split < 0) return decodeAtEncodedAddress(original);
  const local = original.slice(0, split);
  const host = original.slice(split + 1);
  if (!APPLE_HME_DOMAINS.has(host)) return original;
  const sender = String(hmeSender ?? "").trim().toLowerCase();
  if (validHmeSenderAddress(sender)) return sender;
  const at = local.lastIndexOf("_at_");
  if (at < 1) return original;
  const encoded = local.slice(at + 4);
  const end = encoded.lastIndexOf("_");
  if (end < 1 || !/^[a-z0-9]+$/.test(encoded.slice(end + 1))) return original;
  const labels = encoded.slice(0, end).split("_");
  for (let extra = 0; extra < 2 && labels.length > 2; extra += 1) {
    const tag = labels[labels.length - 1];
    if (!/[0-9]/.test(tag) || !/^[a-z0-9]+$/.test(tag)) break;
    labels.pop();
  }
  const domain = labels.join(".");
  const restored = `${local.slice(0, at)}@${domain}`;
  const tld = domain.slice(domain.lastIndexOf(".") + 1);
  return /^[a-z]{2,24}$/.test(tld) && validHmeSenderAddress(restored) ? restored : original;
}

export function resolveDisplaySenderEmail(rawEmail, displayHint = "") {
  const cleanRaw = String(rawEmail ?? "").trim();
  const cleanHint = String(displayHint ?? "").trim();
  const effectiveHint =
    cleanHint && cleanHint.toLowerCase() !== cleanRaw.toLowerCase() ? cleanHint : "";
  if (cleanRaw) {
    if (cleanRaw.includes("<") || !cleanRaw.includes("@")) {
      return effectiveHint && validHmeSenderAddress(effectiveHint.toLowerCase())
        ? effectiveHint.toLowerCase()
        : decodeAppleHmeSender(cleanRaw);
    }
    return normalizeAppleHMESender(cleanRaw, effectiveHint);
  }
  if (!cleanHint) return "";
  return validHmeSenderAddress(cleanHint.toLowerCase())
    ? cleanHint.toLowerCase()
    : decodeAppleHmeSender(cleanHint);
}

/**
 * Decode Apple Hide My Email relayed sender addresses such as
 * `noreply_at_tm_openai_com_s82z54a7sr6w1c_c5tc4323@icloud.com` -> `noreply@tm.openai.com`
 * as well as formatted headers like `ChatGPT <noreply_at_tm_openai_com_...@icloud.com>`.
 */
export function decodeAppleHmeSender(rawEmail, hmeSender = "") {
  const trimmed = String(rawEmail ?? "").trim();
  if (!trimmed) return "";
  const angleMatch = trimmed.match(/^(.*?)<\s*([^<>@\s]+@[^<>@\s]+)\s*>$/);
  if (angleMatch) {
    const rawDisplay = angleMatch[1].trim();
    const rawAddr = angleMatch[2].trim();
    const decodedAddr = normalizeAppleHMESender(rawAddr, hmeSender);
    const cleanDisplay = cleanPartyDisplayName(rawDisplay);
    if (
      cleanDisplay &&
      cleanDisplay.toLowerCase() !== rawAddr.toLowerCase() &&
      cleanDisplay.toLowerCase() !== decodedAddr.toLowerCase()
    ) {
      return `${cleanDisplay} <${decodedAddr}>`;
    }
    return decodedAddr;
  }
  if (!trimmed.includes("@")) {
    return /\s/.test(trimmed) ? decodeAtEncodedAddress(trimmed) : decodeAtEncodedAddress(trimmed);
  }
  if (/\s/.test(trimmed)) return trimmed;
  return normalizeAppleHMESender(trimmed, hmeSender);
}

export function resolveUnattributedMessageFields(item, index = 0) {
  const stripCtrl = (s) => String(s ?? "").replace(/[\u0000-\u001F\u007F]+/g, " ").trim();
  let rawSender = stripCtrl(item?.display_email ?? item?.displayEmail ?? "");
  if (!rawSender) {
    if (typeof item?.fromAddress === "string" && item.fromAddress.trim()) {
      rawSender = stripCtrl(item.fromAddress);
    } else if (typeof item?.from_addr === "string" && item.from_addr.trim()) {
      rawSender = stripCtrl(item.from_addr);
    } else if (typeof item?.from === "string" && item.from.trim()) {
      rawSender = stripCtrl(item.from);
    } else if (Array.isArray(item?.from) && item.from.length > 0) {
      rawSender = stripCtrl(formatMailParty(item.from));
    }
  }
  const sender = rawSender ? decodeAppleHmeSender(rawSender) : "";
  let toFallback = stripCtrl(item?.toAddress ?? item?.to_addr ?? "");
  if (!toFallback && Array.isArray(item?.to_headers)) {
    toFallback = stripCtrl(extractFirstHeaderRecipient(item.to_headers));
  }
  if (!toFallback && typeof item?.to_headers_json === "string" && item.to_headers_json.trim()) {
    try {
      toFallback = stripCtrl(extractFirstHeaderRecipient(JSON.parse(item.to_headers_json)));
    } catch {
      toFallback = "";
    }
  }
  const rawSubject = stripCtrl(item?.subject ?? "");
  const idLabel = item?.id ?? index + 1;
  return {
    title: rawSubject || toFallback || tt(`待匹配邮件 #${idLabel}`, `Unmatched Mail #${idLabel}`),
    sender,
    detail: sender
      ? tt(`发件人：${sender}`, `From: ${sender}`)
      : tt("未自动匹配到邮箱别名，需手动指定", "Could not match alias; assign manually"),
  };
}

/**
 * Replace raw server UTC `MM-DD HH:mm` timestamps inside `sync_warning`
 * with the browser's local timezone formatted `data_as_of` timestamp.
 */
export function localizeInboxSyncWarning(rawWarning, dataAsOf) {
  const text = String(rawWarning ?? "").trim();
  if (!text || !dataAsOf) return text;
  const date = new Date(dataAsOf);
  if (Number.isNaN(date.getTime())) return text;
  const pad2 = (n) => String(n).padStart(2, "0");
  const localMonthDayTime = `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
  return text.replace(/\b\d{2}-\d{2}\s+\d{2}:\d{2}(?::\d{2})?\b/, localMonthDayTime);
}

function cleanPartyDisplayName(rawName) {
  let text = String(rawName ?? "").trim();
  if (!text) return "";
  text = text
    .replace(/\\(["'\\_])/g, "$1")
    .replace(/^["']+|["']+$/g, "")
    .trim();
  if (text.includes("@") && text.toLowerCase().includes("_at_")) {
    return decodeAppleHmeSender(text);
  }
  if (!text.includes("@") && /_at_/i.test(text) && !/\s/.test(text)) {
    const decoded = decodeAtEncodedAddress(text);
    if (decoded.includes("@")) return decoded;
  }
  if (!text.includes("@") && text.includes("_")) {
    text = text.replace(/_+/g, " ").replace(/\s{2,}/g, " ").trim();
  }
  return text;
}

/**
 * Format a mail party list (`[{ name, email }]`) for display.
 */
export function formatMailParty(list) {
  if (!list) return "";
  const items = Array.isArray(list) ? list : [list];
  const formatted = [];

  for (const item of items) {
    if (!item) continue;
    if (typeof item === "string") {
      const text = item.trim();
      if (text) formatted.push(decodeAppleHmeSender(text));
      continue;
    }
    const rawEmail = String(item.email ?? item.address ?? "").trim();
    const displayHint = String(item.display_email ?? item.displayEmail ?? "").trim();
    const email = resolveDisplaySenderEmail(rawEmail, displayHint);
    const rawName = cleanPartyDisplayName(item.name);
    const name =
      rawName && rawName.toLowerCase() === rawEmail.toLowerCase()
        ? email
        : rawName;
    if (name && email && name.toLowerCase() !== email.toLowerCase()) {
      formatted.push(`${name} <${email}>`);
    } else if (email) {
      formatted.push(email);
    } else if (name) {
      formatted.push(name);
    }
  }

  return formatted.join(", ");
}

/**
 * Format byte sizes into a human-readable string.
 */
export function formatByteSize(bytes) {
  const value = Number(bytes);
  if (!Number.isFinite(value) || value < 0) return "-";
  if (value < 1024) return `${Math.trunc(value)} B`;

  const units = ["KB", "MB", "GB", "TB"];
  let size = value / 1024;
  let unitIndex = 0;
  while (size >= 1024 && unitIndex < units.length - 1) {
    size /= 1024;
    unitIndex += 1;
  }

  const formatted = size >= 100 ? Math.round(size).toString() : size.toFixed(1).replace(/\.0$/, "");
  return `${formatted} ${units[unitIndex]}`;
}

/**
 * Format a mail timestamp relative to `now` in the active locale.
 */
export function formatRelativeMailTime(iso, now = Date.now()) {
  if (!iso) return "-";
  const date = iso instanceof Date ? iso : new Date(iso);
  const ms = date.getTime();
  if (Number.isNaN(ms)) return "-";

  const nowMs = now instanceof Date ? now.getTime() : Number(now);
  const diffSeconds = Math.floor((nowMs - ms) / 1000);

  if (diffSeconds < -60) {
    return formatTime(date);
  }
  if (diffSeconds < 60) {
    return tt("刚刚", "Just now");
  }
  if (diffSeconds < 3600) {
    const mins = Math.floor(diffSeconds / 60);
    return tt(`${mins} 分钟前`, `${mins}m ago`);
  }
  if (diffSeconds < 86400) {
    const hours = Math.floor(diffSeconds / 3600);
    return tt(`${hours} 小时前`, `${hours}h ago`);
  }
  if (diffSeconds < 7 * 86400) {
    const days = Math.floor(diffSeconds / 86400);
    return tt(`${days} 天前`, `${days}d ago`);
  }
  return formatTime(date);
}

const CONTENT_STATE_LABELS = {
  available: "正文完整",
  evicted: "正文已清理（保留主题、发件人与验证码）",
  oversized: "正文过大，仅保留摘要与验证码",
  missing: "暂未获取正文，可重试同步",
  metadata_only: "仅保存摘要与验证码",
};

const CONTENT_STATE_LABELS_EN = {
  available: "Full body available",
  evicted: "Body cleared (subject, sender & OTP kept)",
  oversized: "Body too large (summary & OTP kept)",
  missing: "Body not loaded yet; sync again",
  metadata_only: "Summary and OTP only",
};

/**
 * Return a localized description for archived mail `content_state`.
 */
export function contentStateLabel(state) {
  const key = String(state ?? "").trim().toLowerCase();
  if (!key) return tt("正文状态未知", "Unknown body state");
  if (Object.hasOwn(CONTENT_STATE_LABELS, key)) {
    return tt(CONTENT_STATE_LABELS[key], CONTENT_STATE_LABELS_EN[key]);
  }
  return tt(`未知状态（${key}）`, `Unknown state (${key})`);
}

/**
 * Build a complete sandboxed HTML document string for `<iframe sandbox="" :srcdoc="...">`.
 * Never includes any `<script>` tags.
 */
export function buildSandboxedEmailSrcdoc(
  safeHtml,
  { dark = false, remoteImages = false } = {},
) {
  const bodyContent = typeof safeHtml === "string" ? safeHtml : "";
  const imgSrc = remoteImages ? "https: data: cid:" : "data: cid:";
  const csp = `default-src 'none'; img-src ${imgSrc}; style-src 'unsafe-inline'; media-src 'none'; font-src 'none'; connect-src 'none'; form-action 'none'`;
  const palette = dark
    ? {
        scheme: "dark",
        bg: "#1d232e",
        text: "#eef2f9",
        muted: "#b4bfd0",
        border: "#333d4c",
        link: "#72b4ff",
        codeBg: "#272f3c",
      }
    : {
        scheme: "light",
        bg: "#ffffff",
        text: "#202631",
        muted: "#586577",
        border: "#e0e5ed",
        link: "#006bdf",
        codeBg: "#f3f5f8",
      };

  const htmlLang = isEnglish.value ? "en-US" : "zh-CN";
  return `<!doctype html>
<html lang="${htmlLang}">
<head>
<meta http-equiv="Content-Security-Policy" content="${csp}">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<meta name="color-scheme" content="${palette.scheme}">
<style>
  *, *::before, *::after { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    background: ${palette.bg};
    color: ${palette.text};
    color-scheme: ${palette.scheme};
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", ui-sans-serif, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif;
    font-size: 14px;
    line-height: 1.65;
    -webkit-font-smoothing: antialiased;
  }
  body {
    padding: 18px 20px;
    overflow-wrap: anywhere;
    word-break: break-word;
  }
  a {
    color: ${palette.link};
    word-break: break-all;
  }
  img, svg, video, canvas {
    max-width: 100%;
    height: auto;
  }
  table {
    max-width: 100% !important;
    border-collapse: collapse;
  }
  td, th {
    word-break: break-word;
  }
  pre, code {
    font-family: "SFMono-Regular", Consolas, "Liberation Mono", monospace;
    background: ${palette.codeBg};
    border-radius: 6px;
  }
  pre {
    max-width: 100%;
    padding: 12px 14px;
    overflow-x: auto;
    border: 1px solid ${palette.border};
  }
  code {
    padding: 2px 5px;
    font-size: 0.9em;
  }
  pre code {
    padding: 0;
    background: transparent;
  }
  blockquote {
    margin: 12px 0;
    padding: 4px 14px;
    color: ${palette.muted};
    border-left: 3px solid ${palette.border};
  }
  hr {
    border: 0;
    border-top: 1px solid ${palette.border};
    margin: 16px 0;
  }
</style>
</head>
<body>${bodyContent}</body>
</html>`;
}

/**
 * Build a validated same-origin link for `/inbox/view?token=...` share paths.
 */
export function buildInboxShareLink(relativePath, origin = globalThis.location?.origin) {
  const invalidMsg = tt("分享链接格式无效。", "Invalid share link format.");
  if (
    typeof relativePath !== "string" ||
    relativePath !== relativePath.trim() ||
    !relativePath.startsWith("/") ||
    relativePath.startsWith("//") ||
    relativePath.includes("\\") ||
    /[\u0000-\u001F\u007F]/.test(relativePath)
  ) {
    throw new TypeError(invalidMsg);
  }

  let base;
  let target;
  try {
    base = new URL(origin);
    target = new URL(relativePath, `${base.origin}/`);
  } catch {
    throw new TypeError(invalidMsg);
  }

  if (
    !["http:", "https:"].includes(base.protocol) ||
    base.username ||
    base.password ||
    target.origin !== base.origin ||
    target.hash ||
    target.pathname !== "/inbox/view"
  ) {
    throw new TypeError(invalidMsg);
  }

  const queryEntries = Array.from(target.searchParams.entries());
  if (
    queryEntries.length !== 1 ||
    queryEntries[0][0] !== "token" ||
    !String(queryEntries[0][1] || "").trim()
  ) {
    throw new TypeError(invalidMsg);
  }

  return target.href;
}

function resolveStorage(explicitStorage) {
  if (explicitStorage !== undefined) return explicitStorage;
  try {
    return typeof globalThis.localStorage !== "undefined" ? globalThis.localStorage : null;
  } catch {
    return null;
  }
}

function normalizeLookupEntry(entry) {
  if (!entry || typeof entry !== "object") return null;
  const parsed = parsePlusTagAddress(entry.address || "");
  const address = parsed.rootAddress || String(entry.address || "").trim().toLowerCase();
  if (!address) return null;

  const tag = String(entry.tag ?? parsed.tag ?? "").trim().toLowerCase();
  const idNum = Number(entry.id);
  return {
    id: Number.isFinite(idNum) && idNum > 0 ? Math.trunc(idNum) : null,
    address,
    label: String(entry.label || "").trim(),
    accountEmail: String(entry.accountEmail || entry.account_email || "").trim(),
    tag,
    viewedAt: String(entry.viewedAt || new Date().toISOString()),
  };
}

export function resolveRecentInboxLookupsStorageKey({
  adminBasePath = "",
  username = "",
} = {}) {
  const normalizedBase = String(adminBasePath || "").trim().replace(/\/+$/, "");
  const normalizedUser = String(username || "").trim().toLowerCase();
  if (!normalizedBase && !normalizedUser) {
    return RECENT_INBOX_LOOKUPS_STORAGE_KEY;
  }
  const scopeBase = encodeURIComponent(normalizedBase || "/admin");
  const scopeUser = encodeURIComponent(normalizedUser || "anonymous");
  return `${RECENT_INBOX_LOOKUPS_STORAGE_KEY}:${scopeBase}:${scopeUser}`;
}

/**
 * Load recent inbox lookup history from localStorage (max 8 entries).
 */
export function loadRecentInboxLookups(storage = resolveStorage(), options = {}) {
  if (!storage || typeof storage.getItem !== "function") {
    return [];
  }
  const hasScopedBase = Boolean(String(options?.adminBasePath || "").trim());
  const hasScopedUser = Boolean(String(options?.username || "").trim());
  const explicitEmptyUser = Boolean(
    options && Object.prototype.hasOwnProperty.call(options, "username") && !hasScopedUser,
  );
  if ((hasScopedBase || explicitEmptyUser) && !hasScopedUser) {
    return [];
  }
  const storageKey = resolveRecentInboxLookupsStorageKey(options);
  try {
    const raw = storage.getItem(storageKey);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .map(normalizeLookupEntry)
      .filter(Boolean)
      .slice(0, MAX_RECENT_INBOX_LOOKUPS);
  } catch {
    return [];
  }
}

/**
 * Save a mailbox lookup entry into localStorage history (deduplicated, max 8).
 */
export function saveRecentInboxLookup(entry, storage = resolveStorage(), options = {}) {
  const normalized = normalizeLookupEntry(entry);
  const existing = loadRecentInboxLookups(storage, options);
  if (!normalized) {
    return existing;
  }

  const keyOf = (item) => `${item.address.toLowerCase()}#${(item.tag || "").toLowerCase()}`;
  const targetKey = keyOf(normalized);
  const updated = [
    normalized,
    ...existing.filter((item) => keyOf(item) !== targetKey),
  ].slice(0, MAX_RECENT_INBOX_LOOKUPS);

  const hasScopedBase = Boolean(String(options?.adminBasePath || "").trim());
  const hasScopedUser = Boolean(String(options?.username || "").trim());
  const explicitEmptyUser = Boolean(
    options && Object.prototype.hasOwnProperty.call(options, "username") && !hasScopedUser,
  );
  if ((hasScopedBase || explicitEmptyUser) && !hasScopedUser) {
    return updated;
  }

  const storageKey = resolveRecentInboxLookupsStorageKey(options);
  if (storage && typeof storage.setItem === "function") {
    try {
      storage.setItem(storageKey, JSON.stringify(updated));
    } catch {
      // Storage quota or privacy mode errors are non-fatal.
    }
  }
  return updated;
}

/**
 * Clear recent inbox lookup history from localStorage.
 */
export function clearRecentInboxLookups(storage = resolveStorage(), options = {}) {
  if (storage && typeof storage.removeItem === "function") {
    const storageKey = resolveRecentInboxLookupsStorageKey(options);
    try {
      storage.removeItem(storageKey);
      if (options?.clearLegacy) {
        storage.removeItem(RECENT_INBOX_LOOKUPS_STORAGE_KEY);
      }
      if (options?.clearAllForBase && options?.adminBasePath && typeof storage.length === "number" && typeof storage.key === "function") {
        const prefix = `${RECENT_INBOX_LOOKUPS_STORAGE_KEY}:${encodeURIComponent(String(options.adminBasePath).trim().replace(/\/+$/, "") || "/admin")}:`;
        const matchedKeys = [];
        for (let i = 0; i < storage.length; i += 1) {
          const k = storage.key(i);
          if (typeof k === "string" && k.startsWith(prefix)) {
            matchedKeys.push(k);
          }
        }
        for (const k of matchedKeys) {
          storage.removeItem(k);
        }
      }
    } catch {
      // Ignore storage errors.
    }
  }
  return [];
}
