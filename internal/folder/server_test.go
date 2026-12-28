package folder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	srv "github.com/tkotala/sync-otutom-app/internal/remote"
	bolt "go.etcd.io/bbolt"
)

// diskFS je server nad místním adresářem; fail se ptá před každou operací i po ní.
type diskFS struct {
	root string
	fail func(op string) error
	fold bool // velikost písmen nerozlišuje, i když disk pod ním ano
}

func (d *diskFS) at(p string) string {
	if !d.fold {
		return filepath.Join(d.root, filepath.FromSlash(p))
	}
	at := d.root
	for _, name := range strings.Split(p, "/") {
		if list, err := os.ReadDir(at); err == nil {
			for _, e := range list {
				if strings.EqualFold(e.Name(), name) {
					name = e.Name()
				}
			}
		}
		at = filepath.Join(at, name)
	}
	return at
}

func (d *diskFS) do(op string, run func() error) error {
	if err := d.fail(op); err != nil {
		return err
	}
	if err := run(); err != nil {
		return err
	}
	return d.fail(op + " hotovo")
}

func diskInfo(st fs.FileInfo) srv.Info {
	return srv.Info{Name: st.Name(), Dir: st.IsDir(), Odd: !st.IsDir() && !st.Mode().IsRegular(), Size: st.Size(), Mod: st.ModTime()}
}

func (d *diskFS) List(_ context.Context, dir string) (out []srv.Info, err error) {
	err = d.do("výpis", func() error {
		list, err := os.ReadDir(d.at(dir))
		for _, e := range list {
			if st, err := e.Info(); err == nil {
				out = append(out, diskInfo(st))
			}
		}
		return err
	})
	return
}

func (d *diskFS) Stat(_ context.Context, p string) (out srv.Info, err error) {
	err = d.do("dotaz", func() error {
		st, err := os.Lstat(d.at(p))
		if missing(err) {
			return fs.ErrNotExist
		}
		if err == nil {
			out = diskInfo(st)
		}
		return err
	})
	return
}

func (d *diskFS) Open(_ context.Context, p string) (io.ReadCloser, error) {
	if err := d.fail("čtení"); err != nil {
		return nil, err
	}
	f, err := os.Open(d.at(p))
	if missing(err) {
		return nil, fs.ErrNotExist
	}
	return f, err
}

func (d *diskFS) Put(_ context.Context, p string, r io.Reader, size int64, mod time.Time) error {
	f, err := os.Create(d.at(p))
	if err != nil {
		return err
	}
	if err := d.fail("zápis"); err != nil { // rozdělaný soubor zůstane ležet
		f.Close()
		return err
	}
	n, err := io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	os.Chtimes(d.at(p), mod, mod)
	return d.fail("zápis hotovo")
}

func (d *diskFS) Rename(_ context.Context, a, b string) error {
	return d.do("přejmenování", func() error {
		if _, err := os.Lstat(d.at(b)); err == nil {
			return fs.ErrExist
		}
		return os.Rename(d.at(a), d.at(b))
	})
}

func (d *diskFS) Remove(_ context.Context, p string) error {
	return d.do("smazání", func() error { return os.Remove(d.at(p)) })
}

func (d *diskFS) Mkdir(_ context.Context, p string) error {
	return d.do("složka", func() error {
		if err := os.Mkdir(d.at(p), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return nil
	})
}

func (d *diskFS) Close() error { return nil }

// ---- náhodná zkouška: zařízení, server bez aplikace, výpadky, pády a změny na všech stranách ----

type simServer struct {
	d    *simDev // jen kořen a uživatel, složka v něm neběží
	host *simDev
	s    *Server
	fs   *diskFS
	db   string
}

var errNet = errors.New("spojení se serverem spadlo")

func (x *simServer) hook(op string) error {
	s := x.d.s
	if s.calm {
		return nil
	}
	switch s.r.IntN(80) {
	case 0:
		s.say("server   VÝPADEK: %s", op)
		return errNet
	case 1, 2:
		s.say("server   během kroku „%s“:", op)
		x.d.user()
	}
	return nil
}

func (x *simServer) round() (more bool) {
	s := x.d.s
	if x.s != nil && x.s.f != x.host.f {
		x.s.Close()
		x.s = nil
	}
	if x.s == nil {
		var err error
		if x.s, err = OpenServer(x.host.f, ServerOptions{DB: x.db, Name: "server", Workers: 1,
			Log: func(format string, a ...any) { s.say("server   "+format, a...) }}); err != nil {
			s.fatal("%v", err)
		}
		x.s.exact, x.s.racy, x.s.db.NoSync = true, 8*time.Millisecond, true
	}
	before, n := x.d.contents(false), len(s.log)
	var err error
	x.host.engine("srovnání se serverem", func() { more, err = x.s.Round(context.Background(), x.fs) })
	after := x.d.contents(true)
	touched := slices.ContainsFunc(s.log[n:], func(l string) bool { return strings.Contains(l, "během kroku") })
	for c := range before {
		if _, still := s.alive[c]; !after[c] && (still || !touched) {
			s.fatal("srovnání zničilo na serveru obsah „%s“", short(c))
		}
	}
	switch {
	case errors.Is(err, ErrMany):
		x.s.Decide(true)
		return true
	case s.calm && err != nil:
		s.fatal("srovnání se serverem: %v", err)
	case errors.Is(err, ErrNoMarker), errors.Is(err, ErrOther):
		s.fatal("značka: %v", err)
	}
	return more
}

func (x *simServer) settle() {
	s := x.d.s
	for range 25 {
		s.settle()
		time.Sleep(10 * time.Millisecond)
		more := x.round()
		x.host.engine("porovnání", x.host.scan)
		if !more && x.d.tree() == x.host.tree() {
			return
		}
	}
	s.fatal("server se nesrovnal:\n== zařízení\n%s\n== server\n%s\npotíže %v", x.host.tree(), x.d.tree(), x.s.probs)
}

func runServerSim(t *testing.T, seed uint64) {
	s := &sim{t: t, r: rand.New(rand.NewPCG(seed, 2)), alive: map[string]string{}}
	top := t.TempDir()
	for i := range 1 + s.r.IntN(2) {
		d := &simDev{s: s, name: string(rune('P' + i)), root: filepath.Join(top, string(rune('P'+i)))}
		os.Mkdir(d.root, 0o755)
		s.devs = append(s.devs, d)
	}
	x := &simServer{d: &simDev{s: s, name: "S", root: filepath.Join(top, "S")}, host: s.devs[0], db: filepath.Join(top, "server.db")}
	os.Mkdir(x.d.root, 0o755)
	x.fs = &diskFS{root: x.d.root, fail: x.hook}
	for _, d := range append(slices.Clone(s.devs), x.d) {
		for range s.r.IntN(4) {
			d.user()
		}
	}
	for _, d := range s.devs {
		d.open(true)
	}
	defer func() {
		if x.s != nil {
			x.s.Close()
		}
		for _, d := range s.devs {
			d.f.Close()
		}
	}()
	for range 2 {
		s.calm = false
		for range 60 + s.r.IntN(200) {
			switch k := s.r.IntN(100); {
			case k < 15:
				x.d.user()
			case k < 35:
				x.round()
			case k == 35 && x.s != nil:
				s.say("server ztracené srovnání")
				x.s.Forget()
			default:
				s.step()
			}
		}
		x.settle()
		for _, side := range []*simDev{x.host, x.d} {
			have := side.contents(false)
			for c, where := range s.alive {
				if !have[c] {
					s.fatal("%s: ztratil se obsah „%s“, vznikl v %s", side.name, short(c), where)
				}
			}
		}
	}
}

func TestServerNahodne(t *testing.T) {
	if *seed1 != 0 {
		runServerSim(t, *seed1)
		return
	}
	for i := range *seeds {
		seed := *from + uint64(i)
		if os.Getenv("CI") != "" {
			seed = uint64(time.Now().UnixNano()) + uint64(i)
		}
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			runServerSim(t, seed)
		})
	}
}

// ---- jednotlivé vlastnosti ----

type srvRig struct {
	t         *testing.T
	f         *Folder
	s         *Server
	here, far string
	fs        *diskFS
}

func newSrvRig(t *testing.T, mode string) *srvRig {
	top := t.TempDir()
	g := &srvRig{t: t, here: filepath.Join(top, "tady"), far: filepath.Join(top, "server")}
	os.Mkdir(g.here, 0o755)
	os.Mkdir(g.far, 0o755)
	g.fs = &diskFS{root: g.far, fail: func(string) error { return nil }}
	f, err := Open(Config{ID: "s", Name: "S", Path: g.here}, Options{DB: filepath.Join(top, "f.db"), Name: func() string { return "A" }, Net: &direct{},
		Log: t.Logf, Reset: true, racy: time.Millisecond, manual: true})
	if err != nil {
		t.Fatal(err)
	}
	g.f = f
	if g.s, err = OpenServer(f, ServerOptions{DB: filepath.Join(top, "s.db"), Name: "server", Mode: mode, Workers: 3, Log: t.Logf}); err != nil {
		t.Fatal(err)
	}
	g.s.racy = time.Millisecond
	t.Cleanup(func() { g.s.Close(); f.Close() })
	return g
}

func (g *srvRig) round() error {
	g.t.Helper()
	time.Sleep(12 * time.Millisecond)
	for range 6 {
		if err := g.f.scan([]string{""}); err != nil {
			g.t.Fatal(err)
		}
		if more, err := g.s.Round(context.Background(), g.fs); err != nil || !more {
			return err
		}
	}
	g.t.Fatal("srovnání nekončí")
	return nil
}

func put(t *testing.T, root, p, text string) {
	t.Helper()
	q := filepath.Join(root, filepath.FromSlash(p))
	os.MkdirAll(filepath.Dir(q), 0o755)
	if err := os.WriteFile(q, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (g *srvRig) is(root, p, text string) {
	g.t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	if text == "" && errors.Is(err, fs.ErrNotExist) {
		return
	}
	if string(b) != text || text == "" {
		g.t.Fatalf("%s má „%s“ (%v), čekám „%s“", p, b, err, text)
	}
}

func (g *srvRig) ok(err error) {
	g.t.Helper()
	if err != nil {
		g.t.Fatal(err)
	}
}

func TestServerRezimy(t *testing.T) {
	for _, mode := range []string{Both, Send, Recv} {
		t.Run("režim "+mode, func(t *testing.T) {
			g := newSrvRig(t, mode)
			put(t, g.here, "tady/.skrytý", "1")
			put(t, g.far, "tam/b", "2")
			g.ok(g.round())
			up, down := "1", "2"
			if mode == Recv {
				up = ""
			}
			if mode == Send {
				down = ""
			}
			g.is(g.far, "tady/.skrytý", up)
			g.is(g.here, "tam/b", down)
			g.is(g.here, "tady/.skrytý", "1")
			g.is(g.far, "tam/b", "2")
			if mode == Send { // co na serveru někdo změní nebo smaže, záloha vrátí
				put(t, g.far, "tady/.skrytý", "cizí")
				g.ok(g.round())
				g.is(g.far, "tady/.skrytý", "1")
				os.RemoveAll(filepath.Join(g.far, "tady"))
				g.ok(g.round())
				g.is(g.far, "tady/.skrytý", "1")
				g.is(g.here, "tady/.skrytý", "1")
			}
		})
	}
}

func TestServerPojistka(t *testing.T) {
	g := newSrvRig(t, Both)
	for i := range 30 {
		put(t, g.here, fmt.Sprintf("d/%d", i), fmt.Sprint("obsah ", i))
	}
	g.ok(g.round())
	files := func(root string) int {
		l, _ := os.ReadDir(filepath.Join(root, "d"))
		return len(l)
	}
	if files(g.far) != 30 {
		t.Fatal("nenahráno")
	}
	// Přesun celé složky není mazání a nic se znovu nenahrává.
	os.Rename(filepath.Join(g.here, "d"), filepath.Join(g.here, "e"))
	g.f.allow = true
	var up atomic.Int64
	g.fs.fail = func(op string) error {
		if op == "zápis" {
			up.Add(1)
		}
		return nil
	}
	g.ok(g.round())
	g.is(g.far, "e/7", "obsah 7")
	if n := up.Load(); n != 0 || files(g.far) != 0 {
		t.Fatalf("přesun nahrál %d souborů, ve staré složce zbývá %d", n, files(g.far))
	}
	os.Rename(filepath.Join(g.far, "e"), filepath.Join(g.far, "d"))
	g.ok(g.round())
	if files(g.here) != 30 {
		t.Fatal("přesun na serveru se neprojevil")
	}
	// Prázdný disk na serveru nesmí smazat nic.
	os.Rename(g.far, g.far+"-pryč")
	os.Mkdir(g.far, 0o755)
	if err := g.round(); !errors.Is(err, ErrNoMarker) || files(g.here) != 30 {
		t.Fatalf("prázdný server: %v, zbylo %d", err, files(g.here))
	}
	os.Remove(g.far)
	os.Rename(g.far+"-pryč", g.far)
	// Hromadné smazání čeká na rozhodnutí.
	os.RemoveAll(filepath.Join(g.far, "d"))
	if err := g.round(); !errors.Is(err, ErrMany) || files(g.here) != 30 || g.s.Status().Guard != 30 || g.s.Status().Where != "server" {
		t.Fatalf("hromadné smazání: %v %+v", err, g.s.Status())
	}
	if l, err := g.s.Gone(); err != nil || l.Count != 30 || l.Files[0].Path != "d/0" || l.Files[0].Size != 7 {
		t.Fatalf("seznam zmizelých: %v %+v", err, l)
	}
	g.ok(g.s.Decide(false))
	if _, err := g.s.Gone(); err == nil {
		t.Fatal("po rozhodnutí zůstal seznam")
	}
	g.ok(g.round())
	if files(g.far) != 30 {
		t.Fatal("soubory se na server nevrátily")
	}
	os.RemoveAll(filepath.Join(g.far, "d"))
	g.round()
	g.ok(g.s.Decide(true))
	g.ok(g.round())
	if files(g.here) != 0 {
		t.Fatal("potvrzené smazání se neprovedlo")
	}
	if l, _ := filepath.Glob(filepath.Join(g.here, ctlDir, "archiv", "*", "d", "*")); len(l) != 30 {
		t.Fatalf("v archivu je %d", len(l))
	}
}

func TestServerPrvniSpojeni(t *testing.T) {
	g := newSrvRig(t, Both)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, root := range []string{g.here, g.far} {
		put(t, root, "stejný", "abc")
		os.Chtimes(filepath.Join(root, "stejný"), old, old.Add(time.Duration(len(root))*time.Millisecond))
	}
	put(t, g.here, "jiný.txt", "novější tady")
	put(t, g.far, "jiný.txt", "starší tam")
	os.Chtimes(filepath.Join(g.far, "jiný.txt"), old, old)
	reads := 0
	g.fs.fail = func(op string) error {
		if op == "čtení" {
			reads++
		}
		return nil
	}
	g.ok(g.round())
	g.is(g.far, "jiný.txt", "novější tady")
	copyName := "jiný (konflikt server " + old.Format("2006-01-02 15.04.05") + ").txt"
	g.is(g.here, copyName, "starší tam")
	g.is(g.far, copyName, "starší tam")
	reads = 0
	g.ok(g.round())
	if reads > 2 { // značka a zkouška velikosti písmen
		t.Fatalf("v klidu se čte %d souborů", reads)
	}
	// Jiná složka se do stejného adresáře nesmí připojit.
	put(t, g.far, markerFile, `{"folder":"jiná"}`)
	if err := g.round(); !errors.Is(err, ErrOther) {
		t.Fatalf("cizí adresář: %v", err)
	}
}

func TestServerCesty(t *testing.T) {
	g := newSrvRig(t, Both)
	put(t, g.here, "a", "1")
	g.ok(g.round())
	evil := &evilFS{diskFS: g.fs}
	g.s.Round(context.Background(), evil)
	if _, err := os.Stat(filepath.Join(filepath.Dir(g.here), "ven")); err == nil {
		t.Fatal("server zapsal mimo složku")
	}
	if g.s.Status().Count == 0 {
		t.Fatal("vadný název se nehlásí")
	}
	// Změna souboru na složku a zpět.
	os.Remove(filepath.Join(g.far, "a"))
	put(t, g.far, "a/uvnitř", "2")
	g.ok(g.round())
	g.is(g.here, "a/uvnitř", "2")
	os.RemoveAll(filepath.Join(g.here, "a"))
	put(t, g.here, "a", "3")
	g.ok(g.round())
	g.is(g.far, "a", "3")
}

type evilFS struct{ *diskFS }

func (e *evilFS) List(ctx context.Context, dir string) ([]srv.Info, error) {
	l, err := e.diskFS.List(ctx, dir)
	for _, n := range []string{"../ven", "..", "", "x/../../ven", "."} {
		l = append(l, srv.Info{Name: n, Size: 1, Mod: time.Now()})
	}
	return l, err
}

// Někdo přepíše soubor na serveru v okamžiku mezi kontrolou a odložením do archivu.
func TestServerPravePsany(t *testing.T) {
	for _, what := range []string{"změna", "smazání"} {
		g := newSrvRig(t, Both)
		put(t, g.here, "a.txt", "první")
		g.ok(g.round())
		if what == "změna" {
			put(t, g.here, "a.txt", "místní")
		} else {
			os.Remove(filepath.Join(g.here, "a.txt"))
		}
		done := false
		g.fs.fail = func(op string) error {
			if op == "přejmenování" && !done {
				done = true
				put(t, g.far, "a.txt", "právě zapsáno")
			}
			return nil
		}
		g.ok(g.round())
		for _, root := range []string{g.here, g.far} {
			found := false
			list, _ := filepath.Glob(filepath.Join(root, "a*.txt"))
			for _, p := range list {
				b, _ := os.ReadFile(p)
				found = found || string(b) == "právě zapsáno"
			}
			if !done || !found {
				t.Fatalf("%s: verze ze serveru chybí, je tu %q", what, list)
			}
		}
	}
}

func TestServerArchiv(t *testing.T) {
	g := newSrvRig(t, Both)
	put(t, g.here, "a", "1")
	put(t, g.far, ctlDir+"/archiv/2020-01-01/x/y", "staré")
	put(t, g.far, ctlDir+"/archiv/moje/x", "cizí")
	g.ok(g.round())
	if _, err := os.Stat(filepath.Join(g.far, ctlDir, "archiv", "2020-01-01")); err == nil {
		t.Fatal("starý archiv zůstal")
	}
	g.is(g.far, ctlDir+"/archiv/moje/x", "cizí")
	n := 0
	g.s.db.View(func(tx *bolt.Tx) error { n = tx.Bucket(bBase).Stats().KeyN; return nil })
	if n != 1 {
		t.Fatalf("srovnání si pamatuje %d cest", n)
	}
}
