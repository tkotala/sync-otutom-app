// Package discovery hledá zařízení více způsoby naráz. Výsledek je vždy jen
// tip na adresu; totožnost prokáže až TLS.
package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/net/ipv4"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

const magic = "SYNCOTUTOM1"

const mainRetry = 3 * time.Second

type packet struct {
	M    string `json:"m"`
	T    string `json:"t"` // q = kdo je tu, a = odpověď
	ID   string `json:"id"`
	Name string `json:"n"`
	Port int    `json:"p"`
}

func (p packet) valid() bool {
	_, err := identity.Parse(p.ID)
	return err == nil && p.M == magic && p.Port > 0 && p.Port < 65536 && len(p.Name) <= 200 && utf8.ValidString(p.Name)
}

type Tip struct {
	ID     identity.ID
	Name   string
	Addr   netip.AddrPort
	Source string
}

type Config struct {
	Self     identity.ID
	Name     func() string
	Port     int // TCP i UDP
	Platform netpath.Platform
	Allowed  func(netip.Addr) bool // přepínače platí i pro hledání
	OnTip    func(Tip)
	Log      func(string)
	NoMDNS   bool
	OnExtra  func(b []byte, from netip.AddrPort, reply func([]byte)) // jiné zprávy na stejném portu, bez ohledu na přepínače
}

type Service struct {
	c    Config
	stop chan struct{}

	mu   sync.Mutex
	main *net.UDPConn // nil, dokud je port obsazený
	ifs  []netpath.Iface
	out  map[string]*net.UDPConn // odchozí soket pro každou místní adresu IPv4
	mdns map[string]*net.UDPConn
	wg   sync.WaitGroup
	done bool
	said map[string]string // poslední hlášená chyba pro rozhraní
}

func Start(c Config) *Service {
	s := &Service{c: c, stop: make(chan struct{}), out: map[string]*net.UDPConn{}, mdns: map[string]*net.UDPConn{}, said: map[string]string{}}
	if err := s.openMain(); err != nil {
		c.Log("hledání: UDP port je obsazený, zkouším ho dál: " + err.Error())
		s.wg.Add(1)
		go s.retryMain()
	}
	return s
}

func (s *Service) openMain() error {
	lc := net.ListenConfig{Control: control(func(fd uintptr) error { return setBroadcast(fd) })}
	pc, err := lc.ListenPacket(context.Background(), "udp4", (&net.UDPAddr{Port: s.c.Port}).String())
	if err != nil {
		return err
	}
	c := pc.(*net.UDPConn)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return c.Close()
	}
	s.main = c
	s.read(c, "broadcast")
	return nil
}

// retryMain: bez hlavního portu zařízení neodpovídá na hledání ani na dotaz
// na internet. Po restartu telefonu bývá port chvíli obsazený.
func (s *Service) retryMain() {
	defer s.wg.Done()
	t := time.NewTicker(mainRetry)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		if s.openMain() == nil {
			if s.mainConn() != nil {
				s.c.Log("hledání: UDP port se uvolnil, zařízení zase odpovídá")
			}
			return
		}
	}
}

func (s *Service) mainConn() *net.UDPConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.main
}

func control(f func(fd uintptr) error) func(string, string, syscall.RawConn) error {
	return func(_, _ string, rc syscall.RawConn) error {
		var e error
		if err := rc.Control(func(fd uintptr) { e = f(fd) }); err != nil {
			return err
		}
		return e
	}
}

// SetInterfaces přestaví sokety podle aktuálních rozhraní.
func (s *Service) SetInterfaces(ifs []netpath.Iface) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	s.ifs = ifs
	want := map[string]bool{}
	for _, i := range ifs {
		if !i.Local() || i.Virtual {
			continue
		}
		for _, p := range i.Addrs {
			a := p.Addr()
			if !a.Is4() || p.Bits() >= 31 {
				continue
			}
			key := i.Name + "|" + a.String()
			want[key] = true
			if s.out[key] == nil {
				if c, err := s.open(i, a, ifs); err == nil {
					s.out[key] = c
					s.read(c, "broadcast")
				} else {
					s.once("hledání na "+i.Name, err)
				}
			}
			if s.mdns[key] == nil && !s.c.NoMDNS {
				if c, err := openMDNS(a); err == nil {
					s.mdns[key] = c
					s.read(c, "mDNS")
				} else {
					s.once("mDNS na "+i.Name, err)
				}
			}
		}
	}
	for _, m := range []map[string]*net.UDPConn{s.out, s.mdns} {
		for k, c := range m {
			if !want[k] {
				c.Close()
				delete(m, k)
			}
		}
	}
}

// once volat se zámkem s.mu.
func (s *Service) once(what string, err error) {
	if s.said[what] != err.Error() {
		s.said[what] = err.Error()
		s.c.Log(what + ": " + err.Error())
	}
}

func (s *Service) open(i netpath.Iface, a netip.Addr, ifs []netpath.Iface) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: control(func(fd uintptr) error {
		if err := setBroadcast(fd); err != nil {
			return err
		}
		setMulticastIf(fd, a.As4())
		if err := s.c.Platform.Bind(fd, i); err != nil {
			s.once("připnutí hledání na "+i.Name+" nešlo", err)
			if netpath.CapturedByVPN(a, ifs) {
				return err
			}
		}
		return nil
	})}
	pc, err := lc.ListenPacket(context.Background(), "udp4", netip.AddrPortFrom(a, 0).String())
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

var mdnsGroup = netip.MustParseAddrPort("224.0.0.251:5353")

func openMDNS(a netip.Addr) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: control(func(fd uintptr) error {
		if err := setReuse(fd); err != nil {
			return err
		}
		return joinGroup(fd, mdnsGroup.Addr().As4(), a.As4())
	})}
	pc, err := lc.ListenPacket(context.Background(), "udp4", "0.0.0.0:5353")
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

func (s *Service) pkt(t string) packet {
	n := s.c.Name()
	for len(n) > 200 || !utf8.ValidString(n) {
		n = n[:len(n)-1]
	}
	return packet{M: magic, T: t, ID: string(s.c.Self), Name: n, Port: s.c.Port}
}

func (s *Service) read(c *net.UDPConn, source string) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		buf := make([]byte, 9000)
		for {
			n, from, err := c.ReadFromUDPAddrPort(buf)
			if err != nil {
				if s.closed(c) {
					return
				}
				// Windows hlásí ICMP „port nedostupný“ jako chybu čtení; soket žije dál.
				time.Sleep(50 * time.Millisecond)
				continue
			}
			from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
			if b, ok := bytes.CutPrefix(buf[:n], extraMagic); ok {
				if s.c.OnExtra != nil {
					s.c.OnExtra(bytes.Clone(b), from, func(r []byte) { s.ReplyExtra(from, r) })
				}
				continue
			}
			var p packet
			ok := false
			if source == "mDNS" {
				p, ok = mdnsParse(buf[:n])
			} else {
				ok = json.Unmarshal(buf[:n], &p) == nil && p.valid()
			}
			if !ok || p.ID == string(s.c.Self) || !s.c.Allowed(from.Addr()) {
				continue
			}
			if p.T == "q" {
				b, _ := json.Marshal(s.pkt("a"))
				s.replySocket(c, from.Addr()).WriteToUDPAddrPort(b, from)
			}
			s.c.OnTip(Tip{ID: identity.ID(p.ID), Name: p.Name, Addr: netip.AddrPortFrom(from.Addr(), uint16(p.Port)), Source: source})
		}
	}()
}

// replySocket: v místní síti odpovídat soketem připnutým na její rozhraní,
// z nepřipnutého by odpověď mohla odejít do VPN.
func (s *Service) replySocket(c *net.UDPConn, to netip.Addr) *net.UDPConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, i := netpath.Classify(to, s.ifs)
	if k != netpath.LAN || i == nil {
		return c
	}
	for _, p := range i.Addrs {
		if x := s.out[i.Name+"|"+p.Addr().String()]; x != nil && p.Masked().Contains(to) {
			return x
		}
	}
	return c
}

func (s *Service) closed(c *net.UDPConn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return true
	}
	if c == s.main {
		return false
	}
	for _, m := range []map[string]*net.UDPConn{s.out, s.mdns} {
		for _, x := range m {
			if x == c {
				return false
			}
		}
	}
	return true
}

// Query se zeptá okolí. extra jsou známé adresy (i Tailscale); scan projde místní /24.
func (s *Service) Query(ctx context.Context, extra []netip.AddrPort, scan bool) {
	b, _ := json.Marshal(s.pkt("q"))
	md, _ := mdnsAnnounce(s.pkt("a"))
	s.mu.Lock()
	ifs := s.ifs
	out := map[string]*net.UDPConn{}
	for k, c := range s.out {
		out[k] = c
	}
	s.mu.Unlock()
	port := uint16(s.c.Port)
	for _, i := range ifs {
		for _, p := range i.Addrs {
			c := out[i.Name+"|"+p.Addr().String()]
			if c == nil || !s.c.Allowed(p.Addr()) {
				continue
			}
			if bc, ok := netpath.Broadcast(p); ok {
				c.WriteToUDPAddrPort(b, netip.AddrPortFrom(bc, port))
			}
			c.WriteToUDPAddrPort(b, netip.AddrPortFrom(netip.AddrFrom4([4]byte{255, 255, 255, 255}), port))
			if !s.c.NoMDNS && md != nil {
				c.WriteToUDPAddrPort(md, mdnsGroup)
			}
			if i.Gateway.Is4() {
				c.WriteToUDPAddrPort(b, netip.AddrPortFrom(i.Gateway, port))
			}
			for _, e := range extra {
				if p.Masked().Contains(e.Addr()) {
					c.WriteToUDPAddrPort(b, e)
				}
			}
		}
	}
	main := s.mainConn()
	for _, e := range extra {
		if main != nil && e.Addr().Is4() && netpath.IsTailscale(e.Addr()) && s.c.Allowed(e.Addr()) {
			main.WriteToUDPAddrPort(b, e)
		}
	}
	if !scan {
		return
	}
	for _, i := range ifs {
		for _, p := range i.Addrs {
			c := out[i.Name+"|"+p.Addr().String()]
			if c == nil || !s.c.Allowed(p.Addr()) {
				continue
			}
			one := i
			one.Addrs = []netip.Prefix{p}
			for _, a := range netpath.ScanTargets(one) {
				if ctx.Err() != nil {
					return
				}
				c.WriteToUDPAddrPort(b, netip.AddrPortFrom(a, port))
				time.Sleep(4 * time.Millisecond)
			}
		}
	}
}

var extraMagic = []byte("SYNCOTUTOMX ")

// SendExtra pošle zprávu soketem připnutým na místní rozhraní.
func (s *Service) SendExtra(iface string, src netip.Addr, to netip.AddrPort, b []byte) {
	s.mu.Lock()
	c := s.out[iface+"|"+src.String()]
	s.mu.Unlock()
	if c != nil {
		c.WriteToUDPAddrPort(append(bytes.Clone(extraMagic), b...), to)
	}
}

// ReplyExtra odpoví ze stejného portu, na který přišel dotaz, jinak by odpověď
// neprošla routerem tazatele. Rozhraní se určuje zvlášť, aby ji nepohltila VPN.
func (s *Service) ReplyExtra(to netip.AddrPort, b []byte) {
	b = append(bytes.Clone(extraMagic), b...)
	s.mu.Lock()
	main := s.main
	k, i := netpath.Classify(to.Addr(), s.ifs)
	s.mu.Unlock()
	if main == nil {
		return
	}
	if k == netpath.LAN && i != nil {
		for _, p := range i.Addrs {
			if p.Masked().Contains(to.Addr()) {
				cm := &ipv4.ControlMessage{IfIndex: i.Index, Src: p.Addr().AsSlice()}
				if _, err := ipv4.NewPacketConn(main).WriteTo(b, cm, net.UDPAddrFromAddrPort(to)); err == nil {
					return // Windows řídicí data neumí, tam se pošle obyčejně
				}
			}
		}
	}
	main.WriteToUDPAddrPort(b, to)
}

// ShoutExtra pošle zprávu všem v místních sítích.
func (s *Service) ShoutExtra(b []byte) {
	b = append(bytes.Clone(extraMagic), b...)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, i := range s.ifs {
		for _, p := range i.Addrs {
			if c := s.out[i.Name+"|"+p.Addr().String()]; c != nil {
				if bc, ok := netpath.Broadcast(p); ok {
					c.WriteToUDPAddrPort(b, netip.AddrPortFrom(bc, uint16(s.c.Port)))
				}
			}
		}
	}
}

func (s *Service) Close() {
	s.mu.Lock()
	if !s.done {
		close(s.stop)
	}
	s.done = true
	if s.main != nil {
		s.main.Close()
	}
	for _, m := range []map[string]*net.UDPConn{s.out, s.mdns} {
		for _, c := range m {
			c.Close()
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
}
