import { apiRequest } from "../client.js";
import { normalizeAccountHealthSummary } from "../../utils/accountPoolHealth.js";
import { createBatchJob } from "../modules/ops.js";

export async function getAccountHealthSummary(options = {}) {
  const data = await apiRequest("/accounts/health-summary", {
    signal: options.signal,
    bypassCache: Boolean(options.bypassCache),
  });
  return normalizeAccountHealthSummary(data);
}

// Keep every target while honoring the batch API's 200-account request limit.
// Stable per-part keys also make a partially completed submission retryable.
export async function createHealthInspectionBatches(body, csrfToken) {
  const ids = [...new Set(body.account_ids)];
  let result;
  for (let offset = 0; offset < ids.length; offset += 200) {
    result = await createBatchJob({
      ...body,
      account_ids: ids.slice(offset, offset + 200),
      idempotency_key: `${body.idempotency_key}-part-${offset / 200}`,
    }, csrfToken);
  }
  return result;
}
