package folder

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// trio jsou tři zařízení s vlákny jako naostro, každé spojené s oběma ostatními.
type trio struct {
	*rig
	opt func(*Options)
}

var three = []string{"A", "B", "C"}

func newTrio(t *testing.T, opt func(*Options)) *trio {
	g := &trio{&rig{t: t, dir: t.TempDir(), f: map[string]*Folder{}, net: map[string]*direct{}}, opt}
	for _, n := range three {
		os.Mkdir(filepath.Join(g.dir, n), 0o755)
		g.net[n] = &direct{me: n, all: g.f, off: &g.off}
	}
	return g
}

func (g *trio) run() {
	for _, n := range three {
		o := Options{DB: filepath.Join(g.dir, n+".db"), Name: func() string { return n }, Net: g.net[n], Reset: true, racy: 50 * time.Millisecond,
			partAge: time.Millisecond, Log: func(format string, a ...any) { g.t.Logf(n+": "+format, a...) }}
		if g.opt != nil {
			g.opt(&o)
		}
		peers := slices.DeleteFunc(slices.Clone(three), func(p string) bool { return p == n })
		f, err := Open(Config{ID: "x", Name: "Zkouška", Path: filepath.Join(g.dir, n), Peers: peers}, o)
		if err != nil {
			g.t.Fatal(err)
		}
		g.f[n] = f
		g.t.Cleanup(f.Close)
	}
	for _, n := range three {
		g.f[n].Start()
	}
}

// parts vrátí rozdělaná stahování, která na disku zbyla.
func (g *trio) parts(dir string) (out []string) {
	l, _ := os.ReadDir(filepath.Join(g.dir, dir, ctlDir, "tmp"))
	for _, e := range l {
		out = append(out, e.Name())
	}
	return
}

func (g *trio) all(f func(n string) bool) func() bool {
	return func() bool { return !slices.ContainsFunc(three, func(n string) bool { return !f(n) }) }
}

func noise(seed uint64, n int) string {
	b, r := make([]byte, n), rand.New(rand.NewPCG(seed, 1))
	for i := range b {
		b[i] = byte(r.UintN(256))
	}
	return string(b)
}

// Všechna tři zařízení už soubory mají (dřív je srovnal jiný program): nic se nestahuje podruhé a nic po sobě nenechá místo.
func TestTriUzMaji(t *testing.T) {
	g := newTrio(t, nil)
	want := map[string]string{}
	for i := range 6 {
		want[fmt.Sprintf("filmy/%d.mp4", i)] = noise(uint64(i), 3<<20)
	}
	for i := range 300 {
		want[fmt.Sprintf("drobné/%d/%d.txt", i%7, i)] = noise(uint64(1000+i), 3000)
	}
	for _, n := range three {
		for p, c := range want {
			g.write(n+"/"+p, c)
		}
	}
	extra := map[string]string{"A": noise(5001, 1<<20), "B": noise(5002, 1<<20), "C": noise(5003, 1<<20)}
	for n, c := range extra { // a každé něco navíc
		want["navíc "+n] = c
		g.write(n+"/navíc "+n, c)
	}
	g.run()
	g.until("vše všude", g.all(func(n string) bool {
		return g.f[n].Status().State == Done && len(g.parts(n)) == 0 && g.has(n+"/navíc A", extra["A"]) && g.has(n+"/navíc B", extra["B"]) && g.has(n+"/navíc C", extra["C"])
	}))
	for _, n := range three {
		if m := g.net[n].moved.Load(); m > 5<<19 { // jen dva cizí soubory po 1 MB
			t.Errorf("%s stáhl %d B, chyběly mu 2 MB", n, m)
		}
		count := 0
		filepath.WalkDir(filepath.Join(g.dir, n), func(p string, e os.DirEntry, err error) error {
			if e.Name() == ctlDir {
				return filepath.SkipDir
			}
			if !e.IsDir() {
				q, _ := filepath.Rel(filepath.Join(g.dir, n), p)
				if !g.has(n+"/"+filepath.ToSlash(q), want[filepath.ToSlash(q)]) {
					t.Errorf("%s: %s nečekaný nebo jiný obsah", n, q)
				}
				count++
			}
			return nil
		})
		if count != len(want) {
			t.Errorf("%s má %d souborů místo %d", n, count, len(want))
		}
	}
}

// Velké soubory jdou jeden po druhém, malé kvůli nim nečekají.
func TestVelkePoJednom(t *testing.T) {
	var most atomic.Int64
	g := newTrio(t, func(o *Options) { o.big = 2 << 20 })
	for i := range 6 {
		g.write(fmt.Sprintf("A/velký %d", i), noise(uint64(i), 5<<20))
	}
	for i := range 40 {
		g.write(fmt.Sprintf("A/z malý %d", i), noise(uint64(100+i), 2000))
	}
	stop := make(chan struct{})
	seen := make(chan struct{})
	g.run()
	go func() {
		defer close(seen)
		for {
			for _, n := range []string{"B", "C"} {
				k := int64(0)
				for _, c := range g.f[n].Status().Current {
					if c.Size >= 2<<20 {
						k++
					}
				}
				most.Store(max(most.Load(), k))
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	g.until("vše všude", g.all(func(n string) bool {
		s := g.f[n].Status()
		return s.State == Done && s.Files == 46 && len(g.parts(n)) == 0
	}))
	close(stop)
	<-seen
	if most.Load() != 1 {
		t.Fatalf("naráz se stahovalo %d velkých souborů", most.Load())
	}
}

// Rozdělaný velký soubor má po restartu přednost.
func TestRozdelanyPrvni(t *testing.T) {
	g := newTrio(t, func(o *Options) { o.big, o.partAge = 1<<20, time.Hour }) // běžící úklid by podstrčené stahování občas stihl smazat
	os.MkdirAll(filepath.Join(g.dir, "A", tmpDir), 0o755)
	g.run()
	r, err := g.f["A"].open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	key := func(c string) string { return strings.Repeat(c, 32) }
	r.WriteFile(tmpDir+"/"+partName(key("c")), []byte("x"), 0o644)
	files := []task{{path: "a", size: 2 << 20, key: key("a")}, {path: "b", size: 10, key: key("b")}, {path: "c", size: 2 << 20, key: key("c")}}
	g.f["A"].resumeFirst(r, files)
	if files[0].path != "c" || files[1].path != "a" || files[2].path != "b" {
		t.Fatalf("pořadí %v", files)
	}
}

// Když se soubor nevejde, disk se nezaplní, složka to řekne a po uvolnění místa pokračuje.
func TestMaloMista(t *testing.T) {
	var avail atomic.Int64
	avail.Store(2<<30 + 1<<20)
	g := newTrio(t, func(o *Options) {
		if o.Name() == "B" {
			o.space = func(string) (int64, int64, error) { return avail.Load(), 60 << 30, nil }
		}
	})
	g.write("A/malý", "vejde se")
	g.write("A/velký", noise(1, 9<<20))
	avail.Store(2<<30 + 1<<20)
	g.run()
	g.until("B hlásí málo místa", func() bool { s := g.f["B"].Status(); return s.State == Full && s.Short > 0 })
	s := g.f["B"].Status()
	if s.Count != 0 || !g.none("B/velký") || len(g.parts("B")) != 0 {
		t.Fatalf("stav %+v, zbylo %v", s, g.parts("B"))
	}
	g.until("C se to netýká", func() bool { return g.f["C"].Status().State == Done && !g.none("C/velký") })
	avail.Store(20 << 30)
	g.f["B"].Rescan()
	g.until("B po uvolnění", func() bool { return g.f["B"].Status().State == Done && !g.none("B/velký") })
}

// Místo se uvolní a uživatel dá porovnat právě ve chvíli, kdy běžící pokus zjistil ještě starý stav disku:
// pokus nesmí odložit soubor o minutu.
func TestMaloMistaUvolnenoBehemPokusu(t *testing.T) {
	var avail atomic.Int64
	var arm atomic.Bool
	avail.Store(2<<30 + 1<<20)
	var g *trio
	g = newTrio(t, func(o *Options) {
		if o.Name() == "B" {
			o.space = func(string) (int64, int64, error) {
				old := avail.Load()
				if arm.CompareAndSwap(true, false) {
					avail.Store(20 << 30)
					g.f["B"].Rescan()
				}
				return old, 60 << 30, nil
			}
		}
	})
	g.write("A/velký", noise(1, 9<<20))
	g.run()
	g.until("B zná nabídku od C a hlásí málo místa", func() bool { // pozdější index by odložený soubor uvolnil sám
		var known bool
		g.f["B"].st.db.View(func(tx *bolt.Tx) error { known = tx.Bucket(bNeed).Get(needKey("velký", "C")) != nil; return nil })
		return known && g.f["B"].Status().State == Full
	})
	time.Sleep(300 * time.Millisecond)
	arm.Store(true)
	g.f["B"].Rescan()
	g.until("B po uvolnění", func() bool { return g.f["B"].Status().State == Done && !g.none("B/velký") })
	if arm.Load() {
		t.Fatal("souběh nenastal")
	}
}

// Zbytky po starší verzi a po složce, která se už nesynchronizuje, se uklidí. Cizí soubory a koš ne.
func TestUklidRozdelanych(t *testing.T) {
	g := newTrio(t, nil)
	part := strings.Repeat("ab", 16) + ".part"
	g.write("A/"+tmpDir+"/"+part, "zbytek")
	g.write("A/Quick Share/"+tmpDir+"/"+part, "zbytek")
	g.write("A/Quick Share/"+tmpDir+"/moje.part", "cizí")
	g.write("A/Quick Share/"+ctlDir+"/archiv/2026-12-25/f", "koš")
	g.run()
	g.until("úklid", func() bool { return g.none("A/"+tmpDir+"/"+part) && g.none("A/Quick Share/"+tmpDir+"/"+part) })
	if g.none("A/Quick Share/"+tmpDir+"/moje.part") || g.none("A/Quick Share/"+ctlDir+"/archiv/2026-12-25/f") {
		t.Fatal("smazalo se i něco cizího")
	}
	g.write("A/"+tmpDir+"/"+part, "zbytek")
	g.f["A"].Close()
	g.f["A"].Forget()
	if !g.none("A/" + tmpDir + "/" + part) {
		t.Fatal("po odebrání složky zbylo rozdělané stahování")
	}
}

// Odesílající zařízení uživatel uprostřed souboru pozastaví a pak pustí dál: příjemce pokračuje hned, a ne až po čekání jako na vypnuté zařízení.
func TestPokracovaniPoPozastaveni(t *testing.T) {
	var held atomic.Bool
	g := newTrio(t, func(o *Options) {
		switch o.Name() {
		case "A":
			o.Hold = func() string {
				if held.Load() {
					return "pauza"
				}
				return ""
			}
		case "B":
			o.Net = &before{direct: o.Net.(*direct), do: func() { held.Store(true) }}
		}
	})
	g.write("A/velký", noise(1, 30<<20))
	g.run()
	g.until("pozastavení", held.Load)
	time.Sleep(1500 * time.Millisecond)
	if !g.none("B/velký") {
		t.Fatal("soubor dorazil i z pozastaveného zařízení")
	}
	held.Store(false)
	start := time.Now()
	g.f["A"].Rescan()
	g.until("dokončení", func() bool { return !g.none("B/velký") })
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("po obnovení se čekalo %v", d)
	}
	b := g.f["B"]
	b.mu.Lock()
	b.back["jiný"] = &backoff{why: waitPeer, until: time.Now().Add(time.Hour)}
	b.mu.Unlock()
	waits := func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.back["jiný"] != nil }
	b.handle("A", Msg{T: "sub"})
	if !waits() {
		t.Error("běžná žádost o index zrušila čekání")
	}
	b.handle("A", Msg{T: "sub", Up: true})
	if waits() {
		t.Error("po obnovení se dál čeká")
	}
}
