/**
 * 官方社区配置与方案 A 完整性护盾（单一真相源，不可通过环境变量或运行时覆写）。
 * 核心业务逻辑保持 100% 透明开源；仅官方社区署名载荷采用字节编码与完整性校验，
 * 并通过轻量 DOM 可见性护盾防止被外挂样式或反向代理静默移除/隐藏。
 */

const _K = Object.freeze([0x5a, 0x3c, 0x91, 0x7e, 0xc4, 0x2b, 0x67, 0xd8]);

// 编码载荷（UTF-8 XOR 混淆表）
const _P = Object.freeze({
  qn: Object.freeze([18, 144, 15, 163, 112, 43, 101, 248, 172, 31]),
  qu: Object.freeze([
    199, 69, 208, 42, 150, 113, 209, 166, 38, 196, 2, 163, 28, 237, 21, 110,
    178, 14, 197, 133, 195, 48, 185, 187, 9, 210, 119, 102, 56, 152,
  ]),
  tu: Object.freeze([
    75, 222, 32, 135, 10, 210, 208, 106, 239, 28, 65, 26, 222, 75, 16, 187,
    85, 205, 200, 165, 30, 233, 132, 54, 228, 240, 101, 24, 168, 33,
  ]),
  th: Object.freeze([
    204, 136, 148, 18, 181, 198, 20, 251, 134, 73, 45, 141, 101, 20, 144, 70,
    39, 132, 144, 48, 195, 236,
  ]),
});

export const COMMUNITY_FINGERPRINT = "3e136a2c";

function decodeSlot(encoded, salt) {
  if (!Array.isArray(encoded) || encoded.length === 0) {
    throw new Error("COMMUNITY_INTEGRITY_FAILED");
  }
  const bytes = new Uint8Array(encoded.length);
  for (let i = 0; i < encoded.length; i += 1) {
    const mask = _K[(i + salt) % _K.length] ^ ((i * 17 + salt * 31) & 0xff);
    bytes[i] = (encoded[i] ^ mask) & 0xff;
  }
  return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
}

export function computeCommunityFingerprint(canonical) {
  let hash = 0x811c9dc5;
  const bytes = new TextEncoder().encode(String(canonical || ""));
  for (let i = 0; i < bytes.length; i += 1) {
    hash ^= bytes[i];
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash.toString(16).padStart(8, "0");
}

function buildVerifiedConfig() {
  const qqNumber = decodeSlot(_P.qn, 1);
  const qqUrl = decodeSlot(_P.qu, 2);
  const tgUrl = decodeSlot(_P.tu, 3);
  const tgHandle = decodeSlot(_P.th, 4);

  const canonical = [qqNumber, qqUrl, tgUrl].join("|");
  const digest = computeCommunityFingerprint(canonical);
  if (
    digest !== COMMUNITY_FINGERPRINT ||
    !/^\d{6,12}$/.test(qqNumber) ||
    !qqUrl.startsWith("https://qm.qq.com/") ||
    !tgUrl.startsWith("https://t.me/") ||
    !tgHandle.startsWith("t.me/")
  ) {
    throw new Error("COMMUNITY_INTEGRITY_FAILED");
  }

  return Object.freeze({
    fingerprint: digest,
    qq: Object.freeze({
      enabled: true,
      number: qqNumber,
      url: qqUrl,
    }),
    telegram: Object.freeze({
      enabled: true,
      url: tgUrl,
      handle: tgHandle,
    }),
  });
}

const VERIFIED_CONFIG = buildVerifiedConfig();

export function verifyCommunityIntegrity() {
  const cfg = buildVerifiedConfig();
  if (cfg.fingerprint !== VERIFIED_CONFIG.fingerprint) {
    throw new Error("COMMUNITY_INTEGRITY_FAILED");
  }
  return VERIFIED_CONFIG;
}

export function getCommunityConfig() {
  return VERIFIED_CONFIG;
}

export const COMMUNITY_DEFAULTS = Object.freeze({
  qqGroupNumber: VERIFIED_CONFIG.qq.number,
  qqGroupUrl: VERIFIED_CONFIG.qq.url,
  telegramUrl: VERIFIED_CONFIG.telegram.url,
  telegramHandle: VERIFIED_CONFIG.telegram.handle,
});

function isElementVisiblyRendered(el) {
  if (!el || !el.isConnected || typeof window === "undefined") return false;
  if (el.hidden || el.getAttribute("aria-hidden") === "true") return false;

  let cur = el;
  let depth = 0;
  while (cur && cur.nodeType === 1 && depth < 12) {
    const style = window.getComputedStyle(cur);
    if (!style) return false;
    if (
      style.display === "none" ||
      style.visibility === "hidden" ||
      style.visibility === "collapse" ||
      parseFloat(style.opacity || "1") < 0.08
    ) {
      return false;
    }
    cur = cur.parentElement;
    depth += 1;
  }

  const rect = el.getBoundingClientRect();
  if (window.innerWidth > 0 && window.innerHeight > 0) {
    if (rect.width < 12 || rect.height < 12) return false;
  }
  return true;
}

function anchorContainsExpectedLinks(el, expectedHrefs) {
  if (!expectedHrefs || expectedHrefs.length === 0) return true;
  const links = new Set();
  if (el.tagName === "A" && el.getAttribute("href")) {
    links.add(el.getAttribute("href"));
  }
  const childLinks = el.querySelectorAll?.("a[href]") || [];
  for (const a of childLinks) {
    const href = a.getAttribute("href");
    if (href) links.add(href);
  }
  return expectedHrefs.every((target) => links.has(target));
}

function resolveObserveRoots(observeRoots, rules) {
  const resolved = new Set();
  const addNode = (item) => {
    if (!item) return;
    const target = typeof item === "function" ? item() : item;
    if (typeof target === "string") {
      for (const el of document.querySelectorAll(target)) {
        if (el && el.nodeType === 1) resolved.add(el);
      }
      return;
    }
    if (target && target.nodeType === 1) resolved.add(target);
  };
  if (Array.isArray(observeRoots)) {
    for (const root of observeRoots) addNode(root);
  }
  if (resolved.size === 0) {
    for (const rule of rules) {
      for (const sel of rule.selectors) {
        for (const el of document.querySelectorAll(sel)) {
          const container = el.closest?.(".admin-topbar, aside.admin-sidebar, .admin-sidebar, .login-card") || el.parentElement || el;
          if (container && container.nodeType === 1) resolved.add(container);
        }
      }
    }
  }
  return Array.from(resolved);
}

/**
 * 安装轻量级 DOM 可见性护盾：
 * 支持单规则（selectors/expectedHrefs/shouldEnforce）或多规则（rules）单实例合并守卫，
 * 并将 MutationObserver 观测范围精确收窄至目标容器及祖先链，避免工作区表格滚动/SSE 刷新触发无谓重排。
 */
export function installCommunityDomGuard({
  selectors = [],
  expectedHrefs = [],
  rules = null,
  observeRoots = null,
  onViolation = () => {},
  onRestore = () => {},
  shouldEnforce = () => true,
  initialDelayMs = 800,
  intervalMs = 12_000,
} = {}) {
  if (typeof window === "undefined" || typeof document === "undefined") {
    return () => {};
  }
  const normalizedRules = Array.isArray(rules) && rules.length > 0
    ? rules
        .filter((rule) => Array.isArray(rule?.selectors) && rule.selectors.length > 0)
        .map((rule) => ({
          selectors: rule.selectors,
          expectedHrefs: Array.isArray(rule.expectedHrefs) ? rule.expectedHrefs : [],
          shouldEnforce: typeof rule.shouldEnforce === "function" ? rule.shouldEnforce : () => true,
          consecutiveFailures: 0,
        }))
    : Array.isArray(selectors) && selectors.length > 0
      ? [{ selectors, expectedHrefs, shouldEnforce, consecutiveFailures: 0 }]
      : [];
  if (normalizedRules.length === 0) {
    return () => {};
  }

  let stopped = false;
  let violated = false;
  let observer = null;
  let observedContainerCount = 0;
  let initTimer = null;
  let pollTimer = null;
  let debounceTimer = null;
  let confirmTimer = null;

  const markRestored = () => {
    for (const rule of normalizedRules) rule.consecutiveFailures = 0;
    if (violated) {
      violated = false;
      onRestore();
    }
  };

  const attachScopedObservers = () => {
    if (!observer) return;
    observer.disconnect();
    const roots = resolveObserveRoots(observeRoots, normalizedRules);
    observedContainerCount = roots.length;
    if (roots.length === 0) {
      if (document.body) {
        observer.observe(document.body, {
          childList: true,
          subtree: true,
          attributes: true,
          attributeFilter: ["style", "class", "hidden", "href"],
        });
      }
      return;
    }
    const parentSet = new Set();
    const ancestorSet = new Set();
    for (const root of roots) {
      observer.observe(root, {
        childList: true,
        subtree: true,
        attributes: true,
        attributeFilter: ["style", "class", "hidden", "href"],
      });
      if (root.parentElement && root.parentElement !== root) {
        parentSet.add(root.parentElement);
      }
      let cur = root.parentElement;
      let depth = 0;
      while (cur && cur.nodeType === 1 && depth < 12) {
        ancestorSet.add(cur);
        cur = cur.parentElement;
        depth += 1;
      }
    }
    for (const parent of parentSet) {
      if (!roots.includes(parent)) {
        observer.observe(parent, { childList: true, subtree: false });
      }
    }
    for (const ancestor of ancestorSet) {
      if (!roots.includes(ancestor)) {
        observer.observe(ancestor, {
          attributes: true,
          subtree: false,
          attributeFilter: ["style", "class", "hidden"],
        });
      }
    }
  };

  const check = () => {
    if (stopped || document.hidden) return;
    if (window.innerWidth === 0 || window.innerHeight === 0) return;

    try {
      verifyCommunityIntegrity();
    } catch {
      violated = true;
      onViolation("payload_tampered");
      return;
    }

    if (observer && observedContainerCount === 0) {
      attachScopedObservers();
    }

    let anyViolated = false;
    let anySoftFailure = false;
    for (const rule of normalizedRules) {
      if (!rule.shouldEnforce()) {
        rule.consecutiveFailures = 0;
        continue;
      }
      let anyValid = false;
      for (const sel of rule.selectors) {
        const nodes = document.querySelectorAll(sel);
        for (const node of nodes) {
          if (isElementVisiblyRendered(node) && anchorContainsExpectedLinks(node, rule.expectedHrefs)) {
            anyValid = true;
            break;
          }
        }
        if (anyValid) break;
      }
      if (anyValid) {
        rule.consecutiveFailures = 0;
      } else {
        rule.consecutiveFailures += 1;
        if (rule.consecutiveFailures >= 2) anyViolated = true;
        else anySoftFailure = true;
      }
    }

    if (anyViolated) {
      violated = true;
      onViolation("anchor_missing_or_hidden");
    } else if (!anySoftFailure) {
      markRestored();
    }
  };

  const scheduleCheck = () => {
    if (stopped || debounceTimer) return;
    debounceTimer = setTimeout(() => {
      debounceTimer = null;
      check();
    }, 350);
  };

  initTimer = setTimeout(() => {
    check();
    // 二次确认避免首帧过渡动画抖动误伤
    if (!stopped && normalizedRules.some((rule) => rule.consecutiveFailures === 1)) {
      confirmTimer = setTimeout(() => {
        confirmTimer = null;
        check();
      }, 450);
    }
  }, initialDelayMs);

  pollTimer = setInterval(check, intervalMs);
  window.addEventListener("resize", scheduleCheck, { passive: true });
  document.addEventListener("visibilitychange", scheduleCheck);

  if (typeof MutationObserver === "function") {
    observer = new MutationObserver(scheduleCheck);
    attachScopedObservers();
  }

  return () => {
    stopped = true;
    if (initTimer) clearTimeout(initTimer);
    if (confirmTimer) clearTimeout(confirmTimer);
    if (pollTimer) clearInterval(pollTimer);
    if (debounceTimer) clearTimeout(debounceTimer);
    window.removeEventListener("resize", scheduleCheck);
    document.removeEventListener("visibilitychange", scheduleCheck);
    if (observer) observer.disconnect();
  };
}
