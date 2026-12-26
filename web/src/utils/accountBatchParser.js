const DELIMITER_PRIORITY = Object.freeze(["----", "\t", "|", ","]);
const VALID_ROLES = new Set(["primary", "member"]);
const VALID_REGIONS = new Set(["global", "cn"]);
const VALID_RECEIVE_MODES = new Set(["apple_native", "none", "webmail", "imap"]);
const PROXY_SCHEME_RE = /^(?:https?|socks5h?):\/\//i;
const BASIC_EMAIL_RE = /^[^\s@<>()[\]\\,;:"']+@[^\s@<>()[\]\\,;:"']+\.[^\s@<>()[\]\\,;:"']{2,}$/;

export const ACCOUNT_BATCH_MAX_ITEMS = 100;

export function normalizeBatchEmail(raw) {
  return String(raw ?? "").trim().toLowerCase();
}

export function isValidBatchEmail(raw) {
  const email = normalizeBatchEmail(raw);
  if (!email || email.length > 254) return false;
  if (/[\x00-\x1f\x7f]/.test(email)) return false;
  if (email.includes("..")) return false;
  if (!BASIC_EMAIL_RE.test(email)) return false;
  const atIndex = email.indexOf("@");
  if (atIndex <= 0 || atIndex !== email.lastIndexOf("@")) return false;
  const local = email.slice(0, atIndex);
  const domain = email.slice(atIndex + 1);
  if (!local || local.length > 64 || local.startsWith(".") || local.endsWith(".")) return false;
  if (!domain || domain.startsWith(".") || domain.endsWith(".") || domain.startsWith("-") || domain.endsWith("-")) {
    return false;
  }
  return true;
}

export function isRegionToken(raw) {
  const value = String(raw ?? "").trim().toLowerCase();
  return VALID_REGIONS.has(value);
}

export function isProxyEndpointToken(raw) {
  const value = String(raw ?? "").trim();
  if (!value || /\s/.test(value)) return false;
  if (!PROXY_SCHEME_RE.test(value)) return false;
  try {
    const parsed = new URL(value);
    return Boolean(parsed.hostname);
  } catch {
    return false;
  }
}

export function detectBatchLineDelimiter(line) {
  const text = String(line ?? "");
  for (const delimiter of DELIMITER_PRIORITY) {
    if (text.includes(delimiter)) {
      return delimiter;
    }
  }
  return "";
}

function normalizeDefaults(defaults = {}) {
  const roleRaw = String(defaults.accountRole ?? defaults.account_role ?? "primary").trim().toLowerCase();
  const regionRaw = String(defaults.region ?? "global").trim().toLowerCase();
  const receiveModeRaw = String(defaults.receiveMode ?? defaults.receive_mode ?? "apple_native").trim().toLowerCase();
  return {
    accountRole: VALID_ROLES.has(roleRaw) ? roleRaw : "primary",
    enabled: defaults.enabled !== undefined ? Boolean(defaults.enabled) : true,
    region: VALID_REGIONS.has(regionRaw) ? regionRaw : "global",
    receiveMode: VALID_RECEIVE_MODES.has(receiveModeRaw) ? receiveModeRaw : "apple_native",
    proxyEndpoint: String(defaults.proxyEndpoint ?? defaults.proxy_endpoint ?? "").trim(),
  };
}

function resolveRowClientError(row) {
  const email = String(row.email ?? "").trim();
  if (!email) return "missing_email";
  if (!isValidBatchEmail(email)) return "invalid_email";
  if (row._parseError) return row._parseError;
  if (row.region && !VALID_REGIONS.has(String(row.region).trim().toLowerCase())) {
    return "invalid_region";
  }
  const proxy = String(row.proxyEndpoint ?? "").trim();
  if (proxy && !isProxyEndpointToken(proxy)) {
    return "invalid_proxy";
  }
  return "";
}

/**
 * 重新计算预览行列表的本地校验错误与批内重复邮箱标记。
 * 适用于用户就地编辑邮箱或移除某行后的即时重算。
 */
export function validateBatchRows(rows = []) {
  const seenEmails = new Set();
  return (Array.isArray(rows) ? rows : []).map((row) => {
    const email = String(row.email ?? "").trim();
    const normalizedEmail = normalizeBatchEmail(email);
    const clientError = resolveRowClientError({ ...row, email });
    let duplicateInBatch = false;
    if (normalizedEmail && isValidBatchEmail(normalizedEmail)) {
      if (seenEmails.has(normalizedEmail)) {
        duplicateInBatch = true;
      } else {
        seenEmails.add(normalizedEmail);
      }
    }
    return {
      ...row,
      email,
      normalizedEmail,
      clientError,
      duplicateInBatch,
    };
  });
}

/**
 * 解析批量账号文本为规范化可编辑行列表。
 *
 * 规则：
 * - 过滤空行与 `#` / `//` 开头注释行（保留原始 1-indexed 行号）。
 * - 单一主分隔符优先级：`----` > `\t` > `|` > `,`，每行只按命中的最高优先级分隔符切分。
 * - 列语义：
 *   1 列：email
 *   2 列：email, password
 *   3 列：email, password, (region 若为 global/cn；或 proxy 若以 http/https/socks5/socks5h:// 开头；否则 name)
 *   4 列：email, password, name, (region 或 proxy)
 *   5 列：email, password, name, region, proxy
 */
export function parseAccountBatchText(rawText, defaults = {}) {
  const normalizedDefaults = normalizeDefaults(defaults);
  const lines = String(rawText ?? "").split(/\r?\n/);
  const parsed = [];

  for (let i = 0; i < lines.length; i += 1) {
    const lineNo = i + 1;
    const rawLine = lines[i].replace(/\r$/, "");
    const trimmed = rawLine.trim();
    if (!trimmed || trimmed.startsWith("#") || trimmed.startsWith("//")) {
      continue;
    }

    // 仅去除首尾普通空格，保留内部制表符以支持 `\t` 切分与中间空列
    const prepared = rawLine.replace(/^[ ]+|[ ]+$/g, "");
    const delimiter = detectBatchLineDelimiter(prepared);
    const parts = delimiter ? prepared.split(delimiter).map((col) => col.trim()) : [trimmed];

    const email = parts[0] ?? "";
    const password = parts.length >= 2 ? parts[1] ?? "" : "";
    let name = "";
    let region = normalizedDefaults.region;
    let proxyEndpoint = normalizedDefaults.proxyEndpoint;
    let parseError = "";

    if (parts.length > 5) {
      parseError = "too_many_columns";
      name = parts[2] ?? "";
      if (parts[3] && isRegionToken(parts[3])) {
        region = parts[3].toLowerCase();
      }
      if (parts[4] && isProxyEndpointToken(parts[4])) {
        proxyEndpoint = parts[4];
      }
    } else if (parts.length === 3) {
      const col3 = parts[2];
      if (col3) {
        if (isRegionToken(col3)) {
          region = col3.toLowerCase();
        } else if (isProxyEndpointToken(col3)) {
          proxyEndpoint = col3;
        } else {
          name = col3;
        }
      }
    } else if (parts.length === 4) {
      name = parts[2] ?? "";
      const col4 = parts[3];
      if (col4) {
        if (isRegionToken(col4)) {
          region = col4.toLowerCase();
        } else if (isProxyEndpointToken(col4)) {
          proxyEndpoint = col4;
        } else {
          parseError = "invalid_fourth_column";
        }
      }
    } else if (parts.length === 5) {
      name = parts[2] ?? "";
      const col4 = parts[3];
      const col5 = parts[4];
      if (col4) {
        if (isRegionToken(col4)) {
          region = col4.toLowerCase();
        } else {
          parseError = "invalid_region";
        }
      }
      if (col5) {
        if (isProxyEndpointToken(col5)) {
          proxyEndpoint = col5;
        } else if (!parseError) {
          parseError = "invalid_proxy";
        }
      }
    }

    parsed.push({
      id: `line-${lineNo}-${parsed.length}`,
      lineNo,
      rawLine,
      delimiter,
      email,
      password,
      name,
      accountRole: normalizedDefaults.accountRole,
      enabled: normalizedDefaults.enabled,
      region,
      proxyEndpoint,
      receiveMode: normalizedDefaults.receiveMode,
      _parseError: parseError,
      clientError: "",
      duplicateInBatch: false,
    });
  }

  return validateBatchRows(parsed);
}

/**
 * 组装发送给 `POST /api/v1/accounts/batch` 的严格契约请求体。
 */
export function buildBatchCreatePayload({
  rows = [],
  defaults = {},
  onDuplicate = "skip",
  dryRun = false,
} = {}) {
  const normalizedDefaults = normalizeDefaults(defaults);
  const autoLoginEnabled = Boolean(defaults.autoLoginEnabled ?? defaults.auto_login_enabled);
  const sharedEndpoint = String(defaults.proxyEndpoint ?? defaults.proxy_endpoint ?? "").trim();
  const sharedUpstream = String(defaults.proxyUpstream ?? defaults.proxy_upstream ?? "").trim();

  const requestDefaults = {
    account_role: normalizedDefaults.accountRole,
    mailbox_type: "icloud",
    receive_mode: normalizedDefaults.receiveMode,
    enabled: normalizedDefaults.enabled,
    region: normalizedDefaults.region,
    auto_login_enabled: autoLoginEnabled,
  };
  if (sharedEndpoint) {
    requestDefaults.proxy = {
      enabled: true,
      endpoint: sharedEndpoint,
      ...(sharedUpstream ? { upstream: sharedUpstream } : {}),
    };
  }

  const items = (Array.isArray(rows) ? rows : []).map((row) => {
    const item = {
      account_role: VALID_ROLES.has(String(row.accountRole || "").toLowerCase())
        ? String(row.accountRole).toLowerCase()
        : normalizedDefaults.accountRole,
      name: String(row.name ?? "").trim(),
      email: String(row.email ?? "").trim(),
      enabled: row.enabled !== undefined ? Boolean(row.enabled) : normalizedDefaults.enabled,
      mailbox_type: "icloud",
      receive_mode: VALID_RECEIVE_MODES.has(String(row.receiveMode || "").toLowerCase())
        ? String(row.receiveMode).toLowerCase()
        : normalizedDefaults.receiveMode,
    };

    const rowProxyEndpoint = String(row.proxyEndpoint ?? "").trim();
    if (rowProxyEndpoint && rowProxyEndpoint !== sharedEndpoint) {
      item.proxy = {
        enabled: true,
        endpoint: rowProxyEndpoint,
        ...(sharedUpstream ? { upstream: sharedUpstream } : {}),
      };
    }

    const rowPassword = String(row.password ?? "");
    const rowRegion = VALID_REGIONS.has(String(row.region || "").toLowerCase())
      ? String(row.region).toLowerCase()
      : normalizedDefaults.region;

    if (rowPassword || autoLoginEnabled || rowRegion !== normalizedDefaults.region) {
      item.auto_login = {
        enabled: autoLoginEnabled,
        region: rowRegion,
        code_source: "trusted_device_local",
        ...(rowPassword ? { password: rowPassword } : {}),
      };
    }

    return item;
  });

  return {
    dry_run: Boolean(dryRun),
    on_duplicate: ["skip", "fail", "abort"].includes(onDuplicate) ? onDuplicate : "skip",
    defaults: requestDefaults,
    items,
  };
}
