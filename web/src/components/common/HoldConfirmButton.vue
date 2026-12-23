<template>
  <button
    ref="btnEl"
    type="button"
    class="lg-hold-btn"
    :class="[
      size === 'small' ? 'lg-hold-btn--small' : '',
      { 'is-holding': holding, 'is-cancelled': cancelled },
    ]"
    :style="{ '--lg-hold-progress': String(progress) }"
    :disabled="disabled || loading"
    :aria-label="ariaLabel || label"
    :data-hold-active="holding ? 'true' : 'false'"
    @pointerdown="startHold"
    @pointermove="handlePointerMove"
    @pointerup="handlePointerRelease"
    @pointerleave="cancelHold"
    @pointercancel="handlePointerRelease"
    @contextmenu.prevent
    @keydown.space.prevent="handleKeyDown"
    @keydown.enter.prevent="handleKeyDown"
    @keyup.space="cancelHold"
    @keyup.enter="cancelHold"
    @blur="cancelHold"
  >
    <span class="lg-hold-btn__fill" aria-hidden="true" />
    <svg class="lg-hold-btn__ring" viewBox="0 0 20 20" aria-hidden="true">
      <circle cx="10" cy="10" r="8" fill="none" stroke="currentColor" stroke-opacity="0.22" stroke-width="2" />
      <circle
        cx="10"
        cy="10"
        r="8"
        fill="none"
        stroke="currentColor"
        stroke-width="2.2"
        stroke-linecap="round"
        :stroke-dasharray="CIRCUMFERENCE"
        :stroke-dashoffset="dashOffset"
      />
    </svg>
    <span class="lg-hold-btn__label">
      <template v-if="loading">{{ resolvedLoadingLabel }}</template>
      <template v-else-if="holding">{{ resolvedHoldingLabel }}</template>
      <template v-else>{{ label }}</template>
    </span>
  </button>
</template>

<script setup>
import { computed, onBeforeUnmount, onDeactivated, ref, watch } from "vue";
import { tt } from "../../i18n/index.js";
import { isPointerOutsideHoldBounds } from "./holdConfirmGuard.js";

const CIRCUMFERENCE = 2 * Math.PI * 8;

const props = defineProps({
  label: { type: String, required: true },
  holdingLabel: { type: String, default: "" },
  loadingLabel: { type: String, default: "" },
  ariaLabel: { type: String, default: "" },
  durationMs: { type: Number, default: 950 },
  disabled: { type: Boolean, default: false },
  loading: { type: Boolean, default: false },
  size: { type: String, default: "default" },
});

const resolvedHoldingLabel = computed(
  () => props.holdingLabel || tt("松手取消，继续按住确认…", "Release to cancel, keep holding…"),
);
const resolvedLoadingLabel = computed(() => props.loadingLabel || tt("处理中…", "Processing…"));

const emit = defineEmits(["confirm", "cancel"]);

const btnEl = ref(null);
const holding = ref(false);
const cancelled = ref(false);
const progress = ref(0);

let rafId = 0;
let startTs = 0;
let cancelShakeTimer = null;
let triggered = false;
let activePointerId = null;
let startPoint = null;

const dashOffset = computed(() => CIRCUMFERENCE * (1 - progress.value));

function handlePointerMove(event) {
  if (!holding.value) return;
  if (
    activePointerId !== null &&
    event?.pointerId !== undefined &&
    event.pointerId !== activePointerId
  ) {
    return;
  }
  const rect = btnEl.value?.getBoundingClientRect?.() || null;
  if (
    isPointerOutsideHoldBounds({
      clientX: event?.clientX,
      clientY: event?.clientY,
      startX: startPoint?.x,
      startY: startPoint?.y,
      rect,
    })
  ) {
    cancelHold();
  }
}

function handlePointerRelease(event) {
  if (
    activePointerId !== null &&
    event?.pointerId !== undefined &&
    event.pointerId !== activePointerId
  ) {
    return;
  }
  cancelHold();
}

function bindGlobalRelease() {
  if (typeof window === "undefined") return;
  window.addEventListener("pointermove", handlePointerMove, { passive: true });
  window.addEventListener("pointerup", handlePointerRelease, { passive: true });
  window.addEventListener("pointercancel", handlePointerRelease, { passive: true });
  window.addEventListener("blur", cancelHold, { passive: true });
}

function unbindGlobalRelease() {
  if (typeof window === "undefined") return;
  window.removeEventListener("pointermove", handlePointerMove);
  window.removeEventListener("pointerup", handlePointerRelease);
  window.removeEventListener("pointercancel", handlePointerRelease);
  window.removeEventListener("blur", cancelHold);
}

function stopFrame() {
  if (rafId && typeof cancelAnimationFrame === "function") {
    cancelAnimationFrame(rafId);
  }
  rafId = 0;
}

function tick(now) {
  if (!holding.value) return;
  if (props.disabled || props.loading) {
    cancelHold({ silent: true });
    return;
  }
  const dur = Math.max(200, Number(props.durationMs) || 950);
  const ratio = Math.min(1, (now - startTs) / dur);
  progress.value = ratio;
  if (ratio >= 1) {
    holding.value = false;
    triggered = true;
    activePointerId = null;
    startPoint = null;
    stopFrame();
    unbindGlobalRelease();
    progress.value = 0;
    if (!props.disabled && !props.loading) {
      emit("confirm");
    }
    return;
  }
  rafId = requestAnimationFrame(tick);
}

function startHold(event) {
  if (props.disabled || props.loading || holding.value) return;
  if (event && event.button !== undefined && event.button !== 0) return;
  triggered = false;
  cancelled.value = false;
  holding.value = true;
  progress.value = 0;
  activePointerId = event?.pointerId !== undefined ? event.pointerId : null;
  startPoint =
    Number.isFinite(event?.clientX) && Number.isFinite(event?.clientY)
      ? { x: event.clientX, y: event.clientY }
      : null;
  startTs = typeof performance !== "undefined" ? performance.now() : Date.now();
  bindGlobalRelease();
  if (typeof requestAnimationFrame === "function") {
    rafId = requestAnimationFrame(tick);
  } else {
    progress.value = 1;
    holding.value = false;
    triggered = true;
    activePointerId = null;
    startPoint = null;
    unbindGlobalRelease();
    if (!props.disabled && !props.loading) {
      emit("confirm");
    }
  }
}

function handleKeyDown(event) {
  if (event?.repeat) return;
  startHold(event);
}

function cancelHold(options = {}) {
  if (!holding.value) return;
  stopFrame();
  unbindGlobalRelease();
  holding.value = false;
  activePointerId = null;
  startPoint = null;
  const hadProgress = progress.value > 0.08;
  progress.value = 0;
  const silent = Boolean(options && typeof options === "object" && options.silent === true);
  if (!silent && !triggered && hadProgress) {
    cancelled.value = true;
    if (cancelShakeTimer) clearTimeout(cancelShakeTimer);
    cancelShakeTimer = setTimeout(() => {
      cancelled.value = false;
      cancelShakeTimer = null;
    }, 240);
    emit("cancel");
  }
}

watch(
  () => [props.disabled, props.loading],
  ([disabled, loading]) => {
    if ((disabled || loading) && holding.value) {
      cancelHold({ silent: true });
    }
  },
);

onDeactivated(() => {
  cancelHold({ silent: true });
});

onBeforeUnmount(() => {
  stopFrame();
  unbindGlobalRelease();
  if (cancelShakeTimer) clearTimeout(cancelShakeTimer);
});
</script>
