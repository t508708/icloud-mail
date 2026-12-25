<template>
  <el-dialog
    :model-value="modelValue"
    :title="t('securitySec.wizardTitle')"
    width="min(740px, calc(100vw - 24px))"
    class="key-wizard-dialog lg-dialog-surface lg-tier-3"
    destroy-on-close
    append-to-body
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <div class="wizard-shell lg-tabular lg-tabular-nums">
      <RequestAlert v-if="error" :error="error" closable @close="error = null" />

      <nav class="wizard-stepper" :aria-label="tt('主密钥轮换四步引导', '4-Step Master Key Rotation')">
        <button
          v-for="item in wizard.steps"
          :key="item.step"
          type="button"
          class="wizard-step-pill lg-crystal-subrow"
          :class="[`is-${item.status}`, { 'is-selected': viewingStep === item.step }]"
          :aria-current="viewingStep === item.step ? 'step' : undefined"
          @click="selectStep(item.step)"
        >
          <span class="wizard-step-pill__badge">{{ item.status === "done" ? "✓" : item.step }}</span>
          <span class="wizard-step-pill__label">{{ item.shortLabel }}</span>
        </button>
      </nav>

      <div v-if="!canManageKeys" class="wizard-loading">
        <p class="wizard-desc">{{ tt("当前角色未授予全局密钥环管理权限（manage_keys）。", "Global keyring permission (manage_keys) is required to run key rotation.") }}</p>
      </div>

      <div v-else-if="loading && !rawInventory" class="wizard-loading">
        <el-skeleton :rows="4" animated role="status" :aria-label="tt('正在读取加密密钥环状态', 'Loading keyring inventory')" />
      </div>

      <template v-else>
        <div class="wizard-summary-strip lg-crystal-subrow">
          <span>{{ tt("当前活跃密钥：", "Active key: ") }}<code>{{ wizard.activeKeyId }}</code></span>
          <span>{{ tt("已加载密钥环：", "Loaded ring: ") }}<code>{{ wizard.loadedKeyIds.length ? wizard.loadedKeyIds.join(", ") : wizard.activeKeyId }}</code></span>
          <span>v2 {{ tt("写入：", "writes: ") }}<strong :class="wizard.v2WriteEnabled ? 'is-ok' : 'is-warn'">{{ wizard.v2WriteEnabled ? tt("已启用", "Enabled") : tt("未启用", "Disabled") }}</strong></span>
          <span>{{ tt("旧密钥待迁：", "Legacy pending: ") }}<strong :class="wizard.remainingOldKeyCount === 0 ? 'is-ok' : 'is-warn'">{{ tt(`${wizard.remainingOldKeyCount} 条`, `${wizard.remainingOldKeyCount}`) }}</strong></span>
        </div>

        <section v-if="viewingStep === 1" class="wizard-stage lg-crystal-subrow" aria-labelledby="wizard-step-1-title">
          <div class="wizard-stage__head">
            <h3 id="wizard-step-1-title">{{ tt("步骤 ①：追加挂载新命名密钥到密钥环（保持原活跃写入不变）", "Step 1: Append New Named Key to Keyring (Keep Active Key)") }}</h3>
            <span class="lg-badge" :class="wizard.corruptCount > 0 || wizard.reusingExistingKeyId ? 'lg-badge--err' : wizard.currentStep > 1 ? 'lg-badge--ok' : 'lg-badge--info'">
              {{
                wizard.corruptCount > 0
                  ? tt(`阻断：损坏 ${wizard.corruptCount} 条`, `Blocked: ${wizard.corruptCount} corrupt`)
                  : wizard.reusingExistingKeyId
                    ? tt("阻断：禁止复用已加载 ID", "Blocked: ID already loaded")
                    : wizard.currentStep > 1
                      ? tt("核验已通过", "Verified")
                      : tt("待挂载新密钥", "Pending Mount")
              }}
            </span>
          </div>

          <p class="wizard-desc">
            {{ tt("请先备份数据库与现用密钥。步骤 ① 仅将新密钥追加至密钥环并保持原 ICLOUD_API_ACTIVE_KEY_ID 不变，待加载核验通过后再于步骤 ② 切换写入。", "Back up your database and existing keys first. Step 1 only appends the new key to the keyring while keeping ICLOUD_API_ACTIVE_KEY_ID unchanged.") }}
          </p>

          <label class="wizard-field">
            <span>{{ tt("新命名密钥标识（kid，2–48 位字母/数字/下划线/连字符，禁止复用或填 primary）", "New Named Key ID (kid: 2–48 alphanumeric/_/-, cannot reuse loaded IDs or 'primary')") }}</span>
            <div class="wizard-field__inline">
              <el-input v-model="proposedKeyId" maxlength="48" :placeholder="tt('例如：k20261205', 'e.g. k20261205')" style="max-width: 240px" @input="userEditedKeyId = true" />
              <span v-if="!validKeyId" class="wizard-field__err">{{ tt("请输入合法命名密钥 ID（不可含点号或使用 primary）", "Enter a valid key ID (no dots, cannot be 'primary')") }}</span>
              <span v-else-if="wizard.reusingExistingKeyId" class="wizard-field__err">{{ wizard.keyIdConflictReason }}</span>
            </div>
          </label>

          <div v-if="!validKeyId" class="wizard-code-box lg-crystal-subrow">
            <strong class="is-warn">{{ tt("请先输入合法的新命名密钥 ID", "Enter a Valid Key ID First") }}</strong>
            <p class="wizard-desc">{{ tt("确认无冲突后将自动生成 32 字节随机密钥命令与挂载配置片段。", "Key generation commands and config snippets appear once a valid unused ID is entered.") }}</p>
          </div>

          <div v-else-if="wizard.reusingExistingKeyId" class="wizard-code-box lg-crystal-subrow">
            <strong class="is-err">{{ tt("已拦截密钥生成预览", "Key Generation Locked") }}</strong>
            <p class="wizard-desc">
              <code>{{ proposedKeyId }}</code> {{ tt(`已存在于当前密钥环（${wizard.loadedKeyIds.join(", ") || wizard.activeKeyId}）中。请换用全新 ID；若已完成挂载请进入步骤 ②。`, `is already loaded in the active keyring (${wizard.loadedKeyIds.join(", ") || wizard.activeKeyId}). Pick a fresh ID, or proceed to Step 2 if you just mounted it.`) }}
            </p>
          </div>

          <div v-else-if="!wizard.canGenerateKeyMaterial && wizard.keyLoadedInRing" class="wizard-code-box lg-crystal-subrow">
            <div class="wizard-code-box__bar">
              <strong class="is-ok">{{ tt("目标密钥已加载就绪 · 已锁定生成指引", "Target Key Loaded · Generation Locked") }}</strong>
              <el-button size="small" type="primary" plain @click="selectStep(2)">{{ tt("前往步骤 ② 切换激活", "Go to Step 2") }}</el-button>
            </div>
            <p class="wizard-desc">
              <code>{{ wizard.targetKeyId }}</code> {{ tt("已在密钥环加载就绪，为防覆盖现用材料已锁定生成指引，请直接前往步骤 ② 切换激活。", "is already loaded in the keyring; generation snippets are locked to protect live key material. Proceed to Step 2.") }}
            </p>
          </div>

          <template v-else-if="wizard.canGenerateKeyMaterial">
            <div class="wizard-code-box lg-crystal-subrow">
              <div class="wizard-code-box__bar">
                <strong>{{ tt("1. 生成 32 字节随机密钥", "1. Generate 32-Byte Random Secret") }}</strong>
                <el-button size="small" link type="primary" @click="copyText(commandPreview.generateCommand)">{{ tt("复制命令", "Copy") }}</el-button>
              </div>
              <pre class="wizard-pre">$ {{ commandPreview.generateCommand }}</pre>
              <small class="is-warn">⚠️ {{ commandPreview.mutualExclusionWarning }}</small>
            </div>

            <div class="wizard-code-box lg-crystal-subrow">
              <div class="wizard-code-box__bar">
                <strong>{{ tt("2A. 环境变量内联模式（ICLOUD_API_MASTER_KEY_RING）", "2A. Inline Env Mode (ICLOUD_API_MASTER_KEY_RING)") }}</strong>
                <el-button size="small" link type="primary" @click="copyText(commandPreview.step1InlineSnippet)">{{ tt("复制内联配置", "Copy Inline") }}</el-button>
              </div>
              <pre class="wizard-pre">{{ commandPreview.step1InlineSnippet }}</pre>
            </div>

            <div class="wizard-code-box lg-crystal-subrow">
              <div class="wizard-code-box__bar">
                <strong>{{ tt("2B. 密钥环文件模式（ICLOUD_API_MASTER_KEY_RING_FILE，二选一互斥）", "2B. Keyring File Mode (ICLOUD_API_MASTER_KEY_RING_FILE, mutually exclusive)") }}</strong>
                <el-button size="small" link type="primary" @click="copyText(commandPreview.step1FileSnippet)">{{ tt("复制文件配置", "Copy File Mode") }}</el-button>
              </div>
              <pre class="wizard-pre">{{ commandPreview.step1FileSnippet }}</pre>
            </div>
          </template>

          <ul class="wizard-checklist">
            <li :class="wizard.corruptCount === 0 ? 'is-ok' : 'is-err'">
              {{ tt("基线零损坏核验：", "Zero-corruption check: ") }}{{ wizard.corruptCount === 0 ? tt("通过（0 损坏）", "Passed (0 corrupt)") : tt(`存在 ${wizard.corruptCount} 条损坏，禁止推进`, `${wizard.corruptCount} corrupt rows blocking rotation`) }}
            </li>
            <li :class="wizard.reusingExistingKeyId ? 'is-err' : wizard.keyLoadedInRing ? 'is-ok' : 'is-warn'">
              {{ tt("密钥环挂载核验：", "Keyring mount check: ") }}{{
                wizard.reusingExistingKeyId
                  ? wizard.keyIdConflictReason
                  : wizard.keyLoadedInRing
                    ? tt(`已检测到目标密钥加载（${wizard.namedLoadedKeys.join(", ") || wizard.activeKeyId}）`, `Target key loaded (${wizard.namedLoadedKeys.join(", ") || wizard.activeKeyId})`)
                    : wizard.targetKeyId && wizard.activeIsNamed
                      ? tt(`尚未检测到 ${wizard.targetKeyId}（当前加载 ${wizard.loadedKeyIds.join(", ") || wizard.activeKeyId}），追加配置重启后点击同步`, `${wizard.targetKeyId} not yet detected (loaded: ${wizard.loadedKeyIds.join(", ") || wizard.activeKeyId}); append, restart, and sync`)
                      : tt("尚未检测到新命名密钥，请追加配置重启后刷新核验", "New named key not detected yet; append config, restart, and sync")
              }}
            </li>
          </ul>
        </section>

        <section v-else-if="viewingStep === 2" class="wizard-stage lg-crystal-subrow" aria-labelledby="wizard-step-2-title">
          <div class="wizard-stage__head">
            <h3 id="wizard-step-2-title">{{ tt("步骤 ②：切换活跃写入密钥至新命名密钥", "Step 2: Switch Active Write Key") }}</h3>
            <span class="lg-badge" :class="wizard.currentStep > 2 ? 'lg-badge--ok' : 'lg-badge--warn'">
              {{ wizard.currentStep > 2 ? tt("活跃写入已就绪", "Active Write Ready") : tt("待切换活跃密钥", "Pending Activation") }}
            </span>
          </div>

          <p class="wizard-desc">
            {{ tt("开启 ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true 并将 ICLOUD_API_ACTIVE_KEY_ID 切换至新密钥后重启服务（存量旧密文保持无损双读）。", "Set ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true and point ICLOUD_API_ACTIVE_KEY_ID to the new key, then restart (existing records remain readable).") }}
          </p>

          <div class="wizard-code-box lg-crystal-subrow">
            <div class="wizard-code-box__bar">
              <strong>{{ tt("切换活跃写入密钥配置片段", "Activate New Write Key Snippet") }}</strong>
              <el-button size="small" link type="primary" @click="copyText(commandPreview.step2ActivateSnippet)">{{ tt("复制配置", "Copy") }}</el-button>
            </div>
            <pre class="wizard-pre">{{ commandPreview.step2ActivateSnippet }}</pre>
          </div>

          <ul class="wizard-checklist">
            <li :class="wizard.v2WriteEnabled ? 'is-ok' : 'is-warn'">
              {{ tt("v2 信封写入：", "v2 envelope writes: ") }}{{ wizard.v2WriteEnabled ? tt("已开启", "Enabled") : tt("未开启（需设 ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true）", "Disabled (set ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true)") }}
            </li>
            <li :class="wizard.activeIsNamed && (!wizard.targetKeyId || wizard.activeKeyId === wizard.targetKeyId) ? 'is-ok' : 'is-warn'">
              {{ tt("活跃写入密钥：", "Active write key: ") }}<code>{{ wizard.activeKeyId }}</code>
              {{
                wizard.activeIsNamed && (!wizard.targetKeyId || wizard.activeKeyId === wizard.targetKeyId)
                  ? tt("（已切至目标命名主密钥）", " (switched to target named key)")
                  : wizard.activeIsNamed
                    ? tt(`（仍为 ${wizard.activeKeyId}，请切至 "${wizard.targetKeyId}" 后重启）`, ` (still ${wizard.activeKeyId}; set "${wizard.targetKeyId}" and restart)`)
                    : tt("（仍为 primary，请切换后重启）", " (still primary; switch and restart)")
              }}
            </li>
          </ul>
        </section>

        <section v-else-if="viewingStep === 3" class="wizard-stage lg-crystal-subrow" aria-labelledby="wizard-step-3-title">
          <div class="wizard-stage__head">
            <h3 id="wizard-step-3-title">{{ tt("步骤 ③：在线批量重加密至旧密钥归零", "Step 3: Online Batch Re-encryption") }}</h3>
            <span class="lg-badge" :class="wizard.jobBusy ? 'lg-badge--info' : wizard.remainingOldKeyCount === 0 && wizard.activeIsNamed ? 'lg-badge--ok' : 'lg-badge--warn'">
              {{ wizard.jobBusy ? tt("重加密运行中", "Running") : wizard.remainingOldKeyCount === 0 && wizard.activeIsNamed ? tt("旧密钥已归零", "0 Remaining") : tt(`待迁 ${wizard.remainingOldKeyCount} 条`, `${wizard.remainingOldKeyCount} Pending`) }}
            </span>
          </div>

          <p class="wizard-desc">
            {{ tt(`将 ${wizard.protectedTableCount} 张表 ${wizard.protectedColumnCount} 项加密列中的旧密文在线重包装为 `, `Re-wraps legacy ciphertexts across ${wizard.protectedTableCount} tables / ${wizard.protectedColumnCount} columns under `) }}<code>{{ wizard.activeKeyId }}</code>{{ tt("，无需停机。", " online without downtime.") }}
          </p>

          <div class="wizard-progress-card lg-crystal-subrow">
            <div class="wizard-progress-card__meta">
              <span>{{ tt("覆盖进度：", "Coverage: ") }}<strong>{{ formatPct(wizard.progressPct) }}</strong></span>
              <span>{{ tt("剩余旧密文：", "Remaining legacy: ") }}<strong>{{ wizard.remainingOldKeyCount }}</strong></span>
            </div>
            <div class="wizard-bar" role="progressbar" :aria-valuenow="wizard.progressPct" aria-valuemin="0" aria-valuemax="100">
              <div class="wizard-bar__fill" :class="wizard.remainingOldKeyCount === 0 && wizard.activeIsNamed ? 'is-ok' : 'is-active'" :style="{ width: `${Math.min(100, Math.max(0, wizard.progressPct))}%` }" />
            </div>
            <small v-if="wizard.model.job" class="wizard-job-note">
              {{ tt("最近任务：", "Latest job: ") }}<code>{{ wizard.model.job.status || "idle" }}</code>
              <template v-if="jobCounts.total > 0">
                · {{ tt(`扫描 ${jobCounts.processed} / ${jobCounts.total}`, `Scanned ${jobCounts.processed}/${jobCounts.total}`) }}
                <template v-if="jobCounts.alreadyCurrent > 0">{{ tt(`（重加密 ${jobCounts.rotated}，原已最新 ${jobCounts.alreadyCurrent}）`, ` (${jobCounts.rotated} rotated, ${jobCounts.alreadyCurrent} current)`) }}</template>
              </template>
            </small>
          </div>

          <div class="wizard-inline-actions">
            <el-button type="primary" :disabled="!canManageKeys || !wizard.canStartReencrypt || Boolean(submitting)" :loading="submitting === 'reencrypt'" @click="handleStartReencrypt">
              {{ wizard.jobBusy ? tt("重加密执行中…", "Re-encrypting…") : tt("启动 / 续跑在线重加密", "Start / Resume Re-encryption") }}
            </el-button>
            <el-button :icon="Refresh" :disabled="!canManageKeys" :loading="loading" @click="refreshWizardState()">{{ tt("刷新进度", "Refresh") }}</el-button>
          </div>
        </section>

        <section v-else class="wizard-stage lg-crystal-subrow" aria-labelledby="wizard-step-4-title">
          <div class="wizard-stage__head">
            <h3 id="wizard-step-4-title">{{ tt("步骤 ④：安全退役旧主密钥与回滚确认", "Step 4: Retire Old Master Key") }}</h3>
            <span class="lg-badge" :class="wizard.isCompleted ? 'lg-badge--ok' : wizard.canRetireOldKey ? 'lg-badge--ok' : 'lg-badge--warn'">
              {{ wizard.isCompleted ? tt("已完成安全退役", "Retired") : wizard.canRetireOldKey ? tt("满足退役门禁", "Ready to Retire") : tt("门禁锁定", "Gate Locked") }}
            </span>
          </div>

          <ul class="wizard-checklist">
            <li :class="wizard.remainingOldKeyCount === 0 && wizard.activeIsNamed ? 'is-ok' : 'is-warn'">
              {{ tt("旧密钥引用归零：", "Legacy references: ") }}{{ wizard.remainingOldKeyCount === 0 && wizard.activeIsNamed ? tt("0 条残留", "0 remaining") : tt(`尚余 ${wizard.remainingOldKeyCount} 条`, `${wizard.remainingOldKeyCount} remaining`) }}
            </li>
            <li :class="wizard.rejectUnkeyedTokens ? 'is-ok' : 'is-warn'">
              {{ tt("无 kid 旧版令牌拦截：", "Unkeyed token blocking: ") }}{{ wizard.rejectUnkeyedTokens ? tt("已开启", "Enabled") : tt("未开启（退役前须收紧）", "Disabled (required before retirement)") }}
              <el-button
                v-if="canManageKeys && !wizard.rejectUnkeyedTokens && wizard.canEnableStrictTokens"
                size="small"
                type="warning"
                plain
                style="margin-left: 8px"
                :disabled="!canManageKeys || Boolean(submitting)"
                :loading="submitting === 'reject_on'"
                @click="handleEnableStrictTokens"
              >
                {{ tt("一键开启拦截", "Enable Strict Blocking") }}
              </el-button>
            </li>
          </ul>

          <div class="wizard-rollback-box lg-crystal-subrow">
            <strong>{{ tt("回滚兜底说明", "Rollback Guidance") }}</strong>
            <p>{{ wizard.rollbackGuidance.beforeRetire }}</p>
            <p>{{ wizard.rollbackGuidance.afterRetire }}</p>
            <pre class="wizard-pre">{{ commandPreview.rollbackSnippet }}</pre>
          </div>

          <el-checkbox v-if="!wizard.isCompleted" v-model="confirmBackupChecked" class="wizard-confirm-checkbox">
            {{ tt("已确认新主密钥 ", "I confirm new key ") }}<code>{{ wizard.activeKeyId }}</code>{{ tt(" 与原密钥冷备均已离线归档，知晓退役后不可恢复无标识令牌放行", " and prior key backups are archived offline; primary retirement is permanent") }}
          </el-checkbox>

          <div class="wizard-inline-actions">
            <el-button
              type="danger"
              class="wizard-retire-btn"
              :disabled="!canManageKeys || wizard.isCompleted || !wizard.canRetireOldKey || !confirmBackupChecked || Boolean(submitting)"
              :loading="submitting === 'retire'"
              @click="handleRetirePrimary"
            >
              {{ wizard.isCompleted ? tt("初代 primary 主密钥已退役", "Primary Master Key Retired") : tt("确认安全退役旧主密钥 (primary)", "Confirm Primary Key Retirement") }}
            </el-button>
          </div>
        </section>
      </template>
    </div>

    <template #footer>
      <div class="wizard-footer">
        <el-button :icon="Refresh" :disabled="!canManageKeys" :loading="loading" @click="refreshWizardState({ syncStep: true })">
          {{ tt("同步盘点状态", "Sync Status") }}
        </el-button>
        <div class="wizard-footer__nav">
          <el-button :disabled="viewingStep <= 1" @click="viewingStep = Math.max(1, viewingStep - 1)">{{ tt("上一步", "Back") }}</el-button>
          <el-button v-if="viewingStep < 4" type="primary" plain @click="viewingStep = Math.min(4, viewingStep + 1)">{{ tt("下一步", "Next") }}</el-button>
          <el-button @click="$emit('update:modelValue', false)">{{ tt("关闭", "Close") }}</el-button>
        </div>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, ref, watch } from "vue";

import { getKeyRotationInventory, getKeyRotationStatus, retirePrimaryMasterKey, setRejectUnkeyedTokens, startKeyRotation } from "../../api/admin.js";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { createActionLock, createLatestRequestGate } from "../../utils/asyncState.js";
import { copyText as copyTextToClipboard } from "../../utils/clipboard.js";
import { formatPct, resolveKeyRotationJobCounts } from "../../utils/cryptoCutover.js";
import { buildKeyRotationCommandPreview, defaultProposedKeyId, evaluateKeyRotationWizard, isValidProposedKeyId } from "../../utils/keyRotationWizard.js";
import { createLiveRefresh } from "../../utils/liveRefresh.js";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
});
const emit = defineEmits(["update:modelValue", "updated"]);

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const auth = useAuth();
const loading = ref(false);
const submitting = ref("");
const error = ref(null);
const rawInventory = ref(null);
const rawStatus = ref(null);
const proposedKeyId = ref(defaultProposedKeyId());
const viewingStep = ref(1);
const userPickedStep = ref(false);
const userEditedKeyId = ref(false);
const baselineLoadedKeyIds = ref(null);
const confirmBackupChecked = ref(false);
let syncingProposedKeyId = false;

function setServerProposedKeyId(nextId) {
  syncingProposedKeyId = true;
  proposedKeyId.value = nextId;
  syncingProposedKeyId = false;
}

watch(proposedKeyId, () => { if (!syncingProposedKeyId) userEditedKeyId.value = true; }, { flush: "sync" });

const loadGate = createLatestRequestGate();
const actionLock = createActionLock();
let alive = true;
let loadAbortCtrl = null;

const canManageKeys = computed(() => auth.can("manage_keys") && auth.canAccount(0, "manage_keys"));
const validKeyId = computed(() => isValidProposedKeyId(proposedKeyId.value));
const baseWizard = computed(() => {
  void isEnglish.value;
  return evaluateKeyRotationWizard(rawInventory.value || {}, rawStatus.value);
});
const effectiveProposedKeyId = computed(() => {
  const trimmed = String(proposedKeyId.value ?? "").trim();
  if (!trimmed) return "";
  if (userEditedKeyId.value) return trimmed;
  if (!baseWizard.value.isCompleted && baseWizard.value.currentStep > 1 && !userPickedStep.value) return "";
  if (viewingStep.value === 1 || baseWizard.value.isCompleted) return trimmed;
  return "";
});
const wizard = computed(() => {
  void isEnglish.value;
  return evaluateKeyRotationWizard(rawInventory.value || {}, rawStatus.value, {
    proposedKeyId: effectiveProposedKeyId.value,
    baselineLoadedKeyIds: baselineLoadedKeyIds.value,
  });
});
const jobCounts = computed(() => (typeof resolveKeyRotationJobCounts === "function" ? resolveKeyRotationJobCounts(wizard.value?.model?.job) : { total: 0, processed: 0, rotated: 0, alreadyCurrent: 0 }));
const commandPreview = computed(() => {
  void isEnglish.value;
  return buildKeyRotationCommandPreview(wizard.value.targetKeyId || proposedKeyId.value, {
    loadedKeyIds: wizard.value.loadedKeyIds,
    activeKeyId: wizard.value.activeKeyId,
  });
});

function selectStep(step) {
  viewingStep.value = step;
  userPickedStep.value = true;
}

async function copyText(text) {
  const ok = await copyTextToClipboard(text);
  if (ok) ElMessage.success(tt("已复制配置命令", "Copied to clipboard"));
  else ElMessage.warning(tt("复制失败，请手动选中复制", "Copy failed. Please copy manually."));
}

async function refreshWizardState({ silent = false, syncStep = false } = {}) {
  if (!canManageKeys.value) return false;
  if (!props.modelValue || !alive) return false;
  loadAbortCtrl?.abort();
  const ctrl = new AbortController();
  loadAbortCtrl = ctrl;
  const ticket = loadGate.begin("key-wizard");
  if (!silent) { loading.value = true; error.value = null; }
  try {
    const [invRes, statusRes] = await Promise.all([
      getKeyRotationInventory({ signal: ctrl.signal }),
      getKeyRotationStatus({ signal: ctrl.signal }).catch(() => null),
    ]);
    if (!alive || ctrl.signal.aborted || !loadGate.isCurrent(ticket)) return false;
    rawInventory.value = invRes;
    rawStatus.value = statusRes;
    const serverActiveKeyId = String(invRes?.active_key_id ?? "").trim();
    const serverLoadedIds = Array.isArray(invRes?.loaded_key_ids)
      ? invRes.loaded_key_ids.map((k) => String(k ?? "").trim()).filter(Boolean)
      : [];
    if (baselineLoadedKeyIds.value === null) {
      const initialKnown = Array.from(new Set([...serverLoadedIds, serverActiveKeyId].filter(Boolean)));
      baselineLoadedKeyIds.value = initialKnown;
      if (!userEditedKeyId.value) {
        const currentTrimmed = String(proposedKeyId.value ?? "").trim();
        if (!isValidProposedKeyId(currentTrimmed) || initialKnown.includes(currentTrimmed)) {
          setServerProposedKeyId(defaultProposedKeyId(new Date(), initialKnown));
        }
      }
    }
    if (syncStep || (!userPickedStep.value && !(silent && userEditedKeyId.value && viewingStep.value === 1 && !validKeyId.value))) {
      viewingStep.value = wizard.value.currentStep;
    }
    return true;
  } catch (err) {
    if (!alive || ctrl.signal.aborted || err?.name === "AbortError" || !loadGate.isCurrent(ticket)) return false;
    if (!silent) error.value = err;
    return false;
  } finally {
    if (alive && loadAbortCtrl === ctrl && !silent) loading.value = false;
  }
}

const liveRefresh = createLiveRefresh(() => refreshWizardState({ silent: true }), {
  intervalMs: 3000,
  getIntervalMs: () => (wizard.value.jobBusy ? 3000 : 15000),
});

async function handleStartReencrypt() {
  if (!canManageKeys.value) return;
  if (!wizard.value.canStartReencrypt || !actionLock.acquire()) return;
  submitting.value = "reencrypt";
  error.value = null;
  try {
    await startKeyRotation(auth.state.csrfToken);
    if (!alive) return;
    ElMessage.success(tt("已触发后台在线重加密任务", "Online batch re-encryption started"));
    emit("updated");
    await refreshWizardState();
  } catch (err) {
    if (alive) error.value = err;
  } finally {
    submitting.value = "";
    actionLock.release();
  }
}

async function handleEnableStrictTokens() {
  if (!canManageKeys.value) return;
  if (!wizard.value.canEnableStrictTokens || !actionLock.acquire()) return;
  submitting.value = "reject_on";
  error.value = null;
  try {
    await setRejectUnkeyedTokens(true, auth.state.csrfToken);
    if (!alive) return;
    ElMessage.success(tt("已开启无 kid 旧版令牌拦截", "Unkeyed legacy tokens blocked"));
    emit("updated");
    await refreshWizardState();
  } catch (err) {
    if (alive) error.value = err;
  } finally {
    submitting.value = "";
    actionLock.release();
  }
}

async function handleRetirePrimary() {
  if (!canManageKeys.value) return;
  if (!wizard.value.canRetireOldKey || !confirmBackupChecked.value || !actionLock.acquire()) return;
  submitting.value = "retire";
  error.value = null;
  try {
    await retirePrimaryMasterKey(auth.state.csrfToken);
    if (!alive) return;
    ElMessage.success(tt("旧主密钥已完成安全退役", "Old master key retired"));
    emit("updated");
    await refreshWizardState({ syncStep: true });
  } catch (err) {
    if (alive) error.value = err;
  } finally {
    submitting.value = "";
    actionLock.release();
  }
}

watch(
  () => props.modelValue,
  (open) => {
    if (open && canManageKeys.value) {
      userPickedStep.value = false;
      userEditedKeyId.value = false;
      baselineLoadedKeyIds.value = null;
      confirmBackupChecked.value = false;
      setServerProposedKeyId(defaultProposedKeyId());
      void refreshWizardState({ syncStep: true });
      liveRefresh.start({ immediate: false });
    } else {
      liveRefresh.stop();
      loadAbortCtrl?.abort();
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  alive = false;
  liveRefresh.stop();
  loadAbortCtrl?.abort();
  loadGate.deactivate();
});
</script>

<style scoped>
:global(.key-wizard-dialog) { max-width: calc(100vw - 24px); overflow: hidden; }
:global(.key-wizard-dialog .el-dialog__body) { max-height: min(74vh, 680px); overflow-y: auto; overflow-x: hidden; }
.wizard-shell { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; min-width: 0; max-width: 100%; font-variant-numeric: tabular-nums lining-nums; }
.wizard-stepper { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 8px; min-width: 0; }
.wizard-step-pill {
  display: flex; align-items: center; gap: 8px; padding: 8px 10px; min-width: 0;
  border-radius: var(--lg-radius-sm, 10px); border: 1px solid var(--lg-row-border, var(--border));
  color: var(--lg-text-body);
  font-size: 12px; font-weight: 600; cursor: pointer; text-align: left;
}
.wizard-step-pill.is-selected { border-color: var(--primary); color: var(--lg-text-strong); }
.wizard-step-pill.is-done .wizard-step-pill__badge { background: var(--lg-ok-bg); color: var(--lg-ok-fg); }
.wizard-step-pill.is-active .wizard-step-pill__badge { background: var(--lg-info-bg); color: var(--lg-info-fg); }
.wizard-step-pill.is-blocked .wizard-step-pill__badge { background: var(--lg-err-bg); color: var(--lg-err-fg); }
.wizard-step-pill__badge {
  width: 20px; height: 20px; border-radius: 999px; flex-shrink: 0;
  display: inline-flex; align-items: center; justify-content: center;
  font-size: 11px; background: var(--el-fill-color);
}
.wizard-step-pill__label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.wizard-summary-strip {
  display: flex; flex-wrap: wrap; gap: 8px 16px; padding: 10px 12px;
  min-width: 0; max-width: 100%; box-sizing: border-box; overflow-wrap: anywhere;
  border-radius: var(--lg-radius-sm, 10px); border: 1px solid var(--lg-row-border);
  font-size: 12px; color: var(--lg-text-body);
}
.wizard-stage {
  display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; padding: 14px;
  min-width: 0; max-width: 100%; box-sizing: border-box;
  border-radius: var(--lg-radius-sm, 12px); border: 1px solid var(--lg-row-border);
}
.wizard-stage__head { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; min-width: 0; }
.wizard-stage__head h3 { margin: 0; font-size: 14px; font-weight: 650; min-width: 0; overflow-wrap: anywhere; }
.wizard-desc { margin: 0; font-size: 12.5px; line-height: 1.55; color: var(--lg-text-body); overflow-wrap: anywhere; }
.wizard-field { display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; font-size: 12px; color: var(--lg-text-body); min-width: 0; }
.wizard-field__inline { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; min-width: 0; }
.wizard-field__err { color: var(--lg-err-fg, var(--danger)); font-size: 12px; overflow-wrap: anywhere; }
.wizard-code-box, .wizard-rollback-box, .wizard-progress-card {
  padding: 12px; border-radius: 10px; border: 1px solid var(--lg-row-border);
  display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px;
  min-width: 0; max-width: 100%; box-sizing: border-box;
}
.wizard-code-box__bar, .wizard-progress-card__meta { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; font-size: 12px; min-width: 0; }
.wizard-pre {
  margin: 0; padding: 8px 10px; border-radius: 8px; background: rgba(0, 0, 0, 0.06);
  max-width: 100%; box-sizing: border-box;
  font-size: 11.5px; line-height: 1.5; overflow-x: auto; white-space: pre-wrap; overflow-wrap: anywhere; word-break: normal;
}
:global(html:is(.dark, [data-theme="dark"]) .wizard-pre) { background: rgba(255, 255, 255, 0.07); }
.wizard-stage code, .wizard-summary-strip code { overflow-wrap: anywhere; word-break: break-word; }
.wizard-checklist { margin: 0; padding-left: 18px; display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; font-size: 12.5px; min-width: 0; }
.wizard-checklist li { min-width: 0; overflow-wrap: anywhere; word-break: break-word; }
.wizard-checklist li.is-ok, .is-ok { color: var(--lg-ok-fg, var(--success)); }
.wizard-checklist li.is-warn, .is-warn { color: var(--lg-warn-fg, var(--warning)); }
.wizard-checklist li.is-err, .is-err { color: var(--lg-err-fg, var(--danger)); }
.wizard-bar { height: 8px; border-radius: 999px; background: var(--lg-track-bg, var(--el-fill-color)); overflow: hidden; }
.wizard-bar__fill { height: 100%; border-radius: inherit; transition: width 0.25s ease; background: var(--primary); }
.wizard-bar__fill.is-ok { background: var(--lg-ok-fg, var(--success)); }
.wizard-job-note { font-size: 11.5px; color: var(--lg-text-subtle); overflow-wrap: anywhere; }
.wizard-rollback-box p { margin: 0; font-size: 12px; line-height: 1.5; color: var(--lg-text-body); overflow-wrap: anywhere; }
.wizard-confirm-checkbox {
  display: flex; align-items: flex-start; width: 100%; max-width: 100%; min-width: 0;
  height: auto; margin-right: 0; white-space: normal; line-height: 1.5;
}
.wizard-confirm-checkbox :deep(.el-checkbox__input) { margin-top: 3px; flex-shrink: 0; }
.wizard-confirm-checkbox :deep(.el-checkbox__label) {
  flex: 1 1 0; min-width: 0; padding-left: 8px;
  white-space: normal; word-break: break-word; overflow-wrap: anywhere; line-height: 1.5;
}
.wizard-retire-btn { max-width: 100%; height: auto; white-space: normal; text-align: center; line-height: 1.4; }
.wizard-inline-actions, .wizard-footer, .wizard-footer__nav { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; min-width: 0; }
@media (max-width: 720px) { .wizard-stepper { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
</style>
