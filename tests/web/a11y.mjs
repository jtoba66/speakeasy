// Accessibility check: runs axe-core (WCAG 2.1 A and AA, plus best
// practice) on every main screen of the app and on the ceremony page.
// Expects scripts/serve-local.sh with DEV=1 at A11Y_APP_URL.
import fs from "fs";
import { createRequire } from "module";
import { chromium } from "playwright-core";

const APP = process.env.A11Y_APP_URL || "http://127.0.0.1:8090/";
const mac = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const exe = process.env.CHROMIUM || (fs.existsSync(mac) ? mac : undefined);
const axeSrc = fs.readFileSync(createRequire(import.meta.url).resolve("axe-core/axe.min.js"), "utf8");

const browser = await chromium.launch({ executablePath: exe });
// axe is injected as a script, which the page's CSP would refuse.
const ctx = await browser.newContext({ bypassCSP: true });
const page = await ctx.newPage();
const failures = [];

async function check(name) {
  await page.waitForTimeout(300);
  await page.evaluate(axeSrc);
  const r = await page.evaluate(async () => {
    // eslint-disable-next-line no-undef
    const res = await axe.run(document, { runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"] }, resultTypes: ["violations"] });
    return res.violations.map((v) => ({ id: v.id, impact: v.impact, help: v.help, nodes: v.nodes.slice(0, 4).map((n) => n.target.join(" ") + (n.failureSummary ? ` :: ${n.failureSummary.split("\n").slice(1, 2).join(" ").trim()}` : "")) }));
  });
  if (r.length) failures.push({ name, r });
  console.log(`- ${name}: ${r.length ? r.map((v) => `${v.id} (${v.impact})`).join(", ") : "no violations"}`);
}
const waitText = (sel, re) => page.waitForFunction(([s, src]) => { const e = document.querySelector(s); return e && new RegExp(src).test(e.textContent); }, [sel, re.source], { timeout: 120000 });

await page.goto(APP);
await page.waitForSelector("#m-welcome[open]");
if (!(await page.isDisabled("#wel-go"))) throw new Error("Enter the app works before agreeing");
await check("welcome");
await page.check("#wel-ack");
await page.click("#wel-go");
await page.waitForFunction(() => !document.getElementById("m-welcome").open);
await page.reload();
if (await page.$("#m-welcome[open]")) throw new Error("welcome shown again after agreeing");
await waitText("#prover-text", /Prover ready/);
await page.click(".how summary");
await check("start");
await page.click("#connect");
await check("connect dialog");
await page.click("#w-adena");
await waitText("#dep-btn", /Unlock private balance/);
await page.click("#dep-btn");
await page.click("#u-create");
await page.waitForFunction(() => document.getElementById("u-key").value.startsWith("speakeasy-key-v1-"), null, { timeout: 30000 });
await page.click("#u-adena-box summary");
await check("new account: device password");
await page.click("#u-pass-skip");
await check("new account: Secret Recovery Key hidden");
await page.click("#u-reveal");
await page.click("#u-next");
await page.fill("#u-check", await page.$eval("#u-key", (e) => e.value.slice(-6)));
await check("new account: confirm");
await page.click("#u-open");
await page.waitForFunction(() => V.key && !V.scanning, null, { timeout: 120000 });
await check("deposit");
await page.fill("#dep-amount", "1");
await page.click("#dep-btn");
await page.waitForSelector("#m-flow[open]");
await check("deposit review");
await page.click("#m-flow [data-close]");
await page.click(".tab[data-tab=send]");
await check("send");
await page.click(".tab[data-tab=withdraw]");
await check("withdraw");
await page.click("#account");
await check("account drawer");
await page.click("#d-receive");
await check("receive dialog");
await page.click("#m-text [data-close]");
await page.click("#account");
await page.click("#d-audit");
await page.waitForSelector("#audit-out:not([hidden])", { timeout: 120000 });
await check("audit report");
await page.goto(new URL("ceremony.html", APP).href);
await check("ceremony");

await browser.close();
if (failures.length) {
  for (const f of failures) for (const v of f.r) console.log(`${f.name}: ${v.id} (${v.impact}) ${v.help}\n    ${v.nodes.join("\n    ")}`);
  process.exit(1);
}
console.log("A11Y PASS");
