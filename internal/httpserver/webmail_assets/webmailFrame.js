/**
 * Wave 8 Public Readonly Webmail — Bootstrap, Query URL Builder & SSR Seed Extractor
 * Preserves server-rendered mail cards before shell hydration and encodes server-side filter params.
 */

import {
  localizeSyncWarning,
  normalizeSenderDomain,
  normalizeWebmailLocale,
  stripEmailInlineStyles,
} from "./webmailModel.js";

const CTRL_RE = /[\u0000-\u001F\u007F]/g;
const MAX_QUERY_CODEPOINTS = 200;

export function resolveWebmailLocale(win = globalThis.window, doc = globalThis.document) {
  const htmlEl = doc?.documentElement || null;
  const bodyEl = doc?.body || null;
  const fromHtmlData = normalizeWebmailLocale(htmlEl?.getAttribute?.("data-lang") || htmlEl?.dataset?.lang);
  if (fromHtmlData) return fromHtmlData;
  const fromBodyData = normalizeWebmailLocale(bodyEl?.getAttribute?.("data-lang") || bodyEl?.dataset?.lang);
  if (fromBodyData) return fromBodyData;
  try {
    const queryParams = new URLSearchParams(String(win?.location?.search || "").replace(/^[?#]/, ""));
    const fromQuery = normalizeWebmailLocale(queryParams.get("lang"));
    if (fromQuery) return fromQuery;
  } catch { /* ignore */ }
  try {
    const hashParams = new URLSearchParams(String(win?.location?.hash || "").replace(/^[?#]/, ""));
    const fromHash = normalizeWebmailLocale(hashParams.get("lang"));
    if (fromHash) return fromHash;
  } catch { /* ignore */ }
  const fromHtmlLang = normalizeWebmailLocale(htmlEl?.getAttribute?.("lang") || htmlEl?.lang);
  if (fromHtmlLang) return fromHtmlLang;
  return "zh-CN";
}

function buildLangSwitchHref(win, doc, config, targetLang) {
  const rawPathname = String(win?.location?.pathname || "").trim() || "/inbox/view";
  const params = new URLSearchParams(String(win?.location?.search || "").replace(/^[?#]/, ""));
  if (!params.get("token") && config?.token) params.set("token", config.token);
  if (!params.get("tag") && config?.tag) params.set("tag", config.tag);
  if (!params.get("remote_images") && config?.allowRemoteImages) params.set("remote_images", "1");
  params.set("lang", targetLang);
  return `${rawPathname}?${params.toString()}`;
}

export function isTruthyFlag(val) {
  return ["1", "true", "yes", "on"].includes(String(val || "").trim().toLowerCase());
}

export function normalizeSearchQueryParam(query) {
  const clean = String(query ?? "").replace(CTRL_RE, " ").trim();
  if (!clean) return "";
  const chars = Array.from(clean);
  return chars.length <= MAX_QUERY_CODEPOINTS
    ? clean
    : chars.slice(0, MAX_QUERY_CODEPOINTS).join("");
}

export function buildFilterSignature({ query = "", onlyOtp = false, otpOnly = false, sender = "" } = {}) {
  const cleanQuery = normalizeSearchQueryParam(query);
  const wantOtp = Boolean(onlyOtp || otpOnly) ? "1" : "0";
  const safeSender = normalizeSenderDomain(sender);
  return `${cleanQuery}|${wantOtp}|${safeSender}`;
}

export function resolveBootstrapConfig(win = globalThis.window, doc = globalThis.document) {
  const body = doc?.body || null;
  const getAttr = (k, camel) => String(body?.getAttribute?.(`data-${k}`) || body?.dataset?.[camel] || "").trim();
  const queryParams = new URLSearchParams(String(win?.location?.search || "").replace(/^[?#]/, ""));
  const hashParams = new URLSearchParams(String(win?.location?.hash || "").replace(/^[?#]/, ""));
  const token = getAttr("token", "token") || String(queryParams.get("token") || hashParams.get("token") || "").trim();
  const rawTag = getAttr("tag", "tag") || String(queryParams.get("tag") || hashParams.get("tag") || "").trim();
  const rawRemote = queryParams.get("remote_images") ?? getAttr("remote-images", "remoteImages");
  const rawQuery = queryParams.get("q") ?? hashParams.get("q") ?? "";
  const rawSender = queryParams.get("sender") ?? hashParams.get("sender") ?? "";
  const rawHasOtp = queryParams.get("has_otp") ?? hashParams.get("has_otp") ?? "";
  return {
    token,
    tag: rawTag.replace(/^\++/, ""),
    initialAddress: getAttr("address", "address"),
    initialLabel: getAttr("label", "label"),
    apiEndpoint: getAttr("api-endpoint", "apiEndpoint") || "/api/v1/inbox",
    initialQuery: normalizeSearchQueryParam(rawQuery),
    initialSender: String(rawSender || "").trim(),
    initialOnlyOtp: isTruthyFlag(rawHasOtp),
    allowRemoteImages: isTruthyFlag(rawRemote),
    locale: resolveWebmailLocale(win, doc),
  };
}

export function buildInboxApiUrl(config = {}, { sync = true } = {}) {
  const base = String(config.apiEndpoint || "/api/v1/inbox").trim() || "/api/v1/inbox";
  const params = new URLSearchParams();
  if (config.token) params.set("token", config.token);
  params.set("sync", sync ? "1" : "0");
  params.set("thread", "true");
  if (normalizeWebmailLocale(config.locale) === "en-US") params.set("lang", "en");
  if (config.tag) params.set("tag", config.tag);
  const safeSender = normalizeSenderDomain(config.sender ?? config.initialSender);
  if (safeSender) params.set("sender", safeSender);
  const cleanQuery = normalizeSearchQueryParam(config.query ?? config.q ?? config.initialQuery ?? "");
  if (cleanQuery) params.set("q", cleanQuery);
  const wantOtp = Boolean(config.onlyOtp ?? config.otpOnly ?? config.hasOtp ?? config.initialOnlyOtp);
  if (wantOtp) params.set("has_otp", "true");
  if (config.allowRemoteImages) params.set("remote_images", "1");
  return `${base}${base.includes("?") ? "&" : "?"}${params.toString()}`;
}

export const WEBMAIL_MAIL_PAPER_PALETTE = Object.freeze({
  scheme: "light",
  bg: "#f8fafc",
  text: "#0f172a",
  muted: "#334155",
  link: "#1d4ed8",
  border: "#cbd5e1",
  codeBg: "#eef2f7",
});

export function stripLegacyHtmlColorAttrs(htmlInput) {
  const raw = String(htmlInput ?? "");
  if (!raw) return "";
  let out = "";
  let i = 0;
  const len = raw.length;
  while (i < len) {
    const lt = raw.indexOf("<", i);
    if (lt === -1) {
      out += raw.slice(i);
      break;
    }
    out += raw.slice(i, lt);
    const nextCh = raw[lt + 1] || "";
    if (!/[a-zA-Z]/.test(nextCh)) {
      out += "<";
      i = lt + 1;
      continue;
    }
    let cursor = lt + 1;
    while (cursor < len && /[a-zA-Z0-9:-]/.test(raw[cursor])) cursor += 1;
    const tagName = raw.slice(lt + 1, cursor);
    const lowerTag = tagName.toLowerCase();
    let keptAttrs = "";
    let selfClose = false;
    let closed = false;
    while (cursor < len) {
      const wsStart = cursor;
      while (cursor < len && /\s/.test(raw[cursor])) cursor += 1;
      const leadingWs = raw.slice(wsStart, cursor) || " ";
      if (cursor >= len) break;
      const ch = raw[cursor];
      if (ch === ">") {
        closed = true;
        cursor += 1;
        break;
      }
      if (ch === "/" && raw[cursor + 1] === ">") {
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
      while (cursor < len && !/[\s=/>]/.test(raw[cursor])) cursor += 1;
      const attrName = raw.slice(nameStart, cursor);
      const lowerAttr = attrName.toLowerCase();
      const wsAfterName = cursor;
      while (cursor < len && /\s/.test(raw[cursor])) cursor += 1;
      let attrValRaw = "";
      if (raw[cursor] === "=") {
        cursor += 1;
        while (cursor < len && /\s/.test(raw[cursor])) cursor += 1;
        if (cursor < len && (raw[cursor] === '"' || raw[cursor] === "'")) {
          const quote = raw[cursor];
          cursor += 1;
          while (cursor < len && raw[cursor] !== quote) cursor += 1;
          if (cursor < len && raw[cursor] === quote) cursor += 1;
        } else {
          while (cursor < len && !/[\s>]/.test(raw[cursor])) cursor += 1;
        }
        attrValRaw = raw.slice(wsAfterName, cursor);
      } else {
        cursor = wsAfterName;
      }
      const dropLegacyColor =
        lowerAttr === "bgcolor" ||
        lowerAttr === "text" ||
        lowerAttr === "vlink" ||
        lowerAttr === "alink" ||
        (lowerTag === "body" && lowerAttr === "link") ||
        (lowerTag === "font" && lowerAttr === "color");
      if (!dropLegacyColor && attrName) {
        keptAttrs += `${leadingWs}${attrName}${attrValRaw}`;
      }
    }
    if (!closed) {
      out += raw.slice(lt);
      break;
    }
    out += `<${tagName}${keptAttrs}${selfClose ? "/" : ""}>`;
    i = cursor;
  }
  return out;
}

export function extractBodyFromSrcdoc(srcdoc) {
  const raw = String(srcdoc ?? "").trim();
  if (!raw) return "";
  const openMatch = raw.match(/<body\b[^>]*>/i);
  const closeIdx = raw.toLowerCase().lastIndexOf("</body>");
  const inner =
    openMatch && closeIdx > openMatch.index
      ? raw.slice(openMatch.index + openMatch[0].length, closeIdx)
      : raw;
  const unwrapped = inner.replace(/<\/?body\b[^>]*>/gi, "");
  return stripLegacyHtmlColorAttrs(stripEmailInlineStyles(unwrapped)).trim();
}

function parseSsrSenderList(senderLine) {
  const raw = String(senderLine ?? "").trim();
  if (!raw || raw === "未知发件人" || raw.toLowerCase() === "unknown sender") return [];
  return raw.split(",").map((part) => {
    const trimmed = part.trim();
    if (!trimmed) return null;
    const angle = trimmed.match(/^(.*?)<([^>]+)>\s*$/);
    if (angle) {
      return { name: angle[1].trim(), email: angle[2].trim() };
    }
    if (trimmed.includes("@")) {
      return { name: "", email: trimmed };
    }
    return { name: trimmed, email: "" };
  }).filter(Boolean);
}

export function extractSsrSnapshot(rootHost, lang = "") {
  if (!rootHost || typeof rootHost.querySelectorAll !== "function") {
    return { messages: [], totalArchived: 0, syncWarning: "" };
  }
  const effectiveLang = normalizeWebmailLocale(lang)
    || resolveWebmailLocale(rootHost?.ownerDocument?.defaultView, rootHost?.ownerDocument);
  const en = effectiveLang === "en-US";

  let totalArchived = 0;
  const badges = rootHost.querySelectorAll(".lg-badge");
  for (const badge of badges) {
    const txt = String(badge?.textContent || "");
    const m = txt.match(/归档\s*(\d+)\s*封/) || txt.match(/Archived\s*(\d+)/i);
    if (m) {
      totalArchived = Number.parseInt(m[1], 10) || 0;
      break;
    }
  }

  let syncWarning = "";
  const syncBanner = rootHost.querySelector?.("#sync-banner");
  if (syncBanner && !syncBanner.hidden && !syncBanner.hasAttribute?.("hidden")) {
    syncWarning = localizeSyncWarning(String(syncBanner.textContent || "").trim(), effectiveLang);
  }

  const cards = rootHost.querySelectorAll(".wm-mail-card");
  const messages = [];
  cards.forEach((card, idx) => {
    const uidAttr = String(card?.getAttribute?.("data-message-uid") || "").trim();
    const parsedUid = Number.parseInt(uidAttr, 10);
    const mailboxUid = Number.isFinite(parsedUid) && parsedUid > 0 ? parsedUid : null;

    const titleEl = card.querySelector?.(".wm-reader-title") || card.querySelector?.("h2");
    const subject = String(titleEl?.textContent || "").trim();

    let senderLine = "";
    let receivedAt = "";
    const submeta = card.querySelector?.(".wm-reader-submeta");
    const spans = submeta && typeof submeta.querySelectorAll === "function" ? submeta.querySelectorAll("span") : [];
    for (const sp of spans) {
      const text = String(sp?.textContent || "").trim();
      if (/^(?:发件人|From)[：:]/i.test(text)) {
        senderLine = text.replace(/^(?:发件人|From)[：:]\s*/i, "").trim();
      } else if (/^(?:时间|Time)[：:]/i.test(text)) {
        receivedAt = text.replace(/^(?:时间|Time)[：:]\s*/i, "").trim();
      }
    }

    const otpBtn = card.querySelector?.("[data-otp-code]") || card.querySelector?.("[data-copy-otp]");
    const otp = String(
      otpBtn?.getAttribute?.("data-otp-code") || otpBtn?.getAttribute?.("data-copy-otp") || "",
    ).trim();

    const frameEl = card.querySelector?.("iframe");
    const rawSrcdoc = frameEl ? String(frameEl.getAttribute?.("srcdoc") || frameEl.srcdoc || "") : "";
    const safeHtml = rawSrcdoc ? extractBodyFromSrcdoc(rawSrcdoc) : "";

    const preEl = card.querySelector?.(".wm-mail-body") || card.querySelector?.("pre");
    const textBody = preEl ? String(preEl.textContent || "") : "";

    const seed = {
      subject: subject || (en ? "(No Subject)" : "(无主题)"),
      from: parseSsrSenderList(senderLine),
      received_at: receivedAt,
      otp,
      has_html: Boolean(safeHtml),
      safe_html: safeHtml,
      text_body: textBody,
    };
    if (mailboxUid !== null) seed.mailbox_uid = mailboxUid;
    else seed.id = uidAttr || `ssr-${idx + 1}`;
    messages.push(seed);
  });

  if (messages.length > totalArchived) totalArchived = messages.length;
  return { messages, totalArchived, syncWarning };
}

export const THEME_LABELS = Object.freeze({
  system: "主题：跟随系统",
  light: "主题：浅色冰晶",
  dark: "主题：深空暗色",
});

export const THEME_LABELS_EN = Object.freeze({
  system: "Theme: System",
  light: "Theme: Light",
  dark: "Theme: Dark",
});

export function getThemeLabels(lang = "zh-CN") {
  return normalizeWebmailLocale(lang) === "en-US" ? THEME_LABELS_EN : THEME_LABELS;
}

export const CONTENT_STATE_HINTS = Object.freeze({
  evicted: "（该邮件正文已按归档容量策略淘汰，仅保留主题、发件人与验证码）",
  oversized: "（该邮件正文超出归档大小限制，仅展示安全元数据与验证码）",
  missing: "（暂未缓存正文内容，可点击顶部“立即同步”重试）",
  metadata_only: "（当前邮件仅归档元数据与验证码）",
});

export const CONTENT_STATE_HINTS_EN = Object.freeze({
  evicted: "(Message body was evicted by archive retention policy; only subject, sender, and OTP are retained)",
  oversized: "(Message body exceeds archive size limit; only safe metadata and OTP are shown)",
  missing: "(Message body is not cached yet; click Sync Now to retry)",
  metadata_only: "(Only metadata and OTP are archived for this message)",
});

export function getContentStateHints(lang = "zh-CN") {
  return normalizeWebmailLocale(lang) === "en-US" ? CONTENT_STATE_HINTS_EN : CONTENT_STATE_HINTS;
}

export function h(doc, tag, className = "", text = null, attrs = null, children = null) {
  const node = doc.createElement(tag);
  if (className) node.className = className;
  if (text !== null && text !== undefined) node.textContent = String(text);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null) continue;
      if (k === "type" || k === "value" || k === "placeholder" || k === "hidden" || k === "disabled") node[k] = v;
      else node.setAttribute(k, String(v));
    }
  }
  if (Array.isArray(children)) {
    for (const child of children) if (child) node.appendChild(child);
  }
  return node;
}

export function clearChildren(node) {
  while (node && node.firstChild) node.removeChild(node.firstChild);
}

export function updateScrollFadeMask(scrollEl) {
  if (!scrollEl || typeof scrollEl.setAttribute !== "function") return;
  const top = Number(scrollEl.scrollTop || 0) > 6 ? "1" : "0";
  const remain = Number(scrollEl.scrollHeight || 0) - Number(scrollEl.clientHeight || 0) - Number(scrollEl.scrollTop || 0);
  scrollEl.setAttribute("data-scroll-top", top);
  scrollEl.setAttribute("data-scroll-bottom", remain > 6 ? "1" : "0");
}

export function mountRefractSvgIfNeeded(doc, host) {
  if (!doc || typeof doc.getElementById !== "function" || doc.getElementById("lg-refract-rim") || !doc.createElementNS) return;
  const ns = "http://www.w3.org/2000/svg";
  const nsEl = (tag, attrs) => {
    const n = doc.createElementNS(ns, tag);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  };
  const svg = nsEl("svg", { class: "lg-svg-defs", "aria-hidden": "true", focusable: "false" });
  const defs = nsEl("defs", {});
  const filter = nsEl("filter", { id: "lg-refract-rim", x: "-8%", y: "-8%", width: "116%", height: "116%", "color-interpolation-filters": "sRGB" });
  filter.appendChild(nsEl("feGaussianBlur", { in: "SourceAlpha", stdDeviation: "1.2", result: "rimBlur" }));
  const spec = nsEl("feSpecularLighting", { in: "rimBlur", surfaceScale: "1.5", specularConstant: "0.75", specularExponent: "24", "lighting-color": "#ffffff", result: "rimSpec" });
  spec.appendChild(nsEl("fePointLight", { x: "-60", y: "-80", z: "160" }));
  filter.appendChild(spec);
  filter.appendChild(nsEl("feComposite", { in: "rimSpec", in2: "SourceAlpha", operator: "in", result: "rimClip" }));
  filter.appendChild(nsEl("feBlend", { mode: "screen", in: "SourceGraphic", in2: "rimClip" }));
  defs.appendChild(filter);
  svg.appendChild(defs);
  host.appendChild(svg);
}

export function buildWebmailDomSkeleton({ doc, win = globalThis.window, host, refs, state, config, locale = "zh-CN", onAppClick, onSearchInput }) {
  const en = normalizeWebmailLocale(locale) === "en-US";
  const themeLabels = getThemeLabels(locale);
  clearChildren(host);
  mountRefractSvgIfNeeded(doc, host);

  refs.addressTitle = h(doc, "h1", "wm-address", state.aliasAddress);
  refs.metaPills = h(doc, "div", "wm-meta-pills");
  refs.langLink = h(doc, "a", "wm-btn lg-motion-press", en ? "简体中文" : "English", {
    href: buildLangSwitchHref(win, doc, config, en ? "zh" : "en"),
  });
  refs.themeBtn = h(doc, "button", "wm-btn lg-motion-press", themeLabels.system, { type: "button", "data-action": "cycle-theme" });
  refs.refreshBtn = h(doc, "button", "wm-btn wm-btn--primary lg-motion-press", en ? "Sync Now" : "立即同步", { type: "button", "data-action": "manual-refresh" });
  const masthead = h(doc, "header", "wm-masthead lg-control-bar lg-tier-1", null, null, [
    h(doc, "div", "wm-brand", null, null, [h(doc, "div", "wm-eyebrow", en ? "iCloud Mail · Public Read-Only Webmail" : "iCloud Mail · 公开只读轻量 Webmail"), refs.addressTitle, refs.metaPills]),
    h(doc, "div", "wm-actions", null, null, [refs.langLink, refs.themeBtn, refs.refreshBtn]),
  ]);

  refs.liveDot = h(doc, "span", "lg-pulse-dot");
  refs.liveTitle = h(doc, "div", "wm-live-strip__title", en ? "Connecting to inbox channel…" : "正在连接收件通道…");
  refs.liveDetail = h(doc, "div", "wm-live-strip__detail", "");
  refs.liveCountdown = h(doc, "span", "lg-tabular-nums", "");
  refs.retryBtn = h(doc, "button", "wm-mini-btn lg-motion-press", en ? "Retry Now" : "立即重试", { type: "button", hidden: true, "data-action": "manual-retry" });
  refs.liveStrip = h(doc, "section", "wm-live-strip lg-alert-surface lg-motion-state", null, { role: "status", "aria-live": "polite" }, [
    h(doc, "div", "wm-live-strip__main", null, null, [h(doc, "div", "wm-live-strip__dot-wrap", null, null, [refs.liveDot]), h(doc, "div", "", null, null, [refs.liveTitle, refs.liveDetail])]),
    h(doc, "div", "wm-live-strip__right", null, null, [refs.liveCountdown, refs.retryBtn]),
  ]);

  refs.otpRuleBadge = h(doc, "span", "lg-badge lg-badge--info", en ? "High confidence" : "高置信提取");
  refs.otpCode = h(doc, "div", "wm-otp-capsule__code lg-tabular-nums", "");
  refs.otpMeta = h(doc, "div", "wm-otp-capsule__meta", "");
  refs.otpCopyBtn = h(doc, "button", "wm-btn wm-btn--primary wm-otp-copy-btn lg-motion-press lg-tabular-nums", en ? "Copy OTP" : "一键复制验证码", { type: "button", "data-action": "copy-top-otp" });
  refs.otpJumpBtn = h(doc, "button", "wm-btn lg-motion-press", en ? "View Email" : "查看原邮件", { type: "button", "data-action": "jump-top-otp" });
  refs.otpCapsule = h(doc, "section", "wm-otp-capsule lg-platter-card lg-tier-3 lg-motion-enter", null, { hidden: true }, [
    h(doc, "div", "wm-otp-capsule__info", null, null, [h(doc, "div", "wm-otp-capsule__label", en ? "Pinned Latest OTP" : "置顶最新验证码", null, [refs.otpRuleBadge]), refs.otpCode, refs.otpMeta]),
    h(doc, "div", "wm-otp-capsule__actions", null, null, [refs.otpCopyBtn, refs.otpJumpBtn]),
  ]);

  refs.searchInput = h(doc, "input", "wm-search-input", null, {
    type: "search", value: state.searchQuery, placeholder: en ? "Search subject, sender, body, OTP, or attachments…" : "搜索主题、发件人、正文、验证码或附件…", "aria-label": en ? "Search emails" : "搜索邮件关键词",
  });
  refs.searchClearBtn = h(doc, "button", "wm-search-clear", "✕", {
    type: "button", hidden: !state.searchQuery, "data-action": "clear-search", "aria-label": en ? "Clear search" : "清空搜索词",
  });
  refs.filterAllBtn = h(doc, "button", "lg-segmented__btn lg-tabular-nums", en ? "All (0)" : "全部会话 (0)", { type: "button", role: "tab", "data-action": "filter-all" });
  refs.filterOtpBtn = h(doc, "button", "lg-segmented__btn lg-tabular-nums", en ? "With OTP (0)" : "含验证码 (0)", { type: "button", role: "tab", "data-action": "filter-otp" });
  refs.segmented = h(doc, "div", "lg-segmented", null, { role: "tablist", "data-active-filter": state.onlyOtp ? "otp" : "all" }, [
    h(doc, "span", "lg-segmented__thumb"), refs.filterAllBtn, refs.filterOtpBtn,
  ]);
  refs.threadList = h(doc, "div", "wm-thread-list lg-scroll-fade");
  refs.threadList.addEventListener?.("scroll", () => updateScrollFadeMask(refs.threadList), { passive: true });

  const sidebar = h(doc, "aside", "wm-sidebar lg-platter-card lg-tier-2", null, { "aria-label": en ? "Threads and filters" : "会话线程与过滤" }, [
    h(doc, "div", "wm-filter-bar", null, null, [h(doc, "div", "wm-search-wrap", null, null, [refs.searchInput, refs.searchClearBtn]), refs.segmented]),
    refs.threadList,
  ]);

  refs.mobileBackBtn = h(doc, "button", "wm-btn wm-mobile-back lg-motion-press", en ? "← Back to list" : "← 返回会话列表", { type: "button", "data-action": "mobile-back" });
  refs.readerContent = h(doc, "div", "wm-mail-stack", null, { "data-mail-paper": WEBMAIL_MAIL_PAPER_PALETTE.bg });
  const reader = h(doc, "section", "wm-reader lg-platter-card lg-tier-2", null, {
    "aria-label": en ? "Safe email reader" : "安全邮件阅读面板",
    "data-mail-surface": "paper",
  }, [refs.mobileBackBtn, refs.readerContent]);
  refs.reader = reader;

  const communityBar = h(doc, "footer", "wm-community-bar", null, { "data-optical-row": "1", "aria-label": "Official Community" }, [
    h(doc, "span", "wm-community-bar__lead", en ? "Official Community · Updates & Scripts:" : "官方社区 · 获取更新与对接脚本："),
    h(doc, "div", "wm-community-bar__links", null, null, [
      h(doc, "a", "wm-community-link wm-community-link--qq", en ? "QQ Group 1105888476 ↗" : "QQ 群 1105888476 ↗", {
        href: "https://qm.qq.com/q/6KWBNKKDEk",
        target: "_blank",
        rel: "noopener noreferrer",
      }),
      h(doc, "a", "wm-community-link wm-community-link--tg", en ? "Telegram Group ↗" : "Telegram 群 ↗", {
        href: "https://t.me/+gvFwlbwqkCo2YWI1",
        target: "_blank",
        rel: "noopener noreferrer",
      }),
    ]),
  ]);

  refs.toast = h(doc, "div", "wm-toast", null, { hidden: true, role: "status", "aria-live": "polite", "data-optical-row": "1" });
  refs.appRoot = h(doc, "div", "wm-app lg-motion-enter", null, { "data-mobile-pane": state.mobilePane }, [
    masthead, refs.liveStrip, refs.otpCapsule, h(doc, "main", "wm-workspace", null, null, [sidebar, reader]), communityBar, refs.toast,
  ]);

  refs.appRoot.addEventListener?.("click", onAppClick);
  refs.searchInput.addEventListener?.("input", onSearchInput);
  host.appendChild(refs.appRoot);
}
