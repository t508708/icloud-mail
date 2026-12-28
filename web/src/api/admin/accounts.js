import { apiRequest } from "../client.js";
import {
  firstDefined,
  integerAtLeast,
  listQuery,
  normalizeListPage,
} from "../helpers.js";
import { normalizeAutoLoginConfig } from "../../utils/autoLogin.js";
import { ACCOUNTS_SORT_KEYS, resolveSortQuery } from "../../utils/listSort.js";
import {
  normalizeAccount,
  normalizeAccountReadiness,
  normalizeAccountRole,
  normalizeAccountWarmup,
  normalizeFamilyRiskObservation,
  normalizeAppleDevicePreset,
  normalizeAPSDevicePreview,
  normalizeAPSStatus,
  normalizeHMEConnection,
  normalizeNativeAuthStatus,
  normalizeTrustedDeviceItem,
} from "./normalizers.js";
import { normalizeWebKeepaliveMeta } from "./deviceAndStoreNormalizers.js";
import {
  appleSessionResult,
  collectOffsetPages,
  normalizeAccountDetail,
  normalizeMailTransportValue,
  normalizeNativeAuthActionResult,
} from "./shared.js";

function withWebKeepalive(account, rawSource) {
  if (!account || typeof account !== "object") return account;
  const meta = normalizeWebKeepaliveMeta(rawSource || account);
  return {
    ...account,
    webKeepalive: meta,
    webKeepaliveEnabled: meta.enabled,
    webKeepaliveStatus: meta.status,
    webKeepaliveViaDevice: meta.viaDevice,
    lastWebKeepaliveAt: meta.lastAt,
    nextWebKeepaliveAt: meta.nextAt,
  };
}

function normalizeAccountWithKeepalive(raw) {
  return withWebKeepalive(normalizeAccount(raw), raw);
}

function withDetailWebKeepalive(detail, rawData) {
  if (!detail || typeof detail !== "object") return detail;
  const rawAccount = rawData?.account || rawData;
  const warmup = normalizeAccountWarmup(rawData?.warmup || rawData?.Warmup) || detail?.warmup || null;
  const familyObserve = normalizeFamilyRiskObservation(
    rawData?.family_observe || rawData?.familyObserve || rawData?.FamilyObserve,
  );
  const meta = normalizeWebKeepaliveMeta(rawAccount?.web_keepalive || rawAccount?.web_keepalive_status || rawAccount?.last_web_keepalive_at || rawAccount?.web_keepalive_enabled !== undefined || rawAccount?.web_session_keepalive ? rawAccount : rawData);
  return {
    ...detail,
    warmup,
    familyObserve,
    webKeepalive: meta,
    account: detail.account
      ? {
          ...withWebKeepalive(detail.account, rawAccount),
          warmup: warmup || detail.account?.warmup || null,
          familyObserve,
        }
      : detail.account,
  };
}

function normalizeAccountPermissionsMap(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const out = {};
  for (const [key, list] of Object.entries(raw)) {
    if (Array.isArray(list)) {
      out[String(key)] = list.map(String);
    }
  }
  return out;
}

function authData(data = {}) {
  const admin = data.admin && typeof data.admin === "object" ? data.admin : data;
  const rawPerms = admin?.permissions ?? data.permissions ?? null;
  const rawId = Number(admin?.id ?? data.id ?? 0);
  return {
    id: Number.isInteger(rawId) && rawId > 0 ? rawId : null,
    username: admin?.username || data.username || "",
    role: admin?.role || data.role || "",
    roleTemplate: admin?.role_template || admin?.roleTemplate || "",
    poolClientId: admin?.pool_client_id || admin?.poolClientId || "",
    permissions: Array.isArray(rawPerms) ? rawPerms.map(String) : null,
    accountPermissions: normalizeAccountPermissionsMap(
      admin?.account_permissions ?? admin?.accountPermissions ?? data.account_permissions,
    ),
    csrfToken: data.csrf_token || data.csrfToken || "",
    expiresAt: data.expires_at || data.expiresAt || null,
  };
}

export async function getLoginCsrf() {
  const data = await apiRequest("/auth/csrf", { handleUnauthorized: false });
  return data?.csrf_token || data?.csrfToken || "";
}

export async function login(username, password, csrfToken) {
  const data = await apiRequest("/auth/login", {
    method: "POST",
    body: { username, password },
    csrfToken,
    handleUnauthorized: false,
  });
  return authData(data);
}

export async function getSession() {
  return authData(
    await apiRequest("/auth/session", { handleUnauthorized: false }),
  );
}

export function logout(csrfToken) {
  return apiRequest("/auth/logout", { method: "POST", csrfToken });
}

export function updatePassword(payload, csrfToken) {
  return apiRequest("/auth/password", {
    method: "PUT",
    body: payload,
    csrfToken,
  });
}

export async function getAccountPage(params = {}, requestOptions = {}) {
  const signal = requestOptions?.signal || params?.signal;
  const query = listQuery(params, {
    query: params.query,
    mailbox_type: String(params.mailboxType ?? params.mailbox_type ?? "").trim().toLowerCase(),
    health_bucket: params.healthBucket && params.healthBucket !== "all" ? params.healthBucket : "",
    capability: params.capability || "",
    capability_state:
      params.capability && params.capabilityState && params.capabilityState !== "all"
        ? params.capabilityState
        : "",
    aps_expiring: params.apsExpiring ? "1" : "",
    account_role:
      params.accountRole && params.accountRole !== "all"
        ? params.accountRole
        : "",
    alias_bucket:
      params.aliasBucket && params.aliasBucket !== "all"
        ? params.aliasBucket
        : "",
    family_status:
      params.familyStatus && params.familyStatus !== "all"
        ? params.familyStatus
        : "",
    ...resolveSortQuery(params, ACCOUNTS_SORT_KEYS),
  });
  const bypassCache = Boolean(requestOptions?.bypassCache || params?.bypassCache);
  const timeoutMs = requestOptions?.timeoutMs ?? params?.timeoutMs;
  const data = await apiRequest(`/accounts?${query}`, { signal, bypassCache, timeoutMs });
  return normalizeListPage(data, normalizeAccountWithKeepalive, ["accounts", "items"], params);
}

export function getAllAccounts(options = {}) {
  return collectOffsetPages(getAccountPage, options);
}

export async function getAccount(id, options = {}) {
  const query = listQuery(options, {
    view: options.view === "summary" ? "summary" : "",
  });
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(id)}?${query}`,
    { signal: options.signal, bypassCache: Boolean(options.bypassCache), timeoutMs: options.timeoutMs },
  );
  return withDetailWebKeepalive(normalizeAccountDetail(data, options), data);
}

export async function getAccountAutoLogin(id, options = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}/auto-login`, {
    signal: options.signal,
    bypassCache: options.bypassCache,
    timeoutMs: options.timeoutMs,
  });
  return normalizeAutoLoginConfig(data);
}

export async function createAccount(payload, csrfToken) {
  const data = await apiRequest("/accounts", {
    method: "POST",
    body: payload,
    csrfToken,
  });
  return normalizeAccountWithKeepalive(data?.account || data || {});
}

export async function updateAccount(id, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}`, {
    method: "PUT",
    body: payload,
    csrfToken,
  });
  return normalizeAccountWithKeepalive(data?.account || data || {});
}

export function testAccountProxy(accountID, config, csrfToken) {
  const body = { proxy: { enabled: Boolean(config?.enabled) } };
  if (accountID !== undefined && accountID !== null && String(accountID).trim()) {
    body.account_id = Number(accountID);
  }
  for (const key of ["endpoint", "upstream"]) {
    const value = String(config?.[key] ?? "").trim();
    if (value) body.proxy[key] = value;
  }
  if (config?.clear_upstream) body.proxy.clear_upstream = true;
  return apiRequest("/accounts/proxy-test", { method: "POST", body, csrfToken, timeoutMs: 30_000 });
}

export async function updateAccountMailTransport(id, transport, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}/mail-transport`, {
    method: "PUT",
    body: { transport },
    csrfToken,
  });
  return normalizeMailTransportValue(data?.transport, transport || "imap");
}

export function deleteAccount(id, csrfToken) {
  return apiRequest(`/accounts/${encodeURIComponent(id)}`, {
    method: "DELETE",
    csrfToken,
  });
}

export async function getAppleAccountAuth(id, csrfToken, options = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}/apple-account-auth`, {
    method: "GET",
    csrfToken,
    signal: options?.signal,
    bypassCache: Boolean(options?.bypassCache),
    timeoutMs: options?.timeoutMs,
  });
  const raw = data?.data || data || {};
  return withWebKeepalive(appleSessionResult(raw), raw);
}

export async function loginAppleAccountAuth(id, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}/apple-account-auth`, { method: "POST", body: payload, csrfToken });
  const raw = data?.data || data || {};
  return withWebKeepalive(appleSessionResult(raw), raw);
}

export async function verifyAppleAccountAuth(id, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}/apple-account-auth/verify`, { method: "POST", body: payload, csrfToken });
  const raw = data?.data || data || {};
  return withWebKeepalive(appleSessionResult(raw), raw);
}

export function deleteAppleAccountAuth(id, csrfToken) {
  return apiRequest(`/accounts/${encodeURIComponent(id)}/apple-account-auth`, { method: "DELETE", csrfToken });
}

export async function syncAccount(id, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(id)}/sync`, {
    method: "POST",
    csrfToken,
  });
  return withDetailWebKeepalive(normalizeAccountDetail(data), data);
}

export async function loginAppleSession(accountId, payload, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-auth`,
    {
      method: "POST",
      body: payload,
      csrfToken,
    },
  );
  return appleSessionResult(data);
}

export async function verifyAppleSession(accountId, payload, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-auth/verify`,
    {
      method: "POST",
      body: payload,
      csrfToken,
    },
  );
  return appleSessionResult(data);
}

export async function requestAppleVerificationCode(accountId, payload, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-auth/code`,
    { method: "POST", body: payload, csrfToken },
  );
  return appleSessionResult(data);
}

export async function requestAppleAccountVerificationCode(accountId, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/apple-account-auth/code`, {
    method: "POST", body: payload, csrfToken,
  });
  return appleSessionResult(data);
}

export function deleteAppleSession(accountId, csrfToken) {
  return apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-auth`,
    {
      method: "DELETE",
      csrfToken,
    },
  );
}

export async function getAccountNativeAuth(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth`,
    { method: "GET", signal: options.signal, bypassCache: Boolean(options.bypassCache), timeoutMs: options.timeoutMs },
  );
  return normalizeNativeAuthStatus(data?.data || data || {});
}

export async function loginAccountNativeAuth(accountId, payload, csrfToken) {
  const body = {
    password: String(payload?.password ?? ""),
  };
  const useLocal = payload?.use_local_device_code ?? payload?.useLocalDeviceCode;
  if (typeof useLocal === "boolean") {
    body.use_local_device_code = useLocal;
  }
  const useSaved = payload?.use_saved_credentials ?? payload?.useSavedCredentials;
  if (typeof useSaved === "boolean") {
    body.use_saved_credentials = useSaved;
  }
  const syncDevice = payload?.sync_device_registration ?? payload?.syncDeviceRegistration;
  if (typeof syncDevice === "boolean") {
    body.sync_device_registration = syncDevice;
  }
  const forceReauth = payload?.force_reauth ?? payload?.forceReauth;
  if (typeof forceReauth === "boolean") {
    body.force_reauth = forceReauth;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth`,
    { method: "POST", body, csrfToken },
  );
  return normalizeNativeAuthActionResult(data?.data || data || {});
}

export async function requestAccountNativeCode(accountId, payload, csrfToken) {
  const method = String(payload?.method || "").trim();
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    method,
  };
  const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
  if (method === "sms" && phoneId > 0) {
    body.phone_id = phoneId;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth/code`,
    { method: "POST", body, csrfToken },
  );
  return normalizeNativeAuthActionResult(data?.data || data || {});
}

export async function verifyAccountNativeCode(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    code: String(payload?.code ?? "").trim(),
  };
  const method = String(payload?.method || "").trim();
  if (method) {
    body.method = method;
    if (method === "sms") {
      const phoneId = integerAtLeast(payload?.phone_id ?? payload?.phoneId, 1, 0);
      if (phoneId > 0) {
        body.phone_id = phoneId;
      }
    }
  }
  const syncDevice = payload?.sync_device_registration ?? payload?.syncDeviceRegistration;
  if (typeof syncDevice === "boolean") {
    body.sync_device_registration = syncDevice;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth/verify`,
    { method: "POST", body, csrfToken },
  );
  return normalizeNativeAuthActionResult(data?.data || data || {});
}

export function logoutAccountNativeAuth(accountId, csrfToken) {
  return apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth`,
    { method: "DELETE", csrfToken },
  );
}

function buildAPSDeviceIdentityBody(payload = {}) {
  if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
    return {};
  }
  const body = {};
  const presetId = String(
    payload.preset_id ?? payload.presetId ?? payload.device_preset_id ?? payload.devicePresetId ?? "",
  ).trim();
  if (presetId) body.preset_id = presetId;
  const deviceName = String(payload.device_name ?? payload.deviceName ?? "").trim();
  if (deviceName) body.device_name = deviceName;
  const serialNumber = String(payload.serial_number ?? payload.serialNumber ?? "").trim();
  if (serialNumber) body.serial_number = serialNumber;
  const identifierB64 = String(payload.identifier_b64 ?? payload.identifierB64 ?? "").trim();
  if (identifierB64) body.identifier_b64 = identifierB64;
  if (typeof (payload.regenerate_identity ?? payload.regenerateIdentity) === "boolean") {
    body.regenerate_identity = Boolean(payload.regenerate_identity ?? payload.regenerateIdentity);
  }
  if (typeof (payload.confirm_replace ?? payload.confirmReplace) === "boolean") {
    body.confirm_replace = Boolean(payload.confirm_replace ?? payload.confirmReplace);
  }
  return body;
}

export async function previewAccountAPSDevice(accountId, payloadOrCsrf = {}, maybeCsrf = "") {
  const isLegacyCsrf = typeof payloadOrCsrf === "string";
  const csrfToken = isLegacyCsrf ? payloadOrCsrf : maybeCsrf;
  const body = isLegacyCsrf ? {} : buildAPSDeviceIdentityBody(payloadOrCsrf);
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps/device-preview`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAPSDevicePreview(data?.data || data || {});
}

export async function updateAccountAPSDeviceIdentity(accountId, payload = {}, csrfToken = "") {
  const body = buildAPSDeviceIdentityBody(payload);
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps/device-identity`,
    { method: "PUT", body, csrfToken },
  );
  return normalizeAPSStatus(data?.data || data || {});
}

export async function provisionAccountAPS(accountId, payloadOrCsrf = {}, maybeCsrf = "") {
  const isLegacyCsrf = typeof payloadOrCsrf === "string" || payloadOrCsrf == null;
  const csrfToken = isLegacyCsrf ? String(payloadOrCsrf || "") : maybeCsrf;
  const body = isLegacyCsrf ? {} : buildAPSDeviceIdentityBody(payloadOrCsrf);
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps/provision`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAPSStatus(data?.data || data || {});
}

export async function registerAccountTrustedDevice(accountId, payload, csrfToken) {
  const body = {};
  const deviceName = String(payload?.device_name ?? payload?.deviceName ?? "").trim();
  if (deviceName) {
    body.device_name = deviceName;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-device/register`,
    { method: "POST", body, csrfToken },
  );
  const res = data?.data || data || {};
  const devicesRaw = firstDefined(res, "devices", "Devices");
  return {
    registered: Boolean(firstDefined(res, "registered", "Registered")),
    deviceName: String(firstDefined(res, "device_name", "deviceName", "DeviceName") || ""),
    registeredAt:
      firstDefined(res, "registered_at", "registeredAt", "RegisteredAt") || null,
    currentDeviceVisible: Boolean(
      firstDefined(
        res,
        "current_device_visible",
        "currentDeviceVisible",
        "CurrentDeviceVisible",
      ),
    ),
    devices: Array.isArray(devicesRaw) ? devicesRaw.map(normalizeTrustedDeviceItem) : [],
  };
}

export async function listAccountTrustedDevices(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-device/devices`,
    { method: "GET", signal: options.signal, bypassCache: Boolean(options.bypassCache) },
  );
  const res = data?.data || data || {};
  const devicesRaw = firstDefined(res, "devices", "Devices");
  return {
    devices: Array.isArray(devicesRaw) ? devicesRaw.map(normalizeTrustedDeviceItem) : [],
    currentDeviceVisible: Boolean(
      firstDefined(
        res,
        "current_device_visible",
        "currentDeviceVisible",
        "CurrentDeviceVisible",
      ),
    ),
    registeredDeviceName: String(
      firstDefined(
        res,
        "registered_device_name",
        "registeredDeviceName",
        "RegisteredDeviceName",
      ) || "",
    ),
  };
}

export async function removeAccountTrustedDevices(accountId, payload = {}, csrfToken) {
  const rawIds = payload?.device_ids ?? payload?.deviceIds;
  const deviceIds = Array.isArray(rawIds)
    ? rawIds.map((v) => String(v ?? "").trim()).filter(Boolean)
    : [];
  const body = {
    device_ids: deviceIds,
    allow_remove_current: Boolean(payload?.allow_remove_current ?? payload?.allowRemoveCurrent),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-device/devices/remove`,
    { method: "POST", body, csrfToken },
  );
  const res = data?.data || data || {};
  const devicesRaw = firstDefined(res, "devices", "Devices");
  const removedRaw = firstDefined(res, "removed_ids", "removedIds", "RemovedIDs", "RemovedIds");
  const failedRaw = firstDefined(res, "failed", "Failed");
  return {
    devices: Array.isArray(devicesRaw) ? devicesRaw.map(normalizeTrustedDeviceItem) : [],
    currentDeviceVisible: Boolean(
      firstDefined(res, "current_device_visible", "currentDeviceVisible", "CurrentDeviceVisible"),
    ),
    registeredDeviceName: String(
      firstDefined(res, "registered_device_name", "registeredDeviceName", "RegisteredDeviceName") || "",
    ),
    removedIds: Array.isArray(removedRaw) ? removedRaw.map((id) => String(id ?? "").trim()).filter(Boolean) : [],
    failed: Array.isArray(failedRaw)
      ? failedRaw.map((item) => ({
          deviceId: String(firstDefined(item, "device_id", "deviceId", "DeviceID", "id") || ""),
          message: String(firstDefined(item, "message", "Message", "error") || ""),
          code: String(firstDefined(item, "code", "Code") || ""),
        }))
      : [],
  };
}

export async function generateAccountDeviceCode(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-device/code`,
    { method: "POST", body: {}, csrfToken },
  );
  const res = data?.data || data || {};
  return {
    code: String(firstDefined(res, "code", "Code") || ""),
    expiresIn: integerAtLeast(firstDefined(res, "expires_in", "expiresIn", "ExpiresIn"), 1, 60),
    generatedAt: firstDefined(res, "generated_at", "generatedAt", "GeneratedAt") || null,
  };
}

export async function approveAccountCirclePairing(accountId, payload, csrfToken) {
  const body = {
    txnid: String(payload?.txnid ?? "").trim(),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-device/circle/approve`,
    { method: "POST", body, csrfToken },
  );
  const res = data?.data || data || {};
  return {
    txnid: String(firstDefined(res, "txnid", "TxnID") || ""),
    pairingCode: String(
      firstDefined(res, "pairing_code", "pairingCode", "PairingCode") || "",
    ),
    expiresIn: integerAtLeast(firstDefined(res, "expires_in", "expiresIn", "ExpiresIn"), 1, 120),
    status: String(firstDefined(res, "status", "Status") || ""),
  };
}

export async function startAccountCircleLogin(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth/circle/start`,
    { method: "POST", body, csrfToken },
  );
  const res = data?.data || data || {};
  return {
    status: String(firstDefined(res, "status", "Status") || ""),
    circleId: String(firstDefined(res, "circle_id", "circleId", "CircleID") || ""),
    expiresAt: firstDefined(res, "expires_at", "expiresAt", "ExpiresAt") || null,
  };
}

export async function getAccountCircleLoginStatus(accountId, circleId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth/circle/${encodeURIComponent(circleId)}`,
    { method: "GET", signal: options.signal, bypassCache: Boolean(options.bypassCache) },
  );
  const res = data?.data || data || {};
  return {
    status: String(firstDefined(res, "status", "Status") || ""),
    circleId: String(firstDefined(res, "circle_id", "circleId", "CircleID") || circleId),
    session: res.session ? normalizeNativeAuthStatus(res.session) : null,
  };
}

export async function submitAccountCirclePairing(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    circle_id: String(payload?.circle_id ?? payload?.circleId ?? "").trim(),
    pairing_code: String(payload?.pairing_code ?? payload?.pairingCode ?? "").trim(),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-native-auth/circle/pairing`,
    { method: "POST", body, csrfToken },
  );
  const res = data?.data || data || {};
  return {
    status: String(firstDefined(res, "status", "Status") || ""),
    circleId: String(firstDefined(res, "circle_id", "circleId", "CircleID") || body.circle_id),
    session: res.session ? normalizeNativeAuthStatus(res.session) : null,
  };
}

export async function importAccountAPSCredential(accountId, payload, csrfToken) {
  const body = {
    certificate_pem: String(payload?.certificate_pem ?? payload?.certificatePem ?? ""),
    private_key_pem: String(payload?.private_key_pem ?? payload?.privateKeyPem ?? ""),
  };
  const pushTokenHex = String(
    payload?.push_token_hex ?? payload?.pushTokenHex ?? "",
  ).trim();
  if (pushTokenHex) {
    body.push_token_hex = pushTokenHex;
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps/import`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAPSStatus(data?.data || data || {});
}

export async function connectAccountAPS(accountId, csrfToken, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps/connect`,
    { method: "POST", body: {}, csrfToken, signal: options?.signal, timeoutMs: options?.timeoutMs },
  );
  return normalizeAPSStatus(data?.data || data || {});
}

export async function respondAccountAPSSignIn(accountId, payload, csrfToken) {
  const body = {
    txnid: String(payload?.txnid ?? "").trim(),
    action: String(payload?.action ?? "").trim(),
  };
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps/respond`,
    { method: "POST", body, csrfToken },
  );
  return data?.data || data || {};
}

export function deleteAccountAPS(accountId, csrfToken) {
  return apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/apple-aps`,
    { method: "DELETE", csrfToken },
  );
}

export async function getAccountHMEConnection(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/hme-connection`,
    { method: "GET", signal: options.signal, bypassCache: Boolean(options.bypassCache), timeoutMs: options.timeoutMs },
  );
  return normalizeHMEConnection(data?.data || data || {});
}

export async function requestAccountHMEConnection(accountId, intent = "connect", csrfToken = "", options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/hme-connection`,
    {
      method: "POST",
      body: { intent: String(intent || "connect") },
      csrfToken,
      signal: options?.signal,
      timeoutMs: options?.timeoutMs,
    },
  );
  return normalizeHMEConnection(data?.data || data || {});
}

export async function getAppleDevicePresets(options = {}) {
  const data = await apiRequest("/apple-device-presets", {
    method: "GET",
    signal: options.signal,
    bypassCache: Boolean(options.bypassCache),
  });
  const res = data?.data || data || {};
  const items = Array.isArray(res.items) ? res.items.map(normalizeAppleDevicePreset) : [];
  return {
    defaultPresetId: String(firstDefined(res, "default_preset_id", "defaultPresetId") || items[0]?.presetId || "mbp_15_intel_2019"),
    items,
  };
}

export async function previewRandomAppleDevice(params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.region) qs.set("region", String(params.region).trim());
  if (params.presetId || params.preset_id) {
    qs.set("preset_id", String(params.presetId ?? params.preset_id).trim());
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const data = await apiRequest(`/apple-device-presets/preview-random${suffix}`, {
    method: "GET",
    signal: options.signal,
    bypassCache: true,
    bypassDedupe: true,
    timeoutMs: options.timeoutMs,
  });
  const res = data?.data || data || {};
  return {
    presetId: String(firstDefined(res, "preset_id", "presetId") || ""),
    presetRevision: Number(firstDefined(res, "preset_revision", "presetRevision") || 1),
    platform: String(res.platform || "macos"),
    displayName: String(firstDefined(res, "display_name", "displayName") || ""),
    modelIdentifier: String(firstDefined(res, "model_identifier", "modelIdentifier") || ""),
    osVersion: String(firstDefined(res, "os_version", "osVersion") || ""),
    osBuild: String(firstDefined(res, "os_build", "osBuild") || ""),
    deviceName: String(firstDefined(res, "device_name", "deviceName") || ""),
    serialNumber: String(firstDefined(res, "serial_number", "serialNumber") || ""),
    serialSuffix: String(firstDefined(res, "serial_suffix", "serialSuffix") || ""),
    serialPreview: String(firstDefined(res, "serial_preview", "serialPreview") || ""),
    identifierB64: String(firstDefined(res, "identifier_b64", "identifierB64") || ""),
    deviceIdHash: String(firstDefined(res, "device_id_hash", "deviceIdHash") || ""),
    macAddressHex: String(firstDefined(res, "mac_address_hex", "macAddressHex") || ""),
    mlb: String(res.mlb || ""),
    region: String(res.region || "global"),
    autoSelected: Boolean(firstDefined(res, "auto_selected", "autoSelected")),
    apsVerified: res.aps_verified !== false && res.apsVerified !== false,
    gsaInitVerified: res.gsa_init_verified !== false && res.gsaInitVerified !== false,
  };
}

export async function onboardAppleDeviceAccount(payload, csrfToken) {
  const body = {
    apple_login_id: String(payload?.apple_login_id ?? payload?.appleLoginId ?? "").trim(),
    password: String(payload?.password ?? ""),
    name: String(payload?.name ?? "").trim(),
    device_name: String(payload?.device_name ?? payload?.deviceName ?? "").trim(),
    region: String(payload?.region ?? "global").trim() || "global",
    enable_auto_login: Boolean(payload?.enable_auto_login ?? payload?.enableAutoLogin),
    account_role: normalizeAccountRole(
      payload?.account_role ?? payload?.accountRole,
    ),
  };
  const presetId = String(payload?.device_preset_id ?? payload?.devicePresetId ?? "").trim();
  if (presetId) {
    body.device_preset_id = presetId;
  }
  if (payload?.proxy) {
    body.proxy = payload.proxy;
  }
  const data = await apiRequest("/accounts/device-onboard", {
    method: "POST",
    body,
    csrfToken,
  });
  const res = data?.data || data || {};
  return {
    account: res.account ? normalizeAccount(res.account) : null,
    status: String(firstDefined(res, "status", "Status") || ""),
    challengeId: String(firstDefined(res, "challenge_id", "challengeId", "ChallengeID") || ""),
    verification: res.verification || null,
    readiness: res.readiness ? normalizeAccountReadiness(res.readiness) : null,
    steps: Array.isArray(res.steps) ? res.steps : [],
  };
}

export async function verifyAppleDeviceOnboard(accountId, payload, csrfToken) {
  const body = {
    challenge_id: String(payload?.challenge_id ?? payload?.challengeId ?? "").trim(),
    code: String(payload?.code ?? "").trim(),
    method: String(payload?.method ?? "trusted_device").trim(),
  };
  const rawPhoneId = payload?.phone_id ?? payload?.phoneId;
  if (body.method === "sms" && rawPhoneId != null && rawPhoneId !== "") {
    const parsedPhoneId = Number(rawPhoneId);
    if (Number.isFinite(parsedPhoneId)) {
      body.phone_id = parsedPhoneId;
    }
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/device-onboard/verify`,
    { method: "POST", body, csrfToken },
  );
  const res = data?.data || data || {};
  return {
    account: res.account ? normalizeAccount(res.account) : null,
    status: String(firstDefined(res, "status", "Status") || ""),
    challengeId: String(firstDefined(res, "challenge_id", "challengeId", "ChallengeID") || ""),
    verification: res.verification || null,
    readiness: res.readiness ? normalizeAccountReadiness(res.readiness) : null,
  };
}

export async function getAccountReadiness(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/readiness`,
    { method: "GET", signal: options.signal, bypassCache: Boolean(options.bypassCache), timeoutMs: options.timeoutMs },
  );
  return normalizeAccountReadiness(data?.data || data || {});
}

export async function keepaliveAccountWebSession(accountId, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/web-session/keepalive`,
    { method: "POST", csrfToken },
  );
  const raw = data?.data || data || {};
  return normalizeWebKeepaliveMeta(raw?.web_keepalive || raw);
}

export async function setAccountWarmupExempt(accountId, payload = {}, csrfToken = "") {
  const body = {
    exempt: Boolean(payload?.exempt),
  };
  const reason = String(payload?.reason ?? "").trim();
  if (reason) body.reason = reason;
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/warmup/exempt`,
    {
      method: "POST",
      body,
      csrfToken,
    },
  );
  const raw = data?.warmup || data?.data?.warmup || data?.data || data || {};
  return normalizeAccountWarmup(raw) || raw;
}

export const setAccountWarmupExemption = setAccountWarmupExempt;

export async function clearAccountFamilyRiskObservation(accountId, csrfToken = "") {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/antiban/family-observe/clear`,
    {
      method: "POST",
      body: {},
      csrfToken,
    },
  );
  return data?.data || data || {};
}

function normalizeBatchCreateResultItem(raw = {}, fallbackIndex = 0) {
  const indexRaw = firstDefined(raw, "index", "Index");
  const index = Number.isFinite(Number(indexRaw)) ? Number(indexRaw) : fallbackIndex;
  const accountRaw = firstDefined(raw, "account", "Account");
  const account = accountRaw && typeof accountRaw === "object" ? normalizeAccountWithKeepalive(accountRaw) : null;
  const rawAccountId = firstDefined(raw, "account_id", "accountId", "AccountID");
  const accountId = Number(rawAccountId || account?.id || 0) || 0;
  const enabledRaw = firstDefined(raw, "enabled", "Enabled");
  return {
    ...raw,
    index,
    email: String(firstDefined(raw, "email", "Email") || account?.email || ""),
    name: String(firstDefined(raw, "name", "Name") || account?.name || ""),
    accountRole: normalizeAccountRole(
      firstDefined(raw, "account_role", "accountRole", "AccountRole") || account?.accountRole,
    ),
    status: String(firstDefined(raw, "status", "Status") || "").trim().toLowerCase(),
    code: String(firstDefined(raw, "code", "Code") || "").trim(),
    message: String(firstDefined(raw, "message", "Message", "error") || "").trim(),
    accountId,
    account,
    enabled: typeof enabledRaw === "boolean" ? enabledRaw : account ? Boolean(account.enabled) : null,
  };
}

export async function batchCreateAccounts(payload, csrfToken, options = {}) {
  const data = await apiRequest("/accounts/batch", {
    method: "POST",
    body: payload,
    csrfToken,
    signal: options.signal,
    timeoutMs: options.timeoutMs ?? 120_000,
  });
  const res = data?.data || data || {};
  const rawResults = Array.isArray(res.results) ? res.results : [];
  const results = rawResults.map((item, idx) => normalizeBatchCreateResultItem(item, idx));
  return {
    ...res,
    dryRun: Boolean(firstDefined(res, "dry_run", "dryRun")),
    requested: Number(firstDefined(res, "requested", "Requested") ?? results.length) || 0,
    created: Number(firstDefined(res, "created", "Created") || 0) || 0,
    ready: Number(firstDefined(res, "ready", "Ready") || 0) || 0,
    skipped: Number(firstDefined(res, "skipped", "Skipped") || 0) || 0,
    failed: Number(firstDefined(res, "failed", "Failed") || 0) || 0,
    results,
  };
}

function normalizeBatchDeleteDetachedMember(raw = {}) {
  return {
    ...raw,
    accountId: Number(firstDefined(raw, "account_id", "accountId", "AccountID", "id") || 0) || 0,
    email: String(firstDefined(raw, "email", "Email") || ""),
    name: String(firstDefined(raw, "name", "Name") || ""),
    organizerAccountId:
      Number(
        firstDefined(
          raw,
          "organizer_account_id",
          "organizerAccountId",
          "family_organizer_account_id",
          "familyOrganizerAccountId",
        ) || 0,
      ) || 0,
    organizerEmail: String(
      firstDefined(
        raw,
        "organizer_email",
        "organizerEmail",
        "family_organizer_email",
        "familyOrganizerEmail",
      ) || "",
    ),
    aliasCount: Number(firstDefined(raw, "alias_count", "aliasCount", "AliasCount") || 0) || 0,
  };
}

function normalizeBatchDeleteResultItem(raw = {}) {
  const deletableRaw = firstDefined(raw, "deletable", "Deletable");
  const deletedRaw = firstDefined(raw, "deleted", "Deleted");
  const code = String(firstDefined(raw, "code", "Code") || "").trim();
  const status = String(firstDefined(raw, "status", "Status") || "").trim().toLowerCase();
  return {
    ...raw,
    accountId: Number(firstDefined(raw, "account_id", "accountId", "AccountID", "id") || 0) || 0,
    email: String(firstDefined(raw, "email", "Email") || ""),
    name: String(firstDefined(raw, "name", "Name") || ""),
    accountRole: normalizeAccountRole(firstDefined(raw, "account_role", "accountRole", "AccountRole")),
    cascaded: Boolean(firstDefined(raw, "cascaded", "Cascaded", "is_cascaded", "isCascaded")),
    aliasCount: Number(firstDefined(raw, "alias_count", "aliasCount", "AliasCount") || 0) || 0,
    deletable: typeof deletableRaw === "boolean" ? deletableRaw : !code && status !== "failed" && status !== "forbidden",
    deleted: Boolean(deletedRaw),
    runtimeHandoverPending: Boolean(
      firstDefined(raw, "runtime_handover_pending", "runtimeHandoverPending", "RuntimeHandoverPending"),
    ),
    status,
    code,
    message: String(firstDefined(raw, "message", "Message", "error") || "").trim(),
  };
}

export async function batchDeleteAccounts(payload, csrfToken, options = {}) {
  const data = await apiRequest("/accounts/batch-delete", {
    method: "POST",
    body: payload,
    csrfToken,
    signal: options.signal,
    timeoutMs: options.timeoutMs ?? 120_000,
  });
  const res = data?.data || data || {};
  const rawResults = Array.isArray(res.results) ? res.results : [];
  const results = rawResults.map(normalizeBatchDeleteResultItem);
  const rawDetached = firstDefined(res, "detached_members", "detachedMembers");
  const detachedMembers = Array.isArray(rawDetached)
    ? rawDetached.map(normalizeBatchDeleteDetachedMember)
    : [];
  const rawSummary = (res.summary && typeof res.summary === "object" ? res.summary : {}) || {};

  const deletableResults = results.filter((item) => item.deletable || item.deleted);
  const forbiddenResults = results.filter(
    (item) =>
      !item.deletable &&
      !item.deleted &&
      (item.code === "FORBIDDEN" || item.code === "FORBIDDEN_CASCADE_MEMBER" || item.status === "forbidden"),
  );
  const fallbackPrimary = deletableResults.filter((item) => item.accountRole !== "member").length;
  const fallbackMember = deletableResults.filter((item) => item.accountRole === "member").length;
  const fallbackAliases = deletableResults.reduce((acc, item) => acc + (Number(item.aliasCount) || 0), 0);
  const fallbackHandover = results.filter((item) => item.runtimeHandoverPending).length;

  const summary = {
    totalTargets:
      Number(
        firstDefined(rawSummary, "total_targets", "totalTargets") ??
          firstDefined(res, "total_targets", "totalTargets") ??
          deletableResults.length,
      ) || 0,
    primaryCount:
      Number(
        firstDefined(rawSummary, "primary_count", "primaryCount") ??
          firstDefined(res, "primary_count", "primaryCount") ??
          fallbackPrimary,
      ) || 0,
    memberCount:
      Number(
        firstDefined(rawSummary, "member_count", "memberCount") ??
          firstDefined(res, "member_count", "memberCount") ??
          fallbackMember,
      ) || 0,
    aliasCount:
      Number(
        firstDefined(rawSummary, "total_aliases_affected", "totalAliasesAffected", "alias_count", "aliasCount", "total_alias_count", "totalAliasCount") ??
          firstDefined(res, "total_aliases_affected", "totalAliasesAffected", "alias_count", "aliasCount", "total_alias_count", "totalAliasCount") ??
          fallbackAliases,
      ) || 0,
    detachedMemberCount:
      Number(
        firstDefined(rawSummary, "detached_member_count", "detachedMemberCount") ??
          firstDefined(res, "detached_member_count", "detachedMemberCount") ??
          detachedMembers.length,
      ) || 0,
    cascadedMemberCount:
      Number(
        firstDefined(rawSummary, "cascaded_member_count", "cascadedMemberCount") ??
          firstDefined(res, "cascaded_member_count", "cascadedMemberCount") ??
          results.filter((item) => item.cascaded).length,
      ) || 0,
    unauthorizedAttachedMemberCount:
      Number(
        firstDefined(
          rawSummary,
          "unauthorized_attached_member_count",
          "unauthorizedAttachedMemberCount",
        ) ??
          firstDefined(
            res,
            "unauthorized_attached_member_count",
            "unauthorizedAttachedMemberCount",
          ) ??
          0,
      ) || 0,
    forbiddenCount:
      Number(
        firstDefined(rawSummary, "forbidden_count", "forbiddenCount") ??
          firstDefined(res, "forbidden_count", "forbiddenCount") ??
          forbiddenResults.length,
      ) || 0,
    deletableCount:
      Number(
        firstDefined(rawSummary, "deletable_count", "deletableCount") ??
          firstDefined(res, "deletable_count", "deletableCount") ??
          deletableResults.length,
      ) || 0,
    runtimeHandoverPendingCount:
      Number(
        firstDefined(
          rawSummary,
          "handover_pending_count",
          "handoverPendingCount",
          "runtime_handover_pending_count",
          "runtimeHandoverPendingCount",
        ) ??
          firstDefined(
            res,
            "handover_pending_count",
            "handoverPendingCount",
            "runtime_handover_pending_count",
            "runtimeHandoverPendingCount",
          ) ??
          fallbackHandover,
      ) || 0,
  };

  return {
    ...res,
    dryRun: Boolean(firstDefined(res, "dry_run", "dryRun")),
    cascadeMembers: Boolean(firstDefined(res, "cascade_members", "cascadeMembers")),
    requested: Number(firstDefined(res, "requested", "Requested") ?? results.length) || 0,
    deleted: Number(firstDefined(res, "deleted", "Deleted") ?? results.filter((r) => r.deleted).length) || 0,
    failed:
      Number(
        firstDefined(res, "failed", "Failed") ??
          results.filter((r) => !r.deleted && (r.code || r.status === "failed" || r.status === "forbidden")).length,
      ) || 0,
    skipped: Number(firstDefined(res, "skipped", "Skipped") || 0) || 0,
    summary,
    detachedMembers,
    results,
  };
}
