"""Společné funkce zkoušek ve jmenných prostorech (sit.py, hotspot.py)."""
import json, os, subprocess, sys, tempfile, time

BIN = os.path.abspath(sys.argv[1])
TMP = tempfile.mkdtemp(prefix="sit-")
NODES, VYSLEDKY = [], []


def sh(cmd, check=True):
    r = subprocess.run(cmd, shell=True, capture_output=True, text=True)
    if check and r.returncode:
        raise RuntimeError(f"{cmd}: {r.stderr}")
    return r.stdout


def ns(n, cmd, check=True):
    return sh(f"ip netns exec {n} {cmd}", check)


class Node:
    def __init__(self, n):
        self.n, self.dir = n, f"{TMP}/{n}"
        NODES.append(self)
        self.start()

    def start(self):
        self.p = subprocess.Popen(["ip", "netns", "exec", self.n, BIN, "-bez-okna", "-dir", self.dir, "-data", self.dir + "/data", "-name", self.n],
                                  stdout=subprocess.DEVNULL, stderr=open(f"{TMP}/{self.n}.err", "a"))
        f = self.dir + "/rozhrani.url"
        do("start " + self.n, 10, lambda: os.path.exists(f) and "#" in open(f).read())
        self.url, self.token = open(f).read().strip().split("/#")

    def stop(self, sig="terminate"):
        getattr(self.p, sig)()
        self.p.wait(10)
        if os.path.exists(self.dir + "/rozhrani.url"):
            os.remove(self.dir + "/rozhrani.url")

    def api(self, path, data=None):
        cmd = ["ip", "netns", "exec", self.n, "curl", "-sS", "-m", "15", "-H", "X-Token: " + self.token, self.url + "/api/" + path]
        if data is not None:
            cmd += ["-d", json.dumps(data)]
        r = json.loads(subprocess.run(cmd, capture_output=True, text=True, check=True).stdout)
        if isinstance(r, dict) and r.get("error"):
            raise RuntimeError(r["error"])
        return r

    def peer(self, nazev=None):
        """Spárované zařízení podle názvu; bez názvu to jediné."""
        ps = [p for p in self.api("state")["peers"] if nazev in (None, p["name"])]
        assert len(ps) <= 1, "zdvojené zařízení"
        return ps[0] if ps else None

    def kind(self, nazev=None):
        p = self.peer(nazev)
        return next((c["kind"] for c in p["conns"] if c.get("best")), None) if p else None

    def switches(self, lan=True, ts=True, net=True):
        self.api("switches", {"switches": {"lan": lan, "tailscale": ts, "internet": net}})

    def log(self):
        return "\n".join(self.api("diag")["log"])


def do(what, limit, f):
    t = time.time()
    while time.time() - t < limit:
        if f():
            return time.time() - t
        time.sleep(0.1)
    raise AssertionError(f"do {limit} s se nestalo: {what}")


def over(what, limit, f):
    s = do(what, limit, f)
    VYSLEDKY.append((what, s, limit))
    print(f"OK  {what}: {s:.1f} s (limit {limit} s)", flush=True)


def both(a, b, kind):
    return lambda: a.kind() == kind and b.kind() == kind


def pid(n):
    kids = sh(f"pgrep -P {n.p.pid}", check=False).split()
    return kids[0] if kids else n.p.pid


def start_send(a, b, mb, nazev=None):
    a.api("test", {"peer": a.peer(nazev)["id"], "mb": mb})
    return do_name(b, mb)


def do_name(b, mb):
    out = []
    def f():
        out[:] = [t["name"] for t in b.api("state")["transfers"] if t["in"] and f" {mb} MB" in t["name"]]
        return out
    do("nabídka souboru", 30, f)
    return out[0]


def progress(b, name):
    return next((t["done"] for t in b.api("state")["transfers"] if t["name"] == name), 0)


def hotovo(b, name):  # otisk každého bloku ověřuje aplikace před uložením
    return os.path.exists(f"{b.dir}/data/Přijaté/{name}") and any(t["name"] == name and t["state"] == "hotovo" for t in b.api("state")["transfers"])


def send(a, b, mb):
    name = start_send(a, b, mb)
    do("přenos " + name, 60, lambda: hotovo(b, name))
