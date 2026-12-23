<template>
  <el-dialog
    v-model="dialogState.open"
    :title="t('community.dialogTitle')"
    class="lg-dialog-surface lg-tier-3 community-dialog"
    width="min(680px, calc(100vw - 24px))"
    top="7vh"
    append-to-body
    destroy-on-close
  >
    <div class="community-dialog__body">
      <p class="community-dialog__lead">{{ t("community.dialogSubtitle") }}</p>

      <div class="community-dialog__highlights" role="list">
        <span class="lg-badge lg-badge--info" role="listitem">{{ t("community.perkReleases") }}</span>
        <span class="lg-badge lg-badge--ok" role="listitem">{{ t("community.perkScripts") }}</span>
        <span class="lg-badge lg-badge--warn" role="listitem">{{ t("community.perkSupport") }}</span>
      </div>

      <div class="community-dialog__grid">
        <article
          v-if="community.qq.enabled"
          class="community-channel-card community-channel-card--qq lg-crystal-subrow"
        >
          <div class="community-channel-card__head">
            <span class="community-channel-card__icon community-channel-card__icon--qq" aria-hidden="true">
              <svg viewBox="0 0 24 24" width="18" height="18" fill="none">
                <path
                  d="M12 2.75c-3.55 0-6.25 2.55-6.25 6.45 0 .72.1 1.44.28 2.12-.88.95-1.58 2.26-1.78 3.65-.13.93.36 1.56 1.07 1.38.52-.13 1.03-.66 1.41-1.26.44 1.24 1.28 2.28 2.38 2.9-.74.45-1.26 1.02-1.26 1.58 0 .88 1.5 1.43 3.23 1.43.46 0 .74-.05.92-.12.18.07.46.12.92.12 1.73 0 3.23-.55 3.23-1.43 0-.56-.52-1.13-1.26-1.58 1.1-.62 1.94-1.66 2.38-2.9.38.6.89 1.13 1.41 1.26.71.18 1.2-.45 1.07-1.38-.2-1.39-.9-2.7-1.78-3.65.18-.68.28-1.4.28-2.12 0-3.9-2.7-6.45-6.25-6.45Z"
                  fill="currentColor"
                />
              </svg>
            </span>
            <div class="community-channel-card__titles">
              <strong>{{ t("community.qqTitle") }}</strong>
              <span class="lg-tabular">{{ community.qq.number }}</span>
            </div>
          </div>

          <div v-if="qqQr" class="community-qr-frame" :aria-label="t('community.qqQrAria')">
            <svg
              class="community-qr-svg"
              :viewBox="qqQr.viewBox"
              role="img"
              :aria-label="t('community.qqQrAria')"
              shape-rendering="crispEdges"
            >
              <rect width="100%" height="100%" fill="#ffffff" />
              <path :d="qqQr.path" fill="#0f172a" />
            </svg>
          </div>
          <p class="community-channel-card__scan">{{ t("community.qqScanHint") }}</p>

          <div class="community-channel-card__actions">
            <a
              class="community-btn community-btn--qq lg-motion-press"
              :href="community.qq.url"
              target="_blank"
              rel="noopener noreferrer"
            >
              <span>{{ t("community.joinQqNow") }}</span>
              <span aria-hidden="true">↗</span>
            </a>
            <button
              type="button"
              class="community-btn community-btn--ghost lg-motion-press"
              @click="copyValue(community.qq.number, t('community.qqCopied'))"
            >
              {{ t("community.copyQqNumber") }}
            </button>
          </div>
        </article>

        <article
          v-if="community.telegram.enabled"
          class="community-channel-card community-channel-card--tg lg-crystal-subrow"
        >
          <div class="community-channel-card__head">
            <span class="community-channel-card__icon community-channel-card__icon--tg" aria-hidden="true">
              <svg viewBox="0 0 24 24" width="18" height="18" fill="none">
                <path
                  d="M21.2 4.35a.9.9 0 0 0-1.02-.17L3.32 10.9a.9.9 0 0 0 .06 1.69l4.23 1.4 1.58 4.9a.9.9 0 0 0 1.5.36l2.33-2.32 4.44 3.24a.9.9 0 0 0 1.4-.54l2.72-14.3a.9.9 0 0 0-.38-.98ZM9.65 13.7l8.2-5.4-6.38 6.8-.24 2.55-1.15-3.55-3.13-1.03 2.7.63Z"
                  fill="currentColor"
                />
              </svg>
            </span>
            <div class="community-channel-card__titles">
              <strong>{{ t("community.tgTitle") }}</strong>
              <span class="community-channel-card__handle">{{ community.telegram.handle }}</span>
            </div>
          </div>

          <div v-if="tgQr" class="community-qr-frame" :aria-label="t('community.tgQrAria')">
            <svg
              class="community-qr-svg"
              :viewBox="tgQr.viewBox"
              role="img"
              :aria-label="t('community.tgQrAria')"
              shape-rendering="crispEdges"
            >
              <rect width="100%" height="100%" fill="#ffffff" />
              <path :d="tgQr.path" fill="#0f172a" />
            </svg>
          </div>
          <p class="community-channel-card__scan">{{ t("community.tgScanHint") }}</p>

          <div class="community-channel-card__actions">
            <a
              class="community-btn community-btn--tg lg-motion-press"
              :href="community.telegram.url"
              target="_blank"
              rel="noopener noreferrer"
            >
              <span>{{ t("community.joinTgNow") }}</span>
              <span aria-hidden="true">↗</span>
            </a>
            <button
              type="button"
              class="community-btn community-btn--ghost lg-motion-press"
              @click="copyValue(community.telegram.url, t('community.tgCopied'))"
            >
              {{ t("community.copyTgLink") }}
            </button>
          </div>
        </article>
      </div>

      <div v-if="dialogState.diagnosticText" class="community-diag-box lg-crystal-subrow">
        <div class="community-diag-box__head">
          <span>{{ t("community.diagReadyTitle") }}</span>
          <button
            type="button"
            class="community-btn community-btn--ghost community-btn--xs lg-motion-press"
            @click="copyValue(dialogState.diagnosticText, t('community.diagCopied'))"
          >
            {{ t("community.copyDiag") }}
          </button>
        </div>
        <pre class="community-diag-box__pre">{{ dialogState.diagnosticText }}</pre>
      </div>
    </div>
  </el-dialog>
</template>

<script setup>
import { ElMessage } from "element-plus";
import { computed } from "vue";
import { getCommunityConfig } from "../../config/community.js";
import { useCommunityDialog } from "../../composables/useCommunityDialog.js";
import { useI18n } from "../../i18n/index.js";
import { copyText } from "../../utils/clipboard.js";
import { buildQrSvgData } from "../../utils/qrSvg.js";

defineOptions({ name: "CommunityDialog" });

const { t } = useI18n();
const { state: dialogState } = useCommunityDialog();
const community = computed(() => getCommunityConfig());
const qqQr = computed(() => (community.value.qq.url ? buildQrSvgData(community.value.qq.url) : null));
const tgQr = computed(() => (community.value.telegram.url ? buildQrSvgData(community.value.telegram.url) : null));

async function copyValue(value, successMsg) {
  if (!value) return;
  const ok = await copyText(value);
  if (ok) {
    ElMessage.success(successMsg);
  } else {
    ElMessage.warning(t("community.copyFailed"));
  }
}
</script>

<style scoped>
.community-dialog__body {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.community-dialog__lead {
  margin: 0;
  font-size: 13.5px;
  line-height: 1.55;
  color: var(--lg-text-body, var(--text-secondary));
}

.community-dialog__highlights {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.community-dialog__grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px;
}

.community-channel-card {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  padding: 16px;
  border-radius: 16px;
  border: 1px solid var(--lg-row-border, var(--border));
}

.community-channel-card__head {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 10px;
}

.community-channel-card__icon {
  flex: 0 0 auto;
  width: 34px;
  height: 34px;
  border-radius: 10px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

.community-channel-card__icon--qq {
  background: rgba(18, 150, 219, 0.14);
  color: #0284c7;
}

.community-channel-card__icon--tg {
  background: rgba(34, 158, 217, 0.14);
  color: #0ea5e9;
}

.community-channel-card__titles {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.community-channel-card__titles strong {
  font-size: 14px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}

.community-channel-card__titles span {
  font-size: 12px;
  color: var(--lg-text-subtle, var(--text-secondary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.community-qr-frame {
  width: 164px;
  height: 164px;
  padding: 8px;
  border-radius: 14px;
  background: #ffffff;
  border: 1px solid rgba(15, 23, 42, 0.10);
  box-shadow: 0 6px 18px rgba(15, 23, 42, 0.08);
}

.community-qr-svg {
  display: block;
  width: 100%;
  height: 100%;
}

.community-channel-card__scan {
  margin: 0;
  font-size: 12px;
  color: var(--lg-text-subtle, var(--text-secondary));
  text-align: center;
}

.community-channel-card__actions {
  width: 100%;
  display: grid;
  grid-template-columns: 1fr;
  gap: 8px;
}

.community-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  min-height: 36px;
  padding: 0 12px;
  border-radius: 10px;
  font-size: 13px;
  font-weight: 600;
  text-decoration: none;
  cursor: pointer;
  border: 1px solid transparent;
}

.community-btn--qq {
  background: linear-gradient(135deg, #007aff 0%, #0284c7 100%);
  color: #ffffff;
  box-shadow: 0 4px 12px rgba(2, 132, 199, 0.24);
}

.community-btn--tg {
  background: linear-gradient(135deg, #229ed9 0%, #0ea5e9 100%);
  color: #ffffff;
  box-shadow: 0 4px 12px rgba(14, 165, 233, 0.24);
}

.community-btn--qq:hover,
.community-btn--tg:hover {
  filter: brightness(1.06);
}

.community-btn--ghost {
  background: rgba(255, 255, 255, 0.56);
  border-color: rgba(15, 23, 42, 0.14);
  color: var(--lg-text-strong, var(--text));
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.72);
}

.community-btn--ghost:hover {
  background: rgba(255, 255, 255, 0.78);
  border-color: rgba(15, 23, 42, 0.22);
}

.community-btn--xs {
  min-height: 28px;
  padding: 0 10px;
  font-size: 12px;
}

.community-diag-box {
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--lg-row-border, var(--border));
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.community-diag-box__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--lg-text-strong, var(--text));
}

.community-diag-box__pre {
  margin: 0;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--lg-row-bg);
  border: 1px solid var(--lg-row-border);
  font-size: 11.5px;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-all;
  color: var(--lg-text-body, var(--text-secondary));
}

@media (max-width: 600px) {
  .community-dialog__grid {
    grid-template-columns: 1fr;
  }
}
</style>

<style>
html:is(.dark, [data-theme="dark"]) .community-channel-card__icon--qq {
  background: rgba(56, 189, 248, 0.20);
  color: #7dd3fc;
}

html:is(.dark, [data-theme="dark"]) .community-channel-card__icon--tg {
  background: rgba(56, 189, 248, 0.22);
  color: #38bdf8;
}

html:is(.dark, [data-theme="dark"]) .community-btn--ghost {
  background: rgba(148, 163, 184, 0.12);
  border-color: rgba(148, 197, 255, 0.22);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.10);
}

html:is(.dark, [data-theme="dark"]) .community-btn--ghost:hover {
  background: rgba(148, 163, 184, 0.22);
  border-color: rgba(148, 197, 255, 0.34);
}
</style>
