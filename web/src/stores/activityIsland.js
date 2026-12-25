import { computed, reactive } from "vue";
import { tt } from "../i18n/index.js";

const activities = reactive(new Map());
const state = reactive({
  recentDoneLabel: "",
  recentDoneVisible: false,
  version: 0,
});

let doneHideTimer = null;

function clampPct(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return 0;
  return Math.max(0, Math.min(100, Math.round(n)));
}

export function reportIslandActivity(payload = {}) {
  const id = String(payload.id || "").trim();
  if (!id) return;
  const status = String(payload.status || "running");
  const label = String(payload.label || "").trim();
  const kind = String(payload.kind || "batch");
  const progressPct = clampPct(payload.progressPct);

  if (status === "done" || status === "completed" || status === "succeeded") {
    activities.delete(id);
    if (doneHideTimer) clearTimeout(doneHideTimer);
    state.recentDoneLabel = label || tt("任务已完成", "Task completed");
    state.recentDoneVisible = true;
    state.version += 1;
    doneHideTimer = setTimeout(() => {
      state.recentDoneVisible = false;
      state.recentDoneLabel = "";
      state.version += 1;
      doneHideTimer = null;
    }, 1800);
    return;
  }

  if (status === "cancelled" || status === "failed" || status === "idle") {
    activities.delete(id);
    state.version += 1;
    return;
  }

  activities.set(id, {
    id,
    kind,
    label: label || tt("处理中…", "Processing…"),
    progressPct,
    updatedAt: Date.now(),
  });
  state.recentDoneVisible = false;
  state.version += 1;
}

export function clearIslandActivity(id) {
  if (!id) return;
  if (activities.delete(String(id))) {
    state.version += 1;
  }
}

export function resetActivityIsland() {
  if (doneHideTimer) {
    clearTimeout(doneHideTimer);
    doneHideTimer = null;
  }
  activities.clear();
  state.recentDoneLabel = "";
  state.recentDoneVisible = false;
  state.version += 1;
}

export function useActivityIsland() {
  const activeList = computed(() => {
    void state.version;
    return Array.from(activities.values()).sort((a, b) => b.updatedAt - a.updatedAt);
  });
  const primaryActivity = computed(() => activeList.value[0] || null);
  const isExpanded = computed(() => Boolean(primaryActivity.value || state.recentDoneVisible));
  return {
    state,
    activeList,
    primaryActivity,
    isExpanded,
    reportIslandActivity,
    clearIslandActivity,
    resetActivityIsland,
  };
}
