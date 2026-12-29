import { tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";

const DEFAULT_LAYER_DEFS = [
  {
    key: "identity_stability",
    get label() { return tt("身份稳定", "Identity Stability"); },
    get summary() { return tt("同一设备代次固定使用持久化硬件与身份摘要", "Persistent hardware and identity digest bound to this device generation"); },
  },
  {
    key: "registration",
    get label() { return tt("注册成功", "Registration"); },
    get summary() { return tt("Apple 已接受设备注册并下发基础信任材料", "Apple accepted device registration and issued base trust material"); },
  },
  {
    key: "device_match",
    get label() { return tt("设备可定位", "Device Match"); },
    get summary() { return tt("受信任设备列表可通过明确标识唯一定位本机", "Trusted device list uniquely identifies this device"); },
  },
  {
    key: "trusted_2fa",
    get label() { return tt("受信任能力有效", "Trusted 2FA"); },
    get summary() { return tt("本机已完成 6 位安全码生成或登录事务审批实证", "6-digit security code or sign-in approval verified on this device"); },
  },
  {
    key: "service_readiness",
    get label() { return tt("生态服务可用", "Service Readiness"); },
    get summary() { return tt("HME、收件、家庭共享与订阅查询各自验证就绪", "HME, mail, Family Sharing, and subscriptions verified ready"); },
  },
  {
    key: "recovery_resilience",
    get label() { return tt("长期恢复稳定", "Recovery Resilience"); },
    get summary() { return tt("支持分层无感续期与故障冷却恢复", "Supports layered silent renewal and cooldown recovery"); },
  },
];

export function normalizeDiagnosticLayer(raw = {}, fallbackDef = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const rawLabel = firstDefined(src, "label", "title", "name");
  const rawEvidence = firstDefined(src, "evidence", "detail", "summary", "message");
  return {
    key: String(firstDefined(src, "key", "layer", "id") || fallbackDef.key || ""),
    get label() { return String(rawLabel || fallbackDef.label || ""); },
    status: String(firstDefined(src, "status", "state") || "unknown"),
    get evidence() { return String(rawEvidence || fallbackDef.summary || ""); },
    source: String(firstDefined(src, "source", "evidence_source", "evidenceSource") || ""),
    observedAt: firstDefined(src, "observed_at", "observedAt", "updated_at", "updatedAt") || null,
    failureReason: String(firstDefined(src, "failure_reason", "failureReason", "last_error", "error") || ""),
  };
}

export function normalizeDeviceDoctor(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const deviceRaw = firstDefined(src, "device", "managed_device", "managedDevice") || {};
  const personaRaw = firstDefined(src, "persona", "device_persona", "devicePersona") || {};
  const routeRaw = firstDefined(src, "service_route", "serviceRoute", "route") || {};
  const rawLayers = firstDefined(src, "layers", "evidence_layers", "evidenceLayers");

  let layers = [];
  if (Array.isArray(rawLayers) && rawLayers.length > 0) {
    layers = rawLayers.map((item, idx) => normalizeDiagnosticLayer(item, DEFAULT_LAYER_DEFS[idx] || {}));
  } else if (rawLayers && typeof rawLayers === "object") {
    layers = DEFAULT_LAYER_DEFS.map((def) => normalizeDiagnosticLayer(rawLayers[def.key] || {}, def));
  } else {
    layers = DEFAULT_LAYER_DEFS.map((def) => normalizeDiagnosticLayer({}, def));
  }

  const rawGoals = listFrom(src, "goals", "goal_actions", "goalActions", "available_goals");
  const goals = rawGoals.map((g) => ({
    key: String(firstDefined(g, "key", "goal", "id") || ""),
    label: String(firstDefined(g, "label", "title") || ""),
    status: String(firstDefined(g, "status", "state") || "idle"),
    summary: String(firstDefined(g, "summary", "detail", "description") || ""),
    operationId: String(firstDefined(g, "operation_id", "operationId", "job_id", "jobId") || ""),
  }));

  return {
    accountId: firstDefined(src, "account_id", "accountId") ?? null,
    overallStatus: String(firstDefined(src, "overall_status", "overallStatus", "status") || "unknown"),
    device: {
      generationNo: integerAtLeast(firstDefined(deviceRaw, "generation_no", "generationNo", "device_generation"), 0, 0),
      identityVersion: integerAtLeast(firstDefined(deviceRaw, "identity_version", "identityVersion", "schema_version"), 1, 1),
      identityFrozen: Boolean(firstDefined(deviceRaw, "identity_frozen", "identityFrozen", "frozen") ?? true),
      deviceName: String(firstDefined(deviceRaw, "device_name", "deviceName", "name") || ""),
      presetId: String(firstDefined(deviceRaw, "preset_id", "presetId") || ""),
      iconStatus: String(firstDefined(deviceRaw, "icon_status", "iconStatus") || "unknown"),
      iconAdvisory: String(firstDefined(deviceRaw, "icon_advisory", "iconAdvisory") || ""),
      modelLabel: String(firstDefined(deviceRaw, "display_label", "displayLabel", "model_label", "model") || personaRaw.model || ""),
      productType: String(firstDefined(deviceRaw, "product_type", "productType", "model_id") || ""),
      osVersion: String(firstDefined(deviceRaw, "os_version", "osVersion") || personaRaw.os_version || ""),
      osBuild: String(firstDefined(deviceRaw, "os_build", "osBuild") || personaRaw.os_build || ""),
      maskedSerial: String(firstDefined(deviceRaw, "masked_serial", "maskedSerial", "serial_hint", "serialHint") || ""),
      deviceRegistered: Boolean(firstDefined(deviceRaw, "device_registered", "deviceRegistered")),
      hasDeviceToken:
        firstDefined(deviceRaw, "has_device_token", "hasDeviceToken") === undefined
          ? true
          : Boolean(firstDefined(deviceRaw, "has_device_token", "hasDeviceToken")),
      registeredDeviceName: String(firstDefined(deviceRaw, "registered_device_name", "registeredDeviceName") || ""),
    },
    route: {
      accountRegion: String(firstDefined(routeRaw, "account_region", "accountRegion", "region") || ""),
      servicePartition: String(firstDefined(routeRaw, "service_partition", "servicePartition", "partition") || ""),
      language: String(firstDefined(routeRaw, "language", "locale") || ""),
      timezone: String(firstDefined(routeRaw, "timezone", "time_zone") || ""),
      proxyIsolated: Boolean(firstDefined(routeRaw, "proxy_isolated", "proxyIsolated", "proxy_enabled")),
      egressKey: String(firstDefined(routeRaw, "egress_key", "egressKey") || ""),
      personaConsistent: firstDefined(routeRaw, "persona_consistent", "personaConsistent") !== false,
      conflicts: Array.isArray(routeRaw.conflicts) ? routeRaw.conflicts.map(String) : [],
    },
    layers,
    goals,
    advisories: Array.isArray(src.advisories) ? src.advisories.map(String) : [],
    checkedAt: firstDefined(src, "checked_at", "checkedAt", "generated_at", "generatedAt") || null,
  };
}

export async function getAccountDeviceDoctor(accountId, options = {}) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/doctor`,
    { method: "GET", signal: options.signal },
  );
  return normalizeDeviceDoctor(data?.data || data || {});
}

export async function triggerAccountGoalAction(accountId, goalKey, payload = {}, csrfToken = "") {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/goals/${encodeURIComponent(goalKey)}`,
    {
      method: "POST",
      body: payload,
      csrfToken,
    },
  );
  return data?.data || data || {};
}
