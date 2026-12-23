import { computed, ref } from "vue";
import enUSBase from "./locales/en-US.js";
import zhCNBase from "./locales/zh-CN.js";
import { accountsSectionEn, accountsSectionZh } from "./locales/sections/accounts.js";
import { opsSecuritySectionEn, opsSecuritySectionZh } from "./locales/sections/opsSecurity.js";
import { poolInboxSectionEn, poolInboxSectionZh } from "./locales/sections/poolInbox.js";

export const LOCALE_STORAGE_KEY = "icloud_ui_locale";
export const SUPPORTED_LOCALES = Object.freeze(["zh-CN", "en-US"]);

function deepMerge(target, ...sources) {
  const out = { ...target };
  for (const src of sources) {
    if (!src || typeof src !== "object") continue;
    for (const [k, v] of Object.entries(src)) {
      if (v && typeof v === "object" && !Array.isArray(v)) {
        out[k] = deepMerge(out[k] && typeof out[k] === "object" ? out[k] : {}, v);
      } else {
        out[k] = v;
      }
    }
  }
  return Object.freeze(out);
}

export function normalizeLocale(raw) {
  const v = String(raw || "").trim().toLowerCase();
  if (!v) return "";
  if (v === "en" || v.startsWith("en-")) return "en-US";
  if (v === "zh" || v.startsWith("zh-")) return "zh-CN";
  return "";
}

function detectInitialLocale() {
  if (typeof window !== "undefined") {
    try {
      const q = new URLSearchParams(window.location?.search || "").get("lang");
      const fromUrl = normalizeLocale(q);
      if (fromUrl) return fromUrl;
    } catch {
      // ignore URL parse error
    }
    try {
      const saved = normalizeLocale(window.localStorage?.getItem(LOCALE_STORAGE_KEY));
      if (saved) return saved;
    } catch {
      // ignore storage error
    }
  }
  return "zh-CN";
}

function syncDocumentLocale(active) {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  if (root) {
    root.setAttribute("lang", active);
    root.setAttribute("data-locale", active);
  }
  const reloadText = active === "en-US" ? "Reload" : "重新加载";
  for (const id of ["startup-reload", "resource-reload"]) {
    const btn = typeof document.getElementById === "function" ? document.getElementById(id) : null;
    if (btn) btn.textContent = reloadText;
  }
}

export const locale = ref(detectInitialLocale());
export const currentLocale = locale;
syncDocumentLocale(locale.value);

export const isEnglish = computed(() => locale.value === "en-US");
export const isEn = isEnglish;

export function isEnglishLocale(raw = locale.value) {
  return normalizeLocale(raw) === "en-US";
}

const bundles = Object.freeze({
  "zh-CN": deepMerge({}, zhCNBase, accountsSectionZh, poolInboxSectionZh, opsSecuritySectionZh),
  "en-US": deepMerge({}, enUSBase, accountsSectionEn, poolInboxSectionEn, opsSecuritySectionEn),
});

function interpolate(template, params) {
  const str = String(template ?? "");
  if (!params || typeof params !== "object") return str;
  return str.replace(/\{(\w+)\}/g, (_, token) =>
    params[token] !== undefined && params[token] !== null ? String(params[token]) : `{${token}}`,
  );
}

function lookupPath(dict, dottedKey) {
  if (!dict || !dottedKey) return undefined;
  const parts = String(dottedKey).split(".");
  let cur = dict;
  for (const part of parts) {
    if (cur && typeof cur === "object" && Object.prototype.hasOwnProperty.call(cur, part)) {
      cur = cur[part];
    } else {
      return undefined;
    }
  }
  return cur;
}

export function t(key, params, fallback = "") {
  const activeBundle = bundles[locale.value] || bundles["zh-CN"];
  let val = lookupPath(activeBundle, key);
  if (val === undefined) {
    val = lookupPath(bundles["zh-CN"], key);
  }
  if (val === undefined) {
    return interpolate(fallback || key, params);
  }
  return interpolate(val, params);
}

export function tt(zhText, enText, params) {
  const raw = locale.value === "en-US" ? (enText ?? zhText) : zhText;
  return interpolate(raw, params);
}

export function pickLocalized(record, field) {
  if (!record || typeof record !== "object") return "";
  if (locale.value === "en-US") {
    const enVal = record[`${field}_en`] ?? record[`${field}En`];
    if (enVal !== undefined && enVal !== null && String(enVal).trim() !== "") {
      return String(enVal);
    }
  }
  const baseVal = record[field];
  return baseVal !== undefined && baseVal !== null ? String(baseVal) : "";
}

export function getCurrentLocale() {
  return locale.value;
}

export function setLocale(nextLocale) {
  const normalized = normalizeLocale(nextLocale) || "zh-CN";
  const changed = locale.value !== normalized;
  locale.value = normalized;
  syncDocumentLocale(normalized);
  if (typeof window !== "undefined") {
    try {
      window.localStorage?.setItem(LOCALE_STORAGE_KEY, normalized);
    } catch {
      // ignore storage write failure
    }
    if (changed && typeof window.dispatchEvent === "function") {
      try {
        window.dispatchEvent(new CustomEvent("icloud:locale-change", { detail: { locale: normalized } }));
      } catch {
        // ignore event error
      }
    }
  }
  return normalized;
}

export function toggleLocale() {
  return setLocale(locale.value === "en-US" ? "zh-CN" : "en-US");
}

const defaultNumberFormats = new Map();

export function formatNumber(value, options) {
  if (value === null || value === undefined || value === "") return "0";
  const num = Number(value);
  if (!Number.isFinite(num)) return String(value);
  const tag = locale.value === "en-US" ? "en-US" : "zh-CN";
  try {
    if (options !== undefined) return new Intl.NumberFormat(tag, options).format(num);
    if (!defaultNumberFormats.has(tag)) defaultNumberFormats.set(tag, new Intl.NumberFormat(tag));
    return defaultNumberFormats.get(tag).format(num);
  } catch {
    return String(num);
  }
}

export function useI18n() {
  return {
    locale,
    isEnglish,
    isEn,
    isEnglishLocale,
    t,
    tt,
    pickLocalized,
    formatNumber,
    setLocale,
    toggleLocale,
  };
}
