<template>
  <section class="forwarding-panel lg-crystal-panel lg-conic-rim">
    <div class="forwarding-panel__header">
      <div>
        <h3>{{ tt("独立收件器与安全转发路由", "External Receivers & Safe Forwarding") }}</h3>
        <p class="field-help">
          {{ tt("先验证外部可达邮箱，再平滑切换隐私邮箱默认转发目标（旧路由自动短期保活防丢信）。", "Verify an external email first, then switch default Hide My Email forwarding with zero mail loss.") }}
        </p>
      </div>
      <div class="forwarding-panel__actions">
        <el-button size="small" plain :loading="loading" @click="load">{{ tt("刷新路由", "Refresh") }}</el-button>
        <el-button size="small" plain @click="openReceiverManager">{{ tt("管理独立收件器", "Manage Receivers") }} ({{ formatNumber(receivers.length) }})</el-button>
        <el-button size="small" type="primary" plain @click="openCreateReceiver">{{ tt("新建收件器", "New Receiver") }}</el-button>
        <el-button size="small" type="primary" @click="openBeginReachable">{{ tt("添加可达转发邮箱", "Add Forward Email") }}</el-button>
      </div>
    </div>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div class="forwarding-panel__summary">
      <div class="forwarding-panel__box lg-crystal-subrow">
        <div class="forwarding-panel__label">{{ tt("当前收件模式与收件器", "Current Reception & Receiver") }}</div>
        <div class="forwarding-panel__value">
          <el-tag :type="receiveMode === 'none' ? 'info' : 'success'" effect="plain">
            {{ receiveModeLabel(receiveMode) }}
          </el-tag>
          <span v-if="currentReceiver" class="field-help" style="margin-left: 8px">
            {{ currentReceiver.name || currentReceiver.imapUsername }} ({{ currentReceiver.imapHost }}:{{ currentReceiver.imapPort }})
          </span>
        </div>
        <div style="margin-top: 8px; display: flex; gap: 8px; flex-wrap: wrap; align-items: center">
          <el-select v-model="selectedReceiverId" :placeholder="tt('选择独立收件器', 'Select receiver')" size="small" clearable style="width: 240px">
            <el-option v-for="r in receivers" :key="r.id" :label="`${r.name || r.imapUsername} (${r.shared ? tt('共享', 'Shared') : tt('专属', 'Dedicated')} · ${r.receiverType})`" :value="r.id" />
          </el-select>
          <el-button size="small" :disabled="!selectedReceiverId" :loading="binding" @click="applyReceiverBind">{{ tt("绑定所选收件器", "Bind Selected") }}</el-button>
          <el-button v-if="selectedReceiverObject" size="small" plain @click="openEditReceiver(selectedReceiverObject)">{{ tt("编辑所选", "Edit") }}</el-button>
          <el-button v-if="currentReceiver" size="small" type="warning" plain :loading="binding" @click="unbindReceiver">{{ tt("解绑外部收件器", "Unbind Receiver") }}</el-button>
        </div>
      </div>

      <div class="forwarding-panel__box lg-crystal-subrow">
        <div class="forwarding-panel__label">{{ tt("隐私邮箱当前转发目标", "Current Hide My Email Forward Target") }}</div>
        <div class="forwarding-panel__value">
          <code>{{ activeHmeForwardDisplay || (hmeTargetsKnown ? tt("未设置", "Not set") : tt("待同步目录后展示", "Pending directory sync")) }}</code>
        </div>
        <div class="forwarding-panel__native-switch">
          <el-select
            v-model="selectedNativeForwardTo" :placeholder="tt('选择 Apple 原生转发目标', 'Select Apple native forward target')"
            size="small" class="forwarding-panel__native-select" :disabled="switchingNativeForward || refreshingNativeCandidates"
            data-testid="forwarding-native-target-select"
          >
            <el-option
              v-for="opt in nativeForwardingOptions" :key="opt.email" :label="opt.label"
              :value="opt.email" :disabled="!opt.selfSelectable"
            />
          </el-select>
          <el-button
            size="small" type="primary" :disabled="!canSwitchNativeForward || refreshingNativeCandidates"
            :loading="switchingNativeForward" data-testid="forwarding-switch-native-btn" @click="applyNativeHmeForwardSwitch"
          >
            {{ tt("切换转发邮箱", "Switch Forward Email") }}
          </el-button>
          <el-button
            size="small" plain :disabled="switchingNativeForward" :loading="refreshingNativeCandidates"
            data-testid="forwarding-refresh-native-btn" @click="refreshNativeHmeCandidates"
          >
            {{ tt("刷新 Apple 候选", "Refresh Apple Candidates") }}
          </el-button>
        </div>
        <div v-if="hmeAvailableTargets.length || nativeForwardingOptions.length" class="field-help" style="margin-top: 6px">
          {{ tt("Apple 已验证可选目标：", "Verified targets on Apple: ") }}{{ (nativeForwardingOptions.length ? nativeForwardingOptions.map((o) => o.label) : hmeAvailableTargets).join(isEn() ? ", " : "、") }}
        </div>
        <div v-if="hasExternalNativeCandidates" class="field-help" style="margin-top: 4px" data-testid="forwarding-external-route-hint">
          {{ tt("外部转发地址仅供展示，请通过下方「添加转发邮箱 / 安全切换为 HME 转发」独立路由流程管理。", "External addresses are read-only here; switch them via the independent reachable-route table below.") }}
        </div>
      </div>
    </div>

    <el-table v-if="routes.length" :data="routes" size="small" border style="width: 100%">
      <el-table-column prop="targetEmail" :label="tt('目标转发邮箱', 'Target Email')" min-width="200" />
      <el-table-column :label="tt('路由状态', 'Status')" width="140">
        <template #default="{ row }">
          <el-tag :type="routeStateTag(row.state)" size="small" effect="plain">{{ routeStateLabel(row.state) }}</el-tag>
        </template>
      </el-table-column>
      <el-table-column :label="tt('原目标 / 保留期', 'Previous / Drain Until')" min-width="200">
        <template #default="{ row }">
          <span class="field-help">
            <template v-if="row.previousTargetEmail">{{ tt("原：", "Prev: ") }}{{ row.previousTargetEmail }}</template>
            <template v-if="row.drainUntil"> · {{ tt("保留至 ", "Until ") }}{{ formatTime(row.drainUntil, { seconds: true }) }}</template>
            <template v-if="!row.previousTargetEmail && !row.drainUntil">-</template>
          </span>
        </template>
      </el-table-column>
      <el-table-column :label="tt('操作', 'Actions')" width="220">
        <template #default="{ row }">
          <el-button v-if="row.state === 'verifying'" size="small" type="primary" plain @click="openVerifyDialog(row)">
            {{ tt("填写邮箱验证码", "Verify Code") }}
          </el-button>
          <el-button
            v-if="row.state === 'verified'"
            size="small"
            type="success"
            plain
            :loading="switchingId === row.id"
            @click="switchRoute(row)"
          >
            {{ tt("安全切换为 HME 转发", "Switch Alias Forwarding Safely") }}
          </el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog append-to-body v-model="beginDialogVisible" :title="tt('添加并验证 Apple 可达转发邮箱', 'Add & Verify Apple Reachable Email')" width="min(460px, calc(100vw - 28px))" destroy-on-close>
      <RequestAlert v-if="dialogError" :error="dialogError" closable @close="dialogError = null" />
      <el-form label-position="top">
        <el-form-item :label="tt('目标转发邮箱地址', 'Target Forwarding Email')" required>
          <el-input v-model="newTargetEmail" type="email" placeholder="forward-inbox@example.com" />
        </el-form-item>
        <el-form-item :label="tt('Apple 账户密码（无有效管理会话时填写）', 'Apple ID Password (if session expired)')">
          <el-input v-model="applePassword" type="password" show-password :placeholder="tt('已有有效会话时可留空', 'Optional when session is active')" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="beginDialogVisible = false">{{ tt("取消", "Cancel") }}</el-button>
        <el-button type="primary" :loading="dialogLoading" @click="submitBeginReachable">{{ tt("发送验证邮件", "Send Verification Email") }}</el-button>
      </template>
    </el-dialog>

    <el-dialog append-to-body v-model="verifyDialogVisible" :title="tt('验证可达转发邮箱', 'Verify Forwarding Email')" width="min(420px, calc(100vw - 28px))" destroy-on-close>
      <RequestAlert v-if="dialogError" :error="dialogError" closable @close="dialogError = null" />
      <p class="field-help" style="margin-bottom: 10px">
        {{ tt("请填写目标邮箱 {email} 收到的 Apple 6 位验证码。", "Enter the 6-digit Apple code sent to {email}.", { email: activeRoute?.targetEmail || "" }) }}
      </p>
      <el-form label-position="top">
        <el-form-item :label="tt('6 位邮箱验证码', '6-Digit Email Code')" required>
          <el-input v-model="verifyEmailCode" maxlength="6" inputmode="numeric" placeholder="000000" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="verifyDialogVisible = false">{{ tt("取消", "Cancel") }}</el-button>
        <el-button type="primary" :loading="dialogLoading" @click="submitVerifyReachable">{{ tt("提交验证", "Verify") }}</el-button>
      </template>
    </el-dialog>

    <el-dialog append-to-body v-model="receiverManagerVisible" :title="tt('管理独立收件器', 'Manage External Receivers')" width="min(760px, calc(100vw - 28px))" destroy-on-close>
      <div style="display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 12px">
        <span class="field-help">{{ tt("独立收件器可绑定至单个或多个主号，切换时自动保留旧路由短期排空。", "Receivers can serve one or multiple accounts with automatic drain grace on switch.") }}</span>
        <el-button size="small" type="primary" @click="openCreateReceiver">{{ tt("新建独立收件器", "New External Receiver") }}</el-button>
      </div>
      <RequestAlert v-if="receiverManagerError" :error="receiverManagerError" closable @close="receiverManagerError = null" />
      <el-table :data="receivers" size="small" border :empty-text="tt('尚未创建独立收件器', 'No external receivers yet')" style="width: 100%">
        <el-table-column prop="name" :label="tt('名称', 'Name')" min-width="130" />
        <el-table-column :label="tt('连接信息', 'IMAP Endpoint')" min-width="210">
          <template #default="{ row }">
            <div><code>{{ row.imapUsername || row.email || "-" }}</code></div>
            <small class="field-help">{{ row.imapHost }}:{{ row.imapPort }} · {{ row.shared ? tt("共享收件箱", "Shared") : tt("单号专属", "Dedicated") }}</small>
          </template>
        </el-table-column>
        <el-table-column :label="tt('绑定数 / 状态', 'Bound / Status')" width="145">
          <template #default="{ row }">
            <el-tag :type="row.enabled ? 'success' : 'info'" size="small" effect="plain">
              {{ row.enabled ? tt("启用", "Active") : tt("停用", "Disabled") }} · {{ tt("{n} 号", "{n} acct(s)", { n: formatNumber(row.boundCount ?? 0) }) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="tt('操作', 'Actions')" width="210">
          <template #default="{ row }">
            <el-button size="small" link type="primary" @click="selectAndBindReceiver(row)">{{ tt("绑定本号", "Bind") }}</el-button>
            <el-button size="small" link type="primary" @click="openEditReceiver(row)">{{ tt("编辑", "Edit") }}</el-button>
            <el-tooltip
              :disabled="row.boundCount === 0"
              :content="tt('该收件器仍绑定了主号，请先解绑后再删除', 'Unbind all accounts from this receiver before deleting')"
              placement="top"
            >
              <span>
                <el-button
                  size="small"
                  link
                  type="danger"
                  :disabled="row.boundCount > 0 || deletingReceiverId === row.id"
                  :loading="deletingReceiverId === row.id"
                  @click="handleDeleteReceiver(row)"
                >
                  {{ tt("删除", "Delete") }}
                </el-button>
              </span>
            </el-tooltip>
          </template>
        </el-table-column>
      </el-table>
    </el-dialog>

    <el-dialog
      append-to-body
      v-model="receiverFormVisible"
      :title="editingReceiverId ? tt('编辑独立收件器', 'Edit External Receiver') : tt('新建独立收件器', 'New External Receiver')"
      width="min(520px, calc(100vw - 28px))"
      destroy-on-close
    >
      <RequestAlert v-if="receiverFormError" :error="receiverFormError" closable @close="receiverFormError = null" />
      <el-form label-position="top" :disabled="receiverFormSubmitting" @submit.prevent="submitReceiverForm">
        <el-form-item :label="tt('收件器名称', 'Receiver Name')" required>
          <el-input v-model="receiverForm.name" maxlength="80" :placeholder="tt('例如：归集邮箱-01', 'e.g. Catchall Inbox 01')" />
        </el-form-item>
        <div style="display: grid; grid-template-columns: minmax(0, 1fr) 120px; gap: 10px">
          <el-form-item :label="tt('IMAP 服务器主机', 'IMAP Host')" required>
            <el-input v-model="receiverForm.imapHost" placeholder="imap.example.com" autocomplete="off" />
          </el-form-item>
          <el-form-item :label="tt('端口', 'Port')" required>
            <el-input-number v-model="receiverForm.imapPort" :min="1" :max="65535" :controls="false" style="width: 100%" />
          </el-form-item>
        </div>
        <el-form-item :label="tt('IMAP 登录用户名 / 邮箱', 'IMAP Username / Email')" required>
          <el-input v-model="receiverForm.imapUsername" placeholder="catchall@example.com" autocomplete="username" />
        </el-form-item>
        <el-form-item :label="editingReceiverId ? tt('IMAP 密码（留空保留原密码）', 'IMAP Password (leave blank to keep)') : tt('IMAP 密码', 'IMAP Password')" :required="!editingReceiverId">
          <el-input
            v-model="receiverForm.imapPassword"
            type="password"
            show-password
            :placeholder="editingReceiverId ? tt('留空保持原密码不变', 'Leave blank to keep stored secret') : tt('请输入 IMAP 密码或专用密码', 'Enter IMAP or app-specific password')"
            autocomplete="new-password"
          />
        </el-form-item>
        <div style="display: flex; justify-content: space-between; gap: 12px; flex-wrap: wrap">
          <el-checkbox v-model="receiverForm.shared">{{ tt("允许多主号共享此收件箱", "Allow sharing across multiple accounts") }}</el-checkbox>
          <el-checkbox v-model="receiverForm.enabled">{{ tt("启用收件同步", "Enable mail sync") }}</el-checkbox>
        </div>
      </el-form>
      <template #footer>
        <el-button :disabled="receiverFormSubmitting" @click="receiverFormVisible = false">{{ tt("取消", "Cancel") }}</el-button>
        <el-button type="primary" :loading="receiverFormSubmitting" @click="submitReceiverForm">
          {{ editingReceiverId ? tt("保存修改", "Save Changes") : tt("创建并选中", "Create & Select") }}
        </el-button>
      </template>
    </el-dialog>
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, reactive, ref, watch } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import * as i18nMod from "../i18n/index.js";
import RequestAlert from "./RequestAlert.vue";
import { confirmationCancelled } from "../utils/feedback.js";
import { formatNumber, formatTime } from "../utils/format.js";
import {
  beginAccountReachableEmail,
  bindAccountMailReceiver,
  createMailReceiver,
  deleteMailReceiver,
  getAccountForwardRoutes,
  getAccountHMEForwarding,
  listMailReceivers,
  switchAccountForwardRoute,
  updateAccountHMEForwarding,
  updateMailReceiver,
  verifyAccountReachableEmail,
} from "../api/admin.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = () => Boolean(_i18n && _i18n.isEn?.value);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  csrfToken: { type: String, default: "" },
});
const emit = defineEmits(["updated"]);

const loading = ref(false);
const binding = ref(false);
const error = ref(null);
const receiveMode = ref("none");
const currentReceiver = ref(null);
const selectedReceiverId = ref(null);
const receivers = ref([]);
const hmeForwardTo = ref("");
const hmeAvailableTargets = ref([]);
const hmeTargetsKnown = ref(false);
const hmeTargetsComplete = ref(false);
const nativeHmeForwarding = ref(null);
const routeAccountEmail = ref("");
const routeICloudEmail = ref("");
const selfAccountEmail = computed(() =>
  String(nativeHmeForwarding.value?.accountEmail || routeAccountEmail.value || props.accountEmail).trim().toLowerCase(),
);
const selfICloudEmail = computed(() =>
  String(nativeHmeForwarding.value?.icloudEmail || routeICloudEmail.value).trim().toLowerCase(),
);
const selectedNativeForwardTo = ref("");
const switchingNativeForward = ref(false);
const refreshingNativeCandidates = ref(false);
const routes = ref([]);
const switchingId = ref(null);

const beginDialogVisible = ref(false);
const verifyDialogVisible = ref(false);
const dialogLoading = ref(false);
const dialogError = ref(null);
const newTargetEmail = ref("");
const applePassword = ref("");
const activeRoute = ref(null);
const verifyEmailCode = ref("");

const receiverManagerVisible = ref(false);
const receiverManagerError = ref(null);
const deletingReceiverId = ref(null);

const receiverFormVisible = ref(false);
const receiverFormSubmitting = ref(false);
const receiverFormError = ref(null);
const editingReceiverId = ref(null);
const receiverForm = reactive({
  name: "",
  imapHost: "",
  imapPort: 993,
  imapUsername: "",
  imapPassword: "",
  shared: false,
  enabled: true,
});

const selectedReceiverObject = computed(
  () => receivers.value.find((item) => item.id === selectedReceiverId.value) || null,
);

function isSelfTargetKind(kind) {
  return kind === "original_email" || kind === "icloud_email";
}

function formatNativeTargetKind(kind) {
  if (kind === "original_email") return tt("原邮箱", "Original Email");
  if (kind === "icloud_email") return tt("原生 iCloud 邮箱", "Native iCloud Email");
  if (kind === "alias_email") return tt("别名邮箱", "Alias Email");
  if (kind === "other_email") return tt("外部转发路由", "External Route");
  return "";
}

const nativeForwardingOptions = computed(() => {
  const map = new Map();
  const fromNative = Array.isArray(nativeHmeForwarding.value?.targets) ? nativeHmeForwarding.value.targets : [];
  function addTarget(email, kind = "other_email") {
    const trimmed = String(email || "").trim();
    const lower = trimmed.toLowerCase();
    if (!trimmed || map.has(lower)) return;
    if (kind === "other_email") {
      if (lower === selfAccountEmail.value) kind = "original_email";
      else if (lower === selfICloudEmail.value) kind = "icloud_email";
    }
    const kindText = formatNativeTargetKind(kind);
    map.set(lower, {
      email: trimmed,
      kind,
      selfSelectable: isSelfTargetKind(kind),
      label: kindText ? `${trimmed} (${kindText})` : trimmed,
    });
  }
  for (const item of fromNative) addTarget(item?.email, item?.kind);
  for (const email of hmeAvailableTargets.value) addTarget(email);
  return Array.from(map.values());
});

const hasExternalNativeCandidates = computed(() =>
  nativeForwardingOptions.value.some((opt) => !opt.selfSelectable),
);

function pickDefaultSelfForwardEmail(preferred = "") {
  const prefLower = String(preferred || "").trim().toLowerCase();
  const selfOpts = nativeForwardingOptions.value.filter((opt) => opt.selfSelectable);
  if (prefLower) {
    const matched = selfOpts.find((opt) => opt.email.toLowerCase() === prefLower);
    if (matched) return matched.email;
  }
  return selfOpts[0]?.email || "";
}

const activeHmeForwardDisplay = computed(() =>
  String(nativeHmeForwarding.value?.selectedForwardTo || hmeForwardTo.value || "").trim(),
);

const canSwitchNativeForward = computed(() => {
  const target = String(selectedNativeForwardTo.value || "").trim();
  if (!target) return false;
  const opt = nativeForwardingOptions.value.find((item) => item.email.toLowerCase() === target.toLowerCase());
  if (!opt || !opt.selfSelectable) return false;
  if (!activeHmeForwardDisplay.value) return true;
  return target.toLowerCase() !== activeHmeForwardDisplay.value.toLowerCase();
});

let loadSeq = 0;
let bindingSeq = 0;
let loadController = null;
let alive = true;
let autoRefreshedHme = false;

function resetPanelState() {
  if (loadController) {
    loadController.abort();
    loadController = null;
  }
  loadSeq += 1;
  bindingSeq += 1;
  binding.value = false;
  error.value = null;
  dialogError.value = null;
  receiveMode.value = "none";
  currentReceiver.value = null;
  selectedReceiverId.value = null;
  hmeForwardTo.value = "";
  hmeAvailableTargets.value = [];
  hmeTargetsKnown.value = false;
  hmeTargetsComplete.value = false;
  nativeHmeForwarding.value = null;
  routeAccountEmail.value = "";
  routeICloudEmail.value = "";
  autoRefreshedHme = false;
  refreshingNativeCandidates.value = false;
  switchingNativeForward.value = false;
  selectedNativeForwardTo.value = "";
  routes.value = [];
  beginDialogVisible.value = false;
  verifyDialogVisible.value = false;
  newTargetEmail.value = "";
  applePassword.value = "";
  activeRoute.value = null;
  verifyEmailCode.value = "";
  receiverManagerVisible.value = false;
  receiverManagerError.value = null;
  receiverFormVisible.value = false;
  receiverFormError.value = null;
  editingReceiverId.value = null;
}

function openReceiverManager() {
  receiverManagerError.value = null;
  receiverManagerVisible.value = true;
}

function openCreateReceiver() {
  editingReceiverId.value = null;
  receiverFormError.value = null;
  receiverForm.name = "";
  receiverForm.imapHost = "";
  receiverForm.imapPort = 993;
  receiverForm.imapUsername = "";
  receiverForm.imapPassword = "";
  receiverForm.shared = false;
  receiverForm.enabled = true;
  receiverFormVisible.value = true;
}

function openEditReceiver(row) {
  if (!row) return;
  editingReceiverId.value = row.id;
  receiverFormError.value = null;
  receiverForm.name = row.name || "";
  receiverForm.imapHost = row.imapHost || "";
  receiverForm.imapPort = Number(row.imapPort) || 993;
  receiverForm.imapUsername = row.imapUsername || "";
  receiverForm.imapPassword = "";
  receiverForm.shared = Boolean(row.shared);
  receiverForm.enabled = row.enabled !== false;
  receiverFormVisible.value = true;
}

async function submitReceiverForm() {
  const name = receiverForm.name.trim();
  const host = receiverForm.imapHost.trim();
  const username = receiverForm.imapUsername.trim();
  const port = Number(receiverForm.imapPort) || 993;
  if (!name) {
    receiverFormError.value = new Error(tt("请填写收件器名称", "Please enter a receiver name"));
    return;
  }
  if (!host || !username) {
    receiverFormError.value = new Error(tt("请填写完整的 IMAP 服务器主机与登录用户名", "Please enter IMAP host and username"));
    return;
  }
  if (!editingReceiverId.value && !receiverForm.imapPassword) {
    receiverFormError.value = new Error(tt("新建收件器必须填写 IMAP 密码", "IMAP password is required for new receivers"));
    return;
  }
  receiverFormSubmitting.value = true;
  receiverFormError.value = null;
  try {
    const payload = {
      name,
      email: username.includes("@") ? username : "",
      receiver_type: "imap",
      imap_host: host,
      imap_port: port,
      imap_username: username,
      shared: Boolean(receiverForm.shared),
      enabled: Boolean(receiverForm.enabled),
      owner_account_id: receiverForm.shared ? null : Number(props.accountId) || null,
    };
    if (receiverForm.imapPassword) payload.imap_password = receiverForm.imapPassword;
    const saved = editingReceiverId.value
      ? await updateMailReceiver(editingReceiverId.value, payload, props.csrfToken)
      : await createMailReceiver(payload, props.csrfToken);
    receiverForm.imapPassword = "";
    receiverFormVisible.value = false;
    ElMessage.success(editingReceiverId.value ? tt("独立收件器已更新", "Receiver updated") : tt("独立收件器已创建", "Receiver created"));
    await load();
    if (saved?.id) selectedReceiverId.value = saved.id;
    emit("updated");
  } catch (e) {
    receiverFormError.value = e;
  } finally {
    receiverFormSubmitting.value = false;
  }
}

async function selectAndBindReceiver(row) {
  if (!row?.id) return;
  selectedReceiverId.value = row.id;
  receiverManagerVisible.value = false;
  await applyReceiverBind();
}

async function handleDeleteReceiver(row) {
  if (!row?.id || row.boundCount > 0) return;
  try {
    await ElMessageBox.confirm(
      tt("确认删除独立收件器「{name}」吗？删除后不可恢复。", "Delete receiver \"{name}\"? This cannot be undone.", { name: row.name || row.imapUsername }),
      tt("确认删除收件器", "Delete Receiver"),
      { type: "warning", confirmButtonText: tt("确认删除", "Delete"), cancelButtonText: tt("取消", "Cancel") },
    );
  } catch (e) {
    if (confirmationCancelled(e)) return;
  }
  deletingReceiverId.value = row.id;
  receiverManagerError.value = null;
  try {
    await deleteMailReceiver(row.id, props.csrfToken);
    if (selectedReceiverId.value === row.id) selectedReceiverId.value = null;
    ElMessage.success(tt("独立收件器已删除", "Receiver deleted"));
    await load();
    emit("updated");
  } catch (e) {
    receiverManagerError.value = e;
  } finally {
    deletingReceiverId.value = null;
  }
}

function receiveModeLabel(m) {
  return {
    apple_native: tt("Apple 原生设备收件", "Apple Native Device Mail"),
    none: tt("未配置收件", "No Mail Sync"),
    imap: tt("IMAP 收件器", "IMAP Receiver"),
    webmail: tt("iCloud 网页收件", "iCloud Webmail"),
  }[m] || m;
}
function routeStateLabel(s) {
  return {
    draft: tt("草稿", "Draft"),
    verifying: tt("待邮箱验证", "Verifying"),
    verified: tt("已验证可切换", "Verified"),
    switching: tt("切换中", "Switching"),
    active: tt("当前生效", "Active"),
    draining: tt("旧路由在途保活", "Draining Old Route"),
    retired: tt("已退役", "Retired"),
    failed: tt("失败", "Failed"),
  }[s] || s;
}
function routeStateTag(s) {
  if (s === "active") return "success";
  if (s === "verified" || s === "verifying" || s === "draining") return "warning";
  if (s === "failed") return "danger";
  return "info";
}

async function load() {
  if (!props.accountId) return;
  if (loadController) loadController.abort();
  loadController = new AbortController();
  const signal = loadController.signal;
  const seq = ++loadSeq;
  const targetAccountId = props.accountId;
  refreshingNativeCandidates.value = false;
  loading.value = true;
  error.value = null;
  try {
    const [info, allReceivers, nativeHme] = await Promise.all([
      getAccountForwardRoutes(targetAccountId, { signal, bypassCache: true }),
      listMailReceivers({ signal }).catch(() => []),
      getAccountHMEForwarding(targetAccountId, { signal, bypassCache: true }).catch(() => null),
    ]);
    if (!alive || seq !== loadSeq || props.accountId !== targetAccountId) return;
    receiveMode.value = info.receiveMode;
    routeAccountEmail.value = info.accountEmail || "";
    routeICloudEmail.value = info.icloudEmail || "";
    currentReceiver.value = info.receiver;
    selectedReceiverId.value = info.receiver?.id ?? null;
    hmeForwardTo.value = info.hmeForwardTo;
    hmeAvailableTargets.value = info.hmeAvailableTargets || [];
    hmeTargetsKnown.value = Boolean(info.hmeTargetsKnown || nativeHme?.targets?.length);
    hmeTargetsComplete.value = Boolean(info.hmeTargetsComplete && (!nativeHme || nativeHme.hmeTargetsComplete));
    nativeHmeForwarding.value = nativeHme;
    const effectiveForwardTo = String(nativeHme?.selectedForwardTo || info.hmeForwardTo || "").trim();
    if (effectiveForwardTo) hmeForwardTo.value = effectiveForwardTo;
    selectedNativeForwardTo.value = pickDefaultSelfForwardEmail(effectiveForwardTo);
    routes.value = info.routes || [];
    receivers.value = allReceivers || [];
    const options = nativeForwardingOptions.value;
    if (!autoRefreshedHme && (
      !info.hmeTargetsKnown || !hmeTargetsComplete.value ||
      (options.length > 0 && !effectiveForwardTo) ||
      (!selfICloudEmail.value && options.some((item) => /@(icloud|me|mac)\.com$/i.test(item.email)))
    )) {
      autoRefreshedHme = true;
      void refreshNativeHmeCandidates({ silent: true });
    }
  } catch (e) {
    if (!alive || seq !== loadSeq || e?.name === "AbortError") return;
    error.value = e;
  } finally {
    if (alive && seq === loadSeq) loading.value = false;
  }
}

async function refreshNativeHmeCandidates({ silent = false } = {}) {
  const targetAccountId = props.accountId;
  if (!targetAccountId || refreshingNativeCandidates.value || (!silent && loading.value)) return;
  const seq = loadSeq;
  const current = () => alive && seq === loadSeq && props.accountId === targetAccountId;
  refreshingNativeCandidates.value = true;
  error.value = null;
  try {
    const res = await getAccountHMEForwarding(targetAccountId, { refresh: true, signal: loadController?.signal });
    if (!current()) return;
    nativeHmeForwarding.value = res;
    hmeTargetsComplete.value = res.hmeTargetsComplete;
    hmeForwardTo.value = res.selectedForwardTo || "";
    hmeAvailableTargets.value = res.targets.map((item) => item.email);
    if (res?.targets?.length) hmeTargetsKnown.value = true;
    const existsSelf = nativeForwardingOptions.value.some(
      (opt) => opt.selfSelectable && opt.email.toLowerCase() === String(selectedNativeForwardTo.value || "").toLowerCase(),
    );
    if (silent || !existsSelf) {
      selectedNativeForwardTo.value = pickDefaultSelfForwardEmail(res?.selectedForwardTo);
    }
    if (!silent) ElMessage.success(tt("已从 Apple 刷新候选转发邮箱", "Refreshed Apple forwarding candidates"));
  } catch (e) {
    if (current() && e?.name !== "AbortError") error.value = e;
  } finally {
    if (current()) refreshingNativeCandidates.value = false;
  }
}

async function applyNativeHmeForwardSwitch() {
  const target = String(selectedNativeForwardTo.value || "").trim();
  const accountId = props.accountId;
  if (!accountId || !target || !canSwitchNativeForward.value || switchingNativeForward.value || loading.value || refreshingNativeCandidates.value) return;
  const current = () => alive && props.accountId === accountId;
  switchingNativeForward.value = true;
  error.value = null;
  try {
    const res = await updateAccountHMEForwarding(accountId, target, { csrfToken: props.csrfToken });
    if (!current()) return;
    const applied = res?.selectedForwardTo || target;
    nativeHmeForwarding.value = res;
    hmeForwardTo.value = applied;
    selectedNativeForwardTo.value = applied;
    ElMessage.success(tt("已切换隐私邮箱转发目标至 {email}", "Switched Hide My Email forwarding to {email}", { email: applied }));
    await load();
    if (current()) emit("updated");
  } catch (e) {
    if (current()) error.value = e;
  } finally {
    if (current()) switchingNativeForward.value = false;
  }
}

function applyReceiverBind() {
  if (selectedReceiverId.value) return changeReceiverBinding(selectedReceiverId.value);
}

function unbindReceiver() {
  return changeReceiverBinding(null);
}

async function changeReceiverBinding(receiverId) {
  if (!alive || binding.value || !props.accountId) return;
  const accountId = props.accountId;
  const seq = ++bindingSeq;
  const current = () => alive && seq === bindingSeq && props.accountId === accountId;
  binding.value = true;
  error.value = null;
  try {
    await bindAccountMailReceiver(accountId, { receiver_id: receiverId }, props.csrfToken);
    if (!current()) return;
    ElMessage.success(receiverId === null
      ? tt("已解绑外部收件器，恢复默认收件方式", "External receiver unbound")
      : tt("收件器绑定已更新", "Receiver binding updated"));
    await load();
    if (current()) emit("updated");
  } catch (e) {
    if (current()) error.value = e;
  } finally {
    if (current()) binding.value = false;
  }
}

function openBeginReachable() {
  newTargetEmail.value = "";
  applePassword.value = "";
  dialogError.value = null;
  beginDialogVisible.value = true;
}

async function submitBeginReachable() {
  if (!newTargetEmail.value.trim()) {
    dialogError.value = new Error(tt("请填写目标转发邮箱地址", "Enter a target forwarding email"));
    return;
  }
  dialogLoading.value = true;
  dialogError.value = null;
  try {
    const res = await beginAccountReachableEmail(
      props.accountId,
      { target_email: newTargetEmail.value.trim(), password: applePassword.value, receiver_id: selectedReceiverId.value || null },
      props.csrfToken,
    );
    applePassword.value = "";
    beginDialogVisible.value = false;
    if (res.status === "two_factor_required") {
      ElMessage.warning(tt("管理会话触发双重认证，请前往待办验证处理后重试", "2FA triggered; approve in Pending Approvals and retry"));
    } else {
      ElMessage.success(tt("已发送验证邮件，请查收并填写 6 位验证码", "Verification email sent; enter the 6-digit code"));
    }
    await load();
  } catch (e) {
    dialogError.value = e;
  } finally {
    applePassword.value = "";
    dialogLoading.value = false;
  }
}

function openVerifyDialog(row) {
  activeRoute.value = row; verifyEmailCode.value = ""; dialogError.value = null; verifyDialogVisible.value = true;
}

async function submitVerifyReachable() {
  if (!activeRoute.value || !/^\d{6}$/.test(verifyEmailCode.value.trim())) {
    dialogError.value = new Error(tt("请输入 6 位数字验证码", "Enter a 6-digit numeric code"));
    return;
  }
  dialogLoading.value = true;
  dialogError.value = null;
  try {
    await verifyAccountReachableEmail(props.accountId, { route_id: activeRoute.value.id, code: verifyEmailCode.value.trim() }, props.csrfToken);
    verifyDialogVisible.value = false;
    ElMessage.success(tt("转发邮箱已验证，现在可安全切换转发目标", "Forwarding email verified; ready to switch"));
    await load();
  } catch (e) {
    dialogError.value = e;
  } finally {
    dialogLoading.value = false;
  }
}

async function switchRoute(row) {
  switchingId.value = row.id;
  error.value = null;
  try {
    await switchAccountForwardRoute(
      props.accountId,
      { route_id: row.id, target_email: row.targetEmail, receiver_id: row.receiverId || selectedReceiverId.value || null, drain_minutes: 30 },
      props.csrfToken,
    );
    ElMessage.success(tt("隐私邮箱转发目标已切换并确认，旧路由保留 30 分钟", "Forwarding target switched; previous route retained for 30m"));
    await load();
    emit("updated");
  } catch (e) {
    error.value = e;
  } finally {
    switchingId.value = null;
  }
}

watch(() => props.accountId, () => { resetPanelState(); load(); }, { immediate: true });
onBeforeUnmount(() => { alive = false; resetPanelState(); });
defineExpose({ reload: () => load() });
</script>

<style scoped>
.forwarding-panel { border-radius: 16px; padding: 16px; display: flex; flex-direction: column; gap: 12px; }
.forwarding-panel__header { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
.forwarding-panel__actions { display: flex; gap: 8px; flex-wrap: wrap; }
.forwarding-panel__summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 12px; }
.forwarding-panel__box { border-radius: 12px; padding: 12px 14px; }
.forwarding-panel__label { font-size: 12px; color: var(--el-text-color-secondary); margin-bottom: 6px; }
.forwarding-panel__native-switch { margin-top: 8px; display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.forwarding-panel__native-select { width: 240px; max-width: 100%; }
</style>
