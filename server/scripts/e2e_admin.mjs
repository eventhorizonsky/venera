// Headless Chromium smoke/E2E test for the Venera NAS admin console.
// Uses the Chrome DevTools Protocol directly (no npm dependencies).
// Usage: node scripts/e2e_admin.mjs <baseUrl> <outDir> [debugPort]
import fs from 'node:fs';
import path from 'node:path';

const baseUrl = (process.argv[2] || 'http://127.0.0.1:18765').replace(/\/$/, '');
const outDir = process.argv[3] || path.join(process.env.TEMP || '.', 'venera-e2e', 'shots');
const debugPort = Number(process.argv[4] || 9333);
const bootstrapToken = process.env.E2E_BOOTSTRAP_TOKEN || 'e2e-bootstrap-token-123';
fs.mkdirSync(outDir, { recursive: true });

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const log = (...a) => console.log('[e2e]', ...a);

async function getPageTarget() {
  for (let i = 0; i < 30; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${debugPort}/json/list`)).json();
      const page = list.find((t) => t.type === 'page');
      if (page) return page;
    } catch (_) {}
    await sleep(300);
  }
  throw new Error('no page target on CDP');
}

const target = await getPageTarget();
const ws = new WebSocket(target.webSocketDebuggerUrl);
await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject; });
let seq = 0;
const pending = new Map();
const consoleErrors = [];
const exceptions = [];
const failedRequests = [];
ws.onmessage = (ev) => {
  const msg = JSON.parse(ev.data);
  if (msg.id && pending.has(msg.id)) {
    const p = pending.get(msg.id); pending.delete(msg.id);
    if (msg.error) p.reject(new Error(msg.error.message)); else p.resolve(msg.result);
    return;
  }
  if (msg.method === 'Runtime.consoleAPICalled' && msg.params.type === 'error') {
    consoleErrors.push(msg.params.args.map((a) => a.value || a.description || '').join(' '));
  } else if (msg.method === 'Runtime.exceptionThrown') {
    exceptions.push(msg.params.exceptionDetails.exception?.description || msg.params.exceptionDetails.text);
  } else if (msg.method === 'Network.responseReceived' && msg.params.response.status >= 400) {
    const u = msg.params.response.url;
    if (!u.endsWith('/favicon.ico')) failedRequests.push(`${msg.params.response.status} ${u}`);
  }
};
function send(method, params = {}) {
  return new Promise((resolve, reject) => {
    const id = ++seq;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params }));
  });
}
async function evalJS(expression) {
  const r = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true, userGesture: true });
  if (r.exceptionDetails) {
    throw new Error('page eval failed: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
  }
  return r.result.value;
}
async function waitFor(expr, timeout = 20000, label = '') {
  const start = Date.now();
  while (Date.now() - start < timeout) {
    try { if (await evalJS(`!!(${expr})`)) return true; } catch (_) {}
    await sleep(150);
  }
  throw new Error(`timeout waiting for ${label || expr}`);
}
async function screenshot(name) {
  const r = await send('Page.captureScreenshot', { format: 'png', fromSurface: true });
  const file = path.join(outDir, name);
  fs.writeFileSync(file, Buffer.from(r.data, 'base64'));
  log('screenshot', file);
}
async function navigate(url) {
  await send('Page.navigate', { url });
  await sleep(500);
}
async function setValue(sel, value) {
  await evalJS(`(() => { const el = document.querySelector(${JSON.stringify(sel)}); if (!el) throw new Error('missing ${sel}'); el.focus(); el.value = ${JSON.stringify(value)}; el.dispatchEvent(new Event('input', { bubbles: true })); return true; })()`);
}
async function assert(cond, msg) { if (!cond) throw new Error('ASSERT: ' + msg); }

await send('Page.enable');
await send('Runtime.enable');
await send('Log.enable');
await send('Network.enable');
await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false });

// ---------- 1. setup page ----------
await navigate(baseUrl + '/admin/');
await waitFor(`document.querySelector('#setup-form, #login-form, #app-shell:not([hidden])')`, 15000, 'setup, login or app shell');
if (await evalJS(`!!document.querySelector('#app-shell') && !document.querySelector('#app-shell').hidden`)) {
  log('already authenticated (persisted session)');
} else if (await evalJS(`!!document.querySelector('#setup-form')`)) {
  await screenshot('01-setup.png');
  await setValue('#su-user', 'admin');
  await setValue('#su-pass', 'AdminPass123');
  await setValue('#su-pass2', 'AdminPass123');
  await setValue('#su-boot', bootstrapToken);
  await evalJS(`document.querySelector('#setup-form button[type=submit]').click()`);
} else {
  await setValue('#lg-user', 'admin');
  await setValue('#lg-pass', 'AdminPass123');
  await evalJS(`document.querySelector('#login-form button[type=submit]').click()`);
}
await waitFor(`document.querySelector('#app-shell') && !document.querySelector('#app-shell').hidden`, 15000, 'app shell after setup');
await waitFor(`document.querySelector('#live-downloads')`, 15000, 'overview content');
await sleep(600);
await screenshot('02-overview-initial.png');
log('setup + overview OK');

// ---------- 2. seed demo data via API (session cookie + CSRF) ----------
const csrf = await evalJS(`fetch('/api/v1/auth/me').then(r => r.json()).then(d => d.csrfToken)`);
assert(csrf && csrf.length > 10, 'csrf token from /auth/me');
const seedStatus = await evalJS(`(async () => {
  const csrf = ${JSON.stringify(csrf)};
  const headers = { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf };
  const put = await fetch('/api/v1/admin/settings', { method: 'PUT', headers, body: JSON.stringify({ maxAttempts: 1, retryBaseSeconds: 1, retryMaxSeconds: 30, downloadConcurrency: 4, autoDownloadFavorites: true, maxLibraryBytes: 0 }) });
  const ops = [];
  for (let i = 1; i <= 8; i++) ops.push({ type: 'fav.add', payload: { folder: '示例收藏夹', source: 'demo', comicId: 'demo-' + i, title: ['星海旅人','雨夜书店','机械之心','远山来信','无声剧场','午夜列车','夏日回声','纸上王国'][i-1] + ' · 示例漫画', author: 'Demo Author' } });
  ops.push({ type: 'source.data', payload: { source: 'baihehui', data: {} } });
  ops.push({ type: 'source.data', payload: { source: 'ehentai', data: {} } });
  const push = await fetch('/api/v1/sync/push', { method: 'POST', headers, body: JSON.stringify({ clientId: 'demo-client-001', deviceName: 'Pixel 9 · 客厅平板', lamport: Date.now(), ops }) });
  const pushBody = await push.json();
  const list = await (await fetch('/api/v1/admin/jobs?limit=50')).json();
  const jobs = list.jobs || [];
  // pause a few and cancel one so every state is represented
  const byTitle = (kw) => jobs.find(j => (j.title || '').includes(kw));
  const pauseIds = ['远山来信','无声剧场','午夜列车','夏日回声'].map(k => byTitle(k)).filter(Boolean).map(j => j.id);
  const cancelIds = [byTitle('纸上王国')].filter(Boolean).map(j => j.id);
  let paused = 0, cancelled = 0;
  if (pauseIds.length) paused = (await (await fetch('/api/v1/admin/jobs/bulk', { method: 'POST', headers, body: JSON.stringify({ action: 'pause', ids: pauseIds }) })).json()).affected;
  if (cancelIds.length) cancelled = (await (await fetch('/api/v1/admin/jobs/bulk', { method: 'POST', headers, body: JSON.stringify({ action: 'cancel', ids: cancelIds }) })).json()).affected;
  return { put: put.status, push: push.status, pushBody, total: jobs.length, paused, cancelled };
})()`);
log('seed', JSON.stringify(seedStatus));
await sleep(4500); // let two jobs fail through the retry policy (maxAttempts=1)
const finalize = await evalJS(`(async () => {
  const csrf = ${JSON.stringify(csrf)};
  const headers = { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf };
  const put = await fetch('/api/v1/admin/settings', { method: 'PUT', headers, body: JSON.stringify({ maxAttempts: 0, retryBaseSeconds: 2, retryMaxSeconds: 1800, downloadConcurrency: 6, autoDownloadFavorites: true, maxLibraryBytes: 0 }) });
  const jobs = await (await fetch('/api/v1/admin/jobs?limit=50')).json();
  const counts = jobs.counts || {};
  return { put: put.status, counts };
})()`);
log('counts after seed', JSON.stringify(finalize));

// ---------- 3. overview with data ----------
await evalJS(`location.hash = '#/library'`);
await sleep(400);
await evalJS(`location.hash = '#/overview'`);
await waitFor(`document.querySelector('#live-downloads')`, 15000, 'overview reload');
await sleep(1000);
await screenshot('03-overview-data.png');
const overviewText = await evalJS(`document.querySelector('#view').innerText`);
assert(overviewText.includes('运行概览'), 'overview heading');
assert(overviewText.includes('队列分布'), 'queue distribution card');

// ---------- 4. jobs page ----------
await evalJS(`document.querySelector('.nav-item[data-route="jobs"]').click()`);
await waitFor(`document.querySelector('#job-tabs')`, 15000, 'jobs page');
await sleep(700);
await screenshot('04-jobs.png');
const rowCount = await evalJS(`document.querySelectorAll('#view tr[data-job-id]').length`);
log('jobs rows', rowCount);
assert(rowCount >= 5, 'expected seeded jobs in table, got ' + rowCount);
// filter by failed tab
await evalJS(`[...document.querySelectorAll('#job-tabs .tab')].find(b => b.textContent.includes('失败')).click()`);
await sleep(700);
await screenshot('05-jobs-failed-filter.png');
const failedRows = await evalJS(`document.querySelectorAll('#view tr[data-job-id]').length`);
log('failed rows', failedRows);
// open first row's detail drawer
await evalJS(`(() => { const tr = document.querySelector('#view tr[data-job-id]'); if (!tr) throw new Error('no job row'); tr.click(); return true; })()`);
await waitFor(`document.querySelector('.drawer-panel .drawer-head h2')`, 10000, 'job drawer');
await sleep(600);
await screenshot('06-job-drawer.png');
const drawerText = await evalJS(`document.querySelector('.drawer-panel').innerText`);
assert(drawerText.includes('事件时间线'), 'drawer timeline present');
await evalJS(`document.querySelector('.drawer-panel [data-close-drawer]').click()`);
await sleep(300);

// ---------- 5. other pages ----------
const pages = [
  ['library', '07-library.png', '#view .library-grid, #view .table-wrap, #view .empty'],
  ['sources', '08-sources.png', '.source-grid, #view .empty'],
  ['clients', '09-clients.png', '#view .table-wrap, #view .empty'],
  ['maintenance', '10-maintenance.png', '.tool-grid'],
  ['accounts', '11-accounts.png', '[data-action="acc-tab"]'],
  ['audit', '12-audit.png', '#view .table-wrap, #view .empty'],
  ['settings', '13-settings.png', '#settings-form'],
];
for (const [route, shot, sel] of pages) {
  await evalJS(`location.hash = '#/${route}'`);
  await waitFor(`document.querySelector(${JSON.stringify(sel)})`, 20000, route + ' page');
  await sleep(700);
  await screenshot(shot);
  log('page ok:', route);
}
// accounts sessions tab
await evalJS(`location.hash = '#/accounts'`);
await waitFor(`document.querySelector('[data-action="acc-tab"]')`, 15000, 'accounts page again');
await sleep(400);
await evalJS(`document.querySelector('[data-action="acc-tab"][data-tab="sessions"]').click()`);
await sleep(500);
await screenshot('14-accounts-sessions.png');

// ---------- 6. light theme overview ----------
const themeBefore = await evalJS(`document.documentElement.dataset.theme`);
await evalJS(`document.querySelector('#theme-btn').click()`);
await evalJS(`location.hash = '#/overview'`);
await waitFor(`document.querySelector('#live-downloads')`, 15000, 'overview light');
await sleep(700);
const themeAfter = await evalJS(`document.documentElement.dataset.theme`);
assert(themeAfter !== themeBefore, 'theme should toggle');
await screenshot(`15-overview-${themeAfter}.png`);
// 保证后续截图为深色主题
if (themeAfter !== 'dark') { await evalJS(`document.querySelector('#theme-btn').click()`); await sleep(300); }

// ---------- 7. logout -> login screen -> login ----------
await evalJS(`document.querySelector('#logout-btn').click()`);
await waitFor(`document.querySelector('[data-modal-confirm]')`, 5000, 'logout confirm');
await evalJS(`document.querySelector('[data-modal-confirm]').click()`);
await waitFor(`document.querySelector('#login-form')`, 10000, 'login form');
await screenshot('16-login.png');
await setValue('#lg-user', 'admin');
await setValue('#lg-pass', 'AdminPass123');
await evalJS(`document.querySelector('#login-form button[type=submit]').click()`);
await waitFor(`document.querySelector('#app-shell') && !document.querySelector('#app-shell').hidden`, 15000, 'app shell after login');
await waitFor(`document.querySelector('#live-downloads')`, 15000, 'overview after login');
await sleep(600);
log('logout + login OK');

// ---------- 8. mobile viewport sanity ----------
await send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true });
await sleep(400);
await screenshot('17-overview-mobile.png');
await evalJS(`document.querySelector('#menu-btn').click()`);
await sleep(350);
await screenshot('18-mobile-nav.png');
const navOpen = await evalJS(`document.querySelector('#app-shell').classList.contains('nav-open')`);
assert(navOpen, 'mobile nav opens');
await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false });

// ---------- report ----------
log('consoleErrors', JSON.stringify(consoleErrors));
log('exceptions', JSON.stringify(exceptions));
log('failedRequests', JSON.stringify(failedRequests.filter((u) => !u.includes('/api/v1/auth/status'))));
if (consoleErrors.length || exceptions.length) {
  throw new Error('browser reported console errors / exceptions');
}
log('ALL OK');
ws.close();
process.exit(0);
