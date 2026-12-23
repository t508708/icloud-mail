<template>
  <div class="operator-rbac page-stack lg-crystal-tray" aria-labelledby="operator-rbac-title">
    <header v-liquid-specular class="lg-surface lg-tier-1 lg-motion-enter rbac-masthead lg-crystal-bar lg-conic-rim" :style="useLiquidStagger(0)">
      <div class="rbac-masthead__main">
        <h2 id="operator-rbac-title" class="rbac-masthead__title">{{ t("securitySec.operatorsTitle") }}</h2>
        <span class="lg-badge lg-badge--info lg-tabular">{{ tt(`共 ${operators.length} 人`, `${operators.length} Operators`) }}</span>
      </div>
      <div class="rbac-masthead__actions">
        <el-button size="small" :icon="Refresh" :loading="loading" @click="loadOperators">{{ tt("刷新", "Refresh") }}</el-button>
        <el-button v-if="canManageOperators" size="small" type="primary" :icon="Plus" @click="openCreateDialog">
          {{ t("securitySec.addOperatorBtn") }}
        </el-button>
      </div>
    </header>

    <RequestAlert v-if="actionError" :error="actionError" closable @close="actionError = null" />

    <div v-if="forbidden || !canManageOperators" class="lg-surface lg-tier-2 rbac-empty lg-crystal-card lg-conic-rim">
      <span class="lg-badge lg-badge--warn">{{ tt("仅限超管与密钥管理员", "Super Admin / Key Manager Only") }}</span>
      <p>{{ tt("当前账号无操作员与角色授权管理权限。", "Your account does not have permission to manage operators or role assignments.") }}</p>
    </div>

    <div v-else-if="loading && !operators.length" class="lg-surface lg-tier-2 rbac-empty lg-crystal-panel lg-conic-rim">
      <el-skeleton :rows="4" animated />
    </div>

    <template v-else>
      <section class="rbac-templates lg-crystal-tray" :aria-label="tt('预设角色模板', 'Role Templates')">
        <article v-for="(tpl, idx) in presetTemplates" :key="tpl.key" v-liquid-specular class="lg-surface lg-tier-2 rbac-tpl-card lg-crystal-card lg-conic-rim" :style="useLiquidStagger(idx + 1)">
          <div class="rbac-tpl-card__head">
            <strong class="rbac-tpl-card__title">{{ tpl.label }}</strong>
            <span class="lg-badge" :class="tpl.badgeTone">{{ roleScopeTag(tpl.key) }}</span>
          </div>
          <p class="rbac-tpl-card__desc">{{ tpl.desc }}</p>
          <small class="rbac-tpl-card__count lg-tabular">
            {{ roleMemberCount(tpl.key) > 0 ? tt(`已分配 ${roleMemberCount(tpl.key)} 人`, `${roleMemberCount(tpl.key)} assigned`) : tt("系统预置模板 · 按需分配", "Built-in template · assign on demand") }}
          </small>
        </article>
      </section>

      <section class="lg-surface lg-tier-1 rbac-table-panel lg-crystal-panel lg-conic-rim" :aria-label="tt('操作员列表', 'Operator Directory')">
        <div class="rbac-rows">
          <article v-for="op in operators" :key="op.id" class="rbac-row lg-crystal-subrow">
            <div class="rbac-row__ident">
              <div class="rbac-row__name-line">
                <strong>{{ op.username }}</strong>
                <span class="lg-badge" :class="roleMeta(op.role_template).badgeTone">{{ roleMeta(op.role_template).label }}</span>
                <span v-if="op.disabled" class="lg-badge lg-badge--err">{{ tt("已停用", "Disabled") }}</span>
                <span v-else class="lg-badge lg-badge--ok">{{ tt("启用中", "Active") }}</span>
                <span v-if="isSelf(op)" class="lg-badge lg-badge--info">{{ tt("当前会话", "Current") }}</span>
              </div>

              <dl class="rbac-row__details lg-tabular">
                <div class="rbac-row__detail-item">
                  <dt>{{ t("securitySec.colEmail") }}</dt>
                  <dd>{{ resolveOperatorEmail(op) }}</dd>
                </div>
                <div class="rbac-row__detail-item">
                  <dt>{{ t("securitySec.colLastLogin") }}</dt>
                  <dd>{{ resolveLastLoginText(op) }}</dd>
                </div>
                <div class="rbac-row__detail-item">
                  <dt>{{ t("securitySec.colPwdChangedAt") }}</dt>
                  <dd>{{ resolvePasswordChangedText(op) }}</dd>
                </div>
              </dl>

              <small class="rbac-row__scope lg-tabular">
                {{ formatGrantSummary(op) }} · {{ tt(`在线会话 ${op.active_session_count || 0}`, `Sessions ${op.active_session_count || 0}`) }} · {{ formatCreatedText(op) }}
              </small>
            </div>
            <div class="rbac-row__actions">
              <el-button size="small" link type="primary" @click="viewOperatorAudit(op)">{{ tt("审计流水", "Audit") }}</el-button>
              <el-button size="small" @click="openEditDialog(op)">{{ tt("角色与授权", "Edit Role") }}</el-button>
              <el-button size="small" :type="op.disabled ? 'success' : 'warning'" plain :disabled="isSelf(op) || isLastActiveSuperAdmin(op)" @click="toggleDisabled(op)">
                {{ op.disabled ? tt("恢复启用", "Enable") : tt("停用下线", "Disable") }}
              </el-button>
              <el-button size="small" type="danger" plain :disabled="isSelf(op) || isLastActiveSuperAdmin(op)" @click="confirmRemove(op)">
                {{ tt("删除", "Delete") }}
              </el-button>
            </div>
          </article>
        </div>
      </section>
    </template>

    <el-dialog
      v-model="dialog.visible"
      :title="dialog.editingId ? tt(`编辑操作员：${dialog.username}`, `Edit Operator: ${dialog.username}`) : t('securitySec.addOperatorBtn')"
      width="min(540px, calc(100vw - 24px))"
      class="lg-dialog-surface lg-tier-3"
      append-to-body
    >
      <form class="rbac-form" @submit.prevent="saveOperator">
        <label v-if="!dialog.editingId" class="rbac-field">
          <span>{{ t("securitySec.colUsername") }}</span>
          <el-input v-model="dialog.username" maxlength="64" :placeholder="tt('例如：ops-alice', 'e.g. ops-alice')" />
        </label>
        <label class="rbac-field">
          <span>{{ tt("联系邮箱（可选）", "Contact Email (optional)") }}</span>
          <el-input v-model="dialog.email" maxlength="128" :placeholder="tt('例如：alice@example.com', 'e.g. alice@example.com')" />
        </label>
        <label class="rbac-field">
          <span>{{ dialog.editingId ? tt("重置密码（留空保持不变）", "Reset Password (leave blank to keep)") : tt("初始密码（12–72 字节）", "Initial Password (12–72 bytes)") }}</span>
          <el-input v-model="dialog.password" type="password" show-password autocomplete="new-password" :placeholder="tt('至少 12 位强口令', 'At least 12 characters')" />
        </label>
        <label class="rbac-field">
          <span>{{ t("securitySec.colRole") }}</span>
          <el-select v-model="dialog.roleTemplate" style="width: 100%">
            <el-option v-for="tpl in allRoleOptions" :key="tpl.key" :label="tpl.label" :value="tpl.key" />
          </el-select>
        </label>
        <div v-if="dialog.roleTemplate === 'custom'" class="rbac-field">
          <span>{{ tt("全局原子权限", "Global Permissions") }}</span>
          <el-checkbox-group v-model="dialog.globalPermissions">
            <el-checkbox v-for="p in atomicPerms" :key="p.key" :label="p.key" :value="p.key">{{ p.label }}</el-checkbox>
          </el-checkbox-group>
        </div>
        <label v-if="dialog.roleTemplate !== 'super_admin'" class="rbac-field">
          <span>{{ tt("限定可见主号范围", "Scoped Accounts") }} {{ dialog.roleTemplate === "client_portal" ? tt("（必选至少 1 个）", "(at least 1 required)") : tt("（留空为全局）", "(blank = global)") }}</span>
          <el-select v-model="dialog.scopedAccountIds" multiple filterable collapse-tags collapse-tags-tooltip :placeholder="tt('选择授权主号', 'Select authorized accounts')" style="width: 100%">
            <el-option v-for="acct in accountOptions" :key="acct.id" :label="`${acct.email || acct.emailSuffix} (#${acct.id})`" :value="acct.id" />
          </el-select>
        </label>
        <label v-if="dialog.roleTemplate === 'client_portal'" class="rbac-field">
          <span>{{ tt("关联邮箱池客户端 ID（可选）", "Pool Client ID (optional)") }}</span>
          <el-input v-model="dialog.poolClientId" maxlength="128" :placeholder="tt('如：client_prod_01', 'e.g. client_prod_01')" />
        </label>
        <div class="rbac-dialog-actions">
          <el-button @click="dialog.visible = false">{{ tt("取消", "Cancel") }}</el-button>
          <el-button native-type="submit" type="primary" :loading="saving">{{ tt("保存生效", "Save") }}</el-button>
        </div>
      </form>
    </el-dialog>
  </div>
</template>

<script setup>
import { Plus, Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onBeforeUnmount, onMounted, reactive, ref } from "vue";
import { useRouter } from "vue-router";

import { createAdminOperator, deleteAdminOperator, getAllAccounts, listAdminOperators, updateAdminOperator } from "../../api/admin.js";
import { useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { ROLE_TEMPLATE_META } from "../../utils/accountRoi.js";
import { createActionLock, createLatestRequestGate } from "../../utils/asyncState.js";
import { formatTime } from "../../utils/format.js";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;

const router = useRouter();
const auth = useAuth();
const canManageOperators = computed(() => auth.can("manage_keys"));

const LOCALIZED_ROLES = computed(() => ({
  super_admin: {
    badgeTone: ROLE_TEMPLATE_META.super_admin?.badgeTone || "lg-badge--err",
    label: tt("超级管理员", "Super Admin"),
    scope: tt("全局最高权限", "Full Global"),
    desc: tt("拥有全局账号、密钥环轮换与操作员授权完整权限。", "Full control over accounts, keyring rotation, and operator permissions."),
  },
  ops: {
    badgeTone: ROLE_TEMPLATE_META.ops?.badgeTone || "lg-badge--info",
    label: tt("运维管理员", "Ops Admin"),
    scope: tt("日常运维读写", "Ops Read/Write"),
    desc: tt("可管理托管主号、隐私邮箱、二次验证审批与池计费。", "Manage accounts, aliases, verification approvals, and pool billing."),
  },
  support_readonly: {
    badgeTone: ROLE_TEMPLATE_META.support_readonly?.badgeTone || "lg-badge--ok",
    label: tt("只读审计员", "Read-Only Auditor"),
    scope: tt("全局只读巡检", "Global Read-Only"),
    desc: tt("仅可查看运行状态、邮件检索与审计流水，禁止写操作。", "Inspect telemetry, inbox records, and audit trails without write access."),
  },
  client_portal: {
    badgeTone: ROLE_TEMPLATE_META.client_portal?.badgeTone || "lg-badge--warn",
    label: tt("客户隔离门户", "Scoped Client"),
    scope: tt("指定主号隔离", "Account-Scoped"),
    desc: tt("仅限访问显式授权的指定主号收件与别名资源。", "Restricted strictly to explicitly granted accounts and aliases."),
  },
  custom: {
    badgeTone: ROLE_TEMPLATE_META.custom?.badgeTone || "lg-badge--info",
    label: tt("自定义原子角色", "Custom Role"),
    scope: tt("按需原子授权", "Granular"),
    desc: tt("按需自由组合原子权限与指定主号可见范围。", "Custom combination of atomic permissions and account scopes."),
  },
}));

const roleMeta = (key) => LOCALIZED_ROLES.value[key] || LOCALIZED_ROLES.value.custom;
const roleScopeTag = (key) => roleMeta(key).scope;
const presetTemplates = computed(() => ["super_admin", "ops", "support_readonly", "client_portal"].map((key) => ({ key, ...roleMeta(key) })));
const allRoleOptions = computed(() => [...presetTemplates.value, { key: "custom", ...roleMeta("custom") }]);
const atomicPerms = computed(() => [
  { key: "view", label: tt("查看运行状态", "View status & mail") },
  { key: "manage_account", label: tt("管理接入账号", "Manage accounts") },
  { key: "write_hme_family", label: tt("操作隐私邮箱与家庭共享", "Manage aliases & Family") },
  { key: "approve_signin", label: tt("审批二次验证", "Approve verifications") },
  { key: "manage_billing", label: tt("管理订阅与池计费", "Manage billing & pool") },
  { key: "manage_keys", label: tt("管理密钥环与角色授权", "Manage keyring & RBAC") },
]);

const operators = ref([]);
const accountOptions = ref([]);
const loading = ref(false);
const saving = ref(false);
const forbidden = ref(false);
const actionError = ref(null);
const loadGate = createLatestRequestGate();
const actionLock = createActionLock();
const dialog = reactive({
  visible: false,
  editingId: null,
  username: "",
  email: "",
  password: "",
  roleTemplate: "ops",
  poolClientId: "",
  scopedAccountIds: [],
  globalPermissions: ["view"],
});

const roleMemberCount = (key) => operators.value.filter((o) => (o.role_template || "custom") === key).length;
const isSelf = (op) => (auth.state.id && op.id === auth.state.id) || op.username === auth.state.username;
const activeSuperAdminCount = computed(() => operators.value.filter((o) => !o.disabled && o.role_template === "super_admin").length);
const isLastActiveSuperAdmin = (op) => !op.disabled && op.role_template === "super_admin" && activeSuperAdminCount.value <= 1;

function resolveOperatorEmail(op) {
  const email = String(op?.email || op?.contact_email || op?.contactEmail || "").trim();
  if (email && email !== "-") return email;
  return tt("仅用户名登录（可编辑绑定）", "Username-only (bind in Edit)");
}

function resolveLastLoginText(op) {
  const raw = op?.last_login_at || op?.lastLoginAt || op?.last_active_at || op?.last_seen_at;
  const formatted = raw ? formatTime(raw) : "-";
  if (formatted !== "-") return formatted;
  return isSelf(op) ? tt("当前在线", "Online now") : t("common.notSet");
}

function resolvePasswordChangedText(op) {
  const raw = op?.password_changed_at || op?.last_password_change_at || op?.password_updated_at || op?.passwordChangedAt;
  const formatted = raw ? formatTime(raw) : "-";
  return formatted !== "-" ? formatted : t("common.notSet");
}

function formatCreatedText(op) {
  const raw = op?.created_at || op?.createdAt;
  const formatted = raw ? formatTime(raw) : "-";
  return formatted !== "-" ? tt(`创建于 ${formatted}`, `Created ${formatted}`) : tt("系统内置账号", "Built-in account");
}

function formatGrantSummary(op) {
  if (op.role_template === "super_admin" && !op.grants_configured) return tt("全局全量权限", "Full global access");
  const scopedCount = Array.isArray(op.scoped_grants) ? op.scoped_grants.length : 0;
  const globalCount = Array.isArray(op.global_permissions) ? op.global_permissions.length : 0;
  const parts = [];
  if (globalCount > 0) parts.push(tt(`全局权限 ${globalCount} 项`, `${globalCount} global perms`));
  if (scopedCount > 0) parts.push(tt(`授权主号 ${scopedCount} 个`, `${scopedCount} scoped accounts`));
  if (op.pool_client_id) parts.push(tt(`池客户端 ${op.pool_client_id}`, `Client ${op.pool_client_id}`));
  return parts.length ? parts.join(" · ") : tt("零权限隔离态", "Zero-permission sandbox");
}

async function loadOperators() {
  if (!canManageOperators.value) { forbidden.value = true; return; }
  const ticket = loadGate.begin("operators");
  loading.value = true;
  forbidden.value = false;
  try {
    const res = await listAdminOperators();
    if (!loadGate.isCurrent(ticket, "operators")) return;
    operators.value = Array.isArray(res?.items) ? res.items : [];
  } catch (err) {
    if (!loadGate.isCurrent(ticket, "operators")) return;
    if (err?.status === 403) forbidden.value = true;
    else actionError.value = err;
  } finally {
    if (loadGate.isCurrent(ticket, "operators")) loading.value = false;
  }
}

async function ensureAccounts() {
  if (accountOptions.value.length || !auth.can("view")) return;
  try { accountOptions.value = await getAllAccounts(); } catch { accountOptions.value = []; }
}

function openCreateDialog() {
  Object.assign(dialog, {
    visible: true, editingId: null, username: "", email: "", password: "",
    roleTemplate: "ops", poolClientId: "", scopedAccountIds: [], globalPermissions: ["view"],
  });
  void ensureAccounts();
}

function openEditDialog(op) {
  Object.assign(dialog, {
    visible: true,
    editingId: op.id,
    username: op.username,
    email: String(op.email || op.contact_email || "").trim(),
    password: "",
    roleTemplate: op.role_template || "custom",
    poolClientId: op.pool_client_id || "",
    scopedAccountIds: Array.isArray(op.scoped_grants) ? op.scoped_grants.map((g) => Number(g.account_id)).filter((n) => n > 0) : [],
    globalPermissions: Array.isArray(op.global_permissions) ? [...op.global_permissions] : [],
  });
  void ensureAccounts();
}

async function saveOperator() {
  if (!actionLock.acquire()) return;
  saving.value = true;
  actionError.value = null;
  try {
    const trimmedEmail = dialog.email.trim();
    const common = {
      role_template: dialog.roleTemplate,
      ...(trimmedEmail || dialog.editingId ? { email: trimmedEmail } : {}),
      pool_client_id: dialog.roleTemplate === "client_portal" ? dialog.poolClientId.trim() : "",
      scoped_account_ids: dialog.roleTemplate === "super_admin" ? [] : dialog.scopedAccountIds,
      ...(dialog.roleTemplate === "custom" ? { global_permissions: dialog.globalPermissions } : {}),
    };
    if (dialog.editingId) {
      await updateAdminOperator(dialog.editingId, { ...common, ...(dialog.password ? { new_password: dialog.password } : {}) }, auth.state.csrfToken);
      ElMessage.success(tt("操作员信息与授权已更新", "Operator updated"));
    } else {
      await createAdminOperator({ username: dialog.username.trim(), password: dialog.password, ...common }, auth.state.csrfToken);
      ElMessage.success(tt("操作员已创建", "Operator created"));
    }
    dialog.visible = false;
    await loadOperators();
  } catch (err) { actionError.value = err; } finally { saving.value = false; actionLock.release(); }
}

async function toggleDisabled(op) {
  if (!actionLock.acquire()) return;
  actionError.value = null;
  try {
    await updateAdminOperator(op.id, { disabled: !op.disabled, revoke_sessions: true }, auth.state.csrfToken);
    ElMessage.success(op.disabled ? tt("已恢复启用该操作员", "Operator re-enabled") : tt("已停用并吊销其在线会话", "Operator disabled and sessions revoked"));
    await loadOperators();
  } catch (err) { actionError.value = err; } finally { actionLock.release(); }
}

async function confirmRemove(op) {
  try {
    await ElMessageBox.confirm(
      tt(`确定删除操作员「${op.username}」并清理其会话与授权？`, `Delete operator "${op.username}" and revoke all sessions and grants?`),
      tt("删除操作员", "Delete Operator"),
      { type: "warning", confirmButtonText: tt("确认删除", "Delete"), cancelButtonText: tt("取消", "Cancel") },
    );
  } catch { return; }
  if (!actionLock.acquire()) return;
  try {
    await deleteAdminOperator(op.id, auth.state.csrfToken);
    ElMessage.success(tt("已删除操作员", "Operator deleted"));
    await loadOperators();
  } catch (err) { actionError.value = err; } finally { actionLock.release(); }
}

function viewOperatorAudit(op) {
  void router.push({ name: "audit", query: { admin_id: String(op.id), username: op.username } });
}

onMounted(() => { void loadOperators(); });
onBeforeUnmount(() => { loadGate.deactivate(); });
</script>

<style scoped>
.rbac-masthead { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; padding: 14px 18px; border-radius: 18px; }
.rbac-masthead__main { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.rbac-masthead__title { margin: 0; font-size: 17px; }
.rbac-masthead__actions { display: flex; gap: 8px; flex-wrap: wrap; }
.rbac-empty { padding: 20px; border-radius: 16px; display: grid; gap: 8px; }
.rbac-templates { display: grid; grid-template-columns: repeat(auto-fit, minmax(225px, 1fr)); align-items: stretch; gap: 12px; }
.rbac-tpl-card { height: 100%; padding: 13px 15px; border-radius: 16px; display: flex; flex-direction: column; gap: 6px; }
.rbac-tpl-card__head { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.rbac-tpl-card__title { white-space: nowrap; word-break: keep-all; }
.rbac-tpl-card__desc { margin: 0; flex: 1; font-size: 12px; color: var(--el-text-color-secondary); line-height: 1.5; text-wrap: pretty; }
.rbac-tpl-card__count { font-size: 11.5px; color: var(--el-text-color-secondary); padding-top: 6px; border-top: 1px dashed var(--el-border-color-lighter); }
.rbac-table-panel { padding: 12px 14px; border-radius: 18px; }
.rbac-rows { display: grid; gap: 8px; }
.rbac-row { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; padding: 12px 14px; border-radius: 12px; border: 1px solid var(--el-border-color-lighter); }
.rbac-row__ident { display: grid; gap: 6px; min-width: 220px; flex: 1 1 320px; }
.rbac-row__name-line { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.rbac-row__details { margin: 0; display: flex; flex-wrap: wrap; gap: 6px 18px; font-size: 12px; }
.rbac-row__detail-item { display: inline-flex; align-items: baseline; gap: 5px; }
.rbac-row__detail-item dt { color: var(--el-text-color-secondary); font-weight: 500; }
.rbac-row__detail-item dd { margin: 0; color: var(--el-text-color-primary); font-weight: 600; }
.rbac-row__scope { color: var(--el-text-color-secondary); font-size: 12px; }
.rbac-row__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.rbac-form { display: grid; gap: 12px; }
.rbac-field { display: grid; gap: 5px; font-size: 13px; font-weight: 500; }
.rbac-dialog-actions { display: flex; justify-content: flex-end; gap: 10px; margin-top: 4px; }
</style>
