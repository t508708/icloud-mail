<template>
  <div class="lg-seg-progress" :class="{ 'is-waiting': normalizedStatus === 'waiting' }" :data-segments="segmentCells.length">
    <div v-if="showHeader" class="lg-seg-progress__head">
      <span>{{ batchText }}</span>
      <span>{{ completed }}/{{ total }}</span>
    </div>
    <div
      class="lg-seg-progress__track"
      :style="{ gridTemplateColumns: `repeat(${segmentCells.length}, minmax(0, 1fr))` }"
    >
      <div
        v-for="cell in segmentCells"
        :key="cell.index"
        class="lg-seg-progress__cell"
        :class="{ 'is-done': cell.done, 'is-failed': cell.failed }"
      >
        <div
          class="lg-seg-progress__fill"
          :style="{ transform: `scaleX(${cell.ratio})` }"
        />
      </div>
    </div>
  </div>
</template>

<script setup>
import { computed } from "vue";
import { tt } from "../../i18n/index.js";

const MAX_SEGMENTS = 12;

const props = defineProps({
  completed: { type: Number, default: 0 },
  total: { type: Number, default: 0 },
  shardSize: { type: Number, default: 1 },
  status: { type: String, default: "running" },
  showHeader: { type: Boolean, default: true },
  batchLabelFormatter: { type: Function, default: null },
});

const safeTotal = computed(() => Math.max(0, Number(props.total) || 0));
const safeCompleted = computed(() => Math.max(0, Math.min(safeTotal.value, Number(props.completed) || 0)));
const safeShard = computed(() => Math.max(1, Number(props.shardSize) || 1));
const normalizedStatus = computed(() => String(props.status || "").toLowerCase());

const totalBatches = computed(() => {
  if (safeTotal.value <= 0) return 1;
  return Math.max(1, Math.ceil(safeTotal.value / safeShard.value));
});

const currentBatch = computed(() => {
  if (safeTotal.value <= 0 || safeCompleted.value <= 0) return 0;
  return Math.min(totalBatches.value, Math.ceil(safeCompleted.value / safeShard.value));
});

const batchText = computed(() => {
  if (typeof props.batchLabelFormatter === "function") {
    return props.batchLabelFormatter(currentBatch.value, totalBatches.value);
  }
  return tt(`第 ${currentBatch.value}/${totalBatches.value} 批`, `Batch ${currentBatch.value}/${totalBatches.value}`);
});

const segmentCells = computed(() => {
  const visualCount = Math.max(1, Math.min(MAX_SEGMENTS, totalBatches.value));
  const overallRatio = safeTotal.value > 0 ? safeCompleted.value / safeTotal.value : 0;
  const failed = normalizedStatus.value === "failed";
  const allDone = safeTotal.value > 0 && safeCompleted.value >= safeTotal.value;
  return Array.from({ length: visualCount }, (_, index) => {
    const start = index / visualCount;
    const end = (index + 1) / visualCount;
    const raw = (overallRatio - start) / (end - start);
    const ratio = Math.max(0, Math.min(1, raw));
    return {
      index,
      ratio,
      done: allDone || ratio >= 1,
      failed: failed && ratio > 0 && ratio < 1,
    };
  });
});
</script>

<style scoped>
.lg-seg-progress.is-waiting .lg-seg-progress__head {
  color: var(--el-color-warning);
}

.lg-seg-progress.is-waiting .lg-seg-progress__cell {
  border-color: var(--el-color-warning);
}

.lg-seg-progress.is-waiting .lg-seg-progress__fill {
  background: var(--el-color-warning);
  animation: lg-seg-progress-waiting 1.6s ease-in-out infinite;
}

@keyframes lg-seg-progress-waiting {
  0%, 100% { opacity: 0.55; }
  50% { opacity: 1; }
}
</style>
