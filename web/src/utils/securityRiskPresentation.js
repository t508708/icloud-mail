export function riskDeadlineMs(account = {}) {
  for (const raw of [account.frozen_until, account.cooldown_until]) {
    if (raw == null || raw === "") continue;
    const numeric = typeof raw === "number" || /^\d+(?:\.\d+)?$/.test(String(raw));
    const value = numeric ? Number(raw) * (Number(raw) < 1e12 ? 1000 : 1) : Date.parse(String(raw));
    if (Number.isFinite(value) && value > 0) return value;
  }
  return null;
}

export function riskCountdown(account, now = Date.now()) {
  const until = riskDeadlineMs(account);
  if (until === null) return null;
  const total = Math.max(0, Math.ceil((until - now) / 1000));
  return { hours: Math.floor(total / 3600), minutes: Math.floor(total % 3600 / 60), seconds: total % 60, total };
}

export function trustedPhoneLabel(cluster = {}) {
  if (cluster.masked_sample) return String(cluster.masked_sample);
  const code = String(cluster.dial_code || "").replace(/^\+/, "");
  return [code ? `+${code}` : "", `••••${cluster.last_digits || ""}`].filter(Boolean).join(" ");
}
