//go:build !linux || android

package node

import (
	"context"
	"fmt"
	"net"
)

// listenMain bez MPTCP, jehož podspojení by mohla jít mimo povolenou cestu.
func listenMain(port int) (net.Listener, error) {
	var lc net.ListenConfig
	lc.SetMultipathTCP(false)
	return lc.Listen(context.Background(), "tcp", fmt.Sprintf(":%d", port))
}

// listenIfaces je potřeba jen na Linuxu. Android odpovídá sítí, kterou spojení
// přišlo, sám; Windows se ověří v Diagnostice.
func (n *Node) listenIfaces() {}
