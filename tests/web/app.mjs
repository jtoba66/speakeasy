// Browser end-to-end test of the app. Expects scripts/serve-local.sh with
// DEV=1 running (gnodev with the pool and vault, a relayer on :8545, the
// app with the test signer on :8090). Every proof is made in the browser.
//
// Covers: wrong network (add and switch) and the Adena signature unlock,
// creating an account (device password, Secret Recovery Key, confirm), unlocking
// it after a reload, deposit, a typo caught by the checksum, private send, relayed
// withdrawal, wallet withdrawal, receive, viewing key, audit report (own
// and auditor), revealing the key, disconnect and restore, combining notes, and a
// phone-sized layout. Env: BOB_ADDR (a speakeasy1 address), RECIPIENT,
// RECIPIENT2 (fresh g1 addresses), SHOTS (screenshot folder).
import fs from "fs";
import { chromium } from "playwright-core";

const APP = process.env.APP_URL || "http://127.0.0.1:8090/";
const RPC = process.env.RPC || "http://127.0.0.1:26657";
const { BOB_ADDR, RECIPIENT, RECIPIENT2 } = process.env;
// The vault's protocol fee in basis points (PROTOCOL_BPS, default 0): a
// withdrawal recipient gets the amount minus the fee, rounded up as the realm does.
const BPS = Number(process.env.PROTOCOL_BPS || 0);
const net = (u) => u - (Math.floor(u / 10000) * BPS + Math.ceil(((u % 10000) * BPS) / 10000));
if (!BOB_ADDR || !RECIPIENT || !RECIPIENT2) throw new Error("set BOB_ADDR, RECIPIENT and RECIPIENT2");
const SHOTS = process.env.SHOTS || ".";
fs.mkdirSync(SHOTS, { recursive: true });
const mac = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const exe = process.env.CHROMIUM || (fs.existsSync(mac) ? mac : undefined);

const browser = await chromium.launch({ executablePath: exe });
const errors = [];
async function newPage(viewport) {
  const ctx = await browser.newContext({ viewport: viewport || { width: 1280, height: 900 }, permissions: ["clipboard-read", "clipboard-write"], acceptDownloads: true });
  // The welcome dialog is tested once, in a11y.mjs.
  await ctx.addInitScript(() => localStorage.setItem("speakeasy:welcome", "3"));
  const page = await ctx.newPage();
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => { if (m.type() === "error" && !(process.env.FLAKY_RELAYER && /503/.test(m.text()))) errors.push(`console: ${m.text()}`); });
  // The test's flaky relayer refuses every submission with 503 on purpose.
  const flaky = (u) => !!process.env.FLAKY_RELAYER && String(u || "").includes(process.env.FLAKY_RELAYER);
  page.on("response", (r) => { if (r.status() >= 400 && !(r.status() === 503 && flaky(r.url()))) errors.push(`HTTP ${r.status()} ${r.url()}`); });
  return page;
}
const step = (s) => console.log(`- ${s}`);
const balance = async (addr) => {
  const r = await (await fetch(RPC, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "abci_query", params: { path: `bank/balances/${addr}`, data: "" } }) })).json();
  const d = r.result.response.ResponseBase.Data;
  const m = /(\d+)ugnot/.exec(d ? atob(d) : "");
  return m ? Number(m[1]) : 0;
};
const text = (page, sel) => page.$eval(sel, (e) => e.textContent.trim());
const waitText = (page, sel, re, timeout = 120000) =>
  page.waitForFunction(([s, src]) => { const e = document.querySelector(s); return e && new RegExp(src).test(e.textContent); }, [sel, re.source], { timeout });
const shot = async (page, name) => { await page.waitForTimeout(300); await page.screenshot({ path: `${SHOTS}/${name}.png` }); };
const tab = (page, name) => page.click(`.tab[data-tab=${name}]`);
async function closeFlow(page) { await page.click("#flow-btn"); await page.waitForFunction(() => !document.getElementById("m-flow").open); }
// runFlow presses the main button, confirms the review, and waits for the result.
async function runFlow(page, btn, done, name) {
  await page.click(btn);
  await page.waitForSelector("#m-flow[open]");
  if (name) await shot(page, `${name}-review`);
  await page.click("#flow-btn");
  await page.waitForFunction(() => document.querySelector("#flow-result .success, #flow-result .err-box"), null, { timeout: 180000 });
  const err = await page.$("#flow-result .err-box");
  if (err) throw new Error(`${btn}: ${await err.textContent()}`);
  if (name) await shot(page, `${name}-done`);
  await waitText(page, "#flow-title", done);
}
const priv = (page) => text(page, "#priv-chip-text");
const waitPriv = (page, re) => waitText(page, "#priv-chip-text", re, 120000);

// On the wrong network the app adds and switches Adena, and never signs there.
{
  step("wrong network");
  const page = await newPage();
  await page.addInitScript(() => {
    // Wraps the test signer: Adena starts on another network that it does not know yet.
    let chain = "other-1", added = false, signedOn = [];
    window.__net = { calls: [], signedOn };
    const wrap = () => {
      const a = window.adena;
      if (!a || a.__wrapped) return;
      const get = a.GetAccount;
      a.GetAccount = async () => { const r = await get(); r.data.chainId = chain; return r; };
      a.SwitchNetwork = async (id) => { window.__net.calls.push(`switch ${id}`); if (!added) return { status: "failure", type: "UNADDED_NETWORK" }; chain = id; return { status: "success" }; };
      a.AddNetwork = async (n) => { window.__net.calls.push(`add ${n.chainId}`); added = true; return { status: "success" }; };
      const sign = a.SignArbitrary;
      a.SignArbitrary = async (x) => { signedOn.push(chain); return sign(x); };
      a.__wrapped = true;
    };
    setInterval(wrap, 20);
  });
  await page.goto(APP);
  await page.click("#connect");
  await page.click("#w-adena");
  await waitText(page, "#dep-btn", /Switch Adena to/);
  await shot(page, "01-wrong-network");
  await page.click("#dep-btn");
  await waitText(page, "#dep-btn", /Unlock private balance/);
  const net = await page.evaluate(() => window.__net);
  if (net.calls.join(",") !== "switch dev,add dev,switch dev" || net.signedOn.length) throw new Error(`network switch: ${JSON.stringify(net)}`);
  step("unlock with an Adena signature, the option behind the warning");
  await page.click("#dep-btn");
  await page.waitForSelector("#u-create:visible");
  await page.click("#u-adena-box summary");
  await waitText(page, "#u-adena-warn", /Less safe/);
  await page.click("#u-adena");
  await page.waitForFunction(() => V.key && session.owner, null, { timeout: 120000 });
  const signed = await page.evaluate(() => window.__net.signedOn);
  if (signed.join(",") !== "dev") throw new Error(`signed on ${signed}`);
  await page.context().close();
}

const page = await newPage();
await page.goto(APP);
await waitText(page, "#prover-text", /Prover ready/);
await shot(page, "02-start");
step("connect, create a private account, keep it on the device");
await page.click("#connect");
await waitText(page, "#w-adena-sub", /browser wallet/);
await shot(page, "03-connect");
await page.click("#w-adena");
await waitText(page, "#dep-btn", /Unlock private balance/);
await page.click("#dep-btn");
await page.click("#u-create");
await page.waitForFunction(() => document.getElementById("u-key").value.startsWith("speakeasy-key-v1-"), null, { timeout: 30000 });
const created = await page.$eval("#u-key", (e) => e.value);
if (!created.startsWith("speakeasy-key-v1-")) throw new Error(`new key ${created}`);
step("device password first, then the Secret Recovery Key, then confirm it");
const PASS = "correct horse battery";
await page.fill("#u-newpass", "short");
await page.fill("#u-newpass2", "short");
await page.click("#u-pass-next");
await waitText(page, "#u-msg", /at least 10/);
await page.fill("#u-newpass", PASS);
await page.fill("#u-newpass2", PASS);
await page.click("#u-pass-next");
await page.waitForSelector("#u-reveal:visible");
if (await page.isEnabled("#u-next")) throw new Error("continue was allowed before the key was revealed");
if (await page.isVisible("#u-open")) throw new Error("the account could open before the key was saved");
await page.click("#u-reveal");
await shot(page, "03-recovery-key");
await page.click("#u-next");
await page.fill("#u-check", "zzzzzz");
await page.click("#u-open");
await waitText(page, "#u-msg", /not the last 6 characters/);
await page.fill("#u-check", created.slice(-6));
await page.click("#u-open");
await page.waitForFunction(() => V.key && !V.scanning && V.leaves === (stats ? stats.notes : -1), null, { timeout: 120000 });
if ((await page.evaluate(() => V.key)) !== created) throw new Error("opened a different key than the one shown");
const stored = await page.evaluate(() => JSON.stringify({ ...sessionStorage }) + JSON.stringify({ ...localStorage }));
if (stored.includes(created.slice(17, 40))) throw new Error("the account key was stored unencrypted");

step("after a reload: wrong password refused, right one unlocks");
await page.reload();
await waitText(page, "#prover-text", /Prover ready/);
await waitText(page, "#dep-btn", /Unlock private balance/);
await page.click("#dep-btn");
await page.fill("#u-pass", "not the password");
await page.click("#u-pass-go");
await waitText(page, "#u-msg", /Wrong password/);
await page.fill("#u-pass", PASS);
await page.click("#u-pass-go");
await page.waitForFunction(() => V.key && !V.scanning && V.leaves === (stats ? stats.notes : -1), null, { timeout: 120000 });
if ((await page.evaluate(() => V.key)) !== created) throw new Error("the saved account did not unlock");
const start = await page.evaluate(() => V.balance);
const user = (await (await fetch(new URL("dev/account", APP))).json()).data.address;

step("deposit 2 GNOT");
await page.fill("#dep-amount", "2");
const before = await balance(user);
await runFlow(page, "#dep-btn", /Deposit sent/, "04-deposit");
await closeFlow(page);
await page.waitForFunction((b) => V.balance === b + 2_000_000 && !V.incoming, start, { timeout: 120000 });
const cost = before - (await balance(user)) - 2_000_000;
const est = await page.evaluate(() => depositCost());
console.log(`  deposit fees ${cost} ugnot, estimate ${est}`);
if (cost > est * 1.2) throw new Error(`deposit fee estimate ${est} far below the real ${cost}`);
await shot(page, "05-balance");

step("typo caught by the checksum");
await tab(page, "send");
await page.fill("#snd-amount", "0.7");
const typo = BOB_ADDR.slice(0, 20) + (BOB_ADDR[20] === "0" ? "1" : "0") + BOB_ADDR.slice(21);
await page.fill("#snd-to", typo);
await waitText(page, "#snd-hint", /typo/);
await shot(page, "06-typo");

step("private send 0.7 GNOT");
await page.fill("#snd-to", BOB_ADDR);
await waitText(page, "#snd-btn", /^Send 0.7 GNOT privately$/);
await page.click("#snd-btn");
await page.waitForSelector("#m-flow[open]");
await page.click("#flow-btn");
await page.waitForSelector("#m-tor[open]");
await shot(page, "07-ip-notice");
await page.check("#tor-ack");
await page.click("#tor-go");
await page.waitForFunction(() => document.querySelector("#flow-result .success, #flow-result .err-box"), null, { timeout: 180000 });
if (await page.$("#flow-result .err-box")) throw new Error(await text(page, "#flow-result"));
await closeFlow(page);
if (process.env.FLAKY_RELAYER && !(await page.evaluate(() => [...relayerStatus.values()].includes("failed")))) throw new Error("expected a failover from the flaky relayer");

step("relayed withdrawal 0.5 GNOT");
await tab(page, "withdraw");
await waitText(page, "#wd-route", /Relayer/);
await page.fill("#wd-amount", "0.5");
await page.fill("#wd-to", RECIPIENT);
if (BPS && (await page.isHidden("#wd-pfee-row"))) throw new Error("the protocol fee row should show");
await runFlow(page, "#wd-btn", /Withdrawal complete/, "08-withdraw");
await closeFlow(page);
if ((await balance(RECIPIENT)) !== net(500_000)) throw new Error(`relayed withdrawal recipient holds ${await balance(RECIPIENT)}`);

step("wallet withdrawal 0.3 GNOT");
await page.fill("#wd-amount", "0.3");
await page.fill("#wd-to", RECIPIENT2);
await page.check("input[name=route][value=wallet]", { force: true });
await waitText(page, "#wd-route", /pays gas/);
// The button names what the recipient gets, after any protocol fee.
const wdLabel = await page.evaluate((u) => `Withdraw ${gnot(u)}`, net(300_000));
await waitText(page, "#wd-btn", new RegExp(`^${wdLabel.replace(/\./g, "\\.")}$`));
await runFlow(page, "#wd-btn", /Withdrawal complete/);
await closeFlow(page);
if ((await balance(RECIPIENT2)) !== net(300_000)) throw new Error(`wallet withdrawal recipient holds ${await balance(RECIPIENT2)}`);

step("receive, viewing key, audit report");
await page.click("#account");
await page.waitForSelector("#drawer:not([hidden])");
await shot(page, "09-drawer");
await page.click("#d-receive");
await page.waitForSelector("#m-text[open]");
const myAddr = await page.$eval("#text-value", (e) => e.value);
if (!/^speakeasy1[0-9a-f]+$/.test(myAddr)) throw new Error(`receive shows ${myAddr}`);
await shot(page, "10-receive");
await page.click("#m-text [data-close]");
await page.click("#account");
await page.click("#d-viewkey");
await page.waitForSelector("#m-text[open]");
const viewKey = await page.$eval("#text-value", (e) => e.value);
if (!viewKey.startsWith("speakeasy-view-v1-")) throw new Error(`viewing key ${viewKey}`);
await page.click("#m-text [data-close]");
await page.click("#account");
await page.click("#d-audit");
await page.waitForSelector("#audit-out:not([hidden])", { timeout: 120000 });
const rows = await page.$$eval("#a-rows tr", (t) => t.map((r) => r.textContent));
console.log(`  audit: ${rows.length} rows`);
if (rows.length < 4) throw new Error(`audit has ${rows.length} rows: ${rows.join(" | ")}`);
await shot(page, "11-audit");
const [dl] = await Promise.all([page.waitForEvent("download"), page.click("#a-csv")]);
const csv = fs.readFileSync(await dl.path(), "utf8");
if (!csv.startsWith("seq,type,received_gnot")) throw new Error("csv header");
// The printed report (Print or save PDF) shows addresses and hashes in full.
await page.evaluate(() => document.body.classList.add("print-audit"));
await page.emulateMedia({ media: "print" });
const printed = await page.$eval("#a-rows", (e) => e.innerText);
await page.emulateMedia({ media: "screen" });
await page.evaluate(() => document.body.classList.remove("print-audit"));
if (printed.includes("…")) throw new Error(`printed audit report shortens values: ${printed}`);
if (!/deposit by g1[0-9a-z]{38}/.test(printed)) throw new Error(`printed audit report has no full depositor address: ${printed}`);
await page.click("#m-audit [data-close]");

step("reveal the Secret Recovery Key behind the device password, disconnect, restore");
await page.click("#account");
await page.click("#d-backup");
if (await page.$eval("#r-key", (e) => e.value)) throw new Error("the key was in the page before the password");
await page.fill("#r-pass", "not the password");
await page.click("#r-reveal");
await waitText(page, "#r-msg", /Wrong password/);
await page.fill("#r-pass", PASS);
await page.click("#r-reveal");
await page.waitForSelector("#r-copy:visible");
const backup = await page.$eval("#r-key", (e) => e.value);
if (backup !== created) throw new Error(`revealed ${backup}, created ${created}`);
await page.click("#m-reveal [data-close]");
await page.waitForFunction(() => !V.incoming && !V.scanning, null, { timeout: 120000 });
const had = await page.evaluate(() => V.balance);
await page.click("#account");
await page.click("#d-lock");
await page.waitForSelector("#connect:not([hidden])");
await page.click("#connect");
await page.click("#w-restore");
await page.fill("#u-key", backup.slice(0, -1) + (backup.endsWith("0") ? "1" : "0"));
await page.click("#u-open");
await waitText(page, "#u-msg", /typo|checksum/);
await page.fill("#u-key", backup);
await page.click("#u-open");
await page.waitForFunction((b) => V.key && !V.scanning && V.balance === b, had, { timeout: 120000 });
await waitText(page, "#account-label", /Recovery key/);

step("auditor view from a viewing key, without an account");
{
  const p2 = await newPage();
  await p2.goto(APP);
  await waitText(p2, "#prover-text", /Prover ready/);
  await p2.click("#connect");
  await p2.click("#w-audit");
  await p2.fill("#audit-key", viewKey);
  await p2.click("#audit-go");
  await p2.waitForSelector("#audit-out:not([hidden])", { timeout: 120000 });
  const n = await p2.$$eval("#a-rows tr", (t) => t.length);
  if (n !== rows.length) throw new Error(`auditor sees ${n} rows, owner ${rows.length}`);
  await p2.context().close();
}

step("combine notes when a payment needs more than two");
// Reconnect Adena (keeps the restored account) and make three small notes.
await page.click("#account");
await page.click("#d-lock");
await page.click("#connect");
await page.click("#w-adena");
await tab(page, "deposit");
await waitText(page, "#dep-btn", /Unlock private balance/);
await page.click("#dep-btn");
await page.fill("#u-pass", PASS);
await page.click("#u-pass-go");
await waitPriv(page, /GNOT/);
for (let i = 0; i < 3; i++) {
  await page.fill("#dep-amount", "0.2");
  const b0 = await balance(user);
  await runFlow(page, "#dep-btn", /Deposit sent/);
  await closeFlow(page);
  console.log(`  deposit fees ${b0 - (await balance(user)) - 200_000} ugnot`);
}
await page.waitForFunction(() => !V.incoming, null, { timeout: 120000 });
const notes = await page.evaluate(() => V.notes.filter((n) => n.inTree && !n.spent).map((n) => n.amount).sort((a, b) => b - a));
console.log(`  notes: ${notes.join(", ")}`);
const need = notes[0] + notes[1] + 1; // more than the two largest notes hold
if (need > notes.reduce((a, b) => a + b, 0)) throw new Error("not enough notes to need a merge");
await tab(page, "withdraw");
await page.check("input[name=route][value=relayer]", { force: true });
await page.fill("#wd-amount", (need / 1e6).toFixed(6).replace(/\.?0+$/, ""));
await page.fill("#wd-to", RECIPIENT);
await page.click("#wd-btn");
// Caught at review, before any proof is made.
await page.waitForSelector("#m-flow[open] #flow-result .note-box .pill-btn");
await waitText(page, "#flow-result", /more than two of your notes/);
await shot(page, "12-merge-offer");
// Combining merges the two largest notes; repeat until two notes cover it.
let merges = 0;
for (;;) {
  await page.click("#flow-result .note-box .pill-btn");
  await page.waitForFunction(() => document.querySelector("#flow-result .success, #flow-result .err-box"), null, { timeout: 180000 });
  if (await page.$("#flow-result .err-box")) throw new Error(await text(page, "#flow-result"));
  merges++;
  await closeFlow(page);
  await page.waitForFunction(() => !V.incoming && !V.scanning && !V.busy, null, { timeout: 120000 });
  await page.click("#wd-btn");
  await page.waitForSelector("#m-flow[open]");
  if (!(await page.$("#flow-result .note-box .pill-btn"))) break;
  if (merges > 6) throw new Error("still needs combining after 6 merges");
}
console.log(`  combined notes ${merges} time(s)`);
const paidBefore = await balance(RECIPIENT);
await page.click("#flow-btn");
await page.waitForFunction(() => document.querySelector("#flow-result .success, #flow-result .err-box"), null, { timeout: 180000 });
if (await page.$("#flow-result .err-box")) throw new Error(await text(page, "#flow-result"));
await closeFlow(page);
if ((await balance(RECIPIENT)) - paidBefore !== net(need)) throw new Error("withdrawal after combining did not pay the full amount");

step("phone layout");
{
  const p3 = await newPage({ width: 375, height: 812 });
  await p3.goto(APP);
  await waitText(p3, "#prover-text", /Prover ready/);
  const over = await p3.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  if (over > 0) throw new Error(`page is ${over}px wider than a phone`);
  await shot(p3, "13-phone");
  await p3.context().close();
}

await browser.close();
const real = errors.filter((e) => !/favicon/.test(e));
if (real.length) { console.log(real.join("\n")); throw new Error(`${real.length} page errors`); }
console.log("APP E2E PASS");
