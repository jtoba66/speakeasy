// Speakeasy app. Chain state is read straight from the node's RPC, the
// private account comes from one Adena signature, notes are found and
// proved in a worker in this browser, and transactions are signed by Adena
// or sent by a relayer. Uses relayers.js (loaded first).
"use strict";

const $ = (id) => document.getElementById(id);
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
const short = (a) => (a ? a.slice(0, 8) + "…" + a.slice(-4) : "");
const DEC = 6;
const fmt = (u) => (u / 10 ** DEC).toLocaleString(undefined, { maximumFractionDigits: DEC });
const gnot = (u) => fmt(u) + " GNOT";
const ADDR_RE = /^g1[02-9ac-hj-np-z]{38}$/;
const VAULT_GAS = 25_000_000; // a deposit measured 17.8M to 18.4M on gnodev, plus margin
const STORAGE_EST = 230_000;  // storage deposit: the first onyx deposit added 2,160 bytes (0.216 GNOT), plus margin
const MAX_RELAY_FEE = 250_000;
const SMALL_SET = 20;

let cfg = null;
// session.address is the Adena account that signs and pays; session.owner is
// the account whose signature unlocked the private balance. They differ when
// you switch accounts in Adena, which is fine: notes belong to the key.
let session = null;     // { kind: "adena" | "key", address?, chainId?, owner?, needsConnect? }
const V = {
  key: "", address: "", notes: [], balance: 0, incoming: 0,
  leaves: 0, outs: 0, nulls: 0, setSize: 0, full: false, labelMode: false,
  protocolBps: 0, relayers: null, relayer: null, scanning: false, busy: false,
};
let stats = null;
let pubBalance = null;
let proverOk = false;
let gasPrice = null;    // { gas, amount }

const worker = new Worker("worker.js");
const pending = new Map();
let seq = 0;
let onProgress = null;
worker.onmessage = (e) => {
  const { id, result, error, progress } = e.data;
  if (progress) { if (onProgress) onProgress(progress); return; }
  const p = pending.get(id);
  if (!p) return;
  pending.delete(id);
  error ? p.reject(new Error(error)) : p.resolve(result);
};
function prover(fn, ...args) {
  return new Promise((resolve, reject) => {
    const id = ++seq;
    pending.set(id, { resolve, reject });
    worker.postMessage({ id, fn, args });
  });
}

// cfg.rpc may list several nodes, comma separated. A call goes to the node
// that last answered and moves on only when a node cannot be reached or is
// too slow; an error a node returns about the query itself is final. A node
// is used only after it says it serves cfg.chainId. The first call asks
// every node at once and starts with whichever answers first, so a node
// that hangs costs at most one short wait.
const rpcList = () => String(cfg.rpc || "").split(",").map((u) => u.trim()).filter(Boolean);
const ONION = /\.onion$/i.test(location.hostname);
const PROBE_MS = 5000; // the first, parallel status check
// A query can return a large page, and Tor adds seconds to every request.
const CALL_MS = ONION ? 30000 : 15000;
let rpcAt = 0;
const rpcOk = new Set();
async function rpcPost(url, method, params, ms = CALL_MS) {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), ms);
  try {
    const res = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params }), signal: ctl.signal });
    return await res.json();
  } finally { clearTimeout(timer); }
}
async function probe(url, ms = CALL_MS) {
  const st = await rpcPost(url, "status", {}, ms);
  if (st.result.node_info.network !== cfg.chainId) throw new Error("wrong network");
  rpcOk.add(url);
}
let picking = null;
function pickNode() {
  if (!picking) {
    picking = (async () => {
      // Promise.any settles on the first node that serves this chain. If
      // none answers that fast (a slow connection), rpcCall's loop below
      // tries each node in turn with the full wait.
      const list = rpcList();
      if (list.length < 2) return;
      const k = await Promise.any(list.map((u, i) => probe(u, PROBE_MS).then(() => i))).catch(() => -1);
      if (k >= 0) rpcAt = k;
    })();
  }
  return picking;
}
async function rpcCall(method, params) {
  await pickNode();
  const list = rpcList();
  for (let i = 0; i < list.length; i++) {
    const k = (rpcAt + i) % list.length;
    try {
      if (!rpcOk.has(list[k])) await probe(list[k]);
      const j = await rpcPost(list[k], method, params);
      rpcAt = k;
      return j;
    } catch {
      // Unreachable or too slow: check it again before it is used next.
      rpcOk.delete(list[k]);
    }
  }
  throw new Error("chain unreachable");
}

async function abciQuery(path, data) {
  const j = await rpcCall("abci_query", { path, data: btoa(data) });
  if (j.error) throw new Error(j.error.message || "rpc error");
  const r = j.result.response.ResponseBase;
  if (r.Error) {
    const log = r.Log || "query failed";
    const m = /Data: (.+)/.exec(log);
    throw new Error(m ? m[1] : log.split("\n")[0]);
  }
  return r.Data ? atob(r.Data) : "";
}
const qv = (expr) => abciQuery("vm/qeval", `${cfg.vault}.${expr}`);
function qString(out) {
  if (out.trim() === "( string)") return "";
  const m = out.match(/^\("((?:[^"\\]|\\.)*)" string\)/);
  if (!m) throw new Error(`unexpected query output: ${out}`);
  return JSON.parse(`"${m[1]}"`);
}
function qScalar(out, type) {
  const m = out.trim().match(new RegExp(`^\\((\\S+) ${type}\\)$`));
  if (!m) throw new Error(`unexpected query output: ${out}`);
  return m[1];
}
const qNum = async (expr, type) => Number(qScalar(await qv(expr), type));
const qBool = async (expr) => qScalar(await qv(expr), "bool") === "true";
async function balanceOf(addr) {
  const m = /(\d+)ugnot/.exec(await abciQuery(`bank/balances/${addr}`, ""));
  return m ? Number(m[1]) : 0;
}
async function loadGasPrice() {
  try {
    const gp = JSON.parse(await abciQuery("auth/gasprice", ""));
    gasPrice = { gas: Number(gp.gas) || 0, amount: Number(String(gp.price).split(/[a-z]/i)[0]) || 0 };
  } catch { gasPrice = null; }
}
// Fee for gasWanted at the chain's gas price, plus 10% as gnokey does. A
// hostile node cannot make the page ask the wallet for an absurd fee.
function gasFee(gasWanted) {
  if (!gasPrice || !gasPrice.gas || !gasPrice.amount) return Math.ceil((gasWanted / 1000) * 1.1);
  return Math.min(Math.ceil((Math.floor(gasWanted / gasPrice.gas) + 1) * gasPrice.amount * 1.1), 1_000_000);
}
const depositCost = () => gasFee(VAULT_GAS) + STORAGE_EST;
const plural = (n, one, many) => `${n} ${n === 1 ? one : many || one + "s"}`;

function parseAmount(s) {
  s = String(s || "").trim();
  if (!/^\d{1,9}(\.\d{0,6})?$/.test(s)) return 0;
  const [w, f = ""] = s.split(".");
  return Number(w) * 10 ** DEC + Number((f + "000000").slice(0, DEC) || 0);
}
function inputUnits(u) {
  const s = `${Math.floor(u / 10 ** DEC)}.${String(u % 10 ** DEC).padStart(DEC, "0")}`;
  return s.replace(/\.?0+$/, "");
}
function pct(u, bps) { return bps > 0 && u > 0 ? Math.floor(u / 10000) * bps + Math.floor(((u % 10000) * bps) / 10000) : 0; }
// The realm's protocol fee, rounded up as the realm does. Mirrors relay.ProtocolFee.
function protocolCut(u, bps) { return bps > 0 && u > 0 ? Math.floor(u / 10000) * bps + Math.ceil(((u % 10000) * bps) / 10000) : 0; }
const pctLabel = (bps) => `${(bps / 100).toLocaleString(undefined, { maximumFractionDigits: 2 })}%`;
// The vault takes its protocol fee from relayer fees too, so a relayer's
// percentage share is grossed up. Mirrors relay.GrossUp.
function grossUp(net, bps) {
  if (net <= 0 || bps <= 0) return net;
  const n = BigInt(net), d = BigInt(10000 - bps);
  return Number((n * 10000n + d - 1n) / d);
}
// What relayer c charges: its gas fee, plus its share when value leaves the
// vault (a withdrawal's amount is public; a private transfer's is not).
function relayFee(c, kind, amount) {
  if (!c) return 0;
  return c.fee + (kind === "withdraw" || kind === "drain" ? grossUp(pct(amount, c.feeBps || 0), V.protocolBps) : 0);
}

const scope = () => `speakeasy:${cfg.chainId}:${cfg.vault}`;
const store = {
  get: (k, d) => { try { return JSON.parse(localStorage.getItem(`${scope()}:${k}`)) ?? d; } catch { return d; } },
  set: (k, v) => { try { localStorage.setItem(`${scope()}:${k}`, JSON.stringify(v)); } catch { /* storage full or blocked */ } },
  del: (k) => localStorage.removeItem(`${scope()}:${k}`),
};
const sha256 = async (s) => new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s)));
const toHex = (b) => Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");

// This browser's activity list links deposits to withdrawals, so it is
// stored encrypted with a key derived from the account key.
const hist = {
  list: [], aes: null, id: "",
  async open() {
    this.id = toHex((await sha256("speakeasy-history-id\x00" + V.key)).slice(0, 8));
    const raw = await sha256("speakeasy-history-key\x00" + V.key);
    this.aes = await crypto.subtle.importKey("raw", raw, "AES-GCM", false, ["encrypt", "decrypt"]);
    this.list = [];
    const box = store.get(`history:${this.id}`, null);
    if (box) {
      try {
        const iv = Uint8Array.from(atob(box.iv), (c) => c.charCodeAt(0));
        const ct = Uint8Array.from(atob(box.ct), (c) => c.charCodeAt(0));
        this.list = JSON.parse(new TextDecoder().decode(await crypto.subtle.decrypt({ name: "AES-GCM", iv }, this.aes, ct)));
      } catch { this.list = []; }
    }
  },
  async add(item) {
    this.list.unshift({ at: Date.now(), ...item });
    this.list = this.list.slice(0, 200);
    if (this.aes) {
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const ct = new Uint8Array(await crypto.subtle.encrypt({ name: "AES-GCM", iv }, this.aes, new TextEncoder().encode(JSON.stringify(this.list))));
      store.set(`history:${this.id}`, { iv: btoa(String.fromCharCode(...iv)), ct: btoa(String.fromCharCode(...ct)) });
    }
    renderDrawer();
  },
  close() { this.list = []; this.aes = null; this.id = ""; },
};

// A notice that slides in, counts down on its bar (paused while hovered)
// and slides out; the close button dismisses it at once.
function toast(title, sub, bad) {
  const t = document.createElement("div");
  t.className = "toast" + (bad ? " err" : "");
  t.innerHTML = `<span class="t-icon" aria-hidden="true">${bad ? "!" : "✓"}</span>
    <div class="t-body"><b></b><small></small></div>
    <button class="t-close" type="button" aria-label="Dismiss">×</button><i class="t-bar"></i>`;
  t.querySelector("b").textContent = title;
  t.querySelector("small").textContent = sub || "";
  t.querySelector("small").hidden = !sub;
  const close = () => { if (t.classList.contains("out")) return; t.classList.add("out"); setTimeout(() => t.remove(), 260); };
  t.querySelector(".t-close").onclick = close;
  t.querySelector(".t-bar").addEventListener("animationend", close);
  $("toasts").appendChild(t);
}
// cfg.explorer is a URL with {hash} in it.
function txUrl(hash) {
  if (!cfg.explorer || !hash) return "";
  const enc = encodeURIComponent(hash);
  return cfg.explorer.includes("{hash}") ? cfg.explorer.replace("{hash}", enc) : cfg.explorer + enc;
}
function txLink(hash, label) {
  if (!hash) return "";
  const url = txUrl(hash);
  if (url) return `<a class="mono" target="_blank" rel="noopener" href="${esc(url)}">${esc(label || "View on explorer")} ↗</a>`;
  return `<button class="hash-copy" data-copy="${esc(hash)}" title="Copy transaction hash">Tx ${esc(short(hash))}</button>`;
}
document.addEventListener("click", (e) => {
  const b = e.target.closest(".hash-copy");
  if (b) navigator.clipboard.writeText(b.dataset.copy).then(() => toast("Transaction hash copied"));
});
const copy = (text, what) => navigator.clipboard.writeText(text).then(() => toast(`${what} copied`), () => toast("Could not copy", "Select the text and copy it by hand.", true));

async function boot() {
  try { cfg = await (await fetch("config.json", { cache: "no-cache" })).json(); }
  catch { setNet("no config.json", false); return; }
  if (!cfg.vault) { setNet("no vault configured", false); return; }
  // At its .onion address (Tor Browser) the page uses the onion endpoints
  // from config.json, so no request leaves Tor's onion network.
  if (ONION && cfg.onion) {
    if (cfg.onion.rpc) cfg.rpc = cfg.onion.rpc;
    if (cfg.onion.vaultRelayer || cfg.onion.relayer) cfg.vaultRelayer = cfg.onion.vaultRelayer || cfg.onion.relayer;
  }
  setNet((cfg.chainName || cfg.chainId) + (ONION ? " · Tor" : ""), false);
  $("testnet").hidden = cfg.chainId === "gnoland-1";
  $("foot-net").textContent = cfg.chainId === "gnoland-1" ? "Gno.land mainnet" : "Testnet prototype, not audited";
  if (/^https:\/\//.test(cfg.gnoweb || "")) { $("foot-vault").href = cfg.gnoweb; $("foot-vault").hidden = false; }
  if (cfg.devSigner) installDevWallet();
  showAdenaState();
  // A node must serve the chain this app is configured for; rpcCall skips
  // any that does not, so only a list where none does stops here.
  try { await rpcCall("status", {}); }
  catch (e) {
    const nets = await Promise.all(rpcList().map((u) => rpcPost(u, "status", {}).then((st) => st.result.node_info.network, () => "")));
    const net = nets.find(Boolean);
    if (net) { setNet("wrong network", false); $("pool-line").textContent = `The node serves ${net}, not ${cfg.chainId}. Refusing to continue.`; return; }
    /* none reachable: refreshPool reports it */
  }
  await loadGasPrice();
  try {
    V.protocolBps = await qNum("ProtocolFee()", "int64");
    V.labelMode = await qBool("LabelMode()");
    await prover("expectDigest", "transact", qString(await qv('VKDigest("transact")')));
  } catch { /* refreshPool reports a missing vault */ }
  prover("realmAddress", cfg.vault).then(() => {
    proverOk = true;
    $("prover").className = "prover-line ready";
    $("prover-text").textContent = "Prover ready · proofs are made in your browser";
    render();
  }).catch((e) => {
    $("prover").className = "prover-line err";
    // Tor Browser's higher security levels can turn WebAssembly off;
    // proofs need it.
    $("prover-text").textContent = typeof WebAssembly !== "object"
      ? "This browser has WebAssembly turned off, so it cannot make proofs. In Tor Browser, try the Standard security level for this site."
      : "Prover failed to load: " + e.message;
  });
  quoteRelayers();
  setInterval(quoteRelayers, 60_000);
  await refreshPool();
  setInterval(refreshPool, 10_000);
  // Payments arrive without any action here: look for them while visible.
  setInterval(() => { if (V.key && !V.busy && !document.hidden && !watching) vaultRefresh(); }, 20_000);
  await resume();
  render();
}

// The network chip speaks only when something needs saying: while
// connecting, on a problem, or on Tor. The TESTNET label covers the rest.
function setNet(text, ok) {
  $("net").className = "chip net" + (ok ? " ok" : "");
  $("net").lastChild.textContent = text;
  $("net").hidden = ok && !ONION;
}

// Reconnect the wallet after a reload without new popups. The account key
// lives only in memory, so any script on the page cannot read it from
// storage; the private balance is unlocked again after a reload.
async function resume() {
  const raw = sessionStorage.getItem(`${scope()}:session`);
  if (!raw) return;
  let saved;
  try { saved = JSON.parse(raw); } catch { return; }
  if (saved.key || saved.owner) saveSession(saved); // drop what an older version stored
  if (saved.kind === "adena" && (await adenaReady())) {
    const r = await window.adena.GetAccount().catch(() => null);
    const d = (r && r.data) || {};
    if (!d.address) return;
    session = { kind: "adena", address: d.address, chainId: d.chainId, owner: null };
    pubBalance = await balanceOf(d.address).catch(() => null);
    watchAdena();
    render();
  }
}

async function refreshPool() {
  try {
    const [notes, deposits, held, recent] = await Promise.all([
      qNum("NextIndex()", "uint64"), qNum("DepositCount()", "uint64"), qNum("Balance()", "int64"), qv("Recent()"),
    ]);
    stats = { notes, deposits, held };
    setNet((cfg.chainName || cfg.chainId) + (ONION ? " · Tor" : ""), true);
    $("pool-line").innerHTML = `Vault: ${esc(gnot(held))} inside · ${plural(deposits, "deposit")} · ${plural(notes, "note")} ${infoBtn("notes")}`;
    renderFeed(qString(recent));
    if (session && session.kind === "adena" && session.address) pubBalance = await balanceOf(session.address).catch(() => pubBalance);
  } catch (e) {
    const missing = /InvalidPkgPath|not found|unknown package|does not exist/i.test(e.message);
    setNet(missing ? "vault not found" : "chain unreachable", false);
    $("pool-line").textContent = missing ? `No vault at ${cfg.vault} on ${cfg.chainName || cfg.chainId}.` : "Cannot reach the network. Retrying…";
  }
  render();
}

function ago(ms) {
  const s = Math.max(0, Math.round((Date.now() - ms) / 1000));
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}
// Recent() is "kind,height,unix,amount;…", newest first. Deposits and
// withdrawals are public amounts; a transfer's amount is hidden (0).
function renderFeed(raw) {
  const events = (raw || "").split(";").filter(Boolean).map((e) => { const [k, h, t, a] = e.split(","); return { k, h: Number(h), t: Number(t), a: Number(a) }; });
  $("feed").hidden = !events.length;
  const label = { d: "Deposit", w: "Withdrawal", t: "Private transfer" };
  const icon = { d: "↓", w: "↑", t: "⇄" };
  $("feed").innerHTML = events.slice(0, 8).map((e) => `
    <li><span class="f-icon ${esc(e.k)}">${icon[e.k] || "·"}</span>
      <span class="f-main">${label[e.k] || "Transaction"}${e.k === "t" ? " · amount hidden" : ` · ${esc(gnot(e.a))}`}<br><span class="f-block">block ${e.h}</span></span>
      <span class="f-when">${ago(e.t * 1000)}</span></li>`).join("");
}

async function quoteRelayers() {
  const urls = splitRelayers(cfg.vaultRelayer);
  if (!urls.length) { V.relayers = null; V.relayer = null; render(); return; }
  const sel = await chooseRelayers(urls, "/v1/vault/info", (info) => {
    if (info.pool !== cfg.vault || info.chain_id !== cfg.chainId) throw new Error(`serves ${info.pool} on ${info.chain_id}`);
    if (!ADDR_RE.test(info.address)) throw new Error("invalid address");
    if (!Number.isSafeInteger(info.fee) || info.fee < 0 || info.fee > MAX_RELAY_FEE) throw new Error(`asks ${gnot(info.fee)}, above the ${gnot(MAX_RELAY_FEE)} limit`);
    const feeBps = Number.isSafeInteger(info.fee_bps) && info.fee_bps > 0 ? info.fee_bps : 0;
    if (feeBps > 100) throw new Error(`takes ${pctLabel(feeBps)} of withdrawals, above the 1% limit`);
    return { fee: info.fee, address: info.address, feeBps };
  });
  V.relayers = sel.cands.length ? sel : null;
  V.relayer = sel.cands[0] || null;
  render();
}

// A test stand-in for Adena, served only by `speakeasy web -dev-signer` on
// a loopback address. Its "signature" is a hash, good for testing only.
function installDevWallet() {
  const acct = async () => (await fetch("dev/account")).json();
  window.adena = {
    AddEstablish: async () => ({ status: "success" }),
    GetAccount: acct,
    SwitchNetwork: async () => ({ status: "success" }),
    On: () => {},
    SignArbitrary: async ({ signer, data }) => {
      const sig = new Uint8Array(await crypto.subtle.digest("SHA-512", new TextEncoder().encode(`dev-signer\x00${signer}\x00${data}`)));
      return { status: "success", data: { signature: { signature: btoa(String.fromCharCode(...sig)) } } };
    },
    DoContract: async (tx) => (await fetch("dev/docontract", { method: "POST", headers: { "Content-Type": "application/json", "X-Speakeasy-Dev": "1" }, body: JSON.stringify(tx) })).json(),
  };
  toast("Test signer active", "Transactions are signed by the local test server.");
}

// Adena adds window.adena after the page starts, sometimes late, so wait
// for it briefly instead of checking once at load.
async function adenaReady(ms = 2000) {
  for (let t = 0; !window.adena && t < ms; t += 100) await new Promise((r) => setTimeout(r, 100));
  return !!window.adena;
}
function showAdenaState() {
  $("w-adena-sub").textContent = "Gno.land browser wallet";
  adenaReady().then((ok) => { if (!ok) $("w-adena-sub").textContent = "Not found in this browser. Get it at adena.app"; });
}

const openModal = (id) => { if (!$(id).open) $(id).showModal(); };

// An explainer shows a tooltip on hover and the full text on click or tap.
const INFO = {
  anon: ["Anonymity set", "The number of notes in the vault. When you spend, the proof shows only that the note is one of these, never which one. The more notes, the bigger the crowd you hide in."],
  notes: ["Notes", "A note is a private amount held in the vault. Every deposit, send and withdrawal adds two (one is often an empty change note, which looks the same from outside), so there are more notes than transactions. All of them count toward the anonymity set. The list below shows the latest transactions."],
  storage: ["Storage deposit", "Gno.land charges for the data a transaction stores on chain. A deposit adds a few kilobytes to the vault, about 0.22 GNOT at today's price. This goes to the chain, not to Speakeasy."],
};
function infoBtn(key) {
  const [title, text] = INFO[key];
  return `<button class="info" type="button" data-info="${key}" data-tip="${esc(text)}" aria-label="What is this? ${esc(title)}">i</button>`;
}
document.addEventListener("click", (e) => {
  const b = e.target.closest(".info");
  if (!b) return;
  e.preventDefault();
  const [title, text] = INFO[b.dataset.info];
  $("info-title").textContent = title;
  $("info-text").textContent = text;
  openModal("m-info");
});
document.querySelectorAll(".info[data-info]").forEach((b) => { if (!b.dataset.tip) b.dataset.tip = INFO[b.dataset.info][1]; });

// The welcome dialog shows until the visitor agrees, and again when its text changes.
const WELCOME = "3";
if (localStorage.getItem("speakeasy:welcome") !== WELCOME) {
  const d = $("m-welcome");
  d.addEventListener("cancel", (e) => e.preventDefault());
  $("wel-ack").onchange = () => { $("wel-go").disabled = !$("wel-ack").checked; };
  $("wel-go").onclick = () => { localStorage.setItem("speakeasy:welcome", WELCOME); d.close(); };
  d.showModal();
}
document.querySelectorAll("[data-close]").forEach((b) => { b.onclick = () => b.closest("dialog").close(); });
$("connect").onclick = () => { $("connect-msg").textContent = ""; showAdenaState(); openModal("m-connect"); };

$("w-adena").onclick = async () => {
  try {
    if (!(await adenaReady())) { window.open("https://adena.app", "_blank", "noopener"); return; }
    const r = await withAdena(async (a) => { await a.AddEstablish("Speakeasy"); return a.GetAccount(); });
    const d = (r && r.data) || {};
    if (!d.address) throw new Error("Adena did not share an account. Unlock Adena and try again.");
    // A private balance opened with a Secret Recovery Key stays open; Adena then
    // only signs and pays for deposits.
    const owner = session && V.key ? session.owner || null : null;
    session = { kind: "adena", address: d.address, chainId: d.chainId, owner };
    if (V.key) saveSession();
    pubBalance = await balanceOf(d.address).catch(() => null);
    watchAdena();
    $("m-connect").close();
    toast("Wallet connected", short(d.address));
    render();
  } catch (e) { $("connect-msg").className = "hint warn"; $("connect-msg").textContent = e.message; }
};
$("w-restore").onclick = () => { $("m-connect").close(); openUnlock("restore"); };
$("w-audit").onclick = () => { $("m-connect").close(); openAudit(false); };

// Requests that open an Adena popup go through withAdena, and background
// account checks wait until none is open: a wallet can drop a request that
// arrives while another is pending, which made buttons need a second click.
// A check asked for while a popup is open runs once the popup closes, so a
// switch Adena reports in the meantime is not lost.
let adenaBusy = 0;
let syncLater = false;
async function withAdena(f) {
  adenaBusy++;
  try { return await f(window.adena); } finally {
    if (--adenaBusy === 0 && syncLater) { syncLater = false; syncAccount(true); }
  }
}
const backgroundSync = () => { if (adenaBusy) syncLater = true; else syncAccount(true); };
// Adena's changedNetwork event names the new network, so the page follows it
// even when the account check after it gets no answer.
function networkChanged(chainId) {
  if (typeof chainId === "string" && chainId && session && session.kind === "adena" && session.chainId !== chainId) {
    session.chainId = chainId;
    render();
  }
  backgroundSync();
}

// Follow account and network switches in Adena. The private balance stays
// unlocked; only the account that signs and pays changes.
let watchingAdena = false;
function watchAdena() {
  if (watchingAdena || !window.adena) return;
  watchingAdena = true;
  if (typeof window.adena.On === "function") {
    window.adena.On("changedAccount", backgroundSync);
    window.adena.On("changedNetwork", networkChanged);
  }
  // Adena only reports accounts connected to this site, so also re-check
  // when the tab comes back. Signing always re-checks first.
  window.addEventListener("focus", backgroundSync);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) backgroundSync(); });
}
async function syncAccount(announce) {
  if (!session || session.kind !== "adena") return null;
  const asked = session;
  const r = await window.adena.GetAccount().catch(() => null);
  // Disconnected or reconnected while Adena answered: nothing to update.
  if (session !== asked) return session && session.kind === "adena" ? session.address : null;
  const d = (r && r.status === "success" && r.data) || {};
  if (!d.address) {
    if (!session.needsConnect) { session.needsConnect = true; render(); }
    return null;
  }
  const changed = d.address !== session.address || d.chainId !== session.chainId || session.needsConnect;
  const switchedAccount = d.address !== session.address;
  session.needsConnect = false;
  session.address = d.address;
  session.chainId = d.chainId;
  if (changed) {
    pubBalance = await balanceOf(d.address).catch(() => null);
    if (session !== asked) return null;
    if (announce && switchedAccount) toast("Account switched", V.key ? `${short(d.address)} now signs and pays. Your private balance stays unlocked.` : short(d.address));
    render();
  }
  return d.address;
}
// Asks Adena to switch to this app's network, adding it first if Adena does
// not know it. The unlock signature depends on the network, so nothing is
// signed until Adena is on the right one.
async function switchNetwork() {
  if (typeof window.adena.SwitchNetwork !== "function") throw new Error(`Switch Adena to ${cfg.chainId} in its network menu.`);
  const r = await withAdena(async (a) => {
    let r = await a.SwitchNetwork(cfg.chainId);
    if (r && r.type === "UNADDED_NETWORK" && typeof a.AddNetwork === "function") {
      await a.AddNetwork({ chainId: cfg.chainId, chainName: cfg.chainName || cfg.chainId, rpcUrl: rpcList()[rpcAt] });
      r = await a.SwitchNetwork(cfg.chainId);
    }
    return r;
  });
  // Adena answers success (or "already on it") only once it has saved the
  // switch, so trust that; then let a short recheck catch up the account.
  const ok = r && (r.status === "success" || r.type === "REDUNDANT_CHANGE_REQUEST");
  if (ok && session && session.kind === "adena") session.chainId = cfg.chainId;
  for (let i = 0; i < 8 && session && session.chainId !== cfg.chainId; i++) {
    await syncAccount(false);
    if (session && session.chainId !== cfg.chainId) await new Promise((done) => setTimeout(done, 250));
  }
  if (!session) return;
  if (session.chainId !== cfg.chainId) throw new Error((r && r.message) || `Adena is still on ${session.chainId}. Switch to ${cfg.chainId} in its network menu.`);
  toast("Network switched", cfg.chainName || cfg.chainId);
  render();
}
const onWrongChain = () => session && session.kind === "adena" && session.chainId && session.chainId !== cfg.chainId;
async function ensureAccount() {
  if (await syncAccount(false)) return session.address;
  await withAdena((a) => a.AddEstablish("Speakeasy"));
  if (await syncAccount(true)) return session.address;
  throw new Error("Connect the account that is active in Adena, then try again.");
}
async function ensureSigner() {
  await ensureAccount();
  if (onWrongChain()) throw new Error(`Adena is on ${session.chainId}. Switch it to ${cfg.chainId} first.`);
}

// A new account is a random key made here, as Railgun and Privacy Pools
// wallets do: its Secret Recovery Key restores it anywhere. It can be kept on this
// device, encrypted with a password. Unlocking from an Adena signature is
// still offered, with a warning: until wallets bind a signature to the site
// that asked for it, any site could ask for the same one and get the key.
const KDF_ROUNDS = 600000; // PBKDF2-SHA256, the OWASP recommendation
const b64 = (u8) => btoa(String.fromCharCode(...u8));
const unb64 = (s) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));
const accountAD = () => new TextEncoder().encode(`${scope()}:account`);
async function passKey(pass, salt, rounds) {
  const base = await crypto.subtle.importKey("raw", new TextEncoder().encode(pass), "PBKDF2", false, ["deriveKey"]);
  return crypto.subtle.deriveKey({ name: "PBKDF2", hash: "SHA-256", salt, iterations: rounds }, base, { name: "AES-GCM", length: 256 }, false, ["encrypt", "decrypt"]);
}
async function saveAccount(key, pass) {
  const salt = crypto.getRandomValues(new Uint8Array(16));
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const ct = await crypto.subtle.encrypt({ name: "AES-GCM", iv, additionalData: accountAD() }, await passKey(pass, salt, KDF_ROUNDS), new TextEncoder().encode(key));
  store.set("account", { v: 1, rounds: KDF_ROUNDS, salt: b64(salt), iv: b64(iv), ct: b64(new Uint8Array(ct)) });
}
async function loadAccount(pass) {
  const a = store.get("account", null);
  if (!a) throw new Error("No account is saved on this device.");
  let pt;
  try {
    pt = await crypto.subtle.decrypt({ name: "AES-GCM", iv: unb64(a.iv), additionalData: accountAD() }, await passKey(pass, unb64(a.salt), a.rounds), unb64(a.ct));
  } catch { throw new Error("Wrong password. Forgot it? Use your Secret Recovery Key."); }
  return new TextDecoder().decode(pt);
}

// The account dialog: unlock the copy saved here, create an account, or
// restore one; Adena signing sits below, behind its warning.
let newKey = ""; // a created account's key, until it is opened
let newPass = ""; // its device password, until it is opened
function uMsg(text, warn) { $("u-msg").className = "hint" + (warn ? " warn" : ""); $("u-msg").textContent = text; }
function openUnlock(mode) {
  const saved = !!store.get("account", null) && !!crypto.subtle && mode !== "restore";
  newKey = "";
  $("u-saved").hidden = !saved;
  $("u-start").hidden = saved;
  $("u-form").hidden = true;
  const adena = !!(session && session.kind === "adena");
  $("u-adena-box").hidden = !adena;
  // Someone who unlocked with Adena before finds that option open.
  $("u-adena-box").open = adena && !saved && !!store.get(`fp:${session.address}`, null);
  $("u-pass").value = "";
  newPass = "";
  uMsg("");
  openModal("m-unlock");
  if (mode === "restore") showAccountForm(false);
  else if (saved) $("u-pass").focus();
}
// A new account follows the MetaMask order: a device password, then the
// Secret Recovery Key behind a reveal, then its last characters typed back
// (as wallets ask for seed words back). A restore pastes the key and may
// set a device password.
function showAccountForm(created) {
  $("u-saved").hidden = $("u-start").hidden = true;
  $("u-form").hidden = false;
  $("u-steps").hidden = !created;
  $("u-key").readOnly = created;
  $("u-key").value = created ? newKey : "";
  $("u-check").value = "";
  $("u-newpass").value = $("u-newpass2").value = "";
  newPass = "";
  accountStep(!created ? "restore" : crypto.subtle ? "pass" : "show");
}
function accountStep(step) {
  const restore = step === "restore";
  for (const li of $("u-steps").children) li.className = li.dataset.step === step ? "on" : "";
  $("u-pass-new").hidden = !(step === "pass" || (restore && crypto.subtle)); // no Web Crypto (plain http): nothing is saved
  $("u-pass-actions").hidden = step !== "pass";
  $("u-pass-intro").innerHTML = restore
    ? "<b>Device password (optional).</b> Keeps a locked copy of the key in this browser, so you do not paste it on each visit. It only unlocks this browser, and nobody can reset it."
    : "<b>Create a device password.</b> It unlocks Speakeasy in this browser only. Nobody can reset it for you: if you forget it, your Secret Recovery Key opens your balance. Clearing this site's data, a private window or a browser cleanup also removes the locked copy, so the key is what you must keep.";
  $("u-show").hidden = !(step === "show" || restore);
  $("u-form-intro").innerHTML = restore
    ? "Paste your Secret Recovery Key."
    : "<b>Write down your Secret Recovery Key.</b> It is the only way back into your balance on a new device, or if this browser's data goes. Anyone holding it can spend your private balance.";
  secret("u", !restore);
  $("u-next").hidden = step !== "show";
  $("u-next").disabled = true;
  $("u-verify").hidden = step !== "verify";
  $("u-open").hidden = !(step === "verify" || restore);
  uMsg("");
  if (restore) $("u-key").focus();
  else if (step === "pass") $("u-newpass").focus();
  else if (step === "verify") $("u-check").focus();
}
// A key box shown blurred until its Reveal button is pressed.
function secret(id, hide) {
  $(`${id}-secret`).classList.toggle("hidden-key", hide);
  $(`${id}-reveal`).hidden = !hide;
  $(`${id}-key`).tabIndex = hide ? -1 : 0;
  $(`${id}-copy`).hidden = hide;
  if ($(`${id}-tips`)) $(`${id}-tips`).hidden = hide;
}
$("u-reveal").onclick = () => { secret("u", false); $("u-next").disabled = false; };
$("u-pass-next").onclick = () => {
  const p1 = $("u-newpass").value, p2 = $("u-newpass2").value;
  if (p1.length < 10) return uMsg("Use a device password of at least 10 characters.", true);
  if (p1 !== p2) return uMsg("The device passwords do not match.", true);
  newPass = p1;
  accountStep("show");
};
$("u-pass-skip").onclick = () => { newPass = ""; accountStep("show"); };
$("u-next").onclick = () => accountStep("verify");
$("u-back").onclick = () => { accountStep("show"); secret("u", false); $("u-next").disabled = false; };
$("u-saved-restore").onclick = () => openUnlock("restore");
async function useKey(k, onOpen) {
  const before = session;
  session = session && session.kind === "adena" ? { ...session, owner: null } : { kind: "key" };
  try { await openAccount(k, onOpen); } catch (e) { if (!V.key) session = before; render(); throw e; }
}
$("u-create").onclick = async () => {
  try { newKey = (await prover("vaultAccount", "")).key; showAccountForm(true); } catch (e) { uMsg(e.message, true); }
};
$("u-restore").onclick = () => showAccountForm(false);
$("u-copy").onclick = () => copy(newKey, "Secret Recovery Key");
$("u-open").onclick = async () => {
  const created = !!newKey;
  const k = created ? newKey : $("u-key").value.trim();
  if (created && $("u-check").value.trim().toLowerCase() !== newKey.slice(-6).toLowerCase()) return uMsg("Those are not the last 6 characters of your Secret Recovery Key. Check your saved copy, or show the key again.", true);
  if (!created && !k.startsWith("speakeasy-key-v1-")) return uMsg("That is not a Speakeasy Secret Recovery Key (speakeasy-key-v1-…).", true);
  let pass = newPass;
  if (!created) {
    const p1 = $("u-newpass").value, p2 = $("u-newpass2").value;
    if (p1 || p2) {
      if (p1.length < 10) return uMsg("Use a device password of at least 10 characters.", true);
      if (p1 !== p2) return uMsg("The device passwords do not match.", true);
    }
    pass = p1;
  }
  try {
    uMsg("Opening your private balance…");
    // Saved before the account opens, so a reload cannot lose the device copy.
    await useKey(k, async (key) => {
      if (pass) await saveAccount(key, pass);
      newKey = newPass = "";
      $("u-key").value = "";
      $("m-unlock").close();
      toast(created ? "Private account created" : "Restored", created ? "Deposit to fund it." : "Rebuilding your private balance from the chain.");
    });
  } catch (e) { uMsg(e.message, true); }
};
$("u-pass-go").onclick = async () => {
  try {
    uMsg("Unlocking…");
    await useKey(await loadAccount($("u-pass").value), () => { $("u-pass").value = ""; $("m-unlock").close(); });
    toast("Private balance unlocked", gnot(V.balance));
  } catch (e) { uMsg(e.message, true); }
};
$("u-pass").onkeydown = (e) => { if (e.key === "Enter") $("u-pass-go").click(); };
$("u-forget").onclick = () => {
  if (!confirm("Remove the locked copy from this browser? Only your Secret Recovery Key opens the balance after this.")) return;
  store.del("account");
  openUnlock();
};
$("u-adena").onclick = async () => {
  try { await unlockAdena(); $("m-unlock").close(); } catch (e) { uMsg(e.message, true); }
};

// The Adena option: the key comes from a signature over a fixed message.
// Adena signs deterministically, which is checked once per account.
function unlockMessage(addr) {
  return `Speakeasy private account\n\nSigning creates the key to your private balance in ${cfg.vault} on ${cfg.chainId}.\nAccount: ${addr}\n\nOnly sign this in the Speakeasy app. Anyone holding this signature can spend your private balance.`;
}
async function unlockAdena() {
  const addr = await ensureAccount();
  if (onWrongChain()) throw new Error(`Adena is on ${session.chainId}. Switch it to ${cfg.chainId} first.`);
  if (typeof window.adena.SignArbitrary !== "function") throw new Error("This Adena version cannot sign messages. Update Adena, or restore with a Secret Recovery Key.");
  const r = await withAdena((a) => a.SignArbitrary({ signer: addr, data: unlockMessage(addr) }));
  const sig = r && r.data && r.data.signature && r.data.signature.signature;
  if (!sig) throw new Error((r && r.message) || "The signature was declined.");
  const acct = await prover("vaultAccountFromSignature", sig);
  const fp = toHex((await sha256("fp\x00" + acct.key)).slice(0, 8));
  const known = store.get(`fp:${addr}`, null);
  if (known && known !== fp) throw new Error("Your wallet gave a different key than last time, so your earlier balance would not show. Check you picked the same account in Adena.");
  store.set(`fp:${addr}`, fp);
  session.owner = addr;
  await openAccount(acct.key);
  toast("Private balance unlocked", gnot(V.balance));
}

// onOpen gets the loaded key and runs before the account counts as open
// (so a reload cannot catch it half saved) and before the slow scan.
async function openAccount(key, onOpen) {
  const r = await prover("vaultAccount", key);
  if (onOpen) await onOpen(r.key);
  V.key = r.key;
  V.address = r.address;
  saveSession();
  await hist.open();
  render();
  await vaultRefresh();
}
// Remembers which wallet is connected, never the account key.
function saveSession(s = session) {
  sessionStorage.setItem(`${scope()}:session`, JSON.stringify({ kind: s.kind }));
}

async function disconnect() {
  sessionStorage.removeItem(`${scope()}:session`);
  session = null; pubBalance = null;
  V.key = V.address = ""; V.notes = []; V.balance = V.incoming = 0;
  V.leaves = V.outs = V.nulls = 0;
  hist.close();
  await prover("vaultForget").catch(() => {});
  closeDrawer();
  render();
}

// vaultLogs downloads the whole tree, outputs log and nullifier log (all
// public, all of them), so the node cannot tell whose notes are wanted.
async function vaultLogs() {
  const [total, outTotal, nullTotal] = await Promise.all([qNum("NextIndex()", "uint64"), qNum("OutputCount()", "uint64"), qNum("NullifierCount()", "uint64")]);
  if (total < V.leaves || outTotal < V.outs || nullTotal < V.nulls) { // the vault was reset or redeployed
    await prover("vaultReset");
    V.leaves = V.outs = V.nulls = 0;
  }
  while (V.leaves < total) {
    const page = qString(await qv(`Commitments(${V.leaves}, 512)`));
    if (!page) break;
    const fresh = page.split(",");
    const r = await prover("vaultSyncLeaves", fresh, total);
    V.leaves += fresh.length;
    if (r.count !== V.leaves) throw new Error("vault tree out of sync; reload the page");
  }
  while (V.outs < outTotal) {
    const page = qString(await qv(`Outputs(${V.outs}, 512)`));
    if (!page) break;
    const fresh = page.split(",");
    const r = await prover("vaultAddOutputs", fresh);
    V.outs += fresh.length;
    if (r.count !== V.outs) throw new Error("vault outputs out of sync; reload the page");
  }
  while (V.nulls < nullTotal) {
    const page = qString(await qv(`Nullifiers(${V.nulls}, 512)`));
    if (!page) break;
    const r = await prover("vaultAddNullifiers", page);
    V.nulls += page.length / 64;
    if (r.count !== V.nulls) throw new Error("vault nullifiers out of sync; reload the page");
  }
  V.setSize = total;
  V.full = await qBool("IsFull()");
  V.labelMode = await qBool("LabelMode()");
}
async function vaultSync() {
  await vaultLogs();
  const st = await prover("vaultScan", cfg.vault, cfg.chainId);
  V.notes = st.notes || [];
  V.balance = st.balance;
  V.incoming = st.incoming;
}

// The association-set provider's latest label set, while one is active.
// Cached by root, so the provider sees no fetch right before a withdrawal.
let assocCache = null;
async function vaultAssocSet() {
  if (!V.labelMode || !(await qBool("AssociationActive()"))) return null;
  const latest = qString(await qv("AssociationRoot()")).toLowerCase();
  if (assocCache && assocCache.root === latest) return assocCache.leaves;
  const uri = qString(await qv("AssociationURI()"));
  if (!/^https?:\/\//.test(uri)) throw new Error("This vault's association-set provider has not published a downloadable set yet.");
  const r = await fetch(uri);
  if (!r.ok) throw new Error(`association set: HTTP ${r.status}`);
  const set = await r.json();
  if (!set || typeof set.root !== "string" || set.root.toLowerCase() !== latest || !Array.isArray(set.leaves)) throw new Error("The published association set does not match the provider's latest root.");
  assocCache = { root: latest, leaves: set.leaves.map((l) => String(l).toLowerCase()) };
  return assocCache.leaves;
}

// Syncs and proofs are serialised, so a refresh never feeds the tree twice
// or rescans under a proof.
let lock = Promise.resolve();
function locked(fn) {
  const p = lock.then(fn, fn);
  lock = p.catch(() => {});
  return p;
}
function vaultRefresh() {
  return locked(async () => {
    if (!V.key) return;
    V.scanning = true;
    render();
    try {
      await vaultSync();
      if (V.labelMode) vaultAssocSet().catch(() => {});
    } catch (e) {
      toast("Could not read the vault", e.message, true);
    } finally {
      V.scanning = false;
      render();
    }
  });
}
// After a transaction, rescan every few seconds until nothing is arriving.
let watching = null;
function watchIncoming() {
  if (watching) return;
  let tries = 0;
  watching = setInterval(async () => {
    tries++;
    await vaultRefresh();
    refreshPool();
    if ((!V.incoming && tries > 1) || tries > 60) { clearInterval(watching); watching = null; }
  }, 4000);
}

// One proof: sync, rules, then prove, all under the lock.
function prove(onStep, kind, to, amount, relayer, fee, depositor = "") {
  return locked(async () => {
    await vaultSync();
    const assoc = kind !== "deposit" ? await vaultAssocSet() : null;
    const rules = await prover("vaultRules", !!V.labelMode, assoc);
    if (assoc && rules.assocRoot !== assocCache.root) throw new Error("The association set's leaves do not match its root.");
    onProgress = onStep;
    try { return await prover("vaultProve", kind, to, amount, relayer, fee, depositor); }
    finally { onProgress = null; }
  });
}

// notePair mirrors vault.pickPair: two spendable notes, largest or smallest
// (sharing a label in label mode), or one when no pair qualifies.
function notePair(largest) {
  const avail = V.notes.filter((n) => n.inTree && !n.spent).sort((a, b) => (largest ? b.amount - a.amount : a.amount - b.amount));
  if (!V.labelMode) return avail.slice(0, 2);
  for (let i = 0; i < avail.length; i++) for (let j = i + 1; j < avail.length; j++) if (avail[i].label === avail[j].label) return [avail[i], avail[j]];
  return avail.slice(0, 1);
}
const drainAmount = () => notePair(true).reduce((s, n) => s + n.amount, 0);

const route = () => document.querySelector("input[name=route]:checked").value;
let tab = "deposit";
// gate: the step before the action (connect, unlock), in muted brass.
function setBtn(id, label, enabled, gate) {
  const b = $(id);
  b.textContent = label;
  b.disabled = !enabled;
  b.classList.toggle("gate", !!gate);
  if (gate) b.dataset.icon = /connect/i.test(label) ? "wallet" : "lock";
  else delete b.dataset.icon;
}
function setHint(id, text, cls) {
  $(id).className = "hint" + (cls ? " " + cls : "");
  $(id).textContent = text || "";
}
// gate returns the label for the main button while the account is not
// ready to act, or "" when it is.
function gate(needsSigner) {
  if (!session) return ["Connect wallet", true];
  if (session.kind === "adena" && session.needsConnect && (needsSigner || !V.key)) return ["Connect this Adena account", true];
  if (onWrongChain() && (needsSigner || !V.key)) return [`Switch Adena to ${cfg.chainName || cfg.chainId}`, true];
  if (!V.key) return ["Unlock private balance", true];
  if (needsSigner && session.kind !== "adena") return ["Connect Adena", true];
  return null;
}

function render() {
  if (!cfg) return;
  const connected = !!session;
  $("connect").hidden = connected;
  $("account").hidden = !connected;
  if (connected) $("account-label").textContent = session.kind === "adena" ? (session.needsConnect ? "Account not connected" : short(session.address)) : "Recovery key";
  $("priv-chip").hidden = !session;
  $("priv-chip").classList.toggle("locked", !V.key);
  $("priv-chip-text").textContent = !V.key ? "Unlock" : V.scanning && !V.leaves ? "…" : gnot(V.balance);
  document.querySelectorAll(".priv-bal").forEach((el) => { el.textContent = !V.key ? (session ? "locked" : "connect to see") : V.scanning && !V.leaves ? "…" : gnot(V.balance); });
  $("arriving").hidden = !V.incoming;
  $("arriving").textContent = V.incoming ? `+${gnot(V.incoming)} arriving. It becomes spendable once the relayer adds it to the tree, usually within a minute.` : "";
  renderDeposit();
  renderSend();
  renderWithdraw();
  renderDrawer();
}

function renderDeposit() {
  const u = parseAmount($("dep-amount").value);
  const adena = session && session.kind === "adena";
  $("pub-balance").textContent = adena && pubBalance !== null ? `Balance: ${fmt(pubBalance)}` : "";
  $("dep-presets").hidden = !(adena && pubBalance !== null);
  $("dep-fee").textContent = `≈ ${gnot(gasFee(VAULT_GAS))}`;
  $("dep-storage").textContent = `≈ ${gnot(STORAGE_EST)}`;
  $("dep-set").textContent = stats ? plural(stats.notes, "note") : "";
  setHint("dep-hint", u && u % 100_000 !== 0 ? "Unusual amounts are easy to match to a later withdrawal. Round amounts blend in." : "", "warn");
  const g = gate(true);
  if (g) setBtn("dep-btn", g[0], g[1], true);
  else if (!proverOk) setBtn("dep-btn", "Loading prover…", false);
  else if (!u) setBtn("dep-btn", "Enter an amount", false);
  else if (pubBalance !== null && pubBalance < u + depositCost()) setBtn("dep-btn", "Insufficient GNOT balance", false);
  else setBtn("dep-btn", `Deposit ${gnot(u)}`, !V.busy);
}

let addrCheck = { text: "", ok: null };
function renderSend() {
  const u = parseAmount($("snd-amount").value);
  const to = $("snd-to").value.trim();
  const fee = relayFee(V.relayer, "send", u);
  $("snd-presets").hidden = !(V.key && V.balance);
  $("snd-fee").textContent = !V.relayer ? "No relayer" : gnot(fee);
  $("snd-total").textContent = u ? gnot(u + fee) : "";
  if (to && to !== addrCheck.text) {
    addrCheck = { text: to, ok: null };
    prover("vaultCheckAddress", to).then(() => { if (addrCheck.text === to) { addrCheck.ok = true; render(); } })
      .catch((e) => { if (addrCheck.text === to) { addrCheck.ok = e.message.replace(/^shielded: /, ""); render(); } });
  }
  let hint = "";
  if (to && !to.startsWith("speakeasy1")) hint = to.startsWith("g1") ? "That is a wallet address. Use Withdraw to pay a g1 address." : "A speakeasy1 address starts with speakeasy1.";
  else if (to && addrCheck.text === to && typeof addrCheck.ok === "string") hint = /checksum/.test(addrCheck.ok) ? "This address has a typo: its checksum does not match. Copy it again." : `Invalid address: ${addrCheck.ok}.`;
  else if (to && to === V.address) hint = "That is your own address.";
  setHint("snd-hint", hint, "warn");
  const g = gate(false);
  if (g) setBtn("snd-btn", g[0], g[1], true);
  else if (V.scanning && !V.leaves) setBtn("snd-btn", "Reading your notes…", false);
  else if (!proverOk) setBtn("snd-btn", "Loading prover…", false);
  else if (!V.relayer) setBtn("snd-btn", "No relayer available", false);
  else if (!V.balance) setBtn("snd-btn", "No private balance", false);
  else if (!u) setBtn("snd-btn", "Enter an amount", false);
  else if (u + fee > V.balance) setBtn("snd-btn", "Insufficient private balance", false);
  else if (!to) setBtn("snd-btn", "Enter a speakeasy1 address", false);
  else if (hint || addrCheck.ok !== true) setBtn("snd-btn", addrCheck.ok === null && !hint ? "Checking address…" : "Invalid address", false);
  else setBtn("snd-btn", `Send ${gnot(u)} privately`, !V.busy);
}

// Accounts that would tie a withdrawal back to you.
function linkedAccounts() {
  const a = hist.list.filter((h) => h.kind === "deposit").map((h) => h.from);
  if (session && session.owner) a.push(session.owner);
  if (session && session.address) a.push(session.address);
  return a;
}
function withdrawPlan() {
  const via = V.relayer ? route() : "wallet";
  const kind = V.full ? "drain" : "withdraw";
  const u = V.full ? drainAmount() : parseAmount($("wd-amount").value);
  const fee = via === "relayer" ? relayFee(V.relayer, kind, u) : 0;
  // A drain pays out whole notes: the fee comes out of them.
  const out = V.full ? Math.max(0, u - fee) : u;
  const pfee = protocolCut(out, V.protocolBps);
  return { via, kind, u, fee, out, pfee, receive: out - pfee, spend: V.full ? u : u + fee };
}
function renderWithdraw() {
  const relayerLabel = document.querySelector("input[name=route][value=relayer]").closest("label");
  relayerLabel.classList.toggle("disabled", !V.relayer);
  // Without a relayer only the wallet can send; once one answers, the
  // relayer is the default again unless the visitor picked the wallet.
  if (!V.relayer) document.querySelector("input[name=route][value=wallet]").checked = true;
  else if (!routePicked) document.querySelector("input[name=route][value=relayer]").checked = true;
  $("wd-amount").disabled = V.full;
  if (V.full && V.key) $("wd-amount").value = inputUnits(drainAmount());
  const p = withdrawPlan();
  const to = $("wd-to").value.trim();
  $("wd-presets").hidden = !(V.key && V.balance) || V.full;
  $("route-hint").textContent = V.full
    ? "The vault is full and only pays out whole notes: your two largest notes are withdrawn in full."
    : p.via === "relayer"
      ? "The relayer sends the withdrawal and keeps a small fee. The recipient needs no gas, and your wallet never touches it."
      : session && session.kind === "adena" && linkedAccounts().slice(0, -1).includes(session.address)
        ? `Gas would be paid by ${short(session.address)}, which you deposited from. Switch to another account in Adena first.`
        : session && session.kind === "adena" ? `Gas is paid by ${short(session.address)}, the account active in Adena.` : "Your wallet sends it and pays gas. Use a different account than the one you deposited from.";
  $("wd-route").textContent = p.via === "relayer" ? `Relayer ${short(V.relayer.address)}` : session && session.address ? `${short(session.address)} (pays gas)` : "Your wallet (pays gas)";
  $("wd-fee").textContent = p.via === "relayer" ? (p.u ? gnot(p.fee) : V.relayer ? `gas + ${pctLabel(V.relayer.feeBps)}` : "") : `≈ ${gnot(gasFee(VAULT_GAS))} gas`;
  $("wd-pfee-row").hidden = !V.protocolBps;
  $("wd-pfee").textContent = p.u ? `${gnot(p.pfee)} (${pctLabel(V.protocolBps)})` : pctLabel(V.protocolBps);
  $("wd-receive").textContent = p.u ? gnot(p.receive) : "";
  const set = V.setSize || (stats && stats.notes) || 0;
  const lvl = set >= 100 ? ["good", "Strong"] : set >= SMALL_SET ? ["fair", "Fair"] : ["weak", "Weak"];
  $("wd-cover").innerHTML = set ? `<span class="${lvl[0]}">${lvl[1]}</span> · ${plural(set, "note")} in the vault` : "";
  let hint = "";
  if (to && !ADDR_RE.test(to)) hint = to.startsWith("speakeasy1") ? "That is a private address. Use Send to pay it." : "Enter a valid g1 address.";
  else if (to && linkedAccounts().includes(to)) hint = "This address is linked to you (you deposit or sign from it). Withdrawing to it undoes the privacy. Use a fresh address.";
  setHint("to-hint", hint, "warn");
  const g = gate(p.via === "wallet");
  if (g) setBtn("wd-btn", g[0], g[1], true);
  else if (V.scanning && !V.leaves) setBtn("wd-btn", "Reading your notes…", false);
  else if (!proverOk) setBtn("wd-btn", "Loading prover…", false);
  else if (!V.balance) setBtn("wd-btn", "No private balance", false);
  else if (!p.u) setBtn("wd-btn", "Enter an amount", false);
  else if (p.spend > V.balance || p.receive <= 0) setBtn("wd-btn", "Insufficient private balance", false);
  else if (!to) setBtn("wd-btn", "Enter a recipient", false);
  else if (hint) setBtn("wd-btn", ADDR_RE.test(to) ? "Use a fresh address" : "Invalid address", false);
  else setBtn("wd-btn", `Withdraw ${gnot(p.receive)}`, !V.busy);
}

document.querySelectorAll(".tab").forEach((t) => {
  t.onclick = () => {
    tab = t.dataset.tab;
    document.querySelectorAll(".tab").forEach((x) => x.classList.toggle("active", x === t));
    for (const k of ["deposit", "send", "withdraw"]) $(`tab-${k}`).hidden = k !== tab;
    render();
  };
});
function presets(id, input, max) {
  document.querySelectorAll(`#${id} button`).forEach((b) => {
    b.onclick = () => {
      const m = max();
      $(input).value = m > 0 ? inputUnits(Math.floor((m * Number(b.dataset.pct)) / 100)) : "";
      document.querySelectorAll(`#${id} button`).forEach((x) => x.classList.toggle("on", x === b));
      render();
    };
  });
  $(input).addEventListener("input", () => document.querySelectorAll(`#${id} button`).forEach((x) => x.classList.remove("on")));
}
// Presets are a share of what you hold, leaving room for fees.
presets("dep-presets", "dep-amount", () => Math.floor(((pubBalance || 0) - depositCost() - 100_000) / 100_000) * 100_000);
presets("snd-presets", "snd-amount", () => V.balance - relayFee(V.relayer, "send", 0));
presets("wd-presets", "wd-amount", () => {
  if (route() !== "relayer" || !V.relayer) return V.balance;
  // The relayer's share grows with the amount: find the largest u with u + fee(u) <= balance.
  let u = V.balance - V.relayer.fee;
  while (u > 0 && u + relayFee(V.relayer, "withdraw", u) > V.balance) u -= Math.max(1, Math.ceil((u + relayFee(V.relayer, "withdraw", u) - V.balance)));
  return u;
});
// Amount fields take a plain number only: digits and one decimal point
// (a comma counts as one), at most 9 whole digits and DEC decimals,
// the same shape parseAmount accepts.
function cleanAmount(s) {
  const [w, ...rest] = s.replace(/,/g, ".").replace(/[^\d.]/g, "").split(".");
  return rest.length ? `${w.slice(0, 9)}.${rest.join("").slice(0, DEC)}` : w.slice(0, 9);
}
for (const id of ["dep-amount", "snd-amount", "wd-amount"]) {
  const el = $(id);
  el.addEventListener("input", () => {
    const clean = cleanAmount(el.value);
    if (clean === el.value) return;
    const caret = el.selectionStart - (el.value.length - clean.length);
    el.value = clean;
    el.setSelectionRange(Math.max(0, caret), Math.max(0, caret));
  });
}
for (const id of ["dep-amount", "snd-amount", "snd-to", "wd-amount", "wd-to"]) $(id).addEventListener("input", render);
let routePicked = false;
document.querySelectorAll("input[name=route]").forEach((r) => { r.onchange = () => { routePicked = true; render(); }; });

async function mainAction(kind) {
  if (!session) { openModal("m-connect"); return; }
  const needsSigner = kind === "deposit" || (kind === "withdraw" && withdrawPlan().via === "wallet");
  try {
    if (session.kind === "adena" && session.needsConnect && (needsSigner || !V.key)) { await ensureAccount(); return; }
    if (onWrongChain() && (needsSigner || !V.key)) { await switchNetwork(); return; }
    if (!V.key) { openUnlock(); return; }
    if (needsSigner && session.kind !== "adena") { openModal("m-connect"); return; }
  } catch (e) { toast("Could not continue", e.message, true); return; }
  if (kind === "deposit") reviewDeposit();
  else if (kind === "send") reviewSend();
  else reviewWithdraw();
}
$("dep-btn").onclick = () => mainAction("deposit");
$("snd-btn").onclick = () => mainAction("send");
$("wd-btn").onclick = () => mainAction("withdraw");

const flow = {
  open(title, body, confirmLabel, onConfirm) {
    $("flow-title").textContent = title;
    $("flow-body").innerHTML = body;
    $("flow-steps").hidden = true;
    $("flow-result").innerHTML = "";
    const b = $("flow-btn");
    b.hidden = !confirmLabel;
    b.disabled = false;
    b.textContent = confirmLabel || "";
    b.onclick = onConfirm;
    openModal("m-flow");
  },
  steps(labels, title) {
    if (title) $("flow-title").textContent = title;
    $("flow-body").innerHTML = "";
    $("flow-result").innerHTML = "";
    const ol = $("flow-steps");
    ol.hidden = false;
    ol.innerHTML = labels.map((l) => `<li><span>${esc(l)}</span><span class="t"></span></li>`).join("");
    $("flow-btn").hidden = true;
    openModal("m-flow");
    const items = [...ol.children];
    let i = -1;
    return {
      next(note) {
        if (i >= 0 && items[i]) { items[i].className = "done"; if (note) items[i].lastChild.textContent = note; }
        i++;
        if (items[i]) items[i].className = "doing";
      },
      note(text) { if (items[i]) items[i].lastChild.textContent = text; },
      fail() { if (items[i]) items[i].className = "fail"; },
    };
  },
  done(html, title) {
    if (title) $("flow-title").textContent = title;
    $("flow-steps").hidden = true;
    $("flow-result").innerHTML = html;
    const b = $("flow-btn");
    b.hidden = false;
    b.textContent = "Done";
    b.onclick = () => $("m-flow").close();
  },
  error(msg, extra) {
    $("flow-result").innerHTML = `<div class="err-box">${esc(msg)}</div>`;
    if (extra) $("flow-result").append(extra);
    const b = $("flow-btn");
    b.hidden = false;
    b.textContent = "Close";
    b.onclick = () => $("m-flow").close();
  },
};
// Runs one transaction flow, so only one runs at a time.
async function run(fn) {
  if (V.busy) return;
  V.busy = true;
  render();
  try { await fn(); } finally { V.busy = false; render(); }
}
const hexToB64 = (h) => btoa(String.fromCharCode(...h.match(/../g).map((x) => parseInt(x, 16))));
function transactArgs(p) {
  return [p.proof, hexToB64(p.root), hexToB64(p.assocRoot), hexToB64(p.nullifiers[0]), hexToB64(p.nullifiers[1]),
    hexToB64(p.outputs[0]), hexToB64(p.outputs[1]), p.depositNonce, String(p.extAmount), String(p.fee),
    p.recipient, p.relayer, p.enc[0], p.enc[1]];
}
async function signTransact(p, send) {
  const msg = { type: "/vm.m_call", value: { caller: session.address, send, max_deposit: "", pkg_path: cfg.vault, func: "Transact", args: transactArgs(p) } };
  const r = await withAdena((a) => a.DoContract({ messages: [msg], gasFee: gasFee(VAULT_GAS), gasWanted: VAULT_GAS, memo: "" }));
  if (!(r && r.status === "success")) throw new Error((r && r.message) || "The wallet declined.");
  return (r.data && (r.data.hash || r.data.txHash)) || r.hash || "";
}
const proofStep = (s) => (m) => s.note(/proof/i.test(m) ? "proving…" : "downloading the proving key…");
const warnBox = (lines, bad) => lines.map((t) => `<div class="note-box${bad ? " bad" : ""}">${esc(t)}</div>`).join("");
const setWarnings = () => (V.setSize && V.setSize < SMALL_SET ? [`Only ${V.setSize} ${V.setSize === 1 ? "note" : "notes"} in the vault so far, so the crowd you hide in is small.`] : []);

function reviewDeposit() {
  const u = parseAmount($("dep-amount").value);
  const warn = [];
  if (u % 100_000 !== 0) warn.push("Unusual amounts are easy to match to a later withdrawal. Round amounts blend in.");
  flow.open("Review deposit", `
    <div class="review"><small>You deposit</small><div class="big">${esc(gnot(u))}</div><small>into the Speakeasy vault as a private note</small></div>
    <div class="rows">
      <div class="row-kv"><span>From</span><span>${esc(short(session.address))}</span></div>
      <div class="row-kv"><span>Network fee</span><span>≈ ${esc(gnot(gasFee(VAULT_GAS)))}</span></div>
      <div class="row-kv"><span>Storage deposit ${infoBtn("storage")}</span><span>≈ ${esc(gnot(STORAGE_EST))}</span></div>
      <div class="row-kv"><span>Anonymity set ${infoBtn("anon")}</span><span>${plural(V.setSize, "note")}</span></div>
      <p class="hint">Adena shows the exact fee before you sign.</p>
    </div>
    <div class="note-box">Deposits are public: anyone can see this account put ${esc(gnot(u))} into the vault. What you do with it afterwards is private.</div>
    ${warnBox(warn)}`,
    "Confirm deposit", () => run(() => runDeposit(u)));
}
async function runDeposit(u) {
  try { await ensureSigner(); } catch (e) { flow.error(e.message); return; }
  const s = flow.steps(["Build the proof in your browser", "Confirm in Adena", "Added to the vault"], "Depositing");
  try {
    s.next();
    const t0 = performance.now();
    const p = await prove(proofStep(s), "deposit", "", u, "", 0, session.address);
    s.next(`${((performance.now() - t0) / 1000).toFixed(1)} s`);
    const hash = await signTransact(p, `${u}ugnot`);
    s.next();
    await hist.add({ kind: "deposit", amount: u, tx: hash, from: session.address, outputs: p.outputs });
    $("dep-amount").value = "";
    await vaultRefresh();
    refreshPool();
    s.next();
    flow.done(`<div class="success"><div class="check">✓</div><span class="big">${esc(gnot(u))} deposited</span>
      <p>It becomes spendable once the relayer adds it to the tree, usually within a minute.</p><p>${txLink(hash)}</p></div>`, "Deposit sent");
    toast(`Deposited ${gnot(u)}`, "Arriving in your private balance");
    watchIncoming();
  } catch (e) {
    s.fail();
    flow.error(e.message);
    toast("Deposit failed", e.message, true);
  }
}

// The node and relayer still see this device's IP address. Said once.
function confirmNetPrivacy() {
  // On the onion address the node and relayer cannot see the IP address.
  if (ONION || localStorage.getItem("speakeasy:torAck") === "1") return Promise.resolve();
  const self = cfg.onion && cfg.onion.self;
  $("tor-self").hidden = !self;
  if (self) $("tor-self-url").textContent = self;
  return new Promise((resolve, reject) => {
    const d = $("m-tor");
    $("tor-ack").checked = false;
    const done = (ok) => {
      d.onclose = null;
      d.close();
      if (ok && $("tor-ack").checked) localStorage.setItem("speakeasy:torAck", "1");
      ok ? resolve() : reject(new Error("Cancelled."));
    };
    $("tor-go").onclick = () => done(true);
    $("tor-cancel").onclick = () => done(false);
    d.onclose = () => done(false);
    d.showModal();
  });
}

async function relayed(s, kind, to, amount) {
  const quoted = V.relayer;
  if (!quoted) throw new Error("No relayer is available right now. Try again in a minute.");
  const feeOf = (c) => relayFee(c, kind, amount);
  let first = true;
  const j = await failover(V.relayers.cands, feeOf(quoted), feeOf, async (c) => {
    // The relayer must still ask no more than its quote; the proof binds
    // exactly that fee and address.
    const info = await relayFetch(`${c.url}/v1/vault/info`);
    if (!Number.isSafeInteger(info.fee) || info.fee > c.fee || (info.fee_bps || 0) > (c.feeBps || 0) || info.address !== c.address) {
      if (c !== quoted) throw new RelayError(`${hostOf(c.url)} changed its fee`, 0);
      quoteRelayers();
      throw new Error("The relayer changed its fee or address. Review the new quote and try again.");
    }
    if (!first) s.note("trying another relayer…");
    first = false;
    const t0 = performance.now();
    const p = await prove(proofStep(s), kind, to, amount, c.address, feeOf(c));
    s.next(`${((performance.now() - t0) / 1000).toFixed(1)} s`);
    const res = await relayPost(`${c.url}/v1/vault/transact`, { proof: p.proof, root: p.root, nullifiers: p.nullifiers, outputs: p.outputs, ext_amount: p.extAmount, fee: p.fee, recipient: p.recipient, enc: p.enc, assoc_root: p.assocRoot });
    markRelayer(c.url, "ok");
    return { ...res, p, relayer: c.address, fee: feeOf(c) };
  }, (from, next) => toast("Relayer failed", `${hostOf(from.url)} did not answer. Trying ${hostOf(next.url)}.`, true));
  return j;
}
// When an amount needs more than two notes, the vault asks to combine them first.
const needsMerge = (e) => /merge notes first/i.test(e.message);
// A transaction spends at most two notes: can the two largest cover it?
const twoNotesCover = (spend) => notePair(true).reduce((a, n) => a + n.amount, 0) >= spend;
function mergeBox() {
  const box = document.createElement("div");
  box.className = "note-box";
  box.textContent = `Combine your two largest notes into one first (one private transaction, relayer fee ${V.relayer ? gnot(V.relayer.fee) : "small"}), then try again. `;
  const b = document.createElement("button");
  b.className = "pill-btn";
  b.textContent = "Combine notes";
  b.onclick = () => run(runMerge);
  box.append(b);
  return box;
}
function mergeOffer(err) { return needsMerge(err) ? mergeBox() : null; }
const plainError = (e) => (needsMerge(e) ? "This amount needs more than two of your notes." : e.message);
// The review when the amount needs more than two notes: combine first.
function offerMerge(title) {
  flow.open(title, "", "", null);
  $("flow-result").append(mergeBox());
  $("flow-result").firstChild.prepend("This amount needs more than two of your notes, and one transaction spends at most two. ");
}
async function runMerge() {
  const s = flow.steps(["Build the proof in your browser", "Relayer sends it", "Combined"], "Combining notes");
  try {
    s.next();
    const j = await relayed(s, "merge-largest", "", 0);
    s.next();
    await hist.add({ kind: "merge", amount: 0, tx: j.tx_hash, sender: j.relayer, outputs: j.p.outputs });
    await vaultRefresh();
    s.next();
    flow.done(`<div class="success"><div class="check">✓</div><span class="big">Notes combined</span><p>Try again once the new note arrives, usually within a minute.</p><p>${txLink(j.tx_hash)}</p></div>`, "Done");
    watchIncoming();
  } catch (e) { s.fail(); flow.error(e.message); }
}

function reviewSend() {
  const u = parseAmount($("snd-amount").value);
  const to = $("snd-to").value.trim();
  const fee = relayFee(V.relayer, "send", u);
  if (!twoNotesCover(u + fee)) { offerMerge("Combine notes first"); return; }
  const warn = setWarnings();
  if (V.labelMode) warn.push("This vault has an association-set provider: the recipient can see which deposit funded this payment.");
  flow.open("Review private send", `
    <div class="review"><small>You send</small><div class="big">${esc(gnot(u))}</div><small class="mono">to ${esc(to.slice(0, 18))}…${esc(to.slice(-8))}</small></div>
    <div class="rows">
      <div class="row-kv"><span>Relayer fee</span><span>${esc(gnot(fee))}</span></div>
      <div class="row-kv"><span>From your balance</span><span>${esc(gnot(u + fee))}</span></div>
      <div class="row-kv"><span>On chain</span><span>amount and both sides hidden</span></div>
    </div>
    <div class="note-box">Check the address ends in <b class="mono">${esc(to.slice(-8))}</b>. A private send cannot be undone.</div>
    ${warnBox(warn)}`,
    "Confirm send", () => run(() => runSend(u, to)));
}
async function runSend(u, to) {
  try { await confirmNetPrivacy(); } catch { flow.error("Nothing was sent."); return; }
  const s = flow.steps(["Build the proof in your browser", "Relayer sends it", "Delivered"], "Sending privately");
  try {
    s.next();
    await prover("vaultCheckAddress", to);
    const j = await relayed(s, "send", to, u);
    s.next();
    await hist.add({ kind: "send", amount: u, tx: j.tx_hash, to, sender: j.relayer, fee: j.fee, outputs: j.p.outputs });
    $("snd-amount").value = ""; $("snd-to").value = "";
    await vaultRefresh();
    refreshPool();
    s.next();
    flow.done(`<div class="success"><div class="check">✓</div><span class="big">${esc(gnot(u))} sent privately</span>
      <p>The recipient sees it arrive once it is added to the tree, usually within a minute.</p><p>${txLink(j.tx_hash)}</p></div>`, "Sent");
    toast(`Sent ${gnot(u)} privately`);
    watchIncoming();
  } catch (e) {
    s.fail();
    flow.error(plainError(e), mergeOffer(e));
    toast("Send failed", e.message, true);
  }
}

function reviewWithdraw() {
  const p = withdrawPlan();
  if (!V.full && !twoNotesCover(p.spend)) { offerMerge("Combine notes first"); return; }
  const to = $("wd-to").value.trim();
  const warn = setWarnings();
  const bad = [];
  const match = hist.list.find((h) => h.kind === "deposit" && Math.abs(h.amount - p.out) <= Math.max(p.fee, 1));
  if (match) warn.push(`This matches your ${gnot(match.amount)} deposit. Observers can link the two by amount. Withdraw a different amount, or in parts.`);
  if (p.out % 100_000 !== 0) warn.push("Unusual amounts stand out. Round amounts blend in.");
  const ld = hist.list.find((h) => h.kind === "deposit");
  if (ld && Date.now() - ld.at < 3600e3) warn.push(`You deposited ${Math.max(1, Math.round((Date.now() - ld.at) / 60e3))} min ago. Waiting longer, while others use the vault, makes timing analysis much harder.`);
  if (p.via === "wallet" && linkedAccounts().slice(0, -1).includes(session.address)) bad.push(`${short(session.address)} made your deposits. If it pays the gas, anyone can link this withdrawal to you. Switch to another account in Adena, or use the relayer.`);
  flow.open("Review withdrawal", `
    <div class="review"><small>Recipient gets</small><div class="big">${esc(gnot(p.receive))}</div><small class="mono">to ${esc(to)}</small></div>
    <div class="rows">
      <div class="row-kv"><span>Sent by</span><span>${p.via === "relayer" ? "Relayer " + esc(short(V.relayer.address)) : esc(short(session.address)) + " (pays gas)"}</span></div>
      <div class="row-kv"><span>Fee</span><span>${p.via === "relayer" ? esc(gnot(p.fee)) : "≈ " + esc(gnot(gasFee(VAULT_GAS))) + " gas"}</span></div>
      ${V.protocolBps ? `<div class="row-kv"><span>Protocol fee</span><span>${esc(gnot(p.pfee))}</span></div>` : ""}
      <div class="row-kv"><span>From your balance</span><span>${esc(gnot(p.spend))}</span></div>
    </div>
    ${warnBox(bad, true)}${warnBox(warn)}`,
    "Confirm withdrawal", () => run(() => runWithdraw(p, to)));
}
async function runWithdraw(p, to) {
  if (p.via === "wallet") { try { await ensureSigner(); } catch (e) { flow.error(e.message); return; } }
  else { try { await confirmNetPrivacy(); } catch { flow.error("Nothing was sent."); return; } }
  const s = flow.steps(["Build the proof in your browser", p.via === "relayer" ? "Relayer sends it" : "Confirm in Adena", "Recipient paid"], "Withdrawing");
  try {
    s.next();
    const before = await balanceOf(to).catch(() => null);
    let hash, sender, outputs;
    if (p.via === "relayer") {
      const j = await relayed(s, p.kind, to, p.u);
      hash = j.tx_hash; sender = j.relayer; outputs = j.p.outputs;
    } else {
      const t0 = performance.now();
      const pr = await prove(proofStep(s), p.kind, to, p.u, session.address, 0);
      s.next(`${((performance.now() - t0) / 1000).toFixed(1)} s`);
      hash = await signTransact(pr, "");
      sender = session.address; outputs = pr.outputs;
    }
    s.next();
    const after = await balanceOf(to).catch(() => null);
    await hist.add({ kind: "withdraw", amount: p.u, received: p.receive, tx: hash, to, via: p.via, sender, setSize: V.setSize, outputs });
    $("wd-amount").value = ""; $("wd-to").value = "";
    await vaultRefresh();
    refreshPool();
    s.next();
    const moved = before !== null && after !== null ? `<p>${esc(short(to))} went from ${esc(gnot(before))} to ${esc(gnot(after))}${p.via === "relayer" ? " without signing anything" : ""}.</p>` : "";
    flow.done(`<div class="success"><div class="check">✓</div><span class="big">${esc(gnot(p.receive))} sent</span>${moved}<p>${txLink(hash)}</p></div>`, "Withdrawal complete");
    toast(`Withdrew ${gnot(p.receive)}`, `to ${short(to)}`);
    watchIncoming();
  } catch (e) {
    s.fail();
    flow.error(plainError(e), mergeOffer(e));
    toast("Withdrawal failed", e.message, true);
  }
}

function showText(title, desc, value, ends) {
  $("text-title").textContent = title;
  $("text-desc").textContent = desc;
  $("text-value").value = value;
  $("text-ends").textContent = ends || "";
  $("text-copy").onclick = () => copy(value, title);
  openModal("m-text");
}
const showReceive = () => showText("Your private address",
  "Share this to receive GNOT privately from another Speakeasy account. Payments to it are hidden on chain. It is not a g1 wallet address: wallets and exchanges cannot send to it.",
  V.address, `Starts ${V.address.slice(0, 16)} · ends ${V.address.slice(-8)}. The last characters are a checksum, so a typo is caught.`);

let auditRep = null;
function openAudit(mine) {
  $("audit-src").hidden = mine;
  $("audit-out").hidden = true;
  $("audit-key").value = "";
  auditRep = null;
  closeDrawer();
  openModal("m-audit");
  if (mine) buildAudit("");
}
$("audit-go").onclick = () => {
  const k = $("audit-key").value.trim();
  if (!k.startsWith("speakeasy-view-v1-")) { toast("Not a viewing key", "Paste a key that starts with speakeasy-view-v1-.", true); return; }
  buildAudit(k);
};
async function vaultDeposits() {
  const n = await qNum("DepositCount()", "uint64");
  const out = [];
  while (out.length < n) {
    const page = qString(await qv(`Deposits(${out.length}, 512)`));
    if (!page) break;
    out.push(...page.split(","));
  }
  return out;
}
async function buildAudit(key) {
  const btn = $("audit-go");
  btn.disabled = true;
  btn.textContent = "Scanning the vault…";
  try {
    const r = await locked(async () => { await vaultLogs(); return prover("vaultAudit", key, await vaultDeposits()); });
    const rep = JSON.parse(r.json);
    // This browser's own history adds times, hashes and the exact kind.
    const local = new Map();
    if (V.address && rep.address === V.address) for (const h of hist.list) for (const cm of h.outputs || []) local.set(String(cm).toLowerCase(), h);
    auditRep = { rep, local, at: new Date() };
    renderAudit();
  } catch (e) {
    toast("Could not build the report", e.message.replace(/^shielded: /, ""), true);
  } finally {
    btn.disabled = false;
    btn.textContent = "Build report";
  }
}
const KIND_LABEL = { deposit: "Deposit", received: "Received", sent: "Sent", withdrawn: "Withdrawn or merged" };
const LOCAL_KIND = { deposit: "Deposit", send: "Sent", withdraw: "Withdrawal", drain: "Withdrawal", merge: "Merge", "merge-largest": "Merge" };
function auditRows() {
  const { rep, local } = auditRep;
  return (rep.transactions || []).map((t) => {
    const h = (t.notes || []).map((cm) => local.get(String(cm).toLowerCase())).find(Boolean);
    return {
      seq: t.seq, type: (h && LOCAL_KIND[h.kind]) || KIND_LABEL[t.kind] || t.kind,
      inU: t.in_ugnot, outU: t.out_ugnot, net: t.net_ugnot,
      status: t.pending ? "awaiting insertion" : "settled", origin: t.origin || "",
      when: h && h.at ? new Date(h.at).toISOString().replace("T", " ").slice(0, 16) + " UTC" : "",
      tx: (h && h.tx) || "", to: (h && h.to) || "",
    };
  });
}
function renderAudit() {
  const { rep } = auditRep;
  $("audit-out").hidden = false;
  $("a-addr").textContent = `${rep.address} · ${cfg.vault} · ${auditRep.at.toISOString().replace("T", " ").slice(0, 16)} UTC`;
  $("a-bal").textContent = gnot(rep.balance_ugnot);
  $("a-inc").textContent = gnot(rep.incoming_ugnot);
  $("a-tin").textContent = gnot(rep.total_in_ugnot);
  $("a-tout").textContent = gnot(rep.total_out_ugnot);
  const body = $("a-rows");
  body.textContent = "";
  const rows = auditRows();
  if (!rows.length) {
    const tr = document.createElement("tr");
    const td = document.createElement("td");
    td.colSpan = 6;
    td.className = "muted";
    td.textContent = "No transactions for this account in this vault.";
    tr.append(td);
    body.append(tr);
    return;
  }
  for (const r of rows) {
    const tr = document.createElement("tr");
    const cell = (text, cls) => { const td = document.createElement("td"); if (cls) td.className = cls; td.textContent = text; tr.append(td); return td; };
    cell(String(r.seq));
    cell(r.type);
    cell(r.inU ? fmt(r.inU) : "", "num");
    cell(r.outU ? fmt(r.outU) : "", "num");
    cell((r.net > 0 ? "+" : r.net < 0 ? "−" : "") + fmt(Math.abs(r.net)), `num ${r.net > 0 ? "pos" : r.net < 0 ? "neg" : ""}`);
    // Addresses and hashes are shortened on screen; the printed report
    // (Print or save PDF) shows them in full, as the CSV does.
    const bits = [];
    if (r.status !== "settled") bits.push([r.status]);
    if (r.origin) bits.push(["deposit by ", r.origin]);
    if (r.to) bits.push(["to ", r.to]);
    if (r.when) bits.push([r.when]);
    if (r.tx) bits.push(["tx ", r.tx]);
    const det = cell("", "det");
    bits.forEach(([text, full], i) => {
      if (i) det.append(" · ");
      det.append(text);
      if (!full) return;
      const ab = document.createElement("span");
      ab.className = "ab";
      ab.textContent = short(full);
      const all = document.createElement("span");
      all.className = "full mono";
      all.textContent = full;
      det.append(ab, all);
    });
    body.append(tr);
  }
}
const csvCell = (v) => { const s = String(v); return /[",\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s; };
const fixed = (u) => (u < 0 ? "-" : "") + `${Math.floor(Math.abs(u) / 1e6)}.${String(Math.abs(u) % 1e6).padStart(6, "0")}`;
$("a-csv").onclick = () => {
  if (!auditRep) return;
  const lines = [["seq", "type", "received_gnot", "spent_gnot", "net_gnot", "status", "origin_depositor", "time_utc", "tx_hash", "recipient"]];
  for (const r of auditRows()) lines.push([r.seq, r.type, fixed(r.inU), fixed(r.outU), fixed(r.net), r.status, r.origin, r.when, r.tx, r.to]);
  const blob = new Blob([lines.map((l) => l.map(csvCell).join(",")).join("\n") + "\n"], { type: "text/csv" });
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = `speakeasy-audit-${auditRep.rep.address.slice(0, 20)}-${auditRep.at.toISOString().slice(0, 10)}.csv`;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
};
$("a-print").onclick = () => {
  document.body.classList.add("print-audit");
  const done = () => { document.body.classList.remove("print-audit"); window.removeEventListener("afterprint", done); };
  window.addEventListener("afterprint", done);
  window.print();
  setTimeout(done, 1000);
};

function openDrawer() { $("drawer").hidden = false; $("scrim").hidden = false; renderDrawer(); }
function closeDrawer() { $("drawer").hidden = true; $("scrim").hidden = true; }
$("account").onclick = openDrawer;
$("priv-chip").onclick = async () => {
  if (session && !V.key) {
    try {
      if (session.kind === "adena" && session.needsConnect) await ensureAccount();
      else if (onWrongChain()) await switchNetwork();
      else openUnlock();
    } catch (e) { toast("Could not unlock", e.message, true); }
  } else openDrawer();
};
$("drawer-close").onclick = closeDrawer;
$("scrim").onclick = closeDrawer;
$("d-lock").onclick = disconnect;
$("d-rescan").onclick = () => V.key && vaultRefresh();
$("d-receive").onclick = () => { closeDrawer(); showReceive(); };
$("d-copy").onclick = () => copy(V.address, "Private address");
$("d-viewkey").onclick = async () => {
  closeDrawer();
  const r = await prover("vaultViewingKey");
  showText("Viewing key", "This key shows your whole history in this vault (balance, every incoming note, every spend) but cannot spend. Give it only to someone who should see everything, such as an auditor or accountant.", r.key);
};
$("d-audit").onclick = () => openAudit(true);
// The key is shown blurred, after the device password when one is saved
// here, as MetaMask guards "Reveal Secret Recovery Phrase".
$("d-backup").onclick = () => {
  closeDrawer();
  const gated = !!store.get("account", null) && !!crypto.subtle && !session.owner;
  $("r-desc").textContent = (session.owner
    ? "Your private balance comes from your Adena signature, so Adena can always make this key again. The key lets you use the balance without Adena, for example in Tor Browser."
    : "This key is your private account: it restores your balance on any device, and without it a lost device means a lost balance.")
    + " Anyone holding it can spend your private balance. Never share it." + (gated ? " Enter your device password to reveal it." : "");
  $("r-gate").hidden = !gated;
  $("r-pass").value = $("r-key").value = "";
  $("r-msg").textContent = "";
  secret("r", true);
  openModal("m-reveal");
  if (gated) $("r-pass").focus();
};
$("r-reveal").onclick = async () => {
  if (!$("r-gate").hidden) {
    try { if ((await loadAccount($("r-pass").value)) !== V.key) throw new Error("This password opens a different account."); }
    catch (e) { $("r-msg").className = "hint warn"; $("r-msg").textContent = e.message; return; }
    $("r-gate").hidden = true;
    $("r-pass").value = "";
  }
  $("r-msg").textContent = "";
  $("r-key").value = V.key;
  secret("r", false);
};
$("r-pass").onkeydown = (e) => { if (e.key === "Enter") $("r-reveal").click(); };
$("r-copy").onclick = () => copy(V.key, "Secret Recovery Key");
$("m-reveal").addEventListener("close", () => { $("r-key").value = ""; });

function renderDrawer() {
  if (!session || $("drawer").hidden) return;
  $("d-address").textContent = V.key ? `${V.address.slice(0, 14)}…${V.address.slice(-6)}` : session.kind === "adena" ? short(session.address) : "Locked";
  $("d-kind").textContent = !V.key ? "Private balance locked"
    : session.kind === "key" ? "Opened with a Secret Recovery Key"
    : !session.owner ? `Private account open · ${short(session.address)} signs`
    : session.owner && session.owner !== session.address ? `Unlocked with ${short(session.owner)} · ${short(session.address)} signs`
    : `Unlocked with Adena ${short(session.address)}`;
  $("d-private").textContent = V.key ? gnot(V.balance) : "Locked";
  $("d-public").textContent = session.kind === "adena" ? (pubBalance !== null ? gnot(pubBalance) : "·") : "No wallet";
  $("d-arriving").hidden = !V.incoming;
  $("d-arriving").textContent = V.incoming ? `+${gnot(V.incoming)} arriving` : "";
  for (const id of ["d-receive", "d-copy", "d-rescan", "d-viewkey", "d-audit", "d-backup"]) $(id).hidden = !V.key;
  const list = $("activity");
  const mine = new Set();
  const items = [];
  for (const h of hist.list) { for (const c of h.outputs || []) mine.add(String(c).toLowerCase()); items.push(h); }
  // Notes that arrived from someone else.
  for (const n of V.notes) if (!n.spent && !mine.has(String(n.commitment).toLowerCase()) && n.amount > 0) items.push({ kind: "receive", amount: n.amount, at: 0, arriving: !n.inTree });
  if (!items.length) { list.innerHTML = `<li class="muted">No activity yet.</li>`; return; }
  list.innerHTML = "";
  const label = { deposit: "Deposited", send: "Sent privately", withdraw: "Withdrew", receive: "Private note", merge: "Combined notes" };
  const icon = { deposit: "↓", receive: "↓", withdraw: "↑", send: "⇄", merge: "⇄" };
  for (const item of items) {
    const li = document.createElement("li");
    li.innerHTML = `<button><span class="act-icon"></span><span class="act-main"><b></b><small></small></span></button>`;
    li.querySelector(".act-icon").textContent = icon[item.kind] || "·";
    const amt = item.kind === "merge" ? "" : ` ${gnot(item.kind === "withdraw" ? item.received || item.amount : item.amount)}`;
    li.querySelector("b").textContent = (label[item.kind] || item.kind) + amt;
    const when = item.at ? new Date(item.at).toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) : item.arriving ? "Arriving" : "In your balance";
    li.querySelector("small").textContent = (item.to ? `to ${short(item.to)} · ` : "") + when;
    const btn = li.querySelector("button");
    if (item.kind === "receive") btn.disabled = true;
    else btn.onclick = () => showChainView(item);
    list.appendChild(li);
  }
}

function showChainView(item) {
  const row = (k, v) => `<dt>${k}</dt><dd>${v}</dd>`;
  const tx = item.tx ? txLink(item.tx, short(item.tx)) : "·";
  let body;
  if (item.kind === "deposit") {
    body = `<div class="chain-saw"><dl>${row("Signed by", esc(item.from))}${row("Sent", `${esc(gnot(item.amount))} to the vault`)}${row("Data", "a proof, two random looking commitments, an encrypted note")}${row("Tx", tx)}</dl></div>
      <div class="note-box">Anyone can see this account put ${esc(gnot(item.amount))} into the vault. What happens to it inside the vault stays private.</div>`;
  } else if (item.kind === "withdraw") {
    body = `<div class="chain-saw"><dl>${row("Signed by", esc(item.sender || "") + (item.via === "relayer" ? " (relayer)" : " (your wallet)"))}${row("Paid", `${esc(gnot(item.received || item.amount))} to ${esc(item.to)}`)}${row("Data", "two nullifiers, two new commitments, a proof")}${row("Tx", tx)}</dl></div>
      <div class="note-box">Nothing here points at a deposit. The proof only says the notes spent were among the ${item.setSize || "many"} in the vault.</div>`;
  } else {
    body = `<div class="chain-saw"><dl>${row("Signed by", esc(item.sender || "") + " (relayer)")}${row("Amount", "hidden")}${row("Recipient", "hidden")}${row("Data", "two nullifiers, two new commitments, encrypted notes, a proof")}${row("Tx", tx)}</dl></div>
      <div class="note-box">${item.kind === "send" ? "Only the relayer fee is public. The chain cannot see who paid whom, or how much." : "Combining notes looks like any other private transaction."}</div>`;
  }
  closeDrawer();
  flow.open("What the chain saw", body, "Close", () => $("m-flow").close());
}

boot();
