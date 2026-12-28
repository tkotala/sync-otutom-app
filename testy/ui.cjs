// Loopback platí za Tailscale, po chvíli kopie přejdou na vlastní adresu stroje (LAN). Projde stránku aplikace na dvou kopiích: párování, soubor, Diagnostika, log, přepínač, nastavení. Jen v Actions.
const { chromium } = require('playwright'); const [u1, u2] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(); const errs = [];
  const open = async (u, w) => { const c = await b.newContext({ locale: 'cs-CZ', viewport: { width: w, height: 800 } }); const p = await c.newPage();
    p.on('pageerror', e => errs.push(e.message)); p.on('console', m => m.type() === 'error' && errs.push(m.text())); p.setDefaultTimeout(8000); await p.goto(u); return p; };
  const a = await open(u1, 1000), t = await open(u2, 360);
  await a.click('#bAdd'); await a.click('text=Zobrazit kód na tomto zařízení');
  const code = (await a.textContent('.code')); const qr = await a.$eval('.qr', i => i.decode().then(() => i.naturalWidth));
  console.log('kód', code.length, 'znaků, QR', qr, 'px');
  await t.click('#bAdd'); await t.fill('#code', code); await t.fill('#addr', '127.0.0.1:28481'); await t.click('text=Spárovat podle adresy');
  await t.waitForSelector('text=Spojeno přes '); console.log('po spárování:', (await t.innerText('#peers')).split('\n')[1]); await a.click('#back'); await a.waitForSelector('text=Spojeno přes ');
  const [fc] = await Promise.all([t.waitForEvent('filechooser'), t.click('text=Poslat soubor')]);
  await fc.setFiles({ name: 'zkouška <b>.txt', mimeType: 'text/plain', buffer: Buffer.from('ahoj') });
  await t.waitForSelector('#xfer >> text=hotovo'); 
  // Složka: na první kopii přidat, na druhé přijmout, soubor musí projít oběma směry.
  const fs = require('fs'), os = require('os'), path = require('path'), home = os.homedir(), wide = {};
  const over = async (p, k) => { wide[k] = await p.evaluate(() => document.documentElement.scrollWidth - innerWidth); if (wide[k] > 0) errs.push('přetéká ' + k + ': ' + await p.evaluate(() => [...document.querySelectorAll('main *')].filter(e => e.getBoundingClientRect().right > innerWidth + .5).map(e => e.tagName + '#' + e.id + '.' + e.className + ' ' + e.innerText.slice(0, 60)))); };
  const choose = async (p, name) => { await p.click('#fPick'); await p.click(`.pickrow:text-is("${home}")`); await over(p, 'výběr ' + name); await p.fill('#newDir', name); await p.click('#mk'); await p.waitForSelector(`.name:text-is("${path.join(home, name)}")`); await p.click('#pickThis'); };
  await a.click('#bFolder'); await choose(a, 'slozka-a'); await a.fill('#fName', 'Moje složka'); await a.click('#fSave'); await a.waitForSelector('#folders >> text=Moje složka');
  fs.writeFileSync(path.join(home, 'slozka-a', 'první.txt'), 'jedna');
  await t.click('text=Vybrat, kam ji uložit'); await t.click('#fPick'); const pf = await t.innerText('#pickFor'); console.log('výběr:', pf.replace(/\n+/g, ' | ')); if (!pf.includes('Moje složka')) errs.push('ve výběru chybí jméno složky: ' + pf); await t.click('#back'); await choose(t, 'slozka-b'); await over(t, 'složka'); await t.click('#fSave');
  const has = async (f, x) => { for (let i = 0; i < 100; i++) { try { if (fs.readFileSync(f, 'utf8') === x) return; } catch (e) {} await t.waitForTimeout(100); } throw new Error('nedorazil ' + f); };
  await has(path.join(home, 'slozka-b', 'první.txt'), 'jedna'); fs.writeFileSync(path.join(home, 'slozka-b', 'druhý.txt'), 'dva'); await has(path.join(home, 'slozka-a', 'druhý.txt'), 'dva');
  await t.waitForSelector('#folders >> text=Hotovo'); console.log('--- složky\n' + await t.innerText('#folders'), wide);
  await t.click('#folders >> text=Pozastavit'); await t.waitForSelector('#folders >> text=Pozastaveno'); await t.click('#folders >> text=Pokračovat'); await t.waitForSelector('#folders >> text=Hotovo');
  await t.click('#folders >> text=Upravit'); await t.selectOption('#fMode', 'prijimat'); await t.click('#fSave'); await t.waitForSelector('#folders >> text=Hotovo');
  // Koš: výchozí doba z Nastavení platí pro složku, dokud nemá vlastní.
  await t.click('#bSet'); await t.fill('#sKeep', '14'); await over(t, 'nastavení'); await t.click('#set >> text=Uložit'); await t.waitForSelector('text=Uloženo'); await t.click('#back');
  await t.click('#folders >> text=Upravit'); await t.click('text=Další možnosti'); const own = await t.innerText('#fKeepOwn'); if (!own.includes('14 dní')) errs.push('výchozí koš: ' + own);
  await t.selectOption('#fKeepOwn', '1'); await t.fill('#fKeep', '3'); await t.click('#fSave'); await t.waitForSelector('#home:not([hidden])');
  await t.click('#folders >> text=Upravit'); if (await t.inputValue('#fKeep') !== '3') errs.push('vlastní koš se neuložil'); await t.click('#back');
  // Tlačítko na kartě, která se po uložení nezměnila, nesmí vrátit předchozí nastavení.
  await t.click('#folders >> text=Pozastavit'); await t.waitForSelector('#folders >> text=Pozastaveno'); await t.click('#folders >> text=Pokračovat'); await t.waitForSelector('#folders >> text=Hotovo');
  await t.click('#folders >> text=Upravit'); if (await t.inputValue('#fKeep') !== '3') errs.push('Pozastavit vrátilo staré nastavení'); await t.click('#back');
  // Naskenovaný QR musí stránka přijmout odkudkoli a chybu ukázat.
  await t.evaluate(() => window.onQR('nesmysl')); await t.waitForFunction(() => !document.getElementById('msg').hidden && !/Páruji|Uloženo/.test(document.getElementById('msg').textContent)); console.log('vadný QR:', await t.innerText('#msg')); const e4 = errs.findIndex(e => e.includes('status of 400')); if (e4 >= 0) errs.splice(e4, 1); // odmítnutí je tu správně
  // Skener v prohlížeči: fotka kódu z druhé kopie. Obrázek bez kódu má jen říct, že ho nenašel.
  await t.click('#bAdd'); console.log('skener:', await t.innerText('#bScan')); const say = async (p, re) => p.waitForFunction(r => new RegExp(r).test(document.getElementById('msg').textContent), re);
  const pick = async (p, buffer) => { const [c] = await Promise.all([p.waitForEvent('filechooser'), p.click('#bScan')]); await c.setFiles({ name: 'kod.png', mimeType: 'image/png', buffer }); };
  await pick(t, await t.screenshot()); await say(t, 'QR kód nenašel'); const known = errs.findIndex(e => /status of 4/.test(e)); if (known >= 0) errs.splice(known, 1);
  await a.click('#bAdd'); await a.click('text=Zobrazit kód na tomto zařízení'); await a.waitForSelector('.qr');
  await pick(t, await a.screenshot()); await say(t, '^Spárováno'); await t.waitForSelector('#home:not([hidden])'); console.log('skener: spárováno z fotky obrazovky'); await a.click('#back');
  // Servery: rclone místo NASu, přidat přes stránku, soubory musí projít oběma směry i skryté.
  const cp = require('child_process');
  if (cp.spawnSync('rclone', ['version']).error) console.log('servery: rclone chybí, PŘESKOČENO'); else {
    const run = []; t.on('dialog', d => { console.log('dotaz:', d.message().split('\n')[0]); d.accept(); });
    const help = cp.spawnSync('rclone', ['serve', '--help'], { encoding: 'utf8' }).stdout;
    try {
      const kinds = [['sftp', 28491, '127.0.0.1:28491'], ['webdav', 28492, 'http://127.0.0.1:28492'], ['ftp', 28493, '127.0.0.1:28493']].filter(([k]) => new RegExp('^  ' + k + ' ', 'm').test(help) || console.log(k + ': rclone ho neumí, PŘESKOČENO'));
      for (const [k, port] of kinds) { const d = path.join(home, 'server-' + k); fs.mkdirSync(d); run.push(cp.spawn('rclone', ['serve', k, d, '--addr', '127.0.0.1:' + port, '--user', 'tom', '--pass', 'heslo-7x', '--dir-cache-time', '0s', '--vfs-cache-mode', 'writes'], { stdio: 'ignore' })); }
      fs.mkdirSync(path.join(home, 'slozka-b', '.skrytá', 'hloub'), { recursive: true }); fs.writeFileSync(path.join(home, 'slozka-b', '.skrytá', 'hloub', '.s'), 's');
      await t.waitForTimeout(1500);
      for (const [k, , addr] of kinds) {
        if (k === 'webdav') await t.click('#bServer'); else { await t.click('#folders >> text=Upravit'); await t.click('#fServer'); }
        await t.selectOption('#vtype', k);
        await t.fill('#vaddr', addr); await t.fill('#vpath', 'zaloha'); await t.fill('#vuser', 'tom'); await t.fill('#vpass', 'heslo-7x'); await over(t, 'server ' + k);
        await t.click('#vSave'); await t.waitForSelector('#home:not([hidden])', { timeout: 20000 });
        const z = path.join(home, 'server-' + k, 'zaloha');
        await has(path.join(z, 'první.txt'), 'jedna'); await has(path.join(z, '.skrytá', 'hloub', '.s'), 's'); console.log(k, 'nahráno');
      }
      await t.waitForFunction(n => { const x = [...document.querySelectorAll('.server')]; return x.length === n && x.every(e => e.innerText.includes('Hotovo')); }, kinds.length, { timeout: 20000 });
      fs.writeFileSync(path.join(home, 'slozka-a', 'pro všechny.txt'), 'x3'); for (const [k] of kinds) await has(path.join(home, 'server-' + k, 'zaloha', 'pro všechny.txt'), 'x3');
      console.log('--- servery\n' + await t.innerText('#servers'));
      if (fs.readFileSync(path.join(path.dirname(home), 'u2', 'c', 'nastaveni.json'), 'utf8').includes('heslo-7x')) errs.push('heslo je v nastavení čitelně');
      await t.click('#folders >> text=Upravit'); await t.click('.pickrow >> nth=0'); await over(t, 'změna serveru'); await t.click('text=Odpojit server'); await t.waitForFunction(n => document.querySelectorAll('.server').length === n, kinds.length - 1);
    } finally { for (const x of run) x.kill(); }
  }
  if (Object.values(wide).some(x => x > 0)) errs.push('obsah přetéká šířku');
  // Rozložení: tlačítko Přidat je v řádku svého nadpisu vpravo a s ničím se nedotýká.
  const box = q => t.$eval(q, e => { const r = e.getBoundingClientRect(); return { t: r.top, b: r.bottom, l: r.left, r: r.right }; });
  const [hp, ba, pe, hf, bf, fo] = await Promise.all(['#hPeers', '#bAdd', '#peers', '#hFolders', '#bFolder', '#folders'].map(box));
  console.log('rozložení', JSON.stringify({ hp, ba, pe, hf, bf, fo }));
  if (ba.l < hp.r || bf.l < hf.r || pe.t - ba.b < 6 || bf.t - pe.b < 6 || fo.t - bf.b < 6 || Math.abs(ba.r - bf.r) > 1) errs.push('tlačítka jsou špatně rozložená');
  await t.click('#bDiag'); await t.click('text=Zkouška 10 MB'); await t.waitForTimeout(1500);
  console.log('--- Diagnostika\n' + (await t.innerText('#diag')).slice(0, 900));
  await t.click('#back'); await t.click('text=Poslat log'); await t.waitForTimeout(1500);
  console.log('--- hlavní\n' + await t.innerText('main'));
  await t.click('.sw >> nth=0'); await t.waitForSelector('.sw >> nth=0 >> text=vypnuto'); await t.click('.sw >> nth=1'); await t.waitForSelector('text=Čekám na zařízení'); console.log('po vypnutí LAN i Tailscale:', (await t.innerText('#peers')).replace(/\n/g, ' | '));
  await t.click('.sw >> nth=1'); await t.waitForSelector('text=Spojeno přes ');
  await t.click('#pre >> text=Cesty'); await t.waitForSelector('.sw >> nth=2 >> text=jen místně'); await t.waitForSelector('.sw >> nth=1 >> text=vypnuto');
  await t.click('#pre >> text=Doma'); await t.waitForSelector('.sw >> nth=2 >> text=smí ven'); await t.waitForSelector('.sw >> nth=0 >> text=i hotspot');
  await t.click('#bSet'); console.log('--- nastavení\n' + await t.innerText('#set'), await t.$$eval('#set input', x => x.map(i => i.value)));
  await t.waitForSelector('#set >> text=ve všech sítích'); await t.click('#set >> text=Jen v téhle síti >> nth=0'); await t.waitForSelector('#set >> text=teď tady');
  await t.click('#set >> text=Odebrat'); await t.waitForSelector('#set >> text=ve všech sítích');
  console.log('přetečení šířky:', await t.evaluate(() => document.documentElement.scrollWidth - innerWidth), 'písmo', await t.evaluate(() => getComputedStyle(document.body).fontSize));
  // Nová verze: volba se uloží (dotaz na web zkouší TestUpdate, tady se ven nechodí).
  // Logy: zapsat hned, vypnout a zapnout, smazat vlastní.
  { const L = () => t.evaluate(() => state.log), fs = require('fs'), files = p => { try { return fs.readdirSync(p); } catch { return []; } };
    const l = await L(); if (l.off || l.days !== 7 || files(l.path).length > 1) errs.push('logy na začátku: ' + JSON.stringify(l) + files(l.path));
    await t.click('#bLogNow'); await t.waitForSelector('text=Logy se odesílají'); const n = files(l.path);
    if (n.length !== 1 || !/ \d{4}-\d\d-\d\d\.log\.txt$/.test(n[0]) || !fs.readFileSync(l.path + '/' + n[0], 'utf8').startsWith('Sync OtuTom | ')) errs.push('soubor logu: ' + n);
    await over(t, 'logy'); await t.click('#lOn'); await t.waitForFunction(() => state.log.off && !document.getElementById('bLogNow')); if (files(l.path).length !== 1) errs.push('vypnutí smazalo log');
    await t.fill('#lDays', '5'); await t.click('#lOn'); await t.waitForFunction(() => !state.log.off && state.log.days === 5 && document.getElementById('bLogNow'));
    await t.click('#bLogDel'); await t.waitForSelector('text=Smazáno: 1'); if (files(l.path).length) errs.push('logy nesmazány'); }
  await t.waitForSelector('#set >> text=Tady běží'); await t.click('#sUpd'); await t.waitForFunction(() => !document.getElementById('sUpd').checked); await t.click('#sUpd'); await t.waitForFunction(() => document.getElementById('sUpd').checked);
  // Ovládání druhého zařízení: kopie s volným portem 28482 dostane heslo, druhá si ji uloží a založí na ní složku.
  { const heslo = 'zkušební heslo 7', on = async p => { await p.evaluate(async h => { await api('access', { password: h, lan: false }); await refresh(); }, heslo); return p.evaluate(() => !state.access.err); };
    const [srv, tel] = await on(a) ? [a, t] : await on(t) ? [t, a] : []; if (!srv) throw new Error('port 28482 je obsazený, ovládání nejde vyzkoušet');
    const jm = p => p.evaluate(() => state.name), jmeno = await jm(srv), tady = await jm(tel), n0 = await tel.evaluate(() => state.folders.length);
    while (await tel.isVisible('#back')) await tel.click('#back'); await tel.click('#bFar'); await over(tel, 'přidání ovládaného');
    const chyb = errs.length; await tel.fill('#cAddr', '127.0.0.1'); await tel.fill('#cPass', 'nesprávné heslo'); await tel.click('#cSave'); await tel.waitForSelector('text=heslo nesouhlasí'); errs.length = chyb; // odmítnutí 400 píše prohlížeč do konzole
    await tel.fill('#cPass', heslo); await tel.click('#cSave'); await tel.waitForSelector('#fars >> text=' + jmeno); await over(tel, 'ovládaná zařízení');
    await tel.click('#fars >> text=Ovládat'); await tel.waitForSelector('#farBar >> text=Teď ovládáš'); if (await jm(tel) !== jmeno) errs.push('ovládá se jiné zařízení');
    if (await tel.isVisible('#cHead')) errs.push('z ovládaného zařízení jde řetězit dál'); await over(tel, 'ovládání');
    await tel.click('#bFolder'); await choose(tel, 'na-dalku'); await tel.fill('#fName', 'Na dálku'); await tel.click('#fSave'); await tel.waitForSelector('#folders >> text=Na dálku'); await srv.evaluate(() => refresh()); await srv.waitForFunction(() => state.folders.some(f => f.name === 'Na dálku'));
    await tel.click('#bSet'); await over(tel, 'nastavení na dálku'); if (await tel.$('#bAccOff')) errs.push('na dálku jde vypnout přístup');
    await tel.evaluate(() => { document.activeElement.blur(); goBack(); goBack(); }); await tel.waitForFunction(j => !far && state.name === j, tady); await tel.waitForFunction(n => state.folders.length === n, n0);
    console.log('--- ovládání\n' + await tel.innerText('#fars')); }
  // Co má jen telefon: Bluetooth a oznámení o běhu. Stránce se podstrčí, co by hlásil Android.
  const m = await b.newContext({ locale: 'cs-CZ', viewport: { width: 340, height: 800 } }); let bt = { max: 20, err: 'nepovoleno' }, zavady = { system: 2 }, nova = {}, zar = {};
  const p = await m.newPage(); p.setDefaultTimeout(8000); p.on('pageerror', e => errs.push(e.message));
  await p.exposeFunction('volano', x => { bt = { max: bt.max }; });
  await p.addInitScript(() => { window.SyncNative = { beh: () => JSON.stringify(window.B), bluetooth: () => window.volano('bluetooth'), oznameni() {}, baterie() {}, scan() {}, instaluj() { window.I = 1; return true; } }; window.B = { skryte: false, baterie: true, zavady: { system: 2 } }; });
  await p.route('**/api/state', async r => { const x = await r.fetch(), j = await x.json(); j.bluetooth = { ...bt }; Object.assign(j.update, nova); Object.assign(j.peers[0], zar); await r.fulfill({ response: x, json: j }); });
  await p.goto(u2); await p.click('#folders >> text=Upravit'); await p.check('#fBT'); await over(p, 'Bluetooth u složky'); await p.click('#fSave'); await p.waitForSelector('#home:not([hidden])');
  await p.click('#folders >> text=Upravit'); if (!await p.isChecked('#fBT')) errs.push('Bluetooth u složky se neuložil'); await p.click('#back');
  await p.click('#bSet'); await p.waitForSelector('#set >> text=Zapnuté u složek'); await p.waitForSelector('#set >> text=Největší soubor přes Bluetooth'); await p.waitForSelector('text=Skrýt oznámení'); await over(p, 'Bluetooth v nastavení');
  if (await p.$('text=opakovaně ukončuje')) errs.push('upozornění na ukončování přišlo už po 2 závadách');
  await p.fill('#sBT', '35'); await p.click('#bBT'); await p.waitForSelector('text=Uloženo');
  await p.evaluate(() => { window.B = { skryte: true, baterie: true, zavady: { system: 3, pad: 1 } }; document.activeElement.blur(); window.onBack(); }); await p.waitForSelector('text=opakovaně ukončuje'); await p.waitForSelector('text=Zase ho ukazovat'); await over(p, 'upozornění');
  // Shizuku: karta jen když je v telefonu, zapíná se výslovně, zastavené to řekne.
  if (await p.$('#cShizuku')) errs.push('karta Shizuku bez Shizuku');
  await p.evaluate(() => { window.B.shizuku = { stav: 'zeptat', zapnuto: false, zruseno: 0, polozky: {} }; window.SyncNative.shizukuOtevri = () => {};
    window.SyncNative.shizuku = z => { window.B.shizuku = { stav: 'ok', zapnuto: z, zruseno: 2, polozky: { baterie: true, pozadi: true, opravneni: false } }; setTimeout(() => drawSet(), 50); }; drawSet(); });
  await p.waitForSelector('#cShizuku'); if (await p.isChecked('#cShizuku')) errs.push('Shizuku je zapnuté samo');
  await p.click('#cShizuku'); await p.waitForSelector('text=✓ výjimka z úspory baterie'); await p.waitForSelector('text=✗ oprávnění zůstanou'); await p.waitForSelector('text=obnovila: 2×'); await over(p, 'Shizuku');
  await p.evaluate(() => { window.B.shizuku.stav = 'stoji'; drawSet(); }); await p.waitForSelector('text=Shizuku teď neběží'); await p.waitForSelector('text=Otevřít Shizuku'); await over(p, 'Shizuku neběží');
  const malo = await p.evaluate(() => folderLine({ ...state.folders[0], state: 'malo-mista', short: 3 * 2 ** 30, left: 2 }, {}));
  console.log('málo místa:', malo); if (malo[0] !== 'bad' || !malo[1].includes('málo místa')) errs.push('málo místa se nehlásí');
  // Opožděná odpověď na dotaz odeslaný před uložením nesmí vrátit staré údaje.
  await p.click('#back'); await p.click('#folders >> text=Upravit'); await p.fill('#fName', 'Nový název'); let brzdit = true;
  await p.route('**/api/state', async r => { if (!brzdit) return r.fallback(); brzdit = false; const x = await r.fetch(); await new Promise(z => setTimeout(z, 1500)); await r.fulfill({ response: x }); });
  await p.evaluate(() => { refresh(); }); await p.waitForTimeout(300); await p.click('#fSave'); await p.waitForSelector('#folders >> text=Nový název'); await p.waitForTimeout(200);
  let vratil = false; for (let i = 0; i < 20; i++) { vratil ||= !(await p.innerText('#folders')).includes('Nový název'); await p.waitForTimeout(100); } if (vratil) errs.push('opožděná odpověď vrátila staré údaje');
  await p.click('#bSet');
  // Nová verze: stahuje se, pak je připravená tady i na druhém zařízení.
  nova = { new: '2026-12-26 09.00 0123abc', loading: true, percent: 40 }; zar = { ver: '2026-12-25 13.30 a271411', upd: 'predava' };
  await p.click('#back'); await p.waitForSelector('#upd >> text=Stahuji 40 %'); await p.waitForSelector('#peers >> text=nová se mu předává'); await over(p, 'stahování verze');
  nova = { new: nova.new, ready: true }; zar.upd = 'pripravena'; await p.waitForSelector('#peers >> text=stačí ji tam nainstalovat'); await over(p, 'připravená verze');
  console.log('--- nová verze\n' + await p.innerText('#upd') + '\n' + await p.innerText('#peers')); await p.click('#bInst'); await p.waitForFunction(() => window.I === 1); await p.click('#bSet');
  console.log('--- telefon\n' + await p.innerText('#set'), wide); if (Object.values(wide).some(x => x > 0)) errs.push('přetečení šířky');
  console.log('chyby stránky:', errs); await p.unrouteAll({ behavior: 'ignoreErrors' }); await b.close();
  if (errs.length) process.exit(1);
})().catch(e => { console.log('CHYBA', e.message); process.exit(1); });
