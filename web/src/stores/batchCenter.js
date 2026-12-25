import { reactive } from "vue";

const state = reactive({
  drawerOpen: false,
  activeTab: "queue",
  focusJobId: null,
  activeCount: 0,
  deadLetterCount: 0,
  presetCounter: 0,
  draftPreset: null,
  flightSeq: 0,
  lastFlightPayload: null,
});

export function openBatchCenter(options = {}) {
  if (options.kind || Array.isArray(options.accountIds) || Array.isArray(options.aliasIds)) {
    state.presetCounter += 1;
    state.draftPreset = {
      nonce: state.presetCounter,
      kind: options.kind || "account_doctor",
      accountIds: Array.isArray(options.accountIds)
        ? options.accountIds.map(Number).filter((n) => Number.isInteger(n) && n > 0)
        : [],
      aliasIds: Array.isArray(options.aliasIds)
        ? options.aliasIds.map(Number).filter((n) => Number.isInteger(n) && n > 0)
        : [],
      countPerAccount: Number(options.countPerAccount) || 2,
      autoHeal: Boolean(options.autoHeal),
      labelPrefix: options.labelPrefix || "",
    };
    state.activeTab = "create";
  } else {
    state.activeTab = options.tab === "create" ? "create" : "queue";
  }
  if (options.focusJobId) {
    state.focusJobId = Number(options.focusJobId) || null;
    state.activeTab = "queue";
  }
  state.drawerOpen = true;
}

export function closeBatchCenter() {
  state.drawerOpen = false;
}

export function setBatchCenterCounts({ activeCount = 0, deadLetterCount = 0 } = {}) {
  state.activeCount = Math.max(0, Number(activeCount) || 0);
  state.deadLetterCount = Math.max(0, Number(deadLetterCount) || 0);
}

export function triggerBatchFlight(options = {}) {
  const count = Number(options.count);
  state.lastFlightPayload = {
    x: Number.isFinite(options.x) ? options.x : null,
    y: Number.isFinite(options.y) ? options.y : null,
    kind: String(options.kind || "batch"),
    count: Number.isFinite(count) && count > 0 ? count : 1,
    label: String(options.label || ""),
    preview: Boolean(options.preview),
    at: Date.now(),
  };
  state.flightSeq += 1;
}

export function resetBatchCenter() {
  state.drawerOpen = false;
  state.activeTab = "queue";
  state.focusJobId = null;
  state.activeCount = 0;
  state.deadLetterCount = 0;
  state.draftPreset = null;
  state.lastFlightPayload = null;
}

export function useBatchCenter() {
  return {
    state,
    openBatchCenter,
    closeBatchCenter,
    setBatchCenterCounts,
    triggerBatchFlight,
    resetBatchCenter,
  };
}
