<template>
  <div class="app-brand lg-brand-glass">
    <span class="app-brand__mark lg-brand-mark" aria-hidden="true">
      <svg width="24" height="24" viewBox="0 0 24 24" fill="none">
        <rect x="3" y="5" width="18" height="14" rx="3" stroke="currentColor" stroke-width="1.6" />
        <path d="m4 7 8 6 8-6" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
      </svg>
    </span>
    <span class="app-brand__copy">
      <strong>{{ displayTitle }}</strong>
      <small>{{ displaySubtitle }}</small>
    </span>
  </div>
</template>

<script setup>
import { computed } from "vue";
import { useI18n } from "../i18n/index.js";

const props = defineProps({
  title: { type: String, default: "" },
  subtitle: { type: String, default: "" },
});

const { tt } = useI18n();
const displayTitle = computed(() => props.title || tt("隐私邮箱", "Hide My Email"));
const displaySubtitle = computed(() => props.subtitle || tt("收件与邮箱池", "Mail & Pool"));
</script>
