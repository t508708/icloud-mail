import { DEFAULT_PAGE_SIZE, MAX_PAGE_SIZE } from "../utils/pagination.js";

export function firstDefined(object, ...keys) {
  for (const key of keys) {
    if (object && object[key] !== undefined) {
      return object[key];
    }
  }
  return undefined;
}

export function listFrom(data, ...keys) {
  if (Array.isArray(data)) {
    return data;
  }
  for (const key of keys) {
    if (Array.isArray(data?.[key])) {
      return data[key];
    }
  }
  return [];
}

export function integerAtLeast(value, minimum, fallback) {
  if (
    value === null ||
    value === undefined ||
    typeof value === "boolean" ||
    (typeof value === "string" && value.trim() === "")
  ) {
    return fallback;
  }
  const number = Number(value);
  return Number.isFinite(number) && number >= minimum
    ? Math.trunc(number)
    : fallback;
}

export function normalizeListPage(data, normalizer, keys = [], options = {}) {
  const rawItems = listFrom(data, ...keys);
  const pagination =
    data && !Array.isArray(data) && typeof data.pagination === "object"
      ? data.pagination || {}
      : {};
  const offset = integerAtLeast(
    firstDefined(pagination, "offset", "Offset") ??
      firstDefined(data, "offset", "Offset"),
    0,
    integerAtLeast(options.offset, 0, 0),
  );
  const limit = integerAtLeast(
    firstDefined(pagination, "limit", "Limit") ??
      firstDefined(data, "limit", "Limit"),
    1,
    integerAtLeast(options.limit, 1, rawItems.length || DEFAULT_PAGE_SIZE),
  );
  const explicitTotal = integerAtLeast(
    firstDefined(pagination, "total", "Total") ??
      firstDefined(data, "total", "Total"),
    0,
    null,
  );
  const explicitHasMore =
    firstDefined(pagination, "has_more", "hasMore", "HasMore") ??
    firstDefined(data, "has_more", "hasMore", "HasMore");
  const totalKnown = explicitTotal !== null;
  const total = totalKnown
    ? explicitTotal
    : offset + rawItems.length + (explicitHasMore ? 1 : 0);

  return {
    items: rawItems.map(normalizer),
    total,
    totalKnown,
    limit,
    offset,
    hasMore:
      explicitHasMore === undefined
        ? offset + rawItems.length < total
        : Boolean(explicitHasMore),
  };
}

export function listQuery(options = {}, extra = {}) {
  const parameters = new URLSearchParams();
  const limit = Math.min(
    MAX_PAGE_SIZE,
    integerAtLeast(options.limit, 1, DEFAULT_PAGE_SIZE),
  );
  const offset = Math.min(1_000_000, integerAtLeast(options.offset, 0, 0));
  parameters.set("limit", String(limit));
  parameters.set("offset", String(offset));
  for (const [key, rawValue] of Object.entries(extra)) {
    const value = String(rawValue ?? "").trim();
    if (value) parameters.set(key, value);
  }
  return parameters.toString();
}
