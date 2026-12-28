/**
 * 生成严格脱敏的诊断摘要文本，供用户在遇到报错或部署异常时一键复制发到交流群排查。
 * 绝不包含密码、Cookie、Session、API Key、账号邮箱或其他私密信息。
 */

const EMAIL_PATTERN = /\b[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}\b/g;
const JWT_PATTERN = /\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g;
const AUTH_SCHEME_PATTERN = /\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}/gi;
const KNOWN_SECRET_PREFIX_PATTERN = /\b(?:pool|sk|pk|rk|ghp|gho|ghu|ghs|glpat|xox[baprs])_[A-Za-z0-9_-]{8,}\b/gi;
const SENSITIVE_KV_PATTERN =
  /\b(password|passwd|pwd|cookie|set-cookie|session(?:_id)?|token|access_token|refresh_token|id_token|share_token|csrf(?:_token)?|api[_-]?key|apikey|secret|client_secret|authorization|x-api-key|x-csrf-token|dsid|myacinfo|scnt|x-apple-id-session-id)\s*([:=])\s*("[^"]*"|'[^']*'|[^\s;,|&·]+)/gi;
const FULL_URL_PATTERN = /\bhttps?:\/\/[^\s"'<>]+/gi;
const LONG_CREDENTIAL_PATTERN = /\b(?:[0-9a-fA-F]{32,}|(?=[A-Za-z0-9+/_-]{32,}\b)(?=[A-Za-z0-9+/_-]*[A-Za-z])(?=[A-Za-z0-9+/_-]*\d)[A-Za-z0-9+/_-]{32,}={0,2})\b/g;

export function redactEndpointUrl(rawUrl) {
  const input = String(rawUrl ?? "").trim();
  if (!input) return "";
  try {
    const parsed = new URL(input, "https://placeholder.invalid");
    const isAbsolute = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(input);
    const safePath = parsed.pathname
      .split("/")
      .map((segment) => {
        if (!segment) return "";
        const decoded = (() => {
          try {
            return decodeURIComponent(segment);
          } catch {
            return segment;
          }
        })();
        if (EMAIL_PATTERN.test(decoded)) {
          EMAIL_PATTERN.lastIndex = 0;
          return ":redacted-email";
        }
        EMAIL_PATTERN.lastIndex = 0;
        if (
          decoded.length >= 24 &&
          !/^[0-9]+$/.test(decoded) &&
          /[A-Za-z]/.test(decoded) &&
          /\d/.test(decoded)
        ) {
          return ":redacted";
        }
        return segment;
      })
      .join("/");
    if (!isAbsolute) {
      return safePath || "/";
    }
    const authPrefix = parsed.username || parsed.password ? "[redacted]@" : "";
    return `${parsed.protocol}//${authPrefix}${parsed.host}${safePath}`;
  } catch {
    return input.split(/[?#]/, 1)[0].replace(/\/\/[^/@]+@/, "//[redacted]@");
  }
}

export function redactSensitiveText(value) {
  let text = String(value ?? "");
  if (!text) return "";
  text = text.replace(FULL_URL_PATTERN, (match) => redactEndpointUrl(match));
  text = text.replace(/(^|[\s(])(\/[^\s"'<>?#]+)\?[^\s"'<>#]+(?:#[^\s"'<>]*)?/g, (_, prefix, path) => {
    return `${prefix}${redactEndpointUrl(path)}`;
  });
  text = text.replace(JWT_PATTERN, "[redacted-jwt]");
  text = text.replace(AUTH_SCHEME_PATTERN, "$1 [redacted]");
  text = text.replace(SENSITIVE_KV_PATTERN, (_, key, sep) => `${key}${sep}[redacted]`);
  text = text.replace(KNOWN_SECRET_PREFIX_PATTERN, "[redacted-secret]");
  text = text.replace(EMAIL_PATTERN, "[redacted-email]");
  text = text.replace(LONG_CREDENTIAL_PATTERN, (match) => {
    if (/^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/.test(match)) {
      return match;
    }
    return "[redacted-credential]";
  });
  return text;
}

function cleanLine(value, maxLen = 160, { redact = true } = {}) {
  const normalized = String(value ?? "")
    .replace(/[\r\n\t]+/g, " ")
    .replace(/\s{2,}/g, " ")
    .trim();
  if (!normalized) return "";
  const raw = redact ? redactSensitiveText(normalized) : normalized;
  return raw.length > maxLen ? `${raw.slice(0, maxLen)}…` : raw;
}

function sanitizeRoutePath(routePath) {
  const cleaned = cleanLine(routePath, 160, { redact: false });
  if (!cleaned) return "";
  const redacted = redactEndpointUrl(cleaned.split(/[?#]/, 1)[0]);
  return redacted.length > 96 ? `${redacted.slice(0, 96)}…` : redacted;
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
  occurredAt = "",
} = {}) {
  const lines = ["[iCloud Mail Diagnostic Summary]"];
  const versionText = cleanLine(version, 48);
  const modeText = cleanLine(buildMode, 24);
  const commitText = cleanLine(commit, 12, { redact: false });
  if (versionText || modeText) {
    const meta = [versionText || "unknown", modeText, commitText ? `commit=${commitText.slice(0, 8)}` : ""]
      .filter(Boolean)
      .join(" · ");
    lines.push(`Version: ${meta}`);
  }
  const safePath = sanitizeRoutePath(routePath);
  if (safePath) lines.push(`Page: ${safePath}`);
  const safeLocale = cleanLine(locale, 16);
  if (safeLocale) lines.push(`Locale: ${safeLocale}`);
  const safeStatus = cleanLine(httpStatus, 16);
  if (safeStatus) lines.push(`Status: ${safeStatus}`);
  const safeReqId = cleanLine(requestId, 64, { redact: true });
  if (safeReqId) lines.push(`Request-ID: ${safeReqId}`);
  const safeDetails = cleanLine(diagnosticDetails, 240, { redact: true });
  if (safeDetails) lines.push(`Details: ${safeDetails}`);
  const safeSummary = cleanLine(summary, 200, { redact: true });
  if (safeSummary) lines.push(`Message: ${safeSummary}`);
  const parsedTime = occurredAt ? Date.parse(String(occurredAt)) : Number.NaN;
  const safeTime = Number.isFinite(parsedTime) ? new Date(parsedTime).toISOString() : new Date().toISOString();
  lines.push(`Time: ${safeTime}`);
  return lines.join("\n");
}
