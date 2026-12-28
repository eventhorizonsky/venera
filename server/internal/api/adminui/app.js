/* ============================================================
 * Venera NAS · Admin Console (vanilla JS, zero dependencies)
 * ============================================================ */
(() => {
'use strict';

// ---------- tiny helpers ----------
const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));
const esc = (s) => String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const icon = (name, cls = '') => `<svg class="icon ${cls}" aria-hidden="true"><use href="#i-${name}"/></svg>`;
const debounce = (fn, ms = 300) => { let t; return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); }; };

function fmtBytes(b) {
  if (b == null) return '—';
  b = Number(b) || 0;
  if (b < 1024) return b + ' B';
  const u = ['KB', 'MB', 'GB', 'TB', 'PB'];
  let i = -1;
  do { b /= 1024; i++; } while (b >= 1024 && i < u.length - 1);
  return b.toFixed(b >= 100 ? 0 : b >= 10 ? 1 : 2) + ' ' + u[i];
}
const fmtNum = (n) => (Number(n) || 0).toLocaleString('zh-CN');
function fmtTime(v) {
  if (!v) return '—';
  const d = new Date(v);
  if (isNaN(d.getTime())) return '—';
  return d.toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
}
function fmtShort(v) {
  if (!v) return '—';
  const d = new Date(v);
  if (isNaN(d.getTime())) return '—';
  const now = new Date();
  const sameYear = d.getFullYear() === now.getFullYear();
  return (sameYear ? '' : d.getFullYear() + '/') + String(d.getMonth() + 1).padStart(2, '0') + '/' + String(d.getDate()).padStart(2, '0') + ' ' + String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
}
function fmtAgo(v) {
  if (!v) return '—';
  const t = new Date(v).getTime();
  if (isNaN(t)) return '—';
  const sec = Math.floor((Date.now() - t) / 1000);
  if (sec < 10) return '刚刚';
  if (sec < 60) return sec + ' 秒前';
  if (sec < 3600) return Math.floor(sec / 60) + ' 分钟前';
  if (sec < 86400) return Math.floor(sec / 3600) + ' 小时前';
  if (sec < 86400 * 30) return Math.floor(sec / 86400) + ' 天前';
  return fmtShort(v);
}
function fmtDur(sec) {
  sec = Math.max(0, Math.floor(sec));
  const d = Math.floor(sec / 86400), h = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  if (d > 0) return d + ' 天 ' + h + ' 小时';
  if (h > 0) return h + ' 小时 ' + m + ' 分';
  if (m > 0) return m + ' 分 ' + s + ' 秒';
  return s + ' 秒';
}
function fmtSpeed(bps) {
  bps = Number(bps) || 0;
  if (bps <= 0) return '0 B/s';
  if (bps < 1024) return Math.round(bps) + ' B/s';
  if (bps < 1024 * 1024) return (bps / 1024).toFixed(1) + ' KB/s';
  return (bps / 1024 / 1024).toFixed(2) + ' MB/s';
}
const pct = (p) => Math.max(0, Math.min(100, Math.round((Number(p) || 0) * 100)));
const sum = (arr, fn) => arr.reduce((a, x) => a + (Number(fn ? fn(x) : x) || 0), 0);
const originLabel = (o) => ({ manual: '手动', 'favorite-sync': '收藏自动同步', 'favorite-backfill': '收藏补录' }[o] || o || '未知');

const STATUS = {
  running: { label: '下载中', cls: 'run' },
  pending: { label: '等待中', cls: 'info' },
  paused: { label: '已暂停', cls: 'purple' },
  done: { label: '已完成', cls: 'ok' },
  failed: { label: '失败', cls: 'err' },
  cancelled: { label: '已取消', cls: 'warn' },
};
function jobBadge(j) {
  let s = STATUS[j.status] || { label: j.status, cls: '' };
  if (j.status === 'pending' && j.nextRetryAt) s = { label: '退避重试', cls: 'warn' };
  return `<span class="badge ${s.cls}"><span class="dot"></span>${esc(s.label)}</span>`;
}
const ROLE_LABEL = { admin: '管理员', viewer: '只读成员' };

// ---------- state ----------
const state = {
  status: null,
  session: null,
  route: { name: 'overview', params: {} },
  seq: 0,
  live: {},
  sse: null,
  sseState: 'connecting',
  jobs: null,
  jobFilters: { status: '', q: '', source: '', origin: '', sort: '', limit: 25, offset: 0 },
  jobSel: new Set(),
  jobDrawerId: null,
  library: { q: '', source: '', sort: 'updated', view: 'grid', limit: 24, offset: 0, data: null },
  libraryData: null,
  overview: null,
  sources: null,
  sourceQuery: '',
  clients: null,
  maintenance: null,
  accounts: { tab: 'users', users: null, sessions: null, currentSessionId: '' },
  audit: { action: '', username: '', limit: 50, offset: 0, data: null },
  settings: null,
  timers: [],
  refreshTimer: null,
  sourcesCache: null,
  modal: null,
  confirmResolve: null,
};

const view = $('#view');
const drawerRoot = $('#drawer-root');
const modalRoot = $('#modal-root');
const toastRoot = $('#toast-root');

// ---------- toast ----------
function toast(msg, type = 'info', ms = 3800) {
  const el = document.createElement('div');
  el.className = 'toast ' + type;
  const ic = { ok: 'check-circle', err: 'alert', warn: 'alert', info: 'info' }[type] || 'info';
  el.innerHTML = `${icon(ic)}<div class="grow">${esc(msg)}</div><button aria-label="关闭">${icon('x', 'sm')}</button>`;
  const close = () => { el.classList.add('leaving'); setTimeout(() => el.remove(), 220); };
  el.querySelector('button').addEventListener('click', close);
  toastRoot.appendChild(el);
  if (ms > 0) setTimeout(close, ms);
}

// ---------- API ----------
class ApiError extends Error {
  constructor(message, status, data) { super(message); this.status = status; this.data = data; }
}
async function api(path, opts = {}) {
  const method = opts.method || 'GET';
  const headers = Object.assign({}, opts.headers || {});
  let body = opts.body;
  if (body !== undefined && body !== null && !(body instanceof FormData) && typeof body !== 'string') {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  } else if (typeof body === 'string' && !headers['Content-Type']) {
    headers['Content-Type'] = 'application/json';
  }
  if (method !== 'GET' && state.session && state.session.csrfToken) headers['X-CSRF-Token'] = state.session.csrfToken;
  let res;
  try {
    res = await fetch(path, { method, headers, body, credentials: 'same-origin', signal: opts.signal });
  } catch (e) {
    if (e && e.name === 'AbortError') throw e;
    throw new ApiError('无法连接服务器，请检查网络或服务状态', 0, null);
  }
  const ct = res.headers.get('content-type') || '';
  let data = null;
  if (ct.includes('application/json')) { try { data = await res.json(); } catch (_) { data = null; } }
  else { try { data = await res.text(); } catch (_) { data = ''; } }
  if (res.status === 401 && !opts.noAuthRedirect) {
    onSessionExpired();
    throw new ApiError((data && data.error) || '登录已过期，请重新登录', 401, data);
  }
  if (!res.ok) {
    const msg = (data && data.error) || (typeof data === 'string' && data.slice(0, 200)) || `请求失败（HTTP ${res.status}）`;
    throw new ApiError(msg, res.status, data);
  }
  return data;
}

// ---------- theme ----------
function applyTheme(t) {
  document.documentElement.dataset.theme = t;
  localStorage.setItem('venera_theme', t);
  const use = $('#theme-btn use');
  if (use) use.setAttribute('href', t === 'dark' ? '#i-sun' : '#i-moon');
}
function initTheme() {
  let t = localStorage.getItem('venera_theme');
  if (!t) t = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  applyTheme(t);
}

// ---------- overlays ----------
function closeDrawer() {
  drawerRoot.innerHTML = '';
  state.jobDrawerId = null;
  document.body.style.overflow = '';
}
function openDrawer(html, onMount) {
  drawerRoot.innerHTML = `<div class="drawer-backdrop" data-drawer-backdrop><aside class="drawer-panel" role="dialog" aria-modal="true">${html}</aside></div>`;
  document.body.style.overflow = 'hidden';
  const bd = drawerRoot.firstElementChild;
  bd.addEventListener('click', (e) => {
    if (e.target === bd || e.target.closest('[data-close-drawer]')) closeDrawer();
  });
  if (onMount) onMount(bd);
}
function closeModal(result) {
  modalRoot.innerHTML = '';
  state.modal = null;
  if (state.confirmResolve) { const r = state.confirmResolve; state.confirmResolve = null; r(result === true); }
  document.body.style.overflow = state.jobDrawerId ? 'hidden' : '';
}
function openModal({ title, body, footer = '', wide = '', xl = '', onMount, closable = true }) {
  modalRoot.innerHTML = `<div class="modal-backdrop" data-modal-backdrop>
    <div class="modal-card ${wide ? 'wide' : ''} ${xl ? 'xl' : ''}" role="dialog" aria-modal="true" aria-label="${esc(title)}">
      <div class="modal-head"><h3>${esc(title)}</h3><span class="spacer"></span>${closable ? `<button class="icon-btn" data-close-modal aria-label="关闭">${icon('x')}</button>` : ''}</div>
      <div class="modal-body">${body}</div>
      ${footer ? `<div class="modal-foot">${footer}</div>` : ''}
    </div></div>`;
  const bd = modalRoot.firstElementChild;
  bd.addEventListener('click', (e) => {
    if (e.target === bd || (e.target.closest('[data-close-modal]'))) { if (closable) closeModal(false); }
  });
  if (onMount) onMount(bd);
}
function confirmDialog({ title = '请确认', message = '', confirmText = '确认', cancelText = '取消', danger = false }) {
  return new Promise((resolve) => {
    state.confirmResolve = resolve;
    openModal({
      title,
      body: `<div class="alert ${danger ? 'err' : 'info'}">${icon(danger ? 'alert' : 'info')}<div>${esc(message).replace(/\n/g, '<br>')}</div></div>`,
      footer: `<button class="btn ghost" data-modal-cancel>${esc(cancelText)}</button><button class="btn ${danger ? 'danger-solid' : 'primary'}" data-modal-confirm>${esc(confirmText)}</button>`,
      onMount(bd) {
        bd.querySelector('[data-modal-cancel]').addEventListener('click', () => closeModal(false));
        bd.querySelector('[data-modal-confirm]').addEventListener('click', () => closeModal(true));
      },
    });
  });
}

// ---------- SSE ----------
function setConn(kind) {
  state.sseState = kind;
  const pill = $('#conn-pill'), text = $('#conn-text');
  if (!pill) return;
  pill.classList.remove('online', 'offline');
  if (kind === 'online') { pill.classList.add('online'); text.textContent = '实时连接正常'; }
  else if (kind === 'offline') { pill.classList.add('offline'); text.textContent = '实时连接断开，重连中…'; }
  else { text.textContent = '实时连接中…'; }
}
const scheduleJobsRefresh = debounce(async () => {
  if (!state.session) return;
  if (state.route.name === 'jobs') { await loadJobs(state.seq, { silent: true }); }
  else if (state.route.name === 'overview') { await loadOverview(state.seq, { silent: true }); }
  if (state.jobDrawerId) refreshJobDrawer();
}, 700);

function connectSSE() {
  if (state.sse) { try { state.sse.close(); } catch (_) {} state.sse = null; }
  if (!state.session) return;
  setConn('connecting');
  let es;
  try { es = new EventSource('/api/v1/jobs/events'); } catch (_) { setConn('offline'); return; }
  state.sse = es;
  es.addEventListener('live', (ev) => {
    try {
      const frame = JSON.parse(ev.data || '[]');
      const map = {};
      for (const l of frame) map[l.jobId] = l;
      state.live = map;
      setConn('online');
      updateLiveDOM();
    } catch (_) {}
  });
  es.addEventListener('jobs', () => { setConn('online'); scheduleJobsRefresh(); });
  es.onopen = () => setConn('online');
  es.onerror = () => {
    if (state.sse !== es) return;
    setConn('offline');
    try { es.close(); } catch (_) {}
    state.sse = null;
    setTimeout(() => { if (state.session && !state.sse) connectSSE(); }, 5000);
  };
}
function updateLiveDOM() {
  const live = Object.values(state.live || {});
  const running = live.filter((l) => l.status === 'running');
  const totalSpeed = sum(running, (l) => l.speedBps);
  const sp = $('#live-speed'), chip = $('#live-chip');
  if (sp) sp.textContent = fmtSpeed(totalSpeed);
  if (chip) chip.classList.toggle('busy', totalSpeed > 0);
  const badge = $('#nav-jobs-badge');
  if (badge) {
    const n = running.length;
    badge.hidden = n === 0;
    badge.textContent = String(n);
    badge.classList.toggle('info', true);
  }
  // jobs table rows
  for (const tr of $$('#view tr[data-job-id]')) {
    const l = state.live[Number(tr.dataset.jobId)];
    if (!l) continue;
    const p = pct(l.progress);
    const bar = tr.querySelector('.js-bar'); if (bar) bar.style.width = p + '%';
    const pe = tr.querySelector('.js-pct'); if (pe) pe.textContent = p + '%';
    const pg = tr.querySelector('.js-pages');
    if (pg) pg.textContent = l.imageTotal > 0 ? `${l.imageDone}/${l.imageTotal} 页` : (l.message || '');
    const s = tr.querySelector('.js-speed'); if (s) s.textContent = l.speedBps > 0 ? ' · ' + fmtSpeed(l.speedBps) : '';
    const m = tr.querySelector('.js-msg'); if (m && l.message) m.textContent = l.message;
  }
  // overview live list
  const box = $('#live-downloads');
  if (box) box.innerHTML = renderLiveList(running);
  const liveCount = $('#live-count');
  if (liveCount) liveCount.textContent = `${running.length} 个运行中`;
  // drawer live
  const dbar = $('#drawer-live-bar'), dmeta = $('#drawer-live-meta');
  if (state.jobDrawerId && state.live[state.jobDrawerId]) {
    const l = state.live[state.jobDrawerId];
    if (dbar) dbar.style.width = pct(l.progress) + '%';
    if (dmeta) dmeta.textContent = `${pct(l.progress)}% · ${l.imageDone || 0}/${l.imageTotal || 0} 页 · ${fmtSpeed(l.speedBps)}`;
  }
}
function renderLiveList(list) {
  if (!list || !list.length) {
    return `<div class="empty">${icon('activity')}<strong>当前没有运行中的下载</strong><p>队列空闲时这里保持安静；有新任务时会实时显示进度、页数与速度。</p></div>`;
  }
  return `<div class="live-list">` + list.map((l) => {
    const p = pct(l.progress);
    return `<div class="live-item">
      <div class="li-head"><span class="dot-pulse"></span><span class="li-title">${esc(l.chapterTitle || l.message || '下载中')}</span><span class="badge accent">第 ${l.chapterIndex || 0}/${l.chapterTotal || 0} 章</span></div>
      <div class="progress striped"><i style="width:${p}%"></i></div>
      <div class="li-meta"><span class="truncate">${esc(l.source || '')} · ${esc(l.comicId || '')}${l.imageTotal ? ` · ${l.imageDone}/${l.imageTotal} 页` : ''}</span><span>${fmtSpeed(l.speedBps)} · ${p}%</span></div>
    </div>`;
  }).join('') + `</div>`;
}

// ---------- countdown ticks ----------
function tickCountdowns() {
  const now = Date.now();
  for (const el of $$('[data-retry-at]')) {
    const t = new Date(el.dataset.retryAt).getTime();
    if (isNaN(t)) continue;
    const rem = Math.ceil((t - now) / 1000);
    const txt = el.querySelector('.js-retry-text') || el;
    if (rem <= 0) txt.textContent = '即将重试';
    else if (rem < 60) txt.textContent = rem + ' 秒后重试';
    else if (rem < 3600) txt.textContent = Math.floor(rem / 60) + ' 分 ' + (rem % 60) + ' 秒后重试';
    else txt.textContent = fmtDur(rem) + '后重试';
  }
}

// ---------- login ----------
function renderLogin(status) {
  const card = $('#login-card');
  const version = status.version || '__VERSION__';
  $('#login-version').textContent = version;
  if (status.setupRequired) {
    card.innerHTML = `
      <div class="login-badge">${icon('shield', 'sm')}首次初始化</div>
      <h2>创建管理员账号</h2>
      <p class="sub">这是全新实例。创建一个管理员账号来管理下载、漫画库与登录会话。</p>
      <form id="setup-form" novalidate>
        <div class="field"><label for="su-user">管理员用户名</label><input id="su-user" type="text" autocomplete="username" placeholder="例如 admin" required minlength="3" maxlength="32"></div>
        <div class="field"><label for="su-pass">密码</label>
          <div class="pw-wrap"><input id="su-pass" type="password" autocomplete="new-password" placeholder="至少 8 位，包含字母和数字" required><button type="button" class="pw-toggle" data-pw="su-pass" aria-label="显示密码">${icon('eye')}</button></div>
          <div class="hint">密码只保存 PBKDF2-HMAC-SHA256 哈希；登录会话持久化在服务端。</div></div>
        <div class="field"><label for="su-pass2">确认密码</label><input id="su-pass2" type="password" autocomplete="new-password" placeholder="再次输入密码" required></div>
        ${status.bootstrapRequired ? `<div class="field"><label for="su-boot">引导令牌</label><input id="su-boot" type="password" autocomplete="off" placeholder="服务端配置的 VENERA_TOKEN" required><div class="hint">当前实例配置了静态 API Token，初始化需要验证它以确认你是所有者。</div></div>` : `<div class="hint" style="margin-bottom:12px">${icon('info', 'sm')} 未配置 VENERA_TOKEN 时，首次初始化仅允许从局域网或本机发起。</div>`}
        <div id="login-error" class="alert err" hidden></div>
        <button class="btn primary" type="submit">创建并进入控制台</button>
      </form>
      <div class="login-foot">Venera NAS ${esc(version)} · 初始化完成后即可用 App 的静态 Token 或此账号访问</div>`;
    $('#setup-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const btn = e.target.querySelector('button[type=submit]');
      const errBox = $('#login-error');
      errBox.hidden = true;
      const username = $('#su-user').value.trim(), password = $('#su-pass').value, password2 = $('#su-pass2').value;
      if (password !== password2) { errBox.textContent = '两次输入的密码不一致'; errBox.hidden = false; return; }
      btn.disabled = true; btn.innerHTML = `<span class="spinner"></span> 正在创建…`;
      try {
        const r = await api('/api/v1/auth/setup', { method: 'POST', body: { username, password, bootstrapToken: status.bootstrapRequired ? $('#su-boot').value : '' }, noAuthRedirect: true });
        await onLoggedIn(r, true);
      } catch (err) {
        errBox.textContent = err.message; errBox.hidden = false;
        btn.disabled = false; btn.textContent = '创建并进入控制台';
      }
    });
  } else {
    card.innerHTML = `
      <div class="login-badge">${icon('lock', 'sm')}安全登录</div>
      <h2>欢迎回来</h2>
      <p class="sub">登录 Venera NAS 控制台，查看并管理你的下载队列与漫画库。</p>
      <form id="login-form" novalidate>
        <div class="field"><label for="lg-user">用户名</label><input id="lg-user" type="text" autocomplete="username" placeholder="管理员或成员用户名" required></div>
        <div class="field"><label for="lg-pass">密码</label>
          <div class="pw-wrap"><input id="lg-pass" type="password" autocomplete="current-password" placeholder="输入密码" required><button type="button" class="pw-toggle" data-pw="lg-pass" aria-label="显示密码">${icon('eye')}</button></div></div>
        <div class="row between" style="margin: 4px 0 14px">
          <label class="row" style="gap:7px;cursor:pointer;font-size:13px;color:var(--text-2)"><input type="checkbox" id="lg-remember" checked> 记住登录（${Number(status.rememberDays) || 30} 天）</label>
        </div>
        <div id="login-error" class="alert err" hidden></div>
        <button class="btn primary" type="submit">登录控制台</button>
      </form>
      <div class="login-foot">Venera NAS ${esc(version)} · 会话持久化，重启服务后仍保持登录</div>`;
    $('#login-form').addEventListener('submit', async (e) => {
      e.preventDefault();
      const btn = e.target.querySelector('button[type=submit]');
      const errBox = $('#login-error');
      errBox.hidden = true;
      btn.disabled = true; btn.innerHTML = `<span class="spinner"></span> 正在验证…`;
      try {
        const r = await api('/api/v1/auth/login', { method: 'POST', body: { username: $('#lg-user').value.trim(), password: $('#lg-pass').value, remember: $('#lg-remember').checked }, noAuthRedirect: true });
        await onLoggedIn(r, false);
      } catch (err) {
        errBox.textContent = err.message; errBox.hidden = false;
        btn.disabled = false; btn.textContent = '登录控制台';
      }
    });
  }
  $$('.pw-toggle', card).forEach((b) => b.addEventListener('click', () => {
    const inp = document.getElementById(b.dataset.pw);
    if (!inp) return;
    inp.type = inp.type === 'password' ? 'text' : 'password';
    b.innerHTML = icon(inp.type === 'password' ? 'eye' : 'eye-off');
  }));
}

function showLogin(status) {
  state.status = status;
  $('#app-shell').hidden = true;
  $('#login-view').hidden = false;
  closeDrawer(); closeModal();
  renderLogin(status);
}

async function onLoggedIn(r, isSetup) {
  state.session = { user: r.user, csrfToken: r.csrfToken, kind: 'session', role: r.user.role, username: r.user.username, expiresAt: r.expiresAt };
  $('#login-view').hidden = true;
  $('#app-shell').hidden = false;
  fillUserCard();
  if (isSetup) toast('初始化完成，欢迎使用 Venera NAS', 'ok');
  else toast('登录成功', 'ok');
  connectSSE();
  const h = location.hash;
  if (!h || h === '#' || h === '#/') location.hash = '#/overview';
  else await route();
}

function fillUserCard() {
  const u = state.session && state.session.user;
  if (!u) return;
  $('#user-name').textContent = u.username;
  $('#user-role').textContent = ROLE_LABEL[u.role] || u.role;
  $('#user-avatar').textContent = (u.username || 'V').slice(0, 1);
}

function onSessionExpired() {
  if (!state.session) return;
  state.session = null;
  if (state.sse) { try { state.sse.close(); } catch (_) {} state.sse = null; }
  state.live = {};
  showLogin({ setupRequired: false, version: state.status && state.status.version });
  toast('会话已过期，请重新登录', 'warn');
}

async function logout() {
  try { await api('/api/v1/auth/logout', { method: 'POST', body: {}, noAuthRedirect: true }); } catch (_) {}
  state.session = null;
  if (state.sse) { try { state.sse.close(); } catch (_) {} state.sse = null; }
  showLogin({ setupRequired: false, version: state.status && state.status.version });
}

// ---------- routing ----------
const ROUTES = {
  overview: { title: '总览', sub: '下载引擎与媒体库的实时状态', load: loadOverview },
  jobs: { title: '下载队列', sub: '自动续传、退避重试与任务控制', load: loadJobs },
  library: { title: '漫画库', sub: '已缓存到 NAS 的漫画与章节', load: loadLibrary },
  sources: { title: '数据源', sub: '已安装的漫画源与登录态', load: loadSources },
  clients: { title: '同步设备', sub: '通过 W2 协议连接的客户端', load: loadClients },
  maintenance: { title: '维护工具', sub: '数据修复、补全与缓存整理', load: loadMaintenance },
  accounts: { title: '账号与会话', sub: '持久化登录账号、会话与权限', load: loadAccounts },
  audit: { title: '审计日志', sub: '登录、管理与任务操作记录', load: loadAudit },
  settings: { title: '系统设置', sub: '运行时下载策略与系统信息', load: loadSettings },
};
function parseHash() {
  const raw = location.hash.replace(/^#\/?/, '');
  const [path, qs] = raw.split('?');
  const params = {};
  new URLSearchParams(qs || '').forEach((v, k) => { params[k] = v; });
  return { name: path || 'overview', params };
}
function navigate(name, params = {}) {
  const qs = new URLSearchParams();
  Object.entries(params).forEach(([k, v]) => { if (v !== undefined && v !== null && v !== '') qs.set(k, v); });
  const target = '#/' + name + (qs.toString() ? '?' + qs.toString() : '');
  if (location.hash === target) route(); else location.hash = target;
}
async function route() {
  if (!state.session) return;
  const { name, params } = parseHash();
  const r = ROUTES[name] || ROUTES.overview;
  state.route = { name: ROUTES[name] ? name : 'overview', params };
  state.seq++;
  const seq = state.seq;
  clearPageTimers();
  closeDrawer();
  closeModal();
  $('#app-shell').classList.remove('nav-open');
  $$('#nav .nav-item').forEach((a) => a.classList.toggle('active', a.dataset.route === state.route.name));
  $('#page-title').textContent = r.title;
  $('#page-subtitle').textContent = r.sub;
  try { await r.load(seq, params); } catch (e) { if (seq === state.seq) renderPageError(e); }
  window.scrollTo({ top: 0 });
}
function clearPageTimers() { state.timers.forEach((t) => clearInterval(t)); state.timers = []; }
function addTimer(fn, ms) { const t = setInterval(fn, ms); state.timers.push(t); return t; }

function renderPageError(e) {
  view.innerHTML = `<div class="card card-pad"><div class="empty">${icon('alert')}<strong>加载失败</strong><p>${esc(e.message || String(e))}</p><button class="btn primary mt-8" data-action="retry-page">${icon('refresh')}重试</button></div></div>`;
  bindView({ click: (action) => { if (action === 'retry-page') route(); } });
}

function bindView(h) {
  const v = view;
  v.onclick = (e) => {
    const el = e.target.closest('[data-action]');
    if (!el || !v.contains(el)) return;
    if (h.click) h.click(el.dataset.action, el, e);
  };
  v.onchange = (e) => {
    const el = e.target.closest('[data-change]');
    if (!el) return;
    if (h.change) h.change(el.dataset.change, el, e);
  };
  v.onsubmit = (e) => {
    const form = e.target.closest('form[data-submit]');
    if (!form) return;
    e.preventDefault();
    if (h.submit) h.submit(form.dataset.submit, form, e);
  };
  v.oninput = (e) => {
    const el = e.target.closest('[data-input]');
    if (!el) return;
    if (h.input) h.input(el.dataset.input, el, e);
  };
}

function loadingBlock(text = '加载中…') {
  return `<div class="card"><div class="loading-block"><span class="spinner"></span>${esc(text)}</div></div>`;
}
function emptyBlock(ic, title, desc) {
  return `<div class="empty">${icon(ic || 'info')}<strong>${esc(title || '暂无数据')}</strong><p>${esc(desc || '')}</p></div>`;
}

// ============================================================
// 总览
// ============================================================
async function loadOverview(seq, opts = {}) {
  if (!opts.silent) view.innerHTML = `<div class="kpi-grid">${Array(8).fill('<div class="skeleton sk-kpi"></div>').join('')}</div>`;
  const d = await api('/api/v1/admin/overview');
  if (seq !== state.seq) return;
  state.overview = d;
  // SSE 未连接时，用快照填充实时列表
  if (!state.sse || state.sseState !== 'online') {
    const m = {};
    (d.live || []).forEach((l) => { m[l.jobId] = l; });
    state.live = m;
  }
  renderOverview(d);
  updateLiveDOM();
}
function renderOverview(d) {
  const s = d.stats || {}, j = d.jobs || {}, sys = d.system || {};
  const active = (j.pending || 0) - (j.scheduled || 0);
  const liveRunning = Object.values(state.live || {}).filter((l) => l.status === 'running');
  const speed = sum(liveRunning, (l) => l.speedBps);
  const kpi = (label, value, unit, sub, ic, cls, route, params) => `
    <div class="kpi ${route ? 'card-hover' : ''}" ${route ? `data-action="goto" data-route="${route}" data-params="${esc(JSON.stringify(params || {}))}" style="cursor:pointer"` : ''}>
      <div class="kpi-top"><span class="kpi-label">${esc(label)}</span><span class="kpi-icon ${cls || ''}">${icon(ic)}</span></div>
      <div class="kpi-value">${value}${unit ? `<small>${esc(unit)}</small>` : ''}</div>
      <div class="kpi-sub">${sub}</div>
    </div>`;
  const totalJobs = j.total || 0;
  const finished = (j.done || 0) + (j.failed || 0) + (j.cancelled || 0);
  const successRate = (j.done || 0) + (j.failed || 0) > 0 ? Math.round((j.done || 0) * 100 / ((j.done || 0) + (j.failed || 0))) : null;

  const kpis = [
    kpi('库内漫画', fmtNum(s.libraryComics), '本', `共 ${fmtNum(s.libraryChapters)} 章 · ${fmtNum(s.libraryPages)} 页`, 'book', '', 'library', {}),
    kpi('存储占用', fmtBytes(s.libraryBytes), '', `数据库 ${fmtBytes(sys.dbBytes)} · 断点 ${fmtBytes(sys.partialsBytes)}`, 'hard-drive', 'info', 'library', {}),
    kpi('正在下载', fmtNum(j.running || 0), '个', `队列中还有 ${fmtNum(active)} 个等待执行`, 'download', '', 'jobs', { status: 'running' }),
    kpi('退避等待', fmtNum(j.scheduled || 0), '个', d.nextRetryAt ? `下次重试 ${fmtShort(d.nextRetryAt)}` : '暂无退避中的任务', 'clock', 'warn', 'jobs', { status: 'scheduled' }),
    kpi('失败任务', fmtNum(j.failed || 0), '个', `已暂停 ${fmtNum(j.paused || 0)} · 已取消 ${fmtNum(j.cancelled || 0)}`, 'alert', (j.failed || 0) > 0 ? 'err' : '', 'jobs', { status: 'failed' }),
    kpi('已完成', fmtNum(j.done || 0), '个', successRate == null ? `累计任务 ${fmtNum(totalJobs)} 个` : `成功率 ${successRate}% · 累计 ${fmtNum(totalJobs)} 个`, 'check-circle', 'ok', 'jobs', { status: 'done' }),
    kpi('实时速度', fmtSpeed(speed), '', `${liveRunning.length} 个任务正在传输${speed > 0 ? ' · ' + fmtBytes(speed * 60) + '/分' : ''}`, 'activity', 'ok'),
    kpi('收藏与设备', fmtNum(s.favoriteItems), '项', `${fmtNum(s.favoriteFolders)} 个收藏夹 · ${fmtNum(s.clientCount)} 台同步设备`, 'devices', 'info', 'clients', {}),
  ].join('');

  const dist = [
    ['run', '运行中', j.running || 0], ['pending', '排队中', active], ['sched', '退避等待', j.scheduled || 0],
    ['paused', '已暂停', j.paused || 0], ['done', '已完成', j.done || 0], ['failed', '失败', j.failed || 0],
  ];
  const distTotal = sum(dist, (x) => x[2]) || 1;
  const distBar = dist.map(([k, _, n]) => n > 0 ? `<span class="${k}" style="width:${(n * 100 / distTotal).toFixed(2)}%" title="${esc(n)}"></span>` : '').join('');
  const legend = dist.map(([k, label, n]) => `<div class="item" data-action="goto" data-route="jobs" data-params="${esc(JSON.stringify(k === 'run' ? { status: 'running' } : k === 'pending' ? { status: 'ready' } : k === 'sched' ? { status: 'scheduled' } : k === 'paused' ? { status: 'paused' } : k === 'done' ? { status: 'done' } : { status: 'failed' }))}"><span class="sw" style="background:var(--${k === 'run' ? 'accent' : k === 'pending' ? 'info' : k === 'sched' ? 'warn' : k === 'paused' ? 'purple' : k === 'done' ? 'ok' : 'err'})"></span>${label}<b>${fmtNum(n)}</b></div>`).join('');

  const recentJobs = (d.recentJobs || []).map((job) => `
    <tr class="clickable" data-action="open-job" data-id="${job.id}">
      <td><div class="table-title truncate" style="max-width:260px">${esc(job.title || job.comicId)}</div><div class="table-sub">#${job.id} · ${esc(job.source)} · ${esc(originLabel(job.origin))}</div></td>
      <td>${jobBadge(job)}</td>
      <td style="min-width:120px"><div class="meter-row"><div class="progress sm grow"><i style="width:${pct(job.progress)}%"></i></div><span class="muted small mono">${pct(job.progress)}%</span></div></td>
      <td class="muted small nowrap">${fmtAgo(job.updatedAt)}</td>
    </tr>`).join('');

  const auditIcon = (a) => {
    if (a.status === 'fail') return ['alert', 'err'];
    if (a.action && a.action.startsWith('auth.')) return ['shield', 'ok'];
    if (a.action && a.action.startsWith('job')) return ['download', ''];
    return ['activity', ''];
  };
  const recentAudit = (d.recentAudit || []).map((a) => {
    const [ic, cls] = auditIcon(a);
    return `<div class="activity-item"><span class="ai-icon ${cls}">${icon(ic, 'sm')}</span><div class="ai-body"><div class="ai-title">${esc(auditLabel(a))}</div><div class="ai-meta"><span>${esc(a.username || '系统')}</span><span>${fmtAgo(a.at)}</span>${a.status === 'fail' ? '<span style="color:var(--err)">失败</span>' : ''}</div></div></div>`;
  }).join('');

  view.innerHTML = `
    <div class="hero-row">
      <div class="hero-title"><h2>运行概览</h2><p>下载引擎正在自动守护队列 · 数据更新于 ${esc(fmtTime(new Date()))}</p></div>
      <div class="quick-actions">
        ${(j.failed || 0) > 0 ? `<button class="btn soft" data-action="retry-failed-quick">${icon('retry')}重试失败（${j.failed}）</button>` : ''}
        <button class="btn" data-action="goto" data-route="maintenance">${icon('wrench')}维护工具</button>
        <button class="btn" data-action="refresh-page">${icon('refresh')}刷新</button>
      </div>
    </div>
    <div class="kpi-grid">${kpis}</div>
    <div class="dash-grid mt-24">
      <div class="dash-col">
        <div class="card">
          <div class="card-head"><div><h3 class="card-title"><span class="dot-pulse"></span>实时下载</h3><p class="card-sub">来自 SSE 的实时进度 · 每 200ms 合并推送</p></div><span class="spacer"></span><span class="badge accent" id="live-count">${liveRunning.length} 个运行中</span></div>
          <div class="card-body" id="live-downloads">${renderLiveList(liveRunning)}</div>
        </div>
        <div class="card">
          <div class="card-head"><div><h3 class="card-title">${icon('clock')}最近任务</h3><p class="card-sub">按最近更新时间排序</p></div><span class="spacer"></span><a href="#/jobs" class="btn ghost sm">全部任务 ${icon('chevron-right', 'sm')}</a></div>
          <div class="card-body" style="padding-top:12px">
            ${recentJobs ? `<div class="table-wrap flush"><table class="data compact"><thead><tr><th>任务</th><th>状态</th><th>进度</th><th>更新</th></tr></thead><tbody>${recentJobs}</tbody></table></div>` : emptyBlock('download', '还没有下载任务', '在 App 中收藏漫画并同步到 NAS，或到维护工具补录未缓存收藏。')}
          </div>
        </div>
      </div>
      <div class="dash-col">
        <div class="card card-pad">
          <div class="row between mb-16"><h3 class="card-title">${icon('layers')}队列分布</h3><span class="badge">${fmtNum(totalJobs)} 个任务</span></div>
          <div class="queue-dist">${distBar || '<span style="width:100%;background:var(--surface-3)"></span>'}</div>
          <div class="dist-legend">${legend}</div>
          <div class="row between mt-16" style="padding-top:14px;border-top:1px solid var(--border);font-size:12px;color:var(--muted)"><span>${icon('check-circle', 'sm')} 成功 ${fmtNum(j.done || 0)} · 失败 ${fmtNum(j.failed || 0)}</span><span>${finished}/${fmtNum(totalJobs)} 已结束</span></div>
        </div>
        <div class="card">
          <div class="card-head"><div><h3 class="card-title">${icon('shield')}最近操作</h3><p class="card-sub">登录、管理与任务审计</p></div><span class="spacer"></span><a href="#/audit" class="btn ghost sm">审计日志 ${icon('chevron-right', 'sm')}</a></div>
          <div class="card-body" style="padding-top:10px">${recentAudit || emptyBlock('shield', '暂无审计记录', '登录、修改设置或操作任务后会记录在这里。')}</div>
        </div>
        <div class="card">
          <div class="card-head"><div><h3 class="card-title">${icon('cpu')}系统状态</h3><p class="card-sub">运行参数与资源占用</p></div></div>
          <div class="card-body" style="padding-top:10px">
            <div class="kv-list">
              <div class="kv"><span>服务版本</span><b>${esc(sys.version || '—')}</b></div>
              <div class="kv"><span>运行时长</span><b>${fmtDur(sys.uptimeSeconds || 0)}</b></div>
              <div class="kv"><span>Go / 平台</span><b>${esc(sys.goVersion || '—')} · ${esc(sys.os || '')}/${esc(sys.arch || '')}</b></div>
              <div class="kv"><span>内存占用</span><b>${fmtBytes(sys.memoryAlloc)} / ${fmtBytes(sys.memorySys)}</b></div>
              <div class="kv"><span>并发任务 / 图片</span><b>${esc(String(sys.workers || '—'))} 个任务 · ${esc(String((d.settings || {}).downloadConcurrency || '—'))} 并发/章</b></div>
              <div class="kv"><span>数据库 / 断点缓存</span><b>${fmtBytes(sys.dbBytes)} / ${fmtBytes(sys.partialsBytes)}</b></div>
              <div class="kv"><span>数据源</span><b>${fmtNum(s.sourceCount)} 个已安装 · ${fmtNum(d.stats && d.stats.historyCount)} 条历史</b></div>
            </div>
          </div>
        </div>
      </div>
    </div>`;

  bindView({
    click: async (action, el, e) => {
      if (action === 'goto') { let p = {}; try { p = JSON.parse(el.dataset.params || '{}'); } catch (_) {} navigate(el.dataset.route, p); }
      else if (action === 'open-job') { if (e.target.closest('button,a,input,select,label')) return; openJobDrawer(Number(el.dataset.id)); }
      else if (action === 'refresh-page') { route(); }
      else if (action === 'retry-failed-quick') { await bulkJobs('retry-failed', []); }
    },
  });
}

// ============================================================
// 下载队列
// ============================================================
async function loadJobs(seq, opts = {}) {
  if (!opts.silent) view.innerHTML = loadingBlock('加载下载队列…');
  const f = state.jobFilters;
  const qs = new URLSearchParams({ limit: String(f.limit), offset: String(f.offset) });
  if (f.status) qs.set('status', f.status);
  if (f.q) qs.set('q', f.q);
  if (f.source) qs.set('source', f.source);
  if (f.origin) qs.set('origin', f.origin);
  if (f.sort) qs.set('sort', f.sort);
  const [data, srcs] = await Promise.all([
    api('/api/v1/admin/jobs?' + qs.toString()),
    state.sourcesCache ? Promise.resolve(state.sourcesCache) : api('/api/v1/sources').then((r) => { state.sourcesCache = r.sources || []; return state.sourcesCache; }).catch(() => []),
  ]);
  if (seq !== state.seq) return;
  state.jobs = data;
  renderJobs(data, srcs);
}

function renderJobs(data, sources) {
  const f = state.jobFilters, counts = data.counts || {};
  const jobs = data.jobs || [];
  const total = data.total || 0;
  const tabs = [
    ['', '全部', counts.total || 0], ['running', '下载中', counts.running || 0], ['ready', '排队中', Math.max(0, (counts.pending || 0) - (counts.scheduled || 0))],
    ['scheduled', '退避重试', counts.scheduled || 0], ['paused', '已暂停', counts.paused || 0], ['failed', '失败', counts.failed || 0],
    ['done', '已完成', counts.done || 0], ['cancelled', '已取消', counts.cancelled || 0],
  ];
  const tabsHtml = tabs.map(([v, label, n]) => `<button class="tab ${f.status === v ? 'active' : ''}" data-action="job-tab" data-status="${v}">${esc(label)}<span class="count ${v === 'failed' && n > 0 ? 'err' : ''}">${fmtNum(n)}</span></button>`).join('');
  const srcOpts = `<option value="">全部来源</option>` + (sources || []).map((s) => `<option value="${esc(s.key)}" ${f.source === s.key ? 'selected' : ''}>${esc(s.name || s.key)} (${esc(s.key)})</option>`).join('');
  const originOpts = [['', '全部触发方式'], ['manual', '手动推送'], ['favorite-sync', '收藏自动同步'], ['favorite-backfill', '收藏补录']].map(([v, t]) => `<option value="${v}" ${f.origin === v ? 'selected' : ''}>${t}</option>`).join('');
  const sortOpts = [['', '默认排序'], ['oldest', '最早入队优先'], ['updated', '最近更新'], ['retry', '下次重试时间'], ['progress', '进度最高'], ['id_asc', '编号升序']].map(([v, t]) => `<option value="${v}" ${f.sort === v ? 'selected' : ''}>${t}</option>`).join('');

  const rows = jobs.map((j) => {
    const live = state.live[j.id];
    const p = live ? pct(live.progress) : pct(j.progress);
    const done = live ? live.imageDone : j.pagesDone, tot = live ? live.imageTotal : j.pagesTotal;
    const speed = live ? live.speedBps : 0;
    const checked = state.jobSel.has(j.id);
    const canPause = j.status === 'pending' || j.status === 'running';
    const canResume = j.status === 'paused';
    const canRetry = j.status === 'failed' || j.status === 'cancelled';
    const canCancel = j.status === 'pending' || j.status === 'running' || j.status === 'paused';
    const canTop = j.status === 'pending' || j.status === 'paused';
    const canDelete = j.status !== 'running';
    const retryNote = j.status === 'pending' && j.nextRetryAt ? `<div class="retry-note" data-retry-at="${esc(j.nextRetryAt)}">${icon('clock', 'sm')}<span class="js-retry-text">等待重试</span>${j.attempts ? ` · 已重试 ${j.attempts} 次` : ''}</div>` : '';
    const errLine = j.error ? `<div class="job-error-line" title="${esc(j.error)}">${esc(j.error)}</div>` : '';
    return `<tr data-job-id="${j.id}" class="clickable ${checked ? 'selected' : ''}" data-action="open-job" data-id="${j.id}">
      <td class="col-check"><input type="checkbox" data-change="job-select" data-id="${j.id}" ${checked ? 'checked' : ''} aria-label="选择任务 #${j.id}"></td>
      <td><div class="row nowrap" style="gap:5px"><span class="mono muted">#${j.id}</span>${j.priority ? `<span class="job-prio" title="已置顶">${icon('star', 'sm')}</span>` : ''}</div></td>
      <td><div class="job-title-cell"><div class="grow"><div class="table-title truncate" style="max-width:320px" title="${esc(j.title || j.comicId)}">${esc(j.title || j.comicId)}</div><div class="table-sub truncate">${esc(j.source)} · ${esc(j.comicId)} · ${esc(originLabel(j.origin))}</div>${errLine}</div></div></td>
      <td>${jobBadge(j)}${retryNote}</td>
      <td class="job-progress-cell">
        <div class="meter-row"><div class="progress ${j.status === 'failed' ? 'err' : j.status === 'done' ? 'ok' : ''} ${j.status === 'running' ? 'striped' : ''}"><i class="js-bar" style="width:${p}%"></i></div><span class="pct js-pct">${p}%</span></div>
        <div class="job-progress-meta"><span class="js-pages">${tot > 0 ? `${done || 0}/${tot} 页` : (j.bytesDone ? fmtBytes(j.bytesDone) : (j.message || ''))}</span><span class="js-speed">${speed > 0 ? ' · ' + fmtSpeed(speed) : ''}</span></div>
      </td>
      <td class="muted small nowrap" title="${esc(fmtTime(j.updatedAt))}">${fmtAgo(j.updatedAt)}</td>
      <td class="col-actions"><div class="job-actions">
        ${canPause ? `<button class="icon-btn sm" data-action="job-act" data-act="pause" data-id="${j.id}" title="暂停">${icon('pause')}</button>` : ''}
        ${canResume ? `<button class="icon-btn sm ok" data-action="job-act" data-act="resume" data-id="${j.id}" title="继续">${icon('play')}</button>` : ''}
        ${canRetry ? `<button class="icon-btn sm ok" data-action="job-act" data-act="retry" data-id="${j.id}" title="重试">${icon('retry')}</button>` : ''}
        ${canTop ? `<button class="icon-btn sm" data-action="job-act" data-act="${j.priority ? 'untop' : 'top'}" data-id="${j.id}" title="${j.priority ? '取消置顶' : '置顶'}">${icon('star')}</button>` : ''}
        ${canCancel ? `<button class="icon-btn sm" data-action="job-act" data-act="cancel" data-id="${j.id}" title="取消">${icon('x')}</button>` : ''}
        ${canDelete ? `<button class="icon-btn sm danger" data-action="job-act" data-act="delete" data-id="${j.id}" title="删除任务">${icon('trash')}</button>` : ''}
      </div></td>
    </tr>`;
  }).join('');

  const selectedCount = state.jobSel.size;
  const start = total === 0 ? 0 : f.offset + 1, end = Math.min(f.offset + f.limit, total);
  const pageCount = Math.max(1, Math.ceil(total / f.limit));
  const curPage = Math.floor(f.offset / f.limit) + 1;
  let pageBtns = '';
  const pages = [];
  for (let i = 1; i <= pageCount; i++) {
    if (i === 1 || i === pageCount || Math.abs(i - curPage) <= 2) pages.push(i);
  }
  let last = 0;
  pageBtns = pages.map((n) => {
    const pre = n - last > 1 ? '<span class="muted">…</span>' : '';
    last = n;
    return pre + `<button class="page-num ${n === curPage ? 'active' : ''}" data-action="job-page" data-offset="${(n - 1) * f.limit}">${n}</button>`;
  }).join('');

  view.innerHTML = `
    <div class="row between mb-16" style="gap:12px">
      <div class="tabs" id="job-tabs">${tabsHtml}</div>
      <button class="btn soft" data-action="goto" data-route="maintenance">${icon('wrench')}补录收藏 / 维护</button>
    </div>
    <div class="toolbar">
      <div class="input-icon">${icon('search')}<input type="search" data-input="job-search" placeholder="搜索标题 / 漫画 ID / 任务编号…" value="${esc(f.q)}" aria-label="搜索任务"></div>
      <select data-change="job-source" aria-label="按来源筛选">${srcOpts}</select>
      <select data-change="job-origin" aria-label="按触发方式筛选">${originOpts}</select>
      <select data-change="job-sort" aria-label="排序">${sortOpts}</select>
      <span class="spacer"></span>
      <button class="icon-btn bordered" data-action="jobs-refresh" title="刷新任务列表">${icon('refresh')}</button>
    </div>
    <div class="row between mb-16" style="gap:8px">
      <div class="btn-group">
        <button class="btn sm" data-action="bulk" data-act="pause" ${selectedCount ? '' : 'disabled'}>${icon('pause')}暂停选中${selectedCount ? ` (${selectedCount})` : ''}</button>
        <button class="btn sm" data-action="bulk" data-act="resume" ${selectedCount ? '' : 'disabled'}>${icon('play')}继续选中</button>
        <button class="btn sm" data-action="bulk" data-act="cancel" ${selectedCount ? '' : 'disabled'}>${icon('x')}取消选中</button>
        <button class="btn sm" data-action="bulk" data-act="retry" ${selectedCount ? '' : 'disabled'}>${icon('retry')}重试选中</button>
        <button class="btn sm danger" data-action="bulk" data-act="delete" ${selectedCount ? '' : 'disabled'}>${icon('trash')}删除选中</button>
      </div>
      <span class="spacer"></span>
      <div class="btn-group">
        <button class="btn sm" data-action="bulk" data-act="pause-all">全部暂停</button>
        <button class="btn sm" data-action="bulk" data-act="resume-all">全部继续</button>
        <button class="btn sm" data-action="bulk" data-act="retry-failed">${icon('retry')}重试全部失败</button>
        <button class="btn sm" data-action="bulk" data-act="delete-finished">清理终态记录</button>
      </div>
    </div>
    <div class="table-wrap">
      ${jobs.length ? `<table class="data">
        <thead><tr>
          <th class="col-check"><input type="checkbox" data-change="job-select-all" ${jobs.length && jobs.every((j) => state.jobSel.has(j.id)) ? 'checked' : ''} aria-label="全选本页"></th>
          <th>编号</th><th>任务</th><th>状态</th><th>进度</th><th>更新时间</th><th class="col-actions">操作</th>
        </tr></thead>
        <tbody>${rows}</tbody>
      </table>` : emptyBlock('download', f.status || f.q || f.source ? '没有符合条件的任务' : '队列是空的', f.status || f.q || f.source ? '尝试调整筛选条件或清空搜索关键词。' : '在 App 中收藏漫画并同步，或在维护工具里补录未缓存的收藏。')}
    </div>
    <div class="pagination">
      <div>显示 ${start}–${end} / 共 ${fmtNum(total)} 个任务${selectedCount ? ` · 已选 <strong style="color:var(--accent-text)">${selectedCount}</strong> 项` : ''}</div>
      <div class="pages">
        <select data-change="job-limit" aria-label="每页数量">${[25, 50, 100].map((n) => `<option value="${n}" ${f.limit === n ? 'selected' : ''}>${n} 条/页</option>`).join('')}</select>
        <button class="icon-btn sm bordered" data-action="job-page" data-offset="${Math.max(0, f.offset - f.limit)}" ${f.offset <= 0 ? 'disabled' : ''} aria-label="上一页">${icon('chevron-left')}</button>
        ${pageBtns}
        <button class="icon-btn sm bordered" data-action="job-page" data-offset="${f.offset + f.limit}" ${f.offset + f.limit >= total ? 'disabled' : ''} aria-label="下一页">${icon('chevron-right')}</button>
      </div>
    </div>`;

  const searchDebounced = debounce((val) => { state.jobFilters.q = val.trim(); state.jobFilters.offset = 0; loadJobs(state.seq); }, 350);
  bindView({
    click: async (action, el, e) => {
      if (action === 'job-tab') { state.jobFilters.status = el.dataset.status; state.jobFilters.offset = 0; state.jobSel.clear(); loadJobs(state.seq); }
      else if (action === 'jobs-refresh') { loadJobs(state.seq); }
      else if (action === 'job-page') { if (el.disabled) return; state.jobFilters.offset = Number(el.dataset.offset) || 0; loadJobs(state.seq); }
      else if (action === 'job-act') {
        e.stopPropagation();
        const id = Number(el.dataset.id), act = el.dataset.act;
        if (act === 'delete') { if (!(await confirmDialog({ title: '删除任务记录', message: `确定删除任务 #${id} 的记录？\n只删除任务记录与断点缓存，不会删除已下载的漫画文件。`, confirmText: '删除', danger: true }))) return; }
        await jobAction(id, act);
      }
      else if (action === 'bulk') { await bulkJobs(el.dataset.act, Array.from(state.jobSel)); }
      else if (action === 'open-job') { if (e.target.closest('button,a,input,select,label')) return; openJobDrawer(Number(el.dataset.id)); }
      else if (action === 'goto') { navigate(el.dataset.route, {}); }
    },
    change: (kind, el) => {
      if (kind === 'job-select') { const id = Number(el.dataset.id); if (el.checked) state.jobSel.add(id); else state.jobSel.delete(id); loadJobs(state.seq, { silent: true }); }
      else if (kind === 'job-select-all') { jobs.forEach((j) => { if (el.checked) state.jobSel.add(j.id); else state.jobSel.delete(j.id); }); loadJobs(state.seq, { silent: true }); }
      else if (kind === 'job-source') { state.jobFilters.source = el.value; state.jobFilters.offset = 0; loadJobs(state.seq); }
      else if (kind === 'job-origin') { state.jobFilters.origin = el.value; state.jobFilters.offset = 0; loadJobs(state.seq); }
      else if (kind === 'job-sort') { state.jobFilters.sort = el.value; state.jobFilters.offset = 0; loadJobs(state.seq); }
      else if (kind === 'job-limit') { state.jobFilters.limit = Number(el.value) || 25; state.jobFilters.offset = 0; loadJobs(state.seq); }
    },
    input: (kind, el) => { if (kind === 'job-search') searchDebounced(el.value); },
  });
}

async function jobAction(id, act) {
  try {
    await api(`/api/v1/jobs/${id}/${act}`, { method: 'POST', body: {} });
    toast(`任务 #${id}：${{ pause: '已请求暂停', resume: '已恢复', cancel: '已请求取消', retry: '已重新排队', top: '已置顶', untop: '已取消置顶', delete: '已删除' }[act] || act}`, 'ok', 2200);
    await reloadCurrent();
    if (state.jobDrawerId === id) { if (act === 'delete') closeDrawer(); else refreshJobDrawer(); }
  } catch (e) { toast(e.message, 'err', 5000); }
}

async function bulkJobs(act, ids) {
  const labels = { pause: '暂停', resume: '继续', cancel: '取消', retry: '重试', delete: '删除', 'pause-all': '暂停全部任务', 'resume-all': '继续全部暂停任务', 'retry-failed': '重试全部失败任务', 'delete-finished': '清理已完成/失败/取消的任务记录' };
  if (act === 'delete' || act === 'delete-finished' || act === 'cancel') {
    const msg = act === 'delete' ? `确定删除选中的 ${ids.length} 个任务记录？不会删除已下载的漫画文件。` : act === 'delete-finished' ? '清理所有「已完成 / 失败 / 已取消」的任务记录？\n不会删除已下载的漫画文件；活动任务会保留。' : `确定取消选中的 ${ids.length} 个任务？已下载的断点会被清除。`;
    if (!(await confirmDialog({ title: labels[act] || act, message: msg, confirmText: labels[act] || '确认', danger: true }))) return;
  }
  try {
    const body = { action: act };
    if (ids && ids.length) body.ids = ids;
    const r = await api('/api/v1/admin/jobs/bulk', { method: 'POST', body });
    toast(`${labels[act] || act}：影响 ${r.affected || 0} 个任务${r.skipped ? `，跳过 ${r.skipped} 个` : ''}`, 'ok');
    if (act !== 'pause-all' && act !== 'resume-all' && act !== 'retry-failed' && act !== 'delete-finished') state.jobSel.clear();
    await reloadCurrent();
  } catch (e) { toast(e.message, 'err', 5000); }
}

async function openJobDrawer(id) {
  state.jobDrawerId = id;
  drawerRoot.innerHTML = `<div class="drawer-backdrop"><aside class="drawer-panel"><div class="loading-block"><span class="spinner"></span>加载任务详情…</div></aside></div>`;
  document.body.style.overflow = 'hidden';
  try {
    const d = await api(`/api/v1/admin/jobs/${id}`);
    if (state.jobDrawerId !== id) return;
    renderJobDrawer(d);
  } catch (e) {
    if (state.jobDrawerId === id) drawerRoot.innerHTML = `<div class="drawer-backdrop"><aside class="drawer-panel"><div class="drawer-head"><h2>任务 #${id}</h2><span class="spacer"></span><button class="icon-btn" data-close-drawer>${icon('x')}</button></div><div class="drawer-body"><div class="alert err">${icon('alert')}<div>${esc(e.message)}</div></div></div></aside></div>`;
    const bd = drawerRoot.firstElementChild; bd.addEventListener('click', (ev) => { if (ev.target === bd || ev.target.closest('[data-close-drawer]')) closeDrawer(); });
  }
}
async function refreshJobDrawer() {
  if (!state.jobDrawerId) return;
  const id = state.jobDrawerId;
  try { const d = await api(`/api/v1/admin/jobs/${id}`); if (state.jobDrawerId === id) renderJobDrawer(d, true); } catch (_) {}
}
function renderJobDrawer(d, keepScroll) {
  const j = d.job, events = d.events || [], pages = d.pages || [], ps = d.pageStats || {};
  const live = state.live[j.id] || d.live;
  const p = live ? pct(live.progress) : pct(j.progress);
  const canPause = j.status === 'pending' || j.status === 'running';
  const canResume = j.status === 'paused';
  const canRetry = j.status === 'failed' || j.status === 'cancelled';
  const canCancel = j.status === 'pending' || j.status === 'running' || j.status === 'paused';
  const canTop = j.status === 'pending' || j.status === 'paused';
  const canDelete = j.status !== 'running';
  const retryNote = j.status === 'pending' && j.nextRetryAt ? `<div class="retry-note mt-8" data-retry-at="${esc(j.nextRetryAt)}">${icon('clock', 'sm')}<span class="js-retry-text">等待重试</span> · 已重试 ${j.attempts || 0} 次</div>` : '';
  const failedPages = pages.filter((x) => x.state === 'failed');
  const donePages = pages.filter((x) => x.state === 'done');
  const mg = (label, val) => `<div class="mg"><span>${esc(label)}</span><b>${val}</b></div>`;
  const html = `
    <div class="drawer-head">
      <div class="grow"><h2>${esc(j.title || j.comicId)}</h2><p>任务 #${j.id} · ${esc(j.source)} · ${esc(j.comicId)}</p></div>
      ${jobBadge(j)}
      <button class="icon-btn" data-close-drawer aria-label="关闭">${icon('x')}</button>
    </div>
    <div class="drawer-body">
      <div class="drawer-section">
        <div class="row between mb-8"><span class="section-label" style="margin:0">执行进度</span><span class="small muted mono" id="drawer-live-meta">${p}%${j.pagesTotal ? ` · ${j.pagesDone || 0}/${j.pagesTotal} 页` : ''}${live && live.speedBps ? ' · ' + fmtSpeed(live.speedBps) : ''}</span></div>
        <div class="progress lg ${j.status === 'failed' ? 'err' : j.status === 'done' ? 'ok' : ''} ${j.status === 'running' ? 'striped' : ''}"><i id="drawer-live-bar" style="width:${p}%"></i></div>
        <div class="row between mt-8 small muted"><span>${esc(live && live.message || j.message || '—')}</span><span>${j.bytesDone ? fmtBytes(j.bytesDone) : ''}</span></div>
        ${retryNote}
        ${j.error ? `<div class="error-box mt-8">${esc(j.error)}</div>` : ''}
      </div>
      <div class="drawer-section">
        <div class="section-label">任务信息</div>
        <div class="meta-grid">
          ${mg('来源', esc(j.source))}${mg('漫画 ID', esc(j.comicId))}
          ${mg('触发方式', esc(originLabel(j.origin)))}${mg('优先级', j.priority ? '置顶（' + j.priority + '）' : '普通')}
          ${mg('已重试次数', `${j.attempts || 0}${j.maxAttempts ? ' / 上限 ' + j.maxAttempts : '（跟随全局策略）'}`)}${mg('凭证推迟次数', String(j.deferred || 0))}
          ${mg('创建时间', esc(fmtTime(j.createdAt)))}${mg('开始时间', esc(fmtTime(j.startedAt)))}
          ${mg('完成时间', esc(fmtTime(j.finishedAt)))}${mg('下次重试', j.nextRetryAt ? esc(fmtTime(j.nextRetryAt)) : '—')}
          ${mg('最近更新', esc(fmtTime(j.updatedAt)))}${mg('最近失败', j.lastErrorAt ? esc(fmtTime(j.lastErrorAt)) : '—')}
        </div>
      </div>
      ${(j.chapters && j.chapters.length) ? `<div class="drawer-section"><div class="section-label">目标章节（${j.chapters.length}）</div><div class="chapter-chips">${j.chapters.slice(0, 100).map((c) => `<span class="tag mono">${esc(c)}</span>`).join('')}${j.chapters.length > 100 ? `<span class="tag">… 还有 ${j.chapters.length - 100} 个</span>` : ''}</div></div>` : ''}
      <div class="drawer-section">
        <div class="section-label">断点检查点</div>
        <div class="page-stat-row">
          <div class="page-stat"><b>${ps.done || 0}</b><span>已完成页</span></div>
          <div class="page-stat"><b style="${failedPages.length ? 'color:var(--err)' : ''}">${ps.failed || 0}</b><span>待重试页</span></div>
          <div class="page-stat"><b>${fmtBytes(sum(donePages, (x) => x.bytes))}</b><span>已保存字节</span></div>
        </div>
        ${failedPages.length ? `<div class="mt-8"><div class="small muted mb-8">失败页（重试时仅补这些页，已完成的页不会重复下载）</div>${failedPages.slice(0, 12).map((x) => `<div class="small" style="padding:4px 0;border-bottom:1px dashed var(--border)"><span class="mono">#${x.index}</span> <span class="muted">尝试 ${x.attempts} 次</span><div class="muted truncate" title="${esc(x.error)}">${esc(x.error || '—')}</div></div>`).join('')}${failedPages.length > 12 ? `<div class="small muted mt-8">… 还有 ${failedPages.length - 12} 页</div>` : ''}</div>` : ''}
      </div>
      <div class="drawer-section">
        <div class="section-label">事件时间线</div>
        ${renderTimeline(events)}
      </div>
    </div>
    <div class="drawer-foot">
      ${canPause ? `<button class="btn" data-drawer-act="pause">${icon('pause')}暂停</button>` : ''}
      ${canResume ? `<button class="btn primary" data-drawer-act="resume">${icon('play')}继续下载</button>` : ''}
      ${canRetry ? `<button class="btn primary" data-drawer-act="retry">${icon('retry')}重试</button>` : ''}
      ${canTop ? `<button class="btn" data-drawer-act="${j.priority ? 'untop' : 'top'}">${icon('star')}${j.priority ? '取消置顶' : '置顶'}</button>` : ''}
      <span class="spacer"></span>
      ${canCancel ? `<button class="btn" data-drawer-act="cancel">${icon('x')}取消</button>` : ''}
      ${canDelete ? `<button class="btn danger" data-drawer-act="delete">${icon('trash')}删除</button>` : ''}
    </div>`;
  const prevScroll = keepScroll ? (drawerRoot.querySelector('.drawer-body') || {}).scrollTop : 0;
  drawerRoot.innerHTML = `<div class="drawer-backdrop"><aside class="drawer-panel" role="dialog" aria-modal="true">${html}</aside></div>`;
  document.body.style.overflow = 'hidden';
  const bd = drawerRoot.firstElementChild;
  if (keepScroll) { const db = bd.querySelector('.drawer-body'); if (db) db.scrollTop = prevScroll || 0; }
  bd.addEventListener('click', async (e) => {
    if (e.target === bd || e.target.closest('[data-close-drawer]')) { closeDrawer(); return; }
    const btn = e.target.closest('[data-drawer-act]');
    if (!btn) return;
    const act = btn.dataset.drawerAct;
    if (act === 'delete') { if (!(await confirmDialog({ title: '删除任务记录', message: '只删除任务记录与断点缓存，不会删除已下载的漫画文件。', confirmText: '删除', danger: true }))) return; }
    await jobAction(j.id, act);
  });
}
function renderTimeline(events) {
  if (!events || !events.length) return `<div class="small muted">暂无事件记录</div>`;
  const map = {
    queued: ['plus', 'info'], started: ['play', 'info'], retry_scheduled: ['retry', 'warn'], deferred: ['clock', 'warn'],
    paused: ['pause', 'info'], pause_requested: ['pause', 'info'], resumed: ['play', 'info'], cancelled: ['x', 'warn'], cancel_requested: ['x', 'warn'],
    chapter_failed: ['alert', 'warn'], chapter_done: ['check', 'ok'], resume: ['download', 'info'], done: ['check-circle', 'ok'],
    failed: ['alert', 'error'], requeued: ['retry', 'info'], retry: ['retry', 'info'], interrupted: ['clock', 'warn'],
  };
  return `<div class="timeline">` + events.map((ev) => {
    const [ic, cls] = map[ev.kind] || ['info', 'info'];
    return `<div class="tl-item"><span class="tl-dot ${cls}">${icon(ic)}</span><div class="tl-body"><div class="tl-msg">${esc(ev.message)}</div><div class="tl-meta"><span>${esc(fmtTime(ev.at))}</span>${ev.attempt ? `<span>第 ${ev.attempt} 次执行</span>` : ''}</div></div></div>`;
  }).join('') + `</div>`;
}

// ============================================================
// 漫画库
// ============================================================
async function loadLibrary(seq, opts = {}) {
  if (!opts.silent) view.innerHTML = loadingBlock('加载漫画库…');
  const l = state.library;
  const qs = new URLSearchParams({ limit: String(l.limit), offset: String(l.offset), sort: l.sort });
  if (l.q) qs.set('q', l.q);
  if (l.source) qs.set('source', l.source);
  const [data, srcs] = await Promise.all([
    api('/api/v1/admin/library?' + qs.toString()),
    state.sourcesCache ? Promise.resolve(state.sourcesCache) : api('/api/v1/sources').then((r) => { state.sourcesCache = r.sources || []; return state.sourcesCache; }).catch(() => []),
  ]);
  if (seq !== state.seq) return;
  state.libraryData = data;
  renderLibrary(data, srcs);
}
function renderLibrary(data, sources) {
  const l = state.library, items = data.items || [], total = data.total || 0;
  const srcOpts = `<option value="">全部来源</option>` + (sources || []).map((s) => `<option value="${esc(s.key)}" ${l.source === s.key ? 'selected' : ''}>${esc(s.name || s.key)} (${esc(s.key)})</option>`).join('');
  const sortOpts = [['updated', '最近更新'], ['title', '标题 A→Z'], ['size', '占用最大'], ['pages', '页数最多'], ['chapters', '章节最多'], ['oldest', '最早缓存']].map(([v, t]) => `<option value="${v}" ${l.sort === v ? 'selected' : ''}>${t}</option>`).join('');

  let content;
  if (!items.length) {
    content = `<div class="card">${emptyBlock('book', l.q || l.source ? '没有找到符合条件的漫画' : '漫画库还是空的', l.q || l.source ? '换个关键词或来源筛选试试。' : '下载任务完成后，漫画会自动出现在这里。')}</div>`;
  } else if (l.view === 'grid') {
    content = `<div class="library-grid">` + items.map((it) => `
      <div class="comic-card" data-action="open-comic" data-source="${esc(it.source)}" data-id="${esc(it.comicId)}">
        <div class="comic-cover">
          ${it.cover ? `<img src="${esc(it.cover)}" loading="lazy" alt="${esc(it.title || it.comicId)}">` : icon('book', 'lg')}
          <span class="src-badge">${esc(it.source)}</span>
          <div class="cover-actions"><button class="icon-btn sm" data-action="delete-comic" data-source="${esc(it.source)}" data-id="${esc(it.comicId)}" data-title="${esc(it.title || it.comicId)}" title="删除缓存">${icon('trash')}</button></div>
        </div>
        <div class="comic-info">
          <div class="comic-title" title="${esc(it.title || it.comicId)}">${esc(it.title || it.comicId)}</div>
          <div class="comic-meta"><span>${it.chapters} 章</span><span class="sep">·</span><span>${fmtNum(it.pages)} 页</span><span class="sep">·</span><span>${fmtBytes(it.bytes)}</span></div>
          <div class="comic-meta"><span>${icon('clock', 'sm')} ${fmtAgo(it.updatedAt)}</span></div>
        </div>
      </div>`).join('') + `</div>`;
  } else {
    content = `<div class="table-wrap"><table class="data">
      <thead><tr><th>封面</th><th>漫画</th><th>章节</th><th>页数</th><th>大小</th><th>更新时间</th><th class="col-actions">操作</th></tr></thead>
      <tbody>${items.map((it) => `<tr class="clickable" data-action="open-comic" data-source="${esc(it.source)}" data-id="${esc(it.comicId)}">
        <td>${it.cover ? `<img class="library-table-cover" src="${esc(it.cover)}" loading="lazy" alt="">` : `<div class="library-table-cover"></div>`}</td>
        <td><div class="table-title truncate" style="max-width:340px">${esc(it.title || it.comicId)}</div><div class="table-sub">${esc(it.source)} · ${esc(it.comicId)}</div></td>
        <td>${it.chapters}</td><td>${fmtNum(it.pages)}</td><td>${fmtBytes(it.bytes)}</td>
        <td class="muted small nowrap" title="${esc(fmtTime(it.updatedAt))}">${fmtAgo(it.updatedAt)}</td>
        <td class="col-actions"><button class="btn sm ghost" data-action="open-comic" data-source="${esc(it.source)}" data-id="${esc(it.comicId)}">查看</button><button class="btn sm danger" data-action="delete-comic" data-source="${esc(it.source)}" data-id="${esc(it.comicId)}" data-title="${esc(it.title || it.comicId)}">${icon('trash')}</button></td>
      </tr>`).join('')}</tbody>
    </table></div>`;
  }
  const start = total === 0 ? 0 : l.offset + 1, end = Math.min(l.offset + l.limit, total);
  const pageCount = Math.max(1, Math.ceil(total / l.limit)), cur = Math.floor(l.offset / l.limit) + 1;
  let pageBtns = '', last = 0;
  for (let i = 1; i <= pageCount; i++) {
    if (i !== 1 && i !== pageCount && Math.abs(i - cur) > 2) continue;
    if (i - last > 1) pageBtns += '<span class="muted">…</span>';
    last = i;
    pageBtns += `<button class="page-num ${i === cur ? 'active' : ''}" data-action="lib-page" data-offset="${(i - 1) * l.limit}">${i}</button>`;
  }
  view.innerHTML = `
    <div class="toolbar">
      <div class="input-icon">${icon('search')}<input type="search" data-input="lib-search" placeholder="搜索标题 / 漫画 ID / 来源…" value="${esc(l.q)}" aria-label="搜索漫画"></div>
      <select data-change="lib-source" aria-label="按来源筛选">${srcOpts}</select>
      <select data-change="lib-sort" aria-label="排序">${sortOpts}</select>
      <span class="spacer"></span>
      <div class="view-toggle" role="group" aria-label="视图切换">
        <button class="${l.view === 'grid' ? 'active' : ''}" data-action="lib-view" data-view="grid" title="网格视图">${icon('grid')}</button>
        <button class="${l.view === 'table' ? 'active' : ''}" data-action="lib-view" data-view="table" title="列表视图">${icon('list')}</button>
      </div>
      <button class="icon-btn bordered" data-action="lib-refresh" title="刷新">${icon('refresh')}</button>
    </div>
    <div class="row between mb-16" style="gap:8px">
      <div class="small muted">共 <strong style="color:var(--text-2)">${fmtNum(total)}</strong> 本已缓存漫画 · 当前 ${start}–${end}</div>
      <div class="btn-group">
        <button class="btn sm" data-action="lib-refetch-covers">${icon('layers')}补抓缺失封面</button>
        <button class="btn sm" data-action="goto" data-route="maintenance">${icon('wrench')}元数据 / 校验</button>
      </div>
    </div>
    ${content}
    <div class="pagination">
      <div>显示 ${start}–${end} / 共 ${fmtNum(total)} 本</div>
      <div class="pages">
        <select data-change="lib-limit" aria-label="每页数量">${[24, 48, 96].map((n) => `<option value="${n}" ${l.limit === n ? 'selected' : ''}>${n} 本/页</option>`).join('')}</select>
        <button class="icon-btn sm bordered" data-action="lib-page" data-offset="${Math.max(0, l.offset - l.limit)}" ${l.offset <= 0 ? 'disabled' : ''} aria-label="上一页">${icon('chevron-left')}</button>
        ${pageBtns}
        <button class="icon-btn sm bordered" data-action="lib-page" data-offset="${l.offset + l.limit}" ${l.offset + l.limit >= total ? 'disabled' : ''} aria-label="下一页">${icon('chevron-right')}</button>
      </div>
    </div>`;
  const searchDebounced = debounce((val) => { state.library.q = val.trim(); state.library.offset = 0; loadLibrary(state.seq); }, 350);
  bindView({
    click: async (action, el, e) => {
      if (action === 'lib-page') { if (el.disabled) return; state.library.offset = Number(el.dataset.offset) || 0; loadLibrary(state.seq); }
      else if (action === 'lib-refresh') { loadLibrary(state.seq); }
      else if (action === 'lib-view') { state.library.view = el.dataset.view; localStorage.setItem('venera_lib_view', el.dataset.view); renderLibrary(state.libraryData, sources); }
      else if (action === 'lib-refetch-covers') {
        el.disabled = true; const old = el.innerHTML; el.innerHTML = `<span class="spinner"></span>补抓中…`;
        try { const r = await api('/api/v1/admin/maintenance/refetch-covers', { method: 'POST', body: {} }); toast(`封面补抓完成：尝试 ${r.tried || 0} 本，成功 ${r.fetched || 0} 本`, 'ok'); loadLibrary(state.seq); }
        catch (err) { toast(err.message, 'err'); el.disabled = false; el.innerHTML = old; }
      }
      else if (action === 'delete-comic') {
        e.stopPropagation();
        const src = el.dataset.source, id = el.dataset.id, title = el.dataset.title || id;
        if (!(await confirmDialog({ title: '删除漫画缓存', message: `确定删除《${title}》的全部缓存？\n会同时删除磁盘上的图片文件，且不可恢复。`, confirmText: '删除缓存', danger: true }))) return;
        try { const r = await api('/api/v1/admin/comic/delete', { method: 'POST', body: { source: src, comicId: id } }); toast(`已删除 ${title} 的 ${r.deleted || 0} 个章节目录`, 'ok'); if (state.libraryData) loadLibrary(state.seq); }
        catch (err) { toast(err.message, 'err'); }
      }
      else if (action === 'open-comic') {
        if (e.target.closest('button')) return;
        openComicDrawer(el.dataset.source, el.dataset.id, items.find((x) => x.source === el.dataset.source && x.comicId === el.dataset.id));
      }
      else if (action === 'goto') navigate(el.dataset.route, {});
    },
    change: (kind, el) => {
      if (kind === 'lib-source') { state.library.source = el.value; state.library.offset = 0; loadLibrary(state.seq); }
      else if (kind === 'lib-sort') { state.library.sort = el.value; state.library.offset = 0; loadLibrary(state.seq); }
      else if (kind === 'lib-limit') { state.library.limit = Number(el.value) || 24; state.library.offset = 0; loadLibrary(state.seq); }
    },
    input: (kind, el) => { if (kind === 'lib-search') searchDebounced(el.value); },
  });
}

async function openComicDrawer(source, comicId, item) {
  drawerRoot.innerHTML = `<div class="drawer-backdrop"><aside class="drawer-panel"><div class="loading-block"><span class="spinner"></span>加载漫画详情…</div></aside></div>`;
  document.body.style.overflow = 'hidden';
  state.jobDrawerId = null;
  try {
    const d = await api(`/api/v1/admin/comic?source=${encodeURIComponent(source)}&comicId=${encodeURIComponent(comicId)}`);
    const it = item || {};
    const chapters = d.chapters || [];
    const cover = d.cover || it.cover || '';
    const totalBytes = sum(chapters, (c) => c.bytes), totalPages = sum(chapters, (c) => c.pages);
    const html = `
      <div class="drawer-head"><div class="grow"><h2>${esc(d.title || it.title || comicId)}</h2><p>${esc(source)} · ${esc(comicId)}</p></div><button class="icon-btn" data-close-drawer aria-label="关闭">${icon('x')}</button></div>
      <div class="drawer-body">
        <div class="row" style="align-items:flex-start;gap:16px;flex-wrap:nowrap">
          ${cover ? `<img src="${esc(cover)}" alt="" style="width:112px;aspect-ratio:3/4;object-fit:cover;border-radius:12px;border:1px solid var(--border);background:var(--surface-3);flex:0 0 auto">` : ''}
          <div class="grow">
            <div class="table-title" style="font-size:15px">${esc(d.title || it.title || comicId)}</div>
            ${d.subtitle ? `<div class="small muted mt-8">${esc(d.subtitle)}</div>` : ''}
            ${d.tags && d.tags.length ? `<div class="row mt-8" style="gap:5px">${d.tags.slice(0, 12).map((t) => `<span class="tag">${esc(t)}</span>`).join('')}</div>` : ''}
            <div class="row mt-16" style="gap:6px"><span class="chip">${icon('layers', 'sm')}${chapters.length} 章</span><span class="chip">${fmtNum(totalPages)} 页</span><span class="chip">${fmtBytes(totalBytes)}</span></div>
          </div>
        </div>
        <div class="drawer-section">
          <div class="row between mb-8"><span class="section-label" style="margin:0">已缓存章节（${chapters.length}）</span><span class="small muted">点击「阅读」可在面板内预览</span></div>
          ${chapters.length ? `<div class="table-wrap flush"><table class="data compact"><thead><tr><th>章节</th><th>页数</th><th>大小</th><th>时间</th><th></th></tr></thead><tbody>
            ${chapters.map((c) => `<tr>
              <td><div class="table-title" style="font-weight:550;max-width:220px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(c.title || c.chapterId)}">${esc(c.title || c.chapterId)}</div><div class="table-sub mono">${esc(c.chapterId)}</div></td>
              <td>${c.pages || 0}</td><td>${fmtBytes(c.bytes)}</td><td class="muted small nowrap">${fmtShort(c.createdAt)}</td>
              <td class="col-actions"><div class="btn-group"><button class="btn xs soft" data-read-chapter="${esc(c.chapterId)}" ${c.pages > 0 ? '' : 'disabled'}>${icon('eye', 'sm')}阅读</button><button class="btn xs danger" data-del-chapter="${esc(c.chapterId)}">${icon('trash', 'sm')}</button></div></td>
            </tr>`).join('')}</tbody></table></div>` : emptyBlock('book', '还没有缓存章节', '这本漫画的章节尚未下载完成。')}
        </div>
      </div>
      <div class="drawer-foot">
        <button class="btn" data-comic-action="enqueue">${icon('download')}推送到下载队列（增量）</button>
        <span class="spacer"></span>
        <button class="btn danger" data-comic-action="delete-comic">${icon('trash')}删除整本缓存</button>
      </div>`;
    drawerRoot.innerHTML = `<div class="drawer-backdrop"><aside class="drawer-panel" role="dialog" aria-modal="true">${html}</aside></div>`;
    document.body.style.overflow = 'hidden';
    const bd = drawerRoot.firstElementChild;
    bd.addEventListener('click', async (e) => {
      if (e.target === bd || e.target.closest('[data-close-drawer]')) { closeDrawer(); return; }
      const readBtn = e.target.closest('[data-read-chapter]');
      if (readBtn) { previewChapter(source, comicId, readBtn.dataset.readChapter, chapters.find((c) => c.chapterId === readBtn.dataset.readChapter)); return; }
      const delBtn = e.target.closest('[data-del-chapter]');
      if (delBtn) {
        const cid = delBtn.dataset.delChapter;
        if (!(await confirmDialog({ title: '删除章节缓存', message: '确定删除该章节的缓存文件？下次增量下载会重新抓取。', confirmText: '删除章节', danger: true }))) return;
        try { await api('/api/v1/admin/chapter/delete', { method: 'POST', body: { source, comicId, chapterId: cid } }); toast('章节缓存已删除', 'ok'); openComicDrawer(source, comicId, item); if (state.route.name === 'library') loadLibrary(state.seq, { silent: true }); }
        catch (err) { toast(err.message, 'err'); }
        return;
      }
      const act = e.target.closest('[data-comic-action]');
      if (act) {
        if (act.dataset.comicAction === 'delete-comic') {
          if (!(await confirmDialog({ title: '删除整本缓存', message: `确定删除《${d.title || comicId}》的全部缓存？\n会同时删除磁盘文件且不可恢复。`, confirmText: '删除整本', danger: true }))) return;
          try { const r = await api('/api/v1/admin/comic/delete', { method: 'POST', body: { source, comicId } }); toast(`已删除 ${r.deleted || 0} 个章节目录`, 'ok'); closeDrawer(); if (state.route.name === 'library') loadLibrary(state.seq); }
          catch (err) { toast(err.message, 'err'); }
        } else if (act.dataset.comicAction === 'enqueue') {
          act.disabled = true; act.innerHTML = `<span class="spinner"></span>正在入队…`;
          try {
            const r = await api('/api/v1/download', { method: 'POST', body: { source, comicId, title: d.title || it.title || '' } });
            if (r.queued) toast(`已加入下载队列：任务 #${r.jobId}，缺失 ${r.missing || 0} 章`, 'ok');
            else toast('这本漫画已是最新，无需下载', 'info');
            act.disabled = false; act.innerHTML = `${icon('download')}推送到下载队列（增量）`;
          } catch (err) { toast(err.message, 'err'); act.disabled = false; act.innerHTML = `${icon('download')}推送到下载队列（增量）`; }
        }
      }
    });
  } catch (e) {
    drawerRoot.innerHTML = `<div class="drawer-backdrop"><aside class="drawer-panel"><div class="drawer-head"><h2>漫画详情</h2><span class="spacer"></span><button class="icon-btn" data-close-drawer>${icon('x')}</button></div><div class="drawer-body"><div class="alert err">${icon('alert')}<div>${esc(e.message)}</div></div></div></aside></div>`;
    const bd = drawerRoot.firstElementChild; bd.addEventListener('click', (ev) => { if (ev.target === bd || ev.target.closest('[data-close-drawer]')) closeDrawer(); });
  }
}

async function previewChapter(source, comicId, chapterId, ch) {
  modalRoot.innerHTML = `<div class="modal-backdrop reader-modal"><div class="modal-card"><div class="loading-block"><span class="spinner"></span>加载章节页面…</div></div></div>`;
  try {
    const d = await api(`/api/v1/chapter?source=${encodeURIComponent(source)}&comicId=${encodeURIComponent(comicId)}&chapterId=${encodeURIComponent(chapterId)}`);
    const pages = d.pages || [];
    modalRoot.innerHTML = `<div class="modal-backdrop reader-modal"><div class="modal-card" role="dialog" aria-modal="true">
      <div class="reader-head">${icon('book')}<h3>${esc((ch && (ch.title || ch.chapterId)) || chapterId)}</h3><span class="badge accent">${pages.length} 页</span><button class="icon-btn" data-close-modal aria-label="关闭" style="color:#cbd5e1">${icon('x')}</button></div>
      <div class="reader-body" id="reader-body">${pages.length ? pages.map((p, i) => `<img src="${esc(p)}" loading="lazy" alt="第 ${i + 1} 页" data-reader-page="1">`).join('') : emptyBlock('book', '这一章没有可显示的页面', '缓存可能已损坏，请重新下载该章节。')}</div>
    </div></div>`;
    const bd = modalRoot.firstElementChild;
    bd.addEventListener('click', (e) => { if (e.target === bd || e.target.closest('[data-close-modal]')) closeModal(false); });
  } catch (e) {
    modalRoot.innerHTML = `<div class="modal-backdrop"><div class="modal-card"><div class="modal-head"><h3>章节预览</h3><span class="spacer"></span><button class="icon-btn" data-close-modal>${icon('x')}</button></div><div class="modal-body"><div class="alert err">${icon('alert')}<div>${esc(e.message)}</div></div></div></div></div>`;
    const bd = modalRoot.firstElementChild; bd.addEventListener('click', (ev) => { if (ev.target === bd || ev.target.closest('[data-close-modal]')) closeModal(false); });
  }
}

// ============================================================
// 数据源
// ============================================================
async function loadSources(seq) {
  view.innerHTML = loadingBlock('加载数据源…');
  const d = await api('/api/v1/admin/sources');
  if (seq !== state.seq) return;
  state.sources = d.sources || [];
  renderSources();
}
function renderSources() {
  const q = state.sourceQuery.toLowerCase();
  const list = (state.sources || []).filter((s) => !q || (s.name || '').toLowerCase().includes(q) || (s.key || '').toLowerCase().includes(q));
  const installed = (state.sources || []).filter((s) => s.installed).length;
  const withCreds = (state.sources || []).filter((s) => s.credentialsKnown).length;
  const totalComics = sum(state.sources || [], (s) => s.stats && s.stats.comicsCached);
  const totalBytes = sum(state.sources || [], (s) => s.stats && s.stats.bytesCached);
  const cards = list.map((s) => {
    const st = s.stats || {};
    const running = st.jobsRunning || 0, pending = st.jobsPending || 0, failed = st.jobsFailed || 0;
    return `<div class="card card-hover source-card">
      <div class="sc-head">
        <span class="sc-icon">${esc((s.name || s.key || '?').slice(0, 1))}</span>
        <div class="grow"><div class="sc-name truncate" title="${esc(s.name || s.key)}">${esc(s.name || s.key)}</div><div class="sc-key">${esc(s.key)}${s.version ? ' · v' + esc(s.version) : ''}</div></div>
        <div class="row" style="gap:5px;flex-wrap:wrap;justify-content:flex-end">
          ${s.installed ? '' : '<span class="badge warn">脚本缺失</span>'}
          <span class="badge ${s.credentialsKnown ? 'ok' : ''}"><span class="dot"></span>${s.credentialsKnown ? '登录态已同步' : '未同步登录态'}</span>
        </div>
      </div>
      <div class="source-stats">
        <div class="ss"><b>${fmtNum(st.comicsCached || 0)}</b><span>缓存漫画</span></div>
        <div class="ss"><b>${fmtNum(st.chaptersCached || 0)}</b><span>已缓存章</span></div>
        <div class="ss"><b>${fmtNum(running + pending)}</b><span>活动任务</span></div>
        <div class="ss"><b style="${failed ? 'color:var(--err)' : ''}">${fmtNum(failed)}</b><span>失败任务</span></div>
      </div>
      <div class="row between small muted">
        <span>${icon('hard-drive', 'sm')} ${fmtBytes(st.bytesCached || 0)}</span>
        <span>${st.cookieCount ? `${st.cookieCount} 个 Cookie` : '无 Cookie'}${st.lastActivity ? ' · ' + fmtAgo(st.lastActivity) : ''}</span>
      </div>
      <div class="sc-foot">
        <button class="btn sm soft" data-action="source-probe" data-key="${esc(s.key)}" ${s.installed ? '' : 'disabled'}>${icon('search', 'sm')}探测</button>
        <button class="btn sm" data-action="source-script" data-key="${esc(s.key)}" data-name="${esc(s.name || s.key)}" ${s.installed ? '' : 'disabled'}>${icon('edit', 'sm')}查看脚本</button>
        <span class="spacer"></span>
        <button class="btn sm ghost" data-action="goto" data-route="jobs" data-params="${esc(JSON.stringify({ source: s.key }))}">查看任务 ${icon('chevron-right', 'sm')}</button>
      </div>
    </div>`;
  }).join('');
  view.innerHTML = `
    <div class="kpi-grid mb-24">
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">已安装源</span><span class="kpi-icon">${icon('server')}</span></div><div class="kpi-value">${installed}<small>个</small></div><div class="kpi-sub">由 App 同步安装脚本</div></div>
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">登录态就绪</span><span class="kpi-icon ok">${icon('shield')}</span></div><div class="kpi-value">${withCreds}<small>/ ${(state.sources || []).length} 个源</small></div><div class="kpi-sub">Cookie 或源私有数据已同步</div></div>
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">缓存漫画</span><span class="kpi-icon info">${icon('book')}</span></div><div class="kpi-value">${fmtNum(totalComics)}<small>本</small></div><div class="kpi-sub">来自各已安装源</div></div>
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">缓存占用</span><span class="kpi-icon info">${icon('hard-drive')}</span></div><div class="kpi-value">${fmtBytes(totalBytes)}</div><div class="kpi-sub">所有源的图片总体积</div></div>
    </div>
    <div class="toolbar">
      <div class="input-icon">${icon('search')}<input type="search" data-input="source-search" placeholder="搜索源名称或 key…" value="${esc(state.sourceQuery)}" aria-label="搜索数据源"></div>
      <span class="spacer"></span>
      <button class="btn" data-action="sources-refresh">${icon('refresh')}重新扫描脚本目录</button>
    </div>
    ${cards ? `<div class="source-grid">${cards}</div>` : `<div class="card">${emptyBlock('server', '没有匹配的数据源', '在 App 中安装并连接 NAS 后，源脚本会自动同步到这里。')}</div>`}
    <div class="notice mt-24">${icon('info')}<div><strong>关于登录态：</strong>服务端不会主动向源站登录。在 App 内登录对应漫画源并同步后，Cookie 与源私有数据会推送到 NAS；凭证到达时，因此前缺少登录态而推迟或失败的任务会自动唤醒并继续下载。</div></div>`;
  bindView({
    click: async (action, el) => {
      if (action === 'sources-refresh') {
        el.disabled = true; const old = el.innerHTML; el.innerHTML = `<span class="spinner"></span>扫描中…`;
        try { const r = await api('/api/v1/sources/refresh', { method: 'POST', body: {} }); state.sourcesCache = null; toast(`已重新扫描，当前共 ${(r.sources || []).length} 个源`, 'ok'); loadSources(state.seq); }
        catch (err) { toast(err.message, 'err'); el.disabled = false; el.innerHTML = old; }
      }
      else if (action === 'source-probe') probeSource(el.dataset.key);
      else if (action === 'source-script') showSourceScript(el.dataset.key, el.dataset.name);
      else if (action === 'goto') { let p = {}; try { p = JSON.parse(el.dataset.params || '{}'); } catch (_) {} navigate(el.dataset.route, p); }
    },
    input: (kind, el) => { if (kind === 'source-search') { state.sourceQuery = el.value; renderSources(); const inp = view.querySelector('[data-input=source-search]'); if (inp) { inp.focus(); inp.setSelectionRange(inp.value.length, inp.value.length); } } },
  });
}
function probeSource(key) {
  openModal({
    title: `探测数据源 · ${key}`,
    body: `<div class="field"><label for="probe-id">漫画 ID 或详情页 URL</label><input id="probe-id" type="text" placeholder="例如 330218 或 https://…" autocomplete="off"><div class="hint">将调用源脚本的 loadInfo，验证该源的解析链路是否可用。</div></div><div id="probe-result"></div>`,
    footer: `<button class="btn ghost" data-close-modal>取消</button><button class="btn primary" id="probe-go">${icon('search')}开始探测</button>`,
    onMount(bd) {
      const go = async () => {
        const id = bd.querySelector('#probe-id').value.trim();
        const out = bd.querySelector('#probe-result');
        if (!id) { out.innerHTML = `<div class="alert err">${icon('alert')}<div>请输入漫画 ID</div></div>`; return; }
        const btn = bd.querySelector('#probe-go'); btn.disabled = true; btn.innerHTML = `<span class="spinner"></span>探测中…`;
        out.innerHTML = '';
        try {
          const r = await api(`/api/v1/sources/${encodeURIComponent(key)}/probe`, { method: 'POST', body: { comicId: id } });
          out.innerHTML = r.ok ? `<div class="alert ok">${icon('check-circle')}<div><strong>探测成功</strong><br>标题：${esc(r.title || '—')}<br>章节数：${fmtNum(r.chapters || 0)}${r.grouped ? '（按组划分）' : ''}</div></div>` : `<div class="alert err">${icon('alert')}<div><strong>探测失败</strong><br>${esc(r.error || '未知错误')}</div></div>`;
        } catch (e) { out.innerHTML = `<div class="alert err">${icon('alert')}<div>${esc(e.message)}</div></div>`; }
        btn.disabled = false; btn.innerHTML = `${icon('search')}开始探测`;
      };
      bd.querySelector('#probe-go').addEventListener('click', go);
      bd.querySelector('#probe-id').addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); go(); } });
      setTimeout(() => bd.querySelector('#probe-id').focus(), 50);
    },
  });
}
async function showSourceScript(key, name) {
  openModal({ title: `源脚本 · ${name || key}`, wide: true, body: loadingBlock('加载脚本…'), footer: `<button class="btn" id="copy-script">${icon('edit')}复制脚本</button><button class="btn primary" data-close-modal>关闭</button>` });
  try {
    const text = await api(`/api/v1/sources/${encodeURIComponent(key)}/script`);
    modalRoot.querySelector('.modal-body').innerHTML = `<div class="small muted">${esc(key)} · ${fmtBytes(text.length)} · 只读预览</div><pre class="code-block" style="max-height:58vh">${esc(text)}</pre>`;
    const copy = modalRoot.querySelector('#copy-script');
    if (copy) copy.addEventListener('click', async () => { try { await navigator.clipboard.writeText(text); toast('脚本已复制到剪贴板', 'ok'); } catch (_) { toast('复制失败，请手动选择文本', 'warn'); } });
  } catch (e) { modalRoot.querySelector('.modal-body').innerHTML = `<div class="alert err">${icon('alert')}<div>${esc(e.message)}</div></div>`; }
}

// ============================================================
// 同步设备
// ============================================================
async function loadClients(seq) {
  view.innerHTML = loadingBlock('加载同步设备…');
  const d = await api('/api/v1/admin/clients');
  if (seq !== state.seq) return;
  state.clients = d.clients || [];
  renderClients();
}
function renderClients() {
  const list = state.clients || [];
  const totalOps = sum(list, (c) => c.opsCount);
  const rows = list.map((c) => `<tr>
    <td><div class="member-cell"><span class="avatar">${esc((c.deviceName || c.clientId || '?').slice(0, 1))}</span><div><div class="table-title">${esc(c.deviceName || '未命名设备')}</div><div class="table-sub mono">${esc(c.clientId)}</div></div></div></td>
    <td class="muted small" title="${esc(fmtTime(c.lastSeenAt))}">${fmtAgo(c.lastSeenAt)}</td>
    <td class="mono">${fmtNum(c.lastOpId)}</td>
    <td>${fmtNum(c.opsCount)}</td>
    <td class="col-actions"><button class="btn sm danger" data-action="delete-client" data-id="${esc(c.clientId)}" data-name="${esc(c.deviceName || c.clientId)}">${icon('trash')}移除</button></td>
  </tr>`).join('');
  view.innerHTML = `
    <div class="kpi-grid mb-24">
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">已连接设备</span><span class="kpi-icon">${icon('devices')}</span></div><div class="kpi-value">${list.length}<small>台</small></div><div class="kpi-sub">通过 W2 增量协议同步</div></div>
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">操作日志总量</span><span class="kpi-icon info">${icon('layers')}</span></div><div class="kpi-value">${fmtNum(totalOps)}<small>条</small></div><div class="kpi-sub">用于跨设备增量拉取</div></div>
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">当前同步游标</span><span class="kpi-icon ok">${icon('activity')}</span></div><div class="kpi-value">${fmtNum(Math.max(0, ...list.map((c) => c.lastOpId || 0)))}</div><div class="kpi-sub">最新操作 ID</div></div>
      <div class="kpi"><div class="kpi-top"><span class="kpi-label">最近活跃</span><span class="kpi-icon ok">${icon('clock')}</span></div><div class="kpi-value" style="font-size:20px">${list.length ? fmtAgo(list[0].lastSeenAt) : '—'}</div><div class="kpi-sub">${list.length ? esc(list[0].deviceName || list[0].clientId) : '暂无设备'}</div></div>
    </div>
    <div class="card">
      <div class="card-head bordered"><div><h3 class="card-title">${icon('devices')}同步设备</h3><p class="card-sub">每台设备首次连接 NAS 时会自动登记</p></div><span class="spacer"></span><button class="btn sm" data-action="clients-refresh">${icon('refresh')}刷新</button></div>
      <div class="card-body" style="padding:0">
        ${list.length ? `<div class="table-wrap flush"><table class="data"><thead><tr><th>设备</th><th>最近同步</th><th>最后操作 ID</th><th>操作日志数</th><th class="col-actions">操作</th></tr></thead><tbody>${rows}</tbody></table></div>` : emptyBlock('devices', '还没有同步设备', '在 App 的 NAS Server 设置中填入服务地址与 Token 并连接，设备会出现在这里。')}
      </div>
    </div>
    <div class="notice mt-24">${icon('info')}<div><strong>关于移除设备：</strong>移除设备会删除该设备的同步游标与操作日志（只影响这台设备的历史增量记录，不会删除漫画库）。该设备下次同步时会以新的游标重新对齐。</div></div>`;
  bindView({
    click: async (action, el) => {
      if (action === 'clients-refresh') loadClients(state.seq);
      else if (action === 'delete-client') {
        const id = el.dataset.id;
        if (!(await confirmDialog({ title: '移除同步设备', message: `确定移除设备「${el.dataset.name}」？\n会删除它的同步操作日志，漫画库不受影响。`, confirmText: '移除设备', danger: true }))) return;
        try { await api(`/api/v1/admin/clients/${encodeURIComponent(id)}`, { method: 'DELETE' }); toast('设备已移除', 'ok'); loadClients(state.seq); } catch (e) { toast(e.message, 'err'); }
      }
    },
  });
}

// ============================================================
// 维护工具
// ============================================================
async function loadMaintenance(seq) {
  view.innerHTML = loadingBlock('加载维护数据…');
  const [zero, audit, meta, queue, sys] = await Promise.all([
    api('/api/v1/maintenance/zero-pages').catch((e) => ({ error: e.message })),
    api('/api/v1/maintenance/page-audit').catch((e) => ({ error: e.message })),
    api('/api/v1/admin/metadata').catch((e) => ({ error: e.message })),
    api('/api/v1/jobs/queue-favorites?dryRun=1').catch((e) => ({ error: e.message })),
    api('/api/v1/admin/system').catch(() => ({})),
  ]);
  if (seq !== state.seq) return;
  state.maintenance = { zero, audit, meta, queue, sys: sys.system || {} };
  renderMaintenance();
}
function renderMaintenance() {
  const m = state.maintenance || {}, zero = m.zero || {}, audit = m.audit || {}, meta = m.meta || {}, queue = m.queue || {}, sys = m.sys || {};
  const brokenItems = audit.items || [];
  const tool = (ic, cls, title, desc, stat, actions, result) => `<div class="card tool-card">
    <div class="tc-head"><span class="tc-icon ${cls}">${icon(ic)}</span><div><h3>${title}</h3><p>${desc}</p></div></div>
    <div class="tc-result">${stat}</div>
    <div class="tc-foot">${actions}</div>
    ${result || ''}
  </div>`;
  const zeroCount = zero.error ? '—' : fmtNum(zero.zeroPageChapters || 0);
  const auditCount = audit.error ? '—' : fmtNum(audit.broken || 0);
  const metaCount = meta.error ? '—' : fmtNum(meta.remaining || 0);
  view.innerHTML = `
    <div class="notice mb-24">${icon('shield')}<div><strong>自动保全下载：</strong>未完成的章节断点保存在数据目录的 <span class="mono">partials/</span> 下，任务中断、服务重启或上游故障时，调度器会按退避策略自动续传，只补缺失的页。这里的手动工具用于修复旧版本遗留数据或批量补全。</div></div>
    <div class="tool-grid">
      ${tool('layers', 'warn', '清理空章节记录', '旧版本曾把「源站返回 0 页」当作成功写入索引，导致章节永远不再重试。清理后增量下载会重新尝试。',
        zero.error ? `<div class="alert err">${icon('alert')}<div>${esc(zero.error)}</div></div>` : `<div class="row"><span class="badge ${zeroCount > 0 ? 'warn' : 'ok'}">${icon('layers', 'sm')}${zeroCount} 条空章节记录</span><span class="small muted">page_count = 0 的缓存行</span></div>`,
        `<button class="btn danger" data-action="maint-zero" ${(zero.zeroPageChapters || 0) === 0 || zero.error ? 'disabled' : ''}>${icon('trash')}清理空章节记录</button><button class="btn ghost sm" data-action="maint-refresh">${icon('refresh')}刷新</button>`,
        `<div id="maint-zero-result"></div>`)}
      ${tool('shield', 'ok', '校验章节页完整性', '逐章核对数据库 page_count 与磁盘文件，找出编号空洞或缺页的章节。删除坏记录后，增量下载会自动重新抓取。',
        audit.error ? `<div class="alert err">${icon('alert')}<div>${esc(audit.error)}</div></div>` : `<div class="row"><span class="badge ${auditCount > 0 ? 'err' : 'ok'}">${icon('shield', 'sm')}${auditCount} 个问题章节</span>${brokenItems.length ? `<button class="btn ghost sm" data-action="maint-toggle-broken">${icon('eye', 'sm')}查看问题列表</button>` : '<span class="small muted">磁盘与索引完全一致</span>'}</div>
          <div id="maint-broken-list" hidden class="mt-8"><ul class="preview-list">${brokenItems.slice(0, 30).map((it) => `<li><span class="mono">${esc(it.source)}/${esc(it.comicId)}</span><span class="truncate">${esc(it.chapterId)}</span><span class="spacer"></span><span class="muted">声明 ${it.declared} 页 / 实际 ${it.actual} 页</span></li>`).join('')}</ul></div>`,
        `<button class="btn danger" data-action="maint-audit" ${brokenItems.length === 0 || audit.error ? 'disabled' : ''}>${icon('trash')}删除坏记录并触发重新下载</button>`,
        `<div id="maint-audit-result"></div>`)}
      ${tool('hard-drive', '', '补抓缺失封面', '扫描「有章节缓存但缺少 cover 文件」的漫画，仅补抓缺失的封面，不重复下载内页。',
        `<div class="row"><span class="badge accent">${icon('hard-drive', 'sm')}只处理缺封面的漫画</span><span class="small muted">按需回源抓取</span></div>`,
        `<button class="btn primary" data-action="maint-covers">${icon('layers')}开始补抓封面</button>`,
        `<div id="maint-covers-result"></div>`)}
      ${tool('edit', '', '补全元数据信息', '为只同步过收藏、从未下载的漫画回源补齐作者、上传者、简介与标签。大库在源站限速下可能需要较长时间，请保持页面打开。',
        meta.error ? `<div class="alert err">${icon('alert')}<div>${esc(meta.error)}</div></div>` : `<div class="row"><span class="badge ${metaCount > 0 ? 'warn' : 'ok'}">${icon('edit', 'sm')}${metaCount} 条待补全</span><span class="small muted">缺作者 / 简介 / 标签的漫画</span></div>`,
        `<button class="btn primary" data-action="maint-meta" ${(meta.remaining || 0) === 0 || meta.error ? 'disabled' : ''}>${icon('edit')}开始补全元数据</button><span class="small muted">串行请求，可能耗时</span>`,
        `<div id="maint-meta-result"></div>`)}
      ${tool('download', 'ok', '补录未缓存的收藏', '先预览计划：哪些收藏完全没缓存、哪些只是缺新章节。确认后只把缺失的章节加入下载队列。',
        queue.error ? `<div class="alert err">${icon('alert')}<div>${esc(queue.error)}</div></div>` : `<div class="row"><span class="badge accent">${fmtNum(queue.candidates || 0)} 本待补录</span><span class="small muted">跳过 ${fmtNum(queue.alreadyCached || 0)} 本已缓存 · ${fmtNum(queue.alreadyQueued || 0)} 本已在队列${queue.incremental ? ` · ${fmtNum(queue.incremental)} 本仅缺新章节` : ''}</span></div>`,
        `<button class="btn primary" data-action="maint-queue" ${queue.error ? 'disabled' : ''}>${icon('download')}预览并入队</button>`,
        `<div id="maint-queue-result"></div>`)}
      ${tool('activity', 'info', '断点缓存与自动续传', '任务未完成时，已下载的页保存在数据目录的 partials 下；失败页只保留未完成的字节。任务完成或取消后自动清理。',
        `<div class="kv-list"><div class="kv"><span>断点缓存占用</span><b>${fmtBytes(sys.partialsBytes || 0)}</b></div><div class="kv"><span>已缓存漫画 / 章节</span><b>${fmtNum((state.overview && state.overview.stats && state.overview.stats.libraryComics) || '—')} 本</b></div><div class="kv"><span>自动重试策略</span><b>${state.overview && state.overview.settings ? `起点 ${state.overview.settings.retryBaseSeconds}s · 封顶 ${state.overview.settings.retryMaxSeconds}s · ${state.overview.settings.maxAttempts ? '最多 ' + state.overview.settings.maxAttempts + ' 次' : '无限重试'}` : '—'}</b></div></div>`,
        `<button class="btn" data-action="maint-refresh">${icon('refresh')}刷新状态</button><button class="btn ghost" data-action="goto" data-route="settings">${icon('settings')}调整策略</button>`)}
    </div>`;
  bindView({
    click: async (action, el) => {
      if (action === 'maint-refresh') loadMaintenance(state.seq);
      else if (action === 'maint-toggle-broken') { const l = $('#maint-broken-list'); if (l) l.hidden = !l.hidden; }
      else if (action === 'maint-zero') {
        if (!(await confirmDialog({ title: '清理空章节记录', message: `发现 ${zeroCount} 条 page_count=0 的章节记录。删除后这些章会被视为「未缓存」，下次增量下载会重新尝试。继续？`, confirmText: '清理记录', danger: true }))) return;
        el.disabled = true; const old = el.innerHTML; el.innerHTML = `<span class="spinner"></span>清理中…`;
        try { const r = await api('/api/v1/admin/maintenance/zero-pages', { method: 'POST', body: {} }); toast(`已清理 ${r.deleted || 0} 条空章节记录`, 'ok'); loadMaintenance(state.seq); }
        catch (e) { toast(e.message, 'err'); el.disabled = false; el.innerHTML = old; }
      }
      else if (action === 'maint-audit') {
        if (!(await confirmDialog({ title: '校验并修复章节', message: `发现 ${auditCount} 个页数不一致的章节。删除这些坏记录与残缺文件后，它们会在下次增量下载时重新抓取。继续？`, confirmText: '删除并重新下载', danger: true }))) return;
        el.disabled = true; const old = el.innerHTML; el.innerHTML = `<span class="spinner"></span>处理中…`;
        try { const r = await api('/api/v1/admin/maintenance/audit-pages', { method: 'POST', body: {} }); toast(`已删除 ${r.deleted || 0} 个问题章节，增量下载会自动重抓`, 'ok'); loadMaintenance(state.seq); }
        catch (e) { toast(e.message, 'err'); el.disabled = false; el.innerHTML = old; }
      }
      else if (action === 'maint-covers') {
        el.disabled = true; const old = el.innerHTML; el.innerHTML = `<span class="spinner"></span>正在补抓封面…`;
        try { const r = await api('/api/v1/admin/maintenance/refetch-covers', { method: 'POST', body: {} }); const box = $('#maint-covers-result'); if (box) box.innerHTML = `<div class="alert ok">${icon('check-circle')}<div>补抓完成：尝试 ${r.tried || 0} 本，成功 ${r.fetched || 0} 本</div></div>`; toast(`封面补抓完成：成功 ${r.fetched || 0}/${r.tried || 0}`, 'ok'); el.disabled = false; el.innerHTML = old; }
        catch (e) { toast(e.message, 'err'); el.disabled = false; el.innerHTML = old; }
      }
      else if (action === 'maint-meta') {
        el.disabled = true; const old = el.innerHTML; el.innerHTML = `<span class="spinner"></span>正在回源补全，请稍候…`;
        const box = $('#maint-meta-result'); if (box) box.innerHTML = `<div class="alert info">${icon('clock')}<div>正在串行回源查询源站，大库可能需要数分钟，请勿关闭页面。</div></div>`;
        try { const r = await api('/api/v1/metadata/backfill', { method: 'POST', body: {} }); const parts = [`扫描 ${r.total || 0} 条`, `请求 ${r.attempted || 0} 条`, `已补全 ${r.updated || 0} 条`]; if (r.failed) parts.push(`失败 ${r.failed} 条`); if (r.skipped) parts.push(`跳过 ${r.skipped} 条`); parts.push(`剩余 ${r.remaining || 0} 条`); if (box) box.innerHTML = `<div class="alert ${r.failed ? 'warn' : 'ok'}">${icon(r.failed ? 'alert' : 'check-circle')}<div>${esc(parts.join(' · '))}</div></div>`; toast('元数据补全完成', 'ok'); el.disabled = false; el.innerHTML = old; loadMaintenance(state.seq); }
        catch (e) { toast(e.message, 'err'); if (box) box.innerHTML = `<div class="alert err">${icon('alert')}<div>${esc(e.message)}</div></div>`; el.disabled = false; el.innerHTML = old; }
      }
      else if (action === 'maint-queue') showQueuePlan();
      else if (action === 'goto') navigate(el.dataset.route, {});
    },
  });
}
async function showQueuePlan() {
  let plan;
  try { plan = await api('/api/v1/jobs/queue-favorites?dryRun=1'); } catch (e) { toast(e.message, 'err'); return; }
  if (!plan.candidates) { toast('没有需要补录的漫画（收藏里都已缓存或已在队列中）', 'info'); return; }
  const bySource = Object.entries(plan.bySource || {}).map(([k, v]) => `${k}：${v}`).join(' · ');
  const items = (plan.items || []).slice(0, 30);
  openModal({
    title: '补录未缓存的收藏',
    wide: true,
    body: `<div class="alert info">${icon('info')}<div>将补录 <strong>${fmtNum(plan.candidates)}</strong> 本漫画到下载队列${plan.incremental ? `，其中 <strong>${fmtNum(plan.incremental)}</strong> 本仅缺新章节` : ''}。<br>已跳过 ${fmtNum(plan.alreadyCached || 0)} 本已缓存、${fmtNum(plan.alreadyQueued || 0)} 本已在队列。</div></div>
      <div class="row"><span class="chip">按源分布</span><span class="small muted">${esc(bySource || '—')}</span></div>
      <div><div class="section-label">前 ${items.length} 本</div><ul class="preview-list" style="max-height:260px">${items.map((it, i) => `<li><span class="muted mono">${i + 1}</span><span class="tag">${esc(it.source)}</span><span class="grow truncate">${esc(it.title || it.comicId)}</span>${it.missing ? `<span class="badge warn">缺 ${it.missing} 章</span>` : '<span class="badge">整本</span>'}</li>`).join('')}</ul>${plan.candidates > items.length ? `<div class="small muted mt-8">… 还有 ${plan.candidates - items.length} 本</div>` : ''}</div>`,
    footer: `<button class="btn ghost" data-close-modal>取消</button><button class="btn primary" id="queue-confirm">${icon('download')}确认加入下载队列</button>`,
    onMount(bd) {
      bd.querySelector('#queue-confirm').addEventListener('click', async (e) => {
        const btn = e.currentTarget; btn.disabled = true; btn.innerHTML = `<span class="spinner"></span>入队中…`;
        try { const r = await api('/api/v1/jobs/queue-favorites', { method: 'POST', body: {} }); closeModal(); toast(`已入队 ${r.queued || 0} 本${r.failed ? `，失败 ${r.failed} 本` : ''}`, 'ok'); loadMaintenance(state.seq); }
        catch (err) { toast(err.message, 'err'); btn.disabled = false; btn.innerHTML = `${icon('download')}确认加入下载队列`; }
      });
    },
  });
}

// ============================================================
// 账号与会话
// ============================================================
async function loadAccounts(seq) {
  view.innerHTML = loadingBlock('加载账号信息…');
  const me = await api('/api/v1/auth/me');
  state.session.csrfToken = me.csrfToken || state.session.csrfToken;
  state.session.user = me.user || state.session.user;
  fillUserCard();
  const isAdmin = state.session.role === 'admin';
  let users = null, sessions = null, current = '';
  if (isAdmin) {
    const [u, s] = await Promise.all([api('/api/v1/admin/users'), api('/api/v1/admin/sessions')]);
    users = u.users || []; sessions = s.sessions || []; current = s.current || '';
  }
  if (seq !== state.seq) return;
  state.accounts = { tab: state.accounts.tab || 'users', users, sessions, current };
  renderAccounts();
}
function renderAccounts() {
  const a = state.accounts, isAdmin = state.session.role === 'admin';
  const user = state.session.user || {};
  const passwordCard = `<div class="card">
    <div class="card-head bordered"><div><h3 class="card-title">${icon('key')}修改我的密码</h3><p class="card-sub">修改成功后，其他设备上的会话会全部失效</p></div></div>
    <div class="card-body">
      <form data-submit="change-password" class="stack" style="gap:14px">
        <div class="field"><label for="cp-cur">当前密码</label><input id="cp-cur" name="current" type="password" autocomplete="current-password" required></div>
        <div class="form-grid">
          <div class="field"><label for="cp-new">新密码</label><input id="cp-new" name="next" type="password" autocomplete="new-password" placeholder="至少 8 位，含字母和数字" required></div>
          <div class="field"><label for="cp-new2">确认新密码</label><input id="cp-new2" name="confirm" type="password" autocomplete="new-password" required></div>
        </div>
        <div class="row"><button class="btn primary" type="submit">${icon('check')}更新密码</button><span class="small muted">当前会话会保留</span></div>
      </form>
    </div>
  </div>`;
  if (!isAdmin) {
    view.innerHTML = `<div class="notice mb-24">${icon('info')}<div><strong>只读成员：</strong>你当前的角色是「${esc(ROLE_LABEL[user.role] || user.role)}」，可以查看总览、任务、漫画库与数据源，但不能修改设置或管理账号。如需更高权限，请联系管理员。</div></div><div class="settings-grid"><div>${passwordCard}</div><div class="card card-pad"><h3 class="card-title">${icon('user')}当前账号</h3><div class="kv-list mt-16"><div class="kv"><span>用户名</span><b>${esc(user.username || '—')}</b></div><div class="kv"><span>角色</span><b>${esc(ROLE_LABEL[user.role] || user.role)}</b></div><div class="kv"><span>创建时间</span><b>${esc(fmtTime(user.createdAt))}</b></div><div class="kv"><span>最近登录</span><b>${esc(fmtTime(user.lastLoginAt))}</b></div></div></div></div>`;
    bindAccounts();
    return;
  }
  const users = a.users || [], sessions = a.sessions || [];
  const tabs = `<div class="tabs"><button class="tab ${a.tab === 'users' ? 'active' : ''}" data-action="acc-tab" data-tab="users">${icon('users', 'sm')}账号<span class="count">${users.length}</span></button><button class="tab ${a.tab === 'sessions' ? 'active' : ''}" data-action="acc-tab" data-tab="sessions">${icon('lock', 'sm')}登录会话<span class="count">${sessions.length}</span></button></div>`;
  let main;
  if (a.tab === 'users') {
    main = `<div class="card">
      <div class="card-head bordered"><div><h3 class="card-title">${icon('users')}账号管理</h3><p class="card-sub">管理员可管理全部功能；只读成员仅可查看</p></div><span class="spacer"></span><button class="btn primary sm" data-action="user-new">${icon('plus')}新建账号</button></div>
      <div class="card-body" style="padding:0">
        <div class="table-wrap flush"><table class="data"><thead><tr><th>成员</th><th>角色</th><th>状态</th><th>创建时间</th><th>最近登录</th><th class="col-actions">操作</th></tr></thead><tbody>
          ${users.map((u) => `<tr>
            <td><div class="member-cell"><span class="avatar">${esc((u.username || '?').slice(0, 1))}</span><div><div class="table-title">${esc(u.username)}${state.session.user && u.id === state.session.user.id ? ' <span class="tag">我</span>' : ''}</div><div class="table-sub">ID ${u.id}</div></div></div></td>
            <td><span class="badge ${u.role === 'admin' ? 'accent' : ''}">${esc(ROLE_LABEL[u.role] || u.role)}</span></td>
            <td>${u.disabled ? '<span class="badge err"><span class="dot"></span>已禁用</span>' : '<span class="badge ok"><span class="dot"></span>正常</span>'}</td>
            <td class="muted small nowrap">${fmtShort(u.createdAt)}</td>
            <td class="muted small nowrap" title="${esc(fmtTime(u.lastLoginAt))}">${u.lastLoginAt ? fmtAgo(u.lastLoginAt) : '从未登录'}</td>
            <td class="col-actions"><button class="btn xs" data-action="user-edit" data-id="${u.id}">${icon('edit', 'sm')}编辑</button> <button class="btn xs danger" data-action="user-delete" data-id="${u.id}" data-name="${esc(u.username)}" ${state.session.user && u.id === state.session.user.id ? 'disabled' : ''}>${icon('trash', 'sm')}</button></td>
          </tr>`).join('')}
        </tbody></table></div>
      </div>
    </div>`;
  } else {
    main = `<div class="card">
      <div class="card-head bordered"><div><h3 class="card-title">${icon('lock')}持久化登录会话</h3><p class="card-sub">会话保存在 SQLite，服务重启后仍然有效；滑动续期，过期自动清理</p></div><span class="spacer"></span><button class="btn sm danger" data-action="revoke-others">${icon('x')}吊销其他会话</button></div>
      <div class="card-body" style="padding:0">
        <div class="table-wrap flush"><table class="data"><thead><tr><th>用户</th><th>设备 / IP</th><th>最近活跃</th><th>创建时间</th><th>过期时间</th><th class="col-actions">操作</th></tr></thead><tbody>
          ${sessions.map((s) => `<tr>
            <td><div class="table-title">${esc(s.username)}${s.id === a.current ? ' <span class="badge ok">当前会话</span>' : ''}</div><div class="table-sub"><span class="badge ${s.role === 'admin' ? 'accent' : ''}" style="font-size:10.5px;padding:0 6px">${esc(ROLE_LABEL[s.role] || s.role)}</span></div></td>
            <td><div class="small truncate" style="max-width:240px" title="${esc(s.userAgent)}">${esc(s.userAgent || '未知客户端')}</div><div class="table-sub mono">${esc(s.ip || '—')}</div></td>
            <td class="muted small nowrap" title="${esc(fmtTime(s.lastSeenAt))}">${fmtAgo(s.lastSeenAt)}</td>
            <td class="muted small nowrap">${fmtShort(s.createdAt)}</td>
            <td class="muted small nowrap">${fmtShort(s.expiresAt)}</td>
            <td class="col-actions"><button class="btn xs danger" data-action="session-revoke" data-id="${esc(s.id)}">${icon('x', 'sm')}吊销</button></td>
          </tr>`).join('')}
        </tbody></table></div>
      </div>
    </div>`;
  }
  view.innerHTML = `<div class="row between mb-16">${tabs}<div class="small muted">${icon('shield', 'sm')} 密码使用 PBKDF2-HMAC-SHA256（${310000} 次迭代）存储</div></div>
    <div class="stack" style="gap:16px">${main}${passwordCard}</div>`;
  bindAccounts();
}
function bindAccounts() {
  bindView({
    click: async (action, el) => {
      if (action === 'acc-tab') { state.accounts.tab = el.dataset.tab; renderAccounts(); }
      else if (action === 'user-new') openUserModal(null);
      else if (action === 'user-edit') { const u = (state.accounts.users || []).find((x) => x.id === Number(el.dataset.id)); if (u) openUserModal(u); }
      else if (action === 'user-delete') {
        const id = Number(el.dataset.id), name = el.dataset.name;
        if (!(await confirmDialog({ title: '删除账号', message: `确定删除账号「${name}」？\n该账号的所有登录会话会同时失效，操作不可恢复。`, confirmText: '删除账号', danger: true }))) return;
        try { await api(`/api/v1/admin/users/${id}`, { method: 'DELETE' }); toast(`账号 ${name} 已删除`, 'ok'); loadAccounts(state.seq); } catch (e) { toast(e.message, 'err'); }
      }
      else if (action === 'session-revoke') {
        const id = el.dataset.id;
        if (!(await confirmDialog({ title: '吊销登录会话', message: '确定吊销该会话？对应设备需要重新登录。', confirmText: '吊销会话', danger: true }))) return;
        try { await api(`/api/v1/admin/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' }); toast('会话已吊销', 'ok'); if (id === state.accounts.current) { onSessionExpired(); return; } loadAccounts(state.seq); } catch (e) { toast(e.message, 'err'); }
      }
      else if (action === 'revoke-others') {
        const others = (state.accounts.sessions || []).filter((s) => s.id !== state.accounts.current);
        if (!others.length) { toast('没有其他有效会话', 'info'); return; }
        if (!(await confirmDialog({ title: '吊销其他会话', message: `将吊销除当前会话外的 ${others.length} 个登录会话，其他设备需要重新登录。`, confirmText: '全部吊销', danger: true }))) return;
        let ok = 0;
        for (const s of others) { try { await api(`/api/v1/admin/sessions/${encodeURIComponent(s.id)}`, { method: 'DELETE' }); ok++; } catch (_) {} }
        toast(`已吊销 ${ok} 个会话`, 'ok'); loadAccounts(state.seq);
      }
    },
    submit: async (kind, form) => {
      if (kind === 'change-password') {
        const cur = form.elements.current.value, next = form.elements.next.value, confirm = form.elements.confirm.value;
        if (next !== confirm) { toast('两次输入的新密码不一致', 'warn'); return; }
        if (next.length < 8) { toast('新密码至少 8 位', 'warn'); return; }
        const btn = form.querySelector('button[type=submit]'); btn.disabled = true; const old = btn.innerHTML; btn.innerHTML = `<span class="spinner"></span>更新中…`;
        try { await api('/api/v1/auth/password', { method: 'POST', body: { currentPassword: cur, newPassword: next } }); toast('密码已更新，其他会话已失效', 'ok'); form.reset(); btn.disabled = false; btn.innerHTML = old; }
        catch (e) { toast(e.message, 'err'); btn.disabled = false; btn.innerHTML = old; }
      }
    },
  });
}
function openUserModal(user) {
  const isEdit = !!user;
  openModal({
    title: isEdit ? `编辑账号 · ${user.username}` : '新建账号',
    body: `<div class="field"><label for="um-name">用户名</label><input id="um-name" type="text" value="${esc(isEdit ? user.username : '')}" ${isEdit ? 'disabled' : ''} placeholder="3~32 位字母、数字、下划线、点或连字符" autocomplete="off"></div>
      <div class="field"><label for="um-role">角色</label><select id="um-role"><option value="viewer" ${isEdit && user.role === 'viewer' ? 'selected' : ''}>只读成员（可查看，不可修改）</option><option value="admin" ${!isEdit || user.role === 'admin' ? 'selected' : ''}>管理员（全部权限）</option></select></div>
      <div class="field"><label for="um-pass">${isEdit ? '重置密码（留空则不修改）' : '初始密码'}</label><input id="um-pass" type="password" placeholder="至少 8 位，包含字母和数字" autocomplete="new-password"></div>
      ${isEdit ? `<label class="switch"><input type="checkbox" id="um-disabled" ${user.disabled ? 'checked' : ''}><span class="track"></span><span>禁用该账号（所有会话立即失效）</span></label>` : ''}
      <div id="um-error" class="alert err" hidden></div>`,
    footer: `<button class="btn ghost" data-close-modal>取消</button><button class="btn primary" id="um-save">${icon('check')}${isEdit ? '保存修改' : '创建账号'}</button>`,
    onMount(bd) {
      bd.querySelector('#um-save').addEventListener('click', async (e) => {
        const err = bd.querySelector('#um-error'); err.hidden = true;
        const btn = e.currentTarget; btn.disabled = true; const old = btn.innerHTML; btn.innerHTML = `<span class="spinner"></span>保存中…`;
        try {
          const role = bd.querySelector('#um-role').value, password = bd.querySelector('#um-pass').value;
          if (isEdit) {
            const body = { role };
            if (password) body.password = password;
            body.disabled = bd.querySelector('#um-disabled').checked;
            await api(`/api/v1/admin/users/${user.id}`, { method: 'PATCH', body });
            toast('账号已更新', 'ok');
          } else {
            const username = bd.querySelector('#um-name').value.trim();
            await api('/api/v1/admin/users', { method: 'POST', body: { username, password, role } });
            toast(`账号 ${username} 已创建`, 'ok');
          }
          closeModal(); loadAccounts(state.seq);
        } catch (err2) { err.textContent = err2.message; err.hidden = false; btn.disabled = false; btn.innerHTML = old; }
      });
    },
  });
}

// ============================================================
// 审计日志
// ============================================================
const AUDIT_LABEL = {
  'auth.login': '登录', 'auth.logout': '退出登录', 'auth.setup': '初始化', 'auth.password': '修改密码', 'auth.bootstrap': '创建初始管理员', 'auth.reset': '重置密码',
  'jobs.bulk': '批量任务操作', 'job.pause': '暂停任务', 'job.resume': '继续任务', 'job.cancel': '取消任务', 'job.retry': '重试任务', 'job.delete': '删除任务', 'job.top': '置顶任务', 'job.untop': '取消置顶',
  'user.create': '创建账号', 'user.update': '更新账号', 'user.delete': '删除账号', 'session.revoke': '吊销会话', 'settings.update': '更新设置', 'client.delete': '移除设备',
};
function auditLabel(a) { return AUDIT_LABEL[a.action] || a.action || '操作'; }
async function loadAudit(seq) {
  if (state.session.role !== 'admin') { view.innerHTML = `<div class="notice">${icon('lock')}<div><strong>需要管理员权限：</strong>审计日志仅管理员可见。</div></div>`; return; }
  view.innerHTML = loadingBlock('加载审计日志…');
  const a = state.audit;
  const qs = new URLSearchParams({ limit: String(a.limit), offset: String(a.offset) });
  if (a.action) qs.set('action', a.action);
  if (a.username) qs.set('username', a.username);
  const d = await api('/api/v1/admin/audit?' + qs.toString());
  if (seq !== state.seq) return;
  a.data = d; renderAudit();
}
function renderAudit() {
  const a = state.audit, d = a.data || {}, items = d.items || [], total = d.total || 0;
  const actions = ['', 'auth.login', 'auth.setup', 'auth.password', 'jobs.bulk', 'job.pause', 'job.resume', 'job.cancel', 'job.retry', 'job.delete', 'user.create', 'user.update', 'user.delete', 'session.revoke', 'settings.update', 'client.delete'];
  const actionOpts = actions.map((v) => `<option value="${v}" ${a.action === v ? 'selected' : ''}>${v ? esc(AUDIT_LABEL[v] || v) + '（' + v + '）' : '全部操作'}</option>`).join('');
  const rows = items.map((e) => `<tr>
    <td class="muted small nowrap" title="${esc(fmtTime(e.at))}">${fmtShort(e.at)}<div class="table-sub">${fmtAgo(e.at)}</div></td>
    <td><div class="table-title">${esc(e.username || '系统')}</div><div class="table-sub mono">${esc(e.ip || '—')}</div></td>
    <td><span class="badge ${e.status === 'fail' ? 'err' : 'accent'}">${esc(AUDIT_LABEL[e.action] || e.action)}</span></td>
    <td class="mono small">${esc(e.target || '—')}</td>
    <td class="small" style="max-width:380px;word-break:break-word">${esc(e.detail || '—')}</td>
    <td>${e.status === 'fail' ? '<span class="badge err"><span class="dot"></span>失败</span>' : '<span class="badge ok"><span class="dot"></span>成功</span>'}</td>
  </tr>`).join('');
  const start = total === 0 ? 0 : a.offset + 1, end = Math.min(a.offset + a.limit, total);
  view.innerHTML = `
    <div class="toolbar">
      <div class="input-icon">${icon('user')}<input type="search" data-input="audit-user" placeholder="按用户名筛选…" value="${esc(a.username)}" aria-label="按用户名筛选"></div>
      <select data-change="audit-action" aria-label="按操作类型筛选">${actionOpts}</select>
      <span class="spacer"></span>
      <button class="icon-btn bordered" data-action="audit-refresh" title="刷新">${icon('refresh')}</button>
    </div>
    <div class="table-wrap">
      ${items.length ? `<table class="data"><thead><tr><th>时间</th><th>操作者</th><th>操作</th><th>目标</th><th>详情</th><th>结果</th></tr></thead><tbody>${rows}</tbody></table>` : emptyBlock('shield', '暂无审计记录', '登录、修改设置或管理账号后，操作会记录在这里。')}
    </div>
    <div class="pagination">
      <div>显示 ${start}–${end} / 共 ${fmtNum(total)} 条 · 保留最近 5000 条</div>
      <div class="pages">
        <button class="btn sm" data-action="audit-page" data-offset="${Math.max(0, a.offset - a.limit)}" ${a.offset <= 0 ? 'disabled' : ''}>${icon('chevron-left', 'sm')}上一页</button>
        <span class="muted">第 ${Math.floor(a.offset / a.limit) + 1} / ${Math.max(1, Math.ceil(total / a.limit))} 页</span>
        <button class="btn sm" data-action="audit-page" data-offset="${a.offset + a.limit}" ${a.offset + a.limit >= total ? 'disabled' : ''}>下一页${icon('chevron-right', 'sm')}</button>
      </div>
    </div>`;
  const searchDebounced = debounce((v) => { state.audit.username = v.trim(); state.audit.offset = 0; loadAudit(state.seq); }, 350);
  bindView({
    click: (action, el) => {
      if (action === 'audit-refresh') loadAudit(state.seq);
      else if (action === 'audit-page') { if (el.disabled) return; state.audit.offset = Number(el.dataset.offset) || 0; loadAudit(state.seq); }
    },
    change: (kind, el) => { if (kind === 'audit-action') { state.audit.action = el.value; state.audit.offset = 0; loadAudit(state.seq); } },
    input: (kind, el) => { if (kind === 'audit-user') searchDebounced(el.value); },
  });
}

// ============================================================
// 系统设置
// ============================================================
async function loadSettings(seq) {
  view.innerHTML = loadingBlock('加载系统设置…');
  const [d, sys] = await Promise.all([api('/api/v1/admin/settings'), api('/api/v1/admin/system').catch(() => ({}))]);
  if (seq !== state.seq) return;
  state.settings = { data: d, system: sys.system || d.system || {} };
  renderSettings();
}
function retryPreview(base, max) {
  const out = []; let d = Math.max(1, base || 1);
  for (let i = 0; i < 8; i++) {
    let txt;
    if (d < 120) txt = d + '秒';
    else if (d < 3600) txt = Math.round(d / 60) + '分';
    else txt = (d / 3600).toFixed(d % 3600 ? 1 : 0) + '小时';
    out.push(txt);
    d = Math.min(Math.max(1, max || 1800), d * 2);
  }
  return out;
}
function renderSettings() {
  const s = state.settings || {}, d = s.data || {}, st = d.settings || {}, sys = s.system || d.system || {}, defaults = d.defaults || {};
  const isAdmin = state.session.role === 'admin';
  const dis = isAdmin ? '' : 'disabled';
  const gb = st.maxLibraryBytes ? (st.maxLibraryBytes / 1024 / 1024 / 1024).toFixed(2) : '';
  view.innerHTML = `
    ${isAdmin ? '' : `<div class="notice mb-24">${icon('lock')}<div><strong>只读模式：</strong>当前账号为只读成员，无法修改运行时设置。</div></div>`}
    <div class="settings-grid">
      <div class="stack">
        <div class="card">
          <div class="card-head bordered"><div><h3 class="card-title">${icon('settings')}下载引擎策略</h3><p class="card-sub">保存后立即生效并持久化，重启服务后仍保留</p></div></div>
          <div class="card-body">
            <form data-submit="save-settings" id="settings-form">
              <div class="setting-row">
                <div class="sr-label"><strong>单章图片并发</strong><span>每章同时下载的图片数量。网络较差时可降低以减少超时，带宽充足时可提高。</span></div>
                <div class="sr-control"><input type="number" id="set-concurrency" min="1" max="32" value="${st.downloadConcurrency}" ${dis}></div>
              </div>
              <div class="setting-row">
                <div class="sr-label"><strong>自动下载收藏</strong><span>App 同步新收藏到 NAS 后自动加入下载队列；关闭后仍可手动推送。</span></div>
                <div class="sr-control"><label class="switch"><input type="checkbox" id="set-auto" ${st.autoDownloadFavorites ? 'checked' : ''} ${dis}><span class="track"></span></label></div>
              </div>
              <div class="setting-row">
                <div class="sr-label"><strong>最大重试次数</strong><span>临时故障（网络抖动、限流、上游 5xx）的自动重试上限。<strong style="color:var(--ok)">0 表示不设上限</strong>，任务会以退避策略持续重试直到完成。</span></div>
                <div class="sr-control"><input type="number" id="set-attempts" min="0" max="1000" value="${st.maxAttempts}" ${dis}><div class="hint">0 = 无限自动重试</div></div>
              </div>
              <div class="setting-row">
                <div class="sr-label"><strong>退避起点（秒）</strong><span>第一次失败后的等待时间，之后每次翻倍，并叠加 ±20% 抖动避免惊群。</span></div>
                <div class="sr-control"><input type="number" id="set-base" min="1" max="86400" value="${st.retryBaseSeconds}" ${dis}></div>
              </div>
              <div class="setting-row">
                <div class="sr-label"><strong>退避封顶（秒）</strong><span>退避等待的最大间隔。默认 1800 秒（30 分钟），长时间故障时任务最多每 30 分钟尝试一次。</span></div>
                <div class="sr-control"><input type="number" id="set-max" min="1" max="86400" value="${st.retryMaxSeconds}" ${dis}></div>
              </div>
              <div class="setting-row">
                <div class="sr-label"><strong>库容量软上限（GB）</strong><span>达到上限后新任务会推迟并定时重试，不会失败或丢失。留空或 0 表示不限制。</span></div>
                <div class="sr-control"><input type="number" id="set-libmax" min="0" step="0.1" value="${esc(gb)}" placeholder="0 = 不限制" ${dis}></div>
              </div>
              <div class="card-pad" style="margin:6px -20px -20px;background:var(--surface-2);border-top:1px solid var(--border);border-radius:0 0 var(--radius) var(--radius)">
                <div class="row between">
                  <div><div class="label">退避序列预览</div><div class="preview-chips" id="retry-preview">${retryPreview(st.retryBaseSeconds, st.retryMaxSeconds).map((x) => `<span class="chip">${esc(x)}</span>`).join('')}</div></div>
                  <div class="btn-group">
                    <button type="button" class="btn ghost" data-action="settings-reset" ${dis}>填入默认值</button>
                    <button type="submit" class="btn primary" ${dis}>${icon('check')}保存设置</button>
                  </div>
                </div>
              </div>
            </form>
          </div>
        </div>
        <div class="card card-pad">
          <h3 class="card-title">${icon('shield')}安全与会话</h3>
          <div class="kv-list mt-16">
            <div class="kv"><span>密码存储</span><b>PBKDF2-HMAC-SHA256 · 310,000 次迭代 · 随机盐</b></div>
            <div class="kv"><span>会话 Cookie</span><b>HttpOnly · SameSite=Lax · 服务端持久化</b></div>
            <div class="kv"><span>写操作保护</span><b>X-CSRF-Token 校验 · 只读角色限制</b></div>
            <div class="kv"><span>登录限流</span><b>10 分钟内 8 次失败后锁定 5 分钟</b></div>
            <div class="kv"><span>静态 API Token</span><b>${state.status && state.status.bootstrapRequired ? '已配置（App 客户端兼容）' : '未配置'}</b></div>
            <div class="kv"><span>默认会话有效期</span><b>${state.status && state.status.sessionHours ? state.status.sessionHours + ' 小时（滑动续期）' : '24 小时（滑动续期）'}</b></div>
            <div class="kv"><span>记住登录有效期</span><b>${state.status && state.status.rememberDays ? state.status.rememberDays + ' 天' : '30 天'}</b></div>
          </div>
        </div>
      </div>
      <div class="stack">
        <div class="card card-pad">
          <h3 class="card-title">${icon('cpu')}运行环境</h3>
          <div class="kv-list mt-16">
            <div class="kv"><span>服务版本</span><b>${esc(sys.version || '—')}</b></div>
            <div class="kv"><span>运行时长</span><b>${fmtDur(sys.uptimeSeconds || 0)}</b></div>
            <div class="kv"><span>Go 版本</span><b>${esc(sys.goVersion || '—')}</b></div>
            <div class="kv"><span>操作系统 / 架构</span><b>${esc(sys.os || '')}/${esc(sys.arch || '')} · ${esc(String(sys.cpu || '—'))} 核</b></div>
            <div class="kv"><span>主机名</span><b>${esc(sys.hostname || '—')}</b></div>
            <div class="kv"><span>并发任务 worker</span><b>${esc(String(sys.workers || '—'))} 个（需重启生效）</b></div>
            <div class="kv"><span>全局源站限速</span><b>${esc(String(sys.globalRPS || '—'))} 请求/秒</b></div>
            <div class="kv"><span>源站代理</span><b>${sys.proxyEnabled ? '已配置' : '直连（未配置代理）'}</b></div>
            <div class="kv"><span>WebDAV 兼容</span><b>${sys.webdavEnabled ? '已启用' : '已关闭'}</b></div>
            <div class="kv"><span>内存占用</span><b>${fmtBytes(sys.memoryAlloc)} / ${fmtBytes(sys.memorySys)}</b></div>
            <div class="kv"><span>Goroutine</span><b>${esc(String(sys.goroutines || '—'))}</b></div>
            <div class="kv"><span>数据库大小</span><b>${fmtBytes(sys.dbBytes)}</b></div>
            <div class="kv"><span>断点缓存占用</span><b>${fmtBytes(sys.partialsBytes)}</b></div>
            <div class="kv"><span>数据目录</span><b class="mono">${esc(sys.dataDir || '—')}</b></div>
            <div class="kv"><span>漫画库目录</span><b class="mono">${esc(sys.libraryDir || '—')}</b></div>
          </div>
        </div>
        <div class="notice">${icon('info')}<div><strong>环境变量配置：</strong>监听地址、数据目录、库目录、代理、WebDAV 凭据、worker 数量与静态 Token 仍由环境变量提供（见 README）。运行时设置保存在数据库 <span class="mono">settings</span> 表，无需重启即可生效。</div></div>
      </div>
    </div>`;
  const preview = () => { const base = Number($('#set-base').value) || 1, max = Number($('#set-max').value) || base; const box = $('#retry-preview'); if (box) box.innerHTML = retryPreview(base, max).map((x) => `<span class="chip">${esc(x)}</span>`).join(''); };
  if (isAdmin) {
    ['#set-base', '#set-max'].forEach((id) => { const el = $(id); if (el) el.addEventListener('input', preview); });
  }
  bindView({
    click: (action) => {
      if (action === 'settings-reset') {
        const f = defaults && Object.keys(defaults).length ? defaults : { downloadConcurrency: 6, autoDownloadFavorites: true, maxAttempts: 0, retryBaseSeconds: 2, retryMaxSeconds: 1800, maxLibraryBytes: 0 };
        $('#set-concurrency').value = f.downloadConcurrency; $('#set-auto').checked = !!f.autoDownloadFavorites; $('#set-attempts').value = f.maxAttempts; $('#set-base').value = f.retryBaseSeconds; $('#set-max').value = f.retryMaxSeconds; $('#set-libmax').value = f.maxLibraryBytes ? (f.maxLibraryBytes / 1073741824).toFixed(2) : ''; preview();
        toast('已填入默认值，点击「保存设置」后生效', 'info');
      }
    },
    submit: async (kind, form) => {
      if (kind !== 'save-settings') return;
      const gbVal = $('#set-libmax').value.trim();
      const body = {
        downloadConcurrency: Number($('#set-concurrency').value),
        autoDownloadFavorites: $('#set-auto').checked,
        maxAttempts: Number($('#set-attempts').value),
        retryBaseSeconds: Number($('#set-base').value),
        retryMaxSeconds: Number($('#set-max').value),
        maxLibraryBytes: gbVal === '' ? 0 : Math.round(Number(gbVal) * 1073741824),
      };
      const btn = form.querySelector('button[type=submit]'); btn.disabled = true; const old = btn.innerHTML; btn.innerHTML = `<span class="spinner"></span>保存中…`;
      try { const r = await api('/api/v1/admin/settings', { method: 'PUT', body }); toast('设置已保存并立即生效', 'ok'); state.settings.data.settings = r.settings; loadSettings(state.seq); }
      catch (e) { toast(e.message, 'err', 5000); btn.disabled = false; btn.innerHTML = old; }
    },
  });
}

// ============================================================
// misc global helpers
// ============================================================
async function reloadCurrent() {
  if (!state.session) return;
  const r = ROUTES[state.route.name] || ROUTES.overview;
  try { await r.load(state.seq, state.route.params); } catch (e) { toast(e.message, 'err'); }
}

function handleKey(e) {
  if (e.key === 'Escape') {
    if (modalRoot.firstElementChild) { closeModal(false); }
    else if (drawerRoot.firstElementChild) closeDrawer();
    else if ($('#app-shell').classList.contains('nav-open')) $('#app-shell').classList.remove('nav-open');
  }
}

function bindGlobal() {
  $('#theme-btn').addEventListener('click', () => applyTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark'));
  $('#refresh-btn').addEventListener('click', () => { if (state.session) route(); });
  $('#logout-btn').addEventListener('click', async () => { if (await confirmDialog({ title: '退出登录', message: '确定退出当前账号？', confirmText: '退出登录' })) logout(); });
  $('#menu-btn').addEventListener('click', () => $('#app-shell').classList.add('nav-open'));
  $('#sidebar-close').addEventListener('click', () => $('#app-shell').classList.remove('nav-open'));
  $('#sidebar-scrim').addEventListener('click', () => $('#app-shell').classList.remove('nav-open'));
  window.addEventListener('hashchange', () => { if (state.session) route(); });
  document.addEventListener('keydown', handleKey);
  // 图片加载失败的统一降级（不使用内联事件，兼容严格 CSP）
  window.addEventListener('error', (e) => {
    const t = e.target;
    if (!t || t.tagName !== 'IMG') return;
    if (t.dataset.readerPage) t.classList.add('failed');
    else if (t.classList.contains('library-table-cover')) t.style.visibility = 'hidden';
    else t.style.display = 'none';
  }, true);
  document.addEventListener('visibilitychange', () => { if (!document.hidden && state.session && !state.sse) connectSSE(); });
  setInterval(tickCountdowns, 1000);
  // 兜底轮询：SSE 断开时保持总览数据更新
  setInterval(() => {
    if (!state.session || document.hidden) return;
    if (state.route.name === 'overview' && (!state.sse || state.sseState !== 'online')) loadOverview(state.seq, { silent: true }).catch(() => {});
  }, 10000);
}

async function boot() {
  initTheme();
  bindGlobal();
  try {
    const status = await api('/api/v1/auth/status', { noAuthRedirect: true });
    state.status = status;
    if (status.authenticated) {
      state.session = { user: status.user, csrfToken: status.csrfToken, kind: 'session', role: status.user.role, username: status.user.username, expiresAt: status.expiresAt };
      $('#login-view').hidden = true;
      $('#app-shell').hidden = false;
      fillUserCard();
      connectSSE();
      await route();
    } else {
      showLogin(status);
    }
  } catch (e) {
    showLogin({ setupRequired: false, version: '__VERSION__' });
    const card = $('#login-card');
    if (card) card.insertAdjacentHTML('afterbegin', `<div class="alert err" style="margin-bottom:14px">${icon('alert')}<div>无法连接服务：${esc(e.message)}</div></div>`);
  }
}

boot();
})();
