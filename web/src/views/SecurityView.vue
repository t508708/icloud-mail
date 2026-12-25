<template>
  <section class="page-stack security-page" aria-labelledby="security-page-title">
    <div class="security-ambient" aria-hidden="true" />

    <SectionHeader
      id="security-page-title"
      class="security-header lg-crystal-bar lg-conic-rim"
      :title="t('securitySec.title')"
      :description="t('securitySec.subtitle')"
    >
      <template #actions>
        <div class="security-header__controls">
          <el-button v-if="canOpenKeyWizard" size="small" type="primary" plain :icon="Key" @click="wizardOpen = true">
            {{ t("securitySec.openWizardBtn") }}
          </el-button>

          <div ref="tabTrackRef" class="lg-segmented" role="tablist" :aria-label="tt('安全模块切换', 'Security sections')">
            <span class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
            <button
              type="button"
              role="tab"
              class="lg-segmented__btn"
              :class="{ 'is-active': activeTab === 'password' }"
              :aria-selected="activeTab === 'password' ? 'true' : 'false'"
              :data-seg-active="activeTab === 'password' ? 'true' : 'false'"
              @click="selectTab('password')"
            >
              {{ t("securitySec.tabPassword") }}
            </button>
            <button
              type="button"
              role="tab"
              class="lg-segmented__btn"
              :class="{ 'is-active': activeTab === 'operators' }"
              :aria-selected="activeTab === 'operators' ? 'true' : 'false'"
              :data-seg-active="activeTab === 'operators' ? 'true' : 'false'"
              @click="selectTab('operators')"
            >
              {{ t("securitySec.tabOperators") }}
            </button>
            <button
              type="button"
              role="tab"
              class="lg-segmented__btn"
              :class="{ 'is-active': activeTab === 'keyring' }"
              :aria-selected="activeTab === 'keyring' ? 'true' : 'false'"
              :data-seg-active="activeTab === 'keyring' ? 'true' : 'false'"
              @click="selectTab('keyring')"
            >
              {{ t("securitySec.tabKeyring") }}
            </button>
            <button
              type="button"
              role="tab"
              class="lg-segmented__btn"
              :class="{ 'is-active': activeTab === 'antiban' }"
              :aria-selected="activeTab === 'antiban' ? 'true' : 'false'"
              :data-seg-active="activeTab === 'antiban' ? 'true' : 'false'"
              @click="selectTab('antiban')"
            >
              {{ t("securitySec.tabAntiBan") }}
            </button>
          </div>
        </div>
      </template>
    </SectionHeader>

    <Transition name="lg-swap" :duration="{ enter: 120, leave: 0 }">
      <div v-if="activeTab === 'password'" key="password" class="security-password-grid lg-crystal-tray" aria-labelledby="security-form-title">
      <div class="page-stack lg-crystal-tray">
        <SectionHeader
          id="security-form-title"
          level="h3"
          :title="t('securitySec.passwordCardTitle')"
          :description="t('securitySec.passwordRuleShort')"
        />

        <el-form
          ref="formRef"
          class="form-panel security-form lg-surface lg-crystal-panel lg-conic-rim"
          :model="form"
          :rules="rules"
          label-position="top"
          :disabled="submitting"
          status-icon
          @submit.prevent="submit"
        >
          <RequestAlert v-if="submitError" :error="submitError" closable @close="submitError = null" />

          <el-form-item :label="t('securitySec.currentPwdLabel')" prop="currentPassword">
            <el-input v-model="form.currentPassword" type="password" autocomplete="current-password" show-password />
          </el-form-item>

          <el-form-item :label="t('securitySec.newPwdLabel')" prop="newPassword">
            <el-input v-model="form.newPassword" type="password" autocomplete="new-password" show-password />
            <div class="pwd-strength" role="status" aria-live="polite">
              <div class="pwd-strength__bars" aria-hidden="true">
                <span
                  v-for="step in 4"
                  :key="step"
                  class="pwd-strength__bar"
                  :class="step <= passwordStrength.level ? `is-lv-${passwordStrength.level}` : ''"
                />
              </div>
              <span class="pwd-strength__text lg-tabular">
                {{ tt("强度：", "Strength: ") }}<strong>{{ passwordStrength.label }}</strong>
                · {{ tt(`12–72 字节（当前 ${newPasswordBytes}）`, `12–72 bytes (${newPasswordBytes} now)`) }}
              </span>
            </div>
          </el-form-item>

          <el-form-item :label="t('securitySec.confirmPwdLabel')" prop="confirmPassword">
            <el-input v-model="form.confirmPassword" type="password" autocomplete="new-password" show-password />
          </el-form-item>

          <div class="form-actions">
            <el-button native-type="submit" type="primary" :icon="Lock" :loading="submitting">
              {{ t("securitySec.updatePwdBtn") }}
            </el-button>
          </div>
        </el-form>
      </div>

      <aside class="form-panel security-policy-card lg-surface lg-crystal-card lg-conic-rim" :aria-label="tt('会话与口令规范', 'Password & Session Policy')">
        <h3 class="security-policy-card__title">{{ tt("会话与口令要点", "Password & Session Policy") }}</h3>
        <ul class="security-policy-list">
          <li class="lg-crystal-subrow">
            <strong>{{ tt("长度要求", "Length Requirement") }}</strong>
            <span>{{ tt("UTF-8 长度须为 12–72 字节，推荐使用高强度随机口令。", "UTF-8 length must be 12–72 bytes; random passphrases recommended.") }}</span>
          </li>
          <li class="lg-crystal-subrow">
            <strong>{{ tt("会话即时吊销", "Instant Session Revocation") }}</strong>
            <span>{{ tt("改密后服务端立即轮换会话种子，全部已登录终端需重新认证。", "Updating the password rotates session seeds and signs out all active browsers.") }}</span>
          </li>
          <li class="lg-crystal-subrow">
            <strong>{{ tt("最小权限隔离", "Role Isolation") }}</strong>
            <span>{{ tt("日常值班请在「操作员权限」创建独立账号，避免多人共用主口令。", "Create dedicated accounts under Operators instead of sharing credentials.") }}</span>
          </li>
        </ul>

        <section class="security-sessions" :aria-label="tt('活跃登录会话', 'Active Sessions')">
          <div class="security-sessions__head">
            <h4 class="security-sessions__title">{{ tt("当前活跃会话", "Active Sessions") }}</h4>
            <el-button size="small" link type="primary" :loading="sessionsLoading" @click="loadSessions">
              {{ tt("刷新", "Refresh") }}
            </el-button>
          </div>
          <div v-if="sessionsLoading && !sessionsLoaded" class="security-sessions__state field-help">
            {{ tt("正在加载活跃会话…", "Loading active sessions…") }}
          </div>
          <div v-else-if="sessionsError && sessions.length === 0" class="security-sessions__state field-help" role="alert">
            <span>{{ tt("会话列表读取失败。", "Failed to load active sessions.") }}</span>
            <el-button size="small" link type="primary" @click="loadSessions">{{ tt("重试", "Retry") }}</el-button>
          </div>
          <div v-else-if="sessionsLoaded && sessions.length === 0" class="security-sessions__state field-help">
            {{ tt("暂无活跃会话记录。", "No active sessions found.") }}
          </div>
          <template v-else>
            <p v-if="sessionsError" class="security-sessions__state field-help" role="alert">
              {{ tt("刷新失败，当前展示最近一次会话快照。", "Refresh failed; showing last loaded snapshot.") }}
            </p>
            <ul class="security-sessions__list lg-tabular">
              <li v-for="sess in sessions" :key="sess.id" class="security-sessions__item lg-crystal-subrow">
                <div class="security-sessions__meta">
                  <div class="security-sessions__line">
                    <strong>{{ summarizeSessionClient(sess) }}</strong>
                    <span v-if="sess.current" class="lg-badge lg-badge--info">{{ tt("当前终端", "This Device") }}</span>
                  </div>
                  <small>{{ formatSessionTiming(sess) }}</small>
                </div>
                <el-button
                  size="small"
                  :type="sess.current ? 'warning' : 'danger'"
                  plain
                  :loading="revokingSessionId === sess.id"
                  @click="handleRevokeSession(sess)"
                >
                  {{ sess.current ? tt("退出本机", "Sign Out") : tt("注销下线", "Revoke") }}
                </el-button>
              </li>
            </ul>
          </template>
        </section>
      </aside>
    </div>

      <OperatorRbacPanel v-else-if="activeTab === 'operators'" key="operators" />
      <section v-else-if="activeTab === 'antiban'" key="antiban" class="antiban-panel lg-crystal-tray" aria-labelledby="antiban-title">
        <RequestAlert v-if="antiBanError" :error="antiBanError" closable @close="antiBanError = null" />

        <div class="antiban-head lg-crystal-panel lg-conic-rim lg-surface">
          <div>
            <h3 id="antiban-title" class="antiban-title">{{ t("securitySec.antiBan.title") }}</h3>
            <p class="field-help">{{ t("securitySec.antiBan.subtitle") }}</p>
            <p v-if="!canOpenKeyWizard" class="field-help" style="margin-top: 4px">{{ t("securitySec.antiBan.readonlyHint") }}</p>
          </div>
          <div class="antiban-head__actions">
            <el-button size="small" plain @click="router.push({ name: 'observability', query: { tab: 'egress' } })">
              {{ t("securitySec.antiBan.goEgressBtn") }}
            </el-button>
            <el-button size="small" type="primary" plain :loading="antiBanLoading" @click="loadAntiBan">
              {{ t("securitySec.antiBan.refreshBtn") }}
            </el-button>
          </div>
        </div>

        <section
          class="antiban-panic-card lg-crystal-panel lg-conic-rim lg-surface"
          :class="{ 'is-panic-active': antiBanForm.panic_stop }"
        >
          <div class="antiban-panic-card__head">
            <div class="antiban-panic-card__status">
              <h3>{{ t("securitySec.antiBan.panicCardTitle") }}</h3>
              <el-tag
                :type="!antiBanLoaded ? 'info' : antiBanForm.panic_stop ? 'danger' : 'success'"
                size="small"
                disable-transitions
              >
                {{
                  !antiBanLoaded
                    ? tt("未加载", "Not Loaded")
                    : antiBanForm.panic_stop
                      ? t("securitySec.antiBan.panicStatusActive")
                      : t("securitySec.antiBan.panicStatusNormal")
                }}
              </el-tag>
            </div>
            <el-button
              v-if="canOpenKeyWizard"
              :type="antiBanForm.panic_stop ? 'success' : 'danger'"
              :disabled="!antiBanLoaded || antiBanSaving"
              :loading="antiBanSaving"
              @click="togglePanicStop"
            >
              {{ antiBanForm.panic_stop ? t("securitySec.antiBan.panicDisableBtn") : t("securitySec.antiBan.panicEnableBtn") }}
            </el-button>
          </div>
          <p class="field-help">{{ t("securitySec.antiBan.panicDesc") }}</p>
          <p v-if="!antiBanLoaded && !antiBanLoading" class="field-help" role="alert" style="color: var(--danger, #c43e3e)">
            {{ tt("防封控策略尚未加载成功，已禁用修改与保存，防止默认配置覆盖服务端策略。请点击上方刷新重试。", "Anti-ban policy has not loaded yet; editing and saving are disabled to avoid overwriting server settings with defaults. Click Refresh to retry.") }}
          </p>
          <el-form label-position="top" :disabled="!canOpenKeyWizard || !antiBanLoaded || antiBanSaving">
            <el-form-item :label="t('securitySec.antiBan.panicReasonLabel')" style="margin-bottom: 0">
              <el-input
                v-model="antiBanForm.panic_stop_reason"
                maxlength="512"
                show-word-limit
                :placeholder="t('securitySec.antiBan.panicReasonPlaceholder')"
              />
            </el-form-item>
          </el-form>
        </section>

        <SystemDefaultProxyCard :can-manage="canOpenKeyWizard" />

        <div class="antiban-grid">
          <section class="antiban-card lg-crystal-panel lg-conic-rim lg-surface">
            <div>
              <h3>{{ t("securitySec.antiBan.policyCardTitle") }}</h3>
              <p class="field-help">{{ t("securitySec.antiBan.policyCardSub") }}</p>
            </div>
            <el-form label-position="top" :disabled="!canOpenKeyWizard || !antiBanLoaded || antiBanSaving" @submit.prevent="saveAntiBanPolicy">
              <div class="antiban-switch-row lg-crystal-subrow">
                <div>
                  <strong>{{ t("securitySec.antiBan.dedicatedProxyTitle") }}</strong>
                  <p class="field-help">{{ t("securitySec.antiBan.dedicatedProxyDesc") }}</p>
                </div>
                <el-switch
                  v-model="antiBanForm.require_dedicated_proxy"
                  inline-prompt
                  :active-text="tt('开启', 'On')"
                  :inactive-text="tt('关闭', 'Off')"
                />
              </div>

              <div class="antiban-switch-row lg-crystal-subrow">
                <div>
                  <strong>{{ t("securitySec.antiBan.blockCrossRegionTitle") }}</strong>
                  <p class="field-help">{{ t("securitySec.antiBan.blockCrossRegionDesc") }}</p>
                </div>
                <el-switch
                  v-model="antiBanForm.block_cross_region_sensitive"
                  inline-prompt
                  :active-text="tt('开启', 'On')"
                  :inactive-text="tt('关闭', 'Off')"
                />
              </div>

              <div class="antiban-switch-row lg-crystal-subrow">
                <div>
                  <strong>{{ t("securitySec.antiBan.blockDatacenterTitle") }}</strong>
                  <p class="field-help">{{ t("securitySec.antiBan.blockDatacenterDesc") }}</p>
                </div>
                <el-switch
                  v-model="antiBanForm.block_datacenter_sensitive"
                  inline-prompt
                  :active-text="tt('开启', 'On')"
                  :inactive-text="tt('关闭', 'Off')"
                />
              </div>

              <div class="antiban-fields">
                <el-form-item :label="t('securitySec.antiBan.thresholdLabel')">
                  <el-input-number v-model="antiBanForm.egress_cascade_threshold" :min="1" :max="10" style="width: 100%" />
                </el-form-item>
                <el-form-item :label="t('securitySec.antiBan.windowLabel')">
                  <el-input-number v-model="antiBanForm.egress_cascade_window_sec" :min="300" :max="86400" :step="60" style="width: 100%" />
                </el-form-item>
                <el-form-item :label="t('securitySec.antiBan.cooldownLabel')">
                  <el-input-number v-model="antiBanForm.egress_cooldown_sec" :min="300" :max="86400" :step="60" style="width: 100%" />
                </el-form-item>
                <el-form-item :label="t('securitySec.antiBan.crossAccountSpacingLabel')">
                  <el-input-number v-model="antiBanForm.egress_cross_account_spacing_ms" :min="500" :max="30000" :step="250" style="width: 100%" />
                </el-form-item>
                <el-form-item :label="t('securitySec.antiBan.spacingLabel')">
                  <el-input-number v-model="antiBanForm.sensitive_op_min_spacing_ms" :min="500" :max="15000" :step="100" style="width: 100%" />
                </el-form-item>
                <el-form-item :label="t('securitySec.antiBan.reprovisionLimitLabel')">
                  <el-input-number v-model="antiBanForm.reprovision_daily_limit" :min="1" :max="10" :step="1" style="width: 100%" />
                </el-form-item>
              </div>

              <div class="antiban-warmup-box lg-crystal-subrow">
                <div class="antiban-warmup-box__head">
                  <div>
                    <strong>{{ t("securitySec.antiBan.warmupEnabledTitle") }}</strong>
                    <p class="field-help">{{ t("securitySec.antiBan.warmupEnabledDesc") }}</p>
                  </div>
                  <el-switch
                    v-model="antiBanForm.warmup_enabled"
                    inline-prompt
                    :active-text="tt('开启', 'On')"
                    :inactive-text="tt('关闭', 'Off')"
                  />
                </div>
                <div class="antiban-fields" :class="{ 'is-dimmed': !antiBanForm.warmup_enabled }">
                  <el-form-item :label="t('securitySec.antiBan.warmupStage0HoursLabel')">
                    <el-input-number
                      v-model="antiBanForm.warmup_stage0_hours"
                      :min="1"
                      :max="168"
                      :disabled="!antiBanForm.warmup_enabled"
                      style="width: 100%"
                    />
                  </el-form-item>
                  <el-form-item :label="t('securitySec.antiBan.warmupStage0LimitLabel')">
                    <el-input-number
                      v-model="antiBanForm.warmup_stage0_hourly_limit"
                      :min="1"
                      :max="23"
                      :disabled="!antiBanForm.warmup_enabled"
                      style="width: 100%"
                    />
                  </el-form-item>
                  <el-form-item :label="t('securitySec.antiBan.warmupStage1HoursLabel')">
                    <el-input-number
                      v-model="antiBanForm.warmup_stage1_hours"
                      :min="Math.max(24, Number(antiBanForm.warmup_stage0_hours || 1) + 1)"
                      :max="336"
                      :disabled="!antiBanForm.warmup_enabled"
                      style="width: 100%"
                    />
                  </el-form-item>
                  <el-form-item :label="t('securitySec.antiBan.warmupStage1LimitLabel')">
                    <el-input-number
                      v-model="antiBanForm.warmup_stage1_hourly_limit"
                      :min="Math.max(1, Number(antiBanForm.warmup_stage0_hourly_limit || 1))"
                      :max="23"
                      :disabled="!antiBanForm.warmup_enabled"
                      style="width: 100%"
                    />
                  </el-form-item>
                </div>
              </div>

              <div v-if="canOpenKeyWizard" class="form-actions" style="margin-top: 8px">
                <el-button type="primary" native-type="submit" :disabled="!antiBanLoaded || antiBanSaving" :loading="antiBanSaving">
                  {{ t("securitySec.antiBan.savePolicyBtn") }}
                </el-button>
              </div>
            </el-form>
          </section>

          <section class="antiban-card lg-crystal-panel lg-conic-rim lg-surface">
            <div>
              <h3>{{ t("securitySec.antiBan.baselineTitle") }}</h3>
              <p class="field-help">{{ t("securitySec.antiBan.baselineSub") }}</p>
            </div>
            <div class="antiban-kpis lg-tabular">
              <div class="antiban-kpi lg-crystal-subrow">
                <small>{{ t("securitySec.antiBan.metricDirectShared") }}</small>
                <strong>{{ antiBanBaseline.directSharedCount }}</strong>
              </div>
              <div class="antiban-kpi lg-crystal-subrow">
                <small>{{ t("securitySec.antiBan.metricActiveBreakers") }}</small>
                <strong :class="{ 'is-danger-num': antiBanBaseline.activeBreakerCount > 0 }">{{ antiBanBaseline.activeBreakerCount }}</strong>
              </div>
              <div class="antiban-kpi lg-crystal-subrow">
                <small>{{ t("securitySec.antiBan.metricFrozenAccounts") }}</small>
                <strong :class="{ 'is-danger-num': antiBanBaseline.frozenAccountCount > 0 }">{{ antiBanBaseline.frozenAccountCount }}</strong>
              </div>
              <div class="antiban-kpi lg-crystal-subrow">
                <small>{{ t("securitySec.antiBan.metricProxyMode") }}</small>
                <strong class="antiban-kpi__mode">
                  {{ antiBanForm.require_dedicated_proxy ? t("securitySec.antiBan.proxyModeStrict") : t("securitySec.antiBan.proxyModeOnDemand") }}
                </strong>
              </div>
            </div>
            <div class="antiban-tls-row lg-crystal-subrow">
              <span>{{ t("securitySec.antiBan.tlsProfileLabel") }}</span>
              <el-tag :type="antiBanTlsTagType" size="small" disable-transitions>
                {{ antiBanTlsLabel }}
              </el-tag>
            </div>
            <ul class="antiban-prot-list">
              <li v-for="item in antiBanProtectionItems" :key="item.key" class="antiban-prot-item lg-crystal-subrow">
                <span>{{ item.label }}</span>
                <el-tag :type="item.enabled ? 'success' : 'info'" size="small" disable-transitions>
                  {{ item.enabled ? t("securitySec.antiBan.protOn") : t("securitySec.antiBan.protOff") }}
                </el-tag>
              </li>
            </ul>
          </section>
        </div>

        <AntiBanRiskGraphPanel
          :graph="antiBanRiskGraph"
          :frozen-accounts="antiBanOverview?.frozen_accounts || []"
          :loading="riskGraphLoading"
          :error="riskGraphError"
          :csrf-token="auth.state.csrfToken"
          @refresh="refreshAntiBanRuntime"
          @clear-error="riskGraphError = null"
          @accounts-changed="refreshAntiBanRuntime"
        />
      </section>
      <CryptoCutoverCockpit v-else :key="`keyring-${keyringRefreshNonce}`" />
    </Transition>

    <SystemUpdatePanel v-if="versionVisible" :key="versionSession" />

    <KeyRotationWizardDialog
      v-if="canOpenKeyWizard"
      v-model="wizardOpen"
      @updated="keyringRefreshNonce += 1"
    />
  </section>
</template>

<script setup>
import { Key, Lock } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { getAntiBanOverview, getAntiBanRiskGraph, listAdminSessions, revokeAdminSession, updateAntiBanPolicy, updatePassword } from "../api/admin.js";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import AntiBanRiskGraphPanel from "../components/security/AntiBanRiskGraphPanel.vue";
import CryptoCutoverCockpit from "../components/security/CryptoCutoverCockpit.vue";
import KeyRotationWizardDialog from "../components/security/KeyRotationWizardDialog.vue";
import OperatorRbacPanel from "../components/security/OperatorRbacPanel.vue";
import SystemDefaultProxyCard from "../components/security/SystemDefaultProxyCard.vue";
import SystemUpdatePanel from "../components/security/SystemUpdatePanel.vue";
import { useLiquidSegmented } from "../composables/useLiquidMotion.js";
import { useSystemVersion } from "../composables/useSystemVersion.js";
import { useI18n as _useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createActionLock } from "../utils/asyncState.js";
import { formatTime, utf8Length } from "../utils/format.js";
import {
  cancelTransitionSplash,
  triggerLogoutTransitionSplash,
} from "../utils/splashPreference.js";

defineOptions({ name: "SecurityView" });

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const { visible: versionVisible, session: versionSession, load: loadVersion } = useSystemVersion();
onActivated(loadVersion);
const formRef = ref(null);
const tabTrackRef = ref(null);
const submitting = ref(false);
const submitError = ref(null);
const submitLock = createActionLock();
const wizardOpen = ref(false);
const keyringRefreshNonce = ref(0);
const canOpenKeyWizard = computed(
  () => auth.can("manage_keys") && auth.canAccount(0, "manage_keys"),
);

const resolveTab = (queryTab) => {
  if (queryTab === "keyring") return "keyring";
  if (queryTab === "operators") return "operators";
  if (queryTab === "antiban") return "antiban";
  return "password";
};
const activeTab = ref(resolveTab(route.query?.tab));
const { thumbStyle } = useLiquidSegmented(tabTrackRef, activeTab);

const antiBanOverview = shallowRef(null);
const antiBanRiskGraph = shallowRef(null);
const antiBanLoaded = ref(false);
const antiBanLoading = ref(false);
const riskGraphLoading = ref(false);
const antiBanSaving = ref(false);
const antiBanError = ref(null);
const riskGraphError = ref(null);
let antiBanLoadSeq = 0;
const antiBanForm = reactive({
  panic_stop: false,
  panic_stop_reason: "",
  require_dedicated_proxy: false,
  egress_cascade_threshold: 2,
  egress_cascade_window_sec: 1800,
  egress_cooldown_sec: 1800,
  egress_cross_account_spacing_ms: 4000,
  sensitive_op_min_spacing_ms: 1000,
  block_cross_region_sensitive: false,
  block_datacenter_sensitive: false,
  warmup_enabled: true,
  warmup_stage0_hours: 24,
  warmup_stage0_hourly_limit: 4,
  warmup_stage1_hours: 72,
  warmup_stage1_hourly_limit: 12,
  reprovision_daily_limit: 2,
});

const antiBanBaseline = computed(() => {
  const data = antiBanOverview.value || {};
  const activeBreakers = Array.isArray(data.active_breakers) ? data.active_breakers : (Array.isArray(data.egress_breakers) ? data.egress_breakers : []);
  const frozenAccounts = Array.isArray(data.frozen_accounts) ? data.frozen_accounts : [];
  return {
    directSharedCount: Number(data.direct_shared_account_count ?? data.direct_shared_count ?? data.baseline?.direct_shared_account_count ?? 0),
    activeBreakerCount: Number(data.baseline?.active_breaker_count ?? activeBreakers.length),
    frozenAccountCount: Number(data.baseline?.frozen_account_count ?? frozenAccounts.length),
    sharedFallbackDisabled: data.baseline?.shared_fallback_disabled !== false,
    tlsProfile: String(data.tls_profile ?? data.tlsProfile ?? "").trim().toLowerCase(),
    protections: data.protections || data.baseline?.protections || {},
  };
});

const antiBanTlsTagType = computed(() => {
  if (antiBanBaseline.value.tlsProfile === "apple_safari") return "success";
  if (antiBanBaseline.value.tlsProfile === "stdlib") return "warning";
  return "info";
});

const antiBanTlsLabel = computed(() => {
  if (antiBanBaseline.value.tlsProfile === "apple_safari") return t("securitySec.antiBan.tlsProfileSafari");
  if (antiBanBaseline.value.tlsProfile === "stdlib") return t("securitySec.antiBan.tlsProfileStdlib");
  return t("securitySec.antiBan.tlsProfileUnknown");
});

const antiBanProtectionItems = computed(() => {
  const prot = antiBanBaseline.value.protections || {};
  return [
    { key: "shared_fallback_disabled", label: t("securitySec.antiBan.protFallbackDisabled"), enabled: antiBanBaseline.value.sharedFallbackDisabled },
    { key: "egress_cascade_breaker", label: t("securitySec.antiBan.protCascadeBreaker"), enabled: Boolean(prot.egress_cascade_breaker ?? true) },
    { key: "gsa_retry_hardening", label: t("securitySec.antiBan.protGsaHardening"), enabled: Boolean(prot.gsa_retry_hardening ?? true) },
    { key: "store_retry_hardening", label: t("securitySec.antiBan.protStoreHardening"), enabled: Boolean(prot.store_retry_hardening ?? true) },
    { key: "sensitive_op_pacing", label: t("securitySec.antiBan.protOpPacing"), enabled: Boolean(prot.sensitive_op_pacing ?? true) },
    { key: "proxy_fail_closed", label: t("securitySec.antiBan.protProxyFailClosed"), enabled: Boolean(prot.proxy_fail_closed ?? true) },
    { key: "otp_no_replay", label: t("securitySec.antiBan.protOtpNoReplay"), enabled: Boolean(prot.otp_no_replay) },
    { key: "egress_breaker_persisted", label: t("securitySec.antiBan.protBreakerPersisted"), enabled: Boolean(prot.egress_breaker_persisted) },
    { key: "risk_lookup_fail_closed", label: t("securitySec.antiBan.protRiskFailClosed"), enabled: Boolean(prot.risk_lookup_fail_closed) },
    { key: "cross_account_egress_pacing", label: t("securitySec.antiBan.protCrossAccountPacing"), enabled: Boolean(prot.cross_account_egress_pacing) },
    { key: "geo_consistency_check", label: t("securitySec.antiBan.protGeoConsistency"), enabled: Boolean(prot.geo_consistency_check) },
    { key: "account_warmup_curve", label: t("securitySec.antiBan.protWarmupCurve"), enabled: Boolean(prot.account_warmup_curve) },
    { key: "apple_tls_fingerprint", label: t("securitySec.antiBan.protAppleTls"), enabled: Boolean(prot.apple_tls_fingerprint) },
    { key: "sidecar_chain_proxy", label: t("securitySec.antiBan.protSidecarChainProxy"), enabled: Boolean(prot.sidecar_chain_proxy) },
  ];
});

function syncAntiBanForm(policy = {}) {
  antiBanForm.panic_stop = Boolean(policy?.panic_stop);
  antiBanForm.panic_stop_reason = String(policy?.panic_stop_reason ?? "");
  antiBanForm.require_dedicated_proxy = Boolean(policy?.require_dedicated_proxy);
  antiBanForm.egress_cascade_threshold = Number(policy?.egress_cascade_threshold ?? 2);
  antiBanForm.egress_cascade_window_sec = Number(policy?.egress_cascade_window_sec ?? 1800);
  antiBanForm.egress_cooldown_sec = Number(policy?.egress_cooldown_sec ?? 1800);
  antiBanForm.egress_cross_account_spacing_ms = Number(policy?.egress_cross_account_spacing_ms ?? 4000);
  antiBanForm.sensitive_op_min_spacing_ms = Number(policy?.sensitive_op_min_spacing_ms ?? 1000);
  antiBanForm.block_cross_region_sensitive = Boolean(policy?.block_cross_region_sensitive);
  antiBanForm.block_datacenter_sensitive = Boolean(policy?.block_datacenter_sensitive);
  antiBanForm.warmup_enabled = policy?.warmup_enabled !== undefined ? Boolean(policy.warmup_enabled) : true;
  antiBanForm.warmup_stage0_hours = Number(policy?.warmup_stage0_hours ?? 24);
  antiBanForm.warmup_stage0_hourly_limit = Number(policy?.warmup_stage0_hourly_limit ?? 4);
  antiBanForm.warmup_stage1_hours = Number(policy?.warmup_stage1_hours ?? 72);
  antiBanForm.warmup_stage1_hourly_limit = Number(policy?.warmup_stage1_hourly_limit ?? 12);
  antiBanForm.reprovision_daily_limit = Number(policy?.reprovision_daily_limit ?? 2);
}

async function loadRiskGraph() {
  if (!securityActive) return;
  riskGraphLoading.value = true;
  riskGraphError.value = null;
  try {
    const graph = await getAntiBanRiskGraph({ bypassCache: true });
    if (!securityActive) return;
    antiBanRiskGraph.value = graph?.risk_graph || graph || {};
  } catch (err) {
    if (securityActive) riskGraphError.value = err;
  } finally {
    if (securityActive) riskGraphLoading.value = false;
  }
}

async function refreshAntiBanRuntime() {
  if (!securityActive) return;
  riskGraphLoading.value = true;
  riskGraphError.value = null;
  try {
    const [overviewRes, graphRes] = await Promise.allSettled([
      getAntiBanOverview({ bypassCache: true }),
      getAntiBanRiskGraph({ bypassCache: true }),
    ]);
    if (!securityActive) return;
    if (overviewRes.status === "fulfilled" && overviewRes.value && typeof overviewRes.value === "object") {
      antiBanOverview.value = overviewRes.value;
    }
    if (graphRes.status === "fulfilled") {
      antiBanRiskGraph.value = graphRes.value?.risk_graph || graphRes.value || {};
    } else if (overviewRes.status === "fulfilled" && overviewRes.value?.risk_graph && typeof overviewRes.value.risk_graph === "object") {
      antiBanRiskGraph.value = overviewRes.value.risk_graph;
    } else if (graphRes.status === "rejected") {
      riskGraphError.value = graphRes.reason;
    }
  } finally {
    if (securityActive) riskGraphLoading.value = false;
  }
}

async function loadAntiBan() {
  if (!securityActive) return;
  const seq = ++antiBanLoadSeq;
  antiBanLoading.value = true;
  antiBanError.value = null;
  try {
    const data = await getAntiBanOverview({ bypassCache: true });
    if (!securityActive || seq !== antiBanLoadSeq) return;
    if (!data || typeof data !== "object") {
      throw new Error(tt("防封控策略响应格式异常", "Invalid anti-ban policy response"));
    }
    antiBanOverview.value = data;
    syncAntiBanForm(data?.policy || data);
    antiBanLoaded.value = true;
    if (data?.risk_graph && typeof data.risk_graph === "object") {
      antiBanRiskGraph.value = data.risk_graph;
      riskGraphError.value = null;
    } else {
      void loadRiskGraph();
    }
  } catch (err) {
    if (securityActive && seq === antiBanLoadSeq) antiBanError.value = err;
  } finally {
    if (securityActive && seq === antiBanLoadSeq) antiBanLoading.value = false;
  }
}

async function saveAntiBanPolicy() {
  if (!canOpenKeyWizard.value || !antiBanLoaded.value || antiBanSaving.value) return;
  antiBanSaving.value = true;
  antiBanError.value = null;
  try {
    const updated = await updateAntiBanPolicy({ ...antiBanForm }, auth.state.csrfToken);
    syncAntiBanForm(updated?.policy || updated);
    antiBanLoaded.value = true;
    ElMessage.success(t("securitySec.antiBan.policySavedToast"));
    await loadAntiBan();
  } catch (err) {
    antiBanError.value = err;
  } finally {
    antiBanSaving.value = false;
  }
}

async function togglePanicStop() {
  if (!canOpenKeyWizard.value || !antiBanLoaded.value || antiBanSaving.value) return;
  const next = !antiBanForm.panic_stop;
  try {
    await ElMessageBox.confirm(
      next ? t("securitySec.antiBan.panicEnableConfirm") : t("securitySec.antiBan.panicDisableConfirm"),
      t("securitySec.antiBan.panicCardTitle"),
      {
        type: next ? "error" : "warning",
        confirmButtonText: next ? t("securitySec.antiBan.panicEnableBtn") : t("securitySec.antiBan.panicDisableBtn"),
        cancelButtonText: tt("取消", "Cancel"),
      },
    );
  } catch {
    return;
  }
  antiBanSaving.value = true;
  antiBanError.value = null;
  try {
    const updated = await updateAntiBanPolicy({ ...antiBanForm, panic_stop: next }, auth.state.csrfToken);
    syncAntiBanForm(updated?.policy || updated);
    ElMessage.success(next ? t("securitySec.antiBan.panicEnabledToast") : t("securitySec.antiBan.panicDisabledToast"));
    await loadAntiBan();
  } catch (err) {
    antiBanError.value = err;
  } finally {
    antiBanSaving.value = false;
  }
}

let securityActive = true;
let sessionsController = null;
watch(() => route.query?.tab, (tab) => {
  if (securityActive) activeTab.value = resolveTab(tab);
});
watch(activeTab, (tab) => {
  if (tab === "password") void loadSessions();
  else cancelSessionLoad();
  if (tab === "antiban") void loadAntiBan();
});

function selectTab(next) {
  activeTab.value = next;
  const query = { ...route.query };
  if (next === "keyring" || next === "operators" || next === "antiban") {
    query.tab = next;
  } else {
    delete query.tab;
  }
  void router.replace({ name: "security", query });
}

const form = reactive({ currentPassword: "", newPassword: "", confirmPassword: "" });
const newPasswordBytes = computed(() => utf8Length(form.newPassword));
const passwordStrength = computed(() => {
  const val = String(form.newPassword || "");
  const bytes = newPasswordBytes.value;
  if (!val) return { level: 0, label: tt("待输入", "Empty") };
  if (bytes < 12) return { level: 1, label: tt("长度不足（≥12 字节）", "Too short (≥12 bytes)") };
  if (bytes > 72) return { level: 1, label: tt("超出上限（≤72 字节）", "Too long (≤72 bytes)") };
  let classes = 0;
  if (/[a-z]/.test(val)) classes += 1;
  if (/[A-Z]/.test(val)) classes += 1;
  if (/\d/.test(val)) classes += 1;
  if (/[^A-Za-z0-9]/.test(val)) classes += 1;
  if (bytes >= 20 && classes >= 3) return { level: 4, label: tt("极高", "Very Strong") };
  if (bytes >= 16 && classes >= 3) return { level: 3, label: tt("强", "Strong") };
  if (classes >= 2 || bytes >= 16) return { level: 2, label: tt("中等", "Fair") };
  return { level: 1, label: tt("偏弱（建议混合大小写/数字/符号）", "Weak (mix case, digits & symbols)") };
});

const sessions = ref([]);
const sessionsLoading = ref(false);
const sessionsLoaded = ref(false);
const sessionsError = ref(null);
const revokingSessionId = ref("");

function summarizeSessionClient(sess) {
  const ua = String(sess.userAgent || "").trim();
  let agent = tt("Web 管理终端", "Web Client");
  if (/iPhone|iPad/i.test(ua)) agent = tt("iOS 移动浏览器", "iOS Safari");
  else if (/Android/i.test(ua)) agent = tt("Android 移动浏览器", "Android Browser");
  else if (/Edg\//i.test(ua)) agent = tt("Edge 桌面浏览器", "Desktop Edge");
  else if (/Chrome\//i.test(ua)) agent = tt("Chrome 桌面浏览器", "Desktop Chrome");
  else if (/Firefox\//i.test(ua)) agent = tt("Firefox 桌面浏览器", "Desktop Firefox");
  else if (/Safari\//i.test(ua)) agent = tt("macOS Safari 浏览器", "macOS Safari");
  return sess.ip ? `${agent} (${sess.ip})` : agent;
}

function formatSessionTiming(sess) {
  const parts = [];
  if (sess.createdAt && formatTime(sess.createdAt) !== "-") parts.push(tt(`登录于 ${formatTime(sess.createdAt)}`, `Signed in ${formatTime(sess.createdAt)}`));
  if (sess.lastSeenAt && formatTime(sess.lastSeenAt) !== "-") parts.push(tt(`活跃 ${formatTime(sess.lastSeenAt)}`, `Active ${formatTime(sess.lastSeenAt)}`));
  else if (sess.expiresAt && formatTime(sess.expiresAt) !== "-") parts.push(tt(`有效至 ${formatTime(sess.expiresAt)}`, `Expires ${formatTime(sess.expiresAt)}`));
  return parts.join(" · ") || tt(`会话 #${String(sess.id).slice(0, 8)}`, `Session #${String(sess.id).slice(0, 8)}`);
}

function cancelSessionLoad() {
  sessionsController?.abort();
  sessionsController = null;
  sessionsLoading.value = false;
}

async function loadSessions() {
  if (!securityActive || activeTab.value !== "password") return;
  sessionsController?.abort();
  const controller = new AbortController();
  sessionsController = controller;
  sessionsLoading.value = true;
  sessionsError.value = null;
  try {
    const list = await listAdminSessions({ signal: controller.signal });
    if (sessionsController !== controller) return;
    sessions.value = Array.isArray(list) ? list : [];
    sessionsLoaded.value = true;
  } catch (err) {
    if (sessionsController !== controller) return;
    sessionsError.value = err || new Error(tt("在线会话列表读取失败", "Failed to load active sessions"));
  } finally {
    if (sessionsController === controller) {
      sessionsController = null;
      sessionsLoading.value = false;
    }
  }
}

async function handleRevokeSession(sess) {
  if (!sess?.id || revokingSessionId.value) return;
  revokingSessionId.value = sess.id;
  const isCurrentSession = Boolean(sess.current);
  let logoutSplashToken = 0;
  try {
    if (isCurrentSession) {
      ElMessage.closeAll();
      logoutSplashToken = triggerLogoutTransitionSplash({ source: "revoke-current-session" })?.token || 0;
      await auth.logout({ checked: true });
      await router.replace({ name: "login" });
      return;
    }
    await revokeAdminSession(sess.id, auth.state.csrfToken);
    ElMessage.success(tt("已注销指定登录会话", "Session revoked"));
    await loadSessions();
  } catch (err) {
    if (isCurrentSession && logoutSplashToken) {
      cancelTransitionSplash("revoke-current-session-failed", { token: logoutSplashToken });
    }
    submitError.value = err;
  } finally {
    revokingSessionId.value = "";
  }
}

function validateNewPassword(_, value, callback) {
  const length = utf8Length(value);
  if (length < 12 || length > 72) {
    callback(new Error(tt("新密码长度需在 12 到 72 字节之间", "New password must be 12–72 UTF-8 bytes")));
    return;
  }
  callback();
}

function validateConfirmation(_, value, callback) {
  if (!value) {
    callback(new Error(tt("请再次输入新密码", "Please confirm the new password")));
    return;
  }
  if (value !== form.newPassword) {
    callback(new Error(tt("两次输入的新密码不一致", "Passwords do not match")));
    return;
  }
  callback();
}

const rules = computed(() => ({
  currentPassword: [{ required: true, message: tt("请填写当前密码", "Enter current password"), trigger: "blur" }],
  newPassword: [{ required: true, validator: validateNewPassword, trigger: ["blur", "change"] }],
  confirmPassword: [{ required: true, validator: validateConfirmation, trigger: ["blur", "change"] }],
}));

function clearPasswords() {
  Object.assign(form, { currentPassword: "", newPassword: "", confirmPassword: "" });
}

async function submit() {
  if (!submitLock.acquire()) return;
  submitting.value = true;
  let logoutSplashToken = 0;
  try {
    submitError.value = null;
    const valid = await formRef.value?.validate().catch(() => false);
    if (!valid) return;
    await updatePassword(
      {
        current_password: form.currentPassword,
        new_password: form.newPassword,
        confirm_password: form.confirmPassword,
      },
      auth.state.csrfToken,
    );
    clearPasswords();
    ElMessage.closeAll();
    logoutSplashToken = triggerLogoutTransitionSplash({ source: "password-changed" })?.token || 0;
    auth.clearSession({ checked: true });
    await router.replace({ name: "login", query: { notice: "password_changed" } });
  } catch (error) {
    if (logoutSplashToken) {
      cancelTransitionSplash("password-changed-redirect-failed", { token: logoutSplashToken });
    }
    clearPasswords();
    submitError.value = error;
    await nextTick();
    formRef.value?.clearValidate();
  } finally {
    submitting.value = false;
    submitLock.release();
  }
}

onMounted(() => {
  if (activeTab.value === "password") void loadSessions();
  if (activeTab.value === "antiban") void loadAntiBan();
});

onActivated(() => {
  if (securityActive) return;
  securityActive = true;
  const tab = resolveTab(route.query?.tab);
  if (tab === activeTab.value && tab === "password") void loadSessions();
  if (tab === activeTab.value && tab === "antiban") void loadAntiBan();
  activeTab.value = tab;
  if (tab === "keyring" && !wizardOpen.value) keyringRefreshNonce.value += 1;
});

function pauseSecurity() {
  securityActive = false;
  cancelSessionLoad();
}
onDeactivated(pauseSecurity);
onBeforeUnmount(pauseSecurity);
</script>

<style scoped>
.security-page { position: relative; min-width: 0; max-width: 100%; }
.security-ambient {
  display: none !important;
  background: none !important;
}
.security-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px 16px;
  padding: 14px 20px;
  min-width: 0;
}
.security-header__controls {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
  min-width: 0;
  max-width: 100%;
}
.security-header__controls .lg-segmented { max-width: 100%; overflow-x: auto; }
.security-form, .security-policy-card { border: 1px solid var(--lg-rim-mid-2, var(--glass-border)); }
.security-password-grid {
  display: grid;
  grid-template-columns: minmax(0, 1.15fr) minmax(280px, 0.85fr);
  gap: 20px;
  align-items: start;
}
.security-policy-card { display: flex; flex-direction: column; gap: 12px; }
.security-policy-card__title { margin: 0; font-size: 15px; font-weight: 700; color: var(--lg-text-strong, var(--text)); word-break: keep-all; }
.security-policy-list { list-style: none; margin: 2px 0 0; padding: 0; display: flex; flex-direction: column; gap: 10px; }
.security-policy-list li {
  display: flex; flex-direction: column; gap: 3px; padding: 10px 12px; border-radius: 10px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.security-policy-list strong { font-size: 13px; color: var(--lg-text-strong, var(--text)); }
.security-policy-list span { font-size: 12.5px; line-height: 1.5; color: var(--lg-text-body, var(--text-secondary)); text-wrap: pretty; }
.pwd-strength { display: grid; gap: 6px; width: 100%; margin-top: 6px; }
.pwd-strength__bars { display: grid; grid-template-columns: repeat(4, 1fr); gap: 6px; }
.pwd-strength__bar { height: 5px; border-radius: 999px; background: var(--lg-track-bg, var(--border)); transition: background-color 180ms ease; }
.pwd-strength__bar.is-lv-1 { background: var(--danger); }
.pwd-strength__bar.is-lv-2 { background: var(--warning); }
.pwd-strength__bar.is-lv-3 { background: var(--primary); }
.pwd-strength__bar.is-lv-4 { background: var(--success); }
.pwd-strength__text { font-size: 12px; color: var(--lg-text-body, var(--text-secondary)); }
.security-sessions { margin-top: 6px; padding-top: 12px; border-top: 1px solid var(--lg-page-card-rim, var(--border)); display: grid; gap: 8px; }
.security-sessions__head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.security-sessions__title { margin: 0; font-size: 13.5px; font-weight: 700; color: var(--lg-text-strong, var(--text)); }
.security-sessions__list { list-style: none; margin: 0; padding: 0; display: grid; gap: 8px; }
.security-sessions__item {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; padding: 9px 11px;
  border-radius: 10px; border: 1px solid var(--lg-page-card-rim, var(--border));
}
.security-sessions__meta { display: grid; gap: 2px; min-width: 0; }
.security-sessions__line { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; font-size: 12.5px; }
.security-sessions__meta small { font-size: 11.5px; color: var(--lg-text-subtle, var(--text-secondary)); }
.antiban-panel {
  display: flex;
  flex-direction: column;
  gap: 16px;
  min-width: 0;
}
.antiban-head,
.antiban-panic-card,
.antiban-card {
  border-radius: 16px;
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  border: 1px solid var(--lg-rim-mid-2, var(--glass-border));
}
.antiban-head {
  flex-direction: row;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
}
.antiban-head__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.antiban-title,
.antiban-panic-card h3,
.antiban-card h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.antiban-panic-card.is-panic-active {
  border-color: var(--lg-err-rim, var(--danger));
  background: var(--lg-err-bg, var(--glass-bg));
}
.antiban-panic-card__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
}
.antiban-panic-card__status {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
}
.antiban-grid {
  display: grid;
  grid-template-columns: minmax(0, 1.15fr) minmax(280px, 0.85fr);
  gap: 16px;
  align-items: start;
}
.antiban-switch-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border-radius: 12px;
  margin-bottom: 14px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.antiban-switch-row strong {
  display: block;
  font-size: 13.5px;
  color: var(--lg-text-strong, var(--text));
}
.antiban-switch-row .field-help {
  margin: 3px 0 0;
}
.antiban-warmup-box {
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  margin-top: 6px;
  margin-bottom: 10px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.antiban-warmup-box__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}
.antiban-warmup-box__head strong {
  display: block;
  font-size: 13.5px;
  color: var(--lg-text-strong, var(--text));
}
.antiban-warmup-box__head .field-help {
  margin: 3px 0 0;
}
.antiban-fields.is-dimmed {
  opacity: 0.58;
}
.antiban-tls-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 9px 12px;
  border-radius: 10px;
  font-size: 13px;
  font-weight: 600;
  color: var(--lg-text-strong, var(--text));
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.antiban-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 4px 12px;
}
.antiban-kpis {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}
.antiban-kpi {
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.antiban-kpi small {
  font-size: 11.5px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.antiban-kpi strong {
  font-size: 18px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.antiban-kpi strong.is-danger-num {
  color: var(--lg-err-fg, var(--danger));
}
.antiban-kpi__mode {
  font-size: 13.5px !important;
}
.antiban-prot-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.antiban-prot-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  border-radius: 10px;
  font-size: 13px;
  color: var(--lg-text-body, var(--text));
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
@media (max-width: 900px) {
  .security-password-grid,
  .antiban-grid { grid-template-columns: minmax(0, 1fr); }
}
@media (max-width: 640px) {
  .antiban-fields { grid-template-columns: minmax(0, 1fr); }
}
.security-page :deep(.el-table), .security-page :deep(pre), .security-page :deep(.code-block) {
  min-width: 0; max-width: 100%; overflow-x: auto;
}
@media (max-width: 640px) {
  .security-header__controls { width: 100%; }
  .security-header__controls .lg-segmented {
    width: 100%; flex-wrap: wrap; overflow-x: visible; border-radius: 14px; padding: 4px; gap: 4px;
  }
  .security-header__controls .lg-segmented__thumb { display: none; }
  .security-header__controls .lg-segmented__btn {
    flex: 1 1 auto; justify-content: center; border-radius: 10px; white-space: nowrap;
  }
  .security-header__controls .lg-segmented__btn.is-active {
    background: var(--lg-seg-thumb-bg, var(--lg-popper-bg, rgba(255, 255, 255, 0.92)));
    box-shadow: var(--lg-seg-thumb-shadow, 0 2px 6px rgba(15, 23, 42, 0.12));
  }
}
</style>
