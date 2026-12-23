<template>
  <div class="sync-status" :aria-busy="isInitialLoading ? 'true' : undefined">
    <el-tag
      :type="status.type"
      effect="plain"
      size="small"
      round
      class="sync-status__tag"
      :class="{ 'sync-status__tag--skeleton': isInitialLoading }"
    >
      <span
        class="sync-status__dot"
        :class="{
          'sync-status__dot--active': progress.active,
          'sync-status__dot--skeleton': isInitialLoading,
        }"
        aria-hidden="true"
      ></span>
      {{ status.label || tt("检测中", "Checking") }}
    </el-tag>
    <div
      v-if="!isDisabled && progress.active"
      class="sync-status__progress"
      role="status"
      :aria-label="progressAriaLabel"
    >
      <div class="sync-status__progress-meta">
        <small>{{ progress.stageLabel }}</small>
        <small v-if="progress.percentage !== null">
          {{ Math.round(progress.percentage) }}%
        </small>
      </div>
      <el-progress
        :percentage="progress.percentage ?? 100"
        :indeterminate="progress.indeterminate"
        :aria-hidden="progress.indeterminate ? 'true' : undefined"
        :duration="2"
        :show-text="false"
        :stroke-width="4"
      />
    </div>
    <template v-if="!isDisabled && showDetails">
      <small v-if="item.lastSyncError" class="sync-status__error">
        <span>{{ tt("异常：", "Error: ") }}{{ compactRunes(item.lastSyncError) }}</span>
        <SyncErrorLogDialog
          :log="fullErrorLog"
          :account-id="item.accountId || item.id"
        />
      </small>
      <small v-if="syncedAt">
        {{ item.lastSyncStatus === "error" ? tt("尝试于", "Tried") : tt("同步于", "Synced") }}
        {{ formatTime(syncedAt, { seconds: true }) }}
      </small>
    </template>
  </div>
</template>

<script setup>
import { computed } from "vue";

import SyncErrorLogDialog from "./SyncErrorLogDialog.vue";
import { useI18n } from "../i18n/index.js";
import { compactRunes, formatTime } from "../utils/format.js";
import {
  effectiveItemSyncedAt,
  resolveSyncItemStatus,
  syncProgressPresentation,
} from "../utils/syncProgress.js";

const props = defineProps({
  item: { type: Object, default: () => ({}) },
  details: { type: Boolean, default: false },
  loading: { type: Boolean, default: false },
  status: { type: String, default: undefined },
});

const { locale, tt } = useI18n();

const isDisabled = computed(() => props.item?.enabled === false || props.item?.enabled === 0);

const progress = computed(() => {
  void locale.value;
  if (isDisabled.value) {
    return { active: false, indeterminate: false, percentage: null, label: "", stageLabel: "" };
  }
  return syncProgressPresentation(props.item.syncProgress);
});
const fullErrorLog = computed(
  () => (isDisabled.value ? "" : props.item.lastSyncErrorLog || props.item.lastSyncError || ""),
);
const syncedAt = computed(() => effectiveItemSyncedAt(props.item));
const rawStatusToken = computed(() => {
  const raw = props.status ?? props.item?.lastSyncStatus ?? props.item?.status;
  return raw === undefined || raw === null ? "" : String(raw).trim().toLowerCase();
});
const isInitialLoading = computed(() => {
  if (isDisabled.value) return false;
  if (props.loading || rawStatusToken.value === "loading") {
    return true;
  }
  if (!props.item || Object.keys(props.item).length === 0) {
    return true;
  }
  if (progress.value.active) {
    return false;
  }
  return (
    rawStatusToken.value === "" &&
    !syncedAt.value &&
    !props.item.lastSyncError &&
    !props.item.hmeDirectorySynced
  );
});
const progressAriaLabel = computed(() => {
  const parts = [progress.value.label, progress.value.stageLabel];
  if (progress.value.percentage !== null) {
    parts.push(tt(`完成 ${Math.round(progress.percentage)}%`, `${Math.round(progress.percentage)}% complete`));
  }
  return parts.filter(Boolean).join(locale.value === "en-US" ? ", " : "，");
});

const effectiveItem = computed(() => {
  if (isDisabled.value) {
    return {
      ...props.item,
      enabled: false,
      lastSyncStatus: "disabled",
      lastSyncError: "",
      lastSyncErrorLog: "",
      healthBucket: "disabled",
    };
  }
  const token = rawStatusToken.value;
  if (props.status !== undefined && (!props.item || props.item.lastSyncStatus === undefined)) {
    return {
      ...props.item,
      enabled: props.item?.enabled ?? token !== "disabled",
      lastSyncStatus: token === "healthy" || token === "ready" ? "ok" : token,
    };
  }
  return props.item;
});

const status = computed(() => {
  void locale.value;
  return isInitialLoading.value
    ? { label: tt("检测中", "Checking"), type: "info" }
    : resolveSyncItemStatus(effectiveItem.value, progress.value);
});

const showDetails = computed(
  () =>
    !isDisabled.value &&
    !isInitialLoading.value &&
    props.details &&
    (props.item.lastSyncStatus === "ok" ||
      props.item.lastSyncStatus === "error" ||
      Boolean(syncedAt.value)),
);
</script>

<style scoped>
.sync-status :deep(.el-tag.sync-status__tag) {
  min-width: 72px;
  justify-content: center;
}

.sync-status :deep(.el-tag.sync-status__tag--skeleton) {
  border-style: dashed;
  opacity: 0.86;
  animation: sync-status-pulse 1.6s ease-in-out infinite;
}

.sync-status__dot--skeleton {
  opacity: 0.65;
}

@keyframes sync-status-pulse {
  0%,
  100% {
    opacity: 0.9;
  }
  50% {
    opacity: 0.5;
  }
}

@media (prefers-reduced-motion: reduce) {
  .sync-status :deep(.el-tag.sync-status__tag--skeleton) {
    animation: none;
  }
}
</style>
