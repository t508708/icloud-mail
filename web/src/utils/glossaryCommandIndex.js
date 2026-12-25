import { isEnglishLocale, tt } from "../i18n/index.js";
import { detectAdminBasePath } from "./runtimePath.js";

export const MAX_RECENT_PALETTE_VISITS = 5;
export const PALETTE_SEARCH_DEBOUNCE_MS = 200;
export const RECENT_PALETTE_STORAGE_PREFIX = "icloud_admin_cmdk_recent_v1";

const knownRecentStorageKeys = new Set();

const ADMIN_NAV_DOMAINS_ZH = Object.freeze({
  operations: "运营",
  assets: "资产",
  business: "业务",
  system: "系统",
});

const ADMIN_NAV_DOMAINS_EN = Object.freeze({
  operations: "Ops",
  assets: "Assets",
  business: "Mail",
  system: "System",
});

export const ADMIN_NAV_DOMAINS = Object.freeze(
  Object.defineProperties(
    {},
    Object.fromEntries(
      Object.keys(ADMIN_NAV_DOMAINS_ZH).map((key) => [
        key,
        {
          enumerable: true,
          configurable: false,
          get: () => tt(ADMIN_NAV_DOMAINS_ZH[key], ADMIN_NAV_DOMAINS_EN[key]),
        },
      ]),
    ),
  ),
);

const RAW_ENTRY_TEXT = new WeakMap();

const SENSITIVE_QUERY_KEYS = new Set([
  "token",
  "share_token",
  "access_token",
  "refresh_token",
  "id_token",
  "api_key",
  "apikey",
  "x-api-key",
  "password",
  "passwd",
  "pwd",
  "secret",
  "client_secret",
  "csrf",
  "csrf_token",
  "x-csrf-token",
  "auth",
  "authorization",
  "code",
  "otp",
  "session",
  "session_id",
  "cookie",
]);

function isSensitiveParamKey(key) {
  const normalized = String(key ?? "").trim().toLowerCase();
  if (!normalized) return false;
  return (
    SENSITIVE_QUERY_KEYS.has(normalized) ||
    /(?:token|secret|password|passwd|pwd|cookie|session|api[_-]?key|csrf|auth|otp)/i.test(normalized)
  );
}

function normalizeToken(value) {
  return String(value ?? "").trim().toLowerCase();
}

export function canAccessPaletteEntry(entry, canFn) {
  const required = Array.isArray(entry?.permissions) ? entry.permissions : [];
  if (typeof canFn !== "function") return required.length === 0;
  if (required.length === 0) return Boolean(canFn(""));
  return entry?.anyPermission
    ? required.some((perm) => Boolean(canFn(perm)))
    : required.every((perm) => Boolean(canFn(perm)));
}

function buildCatalogEntry(id, section, domain, title, titleEn, subtitle, subtitleEn, to, permissions, extra = {}) {
  const domainLabelZh = ADMIN_NAV_DOMAINS_ZH[domain];
  const domainLabelEn = ADMIN_NAV_DOMAINS_EN[domain];
  const entry = {
    id, section, domain,
    domainLabelEn,
    titleEn, subtitleEn, to, permissions,
    ...extra,
  };
  Object.defineProperties(entry, {
    domainLabel: { enumerable: true, configurable: true, get: () => tt(domainLabelZh, domainLabelEn) },
    title: { enumerable: true, configurable: true, get: () => tt(title, titleEn) },
    subtitle: { enumerable: true, configurable: true, get: () => tt(subtitle, subtitleEn) },
  });
  RAW_ENTRY_TEXT.set(entry, { title, titleEn, subtitle, subtitleEn, domainLabel: domainLabelZh, domainLabelEn });
  return entry;
}

function buildQuickAction(id, title, titleEn, subtitle, subtitleEn, to, permissions) {
  const action = { id, titleEn, subtitleEn, to, permissions };
  Object.defineProperties(action, {
    title: { enumerable: true, configurable: true, get: () => tt(title, titleEn) },
    subtitle: { enumerable: true, configurable: true, get: () => tt(subtitle, subtitleEn) },
  });
  RAW_ENTRY_TEXT.set(action, { title, titleEn, subtitle, subtitleEn });
  return action;
}

export const GLOSSARY_COMMAND_CATALOG = Object.freeze([
  buildCatalogEntry("nav-cockpit", "cockpit", "operations", "总览", "Overview",
    "查看收信状态、可用邮箱和最新动态", "Mail status, available aliases, and recent activity",
    { path: "/cockpit" }, ["view"], {
      pinyin: ["zl", "zonglan", "yyjsc", "yunyingjiashicang", "ybp", "yxgl", "kzt"],
      keywords: ["总览", "运营驾驶舱", "驾驶舱", "全局态势", "健康热力", "事件长河", "cockpit", "overview", "home"],
      legacyAliases: ["运营驾驶舱", "运行概览", "仪表盘", "控制台首页", "系统总览", "dashboard", "首页"],
    }),
  buildCatalogEntry("nav-approvals", "approvals", "operations", "待办验证", "Verifications",
    "处理 Apple 登录验证码和设备确认", "Handle Apple 2FA codes and device approvals",
    { path: "/approvals" }, ["view"], {
      pinyin: ["dbyz", "daibanyanzheng", "tzsjx", "dbsp", "tz", "sp"],
      keywords: ["2fa", "双重认证", "配对审批", "验证码回填", "approvals", "verifications"],
      legacyAliases: ["挑战收件箱", "待办审批", "刷新挑战列表", "安全挑战", "挑战", "审批", "challenges"],
    }),
  buildCatalogEntry("nav-tasks", "tasks", "operations", "批量任务", "Batch Tasks",
    "管理批量创建、删除和同步进度", "Track batch creation, deletion, and sync jobs",
    { path: "/tasks" }, ["view"], {
      pinyin: ["rwzx", "renwuzhongxin", "htzy", "pcl", "plrw", "sx"],
      keywords: ["任务中心", "长任务", "批量建号", "批量删号", "死信重试", "目录对账", "tasks", "batch"],
      legacyAliases: ["任务中心", "后台作业", "批处理状态", "异步删除队列", "批处理", "死信", "死信队列", "jobs"],
    }),
  buildCatalogEntry("nav-accounts", "accounts", "assets", "账号列表", "Accounts",
    "管理 Apple 账号、家庭成员和收信连接", "Manage Apple accounts, family members, and mail",
    { path: "/accounts" }, ["view"], {
      pinyin: ["zhzc", "zhanghaozichan", "zhgl", "mh", "zh"],
      keywords: ["账号资产", "Apple 主号", "家庭子号", "健康体检", "icloud+", "accounts", "apple id"],
      legacyAliases: ["账号资产", "账号管理", "邮箱主号与子号", "Apple 账号列表", "宿主号", "母号", "根账号", "成员号", "副号", "小号", "主号", "子号"],
    }),
  buildCatalogEntry("action-account-new", "accounts", "assets", "添加账号", "Add Account",
    "登录 Apple 账号或手动连接 IMAP", "Sign in with Apple ID or connect IMAP",
    { path: "/accounts/new" }, ["view", "manage_account"], {
      pinyin: ["xjzh", "xjmh", "tjzh", "tjmh"],
      keywords: ["新建主号", "添加主号", "新增主号", "接入账号", "设备一键登录", "onboard", "add account"],
      legacyAliases: ["新建主号", "添加账号", "新增母号", "添加宿主号"],
    }),
  buildCatalogEntry("nav-devices", "devices", "assets", "受信任设备", "Trusted Devices",
    "管理虚拟设备、推送和 6 位验证码", "Manage virtual devices, push, and 6-digit codes",
    { path: "/devices" }, ["view", "approve_signin"], {
      pinyin: ["sxsb", "shouxinshebei", "dtyzm", "dtm", "xnm"],
      keywords: ["受信设备", "虚拟 Mac", "APS 推送", "Apple 登录验证码", "6 位安全码", "devices", "totp"],
      legacyAliases: ["受信设备", "动态验证码", "动态码", "受信任虚拟 Mac 工作台", "受信任虚拟Mac", "虚拟Mac", "APS 面板", "APS面板", "aps", "挑战码", "6位码", "六位码", "trusted-devices"],
    }),
  buildCatalogEntry("nav-family", "family", "assets", "家庭共享", "Family Sharing",
    "管理家庭成员、邀请和共享空间", "Manage family members, invites, and shared storage",
    { path: "/family" }, ["view"], {
      pinyin: ["jtgx", "jiatinggongxiang", "jtz", "jtmb", "jtyq"],
      keywords: ["组织者", "成员编排", "家庭邀请", "共享 50GB", "共享存储", "family"],
      legacyAliases: ["家庭组管理", "Apple 家庭面板", "家庭面板", "家庭组", "邀请"],
    }),
  buildCatalogEntry("nav-aliases", "aliases", "business", "隐私邮箱", "Hide My Email",
    "查找和管理隐私邮箱与分组", "Browse and manage Hide My Email addresses",
    { path: "/aliases" }, ["view", "manage_keys"], {
      pinyin: ["ysyx", "yinsiyouxiang", "ycyx", "bm", "hme"],
      keywords: ["Hide My Email", "随机邮箱", "分组", "自动创建", "aliases", "hme"],
      legacyAliases: ["隐藏邮箱", "HME 别名", "别名", "转发马甲", "马甲", "子邮箱"],
    }),
  buildCatalogEntry("nav-pool", "pool", "business", "邮箱池", "Mailbox Pool",
    "管理项目密钥与邮箱分配", "Manage project keys and mailbox allocations",
    { path: "/pool" }, ["view", "manage_keys"], {
      anyPermission: true,
      pinyin: ["yxc", "youxiangchi", "hc", "gxc", "syc", "zy"],
      keywords: ["邮箱租约", "客户项目", "pool_", "独占租约", "共享关联", "pool", "webhook"],
      legacyAliases: ["号池", "共享池", "商业池", "领取记录", "占用单", "租约"],
    }),
  buildCatalogEntry("nav-inbox", "inbox", "business", "收件箱", "Inbox",
    "查看邮件、复制验证码和分享链接", "Read mail, copy codes, and share view links",
    { path: "/inbox" }, ["view", "manage_keys"], {
      pinyin: ["sjgzt", "shoujiangongzuotai", "sjck", "qm", "cj", "yjyzm"],
      keywords: ["收件工作台", "邮件验证码", "免登收件页", "+tag", "在线查件", "inbox", "webmail"],
      legacyAliases: ["收件工作台", "收件查看", "独立取码页", "查件抽屉", "OTP 码", "otp", "取件码", "取码", "查件", "公开收件箱", "分享查件页"],
    }),
  buildCatalogEntry("sub-inbox-unattributed", "inbox", "business", "收件箱 · 待归属邮件", "Inbox · Unmatched Mail",
    "手动分配未自动匹配的邮件", "Assign emails that did not match an alias",
    { path: "/inbox", query: { tab: "unattributed" } }, ["view", "manage_keys"], {
      pinyin: ["dgsyj", "daiguishuyoujian", "dgs", "geyj", "wpp"],
      keywords: ["待归属邮件", "人工分拣", "人工归属", "unattributed", "unmatched"],
      legacyAliases: ["待归属", "待归属邮件队列", "孤儿邮件", "未匹配信件", "未匹配", "未匹配邮件"],
    }),
  buildCatalogEntry("nav-records", "records", "system", "日志与审计", "Logs & Audit",
    "查看操作、同步和运行记录", "View audit, sync, and runtime records",
    { path: "/records" }, ["view"], {
      pinyin: ["jlzx", "jiluzhongxin"],
      keywords: ["记录中心", "统一日志", "审计与日志", "records", "logs"],
      legacyAliases: ["记录中心", "日志中心", "日志与审计"],
    }),
  buildCatalogEntry("sub-records-audit", "records", "system", "日志与审计 · 操作记录", "Logs & Audit · Audit Trail",
    "查看管理员操作与请求编号", "Search admin actions and request IDs",
    { path: "/records", query: { tab: "audit" } }, ["view"], {
      pinyin: ["czsj", "caozuoshenji", "sj", "czjl"],
      keywords: ["操作审计", "request_id", "安全审计", "写操作记录", "audit"],
      legacyAliases: ["操作记录", "审计", "审计日志", "audit"],
    }),
  buildCatalogEntry("sub-records-sync", "records", "system", "日志与审计 · 同步日志", "Logs & Audit · Sync History",
    "查看邮件同步和批量任务记录", "View mail sync and batch task history",
    { path: "/records", query: { tab: "sync" } }, ["view"], {
      pinyin: ["tbyrwrz", "tbrz", "tbsb", "sjx"],
      keywords: ["同步与任务日志", "sync_run_id", "auto_create_run_id", "失败原因", "时间线", "sync"],
      legacyAliases: ["同步日志", "同步失败", "自动创建日志", "同步报错"],
    }),
  buildCatalogEntry("sub-records-runtime", "records", "system", "日志与审计 · 运行日志", "Logs & Audit · Runtime Logs",
    "实时查看系统运行记录与报错", "View live server logs and errors",
    { path: "/records", query: { tab: "runtime" } }, ["view"], {
      pinyin: ["xtyxrz", "rz", "qbrz", "yxrz"],
      keywords: ["系统运行日志", "实时日志流", "环形缓冲", "error", "warn", "runtime"],
      legacyAliases: ["日志", "全部日志", "运行日志", "进程日志", "logs", "runtime"],
    }),
  buildCatalogEntry("nav-observability", "observability", "system", "运行监测", "Monitoring",
    "查看连接状态、延迟和代理网络", "Check connectivity, delay, and proxy health",
    { path: "/observability" }, ["view"], {
      pinyin: ["gcyzj", "guanceyuzijian", "xtgc", "zj", "rd"],
      keywords: ["观测与自检", "协议自检", "device-sidecar", "代理出口", "熔断器", "observability", "metrics", "monitoring"],
      legacyAliases: ["观测与自检", "系统观测", "系统观测与自检", "Doctor", "doctor", "自检", "服务自检", "熔断", "sidecar", "ops"],
    }),
  buildCatalogEntry("sub-observability-governance", "observability", "system", "运行监测 · 存储与归档", "Monitoring · Storage & Archive",
    "查看存储占用、邮箱余量和清理", "Check disk usage, pool usage, and cleanup",
    { path: "/observability", query: { tab: "governance" } }, ["view"], {
      pinyin: ["gdycbzl", "gdzl", "cbzl", "rlzl"],
      keywords: ["归档治理", "成本治理", "存储水位", "清理归档", "governance", "prune", "storage"],
      legacyAliases: ["空间整理", "容量治理", "归档清理"],
    }),
  buildCatalogEntry("nav-security", "security", "system", "安全设置", "Security",
    "管理密码、成员权限和加密密钥", "Manage password, roles, and encryption keys",
    { path: "/security" }, [], {
      pinyin: ["aqsz", "anquanshezhi", "aqzx", "mmgl", "xgmm"],
      keywords: ["管理员口令", "修改密码", "会话吊销", "security"],
      legacyAliases: ["安全中心", "密码管理", "密码", "口令"],
    }),
  buildCatalogEntry("sub-security-keyring", "security", "system", "安全设置 · 数据加密密钥", "Security · Encryption Keys",
    "查看加密状态并更换密钥", "Check encryption and replace keys",
    { path: "/security", query: { tab: "keyring" } }, ["manage_keys"], {
      pinyin: ["myhyhy", "mylh", "hy", "myh", "xfmy"],
      keywords: ["信封密钥环", "密钥环", "重加密", "v2", "keyring", "key-rotation"],
      legacyAliases: ["密钥轮换", "换钥", "密钥环与换钥控制台", "轮换密钥"],
    }),
  buildCatalogEntry("sub-security-operators", "security", "system", "安全设置 · 操作员权限", "Security · Operators & Roles",
    "管理成员账号和访问权限", "Manage operator accounts and access",
    { path: "/security", query: { tab: "operators" } }, ["manage_keys"], {
      pinyin: ["czyyjsqx", "czy", "jsqx", "rbac"],
      keywords: ["操作员", "RBAC", "角色权限", "最小权限", "operators"],
      legacyAliases: ["多操作员", "权限管理", "角色管理"],
    }),
]);

export const DEFAULT_QUICK_ACTIONS = Object.freeze([
  buildQuickAction("quick-account-new", "添加账号", "Add Account", "连接新的 Apple 账号或邮箱", "Connect a new Apple ID or mailbox", { path: "/accounts/new" }, ["view", "manage_account"]),
  buildQuickAction("quick-inbox", "打开收件箱", "Open Inbox", "看邮件、复制验证码或分享", "Read mail, copy codes, or share", { path: "/inbox" }, ["view", "manage_keys"]),
  buildQuickAction("quick-approvals", "查看待办验证", "Open Verifications", "处理验证码和设备确认", "Handle 2FA codes and device approvals", { path: "/approvals" }, ["view"]),
  buildQuickAction("quick-tasks", "查看批量任务", "Open Batch Tasks", "查看批量任务和同步进度", "Track batch jobs and sync progress", { path: "/tasks" }, ["view"]),
]);

function localizeEntry(entry) {
  if (!isEnglishLocale()) return entry;
  return {
    ...entry,
    title: entry.titleEn || entry.title,
    subtitle: entry.subtitleEn || entry.subtitle,
    ...(entry.domainLabelEn ? { domainLabel: entry.domainLabelEn } : {}),
  };
}

export function getVisibleQuickActions(canFn) {
  return DEFAULT_QUICK_ACTIONS.filter((item) => canAccessPaletteEntry(item, canFn)).map(localizeEntry);
}

function scoreCommandEntry(entry, normalizedQuery) {
  const rawText = RAW_ENTRY_TEXT.get(entry) || entry;
  const titleLower = normalizeToken(rawText.title);
  const titleEnLower = normalizeToken(rawText.titleEn);
  const subtitleLower = normalizeToken(rawText.subtitle);
  const subtitleEnLower = normalizeToken(rawText.subtitleEn);
  const legacyList = (entry.legacyAliases || []).map((alias) => ({
    raw: alias,
    lower: normalizeToken(alias),
  }));
  const keywordList = (entry.keywords || []).map(normalizeToken);
  const pinyinList = (entry.pinyin || []).map(normalizeToken);

  if (titleLower === normalizedQuery || (titleEnLower && titleEnLower === normalizedQuery)) {
    return { score: 1000, matchedLegacyAlias: "" };
  }
  const exactLegacy = legacyList.find((item) => item.lower === normalizedQuery);
  if (exactLegacy) return { score: 960, matchedLegacyAlias: exactLegacy.raw };
  if (keywordList.includes(normalizedQuery)) return { score: 940, matchedLegacyAlias: "" };
  if (pinyinList.includes(normalizedQuery)) return { score: 920, matchedLegacyAlias: "" };

  if (titleLower.startsWith(normalizedQuery) || (titleEnLower && titleEnLower.startsWith(normalizedQuery))) {
    return { score: 850, matchedLegacyAlias: "" };
  }
  const prefixLegacy = legacyList.find((item) => item.lower.startsWith(normalizedQuery));
  if (prefixLegacy) return { score: 820, matchedLegacyAlias: prefixLegacy.raw };
  if (keywordList.some((kw) => kw.startsWith(normalizedQuery))) return { score: 800, matchedLegacyAlias: "" };
  if (pinyinList.some((py) => py.startsWith(normalizedQuery))) return { score: 780, matchedLegacyAlias: "" };

  if (titleLower.includes(normalizedQuery) || (titleEnLower && titleEnLower.includes(normalizedQuery))) {
    return { score: 700, matchedLegacyAlias: "" };
  }
  const partialLegacy = legacyList.find(
    (item) => item.lower.includes(normalizedQuery) || (normalizedQuery.length >= 2 && normalizedQuery.includes(item.lower)),
  );
  if (partialLegacy) return { score: 660, matchedLegacyAlias: partialLegacy.raw };
  if (keywordList.some((kw) => kw.includes(normalizedQuery))) return { score: 620, matchedLegacyAlias: "" };
  if (subtitleLower.includes(normalizedQuery) || (subtitleEnLower && subtitleEnLower.includes(normalizedQuery))) {
    return { score: 520, matchedLegacyAlias: "" };
  }
  return { score: 0, matchedLegacyAlias: "" };
}

export function searchGlossaryCommands(rawQuery, canFn) {
  const normalizedQuery = normalizeToken(rawQuery);
  const accessible = GLOSSARY_COMMAND_CATALOG.filter((entry) => canAccessPaletteEntry(entry, canFn));
  if (!normalizedQuery) {
    return accessible.filter((entry) => entry.id.startsWith("nav-")).map(localizeEntry);
  }
  const scored = [];
  for (const entry of accessible) {
    const { score, matchedLegacyAlias } = scoreCommandEntry(entry, normalizedQuery);
    if (score > 0) {
      scored.push({
        ...localizeEntry(entry),
        score,
        matchedLegacyAlias: isEnglishLocale() ? "" : matchedLegacyAlias,
      });
    }
  }
  scored.sort((a, b) => b.score - a.score || a.id.localeCompare(b.id));
  return scored;
}

export function detectTraceTargets(rawQuery, canFn) {
  const trimmed = String(rawQuery ?? "").trim();
  if (trimmed.length < 4 || /\s/.test(trimmed) || trimmed.includes("@")) return [];
  if (typeof canFn === "function" && !canFn("view")) return [];
  if (!/^[A-Za-z0-9][A-Za-z0-9._:-]{3,127}$/.test(trimmed) || !/[\d_-]/.test(trimmed)) return [];

  const lower = trimmed.toLowerCase();
  const targets = [];

  if (lower.startsWith("sync") || lower.includes("sync_run")) {
    targets.push({
      id: `trace-sync-${trimmed}`,
      title: tt(`查看同步记录：${trimmed}`, `Find sync batch: ${trimmed}`),
      subtitle: tt("打开同步日志查看详情", "Open Sync History"),
      to: { path: "/records", query: { tab: "sync", sync_run_id: trimmed } },
    });
  } else if (lower.startsWith("auto") || lower.startsWith("ac_") || lower.startsWith("ac-") || lower.includes("auto_create")) {
    targets.push({
      id: `trace-autocreate-${trimmed}`,
      title: tt(`查看创建记录：${trimmed}`, `Find auto-create batch: ${trimmed}`),
      subtitle: tt("打开同步日志查看详情", "Open Sync History"),
      to: { path: "/records", query: { tab: "sync", auto_create_run_id: trimmed } },
    });
  }

  targets.push({
    id: `trace-audit-${trimmed}`,
    title: tt(`按编号查操作记录：${trimmed}`, `Find audit record: ${trimmed}`),
    subtitle: tt("打开操作记录查看变更", "Open Audit Trail"),
    to: { path: "/records", query: { tab: "audit", request_id: trimmed } },
  });

  if (!targets.some((item) => item.id.startsWith("trace-sync-"))) {
    targets.push({
      id: `trace-sync-fallback-${trimmed}`,
      title: tt(`按编号查同步日志：${trimmed}`, `Find sync log: ${trimmed}`),
      subtitle: tt("在同步日志中搜索该编号", "Search Sync History"),
      to: { path: "/records", query: { tab: "sync", sync_run_id: trimmed } },
    });
  }

  return targets;
}

function sanitizeRouteTarget(to) {
  const source = typeof to === "string" ? { path: to } : to;
  if (!source || typeof source !== "object") return { path: "/cockpit" };
  const clean = {};
  const mergedQuery = {};
  if (typeof source.path === "string" && source.path.trim()) {
    const rawPath = source.path.trim();
    if (
      rawPath.startsWith("/") &&
      !rawPath.startsWith("//") &&
      !rawPath.includes("\\")
    ) {
      try {
        const parsed = new URL(rawPath, "https://local.invalid");
        if (parsed.origin === "https://local.invalid") {
          clean.path = parsed.pathname || "/cockpit";
          for (const [key, value] of parsed.searchParams.entries()) {
            if (isSensitiveParamKey(key)) continue;
            if (value !== "") mergedQuery[key] = value;
          }
        } else {
          clean.path = "/cockpit";
        }
      } catch {
        clean.path = "/cockpit";
      }
    } else {
      clean.path = "/cockpit";
    }
  } else if (typeof source.name === "string" && source.name.trim()) {
    clean.name = source.name.trim();
  } else {
    clean.path = "/cockpit";
  }

  if (source.params && typeof source.params === "object") {
    const safeParams = {};
    for (const [key, value] of Object.entries(source.params)) {
      if (isSensitiveParamKey(key)) continue;
      if (value !== undefined && value !== null && String(value) !== "") {
        safeParams[key] = String(value);
      }
    }
    if (Object.keys(safeParams).length > 0) clean.params = safeParams;
  }

  if (source.query && typeof source.query === "object") {
    for (const [key, value] of Object.entries(source.query)) {
      if (isSensitiveParamKey(key)) continue;
      if (value !== undefined && value !== null && String(value) !== "") {
        mergedQuery[key] = String(value);
      }
    }
  }
  if (Object.keys(mergedQuery).length > 0) clean.query = mergedQuery;
  return clean;
}

function resolveStorage(explicitStorage) {
  if (explicitStorage !== undefined) return explicitStorage;
  try {
    return typeof globalThis.localStorage !== "undefined" ? globalThis.localStorage : null;
  } catch {
    return null;
  }
}

export function normalizePaletteAdminPath(rawAdminPath) {
  if (rawAdminPath !== undefined && rawAdminPath !== null && String(rawAdminPath).trim() !== "") {
    let candidate = String(rawAdminPath).trim();
    try {
      if (candidate.includes("://")) candidate = new URL(candidate).pathname;
    } catch { /* keep raw */ }
    const trimmed = candidate.split(/[?#]/, 1)[0].replace(/\/+$/, "");
    if (!trimmed || trimmed === "/") return "/admin";
    return trimmed.startsWith("/") ? trimmed : `/${trimmed}`;
  }
  return detectAdminBasePath();
}

function parseRecentScopeOptions(scope = "default", options = {}) {
  if (scope && typeof scope === "object") {
    const rawUser = scope.username ?? scope.scope ?? "default";
    const rawAdminPath = scope.adminPath ?? scope.adminBasePath ?? options?.adminPath ?? options?.adminBasePath;
    return {
      username: String(rawUser ?? "").trim().toLowerCase() || "default",
      adminPath: normalizePaletteAdminPath(rawAdminPath),
      clearLegacy: Boolean(scope.clearLegacy ?? options?.clearLegacy),
      clearAll: Boolean(scope.clearAll ?? options?.clearAll),
      clearAllForAdminPath: Boolean(scope.clearAllForAdminPath ?? scope.clearAllForBase ?? options?.clearAllForAdminPath ?? options?.clearAllForBase),
    };
  }
  const rawAdminPath = typeof options === "string" ? options : (options?.adminPath ?? options?.adminBasePath);
  return {
    username: String(scope ?? "").trim().toLowerCase() || "default",
    adminPath: normalizePaletteAdminPath(rawAdminPath),
    clearLegacy: Boolean(options?.clearLegacy),
    clearAll: Boolean(options?.clearAll),
    clearAllForAdminPath: Boolean(options?.clearAllForAdminPath ?? options?.clearAllForBase),
  };
}

export function resolveRecentPaletteStorageKey(scope = "default", options = {}) {
  const { username, adminPath } = parseRecentScopeOptions(scope, options);
  return `${RECENT_PALETTE_STORAGE_PREFIX}:${encodeURIComponent(adminPath)}:${encodeURIComponent(username)}`;
}

function normalizeCandidateAccountId(raw) {
  const trimmed = String((Array.isArray(raw) ? raw[0] : raw) ?? "").trim();
  if (!trimmed || trimmed === "0") return "";
  const lower = trimmed.toLowerCase();
  return lower === "new" || lower === "device-onboard" || lower === "proxy-test" ? "" : trimmed;
}

export function extractPaletteEntryAccountId(entry) {
  if (!entry || typeof entry !== "object") return "";
  const direct = normalizeCandidateAccountId(entry.accountId ?? entry.account_id);
  if (direct) return direct;
  const to = typeof entry.to === "string" ? { path: entry.to } : entry.to;
  if (!to || typeof to !== "object") return "";
  const paramId = normalizeCandidateAccountId(
    to.params?.account_id ?? to.params?.accountId ??
      (to.name === "account-detail" || to.name === "account-edit" ? to.params?.id : ""),
  );
  if (paramId) return paramId;
  const [cleanPath, inlineQuery = ""] = String(to.path || "").trim().split(/[?#]/, 2);
  const pathMatch = cleanPath.match(/^\/accounts\/([^/?#]+)(?:\/|$)/);
  if (pathMatch?.[1]) {
    let decoded = pathMatch[1];
    try { decoded = decodeURIComponent(pathMatch[1]); } catch { /* ignore */ }
    const fromPath = normalizeCandidateAccountId(decoded);
    if (fromPath) return fromPath;
  }
  const inlineParams = inlineQuery ? Object.fromEntries(new URLSearchParams(inlineQuery)) : {};
  const query = { ...inlineParams, ...(to.query && typeof to.query === "object" ? to.query : {}) };
  return normalizeCandidateAccountId(query.account_id ?? query.accountId ?? query.account);
}

const ROUTE_NAME_TO_PATH = Object.freeze({
  "account-new": "/accounts/new",
  "trusted-devices": "/devices",
  challenges: "/approvals",
  audit: "/records",
  logs: "/records",
  dashboard: "/cockpit",
});

export function resolvePaletteRouteRequirement(to) {
  const target = typeof to === "string" ? { path: to } : (to || {});
  const [cleanPathPart, inlineQuery = ""] = String(target.path || "").trim().split(/[?#]/, 2);
  const inlineParams = inlineQuery ? Object.fromEntries(new URLSearchParams(inlineQuery)) : {};
  const query = { ...inlineParams, ...(target.query && typeof target.query === "object" ? target.query : {}) };
  const routeName = String(target.name || "").trim();
  let path = cleanPathPart;
  if (!path && routeName) {
    if (routeName === "account-edit") path = `/accounts/${target.params?.id || ":id"}/edit`;
    else if (routeName === "account-detail") path = `/accounts/${target.params?.id || ":id"}`;
    else path = ROUTE_NAME_TO_PATH[routeName] || `/${routeName}`;
  }
  if (path === "/ops") {
    if (query.tab === "unattributed") return { permissions: ["view", "manage_keys"] };
    if (query.tab === "keyring") return { permissions: ["manage_keys"] };
    return { permissions: ["view"] };
  }
  if (path === "/accounts/new" || /^\/accounts\/[^/]+\/edit$/.test(path)) return { permissions: ["view", "manage_account"] };
  if (path === "/devices" || path.startsWith("/devices/") || path === "/trusted-devices") return { permissions: ["view", "approve_signin"] };
  if (path === "/aliases" || path.startsWith("/aliases/") || path === "/inbox" || path.startsWith("/inbox/")) return { permissions: ["view", "manage_keys"] };
  if (path === "/pool" || path.startsWith("/pool/")) return { permissions: ["view", "manage_keys"], anyPermission: true };
  if (path === "/security" || path.startsWith("/security/")) {
    return query.tab === "keyring" || query.tab === "operators" ? { permissions: ["manage_keys"] } : { permissions: [] };
  }
  return { permissions: ["view"] };
}

export function canAccessRecentPaletteVisit(entry, authContext = {}) {
  if (!entry || typeof entry !== "object" || !entry.to) return false;
  const canFn = typeof authContext === "function" ? authContext : authContext?.can;
  const canAccountFn = authContext?.canAccount;
  const routeReq = Array.isArray(entry.permissions) ? entry : resolvePaletteRouteRequirement(entry.to);
  if (!canAccessPaletteEntry(routeReq, canFn)) return false;
  const accountId = extractPaletteEntryAccountId(entry);
  if (accountId && typeof canAccountFn === "function") {
    if (!canAccountFn(accountId, "view")) return false;
    const rawPath = String(entry.to?.path || "");
    if (/^\/accounts\/[^/]+\/edit$/.test(rawPath) && !canAccountFn(accountId, "manage_account")) return false;
    if ((rawPath === "/devices" || rawPath === "/trusted-devices") && !canAccountFn(accountId, "approve_signin")) return false;
  }
  return true;
}

export function filterAccessibleRecentVisits(items, authContext = {}) {
  return Array.isArray(items) ? items.filter((item) => canAccessRecentPaletteVisit(item, authContext)) : [];
}

export function loadRecentPaletteVisits(storage = resolveStorage(), scope = "default", options = {}) {
  if (!storage || typeof storage.getItem !== "function") return [];
  try {
    const raw = storage.getItem(resolveRecentPaletteStorageKey(scope, options));
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    const loaded = parsed
      .filter((item) => item && typeof item === "object" && item.title && item.to)
      .slice(0, MAX_RECENT_PALETTE_VISITS)
      .map((item) => {
        const safeTo = sanitizeRouteTarget(item.to);
        const accountId = extractPaletteEntryAccountId({ ...item, to: safeTo });
        return {
          key: String(item.key || item.title),
          kind: String(item.kind || "page"),
          title: String(item.title),
          subtitle: String(item.subtitle || ""),
          to: safeTo,
          ...(accountId ? { accountId } : {}),
          updatedAt: Number(item.updatedAt || 0),
        };
      });
    const authCtx =
      options && typeof options === "object" && (options.can || options.canAccount)
        ? options
        : scope && typeof scope === "object" && (scope.can || scope.canAccount)
          ? scope
          : null;
    return authCtx ? filterAccessibleRecentVisits(loaded, authCtx) : loaded;
  } catch {
    return [];
  }
}

export function saveRecentPaletteVisit(entry, storage = resolveStorage(), scope = "default", options = {}) {
  if (!storage || typeof storage.setItem !== "function" || !entry?.title || !entry?.to) return [];
  const safeTo = sanitizeRouteTarget(entry.to);
  const accountId = extractPaletteEntryAccountId({ ...entry, to: safeTo });
  const dedupeKey = String(
    entry.key || `${entry.kind || "page"}:${safeTo.path || safeTo.name || ""}:${JSON.stringify(safeTo.query || {})}`,
  );
  const existing = loadRecentPaletteVisits(storage, scope, options).filter((item) => item.key !== dedupeKey);
  const next = [
    {
      key: dedupeKey,
      kind: String(entry.kind || "page"),
      title: String(entry.title).trim(),
      subtitle: String(entry.subtitle || "").trim(),
      to: safeTo,
      ...(accountId ? { accountId } : {}),
      updatedAt: Date.now(),
    },
    ...existing,
  ].slice(0, MAX_RECENT_PALETTE_VISITS);
  const storageKey = resolveRecentPaletteStorageKey(scope, options);
  try {
    storage.setItem(storageKey, JSON.stringify(next));
    knownRecentStorageKeys.add(storageKey);
  } catch { /* ignore */ }
  return next;
}

function removeKeysByPrefix(storage, prefix) {
  const toRemove = new Set();
  if (typeof storage.length === "number" && typeof storage.key === "function") {
    for (let i = 0; i < storage.length; i += 1) {
      const key = storage.key(i);
      if (typeof key === "string" && key.startsWith(prefix)) toRemove.add(key);
    }
  }
  for (const key of knownRecentStorageKeys) {
    if (key.startsWith(prefix)) toRemove.add(key);
  }
  for (const key of toRemove) {
    storage.removeItem(key);
    knownRecentStorageKeys.delete(key);
  }
}

export function clearRecentPaletteVisits(storage = resolveStorage(), scope = "default", options = {}) {
  if (!storage || typeof storage.removeItem !== "function") return;
  const parsed = parseRecentScopeOptions(scope, options);
  try {
    const exactKey = resolveRecentPaletteStorageKey(scope, options);
    storage.removeItem(exactKey);
    knownRecentStorageKeys.delete(exactKey);
    if (parsed.clearLegacy) {
      storage.removeItem(`${RECENT_PALETTE_STORAGE_PREFIX}:${parsed.username}`);
      storage.removeItem(`${RECENT_PALETTE_STORAGE_PREFIX}:default`);
    }
    if (parsed.clearAll) {
      removeKeysByPrefix(storage, `${RECENT_PALETTE_STORAGE_PREFIX}:`);
    } else if (parsed.clearAllForAdminPath) {
      removeKeysByPrefix(storage, `${RECENT_PALETTE_STORAGE_PREFIX}:${encodeURIComponent(parsed.adminPath)}:`);
    }
  } catch { /* ignore */ }
}

export function clearRecentCommandItems(storage = resolveStorage(), options) {
  if (!storage || typeof storage.removeItem !== "function") return;
  if (options === undefined) {
    clearRecentPaletteVisits(storage, "default", { clearLegacy: true, clearAll: true });
    return;
  }
  if (typeof options === "string") {
    clearRecentPaletteVisits(storage, { username: options, clearLegacy: true });
    return;
  }
  const hasExplicitUser = Boolean(String(options?.username ?? options?.scope ?? "").trim());
  clearRecentPaletteVisits(storage, {
    ...options,
    username: options?.username ?? options?.scope ?? "default",
    clearLegacy: options?.clearLegacy ?? true,
    clearAllForAdminPath: options?.clearAllForAdminPath ?? options?.clearAllForBase ?? !hasExplicitUser,
  });
  if (hasExplicitUser) {
    const defaultKey = resolveRecentPaletteStorageKey("default", options);
    try {
      storage.removeItem(defaultKey);
      knownRecentStorageKeys.delete(defaultKey);
    } catch { /* ignore */ }
  }
}
