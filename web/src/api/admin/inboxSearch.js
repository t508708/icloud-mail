import { apiRequest } from "../client.js";
import { listFrom } from "../helpers.js";
import { normalizeHasAttachmentParam } from "../modules/receivers.js";
import { decodeAppleHmeSender, resolveDisplaySenderEmail } from "../../utils/inbox.js";

const CTRL_RE = /[\u0000-\u001F\u007F]+/g;
const cleanKeyword = (raw) => String(raw ?? "").replace(CTRL_RE, " ").trim();
const safeInt = (val, min, fallback) =>
  Number.isFinite(Number(val)) && Number(val) >= min ? Math.trunc(Number(val)) : fallback;

export function normalizeAccountIdsParam(accountIds = []) {
  const rawList = Array.isArray(accountIds) ? accountIds : typeof accountIds === "string" ? accountIds.split(",") : [];
  const seen = new Set(), result = [];
  for (const item of rawList) {
    const num = Math.trunc(Number(item));
    if (Number.isFinite(num) && num >= 1 && !seen.has(num)) { seen.add(num); result.push(num); }
  }
  return result;
}

export function normalizeInboxSortField(sort, fallback = "received_at") {
  const clean = String(sort ?? "").trim().toLowerCase();
  if (clean === "size" || clean === "content_bytes" || clean === "size_bytes") return "size_bytes";
  if (clean === "subject" || clean === "received_at") return clean;
  return fallback;
}

export function normalizeUnattributedSortField(sort, fallback = "received_at") {
  const clean = String(sort ?? "").trim().toLowerCase();
  return clean === "received_at" || clean === "id" || clean === "status" ? clean : fallback;
}

export function normalizeInboxSortOrder(order, fallback = "desc") {
  const clean = String(order ?? "").trim().toLowerCase();
  return clean === "asc" || clean === "desc" ? clean : fallback;
}

const cleanFrom = (raw) =>
  Array.isArray(raw)
    ? raw.map((e) => (typeof e === "string" ? decodeAppleHmeSender(e) : e && typeof e === "object" ? { ...e, display_email: resolveDisplaySenderEmail(e.email ?? e.address ?? "", e.display_email ?? e.displayEmail ?? "") } : e))
    : typeof raw === "string" ? decodeAppleHmeSender(raw) : raw;

export function normalizeInboxSearchMessage(item) {
  if (!item || typeof item !== "object") return item;
  const sizeBytes = Number(item.size_bytes ?? item.content_bytes ?? item.size ?? 0) || 0;
  return {
    ...item,
    from: cleanFrom(item.from ?? item.from_addr ?? ""),
    from_addr: typeof item.from_addr === "string" ? decodeAppleHmeSender(item.from_addr) : item.from_addr,
    otp: item.otp || item.extracted_code || "",
    size_bytes: sizeBytes,
    content_bytes: Number(item.content_bytes ?? sizeBytes) || 0,
    account_email: item.account_email || item.account_apple_id || "",
    alias_label: item.alias_label || item.alias_remark || "",
  };
}

export function buildInboxMessagesSearchQuery({
  accountIds = [], aliasId = null, q = "", hasAttachment = null,
  sort = "received_at", order = "desc", limit = 20, offset = 0,
} = {}) {
  const params = new URLSearchParams();
  const ids = normalizeAccountIdsParam(accountIds);
  if (ids.length > 0) params.set("account_ids", ids.join(","));
  const parsedAlias = Math.trunc(Number(aliasId));
  if (aliasId !== null && aliasId !== "" && Number.isFinite(parsedAlias) && parsedAlias >= 1) params.set("alias_id", String(parsedAlias));
  const cleanQ = cleanKeyword(q);
  if (cleanQ) params.set("q", cleanQ);
  const att = normalizeHasAttachmentParam(hasAttachment);
  if (att) params.set("has_attachment", att);
  params.set("sort", normalizeInboxSortField(sort, "received_at"));
  params.set("order", normalizeInboxSortOrder(order, "desc"));
  params.set("limit", String(safeInt(limit, 1, 20)));
  params.set("offset", String(safeInt(offset, 0, 0)));
  return params.toString();
}

export async function searchAdminInboxMessages(options = {}) {
  const data = await apiRequest(`/inbox/messages?${buildInboxMessagesSearchQuery(options)}`, { method: "GET", signal: options.signal });
  const res = data?.data || data || {};
  const rawList = Array.isArray(res?.items) ? res.items : Array.isArray(res?.messages) ? res.messages : Array.isArray(res) ? res : [];
  const list = rawList.map(normalizeInboxSearchMessage);
  const total = Number(res?.total ?? res?.total_count ?? res?.total_archived ?? list.length) || 0;
  return { ...res, items: list, messages: list, total, total_archived: Number(res?.total_archived ?? total) || 0 };
}

export function buildInboxSuggestQuery({ q = "", accountIds = [], limit = 12 } = {}) {
  const params = new URLSearchParams({ q: cleanKeyword(q), limit: String(safeInt(limit, 1, 12)) });
  const ids = normalizeAccountIdsParam(accountIds);
  if (ids.length > 0) params.set("account_ids", ids.join(","));
  return params.toString();
}

export async function suggestAdminInboxAliases(options = {}) {
  const data = await apiRequest(`/inbox/suggest?${buildInboxSuggestQuery(options)}`, { method: "GET", signal: options.signal });
  const res = data?.data || data || {};
  return { ...res, items: Array.isArray(res?.items) ? res.items : Array.isArray(res) ? res : [] };
}

export function buildAliasMessagesSortedQuery({
  q = "", hasAttachment = null, sort = "received_at", order = "desc", limit = 10, tag = "", remoteImages = false,
} = {}) {
  const params = new URLSearchParams({ limit: String(safeInt(limit, 1, 10)), remote_images: remoteImages ? "1" : "0" });
  const cleanTag = String(tag ?? "").trim().replace(/^\++/, "");
  if (cleanTag) params.set("tag", cleanTag);
  const cleanQ = cleanKeyword(q);
  if (cleanQ) params.set("q", cleanQ);
  const att = normalizeHasAttachmentParam(hasAttachment);
  if (att) params.set("has_attachment", att);
  params.set("sort", normalizeInboxSortField(sort, "received_at"));
  params.set("order", normalizeInboxSortOrder(order, "desc"));
  return params.toString();
}

export function listAliasMessagesSorted(aliasId, options = {}) {
  return apiRequest(`/aliases/${encodeURIComponent(aliasId)}/messages?${buildAliasMessagesSortedQuery(options)}`, { method: "GET", signal: options.signal });
}

export function sortInboxMessagesClient(messages = [], { sort = "received_at", order = "desc" } = {}) {
  const list = Array.isArray(messages) ? [...messages] : [];
  const rawField = String(sort ?? "").trim().toLowerCase() || "received_at";
  const dir = normalizeInboxSortOrder(order, "desc") === "asc" ? 1 : -1;
  return list.sort((a, b) => {
    const diff = rawField === "size_bytes" || rawField === "content_bytes" || rawField === "size"
      ? (Number(a?.size_bytes ?? a?.content_bytes ?? a?.size) || 0) - (Number(b?.size_bytes ?? b?.content_bytes ?? b?.size) || 0)
      : rawField === "subject"
        ? String(a?.subject ?? "").localeCompare(String(b?.subject ?? ""))
        : rawField === "id"
          ? (Number(a?.id) || 0) - (Number(b?.id) || 0)
          : rawField === "status"
            ? String(a?.status ?? "").localeCompare(String(b?.status ?? ""))
            : (Date.parse(a?.received_at ?? "") || Number(a?.received_at) || 0) - (Date.parse(b?.received_at ?? "") || Number(b?.received_at) || 0);
    return diff !== 0 ? diff * dir : ((Number(a?.id) || 0) - (Number(b?.id) || 0)) * dir;
  });
}

export async function listUnattributedMessagesSorted({ status = "pending", sort = "received_at", order = "desc", limit = 100, signal } = {}) {
  const safeSort = normalizeUnattributedSortField(sort, "received_at");
  const safeOrder = normalizeInboxSortOrder(order, "desc");
  const qs = new URLSearchParams({ status: String(status || "pending"), limit: String(safeInt(limit, 1, 100)), sort: safeSort, order: safeOrder });
  const data = await apiRequest(`/inbox/unattributed?${qs.toString()}`, { method: "GET", signal });
  const res = data?.data || data || {};
  const rawItems = Array.isArray(res) ? res : listFrom(res, "items", "messages");
  return sortInboxMessagesClient(rawItems.map(normalizeInboxSearchMessage), { sort: safeSort, order: safeOrder });
}
