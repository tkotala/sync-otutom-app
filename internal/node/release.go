package node

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

// Předání nové verze. Kdo smí na internet, stáhne podepsaný seznam vydání a instalačky pro sebe a pro spárovaná
// zařízení se starší verzí; ta si je vezmou od něj. Instaluje se až na klepnutí. Druhé straně se nevěří nic:
// seznam platí jen s podpisem vydavatele a soubor jen s otiskem ze seznamu.

// releaseKey je veřejná polovina klíče vydání. Proměnná jen kvůli zkouškám.
var releaseKey = func() ed25519.PublicKey {
	b, _ := hex.DecodeString("da53ded892eb28b25e6bee00f79b49e345b0b751620d53410ea3e8fa3289cf1e")
	return b
}()

const (
	relChunk    = 512 << 10
	relStuck    = 20 * time.Second
	relWebRetry = 5 * time.Minute
	relForeign  = 10 * time.Minute // cizí instalačku z webu až po chvíli, zařízení si ji možná stáhne samo
	relMax      = 200 << 20
)

// relExt: druhy instalaček podle systému.
var relExt = map[string]string{"and": ".apk", "win": ".exe", "lin": "-amd64.linux", "arm": "-arm64.linux"}

func platform() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "android/arm64":
		return "and"
	case "windows/amd64":
		return "win"
	case "linux/amd64":
		return "lin"
	case "linux/arm64":
		return "arm"
	}
	return ""
}

// relPlat pro ostatní zařízení: verzi z obchodu instalačku nenabízet, má jiný podpis a nešla by nainstalovat.
func (n *Node) relPlat() string {
	if n.store {
		return ""
	}
	return platform()
}

type relFile struct {
	Path string `json:"soubor"`
	Size int64  `json:"velikost"`
	SHA  string `json:"sha256"`
}

type release struct {
	V     string             `json:"verze"`
	Files map[string]relFile `json:"soubory"`
	Sig   []byte             `json:"podpis"`
}

// signed je podepsaný text; stejný skládá web/stavba.py.
func (r *release) signed() []byte {
	s := "sync-otutom\n" + r.V + "\n"
	keys := make([]string, 0, len(r.Files))
	for k := range r.Files {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		s += fmt.Sprintf("%s %d %s\n", k, r.Files[k].Size, r.Files[k].SHA)
	}
	return []byte(s)
}

func (r *release) valid() bool {
	return r != nil && versionForm.MatchString(r.V) && ed25519.Verify(releaseKey, r.signed(), r.Sig)
}

func (r *release) file(plat string) (f relFile, ok bool) {
	f, ok = r.Files[plat]
	return f, ok && relExt[plat] != "" && f.Size > 0 && f.Size <= relMax
}

// play: tahle verze už je i v Obchodu Play. Zapisuje se až po jejím vydání tam, viz web/stavba.py.
func (r *release) play() bool {
	if r == nil {
		return false
	}
	_, ok := r.Files["play"]
	return ok
}

// peerRel je, co o vydání řeklo druhé zařízení.
type peerRel struct {
	v    string
	have []string
}

// relLoad je právě běžící stahování jedné instalačky.
type relLoad struct {
	r     *release
	plat  string
	c     *conn // nil = z webu
	done  int64
	moved time.Time
}

type relMsg struct {
	Rel  *release `json:"rel,omitempty"`
	Have []string `json:"have,omitempty"`
}

func (n *Node) relPath(v, plat string) string {
	return filepath.Join(n.dir, "instalacky", "Sync-OtuTom-"+strings.ReplaceAll(v, " ", "-")+relExt[plat])
}

func (n *Node) relList() string { return filepath.Join(n.dir, "instalacky", "vydani.json") }

// loadRelease při startu navazuje na to, co už je stažené.
func (n *Node) loadRelease() {
	if n.store {
		return
	}
	b, err := os.ReadFile(n.relList())
	if err != nil {
		return
	}
	var r *release
	if json.Unmarshal(b, &r) != nil || !r.valid() || r.V < n.version {
		r = nil
	}
	n.mu.Lock()
	n.setRelease(r)
	n.mu.Unlock()
}

// setRelease volat s n.mu. Zároveň uklidí instalačky jiných verzí.
func (n *Node) setRelease(r *release) {
	n.upd.rel, n.upd.relAt, n.upd.have = r, time.Now(), map[string]bool{}
	old, _ := filepath.Glob(filepath.Join(n.dir, "instalacky", "Sync-OtuTom-*"))
	for _, p := range old {
		keep := false
		for plat := range relExt {
			if r == nil {
				break
			}
			f, ok := r.file(plat)
			q := n.relPath(r.V, plat)
			if st, err := os.Stat(p); ok && p == q && err == nil && st.Size() == f.Size {
				n.upd.have[plat], keep = true, true
			}
			keep = keep || p == q+".part"
		}
		if !keep {
			os.Remove(p)
		}
	}
}

// adopt převezme novější vydání, ať přišlo odkudkoli.
func (n *Node) adopt(r *release) {
	if n.store || !versionForm.MatchString(n.version) || !r.valid() || r.V < n.version {
		return
	}
	n.mu.Lock()
	if n.upd.rel != nil && r.V <= n.upd.rel.V {
		n.mu.Unlock()
		return
	}
	n.setRelease(r)
	n.mu.Unlock()
	b, err := json.Marshal(r)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(n.relList()), 0o700)
	}
	if err == nil {
		err = os.WriteFile(n.relList(), b, 0o600)
	}
	if err != nil {
		n.log.Log("nová verze: seznam nejde uložit: %v", err)
	}
	n.relTellAll()
}

// relNeeds volat s n.mu: které instalačky chybějí, vlastní napřed.
func (n *Node) relNeeds() (out []string) {
	r := n.upd.rel
	if r == nil {
		return nil
	}
	add := func(plat string) {
		if _, ok := r.file(plat); ok && !n.upd.have[plat] && !slices.Contains(out, plat) {
			out = append(out, plat)
		}
	}
	if r.V > n.version && r.V > n.cfg.SkipVersion {
		add(platform())
	}
	for _, pc := range n.cfg.Peers {
		p, x := n.peers[pc.ID], n.upd.told[pc.ID]
		if pc.Ver == "" || pc.Ver >= r.V || p == nil || p.fast() == nil || x.v == r.V && slices.Contains(x.have, pc.Plat) {
			continue
		}
		add(pc.Plat)
	}
	return out
}

// relStep rozjede další stahování, pokud nějaké chybí a žádné neběží.
func (n *Node) relStep() {
	web := n.internetOK() && !n.net.Load().checking
	n.mu.Lock()
	if l := n.upd.load; l != nil {
		if l.c == nil || !l.c.closed() && time.Since(l.moved) < relStuck {
			n.mu.Unlock()
			return
		}
		n.upd.load = nil
	}
	var l *relLoad
	for _, plat := range n.relNeeds() {
		r := n.upd.rel
		for id, x := range n.upd.told {
			if p := n.peers[id]; p != nil && x.v == r.V && slices.Contains(x.have, plat) && p.fast() != nil {
				l = &relLoad{r: r, plat: plat, c: p.fast()}
				break
			}
		}
		if l == nil && web && (!n.cfg.NoWeb || n.upd.asked) && time.Since(n.upd.webTry) > relWebRetry &&
			(plat == platform() || time.Since(n.upd.relAt) > relForeign) {
			l = &relLoad{r: r, plat: plat}
			n.upd.webTry = time.Now()
		}
		if l != nil {
			break
		}
	}
	if l == nil {
		n.mu.Unlock()
		return
	}
	l.moved = time.Now()
	part := n.relPath(l.r.V, l.plat) + ".part"
	f, _ := l.r.file(l.plat)
	if st, err := os.Stat(part); err == nil && st.Size() < f.Size {
		l.done = st.Size()
	} else if err == nil {
		os.Remove(part)
	}
	n.upd.load = l
	n.mu.Unlock()
	if l.c != nil {
		n.log.Log("nová verze: beru %s ze zařízení", filepath.Base(n.relPath(l.r.V, l.plat)))
		l.c.send(wire.Msg{T: "relget", ID: l.r.V, File: l.plat, Size: l.done})
		return
	}
	go func() {
		if err := n.relWeb(l); err != nil {
			n.log.Log("nová verze: stažení se nepovedlo: %s", human(err))
			n.relEnd(l)
		}
	}()
}

func (n *Node) relEnd(l *relLoad) {
	n.mu.Lock()
	if n.upd.load == l {
		n.upd.load = nil
	}
	n.mu.Unlock()
}

// relWrite připojí další kus. Vrací true, když je soubor celý a v pořádku.
func (n *Node) relWrite(l *relLoad, b []byte) (bool, error) {
	f, _ := l.r.file(l.plat)
	if len(b) == 0 || l.done+int64(len(b)) > f.Size {
		return false, errors.New("nečekaná data")
	}
	path := n.relPath(l.r.V, l.plat)
	o, err := os.OpenFile(path+".part", os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	_, err = o.WriteAt(b, l.done)
	if e := o.Close(); err == nil {
		err = e
	}
	if err != nil {
		return false, err
	}
	n.mu.Lock()
	l.done, l.moved = l.done+int64(len(b)), time.Now()
	n.mu.Unlock()
	if l.done < f.Size {
		return false, nil
	}
	if err := checkFile(path+".part", f); err != nil {
		os.Remove(path + ".part")
		return false, err
	}
	if err := rename(path+".part", path); err != nil {
		return false, err
	}
	n.mu.Lock()
	if n.upd.rel == l.r {
		n.upd.have[l.plat] = true
	}
	n.mu.Unlock()
	n.log.Log("nová verze: %s je připravená", filepath.Base(path))
	return true, nil
}

func checkFile(path string, f relFile) error {
	r, err := os.Open(path)
	if err != nil {
		return err
	}
	defer r.Close()
	h := sha256.New()
	if k, err := io.Copy(h, r); err != nil {
		return err
	} else if k != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA {
		return errors.New("soubor nesouhlasí s otiskem vydání")
	}
	return nil
}

func (n *Node) relDone(l *relLoad) {
	n.relEnd(l)
	n.relTellAll()
	n.relStep()
}

func (n *Node) relWeb(l *relLoad) error {
	f, _ := l.r.file(l.plat)
	if !strings.HasPrefix(f.Path, "/stahnout/") || strings.Contains(f.Path, "..") {
		return errors.New("vadná adresa souboru")
	}
	ctx, cancel := context.WithTimeout(n.ctx, 30*time.Minute)
	defer cancel()
	r, err := n.webGet(ctx, strings.TrimSuffix(updateSites[0].url, "/verze.json")+f.Path, l.done)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode == http.StatusOK && l.done > 0 { // web navázat neumí
		n.mu.Lock()
		l.done = 0
		n.mu.Unlock()
	}
	n.log.Log("nová verze: stahuji %s z webu", filepath.Base(f.Path))
	stop := time.AfterFunc(time.Minute, cancel) // mrtvé spojení nesmí držet místo dalšímu pokusu
	defer stop.Stop()
	buf := make([]byte, relChunk)
	for {
		if !n.internetOK() {
			return errors.New("internet je vypnutý")
		}
		k, err := io.ReadFull(r.Body, buf)
		if k > 0 {
			stop.Reset(time.Minute)
			if all, err := n.relWrite(l, buf[:k]); err != nil {
				return err
			} else if all {
				n.relDone(l)
				return nil
			}
		}
		if err != nil {
			return err
		}
	}
}

// ---- mezi zařízeními ----

func (n *Node) relTell(c *conn) {
	n.mu.Lock()
	pc := n.peerCfg(c.p.id)
	if pc == nil || pc.Plat == "" || n.upd.rel == nil { // starší verze této zprávě nerozumí
		n.mu.Unlock()
		return
	}
	m := relMsg{Rel: n.upd.rel}
	for k := range n.upd.have {
		m.Have = append(m.Have, k)
	}
	n.mu.Unlock()
	if b, err := json.Marshal(m); err == nil {
		c.send(wire.Msg{T: "rel", Body: b})
	}
}

func (n *Node) relTellAll() {
	n.mu.Lock()
	var list []*conn
	for _, p := range n.peers {
		if c := p.fast(); c != nil {
			list = append(list, c)
		}
	}
	n.mu.Unlock()
	for _, c := range list {
		n.relTell(c)
	}
}

func (n *Node) releaseMsg(c *conn, m wire.Msg) bool {
	switch m.T {
	case "rel":
		if n.store {
			return true
		}
		var x relMsg
		if json.Unmarshal(m.Body, &x) != nil || !x.Rel.valid() {
			return true
		}
		n.mu.Lock()
		if n.upd.told == nil {
			n.upd.told = map[identity.ID]peerRel{}
		}
		n.upd.told[c.p.id] = peerRel{x.Rel.V, x.Have}
		n.mu.Unlock()
		n.adopt(x.Rel)
		n.relStep()
	case "relget":
		n.relServe(c, m)
	case "reldat":
		n.mu.Lock()
		l := n.upd.load
		mine := l != nil && l.c == c && l.r.V == m.ID && l.plat == m.File && l.done == m.Size
		n.mu.Unlock()
		if !mine {
			return true
		}
		all, err := false, error(nil)
		if m.Err != "" {
			err = errors.New(m.Err)
		} else {
			all, err = n.relWrite(l, m.Data)
		}
		switch {
		case err != nil:
			n.log.Log("nová verze: předání se nepovedlo: %v", err)
			n.mu.Lock()
			delete(n.upd.told, c.p.id) // znovu, až se zařízení ozve
			n.mu.Unlock()
			n.relEnd(l)
		case all:
			n.relDone(l)
		default:
			c.send(wire.Msg{T: "relget", ID: m.ID, File: m.File, Size: l.done})
		}
	default:
		return false
	}
	return true
}

func (n *Node) relServe(c *conn, m wire.Msg) {
	a := wire.Msg{T: "reldat", ID: m.ID, File: m.File, Size: m.Size}
	n.mu.Lock()
	r := n.upd.rel
	ok := r != nil && r.V == m.ID && n.upd.have[m.File] && c.kind != netpath.Bluetooth
	n.mu.Unlock()
	if !ok || m.Size < 0 || m.Size >= r.Files[m.File].Size {
		a.Err = "instalačka tu není"
	} else if f, err := os.Open(n.relPath(r.V, m.File)); err != nil {
		a.Err = "instalačka tu není"
	} else {
		a.Data = make([]byte, min(relChunk, r.Files[m.File].Size-m.Size))
		if _, err := f.ReadAt(a.Data, m.Size); err != nil {
			a.Data, a.Err = nil, "instalačku nejde přečíst"
		}
		f.Close()
	}
	c.send(a)
}

// Installer vrátí ověřenou instalačku novější verze pro tohle zařízení.
func (n *Node) Installer() (string, error) {
	n.mu.Lock()
	r, plat := n.upd.rel, platform()
	ok := r != nil && r.V > n.version && n.upd.have[plat]
	n.mu.Unlock()
	if !ok {
		return "", errors.New("nová verze tu ještě není stažená")
	}
	path := n.relPath(r.V, plat)
	f, _ := r.file(plat)
	if err := checkFile(path, f); err != nil {
		os.Remove(path)
		n.mu.Lock()
		delete(n.upd.have, plat)
		n.mu.Unlock()
		return "", fmt.Errorf("nová verze je poškozená, stáhne se znovu: %w", err)
	}
	n.log.Log("nová verze: spouštím instalaci %s", r.V)
	return path, nil
}
