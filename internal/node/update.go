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
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
)

// Zjištění nové verze. Od spárovaných zařízení přichází samo v pozdravu, na internet se aplikace ptá několikrát
// denně, když je povolený a uživatel to nevypnul. Stažení a předání instalaček je v release.go.

// updateSites: napřed vlastní web, když neodpoví, GitHub. Proměnná jen kvůli zkouškám.
var updateSites = []struct{ name, url string }{
	{"sync.otutom.com", "https://sync.otutom.com/verze.json"},
	{"GitHub", "https://api.github.com/repos/tkotala/sync-otutom-app/releases?per_page=1"},
}

const (
	updateEvery = 6 * time.Hour
	updateRetry = 2 * time.Hour
)

// Verze začíná časem sestavení, novější je proto ta větší: „2026-12-25 13.30 a271411“.
var versionForm = regexp.MustCompile(`^20\d\d-[01]\d-[0-3]\d [0-2]\d\.[0-5]\d [0-9a-f]{7}$`)

type UpdateState struct {
	Mine    string    `json:"mine"`
	New     string    `json:"new,omitempty"`  // novější verze, na kterou upozornit
	From    string    `json:"from,omitempty"` // zařízení nebo web, odkud o ní víme
	Peer    bool      `json:"peer,omitempty"`
	Newest  string    `json:"newest,omitempty"` // nejnovější verze, o které víme, i když je to tahle
	Ready   bool      `json:"ready,omitempty"`  // instalačka je stažená a ověřená
	Loading bool      `json:"loading,omitempty"`
	Percent int       `json:"percent,omitempty"`
	Auto    bool      `json:"auto"`
	Checked time.Time `json:"checked,omitzero"`
	Err     string    `json:"err,omitempty"`
	Store   bool      `json:"store,omitempty"` // nové verze dodává obchod s aplikacemi
	Quiet   bool      `json:"quiet,omitempty"` // telefon: na úvodní obrazovce se o nové verzi nemluví, jen v Co je nového
	Dot     bool      `json:"dot,omitempty"`   // v Co je nového je něco nepřečteného
}

// updateInfo je pod Node.mu.
type updateInfo struct {
	web   string
	shop  string // nejnovější verze, která už je v Obchodu Play; jen pro verzi z obchodu
	site  string
	tried time.Time
	busy  bool
	err   string

	rel    *release // nejnovější vydání s platným podpisem
	relAt  time.Time
	have   map[string]bool // které jeho instalačky tu jsou celé
	told   map[identity.ID]peerRel
	load   *relLoad
	webTry time.Time
	newsAt time.Time
	asked  bool // uživatel klepl na Zjistit teď, stáhnout i s vypnutým hlídáním
}

func (n *Node) updateState() (u UpdateState) { // volat s n.mu
	u = UpdateState{Mine: n.version, Auto: !n.cfg.NoWeb, Checked: n.cfg.Checked, Err: n.upd.err, Store: n.store, Quiet: runtime.GOOS == "android"}
	defer func() { u.Dot = n.newsDot(u.New) }()
	if !versionForm.MatchString(n.version) { // vývojová kopie
		return u
	}
	u.Newest = n.version
	take := func(v, from string, peer bool) {
		u.Newest = max(u.Newest, v)
		if (!n.store || v == n.upd.shop) && v > n.version && v > u.New && v > n.cfg.SkipVersion {
			u.New, u.From, u.Peer = v, from, peer
		}
	}
	take(n.upd.web, n.upd.site, false)
	take(n.upd.shop, "", false)
	for _, p := range n.cfg.Peers {
		take(p.Ver, p.Name, true)
	}
	if r := n.upd.rel; r != nil {
		take(r.V, "", false)
		if u.New == r.V {
			u.Ready = n.upd.have[platform()]
			if l := n.upd.load; l != nil && l.r == r && l.plat == platform() {
				f, _ := r.file(l.plat)
				u.Loading, u.Percent = true, int(100*l.done/max(1, f.Size))
			}
		}
	}
	return u
}

// peerUpdate řekne, jak je na tom zařízení s verzí: prázdné = nevíme.
func (n *Node) peerUpdate(pc *PeerConfig, newest string) string { // volat s n.mu
	r, p, x := n.upd.rel, n.peers[pc.ID], n.upd.told[pc.ID]
	switch {
	case pc.Ver == "" || newest == "":
		return ""
	case pc.Ver >= newest:
		return "nejnovejsi"
	case r != nil && r.V == newest && x.v == r.V && slices.Contains(x.have, pc.Plat):
		return "pripravena"
	case r != nil && r.V == newest && pc.Plat != "" && n.upd.have[pc.Plat] && p != nil && p.fast() != nil:
		return "predava"
	}
	return "stara"
}

// peerVersion si zapamatuje verzi a systém z pozdravu. Druhé straně se věří jen tvar, ne odkaz.
func (n *Node) peerVersion(pc *PeerConfig, v, plat string) { // volat s n.mu
	if !versionForm.MatchString(v) || v[:10] > time.Now().Add(48*time.Hour).Format("2006-01-02") {
		v = ""
	}
	if relExt[plat] == "" {
		plat = ""
	}
	pc.Ver, pc.Plat = v, plat
}

// updateTick se zeptá na webu, je-li to zapnuté a internet povolený.
func (n *Node) updateTick() {
	n.mu.Lock()
	due := !n.cfg.NoWeb && !n.upd.busy && time.Since(n.cfg.Checked) > updateEvery && time.Since(n.upd.tried) > updateRetry
	n.mu.Unlock()
	if due && versionForm.MatchString(n.version) && n.internetOK() && !n.net.Load().checking {
		go n.checkWeb()
	}
	if !n.store {
		n.relStep()
	}
}

// Self: smí se nová verze nainstalovat sama. Umí to jen služba na Linuxu, viz internal/api/self.go.
func (n *Node) Self() bool { n.mu.Lock(); defer n.mu.Unlock(); return !n.cfg.NoSelf }

func (n *Node) SetSelf(on bool) {
	n.mu.Lock()
	n.cfg.NoSelf = !on
	n.mu.Unlock()
	n.save()
}

// Busy: právě se něco přenáší nebo porovnává.
func (n *Node) Busy() bool {
	s := n.State()
	for _, f := range s.Folders {
		if f.State == "prenasim" || f.State == "porovnavam" {
			return true
		}
	}
	for _, x := range s.Servers {
		if x.State == "prenasim" || x.State == "porovnavam" {
			return true
		}
	}
	return slices.ContainsFunc(s.Transfers, func(t TransferState) bool { return t.Active })
}

func (n *Node) SetCheckWeb(on bool) {
	n.mu.Lock()
	n.cfg.NoWeb, n.upd.tried = !on, time.Time{}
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
	n.upd.asked, n.upd.webTry = true, time.Time{}
	n.mu.Unlock()
	return n.checkWeb()
}

func (n *Node) checkWeb() error {
	n.mu.Lock()
	if n.upd.busy {
		n.mu.Unlock()
		return nil
	}
	n.upd.busy, n.upd.tried = true, time.Now()
	n.mu.Unlock()
	var v, site string
	var rel *release
	var err error
	if !n.internetOK() {
		err = errors.New("internet je vypnutý")
	} else {
		var errs []string
		sites := updateSites
		if n.store { // co už je v obchodě, říká jen podepsaný seznam na webu
			sites = sites[:1]
		}
		for _, s := range sites {
			var e error
			if v, rel, e = n.askVersion(s.url); e == nil {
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
		if n.store && rel.play() {
			n.upd.shop = v
		}
	}
	n.mu.Unlock()
	if err != nil {
		n.log.Log("nová verze: nejde zjistit: %v", err)
		return fmt.Errorf("novou verzi nejde zjistit: %w", err)
	}
	n.log.Log("nová verze: na %s je %s, tady %s", site, v, n.version)
	n.save()
	if !n.store {
		n.adopt(rel)
		n.relStep()
	}
	n.langRefresh()
	if err := n.newsRefresh(); err != nil {
		n.log.Log("novinky: nejde stáhnout: %v", err)
	}
	return nil
}

// webGet stáhne stránku stejnými cestami, jakými aplikace smí na servery; from > 0 naváže uprostřed souboru.
func (n *Node) webGet(ctx context.Context, url string, from int64) (*http.Response, error) {
	dial := n.dialServer(false)
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) { return dial(ctx, addr) }}}
	q, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	q.Header.Set("User-Agent", "sync-otutom")
	if from > 0 {
		q.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	r, err := c.Do(q)
	if err != nil {
		return nil, err
	}
	if r.StatusCode == http.StatusOK || from > 0 && r.StatusCode == http.StatusPartialContent && strings.HasPrefix(r.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", from)) {
		return r, nil
	}
	r.Body.Close()
	return nil, fmt.Errorf("odpověď %d", r.StatusCode)
}

func (n *Node) askVersion(url string) (string, *release, error) {
	ctx, cancel := context.WithTimeout(n.ctx, 20*time.Second)
	defer cancel()
	r, err := n.webGet(ctx, url, 0)
	if err != nil {
		return "", nil, err
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return "", nil, err
	}
	v, err := readVersion(data)
	var rel *release
	if json.Unmarshal(data, &rel) != nil || !rel.valid() || rel.V != v {
		rel = nil // bez podpisu se jen upozorní
	}
	return v, rel, err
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
