/* ServerInfo dashboard — vanilla JS, WebSocket live data, canvas charts */
(() => {
  'use strict';

  const $ = (id) => document.getElementById(id);
  const REDUCED = !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);
  const state = {
    nodes: [],
    byId: new Map(),
    version: '',
    interval: 15,
    lastUpdate: 0,
    route: { name: 'overview', id: null },
    detailHist: [],
    ws: null,
    wsOpen: false,
    retries: 0,
    reconnectTimer: null,
    pollTimer: null,
    adminToken: sessionStorage.getItem('si.admin') || '',
    adminEnabled: false,
    snips: null,
    snipTab: 'bash',
    cards: new Map(),
    coreTiles: [],
    animateCharts: false,
    cardSig: new Map(),
    detailSig: null,
    lastSnapshot: null,
    lastFullFetch: 0,
  };

  /* ------------------------------------------------------------------ */
  /* formatting                                                          */
  /* ------------------------------------------------------------------ */
  const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, Number(v) || 0));

  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return `${Math.round(n)} B`;
    const units = ['KB', 'MB', 'GB', 'TB', 'PB'];
    let i = -1;
    let v = n;
    do { v /= 1024; i++; } while (v >= 1024 && i < units.length - 1);
    const digits = v >= 100 ? 0 : v >= 10 ? 1 : 2;
    return `${v.toFixed(digits)} ${units[i]}`;
  }

  function fmtRate(n) {
    const v = Number(n) || 0;
    if (v < 1) return '0 B/s';
    if (v < 1024) return `${Math.round(v)} B/s`;
    return `${fmtBytes(v)}/s`;
  }

  function fmtPair(used, total) {
    const a = fmtBytes(used);
    const b = fmtBytes(total);
    const partsA = a.split(' ');
    const partsB = b.split(' ');
    if (partsA[1] === partsB[1]) return `${partsA[0]} / ${b}`;
    return `${a} / ${b}`;
  }

  function fmtPct(v, digits = 1) {
    return `${clamp(v, 0, 100).toFixed(digits)}%`;
  }

  function fmtPctShort(v) {
    return `${Math.round(clamp(v, 0, 100))}%`;
  }

  function fmtUptime(sec) {
    sec = Math.max(0, Math.floor(Number(sec) || 0));
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    if (d > 0) return `${d} 天 ${h} 小时`;
    if (h > 0) return `${h} 小时 ${m} 分`;
    if (m > 0) return `${m} 分 ${sec % 60} 秒`;
    return `${sec} 秒`;
  }

  function ago(unix) {
    if (!unix) return '—';
    const diff = Math.max(0, Date.now() / 1000 - unix);
    if (diff < 2) return '刚刚';
    if (diff < 60) return `${Math.floor(diff)} 秒前`;
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    return `${Math.floor(diff / 86400)} 天前`;
  }

  function clock(unix) {
    const d = new Date((unix || Date.now() / 1000) * 1000);
    return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
  }

  function level(v) {
    if (v >= 90) return 'crit';
    if (v >= 75) return 'warn';
    return '';
  }

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }

  const shortHost = (name) => {
    const v = String(name || '');
    return v.includes('.') ? v.split('.')[0] : v;
  };

  const shortModel = (s) => {
    s = String(s || '').replace(/\(R\)|\(TM\)|CPU|Processor/gi, '').replace(/\s+/g, ' ').trim();
    return s.length > 28 ? `${s.slice(0, 28)}…` : s;
  };

  /* ------------------------------------------------------------------ */
  /* API + connection                                                    */
  /* ------------------------------------------------------------------ */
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

  function setConn(mode, text) {
    const badge = $('conn');
    badge.dataset.state = mode;
    $('connText').textContent = text || (mode === 'online' ? '实时' : mode === 'offline' ? '已断开' : '连接中');
  }

  function connect() {
    clearTimeout(state.reconnectTimer);
    if (state.ws) {
      try { state.ws.close(); } catch (_) { /* ignore */ }
      state.ws = null;
    }
    const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
    let ws;
    try {
      ws = new WebSocket(`${scheme}://${location.host}/api/ws`);
    } catch (_) {
      scheduleReconnect();
      return;
    }
    state.ws = ws;

    ws.onopen = () => {
      state.wsOpen = true;
      state.retries = 0;
      stopPolling();
      setConn('online', '实时');
    };
    ws.onmessage = (ev) => {
      try {
        const data = JSON.parse(ev.data);
        if (data && Array.isArray(data.nodes)) applySnapshot(data);
      } catch (_) { /* ignore malformed frame */ }
    };
    ws.onclose = () => {
      state.wsOpen = false;
      setConn('offline', '重连中');
      scheduleReconnect();
    };
    ws.onerror = () => {
      try { ws.close(); } catch (_) { /* ignore */ }
    };
  }

  function scheduleReconnect() {
    startPolling(); // keep data flowing while the socket is down
    clearTimeout(state.reconnectTimer);
    const delay = Math.min(15000, 800 * Math.pow(1.7, state.retries++));
    state.reconnectTimer = setTimeout(connect, delay + Math.random() * 400);
  }

  function startPolling() {
    if (state.pollTimer) return;
    const pull = async () => {
      try {
        applySnapshot(await api('/api/nodes'));
        if (!state.wsOpen) setConn('connecting', '轮询');
      } catch (_) {
        if (!state.wsOpen) setConn('offline', '已断开');
      }
    };
    pull();
    state.pollTimer = setInterval(pull, 5000);
  }

  function stopPolling() {
    if (state.pollTimer) {
      clearInterval(state.pollTimer);
      state.pollTimer = null;
    }
  }

  /* ------------------------------------------------------------------ */
  /* snapshot handling + routing                                         */
  /* ------------------------------------------------------------------ */
  function nodeSig(n) {
    const h = n.history && n.history.length ? n.history[n.history.length - 1].t : 0;
    return [
      n.online, n.last_seen, h, n.uptime,
      n.cpu.usage, (n.cpu.per_core || []).join(','),
      n.memory.used, n.memory.percent,
      n.swap.used, n.swap.percent,
      (n.disk && n.disk.used) || 0, (n.disk && n.disk.total) || 0,
      n.network.rx_bytes, n.network.tx_bytes, n.network.rx_rate, n.network.tx_rate,
    ].join('|');
  }

  function applySnapshot(data) {
    state.lastSnapshot = data;
    state.nodes = data.nodes;
    state.byId = new Map(data.nodes.map((n) => [n.id, n]));
    state.lastUpdate = Date.now();
    state.version = data.version || state.version;
    state.interval = data.interval || state.interval;
    $('ver').textContent = state.version || '—';

    if (document.hidden) return;
    if (state.route.name === 'node') renderDetail();
    else renderOverview();
  }

  function parseHash() {
    const m = location.hash.match(/^#\/node\/(.+)$/);
    if (m) return { name: 'node', id: decodeURIComponent(m[1]) };
    return { name: 'overview', id: null };
  }

  function applyRoute() {
    const route = parseHash();
    const changed = route.name !== state.route.name || route.id !== state.route.id;
    state.route = route;
    const isDetail = route.name === 'node';
    $('viewOverview').hidden = isDetail;
    $('viewDetail').hidden = !isDetail;
    document.body.scrollTop = 0;
    window.scrollTo(0, 0);

    const view = isDetail ? $('viewDetail') : $('viewOverview');
    if (!REDUCED) {
      view.classList.remove('view-anim');
      void view.offsetWidth;
      view.classList.add('view-anim');
    }

    if (isDetail) {
      state.detailSig = null;
      const grid = $('detailGrid');
      if (grid && !REDUCED) {
        grid.classList.remove('play');
        void grid.offsetWidth;
        grid.classList.add('play');
      }
      state.animateCharts = true;
      const node = state.byId.get(route.id);
      state.detailHist = node ? (node.history || []).slice() : [];
      state.coreTiles = [];
      state.lastFullFetch = 0;
      $('dCores').innerHTML = '';
      renderDetail();
      if (changed) loadFullHistory(route.id);
    } else {
      renderOverview();
    }
  }

  async function loadFullHistory(id) {
    state.lastFullFetch = Date.now();
    try {
      const res = await api(`/api/nodes/${encodeURIComponent(id)}`);
      if (state.route.name !== 'node' || state.route.id !== id) return;
      if (res && res.node && Array.isArray(res.node.history)) {
        state.detailHist = res.node.history.slice();
        state.detailSig = null; // history changed but live metrics may not have
        renderDetail();
      }
    } catch (_) { /* keep the downsample from the socket */ }
  }

  function openNode(id) {
    if (state.route.name === 'node' && state.route.id === id) return;
    location.hash = `#/node/${encodeURIComponent(id)}`;
  }

  function goHome() {
    if (location.hash) location.hash = '#/';
    else applyRoute();
  }

  /* ------------------------------------------------------------------ */
  /* overview                                                            */
  /* ------------------------------------------------------------------ */
  function summaryTile(label, value, unit) {
    return `<div class="sum"><span class="k">${label}</span><span class="v">${value}</span><span class="u">${unit || ''}</span></div>`;
  }

  function renderSummary(stats) {
    const avg = Number(stats.cpu) || 0;
    $('summary').innerHTML = [
      summaryTile('节点', `${stats.online}<small>/${stats.total}</small>`, '在线 / 总数'),
      summaryTile('平均 CPU', `${avg.toFixed(1)}<small>%</small>`, `基于 ${stats.online} 台`),
      summaryTile('内存', fmtBytes(stats.mem_used), `共 ${fmtBytes(stats.mem_total)}`),
      summaryTile('磁盘', fmtBytes(stats.disk_used), `共 ${fmtBytes(stats.disk_total)}`),
    ].join('');
  }

  function createCard(node, index) {
    const el = document.createElement('article');
    el.className = 'node-card';
    el.style.setProperty('--i', String(index || 0));
    el.innerHTML = `
      <header class="nc-head">
        <span class="dot"></span>
        <h3 class="nc-host">—</h3>
        <span class="nc-os">—</span>
      </header>
      <div class="nc-meta"></div>
      <div class="nc-rows">
        ${['CPU', '内存', '磁盘', 'Swap'].map((label, i) => `
          <div class="mrow" data-m="${['cpu', 'mem', 'disk', 'swap'][i]}">
            <span class="mlabel">${label}</span>
            <div class="bar"><i></i></div>
            <canvas class="spark" width="58" height="18"></canvas>
            <span class="mval"><b>—</b><span></span></span>
          </div>`).join('')}
      </div>
      <footer class="nc-foot">
        <span class="up"></span>
        <span class="net"></span>
        <span class="go">详情 →</span>
      </footer>`;
    const refs = {
      el,
      host: el.querySelector('.nc-host'),
      os: el.querySelector('.nc-os'),
      meta: el.querySelector('.nc-meta'),
      up: el.querySelector('.nc-foot .up'),
      net: el.querySelector('.nc-foot .net'),
      rows: {},
    };
    for (const key of ['cpu', 'mem', 'disk', 'swap']) {
      const row = el.querySelector(`.mrow[data-m="${key}"]`);
      refs.rows[key] = {
        bar: row.querySelector('.bar'),
        fill: row.querySelector('.bar i'),
        spark: row.querySelector('.spark'),
        val: row.querySelector('.mval'),
        valB: row.querySelector('.mval b'),
        valSub: row.querySelector('.mval span'),
      };
    }
    el.addEventListener('click', () => openNode(node.id));
    return refs;
  }

  function setRow(refs, key, percent, sub, hist, active = true) {
    const r = refs.rows[key];
    const p = clamp(percent, 0, 100);
    r.fill.style.width = `${active ? p : 0}%`;
    r.bar.className = `bar ${key} ${level(p)}`.trim();
    if (!active) r.bar.classList.add('idle');
    if (active) {
      tweenNumber(r.valB, p, (v) => `${v.toFixed(1)}%`);
    } else {
      cancelAnimationFrame(r.valB._raf);
      r.valB.textContent = '未启用';
    }
    r.valSub.textContent = sub || '';
    r.val.classList.toggle('idle', !active);
    drawSpark(r.spark, (hist || []).map((h) => h[key]), key === 'mem' ? '#2dd4bf'
      : key === 'disk' ? '#f5b942' : key === 'swap' ? '#f87171' : '#5b8cff');
  }

  function tweenNumber(el, to, fmt, duration = 650) {
    const target = Number(to) || 0;
    const from = Number(el.dataset.v || 0);
    el.dataset.v = String(target);
    if (REDUCED || from === target) {
      el.textContent = fmt(target);
      return;
    }
    cancelAnimationFrame(el._raf);
    const start = performance.now();
    const step = (now) => {
      const k = Math.min(1, (now - start) / duration);
      const eased = k < 0.5 ? 2 * k * k : 1 - Math.pow(-2 * k + 2, 2) / 2;
      el.textContent = fmt(from + (target - from) * eased);
      if (k < 1) el._raf = requestAnimationFrame(step);
    };
    el._raf = requestAnimationFrame(step);
  }

  function updateCard(refs, node) {
    refs.el.classList.toggle('offline', !node.online);
    refs.host.textContent = shortHost(node.hostname || node.id);
    refs.host.title = `${node.hostname || node.id} · ${node.id}`;
    refs.os.textContent = node.os_name || node.os || 'unknown';
    refs.os.title = [node.os_name, node.kernel, node.arch].filter(Boolean).join(' · ');

    const meta = [`运行 ${fmtUptime(node.uptime)}`, `${node.cpu.cores || '?'} 核`];
    if (shortModel(node.cpu.model)) meta.push(shortModel(node.cpu.model));
    if (node.load) meta.push(`load ${node.load.one.toFixed(2)}`);
    refs.meta.innerHTML = meta.map((m) => `<span>${esc(m)}</span>`).join('');
    refs.up.textContent = node.online ? '在线' : `离线 · ${ago(node.last_seen)}`;
    refs.up.style.color = node.online ? '#7dd3a7' : '#fca5a5';
    refs.net.innerHTML = `<span>↓ ${fmtRate(node.network.rx_rate)}</span>&nbsp; <span>↑ ${fmtRate(node.network.tx_rate)}</span>`;

    const hist = node.history || [];
    setRow(refs, 'cpu', node.cpu.usage, `${node.cpu.cores || '?'} 核`, hist);
    setRow(refs, 'mem', node.memory.percent, fmtBytes(node.memory.used), hist);
    const disk = node.disk || { total: 0, used: 0, percent: 0 };
    setRow(refs, 'disk', disk.percent,
      disk.total ? fmtPair(disk.used, disk.total) : '无数据', hist);
    if (node.swap.total > 0) {
      setRow(refs, 'swap', node.swap.percent, fmtBytes(node.swap.used), hist);
    } else {
      setRow(refs, 'swap', 0, '', hist, false);
    }
  }

  function renderOverview() {
    const nodes = state.nodes;
    const stats = {
      total: nodes.length,
      online: nodes.filter((n) => n.online).length,
      cpu: 0,
      mem_used: 0,
      mem_total: 0,
      disk_used: 0,
      disk_total: 0,
    };
    let cpuSum = 0;
    for (const n of nodes) {
      if (!n.online) continue;
      cpuSum += n.cpu.usage || 0;
      stats.mem_used += n.memory.used || 0;
      stats.mem_total += n.memory.total || 0;
      stats.disk_used += (n.disk && n.disk.used) || 0;
      stats.disk_total += (n.disk && n.disk.total) || 0;
    }
    if (stats.online > 0) stats.cpu = cpuSum / stats.online;
    renderSummary(stats);
    $('empty').hidden = nodes.length > 0;

    const seen = new Set();
    nodes.forEach((node, index) => {
      seen.add(node.id);
      let refs = state.cards.get(node.id);
      if (!refs) {
        refs = createCard(node, index);
        state.cards.set(node.id, refs);
      }
      const sig = nodeSig(node);
      if (state.cardSig.get(node.id) === sig) return;
      state.cardSig.set(node.id, sig);
      updateCard(refs, node);
    });
    for (const [id, refs] of state.cards) {
      if (!seen.has(id)) {
        refs.el.remove();
        state.cards.delete(id);
        state.cardSig.delete(id);
      }
    }
    nodes.forEach((node, index) => {
      const refs = state.cards.get(node.id);
      if (refs && $('nodes').children[index] !== refs.el) {
        $('nodes').insertBefore(refs.el, $('nodes').children[index] || null);
      }
    });

    $('updated').textContent = `共 ${stats.total} 个节点，${stats.online} 个在线 · 数据每 ${state.interval} 秒上报`;
    document.title = 'ServerInfo · 服务器状态监控';
  }

  /* ------------------------------------------------------------------ */
  /* detail                                                              */
  /* ------------------------------------------------------------------ */

  function mergeDetailHistory(node) {
    const incoming = node.history || [];
    if (!state.detailHist.length) state.detailHist = incoming.slice();
    else {
      const last = state.detailHist[state.detailHist.length - 1].t;
      if (incoming.length && incoming[incoming.length - 1].t > last) {
        const add = incoming.filter((s) => s.t > last);
        if (add.length) state.detailHist = state.detailHist.concat(add).slice(-240);
      }
    }
    return state.detailHist;
  }

  function renderDetail() {
    const id = state.route.id;
    const node = state.byId.get(id);
    if (!node) {
      $('dHost').textContent = id;
      $('dChips').innerHTML = '<span class="chip off">节点不存在或尚未上报</span>';
      $('dSide').textContent = '';
      $('dCores').innerHTML = '<div class="no-data">等待节点数据…</div>';
      $('dCpuVal').textContent = '—';
      $('dCpuVal').dataset.v = '0';
      $('dMemVal').textContent = '—';
    $('dMemTotal').textContent = '—';
      $('dSwapVal').textContent = '—';
    $('dSwapTotal').textContent = '—';
      $('dCpuMeta').textContent = '';
      $('dCpuModel').textContent = '';
      $('dMemPct').textContent = '';
      $('dSwapPct').textContent = '';
      $('dNetNow').textContent = '';
      $('dDiskNow').textContent = '';
      $('dDisks').innerHTML = '';
      drawChart($('dDiskChart'), [], { max: 100, yFmt: (v) => `${Math.round(v)}%` });
      $('dMemStack').innerHTML = '';
      $('dMemLegend').innerHTML = '';
      $('dNetLegend').innerHTML = '';
      $('dInfo').innerHTML = '';
      $('dLoad').innerHTML = '';
      return;
    }
    const sig = nodeSig(node);
    if (state.detailSig === sig && !state.animateCharts) {
      return;
    }
    state.detailSig = sig;
    const hist = mergeDetailHistory(node);
    const chartAnim = state.animateCharts;
    state.animateCharts = false;

    $('dHost').textContent = shortHost(node.hostname || node.id);
    $('dHost').title = node.hostname || node.id;
    $('dChips').innerHTML = [
      node.online ? '<span class="chip ok">在线</span>' : '<span class="chip off">离线</span>',
      `<span class="chip">${esc(node.os_name || node.os || 'unknown')}</span>`,
      node.kernel ? `<span class="chip">${esc(node.kernel)}</span>` : '',
      `<span class="chip">${esc(node.arch || '')}</span>`,
      `<span class="chip">Agent ${esc(node.agent_version || '—')}</span>`,
    ].filter(Boolean).join('');
    $('dSide').innerHTML = `${node.online ? '实时' : `最后上报 ${ago(node.last_seen)}`} · 运行 ${fmtUptime(node.uptime)}`;

    // ---- CPU ----
    const cpu = node.cpu || {};
    tweenNumber($('dCpuVal'), cpu.usage, (v) => v.toFixed(1), 620);
    $('dCpuModel').textContent = shortModel(cpu.model) || '—';
    $('dCpuMeta').textContent = `${cpu.cores || '?'} 个逻辑处理器`;
    renderCores(cpu, hist);
    drawChart($('dCpuChart'), [{
      color: '#5b8cff', fill: true,
      points: hist.map((h) => ({ t: h.t, v: h.cpu })),
    }], { max: 100, ticks: 4, animate: chartAnim, yFmt: (v) => `${Math.round(v)}%` });

    // ---- memory ----
    const mem = node.memory || {};
    const memPct = Number(mem.percent) || 0;
    tweenNumber($('dMemVal'), mem.used, fmtBytes, 620);
    $('dMemTotal').textContent = fmtBytes(mem.total);
    $('dMemPct').textContent = fmtPct(memPct);
    const total = Number(mem.total) || 1;
    const cached = Number(mem.cached) || 0;
    const buffers = Number(mem.buffers) || 0;
    const used = Math.min(Number(mem.used) || 0, total);
    const free = Math.max(0, total - used - cached - buffers);
    const seg = (cls, v) => `<span class="${cls}" style="width:${clamp((v / total) * 100, 0, 100)}%"></span>`;
    $('dMemStack').innerHTML = seg('s-used', used) + seg('s-cached', cached) + seg('s-buffers', buffers) + seg('s-free', free);
    $('dMemLegend').innerHTML = [
      ['#2dd4bf', '已用', fmtBytes(used)],
      ['#1f7f78', '缓存', fmtBytes(cached)],
      ['#3f5f8a', '缓冲', fmtBytes(buffers)],
      ['#243040', '空闲', fmtBytes(free)],
    ].map(([c, k, v]) => `<span class="item"><i style="background:${c}"></i>${k} <b>${v}</b></span>`).join('');
    drawChart($('dMemChart'), [{
      color: '#2dd4bf', fill: true,
      points: hist.map((h) => ({ t: h.t, v: h.mem })),
    }], { max: 100, ticks: 4, animate: chartAnim, yFmt: (v) => `${Math.round(v)}%` });

    // ---- network ----
    const net = node.network || {};
    $('dNetNow').textContent = `↓ ${fmtRate(net.rx_rate)} · ↑ ${fmtRate(net.tx_rate)}`;
    $('dNetLegend').innerHTML = [
      ['#5b8cff', '下行', fmtRate(net.rx_rate)],
      ['#a78bfa', '上行', fmtRate(net.tx_rate)],
      ['#3b4657', '累计', `${fmtBytes(net.rx_bytes)} / ${fmtBytes(net.tx_bytes)}`],
    ].map(([c, k, v]) => `<span class="item"><i style="background:${c}"></i>${k} <b>${v}</b></span>`).join('');
    drawChart($('dNetChart'), [
      { color: '#5b8cff', fill: true, points: hist.map((h) => ({ t: h.t, v: h.rx })) },
      { color: '#a78bfa', fill: false, points: hist.map((h) => ({ t: h.t, v: h.tx })) },
    ], { ticks: 3, animate: chartAnim, yFmt: (v) => fmtRate(v) });

    // ---- disk (aggregate only; mount points are never exposed) ----
    const disk = node.disk || { total: 0, used: 0, percent: 0, count: 0 };
    $('dDiskNow').textContent = disk.total ? `${fmtBytes(disk.used)} / ${fmtBytes(disk.total)}` : '—';
    $('dDisks').innerHTML = disk.total ? `
      <div class="disk-total">
        <div class="disk-total-num">${fmtBytes(disk.used)}<small> / ${fmtBytes(disk.total)}</small></div>
        <div class="bar disk ${level(disk.percent)}"><i style="width:${clamp(disk.percent, 0, 100)}%"></i></div>
        <div class="disk-total-meta">使用率 ${fmtPct(disk.percent)}${disk.count ? ` · ${disk.count} 个分区合计` : ''}</div>
      </div>` : '<div class="no-data">无磁盘数据</div>';
    drawChart($('dDiskChart'), [{
      color: '#f5b942', fill: true,
      points: hist.map((h) => ({ t: h.t, v: h.disk })),
    }], { max: 100, ticks: 3, animate: chartAnim, yFmt: (v) => `${Math.round(v)}%` });

    // ---- swap ----
    const swap = node.swap || {};
    const swapPct = Number(swap.percent) || 0;
    $('dSwapPct').textContent = swap.total ? fmtPct(swapPct) : '未启用';
    if (swap.total) {
      tweenNumber($('dSwapVal'), swap.used, fmtBytes, 620);
      $('dSwapTotal').textContent = fmtBytes(swap.total);
    } else {
      cancelAnimationFrame($('dSwapVal')._raf);
      $('dSwapVal').textContent = '未启用';
      $('dSwapTotal').textContent = '';
    }
    $('dSwapBar').style.width = `${swap.total ? clamp(swapPct, 0, 100) : 0}%`;
    drawChart($('dSwapChart'), [{
      color: '#f87171', fill: true,
      points: hist.map((h) => ({ t: h.t, v: h.swap })),
    }], { max: 100, ticks: 2, animate: chartAnim, yFmt: (v) => `${Math.round(v)}%` });

    // ---- key/value panels ----
    const kv = (label, value, title) =>
      `<div class="kv-row"><dt>${label}</dt><dd title="${esc(title || value)}">${value}</dd></div>`;
    $('dInfo').innerHTML = [
      kv('节点 ID', esc(node.id)),
      kv('系统', esc(node.os_name || node.os || '—')),
      kv('内核', esc(node.kernel || '—')),
      kv('架构', esc(node.arch || '—')),
      kv('Agent', esc(node.agent_version || '—')),
      kv('首次接入', node.first_seen ? new Date(node.first_seen * 1000).toLocaleString('zh-CN') : '—'),
      kv('最后上报', ago(node.last_seen)),
    ].join('');
    $('dLoad').innerHTML = [
      kv('负载 1 分钟', node.load ? node.load.one.toFixed(2) : '不支持'),
      kv('负载 5 分钟', node.load ? node.load.five.toFixed(2) : '不支持'),
      kv('负载 15 分钟', node.load ? node.load.fifteen.toFixed(2) : '不支持'),
      kv('网络累计', `↓ ${fmtBytes(net.rx_bytes)} · ↑ ${fmtBytes(net.tx_bytes)}`),
      kv('采集间隔', `${state.interval} 秒`),
      kv('状态', node.online ? '在线' : '离线'),
    ].join('');

    document.title = `${shortHost(node.hostname || node.id)} · ServerInfo`;
  }

  function coreTile(index) {
    const el = document.createElement('div');
    el.className = 'core';
    el.style.setProperty('--i', String(index));
    el.innerHTML = `<div class="cbar"><i></i></div><div class="cfoot"><span>CPU ${index}</span><b>—</b></div>`;
    return el;
  }

  function renderCores(cpu, hist) {
    const wrap = $('dCores');
    const per = Array.isArray(cpu.per_core) ? cpu.per_core : [];
    if (!per.length) {
      wrap.innerHTML = '<div class="no-data">该 Agent 未上报每核数据（需要 v1.2.0+）</div>';
      state.coreTiles = [];
      return;
    }
    if (wrap.querySelector('.no-data')) wrap.innerHTML = '';
    while (wrap.children.length > per.length) wrap.removeChild(wrap.lastElementChild);
    while (wrap.children.length < per.length) wrap.appendChild(coreTile(wrap.children.length));
    for (let i = 0; i < per.length; i++) {
      const tile = wrap.children[i];
      const bar = tile.querySelector('.cbar');
      const fill = bar.querySelector('i');
      const value = clamp(per[i], 0, 100);
      fill.style.height = value > 0 ? `${Math.max(value, 2)}%` : '0%';
      bar.className = `cbar ${level(value)}`.trim();
      tile.querySelector('.cfoot b').textContent = fmtPctShort(value);
    }
    state.coreTiles = Array.from(wrap.children);
  }

  /* ------------------------------------------------------------------ */
  /* canvas charts                                                       */
  /* ------------------------------------------------------------------ */
  const GRID = '#1c2431';
  const AXIS = '#5d6a7c';
  const CHART_FONT = '10px ui-monospace, SFMono-Regular, Menlo, Consolas, monospace';

  function sizeCanvas(canvas) {
    const box = canvas.parentElement;
    const w = Math.max(80, Math.floor(box.clientWidth));
    const h = Math.max(40, Math.floor(box.clientHeight));
    const dpr = window.devicePixelRatio || 1;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);
    return { ctx, w, h };
  }

  function niceMax(v) {
    if (!isFinite(v) || v <= 0) return 1;
    const exp = Math.pow(10, Math.floor(Math.log10(v)));
    const f = v / exp;
    const n = f <= 1 ? 1 : f <= 2 ? 2 : f <= 5 ? 5 : 10;
    return n * exp;
  }

  function drawChart(canvas, series, opts = {}) {
    if (!canvas || !canvas.parentElement || canvas.parentElement.clientWidth === 0) return;
    const { ctx, w, h } = sizeCanvas(canvas);
    const padL = 40, padR = 8, padT = 8, padB = 18;
    const iw = w - padL - padR;
    const ih = h - padT - padB;
    const all = series.flatMap((s) => s.points.map((p) => Number(p.v) || 0));
    const hasData = all.length > 0;
    const max = opts.max != null ? opts.max : niceMax(Math.max(...all, 1));
    const yFmt = opts.yFmt || ((v) => `${Math.round(v)}`);
    const ticks = opts.ticks || 4;
    const stamps = series.find((x) => x.points.length > 1)?.points.map((p) => p.t) || [];

    const paint = (reveal) => {
      ctx.clearRect(0, 0, w, h);
      ctx.font = CHART_FONT;
      ctx.textBaseline = 'middle';

      // horizontal grid + y labels (zero label skipped to stay clean)
      for (let i = 0; i <= ticks; i++) {
        const v = (max / ticks) * i;
        const y = padT + ih - (i / ticks) * ih;
        ctx.strokeStyle = GRID;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(padL, Math.round(y) + 0.5);
        ctx.lineTo(padL + iw, Math.round(y) + 0.5);
        ctx.stroke();
        if (i === 0) continue;
        ctx.fillStyle = AXIS;
        ctx.textAlign = 'right';
        ctx.fillText(yFmt(v), padL - 6, y);
      }

      if (!hasData) {
        ctx.fillStyle = AXIS;
        ctx.textAlign = 'center';
        ctx.fillText('等待数据…', padL + iw / 2, padT + ih / 2);
        return;
      }

      if (stamps.length > 1) {
        ctx.fillStyle = AXIS;
        ctx.textBaseline = 'top';
        ctx.textAlign = 'left';
        ctx.fillText(clock(stamps[0]), padL, h - padB + 5);
        ctx.textAlign = 'right';
        ctx.fillText(clock(stamps[stamps.length - 1]), padL + iw, h - padB + 5);
      }

      ctx.save();
      if (reveal < 1) {
        ctx.beginPath();
        ctx.rect(0, 0, Math.max(1, w * reveal), h);
        ctx.clip();
      }

      for (const s of series) {
        const pts = s.points.filter((p) => isFinite(p.v));
        if (!pts.length) continue;
        const x = (i) => padL + (pts.length === 1 ? iw : (i / (pts.length - 1)) * iw);
        const y = (v) => padT + ih - (clamp(v, 0, max) / max) * ih;

        if (s.fill && pts.length > 1) {
          ctx.beginPath();
          ctx.moveTo(x(0), padT + ih);
          pts.forEach((p, i) => ctx.lineTo(x(i), y(p.v)));
          ctx.lineTo(x(pts.length - 1), padT + ih);
          ctx.closePath();
          ctx.fillStyle = `${s.color}1f`;
          ctx.fill();
        }
        ctx.beginPath();
        pts.forEach((p, i) => (i ? ctx.lineTo(x(i), y(p.v)) : ctx.moveTo(x(i), y(p.v))));
        ctx.strokeStyle = s.color;
        ctx.lineWidth = 1.6;
        ctx.lineJoin = 'round';
        ctx.stroke();

        const lastX = x(pts.length - 1);
        const lastY = y(pts[pts.length - 1].v);
        ctx.beginPath();
        ctx.arc(lastX, lastY, 2.2, 0, Math.PI * 2);
        ctx.fillStyle = s.color;
        ctx.fill();
      }
      ctx.restore();
    };

    cancelAnimationFrame(canvas._anim);
    if (opts.animate && !REDUCED) {
      const start = performance.now();
      const step = (now) => {
        const k = Math.min(1, (now - start) / 480);
        paint(1 - Math.pow(1 - k, 3));
        if (k < 1) canvas._anim = requestAnimationFrame(step);
      };
      paint(0);
      canvas._anim = requestAnimationFrame(step);
    } else {
      paint(1);
    }
  }

  function drawSpark(canvas, values, color) {
    if (!canvas) return;
    const w = canvas.clientWidth || 58;
    const h = canvas.clientHeight || 18;
    const dpr = window.devicePixelRatio || 1;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);
    const vals = (values || []).filter((v) => isFinite(v));
    if (vals.length < 2) return;
    const n = vals.length;
    const px = (i) => (i / (n - 1)) * w;
    const py = (v) => h - 1 - (clamp(v, 0, 100) / 100) * (h - 2);
    ctx.beginPath();
    vals.forEach((v, i) => (i ? ctx.lineTo(px(i), py(v)) : ctx.moveTo(px(i), py(v))));
    ctx.strokeStyle = color;
    ctx.lineWidth = 1.2;
    ctx.lineJoin = 'round';
    ctx.stroke();
  }

  /* ------------------------------------------------------------------ */
  /* admin                                                               */
  /* ------------------------------------------------------------------ */
  const adminModal = $('adminModal');

  function openAdmin() {
    if (!state.adminEnabled) {
      toast('服务端未启用管理 API', true);
      return;
    }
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

  function closeAdmin() {
    adminModal.hidden = true;
    document.body.style.overflow = '';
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
      tbody.innerHTML = tokens.length ? tokens.map((t) => `<tr data-id="${esc(t.id)}">
          <td>${esc(t.id)}</td>
          <td>${esc(t.label)}</td>
          <td>${t.nodes && t.nodes.length ? t.nodes.map(esc).join(', ') : '<span class="muted">未绑定</span>'}</td>
          <td class="num"><span class="row-actions">
            <button class="btn sm" data-act="reset" type="button">解绑</button>
            <button class="btn sm danger" data-act="revoke" type="button">吊销</button>
          </span></td></tr>`).join('')
        : '<tr><td colspan="4" class="muted">还没有密钥，先生成一个。</td></tr>';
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
    document.querySelectorAll('#snipTabs .tab').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.tab === tab);
    });
    $('snipValue').textContent = (state.snips && state.snips[tab]) || '—';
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

  function copyText(text) {
    const done = () => toast('已复制到剪贴板');
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done).catch(() => fallbackCopy(text, done));
      return;
    }
    fallbackCopy(text, done);
  }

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
      setTimeout(() => { node.hidden = true; }, 220);
    }, 2400);
  }

  /* ------------------------------------------------------------------ */
  /* wiring                                                              */
  /* ------------------------------------------------------------------ */
  function tick() {
    if (!state.lastUpdate) return;
    if (state.route.name === 'overview') {
      $('updated').textContent = `共 ${state.nodes.length} 个节点，${state.nodes.filter((n) => n.online).length} 个在线 · 数据每 ${state.interval} 秒上报`;
    } else {
      const node = state.byId.get(state.route.id);
      if (node) {
        $('dSide').innerHTML = `${node.online ? '实时' : '离线'} · 最后上报 ${ago(node.last_seen)} · 运行 ${fmtUptime(node.uptime)}`;
      }
      // charts use the full-resolution history; refresh it periodically while
      // the live metrics keep arriving at the report interval
      if (node && !document.hidden && Date.now() - state.lastFullFetch > 8000) {
        loadFullHistory(state.route.id);
      }
    }
  }

  function bind() {
    $('adminBtn').addEventListener('click', openAdmin);
    $('backBtn').addEventListener('click', goHome);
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
        if (!confirm(`解绑密钥 ${id} 的节点绑定？下次上报会绑定到新节点。`)) return;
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

    document.querySelectorAll('[data-close]').forEach((n) => {
      n.addEventListener('click', () => {
        if (!adminModal.hidden) closeAdmin();
      });
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && !adminModal.hidden) closeAdmin();
    });

    window.addEventListener('hashchange', applyRoute);
    let resizeTimer = null;
    window.addEventListener('resize', () => {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(() => {
        if (state.route.name === 'node') {
          state.detailSig = null;
          renderDetail();
        }
      }, 150);
    });
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && state.lastSnapshot) applySnapshot(state.lastSnapshot);
    });
  }

  async function loadMeta() {
    try {
      const meta = await api('/api/meta');
      state.adminEnabled = !!meta.admin_enabled;
      state.version = meta.version || state.version;
      state.interval = meta.interval || state.interval;
      $('ver').textContent = state.version || '—';
    } catch (_) { /* server may still be starting */ }
  }

  async function init() {
    $('year').textContent = new Date().getFullYear();
    bind();
    await loadMeta();
    try {
      applySnapshot(await api('/api/nodes'));
    } catch (_) { /* socket will deliver */ }
    applyRoute();
    connect();
    setInterval(tick, 1000);
  }

  init();
})();
