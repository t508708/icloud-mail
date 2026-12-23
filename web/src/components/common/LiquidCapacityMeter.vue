<template>
  <div
    class="lg-liquid-meter"
    :class="{ 'lg-liquid-meter--tall': tall, 'is-sloshing': sloshing }"
    :data-tone="resolvedTone"
    role="progressbar"
    :aria-valuenow="clampedPct"
    aria-valuemin="0"
    aria-valuemax="100"
    :aria-label="resolvedLabel"
  >
    <div class="lg-liquid-meter__fill" :style="{ width: `${clampedPct}%` }">
      <span class="lg-liquid-meter__wave" aria-hidden="true" />
    </div>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { tt } from "../../i18n/index.js";

const props = defineProps({
  percentage: { type: Number, default: 0 },
  tone: { type: String, default: "auto" }, // 'auto' | 'primary' | 'ok' | 'warn' | 'err'
  tall: { type: Boolean, default: false },
  label: { type: String, default: "" },
});

const resolvedLabel = computed(() => props.label || tt("容量水位", "Capacity"));

const clampedPct = computed(() => {
  const n = Number(props.percentage);
  if (!Number.isFinite(n)) return 0;
  return Math.max(0, Math.min(100, Math.round(n * 10) / 10));
});

const resolvedTone = computed(() => {
  if (props.tone && props.tone !== "auto") return props.tone;
  if (clampedPct.value >= 90) return "err";
  if (clampedPct.value >= 75) return "warn";
  return "primary";
});

const sloshing = ref(false);
let sloshTimer = null;

function triggerOneShotSlosh() {
  if (typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
    return;
  }
  if (sloshTimer) clearTimeout(sloshTimer);
  sloshing.value = false;
  const run = () => {
    sloshing.value = true;
    sloshTimer = setTimeout(() => {
      sloshing.value = false;
      sloshTimer = null;
    }, 540);
  };
  if (typeof requestAnimationFrame === "function") {
    requestAnimationFrame(run);
  } else {
    run();
  }
}

watch(clampedPct, (nextVal, prevVal) => {
  if (prevVal !== undefined && Math.abs(nextVal - prevVal) >= 0.5) {
    triggerOneShotSlosh();
  }
});

onBeforeUnmount(() => {
  if (sloshTimer) clearTimeout(sloshTimer);
});
</script>
