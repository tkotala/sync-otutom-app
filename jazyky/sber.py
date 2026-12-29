#!/usr/bin/env python3
"""Sebere všechny texty aplikace do jednoho zdroje pro překladatele: python3 jazyky/sber.py > zdroj.json
Položka: druh (stranka, pocet, jadro, android), cs, en; u počtu jsou tvary oddělené svislou čarou, u Androidu je klíč."""
import json, re, sys, xml.etree.ElementTree as ET
from pathlib import Path
K = Path(__file__).resolve().parent.parent
S = r"'((?:[^'\\]|\\.)*)'"
un = lambda s: re.sub(r"\\(.)", lambda m: {'n': '\n'}.get(m[1], m[1]), s)
body = (K / 'internal/api/web/index.html').read_text('utf-8').split('const seenH', 1)[1]
out, seen = [], {}
def add(druh, cs, en, **x):
    k = (druh, x.get('klic', en))
    if k in seen:
        if druh != 'jadro' and seen[k] != cs: print(f'pozor, jedno anglické znění pro dva české texty: {en!r}: {seen[k]!r} / {cs!r}', file=sys.stderr)
        if druh != 'jadro': return
    seen[k] = cs; out.append({'druh': druh, 'cs': cs, 'en': en, **x})
for m in re.finditer(r"(?<![\w$.])T\(" + S + ", " + S, body): add('stranka', un(m[1]), un(m[2]))
for m in re.finditer(r"(?<![\w$.])N\([^,']+, " + S + ", " + S, body): add('pocet', un(m[1]), un(m[2]))
for x in json.loads((K / 'internal/texts/jadro.json').read_text('utf-8')):
    if x['cs'] != x['en']: add('jadro', x['cs'], x['en'])
res = K / 'android/app/src/main/res'
st = lambda d: {e.get('name'): e.text for e in ET.parse(res / d / 'strings.xml').getroot()}
cs, en = st('values-cs'), st('values')
if cs.keys() != en.keys(): sys.exit(f'texty Androidu nesedí: {cs.keys() ^ en.keys()}')
for k in en:
    if k != 'app': add('android', cs[k], en[k], klic=k)
json.dump(out, sys.stdout, ensure_ascii=False, indent=1)
from collections import Counter
print(Counter(x['druh'] for x in out), sum(len(x['en']) for x in out), 'znaků', file=sys.stderr)
