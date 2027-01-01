#!/usr/bin/env python3
"""Sestaví sync.otutom.com. Použití: stavba.py <složka s instalačkami> <kam>
Instalačky: jeden .apk a sync-otutom-windows-amd64.exe, -linux-amd64, -linux-arm64. Verze se bere z názvu .apk
(„Sync OtuTom (2026-12-25 13.30 abc1234).apk“) a musí být i uvnitř ostatních programů. Adresu veřejného kódu dává proměnná REPO."""
import base64, datetime, glob, hashlib, html, json, os, re, shutil, subprocess, sys, tempfile, urllib.parse
D = os.path.dirname(os.path.abspath(__file__))
ZDROJ, KAM = sys.argv[1:3]
WEB = 'https://sync.otutom.com'
REPO = os.environ.get('REPO', '')
PODPIS = 'a44aad563b16805178f3d1e67bf35b6db93a96b2d009a480dbd543ee653b13c8'
JAZYKY = [(k, n) for k, n in (('en', 'English'), ('cs', 'Čeština'), ('da', 'Dansk'), ('de', 'Deutsch'), ('es', 'Español'), ('fr', 'Français'), ('it', 'Italiano'), ('nl', 'Nederlands'),
          ('no', 'Norsk'), ('pl', 'Polski'), ('pt', 'Português'), ('ro', 'Română'), ('sk', 'Slovenčina'), ('fi', 'Suomi'), ('sv', 'Svenska')) if os.path.exists(f'{D}/texty/{k}.json') and k in os.environ.get('JAZYKY', k).split()]
e = html.escape
TURNSTILE = os.environ.get('TURNSTILE', '0x4AAAAAAFA4QCrO4rJiGOlE')  # společný widget hostingu; náhled: zkušební klíč Cloudflare
SOUKROMI = '2026-12-30'  # poslední změna zásad soukromí
OVERENO = '2026-12-28'  # kdy se naposledy ověřilo srovnání; při změně tvrzení ověřit u zdrojů znovu
ZDROJE = (('Syncthing: FAQ', 'https://docs.syncthing.net/users/faq.html'), ('Syncthing: File Versioning', 'https://docs.syncthing.net/users/versioning.html'),
          ('Syncthing: Relaying', 'https://docs.syncthing.net/users/relaying.html'), ('Syncthing: Untrusted Devices', 'https://docs.syncthing.net/users/untrusted.html'),
          ('Resilio Sync: Download', 'https://www.resilio.com/sync/download/'), ('Resilio Sync: Versioning', 'https://help.resilio.com/hc/en-us/articles/204754239-Does-Sync-support-versioning-'),
          ('Resilio Sync: Encrypted folders', 'https://help.resilio.com/hc/en-us/articles/207370466-Encrypted-folders'),
          ('Resilio Sync: Relay Server', 'https://help.resilio.com/hc/en-us/articles/204754779-What-is-a-Relay-Server'), ('Resilio Sync: Nested folders', 'https://help.resilio.com/hc/en-us/articles/205506159-Is-it-possible-to-share-a-nested-folder-separately'),
          ('Resilio Sync: SMB file shares', 'https://help.resilio.com/hc/en-us/articles/207755736-Sync-and-SMB-file-shares'), ('Resilio Sync: Licensing', 'https://help.resilio.com/hc/en-us/articles/31116248751123-Licensing-in-Resilio-Sync-3-0'))
NOVINKY = (('2027-01-01', 'n8'), ('2026-12-30', 'n7'), ('2026-12-30', 'n6'), ('2026-12-30', 'n5'), ('2026-12-29', 'n4'), ('2026-12-28', 'n3'), ('2026-12-27', 'n2'), ('2026-12-26', 'n1'))  # nejnovější první, text je v texty/<jazyk>.json
# Články k novinkám, jen anglicky; aplikace si jejich nadpisy bere z /news/feed.xml a adresu skládá z id (internal/node/news.go).
CLANKY = json.load(open(os.environ.get('AKTUALITY', f'{D}/aktuality.json')))
if [x['n'] for x in CLANKY] != [n for _, n in NOVINKY]: sys.exit('aktuality.json nesedí s NOVINKY')
for x in CLANKY:
    x['den'] = dict((n, d) for d, n in NOVINKY)[x['n']]
    if not re.fullmatch('[a-z0-9-]{1,80}', x['id']) or not 0 < len(x['title']) <= 70 or not x['popis']: sys.exit(f'{x["id"]}: špatná aktualita')
def datum(k, d):
    r, m, x = map(int, d.split('-'))
    return f'{x}. {m}. {r}' if k == 'cs' else d
cesta = lambda k, s='': ('/' if k == 'en' else f'/{k}/') + (s and s + '/')
STRANKY = ('', 'features', 'download', 'compare', 'help', 'news')  # stejné adresy ve všech jazycích
PILULKY = (*(('github',) if REPO else ()), 'contact')  # stránky mimo nabídku, v hlavičce vpravo
# TESTERI=1 zapne kartu Obchodu Play a stránku /testers/. Zapnout, AŽ když Google test schválí a odkazy fungují; do té doby se na webu nesmí objevit.
TESTERI = os.environ.get('TESTERI') == '1'
if TESTERI:
    sys.path.insert(0, f'{D}/testeri')
    import testeri
    TAPP = testeri.app('Sync OtuTom', 'com.otutom.sync')
PATICKA = ('privacy',)  # odkaz jen v patičce; na adresu vede i aplikace, neměnit

apk, = glob.glob(f'{ZDROJ}/*.apk')
verze = re.search(r'\((\d{4}-\d\d-\d\d \d\d\.\d\d [0-9a-f]{7})\)', os.path.basename(apk)).group(1)
usek = verze.replace(' ', '-')
shutil.copytree(f'{D}/pevne', KAM, dirs_exist_ok=True)
shutil.copy(f'{D}/../instalace.sh', KAM)
if os.path.isdir(f'{D}/formular'): shutil.copytree(f'{D}/formular', f'{KAM}/formular', dirs_exist_ok=True, ignore=shutil.ignore_patterns('nastaveni*.php', 'limit.json', '.gitignore', '*.md'))  # společný základ z webu Notes OtuTom, neupravovat tady
FORMJS = '/formular/formular.js?' + hashlib.sha256(open(f'{D}/formular/formular.js', 'rb').read()).hexdigest()[:8] if os.path.isdir(f'{D}/formular') else ''  # ve veřejném kódu formulář není
if TESTERI: shutil.copytree(f'{D}/testeri/tlacitka', f'{KAM}/obr/play', dirs_exist_ok=True)
os.makedirs(f'{KAM}/stahnout', exist_ok=True)
subprocess.run(['node', f'{D}/snimky.cjs', f'{KAM}/obr', *[k for k, _ in JAZYKY]], check=True)
soubory = {}
for s, z, pripona in (('and', apk, '.apk'), ('win', f'{ZDROJ}/sync-otutom-windows-amd64.exe', '.exe'),
                      ('lin', f'{ZDROJ}/sync-otutom-linux-amd64', '-amd64.linux'), ('arm', f'{ZDROJ}/sync-otutom-linux-arm64', '-arm64.linux')):
    data = open(z, 'rb').read()
    if s != 'and' and verze.encode() not in data:
        sys.exit(f'{z} je z jiné verze než {verze}')
    jmeno = f'Sync-OtuTom-{usek}{pripona}'
    open(f'{KAM}/stahnout/{jmeno}', 'wb').write(data)
    soubory[s] = {'soubor': f'/stahnout/{jmeno}', 'velikost': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
# PLAY = .aab téhle verze, až když je v Obchodu Play opravdu vydaná: verze z obchodu podle toho pozná, že se má aktualizovat. Soubor se na web nedává.
if os.environ.get('PLAY'):
    data = open(os.environ['PLAY'], 'rb').read()
    soubory['play'] = {'soubor': '', 'velikost': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
# Podepsaný seznam: aplikace si instalačky předávají i mezi sebou a věří jen tomuhle podpisu. Text musí sedět s release.signed() v internal/node/release.go.
text = f'sync-otutom\n{verze}\n' + ''.join(f"{s} {soubory[s]['velikost']} {soubory[s]['sha256']}\n" for s in sorted(soubory))
with tempfile.NamedTemporaryFile() as f:
    f.write(text.encode()); f.flush()
    podpis = subprocess.run(['openssl', 'pkeyutl', '-sign', '-rawin', '-inkey', os.path.expanduser(os.environ.get('KLIC', '~/.android/syncotutom-release/vydani.pem')), '-in', f.name], check=True, capture_output=True).stdout
json.dump({'verze': verze, 'soubory': soubory, 'podpis': base64.b64encode(podpis).decode()}, open(f'{KAM}/verze.json', 'w'), indent=1)
# podepsané překlady aplikace; Nastavení → Jazyk si z /jazyky/ stáhne jen ten vybraný
if subprocess.run([sys.executable, f'{D}/../jazyky/balicky.py', KAM, verze], stdout=subprocess.DEVNULL).returncode: sys.exit('jazykové balíčky aplikace se nepodařilo sestavit')

CSS = """
:root{--bg:#eef3f9;--card:#fff;--fg:#14202e;--dim:#51606f;--line:#cfdae6;--acc:#0b63ce;--on:#fff;--soft:#d9e7f8;--warn:#fff3d6;--warnl:#e6c873}
@media (prefers-color-scheme:dark){:root{--bg:#111820;--card:#1a232e;--fg:#e7edf4;--dim:#a2b0be;--line:#2e3b49;--acc:#76b3ff;--on:#0c1722;--soft:#1f3350;--warn:#332b16;--warnl:#6b5a28}}
*{box-sizing:border-box}html{scroll-behavior:smooth;-webkit-text-size-adjust:100%}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.6 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
a{color:var(--acc)}a:focus-visible,summary:focus-visible{outline:3px solid var(--acc);outline-offset:3px;border-radius:6px}
.w{max-width:1040px;margin:0 auto;padding:0 20px}
.top{display:flex;align-items:center;gap:10px;padding-top:18px;padding-bottom:18px;font-weight:650;font-size:18px}
.top a{display:flex;align-items:center;gap:10px;color:inherit;text-decoration:none}.top img{width:32px;height:32px}
header.top{flex-wrap:wrap;gap:6px 28px;padding-bottom:10px}nav ul{list-style:none;display:flex;flex-wrap:wrap;gap:0 20px;margin:0;padding:0}
nav li a,nav li a[aria-current]{display:block;padding:9px 0;font-size:16px;font-weight:500;border-bottom:3px solid transparent}nav li a:hover,.pil a:hover{color:var(--acc)}nav li a[aria-current]{border-color:var(--acc);font-weight:650}
nav{order:3;flex:1 0 100%}.pil{order:2;display:flex;flex-wrap:wrap;gap:8px;margin-inline-start:auto}.pil a{min-height:44px;padding:8px 16px;border:1px solid var(--line);border-radius:999px;background:var(--card);font-size:16px;font-weight:600}.pil a[aria-current]{border-color:var(--acc);color:var(--acc)}
.tl{display:flex;flex-wrap:wrap;gap:12px;margin:20px 0 0}.btn.dr{background:none;color:var(--acc);box-shadow:inset 0 0 0 2px var(--acc)}
.formular{display:flex;flex-direction:column;gap:6px;margin-bottom:24px}.formular label{font-weight:650;margin-top:12px}.formular p{margin:0}.formular select,.formular textarea,.formular input{font:inherit;color:inherit;background:var(--bg);width:100%;min-height:50px;padding:11px 14px;border:1px solid var(--dim);border-radius:12px}.formular textarea{resize:vertical}.formular :focus-visible{outline:3px solid var(--acc);outline-offset:1px}
.cf-turnstile{margin:16px 0 8px;min-height:65px}.formular .btn{align-self:flex-start;border:0;font:inherit;font-weight:650;cursor:pointer}.formular .btn:disabled{opacity:.6;cursor:wait}.formular .dobre,.formular .spatne{padding:12px 16px;border-radius:12px;background:var(--soft)}.formular .spatne{background:var(--warn);border:1px solid var(--warnl)}
h1.s{font-size:clamp(30px,5vw,42px);margin:0}.uv{padding-top:32px;padding-bottom:32px}.uv .lead{margin:14px 0 0}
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
section{scroll-margin-top:12px}
.obr{display:flex;gap:18px;overflow-x:auto;scroll-snap-type:x proximity;margin:0 -20px;padding:4px 20px 14px}
.obr figure{flex:0 0 min(270px,74vw);margin:0;scroll-snap-align:center}.obr img{display:block;width:100%;height:auto;border:1px solid var(--line);border-radius:22px}
.obr figcaption{margin-top:10px;color:var(--dim)}
.dal{margin:28px 0 0}
table{width:100%;border-collapse:collapse;margin:0 0 20px}th,td{text-align:start;vertical-align:top;padding:12px 14px 12px 0;border-bottom:1px solid var(--line)}
tbody th{font-weight:650;width:25%}thead th{font-weight:650}td.my{font-weight:600}
.zdr{display:flex;flex-wrap:wrap;gap:0 18px;list-style:none;padding:0;margin:0}.zdr a{display:inline-block;padding:8px 0}
.nov{display:grid;gap:18px;margin:0}.nov dt{font-weight:650}.nov dd{margin:2px 0 0;color:var(--dim);max-width:44em}
ol.n{margin:0 0 20px;padding-left:24px}ol.n li{margin:0 0 8px;padding-left:4px}.cl>*{max-width:44em}.cl h2{margin-top:28px}
@media (max-width:759px){thead{position:absolute;clip-path:inset(50%);width:1px;height:1px;overflow:hidden}table,tbody,tr,th,td{display:block}tbody th{width:auto;border:0;padding:18px 0 4px;font-size:18px}td{border:0;padding:3px 0}td:before{content:attr(data-p) ": ";color:var(--dim);font-weight:400}tr{border-bottom:1px solid var(--line);padding-bottom:14px}}
footer{padding:32px 0 48px;border-top:1px solid var(--line)}footer ul{list-style:none;display:flex;flex-wrap:wrap;gap:4px 18px;padding:0;margin:0 0 12px}
footer li a{display:inline-block;padding:9px 0}[aria-current]{font-weight:700;color:inherit;text-decoration:none}
@media (min-width:1000px){nav{order:1;flex:1 1 0}}
@media (min-width:760px){.hero{grid-template-columns:1.05fr 1fr;align-items:center;padding-top:36px;padding-bottom:64px}ol.k{grid-template-columns:repeat(3,1fr)}ol.k li{padding:52px 0 0}.obr{display:grid;grid-template-columns:repeat(4,1fr);overflow:visible;margin:0;padding:0}.f,.d{grid-template-columns:1fr 1fr}section{padding:60px 0}}
@media (prefers-reduced-motion:no-preference){.jde{stroke-dasharray:2 11;animation:jde 1.4s linear infinite}@keyframes jde{to{stroke-dashoffset:-26}}}
""".strip()

if TESTERI: CSS += '\n' + testeri.CSS

def obrazek(t):
    slozka = lambda x, y, m: f'<g transform="translate({x} {y}) scale({m})"><path d="M0 8a5 5 0 0 1 5-5h13l6 7h27a5 5 0 0 1 5 5v25a5 5 0 0 1-5 5H5a5 5 0 0 1-5-5z" fill="var(--acc)"/><path d="M0 18h56v22a5 5 0 0 1-5 5H5a5 5 0 0 1-5-5z" fill="var(--on)" fill-opacity=".22"/></g>'
    st = 'fill="var(--card)" stroke="var(--fg)" stroke-width="3"'
    return f"""<svg viewBox="0 0 480 340" role="img" aria-label="{e(t['fig'])}">
<g fill="none" stroke="var(--acc)" stroke-width="4" stroke-linecap="round"><path class="jde" d="M108 196C112 120 150 84 196 82"/><path class="jde" d="M400 130C420 160 420 180 408 206"/><path class="jde" d="M312 292C250 322 180 318 124 292"/></g>
<rect x="196" y="22" width="204" height="126" rx="10" {st}/><path d="M176 166h244l-12-18H188z" {st} stroke-linejoin="round"/>{slozka(264, 48, 1.2)}<text x="298" y="128" text-anchor="middle" font-size="15" fill="var(--fg)">{e(t['folder'])}</text>
<rect x="32" y="196" width="92" height="126" rx="14" {st}/>{slozka(55, 226, .82)}<text x="78" y="288" text-anchor="middle" font-size="14" fill="var(--fg)">{e(t['folder'])}</text>
<rect x="312" y="206" width="146" height="108" rx="12" {st}/>{slozka(356, 226, 1)}<text x="385" y="294" text-anchor="middle" font-size="14" fill="var(--fg)">{e(t['folder'])}</text></svg>"""

def github(k, t):
    # rozepsané hlášení: GitHub ho předvyplní, nadpisy jsou v jazyce stránky
    nove = f"{REPO}/issues/new?" + urllib.parse.urlencode({'body': '\n\n'.join(f'**{x}**' + '\n' for x in t['gh_form'].split('|'))}, quote_via=urllib.parse.quote)
    kroky = lambda p, n: '<ol class="n">' + ''.join(f"<li>{e(t[f'{p}{i}'])}</li>" for i in range(1, n + 1)) + '</ol>'
    return f"""<div class="w uv"><h1 class="s">{e(t['gh_h'])}</h1><p class="lead">{e(t['gh_t'])}</p><div class="tl"><a class="btn" href="{e(nove)}">{e(t['gh_new'])}</a><a class="btn dr" href="{REPO}">{e(t['open_a'])}</a></div></div>
<section class="on"><div class="w cl"><p class="note">{e(t['gh_pub'])}</p><h2>{e(t['gh_bug_h'])}</h2>{kroky('gh_bug', 4)}<p><a href="{REPO}/issues">{e(t['gh_list'])}</a></p>
<h2>{e(t['gh_idea_h'])}</h2><p>{e(t['gh_idea'])}</p><h2>{e(t['gh_fix_h'])}</h2>{kroky('gh_fix', 4)}<h2>{e(t['gh_none_h'])}</h2><p>{e(t['gh_none'])} <a href="{cesta(k, 'contact')}">{e(t['nav_contact'])}</a></p></div></section>"""

def kontakt(k, t):
    stavy = ''.join(f' data-{a}="{e(t["con_" + b])}"' for a, b in (('ok', 'ok'), ('vstup', 'in'), ('overeni', 'bot'), ('limit', 'lim'), ('chyba', 'err')))
    volby = ''.join(f'<option value="{a}">{e(t["con_" + b])}</option>' for a, b in (('chyba', 'bug'), ('vylepseni', 'idea'), ('zpetna-vazba', 'fb'), ('jine', 'other')))
    return f"""<div class="w uv"><h1 class="s">{e(t['nav_contact'])}</h1><p class="lead">{e(t['con_t'])}</p></div>
<section class="on"><div class="w cl"><form id="kontakt" class="formular" method="post" action="/formular/odesli.php"{stavy}><input type="hidden" name="jazyk" value="{k}">
<label for="k1">{e(t['con_subj'])}</label><select id="k1" name="predmet">{volby}</select>
<label for="k2">{e(t['con_msg'])}</label><p class="dim" id="k2r">{e(t['con_tip'])}</p><textarea id="k2" name="zprava" rows="7" required minlength="10" maxlength="5000" aria-describedby="k2r"></textarea>
<label for="k3">{e(t['con_mail'])}</label><input id="k3" name="email" type="email" maxlength="200" autocomplete="email">
<div class="cf-turnstile" data-sitekey="{TURNSTILE}" data-action="kontakt" data-language="{'nb' if k == 'no' else k}" data-size="flexible" data-theme="auto"></div>
<noscript><p class="spatne">{e(t['con_js'])}</p></noscript><button class="btn">{e(t['con_send'])}</button><p id="kontakt-stav" role="status" tabindex="-1" hidden></p></form>
<p class="dim">{e(t['con_use'])}</p><p class="dim">{e(t['con_priv'])}</p></div></section>
<script src="{FORMJS}"></script><script src="https://challenges.cloudflare.com/turnstile/v0/api.js" async defer></script>"""

def soukromi(k, t):
    dily = ''.join(f'<h2>{e(t[f"pr{i}_h"])}</h2><p>{e(t[f"pr{i}"])}</p>' for i in range(1, 10))
    return f'''<div class="w uv"><h1 class="s">{e(t['pr_h'])}</h1><p class="lead">{e(t['pr_t'])}</p></div>
<section class="on"><div class="w cl">{dily}<h2>{e(t['pr_con_h'])}</h2><p>{e(t['pr_con'])} <a href="{cesta(k, 'contact')}">{e(t['nav_contact'])}</a></p><p class="dim">{e(t['pr_date'].replace('{datum}', datum(k, SOUKROMI)))}</p></div></section>'''

def stranka(k, t, telo, titul, s='', rob='', clanek=None):
    popis = clanek['popis'][0] if clanek else t[s + '_d'] if s else t['desc']
    adr = f"/news/{clanek['id']}/" if clanek else cesta(k, s)  # článek je jen anglicky, jazyky v patičce vedou na seznam novinek
    menu = ''.join(f'<li><a href="{cesta(k, x)}"{(" aria-current=true" if clanek else " aria-current=page") if x == s and not rob else ""}>{e(t["nav_" + (x or "home")])}</a></li>' for x in STRANKY)
    pil = ''.join(f'<a href="{cesta(k, x)}"{" aria-current=page" if x == s else ""}>{e(t["nav_" + x])}</a>' for x in PILULKY)
    alt = '' if rob else f'<link rel="canonical" href="{WEB}{adr}">\n' if clanek else ''.join(f'<link rel="alternate" hreflang="{x}" href="{WEB}{cesta(x, s)}">\n' for x, _ in JAZYKY) + f'<link rel="alternate" hreflang="x-default" href="{WEB}{cesta("en", s)}">\n<link rel="canonical" href="{WEB}{cesta(k, s)}">\n'
    if s == 'news': alt += f'<link rel="alternate" type="application/rss+xml" title="Sync OtuTom" href="{WEB}/news/feed.xml">\n'
    jaz = ''.join(f'<li><a href="{cesta(x, s)}" hreflang="{x}" lang="{x}"{" aria-current=page" if x == k and not rob and not clanek else ""}>{n}</a></li>' for x, n in JAZYKY)
    ld = json.dumps({'@context': 'https://schema.org', '@type': 'SoftwareApplication', 'name': 'Sync OtuTom', 'description': t['desc'], 'url': WEB + cesta(k), 'applicationCategory': 'UtilitiesApplication',
                     'operatingSystem': 'Android 11+, Windows 10+, Linux', 'softwareVersion': verze, 'offers': {'@type': 'Offer', 'price': '0', 'priceCurrency': 'EUR'},
                     'author': {'@type': 'Organization', 'name': 'OtuTom', 'url': 'https://otutom.com/'}, 'license': 'https://www.apache.org/licenses/LICENSE-2.0'}, ensure_ascii=False)
    return f"""<!DOCTYPE html>
<html lang="{k}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{e(titul)}</title>
{rob or f'<meta name="description" content="{e(popis)}">'}
{alt}<meta property="og:title" content="{e(titul)}"><meta property="og:description" content="{e(popis)}"><meta property="og:type" content="{"article" if clanek else "website"}"><meta property="og:url" content="{WEB}{adr}">
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<style>{CSS}</style>
{'' if rob or s not in ('', 'download') else f'<script type="application/ld+json">{ld}</script>'}
</head>
<body>
<header class="w top"><a href="{cesta(k)}"><img src="/favicon.svg" alt="" width="32" height="32">Sync OtuTom</a><nav aria-label="{e(t['nav'])}"><ul>{menu}</ul></nav>{pil and f'<div class="pil">{pil}</div>'}</header>
<main>{telo}</main>
<footer><div class="w"><ul aria-label="{e(t['lang'])}">{jaz}</ul><p class="dim"><a href="https://otutom.com/">{e(t['foot'])}</a>{''.join(f' · <a href="{cesta(k, x)}">{e(t["nav_" + x])}</a>' for x in PATICKA)}</p></div></footer>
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
    obr = lambda i: f'<figure><picture><source srcset="/obr/{k}-{i}-tma.webp" media="(prefers-color-scheme:dark)"><img src="/obr/{k}-{i}.webp" width="780" height="1380" loading="lazy" alt="{e(t[f"s{i}"])}"></picture><figcaption>{e(t[f"s{i}"])}</figcaption></figure>'
    prog = (('o', 'Sync OtuTom'), ('s', 'Syncthing'), ('r', 'Resilio Sync'))
    radek = lambda i: f'<tr><th scope="row">{e(t[f"c{i}_h"])}</th>' + ''.join(f'<td data-p="{n}"{" class=my" if p == "o" else ""}>{e(t[f"c{i}_{p}"])}</td>' for p, n in prog) + '</tr>'
    f = lambda p, n: ''.join(f'<div><h3>{e(t[f"{p}{i}_h"])}</h3><p>{e(t[f"{p}{i}"])}</p></div>' for i in range(1, n + 1))
    oddil = lambda telo, on=False, x='': f'<section{" class=on" if on else ""}{x}><div class="w">{telo}</div></section>'
    h1 = lambda n, uvod='': f'<div class="w uv"><h1 class="s">{e(t[n])}</h1>{uvod and f"""<p class="lead">{e(uvod)}</p>"""}</div>'
    tt = TESTERI and testeri.texty(k, TAPP)
    stah = f'<a class="btn" href="{cesta(k, "download")}">{e(t["cta"])}</a>'
    return {
        '': f"""<div class="w hero"><div><h1>{e(t['h1'])}</h1><p class="lead">{e(t['lead'])}</p><p>{stah}</p><p class="dim">{e(t['free'])}</p></div>{obrazek(t)}</div>"""
            + oddil(f"""<h2>{e(t['shot_h'])}</h2><div class="obr" tabindex="0">{''.join(map(obr, range(1, 5)))}</div><p class="dim">{e(t['shot_t'])}</p>""", True)
            + oddil(f"""<h2>{e(t['why_h'])}</h2><div class="f">{f('w', 4)}</div><p class="dal"><a href="{cesta(k, 'features')}">{e(t['more'])}</a></p>""", x=' id="stahnout"'),
        'features': h1('feat_h') + oddil(f'<div class="f">{f("f", 11)}</div>', True) + oddil(f'<h2>{e(t["use_h"])}</h2><div class="f">{f("u", 4)}</div><p class="dal">{stah}</p>'),
        'download': h1('dl_h') + oddil(f"""<p class="note">{e(t['dl_test'])}</p><p class="dim">{e(t['dl_ver'].replace('{verze}', verze))}</p>
<div class="d">{karta('and')}{testeri.karta(tt, cesta(k, 'testers'), f'/obr/play/{k}.png') if TESTERI else ''}{''.join(map(karta, ('win', 'lin', 'arm')))}</div>
<details><summary>{e(t['sha_h'])}</summary><p>{e(t['sha_t'])}</p><pre><code>certutil -hashfile Sync-OtuTom-{usek}.exe SHA256
sha256sum Sync-OtuTom-{usek}-amd64.linux</code></pre><p>{e(t['sig_t'])}</p><p><code>{PODPIS}</code></p></details>""", True) + kod.replace('<section class="on">', '<section>'),
        'compare': h1('cmp_h', t['cmp_t']) + oddil(f"""<table><thead><tr><td></td>{''.join(f'<th scope="col">{n}</th>' for _, n in prog)}</tr></thead><tbody>{''.join(map(radek, range(1, 10)))}</tbody></table>
<p>{e(t['cmp_e'])}</p><p class="dim">{e(t['cmp_d'].replace('{datum}', datum(k, OVERENO)))}</p><ul class="zdr">{''.join(f'<li><a href="{u}">{n}</a></li>' for n, u in ZDROJE)}</ul>""", True),
        'help': h1('nav_help') + oddil(f"""<h2>{e(t['how_h'])}</h2><ol class="k">{''.join(f'<li><h3>{e(t[f"how{i}_h"])}</h3><p>{e(t[f"how{i}"])}</p></li>' for i in (1, 2, 3))}</ol><p class="dal">{stah}</p>""", True)
            + oddil(f"""<h2>{e(t['faq_h'])}</h2>{''.join(f'<details><summary>{e(t[f"q{i}"])}</summary><p>{e(t[f"a{i}"])}</p></details>' for i in range(1, 7 if TESTERI else 6))}"""),  # q6 mluví o verzi z Obchodu Play
        'news': h1('news_h') + oddil(f"""<dl class="nov">{''.join(f'<div><dt>{datum(k, d)}</dt><dd>{e(t[n])}<br><a href="/news/{c["id"]}/"{"" if k == "en" else " hreflang=en lang=en"}>{e(c["title"])}</a></dd></div>' for (d, n), c in zip(NOVINKY, CLANKY))}</dl>""", True),
        'contact': kontakt(k, t), 'privacy': soukromi(k, t),
        **({'github': github(k, t)} if REPO else {}),
        **({'testers': testeri.stranka(tt, TAPP, f'/obr/play/{k}.png', cesta(k, 'download'), cesta(k, 'contact'))} if TESTERI else {}),
    }

for k, _ in JAZYKY:
    t = json.load(open(f'{D}/texty/{k}.json'))
    chybi = [x for x in json.load(open(f'{D}/texty/en.json')) if x not in t]
    if chybi: sys.exit(f'{k}: nepřeložené texty: {len(chybi)}, např. {chybi[:4]}')
    if TESTERI: t |= {'testers_h': (tt := testeri.texty(k, TAPP))['h'], 'testers_d': tt['popis']}
    for s, telo in uvod(k, t).items():
        os.makedirs(KAM + cesta(k, s), exist_ok=True)
        nadpis = t[{'features': 'feat_h', 'download': 'dl_h', 'compare': 'cmp_h', 'help': 'nav_help', 'news': 'news_h', 'github': 'gh_h', 'contact': 'nav_contact', 'privacy': 'pr_h', 'testers': 'testers_h'}[s]] + ' – Sync OtuTom' if s else t['title']
        open(f'{KAM}{cesta(k, s)}index.html', 'w').write(stranka(k, t, telo, nadpis, s))
    if k == 'en':
        for c in CLANKY:
            navod = f'<h2>How to</h2><ol class="n">{"".join(f"<li>{e(x)}</li>" for x in c["navod"])}</ol>' if c.get('navod') else ''
            tip = f'<p class="note"><strong>Tip:</strong> {e(c["tip"])}</p>' if c.get('tip') else ''
            telo = f'<article><div class="w uv"><h1 class="s">{e(c["title"])}</h1><p class="lead dim"><time datetime="{c["den"]}">{c["den"]}</time></p></div><section class="on"><div class="w cl">{"".join(f"<p>{e(x)}</p>" for x in c["popis"])}{navod}{tip}<p class="dal"><a href="/news/">{e(t["news_h"])}</a></p></div></section></article>'
            os.makedirs(f'{KAM}/news/{c["id"]}', exist_ok=True)
            open(f'{KAM}/news/{c["id"]}/index.html', 'w').write(stranka(k, t, telo, c['title'] + ' – Sync OtuTom', 'news', clanek=c))
        polozky = ''.join(f'<item><title>{e(c["title"])}</title><link>{WEB}/news/{c["id"]}/</link><guid>{WEB}/news/{c["id"]}/</guid><pubDate>{datetime.datetime.fromisoformat(c["den"]).strftime("%a, %d %b %Y 12:00:00 +0000")}</pubDate><description>{e(c["popis"][0])}</description></item>\n' for c in CLANKY)
        open(f'{KAM}/news/feed.xml', 'w').write(f'<?xml version="1.0" encoding="UTF-8"?>\n<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom"><channel><title>Sync OtuTom</title><link>{WEB}/news/</link><description>{e(t["news_d"])}</description><language>en</language><atom:link href="{WEB}/news/feed.xml" rel="self" type="application/rss+xml"/>\n{polozky}</channel></rss>\n')
        open(f'{KAM}/404.html', 'w').write(stranka(k, t, f'<div class="w hero"><div><h1>{e(t["nf"])}</h1><p><a class="btn" href="/">{e(t["nf_a"])}</a></p></div></div>', t['nf'], rob='<meta name="robots" content="noindex">'))
den = verze[:10]
open(f'{KAM}/sitemap.xml', 'w').write('<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n' + ''.join(f'<url><loc>{WEB}{cesta(k, s)}</loc><lastmod>{den}</lastmod></url>\n' for k, _ in JAZYKY for s in (*STRANKY, *PILULKY, *PATICKA, *(('testers',) if TESTERI else ()))) + ''.join(f'<url><loc>{WEB}/news/{c["id"]}/</loc><lastmod>{c["den"]}</lastmod></url>\n' for c in CLANKY) + '</urlset>\n')
print(verze, 'jazyky', *[k for k, _ in JAZYKY], 'kód', REPO or 'zatím ne')
