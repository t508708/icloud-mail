import { tt } from "../i18n/index.js";
import { CAPABILITY_META, capabilityStatusLabel, normalizeCapabilityKey } from "./capabilityNavigation.js";
import { humanizeCockpitText, humanizeMachineCode } from "./cockpitAlertSemantics.js";
import {
  classifyCapabilityAccountIssue,
  cleanReasonText,
  extractLockedOrManualErrorMeta,
  formatElapsedDuration,
  formatRemainingDays,
  formatRestrictedRetrySummary,
  isCapabilityRequiredForAccount,
  resolveRestrictedRetryContext,
} from "./serviceDrilldown.js";
import { isAccountDisabled } from "./serviceDrilldownStandby.js";
import { buildWebKeepaliveDrilldown, extractPendingKeepaliveAccounts } from "./serviceDrilldownKeepalive.js";

export { buildWebKeepaliveDrilldown };

const JOB_TYPE_LABELS = Object.freeze({
  mail_sync: ["邮件增量同步", "Incremental Mail Sync"],
  alias_sync: ["隐私邮箱目录同步", "Hide My Email Directory Sync"],
  alias_create: ["隐私邮箱创建", "Hide My Email Creation"],
  alias_delete: ["隐私邮箱删除", "Hide My Email Deletion"],
  web_keepalive: ["网页会话自动保活", "Web Session Keepalive"],
  device_refresh: ["虚拟设备凭据刷新", "Virtual Device Credential Refresh"],
  device_renew: ["受信设备证书续期", "Trusted Device Cert Renewal"],
  aps_connect: ["APS 推送长连维护", "APS Push Connection"],
  gsa_refresh: ["原生认证令牌续签", "Native Auth Token Renewal"],
  store_refresh: ["App Store 会话保活", "App Store Session Refresh"],
  family_sync: ["家庭共享成员同步", "Family Sharing Sync"],
  pool_refresh: ["邮箱池库存补充", "Mailbox Pool Replenish"],
  pool_retire: ["邮箱池过期回收", "Mailbox Pool Retirement"],
  archive_gc: ["邮件归档清理", "Archive Cleanup"],
  readiness_reconcile: ["账号就绪态核对", "Account Readiness Reconcile"],
});

const INFRA_CHECK_META = Object.freeze({
  database: { zh: "主数据库连接", en: "Primary Database", to: { name: "observability" } },
  runtime: { zh: "运行时引擎", en: "Runtime Engine", to: { name: "tasks", query: { focus: "scheduler" } } },
  runtime_storage: { zh: "运行时状态库", en: "Runtime Storage", to: { name: "observability" } },
  keyring: { zh: "加密密钥环", en: "Encryption Keyring", to: { name: "security", query: { tab: "keyring" } } },
  scheduler: { zh: "后台任务调度器", en: "Job Scheduler", to: { name: "tasks", query: { focus: "scheduler" } } },
  sidecar: { zh: "虚拟设备计算节点", en: "Virtual Device Sidecar", to: { name: "devices" } },
  sla: { zh: "24 小时收信 SLA", en: "24h Mail SLA", to: { name: "observability" } },
  challenges: { zh: "待办二次验证", en: "Pending Verifications", to: { name: "approvals", query: { status: "pending" } } },
  account_leases: { zh: "账号租约状态", en: "Account Leases", to: { name: "tasks", query: { focus: "scheduler" } } },
  apple_capabilities: { zh: "Apple 协议能力汇总", en: "Apple Capability Summary", to: { name: "accounts" } },
  required_capabilities: { zh: "核心收件能力", en: "Required Mail Capabilities", to: { name: "accounts", query: { health: "auth_invalid" } } },
  standby: { zh: "冷备通道汇总", en: "Standby Channels", to: { name: "accounts" } },
});

function toNonNegInt(value) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
}

function parseStrictBool(value) {
  if (typeof value === "boolean") return value;
  if (typeof value === "number") return value === 1;
  if (typeof value === "string") {
    const lower = value.trim().toLowerCase();
    return lower === "true" || lower === "1" || lower === "yes" || lower === "healthy" || lower === "ok";
  }
  return false;
}

export function buildApsTelemetryDrilldown({
  metrics = {},
  accounts = [],
  expiringAccounts = [],
  attentionAccounts = [],
  nowMs = Date.now(),
} = {}) {
  const aps = metrics?.aps || {};
  const connected = toNonNegInt(aps.connected);
  const disconnected = toNonNegInt(aps.disconnected);
  const errorCount = toNonNegInt(aps.error);
  const expiringSoon = toNonNegInt(aps.expiring_soon);

  const expiringMap = new Map();
  for (const acc of Array.isArray(expiringAccounts) ? expiringAccounts : []) {
    if (acc?.id != null && !isAccountDisabled(acc)) expiringMap.set(String(acc.id), acc);
  }

  const attentionById = new Map();
  for (const att of Array.isArray(attentionAccounts) ? attentionAccounts : []) {
    if (att?.id != null && !isAccountDisabled(att)) attentionById.set(String(att.id), att);
  }

  const mergedById = new Map();
  for (const acc of [...(Array.isArray(accounts) ? accounts : []), ...(Array.isArray(expiringAccounts) ? expiringAccounts : [])]) {
    if (acc?.id == null || isAccountDisabled(acc)) continue;
    const idKey = String(acc.id);
    mergedById.set(idKey, { ...(mergedById.get(idKey) || {}), ...acc });
  }

  const rows = [];
  for (const acc of mergedById.values()) {
    if (isAccountDisabled(acc)) continue;
    const base = classifyCapabilityAccountIssue(acc, { key: "device_aps" }, { nowMs, attentionById });
    const isExpiring = expiringMap.has(String(acc.id));
    const expiresAt = acc.credentialExpiresAt || expiringMap.get(String(acc.id))?.credentialExpiresAt || null;
    if (isExpiring && !base.isProblem) {
      const remain = formatRemainingDays(expiresAt, nowMs);
      rows.push({
        ...base,
        issueKind: "aps_cert_expiring",
        isProblem: true,
        severity: "warn",
        priority: 14,
        statusLabel: remain ? tt(`证书临期（${remain}）`, `Cert Expiring (${remain})`) : tt("证书 30 天内临期", "Cert Expiring Soon"),
        reasonSummary: tt(
          "该账号绑定的虚拟设备 APS 推送证书将在 30 天内到期，到期前需续期以防推送断连。",
          "Virtual device APS push certificate expires within 30 days. Renew before expiry to keep push online.",
        ),
        manualGuidance: [
          tt("点击「设备诊断 ↗」或「进入账号分区」检查虚拟设备状态并触发凭据续期。", "Open Device Diagnostics or Account Details to renew device credentials."),
        ],
        timestampRaw: expiresAt || base.timestampRaw,
        timestampKind: expiresAt ? tt("证书到期", "Cert expires") : base.timestampKind,
        durationText: expiresAt ? formatRemainingDays(expiresAt, nowMs) : base.durationText,
      });
    } else if (isExpiring && base.isProblem) {
      const remain = formatRemainingDays(expiresAt, nowMs);
      rows.push({
        ...base,
        statusLabel: `${base.statusLabel} · ${remain || tt("证书临期", "Expiring")}`,
      });
    } else {
      rows.push(base);
    }
  }

  rows.sort((a, b) => a.priority - b.priority || String(a.email).localeCompare(String(b.email)));
  const problemAccounts = rows.filter((r) => r.isProblem);
  const healthyAccounts = rows.filter((r) => !r.isProblem);

  const severity = errorCount > 0 || problemAccounts.some((r) => r.severity === "err")
    ? "err"
    : expiringSoon > 0 || disconnected > 0 || problemAccounts.length > 0
      ? "warn"
      : "ok";

  return {
    mode: "telemetry_aps",
    title: tt("设备推送连接（APS）", "Device Push (APS)"),
    subtitle: tt("虚拟 Mac 推送长连接与证书有效期明细", "Virtual Mac push connections & certificate expiry"),
    severity,
    statusLabel:
      errorCount > 0
        ? tt(`${errorCount} 异常`, `${errorCount} error`)
        : expiringSoon > 0
          ? tt(`${connected} 在线 · ${expiringSoon} 临期`, `${connected} online · ${expiringSoon} expiring`)
          : disconnected > 0
            ? tt(`${connected} 在线 · ${disconnected} 离线`, `${connected} online · ${disconnected} offline`)
            : tt(`${connected} 在线`, `${connected} online`),
    diagnosisTone: severity,
    diagnosisTitle:
      errorCount > 0
        ? tt(`检测到 ${errorCount} 个推送连接异常`, `${errorCount} Push Connection Error(s)`)
        : expiringSoon > 0
          ? tt(`${expiringSoon} 个设备证书将在 30 天内到期`, `${expiringSoon} Device Cert(s) Expiring Within 30d`)
          : disconnected > 0
            ? tt(`检测到 ${disconnected} 个推送连接离线`, `${disconnected} Push Connection(s) Offline`)
            : tt(`设备推送在线 ${connected} 路，当前稳定`, `${connected} Push Connection(s) Online`),
    diagnosisBody:
      problemAccounts.length > 0
        ? tt(
            `已关联出 ${problemAccounts.length} 个异常、未就绪或证书临期的账号，可直接进入设备诊断或账号 APS 分区处理。`,
            `Matched ${problemAccounts.length} account(s) with errors, unready state, or expiring certs.`,
          )
        : errorCount > 0 || expiringSoon > 0 || disconnected > 0
          ? tt(
              "后端指标提示存在推送异常、离线或临期，但当前账号列表未匹配到明细（可能受权限范围或快照延迟影响），请前往受信设备台排查。",
              "Metrics indicate push errors, offline links, or expiring certs, but no matching accounts were returned. Check Trusted Devices.",
            )
          : tt("所有已配置的虚拟 Mac 推送通道与证书均在有效期内。", "All configured virtual Mac push channels and certificates are healthy."),
    summaryStats: [
      { label: tt("在线", "Online"), value: connected, tone: "ok" },
      { label: tt("离线", "Offline"), value: disconnected, tone: disconnected > 0 ? "warn" : "info" },
      { label: tt("异常", "Error"), value: errorCount, tone: errorCount > 0 ? "err" : "info" },
      { label: tt("30天临期", "Expiring 30d"), value: expiringSoon, tone: expiringSoon > 0 ? "warn" : "info" },
    ],
    accounts: rows,
    problemAccounts,
    healthyAccounts,
    fullPageRoute:
      errorCount > 0
        ? { name: "devices", query: { filter: "broken", action: "open_doctor" } }
        : expiringSoon > 0
          ? { name: "devices", query: { filter: "expiring" } }
          : { name: "devices" },
    fullPageLabel: tt("前往受信设备台 ↗", "Trusted Devices ↗"),
  };
}

export function buildJobsTelemetryDrilldown({ metrics = {}, batchJobs = [] } = {}) {
  const jobs = metrics?.jobs || {};
  const running = toNonNegInt(jobs.running);
  const pending = toNonNegInt(jobs.pending);
  const queuedDue = toNonNegInt(jobs.queued_due ?? jobs.due_pending);
  const scheduled =
    jobs.scheduled_periodic != null
      ? toNonNegInt(jobs.scheduled_periodic)
      : jobs.scheduled != null
        ? toNonNegInt(jobs.scheduled)
        : Math.max(0, pending - queuedDue);
  const failed = toNonNegInt(jobs.failed ?? jobs.error);

  const rawByType = metrics?.jobs_by_type && typeof metrics.jobs_by_type === "object" ? metrics.jobs_by_type : {};
  const jobTypeRows = Object.entries(rawByType)
    .map(([rawKey, stateCounts]) => {
      const counts = stateCounts && typeof stateCounts === "object" ? stateCounts : {};
      const runN = toNonNegInt(counts.running);
      const pendN = toNonNegInt(counts.pending) + toNonNegInt(counts.queued);
      const retryN = toNonNegInt(counts.retrying) + toNonNegInt(counts.backoff);
      const failN = toNonNegInt(counts.failed) + toNonNegInt(counts.error) + toNonNegInt(counts.dead_letter);
      const total = runN + pendN + retryN + failN;
      const pair = JOB_TYPE_LABELS[rawKey];
      const label = pair ? tt(pair[0], pair[1]) : humanizeMachineCode(rawKey, rawKey);
      return {
        key: rawKey,
        label,
        running: runN,
        pending: pendN,
        retrying: retryN,
        failed: failN,
        total,
        severity: failN > 0 ? "err" : retryN > 0 ? "warn" : runN > 0 ? "ok" : "info",
      };
    })
    .filter((item) => item.total > 0)
    .sort((a, b) => (b.failed - a.failed) || (b.retrying - a.retrying) || (b.running - a.running) || (b.total - a.total));

  const recentBatchJobs = (Array.isArray(batchJobs) ? batchJobs : []).slice(0, 8).map((job) => {
    const st = String(job?.status || "").trim().toLowerCase();
    return {
      id: job?.id,
      kindLabel: humanizeMachineCode(job?.kind || job?.type || "batch", tt("批量任务", "Batch Job")),
      status: st,
      statusLabel: humanizeMachineCode(st || "pending", tt("执行中", "Running")),
      severity: ["failed", "error"].includes(st) ? "err" : ["running", "pending", "paused"].includes(st) ? "warn" : "ok",
      completed: toNonNegInt(job?.completed_items ?? job?.completedItems ?? job?.succeeded_count),
      failed: toNonNegInt(job?.failed_items ?? job?.failedItems ?? job?.failed_count),
      total: toNonNegInt(job?.total_items ?? job?.totalItems ?? job?.total_count),
      updatedAt: job?.updated_at || job?.updatedAt || job?.created_at || job?.createdAt || null,
    };
  });

  const hasFailures = failed > 0 || jobTypeRows.some((r) => r.failed > 0) || recentBatchJobs.some((j) => j.severity === "err");
  const severity = hasFailures ? "err" : queuedDue > 0 || jobTypeRows.some((r) => r.retrying > 0) ? "warn" : "ok";

  return {
    mode: "telemetry_jobs",
    title: tt("后台任务与调度队列", "Background Jobs & Scheduler"),
    subtitle: tt("系统周期任务、排队作业与最近批量任务明细", "Periodic tasks, queued jobs, and recent batch jobs"),
    severity,
    statusLabel:
      hasFailures
        ? tt("存在失败任务", "Failed Jobs")
        : queuedDue > 0
          ? tt(`${running} 运行 / ${queuedDue} 排队`, `${running} running / ${queuedDue} queued`)
          : tt(`${running} 运行 / ${scheduled} 定时`, `${running} running / ${scheduled} scheduled`),
    diagnosisTone: severity,
    diagnosisTitle: hasFailures
      ? tt("后台队列存在失败任务，建议核查任务中心与运行日志", "Background Queue Has Failed Jobs")
      : queuedDue > 0
        ? tt(`当前有 ${queuedDue} 项到期任务排队等待执行`, `${queuedDue} Due Job(s) Queued`)
        : tt(`调度器运转正常（${running} 运行 / ${scheduled} 定时待机）`, `Scheduler Healthy (${running} running / ${scheduled} scheduled)`),
    diagnosisBody: tt(
      "说明：后端 /system/metrics 的调度指标按任务类型聚合统计，不包含逐账号队列明细；若需追踪单账号执行记录，请点击下方入口前往「任务中心」或「运行日志」。",
      "Note: /system/metrics aggregates scheduler counts by job type without per-account rows. Open Batch Tasks or Runtime Logs to trace individual accounts.",
    ),
    summaryStats: [
      { label: tt("运行中", "Running"), value: running, tone: "ok" },
      { label: tt("到期排队", "Due Queued"), value: queuedDue, tone: queuedDue > 0 ? "warn" : "info" },
      { label: tt("定时待机", "Scheduled"), value: scheduled, tone: "info" },
      { label: tt("失败", "Failed"), value: failed, tone: failed > 0 ? "err" : "info" },
    ],
    jobTypeRows,
    recentBatchJobs,
    fullPageRoute: { name: "tasks", query: { focus: "scheduler" } },
    fullPageLabel: tt("前往任务中心 ↗", "Batch Tasks ↗"),
    secondaryRoute: { name: "records", query: { tab: "runtime" } },
    secondaryLabel: tt("查看运行日志 ↗", "Runtime Logs ↗"),
  };
}

export function buildNodesTelemetryDrilldown({ metrics = {}, egressItems = [], accounts = [] } = {}) {
  const rawNodes = metrics?.sidecar_nodes;
  const nodeList = Array.isArray(rawNodes) ? rawNodes : rawNodes && typeof rawNodes === "object" ? Object.values(rawNodes) : [];
  const openCircuits = toNonNegInt(metrics?.egress_open_circuits);

  const nodes = nodeList.map((n, idx) => {
    const healthy = parseStrictBool(n?.healthy);
    const activeWorkers = toNonNegInt(n?.adi_workers_active ?? n?.workers_active ?? n?.diagnostics?.adi_workers_active);
    const maxWorkers = toNonNegInt(n?.adi_workers_max ?? n?.workers_max ?? n?.diagnostics?.adi_workers_max);
    const timeouts = toNonNegInt(n?.timeouts_total ?? n?.diagnostics?.timeouts_total);
    const evictions = toNonNegInt(n?.evictions_total ?? n?.diagnostics?.evictions_total);
    const errorText = String(n?.error || n?.last_error || n?.message || "").trim();
    return {
      name: String(n?.node || n?.name || `node-${idx + 1}`).trim(),
      healthy,
      severity: healthy ? "ok" : "err",
      statusLabel: healthy ? tt("健康在线", "Healthy") : tt("节点异常", "Unhealthy"),
      activeWorkers,
      maxWorkers,
      timeouts,
      evictions,
      errorText: errorText ? humanizeCockpitText(errorText, errorText) : "",
    };
  });

  const egressRows = (Array.isArray(egressItems) ? egressItems : []).map((item, idx) => {
    const rawState = String(item?.state ?? item?.status ?? "").trim().toLowerCase();
    const isClosed = rawState === "closed" || rawState === "ok" || rawState === "healthy";
    const isOpen = rawState === "open";
    const isHalfOpen = rawState === "half_open" || rawState === "degraded";
    const state = rawState || "unknown";
    return {
      key: String(item?.egress || item?.endpoint || item?.key || item?.name || `egress-${idx + 1}`).trim(),
      state,
      severity: isOpen ? "err" : isClosed ? "ok" : "warn",
      statusLabel: isOpen
        ? tt("已熔断", "Circuit Open")
        : isHalfOpen
          ? tt("半开探测", "Half-Open")
          : isClosed
            ? tt("通路正常", "Closed")
            : rawState
              ? tt(`状态未知（${rawState}）`, `Unknown (${rawState})`)
              : tt("状态未知", "Unknown"),
      failures: toNonNegInt(item?.consecutive_failures ?? item?.failures ?? item?.error_count),
      openUntil: item?.open_until || item?.cooldown_until || item?.next_retry_at || null,
      lastError: item?.last_error ? humanizeCockpitText(item.last_error, "") : "",
    };
  });
  egressRows.sort((a, b) => (a.severity === "err" ? -1 : b.severity === "err" ? 1 : 0));

  const proxyAccounts = (Array.isArray(accounts) ? accounts : [])
    .filter((acc) => !isAccountDisabled(acc) && acc?.proxy?.enabled)
    .map((acc) => ({
      id: acc.id,
      name: humanizeCockpitText(acc.name, tt("未命名主号", "Unnamed Account")),
      email: String(acc.email || `#${acc.id}`).trim(),
      detailRoute: { name: "account-edit", params: { id: acc.id }, query: { focus: "proxy" } },
    }));

  const unhealthyNodes = nodes.filter((n) => !n.healthy).length;
  const noNodesReported = nodes.length === 0;
  const openEgressCount = Math.max(openCircuits, egressRows.filter((e) => e.severity === "err").length);
  const hasWarnEgress = egressRows.some((e) => e.severity === "warn");
  const severity =
    unhealthyNodes > 0 || openEgressCount > 0
      ? "err"
      : noNodesReported || hasWarnEgress
        ? "warn"
        : "ok";

  return {
    mode: "telemetry_nodes",
    title: tt("设备节点与代理出口", "Device Nodes & Egress Health"),
    subtitle: tt("虚拟设备 Sidecar 节点诊断与出口熔断器状态", "Virtual device sidecar diagnostics & egress circuits"),
    severity,
    statusLabel:
      severity === "err"
        ? tt(`${unhealthyNodes} 节点异常 · ${openEgressCount} 熔断`, `${unhealthyNodes} node err · ${openEgressCount} open`)
        : noNodesReported
          ? tt("暂无节点上报", "No Nodes Reported")
          : hasWarnEgress
            ? tt(`${nodes.length - unhealthyNodes}/${nodes.length} 节点 · 出口待核验`, `${nodes.length - unhealthyNodes}/${nodes.length} nodes · egress warn`)
            : tt(`${nodes.length - unhealthyNodes}/${nodes.length} 节点正常`, `${nodes.length - unhealthyNodes}/${nodes.length} healthy`),
    diagnosisTone: severity,
    diagnosisTitle:
      unhealthyNodes > 0
        ? tt(`有 ${unhealthyNodes} 个设备计算节点异常，可能影响原生登录与推送`, `${unhealthyNodes} Device Node(s) Unhealthy`)
        : openEgressCount > 0
          ? tt(`有 ${openEgressCount} 个代理出口触发熔断保护`, `${openEgressCount} Egress Circuit(s) Open`)
          : noNodesReported
            ? tt("未上报任何设备计算节点，暂无法确认节点健康", "No Device Nodes Reported; Health Unverified")
            : hasWarnEgress
              ? tt("部分代理出口处于半开探测或未知状态，请关注", "Some Egress Circuits Are Half-Open or Unknown")
              : tt("所有设备计算节点与出口链路正常", "All Device Nodes & Egress Healthy"),
    diagnosisBody:
      openEgressCount > 0
        ? tt(
            "出口熔断通常由代理节点超时、IP 被 Apple 限流或证书错误触发。后端出口健康接口不直接返回绑定的单账号列表，下方列出所有已启用代理的账号供核查。",
            "Open circuits usually indicate proxy timeouts or upstream rate limits. Egress health does not map individual accounts directly; proxy-enabled accounts are listed below.",
          )
        : tt("点击下方入口可进入「运行监测」查看完整延迟曲线与出口配置。", "Open Monitoring for full latency metrics and egress details."),
    summaryStats: [
      { label: tt("正常节点", "Healthy Nodes"), value: nodes.length - unhealthyNodes, tone: "ok" },
      { label: tt("异常节点", "Unhealthy"), value: unhealthyNodes, tone: unhealthyNodes > 0 ? "err" : "info" },
      { label: tt("熔断出口", "Open Circuits"), value: openEgressCount, tone: openEgressCount > 0 ? "err" : "info" },
      { label: tt("启用代理账号", "Proxy Accounts"), value: proxyAccounts.length, tone: "info" },
    ],
    nodes,
    egressRows,
    proxyAccounts,
    fullPageRoute: { name: "observability", query: openEgressCount > 0 ? { tab: "egress" } : undefined },
    fullPageLabel: tt("前往运行监测 ↗", "Monitoring ↗"),
  };
}

export function buildHealthOverviewDrilldown({
  selfCheck = null,
  selfCheckState = "ok",
  tiles = [],
  attentionAccounts = [],
  accounts = [],
} = {}) {
  const infraRaw = Array.isArray(selfCheck?.local_infrastructure) ? selfCheck.local_infrastructure : [];
  const infraChecks = infraRaw.map((item, idx) => {
    const rawName = String(item?.name || item?.key || `check-${idx}`).trim();
    const baseKey = rawName.startsWith("sidecar:") ? "sidecar" : rawName;
    const meta = INFRA_CHECK_META[baseKey] || null;
    const status = String(item?.status || "unknown").trim().toLowerCase();
    const ok = ["healthy", "ok", "pass", "ready"].includes(status);
    const err = ["unhealthy", "error", "failed", "broken", "action_required"].includes(status);
    return {
      key: rawName,
      label: rawName.startsWith("sidecar:")
        ? `${tt("设备节点", "Sidecar")} (${rawName.slice(8)})`
        : meta
          ? tt(meta.zh, meta.en)
          : humanizeMachineCode(rawName, rawName),
      status,
      statusLabel: ok ? tt("正常", "Healthy") : err ? tt("异常", "Unhealthy") : tt("降级/关注", "Degraded"),
      severity: ok ? "ok" : err ? "err" : "warn",
      detail: humanizeCockpitText(item?.detail || item?.message || "", ""),
      to: meta?.to || { name: "observability" },
    };
  });

  const keepaliveTotal = toNonNegInt(selfCheck?.web_keepalive_total_count);
  const keepaliveActive = toNonNegInt(selfCheck?.web_keepalive_active_count);
  const keepaliveStatus = String(selfCheck?.web_keepalive_status || "disabled").trim().toLowerCase();
  const keepalivePendingCount = Math.max(0, keepaliveTotal - keepaliveActive);
  const keepalivePendingAccounts = extractPendingKeepaliveAccounts({ selfCheck, accounts });

  const issueTiles = (Array.isArray(tiles) ? tiles : []).filter(
    (t) => t && (t.broken > 0 || t.recovering > 0 || t.standbyDegraded || t.companionStandbyDegraded),
  );
  const abnormalInfra = infraChecks.filter((c) => c.severity !== "ok");
  const attList = (Array.isArray(attentionAccounts) ? attentionAccounts : []).filter((item) => !isAccountDisabled(item));

  const hasErr =
    abnormalInfra.some((c) => c.severity === "err") ||
    issueTiles.some((t) => t.severity === "err") ||
    attList.length > 0;
  const hasWarn =
    abnormalInfra.length > 0 ||
    issueTiles.length > 0 ||
    selfCheckState !== "ok" ||
    keepalivePendingCount > 0;

  const severity = hasErr ? "err" : hasWarn ? "warn" : "ok";

  return {
    mode: "health_overview",
    title: tt("服务与连接状态自检总览", "Service & Self-Check Overview"),
    subtitle: tt("汇总全部协议通道、冷备保活与基础设施检查结果，点击问题项可继续定位具体账号", "All capabilities, standby keepalive, and infrastructure checks"),
    severity,
    statusLabel:
      selfCheckState === "unavailable"
        ? tt("自检暂不可用", "Self-check Unavailable")
        : hasErr
          ? tt("存在异常需处理", "Issues Detected")
          : hasWarn
            ? tt("核心正常 · 含冷备/预警项", "Core OK · Warnings")
            : tt("全部健康", "All Healthy"),
    diagnosisTone: severity,
    diagnosisTitle:
      issueTiles.length > 0
        ? tt(`发现 ${issueTiles.length} 个通道存在异常或冷备失活，点击下方通道立即定位具体账号`, `${issueTiles.length} Channel(s) Need Inspection`)
        : abnormalInfra.length > 0
          ? tt(`发现 ${abnormalInfra.length} 项基础设施自检预警`, `${abnormalInfra.length} Infrastructure Warning(s)`)
          : keepalivePendingCount > 0
            ? tt(`核心通道正常，但有 ${keepalivePendingCount} 个账号的网页自动保活待刷新`, `Core OK · ${keepalivePendingCount} Account(s) Pending Web Keepalive`)
            : selfCheckState === "unavailable"
              ? tt("系统自检接口暂不可用，请稍后刷新核验", "Self-check endpoint is temporarily unavailable")
              : tt("所有核心协议通道与基础设施自检通过", "All Core Channels & Infrastructure Healthy"),
    diagnosisBody:
      issueTiles.some((t) => t.standbyDegraded && !t.broken)
        ? tt(
            "提示：「冷备失活」指非核心网页/按需通道超过 72 小时未确认或会话退避，不影响收信；点击下方对应通道即可查看具体是哪几个账号以及处理建议。",
            "Tip: Standby inactive means an optional channel has not been confirmed for >72h or is backing off. Click any channel below to inspect affected accounts.",
          )
        : keepalivePendingCount > 0
          ? tt(
              "提示：「网页自动保活待刷新」属于后台网页会话续期预警，不阻塞核心收信；点击上方保活徽标或下方待刷新账号列表即可定位具体账号与刷新状态。",
              "Tip: Pending web keepalive is a background web-session refresh notice and does not block mail reception. Click the keepalive badge or pending rows below to inspect affected accounts.",
            )
          : tt(
              "点击任意异常通道即可直接展开受影响账号列表与一键直达入口。",
              "Select any channel below to list affected accounts and direct repair shortcuts.",
            ),
    keepaliveSummary: {
      enabled: keepaliveTotal > 0,
      active: keepaliveActive,
      total: keepaliveTotal,
      pendingCount: keepalivePendingCount,
      pendingAccounts: keepalivePendingAccounts,
      clickable: keepaliveTotal > 0,
      status: keepaliveStatus,
      label:
        keepaliveTotal === 0
          ? tt("未开启网页自动保活", "Web Keepalive Off")
          : keepalivePendingCount === 0
            ? tt(`网页自动保活 ${keepaliveActive}/${keepaliveTotal} 活跃`, `Web Keepalive ${keepaliveActive}/${keepaliveTotal} Active`)
            : tt(`网页自动保活 ${keepaliveActive}/${keepaliveTotal}（${keepalivePendingCount} 待刷新）`, `Web Keepalive ${keepaliveActive}/${keepaliveTotal} (${keepalivePendingCount} pending)`),
      severity: keepaliveTotal === 0 ? "info" : keepalivePendingCount === 0 ? "ok" : "warn",
    },
    issueTiles,
    allTiles: Array.isArray(tiles) ? tiles : [],
    infraChecks,
    attentionAccounts: attList,
    fullPageRoute: { name: "observability" },
    fullPageLabel: tt("前往运行监测 ↗", "Monitoring ↗"),
  };
}

const LIVE_OK_STATUSES = new Set(["ready", "authenticated", "healthy", "standby_ready"]);
const LIVE_RECOVERING_STATUSES = new Set(["refreshing", "backoff", "connecting"]);
const LIVE_BROKEN_STATUSES = new Set(["action_required", "revoked", "failed", "error", "expired", "degraded"]);
// Store / iCloud+ are on-demand: an expired session auto-renews when used, so it is never a hard error.
const LIVE_HARD_BIZ_STATUSES = new Set(["action_required", "revoked", "failed", "error"]);
const ON_DEMAND_BIZ_CAPS = new Set(["store", "icloud_plus"]);

function isRelevantLiveRepair(step, accountRole) {
  if (!isActionableRepair(step)) return false;
  const stepCap = normalizeCapabilityKey(step.capability) || String(step.capability || "").trim().toLowerCase();
  if (!ON_DEMAND_BIZ_CAPS.has(stepCap)) return true;
  if (accountRole === "member") return false;
  const stepStatus = String(step.status || "").trim().toLowerCase();
  return repairSeverity(step) === "error" || LIVE_HARD_BIZ_STATUSES.has(stepStatus);
}

function repairSeverity(step) {
  return String(step?.severity || "").trim().toLowerCase();
}

function isActionableRepair(step) {
  const sev = repairSeverity(step);
  return sev === "error" || sev === "warning";
}

function formatRepairStep(step) {
  const title = humanizeCockpitText(step?.title, "");
  const desc = humanizeCockpitText(step?.description, "");
  if (title && desc && title !== desc) return `${title}：${desc}`;
  return desc || title || "";
}

function findMatchingRepairs(repairPlan, capKey) {
  if (!capKey || !Array.isArray(repairPlan)) return [];
  const exact = [];
  const related = [];
  for (const step of repairPlan) {
    if (!step || typeof step !== "object") continue;
    const stepCap = normalizeCapabilityKey(step.capability) || String(step.capability || "").trim().toLowerCase();
    const restores = Array.isArray(step.restores)
      ? step.restores.map((r) => normalizeCapabilityKey(r) || String(r || "").trim().toLowerCase())
      : [];
    if (stepCap === capKey) exact.push(step);
    else if (restores.includes(capKey)) related.push(step);
  }
  return [...exact, ...related];
}

function capDisplayLabel(capKey) {
  return CAPABILITY_META[capKey]?.label || capKey || tt("该通道", "Channel");
}

/**
 * Derive live readiness status, concrete reason, and suggested repair steps from
 * the canonical normalized payload of getAccountReadiness (capabilities + repairPlan + lifecycleState).
 */
export function summarizeAccountLiveReadiness(
  readiness,
  { capabilityKey = "", account = null, autoLogin = null, nowMs = Date.now() } = {},
) {
  if (!readiness || typeof readiness !== "object") {
    return {
      ok: false,
      severity: "warn",
      status: "unknown",
      badgeLabel: tt("实时核验：数据异常", "Live Check: Invalid"),
      text: tt("接口未返回有效的就绪状态数据", "Readiness endpoint returned invalid payload"),
      actionHint: "",
      steps: [],
    };
  }

  const lifecycleState = String(readiness.lifecycleState || "").trim().toLowerCase();
  if (isAccountDisabled(account) || readiness.enabled === false || readiness.enabled === 0 || lifecycleState === "suspended") {
    return {
      ok: true,
      severity: "info",
      status: "suspended",
      badgeLabel: tt("实时核验：已停用", "Live Check: Disabled"),
      text: tt("账号已停用，已暂停保活与异常检测", "Account disabled; keepalive and alerts paused"),
      actionHint: "",
      steps: [],
    };
  }

  const accountRole = String(
    account?.accountRole || account?.account_role || readiness.accountRole || readiness.account_role || "",
  )
    .trim()
    .toLowerCase();
  const capKey = normalizeCapabilityKey(capabilityKey);
  const caps = readiness.capabilities && typeof readiness.capabilities === "object" ? readiness.capabilities : {};
  const repairPlan = Array.isArray(readiness.repairPlan) ? readiness.repairPlan : [];
  const actionableRepairs = repairPlan.filter((s) => isRelevantLiveRepair(s, accountRole));

  if (capKey && caps[capKey] && typeof caps[capKey] === "object") {
    const cap = caps[capKey];
    const status = String(cap.status || "not_configured").trim().toLowerCase();
    const label = capDisplayLabel(capKey);
    const matchedRepairs = findMatchingRepairs(repairPlan, capKey);
    const matchedActionable = matchedRepairs.filter((s) => isRelevantLiveRepair(s, accountRole));
    const otherActionable = actionableRepairs.filter((s) => !matchedActionable.includes(s));
    const isOnDemandBiz = ON_DEMAND_BIZ_CAPS.has(capKey);
    if (isOnDemandBiz && accountRole === "member") {
      return {
        ok: true,
        severity: "info",
        status: "not_applicable",
        badgeLabel: tt("实时核验：子号无需", "Live Check: N/A (Member)"),
        text: tt("子号不单独开启商店订阅/购买通道，无阻塞异常", "Member accounts do not enable Store/iCloud+ purchase directly"),
        actionHint: "",
        steps: [],
      };
    }
    if (isOnDemandBiz && !LIVE_OK_STATUSES.has(status) && !LIVE_HARD_BIZ_STATUSES.has(status)) {
      return {
        ok: true,
        severity: "info",
        status: status || "standby",
        badgeLabel: tt("实时核验：按需待命", "Live Check: On Demand"),
        text: tt(`${label}为仅主号按需通道，空闲时保持待命，无阻塞异常`, `${label} is an on-demand primary channel and remains idle cleanly`),
        actionHint: "",
        steps: [],
      };
    }
    const required = isCapabilityRequiredForAccount(capKey, {
      ...(account || {}),
      receiveMode: readiness.receiveMode || account?.receiveMode,
    });

    if (LIVE_OK_STATUSES.has(status) && matchedActionable.length === 0) {
      const confirmed = cap.lastSuccessAt ? formatElapsedDuration(cap.lastSuccessAt, nowMs) : "";
      let text = confirmed
        ? tt(`${label}已就绪（最近确认：${confirmed}）`, `${label} ready (confirmed ${confirmed})`)
        : tt(`${label}实时核验通过（已就绪）`, `${label} live readiness check passed`);
      if (otherActionable.length > 0) {
        const names = otherActionable
          .slice(0, 2)
          .map((s) => humanizeCockpitText(s.title || capDisplayLabel(normalizeCapabilityKey(s.capability) || s.capability), ""))
          .filter(Boolean)
          .join("、");
        text += names
          ? tt(`；账号其余通道另有 ${otherActionable.length} 项待处理（${names}）`, `; ${otherActionable.length} other account issue(s): ${names}`)
          : tt(`；账号其余通道另有 ${otherActionable.length} 项待处理`, `; ${otherActionable.length} other account issue(s)`);
      }
      return {
        ok: true,
        severity: "ok",
        status,
        badgeLabel: tt("实时核验：已就绪", "Live Check: Ready"),
        text,
        actionHint: "",
        steps: [],
      };
    }

    if (status === "standby" && !required && matchedActionable.length === 0) {
      return {
        ok: true,
        severity: "info",
        status,
        badgeLabel: tt("实时核验：按需冷备", "Live Check: Standby"),
        text: tt(`${label}处于按需冷备待命态，不影响核心收信`, `${label} is in on-demand standby; core mail is unaffected`),
        actionHint: "",
        steps: [],
      };
    }

    if (status === "not_configured" && !required && matchedActionable.length === 0) {
      const infoStep = matchedRepairs[0] ? formatRepairStep(matchedRepairs[0]) : "";
      return {
        ok: true,
        severity: "info",
        status,
        badgeLabel: tt("实时核验：未启用", "Live Check: Not Enabled"),
        text: tt(`${label}未启用（按需可选），无阻塞异常`, `${label} is optional and not enabled`),
        actionHint: infoStep ? tt(`如需启用：${infoStep}`, `Optional setup: ${infoStep}`) : "",
        steps: infoStep ? [infoStep] : [],
      };
    }

    const errorMeta = extractLockedOrManualErrorMeta(cap.lastErrorCode, cap.lastErrorMessage);
    const isSignInRestricted = errorMeta?.kind === "signin_restricted";
    const restrictedSummary = isSignInRestricted
      ? formatRestrictedRetrySummary(
          errorMeta.summary,
          resolveRestrictedRetryContext({
            focus: cap,
            account,
            readiness,
            capabilityKey: capKey,
            autoLogin,
            nowMs,
          }),
          nowMs,
        )
      : "";

    if (LIVE_RECOVERING_STATUSES.has(status)) {
      const reason = isSignInRestricted
        ? restrictedSummary
        : cleanReasonText(
            cap.lastErrorCode,
            cap.lastErrorMessage,
            status === "backoff"
              ? tt(`${label}触发限流退避，等待自动重试`, `${label} is backing off before retry`)
              : tt(`${label}正在自动刷新/连接中`, `${label} is refreshing/connecting`),
          );
      const steps = isSignInRestricted && errorMeta?.steps?.length
        ? errorMeta.steps
        : matchedActionable.map(formatRepairStep).filter(Boolean);
      return {
        ok: false,
        severity: "warn",
        status,
        badgeLabel: isSignInRestricted
          ? tt("实时核验：临时受限", "Live Check: Restricted")
          : status === "backoff"
            ? tt("实时核验：退避重试", "Live Check: Backoff")
            : tt("实时核验：刷新中", "Live Check: Refreshing"),
        text: reason,
        actionHint: steps[0]
          ? tt(`建议步骤：${steps[0]}`, `Suggested step: ${steps[0]}`)
          : tt("建议稍候再次核验，若持续无恢复请进入账号分区排查", "Wait briefly and re-check, or inspect Account Details"),
        steps,
      };
    }

    const hmeMsg =
      capKey === "account_web" || capKey === "icloud_web"
        ? String(readiness?.hmeConnection?.requiredAction?.message || "").trim()
        : "";
    const primaryRepair = matchedActionable[0] || matchedRepairs[0] || null;
    const fallbackReason = hmeMsg
      ? humanizeCockpitText(hmeMsg, "")
      : primaryRepair
        ? formatRepairStep(primaryRepair)
        : status === "not_configured"
          ? tt(`${label}为当前收信模式必选通道，尚未完成配置`, `${label} is required by current receive mode and not configured`)
          : tt(`${label}当前状态：${capabilityStatusLabel(status)}`, `${label} status: ${capabilityStatusLabel(status)}`);
    const reason = (isSignInRestricted ? restrictedSummary : errorMeta?.summary) || cleanReasonText(cap.lastErrorCode, cap.lastErrorMessage, fallbackReason);
    const repairSteps = matchedActionable.map(formatRepairStep).filter(Boolean);
    const steps = errorMeta?.steps?.length
      ? errorMeta.steps
      : repairSteps.length
        ? repairSteps
        : primaryRepair
          ? [formatRepairStep(primaryRepair)].filter(Boolean)
          : [];
    const severe =
      !isSignInRestricted &&
      (status === "revoked" ||
        status === "failed" ||
        status === "error" ||
        errorMeta?.kind === "locked_manual" ||
        matchedActionable.some((s) => repairSeverity(s) === "error"));
    const actionStep = steps.find((s) => s && s !== reason) || "";
    return {
      ok: false,
      severity: severe ? "err" : "warn",
      status,
      badgeLabel: isSignInRestricted
        ? tt("实时核验：临时受限", "Live Check: Restricted")
        : status === "revoked"
          ? tt("实时核验：已失效", "Live Check: Revoked")
          : status === "not_configured"
            ? tt("实时核验：未就绪", "Live Check: Unready")
            : tt("实时核验：需处理", "Live Check: Action Needed"),
      text: reason,
      actionHint: actionStep ? tt(`建议步骤：${actionStep}`, `Suggested step: ${actionStep}`) : "",
      steps,
    };
  }

  // Fallback when no specific capability key is selected: derive overall account readiness from capabilities + repairPlan
  const entries = Object.entries(caps)
    .map(([k, v]) => [normalizeCapabilityKey(k) || k, v || {}])
    .filter(([k]) => !(accountRole === "member" && ON_DEMAND_BIZ_CAPS.has(k)));
  const brokenCaps = entries.filter(([k, v]) => {
    const st = String(v.status || "").toLowerCase();
    return ON_DEMAND_BIZ_CAPS.has(k) ? LIVE_HARD_BIZ_STATUSES.has(st) : LIVE_BROKEN_STATUSES.has(st);
  });
  const recoveringCaps = entries.filter(
    ([k, v]) => !ON_DEMAND_BIZ_CAPS.has(k) && LIVE_RECOVERING_STATUSES.has(String(v.status || "").toLowerCase()),
  );
  const readyCaps = entries.filter(([, v]) => LIVE_OK_STATUSES.has(String(v.status || "").toLowerCase()));

  if (lifecycleState === "suspended") {
    return {
      ok: true,
      severity: "info",
      status: "suspended",
      badgeLabel: tt("实时核验：已停用", "Live Check: Suspended"),
      text: tt("该账号当前处于停用状态", "Account is currently suspended"),
      actionHint: "",
      steps: [],
    };
  }

  if (brokenCaps.length === 0 && recoveringCaps.length === 0 && actionableRepairs.length === 0 && lifecycleState !== "action_required") {
    if (readyCaps.length > 0 || lifecycleState === "operational") {
      return {
        ok: true,
        severity: "ok",
        status: "ready",
        badgeLabel: tt("实时核验：已就绪", "Live Check: Ready"),
        text: tt(`实时就绪核验通过（${readyCaps.length} 路通道已就绪）`, `Live readiness passed (${readyCaps.length} channel(s) ready)`),
        actionHint: "",
        steps: [],
      };
    }
    if (lifecycleState === "activating") {
      return {
        ok: false,
        severity: "warn",
        status: "activating",
        badgeLabel: tt("实时核验：激活中", "Live Check: Activating"),
        text: tt("账号通道正在激活初始化中", "Account channels are activating"),
        actionHint: "",
        steps: [],
      };
    }
    return {
      ok: true,
      severity: "info",
      status: lifecycleState || "not_configured",
      badgeLabel: tt("实时核验：未启用", "Live Check: Not Enabled"),
      text: tt("账号尚未启用任何通道", "No channels enabled yet"),
      actionHint: "",
      steps: [],
    };
  }

  const firstCapEntry = brokenCaps[0] || recoveringCaps[0] || null;
  const firstRepair = actionableRepairs[0] || null;
  const steps = actionableRepairs.map(formatRepairStep).filter(Boolean);
  let reason = "";
  if (firstCapEntry) {
    const [k, cap] = firstCapEntry;
    const errorMeta = extractLockedOrManualErrorMeta(cap.lastErrorCode, cap.lastErrorMessage);
    const metaSummary = errorMeta?.kind === "signin_restricted"
      ? formatRestrictedRetrySummary(
          errorMeta.summary,
          resolveRestrictedRetryContext({
            focus: cap,
            account,
            readiness,
            capabilityKey: k,
            autoLogin,
            nowMs,
          }),
          nowMs,
        )
      : errorMeta?.summary;
    reason = `${capDisplayLabel(k)}：${metaSummary || cleanReasonText(cap.lastErrorCode, cap.lastErrorMessage, capabilityStatusLabel(cap.status))}`;
  } else if (firstRepair) {
    reason = formatRepairStep(firstRepair);
  } else {
    reason = tt("账号核心通道需要处理", "Account core channels require attention");
  }
  const severe = brokenCaps.length > 0 || actionableRepairs.some((s) => repairSeverity(s) === "error");
  const actionStep = steps.find((s) => s && s !== reason) || "";
  return {
    ok: false,
    severity: severe ? "err" : "warn",
    status: firstCapEntry ? String(firstCapEntry[1]?.status || "action_required").toLowerCase() : lifecycleState || "action_required",
    badgeLabel: severe ? tt("实时核验：需处理", "Live Check: Action Needed") : tt("实时核验：恢复中", "Live Check: Recovering"),
    text: reason,
    actionHint: actionStep ? tt(`建议步骤：${actionStep}`, `Suggested step: ${actionStep}`) : "",
    steps,
  };
}
