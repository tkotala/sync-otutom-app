package folder

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	errGone    = errors.New("složka není dostupná")
	errChanged = errors.New("soubor se mezitím změnil")
	errDead    = errors.New("zastaveno")
)

type marker struct {
	Folder  string `json:"folder"`
	Replica string `json:"replica"`
}

// markerFile je společná značka: na serveru dosud, v místní složce jen od verzí do 25. 12. 2026.
const markerFile = ctlDir + "/slozka.json"

// ownMarker je značka jen pro tuto repliku. Když složku mezi zařízeními kopíruje i jiný program
// (Resilio, Syncthing), donese sem i cizí značky; společný soubor by si zařízení navzájem přepisovala.
func ownMarker(replica string) string { return ctlDir + "/slozka-" + replica + ".json" }

func readMarker(r *os.Root, file string) (m marker, err error) {
	b, err := r.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return
}

// findMarker: replika, kterou pro složku už známe, má přednost. Jen cizí značka = složka je pravá, ale index k ní nepatří.
func findMarker(r *os.Root, folder, replica string) (marker, bool) {
	if replica != "" {
		if m, err := readMarker(r, ownMarker(replica)); err == nil && m == (marker{folder, replica}) {
			return m, true
		}
	}
	if m, err := readMarker(r, markerFile); err == nil && m.Folder == folder {
		return m, true
	}
	d, err := r.Open(ctlDir)
	if err != nil {
		return marker{}, false
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	for _, n := range names {
		if ok, _ := path.Match("slozka-*.json", n); ok {
			if m, err := readMarker(r, ctlDir+"/"+n); err == nil && m.Folder == folder {
				return m, true
			}
		}
	}
	return marker{}, false
}

func writeMarker(r *os.Root, m marker) error {
	if err := r.MkdirAll(ctlDir, 0o755); err != nil {
		return err
	}
	j, _ := json.Marshal(m)
	file := ownMarker(m.Replica)
	if err := r.WriteFile(file+".tmp", j, 0o644); err != nil {
		return err
	}
	r.WriteFile(ctlDir+"/.nomedia", nil, 0o644) // galerie v telefonu nemá archiv ukazovat
	return r.Rename(file+".tmp", file)
}

// open otevře kořen a ověří, že je to opravdu tahle složka, ne prázdný bod připojení.
func (f *Folder) open() (*os.Root, error) {
	if f.dead.Load() {
		return nil, errDead
	}
	r, err := os.OpenRoot(f.cfg().Path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errGone, err)
	}
	if err = f.present(r); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func (f *Folder) present(r *os.Root) error {
	me := marker{f.st.meta.Folder, f.st.meta.Replica}
	if m, err := readMarker(r, ownMarker(me.Replica)); err != nil || m != me {
		return errGone
	}
	return nil
}

// foldsCase zjistí, zda systém nerozlišuje velikost písmen.
func foldsCase(r *os.Root) bool {
	a := ctlDir + "/zkouska-Pismen"
	if r.WriteFile(a, nil, 0o644) != nil {
		return runtime.GOOS != "linux"
	}
	defer r.Remove(a)
	_, err := r.Lstat(ctlDir + "/ZKOUSKA-pISMEN")
	return err == nil
}

func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// step je místo, kde může ve zkouškách aplikace spadnout.
func (f *Folder) step(name string) error {
	if f.dead.Load() {
		return errDead
	}
	if f.o.fail != nil && f.o.fail(name) {
		f.dead.Store(true)
		return errDead
	}
	return nil
}

// matches: na disku je přesně to, co říká index.
func (f *Folder) matches(r *os.Root, p string, rec *record) (bool, error) {
	st, err := r.Lstat(filepath.FromSlash(p))
	if missing(err) {
		return rec == nil || rec.Del, nil
	}
	if err != nil {
		return false, err
	}
	switch {
	case rec == nil || rec.Del:
		return false, nil
	case rec.Dir:
		return st.IsDir(), nil
	case !st.Mode().IsRegular() || st.Size() != rec.Size:
		return false, nil
	case rec.DMod != 0 && st.ModTime().UnixNano() != rec.DMod:
		return false, nil
	case rec.fresh(st) && !f.doubtful(p, rec, st):
		return true, nil
	}
	h, _, err := f.hash(r, p)
	return err == nil && string(h) == string(rec.Blocks), err
}

// hash přečte soubor a ověří, že se při tom nezměnil.
func (f *Folder) hash(r *os.Root, p string) ([]byte, fs.FileInfo, error) {
	file, err := r.Open(filepath.FromSlash(p))
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, errChanged
	}
	var out []byte
	bs := blockSize(st.Size())
	h := sha256.New()
	buf := make([]byte, min(256<<10, st.Size())) // po malých kouscích je čtení z disku zbytečně drahé
	for left := st.Size(); left > 0; {
		if f.dead.Load() {
			return nil, nil, errDead
		}
		h.Reset()
		n := min(bs, left)
		for rest := n; rest > 0; {
			k, err := file.Read(buf[:min(rest, int64(len(buf)))])
			h.Write(buf[:k])
			if rest -= int64(k); rest > 0 && err == io.EOF {
				return nil, nil, errChanged
			} else if err != nil && err != io.EOF {
				return nil, nil, err
			}
		}
		out = h.Sum(out)
		left -= n
	}
	now, err := r.Lstat(filepath.FromSlash(p))
	if err != nil || now.Size() != st.Size() || !now.ModTime().Equal(st.ModTime()) {
		return nil, nil, errChanged
	}
	return out, now, nil
}

// fresh: soubor je podle velikosti a časů ten, který index zná, obsah se číst nemusí. Systémový čas změny
// prozradí i jiný soubor stejné velikosti a stáří, který sem někdo přejmenoval.
func (r *record) fresh(st fs.FileInfo) bool {
	c := changeTime(st)
	return r.DMod != 0 && r.Size == st.Size() && r.DMod == st.ModTime().UnixNano() && (r.DChg == 0 || c == 0 || r.DChg == c)
}

// diskTime vrátí čas pro index; čerstvě změněný soubor je nejistý, další
// zápis by se v rozlišení souborového systému nemusel poznat.
func (f *Folder) diskTime(st fs.FileInfo) int64 {
	if age := time.Since(st.ModTime()); age >= 0 && age < f.o.racy {
		return 0
	}
	return st.ModTime().UnixNano()
}

// movedTime vrátí systémový čas změny po našem přesunu, pokud na místě pořád leží týž soubor.
func movedTime(r *os.Root, was fs.FileInfo, p string) int64 {
	st, err := r.Lstat(filepath.FromSlash(p))
	if err != nil || !os.SameFile(was, st) || st.Size() != was.Size() || !st.ModTime().Equal(was.ModTime()) {
		return 0
	}
	return changeTime(st)
}

func syncDir(r *os.Root, dir string) error {
	if runtime.GOOS == "windows" {
		return nil // složku tam synchronizovat nejde, pořadí drží NTFS
	}
	d, err := r.Open(filepath.FromSlash(dir))
	if err != nil {
		return err
	}
	defer d.Close()
	if err = d.Sync(); errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return nil // některé souborové systémy to neumějí
	}
	return err
}

// extOf je přípona; samotné „.nomedia“ je celý název, ne přípona.
func extOf(p string) string {
	if b := path.Base(p); strings.LastIndexByte(b, '.') > 0 {
		return path.Ext(b)
	}
	return ""
}

// free najde nepoužitý název; při shodě přidá číslo.
func free(r *os.Root, p string) (string, error) {
	ext := extOf(p)
	base := strings.TrimSuffix(p, ext)
	for i := 1; i < 10000; i++ {
		q := p
		if i > 1 {
			q = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		if _, err := r.Lstat(filepath.FromSlash(q)); missing(err) {
			return q, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("nenašel se volný název")
}

// toArchive přesune soubor do archivu; nic se nemaže. before se dozví cíl dřív, než se soubor pohne.
func (f *Folder) toArchive(r *os.Root, p string, before func(q string) error) (q string, err error) {
	day := ctlDir + "/archiv/" + time.Now().Format("2006-01-02") + "/"
	for i := 1; i < 100; i++ {
		if i > 1 { // v archivu už je soubor tam, kde má být složka
			day += "_/"
		}
		if q, err = free(r, day+p); err == nil {
			if err = r.MkdirAll(filepath.FromSlash(path.Dir(q)), 0o755); err == nil {
				if before != nil {
					if err = before(q); err != nil {
						return "", err
					}
				}
				return q, f.move(r, p, q)
			}
		}
		if !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	return "", err
}

func (f *Folder) move(r *os.Root, from, to string) error {
	if err := f.step("přesun"); err != nil {
		return err
	}
	if err := r.MkdirAll(filepath.FromSlash(path.Dir(to)), 0o755); err != nil {
		return err
	}
	return renameNew(r, filepath.FromSlash(from), filepath.FromSlash(to), f.fold && fold(from) == fold(to))
}

// renameChecked přejmenuje, jen když cíl neexistuje.
func renameChecked(r *os.Root, from, to string, same bool) error {
	if same {
		return recase(r, from, to)
	}
	if _, err := r.Lstat(to); !missing(err) {
		return errChanged
	}
	return r.Rename(from, to)
}

// recase změní jen velikost písmen. Android takové přejmenování potichu neprovede, pak se jde přes jiný název.
func recase(r *os.Root, from, to string) error {
	if err := r.Rename(from, to); err != nil {
		return err
	}
	if names, err := readNames(r, filepath.Dir(to)); err != nil || slices.Contains(names, filepath.Base(to)) {
		return err
	}
	via, err := free(r, filepath.ToSlash(to)+" (přejmenování)")
	if err != nil {
		return err
	}
	if err := r.Rename(from, filepath.FromSlash(via)); err != nil {
		return err
	}
	return r.Rename(filepath.FromSlash(via), to)
}

func readNames(r *os.Root, dir string) ([]string, error) {
	d, err := r.Open(dir)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Readdirnames(-1)
}

// conflictName je stejný na všech zařízeních, takže stejná kopie nevznikne dvakrát.
func conflictName(e *Entry) string {
	ext := extOf(e.Path)
	if len(ext) > 20 || strings.ContainsAny(ext, " )") { // tečka uvnitř názvu, ne přípona
		ext = ""
	}
	dir, base := path.Split(strings.TrimSuffix(e.Path, ext))
	by := strings.Map(func(c rune) rune {
		if c < 32 || strings.ContainsRune(`<>:"/\|?*`, c) {
			return '_'
		}
		return c
	}, e.By)
	if r := []rune(by); len(r) > 30 {
		by = string(r[:30])
	}
	suffix := " (konflikt " + strings.TrimSpace(by) + " " + time.Unix(0, e.Mod).Format("2006-01-02 15.04.05") + ")" + ext
	for r := []rune(base); len(base)+len(suffix) > 240 && len(r) > 1; base = string(r) {
		r = r[:len(r)-1]
	}
	return dir + base + suffix
}

// keep: vlastní počet dní složky, jinak výchozí z nastavení aplikace.
func (f *Folder) keep() int {
	if d := f.cfg().Keep; d > 0 {
		return d
	}
	if f.o.Keep != nil {
		if d := f.o.Keep(); d > 0 {
			return d
		}
	}
	return DefaultKeep
}

// cleanup uklidí starý archiv a zapomenuté rozdělané soubory.
func (f *Folder) cleanup(r *os.Root) {
	days := f.keep()
	for _, d := range entries(r, ctlDir+"/archiv") {
		if t, err := time.ParseInLocation("2006-01-02", d.Name(), time.Local); err == nil && time.Since(t) > time.Duration(days+1)*24*time.Hour {
			r.RemoveAll(filepath.Join(ctlDir, "archiv", d.Name()))
			f.o.Log("archiv: smazán den %s, je starší než %d dní", d.Name(), days)
		} else if err == nil && time.Since(t) > (logTrash+1)*24*time.Hour {
			if n := f.oldLogs(r, d.Name()); n > 0 {
				f.o.Log("archiv: ze dne %s smazáno logů: %d", d.Name(), n)
			}
		}
	}
	for _, d := range entries(r, tmpDir) {
		if st, err := d.Info(); err == nil && time.Since(st.ModTime()) > 14*24*time.Hour {
			r.Remove(filepath.Join(ctlDir, "tmp", d.Name()))
		}
	}
}

// keyLock zamyká jednotlivé cesty.
type keyLock struct {
	mu sync.Mutex
	m  map[string]*lockRef
}

type lockRef struct {
	sync.Mutex
	n int
}

func (l *keyLock) lock(keys ...string) (unlock func()) {
	keys = slices.Clone(keys)
	slices.Sort(keys) // stejné pořadí, žádné vzájemné čekání
	keys = slices.Compact(keys)
	refs := make([]*lockRef, len(keys))
	for i, k := range keys {
		l.mu.Lock()
		if l.m == nil {
			l.m = map[string]*lockRef{}
		}
		if refs[i] = l.m[k]; refs[i] == nil {
			refs[i] = &lockRef{}
			l.m[k] = refs[i]
		}
		refs[i].n++
		l.mu.Unlock()
		refs[i].Lock()
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for i, k := range keys {
			refs[i].Unlock()
			if refs[i].n--; refs[i].n == 0 {
				delete(l.m, k)
			}
		}
	}
}
