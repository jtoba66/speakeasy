// Print paper.html to speakeasy.pdf with headless Chromium.
// Run: node docs/paper/pdf.mjs   (needs tests/web/node_modules: `npm ci` there)
import { createRequire } from 'node:module';
import { fileURLToPath, pathToFileURL } from 'node:url';
import path from 'node:path';

const here = path.dirname(fileURLToPath(import.meta.url));
const require = createRequire(path.join(here, '..', '..', 'tests', 'web', 'package.json'));
const { chromium } = require('playwright-core');

const exe = process.env.CHROMIUM || (process.env.PLAYWRIGHT_BROWSERS_PATH
  ? path.join(process.env.PLAYWRIGHT_BROWSERS_PATH, 'chromium') : undefined);

const browser = await chromium.launch(exe && (await import('node:fs')).existsSync(exe)
  ? { executablePath: exe } : {});
const page = await browser.newPage();
await page.goto(pathToFileURL(path.join(here, 'paper.html')).href, { waitUntil: 'load' });
await page.evaluate(() => document.fonts.ready);

const foot = `<div style="width:100%;font:8.5pt 'Liberation Sans','DejaVu Sans',sans-serif;color:#5b6168;
  padding:0 20mm;display:flex;justify-content:space-between;">
  <span>Speakeasy · Version 0.9 · December 2026</span>
  <span><span class="pageNumber"></span> / <span class="totalPages"></span></span></div>`;

await page.pdf({
  path: path.join(here, 'speakeasy.pdf'),
  format: 'A4',
  printBackground: true,
  preferCSSPageSize: true,
  displayHeaderFooter: true,
  headerTemplate: '<span></span>',
  footerTemplate: foot,
});
await browser.close();
console.log(path.join(here, 'speakeasy.pdf'));
