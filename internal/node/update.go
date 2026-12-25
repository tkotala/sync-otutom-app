package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Upozornění na novou verzi. Od spárovaných zařízení přichází samo v pozdravu, na internet se aplikace ptá
// jen na tlačítko nebo jednou denně, když si to uživatel zapne. Nic se samo nestahuje ani neinstaluje.

// updateSites: napřed vlastní web, když neodpoví, GitHub. Proměnná jen kvůli zkouškám.
var updateSites = []struct{ name, url string }{
	{"sync.otutom.com", "https://sync.otutom.com/verze.json"},
	{"GitHub", "https://api.github.com/repos/tkotala/sync-otutom-app/releases?per_page=1"},
}

const (
	updateEvery = 24 * time.Hour
	updateRetry = 2 * time.Hour
)

// Verze začíná časem sestavení, novější je proto ta větší: „2026-12-25 13.30 a271411“.
var versionForm = regexp.MustCompile(`^20\d\d-[01]\d-[0-3]\d [0-2]\d\.[0-5]\d [0-9a-f]{7}$`)

type UpdateState struct {
	Mine    string    `json:"mine"`
	New     string    `json:"new,omitempty"`  // novější verze, na kterou upozornit
	From    string    `json:"from,omitempty"` // zařízení nebo web, odkud o ní víme
	Peer    bool      `json:"peer,omitempty"`
	Auto    bool      `json:"auto"`
	Checked time.Time `json:"checked,omitzero"`
	Err     string    `json:"err,omitempty"`
}

// updateInfo je pod Node.mu.
type updateInfo struct {
	peers map[string]string // název zařízení -> verze
	web   string
	site  string
	tried time.Time
	busy  bool
	err   string
}

func (n *Node) updateState() UpdateState { // volat s n.mu
	u := UpdateState{Mine: n.version, Auto: n.cfg.CheckWeb, Checked: n.cfg.Checked, Err: n.upd.err}
	if !versionForm.MatchString(n.version) { // vývojová kopie
		return u
	}
	take := func(v, from string, peer bool) {
		if v > n.version && v > u.New && v > n.cfg.SkipVersion {
			u.New, u.From, u.Peer = v, from, peer
		}
	}
	take(n.upd.web, n.upd.site, false)
	for _, p := range n.cfg.Peers {
		take(n.upd.peers[string(p.ID)], p.Name, true)
	}
	return u
}

// peerVersion si zapamatuje verzi z pozdravu. Druhé straně se věří jen tvar, ne odkaz.
func (n *Node) peerVersion(id, v string) { // volat s n.mu
	if n.upd.peers == nil {
		n.upd.peers = map[string]string{}
	}
	if !versionForm.MatchString(v) || v[:10] > time.Now().Add(48*time.Hour).Format("2006-01-02") {
		v = ""
	}
	n.upd.peers[id] = v
}

// updateTick se jednou denně zeptá na webu, je-li to zapnuté a internet povolený.
func (n *Node) updateTick() {
	n.mu.Lock()
	due := n.cfg.CheckWeb && !n.upd.busy && time.Since(n.cfg.Checked) > updateEvery && time.Since(n.upd.tried) > updateRetry
	n.mu.Unlock()
	if due && versionForm.MatchString(n.version) && n.internetOK() && !n.net.Load().checking {
		go n.CheckUpdate()
	}
}

func (n *Node) SetCheckWeb(on bool) {
	n.mu.Lock()
	n.cfg.CheckWeb, n.upd.tried = on, time.Time{}
	n.mu.Unlock()
	n.save()
}

// SkipUpdate: na tuhle a starší verze už neupozorňovat.
func (n *Node) SkipUpdate(v string) error {
	if !versionForm.MatchString(v) {
		return errors.New("neznámá verze")
	}
	n.mu.Lock()
	n.cfg.SkipVersion = v
	n.mu.Unlock()
	n.save()
	return nil
}

// CheckUpdate se zeptá hned. Neposílá nic o zařízení, jen obyčejný dotaz na stránku.
func (n *Node) CheckUpdate() error {
	n.mu.Lock()
	if n.upd.busy {
		n.mu.Unlock()
		return nil
	}
	n.upd.busy, n.upd.tried = true, time.Now()
	n.mu.Unlock()
	var v, site string
	var err error
	if !n.internetOK() {
		err = errors.New("internet je vypnutý")
	} else {
		var errs []string
		for _, s := range updateSites {
			var e error
			if v, e = n.askVersion(s.url); e == nil {
				site = s.name
				break
			}
			errs = append(errs, s.name+": "+human(e))
		}
		if site == "" {
			err = errors.New(strings.Join(errs, "; "))
		}
	}
	n.mu.Lock()
	n.upd.busy, n.upd.err = false, ""
	if err != nil {
		n.upd.err = err.Error()
	} else {
		n.upd.web, n.upd.site, n.cfg.Checked = v, site, time.Now()
	}
	n.mu.Unlock()
	if err != nil {
		n.log.Log("nová verze: nejde zjistit: %v", err)
		return fmt.Errorf("novou verzi nejde zjistit: %w", err)
	}
	n.log.Log("nová verze: na %s je %s, tady %s", site, v, n.version)
	n.save()
	return nil
}

func (n *Node) askVersion(url string) (string, error) {
	ctx, cancel := context.WithTimeout(n.ctx, 20*time.Second)
	defer cancel()
	dial := n.dialServer(false)
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) { return dial(ctx, addr) }}}
	q, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	q.Header.Set("User-Agent", "sync-otutom")
	r, err := c.Do(q)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return "", fmt.Errorf("odpověď %d", r.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return readVersion(data)
}

// readVersion rozumí souboru verze.json z webu i seznamu vydání z GitHubu (značka v-2026-12-25-13.30-a271411).
func readVersion(data []byte) (string, error) {
	var web struct {
		V string `json:"verze"`
	}
	if json.Unmarshal(data, &web) == nil && versionForm.MatchString(web.V) {
		return web.V, nil
	}
	var git []struct {
		Tag string `json:"tag_name"`
	}
	if json.Unmarshal(data, &git) == nil && len(git) > 0 {
		if t := strings.TrimPrefix(git[0].Tag, "v-"); len(t) == 24 {
			if v := t[:10] + " " + t[11:16] + " " + t[17:]; versionForm.MatchString(v) {
				return v, nil
			}
		}
	}
	return "", errors.New("nečekaná odpověď")
}
