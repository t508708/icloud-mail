import { tt } from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";

const POOL_STATE_NAMES = Object.freeze(
  Object.defineProperties({}, {
    loading: { enumerable: true, get: () => tt("加载中…", "Loading…") },
    available: { enumerable: true, get: () => tt("空闲", "Available") },
    leased: { enumerable: true, get: () => tt("已分配", "Assigned") },
    used: { enumerable: true, get: () => tt("已用", "Used") },
    paused: { enumerable: true, get: () => tt("已暂停", "Paused") },
    released: { enumerable: true, get: () => tt("已释放", "Released") },
    expired: { enumerable: true, get: () => tt("已过期", "Expired") },
  }),
);

const POOL_STATE_TYPES = {
  loading: "info",
  available: "success",
  leased: "warning",
  used: "primary",
  paused: "info",
  released: "info",
  expired: "info",
};

const POOL_MEMBER_STATE_NAMES = Object.freeze(
  Object.defineProperties({}, {
    loading: { enumerable: true, get: () => tt("加载中…", "Loading…") },
    available: { enumerable: true, get: () => tt("空闲", "Available") },
    leased: { enumerable: true, get: () => tt("使用中", "In use") },
    used: { enumerable: true, get: () => tt("已占用", "Used") },
    paused: { enumerable: true, get: () => tt("已暂停", "Paused") },
  }),
);

const POOL_LEASE_STATE_NAMES = Object.freeze(
  Object.defineProperties({}, {
    loading: { enumerable: true, get: () => tt("加载中…", "Loading…") },
    leased: { enumerable: true, get: () => tt("使用中", "In use") },
    used: { enumerable: true, get: () => tt("已用完", "Used") },
    released: { enumerable: true, get: () => tt("已释放", "Released") },
    expired: { enumerable: true, get: () => tt("已过期", "Expired") },
    retiring: { enumerable: true, get: () => tt("回收中", "Retiring") },
    retired: { enumerable: true, get: () => tt("已回收", "Retired") },
  }),
);

export function memberStateName(state) {
  return POOL_MEMBER_STATE_NAMES[state] || POOL_STATE_NAMES[state] || state;
}

export function leaseStateName(state) {
  return POOL_LEASE_STATE_NAMES[state] || POOL_STATE_NAMES[state] || state;
}

export function formatLeaseRequestId(raw) {
  const val = String(raw || "").trim();
  if (!val) return "-";
  const claimHex = val.match(/^claim_([0-9a-f]{16,})$/i);
  if (claimHex) {
    const hex = claimHex[1];
    return tt(`自动分配 #${hex.slice(0, 6)}…${hex.slice(-4)}`, `Auto #${hex.slice(0, 6)}…${hex.slice(-4)}`);
  }
  if (val.length > 28) {
    return `${val.slice(0, 14)}…${val.slice(-6)}`;
  }
  return val;
}

export function stateType(state) {
  return POOL_STATE_TYPES[state] || "info";
}

export function formatPoolDate(value) {
  return formatTime(value, { seconds: true });
}

export function buildPoolQuery(params) {
  return new URLSearchParams(
    Object.entries(params).filter(([, value]) => value !== "" && value != null),
  ).toString();
}

export function buildClaimExample(origin) {
  return `curl '${origin}/api/v1/pool/claim' \\\n  -H 'Authorization: Bearer PROJECT_KEY' \\\n  -H 'Content-Type: application/json' \\\n  -d '{"request_id":"job-20260912-0001","count":1,"ttl_seconds":1800}'`;
}

export function buildCodeExample(origin) {
  return `curl '${origin}/api/v1/pool/leases/LEASE_ID/code' \\\n  -H 'Authorization: Bearer PROJECT_KEY'`;
}
