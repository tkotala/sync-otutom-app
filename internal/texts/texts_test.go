package texts

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	czech = regexp.MustCompile(`[áčďéěíňóřšťúůýžÁČĎÉĚÍŇÓŘŠŤÚŮÝŽ]`)
	verb  = regexp.MustCompile(`%[-+#0-9.]*[a-zA-Z]`)
	// Do logu se píše česky vždy, ten se nepřekládá.
	logs = regexp.MustCompile(`(?i)(\.log|logf|\.step|\.once|println|fmt\.f?printf)$|^flag\.|^panic$`)
	// Texty, které uživatel v rozhraní nevidí: soubory, úloha Windows, popis sítě v logu.
	hidden = []string{"{0} jádro skončilo ({1}), znovu za {2}\n{3}\n", "{0} (přejmenování)", "(denní limit logu je vyčerpaný, další řádky dnes chybí)\n",
		" brána {0}", " bere vše", " (mobilní data)", "Přijaté", "Stažené", "obsazený", "Čeština"}
)

func name(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return name(x.X) + "." + x.Sel.Name
	}
	return "?"
}

// join složí text a proměnné ze součtu do jednoho vzoru, proměnná je \x00.
func join(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, _ := strconv.Unquote(x.Value)
			return verb.ReplaceAllString(strings.ReplaceAll(s, "%%", "\x01"), "\x00")
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return join(x.X) + join(x.Y)
		}
	case *ast.ParenExpr:
		return join(x.X)
	}
	return "\x00"
}

// TestHlaskyJadra: každý český text z kódu, který není jen do logu, má anglické znění.
func TestHlaskyJadra(t *testing.T) {
	have := map[string]bool{}
	for _, l := range Core() {
		a, b := hole.FindAllString(l.Cs, -1), hole.FindAllString(l.En, -1)
		slices.Sort(a)
		slices.Sort(b)
		if have[l.Cs] || strings.TrimSpace(l.En) == "" || czech.MatchString(l.En) || !slices.Equal(a, b) {
			t.Errorf("vadná dvojice: %q %q", l.Cs, l.En)
		}
		have[l.Cs] = true
	}
	n := 0
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root && (d.Name() == "third_party" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, p, nil, 0)
		if err != nil {
			return err
		}
		take := func(e ast.Expr) {
			s := strings.ReplaceAll(join(e), "\x01", "%")
			for i := 0; strings.Contains(s, "\x00"); i++ {
				s = strings.Replace(s, "\x00", fmt.Sprintf("{%d}", i), 1)
			}
			if !czech.MatchString(s) || strings.HasPrefix(s, "<?xml") || slices.Contains(hidden, s) {
				return
			}
			n++
			if !have[s] {
				t.Errorf("%s: chybí v jadro.json: %q", set.Position(e.Pos()), s)
			}
		}
		ast.Inspect(f, func(x ast.Node) bool {
			switch x := x.(type) {
			case *ast.CallExpr:
				return !logs.MatchString(name(x.Fun))
			case *ast.ImportSpec, *ast.Field:
				return false
			case *ast.BinaryExpr:
				if x.Op == token.ADD {
					take(x)
					return false
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					take(x)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 250 {
		t.Fatalf("našlo se jen %d hlášek", n)
	}
}

func TestSay(t *testing.T) {
	l := &Lang{Code: "x", Core: [][2]string{{"druhé zařízení: {0}", "other device: {0}"}, {"vadná nabídka", "bad offer"}, {"složka {0}: {1}", "{1} in {0}"}}}
	for in, want := range map[string]string{
		"druhé zařízení: vadná nabídka": "other device: bad offer",
		"složka A.b: vadná nabídka":     "bad offer in A.b",
		"něco jiného":                   "něco jiného",
		"":                              "",
	} {
		if got := l.Say(in); got != want {
			t.Errorf("%q: %q, čekal jsem %q", in, got, want)
		}
	}
	if (*Lang)(nil).Say("vadná nabídka") != "vadná nabídka" {
		t.Error("bez jazyka se nemá překládat")
	}
}
