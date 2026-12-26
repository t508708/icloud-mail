import { apiRequest } from "./client.js";

export * from "./admin/normalizers.js";
export * from "./admin/accounts.js";
export { batchCreateAccounts, batchDeleteAccounts } from "./admin/accounts.js";
export * from "./admin/adaptivePacing.js";
export * from "./admin/aliases.js";
export * from "./admin/family.js";
export * from "./admin/icloudMailSetup.js";
export * from "./admin/ops.js";
export * from "./admin/systemVersion.js";
export * from "./admin/events.js";
export * from "./admin/deviceCapabilities.js";
export * from "./admin/devicePostureIsolation.js";
export * from "./admin/mailJourney.js";
export * from "./admin/slaSelfHeal.js";
export * from "./admin/webhookDeliveries.js";
export * from "./admin/poolIntents.js";
export * from "./admin/commercialReport.js";
export * from "./modules/receivers.js";
export * from "./modules/ops.js";
export * from "./modules/deviceDoctor.js";
export * from "./modules/poolCommercial.js";

export async function getSystemDefaultProxy(options = {}) {
  const data = await apiRequest("/system/antiban/default-proxy", {
    method: "GET",
    signal: options.signal,
    bypassCache: options.bypassCache,
  });
  return data?.data || data || {};
}

export async function updateSystemDefaultProxy(body, csrfToken) {
  const data = await apiRequest("/system/antiban/default-proxy", {
    method: "PUT",
    body,
    csrfToken,
  });
  return data?.data || data || {};
}

export async function testSystemDefaultProxy(body, csrfToken) {
  const data = await apiRequest("/system/antiban/default-proxy/test", {
    method: "POST",
    body,
    csrfToken,
    timeoutMs: 35_000,
  });
  return data?.data || data || {};
}
