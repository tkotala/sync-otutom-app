package node

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

// offered je složka, kterou s námi druhé zařízení sdílí.
type offered struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	BT   bool   `json:"bt,omitempty"`
}

// folderNet spojuje jednu složku se sítí. Složka mezi dvěma zařízeními běží,
// jen když ji mají obě a obě to druhé uvádějí.
type folderNet struct {
	n  *Node
	id string
}

func (x folderNet) conn(peer string) *conn {
	n := x.n
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.peers[identity.ID(peer)]
	if p == nil || !slices.ContainsFunc(n.offers[p.id], func(o offered) bool { return o.ID == x.id }) {
		return nil
	}
	c := p.best()
	if c != nil && c.kind == netpath.Bluetooth && !n.btFolder(x.id) {
		return nil
	}
	return c
}

func (x folderNet) Up(peer string) bool { return x.conn(peer) != nil }

func (x folderNet) Send(peer string, m folder.Msg) {
	c := x.conn(peer)
	if c == nil {
		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	c.send(wire.Msg{T: "folder", Folder: x.id, Body: b})
}

// fget je vyžádaný blok, na který se čeká.
type fget struct {
	c  *conn
	ch chan []byte // nil = zařízení ho nemá
}

func (x folderNet) Block(ctx context.Context, peer string, q folder.BlockReq) ([]byte, error) {
	c := x.conn(peer)
	if c == nil {
		return nil, errors.New("zařízení není po ruce")
	}
	if c.slow != nil {
		select {
		case c.slow <- struct{}{}:
			defer func() { <-c.slow }()
		case <-c.stop:
			return nil, errors.New("spojení skončilo")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var raw [8]byte
	rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])
	g := &fget{c, make(chan []byte, 1)}
	n := x.n
	n.getMu.Lock()
	n.gets[id] = g
	n.getMu.Unlock()
	defer func() {
		n.getMu.Lock()
		delete(n.gets, id)
		n.getMu.Unlock()
	}()
	c.send(wire.Msg{T: "fget", ID: id, Folder: x.id, File: q.Path, Data: q.Key, Size: int64(q.Idx)})
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	select {
	case b := <-g.ch:
		if b == nil {
			return nil, folder.ErrStale()
		}
		return b, nil
	case <-c.stop:
		return nil, errors.New("spojení skončilo")
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return nil, errors.New("blok nepřišel")
	}
}

// gotFolderBlock vrátí false, když blok patří k přenosu jednotlivého souboru.
func (n *Node) gotFolderBlock(c *conn, id string, b []byte) bool {
	n.getMu.Lock()
	g := n.gets[id]
	n.getMu.Unlock()
	if g == nil || g.c != c {
		return false
	}
	select {
	case g.ch <- b:
	default:
	}
	return true
}

func (n *Node) folder(id string) *folder.Folder {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.folders[id]
}

// folderMsg zpracuje zprávy o složkách; false = zpráva patří jinam.
func (n *Node) folderMsg(c *conn, m wire.Msg) bool {
	switch m.T {
	case "folders":
		var list []offered
		if json.Unmarshal(m.Body, &list) != nil || len(list) > 1000 {
			return true
		}
		list = slices.DeleteFunc(list, func(o offered) bool { return !validFolderID(o.ID) || len(o.Name) > 200 })
		n.mu.Lock()
		n.offers[c.p.id] = list
		var up []*folder.Folder
		for _, o := range list {
			if f := n.folders[o.ID]; f != nil {
				up = append(up, f)
			}
		}
		n.mu.Unlock()
		for _, f := range up {
			f.PeerUp(string(c.p.id))
		}
	case "folder":
		var x folder.Msg
		if f := n.folder(m.Folder); f != nil && json.Unmarshal(m.Body, &x) == nil && x.T != "up" {
			f.Handle(string(c.p.id), x)
		}
	case "fget":
		select {
		case c.gets <- m:
		default:
			c.close("příliš mnoho požadavků")
		}
	case "ferr":
		n.gotFolderBlock(c, m.ID, nil)
	default:
		return false
	}
	return true
}

// serveLoop čte vyžádané bloky z disku; zapisuje je writeLoop, takže se čtení a odesílání překrývají.
func (c *conn) serveLoop() {
	for {
		var m wire.Msg
		select {
		case <-c.stop:
			return
		case m = <-c.gets:
		}
		var b []byte
		err := errors.New("neznámá složka")
		if f := c.n.folder(m.Folder); f != nil {
			b, err = f.Serve(string(c.p.id), folder.BlockReq{Path: m.File, Key: m.Data, Idx: int(m.Size)})
		}
		var h [12]byte
		if _, e := hex.Decode(h[:8], []byte(m.ID)); err != nil || e != nil || len(m.ID) != 16 {
			c.send(wire.Msg{T: "ferr", ID: m.ID})
			continue
		}
		binary.BigEndian.PutUint32(h[8:], uint32(m.Size))
		select {
		case <-c.stop:
			return
		case c.data <- append(h[:], b...):
		}
	}
}

func validFolderID(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 8
}

// tellFolders pošle zařízení seznam složek, které s ním sdílíme.
func (n *Node) tellFolders(c *conn) {
	list := []offered{}
	n.mu.Lock()
	for _, f := range n.cfg.Folders {
		if slices.Contains(f.Peers, string(c.p.id)) && (f.BT || c.kind != netpath.Bluetooth) {
			list = append(list, offered{f.ID, f.Name, f.BT})
		}
	}
	n.mu.Unlock()
	b, _ := json.Marshal(list)
	c.send(wire.Msg{T: "folders", Body: b})
}

func (n *Node) tellAllFolders() {
	n.mu.Lock()
	var to []*conn
	for _, p := range n.peers {
		if c := p.best(); c != nil {
			to = append(to, c)
		}
	}
	n.mu.Unlock()
	for _, c := range to {
		n.tellFolders(c)
	}
}

func (n *Node) folderDB(id string) string { return filepath.Join(n.dir, "slozky", id+".db") }

func (n *Node) openFolder(c folder.Config, reset bool) error {
	f, err := folder.Open(c, folder.Options{DB: n.folderDB(c.ID), Name: n.Name, Net: folderNet{n, c.ID}, Log: n.log.Log, Fail: n.log.Fail, Reset: reset, Hold: n.hold, Keep: n.keep,
		Changed: func() { n.pokeServers(c.ID) }, Big: n.big, Near: n.openFolders, Locks: &n.locks})
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.folders[c.ID] = f
	n.mu.Unlock()
	f.Start()
	return nil
}

func (n *Node) startFolders() {
	n.mu.Lock()
	list := slices.Clone(n.cfg.Folders)
	n.mu.Unlock()
	for _, c := range list {
		if err := n.openFolder(c, false); err != nil {
			n.log.Fail("složka %s nejde otevřít: %v", c.Name, err)
			n.mu.Lock()
			n.folderErr[c.ID] = err.Error()
			n.mu.Unlock()
		}
	}
}

func (n *Node) closeFolders() {
	n.mu.Lock()
	list := n.folders
	n.folders = map[string]*folder.Folder{}
	n.mu.Unlock()
	for _, f := range list {
		f.Close()
	}
}

// ErrOther: složku už synchronizuje jiný program; přidat ji jde jen s výslovným potvrzením.
var ErrOther = errors.New("tuhle složku už synchronizuje jiný program (Resilio nebo Syncthing). Dva programy nad stejnou složkou si mohou překážet")

func inside(p, dir string) bool { return folder.Inside(p, dir) }

func (n *Node) openFolders() []*folder.Folder {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Collect(maps.Values(n.folders))
}

func real(p string) string {
	if q, err := filepath.EvalSymlinks(p); err == nil {
		return q
	}
	return filepath.Clean(p)
}

// checkPath ověří, že se složka dá bezpečně synchronizovat.
// id = složka, které se místo hledá; sama sobě nepřekáží.
func (n *Node) checkPath(id, p string, force bool) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("vyber složku")
	}
	p = filepath.Clean(p)
	if err := os.MkdirAll(p, 0o755); err != nil {
		return "", fmt.Errorf("složku nejde vytvořit: %w", err)
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		return "", errors.New("tohle není složka")
	}
	q := real(p)
	if filepath.Dir(q) == q || q == "/storage/emulated/0" || q == "/storage/emulated" || runtime.GOOS == "android" && filepath.Dir(q) == "/storage" {
		return "", errors.New("celé úložiště synchronizovat nejde, vyber v něm složku")
	}
	if home, err := os.UserHomeDir(); err == nil && real(home) == q {
		return "", errors.New("celou domovskou složku synchronizovat nejde, vyber v ní jinou")
	}
	own := real(n.dir)
	if inside(q, own) || inside(own, q) {
		return "", errors.New("v téhle složce má aplikace vlastní data, vyber jinou")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, f := range n.cfg.Folders {
		if o := real(f.Path); f.ID != id && inside(q, o) && inside(o, q) { // jedna v druhé být smí, viz folder/near.go
			return "", fmt.Errorf("tohle místo už synchronizuje složka %s, přidej zařízení k ní", f.Name)
		}
	}
	if !force {
		for _, s := range []string{".sync", ".stfolder"} {
			for d := q; ; d = filepath.Dir(d) { // i nadřazená složka může patřit jinému programu
				if _, err := os.Lstat(filepath.Join(d, s)); err == nil {
					return "", ErrOther
				}
				if filepath.Dir(d) == d {
					break
				}
			}
		}
	}
	return p, nil
}

// checkFolder upraví nastavení od uživatele. Volat se zámkem.
func (n *Node) checkFolder(c *folder.Config) error {
	if c.Name = strings.TrimSpace(c.Name); c.Name == "" || len(c.Name) > 200 {
		return errors.New("složka potřebuje název")
	}
	if c.Mode != folder.Both && c.Mode != folder.Send && c.Mode != folder.Recv {
		return errors.New("neznámý režim")
	}
	if c.Keep < 0 || c.Keep > 3650 {
		return errors.New("v koši jde soubory držet 1 až 3650 dní")
	}
	peers := []string{}
	for _, p := range c.Peers {
		if n.peerCfg(identity.ID(p)) != nil && !slices.Contains(peers, p) {
			peers = append(peers, p)
		}
	}
	c.Peers = peers
	c.Ignore = slices.DeleteFunc(slices.Clone(c.Ignore), func(s string) bool { return strings.TrimSpace(s) == "" })
	return nil
}

// AddFolder přidá složku. Prázdné ID = nová, jinak převzetí nabídnuté od jiného zařízení.
func (n *Node) AddFolder(c folder.Config, force bool) error {
	if c.ID == "" {
		var b [8]byte
		rand.Read(b[:])
		c.ID = hex.EncodeToString(b[:])
	} else if !validFolderID(c.ID) {
		return errors.New("vadné číslo složky")
	}
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	path, err := n.checkPath("", c.Path, force)
	if err != nil {
		return err
	}
	c.Path = path
	if c.Name == "" {
		c.Name = filepath.Base(path)
	}
	n.mu.Lock()
	err = n.checkFolder(&c)
	if slices.ContainsFunc(n.cfg.Folders, func(f folder.Config) bool { return f.ID == c.ID }) {
		err = errors.New("tahle složka už tu je")
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	if err = n.openFolder(c, true); err != nil {
		return fmt.Errorf("složku nejde připravit: %w", err)
	}
	n.mu.Lock()
	n.cfg.Folders = append(n.cfg.Folders, c)
	n.mu.Unlock()
	n.log.Log("složka %s přidána: %s", c.Name, c.Path)
	n.save()
	n.tellAllFolders()
	n.folderUp(c)
	return nil
}

// folderUp: zařízení, která složku už nabízejí, jsou hned po ruce.
func (n *Node) folderUp(c folder.Config) {
	if f := n.folder(c.ID); f != nil {
		for _, p := range c.Peers {
			f.PeerUp(p)
		}
	}
}

// SetFolder změní nastavení; cesta se nemění.
func (n *Node) SetFolder(c folder.Config) error {
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	n.mu.Lock()
	i := slices.IndexFunc(n.cfg.Folders, func(f folder.Config) bool { return f.ID == c.ID })
	if i < 0 {
		n.mu.Unlock()
		return errors.New("neznámá složka")
	}
	if err := n.checkFolder(&c); err != nil {
		n.mu.Unlock()
		return err
	}
	c.Path = n.cfg.Folders[i].Path
	list := slices.Clone(n.cfg.Folders)
	list[i] = c
	n.cfg.Folders = list
	f := n.folders[c.ID]
	n.mu.Unlock()
	n.save()
	if f != nil {
		f.SetConfig(c)
	}
	n.tellAllFolders()
	return nil
}

// RemoveFolder přestane složku synchronizovat; soubory ani archiv se nemažou.
func (n *Node) RemoveFolder(id string) error {
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	n.mu.Lock()
	i := slices.IndexFunc(n.cfg.Folders, func(f folder.Config) bool { return f.ID == id })
	if i < 0 {
		n.mu.Unlock()
		return errors.New("neznámá složka")
	}
	name := n.cfg.Folders[i].Name
	n.cfg.Folders = slices.Delete(slices.Clone(n.cfg.Folders), i, i+1)
	f := n.folders[id]
	delete(n.folders, id)
	delete(n.folderErr, id)
	n.mu.Unlock()
	n.forgetServers(n.dropServers(id))
	n.save()
	n.tellAllFolders()
	if f != nil {
		f.Close()
		f.Forget()
	}
	os.Remove(n.folderDB(id)) // jen vlastní index
	n.log.Log("složka %s se už nesynchronizuje, soubory zůstaly", name)
	return nil
}

// DecideFolder odpoví na pojistku proti hromadnému smazání.
func (n *Node) DecideFolder(id string, remove bool) error {
	f := n.folder(id)
	if f == nil {
		return errors.New("neznámá složka")
	}
	return f.Decide(remove)
}

// SettleFolder provede volbu pro soubory, které tu kvůli názvu nejde převzít.
func (n *Node) SettleFolder(id, act string, paths []string) error {
	f := n.folder(id)
	if f == nil {
		return errors.New("neznámá složka")
	}
	return f.Settle(act, paths)
}

// GoneFiles ukáže, na které zmizelé soubory se složka nebo server ptá.
func (n *Node) GoneFiles(id string, server bool) (*folder.Gone, error) {
	if server {
		x := n.server(id)
		if x == nil {
			return nil, errors.New("neznámý server")
		}
		x.mu.Lock()
		s := x.s
		x.mu.Unlock()
		if s == nil {
			return nil, errors.New("není o čem rozhodovat")
		}
		return s.Gone()
	}
	f := n.folder(id)
	if f == nil {
		return nil, errors.New("neznámá složka")
	}
	return f.Gone()
}

func (n *Node) RescanFolder(id string) {
	if f := n.folder(id); f != nil {
		f.Rescan()
	}
}

type OfferState struct {
	ID   string      `json:"id"`
	Name string      `json:"name"`
	Peer identity.ID `json:"peer"`
	BT   bool        `json:"bt,omitempty"`
}

func (n *Node) folderStates() (out []folder.Status, offers []OfferState) {
	out, offers = []folder.Status{}, []OfferState{}
	n.mu.Lock()
	cfg := slices.Clone(n.cfg.Folders)
	live := make([]*folder.Folder, len(cfg))
	errs := make([]string, len(cfg))
	for i, c := range cfg {
		live[i], errs[i] = n.folders[c.ID], n.folderErr[c.ID]
	}
	for _, p := range n.cfg.Peers {
		for _, o := range n.offers[p.ID] {
			if !slices.ContainsFunc(cfg, func(c folder.Config) bool { return c.ID == o.ID }) {
				offers = append(offers, OfferState{o.ID, o.Name, p.ID, o.BT})
			}
		}
	}
	n.mu.Unlock()
	for i, f := range live { // mimo zámek, stav čte index z disku
		if f != nil {
			out = append(out, f.Status())
		} else {
			out = append(out, folder.Status{Config: cfg[i], State: folder.Failed, Err: errs[i],
				Current: []folder.Current{}, Problems: []folder.Problem{}, Remote: map[string]folder.Remote{}})
		}
	}
	return
}
