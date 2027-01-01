// Pomůcky zkoušek v emulátoru: adb, stránka aplikace přes ladění WebView a rozhraní počítače (1. parametr skriptu). ADB, ANDROID_ADB_SERVER_PORT, SNIMKY.
const { execFileSync } = require('child_process'), fs = require('fs'), path = require('path'); const [pc] = process.argv.slice(2);
const P = 'com.otutom.sync', errs = [], t00 = Date.now(), say = (...x) => console.log(((Date.now() - t00) / 1000).toFixed(1) + ' s', ...x);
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
module.exports = { P, errs, say, adb, sh, pause, until, api, ev, page, has, click, fill, tapLast, install, shot, over };
