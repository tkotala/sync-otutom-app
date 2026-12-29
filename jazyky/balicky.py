#!/usr/bin/env python3
"""Sestaví podepsané jazykové balíčky pro web: python3 jazyky/balicky.py <kam> ["RRRR-MM-DD HH.MM hash"]
Překlady jsou v jazyky/<kód>.json: {"nazev": "Deutsch", "texty": {"anglicky": "německy"}}. Vydá se jen to, co sedí se zdrojem.
Podepsaný text musí být stejný jako langList.signed() v internal/node/lang.go."""
import base64, hashlib, json, os, re, subprocess, sys, tempfile
from pathlib import Path
D = Path(__file__).resolve().parent
KAM = Path(sys.argv[1]) / 'jazyky'
git = lambda *a: subprocess.run(['git', '-C', str(D), *a], check=True, capture_output=True, text=True, env={**os.environ, 'TZ': 'Europe/Prague'}).stdout.strip()
verze = sys.argv[2] if len(sys.argv) > 2 else git('log', '-1', '--date=format-local:%Y-%m-%d %H.%M', '--format=%cd %h', '--abbrev=7')
assert re.fullmatch(r'20\d\d-[01]\d-[0-3]\d [0-2]\d\.[0-5]\d [0-9a-f]{7}', verze), verze
zdroj = json.loads(subprocess.run([sys.executable, str(D / 'sber.py')], check=True, capture_output=True, text=True).stdout)
druh = {x['en']: x['druh'] for x in zdroj if x['druh'] != 'android'}
mista = lambda s: sorted(set(re.findall(r'\{\d\}', s)))
KAM.mkdir(parents=True, exist_ok=True)
jazyky, vady = {}, 0
for p in sorted(D.glob('*.json')):
    kod = p.stem
    assert re.fullmatch(r'[a-z]{2,3}(-[A-Za-z0-9]{2,8}){0,2}', kod) and kod not in ('cs', 'en'), kod
    j = json.loads(p.read_text('utf-8'))
    assert j['nazev'].strip() and '\n' not in j['nazev'], kod
    ven = {}
    for en, d in druh.items():
        t = j['texty'].get(en, '')
        if not t.strip(): continue
        # u počtu musí mít místa každý tvar, jinak všechna místa z anglického znění a žádná navíc
        ok = all(mista(x) == ['{0}'] for x in t.split('|')) if d == 'pocet' else mista(t) == mista(en)
        if ok: ven[en] = t
        else: vady += 1; print(f'{kod}: zástupná místa nesedí: {en!r} -> {t!r}', file=sys.stderr)
    data = json.dumps(ven, ensure_ascii=False, sort_keys=True, separators=(',', ':')).encode()
    (KAM / f'{kod}.json').write_bytes(data)
    jazyky[kod] = {'nazev': j['nazev'], 'velikost': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
    print(f'{kod} {j["nazev"]}: {len(ven)} z {len(druh)} textů, {len(data)} B')
if vady: sys.exit(f'vadných překladů: {vady}')
text = f'sync-otutom jazyky\n{verze}\n' + ''.join(f"{k} {v['velikost']} {v['sha256']} {v['nazev']}\n" for k, v in sorted(jazyky.items()))
with tempfile.NamedTemporaryFile() as f:
    f.write(text.encode()); f.flush()
    podpis = subprocess.run(['openssl', 'pkeyutl', '-sign', '-rawin', '-inkey', os.path.expanduser(os.environ.get('KLIC', '~/.android/syncotutom-release/vydani.pem')), '-in', f.name], check=True, capture_output=True).stdout
(KAM / 'seznam.json').write_text(json.dumps({'verze': verze, 'jazyky': jazyky, 'podpis': base64.b64encode(podpis).decode()}, ensure_ascii=False, indent=1), 'utf-8')
