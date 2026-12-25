import { tt } from "../i18n/index.js";
import {
  CAPABILITY_META,
  capabilityStatusLabel,
  normalizeCapabilityKey,
  resolveCapabilityTileRoute,
} from "./capabilityNavigation.js";
import { humanizeCockpitText, humanizeMachineCode } from "./cockpitAlertSemantics.js";
import { extractStandbyDegradedContext, humanizeStandbyReasonCode, isOnDemandBusinessCapability } from "./serviceDrilldownStandby.js";
import {
  fetchRestrictedRetryDetails,
  formatRestrictedRetrySummary,
  parseTimestampMs,
  resolveRestrictedRetryContext,
} from "./serviceDrilldownRestricted.js";

export { fetchRestrictedRetryDetails, formatRestrictedRetrySummary, parseTimestampMs, resolveRestrictedRetryContext };

export const STANDBY_FRESHNESS_HOURS = 72;
export const STANDBY_FRESHNESS_MS = STANDBY_FRESHNESS_HOURS * 3600 * 1000;

const LOCKED_ERROR_PATTERNS = [
  {
    code: "-20283",
    re: /-20283\b|apple_signin_restricted|sign[\s_-]*in[\s_-]*restricted|cannot\s+sign\s+in\s+at\s+this\s+time/i,
    kind: "signin_restricted",
    requiresManualAction: false,
    labelZh: "Apple 暂时限制登录 (-20283)",
    labelEn: "Apple Sign-In Paused (-20283)",
    summaryZh: "Apple 暂时限制登录（-20283），不是锁号。至少等 2 小时再试（开了自动登录会自动重试）。",
    summaryEn: "Apple paused sign-in (-20283). Not a lock; wait at least 2h (auto-retries if enabled).",
    stepsZh: [
      "不用去苹果官网解锁或改密码，至少等 2 小时再试（连续失败会延长等待）。",
      "可检查代理网络和虚拟设备是否正常；没开自动登录请稍后手动重试。",
    ],
    stepsEn: [
      "No unlock or password reset needed. Wait at least 2h (longer after repeated failures).",
      "Check the proxy and virtual device. Retry manually later if auto-login is off.",
    ],
  },
  {
    code: "-20209",
    re: /-20209\b|account_disabled_by_apple/i,
    kind: "locked_manual",
    labelZh: "Apple ID 已停用 (-20209)",
    labelEn: "Apple ID Disabled (-20209)",
    summaryZh: "Apple 已停用此账号（-20209），无法自动恢复。",
    summaryEn: "Apple disabled this account (-20209). Cannot auto-recover.",
    stepsZh: ["去 Apple 官网或 iforgot.apple.com 申诉恢复。", "恢复前先停用此账号，避免反复重试。"],
    stepsEn: ["Appeal via Apple Support or iforgot.apple.com.", "Disable this account until restored."],
  },
  {
    code: "-20210",
    re: /-20210\b/i,
    kind: "locked_manual",
    labelZh: "Apple ID 已锁定 (-20210)",
    labelEn: "Apple ID Locked (-20210)",
    summaryZh: "Apple 已锁定此账号（-20210），需手动解锁。",
    summaryEn: "Apple locked this account (-20210). Manual unlock required.",
    stepsZh: ["打开 iforgot.apple.com 或 appleid.apple.com 验证身份并解锁。", "改了密码请先更新这里保存的密码，再重新登录。"],
    stepsEn: ["Open iforgot.apple.com or appleid.apple.com to unlock.", "Update the saved password here if changed, then sign in again."],
  },
  {
    code: "-22421",
    re: /-22421\b|risk_control|apple_risk/i,
    kind: "locked_manual",
    labelZh: "Apple 限制登录 (-22421)",
    labelEn: "Apple Sign-In Blocked (-22421)",
    summaryZh: "Apple 拦住了登录（-22421），频繁重试会加重限制。",
    summaryEn: "Apple blocked sign-in (-22421). Repeated retries make it worse.",
    stepsZh: ["检查代理网络和设备地区是否稳定。", "过一段时间再手动登录并完成验证。"],
    stepsEn: ["Check that proxy and device region are stable.", "Wait a while, then sign in manually and verify."],
  },
  {
    code: "-20101",
    re: /-20101\b|invalid_credentials|wrong_password/i,
    kind: "auth_required",
    labelZh: "密码不正确 (-20101)",
    labelEn: "Wrong Password (-20101)",
    summaryZh: "Apple 拒绝了当前密码（-20101），请核对并更新。",
    summaryEn: "Apple rejected the saved password (-20101). Please update it.",
    stepsZh: ["确认密码是否已改，在账号设置里更新。", "保存后重新登录对应通道。"],
    stepsEn: ["Update the password in Account Settings.", "Sign in again after saving."],
  },
];

const GENERIC_LOCKED_RE = /(?:security[\s_-]*lock|account[\s_-]*lock|locked\s+for\s+security|已锁定|安全锁定|被锁定|账号禁用|冻结)/i;
const GENERIC_2FA_RE = /(?:two[\s_-]*factor|2fa|auth_challenge|verification[\s_-]*code|二次验证|双重认证|验证码|hsa2)/i;

function toNonNegInt(value) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
}

const FUTURE_CLOCK_SKEW_TOLERANCE_MS = 5_000;

export function formatElapsedDuration(timestampRaw, nowMs = Date.now()) {
  const ts = parseTimestampMs(timestampRaw);
  if (!Number.isFinite(ts)) return "";
  const rawDiffMs = nowMs - ts;
  if (rawDiffMs < -FUTURE_CLOCK_SKEW_TOLERANCE_MS) {
    return tt("未来时间（时钟偏差）", "Future timestamp (clock skew)");
  }
  const diffMs = Math.max(0, rawDiffMs);
  const mins = Math.floor(diffMs / 60_000);
  if (mins < 1) return tt("刚刚", "Just now");
  if (mins < 60) return tt(`${mins} 分钟前`, `${mins}m ago`);
  const hours = Math.floor(mins / 60);
  if (hours < 48) return tt(`${hours} 小时前`, `${hours}h ago`);
  const days = Math.floor(hours / 24);
  const remHours = hours % 24;
  if (days < 30 && remHours > 0) {
    return tt(`${days} 天 ${remHours} 小时前（约 ${hours} 小时）`, `${days}d ${remHours}h ago (~${hours}h)`);
  }
  return tt(`${days} 天前`, `${days}d ago`);
}

export function formatRemainingDays(timestampRaw, nowMs = Date.now()) {
  const ts = parseTimestampMs(timestampRaw);
  if (!Number.isFinite(ts)) return "";
  const diffMs = ts - nowMs;
  if (diffMs <= 0) return tt("已过期", "Expired");
  const hours = Math.ceil(diffMs / 3_600_000);
  if (hours < 24) return tt(`剩余 ${hours} 小时`, `${hours}h left`);
  const days = Math.ceil(diffMs / 86_400_000);
  return tt(`剩余 ${days} 天`, `${days}d left`);
}

export function extractLockedOrManualErrorMeta(errorCode = "", errorMessage = "") {
  const combined = `${String(errorCode || "").trim()} ${String(errorMessage || "").trim()}`.trim();
  if (!combined) return null;
  for (const item of LOCKED_ERROR_PATTERNS) {
    if (item.re.test(combined)) {
      return {
        code: item.code,
        kind: item.kind,
        requiresManualAction: item.requiresManualAction ?? true,
        label: tt(item.labelZh, item.labelEn),
        summary: tt(item.summaryZh, item.summaryEn),
        steps: item.stepsZh.map((zh, i) => tt(zh, item.stepsEn[i])),
      };
    }
  }
  if (GENERIC_LOCKED_RE.test(combined)) {
    return {
      code: "",
      kind: "locked_manual",
      requiresManualAction: true,
      label: tt("Apple 账号已锁定", "Apple Account Locked"),
      summary: tt(
        "此账号已被 Apple 锁定或停用，需去官方页面手动解锁。",
        "Account is locked or disabled by Apple. Unlock it on Apple's site first.",
      ),
      steps: [
        tt("打开 iforgot.apple.com 解锁 Apple ID。", "Open iforgot.apple.com to unlock the Apple ID."),
        tt("改了密码请先在这里更新，再重新连接。", "Update the saved password if changed, then reconnect."),
      ],
    };
  }
  if (GENERIC_2FA_RE.test(combined)) {
    return {
      code: "",
      kind: "auth_required",
      requiresManualAction: true,
      label: tt("需要二次验证", "2FA Required"),
      summary: tt(
        "需要手动输入 Apple 验证码或确认设备登录。",
        "Enter the Apple 2FA code or approve the sign-in manually.",
      ),
      steps: [
        tt("去账号详情重新登录，或在「待办验证」里输入验证码。", "Sign in again in Account Details or finish the code in Verifications."),
      ],
    };
  }
  return null;
}

/**
 * Mirrors backend StandbyCapabilityStates SQL (internal/store/system_standby.go)
 * to determine whether a capability is required or optional/standby for an account.
 */
export function isCapabilityRequiredForAccount(capabilityKey, account = {}) {
  const key = normalizeCapabilityKey(capabilityKey);
  const mailboxType = String(account?.mailboxType || account?.mailbox_type || "icloud")
    .trim()
    .toLowerCase();
  const mode = String(
    account?.receiveMode || account?.receive_mode || account?.mailReceiverMode || account?.mailTransport || "imap",
  )
    .trim()
    .toLowerCase();
  if (key === "mail_receiver") return mode !== "none";
  if (mailboxType && mailboxType !== "icloud") return false;
  if (key === "device_aps" || key === "gsa_native") return mode === "apple_native";
  if (key === "icloud_web") return mode === "webmail";
  return false;
}

function isFamilyMember(account = {}) {
  return String(account?.accountRole || account?.account_role || "").trim().toLowerCase() === "member";
}

export function buildAccountDetailRoute(accountId, capabilityKey) {
  const key = normalizeCapabilityKey(capabilityKey);
  const meta = CAPABILITY_META[key];
  if (!meta) {
    return { name: "account-detail", params: { id: accountId } };
  }
  return {
    name: "account-detail",
    params: { id: accountId },
    query: { section: meta.detailSection, focus: meta.detailFocus },
  };
}

function buildCapabilityGuidance(capabilityKey, issueKind, { isStandbyRole, errorMeta }) {
  if (errorMeta?.steps?.length) return errorMeta.steps;
  const meta = CAPABILITY_META[capabilityKey];
  const sectionHint = meta?.label || tt("对应通道", "target channel");

  if (issueKind === "standby_missing_timestamp") {
    return [
      tt(
        `不是故障：「${sectionHint}」已就绪，只是缺少上次确认时间。`,
        `Not a failure: "${sectionHint}" is ready, just missing its last check time.`,
      ),
      tt(
        "不影响收信，无需重登。点「核验就绪状态」查看即可。",
        "Mail is unaffected; no re-login needed. Click Check Readiness to verify.",
      ),
    ];
  }
  if (issueKind === "standby_backend_flagged") {
    return [
      tt(
        `系统标记「${sectionHint}」需检查，可先点「核验就绪状态」确认。`,
        `System flagged "${sectionHint}". Click Check Readiness first.`,
      ),
    ];
  }
  if (issueKind === "standby_stale_72h") {
    return [
      tt(
        `不是故障：「${sectionHint}」是备用通道，只是超过 72 小时未确认。`,
        `Not a bug: "${sectionHint}" is standby and unchecked for over 72h.`,
      ),
      tt(
        "暂时不用可忽略；要用请点「进入账号分区」重新连接。",
        "Ignore if unused; otherwise open the account section to refresh.",
      ),
    ];
  }
  if (issueKind === "standby_revoked" || issueKind === "standby_action_required") {
    return [
      tt(
        `备用通道「${sectionHint}」已失效或需重新登录（不影响收信）。`,
        `Standby "${sectionHint}" expired or needs sign-in (mail unaffected).`,
      ),
      tt(
        "如需使用，点「进入账号分区」重新登录并验证。",
        "Open the account section to sign in again if needed.",
      ),
    ];
  }
  if (issueKind === "standby_backoff") {
    return [
      tt("上游限流，正在暂停等待，稍后再看即可。", "Rate limited; waiting automatically. Check back later."),
      tt("若几小时未恢复，请检查代理网络或手动重连。", "If stuck for hours, check the proxy or reconnect manually."),
    ];
  }
  if (issueKind === "auth_required") {
    return [
      tt(
        `点「进入账号分区」进入「${sectionHint}」，重新登录并完成验证。`,
        `Open "${sectionHint}" in Account Details to sign in and verify.`,
      ),
      tt("如果「待办验证」里有验证码，请先处理。", "Finish any pending code in Verifications first."),
    ];
  }
  if (issueKind === "sync_blocked") {
    return [
      tt("去账号详情「收信连接」检查密码和网络。", "Check credentials and network in Mail Connection."),
      tt("若用应用专用密码，确认没有过期或被撤销。", "Verify the app-specific password is still valid."),
    ];
  }
  if (issueKind === "recovering") {
    return [
      tt("正在自动恢复，通常几分钟内完成。", "Recovering automatically; usually takes a few minutes."),
      tt("可先点「核验就绪状态」查看最新进度。", "Click Check Readiness to see live progress."),
    ];
  }
  if (issueKind === "not_configured_required") {
    return [
      tt(
        `当前收信方式需要「${sectionHint}」，请先完成设置。`,
        `Current receive mode needs "${sectionHint}", not set up yet.`,
      ),
      tt("点「进入账号分区」完成配置或切换收信方式。", "Open the account section to configure or switch mode."),
    ];
  }
  if (isStandbyRole) {
    return [
      tt("备用通道正常待命，无需操作。", "Standby channel is ready; no action needed."),
    ];
  }
  return [tt("当前通道正常。", "Channel is healthy.")];
}

export function cleanReasonText(rawCode, rawMessage, fallback) {
  const codeStr = String(rawCode || "").trim();
  const msgStr = String(rawMessage || "").trim();
  const errorNumMatch = `${codeStr} ${msgStr}`.match(/-\d{4,6}/);
  const humanizedMsg = msgStr ? humanizeCockpitText(msgStr, "") : "";
  const humanizedCode = codeStr ? humanizeMachineCode(codeStr, "") : "";
  let base = humanizedMsg || humanizedCode || fallback;
  if (errorNumMatch && !base.includes(errorNumMatch[0])) {
    base = `${base} (${errorNumMatch[0]})`;
  }
  return base;
}

export function classifyCapabilityAccountIssue(
  account,
  tile = {},
  {
    nowMs = Date.now(),
    attentionById = new Map(),
    tileReportsStandbyDegraded = false,
    backendDegradedAccountIds = null,
    backendDegradedReason = "",
    restrictedContextById = null,
  } = {},
) {
  const capabilityKey = normalizeCapabilityKey(tile?.key || account?.capabilityFocus?.capability);
  const enabled = account?.enabled !== false && account?.enabled !== 0;
  const focus = account?.capabilityFocus || null;
  const status = String(focus?.status || "not_configured").trim().toLowerCase();
  const bucket = String(focus?.bucket || "not_configured").trim().toLowerCase();
  const lastErrorCode = String(focus?.lastErrorCode || "").trim();
  const lastErrorMessage = String(focus?.lastErrorMessage || "").trim();
  const lastSuccessAt = focus?.lastSuccessAt || null;
  const lastSuccessMs = parseTimestampMs(lastSuccessAt);
  const hasFutureTimestamp = Number.isFinite(lastSuccessMs) && lastSuccessMs > nowMs + FUTURE_CLOCK_SKEW_TOLERANCE_MS;
  const hasFreshTimestamp =
    Number.isFinite(lastSuccessMs) && !hasFutureTimestamp && nowMs - lastSuccessMs <= STANDBY_FRESHNESS_MS;
  const isStale72h = Number.isFinite(lastSuccessMs) && nowMs - lastSuccessMs > STANDBY_FRESHNESS_MS;

  const attention = attentionById.get(String(account?.id)) || null;
  const required = isCapabilityRequiredForAccount(capabilityKey, account);
  const role = !enabled ? "disabled" : required ? "required" : "standby";
  const isStandbyRole = role === "standby";
  const isBusinessPrimary = isOnDemandBusinessCapability(capabilityKey) && !isFamilyMember(account);
  const isBusinessMember = isOnDemandBusinessCapability(capabilityKey) && isFamilyMember(account);
  const isReadyLike = status === "ready" || status === "standby_ready";
  const isStandbyMissingTimestamp = isStandbyRole && isReadyLike && !Number.isFinite(lastSuccessMs);
  const flaggedByBackend = Boolean(backendDegradedAccountIds && backendDegradedAccountIds.has(String(account?.id)));
  const backendReasonCodeNorm = String(backendDegradedReason || "").trim().toLowerCase();

  const errorMeta = extractLockedOrManualErrorMeta(
    lastErrorCode || attention?.reason || "",
    lastErrorMessage || account?.lastSyncError || attention?.detail || "",
  );
  const hasExplicitBusinessError =
    errorMeta?.kind === "locked_manual" ||
    errorMeta?.kind === "signin_restricted" ||
    bucket === "broken" ||
    ["action_required", "revoked", "error", "failed"].includes(status);

  let issueKind = "not_configured";
  let severity = "info";
  let isProblem = false;
  let priority = 50;
  let statusLabel = capabilityStatusLabel(status);
  let reasonSummary = "";
  let requiresManualAction = Boolean(errorMeta?.requiresManualAction);
  let restrictedRetryContext = null;

  if (!enabled) {
    issueKind = "disabled";
    severity = "info";
    isProblem = false;
    priority = 90;
    statusLabel = tt("已停用", "Disabled");
    reasonSummary = tt("已停用账号不计入状态统计。", "Disabled accounts are excluded from checks.");
  } else if (isBusinessMember) {
    issueKind = "not_applicable";
    severity = "info";
    isProblem = false;
    priority = 88;
    statusLabel = tt("子号不适用", "Not Applicable");
    reasonSummary = tt("家庭成员账号不用此功能。", "Not used for family member accounts.");
  } else if (isBusinessPrimary && !hasExplicitBusinessError) {
    if (isReadyLike) {
      issueKind = "ready";
      severity = "ok";
      isProblem = false;
      priority = 60;
      statusLabel = tt("在线就绪", "Ready");
      reasonSummary = lastSuccessAt
        ? tt(`最近确认于 ${formatElapsedDuration(lastSuccessAt, nowMs)}。`, `Last confirmed ${formatElapsedDuration(lastSuccessAt, nowMs)}.`)
        : tt("状态正常，随时可用。", "Ready to use.");
    } else {
      issueKind = "on_demand";
      severity = "info";
      isProblem = false;
      priority = 70;
      statusLabel = tt("按需待命", "On Demand");
      reasonSummary = tt("用到时再自动开启。", "Activates automatically when used.");
    }
  } else if (errorMeta?.kind === "locked_manual" && (bucket === "broken" || bucket === "recovering" || status === "action_required" || status === "revoked" || Boolean(attention))) {
    issueKind = "locked_manual";
    severity = "err";
    isProblem = true;
    priority = isStandbyRole ? 6 : 1;
    statusLabel = errorMeta.label;
    reasonSummary = errorMeta.summary;
    requiresManualAction = true;
  } else if (errorMeta?.kind === "signin_restricted" && (bucket === "broken" || bucket === "recovering" || status === "backoff" || status === "refreshing" || status === "action_required" || status === "revoked" || Boolean(attention))) {
    issueKind = "signin_restricted";
    severity = "warn";
    isProblem = true;
    priority = isStandbyRole ? 14 : 12;
    statusLabel = errorMeta.label;
    const extraCtx = restrictedContextById
      ? restrictedContextById instanceof Map
        ? restrictedContextById.get(String(account?.id)) || null
        : restrictedContextById[String(account?.id)] || null
      : null;
    restrictedRetryContext = resolveRestrictedRetryContext({
      focus,
      account,
      capabilityKey,
      extra: extraCtx,
      nowMs,
    });
    reasonSummary = formatRestrictedRetrySummary(errorMeta.summary, restrictedRetryContext, nowMs);
    requiresManualAction = false;
  } else if (bucket === "broken" || status === "action_required" || status === "revoked") {
    isProblem = true;
    requiresManualAction = true;
    if (isStandbyRole) {
      issueKind = status === "revoked" ? "standby_revoked" : "standby_action_required";
      severity = "warn";
      priority = 15;
      statusLabel = status === "revoked" ? tt("备用已失效", "Standby Expired") : tt("备用需登录", "Standby Needs Login");
      reasonSummary = cleanReasonText(
        lastErrorCode,
        lastErrorMessage,
        tt("备用登录已失效，需重新确认。", "Standby session expired; sign in again."),
      );
    } else {
      issueKind = "auth_required";
      severity = "err";
      priority = 5;
      statusLabel = status === "revoked" ? tt("凭据已失效", "Credentials Expired") : tt("需要处理", "Needs Action");
      reasonSummary = cleanReasonText(
        lastErrorCode,
        lastErrorMessage,
        tt("主登录已失效，请重新登录。", "Main session expired; sign in again."),
      );
    }
  } else if (!isBusinessPrimary && (status === "backoff" || status === "refreshing" || bucket === "recovering")) {
    isProblem = true;
    if (isStandbyRole && status === "backoff") {
      issueKind = "standby_backoff";
      severity = "warn";
      priority = 18;
      statusLabel = tt("限流暂停", "Paused (Rate Limit)");
      reasonSummary = cleanReasonText(
        lastErrorCode,
        lastErrorMessage,
        tt("上游限流，正在等待自动重试。", "Rate limited; waiting to retry."),
      );
    } else {
      issueKind = "recovering";
      severity = isStandbyRole ? "info" : "warn";
      priority = isStandbyRole ? 32 : 20;
      statusLabel = status === "backoff" ? tt("等待重试", "Waiting to Retry") : tt("自动刷新中", "Refreshing");
      reasonSummary = cleanReasonText(
        lastErrorCode,
        lastErrorMessage,
        tt("正在自动刷新或等待重试。", "Refreshing or waiting to retry."),
      );
    }
  } else if (!isBusinessPrimary && isStandbyRole && isStale72h && (status === "ready" || status === "standby_ready" || (status !== "standby" && status !== "not_configured"))) {
    issueKind = "standby_stale_72h";
    severity = "warn";
    isProblem = true;
    priority = 16;
    statusLabel = tt("超 72 小时未确认", "Unchecked >72h");
    reasonSummary = tt(
      `上次确认已超过 72 小时（${formatElapsedDuration(lastSuccessAt, nowMs)}）。`,
      `Last checked over 72h ago (${formatElapsedDuration(lastSuccessAt, nowMs)}).`,
    );
  } else if (capabilityKey === "mail_receiver" && (account?.lastSyncStatus === "error" || account?.healthBucket === "auth_invalid" || Boolean(attention && ["imap_auth_paused", "sync_error", "sync_stale"].includes(attention.reason)))) {
    issueKind = "sync_blocked";
    severity = "err";
    isProblem = true;
    priority = 8;
    statusLabel = tt("收件同步异常", "Mail Sync Issue");
    reasonSummary = cleanReasonText(
      attention?.reason,
      account?.lastSyncError || attention?.detail,
      tt("收信同步受阻，请检查配置。", "Mail sync blocked; check settings."),
    );
    requiresManualAction = account?.healthBucket === "auth_invalid" || attention?.reason === "imap_auth_paused";
  } else if (!isStandbyRole && status !== "ready") {
    issueKind = "not_configured_required";
    severity = "err";
    isProblem = true;
    priority = 10;
    statusLabel = tt("必选通道未就绪", "Required Not Ready");
    reasonSummary = cleanReasonText(
      lastErrorCode,
      lastErrorMessage,
      tt("当前收信方式需要此通道，请先设置。", "Required by receive mode; set up first."),
    );
    requiresManualAction = true;
  } else if (!isBusinessPrimary && flaggedByBackend && isStandbyRole && backendReasonCodeNorm) {
    if (backendReasonCodeNorm === "standby_stale") {
      issueKind = "standby_stale_72h";
      severity = "warn";
      isProblem = true;
      priority = 16;
      statusLabel = tt("超 72 小时未确认", "Unchecked >72h");
      reasonSummary = lastSuccessAt
        ? tt(
            `上次确认已超过 72 小时（${formatElapsedDuration(lastSuccessAt, nowMs)}）。`,
            `Last checked over 72h ago (${formatElapsedDuration(lastSuccessAt, nowMs)}).`,
          )
        : humanizeStandbyReasonCode("standby_stale");
    } else if (backendReasonCodeNorm === "standby_missing_timestamp") {
      issueKind = "standby_missing_timestamp";
      severity = "warn";
      isProblem = true;
      priority = 17;
      statusLabel = tt("缺少确认时间", "No Timestamp");
      reasonSummary = humanizeStandbyReasonCode("standby_missing_timestamp");
    } else {
      issueKind = "standby_backend_flagged";
      severity = "warn";
      isProblem = true;
      priority = 19;
      statusLabel =
        backendReasonCodeNorm === "standby_session_failed"
          ? tt("连接异常", "Session Error")
          : backendReasonCodeNorm === "standby_multiple"
            ? tt("多项异常", "Multiple Issues")
            : tt("系统标记异常", "Flagged");
      reasonSummary =
        humanizeStandbyReasonCode(backendReasonCodeNorm) ||
        cleanReasonText(
          backendDegradedReason,
          lastErrorMessage,
          tt("系统标记此备用通道需检查。", "System flagged this standby channel."),
        );
    }
  } else if (
    !isBusinessPrimary && isStandbyMissingTimestamp &&
    (backendDegradedAccountIds ? flaggedByBackend : tileReportsStandbyDegraded)
  ) {
    issueKind = "standby_missing_timestamp";
    severity = "warn";
    isProblem = true;
    priority = 17;
    statusLabel = tt("缺少确认时间", "No Timestamp");
    reasonSummary =
      humanizeStandbyReasonCode("standby_missing_timestamp") ||
      tt(
        "已就绪但缺少上次确认时间（不是故障）。",
        "Ready but missing last check time (not an outage).",
      );
  } else if (!isBusinessPrimary && flaggedByBackend && isStandbyRole) {
    issueKind = "standby_backend_flagged";
    severity = "warn";
    isProblem = true;
    priority = 19;
    statusLabel = tt("系统标记异常", "Flagged");
    reasonSummary = cleanReasonText(
      backendDegradedReason,
      lastErrorMessage,
      tt("系统标记此备用通道需检查。", "System flagged this standby channel."),
    );
  } else if (status === "ready" || status === "standby_ready") {
    issueKind = "ready";
    severity = "ok";
    isProblem = false;
    priority = 60;
    statusLabel = isStandbyRole ? tt("备用就绪", "Standby Ready") : tt("在线就绪", "Ready");
    reasonSummary = lastSuccessAt
      ? tt(`最近确认于 ${formatElapsedDuration(lastSuccessAt, nowMs)}。`, `Last confirmed ${formatElapsedDuration(lastSuccessAt, nowMs)}.`)
      : tt("状态正常。", "Ready.");
  } else if (isStandbyRole && ["standby", "idle", "on_demand", "standby_unconfigured"].includes(status)) {
    issueKind = "standby_dormant";
    severity = "info";
    isProblem = false;
    priority = 70;
    statusLabel = tt("备用待命", "Standby");
    reasonSummary = tt("用到时会自动启用。", "Wakes up when needed.");
  } else {
    issueKind = "not_configured";
    severity = "info";
    isProblem = false;
    priority = 80;
    statusLabel = tt("未启用", "Not Enabled");
    reasonSummary = tt("未启用此可选通道。", "Optional channel not enabled.");
  }

  const timestampRaw = lastSuccessAt || account?.lastSyncedAt || account?.updatedAt || null;
  const timestampKind = lastSuccessAt
    ? tt("上次确认", "Last confirmed")
    : account?.lastSyncedAt
      ? tt("最近同步", "Last synced")
      : tt("最近更新", "Updated");

  const detailRoute = buildAccountDetailRoute(account?.id, capabilityKey);
  const deviceRoute =
    capabilityKey === "device_aps" || capabilityKey === "gsa_native"
      ? { name: "devices", query: { account: String(account?.id), action: "open_doctor" } }
      : null;

  return {
    id: account?.id,
    name: humanizeCockpitText(account?.name, tt("未命名主号", "Unnamed Account")),
    email: String(account?.email || account?.appleLoginId || `#${account?.id || ""}`).trim(),
    enabled,
    role,
    roleLabel:
      role === "required"
        ? tt("必选通道", "Required")
        : role === "standby"
          ? tt("备用通道", "Standby")
          : tt("已停用", "Disabled"),
    capabilityKey,
    rawStatus: status,
    bucket,
    hasFreshTimestamp,
    flaggedByBackend,
    issueKind,
    isProblem,
    severity,
    priority,
    statusLabel,
    reasonSummary,
    errorCode: errorMeta?.code || (lastErrorCode && /^-\d+$/.test(lastErrorCode) ? lastErrorCode : ""),
    requiresManualAction,
    manualGuidance: buildCapabilityGuidance(capabilityKey, issueKind, { isStandbyRole, errorMeta }),
    timestampRaw,
    timestampKind,
    durationText: formatElapsedDuration(timestampRaw, nowMs),
    detailRoute,
    deviceRoute,
    canReadonlyVerify: enabled && Boolean(account?.id),
    webKeepaliveStatus: String(account?.webKeepalive?.status || account?.webKeepaliveStatus || "").trim(),
    nextRetryAt: restrictedRetryContext?.nextRetryAt || focus?.nextRetryAt || null,
    autoLoginEnabled: restrictedRetryContext ? restrictedRetryContext.autoLoginEnabled : account?.autoLoginEnabled ?? null,
  };
}

export function buildCapabilityDrilldownModel({
  tile = {},
  accounts = [],
  attentionAccounts = [],
  selfCheck = null,
  restrictedContextById = null,
  nowMs = Date.now(),
} = {}) {
  const key = normalizeCapabilityKey(tile?.key);
  const meta = CAPABILITY_META[key] || { label: tile?.label || key, subtitle: tile?.subtitle || "" };
  const enabledAccounts = (Array.isArray(accounts) ? accounts : []).filter(
    (acc) => acc && acc.id != null && acc.enabled !== false && acc.enabled !== 0,
  );
  const enabledAccountIds = new Set(enabledAccounts.map((acc) => String(acc.id)));
  const attentionById = new Map();
  for (const att of Array.isArray(attentionAccounts) ? attentionAccounts : []) {
    if (att?.id == null || att.enabled === false || att.enabled === 0) continue;
    if (enabledAccounts.length > 0 && !enabledAccountIds.has(String(att.id))) continue;
    attentionById.set(String(att.id), att);
  }

  const {
    tileReportsStandbyDegraded,
    capRecent,
    backendDegradedAccountIds,
    backendDegradedReason,
  } = extractStandbyDegradedContext(key, tile, selfCheck, accounts);

  const classified = enabledAccounts
    .filter((acc) => !(isOnDemandBusinessCapability(key) && isFamilyMember(acc)))
    .map((acc) =>
      classifyCapabilityAccountIssue(acc, tile, {
        nowMs,
        attentionById,
        tileReportsStandbyDegraded,
        backendDegradedAccountIds,
        backendDegradedReason,
        restrictedContextById,
      }),
    );

  // Reconcile backend StandbyCapabilityStates rule: if ANY standby account is fresh (<72h with valid timestamp),
  // stale >72h standby accounts only trigger standby_degraded when no fresh standby exists
  // OR when tile itself already reports standbyDegraded. Keep individual >72h accounts clearly surfaced
  // when tile.standbyDegraded is true.
  const hasFreshStandby = classified.some(
    (item) => item.role === "standby" && item.issueKind === "ready" && item.rawStatus === "ready" && item.hasFreshTimestamp,
  );
  const hasExplicitBackendAccountList = Boolean(backendDegradedAccountIds && backendDegradedAccountIds.size > 0);
  const normalizedRows = classified.map((row) => {
    if (
      row.issueKind === "standby_stale_72h" &&
      !row.flaggedByBackend &&
      (hasExplicitBackendAccountList || (hasFreshStandby && !tileReportsStandbyDegraded))
    ) {
      return {
        ...row,
        isProblem: false,
        severity: "info",
        priority: 65,
        statusLabel: tt("备用就绪（超 72h）", "Standby (>72h)"),
        reasonSummary: hasExplicitBackendAccountList
          ? tt(
              `上次确认距今超过 72 小时（${formatElapsedDuration(row.timestampRaw, nowMs)}），未在异常名单内。`,
              `Last checked >72h ago (${formatElapsedDuration(row.timestampRaw, nowMs)}), not flagged.`,
            )
          : row.reasonSummary,
      };
    }
    return row;
  });

  normalizedRows.sort((a, b) => a.priority - b.priority || String(a.email).localeCompare(String(b.email)));

  const problemAccounts = normalizedRows.filter((row) => row.isProblem);
  const healthyAccounts = normalizedRows.filter((row) => !row.isProblem);
  const stale72hCount = problemAccounts.filter((row) => row.issueKind === "standby_stale_72h").length;
  const missingTsCount = problemAccounts.filter((row) => row.issueKind === "standby_missing_timestamp").length;
  const lockedCount = problemAccounts.filter((row) => row.issueKind === "locked_manual").length;
  const restrictedCount = problemAccounts.filter((row) => row.issueKind === "signin_restricted").length;
  const manualCount = problemAccounts.filter((row) => row.requiresManualAction).length;

  const channelLastSuccessAt = capRecent?.last_success_at || capRecent?.lastSuccessAt || null;

  let diagnosisTone = "ok";
  let diagnosisTitle = tt("通道运行正常", "Channel Healthy");
  let diagnosisBody = tt(
    `「${meta.label}」未发现异常，已检查 ${normalizedRows.length} 个账号。`,
    `No issues in "${meta.label}" across ${normalizedRows.length} accounts.`,
  );

  if (lockedCount > 0) {
    diagnosisTone = "err";
    diagnosisTitle = tt(`${lockedCount} 个账号被 Apple 锁定或限制`, `${lockedCount} Account(s) Locked or Blocked`);
    diagnosisBody = tt(
      "锁定类错误（-20209 / -20210 / -22421）需去 Apple 官网手动解锁，别反复自动重试。",
      "Unlock manually on Apple's site (-20209 / -20210 / -22421). Do not keep retrying.",
    );
  } else if (restrictedCount > 0) {
    diagnosisTone = "warn";
    diagnosisTitle = tt(`${restrictedCount} 个账号暂时无法登录 (-20283)`, `${restrictedCount} Account(s) Paused (-20283)`);
    diagnosisBody = tt(
      "-20283 是 Apple 临时限制，不是锁号。不用改密码，至少等 2 小时再试（开了自动登录会自动重试）。",
      "-20283 is temporary, not a lock. No password reset needed; wait at least 2h.",
    );
  } else if (problemAccounts.length > 0 && missingTsCount === problemAccounts.length) {
    diagnosisTone = "warn";
    diagnosisTitle = tt(
      `${missingTsCount} 个账号缺少确认时间（非故障）`,
      `${missingTsCount} Missing Timestamp (Not an Outage)`,
    );
    diagnosisBody = tt(
      `「${meta.label}」已就绪，只是缺少上次确认时间。不影响收信，不用重登。`,
      `"${meta.label}" is ready without a last check time. Mail is unaffected.`,
    );
  } else if (problemAccounts.length > 0 && stale72hCount === problemAccounts.length) {
    diagnosisTone = "warn";
    diagnosisTitle = tt(`${stale72hCount} 个备用账号超 72 小时未确认（非故障）`, `${stale72hCount} Standby Unchecked >72h (Not a Bug)`);
    diagnosisBody = tt(
      `「${meta.label}」是备用通道，不影响收信。不用可忽略，要用点进去刷新即可。`,
      `"${meta.label}" is standby and does not affect mail. Ignore if unused or open to refresh.`,
    );
  } else if (problemAccounts.length > 0 && tile?.standby) {
    diagnosisTone = "warn";
    diagnosisTitle = tt(`备用通道有 ${problemAccounts.length} 个账号需关注`, `${problemAccounts.length} Standby Account(s) Need Attention`);
    diagnosisBody = tt(
      `这些账号的「${meta.label}」已失效、限流或超 72 小时未确认，不影响正常收信。`,
      `Standby "${meta.label}" expired, paused, or unchecked >72h. Core mail is unaffected.`,
    );
  } else if (problemAccounts.length > 0) {
    diagnosisTone = tile?.severity === "err" ? "err" : "warn";
    diagnosisTitle = tt(`找到 ${problemAccounts.length} 个异常账号`, `${problemAccounts.length} Affected Account(s)`);
    diagnosisBody = manualCount > 0
      ? tt(
          `其中 ${manualCount} 个需重新登录或验证，点右侧「进入账号分区」处理。`,
          `${manualCount} need sign-in or 2FA. Use the shortcut on each row.`,
        )
      : tt(
          "通道正在恢复，可点「核验就绪状态」查看最新情况。",
          "Recovering. Click Check Readiness for live status.",
        );
  } else if (isOnDemandBusinessCapability(key) && problemAccounts.length === 0) {
    const anyReady = normalizedRows.some((row) => row.issueKind === "ready");
    diagnosisTone = anyReady ? "ok" : "info";
    diagnosisTitle = anyReady
      ? tt("按需功能就绪", "On-Demand Ready")
      : tt("按需功能待命", "On-Demand Standby");
    diagnosisBody = tt(
      `「${meta.label}」仅在使用时启用，已检查 ${normalizedRows.length} 个主号。`,
      `"${meta.label}" activates only when used (checked ${normalizedRows.length} primary accounts).`,
    );
  } else if (tile?.broken > 0 || tile?.recovering > 0 || tileReportsStandbyDegraded) {
    diagnosisTone = tile?.broken > 0 ? "err" : "warn";
    diagnosisTitle = tt("汇总提示异常，但未找到对应账号", "Issue Reported, No Matching Row");
    diagnosisBody = tt(
      channelLastSuccessAt
        ? `可能因总览尚未刷新（最近成功：${formatElapsedDuration(channelLastSuccessAt, nowMs)}），或账号不在权限范围内。请点「刷新明细」。`
        : "可能因数据未刷新、历史记录未清理，或受权限范围限制。请点「刷新明细」。",
      "May be due to refresh lag, old records, or permission limits. Click Refresh Details.",
    );
  } else if (tile?.standby && (tile?.standbyDormant > 0 || tile?.configuredTotal === 0)) {
    diagnosisTone = "info";
    diagnosisTitle = tt("备用待命", "Standby");
    diagnosisBody = tt(
      `「${meta.label}」暂未启用，用到时会自动开启。`,
      `"${meta.label}" is idle and wakes automatically when used.`,
    );
  }

  return {
    mode: "capability",
    capabilityKey: key,
    title: meta.label,
    subtitle: meta.subtitle,
    statusLabel: tile?.statusLabel || diagnosisTitle,
    severity: tile?.severity || diagnosisTone,
    diagnosisTone,
    diagnosisTitle,
    diagnosisBody,
    channelLastSuccessAt,
    channelLastSuccessElapsed: formatElapsedDuration(channelLastSuccessAt, nowMs),
    accounts: normalizedRows,
    problemAccounts,
    healthyAccounts,
    fullPageRoute: resolveCapabilityTileRoute(tile),
    fullPageLabel:
      key === "device_aps"
        ? tt("查看设备 ↗", "Devices ↗")
        : key === "family" && problemAccounts.length === 0
          ? tt("家庭共享 ↗", "Family Sharing ↗")
          : tt("筛选账号 ↗", "Filtered Accounts ↗"),
  };
}
