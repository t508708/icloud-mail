<template>
  <div class="pool-api-stack">
    <PoolIntentStatsCard />

    <aside class="pool-community-card lg-crystal-panel lg-conic-rim" :aria-label="t('community.apiGuideTitle')">
      <div class="pool-community-card__copy">
        <strong>{{ t("community.apiGuideTitle") }}</strong>
        <p>{{ t("community.apiGuideDesc") }}</p>
      </div>
      <div class="pool-community-card__actions">
        <a
          class="pool-community-pill pool-community-pill--qq lg-motion-press"
          :href="community.qq.url"
          target="_blank"
          rel="noopener noreferrer"
        >
          <span class="lg-tabular">QQ {{ community.qq.number }}</span>
          <span aria-hidden="true">↗</span>
        </a>
        <a
          class="pool-community-pill pool-community-pill--tg lg-motion-press"
          :href="community.telegram.url"
          target="_blank"
          rel="noopener noreferrer"
        >
          <span>Telegram</span>
          <span aria-hidden="true">↗</span>
        </a>
        <button
          type="button"
          class="pool-community-pill pool-community-pill--ghost lg-motion-press"
          @click="openCommunityDialog({ source: 'api-guide' })"
        >
          {{ t("community.loginScanBtn") }}
        </button>
      </div>
    </aside>

    <div class="pool-api lg-crystal-panel lg-conic-rim">
      <h3>{{ t("poolSec.apiGuide.step1Title") }}</h3>
      <p>{{ t("poolSec.apiGuide.step1Desc") }}</p>
      <pre class="lg-crystal-subrow">{{ claimExample }}</pre>

      <h3>{{ t("poolSec.apiGuide.step2Title") }}</h3>
      <pre class="lg-crystal-subrow">{{ codeExample }}</pre>
      <p>{{ t("poolSec.apiGuide.step2Desc") }}</p>

      <h3>{{ t("poolSec.apiGuide.step3Title") }}</h3>
      <pre class="lg-crystal-subrow">{{ t("poolSec.apiGuide.step3Pre") }}</pre>
      <p>{{ t("poolSec.apiGuide.step3Desc") }}</p>

      <h3>{{ t("poolSec.apiGuide.step4Title") }}</h3>
      <pre class="lg-crystal-subrow">GET /api/v1/otp
Authorization: Bearer MAILBOX_API_KEY

POST /oauth2/v2.0/token
Content-Type: application/x-www-form-urlencoded
grant_type=refresh_token&amp;client_id=CLIENT_ID&amp;refresh_token=REFRESH_TOKEN</pre>
      <p>{{ t("poolSec.apiGuide.step4Desc") }}</p>
    </div>
  </div>
</template>

<script setup>
import { computed } from "vue";
import { useCommunityDialog } from "../../composables/useCommunityDialog.js";
import { getCommunityConfig } from "../../config/community.js";
import { useI18n } from "../../i18n/index.js";
import { buildClaimExample, buildCodeExample } from "../../composables/pool/usePoolHelpers.js";
import PoolIntentStatsCard from "./PoolIntentStatsCard.vue";

const { t } = useI18n();
const { openCommunityDialog } = useCommunityDialog();
const community = getCommunityConfig();
const claimExample = computed(() => buildClaimExample(location.origin));
const codeExample = computed(() => buildCodeExample(location.origin));
</script>

<style scoped>
.pool-api-stack {
  max-width: 960px;
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.pool-api {
  padding: 20px 24px;
  border-radius: var(--lg-radius-md, 16px);
  line-height: 1.8;
}
.pool-api h3 {
  margin: 24px 0 8px;
}
.pool-api h3:first-child {
  margin-top: 0;
}
.pool-api pre {
  padding: 18px;
  border-radius: 12px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 13px;
}
.pool-community-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px 16px;
  padding: 14px 18px;
  border-radius: var(--lg-radius-md, 16px);
}
.pool-community-card__copy {
  flex: 1 1 300px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.pool-community-card__copy strong {
  font-size: 14px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.pool-community-card__copy p {
  margin: 0;
  font-size: 12.5px;
  line-height: 1.5;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.pool-community-card__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.pool-community-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-height: 32px;
  padding: 0 12px;
  border-radius: 999px;
  font-size: 12.5px;
  font-weight: 650;
  text-decoration: none;
  white-space: nowrap;
  cursor: pointer;
  border: 1px solid transparent;
}
.pool-community-pill--qq {
  background: linear-gradient(135deg, #007aff 0%, #0284c7 100%);
  color: #ffffff;
}
.pool-community-pill--tg {
  background: linear-gradient(135deg, #229ed9 0%, #0ea5e9 100%);
  color: #ffffff;
}
.pool-community-pill--ghost {
  background: var(--lg-chip-glass-bg, var(--lg-row-bg));
  border-color: var(--lg-chip-glass-rim, var(--lg-row-border));
  color: var(--lg-text-strong, var(--text));
}
.pool-community-pill:hover {
  filter: brightness(1.06);
}
</style>
