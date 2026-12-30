import { getCurrentLocale } from "../i18n/index.js";
import { buildOTPDirectLink } from "./clipboard.js";

export const MAX_PROJECT_CLAIM_COUNT = 100000;

export function parseSharedClaimCount(raw) {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) {
    return { valid: true, count: null };
  }
  if (!/^[1-9]\d*$/.test(trimmed)) {
    return { valid: false, count: null };
  }
  const parsed = Number.parseInt(trimmed, 10);
  if (!Number.isSafeInteger(parsed) || parsed < 1 || parsed > MAX_PROJECT_CLAIM_COUNT) {
    return { valid: false, count: null };
  }
  return { valid: true, count: parsed };
}

function isEnLocale() {
  return getCurrentLocale() === "en-US";
}

export function buildProjectMailboxFilename(projectName, accountEmail, suffix = "mailboxes") {
  const safePart = (value, fallback) => (typeof value === "string" ? value : "")
    .replace(/[<>:"/\\|?*\x00-\x1f\x7f]+/g, "-")
    .trim()
    .replace(/\s+/g, "-")
    .replace(/^\.+|\.+$/g, "")
    .slice(0, 80) || fallback;
  return `${safePart(projectName, "project")}-${safePart(accountEmail, "all-accounts")}-${safePart(suffix, "mailboxes")}.txt`;
}

export function buildProjectMailboxExportText(mailboxes, origin = globalThis.location?.origin) {
  const en = isEnLocale();
  if (!Array.isArray(mailboxes)) {
    throw new TypeError(en ? "Invalid project mailbox data format." : "项目邮箱数据格式无效。");
  }

  return mailboxes.map((mailbox) => {
    const address = mailbox?.address;
    if (typeof address !== "string" || !address.trim() || address !== address.trim() || /[\r\n]/.test(address)) {
      throw new TypeError(en ? "Invalid mailbox address format." : "邮箱地址格式无效。");
    }
    const rawPath = mailbox?.project_otp_url_path ?? mailbox?.projectOtpUrlPath;
    if (typeof rawPath !== "string" || !rawPath.trim()) {
      throw new TypeError(
        en
          ? "Missing project-scoped OTP link (icp_); fallback to personal credentials is prohibited."
          : "缺少项目级取码链接（icp_），禁止回退使用个人级邮箱凭据。",
      );
    }
    const link = buildOTPDirectLink(rawPath, origin);
    const token = new URL(link).searchParams.get("token") || "";
    if (!token.startsWith("icp_")) {
      throw new TypeError(
        en
          ? "Invalid project mailbox export link: icp_ project token required."
          : "项目邮箱导出链接格式无效：必须包含 icp_ 项目级令牌。",
      );
    }
    return `${address}-----${link}`;
  }).join("\r\n");
}

export async function collectProjectMailboxes(fetchPage, pageSize = 50) {
  const en = isEnLocale();
  if (typeof fetchPage !== "function" || !Number.isSafeInteger(pageSize) || pageSize < 1) {
    throw new TypeError(en ? "Invalid project mailbox pagination arguments." : "项目邮箱分页参数无效。");
  }

  const items = [];
  for (let pageNumber = 0; pageNumber < 10000; pageNumber += 1) {
    const page = await fetchPage({ limit: pageSize, offset: items.length });
    if (!Array.isArray(page?.items) || !Number.isSafeInteger(page?.total) || page.total < 0 ||
      page.items.length > pageSize || items.length + page.items.length > page.total) {
      throw new TypeError(en ? "Invalid project mailbox list response format." : "项目邮箱列表响应格式无效。");
    }
    items.push(...page.items);
    if (items.length === page.total) return items;
    if (page.items.length === 0) break;
  }
  throw new Error(en ? "Incomplete project mailbox read; please retry." : "项目邮箱列表读取未完成，请重试。");
}
