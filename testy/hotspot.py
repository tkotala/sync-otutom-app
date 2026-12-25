#!/usr/bin/env python3
"""Zkouška „o internetu rozhoduje hotspot“ (ZADANI.md, B3). Spouští se jako root, jen v GitHub Actions.

    A, D ── R (router, NAT) ──┐
                              B (hotspot 192.168.43.1, NAT) ── I (internet)
    K ────────────────────────┘
    A, K, V ── tailscale0 (napodobenina: společný bridge v prostoru T)
Aplikace běží na B, K, A, D, V. V má jen Tailscale. A, D ani V nejsou spárované s B.
"""
import json, subprocess, sys, time

from spolecne import NODES, TMP, VYSLEDKY, Node, do, hotovo, ns, over, sh, start_send

START = time.time()
LINEK = 0


def linka(a, ia, b, ib):
    """Propojí prostory a, b; rozhraní se v nich budou jmenovat ia, ib."""
    global LINEK
    LINEK += 1
    x, y = f"hs{LINEK}a", f"hs{LINEK}b"
    sh(f"ip link add {x} type veth peer name {y}")
    for n, tmp, i in ((a, x, ia), (b, y, ib)):
        sh(f"ip link set {tmp} netns {n}")
        ns(n, f"ip link set {tmp} name {i}")
        ns(n, f"ip link set {i} up")


def bridge(n, i, mac):  # pevná MAC, jinak by se měnila s připojenými porty
    ns(n, f"ip link add {i} address {mac} type bridge")
    ns(n, f"ip link set {i} up")


def nat(n, ven):
    """Překlad adres ven; zvenku projdou jen odpovědi (včetně ICMP „time exceeded“)."""
    ns(n, "nft add table ip z")
    ns(n, "nft add chain ip z ven '{ type nat hook postrouting priority 100; }'")
    ns(n, f"nft add rule ip z ven oifname {ven} masquerade")
    for hook in ("input", "forward"):
        ns(n, f"nft add chain ip z {hook} '{{ type filter hook {hook} priority 0; }}'")
        ns(n, f"nft add rule ip z {hook} iifname {ven} ct state established,related accept")
        ns(n, f"nft add rule ip z {hook} iifname {ven} drop")


def zapoj():
    for n in "BIKRADVT":
        sh(f"ip netns add {n}")
        ns(n, "ip link set lo up")
        # Před vznikem rozhraní, aby převzala výchozí hodnotu.
        ns(n, "sysctl -qw net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0 net.ipv4.icmp_ratelimit=0")
    for n in "BIR":
        ns(n, "sysctl -qw net.ipv4.ip_forward=1")

    bridge("B", "wlan0", "02:00:00:00:43:01")
    bridge("R", "lan0", "02:00:00:00:01:01")
    bridge("T", "br0", "02:00:00:00:70:01")
    linka("K", "wlan0", "B", "vethK")
    linka("R", "wan0", "B", "vethR")
    linka("A", "wlan0", "R", "vethA")
    linka("D", "wlan0", "R", "vethD")
    linka("B", "up0", "I", "mobil0")
    for n in "KAV":
        linka(n, "tailscale0", "T", "veth" + n)
        ns("T", f"ip link set veth{n} master br0")
    ns("B", "ip link set vethK master wlan0")
    ns("B", "ip link set vethR master wlan0")
    ns("R", "ip link set vethA master lan0")
    ns("R", "ip link set vethD master lan0")

    for n, i, a in (("B", "wlan0", "192.168.43.1/24"), ("B", "up0", "10.9.0.2/24"), ("I", "mobil0", "10.9.0.1/24"),
                    ("K", "wlan0", "192.168.43.17/24"), ("R", "wan0", "192.168.43.50/24"), ("R", "lan0", "192.168.1.1/24"),
                    ("A", "wlan0", "192.168.1.20/24"), ("D", "wlan0", "192.168.1.21/24"),
                    ("K", "tailscale0", "100.70.0.17/10"), ("A", "tailscale0", "100.70.0.20/10"), ("V", "tailscale0", "100.70.0.9/10")):
        ns(n, f"ip addr add {a} dev {i}")
    for n, brana in (("B", "10.9.0.1"), ("K", "192.168.43.1"), ("R", "192.168.43.1"), ("A", "192.168.1.1"), ("D", "192.168.1.1")):
        ns(n, f"ip route add default via {brana}")
    nat("B", "up0")
    nat("R", "wan0")

    # Zbytek internetu: pakety za I tiše zmizí (bez ARP je druhý konec linky zahodí).
    ns("I", "ip link add dal0 type veth peer name dal1")
    ns("I", "ip link set dal0 arp off")
    ns("I", "ip link set dal0 up")
    ns("I", "ip link set dal1 up")
    ns("I", "ip route add default dev dal0")

    for n in "KAD":
        do(f"ping {n} -> internet", 10, lambda: ping(n))


def ping(n):
    return " 0% packet loss" in ns(n, "ping -n -c 1 -W 1 10.9.0.1", check=False)


def internet(n):
    s = n.api("state")["internet"]
    return s["allowed"], s["by"]


def spoj(a, b, kind):
    return lambda: a.kind(b.n) == kind and b.kind(a.n) == kind


def od(t0, what, limit, f):
    """Jako over, ale čas i limit se počítají od okamžiku t0."""
    do(f"{what} (do {limit} s od změny)", max(0.5, limit - (time.time() - t0)), f)
    s = time.time() - t0
    VYSLEDKY.append((what, s, limit))
    print(f"OK  {what}: {s:.1f} s (limit {limit} s)", flush=True)


def drzi(what, sekund, *podminky):
    t = time.time()
    while True:
        for f in podminky:
            assert f(), f"po {time.time() - t:.1f} s přestalo platit: {what}"
        if time.time() - t >= sekund:
            break
        time.sleep(0.3)
    print(f"OK  {what}: drží {sekund} s", flush=True)


def main():
    zapoj()
    b, k, a, d, v = (Node(n) for n in "BKADV")
    ZAKAZ, POVOLENO = (False, "B"), (True, "")
    je = lambda n, stav: lambda: internet(n) == stav

    print("\n1. Spárování", flush=True)
    a.api("pair", {"qr": d.api("code", {})["text"]})
    k.api("pair", {"qr": b.api("code", {})["text"]})
    for n in (a, k):
        n.api("pair", {"code": v.api("code", {})["code"], "addr": "100.70.0.9"})
    over("A–D místní sítí", 10, spoj(a, d, "LAN"))
    over("K–B místní sítí", 10, spoj(k, b, "LAN"))
    over("A–V přes Tailscale", 10, spoj(a, v, "Tailscale"))
    over("K–V přes Tailscale", 10, spoj(k, v, "Tailscale"))
    for n in (k, a, d):
        over(f"{n.n}: internet na začátku povolený", 10, je(n, POVOLENO))
    for n in (a, d, v):
        assert n.peer("B") is None and b.peer(n.n) is None, f"{n.n} nemá být spárované s B"

    def zakaz(kolik):
        t = time.time()
        b.switches(net=False)
        od(t, f"{kolik} zákaz na hotspotu: K", 5, je(k, ZAKAZ))
        od(t, f"{kolik} zákaz na hotspotu: A za routerem", 25, je(a, ZAKAZ))
        od(t, f"{kolik} zákaz na hotspotu: D za routerem", 25, je(d, ZAKAZ))

    print("\n2. Hotspot zakáže internet", flush=True)
    zakaz("1.")
    bez_ts = [spoj(a, v, None), spoj(k, v, None)]
    over("A–V a K–V zanikly", 5, lambda: all(f() for f in bez_ts))
    name = start_send(a, d, 20, "D")
    drzi("Tailscale se nevrací, místní spojení jedou", 10, *bez_ts, spoj(a, d, "LAN"), spoj(k, b, "LAN"))
    over("20 MB z A do D při zákazu", 20, lambda: hotovo(d, name))
    over("ostatní provoz A zákaz neomezuje (ping)", 5, lambda: ping("A"))

    print("\n3. Aplikace na hotspotu usne", flush=True)
    b.stop()
    drzi("zákaz trvá i bez aplikace na hotspotu", 25, je(k, ZAKAZ), je(a, ZAKAZ), *bez_ts)

    print("\n4. Aplikace na hotspotu se vrátí a internet povolí", flush=True)
    b.start()
    assert b.api("state")["switches"]["internet"] is False, "B si zákaz nezapamatoval"
    over("K–B po návratu aplikace", 35, spoj(k, b, "LAN"))
    t = time.time()
    b.switches()
    od(t, "povolení na hotspotu: K", 5, je(k, POVOLENO))
    od(t, "povolení na hotspotu: A za routerem", 25, je(a, POVOLENO))
    over("K–V zase přes Tailscale", 20, spoj(k, v, "Tailscale"))
    over("A–V zase přes Tailscale", 20, spoj(a, v, "Tailscale"))

    print("\n5. Router se při zákazu přepojí na jiný internet", flush=True)
    zakaz("2.")
    ns("R", "ip link del wan0")
    linka("R", "wan0", "I", "jiny0")
    ns("I", "ip addr add 10.8.0.1/24 dev jiny0")
    ns("R", "ip addr add 10.8.0.2/24 dev wan0")
    ns("R", "ip route add default via 10.8.0.1")
    t = time.time()
    do("ping A -> internet jinou cestou", 10, lambda: ping("A"))
    od(t, "jiný internet za routerem: A povoleno", 90, je(a, POVOLENO))
    over("A–V po přepojení přes Tailscale", 20, spoj(a, v, "Tailscale"))
    assert internet(k) == ZAKAZ and k.kind("V") is None, f"K měl zůstat zakázaný: {internet(k)}, {k.kind('V')}"
    print("OK  K zůstal zakázaný", flush=True)

    print("\n6. Vlastní zákaz klienta", flush=True)
    k.switches(net=False)
    t = time.time()
    b.switches()
    od(t, "hotspot povolil, platí jen vlastní zákaz K", 5, je(k, (False, "")))
    drzi("vlastní zákaz K trvá", 3, je(k, (False, "")), spoj(k, v, None))
    k.switches()
    over("K si internet zase povolil", 5, je(k, POVOLENO))

    print("\n7. Firewall klienta zahazuje hledání (veřejná síť ve Windows)", flush=True)
    ns("K", "nft add table ip fw")
    ns("K", "nft add chain ip fw input '{ type filter hook input priority 0; }'")
    ns("K", "nft add rule ip fw input iifname wlan0 udp dport 28480 drop")
    ns("K", "nft add rule ip fw input iifname wlan0 udp sport 28480 drop")
    t = time.time()
    b.switches(net=False)
    od(t, "zákaz dorazil navázaným spojením: K", 5, je(k, ZAKAZ))
    t = time.time()
    b.switches()
    od(t, "povolení dorazilo navázaným spojením: K", 5, je(k, POVOLENO))
    ns("K", "nft delete table ip fw")

    print("\n8. Hotspot se spustí s obsazeným UDP portem", flush=True)
    b.stop()
    kod = "import socket,time; s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM); s.bind(('',28480)); print('drzim',flush=True); time.sleep(600)"
    drzitel = subprocess.Popen(["ip", "netns", "exec", "B", sys.executable, "-c", kod], stdout=subprocess.PIPE, text=True)
    assert drzitel.stdout.readline().strip() == "drzim"
    try:
        b.start()
        assert "UDP port je obsazený" in b.log(), "port měl být obsazený"
        over("K–B i bez hledání", 35, spoj(k, b, "LAN"))
        t = time.time()
        b.switches(net=False)
        od(t, "zákaz s obsazeným portem: K", 5, je(k, ZAKAZ))
    finally:
        drzitel.kill()
        drzitel.wait()
    over("port se po uvolnění otevřel sám", 10, lambda: "UDP port se uvolnil" in b.log())


def vypis():
    for n in NODES:
        print(f"\n--- {n.n}")
        try:
            s = n.api("state")
            print("internet:", json.dumps(s.get("internet"), ensure_ascii=False))
            print("zařízení:", json.dumps(s["peers"], ensure_ascii=False))
            print(n.log())
        except Exception as x:
            print(f"aplikace neodpovídá: {x}\n" + open(f"{TMP}/{n.n}.err").read())
    for n in "BKRADVI":
        print(f"\n--- síť {n}")
        for cmd in ("ip -br addr", "ip route show table all", "ip neigh") + (("nft list ruleset",) if n in "BR" else ()):
            print(f"$ {cmd}\n" + ns(n, cmd, check=False))


try:
    main()
    print(f"\nVšechny zkoušky hotspotu prošly za {time.time() - START:.0f} s.")
    for what, s, limit in VYSLEDKY:
        print(f"{s:6.1f} s / {limit:3} s  {what}")
except BaseException as e:
    print("\nCHYBA:", repr(e))
    vypis()
    sys.exit(1)
finally:
    for n in NODES:
        n.p.kill()
