// Ceremony page test. Expects `speakeasy ceremony serve` on CEREMONY_URL.
// Two people (separate browser contexts) join; each contributes in the
// browser when their turn comes; the coordinator must accept both.
import fs from 'fs';
import { chromium } from 'playwright-core';

const URL_ = process.env.CEREMONY_URL || 'http://127.0.0.1:8090/ceremony.html';
const SHOTS = process.env.SHOTS || '.';
const candidates = ['/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/opt/pw-browsers/chromium-1194/chrome-linux/chrome'];
const exe = process.env.CHROMIUM || candidates.find((c) => fs.existsSync(c));
const browser = await chromium.launch({ executablePath: exe });
const errors = [];

async function person(name) {
  const ctx = await browser.newContext({ permissions: ['clipboard-read', 'clipboard-write'] });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => errors.push(`${name}: ${e}`));
  page.on('console', (m) => { if (m.type() === 'error') errors.push(`${name}: ${m.text()}`); });
  await page.goto(URL_);
  await page.waitForFunction(() => /Ceremony open/.test(document.getElementById('net-text').textContent));
  await page.fill('#c-name', name);
  await page.click('#c-join');
  return page;
}

try {
  const alice = await person('alice');
  if (process.env.SINGLE) {
    // One browser contributor (full-size rehearsal): just finish.
    await alice.waitForSelector('#c-steps li.doing', { timeout: 120000 });
    await alice.evaluate(() => window.scrollTo(0, 0)); await alice.screenshot({ path: `${SHOTS}/rehearsal-contributing.png`, fullPage: true });
    await alice.waitForSelector('#panel[data-state="done"]', { timeout: 3600000 });
    console.log('- browser contribution accepted');
    await alice.evaluate(() => window.scrollTo(0, 0)); await alice.screenshot({ path: `${SHOTS}/rehearsal-done.png`, fullPage: true });
    if (errors.length) throw new Error('page errors:\n' + errors.join('\n'));
    console.log('CEREMONY WEB PASS');
    process.exit(0);
  }
  if (SHOTS) { await alice.evaluate(() => window.scrollTo(0, 0)); await alice.screenshot({ path: `${SHOTS}/ceremony-1-queue.png`, fullPage: true }); }
  const bob = await person('bob');
  await bob.waitForFunction(() => /Position 1/.test(document.getElementById('wait-text').textContent), null, { timeout: 30000 });
  console.log('- alice contributing, bob waiting at position 1');
  await alice.waitForSelector('#c-steps li.doing', { timeout: 30000 });
  await alice.evaluate(() => window.scrollTo(0, 0)); await alice.screenshot({ path: `${SHOTS}/ceremony-2-contributing.png`, fullPage: true });
  await alice.waitForSelector('#panel[data-state="done"]', { timeout: 600000 });
  const attest = await alice.inputValue('#d-attest');
  if (!/contribution #1/.test(attest)) throw new Error('alice attestation: ' + attest);
  console.log('- alice: contribution #1 accepted');
  await alice.evaluate(() => window.scrollTo(0, 0)); await alice.screenshot({ path: `${SHOTS}/ceremony-3-done.png`, fullPage: true });
  await bob.waitForSelector('#panel[data-state="done"]', { timeout: 600000 });
  if (!/contribution #2/.test(await bob.inputValue('#d-attest'))) throw new Error('bob not #2');
  console.log('- bob: contribution #2 accepted');
  await alice.reload();
  await alice.waitForFunction(() => document.getElementById('c-count').textContent === '2');
  await alice.evaluate(() => window.scrollTo(0, 0)); await alice.screenshot({ path: `${SHOTS}/ceremony-4-log.png`, fullPage: true });
  if (errors.length) throw new Error('page errors:\n' + errors.join('\n'));
  console.log('CEREMONY WEB PASS');
} catch (err) {
  console.error('CEREMONY WEB FAIL:', err.message);
  if (errors.length) console.error(errors.join('\n'));
  process.exitCode = 1;
} finally {
  await browser.close();
}
