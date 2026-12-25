package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
)

func TestOmezeni(t *testing.T) {
	a, b := start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	pair(t, a, b)
	connected(t, a, b)
	da, db := filepath.Join(t.TempDir(), "zkouška"), filepath.Join(t.TempDir(), "zkouška")
	os.MkdirAll(da, 0o755)
	if err := a.AddFolder(folder.Config{Path: da, Peers: []string{string(b.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	until(t, "nabídka", 10*time.Second, func() bool { return len(b.State().Offers) == 1 })
	o := b.State().Offers[0]
	if err := b.AddFolder(folder.Config{ID: o.ID, Name: o.Name, Path: db, Peers: []string{string(a.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	has := func(name string) func() bool {
		return func() bool { _, err := os.Stat(filepath.Join(db, name)); return err == nil }
	}
	write := func(name string) { os.WriteFile(filepath.Join(da, name), []byte(name), 0o644) }
	write("0")
	until(t, "první soubor", 20*time.Second, has("0"))

	// Nedosažitelná síť, baterie a pauza u příjemce: nic nedorazí, po uvolnění dorazí samo.
	for i, c := range []struct {
		why       string
		stop, run func()
	}{
		{HoldPaused, func() { b.SetLimits(Limits{Paused: true}) }, func() { b.SetLimits(Limits{}) }},
		{HoldPower, func() { b.SetLimits(Limits{Charging: true}); b.SetPower(false) }, func() { b.SetPower(true) }},
		{HoldNetwork, func() { b.SetLimits(Limits{Networks: []string{"203.0.113.0/24"}}) }, func() { b.SetLimits(Limits{}) }},
	} {
		c.stop()
		if s := b.State(); s.Hold != c.why || s.Folders[0].Hold != c.why {
			t.Fatalf("%s: stav %q, složka %q", c.why, s.Hold, s.Folders[0].Hold)
		}
		name := string(rune('1' + i))
		write(name)
		time.Sleep(2 * time.Second)
		if has(name)() {
			t.Fatalf("%s: soubor dorazil", c.why)
		}
		c.run()
		until(t, c.why+": pokračování", 20*time.Second, has(name))
	}
	if b.SetLimits(Limits{Networks: []string{"doma"}}) == nil {
		t.Fatal("neplatná síť prošla")
	}
}
