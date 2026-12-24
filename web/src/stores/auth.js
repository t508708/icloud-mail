import { computed, reactive } from "vue";

import {
  getLoginCsrf,
  getSession,
  login as loginRequest,
  logout as logoutRequest,
} from "../api/admin.js";
import { clearApiCache } from "../api/client.js";
import { consumeSessionBootstrap } from "../utils/sessionBootstrap.js";
import { clearRecentCommandItems } from "../utils/glossaryCommandIndex.js";
import { clearRecentInboxLookups } from "../utils/inbox.js";
import { ADMIN_BASE_PATH, detectAdminBasePath } from "../utils/runtimePath.js";

const state = reactive({
  id: null,
  username: "",
  role: "",
  roleTemplate: "",
  poolClientId: "",
  permissions: null,
  accountPermissions: null,
  csrfToken: "",
  loginCsrfToken: "",
  sessionChecked: false,
  lastSessionErrorCode: "",
});

let sessionPromise = null;
let bootstrapAvailable = true;

function discardBootstrap() {
  bootstrapAvailable = false;
  consumeSessionBootstrap();
}

function applySession(session) {
  sessionPromise = null;
  clearApiCache("session-applied");
  state.id = Number.isInteger(session?.id) && session.id > 0 ? session.id : null;
  state.username = session?.username || "";
  state.role = session?.role || "";
  state.roleTemplate = session?.roleTemplate || "";
  state.poolClientId = session?.poolClientId || "";
  state.permissions = Array.isArray(session?.permissions)
    ? session.permissions
    : null;
  state.accountPermissions =
    session?.accountPermissions && typeof session.accountPermissions === "object"
      ? session.accountPermissions
      : null;
  state.csrfToken = session?.csrfToken || "";
  state.loginCsrfToken = "";
  state.sessionChecked = true;
  state.lastSessionErrorCode = "";
}

function clearSession({ checked = true, errorCode = "" } = {}) {
  sessionPromise = null;
  clearApiCache("session-cleared");
  const previousUsername = state.username;
  clearRecentInboxLookups(undefined, {
    adminBasePath: ADMIN_BASE_PATH,
    username: previousUsername,
    clearLegacy: true,
    clearAllForBase: !previousUsername,
  });
  clearRecentCommandItems(undefined, {
    adminPath: detectAdminBasePath(),
    username: previousUsername,
    clearLegacy: true,
    clearAllForAdminPath: !previousUsername,
  });
  discardBootstrap();
  state.id = null;
  state.username = "";
  state.role = "";
  state.roleTemplate = "";
  state.poolClientId = "";
  state.permissions = null;
  state.accountPermissions = null;
  state.csrfToken = "";
  state.sessionChecked = checked;
  state.lastSessionErrorCode = errorCode;
}

function hasGlobalPermission(permission) {
  if (!Array.isArray(state.permissions)) {
    return state.role === "" || state.role === "admin";
  }
  return state.permissions.includes("*") || state.permissions.includes(permission);
}

function hasScopedAccountPermission(permission) {
  if (!state.accountPermissions || typeof state.accountPermissions !== "object") {
    return false;
  }
  return Object.values(state.accountPermissions).some(
    (list) => Array.isArray(list) && (list.includes("*") || list.includes(permission)),
  );
}

function can(permission) {
  if (!permission) return Boolean(state.username && state.csrfToken);
  if (!state.username || !state.csrfToken) return false;
  if (state.role === "super_admin") return true;
  if (hasGlobalPermission(permission)) return true;
  if (permission === "view" && hasScopedAccountPermission("view")) return true;
  return false;
}

function canAccount(accountId, permission) {
  if (!permission) return Boolean(state.username && state.csrfToken);
  if (!state.username || !state.csrfToken) return false;
  if (state.role === "super_admin") return true;
  const key = accountId != null ? String(accountId) : "";
  if (
    key &&
    key !== "0" &&
    state.accountPermissions &&
    Object.hasOwn(state.accountPermissions, key)
  ) {
    const scoped = state.accountPermissions[key];
    return Array.isArray(scoped) && (scoped.includes("*") || scoped.includes(permission));
  }
  return hasGlobalPermission(permission);
}

async function ensureSession({ force = false } = {}) {
  if (!force && state.sessionChecked) {
    return Boolean(state.username && state.csrfToken);
  }
  if (sessionPromise) {
    return sessionPromise;
  }

  if (force) discardBootstrap();
  if (bootstrapAvailable) {
    bootstrapAvailable = false;
    const session = consumeSessionBootstrap();
    if (session) {
      applySession(session);
      return true;
    }
  }

  const pending = getSession()
    .then((session) => {
      if (sessionPromise !== pending) return false;
      applySession(session);
      return Boolean(state.username && state.csrfToken);
    })
    .catch((error) => {
      if (sessionPromise !== pending) return false;
      clearSession({ errorCode: error?.code || "" });
      if (error?.status === 401) {
        return false;
      }
      throw error;
    });
  sessionPromise = pending;
  return pending;
}

async function prepareLogin() {
  const token = await getLoginCsrf();
  state.loginCsrfToken = token || "";
  if (!state.username) {
    state.csrfToken = state.loginCsrfToken;
  }
  return state.loginCsrfToken;
}

async function login(username, password) {
  discardBootstrap();
  let token = state.loginCsrfToken || (!state.username ? state.csrfToken : "");
  if (!token) {
    token = await prepareLogin();
  }
  const session = await loginRequest(username, password, token);
  applySession(session);
  return session;
}

async function logout({ checked = false } = {}) {
  const previousUsername = state.username;
  discardBootstrap();
  try {
    await logoutRequest(state.csrfToken);
  } catch (error) {
    clearApiCache("logout-failed");
    throw error;
  } finally {
    clearRecentInboxLookups(undefined, {
      adminBasePath: ADMIN_BASE_PATH,
      username: previousUsername,
      clearLegacy: true,
    });
    clearRecentCommandItems(undefined, {
      adminPath: detectAdminBasePath(),
      username: previousUsername,
      clearLegacy: true,
      clearAllForAdminPath: !previousUsername,
    });
  }
  clearSession({ checked: Boolean(checked) });
}

function canAnyAccount(permission) {
  if (!permission) return Boolean(state.username && state.csrfToken);
  if (!state.username || !state.csrfToken) return false;
  return can(permission) || hasScopedAccountPermission(permission);
}

export function useAuth() {
  return {
    state,
    can,
    canAccount,
    canAnyAccount,
    hasScopedAccountPermission,
    permissionsLoaded: computed(() => Array.isArray(state.permissions)),
    isAuthenticated: computed(() => Boolean(state.username && state.csrfToken)),
    ensureSession,
    prepareLogin,
    login,
    logout,
    clearSession,
  };
}
