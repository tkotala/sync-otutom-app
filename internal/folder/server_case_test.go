package folder

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Změna jen velikosti písmen v názvu musí dojít na druhou stranu, i když disk zařízení nebo server velikost nerozlišují.
func TestServerVelikostPismen(t *testing.T) {
	names := func(root string) string {
		var l []string
		es, _ := os.ReadDir(root)
		for _, e := range es {
			if !strings.HasPrefix(e.Name(), ".sync-otutom") {
				l = append(l, e.Name())
			}
		}
		slices.Sort(l)
		return strings.Join(l, " ")
	}
	replace := func(root, old, now, text string) {
		os.Remove(filepath.Join(root, filepath.FromSlash(old)))
		put(t, root, now, text)
	}
	for _, x := range []struct {
		name string
		do   func(g *srvRig, side string)
		want string
		text map[string]string // obsah na konci na obou stranách; prázdný = nesmí tam být
	}{
		{"přejmenovaný soubor", func(g *srvRig, side string) { os.Rename(filepath.Join(side, "foto"), filepath.Join(side, "Foto")) }, "Foto slozka", map[string]string{"Foto": "1"}},
		{"přejmenovaná složka", func(g *srvRig, side string) { os.Rename(filepath.Join(side, "slozka"), filepath.Join(side, "Slozka")) }, "Slozka foto", map[string]string{"Slozka/a": "2", "Slozka/b": "3"}},
		{"nahrazený soubor", func(g *srvRig, side string) { replace(side, "foto", "Foto", "nový obsah") }, "Foto slozka", map[string]string{"Foto": "nový obsah"}},
		{"přejmenovaná složka a změny v ní", func(g *srvRig, side string) {
			os.Rename(filepath.Join(side, "slozka"), filepath.Join(side, "Slozka"))
			os.Remove(filepath.Join(side, "Slozka", "a"))
			os.Rename(filepath.Join(side, "Slozka", "b"), filepath.Join(side, "Slozka", "B"))
			put(g.t, side, "Slozka/nový", "4")
		}, "Slozka foto", map[string]string{"Slozka/a": "", "Slozka/B": "3", "Slozka/nový": "4"}},
		{"smazaná složka a nový soubor", func(g *srvRig, side string) {
			os.RemoveAll(filepath.Join(side, "slozka"))
			put(g.t, side, "Slozka", "5")
		}, "Slozka foto", map[string]string{"Slozka": "5"}},
	} {
		for _, side := range []string{"zařízení", "server"} {
			t.Run(x.name+", "+side, func(t *testing.T) {
				g := newSrvRig(t, Both)
				put(t, g.here, "foto", "1")
				put(t, g.here, "slozka/a", "2")
				put(t, g.here, "slozka/b", "3")
				g.fs.fold = true
				g.ok(g.round())
				from := g.here
				if side == "server" {
					from = g.far
				}
				x.do(g, from)
				for range 3 {
					if err := g.round(); err != nil {
						t.Error(err)
					}
				}
				if a, b := names(g.here), names(g.far); a != x.want || b != x.want {
					t.Errorf("zařízení: %s; server: %s; čekám %s; potíže %v", a, b, x.want, g.s.probs)
				}
				for p, text := range x.text {
					g.is(g.here, p, text)
					g.is(g.far, p, text)
				}
				if len(g.s.probs) > 0 {
					t.Errorf("potíže %v", g.s.probs)
				}
			})
		}
	}
}

// Pád nebo výpadek uprostřed přejmenování nesmí vypadat jako smazání.
func TestServerVelikostPismenVypadek(t *testing.T) {
	g := newSrvRig(t, Both)
	g.fs.fold = true
	put(t, g.here, "slozka/a", "1")
	g.ok(g.round())
	os.Rename(filepath.Join(g.here, "slozka"), filepath.Join(g.here, "Slozka"))
	n := 0
	g.fs.fail = func(op string) error {
		if op == "přejmenování" {
			if n++; n > 1 {
				return errNet
			}
		}
		return nil
	}
	if g.round() == nil {
		t.Fatal("výpadek se neprojevil")
	}
	if list, _ := os.ReadDir(g.far); len(list) != 1 {
		t.Fatalf("složka měla zůstat stranou: %v", list)
	}
	g.fs.fail = func(string) error { return nil }
	g.ok(g.round())
	g.is(g.here, "Slozka/a", "1")
	g.is(g.far, "Slozka/a", "1")
	if n := len(g.s.probs); n > 0 {
		t.Fatal(g.s.probs)
	}
}
