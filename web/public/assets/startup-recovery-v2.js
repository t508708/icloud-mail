// A same-origin recovery UI remains usable when the application module fails.
(function () {
  var LOCALE_STORAGE_KEY = "icloud_ui_locale";
  var MESSAGES = {
    "zh-CN": {
      lang: "zh-CN",
      title: "iCloud 隐私邮箱",
      loading: "正在加载控制面板…",
      reload: "重新加载",
      bannerText: "页面资源加载失败，请重新加载后继续。",
      dismiss: "关闭",
      slowError: "页面资源加载较慢或连接中断，请重新加载。",
    },
    "en-US": {
      lang: "en-US",
      title: "iCloud Hide My Email",
      loading: "Loading control panel…",
      reload: "Reload",
      bannerText: "Failed to load page assets. Please reload to continue.",
      dismiss: "Dismiss",
      slowError: "Page assets are loading slowly or the connection was interrupted. Please reload.",
    },
  };
  var timer;
  var autoHideTimer;
  var observer;
  var cleaned = false;
  var failed = false;
  var UrlCtor = (typeof URL === "function" && URL) || (typeof window !== "undefined" && window.URL);

  function normalizeLocale(raw) {
    var v = String(raw || "").trim().toLowerCase();
    if (!v) return "";
    if (v === "en" || v.indexOf("en-") === 0) return "en-US";
    if (v === "zh" || v.indexOf("zh-") === 0) return "zh-CN";
    return "";
  }

  function detectLocale() {
    if (typeof window !== "undefined") {
      try {
        var search = (window.location && window.location.search) || "";
        var fromQuery = "";
        if (typeof URLSearchParams === "function") {
          fromQuery = normalizeLocale(new URLSearchParams(search).get("lang"));
        } else {
          var match = String(search).match(/(?:^|[?&])lang=([^&]+)/i);
          if (match) fromQuery = normalizeLocale(decodeURIComponent(match[1]));
        }
        if (fromQuery) return fromQuery;
      } catch (_) {}
      try {
        if (window.localStorage && window.localStorage.getItem) {
          var fromStorage = normalizeLocale(window.localStorage.getItem(LOCALE_STORAGE_KEY));
          if (fromStorage) return fromStorage;
        }
      } catch (_) {}
      try {
        var nav = window.navigator || {};
        var fromNav = normalizeLocale(nav.language || (nav.languages && nav.languages[0]));
        if (fromNav) return fromNav;
      } catch (_) {}
    }
    return "zh-CN";
  }

  function getMessages(overrideLocale) {
    var active = normalizeLocale(overrideLocale) || detectLocale();
    return MESSAGES[active] || MESSAGES["zh-CN"];
  }

  function updateBannerText(banner, text) {
    if (!banner) return;
    var textEl = document.getElementById("resource-recovery-text");
    if (textEl) {
      textEl.textContent = text;
      return;
    }
    var first = banner.firstChild;
    if (first && first.nodeType === 3) {
      first.nodeValue = text;
    }
  }

  function applyLocale(overrideLocale) {
    var msg = getMessages(overrideLocale);
    var root = document.documentElement;
    if (root && root.setAttribute) {
      root.setAttribute("lang", msg.lang);
      root.setAttribute("data-locale", msg.lang);
    }
    if (document.title !== undefined) {
      var hasAppMounted = !pending() && document.getElementById("app") && document.getElementById("app").childNodes.length > 0;
      if (!hasAppMounted) document.title = msg.title;
    }
    var startupMsg = pending();
    if (startupMsg) {
      startupMsg.textContent = failed ? msg.slowError : msg.loading;
    }
    var reloadBtn = document.getElementById("startup-reload");
    if (reloadBtn) reloadBtn.textContent = msg.reload;
    var banner = document.getElementById("resource-recovery");
    if (banner) updateBannerText(banner, msg.bannerText);
    var resourceReload = document.getElementById("resource-reload");
    if (resourceReload) resourceReload.textContent = msg.reload;
    var dismiss = document.getElementById("resource-dismiss");
    if (dismiss) dismiss.textContent = msg.dismiss;
  }

  function pending() {
    return document.getElementById("startup-message");
  }

  function hideBanner() {
    clearTimeout(autoHideTimer);
    var banner = document.getElementById("resource-recovery");
    if (banner) banner.hidden = true;
  }

  function ensureDismissButton(banner) {
    if (!banner) return;
    var msg = getMessages();
    var dismiss = document.getElementById("resource-dismiss");
    if (!dismiss && document.createElement && banner.appendChild) {
      dismiss = document.createElement("button");
      dismiss.id = "resource-dismiss";
      dismiss.type = "button";
      dismiss.textContent = msg.dismiss;
      banner.appendChild(dismiss);
    } else if (dismiss) {
      dismiss.textContent = msg.dismiss;
    }
    if (dismiss && !dismiss.__boundDismiss && dismiss.addEventListener) {
      dismiss.__boundDismiss = true;
      dismiss.addEventListener("click", hideBanner);
    }
  }

  function showBanner() {
    var banner = document.getElementById("resource-recovery");
    if (!banner) return;
    var msg = getMessages();
    updateBannerText(banner, msg.bannerText);
    var resourceReload = document.getElementById("resource-reload");
    if (resourceReload) resourceReload.textContent = msg.reload;
    ensureDismissButton(banner);
    banner.hidden = false;
    clearTimeout(autoHideTimer);
    autoHideTimer = setTimeout(hideBanner, 12000);
  }

  function showFailure() {
    failed = true;
    var message = pending();
    if (!message) {
      showBanner();
      return;
    }
    var msg = getMessages();
    message.textContent = msg.slowError;
    var reloadBtn = document.getElementById("startup-reload");
    if (reloadBtn) {
      reloadBtn.textContent = msg.reload;
      reloadBtn.hidden = false;
    }
  }

  function parseOriginAndPath(rawUrl, baseHref) {
    if (UrlCtor) {
      var parsed = new UrlCtor(rawUrl, baseHref);
      return { origin: parsed.origin, pathname: parsed.pathname };
    }
    var baseMatch = String(baseHref).match(/^(https?:\/\/[^/?#]+)(\/[^?#]*)?/i);
    var baseOrigin = baseMatch ? baseMatch[1].toLowerCase() : "http://localhost";
    if (/^[a-z][a-z0-9+.-]*:/i.test(rawUrl) || rawUrl.indexOf("//") === 0) {
      var full = rawUrl.indexOf("//") === 0 ? (baseOrigin.split("//")[0] + rawUrl) : rawUrl;
      var absMatch = full.match(/^(https?:\/\/[^/?#]+)(\/[^?#]*)?/i);
      if (!absMatch) return null;
      return { origin: absMatch[1].toLowerCase(), pathname: absMatch[2] || "/" };
    }
    var relPath = rawUrl.split(/[?#]/)[0];
    if (relPath.charAt(0) !== "/") relPath = "/" + relPath.replace(/^\.\//, "");
    return { origin: baseOrigin, pathname: relPath };
  }

  function isSameOriginCriticalAsset(target) {
    if (!target) return false;
    var tag = String(target.tagName || "").toUpperCase();
    if (tag !== "SCRIPT" && tag !== "LINK") return false;
    if (tag === "LINK" && /icon|manifest/i.test(String(target.rel || ""))) return false;
    var rawUrl = target.src || target.href
      || (target.getAttribute && (target.getAttribute("src") || target.getAttribute("href")))
      || "";
    if (!rawUrl || typeof rawUrl !== "string") return false;
    try {
      var loc = window.location || {};
      var baseHref = loc.href || (loc.origin ? loc.origin + "/" : "http://localhost/");
      var baseInfo = parseOriginAndPath(baseHref, "http://localhost/");
      var currentOrigin = loc.origin || (baseInfo && baseInfo.origin) || "";
      var parsed = parseOriginAndPath(rawUrl, baseHref);
      if (!parsed || !currentOrigin || currentOrigin === "null" || parsed.origin !== currentOrigin) return false;
      return /(?:^|\/)(?:assets|src)\/[^?#]+\.(?:m?js|css)$/i.test(parsed.pathname);
    } catch (_) {
      return false;
    }
  }

  function resourceError(event) {
    if (cleaned || !event || !isSameOriginCriticalAsset(event.target)) return;
    showFailure();
  }

  function onPreloadError() {
    if (!cleaned) showFailure();
  }

  function onLocaleChange(event) {
    applyLocale(event && event.detail && event.detail.locale);
  }

  function cleanup() {
    cleaned = true;
    clearTimeout(timer);
    if (observer) observer.disconnect();
    if (window.removeEventListener) {
      window.removeEventListener("error", resourceError, true);
      window.removeEventListener("vite:preloadError", onPreloadError);
      window.removeEventListener("icloud:startup-error", showFailure);
      window.removeEventListener("icloud:locale-change", onLocaleChange);
    }
    hideBanner();
  }

  window.addEventListener("error", resourceError, true);
  window.addEventListener("vite:preloadError", onPreloadError);
  window.addEventListener("icloud:startup-error", showFailure);
  window.addEventListener("icloud:locale-change", onLocaleChange);

  function start() {
    applyLocale();
    var reload = document.getElementById("startup-reload");
    var resourceReload = document.getElementById("resource-reload");
    var banner = document.getElementById("resource-recovery");
    function refresh() { window.location.reload(); }
    if (reload) reload.addEventListener("click", refresh);
    if (resourceReload) resourceReload.addEventListener("click", refresh);
    ensureDismissButton(banner);
    if (pending()) {
      timer = setTimeout(showFailure, 15000);
      observer = new MutationObserver(function () {
        if (!pending()) cleanup();
      });
      var appEl = document.getElementById("app");
      if (appEl) observer.observe(appEl, { childList: true, subtree: true });
    } else {
      cleanup();
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start, { once: true });
  } else {
    start();
  }
})();
