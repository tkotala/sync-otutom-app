package node

import (
	"encoding/json"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

func say(t *testing.T, id *identity.Identity, st statement) []byte {
	t.Helper()
	body, _ := json.Marshal(st)
	key, sig, err := id.Sign(append([]byte(signContext), body...))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(inetPacket{Body: body, Key: key, Sig: sig})
	return b
}

// wlanPlatform přidá místní síť s bránou; adresy neexistují, nic se po ní neodešle.
type wlanPlatform struct{ fakePlatform }

func (p wlanPlatform) Interfaces() ([]netpath.Iface, error) {
	l, _ := p.fakePlatform.Interfaces()
	return append(l, netpath.Iface{Name: "wlan0", Gateway: netip.MustParseAddr("192.168.1.1"), Addrs: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}}), nil
}

func TestHotspotDecidesInternet(t *testing.T) {
	d := t.TempDir()
	n := startOn(t, d, "A", wlanPlatform{})
	hot, _ := identity.LoadOrCreate(t.TempDir())
	other, _ := identity.LoadOrCreate(t.TempDir())
	up, stranger := netip.MustParseAddrPort("192.168.43.1:28480"), netip.MustParseAddrPort("192.168.1.9:28480")
	n.inet.mu.Lock()
	for _, u := range n.inet.links { // druhý skok by jinak zjistil až probe
		u.hops[up.Addr()] = 2
	}
	n.inet.mu.Unlock()
	by := func() string { return n.net.Load().by }
	tell := func(id *identity.Identity, from netip.AddrPort, st statement) {
		st.Name, st.Port = "Mobil", 28480
		if !st.Internet {
			st.By = "Mobil"
		}
		n.onExtra(say(t, id, st), from, nil)
	}
	check := func(what, want string) {
		t.Helper()
		if by() != want {
			t.Fatalf("%s: zákaz od %q, čekám %q", what, by(), want)
		}
	}
	tell(hot, stranger, statement{Sent: 1})
	check("zařízení mimo cestu do internetu nerozhoduje", "")
	tell(hot, up, statement{Sent: 100_000})
	check("zákaz od nespárovaného hotspotu za routerem", "Mobil")
	if k, i := n.classify(up.Addr()); k != netpath.LAN || i == nil || i.Name != "wlan0" {
		t.Fatal("hotspot za routerem má platit za místní síť")
	}
	if n.internetOK() {
		t.Fatal("internet má být zakázaný")
	}
	tell(hot, up, statement{Internet: true, Sent: 99_000})
	check("starší zpráva zákaz neruší", "Mobil")
	tell(other, up, statement{Internet: true, Sent: 200_000})
	check("povolení od někoho jiného", "Mobil")
	forged := say(t, other, statement{Name: "Mobil", Port: 28480, Internet: true, Sent: 300_000})
	var p inetPacket
	json.Unmarshal(forged, &p)
	p.Key, _, _ = hot.Sign(nil)
	forged, _ = json.Marshal(p)
	n.onExtra(forged, up, nil)
	check("falešný podpis", "Mobil")

	// Zákaz přežije ukončení aplikace.
	var c Config
	until(t, "uložení zákazu", 5*time.Second, func() bool { c, _ = loadConfig(n.dir, Config{}); return len(c.Bans) == 1 })
	c.Port, c.Name, c.Log.Off = 0, "B", true
	os.MkdirAll(d+"/kopie/cfg", 0o700)
	if err := saveConfig(d+"/kopie/cfg", c); err != nil {
		t.Fatal(err)
	}
	m := startOn(t, d+"/kopie", "B", wlanPlatform{})
	if m.net.Load().by != "Mobil" {
		t.Fatal("zákaz se po spuštění nevrátil")
	}

	tell(hot, up, statement{Internet: true, Sent: 100_001})
	check("povolení od téhož hotspotu", "")
	tell(hot, up, statement{Sent: 100_000})
	check("přehraný starý zákaz", "")

	// Vlastní vypnutí se hlásí dál jako naše, převzatý zákaz pod jménem původce.
	open := func() statement {
		var p inetPacket
		json.Unmarshal(n.inetSay("x"), &p)
		st, id, err := openStatement(p)
		if err != nil || id != n.ID() || st.Nonce != "x" {
			t.Fatal("vlastní zpráva nejde ověřit", err)
		}
		return st
	}
	if st := open(); !st.Internet || st.By != "" {
		t.Fatal("má hlásit povoleno")
	}
	tell(hot, up, statement{Sent: 100_002})
	if st := open(); st.Internet || st.By != "Mobil" {
		t.Fatal("převzatý zákaz se má předat dál")
	}
	n.sw.Store(&netpath.Switches{LAN: true, Tailscale: true})
	if st := open(); st.Internet || st.By != "A" {
		t.Fatal("vlastní zákaz se má hlásit vlastním jménem")
	}
}
