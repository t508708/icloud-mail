import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";

export function normalizePoolClientCommercial(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    id: firstDefined(src, "id", "ID") ?? null,
    project: String(firstDefined(src, "project", "Project") || ""),
    enabled: firstDefined(src, "enabled", "Enabled") !== false,
    expiresAt: firstDefined(src, "expires_at", "expiresAt", "ExpiresAt") || null,
    requestRate: integerAtLeast(firstDefined(src, "request_rate", "requestRate", "rate_limit_rpm", "rateLimitRpm"), 0, 0),
    dailyClaimLimit: integerAtLeast(firstDefined(src, "daily_claim_limit", "dailyClaimLimit", "daily_quota"), 0, 0),
    activeLeaseLimit: integerAtLeast(firstDefined(src, "active_lease_limit", "activeLeaseLimit"), 0, 0),
    dailyDeliveryLimit: integerAtLeast(firstDefined(src, "daily_delivery_limit", "dailyDeliveryLimit"), 0, 0),
    todayClaimCount: integerAtLeast(firstDefined(src, "today_claim_count", "todayClaimCount"), 0, 0),
    activeLeaseCount: integerAtLeast(firstDefined(src, "active_lease_count", "activeLeaseCount"), 0, 0),
    todayDeliveryCount: integerAtLeast(firstDefined(src, "today_delivery_count", "todayDeliveryCount"), 0, 0),
    webhookEnabled: Boolean(firstDefined(src, "webhook_enabled", "webhookEnabled")),
    webhookUrl: String(firstDefined(src, "webhook_url", "webhookUrl") || ""),
    webhookSecretConfigured: Boolean(
      firstDefined(src, "webhook_secret_configured", "webhookSecretConfigured", "has_webhook_secret"),
    ),
    webhookEvents: Array.isArray(src.webhook_events || src.webhookEvents)
      ? (src.webhook_events || src.webhookEvents).map(String)
      : ["mail.otp.extracted", "mail.received"],
  };
}

export function normalizeWebhookDelivery(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    id: firstDefined(src, "id", "ID") ?? null,
    eventId: String(firstDefined(src, "event_id", "eventId") || ""),
    eventType: String(firstDefined(src, "event_type", "eventType") || ""),
    status: String(firstDefined(src, "status", "state") || "pending"),
    attempts: integerAtLeast(firstDefined(src, "attempts", "attempt_count"), 0, 0),
    httpStatus: integerAtLeast(firstDefined(src, "http_status", "httpStatus", "response_status"), 0, 0),
    lastError: String(firstDefined(src, "last_error", "lastError", "error_message") || ""),
    createdAt: firstDefined(src, "created_at", "createdAt") || null,
    deliveredAt: firstDefined(src, "delivered_at", "deliveredAt") || null,
    nextRetryAt: firstDefined(src, "next_retry_at", "nextRetryAt") || null,
  };
}

export async function updatePoolClientPolicy(clientId, payload, csrfToken) {
  const data = await apiRequest(`/pool/clients/${encodeURIComponent(clientId)}/policy`, {
    method: "PUT",
    body: payload,
    csrfToken,
  });
  return normalizePoolClientCommercial(data?.data || data?.client || data || {});
}

export async function testPoolClientWebhook(clientId, csrfToken) {
  const data = await apiRequest(`/pool/clients/${encodeURIComponent(clientId)}/webhook/test`, {
    method: "POST",
    body: {},
    csrfToken,
  });
  return data?.data || data || {};
}

export async function listPoolClientWebhookDeliveries(clientId, options = {}) {
  const qs = new URLSearchParams();
  if (options.limit) qs.set("limit", String(options.limit));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const data = await apiRequest(
    `/pool/clients/${encodeURIComponent(clientId)}/webhook/deliveries${suffix}`,
    { method: "GET", signal: options.signal },
  );
  const res = data?.data || data || {};
  const items = Array.isArray(res) ? res : listFrom(res, "items", "deliveries");
  return items.map(normalizeWebhookDelivery);
}

export async function getPoolUsageSummary(params = {}, options = {}) {
  const qs = new URLSearchParams();
  if (params.days) qs.set("days", String(params.days));
  if (params.clientId) qs.set("client_id", String(params.clientId));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const data = await apiRequest(`/pool/usage-summary${suffix}`, {
    method: "GET",
    signal: options.signal,
  });
  return data?.data || data || {};
}
