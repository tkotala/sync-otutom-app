//go:build !android

package netpath

import (
	"net"
	"net/netip"
)

// System je Platform pro Windows a Linux.
type System struct{}

func (System) Interfaces() ([]Iface, error) {
	list, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	gw := gateways()
	var out []Iface
	for _, n := range list {
		if n.Flags&net.FlagUp == 0 || n.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := n.Addrs()
		if err != nil {
			continue
		}
		i := Iface{Name: n.Name, Index: n.Index, Gateway: gw[n.Index], Virtual: GuessVirtual(n.Name),
			Tunnel:   GuessTunnel(n.Name) || n.Flags&net.FlagPointToPoint != 0,
			Cellular: isCellular(n.Name)}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
					ones, _ := ipn.Mask.Size()
					i.Addrs = append(i.Addrs, netip.PrefixFrom(ip.Unmap(), ones))
				}
			}
		}
		if len(i.Addrs) > 0 {
			out = append(out, i)
		}
	}
	return out, nil
}

func (System) Bind(fd uintptr, i Iface) error { return bindTo(fd, i) }
