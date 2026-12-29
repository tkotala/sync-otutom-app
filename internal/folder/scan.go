package folder

import (
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

const (
	guardFiles = 10   // aspoň tolik zmizelých a zároveň čtvrtina složky,
	guardMany  = 1000 // nebo aspoň tolik, zastaví složku
	commitN    = 256
)

type scanner struct {
	missed  int // změny, o kterých se do té doby nevědělo
	f       *Folder
	r       *os.Root
	since   uint64 // záznamy mladší než začátek procházení se neposuzují
	seen    map[uint64]struct{}
	folded  map[uint64]struct{}        // jen na systému bez velikosti písmen
	names   map[string]map[string]bool // skutečné názvy ve složkách, tamtéž
	unknown map[string]bool            // sem se nedalo podívat, nic pod tím nechybí
	probs   map[string]bool            // potíže z tohoto procházení
	batch   []change
	bytes   int64
	started time.Time
	n       int
	again   []string
	turn    turn
	near    bool // na stejných souborech pracuje i jiná složka
}

type change struct {
	path string
	seq  uint64 // záznam, ze kterého se vycházelo; 0 = žádný
	st   fs.FileInfo
	h    []byte
	dir  bool
}

func sum(p string) uint64 { h := fnv.New64a(); h.Write([]byte(p)); return h.Sum64() }

// scan porovná zadané cesty s indexem a zapíše místní změny.
func (f *Folder) scan(paths []string) error {
	begin := time.Now()
	r, err := f.open()
	if err != nil {
		return err
	}
	defer r.Close()
	f.mu.Lock()
	if f.guard > 0 { // rozhodnutí se týká celé složky
		paths = []string{""}
	}
	f.scanning, f.hashed = true, 0
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.scanning = false
		f.mu.Unlock()
	}()
	s := &scanner{f: f, r: r, seen: map[uint64]struct{}{}, unknown: map[string]bool{}, probs: map[string]bool{}, started: time.Now(), turn: turn{f: f}, near: len(f.near()) > 0}
	if paths[0] == "" && !f.whole.Load() {
		s.turn.line = f.o.Locks.disks.of(diskOf(f.real))
		defer s.turn.pass(0)
	}
	if f.fold {
		s.folded, s.names = map[uint64]struct{}{}, map[string]map[string]bool{}
	}
	f.st.db.View(func(tx *bolt.Tx) error { s.since = lastSeq(tx); return nil })
	for _, p := range paths {
		if p == "" {
			s.dir("")
		} else if !ignored(p, f.cfg().Ignore) {
			s.path(p)
		}
		if f.dead.Load() {
			return errDead
		}
	}
	if err := s.flush(); err != nil {
		return err
	}
	if paths[0] == "" {
		s.tidy()
	}
	gone, err := s.gone(paths)
	if err != nil {
		return err
	}
	if len(gone) > 0 {
		if err := f.present(r); err != nil { // odpojeno uprostřed procházení
			return err
		}
		if err := s.remove(gone); err != nil {
			return err
		}
	} else if paths[0] == "" {
		f.mu.Lock()
		f.guard, f.gone, f.allow = 0, nil, false
		f.mu.Unlock()
	}
	if len(s.again) > 0 {
		again := s.again
		time.AfterFunc(f.o.racy, func() { f.noticed(again...) })
	}
	f.missed = s.missed + len(gone)
	first := paths[0] == "" && !f.whole.Swap(true)
	if first {
		f.mu.Lock()
		hashed := f.hashed
		f.mu.Unlock()
		f.o.Log("složka %s: porovnáno %d souborů a složek za %.1f s, znovu čteno %d, změn %d", f.cfg().Name, len(s.seen), time.Since(begin).Seconds(), hashed, s.n+len(gone))
	}
	if first && f.o.Changed != nil {
		f.o.Changed()
	}
	if first || s.n > 0 || len(gone) > 0 {
		poke(f.wakePull)
	}
	f.tell()
	return nil
}

func (s *scanner) settled(p string) {
	s.f.mu.Lock()
	s.f.settled(p)
	s.f.mu.Unlock()
}

func (s *scanner) skip(p string) { s.unknown[p] = true }

func (s *scanner) problem(p, why string) {
	s.probs[p] = true
	s.f.problem(p, why)
}

// closed: do podsložky se nejde podívat; uživatel to má vědět, jinak by v kopii tiše chyběla.
func (s *scanner) closed(p string, err error) {
	s.skip(p)
	switch {
	case p == "" || missing(err):
	case errors.Is(err, fs.ErrPermission):
		s.problem(p, "systém aplikaci do podsložky nepustí")
	default:
		s.problem(p, "podsložku nejde otevřít: "+err.Error())
	}
}

// tidy po celém procházení zapomene potíže, které už neplatí.
func (s *scanner) tidy() {
	f := s.f
	f.mu.Lock()
	defer f.mu.Unlock()
	for p := range f.scanned {
		if !s.probs[p] {
			delete(f.probs, p)
		}
	}
	f.scanned = s.probs
	f.coolDown()
}

// path projde jednu cestu; nejdřív ověří, že k ní nevede odkaz.
func (s *scanner) path(p string) {
	if !filepath.IsLocal(filepath.FromSlash(p)) { // „nul“ ve Windows: tady ležet nemůže
		s.settled(p)
		s.skip(p)
		return
	}
	parts := strings.Split(p, "/")
	for i := range parts {
		q := strings.Join(parts[:i+1], "/")
		st, err := s.r.Lstat(filepath.FromSlash(q))
		if missing(err) {
			s.settled(p)
			return
		}
		if err != nil {
			s.skip(p)
			return
		}
		if s.f.fold && !s.exact(q) {
			return
		}
		if i == len(parts)-1 {
			s.entry(q, st)
		} else if !st.IsDir() {
			return
		}
	}
}

// exact: systém bez velikosti písmen najde soubor i pod jiným názvem, platí ale jen ten skutečný.
func (s *scanner) exact(p string) bool {
	dir, base := path.Dir(p), path.Base(p)
	if s.names[dir][base] {
		return true
	}
	names, err := readNames(s.r, filepath.FromSlash(dir))
	if err != nil {
		return true
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	s.names[dir] = set
	if set[base] {
		return true
	}
	s.folded[sum(fold(p))] = struct{}{}
	for _, n := range names { // rovnou zapsat skutečný název
		if q := path.Join(dir, n); fold(q) == fold(p) && !ignored(q, s.f.cfg().Ignore) {
			if st, err := s.r.Lstat(filepath.FromSlash(q)); err == nil {
				s.entry(q, st)
			}
		}
	}
	return false
}

func (s *scanner) dir(p string) {
	name := p
	if p == "" {
		name = "."
	}
	d, err := s.r.Open(filepath.FromSlash(name))
	if err != nil {
		s.closed(p, err)
		return
	}
	list, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		s.closed(p, err)
	}
	for _, e := range list {
		if s.f.dead.Load() {
			return
		}
		q := path.Join(p, e.Name())
		if !utf8.ValidString(e.Name()) || strings.Contains(e.Name(), "\\") {
			s.problem(strings.ToValidUTF8(q, "�"), "název souboru nejde přenést")
			continue
		}
		if p != "" && e.Name() == ctlDir && e.IsDir() && !s.f.nested(p) { // vnořená složka se dřív synchronizovala zvlášť, teď už ne
			if n, size := dropParts(s.r, p); n > 0 {
				s.f.o.Log("složka %s: %s: smazáno %d rozdělaných stahování po dřívější synchronizaci, %d B", s.f.cfg().Name, p, n, size)
			}
		}
		if ignored(q, s.f.cfg().Ignore) {
			continue
		}
		st, err := e.Info()
		if missing(err) {
			continue
		}
		if err != nil {
			s.skip(q)
			continue
		}
		s.entry(q, st)
	}
}

func (s *scanner) entry(p string, st fs.FileInfo) {
	s.turn.pass(turnTime)
	if !filepath.IsLocal(filepath.FromSlash(p)) { // nul, con…: Windows je otevřít nedovolí
		s.skip(p)
		s.problem(p, "název tady systém nedovoluje")
		return
	}
	if !st.IsDir() && !st.Mode().IsRegular() { // odkazy a zařízení se nesynchronizují, smazání to ale není
		s.skip(p)
		s.problem(p, "odkaz na jiné místo, přenášejí se jen soubory a složky")
		return
	}
	s.seen[sum(p)] = struct{}{}
	if s.folded != nil {
		s.folded[sum(fold(p))] = struct{}{}
	}
	var rec *record
	s.f.st.db.View(func(tx *bolt.Tx) error { rec = get(tx, p); return nil })
	c := change{path: p, st: st, dir: st.IsDir()}
	if rec != nil {
		c.seq = rec.Seq
	}
	if st.IsDir() {
		s.settled(p)
		if rec == nil || !rec.Dir {
			s.add(c)
		}
		s.dir(p)
		return
	}
	if rec != nil && rec.file() {
		if rec.fresh(st) && (!s.near || !s.f.doubtful(p, rec, st)) {
			s.settled(p)
			return
		}
		if !s.f.isLog(p) && s.f.postpone(p, st) {
			return
		}
	}
	if s.f.isLog(p) && s.f.holdLog(p) {
		return
	}
	if s.turn.take() != nil {
		return // složka se zavírá
	}
	h, now, err := s.f.hash(s.r, p)
	switch {
	case missing(err):
		return // zmizel, vyřeší další procházení
	case errors.Is(err, errChanged): // právě se do něj píše
		s.again = append(s.again, p)
		return
	case err != nil:
		s.problem(p, "nejde přečíst: "+err.Error())
		return
	}
	s.f.solved(p)
	c.st, c.h = now, h
	s.bytes += now.Size()
	s.f.mu.Lock()
	s.f.hashed++
	s.f.mu.Unlock()
	s.add(c)
}

func (s *scanner) add(c change) {
	s.batch = append(s.batch, c)
	if len(s.batch) >= commitN || s.bytes > 256<<20 || time.Since(s.started) > 2*time.Second {
		if err := s.flush(); err != nil {
			s.f.o.Log("složka %s: index nejde uložit: %v", s.f.cfg().Name, err)
			s.batch = nil
		}
	}
}

func keys(batch []change) []string {
	out := make([]string, len(batch))
	for i, c := range batch {
		out[i] = fold(c.path)
	}
	return out
}

// flush zapíše nasbírané změny. Co se mezitím pohnulo, nechá na příště.
func (s *scanner) flush() error {
	f, batch := s.f, s.batch
	s.batch, s.bytes, s.started = nil, 0, time.Now()
	if len(batch) == 0 {
		return nil
	}
	defer f.lock.lock(keys(batch)...)()
	batch = slices.DeleteFunc(batch, func(c change) bool {
		st, err := s.r.Lstat(filepath.FromSlash(c.path))
		if err != nil || st.IsDir() != c.dir || !c.dir && (st.Size() != c.st.Size() || !st.ModTime().Equal(c.st.ModTime())) {
			s.again = append(s.again, c.path)
			return true
		}
		return false
	})
	if err := f.step("zápis změn"); err != nil {
		return err
	}
	twins := make([][]*record, len(batch))
	for i, c := range batch {
		twins[i] = f.twins(c.path)
	}
	n := 0
	var sent, same, taken []string // taken už do složky přinesla jiná, která se s ní překrývá
	err := f.st.db.Update(func(tx *bolt.Tx) error {
		n, sent, same, taken = 0, nil, nil, nil
		for i, c := range batch {
			old := get(tx, c.path)
			if old != nil && old.Seq != c.seq || old == nil && c.seq != 0 {
				s.again = append(s.again, c.path)
				continue
			}
			rec := &record{Entry: Entry{Path: c.path, Dir: c.dir, By: f.o.Name()}, Local: f.cfg().Mode == Recv}
			if !c.dir {
				rec.Size, rec.Mod, rec.Blocks, rec.DMod = c.st.Size(), c.st.ModTime().UnixNano(), c.h, f.diskTime(c.st)
				rec.DChg = changeTime(c.st)
				if age := time.Since(time.Unix(0, rec.DChg)); age >= 0 && age < min(f.o.racy, 10*time.Millisecond) {
					rec.DMod = 0 // totéž v rozlišení systémového času
				}
			}
			var was Version
			if old != nil {
				was = old.V
			}
			v, twin := was.after(twins[i], rec.key())
			if grown := v.cmp(was) == newer; old != nil && old.key() == rec.key() && (twin == nil || !grown) { // jen jiný čas na disku
				old.DMod, old.DChg = rec.DMod, rec.DChg
				if err := f.st.raw(tx, old); err != nil {
					return err
				}
				same = append(same, c.path)
				continue
			} else if twin != nil && grown {
				if rec.V, rec.By, rec.Mod = v, twin.By, twin.Mod; old != nil && old.key() == rec.key() {
					rec.Local = old.Local
				}
				if err := f.st.put(tx, rec, false); err != nil {
					return err
				}
				n++
				taken = append(taken, c.path)
				continue
			}
			rec.V = v
			if err := f.st.put(tx, rec, true); err != nil {
				return err
			}
			n++
			if !c.dir {
				sent = append(sent, c.path)
			}
		}
		return nil
	})
	s.n += n
	if err == nil {
		f.mu.Lock()
		s.missed += n - len(sent) - len(taken)
		for _, p := range sent {
			if f.hot[p] == nil { // o živém souboru se ví, i když se poslal až teď
				s.missed++
			}
			f.published(p)
			f.settled(p)
		}
		for _, p := range append(same, taken...) {
			f.settled(p)
		}
		f.mu.Unlock()
	}
	return err
}

// gone najde záznamy, které na disku chybí.
func (s *scanner) gone(paths []string) ([]*record, error) {
	f := s.f
	var out []*record
	err := f.st.db.View(func(tx *bolt.Tx) error {
		for _, p := range paths {
			if err := eachRecord(tx, p, func(r *record) error {
				if r.Del || r.Seq > s.since || ignored(r.Path, f.cfg().Ignore) {
					return nil
				}
				if _, ok := s.seen[sum(r.Path)]; ok {
					return nil
				}
				if covered(s.unknown, r.Path) {
					return nil
				}
				r.Blocks = nil // jen kvůli paměti
				out = append(out, r)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(out, func(r *record) bool { return !s.reallyGone(r.Path) }), nil
}

func (s *scanner) reallyGone(p string) bool {
	if _, ok := s.seen[sum(p)]; ok {
		return false
	}
	_, err := s.r.Lstat(filepath.FromSlash(p))
	if missing(err) {
		return true
	}
	if err == nil && s.folded != nil { // existuje jen pod názvem s jinou velikostí písmen
		_, other := s.folded[sum(fold(p))]
		return other
	}
	return false
}

func (s *scanner) remove(gone []*record) error {
	f := s.f
	files, total, list := 0, int64(0), &Gone{}
	there := map[string]bool{} // smazané na jiném zařízení, tam pojistka už rozhodla
	for _, r := range gone {
		if f.abroad(r.Path) {
			there[r.Path] = true
		}
	}
	f.st.db.View(func(tx *bolt.Tx) error {
		total = getNum(tx, "files")
		for _, r := range gone {
			// Už rozhodnuto jinde: druhé zařízení tenhle soubor smazalo, ptát se znovu by nic nezměnilo.
			if now := get(tx, r.Path); now != nil && slices.ContainsFunc(needs(tx, r.Path), func(q remote) bool { return q.Del && q.V.cmp(now.V) == newer }) {
				there[r.Path] = true
			}
			// Přesun a přejmenování mazání není: stejný obsah leží jinde ve složce.
			if now := get(tx, r.Path); r.file() && now != nil && !there[r.Path] && !slices.ContainsFunc(f.same(tx, now.key(), r.Path), func(q string) bool { return !s.reallyGone(q) }) {
				files++
				list.add(r.Path, now.Size, now.Mod)
			}
		}
		return nil
	})
	list.done()
	f.mu.Lock()
	if time.Since(f.goneAt) > 10*time.Minute { // pomalé mazání po částech se sčítá
		f.goneAt, f.goneN = time.Now(), 0
	}
	all := files + f.goneN
	stop := files > 0 && !f.allow && (all >= guardMany || all >= guardFiles && int64(all)*4 >= total+int64(f.goneN))
	if stop {
		f.guard, f.gone = files, list
	} else {
		f.guard, f.gone, f.goneN = 0, nil, all
	}
	if f.allow {
		f.goneN = 0
	}
	f.mu.Unlock()
	if stop {
		f.o.Log("složka %s: naráz zmizelo %d souborů z %d, čekám na rozhodnutí", f.cfg().Name, files, total)
		gone = slices.DeleteFunc(gone, func(r *record) bool { return !there[r.Path] })
	}
	for len(gone) > 0 {
		part := gone[:min(commitN, len(gone))]
		gone = gone[len(part):]
		if err := s.removeSome(part); err != nil {
			return err
		}
	}
	if !stop {
		f.mu.Lock()
		f.allow = false
		f.mu.Unlock()
	}
	return nil
}

func (s *scanner) removeSome(part []*record) error {
	f := s.f
	k := make([]string, len(part))
	for i, r := range part {
		k[i] = fold(r.Path)
	}
	defer f.lock.lock(k...)()
	if err := f.step("zápis smazání"); err != nil {
		return err
	}
	part = slices.DeleteFunc(slices.Clone(part), func(r *record) bool { return !s.reallyGone(r.Path) })
	if err := f.present(s.r); err != nil {
		return err
	}
	twins := make([][]*record, len(part))
	for i, r := range part {
		twins[i] = f.twins(r.Path)
	}
	return f.st.db.Update(func(tx *bolt.Tx) error {
		for i, r := range part {
			now := get(tx, r.Path)
			if now == nil || now.Seq != r.Seq {
				continue
			}
			d := &record{Entry: Entry{Path: r.Path, Del: true, Mod: time.Now().UnixNano(), By: f.o.Name()}, Local: f.cfg().Mode == Recv}
			var same *record
			if d.V, same = now.V.after(twins[i], "x"); same != nil {
				d.By, d.Mod = same.By, same.Mod
			}
			if err := f.st.put(tx, d, same == nil || d.V.cmp(now.V) != newer); err != nil {
				return err
			}
		}
		return nil
	})
}

// Decide odpoví na pojistku: smazat i na ostatních zařízeních, nebo zmizelé soubory obnovit.
func (f *Folder) Decide(remove bool) error {
	f.mu.Lock()
	n := f.guard
	f.mu.Unlock()
	if n == 0 || !f.ready.Load() {
		return errors.New("není o čem rozhodovat")
	}
	if remove {
		f.o.Log("složka %s: mazání %d souborů potvrzeno", f.cfg().Name, n)
		f.mu.Lock()
		f.allow, f.guard, f.gone = true, 0, nil
		f.mu.Unlock()
		f.queueScan("")
		return nil
	}
	if err := f.restore(); err != nil {
		return err
	}
	f.mu.Lock()
	f.guard, f.gone = 0, nil
	f.mu.Unlock()
	f.o.Log("složka %s: zmizelé soubory se obnoví z ostatních zařízení", f.cfg().Name)
	f.Rescan()
	return nil
}

// restore zapomene, že chybějící soubory tu byly, a řekne si znovu o celé indexy.
func (f *Folder) restore() error {
	r, err := f.open()
	if err != nil {
		return err
	}
	defer r.Close()
	var lost []string
	err = f.st.db.View(func(tx *bolt.Tx) error {
		return eachRecord(tx, "", func(rec *record) error {
			if rec.Del || ignored(rec.Path, f.cfg().Ignore) {
				return nil
			}
			if _, err := r.Lstat(filepath.FromSlash(rec.Path)); missing(err) {
				lost = append(lost, rec.Path)
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	if err = f.present(r); err != nil {
		return err
	}
	return f.st.db.Update(func(tx *bolt.Tx) error {
		for _, p := range lost {
			if err := f.st.forget(tx, p); err != nil {
				return err
			}
		}
		for _, p := range f.cfg().Peers {
			if err := errors.Join(dropNeeds(tx, p), putTracker(tx, p, tracker{})); err != nil {
				return fmt.Errorf("index: %w", err)
			}
		}
		return nil
	})
}
