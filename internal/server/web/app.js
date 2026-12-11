/* ServerInfo dashboard · vanilla JS, no build step, no external assets */
(() => {
  'use strict';

  const $ = (id) => document.getElementById(id);
  const grid = $('nodes');
  const state = {
    nodes: [],
    byId: new Map(),
    meta: null,
    lastUpdate: 0,
    online: false,
    adminToken: sessionStorage.getItem('si.admin') || '',
    adminEnabled: false,
    detailId: null,
    snips: null,
    snipTab: 'bash',
  };
  const cards = new Map();

  /* ---------------- formatting ---------------- */
  const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, Number(v) || 0));

  function bytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return `${n} B`;
    const units = ['KB', 'MB', 'GB', 'TB', 'PB'];
    let i = -1;
    let v = n;
    do { v /= 1024; i++; } while (v >= 1024 && i < units.length - 1);
    return `${v >= 100 ? v.toFixed(0) : v.toFixed(v >= 10 ? 1 : 2)} ${units[i]}`;
  }

  function rate(n) {
    const v = Number(n) || 0;
    if (v < 1) return '0 B/s';
    if (v < 1024) return `${Math.round(v)} B/s`;
    return `${bytes(v)}/s`;
  }

  function pct(v) {
    return `${clamp(v, 0, 100).toFixed(1)}%`;
  }

  function level(v) {
    if (v >= 90) return 'crit';
    if (v >= 75) return 'warn';
    return '';
  }

  function duration(sec) {
    sec = Math.max(0, Math.floor(sec));
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    if (d > 0) return `${d} 天 ${h} 小时`;
    if (h > 0) return `${h} 小时 ${m} 分`;
    if (m > 0) return `${m} 分 ${sec % 60} 秒`;
    return `${sec} 秒`;
  }

  function ago(unixSec) {
    if (!unixSec) return '—';
    const diff = Math.max(0, Date.now() / 1000 - unixSec);
    if (diff < 2) return '刚刚';
    if (diff < 60) return `${Math.floor(diff)} 秒前`;
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    return `${Math.floor(diff / 86400)} 天前`;
  }

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }

  function shortModel(s) {
    s = String(s || '').replace(/\(R\)|\(TM\)|CPU|Processor/gi, '').replace(/\s+/g, ' ').trim();
    return s.length > 26 ? `${s.slice(0, 26)}…` : s;
  }

  function sparkPaths(history, key, height = 30) {
    const values = (history || []).map((h) => clamp(h[key], 0, 100));
    if (values.length < 2) return { line: '', area: '' };
    const n = values.length;
    const pts = values.map((v, i) => [
      (i / (n - 1)) * 100,
      height - 1 - (v / 100) * (height - 2),
    ]);
    let line = '';
    for (let i = 0; i < pts.length; i++) {
      line += `${i ? 'L' : 'M'}${pts[i][0].toFixed(2)} ${pts[i][1].toFixed(2)}`;
    }
    return { line, area: `${line} L100 ${height} L0 ${height} Z` };
  }

  /* ---------------- toast ---------------- */
  let toastTimer = null;
  function toast(message, isError = false) {
    const node = $('toast');
    node.textContent = message;
    node.classList.toggle('error', !!isError);
    node.hidden = false;
    requestAnimationFrame(() => node.classList.add('show'));
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      node.classList.remove('show');
      setTimeout(() => { node.hidden = true; }, 260);
    }, 2600);
  }

  /* ---------------- api ---------------- */
  async function api(path, opts = {}) {
    const headers = Object.assign({ Accept: 'application/json' }, opts.headers || {});
    if (state.adminToken && path.startsWith('/api/admin')) {
      headers.Authorization = `Bearer ${state.adminToken}`;
    }
    let body = opts.body;
    if (body && typeof body !== 'string') {
      headers['Content-Type'] = 'application/json';
      body = JSON.stringify(body);
    }
    const res = await fetch(path, { method: opts.method || 'GET', headers, body, cache: 'no-store' });
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch (_) { /* ignore */ }
    if (!res.ok) {
      const err = new Error((data && data.error) || `${res.status} ${res.statusText}`);
      err.status = res.status;
      throw err;
    }
    return data;
  }

  /* ---------------- live connection ---------------- */
  function setLive(online, label) {
    state.online = online;
    const badge = $('live');
    badge.dataset.state = online ? 'online' : 'offline';
    $('liveText').textContent = label || (online ? '实时' : '已断开');
  }

  let fallbackTimer = null;
  let pollTimer = null;

  function connect() {
    if (!('EventSource' in window)) {
      startPolling();
      return;
    }
    const es = new EventSource('/api/stream');
    let gotData = false;

    es.addEventListener('snapshot', (ev) => {
      gotData = true;
      stopPolling();
      clearTimeout(fallbackTimer);
      setLive(true, '实时');
      try { render(JSON.parse(ev.data)); } catch (_) { /* ignore */ }
    });
    es.addEventListener('open', () => setLive(true, '实时'));
    es.addEventListener('error', () => {
      if (!gotData) setLive(false, '重连中');
      if (!pollTimer) {
        fallbackTimer = setTimeout(() => {
          if (!state.online) startPolling();
        }, 6000);
      }
    });
  }

  function startPolling() {
    if (pollTimer) return;
    const pull = async () => {
      try {
        const data = await api('/api/nodes');
        render(data);
        setLive(state.nodes.some((n) => n.online), '轮询');
      } catch (e) {
        setLive(false, '已断开');
      }
    };
    pull();
    pollTimer = setInterval(pull, 5000);
  }

  function stopPolling() {
    if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
  }

  /* ---------------- summary ---------------- */
  function statTile(label, value, note, accent) {
    return `<div class="stat" style="--accent:${accent}">
      <div class="stat-label">${label}</div>
      <div class="stat-value">${value}</div>
      <div class="stat-note">${note}</div>
    </div>`;
  }

  function renderSummary(stats) {
    const avg = stats.cpu || 0;
    $('summary').innerHTML = [
      statTile('节点', `${stats.online}<small>/ ${stats.total}</small>`, stats.total ? '在线 / 总数' : '尚未接入节点', 'var(--ok)'),
      statTile('平均 CPU', `${avg.toFixed(1)}<small>%</small>`, `依据 ${stats.online} 台在线节点`, 'var(--cpu)'),
      statTile('内存', bytes(stats.mem_used), `共 ${bytes(stats.mem_total)}`, 'var(--mem)'),
      statTile('磁盘', bytes(stats.disk_used), `共 ${bytes(stats.disk_total)}`, 'var(--disk)'),
    ].join('');
  }

  /* ---------------- cards ---------------- */
  function metricBlock(title, key) {
    return `<div class="metric" data-k="${key}">
      <div class="metric-top"><span class="metric-name">${title}</span><span class="metric-value">—</span></div>
      <div class="bar"><i></i></div>
      <svg class="spark" viewBox="0 0 100 30" preserveAspectRatio="none" aria-hidden="true">
        <path class="area"></path><path class="line"></path>
      </svg>
    </div>`;
  }

  const ACCENTS = { cpu: 'var(--cpu)', mem: 'var(--mem)', swap: 'var(--swap)', disk: 'var(--disk)' };

  function createCard(node) {
    const el = document.createElement('article');
    el.className = 'card';
    el.dataset.id = node.id;
    el.innerHTML = `
      <span class="card-glow"></span>
      <header class="card-head">
        <div class="host"><span class="status-dot"></span><h3 class="hostname">—</h3></div>
        <span class="pill os">—</span>
      </header>
      <div class="meta">
        <span class="meta-item uptime"></span>
        <span class="meta-item cores"></span>
        <span class="meta-item seen"></span>
      </div>
      <div class="metrics">
        ${metricBlock('CPU', 'cpu')}
        ${metricBlock('内存', 'mem')}
        ${metricBlock('Swap', 'swap')}
        ${metricBlock('磁盘', 'disk')}
      </div>
      <div class="disks"></div>
      <footer class="card-foot">
        <div class="foot-metrics"><span class="load"></span><span class="net"></span></div>
        <button class="link-btn" type="button">详情 →</button>
      </footer>`;

    const refs = {
      el,
      hostname: el.querySelector('.hostname'),
      os: el.querySelector('.pill.os'),
      uptime: el.querySelector('.uptime'),
      cores: el.querySelector('.cores'),
      seen: el.querySelector('.seen'),
      disks: el.querySelector('.disks'),
      load: el.querySelector('.load'),
      net: el.querySelector('.net'),
      metrics: {},
    };
    for (const key of ['cpu', 'mem', 'swap', 'disk']) {
      const m = el.querySelector(`.metric[data-k="${key}"]`);
      m.style.setProperty('--accent', ACCENTS[key]);
      refs.metrics[key] = {
        value: m.querySelector('.metric-value'),
        bar: m.querySelector('.bar'),
        fill: m.querySelector('.bar i'),
        spark: m.querySelector('.spark'),
        line: m.querySelector('.spark .line'),
        area: m.querySelector('.spark .area'),
      };
    }
    el.addEventListener('click', (ev) => {
      if (ev.target.closest('button')) return;
      openDetail(node.id);
    });
    return refs;
  }

  function setMetric(ref, percent, html, history, key) {
    const p = clamp(percent, 0, 100);
    ref.value.innerHTML = html;
    ref.fill.style.width = `${p}%`;
    ref.bar.className = `bar ${level(p)}`.trim();
    const { line, area } = sparkPaths(history, key);
    ref.line.setAttribute('d', line);
    ref.area.setAttribute('d', area);
  }

  function updateCard(refs, node) {
    refs.el.classList.toggle('offline', !node.online);
    refs.el.dataset.id = node.id;
    refs.el.dataset.lastSeen = node.last_seen;

    refs.hostname.textContent = node.hostname || node.id;
    refs.hostname.title = `${node.hostname || node.id} · ${node.id}`;
    const osLabel = [node.os_name || node.os, node.arch].filter(Boolean).join(' · ');
    refs.os.textContent = osLabel || '—';
    refs.os.title = [node.os_name, node.kernel, node.arch].filter(Boolean).join(' · ');

    refs.uptime.innerHTML = `<b>运行</b> ${duration(node.uptime)}`;
    refs.cores.innerHTML = `<b>${node.cpu.cores || '?'} 核</b>${shortModel(node.cpu.model) ? ` · ${esc(shortModel(node.cpu.model))}` : ''}`;
    refs.seen.textContent = node.online ? '刚刚更新' : `离线 · ${ago(node.last_seen)}`;

    const hist = node.history || [];
    setMetric(refs.metrics.cpu, node.cpu.usage, `<b>${pct(node.cpu.usage)}</b>`, hist, 'cpu');
    setMetric(refs.metrics.mem, node.memory.percent,
      `<b>${pct(node.memory.percent)}</b> · ${bytes(node.memory.used)} / ${bytes(node.memory.total)}`, hist, 'mem');

    if (node.swap.total > 0) {
      setMetric(refs.metrics.swap, node.swap.percent,
        `<b>${pct(node.swap.percent)}</b> · ${bytes(node.swap.used)} / ${bytes(node.swap.total)}`, hist, 'swap');
    } else {
      setMetric(refs.metrics.swap, 0, '<span class="muted">未启用</span>', hist, 'swap');
      refs.metrics.swap.bar.classList.add('idle');
      refs.metrics.swap.spark.classList.add('idle');
    }

    const disks = node.disks || [];
    const worst = disks.reduce((a, d) => (d.percent > a.percent ? d : a), { percent: 0, mount: '' });
    setMetric(refs.metrics.disk, worst.percent,
      `<b>${pct(worst.percent)}</b>${worst.mount ? ` · ${esc(worst.mount)}` : ''}`, hist, 'disk');

    const shown = disks.slice(0, 3);
    let chips = shown.map((d) => `<span class="disk-chip" title="${esc(d.device || '')} · ${esc(d.fstype || '')}">
      <span>${esc(d.mount)}</span><b>${pct(d.percent)}</b>
      <span class="mini"><i style="width:${clamp(d.percent, 0, 100)}%"></i></span></span>`).join('');
    if (disks.length > shown.length) chips += `<span class="disk-chip">+${disks.length - shown.length}</span>`;
    if (!disks.length) chips = '<span class="disk-chip">无分区数据</span>';
    refs.disks.innerHTML = chips;

    refs.load.textContent = node.load
      ? `load ${node.load.one.toFixed(2)} / ${node.load.five.toFixed(2)} / ${node.load.fifteen.toFixed(2)}`
      : '';
    refs.net.innerHTML = `<span class="down">↓ ${rate(node.network.rx_rate)}</span> <span class="up">↑ ${rate(node.network.tx_rate)}</span>`;
  }

  function render(data) {
    if (!data || !Array.isArray(data.nodes)) return;
    state.nodes = data.nodes;
    state.byId = new Map(data.nodes.map((n) => [n.id, n]));
    state.lastUpdate = Date.now();
    state.meta = Object.assign({}, state.meta, {
      version: data.version, interval: data.interval,
    });

    renderSummary(data.stats || { total: 0, online: 0, cpu: 0 });

    $('empty').hidden = data.nodes.length > 0;

    const ids = new Set();
    for (const node of data.nodes) {
      ids.add(node.id);
      let refs = cards.get(node.id);
      if (!refs) {
        refs = createCard(node);
        cards.set(node.id, refs);
      }
      updateCard(refs, node);
    }
    for (const [id, refs] of cards) {
      if (!ids.has(id)) {
        refs.el.remove();
        cards.delete(id);
      }
    }
    // keep DOM order in sync with the server ordering
    data.nodes.forEach((node, index) => {
      const refs = cards.get(node.id);
      if (refs && grid.children[index] !== refs.el) {
        grid.insertBefore(refs.el, grid.children[index] || null);
      }
    });

    $('ver').textContent = data.version || '—';
    $('ivl').textContent = data.interval || 15;
    $('footStats').textContent = `${data.stats.online}/${data.stats.total} 在线`;
    $('updated').textContent = `共 ${data.stats.total} 个节点，${data.stats.online} 个在线 · 数据更新于 ${ago(data.server_time)}`;
  }

  function tick() {
    if (!state.lastUpdate) return;
    $('updated').textContent = `共 ${state.nodes.length} 个节点，${state.nodes.filter((n) => n.online).length} 个在线 · 数据更新于 ${ago(Math.floor(state.lastUpdate / 1000))}`;
    for (const [id, refs] of cards) {
      const node = state.byId.get(id);
      if (node) refs.seen.textContent = node.online ? '刚刚更新' : `离线 · ${ago(node.last_seen)}`;
    }
  }

  /* ---------------- detail modal ---------------- */
  const detailModal = $('detailModal');

  function openDetail(id) {
    const node = state.byId.get(id);
    if (!node) return;
    state.detailId = id;
    renderDetail(node);
    detailModal.hidden = false;
    document.body.style.overflow = 'hidden';
    api(`/api/nodes/${encodeURIComponent(id)}`)
      .then((res) => { if (res && res.node) renderDetail(res.node); })
      .catch(() => {});
  }

  function renderDetail(node) {
    if (!node) return;
    $('dHost').textContent = node.hostname || node.id;
    $('dSub').textContent = [node.os_name || node.os, node.kernel, `${node.os}/${node.arch}`,
      `agent ${node.agent_version}`].filter(Boolean).join(' · ');

    const worst = (node.disks || []).reduce((a, d) => (d.percent > a.percent ? d : a), { percent: 0, mount: '—' });
    const swapTotal = node.swap.total || 0;
    const stats = [
      ['CPU', node.cpu.usage, `${node.cpu.cores || '?'} 核 · ${shortModel(node.cpu.model) || '未知型号'}`],
      ['内存', node.memory.percent, `${bytes(node.memory.used)} / ${bytes(node.memory.total)}`],
      ['Swap', swapTotal ? node.swap.percent : 0, swapTotal ? `${bytes(node.swap.used)} / ${bytes(swapTotal)}` : '未启用'],
      ['磁盘', worst.percent, worst.mount || '—'],
    ];
    $('dStats').innerHTML = stats.map(([label, value, fine]) => `
      <div class="dstat" style="--accent:${ACCENTS[label === 'CPU' ? 'cpu' : label === '内存' ? 'mem' : label === 'Swap' ? 'swap' : 'disk']}">
        <div class="metric-top"><span class="metric-name">${label}</span>
          <span class="metric-value"><b>${pct(value)}</b></span></div>
        <div class="bar ${level(value)}"><i style="width:${clamp(value, 0, 100)}%"></i></div>
        <div class="fine">${esc(fine)}</div>
      </div>`).join('');

    drawChart(node.history || []);

    const disks = node.disks || [];
    $('dDisks').innerHTML = disks.length
      ? disks.map((d) => `<tr>
          <td>${esc(d.mount)}</td>
          <td>${esc(d.device || '—')}</td>
          <td>${esc(d.fstype || '—')}</td>
          <td class="num">${bytes(d.used)} / ${bytes(d.total)}</td>
          <td class="num pct ${level(d.percent)}">${pct(d.percent)}</td>
        </tr>`).join('')
      : '<tr><td colspan="5" class="muted">没有可用的分区数据</td></tr>';

    $('dMeta').innerHTML = [
      ['节点 ID', esc(node.id)],
      ['首次接入', node.first_seen ? new Date(node.first_seen * 1000).toLocaleString('zh-CN') : '—'],
      ['最后上报', `${ago(node.last_seen)}`],
      ['运行时长', duration(node.uptime)],
      ['负载 (1/5/15)', node.load ? `${node.load.one.toFixed(2)} / ${node.load.five.toFixed(2)} / ${node.load.fifteen.toFixed(2)}` : '不支持'],
      ['网络累计', `↓ ${bytes(node.network.rx_bytes)} · ↑ ${bytes(node.network.tx_bytes)}`],
      ['状态', node.online ? '在线' : '离线'],
      ['CPU 型号', esc(node.cpu.model || '未知')],
    ].map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('');

    $('dDelete').hidden = !state.adminToken;
  }

  function drawChart(history) {
    const svg = $('dChart');
    const W = 100;
    const H = 40;
    const top = 3;
    const bottom = 5.5;
    const y = (v) => H - bottom - (clamp(v, 0, 100) / 100) * (H - top - bottom);
    const parts = [];
    for (const v of [0, 25, 50, 75, 100]) {
      parts.push(`<line class="gridline" x1="0" x2="${W}" y1="${y(v).toFixed(2)}" y2="${y(v).toFixed(2)}"/>`);
      parts.push(`<text class="axis-label" x="0.8" y="${(y(v) - 0.7).toFixed(2)}">${v}</text>`);
    }
    const series = [['cpu', 'cpu'], ['mem', 'mem'], ['disk', 'disk']];
    if (history.length >= 2) {
      for (const [key, cls] of series) {
        let d = '';
        history.forEach((point, i) => {
          const x = (i / (history.length - 1)) * W;
          d += `${i ? 'L' : 'M'}${x.toFixed(2)} ${y(point[key]).toFixed(2)}`;
        });
        parts.push(`<path class="series ${cls}" d="${d}"/>`);
      }
    } else {
      parts.push(`<text class="axis-label" x="50" y="20" text-anchor="middle">正在采集历史数据…</text>`);
    }
    svg.innerHTML = parts.join('');
  }

  /* ---------------- admin ---------------- */
  const adminModal = $('adminModal');

  function openAdmin() {
    adminModal.hidden = false;
    document.body.style.overflow = 'hidden';
    $('adminLogout').hidden = !state.adminToken;
    if (state.adminToken) {
      $('adminLogin').hidden = true;
      $('adminApp').hidden = false;
      loadTokens();
    } else {
      $('adminLogin').hidden = false;
      $('adminApp').hidden = true;
      setTimeout(() => $('adminTokenInput').focus(), 60);
    }
  }

  async function adminLogin() {
    const token = $('adminTokenInput').value.trim();
    if (!token) { toast('请输入管理员令牌', true); return; }
    state.adminToken = token;
    try {
      await api('/api/admin/check');
      sessionStorage.setItem('si.admin', token);
      $('adminLogin').hidden = true;
      $('adminApp').hidden = false;
      $('adminLogout').hidden = false;
      loadTokens();
      toast('已进入管理模式');
    } catch (err) {
      state.adminToken = '';
      sessionStorage.removeItem('si.admin');
      toast(err.status === 503 ? '服务端未启用管理 API' : '令牌无效', true);
    }
  }

  function adminLogout() {
    state.adminToken = '';
    sessionStorage.removeItem('si.admin');
    $('adminLogin').hidden = false;
    $('adminApp').hidden = true;
    $('adminLogout').hidden = true;
    $('newKeyBox').hidden = true;
    toast('已退出管理模式');
  }

  async function loadTokens() {
    const tbody = $('keyTable');
    try {
      const data = await api('/api/admin/tokens');
      const tokens = data.tokens || [];
      tbody.innerHTML = tokens.length
        ? tokens.map((t) => `<tr data-id="${esc(t.id)}">
            <td>${esc(t.id)}</td>
            <td>${esc(t.label)}</td>
            <td>${t.nodes && t.nodes.length ? t.nodes.map(esc).join(', ') : '<span class="muted">未绑定</span>'}</td>
            <td class="num"><span class="row-actions">
              <button class="ghost-btn sm" data-act="reset" type="button">解绑</button>
              <button class="danger-btn" data-act="revoke" type="button">吊销</button>
            </span></td></tr>`).join('')
        : '<tr><td colspan="4" class="muted">还没有密钥，先生成一个吧。</td></tr>';
    } catch (err) {
      if (err.status === 401) { adminLogout(); toast('令牌已失效', true); }
      else tbody.innerHTML = `<tr><td colspan="4" class="muted">${esc(err.message)}</td></tr>`;
    }
  }

  async function createKey() {
    const label = $('newKeyLabel').value.trim();
    try {
      const res = await api('/api/admin/tokens', { method: 'POST', body: { label } });
      state.snips = res.install || {};
      $('newKeyBox').hidden = false;
      $('newKeyValue').textContent = res.token_string;
      $('newKeyLabel').value = '';
      setSnipTab('bash');
      toast('密钥已生成，请立即复制');
      loadTokens();
    } catch (err) {
      toast(err.message, true);
    }
  }

  function setSnipTab(tab) {
    state.snipTab = tab;
    for (const btn of document.querySelectorAll('#snipTabs .tab')) {
      btn.classList.toggle('active', btn.dataset.tab === tab);
    }
    $('snipValue').textContent = (state.snips && state.snips[tab]) || '—';
  }

  function copyText(text) {
    const done = () => toast('已复制到剪贴板');
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done).catch(() => fallbackCopy(text, done));
      return;
    }
    fallbackCopy(text, done);
  }

  function fallbackCopy(text, done) {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand('copy'); done(); } catch (_) { toast('复制失败，请手动选择', true); }
    ta.remove();
  }

  async function deleteNode(id) {
    if (!state.adminToken) return;
    if (!confirm(`确定要移除节点 ${id} 吗？\nAgent 下次上报时若密钥仍有效会重新出现。`)) return;
    try {
      await api(`/api/admin/nodes/${encodeURIComponent(id)}`, { method: 'DELETE' });
      toast('节点已移除');
      detailModal.hidden = true;
      document.body.style.overflow = '';
    } catch (err) { toast(err.message, true); }
  }

  /* ---------------- wiring ---------------- */
  function closeModals() {
    detailModal.hidden = true;
    adminModal.hidden = true;
    document.body.style.overflow = '';
  }

  function bind() {
    document.querySelectorAll('[data-close]').forEach((n) => n.addEventListener('click', closeModals));
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && (!detailModal.hidden || !adminModal.hidden)) closeModals();
    });

    $('adminBtn').addEventListener('click', () => {
      if (!state.adminEnabled) { toast('服务端未启用管理 API', true); return; }
      openAdmin();
    });
    $('adminLoginBtn').addEventListener('click', adminLogin);
    $('adminTokenInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') adminLogin(); });
    $('adminLogout').addEventListener('click', adminLogout);
    $('createKeyBtn').addEventListener('click', createKey);
    $('newKeyLabel').addEventListener('keydown', (e) => { if (e.key === 'Enter') createKey(); });

    $('keyTable').addEventListener('click', async (ev) => {
      const btn = ev.target.closest('button[data-act]');
      if (!btn) return;
      const id = btn.closest('tr').dataset.id;
      if (btn.dataset.act === 'revoke') {
        if (!confirm(`吊销密钥 ${id}？使用该密钥的节点将无法再上报。`)) return;
        try { await api(`/api/admin/tokens/${encodeURIComponent(id)}`, { method: 'DELETE' }); toast('密钥已吊销'); loadTokens(); }
        catch (err) { toast(err.message, true); }
      } else if (btn.dataset.act === 'reset') {
        if (!confirm(`解绑密钥 ${id} 的节点绑定？下次上报会重新绑定到新节点。`)) return;
        try { await api(`/api/admin/tokens/${encodeURIComponent(id)}/reset`, { method: 'POST' }); toast('已解绑'); loadTokens(); }
        catch (err) { toast(err.message, true); }
      }
    });

    $('snipTabs').addEventListener('click', (ev) => {
      const tab = ev.target.closest('.tab');
      if (tab) setSnipTab(tab.dataset.tab);
    });

    document.querySelectorAll('[data-copy]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const target = $(btn.dataset.copy);
        if (target) copyText(target.textContent.trim());
      });
    });

    $('dDelete').addEventListener('click', () => {
      if (state.detailId) deleteNode(state.detailId);
    });
  }

  async function loadMeta() {
    try {
      const meta = await api('/api/meta');
      state.meta = meta;
      state.adminEnabled = !!meta.admin_enabled;
      $('ver').textContent = meta.version || '—';
      $('ivl').textContent = meta.interval || 15;
    } catch (_) { /* server may be starting */ }
  }

  async function init() {
    bind();
    await loadMeta();
    connect();
    setInterval(tick, 1000);
    if (!state.nodes.length) {
      try { render(await api('/api/nodes')); } catch (_) { /* ignore */ }
    }
  }

  init();
})();
