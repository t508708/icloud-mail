import { tt } from "../../i18n/index.js";

/**
 * 隐私邮箱（Aliases）领域纯函数：状态判定、Apple 主号标识格式化与安全导出构建器。
 */

export function parseRouteAccountId(query) {
  const raw = query?.account_id ?? query?.accountId;
  const text = Array.isArray(raw)
    ? String(raw[0] ?? "").trim()
    : String(raw ?? "").trim();
  if (!text) return "";
  const numeric = Number(text);
  return Number.isInteger(numeric) && numeric > 0 ? numeric : text;
}

export function parseRouteAliasQuery(query) {
  const raw = query?.query;
  const text = Array.isArray(raw)
    ? String(raw[0] ?? "").trim()
    : String(raw ?? "").trim();
  return text.slice(0, 200);
}

export function isAliasConfirmationPending(alias) {
  return (
    !alias?.enabled &&
    String(alias?.lastSyncError || "").trim() ===
      "APPLE_ALIAS_CONFIRMATION_PENDING"
  );
}

export function formatAccountIdentity(account) {
  const email = String(account?.email || account?.accountEmail || "");
  if (account?.mailboxType === "custom") {
    const suffix = String(account?.emailSuffix || "").replace(/^@+/, "");
    if (suffix) return `@${suffix}`;
  }
  if (account?.mailboxType == null && email.startsWith("custom@")) {
    return email.slice("custom".length);
  }
  return email;
}

export function formatAliasAccountFromList(alias, accountList = []) {
  const list = Array.isArray(accountList) ? accountList : [];
  const account = list.find(
    (item) => String(item.id) === String(alias?.accountId),
  );
  return formatAccountIdentity(account || alias);
}

export function isAliasExportable(alias) {
  if (!alias?.address || alias?.canRevealCredentials === false) {
    return false;
  }
  if (
    alias?.summaryOnly ||
    (!alias?.apiKey &&
      !alias?.imapPassword &&
      !alias?.clientId &&
      !alias?.refreshToken &&
      !alias?.otpUrlPath &&
      (alias?.hasImapPassword !== undefined ||
        alias?.hasOauthCredentials !== undefined))
  ) {
    return Boolean(
      alias?.hasImapPassword &&
        alias?.hasOauthCredentials &&
        alias?.canRevealCredentials !== false,
    );
  }
  return Boolean(
    alias?.apiKey &&
      alias?.imapPassword &&
      alias?.clientId &&
      alias?.refreshToken &&
      alias?.otpUrlPath,
  );
}

export function isLegacyDirectLinkAvailable(alias) {
  return Boolean(
    !isAliasConfirmationPending(alias) &&
      alias?.credentialMode === "legacy" &&
      (alias?.directLinkPath ||
        alias?.legacyDirectLinkPath ||
        (alias?.hasLegacyDirectLink && alias?.canRevealCredentials !== false)),
  );
}

export function isAliasReceiveAvailable(alias) {
  return Boolean(
    !isAliasConfirmationPending(alias) &&
      (alias?.otpUrlPath ||
        alias?.directLinkPath ||
        alias?.legacyDirectLinkPath ||
        ((alias?.hasOtpLink || alias?.hasLegacyDirectLink) &&
          alias?.canRevealCredentials !== false)),
  );
}

export function isAliasShareLinkAvailable(alias) {
  return Boolean(
    !isAliasConfirmationPending(alias) &&
      (alias?.inboxSharePath ||
        alias?.inbox_share_path ||
        ((alias?.hasInboxShareLink || alias?.has_inbox_share_link) &&
          alias?.canRevealCredentials !== false)),
  );
}

const FORMULA_DANGEROUS_PREFIX = /^(?:[\t\r]|[\s]*[=+\-@])/;

export function sanitizeCsvCell(rawValue) {
  if (rawValue === null || rawValue === undefined) return "";
  let text = String(rawValue).replace(/\r\n/g, "\n").replace(/\r/g, "\n");
  if (FORMULA_DANGEROUS_PREFIX.test(text)) {
    text = `'${text}`;
  }
  if (/[",\n]/.test(text)) {
    return `"${text.replace(/"/g, '""')}"`;
  }
  return text;
}

export function resolveAliasStatusText(alias) {
  if (isAliasConfirmationPending(alias)) return tt("等待目录确认", "Pending Sync");
  if (alias?.accountEnabled === false && alias?.configuredEnabled) return tt("随主号暂停", "Paused by Account");
  if (alias?.enabled === false || alias?.configuredEnabled === false) return tt("已停用", "Disabled");
  return tt("正常启用", "Active");
}

export function buildAliasesCsvText(
  items,
  { includeCredentials = false, resolveAccountIdentity } = {},
) {
  const list = Array.isArray(items) ? items : [];
  const baseHeaders = [
    "id",
    "address",
    "label",
    "account_id",
    "account_identity",
    "group_name",
    "status",
    "credential_mode",
    "last_accessed_at",
    "latest_received_at",
  ];
  const secretHeaders = includeCredentials
    ? ["api_key", "otp_url_path", "inbox_share_path", "imap_password", "client_id", "refresh_token"]
    : [];
  const headers = [...baseHeaders, ...secretHeaders];
  const rows = [headers.join(",")];

  for (const item of list) {
    const accountLabel =
      typeof resolveAccountIdentity === "function"
        ? resolveAccountIdentity(item)
        : formatAccountIdentity(item);
    const baseCols = [
      item?.id ?? "",
      item?.address ?? "",
      item?.label ?? "",
      item?.accountId ?? "",
      accountLabel ?? "",
      item?.groupName || tt("未分组", "Ungrouped"),
      resolveAliasStatusText(item),
      item?.credentialMode ?? "",
      item?.lastAccessedAt ?? "",
      item?.latestReceivedAt ?? "",
    ];
    const secretCols = includeCredentials
      ? [
          item?.apiKey ?? item?.api_key ?? "",
          item?.otpUrlPath ?? "",
          item?.inboxSharePath ?? item?.inbox_share_path ?? "",
          item?.imapPassword ?? "",
          item?.clientId ?? "",
          item?.refreshToken ?? "",
        ]
      : [];
    rows.push([...baseCols, ...secretCols].map(sanitizeCsvCell).join(","));
  }

  return `\uFEFF${rows.join("\r\n")}`;
}

export function buildAliasesJsonText(
  items,
  { includeCredentials = false, resolveAccountIdentity } = {},
) {
  const list = Array.isArray(items) ? items : [];
  const records = list.map((item) => {
    const accountLabel =
      typeof resolveAccountIdentity === "function"
        ? resolveAccountIdentity(item)
        : formatAccountIdentity(item);
    const entry = {
      id: item?.id ?? null,
      address: item?.address ?? "",
      label: item?.label ?? "",
      accountId: item?.accountId ?? null,
      accountIdentity: accountLabel ?? "",
      groupId: item?.groupId ?? null,
      groupName: item?.groupName || tt("未分组", "Ungrouped"),
      enabled: Boolean(item?.enabled),
      status: resolveAliasStatusText(item),
      credentialMode: item?.credentialMode ?? "",
      lastAccessedAt: item?.lastAccessedAt || null,
      latestReceivedAt: item?.latestReceivedAt || null,
    };
    if (includeCredentials) {
      entry.apiKey = item?.apiKey || item?.api_key || "";
      entry.otpUrlPath = item?.otpUrlPath || "";
      entry.inboxSharePath = item?.inboxSharePath || item?.inbox_share_path || "";
      entry.imapPassword = item?.imapPassword || "";
      entry.clientId = item?.clientId || "";
      entry.refreshToken = item?.refreshToken || "";
    }
    return entry;
  });

  return JSON.stringify(
    {
      exportedAt: new Date().toISOString(),
      count: records.length,
      includeCredentials: Boolean(includeCredentials),
      items: records,
    },
    null,
    2,
  );
}
