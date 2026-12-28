/**
 * Wave 8 Public Readonly Webmail — Zero-Inline Safe DOM Controller
 * Contract F (W4 + U2): Strictly compatible with `script-src 'self'; style-src 'self'; object-src 'none'`
 * (zero inline script/style, zero `innerHTML`, 100% `createElement` + `textContent` + `<iframe sandbox="">`).
 */

import {
  WEBMAIL_THEME_STORAGE_KEY,
  createAdaptivePollScheduler,
  cycleThemePreference,
  filterInboxMessages,
  formatOtpConfidenceLabel,
  formatWebmailTime,
  groupMessagesIntoThreads,
  localizeSyncWarning,
  normalizeInboxMessage,
  normalizeWebmailLocale,
  resolveMailboxBannerState,
  resolveThemeState,
  selectTopOtpHighlight,
  stripEmailInlineStyles,
} from "./webmailModel.js";
import {
  buildFilterSignature,
  buildInboxApiUrl,
  buildWebmailDomSkeleton,
  clearChildren,
  extractSsrSnapshot,
  getContentStateHints,
  getThemeLabels,
  h,
  resolveBootstrapConfig,
  resolveWebmailLocale,
  updateScrollFadeMask,
} from "./webmailFrame.js";

export {
  buildInboxApiUrl,
  extractSsrSnapshot,
  resolveBootstrapConfig,
  resolveWebmailLocale,
};

export function buildSandboxedEmailSrcdoc(safeHtml, allowRemoteImages = false, lang = "zh-CN") {
  const htmlLang = normalizeWebmailLocale(lang) === "en-US" ? "en-US" : "zh-CN";
  const imgSrc = allowRemoteImages ? "https: data: cid:" : "data: cid:";
  const csp = `default-src 'none'; img-src ${imgSrc}; style-src 'self'; media-src 'none'; font-src 'none'; connect-src 'none'; form-action 'none'`;
  const cleanedHtml = stripEmailInlineStyles(safeHtml);
  return `<!doctype html><html lang="${htmlLang}"><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="${csp}"><link rel="stylesheet" href="/inbox/assets/webmail-mail.css"></head><body>${cleanedHtml}</body></html>`;
}

export function createPublicWebmailController(options = {}) {
  const doc = options.doc || globalThis.document;
  const win = options.win || globalThis.window;
  const now = options.now || (() => Date.now());
  const setTimer = options.setTimer || ((fn, ms) => setTimeout(fn, ms));
  const clearTimer = options.clearTimer || ((id) => clearTimeout(id));
  const fetchImpl = options.fetchImpl || (typeof win?.fetch === "function" ? win.fetch.bind(win) : null);

  const boot = resolveBootstrapConfig(win, doc);
  const activeLocale = normalizeWebmailLocale(options.locale || options.lang) || boot.locale || "zh-CN";
  const isEn = activeLocale === "en-US";
  const themeLabels = getThemeLabels(activeLocale);
  const contentStateHints = getContentStateHints(activeLocale);
  const config = {
    token: options.initialToken !== undefined ? String(options.initialToken).trim() : boot.token,
    tag: options.initialTag !== undefined ? String(options.initialTag).trim().replace(/^\++/, "") : boot.tag,
    apiEndpoint: options.apiEndpoint || boot.apiEndpoint,
    sender: options.initialSender !== undefined ? String(options.initialSender).trim() : boot.initialSender,
    allowRemoteImages: options.allowRemoteImages !== undefined ? Boolean(options.allowRemoteImages) : boot.allowRemoteImages,
    locale: activeLocale,
  };

  const initialQueryOpt = options.initialQuery ?? options.query;
  const initialOtpOpt = options.initialOnlyOtp ?? options.otpOnly;
  const defaultInboxTitle = isEn ? "Public Read-Only Inbox" : "公开只读收件箱";
  const state = {
    locale: activeLocale,
    aliasAddress: options.initialAddress || boot.initialAddress || defaultInboxTitle,
    aliasLabel: options.initialLabel || boot.initialLabel || "",
    totalArchived: 0, mailboxState: "", lastCheckedAt: "", pollHintMs: 0, syncWarning: "",
    rawMessages: [], normalizedMessages: [], filteredMessages: [], threads: [], topOtp: null,
    searchQuery: initialQueryOpt !== undefined ? String(initialQueryOpt) : boot.initialQuery,
    onlyOtp: initialOtpOpt !== undefined ? Boolean(initialOtpOpt) : boot.initialOnlyOtp,
    selectedThreadKey: "", focusedMessageUid: "",
    expandedThreadKeys: new Set(), expandedReaderMessageUids: new Set(), plainTextMessageUids: new Set(),
    mobilePane: "list", syncing: false, authFailed: false, errorStatus: 0, errorMessage: "",
    consecutiveErrors: 0, retryAfterMs: 0, idlePolls: 0, newArrivalCount: 0, remainingSeconds: 0,
    copiedCode: "", themePreference: "system", systemPrefersDark: false, resolvedTheme: "light",
  };

  let knownMessageUids = new Set(), hasInitialSnapshot = false, hasServerJsonSnapshot = false;
  let requestSeq = 0, activeAbortController = null, inFlightFilterSig = null, lastSyncedFilterSig = null;
  let pendingFilterMicrotask = false, pendingFilterPromise = null, resolvePendingFilter = null, canceledFilterInFlight = false;
  let toastTimerId = null, copiedTimerId = null, rootHost = options.root || null;
  const refs = {};

  const getCurrentFilterSig = () => buildFilterSignature({
    query: state.searchQuery, onlyOtp: state.onlyOtp, sender: config.sender,
  });

  function abortActiveRequest() {
    if (activeAbortController) {
      try { activeAbortController.abort(); } catch { /* noop */ }
      activeAbortController = null;
    }
    inFlightFilterSig = null;
  }

  const readStoredTheme = () => {
    try { return (options.storageImpl || win?.localStorage)?.getItem?.(WEBMAIL_THEME_STORAGE_KEY) || "system"; }
    catch { return "system"; }
  };
  const writeStoredTheme = (mode) => {
    try { (options.storageImpl || win?.localStorage)?.setItem?.(WEBMAIL_THEME_STORAGE_KEY, mode); } catch { /* noop */ }
  };

  function applyTheme(preference) {
    const res = resolveThemeState(preference, state.systemPrefersDark);
    state.themePreference = res.mode;
    state.resolvedTheme = res.resolved;
    const htmlEl = doc?.documentElement;
    if (htmlEl) {
      if (typeof htmlEl.setAttribute === "function") htmlEl.setAttribute("data-theme", res.mode);
      else if (htmlEl.dataset) htmlEl.dataset.theme = res.mode;
      htmlEl.classList?.toggle?.("dark", res.isDark);
    }
    if (refs.themeBtn) {
      refs.themeBtn.textContent = themeLabels[res.mode] || themeLabels.system;
      refs.themeBtn.setAttribute("aria-label", themeLabels[res.mode] || themeLabels.system);
    }
  }

  function showToast(message) {
    if (!refs.toast) return;
    refs.toast.textContent = String(message || "");
    refs.toast.hidden = false;
    if (toastTimerId !== null) clearTimer(toastTimerId);
    toastTimerId = setTimer(() => { toastTimerId = null; if (refs.toast) refs.toast.hidden = true; }, 2200);
  }

  async function copyOtp(code, sourceLabel = (isEn ? "OTP code" : "验证码")) {
    const clean = String(code || "").trim();
    if (!clean) return false;
    let copied = false;
    const clip = options.clipboardImpl || win?.navigator?.clipboard;
    if (clip && typeof clip.writeText === "function") {
      try { await clip.writeText(clean); copied = true; } catch { copied = false; }
    }
    if (!copied && doc?.body && typeof doc.execCommand === "function") {
      const ta = h(doc, "textarea", "wm-sr-only", null, { value: clean });
      doc.body.appendChild(ta);
      ta.select?.();
      try { copied = Boolean(doc.execCommand("copy")); } catch { copied = false; }
      doc.body.removeChild(ta);
    }
    if (copied) {
      state.copiedCode = clean;
      renderOtpCapsule();
      showToast(isEn ? `Copied ${sourceLabel} ${clean}` : `已复制${sourceLabel} ${clean}`);
      if (copiedTimerId !== null) clearTimer(copiedTimerId);
      copiedTimerId = setTimer(() => { copiedTimerId = null; state.copiedCode = ""; renderOtpCapsule(); }, 2000);
    } else {
      showToast(isEn ? `Please copy OTP manually: ${clean}` : `请手动复制验证码：${clean}`);
    }
    return copied;
  }

  function recomputeDerivedModel() {
    state.normalizedMessages = state.rawMessages.map((m, idx) => normalizeInboxMessage(m, idx, activeLocale));
    state.topOtp = selectTopOtpHighlight(state.normalizedMessages, null, activeLocale);
    state.filteredMessages = filterInboxMessages(state.normalizedMessages, {
      query: state.searchQuery, onlyOtp: state.onlyOtp, sender: config.sender,
    });
    state.threads = groupMessagesIntoThreads(state.filteredMessages, activeLocale);
    if (state.threads.length === 0) {
      state.selectedThreadKey = "";
      state.focusedMessageUid = "";
      return;
    }
    const active = state.threads.find((t) => t.threadKey === state.selectedThreadKey) || state.threads[0];
    state.selectedThreadKey = active.threadKey;
    const latestUid = active.latestMessage?.uid || "";
    if (!state.focusedMessageUid || !active.messages.some((m) => m.uid === state.focusedMessageUid)) {
      state.focusedMessageUid = latestUid;
    }
    if (state.focusedMessageUid) state.expandedReaderMessageUids.add(state.focusedMessageUid);
  }

  function renderMasthead() {
    if (!refs.addressTitle) return;
    refs.addressTitle.textContent = state.aliasAddress || defaultInboxTitle;
    clearChildren(refs.metaPills);
    if (state.aliasLabel) refs.metaPills.appendChild(h(doc, "span", "lg-badge lg-badge--info", state.aliasLabel));
    if (config.tag) refs.metaPills.appendChild(h(doc, "span", "lg-badge lg-badge--ok", `+${config.tag}`));
    refs.metaPills.appendChild(h(
      doc,
      "span",
      "lg-badge lg-tabular-nums",
      isEn
        ? `Showing ${state.normalizedMessages.length} · Archived ${state.totalArchived}`
        : `展示 ${state.normalizedMessages.length} 封 · 归档 ${state.totalArchived} 封`,
    ));
    if (refs.refreshBtn) {
      refs.refreshBtn.disabled = state.syncing || !config.token;
      refs.refreshBtn.textContent = state.syncing ? (isEn ? "Syncing…" : "正在同步…") : (isEn ? "Sync Now" : "立即同步");
    }
  }

  function renderLiveBanner() {
    if (!refs.liveStrip) return null;
    const banner = resolveMailboxBannerState({
      hasToken: Boolean(config.token), authFailed: state.authFailed, errorStatus: state.errorStatus,
      errorMessage: state.errorMessage, consecutiveErrors: state.consecutiveErrors, syncing: state.syncing,
      mailboxState: state.mailboxState, totalMessages: state.normalizedMessages.length,
      newArrivalCount: state.newArrivalCount, remainingSeconds: state.remainingSeconds, syncWarning: state.syncWarning,
      lang: activeLocale,
    });
    refs.liveStrip.setAttribute("data-phase", banner.phase);
    refs.liveStrip.setAttribute("data-tone", banner.tone);
    refs.liveStrip.setAttribute("role", banner.tone === "err" ? "alert" : "status");
    refs.liveStrip.setAttribute("aria-live", banner.tone === "err" ? "assertive" : "polite");
    refs.liveDot.hidden = !banner.pulse;
    refs.liveTitle.textContent = banner.title;
    refs.liveDetail.textContent = banner.detail;
    refs.liveCountdown.textContent = banner.countdownText;
    refs.retryBtn.hidden = banner.phase !== "retrying";
    return banner;
  }

  function renderOtpCapsule() {
    if (!refs.otpCapsule) return;
    const top = state.topOtp;
    if (!top || !top.code) { refs.otpCapsule.hidden = true; return; }
    refs.otpCapsule.hidden = false;
    refs.otpCode.textContent = top.code;
    refs.otpRuleBadge.textContent = formatOtpConfidenceLabel(top.confidence, top.matchedRule, activeLocale);
    refs.otpMeta.textContent = [top.subject, top.senderText, formatWebmailTime(top.receivedAt, now(), activeLocale)].filter(Boolean).join(" · ");
    const isCopied = state.copiedCode === top.code;
    refs.otpCopyBtn.textContent = isEn
      ? (isCopied ? `✓ Copied ${top.code}` : `Copy OTP ${top.code}`)
      : (isCopied ? `✓ 已复制 ${top.code}` : `一键复制验证码 ${top.code}`);
    refs.otpCopyBtn.classList?.toggle?.("is-copied", isCopied);
    refs.otpCopyBtn.setAttribute("data-otp-code", top.code);
    refs.otpJumpBtn.hidden = !top.threadKey;
    refs.otpJumpBtn.setAttribute("data-jump-thread", top.threadKey || "");
    refs.otpJumpBtn.setAttribute("data-jump-uid", top.messageUid || "");
  }

  function renderThreadList() {
    if (!refs.threadList) return;
    clearChildren(refs.threadList);
    if (refs.segmented) {
      refs.segmented.setAttribute("data-active-filter", state.onlyOtp ? "otp" : "all");
      refs.filterAllBtn.setAttribute("aria-selected", state.onlyOtp ? "false" : "true");
      refs.filterOtpBtn.setAttribute("aria-selected", state.onlyOtp ? "true" : "false");
      const otpCount = state.normalizedMessages.filter((m) => Boolean(m.otp)).length;
      refs.filterAllBtn.textContent = isEn ? `All (${state.normalizedMessages.length})` : `全部会话 (${state.normalizedMessages.length})`;
      refs.filterOtpBtn.textContent = isEn ? `With OTP (${otpCount})` : `含验证码 (${otpCount})`;
    }
    if (refs.searchClearBtn) refs.searchClearBtn.hidden = !state.searchQuery;

    if (state.threads.length === 0) {
      const hasAnyFilter = Boolean(state.searchQuery.trim() || state.onlyOtp);
      const showFilterEmpty = hasAnyFilter || state.normalizedMessages.length > 0;
      refs.threadList.appendChild(h(doc, "div", "wm-empty", null, null, [
        h(doc, "h2", "wm-empty__title", isEn
          ? (showFilterEmpty ? "No matching emails found" : "No emails yet")
          : (showFilterEmpty ? "未找到匹配的邮件" : "暂无到达邮件")),
        h(doc, "p", "wm-empty__desc", isEn
          ? (showFilterEmpty ? "Try clearing the search query or turning off the \"With OTP\" filter." : "Listening in real time. New emails will appear here automatically.")
          : (showFilterEmpty ? "请尝试清空关键词或关闭“含验证码”过滤开关。" : "正在实时监听收件通道，新邮件送达后将自动显示在此处。")),
      ]));
      updateScrollFadeMask(refs.threadList);
      return;
    }

    for (const thread of state.threads) {
      const selected = thread.threadKey === state.selectedThreadKey;
      const expanded = state.expandedThreadKeys.has(thread.threadKey);
      const badges = h(doc, "div", "wm-meta-pills");
      if (thread.messageCount > 1) {
        badges.appendChild(h(
          doc,
          "button",
          "wm-mini-btn lg-tabular-nums",
          isEn
            ? (expanded ? `Collapse ${thread.messageCount} messages ▴` : `${thread.messageCount} messages ▾`)
            : (expanded ? `收起 ${thread.messageCount} 封往来 ▴` : `${thread.messageCount} 封往来 ▾`),
          {
            type: "button", "data-action": "toggle-thread-expand", "data-thread-key": thread.threadKey, "aria-expanded": expanded ? "true" : "false",
          },
        ));
      }
      if (thread.totalAttachments > 0) badges.appendChild(h(doc, "span", "lg-badge lg-tabular-nums", isEn ? `Attachments ${thread.totalAttachments}` : `附件 ${thread.totalAttachments}`));

      const footChildren = [badges];
      if (thread.hasOtp && thread.latestOtp) {
        footChildren.push(h(doc, "button", "wm-mini-btn wm-mini-btn--otp lg-tabular-nums", isEn ? `Copy ${thread.latestOtp}` : `复制码 ${thread.latestOtp}`, {
          type: "button", "data-action": "copy-otp", "data-otp-code": thread.latestOtp,
        }));
      }

      const rowChildren = [
        h(doc, "button", "wm-thread-row__main", null, { type: "button", "data-action": "select-thread", "data-thread-key": thread.threadKey }, [
          h(doc, "div", "wm-thread-row__top", null, null, [
            h(doc, "span", "wm-thread-row__sender", thread.participantsLabel),
            h(doc, "span", "wm-thread-row__time lg-tabular-nums", formatWebmailTime(thread.latestReceivedAt, now(), activeLocale)),
          ]),
          h(doc, "div", "wm-thread-row__subject", thread.subject),
          h(doc, "div", "wm-thread-row__snippet", thread.snippet),
        ]),
        h(doc, "div", "wm-thread-row__foot", null, null, footChildren),
      ];

      if (thread.messageCount > 1 && expanded) {
        rowChildren.push(h(doc, "div", "wm-thread-sublist", null, null, thread.messages.map((msg) => (
          h(doc, "button", "wm-thread-subitem", null, {
            type: "button", "data-optical-row": "1", "data-action": "select-thread-message",
            "data-thread-key": thread.threadKey, "data-message-uid": msg.uid,
          }, [
            h(doc, "span", "", `${msg.senderText} · ${msg.snippet || (isEn ? "(No summary)" : "(无摘要)")}`),
            h(doc, "span", "lg-tabular-nums", msg.otp ? `[${msg.otp}]` : formatWebmailTime(msg.receivedAt, now(), activeLocale)),
          ])
        ))));
      }

      refs.threadList.appendChild(h(doc, "article", selected ? "wm-thread-row lg-table-row-solid is-selected" : "wm-thread-row lg-table-row-solid", null, {
        "data-optical-row": "1", "data-thread-key": thread.threadKey,
      }, rowChildren));
    }
    updateScrollFadeMask(refs.threadList);
  }

  function renderReaderPane() {
    if (!refs.readerContent) return;
    refs.appRoot?.setAttribute("data-mobile-pane", state.mobilePane);
    clearChildren(refs.readerContent);

    const activeThread = state.threads.find((t) => t.threadKey === state.selectedThreadKey) || null;
    if (!activeThread) {
      refs.readerContent.appendChild(h(doc, "div", "wm-empty", null, null, [
        h(doc, "h2", "wm-empty__title", isEn ? "Select a thread to view details" : "选择一封邮件会话阅读详情"),
        h(doc, "p", "wm-empty__desc", isEn
          ? "Email bodies render safely in a strict sandboxed iframe (scripts and same-origin access disabled) or plain text."
          : "邮件正文通过严格沙盒 iframe（禁止脚本与同源访问）或纯文本安全呈现。"),
      ]));
      return;
    }

    const headChildren = [
      h(doc, "div", "", null, null, [
        h(doc, "h2", "wm-reader-title", activeThread.subject),
        h(doc, "div", "wm-reader-submeta lg-tabular-nums", null, null, [
          h(doc, "span", "", isEn ? `${activeThread.messageCount} message(s) in thread` : `共 ${activeThread.messageCount} 封会话邮件`),
          h(doc, "span", "", isEn ? `Participants: ${activeThread.participantsLabel}` : `参与者：${activeThread.participantsLabel}`),
        ]),
      ]),
    ];
    if (activeThread.messageCount > 1) {
      const allExpanded = activeThread.messages.every((m) => state.expandedReaderMessageUids.has(m.uid));
      headChildren.push(h(
        doc,
        "button",
        "wm-mini-btn",
        isEn
          ? (allExpanded ? "Collapse earlier messages" : "Expand all messages")
          : (allExpanded ? "折叠早期往来" : "展开全部往来"),
        {
          type: "button", "data-action": "toggle-all-reader-messages",
        },
      ));
    }
    refs.readerContent.appendChild(h(doc, "div", "wm-reader-head", null, null, headChildren));

    const stack = h(doc, "div", "wm-mail-stack");
    for (const msg of activeThread.messages) {
      const isExpanded = activeThread.messageCount === 1 || state.expandedReaderMessageUids.has(msg.uid);
      const headerItems = [
        h(doc, "span", "wm-mail-card__sender", msg.senderText),
        h(doc, "span", "wm-thread-row__time lg-tabular-nums", msg.receivedAt || (isEn ? "Unknown time" : "未知时间")),
      ];
      if (!isExpanded) headerItems.push(h(doc, "div", "wm-mail-card__collapsed-preview", msg.snippet || (isEn ? "(Click to expand)" : "(点击展开正文)")));

      const cardChildren = [
        h(doc, "button", "wm-mail-card__header", null, {
          type: "button", "data-action": "toggle-msg-collapse", "data-message-uid": msg.uid, "aria-expanded": isExpanded ? "true" : "false",
        }, headerItems),
      ];

      if (isExpanded) {
        const canSandboxHtml = Boolean(msg.hasHtml && msg.safeHtml);
        const preferPlain = state.plainTextMessageUids.has(msg.uid);
        const addrLines = [h(doc, "div", "", isEn ? `From: ${msg.senderText}` : `发件人：${msg.senderText}`)];
        if (msg.recipientsText) addrLines.push(h(doc, "div", "", isEn ? `To: ${msg.recipientsText}` : `收件人：${msg.recipientsText}`));
        if (msg.ccText) addrLines.push(h(doc, "div", "", isEn ? `CC: ${msg.ccText}` : `抄送：${msg.ccText}`));
        if (canSandboxHtml) {
          addrLines.push(h(doc, "div", "", isEn
            ? (preferPlain
              ? "Safe mode: showing sanitized plain-text view"
              : "Safe mode: strict sandboxed HTML preview (sandbox=\"\" blocks scripts and same-origin access)")
            : (preferPlain
              ? "安全模式：当前展示纯文本净化视图"
              : "安全模式：严格沙盒 HTML 预览（sandbox=\"\" 禁止脚本与同源访问）")));
        }

        const bodyItems = [h(doc, "div", "wm-mail-addresses", null, null, addrLines)];
        const toolbarItems = [];
        if (msg.otp) {
          toolbarItems.push(h(
            doc,
            "button",
            "wm-mini-btn wm-mini-btn--otp lg-tabular-nums",
            isEn ? `OTP ${msg.otp} · Click to copy` : `本封验证码 ${msg.otp} · 点击复制`,
            {
              type: "button", "data-action": "copy-otp", "data-otp-code": msg.otp,
            },
          ));
        }
        if (canSandboxHtml) {
          toolbarItems.push(h(
            doc,
            "button",
            "wm-mini-btn",
            isEn
              ? (preferPlain ? "Switch to HTML preview" : "Switch to plain text")
              : (preferPlain ? "切换沙盒 HTML 预览" : "切换纯文本视图"),
            {
              type: "button", "data-action": "toggle-msg-view-mode", "data-message-uid": msg.uid,
            },
          ));
        }
        if (toolbarItems.length > 0) bodyItems.push(h(doc, "div", "wm-mail-toolbar", null, null, toolbarItems));

        if (canSandboxHtml && !preferPlain) {
          const srcdoc = buildSandboxedEmailSrcdoc(msg.safeHtml, config.allowRemoteImages, activeLocale);
          const frame = h(doc, "iframe", "wm-mail-frame mail-frame", null, {
            sandbox: "", referrerpolicy: "no-referrer", title: isEn ? "Email body" : "邮件正文", srcdoc, "data-optical-row": "1",
          });
          frame.srcdoc = srcdoc;
          bodyItems.push(frame);
        } else {
          bodyItems.push(h(
            doc,
            "pre",
            "wm-mail-body",
            msg.safeTextBody || contentStateHints[msg.contentState] || (isEn ? "(No content available)" : "（该邮件无正文内容）"),
          ));
        }

        if (msg.attachmentsMeta.length > 0) {
          bodyItems.push(h(doc, "div", "wm-attachments", null, null, [
            h(
              doc,
              "div",
              "wm-attachments__title lg-tabular-nums",
              isEn
                ? `Attachment metadata (${msg.attachmentsMeta.length} · read-only)`
                : `附件安全元数据（${msg.attachmentsMeta.length} 项 · 只读不执行）`,
            ),
            h(doc, "div", "wm-attachments__grid", null, null, msg.attachmentsMeta.map((att) => (
              h(doc, "div", "wm-attachment-card", null, { "data-optical-row": "1" }, [
                h(doc, "div", "wm-attachment-card__name", att.filename),
                h(doc, "div", "wm-attachment-card__meta lg-tabular-nums", null, null, [
                  h(doc, "span", "", att.contentType),
                  h(doc, "span", "", `· ${att.sizeLabel}`),
                  h(doc, "span", "", isEn ? (att.inline ? "· Inline asset" : "· Attachment") : (att.inline ? "· 内联资源" : "· 标准附件")),
                ]),
              ])
            ))),
          ]));
        }
        cardChildren.push(h(doc, "div", "wm-mail-card__body-wrap", null, null, bodyItems));
      }

      stack.appendChild(h(doc, "article", "wm-mail-card", null, { "data-optical-row": "1", "data-message-uid": msg.uid }, cardChildren));
    }
    refs.readerContent.appendChild(stack);
  }

  function renderAll() {
    renderMasthead();
    const banner = renderLiveBanner();
    renderOtpCapsule();
    renderThreadList();
    renderReaderPane();
    return banner;
  }

  const scheduler = createAdaptivePollScheduler({
    now, setTimer, clearTimer,
    onCountdown(remSec) { state.remainingSeconds = remSec; renderLiveBanner(); },
    async onPoll(reason) { await fetchSnapshot(reason); },
  });

  async function fetchSnapshot(reason = "scheduled") {
    if (!config.token) { state.authFailed = true; renderAll(); scheduler.stop(); return; }
    if (typeof fetchImpl !== "function") return;

    scheduler.clearPending();
    const seq = ++requestSeq;
    abortActiveRequest();
    const abortCtrl = typeof AbortController === "function" ? new AbortController() : null;
    activeAbortController = abortCtrl;
    const reqFilterSig = getCurrentFilterSig();
    inFlightFilterSig = reqFilterSig;

    state.syncing = true;
    renderMasthead();
    renderLiveBanner();

    const url = buildInboxApiUrl(
      { ...config, query: state.searchQuery, onlyOtp: state.onlyOtp },
      { sync: reason !== "filter" },
    );
    const fetchOpts = {
      method: "GET", credentials: "omit", cache: "no-store", headers: { Accept: "application/json" },
    };
    if (abortCtrl?.signal) fetchOpts.signal = abortCtrl.signal;

    try {
      const resp = await fetchImpl(url, fetchOpts);
      if (seq !== requestSeq || abortCtrl?.signal?.aborted || reqFilterSig !== getCurrentFilterSig()) return;

      if (resp.status === 401 || resp.status === 403) {
        state.syncing = false;
        state.authFailed = true;
        state.errorStatus = resp.status;
        state.consecutiveErrors = 0;
        renderAll();
        scheduler.stop();
        return;
      }
      if (resp.status === 429) {
        const retryHeader = Number(resp.headers?.get?.("Retry-After") || 0);
        const silentRetryAfterMs = Number.isFinite(retryHeader) && retryHeader > 0 ? retryHeader * 1_000 : 0;
        state.syncing = false;
        state.errorStatus = 0;
        state.errorMessage = "";
        state.consecutiveErrors = 0;
        state.retryAfterMs = silentRetryAfterMs;
        const banner = renderAll();
        scheduler.scheduleNext({
          phase: banner.phase,
          pollHintMs: state.pollHintMs,
          idlePolls: state.idlePolls,
          retryAfterMs: silentRetryAfterMs,
          hidden: Boolean(doc?.hidden),
        });
        return;
      }
      if (!resp.ok) {
        const retryHeader = Number(resp.headers?.get?.("Retry-After") || 0);
        const hasRetained = state.rawMessages.length > 0;
        state.syncing = false;
        state.errorStatus = resp.status;
        state.consecutiveErrors += 1;
        state.retryAfterMs = Number.isFinite(retryHeader) && retryHeader > 0 ? retryHeader * 1_000 : 0;
        state.errorMessage = hasRetained
          ? (isEn
            ? `Inbox service is temporarily busy (HTTP ${resp.status}); keeping ${hasServerJsonSnapshot ? "the latest mail snapshot" : "initial page messages"}.`
            : `收件服务暂时繁忙（HTTP ${resp.status}），已保留${hasServerJsonSnapshot ? "本地邮件快照" : "页面初始邮件内容"}。`)
          : (isEn
            ? `Inbox service is temporarily busy (HTTP ${resp.status}); retrying automatically.`
            : `收件服务暂时繁忙（HTTP ${resp.status}），正在自动重试连接。`);
        const banner = renderAll();
        scheduler.scheduleNext({ phase: banner.phase, consecutiveErrors: state.consecutiveErrors, retryAfterMs: state.retryAfterMs, hidden: Boolean(doc?.hidden) });
        return;
      }

      const payload = await resp.json();
      if (seq !== requestSeq || abortCtrl?.signal?.aborted || reqFilterSig !== getCurrentFilterSig()) return;

      const data = payload?.data && typeof payload.data === "object" ? payload.data : (payload || {});
      const incoming = Array.isArray(data.messages) ? data.messages : [];
      if (data.alias?.address) state.aliasAddress = String(data.alias.address);
      if (data.alias?.label !== undefined) state.aliasLabel = String(data.alias.label || "");
      state.totalArchived = Number(data.total_archived ?? incoming.length) || 0;
      state.mailboxState = String(data.mailbox_state || "");
      state.lastCheckedAt = String(data.last_checked_at || "");
      state.pollHintMs = Number(data.poll_hint_ms || 0) || 0;
      state.syncWarning = localizeSyncWarning(String(data.sync_warning || ""), activeLocale);

      const nextUidSet = new Set(incoming.map((m, idx) => normalizeInboxMessage(m, idx, activeLocale).uid));
      let newlyArrived = 0;
      if (hasInitialSnapshot && reason !== "filter") {
        for (const uid of nextUidSet) if (!knownMessageUids.has(uid)) newlyArrived += 1;
      }
      hasInitialSnapshot = true;
      hasServerJsonSnapshot = true;
      knownMessageUids = nextUidSet;
      lastSyncedFilterSig = reqFilterSig;

      state.rawMessages = incoming;
      state.syncing = false;
      state.authFailed = false;
      state.errorStatus = 0;
      state.errorMessage = "";
      state.consecutiveErrors = 0;
      state.retryAfterMs = 0;
      state.newArrivalCount = newlyArrived;
      state.idlePolls = newlyArrived > 0 ? 0 : (reason === "scheduled" ? state.idlePolls + 1 : state.idlePolls);

      recomputeDerivedModel();
      const banner = renderAll();
      if (reason === "manual" || reason === "manual_retry") showToast(isEn ? "Synced latest mailbox status" : "已同步最新邮件状态");
      scheduler.scheduleNext({ phase: banner.phase, pollHintMs: state.pollHintMs, idlePolls: state.idlePolls, hidden: Boolean(doc?.hidden) });
    } catch (err) {
      if (seq !== requestSeq || abortCtrl?.signal?.aborted || err?.name === "AbortError" || reqFilterSig !== getCurrentFilterSig()) return;
      const hasRetained = state.rawMessages.length > 0;
      state.syncing = false;
      state.errorStatus = 0;
      state.consecutiveErrors += 1;
      state.errorMessage = hasRetained
        ? (isEn
          ? `Network connection interrupted; keeping ${hasServerJsonSnapshot ? "the latest mail snapshot" : "initial page messages"} and reconnecting.`
          : `网络连接中断，已保留${hasServerJsonSnapshot ? "最近一次邮件快照" : "页面初始邮件内容"}并自动重连。`)
        : (isEn
          ? "Network connection interrupted; reconnecting to inbox channel."
          : "网络连接中断，正在自动重连收件通道。");
      const banner = renderAll();
      scheduler.scheduleNext({ phase: banner.phase, consecutiveErrors: state.consecutiveErrors, hidden: Boolean(doc?.hidden) });
    } finally {
      if (activeAbortController === abortCtrl) {
        activeAbortController = null;
        inFlightFilterSig = null;
      }
    }
  }

  function scheduleFilterFetch() {
    const targetSig = getCurrentFilterSig();
    if (inFlightFilterSig !== null && inFlightFilterSig !== targetSig) {
      abortActiveRequest();
      requestSeq += 1;
      canceledFilterInFlight = true;
      state.syncing = false;
      renderMasthead();
      renderLiveBanner();
    }
    if (!config.token || state.authFailed || typeof fetchImpl !== "function") {
      return Promise.resolve();
    }
    if (!pendingFilterPromise) {
      pendingFilterPromise = new Promise((resolve) => { resolvePendingFilter = resolve; });
    }
    if (!pendingFilterMicrotask) {
      pendingFilterMicrotask = true;
      queueMicrotask(async () => {
        pendingFilterMicrotask = false;
        const done = resolvePendingFilter;
        const wasCanceled = canceledFilterInFlight;
        canceledFilterInFlight = false;
        pendingFilterPromise = null;
        resolvePendingFilter = null;
        try {
          const latestSig = getCurrentFilterSig();
          if (latestSig !== lastSyncedFilterSig) {
            if (inFlightFilterSig !== latestSig) {
              await fetchSnapshot("filter");
            }
          } else if (inFlightFilterSig === null) {
            state.syncing = false;
            recomputeDerivedModel();
            const banner = renderAll();
            if (wasCanceled && !scheduler.isStopped() && !state.authFailed) {
              scheduler.scheduleNext({
                phase: banner.phase,
                pollHintMs: state.pollHintMs,
                idlePolls: state.idlePolls,
                hidden: Boolean(doc?.hidden),
              });
            }
          }
        } finally {
          done?.();
        }
      });
    }
    return pendingFilterPromise;
  }

  function selectThread(threadKey, messageUid = "") {
    if (!threadKey) return;
    state.selectedThreadKey = threadKey;
    const thread = state.threads.find((t) => t.threadKey === threadKey);
    const targetUid = messageUid || thread?.latestMessage?.uid || "";
    if (targetUid) { state.focusedMessageUid = targetUid; state.expandedReaderMessageUids.add(targetUid); }
    state.mobilePane = "reader";
    renderThreadList();
    renderReaderPane();
  }

  function toggleThreadListExpand(threadKey) {
    if (!threadKey) return;
    if (state.expandedThreadKeys.has(threadKey)) state.expandedThreadKeys.delete(threadKey);
    else state.expandedThreadKeys.add(threadKey);
    renderThreadList();
  }

  function toggleReaderMessageCollapse(messageUid) {
    if (!messageUid) return;
    if (state.expandedReaderMessageUids.has(messageUid)) state.expandedReaderMessageUids.delete(messageUid);
    else state.expandedReaderMessageUids.add(messageUid);
    renderReaderPane();
  }

  function toggleMessageViewMode(messageUid) {
    if (!messageUid) return;
    if (state.plainTextMessageUids.has(messageUid)) state.plainTextMessageUids.delete(messageUid);
    else state.plainTextMessageUids.add(messageUid);
    renderReaderPane();
  }

  function setSearchQuery(query) {
    state.searchQuery = String(query ?? "");
    if (refs.searchInput && refs.searchInput.value !== state.searchQuery) refs.searchInput.value = state.searchQuery;
    recomputeDerivedModel();
    renderThreadList();
    renderReaderPane();
    return scheduleFilterFetch();
  }

  function setOnlyOtp(flag) {
    state.onlyOtp = Boolean(flag);
    recomputeDerivedModel();
    renderThreadList();
    renderReaderPane();
    return scheduleFilterFetch();
  }

  function handleAppClick(ev) {
    const actionEl = ev?.target?.closest?.("[data-action]");
    if (!actionEl) return;
    const action = actionEl.getAttribute("data-action");
    if (action === "cycle-theme") { const next = cycleThemePreference(state.themePreference); writeStoredTheme(next); applyTheme(next); }
    else if (action === "manual-refresh") void scheduler.triggerNow("manual");
    else if (action === "manual-retry") void scheduler.triggerNow("manual_retry");
    else if (action === "copy-top-otp") void copyOtp(actionEl.getAttribute("data-otp-code"), isEn ? "pinned OTP" : "置顶验证码");
    else if (action === "jump-top-otp") selectThread(actionEl.getAttribute("data-jump-thread"), actionEl.getAttribute("data-jump-uid"));
    else if (action === "copy-otp") void copyOtp(actionEl.getAttribute("data-otp-code"), isEn ? "OTP code" : "验证码");
    else if (action === "filter-all") void setOnlyOtp(false);
    else if (action === "filter-otp") void setOnlyOtp(true);
    else if (action === "clear-search") void setSearchQuery("");
    else if (action === "select-thread") selectThread(actionEl.getAttribute("data-thread-key"));
    else if (action === "toggle-thread-expand") toggleThreadListExpand(actionEl.getAttribute("data-thread-key"));
    else if (action === "select-thread-message") selectThread(actionEl.getAttribute("data-thread-key"), actionEl.getAttribute("data-message-uid"));
    else if (action === "mobile-back") { state.mobilePane = "list"; renderReaderPane(); }
    else if (action === "toggle-msg-collapse") toggleReaderMessageCollapse(actionEl.getAttribute("data-message-uid"));
    else if (action === "toggle-msg-view-mode") toggleMessageViewMode(actionEl.getAttribute("data-message-uid"));
    else if (action === "toggle-all-reader-messages") {
      const activeThread = state.threads.find((t) => t.threadKey === state.selectedThreadKey);
      if (!activeThread) return;
      if (activeThread.messages.every((m) => state.expandedReaderMessageUids.has(m.uid))) {
        state.expandedReaderMessageUids.clear();
        if (activeThread.latestMessage?.uid) state.expandedReaderMessageUids.add(activeThread.latestMessage.uid);
      } else {
        for (const m of activeThread.messages) state.expandedReaderMessageUids.add(m.uid);
      }
      renderReaderPane();
    }
  }

  function handleVisibilityChange() {
    if (doc && !doc.hidden && !state.authFailed && config.token && scheduler.getRemainingSeconds() <= 2) {
      void scheduler.triggerNow("scheduled");
    }
  }

  async function init() {
    if (!rootHost && doc) rootHost = doc.getElementById?.("webmail-app") || doc.body;
    if (doc?.documentElement?.setAttribute) {
      doc.documentElement.setAttribute("lang", activeLocale);
      doc.documentElement.setAttribute("data-lang", activeLocale);
    }
    if (rootHost && state.rawMessages.length === 0) {
      const ssrSeed = extractSsrSnapshot(rootHost, activeLocale);
      if (ssrSeed.messages.length > 0) {
        state.rawMessages = ssrSeed.messages;
        state.totalArchived = ssrSeed.totalArchived;
        state.mailboxState = "received";
        const seededUids = ssrSeed.messages.map((m, idx) => normalizeInboxMessage(m, idx, activeLocale).uid);
        knownMessageUids = new Set(seededUids);
        for (const uid of seededUids) state.expandedReaderMessageUids.add(uid);
        hasInitialSnapshot = true;
      }
      if (ssrSeed.syncWarning && !state.syncWarning) state.syncWarning = localizeSyncWarning(ssrSeed.syncWarning, activeLocale);
    }
    if (typeof win?.matchMedia === "function") {
      const mql = win.matchMedia("(prefers-color-scheme: dark)");
      state.systemPrefersDark = Boolean(mql?.matches);
      mql?.addEventListener?.("change", (e) => { state.systemPrefersDark = Boolean(e?.matches); applyTheme(state.themePreference); });
    }
    if (rootHost) {
      buildWebmailDomSkeleton({
        doc,
        win,
        host: rootHost,
        refs,
        state,
        config,
        locale: activeLocale,
        onAppClick: handleAppClick,
        onSearchInput: (ev) => { void setSearchQuery(ev?.target?.value ?? ""); },
      });
    }
    applyTheme(options.initialTheme || readStoredTheme());
    doc?.addEventListener?.("visibilitychange", handleVisibilityChange);
    recomputeDerivedModel();
    renderAll();
    await scheduler.triggerNow("initial");
    return api;
  }

  function destroy() {
    requestSeq += 1;
    abortActiveRequest();
    scheduler.stop();
    if (toastTimerId !== null) clearTimer(toastTimerId);
    if (copiedTimerId !== null) clearTimer(copiedTimerId);
    doc?.removeEventListener?.("visibilitychange", handleVisibilityChange);
  }

  const api = {
    init, destroy,
    refresh: () => scheduler.triggerNow("manual"),
    retry: () => scheduler.triggerNow("manual_retry"),
    setSearchQuery, setOnlyOtp, selectThread, toggleThreadListExpand, toggleReaderMessageCollapse, toggleMessageViewMode,
    backToMobileList() { state.mobilePane = "list"; renderReaderPane(); },
    setTheme(mode) { writeStoredTheme(mode); applyTheme(mode); },
    cycleTheme() { const next = cycleThemePreference(state.themePreference); writeStoredTheme(next); applyTheme(next); return next; },
    copyOtp,
    getState: () => ({
      ...state,
      query: state.searchQuery,
      otpOnly: state.onlyOtp,
      expandedThreadKeys: Array.from(state.expandedThreadKeys),
      expandedReaderMessageUids: Array.from(state.expandedReaderMessageUids),
      plainTextMessageUids: Array.from(state.plainTextMessageUids),
    }),
    getRefs: () => refs,
    getScheduler: () => scheduler,
  };
  return api;
}

export function mountPublicWebmail(options = {}) {
  const controller = createPublicWebmailController(options);
  void controller.init();
  return controller;
}

if (
  typeof document !== "undefined" &&
  typeof window !== "undefined" &&
  document.body &&
  document.body.getAttribute?.("data-webmail-manual-mount") !== "1" &&
  (document.getElementById?.("webmail-app") || document.body.hasAttribute?.("data-token"))
) {
  mountPublicWebmail();
}
