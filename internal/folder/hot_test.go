package folder

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Log, do kterého se pořád píše, se neposílá po každém zápisu, ale nakonec dorazí celý. Ze staré verze se vezmou bloky, které se nezměnily.
func TestZivySoubor(t *testing.T) {
	g := newTrio(t, func(o *Options) {
		o.hotWait, o.hotCalm = []time.Duration{0, 0, 700 * time.Millisecond}, 300*time.Millisecond
	})
	log := filepath.Join(g.dir, "A", "a.log")
	text := noise(1, 3<<20)
	put := func() {
		if err := os.WriteFile(log, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put()
	g.run()
	same := func(n string) bool { b, _ := os.ReadFile(filepath.Join(g.dir, n, "a.log")); return string(b) == text }
	g.until("první verze", g.all(same))
	g.f["B"].recv.Store(0)
	for range 60 {
		text += "řádek\n"
		put()
		time.Sleep(50 * time.Millisecond)
	}
	g.until("poslední verze", g.all(same))
	old := 0
	filepath.WalkDir(filepath.Join(g.dir, "B", ctlDir, "archiv"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			old++
		}
		return nil
	})
	if old == 0 || old > 12 {
		t.Errorf("v koši je %d verzí po 60 zápisech", old)
	}
	if n := g.f["B"].recv.Load(); n > int64(old+1)<<20 {
		t.Errorf("ze sítě přišlo %d B, změnil se jen konec souboru", n)
	}
	g.until("nic nečeká", func() bool { return g.f["A"].Status().Busy == 0 })
}

// Když novou verzi živého souboru pošle druhá strana, místní se porovná hned a nic se neztratí.
func TestZivyKonflikt(t *testing.T) {
	g := newTrio(t, func(o *Options) { o.hotWait, o.hotCalm = []time.Duration{0, time.Hour}, time.Hour })
	os.WriteFile(filepath.Join(g.dir, "A", "a.txt"), []byte("první"), 0o644)
	g.run()
	read := func(n string) string { b, _ := os.ReadFile(filepath.Join(g.dir, n, "a.txt")); return string(b) }
	g.until("první verze", g.all(func(n string) bool { return read(n) == "první" }))
	os.WriteFile(filepath.Join(g.dir, "A", "a.txt"), []byte("místní"), 0o644)
	g.until("odložená změna", func() bool { return g.f["A"].Status().Busy == 1 })
	os.WriteFile(filepath.Join(g.dir, "B", "a.txt"), []byte("odjinud"), 0o644)
	g.until("obě verze všude", g.all(func(n string) bool {
		all := read(n)
		l, _ := filepath.Glob(filepath.Join(g.dir, n, "a (konflikt*"))
		for _, p := range l {
			b, _ := os.ReadFile(p)
			all += string(b)
		}
		return strings.Contains(all, "místní") && strings.Contains(all, "odjinud")
	}))
}

func TestPripona(t *testing.T) {
	for p, want := range map[string]string{"a/.nomedia": "", "a.b/c": "", "a/b.txt": ".txt", "a/.x.txt": ".txt", "a": ""} {
		if got := extOf(p); got != want {
			t.Errorf("%s: %q", p, got)
		}
	}
}

// Soubor „nul“ z telefonu ve Windows být nemůže: říct to jednou, nic kvůli němu nestahovat a ostatní soubory dokončit.
func TestNazevNul(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("jen ve Windows")
	}
	g := newRig(t, nil)
	g.f["B"].Start()
	g.until("připraveno", func() bool { return g.f["B"].ready.Load() })
	g.f["B"].Handle("A", Msg{T: "idx", Replica: "telefon", Upto: 2, Max: 2, Entries: []Entry{
		{Path: "nul", Size: 3, Blocks: bytes.Repeat([]byte{1}, 32), V: Version{"telefon": 1}},
		{Path: "složka", Dir: true, V: Version{"telefon": 2}},
	}})
	g.until("hlášení", func() bool {
		s := g.f["B"].Status()
		return s.Count == 1 && len(s.Problems) == 1 && s.Problems[0].Path == "nul"
	})
	why := g.f["B"].Status().Problems[0].Why
	g.f["B"].Rescan()
	time.Sleep(time.Second)
	if s := g.f["B"].Status(); s.Count != 1 || s.Problems[0].Why != why {
		t.Fatalf("hlášení se mění: %q → %+v", why, s.Problems)
	}
	if n := g.net["B"].moved.Load(); n != 0 {
		t.Fatalf("zbytečně staženo %d B", n)
	}
}
