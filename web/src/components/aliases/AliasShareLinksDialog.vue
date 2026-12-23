<template>
  <MailboxInboxDrawer
    :model-value="inboxDrawer.open"
    :alias-id="inboxDrawer.aliasId"
    :address="inboxDrawer.address"
    @update:model-value="emit('update:inboxOpen', $event)"
  />

  <el-dialog
    append-to-body
    :model-value="shareDialog.open"
    :title="t('aliasesSec.shareDialog.title')"
    width="min(540px, calc(100vw - 28px))"
    @update:model-value="emit('update:shareOpen', $event)"
  >
    <div v-if="targetAlias" class="share-dialog-body">
      <div class="share-dialog-meta">
        <div class="primary-stack">
          <strong>{{ targetAlias.address }}</strong>
          <small>
            {{ t("aliasesSec.shareDialog.accountPrefix", { account: accountLabel || t("aliasesSec.shareDialog.noAccount") }) }}
            · {{ t("aliasesSec.shareDialog.groupPrefix", { group: formatGroupLabel(targetAlias.groupName) }) }}
          </small>
        </div>
        <span class="share-dialog-time tabular-nums">
          {{ t("aliasesSec.shareDialog.latestMailPrefix", { time: formatTime(targetAlias.latestReceivedAt) }) }}
        </span>
      </div>

      <p class="share-dialog-hint">
        {{ t("aliasesSec.shareDialog.securityHint") }}
      </p>

      <div class="share-action-cards">
        <div v-if="isAliasShareLinkAvailable(targetAlias)" class="share-action-card">
          <div class="share-action-card__info">
            <strong>{{ t("aliasesSec.shareDialog.publicInboxTitle") }}</strong>
            <small>{{ t("aliasesSec.shareDialog.publicInboxDesc") }}</small>
          </div>
          <el-button
            type="primary"
            plain
            :icon="Share"
            :loading="Boolean(copyLoading[`${targetAlias.id}:share-link`])"
            @click="emit('copy-share-link', targetAlias)"
          >
            {{ t("aliasesSec.shareDialog.copyShareBtn") }}
          </el-button>
        </div>

        <div v-if="isAliasExportable(targetAlias)" class="share-action-card">
          <div class="share-action-card__info">
            <strong>{{ t("aliasesSec.shareDialog.otpFormatTitle") }}</strong>
            <small><code>{{ t("aliasesSec.shareDialog.otpFormatCode") }}</code> · {{ t("aliasesSec.shareDialog.otpFormatDesc") }}</small>
          </div>
          <el-button
            :icon="CopyDocument"
            :loading="Boolean(copyLoading[`${targetAlias.id}:otp`])"
            @click="emit('copy-line', targetAlias, ALIAS_EXPORT_OTP)"
          >
            {{ t("aliasesSec.shareDialog.copyOtpBtn") }}
          </el-button>
        </div>

        <div v-if="isAliasReceiveAvailable(targetAlias)" class="share-action-card">
          <div class="share-action-card__info">
            <strong>{{ t("aliasesSec.shareDialog.standaloneTitle") }}</strong>
            <small>{{ t("aliasesSec.shareDialog.standaloneDesc") }}</small>
          </div>
          <div class="share-action-card__btns">
            <el-button
              size="small"
              :icon="Message"
              @click="handleOpenDrawer"
            >
              {{ t("aliasesSec.shareDialog.drawerBtn") }}
            </el-button>
            <el-button
              size="small"
              type="primary"
              :icon="TopRight"
              @click="emit('open-inbox-page', targetAlias)"
            >
              {{ t("aliasesSec.shareDialog.openOtpBtn") }}
            </el-button>
          </div>
        </div>

        <div v-if="isLegacyDirectLinkAvailable(targetAlias)" class="share-action-card">
          <div class="share-action-card__info">
            <strong>{{ t("aliasesSec.shareDialog.legacyTitle") }}</strong>
            <small>{{ t("aliasesSec.shareDialog.legacyDesc") }}</small>
          </div>
          <el-button
            :icon="Link"
            :loading="Boolean(copyLoading[`${targetAlias.id}:legacy-link`])"
            @click="emit('copy-legacy-link', targetAlias)"
          >
            {{ t("aliasesSec.shareDialog.copyLegacyBtn") }}
          </el-button>
        </div>
      </div>
    </div>
  </el-dialog>
</template>

<script setup>
import {
  CopyDocument,
  Link,
  Message,
  Share,
  TopRight,
} from "@element-plus/icons-vue";
import { computed } from "vue";

import MailboxInboxDrawer from "../MailboxInboxDrawer.vue";
import * as i18nMod from "../../i18n/index.js";
import { ALIAS_EXPORT_OTP } from "../../utils/aliasExport.js";
import { formatTime } from "../../utils/format.js";
import {
  isAliasExportable,
  isAliasReceiveAvailable,
  isAliasShareLinkAvailable,
  isLegacyDirectLinkAvailable,
} from "../../composables/aliases/aliasPredicates.js";

const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
      };

const props = defineProps({
  inboxDrawer: {
    type: Object,
    default: () => ({ open: false, aliasId: null, address: "" }),
  },
  shareDialog: {
    type: Object,
    default: () => ({ open: false, alias: null }),
  },
  copyLoading: { type: Object, default: () => ({}) },
  formatAliasAccountIdentity: { type: Function, default: () => "" },
});

const emit = defineEmits([
  "update:inboxOpen",
  "update:shareOpen",
  "open-inbox-drawer",
  "open-inbox-page",
  "copy-share-link",
  "copy-line",
  "copy-legacy-link",
]);

const targetAlias = computed(() => props.shareDialog?.alias || null);
const accountLabel = computed(() =>
  targetAlias.value ? props.formatAliasAccountIdentity(targetAlias.value) : "",
);

function formatGroupLabel(name) {
  const raw = String(name || "").trim();
  if (!raw) return t("aliasesSec.shareDialog.ungrouped");
  if (raw.toLowerCase() === "default") return t("aliasesSec.rows.defaultGroup");
  return raw;
}

function handleOpenDrawer() {
  if (!targetAlias.value) return;
  emit("update:shareOpen", false);
  emit("open-inbox-drawer", targetAlias.value);
}
</script>

<style scoped>
.tabular-nums {
  font-variant-numeric: tabular-nums lining-nums;
}

.share-dialog-body {
  display: grid;
  gap: 14px;
}

.share-dialog-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: 12px;
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle));
}

.share-dialog-time {
  color: var(--text-secondary);
  font-size: 12px;
}

.share-dialog-hint {
  margin: 0;
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.55;
}

.share-action-cards {
  display: grid;
  gap: 10px;
}

.share-action-card {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  border-radius: 12px;
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle));
}

.share-action-card__info {
  display: grid;
  gap: 4px;
  min-width: 200px;
  flex: 1 1 240px;
}

.share-action-card__info strong {
  font-size: 13px;
  color: var(--text);
}

.share-action-card__info small {
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.5;
}

.share-action-card__btns {
  display: flex;
  align-items: center;
  gap: 8px;
}
</style>
