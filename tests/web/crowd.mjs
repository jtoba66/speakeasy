// Several browser contributors queue at once on a running coordinator and
// each contributes when its turn comes. Usage: NAMES=a,b,c node crowd.mjs
import fs from 'fs';
import { chromium } from 'playwright-core';

const URL_ = process.env.CEREMONY_URL || 'http://127.0.0.1:8090/ceremony.html';
const names = (process.env.NAMES || 'browser-1,browser-2,browser-3').split(',');
const candidates = ['/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/opt/pw-browsers/chromium-1194/chrome-linux/chrome'];
const exe = process.env.CHROMIUM || candidates.find((c) => fs.existsSync(c));
const browser = await chromium.launch({ executablePath: exe });
const errors = [];
try {
  const runs = names.map(async (name) => {
    const ctx = await browser.newContext();
    await ctx.addInitScript(() => localStorage.setItem("speakeasy:welcome", "3"));
    const page = await ctx.newPage();
    page.on('pageerror', (e) => errors.push(`${name}: ${e}`));
    await page.goto(URL_);
    await page.waitForFunction(() => /Ceremony open/.test(document.getElementById('net-text').textContent));
    await page.fill('#c-name', name);
    await page.click('#c-join');
    const start = Date.now();
    await page.waitForSelector('#panel[data-state="done"]', { timeout: 6 * 3600000 });
    const n = (await page.textContent('#d-n')).trim();
    console.log(`- ${name}: contribution ${n} accepted after ${Math.round((Date.now() - start) / 1000)}s in queue+contributing`);
  });
  await Promise.all(runs);
  if (errors.length) throw new Error(errors.join('\n'));
  console.log('CROWD BROWSERS PASS');
} catch (err) {
  console.error('CROWD BROWSERS FAIL:', err.message);
  process.exitCode = 1;
} finally {
  await browser.close();
}
