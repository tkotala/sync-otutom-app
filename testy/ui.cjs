// Loopback platí za Tailscale, po chvíli kopie přejdou na vlastní adresu stroje (LAN). Projde stránku aplikace na dvou kopiích: párování, soubor, Diagnostika, log, přepínač, nastavení. Jen v Actions.
const { chromium } = require('playwright'); const [u1, u2] = process.argv.slice(2);
(async () => {
  const b = await chromium.launch(); const errs = [];
  const open = async (u, w) => { const c = await b.newContext({ locale: 'cs-CZ', viewport: { width: w, height: 800 } }); const p = await c.newPage();
    p.on('pageerror', e => errs.push(e.message)); p.on('console', m => m.type() === 'error' && errs.push(m.text())); p.setDefaultTimeout(8000); await p.goto(u); return p; };
  const a = await open(u1, 1000), t = await open(u2, 360);
  // Cesty rozhraním: záložky dole, ostatní až po klepnutí na řádek. Texty se hledají jen ve viditelné části, skryté si drží starý obsah.
  const tab = (p, n) => p.click('#n' + n), pair = async p => { await tab(p, 'dev'); await p.click('#bAdd'); await p.click('#bPair'); };
  const fold = async p => { await tab(p, 'home'); await p.click('#folders .r >> nth=0'); await p.waitForSelector('#fdSet'); }, sett = async (p, k) => { await tab(p, 'set'); await p.click('#s_' + k); };
  const peer = async p => { await tab(p, 'dev'); await p.click('#peers .r:not(.server):not(.far) >> nth=0'); await p.waitForSelector('#bSend'); };
  await t.waitForSelector('#stav >> text=Připoj první zařízení');
  await pair(a); await a.click('text=Zobrazit kód na tomto zařízení');
  const code = (await a.textContent('.code')); const qr = await a.$eval('.qr', i => i.decode().then(() => i.naturalWidth));
  console.log('kód', code.length, 'znaků, QR', qr, 'px');
  await pair(t); await t.fill('#code', code); await t.fill('#addr', '127.0.0.1:28481'); await t.click('text=Spárovat podle adresy');
  await t.waitForSelector('#peers >> text=Spojeno přes '); console.log('po spárování:', (await t.innerText('#peers')).split('\n')[1]); await tab(a, 'dev'); await a.waitForSelector('#peers >> text=Spojeno přes '); await tab(t, 'home'); await t.waitForSelector('#stav >> text=Přidej první složku');
  await peer(t); const [fc] = await Promise.all([t.waitForEvent('filechooser'), t.click('#bSend')]);
  await fc.setFiles({ name: 'zkouška <b>.txt', mimeType: 'text/plain', buffer: Buffer.from('ahoj') });
  await t.waitForSelector('#xfer >> text=hotovo'); 
  // Složka: na první kopii přidat, na druhé přijmout, soubor musí projít oběma směry.
  const fs = require('fs'), os = require('os'), path = require('path'), home = os.homedir(), wide = {};
  const over = async (p, k) => { wide[k] = await p.evaluate(() => document.documentElement.scrollWidth - innerWidth); if (wide[k] > 0) errs.push('přetéká ' + k + ': ' + await p.evaluate(() => [...document.querySelectorAll('main *')].filter(e => e.getBoundingClientRect().right > innerWidth + .5).map(e => e.tagName + '#' + e.id + '.' + e.className + ' ' + e.innerText.slice(0, 60)))); };
  const choose = async (p, name) => { await p.click('#fPick'); await p.click(`.pickrow:text-is("${home}")`); await over(p, 'výběr ' + name); await p.fill('#newDir', name); await p.click('#mk'); await p.waitForSelector(`.name:text-is("${path.join(home, name)}")`); await p.click('#pickThis'); };
  await tab(a, 'home'); await a.click('#bFolder'); await choose(a, 'slozka-a'); await a.fill('#nName', 'Moje složka'); await a.click('#nSave'); await a.waitForSelector('#folders >> text=Moje složka');
  fs.writeFileSync(path.join(home, 'slozka-a', 'první.txt'), 'jedna');
  await tab(t, 'home'); await t.click('#offers >> text=Vybrat, kam ji uložit'); await t.click('#fPick'); const pf = await t.innerText('#pickFor'); console.log('výběr:', pf.replace(/\n+/g, ' | ')); if (!pf.includes('Moje složka')) errs.push('ve výběru chybí jméno složky: ' + pf); await t.click('#back'); await choose(t, 'slozka-b'); await over(t, 'nová složka'); await t.click('#nSave');
  const has = async (f, x) => { for (let i = 0; i < 100; i++) { try { if (fs.readFileSync(f, 'utf8') === x) return; } catch (e) {} await t.waitForTimeout(100); } throw new Error('nedorazil ' + f); };
  await has(path.join(home, 'slozka-b', 'první.txt'), 'jedna'); fs.writeFileSync(path.join(home, 'slozka-b', 'druhý.txt'), 'dva'); await has(path.join(home, 'slozka-a', 'druhý.txt'), 'dva');
  await t.waitForSelector('#folders >> text=Hotovo'); console.log('--- složky\n' + await t.innerText('#folders'), wide); await t.waitForSelector('#stav >> text=Vše je hotové');
  await fold(t); await over(t, 'složka'); await t.click('#fPause'); await t.waitForSelector('#fdLive >> text=Pozastaveno'); await t.click('#fPause'); await t.waitForSelector('#fdLive >> text=Hotovo');
  await t.selectOption('#fMode', 'prijimat'); await t.waitForFunction(() => state.folders[0].mode === 'prijimat'); await t.waitForSelector('#fdLive >> text=Hotovo');
  // Koš: výchozí doba z Nastavení platí pro složku, dokud nemá vlastní.
  await tab(t, 'set'); await over(t, 'nastavení'); await t.click('#s_kos'); await t.fill('#sKeep', '14'); await over(t, 'koš'); await t.click('#bKeep'); await t.waitForSelector('#msg >> text=Uloženo'); await t.click('#back'); await t.waitForSelector('#s_kos >> text=14 dní');
  await fold(t); await t.click('#fo_kos'); await over(t, 'koš složky'); const own = await t.innerText('#fKeepOwn'); if (!own.includes('14 dní')) errs.push('výchozí koš: ' + own);
  await t.selectOption('#fKeepOwn', '1'); await t.fill('#fKeep', '3'); await t.click('#foSave'); await t.waitForSelector('#fd:not([hidden])');
  await t.click('#fo_kos'); if (await t.inputValue('#fKeep') !== '3') errs.push('vlastní koš se neuložil'); await t.click('#back');
  // Tlačítko na kartě, která se po uložení nezměnila, nesmí vrátit předchozí nastavení.
  await t.click('#fPause'); await t.waitForSelector('#fdLive >> text=Pozastaveno'); await t.click('#fPause'); await t.waitForSelector('#fdLive >> text=Hotovo');
  await t.click('#fo_kos'); if (await t.inputValue('#fKeep') !== '3') errs.push('Pozastavit vrátilo staré nastavení'); await t.click('#back');
  // Hromadné smazání: před rozhodnutím jde prohlédnout, co zmizelo, po podsložkách i po souborech.
  { const d = path.join(home, 'slozka-b', 'hromada'); for (const x of ['', 'uvnitř']) { fs.mkdirSync(path.join(d, x), { recursive: true }); for (let i = 0; i < 8; i++) fs.writeFileSync(path.join(d, x, `s${i}.txt`), 'x'.repeat(100)); }
    const id = await t.evaluate(() => state.folders[0].id), n0 = await t.evaluate(() => state.folders[0].files), scan = () => t.evaluate(id => api('folder/rescan', { id }), id);
    await scan(); await t.waitForFunction(n => state.folders[0].files >= n + 16 && state.folders[0].state === 'hotovo', n0, { timeout: 20000 });
    fs.rmSync(d, { recursive: true }); await scan(); await t.waitForSelector('#fdLive .bGone', { timeout: 20000 }); await t.waitForSelector('.goneSum >> text=16 souborů'); await over(t, 'rozhodnutí'); console.log('souhrn:', (await t.innerText('.goneSum')).replace(/\n+/g, ' | ')); await t.click('.goneSum .r'); await t.waitForSelector('#gonedir >> text=s7.txt'); await t.click('#back'); await t.click('#fdLive .bGone');
    await t.waitForSelector('#gone >> text=16 souborů'); await over(t, 'co zmizelo'); console.log('co zmizelo:', (await t.innerText('#gone')).replace(/\n+/g, ' | ')); await t.click('#gone .r'); await t.click('#gonedir >> text=uvnitř'); await t.waitForFunction(() => document.querySelectorAll('#gonedir .r').length === 8 && !document.querySelector('#gonedir button')); await t.waitForSelector('#gonedir >> text=s7.txt'); await over(t, 'co zmizelo v podsložce');
    if (await t.$$eval('#gonedir .r', x => x.length) !== 8) errs.push('v podsložce není 8 souborů'); await t.click('#back'); await t.waitForSelector('#gonedir >> text=uvnitř'); await t.click('#back'); await t.waitForSelector('#gone:not([hidden])'); await t.click('#back');
    t.once('dialog', x => x.accept()); await t.click('#fdLive >> text=Smazat i jinde'); await t.waitForFunction(() => !state.folders[0].guard && state.folders[0].state === 'hotovo', null, { timeout: 20000 }); await t.waitForFunction(() => !document.querySelector('#fdLive .bGone')); }
  // Vzory k vynechání a s kým: každá volba se uloží sama a nesmí změnit ostatní.
  await t.click('#fo_vynechat'); await t.fill('#fIgn', '*.vynech\n'); await over(t, 'co vynechat'); await t.click('#foSave'); await t.waitForSelector('#fo_vynechat >> text=*.vynech');
  await t.click('#fdSet input[type=checkbox] >> nth=0'); await t.waitForFunction(() => !state.folders[0].peers.length); await t.click('#fdSet input[type=checkbox] >> nth=0'); await t.waitForFunction(() => state.folders[0].peers.length === 1);
  { const f = await t.evaluate(() => state.folders[0]); if (f.keep !== 3 || f.mode !== 'prijimat' || f.ignore.join() !== '*.vynech') errs.push('volby složky se přepsaly: ' + JSON.stringify([f.keep, f.mode, f.ignore])); }
  // Naskenovaný QR musí stránka přijmout odkudkoli a chybu ukázat.
  await t.evaluate(() => window.onQR('nesmysl')); await t.waitForFunction(() => !document.getElementById('msg').hidden && !/Páruji|Uloženo/.test(document.getElementById('msg').textContent)); console.log('vadný QR:', await t.innerText('#msg')); const e4 = errs.findIndex(e => e.includes('status of 400')); if (e4 >= 0) errs.splice(e4, 1); // odmítnutí je tu správně
  // Skener v prohlížeči: fotka kódu z druhé kopie. Obrázek bez kódu má jen říct, že ho nenašel.
  await pair(t); console.log('skener:', await t.innerText('#bScan')); const say = async (p, re) => p.waitForFunction(r => new RegExp(r).test(document.getElementById('msg').textContent), re);
  const pick = async (p, buffer) => { const [c] = await Promise.all([p.waitForEvent('filechooser'), p.click('#bScan')]); await c.setFiles({ name: 'kod.png', mimeType: 'image/png', buffer }); };
  await pick(t, await t.screenshot()); await say(t, 'QR kód nenašel'); const known = errs.findIndex(e => /status of 4/.test(e)); if (known >= 0) errs.splice(known, 1);
  await pair(a); await a.click('text=Zobrazit kód na tomto zařízení'); await a.waitForSelector('.qr');
  await pick(t, await a.screenshot()); await say(t, '^Spárováno'); await t.waitForSelector('#dev:not([hidden])'); console.log('skener: spárováno z fotky obrazovky'); await a.click('#back');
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
        if (k === 'webdav') { await tab(t, 'dev'); await t.click('#bAdd'); await over(t, 'co připojit'); await t.click('#bServer'); } else { await fold(t); await t.click('#fServer'); }
        await t.selectOption('#vtype', k);
        await t.fill('#vaddr', addr); await t.fill('#vpath', 'zaloha'); await t.fill('#vuser', 'tom'); await t.fill('#vpass', 'heslo-7x'); await over(t, 'server ' + k);
        await t.click('#vSave'); await t.waitForSelector(k === 'webdav' ? '#dev:not([hidden])' : '#fd:not([hidden])', { timeout: 20000 });
        const z = path.join(home, 'server-' + k, 'zaloha');
        await has(path.join(z, 'první.txt'), 'jedna'); await has(path.join(z, '.skrytá', 'hloub', '.s'), 's'); console.log(k, 'nahráno');
      }
      await tab(t, 'dev'); await t.waitForFunction(n => { const x = [...document.querySelectorAll('.server')]; return x.length === n && x.every(e => e.innerText.includes('Hotovo')); }, kinds.length, { timeout: 20000 });
      fs.writeFileSync(path.join(home, 'slozka-a', 'pro všechny.txt'), 'x3'); for (const [k] of kinds) await has(path.join(home, 'server-' + k, 'zaloha', 'pro všechny.txt'), 'x3');
      console.log('--- servery\n' + await t.innerText('#peers'));
      if (fs.readFileSync(path.join(path.dirname(home), 'u2', 'c', 'nastaveni.json'), 'utf8').includes('heslo-7x')) errs.push('heslo je v nastavení čitelně');
      await fold(t); await t.click('.fdsrv >> nth=0'); await over(t, 'podrobnost serveru'); await t.click('#sd >> text=Upravit'); await over(t, 'změna serveru'); await t.click('text=Odpojit server'); await t.waitForFunction(n => document.querySelectorAll('.server').length === n, kinds.length - 1);
    } finally { for (const x of run) x.kill(); }
  }
  if (Object.values(wide).some(x => x > 0)) errs.push('obsah přetéká šířku');
  // Rozložení: nadpis a tlačítka nahoře se nepřekrývají, lišta záložek nezakrývá konec obsahu ani na počítači jeho okraj.
  for (const [p, w] of [[t, 360], [a, 900], [a, 1000], [a, 1400]]) { await p.setViewportSize({ width: w, height: 800 });
    for (const [n, k] of [['home', '#bFolder'], ['dev', '#bAdd'], ['set', '#s_info']]) { await tab(p, n); await p.waitForSelector(k); await over(p, n + ' ' + w);
      const r = await p.evaluate(k => { scrollTo(0, 1e6); const b = q => document.querySelector(q).getBoundingClientRect(), t = b('#title'), x = b(k), v = b('#nav'), last = [...document.querySelectorAll('main .r, main .card')].filter(e => e.offsetParent).map(e => e.getBoundingClientRect()), head = k !== '#s_info';
        const wide = innerWidth >= 900, bad = []; if (head && x.left < t.right) bad.push('nadpis pod tlačítkem'); if (head && Math.min(x.width, x.height) < 44) bad.push('malé tlačítko'); if (wide ? last.some(e => e.left < v.right) : last.some(e => e.bottom > v.top)) bad.push('lišta zakrývá obsah'); scrollTo(0, 0); return bad; }, k);
      if (r.length) errs.push('rozložení ' + n + ' ' + w + ': ' + r); } }
  await a.setViewportSize({ width: 1000, height: 800 }); console.log('rozložení zkontrolováno');
  await sett(t, 'log'); await t.click('#bDiag'); await t.click('text=Zkouška 10 MB'); await t.waitForTimeout(1500);
  console.log('--- Diagnostika\n' + (await t.innerText('#diag')).slice(0, 900));
  await peer(t); await over(t, 'zařízení'); await t.click('#pSet >> text=Poslat log'); await t.waitForSelector('#msg >> text=Log se odesílá'); await t.waitForTimeout(1500);
  console.log('--- hlavní\n' + await t.innerText('main'));
  const net = (p, l, ts, i) => p.waitForFunction(([l, ts, i]) => state.switches.lan === l && state.switches.tailscale === ts && state.switches.internet === i, [l, ts, i]), marks = p => p.$$eval('#nLan, #nTs, #nInt', x => x.map(i => i.checked).join());
  await sett(t, 'sit'); await over(t, 'síť'); await t.click('#nLan'); await net(t, false, true, true); await t.click('#nTs'); await net(t, false, false, true); await tab(t, 'dev'); await t.waitForSelector('#peers >> text=Čekám na zařízení'); console.log('po vypnutí LAN i Tailscale:', (await t.innerText('#peers')).replace(/\n/g, ' | '));
  await tab(t, 'home'); await t.waitForSelector('#sit >> text=Zapnuto: Internet'); await t.click('#bNet'); await t.click('#nTs'); await net(t, false, true, true); await tab(t, 'dev'); await t.waitForSelector('#peers >> text=Spojeno přes ');
  await tab(t, 'home'); await t.click('#pre >> text=Cesty'); await net(t, true, false, false); await t.waitForSelector('#pre [aria-pressed=true] >> text=Cesty'); await t.click('#bNet'); if (await marks(t) !== 'true,false,false') errs.push('Cesty: ' + await marks(t));
  await t.click('#st .seg >> text=Doma'); await net(t, true, true, true); await t.waitForSelector('#st .seg [aria-pressed=true] >> text=Doma'); if (await marks(t) !== 'true,true,true') errs.push('Doma: ' + await marks(t));
  await tab(t, 'set'); console.log('--- nastavení\n' + await t.innerText('#set')); await t.click('#s_tel'); await over(t, 'toto zařízení'); console.log(await t.$$eval('#st input', x => x.map(i => i.value)));
  for (const k of ['hes', 'info']) { await sett(t, k); await over(t, 'nastavení ' + k); }
  await sett(t, 'kdy'); await over(t, 'kdy'); await t.waitForSelector('#st >> text=ve všech sítích'); await t.click('#st >> text=Jen v téhle síti >> nth=0'); await t.waitForSelector('#st >> text=teď tady');
  await t.click('#st >> text=Odebrat'); await t.waitForSelector('#st >> text=ve všech sítích');
  console.log('přetečení šířky:', await t.evaluate(() => document.documentElement.scrollWidth - innerWidth), 'písmo', await t.evaluate(() => getComputedStyle(document.body).fontSize));
  // Nová verze: volba se uloží (dotaz na web zkouší TestUpdate, tady se ven nechodí).
  // Logy: zapsat hned, vypnout a zapnout, smazat vlastní.
  { const L = () => t.evaluate(() => state.log), fs = require('fs'), files = p => { try { return fs.readdirSync(p); } catch { return []; } };
    const l = await L(); if (l.off || l.days !== 7 || files(l.path).length > 1) errs.push('logy na začátku: ' + JSON.stringify(l) + files(l.path));
    await sett(t, 'log'); await t.click('#bLogNow'); await t.waitForSelector('#msg >> text=Logy se odesílají'); const n = files(l.path);
    if (n.length !== 1 || !/ \d{4}-\d\d-\d\d\.log\.txt$/.test(n[0]) || !fs.readFileSync(l.path + '/' + n[0], 'utf8').startsWith('Sync OtuTom | ')) errs.push('soubor logu: ' + n);
    await over(t, 'logy'); await t.click('#lOn'); await t.waitForFunction(() => state.log.off && !document.getElementById('bLogNow')); if (files(l.path).length !== 1) errs.push('vypnutí smazalo log');
    await t.fill('#lDays', '5'); await t.click('#lOn'); await t.waitForFunction(() => !state.log.off && state.log.days === 5 && document.getElementById('bLogNow'));
    await t.click('#bLogDel'); await t.waitForSelector('#msg >> text=Smazáno: 1'); if (files(l.path).length) errs.push('logy nesmazány'); }
  await sett(t, 'ver'); await over(t, 'nové verze'); await t.waitForSelector('#st >> text=Tady běží'); await t.click('#sUpd'); await t.waitForFunction(() => !document.getElementById('sUpd').checked); await t.click('#sUpd'); await t.waitForFunction(() => document.getElementById('sUpd').checked);
  // Ovládání druhého zařízení: kopie s volným portem 28482 dostane heslo, druhá si ji uloží a založí na ní složku.
  { const heslo = 'zkušební heslo 7', on = async p => { await p.evaluate(async h => { await api('access', { password: h, lan: false }); await refresh(); }, heslo); return p.evaluate(() => !state.access.err); };
    const [srv, tel] = await on(a) ? [a, t] : await on(t) ? [t, a] : []; if (!srv) throw new Error('port 28482 je obsazený, ovládání nejde vyzkoušet');
    const jm = p => p.evaluate(() => state.name), jmeno = await jm(srv), tady = await jm(tel), n0 = await tel.evaluate(() => state.folders.length);
    await tab(tel, 'dev'); await tel.click('#bAdd'); await tel.click('#bFar'); await over(tel, 'přidání ovládaného');
    const chyb = errs.length; await tel.fill('#cAddr', '127.0.0.1'); await tel.fill('#cPass', 'nesprávné heslo'); await tel.click('#cSave'); await tel.waitForSelector('#msg >> text=heslo nesouhlasí'); errs.length = chyb; // odmítnutí 400 píše prohlížeč do konzole
    await tel.fill('#cPass', heslo); await tel.click('#cSave'); await tel.waitForSelector('#dev:not([hidden])'); await tel.waitForFunction(() => fars.length === 1); await over(tel, 'ovládaná zařízení');
    // Spárované i ovládané zařízení je v seznamu jednou; ovládání je pak v jeho podrobnosti.
    const spolu = await tel.evaluate(() => state.peers.some(p => farOf(p))), radku = await tel.$$eval('#peers .r .name', (x, j) => x.filter(e => e.textContent === j).length, jmeno); console.log('ovládané je i spárované:', spolu, 'řádků:', radku); if (radku !== (spolu ? 1 : 2)) errs.push('zařízení je v seznamu ' + radku + '×');
    if (spolu) { await peer(tel); await tel.click('#bCtl'); } else { await tel.click('#peers .far'); await over(tel, 'ovládané'); await tel.click('#bCtlGo'); } await tel.waitForSelector('#farBar >> text=Teď ovládáš'); if (await jm(tel) !== jmeno) errs.push('ovládá se jiné zařízení');
    await tab(tel, 'dev'); await tel.click('#bAdd'); await tel.waitForSelector('#bPair'); if (await tel.$('#bFar')) errs.push('z ovládaného zařízení jde řetězit dál'); await tab(tel, 'home'); await over(tel, 'ovládání'); if (await tel.$eval('.farbar', e => getComputedStyle(e).backgroundColor === 'rgb(107, 63, 160)' && document.body.classList.contains('isfar')) !== true) errs.push('ovládání není zvýrazněné');
    await tel.click('#bFolder'); await choose(tel, 'na-dalku'); await tel.fill('#nName', 'Na dálku'); await tel.click('#nSave'); await tel.waitForSelector('#folders >> text=Na dálku'); await srv.evaluate(() => refresh()); await srv.waitForFunction(() => state.folders.some(f => f.name === 'Na dálku'));
    await tab(tel, 'set'); await over(tel, 'nastavení na dálku'); await tel.click('#s_hes'); await over(tel, 'heslo na dálku'); if (await tel.$('#bAccOff')) errs.push('na dálku jde vypnout přístup');
    await tel.evaluate(() => { document.activeElement.blur(); goBack(); goBack(); goBack(); }); await tel.waitForFunction(j => !far && state && state.name === j, tady); await tel.waitForFunction(n => state.folders.length === n, n0); await tel.waitForFunction(() => !document.querySelector('.farbar') && !document.body.classList.contains('isfar'));
    console.log('--- ovládání\n' + await tel.evaluate(() => { go('dev'); return document.getElementById('peers').innerText; })); }
  // Co má jen telefon: Bluetooth a oznámení o běhu. Stránce se podstrčí, co by hlásil Android.
  const m = await b.newContext({ locale: 'cs-CZ', viewport: { width: 340, height: 800 } }); let bt = { max: 20, err: 'nepovoleno' }, zavady = { system: 2 }, nova = {}, zar = {};
  const p = await m.newPage(); p.setDefaultTimeout(8000); p.on('pageerror', e => errs.push(e.message));
  await p.exposeFunction('volano', x => { bt = { max: bt.max }; });
  await p.addInitScript(() => { window.SyncNative = { beh: () => JSON.stringify(window.B), bluetooth: () => window.volano('bluetooth'), oznameni() {}, baterie() {}, scan() {}, instaluj() { window.I = 1; return true; } }; window.B = { skryte: false, baterie: true, zavady: { system: 2 } }; });
  await p.route('**/api/state', async r => { const x = await r.fetch(), j = await x.json(); j.bluetooth = { ...bt }; Object.assign(j.update, nova); Object.assign(j.peers[0], zar); await r.fulfill({ response: x, json: j }); });
  await p.goto(u2); await fold(p); await p.click('#fBT'); await over(p, 'Bluetooth u složky'); await p.waitForFunction(() => state.folders[0].bt && !state.bluetooth.err);
  await fold(p); if (!await p.isChecked('#fBT')) errs.push('Bluetooth u složky se neuložil'); await p.click('#back');
  await tab(p, 'set'); await p.waitForSelector('#s_bt >> text=Zapnuté u složek'); await p.click('#s_bt'); await p.waitForSelector('#st >> text=Největší soubor přes Bluetooth'); await over(p, 'Bluetooth v nastavení');
  await p.fill('#sBT', '35'); await p.click('#bBT'); await p.waitForSelector('#msg >> text=Uloženo');
  await sett(p, 'beh'); await p.waitForSelector('#st >> text=Skrýt oznámení'); await over(p, 'běh na pozadí');
  if (await p.$('text=opakovaně ukončuje')) errs.push('upozornění na ukončování přišlo už po 2 závadách');
  await p.evaluate(() => { window.B = { skryte: true, baterie: true, zavady: { system: 3, pad: 1 } }; document.activeElement.blur(); window.onBack(); }); await p.waitForSelector('#st >> text=opakovaně ukončuje'); await p.waitForSelector('#st >> text=Zase ho ukazovat'); await tab(p, 'set'); await p.waitForSelector('#setWarn >> text=opakovaně ukončuje'); await p.click('#s_beh'); await over(p, 'upozornění');
  // Shizuku: karta jen když je v telefonu, zapíná se výslovně, zastavené to řekne.
  if (await p.$('#cShizuku')) errs.push('karta Shizuku bez Shizuku');
  await p.evaluate(() => { window.B.shizuku = { stav: 'zeptat', zapnuto: false, zruseno: 0, polozky: {} }; window.SyncNative.shizukuOtevri = () => {};
    window.SyncNative.shizuku = z => { window.B.shizuku = { stav: 'ok', zapnuto: z, zruseno: 2, polozky: { baterie: true, pozadi: true, opravneni: false } }; setTimeout(() => drawSet(), 50); }; drawSet(); });
  await p.waitForSelector('#cShizuku'); if (await p.isChecked('#cShizuku')) errs.push('Shizuku je zapnuté samo');
  await p.click('#cShizuku'); await p.waitForSelector('text=✓ výjimka z úspory baterie'); await p.waitForSelector('text=✗ oprávnění zůstanou'); await p.waitForSelector('text=obnovila: 2×'); await over(p, 'Shizuku');
  await p.evaluate(() => { window.B.shizuku.stav = 'stoji'; drawSet(); }); await p.waitForSelector('text=Shizuku teď neběží'); await p.waitForSelector('text=Otevřít Shizuku'); await over(p, 'Shizuku neběží');
  const malo = await p.evaluate(() => folderLine({ ...state.folders[0], state: 'malo-mista', short: 3 * 2 ** 30, left: 2 }, {}));
  console.log('málo místa:', malo); if (malo[0] !== 'bad' || !malo[1].includes('málo místa')) errs.push('málo místa se nehlásí');
  const ik = await p.evaluate(() => { const f = { ...state.folders[0], state: 'hotovo', left: 0 }, c = x => folderRow({ ...f, ...x }, {}).querySelector('svg').getAttribute('class'), i = icon('net', 'acc'); document.querySelector('main').append(i); const m = getComputedStyle(i).color !== getComputedStyle(document.body).color; i.remove(); return [c({ problemCount: 0 }), c({ problemCount: 2, problems: [] }), m]; });
  console.log('ikony:', ik); if (ik[1] !== 'warn' || !ik[2]) errs.push('ikony stavu: ' + ik);
  // Opožděná odpověď na dotaz odeslaný před uložením nesmí vrátit staré údaje.
  await fold(p); await p.click('#fo_nazev'); await p.fill('#fName', 'Nový název'); let brzdit = true;
  await p.route('**/api/state', async r => { if (!brzdit) return r.fallback(); brzdit = false; const x = await r.fetch(); await new Promise(z => setTimeout(z, 1500)); await r.fulfill({ response: x }); });
  await p.evaluate(() => { refresh(); }); await p.waitForTimeout(300); await p.click('#foSave'); await p.waitForSelector('#fd:not([hidden])'); await tab(p, 'home'); await p.waitForSelector('#folders >> text=Nový název'); await p.waitForTimeout(200);
  let vratil = false; for (let i = 0; i < 20; i++) { vratil ||= !(await p.innerText('#folders')).includes('Nový název'); await p.waitForTimeout(100); } if (vratil) errs.push('opožděná odpověď vrátila staré údaje');
  // Nová verze: stahuje se, pak je připravená tady i na druhém zařízení.
  nova = { new: '2026-12-26 09.00 0123abc', loading: true, percent: 40 }; zar = { ver: '2026-12-25 13.30 a271411', upd: 'predava' };
  await p.waitForSelector('#upd >> text=Stahuji 40 %'); await over(p, 'stahování verze doma'); await tab(p, 'dev'); await p.waitForSelector('#peers >> text=nová se mu předává'); await over(p, 'stahování verze');
  nova = { new: nova.new, ready: true }; zar.upd = 'pripravena'; await p.waitForSelector('#peers >> text=stačí ji tam nainstalovat'); await over(p, 'připravená verze'); await tab(p, 'home'); await p.waitForSelector('#bInst');
  console.log('--- nová verze\n' + await p.innerText('#upd') + '\n' + await p.innerText('#peers')); await p.click('#bInst'); await p.waitForFunction(() => window.I === 1); await tab(p, 'set');
  console.log('--- telefon\n' + await p.innerText('#set'), wide); if (Object.values(wide).some(x => x > 0)) errs.push('přetečení šířky');
  console.log('chyby stránky:', errs); await p.unrouteAll({ behavior: 'ignoreErrors' }); await b.close();
  if (errs.length) process.exit(1);
})().catch(e => { console.log('CHYBA', e.message); process.exit(1); });
