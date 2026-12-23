import { createMemoryHistory, createRouter, createWebHistory } from "vue-router";

import { setUnauthorizedHandler } from "../api/client.js";
import { useAuth } from "../stores/auth.js";
import { setPageHeader, usePageHeader } from "../stores/page.js";
import {
  buildLoginRedirect,
  loginNoticeRequiresExplicitLogin,
} from "../utils/authFlow.js";
import {
  consumeSavedScrollForRoute,
  recordNavigationTransition,
} from "../utils/navigationContext.js";
import { ADMIN_BASE_PATH } from "../utils/runtimePath.js";
import { preloadRoute } from "../utils/routePreload.js";

export const routes = [
  {
    path: "/login",
    name: "login",
    component: () => import("../views/LoginView.vue"),
    meta: { title: "登录", titleEn: "Sign In", public: true },
  },
  {
    path: "/",
    component: () => import("../layouts/AdminLayout.vue"),
    meta: { requiresAuth: true },
    children: [
      {
        path: "cockpit",
        alias: [""],
        name: "cockpit",
        component: () => import("../views/DashboardView.vue"),
        meta: {
          title: "总览",
          titleEn: "Overview",
          subtitle: "收信状态、邮箱池余量与最近动态",
          subtitleEn: "Mail health, pool capacity, and live activity",
        },
      },
      {
        path: "approvals",
        name: "approvals",
        component: () => import("../views/ChallengesInboxView.vue"),
        meta: {
          title: "待办验证",
          titleEn: "Verifications",
          subtitle: "处理登录验证码与新设备审批",
          subtitleEn: "Complete sign-in codes and device approvals",
        },
      },
      {
        path: "tasks",
        name: "tasks",
        component: () => import("../views/TasksCenterView.vue"),
        meta: {
          title: "批量任务",
          titleEn: "Batch Tasks",
          subtitle: "查看与管理后台批量任务进度",
          subtitleEn: "Track and control background batch jobs",
        },
      },
      {
        path: "accounts",
        name: "accounts",
        component: () => import("../views/AccountsView.vue"),
        meta: {
          title: "账号列表",
          titleEn: "Accounts",
          subtitle: "管理 Apple 主号、家庭子号与收信连接",
          subtitleEn: "Manage Apple accounts, family members, and mail links",
        },
      },
      {
        path: "accounts/new",
        name: "account-new",
        component: () => import("../views/AccountFormView.vue"),
        meta: {
          title: "添加账号",
          titleEn: "Add Account",
          subtitle: "一键登录 Apple 账号或手动配置 IMAP",
          subtitleEn: "Sign in with Apple ID or configure IMAP manually",
          parent: "accounts",
          parentTitle: "账号列表",
          listSection: "accounts",
        },
      },
      {
        path: "accounts/:id/edit",
        name: "account-edit",
        component: () => import("../views/AccountFormView.vue"),
        meta: {
          title: "账号设置",
          titleEn: "Account Settings",
          subtitle: "修改收信方式、角色、代理与登录凭据",
          subtitleEn: "Update mail delivery, role, proxy, and credentials",
          parent: "account-detail",
          parentTitle: "账号详情",
          listSection: "accounts",
        },
      },
      {
        path: "accounts/:id",
        name: "account-detail",
        component: () => import("../views/AccountDetailView.vue"),
        meta: {
          title: "账号详情",
          titleEn: "Account Details",
          subtitle: "收信状态、隐私邮箱与家庭套餐",
          subtitleEn: "Delivery status, aliases, and family plan",
          dynamicTitle: true,
          parent: "accounts",
          parentTitle: "账号列表",
          listSection: "accounts",
        },
      },
      {
        path: "devices",
        name: "devices",
        component: () => import("../views/TrustedDevicesView.vue"),
        meta: {
          title: "受信任设备",
          titleEn: "Trusted Devices",
          subtitle: "虚拟设备身份、推送保活与登录验证码",
          subtitleEn: "Virtual device profiles, push keepalive, and 2FA codes",
        },
      },
      {
        path: "family",
        name: "family",
        component: () => import("../views/FamilyOverviewView.vue"),
        meta: {
          title: "家庭共享",
          titleEn: "Family Sharing",
          subtitle: "家庭组成员、邀请与 iCloud+ 空间分配",
          subtitleEn: "Family members, invitations, and iCloud+ storage",
        },
      },
      {
        path: "aliases",
        name: "aliases",
        component: () => import("../views/AliasesView.vue"),
        meta: {
          title: "隐私邮箱",
          titleEn: "Hide My Email",
          subtitle: "检索与管理全部隐私邮箱地址及状态",
          subtitleEn: "Browse and manage all Hide My Email addresses",
        },
      },
      {
        path: "pool",
        name: "pool",
        component: () => import("../views/PoolView.vue"),
        meta: {
          title: "邮箱池",
          titleEn: "Mailbox Pool",
          subtitle: "管理项目密钥、邮箱分配与取码租约",
          subtitleEn: "Manage project API keys, allocations, and leases",
        },
      },
      {
        path: "inbox",
        name: "inbox",
        component: () => import("../views/MailboxInboxView.vue"),
        meta: {
          title: "收件箱",
          titleEn: "Inbox",
          subtitle: "查看实时邮件、复制验证码与分享收件链接",
          subtitleEn: "Read incoming mail, copy codes, and share view links",
        },
      },
      {
        path: "records",
        name: "records",
        component: () => import("../views/RecordsCenterView.vue"),
        meta: {
          title: "日志与审计",
          titleEn: "Logs & Audit",
          subtitle: "查看操作记录、同步历史与系统日志",
          subtitleEn: "Inspect operator audit trail, sync history, and runtime logs",
        },
      },
      {
        path: "observability",
        name: "observability",
        component: () => import("../views/ObservabilityView.vue"),
        meta: {
          title: "运行监测",
          titleEn: "Monitoring",
          subtitle: "检查服务连通性、收信时延与资源用量",
          subtitleEn: "Check service health, mail latency, and resource usage",
        },
      },
      {
        path: "security",
        name: "security",
        component: () => import("../views/SecurityView.vue"),
        meta: {
          title: "安全设置",
          titleEn: "Security",
          subtitle: "登录密码、操作员权限与数据加密状态",
          subtitleEn: "Password, operator roles, and encryption keyring",
        },
      },
      {
        path: "dashboard",
        name: "dashboard",
        redirect: (to) => ({ path: "/cockpit", query: to.query }),
      },
      {
        path: "trusted-devices",
        name: "trusted-devices",
        redirect: (to) => ({ path: "/devices", query: to.query }),
      },
      {
        path: "challenges",
        name: "challenges",
        redirect: (to) => ({ path: "/approvals", query: to.query }),
      },
      {
        path: "audit",
        name: "audit",
        redirect: (to) => ({
          path: "/records",
          query: { ...to.query, tab: "audit" },
        }),
      },
      {
        path: "logs",
        name: "logs",
        redirect: (to) => ({
          path: "/records",
          query: { ...to.query, tab: "runtime" },
        }),
      },
      {
        path: "ops",
        name: "ops",
        redirect: (to) => {
          if (to.query?.tab === "unattributed") {
            return {
              path: "/inbox",
              query: { ...to.query, tab: "unattributed" },
            };
          }
          if (to.query?.tab === "keyring") {
            return {
              path: "/security",
              query: { ...to.query, tab: "keyring" },
            };
          }
          return { path: "/observability", query: to.query };
        },
      },
    ],
  },
  {
    path: "/:pathMatch(.*)*",
    name: "admin-not-found",
    component: () => import("../views/NotFoundView.vue"),
    meta: { title: "页面不存在", titleEn: "Page Not Found", public: true },
  },
];

const router = createRouter({
  history:
    typeof window !== "undefined" && window.history
      ? createWebHistory(`${ADMIN_BASE_PATH}/`)
      : createMemoryHistory(`${ADMIN_BASE_PATH}/`),
  routes,
  scrollBehavior(to, _from, savedPosition) {
    return consumeSavedScrollForRoute(to, savedPosition);
  },
});

const auth = useAuth();
const pageHeader = usePageHeader();

export const DYNAMIC_CHUNK_ERROR_RE =
  /Failed to fetch dynamically imported module|Importing a module script failed|Unable to preload CSS|error loading dynamically imported module/i;
export const CHUNK_RELOAD_COOLDOWN_MS = 60_000;

export function isDynamicChunkLoadError(error) {
  const text = String(error?.message || error || "");
  return DYNAMIC_CHUNK_ERROR_RE.test(text);
}

export function resolveChunkReloadTargetUrl(to, win = typeof window !== "undefined" ? window : null) {
  const fullPath = String(to?.fullPath || "").trim();
  if (!fullPath) return "";
  const currentPathname = String(win?.location?.pathname || "");
  if (
    ADMIN_BASE_PATH &&
    currentPathname.startsWith(ADMIN_BASE_PATH) &&
    fullPath.startsWith("/") &&
    fullPath !== ADMIN_BASE_PATH &&
    !fullPath.startsWith(`${ADMIN_BASE_PATH}/`)
  ) {
    return `${ADMIN_BASE_PATH}${fullPath}`;
  }
  return fullPath;
}

export function tryRecoverDynamicChunkError(
  error,
  to,
  {
    win = typeof window !== "undefined" ? window : null,
    nowMs,
    now,
  } = {},
) {
  const effectiveNowMs = Number.isFinite(Number(nowMs)) ? Number(nowMs) : Number.isFinite(Number(now)) ? Number(now) : Date.now();
  if (!isDynamicChunkLoadError(error) || !win?.location?.assign) return false;
  const fullPath = String(to?.fullPath || "").trim();
  if (!fullPath) return false;
  const storageKey = `icloud:chunk-reload:${fullPath}`;
  const stamp = String(effectiveNowMs);
  try {
    const storage = win.sessionStorage;
    if (!storage || typeof storage.getItem !== "function" || typeof storage.setItem !== "function") {
      return false;
    }
    const lastTs = Number(storage.getItem(storageKey)) || 0;
    if (lastTs > 0 && effectiveNowMs - lastTs < CHUNK_RELOAD_COOLDOWN_MS) {
      return false;
    }
    storage.setItem(storageKey, stamp);
    if (storage.getItem(storageKey) !== stamp) {
      return false;
    }
  } catch {
    // Storage restricted/unavailable (including sessionStorage getter throwing SecurityError):
    // skip auto-reload to prevent infinite reload loops; keep manual recovery banner.
    return false;
  }
  const targetUrl = resolveChunkReloadTargetUrl(to, win);
  if (!targetUrl) return false;
  win.location.assign(targetUrl);
  return true;
}

export function applyRoutePageHeader(to) {
  if (!to?.meta) return;
  setPageHeader(to.meta.title || "", to.meta.subtitle || "", {
    titleEn: to.meta.titleEn,
    subtitleEn: to.meta.subtitleEn,
  });
}

function syncPageHeaderWithCommittedRoute() {
  const committed = router.currentRoute.value;
  if (committed?.matched?.length && !committed.meta?.dynamicTitle) {
    applyRoutePageHeader(committed);
  }
}

router.beforeEach(async (to, from) => {
  recordNavigationTransition(to, from, { currentTitle: pageHeader.title });
  preloadRoute(to);
  if (!to.matched.some((record) => record.meta.requiresAuth)) {
    if (
      to.name === "login" &&
      auth.isAuthenticated.value &&
      !loginNoticeRequiresExplicitLogin(String(to.query.notice || ""))
    ) {
      return { name: "cockpit", replace: true };
    }
    return true;
  }

  try {
    if (await auth.ensureSession()) {
      return true;
    }
  } catch (error) {
    return buildLoginRedirect(error?.code, to.fullPath);
  }
  return buildLoginRedirect(auth.state.lastSessionErrorCode, to.fullPath);
});

router.afterEach((to, _from, failure) => {
  if (failure) {
    syncPageHeaderWithCommittedRoute();
    return;
  }
  if (!to.meta.dynamicTitle) {
    applyRoutePageHeader(to);
  }
});

router.onError((error, to) => {
  syncPageHeaderWithCommittedRoute();
  if (typeof window !== "undefined") {
    if (typeof window.dispatchEvent === "function") {
      window.dispatchEvent(new Event("icloud:startup-error"));
    }
    tryRecoverDynamicChunkError(error, to, { win: window });
  }
});

setUnauthorizedHandler((error) => {
  const current = router.currentRoute.value;
  auth.clearSession({ errorCode: error?.code || "" });
  if (current.name !== "login") {
    router.replace(buildLoginRedirect(error?.code, current.fullPath));
  }
});

export default router;
