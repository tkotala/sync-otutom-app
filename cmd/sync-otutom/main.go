// Program Sync OtuTom pro Windows a Linux.
package main

import (
	"bufio"
	"bytes"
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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/api"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/node"
)

var (
	version = "vývoj"
	silent  bool // nikdo se nedívá, žádná okna
)

// again: skončit a nechat se pustit znovu, třeba po výměně programu.
const again = 75

var errAgain = errors.New("spustit znovu")

func main() {
	switch err := run(); {
	case errors.Is(err, errAgain):
		if !silent { // jádro ve Windows pustí znovu jeho hlídač
			err := respawn()
			if err == nil {
				os.Exit(0)
			}
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(again) // službu na Linuxu pustí znovu systém
	case err != nil:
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
	access := flag.Bool("pristup", false, "povolit rozhraní z místní sítě a Tailscale; heslo se čte ze vstupu")
	showIcon := flag.Bool("ikona", false, "Windows: jen ikona u hodin k běžící aplikaci")
	core := flag.Bool("jadro", false, "Windows: jádro bez ikony a oken (spouští ho systém)")
	boot := flag.String("sluzba", "", "Windows: běh bez přihlášení (hlidat | zapnout | zapsat | zrusit)")
	user := flag.String("uzivatel", "", "k -sluzba zapsat a zrusit")
	flag.Parse()
	silent = *core
	r := running{filepath.Join(*dir, "rozhrani.url")}
	switch {
	case *boot != "":
		return service(r, *boot, *user)
	case *showIcon || *quiet && !*here && bootOn(r):
		return iconAlone(r)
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
	case *access:
		return r.access()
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
	if err := trial(r); err != nil {
		return err
	}
	n, err := node.Start(node.Options{Dir: *dir, Name: *name, Port: *port, Version: version, Platform: netpath.System{},
		Received: filepath.Join(*base, "Přijaté"), LogDir: logs, Vault: keyVault(r, *core)})
	if err != nil {
		if u, e := r.url(); e == nil && strings.Contains(err.Error(), "obsazený") && !*quiet {
			return open(u)
		}
		return err
	}
	defer n.Close()
	n.Logf("verze %s, %s/%s", version, runtime.GOOS, runtime.GOARCH)
	h := &program{r: r, core: *core, quit: make(chan struct{})}
	old := r.resumed()
	s, err := api.Resume(n, old, *ui, h)
	if err != nil {
		return err
	}
	s.Restart = func() {
		if err := os.WriteFile(r.next(), []byte(s.URL()), 0o600); err != nil {
			n.Logf("adresa rozhraní se po spuštění změní: %v", err)
		}
		go h.restart()
	}
	defer s.Close()
	if err := os.WriteFile(r.file, []byte(s.URL()+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(r.file)
	fmt.Println("Sync OtuTom", version, "běží. Rozhraní:", s.URL())
	if !*quiet && s.URL() != old { // po obnově nastavení je stránka už otevřená
		if err := open(s.URL()); err != nil {
			fmt.Println("Prohlížeč se neotevřel, otevři adresu ručně.")
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; h.Quit() }()
	started(h)
	<-h.quit
	if h.again.Load() {
		return errAgain
	}
	return nil
}

// program je běžící aplikace na počítači.
type program struct {
	r     running
	core  bool // spustil ho systém, možná ještě před přihlášením
	once  sync.Once
	quit  chan struct{}
	again atomic.Bool
}

func (p *program) Quit()                      { p.once.Do(func() { close(p.quit) }) }
func (p *program) Autostart() bool            { return autostart() }
func (p *program) Install(path string) error  { return p.installNew(path) }
func (p *program) SelfUpdate() bool           { return selfUpdate() }
func (p *program) SetAutostart(on bool) error { return setAutostart(p.r, on) }
func (p *program) Boot() *bool                { return p.boot() }
func (p *program) SetBoot(on bool) error      { return p.setBoot(on) }

// restart ukončí program tak, že ho hlídač nebo služba hned pustí znovu.
func (p *program) restart() {
	time.Sleep(time.Second) // až stránka dostane odpověď
	p.again.Store(true)
	p.Quit()
}

// running mluví s už běžící aplikací přes její místní rozhraní.
type running struct{ file string }

// next: adresa, na které má po novém spuštění pokračovat otevřená stránka. Přečte se jednou a hned zmizí.
func (r running) next() string { return r.file + ".dal" }

func (r running) resumed() string {
	st, err := os.Stat(r.next())
	if err != nil {
		return ""
	}
	b, _ := os.ReadFile(r.next())
	os.Remove(r.next())
	if time.Since(st.ModTime()) > 5*time.Minute {
		return ""
	}
	return string(b)
}

func (r running) url() (string, error) {
	b, err := os.ReadFile(r.file)
	if err != nil {
		return "", errors.New("aplikace neběží")
	}
	return strings.TrimSpace(string(b)), nil
}

func (r running) call(path string, out any) error {
	return r.ask(http.MethodPost, path, struct{}{}, out)
}

func (r running) ask(method, path string, in, out any) error {
	u, err := r.url()
	if err != nil {
		return err
	}
	base, token, _ := strings.Cut(u, "#")
	if !strings.HasPrefix(base, "http://127.0.0.1:") {
		return errors.New("aplikace neběží")
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	q, err := http.NewRequest(method, base+"api/"+path, bytes.NewReader(b))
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
		var e struct{ Error string }
		if json.NewDecoder(a.Body).Decode(&e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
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

// access zapne rozhraní pro jiná zařízení. Heslo jde vstupem, na příkazové řádce by ho viděli ostatní uživatelé.
func (r running) access() error {
	fmt.Fprintln(os.Stderr, "Zadej heslo pro přístup z jiných zařízení (aspoň 10 znaků):")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return errors.New("chybí heslo")
	}
	var a struct{ Error string }
	in := map[string]any{"password": strings.TrimRight(line, "\r\n"), "lan": true}
	if in["password"] == "" {
		return errors.New("chybí heslo")
	}
	if err := r.ask(http.MethodPost, "access", in, &a); err != nil {
		return err
	}
	var st struct{ Access struct{ URLs []string } }
	if err := r.ask(http.MethodGet, "state", nil, &st); err != nil {
		return err
	}
	fmt.Println("Rozhraní z jiných zařízení:", strings.Join(st.Access.URLs, " "))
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
