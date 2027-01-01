package main

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
)

// Ikona u hodin mluví s jádrem přes místní rozhraní. Jádro tak může běžet od zapnutí počítače, ikona se přidá až po přihlášení.

// look je to, co ikona ukazuje.
type look struct {
	ok     bool // jádro odpovídá
	text   string
	paused bool
	auto   bool
	ver    string
}

func (r running) look() look {
	var s struct {
		Autostart bool
		Limits    struct{ Paused bool }
		Update    struct{ Mine string }
		Folders   []struct {
			Name, State string
			LeftBytes   int64
			StuckCount  int
		}
		Peers []struct{ State string }
	}
	if r.ask(http.MethodGet, "state", nil, &s) != nil {
		return look{text: "neběží"}
	}
	l := look{ok: true, paused: s.Limits.Paused, auto: s.Autostart, ver: s.Update.Mine}
	left, up, ask := int64(0), 0, ""
	for _, f := range s.Folders {
		switch f.State {
		case folder.Asking:
			l.text = f.Name + ": potřebuji rozhodnutí"
		case folder.Failed:
			l.text = f.Name + ": složka není dostupná"
		}
		left += f.LeftBytes
		if f.StuckCount > 0 {
			ask = f.Name + ": potřebuji rozhodnutí"
		}
	}
	for _, p := range s.Peers {
		if p.State == "spojeno" {
			up++
		}
	}
	switch {
	case l.paused:
		l.text = "pozastaveno"
	case l.text != "":
	case left > 0:
		l.text = fmt.Sprintf("zbývá %.1f MB", float64(left)/1e6)
	case ask != "":
		l.text = ask
	case up == 0:
		l.text = "čekám na zařízení"
	default:
		l.text = fmt.Sprintf("spojeno %d z %d", up, len(s.Peers))
	}
	return l
}

func (r running) alive() bool { return r.ask(http.MethodGet, "state", nil, &struct{}{}) == nil }

// wait čeká, až jádro začne nebo přestane odpovídat.
func (r running) wait(up bool, d time.Duration) bool {
	for end := time.Now().Add(d); ; time.Sleep(200 * time.Millisecond) {
		if r.alive() == up {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

func (r running) pause(on bool) error {
	var s struct{ Limits map[string]any }
	if err := r.ask(http.MethodGet, "state", nil, &s); err != nil {
		return err
	}
	if s.Limits == nil {
		s.Limits = map[string]any{}
	}
	s.Limits["paused"] = on
	return r.ask(http.MethodPost, "limits", map[string]any{"limits": s.Limits}, &struct{}{})
}

// show otevře rozhraní; když jádro neběží, napřed ho spustí.
func (r running) show() error {
	if !r.alive() {
		if err := startCore(r); err != nil {
			return err
		}
		if !r.wait(true, 40*time.Second) {
			return errors.New("aplikace se nespustila")
		}
	}
	u, err := r.url()
	if err != nil {
		return err
	}
	return open(u)
}

// icon je běžící ikona. Ve vlastním procesu žije dál, i když jádro zrovna neběží.
type icon struct {
	r    running
	own  bool // vlastní proces, ne součást jádra
	once sync.Once
	quit chan struct{}
}

func (i *icon) close() { i.once.Do(func() { close(i.quit) }) }

// stale řekne, že jádro mezitím běží v novější verzi a ikona se má pustit znovu.
func (i *icon) stale(l look) bool {
	return i.own && l.ok && version != "vývoj" && l.ver > version
}

// end ukončí jádro i ikonu.
func (i *icon) end() {
	i.r.call("quit", &struct{}{})
	i.close()
}
