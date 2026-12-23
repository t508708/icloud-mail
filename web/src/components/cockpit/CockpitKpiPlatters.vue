<template>
  <div class="cockpit-kpi-grid" :aria-label="t('dashboard.kpiAria')">
    <router-link
      v-liquid-specular
      v-liquid-lens="{ preset: 'card', scale: 74, bezel: 34, specular: 0.45 }"
      :to="{ name: 'accounts' }"
      :data-tone="attentionAccountsTotal > 0 ? 'warn' : 'info'"
      class="lg-surface lg-tier-2 lg-platter-card--shallow lg-conic-rim lg-motion-press lg-sdf-lens lg-sdf-lens--card lg-crystal-card platter-card"
    >
      <div class="platter-card__head">
        <span class="platter-card__icon platter-card__icon--blue" aria-hidden="true"><el-icon><Connection /></el-icon></span>
        <h3>{{ t("dashboard.cardAccountsTitle") }}</h3>
        <span class="platter-card__cta">{{ t("common.view") }} <el-icon aria-hidden="true"><ArrowRight /></el-icon></span>
      </div>
      <div class="platter-card__hero lg-tabular" data-cockpit-primary-metric="accounts-healthy">
        <strong><RollingDigits :value="formatNumber(healthyAccountsCount)" /></strong>
        <span class="platter-card__denom">/ <RollingDigits :value="formatNumber(accounts.total)" /></span>
        <span class="platter-card__unit">{{ t("dashboard.cardAccountsUnit") }}</span>
      </div>
      <dl class="platter-kv lg-tabular">
        <div class="platter-kv__row" data-cockpit-primary-metric="web-keepalive">
          <dt>{{ t("dashboard.cardAccountsWebKeepalive") }}</dt>
          <dd>
            <span v-if="webKeepaliveKnown" class="lg-badge" :class="webKeepaliveBadgeTone">
              <RollingDigits :value="formatNumber(webKeepaliveCount)" /> / <RollingDigits :value="formatNumber(webKeepaliveTotalCount)" />
            </span>
            <span v-else class="lg-badge lg-badge--info">{{ tt("未知", "Unknown") }}</span>
          </dd>
        </div>
        <div class="platter-kv__row">
          <dt>{{ t("dashboard.cardAccountsAttention") }}</dt>
          <dd>
            <span class="lg-badge" :class="attentionAccountsTotal > 0 ? 'lg-badge--warn' : 'lg-badge--ok'">
              <RollingDigits :value="formatNumber(attentionAccountsTotal)" />
            </span>
          </dd>
        </div>
      </dl>
    </router-link>

    <router-link
      v-liquid-specular
      v-liquid-lens="{ preset: 'card', scale: 74, bezel: 34, specular: 0.45 }"
      :to="{ name: 'pool' }"
      data-tone="violet"
      class="lg-surface lg-tier-2 lg-platter-card--shallow lg-conic-rim lg-motion-press lg-sdf-lens lg-sdf-lens--card lg-crystal-card platter-card"
    >
      <div class="platter-card__head">
        <span class="platter-card__icon platter-card__icon--purple" aria-hidden="true"><el-icon><Tickets /></el-icon></span>
        <h3>{{ t("dashboard.cardPoolTitle") }}</h3>
        <span class="platter-card__cta">{{ t("common.view") }} <el-icon aria-hidden="true"><ArrowRight /></el-icon></span>
      </div>
      <div class="platter-card__hero lg-tabular" data-cockpit-primary-metric="pool-available">
        <strong><RollingDigits :value="formatNumber(pool.available)" /></strong>
        <span class="platter-card__denom">/ <RollingDigits :value="formatNumber(poolEnrolledTotal)" /></span>
        <span class="platter-card__unit">{{ t("dashboard.cardPoolUnit") }}</span>
      </div>
      <LiquidCapacityMeter
        :percentage="poolAvailablePercent"
        :tone="poolAvailableTone"
        :label="poolCapacityAriaLabel"
      />
      <dl class="platter-kv lg-tabular">
        <div class="platter-kv__row" data-cockpit-primary-metric="pool-occupied">
          <dt>{{ t("dashboard.cardPoolInUse") }}</dt>
          <dd>
            <strong><RollingDigits :value="formatNumber(poolOccupiedCount)" /></strong>
            <small v-if="pool.leased > 0" class="platter-kv__sub">
              ({{ t("dashboard.cardPoolLeased") }} <RollingDigits :value="formatNumber(pool.leased)" />)
            </small>
            <small v-if="pausedPoolCount > 0" class="platter-kv__sub" data-cockpit-primary-metric="pool-paused">
              · {{ t("dashboard.cardPoolPaused") }} <RollingDigits :value="formatNumber(pausedPoolCount)" />
            </small>
            <small
              v-if="suspendedPoolCount > 0"
              class="platter-kv__sub"
              data-cockpit-primary-metric="pool-suspended"
              :title="tt('所属主号已停用，重新启用主号后自动恢复入池', 'Parent account is disabled; mailboxes return to the pool once re-enabled')"
            >
              · {{ tt("停用冻结 {n}", "{n} frozen", { n: formatNumber(suspendedPoolCount) }) }}
            </small>
          </dd>
        </div>
        <div class="platter-kv__row">
          <dt>{{ t("dashboard.cardPoolEnabledAliases") }}</dt>
          <dd>
            <strong><RollingDigits :value="formatNumber(aliases.enabled)" /></strong>
            <small class="platter-kv__sub">/ <RollingDigits :value="formatNumber(aliases.total)" /></small>
          </dd>
        </div>
      </dl>
    </router-link>

    <article
      v-liquid-specular
      v-liquid-lens="{ preset: 'card', scale: 74, bezel: 34, specular: 0.45 }"
      data-tone="ok"
      class="lg-surface lg-tier-2 lg-platter-card--shallow lg-conic-rim lg-sdf-lens lg-sdf-lens--card lg-crystal-card platter-card"
    >
      <div class="platter-card__head">
        <span class="platter-card__icon platter-card__icon--green" aria-hidden="true"><el-icon><FolderOpened /></el-icon></span>
        <h3>{{ t("dashboard.cardMailTitle") }}</h3>
        <router-link :to="{ name: 'aliases' }" class="platter-card__cta">
          {{ t("common.view") }} <el-icon aria-hidden="true"><ArrowRight /></el-icon>
        </router-link>
      </div>
      <div class="platter-card__hero lg-tabular" data-cockpit-primary-metric="aliases-mail-24h">
        <strong><RollingDigits :value="formatNumber(aliases.with_mail_24h ?? 0)" /></strong>
        <span class="platter-card__unit">{{ t("dashboard.cardMailUnit") }}</span>
      </div>
      <dl class="platter-kv lg-tabular">
        <div class="platter-kv__row" data-cockpit-primary-metric="aliases-with-mail">
          <dt class="platter-kv__term-tip">
            <span>{{ t("dashboard.cardMailWithMailTotal") }}</span>
            <el-tooltip :content="withMailDefinitionTip" placement="top">
              <button
                type="button"
                class="platter-tip-trigger"
                :aria-label="withMailDefinitionTip"
              >?</button>
            </el-tooltip>
          </dt>
          <dd>
            <strong><RollingDigits :value="formatNumber(aliases.with_mail)" /></strong>
            <small class="platter-kv__sub">{{ tt("（含未入池）", "(incl. unpooled)") }}</small>
          </dd>
        </div>
      </dl>
      <div class="platter-card__archive lg-crystal-subrow lg-tabular">
        <LiquidCapacityMeter
          :percentage="archivePercent"
          tone="auto"
          :label="archiveAriaLabel"
        />
        <div class="platter-card__archive-foot">
          <span>{{ archiveFootText }}</span>
          <el-button
            v-if="allowManageAccount"
            size="small"
            :loading="gcLoading"
            :disabled="gcLoading || !allowManageAccount"
            @click="$emit('run-gc')"
          >
            {{ t("dashboard.cardArchiveClean") }}
          </el-button>
        </div>
      </div>
    </article>
  </div>
</template>

<script setup>
import { ArrowRight, Connection, FolderOpened, Tickets } from "@element-plus/icons-vue";
import { computed } from "vue";
import { useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import LiquidCapacityMeter from "../common/LiquidCapacityMeter.vue";
import RollingDigits from "../common/RollingDigits.vue";

const props = defineProps({
  accounts: { type: Object, required: true },
  aliases: { type: Object, required: true },
  pool: { type: Object, required: true },
  archive: { type: Object, required: true },
  gcLoading: { type: Boolean, default: false },
  canManageAccount: { type: Boolean, default: undefined },
  formatBytes: { type: Function, required: true },
  staggerIndex: { type: Number, default: 1 },
});
defineEmits(["run-gc"]);

const auth = useAuth();
const { t, tt, formatNumber } = useI18n();
const allowManageAccount = computed(() =>
  props.canManageAccount !== undefined ? props.canManageAccount : auth.canAccount(0, "manage_account"),
);
const staggerStyle = useLiquidStagger(props.staggerIndex);

const toNonNeg = (val) => Math.max(0, Math.trunc(Number(val) || 0));
const healthyAccountsCount = computed(() => toNonNeg(props.accounts?.imap_healthy));
const enabledOrTotalAccounts = computed(() =>
  toNonNeg(props.accounts?.enabled) || toNonNeg(props.accounts?.total),
);
const webKeepaliveKnown = computed(
  () =>
    (props.accounts?.web_keepalive_ready != null || props.accounts?.web_keepalive_active != null) &&
    (props.accounts?.web_keepalive_total != null || props.accounts?.web_keepalive_enabled != null),
);
const webKeepaliveCount = computed(() =>
  webKeepaliveKnown.value
    ? toNonNeg(props.accounts?.web_keepalive_ready ?? props.accounts?.web_keepalive_active)
    : 0,
);
const webKeepaliveTotalCount = computed(() =>
  webKeepaliveKnown.value
    ? toNonNeg(props.accounts?.web_keepalive_total ?? props.accounts?.web_keepalive_enabled)
    : 0,
);
const webKeepaliveBadgeTone = computed(() => {
  if (!webKeepaliveKnown.value || webKeepaliveTotalCount.value === 0) return "lg-badge--info";
  return webKeepaliveCount.value >= webKeepaliveTotalCount.value ? "lg-badge--ok" : "lg-badge--warn";
});
const laggingAccountsCount = computed(() =>
  Math.max(
    0,
    toNonNeg(props.accounts?.enabled) -
      healthyAccountsCount.value -
      toNonNeg(props.accounts?.imap_auth_paused),
  ),
);
const attentionAccountsTotal = computed(
  () => toNonNeg(props.accounts?.imap_auth_paused) + laggingAccountsCount.value,
);

const pausedPoolCount = computed(() => toNonNeg(props.pool?.paused));
const suspendedPoolCount = computed(() => toNonNeg(props.pool?.suspended));
const poolOccupiedCount = computed(() => toNonNeg(props.pool?.used) + toNonNeg(props.pool?.leased));
const poolEnrolledTotal = computed(
  () =>
    toNonNeg(props.pool?.available) +
    toNonNeg(props.pool?.leased) +
    toNonNeg(props.pool?.used) +
    pausedPoolCount.value,
);
const poolAvailablePercent = computed(() =>
  poolEnrolledTotal.value <= 0
    ? 0
    : Math.min(100, Math.max(0, Math.round((toNonNeg(props.pool?.available) / poolEnrolledTotal.value) * 1000) / 10)),
);
const poolAvailableTone = computed(() =>
  poolAvailablePercent.value <= 15 ? "warn" : "primary",
);
const poolCapacityAriaLabel = computed(() =>
  `${t("dashboard.cardPoolTitle")} ${poolAvailablePercent.value}%`,
);

const withMailDefinitionTip = computed(() => t("dashboard.cardMailWithMailTip"));

const archivePercent = computed(() =>
  props.archive.content_limit <= 0
    ? 0
    : Math.min(
        100,
        Math.max(0, Math.round((props.archive.content_bytes / props.archive.content_limit) * 1000) / 10),
      ),
);
const archiveProgressColor = computed(() =>
  archivePercent.value >= 90 ? "var(--danger)" : archivePercent.value >= 75 ? "var(--warning)" : "var(--primary)",
);
const archiveLimitText = computed(() =>
  props.archive.content_limit > 0 ? props.formatBytes(props.archive.content_limit) : t("common.unlimited"),
);
const archiveFootText = computed(() =>
  t("dashboard.cardArchiveUsed", {
    used: props.formatBytes(props.archive.content_bytes),
    limit: archiveLimitText.value,
  }),
);
const archiveAriaLabel = computed(() => `${archiveFootText.value} (${archivePercent.value}%)`);
</script>

<style scoped>
.cockpit-kpi-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 16px;
}
.platter-card {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 20px;
  min-width: 0;
  border-radius: var(--lg-radius-lg, 16px);
  color: var(--lg-text-strong);
  text-decoration: none;
}
.platter-card__head {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.platter-card__head h3 {
  flex: 1;
  min-width: 0;
  font-size: 14px;
  font-weight: 660;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.platter-card__icon {
  display: grid;
  width: 30px;
  height: 30px;
  flex: 0 0 30px;
  place-items: center;
  border-radius: 8px;
  font-size: 15px;
}
.platter-card__icon--blue { background: var(--primary-soft); color: var(--primary); border: 1px solid var(--lg-info-rim); }
.platter-card__icon--purple { background: var(--purple-soft); color: var(--purple); border: 1px solid var(--lg-chip-glass-rim); }
.platter-card__icon--green { background: var(--success-soft); color: var(--success); border: 1px solid var(--lg-ok-rim); }
.platter-card__cta {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 3px 8px;
  border-radius: 8px;
  background: transparent;
  border: 1px solid var(--lg-row-border);
  font-size: 11.5px;
  font-weight: 620;
  color: var(--lg-text-body);
  white-space: nowrap;
  text-decoration: none;
}
.platter-card:hover .platter-card__cta,
.platter-card__cta:hover {
  color: var(--primary);
  border-color: var(--lg-info-rim);
}
.platter-card__hero {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 6px;
}
.platter-card__hero strong {
  font-size: clamp(1.5rem, 2.05vw, 2rem);
  font-weight: 740;
  line-height: 1.08;
  letter-spacing: -0.02em;
  white-space: nowrap;
}
.platter-card__denom { font-size: 13px; color: var(--lg-text-subtle); white-space: nowrap; }
.platter-card__unit { font-size: 12px; color: var(--lg-text-body); margin-left: 2px; white-space: nowrap; }
.platter-kv {
  margin: auto 0 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--lg-row-border);
}
.platter-kv__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12.5px;
  min-width: 0;
}
.platter-kv__row dt {
  color: var(--lg-text-body);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.platter-kv__row dd {
  margin: 0;
  display: inline-flex;
  align-items: baseline;
  gap: 4px;
  color: var(--lg-text-strong);
  flex-shrink: 0;
  white-space: nowrap;
}
.platter-kv__sub { font-size: 11.5px; color: var(--lg-text-subtle); font-weight: 500; }
.platter-kv__term-tip { display: inline-flex; align-items: center; gap: 5px; }
.platter-tip-trigger {
  display: inline-grid;
  place-items: center;
  width: 16px;
  height: 16px;
  padding: 0;
  border-radius: 8px;
  border: 1px solid var(--lg-row-border);
  background: transparent;
  color: var(--lg-text-subtle);
  font-size: 11px;
  font-weight: 700;
  cursor: help;
}
.platter-card__archive {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 10px;
}
.platter-card__archive-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 12px;
  color: var(--lg-text-body);
}
@media (max-width: 1080px) {
  .cockpit-kpi-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 680px) {
  .cockpit-kpi-grid { grid-template-columns: minmax(0, 1fr); }
  .platter-card { padding: 16px 18px; }
}
</style>
