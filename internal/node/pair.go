package node

import (
	"context"
	"crypto/tls"
	"errors"
	"net/netip"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/pairing"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

// ShowCode zobrazí nový jednorázový kód; předchozí tím přestává platit.
func (n *Node) ShowCode() (code, qr string, until time.Time, err error) {
	o, err := pairing.NewOffer()
	if err != nil {
		return
	}
	n.mu.Lock()
	if n.offer != nil {
		n.offer.Close()
	}
	n.offer = o
	q := pairing.QR{V: 1, ID: n.id.ID, Name: n.cfg.Name, Code: o.Code(), Port: n.port, Addrs: n.ownAddrs()}
	n.mu.Unlock()
	n.log.Log("párování: kód zobrazen")
	return o.Code(), q.Encode(), o.Until(), nil
}

func (n *Node) HideCode() {
	n.mu.Lock()
	if n.offer != nil {
		n.offer.Close()
		n.offer = nil
	}
	n.mu.Unlock()
}

func (n *Node) acceptPair(t *tls.Conn, id identity.ID, h wire.Msg, from netip.AddrPort) {
	n.mu.Lock()
	o := n.offer
	n.mu.Unlock()
	if !o.Open() {
		wire.WriteMsg(t, wire.Msg{T: "error", Err: pairing.ErrNotOpen.Error()})
		return
	}
	if wire.WriteMsg(t, n.hello(true)) != nil {
		return
	}
	if err := pairing.Accept(t, n.id.ID, id, o); err != nil {
		n.log.Log("párování s %s nevyšlo: %s", from.Addr(), human(err))
		return
	}
	n.trust(id, h, from, true)
	wire.WriteMsg(t, wire.Msg{T: "paired"})
}

func (n *Node) trust(id identity.ID, h wire.Msg, from netip.AddrPort, incoming bool) {
	now := time.Now()
	n.mu.Lock()
	pc := n.peerCfg(id)
	if pc == nil {
		n.cfg.Peers = append(n.cfg.Peers, PeerConfig{ID: id, Name: id.Short()})
		pc = &n.cfg.Peers[len(n.cfg.Peers)-1]
	}
	if h.Name != "" && len(h.Name) < 200 {
		pc.Name = h.Name
	}
	pc.Gen = h.Gen // kód zadal člověk, platí i pro starší kopii obnoveného zařízení
	if h.Port > 0 && h.Port < 65536 && !(incoming && from.Addr().IsLoopback()) {
		pc.Addrs, _ = addAddr(pc.Addrs, Addr{Host: from.Addr().String(), Port: h.Port, Source: "párování", Verified: now, Seen: now})
	}
	name := pc.Name
	delete(n.near, id)
	n.mu.Unlock()
	n.save()
	n.log.Log("spárováno: %s %s", name, id.Short())
	n.startPeer(id).wake()
}

// PairQR spáruje podle obsahu QR kódu.
func (n *Node) PairQR(text string) error {
	q, err := pairing.DecodeQR(text)
	if err != nil {
		return err
	}
	var list []netip.AddrPort
	for _, a := range q.Addrs {
		if ip, err := netip.ParseAddr(a); err == nil && q.Port > 0 && q.Port < 65536 {
			list = append(list, netip.AddrPortFrom(ip, uint16(q.Port)))
		}
	}
	n.mu.Lock()
	if x, ok := n.near[q.ID]; ok {
		list = append(list, x.Tip.Addr)
	}
	n.mu.Unlock()
	for _, i := range n.interfaces() { // QR z vysílače hotspotu může mít jinou adresu, brána je jistá
		if i.Local() && i.Gateway.IsValid() {
			list = append(list, netip.AddrPortFrom(i.Gateway, DefaultPort))
		}
	}
	return n.pairWith(q.ID, list, q.Code)
}

// PairNearby spáruje nalezené zařízení, PairAddr zařízení na ruční adrese.
func (n *Node) PairNearby(id identity.ID, code string) error {
	n.mu.Lock()
	x, ok := n.near[id]
	n.mu.Unlock()
	if !ok {
		return errors.New("zařízení už není v dosahu")
	}
	return n.pairWith(id, []netip.AddrPort{x.Tip.Addr}, code)
}

func (n *Node) PairAddr(addr, code string) error {
	host, port, err := splitAddr(addr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(n.ctx, 3*time.Second)
	defer cancel()
	ips, err := resolve(ctx, host)
	if err != nil {
		return errors.New("název " + host + " nejde přeložit")
	}
	var list []netip.AddrPort
	for _, ip := range ips {
		list = append(list, netip.AddrPortFrom(ip.Unmap(), uint16(port)))
	}
	return n.pairWith("", list, code)
}

// pairWith zkouší adresy postupně. Jakmile začne ověření kódu, na další adresu
// už nepokračuje, aby jeden překlep nespotřeboval všechny pokusy.
func (n *Node) pairWith(want identity.ID, list []netip.AddrPort, code string) error {
	if len(pairing.Normalize(code)) != pairing.Length {
		return errors.New("kód má 6 znaků")
	}
	err := errors.New("zařízení nemá žádnou použitelnou adresu")
	for _, ap := range list {
		kind, _ := n.classify(ap.Addr())
		n.allowedSoon(n.ctx, kind, ap.Addr())
		ctx, cancel := context.WithTimeout(n.ctx, dialTimeout+2*time.Second)
		t, id, _, _, e := n.dialRaw(ctx, ap)
		cancel()
		if e == nil && want != "" && id != want {
			t.NetConn().Close()
			e = errWrongDevice
		}
		if e != nil {
			n.log.Log("párování přes %s: %v", ap, e)
			err = errors.New(human(e))
			continue
		}
		defer t.NetConn().Close()
		if e = wire.WriteMsg(t, n.hello(true)); e != nil {
			return errors.New(human(e))
		}
		h, e := wire.ReadMsg(t, helloMax)
		if e != nil {
			return errors.New(human(e))
		}
		if h.T == "error" {
			return errors.New(h.Err)
		}
		if e = pairing.Join(t, n.id.ID, id, code); e != nil {
			n.log.Log("párování přes %s nevyšlo: %s", ap, human(e))
			return errors.New(human(e))
		}
		n.trust(id, h, ap, false)
		return nil
	}
	return err
}
