import {
  cleanTimestamp,
  isPlainObject,
  toFiniteNumber,
  toIntAtLeast,
  toNonNegInt,
  toNonNegIntOrNull,
  toNullableBool,
  toPosIntOrNull,
  toStrictBool,
} from "../../utils/coerce.js";
import { firstDefined } from "../helpers.js";

const ACRONYMS = Object.freeze({
  id: "ID",
  ids: "IDs",
  url: "URL",
  urls: "URLs",
  api: "API",
  imap: "IMAP",
  smtp: "SMTP",
  aps: "APS",
  mme: "MME",
  hme: "HME",
  otp: "OTP",
  os: "OS",
  ip: "IP",
  asn: "ASN",
  guid: "GUID",
  gsa: "GSA",
  pvk: "PVK",
  dsid: "DSID",
  http: "HTTP",
  https: "HTTPS",
  sla: "SLA",
  ttl: "TTL",
  dns: "DNS",
  csv: "CSV",
  sse: "SSE",
  uid: "UID",
  en: "EN",
  zh: "ZH",
  gb: "GB",
  mb: "MB",
  kb: "KB",
  ms: "MS",
  icloud: "ICloud",
  twofa: "TwoFA",
  fa: "FA",
});

const KEY_DERIVE_CACHE = new Map();
const CASE_CACHE = new Map();

export function toSnakeKey(key) {
  if (!key) return "";
  const hit = CASE_CACHE.get(`s:${key}`);
  if (hit !== undefined) return hit;
  const snake = key
    .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2")
    .toLowerCase();
  CASE_CACHE.set(`s:${key}`, snake);
  return snake;
}

export function toCamelKey(key) {
  if (!key) return "";
  const hit = CASE_CACHE.get(`c:${key}`);
  if (hit !== undefined) return hit;
  const snake = toSnakeKey(key);
  const parts = snake.split("_").filter(Boolean);
  const camel = parts.map((p, idx) => (idx === 0 ? p : p[0].toUpperCase() + p.slice(1))).join("");
  CASE_CACHE.set(`c:${key}`, camel);
  return camel;
}

function expandSingleKey(key) {
  const cached = KEY_DERIVE_CACHE.get(key);
  if (cached) return cached;

  const snake = toSnakeKey(key);
  const parts = snake.split("_").filter(Boolean);
  const camel = parts.map((p, idx) => (idx === 0 ? p : p[0].toUpperCase() + p.slice(1))).join("");
  const pascal = parts.map((p) => p[0].toUpperCase() + p.slice(1)).join("");
  const goPascal = parts.map((p) => ACRONYMS[p] || (p[0].toUpperCase() + p.slice(1))).join("");
  const goCamel = parts.map((p, idx) => (idx === 0 ? p : ACRONYMS[p] || (p[0].toUpperCase() + p.slice(1)))).join("");

  const out = [];
  const push = (k) => {
    if (k && !out.includes(k)) out.push(k);
  };
  push(key);
  push(snake);
  push(camel);
  push(goCamel);
  push(pascal);
  push(goPascal);

  KEY_DERIVE_CACHE.set(key, out);
  return out;
}

export function deriveLookupKeys(fieldName, aliases = []) {
  const out = [];
  const push = (k) => {
    if (k && !out.includes(k)) out.push(k);
  };
  const exactOnly = Array.isArray(aliases) && aliases[0] === "!";
  const list = exactOnly ? aliases.slice(1) : aliases;
  if (exactOnly) {
    for (const k of list) push(k);
    return out;
  }
  if (list.length > 0) {
    for (const alias of list) {
      for (const expanded of expandSingleKey(alias)) push(expanded);
    }
  }
  for (const expanded of expandSingleKey(fieldName)) push(expanded);
  return out;
}

function flattenAliases(args) {
  const out = [];
  for (const item of args) {
    if (Array.isArray(item)) {
      for (const k of item) if (typeof k === "string" && k) out.push(k);
    } else if (typeof item === "string" && item) {
      out.push(item);
    }
  }
  return out;
}

function makeField(transform, aliases = [], extra = {}) {
  const spec = {
    __isSchemaField: true,
    aliases,
    transform,
    mirror: extra.mirror || false,
    mirrorKey: extra.mirrorKey || "",
    useFallback: extra.useFallback !== false,
    dual(mirrorKey = "") {
      return makeField(transform, aliases, { ...extra, mirror: true, mirrorKey });
    },
    keys(...more) {
      return makeField(transform, flattenAliases(more), extra);
    },
    exact(...exactKeys) {
      return makeField(transform, ["!", ...flattenAliases(exactKeys)], extra);
    },
  };
  return spec;
}

/**
 * Declarative field builders for `normalizeRecord(raw, schema, options)`.
 * Every builder automatically checks `snake_case`, `camelCase`, and `PascalCase`
 * (including Go acronym casing like `AccountID` / `HTTPStatus`) plus explicit aliases.
 */
export const F = Object.freeze({
  str: (def = "", ...aliases) =>
    makeField((v) => (v === undefined || v === null ? def : String(v)), flattenAliases(aliases)),
  trim: (def = "", ...aliases) =>
    makeField((v) => {
      if (v === undefined || v === null) return def;
      return String(v).trim();
    }, flattenAliases(aliases)),
  nonEmpty: (def = "", ...aliases) =>
    makeField((v) => {
      const s = v === undefined || v === null ? "" : String(v).trim();
      return s || def;
    }, flattenAliases(aliases)),
  lower: (def = "", ...aliases) =>
    makeField((v) => {
      if (v === undefined || v === null) return def;
      const s = String(v).trim().toLowerCase();
      return s || def;
    }, flattenAliases(aliases)),
  lowerRaw: (def = "", ...aliases) =>
    makeField((v) => String(v ?? def).trim().toLowerCase(), flattenAliases(aliases)),
  upper: (def = "", ...aliases) =>
    makeField((v) => {
      if (v === undefined || v === null) return def;
      const s = String(v).trim().toUpperCase();
      return s || def;
    }, flattenAliases(aliases)),
  int: (def = 0, ...aliases) =>
    makeField((v) => toNonNegInt(v, def), flattenAliases(aliases)),
  intMin: (min = 0, def = min, ...aliases) =>
    makeField((v) => toIntAtLeast(v, min, def), flattenAliases(aliases)),
  posIntOrNull: (...aliases) =>
    makeField((v) => toPosIntOrNull(v), flattenAliases(aliases)),
  nonNegIntOrNull: (...aliases) =>
    makeField((v) => toNonNegIntOrNull(v), flattenAliases(aliases)),
  num: (def = 0, ...aliases) =>
    makeField((v) => toFiniteNumber(v, def), flattenAliases(aliases)),
  bool: (def = false, ...aliases) =>
    makeField((v) => (v === undefined || v === null ? def : Boolean(v)), flattenAliases(aliases)),
  strictBool: (def = false, ...aliases) =>
    makeField((v) => toStrictBool(v, def), flattenAliases(aliases)),
  nullableBool: (...aliases) =>
    makeField((v) => toNullableBool(v), flattenAliases(aliases)),
  exactTrue: (...aliases) =>
    makeField((v) => v === true, flattenAliases(aliases)),
  notFalse: (...aliases) =>
    makeField((v) => v !== false, flattenAliases(aliases)),
  ts: (...aliases) =>
    makeField((v) => cleanTimestamp(v), flattenAliases(aliases)),
  tsStr: (def = "", ...aliases) =>
    makeField((v) => cleanTimestamp(v) ?? def, flattenAliases(aliases)),
  isoDate: (def = null, ...aliases) =>
    makeField((v) => (v === undefined || v === null || v === "" ? def : v), flattenAliases(aliases)),
  raw: (def = null, ...aliases) =>
    makeField((v) => (v === undefined || v === null ? def : v), flattenAliases(aliases)),
  arr: (mapper = null, ...aliases) =>
    makeField((v) => {
      if (!Array.isArray(v)) return [];
      return typeof mapper === "function" ? v.map(mapper) : v;
    }, flattenAliases(aliases)),
  strArr: (...aliases) =>
    makeField(
      (v) => (Array.isArray(v) ? v.map((item) => String(item ?? "").trim()).filter(Boolean) : []),
      flattenAliases(aliases),
    ),
  obj: (mapper = null, ...aliases) =>
    makeField((v) => {
      const base = isPlainObject(v) ? v : {};
      return typeof mapper === "function" ? mapper(base) : base;
    }, flattenAliases(aliases)),
  objOrNull: (mapper = null, ...aliases) =>
    makeField((v) => {
      if (!isPlainObject(v)) return null;
      return typeof mapper === "function" ? mapper(v) : v;
    }, flattenAliases(aliases)),
  fn: (transform, ...aliases) => makeField(transform, flattenAliases(aliases)),
});

export const str = F.str;
export const trim = F.trim;
export const lower = F.lower;
export const upper = F.upper;
export const int = F.int;
export const posIntOrNull = F.posIntOrNull;
export const bool = F.bool;
export const isoDate = F.isoDate;

function lookupValue(src, fb, keys, useFallback) {
  let val = firstDefined(src, ...keys);
  if (val === undefined && useFallback && fb) {
    val = firstDefined(fb, ...keys);
  }
  return val;
}

/**
 * Normalize an API payload record against a declarative schema.
 *
 * Options:
 * - `fallback`: secondary object to check when a field is missing from `raw`.
 * - `dual`: when `true`, automatically emit both `camelCase` and `snake_case` keys.
 * - `mirror`: array of output keys to emit in both `camelCase` and `snake_case`.
 */
export function normalizeRecord(raw = {}, schema = {}, options = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const fb = isPlainObject(options?.fallback) ? options.fallback : null;
  const dualAll = Boolean(options?.dual);
  const mirrorSet = Array.isArray(options?.mirror) ? new Set(options.mirror) : null;
  const out = {};

  for (const [outKey, spec] of Object.entries(schema)) {
    let value;
    let shouldMirror = dualAll || Boolean(mirrorSet?.has(outKey));
    let customMirrorKey = "";

    if (spec && spec.__isSchemaField) {
      const keys = deriveLookupKeys(outKey, spec.aliases);
      const rawVal = lookupValue(src, fb, keys, spec.useFallback);
      value = spec.transform(rawVal, src, out, fb);
      if (spec.mirror) {
        shouldMirror = true;
        customMirrorKey = spec.mirrorKey || "";
      }
    } else if (typeof spec === "function") {
      value = spec(src, out, fb);
    } else {
      const keys = deriveLookupKeys(outKey);
      const rawVal = lookupValue(src, fb, keys, true);
      value = rawVal === undefined ? spec : rawVal;
    }

    out[outKey] = value;

    if (shouldMirror) {
      const mirrorKey =
        customMirrorKey ||
        (outKey.includes("_") ? toCamelKey(outKey) : toSnakeKey(outKey));
      if (mirrorKey && mirrorKey !== outKey && !(mirrorKey in out)) {
        out[mirrorKey] = value;
      }
    }
  }

  return out;
}
