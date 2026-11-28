// Screenshot a viewer HTML file. Needs playwright (npm i playwright).
//
//	node screenshot.js t.html out.png [hash]     hash defaults to #g0 (first invariant hit)
//
// It also fails if the page makes any network request or throws.
// Falls back to resolving playwright from the current directory.
let pw;
try { pw = require('playwright'); } catch (e) { pw = require(require.resolve('playwright', { paths: [process.cwd()] })); }
const { chromium } = pw;

(async () => {
  const [, , file, out, hash = '#g0'] = process.argv;
  const browser = await chromium.launch();
  const page = await browser.newPage({ viewport: { width: 1280, height: 760 } });
  const bad = [];
  page.on('pageerror', e => bad.push('pageerror: ' + e.message));
  page.on('console', m => { if (m.type() === 'error') bad.push('console: ' + m.text()); });
  page.on('request', r => { if (!r.url().startsWith('file:') && !r.url().startsWith('data:')) bad.push('network: ' + r.url()); });
  await page.goto('file://' + require('path').resolve(file) + hash);
  await page.waitForTimeout(500);
  await page.screenshot({ path: out });
  await browser.close();
  if (bad.length) { console.error(bad.join('\n')); process.exit(1); }
})();
