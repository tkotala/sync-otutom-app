//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/node"
)

const unit = "sync-otutom.service"

func alert(text string) { fmt.Fprintln(os.Stderr, "Sync OtuTom:", text) }

func setup(running, bool) (bool, error) { return false, nil }

// Na Linuxu běží služba bez ikony, ovládá se v prohlížeči.

func iconAlone(running) error { return errors.New("ikona u hodin je jen ve Windows") }

func bootOn(running) bool { return false }

func service(running, string, string) error {
	return errors.New("jen pro Windows, na Linuxu je -instalovat")
}

func keyVault(running, bool) node.Vault { return nil }

func systemctl(args ...string) (string, error) {
	b, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

// autostart se ptá souborů, ne systemctl: stránka si stav čte každou vteřinu.
func autostart() bool {
	_, service, err := paths()
	if err != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(filepath.Dir(service), "default.target.wants", unit))
	return err == nil
}

func setAutostart(_ running, on bool) error {
	cmd := "disable"
	if on {
		cmd = "enable"
	}
	if out, err := systemctl(cmd, unit); err != nil {
		return errors.New("nejdřív aplikaci nainstaluj příkazem -instalovat (" + out + ")")
	}
	return nil
}

func paths() (bin, service string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	conf, err := os.UserConfigDir()
	return filepath.Join(home, ".local/bin/sync-otutom"), filepath.Join(conf, "systemd/user", unit), err
}

// installApp zkopíruje program k uživateli a pustí ho jako jeho službu; správce není potřeba.
func installApp() error {
	bin, service, err := paths()
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	for _, d := range []string{filepath.Dir(bin), filepath.Dir(service)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if self != bin {
		b, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		if err := os.WriteFile(bin+".nova", b, 0o755); err != nil {
			return err
		}
		if err := os.Rename(bin+".nova", bin); err != nil { // jde i přes běžící program
			return err
		}
	}
	text := `[Unit]
Description=Sync OtuTom
After=network-online.target

[Service]
ExecStart="` + bin + `" -bez-okna -ui 28481
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`
	if err := os.WriteFile(service, []byte(text), 0o644); err != nil {
		return err
	}
	for _, a := range [][]string{{"daemon-reload"}, {"enable", unit}, {"restart", unit}} {
		if out, err := systemctl(a...); err != nil {
			return fmt.Errorf("systemctl %s: %s", a[0], out)
		}
	}
	fmt.Println("Sync OtuTom běží na pozadí. Adresu rozhraní vypíše", bin, "-rozhrani, párovací kód -kod.")
	if err := setLinger(true); err != nil {
		fmt.Println("Aby běžel i bez přihlášení, spusť jako správce: loginctl enable-linger", userName(), "("+err.Error()+")")
	} else {
		fmt.Println("Spustí se hned po zapnutí počítače, i bez přihlášení.")
	}
	return nil
}

// respawn vymění tenhle proces za nový se stejnými parametry; při úspěchu se nevrátí.
func respawn() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(self, os.Args, os.Environ())
}

// ---- výměna za novou verzi ----

// Předchozí program zůstává vedle jako „.predchozi“. Nová verze je na zkoušku, dokud nevydrží běžet; když pětkrát za sebou
// nenaběhne, vrátí se předchozí a tahle se už sama neinstaluje.
const (
	trialMax  = 5
	trialTime = 2 * time.Minute
)

type trialFile struct {
	Ver   string `json:"ver"`
	Tries int    `json:"tries"`
	Bad   bool   `json:"bad,omitempty"` // vráceno zpět
}

func trialPath(r running) string { return filepath.Join(filepath.Dir(r.file), "zkouska-verze.json") }

func readTrial(r running) (t trialFile) {
	if b, err := os.ReadFile(trialPath(r)); err == nil {
		json.Unmarshal(b, &t)
	}
	return
}

func writeTrial(r running, t trialFile) error {
	b, _ := json.Marshal(t)
	return os.WriteFile(trialPath(r), b, 0o600)
}

// trial se volá při každém startu, ještě před čímkoli, co by mohlo spadnout.
func trial(r running) error {
	t := readTrial(r)
	bin, _, err := paths()
	if self, e := os.Executable(); err != nil || e != nil || self != bin || t.Ver != version || t.Bad {
		return nil
	}
	if t.Tries++; t.Tries > trialMax {
		t.Bad = true
		if writeTrial(r, t) == nil && os.Rename(bin+".predchozi", bin) == nil {
			return fmt.Errorf("verze %s nenaběhla, vracím předchozí", version) // služba ji hned spustí
		}
		return nil
	}
	writeTrial(r, t)
	time.AfterFunc(trialTime, func() { os.Remove(trialPath(r)) })
	return nil
}

func selfUpdate() bool { return installed() }

// installNew vymění nainstalovaný program a nechá službu spustit znovu.
func (p *program) installNew(path string) error {
	bin, _, err := paths()
	if err != nil {
		return err
	}
	if !installed() {
		return errors.New("tahle kopie není nainstalovaná jako služba, novou verzi stáhni z webu")
	}
	if err := swap(p.r, bin, path); err != nil {
		return err
	}
	go func() { // až stránka dostane odpověď
		time.Sleep(time.Second)
		exec.Command("systemctl", "--user", "--no-block", "restart", unit).Run()
	}()
	return nil
}

// swap ověří, že se nový program na tomhle počítači vůbec spustí, a dá ho na místo starého.
func swap(r running, bin, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	next := bin + ".nova"
	if err := os.WriteFile(next, b, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, next, "-verze").Output()
	ver := strings.TrimSpace(string(out))
	if err != nil || ver == "" {
		os.Remove(next)
		return fmt.Errorf("nová verze se tu nespustí, zůstává dosavadní (%v)", err)
	}
	if t := readTrial(r); t.Bad && t.Ver == ver {
		os.Remove(next)
		return errors.New("tahle verze tu už jednou nenaběhla, počkám na další")
	}
	old, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	if err := errors.Join(os.WriteFile(bin+".predchozi.tmp", old, 0o755), os.Rename(bin+".predchozi.tmp", bin+".predchozi")); err != nil {
		return err
	}
	if err := writeTrial(r, trialFile{Ver: ver}); err != nil {
		return err
	}
	return os.Rename(next, bin) // jde i přes běžící program
}

func removeApp(running) error {
	bin, service, err := paths()
	if err != nil {
		return err
	}
	if out, err := systemctl("disable", "--now", unit); err != nil {
		return errors.New(out)
	}
	if err := errors.Join(os.Remove(service), os.Remove(bin)); err != nil {
		return err
	}
	systemctl("daemon-reload")
	fmt.Println("Odinstalováno. Nastavení, složky a přijaté soubory zůstaly.")
	return nil
}

// ---- běh bez přihlášení ----

func userName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

func lingerOn() bool { _, err := os.Stat("/var/lib/systemd/linger/" + userName()); return err == nil }

func setLinger(on bool) error {
	if on == lingerOn() {
		return nil
	}
	cmd := "disable-linger"
	if on {
		cmd = "enable-linger"
	}
	if out, err := exec.Command("loginctl", "--no-ask-password", cmd).CombinedOutput(); err != nil {
		return errors.New(strings.TrimSpace(string(out)))
	}
	return nil
}

func installed() bool {
	bin, _, err := paths()
	self, e := os.Executable()
	return err == nil && e == nil && self == bin && autostart()
}

// bootFile: běh bez přihlášení jsme zapnuli my. Platí pro všechny služby uživatele, cizí nastavení se proto nevypíná.
func bootFile(r running) string { return filepath.Join(filepath.Dir(r.file), "pri-startu") }

// started: starší verze při aktualizaci jen vymění program, běh bez přihlášení se proto jednou zapne tady.
// Soubor zůstává i po vypnutí, takže se sám už nevrátí.
func started(p *program) {
	if _, err := os.Stat(bootFile(p.r)); err != nil && installed() && !lingerOn() {
		p.setBoot(true)
	}
}

func (p *program) boot() *bool {
	if !installed() {
		return nil
	}
	on := lingerOn()
	return &on
}

func (p *program) setBoot(on bool) error {
	mine, _ := os.ReadFile(bootFile(p.r))
	if on == lingerOn() {
		return nil
	}
	if !on && string(mine) != "zapnuto" {
		return fmt.Errorf("běh bez přihlášení používají i jiné služby tohoto uživatele, vypnout ho jde příkazem: loginctl disable-linger %s", userName())
	}
	if err := setLinger(on); err != nil {
		return fmt.Errorf("systém to nepovolil, spusť jako správce: loginctl enable-linger %s (%w)", userName(), err)
	}
	state := "vypnuto"
	if on {
		state = "zapnuto"
	}
	return os.WriteFile(bootFile(p.r), []byte(state), 0o600)
}
