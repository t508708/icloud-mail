import { tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { firstDefined } from "../helpers.js";
import { normalizeAPSStatus } from "./normalizers.js";

const HANDOVER_CONFLICT_CODES = new Set([
  "AWAITING_HANDOVER",
  "APPLE_RUNTIME_NOT_OWNER",
  "RUNTIME_HANDOVER_IN_PROGRESS",
]);

function isCertExpiredAt(certNotAfter, nowMs = Date.now()) {
  if (!certNotAfter) return false;
  const parsed = Date.parse(String(certNotAfter));
  return !Number.isNaN(parsed) && parsed <= nowMs;
}

export function normalizeAPSPrecheckStatus(raw = {}, options = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const base = normalizeAPSStatus(source);
  const rawCertExpired = firstDefined(source, "cert_expired", "certExpired", "CertExpired");
  const certExpired =
    rawCertExpired !== undefined
      ? Boolean(rawCertExpired)
      : isCertExpiredAt(base.certNotAfter, options.nowMs);

  const rawCanEnable = firstDefined(source, "can_enable_push", "canEnablePush", "CanEnablePush");
  const canEnablePush =
    rawCanEnable !== undefined
      ? Boolean(rawCanEnable)
      : Boolean(
          base.configured &&
            !certExpired &&
            base.connectionState !== "connected",
        );

  const disabledReasonCode = String(
    firstDefined(source, "disabled_reason_code", "disabledReasonCode", "DisabledReasonCode") || "",
  );
  const disabledReason = String(
    firstDefined(source, "disabled_reason", "disabledReason", "DisabledReason") || "",
  );
  const deviceGeneration = firstDefined(
    source,
    "device_generation",
    "deviceGeneration",
    "DeviceGeneration",
  );

  return {
    ...base,
    ...(deviceGeneration !== undefined ? { deviceGeneration } : {}),
    certExpired,
    canEnablePush,
    disabledReasonCode,
    disabledReason,
  };
}

export function resolveAPSDisabledReason(status) {
  if (!status || status.connectionState === "connected") return "";
  if (status.disabledReason) return status.disabledReason;
  if (HANDOVER_CONFLICT_CODES.has(status.disabledReasonCode)) {
    return tt(
      "当前服务正在完成实例连接交接（约数秒后自动恢复），暂不可点击。",
      "Connection handover in progress (ready in a few seconds). Please wait.",
    );
  }
  if (!status.configured) {
    return tt(
      "尚未签发推送证书，请先点击「一键准备推送证书」或手动导入证书。",
      "Push certificate not issued yet. Prepare one automatically or import it first.",
    );
  }
  if (status.certExpired) {
    return tt(
      "推送证书已过期，请先重新准备或导入推送证书后再开启。",
      "Push certificate expired. Reissue or import a new certificate before enabling.",
    );
  }
  return "";
}

export function isAPSHandoverConflict(error) {
  if (!error || typeof error !== "object") return false;
  const code = String(
    error.code || error.errorCode || error?.details?.code || error?.data?.code || "",
  )
    .trim()
    .toUpperCase();
  if (HANDOVER_CONFLICT_CODES.has(code)) return true;
  if (Number(error.status) === 409) {
    const msg = String(error.message || "").toUpperCase();
    return !code || msg.includes("HANDOVER") || msg.includes("NOT_OWNER");
  }
  return false;
}

export async function fetchAccountAPSStatus(accountId, options = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/apple-aps`, {
    method: "GET",
    signal: options.signal,
    bypassCache: Boolean(options.bypassCache),
  });
  return normalizeAPSPrecheckStatus(data?.data || data || {}, options);
}

export async function connectAccountAPSChannel(accountId, csrfToken = "", options = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/apple-aps/connect`, {
    method: "POST",
    body: {},
    csrfToken,
  });
  return normalizeAPSPrecheckStatus(data?.data || data || {}, options);
}

export async function disconnectAccountAPSChannel(accountId, csrfToken = "", options = {}) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/apple-aps/disconnect`, {
    method: "POST",
    body: {},
    csrfToken,
  });
  return normalizeAPSPrecheckStatus(data?.data || data || {}, options);
}
