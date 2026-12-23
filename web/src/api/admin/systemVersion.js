import { apiRequest } from "../client.js";

export const SYSTEM_VERSION_PATH = "/system/version";

export function getSystemVersion({ refresh = false, signal } = {}) {
  return apiRequest(SYSTEM_VERSION_PATH + (refresh ? "?refresh=true" : ""), {
    signal,
    cache: refresh ? "no-store" : undefined,
    timeoutMs: 20_000,
  });
}

export function checkSystemVersion(csrfToken, signal) {
  return apiRequest(`${SYSTEM_VERSION_PATH}/check`, { method: "POST", body: {}, csrfToken, signal });
}

export function updateSystemVersionConfig(remoteUrl, csrfToken, signal) {
  return apiRequest(`${SYSTEM_VERSION_PATH}/config`, {
    method: "PUT", body: { remote_url: remoteUrl.trim() }, csrfToken, signal,
  });
}

export function performSystemVersionUpdate({ remote_url, latest_version }, csrfToken, signal) {
  return apiRequest(`${SYSTEM_VERSION_PATH}/update`, {
    method: "POST", body: { remote_url, version: latest_version }, csrfToken, signal, timeoutMs: 145_000,
  });
}

export function rollbackSystemVersionUpdate(csrfToken, signal) {
  return apiRequest(`${SYSTEM_VERSION_PATH}/rollback`, { method: "POST", body: {}, csrfToken, signal });
}
