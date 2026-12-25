const UTF8_ENCODER = new TextEncoder();

function isValidDnsDomain(domain) {
  if (!domain || domain.length > 253) return false;
  const labels = domain.split(".");
  for (const label of labels) {
    if (!label || label.length > 63 || label.startsWith("-") || label.endsWith("-")) return false;
    if (!/^[a-z0-9-]+$/.test(label)) return false;
  }
  return true;
}

export function validHmeSenderAddress(value) {
  if (!value || value.length > 320) return false;
  const parts = value.split("@");
  if (parts.length !== 2) return false;
  const [local, host] = parts;
  return (
    Boolean(local) &&
    /^[a-z0-9.!#$%&'*+/=?^_`{|}~-]+$/.test(local) &&
    !local.startsWith(".") &&
    !local.endsWith(".") &&
    !local.includes("..") &&
    host.includes(".") &&
    isValidDnsDomain(host)
  );
}

const ENVELOPE_RECIPIENT_HEADER_PRIORITY = [
  "x-original-to",
  "x-apple-original-to",
  "original-recipient",
  "x-original-recipient",
  "x-apple-original-recipient",
  "final-recipient",
  "x-original-rcpt-to",
  "envelope-to",
  "x-envelope-to",
  "x-forwarded-to",
  "delivered-to",
  "x-delivered-to",
  "x-rcpt-to",
];

const DISPLAY_RECIPIENT_HEADER_PRIORITY = [
  "to",
  "cc",
  "apparently-to",
  "resent-to",
  "resent-cc",
];

const RFC822_RECIPIENT_HEADERS = new Set([
  "original-recipient",
  "x-original-recipient",
  "x-apple-original-recipient",
  "final-recipient",
]);

const SPECIAL_PUNCT = new Set(["<", ">", "@", ".", ":", ";"]);
const ATEXT_RE = /^[a-z0-9!#$%&'*+/=?^_`{|}~-]+$/i;
const DOT_ATOM_RE = /^[a-z0-9!#$%&'*+/=?^_`{|}~-]+(?:\.[a-z0-9!#$%&'*+/=?^_`{|}~-]+)*$/i;

function splitRecipientHeaderList(raw) {
  const parts = [];
  let current = "";
  let inQuotes = false;
  let commentDepth = 0;
  let escaped = false;
  for (const ch of String(raw ?? "")) {
    if (escaped) {
      current += ch;
      escaped = false;
      continue;
    }
    if (ch === "\\") {
      if (!inQuotes && commentDepth === 0) return null;
      current += ch;
      escaped = true;
      continue;
    }
    if (commentDepth > 0) {
      if (ch === "(") commentDepth += 1;
      else if (ch === ")") commentDepth -= 1;
      current += ch;
      continue;
    }
    if (ch === '"') {
      inQuotes = !inQuotes;
      current += ch;
      continue;
    }
    if (!inQuotes && ch === "(") {
      commentDepth = 1;
      current += ch;
      continue;
    }
    if (ch === "," && !inQuotes && commentDepth === 0) {
      parts.push(current);
      current = "";
      continue;
    }
    current += ch;
  }
  if (inQuotes || commentDepth !== 0 || escaped) return null;
  if (current) parts.push(current);
  return parts;
}

function tokenizeMailboxSegment(raw) {
  const src = String(raw ?? "");
  const tokens = [];
  let i = 0;
  while (i < src.length) {
    const ch = src[i];
    if (ch === " " || ch === "\t") {
      i += 1;
      continue;
    }
    if (ch === "(") {
      let depth = 1;
      i += 1;
      while (i < src.length && depth > 0) {
        const c = src[i];
        if (c === "\\") {
          i += 2;
          continue;
        }
        if (c === "(") depth += 1;
        else if (c === ")") depth -= 1;
        i += 1;
      }
      if (depth !== 0) return null;
      continue;
    }
    if (ch === '"') {
      let unescaped = "";
      i += 1;
      let closed = false;
      while (i < src.length) {
        const c = src[i];
        if (c === "\\") {
          if (i + 1 >= src.length) return null;
          unescaped += src[i + 1];
          i += 2;
          continue;
        }
        if (c === '"') {
          closed = true;
          i += 1;
          break;
        }
        unescaped += c;
        i += 1;
      }
      if (!closed || /[\u0000-\u001F\u007F]/.test(unescaped)) return null;
      tokens.push({ type: "quoted", value: unescaped });
      continue;
    }
    if (ch === ")" || ch === "[" || ch === "]" || ch === "\\") {
      return null;
    }
    if (SPECIAL_PUNCT.has(ch)) {
      tokens.push({ type: "punct", value: ch });
      i += 1;
      continue;
    }
    let atom = "";
    while (i < src.length) {
      const c = src[i];
      if (
        c === " " ||
        c === "\t" ||
        c === "(" ||
        c === ")" ||
        c === '"' ||
        c === "[" ||
        c === "]" ||
        c === "\\" ||
        SPECIAL_PUNCT.has(c)
      ) {
        break;
      }
      atom += c;
      i += 1;
    }
    if (/[\u0000-\u001F\u007F]/.test(atom)) return null;
    tokens.push({ type: "atom", value: atom });
  }
  return tokens;
}

function formatAddrSpecTokens(addrTokens) {
  let atIdx = -1;
  for (let i = 0; i < addrTokens.length; i += 1) {
    if (addrTokens[i].type === "punct" && addrTokens[i].value === "@") {
      if (atIdx !== -1) return "";
      atIdx = i;
    }
  }
  if (atIdx < 1 || atIdx >= addrTokens.length - 1) return "";

  const localTokens = addrTokens.slice(0, atIdx);
  const domainTokens = addrTokens.slice(atIdx + 1);
  if (localTokens.length % 2 === 0 || domainTokens.length < 3 || domainTokens.length % 2 === 0) {
    return "";
  }

  const domainLabels = [];
  for (let i = 0; i < domainTokens.length; i += 1) {
    const tok = domainTokens[i];
    if (i % 2 === 1) {
      if (tok.type !== "punct" || tok.value !== ".") return "";
    } else {
      if (tok.type !== "atom" || !tok.value) return "";
      domainLabels.push(tok.value);
    }
  }
  const rawDomain = domainLabels.join(".");
  if (!isValidDnsDomain(rawDomain.toLowerCase())) return "";

  const localParts = [];
  let hasQuotedLocal = false;
  for (let i = 0; i < localTokens.length; i += 1) {
    const tok = localTokens[i];
    if (i % 2 === 1) {
      if (tok.type !== "punct" || tok.value !== ".") return "";
    } else if (tok.type === "atom") {
      if (!ATEXT_RE.test(tok.value)) return "";
      localParts.push(tok.value);
    } else if (tok.type === "quoted") {
      if (!tok.value) return "";
      hasQuotedLocal = true;
      localParts.push(tok.value);
    } else {
      return "";
    }
  }

  const combinedLocal = localParts.join(".");
  if (!combinedLocal) return "";
  const formattedLocal =
    !hasQuotedLocal || DOT_ATOM_RE.test(combinedLocal)
      ? combinedLocal
      : `"${combinedLocal.replace(/([\\"])/g, "\\$1")}"`;
  const full = `${formattedLocal}@${rawDomain}`;
  return full.length <= 320 ? full : "";
}

function parseMailboxTokens(rawTokens) {
  let tokens = rawTokens;
  if (!tokens || tokens.length === 0) return "";

  // Strip optional RFC 5322 group prefix `display-name :` and trailing `;`
  const colonIdx = tokens.findIndex((t) => t.type === "punct" && t.value === ":");
  if (colonIdx > 0) {
    const validGroupPrefix = tokens
      .slice(0, colonIdx)
      .every((t) => t.type === "atom" || t.type === "quoted" || (t.type === "punct" && t.value === "."));
    if (!validGroupPrefix) return "";
    tokens = tokens.slice(colonIdx + 1);
  }
  if (tokens.length > 0 && tokens[tokens.length - 1].type === "punct" && tokens[tokens.length - 1].value === ";") {
    tokens = tokens.slice(0, -1);
  }
  if (tokens.length === 0) return "";

  let ltIdx = -1;
  let gtIdx = -1;
  for (let i = 0; i < tokens.length; i += 1) {
    const t = tokens[i];
    if (t.type === "punct" && t.value === "<") {
      if (ltIdx !== -1) return "";
      ltIdx = i;
    } else if (t.type === "punct" && t.value === ">") {
      if (gtIdx !== -1) return "";
      gtIdx = i;
    }
  }

  if (ltIdx !== -1 || gtIdx !== -1) {
    if (ltIdx === -1 || gtIdx !== tokens.length - 1 || ltIdx >= gtIdx - 1) return "";
    const validDisplay = tokens
      .slice(0, ltIdx)
      .every((t) => t.type === "atom" || t.type === "quoted" || (t.type === "punct" && t.value === "."));
    if (!validDisplay) return "";
    return formatAddrSpecTokens(tokens.slice(ltIdx + 1, gtIdx));
  }

  return formatAddrSpecTokens(tokens);
}

function extractEmailFromRecipientValue(raw, fieldName = "") {
  let text = String(raw ?? "").trim();
  if (!text || /[\r\n]/.test(text)) return "";
  const lowerField = String(fieldName ?? "").trim().toLowerCase();
  if (RFC822_RECIPIENT_HEADERS.has(lowerField)) {
    const semi = text.indexOf(";");
    if (semi >= 0) {
      if (text.slice(0, semi).trim().toLowerCase() !== "rfc822") return "";
      text = text.slice(semi + 1).trim();
    } else if (lowerField !== "x-apple-original-recipient" && lowerField !== "final-recipient") {
      return "";
    }
  } else if (!lowerField) {
    text = text.replace(/^\s*rfc822\s*;\s*/i, "");
  }

  const segments = splitRecipientHeaderList(text);
  if (!segments) return "";
  for (const segment of segments) {
    if (!segment.trim()) continue;
    const tokens = tokenizeMailboxSegment(segment);
    if (!tokens || tokens.length === 0) continue;
    const parsedAddr = parseMailboxTokens(tokens);
    if (parsedAddr) return parsedAddr;
  }
  return "";
}

function parseBareHmeRouteAddress(raw) {
  const s = String(raw ?? "").trim();
  if (!s || /[\s;,<>"]/.test(s)) return "";
  const lower = s.toLowerCase();
  return validHmeSenderAddress(lower) ? lower : "";
}

function extractPrivateAliasFromHmeValues(hmeValues) {
  if (!Array.isArray(hmeValues) || hmeValues.length !== 1) return "";
  const text = String(hmeValues[0] ?? "");
  if (!text || UTF8_ENCODER.encode(text).byteLength > 8192 || /[\r\n]/.test(text)) return "";
  const parts = text.split(";");
  if (parts.length === 0 || parts.length > 32) return "";
  const params = new Map();
  for (const rawPart of parts) {
    const part = rawPart.trim();
    if (!part) return "";
    const eq = part.indexOf("=");
    if (eq < 1) return "";
    const key = part.slice(0, eq).trim().toLowerCase();
    const val = part.slice(eq + 1).trim();
    if (!/^[a-z0-9-]+$/.test(key) || /[\r\n]/.test(val) || params.has(key)) return "";
    params.set(key, val);
  }
  const privateAddr = parseBareHmeRouteAddress(params.get("p"));
  const forwardAddr = parseBareHmeRouteAddress(params.get("f"));
  if (!privateAddr || !forwardAddr || privateAddr === forwardAddr) return "";
  if (params.has("r")) {
    const role = params.get("r").trim().toLowerCase();
    if (role !== "to" && role !== "cc") return "";
  }
  if (params.has("s") && !parseBareHmeRouteAddress(params.get("s"))) return "";
  return privateAddr;
}

export function extractFirstHeaderRecipient(parsed) {
  if (!Array.isArray(parsed)) return "";
  const namedHeaders = new Map();
  let hasNamedEntries = false;

  for (const entry of parsed) {
    if (!entry) continue;
    if (typeof entry === "object" && typeof entry.name === "string" && entry.name.trim()) {
      hasNamedEntries = true;
      const key = entry.name.trim().toLowerCase();
      const bucket = namedHeaders.get(key) ?? [];
      if (Array.isArray(entry.values)) {
        bucket.push(...entry.values);
      } else if (entry.value != null) {
        bucket.push(entry.value);
      }
      namedHeaders.set(key, bucket);
    }
  }

  if (hasNamedEntries) {
    for (const field of ENVELOPE_RECIPIENT_HEADER_PRIORITY) {
      const values = namedHeaders.get(field);
      if (!values) continue;
      for (const val of values) {
        const email = extractEmailFromRecipientValue(val, field);
        if (email) return email;
      }
    }
    const hmeValues = namedHeaders.get("x-icloud-hme");
    if (hmeValues) {
      const aliasEmail = extractPrivateAliasFromHmeValues(hmeValues);
      if (aliasEmail) return aliasEmail;
    }
    for (const field of DISPLAY_RECIPIENT_HEADER_PRIORITY) {
      const values = namedHeaders.get(field);
      if (!values) continue;
      for (const val of values) {
        const email = extractEmailFromRecipientValue(val, field);
        if (email) return email;
      }
    }
  }

  for (const entry of parsed) {
    if (!entry) continue;
    if (typeof entry === "string") {
      const email = extractEmailFromRecipientValue(entry);
      if (email) return email;
      continue;
    }
    if (typeof entry.name === "string" && entry.name.trim()) continue;
    if (Array.isArray(entry?.values)) {
      for (const val of entry.values) {
        const email = extractEmailFromRecipientValue(val);
        if (email) return email;
      }
    }
    const direct = extractEmailFromRecipientValue(entry?.email ?? entry?.address ?? entry?.value ?? "");
    if (direct) return direct;
  }
  return "";
}
