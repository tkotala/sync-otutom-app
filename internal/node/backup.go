package node

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"golang.org/x/crypto/argon2"
)

// Záloha a obnova nastavení. Návrh a důvody: docs/ZALOHA.md.

const (
	backupMagic = "SOTZALOHA1" // číslo na konci určuje i sílu odvození klíče z hesla
	backupHead  = len(backupMagic) + 16
	backupMax   = 4 << 20
	backupPass  = 10
	backupExt   = ".sotzaloha"
)

var (
	errBackup   = errors.New("heslo nesouhlasí, nebo je soubor poškozený")
	errReplaced = errors.New("tohle zařízení bylo ze zálohy obnoveno jinde")
)

type backup struct {
	At      time.Time         `json:"at"`
	OS      string            `json:"os"`
	Version string            `json:"version"`
	Key     []byte            `json:"key"` // klic.pem
	Config  Config            `json:"config"`
	Servers map[string][]byte `json:"servers,omitempty"` // číslo serveru -> secret jako JSON
	Far     map[string][]byte `json:"far,omitempty"`     // číslo ovládaného zařízení -> heslo
}

type BackupState struct {
	At  time.Time `json:"at,omitzero"`
	Dir string    `json:"dir"`
}

type BackupFolder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// BackupInfo ukáže, co záloha přinese a co nahradí.
type BackupInfo struct {
	At      time.Time      `json:"at"`
	Name    string         `json:"name"`
	Short   string         `json:"short"`
	Same    bool           `json:"same"` // záloha tohohle zařízení
	Peers   []string       `json:"peers"`
	Folders []BackupFolder `json:"folders"`
	Servers []string       `json:"servers"`
	Far     []string       `json:"far"`
	Now     struct {
		Peers   int `json:"peers"`
		Folders int `json:"folders"`
		Servers int `json:"servers"`
	} `json:"now"`
}

func backupKey(pass string, salt []byte) []byte {
	return argon2.IDKey([]byte(pass), salt, 3, 64<<10, 2, 32)
}

// Backup vrátí zaheslovaný soubor. lost = servery a zařízení, jejichž heslo tu nejde přečíst; v záloze jsou bez něj.
func (n *Node) Backup(pass string) (data []byte, lost []string, err error) {
	if l := utf8.RuneCountInString(pass); l < backupPass {
		return nil, nil, fmt.Errorf("heslo musí mít aspoň %d znaků", backupPass)
	} else if l > 200 {
		return nil, nil, errors.New("heslo je moc dlouhé")
	}
	b := backup{At: time.Now().UTC(), OS: runtime.GOOS, Version: n.version, Config: n.snapshot(), Servers: map[string][]byte{}, Far: map[string][]byte{}}
	if b.Key, err = os.ReadFile(filepath.Join(n.dir, "klic.pem")); err != nil {
		return nil, nil, err
	}
	c := &b.Config
	c.Checked, c.SkipVersion, c.News, c.NewsSeen, c.VersionSeen, c.Bans, c.Finished, c.GenNew = time.Time{}, "", nil, "", "", nil, nil, false
	c.Servers, c.Far = slices.Clone(c.Servers), slices.Clone(c.Far)
	for i := range c.Servers {
		x := &c.Servers[i]
		if len(x.Secret) > 0 {
			if p, err := n.unseal(x.Secret, x.bind()); err == nil {
				b.Servers[x.ID] = p
			} else {
				lost = append(lost, x.title())
			}
		}
		x.Secret = nil
	}
	for i := range c.Far {
		x := &c.Far[i]
		if p, err := n.unseal(x.Pass, farBind(x.Addr)); err == nil {
			b.Far[x.ID] = p
		} else {
			lost = append(lost, x.Name)
		}
		x.Pass, x.Key = nil, nil
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	if err = errors.Join(json.NewEncoder(w).Encode(b), w.Close()); err != nil {
		return nil, nil, err
	}
	head := make([]byte, backupHead)
	copy(head, backupMagic)
	rand.Read(head[len(backupMagic):])
	nonce := make([]byte, 12)
	rand.Read(nonce)
	out := append(slices.Clone(head), nonce...)
	out = aead(backupKey(pass, head[len(backupMagic):])).Seal(out, nonce, z.Bytes(), head)
	if len(out) > backupMax {
		return nil, nil, errors.New("záloha je moc velká")
	}
	return out, lost, nil
}

func openBackup(data []byte, pass string) (*backup, *identity.Identity, error) {
	if len(data) > backupMax || len(data) < backupHead+12+16 || !bytes.HasPrefix(data, []byte(backupMagic)) {
		return nil, nil, errors.New("tohle není záloha nastavení Sync OtuTom, nebo je z novější verze")
	}
	head, nonce := data[:backupHead], data[backupHead:backupHead+12]
	z, err := aead(backupKey(pass, head[len(backupMagic):])).Open(nil, nonce, data[backupHead+12:], head)
	if err != nil {
		return nil, nil, errBackup
	}
	r, err := gzip.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, nil, errBackup
	}
	b := &backup{}
	if err = json.NewDecoder(io.LimitReader(r, 64<<20)).Decode(b); err != nil {
		return nil, nil, errBackup
	}
	id, err := identity.FromPEM(b.Key)
	if err != nil {
		return nil, nil, errBackup
	}
	// Čísla tvoří názvy souborů; ze zálohy se berou, jen když vypadají, jak mají.
	for _, f := range b.Config.Folders {
		if !validFolderID(f.ID) {
			return nil, nil, errBackup
		}
	}
	for _, s := range b.Config.Servers {
		if !validFolderID(s.ID) || !validFolderID(s.Folder) {
			return nil, nil, errBackup
		}
	}
	for _, p := range b.Config.Peers {
		if _, err := identity.Parse(string(p.ID)); err != nil {
			return nil, nil, errBackup
		}
	}
	return b, id, nil
}

// ReadBackup záloze jen přečte obsah, nic nemění.
func (n *Node) ReadBackup(data []byte, pass string) (*BackupInfo, error) {
	b, id, err := openBackup(data, pass)
	if err != nil {
		return nil, err
	}
	out := &BackupInfo{At: b.At, Name: b.Config.Name, Short: id.ID.Short(), Same: id.ID == n.id.ID, Peers: []string{}, Folders: []BackupFolder{}, Servers: []string{}, Far: []string{}}
	for _, p := range b.Config.Peers {
		out.Peers = append(out.Peers, p.Name)
	}
	for _, f := range b.Config.Folders {
		out.Folders = append(out.Folders, BackupFolder{f.Name, f.Path})
	}
	for _, s := range b.Config.Servers {
		out.Servers = append(out.Servers, s.title())
	}
	for _, f := range b.Config.Far {
		out.Far = append(out.Far, f.Name)
	}
	n.mu.Lock()
	out.Now.Peers, out.Now.Folders, out.Now.Servers = len(n.cfg.Peers), len(n.cfg.Folders), len(n.cfg.Servers)
	n.mu.Unlock()
	return out, nil
}

// StageRestore připraví obnovu; provede ji až příští start, viz applyRestore.
func (n *Node) StageRestore(data []byte, pass string) error {
	b, _, err := openBackup(data, pass)
	if err != nil {
		return err
	}
	now := n.snapshot()
	c := b.Config
	c.Gen, c.GenNew = max(c.Gen+1, time.Now().UnixMicro()), true
	if b.OS != runtime.GOOS || !isDir(filepath.Dir(c.Received)) {
		c.Received = now.Received
	}
	if b.OS != runtime.GOOS || !isDir(filepath.Dir(c.Log.Dir)) {
		c.Log.Dir = now.Log.Dir
	}
	c.Unplaced = nil
	for _, f := range c.Folders {
		c.Unplaced = append(c.Unplaced, f.ID)
	}
	c.BackupAt = b.At
	// Hesla rovnou pod klíč tohohle zařízení, čitelná na disk nepřijdou.
	for i := range c.Servers {
		x := &c.Servers[i]
		if x.Secret = nil; len(b.Servers[x.ID]) > 0 {
			if x.Secret, err = n.seal(b.Servers[x.ID], x.bind()); err != nil {
				return err
			}
		}
	}
	for i := range c.Far {
		x := &c.Far[i]
		if x.Pass, err = n.seal(b.Far[x.ID], farBind(x.Addr)); err != nil {
			return err
		}
	}
	dir := filepath.Join(n.dir, "obnova")
	if err = os.RemoveAll(dir); err != nil { // nedokončená příprava, sem píše jen tahle funkce
		return err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err = writeSynced(filepath.Join(dir, "klic.pem"), b.Key); err != nil {
		return err
	}
	if err = saveConfig(dir, c); err != nil {
		return err
	}
	n.log.Log("obnova nastavení ze zálohy %s je připravená, provede se při příštím spuštění", b.At.Local().Format("2006-01-02 15.04"))
	return writeSynced(filepath.Join(dir, "hotovo"), []byte(time.Now().Format("2006-01-02 15.04.05.000")))
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// applyRestore provede připravenou obnovu dřív, než jádro na cokoli sáhne. Dosavadní nastavení se přesune stranou.
// Po pádu kdekoli uprostřed se při dalším startu dokončí. Indexy složek jdou stranou vždy: bez nich se jen slučuje a nic nesmaže.
func applyRestore(dir string) error {
	from := filepath.Join(dir, "obnova")
	when, err := os.ReadFile(filepath.Join(from, "hotovo"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	old := filepath.Join(dir, "pred-obnovou", filepath.Base(strings.TrimSpace(string(when))))
	if err = os.MkdirAll(old, 0o700); err != nil {
		return err
	}
	aside := func(name string) error {
		if exists(filepath.Join(old, name)) || !exists(filepath.Join(dir, name)) {
			return nil
		}
		return os.Rename(filepath.Join(dir, name), filepath.Join(old, name))
	}
	for _, name := range []string{"slozky", "servery"} {
		if err = aside(name); err != nil {
			return err
		}
	}
	for _, name := range []string{"klic.pem", "nastaveni.json"} {
		if !exists(filepath.Join(from, name)) {
			continue
		}
		if err = aside(name); err != nil {
			return err
		}
		if err = os.Rename(filepath.Join(from, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if err = os.Remove(filepath.Join(from, "hotovo")); err != nil {
		return err
	}
	os.Remove(from)
	return nil
}

// backupDir leží vedle Přijatých, v telefonu tedy přežije odinstalaci. Volat se zámkem.
func (n *Node) backupDir() string { return filepath.Join(filepath.Dir(n.cfg.Received), "Backup") }

// SaveBackup uloží zálohu do složky vedle Přijatých a vrátí její cestu. Starší zálohy nechá být.
func (n *Node) SaveBackup(pass string) (path string, lost []string, err error) {
	data, lost, err := n.Backup(pass)
	if err != nil {
		return "", nil, err
	}
	n.mu.Lock()
	dir, now := n.backupDir(), time.Now()
	n.mu.Unlock()
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, fmt.Errorf("složku nejde vytvořit: %w", err)
	}
	path = filepath.Join(dir, SafeName("Sync OtuTom "+n.Name()+" "+now.Format("2006-01-02 15.04.05")+backupExt))
	if err = writeSynced(path, data); err != nil {
		return "", nil, err
	}
	n.mu.Lock()
	n.cfg.BackupAt = now
	n.mu.Unlock()
	n.save()
	n.log.Log("záloha nastavení uložena: %s", path)
	return path, lost, nil
}

// BackupFile je uložená záloha ve složce vedle Přijatých.
type BackupFile struct {
	Path string    `json:"path"`
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	Size int64     `json:"size"`
}

// Backups vypíše uložené zálohy od nejnovější. Po odinstalaci a nové instalaci je tak aplikace najde sama.
func (n *Node) Backups() []BackupFile {
	n.mu.Lock()
	dir := n.backupDir()
	n.mu.Unlock()
	out := []BackupFile{}
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		if st, err := e.Info(); err == nil && st.Mode().IsRegular() && filepath.Ext(e.Name()) == backupExt {
			out = append(out, BackupFile{filepath.Join(dir, e.Name()), e.Name(), st.ModTime(), st.Size()})
		}
	}
	slices.SortFunc(out, func(a, b BackupFile) int { return b.At.Compare(a.At) })
	return out[:min(len(out), 20)]
}

// isBackup: jen soubor zálohy přímo v její složce, nic jiného se přes rozhraní přečíst ani poslat nedá.
func (n *Node) isBackup(path string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return filepath.Dir(path) == n.backupDir() && filepath.Ext(path) == backupExt
}

// LoadBackup načte uloženou zálohu.
func (n *Node) LoadBackup(path string) ([]byte, error) {
	if !n.isBackup(path) {
		return nil, errors.New("tohle není záloha nastavení")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, backupMax+1))
}

// SendBackup pošle zálohu spárovanému zařízení jako běžný soubor.
func (n *Node) SendBackup(to identity.ID, path string) error {
	if !n.isBackup(path) {
		return errors.New("tohle není záloha nastavení")
	}
	return n.sendFile(to, path, "", false)
}

// ---- dvě zařízení se stejným klíčem ----

// genOld vrátí známé pořadí obnovy, když se zařízení hlásí se starším; jinak 0.
func (n *Node) genOld(id identity.ID, gen int64) int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	if pc := n.peerCfg(id); pc != nil && gen < pc.Gen {
		return pc.Gen
	}
	return 0
}

// genRefused: někdo zná vyšší pořadí, než máme. Čerstvě obnovené zařízení ho převezme (dřívější obnova mohla mít
// hodiny napřed), jakmile nás ale jednou někdo přijal, jsme ta stará kopie a ustoupíme.
func (n *Node) genRefused(known int64) {
	n.mu.Lock()
	ok := n.cfg.GenNew && known >= n.cfg.Gen && known < 1<<60
	if ok {
		n.cfg.Gen = known + 1
	}
	n.mu.Unlock()
	if ok {
		n.save()
	}
}

// ---- místo obnovených složek ----

// placed vyřadí z čekajících složky, které své místo našly samy podle značky, nebo už neexistují.
func (n *Node) placed() {
	n.mu.Lock()
	was := len(n.cfg.Unplaced)
	n.cfg.Unplaced = slices.DeleteFunc(slices.Clone(n.cfg.Unplaced), func(id string) bool {
		f := n.folders[id]
		return f != nil && f.Ready() || !slices.ContainsFunc(n.cfg.Folders, func(c folder.Config) bool { return c.ID == id })
	})
	changed := len(n.cfg.Unplaced) != was
	n.mu.Unlock()
	if changed {
		n.save()
	}
}

// PlaceFolder dá obnovené složce místo, které uživatel potvrdil. Co v něm už leží, se jen sloučí.
func (n *Node) PlaceFolder(id, path string, force bool) error {
	n.placed()
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	n.mu.Lock()
	i := slices.IndexFunc(n.cfg.Folders, func(f folder.Config) bool { return f.ID == id })
	if i < 0 || !slices.Contains(n.cfg.Unplaced, id) {
		n.mu.Unlock()
		return errors.New("složka na místo nečeká")
	}
	c := n.cfg.Folders[i]
	n.mu.Unlock()
	path, err := n.checkPath(id, path, force)
	if err != nil {
		return err
	}
	c.Path = path
	n.mu.Lock()
	f := n.folders[id]
	delete(n.folders, id)
	delete(n.folderErr, id)
	n.mu.Unlock()
	if f != nil {
		f.Close()
	}
	if err = n.openFolder(c, true); err != nil {
		n.mu.Lock()
		n.folderErr[id] = err.Error()
		n.mu.Unlock()
		return fmt.Errorf("složku nejde připravit: %w", err)
	}
	n.mu.Lock()
	list := slices.Clone(n.cfg.Folders)
	for i := range list {
		if list[i].ID == id {
			list[i] = c
		}
	}
	n.cfg.Folders = list
	n.mu.Unlock()
	n.log.Log("obnovená složka %s má místo: %s", c.Name, c.Path)
	n.placed()
	n.save()
	n.tellAllFolders()
	n.folderUp(c)
	for _, s := range n.State().Servers {
		if x := n.server(s.ID); s.Folder == id && x != nil {
			x.poke(true)
		}
	}
	return nil
}
