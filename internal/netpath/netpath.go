// Package netpath rozhoduje, jakého druhu je cesta k adrese a zda ji přepínače dovolují.
package netpath

import (
	"net/netip"
	"strings"
)

type Kind int

const (
	Other     Kind = iota // nepoužije se
	Bluetooth             // jen složky, které ho mají zapnutý, a jen malé soubory
	Tailscale             // 100.64.0.0/10, fd7a:115c:a1e0::/48
	LAN                   // přímo připojená síť; vyšší hodnota = lepší cesta
)

func (k Kind) String() string {
	return [...]string{"jiná síť", "Bluetooth", "Tailscale", "LAN"}[k]
}

var (
	ts4 = netip.MustParsePrefix("100.64.0.0/10")
	ts6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

func IsTailscale(a netip.Addr) bool { a = a.Unmap(); return ts4.Contains(a) || ts6.Contains(a) }

// Iface je síťové rozhraní, jak ho vidí systém.
type Iface struct {
	Name     string         `json:"name"`
	Index    int            `json:"index"`
	Addrs    []netip.Prefix `json:"addrs"`
	Gateway  netip.Addr     `json:"gateway,omitzero"`
	Tunnel   bool           `json:"tunnel,omitempty"`   // VPN
	Cellular bool           `json:"cellular,omitempty"` // mobilní data
	Virtual  bool           `json:"virtual,omitempty"`  // docker apod.: nehledá se v něm
	Routes   []netip.Prefix `json:"routes,omitempty"`   // jen u VPN na Androidu: co pohltí
}

func (i Iface) Local() bool { return !i.Tunnel && !i.Cellular }

// Platform dodává to, co Go na Androidu samo nezjistí.
type Platform interface {
	Interfaces() ([]Iface, error)
	// Bind připne nepřipojený soket na rozhraní, aby ho nepohltila VPN.
	Bind(fd uintptr, i Iface) error
}

// GuessTunnel pozná VPN podle názvu rozhraní.
func GuessTunnel(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"tailscale", "tun", "tap", "wg", "utun", "ppp", "zt", "ipsec", "nordlynx", "wireguard"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

func GuessVirtual(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"docker", "br-", "veth", "virbr", "lxdbr", "lxcbr", "vethernet (wsl", "vethernet (default"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// Classify určí druh cesty k adrese a rozhraní, přes které vede.
func Classify(a netip.Addr, ifs []Iface) (Kind, *Iface) {
	a = a.Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() {
		return Other, nil
	}
	if a.IsLinkLocalUnicast() && a.Is6() {
		for i := range ifs {
			if ifs[i].Local() && a.Zone() != "" && a.Zone() == ifs[i].Name {
				return LAN, &ifs[i]
			}
		}
		return Other, nil
	}
	bare := a.WithZone("")
	for i := range ifs {
		if !ifs[i].Local() {
			continue
		}
		for _, p := range ifs[i].Addrs {
			if p.Bits() < p.Addr().BitLen() && p.Masked().Contains(bare) {
				return LAN, &ifs[i]
			}
		}
	}
	// Spojení z vlastního zařízení předává místní prostředník, typicky Tailscale
	// běžící bez tunelu (Debian v telefonu). Odkud doopravdy přišlo, nevíme, proto
	// pro něj platí přísnější pravidla Tailscale, nikdy LAN.
	if IsTailscale(bare) || a.IsLoopback() {
		return Tailscale, nil
	}
	return Other, nil
}

// CapturedByVPN řekne, zda by nepřipnutý soket k adrese mohl odejít do VPN.
func CapturedByVPN(a netip.Addr, ifs []Iface) bool {
	for _, i := range ifs {
		if !i.Tunnel {
			continue
		}
		for _, r := range i.Routes {
			if r.Contains(a.Unmap().WithZone("")) {
				return true
			}
		}
	}
	return false
}

type Switches struct {
	LAN       bool `json:"lan"`
	Tailscale bool `json:"tailscale"`
	Internet  bool `json:"internet"`
}

// Doma: vše zapnuto.
var Doma = Switches{LAN: true, Tailscale: true, Internet: true}

// Allowed vrátí prázdný text, když se cesta smí použít, jinak důvod.
// tsLocal říká, zda Tailscale k té adrese prokazatelně vede přímo v místní síti.
func (s Switches) Allowed(k Kind, tsLocal bool) string {
	switch k {
	case LAN:
		if !s.LAN {
			return "LAN je vypnutá"
		}
	case Tailscale:
		if !s.Tailscale {
			return "Tailscale je vypnutý"
		}
		if !s.Internet && !tsLocal {
			return "Internet je vypnutý a nejde prokázat, že Tailscale vede jen místní sítí"
		}
	default:
		return "adresa není v místní síti ani v Tailscale"
	}
	return ""
}

// ScanTargets vrátí adresy místní /24 kolem vlastní adresy (u menší sítě jen tu menší).
func ScanTargets(i Iface) []netip.Addr {
	var out []netip.Addr
	if !i.Local() || i.Virtual {
		return nil
	}
	for _, p := range i.Addrs {
		if !p.Addr().Is4() || p.Addr().IsLinkLocalUnicast() || p.Bits() >= 31 {
			continue
		}
		bits := max(p.Bits(), 24)
		net := netip.PrefixFrom(p.Addr(), bits).Masked()
		for a := net.Addr().Next(); net.Contains(a); a = a.Next() {
			if a != p.Addr() && net.Contains(a.Next()) { // poslední je broadcast
				out = append(out, a)
			}
		}
	}
	return out
}

// Broadcast vrátí broadcastovou adresu sítě IPv4.
func Broadcast(p netip.Prefix) (netip.Addr, bool) {
	if !p.Addr().Is4() || p.Bits() >= 31 {
		return netip.Addr{}, false
	}
	b := p.Addr().As4()
	for i := p.Bits(); i < 32; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	return netip.AddrFrom4(b), true
}
