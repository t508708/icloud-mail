import { computed, ref } from "vue";
import enUSBase from "./locales/en-US.js";
import zhCNBase from "./locales/zh-CN.js";
import { accountsSectionEn, accountsSectionZh } from "./locales/sections/accounts.js";
import { opsSecuritySectionEn, opsSecuritySectionZh } from "./locales/sections/opsSecurity.js";
import { poolInboxSectionEn, poolInboxSectionZh } from "./locales/sections/poolInbox.js";

export const LOCALE_STORAGE_KEY = "icloud_ui_locale";
export const SUPPORTED_LOCALES = Object.freeze(["zh-CN", "en-US"]);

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

const localeSources = Object.freeze({
  "zh-CN": Object.freeze([zhCNBase, accountsSectionZh, poolInboxSectionZh, opsSecuritySectionZh]),
  "en-US": Object.freeze([enUSBase, accountsSectionEn, poolInboxSectionEn, opsSecuritySectionEn]),
});

const flatBundles = new Map();

function flattenIntoMap(target, obj, prefix = "") {
  if (!obj || typeof obj !== "object") return;
  for (const [k, v] of Object.entries(obj)) {
    const fullKey = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === "object" && !Array.isArray(v)) {
      flattenIntoMap(target, v, fullKey);
    } else {
      target.set(fullKey, v);
    }
  }
}

function getFlatBundle(lang) {
  const key = Object.prototype.hasOwnProperty.call(localeSources, lang) ? lang : "zh-CN";
  let cached = flatBundles.get(key);
  if (!cached) {
    cached = new Map();
    for (const src of localeSources[key]) {
      flattenIntoMap(cached, src);
    }
    flatBundles.set(key, cached);
  }
  return cached;
}

function interpolate(template, params) {
  const str = String(template ?? "");
  if (!params || typeof params !== "object") return str;
  return str.replace(/\{(\w+)\}/g, (_, token) =>
    params[token] !== undefined && params[token] !== null ? String(params[token]) : `{${token}}`,
  );
}

export function t(key, params, fallback = "") {
  const k = String(key ?? "");
  if (!k) return interpolate(fallback || k, params);
  const activeLang = Object.prototype.hasOwnProperty.call(localeSources, locale.value) ? locale.value : "zh-CN";
  let val = getFlatBundle(activeLang).get(k);
  if (val === undefined && activeLang !== "zh-CN") {
    val = getFlatBundle("zh-CN").get(k);
  }
  if (val === undefined) {
    return interpolate(fallback || k, params);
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
