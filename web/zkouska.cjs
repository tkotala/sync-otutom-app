// Zkouška sestaveného webu: node web/zkouska.cjs <web> [kam uložit obrázky] [jazyk obrázků]. Přetečení, nevyplněná místa, chybějící soubory a vnitřní odkazy, souběžně po 4 stránkách.
const { chromium } = require(process.env.PLAYWRIGHT || process.env.HOME + '/.cache/sync-otutom-sestaveni/pw/node_modules/playwright'), fs = require('fs'), http = require('http'), path = require('path');
const [W, O, JO = 'cs'] = process.argv.slice(2), TYP = { '.html': 'text/html', '.svg': 'image/svg+xml', '.webp': 'image/webp' };
const s = http.createServer((q, r) => { let f = W + q.url.split('?')[0]; if (f.endsWith('/')) f += 'index.html'; if (!fs.existsSync(f)) { r.statusCode = 404; return r.end(); } r.setHeader('content-type', TYP[path.extname(f)] || ''); r.end(fs.readFileSync(f)); }).listen(0, '127.0.0.1', async () => {
  const b = await chromium.launch({ executablePath: fs.globSync(process.env.HOME + '/.cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell')[0] }), adr = 'http://127.0.0.1:' + s.address().port;
  const najdi = d => fs.readdirSync(W + d, { withFileTypes: true }).flatMap(x => x.isDirectory() ? najdi(d + x.name + '/') : x.name === 'index.html' ? [d] : []), fronta = najdi('/'); let zle = 0, n = 0;
  const jest = u => { const [c, h] = u.split('#'), f = W + c + (c.endsWith('/') ? 'index.html' : ''); return fs.existsSync(f) && (!h || fs.readFileSync(f, 'utf8').includes(`id="${h}"`)); };
  // jednou načíst, šířky jen měnit; v každém jazyce i kontrola všech vnitřních odkazů
  await Promise.all([1, 2, 3, 4].map(async () => { for (let k; k = fronta.shift();) { const p = await b.newPage(), chyby = [], vysky = [];
    p.on('response', r => { if (r.status() > 399) chyby.push(r.status() + ' ' + r.url()); }); p.on('pageerror', e => chyby.push(e.message));
    await p.route(u => !u.href.startsWith(adr), r => r.abort()); await p.goto(adr + k);
    const [d, odk] = await p.evaluate(async () => { document.querySelectorAll('img').forEach(i => i.loading = 'eager'); await Promise.all([...document.images].map(i => i.decode())); return [/\{\w+\}|undefined/.test(document.body.innerText), [...document.querySelectorAll('a[href^="/"]')].map(a => a.getAttribute('href'))]; });
    if (d) chyby.push('nevyplněné místo'); for (const u of odk) if (!jest(u)) chyby.push('odkaz nikam ' + u);
    for (const w of [340, 390, 800, 1200]) { await p.setViewportSize({ width: w, height: 900 }); const [o, h] = await p.evaluate(() => [document.documentElement.scrollWidth - innerWidth, document.body.scrollHeight]); vysky.push(h); if (o > 0) chyby.push(w + ' přetéká ' + o);
      if (O && k.startsWith('/' + JO + '/') && (w === 390 || w === 1200)) await p.screenshot({ path: `${O}/web-${k.split('/')[2] || 'home'}-${w}.png`, fullPage: true }); }
    n++; if (chyby.length) zle++; if (chyby.length || O) console.log(k, 'výška', vysky.join(' '), ...chyby); await p.close(); } }));
  await b.close(); s.close(); console.log('stránek', n, 'vadných', zle); process.exit(zle ? 1 : 0); });
