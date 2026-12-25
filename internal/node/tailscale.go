package node

import (
	"context"
	"encoding/json"
	"net/netip"
	"os/exec"
	"time"
)

type tsState struct {
	at    time.Time
	peers map[netip.Addr]netip.AddrPort // adresa Tailscale -> právě používaná přímá adresa (prázdná = přes relay nebo neznámá)
}

// readTailscale se zeptá místního programu tailscale. Na Androidu není k dispozici.
func readTailscale(ctx context.Context) *tsState {
	path, err := exec.LookPath("tailscale")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "status", "--json")
	hideWindow(cmd)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseTailscale(out)
}

func parseTailscale(out []byte) *tsState {
	var st struct {
		Peer map[string]struct {
			TailscaleIPs []netip.Addr
			CurAddr      string
			Online       bool
		}
	}
	if json.Unmarshal(out, &st) != nil {
		return nil
	}
	t := &tsState{at: time.Now(), peers: map[netip.Addr]netip.AddrPort{}}
	for _, p := range st.Peer {
		cur, _ := netip.ParseAddrPort(p.CurAddr)
		if !p.Online && !cur.IsValid() {
			continue
		}
		for _, a := range p.TailscaleIPs {
			t.peers[a] = cur
		}
	}
	return t
}
