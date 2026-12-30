// Package node drží spojení se spárovanými zařízeními po nejlepší povolené cestě.
package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/discovery"
	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/pairing"
	"github.com/tkotala/sync-otutom-app/internal/texts"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

type Options struct {
	Dir      string // klíč a nastavení
	Name     string // výchozí název
	Received string // výchozí složka přijatých souborů
	LogDir   string // výchozí hlavní složka logů, podsložku si aplikace přidá
	Port     int
	Switches *netpath.Switches // výchozí přepínače
	Platform netpath.Platform
	Vault    Vault // nil = co nabízí systém
	Version  string
	NoMDNS   bool
	Store    bool // z obchodu s aplikacemi: nové verze dodává obchod, instalačky se nestahují ani nepředávají
}

type peer struct {
	id    identity.ID
	kick  chan struct{}
	stop  context.CancelFunc
	conns []*conn // pod Node.mu
	last  string  // proč není spojeno
	try   int     // kolik pokusů právě běží
	busy  map[netip.AddrPort]bool
}

type nearby struct {
	Tip  discovery.Tip
	Seen time.Time
}

type Attempt struct {
	At     time.Time `json:"at"`
	Peer   string    `json:"peer"`
	Addr   string    `json:"addr"`
	Source string    `json:"source"`
	Kind   string    `json:"kind"`
	Iface  string    `json:"iface,omitempty"`
	MS     int64     `json:"ms"`
	OK     bool      `json:"ok"`
	Err    string    `json:"err,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

type Node struct {
	id      *identity.Identity
	dir     string
	plat    netpath.Platform
	log     *logger
	ln      net.Listener
	lnIf    map[string]net.Listener // jen vlákno monitor (a Start před ním)
	port    int
	disc    *discovery.Service
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan bool // změna sítě; true = i bez rozdílu v rozhraních
	seq     atomic.Uint64
	version string
	store   bool
	netDesc string // jen vlákno monitor

	ifs atomic.Pointer[[]netpath.Iface]
	sw  atomic.Pointer[netpath.Switches]
	ts  atomic.Pointer[tsState]
	net atomic.Pointer[inetState]

	inet *inet

	held  atomic.Pointer[string] // proč složky stojí
	power atomic.Int32           // 0 = neznámé

	mu       sync.Mutex
	cfg      Config
	peers    map[identity.ID]*peer
	near     map[identity.ID]nearby
	offer    *pairing.Offer
	attempts map[string]Attempt
	out      map[string]*outgoing
	in       map[string]*incoming

	folders   map[string]*folder.Folder
	locks     folder.Locks      // zámky souborů společné složkám, které se překrývají
	big       chan struct{}     // jeden velký soubor naráz přes všechny složky
	folderErr map[string]string // proč se složka neotevřela
	offers    map[identity.ID][]offered
	servers   map[string]*server
	folderMu  sync.Mutex // přidání, změna a odebrání složky po jednom

	getMu sync.Mutex
	gets  map[string]*fget

	upd     updateInfo // pod mu
	btRadio *string    // pod mu; nil = zařízení Bluetooth neumí, jinak proč neběží

	langMu sync.Mutex  // stahování a soubory jazyků
	pack   *texts.Lang // vybraný stažený jazyk, pod mu

	vault Vault
	keyMu sync.Mutex
	far   map[string]*farLink // pod mu
	key   []byte              // klíč k heslům serverů

	saveMu sync.Mutex
	closed bool // pod saveMu
}

func Start(o Options) (*Node, error) {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50) // běží pořád na pozadí: méně paměti je víc než trocha procesoru
	}
	if err := applyRestore(o.Dir); err != nil {
		return nil, fmt.Errorf("obnovu ze zálohy nejde dokončit: %w", err)
	}
	id, err := identity.LoadOrCreate(o.Dir)
	if err != nil {
		return nil, err
	}
	sw := netpath.Doma
	if o.Switches != nil {
		sw = *o.Switches
	}
	port := o.Port
	if port == 0 {
		port = DefaultPort
	} else if port < 0 { // zkoušky: libovolný volný
		port = 0
	}
	cfg, err := loadConfig(o.Dir, Config{Name: o.Name, Port: port, Switches: sw, Received: o.Received, Log: LogConfig{Dir: o.LogDir, Days: logDays}, Keep: folder.DefaultKeep})
	if err != nil {
		return nil, fmt.Errorf("nastavení nejde přečíst: %w", err)
	}
	for i := range cfg.Peers { // zbytky po verzi, která brala loopback jako adresu zařízení
		cfg.Peers[i].Addrs = slices.DeleteFunc(cfg.Peers[i].Addrs, func(a Addr) bool {
			ip, err := netip.ParseAddr(a.Host)
			return err == nil && ip.IsLoopback() && !a.Manual && a.Source != "párování"
		})
	}
	n := &Node{id: id, version: o.Version, store: o.Store, dir: o.Dir, plat: o.Platform, cfg: cfg, log: newLogger(cfg.Name, o.Version, filepath.Join(o.Dir, "logy"), cfg.Log, logEvery),
		wake: make(chan bool, 1), peers: map[identity.ID]*peer{}, near: map[identity.ID]nearby{},
		servers: map[string]*server{}, vault: o.Vault, folders: map[string]*folder.Folder{}, big: make(chan struct{}, 1), folderErr: map[string]string{}, offers: map[identity.ID][]offered{}, gets: map[string]*fget{},
		attempts: map[string]Attempt{}, out: map[string]*outgoing{}, in: map[string]*incoming{}}
	if n.vault == nil {
		n.vault = systemVault()
	}
	n.sw.Store(&cfg.Switches)
	n.net.Store(&inetState{})
	n.held.Store(new(string))
	n.inet = newInet(cfg.Bans)
	n.ctx, n.cancel = context.WithCancel(context.Background())
	if n.ln, err = listenMain(cfg.Port); err != nil {
		n.cancel()
		return nil, fmt.Errorf("port %d je obsazený: %w", cfg.Port, err)
	}
	n.port = n.ln.Addr().(*net.TCPAddr).Port
	n.log.Log("start, zařízení %s, port %d", id.ID.Short(), n.port)
	// Odchozí kopie z minula: seznam odesílání se neukládá, nikdo je už nepošle.
	if old, _ := filepath.Glob(filepath.Join(o.Dir, "odchozi", "odeslat-*")); len(old) > 0 {
		for _, f := range old {
			os.Remove(f)
		}
	}
	n.loadRelease()
	n.pack = n.loadPack(n.langStored(), n.cfg.Lang)
	n.loadInterfaces()
	n.checkLimits()
	n.listenIfaces()
	n.disc = discovery.Start(discovery.Config{Self: id.ID, Name: n.Name, Port: n.port, Platform: o.Platform,
		Allowed: func(a netip.Addr) bool {
			k, _ := n.classify(a)
			return n.allowed(k, a) == ""
		},
		OnTip: n.onTip, OnExtra: n.onExtra, Log: func(s string) { n.log.Log("%s", s) }, NoMDNS: o.NoMDNS})
	n.disc.SetInterfaces(n.interfaces())
	n.inetNetwork()
	go n.inetAnnounce()
	for _, p := range cfg.Peers {
		n.startPeer(p.ID)
	}
	n.startFolders()
	for _, c := range cfg.Servers {
		n.startServer(c)
	}
	go n.acceptLoop(n.ln)
	go n.monitor()
	return n, nil
}

func (n *Node) Close() {
	n.log.Log("aplikace končí")
	n.cancel()
	n.ln.Close()
	for _, c := range n.allConns() {
		c.close("aplikace končí")
	}
	n.disc.Close()
	n.dropServers("")
	n.closeFolders()
	n.mu.Lock()
	var in []*incoming
	for _, t := range n.in {
		in = append(in, t)
	}
	n.mu.Unlock()
	for _, t := range in { // pořadí zámků je vždy t.mu, pak Node.mu
		t.closeFile()
	}
	n.save()
	n.saveMu.Lock()
	n.closed = true // opozdilá vlákna už na disk nesáhnou
	n.saveMu.Unlock()
	n.log.close()
}

func (n *Node) ID() identity.ID              { return n.id.ID }
func (n *Node) Name() string                 { n.mu.Lock(); defer n.mu.Unlock(); return n.cfg.Name }
func (n *Node) Port() int                    { return n.port }
func (n *Node) interfaces() []netpath.Iface  { return *n.ifs.Load() }
func (n *Node) Logf(format string, a ...any) { n.log.Log(format, a...) }
func (n *Node) peer(id identity.ID) *peer    { n.mu.Lock(); defer n.mu.Unlock(); return n.peers[id] }

func (n *Node) allConns() []*conn {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []*conn
	for _, p := range n.peers {
		out = append(out, p.conns...)
	}
	return out
}

// save uloží nastavení mimo hlavní zámek; pořadí hlídá saveMu.
func (n *Node) save() {
	n.saveMu.Lock()
	defer n.saveMu.Unlock()
	if n.closed {
		return
	}
	c := n.snapshot()
	if err := saveConfig(n.dir, c); err != nil {
		n.log.Log("nastavení nejde uložit: %v", err)
	}
}

// snapshot je kopie nastavení, na kterou se smí sahat bez zámku.
func (n *Node) snapshot() Config {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := n.cfg
	c.Peers = make([]PeerConfig, len(n.cfg.Peers))
	for i, p := range n.cfg.Peers {
		p.Addrs = slices.Clone(p.Addrs)
		c.Peers[i] = p
	}
	c.Finished = map[string]string{}
	for k, v := range n.cfg.Finished {
		c.Finished[k] = v
	}
	return c
}

// peerCfg volat se zámkem.
func (n *Node) peerCfg(id identity.ID) *PeerConfig {
	for i := range n.cfg.Peers {
		if n.cfg.Peers[i].ID == id {
			return &n.cfg.Peers[i]
		}
	}
	return nil
}

// ---- síť ----

func (n *Node) allowed(k netpath.Kind, a netip.Addr) string {
	why := n.forbidden(k, a)
	if why == "" && k == netpath.Tailscale && n.net.Load().checking && !n.tsLocal(a) {
		return "zjišťuji, zda hotspot dovoluje internet"
	}
	return why
}

// allowedSoon jako allowed, ale chvíli počká, než se zjistí, zda hotspot dovoluje internet.
// Bez čekání by párování v prvních sekundách po startu skončilo chybou.
func (n *Node) allowedSoon(ctx context.Context, k netpath.Kind, a netip.Addr) string {
	end := time.Now().Add(checkWait)
	for n.net.Load().checking && n.forbidden(k, a) == "" && n.allowed(k, a) != "" && time.Now().Before(end) && ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)
	}
	return n.allowed(k, a)
}

// forbidden jako allowed, ale zjišťování běžící spojení ještě neruší.
func (n *Node) forbidden(k netpath.Kind, a netip.Addr) string {
	sw, by := *n.sw.Load(), n.net.Load().by
	if by != "" && sw.Internet {
		sw.Internet = false
		if k == netpath.Tailscale && sw.Tailscale && !n.tsLocal(a) {
			return "internet zakázal hotspot " + by
		}
	}
	return sw.Allowed(k, k == netpath.Tailscale && n.tsLocal(a))
}

// tsLocal: Tailscale k adrese právě teď vede přímo přes adresu v místní síti.
func (n *Node) tsLocal(a netip.Addr) bool {
	t := n.ts.Load()
	if t == nil || time.Since(t.at) > 20*time.Second {
		return false
	}
	cur := t.peers[a.Unmap()]
	if !cur.IsValid() {
		return false
	}
	k, _ := n.classify(cur.Addr())
	return k == netpath.LAN
}

func (n *Node) loadInterfaces() bool {
	ifs, err := n.plat.Interfaces()
	if err != nil {
		n.log.Log("rozhraní nejdou zjistit: %v", err)
		if n.ifs.Load() != nil {
			return false
		}
	}
	old := n.ifs.Swap(&ifs)
	return old == nil || !reflect.DeepEqual(*old, ifs)
}

// NetworkChanged oznámí změnu sítě nebo probuzení (Android); spustí pokus hned.
func (n *Node) NetworkChanged() {
	select {
	case n.wake <- true:
	default:
	}
}

func (n *Node) monitor() {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	n.networkChanged()
	last := time.Now()
	lastQuery := time.Now()
	for {
		forced := false
		select {
		case <-n.ctx.Done():
			for _, l := range n.lnIf {
				l.Close()
			}
			return
		case <-t.C:
		case forced = <-n.wake:
		}
		// Round(0) zahodí monotónní čas, který ve spánku stojí.
		slept := time.Now().Round(0).Sub(last.Round(0)) > 15*time.Second
		last = time.Now()
		if n.loadInterfaces() || forced || slept {
			n.networkChanged()
			lastQuery = time.Now()
			continue
		}
		n.inetTick()
		n.updateTick()
		if n.sw.Load().Tailscale && (!n.internetOK() || time.Since(lastQuery) > 25*time.Second) {
			n.ts.Store(readTailscale(n.ctx))
		}
		n.enforce()
		n.pruneRedundant()
		n.btTick()
		n.placed()
		n.stalled()
		every := 5 * time.Minute
		if n.waiting() {
			every = 30 * time.Second
		}
		if time.Since(lastQuery) > every {
			lastQuery = time.Now()
			go n.disc.Query(n.ctx, n.queryTargets(), false)
		}
	}
}

func (n *Node) networkChanged() {
	n.checkLimits()
	ifs := n.interfaces()
	var desc []string
	for _, i := range ifs {
		if i.Virtual {
			continue
		}
		d := i.Name
		for _, a := range i.Addrs {
			if a.Addr().Is4() {
				d += " " + a.String()
			}
		}
		if i.Gateway.IsValid() {
			d += " brána " + i.Gateway.String()
		}
		if i.Tunnel {
			d += " (VPN)"
			for _, r := range i.Routes {
				if r.Bits() == 0 {
					d += " bere vše"
					break
				}
			}
		}
		if i.Cellular {
			d += " (mobilní data)"
		}
		desc = append(desc, d)
	}
	if s := strings.Join(desc, " | "); s != n.netDesc {
		n.netDesc = s
		n.log.Log("síť: %s", s)
		n.pokeAll()
	}
	n.inetNetwork()
	n.enforce()
	n.listenIfaces()
	n.disc.SetInterfaces(ifs)
	n.inetTick()
	n.Rescan()
	if n.sw.Load().Tailscale { // až po LAN, dotaz může trvat
		n.ts.Store(readTailscale(n.ctx))
		n.kickAll()
	}
}

// Rescan hned zkusí všechno, včetně projití místní /24.
func (n *Node) Rescan() {
	go n.disc.Query(n.ctx, n.queryTargets(), true)
	n.kickAll()
}

func (n *Node) kickAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.peers {
		p.wake()
	}
}

func (p *peer) wake() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func (n *Node) queryTargets() []netip.AddrPort {
	var out []netip.AddrPort
	n.mu.Lock()
	for _, p := range n.cfg.Peers {
		for _, a := range p.Addrs {
			if ip, err := netip.ParseAddr(a.Host); err == nil {
				out = append(out, netip.AddrPortFrom(ip, uint16(a.Port)))
			}
		}
	}
	n.mu.Unlock()
	if t := n.ts.Load(); t != nil {
		for a := range t.peers {
			if a.Is4() {
				out = append(out, netip.AddrPortFrom(a, DefaultPort))
			}
		}
	}
	return out
}

// enforce zavře spojení, která už přepínače nebo síť nedovolují.
func (n *Node) enforce() {
	ifs := n.interfaces()
	for _, c := range n.allConns() {
		if c.kind == netpath.Bluetooth { // hlídá si ho rádio a btTick
			continue
		}
		k, _ := n.classify(c.raddr.Addr())
		if k != c.kind {
			c.close("síť se změnila")
		} else if why := n.forbidden(k, c.raddr.Addr()); why != "" {
			c.close(why)
		} else if !c.local.IsLoopback() && !hasAddr(ifs, c.local) {
			c.close("vlastní adresa " + c.local.String() + " už neplatí")
		}
	}
}

func hasAddr(ifs []netpath.Iface, a netip.Addr) bool {
	for _, i := range ifs {
		for _, p := range i.Addrs {
			if p.Addr() == a.WithZone("") {
				return true
			}
		}
	}
	return false
}

func (n *Node) waiting() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.peers {
		if p.fast() == nil {
			return true
		}
	}
	return false
}

func (n *Node) SetSwitches(s netpath.Switches) {
	n.sw.Store(&s)
	n.mu.Lock()
	n.cfg.Switches = s
	n.mu.Unlock()
	n.pokeAll()
	n.log.Log("přepínače: LAN %v, Tailscale %v, Internet %v", s.LAN, s.Tailscale, s.Internet)
	go n.inetAnnounce() // platí i pro zařízení za námi
	n.enforce()         // hned; čerstvý stav Tailscale může cestu zase povolit
	n.save()
	n.NetworkChanged()
}

// ownAddrs volat se zámkem; jsou to jen tipy pro druhou stranu.
func (n *Node) ownAddrs() []string {
	var lan, ts []string
	for _, i := range n.interfaces() {
		if i.Cellular || i.Virtual {
			continue
		}
		for _, p := range i.Addrs {
			switch a := p.Addr(); {
			case !a.Is4() || a.IsLinkLocalUnicast():
			case netpath.IsTailscale(a):
				ts = append(ts, a.String())
			case !i.Tunnel:
				lan = append(lan, a.String())
			}
		}
	}
	if len(lan) > 6 {
		lan = lan[:6]
	}
	return append(lan, ts...)
}

// ---- zařízení ----

func (n *Node) startPeer(id identity.ID) *peer {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.peers[id]; p != nil {
		return p
	}
	ctx, stop := context.WithCancel(n.ctx)
	p := &peer{id: id, kick: make(chan struct{}, 1), stop: stop, busy: map[netip.AddrPort]bool{}}
	n.peers[id] = p
	go n.dialLoop(ctx, p)
	return p
}

func (n *Node) onTip(t discovery.Tip) {
	if t.Addr.Addr().IsLoopback() { // přeposlal ji místní prostředník, adresa odesílatele to není
		return
	}
	n.mu.Lock()
	pc := n.peerCfg(t.ID)
	if pc == nil {
		if len(n.near) < 100 || !n.near[t.ID].Seen.IsZero() {
			n.near[t.ID] = nearby{t, time.Now()}
		}
		n.mu.Unlock()
		return
	}
	var added bool
	pc.Addrs, added = addAddr(pc.Addrs, Addr{Host: t.Addr.Addr().String(), Port: int(t.Addr.Port()), Source: t.Source, Seen: time.Now()})
	p := n.peers[t.ID]
	idle := p != nil && len(p.conns) == 0
	name := pc.Name
	n.mu.Unlock()
	if added {
		n.log.Log("%s nalezeno na %s (%s)", name, t.Addr, t.Source)
		n.save()
	}
	if p == nil {
		return
	}
	if k, _ := n.classify(t.Addr.Addr()); idle && n.allowed(k, t.Addr.Addr()) == "" {
		// Hned a zvlášť: běžící kolo může ještě čekat na mrtvé adresy.
		go func() {
			ctx, cancel := context.WithTimeout(n.ctx, 9*time.Second)
			defer cancel()
			n.try(ctx, p, candidate{ap: t.Addr, kind: k, source: t.Source})
		}()
	} else if added {
		p.wake()
	}
}

type candidate struct {
	ap     netip.AddrPort
	kind   netpath.Kind
	source string
	rank   int
}

// candidates vrátí povolené adresy lepšího druhu než dosavadní spojení.
func (n *Node) candidates(ctx context.Context, p *peer) ([]candidate, string) {
	n.mu.Lock()
	pc := n.peerCfg(p.id)
	if pc == nil {
		n.mu.Unlock()
		return nil, ""
	}
	addrs := slices.Clone(pc.Addrs)
	best := netpath.Other
	if c := p.best(); c != nil {
		best = c.kind
	}
	n.mu.Unlock()
	ifs := n.interfaces()
	why := "zatím neznám žádnou adresu, hledám"
	seen := map[netip.AddrPort]bool{}
	var out []candidate
	add := func(ip netip.Addr, port int, source string, rank int) {
		ap := netip.AddrPortFrom(ip.Unmap(), uint16(port))
		if seen[ap] {
			return
		}
		seen[ap] = true
		k, _ := n.classify(ap.Addr())
		if w := n.allowed(k, ap.Addr()); w != "" {
			why = w
			return
		}
		if k > best {
			out = append(out, candidate{ap, k, source, rank})
		}
	}
	for _, a := range addrs {
		rank := 1
		if a.Preferred {
			rank = 0
		}
		if ip, err := netip.ParseAddr(a.Host); err == nil {
			add(ip, a.Port, a.Source, rank)
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		ips, err := net.DefaultResolver.LookupNetIP(rctx, "ip", a.Host)
		cancel()
		if err != nil {
			why = "název " + a.Host + " nejde přeložit"
		}
		for _, ip := range ips {
			add(ip, a.Port, a.Host, rank)
		}
	}
	for _, i := range ifs {
		if i.Local() && !i.Virtual && i.Gateway.IsValid() {
			add(i.Gateway, DefaultPort, "brána sítě", 2)
		}
	}
	slices.SortStableFunc(out, func(a, b candidate) int {
		if a.kind != b.kind {
			return int(b.kind) - int(a.kind)
		}
		return a.rank - b.rank
	})
	return out, why
}

// best volat se zámkem: nejlepší druh cesty, při shodě nejstarší spojení.
func (p *peer) best() *conn {
	var b *conn
	for _, c := range p.conns {
		if b == nil || c.kind > b.kind || c.kind == b.kind && c.seq < b.seq {
			b = c
		}
	}
	return b
}

func (n *Node) dialLoop(ctx context.Context, p *peer) {
	wait := time.Duration(0)
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.kick:
			timer.Stop()
			wait = 0
		case <-timer.C:
		}
		n.mu.Lock()
		c := p.best()
		n.mu.Unlock()
		if c != nil && c.kind == netpath.LAN {
			wait = 5 * time.Minute
			continue
		}
		ok := n.race(ctx, p)
		switch {
		case ok:
			wait = 0
		case c != nil: // jede Tailscale, LAN zkoušet šetrně
			wait = 30 * time.Second
		default:
			wait = min(max(500*time.Millisecond, wait*2), 30*time.Second)
		}
	}
}

// race zkusí všechny adresy souběžně; Tailscale startuje o 300 ms později.
func (n *Node) race(parent context.Context, p *peer) bool {
	list, why := n.candidates(parent, p)
	if len(list) == 0 {
		n.mu.Lock()
		if p.last != why && len(p.conns) == 0 {
			n.log.Log("%s čeká: %s", n.nameOf(p.id), why)
		}
		p.last = why
		n.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithTimeout(parent, 9*time.Second)
	defer cancel()
	res := make(chan error, len(list))
	for i, c := range list {
		go func() {
			delay := time.Duration(i) * 15 * time.Millisecond
			if c.kind == netpath.Tailscale && list[0].kind == netpath.LAN {
				delay += 300 * time.Millisecond
			}
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				res <- ctx.Err()
				return
			}
			err := n.try(ctx, p, c)
			res <- err
		}()
	}
	var last error
	won := false
	for range list {
		if err := <-res; err == nil {
			won = true
			cancel()
		} else if !won {
			last = err
		}
	}
	n.mu.Lock()
	if won || len(p.conns) > 0 {
		p.last = ""
	} else {
		p.last = human(last)
	}
	n.mu.Unlock()
	return won
}

var errBusy = errors.New("tahle adresa se už zkouší")

// try zkusí jednu adresu a zapíše výsledek do Diagnostiky.
func (n *Node) try(ctx context.Context, p *peer, c candidate) error {
	n.mu.Lock()
	if p.busy[c.ap] {
		n.mu.Unlock()
		return errBusy
	}
	p.busy[c.ap] = true
	p.try++
	n.mu.Unlock()
	start := time.Now()
	got, err := n.connect(ctx, p, c.ap)
	n.mu.Lock()
	delete(p.busy, c.ap)
	p.try--
	n.mu.Unlock()
	at := Attempt{At: start, Peer: string(p.id), Addr: c.ap.String(), Source: c.source, Kind: c.kind.String(), MS: time.Since(start).Milliseconds(), OK: err == nil}
	if got != nil {
		at.Iface = got.iface
	}
	if err != nil {
		at.Err, at.Detail = human(err), err.Error()
	}
	if err == nil || !errors.Is(ctx.Err(), context.Canceled) {
		n.record(at)
	}
	return err
}

func (n *Node) record(a Attempt) {
	n.mu.Lock()
	key := a.Peer + a.Addr
	old := n.attempts[key]
	n.attempts[key] = a
	if len(n.attempts) > 200 {
		oldest := key
		for k, x := range n.attempts {
			if x.At.Before(n.attempts[oldest].At) {
				oldest = k
			}
		}
		delete(n.attempts, oldest)
	}
	name := n.nameOf(identity.ID(a.Peer))
	n.mu.Unlock()
	if old.OK == a.OK && old.Err == a.Err && !old.At.IsZero() && !a.OK {
		return // opakovaný stejný neúspěch log nezahlcuje
	}
	if a.OK {
		n.log.Log("%s: %s %s spojeno za %d ms", name, a.Kind, a.Addr, a.MS)
	} else {
		n.log.Log("%s: %s %s (%s) nejde: %s", name, a.Kind, a.Addr, a.Source, a.Detail)
	}
}

// nameOf volat se zámkem.
func (n *Node) nameOf(id identity.ID) string {
	if p := n.peerCfg(id); p != nil {
		return p.Name
	}
	return id.Short()
}

func (n *Node) addConn(c *conn, hello wire.Msg) bool {
	n.mu.Lock()
	pc := n.peerCfg(c.p.id)
	// Přepínač se mohl změnit během navazování.
	if pc == nil || n.peers[c.p.id] != c.p || n.ctx.Err() != nil || c.kind != netpath.Bluetooth && n.allowed(c.kind, c.raddr.Addr()) != "" || c.kind == netpath.Bluetooth && !n.btWanted(c.p) {
		n.mu.Unlock()
		return false
	}
	var stale []*conn
	if hello.Gen > pc.Gen { // zařízení se obnovilo ze zálohy, dosavadní spojení vedou k jeho staré kopii
		pc.Gen, stale = hello.Gen, slices.Clone(c.p.conns)
	}
	n.cfg.GenNew = false
	c.seq = n.seq.Add(1)
	c.p.conns = append(c.p.conns, c)
	c.p.last = ""
	n.peerVersion(pc, hello.Ver, hello.Plat)
	now := time.Now()
	port := int(c.raddr.Port())
	src := ""
	if !c.dial {
		port, src = hello.Port, "příchozí spojení"
	}
	if port > 0 && port < 65536 && c.raddr.IsValid() && (c.dial || !c.raddr.Addr().IsLoopback()) {
		pc.Addrs, _ = addAddr(pc.Addrs, Addr{Host: c.raddr.Addr().String(), Port: port, Source: src, Verified: now, Seen: now})
	}
	for i, h := range hello.Addrs {
		if ip, err := netip.ParseAddr(h); err == nil && i < 8 && hello.Port > 0 && hello.Port < 65536 && !ip.IsLoopback() {
			pc.Addrs, _ = addAddr(pc.Addrs, Addr{Host: ip.String(), Port: hello.Port, Source: "oznámená zařízením", Seen: now})
		}
	}
	if hello.Name != "" && len(hello.Name) < 200 {
		pc.Name = hello.Name
	}
	name, best := pc.Name, c.p.best() == c
	n.mu.Unlock()
	for _, x := range stale {
		x.close("zařízení bylo obnoveno jinde")
	}
	n.log.Log("%s: spojeno přes %s %s (%s)", name, c.kind, c.raddr, map[bool]string{true: "navázáno odsud", false: "navázala druhá strana"}[c.dial])
	go c.writeLoop()
	go c.readLoop()
	go c.serveLoop()
	go n.inetTell(c, n.inetSay("")) // kdo se právě připojil, dozví se zákaz hned
	if best {
		n.resume(c)
	}
	n.relTell(c)
	go n.rewire(c.p)
	if c.kind != netpath.LAN {
		c.p.wake() // zkusit ještě LAN
	}
	go n.save()
	return true
}

func (n *Node) dropConn(c *conn, why string) {
	n.mu.Lock()
	i := slices.Index(c.p.conns, c)
	if i < 0 {
		n.mu.Unlock()
		return
	}
	wasBest := c.p.best() == c
	c.p.conns = slices.Delete(c.p.conns, i, i+1)
	next := c.p.best()
	if next == nil {
		c.p.last = why
	}
	name := n.nameOf(c.p.id)
	n.mu.Unlock()
	n.log.Log("%s: konec spojení %s %s: %s", name, c.kind, c.raddr, why)
	if wasBest && next != nil {
		n.resume(next)
	}
	go n.rewire(c.p) // zvlášť: volající může držet zámek přenosu
	c.p.wake()
}

// pruneRedundant zavře po 10 s přebytečná spojení. Rozhoduje jen zařízení
// s nižším ID, aby každá strana nezavřela to druhé.
func (n *Node) pruneRedundant() {
	var kill []*conn
	n.mu.Lock()
	for _, p := range n.peers {
		b := p.best()
		if b == nil || n.id.ID > p.id || time.Since(b.since) < 10*time.Second {
			continue
		}
		for _, c := range p.conns {
			if c != b && time.Since(c.since) > 10*time.Second {
				kill = append(kill, c)
			}
		}
	}
	n.mu.Unlock()
	for _, c := range kill {
		c.close("přebytečné, běží lepší cesta")
	}
}

func (n *Node) renamed(p *peer, name string) {
	if name == "" || len(name) > 200 {
		return
	}
	n.mu.Lock()
	if pc := n.peerCfg(p.id); pc != nil {
		pc.Name = name
	}
	n.mu.Unlock()
	n.save()
}

func (n *Node) Forget(id identity.ID) {
	n.mu.Lock()
	p := n.peers[id]
	delete(n.peers, id)
	delete(n.offers, id)
	var changed []folder.Config
	folders := slices.Clone(n.cfg.Folders)
	for i := range folders {
		if slices.Contains(folders[i].Peers, string(id)) {
			folders[i].Peers = slices.DeleteFunc(slices.Clone(folders[i].Peers), func(p string) bool { return p == string(id) })
			changed = append(changed, folders[i])
		}
	}
	n.cfg.Folders = folders
	n.cfg.Peers = slices.DeleteFunc(n.cfg.Peers, func(c PeerConfig) bool { return c.ID == id })
	var conns []*conn
	if p != nil {
		p.stop()
		conns = slices.Clone(p.conns)
	}
	n.mu.Unlock()
	for _, c := range conns {
		c.close("spárování zrušeno")
	}
	for _, c := range changed {
		if f := n.folder(c.ID); f != nil {
			f.SetConfig(c)
		}
	}
	n.log.Log("spárování s %s zrušeno", id.Short())
	n.save()
}

// AddAddr přidá ruční adresu (IP nebo název, volitelně s portem).
func (n *Node) AddAddr(id identity.ID, s string, preferred bool) error {
	host, port, err := splitAddr(s)
	if err != nil {
		return err
	}
	n.mu.Lock()
	pc := n.peerCfg(id)
	if pc == nil {
		n.mu.Unlock()
		return errors.New("neznámé zařízení")
	}
	pc.Addrs, _ = addAddr(pc.Addrs, Addr{Host: host, Port: port, Source: "zadaná ručně", Manual: true, Seen: time.Now()})
	for i := range pc.Addrs {
		if same := pc.Addrs[i].Host == host && pc.Addrs[i].Port == port; preferred {
			pc.Addrs[i].Preferred = same
		}
	}
	p := n.peers[id]
	n.mu.Unlock()
	n.save()
	p.wake()
	return nil
}

func (n *Node) RemoveAddr(id identity.ID, host string, port int) {
	n.mu.Lock()
	if pc := n.peerCfg(id); pc != nil {
		pc.Addrs = slices.DeleteFunc(pc.Addrs, func(a Addr) bool { return a.Host == host && a.Port == port })
	}
	n.mu.Unlock()
	n.save()
}

func splitAddr(s string) (string, int, error) {
	s = strings.TrimSpace(s)
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Unmap().String(), DefaultPort, nil
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().String(), int(ap.Port()), nil
	}
	host, port := s, DefaultPort
	if h, p, err := net.SplitHostPort(s); err == nil {
		host = h
		if _, err = fmt.Sscanf(p, "%d", &port); err != nil || port < 1 || port > 65535 {
			return "", 0, errors.New("neplatný port")
		}
	}
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " /:@") {
		return "", 0, errors.New("neplatná adresa")
	}
	return host, port, nil
}

func (n *Node) SetPrefs(name, received string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return errors.New("název zařízení musí mít 1–100 znaků")
	}
	if received == "" {
		return errors.New("chybí složka pro přijaté soubory")
	}
	if !filepath.IsAbs(received) {
		return errors.New("složku zadej celou cestou: " + received)
	}
	if err := os.MkdirAll(received, 0o755); err != nil {
		return err
	}
	n.mu.Lock()
	n.cfg.Name, n.cfg.Received = name, received
	c := n.cfg.Log
	n.mu.Unlock()
	n.log.set(name, c)
	n.log.Log("nastavení změněno")
	n.save()
	for _, c := range n.allConns() {
		c.send(wire.Msg{T: "name", Name: name})
	}
	return nil
}

// SetKeep nastaví, kolik dní zůstávají smazané a přepsané soubory v archivu složek bez vlastního nastavení.
func (n *Node) SetKeep(days int) error {
	if days < 1 || days > 3650 {
		return errors.New("v koši jde soubory držet 1 až 3650 dní")
	}
	n.mu.Lock()
	n.cfg.Keep = days
	n.mu.Unlock()
	n.save()
	return nil
}

func (n *Node) keep() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cfg.Keep
}

func resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// SetLog změní ukládání logů. Vypnutí ani jiná složka nic nemažou.
func (n *Node) SetLog(c LogConfig) error {
	if c.Dir = strings.TrimSpace(c.Dir); !filepath.IsAbs(c.Dir) {
		return errors.New("složku zadej celou cestou: " + c.Dir)
	}
	if c.Days < 1 || c.Days > 365 {
		return errors.New("dnů může být 1 až 365")
	}
	if !c.Off {
		if err := os.MkdirAll(logRoot(c.Dir), 0o755); err != nil {
			return err
		}
	}
	n.mu.Lock()
	n.cfg.Log = c
	name := n.cfg.Name
	n.mu.Unlock()
	n.log.set(name, c)
	n.log.Log("nastavení logů změněno")
	n.save()
	return nil
}

// SaveLog zapíše log do zvolené složky hned a pošle logy ve všech synchronizovaných složkách.
func (n *Node) SaveLog() error {
	if _, c := n.log.config(); c.Off {
		return errors.New("ukládání logů je vypnuté")
	}
	err := n.log.publish()
	n.sendLogs()
	return err
}

func (n *Node) sendLogs() {
	n.mu.Lock()
	list := slices.Collect(maps.Values(n.folders))
	n.mu.Unlock()
	for _, f := range list {
		f.SendLogs()
	}
}

// CleanLogs smaže logy, které vydalo tohle zařízení.
func (n *Node) CleanLogs() (int, error) { return n.log.clean() }

// Dir je složka s nastavením.
func (n *Node) Dir() string { return n.dir }
