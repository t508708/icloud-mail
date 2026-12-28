/**
 * Wave 8 Public Readonly Webmail — Pure Functional Model & Deterministic Scheduler
 * Contract F (W4 + U2): Thread aggregation, OTP highlight extraction (0..1 float & % fallback),
 * full-text/OTP/sender-domain filtering, W10 pickup live state machine, XSS-safe plain-text
 * sanitization, and adaptive polling with injectable clock/timers (zero hard-coded sleep).
 */

export const WEBMAIL_OPTICAL_BUDGET_MAX_LAYERS = 4;
export const WEBMAIL_THEME_STORAGE_KEY = "icm-public-webmail-theme";
export const VALID_THEME_MODES = Object.freeze(["system", "light", "dark"]);

const SUBJECT_PREFIX_RE = /^(?:\s*(?:(?:re|fw|fwd|回复|答复|转发)\s*(?:\[\d+\])?\s*[:：]|\[\s*(?:re|fw|fwd|\d+)\s*\])\s*)+/i;
const BLOCK_BREAK_TAG_RE = /<\/?(?:p|div|br|tr|li|ul|ol|h[1-6]|blockquote|pre|section|article|header|footer|hr)\b[^>]*>/gi;
const STRIP_CONTAINER_TAG_RE = /<(?:script|style|head|noscript|iframe|object|embed|svg|math)\b[^>]*>[\s\S]*?<\/(?:script|style|head|noscript|iframe|object|embed|svg|math)>/gi;
const ANY_HTML_TAG_RE = /<[^>]+>/g;
const CTRL_CHARS_RE = /[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F]/g;

const HTML_ESCAPE_MAP = Object.freeze({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
});

const NAMED_ENTITY_MAP = Object.freeze({
  nbsp: " ", amp: "&", lt: "<", gt: ">", quot: '"', apos: "'",
  "#39": "'", "#x27": "'", mdash: "—", ndash: "–", hellip: "…", bull: "•", copy: "©",
});

export function escapeHtmlText(input) {
  const raw = String(input ?? "");
  return raw ? raw.replace(/[&<>"']/g, (ch) => HTML_ESCAPE_MAP[ch] || ch) : "";
}

export function stripEmailInlineStyles(htmlInput) {
  const raw = String(htmlInput ?? "");
  if (!raw) return "";
  const withoutBlocks = raw.replace(/<(?:style|script)\b[^>]*>[\s\S]*?<\/(?:style|script)\s*>/gi, "");
  let out = "";
  let i = 0;
  const len = withoutBlocks.length;
  while (i < len) {
    const lt = withoutBlocks.indexOf("<", i);
    if (lt === -1) {
      out += withoutBlocks.slice(i);
      break;
    }
    out += withoutBlocks.slice(i, lt);
    const nextCh = withoutBlocks[lt + 1] || "";
    if (!/[a-zA-Z]/.test(nextCh)) {
      out += "<";
      i = lt + 1;
      continue;
    }
    let cursor = lt + 1;
    while (cursor < len && /[a-zA-Z0-9:-]/.test(withoutBlocks[cursor])) cursor += 1;
    const tagName = withoutBlocks.slice(lt + 1, cursor);
    const lowerTag = tagName.toLowerCase();
    let keptAttrs = "";
    let selfClose = false;
    let closed = false;
    while (cursor < len) {
      const wsStart = cursor;
      while (cursor < len && /\s/.test(withoutBlocks[cursor])) cursor += 1;
      const leadingWs = withoutBlocks.slice(wsStart, cursor) || " ";
      if (cursor >= len) break;
      const ch = withoutBlocks[cursor];
      if (ch === ">") {
        closed = true;
        cursor += 1;
        break;
      }
      if (ch === "/" && withoutBlocks[cursor + 1] === ">") {
        selfClose = true;
        closed = true;
        cursor += 2;
        break;
      }
      if (ch === "/") {
        cursor += 1;
        continue;
      }
      const nameStart = cursor;
      while (cursor < len && !/[\s=/>]/.test(withoutBlocks[cursor])) cursor += 1;
      const attrName = withoutBlocks.slice(nameStart, cursor);
      const lowerAttr = attrName.toLowerCase();
      const wsAfterName = cursor;
      while (cursor < len && /\s/.test(withoutBlocks[cursor])) cursor += 1;
      let attrValRaw = "";
      if (withoutBlocks[cursor] === "=") {
        cursor += 1;
        while (cursor < len && /\s/.test(withoutBlocks[cursor])) cursor += 1;
        if (cursor < len && (withoutBlocks[cursor] === '"' || withoutBlocks[cursor] === "'")) {
          const quote = withoutBlocks[cursor];
          cursor += 1;
          while (cursor < len && withoutBlocks[cursor] !== quote) cursor += 1;
          if (cursor < len && withoutBlocks[cursor] === quote) cursor += 1;
        } else {
          while (cursor < len && !/[\s>]/.test(withoutBlocks[cursor])) cursor += 1;
        }
        attrValRaw = withoutBlocks.slice(wsAfterName, cursor);
      } else {
        cursor = wsAfterName;
      }
      const dropAttr = lowerAttr === "style"
        || lowerAttr.startsWith("on")
        || lowerAttr === "srcdoc"
        || lowerAttr === "formaction"
        || lowerAttr.includes(":");
      if (!dropAttr && attrName) {
        keptAttrs += `${leadingWs}${attrName}${attrValRaw}`;
      }
    }
    if (!closed) {
      out += withoutBlocks.slice(lt);
      break;
    }
    if (lowerTag !== "style" && lowerTag !== "script") {
      out += `<${tagName}${keptAttrs}${selfClose ? "/" : ""}>`;
    }
    i = cursor;
  }
  return out;
}

function decodeSafeEntities(text) {
  return String(text ?? "").replace(/&(#x[0-9a-f]+|#\d+|[a-z0-9]+);/gi, (full, entity) => {
    const lower = entity.toLowerCase();
    if (Object.prototype.hasOwnProperty.call(NAMED_ENTITY_MAP, lower)) return NAMED_ENTITY_MAP[lower];
    if (lower.startsWith("#x") || lower.startsWith("#")) {
      const code = lower.startsWith("#x")
        ? Number.parseInt(lower.slice(2), 16)
        : Number.parseInt(lower.slice(1), 10);
      if (Number.isFinite(code) && code >= 32 && code <= 0x10ffff && !(code >= 0xd800 && code <= 0xdfff)) {
        return String.fromCodePoint(code);
      }
      return "";
    }
    return full;
  });
}

function sanitizeControlChars(text, allowNewlines = true) {
  const stripped = String(text ?? "").replace(/\r\n?/g, "\n").replace(CTRL_CHARS_RE, "");
  return allowNewlines ? stripped : stripped.replace(/[\n\t]+/g, " ");
}

function firstNonEmptyString(...candidates) {
  for (const candidate of candidates) {
    if (candidate === null || candidate === undefined) continue;
    const clean = sanitizeControlChars(candidate, false).trim();
    if (clean) return clean;
  }
  return "";
}

function isValidDnsDomain(domain) {
  if (!domain || domain.length > 253) return false;
  const labels = domain.split(".");
  for (const label of labels) {
    if (!label || label.length > 63 || label.startsWith("-") || label.endsWith("-")) return false;
    if (!/^[a-z0-9-]+$/.test(label)) return false;
  }
  return true;
}

export function normalizeSenderDomain(input) {
  let raw = sanitizeControlChars(input ?? "", false).trim();
  if (!raw) return "";
  const angleMatch = raw.match(/<([^>]+)>/);
  if (angleMatch) raw = angleMatch[1].trim();
  const atIdx = raw.lastIndexOf("@");
  if (atIdx !== -1) raw = raw.slice(atIdx + 1);
  const candidate = raw.trim().replace(/\.+$/, "").toLowerCase();
  return isValidDnsDomain(candidate) ? candidate : "";
}

export function extractSafePlainText(htmlInput) {
  const raw = String(htmlInput ?? "");
  if (!raw.trim()) return "";
  const stripped = raw
    .replace(STRIP_CONTAINER_TAG_RE, " ")
    .replace(BLOCK_BREAK_TAG_RE, "\n")
    .replace(ANY_HTML_TAG_RE, "");
  return sanitizeControlChars(decodeSafeEntities(stripped), true)
    .split("\n")
    .map((line) => line.replace(/[ \t\f\v]+/g, " ").trim())
    .join("\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
}

export function sanitizeSingleLineSnippet(text, maxChars = 160) {
  const clean = sanitizeControlChars(text, false).replace(/\s+/g, " ").trim();
  if (!clean) return "";
  const chars = Array.from(clean);
  const limit = Math.max(24, Math.trunc(Number(maxChars) || 160));
  return chars.length <= limit ? clean : `${chars.slice(0, limit).join("")}…`;
}

function validHmeSenderAddress(value) {
  if (value.length > 320) return false;
  const parts = value.split("@");
  if (parts.length !== 2) return false;
  const [local, host] = parts;
  return /^[a-z0-9.!#$%&'*+/=?^_`{|}~-]+$/.test(local)
    && !local.startsWith(".") && !local.endsWith(".") && !local.includes("..")
    && host.includes(".") && isValidDnsDomain(host);
}

export function normalizeAppleHMESender(address, hmeSender = "") {
  const original = String(address ?? "").trim().toLowerCase();
  const split = original.indexOf("@");
  const local = original.slice(0, split);
  const host = original.slice(split + 1);
  if (split < 0 || !["icloud.com", "me.com", "icloud.com.cn"].includes(host)) return original;
  const sender = String(hmeSender ?? "").trim().toLowerCase();
  if (validHmeSenderAddress(sender)) return sender;
  const at = local.lastIndexOf("_at_");
  if (at < 1) return original;
  const encoded = local.slice(at + 4);
  const end = encoded.lastIndexOf("_");
  if (end < 1 || !/^[a-z0-9]+$/.test(encoded.slice(end + 1))) return original;
  const labels = encoded.slice(0, end).split("_");
  for (let extra = 0; extra < 2 && labels.length > 2; extra++) {
    const tag = labels[labels.length - 1];
    if (!/[0-9]/.test(tag) || !/^[a-z0-9]+$/.test(tag)) break;
    labels.pop();
  }
  const domain = labels.join(".");
  const restored = `${local.slice(0, at)}@${domain}`;
  return /^[a-z]{2,24}$/.test(domain.slice(domain.lastIndexOf(".") + 1))
    && validHmeSenderAddress(restored) ? restored : original;
}

export function normalizeWebmailLocale(raw) {
  const v = String(raw || "").trim().toLowerCase();
  if (!v) return "";
  if (v === "en" || v.startsWith("en-") || v.startsWith("en_")) return "en-US";
  if (v === "zh" || v.startsWith("zh-") || v.startsWith("zh_")) return "zh-CN";
  return "";
}

function isEnLocale(lang) {
  return normalizeWebmailLocale(lang) === "en-US";
}

const SYNC_WARNING_ZH_TO_EN = Object.freeze({
  "[ICLOUD_STORAGE_FULL] 邮箱存储空间已满，上游暂时无法接收新邮件，请联系管理员清理空间或扩容后重发。": "[ICLOUD_STORAGE_FULL] Mailbox storage is full and Apple cannot receive new incoming emails. Please contact the administrator to free space or upgrade storage, then resend.",
  "该隐藏邮箱或所属主号当前已停用，仅展示本地已归档邮件。": "This alias or its parent account is disabled; showing locally archived messages only.",
  "主号 iCloud Web 网页收件会话已过期，请前往主号详情一键重连 iCloud Web（已展示本地归档）。": "The parent account's iCloud Web session has expired. Please reconnect iCloud Web in account details (showing local archive).",
  "当前主号尚未开通 iCloud 邮件且未绑定外部转发收件器，仅展示本地已归档邮件。": "The parent account does not have iCloud Mail enabled or an external forwarder configured; showing locally archived messages only.",
  "主号 IMAP 应用专用密码认证失败，请更新 16 位 Apple 专用密码或切换至免专用密码的原生设备收件模式（已展示本地归档）。": "IMAP app-specific password authentication failed. Please update the 16-character password or switch to native device sync (showing local archive).",
  "邮箱收件通道暂时受限，当前已展示本地最新归档。": "The inbox receiving channel is temporarily restricted; showing the latest local archive.",
  "实时同步等待超时，上游响应较慢，请稍后再试（当前已展示本地最新归档）。": "Live sync timed out while waiting for upstream; showing the latest local archive.",
  "上游同步正处于短时冷却窗口，请数秒后再试（当前已展示本地最新归档）。": "Live sync is briefly throttled; please try again in a few seconds (showing local archive).",
  "实时拉取上游新邮件暂未完成（可能处于冷却或连接受限），当前已展示本地最新归档。": "Live upstream sync did not complete (possibly rate-limited or restricted); showing the latest local archive.",
  "触发主号后台同步未成功，当前已展示本地最新归档。": "Failed to trigger background sync for the parent account; showing the latest local archive.",
});

export function localizeSyncWarning(warning, lang = "zh-CN") {
  const clean = sanitizeControlChars(warning ?? "", false).trim();
  if (!clean || !isEnLocale(lang)) return clean;
  if (Object.prototype.hasOwnProperty.call(SYNC_WARNING_ZH_TO_EN, clean)) {
    return SYNC_WARNING_ZH_TO_EN[clean];
  }
  if (clean.includes("ICLOUD_STORAGE_FULL")) {
    return "[ICLOUD_STORAGE_FULL] Mailbox storage is full and Apple cannot receive new incoming emails. Please contact the administrator to free space or upgrade storage, then resend.";
  }
  if (/[\u4e00-\u9fff]/.test(clean)) {
    return "Live upstream sync did not complete; showing the latest local archive.";
  }
  return clean;
}

export function formatMailParticipants(list, fallback = "未知发件人", senderDisplay = true, lang = "zh-CN") {
  const resolvedFallback = fallback === "未知发件人" && isEnLocale(lang) ? "Unknown sender" : fallback;
  if (!list) return resolvedFallback;
  const items = Array.isArray(list) ? list : [list];
  const parts = [];
  for (const item of items) {
    if (!item) continue;
    if (typeof item === "string") {
      const clean = sanitizeControlChars(item, false).trim();
      if (clean) parts.push(senderDisplay && clean.includes("@") && !/[<>]/.test(clean) ? normalizeAppleHMESender(clean) : clean);
      continue;
    }
    const name = sanitizeControlChars(item.name ?? "", false).trim();
    const address = item.email ?? item.address ?? "";
    const email = sanitizeControlChars(senderDisplay ? normalizeAppleHMESender(address, item.display_email) : address, false).trim();
    if (name && email && name.toLowerCase() !== email.toLowerCase()) parts.push(`${name} <${email}>`);
    else if (email) parts.push(email);
    else if (name) parts.push(name);
  }
  return parts.length > 0 ? parts.join(", ") : resolvedFallback;
}

export function extractSenderDomain(fromList) {
  const items = Array.isArray(fromList) ? fromList : fromList ? [fromList] : [];
  for (const item of items) {
    const rawEmail = typeof item === "string" ? normalizeAppleHMESender(item) : normalizeAppleHMESender(item?.email ?? item?.address, item?.display_email);
    if (!rawEmail.includes("@")) continue;
    const domain = normalizeSenderDomain(rawEmail);
    if (domain) return domain;
  }
  return "";
}

export function formatAttachmentSize(bytes, lang = "zh-CN") {
  const num = Number(bytes);
  if (!Number.isFinite(num) || num < 0) return isEnLocale(lang) ? "Unknown size" : "未知大小";
  if (num < 1024) return `${Math.trunc(num)} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = num / 1024;
  let unitIdx = 0;
  while (value >= 1024 && unitIdx < units.length - 1) {
    value /= 1024;
    unitIdx += 1;
  }
  const formatted = value >= 100 ? String(Math.round(value)) : value.toFixed(1).replace(/\.0$/, "");
  return `${formatted} ${units[unitIdx]}`;
}

export function normalizeAttachmentsMeta(rawMessage = {}, lang = "zh-CN") {
  const en = isEnLocale(lang);
  const metaCandidate = Array.isArray(rawMessage?.attachments_meta)
    ? rawMessage.attachments_meta
    : Array.isArray(rawMessage?.attachmentsMeta) ? rawMessage.attachmentsMeta : null;
  const fallbackList = Array.isArray(rawMessage?.attachments) ? rawMessage.attachments : [];
  const rawList = metaCandidate && metaCandidate.length > 0 ? metaCandidate : fallbackList;
  const result = [];
  for (const item of rawList) {
    if (!item || typeof item !== "object") continue;
    const rawFilename = firstNonEmptyString(item.filename, item.name, item.file_name).trim();
    const filename = rawFilename.replace(/[\\/]+/g, " · ").trim() || (en ? "Untitled attachment" : "未命名附件");
    const contentType = firstNonEmptyString(
      item.content_type, item.contentType, item.mime_type, item.mimeType,
    ) || "application/octet-stream";
    const rawBytes = item.size_bytes ?? item.sizeBytes ?? item.size ?? item.bytes ?? -1;
    const sizeBytes = Number.isFinite(Number(rawBytes)) && Number(rawBytes) >= 0 ? Math.trunc(Number(rawBytes)) : -1;
    result.push({
      filename,
      rawFilename,
      contentType,
      sizeBytes,
      sizeLabel: formatAttachmentSize(sizeBytes, lang),
      inline: Boolean(item.inline ?? item.is_inline ?? item.isInline),
      readonlySafe: true,
    });
  }
  return result;
}

export function normalizeOtpConfidence(rawConfidence) {
  if (rawConfidence === null || rawConfidence === undefined || rawConfidence === "") {
    return { level: "high", score: null, percent: null };
  }
  if (typeof rawConfidence === "string") {
    const clean = sanitizeControlChars(rawConfidence, false).trim().toLowerCase();
    if (!clean) return { level: "high", score: null, percent: null };
    if (clean === "high" || clean === "medium" || clean === "low") {
      return { level: clean, score: null, percent: null };
    }
    if (clean.endsWith("%")) {
      const pctVal = Number(clean.slice(0, -1).trim());
      if (Number.isFinite(pctVal) && pctVal > 0) {
        const clampedPct = Math.min(100, Math.max(0, pctVal));
        const score = Number((clampedPct / 100).toFixed(4));
        const percent = Math.round(clampedPct);
        const level = score >= 0.8 ? "high" : score >= 0.5 ? "medium" : "low";
        return { level, score, percent };
      }
      return { level: "high", score: null, percent: null };
    }
  }
  const num = Number(rawConfidence);
  if (Number.isFinite(num)) {
    if (num <= 0) return { level: "high", score: null, percent: null };
    const score = num <= 1 ? num : Number((Math.min(100, num) / 100).toFixed(4));
    const percent = Math.round(score * 100);
    const level = score >= 0.8 ? "high" : score >= 0.5 ? "medium" : "low";
    return { level, score, percent };
  }
  const custom = sanitizeControlChars(rawConfidence, false).trim();
  return { level: custom || "high", score: null, percent: null };
}

export function formatOtpConfidenceLabel(confidence, matchedRule = "builtin", lang = "zh-CN") {
  const en = isEnLocale(lang);
  const norm = normalizeOtpConfidence(confidence);
  if (norm.percent !== null) {
    if (norm.level === "high") return en ? `High ${norm.percent}%` : `高置信 ${norm.percent}%`;
    if (norm.level === "medium") return en ? `Medium ${norm.percent}%` : `置信度 ${norm.percent}%`;
    return en ? `Low ${norm.percent}%` : `低置信 ${norm.percent}%`;
  }
  if (norm.level === "high") return en ? "High confidence" : "高置信提取";
  if (norm.level === "medium") return en ? "Medium confidence" : "中置信提取";
  if (norm.level === "low") return en ? "Low confidence" : "低置信提取";
  const rule = sanitizeControlChars(matchedRule, false).trim() || "builtin";
  return en ? `Rule: ${rule}` : `规则：${rule}`;
}

export function extractMessageOtp(rawMessage = {}) {
  if (!rawMessage || typeof rawMessage !== "object") return null;
  const highlight = rawMessage.otp_highlight && typeof rawMessage.otp_highlight === "object"
    ? rawMessage.otp_highlight : null;
  const cleanCode = firstNonEmptyString(
    highlight?.code, rawMessage.code, rawMessage.otp, rawMessage.otp_code,
  );
  if (!cleanCode) return null;
  const normConf = normalizeOtpConfidence(highlight?.confidence);
  const rawRule = firstNonEmptyString(highlight?.matched_rule, highlight?.matchedRule);
  const matchedRule = rawRule && rawRule.toLowerCase() !== "none" ? rawRule : "builtin";
  return {
    code: cleanCode,
    confidence: normConf.score !== null ? normConf.score : normConf.level,
    matchedRule,
  };
}

export function normalizeSubjectForThread(subject) {
  let current = sanitizeControlChars(subject, false).trim();
  let prev = "";
  while (current && current !== prev) {
    prev = current;
    current = current.replace(SUBJECT_PREFIX_RE, "").trim();
  }
  return current.replace(/\s+/g, " ").toLowerCase();
}

export function deriveThreadKey(rawMessage = {}, fallbackUid = "0") {
  const explicitKey = firstNonEmptyString(
    rawMessage?.thread_key, rawMessage?.threadKey, rawMessage?.thread_id, rawMessage?.threadId,
  );
  if (explicitKey) return explicitKey;
  const normalizedSubj = normalizeSubjectForThread(rawMessage?.subject);
  if (normalizedSubj) return `subj:${normalizedSubj}`;
  const inReplyTo = firstNonEmptyString(rawMessage?.in_reply_to, rawMessage?.inReplyTo);
  if (inReplyTo) return `reply:${inReplyTo.toLowerCase()}`;
  const msgId = firstNonEmptyString(rawMessage?.message_id, rawMessage?.messageId);
  if (msgId) return `msgid:${msgId.toLowerCase()}`;
  return `msg:${fallbackUid}`;
}

function parseTimestampMs(value) {
  if (!value) return 0;
  const raw = String(value).trim();
  let ms = Date.parse(raw);
  if (!Number.isFinite(ms)) {
    ms = Date.parse(raw.replace(/(\.\d{3})\d+/, "$1"));
  }
  return Number.isFinite(ms) ? ms : 0;
}

export function formatWebmailTime(iso, nowMs = Date.now(), lang = "zh-CN") {
  const en = isEnLocale(lang);
  if (!iso) return en ? "Unknown time" : "未知时间";
  const ms = parseTimestampMs(iso);
  if (!ms) return sanitizeControlChars(iso, false).trim() || (en ? "Unknown time" : "未知时间");
  const diffSec = Math.floor((Number(nowMs) - ms) / 1000);
  if (diffSec >= 0 && diffSec < 45) return en ? "Just now" : "刚刚";
  if (diffSec >= 45 && diffSec < 3600) return en ? `${Math.floor(diffSec / 60)}m ago` : `${Math.floor(diffSec / 60)} 分钟前`;
  if (diffSec >= 3600 && diffSec < 86400) return en ? `${Math.floor(diffSec / 3600)}h ago` : `${Math.floor(diffSec / 3600)} 小时前`;
  const d = new Date(ms);
  const pad = (n) => String(n).padStart(2, "0");
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())} ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;
}

function resolveMessageUid(rawMessage, index) {
  const idVal = rawMessage?.id;
  if (idVal !== null && idVal !== undefined && idVal !== "" && idVal !== 0 && idVal !== "0") {
    const clean = sanitizeControlChars(idVal, false).trim();
    if (clean) return clean;
  }
  const msgId = firstNonEmptyString(rawMessage?.message_id, rawMessage?.messageId);
  if (msgId) return msgId;
  const mbUid = rawMessage?.mailbox_uid ?? rawMessage?.mailboxUid;
  if (mbUid !== null && mbUid !== undefined && mbUid !== "" && mbUid !== 0 && mbUid !== "0") {
    const clean = sanitizeControlChars(mbUid, false).trim();
    if (clean) return `uid-${clean}`;
  }
  return `idx-${index}`;
}

export function normalizeInboxMessage(rawMessage = {}, index = 0, lang = "zh-CN") {
  const en = isEnLocale(lang);
  const uid = resolveMessageUid(rawMessage, index);
  const rawSubject = sanitizeControlChars(rawMessage?.subject ?? "", false).trim();
  const fromList = Array.isArray(rawMessage?.from) ? rawMessage.from : rawMessage?.from ? [rawMessage.from] : [];
  const toList = Array.isArray(rawMessage?.to) ? rawMessage.to : rawMessage?.to ? [rawMessage.to] : [];
  const ccList = Array.isArray(rawMessage?.cc) ? rawMessage.cc : rawMessage?.cc ? [rawMessage.cc] : [];

  const rawSafeHtml = String(rawMessage?.safe_html ?? rawMessage?.safeHtml ?? "").trim();
  const safeHtml = stripEmailInlineStyles(rawSafeHtml).trim();
  const hasHtml = Boolean((rawMessage?.has_html ?? rawMessage?.hasHtml ?? Boolean(safeHtml)) && safeHtml);
  const rawTextBody = sanitizeControlChars(rawMessage?.text_body ?? rawMessage?.textBody ?? "", true).trim();
  const safeTextBody = rawTextBody || extractSafePlainText(rawSafeHtml || rawMessage?.html_body || "");
  const rawSnippet = sanitizeControlChars(rawMessage?.snippet ?? "", false).trim();
  const otpInfo = extractMessageOtp(rawMessage);
  const receivedAt = firstNonEmptyString(rawMessage?.received_at, rawMessage?.receivedAt, rawMessage?.sent_at);

  return {
    uid,
    id: rawMessage?.id ?? null,
    mailboxUid: rawMessage?.mailbox_uid ?? null,
    messageId: firstNonEmptyString(rawMessage?.message_id, rawMessage?.messageId),
    threadKey: deriveThreadKey(rawMessage, uid),
    subject: rawSubject || (en ? "(No Subject)" : "(无主题)"),
    normalizedSubject: normalizeSubjectForThread(rawSubject),
    senderText: formatMailParticipants(fromList, en ? "Unknown sender" : "未知发件人", true, lang),
    senderDomain: extractSenderDomain(fromList),
    recipientsText: formatMailParticipants(toList, "", false, lang),
    ccText: formatMailParticipants(ccList, "", false, lang),
    receivedAt,
    receivedMs: parseTimestampMs(receivedAt),
    otp: otpInfo ? otpInfo.code : "",
    otpHighlight: otpInfo,
    snippet: sanitizeSingleLineSnippet(rawSnippet || safeTextBody),
    safeTextBody,
    safeHtml,
    hasHtml,
    hasHtmlSource: Boolean(hasHtml || rawMessage?.has_html || rawMessage?.safe_html),
    remoteImagesBlocked: Boolean(rawMessage?.remote_images_blocked),
    contentState: sanitizeControlChars(rawMessage?.content_state ?? "available", false).trim().toLowerCase() || "available",
    bodyTruncated: Boolean(rawMessage?.body_truncated),
    attachmentsMeta: normalizeAttachmentsMeta(rawMessage, lang),
    plusTags: Array.isArray(rawMessage?.plus_tags)
      ? rawMessage.plus_tags.map((t) => sanitizeControlChars(t, false).trim()).filter(Boolean) : [],
  };
}

function ensureNormalized(messages = [], lang = "zh-CN") {
  return (Array.isArray(messages) ? messages : []).map((m, i) => (
    m && typeof m === "object" && "safeTextBody" in m && "threadKey" in m ? m : normalizeInboxMessage(m, i, lang)
  ));
}

export function filterInboxMessages(messages = [], { query = "", onlyOtp = false, sender = "" } = {}) {
  const list = ensureNormalized(messages);
  const tokens = String(query ?? "").trim().toLowerCase().split(/\s+/).filter(Boolean);
  const senderDomainNeedle = normalizeSenderDomain(sender);
  const senderNeedle = String(sender ?? "").trim().toLowerCase();

  return list.filter((msg) => {
    if (onlyOtp && !msg.otp) return false;
    if (senderNeedle) {
      const domainMatched = senderDomainNeedle && (
        msg.senderDomain === senderDomainNeedle || msg.senderDomain.endsWith(`.${senderDomainNeedle}`)
      );
      if (!domainMatched && !`${msg.senderDomain} ${msg.senderText}`.toLowerCase().includes(senderDomainNeedle || senderNeedle)) {
        return false;
      }
    }
    if (tokens.length === 0) return true;
    const htmlPlainText = msg.safeHtml ? extractSafePlainText(msg.safeHtml) : "";
    const plusTagTokens = msg.plusTags.map((t) => (t.startsWith("+") ? t : `${t} +${t}`)).join(" ");
    const haystack = [
      msg.subject, msg.senderText, msg.senderDomain, msg.recipientsText, msg.ccText, msg.otp,
      msg.snippet, msg.safeTextBody, htmlPlainText, plusTagTokens,
      msg.attachmentsMeta.map((a) => `${a.filename} ${a.rawFilename || ""}`).join(" "),
    ].join("\n").toLowerCase();
    return tokens.every((tok) => haystack.includes(tok));
  });
}

export function groupMessagesIntoThreads(messages = [], lang = "zh-CN") {
  const en = isEnLocale(lang);
  const list = ensureNormalized(messages, lang);
  const bucketMap = new Map();
  list.forEach((msg, idx) => {
    const key = msg.threadKey || `msg:${msg.uid}`;
    if (!bucketMap.has(key)) bucketMap.set(key, []);
    bucketMap.get(key).push({ msg, idx });
  });

  const threads = [];
  for (const [threadKey, entries] of bucketMap.entries()) {
    const orderedMessages = [...entries]
      .sort((a, b) => (a.msg.receivedMs !== b.msg.receivedMs ? a.msg.receivedMs - b.msg.receivedMs : b.idx - a.idx))
      .map((e) => e.msg);
    const latestMessage = orderedMessages[orderedMessages.length - 1];
    const latestOtpMessage = [...orderedMessages].reverse().find((m) => Boolean(m.otp)) || null;
    const participants = Array.from(new Set(orderedMessages.map((m) => m.senderText).filter(Boolean)));
    const totalAttachments = orderedMessages.reduce((sum, m) => sum + m.attachmentsMeta.length, 0);

    threads.push({
      threadKey,
      subject: latestMessage.subject,
      messageCount: orderedMessages.length,
      messages: orderedMessages,
      latestMessage,
      latestReceivedAt: latestMessage.receivedAt,
      latestReceivedMs: latestMessage.receivedMs,
      participants,
      participantsLabel: participants.join(en ? ", " : "、") || (en ? "Unknown sender" : "未知发件人"),
      snippet: latestMessage.snippet || (en ? "(No summary)" : "(无正文摘要)"),
      hasOtp: Boolean(latestOtpMessage),
      latestOtp: latestOtpMessage ? latestOtpMessage.otp : "",
      latestOtpHighlight: latestOtpMessage ? latestOtpMessage.otpHighlight : null,
      totalAttachments,
    });
  }

  return threads.sort((a, b) => b.latestReceivedMs - a.latestReceivedMs);
}

export function selectTopOtpHighlight(messages = [], payloadData = null, lang = "zh-CN") {
  const en = isEnLocale(lang);
  const sortedDesc = [...ensureNormalized(messages, lang)].sort((a, b) => b.receivedMs - a.receivedMs);
  for (const msg of sortedDesc) {
    if (msg.otp && msg.otpHighlight) {
      return {
        code: msg.otp,
        confidence: msg.otpHighlight.confidence,
        matchedRule: msg.otpHighlight.matchedRule,
        messageUid: msg.uid,
        threadKey: msg.threadKey,
        subject: msg.subject,
        senderText: msg.senderText,
        receivedAt: msg.receivedAt,
      };
    }
  }
  const topFallback = extractMessageOtp(payloadData || {});
  if (!topFallback) return null;
  const fallbackSubj = en ? "Latest OTP" : "最新验证码";
  return {
    code: topFallback.code,
    confidence: topFallback.confidence,
    matchedRule: topFallback.matchedRule,
    messageUid: "",
    threadKey: "",
    subject: sanitizeControlChars(payloadData?.subject ?? fallbackSubj, false).trim() || fallbackSubj,
    senderText: sanitizeControlChars(payloadData?.sender ?? "", false).trim(),
    receivedAt: sanitizeControlChars(payloadData?.last_checked_at ?? "", false).trim(),
  };
}

export function resolveMailboxBannerState({
  hasToken = true, authFailed = false, errorStatus = 0, errorMessage = "",
  consecutiveErrors = 0, syncing = false, mailboxState = "",
  totalMessages = 0, newArrivalCount = 0, remainingSeconds = 0, syncWarning = "",
  lang = "zh-CN",
} = {}) {
  const en = isEnLocale(lang);
  const safeWarning = localizeSyncWarning(syncWarning, lang);
  if (!hasToken || authFailed || errorStatus === 401 || errorStatus === 403) {
    return {
      phase: "token_invalid", tone: "err", pulse: false, stopPolling: true,
      title: en
        ? (!hasToken ? "Missing share link token" : "Share link expired or rotated")
        : (!hasToken ? "缺少查件分享凭证" : "查件分享凭证已失效或已轮换"),
      detail: en
        ? (!hasToken
          ? "Please include the complete ?token=icm_... read-only access token in the share link."
          : "This alias share token may have been rotated, disabled, or truncated. Please ask the sender for a new link.")
        : (!hasToken
          ? "请在分享链接中附带完整的 ?token=icm_... 只读访问令牌。"
          : "该隐藏邮箱的分享令牌可能已被轮换、停用或截断，请联系分享方获取最新链接。"),
      countdownText: en ? "Auto-polling stopped" : "自动轮询已停止",
    };
  }
  if (consecutiveErrors > 0 && errorStatus !== 429) {
    const sec = Math.max(1, Math.ceil(Number(remainingSeconds) || 0));
    const fallbackDetail = en
      ? (totalMessages > 0
        ? "Keeping the latest mail snapshot. You can also click Retry Now on the right."
        : "Reconnecting to inbox channel automatically. You can also click Retry Now on the right.")
      : (totalMessages > 0
        ? "已保留最近一次邮件快照，您也可以点击右侧按钮立即重试。"
        : "正在自动重连收件通道，您也可以点击右侧按钮立即重试。");
    return {
      phase: "retrying", tone: "warn", pulse: true, stopPolling: false,
      title: en ? "Network fluctuation, retrying automatically" : "网络连接波动，正在自动重试",
      detail: sanitizeControlChars(errorMessage || fallbackDetail, false).trim(),
      countdownText: en ? `Retry #${consecutiveErrors} in ${sec}s` : `${sec}s 后第 ${consecutiveErrors} 次重试`,
    };
  }
  const rawState = String(mailboxState || "").trim().toLowerCase();
  const effectiveState = ["waiting", "received", "picked"].includes(rawState)
    ? rawState : (totalMessages > 0 ? "received" : "waiting");
  const secText = en
    ? (syncing ? "Syncing…" : (remainingSeconds > 0 ? `Next check in ${Math.ceil(remainingSeconds)}s` : "Checking soon"))
    : (syncing ? "正在同步…" : (remainingSeconds > 0 ? `${Math.ceil(remainingSeconds)}s 后检查` : "即将检查"));

  if (safeWarning && safeWarning.includes("ICLOUD_STORAGE_FULL")) {
    return {
      phase: "storage_full", tone: "err", pulse: false, stopPolling: false,
      title: en ? "iCloud storage is full — incoming mail blocked" : "iCloud 存储空间已满，无法接收新邮件",
      detail: safeWarning,
      countdownText: secText,
    };
  }

  if (effectiveState === "picked") {
    return {
      phase: "picked", tone: "ok", pulse: false, stopPolling: false,
      title: en ? "OTP email picked up" : "验证码邮件已完成取件",
      detail: safeWarning || (en
        ? `Showing ${totalMessages} message(s) with low-frequency background checks.`
        : `当前共展示 ${totalMessages} 封邮件，后台保持低频巡检。`),
      countdownText: secText,
    };
  }
  if (effectiveState === "received" || newArrivalCount > 0) {
    return {
      phase: "received", tone: "ok", pulse: true, stopPolling: false,
      title: en
        ? (newArrivalCount > 0 ? `New mail arrived (+${newArrivalCount})` : "Mail ready")
        : (newArrivalCount > 0 ? `新邮件已送达（新增 ${newArrivalCount} 封）` : "邮件已送达就绪"),
      detail: safeWarning || (en
        ? `Loaded ${totalMessages} archived message(s); watching for new mail.`
        : `当前已归档载入 ${totalMessages} 封往来邮件，持续监听后续来信。`),
      countdownText: secText,
    };
  }
  return {
    phase: "waiting", tone: "info", pulse: true, stopPolling: false,
    title: en ? "Listening for new emails…" : "正在实时监听新邮件到达…",
    detail: safeWarning || (en
      ? "No manual refresh needed. New OTP codes or confirmation emails will be pinned automatically."
      : "发送验证码或确认信后无需手动刷新，送达后将自动置顶高亮。"),
    countdownText: secText,
  };
}

export function computeNextPollDelayMs({
  phase = "waiting", pollHintMs = 0, idlePolls = 0, consecutiveErrors = 0, retryAfterMs = 0, hidden = false,
} = {}) {
  if (phase === "token_invalid") return null;
  if (consecutiveErrors > 0) {
    const expBackoff = Math.min(60_000, 4_000 * (2 ** Math.min(4, consecutiveErrors - 1)));
    const hinted = Number.isFinite(Number(retryAfterMs)) && Number(retryAfterMs) > 0
      ? Math.min(120_000, Math.max(2_000, Math.trunc(Number(retryAfterMs)))) : 0;
    const delay = Math.max(expBackoff, hinted);
    return hidden ? Math.min(90_000, delay * 2) : delay;
  }
  const safeHint = Number.isFinite(Number(pollHintMs)) && Number(pollHintMs) > 0
    ? Math.min(60_000, Math.max(3_000, Math.trunc(Number(pollHintMs)))) : 0;
  const safeIdle = Math.max(0, Math.trunc(Number(idlePolls) || 0));
  const baseDelay = safeHint > 0
    ? safeHint
    : phase === "waiting"
      ? (safeIdle < 3 ? 4_000 : safeIdle < 8 ? 7_000 : safeIdle < 15 ? 11_000 : 15_000)
      : (safeIdle < 4 ? 12_000 : 20_000);
  return hidden ? Math.min(60_000, Math.max(25_000, baseDelay * 3)) : baseDelay;
}

export function resolveThemeState(preference = "system", systemPrefersDark = false) {
  const mode = VALID_THEME_MODES.includes(preference) ? preference : "system";
  const isDark = mode === "dark" || (mode === "system" && Boolean(systemPrefersDark));
  return { mode, resolved: isDark ? "dark" : "light", isDark };
}

export function cycleThemePreference(current = "system") {
  const idx = VALID_THEME_MODES.indexOf(current);
  return idx === -1 ? "light" : VALID_THEME_MODES[(idx + 1) % VALID_THEME_MODES.length];
}

export function createAdaptivePollScheduler({
  onPoll, onCountdown,
  now = () => Date.now(),
  setTimer = (fn, ms) => setTimeout(fn, ms),
  clearTimer = (id) => clearTimeout(id),
  tickIntervalMs = 1_000,
} = {}) {
  let pollTimerId = null, tickTimerId = null, nextPollAtMs = 0, stopped = false, inFlight = false;

  function clearAllTimers() {
    if (pollTimerId !== null) { clearTimer(pollTimerId); pollTimerId = null; }
    if (tickTimerId !== null) { clearTimer(tickTimerId); tickTimerId = null; }
  }
  function getRemainingSeconds() {
    return stopped || !nextPollAtMs ? 0 : Math.max(0, Math.ceil((nextPollAtMs - now()) / 1_000));
  }
  function scheduleTick() {
    if (stopped || !nextPollAtMs || typeof onCountdown !== "function") return;
    tickTimerId = setTimer(() => {
      tickTimerId = null;
      if (stopped || inFlight) return;
      onCountdown(getRemainingSeconds());
      if (nextPollAtMs - now() > 0) scheduleTick();
    }, tickIntervalMs);
  }
  async function triggerNow(reason = "manual") {
    if (stopped && reason !== "manual_retry") return;
    if (reason === "manual_retry") stopped = false;
    if (inFlight) return;
    clearAllTimers();
    nextPollAtMs = 0;
    inFlight = true;
    try {
      if (typeof onPoll === "function") await onPoll(reason);
    } finally {
      inFlight = false;
    }
  }
  function scheduleNext(context = {}) {
    clearAllTimers();
    if (stopped) return null;
    const delayMs = computeNextPollDelayMs(context);
    if (delayMs === null) {
      stopped = true;
      nextPollAtMs = 0;
      if (typeof onCountdown === "function") onCountdown(0);
      return null;
    }
    nextPollAtMs = now() + delayMs;
    if (typeof onCountdown === "function") onCountdown(getRemainingSeconds());
    pollTimerId = setTimer(() => {
      pollTimerId = null;
      return triggerNow("scheduled");
    }, delayMs);
    scheduleTick();
    return delayMs;
  }
  function stop() {
    stopped = true;
    nextPollAtMs = 0;
    clearAllTimers();
  }

  function clearPending() {
    nextPollAtMs = 0;
    clearAllTimers();
  }

  return {
    scheduleNext, triggerNow, stop, clearPending, getRemainingSeconds,
    isStopped: () => stopped, isInFlight: () => inFlight, getNextPollAtMs: () => nextPollAtMs,
  };
}
