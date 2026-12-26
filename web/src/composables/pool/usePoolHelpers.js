import { formatTime } from "../../utils/format.js";

const POOL_STATE_TYPES = {
  loading: "info",
  available: "success",
  leased: "warning",
  used: "primary",
  paused: "info",
  released: "info",
  expired: "info",
};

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
