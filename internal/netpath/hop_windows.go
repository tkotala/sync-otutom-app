package netpath

import (
	"context"
	"encoding/binary"
	"net/netip"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi        = windows.NewLazySystemDLL("iphlpapi.dll")
	icmpCreateFile  = iphlpapi.NewProc("IcmpCreateFile")
	icmpCloseHandle = iphlpapi.NewProc("IcmpCloseHandle")
	icmpSendEcho2Ex = iphlpapi.NewProc("IcmpSendEcho2Ex")
)

// IP_OPTION_INFORMATION
type ipOptions struct {
	TTL, TOS, Flags, Size uint8
	Data                  uintptr
}

// ICMP_ECHO_REPLY; adresa je v síťovém pořadí bajtů.
type icmpReply struct {
	Address            [4]byte
	Status, RTT        uint32
	DataSize, Reserved uint16
	Data               uintptr
	Options            ipOptions
}

// hopFrom pošle ping přes systémové ICMP; rozhraní určuje zdrojová adresa.
// Volání nejde přerušit, skončí nejpozději v termínu ctx (bez termínu za sekundu).
func hopFrom(ctx context.Context, _ Platform, _ Iface, src netip.Addr, ttl int) (netip.Addr, error) {
	none := netip.Addr{}
	wait := time.Second
	if d, ok := ctx.Deadline(); ok {
		wait = max(time.Until(d), time.Millisecond)
	}
	h, _, err := icmpCreateFile.Call()
	if windows.Handle(h) == windows.InvalidHandle {
		return none, err
	}
	defer icmpCloseHandle.Call(h)

	raw := func(a netip.Addr) uintptr { b := a.As4(); return uintptr(binary.NativeEndian.Uint32(b[:])) }
	opt := ipOptions{TTL: uint8(ttl)}
	var buf struct {
		icmpReply
		_ [256]byte // místo pro data, chybu ICMP a IO_STATUS_BLOCK
	}
	n, _, err := icmpSendEcho2Ex.Call(h, 0, 0, 0, raw(src), raw(hopTarget), 0, 0,
		uintptr(unsafe.Pointer(&opt)), uintptr(unsafe.Pointer(&buf)), unsafe.Sizeof(buf), uintptr(wait.Milliseconds()))
	switch buf.Status {
	case 11002, 11003, 11004, 11005, 11013: // nedostupná síť, počítač, protokol, port; vypršelo TTL
		if a := netip.AddrFrom4(buf.Address); !a.IsUnspecified() {
			return a, nil
		}
	}
	if n == 0 {
		return none, err
	}
	return none, errNoHop
}
