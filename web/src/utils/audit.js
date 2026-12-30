import { isEnglishLocale, tt } from "../i18n/index.js";
import { createLocalizedMap } from "./coerce.js";

// Keep audit action presentation in one compact bilingual tuple table so new backend
// actions remain readable and localized without duplicating mirrored dictionaries.
const AUDIT_ACTION_PAIRS = Object.freeze({
  login: ["登录后台", "Sign In"],
  logout: ["退出登录", "Sign Out"],
  session_check: ["检查登录", "Check Session"],
  session_refresh: ["刷新登录", "Refresh Session"],
  change_password: ["修改密码", "Change Password"],
  create: ["创建", "Create"],
  update: ["更新", "Update"],
  correct_email: ["修改主号邮箱", "Update Account Email"],
  delete: ["删除", "Delete"],
  sync: ["同步主号", "Sync Account"],
  sync_hme_aliases: ["同步隐私邮箱", "Sync Hide My Email"],
  set_mail_transport: ["切换收信方式", "Switch Mail Mode"],
  rotate_key: ["更换 API Key", "Rotate API Key"],
  rotate_credentials: ["更换凭据", "Rotate Credentials"],
  rotate_all_credentials: ["更换全部凭据", "Rotate All Credentials"],
  toggle: ["切换开关", "Toggle Status"],
  move_group: ["移动分组", "Move Group"],
  create_random: ["批量创建邮箱", "Batch Create Aliases"],
  alias_create: ["创建隐私邮箱", "Create Alias"],
  alias_update: ["更新隐私邮箱", "Update Alias"],
  alias_delete: ["删除隐私邮箱", "Delete Alias"],
  alias_create_manual: ["手动创建邮箱", "Create Alias Manually"],
  alias_auto_create_set: ["设置自动创建", "Set Auto-Create"],
  alias_auto_create_keys_read: ["读取创建密钥", "Read Auto-Create Keys"],
  alias_auto_create_keys_ack: ["确认创建密钥", "Confirm Auto-Create Keys"],
  alias_creation_job_start: ["开始批量创建", "Start Batch Creation"],
  alias_creation_job_stop: ["停止批量创建", "Stop Batch Creation"],
  apple_auth_start: ["登录旧通道", "Sign In Legacy Channel"],
  apple_auth_verify: ["验证旧通道", "Verify Legacy Sign-In"],
  apple_account_auth: ["登录新通道", "Sign In Account Channel"],
  apple_account_logout: ["退出新通道", "Sign Out Account Channel"],
  apple_account_verify: ["验证新通道", "Verify Account Sign-In"],
  apple_session_clear: ["退出旧通道", "Sign Out Legacy Channel"],
  pool_claim: ["领取邮箱", "Claim Mailbox"],
  pool_release: ["归还邮箱", "Release Mailbox"],
  pool_commit: ["确认使用邮箱", "Confirm Mailbox Use"],
  pool_renew: ["延长邮箱占用", "Extend Mailbox Hold"],
  pool_settings: ["更新邮箱池设置", "Update Pool Settings"],
  pool_enroll: ["加入邮箱池", "Add to Pool"],
  pool_client_create: ["创建项目客户端", "Create Pool Client"],
  pool_client_update: ["更新项目客户端", "Update Pool Client"],
  pool_project_share: ["共享项目邮箱", "Share Project Mailbox"],
  pool_project_claim: ["领取共用邮箱", "Claim Project Mailboxes"],
  pool_project_unshare: ["取消共享邮箱", "Unshare Project Mailbox"],
  archive_gc: ["整理归档邮件", "Compact Archive"],
  "archive.prune": ["清理归档空间", "Clean Up Archive"],
  inbox_sync: ["同步邮件", "Sync Mail"],
  assign: ["归类邮件", "Assign Mail"],
  discard: ["丢弃未匹配邮件", "Discard Unmatched Mail"],
  "account.pacing.update": ["调整请求频率", "Update Request Pace"],
  "account.self_heal.probe": ["检查自动恢复", "Check Recovery"],
  "account.self_heal.transition": ["恢复状态变更", "Recovery State Change"],
  apple_native_login: ["登录原生设备", "Sign In Native Device"],
  apple_native_verify: ["验证原生设备", "Verify Native Device"],
  apple_native_logout: ["退出原生设备", "Sign Out Native Device"],
  apple_device_code: ["获取设备验证码", "Get Device Code"],
  apple_aps_respond: ["确认推送登录", "Approve Push Sign-In"],
  apple_family_refresh: ["刷新家庭共享", "Refresh Family Sharing"],
  apple_family_invite: ["发送家庭邀请", "Send Family Invite"],
  apple_family_accept: ["接受家庭邀请", "Accept Family Invite"],
  apple_family_remove: ["移除家庭成员", "Remove Family Member"],
  apple_family_storage: ["调整共享空间", "Update Shared Storage"],
  apple_plus_resolve: ["检查 iCloud+ 状态", "Check iCloud+ Status"],
  apple_store_login: ["登录商店账号", "Sign In App Store"],
  hme_connection: ["更新邮箱连接", "Update Alias Connection"],
  resource_authorization: ["更新资源授权", "Update Access"],
  "device_app_password.create": ["生成专用密码", "Create App Password"],
  "device_app_password.revoke": ["删除专用密码", "Revoke App Password"],
  pool_client_policy: ["更新客户端配额", "Update Client Quota"],
  pool_member_update: ["更新成员状态", "Update Member Status"],
  pool_retirement_recovery: ["恢复停用记录", "Recover Retired Record"],
  "pool.retirement.recover_snapshot": ["恢复停用备份", "Restore Retired Backup"],
  "webhook.replay": ["重发通知", "Resend Webhook"],
  challenge_approve: ["批准登录验证", "Approve Sign-In Check"],
  challenge_deny: ["拒绝登录验证", "Deny Sign-In Check"],
  approve: ["批准验证", "Approve Check"],
  deny: ["拒绝验证", "Deny Check"],
  expire: ["过期释放", "Expire & Release"],
  release: ["释放占用", "Release Hold"],
  reschedule: ["重新安排任务", "Reschedule Task"],
  retry: ["重试任务", "Retry Task"],
  "key_rotation.start": ["开始更换密钥", "Start Key Rotation"],
  "key_rotation.retire_primary": ["停用旧主密钥", "Retire Old Master Key"],
  "crypto.reject_unkeyed": ["开关旧令牌拦截", "Toggle Legacy Token Block"],
  "operator.create": ["添加操作员", "Add Operator"],
  "operator.update": ["修改权限", "Update Permissions"],
  "operator.disable": ["停用操作员", "Disable Operator"],
  "operator.password_reset": ["重置密码", "Reset Password"],
  "operator.delete": ["删除操作员", "Delete Operator"],
  "batch.create": ["新建批量任务", "Create Batch Task"],
  "batch.pause": ["暂停批量任务", "Pause Batch Task"],
  "batch.resume": ["继续批量任务", "Resume Batch Task"],
  "batch.cancel": ["取消批量任务", "Cancel Batch Task"],
  "batch.retry-dead-letter": ["重试失败任务", "Retry Failed Tasks"],
  account_doctor: ["诊断账号", "Diagnose Account"],
  batch_account_doctor: ["批量诊断账号", "Batch Diagnose Accounts"],
  "account.update": ["更新账号设置", "Update Account"],
  alias_delete_item: ["从 Apple 删除邮箱", "Delete Alias on Apple"],
  apple_account_auth_code: ["请求新通道验证码", "Request Account Code"],
  apple_auth_code: ["请求旧通道验证码", "Request Legacy Code"],
  apple_native_code_request: ["请求设备验证码", "Request Device Code"],
  device_onboard: ["添加受信任设备", "Add Trusted Device"],
  device_onboard_verify: ["验证新设备登录", "Verify New Device"],
  challenge_submit: ["提交登录验证", "Submit Sign-In Check"],
  aps_approval: ["确认设备登录", "Approve Device Sign-In"],
  circle_pairing: ["配对受信任设备", "Pair Trusted Device"],
  family_member_add: ["添加家庭成员", "Add Family Member"],
  apple_family_create: ["创建家庭组", "Create Family Group"],
  apple_family_enable_storage_sharing: ["开启空间共享", "Share Family Storage"],
  apple_family_invite_create: ["创建家庭邀请", "Create Family Invite"],
  apple_family_join_organizer: ["加入家庭组", "Join Family Group"],
  apple_family_join_storage: ["加入共享空间", "Join Shared Storage"],
  apple_family_member_code_request: ["请求成员验证码", "Request Member Code"],
  apple_family_member_verify: ["验证成员身份", "Verify Member"],
  apple_plus_subscribe: ["变更 iCloud+ 订阅", "Change iCloud+ Plan"],
  apple_plus_cancel_renewal: ["取消自动续费", "Cancel Auto-Renewal"],
  apple_plus_resume_renewal: ["恢复自动续费", "Resume Auto-Renewal"],
  apple_store_verify: ["验证商店登录", "Verify Store Sign-In"],
  apple_store_logout: ["退出商店账号", "Sign Out App Store"],
  subscribe: ["开通或变更订阅", "Change Subscription"],
  reveal_credentials: ["查看邮箱凭据", "View Alias Credentials"],
  export_credentials: ["导出邮箱凭据", "Export Alias Credentials"],
  bind_account: ["绑定收信通道", "Link Mail Receiver"],
  unbind_account: ["解绑收信通道", "Unlink Mail Receiver"],
  grant_put: ["授予权限", "Grant Permission"],
  grant_delete: ["撤销权限", "Revoke Permission"],
  trusted_2fa: ["完成双重验证", "Complete 2FA"],
  alias_local_candidate_cleanup: ["清理待确认邮箱", "Clean Pending Aliases"],
  apple_aps_connect: ["连接推送", "Connect Push"],
  apple_aps_delete: ["删除推送绑定", "Remove Push Link"],
  apple_aps_device_identity: ["更新虚拟设备", "Update Virtual Device"],
  apple_aps_disconnect: ["断开推送", "Disconnect Push"],
  apple_aps_provision: ["获取推送证书", "Get Push Certificate"],
  apple_device_register: ["登记虚拟设备", "Register Virtual Device"],
  key_rotation_inventory: ["检查加密覆盖", "Check Key Coverage"],
  key_rotation_status: ["查看换钥进度", "Check Rotation Progress"],
  creation_job_enqueued: ["加入创建队列", "Queue Batch Creation"],
  alias_delete_job_start: ["开始批量删除", "Start Batch Deletion"],
  pool_reclaim: ["回收过期邮箱", "Reclaim Expired Mailboxes"],
  pool_retirement_reconcile: ["核对停用记录", "Check Retired Records"],
  pool_refresh: ["刷新邮箱池统计", "Refresh Pool Stats"],
  health_probe: ["自动健康检查", "Health Check"],
  self_check: ["系统自动检查", "System Self-Check"],
  session_revoke: ["退出指定会话", "Sign Out Session"],
  login_failed: ["登录失败", "Sign-In Failed"],
  START_FAMILY_SHARING: ["开启家庭共享", "Start Family Sharing"],
  other: ["其他操作", "Other Action"],
});

const AUDIT_ACTION_ALIASES = Object.freeze({
  admin_login: "login",
  admin_logout: "logout",
  admin_change_password: "change_password",
  update_alias: "alias_update",
  "apple.aps.respond": "apple_aps_respond",
  "apple.device.code": "apple_device_code",
  apple_family_share_storage: "apple_family_enable_storage_sharing",
  apple_family_invite_accept: "apple_family_accept",
  apple_family_member_add: "family_member_add",
  apple_family_member_remove: "apple_family_remove",
  cancel_auto_renew: "apple_plus_cancel_renewal",
  resume_auto_renew: "apple_plus_resume_renewal",
  operator_update: "operator.update",
  key_rotation_reject_unkeyed_tokens: "crypto.reject_unkeyed",
  key_rotation_retire_primary: "key_rotation.retire_primary",
  key_rotation_start: "key_rotation.start",
  alias_creation_job_enqueued: "creation_job_enqueued",
  "session.revoke": "session_revoke",
  auth_session_revoke: "session_revoke",
  admin_login_failed: "login_failed",
  JOIN_FAMILY: "apple_family_join_organizer",
});

export const auditActionLabels = createLocalizedMap(AUDIT_ACTION_PAIRS, AUDIT_ACTION_ALIASES);

const AUDIT_RESULT_PAIRS = Object.freeze({
  success: ["成功", "Succeeded"],
  partial: ["部分完成", "Partial"],
  degraded: ["部分异常", "Degraded"],
  failed: ["失败", "Failed"],
  error: ["错误", "Error"],
  denied: ["已拒绝", "Denied"],
  approved: ["已批准", "Approved"],
  disabled: ["已拦截", "Blocked"],
  review: ["待复核", "Needs Review"],
  healthy: ["已恢复", "Healthy"],
  quarantined: ["暂停保护", "Paused"],
  probing: ["检查中", "Checking"],
  manual_required: ["需手动处理", "Manual Action"],
  queued: ["排队中", "Queued"],
  pending: ["处理中", "Pending"],
  cancelled: ["已取消", "Cancelled"],
  skipped: ["已跳过", "Skipped"],
  authenticated: ["已验证", "Verified"],
  ready: ["已就绪", "Ready"],
  verification_required: ["需验证", "2FA Required"],
});

const AUDIT_RESULT_ALIASES = Object.freeze({
  succeeded: "success",
  ok: "success",
  failure: "failed",
  deny: "denied",
  approve: "approved",
  canceled: "cancelled",
});

const AUDIT_DETAIL_PAIRS = Object.freeze({
  authenticated: ["验证通过", "Verified"],
  account_disabled: ["操作员已停用", "Operator disabled"],
  credentials_changed: ["密码已改，请重新登录", "Credentials changed; sign in again"],
  current_password_invalid: ["当前密码不正确", "Current password is wrong"],
  invalid_credentials: ["账号或密码不正确", "Invalid login details"],
  invalid_password: ["密码不正确", "Wrong password"],
  invalid_csrf: ["安全校验失败", "Security check failed"],
  csrf_mismatch: ["安全校验失败", "Security token mismatch"],
  cookie_missing: ["缺少登录凭证", "Missing login cookie"],
  form_token_missing: ["缺少安全校验", "Missing security token"],
  token_mismatch: ["登录校验不匹配", "Security token mismatch"],
  fetch_site_cross_site: ["已拦截跨站请求", "Cross-site request blocked"],
  origin_invalid: ["请求来源无效", "Invalid request origin"],
  origin_host_mismatch: ["请求来源域名不匹配", "Request origin mismatch"],
  rate_limited: ["请求太频繁，已暂停", "Too many requests"],
  too_many_attempts: ["尝试过多，暂时锁定", "Temporarily locked"],
  session_expired: ["登录已过期", "Session expired"],
  session_revoked: ["登录已退出", "Session signed out"],
  logged_out: ["已退出登录", "Signed out"],
  password_changed: ["密码已修改", "Password updated"],
  unauthorized: ["未登录或无权访问", "Unauthorized"],
  forbidden: ["权限不足", "No permission"],
  account_locked: ["账号已锁定", "Account locked"],
  missing_credentials: ["未填写账号或密码", "Missing login details"],
  batch: ["批量执行", "Batch run"],
  runtime_handover_pending: ["已保存，重启后生效", "Saved; restart to apply"],
  "public otp pickup": ["通过链接获取验证码", "Code read via link"],
  "public mail pickup": ["通过链接查看邮件", "Mail read via link"],
  "[redacted]": ["已隐藏敏感信息", "Hidden"],
  true: ["已开启", "Enabled"],
  false: ["已关闭", "Disabled"],
  ok: ["已完成", "Done"],
  success: ["成功", "Succeeded"],
});

const AUDIT_DETAIL_ALIASES = Object.freeze({
  csrf_invalid: "invalid_csrf",
  logout: "logged_out",
  password_updated: "password_changed",
});

const PACING_MODE_PAIRS = Object.freeze({
  auto: ["恢复自动", "Auto mode"],
  pinned_cautious: ["保持低频", "Keep slow"],
  reset_window: ["重置并恢复自动", "Reset & resume auto"],
  normal: ["正常频率", "Normal pace"],
  cautious: ["放慢频率", "Slow pace"],
  conservative: ["保守模式", "Conservative"],
  minimal: ["极低频率", "Minimal"],
  manual: ["手动按需", "Manual"],
});

function pickPair(pairs, aliases, key, english) {
  if (Object.hasOwn(pairs, key)) return english ? pairs[key][1] : pairs[key][0];
  if (aliases && Object.hasOwn(aliases, key)) {
    const target = pairs[aliases[key]];
    if (target) return english ? target[1] : target[0];
  }
  return null;
}

const ZH_TOKEN_WORDS = Object.freeze({
  admin: "管理员", account: "主号", accounts: "主号", alias: "隐藏邮箱", aliases: "隐藏邮箱",
  pool: "邮箱池", mail: "邮件", inbox: "收件箱", login: "登录", logout: "退出", session: "会话",
  create: "创建", update: "更新", delete: "删除", remove: "移除", sync: "同步", refresh: "刷新",
  probe: "探测", rotate: "轮换", key: "密钥", batch: "批量任务", operator: "操作员", family: "家庭组",
  device: "设备", challenge: "验证", approve: "批准", deny: "拒绝", verify: "验证", revoke: "注销",
  start: "启动", stop: "停止", pause: "暂停", resume: "继续", cancel: "取消", retry: "重试",
});

const EN_ACRONYMS = { "2fa": "2FA", api: "API", aps: "APS", hme: "HME", id: "ID", ip: "IP" };

export function humanizeCodeToken(code, english = isEnglishLocale()) {
  const raw = String(code ?? "").trim();
  if (!raw) return english ? "Unknown Action" : "未知操作";
  if (!/[_.:/-]/.test(raw)) {
    if (english && /[\u4e00-\u9fff]/.test(raw)) return "Other Action";
    return english ? raw.charAt(0).toUpperCase() + raw.slice(1) : raw;
  }
  const parts = raw.split(/[_.:/-]+/).map((p) => p.trim()).filter(Boolean);
  if (!parts.length) return english ? "Unknown Action" : "未知操作";
  if (english) {
    if (/[\u4e00-\u9fff]/.test(raw)) return "Other Action";
    return parts
      .map((w) => {
        const lw = w.toLowerCase();
        return EN_ACRONYMS[lw] || lw.charAt(0).toUpperCase() + lw.slice(1);
      })
      .join(" ");
  }
  return parts
    .map((w) => {
      const lw = w.toLowerCase();
      return Object.hasOwn(ZH_TOKEN_WORDS, lw) ? ZH_TOKEN_WORDS[lw] : w.charAt(0).toUpperCase() + w.slice(1);
    })
    .join(" · ");
}

export function auditActionLabel(action) {
  const clean = String(action ?? "").trim();
  if (!clean) return tt("未知操作", "Unknown Action");
  const english = isEnglishLocale();
  return (
    pickPair(AUDIT_ACTION_PAIRS, AUDIT_ACTION_ALIASES, clean, english) ??
    pickPair(AUDIT_ACTION_PAIRS, AUDIT_ACTION_ALIASES, clean.toLowerCase(), english) ??
    humanizeCodeToken(clean, english)
  );
}

// Strict UI display helper for #24: NEVER exposes raw snake_case / dot.case codes in UI rows or modals.
export const formatAuditActionDisplay = auditActionLabel;

const FAILED_RESULTS = new Set([
  "failed", "failure", "error", "denied", "deny", "unauthorized", "forbidden", "rate_limited",
]);

export function isFailedAuditRow(row) {
  const resultKey = String(row?.result ?? row?.status ?? "").trim().toLowerCase();
  const actionKey = String(row?.action ?? "").trim().toLowerCase();
  if (FAILED_RESULTS.has(resultKey)) return true;
  if (actionKey.endsWith("_failed") || actionKey.includes("login_failed")) return true;
  return Boolean(row?.failed || row?.error);
}

export function formatAuditResultDisplay(result, row = null) {
  const key = String(result ?? "").trim().toLowerCase();
  const english = isEnglishLocale();
  if (key) {
    const hit = pickPair(AUDIT_RESULT_PAIRS, AUDIT_RESULT_ALIASES, key, english);
    if (hit !== null) return hit;
  }
  if (!key || key === "-") {
    return isFailedAuditRow(row) ? tt("失败", "Failed") : tt("已记录/未知", "Recorded / Unknown");
  }
  if (/[_.]/.test(key)) return humanizeCodeToken(key, english);
  if (english && /[\u4e00-\u9fff]/.test(String(result))) return "Recorded";
  return String(result);
}

const ROUTINE_SESSION_ACTIONS = new Set([
  "login", "admin_login", "logout", "admin_logout",
  "session_refresh", "session_heartbeat", "session_check", "admin_session_refresh",
]);

const SENSITIVE_AUDIT_ACTION_RE =
  /(?:revoke|delete|remove|rotate|permission|rbac|role|antiban|anti_ban|key|secret|password|native|apple|device|operator|policy|export|reveal)/i;

export function isRoutineAuditEntry(row) {
  if (!row || typeof row !== "object") return false;
  if (row.isProbe || row.is_probe) return true;
  const user = String(row.username ?? "").trim().toLowerCase();
  const act = String(row.action ?? "").trim().toLowerCase();
  const res = String(row.resource ?? row.resourceType ?? row.target ?? "").trim().toLowerCase();
  const det = String(row.detail ?? row.summary ?? "").trim().toLowerCase();

  if (
    user.includes("probe_") ||
    det.includes("probe_recovery_user") ||
    /(?:^|[_.-])(?:probe|healthz|readyz|livez|health_check|self_check|self-check)(?:$|[_.-])/i.test(act) ||
    /(?:\/healthz|\/readyz|\/livez|self-check|health_probe)/i.test(`${res} ${det}`)
  ) {
    return true;
  }
  if (isFailedAuditRow(row) || SENSITIVE_AUDIT_ACTION_RE.test(act)) return false;
  return ROUTINE_SESSION_ACTIONS.has(act);
}

export function formatKeyringIdLabel(rawId, english = isEnglishLocale()) {
  const clean = String(rawId ?? "").trim();
  if (!clean || clean === "-") return "-";
  const quarterMatch = clean.match(/^k(\d{4})q([1-4])$/i);
  if (quarterMatch) {
    return english ? `${quarterMatch[1]} Q${quarterMatch[2]} Key` : `${quarterMatch[1]} Q${quarterMatch[2]} 密钥`;
  }
  const lower = clean.toLowerCase();
  if (lower === "primary") return english ? "Original Master Key" : "旧主密钥";
  if (lower === "configured_key") return english ? "Configured Key" : "当前密钥";
  const revMatch = clean.match(/^v(\d+)$/i);
  if (revMatch) return english ? `Key v${revMatch[1]}` : `加密密钥 v${revMatch[1]}`;
  if (/^[a-z0-9]+(?:_[a-z0-9]+)+$/i.test(clean)) return humanizeCodeToken(clean, english);
  return clean;
}

const AUDIT_KV_KEY_LABELS = Object.freeze({
  from: ["原状态", "From"], to: ["目标状态", "To"], count: ["数量", "Count"],
  account_id: ["账号", "Account"], alias_id: ["隐藏邮箱", "Alias"], client_id: ["客户端", "Client"],
  lease_id: ["占用", "Allocation"], operator_id: ["操作员编号", "Operator ID"], device_id: ["设备", "Device"],
  challenge_id: ["验证单", "Challenge"], job_id: ["任务", "Task"], task_id: ["任务", "Task"],
  group_id: ["分组", "Group"], target_id: ["目标编号", "Target ID"], resource_id: ["资源编号", "Resource ID"],
  reason: ["原因", "Reason"], status: ["状态", "Status"], state: ["状态", "State"],
  mode: ["模式", "Mode"], role: ["角色", "Role"], username: ["操作员", "Username"],
  operator: ["操作员", "Operator"], actor: ["操作员", "Actor"], ip: ["来源地址", "Client IP"],
  client_ip: ["来源地址", "Client IP"], target: ["目标", "Target"], key_id: ["密钥", "Key"],
  active_key_id: ["当前密钥", "Active Key"], target_key_id: ["目标密钥", "Target Key"],
  bound_key_id: ["绑定密钥", "Bound Key"], rotated: ["已更换", "Rotated"], enabled: ["已启用", "Enabled"],
  disabled: ["已停用", "Disabled"], auto_heal: ["自动恢复", "Auto-Recover"],
  v2_write_enabled: ["新格式写入", "New Format Write"], reject_unkeyed_tokens: ["拦截旧格式数据", "Block Legacy Data"],
  scope: ["范围", "Scope"], source: ["来源", "Source"], storage_source: ["存储来源", "Storage Source"],
  transport: ["传输通道", "Transport"], channel: ["通道", "Channel"], method: ["方式", "Method"],
  purpose: ["用途", "Purpose"], result: ["结果", "Result"], code: ["状态码", "Code"],
  detail: ["说明", "Detail"], total: ["总计", "Total"], processed: ["已处理", "Processed"],
  succeeded: ["成功数", "Succeeded"], failed: ["失败数", "Failed"], deleted: ["已清理", "Deleted"],
  skipped: ["已跳过", "Skipped"], shard_size: ["每批数量", "Batch Size"], email: ["邮箱", "Email"],
});

const AUDIT_KV_VALUE_LABELS = Object.freeze({
  healthy: ["健康在线", "Healthy"], degraded: ["部分异常", "Degraded"], reauth_pending: ["待重新认证", "Re-auth Pending"],
  quarantined: ["暂停保护", "Paused"], manual_required: ["需人工介入", "Manual Required"], disabled: ["已停用", "Disabled"],
  enabled: ["已启用", "Enabled"], active: ["正常启用", "Active"], inactive: ["未启用", "Inactive"],
  online: ["在线", "Online"], offline: ["离线", "Offline"], pending: ["待处理", "Pending"],
  running: ["进行中", "Running"], queued: ["排队中", "Queued"], completed: ["已完成", "Completed"],
  failed: ["失败", "Failed"], cancelled: ["已取消", "Cancelled"], canceled: ["已取消", "Cancelled"],
  approved: ["已批准", "Approved"], denied: ["已拒绝", "Denied"], expired: ["已过期", "Expired"],
  consumed: ["已核验", "Consumed"], local: ["本地存储", "Local Storage"], database: ["数据库", "Database"],
  db: ["数据库", "Database"], env: ["环境变量", "Environment"], memory: ["内存缓存", "Memory"],
  redis: ["缓存服务", "Cache"], file: ["本地文件", "Local File"], keyring: ["密钥列表", "Key List"],
  super_admin: ["超级管理员", "Super Admin"], admin: ["管理员", "Administrator"], operator: ["运维操作员", "Operator"],
  viewer: ["只读审计员", "Read-only Auditor"], auditor: ["只读审计员", "Auditor"], all: ["全量范围", "All"],
  pool: ["邮箱池", "Mailbox Pool"], account: ["主号", "Account"], accounts: ["主号集合", "Accounts"],
  alias: ["隐藏邮箱", "Alias"], aliases: ["隐藏邮箱集合", "Aliases"], imap: ["IMAP 邮件通道", "IMAP Mail"],
  aps: ["Apple 推送通道", "Apple Push"], web: ["网页会话", "Web Session"],
  account_web: ["账号网页会话", "Account Web Session"], apple_account_web: ["账号网页会话", "Account Web Session"],
  icloud_web: ["iCloud 网页会话", "iCloud Web Session"], icloud_web_hme: ["iCloud 网页会话", "iCloud Web Session"],
  native: ["原生设备会话", "Native Device"], gsa_native: ["原生设备会话", "Native Device"],
  device: ["受信任设备", "Trusted Device"], sms: ["短信验证码", "SMS Code"],
  manual: ["手动触发", "Manual"], automatic: ["自动调度", "Automatic"],
  scheduled: ["定时巡检", "Scheduled"], system: ["系统自动", "System"], none: ["无", "None"],
});

const NUMERIC_ID_KEYS = new Set([
  "account_id", "alias_id", "client_id", "lease_id", "operator_id",
  "target_id", "resource_id", "group_id", "device_id", "challenge_id",
]);

function normalizeAuditKvKey(rawKey) {
  return String(rawKey ?? "")
    .trim()
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2")
    .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
    .replace(/[.-]+/g, "_")
    .toLowerCase();
}

function formatAuditKvKeyLabel(normKey, english) {
  const hit = AUDIT_KV_KEY_LABELS[normKey];
  return hit ? (english ? hit[1] : hit[0]) : humanizeCodeToken(normKey, english);
}

function formatAuditKvValueLabel(normKey, rawVal, english) {
  if (rawVal === null || rawVal === undefined) return "-";
  if (typeof rawVal === "boolean") return rawVal ? (english ? "Yes" : "是") : (english ? "No" : "否");
  const clean = String(rawVal).trim().replace(/^["']|["']$/g, "");
  if (!clean) return "-";
  const lower = clean.toLowerCase();
  if (lower === "true") return english ? "Yes" : "是";
  if (lower === "false") return english ? "No" : "否";

  if (normKey.includes("key_id") || /^k\d{4}q[1-4]$/i.test(clean)) return formatKeyringIdLabel(clean, english);
  if (NUMERIC_ID_KEYS.has(normKey) && /^\d+$/.test(clean)) return `#${clean}`;
  if (
    /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(clean) ||
    ((normKey.endsWith("_id") || normKey === "target") && /^[0-9a-f]{8,}$/i.test(clean) && !/^\d+$/.test(clean))
  ) {
    return english ? "Linked record" : "已关联记录";
  }

  if (normKey === "mode") {
    const hit = pickPair(PACING_MODE_PAIRS, null, lower, english);
    if (hit !== null) return hit;
  }

  if (Object.hasOwn(AUDIT_KV_VALUE_LABELS, lower)) {
    return english ? AUDIT_KV_VALUE_LABELS[lower][1] : AUDIT_KV_VALUE_LABELS[lower][0];
  }
  const detailHit = pickPair(AUDIT_DETAIL_PAIRS, AUDIT_DETAIL_ALIASES, lower, english);
  if (detailHit !== null) return detailHit;

  const actionHit = pickPair(AUDIT_ACTION_PAIRS, AUDIT_ACTION_ALIASES, lower, english);
  if (actionHit !== null) return actionHit;

  if (/^[a-z][a-z0-9]*(?:[_.-][a-z0-9]+)+$/i.test(clean) && !clean.includes("@") && !/^\d+\.\d+/.test(clean)) {
    return humanizeCodeToken(clean, english);
  }
  return clean.replace(/\bk(\d{4})q([1-4])\b/gi, (m) => formatKeyringIdLabel(m, english));
}

function renderAuditKvEntries(entries, english, prefixText = "") {
  const sep = english ? ": " : "：";
  const byKey = new Map();
  const ordered = [];
  for (const [rawK, rawV] of entries) {
    const normK = normalizeAuditKvKey(rawK);
    if (!normK) continue;
    ordered.push([normK, rawV]);
    if (!byKey.has(normK)) byKey.set(normK, rawV);
  }
  if (!ordered.length) return "";

  const segments = [];
  if (prefixText) segments.push(prefixText);

  const hasTransition = byKey.has("from") && byKey.has("to");
  if (hasTransition) {
    const fromLabel = formatAuditKvValueLabel("from", byKey.get("from"), english);
    const toLabel = formatAuditKvValueLabel("to", byKey.get("to"), english);
    segments.push(english ? `Transition: ${fromLabel} → ${toLabel}` : `状态变更：${fromLabel} → ${toLabel}`);
  }

  for (const [normK, rawV] of ordered) {
    if (hasTransition && (normK === "from" || normK === "to")) continue;
    if (ordered.length === 1 && !prefixText && normK === "count" && /^\d+$/.test(String(rawV).trim())) {
      const n = String(rawV).trim();
      segments.push(english ? `Processed ${n} items` : `批量处理 ${n} 项`);
      continue;
    }
    segments.push(`${formatAuditKvKeyLabel(normK, english)}${sep}${formatAuditKvValueLabel(normK, rawV, english)}`);
  }
  return segments.join(" · ");
}

function sanitizeAuditFreeTextFragment(fragment, english) {
  let out = String(fragment ?? "").trim().replace(/^[,;|·\s]+|[,;|·\s]+$/g, "");
  if (!out) return "";
  const single = translateSingleAuditToken(out, english);
  if (single) return single;
  out = out.replace(/\bk(\d{4})q([1-4])\b/gi, (m) => formatKeyringIdLabel(m, english));
  return out.replace(/\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b/gi, (match, offset, full) => {
    if (full[offset - 1] === "@" || full[offset + match.length] === "@" || full[offset - 1] === "/") return match;
    const lower = match.toLowerCase();
    if (Object.hasOwn(AUDIT_KV_VALUE_LABELS, lower)) {
      return english ? AUDIT_KV_VALUE_LABELS[lower][1] : AUDIT_KV_VALUE_LABELS[lower][0];
    }
    const detailHit = pickPair(AUDIT_DETAIL_PAIRS, AUDIT_DETAIL_ALIASES, lower, english);
    return detailHit ?? humanizeCodeToken(match, english);
  });
}

function humanizeAuditKeyValueSummary(rawInput, english = isEnglishLocale()) {
  const raw = String(rawInput ?? "").trim();
  if (!raw) return "";

  if (raw.startsWith("{") && raw.endsWith("}")) {
    try {
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        const rendered = renderAuditKvEntries(Object.entries(parsed), english);
        if (rendered) return rendered;
      }
    } catch {
      // Fall through to key=value token parser
    }
  }

  if (!/https?:\/\//i.test(raw) && /\b[a-z][a-z0-9_.-]*\s*=\s*[^\s,;|]+/i.test(raw)) {
    const kvRegex = /([a-z][a-z0-9_.-]*)\s*=\s*("[^"]*"|'[^']*'|[^\s,;|]+)/gi;
    const entries = [];
    let firstIndex = -1;
    let match;
    while ((match = kvRegex.exec(raw)) !== null) {
      if (firstIndex === -1) firstIndex = match.index;
      entries.push([match[1], match[2]]);
    }
    if (entries.length > 0) {
      const prefixClean = firstIndex > 0 ? sanitizeAuditFreeTextFragment(raw.slice(0, firstIndex), english) : "";
      const rendered = renderAuditKvEntries(entries, english, prefixClean);
      if (rendered) return rendered;
    }
  }

  const colonMatch = raw.match(/^([a-z][a-z0-9_.-]*)\s*:\s*([^\s,;|]+)$/i);
  if (colonMatch) {
    const normK = normalizeAuditKvKey(colonMatch[1]);
    if (Object.hasOwn(AUDIT_KV_KEY_LABELS, normK)) {
      return renderAuditKvEntries([[normK, colonMatch[2]]], english);
    }
  }

  return sanitizeAuditFreeTextFragment(raw, english);
}

function translateSingleAuditToken(token, english = isEnglishLocale()) {
  const clean = String(token ?? "").trim();
  if (!clean) return "";
  const lower = clean.toLowerCase();

  const detailHit = pickPair(AUDIT_DETAIL_PAIRS, AUDIT_DETAIL_ALIASES, lower, english);
  if (detailHit !== null) return detailHit;

  const kvMatch = clean.match(/^(?:reason|status|code|detail)\s*[:=]\s*([a-z0-9_.-]+)$/i);
  if (kvMatch) {
    const kvKey = kvMatch[1].toLowerCase();
    const mapped = pickPair(AUDIT_DETAIL_PAIRS, AUDIT_DETAIL_ALIASES, kvKey, english);
    if (mapped !== null) return mapped;
    if (Object.hasOwn(AUDIT_KV_VALUE_LABELS, kvKey)) {
      return english ? AUDIT_KV_VALUE_LABELS[kvKey][1] : AUDIT_KV_VALUE_LABELS[kvKey][0];
    }
    return humanizeCodeToken(kvMatch[1], english);
  }

  const countMatch = clean.match(/^count=(\d+)$/i);
  if (countMatch) return english ? `Processed ${countMatch[1]} items` : `处理 ${countMatch[1]} 项`;

  const modeMatch = clean.match(/^mode=([a-z0-9_.-]+)$/i);
  if (modeMatch) {
    const modeHit = pickPair(PACING_MODE_PAIRS, null, modeMatch[1].toLowerCase(), english);
    if (modeHit !== null) return modeHit;
    return english ? `Mode: ${humanizeCodeToken(modeMatch[1], true)}` : `模式：${humanizeCodeToken(modeMatch[1], false)}`;
  }

  if (/^[a-z0-9]+(?:_[a-z0-9]+)+$/i.test(clean)) return humanizeCodeToken(clean, english);
  return "";
}

export function formatAuditDetail(detail, fallbackReason = "") {
  const english = isEnglishLocale();
  const raw = String(detail ?? "").trim();
  const reason =
    typeof fallbackReason === "string" ? fallbackReason.trim() : String(fallbackReason?.reason ?? "").trim();
  const guardZh = (text) => (english && /[\u4e00-\u9fff]/.test(text) ? "Action details recorded" : text);

  if ((!raw || raw.toLowerCase() === "[redacted]") && reason) {
    const mappedReason = translateSingleAuditToken(reason, english);
    if (mappedReason) return mappedReason;
    if (reason.toLowerCase() !== "[redacted]") return guardZh(reason);
  }

  if (!raw) return "-";

  const mappedDetail = translateSingleAuditToken(raw, english);
  if (mappedDetail) return mappedDetail;
  const humanizedKv = humanizeAuditKeyValueSummary(raw, english);
  return guardZh(humanizedKv || raw);
}
