package folder

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Během prvního porovnání se nic nestahuje, nabídky ostatních se proto nemají pořád dokola procházet.
func TestPorovnaniNabidky(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	n := 8 * commitN
	for i := range n {
		for _, d := range []string{"A", "B"} {
			g.write(fmt.Sprintf("%s/%d/%d.txt", d, i%40, i), fmt.Sprint("obsah ", i))
		}
	}
	var looks, writes atomic.Int64
	b := g.f["B"]
	b.o.fail = func(step string) bool {
		if b.whole.Load() {
			return false
		}
		switch step {
		case "nabídky":
			looks.Add(1)
		case "zápis změn":
			writes.Add(1)
			time.Sleep(700 * time.Millisecond)
		}
		return false
	}
	g.f["A"].Start()
	g.until("první zařízení", func() bool { return g.f["A"].Compared() })
	b.Start()
	g.until("srovnáno", func() bool {
		return b.Compared() && b.Status().Left == 0 && b.Status().State == Done && g.f["A"].Status().State == Done
	})
	t.Logf("zápisů %d, průchodů nabídkami %d", writes.Load(), looks.Load())
	if looks.Load() > 2 {
		t.Fatalf("během porovnávání se nabídky prošly %d×", looks.Load())
	}
	if n := g.net["A"].moved.Load() + g.net["B"].moved.Load(); n != 0 {
		t.Fatalf("stejný obsah se přenášel, %d B", n)
	}
}

// BenchmarkNabidky: složka jako Disk na serveru Data, 40 tisíc souborů a 56 GB.
func BenchmarkNabidky(b *testing.B) {
	dir := b.TempDir()
	f, err := Open(Config{ID: "x", Name: "Zkouška", Path: dir, Peers: []string{"B"}},
		Options{DB: filepath.Join(b.TempDir(), "x.db"), Name: func() string { return "A" }, Reset: true, Log: func(string, ...any) {}})
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	r := rand.New(rand.NewPCG(1, 2))
	for from := 0; from < 40_000; from += 2000 {
		m := Msg{Replica: "0123456789abcdef", Since: uint64(from), Upto: uint64(from + 2000), Max: 40_000}
		f.st.db.Update(func(tx *bolt.Tx) error {
			for i := from; i < from+2000; i++ {
				size := int64(r.ExpFloat64() * 1.4e6)
				e := Entry{Path: fmt.Sprintf("Složka %d/Podsložka/soubor číslo %d.jpg", i%300, i), Size: size, Mod: 1, By: "TK Tablet", V: Version{"0123456789abcdef": uint64(i + 1)}}
				for left := size; left > 0; left -= blockSize(size) {
					for range 4 {
						e.Blocks = be8(e.Blocks, r.Uint64())
					}
				}
				m.Entries = append(m.Entries, e)
				l := &record{Entry: e} // týž obsah, který tu nezávisle ležel už dřív
				l.V = nil
				if err := f.st.put(tx, l, true); err != nil {
					return err
				}
			}
			return nil
		})
		if _, err := f.gotIndex("B", m); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		if p, err := f.look(); err != nil || len(p.merge)+len(p.files) == 0 {
			b.Fatal(err, len(p.merge), len(p.files))
		}
	}
}

func be8(b []byte, n uint64) []byte { return append(b, be(n)...) }

// Na jednom disku čte při prvním porovnání jen jedna složka, běžné změny a zavření na ni nečekají.
func TestPorovnaniPoradi(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.write("A/a.txt", "a")
	g.write("B/b.txt", "b")
	all := &Locks{}
	for _, f := range g.f {
		f.o.Locks = all
	}
	line := all.disks.of(diskOf(g.f["A"].real))
	if line != all.disks.of(diskOf(g.f["B"].real)) {
		t.Fatal("složky na stejném disku mají různé pořadníky")
	}
	g.f["A"].Start()
	g.until("první složka", func() bool { return g.f["A"].Compared() })
	line <- struct{}{} // disk právě čte někdo jiný
	g.f["B"].Start()
	g.write("A/a2.txt", "a2")
	g.until("běžná změna", func() bool { return g.f["A"].Status().Files == 2 })
	time.Sleep(time.Second)
	if s := g.f["B"].Status(); s.Files != 0 || s.State != Comparing {
		t.Fatalf("druhá složka nečeká: %+v", s)
	}
	<-line
	g.until("obě srovnané", func() bool { return g.has("B/a2.txt", "a2") && g.has("A/b.txt", "b") })
	if len(line) != 0 {
		t.Fatal("po porovnání zůstal disk obsazený")
	}
}

func TestPorovnaniZavreni(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.write("A/a.txt", "a")
	g.f["A"].o.Locks.disks.of(diskOf(g.f["A"].real)) <- struct{}{}
	g.f["A"].Start()
	g.until("čekání", func() bool { return g.f["A"].Status().State == Comparing })
	time.Sleep(200 * time.Millisecond)
	done := make(chan struct{})
	go func() { g.f["A"].Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("složku nejde zavřít, dokud čeká na disk")
	}
	if n := g.f["A"].Status().Files; n != 0 {
		t.Fatalf("přečteno %d souborů mimo pořadí", n)
	}
}

// BenchmarkOtisk: čtení a otisk velkého souboru z paměti systému.
func BenchmarkOtisk(b *testing.B) {
	dir := b.TempDir()
	f, err := Open(Config{ID: "x", Name: "Zkouška", Path: dir}, Options{DB: filepath.Join(b.TempDir(), "x.db"), Name: func() string { return "A" }, Reset: true, Log: func(string, ...any) {}})
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	if err := os.WriteFile(filepath.Join(dir, "v"), make([]byte, 128<<20), 0o644); err != nil {
		b.Fatal(err)
	}
	r, err := f.open()
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()
	b.SetBytes(128 << 20)
	for b.Loop() {
		if h, _, err := f.hash(r, "v"); err != nil || len(h) != 128*32 {
			b.Fatal(err, len(h))
		}
	}
}

// Soubory se stejným obsahem, hlavně prázdné, nesmějí jít po jednom: kvůli každému by se znovu procházely všechny nabídky.
func TestStejnyObsah(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	for i := range 150 { // na pomalém disku trvá zápis každého i desetinu vteřiny
		g.write(fmt.Sprintf("A/prázdné/%d", i), "")
		g.write(fmt.Sprintf("A/stejné/%d", i), "pořád totéž")
	}
	var looks atomic.Int64
	g.f["B"].o.fail = func(step string) bool {
		if step == "nabídky" {
			looks.Add(1)
		}
		return false
	}
	g.start()
	g.until("přenos", func() bool { s := g.f["B"].Status(); return s.Files == 300 && s.State == Done })
	if !g.has("B/prázdné/149", "") || !g.has("B/stejné/149", "pořád totéž") {
		t.Fatal("soubory nedorazily")
	}
	t.Logf("průchodů nabídkami %d, přeneseno %d B", looks.Load(), g.net["B"].moved.Load())
	if looks.Load() > 40 {
		t.Fatalf("nabídky se prošly %d×", looks.Load())
	}
	if n := g.net["B"].moved.Load(); n > 20*int64(len("pořád totéž")) {
		t.Fatalf("stejný obsah se stahoval pořád znovu, %d B", n)
	}
}
