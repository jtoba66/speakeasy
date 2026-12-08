// Runs the Go/WASM prover off the main thread. Messages: {id, fn, args};
// replies: {id, result} or {id, error}. Proving keys are fetched lazily, the
// first time a circuit is needed, and checked against the pool's key digest.
importScripts('wasm_exec.js');

const ready = (async () => {
  const go = new Go();
  self.dispatchEvent = () => {};
  let instance;
  const parts = await manifest('speakeasy.wasm');
  if (parts) {
    // The prover comes as one file (speakeasy web) or in parts under a
    // static host's file size limit (scripts/build-pages.sh); either way it
    // is reassembled and checked against its hash before it runs.
    ({ instance } = await WebAssembly.instantiate(await fromParts(parts, 'prover'), go.importObject));
  } else {
    const resp = await fetch('speakeasy.wasm');
    try {
      ({ instance } = await WebAssembly.instantiateStreaming(resp.clone(), go.importObject));
    } catch {
      // Static hosts may serve .wasm without the right MIME type.
      ({ instance } = await WebAssembly.instantiate(await resp.arrayBuffer(), go.importObject));
    }
  }
  go.run(instance);
  return self.speakeasy;
})();

// manifest reads <name>.json ({files, sha256}): the file's parts, or the
// file itself, and its hash. Both speakeasy web and the static build serve
// one; null for any other answer (such as a static host's fallback page),
// and the file is then fetched whole and unchecked.
async function manifest(name) {
  try {
    const r = await fetch(`${name}.json`, { cache: 'no-cache' });
    if (!r.ok) return null;
    const j = await r.json();
    return Array.isArray(j.files) && /^[0-9a-f]{64}$/.test(j.sha256) ? j : null;
  } catch { return null; }
}

// fromParts fetches the parts, joins them and checks the whole file's hash.
async function fromParts(m, what) {
  const bufs = await Promise.all(m.files.map(async (f) => {
    const r = await fetch(f);
    if (!r.ok) throw new Error(`fetch ${f}: HTTP ${r.status}`);
    return new Uint8Array(await r.arrayBuffer());
  }));
  const whole = new Uint8Array(bufs.reduce((n, b) => n + b.length, 0));
  let o = 0;
  for (const b of bufs) { whole.set(b, o); o += b.length; }
  // crypto.subtle only exists on https and localhost pages; a plain http
  // page (a ceremony on a home network) loads it unchecked.
  if (crypto.subtle) {
    const sum = Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', whole)), (b) => b.toString(16).padStart(2, '0')).join('');
    if (sum !== m.sha256) throw new Error(`The ${what} download is corrupted (hash mismatch); reload the page.`);
  }
  return whole;
}

const loaded = {};

async function bytes(path) {
  const m = await manifest(path);
  if (m) return fromParts(m, path);
  const r = await fetch(path);
  if (!r.ok) throw new Error(`fetch ${path}: HTTP ${r.status}`);
  return new Uint8Array(await r.arrayBuffer());
}

// expectedDigest[name] is set by the page from the pool's VKDigest query.
const expectedDigest = {};

async function ensureKeys(api, name) {
  const want = expectedDigest[name];
  // The page sets the pool's digest before any key is used; refuse to load
  // keys without one (an empty or missing digest must never pass).
  if (!/^[0-9a-f]{64}$/.test(want || '')) throw new Error('No verifying-key digest from the chain for this circuit; refusing to load keys.');
  if (loaded[name] === want) return;
  postMessage({ progress: `Downloading ${name} proving key…` });
  const [r1cs, pk, vk] = await Promise.all([
    bytes(`keys/${name}.r1cs`), bytes(`keys/${name}.pk`), bytes(`keys/${name}.vk`),
  ]);
  const res = api.loadKeys(name, r1cs, pk, vk);
  if (!res.ok) throw new Error(res.error);
  const d = api.vkDigest(name);
  if (!d.ok) throw new Error(d.error);
  if (d.digest !== want) {
    throw new Error('The proving keys served by this site do not match the pool on chain. Do not use this deployment.');
  }
  loaded[name] = want; // only after success, so a failed fetch can be retried
}

const needs = { proveWithdraw: 'withdraw', vaultProve: 'transact' };

onmessage = async (e) => {
  const { id, fn, args } = e.data;
  try {
    if (fn === 'expectDigest') { expectedDigest[args[0]] = args[1]; postMessage({ id, result: {} }); return; }
    const api = await ready;
    if (needs[fn]) await ensureKeys(api, needs[fn]);
    if (needs[fn]) postMessage({ progress: 'Generating zero-knowledge proof…' });
    const res = api[fn](...args);
    if (!res.ok) throw new Error(res.error);
    postMessage({ id, result: res });
  } catch (err) {
    postMessage({ id, error: String(err.message || err) });
  }
};
