//go:build linux && !android

package netpath

import (
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func isCellular(name string) bool {
	return strings.HasPrefix(name, "wwan") || strings.HasPrefix(name, "wwp")
}

func bindTo(fd uintptr, i Iface) error { return unix.BindToDevice(int(fd), i.Name) }

// gateways čte výchozí brány IPv4 z /proc/net/route.
func gateways() map[int]netip.Addr {
	out := map[int]netip.Addr{}
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		raw, err := hex.DecodeString(f[2])
		ifi, err2 := net.InterfaceByName(f[0])
		if err != nil || err2 != nil || len(raw) != 4 {
			continue
		}
		var b [4]byte
		binary.NativeEndian.PutUint32(b[:], binary.BigEndian.Uint32(raw))
		if a := netip.AddrFrom4(b); !a.IsUnspecified() {
			out[ifi.Index] = a
		}
	}
	return out
}
