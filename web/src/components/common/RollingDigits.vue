<template>
  <span
    class="lg-rolling-digits lg-tabular"
    :data-rolling-value="displayText"
    :data-rolling-active="hasActiveRoll ? 'true' : 'false'"
  >
    <template v-for="slot in renderedSlots" :key="slot.key">
      <span
        v-if="slot.isDigit"
        class="lg-rolling-digits__slot"
        :class="slot.rolling ? `is-rolling is-rolling--${slot.direction}` : ''"
      >
        <span v-if="slot.rolling && slot.prevChar !== null" class="lg-rolling-digits__prev" aria-hidden="true">{{ slot.prevChar }}</span>
        <span class="lg-rolling-digits__curr">{{ slot.char }}</span>
      </span>
      <span v-else class="lg-rolling-digits__sep">{{ slot.char }}</span>
    </template>
  </span>
</template>

<script setup>
import { computed, onBeforeUnmount, onDeactivated, ref, watch } from "vue";
import { diffRollingSlots, tokenizeRollingValue } from "./rollingDigitsCore.js";

const ROLL_DURATION_MS = 280;

const props = defineProps({
  value: { type: [String, Number], required: true },
  disabled: { type: Boolean, default: false },
});

const displayText = computed(() => (props.value === null || props.value === undefined ? "" : String(props.value)));

const staticSlots = (text) =>
  tokenizeRollingValue(text).map((slot) => ({
    ...slot,
    prevChar: null,
    rolling: false,
    direction: "up",
  }));

const renderedSlots = ref(staticSlots(displayText.value));
const hasActiveRoll = computed(() => renderedSlots.value.some((slot) => slot.rolling));
let settleTimer = 0;

function isMotionReduced() {
  if (props.disabled) return true;
  if (typeof document !== "undefined" && document.documentElement?.getAttribute?.("data-lg-quality") === "lite") {
    return true;
  }
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    try {
      return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    } catch {
      return false;
    }
  }
  return false;
}

function clearSettleTimer() {
  if (settleTimer && typeof clearTimeout === "function") {
    clearTimeout(settleTimer);
  }
  settleTimer = 0;
}

watch(displayText, (nextVal, prevVal) => {
  clearSettleTimer();
  if (nextVal === prevVal || isMotionReduced()) {
    renderedSlots.value = staticSlots(nextVal);
    return;
  }
  const { slots, changedCount } = diffRollingSlots(prevVal, nextVal);
  if (changedCount === 0) {
    renderedSlots.value = staticSlots(nextVal);
    return;
  }
  renderedSlots.value = slots;
  if (typeof setTimeout === "function") {
    settleTimer = setTimeout(() => {
      settleTimer = 0;
      renderedSlots.value = staticSlots(displayText.value);
    }, ROLL_DURATION_MS);
  }
});

onDeactivated(() => {
  clearSettleTimer();
  renderedSlots.value = staticSlots(displayText.value);
});

onBeforeUnmount(() => {
  clearSettleTimer();
});
</script>

<style scoped>
.lg-rolling-digits {
  display: inline-flex;
  align-items: baseline;
  flex-wrap: nowrap;
  white-space: nowrap;
  flex-shrink: 0;
  font-variant-numeric: tabular-nums;
  font-feature-settings: "tnum" 1;
  line-height: inherit;
}

.lg-rolling-digits__slot {
  position: relative;
  display: inline-block;
  width: 1ch;
  height: 1.12em;
  overflow: hidden;
  text-align: center;
  vertical-align: -0.1em;
}

.lg-rolling-digits__curr,
.lg-rolling-digits__prev {
  display: block;
  width: 100%;
  line-height: 1.12em;
}

.lg-rolling-digits__prev {
  position: absolute;
  inset: 0;
  pointer-events: none;
  user-select: none;
}

.lg-rolling-digits__slot.is-rolling--up .lg-rolling-digits__prev,
.lg-rolling-digits__slot.is-rolling--up .lg-rolling-digits__curr,
.lg-rolling-digits__slot.is-rolling--down .lg-rolling-digits__prev,
.lg-rolling-digits__slot.is-rolling--down .lg-rolling-digits__curr {
  will-change: transform, opacity;
}

.lg-rolling-digits__slot.is-rolling--up .lg-rolling-digits__prev {
  animation: lg-digit-out-up 240ms cubic-bezier(0.22, 1, 0.36, 1) forwards;
}
.lg-rolling-digits__slot.is-rolling--up .lg-rolling-digits__curr {
  animation: lg-digit-in-up 260ms cubic-bezier(0.22, 1, 0.36, 1) forwards;
}

.lg-rolling-digits__slot.is-rolling--down .lg-rolling-digits__prev {
  animation: lg-digit-out-down 240ms cubic-bezier(0.22, 1, 0.36, 1) forwards;
}
.lg-rolling-digits__slot.is-rolling--down .lg-rolling-digits__curr {
  animation: lg-digit-in-down 260ms cubic-bezier(0.22, 1, 0.36, 1) forwards;
}

.lg-rolling-digits__sep {
  display: inline-block;
}

@keyframes lg-digit-out-up {
  from { transform: translate3d(0, 0, 0); opacity: 1; }
  to { transform: translate3d(0, -100%, 0); opacity: 0; }
}
@keyframes lg-digit-in-up {
  from { transform: translate3d(0, 100%, 0); opacity: 0.15; }
  to { transform: translate3d(0, 0, 0); opacity: 1; }
}
@keyframes lg-digit-out-down {
  from { transform: translate3d(0, 0, 0); opacity: 1; }
  to { transform: translate3d(0, 100%, 0); opacity: 0; }
}
@keyframes lg-digit-in-down {
  from { transform: translate3d(0, -100%, 0); opacity: 0.15; }
  to { transform: translate3d(0, 0, 0); opacity: 1; }
}

@media (prefers-reduced-motion: reduce) {
  .lg-rolling-digits__curr,
  .lg-rolling-digits__prev {
    animation: none !important;
  }
}
</style>
