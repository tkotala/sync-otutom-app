package folder

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// prepared je ověřený obsah v dočasném souboru.
type prepared struct{ tmp, key string }

// prune zahodí nabídky, které nový místní stav překonává.
func (f *Folder) prune(tx *bolt.Tx, rec *record) error {
	for _, r := range needs(tx, rec.Path) {
		if c := r.V.cmp(rec.V); c == older || c == equal {
			if err := tx.Bucket(bNeed).Delete(needKey(rec.Path, r.peer)); err != nil {
				return err
			}
		}
	}
	return nil
}

// merge upraví index tam, kde se na disku nic nemění.
func (f *Folder) merge(root *os.Root, paths []string) error {
	for len(paths) > 0 {
		part := paths[:min(commitN, len(paths))]
		paths = paths[len(part):]
		if err := f.step("sloučení"); err != nil {
			return err
		}
		k := make([]string, len(part))
		for i, p := range part {
			k[i] = fold(p)
		}
		unlock := f.lock.lock(k...)
		for _, p := range part { // na disku už může být něco, co tahle složka ještě nezná; smazat to jen v indexu nestačí
			if _, err := f.learn(root, p); err != nil {
				unlock()
				return err
			}
		}
		err := f.st.db.Update(func(tx *bolt.Tx) error {
			for _, p := range part {
				d := f.decide(tx, p)
				if d.do != doMerge {
					continue
				}
				rec := d.rec
				if rec == nil || rec.Local || d.v.cmp(rec.V) != equal {
					rec = &record{Entry: d.e}
					if rec.V = d.v; d.rec != nil {
						rec.DMod, rec.DChg = d.rec.DMod, d.rec.DChg
						rec.Local = d.rec.Local && d.v.cmp(d.rec.V) == equal
					}
					if err := f.st.put(tx, rec, false); err != nil {
						return err
					}
				}
				if err := f.prune(tx, rec); err != nil {
					return err
				}
			}
			return nil
		})
		unlock()
		if err != nil {
			return err
		}
		f.mu.Lock()
		for _, p := range part { // co dřív nešlo převzít, už není potřeba
			delete(f.back, p)
			delete(f.probs, p)
		}
		f.mu.Unlock()
	}
	return nil
}

// sameName řeší dvě jména, která tenhle systém nerozliší (a, A). Ustoupí jen ten, kdo soubor vytvořil,
// a jen jedna strana: složka má přednost před souborem, jinak rozhoduje pořadí názvů. Složky a stejný
// obsah se jen přejmenují, jiný obsah zůstane jako konfliktní kopie. Zbytek dořeší porovnání.
func (f *Folder) sameName(root *os.Root, p, other string, d *decision) error {
	wait := fmt.Errorf("liší se jen velikostí písmen od %s", other)
	if fold(p) != fold(other) { // kříží se nadřazené složky, ty mají vlastní záznam
		return wait
	}
	var o decision
	f.st.db.View(func(tx *bolt.Tx) error { o = f.decide(tx, other); return nil })
	if o.rec == nil || o.rec.Del || d.rec != nil && !d.rec.Del {
		f.queueScan(p, other)
		return errChanged
	}
	leaving := o.do == doApply && o.e.Del
	// Kdo má obě jména vedle sebe (Linux), ten je kvůli nám přejmenovat nemá; pak ustoupí jen autor.
	// Když soubor přišel jen od zařízení, která je také nerozliší, smí ustoupit každý.
	mine := o.rec.Local || o.rec.By == f.o.Name() || f.allFold(d.peers)
	first := path.Base(p) < path.Base(other)
	recase := false
	switch {
	case o.rec.Dir && d.e.Dir:
		recase = leaving || mine && first
	case leaving:
		return errRetry
	case o.rec.Dir || !mine || !d.e.Dir && !first:
		return wait
	default:
		recase = o.rec.key() == d.e.key()
	}
	if o.rec.Dir && !recase {
		return wait
	}
	if ok, err := f.matches(root, other, o.rec); err != nil {
		return err
	} else if ok && recase {
		if err := f.move(root, other, path.Join(path.Dir(other), path.Base(p))); err != nil {
			return err
		}
	} else if ok {
		if err := f.leaveFile(root, &decision{rec: o.rec, keep: true}); err != nil {
			return err
		}
	}
	f.queueScan(p, other)
	return errChanged
}

func (f *Folder) allFold(peers []string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(peers) > 0 && !slices.ContainsFunc(peers, func(p string) bool { return !f.folds[p] })
}

// badName vrátí důvod, proč název na tomhle systému nejde použít.
func badName(p string) string {
	if !filepath.IsLocal(filepath.FromSlash(p)) {
		return "název tady systém nedovoluje"
	}
	if runtime.GOOS == "windows" {
		for _, s := range strings.Split(p, "/") {
			if strings.ContainsAny(s, `<>:"\|?*`) || strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
				return "název ve Windows nejde použít"
			}
		}
	}
	return ""
}

// apply převezme cizí stav jedné cesty. Vše se pod zámkem ověří znovu.
func (f *Folder) apply(root *os.Root, p string, ready *prepared) error {
	defer f.lock.lock(fold(p))()
	if new, err := f.learn(root, p); err != nil {
		return err
	} else if new {
		poke(f.wakePull)
	}
	var d decision
	f.st.db.View(func(tx *bolt.Tx) error { d = f.decide(tx, p); return nil })
	if d.do != doApply || d.e.file() != (ready != nil) || ready != nil && ready.key != d.e.key() {
		return errRetry
	}
	// Dřív než se na soubor sáhne: na „nul“ se ve Windows nejde ani zeptat.
	if why := badName(p); why != "" && (!d.e.Del || !filepath.IsLocal(filepath.FromSlash(p))) {
		return errors.New(why)
	}
	if !d.e.Del {
		if other := f.clash(p, ""); other != "" {
			return f.sameName(root, p, other, &d)
		}
	}
	ok, err := f.matches(root, p, d.rec)
	if err != nil {
		return err
	}
	loc := filepath.FromSlash(p)
	if !ok && d.e.Dir { // složka už tu být může, třeba vznikla kvůli souboru uvnitř
		st, err := root.Lstat(loc)
		ok = err == nil && st.IsDir()
	}
	if !ok {
		f.queueScan(p)
		return errChanged
	}
	old := d.rec
	live := old != nil && !old.Del
	switch {
	case live && old.Dir:
		if done, err := f.leaveDir(root, &d, ready); done || err != nil {
			return err
		}
	case live:
		if err := f.leaveFile(root, &d); err != nil {
			return err
		}
	}
	if err := f.step("starý pryč"); err != nil {
		return err
	}

	rec := &record{Entry: d.e}
	rec.Path, rec.V = p, d.v
	parent := path.Dir(p)
	if !d.e.Del {
		if _, err := root.Lstat(filepath.FromSlash(parent)); missing(err) {
			if err := root.MkdirAll(filepath.FromSlash(parent), 0o755); err != nil {
				return fmt.Errorf("%w: %v", errBlocked, err)
			}
			f.queueScan(parent)
		}
	}
	switch {
	case d.e.Dir:
		if err := root.Mkdir(loc, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := syncDir(root, parent); err != nil {
			return err
		}
	case !d.e.Del:
		if rec.DMod, rec.DChg, err = f.place(root, &d, ready.tmp, p); err != nil {
			return err
		}
	}
	if err := f.commit(rec, d.conflict); err != nil {
		return err
	}
	if d.old != "" && d.e.file() && f.isLog(p) { // až když je nová podoba na místě i v indexu
		root.Remove(filepath.FromSlash(d.old))
	}
	return nil
}

func (f *Folder) commit(rec *record, bump bool) error {
	if err := f.step("před zápisem"); err != nil {
		return err
	}
	v := rec.V
	return f.st.db.Batch(func(tx *bolt.Tx) error {
		rec.V = v // Batch může funkci zopakovat
		var err error
		if b := tx.Bucket(bAside); b != nil {
			err = b.Delete([]byte(rec.Path))
		}
		return errors.Join(err, f.st.put(tx, rec, bump), f.prune(tx, rec))
	})
}

// place přejmenuje hotový obsah na místo a vrátí jeho časy na disku.
func (f *Folder) place(root *os.Root, d *decision, tmp, p string) (mod, chg int64, err error) {
	from := filepath.FromSlash(tmp)
	if d.rec != nil && d.rec.mode != 0 {
		chmod(root, from, d.rec.mode)
	}
	root.Chtimes(from, time.Now(), time.Unix(0, d.e.Mod))
	st, err := root.Lstat(from)
	if err != nil {
		return 0, 0, err
	}
	if err := f.move(root, tmp, p); err != nil {
		f.queueScan(p) // mezitím tu třeba někdo něco vytvořil
		return 0, 0, err
	}
	if d.rec != nil && d.rec.hide {
		hide(filepath.Join(root.Name(), filepath.FromSlash(p)))
	}
	chg = movedTime(root, st, p)
	if err := f.step("nový na místě"); err != nil {
		return 0, 0, err
	}
	return f.diskTime(st), chg, syncDir(root, path.Dir(p))
}

// chmod nastaví práva přes otevřený soubor. Root.Chmod volá fchmodat2 a za to Android 16 a starší aplikaci na místě ukončí.
func chmod(root *os.Root, p string, mode os.FileMode) {
	if file, err := root.Open(p); err == nil {
		file.Chmod(mode)
		file.Close()
	}
}

// leaveFile uvolní místo: starý soubor jde do konfliktní kopie nebo do archivu.
func (f *Folder) leaveFile(root *os.Root, d *decision) error {
	old := d.rec
	st, err := root.Lstat(filepath.FromSlash(old.Path))
	if err != nil {
		return errChanged
	}
	old.mode, old.hide = st.Mode().Perm(), hidden(st)
	twin := func(not ...string) bool { // stejný obsah leží i jinde ve složce
		var list []string
		f.st.db.View(func(tx *bolt.Tx) error { list = f.same(tx, old.key(), old.Path); return nil })
		return slices.ContainsFunc(list, func(q string) bool {
			var r *record
			f.st.db.View(func(tx *bolt.Tx) error { r = get(tx, q); return nil })
			if r == nil || r.key() != old.key() || len(not) > 0 && q != not[0] {
				return false
			}
			ok, err := f.matches(root, q, r)
			return ok && err == nil
		})
	}
	to := ""
	if d.keep {
		name := conflictName(&old.Entry)
		if _, err := root.Lstat(filepath.FromSlash(name)); missing(err) || !twin(name) {
			if to, err = free(root, name); err != nil {
				return err
			}
			if err := f.move(root, old.Path, to); err != nil {
				return err
			}
			f.queueScan(to)
			f.o.Log("složka %s: %s se změnil na dvou místech, místní verze zůstává jako %s", f.cfg().Name, old.Path, path.Base(to))
		}
	}
	if to == "" {
		// Do archivu i u obsahu, který leží jinde: ten druhý může zrovna někdo mazat.
		want := old.DMod
		if want == 0 {
			want = st.ModTime().UnixNano()
		}
		a := aside{E: old.Entry, Mod: want}
		if _, err = f.toArchive(root, old.Path, func(q string) error { a.To = q; return f.note(a) }); err != nil {
			return err
		}
		if err := f.step("v archivu"); err != nil {
			return err
		}
		if err := f.settle(root, a, f.move); err != nil {
			return err
		}
		d.old = a.To
	}
	return syncDir(root, path.Dir(old.Path))
}

// aside je zápis, že se soubor právě odkládá do archivu. Spadne-li program dřív, než ověří, co odložil, dokončí to po startu.
type aside struct {
	E   Entry  `json:"e"`
	Mod int64  `json:"m"`
	To  string `json:"to"`
}

// same řekne, že se odložený soubor od zápisu do indexu nezměnil.
func (a *aside) same(st os.FileInfo) bool {
	return st.Size() == a.E.Size && st.ModTime().UnixNano() == a.Mod
}

func (f *Folder) note(a aside) error {
	j, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return f.st.db.Batch(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bAside)
		if err != nil {
			return err
		}
		return b.Put([]byte(a.E.Path), j)
	})
}

// settle vrátí z archivu soubor, který někdo změnil těsně před odložením. Vrací se jako konfliktní kopie.
func (f *Folder) settle(root *os.Root, a aside, move func(r *os.Root, from, to string) error) error {
	now, err := root.Lstat(filepath.FromSlash(a.To))
	if missing(err) { // na přesun nedošlo, nebo už je zpátky
		return nil
	}
	if err != nil || a.same(now) {
		return err
	}
	a.E.Mod = now.ModTime().UnixNano()
	back, err := free(root, conflictName(&a.E))
	if err != nil {
		return err
	}
	if err = move(root, a.To, back); err != nil {
		return err
	}
	f.queueScan(back)
	return nil
}

// unfinished dořeší odkládání přerušená pádem. Volá se po otevření indexu, kdy ještě nic jiného neběží.
func (f *Folder) unfinished(root *os.Root) error {
	return f.st.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bAside)
		if b == nil {
			return nil
		}
		err := b.ForEach(func(_, v []byte) error {
			var a aside
			if err := json.Unmarshal(v, &a); err != nil {
				return err
			}
			move := func(r *os.Root, from, to string) error {
				if err := r.MkdirAll(filepath.FromSlash(path.Dir(to)), 0o755); err != nil {
					return err
				}
				return renameNew(r, filepath.FromSlash(from), filepath.FromSlash(to), false)
			}
			// Na místě nic není: vrátit, jinak by to vypadalo, že soubor smazal uživatel. Výměna se pak zopakuje.
			if _, err := root.Lstat(filepath.FromSlash(a.E.Path)); missing(err) {
				if st, err := root.Lstat(filepath.FromSlash(a.To)); err == nil && a.same(st) {
					return move(root, a.To, a.E.Path)
				}
			}
			return f.settle(root, a, move)
		})
		if err != nil {
			return err
		}
		return tx.DeleteBucket(bAside)
	})
}

// leaveDir odstraní prázdnou složku. Není-li prázdná a nic dalšího se v ní mazat
// nemá, zůstává: done = hotovo, složka se obnoví i na ostatních zařízeních.
func (f *Folder) leaveDir(root *os.Root, d *decision, ready *prepared) (done bool, err error) {
	if d.e.Dir {
		return false, nil
	}
	p := d.rec.Path
	dir, err := root.Open(filepath.FromSlash(p))
	if err != nil {
		return false, err
	}
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return false, err
	}
	rest := 0
	for _, n := range names {
		if !junk[strings.ToLower(n)] {
			rest++
		}
	}
	if rest == 0 {
		for _, n := range names {
			if _, err := f.toArchive(root, path.Join(p, n), nil); err != nil {
				return false, err
			}
		}
		if err = root.Remove(filepath.FromSlash(p)); err == nil {
			return false, syncDir(root, path.Dir(p))
		}
	}
	busy := false
	f.st.db.View(func(tx *bolt.Tx) error {
		pre := []byte(p + "/")
		c := tx.Bucket(bNeed).Cursor()
		for k, _ := c.Seek(pre); bytes.HasPrefix(k, pre) && !busy; k, _ = c.Next() {
			q := string(k[:bytes.IndexByte(k, 0)])
			x := f.decide(tx, q)
			busy = x.do == doMerge || x.do == doApply && x.e.Del
		}
		return nil
	})
	if busy {
		return false, errBlocked
	}
	if d.e.file() { // místo složky má být soubor: složka zůstane a soubor dostane vedlejší název
		to, err := free(root, conflictName(&d.e))
		if err != nil {
			return false, err
		}
		if err = f.move(root, ready.tmp, to); err != nil {
			return false, err
		}
		root.Chtimes(filepath.FromSlash(to), time.Now(), time.Unix(0, d.e.Mod))
		f.queueScan(to)
	}
	f.queueScan(p)
	f.o.Log("složka %s: %s je jinde smazaná, tady v ní ale něco je, obnovuji ji", f.cfg().Name, p)
	rec := &record{Entry: Entry{Path: p, Dir: true, By: f.o.Name(), V: d.rec.V.join(d.e.V)}}
	return true, f.commit(rec, true)
}
