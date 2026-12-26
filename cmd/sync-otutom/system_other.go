//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/node"
)

const unit = "sync-otutom.service"

func alert(text string) { fmt.Fprintln(os.Stderr, "Sync OtuTom:", text) }

func setup(running, bool) (bool, error) { return false, nil }

func tray(_ *node.Node, _ string, p *program) { <-p.quit }

func systemctl(args ...string) (string, error) {
	b, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

func autostart() bool { s, _ := systemctl("is-enabled", unit); return s == "enabled" }

func setAutostart(on bool) error {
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
	if out, _ := exec.Command("loginctl", "show-user", fmt.Sprint(os.Getuid()), "-p", "Linger", "--value").Output(); strings.TrimSpace(string(out)) != "yes" {
		fmt.Println("Aby běžel i bez přihlášení, spusť: loginctl enable-linger")
	}
	return nil
}

// installNew vymění nainstalovaný program a nechá službu spustit znovu.
func installNew(path string) error {
	bin, _, err := paths()
	if err != nil {
		return err
	}
	if self, err := os.Executable(); err != nil || self != bin || !autostart() {
		return errors.New("tahle kopie není nainstalovaná jako služba, novou verzi stáhni z webu")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(bin+".nova", b, 0o755); err != nil {
		return err
	}
	if err := os.Rename(bin+".nova", bin); err != nil { // jde i přes běžící program
		return err
	}
	go func() { // až stránka dostane odpověď
		time.Sleep(time.Second)
		exec.Command("systemctl", "--user", "--no-block", "restart", unit).Run()
	}()
	return nil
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
