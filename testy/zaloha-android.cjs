// Přechod z verze z webu na verzi z Obchodu Play v emulátoru: spárovat, složka, záloha → odinstalace → druhý balíček → obnova bez párování.
// node zaloha-android.cjs <adresa rozhraní počítače> <složka na počítači> <první.apk> <druhá.apk>; adb podle ADB a ANDROID_ADB_SERVER_PORT, obraz musí být vývojářský (ladění WebView).
const { execFileSync } = require('child_process'), fs = require('fs'), path = require('path'); const [pc, dir, apk1, apk2] = process.argv.slice(2);
const P = 'com.otutom.sync', heslo = 'dlouhé heslo k záloze', errs = [], t00 = Date.now(), say = (...x) => console.log(((Date.now() - t00) / 1000).toFixed(1) + ' s', ...x);
const adb = (...a) => execFileSync(process.env.ADB || 'adb', a, { timeout: 90000, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }), sh = c => adb('shell', c).replace(/\r/g, ''), pause = ms => new Promise(r => setTimeout(r, ms));
const until = async (what, f, n = 60) => { let last; for (let i = 0; i < n; i++) { try { const x = await f(); if (x) return x; } catch (e) { last = e.message; } await pause(500); } throw new Error('nedočkal jsem se: ' + what + (last ? ' (' + last.slice(0, 200) + ')' : '')); };
const [base, token] = pc.trim().split('#'), api = async (p, b) => { const r = await fetch(base + 'api/' + p, { method: b ? 'POST' : 'GET', headers: { 'X-Token': token }, body: b && JSON.stringify(b) }), j = await r.json(); if (!r.ok) throw new Error(j.error); return j; };
let ws, no = 0; const wait = new Map();
const ev = x => new Promise((ok, bad) => { const id = ++no; wait.set(id, ok); setTimeout(() => { if (wait.delete(id)) bad(new Error('stránka neodpovídá')); }, 15000); ws.send(JSON.stringify({ id, method: 'Runtime.evaluate', params: { expression: `(async () => { ${x} })()`, awaitPromise: true, returnByValue: true } })); })
  .then(m => { if (m.result?.exceptionDetails) throw new Error(m.result.exceptionDetails.exception?.description || 'chyba stránky'); return m.result?.result?.value; });
const page = () => until('stránka aplikace', async () => {
  const pid = sh('pidof ' + P).trim(); if (!pid) return; adb('forward', 'tcp:9333', 'localabstract:webview_devtools_remote_' + pid);
  const t = (await (await fetch('http://127.0.0.1:9333/json')).json()).find(x => x.url.startsWith('http://127.0.0.1')); if (!t) return;
  ws?.close(); ws = new WebSocket(t.webSocketDebuggerUrl); ws.onmessage = m => { const j = JSON.parse(m.data); if (wait.has(j.id)) { wait.get(j.id)(j); wait.delete(j.id); } else if (j.method === 'Runtime.exceptionThrown') errs.push('stránka: ' + (j.params.exceptionDetails.exception?.description || j.params.exceptionDetails.text)); };
  await new Promise((ok, bad) => { ws.onopen = ok; ws.onerror = () => bad(new Error('ladění')); }); ws.send(JSON.stringify({ id: ++no, method: 'Runtime.enable' })); return ev('return !!state');
});
const has = (sel, text = '') => until('na stránce ' + sel + ' ' + text, () => ev(`return [...document.querySelectorAll(${JSON.stringify(sel)})].some(x => x.innerText.includes(${JSON.stringify(text)}))`));
const click = async sel => { await has(sel); await ev(`document.querySelector(${JSON.stringify(sel)}).click()`); }, fill = (sel, v) => ev(`const x = document.querySelector(${JSON.stringify(sel)}); x.value = ${JSON.stringify(v)}; x.dispatchEvent(new Event('input', { bubbles: true }))`);
const tapLast = async cls => { sh('uiautomator dump /data/local/tmp/u.xml'); const x = [...sh('cat /data/local/tmp/u.xml').matchAll(/<node [^>]*>/g)].map(m => m[0]).filter(n => n.includes(`class="${cls}"`) && n.includes('enabled="true"')).pop(); const b = x.match(/bounds="\[(\d+),(\d+)\]\[(\d+),(\d+)\]"/).slice(1).map(Number); sh(`input tap ${(b[0] + b[2]) >> 1} ${(b[1] + b[3]) >> 1}`); };
const install = async apk => { adb('install', '-r', apk); sh(`appops set ${P} MANAGE_EXTERNAL_STORAGE allow; pm grant ${P} android.permission.POST_NOTIFICATIONS; am start -W -n ${P}/.MainActivity`); await until('úvod', async () => { await tapLast('android.widget.Button'); await pause(700); return sh(`dumpsys activity services ${P}`).includes('SyncService'); }, 20); await page(); };
const shot = n => { if (process.env.SNIMKY) fs.writeFileSync(path.join(process.env.SNIMKY, n + '.png'), execFileSync(process.env.ADB || 'adb', ['exec-out', 'screencap', '-p'], { maxBuffer: 3e7 })); };
const over = async k => { const w = await ev('return document.documentElement.scrollWidth - innerWidth'); if (w > 0) errs.push('přetéká ' + k + ' o ' + w); };
(async () => {
  if (sh('pm list packages ' + P).includes(P)) adb('uninstall', P); if (sh('ls /sdcard/').includes('Sync OtuTom')) throw new Error('v emulátoru zůstala složka Sync OtuTom z dřívějška, napřed ji prohlédni');
  sh('logcat -c'); await install(apk1); say('první balíček běží:', sh(`dumpsys package ${P} | grep versionName`).trim()); const id = await ev('return state.id');
  const { text } = await api('code', {}); await ev(`window.onLink(${JSON.stringify(text)})`); await until('spárování', async () => (await api('state')).peers[0]?.conns.length); say('spárováno');
  const pcId = (await api('state')).id; fs.writeFileSync(path.join(dir, 'a.txt'), 'a'); await api('folder/add', { folder: { path: dir, name: 'Zkouška', peers: [id] } });
  await until('nabídka složky', () => ev('return state.offers.length')); await ev(`await api('folder/add', { folder: { id: state.offers[0].id, name: 'Zkouška', path: '/storage/emulated/0/Zkouska', peers: ['${pcId}'] } })`);
  await until('první soubor', () => sh('cat /sdcard/Zkouska/a.txt') === 'a'); say('složka funguje');
  await click('#nset'); await click('#s_zal'); await has('#bZSave'); await fill('#zNew', heslo); await fill('#zNew2', heslo); await click('#bZSave'); await has('#zSaved'); await over('uložená záloha'); shot('1-ulozeno');
  const file = await ev('return zal.saved.path'); say('uloženo:', file); adb('uninstall', P); if (!sh(`ls -l "${file}"`).includes('sotzaloha')) errs.push('záloha nepřežila odinstalaci'); if (sh('cat /sdcard/Zkouska/a.txt') !== 'a') errs.push('soubory nepřežily odinstalaci');
  await until('počítač ví, že telefon zmizel', async () => !(await api('state')).peers[0].conns.length); fs.writeFileSync(path.join(dir, 'mezitím.txt'), 'm'); sh('echo -n t > /sdcard/Zkouska/telefon.txt');
  await install(apk2); say('druhý balíček běží'); const nid = await ev('return state.id'); if (nid === id) errs.push('nová instalace má starý klíč ještě před obnovou'); await has('#zFound'); await over('nabídka zálohy'); shot('2-nabidka');
  await ev(`document.querySelector('#zFound button, #zFound .r')?.click()`); await pause(500); if (!await ev(`return !!document.querySelector('#zOpen')`)) await click('.zf');
  await fill('#zOpen', heslo); await click('#bZOpen'); await has('#zInfo'); await over('přehled'); shot('3-prehled'); await click('#bZGo'); const t0 = Date.now(); await pause(1500);
  await until('stejné zařízení po obnově', async () => { await page(); return await ev('return state.id') === id; }); say('po obnově znovu běží za', Date.now() - t0, 'ms'); shot('4-obnoveno');
  await until('spojení bez párování', async () => (await api('state')).peers[0].conns.length, 100); say('spojeno bez párování, zařízení v počítači:', (await api('state')).peers.length);
  await until('soubor z počítače', () => sh('cat "/sdcard/Zkouska/mezitím.txt"') === 'm', 100); await until('soubor z telefonu', () => fs.readFileSync(path.join(dir, 'telefon.txt'), 'utf8') === 't', 100);
  if (fs.readFileSync(path.join(dir, 'a.txt'), 'utf8') !== 'a' || sh('cat /sdcard/Zkouska/a.txt') !== 'a') errs.push('po obnově chybí původní soubor'); if (await ev('return state.unplaced.length')) errs.push('složka na stejném telefonu chce potvrdit místo');
  const bad = sh('logcat -d -b crash').split('\n').filter(l => l.includes(P)); if (bad.length) errs.push('pád: ' + bad.slice(0, 5).join(' | '));
  say('chyby:', errs); process.exit(errs.length ? 1 : 0);
})().catch(e => { console.log('CHYBA', e.message, errs); try { shot('chyba'); console.log(sh('logcat -d -b crash | tail -20')); } catch (x) {} process.exit(1); });
