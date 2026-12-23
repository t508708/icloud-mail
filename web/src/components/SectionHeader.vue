<template>
  <div
    class="section-header lg-section-header lg-tabular"
    :class="{
      'section-header--redundant': isRedundantTopTitle,
      'section-header--empty': isVisuallyEmpty,
      'lg-surface lg-tier-1 lg-control-bar section-header--glass': glass,
    }"
  >
    <div class="section-header__copy">
      <component
        :is="level"
        class="section-header__title"
        :class="{ 'sr-only': isRedundantTopTitle }"
      >
        {{ title }}
      </component>
      <p v-if="visibleDescription" class="section-header__desc">{{ visibleDescription }}</p>
    </div>
    <div v-if="$slots.actions" class="section-header__actions">
      <slot name="actions" />
    </div>
  </div>
</template>

<script setup>
import { computed, useSlots } from "vue";
import { usePageHeader } from "../stores/page.js";

const props = defineProps({
  title: { type: String, required: true },
  description: { type: String, default: "" },
  level: { type: String, default: "h2" },
  glass: { type: Boolean, default: false },
});

const slots = useSlots();
const page = usePageHeader();

const isRedundantTopTitle = computed(
  () =>
    props.level === "h2" &&
    Boolean(page.title) &&
    props.title.trim() === page.title.trim(),
);

const visibleDescription = computed(() => {
  const desc = props.description.trim();
  if (!desc) return "";
  if (isRedundantTopTitle.value && page.subtitle && desc === page.subtitle.trim()) {
    return "";
  }
  return desc;
});

const isVisuallyEmpty = computed(
  () => isRedundantTopTitle.value && !visibleDescription.value && !slots.actions,
);
</script>

<style scoped>
.section-header--glass {
  padding: 16px 20px;
  border-radius: 16px;
}

.section-header__title {
  color: var(--lg-text-strong, var(--text));
  letter-spacing: -0.01em;
}

.section-header__desc {
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 12.5px;
  line-height: 1.45;
}
</style>
