import { tt } from "../i18n/index.js";
import { humanizeCockpitText } from "./cockpitAlertSemantics.js";
import { formatElapsedDuration } from "./serviceDrilldown.js";

function toNonNegInt(value) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
}

export function buildWebKeepaliveAccountRoute(accountId) {
  return {
    name: "account-detail",
    params: { id: accountId },
    query: { section: "mail", focus: "web" },
  };
}

const MANUAL_ACTION_REASONS = new Set([
  "action_required",
  "revoked",
  "expired",
  "login_required",
  "decrypt_error",
  "rejected",
  "refresh_rejected",
]);

export function formatKeepalivePendingReason(rawReason, item = null) {
  const code = String(rawReason || item?.reason || item?.refresh_state || "").trim().toLowerCase();
  if (code === "not_authenticated" || code === "unauthenticated" || item?.authenticated === false) {
    return tt("网页会话尚未认证或已失效，需要重新建立网页连接", "Web session is not authenticated; reconnect required");
  }
  if (code === "decrypt_error") {
    return tt("持久化网页会话凭据解密失败，需进入账号「网页连接」重新登录", "Persisted web session credentials failed to decrypt; re-login required");
  }
  if (code === "login_required" || code === "rejected" || code === "refresh_rejected" || code === "action_required" || code === "revoked" || code === "expired") {
    return tt("网页会话被 Apple 拒绝、触发安全校验或已过期，需人工确认重连", "Web session was rejected, requires manual re-verification, or expired");
  }
  if (code === "retry_wait" || code === "retry_backoff" || code === "backoff" || code === "degraded") {
    return tt("网页自动保活处于退避重试状态，待下个窗口自动续期或手动刷新", "Web keepalive is in retry backoff; awaiting next refresh or manual retry");
  }
  if (code === "refresh_due" || code === "refresh_overdue" || code === "stale_validation" || code === "stale" || code === "pending_refresh" || code === "pending") {
    return tt("网页会话距上次验证已超出活跃窗口，等待下一轮自动保活刷新", "Web session validation is outside the active window; pending next refresh");
  }
  if (code === "unverified_legacy_backend") {
    return tt("汇总提示存在待刷新账号，但当前接口未返回逐账号保活明细；请进入该账号「网页连接」核对状态", "Summary reports pending refreshes, but per-account details are missing from backend; open Web Connection to verify");
  }
  if (code === "no_session" || code === "not_configured" || code === "missing") {
    return tt("尚未建立可保活的网页会话记录，建议进入账号页检查网页连接", "No persisted web session found; inspect web connection in account page");
  }
  if (rawReason) {
    return humanizeCockpitText(rawReason, tt("网页自动保活待刷新，可进入账号分区查看并按需刷新", "Web keepalive pending refresh"));
  }
  return tt("网页自动保活待刷新，等待下一轮定时续期或进入账号分区手动刷新", "Web keepalive pending next scheduled refresh");
}

function normalizePendingEntry(entry, nowMs) {
  const id = entry?.account_id ?? entry?.accountId ?? entry?.id;
  if (id == null) return null;
  const authenticated = entry?.authenticated !== false;
  const refreshState = String(entry?.refresh_state ?? entry?.refreshState ?? "").trim().toLowerCase();
  const reasonCode = String(entry?.reason ?? refreshState ?? (authenticated ? "pending_refresh" : "not_authenticated")).trim().toLowerCase();
  const lastValidatedAt = entry?.last_validated_at ?? entry?.lastValidatedAt ?? entry?.last_keepalive_at ?? null;
  const nextRefreshAt = entry?.next_refresh_at ?? entry?.nextRefreshAt ?? entry?.next_keepalive_at ?? null;
  const needsManual = !authenticated || MANUAL_ACTION_REASONS.has(reasonCode);
  const severity = needsManual ? "err" : "warn";
  const statusLabel = !authenticated
    ? tt("未认证", "Unauthenticated")
    : reasonCode === "unverified_legacy_backend"
      ? tt("待确认", "Unverified")
      : MANUAL_ACTION_REASONS.has(reasonCode)
        ? tt("需重连", "Reconnect Required")
        : refreshState === "backoff" || reasonCode === "retry_backoff" || reasonCode === "retry_wait"
          ? tt("退避重试", "Retry Backoff")
          : refreshState === "degraded" || reasonCode === "degraded"
            ? tt("保活降级", "Degraded")
            : tt("待刷新", "Pending Refresh");
  const timestampRaw = lastValidatedAt || nextRefreshAt || null;
  const timestampKind = lastValidatedAt ? tt("上次保活验证", "Last validated") : tt("计划下次刷新", "Next scheduled refresh");
  return {
    id,
    name: humanizeCockpitText(entry?.name || entry?.account_name, tt("未命名主号", "Unnamed Account")),
    email: String(entry?.email || entry?.account_email || `#${id}`).trim(),
    authenticated,
    refreshState,
    reasonCode,
    roleLabel: tt("网页保活", "Web Keepalive"),
    severity,
    statusLabel,
    isProblem: true,
    requiresManualAction: needsManual,
    reasonSummary: formatKeepalivePendingReason(entry?.reason || refreshState, { authenticated, refresh_state: refreshState }),
    timestampRaw,
    timestampKind,
    durationText: lastValidatedAt ? formatElapsedDuration(lastValidatedAt, nowMs) : "",
    nextRefreshAt,
    lastValidatedAt,
    manualGuidance: [
      tt("网页自动保活为旁路会话续期机制，核心收信（IMAP/设备推送）不受影响。", "Web keepalive is a background session refresher and does not block mail reception."),
      needsManual
        ? tt("请进入该账号「网页连接」分区重新建立网页会话，完成后自动恢复保活。", "Open this account's Web Connection section to re-establish the web session.")
        : reasonCode === "unverified_legacy_backend"
          ? tt("当前后端未提供逐账号保活明细，请进入对应账号「网页连接」分区确认实际会话新鲜度。", "Per-account keepalive details are unavailable; open Web Connection to confirm session freshness.")
          : tt("可等待后台按计划自动续期，或进入该账号「网页连接」分区手动触发一次刷新核验。", "Wait for the next scheduled cycle or open Web Connection to refresh manually."),
    ],
    detailRoute: buildWebKeepaliveAccountRoute(id),
    canReadonlyVerify: true,
    capabilityKey: "icloud_web",
  };
}

function derivePendingFromAccounts(accounts, pendingCount, nowMs) {
  if (!Array.isArray(accounts) || accounts.length === 0) return [];
  const explicitIssues = [];
  const unverifiedCandidates = [];
  const explicitPendingStatuses = new Set([
    "unauthenticated",
    "not_authenticated",
    "backoff",
    "retry_backoff",
    "retry_wait",
    "degraded",
    "revoked",
    "action_required",
    "expired",
    "login_required",
    "decrypt_error",
    "rejected",
    "refresh_rejected",
    "refresh_due",
    "refresh_overdue",
    "stale",
    "pending",
    "pending_refresh",
  ]);
  for (const acc of accounts) {
    if (!acc || acc.id == null || acc.enabled === false || acc.enabled === 0) continue;
    const wk = acc.web_keepalive || acc.webKeepalive || null;
    const status = String(wk?.web_keepalive_status ?? wk?.status ?? "").trim().toLowerCase();
    const webConnected = acc.apple_web_connected ?? acc.appleWebConnected;
    const baseEntry = {
      account_id: acc.id,
      name: acc.name,
      email: acc.email,
      authenticated: webConnected !== false && status !== "unauthenticated" && status !== "not_authenticated",
      refresh_state: status,
      last_validated_at: wk?.last_keepalive_at ?? wk?.last_validated_at ?? null,
      next_refresh_at: wk?.next_keepalive_at ?? wk?.next_refresh_at ?? null,
    };
    if (webConnected === false || explicitPendingStatuses.has(status)) {
      const reason = webConnected === false ? "not_authenticated" : (status || "pending_refresh");
      const normalized = normalizePendingEntry({ ...baseEntry, reason }, nowMs);
      if (normalized) explicitIssues.push(normalized);
      continue;
    }
    unverifiedCandidates.push(baseEntry);
  }
  // When backend omits web_keepalive_pending_accounts, list DTO status ("active") is NOT authoritative
  // against persisted web_keepalive_active_count. If explicit issues do not cover pendingCount,
  // mark remaining enabled accounts as unverified rather than falsely reporting all green.
  if (explicitIssues.length >= pendingCount) {
    return explicitIssues;
  }
  const combined = [...explicitIssues];
  const remainingNeeded = Math.max(0, pendingCount - explicitIssues.length);
  const sampledCandidates = unverifiedCandidates.slice(0, remainingNeeded);
  const isSampled = unverifiedCandidates.length > remainingNeeded;
  for (const candidate of sampledCandidates) {
    const normalized = normalizePendingEntry({ ...candidate, reason: "unverified_legacy_backend" }, nowMs);
    if (normalized) {
      if (isSampled) {
        normalized.sampled = true;
        normalized.statusLabel = tt("待确认（抽样）", "Unverified (Sampled)");
      }
      combined.push(normalized);
    }
  }
  return combined;
}

export function extractPendingKeepaliveAccounts({ selfCheck = null, accounts = [], nowMs = Date.now() } = {}) {
  const disabledIds = new Set(
    (Array.isArray(accounts) ? accounts : [])
      .filter((acc) => acc && acc.id != null && (acc.enabled === false || acc.enabled === 0))
      .map((acc) => String(acc.id)),
  );
  const hasAuthoritativeList = Array.isArray(selfCheck?.web_keepalive_pending_accounts);
  if (hasAuthoritativeList) {
    const seenIds = new Set();
    const result = [];
    for (const item of selfCheck.web_keepalive_pending_accounts) {
      if (!item || item.enabled === false || item.enabled === 0) continue;
      const id = item?.account_id ?? item?.accountId ?? item?.id;
      if (id == null) continue;
      const key = String(id);
      if (disabledIds.has(key) || seenIds.has(key)) continue;
      seenIds.add(key);
      const normalized = normalizePendingEntry(item, nowMs);
      if (normalized) result.push(normalized);
    }
    return result;
  }
  const total = toNonNegInt(selfCheck?.web_keepalive_total_count);
  const active = toNonNegInt(selfCheck?.web_keepalive_active_count);
  const pendingCount = Math.max(0, total - active);
  if (pendingCount > 0 && Array.isArray(accounts) && accounts.length > 0) {
    return derivePendingFromAccounts(accounts, pendingCount, nowMs);
  }
  return [];
}

const KNOWN_ACTIVE_KEEPALIVE_STATUSES = new Set([
  "active",
  "enabled",
  "healthy",
  "ok",
  "running",
  "ready",
  "renewed",
  "succeeded",
]);

export function buildWebKeepaliveDrilldown({
  selfCheck = null,
  selfCheckState = "ok",
  accounts = [],
  nowMs = Date.now(),
} = {}) {
  const total = toNonNegInt(selfCheck?.web_keepalive_total_count);
  const active = toNonNegInt(selfCheck?.web_keepalive_active_count);
  const countMismatch = active > total;
  const pendingCount = Math.max(0, total - active);
  const pendingList = extractPendingKeepaliveAccounts({ selfCheck, accounts, nowMs });
  const pendingById = new Map(pendingList.map((item) => [String(item.id), item]));

  const allRows = [];
  const seen = new Set();
  for (const item of pendingList) {
    const key = String(item.id);
    if (seen.has(key)) continue;
    seen.add(key);
    allRows.push(item);
  }
  for (const acc of Array.isArray(accounts) ? accounts : []) {
    if (!acc || acc.id == null || acc.enabled === false || acc.enabled === 0) continue;
    const key = String(acc.id);
    if (seen.has(key)) continue;
    seen.add(key);
    const wk = acc.web_keepalive || acc.webKeepalive || null;
    const wkStatus = String(wk?.web_keepalive_status ?? wk?.status ?? "").trim().toLowerCase();
    const webConnected = acc.apple_web_connected ?? acc.appleWebConnected;
    const lastTs = wk?.last_keepalive_at ?? wk?.last_validated_at ?? null;
    const hasConfirmedActive =
      webConnected !== false &&
      (KNOWN_ACTIVE_KEEPALIVE_STATUSES.has(wkStatus) || (Boolean(lastTs) && (!wkStatus || wkStatus === "active")));
    allRows.push({
      id: acc.id,
      name: humanizeCockpitText(acc.name, tt("未命名主号", "Unnamed Account")),
      email: String(acc.email || `#${acc.id}`).trim(),
      roleLabel: tt("网页保活", "Web Keepalive"),
      severity: hasConfirmedActive ? "ok" : "info",
      statusLabel: hasConfirmedActive ? tt("保活活跃", "Active") : tt("状态未知", "Status Unknown"),
      isProblem: false,
      requiresManualAction: false,
      reasonSummary: hasConfirmedActive
        ? tt("网页自动保活在活跃窗口内正常运行。", "Web keepalive is active and within its validation window.")
        : tt("缺少该账号的网页会话保活证据，请进入账号「网页连接」核验。", "No web keepalive evidence for this account; verify in Web Connection."),
      timestampRaw: lastTs,
      timestampKind: tt("上次保活验证", "Last validated"),
      durationText: lastTs ? formatElapsedDuration(lastTs, nowMs) : "",
      manualGuidance: [],
      detailRoute: buildWebKeepaliveAccountRoute(acc.id),
      canReadonlyVerify: true,
      capabilityKey: "icloud_web",
    });
  }

  const hasUnverifiedLegacy = pendingList.some((item) => item.reasonCode === "unverified_legacy_backend");
  const hasSampledRows = pendingList.some((item) => item.sampled);
  const effectivePendingCount = hasUnverifiedLegacy ? pendingCount : Math.max(pendingCount, pendingById.size);
  const severity =
    selfCheckState === "unavailable" || countMismatch || effectivePendingCount > 0 ? "warn" : "ok";

  return {
    mode: "web_keepalive",
    capabilityKey: "icloud_web",
    countMismatch,
    title: tt("网页自动保活状态明细", "Web Auto-Keepalive Details"),
    subtitle: tt("查看每个启用账号的网页会话保活状态与待刷新原因", "Inspect per-account web keepalive freshness and pending reasons"),
    severity,
    statusLabel:
      countMismatch
        ? tt(`计数异常（${active}/${total}）`, `Count Mismatch (${active}/${total})`)
        : total === 0
          ? tt("未启用网页保活", "Keepalive Off")
          : effectivePendingCount > 0
            ? tt(`${active}/${total} 活跃 · ${effectivePendingCount} 待刷新`, `${active}/${total} active · ${effectivePendingCount} pending`)
            : tt(`${active}/${total} 全部活跃`, `${active}/${total} Active`),
    diagnosisTone: severity,
    diagnosisTitle:
      countMismatch
        ? tt(`网页保活统计计数矛盾（活跃 ${active} 大于纳入总数 ${total}），请核验自检快照`, `Web keepalive counts inconsistent (active ${active} > total ${total})`)
        : hasUnverifiedLegacy
          ? tt(
              hasSampledRows
                ? `发现 ${effectivePendingCount} 个账号的网页自动保活待刷新（已按待刷新数抽样列出，请核对）`
                : `发现 ${effectivePendingCount} 个账号的网页自动保活待刷新（当前接口缺逐账号明细，请核对下方账号）`,
              hasSampledRows
                ? `${effectivePendingCount} Account(s) Pending Keepalive (Sampled Preview; Verify Below)`
                : `${effectivePendingCount} Account(s) Pending Keepalive (Per-Account Details Unavailable; Verify Below)`,
            )
          : effectivePendingCount > 0
            ? tt(`发现 ${effectivePendingCount} 个账号的网页自动保活待刷新`, `${effectivePendingCount} Account(s) Pending Web Keepalive Refresh`)
            : tt("所有启用账号的网页自动保活均处于活跃状态", "All Enabled Accounts Have Active Web Keepalive"),
    diagnosisBody:
      countMismatch
        ? tt(
            "后端返回的活跃保活数大于纳入保活总数，可能由并发刷新或缓存快照不一致导致，请手动刷新自检确认真实状态。",
            "Reported active keepalive count exceeds total monitored accounts. Refresh self-check to reconcile.",
          )
        : hasUnverifiedLegacy
          ? tt(
              "汇总指标显示存在待刷新账号，但当前后端未返回逐账号保活明细；下方已按待刷新数对齐展示抽样待核对账号并提供直达入口。",
              "Summary indicates pending refreshes without per-account details; sampled unverified rows aligned to pendingCount are listed below.",
            )
          : effectivePendingCount > 0
            ? tt(
                "网页自动保活仅维护后台网页会话活跃度，不阻塞核心收信。下方列出待刷新的具体账号及原因，可等待系统定时续期或直接进入对应账号分区处理。",
                "Web keepalive maintains background web sessions without blocking mail sync. Inspect pending accounts below or open their Web Connection section.",
              )
            : tt("所有启用账号均已在近期通过网页会话保活验证。", "All enabled accounts passed recent web keepalive validation."),
    summaryStats: [
      { label: tt("纳入保活", "Monitored"), value: total, tone: "info" },
      { label: tt("当前活跃", "Active"), value: active, tone: "ok" },
      { label: tt("待刷新", "Pending"), value: effectivePendingCount, tone: effectivePendingCount > 0 ? "warn" : "info" },
      { label: hasUnverifiedLegacy ? tt("待核对账号", "Unverified Rows") : tt("已定位明细", "Matched Rows"), value: pendingList.length, tone: pendingList.length > 0 ? "warn" : "info" },
    ],
    problemAccounts: pendingList,
    accounts: allRows,
    fullPageRoute: { name: "accounts" },
    fullPageLabel: tt("前往主号管理 ↗", "Accounts ↗"),
  };
}
