#!/usr/bin/env python3
"""Sestaví sync.otutom.com. Použití: stavba.py <složka s instalačkami> <kam>
Instalačky: jeden .apk a sync-otutom-windows-amd64.exe, -linux-amd64, -linux-arm64. Verze se bere z názvu .apk
(„Sync OtuTom (2026-12-25 13.30 abc1234).apk“) a musí být i uvnitř ostatních programů. Adresu veřejného kódu dává proměnná REPO."""
import base64, glob, hashlib, html, json, os, re, shutil, subprocess, sys, tempfile
D = os.path.dirname(os.path.abspath(__file__))
ZDROJ, KAM = sys.argv[1:3]
WEB = 'https://sync.otutom.com'
REPO = os.environ.get('REPO', '')
PODPIS = 'a44aad563b16805178f3d1e67bf35b6db93a96b2d009a480dbd543ee653b13c8'
JAZYKY = [(k, n) for k, n in (('en', 'English'), ('cs', 'Čeština'), ('de', 'Deutsch'), ('es', 'Español'), ('pl', 'Polski')) if os.path.exists(f'{D}/texty/{k}.json')]
e = html.escape
cesta = lambda k: '/' if k == 'en' else f'/{k}/'

apk, = glob.glob(f'{ZDROJ}/*.apk')
verze = re.search(r'\((\d{4}-\d\d-\d\d \d\d\.\d\d [0-9a-f]{7})\)', os.path.basename(apk)).group(1)
usek = verze.replace(' ', '-')
shutil.copytree(f'{D}/pevne', KAM, dirs_exist_ok=True)
shutil.copy(f'{D}/../instalace.sh', KAM)
os.makedirs(f'{KAM}/stahnout', exist_ok=True)
soubory = {}
for s, z, pripona in (('and', apk, '.apk'), ('win', f'{ZDROJ}/sync-otutom-windows-amd64.exe', '.exe'),
                      ('lin', f'{ZDROJ}/sync-otutom-linux-amd64', '-amd64.linux'), ('arm', f'{ZDROJ}/sync-otutom-linux-arm64', '-arm64.linux')):
    data = open(z, 'rb').read()
    if s != 'and' and verze.encode() not in data:
        sys.exit(f'{z} je z jiné verze než {verze}')
    jmeno = f'Sync-OtuTom-{usek}{pripona}'
    open(f'{KAM}/stahnout/{jmeno}', 'wb').write(data)
    soubory[s] = {'soubor': f'/stahnout/{jmeno}', 'velikost': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
# Podepsaný seznam: aplikace si instalačky předávají i mezi sebou a věří jen tomuhle podpisu. Text musí sedět s release.signed() v internal/node/release.go.
text = f'sync-otutom\n{verze}\n' + ''.join(f"{s} {soubory[s]['velikost']} {soubory[s]['sha256']}\n" for s in sorted(soubory))
with tempfile.NamedTemporaryFile() as f:
    f.write(text.encode()); f.flush()
    podpis = subprocess.run(['openssl', 'pkeyutl', '-sign', '-rawin', '-inkey', os.path.expanduser(os.environ.get('KLIC', '~/.android/syncotutom-release/vydani.pem')), '-in', f.name], check=True, capture_output=True).stdout
json.dump({'verze': verze, 'soubory': soubory, 'podpis': base64.b64encode(podpis).decode()}, open(f'{KAM}/verze.json', 'w'), indent=1)

CSS = """
:root{--bg:#eef3f9;--card:#fff;--fg:#14202e;--dim:#51606f;--line:#cfdae6;--acc:#0b63ce;--on:#fff;--soft:#d9e7f8;--warn:#fff3d6;--warnl:#e6c873}
@media (prefers-color-scheme:dark){:root{--bg:#111820;--card:#1a232e;--fg:#e7edf4;--dim:#a2b0be;--line:#2e3b49;--acc:#76b3ff;--on:#0c1722;--soft:#1f3350;--warn:#332b16;--warnl:#6b5a28}}
*{box-sizing:border-box}html{scroll-behavior:smooth;-webkit-text-size-adjust:100%}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.6 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
a{color:var(--acc)}a:focus-visible,summary:focus-visible{outline:3px solid var(--acc);outline-offset:3px;border-radius:6px}
.w{max-width:1040px;margin:0 auto;padding:0 20px}
.top{display:flex;align-items:center;gap:10px;padding-top:18px;padding-bottom:18px;font-weight:650;font-size:18px}
.top a{display:flex;align-items:center;gap:10px;color:inherit;text-decoration:none}.top img{width:32px;height:32px}
.hero{display:grid;gap:28px;padding-top:20px;padding-bottom:44px}
h1{font-size:clamp(32px,6.4vw,54px);line-height:1.1;letter-spacing:-.025em;margin:0 0 16px;text-wrap:balance}
h2{font-size:clamp(24px,3.6vw,32px);line-height:1.2;letter-spacing:-.015em;margin:0 0 20px}
h3{font-size:18px;line-height:1.35;margin:0 0 4px}p{margin:0 0 12px}
.lead{font-size:19px;max-width:34em}.dim{color:var(--dim)}
.btn{display:inline-flex;align-items:center;min-height:50px;padding:10px 22px;border-radius:12px;background:var(--acc);color:var(--on);font-weight:650;text-decoration:none}
.btn:hover{filter:brightness(1.08)}
.hero svg{width:100%;height:auto;display:block}
section{padding:44px 0}section.on{background:var(--card);border-block:1px solid var(--line)}
ol.k{list-style:none;counter-reset:k;margin:0;padding:0;display:grid;gap:22px}
ol.k li{counter-increment:k;position:relative;padding-left:54px}
ol.k li:before{content:counter(k);position:absolute;left:0;top:0;width:38px;height:38px;border-radius:50%;background:var(--soft);color:var(--acc);font-weight:700;display:grid;place-items:center}
ol.k p,.f p{margin:0;color:var(--dim)}
.f{display:grid;gap:24px 40px}
.d{display:grid;gap:14px}.d article{background:var(--card);border:1px solid var(--line);border-radius:14px;padding:18px;display:flex;flex-direction:column;gap:8px;min-width:0}
.d p{margin:0}.d .btn{align-self:start;margin:4px 0}
.note{background:var(--warn);border:1px solid var(--warnl);border-radius:12px;padding:12px 16px}
code{font:14px/1.5 ui-monospace,Consolas,monospace;overflow-wrap:anywhere}
pre{background:var(--card);border:1px solid var(--line);border-radius:10px;padding:12px;overflow-x:auto;margin:0 0 12px}
details{border-bottom:1px solid var(--line)}summary{cursor:pointer;padding:14px 0;font-weight:650;min-height:48px}details p{color:var(--dim);max-width:44em}
article details{border:0}article summary{padding:8px 0;font-weight:500;color:var(--dim)}
footer{padding:32px 0 48px;border-top:1px solid var(--line)}footer ul{list-style:none;display:flex;flex-wrap:wrap;gap:4px 18px;padding:0;margin:0 0 12px}
footer li a{display:inline-block;padding:9px 0}[aria-current]{font-weight:700;color:inherit;text-decoration:none}
@media (min-width:760px){.hero{grid-template-columns:1.05fr 1fr;align-items:center;padding-top:36px;padding-bottom:64px}ol.k{grid-template-columns:repeat(3,1fr)}ol.k li{padding:52px 0 0}.f,.d{grid-template-columns:1fr 1fr}section{padding:60px 0}}
@media (prefers-reduced-motion:no-preference){.jde{stroke-dasharray:2 11;animation:jde 1.4s linear infinite}@keyframes jde{to{stroke-dashoffset:-26}}}
""".strip()

def obrazek(t):
    slozka = lambda x, y, m: f'<g transform="translate({x} {y}) scale({m})"><path d="M0 8a5 5 0 0 1 5-5h13l6 7h27a5 5 0 0 1 5 5v25a5 5 0 0 1-5 5H5a5 5 0 0 1-5-5z" fill="var(--acc)"/><path d="M0 18h56v22a5 5 0 0 1-5 5H5a5 5 0 0 1-5-5z" fill="var(--on)" fill-opacity=".22"/></g>'
    st = 'fill="var(--card)" stroke="var(--fg)" stroke-width="3"'
    return f"""<svg viewBox="0 0 480 340" role="img" aria-label="{e(t['fig'])}">
<g fill="none" stroke="var(--acc)" stroke-width="4" stroke-linecap="round"><path class="jde" d="M108 196C112 120 150 84 196 82"/><path class="jde" d="M400 130C420 160 420 180 408 206"/><path class="jde" d="M312 292C250 322 180 318 124 292"/></g>
<rect x="196" y="22" width="204" height="126" rx="10" {st}/><path d="M176 166h244l-12-18H188z" {st} stroke-linejoin="round"/>{slozka(264, 48, 1.2)}<text x="298" y="128" text-anchor="middle" font-size="15" fill="var(--fg)">{e(t['folder'])}</text>
<rect x="32" y="196" width="92" height="126" rx="14" {st}/>{slozka(55, 226, .82)}<text x="78" y="288" text-anchor="middle" font-size="14" fill="var(--fg)">{e(t['folder'])}</text>
<rect x="312" y="206" width="146" height="108" rx="12" {st}/>{slozka(356, 226, 1)}<text x="385" y="294" text-anchor="middle" font-size="14" fill="var(--fg)">{e(t['folder'])}</text></svg>"""

def stranka(k, t, telo, titul, rob=''):
    alt = '' if rob else ''.join(f'<link rel="alternate" hreflang="{x}" href="{WEB}{cesta(x)}">\n' for x, _ in JAZYKY) + f'<link rel="alternate" hreflang="x-default" href="{WEB}/">\n<link rel="canonical" href="{WEB}{cesta(k)}">\n'
    jaz = ''.join(f'<li><a href="{cesta(x)}" hreflang="{x}" lang="{x}"{" aria-current=page" if x == k and not rob else ""}>{n}</a></li>' for x, n in JAZYKY)
    ld = json.dumps({'@context': 'https://schema.org', '@type': 'SoftwareApplication', 'name': 'Sync OtuTom', 'description': t['desc'], 'url': WEB + cesta(k), 'applicationCategory': 'UtilitiesApplication',
                     'operatingSystem': 'Android 11+, Windows 10+, Linux', 'softwareVersion': verze, 'offers': {'@type': 'Offer', 'price': '0', 'priceCurrency': 'EUR'},
                     'author': {'@type': 'Organization', 'name': 'OtuTom', 'url': 'https://otutom.com/'}, 'license': 'https://www.apache.org/licenses/LICENSE-2.0'}, ensure_ascii=False)
    return f"""<!DOCTYPE html>
<html lang="{k}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{e(titul)}</title>
{rob or f'<meta name="description" content="{e(t["desc"])}">'}
{alt}<meta property="og:title" content="{e(titul)}"><meta property="og:description" content="{e(t['desc'])}"><meta property="og:type" content="website"><meta property="og:url" content="{WEB}{cesta(k)}">
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<style>{CSS}</style>
{'' if rob else f'<script type="application/ld+json">{ld}</script>'}
</head>
<body>
<header class="w top"><a href="{cesta(k)}"><img src="/favicon.svg" alt="" width="32" height="32">Sync OtuTom</a></header>
<main>{telo}</main>
<footer><div class="w"><ul aria-label="{e(t['lang'])}">{jaz}</ul><p class="dim"><a href="https://otutom.com/">{e(t['foot'])}</a></p></div></footer>
<script src="https://admin.otutom.com/oznameni.js" defer></script>
</body>
</html>
"""

def uvod(k, t):
    mb = lambda n: f'{n / 1e6:.1f}'.replace('.', '.' if k == 'en' else ',') + ' MB'
    def karta(s):
        x = soubory[s]
        pozn = e(t['lin_n' if s == 'arm' else s + '_n']).replace('{volba}', '<code>-instalovat</code>')
        return f"""<article><h3>{e(t[s])}</h3><p class="dim">{e(t[s + '_d'])} · {mb(x['velikost'])}</p><a class="btn" href="{x['soubor']}" download>{e(t['get'].replace('{system}', t[s]))}</a><p>{pozn}</p>
<details><summary>{e(t['sha'])}</summary><code>{x['sha256']}</code></details></article>"""
    kod = f'<section class="on"><div class="w"><h2>{e(t["open_h"])}</h2><p>{e(t["open_t"])}</p><p><a class="btn" href="{e(REPO)}">{e(t["open_a"])}</a></p></div></section>' if REPO else ''
    return f"""
<div class="w hero"><div><h1>{e(t['h1'])}</h1><p class="lead">{e(t['lead'])}</p><p><a class="btn" href="#stahnout">{e(t['cta'])}</a></p><p class="dim">{e(t['free'])}</p></div>{obrazek(t)}</div>
<section><div class="w"><h2>{e(t['why_h'])}</h2><div class="f">{''.join(f'<div><h3>{e(t[f"w{i}_h"])}</h3><p>{e(t[f"w{i}"])}</p></div>' for i in range(1, 5))}</div></div></section>
<section class="on"><div class="w"><h2>{e(t['how_h'])}</h2><ol class="k">{''.join(f'<li><h3>{e(t[f"how{i}_h"])}</h3><p>{e(t[f"how{i}"])}</p></li>' for i in (1, 2, 3))}</ol></div></section>
<section><div class="w"><h2>{e(t['feat_h'])}</h2><div class="f">{''.join(f'<div><h3>{e(t[f"f{i}_h"])}</h3><p>{e(t[f"f{i}"])}</p></div>' for i in range(1, 11))}</div></div></section>
<section class="on" id="stahnout"><div class="w"><h2>{e(t['dl_h'])}</h2><p class="note">{e(t['dl_test'])}</p><p class="dim">{e(t['dl_ver'].replace('{verze}', verze))}</p>
<div class="d">{''.join(map(karta, ('and', 'win', 'lin', 'arm')))}</div>
<details><summary>{e(t['sha_h'])}</summary><p>{e(t['sha_t'])}</p><pre><code>certutil -hashfile Sync-OtuTom-{usek}.exe SHA256
sha256sum Sync-OtuTom-{usek}-amd64.linux</code></pre><p>{e(t['sig_t'])}</p><p><code>{PODPIS}</code></p></details></div></section>
{kod}<section><div class="w"><h2>{e(t['faq_h'])}</h2>{''.join(f'<details><summary>{e(t[f"q{i}"])}</summary><p>{e(t[f"a{i}"])}</p></details>' for i in range(1, 6))}</div></section>"""

for k, _ in JAZYKY:
    t = json.load(open(f'{D}/texty/{k}.json'))
    os.makedirs(KAM + cesta(k), exist_ok=True)
    open(f'{KAM}{cesta(k)}index.html', 'w').write(stranka(k, t, uvod(k, t), t['title']))
    if k == 'en':
        open(f'{KAM}/404.html', 'w').write(stranka(k, t, f'<div class="w hero"><div><h1>{e(t["nf"])}</h1><p><a class="btn" href="/">{e(t["nf_a"])}</a></p></div></div>', t['nf'], '<meta name="robots" content="noindex">'))
den = verze[:10]
open(f'{KAM}/sitemap.xml', 'w').write('<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n' + ''.join(f'<url><loc>{WEB}{cesta(k)}</loc><lastmod>{den}</lastmod></url>\n' for k, _ in JAZYKY) + '</urlset>\n')
print(verze, 'jazyky', *[k for k, _ in JAZYKY], 'kód', REPO or 'zatím ne')
