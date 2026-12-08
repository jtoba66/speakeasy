'use strict';
// Several relayers, automatic failover (shared by the pools and the vault).
// The app asks every relayer it knows for a quote and uses the cheapest
// acceptable one. If a submission fails for a reason that is not the
// request's fault (relayer offline, overloaded, failing on its side), the
// next one is tried. A proof binds one relayer's address and fee, so every
// attempt is proved afresh, and failover only goes to relayers charging at
// most 10% more than the fee the user agreed to. Mirrors internal/relay/choose.go.

const RELAY_RETRY = new Set([408, 425, 429, 500, 502, 503, 504]);
// 409: the relayer broadcast the transaction but its outcome is unknown (it
// may be on chain). Never retried elsewhere: the user checks first.
const RELAY_UNKNOWN = 409;

// splitRelayers parses a comma-separated (or newline-separated) URL list.
function splitRelayers(s) {
  const out = [];
  for (let u of String(s || '').split(/[,\s]+/)) {
    u = u.trim().replace(/\/+$/, '');
    if (u && !out.includes(u)) out.push(u);
  }
  return out;
}

function withinFailover(agreed, fee) { return fee <= agreed + Math.floor(agreed / 10); }

class RelayError extends Error {
  constructor(msg, status) {
    super(msg);
    this.status = status; // 0: never reached the relayer
  }
  get retryable() { return this.status === 0 || RELAY_RETRY.has(this.status); }
}

async function relayFetch(url, opts) {
  let r;
  try {
    r = await fetch(url, opts);
  } catch (err) {
    throw new RelayError(`cannot reach ${hostOf(url)}`, 0);
  }
  const j = await r.json().catch(() => ({}));
  if (r.status === RELAY_UNKNOWN) throw new RelayError(`The relayer submitted it but the result is unknown; check your balance before retrying.${j.error ? ` (${j.error})` : ''}`, r.status);
  if (!r.ok) throw new RelayError(j.error || `HTTP ${r.status}`, r.status);
  return j;
}

function relayPost(url, body) {
  return relayFetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
}

function hostOf(url) {
  try { return new URL(url).host; } catch { return url; }
}

// chooseRelayers queries every URL's info endpoint in parallel. check(info)
// throws to reject a relayer, or returns the quote to keep (with a numeric
// fee). Accepted quotes come back ordered by fee, then by list order.
async function chooseRelayers(urls, infoPath, check) {
  const res = await Promise.all(urls.map(async (url, i) => {
    try {
      const info = await relayFetch(`${url}${infoPath}`);
      return { ok: { url, i, ...check(info) } };
    } catch (err) {
      return { bad: { url, error: err.message } };
    }
  }));
  const cands = res.filter((r) => r.ok).map((r) => r.ok).sort((a, b) => a.fee - b.fee || a.i - b.i);
  return { cands, rejected: res.filter((r) => r.bad).map((r) => r.bad) };
}

// failover runs attempt(cand) on each candidate in turn, starting with the
// first, skipping relayers above the margin, and moving on only when the
// failure is retryable. onSwitch(from, to, err) reports each failover.
async function failover(cands, agreed, feeOf, attempt, onSwitch) {
  const usable = cands.filter((c, i) => i === 0 || withinFailover(agreed, feeOf(c)));
  let last;
  for (let i = 0; i < usable.length; i++) {
    try {
      return await attempt(usable[i]);
    } catch (err) {
      last = err;
      if (!(err instanceof RelayError) || !err.retryable || i === usable.length - 1) throw err;
      markRelayer(usable[i].url, 'failed');
      onSwitch(usable[i], usable[i + 1], err);
    }
  }
  throw last;
}

// Session status per relayer, shown in the relayer lists.
const relayerStatus = new Map();
function markRelayer(url, s) { relayerStatus.set(url, s); }

// renderRelayers fills a list element: the chosen relayer, the standbys
// (with their fee) and those left out (with why).
function renderRelayers(el, sel, unit) {
  el.textContent = '';
  if (!sel) return;
  const row = (url, text, cls) => {
    const li = document.createElement('li');
    if (cls) li.className = cls;
    const h = document.createElement('span');
    h.className = 'mono';
    h.textContent = hostOf(url);
    const t = document.createElement('span');
    t.textContent = text;
    li.append(h, t);
    el.append(li);
  };
  sel.cands.forEach((c, i) => {
    const failed = relayerStatus.get(c.url) === 'failed';
    const tag = failed ? 'failed earlier' : i === 0 ? 'in use' : 'standby';
    row(c.url, `${unit(c.fee)} · ${tag}`, failed ? 'bad' : i === 0 ? 'ok' : '');
  });
  for (const r of sel.rejected) row(r.url, r.error, 'bad');
}
