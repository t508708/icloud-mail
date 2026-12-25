import { tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import {
  firstDefined,
  integerAtLeast,
  listFrom,
  listQuery,
  normalizeListPage,
} from "../helpers.js";
import {
  DEFAULT_PAGE_SIZE,
  MAX_PAGE_SIZE,
} from "../../utils/pagination.js";
import { ALIASES_SORT_KEYS, resolveSortQuery } from "../../utils/listSort.js";
import {
  normalizeAlias,
  normalizeAliasCountSummary,
  normalizeAliasDeletionJob,
  normalizeMailGroup,
} from "./normalizers.js";
import {
  aliasMutationResult,
  collectOffsetPages,
  normalizeAccountDetail,
  normalizeAliasCreationJob,
  normalizeAutoCreationResult,
  normalizeCreatedAlias,
  normalizeRandomAliasResult,
  normalizeSyncSummary,
} from "./shared.js";

export async function getMailGroups() {
  const data = await apiRequest("/groups");
  return listFrom(data, "groups", "items").map(normalizeMailGroup);
}

export async function createMailGroup(name, csrfToken) {
  const data = await apiRequest("/groups", {
    method: "POST",
    body: { name },
    csrfToken,
  });
  return normalizeMailGroup(data?.group || data || {});
}

export async function updateMailGroup(id, name, csrfToken) {
  const data = await apiRequest(`/groups/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: { name },
    csrfToken,
  });
  return normalizeMailGroup(data?.group || data || {});
}

export function deleteMailGroup(id, csrfToken) {
  return apiRequest(`/groups/${encodeURIComponent(id)}`, {
    method: "DELETE",
    csrfToken,
  });
}

export async function createRandomAliases(accountId, payload, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/aliases/random`,
    {
      method: "POST",
      body: payload,
      csrfToken,
    },
  );
  return normalizeRandomAliasResult(data?.data || data || {});
}

export async function createAliasCreationJob(accountId, payload, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/aliases/creation-job`, { method: "POST", body: payload, csrfToken });
  return normalizeAliasCreationJob(data?.data || data);
}

export async function getAliasCreationJob(accountId, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/aliases/creation-job`, { method: "GET", csrfToken });
  return normalizeAliasCreationJob(data?.data || data);
}

export async function stopAliasCreationJob(accountId, csrfToken) {
  const data = await apiRequest(`/accounts/${encodeURIComponent(accountId)}/aliases/creation-job/stop`, { method: "POST", body: {}, csrfToken });
  return normalizeAliasCreationJob(data?.data || data);
}

export async function setAliasAutoCreation(accountId, enabled, csrfToken) {
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/aliases/auto-create`,
    {
      method: "PUT",
      body: { enabled },
      csrfToken,
    },
  );
  return normalizeAutoCreationResult(data);
}

export async function syncAccountAliases(accountId, csrfToken) {
  const data =
    (await apiRequest(
      `/accounts/${encodeURIComponent(accountId)}/aliases/sync`,
      {
        method: "POST",
        csrfToken,
      },
    )) || {};
  return {
    ...normalizeAccountDetail(data),
    summary: normalizeSyncSummary(data.summary),
    created: listFrom(data, "created").map(normalizeCreatedAlias),
    detailStale: Boolean(
      firstDefined(data, "detail_stale", "detailStale", "DetailStale"),
    ),
  };
}

export async function createAlias(accountId, payload, csrfToken) {
  return aliasMutationResult(
    await apiRequest(`/accounts/${encodeURIComponent(accountId)}/aliases`, {
      method: "POST",
      body: payload,
      csrfToken,
    }),
  );
}

export async function createAliasNow(
  accountId,
  csrfToken,
  channel = "auto",
  extra = {},
) {
  const options =
    channel && typeof channel === "object"
      ? channel
      : extra && typeof extra === "object"
        ? extra
        : {};
  const resolvedChannel =
    typeof channel === "string" && channel.trim()
      ? channel.trim()
      : typeof options.channel === "string" && options.channel.trim()
        ? options.channel.trim()
        : "auto";
  const body = { channel: resolvedChannel };
  if (options.label !== undefined && options.label !== null) {
    const trimmedLabel = Array.from(String(options.label).trim())
      .slice(0, 120)
      .join("");
    if (trimmedLabel !== "") {
      body.label = trimmedLabel;
    }
  }
  const rawGroupId = firstDefined(options, "groupId", "group_id");
  if (rawGroupId !== undefined) {
    if (rawGroupId === null || String(rawGroupId).trim() === "") {
      if (Object.hasOwn(options, "group_id") && options.group_id === null) {
        body.group_id = null;
      }
    } else {
      const parsedGroupId = Number(rawGroupId);
      body.group_id =
        Number.isSafeInteger(parsedGroupId) && parsedGroupId > 0
          ? parsedGroupId
          : rawGroupId;
    }
  }
  const data = await apiRequest(
    `/accounts/${encodeURIComponent(accountId)}/aliases/create-now`,
    { method: "POST", body, csrfToken },
  );
  return normalizeAlias(data?.alias || data || {});
}

export async function getAliasPage(accountId = "", options = {}) {
  const query = listQuery(options, {
    account_id: accountId,
    group_id: options.groupId,
    query: options.query,
    without_latest_mail: options.withoutLatestMail === true ? "true" : "",
    with_latest_mail: options.withLatestMail === true ? "true" : "",
    pool_enrollable: options.poolEnrollable === true ? "true" : "",
    enabled:
      typeof options.enabled === "boolean" ? String(options.enabled) : "",
    view: options.view ? String(options.view).trim() : "",
    ...resolveSortQuery(options, ALIASES_SORT_KEYS),
  });
  const data = await apiRequest(`/aliases?${query}`, {
    signal: options.signal,
  });
  const page = normalizeListPage(data, normalizeAlias, ["aliases", "items"], options);
  return {
    ...page,
    summary: normalizeAliasCountSummary(firstDefined(data, "summary", "Summary"), page.total),
  };
}

export function getAllAliases(accountId = "", options = {}) {
  return collectOffsetPages(
    (pageOptions) => getAliasPage(accountId, pageOptions),
    options,
  );
}

function normalizeRevealedAliasPayload(data) {
  const payload = data?.data || data || {};
  const rawAlias =
    payload?.alias && typeof payload.alias === "object" && !Array.isArray(payload.alias)
      ? payload.alias
      : payload;
  const merged = {
    ...rawAlias,
    ...(rawAlias?.api_key === undefined && payload?.api_key !== undefined
      ? { api_key: payload.api_key }
      : {}),
    ...(rawAlias?.apiKey === undefined && payload?.apiKey !== undefined
      ? { apiKey: payload.apiKey }
      : {}),
    ...(rawAlias?.otp_url_path === undefined && payload?.otp_url_path !== undefined
      ? { otp_url_path: payload.otp_url_path }
      : {}),
    ...(rawAlias?.otpUrlPath === undefined && payload?.otpUrlPath !== undefined
      ? { otpUrlPath: payload.otpUrlPath }
      : {}),
  };
  const hasRevealedSecret = Boolean(
    merged.api_key ||
      merged.apiKey ||
      merged.imap_password ||
      merged.imapPassword ||
      merged.refresh_token ||
      merged.refreshToken ||
      merged.otp_url_path ||
      merged.otpUrlPath ||
      merged.inbox_share_path ||
      merged.inboxSharePath ||
      merged.direct_link_path ||
      merged.directLinkPath,
  );
  return normalizeAlias({
    ...merged,
    ...(hasRevealedSecret ? { summary_only: false, summaryOnly: false } : {}),
  });
}

export async function revealAliasCredentials(aliasId, csrfToken = "", options = {}) {
  const encodedId = encodeURIComponent(aliasId);
  try {
    const data = await apiRequest(`/aliases/${encodedId}/reveal`, {
      method: "POST",
      body: {},
      csrfToken,
      signal: options.signal,
    });
    return normalizeRevealedAliasPayload(data);
  } catch (error) {
    if (options.allowLegacyFallback === true && (error?.status === 404 || error?.status === 405)) {
      const fallbackData = await apiRequest(`/aliases/${encodedId}`, {
        method: "GET",
        signal: options.signal,
      });
      return normalizeRevealedAliasPayload(fallbackData);
    }
    throw error;
  }
}

function buildAliasExportRequestBody(filterOrIds = {}) {
  if (Array.isArray(filterOrIds)) {
    return { ids: filterOrIds };
  }
  const src =
    filterOrIds && typeof filterOrIds === "object" ? filterOrIds : {};
  const ids = firstDefined(src, "ids", "alias_ids", "aliasIds");
  if (Array.isArray(ids)) {
    return { ids };
  }

  const body = {};
  const accountId = firstDefined(src, "account_id", "accountId");
  if (
    accountId !== undefined &&
    accountId !== null &&
    String(accountId).trim() !== ""
  ) {
    const parsedAccountId = Number(accountId);
    body.account_id =
      Number.isSafeInteger(parsedAccountId) && parsedAccountId > 0
        ? parsedAccountId
        : accountId;
  }

  const groupId = firstDefined(src, "group_id", "groupId");
  if (groupId !== undefined && groupId !== null) {
    if (typeof groupId === "number" && Number.isSafeInteger(groupId) && groupId > 0) {
      body.group_id = groupId;
    } else if (String(groupId).trim() !== "") {
      body.group_id = String(groupId).trim();
    }
  }

  const enabled = firstDefined(src, "enabled", "Enabled");
  if (typeof enabled === "boolean") {
    body.enabled = enabled;
  }

  const query = firstDefined(src, "query", "q");
  if (query !== undefined && query !== null && String(query).trim() !== "") {
    body.query = String(query).trim();
  }

  const withLatestMail = firstDefined(src, "with_latest_mail", "withLatestMail");
  if (typeof withLatestMail === "boolean" && withLatestMail) {
    body.with_latest_mail = true;
  } else if (src.with_latest_mail === false) {
    body.with_latest_mail = false;
  }

  const withoutLatestMail = firstDefined(
    src,
    "without_latest_mail",
    "withoutLatestMail",
  );
  if (typeof withoutLatestMail === "boolean" && withoutLatestMail) {
    body.without_latest_mail = true;
  } else if (src.without_latest_mail === false) {
    body.without_latest_mail = false;
  }

  if (src.limit !== undefined && src.limit !== null) {
    body.limit = Math.min(
      MAX_PAGE_SIZE,
      integerAtLeast(src.limit, 1, DEFAULT_PAGE_SIZE),
    );
  }
  if (src.offset !== undefined && src.offset !== null) {
    body.offset = Math.min(1_000_000, integerAtLeast(src.offset, 0, 0));
  }

  return body;
}

export async function exportAliasCredentials(
  filterOrIds = {},
  csrfToken = "",
  options = {},
) {
  const body = buildAliasExportRequestBody(filterOrIds);
  const signal = options?.signal ?? filterOrIds?.signal;
  const data = await apiRequest("/aliases/export-credentials", {
    method: "POST",
    body,
    csrfToken,
    signal,
  });
  return normalizeListPage(
    data,
    normalizeRevealedAliasPayload,
    ["aliases", "items"],
    {
      limit: body.limit,
      offset: body.offset,
    },
  );
}

export function exportAllAliasCredentials(
  filters = {},
  csrfToken = "",
  { signal } = {},
) {
  const resolvedSignal = signal ?? filters?.signal;
  return collectOffsetPages(
    (pageOptions) =>
      exportAliasCredentials(pageOptions, csrfToken, { signal: resolvedSignal }),
    filters,
  );
}

export async function moveAliasToGroup(id, groupId, csrfToken) {
  const data = await apiRequest(`/aliases/${encodeURIComponent(id)}/group`, {
    method: "PATCH",
    body: { group_id: groupId == null ? null : Number(groupId) },
    csrfToken,
  });
  return normalizeAlias(data?.alias || data || {});
}

export function moveAliasesToGroup(ids, groupId, csrfToken) {
  return apiRequest("/aliases/group", {
    method: "PATCH",
    body: {
      alias_ids: ids,
      group_id: groupId == null ? null : Number(groupId),
    },
    csrfToken,
  });
}

export async function rotateAlias(id, csrfToken, credentialMode = "") {
  const operation =
    credentialMode === "v2" ? "rotate-credentials" : "rotate-key";
  return aliasMutationResult(
    await apiRequest(`/aliases/${encodeURIComponent(id)}/${operation}`, {
      method: "POST",
      csrfToken,
    }),
  );
}

function invalidRotationSummaryError() {
  const error = new Error(
    tt("轮换已提交，但服务返回的汇总无效，请重新登录后检查操作记录。", "Rotation submitted, but the summary returned was invalid. Sign in again and check the audit log."),
  );
  error.code = "ROTATION_RESULT_INVALID";
  return error;
}

function requiredRotationSummaryCount(data, ...keys) {
  const value = firstDefined(data, ...keys);
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw invalidRotationSummaryError();
  }
  return value;
}

export async function rotateAllAliasCredentials(currentPassword, csrfToken) {
  const data =
    (await apiRequest("/aliases/rotate-all-credentials", {
      method: "POST",
      body: {
        confirmation: "ROTATE_ALL",
        current_password: currentPassword,
      },
      csrfToken,
    })) || {};
  const summary = {
    total: requiredRotationSummaryCount(data, "total", "Total"),
    rotated: requiredRotationSummaryCount(data, "rotated", "Rotated"),
    migratedLegacy: requiredRotationSummaryCount(
      data,
      "migrated_legacy",
      "migratedLegacy",
      "MigratedLegacy",
    ),
    rotatedV2: requiredRotationSummaryCount(
      data,
      "rotated_v2",
      "rotatedV2",
      "RotatedV2",
    ),
    rotatedPending: requiredRotationSummaryCount(
      data,
      "rotated_pending",
      "rotatedPending",
      "RotatedPending",
    ),
    reauthenticationRequired:
      firstDefined(
        data,
        "reauthentication_required",
        "reauthenticationRequired",
        "ReauthenticationRequired",
      ) === true,
  };
  if (
    summary.rotated !== summary.migratedLegacy + summary.rotatedV2 ||
    summary.total !== summary.rotated ||
    summary.rotatedPending > summary.rotated ||
    !summary.reauthenticationRequired
  ) {
    throw invalidRotationSummaryError();
  }
  return summary;
}

export async function updateAlias(id, patch = {}, csrfToken) {
  const src = patch && typeof patch === "object" ? patch : {};
  const body = {};
  if (Object.hasOwn(src, "label")) {
    body.label = Array.from(String(src.label ?? "").trim())
      .slice(0, 120)
      .join("");
  }
  if (Object.hasOwn(src, "enabled") && typeof src.enabled === "boolean") {
    body.enabled = src.enabled;
  }
  const rawGroupId = Object.hasOwn(src, "group_id")
    ? src.group_id
    : Object.hasOwn(src, "groupId")
      ? src.groupId
      : undefined;
  if (rawGroupId !== undefined) {
    body.group_id =
      rawGroupId === null || rawGroupId === "" ? null : Number(rawGroupId);
  }
  const data = await apiRequest(`/aliases/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body,
    csrfToken,
  });
  return normalizeAlias(data?.alias || data || {});
}

export async function setAliasEnabled(id, enabled, csrfToken) {
  const data = await apiRequest(`/aliases/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: { enabled },
    csrfToken,
  });
  return normalizeAlias(data?.alias || data || {});
}

export async function updateAliasGroup(id, groupId, csrfToken) {
  const data = await apiRequest(`/aliases/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: { group_id: groupId == null ? null : Number(groupId) },
    csrfToken,
  });
  return normalizeAlias(data?.alias || data || {});
}

export function deleteAlias(id, csrfToken) {
  return apiRequest(`/aliases/${encodeURIComponent(id)}`, {
    method: "DELETE",
    csrfToken,
  });
}

export async function startAliasDeletionJob(ids, operationId, csrfToken, options = {}) {
  const data = await apiRequest("/aliases/batch?async=1", {
    method: "DELETE",
    body: { alias_ids: ids, operation_id: operationId },
    csrfToken,
    signal: options.signal,
  });
  return normalizeAliasDeletionJob(data);
}

export async function getAliasDeletionJob(jobId, options = {}) {
  const data = await apiRequest(
    `/aliases/batch/jobs/${encodeURIComponent(jobId)}`,
    { signal: options.signal },
  );
  return normalizeAliasDeletionJob(data);
}

export async function getLatestAliasDeletionJob(options = {}) {
  const data = await apiRequest("/aliases/batch/jobs/latest", {
    signal: options.signal,
  });
  return normalizeAliasDeletionJob(data);
}
