package node

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
)

const zHeslo = "dlouhé heslo k záloze"

// restore přehraje zálohu do čisté instalace v dir a spustí ji znovu.
func restore(t *testing.T, dir string, data []byte) *Node {
	t.Helper()
	n, err := Start(Options{Dir: filepath.Join(dir, "cfg"), Name: "Nový", Received: filepath.Join(dir, "in"), LogDir: filepath.Join(dir, "log"), Port: -1, Platform: fakePlatform{}, NoMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	err = n.StageRestore(data, zHeslo)
	n.Close()
	if err != nil {
		t.Fatal(err)
	}
	return start(t, dir, "Nový")
}

func has(p, want string) func() bool {
	return func() bool { b, err := os.ReadFile(p); return err == nil && string(b) == want }
}

// spolecna: A a B mají společnou složku se soubory a.txt a b.txt.
func spolecna(t *testing.T) (a, b *Node, da, db string) {
	a, b = start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	pair(t, b, a) // A se připojuje, aby adresu B měl v záloze
	da, db = filepath.Join(t.TempDir(), "S"), filepath.Join(t.TempDir(), "S")
	os.MkdirAll(da, 0o755)
	os.WriteFile(filepath.Join(da, "a.txt"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(da, "b.txt"), []byte("b"), 0o644)
	if err := a.AddFolder(folder.Config{Path: da, Peers: []string{string(b.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	until(t, "nabídka", 10*time.Second, func() bool { return len(b.State().Offers) == 1 })
	if err := b.AddFolder(folder.Config{ID: b.State().Offers[0].ID, Name: "S", Path: db, Peers: []string{string(a.ID())}}, false); err != nil {
		t.Fatal(err)
	}
	until(t, "soubory u B", 20*time.Second, func() bool { return has(filepath.Join(db, "a.txt"), "a")() && has(filepath.Join(db, "b.txt"), "b")() })
	return
}

func backupOf(t *testing.T, n *Node) []byte {
	t.Helper()
	data, lost, err := n.Backup(zHeslo)
	if err != nil || len(lost) > 0 {
		t.Fatal(lost, err)
	}
	return data
}

func TestZalohaSoubor(t *testing.T) {
	t.Parallel()
	n := start(t, t.TempDir(), "A")
	if _, _, err := n.Backup("krátké"); err == nil {
		t.Fatal("krátké heslo prošlo")
	}
	data := backupOf(t, n)
	if i, err := n.ReadBackup(data, zHeslo); err != nil || !i.Same || i.Name != "A" {
		t.Fatal(i, err)
	}
	if err := n.StageRestore(data, zHeslo+"x"); err != errBackup {
		t.Fatal("špatné heslo:", err)
	}
	for _, at := range []int{len(backupMagic), backupHead, backupHead + 12, len(data) - 1} {
		bad := bytes.Clone(data)
		bad[at] ^= 1
		if _, err := n.ReadBackup(bad, zHeslo); err != errBackup {
			t.Fatalf("změněný bajt %d: %v", at, err)
		}
	}
	for _, l := range []int{0, 5, backupHead + 20, len(data) - 1} {
		if _, err := n.ReadBackup(data[:l], zHeslo); err == nil {
			t.Fatalf("uříznuto na %d prošlo", l)
		}
	}
	if exists(filepath.Join(n.dir, "obnova")) {
		t.Fatal("neplatná záloha něco připravila")
	}
	p, _, err := n.SaveBackup(zHeslo)
	if err != nil || filepath.Dir(p) != n.State().Backup.Dir || n.State().Backup.At.IsZero() {
		t.Fatal(p, err)
	}
}

// Stejný telefon po odinstalaci: soubory i značka zůstaly, jeden soubor mezitím zmizel. Nikde se nesmí nic smazat.
func TestObnovaNicNesmaze(t *testing.T) {
	t.Parallel()
	a, b, da, db := spolecna(t)
	id, data := a.ID(), backupOf(t, a)
	a.Close()
	os.Remove(filepath.Join(da, "a.txt"))
	os.WriteFile(filepath.Join(db, "c.txt"), []byte("c"), 0o644)
	n := restore(t, t.TempDir(), data)
	if n.ID() != id || n.Name() != "A" {
		t.Fatal("není to totéž zařízení")
	}
	connected(t, n, b)
	until(t, "soubory zpět u A", 25*time.Second, func() bool { return has(filepath.Join(da, "a.txt"), "a")() && has(filepath.Join(da, "c.txt"), "c")() })
	if !has(filepath.Join(db, "a.txt"), "a")() || !has(filepath.Join(db, "b.txt"), "b")() {
		t.Fatal("u B něco zmizelo")
	}
	until(t, "složka má místo", 10*time.Second, func() bool { return len(n.State().Unplaced) == 0 })
}

// Jiný počítač: cesta neexistuje. Složka čeká, nic nezakládá, po potvrzení místa se stáhne.
func TestObnovaBezMista(t *testing.T) {
	t.Parallel()
	a, b, da, db := spolecna(t)
	data := backupOf(t, a)
	a.Close()
	if err := os.Rename(da, da+"-jinde"); err != nil {
		t.Fatal(err)
	}
	n := restore(t, t.TempDir(), data)
	connected(t, n, b)
	time.Sleep(4 * time.Second) // přes jedno kolo monitoru
	s := n.State()
	if len(s.Unplaced) != 1 || s.Folders[0].State != folder.Failed || exists(da) {
		t.Fatalf("složka nečeká: %v %v", s.Unplaced, s.Folders[0].State)
	}
	if !has(filepath.Join(db, "a.txt"), "a")() {
		t.Fatal("u B něco zmizelo")
	}
	here := filepath.Join(t.TempDir(), "Nové místo")
	if err := n.PlaceFolder(s.Unplaced[0], here, false); err != nil {
		t.Fatal(err)
	}
	until(t, "stažení", 25*time.Second, func() bool {
		return has(filepath.Join(here, "a.txt"), "a")() && has(filepath.Join(here, "b.txt"), "b")()
	})
	if s = n.State(); len(s.Unplaced) != 0 || s.Folders[0].Path != here {
		t.Fatalf("po umístění: %v %s", s.Unplaced, s.Folders[0].Path)
	}
	if err := n.PlaceFolder(s.Folders[0].ID, here+"2", false); err == nil {
		t.Fatal("umístěnou složku šlo přesunout")
	}
}

// Starý telefon běží dál se stejným klíčem: druhá strana drží obnovený, starý odmítne.
func TestObnovaDvaStejne(t *testing.T) {
	t.Parallel()
	a, b := start(t, t.TempDir(), "A"), start(t, t.TempDir(), "B")
	pair(t, b, a) // A se připojuje, aby adresu B měl v záloze
	data := backupOf(t, a)
	future := time.Now().Add(1000 * time.Hour).UnixMicro() // dřívější obnova měla hodiny napřed
	b.mu.Lock()
	b.cfg.Peers[0].Gen = future
	b.mu.Unlock()
	n := restore(t, t.TempDir(), data)
	up := func() bool {
		return isUp(n) && !isUp(a) && len(b.allConns()) > 0
	}
	until(t, "obnovené zařízení převzalo spojení", 40*time.Second, up)
	b.mu.Lock()
	gen := b.cfg.Peers[0].Gen
	b.mu.Unlock()
	if gen != future+1 {
		t.Fatal("pořadí obnovy", gen)
	}
	a.NetworkChanged()
	until(t, "stará kopie odmítnutá", 40*time.Second, func() bool { return strings.Contains(a.State().Peers[0].Why, errReplaced.Error()) })
	if !up() {
		t.Fatal("stará kopie vytlačila obnovenou")
	}
}

// Hesla po obnově platí a čitelná nejsou ani v záloze, ani v novém nastavení.
func TestObnovaHesla(t *testing.T) {
	t.Parallel()
	const pass = "tajne-Heslo-123"
	a := start(t, t.TempDir(), "A")
	sc := ServerConfig{ID: "0011223344556677", Folder: "0011223344556678", Type: "sftp", Addr: "nas:22", User: "tom", Paused: true}
	sc.Secret, _ = a.seal([]byte(`{"pass":"`+pass+`"}`), sc.bind())
	fc := FarConfig{ID: "far1", Name: "NAS", Addr: "nas:28482"}
	fc.Pass, _ = a.seal([]byte(pass), farBind(fc.Addr))
	a.mu.Lock()
	a.cfg.Servers, a.cfg.Far = []ServerConfig{sc}, []FarConfig{fc}
	a.mu.Unlock()
	data := backupOf(t, a)
	dir := t.TempDir()
	n := restore(t, dir, data)
	c := n.snapshot()
	r, _, err := n.remoteConfig(c.Servers[0])
	if err != nil || r.Pass != pass {
		t.Fatal("heslo serveru", err)
	}
	if p, err := n.unseal(c.Far[0].Pass, farBind(fc.Addr)); err != nil || string(p) != pass {
		t.Fatal("heslo zařízení", err)
	}
	cfg, _ := os.ReadFile(filepath.Join(dir, "cfg", "nastaveni.json"))
	if bytes.Contains(cfg, []byte("tajne")) || bytes.Contains(data, []byte("tajne")) || len(cfg) == 0 {
		t.Fatal("heslo je vidět")
	}
}

// Pád po kterémkoli kroku: další start obnovu dokončí a dosavadní nastavení zůstane stranou celé.
func TestObnovaPad(t *testing.T) {
	t.Parallel()
	steps := [][2]string{{"slozky", "pred-obnovou/T/slozky"}, {"servery", "pred-obnovou/T/servery"}, {"klic.pem", "pred-obnovou/T/klic.pem"}, {"obnova/klic.pem", "klic.pem"},
		{"nastaveni.json", "pred-obnovou/T/nastaveni.json"}, {"obnova/nastaveni.json", "nastaveni.json"}}
	for done := -1; done <= len(steps); done++ {
		dir := t.TempDir()
		at := func(p string) string { return filepath.Join(dir, filepath.FromSlash(p)) }
		for p, v := range map[string]string{"klic.pem": "starý", "nastaveni.json": "starý", "slozky/x.db": "starý", "servery/y.db": "starý", "obnova/klic.pem": "nový", "obnova/nastaveni.json": "nový", "obnova/hotovo": "T"} {
			os.MkdirAll(filepath.Dir(at(p)), 0o700)
			os.WriteFile(at(p), []byte(v), 0o600)
		}
		if done < 0 { // příprava nedoběhla: nic se nesmí změnit
			os.Remove(at("obnova/hotovo"))
		}
		os.MkdirAll(at("pred-obnovou/T"), 0o700)
		for _, s := range steps[:max(0, done)] {
			if err := os.Rename(at(s[0]), at(s[1])); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := applyRestore(dir); err != nil {
				t.Fatal(done, err)
			}
		}
		want := map[string]string{"klic.pem": "nový", "nastaveni.json": "nový", "pred-obnovou/T/klic.pem": "starý", "pred-obnovou/T/nastaveni.json": "starý", "pred-obnovou/T/slozky/x.db": "starý", "pred-obnovou/T/servery/y.db": "starý"}
		if done < 0 {
			want = map[string]string{"klic.pem": "starý", "nastaveni.json": "starý", "slozky/x.db": "starý"}
		}
		for p, v := range want {
			if !has(at(p), v)() {
				t.Fatalf("po %d krocích nesedí %s", done, p)
			}
		}
		if done >= 0 && (exists(at("slozky")) || exists(at("obnova"))) {
			t.Fatal("zbylo po obnově", done)
		}
	}
}
