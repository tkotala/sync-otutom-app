package node

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/discovery"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

// O internetu rozhoduje uživatel přepínačem. Přepínač zařízení, přes které vede
// cesta do internetu (hotspot), platí i pro všechno za ním, také za routerem.
// Zařízení se proto ptá aplikace na bráně a na dalších skocích cesty. Odpověď je
// podepsaná: zákaz se bere od kohokoli na cestě, zrušit ho může jen jeho autor.

const (
	askEvery   = 20 * time.Second // drží i průchod routerem, aby změna došla hned
	probeEvery = 60 * time.Second
	lostEvery  = 10 * time.Second // známý hotspot neodpovídá
	banKeeps   = 12 * time.Hour   // bez potvrzení; hotspot s uspanou aplikací zákaz neruší
	maxHop     = 3
)

// Ban je zapamatovaný zákaz pro jednu místní síť.
type Ban struct {
	ID   identity.ID `json:"id"` // kdo ho oznámil
	Name string      `json:"name"`
	Hop  netip.Addr  `json:"hop"`
	TTL  int         `json:"ttl"` // 1 = brána
	Sent int64       `json:"sent"`
	At   time.Time   `json:"at"`
}

type statement struct {
	Name     string `json:"n"` // zařízení, které odpovídá
	Port     int    `json:"p"`
	Internet bool   `json:"i"`
	By       string `json:"by,omitempty"` // čí je to zákaz
	Sent     int64  `json:"s"`            // ms, u jednoho zařízení vždy roste
	Nonce    string `json:"x,omitempty"`
}

type inetPacket struct {
	Ask  string `json:"q,omitempty"` // dotaz: náhodný text, který se vrátí v odpovědi
	Body []byte `json:"b,omitempty"`
	Key  []byte `json:"k,omitempty"`
	Sig  []byte `json:"g,omitempty"`
}

const signContext = "sync-otutom internet 1\n"

// uplink je jedna místní síť s bránou, tedy možná cesta do internetu.
type uplink struct {
	key   string
	iface netpath.Iface
	src   netip.Addr
	hops  map[netip.Addr]int // koho se na cestě ptáme -> kolikátý skok
	app   netip.Addr         // skok, na kterém aplikace odpovídá
	seen  time.Time          // její poslední odpověď
	asked time.Time
	lost  bool            // na poslední dotaz neodpověděla
	name  string          // zařízení na app
	said  string          // naposledy zapsaná cesta
	told  map[string]bool // cesty, které už v logu jsou
	next  time.Time       // příští celé hledání
	ready bool            // první zjišťování skončilo
	busy  bool
}

type inet struct {
	mu     sync.Mutex
	links  map[string]*uplink
	bans   map[string]Ban
	nonces map[string]time.Time
	askers map[netip.AddrPort]time.Time // zařízení za námi
	sent   int64
	last   map[identity.ID]int64 // Sent poslední přijaté zprávy
}

// inetState je hotový výsledek pro rozhodování; čte se bez zámku.
type inetState struct {
	by       string // kdo na cestě internet zakázal
	checking bool
	hops     map[netip.Addr]netpath.Iface // hotspot za routerem je pořád místní síť
}

func newInet(bans map[string]Ban) *inet {
	x := &inet{links: map[string]*uplink{}, bans: map[string]Ban{}, nonces: map[string]time.Time{}, askers: map[netip.AddrPort]time.Time{}, last: map[identity.ID]int64{}}
	for k, b := range bans {
		x.bans[k], x.last[b.ID] = b, b.Sent
	}
	return x
}

// internetOK: smí se do internetu podle vlastního přepínače i podle hotspotu.
func (n *Node) internetOK() bool { return n.sw.Load().Internet && n.net.Load().by == "" }

// classify je netpath.Classify doplněné o hotspot za routerem.
func (n *Node) classify(a netip.Addr) (netpath.Kind, *netpath.Iface) {
	k, i := netpath.Classify(a, n.interfaces())
	if k == netpath.Other {
		if ifc, ok := n.net.Load().hops[a.Unmap()]; ok {
			return netpath.LAN, &ifc
		}
	}
	return k, i
}

// inetNetwork srovná cesty do internetu podle rozhraní; nové zjistí inetTick.
func (n *Node) inetNetwork() {
	x := n.inet
	x.mu.Lock()
	have := map[string]bool{}
	for _, i := range n.interfaces() {
		if !i.Local() || i.Virtual || !i.Gateway.Is4() {
			continue
		}
		for _, p := range i.Addrs {
			if !p.Addr().Is4() || !p.Masked().Contains(i.Gateway) {
				continue
			}
			key := p.Masked().String() + " " + i.Gateway.String()
			have[key] = true
			if u := x.links[key]; u != nil && u.src == p.Addr() {
				u.iface = i
				continue
			}
			x.links[key] = &uplink{key: key, iface: i, src: p.Addr(), hops: map[netip.Addr]int{i.Gateway: 1}, told: map[string]bool{}}
		}
	}
	for k := range x.links {
		if !have[k] {
			delete(x.links, k)
		}
	}
	x.mu.Unlock()
	n.inetApply()
}

// inetTick volá monitor každé 3 s.
func (n *Node) inetTick() {
	x, now := n.inet, time.Now()
	x.mu.Lock()
	for k, t := range x.nonces {
		if now.Sub(t) > time.Minute {
			delete(x.nonces, k)
		}
	}
	for k, t := range x.askers {
		if now.Sub(t) > 3*time.Minute {
			delete(x.askers, k)
		}
	}
	for _, u := range x.links {
		u.lost = u.lost || u.asked.After(u.seen) && now.Sub(u.asked) > 2*time.Second
		if u.app.IsValid() && !u.lost {
			if !u.busy && now.Sub(u.asked) >= askEvery {
				u.asked = now
				go n.askHop(u.iface, u.src, u.app)
			}
		} else if !u.busy && now.After(u.next) {
			// Neznámá cesta, nebo hotspot přestal odpovídat: třeba je router připojený jinam.
			u.busy, u.next = true, now.Add(probeEvery)
			if _, banned := x.bans[u.key]; banned || u.app.IsValid() {
				u.next = now.Add(lostEvery)
			}
			go n.probe(u, u.iface)
		}
	}
	x.mu.Unlock()
	n.inetApply() // zákazy mohly vypršet
}

func (n *Node) askHop(i netpath.Iface, src, to netip.Addr) {
	nonce := rand.Text()
	n.inet.mu.Lock()
	n.inet.nonces[nonce] = time.Now()
	n.inet.mu.Unlock()
	b, _ := json.Marshal(inetPacket{Ask: nonce})
	n.disc.SendExtra(i.Name, src, netip.AddrPortFrom(to, uint16(n.port)), b)
}

// pinner: připnutí na Androidu s běžící VPN neprojde. Vadí to, jen když VPN bere i cestu do internetu.
type pinner struct {
	netpath.Platform
	ifs []netpath.Iface
}

func (p pinner) Bind(fd uintptr, i netpath.Iface) error {
	err := p.Platform.Bind(fd, i)
	if err != nil && !netpath.CapturedByVPN(netip.AddrFrom4([4]byte{192, 0, 2, 1}), p.ifs) {
		return nil
	}
	return err
}

// probe se zeptá brány a současně zjistí další skoky cesty a zeptá se jich.
func (n *Node) probe(u *uplink, ifc netpath.Iface) {
	x := n.inet
	path := make([]netip.Addr, maxHop+1)
	var wg sync.WaitGroup
	for ttl := 1; ttl <= maxHop; ttl++ {
		wg.Go(func() {
			hop := ifc.Gateway
			for try := 0; ttl > 1 && try < 2; try++ {
				ctx, cancel := context.WithTimeout(n.ctx, 700*time.Millisecond)
				h, err := netpath.Hop(ctx, pinner{n.plat, n.interfaces()}, ifc, ttl)
				cancel()
				if hop = h.Unmap(); err == nil {
					break
				}
			}
			if !hop.IsValid() || ttl > 1 && hop == ifc.Gateway { // router sám nemá kam poslat
				return
			}
			path[ttl] = hop
			if ttl > 1 && !hop.IsPrivate() { // veřejná adresa hotspot není
				return
			}
			x.mu.Lock()
			if u.hops[hop] == 0 {
				u.hops[hop] = ttl
			}
			x.mu.Unlock()
			start := time.Now()
			for _, wait := range []time.Duration{300, 400, 400} {
				n.askHop(ifc, u.src, hop)
				select {
				case <-time.After(wait * time.Millisecond):
				case <-n.ctx.Done():
					return
				}
				x.mu.Lock()
				ok := u.seen.After(start)
				x.mu.Unlock()
				if ok {
					return
				}
			}
		})
	}
	wg.Wait()
	x.mu.Lock()
	u.busy, u.ready = false, true
	if b, ok := x.bans[u.key]; ok && b.TTL > 1 && b.TTL <= maxHop && path[b.TTL].IsValid() && path[b.TTL] != b.Hop {
		delete(x.bans, u.key) // cesta už vede jinudy, starý hotspot na ní není
	}
	if t := u.hops[u.app]; t > 1 && t <= maxHop && path[t].IsValid() && path[t] != u.app {
		delete(u.hops, u.app)
		u.app = netip.Addr{}
	}
	desc := u.describe(path)
	u.said = desc
	if u.told[desc] { // skok, který odpoví jen občas, by jinak plnil log každou minutu
		desc = ""
	} else {
		if len(u.told) > 8 {
			clear(u.told)
		}
		u.told[desc] = true
	}
	x.mu.Unlock()
	if desc != "" {
		n.log.Log("cesta do internetu: %s", desc)
	}
	n.inetApply()
}

// inetApply přepočítá výsledek a při změně ho hned uplatní a oznámí dál.
func (n *Node) inetApply() {
	x := n.inet
	s := &inetState{hops: map[netip.Addr]netpath.Iface{}}
	x.mu.Lock()
	for k, u := range x.links {
		if b, ok := x.bans[k]; ok {
			if age := time.Since(b.At); age > banKeeps || age < -banKeeps {
				delete(x.bans, k)
			} else {
				s.by = b.Name
			}
		}
		s.checking = s.checking || !u.ready
		if u.app.IsValid() && u.hops[u.app] > 1 {
			s.hops[u.app] = u.iface
		}
	}
	bans := map[string]Ban{}
	for k, b := range x.bans {
		bans[k] = b
	}
	old := n.net.Swap(s)
	x.mu.Unlock()

	n.mu.Lock()
	save := len(bans) != len(n.cfg.Bans)
	for k, b := range bans {
		save = save || n.cfg.Bans[k].ID != b.ID || b.At.Sub(n.cfg.Bans[k].At) > time.Hour
	}
	if save {
		n.cfg.Bans = bans
	}
	n.mu.Unlock()
	if save {
		go n.save()
	}
	if old.by != s.by {
		if s.by != "" {
			n.log.Log("internet zakázal hotspot %s, dál jen místní síť", s.by)
		} else {
			n.log.Log("zákaz internetu od hotspotu %s už neplatí", old.by)
		}
		go n.inetAnnounce()
	}
	if old.by != s.by || old.checking != s.checking || len(old.hops) != len(s.hops) {
		n.enforce()
		n.kickAll()
	}
}

// inetSay složí podepsanou odpověď, co smějí zařízení za námi.
func (n *Node) inetSay(nonce string) []byte {
	name, by := n.Name(), n.net.Load().by
	if by == "" || !n.sw.Load().Internet {
		by = name
	}
	x := n.inet
	x.mu.Lock()
	x.sent = max(x.sent+1, time.Now().UnixMilli())
	st := statement{Name: name, Port: n.port, Internet: n.internetOK(), Sent: x.sent, Nonce: nonce}
	x.mu.Unlock()
	if !st.Internet {
		st.By = by
	}
	body, _ := json.Marshal(st)
	key, sig, err := n.id.Sign(append([]byte(signContext), body...))
	if err != nil {
		return nil
	}
	b, _ := json.Marshal(inetPacket{Body: body, Key: key, Sig: sig})
	return b
}

// inetAnnounce oznámí změnu hned všem za námi; třikrát, UDP se může ztratit.
func (n *Node) inetAnnounce() {
	for _, wait := range []time.Duration{0, 200, 1000} {
		select {
		case <-time.After(wait * time.Millisecond):
		case <-n.ctx.Done():
			return
		}
		b := n.inetSay("")
		n.inet.mu.Lock()
		var to []netip.AddrPort
		for a := range n.inet.askers {
			to = append(to, a)
		}
		n.inet.mu.Unlock()
		for _, a := range to {
			n.disc.ReplyExtra(a, b)
		}
		n.disc.ShoutExtra(b)
		if wait == 0 { // spojením TCP se neztratí a projde i tam, kde firewall broadcast zahodí
			for _, c := range n.allConns() {
				n.inetTell(c, b)
			}
		}
	}
}

// inetTell pošle totéž živým spojením v místní síti. Rozhoduje dál jen ten, kdo je na cestě do internetu.
func (n *Node) inetTell(c *conn, b []byte) {
	if c.kind == netpath.LAN && b != nil && !c.closed() {
		c.send(wire.Msg{T: "inet", Data: b})
	}
}

func (n *Node) onExtra(data []byte, from netip.AddrPort, reply func([]byte)) {
	var p inetPacket
	if json.Unmarshal(data, &p) != nil {
		return
	}
	x := n.inet
	if p.Ask != "" {
		if k, _ := netpath.Classify(from.Addr(), n.interfaces()); k != netpath.LAN || len(p.Ask) > 64 {
			return
		}
		x.mu.Lock()
		if _, ok := x.askers[from]; ok || len(x.askers) < 256 {
			x.askers[from] = time.Now()
		}
		x.mu.Unlock()
		reply(n.inetSay(p.Ask))
		return
	}
	st, id, err := openStatement(p)
	if err != nil || id == n.id.ID {
		return
	}
	paired := n.peer(id) != nil
	x.mu.Lock()
	_, fresh := x.nonces[st.Nonce]
	delete(x.nonces, st.Nonce)
	last := x.last[id]
	if st.Sent <= last && (!fresh || last-st.Sent < 60_000) { // stará, přehraná nebo předběhnutá; vrácené hodiny pozná čerstvá odpověď
		x.mu.Unlock()
		return
	}
	hit := false
	for _, u := range x.links {
		ttl := u.hops[from.Addr()]
		if ttl == 0 { // není na naší cestě do internetu, nerozhoduje
			continue
		}
		b, banned := x.bans[u.key]
		hit = true
		if t := u.hops[u.app]; t == 0 || ttl <= t {
			u.app, u.name = from.Addr(), st.Name
		}
		now := time.Now()
		u.seen, u.asked, u.lost, u.ready = now, now, false, true
		switch {
		case !st.Internet:
			x.bans[u.key] = Ban{ID: id, Name: st.By, Hop: from.Addr(), TTL: ttl, Sent: st.Sent, At: time.Now()}
		case banned && (b.ID == id || paired && b.Hop == from.Addr()):
			delete(x.bans, u.key)
		}
	}
	if hit && (last != 0 || len(x.last) < 256) {
		x.last[id] = st.Sent
	}
	x.mu.Unlock()
	if !hit {
		return
	}
	n.inetApply()
	if k, _ := n.classify(from.Addr()); n.allowed(k, from.Addr()) != "" {
		return
	}
	n.onTip(discovery.Tip{ID: id, Name: st.Name, Addr: netip.AddrPortFrom(from.Addr(), uint16(st.Port)), Source: "cesta do internetu"})
}

func openStatement(p inetPacket) (st statement, id identity.ID, err error) {
	if id, err = identity.Verify(p.Key, append([]byte(signContext), p.Body...), p.Sig); err != nil {
		return
	}
	if err = json.Unmarshal(p.Body, &st); err == nil && (st.Port < 1 || st.Port > 65535 || len(st.Name) > 200 || len(st.By) > 200 || !st.Internet && st.By == "") {
		err = errors.New("vadná zpráva")
	}
	return
}

// describe volat se zámkem.
func (u *uplink) describe(path []netip.Addr) string {
	s := ""
	for _, a := range path[1:] {
		if a.IsValid() {
			s += a.String() + ", "
		}
	}
	if u.app.IsValid() {
		return s + "aplikaci tam má " + u.name + " (" + u.app.String() + ")"
	}
	return s + "aplikace na ní neodpovídá, platí jen vlastní přepínač"
}

// inetPaths popíše cesty pro Diagnostiku.
func (n *Node) inetPaths() []string {
	n.inet.mu.Lock()
	defer n.inet.mu.Unlock()
	out := []string{}
	for _, u := range n.inet.links {
		if u.said != "" {
			out = append(out, u.iface.Name+": "+u.said)
		}
	}
	slices.Sort(out)
	return out
}

func (n *Node) inetBehind() int {
	n.inet.mu.Lock()
	defer n.inet.mu.Unlock()
	c := 0
	for _, t := range n.inet.askers {
		if time.Since(t) < 3*askEvery {
			c++
		}
	}
	return c
}
