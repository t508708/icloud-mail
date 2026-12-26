import { isEnglish, tt } from "../i18n/index.js";

export function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

export function unwrapApiData(raw) {
  if (isPlainObject(raw) && isPlainObject(raw.data)) return raw.data;
  return isPlainObject(raw) ? raw : {};
}

export function toNonNegInt(value, fallback = 0) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : fallback;
}

export function toNonNegIntOrNull(value) {
  if (value === undefined || value === null || value === "") return null;
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : null;
}

export function toPosIntOrNull(value) {
  if (value === undefined || value === null || value === "") return null;
  const num = Number(value);
  return Number.isFinite(num) && num > 0 ? Math.trunc(num) : null;
}

export function toIntAtLeast(value, min = 0, fallback = min) {
  const num = Number(value);
  if (!Number.isFinite(num)) return fallback;
  const int = Math.trunc(num);
  return int >= min ? int : fallback;
}

export function toFiniteNumber(value, fallback = 0) {
  if (value === undefined || value === null || value === "") return fallback;
  const num = Number(value);
  return Number.isFinite(num) ? num : fallback;
}

export function toNullableBool(value) {
  if (typeof value === "boolean") return value;
  if (typeof value === "number") return value !== 0;
  if (typeof value === "string") {
    const token = value.trim().toLowerCase();
    if (token === "true" || token === "1" || token === "yes" || token === "on") return true;
    if (token === "false" || token === "0" || token === "no" || token === "off" || token === "") return false;
  }
  return null;
}

export function toStrictBool(value, fallback = false) {
  const parsed = toNullableBool(value);
  return parsed === null ? fallback : parsed;
}

export function toTrimmedStr(value, fallback = "") {
  if (value === undefined || value === null) return fallback;
  return String(value).trim();
}

export function cleanTimestamp(value) {
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  return !trimmed || trimmed.startsWith("0001-01-01") ? null : trimmed;
}

export function localizePair(pair, fallback = "") {
  if (Array.isArray(pair)) {
    const zh = pair[0] ?? "";
    const en = pair[1] ?? zh;
    return isEnglish.value ? en : zh;
  }
  return pair ?? fallback;
}

/**
 * Create a frozen locale-aware dictionary from compact `[zh, en]` tuple entries.
 * Preserves normal property access, enumeration, and live language switching.
 */
export function createLocalizedMap(entries = {}, aliases = {}) {
  const pairs = Array.isArray(entries) ? entries : Object.entries(entries);
  const store = new Map();
  const target = {};

  for (const entry of pairs) {
    if (!entry) continue;
    const key = Array.isArray(entries) ? entry[0] : entry[0];
    const value = Array.isArray(entries) ? [entry[1], entry[2] ?? entry[1]] : entry[1];
    store.set(key, value);
    Object.defineProperty(target, key, {
      enumerable: true,
      configurable: false,
      get() {
        return localizePair(value);
      },
    });
  }

  for (const [aliasKey, refOrPair] of Object.entries(aliases || {})) {
    if (Object.prototype.hasOwnProperty.call(target, aliasKey)) continue;
    const resolved = typeof refOrPair === "string" && store.has(refOrPair) ? store.get(refOrPair) : refOrPair;
    Object.defineProperty(target, aliasKey, {
      enumerable: true,
      configurable: false,
      get() {
        return localizePair(resolved);
      },
    });
  }

  return Object.freeze(target);
}

/**
 * Create a locale-aware lookup function backed by `[zh, en]` tuples and optional aliases.
 */
export function createLocalizedLookup(entries = {}, aliases = {}, { normalize = (k) => String(k ?? "").trim() } = {}) {
  const table = new Map();
  const pairs = Array.isArray(entries) ? entries : Object.entries(entries);
  for (const entry of pairs) {
    if (!entry) continue;
    const key = normalize(entry[0]);
    const pair = Array.isArray(entries) ? [entry[1], entry[2] ?? entry[1]] : entry[1];
    table.set(key, pair);
  }
  for (const [aliasKey, refOrPair] of Object.entries(aliases || {})) {
    const normAlias = normalize(aliasKey);
    if (typeof refOrPair === "string") {
      const target = table.get(normalize(refOrPair));
      if (target !== undefined) table.set(normAlias, target);
    } else {
      table.set(normAlias, refOrPair);
    }
  }
  return function lookup(key, fallback = "") {
    const norm = normalize(key);
    const hit = table.get(norm);
    if (hit !== undefined) return localizePair(hit);
    return Array.isArray(fallback) ? tt(fallback[0], fallback[1]) : fallback;
  };
}

/**
 * Create a frozen locale-aware array of `[zh, en]` tuples.
 */
export function createLocalizedArray(entries = []) {
  const arr = new Array(entries.length);
  entries.forEach((pair, index) => {
    Object.defineProperty(arr, index, {
      enumerable: true,
      configurable: false,
      get() {
        return localizePair(pair);
      },
    });
  });
  return Object.freeze(arr);
}
