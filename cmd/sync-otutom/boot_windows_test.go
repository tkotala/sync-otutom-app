package main

import (
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/node"
)

const zkSID = "S-1-5-21-1111111111-2222222222-3333333333-1001"

// Plánovač popis úlohy jen ověří (1 = TASK_VALIDATE_ONLY), nic se nezapíše.
func TestPopisUlohy(t *testing.T) {
	exe, dir := `C:\Program & Files\Sync "x"\a.exe`, `C:\Users\Žofie & <já>\App Data`
	x := taskXML(zkSID, exe, dir)
	var got struct {
		Command string `xml:"Actions>Exec>Command"`
		Args    string `xml:"Actions>Exec>Arguments"`
	}
	if err := xml.Unmarshal([]byte(strings.Replace(x, "UTF-16", "UTF-8", 1)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Command != exe || got.Args != `-sluzba hlidat -dir "`+dir+`"` {
		t.Errorf("%+v", got)
	}
	sid, err := userSID()
	if err != nil {
		t.Fatal(err)
	}
	if !sidForm.MatchString(sid) {
		t.Skip("zkoušky neběží pod běžným uživatelem")
	}
	if err := hidden("powershell", taskEnv(sid, `C:\x\a.exe`, `C:\Žofie`, 1), "-NoProfile", "-NonInteractive", "-Command", registerPS); err != nil {
		t.Error(err)
	}
}

func TestUzivatel(t *testing.T) {
	for s, ok := range map[string]bool{zkSID: true, "S-1-12-1-1-2-3-4": true, "S-1-5-18": false, "S-1-5-32-544": false, zkSID + " /ru x": false, "": false} {
		if sidForm.MatchString(s) != ok {
			t.Error(s)
		}
	}
}

// Klíč k heslům se musí dát otevřít i bez přihlášení a po vypnutí zase jen uživateli.
func TestPrebaleniKlice(t *testing.T) {
	d := t.TempDir()
	if err := node.Rewrap(d, node.MachineVault()); err != nil {
		t.Fatal("bez klíče:", err)
	}
	x, err := node.MachineVault().Seal([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(d, "hesla.klic")
	os.WriteFile(f, append([]byte{1}, x...), 0o600)
	if err := node.Rewrap(d, node.MachineVault()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	if k, err := node.MachineVault().Open(b[1:]); err != nil || string(k) != strings.Repeat("k", 32) {
		t.Fatal(err, k)
	}
}

func TestHlavni(t *testing.T) { // pomocný proces pro zkoušky níž
	switch os.Getenv("SYNC_ZK") {
	case "spi":
		time.Sleep(30 * time.Second)
	}
}

// Běžící program jde vyměnit a odložená kopie se později uklidí.
func TestVymenaZaBehu(t *testing.T) {
	d := t.TempDir()
	self, _ := os.Executable()
	to := filepath.Join(d, "a.exe")
	if err := copyFile(self, to); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(to, "-test.run", "^TestHlavni$")
	c.Env = append(os.Environ(), "SYNC_ZK=spi")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	nova := filepath.Join(d, "nova.exe")
	os.WriteFile(nova, []byte("nová verze"), 0o644)
	if err := replace(nova, to, time.Second); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(to); string(b) != "nová verze" {
		t.Error("program se nevyměnil")
	}
	c.Process.Kill()
	c.Wait()
	if err := replace(nova, to, time.Second); err != nil {
		t.Error(err)
	}
	if old, _ := filepath.Glob(to + ".stara*"); len(old) > 1 {
		t.Error("staré kopie zůstaly", old)
	}
}
