package folder

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// Složky se smějí překrývat: Stažené se vším všudy a zvlášť jejich podsložka. Každá má vlastní index a archiv, na disku
// jsou to ale tytéž soubory. Co sem přinesla jedna, by pro druhou vypadalo jako místní změna. Kdyby ji ohlásila jako svou
// a jiné zařízení mělo obě, potkala by se vlastní ozvěna s novější podobou souboru jako souběžná změna: vznikaly by
// konfliktní kopie a smazané soubory by se vracely. Verze proto patří souboru, ne složce: kdo najde na disku podobu,
// kterou zná druhá složka, převezme i její verzi. Pak nezáleží na tom, kudy a jak pozdě změna přijde.

// Locks jsou zámky cest a pořadníky disků společné všem složkám zařízení.
type Locks struct {
	keyLock
	disks turns
}

// pathLock zamyká cesty jedné složky podle skutečného místa na disku.
type pathLock struct {
	all *Locks
	at  string
}

func (l pathLock) lock(keys ...string) (unlock func()) {
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = l.at + k
	}
	return l.all.lock(full...)
}

func realPath(p string) string {
	if q, err := filepath.EvalSymlinks(p); err == nil {
		return q
	}
	return filepath.Clean(p)
}

// Inside: p leží v dir, nebo je to ona sama.
func Inside(p, dir string) bool {
	if runtime.GOOS == "windows" {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	r, err := filepath.Rel(dir, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// near vrátí ostatní složky, které se s touhle překrývají.
func (f *Folder) near() (out []*Folder) {
	if f.o.Near == nil {
		return nil
	}
	for _, g := range f.o.Near() {
		if g != f && g.ready.Load() && (Inside(g.real, f.real) || Inside(f.real, g.real)) {
			out = append(out, g)
		}
	}
	return
}

// nested: v podsložce p má jiná složka svůj kořen.
func (f *Folder) nested(p string) bool {
	q := filepath.Join(f.real, filepath.FromSlash(p))
	return slices.ContainsFunc(f.near(), func(g *Folder) bool { return Inside(q, g.real) && Inside(g.real, q) })
}

// twins najde, co o cestě vědí překrývající se složky. Nevolat uvnitř transakce: dvě složky by na sebe mohly čekat.
func (f *Folder) twins(p string) (out []*record) {
	for _, g := range f.near() {
		q, err := filepath.Rel(g.real, filepath.Join(f.real, filepath.FromSlash(p)))
		if q = filepath.ToSlash(q); err != nil || !validPath(q) || ignored(q, g.cfg().Ignore) {
			continue
		}
		g.st.db.View(func(tx *bolt.Tx) error {
			if r := get(tx, q); r != nil {
				out = append(out, r)
			}
			return nil
		})
	}
	return
}

// doubtful: Windows nevydají systémový čas změny, takže dvě podoby stejné velikosti a stáří od sebe podle časů nejdou
// poznat. Zná-li překrývající se složka na téhle cestě takovou jinou podobu, rozhodne až obsah. Nevolat uvnitř transakce.
func (f *Folder) doubtful(p string, rec *record, st fs.FileInfo) bool {
	if changeTime(st) != 0 {
		return false
	}
	known := f.twins(p)
	if len(known) == 0 {
		return false
	}
	f.st.db.View(func(tx *bolt.Tx) error {
		if r := get(tx, p); r != nil { // rec může být záznam druhé složky
			known = append(known, r)
		}
		return nil
	})
	return slices.ContainsFunc(known, func(r *record) bool {
		return r.file() && r.key() != rec.key() && r.Size == st.Size() && (r.DMod == 0 || r.DMod == st.ModTime().UnixNano())
	})
}

// abroad: smazání sem přinesla jiná složka z jiného zařízení.
func (f *Folder) abroad(p string) bool {
	return f.o.Near != nil && slices.ContainsFunc(f.twins(p), func(r *record) bool { return r.Del && r.By != f.o.Name() })
}

// after doplní verzi o všechno, co na téhle cestě znají překrývající se složky, a najde mezi nimi stejnou podobu.
func (v Version) after(twins []*record, key string) (out Version, same *record) {
	out = v
	for _, r := range twins {
		if out = out.join(r.V); same == nil && r.key() == key {
			same = r
		}
	}
	return
}

// learn převezme do indexu stav, který na disk dala překrývající se složka. Volat se zámkem cesty.
func (f *Folder) learn(root *os.Root, p string) (bool, error) {
	twins := f.twins(p)
	if len(twins) == 0 {
		return false, nil
	}
	var l *record
	f.st.db.View(func(tx *bolt.Tx) error { l = get(tx, p); return nil })
	for _, r := range twins {
		var was Version
		if l != nil {
			was = l.V
		}
		v := was.join(r.V)
		if l != nil && v.cmp(was) == equal { // nic nového; je-li na disku něco jiného, je to místní změna
			continue
		}
		if ok, err := f.matches(root, p, r); err != nil || !ok {
			continue
		}
		rec := &record{Entry: r.Entry, DMod: r.DMod, DChg: r.DChg, Local: f.cfg().Mode == Recv}
		if l != nil && l.key() == r.key() {
			rec.Local = l.Local
		}
		rec.Path, rec.V = p, v
		return true, f.commit(rec, false)
	}
	return false, nil
}
