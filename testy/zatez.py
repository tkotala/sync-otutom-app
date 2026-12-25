#!/usr/bin/env python3
"""Zátěž: zatez.py <sync-otutom> <pracovní adresář> [počet] [syncthing] [jen]
Dvě kopie na jednom stroji, 50 000 malých souborů a jeden velký: doba prvního srovnání, doba malé změny a nejvyšší paměť.
Se čtvrtým parametrem totéž se Syncthingem (vlastní dočasné nastavení, cizí běžící Syncthing se nedotkne), s pátým „jen“ pouze Syncthing."""
import json, os, random, re, shutil, signal, subprocess, sys, time, urllib.request, xml.etree.ElementTree as ET

prog, top = os.path.abspath(sys.argv[1]), os.path.abspath(sys.argv[2])
count = int(sys.argv[3]) if len(sys.argv) > 3 else 50000
W = os.path.join(top, "zatez"); shutil.rmtree(W, True); os.makedirs(W)
procs = []


def run(args, log, **env):
    p = subprocess.Popen(args, stdout=open(log, "w"), stderr=subprocess.STDOUT, env={**os.environ, "HOME": W, **env}); procs.append(p); return p


def stat(pid): return open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()


def tree_of(p): # Syncthing pracuje v potomkovi, první proces jen hlídá
    kids, out = {}, [p.pid]
    for x in filter(str.isdigit, os.listdir("/proc")):
        try: kids.setdefault(int(stat(x)[1]), []).append(int(x))
        except (OSError, IndexError): pass
    for x in out: out += kids.get(x, [])
    return out


def mem(p, what="VmRSS"):
    return sum(int(re.search(what + r":\s+(\d+)", open(f"/proc/{x}/status").read())[1]) for x in tree_of(p)) / 1024


def cpu(p):
    return sum(int(f[11]) + int(f[12]) for f in map(stat, tree_of(p))) / os.sysconf("SC_CLK_TCK")


def wait(f, limit, what):
    t = time.time()
    while time.time() - t < limit:
        try:
            if f(): return time.time() - t
        except (OSError, ValueError, KeyError): pass
        time.sleep(0.2)
    raise SystemExit(f"nestihlo se: {what}")


def files(d):
    n = 0
    for _, dirs, fs in os.walk(d):
        dirs[:] = [x for x in dirs if x not in (".sync-otutom", ".stfolder", ".stversions")]
        n += sum(1 for x in fs if not x.startswith((".syncthing.", "~syncthing~")))
    return n


def report(name, a, b, da, db, big, t0): # čas od přidání složky (u Syncthingu od startu, složku už má v nastavení)
    wait(lambda: os.path.exists(f"{db}/velky.bin") and files(db) >= count + 1, 1500, name + ": první srovnání"); t = time.time() - t0
    same = all(open(f"{da}/{p}", "rb").read() == open(f"{db}/{p}", "rb").read() for p in random.sample(big, 200))
    peak = [mem(x, "VmHWM") for x in (a, b)]
    time.sleep(8)
    own = [mem(x, "RssAnon") for x in (a, b)]; rest, c0 = [mem(x) for x in (a, b)], [cpu(x) for x in (a, b)]
    time.sleep(10)
    idle = [(cpu(x) - y) * 10 for x, y in zip((a, b), c0)]
    open(f"{da}/d7/zmena.txt", "w").write("x"); small = wait(lambda: os.path.exists(f"{db}/d7/zmena.txt"), 120, "malá změna")
    os.rename(f"{da}/d3", f"{da}/prejmenovana"); move = wait(lambda: files(f"{db}/prejmenovana") == files(f"{da}/prejmenovana") and not os.path.exists(f"{db}/d3/0"), 300, "přejmenování složky")
    if os.environ.get("KLID"): # po delší chvíli bez práce, až se uklidí paměť
        time.sleep(int(os.environ["KLID"])); print(name, "po delším klidu:", *[f"{mem(x):.0f} MB (vlastní {mem(x, 'RssAnon'):.0f})" for x in (a, b)], flush=True)
    print(f"{name}: první srovnání {t:.0f} s, obsah {'souhlasí' if same else 'NESOUHLASÍ'}, paměť nejvýš {peak[0]:.0f} a {peak[1]:.0f} MB, "
          f"v klidu {rest[0]:.0f} a {rest[1]:.0f} MB (z toho vlastní {own[0]:.0f} a {own[1]:.0f}, zbytek jsou namapované soubory), procesor v klidu {idle[0]:.1f} a {idle[1]:.1f} %, malá změna {small:.1f} s, přejmenovaná složka {move:.1f} s", flush=True)
    return same


def tree(d):
    names = []
    r = random.Random(7)
    for i in range(count):
        p = f"d{i % 100}/{i // 100 % 10}"; os.makedirs(f"{d}/{p}", exist_ok=True)
        n = f"{p}/s{i}.txt"; names.append(n)
        with open(f"{d}/{n}", "wb") as f: f.write(r.randbytes(r.randint(20, 6000)))
    with open(f"{d}/velky.bin", "wb") as f:
        for _ in range(200): f.write(r.randbytes(1 << 20))
    return names


def stop():
    for p in procs:
        if p.poll() is None: p.send_signal(signal.SIGTERM)
    for p in procs:
        try: p.wait(15)
        except subprocess.TimeoutExpired: p.kill()
    procs.clear()


def ours():
    da, db = f"{W}/a", f"{W}/b"; names = tree(da); os.makedirs(db); ps, url = [], []
    for i in (1, 2):
        ps.append(run([prog, "-bez-okna", "-dir", f"{W}/c{i}", "-data", f"{W}/x{i}", "-name", f"K{i}", "-port", str(28580 + i)], f"{W}/k{i}.log"))
        wait(lambda: os.path.getsize(f"{W}/c{i}/rozhrani.url") > 0, 30, "start"); url.append(open(f"{W}/c{i}/rozhrani.url").read().strip())

    def api(i, path, data=None):
        base, tok = url[i].split("#")
        r = urllib.request.Request(base + "api/" + path, None if data is None else json.dumps(data).encode(), {"X-Token": tok})
        try: return json.load(urllib.request.urlopen(r, timeout=30))
        except urllib.error.HTTPError as e: raise ValueError(path + ": " + e.read().decode())
    time.sleep(4) # po startu se chvíli zjišťuje, co dovoluje hotspot
    code = api(0, "code", {})["code"]; api(1, "pair", {"addr": "127.0.0.1:28581", "code": code})
    wait(lambda: all(p["state"] == "spojeno" for i in (0, 1) for p in api(i, "state")["peers"]), 30, "spojení")
    ids = [api(i, "state")["id"] for i in (0, 1)]
    t = time.time()
    api(0, "folder/add", {"folder": {"name": "Z", "path": da, "peers": [ids[1]]}}); wait(lambda: api(1, "state")["offers"], 60, "nabídka")
    api(1, "folder/add", {"folder": {"id": api(1, "state")["offers"][0]["id"], "name": "Z", "path": db, "peers": [ids[0]]}})
    ok = report("Sync OtuTom", *ps, da, db, names, t); stop()
    return ok


def theirs(st):
    da, db = f"{W}/sa", f"{W}/sb"; names = tree(da); os.makedirs(db); ids, ps = [], []
    for i in (1, 2):
        subprocess.run([st, "generate", f"--home={W}/s{i}"], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env={**os.environ, "HOME": W})
        ids.append(ET.parse(f"{W}/s{i}/config.xml").getroot().find("device").get("id"))
    for i, d in ((1, da), (2, db)):
        f = f"{W}/s{i}/config.xml"; x = ET.parse(f); r = x.getroot()
        for e in r.findall("folder") + r.findall("device"): r.remove(e)
        for j in (1, 2):
            e = ET.SubElement(r, "device", id=ids[j - 1], name=f"S{j}"); ET.SubElement(e, "address").text = f"tcp://127.0.0.1:{28590 + j}"
        e = ET.SubElement(r, "folder", id="z", label="z", path=d, type="sendreceive", rescanIntervalS="3600", fsWatcherEnabled="true", fsWatcherDelayS="10")
        for j in ids: ET.SubElement(e, "device", id=j)
        r.find("gui/address").text = f"127.0.0.1:{28595 + i}"
        o = r.find("options")
        for k, v in dict(globalAnnounceEnabled="false", localAnnounceEnabled="false", relaysEnabled="false", natEnabled="false", urAccepted="-1", autoUpgradeIntervalH="0", crashReportingEnabled="false", startBrowser="false").items():
            for q in o.findall(k): o.remove(q)
            ET.SubElement(o, k).text = v
        for q in o.findall("listenAddress"): o.remove(q)
        ET.SubElement(o, "listenAddress").text = f"tcp://127.0.0.1:{28590 + i}"; x.write(f)
    t = time.time()
    for i in (1, 2): ps.append(run([st, "serve", f"--home={W}/s{i}", "--no-browser", "--no-restart"], f"{W}/s{i}.log", STNORESTART="1"))
    ok = report("Syncthing", *ps, da, db, names, t); stop()
    return ok


try:
    ok = len(sys.argv) > 5 or ours()
    if len(sys.argv) > 4: shutil.rmtree(f"{W}/b", True); shutil.rmtree(f"{W}/a", True); theirs(sys.argv[4])
finally:
    stop(); shutil.rmtree(W, True)
sys.exit(not ok)
