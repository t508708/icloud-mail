export const INBOX_GLOBAL_DEFAULT_LIMIT = 20;
export const INBOX_GLOBAL_MAX_LIMIT = 50;
export const INBOX_GLOBAL_PAGE_SIZES = Object.freeze([20, 50]);

export function normalizeInboxGlobalPageSize(rawSize, fallback = INBOX_GLOBAL_DEFAULT_LIMIT) {
  const parsed = Math.trunc(Number(rawSize));
  if (!Number.isFinite(parsed) || parsed < 1) {
    return fallback;
  }
  return Math.min(INBOX_GLOBAL_MAX_LIMIT, parsed);
}

export function resolveInboxTotalPages(totalArchived, pageSize = INBOX_GLOBAL_DEFAULT_LIMIT) {
  const safeLimit = normalizeInboxGlobalPageSize(pageSize);
  const safeTotal = Math.max(0, Math.trunc(Number(totalArchived) || 0));
  return Math.max(1, Math.ceil(safeTotal / safeLimit));
}

export function resolveInboxPageFromOffset(offset, pageSize = INBOX_GLOBAL_DEFAULT_LIMIT) {
  const safeLimit = normalizeInboxGlobalPageSize(pageSize);
  const safeOffset = Math.max(0, Math.trunc(Number(offset) || 0));
  return Math.floor(safeOffset / safeLimit) + 1;
}

export function extractInboxTargetPage(pageOrPayload, fallbackPage = 1) {
  const raw =
    pageOrPayload && typeof pageOrPayload === "object"
      ? (pageOrPayload.page ?? pageOrPayload.currentPage ?? pageOrPayload.value)
      : pageOrPayload;
  const parsed = Math.trunc(Number(raw));
  return Number.isFinite(parsed) && parsed >= 1 ? parsed : Math.max(1, Math.trunc(Number(fallbackPage) || 1));
}

export function resolveInboxOffsetForPage(
  pageOrPayload,
  { pageSize = INBOX_GLOBAL_DEFAULT_LIMIT, totalArchived = 0 } = {},
) {
  const safeLimit = normalizeInboxGlobalPageSize(pageSize);
  const targetPage = extractInboxTargetPage(pageOrPayload, 1);
  const safeTotal = Math.max(0, Math.trunc(Number(totalArchived) || 0));
  const clampedPage =
    safeTotal > 0 ? Math.min(targetPage, resolveInboxTotalPages(safeTotal, safeLimit)) : targetPage;
  return (clampedPage - 1) * safeLimit;
}

export function resolveClampedOverflowOffset(offset, totalArchived, pageSize = INBOX_GLOBAL_DEFAULT_LIMIT) {
  const safeTotal = Math.max(0, Math.trunc(Number(totalArchived) || 0));
  const safeOffset = Math.max(0, Math.trunc(Number(offset) || 0));
  if (safeTotal <= 0 || safeOffset < safeTotal) {
    return safeOffset;
  }
  const safeLimit = normalizeInboxGlobalPageSize(pageSize);
  const lastPage = resolveInboxTotalPages(safeTotal, safeLimit);
  return Math.max(0, (lastPage - 1) * safeLimit);
}

export function resolveGlobalMessageRowKey(msg, index = 0) {
  if (!msg || typeof msg !== "object") {
    return `inbox-row-${index}`;
  }
  const baseId = msg.id ?? msg.message_id ?? msg.mailbox_uid ?? "msg";
  const aliasPart =
    msg.alias_id ?? msg.aliasId ?? msg.alias_address ?? msg.aliasAddress ?? index;
  return `${baseId}-${aliasPart}`;
}

export function ensureDistinctViewerMessageKeys(messages = []) {
  if (!Array.isArray(messages) || messages.length <= 1) {
    return Array.isArray(messages) ? messages : [];
  }
  const keyCounts = new Map();
  for (const msg of messages) {
    if (!msg || typeof msg !== "object") continue;
    const rawKey = String(msg.id ?? msg.mailbox_uid ?? msg.message_id ?? "");
    if (rawKey) keyCounts.set(rawKey, (keyCounts.get(rawKey) || 0) + 1);
  }
  let hasDuplicates = false;
  for (const count of keyCounts.values()) {
    if (count > 1) {
      hasDuplicates = true;
      break;
    }
  }
  if (!hasDuplicates) return messages;

  const usedKeys = new Set();
  return messages.map((msg, idx) => {
    if (!msg || typeof msg !== "object") return msg;
    const rawKey = String(msg.id ?? msg.mailbox_uid ?? msg.message_id ?? "");
    if (!rawKey || (keyCounts.get(rawKey) || 0) <= 1) {
      if (rawKey) usedKeys.add(rawKey);
      return msg;
    }
    const aliasDisambiguator =
      msg.alias_id ?? msg.aliasId ?? msg.alias_address ?? msg.aliasAddress ?? idx;
    let distinctKey = `${rawKey}:${aliasDisambiguator}`;
    if (usedKeys.has(distinctKey)) {
      distinctKey = `${distinctKey}:${idx}`;
    }
    usedKeys.add(distinctKey);
    const numericId = Number(msg.archive_id ?? msg.message_id ?? msg.id ?? 0);
    return {
      ...msg,
      archive_id: Number.isInteger(numericId) && numericId > 0 ? numericId : undefined,
      message_id: Number.isInteger(numericId) && numericId > 0 ? numericId : msg.message_id,
      id: distinctKey,
    };
  });
}

export function areAccountIdListsEqual(left = [], right = []) {
  const a = Array.isArray(left) ? left : [];
  const b = Array.isArray(right) ? right : [];
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (Number(a[i]) !== Number(b[i])) return false;
  }
  return true;
}

export function scrollInboxContainersToTop(rootEl = null, panelRef = null) {
  if (panelRef && typeof panelRef.scrollToTop === "function") {
    panelRef.scrollToTop();
  }
  const scope =
    rootEl && typeof rootEl.querySelectorAll === "function"
      ? rootEl
      : typeof document !== "undefined"
        ? document
        : null;
  if (!scope || typeof scope.querySelectorAll !== "function") return;
  const scrollableNodes = scope.querySelectorAll(
    ".inbox-global-list, .inbox-message-list, .inbox-detail-pane",
  );
  for (const node of scrollableNodes) {
    if (node && typeof node.scrollTop === "number") {
      node.scrollTop = 0;
    }
  }
  if (rootEl && typeof rootEl.scrollIntoView === "function") {
    rootEl.scrollIntoView({ block: "start", behavior: "auto" });
  }
}
