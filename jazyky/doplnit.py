#!/usr/bin/env python3
"""Přidá nové texty do hotových překladů, ostatní nechá být: python3 jazyky/doplnit.py <složka se zadáním>
Ve složce je zdroj.json, jazyky.json a <kód>.json. Texty druhu „web“ patří do web/texty (klíč bez „web:“)."""
import json, sys
from pathlib import Path
D = Path(__file__).resolve().parent; Z = Path(sys.argv[1]); cti = lambda p: json.loads(p.read_text('utf-8'))
zdroj = cti(Z / 'zdroj.json'); ZMENA = cti(Z / 'zmena.json') if (Z / 'zmena.json').exists() else {}  # anglická předloha upravená po překladu
def web(k, t):
    p = D.parent / f'web/texty/{k}.json'; w = cti(p) | {x['klic'][4:]: t(x) for x in zdroj if x['druh'] == 'web'}
    p.write_text(json.dumps(w, ensure_ascii=False, indent=0) + '\n', 'utf-8')
for k, j in cti(Z / 'jazyky.json').items():
    t = cti(Z / f'{k}.json'); p = D / f'{k}.json'; b = cti(p); n = {ZMENA.get(x['en'], x['en']): t[x['klic']] for x in zdroj if x['druh'] != 'web'}
    if any(not v.strip() for v in n.values()): sys.exit(f'{k}: prázdný text')
    b['texty'] |= n; p.write_text(json.dumps(b, ensure_ascii=False, indent=1, sort_keys=True) + '\n', 'utf-8')
    if j['web']: web(k, lambda x: t[x['klic']])
for k in ('cs', 'en'): web(k, lambda x: x[k])
print('hotovo')
