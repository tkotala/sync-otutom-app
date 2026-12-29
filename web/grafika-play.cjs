// Ikona 512 a hlavní obrázek 1024×500 pro Obchod Play: node web/grafika-play.cjs <kam> cs en
const fs = require('fs'), H = process.env.HOME, [kam, ...jazyky] = process.argv.slice(2);
const { chromium } = require(process.env.PLAYWRIGHT || H + '/.cache/sync-otutom-sestaveni/pw/node_modules/playwright');
const sipky = fs.readFileSync(__dirname + '/../android/app/src/main/res/drawable/ikona.xml', 'utf8').match(/#FFFFFF" android:pathData="([^"]+)"/)[1];
// Stejná kresba jako ikona v telefonu; plocha je plná, rohy zaobluje obchod sám.
const kresba = r => `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="24" height="24" rx="${r}" fill="#0B63CE"/><path fill="#fff" d="${sipky}"/></svg>`;
const ik = 'data:image/svg+xml;base64,' + Buffer.from(kresba(0)).toString('base64'), ikO = 'data:image/svg+xml;base64,' + Buffer.from(kresba(5)).toString('base64');
(async () => {
  const b = await chromium.launch({ executablePath: fs.globSync(H + '/.cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell')[0] });
  const foto = async (w, h, html, soubor, pruhledne) => { const p = await b.newPage({ viewport: { width: w, height: h } }); await p.setContent(html); await p.waitForTimeout(150); await p.screenshot({ path: soubor, omitBackground: pruhledne }); await p.close(); };
  fs.mkdirSync(kam, { recursive: true });
  await foto(512, 512, `<style>*{margin:0}</style><img src="${ik}" width=512 height=512 style="display:block">`, kam + '/ikona-512.png', true);
  for (const k of jazyky) { const t = JSON.parse(fs.readFileSync(`${__dirname}/texty/${k}.json`, 'utf8'));
    await foto(1024, 500, `<style>*{margin:0;box-sizing:border-box}body{width:1024px;height:500px;background:#f4f1ea;color:#1d1d1b;font-family:system-ui,'Noto Sans',sans-serif;display:flex;align-items:center;gap:56px;padding:0 90px}h1{font-size:68px;letter-spacing:-1.5px}p{font-size:33px;line-height:1.3;margin-top:14px;color:#4a4945}</style><img src="${ikO}" width=230 height=230><div><h1>Sync OtuTom</h1><p>${t.h1}</p></div>`, `${kam}/hlavni-${k}-1024x500.png`); }
  await b.close();
})().catch(e => { console.log(e); process.exit(1); });
