// Tor test: Tor Browser itself (driven over WebDriver BiDi) reaches the
// app, the node and the relayer only as onion services through Tor. It
// restores a backup key (no wallet), sends privately, withdraws through the
// relayer, and fails if any request goes anywhere but a .onion address.
// Env: TOR_BROWSER (its firefox binary), APP_URL (the app's onion URL),
// SOCKS (host:port of a running tor), BACKUP (a funded backup key),
// BOB_ADDR (speakeasy1 address), RECIPIENT (fresh g1), SHOTS.
import fs from "node:fs";
import { firefox } from "playwright-core";

const { TOR_BROWSER, APP_URL, SOCKS, BACKUP, BOB_ADDR, RECIPIENT } = process.env;
if (!TOR_BROWSER || !APP_URL || !SOCKS || !BACKUP || !BOB_ADDR || !RECIPIENT) throw new Error("set TOR_BROWSER, APP_URL, SOCKS, BACKUP, BOB_ADDR and RECIPIENT");
const SHOTS = process.env.SHOTS || ".";
fs.mkdirSync(SHOTS, { recursive: true });
const [socksHost, socksPort] = SOCKS.split(":");

// Tor Browser with its own tor turned off (TOR_PROVIDER=none), pointed at
// the test's tor instead; hostnames are resolved by tor, never locally.
// Everything else is Tor Browser's own configuration (Standard level).
const browser = await firefox.launch({
  executablePath: TOR_BROWSER, channel: "moz-firefox", headless: true, timeout: 60000,
  env: { ...process.env, TOR_PROVIDER: "none", TOR_SKIP_LAUNCH: "1" },
  firefoxUserPrefs: {
    "network.proxy.type": 1, "network.proxy.socks": socksHost, "network.proxy.socks_port": Number(socksPort),
    "network.proxy.socks_version": 5, "network.proxy.socks_remote_dns": true,
  },
});
const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
await ctx.addInitScript(() => localStorage.setItem("speakeasy:welcome", "3"));
const page = await ctx.newPage();
const errors = [];
const hosts = new Set();
// Playwright injects a style while it takes a screenshot, which the app's
// CSP rightly blocks; ignore exactly that, and only during a screenshot.
let inShot = false;
page.on("pageerror", (e) => {
  if (inShot && /blocked an inline style/.test(String(e))) return;
  errors.push(`pageerror [${current}]: ${String(e).slice(0, 200)}`);
});
let current = "";
page.on("console", (m) => { if (m.type() === "error") errors.push(`console [${current}]: ${m.text()}`); });
// Requests from the page and its prover worker.
ctx.on("request", (r) => { try { hosts.add(new URL(r.url()).hostname); } catch {} });
const step = (s) => { current = s; console.log(`- ${s}`); };
const text = (sel) => page.$eval(sel, (e) => e.textContent.trim());
const waitText = (sel, re, timeout = 300000) =>
  page.waitForFunction(([s, src]) => { const e = document.querySelector(s); return e && new RegExp(src).test(e.textContent); }, [sel, re.source], { timeout });
const shot = async (name) => {
  await page.waitForTimeout(300);
  inShot = true;
  await page.screenshot({ path: `${SHOTS}/${name}.png` });
  await page.waitForTimeout(200);
  inShot = false;
};
const tab = (name) => page.click(`.tab[data-tab=${name}]`);
async function runFlow(btn, done) {
  await page.click(btn);
  await page.waitForSelector("#m-flow[open]");
  await page.click("#flow-btn");
  await page.waitForFunction(() => document.querySelector("#flow-result .success, #flow-result .err-box"), null, { timeout: 600000 });
  const err = await page.$("#flow-result .err-box");
  if (err) throw new Error(`${btn}: ${await err.textContent()}`);
  await waitText("#flow-title", done);
  await page.click("#flow-btn");
  await page.waitForFunction(() => !document.getElementById("m-flow").open);
}

step("open the app at its onion address (a new onion service can take a minute to appear)");
for (let i = 0; ; i++) {
  try { await page.goto(APP_URL, { timeout: 60000 }); break; } catch (e) {
    if (i >= 10) throw e;
    await page.waitForTimeout(10000);
  }
}
await waitText("#net", /· Tor/);
await waitText("#prover-text", /Prover ready/);
await shot("tor-01-open");

step("restore the backup key (no wallet)");
await page.click("#connect");
await page.click("#w-restore");
await page.fill("#restore-text", BACKUP);
await page.click("#restore-go");
await page.waitForFunction(() => V.key && !V.scanning && V.balance > 0, null, { timeout: 300000 });
const start = await page.evaluate(() => V.balance);
console.log(`  restored balance ${start} ugnot`);
await page.waitForFunction(() => V.relayer, null, { timeout: 300000 });
await shot("tor-02-restored");

step("private send 0.4 GNOT through the onion relayer (no IP notice on the onion address)");
await tab("send");
await page.fill("#snd-amount", "0.4");
await page.fill("#snd-to", BOB_ADDR);
await waitText("#snd-btn", /^Send 0.4 GNOT privately$/);
await runFlow("#snd-btn", /sent|Sent|complete/i);
await page.waitForFunction(() => !V.incoming && !V.scanning && !V.busy, null, { timeout: 300000 });

step("relayed withdrawal 0.5 GNOT to a fresh address");
await tab("withdraw");
await waitText("#wd-route", /Relayer/);
await page.fill("#wd-amount", "0.5");
await page.fill("#wd-to", RECIPIENT);
await runFlow("#wd-btn", /Withdrawal complete/);
await shot("tor-03-withdrawn");

await browser.close();
const leaks = [...hosts].filter((h) => !h.endsWith(".onion"));
console.log(`  hosts contacted: ${[...hosts].join(", ")}`);
if (leaks.length) throw new Error(`requests left the onion network: ${leaks.join(", ")}`);
if (errors.length) { console.log(errors.join("\n")); throw new Error(`${errors.length} page errors`); }
console.log("TOR E2E PASS (browser)");
