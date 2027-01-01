// Obrázky aplikace pro web s ukázkovými daty: node web/snimky.cjs <kam> cs en …
// Kreslí skutečnou stránku aplikace. Jména bere z web/texty/<kód>.json, texty rozhraní z jazyky/<kód>.json (bez něj anglicky).
// Jazyk, kterému se od minula nic nezměnilo (stránka, texty, tenhle skript, prohlížeč), se bere z mezipaměti; ukládá se jen bezchybný.
const fs = require('fs'), path = require('path'), H = process.env.HOME;
const { chromium } = require(process.env.PLAYWRIGHT || H + '/.cache/sync-otutom-sestaveni/pw/node_modules/playwright');
const [kam, ...jazyky] = process.argv.slice(2), D = __dirname, J = p => JSON.parse(fs.readFileSync(p, 'utf8'));
const page = fs.readFileSync(D + '/../internal/api/web/index.html', 'utf8'), MB = 1e6;
const PLAY = process.env.PLAY, [W, V, S] = { telefon: [360, 640, 3], tablet: [720, 1280, 2] }[PLAY] || [390, 690, 2]; // PLAY=telefon|tablet: PNG 9:16 pro Obchod Play, jen světlé, bez mezipaměti
const T0 = Date.parse('2026-08-14T10:00:00Z');
function stav(t) {
  const ids = ['pc', 'srv', 'tab'], nm = [t.demo_pc, t.demo_srv, t.demo_tab];
  const f = (id, name, x) => ({ id, name, path: '/storage/emulated/0/' + name, mode: '', ignore: [], peers: ['pc', 'srv'], state: 'hotovo', guard: 0, allBytes: 4e9, leftBytes: 0, left: 0, rate: 0, current: [], remote: {}, hashed: 0, problems: [], problemCount: 0, ...x });
  return { name: t.demo_me, received: '/Download', keep: 30, switches: { lan: true, tailscale: true, internet: true }, internet: { allowed: true }, update: { mine: '2026-12-28 22.27 a', auto: true, checked: true },
    peers: ids.map((id, i) => ({ id, name: nm[i], short: id, state: '', ver: '', upd: 'nejnovejsi', why: '', addrs: [{ host: '192.168.1.' + (20 + i), port: 1, source: '' }], conns: i < 2 ? [{ best: true, kind: i ? 'Tailscale' : 'LAN', addr: '' }] : [] })),
    folders: [f('photos', t.demo_photos, { state: 'prenasim', allBytes: 5200 * MB, leftBytes: 1300 * MB, left: 312, rate: 38 * MB, current: [{ path: 'IMG_2041.jpg' }] }), f('docs', t.demo_docs, { guard: 214 }), f('music', t.demo_music, {}), f('recipes', t.demo_recipes, {}), f('books', t.demo_books, {})],
    servers: [{ id: 's', folder: 'photos', type: 'smb', addr: '192.168.1.40', path: 'photos', state: 'hotovo', last: T0, current: [], problems: [] }], far: [{ id: 'r', name: t.demo_srv, addr: '192.168.1.21:28482' }], backup: { dir: '' },
    offers: [], nearby: [], transfers: [], networks: [t.demo_wifi], limits: { networks: [], charging: true }, power: true, log: { dir: '/Logs', days: 7 }, access: { on: false }, bluetooth: { max: 20 } };
}
(async () => {
  const chrom = fs.globSync(H + '/.cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell')[0], b = await chromium.launch({ executablePath: chrom });
  const sklad = H + '/.cache/sync-otutom-sestaveni/obr-sklad', skript = fs.readFileSync(__filename, 'utf8'); let zle = 0, zeSkladu = 0; fs.mkdirSync(kam, { recursive: true });
  const fronta = [...jazyky]; // nejvýš 3 jazyky najednou, ať to stroj nezahltí
  await Promise.all([1, 2, 3].map(async () => { const pr = await b.newPage(); for (let k; k = fronta.shift();) {
    const t = J(`${D}/texty/${k}.json`), pk = `${D}/../jazyky/${k}.json`, lang = { code: k, texts: fs.existsSync(pk) ? J(pk).texty : undefined };
    if (k !== 'cs' && k !== 'en' && !lang.texts) lang.code = 'en';
    const html = page.replace(/\/\*JAZYK\*\/.*?\/\*KONEC\*\//, () => JSON.stringify(lang)), st = stav(t);
    const otisk = require('crypto').createHash('sha256').update(JSON.stringify([chrom, skript, html, t])).digest('hex').slice(0, 24), ulozene = `${sklad}/${k}-${otisk}`, me = [];
    if (!PLAY && fs.existsSync(ulozene)) { fs.cpSync(ulozene, kam, { recursive: true }); zeSkladu++; continue; }
    let vada = 0;
    const gone = { count: 214, bytes: 640 * MB, files: [], top: [{ path: t.demo_trip, count: 168, bytes: 590 * MB }, { path: t.demo_family, count: 46, bytes: 50 * MB }], kinds: { foto: 168, dokument: 46 }, from: T0 - 60 * 864e5, to: T0 };
    for (const barva of PLAY ? ['light'] : ['light', 'dark']) {
      const c = await b.newContext({ colorScheme: barva, viewport: { width: W, height: V }, deviceScaleFactor: S }), p = await c.newPage();
      p.on('pageerror', e => { zle++; vada++; console.log(k, 'CHYBA', e.message); });
      await p.route('**/*', r => { const u = r.request().url(); return u.includes('/api/') ? r.fulfill({ json: u.endsWith('state') ? st : u.endsWith('gone') ? gone : {} }) : r.fulfill({ contentType: 'text/html', body: html }); });
      await p.goto('http://localhost/#t'); await p.waitForSelector('#folders .r');
      const foto = async n => { await p.waitForTimeout(250);
        const o = await p.evaluate(() => [document.documentElement.scrollWidth - innerWidth, /undefined|\[object|\bNaN\b|\bnull\b/.test(document.querySelector('main').innerText)]); if (o[0] > 0 || o[1]) { zle++; vada++; console.log(k, n, 'přetéká nebo divný text', o); }
        if (PLAY) { await p.screenshot({ path: `${kam}/${k}-${PLAY}-${n}.png` }); return; }
        const png = (await p.screenshot()).toString('base64');
        const w = await pr.evaluate(async d => { const i = new Image(); i.src = 'data:image/png;base64,' + d; await i.decode(); const c = document.createElement('canvas'); c.width = i.width; c.height = i.height; c.getContext('2d').drawImage(i, 0, 0); return c.toDataURL('image/webp', .86); }, png);
        const jm = `${k}-${n}${barva === 'dark' ? '-tma' : ''}.webp`; me.push(jm); fs.writeFileSync(`${kam}/${jm}`, Buffer.from(w.split(',')[1], 'base64')); };
      await foto('1');
      await p.evaluate(() => go('dev')); await foto('3');
      await p.evaluate(() => { go('set'); go('st', 'kdy'); }); await foto('4');
      st.folders[1].state = 'rozhodnout'; await p.evaluate(async () => { await refresh(); go('home'); go('fd', 'docs'); }); await p.waitForSelector('.goneSum'); await foto('2'); st.folders[1].state = 'hotovo';
      await c.close();
    }
    if (!vada && !PLAY) { const d = `${ulozene}.${process.pid}`; fs.mkdirSync(d, { recursive: true }); for (const jm of me) fs.copyFileSync(`${kam}/${jm}`, `${d}/${jm}`); fs.renameSync(d, ulozene); }
  } }));
  await b.close(); console.log('obrázky', jazyky.join(' '), 'ze skladu', zeSkladu, 'vadných', zle); process.exit(zle ? 1 : 0);
})().catch(e => { console.log(e); process.exit(1); });
