import { tt } from "../i18n/index.js";

export const AUTH_REQUIRED = "AUTH_REQUIRED";
export const SESSION_EXPIRED = "SESSION_EXPIRED";

const EXPLICIT_LOGIN_NOTICES = new Set([
  "credentials_rotated",
  "credentials_changed",
  "rotation_result_invalid",
  "rotation_status_unknown",
]);

export function loginNoticeRequiresExplicitLogin(notice = "") {
  return EXPLICIT_LOGIN_NOTICES.has(String(notice || ""));
}

export function buildLoginRedirect(errorCode, redirect) {
  const query = { redirect };
  if (errorCode === SESSION_EXPIRED) {
    query.notice = "session_expired";
  } else if (errorCode && errorCode !== AUTH_REQUIRED) {
    query.notice = "session_error";
  }
  return { name: "login", query };
}

export function loginNoticeMessage({
  notice = "",
  sessionCheckFailed = false,
  dismissed = false,
} = {}) {
  if (dismissed) return "";
  if (notice === "session_expired") {
    return tt("登录会话已过期，请重新登录。", "Session expired. Please sign in again.");
  }
  if (notice === "password_changed") {
    return tt("管理员密码已更新，请使用新密码重新登录。", "Password updated. Please sign in with your new password.");
  }
  if (notice === "credentials_rotated") {
    return tt("全部取码令牌与凭据已轮换，请重新登录。", "All tokens and credentials were rotated. Please sign in again.");
  }
  if (notice === "credentials_changed") {
    return tt("登录凭据已变更，请重新登录确认。", "Credentials changed in another session. Please sign in again.");
  }
  if (notice === "rotation_result_invalid") {
    return tt("密钥轮换已提交，但汇总校验异常；请登录后检查操作记录。", "Key rotation submitted with a verification warning. Sign in to review logs.");
  }
  if (notice === "rotation_status_unknown") {
    return tt("密钥轮换结果暂未确认；请登录后检查操作记录。", "Key rotation status is pending confirmation. Sign in to review logs.");
  }
  if (notice === "session_error" || sessionCheckFailed) {
    return tt("未能确认现有会话，请重新登录。", "Could not verify your current session. Please sign in.");
  }
  return "";
}

export function loginNoticeType(notice = "") {
  return notice === "password_changed" || notice === "credentials_rotated"
    ? "success"
    : "warning";
}
