import { locale, t } from "../i18n/index.js";

const numberFormats = new Map();
const englishTimeFormats = new Map();

export function validDate(value) {
  if (!value) {
    return null;
  }
  if (typeof value === "string") {
    const trimmed = value.trim();
    const yearMatch = trimmed.match(/^(\d{4})[-/]/);
    if (!trimmed || (yearMatch && Number(yearMatch[1]) <= 1970)) {
      return null;
    }
  }
  const date = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(date.getTime()) || date.getUTCFullYear() <= 1970) {
    return null;
  }
  return date;
}

function pad(value) {
  return String(value).padStart(2, "0");
}

export function formatTime(value, { seconds = false, localeOverride = "" } = {}) {
  const date = validDate(value);
  if (!date) {
    return "-";
  }
  const activeLocale = localeOverride || locale.value;
  if (activeLocale === "en-US") {
    try {
      const precision = Boolean(seconds);
      if (!englishTimeFormats.has(precision)) {
        englishTimeFormats.set(precision, new Intl.DateTimeFormat("en-US", {
          year: "numeric",
          month: "short",
          day: "2-digit",
          hour: "2-digit",
          minute: "2-digit",
          ...(seconds ? { second: "2-digit" } : {}),
          hour12: false,
        }));
      }
      return englishTimeFormats.get(precision).format(date);
    } catch {
      // fallback below
    }
  }
  const base = `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(
    date.getDate(),
  )} ${pad(date.getHours())}:${pad(date.getMinutes())}`;
  return seconds ? `${base}:${pad(date.getSeconds())}` : base;
}

export function formatNumber(value, options) {
  const num = Number(value);
  if (!Number.isFinite(num)) return "-";
  try {
    const lang = locale.value || "zh-CN";
    if (options !== undefined) return new Intl.NumberFormat(lang, options).format(num);
    if (!numberFormats.has(lang)) numberFormats.set(lang, new Intl.NumberFormat(lang));
    return numberFormats.get(lang).format(num);
  } catch {
    return String(num);
  }
}

export function formatRelativeTime(value, nowMs = Date.now()) {
  const date = validDate(value);
  if (!date) return "-";
  const diffSec = Math.max(0, Math.floor((nowMs - date.getTime()) / 1000));
  if (diffSec < 60) return t("common.justNow");
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return t("common.minutesAgo", { n: formatNumber(mins) });
  const hours = Math.floor(mins / 60);
  if (hours < 24) return t("common.hoursAgo", { n: formatNumber(hours) });
  const days = Math.floor(hours / 24);
  return t("common.daysAgo", { n: formatNumber(days) });
}

export function compactRunes(value, limit = 80) {
  const normalized = String(value || "")
    .trim()
    .replace(/\s+/g, " ");
  const runes = Array.from(normalized);
  return runes.length <= limit
    ? normalized
    : `${runes.slice(0, limit - 1).join("")}…`;
}

export function utf8Length(value) {
  return new TextEncoder().encode(String(value || "")).length;
}
