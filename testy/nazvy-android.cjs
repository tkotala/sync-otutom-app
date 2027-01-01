// Soubory, jejichž název telefon nedovolí: nezdrží složku, jdou vynechat, přejmenovat i smazat všude, i když má počítač starší verzi nebo je vypnutý.
// node nazvy-android.cjs <adresa rozhraní počítače> <složka na počítači> <aplikace.apk>; emulátor jako u zaloha-android.cjs
const fs = require('fs'), path = require('path'), [, dir, apk] = process.argv.slice(2);
const { P, errs, say, adb, sh, until, api, ev, page, has, click, install, shot, over } = require('./android.cjs');
const ok = (c, t) => { say(c ? 'ok' : 'VADA', t); if (!c) errs.push(t); }, files = () => fs.readdirSync(dir).filter(x => x[0] !== '.').sort();
const stop = async on => api('limits', { limits: { ...(await api('state')).limits, paused: on } });
(async () => {
  if (sh('pm list packages ' + P).includes(P)) adb('uninstall', P); if (sh('ls /sdcard/').includes('Nazvy')) throw new Error('v emulátoru zůstala složka Nazvy, napřed ji prohlédni');
  sh('logcat -c'); await install(apk); const id = await ev('return state.id'); await ev(`window.confirm = t => { window.dotaz = t; return true; }`);
  const { text } = await api('code', {}); await ev(`window.onLink(${JSON.stringify(text)})`); await until('spárování', async () => (await api('state')).peers[0]?.conns.length);
  for (const [n, c] of [['a.txt', 'a'], ['co?.txt', 'otaznik'], ['a:b.txt', 'dvojtecka'], ['x*y.bin', Buffer.alloc(30e6, 7)], ['prazdny|.txt', '']]) fs.writeFileSync(path.join(dir, n), c);
  const pcId = (await api('state')).id; await api('folder/add', { folder: { path: dir, name: 'Názvy', peers: [id] } }); await until('nabídka složky', () => ev('return state.offers.length'));
  await ev(`await api('folder/add', { folder: { id: state.offers[0].id, name: 'Názvy', path: '/storage/emulated/0/Nazvy', peers: ['${pcId}'] } })`);
  const f = () => ev('const f = state.folders[0]; return f && { state: f.state, n: f.stuckCount || 0, l: f.stuck, left: f.leftBytes, p: f.problemCount, id: f.id }');
  const s = await until('složka hotová se čtyřmi soubory k rozhodnutí', async () => { const x = await f(); return x?.state === 'hotovo' && x.n === 4 && x; }, 80).catch(async e => { say(JSON.stringify(await f())); throw e; });
  ok(sh('cat /sdcard/Nazvy/a.txt') === 'a', 'ostatní soubor došel'); ok(s.l.find(x => x.path === 'x*y.bin')?.bytes === 30e6 && !s.left, 'pravá velikost, nic nezbývá'); say(s.l.map(x => x.path + ' → ' + x.to + ': ' + x.why).join('; '));
  await ev(`go('home')`); await has('#folders', '4 '); shot('n1-seznam'); await ev(`go('fd', state.folders[0].id)`); await has('#bStuck'); await over('složka'); shot('n2-slozka'); await click('#bStuck'); await has('#skRename'); await over('rozhodnutí'); shot('n3-rozhodnuti');
  const pick = (act, n) => ev(`await api('folder/stuck', { id: state.folders[0].id, act: '${act}', paths: ${JSON.stringify(n)} })`);
  await pick('vynechat', ['x*y.bin']); await pick('prejmenovat', ['co?.txt']); await until('přejmenováno i v počítači', () => files().includes('co_.txt') && !files().includes('co?.txt'), 80);
  ok(fs.readFileSync(path.join(dir, 'co_.txt'), 'utf8') === 'otaznik' && sh('cat /sdcard/Nazvy/co_.txt') === 'otaznik', 'přejmenovaný má svůj obsah na obou'); ok(files().includes('x*y.bin'), 'vynechaný v počítači zůstal');
  await stop(true); await pick('smazat', ['a:b.txt']); await until('čeká na počítač', async () => (await f()).l.some(x => x.path === 'a:b.txt' && x.wait)); ok(files().includes('a:b.txt'), 'pozastavený počítač zatím nesmazal');
  await ev(`go('home'); go('fd', state.folders[0].id)`); shot('n4-ceka'); sh('am force-stop ' + P); sh(`am start -W -n ${P}/.MainActivity`); await page();
  await until('volby přežily restart', async () => { const x = await f(); return x?.n === 1 && x.l.some(y => y.act === 'vynechat') && x.l.some(y => y.path === 'a:b.txt' && y.wait); }); say('volby přežily restart');
  await stop(false); await until('smazáno v počítači', () => !files().includes('a:b.txt'), 80); const trash = fs.readdirSync(dir, { recursive: true }).filter(x => x.includes('a:b')); ok(trash.length, 'smazaný je v koši: ' + trash);
  await until('čekání skončilo', async () => !(await f()).l.some(x => x.wait)); await pick('vratit', ['x*y.bin']); await until('vrácený čeká znovu', async () => (await f()).n === 2);
  say('počítač na konci:', files().join(', '), '| telefon:', sh('ls /sdcard/Nazvy').trim().split('\n').join(', ')); ok(files().length === 4, 'v počítači nic nechybí');
  const bad = sh('logcat -d -b crash').split('\n').filter(l => l.includes(P)); if (bad.length) errs.push('pád: ' + bad.slice(0, 5).join(' | '));
  say('chyby:', errs); process.exit(errs.length ? 1 : 0);
})().catch(e => { console.log('CHYBA', e.message, errs); try { shot('n-chyba'); console.log(sh('logcat -d -b crash | tail -20')); } catch (x) {} process.exit(1); });
