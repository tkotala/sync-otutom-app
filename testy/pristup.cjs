// Přístup z jiného zařízení na běžícím programu: heslo z -pristup, přihlášení, trvalá cookie, nastavení, odhlášení. Argumenty: adresa a heslo.
const { chromium } = require('playwright'); const [url, pass] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(), errs = [], c = await b.newContext({ locale: 'cs-CZ', viewport: { width: 360, height: 760 } }), p = await c.newPage(); p.setDefaultTimeout(6000);
  p.on('pageerror', e => errs.push(e.message));
  const ok = (w, x) => { console.log((x ? 'ok   ' : 'CHYBA ') + w); if (!x) errs.push(w); };
  await p.goto(url); await p.waitForSelector('#lPass'); ok('před přihlášením není vidět nic jiného', !await p.isVisible('#bSet') && !await p.isVisible('#peers'));
  await p.fill('#lPass', 'špatné heslo'); await p.click('#bLogin'); await p.waitForSelector('text=heslo nesouhlasí');
  await p.fill('#lPass', pass); await p.click('#bLogin'); await p.waitForSelector('#bSet'); ok('po přihlášení je vidět aplikace', !await p.isVisible('#lPass'));
  const k = (await c.cookies())[0]; ok('cookie na ' + Math.round((k.expires - Date.now() / 1000) / 86400) + ' dní, HttpOnly', k.httpOnly && k.expires - Date.now() / 1000 > 365 * 86400);
  await p.reload(); await p.waitForSelector('#bSet'); ok('po obnovení stránky zůstává přihlášený', !await p.isVisible('#lPass'));
  await p.click('#bSet'); await p.waitForSelector('#bAcc'); ok('zvenčí nejde přístup vypnout', !await p.isVisible('#bAccOff') && await p.isDisabled('#aLan'));
  ok('nic nepřetéká', await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await p.click('#bAccOut'); await p.waitForSelector('#lPass'); ok('odhlášení vrátí přihlašovací stránku', true);
  await b.close(); if (errs.length) { console.log(errs); process.exit(1); }
})().catch(e => { console.log(e.message); process.exit(1); });
