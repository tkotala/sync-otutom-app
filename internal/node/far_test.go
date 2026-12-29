package node

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

type farNet struct {
	fakePlatform
	ifs []netpath.Iface
}

func (p farNet) Interfaces() ([]netpath.Iface, error) { return p.ifs, nil }

// Verze z obchodu smí poslat heslo jen tunelem Tailscale; adresa 100.64.0.0/10 bez tunelu může patřit operátorovi.
func TestFarJenPresTailscale(t *testing.T) {
	pfx := netip.MustParsePrefix
	wifi := netpath.Iface{Name: "wlan0", Addrs: []netip.Prefix{pfx("192.168.1.5/24")}}
	tun := netpath.Iface{Name: "tun0", Tunnel: true, Addrs: []netip.Prefix{pfx("100.101.1.1/32")}}
	jinaVPN := netpath.Iface{Name: "tun0", Tunnel: true, Addrs: []netip.Prefix{pfx("10.8.0.2/24")}}
	oper := netpath.Iface{Name: "rmnet0", Cellular: true, Addrs: []netip.Prefix{pfx("100.70.1.1/30")}}
	for _, x := range []struct {
		name string
		ifs  []netpath.Iface
		addr string
		ok   bool
	}{
		{"Tailscale", []netpath.Iface{wifi, tun}, "100.101.102.103:28482", true},
		{"místní síť", []netpath.Iface{wifi, tun}, "192.168.1.10:28482", false},
		{"veřejná", []netpath.Iface{wifi, tun}, "8.8.8.8:28482", false},
		{"vypnutý Tailscale", []netpath.Iface{wifi}, "100.101.102.103:28482", false},
		{"adresa operátora", []netpath.Iface{oper}, "100.70.1.2:28482", false},
		{"jiná VPN", []netpath.Iface{wifi, jinaVPN}, "100.101.102.103:28482", false},
	} {
		n := startOn(t, t.TempDir(), "A", farNet{ifs: x.ifs})
		a, err := n.farOverTailscale(context.Background(), x.addr)
		if x.ok != (err == nil) || x.ok && a != x.addr || !x.ok && !errors.Is(err, errFarStore) {
			t.Errorf("%s: %q %v", x.name, a, err)
		}
		n.store = true
		if !x.ok { // celou cestou až k uživateli, nic se neodešle
			if err := n.SetFar(FarInput{Addr: x.addr, Password: "tajné heslo"}); err == nil || err.Error() != errFarStore.Error() {
				t.Errorf("%s: SetFar %v", x.name, err)
			}
		}
	}
}
