package statuspage

const cspPolicy = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"

// ContentSecurityPolicy returns the strict HTTP Content-Security-Policy header for /status.
func ContentSecurityPolicy() string { return cspPolicy }

// PageHTML returns the standalone Liquid Glass public status page HTML without inline scripts.
func PageHTML() []byte { return append([]byte(nil), pageHTML...) }

// ScriptJS returns the zero-dependency frontend script for /status/status.js.
func ScriptJS() []byte { return append([]byte(nil), scriptJS...) }

const pageHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <link rel="icon" href="/favicon.ico" sizes="any">
  <link rel="icon" type="image/svg+xml" href="/favicon.svg">
  <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>iCloud Mail · 公开服务状态</title>
  <link rel="alternate" type="application/atom+xml" title="iCloud Mail 发布与变更日志" href="/status/changelog.xml">
  <style>
    :root { color-scheme: light dark; --bg: #edf2f9; --glow: radial-gradient(900px 420px at 15% -8%, rgba(59,130,246,.16), transparent 65%), radial-gradient(760px 380px at 88% 0%, rgba(16,185,129,.12), transparent 60%); --glass-nav: rgba(255,255,255,.17); --glass: rgba(255,255,255,.25); --glass-panel: rgba(255,255,255,.35); --rim: rgba(255,255,255,.91); --fg: #090f1d; --muted: #314158; --accent: #1d4ed8; --shadow: 0 12px 32px rgba(28,48,82,.09), inset 0 1px 0 rgba(255,255,255,.94), inset 0 -1px 0 rgba(36,68,118,.08); --ok: #047857; --ok-bg: rgba(16,185,129,.16); --warn: #b45309; --warn-bg: rgba(245,158,11,.18); --bad: #b91c1c; --bad-bg: rgba(239,68,68,.16); }
    @media (prefers-color-scheme: dark) { :root { --bg: #0b0f17; --glow: radial-gradient(920px 440px at 14% -10%, rgba(56,189,248,.15), transparent 65%), radial-gradient(780px 380px at 86% -4%, rgba(59,130,246,.14), transparent 60%); --glass-nav: rgba(18,26,40,.17); --glass: rgba(18,26,40,.25); --glass-panel: rgba(18,26,40,.35); --rim: rgba(255,255,255,.24); --fg: #f8fafc; --muted: #cbd5e1; --accent: #60a5fa; --shadow: 0 14px 36px rgba(2,6,15,.46), inset 0 1px 0 rgba(255,255,255,.26), inset 0 -1px 0 rgba(120,170,255,.1); } }
    * { box-sizing: border-box; margin: 0; padding: 0; }
    body { min-height: 100vh; font: 15px/1.55 -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif; color: var(--fg); background: var(--bg) var(--glow); padding: 28px 16px 48px; }
    .wrap { max-width: 960px; margin: 0 auto; display: grid; gap: 20px; }
    .glass { background: var(--glass); backdrop-filter: blur(6px) saturate(165%) brightness(104%); -webkit-backdrop-filter: blur(6px) saturate(165%) brightness(104%); border: 1px solid var(--rim); border-radius: 22px; box-shadow: var(--shadow); }
    .topbar, .banner-row, .card-head, .actions { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px; }
    .topbar { padding: 14px 20px; border-radius: 999px; background: var(--glass-nav); backdrop-filter: blur(2px) saturate(170%); -webkit-backdrop-filter: blur(2px) saturate(170%); } .brand { font-weight: 650; letter-spacing: -.01em; }
    .btn { appearance: none; border: 1px solid var(--rim); background: rgba(148,163,184,.12); color: var(--fg); font: inherit; font-size: 13px; font-weight: 550; padding: 7px 14px; border-radius: 999px; cursor: pointer; text-decoration: none; transition: transform .18s cubic-bezier(.22,1,.36,1), background .18s ease; }
    .btn:hover { background: rgba(148,163,184,.22); transform: translateY(-1px); } .btn:disabled { opacity: .55; cursor: default; transform: none; }
    .banner { padding: 24px; display: grid; gap: 12px; background: var(--glass-panel); backdrop-filter: blur(14px) saturate(165%); -webkit-backdrop-filter: blur(14px) saturate(165%); } .banner h1 { font-size: 21px; font-weight: 650; letter-spacing: -.015em; }
    .meta { font-size: 13px; color: var(--muted); display: flex; flex-wrap: wrap; gap: 8px 18px; } .num { font-variant-numeric: tabular-nums lining-nums; }
    .sec-title { font-size: 13px; font-weight: 600; text-transform: uppercase; letter-spacing: .04em; color: var(--muted); margin: 4px 4px 10px; }
    .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr)); gap: 14px; } .card { padding: 18px; border-radius: 18px; display: grid; gap: 8px; }
    .comp-label { font-weight: 600; font-size: 15px; } .comp-key, .sla-label { font-size: 12.5px; color: var(--muted); } .metric { font-size: 26px; font-weight: 700; letter-spacing: -.02em; }
    .badge { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; font-weight: 600; padding: 4px 10px; border-radius: 999px; background: rgba(148,163,184,.16); color: var(--muted); }
    .dot { width: 8px; height: 8px; border-radius: 50%; background: currentColor; animation: pulse 2.4s ease-in-out infinite; }
    .badge[data-state="ok"], .badge[data-state="healthy"] { color: var(--ok); background: var(--ok-bg); } .badge[data-state="degraded"] { color: var(--warn); background: var(--warn-bg); } .badge[data-state="unhealthy"] { color: var(--bad); background: var(--bad-bg); }
    @keyframes pulse { 0%, 100% { opacity: 1; } 50% { opacity: .45; } }
    .foot { text-align: center; font-size: 12.5px; color: var(--muted); padding-top: 4px; } .foot a { color: var(--accent); text-decoration: none; }
    @media (prefers-reduced-motion: reduce) { *, *::before, *::after { animation: none !important; transition: none !important; } }
  </style>
</head>
<body>
  <main class="wrap">
    <header class="topbar glass">
      <div class="brand">iCloud Mail 服务状态</div>
      <div class="actions"><a class="btn" href="https://qm.qq.com/q/6KWBNKKDEk" target="_blank" rel="noopener noreferrer">QQ 群 1105888476</a><a class="btn" href="https://t.me/+gvFwlbwqkCo2YWI1" target="_blank" rel="noopener noreferrer">Telegram 群</a><button id="refresh-btn" class="btn" type="button">立即刷新</button><a class="btn" href="/status/changelog.xml" type="application/atom+xml">Atom 变更订阅</a></div>
    </header>
    <section id="overall-banner" class="banner glass" aria-live="polite">
      <div class="banner-row"><h1 id="overall-title">正在同步实时运行状态…</h1><span id="overall-badge" class="badge" data-state="loading"><span class="dot" aria-hidden="true"></span><span id="overall-badge-text">检测中</span></span></div>
      <div class="meta"><span>版本：<strong id="meta-version" class="num">--</strong></span><span>连续运行：<strong id="meta-uptime" class="num">--</strong></span><span>最近检查：<time id="meta-checked" class="num">--</time></span><span>每 30 秒自动轮询</span></div>
    </section>
    <section aria-labelledby="heading-components">
      <h2 id="heading-components" class="sec-title">核心基础设施组件</h2>
      <div class="grid">
        <article class="card glass" data-component="database"><div class="card-head"><span class="comp-label">PostgreSQL 数据库</span><span class="badge" data-state="loading"><span class="dot" aria-hidden="true"></span><span class="badge-text">检测中</span></span></div><span class="comp-key">database</span></article>
        <article class="card glass" data-component="mail_archive"><div class="card-head"><span class="comp-label">邮件归档存储</span><span class="badge" data-state="loading"><span class="dot" aria-hidden="true"></span><span class="badge-text">检测中</span></span></div><span class="comp-key">mail_archive</span></article>
        <article class="card glass" data-component="public_imaps"><div class="card-head"><span class="comp-label">公开只读 IMAPS</span><span class="badge" data-state="loading"><span class="dot" aria-hidden="true"></span><span class="badge-text">检测中</span></span></div><span class="comp-key">public_imaps</span></article>
        <article class="card glass" data-component="crypto_keyring"><div class="card-head"><span class="comp-label">AES-GCM 加密密钥环</span><span class="badge" data-state="loading"><span class="dot" aria-hidden="true"></span><span class="badge-text">检测中</span></span></div><span class="comp-key">crypto_keyring</span></article>
      </div>
    </section>
    <section aria-labelledby="heading-sla">
      <h2 id="heading-sla" class="sec-title">邮箱池 24h SLA 指标</h2>
      <div class="grid">
        <article class="card glass" data-sla="available_aliases"><span class="sla-label">可分配库存邮箱 (available_aliases)</span><div id="sla-available_aliases" class="metric num">--</div></article>
        <article class="card glass" data-sla="active_leases"><span class="sla-label">活跃租约水位 (active_leases)</span><div id="sla-active_leases" class="metric num">--</div></article>
        <article class="card glass" data-sla="webhook_deliveries_24h"><span class="sla-label">24h Webhook 投递 (webhook_deliveries_24h)</span><div id="sla-webhook_deliveries_24h" class="metric num">--</div></article>
        <article class="card glass" data-sla="webhook_success_rate_24h"><span class="sla-label">24h 投递成功率 (webhook_success_rate_24h)</span><div id="sla-webhook_success_rate_24h" class="metric num">--</div></article>
      </div>
    </section>
    <footer class="foot">免敏公开状态数据源 <code>/api/v1/status</code> · 发布动态订阅 <a href="/status/changelog.xml">/status/changelog.xml</a> · 官方社区：<a href="https://qm.qq.com/q/6KWBNKKDEk" target="_blank" rel="noopener noreferrer">QQ 群 1105888476</a> · <a href="https://t.me/+gvFwlbwqkCo2YWI1" target="_blank" rel="noopener noreferrer">Telegram 群</a></footer>
  </main>
  <script src="/status/status.js" defer></script>
</body>
</html>
`

const scriptJS = `(function () {
  'use strict';
  var POLL_MS = 30000, inflight = false, cards = Object.create(null);
  document.querySelectorAll('[data-component]').forEach(function (el) {
    var key = el.getAttribute('data-component'); if (key) cards[key] = el;
  });
  function setText(id, val) { var el = document.getElementById(id); if (el) el.textContent = String(val); }
  function formatUptime(sec) {
    var n = Number(sec); if (!Number.isFinite(n) || n < 0) return '--';
    var s = Math.floor(n), d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
    return d > 0 ? d + '天 ' + h + '小时 ' + m + '分' : (h > 0 ? h + '小时 ' + m + '分' : m + '分 ' + (s % 60) + '秒');
  }
  function formatInt(v) { var n = Number(v); return Number.isFinite(n) && n >= 0 ? Math.trunc(n).toLocaleString('zh-CN') : '--'; }
  function applyBadge(badgeEl, textEl, rawState) {
    var pair = ({ ok: ['ok', '运行正常'], healthy: ['healthy', '健康'], degraded: ['degraded', '降级关注'], unhealthy: ['unhealthy', '异常'] })[rawState] || ['degraded', '未知'];
    if (badgeEl) badgeEl.setAttribute('data-state', pair[0]);
    if (textEl) textEl.textContent = pair[1];
  }
  function render(data) {
    var st = data && data.status === 'ok' ? 'ok' : 'degraded';
    setText('overall-title', st === 'ok' ? '全部核心服务运行正常' : '部分组件处于降级关注状态');
    applyBadge(document.getElementById('overall-badge'), document.getElementById('overall-badge-text'), st);
    setText('meta-version', (data && data.version) || '--');
    setText('meta-uptime', formatUptime(data && data.uptime_seconds));
    var checked = data && data.checked_at ? String(data.checked_at) : '', dt = checked ? new Date(checked) : null, checkedEl = document.getElementById('meta-checked');
    if (checkedEl) {
      checkedEl.textContent = dt && !Number.isNaN(dt.getTime()) ? dt.toLocaleString('zh-CN', { hour12: false }) : (checked || '--');
      if (checked) checkedEl.setAttribute('datetime', checked);
    }
    (data && Array.isArray(data.components) ? data.components : []).forEach(function (comp) {
      var card = comp && cards[comp.name];
      if (!card) return;
      var labelEl = card.querySelector('.comp-label');
      if (labelEl && comp.label) labelEl.textContent = String(comp.label);
      applyBadge(card.querySelector('.badge'), card.querySelector('.badge-text'), comp.status);
    });
    var sla = (data && data.pool_sla) || {}, deliveries = Number(sla.webhook_deliveries_24h), enabledClients = Number(sla.webhook_enabled_clients), rate = Number(sla.webhook_success_rate_24h);
    setText('sla-available_aliases', formatInt(sla.available_aliases));
    setText('sla-active_leases', formatInt(sla.active_leases));
    setText('sla-webhook_deliveries_24h', formatInt(sla.webhook_deliveries_24h));
    if (!Number.isFinite(deliveries) || deliveries <= 0) {
      setText('sla-webhook_success_rate_24h', Number.isFinite(enabledClients) && enabledClients === 0 ? '未启用' : '—');
    } else {
      setText('sla-webhook_success_rate_24h', Number.isFinite(rate) ? rate.toFixed(2) + '%' : '—');
    }
  }
  function refresh() {
    if (inflight) return;
    inflight = true;
    var btn = document.getElementById('refresh-btn');
    if (btn) btn.disabled = true;
    fetch('/api/v1/status', { method: 'GET', headers: { Accept: 'application/json' }, cache: 'no-store' })
      .then(function (r) { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
      .then(render)
      .catch(function () {
        setText('overall-title', '暂时无法拉取实时状态快照');
        applyBadge(document.getElementById('overall-badge'), document.getElementById('overall-badge-text'), 'unhealthy');
      })
      .finally(function () { inflight = false; if (btn) btn.disabled = false; });
  }
  var refreshBtn = document.getElementById('refresh-btn');
  if (refreshBtn) refreshBtn.addEventListener('click', refresh);
  refresh();
  window.setInterval(refresh, POLL_MS);
})();
`
