package node

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"slices"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

// Bluetooth je nouzová cesta pro malé soubory: běží jen se zařízením, ke kterému nevede LAN ani Tailscale,
// a jen pro složky, které ji mají zapnutou na obou stranách. Rádio obsluhuje Kotlin, sem dává hotový proud
// bajtů; po něm jde stejné TLS s připnutými klíči jako po síti, takže Bluetooth samo zabezpečení řešit nemusí.

const (
	DefaultBTMax = 20 // MB
	MaxBTMax     = 500
)

// BTPlan říká rádiu, co má právě dělat. Vysílá zařízení s vyšším ID, hledá a volá to s nižším.
type BTPlan struct {
	Beacon string   `json:"beacon,omitempty"` // co vysílat; prázdné = nevysílat
	Seek   []string `json:"seek,omitempty"`   // koho hledat; prázdné = nehledat
}

type BTState struct {
	Max int    `json:"max"`
	Err string `json:"err,omitempty"` // proč rádio neběží
}

// btTag je jméno zařízení ve vzduchu. Každý den jiné a pozná ho jen ten, kdo ID zná, takže podle něj nejde nikoho sledovat.
func btTag(id identity.ID, day time.Time) string {
	s := sha256.Sum256([]byte("sync-otutom bluetooth " + string(id) + day.UTC().Format("2006-01-02")))
	return hex.EncodeToString(s[:6])
}

func (n *Node) btFolder(id string) bool { // volat s n.mu
	for _, f := range n.cfg.Folders {
		if f.ID == id {
			return f.BT && !f.Paused
		}
	}
	return false
}

// btWanted: se zařízením sdílíme složku s Bluetooth a jiné spojení není. Volat s n.mu.
func (n *Node) btWanted(p *peer) bool {
	if n.btRadio == nil || p.fast() != nil {
		return false
	}
	for _, f := range n.cfg.Folders {
		if f.BT && !f.Paused && slices.Contains(f.Peers, string(p.id)) {
			return true
		}
	}
	return false
}

// fast je nejlepší spojení kromě Bluetooth. Volat s n.mu.
func (p *peer) fast() *conn {
	if c := p.best(); c != nil && c.kind != netpath.Bluetooth {
		return c
	}
	return nil
}

func (n *Node) BluetoothPlan() (b BTPlan) {
	if n.hold() != "" {
		return
	}
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.btRadio == nil {
		n.btRadio = new(string)
	}
	for _, p := range n.peers {
		if !n.btWanted(p) || len(p.conns) > 0 {
			continue
		}
		if n.id.ID > p.id {
			b.Beacon = btTag(n.id.ID, now)
			continue
		}
		b.Seek = append(b.Seek, btTag(p.id, now))
		for _, d := range []time.Duration{-2 * time.Hour, 2 * time.Hour} { // kolem půlnoci a při nepřesných hodinách
			if t := btTag(p.id, now.Add(d)); !slices.Contains(b.Seek, t) {
				b.Seek = append(b.Seek, t)
			}
		}
	}
	slices.Sort(b.Seek)
	return
}

// BluetoothErr ohlásí, proč rádio neběží; prázdné = běží.
func (n *Node) BluetoothErr(s string) {
	n.mu.Lock()
	old := n.btRadio
	n.btRadio = &s
	n.mu.Unlock()
	if s != "" && (old == nil || *old != s) {
		n.log.Log("Bluetooth: %s", s)
	}
}

func (n *Node) SetBTMax(mb int) error {
	if mb < 1 || mb > MaxBTMax {
		return errors.New("největší soubor přes Bluetooth může mít 1 až 500 MB")
	}
	n.mu.Lock()
	n.cfg.BTMax = mb
	n.mu.Unlock()
	n.save()
	n.retryFolders()
	return nil
}

func (n *Node) btMax() int { // volat s n.mu
	if n.cfg.BTMax > 0 {
		return n.cfg.BTMax
	}
	return DefaultBTMax
}

// retryFolders: co čekalo na lepší spojení, zkusit znovu.
func (n *Node) retryFolders() {
	n.mu.Lock()
	list := slices.Clone(n.cfg.Folders)
	n.mu.Unlock()
	for _, c := range list {
		n.folderUp(c)
	}
}

// Fits: přes Bluetooth jen soubory do limitu, větší počkají na síť.
func (x folderNet) Fits(peer string, size int64) bool {
	c := x.conn(peer)
	if c == nil {
		return false
	}
	x.n.mu.Lock()
	defer x.n.mu.Unlock()
	return c.kind != netpath.Bluetooth || size <= int64(x.n.btMax())<<20
}

// Bluetooth převezme proud bajtů od rádia. Vrátí se, až je zařízení ověřené, nebo s chybou.
func (n *Node) Bluetooth(raw net.Conn, dial bool) error {
	t, id, err := n.handshake(n.ctx, raw, !dial)
	if err != nil {
		return err
	}
	var m wire.Msg
	if dial {
		err = wire.WriteMsg(t, n.hello(false))
	}
	if err == nil {
		m, err = wire.ReadMsg(t, helloMax)
	}
	if err == nil && (m.T != "hello" || m.Pair) {
		err = errors.New("neočekávaná odpověď")
	}
	p := n.peer(id)
	if err == nil && p == nil {
		err = errors.New("zařízení nejsou spárovaná")
	}
	if err == nil && !dial {
		err = wire.WriteMsg(t, n.hello(false))
	}
	if err == nil {
		c := n.newConn(p, t, netpath.Bluetooth, "", dial)
		c.slow = make(chan struct{}, 2)
		if n.addConn(c, m) {
			return nil
		}
		err = errors.New("Bluetooth už není potřeba")
	}
	raw.Close()
	return err
}

// btTick zavře Bluetooth, které už žádná složka nechce. Když vznikne lepší cesta, uklidí ho pruneRedundant.
func (n *Node) btTick() {
	var kill []*conn
	n.mu.Lock()
	for _, p := range n.peers {
		if c := p.best(); c != nil && c.kind == netpath.Bluetooth && !n.btWanted(p) {
			kill = append(kill, c)
		}
	}
	n.mu.Unlock()
	for _, c := range kill {
		c.close("Bluetooth už žádná složka nepoužívá")
	}
}
