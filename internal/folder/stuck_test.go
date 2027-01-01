package folder

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// winBad hlídá názvy jako Windows, ať se dá zkoušet kdekoli; A je telefon, B počítač s Windows.
func winBad(p string) string {
	for _, s := range strings.Split(p, "/") {
		if safeName(s) != s {
			return "název ve Windows nejde použít"
		}
	}
	return ""
}

var badNames = []string{"nul", "con", "aux.txt", "a:b.txt", "co?.txt", "tečka.", "mezera ", "x/LPT1.log"}

// stuckRig: na A leží soubory s nemožnými názvy a jeden velký v pořádku.
func stuckRig(t *testing.T, mode map[string]string) (*rig, string) {
	if runtime.GOOS == "windows" {
		t.Skip("ve Windows takové soubory nejde založit, viz TestNazevNul a TestNulVeWindows")
	}
	g := newRig(t, mode)
	g.f["B"].o.bad = winBad
	big := strings.Repeat("0123456789abcdef", 200_000)
	g.write("A/velký.bin", big)
	return g, big
}

func (g *rig) asks() (out []string) {
	for _, s := range g.f["B"].Status().Stuck {
		if s.Act == "" {
			out = append(out, s.Path)
		}
	}
	return
}

func (g *rig) calm() bool {
	a, b := g.f["A"].Status(), g.f["B"].Status()
	return a.State == Done && b.State == Done && a.Left == 0 && b.Left == 0 && a.Remote["B"].Files == 0 && len(b.Stuck) == 0 && b.Count == 0
}

func (g *rig) archived(dev, name string) bool {
	m, _ := filepath.Glob(filepath.Join(g.dir, dev, ctlDir, "archiv", "*", name))
	return len(m) == 1
}

func (g *rig) settle(act string, paths ...string) {
	g.t.Helper()
	if err := g.f["B"].Settle(act, paths); err != nil {
		g.t.Fatal(err)
	}
}

// Přenos dojde do konce, ukáže pravou velikost a nezkouší to pořád dokola.
func TestNemoznyNazevNevisi(t *testing.T) {
	g, big := stuckRig(t, nil)
	for _, n := range badNames {
		g.write("A/"+n, "obsah "+n)
	}
	g.write("A/prázdný/nul", "")
	g.start()
	g.until("hotovo s rozhodnutím", func() bool {
		s := g.f["B"].Status()
		return g.has("B/velký.bin", big) && s.State == Done && s.Left == 0 && s.LeftBytes == 0 && s.StuckN == len(badNames)+1 && s.Count == s.StuckN
	})
	s := g.f["B"].Status()
	for _, x := range s.Stuck {
		want := int64(len("obsah " + x.Path))
		if x.Path == "prázdný/nul" {
			want = 0
		}
		if x.Files != 1 || x.Bytes != want || !slices.Equal(x.Peers, []string{"A"}) || x.Why == "" || x.To == "" || winBad(x.To) != "" {
			t.Fatalf("%+v", x)
		}
	}
	g.until("A nic neposílá", func() bool { return g.f["A"].Status().Remote["B"].Files == 0 && g.f["A"].Status().State == Done })
	g.f["B"].mu.Lock()
	n := len(g.f["B"].back)
	g.f["B"].mu.Unlock()
	if n != 0 {
		t.Fatalf("%d souborů se dál zkouší", n)
	}
	if !g.has("A/nul", "obsah nul") {
		t.Fatal("soubor na telefonu se ztratil")
	}
}

func TestVynechat(t *testing.T) {
	g, _ := stuckRig(t, nil)
	g.write("A/nul", "1")
	g.write("A/con", "2")
	g.start()
	g.until("dotaz", func() bool { return len(g.asks()) == 2 })
	g.settle(Skip, "nul")
	g.until("zbývá con", func() bool { return slices.Equal(g.asks(), []string{"con"}) })
	g.settle(Skip) // všechny zbylé
	quiet := func() bool {
		s := g.f["B"].Status()
		return s.State == Done && s.Count == 0 && len(s.Stuck) == 2 && len(g.asks()) == 0
	}
	g.until("vynecháno", quiet)
	g.write("A/nul", "změna už neotravuje")
	g.f["B"].Close()
	g.f["B"] = g.open("B", nil)
	g.f["B"].o.bad = winBad
	g.f["B"].Start()
	g.until("po restartu", func() bool { return g.f["B"].Compared() && quiet() })
	time.Sleep(300 * time.Millisecond)
	if !quiet() || !g.has("A/con", "2") {
		t.Fatalf("%+v", g.f["B"].Status())
	}
	g.settle(Undo, "con")
	g.until("vráceno zpět", func() bool { return slices.Equal(g.asks(), []string{"con"}) })
}

func TestPrejmenovatVsude(t *testing.T) {
	g, big := stuckRig(t, nil)
	g.write("A/nul", "")
	g.write("A/aux", big+"!")
	g.write("A/a:b.txt", "z telefonu")
	g.write("A/a_b.txt", "nepřepsat")
	g.write("A/c?.txt", "1")
	g.write("A/c:.txt", "2")
	g.start()
	g.until("dotaz", func() bool { return len(g.asks()) == 5 && g.has("B/a_b.txt", "nepřepsat") })
	g.settle(Rename)
	g.until("přejmenováno všude", func() bool {
		for _, d := range []string{"A/", "B/"} {
			if !g.has(d+"_nul", "") || !g.has(d+"_aux", big+"!") || !g.has(d+"a_b.txt", "nepřepsat") || !g.has(d+"a_b (2).txt", "z telefonu") {
				return false
			}
			if one, two := g.has(d+"c_.txt", "1") && g.has(d+"c_ (2).txt", "2"), g.has(d+"c_.txt", "2") && g.has(d+"c_ (2).txt", "1"); !one && !two {
				return false
			}
		}
		return g.none("A/nul") && g.none("A/aux") && g.none("A/a:b.txt") && g.none("A/c?.txt") && g.none("A/c:.txt")
	})
	g.until("klid", g.calm)
}

func TestSmazatVsude(t *testing.T) {
	g, _ := stuckRig(t, nil)
	g.write("A/nul", "k obnovení")
	g.write("A/con", "nechat")
	g.start()
	g.until("dotaz", func() bool { return len(g.asks()) == 2 })
	g.settle(Remove, "nul")
	g.until("smazáno", func() bool { return g.none("A/nul") && slices.Equal(g.asks(), []string{"con"}) })
	if !g.archived("A", "nul") || !g.has("A/con", "nechat") {
		t.Fatal("smazaný soubor není v koši, nebo zmizel i jiný")
	}
	g.until("nikdo nechybí", func() bool { return len(g.f["B"].Status().Stuck) == 1 })
	g.write("A/nul", "znovu") // nový soubor se stejným názvem je nová otázka
	g.until("nový dotaz", func() bool { return len(g.asks()) == 2 })
	if !g.has("A/nul", "znovu") {
		t.Fatal("nový soubor zmizel")
	}
}

// Volba počká na vypnuté zařízení i přes restart; co se tam mezitím změnilo, se neztratí.
func TestVolbaPockaNaVypnute(t *testing.T) {
	g, big := stuckRig(t, nil)
	g.write("A/nul", "smazat")
	g.write("A/con", big+"?")
	g.write("A/prn", "starý")
	g.start()
	g.until("dotaz", func() bool { return len(g.asks()) == 3 && g.has("B/velký.bin", big) })
	g.off.Store(true)
	g.settle(Remove, "nul", "prn")
	g.settle(Rename, "con")
	waits := func() bool {
		s := g.f["B"].Status()
		n := 0
		for _, x := range s.Stuck {
			if x.Act == Remove && x.Wait && slices.Equal(x.Peers, []string{"A"}) || x.Act == Rename && !x.Wait {
				n++
			}
		}
		return n == 3 && len(s.Stuck) == 3 && s.Count == 0 && s.State != Moving
	}
	g.until("čeká", waits)
	g.write("A/prn", "mezitím změněný")
	g.until("A to ví", func() bool {
		var r *record
		g.f["A"].st.db.View(func(tx *bolt.Tx) error { r = get(tx, "prn"); return nil })
		return r != nil && r.Size == int64(len("mezitím změněný"))
	})
	g.f["B"].Close()
	g.f["B"] = g.open("B", nil)
	g.f["B"].o.bad = winBad
	g.f["B"].Start()
	g.until("čeká i po restartu", func() bool { return g.f["B"].Compared() && waits() })
	g.off.Store(false)
	g.f["A"].PeerUp("B")
	g.f["B"].PeerUp("A")
	g.until("převzato", func() bool {
		return g.none("A/nul") && g.none("A/con") && g.has("A/_con", big+"?") && g.has("B/_con", big+"?")
	})
	if !g.archived("A", "nul") {
		t.Fatal("smazaný soubor není v koši")
	}
	g.until("změněný se vrátil k rozhodnutí", func() bool { return slices.Equal(g.asks(), []string{"prn"}) && len(g.f["B"].Status().Stuck) == 1 })
	if !g.has("A/prn", "mezitím změněný") {
		t.Fatal("ztratila se změna")
	}
}

// Celá podsložka s nemožným názvem je jedna otázka.
func TestNemoznaPodslozka(t *testing.T) {
	g, _ := stuckRig(t, nil)
	g.write("A/spor?/x/1.txt", "1")
	g.write("A/spor?/x/com1", "2")
	g.write("A/spor?/3.txt", "3")
	g.write("A/spor_/jiná.txt", "jiná")
	g.write("A/pryč./4.txt", "4")
	os.Mkdir(filepath.Join(g.dir, "A", "prázdná."), 0o755)
	g.start()
	g.until("dotaz", func() bool { return slices.Equal(g.asks(), []string{"pryč.", "prázdná.", "spor?"}) })
	for _, s := range g.f["B"].Status().Stuck {
		if !s.Dir || s.Files != map[string]int{"prázdná.": 0, "pryč.": 1, "spor?": 3}[s.Path] {
			t.Fatalf("%+v", s)
		}
	}
	g.settle(Rename, "spor?", "prázdná.")
	g.settle(Remove, "pryč.")
	g.until("hotovo", func() bool {
		for _, d := range []string{"A/", "B/"} {
			if !g.has(d+"spor_ (2)/x/1.txt", "1") || !g.has(d+"spor_ (2)/x/_com1", "2") || !g.has(d+"spor_ (2)/3.txt", "3") || !g.has(d+"spor_/jiná.txt", "jiná") || g.none(d+"prázdná_") {
				return false
			}
		}
		return g.none("A/spor?") && g.none("A/prázdná.") && g.none("A/pryč.")
	})
	g.until("klid", g.calm)
}

func TestVolbaJenPrijimat(t *testing.T) {
	g, _ := stuckRig(t, map[string]string{"B": Recv})
	g.write("A/nul", "1")
	g.start()
	g.until("dotaz", func() bool { return len(g.asks()) == 1 })
	if g.f["B"].Settle(Remove, nil) == nil || g.f["B"].Settle(Rename, nil) == nil {
		t.Fatal("volba, která se nemůže projevit, prošla")
	}
	g.settle(Skip)
	g.until("vynecháno", func() bool { return len(g.asks()) == 0 && g.f["B"].Status().State == Done })
}

// Pád mezi uložením pod novým názvem a zápisem do indexu: po startu se to dokončí, nic se nezdvojí.
func TestPrejmenovaniPoPadu(t *testing.T) {
	g, big := stuckRig(t, nil)
	g.write("A/nul", big+"x")
	g.start()
	g.until("dotaz", func() bool { return len(g.asks()) == 1 && g.has("B/velký.bin", big) })
	g.off.Store(true)
	g.settle(Rename)
	g.f["B"].Close()
	g.write("B/_nul", big+"x")
	g.f["B"] = g.open("B", nil)
	g.f["B"].o.bad = winBad
	g.f["B"].Start()
	g.off.Store(false)
	g.until("dokončeno", func() bool { return g.none("A/nul") && g.has("A/_nul", big+"x") && g.calm() })
	if !g.none("B/_nul (2)") {
		t.Fatal("soubor je dvakrát")
	}
}

// Název odmítne až systém: tady dlouhý přes 255 bajtů, jaký ve Windows i v Macu projde.
func TestNazevOdmitneSystem(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("jinde je hranice jiná")
	}
	g := newRig(t, nil)
	long := strings.Repeat("ž", 150) + ".txt"
	h := make([]byte, 32)
	g.f["B"].Start()
	g.until("připraveno", func() bool { return g.f["B"].Compared() })
	g.f["B"].Handle("A", Msg{T: "idx", Replica: "počítač", Upto: 1, Max: 1, Entries: []Entry{{Path: long, Size: 3, Blocks: h, V: Version{"počítač": 1}}}})
	g.until("dotaz", func() bool { return slices.Equal(g.asks(), []string{long}) && g.f["B"].Status().State == Done })
	if s := g.f["B"].Status().Stuck[0]; len(s.To) > 240 || !strings.HasSuffix(s.To, "ž.txt") {
		t.Fatalf("%+v", s)
	}
	if g.net["B"].moved.Load() != 0 {
		t.Fatal("zbytečně se stahovalo")
	}
}

func TestBezpecnyNazev(t *testing.T) {
	for in, want := range map[string]string{"nul": "_nul", "NUL": "_NUL", "aux.txt": "_aux.txt", "com¹": "_com¹", "a:b?.txt": "a_b_.txt", "konec.": "konec_", "x ": "x_", "...": "_", "null": "null", "com": "com", "com10": "com10", "běžný název.txt": "běžný název.txt"} {
		if got := safeName(in); got != want || safeName(got) != got {
			t.Errorf("%q → %q, čekám %q", in, got, want)
		}
	}
	if nameError("běžný.txt", syscall.EINVAL) || nameError("a:b", syscall.ENOSPC) || runtime.GOOS != "windows" && !nameError("a:b", syscall.EINVAL) {
		t.Error("nameError")
	}
}

// Skutečné Windows a skutečný název nul: všechny tři volby proběhnou, aniž se na něj sáhne.
func TestNulVeWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("jen ve Windows")
	}
	for _, act := range []string{Skip, Rename, Remove} {
		g := newRig(t, nil)
		g.f["B"].Start()
		g.until("připraveno", func() bool { return g.f["B"].Compared() })
		v := Version{"telefon": 1}
		g.f["B"].Handle("A", Msg{T: "idx", Replica: "telefon", Upto: 2, Max: 2, Entries: []Entry{{Path: "d", Dir: true, V: v}, {Path: "d/nul", V: v}}})
		g.until("dotaz", func() bool {
			s := g.f["B"].Status()
			return s.StuckN == 1 && s.State == Done && s.Stuck[0].Path == "d/nul"
		})
		g.settle(act)
		g.until(act, func() bool {
			var old *record
			g.f["B"].st.db.View(func(tx *bolt.Tx) error { old = get(tx, "d/nul"); return nil })
			s := g.f["B"].Status()
			gone := old != nil && old.Del && old.V.cmp(v) == newer
			return s.State == Done && s.Count == 0 && gone == (act != Skip) && g.has("B/d/_nul", "") == (act == Rename)
		})
		g.f["B"].Rescan()
		time.Sleep(500 * time.Millisecond)
		if s := g.f["B"].Status(); s.Count != 0 {
			t.Fatalf("%s: po porovnání znovu otravuje %+v", act, s)
		}
	}
}
