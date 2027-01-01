package folder

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

// Soubor, jehož název tady systém nedovolí, se nikdy nepovede převzít. Nepočítá se proto do přenosu a rozhodne o něm uživatel.
// Přejmenování i smazání provede přímo tohle zařízení obyčejnými záznamy indexu: soubor si stáhne pod jiným názvem a ten původní
// prohlásí za smazaný. Ostatní, i se starší verzí, to převezmou jako každou jinou změnu, třeba až se připojí.
const (
	Skip   = "vynechat"
	Rename = "prejmenovat"
	Remove = "smazat"
	Undo   = "vratit"
)

var bChoice = []byte("volby") // cesta -> choice

// Stuck je soubor nebo celá podsložka, které tady nejde převzít.
type Stuck struct {
	Path  string   `json:"path"`
	Dir   bool     `json:"dir,omitempty"`
	Files int      `json:"files"`
	Bytes int64    `json:"bytes"`
	Why   string   `json:"why"`
	To    string   `json:"to,omitempty"` // jak by se mohl jmenovat
	Peers []string `json:"peers"`        // kde je
	Act   string   `json:"act,omitempty"`
	Wait  bool     `json:"wait,omitempty"` // provedeno, Peers to ještě nepřevzali
}

type choice struct {
	Stuck
	Done bool `json:"done,omitempty"`
}

func (s *Stuck) count() int { return max(1, s.Files) }

func choices(tx *bolt.Tx) map[string]choice {
	out := map[string]choice{}
	if b := tx.Bucket(bChoice); b != nil {
		b.ForEach(func(k, v []byte) error {
			var c choice
			if json.Unmarshal(v, &c) == nil {
				out[string(k)] = c
			}
			return nil
		})
	}
	return out
}

func putChoice(tx *bolt.Tx, c choice) error {
	b, err := tx.CreateBucketIfNotExists(bChoice)
	if err != nil {
		return err
	}
	j, _ := json.Marshal(c)
	return b.Put([]byte(c.Path), j)
}

func dropChoice(tx *bolt.Tx, p string) error {
	if b := tx.Bucket(bChoice); b != nil {
		return b.Delete([]byte(p))
	}
	return nil
}

func (f *Folder) bad(p string) string {
	if f.o.bad != nil {
		return f.o.bad(p)
	}
	return badName(p)
}

// hard vrátí cesty, jejichž název odmítl až systém.
func (f *Folder) hard() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for p, b := range f.back {
		if b.hard {
			out[p] = b.why
		}
	}
	return out
}

// blocked najde nejvyšší část cesty, která tu nemůže být nebo o které už uživatel rozhodl.
func (f *Folder) blocked(p string, hard map[string]string, ch map[string]choice) (at, why string) {
	if len(hard) == 0 && len(ch) == 0 && f.bad(p) == "" {
		return "", ""
	}
	for i := 1; i <= len(p); i++ {
		if i < len(p) && p[i] != '/' {
			continue
		}
		q := p[:i]
		if why = f.bad(q); why == "" {
			why = hard[q]
		}
		if c, ok := ch[q]; ok && !c.Done {
			if why == "" {
				why = c.Why
			}
			return q, why
		}
		if why != "" {
			return q, why
		}
	}
	return "", ""
}

// safeName upraví název tak, aby prošel ve Windows, v Androidu i jinde.
func safeName(s string) string {
	out := strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`<>:"\|?*`, r) {
			return '_'
		}
		return r
	}, s)
	if t := strings.TrimRight(out, ". "); t != out {
		out = t + "_"
	}
	base, _, _ := strings.Cut(out, ".")
	switch b := strings.ToUpper(strings.TrimRight(base, " ")); {
	case slices.Contains([]string{"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"}, b),
		(strings.HasPrefix(b, "COM") || strings.HasPrefix(b, "LPT")) && slices.Contains([]string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³"}, b[3:]):
		out = "_" + out
	}
	if len(out) > 240 {
		ext := path.Ext(out)
		if len(ext) > 20 {
			ext = ""
		}
		out = out[:200-len(ext)]
		for !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
		out = strings.TrimRight(out, ". ") + ext
	}
	return out
}

func safePath(p string) string {
	l := strings.Split(p, "/")
	for i := range l {
		l[i] = safeName(l[i])
	}
	return strings.Join(l, "/")
}

// nameError: systém odmítl samotný název, další pokusy nemají smysl.
func nameError(p string, err error) bool {
	var no syscall.Errno
	if !errors.As(err, &no) || safePath(p) == p {
		return false
	}
	switch runtime.GOOS {
	case "windows":
		return no == 123 || no == 161 || no == 206 // neplatný název, vadná cesta, moc dlouhý název
	case "android": // úložiště telefonu neplatný název hlásí i jako chybějící právo
		if no == syscall.EPERM || no == syscall.EACCES {
			return true
		}
	}
	return no == syscall.EINVAL || no == syscall.ENAMETOOLONG
}

// tryName ověří podezřelý název nanečisto, aby se kvůli němu nestahovalo zbytečně.
func (f *Folder) tryName(root *os.Root, p string) error {
	for _, s := range strings.Split(p, "/") {
		if safeName(s) == s {
			continue
		}
		if err := root.MkdirAll(tmpDir, 0o755); err != nil {
			return err
		}
		loc := filepath.Join(filepath.FromSlash(tmpDir), s)
		file, err := root.OpenFile(loc, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			if nameError(s, err) {
				return err
			}
			continue
		}
		file.Close()
		root.Remove(loc)
	}
	return nil
}

// stuckAdd přičte nabídku k tomu, co tu nejde převzít.
func stuckAdd(all map[string]*Stuck, at, why, p string, e *Entry, list []remote) {
	s := all[at]
	if s == nil {
		s = &Stuck{Path: at, Why: why, Peers: []string{}}
		if to := path.Join(path.Dir(at), safeName(path.Base(at))); to != at {
			s.To = to
		}
		all[at] = s
	}
	s.Dir = s.Dir || p != at || e.Dir
	if e.file() {
		s.Files++
		s.Bytes += e.Size
	}
	for _, r := range list {
		if !r.Del && !slices.Contains(s.Peers, r.peer) {
			s.Peers = append(s.Peers, r.peer)
		}
	}
}

// setStuck převezme výsledek look: co čeká na uživatele a které volby už jsou vyřízené.
func (f *Folder) setStuck(p *plan) {
	list := slices.SortedFunc(maps.Values(p.stuck), func(a, b *Stuck) int { return strings.Compare(a.Path, b.Path) })
	f.mu.Lock()
	old := map[string]bool{}
	for _, s := range f.stuck {
		old[s.Path] = true
	}
	f.stuck = list
	f.mu.Unlock()
	for _, s := range list {
		if !old[s.Path] {
			f.o.Log("složka %s: %s: %s, čeká na rozhodnutí", f.cfg().Name, s.Path, s.Why)
		}
	}
	peers := f.cfg().Peers
	var put []choice
	var drop []string
	f.st.db.View(func(tx *bolt.Tx) error {
		for q, c := range choices(tx) {
			r := get(tx, q)
			switch {
			case c.Act == Skip:
			case p.stuck[q] != nil && c.Done: // soubor se vrátil
				drop = append(drop, q)
			case !c.Done && (p.chosen[q] || r == nil || !r.Del):
			case !slices.ContainsFunc(c.Peers, func(p string) bool { return slices.Contains(peers, p) }):
				drop = append(drop, q)
			case !c.Done:
				c.Done = true
				put = append(put, c)
			}
		}
		return nil
	})
	if len(put)+len(drop) == 0 {
		return
	}
	f.st.db.Update(func(tx *bolt.Tx) error {
		now := choices(tx)
		for _, c := range put {
			if x, ok := now[c.Path]; ok && x.Act == c.Act {
				x.Done = true
				if err := putChoice(tx, x); err != nil {
					return err
				}
			}
		}
		for _, q := range drop {
			if err := dropChoice(tx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

// heard: zařízení poslalo stav cesty, o které se tu rozhodlo; když volbu převzalo, už se na něj nečeká.
func heard(tx *bolt.Tx, ch map[string]choice, peer string, e *Entry) error {
	c, ok := ch[e.Path]
	if !ok || c.Act == Skip || !slices.Contains(c.Peers, peer) {
		return nil
	}
	if r := get(tx, e.Path); !e.Del && (!c.Done || r == nil || e.V.cmp(r.V) == older) {
		return nil
	}
	c.Peers = slices.DeleteFunc(slices.Clone(c.Peers), func(p string) bool { return p == peer })
	ch[e.Path] = c
	return putChoice(tx, c)
}

// offers projde nabídky cesty a všeho pod ní.
func offers(tx *bolt.Tx, at string) (out []string) {
	c := tx.Bucket(bNeed).Cursor()
	for _, pre := range []string{at + "\x00", at + "/"} {
		for k, _ := c.Seek([]byte(pre)); strings.HasPrefix(string(k), pre); k, _ = c.Next() {
			p, _, _ := strings.Cut(string(k), "\x00")
			if len(out) == 0 || out[len(out)-1] != p {
				out = append(out, p)
			}
		}
	}
	return
}

func alive(list []remote) bool {
	return slices.ContainsFunc(list, func(r remote) bool { return !r.Del })
}

// tomb prohlásí cestu, která tu není, za smazanou; over jsou nabídky, které to překonává.
func (f *Folder) tomb(tx *bolt.Tx, p string, over []remote) error {
	rec := &record{Entry: Entry{Path: p, Del: true, Mod: time.Now().UnixNano(), By: f.o.Name()}}
	if l := get(tx, p); l != nil {
		if !l.Del {
			return errChanged // tady přece jen leží, takhle se mazat nesmí
		}
		rec.V = l.V
	}
	for _, r := range over {
		rec.V = rec.V.join(r.V)
	}
	return errors.Join(f.st.put(tx, rec, true), f.prune(tx, rec))
}

// Settle provede volbu uživatele pro soubory, které tady nejde převzít; bez cest pro všechny, které na ni čekají.
func (f *Folder) Settle(act string, paths []string) error {
	if !f.ready.Load() || f.dead.Load() {
		return errors.New("složka není dostupná")
	}
	if act != Skip && act != Rename && act != Remove && act != Undo {
		return errors.New("neznámá volba")
	}
	if (act == Rename || act == Remove) && f.cfg().Mode != Both {
		return errors.New("složka tady jen přijímá, změny odsud se ostatním neposílají")
	}
	f.mu.Lock()
	known := map[string]Stuck{}
	for _, s := range f.stuck {
		known[s.Path] = *s
	}
	f.mu.Unlock()
	if len(paths) == 0 && act != Undo {
		paths = slices.Sorted(maps.Keys(known))
	}
	var root *os.Root
	if act == Rename {
		var err error
		if root, err = f.open(); err != nil {
			return err
		}
		defer root.Close()
	}
	err := f.st.db.Update(func(tx *bolt.Tx) error {
		ch := choices(tx)
		for _, p := range paths {
			if act == Undo {
				if err := dropChoice(tx, p); err != nil {
					return err
				}
				continue
			}
			s, ok := known[p]
			if c, was := ch[p]; was && !c.Done {
				s, ok = c.Stuck, true
			}
			if !ok {
				continue // mezitím se to vyřešilo
			}
			s.Act = act
			c := choice{Stuck: s}
			switch act {
			case Rename:
				if s.To == "" {
					return errors.New("vhodný název se nenašel")
				}
				to, err := f.freeAs(tx, root, s.To, nil)
				if err != nil {
					return err
				}
				c.To = to
			case Remove:
				c.Done = true
				for _, q := range offers(tx, p) {
					if l := needs(tx, q); alive(l) {
						if err := f.tomb(tx, q, l); err != nil {
							return err
						}
					}
				}
			}
			if err := putChoice(tx, c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	f.mu.Lock()
	for _, p := range paths {
		for q := range f.back {
			if q == p || strings.HasPrefix(q, p+"/") {
				delete(f.back, q)
			}
		}
	}
	f.stuck = slices.DeleteFunc(slices.Clone(f.stuck), func(s *Stuck) bool { return slices.Contains(paths, s.Path) })
	f.mu.Unlock()
	f.o.Log("složka %s: volba uživatele %s: %s", f.cfg().Name, act, strings.Join(paths[:min(20, len(paths))], ", "))
	poke(f.wakePull)
	return nil
}

// freeAs najde volný název: nesmí ležet na disku, být v indexu ani ho nesmí nabízet jiné zařízení. Cesta se stejným obsahem same stačí.
func (f *Folder) freeAs(tx *bolt.Tx, root *os.Root, p string, same func(*record) bool) (string, error) {
	ext := path.Ext(p)
	base := strings.TrimSuffix(p, ext)
	if strings.HasSuffix(base, "/") || base == "" {
		base, ext = p, ""
	}
	for i := 1; i < 10000; i++ {
		q := p
		if i > 1 {
			q = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		r := get(tx, q)
		if r != nil && !r.Del {
			if same != nil && same(r) {
				return q, nil
			}
			continue
		}
		if o := string(tx.Bucket(bFold).Get([]byte(fold(q)))); f.fold && o != "" || alive(needs(tx, q)) {
			continue
		}
		if _, err := root.Lstat(filepath.FromSlash(q)); missing(err) {
			return q, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("nenašel se volný název")
}

func (f *Folder) chosen(at string) (c choice, ok bool) {
	f.st.db.View(func(tx *bolt.Tx) error { c, ok = choices(tx)[at]; return nil })
	return c, ok && c.Act == Rename && !c.Done && f.cfg().Mode == Both
}

// under přenese cestu pod nový název její nejvyšší nepoužitelné části.
func (c *choice) under(p string) string {
	if p == c.Path {
		return c.To
	}
	return c.To + "/" + safePath(strings.TrimPrefix(p, c.Path+"/"))
}

// takeAs stáhne soubor pod použitelným názvem a pak ten původní prohlásí za smazaný.
func (f *Folder) takeAs(root *os.Root, j *job) error {
	c, ok := f.chosen(j.at)
	var d decision
	f.st.db.View(func(tx *bolt.Tx) error { d = f.decide(tx, j.path); return nil })
	if !ok || d.do != doApply || !d.e.file() || d.e.key() != j.key {
		return errRetry
	}
	var local []string
	f.st.db.View(func(tx *bolt.Tx) error { local = f.same(tx, j.key, j.path); return nil })
	if len(local) == 0 && d.e.Size > 0 && !slices.ContainsFunc(d.peers, func(p string) bool { return f.reach(p, f.weight(&d.e)) }) {
		return errNoPeer
	}
	tmp := tmpDir + "/" + partName(j.key)
	defer f.lock.lock(tmp)()
	same := func(r *record) bool { return r.key() == j.key } // dokončit, co přerušil pád
	find := func() (q string, err error) {
		f.st.db.View(func(tx *bolt.Tx) error { q, err = f.freeAs(tx, root, c.under(j.path), same); return nil })
		return
	}
	q, err := find()
	if err != nil {
		return err
	}
	if err = f.fetch(root, j, &d, tmp); err != nil {
		return err
	}
	defer f.lock.lock(fold(q), fold(j.path))()
	var to *record
	var over []remote
	f.st.db.View(func(tx *bolt.Tx) error {
		d = f.decide(tx, j.path)
		to = get(tx, q)
		for _, r := range needs(tx, j.path) {
			if c := r.V.cmp(d.v); r.key() == j.key || c == older || c == equal {
				over = append(over, r)
			}
		}
		return nil
	})
	if now, err := find(); err != nil || now != q || d.do != doApply || d.e.key() != j.key {
		return errors.Join(err, errRetry)
	}
	var rec *record
	if to != nil && !to.Del {
		if ok, err := f.matches(root, q, to); err != nil || !ok { // původní smí zmizet, až když je nový opravdu na místě
			f.queueScan(q)
			return errors.Join(err, errChanged)
		}
	} else {
		rec = &record{Entry: Entry{Path: q, Size: d.e.Size, Mod: d.e.Mod, By: f.o.Name(), Blocks: d.e.Blocks}}
		if to != nil {
			rec.V = to.V
		}
		if rec.DMod, rec.DChg, err = f.place(root, &decision{e: d.e}, tmp, q); err != nil {
			return err
		}
	}
	if err = f.step("před zápisem"); err != nil {
		return err
	}
	err = f.st.db.Update(func(tx *bolt.Tx) error {
		if rec != nil {
			if err := errors.Join(f.st.put(tx, rec, true), f.prune(tx, rec)); err != nil {
				return err
			}
		}
		return f.tomb(tx, j.path, over)
	})
	if err == nil {
		f.o.Log("složka %s: %s se tu i jinde jmenuje %s", f.cfg().Name, j.path, q)
		f.queueScan(parents(q)...)
	}
	return err
}

func parents(p string) (out []string) {
	for p = path.Dir(p); p != "."; p = path.Dir(p) {
		out = append(out, p)
	}
	return
}

// dirAs založí podsložku pod použitelným názvem; původní smí zmizet, až je z ní všechno převzaté.
func (f *Folder) dirAs(root *os.Root, t task) error {
	c, ok := f.chosen(t.at)
	if !ok {
		return errRetry
	}
	q := c.under(t.path)
	if err := root.MkdirAll(filepath.FromSlash(q), 0o755); err != nil {
		return err
	}
	f.queueScan(append(parents(q), q)...)
	return f.st.db.Update(func(tx *bolt.Tx) error {
		for _, x := range offers(tx, t.path) {
			if x != t.path && alive(needs(tx, x)) {
				return errBlocked
			}
		}
		return f.tomb(tx, t.path, needs(tx, t.path))
	})
}
