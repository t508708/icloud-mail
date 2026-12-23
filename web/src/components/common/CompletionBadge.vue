<template>
  <span
    class="lg-completion-capsule lg-tabular"
    :class="{ 'is-just-completed': justCompleted }"
    :title="fullTimestampTitle"
    data-completion-capsule="true"
  >
    <span class="lg-completion-capsule__dot" aria-hidden="true" />
    <span>{{ displayLabel }}</span>
  </span>
</template>

<script setup>
import { computed } from "vue";
import { formatCompletedAtLabel } from "../../utils/completionState.js";
import { formatTime } from "../../utils/format.js";

const props = defineProps({
  timestamp: { type: [String, Number, Date], default: null },
  fallbackZh: { type: String, default: "已完成" },
  fallbackEn: { type: String, default: "Completed" },
  justCompleted: { type: Boolean, default: false },
});

const displayLabel = computed(() =>
  formatCompletedAtLabel(props.timestamp, {
    fallbackZh: props.fallbackZh,
    fallbackEn: props.fallbackEn,
  }),
);

const fullTimestampTitle = computed(() => {
  if (!props.timestamp) return displayLabel.value;
  try {
    const formatted = formatTime(props.timestamp, { seconds: true });
    return formatted && formatted !== "-" ? `${displayLabel.value} (${formatted})` : displayLabel.value;
  } catch {
    return displayLabel.value;
  }
});
</script>
