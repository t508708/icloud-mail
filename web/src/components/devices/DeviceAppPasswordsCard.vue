<template>
  <section class="td-vault-card td-tabular-nums lg-crystal-panel lg-conic-rim" :aria-label="dcTt('应用专用密码托管', 'App-Specific Passwords')">
    <header class="td-vault-card__head">
      <div class="td-vault-card__title-group">
        <span class="td-vault-card__eyebrow">{{ dcTt("凭据加密托管", "Encrypted Credentials") }}</span>
        <div class="td-vault-card__title-row">
          <h3>{{ dcTt("应用专用密码托管", "App-Specific Passwords") }}</h3>
          <el-tag size="small" type="info" effect="plain" class="td-tabular-nums">
            {{ dcTt("有效 {active} / 共 {total}", "Active {active} / Total {total}", { active: activeCount, total: items.length }) }}
          </el-tag>
        </div>
        <p>{{ dcTt("密码在服务端加密保存，列表仅展示脱敏掩码，永不回显明文。", "Passwords are encrypted at rest; only masked hints are displayed.") }}</p>
      </div>
      <div class="td-vault-card__actions">
        <el-button size="small" plain :loading="loading" :disabled="!canViewAccount" @click="reload()">
          {{ dcTt("刷新", "Refresh") }}
        </el-button>
        <el-button
          v-if="canManageAccount && !unsupported"
          size="small"
          type="primary"
          :plain="formExpanded"
          :disabled="!canManageAccount || submitting"
          @click="toggleCreateForm"
        >
          {{ formExpanded ? dcTt("收起面板", "Collapse") : dcTt("托管 / 签发新专用密码", "Manage / Issue App Password") }}
        </el-button>
      </div>
    </header>

    <div v-if="!canManageAccount" class="td-vault-card__rbac-note lg-crystal-subrow" role="note">
      <el-tag size="small" type="info" effect="plain">{{ dcTt("只读视角", "Read-Only") }}</el-tag>
      <span>{{ dcTt("当前会话缺少该账号的管理权限，已隐藏添加与吊销操作。", "Current session lacks account management permission; write actions are hidden.") }}</span>
    </div>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div v-if="visibleOneTimeSecret && canManageAccount" class="td-secret-box" role="region" :aria-label="dcTt('一次性应用专用密码', 'One-Time App Password')">
      <div class="td-secret-box__head">
        <div>
          <strong>{{ dcTt("一次性明文凭据（请立即复制保存）", "One-Time Password (Copy & Save Now)") }}</strong>
          <p>
            {{ dcTt("标签", "Label") }} <code>{{ secretMeta?.label || "-" }}</code>
            <template v-if="secretMeta?.keyId"> · {{ dcTt("密钥", "Key") }} <code>{{ secretMeta.keyId }}</code></template>
            <template v-if="secretMeta?.boundImap"> · {{ dcTt("已同步绑定 IMAP 收信凭据", "Bound to IMAP receiving") }}</template>
          </p>
        </div>
        <el-tag size="small" type="warning" effect="light">{{ dcTt("关闭即销毁", "Shown Once") }}</el-tag>
      </div>
      <div class="td-secret-box__value-row">
        <code class="td-secret-box__code td-tabular-nums">{{ visibleOneTimeSecret }}</code>
        <div class="td-secret-box__btns">
          <el-button size="small" type="primary" :disabled="!canManageAccount" @click="copyOneTimeSecret">
            {{ copiedOnce ? dcTt("已复制", "Copied") : dcTt("复制专用密码", "Copy Password") }}
          </el-button>
          <el-button size="small" plain :disabled="!canManageAccount" @click="destroyOneTimeSecret">
            {{ dcTt("关闭并销毁", "Dismiss") }}
          </el-button>
        </div>
      </div>
      <small class="td-secret-box__foot">
        {{ dcTt("仅暂存于当前页面内存，关闭后列表只保留脱敏掩码。", "Held in memory only; closing leaves only the masked hint.") }}
      </small>
    </div>

    <form v-if="formExpanded && canManageAccount && !unsupported" class="td-vault-form lg-crystal-subrow" @submit.prevent="submitCreate">
      <div class="td-vault-form__grid">
        <label class="td-vault-form__field">
          <span>{{ dcTt("凭据标签（必填）", "Label (Required)") }}</span>
          <el-input v-model="draftLabel" size="small" maxlength="120" required :placeholder="dcTt('例如：icloud-mail-daemon', 'e.g. icloud-mail-daemon')" :disabled="submitting" />
        </label>
        <label class="td-vault-form__field">
          <span>{{ dcTt("Apple 应用专用密码（必填，粘贴自动规范化）", "Apple App-Specific Password (Required)") }}</span>
          <el-input
            v-model="draftManualPassword"
            size="small"
            type="password"
            show-password
            required
            autocomplete="new-password"
            :placeholder="dcTt('粘贴 xxxx-xxxx-xxxx-xxxx', 'Paste xxxx-xxxx-xxxx-xxxx')"
            :disabled="submitting"
            @blur="handlePasswordBlur"
          />
          <small v-if="(passwordTouched || draftManualPassword) && !passwordCheck.valid" class="td-vault-form__err" role="alert">
            {{ passwordCheck.message }}
          </small>
          <small v-else-if="draftManualPassword && passwordCheck.hint" class="td-vault-form__hint">
            {{ passwordCheck.hint }}
          </small>
        </label>
      </div>
      <div class="td-vault-form__footer">
        <el-checkbox v-model="draftBindImap" :disabled="!canManageAccount || submitting">
          {{ dcTt("同步设为该账号的 IMAP 收信密码", "Also bind as this account's IMAP password") }}
        </el-checkbox>
        <div class="td-vault-form__submit">
          <el-button size="small" :disabled="!canManageAccount || submitting" @click="closeCreateForm">
            {{ dcTt("取消", "Cancel") }}
          </el-button>
          <el-button
            size="small"
            type="primary"
            native-type="submit"
            :loading="submitting"
            :disabled="!canManageAccount || submitting || !draftLabel.trim() || !draftManualPassword.trim() || !passwordCheck.valid"
          >
            {{ dcTt("确认加密托管", "Save Encrypted") }}
          </el-button>
        </div>
      </div>
    </form>

    <div v-if="unsupported" class="td-vault-card__degraded lg-crystal-subrow" role="status">
      <strong>{{ dcTt("专用密码托管接口未启用", "App Password Endpoint Unavailable") }}</strong>
      <p>{{ dcTt("当前服务端未启用应用专用密码托管接口，待后端虚拟设备能力扩展启用。", "App-specific password management is not enabled on this server.") }}</p>
    </div>
    <el-skeleton v-else-if="loading && !items.length" :rows="3" animated />
    <div v-else-if="!items.length" class="td-vault-card__empty lg-crystal-subrow">
      <p>{{ dcTt("当前账号暂无托管的应用专用密码。", "No managed app-specific passwords for this account.") }}</p>
      <span v-if="canManageAccount">{{ dcTt("点击右上角「托管 / 签发新专用密码」粘贴 Apple 生成的专用密码进行加密托管。", "Click 'Manage / Issue App Password' above to encrypt and store an Apple app-specific password.") }}</span>
    </div>
    <div v-else class="td-vault-list" role="list">
      <div
        v-for="item in items"
        :key="item.id || item.label"
        class="td-vault-row lg-crystal-subrow"
        :class="{ 'is-revoked': item.status === 'revoked' }"
        data-optical-row="1"
        role="listitem"
      >
        <div class="td-vault-row__main">
          <div class="td-vault-row__title">
            <strong>{{ item.label }}</strong>
            <el-tag size="small" :type="item.status === 'active' ? 'success' : 'info'" effect="plain">
              {{ item.status === "active" ? dcTt("有效", "Active") : dcTt("已吊销", "Revoked") }}
            </el-tag>
            <el-tag v-if="isItemImapBound(item)" size="small" type="primary" effect="plain">
              {{ dcTt("IMAP 已绑定", "IMAP Bound") }}
            </el-tag>
          </div>
          <div class="td-vault-row__meta td-tabular-nums">
            <span>{{ dcTt("掩码：", "Mask: ") }}<code class="td-tabular-nums">{{ item.masked_hint }}</code></span>
            <span>{{ dcTt("密钥：", "Key: ") }}<code class="td-tabular-nums">{{ item.key_id }}</code></span>
            <span>{{ dcTt("最近核验：", "Last verified: ") }}{{ item.last_verified_at ? formatTime(item.last_verified_at, { seconds: true }) : dcTt("尚未核验", "Not verified yet") }}</span>
          </div>
        </div>
        <div v-if="canManageAccount && item.status === 'active' && item.id" class="td-vault-row__ops">
          <el-popconfirm
            :title="dcTt('确认吊销该应用专用密码？关联的 IMAP 凭据也将一并解除。', 'Revoke this app-specific password and unbind IMAP credentials?')"
            :confirm-button-text="dcTt('确认吊销', 'Revoke')"
            :cancel-button-text="dcTt('取消', 'Cancel')"
            confirm-button-type="danger"
            @confirm="handleRevoke(item)"
          >
            <template v-slot:reference>
              <el-button
                size="small"
                type="danger"
                plain
                :loading="revokingId === item.id"
                :disabled="!canManageAccount || Boolean(revokingId && revokingId !== item.id)"
              >
                {{ dcTt("吊销", "Revoke") }}
              </el-button>
            </template>
          </el-popconfirm>
        </div>
      </div>
    </div>
  </section>
</template>

<script setup>
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import {
  createAccountScopedResourceLoader,
  createDeviceAppPassword,
  createOneTimeSecretVault,
  dcTt,
  isDeviceCapabilityUnsupportedError,
  listDeviceAppPasswords,
  normalizeAppleAppPasswordInput,
  revokeDeviceAppPassword,
  validateAppleAppPasswordInput,
} from "../../api/admin.js";
import { useAuth } from "../../stores/auth.js";
import { copyText } from "../../utils/clipboard.js";
import { formatTime } from "../../utils/format.js";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  csrfToken: { type: String, default: "" },
});
const emit = defineEmits(["updated"]);

const auth = useAuth();
const secretVault = createOneTimeSecretVault();
const secretRevision = ref(0);
const copiedOnce = ref(false);
const loading = ref(false);
const submitting = ref(false);
const revokingId = ref("");
const unsupported = ref(false);
const error = ref(null);
const items = ref([]);
const formExpanded = ref(false);
const draftLabel = ref("icloud-mail-daemon");
const draftManualPassword = ref("");
const passwordTouched = ref(false);
const draftBindImap = ref(true);
let alive = true;
let createAbortController = null;
let revokeAbortController = null;

const canViewAccount = computed(() => !auth.state.sessionChecked || auth.canAccount(props.accountId, "view"));
const canManageAccount = computed(() => auth.canAccount(props.accountId, "manage_account"));
const activeCount = computed(() => items.value.filter((item) => item.status === "active").length);
const visibleOneTimeSecret = computed(() => (secretRevision.value, secretVault.read()));
const secretMeta = computed(() => (secretRevision.value, secretVault.meta()));
const passwordCheck = computed(() => validateAppleAppPasswordInput(draftManualPassword.value, { required: true }));

const isItemImapBound = (item) =>
  item?.bound_imap === true || item?.is_imap_bound === true || item?.imap_bound === true;

function handlePasswordBlur() {
  passwordTouched.value = true;
  const check = validateAppleAppPasswordInput(draftManualPassword.value, { required: true });
  if (check.valid && check.normalized) draftManualPassword.value = check.normalized;
}

function abortPendingMutations() {
  createAbortController?.abort(); createAbortController = null;
  revokeAbortController?.abort(); revokeAbortController = null;
}

function destroyOneTimeSecret() {
  secretVault.destroy(); copiedOnce.value = false; secretRevision.value += 1;
}

function toggleCreateForm() {
  if (!canManageAccount.value) return;
  formExpanded.value = !formExpanded.value;
  passwordTouched.value = false;
  if (!formExpanded.value) draftManualPassword.value = "";
}

function closeCreateForm() {
  formExpanded.value = false; passwordTouched.value = false; draftManualPassword.value = "";
}

const loader = createAccountScopedResourceLoader(listDeviceAppPasswords, { getCurrentAccountId: () => props.accountId });
let activeAccountKey = "";
let dataOwnerKey = "";

function clearDataState() {
  dataOwnerKey = ""; items.value = []; unsupported.value = false; error.value = null; loading.value = false;
}

function resetAccountScopedState(nextAccountKey = String(props.accountId ?? "").trim()) {
  activeAccountKey = nextAccountKey;
  loader.cancel(); abortPendingMutations(); destroyOneTimeSecret(); clearDataState(); closeCreateForm();
  draftLabel.value = "icloud-mail-daemon"; draftBindImap.value = true; submitting.value = false; revokingId.value = "";
}

async function reload() {
  const currentKey = String(props.accountId ?? "").trim();
  if (currentKey !== activeAccountKey) resetAccountScopedState(currentKey);
  if (!canViewAccount.value) { loader.cancel(); clearDataState(); return; }
  await loader.load(props.accountId, {
    onReset: clearDataState,
    onStart: () => { if (dataOwnerKey !== currentKey) { items.value = []; unsupported.value = false; } loading.value = true; error.value = null; },
    onSuccess: (data) => { dataOwnerKey = currentKey; unsupported.value = false; items.value = Array.isArray(data?.items) ? data.items : []; },
    onUnsupported: () => { dataOwnerKey = ""; unsupported.value = true; items.value = []; error.value = null; },
    onError: (err) => { if (dataOwnerKey !== currentKey) items.value = []; error.value = err; },
    onFinally: () => { loading.value = false; },
  });
}

async function copyOneTimeSecret() {
  if (!canManageAccount.value) return;
  const secret = secretVault.read();
  if (!secret) return;
  const ok = await copyText(secret);
  copiedOnce.value = ok;
  ElMessage[ok ? "success" : "warning"](
    ok
      ? dcTt("应用专用密码已复制到剪贴板", "App-specific password copied")
      : dcTt("自动复制受限，请手动选中复制", "Auto-copy blocked; please select and copy manually"),
  );
}

async function submitCreate() {
  passwordTouched.value = true;
  if (!canManageAccount.value || submitting.value || !draftLabel.value.trim()) return;
  const validated = validateAppleAppPasswordInput(draftManualPassword.value, { required: true });
  if (!validated.valid) { error.value = new Error(validated.message); return; }
  const targetAccountId = String(props.accountId ?? "").trim();
  const label = draftLabel.value.trim();
  const normalizedSecret = normalizeAppleAppPasswordInput(draftManualPassword.value);
  const bindImap = Boolean(draftBindImap.value);
  draftManualPassword.value = "";
  passwordTouched.value = false;
  createAbortController?.abort();
  const controller = new AbortController();
  createAbortController = controller;
  submitting.value = true;
  error.value = null;

  try {
    const result = await createDeviceAppPassword(
      targetAccountId,
      { label, bind_imap: bindImap, app_password: normalizedSecret },
      props.csrfToken || auth.state.csrfToken,
      { signal: controller.signal },
    );
    if (!alive || controller.signal.aborted || String(props.accountId ?? "").trim() !== targetAccountId) return;
    const boundImapApplied = Boolean(result?.bound_imap ?? result?.bind_imap ?? bindImap);
    if (result.one_time_secret) {
      secretVault.reveal(result.one_time_secret, { label: result.item.label, keyId: result.item.key_id, boundImap: boundImapApplied });
      copiedOnce.value = false;
      secretRevision.value += 1;
    }
    formExpanded.value = false;
    draftLabel.value = "icloud-mail-daemon";
    draftBindImap.value = true;
    await reload();
    emit("updated");
    ElMessage.success(
      boundImapApplied
        ? dcTt("专用密码已加密托管并绑定 IMAP 收信", "App password saved and bound to IMAP")
        : dcTt("专用密码已加密托管", "App password saved"),
    );
  } catch (err) {
    if (!alive || controller.signal.aborted || err?.name === "AbortError" || String(props.accountId ?? "").trim() !== targetAccountId) return;
    if (isDeviceCapabilityUnsupportedError(err)) { unsupported.value = true; formExpanded.value = false; return; }
    error.value = err;
  } finally {
    if (createAbortController === controller) createAbortController = null;
    if (alive && String(props.accountId ?? "").trim() === targetAccountId) submitting.value = false;
  }
}

async function handleRevoke(item) {
  if (!canManageAccount.value || !item?.id || revokingId.value) return;
  const targetAccountId = String(props.accountId ?? "").trim();
  revokeAbortController?.abort();
  const controller = new AbortController();
  revokeAbortController = controller;
  revokingId.value = item.id;
  error.value = null;

  try {
    await revokeDeviceAppPassword(targetAccountId, item.id, props.csrfToken || auth.state.csrfToken, { signal: controller.signal });
    if (!alive || controller.signal.aborted || String(props.accountId ?? "").trim() !== targetAccountId) return;
    await reload();
    emit("updated");
    ElMessage.success(dcTt("已吊销专用密码「{label}」", "Revoked app password \"{label}\"", { label: item.label }));
  } catch (err) {
    if (!alive || controller.signal.aborted || err?.name === "AbortError" || String(props.accountId ?? "").trim() !== targetAccountId) return;
    if (isDeviceCapabilityUnsupportedError(err)) { unsupported.value = true; return; }
    error.value = err;
  } finally {
    if (revokeAbortController === controller) revokeAbortController = null;
    if (alive && String(props.accountId ?? "").trim() === targetAccountId) revokingId.value = "";
  }
}

watch(() => props.accountId, (nextId) => {
  resetAccountScopedState(String(nextId ?? "").trim());
  if (canViewAccount.value) void reload();
}, { immediate: true, flush: "sync" });

onBeforeUnmount(() => {
  alive = false; abortPendingMutations(); loader.dispose(); destroyOneTimeSecret(); draftManualPassword.value = "";
});

defineExpose({ reload });
</script>

<style scoped>
.td-tabular-nums { font-variant-numeric: tabular-nums; }
.td-vault-card { border-radius: 16px; padding: 16px 18px; display: flex; flex-direction: column; gap: 12px; }
.td-vault-card__head, .td-secret-box__head, .td-vault-form__footer { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; flex-wrap: wrap; }
.td-vault-form__footer { align-items: center; }
.td-vault-card__title-group { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; }
.td-vault-card__eyebrow { display: block; font-size: 11px; font-weight: 700; letter-spacing: 0.05em; text-transform: uppercase; color: var(--el-color-primary); line-height: 1.35; }
.td-vault-card__title-row, .td-vault-card__actions, .td-secret-box__btns, .td-vault-form__submit { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.td-vault-card__title-row h3 { margin: 0; font-size: 15px; font-weight: 700; line-height: 1.35; color: var(--el-text-color-primary); }
.td-vault-card__title-group p { margin: 0; font-size: 12px; line-height: 1.55; color: var(--el-text-color-secondary); }
.td-vault-card__rbac-note { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; padding: 8px 12px; border-radius: 10px; font-size: 12px; line-height: 1.5; color: var(--el-text-color-secondary); }
.td-secret-box { border: 1px solid var(--el-color-warning-light-5); border-radius: 12px; background: var(--el-color-warning-light-9); padding: 14px 16px; display: flex; flex-direction: column; gap: 8px; }
.td-secret-box__head strong { display: block; font-size: 13px; line-height: 1.4; color: var(--el-text-color-primary); }
.td-secret-box__head p { margin: 4px 0 0; font-size: 12px; line-height: 1.5; color: var(--el-text-color-regular); }
.td-secret-box__value-row { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; padding: 8px 10px; border-radius: 8px; background: var(--lg-fill-1, transparent); border: 1px solid var(--el-border-color-lighter); }
.td-secret-box__code { font-size: 14px; font-weight: 700; letter-spacing: 0.04em; color: var(--el-text-color-primary); word-break: break-all; }
.td-secret-box__foot { font-size: 11px; line-height: 1.5; color: var(--el-text-color-secondary); }
.td-vault-form { border-radius: 12px; padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; }
.td-vault-form__grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 10px; }
.td-vault-form__field { display: flex; flex-direction: column; gap: 5px; font-size: 12px; color: var(--el-text-color-regular); }
.td-vault-form__err { font-size: 11px; color: var(--el-color-danger); }
.td-vault-form__hint { font-size: 11px; color: var(--el-color-warning); }
.td-vault-card__degraded, .td-vault-card__empty { border: 1px dashed var(--el-border-color); border-radius: 12px; padding: 14px 16px; display: flex; flex-direction: column; gap: 6px; font-size: 12px; line-height: 1.55; color: var(--el-text-color-secondary); }
.td-vault-card__degraded strong { display: block; font-size: 13px; line-height: 1.4; color: var(--el-text-color-primary); }
.td-vault-card__degraded p, .td-vault-card__empty p { margin: 0; }
.td-vault-list { display: flex; flex-direction: column; gap: 8px; }
.td-vault-row { border-radius: 10px; padding: 10px 12px; display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
.td-vault-row.is-revoked { opacity: 0.68; }
.td-vault-row__main { min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.td-vault-row__title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 13px; color: var(--el-text-color-primary); }
.td-vault-row__meta { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; font-size: 12px; color: var(--el-text-color-secondary); }
</style>
