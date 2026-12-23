/**
 * 生成严格脱敏的诊断摘要文本，供用户在遇到报错或部署异常时一键复制发到交流群排查。
 * 绝不包含密码、Cookie、Session、API Key、账号邮箱或其他私密信息。
 */

function cleanLine(value, maxLen = 160) {
  const raw = String(value ?? "")
    .replace(/[\r\n\t]+/g, " ")
    .replace(/\s{2,}/g, " ")
    .trim();
  if (!raw) return "";
  return raw.length > maxLen ? `${raw.slice(0, maxLen)}…` : raw;
}

export function buildRedactedDiagnosticText({
  version = "",
  buildMode = "",
  commit = "",
  routePath = "",
  locale = "",
  summary = "",
  diagnosticDetails = "",
  requestId = "",
  httpStatus = "",
} = {}) {
  const lines = ["[iCloud Mail Diagnostic Summary]"];
  const versionText = cleanLine(version, 48);
  const modeText = cleanLine(buildMode, 24);
  const commitText = cleanLine(commit, 12);
  if (versionText || modeText) {
    const meta = [versionText || "unknown", modeText, commitText ? `commit=${commitText.slice(0, 8)}` : ""]
      .filter(Boolean)
      .join(" · ");
    lines.push(`Version: ${meta}`);
  }
  const safePath = cleanLine(routePath, 96).split("?")[0];
  if (safePath) lines.push(`Page: ${safePath}`);
  const safeLocale = cleanLine(locale, 16);
  if (safeLocale) lines.push(`Locale: ${safeLocale}`);
  const safeStatus = cleanLine(httpStatus, 16);
  if (safeStatus) lines.push(`Status: ${safeStatus}`);
  const safeReqId = cleanLine(requestId, 64);
  if (safeReqId) lines.push(`Request-ID: ${safeReqId}`);
  const safeDetails = cleanLine(diagnosticDetails, 240);
  if (safeDetails) lines.push(`Details: ${safeDetails}`);
  const safeSummary = cleanLine(summary, 200);
  if (safeSummary) lines.push(`Message: ${safeSummary}`);
  lines.push(`Time: ${new Date().toISOString()}`);
  return lines.join("\n");
}
