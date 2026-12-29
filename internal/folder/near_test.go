package folder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// overlap jsou zařízení, kde se složky překrývají: „vše“ v kořeni a „část“ v podsložce Sdílené (u toho, kdo má jen ji, přímo v kořeni).
type overlap struct {
	*rig
	of   map[string][]*Folder // složky podle zařízení
	calm atomic.Bool
	stop [2]atomic.Bool // síť celku a podsložky zvlášť
}

// slow zpožďuje síť, pokaždé jinak: jednou přijde dřív celek, jindy podsložka.
type slow struct {
	*direct
	part bool
	calm *atomic.Bool // konec zkoušky, síť už stíhá
}

func (s *slow) Send(peer string, m Msg) {
	if s.nap(); s.Up(peer) {
		s.direct.Send(peer, m)
	}
}

func (s *slow) Block(ctx context.Context, peer string, q BlockReq) ([]byte, error) {
	s.nap()
	return s.direct.Block(ctx, peer, q)
}

func (s *slow) nap() {
	if first := time.Now().Unix()/2%2 == 0; first == s.part && !s.calm.Load() {
		time.Sleep(time.Duration(rand.IntN(900)) * time.Millisecond)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// online zapne nebo vypne síť celku a podsložky; po zapnutí se zařízení zase ozvou.
func (g *overlap) online(whole, part bool) {
	for i, on := range []bool{whole, part} {
		if was := !g.stop[i].Swap(!on); was || !on {
			continue
		}
		for _, l := range g.of {
			if i < len(l) {
				for _, p := range l[i].cfg().Peers {
					l[i].PeerUp(p)
				}
			}
		}
	}
}

func newOverlap(t *testing.T, whole, part []string) *overlap {
	g := &overlap{rig: &rig{t: t, dir: t.TempDir()}, of: map[string][]*Folder{}}
	locks := map[string]*Locks{}
	add := func(id string, devs []string) {
		all := map[string]*Folder{}
		for _, n := range devs {
			dir := filepath.Join(g.dir, n)
			if id == "část" && slices.Contains(whole, n) {
				dir = filepath.Join(dir, "Sdílené")
			}
			os.MkdirAll(dir, 0o755)
			if locks[n] == nil {
				locks[n] = &Locks{}
			}
			f, err := Open(Config{ID: id, Name: id, Path: dir, Peers: slices.DeleteFunc(slices.Clone(devs), func(p string) bool { return p == n })},
				Options{DB: filepath.Join(g.dir, "db", n+id+".db"), Name: func() string { return n }, Net: &slow{&direct{me: n, all: all, off: &g.stop[btoi(id == "část")]}, id == "část", &g.calm}, Reset: true, racy: 50 * time.Millisecond,
					Near: func() []*Folder { return g.of[n] }, Locks: locks[n],
					hotWait: []time.Duration{0}, hotCalm: time.Millisecond, Log: func(format string, a ...any) { t.Logf(n+": "+format, a...) }})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(f.Close)
			all[n] = f
			g.of[n] = append(g.of[n], f)
		}
	}
	add("vše", whole)
	add("část", part)
	for _, l := range g.of {
		for _, f := range l {
			f.Start()
		}
	}
	g.wait("první porovnání", func() bool {
		for _, l := range g.of {
			for _, f := range l {
				if !f.whole.Load() {
					return false
				}
			}
		}
		return true
	})
	return g
}

func (g *overlap) wait(what string, ok func() bool) {
	g.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			g.dump()
			g.t.Fatalf("nedočkal jsem se: %s", what)
		}
	}
}

// tree vrátí všechny soubory a jejich obsah bez vlastních složek programu.
func (g *overlap) tree(dir string) map[string]string {
	out, root := map[string]string{}, filepath.Join(g.dir, filepath.FromSlash(dir))
	filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if e.Name() == ctlDir {
				return filepath.SkipDir
			}
			return nil
		}
		b, _ := os.ReadFile(p)
		q, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(q)] = string(b)
		return nil
	})
	return out
}

// Podsložku má jiné zařízení než celek: změny projdou oběma směry a skutečný střet zůstane jako kopie.
func TestPrekryvJineZarizeni(t *testing.T) {
	t.Parallel()
	g := newOverlap(t, []string{"A", "B"}, []string{"A", "C"})
	g.write("B/Sdílené/od b.txt", "b")
	g.write("C/od c.txt", "c")
	g.write("B/mimo.txt", "soukromé")
	g.wait("oba směry", func() bool {
		return g.has("C/od b.txt", "b") && g.has("B/Sdílené/od c.txt", "c") && g.has("A/mimo.txt", "soukromé")
	})
	g.write("C/od b.txt", "b od c")
	g.wait("úprava", func() bool { return g.has("B/Sdílené/od b.txt", "b od c") })
	os.Remove(filepath.Join(g.dir, "B", "Sdílené", "od c.txt"))
	g.wait("smazání", func() bool { return g.none("C/od c.txt") && g.none("A/Sdílené/od c.txt") })
	if len(g.tree("C")) != 1 {
		t.Fatalf("C má dostat jen podsložku: %v", g.tree("C"))
	}

	g.online(false, false)
	g.write("B/Sdílené/od b.txt", "střet z b")
	g.write("C/od b.txt", "střet z c")
	time.Sleep(noticed)
	g.online(true, true)
	both := func(dir string) bool {
		var got []string
		for _, c := range g.tree(dir) {
			got = append(got, c)
		}
		return slices.Contains(got, "střet z b") && slices.Contains(got, "střet z c") && len(got) == 2
	}
	g.wait("obě podoby střetu všude", func() bool { return both("A/Sdílené") && both("B/Sdílené") && both("C") })
}

// Dvě podoby stejné velikosti i stáří: Windows je podle časů nerozliší, přesto je musí poznat obě složky na zařízení,
// které mají společné. Bez střetu by jinak vnější složka nechala v indexu starou podobu a dál už ji neposlala.
func TestPrekryvStejnyCas(t *testing.T) {
	t.Parallel()
	g := newOverlap(t, []string{"A", "B"}, []string{"A", "C"})
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	put := func(p, c string) {
		tmp := filepath.Join(g.dir, "db", "nový")
		if err := os.WriteFile(tmp, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(tmp, at, at)
		if err := os.Rename(tmp, filepath.Join(g.dir, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(g.dir, "B", "Sdílené"), 0o755)
	put("B/Sdílené/a.txt", "první")
	g.wait("první podoba", func() bool { return g.has("A/Sdílené/a.txt", "první") && g.has("C/a.txt", "první") })
	time.Sleep(noticed)
	g.online(false, false)
	g.write("C/a.txt", "mezi") // C samo by výměnu za stejně velký a starý soubor nepoznalo
	time.Sleep(noticed)
	put("C/a.txt", "druhá")
	time.Sleep(noticed)
	g.online(false, true)
	g.wait("druhá na A", func() bool { return g.has("A/Sdílené/a.txt", "druhá") })
	time.Sleep(noticed)
	g.online(true, true)
	g.wait("druhá všude", func() bool { return g.has("B/Sdílené/a.txt", "druhá") })
}

// Smazání celé podsložky u jiného zařízení nesmí vzít kořen vnořené složky.
func TestPrekryvSmazanaPodslozka(t *testing.T) {
	t.Parallel()
	g := newOverlap(t, []string{"A", "B"}, []string{"A", "C"})
	for i := range 30 { // víc než pojistka proti hromadnému smazání
		g.write(fmt.Sprintf("B/Sdílené/%d.txt", i), fmt.Sprint(i))
	}
	for i := range 100 {
		g.write(fmt.Sprintf("B/jiné/%d.txt", i), fmt.Sprint(i))
	}
	g.wait("přeneseno", func() bool { return len(g.tree("C")) == 30 && len(g.tree("A")) == 130 })
	if err := os.RemoveAll(filepath.Join(g.dir, "B", "Sdílené")); err != nil {
		t.Fatal(err)
	}
	for _, f := range g.of["B"] {
		g.wait("pojistka nebo smazání", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.guard > 0 || g.none("A/Sdílené/0.txt") })
		f.Decide(true)
	}
	g.wait("smazáno všude", func() bool { return len(g.tree("C")) == 0 && len(g.tree("A")) == 100 })
	g.write("C/zpátky.txt", "žije")
	g.wait("podsložka dál běží", func() bool {
		return g.has("A/Sdílené/zpátky.txt", "žije") && g.has("B/Sdílené/zpátky.txt", "žije")
	})
}

// Celek se o smazání dozví dřív, než si všiml souboru, který mezitím přinesla podsložka: soubor musí zmizet, ne ožít.
func TestPrekryvSmazanoDrivNezVideno(t *testing.T) {
	t.Parallel()
	g := newOverlap(t, []string{"A", "B"}, []string{"A", "B"})
	g.online(false, false)
	all, part := g.of["A"][0], g.of["A"][1]
	root, err := all.open()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	unlock := part.lock.lock(fold("a.txt"))
	g.write("A/Sdílené/a.txt", "a")
	h, st, err := part.hash(root, "Sdílené/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	err = part.commit(&record{Entry: Entry{Path: "a.txt", Size: 1, Mod: st.ModTime().UnixNano(), By: "B", Blocks: h, V: Version{"b": 1}}}, false)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	const p = "Sdílené/a.txt"
	gone := remote{Entry: Entry{Path: p, Del: true, By: "B", V: Version{"b": 2}}, peer: "B"}
	if err := all.st.db.Update(func(tx *bolt.Tx) error {
		j, err := json.Marshal(gone.Entry)
		return errors.Join(err, tx.Bucket(bNeed).Put(needKey(p, "B"), j))
	}); err != nil {
		t.Fatal(err)
	}
	if err := all.merge(root, []string{p}); err != nil {
		t.Fatal(err)
	}
	poke(all.wakePull)
	g.wait("smazáno", func() bool { return g.none("A/" + p) })
	time.Sleep(2 * noticed)
	for _, f := range g.of["A"] {
		f.st.db.View(func(tx *bolt.Tx) error {
			for _, q := range []string{p, "a.txt"} {
				if r := get(tx, q); r != nil && (!r.Del || r.V.cmp(gone.V) != equal) {
					t.Errorf("%s: %s má být smazaný ve verzi z B: %+v", f.cfg().ID, q, r)
				}
			}
			return nil
		})
	}
}

// Obě složky mají tatáž zařízení: soubor jde dvěma cestami a nesmí vzniknout ani kopie navíc, ani se vrátit smazaný.
func TestPrekryvStejnaZarizeni(t *testing.T) {
	for _, devs := range [][]string{{"A", "B"}, {"A", "B", "C"}} {
		t.Run(fmt.Sprint(len(devs)), func(t *testing.T) {
			t.Parallel()
			g := newOverlap(t, devs, devs)
			r := rand.New(rand.NewPCG(*from, uint64(len(devs))))
			want := map[string]string{}
			for i := range 120 { // ať mazání nezastaví pojistka
				p := fmt.Sprintf("Sdílené/stálé/%d.txt", i)
				want[p] = p
				g.write("A/"+p, p)
			}
			for i := range 40 { // delší běh s jinými semínky: -od 1, 2…
				p := fmt.Sprintf("Sdílené/%d/%d.txt", r.IntN(2), r.IntN(3))
				if _, ok := want[p]; ok && r.IntN(4) == 0 {
					os.Remove(filepath.Join(g.dir, "A", filepath.FromSlash(p)))
					delete(want, p)
				} else {
					want[p] = strings.Repeat(fmt.Sprintf("verze %d ", i), 1+r.IntN(3000))
					g.write("A/"+p, want[p])
				}
				if r.IntN(3) == 0 { // dočasný soubor, který hned zmizí
					q := fmt.Sprintf("A/Sdílené/dočasný %d", i)
					g.write(q, q)
					time.Sleep(time.Duration(r.IntN(120)) * time.Millisecond)
					os.Remove(filepath.Join(g.dir, filepath.FromSlash(q)))
				}
				time.Sleep(time.Duration(r.IntN(100)) * time.Millisecond)
				if i%6 == 0 { // ať si hlídání stihne všimnout i rozdělané práce
					time.Sleep(calm + time.Duration(r.IntN(300))*time.Millisecond)
				}
			}
			g.calm.Store(true)
			same := func(d string) bool { a := g.tree(d); return fmt.Sprint(a) == fmt.Sprint(want) }
			g.wait("shoda", func() bool { return !slices.ContainsFunc(devs, func(d string) bool { return !same(d) }) })
			time.Sleep(3 * noticed) // i ozvěny už doběhly
			for _, d := range devs {
				if !same(d) {
					t.Errorf("%s se rozešlo: %d souborů, čekal jsem %d", d, len(g.tree(d)), len(want))
				}
			}
		})
	}
}

// Podsložka je chvíli pozadu: celek přenesl starší podobu, kterou autor mezitím přepsal nebo smazal.
func TestPrekryvOzvena(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprint(gone), func(t *testing.T) {
			t.Parallel()
			g := newOverlap(t, []string{"A", "B"}, []string{"A", "B"})
			g.write("A/Sdílené/a.txt", "první")
			g.wait("začátek", func() bool { return g.has("B/Sdílené/a.txt", "první") })
			time.Sleep(noticed)
			g.online(true, false)
			g.write("A/Sdílené/a.txt", "druhá podoba")
			g.wait("celek", func() bool { return g.has("B/Sdílené/a.txt", "druhá podoba") })
			g.online(false, false)
			time.Sleep(noticed) // podsložka u B si druhé podoby všimla
			want := map[string]string{}
			if gone {
				os.Remove(filepath.Join(g.dir, "A", "Sdílené", "a.txt"))
			} else {
				g.write("A/Sdílené/a.txt", "třetí, nejnovější")
				want["Sdílené/a.txt"] = "třetí, nejnovější"
			}
			time.Sleep(noticed)
			g.online(false, true)
			time.Sleep(500 * time.Millisecond)
			g.online(true, true)
			ok := func() bool {
				return fmt.Sprint(g.tree("A")) == fmt.Sprint(want) && fmt.Sprint(g.tree("B")) == fmt.Sprint(want)
			}
			g.wait("shoda", ok)
			time.Sleep(noticed)
			if !ok() {
				t.Fatalf("A %v\nB %v\nčekal jsem %v", g.tree("A"), g.tree("B"), want)
			}
		})
	}
}

const noticed = calm + 500*time.Millisecond // hlídání čeká na klid

// dump vypíše, v čem se zařízení liší, a co o tom mají v indexu.
func (g *overlap) dump() {
	all := map[string]map[string]string{} // cesta -> zařízení -> obsah
	for n := range g.of {
		for p, c := range g.tree(n) {
			if all[p] == nil {
				all[p] = map[string]string{}
			}
			all[p][n] = fmt.Sprintf("%.12s/%d", c, len(c))
		}
	}
	for p, m := range all {
		first, differ := "", len(m) != len(g.of)
		for _, c := range m {
			differ = differ || first != "" && c != first
			first = c
		}
		if !differ {
			continue
		}
		g.t.Logf("liší se %s: %v", p, m)
		for n, l := range g.of {
			for _, f := range l {
				q := p
				if f.cfg().ID == "část" {
					q = strings.TrimPrefix(p, "Sdílené/")
				}
				f.st.db.View(func(tx *bolt.Tx) error {
					if r := get(tx, q); r != nil {
						g.t.Logf("  %s %s: smazáno %v, %d B, %s, %v", n, f.cfg().ID, r.Del, r.Size, r.By, r.V)
					}
					for _, x := range needs(tx, q) {
						g.t.Logf("    nabízí %s: smazáno %v, %d B, %v", x.peer, x.Del, x.Size, x.V)
					}
					return nil
				})
			}
		}
	}
	for n, l := range g.of {
		for _, f := range l {
			f.mu.Lock()
			for p, b := range f.back {
				g.t.Logf("%s %s stojí %s: %s, pokus %d", n, f.cfg().ID, p, b.why, b.n)
			}
			f.mu.Unlock()
		}
	}
}
