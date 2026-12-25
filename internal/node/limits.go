package node

import (
	"errors"
	"net/netip"
	"slices"
)

// Limits omezují jen synchronizaci složek; ručně poslané soubory jdou vždy.
type Limits struct {
	Paused   bool     `json:"paused,omitempty"`
	Charging bool     `json:"charging,omitempty"` // jen při nabíjení
	Networks []string `json:"networks,omitempty"` // jen v těchto místních sítích, prázdné = všude
}

// Důvody, proč složky stojí; rozhraní je překládá.
const (
	HoldPaused  = "pauza"
	HoldPower   = "baterie"
	HoldNetwork = "sit"
)

const (
	powerUnknown = iota
	powerCharging
	powerBattery
)

func (n *Node) hold() string { return *n.held.Load() }

func (n *Node) powerName() string {
	switch n.power.Load() {
	case powerCharging:
		return "nabijeni"
	case powerBattery:
		return "baterie"
	}
	return ""
}

// localNets vrátí sítě, ve kterých zařízení právě je. Název Wi-Fi by na Androidu chtěl oprávnění k poloze,
// proto síť poznáváme podle adres.
func (n *Node) localNets() []string {
	out := []string{}
	for _, i := range n.interfaces() {
		if !i.Local() || i.Virtual {
			continue
		}
		for _, a := range i.Addrs {
			if s := a.Masked().String(); a.Addr().Is4() && !a.Addr().IsLoopback() && !a.Addr().IsLinkLocalUnicast() && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// checkLimits znovu posoudí podmínky; když se uvolní, složky hned pokračují.
func (n *Node) checkLimits() {
	n.mu.Lock()
	l := n.cfg.Limits
	why := ""
	switch {
	case l.Paused:
		why = HoldPaused
	case l.Charging && n.power.Load() == powerBattery:
		why = HoldPower
	case len(l.Networks) > 0 && !slices.ContainsFunc(n.localNets(), func(s string) bool { return slices.Contains(l.Networks, s) }):
		why = HoldNetwork
	}
	old := *n.held.Swap(&why)
	var list []interface{ Rescan() }
	for _, f := range n.folders {
		list = append(list, f)
	}
	n.mu.Unlock()
	if old == why {
		return
	}
	if why != "" {
		n.log.Log("složky stojí: %s", why)
		return
	}
	n.log.Log("složky pokračují")
	for _, f := range list {
		f.Rescan()
	}
	n.pokeAll()
}

func (n *Node) SetLimits(l Limits) error {
	for _, s := range l.Networks {
		if _, err := netip.ParsePrefix(s); err != nil {
			return errors.New("neplatná síť " + s)
		}
	}
	n.mu.Lock()
	n.cfg.Limits = l
	n.mu.Unlock()
	n.save()
	n.checkLimits()
	return nil
}

// SetPower hlásí systém: telefon se nabíjí, nebo jede na baterii.
func (n *Node) SetPower(charging bool) {
	v := int32(powerBattery)
	if charging {
		v = powerCharging
	}
	if n.power.Swap(v) != v {
		n.checkLimits()
	}
}
