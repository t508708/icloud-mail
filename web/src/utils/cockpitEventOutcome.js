const ERROR_LEVELS = new Set(["err", "error", "danger", "fail", "failed", "critical"]);
const FAILURE_RESULTS = new Set(["failed", "failure", "denied", "error", "unauthorized", "forbidden", "rate_limited", "throttled", "timeout", "rejected"]);
const SUCCESS_RESULTS = new Set(["success", "ok", "passed", "verified", "consumed", "approved", "completed"]);

export function eventOutcome(item) {
  if (!item || typeof item !== "object") return "";
  const result = String(item.result || "").trim().toLowerCase();
  if (FAILURE_RESULTS.has(result)) return "failure";
  if (SUCCESS_RESULTS.has(result)) return "success";
  return "";
}

export function hasErrorLevel(item) {
  if (!item || typeof item !== "object") return false;
  return ERROR_LEVELS.has(String(item.rawSeverity || item.severity || "").trim().toLowerCase());
}

export function isVerificationActivity(item) {
  if (!item || typeof item !== "object") return false;
  const kind = String(item.kind || "").trim().toLowerCase();
  if (kind === "auth_challenge") return true;
  if (kind && kind !== "runtime" && kind !== "alert") return false;
  const action = String(item.action || item.operation || "").trim().toLowerCase();
  return action === "auth_challenge" || /^(认证待办|二次验证|verification)$/i.test(item.badge) ||
    /认证待办|二次验证|auth_challenge|\b2fa\b/i.test([item.summary, item.title, item.message].filter(Boolean).join(" "));
}

export function verificationFailed(item) {
  if (!item || typeof item !== "object") return false;
  const outcome = eventOutcome(item);
  if (outcome) return outcome === "failure";
  if (hasErrorLevel(item)) return true;
  if (String(item.errorCode || item.error_code || "").trim()) return true;
  const text = [item.title, item.summary, item.meta, item.reason, item.errorCode, item.error_code].join(" ");
  return /异常|失败|被拒绝|已拒绝|未通过|超时|错误|受阻|限流|锁定|不可用|过期|取消|告警|failed|failure|denied|timeout|timed out|blocked|rate[_ -]?limit|expired|cancelled|canceled|unavailable|alert/i.test(text);
}
