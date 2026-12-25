#!/usr/bin/env python3
"""Zkoušky sítě ve jmenných prostorech Linuxu. Spouští se jako root, jen v GitHub Actions.

H = telefon vysílající hotspot (192.168.43.1), C = klient hotspotu. Internet neexistuje.
tailscale0 je napodobenina: druhá linka s adresami 100.64.0.0/10 a názvem VPN.
"""
import json, re, sys, time

from spolecne import NODES, TMP, Node, both, do, hotovo, ns, over, pid, progress, send, sh, start_send


def main():
    for n in "HC":
        sh(f"ip netns add {n}")
        ns(n, "ip link set lo up")
    sh("ip link add wlanH type veth peer name wlanC; ip link add tsH type veth peer name tsC")
    for n in "HC":
        sh(f"ip link set wlan{n} netns {n}; ip link set ts{n} netns {n}")
        ns(n, f"ip link set wlan{n} name wlan0")
        ns(n, f"ip link set ts{n} name tailscale0")
        ns(n, "ip link set wlan0 up")
    ns("H", "ip addr add 192.168.43.1/24 dev wlan0")
    ns("C", "ip addr add 192.168.43.17/24 dev wlan0")
    ns("C", "ip route add default via 192.168.43.1")
    # Hotspot, který nepouští broadcast ani multicast.
    for n in "HC":
        ns(n, "nft add table inet z")
        ns(n, "nft add chain inet z i '{ type filter hook input priority 0; }'")
        ns(n, "nft add rule inet z i meta pkttype '{ broadcast, multicast }' drop")

    h, c = Node("H"), Node("C")
    c.api("rescan", {})
    over("hotspot bez internetu a bez multicastu: nalezení", 10, lambda: c.api("state")["nearby"])
    code = h.api("code", {})
    c.api("pair", {"qr": code["text"]})
    over("spojení po spárování QR", 10, both(h, c, "LAN"))

    # Klient se připojí k hotspotu s jinou adresou.
    ns("C", "ip link set wlan0 down")
    ns("C", "ip addr flush dev wlan0")
    do("ztráta spojení", 25, lambda: c.kind() is None and h.kind() is None)
    time.sleep(3)
    ns("C", "ip addr add 192.168.43.99/24 dev wlan0")
    ns("C", "ip link set wlan0 up")
    ns("C", "ip route add default via 192.168.43.1")
    over("nová adresa po připojení k hotspotu", 10, both(h, c, "LAN"))

    # VPN se zmocní veškerého provozu (výstupní uzel), LAN musí jít dál přímo.
    for n, a in (("H", "100.70.0.1"), ("C", "100.70.0.2")):
        ns(n, f"ip addr add {a}/32 dev tailscale0")
        ns(n, "ip link set tailscale0 up")
        ns(n, "ip route add 100.64.0.0/10 dev tailscale0")
        ns(n, "ip route add default dev tailscale0 table 52")
        ns(n, "ip rule add pref 100 table 52")
    assert "tailscale0" in ns("C", "ip route get 192.168.43.1"), "napodobenina VPN nepohltila místní síť"
    c.stop(); c.start()
    over("VPN přes vše: spojení dál místní sítí", 10, both(h, c, "LAN"))
    rx = lambda: int(ns("C", "cat /sys/class/net/tailscale0/statistics/tx_bytes"))
    before = rx()
    send(c, h, 30)
    assert rx() - before < 2_000_000, "data šla přes VPN místo LAN"
    print("OK  VPN přes vše: data nešla tunelem", flush=True)

    # LAN zmizí uprostřed přenosu -> Tailscale -> LAN se vrátí.
    c.api("addr", {"peer": c.api("state")["peers"][0]["id"], "addr": "100.70.0.1"})
    for n in "HC":
        ns(n, "tc qdisc add dev wlan0 root tbf rate 80mbit burst 256k latency 100ms")
        ns(n, "tc qdisc add dev tailscale0 root tbf rate 80mbit burst 256k latency 100ms")
    name = start_send(c, h, 150)
    do("přenos běží", 20, lambda: progress(h, name) > 20e6)
    ns("C", "ip link set wlan0 down")
    over("LAN zmizela uprostřed přenosu: přechod na Tailscale", 20, both(h, c, "Tailscale"))
    do("přenos pokračuje přes Tailscale", 20, lambda: progress(h, name) > 50e6)
    ns("C", "ip link set wlan0 up")
    ns("C", "ip route add default via 192.168.43.1", check=False)
    over("LAN se vrátila: návrat na místní cestu", 35, both(h, c, "LAN"))
    over("přenos přes tři cesty dokončen v pořádku", 60, lambda: hotovo(h, name))

    # Internet vypnutý: bez důkazu místní cesty se Tailscale nepoužije.
    h.switches(net=False); c.switches(net=False)
    ns("C", "ip link set wlan0 down")
    do("ztráta spojení", 25, lambda: c.kind() is None and h.kind() is None)
    t = time.time()
    while time.time() - t < 12:
        assert c.kind() is None and h.kind() is None, "Tailscale použit i s vypnutým internetem"
        time.sleep(0.5)
    print("OK  Internet vypnutý: Tailscale se bez důkazu nepoužil", flush=True)
    h.switches(); c.switches()
    over("Internet zapnutý: Tailscale zase jde", 15, both(h, c, "Tailscale"))

    for n in (h, c):
        rss = int(re.search(r"VmRSS:\s+(\d+)", open(f"/proc/{pid(n)}/status").read())[1]) // 1024
        print(f"    paměť {n.n}: {rss} MB")


try:
    main()
    print("\nVšechny zkoušky sítě prošly.")
except BaseException as e:
    print("\nCHYBA:", repr(e))
    for n in "HC":
        print(f"--- síť {n}")
        for cmd in ("ss -tlnp", "ss -tnp state connected not src 127.0.0.1", "ip -br addr", "ip rule", "ip route show table all", "nstat -az IpExtInNoRoutes TcpExtListenDrops TcpExtIPReversePathFilter",
                    "sysctl net.ipv4.conf.all.rp_filter net.ipv4.conf.wlan0.rp_filter", "timeout 6 tcpdump -nli any -c 12 tcp port 28480"):
            print(f"$ {cmd}\n" + ns(n, cmd, check=False))
    for n in NODES:
        try:
            print(f"\n--- log {n.n}\n{n.log()}\n{json.dumps(n.api('state')['peers'], ensure_ascii=False)}")
        except Exception as x:
            print(f"--- log {n.n} nejde: {x}", open(f"{TMP}/{n.n}.err").read())
    sys.exit(1)
finally:
    for n in NODES:
        n.p.kill()
