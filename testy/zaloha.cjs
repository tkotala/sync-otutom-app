// Záloha a obnova nastavení přes stránku aplikace: uložit, špatné heslo, přehled, obnova s novým spuštěním programu, složka bez místa.
// node zaloha.cjs <adresa 1> <adresa 2> <adresa 3> ; 1 a 2 se spárují, 3 je čistá instalace, která převezme zálohu první.
const { chromium } = require('playwright'), fs = require('fs'), os = require('os'), path = require('path'); const urls = process.argv.slice(2), home = os.homedir();
(async () => {
  const b = await chromium.launch(), errs = [], heslo = 'dlouhé heslo k záloze';
  let restart = false; // během restartu programu jsou neúspěšné dotazy v pořádku
  const open = async u => { const c = await b.newContext({ locale: 'cs-CZ', viewport: { width: 340, height: 800 } }), p = await c.newPage(); p.on('pageerror', e => errs.push(e.message)); p.on('dialog', d => d.accept());
    p.on('console', m => m.type() === 'error' && !restart && errs.push(m.text())); p.setDefaultTimeout(10000); await p.goto(u); await p.waitForFunction(() => state); return p; };
  const over = async (p, k) => { const w = await p.evaluate(() => document.documentElement.scrollWidth - innerWidth); if (w > 0) errs.push('přetéká ' + k + ' o ' + w); };
  const [a, c, n] = await Promise.all(urls.map(open)); const zal = async p => { await p.click('#nset'); await p.click('#s_zal'); await p.waitForSelector('#bZFile'); };
  if (await n.$('#zFound')) errs.push('čistá instalace nabízí zálohu, i když žádná není');
  // Spárovat a založit společnou složku.
  const code = await a.evaluate(async () => (await api('code', {})).code), port = await a.evaluate(() => state.port);
  await c.evaluate(async ([code, port]) => api('pair', { addr: '127.0.0.1:' + port, code }), [code, port]);
  const dir = path.join(home, 'spolecna'), dir2 = path.join(home, 'spolecna-2'); fs.mkdirSync(dir); fs.writeFileSync(path.join(dir, 'a.txt'), 'a');
  await a.waitForFunction(() => state.peers.length === 1); const idC = await a.evaluate(() => state.peers[0].id), idA = await a.evaluate(() => state.id);
  await a.evaluate(([path, id]) => api('folder/add', { folder: { path, name: 'Společná', peers: [id] } }), [dir, idC]);
  await c.waitForFunction(() => state.offers.length === 1); await c.evaluate(([path, id]) => api('folder/add', { folder: { id: state.offers[0].id, name: 'Společná', path, peers: [id] } }), [dir2, idA]);
  const pause = ms => new Promise(r => setTimeout(r, ms)), has = async (f, x) => { for (let i = 0; i < 200; i++) { try { if (fs.readFileSync(f, 'utf8') === x) return; } catch (e) {} await pause(100); } throw new Error('nedorazil ' + f); };
  await has(path.join(dir2, 'a.txt'), 'a');
  // Uložit: neshodná a krátká hesla neprojdou.
  await zal(a); await over(a, 'záloha'); await a.fill('#zNew', heslo); await a.fill('#zNew2', heslo + 'x'); await a.click('#bZSave'); await a.waitForSelector('#msg >> text=Hesla se neshodují');
  await a.fill('#zNew', 'krátké'); await a.fill('#zNew2', 'krátké'); restart = true; await a.click('#bZSave'); await a.waitForSelector('#msg >> text=heslo musí mít aspoň 10 znaků'); await a.waitForTimeout(200); restart = false;
  await a.fill('#zNew', heslo); await a.fill('#zNew2', heslo); await a.click('#bZSave'); await a.waitForSelector('#zSaved'); await over(a, 'uložená záloha');
  const file = await a.evaluate(() => zal.saved.path); console.log('uloženo:', path.basename(file), fs.statSync(file).size, 'B'); if (fs.readFileSync(file).includes('Společná')) errs.push('záloha je čitelná bez hesla');
  await a.waitForSelector('.zf'); await a.click('.zSend'); await a.waitForSelector('#msg >> text=Posílám zálohu'); const got = path.join(await c.evaluate(() => state.received), path.basename(file));
  for (let i = 0; i < 100 && !fs.existsSync(got); i++) await a.waitForTimeout(100); if (!fs.existsSync(got) || !fs.readFileSync(got).equals(fs.readFileSync(file))) errs.push('záloha nedorazila na druhé zařízení');
  await a.click('#nset'); await a.waitForSelector('#s_zal >> text=Naposledy'); if (await a.evaluate(() => Object.keys(zal).length)) errs.push('po odchodu zůstala rozdělaná záloha');
  // Obnova na stejném zařízení: špatné heslo, přehled, restart. Stránka pokračuje sama na stejné adrese.
  const openZ = async (p, h) => { await p.fill('#zOpen', h); await p.click('#bZOpen'); };
  await a.evaluate(() => api('prefs', { name: 'Přejmenováno', received: state.received })); await zal(a); await a.click('.zf');
  restart = true; await openZ(a, heslo + 'x'); await a.waitForSelector('#msg >> text=heslo nesouhlasí'); await a.waitForTimeout(200); restart = false;
  await openZ(a, heslo); await a.waitForSelector('#zInfo >> text=Nahradí se dnešní nastavení'); await over(a, 'přehled zálohy'); console.log('přehled:', (await a.innerText('#zInfo')).replace(/\n+/g, ' | '));
  if (await a.$('#zInfo >> text=ještě běží')) errs.push('u zálohy téhož zařízení varuje před druhým');
  const back = async (p, name) => { restart = true; const t0 = Date.now(); await Promise.all([p.waitForEvent('load', { timeout: 40000 }), p.click('#bZGo')]); await p.waitForFunction(n => typeof state !== 'undefined' && state?.name === n, name); restart = false; console.log('znovu spuštěno za', Date.now() - t0, 'ms'); };
  await back(a, 'Kopie 1'); if (await a.evaluate(() => state.id) !== idA) errs.push('po obnově jiné zařízení');
  await a.waitForFunction(() => state.folders[0]?.state === 'hotovo' && !state.unplaced.length && state.peers[0].conns.length, null, { timeout: 40000 }); fs.writeFileSync(path.join(dir, 'po obnově.txt'), '1'); await has(path.join(dir2, 'po obnově.txt'), '1');
  // Čistá instalace převezme zálohu prvního zařízení ze souboru; složka tu není, proto čeká na místo a jinde se nic nesmaže.
  restart = true; await a.evaluate(() => api('quit', {})); await a.context().close(); restart = false; fs.renameSync(dir, dir + '-pryč');
  await zal(n); const [fc] = await Promise.all([n.waitForEvent('filechooser'), n.click('#bZFile')]); await fc.setFiles(got); await openZ(n, heslo);
  await n.waitForSelector('#zInfo >> text=ještě běží'); await over(n, 'přehled cizí zálohy'); await back(n, 'Kopie 1'); if (await n.evaluate(() => state.id) !== idA) errs.push('nové zařízení nepřevzalo klíč');
  await n.click('#nhome'); await n.waitForSelector('#folders >> text=Ze zálohy, potvrď jí místo'); await over(n, 'složka bez místa'); await n.waitForTimeout(3000); await has(path.join(dir2, 'a.txt'), 'a'); if (fs.existsSync(dir)) errs.push('složka vznikla bez potvrzení');
  await n.click('#folders .r'); await n.waitForSelector('#fPlace'); await over(n, 'potvrzení místa'); await n.click('#bPlaceOther'); const nova = path.join(home, 'nova'); fs.mkdirSync(nova);
  await n.click(`.pickrow:text-is("${home}")`); await n.click(`.pickrow:text-is("nova")`); await n.click('#pickThis'); await has(path.join(nova, 'a.txt'), 'a'); await has(path.join(nova, 'po obnově.txt'), '1');
  await n.waitForFunction(() => !state.unplaced.length && state.folders[0].state === 'hotovo', null, { timeout: 20000 }); if (await n.$('#fPlace')) errs.push('karta s místem zůstala');
  fs.writeFileSync(path.join(nova, 'zpět.txt'), 'z'); await has(path.join(dir2, 'zpět.txt'), 'z'); await has(path.join(dir2, 'a.txt'), 'a');
  console.log('chyby stránky:', errs); await b.close(); if (errs.length) process.exit(1);
})().catch(e => { console.log('CHYBA', e.message); process.exit(1); });
