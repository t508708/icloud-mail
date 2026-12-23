import { summarizeThroughput } from "../api/admin/events.js";
import { eventOutcome, hasErrorLevel, isVerificationActivity, verificationFailed } from "./cockpitEventOutcome.js";
import {
  buildCapabilityHeatmap,
  isBusinessOrDisabledStandbySelfCheck,
  resolveCockpitCounts,
  resolveOverallPosture,
  resolveSelfCheckDisplay,
} from "../composables/useLiquidMotion.js";
import { isEnglishLocale, tt } from "../i18n/index.js";
import { auditActionLabels } from "./audit.js";

function toNonNegInt(value) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
}

export const WEB_STANDBY_CAPABILITY_KEYS = new Set(["account_web", "icloud_web"]);

const REASON_CATALOG = {
  capability_action_required: ["连接需重新验证", "Connection needs sign-in", "lg-badge--err"],
  imap_auth_paused: ["IMAP 登录已暂停", "IMAP sign-in paused", "lg-badge--err"],
  apple_auth_required: ["Apple 登录需重验", "Apple re-auth needed", "lg-badge--warn"],
  auto_login_action: ["自动登录需处理", "Auto sign-in needs action", "lg-badge--warn"],
  auto_login_needs_action: ["自动登录需处理", "Auto sign-in needs action", "lg-badge--warn"],
  apple_store_login: ["App Store 登录需验证", "App Store sign-in needed", "lg-badge--warn"],
  store_auth_required: ["商店连接需重登", "Store sign-in needed", "lg-badge--warn"],
  sync_error: ["收信失败", "Mail sync failed", "lg-badge--err"],
  sync_stale: ["收信较慢", "Mail sync delayed", "lg-badge--warn"],
  sync_paused: ["收信已暂停", "Mail sync paused", "lg-badge--warn"],
  auth_paused: ["登录已暂停", "Sign-in paused", "lg-badge--err"],
  auth_required: ["需要重新登录", "Sign-in required", "lg-badge--warn"],
  auth_invalid: ["登录已失效", "Sign-in expired", "lg-badge--err"],
  auth_challenge: ["待两步验证", "2FA pending", "lg-badge--warn"],
  action_required: ["需要手动处理", "Action needed", "lg-badge--err"],
  manual_required: ["待手动处理", "Action pending", "lg-badge--err"],
  hme_unavailable: ["隐藏邮箱暂不可用", "Hide My Email unavailable", "lg-badge--err"],
  device_revoked: ["虚拟设备已失效", "Virtual device revoked", "lg-badge--err"],
  revoked: ["登录状态已失效", "Session expired", "lg-badge--err"],
  rate_limited: ["触发频率限制", "Rate-limited", "lg-badge--warn"],
  apple_signin_restricted: ["Apple 登录临时受限", "Apple sign-in restricted", "lg-badge--warn"],
  apple_account_locked: ["Apple 账号已锁定", "Apple account locked", "lg-badge--err"],
  throttled: ["请求等待重试", "Waiting to retry", "lg-badge--warn"],
  risk_control: ["触发 Apple 限制", "Apple restriction", "lg-badge--warn"],
  quarantined: ["临时冷却中", "In cooldown", "lg-badge--warn"],
  circuit_open: ["代理线路暂停", "Proxy route paused", "lg-badge--err"],
  egress_circuit_open: ["代理线路暂停", "Proxy route paused", "lg-badge--err"],
  refresh_device_credentials: ["设备信息待补全", "Device info incomplete", "lg-badge--warn"],
  runtime_handover_pending: ["设备连接初始化中", "Device initializing", "lg-badge--info"],
  probe_failed: ["连接检查未通过", "Health check failed", "lg-badge--err"],
  probe_timeout: ["连接检查超时", "Health check timed out", "lg-badge--warn"],
  account_disabled: ["账号已停用", "Account disabled", "lg-badge--info"],
};

export const COCKPIT_REASON_META = Object.freeze(
  Object.fromEntries(
    Object.entries(REASON_CATALOG).map(([k, [zh, en, tone]]) => [
      k,
      Object.defineProperties({ tone }, { label: { enumerable: true, get: () => tt(zh, en) } }),
    ]),
  ),
);

const CODE_BILINGUAL = {
  capability_action_required: ["连接需重新验证", "Connection needs sign-in"],
  imap_auth_paused: ["IMAP 登录已暂停", "IMAP sign-in paused"],
  apple_auth_required: ["Apple 登录需重验", "Apple re-auth needed"],
  auto_login_action: ["自动登录需处理", "Auto sign-in action"],
  auto_login_needs_action: ["自动登录需处理", "Auto sign-in action"],
  apple_store_login: ["登录 App Store 订阅会话", "Signed in to App Store session"],
  apple_store_verify: ["验证 App Store 订阅登录", "Verified App Store sign-in"],
  apple_store_logout: ["退出 App Store 订阅会话", "Signed out of App Store session"],
  store_auth_required: ["订阅会话需重登", "Store re-sign-in needed"],
  apple_aps_respond: ["响应设备二次验证推送", "Responded to device 2FA push"],
  apple_native_login: ["登录 Apple 原生认证", "Signed in via Apple native auth"],
  apple_native_verify: ["验证 Apple 原生认证", "Verified Apple native auth"],
  apple_native_logout: ["退出 Apple 原生认证", "Signed out of Apple native auth"],
  apple_native_auth: ["Apple 原生认证", "Apple Native Auth"],
  apple_account_web: ["账号网页会话", "Account Web Session"],
  icloud_web_hme: ["iCloud 网页会话", "iCloud Web Session"],
  apple_store_session: ["App Store 订阅会话", "App Store Session"],
  family_sharing: ["Apple 家庭共享", "Family Sharing"],
  "family.storage_source": ["切换家庭存储来源", "Switched family storage source"],
  family_storage_source: ["切换家庭存储来源", "Switched family storage source"],
  web_keepalive: ["原生辅助网页保活", "Native-assisted web keepalive"],
  "account.web_keepalive": ["刷新网页自动保活", "Refreshed web keepalive"],
  device_onboard: ["注册虚拟受信设备", "Registered virtual trusted device"],
  device_renew: ["续期受信设备凭据", "Renewed trusted device credentials"],
  device_renewal: ["设备凭据续期", "Device credential renewal"],
  device_delete: ["移除受信设备", "Removed trusted device"],
  device_aps: ["虚拟 Mac 与推送", "Virtual Mac & Push"],
  gsa_native: ["Apple 原生认证", "Apple Native Auth"],
  icloud_plus: ["隐藏邮箱 (iCloud+)", "Hide My Email"],
  mail_receiver: ["邮件接收通道", "Mail Receiver"],
  account_web: ["账号网页会话", "Account Web Session"],
  icloud_web: ["iCloud 网页会话", "iCloud Web Session"],
  reachable_email_begin: ["发起可达邮箱验证", "Started reachable email verification"],
  reachable_email_verify: ["确认可达邮箱验证码", "Verified reachable email code"],
  reveal_credentials: ["查看主号敏感凭据", "Viewed account credentials"],
  credentials_changed: ["主号凭据已更新", "Updated account credentials"],
  runtime_handover_pending: ["设备连接初始化中", "Device initializing"],
  refresh_device_credentials: ["补全虚拟设备信息", "Refreshed device info"],
  key_rotation_status: ["查询密钥更新状态", "Checked key update status"],
  key_rotation_start: ["启动加密密钥更新", "Started key update"],
  key_rotation_retire: ["移除旧加密密钥", "Removed old key"],
  key_rotation_reject_unkeyed: ["切换旧密文拦截开关", "Toggled legacy cipher block"],
  primary_key_retirement_blocked: ["旧密钥暂无法移除", "Old key removal blocked"],
  apple_alias_confirmation_pending: ["隐私邮箱待上游目录确认", "Alias pending Apple confirmation"],
  alias_demand_sync: ["按需同步隐私邮箱", "Synced aliases on demand"],
  mail_sync: ["邮件同步", "Mail sync"],
  alias_create: ["创建隐私邮箱", "Created Hide My Email alias"],
  aps_push: ["APS 实时推送", "APS push"],
  pool_pickup: ["邮箱池取件", "Pool mail pickup"],
  auth_challenge: ["二次验证待办", "2FA verification"],
  auth_paused: ["认证已暂停", "Auth paused"],
  auth_required: ["认证会话需重验", "Re-auth required"],
  auth_invalid: ["认证凭据已失效", "Credentials invalid"],
  action_required: ["需人工介入恢复", "Manual action required"],
  manual_required: ["待人工介入", "Manual action pending"],
  hme_unavailable: ["隐藏邮箱通道受阻", "Hide My Email blocked"],
  sync_error: ["收件同步阻断", "Mail sync error"],
  sync_stale: ["收件同步滞后", "Mail sync delayed"],
  sync_paused: ["收件同步已暂停", "Mail sync paused"],
  rate_limited: ["触发上游限流保护", "Rate-limited"],
  apple_signin_restricted: ["Apple 登录临时受限", "Apple sign-in temporarily restricted"],
  apple_account_locked: ["Apple 账号安全锁定", "Apple account security locked"],
  risk_control: ["触发上游风控限制", "Risk-control throttled"],
  circuit_open: ["代理线路暂停", "Proxy route paused"],
  egress_circuit_open: ["代理线路暂停", "Proxy route paused"],
  probe_succeeded: ["连接检查已恢复", "Health check recovered"],
  probe_failed: ["连接检查未通过", "Health check failed"],
  probe_timeout: ["连接检查超时", "Health check timed out"],
  automatic_probe: ["自动检查连接", "Auto health check"],
  manual_probe: ["手动检查连接", "Manual health check"],
  account_disabled: ["主号已停用", "Account disabled"],
  session_expired: ["登录会话已过期", "Session expired"],
  validation_failed: ["请求参数校验未通过", "Validation failed"],
  permission_denied: ["操作权限受限", "Permission denied"],
  service_unavailable: ["服务暂不可用", "Service unavailable"],
  run_failed: ["任务执行失败", "Task failed"],
  run_cancelled: ["任务已取消", "Task cancelled"],
  not_configured: ["未启用", "Not enabled"],
  connect_all: ["一键连接修复", "Connect & repair all"],
  open_doctor: ["设备诊断", "Device diagnostics"],
  login: ["登录管理台", "Signed in to console"],
  logout: ["退出管理台", "Signed out of console"],
  "operator.login": ["登录管理台", "Signed in to console"],
  "operator.logout": ["退出管理台", "Signed out of console"],
  "operator.password": ["修改登录密码", "Changed operator password"],
  "pool.update": ["更新邮箱池配置", "Updated mailbox pool"],
  "pool.create": ["创建邮箱池配置", "Created mailbox pool entry"],
  "pool.delete": ["移除邮箱池配置", "Removed mailbox pool entry"],
  "pool.claim": ["申领池邮箱", "Claimed pool mailbox"],
  "pool.release": ["释放已分配邮箱", "Released pool mailbox"],
  "archive.gc": ["整理邮件归档", "Cleaned mail archive"],
  "account.create": ["添加主号", "Added Apple account"],
  "account.update": ["更新主号配置", "Updated account settings"],
  "account.delete": ["删除主号", "Deleted Apple account"],
  "account.sync": ["同步主号邮件", "Synced account mail"],
  "alias.create": ["新建隐私邮箱", "Created Hide My Email alias"],
  "alias.update": ["更新隐私邮箱", "Updated Hide My Email alias"],
  "alias.delete": ["删除隐私邮箱", "Deleted Hide My Email alias"],
  "batch.create": ["创建批量任务", "Started batch task"],
  "batch.cancel": ["取消批量任务", "Cancelled batch task"],
};

export const COCKPIT_CODE_LABELS = Object.freeze({
  ...auditActionLabels,
  ...Object.fromEntries(Object.entries(CODE_BILINGUAL).map(([k, [zh]]) => [k, zh])),
});

const TOKEN_WORD_MAP = Object.freeze({
  apple: "Apple", icloud: "iCloud", imap: "IMAP", aps: "APS", hme: "隐藏邮箱", gsa: "原生认证", srp: "SRP",
  web: "网页", webmail: "网页收件", store: "App Store", account: "主号", accounts: "主号", capability: "协议通道",
  capabilities: "协议通道", session: "会话", sessions: "会话", token: "令牌", tokens: "令牌", auth: "认证",
  login: "登录", logout: "退出", verify: "验证", verification: "验证", challenge: "二次验证", challenges: "二次验证",
  device: "设备", devices: "设备", native: "原生", family: "家庭共享", member: "成员", alias: "隐私邮箱",
  aliases: "隐私邮箱", pool: "邮箱池", lease: "租约", leases: "租约", project: "项目", share: "共享",
  unshare: "解除共享", client: "客户端", mail: "邮件", inbox: "收件箱", receiver: "收件通道", transport: "收件通道",
  sync: "同步", auto: "自动", automatic: "自动", manual: "手动", create: "创建", created: "已创建", creation: "创建",
  delete: "删除", deletion: "删除", update: "更新", updated: "已更新", refresh: "刷新", refreshing: "刷新中",
  renew: "续期", renewal: "续期", rotate: "轮换", rotation: "轮换", retire: "退役", key: "密钥", keys: "密钥",
  keyring: "密钥环", credentials: "凭据", credential: "凭据", password: "密码", proxy: "代理", egress: "出口",
  circuit: "熔断", open: "已触发", rate: "请求", limit: "限流", limited: "限流", throttle: "限流", throttled: "限流",
  risk: "风控", control: "限制", backoff: "退避", cooldown: "冷却", quarantine: "隔离", quarantined: "隔离中",
  probe: "探测", probing: "探测中", health: "健康", check: "检查", action: "介入", required: "需处理", needs: "需",
  paused: "已暂停", pause: "暂停", resume: "恢复", stop: "停止", start: "启动", begin: "发起", cancel: "取消",
  cancelled: "已取消", failed: "失败", fail: "失败", failure: "失败", error: "异常", err: "异常", timeout: "超时",
  expired: "已过期", stale: "滞后", invalid: "已失效", revoked: "已失效", broken: "异常", degraded: "降级",
  unavailable: "不可用", blocked: "受阻", denied: "被拒绝", forbidden: "权限受限", unauthorized: "未授权",
  pending: "待处理", ready: "就绪", ok: "正常", status: "状态", settings: "设置", config: "配置", read: "读取",
  ack: "确认", list: "列表", query: "查询", archive: "归档", gc: "清理", batch: "批量任务", job: "任务", jobs: "任务",
  runtime: "运行时", handover: "接管", operator: "操作员", goal: "目标状态", reconcile: "核对", webhook: "回调",
  onboard: "注册", respond: "响应", reveal: "查看", changed: "已变更", retry: "重试", dead: "死信", letter: "队列",
  keepalive: "自动保活", storage: "存储", source: "来源",
});

const META_RESOURCE_LABELS = {
  account: ["主号", "Account"], accounts: ["主号", "Account"], acc: ["主号", "Account"], acct: ["主号", "Account"], alias: ["隐私邮箱", "Alias"], aliases: ["隐私邮箱", "Alias"],
  pool: ["邮箱池", "Pool"], archive: ["邮件归档", "Archive"], operator: ["操作员", "Operator"], operators: ["操作员", "Operator"],
  device: ["受信设备", "Device"], devices: ["受信设备", "Device"], family: ["家庭共享", "Family"], batch: ["批量任务", "Batch"],
  keyring: ["密钥环", "Keyring"], challenge: ["验证挑战", "Verification"], session: ["登录会话", "Session"], system: ["系统", "System"],
};

const META_RESULT_LABELS = {
  success: ["成功", "Succeeded"], ok: ["正常", "OK"], passed: ["通过", "Passed"], failed: ["失败", "Failed"],
  failure: ["失败", "Failed"], denied: ["已拒绝", "Denied"], error: ["异常", "Error"], err: ["异常", "Error"],
  warn: ["预警", "Warning"], warning: ["预警", "Warning"], cancelled: ["已取消", "Cancelled"],
  pending: ["待处理", "Pending"], consumed: ["已核销", "Consumed"], verified: ["已验证", "Verified"],
};

const ERROR_TONE_HINT_RE = /(error|err|fail|failed|paused|invalid|revoked|broken|blocked|unavailable|circuit|denied|forbidden|unauthorized)/i;
const MACHINE_CODE_EXACT_RE = /^[A-Za-z][A-Za-z0-9]*(?:[_.-][A-Za-z0-9]+)+$/;
const INLINE_UNDERSCORE_CODE_RE = /\b[A-Za-z][A-Za-z0-9]*(?:_[A-Za-z0-9]+)+\b/g;
const INLINE_DOT_ACTION_RE = /\b(?:operator|batch|pool|archive|account|alias|family)\.[a-z][a-z0-9_-]*\b/gi;
const GENERIC_AUDIT_TITLE_RE = /^(?:管理员操作已记录|Admin action recorded)[。.!！]?$/i;
const EXPLICIT_ALERT_TEXT_RE = /(异常|失败|错误|降级|熔断|限流|受阻|超时|滞后|失效|拒绝|未通过|需介入|需重验|风控|隔离|告警|预警|rate[_\s-]?limit|throttl|circuit|denied|forbidden|unauthorized|failed|timeout)/i;

function synthesizeLabelFromTokens(normalizedKey) {
  const parts = normalizedKey.split(/[_.-]+/).filter(Boolean);
  if (parts.length === 0) return "";
  if (isEnglishLocale()) {
    return parts.map((p) => (["imap", "aps", "srp", "gc"].includes(p) ? p.toUpperCase() : p === "icloud" ? "iCloud" : p.charAt(0).toUpperCase() + p.slice(1))).join(" ");
  }
  const translated = [];
  for (const part of parts) {
    const mapped = TOKEN_WORD_MAP[part];
    if (mapped && translated[translated.length - 1] !== mapped) translated.push(mapped);
  }
  return translated.length > 0 ? translated.join("") : ERROR_TONE_HINT_RE.test(normalizedKey) ? "协议状态异常" : "系统状态变更";
}

function lookupCodeBilingual(key) {
  const pair = CODE_BILINGUAL[key];
  if (pair) return tt(pair[0], pair[1]);
  if (!isEnglishLocale() && COCKPIT_CODE_LABELS[key]) return COCKPIT_CODE_LABELS[key];
  if (REASON_CATALOG[key]) return tt(REASON_CATALOG[key][0], REASON_CATALOG[key][1]);
  return "";
}

export function humanizeMachineCode(rawCode, fallback = "") {
  const trimmed = String(rawCode ?? "").trim();
  if (!trimmed) return fallback;
  if (!isEnglishLocale() && /[\u4e00-\u9fff]/.test(trimmed) && !INLINE_UNDERSCORE_CODE_RE.test(trimmed)) {
    INLINE_UNDERSCORE_CODE_RE.lastIndex = 0;
    return trimmed;
  }
  INLINE_UNDERSCORE_CODE_RE.lastIndex = 0;

  const direct = lookupCodeBilingual(trimmed) || lookupCodeBilingual(trimmed.toLowerCase());
  if (direct) return direct;

  const normalizedUnderscore = trimmed.toLowerCase().replace(/[.-]+/g, "_");
  const normHit = lookupCodeBilingual(normalizedUnderscore);
  if (normHit) return normHit;

  if (MACHINE_CODE_EXACT_RE.test(trimmed) && !/\.(?:com|net|org|io|go|js|vue)$/i.test(trimmed)) {
    return synthesizeLabelFromTokens(normalizedUnderscore);
  }
  return fallback || trimmed;
}

export function resolveCockpitReasonMeta(reason) {
  const raw = String(reason ?? "").trim();
  if (!raw) return { label: tt("状态异常", "Status alert"), tone: "lg-badge--warn" };
  const lower = raw.toLowerCase();
  const normalized = lower.replace(/[.-]+/g, "_");
  if (COCKPIT_REASON_META[lower]) return { label: COCKPIT_REASON_META[lower].label, tone: COCKPIT_REASON_META[lower].tone };
  if (COCKPIT_REASON_META[normalized]) return { label: COCKPIT_REASON_META[normalized].label, tone: COCKPIT_REASON_META[normalized].tone };
  const label = humanizeMachineCode(raw, tt("状态异常", "Status alert"));
  const tone = ERROR_TONE_HINT_RE.test(normalized) ? "lg-badge--err" : "lg-badge--warn";
  return { label, tone };
}

export function humanizeCockpitText(rawText, fallback = "") {
  const text = String(rawText ?? "").trim();
  if (!text) return fallback;
  if (MACHINE_CODE_EXACT_RE.test(text) && !/\.(?:com|net|org|io|go|js|vue)$/i.test(text)) {
    return humanizeMachineCode(text, fallback || tt("系统状态提示", "System status"));
  }
  let out = text
    .replace(/\bacc#(\d+)\b/gi, (_, id) => tt(`主号 #${id}`, `Account #${id}`))
    .replace(/\blatency=(\d+(?:\.\d+)?ms)\b/gi, (_, ms) => tt(`耗时 ${ms}`, `${ms}`))
    .replace(INLINE_DOT_ACTION_RE, (token) => humanizeMachineCode(token, token))
    .replace(INLINE_UNDERSCORE_CODE_RE, (token) => humanizeMachineCode(token, tt("状态提示", "Status")));
  if (isEnglishLocale() && /[\u4e00-\u9fff]/.test(out)) {
    out = out
      .replace(/账号\s*#(\d+)/g, "Account #$1")
      .replace(/主号\s*#(\d+)/g, "Account #$1")
      .replace(/^管理员操作已记录[。.!！]?$/, "Admin action recorded")
      .replace(/^系统实时事件$/, "System event")
      .replace(/^同步引擎$/, "Mail Sync")
      .replace(/^自动创建$/, "Auto Create")
      .replace(/^隐私邮箱$/, "Hide My Email")
      .replace(/^APS 推送$/, "APS Push")
      .replace(/^设备续期$|^受信设备$/, "Trusted Device")
      .replace(/^池化取件$|^邮箱池$/, "Email Pool")
      .replace(/^认证待办$/, "Verification")
      .replace(/^操作审计$|^审计$/, "Audit")
      .replace(/^审计告警$/, "Audit Alert")
      .replace(/^错误$/, "Error")
      .replace(/^预警$/, "Alert")
      .replace(/^实时事件$|^运行时$/, "Event");
  }
  return out;
}

export function humanizeCockpitEventMeta(rawMeta) {
  const text = String(rawMeta ?? "").trim();
  if (!text) return "";
  const segments = text
    .split(/\s*·\s*/)
    .map((seg) => {
      const part = seg.trim();
      if (!part) return "";
      const lower = part.toLowerCase();
      if (META_RESULT_LABELS[lower]) return tt(META_RESULT_LABELS[lower][0], META_RESULT_LABELS[lower][1]);
      if (META_RESOURCE_LABELS[lower]) return tt(META_RESOURCE_LABELS[lower][0], META_RESOURCE_LABELS[lower][1]);
      const resMatch = /^([a-z_]+)\s*[:#]\s*(\d+)$/i.exec(part) || /^([a-z_]+)\s+#(\d+)$/i.exec(part);
      if (resMatch) {
        const resKey = resMatch[1].toLowerCase();
        const pair = META_RESOURCE_LABELS[resKey];
        const resLabel = pair ? tt(pair[0], pair[1]) : humanizeMachineCode(resKey, tt("资源", "Resource"));
        return `${resLabel} #${resMatch[2]}`;
      }
      return humanizeCockpitText(part);
    })
    .filter(Boolean);
  return segments.join(" · ");
}

export function dedupeCockpitEvents(events = []) {
  const seenIds = new Set(), seenSeqs = new Set(), seenUids = new Set();
  const seenServerFp = new Set(), seenFallbackFp = new Set();
  const result = [];
  for (const item of Array.isArray(events) ? events : []) {
    if (!item || typeof item !== "object") continue;
    const kind = String(item.kind || "").trim().toLowerCase();
    const rawId = String(item.id ?? item.event_id ?? item.eventId ?? "").trim();
    const idKey = rawId ? `${kind || "ev"}:${rawId}` : "";
    const seq = toNonNegInt(item.seq);
    const uid = String(item.uid || "").trim();
    if ((idKey && seenIds.has(idKey)) || (seq > 0 && seenSeqs.has(seq)) || (uid && seenUids.has(uid))) continue;

    const hasServerIdentity = Boolean(idKey || seq > 0);
    const hasAnyIdentity = Boolean(hasServerIdentity || uid);
    const acct = toNonNegInt(item.account_id ?? item.accountId);
    const timeKey = String(item.occurred_at || item.timestamp || item.sortTime || "");
    const titleKey = String(item.title || item.message || "").trim();
    const metaKey = String(item.meta || "").trim();
    const fp = timeKey ? `${kind}|${acct}|${timeKey}|${titleKey}|${metaKey}` : "";

    if (!hasAnyIdentity && fp && (seenServerFp.has(fp) || seenFallbackFp.has(fp))) continue;
    if (!hasServerIdentity && fp && seenServerFp.has(fp)) continue;

    if (idKey) seenIds.add(idKey);
    if (seq > 0) seenSeqs.add(seq);
    if (uid) seenUids.add(uid);
    if (fp) {
      if (hasServerIdentity) seenServerFp.add(fp);
      else if (!hasAnyIdentity) seenFallbackFp.add(fp);
    }
    result.push(item);
  }
  return result;
}

const AUDIT_FAILURE_TEXT_RE = /(失败|拒绝|驳回|被拒绝|已拒绝|未通过|未授权|权限受限|权限不足|超时|熔断|限流|受阻|不可用|\bfailed\b|\bfailure\b|\bdenied\b|\bunauthorized\b|\bforbidden\b|\brate[_\s-]?limited\b|\btimeout\b)/i;
const EXPLICIT_SUCCESS_META_RE = /(?:^|\s|·)(?:success|ok|passed|verified|consumed|成功|正常|通过|已验证|已核销)(?:$|\s|·)/i;

function isAuditOriginEvent(item) {
  const kind = String(item?.kind || "").trim().toLowerCase();
  const badge = String(item?.badge || "").trim().toLowerCase();
  const routeTab = String(item?.to?.query?.tab ?? item?.route?.query?.tab ?? "").trim().toLowerCase();
  return kind === "audit" || ["审计", "操作审计", "audit", "操作记录"].includes(badge) || routeTab === "audit";
}

export function classifyCockpitEventTab(item) {
  if (!item || typeof item !== "object") return "runtime";
  const kind = String(item.kind || "").trim().toLowerCase();
  const outcome = eventOutcome(item);
  const title = String(item.summary || item.title || item.message || "").trim();
  const meta = String(item.meta || "").trim();
  const severity = String(item.rawSeverity || item.severity || "").trim().toLowerCase();
  const audit = isAuditOriginEvent(item);
  const challenge = isVerificationActivity(item);
  const routine = audit || challenge ? "audit" : "runtime";

  if (outcome === "failure") return "alert";
  if (outcome === "success") return routine;
  if (challenge && !audit) return verificationFailed(item) ? "alert" : "audit";
  if (audit) {
    if (EXPLICIT_SUCCESS_META_RE.test(meta)) return "audit";
    if (item.errorCode || item.error_code || AUDIT_FAILURE_TEXT_RE.test(`${title} ${meta}`)) return "alert";
    // Some legacy clients mark every generic audit receipt as an error.
    if (hasErrorLevel(item) && title && !GENERIC_AUDIT_TITLE_RE.test(title)) return "alert";
    return "audit";
  }
  if (kind === "alert" || hasErrorLevel(item) || ["warn", "warning", "degraded", "action_required"].includes(severity)) return "alert";
  if (EXPLICIT_SUCCESS_META_RE.test(meta)) return "runtime";
  return EXPLICIT_ALERT_TEXT_RE.test(`${title} ${meta} ${item.reason || ""} ${item.errorCode || ""}`) ? "alert" : "runtime";
}

const GENERIC_EVENT_TITLE_RE = /^(?:系统实时事件|其他请求|管理员操作已记录|System event|Admin action recorded)[。.!！]?$/i;

function formatConcreteEventTarget(item) {
  const rawTarget = String(item?.target || "").trim();
  if (rawTarget) {
    const colonMatch = /^([a-z_]+)[:#](\d+)$/i.exec(rawTarget);
    if (colonMatch) {
      const pair = META_RESOURCE_LABELS[colonMatch[1].toLowerCase()];
      const label = pair ? tt(pair[0], pair[1]) : humanizeMachineCode(colonMatch[1]);
      return `${label} #${colonMatch[2]}`;
    }
    if (!MACHINE_CODE_EXACT_RE.test(rawTarget)) return humanizeCockpitText(rawTarget);
  }
  const resType = String(item?.resource_type || item?.resourceType || "").trim().toLowerCase();
  const resId = String(item?.resource_id ?? item?.resourceId ?? "").trim();
  if (resType && resId) {
    const pair = META_RESOURCE_LABELS[resType];
    return `${pair ? tt(pair[0], pair[1]) : humanizeMachineCode(resType)} #${resId}`;
  }
  const acct = toNonNegInt(item?.account_id ?? item?.accountId);
  return acct > 0 ? tt(`账号 #${acct}`, `Account #${acct}`) : "";
}

function synthesizeConcreteSummary(item) {
  const actionToken = String(item?.operation || item?.action || "").trim();
  const actor = String(item?.actor || item?.username || item?.operator || "").trim();
  const targetText = formatConcreteEventTarget(item);
  if (!actionToken && !actor) return "";
  const actionText = actionToken ? humanizeMachineCode(actionToken, actionToken) : tt("执行了管理操作", "performed admin action");
  const parts = [];
  if (actor) parts.push(actor);
  parts.push(actionText);
  if (targetText && !actionText.includes(targetText)) {
    parts.push(isEnglishLocale() ? `(${targetText})` : `· ${targetText}`);
  }
  return parts.join(" ");
}

export function formatCockpitRiverEvent(item) {
  if (!item || typeof item !== "object") return null;
  const category = classifyCockpitEventTab(item);
  const en = isEnglishLocale();
  const localizedServerSummary = en
    ? String(item.summary_en || item.title_en || "").trim()
    : String(item.summary || item.summary_zh || "").trim();
  const rawTitle = String(localizedServerSummary || item.summary || item.title || item.message || "").trim();
  const isGenericOrMissing = !rawTitle || GENERIC_EVENT_TITLE_RE.test(rawTitle) || (en && /[\u4e00-\u9fff]/.test(rawTitle) && Boolean(item.action || item.operation));

  let preferredTitle = rawTitle;
  if (isGenericOrMissing) {
    preferredTitle = synthesizeConcreteSummary(item) || String(item.operation || item.action || rawTitle || tt("系统实时事件", "System event"));
  } else if (isAuditOriginEvent(item) && item.actor && !rawTitle.includes(item.actor) && MACHINE_CODE_EXACT_RE.test(rawTitle)) {
    preferredTitle = synthesizeConcreteSummary(item) || rawTitle;
  }

  const title = humanizeCockpitText(preferredTitle, tt("系统实时事件", "System event"));
  const localizedBadgeSource = isVerificationActivity(item)
    ? (category === "alert" ? tt("认证异常", "Verification failed") : tt("账号认证", "Verification"))
    : en && item.badge_en ? item.badge_en : item.badge || "";
  const rawBadge =
    isAuditOriginEvent(item) && category === "alert" && ["审计", "操作审计", "Audit"].includes(String(localizedBadgeSource).trim())
      ? tt("审计告警", "Audit Alert")
      : localizedBadgeSource;
  const badge = humanizeCockpitText(
    rawBadge,
    category === "alert" ? tt("预警", "Alert") : category === "audit" ? tt("操作审计", "Audit") : tt("实时事件", "Event"),
  );
  const rawMetaSource = en && item.meta_en ? item.meta_en : item.meta;
  const meta = humanizeCockpitEventMeta(rawMetaSource);
  const displaySeverity = category === "audit" ? "info" : category === "alert"
    ? (hasErrorLevel(item) || eventOutcome(item) === "failure" ? "err" : "warn")
    : item.severity;

  return { ...item, category, displayBadge: badge, displayTitle: title, displayMeta: meta, displaySeverity };
}

export function partitionCockpitEvents(events = []) {
  const deduped = dedupeCockpitEvents(events);
  const all = [], alerts = [], audits = [];
  for (const raw of deduped) {
    const formatted = formatCockpitRiverEvent(raw);
    if (!formatted) continue;
    all.push(formatted);
    if (formatted.category === "alert") alerts.push(formatted);
    else if (formatted.category === "audit") audits.push(formatted);
  }
  return { all, alerts, audits };
}

// The activity list is capped independently of the 15-minute counters.
export function calibrateThroughputWithAlerts(rawThroughput) {
  if (!rawThroughput) return null;
  return typeof rawThroughput.peakPerMinute === "number" && Array.isArray(rawThroughput.buckets)
    ? rawThroughput
    : summarizeThroughput(rawThroughput);
}

export function summarizeCapabilityMatrixHealth({
  metrics = null, tiles = null, selfCheck = null, selfCheckState = "loading", attentionCount = 0,
} = {}) {
  const resolvedTiles = Array.isArray(tiles) ? tiles : buildCapabilityHeatmap(metrics || {}, selfCheck);
  const isStandbyTile = (t) => (typeof t?.standby === "boolean" ? t.standby : WEB_STANDBY_CAPABILITY_KEYS.has(t?.key));
  const coreBrokenTiles = resolvedTiles.filter((t) => !isStandbyTile(t) && toNonNegInt(t?.broken) > 0);
  const coreRecoveringTiles = resolvedTiles.filter((t) => !isStandbyTile(t) && toNonNegInt(t?.recovering) > 0);
  const isTileStandbyDegraded = (t) =>
    (isStandbyTile(t) && (Boolean(t?.standbyDegraded) || toNonNegInt(t?.standbyUnready) > 0)) || Boolean(t?.companionStandbyDegraded);
  const standbyDegradedTiles = resolvedTiles.filter(isTileStandbyDegraded);
  const isDormantStandbyTile = (t) =>
    isStandbyTile(t) && !t?.onDemandOptional && !isTileStandbyDegraded(t) &&
    (toNonNegInt(t?.standbyPending) > 0 || toNonNegInt(t?.standbyDormant) > 0 || toNonNegInt(t?.recovering) > 0 || String(t?.primaryStatus || "").toLowerCase() === "standby");
  const standbyDormantTiles = resolvedTiles.filter(isDormantStandbyTile);
  const standbyReadyTiles = resolvedTiles.filter((t) =>
    isStandbyTile(t) && !t?.onDemandOptional && !isTileStandbyDegraded(t) && !isDormantStandbyTile(t) &&
    (toNonNegInt(t?.ready) > 0 || ["standby_ready", "healthy", "ok", "pass"].includes(String(t?.primaryStatus || "").toLowerCase())),
  );
  const activeCoreTiles = resolvedTiles.filter((t) =>
    (t?.onDemandOptional && !isTileStandbyDegraded(t) && toNonNegInt(t?.broken) === 0) ||
    (!isStandbyTile(t) && !isTileStandbyDegraded(t) && toNonNegInt(t?.broken) === 0 && toNonNegInt(t?.recovering) === 0 &&
    (toNonNegInt(t?.ready) > 0 || ["healthy", "ok", "pass"].includes(String(t?.primaryStatus || "").toLowerCase()))),
  );
  const brokenChannelCount = coreBrokenTiles.length;
  const brokenTotal = coreBrokenTiles.reduce((sum, t) => sum + toNonNegInt(t?.broken), 0);
  const recoveringChannelCount = coreRecoveringTiles.length;
  const recoveringTotal = coreRecoveringTiles.reduce((sum, t) => sum + toNonNegInt(t?.recovering), 0);
  const maxTileBroken = coreBrokenTiles.reduce((max, t) => Math.max(max, toNonNegInt(t?.broken)), 0);
  const standbyDegradedChannelCount = standbyDegradedTiles.length;
  const standbyDegradedTotal = standbyDegradedTiles.reduce((sum, t) => sum + Math.max(1, toNonNegInt(t?.standbyUnready)), 0);
  const standbyDormantChannelCount = standbyDormantTiles.length;
  const standbyReadyChannelCount = standbyReadyTiles.length;
  const standbyChannelCount = standbyDormantChannelCount + standbyReadyChannelCount;
  const activeCoreChannelCount = activeCoreTiles.length;
  const allChannelsActive = resolvedTiles.length > 0 && activeCoreChannelCount === resolvedTiles.length;
  const nonActiveChannelCount = Math.max(0, resolvedTiles.length - activeCoreChannelCount);
  const standbyPendingTotal = standbyDormantTiles.reduce(
    (sum, t) => sum + toNonNegInt(t?.standbyPending ?? t?.standbyDormant) + toNonNegInt(t?.recovering), 0,
  );

  const apsErrorCount = toNonNegInt(metrics?.aps?.error);
  const apsExpiringSoon = toNonNegInt(metrics?.aps?.expiring_soon);
  const openCircuits = toNonNegInt(metrics?.egress_open_circuits);
  const rawSidecars = metrics?.sidecar_nodes;
  const sidecarList = Array.isArray(rawSidecars) ? rawSidecars : rawSidecars && typeof rawSidecars === "object" ? Object.values(rawSidecars) : [];
  const unhealthyNodes = sidecarList.filter((n) => n && !n.healthy).length;
  const safeAttention = toNonNegInt(attentionCount);

  const base = resolveSelfCheckDisplay({ selfCheck, selfCheckState });
  const stats = {
    brokenChannelCount, brokenTotal, recoveringChannelCount, recoveringTotal, maxTileBroken,
    standbyDegradedChannelCount, standbyDegradedTotal, standbyDormantChannelCount, standbyReadyChannelCount,
    standbyChannelCount, standbyPendingTotal, activeCoreChannelCount, allChannelsActive,
    standbyOnly: false, apsErrorCount, openCircuits, unhealthyNodes,
  };

  if (brokenChannelCount > 0) {
    const amb = coreBrokenTiles.some((t) => Boolean(t?.roleCountsAmbiguous) || t?.brokenCountKnown === false);
    const label = amb
      ? standbyDegradedChannelCount > 0
        ? tt(`${brokenChannelCount} 项核心连接待处理 · ${standbyDegradedChannelCount} 项备用待检查`, `${brokenChannelCount} core issues · ${standbyDegradedChannelCount} standby needs check`)
        : tt(`${brokenChannelCount} 项核心连接待处理`, `${brokenChannelCount} core issues`)
      : tt(`${brokenChannelCount} 项核心连接待处理 · ${brokenTotal} 异常`, `${brokenChannelCount} core issues · ${brokenTotal} errors`);
    return { ok: false, tone: "lg-badge--err", label, ...stats };
  }
  if (!base.ok && base.tone === "lg-badge--err") return { ...base, ok: false, ...stats };
  if (openCircuits > 0 || unhealthyNodes > 0 || apsErrorCount > 0) {
    const parts = [];
    if (openCircuits > 0) parts.push(tt(`${openCircuits} 线路暂停`, `${openCircuits} routes paused`));
    if (unhealthyNodes > 0) parts.push(tt(`${unhealthyNodes} 助手节点异常`, `${unhealthyNodes} helper nodes down`));
    if (apsErrorCount > 0) parts.push(tt(`推送异常 ${apsErrorCount}`, `Push errors ${apsErrorCount}`));
    return { ok: false, tone: "lg-badge--err", label: parts.join(" · "), ...stats };
  }
  if (recoveringChannelCount > 0) {
    const amb = coreRecoveringTiles.some((t) => Boolean(t?.roleCountsAmbiguous) || t?.recoveringCountKnown === false);
    const label = amb
      ? standbyDegradedChannelCount > 0
        ? tt(`${recoveringChannelCount} 项连接恢复中 · ${standbyDegradedChannelCount} 项备用待检查`, `${recoveringChannelCount} recovering · ${standbyDegradedChannelCount} standby needs check`)
        : tt(`${recoveringChannelCount} 项连接恢复中`, `${recoveringChannelCount} recovering`)
      : tt(`${recoveringChannelCount} 项连接恢复中（${recoveringTotal}）`, `${recoveringChannelCount} recovering (${recoveringTotal})`);
    return { ok: false, tone: "lg-badge--warn", label, ...stats };
  }
  if (safeAttention > 0) {
    const parts = [tt(`${safeAttention} 个账号待处理`, `${safeAttention} accounts need action`)];
    if (standbyDegradedChannelCount > 0) parts.push(tt(`${standbyDegradedChannelCount} 项备用待检查`, `${standbyDegradedChannelCount} standby needs check`));
    if (standbyDormantChannelCount > 0) parts.push(tt(`${standbyDormantChannelCount} 项按需待命`, `${standbyDormantChannelCount} on-demand`));
    else if (standbyReadyChannelCount > 0) parts.push(tt(`${standbyReadyChannelCount} 项备用正常`, `${standbyReadyChannelCount} standby ready`));
    return { ok: false, tone: "lg-badge--warn", label: parts.join(" · "), ...stats };
  }
  if (apsExpiringSoon > 0) return { ok: false, tone: "lg-badge--warn", label: tt(`推送证书即将到期 ${apsExpiringSoon}`, `${apsExpiringSoon} push certs expiring`), ...stats };
  if (standbyDegradedChannelCount > 0) {
    const parts = [tt("运行正常", "Core healthy"), tt(`${standbyDegradedChannelCount} 项备用待检查`, `${standbyDegradedChannelCount} standby needs check`)];
    if (standbyDormantChannelCount > 0) parts.push(tt(`${standbyDormantChannelCount} 项按需待命`, `${standbyDormantChannelCount} on-demand`));
    else if (standbyReadyChannelCount > 0) parts.push(tt(`${standbyReadyChannelCount} 项备用正常`, `${standbyReadyChannelCount} standby ready`));
    return { ok: false, tone: "lg-badge--warn", label: parts.join(" · "), ...stats };
  }
  if (base.ok && (standbyChannelCount > 0 || !allChannelsActive)) {
    const idleCount = standbyChannelCount > 0 ? standbyChannelCount : nonActiveChannelCount;
    const label = standbyDormantChannelCount > 0 && standbyReadyChannelCount === 0
      ? tt(`运行正常 · ${standbyChannelCount} 项按需待命`, `Healthy · ${standbyChannelCount} on-demand`)
      : standbyReadyChannelCount > 0 && standbyDormantChannelCount === 0
        ? tt(`运行正常 · ${standbyChannelCount} 项备用正常`, `Healthy · ${standbyChannelCount} standby ready`)
        : tt(`运行正常 · ${idleCount} 项按需待命`, `Healthy · ${idleCount} on-demand`);
    return { ok: true, tone: "lg-badge--info", label, ...stats, standbyOnly: true };
  }
  return { ...base, ...stats };
}

export function resolveConsistentCockpitCounts(params = {}) {
  const baseCounts = resolveCockpitCounts(params);
  const safeAttention = toNonNegInt(params.attentionCount);
  const tiles = params.metricsOk && params.metrics?.capabilities && typeof params.metrics.capabilities === "object"
    ? buildCapabilityHeatmap(params.metrics, params.selfCheck) : [];
  const isStandbyTile = (t) => (typeof t?.standby === "boolean" ? t.standby : WEB_STANDBY_CAPABILITY_KEYS.has(t?.key));
  const coreBrokenTiles = tiles.filter((t) => !isStandbyTile(t) && toNonNegInt(t?.broken) > 0);
  const maxTileBroken = coreBrokenTiles.reduce((max, t) => Math.max(max, toNonNegInt(t?.broken)), 0);
  const effectiveAttention = safeAttention > 0 ? safeAttention : coreBrokenTiles.length;
  const totalCount = effectiveAttention + baseCounts.challengesCount + baseCounts.unattributedCount;
  const suffix = baseCounts.anyCapped ? "+" : "";
  return {
    ...baseCounts,
    capabilityBrokenCount: coreBrokenTiles.reduce((sum, t) => sum + toNonNegInt(t?.broken), 0),
    coreBrokenChannelCount: coreBrokenTiles.length, maxTileBroken, effectiveAttention, totalCount,
    totalBadgeText: tt(`${totalCount}${suffix} 项待处理`, `${totalCount}${suffix} items need action`),
  };
}

export function resolveConsistentCockpitPosture({
  attentionCount = 0, counts = {}, matrixHealth = null, selfCheck = null, selfCheckState = "loading",
} = {}) {
  const safeAttention = toNonNegInt(attentionCount), capBroken = toNonNegInt(counts?.capabilityBrokenCount), totalCount = toNonNegInt(counts?.totalCount);
  const basePosture = resolveOverallPosture({ attentionCount, counts, selfCheck, selfCheckState });
  if (safeAttention > 0 || capBroken > 0 || totalCount > 0) return basePosture;
  if (matrixHealth && !matrixHealth.ok && matrixHealth.tone === "lg-badge--err") {
    return { ok: false, tone: "lg-badge--err", text: tt(`自检异常（${matrixHealth.label}）`, `Alert (${matrixHealth.label})`) };
  }

  const rawSelfStatus = String(selfCheck?.overall_status || "").trim().toLowerCase();
  const selfPosture = String(selfCheck?.posture_level || "").trim().toLowerCase();
  const slaWarn = Boolean(selfCheck?.sla_warning) || String(selfCheck?.sla_24h?.status || "").trim().toLowerCase() === "warning";
  const businessOrDisabledStandby = isBusinessOrDisabledStandbySelfCheck(selfCheck);
  const effectiveSelfStatus =
    rawSelfStatus === "standby_warning" && businessOrDisabledStandby ? "healthy" : rawSelfStatus;
  const selfCoreHealthy =
    !["loading", "unavailable", "stale"].includes(selfCheckState) && ["healthy", "ok", "pass"].includes(effectiveSelfStatus) &&
    !slaWarn && (!selfPosture || ["healthy", "ok", "pass", "standby_warning"].includes(selfPosture));
  const hasCoreMatrixFault = Boolean(matrixHealth) && (
    toNonNegInt(matrixHealth.brokenChannelCount) > 0 || toNonNegInt(matrixHealth.recoveringChannelCount) > 0 ||
    toNonNegInt(matrixHealth.openCircuits) > 0 || toNonNegInt(matrixHealth.unhealthyNodes) > 0 ||
    toNonNegInt(matrixHealth.apsErrorCount) > 0 || (!matrixHealth.ok && toNonNegInt(matrixHealth.standbyDegradedChannelCount) === 0)
  );
  const matrixClearedStandby =
    Boolean(matrixHealth) && toNonNegInt(matrixHealth.standbyDegradedChannelCount) === 0 && !hasCoreMatrixFault;
  const hasStandbyDegraded =
    toNonNegInt(matrixHealth?.standbyDegradedChannelCount) > 0 ||
    (!matrixClearedStandby &&
      !businessOrDisabledStandby &&
      (selfPosture === "standby_warning" || toNonNegInt(selfCheck?.standby_degraded_count) > 0));

  if (!hasCoreMatrixFault && selfCoreHealthy && !counts?.anyUnknown && hasStandbyDegraded) {
    return { ok: false, tone: "lg-badge--warn", text: tt("运行正常 · 备用连接待检查", "Healthy · Standby Needs Check") };
  }
  if (!basePosture.ok) return basePosture;
  if (matrixHealth && !matrixHealth.ok) {
    return {
      ok: false,
      tone: matrixHealth.tone === "lg-badge--info" ? "lg-badge--info" : "lg-badge--warn",
      text: tt(`检查提示：${matrixHealth.label}`, matrixHealth.label),
    };
  }
  if (matrixHealth && (toNonNegInt(matrixHealth.standbyChannelCount) > 0 || Boolean(matrixHealth.standbyOnly) || matrixHealth.allChannelsActive === false)) {
    return { ok: true, tone: "lg-badge--info", text: tt("运行正常 · 按需待命", "Healthy · On Demand") };
  }
  return basePosture;
}
