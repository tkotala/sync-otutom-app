//go:build linux && !android

package node

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"
)

// listenConfig vypíná MPTCP, které Go u naslouchání zapíná samo: připnutí na
// rozhraní u něj není spolehlivé a další podspojení by mohla jít mimo povolenou cestu.
func listenConfig(iface string) net.ListenConfig {
	lc := net.ListenConfig{Control: reusePort(iface)}
	lc.SetMultipathTCP(false)
	return lc
}

func reusePort(iface string) func(string, string, syscall.RawConn) error {
	return func(_, _ string, rc syscall.RawConn) error {
		var e error
		err := rc.Control(func(fd uintptr) {
			if e = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1); e == nil && iface != "" {
				e = unix.BindToDevice(int(fd), iface)
			}
		})
		if err != nil {
			return err
		}
		return e
	}
}

// listenMain nejdřív zkusí port bez sdílení, aby se poznala druhá běžící kopie.
func listenMain(port int) (net.Listener, error) {
	for try := 0; ; try++ {
		probe, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			return nil, err
		}
		p := probe.Addr().(*net.TCPAddr).Port
		probe.Close()
		lc := listenConfig("")
		ln, err := lc.Listen(context.Background(), "tcp", fmt.Sprintf(":%d", p))
		if err == nil || port != 0 || try == 5 { // náhodný port (zkoušky) mohl mezitím dostat někdo jiný
			return ln, err
		}
	}
}

// listenIfaces poslouchá navíc na každé místní adrese IPv4 zvlášť, připnuté na
// její rozhraní. Bez toho systém na spojení z LAN odpovídá podle tabulky tras,
// tedy třeba do VPN. Samotné připnutí nestačí: konkrétní adresu hledá jádro jako
// první, mezi dvěma obecnými sokety by mohlo vybrat ten nepřipnutý.
func (n *Node) listenIfaces() {
	if n.lnIf == nil {
		n.lnIf = map[string]net.Listener{}
	}
	want := map[string]bool{}
	for _, i := range n.interfaces() {
		if !i.Local() || i.Virtual {
			continue
		}
		for _, p := range i.Addrs {
			if !p.Addr().Is4() {
				continue
			}
			key := fmt.Sprintf("%s#%d %s", i.Name, i.Index, p.Addr())
			want[key] = true
			if n.lnIf[key] != nil {
				continue
			}
			lc := listenConfig(i.Name)
			l, err := lc.Listen(context.Background(), "tcp4", netip.AddrPortFrom(p.Addr(), uint16(n.port)).String())
			if err != nil {
				n.log.Log("naslouchání na %s: %v", i.Name, err)
				continue
			}
			n.lnIf[key] = l
			go n.acceptLoop(l)
		}
	}
	for k, l := range n.lnIf {
		if !want[k] {
			l.Close()
			delete(n.lnIf, k)
		}
	}
}
