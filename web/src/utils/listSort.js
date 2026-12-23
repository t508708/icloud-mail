export const ALIASES_SORT_KEYS = Object.freeze([
  "address",
  "label",
  "account_email",
  "enabled",
  "created_at",
  "updated_at",
  "latest_received_at",
]);

export const POOL_MEMBERS_SORT_KEYS = Object.freeze([
  "id",
  "address",
  "account_email",
  "enabled",
  "lease_state",
  "updated_at",
]);

export const POOL_LEASES_SORT_KEYS = Object.freeze([
  "id",
  "address",
  "client_name",
  "status",
  "created_at",
  "expires_at",
]);

export const POOL_SHARED_SORT_KEYS = Object.freeze([
  "id",
  "address",
  "account_email",
  "enabled",
  "updated_at",
]);

export const POOL_ACCOUNTS_SORT_KEYS = Object.freeze([
  "id",
  "email",
  "pool_enabled",
  "total_aliases",
  "available_aliases",
]);

export const POOL_CLIENTS_SORT_KEYS = Object.freeze([
  "id",
  "name",
  "enabled",
  "rate_limit_rpm",
  "max_active_leases",
  "created_at",
]);

export const ACCOUNTS_SORT_KEYS = Object.freeze([
  "email",
  "alias_count",
  "health_bucket",
  "credential_expires_at",
  "created_at",
  "updated_at",
]);

export const TASKS_SORT_KEYS = Object.freeze([
  "id",
  "kind",
  "status",
  "total_count",
  "created_at",
  "updated_at",
]);

export const AUDIT_SORT_KEYS = Object.freeze([
  "id",
  "created_at",
  "action",
  "username",
  "result",
]);

export const RUNTIME_LOGS_SORT_KEYS = Object.freeze(["id", "time", "level"]);

export const CHALLENGES_SORT_KEYS = Object.freeze([
  "created_at",
  "expires_at",
  "status",
  "account_email",
]);

export const FAMILY_SORT_KEYS = Object.freeze([
  "email",
  "role",
  "status",
  "member_count",
]);

export function normalizeSortOrder(value, fallback = "desc") {
  const normalized = String(value ?? "").trim().toLowerCase();
  if (normalized === "asc" || normalized === "ascending") return "asc";
  if (normalized === "desc" || normalized === "descending") return "desc";
  return fallback;
}

export function resolveSortQuery(options = {}, allowedKeys = null) {
  const rawSort = String(options?.sort ?? options?.sortBy ?? "").trim();
  if (!rawSort) return {};
  if (Array.isArray(allowedKeys) && allowedKeys.length > 0 && !allowedKeys.includes(rawSort)) {
    return {};
  }
  const order = normalizeSortOrder(options?.order ?? options?.sortOrder, "desc");
  return { sort: rawSort, order };
}

export function appendSortParams(searchParams, options = {}, allowedKeys = null) {
  const { sort, order } = resolveSortQuery(options, allowedKeys);
  if (sort) {
    searchParams.set("sort", sort);
    searchParams.set("order", order);
  }
  return searchParams;
}

export function cycleSortState(currentSort = "", currentOrder = "", targetKey = "") {
  const key = String(targetKey ?? "").trim();
  if (!key) return { sort: "", order: "", sortBy: "", sortOrder: "" };
  const activeSort = String(currentSort ?? "").trim();
  const activeOrder = normalizeSortOrder(currentOrder, "");
  if (activeSort !== key || !activeOrder) {
    return { sort: key, order: "asc", sortBy: key, sortOrder: "asc" };
  }
  if (activeOrder === "asc") {
    return { sort: key, order: "desc", sortBy: key, sortOrder: "desc" };
  }
  return { sort: "", order: "", sortBy: "", sortOrder: "" };
}

export function resolveAriaSort(activeSort = "", activeOrder = "", sortKey = "") {
  const key = String(sortKey ?? "").trim();
  if (!key || String(activeSort ?? "").trim() !== key) return "none";
  const order = normalizeSortOrder(activeOrder, "");
  if (order === "asc") return "ascending";
  if (order === "desc") return "descending";
  return "none";
}
