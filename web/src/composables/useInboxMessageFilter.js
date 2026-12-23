import { computed, getCurrentInstance, onBeforeUnmount, ref, watch } from "vue";
import { tt } from "../i18n/index.js";

export const VALID_ATTACHMENT_FILTERS = Object.freeze(["all", "with", "without"]);

const CTRL_CHARS_RE = /[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F]/g;
const STRIP_CONTAINER_TAG_RE = /<(?:script|style|head|noscript|iframe|object|embed|svg|math)\b[^>]*>[\s\S]*?<\/(?:script|style|head|noscript|iframe|object|embed|svg|math)>/gi;
const BLOCK_BREAK_TAG_RE = /<\/?(?:p|div|br|tr|li|ul|ol|h[1-6]|blockquote|pre|section|article|header|footer|hr)\b[^>]*>/gi;
const ANY_HTML_TAG_RE = /<[^>]+>/g;
const TOKEN_SPLIT_RE = /[\s\u3000]+/;

export function normalizeInboxKeyword(rawKeyword) {
  return String(rawKeyword ?? "").replace(CTRL_CHARS_RE, " ").trim();
}

export function tokenizeInboxKeyword(rawKeyword) {
  const clean = normalizeInboxKeyword(rawKeyword).toLowerCase();
  if (!clean) return [];
  return clean.split(TOKEN_SPLIT_RE).filter(Boolean);
}

export function normalizeAttachmentFilterMode(rawMode) {
  if (rawMode === true) return "with";
  if (rawMode === false) return "without";
  const clean = String(rawMode ?? "").trim().toLowerCase();
  if (clean === "with" || clean === "true" || clean === "1") return "with";
  if (clean === "without" || clean === "false" || clean === "0") return "without";
  return "all";
}

export function toHasAttachmentQueryValue(rawMode) {
  const mode = normalizeAttachmentFilterMode(rawMode);
  if (mode === "with") return "true";
  if (mode === "without") return "false";
  return "";
}

export function toRemoteInboxFilterParams({ keyword = "", attachmentFilter = "all" } = {}) {
  return {
    q: normalizeInboxKeyword(keyword),
    hasAttachment: toHasAttachmentQueryValue(attachmentFilter),
  };
}

export function messageHasAttachment(msg) {
  if (!msg || typeof msg !== "object") return false;
  if (msg.has_attachments === true || msg.hasAttachments === true || msg.has_attachment === true) {
    return true;
  }
  if (Array.isArray(msg.attachments) && msg.attachments.length > 0) return true;
  if (Array.isArray(msg.attachments_meta) && msg.attachments_meta.length > 0) return true;
  if (Array.isArray(msg.attachmentsMeta) && msg.attachmentsMeta.length > 0) return true;
  const count = Number(msg.attachment_count ?? msg.attachmentCount);
  if (Number.isFinite(count) && count > 0) return true;
  return false;
}

function formatPartySearchText(party) {
  if (!party) return "";
  const list = Array.isArray(party) ? party : [party];
  const segments = [];
  for (const item of list) {
    if (!item) continue;
    if (typeof item === "string") {
      const clean = item.trim();
      if (clean) segments.push(clean);
      continue;
    }
    if (typeof item === "object") {
      const name = String(item.name ?? "").trim();
      const email = String(item.email ?? item.address ?? "").trim();
      if (name) segments.push(name);
      if (email) {
        segments.push(email);
        const atIdx = email.lastIndexOf("@");
        if (atIdx >= 0 && atIdx + 1 < email.length) {
          segments.push(email.slice(atIdx + 1));
        }
      }
    }
  }
  return segments.join(" ");
}

function stripHtmlToPlainText(htmlInput) {
  const raw = String(htmlInput ?? "");
  if (!raw.trim()) return "";
  return raw
    .replace(STRIP_CONTAINER_TAG_RE, " ")
    .replace(BLOCK_BREAK_TAG_RE, "\n")
    .replace(ANY_HTML_TAG_RE, " ")
    .replace(CTRL_CHARS_RE, " ");
}

function buildMessageSearchHaystack(msg) {
  if (!msg || typeof msg !== "object") return "";
  const subject = String(msg.subject ?? "").trim() || tt("(无主题)", "(No subject)");
  const fromText = formatPartySearchText(msg.from ?? msg.sender);
  const toText = formatPartySearchText(msg.to ?? msg.recipients);
  const ccText = formatPartySearchText(msg.cc);
  const snippet = String(msg.snippet ?? "");
  const textBody = String(msg.text_body ?? msg.textBody ?? "");
  const safeHtml = !textBody ? stripHtmlToPlainText(msg.safe_html ?? msg.safeHtml ?? "") : "";
  const extractedCode = [
    msg.extracted_code,
    msg.extractedCode,
    msg.otp,
    msg.code,
    msg.otp_code,
    msg.otp_highlight?.code,
    msg.otpHighlight?.code,
  ]
    .filter((v) => v !== null && v !== undefined && String(v).trim() !== "")
    .join(" ");
  const plusTags = Array.isArray(msg.plus_tags ?? msg.plusTags)
    ? (msg.plus_tags ?? msg.plusTags)
        .map((tag) => {
          const clean = String(tag ?? "").trim();
          if (!clean) return "";
          return clean.startsWith("+") ? clean : `${clean} +${clean}`;
        })
        .join(" ")
    : "";
  const attachmentNames = [
    ...(Array.isArray(msg.attachments) ? msg.attachments : []),
    ...(Array.isArray(msg.attachments_meta) ? msg.attachments_meta : []),
    ...(Array.isArray(msg.attachmentsMeta) ? msg.attachmentsMeta : []),
  ]
    .map((att) => (att && typeof att === "object" ? `${att.filename ?? ""} ${att.name ?? ""} ${att.file_name ?? ""}` : ""))
    .join(" ");

  return [
    subject,
    fromText,
    toText,
    ccText,
    snippet,
    textBody,
    safeHtml,
    extractedCode,
    plusTags,
    attachmentNames,
  ]
    .join("\n")
    .toLowerCase();
}

export function filterInboxMessagesLocal(
  messages = [],
  { keyword = "", attachmentFilter = "all" } = {},
) {
  const list = Array.isArray(messages) ? messages : [];
  const tokens = tokenizeInboxKeyword(keyword);
  const attMode = normalizeAttachmentFilterMode(attachmentFilter);

  if (tokens.length === 0 && attMode === "all") {
    return list;
  }

  return list.filter((msg) => {
    if (attMode === "with" && !messageHasAttachment(msg)) return false;
    if (attMode === "without" && messageHasAttachment(msg)) return false;
    if (tokens.length === 0) return true;
    const haystack = buildMessageSearchHaystack(msg);
    return tokens.every((token) => haystack.includes(token));
  });
}

export function buildInboxFilterSignature({ keyword = "", attachmentFilter = "all" } = {}) {
  const params = toRemoteInboxFilterParams({ keyword, attachmentFilter });
  return `${params.q}|${params.hasAttachment}`;
}

export function useInboxMessageFilter(
  messagesRef,
  {
    totalArchivedRef = null,
    debounceMs = 280,
    setTimer = (fn, ms) => setTimeout(fn, ms),
    clearTimer = (id) => clearTimeout(id),
    onRemoteChange = null,
  } = {},
) {
  const keyword = ref("");
  const attachmentFilter = ref("all");
  const baselineLoadedCount = ref(0);
  let debounceTimerId = null;
  let lastDispatchedSignature = buildInboxFilterSignature({ keyword: "", attachmentFilter: "all" });

  function cancelPendingDebounce() {
    if (debounceTimerId !== null) {
      clearTimer(debounceTimerId);
      debounceTimerId = null;
    }
  }

  const hasActiveFilter = computed(
    () =>
      Boolean(normalizeInboxKeyword(keyword.value)) ||
      normalizeAttachmentFilterMode(attachmentFilter.value) !== "all",
  );

  const remoteParams = computed(() =>
    toRemoteInboxFilterParams({
      keyword: keyword.value,
      attachmentFilter: attachmentFilter.value,
    }),
  );

  const filteredMessages = computed(() =>
    filterInboxMessagesLocal(messagesRef?.value, {
      keyword: keyword.value,
      attachmentFilter: attachmentFilter.value,
    }),
  );

  watch(
    () => [Array.isArray(messagesRef?.value) ? messagesRef.value.length : 0, hasActiveFilter.value],
    ([loadedLen, filtering]) => {
      if (!filtering) {
        baselineLoadedCount.value = loadedLen;
      } else if (loadedLen > baselineLoadedCount.value) {
        baselineLoadedCount.value = loadedLen;
      }
    },
    { immediate: true },
  );

  const shownCount = computed(() => filteredMessages.value.length);

  const totalCount = computed(() => {
    const loadedLen = Array.isArray(messagesRef?.value) ? messagesRef.value.length : 0;
    if (!hasActiveFilter.value) {
      return loadedLen;
    }
    const base = Math.max(baselineLoadedCount.value, loadedLen);
    if (base > 0) {
      return Math.max(base, shownCount.value);
    }
    const archived = Number(totalArchivedRef?.value) || 0;
    return archived > 0 ? Math.max(archived, shownCount.value) : shownCount.value;
  });

  function dispatchRemoteIfChanged(reason = "change", { force = false } = {}) {
    const sig = buildInboxFilterSignature({
      keyword: keyword.value,
      attachmentFilter: attachmentFilter.value,
    });
    if (!force && sig === lastDispatchedSignature) {
      return false;
    }
    lastDispatchedSignature = sig;
    if (typeof onRemoteChange === "function") {
      onRemoteChange(remoteParams.value, { reason, signature: sig });
    }
    return true;
  }

  function setKeyword(nextValue) {
    keyword.value = String(nextValue ?? "");
    cancelPendingDebounce();
    debounceTimerId = setTimer(() => {
      debounceTimerId = null;
      dispatchRemoteIfChanged("debounce");
    }, Math.max(0, Math.trunc(Number(debounceMs) || 0)));
  }

  function submitSearchNow() {
    cancelPendingDebounce();
    return dispatchRemoteIfChanged("enter", { force: true });
  }

  function setAttachmentFilter(nextMode) {
    const normalized = normalizeAttachmentFilterMode(nextMode);
    const changed = attachmentFilter.value !== normalized;
    attachmentFilter.value = normalized;
    cancelPendingDebounce();
    if (changed) {
      dispatchRemoteIfChanged("attachment", { force: true });
    }
  }

  function clearFilters({ triggerRemote = true } = {}) {
    const hadActive = hasActiveFilter.value;
    const hadRemote = lastDispatchedSignature !== "|";
    cancelPendingDebounce();
    keyword.value = "";
    attachmentFilter.value = "all";
    if (!triggerRemote) {
      lastDispatchedSignature = "|";
      baselineLoadedCount.value = Array.isArray(messagesRef?.value) ? messagesRef.value.length : 0;
      return false;
    }
    if (hadRemote || hadActive) {
      lastDispatchedSignature = "|";
      if (typeof onRemoteChange === "function") {
        onRemoteChange({ q: "", hasAttachment: "" }, { reason: "clear", signature: "|" });
      }
      return true;
    }
    return false;
  }

  function resetForNewMailbox() {
    clearFilters({ triggerRemote: false });
  }

  function dispose() {
    cancelPendingDebounce();
  }

  if (getCurrentInstance()) {
    onBeforeUnmount(dispose);
  }

  return {
    keyword,
    attachmentFilter,
    filteredMessages,
    shownCount,
    totalCount,
    hasActiveFilter,
    remoteParams,
    setKeyword,
    submitSearchNow,
    setAttachmentFilter,
    clearFilters,
    resetForNewMailbox,
    dispose,
  };
}
