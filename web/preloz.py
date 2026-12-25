#!/usr/bin/env python3
"""Překlad texty/en.json do dalších jazyků přes bezplatné modely OpenCode. Použití: preloz.py de es pl"""
import json, os, re, subprocess, sys, threading
D = os.path.dirname(os.path.abspath(__file__))
NAZVY = {'de': 'German', 'es': 'Spanish', 'pl': 'Polish'}
STROJE = os.environ.get('STROJE', '').split()
MODELY = ['opencode/mimo-v2.6-flash-free', 'opencode/deepseek-v4.1-flash-free', 'opencode/big-pickle']
en = json.load(open(f'{D}/texty/en.json'))

def chyby(o):
    c = [k for k in en if not isinstance(o.get(k), str) or not o[k].strip()] + [k for k in o if k not in en]
    for k, v in en.items():
        if k in c: continue
        if sorted(re.findall(r'\{\w+\}', v)) != sorted(re.findall(r'\{\w+\}', o[k])): c.append(k + ' {}')
        if len(v) > 20 and (o[k] == v or not .5 < len(o[k]) / len(v) < 2): c.append(k + ' délka')
    return c

def prace(kod, stroj):
    zad = f"""Translate the texts of a website about "Sync OtuTom", a free app that syncs folders directly between your own phone, tablet and computer, from English to {NAZVY[kod]}.
Do not use any tools and do not create files. Answer with ONE JSON object only.
- Same keys. Keep placeholders in curly braces, product names (Sync OtuTom, OtuTom.com, Tailscale, GitHub, Windows, Android, Linux) and protocol names unchanged.
- Natural, plain, friendly language for ordinary people; informal "you" (du / tú / ty). Not word for word. Do not add claims.
- "title" up to 65 characters, "desc" up to 160 characters.
{json.dumps(en, ensure_ascii=False, indent=0)}"""
    for m in MODELY:
        r = subprocess.run(['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=10', stroj, f'd=$(mktemp -d); cd "$d"; cat > p.txt; timeout 240 /root/.opencode/bin/opencode run --auto --format json -m {m} "$(cat p.txt)" < /dev/null; cd /; rm -rf "$d"'],
                           input=zad, capture_output=True, text=True)
        t = [e['part']['text'] for e in (json.loads(l) for l in r.stdout.splitlines() if l.startswith('{')) if e.get('type') == 'text']
        try:
            o = json.loads(t[-1][t[-1].find('{'):t[-1].rfind('}') + 1])
        except Exception:
            print(kod, m, 'bez odpovědi', r.stdout[-160:], r.stderr[-100:], flush=True); continue
        c = chyby(o)
        if c: print(kod, m, 'neprošlo', c[:6], flush=True); continue
        json.dump({k: o[k] for k in en}, open(f'{D}/texty/{kod}.json', 'w'), ensure_ascii=False, indent=0)
        print(kod, m, 'hotovo', flush=True); return
    print(kod, 'NEPŘELOŽENO', flush=True)

v = [threading.Thread(target=prace, args=(k, STROJE[i % len(STROJE)])) for i, k in enumerate(sys.argv[1:])]
[t.start() for t in v]; [t.join() for t in v]
