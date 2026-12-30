package node

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

const (
	pingEvery   = 5 * time.Second
	deadAfter   = 15 * time.Second
	checkWait   = 5 * time.Second // méně než čekání protějšku na odpověď
	dialTimeout = 5 * time.Second
	lanTimeout  = 3 * time.Second
	helloMax    = 64 << 10
)

// timedConn ukončí spojení, na kterém se 15 s nic nepohnulo.
type timedConn struct{ net.Conn }

func (c timedConn) Read(b []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(deadAfter))
	return c.Conn.Read(b)
}

func (c timedConn) Write(b []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(deadAfter))
	return c.Conn.Write(b)
}

type want struct {
	t   *outgoing
	idx uint32
}

// conn je jedno ověřené spojení. Čte jedno vlákno a píše jedno vlákno; čtení
// nikdy nečeká na zápis, jinak by se dvě strany mohly vzájemně zablokovat.
type conn struct {
	n     *Node
	p     *peer
	tls   *tls.Conn
	kind  netpath.Kind
	iface string
	local netip.Addr
	raddr netip.AddrPort
	since time.Time
	seq   uint64
	dial  bool
	rtt   atomic.Int64

	ctrl  chan wire.Msg
	wants chan want
	gets  chan wire.Msg // vyžádané bloky složek
	data  chan []byte   // načtené bloky složek k odeslání
	slow  chan struct{} // u Bluetooth: kolik bloků smí být na cestě naráz
	stop  chan struct{}
	once  sync.Once
}

func (c *conn) send(m wire.Msg) {
	select {
	case c.ctrl <- m:
	case <-c.stop:
	default:
		c.close("druhá strana nestíhá přijímat")
	}
}

func (c *conn) close(why string) {
	c.once.Do(func() {
		close(c.stop)
		c.tls.NetConn().Close()
		c.n.dropConn(c, why)
	})
}

func (c *conn) closed() bool {
	select {
	case <-c.stop:
		return true
	default:
		return false
	}
}

func (c *conn) writeLoop() {
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	var sent time.Time
	var err error
	for err == nil {
		// Řízení má přednost před daty.
		select {
		case m := <-c.ctrl:
			err = wire.WriteMsg(c.tls, m)
			continue
		default:
		}
		select {
		case <-c.stop:
			return
		case m := <-c.ctrl:
			err = wire.WriteMsg(c.tls, m)
		case <-ping.C:
			sent = time.Now()
			err = wire.WriteMsg(c.tls, wire.Msg{T: "ping", Size: sent.UnixNano()})
		case b := <-c.data:
			err = wire.Write(c.tls, wire.Block, b)
		case w := <-c.wants:
			err = c.n.sendBlock(c, w)
		}
	}
	c.close("zápis: " + human(err))
}

func (c *conn) readLoop() {
	for {
		k, b, err := wire.Read(c.tls, wire.MaxJSON)
		if err != nil {
			c.close(human(err))
			return
		}
		if k == wire.Block {
			if len(b) < 12 {
				c.close("vadný blok")
				return
			}
			if id := blockID(b[:8]); !c.n.gotFolderBlock(c, id, b[12:]) {
				c.n.gotBlock(c, id, binary.BigEndian.Uint32(b[8:12]), b[12:])
			}
			continue
		}
		var m wire.Msg
		if json.Unmarshal(b, &m) != nil {
			c.close("vadná zpráva")
			return
		}
		switch m.T {
		case "ping":
			c.send(wire.Msg{T: "pong", Size: m.Size})
		case "pong":
			c.rtt.Store(time.Now().UnixNano() - m.Size)
		case "name":
			c.n.renamed(c.p, m.Name)
		case "inet":
			if c.kind == netpath.LAN {
				c.n.onExtra(m.Data, c.raddr, func([]byte) {})
			}
		default:
			if !c.n.releaseMsg(c, m) && !c.n.folderMsg(c, m) {
				c.n.transferMsg(c, m)
			}
		}
	}
}

// ---- navázání ----

type attemptError struct {
	msg string
	err error
}

func (e attemptError) Error() string {
	if e.err == nil {
		return e.msg
	}
	return e.msg + " (" + e.err.Error() + ")"
}
func (e attemptError) Unwrap() error { return e.err }

// dialRaw naváže TLS a vrátí skutečné ID druhé strany.
func (n *Node) dialRaw(ctx context.Context, ap netip.AddrPort) (*tls.Conn, identity.ID, netpath.Kind, string, error) {
	kind, _ := n.classify(ap.Addr())
	if why := n.allowed(kind, ap.Addr()); why != "" {
		return nil, "", kind, "", errors.New(why)
	}
	raw, kind, name, err := n.dialTCP(ctx, ap)
	if err != nil {
		return nil, "", kind, name, err
	}
	t, id, err := n.handshake(ctx, raw, false)
	return t, id, kind, name, err
}

// dialTCP naváže spojení připnuté na správné rozhraní. Zda smí, posoudí volající.
func (n *Node) dialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, netpath.Kind, string, error) {
	ifs := n.interfaces()
	kind, ifc := n.classify(ap.Addr())
	name := ""
	d := net.Dialer{Timeout: dialTimeout, KeepAlive: -1}
	if kind == netpath.LAN {
		d.Timeout = lanTimeout // na čerstvě připojeném hotspotu se první pokus často ztratí, radši zkusit znovu
	}
	d.SetMultipathTCP(false)
	var bindErr error
	if ifc != nil {
		name = ifc.Name
		d.Control = func(_, _ string, rc syscall.RawConn) error {
			var refuse error
			if err := rc.Control(func(fd uintptr) {
				if bindErr = n.plat.Bind(fd, *ifc); bindErr != nil && netpath.CapturedByVPN(ap.Addr(), ifs) {
					refuse = attemptError{"VPN blokuje místní síť", bindErr}
				}
			}); err != nil {
				return err
			}
			return refuse
		}
	}
	raw, err := d.DialContext(ctx, "tcp", ap.String())
	if err != nil {
		var ae attemptError
		switch {
		case errors.As(err, &ae):
			err = ae
		case bindErr != nil:
			err = attemptError{human(err), errors.Join(fmt.Errorf("soket nešel připnout na %s: %w", name, bindErr), err)} // s VPN běžné, patří jen do logu
		default:
			err = attemptError{human(err), err}
		}
		return nil, kind, name, err
	}
	return raw, kind, name, nil
}

func (n *Node) handshake(ctx context.Context, raw net.Conn, server bool) (*tls.Conn, identity.ID, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var t *tls.Conn
	if server {
		t = tls.Server(timedConn{raw}, n.id.TLS())
	} else {
		t = tls.Client(timedConn{raw}, n.id.TLS())
	}
	if err := t.HandshakeContext(ctx); err != nil {
		raw.Close()
		if errors.Is(err, io.EOF) || isErrno(err, eReset...) { // druhá strana nás odmítla, o jiný program jít nemusí
			return nil, "", attemptError{"druhá strana spojení ukončila", err}
		}
		return nil, "", attemptError{"port odpovídá, ale není to Sync OtuTom", err}
	}
	id, err := identity.PeerID(t.ConnectionState())
	if err == nil && id == n.id.ID {
		err = errors.New("adresa vede na toto zařízení")
	}
	if err != nil {
		raw.Close()
	}
	return t, id, err
}

func (n *Node) hello(pair bool) wire.Msg {
	n.mu.Lock()
	defer n.mu.Unlock()
	return wire.Msg{T: "hello", Name: n.cfg.Name, Port: n.port, Addrs: n.ownAddrs(), Pair: pair, Ver: n.version, Plat: n.relPlat(), Gen: n.cfg.Gen}
}

// connect ověří ID na adrese a vymění hello. Vrací hotové spojení.
func (n *Node) connect(ctx context.Context, p *peer, ap netip.AddrPort) (*conn, error) {
	t, id, kind, ifn, err := n.dialRaw(ctx, ap)
	if err != nil {
		return nil, err
	}
	if id != p.id {
		t.NetConn().Close()
		return nil, errWrongDevice
	}
	stop := context.AfterFunc(ctx, func() { t.NetConn().Close() })
	defer stop()
	if err = wire.WriteMsg(t, n.hello(false)); err == nil {
		var m wire.Msg
		if m, err = wire.ReadMsg(t, helloMax); err == nil {
			if m.T == "error" {
				n.genRefused(m.Gen)
				err = errors.New("druhé zařízení odmítlo: " + m.Err)
			} else if m.T != "hello" {
				err = errors.New("neočekávaná odpověď")
			} else if n.genOld(id, m.Gen) != 0 {
				err = errReplaced
			} else if c := n.newConn(p, t, kind, ifn, true); n.addConn(c, m) {
				return c, nil
			} else {
				err = errors.New("spojení mezitím přestalo být povolené")
			}
		}
	}
	t.NetConn().Close()
	return nil, attemptError{human(err), err}
}

func (n *Node) newConn(p *peer, t *tls.Conn, k netpath.Kind, ifn string, dial bool) *conn {
	return &conn{n: n, p: p, tls: t, kind: k, iface: ifn, dial: dial, since: time.Now(),
		local: addrOf(t.LocalAddr()).Addr(), raddr: addrOf(t.RemoteAddr()),
		ctrl: make(chan wire.Msg, 512), wants: make(chan want, 512), gets: make(chan wire.Msg, 512), data: make(chan []byte, 1), stop: make(chan struct{})}
}

func addrOf(a net.Addr) netip.AddrPort {
	if t, ok := a.(*net.TCPAddr); ok {
		ap := t.AddrPort()
		return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	return netip.AddrPort{}
}

func (n *Node) acceptLoop(ln net.Listener) {
	sem := make(chan struct{}, 32) // neověřená spojení naráz
	for {
		raw, err := ln.Accept()
		if err != nil {
			if n.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		select {
		case sem <- struct{}{}:
			go func() { defer func() { <-sem }(); n.accept(raw) }()
		default:
			raw.Close()
		}
	}
}

func (n *Node) accept(raw net.Conn) {
	from := addrOf(raw.RemoteAddr())
	kind, ifc := n.classify(from.Addr())
	if why := n.allowedSoon(n.ctx, kind, from.Addr()); why != "" {
		raw.Close()
		n.log.Log("příchozí spojení z %s odmítnuto: %s", from.Addr(), why)
		return
	}
	ifn := ""
	if ifc != nil {
		ifn = ifc.Name
	}
	if tc, ok := raw.(*net.TCPConn); ok && ifc != nil { // odpovědi ať jdou stejným rozhraním; nejde-li to, nevadí
		if rc, err := tc.SyscallConn(); err == nil {
			rc.Control(func(fd uintptr) { n.plat.Bind(fd, *ifc) })
		}
	}
	t, id, err := n.handshake(n.ctx, raw, true)
	if err != nil {
		return
	}
	m, err := wire.ReadMsg(t, helloMax)
	if err != nil || m.T != "hello" {
		raw.Close()
		return
	}
	if m.Pair {
		n.acceptPair(t, id, m, from)
		raw.Close()
		return
	}
	p := n.peer(id)
	if p == nil {
		n.log.Log("příchozí spojení z %s: neznámé zařízení %s", from.Addr(), id.Short())
		wire.WriteMsg(t, wire.Msg{T: "error", Err: "zařízení nejsou spárovaná"})
		raw.Close()
		return
	}
	if g := n.genOld(id, m.Gen); g != 0 {
		n.log.Log("příchozí spojení z %s: %s je starší kopie, zařízení bylo obnoveno jinde", from.Addr(), id.Short())
		wire.WriteMsg(t, wire.Msg{T: "error", Err: errReplaced.Error(), Gen: g})
		raw.Close()
		return
	}
	if wire.WriteMsg(t, n.hello(false)) != nil || !n.addConn(n.newConn(p, t, kind, ifn, false), m) {
		raw.Close()
	}
}

var errWrongDevice = errors.New("na adrese odpovídá jiné zařízení")

// human přeloží běžné síťové chyby.
func human(err error) string {
	var ne net.Error
	var ae attemptError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &ae):
		return ae.msg
	case errors.Is(err, errWrongDevice):
		return err.Error()
	case isErrno(err, eRefused...):
		return "na adrese aplikace neběží"
	case isErrno(err, eUnreach...):
		return "adresa není dosažitelná"
	case isErrno(err, ePerm...):
		return "systém spojení zakázal (oprávnění k místní síti nebo VPN)"
	case isErrno(err, eReset...):
		return "druhá strana spojení ukončila"
	case errors.Is(err, context.Canceled):
		return "zrušeno, jiná cesta byla rychlejší"
	case errors.As(err, &ne) && ne.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return "bez odpovědi"
	case errors.Is(err, net.ErrClosed):
		return "spojení zavřeno"
	case err.Error() == "EOF":
		return "druhá strana spojení ukončila"
	}
	return err.Error()
}

func isErrno(err error, list ...syscall.Errno) bool {
	for _, e := range list {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}
