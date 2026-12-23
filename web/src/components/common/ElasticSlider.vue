<template>
  <div
    class="lg-elastic-slider"
    :class="{ 'is-dragging': dragging, 'is-disabled': disabled }"
    :data-value="modelValue"
  >
    <div
      class="lg-elastic-slider__bubble"
      :style="{ left: `${percent}%` }"
      aria-hidden="true"
    >
      {{ formattedValue }}
    </div>
    <div
      ref="railEl"
      class="lg-elastic-slider__rail"
      role="slider"
      :tabindex="disabled ? -1 : 0"
      :aria-label="resolvedLabel"
      :aria-valuemin="min"
      :aria-valuemax="max"
      :aria-valuenow="modelValue"
      :aria-valuetext="formattedValue"
      :aria-disabled="disabled ? 'true' : 'false'"
      @pointerdown="handlePointerDown"
      @pointermove="handlePointerMove"
      @pointerup="handlePointerUp"
      @pointercancel="handlePointerUp"
      @keydown="handleKeydown"
    >
      <div class="lg-elastic-slider__track">
        <div class="lg-elastic-slider__fill" :style="{ width: `${percent}%` }" />
      </div>
      <div class="lg-elastic-slider__thumb" :style="{ left: `${percent}%` }" />
    </div>
    <div v-if="resolvedTicks.length > 0" class="lg-elastic-slider__ticks">
      <button
        v-for="tick in resolvedTicks"
        :key="tick.value"
        type="button"
        class="lg-elastic-slider__tick"
        :class="{ 'is-active': Number(modelValue) === Number(tick.value) }"
        :disabled="disabled"
        @click="selectValue(tick.value)"
      >
        {{ tick.label }}
      </button>
    </div>
  </div>
</template>

<script setup>
import { computed, ref } from "vue";
import { tt } from "../../i18n/index.js";

const props = defineProps({
  modelValue: { type: Number, default: 0 },
  min: { type: Number, default: 0 },
  max: { type: Number, default: 100 },
  step: { type: Number, default: 1 },
  ticks: { type: Array, default: () => [] }, // Array<number | { value: number, label: string }>
  unit: { type: String, default: "" },
  label: { type: String, default: "" },
  disabled: { type: Boolean, default: false },
});

const resolvedLabel = computed(() => props.label || tt("阈值调节", "Threshold"));

const emit = defineEmits(["update:modelValue", "change"]);

const railEl = ref(null);
const dragging = ref(false);
let activePointerId = null;

const resolvedTicks = computed(() =>
  (Array.isArray(props.ticks) ? props.ticks : []).map((t) =>
    typeof t === "object" && t !== null
      ? { value: Number(t.value), label: String(t.label ?? t.value) }
      : { value: Number(t), label: `${t}${props.unit}` },
  ),
);

function clampAndSnap(raw, { snapTicks = true } = {}) {
  const min = Number(props.min);
  const max = Number(props.max);
  const step = Math.max(0.0001, Number(props.step) || 1);
  const numeric = Number(raw);
  const clamped = Math.max(min, Math.min(max, Number.isFinite(numeric) ? numeric : min));
  // Snap softly to explicit ticks when dragging within 2.5% of range
  if (snapTicks) {
    const range = Math.max(1e-6, max - min);
    for (const tick of resolvedTicks.value) {
      if (Math.abs(clamped - tick.value) <= range * 0.025) {
        return tick.value;
      }
    }
  }
  const snapped = Math.round((clamped - min) / step) * step + min;
  const precision = step < 1 ? Math.ceil(-Math.log10(step)) : 0;
  return Number(Math.max(min, Math.min(max, snapped)).toFixed(precision));
}

const percent = computed(() => {
  const range = Number(props.max) - Number(props.min);
  if (range <= 0) return 0;
  const pct = ((Number(props.modelValue) - Number(props.min)) / range) * 100;
  return Math.max(0, Math.min(100, pct));
});

const formattedValue = computed(() => `${props.modelValue}${props.unit}`);

function selectValue(nextVal, options) {
  if (props.disabled) return;
  const val = clampAndSnap(nextVal, options);
  if (val !== Number(props.modelValue)) {
    emit("update:modelValue", val);
    emit("change", val);
  }
}

function updateFromClientX(clientX) {
  const el = railEl.value;
  if (!el) return;
  const rect = el.getBoundingClientRect();
  if (rect.width <= 0) return;
  const ratio = Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
  const raw = Number(props.min) + ratio * (Number(props.max) - Number(props.min));
  selectValue(raw);
}

function handlePointerDown(event) {
  if (props.disabled) return;
  if (event.button !== undefined && event.button !== 0) return;
  dragging.value = true;
  activePointerId = event.pointerId;
  try {
    railEl.value?.setPointerCapture?.(event.pointerId);
  } catch {
    // ignore pointer capture unavailability in jsdom/headless
  }
  updateFromClientX(event.clientX);
}

function handlePointerMove(event) {
  if (!dragging.value) return;
  if (activePointerId !== null && event.pointerId !== activePointerId) return;
  updateFromClientX(event.clientX);
}

function handlePointerUp(event) {
  if (!dragging.value) return;
  dragging.value = false;
  try {
    if (activePointerId !== null) {
      railEl.value?.releasePointerCapture?.(activePointerId);
    }
  } catch {
    // ignore
  }
  activePointerId = null;
}

function handleKeydown(event) {
  if (props.disabled) return;
  const step = Math.max(0.0001, Number(props.step) || 1);
  if (event.key === "ArrowRight" || event.key === "ArrowUp") {
    event.preventDefault();
    selectValue(Number(props.modelValue) + step, { snapTicks: false });
  } else if (event.key === "ArrowLeft" || event.key === "ArrowDown") {
    event.preventDefault();
    selectValue(Number(props.modelValue) - step, { snapTicks: false });
  } else if (event.key === "Home") {
    event.preventDefault();
    selectValue(Number(props.min), { snapTicks: false });
  } else if (event.key === "End") {
    event.preventDefault();
    selectValue(Number(props.max), { snapTicks: false });
  }
}
</script>
