import { getCurrentInstance, onBeforeUnmount, ref } from "vue";
import { tt } from "../i18n/index.js";

const COMPLETED_STATUS_SET = new Set([
  "completed",
  "complete",
  "succeeded",
  "success",
  "done",
  "resolved",
  "approved",
  "verified",
  "finished",
]);

export function isCompletedStatus(status) {
  const normalized = String(status || "").trim().toLowerCase();
  return COMPLETED_STATUS_SET.has(normalized);
}

export function formatCompletedHHMM(timestamp) {
  if (timestamp === null || timestamp === undefined || timestamp === "") return "";
  const date = timestamp instanceof Date ? timestamp : new Date(timestamp);
  if (Number.isNaN(date.getTime())) return "";
  const hh = String(date.getHours()).padStart(2, "0");
  const mm = String(date.getMinutes()).padStart(2, "0");
  return `${hh}:${mm}`;
}

export function formatCompletedAtLabel(timestamp, { fallbackZh = "已完成", fallbackEn = "Completed" } = {}) {
  const hhmm = formatCompletedHHMM(timestamp);
  if (hhmm) {
    return tt(`完成于 ${hhmm}`, `Done at ${hhmm}`);
  }
  return tt(fallbackZh, fallbackEn);
}

export function useCompletionShimmer({ durationMs = 560 } = {}) {
  const justCompleted = ref(new Set());
  const prevState = new Map();
  const timers = new Map();

  function trigger(key) {
    const k = String(key);
    if (!k) return;
    const next = new Set(justCompleted.value);
    next.add(k);
    justCompleted.value = next;
    const existing = timers.get(k);
    if (existing) clearTimeout(existing);
    const ms = Math.max(200, Math.trunc(Number(durationMs) || 560));
    timers.set(
      k,
      setTimeout(() => {
        timers.delete(k);
        if (!justCompleted.value.has(k)) return;
        const cleaned = new Set(justCompleted.value);
        cleaned.delete(k);
        justCompleted.value = cleaned;
      }, ms),
    );
  }

  function observe(entries = []) {
    if (!Array.isArray(entries)) return;
    for (const entry of entries) {
      if (!entry || entry.key === undefined || entry.key === null) continue;
      const k = String(entry.key);
      const nowDone = Boolean(entry.completed);
      if (prevState.has(k) && prevState.get(k) === false && nowDone) {
        trigger(k);
      }
      prevState.set(k, nowDone);
    }
  }

  function isShining(key) {
    return justCompleted.value.has(String(key));
  }

  function dispose() {
    for (const timer of timers.values()) clearTimeout(timer);
    timers.clear();
  }

  if (getCurrentInstance()) {
    onBeforeUnmount(dispose);
  }

  return {
    justCompleted,
    observe,
    trigger,
    isShining,
    dispose,
  };
}
