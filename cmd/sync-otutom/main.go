// Program Sync OtuTom pro Windows a Linux.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/api"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/node"
)

var version = "vývoj"

func main() {
	if err := run(); err != nil {
		alert(err.Error())
		os.Exit(1)
	}
}

func run() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	conf, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	dir := flag.String("dir", filepath.Join(conf, "SyncOtuTom"), "složka s klíčem a nastavením")
	base := flag.String("data", filepath.Join(home, "Sync OtuTom"), "výchozí složka pro Přijaté; když se zadá, i pro Logy")
	name := flag.String("name", host, "název zařízení při prvním spuštění")
	port := flag.Int("port", 0, "port při prvním spuštění (výchozí 28480)")
	ui := flag.Int("ui", 0, "port místního rozhraní (0 = volný)")
	quiet := flag.Bool("bez-okna", false, "neotvírat prohlížeč")
	here := flag.Bool("zde", false, "neinstalovat, běžet odsud")
	showVer := flag.Bool("verze", false, "vypsat verzi")
	install := flag.Bool("instalovat", false, "Linux: nainstalovat a spouštět na pozadí")
	remove := flag.Bool("odinstalovat", false, "odebrat aplikaci, nastavení a soubory zůstanou")
	showURL := flag.Bool("rozhrani", false, "vypsat adresu rozhraní běžící aplikace")
	code := flag.Bool("kod", false, "vypsat párovací kód běžící aplikace")
	flag.Parse()
	r := running{filepath.Join(*dir, "rozhrani.url")}
	switch {
	case *showVer:
		fmt.Println(version)
		return nil
	case *showURL:
		u, err := r.url()
		if err == nil {
			fmt.Println(u)
		}
		return err
	case *code:
		return r.code()
	case *install:
		return installApp()
	case *remove:
		return removeApp(r)
	}
	if done, err := setup(r, *here || *quiet || flag.NFlag() > 0); done || err != nil {
		return err
	}
	logs := filepath.Join(home, "Downloads", "Quick Share", "Logy")
	if _, err := os.Stat(filepath.Join(home, "Stažené")); err == nil {
		logs = filepath.Join(home, "Stažené", "Quick Share", "Logy")
	}
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "data" {
			logs = filepath.Join(*base, "Logy")
		}
	})
	n, err := node.Start(node.Options{Dir: *dir, Name: *name, Port: *port, Version: version, Platform: netpath.System{},
		Received: filepath.Join(*base, "Přijaté"), LogDir: logs})
	if err != nil {
		if u, e := r.url(); e == nil && strings.Contains(err.Error(), "obsazený") && !*quiet {
			return open(u)
		}
		return err
	}
	defer n.Close()
	n.Logf("verze %s, %s/%s", version, runtime.GOOS, runtime.GOARCH)
	h := &program{quit: make(chan struct{})}
	s, err := api.Start(n, *ui, h)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := os.WriteFile(r.file, []byte(s.URL()+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(r.file)
	fmt.Println("Sync OtuTom", version, "běží. Rozhraní:", s.URL())
	if !*quiet {
		if err := open(s.URL()); err != nil {
			fmt.Println("Prohlížeč se neotevřel, otevři adresu ručně.")
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; h.Quit() }()
	tray(n, s.URL(), h)
	return nil
}

// program je běžící aplikace na počítači.
type program struct {
	once sync.Once
	quit chan struct{}
}

func (p *program) Quit()                      { p.once.Do(func() { close(p.quit) }) }
func (p *program) Autostart() bool            { return autostart() }
func (p *program) Install(path string) error  { return installNew(path) }
func (p *program) SetAutostart(on bool) error { return setAutostart(on) }

// running mluví s už běžící aplikací přes její místní rozhraní.
type running struct{ file string }

func (r running) url() (string, error) {
	b, err := os.ReadFile(r.file)
	if err != nil {
		return "", errors.New("aplikace neběží")
	}
	return strings.TrimSpace(string(b)), nil
}

func (r running) call(path string, out any) error {
	u, err := r.url()
	if err != nil {
		return err
	}
	base, token, _ := strings.Cut(u, "#")
	q, err := http.NewRequest(http.MethodPost, base+"api/"+path, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	q.Header.Set("X-Token", token)
	c := http.Client{Timeout: 5 * time.Second}
	a, err := c.Do(q)
	if err != nil {
		return errors.New("aplikace neběží")
	}
	defer a.Body.Close()
	if a.StatusCode != http.StatusOK {
		return fmt.Errorf("aplikace odmítla: %s", a.Status)
	}
	return json.NewDecoder(a.Body).Decode(out)
}

func (r running) code() error {
	var c struct{ Code string }
	if err := r.call("code", &c); err != nil {
		return err
	}
	fmt.Printf("Párovací kód: %s-%s (platí 5 minut)\n", c.Code[:3], c.Code[3:])
	return nil
}

func open(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("bez obrazovky")
		}
		return exec.Command("xdg-open", url).Start()
	}
	return errors.New("nepodporovaný systém")
}
