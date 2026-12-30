import { ref } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { tt } from "../../i18n/index.js";
import { copyText } from "../../utils/clipboard.js";
import { normalizeFilterTokens } from "../../utils/projectPresets.js";

export function usePoolClientActions({
  request,
  attempt,
  mutate,
  isAlive = () => true,
  confirmBox = (message, title, options) => ElMessageBox.confirm(message, title, options),
}) {
  const projectName = ref("");
  const projectMode = ref("shared");
  const secretOpen = ref(false);
  const secretTitle = ref("");
  const secret = ref("");
  const inboxDrawer = ref({ open: false, aliasId: null, address: "" });
  const ruleDialogOpen = ref(false);
  const ruleForm = ref({
    mode: "create",
    clientId: "",
    projectMode: "shared",
    enabled: true,
    project: "",
    senderFilter: "",
    subjectFilter: "",
  });

  function openInboxDrawer(aliasId, address = "") {
    inboxDrawer.value = { open: true, aliasId, address };
  }

  function reveal(title, value) {
    secretTitle.value = title;
    secret.value = typeof value === "string" ? value : JSON.stringify(value, null, 2);
    secretOpen.value = true;
  }

  function openCreateClientRuleDialog() {
    ruleForm.value = {
      mode: "create",
      clientId: "",
      projectMode: projectMode.value || "shared",
      enabled: true,
      project: projectName.value.trim(),
      senderFilter: "",
      subjectFilter: "",
    };
    ruleDialogOpen.value = true;
  }

  function openEditClientRuleDialog(row) {
    ruleForm.value = {
      mode: "edit",
      clientId: row.id,
      projectMode: row.mode || "exclusive",
      enabled: Boolean(row.enabled),
      project: row.project,
      senderFilter: row.sender_filter || "",
      subjectFilter: row.subject_filter || "",
    };
    ruleDialogOpen.value = true;
  }

  function applyPresetToRuleForm(preset) {
    if (ruleForm.value.mode === "create" && !ruleForm.value.project.trim()) {
      ruleForm.value.project = preset.projectSuggested;
    }
    ruleForm.value.senderFilter = preset.senderFilter;
    ruleForm.value.subjectFilter = preset.subjectFilter;
  }

  async function submitClientRuleDialog() {
    if (!isAlive()) return;
    const senderFilter = normalizeFilterTokens(ruleForm.value.senderFilter);
    const subjectFilter = normalizeFilterTokens(ruleForm.value.subjectFilter);
    if (ruleForm.value.mode === "create") {
      await mutate(async () => {
        if (!isAlive()) return false;
        const result = await request("/pool/clients", "POST", {
          project: ruleForm.value.project.trim(),
          mode: ruleForm.value.projectMode || "shared",
          sender_filter: senderFilter,
          subject_filter: subjectFilter,
        });
        if (!isAlive()) return false;
        ruleDialogOpen.value = false;
        projectName.value = "";
        reveal(tt("项目密钥", "Project Key"), result.api_key);
        return true;
      });
      return;
    }
    await mutate(async () => {
      if (!isAlive()) return false;
      await request("/pool/clients/" + ruleForm.value.clientId, "PATCH", {
        enabled: ruleForm.value.enabled,
        rotate: false,
        mode: ruleForm.value.projectMode || "exclusive",
        sender_filter: senderFilter,
        subject_filter: subjectFilter,
      });
      if (!isAlive()) return false;
      ruleDialogOpen.value = false;
      ElMessage.success(tt("过滤规则已保存", "Filter rules saved"));
      return true;
    });
  }

  async function createClient() {
    if (!isAlive()) return;
    await mutate(async () => {
      if (!isAlive()) return false;
      const result = await request("/pool/clients", "POST", {
        project: projectName.value,
        mode: projectMode.value || "shared",
      });
      if (!isAlive()) return false;
      reveal(tt("项目密钥", "Project Key"), result.api_key);
      projectName.value = "";
      return true;
    });
  }

  async function updateClient(row, rotate, missingKey = false) {
    if (!isAlive()) return;
    await mutate(async () => {
      if (rotate) {
        await confirmBox(
          missingKey
            ? tt("旧项目没有保存可复制的密钥。生成新密钥会立即停用旧密钥，需同步更新调用方。", "This project has no saved key. Generating a new key invalidates the old one immediately. Update your integrations.")
            : tt("更换后旧密钥立即失效，已分配记录保留。", "Old key stops working immediately. Existing assignments stay."),
          tt("更换项目密钥", "Rotate Project Key"),
          { type: "warning", confirmButtonText: tt("更换密钥", "Rotate Key"), cancelButtonText: tt("取消", "Cancel") },
        );
        if (!isAlive()) return false;
      }
      const result = await request("/pool/clients/" + row.id, "PATCH", {
        enabled: rotate ? row.enabled : !row.enabled,
        rotate,
      });
      if (!isAlive()) return false;
      if (rotate) reveal(tt("新项目 Key", "New Project Key"), result.api_key);
      return true;
    });
  }

  async function copyClientKey(row) {
    if (!isAlive()) return;
    let missingKey = false;
    await mutate(async () => {
      let result;
      try {
        result = await request(`/pool/clients/${encodeURIComponent(row.id)}/key`, "POST");
      } catch (err) {
        if (err.code !== "POOL_KEY_NOT_STORED") throw err;
        missingKey = true;
        return false;
      }
      if (!isAlive()) return false;
      const copied = await copyText(result.api_key);
      if (!isAlive()) return false;
      if (copied) ElMessage.success(tt("项目密钥已复制", "Project key copied"));
      else reveal(tt("请手动复制项目密钥", "Copy project key manually"), result.api_key);
      return false;
    });
    if (missingKey && isAlive()) await updateClient(row, true, true);
  }

  async function deleteClient(row) {
    if (!isAlive()) return;
    await mutate(async () => {
      await confirmBox(
        tt(
          `确认删除项目“${row.project}”？密钥立即失效，项目邮箱绑定将解除，历史记录保留。请先结束仍在使用的租约。`,
          `Delete “${row.project}”? The key will be revoked and mailboxes unlinked. History is retained. End active leases first.`,
        ),
        tt("删除项目", "Delete Project"),
        { type: "warning", confirmButtonText: tt("删除", "Delete"), cancelButtonText: tt("取消", "Cancel") },
      );
      if (!isAlive()) return false;
      await request(`/pool/clients/${encodeURIComponent(row.id)}`, "DELETE");
      ElMessage.success(tt("项目已删除", "Project deleted"));
      return true;
    });
  }

  async function showCredentials(id) {
    if (!isAlive()) return;
    await attempt(async () => {
      const encodedId = encodeURIComponent(id);
      const result = await request(`/aliases/${encodedId}/reveal`, "POST", {});
      if (!isAlive()) return;
      const a = result?.alias || result || {};
      const otpPath = a.otp_url_path || a.otpUrlPath || a.direct_link_path || a.directLinkPath || "";
      const payload = {
        email: a.address || "",
        api_key: a.api_key || a.apiKey || "",
        imap_password: a.imap_password || a.imapPassword || "",
        client_id: a.client_id || a.clientId || "",
        refresh_token: a.refresh_token || a.refreshToken || "",
        otp_url: otpPath ? new URL(otpPath, location.origin).href : "",
      };
      if (
        !payload.api_key &&
        !payload.imap_password &&
        !payload.refresh_token &&
        !payload.otp_url
      ) {
        ElMessage.warning(
          tt(
            "服务端未返回可显示的明文凭据，请检查权限或重试。",
            "Server returned no plaintext credentials. Check permissions or try again.",
          ),
        );
        return;
      }
      reveal(tt("邮箱密钥信息", "Mailbox Credentials"), payload);
    });
  }

  async function copySecret() {
    if (!isAlive()) return;
    await attempt(async () => {
      const copied = await copyText(secret.value);
      if (!isAlive()) return;
      if (copied) {
        ElMessage.success(tt("已复制", "Copied"));
      } else {
        ElMessage.error(tt("复制失败，请手动复制", "Copy failed. Copy manually."));
      }
    });
  }

  return {
    projectName,
    projectMode,
    secretOpen,
    secretTitle,
    secret,
    inboxDrawer,
    ruleDialogOpen,
    ruleForm,
    openInboxDrawer,
    reveal,
    openCreateClientRuleDialog,
    openEditClientRuleDialog,
    applyPresetToRuleForm,
    submitClientRuleDialog,
    createClient,
    updateClient,
    copyClientKey,
    deleteClient,
    showCredentials,
    copySecret,
  };
}
