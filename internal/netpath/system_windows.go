package netpath

import (
	"math/bits"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TODO etapa 3: poznat mobilní modem podle IfType (WWANPP).
func isCellular(string) bool { return false }

// bindTo nastaví IP_UNICAST_IF; index se u IPv4 předává v síťovém pořadí bajtů.
func bindTo(fd uintptr, i Iface) error {
	const ipUnicastIf, ipv6UnicastIf = 31, 31
	h := windows.Handle(fd)
	err4 := windows.SetsockoptInt(h, windows.IPPROTO_IP, ipUnicastIf, int(int32(bits.ReverseBytes32(uint32(i.Index)))))
	err6 := windows.SetsockoptInt(h, windows.IPPROTO_IPV6, ipv6UnicastIf, i.Index)
	if err4 != nil && err6 != nil {
		return err4
	}
	return nil
}

func gateways() map[int]netip.Addr {
	out := map[int]netip.Addr{}
	size := uint32(32 << 10)
	for range 4 {
		buf := make([]uint64, size/8+1)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return out
		}
		for a := first; a != nil; a = a.Next {
			for g := a.FirstGatewayAddress; g != nil; g = g.Next {
				if ip, ok := netip.AddrFromSlice(g.Address.IP()); ok && ip.Unmap().Is4() {
					out[int(a.IfIndex)] = ip.Unmap()
				}
			}
		}
		return out
	}
	return out
}
