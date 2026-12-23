<template>
  <section class="risk-graph-panel lg-crystal-panel lg-conic-rim lg-surface" aria-labelledby="risk-graph-title">
    <div class="risk-graph-head">
      <div>
        <div class="risk-graph-head__title-row">
          <h3 id="risk-graph-title">{{ t("securitySec.antiBan.riskGraph.title") }}</h3>
          <span v-if="generatedAtText" class="risk-graph-head__ts lg-tabular">
            {{ t("securitySec.antiBan.riskGraph.generatedAt", { time: generatedAtText }) }}
          </span>
        </div>
        <p class="field-help">{{ t("securitySec.antiBan.riskGraph.subtitle") }}</p>
      </div>
      <el-button size="small" type="primary" plain :loading="loading" @click="emit('refresh')">
        {{ t("securitySec.antiBan.riskGraph.refreshBtn") }}
      </el-button>
    </div>

    <RequestAlert v-if="error" :error="error" closable @close="emit('clear-error')" />

    <div class="risk-warmup-strip">
      <div class="risk-section-label">{{ t("securitySec.antiBan.riskGraph.warmupHeading") }}</div>
      <div class="risk-warmup-grid lg-tabular">
        <div class="risk-warmup-kpi lg-crystal-subrow is-stage0">
          <small>{{ t("securitySec.antiBan.riskGraph.warmupStage0") }}</small>
          <strong>{{ warmupSummary.stage0 }}</strong>
        </div>
        <div class="risk-warmup-kpi lg-crystal-subrow is-stage1">
          <small>{{ t("securitySec.antiBan.riskGraph.warmupStage1") }}</small>
          <strong>{{ warmupSummary.stage1 }}</strong>
        </div>
        <div class="risk-warmup-kpi lg-crystal-subrow is-stage2">
          <small>{{ t("securitySec.antiBan.riskGraph.warmupStage2") }}</small>
          <strong>{{ warmupSummary.stage2 }}</strong>
        </div>
        <div class="risk-warmup-kpi lg-crystal-subrow is-exempt">
          <small>{{ t("securitySec.antiBan.riskGraph.warmupExempt") }}</small>
          <strong>{{ warmupSummary.exempt }}</strong>
        </div>
      </div>
    </div>

    <div class="risk-graph-columns">
      <!-- A. 同出口 / 同 /24 网段账号密度聚类 -->
      <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-clusters-heading">
        <div class="risk-subcard__head">
          <h4 id="risk-clusters-heading">{{ t("securitySec.antiBan.riskGraph.clustersTitle") }}</h4>
          <el-radio-group v-model="clusterMode" size="small">
            <el-radio-button value="egress">
              {{ t("securitySec.antiBan.riskGraph.tabEgressIp", { n: egressClusters.length }) }}
            </el-radio-button>
            <el-radio-button value="subnet">
              {{ t("securitySec.antiBan.riskGraph.tabSubnet24", { n: subnetClusters.length }) }}
            </el-radio-button>
          </el-radio-group>
        </div>

        <p v-if="!activeClusters.length" class="risk-empty-ok">
          {{ t("securitySec.antiBan.riskGraph.clustersEmpty") }}
        </p>
        <ul v-else class="risk-list lg-tabular">
          <li
            v-for="(cluster, idx) in activeClusters"
            :key="clusterKey(cluster, idx)"
            class="risk-item"
            :class="`is-sev-${clusterSeverity(cluster)}`"
          >
            <div class="risk-item__top">
              <div class="risk-item__identity">
                <strong class="risk-mono">{{ clusterTitle(cluster) }}</strong>
                <el-tag v-if="cluster.is_direct" type="danger" size="small" disable-transitions>
                  {{ t("securitySec.antiBan.riskGraph.directTag") }}
                </el-tag>
                <el-tag v-else :type="ipTypeTag(cluster.ip_type)" size="small" effect="plain" disable-transitions>
                  {{ ipTypeLabel(cluster.ip_type) }}
                </el-tag>
                <span v-if="cluster.country_code" class="risk-chip">{{ cluster.country_code }}</span>
                <span v-if="clusterMode === 'egress' && cluster.subnet24" class="risk-chip risk-mono">{{ cluster.subnet24 }}</span>
              </div>
              <div class="risk-item__badges">
                <el-tag :type="severityTag(clusterSeverity(cluster))" size="small" disable-transitions>
                  {{ t("securitySec.antiBan.riskGraph.accountsCount", { n: cluster.account_count ?? clusterAccounts(cluster).length }) }}
                </el-tag>
              </div>
            </div>
            <div v-if="clusterAccounts(cluster).length" class="risk-account-pills">
              <button
                v-for="acct in visibleClusterAccounts(cluster, idx)"
                :key="`${acct.id}-${acct.email}`"
                type="button"
                class="risk-account-pill"
                :disabled="!acct.id"
                @click="openAccount(acct.id)"
              >
                {{ acct.email || `#${acct.id}` }}
              </button>
              <button
                v-if="clusterAccounts(cluster).length > 4"
                type="button"
                class="risk-expand-btn"
                @click="toggleClusterExpand(clusterKey(cluster, idx))"
              >
                {{
                  expandedClusters[clusterKey(cluster, idx)]
                    ? t("securitySec.antiBan.riskGraph.collapseAccounts")
                    : t("securitySec.antiBan.riskGraph.moreAccounts", { n: clusterAccounts(cluster).length - 4 })
                }}
              </button>
            </div>
          </li>
        </ul>
      </section>

      <!-- B. 五维 GeoIP / ASN 错配清单 -->
      <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-geo-heading">
        <div class="risk-subcard__head">
          <h4 id="risk-geo-heading">{{ t("securitySec.antiBan.riskGraph.geoTitle") }}</h4>
          <el-tag :type="geoMismatches.length ? 'warning' : 'success'" size="small" disable-transitions>
            {{ geoMismatches.length }}
          </el-tag>
        </div>

        <p v-if="!geoMismatches.length" class="risk-empty-ok">
          {{ t("securitySec.antiBan.riskGraph.geoEmpty") }}
        </p>
        <ul v-else class="risk-list lg-tabular">
          <li
            v-for="(item, idx) in geoMismatches"
            :key="`${item.account_id || idx}-${item.exit_ip || ''}`"
            class="risk-item"
            :class="item.match_status === 'datacenter_risk' ? 'is-sev-critical' : 'is-sev-warn'"
          >
            <div class="risk-item__top">
              <button
                type="button"
                class="risk-account-link"
                :disabled="!item.account_id"
                @click="openAccount(item.account_id)"
              >
                {{ item.email || `#${item.account_id}` }}
              </button>
              <el-tag :type="matchStatusTag(item.match_status)" size="small" disable-transitions>
                {{ matchStatusLabel(item.match_status) }}
              </el-tag>
            </div>
            <div class="risk-geo-compare">
              <span>
                <strong>{{ t("securitySec.antiBan.riskGraph.geoAccountPartition") }}:</strong>
                {{ formatAccountPartition(item) }}
              </span>
              <span>
                <strong>{{ t("securitySec.antiBan.riskGraph.geoExitInfo") }}:</strong>
                <span class="risk-mono">{{ item.exit_ip || "-" }}</span>
                <template v-if="item.exit_country"> · {{ item.exit_country }}</template>
                <template v-if="item.exit_timezone"> · {{ item.exit_timezone }}</template>
                · {{ ipTypeLabel(item.ip_type) }}
                <template v-if="item.as_org"> ({{ item.as_org }})</template>
              </span>
            </div>
            <p v-if="geoDetailText(item)" class="risk-item__detail">
              {{ geoDetailText(item) }}
            </p>
          </li>
        </ul>
      </section>
    </div>

    <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-hardware-heading">
      <div class="risk-subcard__head">
        <h4 id="risk-hardware-heading">{{ t("securitySec.antiBan.riskGraph.hardwareTitle") }}</h4>
        <el-tag :type="hardwareClusters.length ? 'warning' : 'success'" size="small" disable-transitions>
          {{ hardwareClusters.length }}
        </el-tag>
      </div>
      <p v-if="!hardwareClusters.length" class="risk-empty-ok">
        {{ t("securitySec.antiBan.riskGraph.hardwareEmpty") }}
      </p>
      <ul v-else class="risk-list lg-tabular">
        <li
          v-for="(cluster, idx) in hardwareClusters"
          :key="`${cluster.kind || 'hardware'}-${cluster.hardware_key || idx}`"
          class="risk-item"
          :class="`is-sev-${normalizeSeverity(cluster.severity, 'warn')}`"
        >
          <div class="risk-item__top">
            <div class="risk-item__identity">
              <strong class="risk-mono">{{ maskHardwareKey(cluster.hardware_key) }}</strong>
              <el-tag type="info" size="small" effect="plain" disable-transitions>
                {{ hardwareKindLabel(cluster.kind) }}
              </el-tag>
            </div>
            <div class="risk-item__badges">
              <el-tag :type="severityTag(normalizeSeverity(cluster.severity, 'warn'))" size="small" disable-transitions>
                {{ severityLabel(normalizeSeverity(cluster.severity, 'warn')) }}
              </el-tag>
              <el-tag type="warning" size="small" disable-transitions>
                {{ t("securitySec.antiBan.riskGraph.accountsCount", { n: cluster.account_count ?? clusterAccounts(cluster).length }) }}
              </el-tag>
            </div>
          </div>
          <div v-if="clusterAccounts(cluster).length" class="risk-account-pills">
            <button
              v-for="acct in clusterAccounts(cluster)"
              :key="`${acct.id}-${acct.email}`"
              type="button"
              class="risk-account-pill"
              :disabled="!acct.id"
              @click="openAccount(acct.id)"
            >
              {{ acct.email || `#${acct.id}` }}
            </button>
          </div>
        </li>
      </ul>
    </section>

    <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-phone-heading">
      <div class="risk-subcard__head">
        <h4 id="risk-phone-heading">{{ t("securitySec.antiBan.riskGraph.phoneTitle") }}</h4>
        <el-tag :type="trustedPhoneClusters.some(item => item.is_candidate) ? 'warning' : 'info'" size="small" disable-transitions>
          {{ trustedPhoneClusters.length }}
        </el-tag>
      </div>
      <p class="field-help">{{ t("securitySec.antiBan.riskGraph.phoneHint") }}</p>
      <p v-if="!trustedPhoneClusters.length" class="risk-empty-ok">{{ t("securitySec.antiBan.riskGraph.phoneEmpty") }}</p>
      <ul v-else class="risk-list lg-tabular">
        <li v-for="(cluster, idx) in trustedPhoneClusters" :key="cluster.fingerprint || idx" class="risk-item"
          :class="`is-sev-${normalizeSeverity(cluster.severity, 'warn')}`">
          <div class="risk-item__top">
            <div class="risk-item__identity">
              <strong class="risk-mono">{{ trustedPhoneLabel(cluster) }}</strong>
              <el-tag :type="cluster.is_candidate ? 'warning' : 'info'" size="small" disable-transitions>
                {{ t(`securitySec.antiBan.riskGraph.${cluster.is_candidate ? 'phoneCandidate' : 'phoneLinked'}`) }}
              </el-tag>
            </div>
            <el-tag :type="severityTag(normalizeSeverity(cluster.severity, 'warn'))" size="small" disable-transitions>
              {{ severityLabel(normalizeSeverity(cluster.severity, 'warn')) }}
            </el-tag>
          </div>
          <div class="risk-account-pills">
            <button v-for="acct in clusterAccounts(cluster)" :key="`${acct.id}-${acct.email}`" type="button"
              class="risk-account-pill" :disabled="!acct.id" @click="openAccount(acct.id)">
              {{ acct.email || `#${acct.id}` }}
            </button>
          </div>
          <p v-if="(Array.isArray(cluster.sources) && cluster.sources.length) || cluster.last_seen_at" class="risk-item__detail">
            <span v-if="Array.isArray(cluster.sources) && cluster.sources.length">{{ t("securitySec.antiBan.riskGraph.phoneSources") }}: {{ [...new Set(cluster.sources.map(phoneSourceLabel))].join(' · ') }}</span>
            <span v-if="cluster.last_seen_at">{{ Array.isArray(cluster.sources) && cluster.sources.length ? ' · ' : '' }}{{ t("securitySec.antiBan.riskGraph.phoneLastSeen") }}: {{ formatTime(cluster.last_seen_at, { seconds: true }) }}</span>
          </p>
        </li>
      </ul>
    </section>

    <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-frozen-heading">
      <div class="risk-subcard__head">
        <h4 id="risk-frozen-heading">{{ t("securitySec.antiBan.riskGraph.frozenTitle") }}</h4>
        <el-tag :type="frozenRiskAccounts.length ? 'warning' : 'success'" size="small" disable-transitions>{{ frozenRiskAccounts.length }}</el-tag>
      </div>
      <p class="field-help">{{ t("securitySec.antiBan.riskGraph.frozenHint") }}</p>
      <p v-if="!frozenRiskAccounts.length" class="risk-empty-ok">{{ t("obsSec.frozenEmpty") }}</p>
      <ul v-else class="risk-list lg-tabular">
        <li v-for="account in frozenRiskAccounts" :key="account.account_id || account.id" class="risk-item is-sev-warn">
          <div class="risk-item__top">
            <button type="button" class="risk-account-link" @click="openAccount(account.account_id || account.id)">
              {{ account.email || `#${account.account_id || account.id}` }}
            </button>
            <el-button v-if="auth.canAccount(account.account_id || account.id, 'manage_account')" size="small" type="warning" plain
              :loading="unfreezingAccountId === Number(account.account_id || account.id)" :disabled="Boolean(unfreezingAccountId)"
              @click="unfreezeAccount(account)">{{ t("obsSec.frozenUnfreezeBtn") }}</el-button>
          </div>
          <p class="risk-item__detail">{{ frozenCountdownLabel(account) }}</p>
          <p v-if="riskDeadlineMs(account)" class="risk-item__detail">{{ t("securitySec.antiBan.riskGraph.frozenEnds", { time: formatTime(riskDeadlineMs(account), { seconds: true }) }) }}</p>
          <p v-if="account.reason_code" class="risk-item__detail">{{ account.reason_code }}</p>
        </li>
      </ul>
    </section>

    <!-- C. ADI 重建异常 + 家庭组连坐半径 + 高敏操作频率告警 -->
    <div class="risk-alerts-grid">
      <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-repro-heading">
        <div class="risk-subcard__head">
          <h4 id="risk-repro-heading">{{ t("securitySec.antiBan.riskGraph.reproTitle") }}</h4>
          <el-tag :type="reprovisionAlerts.length ? 'danger' : 'success'" size="small" disable-transitions>
            {{ reprovisionAlerts.length }}
          </el-tag>
        </div>
        <p v-if="!reprovisionAlerts.length" class="risk-empty-ok">
          {{ t("securitySec.antiBan.riskGraph.reproEmpty") }}
        </p>
        <ul v-else class="risk-list lg-tabular">
          <li
            v-for="(item, idx) in reprovisionAlerts"
            :key="`${item.account_id || idx}`"
            class="risk-item"
            :class="`is-sev-${normalizeSeverity(item.severity, 'warn')}`"
          >
            <div class="risk-item__top">
              <button
                type="button"
                class="risk-account-link"
                :disabled="!item.account_id"
                @click="openAccount(item.account_id)"
              >
                {{ item.email || `#${item.account_id}` }}
              </button>
              <el-tag :type="severityTag(normalizeSeverity(item.severity, 'warn'))" size="small" disable-transitions>
                {{ t("securitySec.antiBan.riskGraph.reproCounts", { d7: item.count_7d ?? 0, d24: item.count_24h ?? 0 }) }}
              </el-tag>
            </div>
            <p class="risk-item__detail">
              <span v-if="safeDetailText(item.last_reason)">{{ safeDetailText(item.last_reason) }}</span>
              <span v-if="item.last_at"> · {{ formatTime(item.last_at) }}</span>
            </p>
          </li>
        </ul>
      </section>

      <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-family-heading">
        <div class="risk-subcard__head">
          <h4 id="risk-family-heading">{{ t("securitySec.antiBan.riskGraph.familyTitle") }}</h4>
          <el-tag :type="familyContagion.length ? 'danger' : 'success'" size="small" disable-transitions>
            {{ familyContagion.length }}
          </el-tag>
        </div>
        <p v-if="!familyContagion.length" class="risk-empty-ok">
          {{ t("securitySec.antiBan.riskGraph.familyEmpty") }}
        </p>
        <ul v-else class="risk-list lg-tabular">
          <li
            v-for="(item, idx) in familyContagion"
            :key="`${item.organizer_id || idx}`"
            class="risk-item"
            :class="`is-sev-${normalizeSeverity(item.severity, 'warn')}`"
          >
            <div class="risk-item__top">
              <div class="risk-item__identity">
                <span class="risk-chip">{{ t("securitySec.antiBan.riskGraph.familyOrganizer") }}</span>
                <button
                  type="button"
                  class="risk-account-link"
                  :disabled="!item.organizer_id"
                  @click="openAccount(item.organizer_id)"
                >
                  {{ item.organizer_email || `#${item.organizer_id}` }}
                </button>
              </div>
              <el-tag :type="severityTag(normalizeSeverity(item.severity, 'warn'))" size="small" disable-transitions>
                {{ t("securitySec.antiBan.riskGraph.familyBlastRadius", { n: item.blast_radius_count ?? 0 }) }}
              </el-tag>
            </div>
            <div v-if="familyFrozenMembers(item).length" class="risk-account-pills">
              <span class="risk-item__detail">{{ t("securitySec.antiBan.riskGraph.familyFrozenMembers") }}:</span>
              <button
                v-for="m in familyFrozenMembers(item)"
                :key="`${m.id}-${m.email}`"
                type="button"
                class="risk-account-pill is-frozen"
                :disabled="!m.id"
                @click="openAccount(m.id)"
              >
                {{ m.email || `#${m.id}` }}
              </button>
            </div>
            <p v-if="item.observe_until" class="risk-item__detail">
              {{ t("securitySec.antiBan.riskGraph.familyObserveUntil", { time: formatTime(item.observe_until, { seconds: true }) }) }}
            </p>
            <p v-if="safeDetailText(item.observe_reason)" class="risk-item__detail">
              {{ safeDetailText(item.observe_reason) }}
            </p>
            <div v-if="familyObservingAccounts(item).length" class="risk-observe-list">
              <span class="risk-item__detail">{{ t("securitySec.antiBan.riskGraph.familyObservingAccounts") }}:</span>
              <div
                v-for="account in familyObservingAccounts(item)"
                :key="account.id"
                class="risk-observe-account"
              >
                <button type="button" class="risk-account-pill" @click="openAccount(account.id)">
                  {{ account.email || `#${account.id}` }}
                </button>
                <el-button
                  size="small"
                  type="warning"
                  plain
                  :loading="Boolean(clearingObservation[account.id])"
                  @click="clearFamilyObservation(account.id)"
                >
                  {{ t("securitySec.antiBan.riskGraph.clearFamilyObserveBtn") }}
                </el-button>
              </div>
            </div>
          </li>
        </ul>
      </section>

      <section class="risk-subcard lg-crystal-subrow" aria-labelledby="risk-velocity-heading">
        <div class="risk-subcard__head">
          <h4 id="risk-velocity-heading">{{ t("securitySec.antiBan.riskGraph.velocityTitle") }}</h4>
          <el-tag :type="velocityAlerts.length ? 'warning' : 'success'" size="small" disable-transitions>
            {{ velocityAlerts.length }}
          </el-tag>
        </div>
        <p v-if="!velocityAlerts.length" class="risk-empty-ok">
          {{ t("securitySec.antiBan.riskGraph.velocityEmpty") }}
        </p>
        <ul v-else class="risk-list lg-tabular">
          <li
            v-for="(item, idx) in velocityAlerts"
            :key="`${item.account_id || idx}-${item.op_kind || ''}`"
            class="risk-item"
            :class="`is-sev-${normalizeSeverity(item.severity, 'warn')}`"
          >
            <div class="risk-item__top">
              <button
                type="button"
                class="risk-account-link"
                :disabled="!item.account_id"
                @click="openAccount(item.account_id)"
              >
                {{ item.email || `#${item.account_id}` }}
              </button>
              <el-tag :type="severityTag(normalizeSeverity(item.severity, 'warn'))" size="small" disable-transitions>
                {{ t("securitySec.antiBan.riskGraph.velocityCount", { n: item.count_24h ?? 0 }) }}
              </el-tag>
            </div>
            <p class="risk-item__detail">
              <span>{{ velocityKindLabel(item.op_kind) }}</span>
              <span v-if="item.last_at"> · {{ formatTime(item.last_at) }}</span>
            </p>
          </li>
        </ul>
      </section>
    </div>
  </section>
</template>

<script setup>
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";

import { clearAccountFamilyRiskObservation, unfreezeAccountRisk } from "../../api/admin.js";
import { useAuth } from "../../stores/auth.js";
import { riskCountdown, riskDeadlineMs, trustedPhoneLabel } from "../../utils/securityRiskPresentation.js";
import RequestAlert from "../RequestAlert.vue";
import { useI18n } from "../../i18n/index.js";
import { confirmationCancelled } from "../../utils/feedback.js";
import { formatTime } from "../../utils/format.js";

const props = defineProps({
  graph: { type: Object, default: null },
  frozenAccounts: { type: Array, default: () => [] },
  loading: { type: Boolean, default: false },
  error: { default: null },
  csrfToken: { type: String, default: "" },
});

const emit = defineEmits(["refresh", "clear-error", "accounts-changed"]);

const router = useRouter();
const auth = useAuth();
const { t, tt, isEn } = useI18n();

const clusterMode = ref("egress");
const expandedClusters = reactive({});
const clearingObservation = reactive({});

const normalizedGraph = computed(() => (props.graph && typeof props.graph === "object" ? props.graph : {}));
const trustedPhoneClusters = computed(() => Array.isArray(normalizedGraph.value.trusted_phone_clusters) ? normalizedGraph.value.trusted_phone_clusters.filter(item => item && typeof item === "object") : []);
const frozenRiskAccounts = computed(() => Array.isArray(props.frozenAccounts) ? props.frozenAccounts.filter(item => item && typeof item === "object") : []);
const unfreezingAccountId = ref(0);
const countdownNow = ref(Date.now());
let countdownTimer = null;
let panelActive = false;
function stopCountdown() { if (countdownTimer !== null) clearInterval(countdownTimer); countdownTimer = null; }
function startCountdown() {
  stopCountdown();
  countdownNow.value = Date.now();
  if (!panelActive || !frozenRiskAccounts.value.some(account => (riskDeadlineMs(account) || 0) > countdownNow.value)) return;
  countdownTimer = setInterval(() => {
    if (typeof document !== "undefined" && document.hidden) return;
    countdownNow.value = Date.now();
    if (!frozenRiskAccounts.value.some(account => (riskDeadlineMs(account) || 0) > countdownNow.value)) stopCountdown();
  }, 1000);
}
const activateCountdown = () => { panelActive = true; startCountdown(); };
const deactivateCountdown = () => { panelActive = false; stopCountdown(); };
onMounted(activateCountdown);
onActivated(activateCountdown);
onDeactivated(deactivateCountdown);
onBeforeUnmount(deactivateCountdown);
watch(frozenRiskAccounts, startCountdown);

function frozenCountdownLabel(account) {
  const left = riskCountdown(account, countdownNow.value);
  if (!left) return t("obsSec.frozenPermanent");
  if (!left.total) return t("securitySec.antiBan.riskGraph.frozenExpired");
  return t("securitySec.antiBan.riskGraph.frozenRemaining", { h: left.hours, m: left.minutes, s: left.seconds });
}

function phoneSourceLabel(source) {
  const value = String(source || "");
  if (/store|itunes/i.test(value)) return tt("App Store 账号", "App Store");
  if (/native|gsa|apple_account/i.test(value)) return tt("Apple 账号", "Apple Account");
  if (/web|icloud/i.test(value)) return "iCloud Web";
  if (/sms|phone/i.test(value)) return tt("手机号记录", "Phone record");
  if (/aps|device/i.test(value)) return tt("受信任设备", "Trusted device");
  return tt("账号记录", "Account record");
}

async function unfreezeAccount(account) {
  const id = Number(account.account_id || account.id);
  if (!id || unfreezingAccountId.value || !auth.canAccount(id, "manage_account")) return;
  unfreezingAccountId.value = id;
  try {
    await unfreezeAccountRisk(id, props.csrfToken);
    ElMessage.success(t("obsSec.frozenUnfreezeSuccess", { account: account.email || `#${id}` }));
    emit("accounts-changed");
  } catch {
    ElMessage.error(t("securitySec.antiBan.riskGraph.unfreezeFailed"));
  } finally {
    unfreezingAccountId.value = 0;
  }
}

const generatedAtText = computed(() => {
  const raw = normalizedGraph.value.generated_at || normalizedGraph.value.generatedAt;
  if (!raw) return "";
  const formatted = formatTime(raw, { seconds: true });
  return formatted === "-" ? "" : formatted;
});

const warmupSummary = computed(() => {
  const w = normalizedGraph.value.warmup_summary || normalizedGraph.value.warmupSummary || {};
  return {
    stage0: Number(w.stage0_count ?? w.stage0Count ?? 0) || 0,
    stage1: Number(w.stage1_count ?? w.stage1Count ?? 0) || 0,
    stage2: Number(w.stage2_count ?? w.stage2Count ?? 0) || 0,
    exempt: Number(w.exempt_count ?? w.exemptCount ?? 0) || 0,
  };
});

const egressClusters = computed(() =>
  Array.isArray(normalizedGraph.value.egress_clusters) ? normalizedGraph.value.egress_clusters : [],
);

const subnetClusters = computed(() =>
  Array.isArray(normalizedGraph.value.subnet_clusters) ? normalizedGraph.value.subnet_clusters : [],
);

const activeClusters = computed(() => (clusterMode.value === "subnet" ? subnetClusters.value : egressClusters.value));

const geoMismatches = computed(() =>
  Array.isArray(normalizedGraph.value.geo_mismatches) ? normalizedGraph.value.geo_mismatches : [],
);

const reprovisionAlerts = computed(() =>
  Array.isArray(normalizedGraph.value.reprovision_alerts) ? normalizedGraph.value.reprovision_alerts : [],
);

const familyContagion = computed(() =>
  Array.isArray(normalizedGraph.value.family_contagion) ? normalizedGraph.value.family_contagion : [],
);

const hardwareClusters = computed(() =>
  Array.isArray(normalizedGraph.value.hardware_clusters) ? normalizedGraph.value.hardware_clusters : [],
);

const velocityAlerts = computed(() =>
  Array.isArray(normalizedGraph.value.velocity_alerts) ? normalizedGraph.value.velocity_alerts : [],
);

function normalizeSeverity(raw, fallback = "ok") {
  const s = String(raw || "").trim().toLowerCase();
  if (s === "critical" || s === "high" || s === "danger") return "critical";
  if (s === "warn" || s === "warning" || s === "medium") return "warn";
  if (s === "ok" || s === "normal" || s === "low") return "ok";
  return fallback;
}

function clusterSeverity(cluster) {
  if (cluster?.is_direct && (Number(cluster?.account_count) || 0) > 1) return "critical";
  return normalizeSeverity(cluster?.severity, cluster?.is_direct ? "critical" : "ok");
}

function severityTag(sev) {
  if (sev === "critical") return "danger";
  if (sev === "warn") return "warning";
  return "success";
}

function severityLabel(sev) {
  if (sev === "critical") return t("securitySec.antiBan.riskGraph.severityCritical");
  if (sev === "warn") return t("securitySec.antiBan.riskGraph.severityWarn");
  return t("securitySec.antiBan.riskGraph.severityOk");
}

function ipTypeTag(ipType) {
  const v = String(ipType || "").trim().toLowerCase();
  if (v === "residential" || v === "isp") return "success";
  if (v === "datacenter") return "danger";
  return "info";
}

function ipTypeLabel(ipType) {
  const v = String(ipType || "").trim().toLowerCase();
  if (v === "residential") return t("securitySec.antiBan.riskGraph.ipTypeResidential");
  if (v === "isp") return t("securitySec.antiBan.riskGraph.ipTypeIsp");
  if (v === "datacenter") return t("securitySec.antiBan.riskGraph.ipTypeDatacenter");
  return t("securitySec.antiBan.riskGraph.ipTypeUnknown");
}

function matchStatusTag(status) {
  const v = String(status || "").trim().toLowerCase();
  if (v === "matched") return "success";
  if (v === "datacenter_risk") return "danger";
  if (v === "region_mismatch") return "warning";
  return "info";
}

function matchStatusLabel(status) {
  const v = String(status || "").trim().toLowerCase();
  if (v === "matched") return t("securitySec.antiBan.riskGraph.matchMatched");
  if (v === "region_mismatch") return t("securitySec.antiBan.riskGraph.matchRegionMismatch");
  if (v === "datacenter_risk") return t("securitySec.antiBan.riskGraph.matchDatacenterRisk");
  return t("securitySec.antiBan.riskGraph.matchUnknown");
}

function clusterKey(cluster, idx) {
  return `${clusterMode.value}:${cluster?.egress_key || cluster?.exit_ip || cluster?.subnet24 || idx}`;
}

function clusterTitle(cluster) {
  if (clusterMode.value === "subnet") {
    return cluster?.subnet24 || cluster?.exit_ip || cluster?.egress_key || "-";
  }
  return cluster?.exit_ip || cluster?.subnet24 || cluster?.egress_key || "-";
}

function clusterAccounts(cluster) {
  const ids = Array.isArray(cluster?.account_ids) ? cluster.account_ids : [];
  const emails = Array.isArray(cluster?.account_emails) ? cluster.account_emails : [];
  const len = Math.max(ids.length, emails.length);
  const out = [];
  for (let i = 0; i < len; i += 1) {
    out.push({
      id: ids[i] ?? null,
      email: emails[i] || "",
    });
  }
  return out;
}

function visibleClusterAccounts(cluster, idx) {
  const all = clusterAccounts(cluster);
  if (all.length <= 4 || expandedClusters[clusterKey(cluster, idx)]) return all;
  return all.slice(0, 4);
}

function toggleClusterExpand(key) {
  expandedClusters[key] = !expandedClusters[key];
}

function familyFrozenMembers(item) {
  const ids = Array.isArray(item?.frozen_member_ids) ? item.frozen_member_ids : [];
  const emails = Array.isArray(item?.frozen_member_emails) ? item.frozen_member_emails : [];
  const len = Math.max(ids.length, emails.length);
  const out = [];
  for (let i = 0; i < len; i += 1) {
    out.push({ id: ids[i] ?? null, email: emails[i] || "" });
  }
  return out;
}

function familyObservingAccounts(item) {
  const ids = Array.isArray(item?.observing_account_ids) ? item.observing_account_ids : [];
  const known = new Map(familyFrozenMembers(item).map((account) => [Number(account.id), account.email]));
  if (item?.organizer_id) known.set(Number(item.organizer_id), item.organizer_email || "");
  return ids
    .map((id) => Number(id))
    .filter((id) => Number.isInteger(id) && id > 0)
    .map((id) => ({ id, email: known.get(id) || "" }));
}

function maskHardwareKey(raw) {
  const value = String(raw || "").trim();
  if (!value) return "-";
  if (value.length <= 6) return `••${value.slice(-3)}`;
  return `${value.slice(0, 4)}••••${value.slice(-4)}`;
}

function hardwareKindLabel(kind) {
  return String(kind || "").trim().toLowerCase() === "serial"
    ? t("securitySec.antiBan.riskGraph.hardwareKindSerial")
    : t("securitySec.antiBan.riskGraph.hardwareKindDeviceId");
}

function velocityKindLabel(kind) {
  const key = String(kind || "").trim().toLowerCase();
  if (key === "giftcard_redeem") return t("securitySec.antiBan.riskGraph.velocityGiftCard");
  if (key === "icloud_plus_subscribe") return t("securitySec.antiBan.riskGraph.velocityICloudPlus");
  if (key === "family_member_change") return t("securitySec.antiBan.riskGraph.velocityFamilyMember");
  return t("securitySec.antiBan.riskGraph.velocitySensitiveAction");
}

async function clearFamilyObservation(accountId) {
  if (!accountId || clearingObservation[accountId]) return;
  try {
    await ElMessageBox.confirm(
      t("securitySec.antiBan.riskGraph.clearFamilyObserveConfirm"),
      t("securitySec.antiBan.riskGraph.clearFamilyObserveTitle"),
      {
        type: "warning",
        confirmButtonText: t("securitySec.antiBan.riskGraph.clearFamilyObserveBtn"),
        cancelButtonText: tt("取消", "Cancel"),
      },
    );
  } catch (error) {
    if (confirmationCancelled(error)) return;
    throw error;
  }
  clearingObservation[accountId] = true;
  try {
    await clearAccountFamilyRiskObservation(accountId, props.csrfToken);
    ElMessage.success(t("securitySec.antiBan.riskGraph.clearFamilyObserveSuccess"));
    emit("refresh");
  } catch {
    ElMessage.error(t("securitySec.antiBan.riskGraph.clearFamilyObserveFailed"));
  } finally {
    clearingObservation[accountId] = false;
  }
}

function formatAccountPartition(item) {
  const parts = [];
  if (item?.account_region) parts.push(String(item.account_region).toUpperCase());
  if (item?.account_country) parts.push(String(item.account_country).toUpperCase());
  return parts.join(" / ") || "-";
}

function safeDetailText(raw) {
  const text = String(raw || "").trim();
  if (!text) return "";
  if (isEn.value && /[\u4e00-\u9fff]/.test(text)) return "";
  return text;
}

function geoDetailText(item) {
  const raw = String(item?.match_detail || "").trim();
  if (raw && !(isEn.value && /[\u4e00-\u9fff]/.test(raw))) return raw;
  if (!isEn.value) return raw;
  const status = String(item?.match_status || "").trim().toLowerCase();
  const exitCountry = String(item?.exit_country || "").trim().toUpperCase();
  const acctPartition = formatAccountPartition(item);
  if (status === "region_mismatch") {
    return exitCountry
      ? `Exit country (${exitCountry}) differs from account partition (${acctPartition}).`
      : `Exit country differs from account partition (${acctPartition}).`;
  }
  if (status === "datacenter_risk") {
    return item?.as_org
      ? `Exit IP belongs to datacenter/hosting network (${item.as_org}).`
      : "Exit IP is detected as a datacenter/hosting network.";
  }
  return "";
}

function openAccount(accountId) {
  if (!accountId) return;
  void router.push({ name: "account-detail", params: { id: String(accountId) } });
}
</script>

<style scoped>
.risk-graph-panel {
  border-radius: 16px;
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 14px;
  border: 1px solid var(--lg-rim-mid-2, var(--glass-border));
}
.risk-graph-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
}
.risk-graph-head__title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.risk-graph-head h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.risk-graph-head__ts {
  font-size: 11.5px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.risk-section-label {
  font-size: 12px;
  font-weight: 650;
  color: var(--lg-text-subtle, var(--text-secondary));
  margin-bottom: 6px;
}
.risk-warmup-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
}
.risk-warmup-kpi {
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.risk-warmup-kpi small {
  font-size: 11.5px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.risk-warmup-kpi strong {
  font-size: 18px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.risk-warmup-kpi.is-stage0 strong { color: var(--lg-warn-fg, var(--warning)); }
.risk-warmup-kpi.is-stage1 strong { color: var(--primary); }
.risk-warmup-kpi.is-stage2 strong { color: var(--lg-ok-fg, var(--success)); }
.risk-warmup-kpi.is-exempt strong { color: var(--lg-text-strong, var(--text)); }

.risk-graph-columns {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  align-items: start;
}
.risk-alerts-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px;
  align-items: start;
}
.risk-subcard {
  padding: 12px 14px;
  border-radius: 14px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 0;
  max-width: 100%;
}
.risk-subcard__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
}
.risk-subcard__head h4 {
  margin: 0;
  font-size: 13.5px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.risk-empty-ok {
  margin: 0;
  padding: 10px 12px;
  border-radius: 10px;
  font-size: 12.5px;
  color: var(--lg-ok-fg, var(--success));
  background: var(--lg-ok-bg, transparent);
  border: 1px solid var(--lg-ok-rim, var(--lg-page-card-rim, var(--border)));
}
.risk-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 320px;
  overflow-y: auto;
  min-width: 0;
}
.risk-item {
  padding: 9px 11px;
  border-radius: 10px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  border-left-width: 3px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.risk-item.is-sev-critical {
  border-left-color: var(--lg-err-fg, var(--danger));
}
.risk-item.is-sev-warn {
  border-left-color: var(--lg-warn-fg, var(--warning));
}
.risk-item.is-sev-ok {
  border-left-color: var(--lg-ok-fg, var(--success));
}
.risk-item__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 6px 8px;
  min-width: 0;
}
.risk-item__identity {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
  max-width: 100%;
}
.risk-item__badges {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.risk-mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12px;
  overflow-wrap: anywhere;
  word-break: break-word;
}
.risk-chip {
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 999px;
  color: var(--lg-text-subtle, var(--text-secondary));
  border: 1px solid var(--lg-page-card-rim, var(--border));
  max-width: 100%;
}
.risk-account-pills {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  min-width: 0;
}
.risk-account-pill,
.risk-expand-btn,
.risk-account-link {
  border: 1px solid var(--lg-page-card-rim, var(--border));
  background: transparent;
  color: var(--primary);
  font-size: 11.5px;
  padding: 2px 7px;
  border-radius: 999px;
  cursor: pointer;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  text-align: left;
}
.risk-account-pill.is-frozen {
  color: var(--lg-err-fg, var(--danger));
  border-color: var(--lg-err-rim, var(--danger));
}
.risk-account-link {
  border: 0;
  padding: 0;
  border-radius: 0;
  font-size: 12.5px;
  font-weight: 600;
}
.risk-account-pill:hover:not(:disabled),
.risk-expand-btn:hover,
.risk-account-link:hover:not(:disabled) {
  text-decoration: underline;
}
.risk-account-pill:disabled,
.risk-account-link:disabled {
  cursor: default;
  color: var(--lg-text-strong, var(--text));
}
.risk-expand-btn {
  color: var(--lg-text-subtle, var(--text-secondary));
}
.risk-geo-compare {
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: 12px;
  color: var(--lg-text-body, var(--text-secondary));
}
.risk-item__detail {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--lg-text-subtle, var(--text-secondary));
  overflow-wrap: anywhere;
}

@media (max-width: 1024px) {
  .risk-graph-columns,
  .risk-alerts-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
@media (max-width: 640px) {
  .risk-warmup-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
