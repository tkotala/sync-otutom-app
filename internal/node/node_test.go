package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	mrand "math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

type fakePlatform struct{}

// Ve zkouškách hraje roli místní sítě loopback.
func (fakePlatform) Interfaces() ([]netpath.Iface, error) {
	return []netpath.Iface{{Name: "lo", Virtual: true, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}}}, nil
}
func (fakePlatform) Bind(uintptr, netpath.Iface) error { return nil }

func start(t *testing.T, dir, name string) *Node {
	t.Helper()
	return startOn(t, dir, name, fakePlatform{})
}

func startOn(t *testing.T, dir, name string, plat netpath.Platform) *Node {
	t.Helper()
	n, err := Start(Options{Dir: filepath.Join(dir, "cfg"), Name: name, Received: filepath.Join(dir, "in"),
		LogDir: filepath.Join(dir, "log"), Port: -1, Platform: plat, NoMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(name + ":\n" + strings.Join(n.log.lines(), "\n"))
		}
		n.Close()
	})
	return n
}

func until(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatal("nestalo se včas: " + what)
}

func pair(t *testing.T, a, b *Node) {
	t.Helper()
	code, _, _, err := a.ShowCode()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PairAddr(fmt.Sprintf("127.0.0.1:%d", a.port), code); err != nil {
		t.Fatal(err)
	}
	connected(t, a, b)
}

// Bez rozhraní platí loopback za Tailscale, jako když zařízení není ve společné síti.
type noIfaces struct{ fakePlatform }

func (noIfaces) Interfaces() ([]netpath.Iface, error) { return nil, nil }

// Těsně po startu se zjišťuje, zda hotspot dovoluje internet; párování na výsledek počká na obou stranách.
func TestParovaniPoStartu(t *testing.T) {
	for _, kdo := range []string{"zobrazuje", "zadává"} {
		t.Run(kdo, func(t *testing.T) {
			a, b := startOn(t, t.TempDir(), "A", noIfaces{}), startOn(t, t.TempDir(), "B", noIfaces{})
			n := a
			if kdo == "zadává" {
				n = b
			}
			time.Sleep(300 * time.Millisecond) // první zjištění sítě po startu by stav přepsalo
			n.net.Store(&inetState{checking: true})
			from := time.Now()
			time.AfterFunc(700*time.Millisecond, func() { n.net.Store(&inetState{}) })
			pair(t, a, b)
			if d := time.Since(from); d < 700*time.Millisecond {
				t.Fatalf("na zjištění se nečekalo, hotovo za %v", d)
			}
		})
	}
	t.Run("zákaz", func(t *testing.T) { // zákaz hotspotu platí hned, na nic se nečeká
		a, b := startOn(t, t.TempDir(), "A", noIfaces{}), startOn(t, t.TempDir(), "B", noIfaces{})
		time.Sleep(300 * time.Millisecond)
		a.net.Store(&inetState{checking: true, by: "Mobil"})
		code, _, _, err := a.ShowCode()
		if err != nil {
			t.Fatal(err)
		}
		if err := b.PairAddr(fmt.Sprintf("127.0.0.1:%d", a.port), code); err == nil || err.Error() != "druhá strana spojení ukončila" {
			t.Fatal(err)
		}
	})
}

func connected(t *testing.T, a, b *Node) {
	t.Helper()
	until(t, "spojení", 10*time.Second, func() bool { return isUp(a) && isUp(b) })
}

func isUp(n *Node) bool { s := n.State(); return len(s.Peers) > 0 && s.Peers[0].State == "spojeno" }

func file(t *testing.T, size int) (string, []byte) {
	t.Helper()
	b := make([]byte, size)
	rand.Read(b)
	p := filepath.Join(t.TempDir(), "foto č. 1.bin")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func received(t *testing.T, dir, name string, want []byte) {
	t.Helper()
	p := filepath.Join(dir, "in", name)
	until(t, "soubor "+name, 60*time.Second, func() bool { s, err := os.Stat(p); return err == nil && s.Size() == int64(len(want)) })
	var got []byte
	until(t, "přečtení souboru "+name, 10*time.Second, func() bool { // ve Windows ho může hned po uložení držet antivir
		var err error
		if got, err = os.ReadFile(p); err != nil {
			t.Log(err)
		}
		return err == nil
	})
	if !bytes.Equal(got, want) {
		t.Fatalf("obsah nesouhlasí, přečteno %d B z %d", len(got), len(want))
	}
}

func TestPairAndSendBothWays(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	a, b := start(t, d1, "A"), start(t, d2, "B")
	pair(t, a, b)
	p1, w1 := file(t, 40<<20+123)
	p2, w2 := file(t, 40<<20+7)
	if err := a.SendFile(b.ID(), p1, ""); err != nil {
		t.Fatal(err)
	}
	if err := b.SendFile(a.ID(), p2, ""); err != nil {
		t.Fatal(err)
	}
	received(t, d2, "foto č. 1.bin", w1)
	received(t, d1, "foto č. 1.bin", w2)
	// Jiný soubor stejného názvu nic nepřepíše, prázdný projde.
	p3, w3 := file(t, 0)
	a.SendFile(b.ID(), p3, "foto č. 1.bin")
	received(t, d2, "foto č. 1 (2).bin", w3)
	received(t, d2, "foto č. 1.bin", w1)
	until(t, "potvrzení", 5*time.Second, func() bool {
		for _, x := range a.State().Transfers {
			if x.State != StDone {
				return false
			}
		}
		return true
	})
	left, _ := filepath.Glob(filepath.Join(d2, "in", ".sync-otutom-*"))
	if len(left) != 0 {
		t.Error("zůstaly dočasné soubory", left)
	}
	a.SaveLog()
	until(t, "log na disku", 3*time.Second, func() bool {
		m, _ := filepath.Glob(filepath.Join(d1, "log", appName, "A *"+logExt))
		return len(m) == 1
	})
}

func TestWrongCodeAndUnknown(t *testing.T) {
	a, b := start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	addr := fmt.Sprintf("127.0.0.1:%d", a.port)
	if err := b.PairAddr(addr, "ABCDEF"); err == nil {
		t.Fatal("párování bez zobrazeného kódu")
	}
	code, _, _, _ := a.ShowCode()
	bad := "222222"
	if code == bad {
		bad = "333333"
	}
	if err := b.PairAddr(addr, bad); err == nil || err.Error() != "kód nesouhlasí" {
		t.Fatal(err)
	}
	if len(a.State().Peers)+len(b.State().Peers) != 0 {
		t.Fatal("neúspěšné párování něco uložilo")
	}
	// B si myslí, že A zná; A ho musí odmítnout.
	b.trust(a.ID(), a.hello(false), netip.MustParseAddrPort(addr), false)
	until(t, "odmítnutí", 5*time.Second, func() bool { return strings.Contains(b.State().Peers[0].Why, "nejsou spárovaná") })
}

func TestResumeAfterDropsAndRestart(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	a, b := start(t, d1, "A"), start(t, d2, "B")
	pair(t, a, b)
	p, w := file(t, 200<<20)
	if err := a.SendFile(b.ID(), p, ""); err != nil {
		t.Fatal(err)
	}
	progress := func(n *Node, min int64) func() bool {
		return func() bool {
			for _, x := range n.State().Transfers {
				if x.In && x.Done >= min {
					return true
				}
			}
			return false
		}
	}
	for i := int64(1); i <= 3; i++ { // výpadky během přenosu
		until(t, "postup", 20*time.Second, progress(b, i*20<<20))
		for _, c := range a.allConns() {
			c.tls.NetConn().Close()
		}
	}
	until(t, "postup", 20*time.Second, progress(b, 90<<20))
	b.Close() // pád příjemce uprostřed
	port := b.port
	b2, err := Start(Options{Dir: filepath.Join(d2, "cfg"), Received: filepath.Join(d2, "in"), Port: port, Platform: fakePlatform{}, NoMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close()
	b2.kickAll()
	received(t, d2, "foto č. 1.bin", w)
	if l := strings.Join(b2.log.lines(), "\n"); !strings.Contains(l, "už mám") || strings.Contains(l, "už mám 0 B") {
		t.Error("po restartu se nemělo začínat od nuly:\n" + l)
	}
}

// Desítky náhodných výpadků na obou stranách, i těsně po sobě.
func TestManyDrops(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	a, b := start(t, d1, "A"), start(t, d2, "B")
	pair(t, a, b)
	p1, w1 := file(t, 150<<20)
	p2, w2 := file(t, 150<<20+5)
	a.SendFile(b.ID(), p1, "tam.bin")
	b.SendFile(a.ID(), p2, "zpět.bin")
	in := func(n *Node) (sum int64) {
		for _, x := range n.State().Transfers {
			if x.In {
				sum += x.Done
			}
		}
		return sum
	}
	// Výpadky mají smysl až za běhu přenosu; součty velkých souborů se s hlídačem souběhu počítají dlouho.
	until(t, "začátek přenosu", 90*time.Second, func() bool { return in(a) > 0 || in(b) > 0 })
	hit := 0
	for i := range 60 {
		n := a
		if mrand.IntN(2) == 0 {
			n = b
		}
		for _, c := range n.allConns() {
			if mrand.IntN(3) > 0 {
				c.tls.NetConn().Close()
				if in(a) < int64(len(w2)) || in(b) < int64(len(w1)) {
					hit++
				}
			}
		}
		time.Sleep(time.Duration(mrand.IntN(5+i)) * time.Millisecond)
	}
	if hit == 0 {
		t.Fatal("žádný výpadek nepřišel za běhu přenosu")
	}
	// Pomalost není chyba, zastavení ano.
	last, moved := int64(-1), time.Now()
	for !there(d2, "tam.bin") || !there(d1, "zpět.bin") {
		if now := in(a) + in(b); now != last {
			last, moved = now, time.Now()
		} else if time.Since(moved) > 40*time.Second {
			t.Fatalf("přenos stojí na %d z %d B, výpadků za běhu %d", now, len(w1)+len(w2), hit)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("výpadků za běhu přenosu: %d", hit)
	received(t, d2, "tam.bin", w1)
	received(t, d1, "zpět.bin", w2)
}

func there(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, "in", name))
	return err == nil
}

func TestSwitchesAndSecondAddress(t *testing.T) {
	a, b := start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	pair(t, a, b)
	// Druhá adresa téhož klíče nesmí vytvořit druhé zařízení.
	if err := b.AddAddr(a.ID(), fmt.Sprintf("127.0.0.2:%d", a.port), true); err != nil {
		t.Fatal(err)
	}
	a.SetSwitches(netpath.Switches{Tailscale: true})
	until(t, "odpojení po vypnutí LAN", 2*time.Second, func() bool { return !isUp(a) && !isUp(b) })
	time.Sleep(300 * time.Millisecond)
	if isUp(a) || isUp(b) {
		t.Fatal("spojení se vrátilo i s vypnutou LAN")
	}
	a.SetSwitches(netpath.Doma)
	connected(t, a, b)
	if len(a.State().Peers) != 1 || len(b.State().Peers) != 1 {
		t.Fatal("zdvojené zařízení")
	}
	if _, err := b.connect(context.Background(), b.peer(a.ID()), netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(b.port))); err == nil {
		t.Fatal("cizí klíč na adrese prošel")
	}
}

func TestInternetOffNeedsProof(t *testing.T) {
	n := start(t, t.TempDir(), "A")
	ifs := []netpath.Iface{{Name: "wlan0", Addrs: []netip.Prefix{netip.MustParsePrefix("192.168.43.5/24")}}}
	n.ifs.Store(&ifs)
	n.sw.Store(&netpath.Switches{Tailscale: true})
	ts := netip.MustParseAddr("100.70.0.9")
	set := func(cur string) {
		n.ts.Store(parseTailscale([]byte(`{"Peer":{"x":{"TailscaleIPs":["100.70.0.9"],"CurAddr":"` + cur + `","Online":true}}}`)))
	}
	for cur, ok := range map[string]bool{"": false, "85.1.2.3:41641": false, "192.168.43.7:41641": true} {
		if set(cur); (n.allowed(netpath.Tailscale, ts) == "") != ok {
			t.Errorf("CurAddr %q: čekám povoleno=%v", cur, ok)
		}
	}
	// Spojení předané místním prostředníkem se nesmí vydávat za LAN.
	if k, _ := netpath.Classify(netip.MustParseAddr("127.0.0.1"), ifs); k != netpath.Tailscale || n.allowed(k, netip.MustParseAddr("127.0.0.1")) == "" {
		t.Error("loopback musí s vypnutým internetem neprojít")
	}
	n.ts.Load().at = time.Now().Add(-time.Minute)
	if n.allowed(netpath.Tailscale, ts) == "" {
		t.Error("zastaralý důkaz nemá platit")
	}
	n.sw.Store(&netpath.Doma)
	if n.allowed(netpath.Tailscale, ts) != "" {
		t.Error("s povoleným internetem má Tailscale projít, i přes mobilní data")
	}
	n.net.Store(&inetState{by: "Mobil"})
	if n.allowed(netpath.Tailscale, ts) == "" || n.allowed(netpath.LAN, ts) != "" {
		t.Error("zákaz hotspotu má zastavit Tailscale a nechat LAN")
	}
	n.net.Store(&inetState{checking: true})
	if n.allowed(netpath.Tailscale, ts) == "" || n.forbidden(netpath.Tailscale, ts) != "" {
		t.Error("během zjišťování se nic nového nenavazuje, ale nic se neruší")
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"../../etc/passwd": "passwd", `C:\x\a?.txt`: "a_.txt", "con.txt": "_con.txt", "..": "_", "": "_", "žluť. ": "žluť"} {
		if got := SafeName(in); got != want {
			t.Errorf("%q -> %q, čekám %q", in, got, want)
		}
	}
}
