<template>
  <section
    class="intent-card lg-crystal-card lg-conic-rim lg-tabular-nums"
    :aria-label="t('poolSec.intentCard.sectionAria')"
  >
    <header class="intent-card__header">
      <div>
        <div class="intent-card__eyebrow">
          <span class="intent-pill intent-pill--primary">{{ t("poolSec.intentCard.eyebrowPill") }}</span>
          <code class="intent-endpoint lg-crystal-subrow">POST /api/v1/pool/intents</code>
        </div>
        <h3 class="intent-card__title">{{ t("poolSec.intentCard.title") }}</h3>
        <p class="intent-card__desc">
          {{ t("poolSec.intentCard.desc") }}
        </p>
      </div>
      <div v-if="canViewIntentStats" class="intent-card__actions">
        <el-button size="small" :loading="loading" @click="loadIntentStats">
          {{ t("poolSec.intentCard.refreshStats") }}
        </el-button>
      </div>
    </header>

    <div v-if="canViewIntentStats" class="intent-stats-section">
      <RequestAlert
        v-if="statsError"
        :error="statsError"
        closable
        @close="statsError = null"
      />

      <div class="intent-kpi-strip" :aria-busy="isInitialLoading ? 'true' : undefined">
        <template v-if="hasRichSummary">
          <div class="intent-kpi-item lg-crystal-subrow">
            <span class="intent-kpi-label">{{ t("poolSec.intentCard.kpiReadyTitle") }}</span>
            <strong class="intent-kpi-value">{{ isInitialLoading ? "—" : fmtNum(stats.summary.poolAvailable) }}</strong>
            <span class="intent-kpi-sub">
              {{
                isInitialLoading
                  ? t("poolSec.intentCard.loadingSub")
                  : t("poolSec.intentCard.kpiReadySub", {
                      c24: fmtNum(stats.summary.claims24h),
                      c30: fmtNum(stats.summary.claims30d),
                    })
              }}
            </span>
          </div>
          <div class="intent-kpi-item lg-crystal-subrow">
            <span class="intent-kpi-label">{{ t("poolSec.intentCard.kpiOtpTitle") }}</span>
            <div class="intent-kpi-value-row">
              <strong class="intent-kpi-value">{{ isInitialLoading ? "—" : fmtNum(stats.summary.otp24h) }}</strong>
              <small v-if="!isInitialLoading" class="intent-kpi-unit">{{ t("poolSec.intentCard.kpiOtpUnit") }}</small>
            </div>
            <span class="intent-kpi-sub">
              {{
                isInitialLoading
                  ? t("poolSec.intentCard.loadingSub")
                  : t("poolSec.intentCard.kpiMailSub", {
                      m24: fmtNum(stats.summary.messages24h),
                      otpAll: fmtNum(stats.summary.otpAllTime),
                    })
              }}
            </span>
          </div>
          <div class="intent-kpi-item lg-crystal-subrow">
            <span class="intent-kpi-label">{{ t("poolSec.intentCard.kpiIntentTitle") }}</span>
            <strong class="intent-kpi-value" :class="{ 'is-ready': !isInitialLoading && stats.totalRequests === 0 }">
              {{
                isInitialLoading
                  ? "—"
                  : stats.totalRequests > 0
                    ? stats.hitRateText
                    : t("poolSec.intentCard.intentReadyStatus")
              }}
            </strong>
            <span class="intent-kpi-sub">
              {{
                isInitialLoading
                  ? t("poolSec.intentCard.loadingSub")
                  : stats.totalRequests > 0
                    ? t("poolSec.intentCard.kpiIntentActiveSub", {
                        total: fmtNum(stats.totalRequests),
                        fulfilled: fmtNum(stats.fulfilledCount),
                        avg: stats.avgFulfillText,
                      })
                    : t("poolSec.intentCard.intentReadySub")
              }}
            </span>
          </div>
        </template>
        <template v-else>
          <div class="intent-kpi-item lg-crystal-subrow">
            <span class="intent-kpi-label">{{ t("poolSec.intentCard.metricTotal") }}</span>
            <strong class="intent-kpi-value">{{ isInitialLoading ? "—" : fmtNum(stats.totalRequests) }}</strong>
            <span class="intent-kpi-sub">{{ t("poolSec.intentCard.metricTotalSub") }}</span>
          </div>
          <div class="intent-kpi-item lg-crystal-subrow">
            <span class="intent-kpi-label">{{ t("poolSec.intentCard.metricHitRate") }}</span>
            <strong class="intent-kpi-value">
              {{ !isInitialLoading && stats.totalRequests > 0 ? stats.hitRateText : "—" }}
            </strong>
            <span class="intent-kpi-sub">
              {{
                isInitialLoading
                  ? t("poolSec.intentCard.loadingSub")
                  : t("poolSec.intentCard.fulfilledSub", { count: fmtNum(stats.fulfilledCount) })
              }}
            </span>
          </div>
          <div class="intent-kpi-item lg-crystal-subrow">
            <span class="intent-kpi-label">{{ t("poolSec.intentCard.metricLatency") }}</span>
            <strong class="intent-kpi-value">{{ isInitialLoading ? "—" : stats.avgFulfillText }}</strong>
            <span v-if="!isInitialLoading && stats.waitingCount > 0" class="intent-kpi-sub">
              {{ t("poolSec.intentCard.waitingSub", { count: fmtNum(stats.waitingCount) }) }}
            </span>
          </div>
        </template>
      </div>

      <p v-if="!isInitialLoading && stats.unready" class="intent-zero-hint lg-crystal-subrow">
        {{ t("poolSec.intentCard.zeroUnready") }}
      </p>
      <p
        v-else-if="!isInitialLoading && stats.totalRequests === 0 && hasRichSummary && stats.summary.claimsAllTime > 0"
        class="intent-zero-hint intent-info-hint lg-crystal-subrow"
      >
        {{
          t("poolSec.intentCard.standardPoolHint", {
            claims: fmtNum(stats.summary.claimsAllTime),
            otp24h: fmtNum(stats.summary.otp24h),
          })
        }}
      </p>
      <p v-else-if="!isInitialLoading && isZeroStats" class="intent-zero-hint lg-crystal-subrow">
        {{ t("poolSec.intentCard.zeroEmpty") }}
      </p>

      <div class="intent-service-grid" role="list" :aria-label="t('poolSec.intentCard.serviceGridAria')">
        <button
          v-for="item in serviceBoard"
          :key="item.service"
          type="button"
          class="intent-service-tile lg-crystal-subrow"
          :class="{
            'is-selected': selectedService === item.service,
            'is-standard-active': !isInitialLoading && isStandardActiveTile(item),
          }"
          :aria-pressed="selectedService === item.service"
          @click="selectServicePreset(item.service)"
        >
          <div class="intent-service-tile__top">
            <span class="intent-service-tile__name">{{ item.label }}</span>
            <span v-if="isInitialLoading" class="intent-service-tile__count">—</span>
            <span v-else-if="item.totalRequests > 0" class="intent-service-tile__count intent-service-tile__count--intent">
              {{ t("poolSec.intentCard.serviceCount", { count: fmtNum(item.totalRequests) }) }}
            </span>
            <span v-else-if="isStandardActiveTile(item)" class="intent-service-tile__source intent-service-tile__source--pool">
              {{ t("poolSec.intentCard.sourceStandardPool") }}
            </span>
            <span v-else class="intent-service-tile__source">
              {{ t("poolSec.intentCard.sourcePresetReady") }}
            </span>
          </div>
          <div class="intent-service-tile__badges">
            <template v-if="isInitialLoading">
              <span class="intent-badge intent-badge--neutral">{{ t("poolSec.intentCard.loadingSub") }}</span>
            </template>
            <template v-else-if="item.totalRequests > 0">
              <span class="intent-badge" :class="hitRateBadgeClass(item)">
                {{ t("poolSec.intentCard.badgeHitRate", { rate: item.hitRateText }) }}
              </span>
              <span class="intent-badge intent-badge--neutral">
                {{ t("poolSec.intentCard.badgeLatency", { time: item.avgFulfillText }) }}
              </span>
              <span v-if="item.otp24h > 0" class="intent-badge intent-badge--pool">
                {{ t("poolSec.intentCard.badgeOtp24h", { count: fmtNum(item.otp24h) }) }}
              </span>
            </template>
            <template v-else-if="isStandardActiveTile(item)">
              <span v-if="item.otp24h > 0" class="intent-badge intent-badge--ok">
                {{ t("poolSec.intentCard.badgeOtp24h", { count: fmtNum(item.otp24h) }) }}
              </span>
              <span v-else-if="item.otpAllTime > 0" class="intent-badge intent-badge--ok">
                {{ t("poolSec.intentCard.badgeOtpAll", { count: fmtNum(item.otpAllTime) }) }}
              </span>
              <span v-if="item.standardClaims30d > 0" class="intent-badge intent-badge--pool">
                {{ t("poolSec.intentCard.badgeClaims30d", { count: fmtNum(item.standardClaims30d) }) }}
              </span>
              <span v-else-if="item.standardClaims > 0" class="intent-badge intent-badge--pool">
                {{ t("poolSec.intentCard.badgeClaimsAll", { count: fmtNum(item.standardClaims) }) }}
              </span>
              <span v-if="item.otp24h === 0 && item.otpAllTime === 0 && item.standardClaims === 0 && item.messages24h > 0" class="intent-badge intent-badge--pool">
                {{ t("poolSec.intentCard.badgeMail24h", { count: fmtNum(item.messages24h) }) }}
              </span>
            </template>
            <template v-else>
              <span class="intent-badge intent-badge--idle">
                {{ t("poolSec.intentCard.presetActionHint") }}
              </span>
            </template>
          </div>
        </button>
      </div>
    </div>

    <p v-else class="intent-rbac-note lg-crystal-subrow">
      {{ t("poolSec.intentCard.rbacNote") }}
    </p>

    <div class="intent-builder">
      <div class="intent-controls-grid">
        <label class="intent-field">
          <span class="intent-field__label">{{ t("poolSec.intentCard.serviceLabel") }}</span>
          <el-select v-model="selectedService" size="small" class="intent-field__control">
            <el-option
              v-for="preset in localizedPresets"
              :key="preset.key"
              :label="preset.label"
              :value="preset.key"
            />
          </el-select>
        </label>

        <div class="intent-field">
          <span class="intent-field__label">{{ t("poolSec.intentCard.waitSecondsLabel") }}</span>
          <div class="intent-wait-row">
            <el-input-number
              v-model="waitSeconds"
              size="small"
              :min="0"
              :max="15"
              :step="1"
              controls-position="right"
            />
            <div class="intent-wait-presets">
              <button
                v-for="sec in WAIT_QUICK_OPTIONS"
                :key="sec"
                type="button"
                class="intent-chip-btn lg-crystal-subrow"
                :class="{ 'is-active': waitSeconds === sec }"
                @click="waitSeconds = sec"
              >
                {{ sec === 0 ? t("poolSec.intentCard.waitAsyncChip") : `${sec}s` }}
              </button>
            </div>
          </div>
        </div>

        <label class="intent-field">
          <span class="intent-field__label" :title="t('poolSec.intentCard.ttlTitle')">
            {{ t("poolSec.intentCard.ttlLabel") }}
          </span>
          <el-select v-model="ttlSeconds" size="small" class="intent-field__control">
            <el-option :value="180" :label="t('poolSec.intentCard.ttl180')" />
            <el-option :value="300" :label="t('poolSec.intentCard.ttl300')" />
            <el-option :value="600" :label="t('poolSec.intentCard.ttl600')" />
            <el-option :value="1800" :label="t('poolSec.intentCard.ttl1800')" />
          </el-select>
        </label>

        <div class="intent-field intent-field--switch">
          <span class="intent-field__label">{{ t("poolSec.intentCard.autoReleaseLabel") }}</span>
          <div class="intent-switch-row">
            <el-switch v-model="autoRelease" />
            <span class="intent-switch-text">
              {{
                autoRelease
                  ? t("poolSec.intentCard.autoReleaseOnText")
                  : t("poolSec.intentCard.autoReleaseOffText")
              }}
            </span>
          </div>
        </div>
      </div>

      <div v-if="selectedService === 'custom'" class="intent-custom-row">
        <label class="intent-field">
          <span class="intent-field__label">{{ t("poolSec.intentCard.senderDomainLabel") }}</span>
          <el-input
            v-model="customSenderDomain"
            size="small"
            maxlength="120"
            :placeholder="t('poolSec.intentCard.senderDomainPlaceholder')"
          />
          <div class="intent-wait-presets">
            <button
              v-for="domainItem in CUSTOM_DOMAIN_QUICK_HINTS"
              :key="domainItem"
              type="button"
              class="intent-chip-btn"
              :class="{ 'is-active': customSenderDomain === domainItem }"
              @click="customSenderDomain = domainItem"
            >
              {{ domainItem }}
            </button>
          </div>
        </label>
        <label class="intent-field">
          <span class="intent-field__label">{{ t("poolSec.intentCard.subjectKeywordLabel") }}</span>
          <el-input
            v-model="customSubjectKeyword"
            size="small"
            maxlength="120"
            :placeholder="t('poolSec.intentCard.subjectKeywordPlaceholder')"
          />
        </label>
      </div>

      <div class="intent-code-panel lg-crystal-subrow">
        <div class="intent-code-toolbar">
          <div class="intent-lang-tabs" role="tablist" :aria-label="t('poolSec.intentCard.langTabsAria')">
            <button
              v-for="langItem in INTENT_SNIPPET_LANGUAGES"
              :key="langItem.key"
              type="button"
              role="tab"
              class="intent-lang-btn"
              :class="{ 'is-active': selectedLang === langItem.key }"
              :aria-selected="selectedLang === langItem.key"
              @click="selectedLang = langItem.key"
            >
              {{ langItem.label }}
            </button>
          </div>
          <el-button size="small" type="primary" plain @click="handleCopySnippet">
            {{ t("poolSec.intentCard.copyLangBtn", { lang: currentLangLabel }) }}
          </el-button>
        </div>
        <pre class="intent-code-pre"><code>{{ generatedSnippet }}</code></pre>
      </div>
    </div>
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { ElMessage } from "element-plus";
import {
  INTENT_SERVICE_PRESETS,
  INTENT_SNIPPET_LANGUAGES,
  buildIntentApiSnippet,
  buildIntentServiceScoreboard,
  getPoolIntentStats,
  normalizePoolIntentStats,
  resolveIntentServiceTarget,
} from "../../api/admin.js";
import RequestAlert from "../RequestAlert.vue";
import { useAuth } from "../../stores/auth.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { copyText } from "../../utils/clipboard.js";
import * as i18nMod from "../../i18n/index.js";
import * as formatMod from "../../utils/format.js";
import * as snippetMod from "../../utils/poolIntentSnippets.js";

const { t, locale } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
        locale: { value: "zh-CN" },
      };

const fmtNum = (val) =>
  typeof formatMod !== "undefined" && typeof formatMod.formatNumber === "function"
    ? formatMod.formatNumber(val)
    : String(val ?? 0);

const WAIT_QUICK_OPTIONS = [0, 5, 10, 15];
const CUSTOM_DOMAIN_QUICK_HINTS = ["deepseek.com", "microsoft.com", "tiktok.com"];

const auth = useAuth();
const canViewIntentStats = computed(
  () => auth.canAccount(0, "view") || auth.canAccount(0, "manage_keys"),
);

const loading = ref(false);
const hasLoadedOnce = ref(false);
const statsError = ref(null);
const stats = ref(normalizePoolIntentStats(null));

const selectedLang = ref("curl");
const selectedService = ref("chatgpt");
const waitSeconds = ref(10);
const ttlSeconds = ref(300);
const autoRelease = ref(true);
const customSenderDomain = ref("example.com");
const customSubjectKeyword = ref("code");

const statsGate = createLatestRequestGate();
let alive = true;
let statsAbortCtrl = null;

const localizedPresets = computed(() =>
  typeof snippetMod !== "undefined" && typeof snippetMod.getLocalizedIntentServicePresets === "function"
    ? snippetMod.getLocalizedIntentServicePresets(locale.value)
    : INTENT_SERVICE_PRESETS,
);

const serviceBoard = computed(() => buildIntentServiceScoreboard(stats.value));
const hasRichSummary = computed(() => Boolean(stats.value?.summary?.hasSummary));
const isInitialLoading = computed(() => canViewIntentStats.value && !hasLoadedOnce.value);
const isZeroStats = computed(
  () => Boolean(stats.value.unready) || Number(stats.value.totalRequests) <= 0,
);

function isStandardActiveTile(item) {
  if (!item || item.totalRequests > 0) return false;
  return item.standardClaims > 0 || item.otpAllTime > 0 || item.messages24h > 0;
}

const currentLangLabel = computed(
  () =>
    INTENT_SNIPPET_LANGUAGES.find((item) => item.key === selectedLang.value)?.label || "cURL",
);

const resolvedOrigin = computed(() => globalThis.location?.origin || "https://mail.example.com");

const generatedSnippet = computed(() => {
  void locale.value;
  return buildIntentApiSnippet({
    lang: selectedLang.value,
    baseUrl: resolvedOrigin.value,
    service: selectedService.value,
    waitSeconds: waitSeconds.value,
    ttlSeconds: ttlSeconds.value,
    autoRelease: autoRelease.value,
    senderDomain: selectedService.value === "custom" ? customSenderDomain.value : "",
    subjectKeyword: selectedService.value === "custom" ? customSubjectKeyword.value : "",
  });
});

function selectServicePreset(serviceKey) {
  const target = resolveIntentServiceTarget({ service: serviceKey });
  selectedService.value = target.service;
  if (!target.isBuiltin && target.senderDomain) {
    customSenderDomain.value = target.senderDomain;
  }
}

function hitRateBadgeClass(item) {
  if (isInitialLoading.value) return "intent-badge--neutral";
  if (!item || item.totalRequests <= 0) return "intent-badge--idle";
  if (item.hitRate >= 80) return "intent-badge--ok";
  if (item.hitRate >= 50) return "intent-badge--warn";
  return "intent-badge--low";
}

async function loadIntentStats() {
  if (!alive || !canViewIntentStats.value) {
    return null;
  }
  statsAbortCtrl?.abort();
  const ctrl = new AbortController();
  statsAbortCtrl = ctrl;
  const ticket = statsGate.begin("pool-intent-stats");
  loading.value = true;
  statsError.value = null;

  try {
    const result = await getPoolIntentStats({}, { signal: ctrl.signal });
    if (!alive || ctrl.signal.aborted || !statsGate.isCurrent(ticket)) {
      return null;
    }
    stats.value = result;
    hasLoadedOnce.value = true;
    return result;
  } catch (err) {
    if (!alive || ctrl.signal.aborted || err?.name === "AbortError") {
      return null;
    }
    if (statsGate.isCurrent(ticket)) {
      statsError.value = err;
      hasLoadedOnce.value = true;
    }
    return null;
  } finally {
    if (alive && statsGate.isCurrent(ticket)) {
      loading.value = false;
    }
  }
}

async function handleCopySnippet() {
  const ok = await copyText(generatedSnippet.value);
  if (!alive) return;
  if (ok) {
    ElMessage.success(t("poolSec.intentCard.copiedLangMsg", { lang: currentLangLabel.value }));
  } else {
    ElMessage.warning(t("poolSec.intentCard.copyManualWarn"));
  }
}

watch(canViewIntentStats, (allowed, prevAllowed) => {
  if (!alive) return;
  if (allowed && !prevAllowed) {
    void loadIntentStats();
  } else if (!allowed) {
    statsAbortCtrl?.abort();
    statsAbortCtrl = null;
    statsGate.invalidate();
    loading.value = false;
  }
});

onMounted(() => {
  if (canViewIntentStats.value) {
    void loadIntentStats();
  }
});

onBeforeUnmount(() => {
  alive = false;
  statsGate.deactivate();
  statsAbortCtrl?.abort();
  statsAbortCtrl = null;
});
</script>

<style scoped>
.intent-card {
  padding: 20px;
  margin-bottom: 0;
  border-radius: var(--lg-radius-md, 16px);
  font-variant-numeric: tabular-nums lining-nums;
}

.intent-card__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
}

.intent-card__eyebrow {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 6px;
}

.intent-pill {
  display: inline-flex;
  align-items: center;
  padding: 2px 10px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 600;
  line-height: 18px;
}

.intent-pill--primary {
  color: var(--primary);
  background: var(--primary-soft);
}

.intent-endpoint {
  padding: 2px 8px;
  border-radius: 6px;
  color: var(--text-secondary);
  font-size: 12px;
}

.intent-card__title {
  margin: 0 0 6px;
  font-size: 16px;
  line-height: 1.4;
  color: var(--text);
}

.intent-card__desc {
  margin: 0;
  font-size: 13px;
  line-height: 1.6;
  color: var(--text-secondary);
}

.intent-stats-section {
  margin-top: 16px;
  padding-top: 16px;
  border-top: 1px solid var(--border);
}

.intent-kpi-strip {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
  gap: 10px;
  margin-bottom: 12px;
}

.intent-kpi-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 10px 12px;
  border-radius: 10px;
}

.intent-kpi-label {
  font-size: 12px;
  color: var(--text-muted);
}

.intent-kpi-value-row {
  display: inline-flex;
  align-items: baseline;
  gap: 5px;
}

.intent-kpi-value {
  font-size: 18px;
  line-height: 1.3;
  color: var(--text);
}

.intent-kpi-value.is-ready {
  color: var(--primary);
}

.intent-kpi-unit {
  font-size: 12px;
  color: var(--text-secondary);
}

.intent-kpi-sub {
  font-size: 12px;
  color: var(--text-secondary);
}

.intent-zero-hint,
.intent-rbac-note {
  margin: 10px 0 12px;
  padding: 8px 12px;
  border-radius: 8px;
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.6;
}

.intent-info-hint {
  border-color: color-mix(in srgb, var(--primary) 26%, var(--border));
  background: color-mix(in srgb, var(--primary) 6%, transparent);
  color: var(--text);
}

.intent-service-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(195px, 1fr));
  gap: 10px;
}

.intent-service-tile {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 10px;
  color: var(--text);
  text-align: left;
  cursor: pointer;
  transition: border-color 0.16s ease, background-color 0.16s ease;
}

.intent-service-tile:hover {
  border-color: var(--primary);
  background: var(--row-hover);
}

.intent-service-tile.is-standard-active {
  border-color: color-mix(in srgb, var(--primary) 28%, var(--border));
}

.intent-service-tile.is-selected {
  border-color: var(--primary);
  background: var(--primary-soft);
}

.intent-service-tile:focus-visible,
.intent-chip-btn:focus-visible,
.intent-lang-btn:focus-visible {
  outline: 2px solid var(--focus-ring);
  outline-offset: 2px;
}

.intent-service-tile__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.intent-service-tile__name { font-size: 13px; font-weight: 600; }
.intent-service-tile__count { font-size: 12px; color: var(--text-muted); }
.intent-service-tile__count--intent { color: var(--primary); font-weight: 600; }
.intent-service-tile__source { font-size: 11px; color: var(--text-muted); padding: 1px 6px; border-radius: 999px; border: 1px solid var(--border); white-space: nowrap; }
.intent-service-tile__source--pool { color: var(--primary); border-color: color-mix(in srgb, var(--primary) 30%, var(--border)); background: var(--primary-soft); font-weight: 560; }
.intent-service-tile__badges { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.intent-badge { display: inline-flex; align-items: center; padding: 2px 7px; border-radius: 999px; font-size: 12px; line-height: 16px; font-weight: 500; }
.intent-badge--ok { color: var(--success); background: var(--success-soft); }
.intent-badge--pool { color: var(--primary); background: var(--primary-soft); }
.intent-badge--warn { color: var(--warning); background: var(--warning-soft); }
.intent-badge--low { color: var(--danger); background: var(--danger-soft); }
.intent-badge--idle, .intent-badge--neutral { color: var(--text-secondary); background: transparent; border: 1px solid var(--border); }
.intent-builder { margin-top: 16px; padding-top: 16px; border-top: 1px solid var(--border); }
.intent-controls-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; margin-bottom: 12px; }
.intent-custom-row { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; margin-bottom: 12px; }
.intent-field { display: flex; flex-direction: column; gap: 6px; }
.intent-field__label { font-size: 12px; font-weight: 500; color: var(--text-secondary); }
.intent-field__control { width: 100%; }
.intent-wait-row { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.intent-wait-presets { display: flex; align-items: center; gap: 4px; }
.intent-chip-btn { padding: 3px 8px; border-radius: 6px; color: var(--text-secondary); font-size: 12px; cursor: pointer; }
.intent-chip-btn.is-active { border-color: var(--primary); background: var(--primary-soft); color: var(--primary); font-weight: 600; }
.intent-switch-row { display: flex; align-items: center; gap: 8px; min-height: 28px; }
.intent-switch-text { font-size: 12px; color: var(--text-secondary); line-height: 1.4; }
.intent-code-panel { border-radius: 10px; overflow: hidden; }
.intent-code-toolbar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; padding: 8px 12px; border-bottom: 1px solid var(--border); background: transparent; }
.intent-lang-tabs { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.intent-lang-btn { padding: 4px 10px; border-radius: 6px; border: 1px solid transparent; background: transparent; color: var(--text-secondary); font-size: 12px; font-weight: 500; cursor: pointer; }
.intent-lang-btn.is-active { border-color: var(--primary); background: var(--primary-soft); color: var(--primary); font-weight: 600; }
.intent-code-pre { margin: 0; padding: 16px; background: transparent; white-space: pre-wrap; overflow-wrap: anywhere; font-size: 12.5px; line-height: 1.65; color: var(--text); }
</style>
