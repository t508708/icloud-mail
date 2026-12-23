import { getCurrentLocale } from "../i18n/index.js";
import {
  buildOTPDirectLink,
  buildRecentMailDirectLink,
} from "./clipboard.js";

export const ALIAS_EXPORT_OTP = "otp";
export const ALIAS_EXPORT_IMAP = "imap";

function isEnLocale() {
  return getCurrentLocale() === "en-US";
}

function field(value, labelZh, labelEn = labelZh) {
  const normalized = typeof value === "string" ? value.trim() : "";
  if (!normalized || /[\r\n]/.test(normalized)) {
    throw new TypeError(isEnLocale() ? `Invalid ${labelEn} format.` : `${labelZh}格式无效。`);
  }
  return normalized;
}

function receivePathOf(alias) {
  return (
    alias?.otpUrlPath ||
    alias?.otp_url_path ||
    alias?.directLinkPath ||
    alias?.direct_link_path ||
    alias?.legacyDirectLinkPath ||
    alias?.legacy_direct_link_path ||
    ""
  );
}

export function buildAliasReceiveLink(
  alias,
  origin = globalThis.location?.origin,
) {
  const path = receivePathOf(alias);
  return String(path || "").includes("/api/v1/otp")
    ? buildOTPDirectLink(path, origin)
    : buildRecentMailDirectLink(path, origin);
}

export function buildAliasExportLine(
  alias,
  format = ALIAS_EXPORT_OTP,
  origin = globalThis.location?.origin,
) {
  const address = field(alias?.address, "邮箱地址", "alias address");
  if (format === ALIAS_EXPORT_OTP) {
    const link = buildAliasReceiveLink(alias, origin);
    return `${address}-----${link}`;
  }
  if (format === ALIAS_EXPORT_IMAP) {
    const imapPassword = alias?.imapPassword ?? alias?.imap_password;
    const clientId = alias?.clientId ?? alias?.client_id;
    const refreshToken = alias?.refreshToken ?? alias?.refresh_token;
    return `${address}----${field(imapPassword, "IMAP 密码", "IMAP password")}----${field(
      clientId,
      "client ID",
      "client ID",
    )}----${field(refreshToken, "刷新令牌", "refresh token")}`;
  }
  throw new TypeError(isEnLocale() ? "Invalid alias copy format." : "邮箱复制格式无效。");
}

export function buildAliasExportText(
  aliases,
  format = ALIAS_EXPORT_OTP,
  origin = globalThis.location?.origin,
) {
  if (!Array.isArray(aliases)) {
    throw new TypeError(isEnLocale() ? "Invalid alias export data format." : "邮箱导出数据格式无效。");
  }

  return aliases
    .map((alias) => buildAliasExportLine(alias, format, origin))
    .join("\r\n");
}
