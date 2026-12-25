package node

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

// radio předstírá Bluetooth: kdo hledá, najde toho, kdo vysílá.
func radio(t *testing.T, a, b *Node) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
			for _, x := range [][2]*Node{{a, b}, {b, a}} {
				p, q := x[0].BluetoothPlan(), x[1].BluetoothPlan()
				if q.Beacon == "" || !slices.Contains(p.Seek, q.Beacon) {
					continue
				}
				c, s := net.Pipe()
				go x[1].Bluetooth(s, false)
				if err := x[0].Bluetooth(c, true); err != nil {
					t.Logf("rádio: %v", err)
				}
			}
		}
	}()
}

func kinds(n *Node) (out []string) {
	for _, c := range n.State().Peers[0].Conns {
		out = append(out, c.Kind)
	}
	return
}

func TestBluetooth(t *testing.T) {
	a, b := start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	pair(t, a, b)
	connected(t, a, b)
	share := func(name string, bt bool) (string, string) {
		da, db := filepath.Join(t.TempDir(), name), filepath.Join(t.TempDir(), name)
		if err := a.AddFolder(folder.Config{Path: da, BT: bt, Peers: []string{string(b.ID())}}, false); err != nil {
			t.Fatal(err)
		}
		until(t, "nabídka", 10*time.Second, func() bool { return len(b.State().Offers) == 1 })
		o := b.State().Offers[0]
		if err := b.AddFolder(folder.Config{ID: o.ID, Name: o.Name, Path: db, BT: bt, Peers: []string{string(a.ID())}}, false); err != nil {
			t.Fatal(err)
		}
		return da, db
	}
	has := func(p, want string) func() bool {
		return func() bool { x, err := os.ReadFile(p); return err == nil && string(x) == want }
	}
	ba, bb := share("přes BLE", true)
	la, lb := share("jen LAN", false)
	os.WriteFile(filepath.Join(la, "0.txt"), []byte("0"), 0o644)
	until(t, "složka po LAN", 20*time.Second, has(filepath.Join(lb, "0.txt"), "0"))
	if err := a.SetBTMax(0); err == nil {
		t.Fatal("limit 0 prošel")
	}
	a.SetBTMax(1)
	b.SetBTMax(1)
	radio(t, a, b)
	time.Sleep(500 * time.Millisecond)
	if p := a.BluetoothPlan(); p.Beacon != "" || len(p.Seek) > 0 || slices.Contains(kinds(a), "Bluetooth") {
		t.Fatalf("Bluetooth běží, i když jede LAN: %+v", p)
	}

	set := func(on bool) {
		for _, n := range []*Node{a, b} {
			s := netpath.Switches{LAN: on, Tailscale: on, Internet: on}
			n.SetSwitches(s)
		}
	}
	set(false)
	until(t, "Bluetooth", 15*time.Second, func() bool { return isUp(a) && isUp(b) && slices.Equal(kinds(a), []string{"Bluetooth"}) })
	big := strings.Repeat("velký ", 300_000)
	os.WriteFile(filepath.Join(ba, "malý.txt"), []byte("malý"), 0o644)
	os.WriteFile(filepath.Join(ba, "velký.txt"), []byte(big), 0o644)
	os.WriteFile(filepath.Join(la, "1.txt"), []byte("1"), 0o644)
	until(t, "malý soubor přes Bluetooth", 20*time.Second, has(filepath.Join(bb, "malý.txt"), "malý"))
	os.WriteFile(filepath.Join(bb, "zpět.txt"), []byte("zpět"), 0o644)
	until(t, "opačný směr", 20*time.Second, has(filepath.Join(ba, "zpět.txt"), "zpět"))
	time.Sleep(2 * time.Second)
	for _, p := range []string{filepath.Join(bb, "velký.txt"), filepath.Join(lb, "1.txt")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s neměl přes Bluetooth projít", filepath.Base(p))
		}
	}
	set(true)
	until(t, "velký soubor po síti", 40*time.Second, has(filepath.Join(bb, "velký.txt"), big))
	until(t, "druhá složka po síti", 40*time.Second, has(filepath.Join(lb, "1.txt"), "1"))
	until(t, "konec Bluetooth", 30*time.Second, func() bool { return !slices.Contains(kinds(a), "Bluetooth") && !slices.Contains(kinds(b), "Bluetooth") })
}
