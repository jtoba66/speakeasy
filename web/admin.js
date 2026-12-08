'use strict';
// Coordinator dashboard. Reads GET /api/admin every 2 s with the admin
// token (kept in sessionStorage, sent only to this origin) and offers the
// operator actions: end the current turn, remove someone, close.
const $ = (id) => document.getElementById(id);
let tok = sessionStorage.getItem('ceremony-admin') || '';
let view = null;

async function call(method, path, body) {
  const r = await fetch(path, { method, cache: 'no-store', headers: { 'X-Admin-Token': tok, 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) { const e = new Error(j.error || `HTTP ${r.status}`); e.status = r.status; throw e; }
  return j;
}

const t = (s) => new Date(s).toLocaleTimeString();
const when = (s) => new Date(s).toLocaleString(undefined, { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', timeZoneName: 'short' });
function ago(s) {
  const d = Math.max(0, Math.floor((Date.now() - new Date(s)) / 1000));
  if (d < 60) return `${d}s`;
  if (d < 3600) return `${Math.floor(d / 60)}m`;
  return `${Math.floor(d / 3600)}h ${Math.floor((d % 3600) / 60)}m`;
}
function until(s) {
  const ms = new Date(s) - Date.now();
  if (ms <= 0) return 'now';
  const m = Math.floor(ms / 60000), d = Math.floor(m / 1440), h = Math.floor((m % 1440) / 60);
  if (d) return `in ${d}d ${h}h`;
  if (h) return `in ${h}h ${m % 60}m`;
  return `in ${m}m ${Math.floor(ms / 1000) % 60}s`;
}
function el(tag, cls, text) { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; }
function setNet(text, kind) { $('net-text').textContent = text; $('net').className = `net ${kind}`; }

function render(v) {
  view = v;
  const n = v.contributions.length;
  $('a-state').textContent = v.open ? 'Open' : 'Closed';
  $('a-title').textContent = v.open ? 'Ceremony in progress' : 'Ceremony closed';
  $('a-sub').textContent = v.plan
    ? (v.open ? `Closes ${when(v.plan.closes_at)} (${until(v.plan.closes_at)}). Sealed with ${v.plan.beacon.network} round ${v.plan.beacon.round}.` : `Closed ${v.closed ? when(v.closed.time) : ''}. Seal after ${v.plan.beacon.network} round ${v.plan.beacon.round} is out (${when(v.plan.beacon.time)}): speakeasy ceremony seal2.`)
    : 'No plan announced: a test run with no closing time or beacon.';
  $('a-skip').disabled = !v.turn;
  $('a-close').disabled = !v.open;
  $('a-count').textContent = String(n);
  $('a-queue').textContent = String(v.queue.length);
  $('a-rej').textContent = String(v.rejected);
  $('a-slot').textContent = `${Math.round(v.slot / 6e10)} min`;
  $('a-need').textContent = v.plan ? (n >= v.plan.min_contributions ? `Enough to seal (needs ${v.plan.min_contributions}).` : `${v.plan.min_contributions - n} more needed to seal.`) : '';
  const chain = $('a-chain'); chain.textContent = '';
  for (let i = 0; i < Math.min(n, 40); i++) chain.append(el('i'));

  const clock = $('a-clock');
  if (v.turn) {
    const s = Math.max(0, Math.floor((new Date(v.turn.deadline) - Date.now()) / 1000));
    clock.textContent = `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')} left`;
    clock.classList.toggle('low', s < 180);
  }
  clock.hidden = !v.turn;
  const box = $('a-turn'); box.textContent = '';
  if (v.turn) {
    const tr = v.turn;
    const head = el('div', 'big-line');
    head.append(el('span', 'spinner'), el('h2', '', tr.name));
    box.append(head);
    const status = tr.verifying ? 'Checking an upload' : tr.active ? 'Downloading and contributing' : 'Has not started yet (the turn passes on after 3 minutes idle)';
    box.append(el('p', 'lede', `${status}. Turn started ${t(tr.started)}, id ${tr.id}.`));
    const ol = el('ol', 'circuits');
    for (const c of v.circuits) {
      const done = tr.uploaded.includes(c);
      const li = el('li', done ? 'done' : 'doing');
      const bar = el('div', 'bar'); bar.append(el('span'));
      li.append(el('span', 'cname', c), bar, el('span', 'what', done ? 'uploaded, verified' : 'in progress'));
      ol.append(li);
    }
    box.append(ol);
  } else {
    box.append(el('p', 'lede', v.open ? 'Nobody holds the turn. The next person to join starts right away.' : 'Closed: no more turns.'));
  }

  const line = $('a-line'); line.textContent = '';
  if (!v.queue.length) line.append(el('li', 'muted', 'Nobody waiting.'));
  v.queue.forEach((s, i) => {
    const li = el('li');
    const who = el('div');
    who.append(el('b', '', `${i + 1}. ${s.name}`), el('span', 'muted', `  waiting ${ago(s.joined)} · id ${s.id}`));
    const rm = el('button', 'secondary small', 'Remove');
    rm.onclick = async () => {
      if (!confirm(`Remove ${s.name} from the line?`)) return;
      try { await call('POST', 'api/admin/remove', { id: s.id }); refresh(); } catch (e) { alert(e.message); }
    };
    li.append(who, rm);
    line.append(li);
  });

  const ev = $('a-events'); ev.textContent = '';
  if (!v.events.length) ev.append(el('li', 'muted', 'Nothing yet.'));
  for (const e of v.events.slice(0, 40)) {
    const li = el('li', `ev-${e.kind}`);
    li.append(el('span', 'muted mono', t(e.time)), el('span', '', e.text));
    ev.append(li);
  }

  const page = new URL('ceremony.html', location.href).href;
  $('i-link').textContent = page;
  $('i-cli').textContent = v.installer || `speakeasy ceremony contribute2 -coordinator ${location.origin}`;
  const msg = [
    'Help make Speakeasy safe: add your randomness to its trusted setup ceremony.',
    v.plan ? `Open until ${when(v.plan.closes_at)}. It takes about 10 minutes in a browser, seconds in a terminal.` : 'It takes about 10 minutes in a browser, seconds in a terminal.',
    `Browser: ${page}`,
    `Terminal: ${v.installer || `speakeasy ceremony contribute2 -coordinator ${location.origin}`}`,
    'The keys are safe if even one contributor discards their randomness.',
  ].join('\n');
  if (document.activeElement !== $('i-msg')) $('i-msg').value = msg;
  $('a-invite').hidden = !v.open;

  const pl = $('a-plan'); pl.textContent = '';
  const row = (k, val) => { pl.append(el('dt', '', k), el('dd', '', val)); };
  if (v.plan) {
    row('Announced', when(v.plan.announced));
    row('Closes', when(v.plan.closes_at));
    row('Needs', `${v.plan.min_contributions} contributions`);
    row('Beacon', `${v.plan.beacon.network} round ${v.plan.beacon.round}, due ${when(v.plan.beacon.time)}`);
    row('srs.bin', v.plan.srs_sha256);
    for (const [c, h] of Object.entries(v.plan.start_sha256)) row(`Start ${c}`, h);
  } else row('Plan', 'none');
  row('Running since', when(v.since));
}

async function refresh() {
  try {
    render(await call('GET', 'api/admin'));
    setNet(view.open ? 'Signed in · open' : 'Signed in · closed', view.open ? 'ok' : 'warn');
  } catch (e) {
    if (e.status === 403) { signOut('That token was refused.'); return; }
    setNet('Coordinator unreachable', 'bad');
  }
}

function signOut(msg) {
  tok = '';
  sessionStorage.removeItem('ceremony-admin');
  $('dash').hidden = true;
  $('login').hidden = false;
  $('login-err').textContent = msg || '';
  setNet('Signed out', '');
}

$('login-form').onsubmit = async (e) => {
  e.preventDefault();
  tok = $('tok').value.trim();
  $('tok').value = '';
  try {
    render(await call('GET', 'api/admin'));
    sessionStorage.setItem('ceremony-admin', tok);
    $('login').hidden = true;
    $('dash').hidden = false;
    refresh();
  } catch (err) {
    signOut(err.status === 403 ? 'That token was refused.' : `Could not reach the coordinator: ${err.message}`);
  }
};
$('a-skip').onclick = async () => {
  if (!view?.turn || !confirm(`End ${view.turn.name}'s turn? Their work this turn is discarded and the next person starts.`)) return;
  try { await call('POST', 'api/admin/skip'); refresh(); } catch (e) { alert(e.message); }
};
$('a-close').onclick = async () => {
  if (!confirm('Close the ceremony now? Nobody can join afterwards, and this cannot be undone. The current turn may finish.')) return;
  try { await call('POST', 'api/close'); refresh(); } catch (e) { alert(e.message); }
};

document.querySelectorAll('[data-copy]').forEach((b) => {
  b.onclick = async () => {
    const src = $(b.dataset.copy);
    try { await navigator.clipboard.writeText(src.value ?? src.textContent); b.textContent = 'Copied'; setTimeout(() => { b.textContent = 'Copy'; }, 1500); } catch { alert('Copy failed; select the text instead.'); }
  };
});

if (tok) { $('login').hidden = true; $('dash').hidden = false; refresh(); }
setInterval(() => { if (tok) refresh(); }, 2000);
