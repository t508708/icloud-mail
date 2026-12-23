import { tt } from "../i18n/index.js";

export const DEFAULT_PAGE_SIZE = 20;
export const MAX_PAGE_SIZE = 1000;
export const ALL_PAGE_SIZE = 0;

export const PAGE_SIZE_OPTIONS = Object.freeze([
  { value: 20, get label() { return tt("20 条/页", "20 / page"); } },
  { value: 50, get label() { return tt("50 条/页", "50 / page"); } },
  { value: 100, get label() { return tt("100 条/页", "100 / page"); } },
  { value: 500, get label() { return tt("500 条/页", "500 / page"); } },
  { value: 1000, get label() { return tt("1000 条/页", "1000 / page"); } },
  { value: ALL_PAGE_SIZE, get label() { return tt("全部显示", "All"); } },
]);

const PAGE_SIZE_VALUES = new Set(
  PAGE_SIZE_OPTIONS.map((option) => option.value),
);

export function normalizePageSize(value, fallback = DEFAULT_PAGE_SIZE) {
  const number = Number(value);
  if (Number.isFinite(number)) {
    const normalized = Math.trunc(number);
    if (PAGE_SIZE_VALUES.has(normalized)) return normalized;
  }
  return fallback;
}

export function isAllPageSize(value) {
  return normalizePageSize(value) === ALL_PAGE_SIZE;
}
