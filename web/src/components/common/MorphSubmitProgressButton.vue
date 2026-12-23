<template>
  <button
    ref="rootEl"
    type="button"
    class="lg-morph-submit"
    :class="{ 'is-progress': state === 'progress', 'is-done': state === 'done' }"
    :disabled="disabled || state === 'progress'"
    :data-morph-state="state"
    @click="handleClick"
  >
    <span
      v-if="state === 'progress'"
      class="lg-morph-submit__bar"
      :style="{ transform: `scaleX(${clampedRatio})` }"
      aria-hidden="true"
    />
    <span class="lg-morph-submit__content">
      <svg v-if="state === 'done'" class="lg-copy-btn__check" viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <path d="M3.5 8.5L6.5 11.5L12.5 4.8" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" />
      </svg>
      <span>{{ currentLabel }}</span>
    </span>
  </button>
</template>

<script setup>
import { computed, ref } from "vue";
import { tt } from "../../i18n/index.js";

const props = defineProps({
  state: { type: String, default: "idle" }, // 'idle' | 'progress' | 'done'
  progressPct: { type: Number, default: 0 },
  idleLabel: { type: String, default: "" },
  progressLabel: { type: String, default: "" },
  doneLabel: { type: String, default: "" },
  disabled: { type: Boolean, default: false },
});

const emit = defineEmits(["click"]);
const rootEl = ref(null);

const clampedRatio = computed(() => {
  const pct = Math.max(4, Math.min(100, Number(props.progressPct) || 0));
  return pct / 100;
});

const currentLabel = computed(() => {
  if (props.state === "done") return props.doneLabel || tt("已完成", "Done");
  if (props.state === "progress") return props.progressLabel || tt("执行中…", "Working…");
  return props.idleLabel || tt("提交", "Submit");
});

function handleClick(event) {
  if (props.disabled || props.state === "progress") return;
  emit("click", event);
}

defineExpose({ $el: rootEl });
</script>
