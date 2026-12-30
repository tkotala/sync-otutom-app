#!/usr/bin/env python3
"""Převezme hotové překlady od překladatele: python3 jazyky/prevezmi.py <složka s zdroj.json a <kód>.json> de sk …
Texty stránky a jádra uloží do jazyky/<kód>.json, texty Androidu do values-<kód>/strings.xml. Úplnost a zástupná místa hlídá i balicky.py."""
import json, sys
from pathlib import Path
from xml.sax.saxutils import escape
D = Path(__file__).resolve().parent
Z = Path(sys.argv[1]); zdroj = json.loads((Z / 'zdroj.json').read_text('utf-8')); nazvy = json.loads((Z / 'jazyky.json').read_text('utf-8'))
# v telefonu se jmenují jinak: norština bokmål, indonéština a hebrejština starým kódem, čínština podle písma
ANDROID = {'no': 'nb', 'id': 'in', 'he': 'iw', 'zh-Hans': 'b+zh+Hans', 'zh-Hant': 'b+zh+Hant'}
def xml(s): return escape(s).replace('\\', '\\\\').replace('\\\\n', '\\n').replace('\n', '\\n').replace("'", "\\'").replace('"', '\\"')
for k in sys.argv[2:]:
    t = json.loads((Z / f'{k}.json').read_text('utf-8'))
    chybi = [x['klic'] for x in zdroj if not t.get(x['klic'], '').strip()]
    if chybi: sys.exit(f'{k}: chybí {len(chybi)}, třeba {chybi[0]!r}')
    texty = {x['en']: t[x['klic']] for x in zdroj if x['druh'] != 'android'}
    (D / f'{k}.json').write_text(json.dumps({'nazev': nazvy[k]['nazev'], 'texty': texty}, ensure_ascii=False, indent=1, sort_keys=True) + '\n', 'utf-8')
    r = D.parent / f'android/app/src/main/res/values-{ANDROID.get(k, k)}'; r.mkdir(exist_ok=True)
    radky = ['    <string name="app">Sync OtuTom</string>'] + [f'    <string name="{x["klic"][8:]}">{xml(t[x["klic"]])}</string>' for x in zdroj if x['druh'] == 'android']
    (r / 'strings.xml').write_text('<?xml version="1.0" encoding="utf-8"?>\n<resources>\n' + '\n'.join(radky) + '\n</resources>\n', 'utf-8')
    print(f'{k}: {len(texty)} textů aplikace, {len(radky)} textů Androidu')
