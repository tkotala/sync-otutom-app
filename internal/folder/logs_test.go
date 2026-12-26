package folder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJeLog(t *testing.T) {
	for p, want := range map[string]bool{"Logy/a.txt": true, "x/LOGS/y/a": true, "Log/a": true, "Logy": false, "logy.txt": false,
		"Katalog/a": false, ".git/logs/HEAD": false, "Logy/.x/a": false, "a/b.log": false} {
		if isLog(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

func trash(dir string) (out []string) {
	filepath.WalkDir(filepath.Join(dir, ctlDir, "archiv"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return
}

// Logy odcházejí společně a zřídka, ostatní soubory hned. Přepsaná podoba nejde do koše, smazaná ano.
func TestLogySpolecne(t *testing.T) {
	g := newTrio(t, func(o *Options) { o.logEvery = time.Hour })
	put := func(p, s string) {
		p = filepath.Join(g.dir, "A", filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	has := func(p, s string) func(string) bool {
		return func(n string) bool {
			b, _ := os.ReadFile(filepath.Join(g.dir, n, filepath.FromSlash(p)))
			return string(b) == s
		}
	}
	put("Logy/App/a.log.txt", "jedna\n")
	put("Zprávy/a.txt", "jedna\n")
	g.run()
	g.until("první podoba", g.all(has("Logy/App/a.log.txt", "jedna\n")))
	f := g.f["A"]
	f.mu.Lock()
	f.logOpen = time.Now().Add(-2 * logWindow) // okno je zavřené
	f.mu.Unlock()
	put("Logy/App/a.log.txt", "jedna\ndvě\n")
	put("Logy/App/b.log.txt", "nový\n")
	put("Zprávy/a.txt", "jedna\ndvě\n")
	g.until("běžný soubor hned", g.all(has("Zprávy/a.txt", "jedna\ndvě\n")))
	g.until("logy čekají", func() bool { return f.Status().Logs == 2 })
	if !has("Logy/App/a.log.txt", "jedna\n")("B") {
		t.Fatal("log odešel hned")
	}
	f.SendLogs()
	g.until("logy po vyžádání", func() bool {
		return g.all(has("Logy/App/a.log.txt", "jedna\ndvě\n"))() && g.all(has("Logy/App/b.log.txt", "nový\n"))()
	})
	g.until("nic nečeká", func() bool { return f.Status().Logs == 0 })
	g.until("v koši jen běžný soubor", func() bool {
		l := trash(filepath.Join(g.dir, "B"))
		return len(l) == 1 && strings.Contains(l[0], "Zprávy")
	})
	os.Remove(filepath.Join(g.dir, "A", "Logy", "App", "b.log.txt"))
	f.queueScan("Logy/App/b.log.txt")
	g.until("smazaný log je v koši", func() bool { return len(trash(filepath.Join(g.dir, "B"))) == 2 })
}

// Odložené logy odejdou samy, když uplyne doba.
func TestLogySamy(t *testing.T) {
	g := newTrio(t, func(o *Options) { o.logEvery = 1500 * time.Millisecond })
	p := filepath.Join(g.dir, "A", "Logy", "a.txt")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, nil, 0o644)
	g.run()
	text := ""
	for range 60 {
		text += "řádek\n"
		os.WriteFile(p, []byte(text), 0o644)
		time.Sleep(50 * time.Millisecond)
	}
	g.until("poslední podoba", g.all(func(n string) bool {
		b, _ := os.ReadFile(filepath.Join(g.dir, n, "Logy", "a.txt"))
		return string(b) == text
	}))
}

// Úklid koše: logy po třech dnech, ostatní podle nastavení.
func TestKosLogu(t *testing.T) {
	g := newRig(t, nil)
	f := g.f["A"]
	r, err := f.open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	at := func(days int, p string) string {
		q := filepath.Join(g.dir, "A", ctlDir, "archiv", time.Now().AddDate(0, 0, -days).Format("2006-01-02"), filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(q), 0o755)
		os.WriteFile(q, []byte("x"), 0o644)
		return q
	}
	stay := []string{at(1, "Logy/a.txt"), at(6, "a.txt"), at(6, "Katalog/a.txt")}
	gone := []string{at(6, "Logy/a.txt"), at(6, "_/x/logs/a.txt")}
	f.cleanup(r)
	for _, p := range stay {
		if _, err := os.Stat(p); err != nil {
			t.Error("chybí", p)
		}
	}
	for _, p := range gone {
		if _, err := os.Stat(p); err == nil {
			t.Error("zůstal", p)
		}
	}
}
