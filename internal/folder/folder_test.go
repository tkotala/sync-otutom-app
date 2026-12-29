package folder

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// direct spojuje složky přímo v paměti, s vlákny jako naostro.
type direct struct {
	me    string
	all   map[string]*Folder
	off   *atomic.Bool
	moved atomic.Int64 // přenesené bajty
}

func (d *direct) Up(string) bool          { return !d.off.Load() }
func (d *direct) Send(peer string, m Msg) { d.all[peer].Handle(d.me, m) }
func (d *direct) Block(_ context.Context, peer string, q BlockReq) ([]byte, error) {
	if d.off.Load() {
		return nil, fmt.Errorf("nejde to")
	}
	b, err := d.all[peer].Serve(d.me, q)
	d.moved.Add(int64(len(b)))
	return b, err
}

type rig struct {
	t    *testing.T
	dir  string
	f    map[string]*Folder
	net  map[string]*direct
	off  atomic.Bool
	mode map[string]string
}

func newRig(t *testing.T, mode map[string]string, ignore ...string) *rig {
	g := &rig{t: t, dir: t.TempDir(), f: map[string]*Folder{}, net: map[string]*direct{}, mode: mode}
	for _, n := range []string{"A", "B"} {
		os.Mkdir(filepath.Join(g.dir, n), 0o755)
		g.net[n] = &direct{me: n, all: g.f, off: &g.off}
	}
	g.f["A"], g.f["B"] = g.open("A", ignore), g.open("B", ignore)
	t.Cleanup(func() { g.f["A"].Close(); g.f["B"].Close() })
	return g
}

func (g *rig) open(n string, ignore []string) *Folder {
	peer := map[string]string{"A": "B", "B": "A"}[n]
	f, err := Open(Config{ID: "x", Name: "Zkouška", Path: filepath.Join(g.dir, n), Mode: g.mode[n], Peers: []string{peer}, Ignore: ignore},
		Options{DB: filepath.Join(g.dir, n+".db"), Name: func() string { return n }, Net: g.net[n], Reset: true, racy: 50 * time.Millisecond,
			Log: func(format string, a ...any) { g.t.Logf(n+": "+format, a...) }})
	if err != nil {
		g.t.Fatal(err)
	}
	return f
}

func (g *rig) start() { g.f["A"].Start(); g.f["B"].Start() }

func (g *rig) write(p, text string) {
	p = filepath.Join(g.dir, filepath.FromSlash(p))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) has(p, text string) bool {
	b, err := os.ReadFile(filepath.Join(g.dir, filepath.FromSlash(p)))
	return err == nil && string(b) == text
}

func (g *rig) none(p string) bool {
	_, err := os.Lstat(filepath.Join(g.dir, filepath.FromSlash(p)))
	return missing(err)
}

func (g *rig) until(what string, f func() bool) {
	g.t.Helper()
	for end := time.Now().Add(20 * time.Second); !f(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatalf("nedočkal jsem se: %s\nA %+v\nB %+v", what, g.f["A"].Status(), g.f["B"].Status())
		}
	}
}

func TestObojeSmery(t *testing.T) {
	g := newRig(t, nil)
	big := strings.Repeat("Příliš žluťoučký kůň ", 300_000) // víc bloků
	g.write("A/velký.txt", big)
	g.write("A/x/y/z.txt", "z")
	g.write("A/prázdný", "")
	g.write("B/od b.txt", "b")
	g.start()
	g.until("první srovnání", func() bool {
		return g.has("B/velký.txt", big) && g.has("B/x/y/z.txt", "z") && g.has("B/prázdný", "") && g.has("A/od b.txt", "b")
	})
	g.write("B/x/y/z.txt", "nové z") // změnu hlásí systém
	g.until("změna zpět", func() bool { return g.has("A/x/y/z.txt", "nové z") })
	os.Remove(filepath.Join(g.dir, "A", "od b.txt"))
	g.until("smazání", func() bool { return g.none("B/od b.txt") })
	if m, _ := filepath.Glob(filepath.Join(g.dir, "B", ctlDir, "archiv", "*", "od b.txt")); len(m) != 1 {
		t.Fatal("smazaný soubor není v archivu")
	}

	sent := g.net["B"].moved.Load()
	os.Rename(filepath.Join(g.dir, "A", "velký.txt"), filepath.Join(g.dir, "A", "x", "jinam.txt"))
	g.until("přejmenování", func() bool { return g.has("B/x/jinam.txt", big) && g.none("B/velký.txt") })
	if n := g.net["B"].moved.Load() - sent; n != 0 {
		t.Fatalf("přejmenování přeneslo %d B", n)
	}
	g.until("klid", func() bool { return g.f["A"].Status().State == Done && g.f["B"].Status().State == Done })
}

func TestPojistka(t *testing.T) {
	g := newRig(t, nil)
	for i := range 20 {
		g.write(fmt.Sprintf("A/s/%d.txt", i), fmt.Sprint("text ", i))
	}
	g.start()
	g.until("přenos", func() bool { return g.f["B"].Status().Files == 20 && g.f["B"].Status().Left == 0 })
	os.RemoveAll(filepath.Join(g.dir, "A", "s"))
	g.until("zastavení", func() bool { return g.f["A"].Status().Guard == 20 })
	if !g.has("B/s/3.txt", "text 3") {
		t.Fatal("smazalo se i na druhém zařízení")
	}
	if l, err := g.f["A"].Gone(); err != nil || l.Count != 20 || len(l.Files) != 20 || l.Files[0].Path != "s/0.txt" || l.Files[0].Size != 6 || l.Bytes != 130 || len(l.Top) != 1 || l.Top[0] != (GoneDir{"s", 20, 130}) || l.From == 0 || l.To < l.From || time.Since(time.UnixMilli(l.Files[0].Mod)) > time.Hour {
		t.Fatalf("seznam zmizelých: %v %+v", err, l)
	}
	if err := g.f["A"].Decide(false); err != nil {
		t.Fatal(err)
	}
	g.until("obnova", func() bool {
		return g.has("A/s/3.txt", "text 3") && g.f["A"].Status().Files == 20 && g.f["A"].Status().State == Done
	})

	os.RemoveAll(filepath.Join(g.dir, "A", "s"))
	g.until("druhé zastavení", func() bool { return g.f["A"].Status().Guard == 20 })
	g.f["A"].Decide(true)
	g.until("potvrzené smazání", func() bool { return g.none("B/s") })
	if l, err := g.f["A"].Gone(); err == nil {
		t.Fatalf("po rozhodnutí zůstal seznam: %+v", l)
	}
}

// Co mezitím smazalo jiné zařízení, na to se pojistka neptá; ptá se dál jen na zbytek.
func TestPojistkaRozhodnutoJinde(t *testing.T) {
	g := newRig(t, nil)
	for i := range 40 {
		g.write(fmt.Sprintf("A/%s/%d.txt", []string{"s", "t"}[i%2], i), fmt.Sprint("text ", i))
	}
	g.start()
	g.until("přenos", func() bool { return g.f["B"].Status().Files == 40 && g.f["B"].Status().Left == 0 })
	g.off.Store(true)
	os.RemoveAll(filepath.Join(g.dir, "A", "s"))
	os.RemoveAll(filepath.Join(g.dir, "A", "t"))
	g.until("A čeká na rozhodnutí", func() bool { return g.f["A"].Status().Guard == 40 })
	for i, d := range []string{"s", "t"} {
		os.RemoveAll(filepath.Join(g.dir, "B", d))
		g.until("B čeká na rozhodnutí", func() bool { return g.f["B"].Status().Guard == 20 })
		g.f["B"].Decide(true)
		g.until("B smazalo", func() bool { return g.f["B"].Status().Files == int64(20-20*i) })
		if i == 0 {
			g.off.Store(false)
			g.f["A"].PeerUp("B")
			g.f["B"].PeerUp("A")
		}
		g.until("A se ptá jen na zbytek", func() bool { s := g.f["A"].Status(); return s.Guard == 20-20*i && s.Files == int64(20-20*i) })
	}
	g.until("klid", func() bool { return g.f["A"].Status().State == Done && g.f["B"].Status().State == Done })
}

// Odpojená karta: prázdný bod připojení nesmí nic smazat.
func TestOdpojenaSlozka(t *testing.T) {
	g := newRig(t, nil)
	g.write("A/a.txt", "a")
	g.start()
	g.until("přenos", func() bool { return g.has("B/a.txt", "a") })
	a, away := filepath.Join(g.dir, "A"), filepath.Join(g.dir, "pryč")
	if err := os.Rename(a, away); err != nil {
		t.Skip("systém nedovolil složku odpojit:", err)
	}
	os.Mkdir(a, 0o755)
	g.f["A"].Rescan()
	g.until("chyba", func() bool { return g.f["A"].Status().State == Failed })
	g.write("B/b.txt", "b")
	g.f["B"].Rescan()
	time.Sleep(500 * time.Millisecond)
	if !g.has("B/a.txt", "a") || !g.none("A/b.txt") {
		t.Fatal("odpojená složka se dál synchronizuje")
	}
	os.Remove(a)
	os.Rename(away, a)
	g.f["A"].Rescan()
	g.until("návrat", func() bool { return g.has("A/b.txt", "b") && g.has("A/a.txt", "a") })
}

// Složku zároveň kopíruje jiný program (Resilio) i s naší skrytou složkou: značky si zařízení nesmí přepsat.
func TestJinaSynchronizace(t *testing.T) {
	g := newRig(t, nil)
	copyAll := func(from, to string) { // stejně jako Resilio přepíše, co je na druhé straně jiné
		m, _ := filepath.Glob(filepath.Join(g.dir, from, ctlDir, "*.json"))
		for _, p := range m {
			b, _ := os.ReadFile(p)
			if err := os.WriteFile(filepath.Join(g.dir, to, ctlDir, filepath.Base(p)), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	replica := func(n string) string { return g.f[n].st.meta.Replica }
	g.write("A/a.txt", "a")
	g.start()
	g.until("přenos", func() bool { return g.has("B/a.txt", "a") })
	copyAll("A", "B")
	copyAll("B", "A")
	g.write("B/b.txt", "b")
	g.f["A"].Rescan()
	g.f["B"].Rescan()
	g.until("přenos po cizím kopírování", func() bool { return g.has("A/b.txt", "b") })

	// Po novém spuštění zůstává stejný index, i když ve složce leží i značka druhého zařízení.
	reopen := func(n string) {
		g.f[n].Close()
		g.f[n] = g.open(n, nil)
		g.f[n].Start()
	}
	old := replica("B")
	reopen("B")
	if replica("B") != old {
		t.Fatal("index začal zbytečně znovu")
	}

	// Přechod ze starší verze: společná značka přepsaná značkou druhého zařízení.
	os.Remove(filepath.Join(g.dir, "B", filepath.FromSlash(ownMarker(old))))
	os.Remove(filepath.Join(g.dir, "B", filepath.FromSlash(ownMarker(replica("A")))))
	g.write("B/"+markerFile, `{"folder":"x","replica":"`+replica("A")+`"}`)
	reopen("B")
	g.write("B/c.txt", "c")
	g.f["B"].Rescan()
	g.until("přenos po přechodu", func() bool { return g.has("A/c.txt", "c") && g.f["B"].Status().State == Done })
	if !g.has("B/a.txt", "a") || !g.has("B/b.txt", "b") {
		t.Fatal("při přechodu zmizely soubory")
	}
}

func TestRezimy(t *testing.T) {
	g := newRig(t, map[string]string{"A": Send, "B": Recv}, "*.log")
	g.write("A/a.txt", "a")
	g.write("A/x.log", "log")
	g.write("B/jen b.txt", "b")
	g.start()
	g.until("přenos", func() bool { return g.has("B/a.txt", "a") })
	g.write("B/a.txt", "pokus")
	g.f["B"].Rescan()
	time.Sleep(700 * time.Millisecond)
	if !g.has("A/a.txt", "a") || !g.none("A/jen b.txt") || !g.none("B/x.log") {
		t.Fatal("režim nebo výjimka neplatí")
	}
	g.write("A/a.txt", "nové a")
	g.f["A"].Rescan()
	g.until("nová verze přepíše místní pokus", func() bool { return g.has("B/a.txt", "nové a") })
	if m, _ := filepath.Glob(filepath.Join(g.dir, "B", "a (konflikt *")); len(m) != 1 {
		t.Fatal("místní pokus nezůstal jako kopie")
	}
}

// Výpadek uprostřed velkého souboru: pokračuje se, nezačíná znovu.
func TestNavazani(t *testing.T) {
	g := newRig(t, nil)
	big := make([]byte, 60<<20)
	for i := range big {
		big[i] = byte(i * i >> 7)
	}
	for i := range 60 { // každý blok jiný
		copy(big[i<<20:], fmt.Sprint("blok ", i))
	}
	g.write("A/velký", string(big))
	g.start()
	g.until("polovina", func() bool { return g.net["B"].moved.Load() > 20<<20 })
	g.off.Store(true)
	time.Sleep(300 * time.Millisecond)
	g.f["B"].Close()
	g.f["B"] = g.open("B", nil)
	g.f["B"].Start()
	g.off.Store(false)
	g.f["B"].PeerUp("A")
	g.until("dokončení", func() bool { return g.has("B/velký", string(big)) })
	if n := g.net["B"].moved.Load(); n > 60<<20+20<<20 {
		t.Fatalf("přeneslo se %d MB z 60", n>>20)
	}
}

// Přejmenovaná velká složka není mazání, pojistka se ozvat nesmí.
func TestPresunNeniMazani(t *testing.T) {
	s := &sim{t: t, r: rand.New(rand.NewPCG(1, 1)), alive: map[string]string{}, calm: true}
	d := &simDev{s: s, name: "P", root: filepath.Join(t.TempDir(), "P")}
	s.devs = []*simDev{d}
	os.MkdirAll(filepath.Join(d.root, "stará"), 0o755)
	for i := range 40 {
		os.WriteFile(filepath.Join(d.root, "stará", fmt.Sprint(i)), fmt.Appendf(nil, "obsah %d", i), 0o644)
	}
	d.open(true)
	defer func() { d.f.Close() }()
	scan := func() {
		if err := d.f.scan([]string{""}); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	if err := os.Rename(filepath.Join(d.root, "stará"), filepath.Join(d.root, "nová")); err != nil {
		t.Fatal(err)
	}
	if scan(); d.f.guard != 0 {
		t.Fatalf("pojistka hlásí %d souborů", d.f.guard)
	}
	os.RemoveAll(filepath.Join(d.root, "nová"))
	if scan(); d.f.guard != 40 {
		t.Fatalf("pojistka hlásí %d souborů místo 40", d.f.guard)
	}
}

// Dva soubory stejné velikosti a stáří si vymění jména: čas ani velikost se nezmění, obsah ano.
func TestVymenaJmen(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systémový čas změny se čte jen na Linuxu a Androidu")
	}
	s := &sim{t: t, r: rand.New(rand.NewPCG(1, 1)), alive: map[string]string{}, calm: true}
	d := &simDev{s: s, name: "P", root: filepath.Join(t.TempDir(), "P")}
	s.devs = []*simDev{d}
	os.MkdirAll(d.root, 0o755)
	old := time.Now().Add(-time.Hour)
	for _, n := range []string{"a", "b"} {
		os.WriteFile(d.path(n), []byte("obsah "+n), 0o644)
		os.Chtimes(d.path(n), old, old)
	}
	time.Sleep(50 * time.Millisecond)
	d.open(true)
	defer func() { d.f.Close() }()
	key := func(p string) (k string) {
		d.f.st.db.View(func(tx *bolt.Tx) error { k = get(tx, p).key(); return nil })
		return
	}
	d.scan()
	a, b := key("a"), key("b")
	os.Rename(d.path("a"), d.path("c"))
	os.Rename(d.path("b"), d.path("a"))
	os.Rename(d.path("c"), d.path("b"))
	d.scan()
	if key("a") != b || key("b") != a {
		t.Fatal("výměna se nepoznala")
	}
	time.Sleep(50 * time.Millisecond)
	d.scan() // jména se měnila těsně před porovnáním, jednou se smí přečíst znovu
	if d.scan(); d.f.hashed != 0 {
		t.Fatal("nezměněné soubory se čtou znovu")
	}
}

func TestSkryteSoubory(t *testing.T) {
	g := newRig(t, nil)
	all := []string{".skrytý", ".nomedia", ".složka/.uvnitř/.x", "a/.b/c.txt", "desktop.ini", "Thumbs.db", ".DS_Store", ".thumbnails/1.jpg",
		".trashed-1700000000-f.jpg", ".pending-1700000000-g.jpg", "~$sešit.xlsx", "film.part", "x.crdownload", ".git/config"}
	for _, p := range all {
		g.write("A/"+p, p)
	}
	os.MkdirAll(filepath.Join(g.dir, "A", ".prázdná", ".i vnořená"), 0o755)
	g.write("A/.sync/ID", "resilio")
	g.write("A/.stfolder/x", "syncthing")
	g.start()
	g.until("skryté soubory", func() bool {
		return !slices.ContainsFunc(all, func(p string) bool { return !g.has("B/"+p, p) }) && !g.none("B/.prázdná/.i vnořená")
	})
	if !g.none("B/.sync") || !g.none("B/.stfolder") {
		t.Fatal("přenesly se provozní soubory jiné synchronizace")
	}
	g.write("B/.skrytý", "změna")
	g.until("změna zpět", func() bool { return g.has("A/.skrytý", "změna") })
	os.RemoveAll(filepath.Join(g.dir, "A", ".složka"))
	g.until("smazání", func() bool { return g.none("B/.složka") })
}

func TestNepristupnaPodslozka(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("práva tu nic neomezí")
	}
	g := newRig(t, nil)
	g.write("A/zamčená/x.txt", "x")
	g.write("A/y.txt", "y")
	g.start()
	g.until("první srovnání", func() bool { return g.has("B/zamčená/x.txt", "x") && g.has("B/y.txt", "y") })
	d := filepath.Join(g.dir, "A", "zamčená")
	os.Chmod(d, 0)
	defer os.Chmod(d, 0o755)
	told := func() bool {
		return slices.ContainsFunc(g.f["A"].Status().Problems, func(p Problem) bool { return p.Path == "zamčená" })
	}
	g.f["A"].queueScan("")
	g.until("hlášení", told)
	if !g.has("B/zamčená/x.txt", "x") {
		t.Fatal("nepřístupná podsložka se vzala jako smazaná")
	}
	os.Chmod(d, 0o755)
	g.f["A"].queueScan("")
	g.until("hlášení zmizí", func() bool { return !told() })
}

// Soubor se změní přesně mezi kontrolou a odložením do archivu a program hned nato spadne.
func TestPadPriOdkladani(t *testing.T) {
	g := newRig(t, nil)
	var armed, crash atomic.Bool
	g.f["A"].o.fail = func(step string) bool {
		if step == "přesun" && armed.CompareAndSwap(true, false) {
			g.write("A/x/a.txt", "právě zapsáno")
			crash.Store(true)
		}
		return step == "v archivu" && crash.Load()
	}
	g.write("A/x/a.txt", "první")
	g.start()
	g.until("první srovnání", func() bool { return g.has("B/x/a.txt", "první") })
	armed.Store(true)
	g.write("B/x/a.txt", "z druhého zařízení")
	g.until("pád", crash.Load)
	g.until("soubor v archivu", func() bool { return g.none("A/x/a.txt") })
	g.f["A"].Close()
	g.f["A"] = g.open("A", nil)
	g.f["A"].Start()
	for _, n := range []string{"A", "B"} {
		g.until("obě verze v "+n, func() bool {
			m, _ := filepath.Glob(filepath.Join(g.dir, n, "x", "a (konflikt*.txt"))
			return g.has(n+"/x/a.txt", "z druhého zařízení") && len(m) == 1 && g.has(n+"/x/"+filepath.Base(m[0]), "právě zapsáno")
		})
	}
}

// Program spadne, když je stará verze už v koši a nová ještě není na místě. Po startu se to nesmí tvářit jako smazání.
func TestPadPriVymene(t *testing.T) {
	g := newRig(t, nil)
	var armed, crash atomic.Bool
	g.f["A"].o.fail = func(step string) bool {
		if step == "starý pryč" && armed.Load() {
			crash.Store(true)
		}
		return crash.Load()
	}
	g.write("A/x/a.txt", "první")
	g.start()
	g.until("první srovnání", func() bool { return g.has("B/x/a.txt", "první") })
	armed.Store(true)
	g.write("B/x/a.txt", "druhá")
	g.until("pád", crash.Load)
	g.until("nic na místě", func() bool { return g.none("A/x/a.txt") })
	g.f["A"].Close()
	g.off.Store(true)
	g.f["A"] = g.open("A", nil)
	if !g.has("A/x/a.txt", "první") {
		t.Fatal("po pádu se stará verze nevrátila na místo")
	}
	g.f["A"].Start()
	time.Sleep(300 * time.Millisecond)
	g.off.Store(false)
	g.f["A"].Close()
	g.f["A"] = g.open("A", nil)
	g.f["A"].Start()
	g.until("nová verze", func() bool { return g.has("A/x/a.txt", "druhá") })
	if m, _ := filepath.Glob(filepath.Join(g.dir, "*", "x", "*konflikt*")); len(m) > 0 || !g.has("B/x/a.txt", "druhá") {
		t.Fatal("po pádu zbyla kopie nebo chybí soubor", m)
	}
}

// Doba v koši: vlastní počet dní složky má přednost, jinak platí výchozí z nastavení aplikace.
func TestKeep(t *testing.T) {
	g := newRig(t, nil)
	f, def := g.f["A"], 10
	f.o.Keep = func() int { return def }
	day := func(n int) string {
		d := filepath.Join(g.dir, "A", ctlDir, "archiv", time.Now().AddDate(0, 0, -n).Format("2006-01-02"))
		os.MkdirAll(d, 0o755)
		return d
	}
	clean := func() {
		r, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		f.cleanup(r)
	}
	there := func(d string) bool { _, err := os.Stat(d); return err == nil }
	d5, d20 := day(5), day(20)
	if clean(); !there(d5) || there(d20) {
		t.Fatal("výchozí doba neplatí")
	}
	c := *f.cfg()
	c.Keep = 3
	f.SetConfig(c)
	if clean(); there(d5) {
		t.Fatal("vlastní doba neplatí")
	}
}
