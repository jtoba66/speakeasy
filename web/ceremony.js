'use strict';
// Trusted setup contribution page. The coordinator (speakeasy ceremony serve)
// queues contributors and verifies every upload; the contribution itself
// runs gnark's phase 2 code compiled to WebAssembly in worker.js, with
// randomness from crypto.getRandomValues that never leaves the worker.
// The page shows exactly one state at a time in #panel: idle, queued,
// turn, done, failed or closed.
const $ = (id) => document.getElementById(id);
let token = '';
let myName = '';
let circuits = [];
let working = false;
let state = 'loading';
let lastCount = -1;

function setState(s) {
  state = s;
  $('panel').dataset.state = s;
  $('c-name').disabled = s !== 'idle';
  $('c-join').disabled = s !== 'idle';
}

function log(msg, kind = 'info') {
  const p = document.createElement('p');
  p.className = kind;
  p.textContent = `${new Date().toLocaleTimeString()}  ${msg}`;
  $('log').prepend(p);
}

function setNet(text, kind) {
  $('net-text').textContent = text;
  $('net').className = `net ${kind}`;
}

const worker = new Worker('worker.js');
const pending = new Map();
let seq = 0;
worker.onmessage = (e) => {
  const { id, result, error } = e.data;
  const p = pending.get(id);
  if (!p) return;
  pending.delete(id);
  error ? p.reject(new Error(error)) : p.resolve(result);
};
function wasm(fn, ...args) {
  return new Promise((resolve, reject) => {
    const id = ++seq;
    pending.set(id, { resolve, reject });
    worker.postMessage({ id, fn, args });
  });
}

async function api(path, opts = {}) {
  const r = await fetch(path, opts);
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || `HTTP ${r.status}`);
  return j;
}

const when = (t) => new Date(t).toLocaleString(undefined, { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', timeZoneName: 'short' });
function untilText(t) {
  const ms = new Date(t) - Date.now();
  if (ms <= 0) return 'now';
  const m = Math.floor(ms / 60000), d = Math.floor(m / 1440), h = Math.floor((m % 1440) / 60);
  if (d > 0) return `in ${d} day${d === 1 ? '' : 's'} ${h} h`;
  if (h > 0) return `in ${h} h ${m % 60} min`;
  const s = Math.floor(ms / 1000);
  return `in ${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}
function ordinal(n) {
  const s = n % 100 >= 11 && n % 100 <= 13 ? 'th' : ({ 1: 'st', 2: 'nd', 3: 'rd' }[n % 10] || 'th');
  return `${n}${s}`;
}

function renderChain(n) {
  const box = $('c-chain');
  const show = Math.min(n, 40);
  box.textContent = '';
  for (let i = 0; i < show; i++) {
    const b = document.createElement('i');
    if (lastCount >= 0 && i >= show - (n - lastCount) && n > lastCount) b.className = 'new';
    box.append(b);
  }
  if (n > show) {
    const more = document.createElement('i');
    more.className = 'more';
    more.textContent = `+${n - show}`;
    box.append(more);
  }
  lastCount = n;
}

function renderLog(list) {
  const tb = $('c-log');
  tb.textContent = '';
  if (!list.length) {
    const td = tb.insertRow().insertCell(); td.colSpan = 4; td.className = 'muted'; td.textContent = 'No contributions yet.';
    return;
  }
  for (const c of [...list].reverse()) {
    const tr = tb.insertRow();
    tr.insertCell().textContent = String(c.n);
    tr.insertCell().textContent = c.name;
    const t = tr.insertCell(); t.className = 'muted'; t.textContent = new Date(c.time).toLocaleString();
    const h = tr.insertCell(); h.className = 'mono';
    for (const [k, v] of Object.entries(c.sha256)) {
      const s = document.createElement('div');
      const b = document.createElement('b');
      b.textContent = k;
      s.append(b, `${v.slice(0, 16)}…`);
      s.title = v;
      h.append(s);
    }
  }
}

let plan = null;
let closedInfo = null;
function renderPlan(st) {
  plan = st.plan || null;
  closedInfo = st.closed || null;
  $('plan-card').hidden = !plan;
  $('noplan-card').hidden = !!plan;
  if (closedInfo) {
    $('c-closes-k').textContent = 'Closed';
    $('c-closes').textContent = new Date(closedInfo.time).toLocaleString();
  } else if (plan) {
    $('c-closes-k').textContent = 'Closes';
    $('c-closes').textContent = untilText(plan.closes_at);
  }
  if (!plan) return;
  if (closedInfo) {
    $('p-closes-k').textContent = 'Closed';
    $('p-closes').textContent = `${when(closedInfo.time)} with ${closedInfo.contributions} contributions`;
    $('p-left').textContent = '';
  } else {
    $('p-closes-k').textContent = 'Open until';
    $('p-closes').textContent = when(plan.closes_at);
    $('p-left').textContent = `(${untilText(plan.closes_at)})`;
  }
  const have = st.contributions.length, need = plan.min_contributions;
  $('p-min').textContent = have >= need ? `at least ${need} (reached: ${have})` : `at least ${need} (${have} so far)`;
  $('p-beacon').textContent = `${plan.beacon.network} round ${plan.beacon.round}, due ${when(plan.beacon.time)}`;
  $('p-beacon-link').href = plan.beacon.url;
  const box = $('p-start');
  box.textContent = '';
  for (const [c, h] of Object.entries(plan.start_sha256)) {
    const d = document.createElement('div');
    d.textContent = `${c} ${h}`;
    box.append(d);
  }
}
setInterval(() => {
  if (plan && !closedInfo) {
    $('p-left').textContent = `(${untilText(plan.closes_at)})`;
    $('c-closes').textContent = untilText(plan.closes_at);
  }
}, 1000);

async function refresh() {
  try {
    const st = await api('api/status', token ? { headers: { 'X-Ceremony-Token': token } } : {});
    circuits = st.circuits;
    $('c-count').textContent = String(st.contributions.length);
    $('c-queue').textContent = String(st.queue);
    $('c-current').textContent = st.current || 'nobody';
    renderChain(st.contributions.length);
    renderLog(st.contributions);
    renderPlan(st);
    $('c-cli').textContent = st.installer || `speakeasy ceremony contribute2 -coordinator ${location.origin}`;
    setNet(st.open ? 'Ceremony open' : 'Ceremony closed', st.open ? 'ok' : 'warn');
    if (!st.open && !working && state !== 'done') {
      const n = st.contributions.length;
      $('closed-text').textContent = plan
        ? `It closed with ${n} contribution${n === 1 ? '' : 's'}. The keys are sealed with ${plan.beacon.network} round ${plan.beacon.round} (due ${when(plan.beacon.time)}). Thank you to everyone who took part.`
        : `It closed with ${n} contribution${n === 1 ? '' : 's'}. Thank you to everyone who took part.`;
      token = '';
      setState('closed');
    } else if (state === 'loading') {
      setState('idle');
    }
    return st;
  } catch (err) {
    setNet('Coordinator unreachable', 'bad');
    throw err;
  }
}

function circuitRows() {
  const ol = $('c-steps');
  ol.textContent = '';
  const rows = {};
  for (const c of circuits) {
    const li = document.createElement('li');
    const name = document.createElement('span'); name.className = 'cname'; name.textContent = c;
    const bar = document.createElement('div'); bar.className = 'bar'; bar.append(document.createElement('span'));
    const what = document.createElement('span'); what.className = 'what'; what.textContent = 'waiting';
    li.append(name, bar, what);
    ol.append(li);
    rows[c] = li;
  }
  // set(circuit, class, text, fraction or null for an indefinite bar)
  return (c, cls, text, frac) => {
    const li = rows[c];
    li.className = `${cls}${frac === null ? ' busy' : ''}`;
    li.querySelector('.what').textContent = text;
    if (typeof frac === 'number') li.querySelector('.bar span').style.width = `${Math.round(frac * 100)}%`;
  };
}

async function download(url, onProgress) {
  const r = await fetch(url, { headers: { 'X-Ceremony-Token': token } });
  if (!r.ok) throw new Error(`download: HTTP ${r.status}`);
  const total = Number(r.headers.get('Content-Length')) || 0;
  const reader = r.body.getReader();
  const chunks = [];
  let got = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    chunks.push(value);
    got += value.length;
    if (total) onProgress(got, total);
  }
  const out = new Uint8Array(got);
  let o = 0;
  for (const c of chunks) { out.set(c, o); o += c.length; }
  return out;
}

// expectedHead is the public hash of the state the next contribution must
// build on: the last logged one, or the announced starting state.
function expectedHead(st, c) {
  const n = st.contributions.length;
  if (n) return st.contributions[n - 1].sha256[c];
  return st.plan ? st.plan.start_sha256[c] : '';
}
async function sha256hex(bytes) {
  if (!crypto.subtle) return '';
  const d = new Uint8Array(await crypto.subtle.digest('SHA-256', bytes));
  return Array.from(d, (b) => b.toString(16).padStart(2, '0')).join('');
}

let clockTimer = 0;
function startClock(deadline) {
  clearInterval(clockTimer);
  const tick = () => {
    const ms = Math.max(0, new Date(deadline) - Date.now());
    const s = Math.floor(ms / 1000);
    $('c-deadline').textContent = `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')} left`;
    $('c-deadline').classList.toggle('low', s < 180);
  };
  tick();
  clockTimer = setInterval(tick, 1000);
}

async function contribute(st) {
  working = true;
  setState('turn');
  if (st.deadline) startClock(st.deadline);
  const set = circuitRows();
  const mb = (n) => (n / 1e6).toFixed(1);
  let entry = null;
  let cur = '';
  try {
    for (const c of circuits) {
      cur = c;
      set(c, 'doing', 'downloading', 0);
      const data = await download(`api/head/${c}`, (g, t) => set(c, 'doing', `downloading ${mb(g)} / ${mb(t)} MB`, (g / t) * 0.3));
      const want = expectedHead(st, c);
      const got = want ? await sha256hex(data) : '';
      if (want && got && got !== want) throw new Error('The coordinator sent a state that does not match the public log, so nothing was contributed. Please tell the organizers.');
      set(c, 'doing', 'adding your randomness', null);
      const res = await wasm('ceremonyContribute', data);
      set(c, 'doing', 'uploading', 0.8);
      const up = await api(`api/contribute/${c}`, { method: 'POST', headers: { 'Content-Type': 'application/octet-stream', 'X-Ceremony-Token': token }, body: res.state });
      set(c, 'done', 'accepted', 1);
      if (up.contribution) entry = up.contribution;
    }
    if (!entry) throw new Error('every upload was accepted but no contribution was recorded');
    finish(entry);
  } catch (err) {
    if (cur) set(cur, 'fail', 'failed', 1);
    fail(err.message === 'Failed to fetch' ? 'The connection to the coordinator dropped during your turn.' : err.message);
  } finally {
    working = false;
    clearInterval(clockTimer);
  }
}

function fail(msg) {
  log(msg, 'error');
  if (token) api('api/leave', { method: 'POST', headers: { 'X-Ceremony-Token': token } }).catch(() => {});
  token = '';
  $('fail-text').textContent = `${msg} Nothing of yours was kept. You can join the line again.`;
  setState('failed');
  refresh().catch(() => {});
}

function finish(entry) {
  token = '';
  $('d-n').textContent = `#${entry.n}`;
  $('d-attest').value = [
    `I contributed to the Speakeasy trusted setup as contribution #${entry.n}, "${entry.name}", at ${entry.time}.`,
    'My randomness was made in my browser and thrown away.',
    ...Object.entries(entry.sha256).map(([c, h]) => `${c}: ${h}`),
  ].join('\n');
  log(`Contribution #${entry.n} accepted. Thank you!`, 'ok');
  setState('done');
  refresh().catch(() => {});
}

async function join(name) {
  if (!name) { $('c-name').focus(); log('Enter a name or handle.', 'error'); return; }
  setState('queued');
  $('wait-title').textContent = 'Joining…';
  $('wait-text').textContent = '';
  try {
    const r = await api('api/join', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name }) });
    token = r.token;
    myName = name;
    log(`Joined the line as "${name}".`);
    poll();
  } catch (err) {
    log(err.message, 'error');
    setState('idle');
    if (/closed/.test(err.message)) refresh().catch(() => {});
  }
}

async function poll() {
  let misses = 0;
  while (token && !working) {
    try {
      const st = await refresh();
      misses = 0;
      if (!token) return;
      if (st.position === 0) {
        await contribute(st);
        return;
      }
      if (st.position === -2) {
        fail('The coordinator took you out of the line. Ask the organizers before joining again.');
        return;
      }
      if (st.position < 0) {
        fail('Your place in line was lost (the ceremony closed, the coordinator restarted, or your turn passed).');
        return;
      }
      $('wait-title').textContent = st.position === 1 ? 'You are next' : 'You are in line';
      const ahead = st.position - 1;
      $('wait-text').textContent = '';
      const b = document.createElement('b');
      b.textContent = st.position === 1 ? 'Next' : ordinal(st.position);
      $('wait-text').append(b, ` Position ${st.position}. ${ahead === 0 ? 'Nobody' : ahead === 1 ? 'One person' : `${ahead} people`} ahead of you${st.current ? `; ${st.current} is contributing now` : ''}.`);
    } catch (err) {
      if (++misses === 1) log(`Lost contact with the coordinator; retrying (${err.message}).`, 'error');
    }
    await new Promise((r) => setTimeout(r, 3000));
  }
}

async function leave() {
  if (!token) return;
  await api('api/leave', { method: 'POST', headers: { 'X-Ceremony-Token': token } }).catch(() => {});
  token = '';
  log('Left the line.');
  setState('idle');
  refresh().catch(() => {});
}

$('join-form').onsubmit = (e) => { e.preventDefault(); join($('c-name').value.trim()); };
$('c-leave').onclick = leave;
$('c-retry').onclick = () => (myName ? join(myName) : setState('idle'));
$('d-again').onclick = () => setState('idle');
$('d-copy').onclick = async () => {
  try { await navigator.clipboard.writeText($('d-attest').value); $('d-copy').textContent = 'Copied'; setTimeout(() => { $('d-copy').textContent = 'Copy'; }, 1500); } catch { log('Copy failed; select the text instead.', 'error'); }
};
// Leaving the page forfeits the place in line (the token lives only in
// memory), so warn while queued or contributing.
window.addEventListener('beforeunload', (e) => { if (working || token) { e.preventDefault(); e.returnValue = ''; } });
setState('loading');
refresh().catch(() => {});
setInterval(() => { if (!token || working) refresh().catch(() => {}); }, 8000);
