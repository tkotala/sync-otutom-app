package node

import (
	"os"
	"slices"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

type ConnState struct {
	Kind  string `json:"kind"`
	Addr  string `json:"addr"`
	Iface string `json:"iface,omitempty"`
	RTTms int64  `json:"rttMs,omitempty"`
	Best  bool   `json:"best,omitempty"`
}

type PeerState struct {
	ID    identity.ID `json:"id"`
	Short string      `json:"short"`
	Name  string      `json:"name"`
	State string      `json:"state"` // spojeno | zkouším | čekám
	Why   string      `json:"why,omitempty"`
	Conns []ConnState `json:"conns"`
	Addrs []Addr      `json:"addrs"`
	Ver   string      `json:"ver,omitempty"`
	Upd   string      `json:"upd,omitempty"` // nejnovejsi | pripravena | predava | stara
}

type TransferState struct {
	ID     string      `json:"id"`
	Peer   identity.ID `json:"peer"`
	Name   string      `json:"name"`
	In     bool        `json:"in"`
	Size   int64       `json:"size"`
	Done   int64       `json:"done"`
	Rate   int64       `json:"rate"`
	State  string      `json:"state"`
	Err    string      `json:"err,omitempty"`
	Ended  time.Time   `json:"ended,omitzero"`
	Start  time.Time   `json:"start"`
	Active bool        `json:"active"`
}

type NearbyState struct {
	ID    identity.ID `json:"id"`
	Short string      `json:"short"`
	Name  string      `json:"name"`
	Addr  string      `json:"addr"`
}

// InternetState: vlastní přepínač dohromady se zákazem hotspotu na cestě.
type InternetState struct {
	Allowed  bool   `json:"allowed"`
	By       string `json:"by"`
	Checking bool   `json:"checking"`
	Behind   int    `json:"behind"` // kolik zařízení za námi se řídí naším přepínačem
}

type State struct {
	ID        identity.ID      `json:"id"`
	Short     string           `json:"short"`
	Name      string           `json:"name"`
	Port      int              `json:"port"`
	Switches  netpath.Switches `json:"switches"`
	Internet  InternetState    `json:"internet"`
	Received  string           `json:"received"`
	Log       LogState         `json:"log"`
	Peers     []PeerState      `json:"peers"`
	Nearby    []NearbyState    `json:"nearby"`
	Transfers []TransferState  `json:"transfers"`
	Folders   []folder.Status  `json:"folders"`
	Servers   []ServerState    `json:"servers"`
	Offers    []OfferState     `json:"offers"` // složky nabídnuté ostatními
	Limits    Limits           `json:"limits"`
	Keep      int              `json:"keep"`
	Lang      string           `json:"lang"`     // vybraný jazyk, prázdný = podle systému
	Networks  []string         `json:"networks"` // místní sítě, ve kterých zařízení právě je
	Hold      string           `json:"hold"`
	Power     string           `json:"power"`
	Update    UpdateState      `json:"update"`
	Unplaced  []string         `json:"unplaced"` // obnovené složky, které čekají na místo
	Backup    BackupState      `json:"backup"`
	Bluetooth *BTState         `json:"bluetooth,omitempty"` // jen kde ho zařízení umí
}

func (n *Node) State() State {
	s := State{ID: n.id.ID, Short: n.id.ID.Short(), Port: n.port, Log: n.log.state(),
		Peers: []PeerState{}, Nearby: []NearbyState{}, Transfers: []TransferState{}}
	s.Folders, s.Offers = n.folderStates()
	s.Servers = n.serverStates()
	s.Networks, s.Hold, s.Power = n.localNets(), n.hold(), n.powerName()
	x := n.net.Load()
	s.Internet = InternetState{Allowed: n.internetOK(), By: x.by, Checking: x.checking, Behind: n.inetBehind()}
	n.mu.Lock()
	s.Limits, s.Keep, s.Lang, s.Update = n.cfg.Limits, n.cfg.Keep, n.cfg.Lang, n.updateState()
	s.Unplaced, s.Backup = []string{}, BackupState{n.cfg.BackupAt, n.backupDir()}
	for _, id := range n.cfg.Unplaced {
		if f := n.folders[id]; f == nil || !f.Ready() { // co své místo už našlo, vyřadí při nejbližší příležitosti placed
			s.Unplaced = append(s.Unplaced, id)
		}
	}
	s.Limits.Networks = append([]string{}, s.Limits.Networks...)
	if n.btRadio != nil {
		s.Bluetooth = &BTState{n.btMax(), *n.btRadio}
	}
	s.Name, s.Switches, s.Received = n.cfg.Name, n.cfg.Switches, n.cfg.Received
	for _, pc := range n.cfg.Peers {
		p := n.peers[pc.ID]
		ps := PeerState{ID: pc.ID, Short: pc.ID.Short(), Name: pc.Name, State: "čekám", Conns: []ConnState{}, Addrs: slices.Clone(pc.Addrs), Ver: pc.Ver, Upd: n.peerUpdate(&pc, s.Update.Newest)}
		if p != nil {
			best := p.best()
			for _, c := range p.conns {
				ps.Conns = append(ps.Conns, ConnState{Kind: c.kind.String(), Addr: c.raddr.String(), Iface: c.iface, RTTms: c.rtt.Load() / 1e6, Best: c == best})
			}
			switch {
			case best != nil:
				ps.State = "spojeno"
			case p.try > 0:
				ps.State, ps.Why = "zkouším", p.last
			default:
				ps.Why = p.last
			}
		}
		s.Peers = append(s.Peers, ps)
	}
	for id, x := range n.near {
		if time.Since(x.Seen) < 2*time.Minute {
			s.Nearby = append(s.Nearby, NearbyState{id, id.Short(), x.Tip.Name, x.Tip.Addr.String()})
		}
	}
	for _, t := range n.out {
		s.Transfers = append(s.Transfers, TransferState{ID: t.id, Peer: t.peer, Name: t.name, Size: t.size, Done: t.have,
			Rate: t.rate.PerSec(), State: t.state, Err: t.err, Ended: t.finished, Start: t.started,
			Active: t.state != StDone && t.state != StFailed})
	}
	in := make([]*incoming, 0, len(n.in))
	for _, t := range n.in {
		in = append(in, t)
	}
	n.mu.Unlock()
	for _, t := range in {
		t.mu.Lock()
		s.Transfers = append(s.Transfers, TransferState{ID: t.id, Peer: t.peer, Name: t.name, In: true, Size: t.size, Done: t.have,
			Rate: t.rate.PerSec(), State: t.state, Err: t.err, Ended: t.finished, Start: t.started,
			Active: t.state != StDone && t.state != StFailed})
		t.mu.Unlock()
	}
	slices.SortFunc(s.Transfers, func(a, b TransferState) int { return b.Start.Compare(a.Start) })
	slices.SortFunc(s.Nearby, func(a, b NearbyState) int { return compare(string(a.ID), string(b.ID)) })
	// Příjem bez spojení ve skutečnosti čeká.
	for i, t := range s.Transfers {
		if t.Active && t.State == StRun && !slices.ContainsFunc(s.Peers, func(p PeerState) bool { return p.ID == t.Peer && p.State == "spojeno" }) {
			s.Transfers[i].State = StWait
		}
	}
	return s
}

func compare(a, b string) int {
	if a < b {
		return -1
	} else if a > b {
		return 1
	}
	return 0
}

type Diag struct {
	Interfaces []netpath.Iface `json:"interfaces"`
	Paths      []string        `json:"paths"` // cesty do internetu
	Attempts   []Attempt       `json:"attempts"`
	Hints      []string        `json:"hints"`
	Log        []string        `json:"log"`
}

func (n *Node) Diag() Diag {
	d := Diag{Interfaces: n.interfaces(), Paths: n.inetPaths(), Attempts: []Attempt{}, Hints: []string{}, Log: n.log.lines()}
	n.mu.Lock()
	for _, a := range n.attempts {
		x := a
		x.Peer = n.nameOf(identity.ID(a.Peer))
		d.Attempts = append(d.Attempts, x)
	}
	n.mu.Unlock()
	slices.SortFunc(d.Attempts, func(a, b Attempt) int { return b.At.Compare(a.At) })
	vpn, local := false, false
	for _, i := range d.Interfaces {
		vpn = vpn || i.Tunnel
		local = local || i.Local() && !i.Virtual
	}
	if !local {
		d.Hints = append(d.Hints, "Zařízení teď není v žádné místní síti ani hotspotu.")
	}
	timeouts, gateway := 0, false
	for _, a := range d.Attempts {
		if a.OK || time.Since(a.At) > 2*time.Minute || a.Kind != netpath.LAN.String() {
			continue
		}
		switch a.Err {
		case "bez odpovědi", "adresa není dosažitelná":
			timeouts++
		case "VPN blokuje místní síť", "systém spojení zakázal (oprávnění k místní síti nebo VPN)":
			if vpn {
				d.Hints = append(d.Hints, "VPN blokuje místní síť, spojení může navázat jen druhé zařízení. V Tailscale povol u výstupního uzlu přístup do místní sítě, nebo výstupní uzel vypni. V Androidu nesmí být zapnuté „Blokovat připojení bez VPN“.")
			} else {
				d.Hints = append(d.Hints, "Chybí oprávnění k místní síti (Zařízení v okolí).")
			}
		case "na adrese aplikace neběží":
			gateway = gateway || a.Source == "brána sítě"
		}
	}
	if timeouts > 0 && gateway {
		d.Hints = append(d.Hints, "Síť funguje, ale zařízení v ní neodpovídá. Hotspot nebo Wi-Fi možná nepouští zařízení k sobě, nebo tam aplikace neběží.")
	}
	slices.Sort(d.Hints)
	d.Hints = slices.Compact(d.Hints)
	return d
}

// SendLog pošle dnešní log z paměti spárovanému zařízení a zapíše ho i do složky.
func (n *Node) SendLog(to identity.ID) error {
	go n.log.publish()
	f, err := n.OutboxFile()
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(n.log.lines(), "\n") + "\n")
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	return n.SendTemp(to, f.Name(), n.Name()+" "+time.Now().Format("2006-01-02 15.04.05")+".log.txt")
}
