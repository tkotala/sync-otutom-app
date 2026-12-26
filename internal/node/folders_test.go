package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
)

func TestSlozka(t *testing.T) {
	a, b := start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	pair(t, a, b)
	connected(t, a, b)
	da, db := filepath.Join(t.TempDir(), "zkouška"), filepath.Join(t.TempDir(), "zkouška")
	os.MkdirAll(da, 0o755)
	text := strings.Repeat("obsah ", 500_000)
	os.WriteFile(filepath.Join(da, "a.txt"), []byte(text), 0o644)
	if err := a.AddFolder(folder.Config{Path: da, Peers: []string{string(b.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	until(t, "nabídka", 10*time.Second, func() bool { return len(b.State().Offers) == 1 })
	o := b.State().Offers[0]
	if o.Name != "zkouška" || o.Peer != a.ID() {
		t.Fatalf("nabídka %+v", o)
	}
	if _, err := os.Stat(filepath.Join(db, "a.txt")); err == nil {
		t.Fatal("přeneslo se bez přijetí")
	}
	if err := b.AddFolder(folder.Config{ID: o.ID, Name: o.Name, Path: db, Peers: []string{string(a.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	same := func(dir, name, want string) func() bool {
		return func() bool { x, err := os.ReadFile(filepath.Join(dir, name)); return err == nil && string(x) == want }
	}
	until(t, "a.txt u B", 20*time.Second, same(db, "a.txt", text))
	os.WriteFile(filepath.Join(db, "b.txt"), []byte("b"), 0o644)
	until(t, "b.txt u A", 20*time.Second, same(da, "b.txt", "b"))

	// Výpadek spojení, změna mezitím.
	for _, c := range a.allConns() {
		c.close("zkouška")
	}
	os.WriteFile(filepath.Join(da, "c.txt"), []byte("c"), 0o644)
	until(t, "c.txt u B", 30*time.Second, same(db, "c.txt", "c"))

	if err := a.AddFolder(folder.Config{Path: da}, false); err == nil {
		t.Fatal("stejné místo prošlo podruhé")
	}
	// Podsložka zvlášť: u B leží jinde a obě cesty běží vedle sebe.
	dc := filepath.Join(t.TempDir(), "jen uvnitř")
	if err := a.AddFolder(folder.Config{Path: filepath.Join(da, "uvnitř"), Peers: []string{string(b.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	until(t, "nabídka podsložky", 10*time.Second, func() bool { return len(b.State().Offers) == 1 })
	o = b.State().Offers[0]
	if err := b.AddFolder(folder.Config{ID: o.ID, Name: o.Name, Path: dc, Peers: []string{string(a.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(da, "uvnitř", "d.txt"), []byte("d"), 0o644)
	until(t, "d.txt oběma cestami", 30*time.Second, func() bool { return same(filepath.Join(db, "uvnitř"), "d.txt", "d")() && same(dc, "d.txt", "d")() })
	other := t.TempDir()
	os.Mkdir(filepath.Join(other, ".stfolder"), 0o755)
	if err := a.AddFolder(folder.Config{Path: other}, false); err != ErrOther {
		t.Fatalf("složka Syncthingu: %v", err)
	}

	id := a.State().Folders[0].ID
	if err := a.RemoveFolder(id); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(db, "d.txt"), []byte("d"), 0o644)
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(da, "d.txt")); err == nil || !same(da, "a.txt", text)() {
		t.Fatal("odebraná složka se dál mění")
	}
}

// Výchozí doba v koši: starší nastavení mělo 30 u každé složky, i když si ji nikdo nevybral.
func TestKeepMigration(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "nastaveni.json"), []byte(`{"name":"a","folders":[{"id":"a","keep":30},{"id":"b","keep":7}]}`), 0o600)
	c, err := loadConfig(d, Config{Keep: 0})
	if err != nil || c.Keep != 30 || c.Folders[0].Keep != 0 || c.Folders[1].Keep != 7 {
		t.Fatalf("%v %+v", err, c)
	}
	c.Keep, c.Folders[0].Keep = 10, 30 // vlastních 30 už zůstane
	if err = saveConfig(d, c); err != nil {
		t.Fatal(err)
	}
	if c, _ = loadConfig(d, Config{}); c.Keep != 10 || c.Folders[0].Keep != 30 {
		t.Fatalf("%+v", c)
	}
}
