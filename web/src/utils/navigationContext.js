import { reactive } from "vue";
import { locale, tt } from "../i18n/index.js";

export const PORTAL_TITLES = Object.freeze({
  cockpit: "总览",
  approvals: "待办验证",
  tasks: "批量任务",
  accounts: "账号列表",
  devices: "受信任设备",
  family: "家庭共享",
  aliases: "隐私邮箱",
  pool: "邮箱池",
  inbox: "收件箱",
  records: "日志与审计",
  observability: "运行监测",
  security: "安全设置",
});

const PORTAL_TITLES_EN = Object.freeze({
  cockpit: "Overview",
  approvals: "Verifications",
  tasks: "Batch Tasks",
  accounts: "Accounts",
  devices: "Trusted Devices",
  family: "Family Sharing",
  aliases: "Hide My Email",
  pool: "Mailbox Pool",
  inbox: "Inbox",
  records: "Logs & Audit",
  observability: "Monitoring",
  security: "Security",
});

export function getPortalTitle(section) {
  if (locale.value === "en-US") {
    return PORTAL_TITLES_EN[section] || PORTAL_TITLES[section] || "";
  }
  return PORTAL_TITLES[section] || "";
}

export const DEEP_ROUTE_CONFIG = Object.freeze({
  "account-detail": { parent: "accounts", parentTitle: "账号列表", defaultTitle: "账号详情", defaultTitleEn: "Account Details", listSection: "accounts" },
  "account-new": { parent: "accounts", parentTitle: "账号列表", defaultTitle: "添加账号", defaultTitleEn: "Add Account", listSection: "accounts" },
  "account-edit": { parent: "account-detail", parentTitle: "账号详情", defaultTitle: "账号设置", defaultTitleEn: "Account Settings", listSection: "accounts" },
});

const SENSITIVE_QUERY_KEYS = new Set([
  "token",
  "share_token",
  "access_token",
  "refresh_token",
  "api_key",
  "apikey",
  "client_secret",
  "secret",
  "password",
  "passwd",
  "auth",
  "authorization",
  "code",
  "otp",
  "session",
  "session_id",
  "csrf",
]);
const SESSION_STORAGE_KEY = "icloud.admin.navContext.v1";

const state = reactive({
  listSnapshots: {},
  deepEntryOrigin: null,
  lastDetailSnapshot: null,
  pendingScrollRestore: null,
});

export function clearNavigationContext() {
  state.listSnapshots = {};
  state.deepEntryOrigin = null;
  state.lastDetailSnapshot = null;
  state.pendingScrollRestore = null;
  const storage = getSessionStorage();
  if (!storage) return;
  try {
    storage.removeItem(SESSION_STORAGE_KEY);
  } catch {
    // 忽略隐私模式异常
  }
}

function getSessionStorage() {
  try {
    return globalThis.sessionStorage || null;
  } catch {
    return null;
  }
}

function sanitizeQuery(rawQuery = {}) {
  const clean = {};
  if (!rawQuery || typeof rawQuery !== "object") return clean;
  for (const [key, val] of Object.entries(rawQuery)) {
    if (SENSITIVE_QUERY_KEYS.has(String(key).toLowerCase())) continue;
    if (val !== undefined) clean[key] = val;
  }
  return clean;
}

function buildSanitizedFullPath(route) {
  const path = String(route?.path || "/");
  const cleanQuery = sanitizeQuery(route?.query);
  const keys = Object.keys(cleanQuery);
  if (keys.length === 0) return path;
  const search = new URLSearchParams();
  for (const key of keys) {
    const rawVal = cleanQuery[key];
    if (Array.isArray(rawVal)) {
      for (const item of rawVal) {
        if (item !== undefined && item !== null) search.append(key, String(item));
      }
    } else if (rawVal !== null && rawVal !== "") {
      search.set(key, String(rawVal));
    }
  }
  const qs = search.toString();
  return qs ? `${path}?${qs}` : path;
}

export function isDeepRoute(route) {
  if (!route) return false;
  return Boolean(route.meta?.parent || DEEP_ROUTE_CONFIG[String(route.name || "")]);
}

export function resolvePortalSection(route) {
  const name = String(route?.name || "");
  if (PORTAL_TITLES[name]) return name;
  const path = String(route?.path || "");
  if (path === "/" || path === "/cockpit") return "cockpit";
  const seg = path.replace(/^\/+/, "").split("/")[0];
  return PORTAL_TITLES[seg] ? seg : "";
}

export function captureCurrentScrollPosition(customReader) {
  if (typeof customReader === "function") {
    const custom = customReader() || {};
    return {
      scrollTop: Math.max(0, Math.trunc(Number(custom.scrollTop) || 0)),
      scrollLeft: Math.max(0, Math.trunc(Number(custom.scrollLeft) || 0)),
      tableScrollTop: Math.max(0, Math.trunc(Number(custom.tableScrollTop) || 0)),
    };
  }
  if (typeof window === "undefined") {
    return { scrollTop: 0, scrollLeft: 0, tableScrollTop: 0 };
  }
  const scrollTop = Math.max(0, Math.round(window.scrollY || window.pageYOffset || 0));
  const scrollLeft = Math.max(0, Math.round(window.scrollX || window.pageXOffset || 0));
  let tableScrollTop = 0;
  if (typeof document !== "undefined") {
    const viewport = document.querySelector(".virtual-data-table__viewport, .el-table-v2__body");
    if (viewport && Number.isFinite(viewport.scrollTop)) {
      tableScrollTop = Math.max(0, Math.round(viewport.scrollTop));
    }
  }
  return { scrollTop, scrollLeft, tableScrollTop };
}

function scheduleInnerTableScrollRestore(tableScrollTop) {
  const top = Math.max(0, Math.trunc(Number(tableScrollTop) || 0));
  if (top <= 0 || typeof window === "undefined" || typeof document === "undefined") return;
  const apply = () => {
    const viewport = document.querySelector(".virtual-data-table__viewport, .el-table-v2__body");
    if (viewport) viewport.scrollTop = top;
  };
  if (typeof window.requestAnimationFrame === "function") {
    window.requestAnimationFrame(() => window.requestAnimationFrame(apply));
  } else {
    apply();
  }
}

function createRouteSnapshot(route, scroll = {}, extra = {}) {
  const section = resolvePortalSection(route);
  const cleanQuery = sanitizeQuery(route?.query);
  const fullPath = buildSanitizedFullPath(route);
  const title =
    getPortalTitle(section) ||
    String(route?.meta?.title || "") ||
    DEEP_ROUTE_CONFIG[String(route?.name || "")]?.defaultTitle ||
    tt("上一页", "Previous page");
  return {
    name: String(route?.name || ""),
    section,
    title,
    path: String(route?.path || "/"),
    fullPath,
    query: cleanQuery,
    hasStatefulQuery: Object.keys(cleanQuery).length > 0,
    scrollTop: Math.max(0, Math.trunc(Number(scroll.scrollTop) || 0)),
    scrollLeft: Math.max(0, Math.trunc(Number(scroll.scrollLeft) || 0)),
    tableScrollTop: Math.max(0, Math.trunc(Number(scroll.tableScrollTop) || 0)),
    updatedAt: Date.now(),
    ...extra,
  };
}

function persistState() {
  const storage = getSessionStorage();
  if (!storage) return;
  try {
    storage.setItem(
      SESSION_STORAGE_KEY,
      JSON.stringify({
        listSnapshots: state.listSnapshots,
        deepEntryOrigin: state.deepEntryOrigin,
        lastDetailSnapshot: state.lastDetailSnapshot,
      }),
    );
  } catch {
    // 忽略隐私模式或配额异常
  }
}

function hydrateState() {
  const storage = getSessionStorage();
  if (!storage) return;
  try {
    const raw = storage.getItem(SESSION_STORAGE_KEY);
    if (!raw) return;
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === "object") {
      state.listSnapshots = parsed.listSnapshots && typeof parsed.listSnapshots === "object" ? parsed.listSnapshots : {};
      state.deepEntryOrigin = parsed.deepEntryOrigin || null;
      state.lastDetailSnapshot = parsed.lastDetailSnapshot || null;
    }
  } catch {
    // 忽略损坏快照
  }
}

hydrateState();

export function recordNavigationTransition(to, from, options = {}) {
  if (!from || (!from.name && (!Array.isArray(from.matched) || from.matched.length === 0))) {
    return;
  }
  if (from.meta?.public || from.name === "login" || from.name === "admin-not-found") {
    return;
  }

  const scroll = options.scroll || captureCurrentScrollPosition(options.scrollReader);
  const fromDeep = isDeepRoute(from);
  const toDeep = isDeepRoute(to);

  if (!fromDeep) {
    const section = resolvePortalSection(from);
    if (section) {
      const snapshot = createRouteSnapshot(from, scroll);
      state.listSnapshots[section] = snapshot;
      if (toDeep) {
        state.deepEntryOrigin = snapshot;
        const toId = String(to?.params?.id || "");
        if (!toId || state.lastDetailSnapshot?.accountId !== toId) {
          state.lastDetailSnapshot = null;
        }
      }
    }
  } else {
    if (from.name === "account-detail" && from.params?.id) {
      state.lastDetailSnapshot = createRouteSnapshot(from, scroll, {
        accountId: String(from.params.id),
        detailTitle: String(options.currentTitle || "").trim(),
      });
    }
    if (!toDeep) {
      const targetSection = resolvePortalSection(to);
      const candidate =
        (state.deepEntryOrigin && state.deepEntryOrigin.path === to?.path ? state.deepEntryOrigin : null) ||
        (targetSection ? state.listSnapshots[targetSection] : null);
      if (candidate && candidate.fullPath === buildSanitizedFullPath(to)) {
        state.pendingScrollRestore = candidate;
      }
      state.deepEntryOrigin = null;
      state.lastDetailSnapshot = null;
    }
  }
  persistState();
}

export function resolveParentListTarget(sectionOrRouteName = "accounts") {
  const saved = state.listSnapshots[sectionOrRouteName];
  if (saved?.fullPath) return saved.fullPath;
  return { name: sectionOrRouteName };
}

function formatBackLabel(targetTitle) {
  return tt(`返回${targetTitle}`, `Back to ${targetTitle}`);
}

function resolveSnapshotTitle(snap, fallbackZh = "原列表", fallbackEn = "List") {
  if (snap?.section) {
    const portal = getPortalTitle(snap.section);
    if (portal) return portal;
  }
  return snap?.title || tt(fallbackZh, fallbackEn);
}

function resolveSnapshotForRoute(currentRoute) {
  const routeName = String(currentRoute?.name || "");
  const config = DEEP_ROUTE_CONFIG[routeName] || {};
  const listSection = String(currentRoute?.meta?.listSection || config.listSection || "accounts");
  const listTitle = getPortalTitle(listSection) || tt("账号列表", "Accounts");

  if (routeName === "account-edit") {
    const accountId = String(currentRoute?.params?.id || "");
    if (accountId && state.lastDetailSnapshot?.accountId === accountId) {
      return {
        target: state.lastDetailSnapshot.fullPath,
        label: tt("返回账号详情", "Back to Account Details"),
        snapshot: state.lastDetailSnapshot,
      };
    }
    if (state.deepEntryOrigin?.fullPath) {
      return {
        target: state.deepEntryOrigin.fullPath,
        label: formatBackLabel(resolveSnapshotTitle(state.deepEntryOrigin)),
        snapshot: state.deepEntryOrigin,
      };
    }
    if (state.listSnapshots[listSection]?.fullPath) {
      return {
        target: state.listSnapshots[listSection].fullPath,
        label: formatBackLabel(listTitle),
        snapshot: state.listSnapshots[listSection],
      };
    }
    return {
      target: accountId ? { name: "account-detail", params: { id: accountId } } : { name: listSection },
      label: accountId ? tt("返回账号详情", "Back to Account Details") : formatBackLabel(listTitle),
      snapshot: null,
    };
  }

  if (routeName === "account-new") {
    const parentId = String(currentRoute?.query?.parent_account_id || "");
    if (parentId && state.lastDetailSnapshot?.accountId === parentId) {
      return {
        target: state.lastDetailSnapshot.fullPath,
        label: tt("返回主号详情", "Back to Organizer Account"),
        snapshot: state.lastDetailSnapshot,
      };
    }
  }

  if (state.deepEntryOrigin?.fullPath) {
    return {
      target: state.deepEntryOrigin.fullPath,
      label: formatBackLabel(resolveSnapshotTitle(state.deepEntryOrigin)),
      snapshot: state.deepEntryOrigin,
    };
  }

  if (state.listSnapshots[listSection]?.fullPath) {
    return {
      target: state.listSnapshots[listSection].fullPath,
      label: formatBackLabel(listTitle),
      snapshot: state.listSnapshots[listSection],
    };
  }

  const fallbackParent = String(currentRoute?.meta?.parent || config.parent || listSection);
  const fallbackTitle =
    getPortalTitle(fallbackParent) ||
    (locale.value === "en-US" ? currentRoute?.meta?.titleEn : currentRoute?.meta?.parentTitle) ||
    listTitle;
  return {
    target: { name: fallbackParent },
    label: formatBackLabel(fallbackTitle),
    snapshot: null,
  };
}

export function resolveStatefulBackTarget(currentRoute) {
  return resolveSnapshotForRoute(currentRoute).target;
}

export function buildBreadcrumbModel(currentRoute, pageHeader = {}) {
  if (!isDeepRoute(currentRoute)) {
    return { visible: false, items: [], backTarget: null, backLabel: "", preservedHint: "" };
  }
  const routeName = String(currentRoute?.name || "");
  const config = DEEP_ROUTE_CONFIG[routeName] || {};
  const listSection = String(currentRoute?.meta?.listSection || config.listSection || "accounts");
  const resolved = resolveSnapshotForRoute(currentRoute);
  const snap = resolved.snapshot;
  const hasPreservedState = Boolean(snap && (snap.hasStatefulQuery || snap.scrollTop > 0 || snap.tableScrollTop > 0));
  const preservedHint = hasPreservedState ? tt("保持筛选与位置", "Filters & scroll kept") : "";

  const items = [];
  const origin = state.deepEntryOrigin;
  if (origin && origin.section && origin.section !== listSection) {
    items.push({
      key: `origin:${origin.section}`,
      label: resolveSnapshotTitle(origin),
      to: origin.fullPath,
      current: false,
    });
  }
  items.push({
    key: `section:${listSection}`,
    label: getPortalTitle(listSection) || tt("账号列表", "Accounts"),
    to: resolveParentListTarget(listSection),
    current: false,
  });

  if (routeName === "account-edit" && currentRoute?.params?.id) {
    const id = String(currentRoute.params.id);
    const detailSnap = state.lastDetailSnapshot?.accountId === id ? state.lastDetailSnapshot : null;
    items.push({
      key: `detail:${id}`,
      label: detailSnap?.detailTitle || tt(`账号 #${id}`, `Account #${id}`),
      to: detailSnap?.fullPath || { name: "account-detail", params: { id } },
      current: false,
    });
  }

  const defaultTitle = locale.value === "en-US" ? (config.defaultTitleEn || config.defaultTitle) : config.defaultTitle;
  const routeTitle = locale.value === "en-US" ? (currentRoute?.meta?.titleEn || currentRoute?.meta?.title) : currentRoute?.meta?.title;
  let currentLabel = String(pageHeader?.title || routeTitle || defaultTitle || tt("详情", "Details")).trim();
  if (routeName === "account-new" && String(currentRoute?.query?.role || "") === "member") {
    currentLabel = tt("添加家庭子号", "Add Family Member");
  }
  items.push({ key: "current", label: currentLabel, to: null, current: true });

  return {
    visible: true,
    items,
    backTarget: resolved.target,
    backLabel: resolved.label,
    preservedHint,
  };
}

export function navigateBackWithContext(router, currentRoute) {
  const target = resolveStatefulBackTarget(currentRoute);
  return router.push(target);
}

export function consumeSavedScrollForRoute(to, savedPosition) {
  if (savedPosition) {
    const section = resolvePortalSection(to);
    const snap = section ? state.listSnapshots[section] : null;
    if (snap?.tableScrollTop > 0) scheduleInnerTableScrollRestore(snap.tableScrollTop);
    state.pendingScrollRestore = null;
    return savedPosition;
  }
  const pending = state.pendingScrollRestore;
  if (pending && pending.fullPath === buildSanitizedFullPath(to)) {
    state.pendingScrollRestore = null;
    if (pending.tableScrollTop > 0) scheduleInnerTableScrollRestore(pending.tableScrollTop);
    return { left: pending.scrollLeft || 0, top: pending.scrollTop || 0 };
  }
  state.pendingScrollRestore = null;
  return { top: 0 };
}

export function useNavigationContextState() {
  return state;
}
