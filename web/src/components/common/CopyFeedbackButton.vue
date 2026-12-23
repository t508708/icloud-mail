<template>
  <button
    type="button"
    class="lg-copy-btn"
    :class="{ 'is-copied': copied }"
    :disabled="disabled"
    :aria-label="copied ? resolvedCopiedLabel : ariaLabel || resolvedLabel"
    :data-copied="copied ? 'true' : 'false'"
    @click.stop="handleCopy"
  >
    <svg
      v-if="copied"
      class="lg-copy-btn__check"
      viewBox="0 0 16 16"
      fill="none"
      aria-hidden="true"
    >
      <path
        d="M3.5 8.5L6.5 11.5L12.5 4.8"
        stroke="currentColor"
        stroke-width="2"
        stroke-linecap="round"
        stroke-linejoin="round"
      />
    </svg>
    <svg
      v-else
      class="lg-copy-btn__icon"
      viewBox="0 0 16 16"
      width="13"
      height="13"
      fill="none"
      aria-hidden="true"
    >
      <rect x="5.2" y="5.2" width="8" height="8" rx="1.8" stroke="currentColor" stroke-width="1.4" />
      <path
        d="M3.2 10.6V4.4C3.2 3.4 4 2.6 5 2.6H10.6"
        stroke="currentColor"
        stroke-width="1.4"
        stroke-linecap="round"
      />
    </svg>
    <span>{{ copied ? resolvedCopiedLabel : resolvedLabel }}</span>
  </button>
</template>

<script setup>
import { computed, onBeforeUnmount, ref } from "vue";
import { tt } from "../../i18n/index.js";
import { copyText } from "../../utils/clipboard";

const props = defineProps({
  text: { type: String, default: "" },
  label: { type: String, default: "" },
  copiedLabel: { type: String, default: "" },
  ariaLabel: { type: String, default: "" },
  durationMs: { type: Number, default: 1200 },
  disabled: { type: Boolean, default: false },
});

const resolvedLabel = computed(() => props.label || tt("复制", "Copy"));
const resolvedCopiedLabel = computed(() => props.copiedLabel || tt("已复制", "Copied"));

const emit = defineEmits(["copied", "error"]);
const copied = ref(false);
let restoreTimer = null;

async function handleCopy() {
  if (props.disabled) return;
  try {
    await copyText(String(props.text ?? ""));
    if (restoreTimer) clearTimeout(restoreTimer);
    copied.value = true;
    emit("copied", props.text);
    const ms = Math.max(300, Number(props.durationMs) || 1200);
    restoreTimer = setTimeout(() => {
      copied.value = false;
      restoreTimer = null;
    }, ms);
  } catch (err) {
    emit("error", err);
  }
}

onBeforeUnmount(() => {
  if (restoreTimer) clearTimeout(restoreTimer);
  restoreTimer = null;
});
</script>
