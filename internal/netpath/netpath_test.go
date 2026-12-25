package netpath

import (
	"net/netip"
	"testing"
)

func pfx(s string) netip.Prefix { return netip.MustParsePrefix(s) }

func TestClassify(t *testing.T) {
	ifs := []Iface{
		{Name: "tailscale0", Tunnel: true, Addrs: []netip.Prefix{pfx("100.100.1.1/32")}},
		{Name: "rmnet0", Cellular: true, Addrs: []netip.Prefix{pfx("10.20.0.5/16")}},
		{Name: "wlan0", Addrs: []netip.Prefix{pfx("192.168.43.17/24"), pfx("fe80::1/64")}},
	}
	for a, want := range map[string]Kind{
		"192.168.43.1": LAN, "::ffff:192.168.43.9": LAN, "192.168.1.5": Other, // jiná síť může vést přes podsíť Tailscale
		"100.100.1.41": Tailscale, "fd7a:115c:a1e0::5": Tailscale,
		"10.20.0.9": Other, "8.8.8.8": Other, "127.0.0.1": Tailscale, "fe80::2%wlan0": LAN, "fe80::2%rmnet0": Other, "fe80::2": Other,
	} {
		if k, _ := Classify(netip.MustParseAddr(a), ifs); k != want {
			t.Errorf("%s: %v, čekám %v", a, k, want)
		}
	}
}

func TestSwitches(t *testing.T) {
	for _, c := range []struct {
		s     Switches
		k     Kind
		local bool
		ok    bool
	}{
		{Switches{LAN: true}, LAN, false, true},
		{Switches{LAN: true}, Tailscale, true, false},
		{Switches{Tailscale: true}, LAN, false, false},
		{Switches{Tailscale: true}, Tailscale, false, false},
		{Switches{Tailscale: true}, Tailscale, true, true},
		{Switches{Tailscale: true, Internet: true}, Tailscale, false, true},
		{Doma, Other, true, false},
	} {
		if (c.s.Allowed(c.k, c.local) == "") != c.ok {
			t.Errorf("%+v", c)
		}
	}
}

func TestScanAndBroadcast(t *testing.T) {
	if n := len(ScanTargets(Iface{Addrs: []netip.Prefix{pfx("10.0.5.7/16")}})); n != 253 {
		t.Errorf("/16 má projít jen místní /24, je %d", n)
	}
	if n := len(ScanTargets(Iface{Addrs: []netip.Prefix{pfx("172.20.10.2/28")}})); n != 13 {
		t.Errorf("/28: %d", n)
	}
	if n := len(ScanTargets(Iface{Tunnel: true, Addrs: []netip.Prefix{pfx("10.0.5.7/24")}})); n != 0 {
		t.Error("VPN se nemá procházet")
	}
	if b, _ := Broadcast(pfx("172.20.10.2/28")); b.String() != "172.20.10.15" {
		t.Error(b)
	}
}

func TestCaptured(t *testing.T) {
	split := []Iface{{Tunnel: true, Routes: []netip.Prefix{pfx("100.64.0.0/10")}}}
	exit := []Iface{{Tunnel: true, Routes: []netip.Prefix{pfx("0.0.0.0/0")}}}
	a := netip.MustParseAddr("192.168.43.1")
	if CapturedByVPN(a, split) || !CapturedByVPN(a, exit) {
		t.Error("výstupní uzel pohltí místní síť, dělený tunel ne")
	}
}
