// Package mobile je vazba jádra pro Android (gomobile).
package mobile

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
	_ "time/tzdata" // Go na Androidu časová pásma systému nenajde a psalo by UTC

	"github.com/tkotala/sync-otutom-app/internal/api"
	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/node"
)

// Platform dodává Kotlin. Go na Androidu rozhraní samo přečíst nesmí.
type Platform interface {
	// Interfaces vrátí pole netpath.Iface jako JSON.
	Interfaces() string
	// Bind připne soket na síť rozhraní; vrací prázdný text, nebo chybu.
	Bind(fd int32, iface string) string
	// Seal a Unseal chrání klíč k heslům serverů v Android Keystore; null = nejde to.
	Seal(b []byte) []byte
	Unseal(b []byte) []byte
	// Storages vrátí připojená úložiště (vnitřní, SD karty, USB) jako JSON [{path,name}].
	Storages() string
}

type bridge struct{ p Platform }

func (b bridge) Interfaces() ([]netpath.Iface, error) {
	var out []netpath.Iface
	err := json.Unmarshal([]byte(b.p.Interfaces()), &out)
	return out, err
}

func (b bridge) Bind(fd uintptr, i netpath.Iface) error {
	if s := b.p.Bind(int32(fd), i.Name); s != "" {
		return errors.New(s)
	}
	return nil
}

type vault struct{ p Platform }

func (v vault) Seal(b []byte) ([]byte, error) { return some(v.p.Seal(b)) }
func (v vault) Open(b []byte) ([]byte, error) { return some(v.p.Unseal(b)) }

func some(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("úložiště klíčů systému nefunguje")
	}
	return append([]byte(nil), b...), nil
}

type App struct {
	n     *node.Node
	s     *api.Server
	again atomic.Bool
}

// Start spustí jádro. store = verze z Obchodu Play, bez vlastních aktualizací. dir je soukromá složka aplikace, base složka pro Přijaté; logy jsou vedle ní v Download/Quick Share/Logy.
func Start(dir, base, name, version, zone string, store bool, p Platform) (*App, error) {
	if l, err := time.LoadLocation(zone); err == nil {
		time.Local = l
	}
	n, err := node.Start(node.Options{Dir: dir, Name: name, Version: version, Store: store, Platform: bridge{p}, Vault: vault{p},
		Received: filepath.Join(base, "Přijaté"), LogDir: filepath.Join(filepath.Dir(base), "Download", "Quick Share", "Logy")})
	if err != nil {
		return nil, err
	}
	n.Logf("verze %s, Android", version)
	s, err := api.Start(n, 0, nil)
	if err != nil {
		n.Close()
		return nil, err
	}
	s.Places = func() (out []api.Place) {
		json.Unmarshal([]byte(p.Storages()), &out)
		return
	}
	a := &App{n: n, s: s}
	s.Restart = func() { a.again.Store(true) }
	return a, nil
}

// Again: připravila se obnova nastavení, služba má jádro zastavit a pustit znovu.
func (a *App) Again() bool { return a.again.Load() }

// Installer vrátí cestu k ověřené instalačce nové verze, jinak chybu.
func (a *App) Installer() (string, error) { return a.n.Installer() }

// Address je adresa místní stránky i s tokenem.
func (a *App) Address() string { return a.s.URL() }
func (a *App) NetworkChanged() { a.n.NetworkChanged() }

// Power: telefon se nabíjí, nebo jede na baterii.
func (a *App) Power(charging bool) { a.n.SetPower(charging) }
func (a *App) Log(text string)     { a.n.Logf("%s", text) }
func (a *App) Stop()               { a.s.Close(); a.n.Close() }

// Active: právě se něco přenáší, telefon nemá usnout.
func (a *App) Active() bool {
	s := a.n.State()
	for _, t := range s.Transfers {
		if t.Active && t.State != node.StWait {
			return true
		}
	}
	for _, f := range s.Folders {
		if f.State == folder.Moving || f.State == folder.Comparing || f.Sent > 0 {
			return true
		}
	}
	for _, x := range s.Servers {
		if x.State == folder.Moving || x.State == folder.Comparing {
			return true
		}
	}
	return false
}

// BluetoothPlan řekne rádiu, co vysílat a koho hledat (node.BTPlan jako JSON).
func (a *App) BluetoothPlan() string {
	b, _ := json.Marshal(a.n.BluetoothPlan())
	return string(b)
}

func (a *App) BluetoothErr(s string) { a.n.BluetoothErr(s) }

// Bluetooth převezme soket s proudem bajtů. Vrací prázdný text, nebo proč spojení nevzniklo.
func (a *App) Bluetooth(fd int32, dial bool) string {
	f := os.NewFile(uintptr(fd), "bluetooth")
	c, err := net.FileConn(f)
	f.Close()
	if err == nil {
		err = a.n.Bluetooth(c, dial)
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// Status je krátký text do oznámení v jazyce telefonu.
func (a *App) Status(lang string) string { return a.n.Lang(lang).Say(a.status()) }

func (a *App) status() string {
	s := a.n.State()
	up := 0
	for _, p := range s.Peers {
		if p.State == "spojeno" {
			up++
		}
	}
	for _, t := range s.Transfers {
		if t.Active && t.Rate > 0 {
			return fmt.Sprintf("Přenáším %d %% · %.1f MB/s", 100*t.Done/max(1, t.Size), float64(t.Rate)/1e6)
		}
	}
	switch {
	case len(s.Folders) == 0:
	case s.Hold == node.HoldPaused:
		return "Pozastaveno"
	case s.Hold == node.HoldPower:
		return "Složky čekají na nabíječku"
	case s.Hold == node.HoldNetwork:
		return "Složky čekají na vybranou síť"
	}
	for _, f := range s.Folders {
		switch {
		case f.State == folder.Asking:
			return f.Name + ": potřebuji rozhodnutí"
		case f.State == folder.Failed:
			return f.Name + ": složka není dostupná"
		case f.State == folder.Moving && f.Rate > 0:
			return fmt.Sprintf("%s: zbývá %.1f MB · %.1f MB/s", f.Name, float64(f.LeftBytes)/1e6, float64(f.Rate)/1e6)
		case f.State == folder.Comparing:
			return f.Name + ": porovnávám"
		case f.Sent > 0:
			return fmt.Sprintf("%s: odesílám · %.1f MB/s", f.Name, float64(f.Sent)/1e6)
		case f.StuckN > 0:
			return f.Name + ": potřebuji rozhodnutí"
		}
	}
	for _, x := range s.Servers {
		switch x.State {
		case folder.Asking:
			return x.Addr + ": potřebuji rozhodnutí"
		case folder.Moving:
			return fmt.Sprintf("%s: zbývá %.1f MB", x.Addr, float64(x.LeftBytes)/1e6)
		}
	}
	switch {
	case len(s.Peers) == 0 && len(s.Servers) > 0:
		return "Připojené servery: " + fmt.Sprint(len(s.Servers))
	case len(s.Peers) == 0:
		return "Zatím žádné spárované zařízení"
	case up == 0:
		return "Čekám na zařízení"
	}
	if s.Internet.By != "" {
		return fmt.Sprintf("Spojeno: %d z %d · internet zakázal %s", up, len(s.Peers), s.Internet.By)
	}
	return fmt.Sprintf("Spojeno: %d z %d", up, len(s.Peers))
}
