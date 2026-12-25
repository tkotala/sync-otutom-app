//go:build !windows

package netpath

import (
	"context"
	"net/netip"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// hopFrom pošle UDP a odpověď ICMP přečte z chybové fronty soketu; na to nejsou potřeba práva.
func hopFrom(ctx context.Context, p Platform, i Iface, src netip.Addr, ttl int) (netip.Addr, error) {
	none := netip.Addr{}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return none, err
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_TTL, ttl); err != nil {
		return none, err
	}
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_RECVERR, 1); err != nil {
		return none, err
	}
	if err := p.Bind(uintptr(fd), i); err != nil {
		return none, err
	}
	if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: src.As4()}); err != nil {
		return none, err
	}
	if err := unix.Sendto(fd, []byte{0}, 0, &unix.SockaddrInet4{Port: 33434, Addr: hopTarget.As4()}); err != nil {
		return none, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		wait := 50 * time.Millisecond // po tolika se hlídá zrušení ctx
		if d, ok := ctx.Deadline(); ok {
			wait = max(min(wait, time.Until(d)), time.Millisecond)
		}
		// POLLERR se hlásí vždy, i když se o něj nežádá.
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd)}}, int(wait.Milliseconds()))
		if err != nil && err != unix.EINTR {
			return none, err
		}
		if n < 1 {
			continue
		}
		var data, oob [512]byte
		_, oobn, _, _, err := unix.Recvmsg(fd, data[:], oob[:], unix.MSG_ERRQUEUE)
		if err == unix.EAGAIN {
			// Chyba soketu mimo frontu (třeba zmizelé rozhraní); přečtením se smaže.
			if e, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR); err == nil && e != 0 {
				return none, unix.Errno(e)
			}
			continue
		}
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return none, err
		}
		if a, ok := offender(oob[:oobn]); ok {
			return a, nil
		}
	}
}

// offender najde v řídicích datech odesílatele ICMP „time exceeded“ nebo „unreachable“.
func offender(oob []byte) (netip.Addr, bool) {
	const (
		eeSize               = int(unsafe.Sizeof(unix.SockExtendedErr{})) // za ní leží sockaddr_in
		unreachable, expired = 3, 11
	)
	msgs, _ := unix.ParseSocketControlMessage(oob)
	for _, m := range msgs {
		if m.Header.Level != unix.IPPROTO_IP || m.Header.Type != unix.IP_RECVERR || len(m.Data) < eeSize+8 {
			continue
		}
		ee := (*unix.SockExtendedErr)(unsafe.Pointer(&m.Data[0]))
		if ee.Origin == unix.SO_EE_ORIGIN_ICMP && (ee.Type == unreachable || ee.Type == expired) {
			return netip.AddrFrom4([4]byte(m.Data[eeSize+4 : eeSize+8])), true
		}
	}
	return netip.Addr{}, false
}
