/**
 * Rich HTML Email Readability & Safe Paper Surface Utilities (Wave 9 F1)
 *
 * Third-party commercial HTML emails almost universally hard-code dark gray inline
 * typography (`#1f2937`, `#222`, `#333`, `#444`, `#555`) over transparent containers.
 * Rendering them over a dark `#1d232e` iframe background collapses contrast to ~1.1-1.6:1.
 *
 * Strategy:
 * 1. Light theme (`lightPaper`): crisp `#ffffff` paper with `#0f172a` ink & `#1d4ed8` links.
 * 2. Dark theme default (`darkPaper`): warm eye-care `#f8fafc` paper (`color-scheme: light`)
 *    paired with `#0f172a` ink & `#1d4ed8` links (>= 12.1:1 for `#333`, >= 7.1:1 for `#555`/links).
 * 3. Dark theme optional toggle (`darkInvert`): calibrated `invert(0.94) hue-rotate(180deg)`
 *    on the `#f8fafc` paper surface with media counter-inversion so inline `#333`/`#555`
 *    still maintain >= 7.5:1 to >= 10.4:1 contrast while preserving image colors.
 */

import { tt } from "../i18n/index.js";
import { decodeAppleHmeSender, resolveDisplaySenderEmail } from "./inbox.js";

export const MAIL_HTML_SURFACE_MODES = Object.freeze({
  PAPER: "paper",
  INVERT: "invert",
});

export const MAIL_HTML_INVERT_AMOUNT = 0.94;

export const MAIL_HTML_SURFACE_PALETTES = Object.freeze({
  lightPaper: Object.freeze({
    id: "light-paper",
    mode: MAIL_HTML_SURFACE_MODES.PAPER,
    scheme: "light",
    canvasBg: "#ffffff",
    bg: "#ffffff",
    text: "#0f172a",
    muted: "#334155",
    border: "#cbd5e1",
    link: "#1d4ed8",
    codeBg: "#f1f5f9",
    inverted: false,
  }),
  darkPaper: Object.freeze({
    id: "dark-paper",
    mode: MAIL_HTML_SURFACE_MODES.PAPER,
    scheme: "light",
    canvasBg: "#f8fafc",
    bg: "#f8fafc",
    text: "#0f172a",
    muted: "#334155",
    border: "#cbd5e1",
    link: "#1d4ed8",
    codeBg: "#eef2f7",
    inverted: false,
  }),
  darkInvert: Object.freeze({
    id: "dark-invert",
    mode: MAIL_HTML_SURFACE_MODES.INVERT,
    scheme: "dark",
    canvasBg: "#121417",
    bg: "#f8fafc",
    text: "#0f172a",
    muted: "#334155",
    border: "#cbd5e1",
    link: "#1d4ed8",
    codeBg: "#eef2f7",
    inverted: true,
    invertAmount: MAIL_HTML_INVERT_AMOUNT,
  }),
});

export function normalizeMailSurfaceMode(mode) {
  return String(mode || "").trim().toLowerCase() === MAIL_HTML_SURFACE_MODES.INVERT
    ? MAIL_HTML_SURFACE_MODES.INVERT
    : MAIL_HTML_SURFACE_MODES.PAPER;
}

export function resolveMailHtmlSurfacePalette({ dark = false, surfaceMode = MAIL_HTML_SURFACE_MODES.PAPER } = {}) {
  if (!dark) return MAIL_HTML_SURFACE_PALETTES.lightPaper;
  return normalizeMailSurfaceMode(surfaceMode) === MAIL_HTML_SURFACE_MODES.INVERT
    ? MAIL_HTML_SURFACE_PALETTES.darkInvert
    : MAIL_HTML_SURFACE_PALETTES.darkPaper;
}

/**
 * Neutralize embedded `@media (prefers-color-scheme: dark)` blocks inside `<style>` tags
 * when rendering on a light paper surface so OS-level dark preference never flips text white
 * against our `#f8fafc` / `#ffffff` reading paper.
 */
export function neutralizeDarkMediaInStyleBlocks(htmlDocument) {
  const raw = String(htmlDocument ?? "");
  if (!raw) return "";
  return raw.replace(/<style\b[^>]*>[\s\S]*?<\/style\s*>/gi, (styleBlock) =>
    styleBlock.replace(/prefers-color-scheme\s*:\s*dark/gi, "prefers-color-scheme: only-paper-disabled"),
  );
}

export function buildMailPaperOverrideCss(palette) {
  const baseRules = `
  /* wave9-readable-mail-surface (${palette.id}) */
  :root { color-scheme: ${palette.scheme}; }
  html {
    background: ${palette.canvasBg} !important;
    color-scheme: ${palette.scheme};
  }
  body {
    background-color: ${palette.bg} !important;
    color: ${palette.text};
    color-scheme: light;
  }
  a, a:visited { color: ${palette.link}; }
  blockquote {
    color: ${palette.muted};
    border-left-color: ${palette.border};
  }
  pre, code {
    background-color: ${palette.codeBg};
    color: ${palette.text};
  }
  pre { border-color: ${palette.border}; }
  hr { border-top-color: ${palette.border}; }`;

  if (!palette.inverted) {
    return baseRules;
  }

  const amt = palette.invertAmount ?? MAIL_HTML_INVERT_AMOUNT;
  return `${baseRules}
  body {
    min-height: 100vh;
    filter: invert(${amt}) hue-rotate(180deg);
  }
  img, video, picture, svg, canvas {
    filter: invert(1) hue-rotate(180deg);
  }`;
}

/**
 * Enhance a sandboxed email `srcdoc` (produced by `buildSandboxedEmailSrcdoc`) while strictly
 * preserving the leading `<meta http-equiv="Content-Security-Policy" ...>` element in `<head>`.
 */
export function enhanceRichMailSrcdoc(baseSrcdoc, { dark = false, surfaceMode = MAIL_HTML_SURFACE_MODES.PAPER } = {}) {
  const docStr = String(baseSrcdoc ?? "");
  if (!docStr) return "";

  const palette = resolveMailHtmlSurfacePalette({ dark, surfaceMode });
  const normalizedDoc = neutralizeDarkMediaInStyleBlocks(docStr).replace(
    /<meta\s+name="color-scheme"\s+content="[^"]*">/i,
    `<meta name="color-scheme" content="${palette.scheme}">`,
  );

  const overrideCss = buildMailPaperOverrideCss(palette);
  const headEndIdx = normalizedDoc.indexOf("</head>");
  if (headEndIdx === -1) return normalizedDoc;

  const headPart = normalizedDoc.slice(0, headEndIdx);
  const restPart = normalizedDoc.slice(headEndIdx);
  const firstStyleCloseIdx = headPart.indexOf("</style>");
  if (firstStyleCloseIdx !== -1) {
    return (
      headPart.slice(0, firstStyleCloseIdx) +
      overrideCss +
      "\n" +
      headPart.slice(firstStyleCloseIdx) +
      restPart
    );
  }
  return `${headPart}<style>${overrideCss}\n</style>${restPart}`;
}

export function resolveMessageStableKey(msg) {
  if (!msg) return "";
  return String(msg.id ?? msg.mailbox_uid ?? msg.message_id ?? "");
}

export function cleanMailSenderName(rawName) {
  let text = String(rawName ?? "").trim();
  if (!text) return "";
  text = text
    .replace(/\\(["'\\_])/g, "$1")
    .replace(/^["']+|["']+$/g, "")
    .trim();
  if (text.includes("@") && text.toLowerCase().includes("_at_")) {
    return decodeAppleHmeSender(text);
  }
  if (!text.includes("@") && text.includes("_")) {
    text = text.replace(/_+/g, " ").replace(/\s{2,}/g, " ").trim();
  }
  return text;
}

export function formatSenderSummary(msg) {
  const first = Array.isArray(msg?.from) ? msg.from[0] : null;
  if (!first) return { primary: tt("未知发件人", "Unknown sender"), secondary: "" };
  const rawEmail = String(first.email || "").trim();
  const displayHint = String(first.display_email || first.displayEmail || "").trim();
  const email = resolveDisplaySenderEmail(rawEmail, displayHint);
  const rawName = cleanMailSenderName(first.name);
  const name =
    rawName && rawName.toLowerCase() === rawEmail.toLowerCase()
      ? ""
      : rawName;
  if (name && email && name.toLowerCase() !== email.toLowerCase()) {
    return { primary: name, secondary: email };
  }
  return { primary: email || name || tt("未知发件人", "Unknown sender"), secondary: "" };
}

export function buildRecipientEntries(list, parsePlusTagFn) {
  if (!Array.isArray(list)) return [];
  return list
    .map((item) => {
      const rawEmail = String(item?.email || "").trim();
      const email = rawEmail;
      const rawName = String(item?.name || "").trim();
      const name =
        rawName && rawName.toLowerCase() === rawEmail.toLowerCase()
          ? ""
          : rawName;
      const parsed = typeof parsePlusTagFn === "function" ? parsePlusTagFn(email) : { tag: "" };
      const atIdx = email.lastIndexOf("@");
      const plusIdx = atIdx > 0 ? email.slice(0, atIdx).indexOf("+") : -1;
      return {
        raw: email || name,
        name: name && name.toLowerCase() !== email.toLowerCase() ? name : "",
        email,
        tag: parsed.tag,
        localBase: plusIdx > 0 ? email.slice(0, plusIdx) : "",
        domain: atIdx > 0 ? email.slice(atIdx + 1) : "",
      };
    })
    .filter((entry) => entry.raw);
}
