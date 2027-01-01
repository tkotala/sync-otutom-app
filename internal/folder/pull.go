package folder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

type verb int

const (
	doNothing verb = iota
	doMerge        // stejný obsah nebo překonaná nabídka, jen upravit index
	doApply        // převzít cizí obsah
	doWait         // rozhodnout musí druhé zařízení, nebo to režim složky nedovoluje
)

type decision struct {
	do       verb
	e        Entry   // co má být výsledkem
	v        Version // verze výsledku; při conflict se ještě zvýší
	conflict bool
	keep     bool // místní soubor prohrál souběžnou změnu a zůstane jako konfliktní kopie
	peers    []string
	rec      *record
	old      string // kde v koši leží přepsaná podoba
}

var (
	errRetry   = errors.New("stav se mezitím změnil")
	errBlocked = errors.New("čeká na jinou změnu")
	errNoPeer  = errors.New(waitPeer)
)

const waitPeer = "čekám na zařízení"

// decide porovná místní stav cesty se vším, co nabízejí ostatní.
func (f *Folder) decide(tx *bolt.Tx, p string) decision {
	return f.choose(get(tx, p), needs(tx, p))
}

func (f *Folder) choose(l *record, all []remote) decision {
	d := decision{rec: l}
	if len(all) == 0 {
		return d
	}
	if ignored(all[0].Path, f.cfg().Ignore) {
		d.do = doWait
		return d
	}
	var rest []remote
	if l != nil {
		d.e, d.v = l.Entry, l.V
	}
	for _, r := range all {
		c := r.V.cmp(d.v)
		switch {
		case d.v == nil && !r.Del, d.v != nil && r.key() != d.e.key() && c != older && c != equal:
			rest = append(rest, r)
			continue
		case c == newer: // i smazání něčeho, co tu nikdy nebylo
			d.e, d.v = r.Entry, r.V
		case c == concurrent: // stejný obsah z obou stran
			d.v = d.v.join(r.V)
			if r.Mod > d.e.Mod {
				d.e.Mod, d.e.By = r.Mod, r.By
			}
		}
		d.do = doMerge
	}
	if d.do == doMerge {
		return d // po sloučení se rozhodne znovu
	}
	// Mezi nabídkami platí jen ty, které jiná nepřekonává.
	top := slices.DeleteFunc(slices.Clone(rest), func(r remote) bool {
		return slices.ContainsFunc(rest, func(q remote) bool { return q.V.cmp(r.V) == newer })
	})
	d.do = doWait
	if f.cfg().Mode == Send {
		return d
	}
	for i := range top {
		r := &top[i]
		clash := l != nil && r.V.cmp(l.V) == concurrent
		if clash && !l.Local && !wins(&r.Entry, &l.Entry) {
			continue
		}
		if d.do == doApply && !wins(&r.Entry, &d.e) {
			continue
		}
		d.do, d.e, d.conflict, d.v = doApply, r.Entry, clash, r.V
		if clash {
			d.v = l.V.join(r.V)
		}
	}
	if d.do == doApply {
		d.keep = d.conflict && l.file()
		k := d.e.key()
		for _, r := range rest {
			if r.key() == k {
				d.peers = append(d.peers, r.peer)
			}
		}
	}
	return d
}

type plan struct {
	dirs, files, dels, rmdirs []task
	merge                     []string
	asDirs                    []task            // podsložky, které tu mají dostat jiný název
	stuck                     map[string]*Stuck // co tu nemůže být a uživatel o tom ještě nerozhodl
	chosen                    map[string]bool   // rozhodnuté, ale ještě ne celé převzaté
	files64, bytes            int64
}

type task struct {
	path string
	size int64
	key  string
	at   string // viz job.at
	del  bool
}

// look projde všechny nabídky a roztřídí je.
func (f *Folder) look() (*plan, error) {
	if err := f.step("nabídky"); err != nil {
		return nil, err
	}
	p := &plan{stuck: map[string]*Stuck{}, chosen: map[string]bool{}}
	pending := map[string]bool{} // obsah, který se teprve vytvoří
	stuck, failing := map[string]bool{}, map[string]bool{}
	f.mu.Lock()
	for q, b := range f.back {
		stuck[q] = b.n >= 3
		failing[q] = stuck[q] && f.probs[q] != "" // zkouší se dál, ale kvůli němu složka nevypadá, že přenáší
	}
	f.mu.Unlock()
	hard := f.hard()
	err := f.st.db.View(func(tx *bolt.Tx) error {
		ch := choices(tx)
		c := tx.Bucket(bNeed).Cursor()
		var cur string
		var list []remote
		done := func() {
			if len(list) == 0 {
				return
			}
			d := f.choose(get(tx, cur), list)
			switch d.do {
			case doMerge:
				p.merge = append(p.merge, cur)
			case doApply:
				t := task{path: cur, size: d.e.Size, key: d.e.key(), del: d.e.Del}
				if !d.e.Del && (d.rec == nil || d.rec.Del) {
					if at, why := f.blocked(cur, hard, ch); at != "" {
						switch act := ch[at].Act; {
						case act == Skip:
							list = list[:0]
							return
						case act != Rename || ch[at].Done || f.cfg().Mode != Both:
							stuckAdd(p.stuck, at, why, cur, &d.e, list)
							list = list[:0]
							return
						}
						t.at = at
						p.chosen[at] = true
					}
				}
				if !failing[cur] {
					p.files64++
					p.bytes += d.e.Size
				}
				switch {
				case d.e.Dir && t.at != "":
					p.asDirs = append(p.asDirs, t)
				case d.e.Dir:
					p.dirs = append(p.dirs, t)
				case !d.e.Del:
					p.files = append(p.files, t)
					pending[t.key] = pending[t.key] || !stuck[cur]
				case d.rec != nil && d.rec.Dir:
					p.rmdirs = append(p.rmdirs, t)
				default:
					if d.rec != nil {
						t.key = d.rec.key()
					}
					p.dels = append(p.dels, t)
				}
			}
			list = list[:0]
		}
		for k, v := c.First(); k != nil; k, v = c.Next() {
			i := bytes.IndexByte(k, 0)
			if i < 0 {
				continue
			}
			if string(k[:i]) != cur {
				done()
				cur = string(k[:i])
			}
			r := remote{peer: string(k[i+1:])}
			if err := json.Unmarshal(v, &r.Entry); err != nil {
				return err
			}
			r.Path = cur
			list = append(list, r)
		}
		done()
		return nil
	})
	// Smazání počká, dokud se jeho obsah někde vytváří: může to být přejmenování.
	p.dels = slices.DeleteFunc(p.dels, func(t task) bool { return pending[t.key] })
	slices.Reverse(p.rmdirs) // nejdřív vnořené
	slices.Reverse(p.asDirs)
	return p, err
}

// pull provede, co jde. Soubory se stahují na pozadí; vrací, za jak dlouho to zkusit znovu.
func (f *Folder) pull() time.Duration {
	start := time.Now()
	for _, ch := range []chan struct{}{f.wakePull, f.idle} { // všechno nové uvidí tohle kolo
		select {
		case <-ch:
		default:
		}
	}
	// Dokud se složka porovnává, nic se nestahuje a nabídky slouží jen k číslům na obrazovce. Zprávy ale chodí po každém
	// zápisu a projít desetitisíce nabídek trvá i vteřinu.
	if wait := time.Minute - time.Since(f.looked); !f.whole.Load() && wait > 0 {
		return wait
	}
	p, err := f.look()
	f.looked, f.lookCost = time.Now(), time.Since(start)
	if err != nil {
		f.setErr(err)
		return 0
	}
	compared := f.whole.Load()
	f.mu.Lock()
	n := &f.need
	n.files, n.bytes = p.files64, p.bytes
	if p.files64 == 0 && len(f.inflight) == 0 {
		if n.doneFiles > n.doneLogs { // o samotných lozích nepsat, jinak by si je zařízení posílala pořád dokola
			f.o.Log("složka %s: hotovo, %d změn, %d B, ze sítě %d B", f.cfg().Name, n.doneFiles, n.doneBytes, f.recv.Swap(0))
		}
		if n.doneFiles > 0 {
			f.lastDone = time.Now()
		}
		n.doneFiles, n.doneBytes, n.doneLogs = 0, 0, 0
	}
	n.waiting = 0
	f.mu.Unlock()
	f.setStuck(p)

	root, err := f.open()
	if err != nil {
		if !errors.Is(err, errDead) {
			f.setErr(err)
		}
		return 0
	}
	defer root.Close()
	if !compared {
		return time.Minute // konec porovnání se ozve sám
	}
	if len(p.merge) > 0 {
		if err := f.merge(root, p.merge); err != nil {
			return time.Second
		}
	}
	again := len(p.merge) > 0
	if short := f.short() > 0; !again && (f.o.manual || short || time.Since(f.swept) > time.Minute) {
		f.swept = time.Now()
		age := f.o.partAge
		if short { // místo je potřeba hned
			age = 0
		}
		f.sweep(root, p.files, age)
	}
	f.queued = false
	f.resumeFirst(root, p.files)
	p.files = f.logsLast(p.files)
	small := func(list []task, do func(task) error) {
		for _, t := range list {
			if f.held(t.path) || f.stopped() {
				continue
			}
			if f.after(t, do(t)) {
				again = true
			}
		}
	}
	apply := func(t task) error { return f.apply(root, t.path, nil) }
	small(p.dirs, apply)
	for _, t := range p.files {
		if f.stopped() || f.replan(start) {
			again = true
			break
		}
		if f.held(t.path) || !f.begin(t) {
			continue
		}
	}
	small(p.dels, apply)
	small(p.rmdirs, apply)
	small(p.asDirs, func(t task) error { return f.dirAs(root, t) })
	f.tell()
	if again {
		return 10 * time.Millisecond
	}
	return f.nextRetry()
}

// resumeFirst dá dopředu velké soubory, které už jsou zčásti stažené.
func (f *Folder) resumeFirst(root *os.Root, files []task) {
	if !slices.ContainsFunc(files, func(t task) bool { return t.size >= f.o.big }) {
		return
	}
	parts := map[string]bool{}
	for _, d := range entries(root, tmpDir) {
		parts[d.Name()] = true
	}
	order := func(t task) int {
		if t.size >= f.o.big && parts[partName(t.key)] {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(files, func(a, b task) int { return order(a) - order(b) })
}

// short vrátí, kolik místa chybí největšímu čekajícímu souboru.
func (f *Folder) short() (n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shortLocked()
}

func (f *Folder) shortLocked() (n int64) {
	for _, b := range f.back {
		n = max(n, b.short)
	}
	return
}

// replan: mezitím přišel nový index, plán nemusí platit. Procházet nabídky po každé zprávě by bylo drahé.
func (f *Folder) replan(since time.Time) bool {
	return len(f.wakePull) > 0 && (f.o.manual || time.Since(since) > max(2*time.Second, 20*f.lookCost))
}

// held: cesta se právě zpracovává nebo čeká na další pokus.
func (f *Folder) held(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inflight[p] != nil {
		return true
	}
	b := f.back[p]
	if b != nil && b.hard {
		return true
	}
	if b == nil || time.Now().After(b.until) {
		return false
	}
	if b.why == waitPeer {
		f.need.waiting++
	}
	return true
}

func (f *Folder) nextRetry() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := time.Minute
	if f.queued { // velký soubor jiné složky se neozve
		next = 5 * time.Second
	}
	for _, b := range f.back {
		if d := time.Until(b.until); d > 0 {
			next = min(next, d+10*time.Millisecond)
		}
	}
	return next
}

// after zapíše výsledek; true = stojí za to hned pokračovat.
func (f *Folder) after(t task, err error) bool {
	switch {
	case err == nil:
		f.mu.Lock()
		delete(f.back, t.path)
		delete(f.probs, t.path)
		f.need.files = max(0, f.need.files-1)
		f.need.bytes = max(0, f.need.bytes-t.size)
		f.need.doneFiles++
		if f.isLog(t.path) {
			f.need.doneLogs++
		}
		f.need.doneBytes += t.size
		f.mu.Unlock()
		return true
	case errors.Is(err, errDead), f.dead.Load(), errors.Is(err, context.Canceled):
		return false
	case errors.Is(err, errGone): // chyba celé složky, ne každého souboru zvlášť
		f.setErr(err)
		return false
	}
	refused := !t.del && nameError(t.path, err)
	if refused && t.at != "" { // ani nový název neprošel, ať uživatel rozhodne jinak
		f.st.db.Update(func(tx *bolt.Tx) error { return dropChoice(tx, t.at) })
	}
	f.mu.Lock()
	b := f.back[t.path]
	if b == nil {
		b = &backoff{}
		f.back[t.path] = b
	}
	b.n++
	wait := time.Second << min(b.n, 6)
	if errors.Is(err, errRetry) || errors.Is(err, errChanged) {
		wait = f.o.racy / 4 * time.Duration(min(b.n, 40))
	}
	b.why, b.short, b.hard = err.Error(), 0, refused
	if refused {
		b.why = "systém tenhle název nedovoluje"
		delete(f.probs, t.path)
		f.mu.Unlock()
		poke(f.wakePull)
		return false
	}
	var full *spaceError
	if errors.As(err, &full) {
		b.short, wait = full.missing, time.Minute
		if full.rescans != f.rescans { // mezitím uživatel nechal porovnat znovu, místo už být může
			wait = 0
			poke(f.wakePull)
		}
	}
	b.until = time.Now().Add(wait)
	if err == errNoPeer {
		f.need.waiting++
	}
	f.mu.Unlock()
	quiet := errors.Is(err, errRetry) || errors.Is(err, errChanged)
	if err != errNoPeer && full == nil && (b.n >= 3 && !quiet || b.n >= 30) {
		f.problem(t.path, err.Error())
	}
	return false
}

// begin zařadí soubor ke stažení; čeká na volné místo.
func (f *Folder) begin(t task) bool {
	j := &job{path: t.path, size: t.size, key: t.key, at: t.at}
	big := t.size >= f.o.big
	if big { // velké jeden po druhém, ať je každý co nejdřív celý
		select {
		case f.o.Big <- struct{}{}:
		default:
			f.queued = true
			return false
		}
	}
	f.mu.Lock()
	twin := false
	for _, x := range f.inflight {
		twin = twin || x.key == t.key
	}
	if twin && t.size > 0 { // stejný obsah stačí stáhnout jednou; jakmile tu je, kopíruje se na místě
		f.mu.Unlock()
		here := false
		f.st.db.View(func(tx *bolt.Tx) error { here = len(f.same(tx, t.key, t.path)) > 0; return nil })
		if !here {
			if big {
				<-f.o.Big
			}
			return false
		}
		f.mu.Lock()
	}
	f.inflight[t.path] = j
	full := len(f.inflight) >= f.o.workers
	f.mu.Unlock()
	f.jobs.Add(1)
	run := func() {
		defer f.jobs.Done()
		err := f.fetchAndApply(j)
		f.mu.Lock()
		delete(f.inflight, t.path)
		last := len(f.inflight) == 0
		f.mu.Unlock()
		f.after(t, err)
		if big {
			<-f.o.Big
			poke(f.wakePull) // na řadě je další velký
		}
		if last {
			poke(f.idle)
		}
	}
	if f.o.manual {
		run()
		return true
	}
	go run()
	for full { // počkat na uvolnění
		select {
		case <-f.ctx.Done():
			return true
		case <-time.After(2 * time.Millisecond):
		}
		f.mu.Lock()
		full = len(f.inflight) >= f.o.workers
		f.mu.Unlock()
	}
	return true
}

func (f *Folder) fetchAndApply(j *job) error {
	root, err := f.open()
	if err != nil {
		return err
	}
	defer root.Close()
	if j.at != "" {
		return f.takeAs(root, j)
	}
	var d decision
	f.st.db.View(func(tx *bolt.Tx) error { d = f.decide(tx, j.path); return nil })
	if d.do != doApply || !d.e.file() || d.e.key() != j.key {
		return errRetry
	}
	if why := f.bad(j.path); why != "" { // dřív, než se kvůli tomu cokoli stáhne
		return errors.New(why)
	}
	if d.rec == nil || d.rec.Del {
		if err := f.tryName(root, j.path); err != nil {
			return err
		}
	}
	if ok, err := f.rename(root, &d); ok || err != nil {
		return err
	}
	if f.clash(j.path, "") == "" { // na místě leží něco, co index nezná: nejdřív to porovnat, možná je to ono
		if ok, err := f.matches(root, j.path, d.rec); err != nil {
			return err
		} else if !ok {
			unlock := f.lock.lock(fold(j.path))
			new, err := f.learn(root, j.path)
			if unlock(); err != nil {
				return err
			}
			if new { // už to přinesla jiná složka, rozhodnout znovu
				poke(f.wakePull)
				return errRetry
			}
			f.queueScan(j.path)
			return errChanged
		}
	}
	if !slices.ContainsFunc(d.peers, func(p string) bool { return f.reach(p, f.weight(&d.e)) }) {
		var local []string
		f.st.db.View(func(tx *bolt.Tx) error { local = f.same(tx, d.e.key(), d.e.Path); return nil })
		if len(local) == 0 && d.e.Size > 0 {
			return errNoPeer
		}
	}
	tmp := tmpDir + "/" + partName(d.e.key())
	defer f.lock.lock(tmp)()
	if err := f.fetch(root, j, &d, tmp); err != nil {
		return err
	}
	return f.apply(root, j.path, &prepared{tmp: tmp, key: d.e.key()})
}

// rename pozná přejmenování: stejný obsah leží na cestě, která se má smazat.
func (f *Folder) rename(root *os.Root, d *decision) (bool, error) {
	if d.rec != nil && !d.rec.Del {
		return false, nil
	}
	from := ""
	f.st.db.View(func(tx *bolt.Tx) error {
		for _, q := range f.same(tx, d.e.key(), d.e.Path) {
			if x := f.decide(tx, q); x.do == doApply && x.e.Del && !x.conflict {
				from = q
				break
			}
		}
		return nil
	})
	if from == "" || d.conflict {
		return false, nil
	}
	defer f.lock.lock(fold(from), fold(d.e.Path))()
	for _, p := range []string{from, d.e.Path} {
		if new, err := f.learn(root, p); new || err != nil {
			return false, err // běžná cesta rozhodne znovu
		}
	}
	var x, y decision
	f.st.db.View(func(tx *bolt.Tx) error { x, y = f.decide(tx, from), f.decide(tx, d.e.Path); return nil })
	if x.do != doApply || !x.e.Del || x.conflict || y.do != doApply || y.conflict || y.e.key() != x.rec.key() || y.rec != nil && !y.rec.Del {
		return false, nil
	}
	if ok, err := f.matches(root, from, x.rec); !ok || err != nil {
		return false, nil // běžná cesta si s tím poradí
	}
	if ok, err := f.matches(root, d.e.Path, y.rec); !ok || err != nil {
		if !f.fold || fold(from) != fold(d.e.Path) { // na místě už něco leží
			return false, nil
		}
	}
	if f.clash(d.e.Path, from) != "" {
		return false, nil
	}
	was, err := root.Lstat(filepath.FromSlash(from))
	if err != nil {
		return false, nil
	}
	if err := f.move(root, from, d.e.Path); err != nil {
		return false, nil
	}
	chg := movedTime(root, was, d.e.Path)
	if err := f.step("po přejmenování"); err != nil {
		return false, err
	}
	if err := errors.Join(syncDir(root, path.Dir(d.e.Path)), syncDir(root, path.Dir(from))); err != nil {
		return false, err
	}
	err = f.st.db.Update(func(tx *bolt.Tx) error {
		a := &record{Entry: x.e}
		b := &record{Entry: y.e, DMod: x.rec.DMod, DChg: chg}
		return errors.Join(f.st.put(tx, a, false), f.st.put(tx, b, false), f.prune(tx, a), f.prune(tx, b))
	})
	return err == nil, err
}

// same vrátí jiné živé cesty se stejným obsahem.
func (f *Folder) same(tx *bolt.Tx, key, not string) []string {
	var out []string
	c := tx.Bucket(bHash).Cursor()
	for k, _ := c.Seek([]byte(key)); bytes.HasPrefix(k, []byte(key)) && len(out) < 20; k, _ = c.Next() {
		if p := string(k[len(key):]); p != not {
			out = append(out, p)
		}
	}
	return out
}

// clash najde jinou živou cestu, kterou systém bez velikosti písmen nerozliší; prochází i nadřazené složky.
func (f *Folder) clash(p, except string) (found string) {
	if !f.fold {
		return ""
	}
	f.st.db.View(func(tx *bolt.Tx) error {
		for q := p; q != "."; q = path.Dir(q) {
			if o := string(tx.Bucket(bFold).Get([]byte(fold(q)))); o != "" && o != q && o != except {
				found = o
				return nil
			}
		}
		return nil
	})
	return
}

// fetch připraví celý ověřený obsah v dočasném souboru.
func (f *Folder) fetch(root *os.Root, j *job, d *decision, tmp string) error {
	e := &d.e
	if err := root.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	file, err := root.OpenFile(filepath.FromSlash(tmp), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	n := e.blocks()
	todo := make([]int, 0, n)
	missing := int64(0)
	buf := make([]byte, min(blockSize(e.Size), e.Size))
	st, err := file.Stat()
	if err != nil {
		return err
	}
	for i := range n {
		h, off, size := e.block(i)
		if off+size <= st.Size() { // rozdělané z minula
			b := buf[:size]
			if _, err := file.ReadAt(b, off); err == nil {
				if s := sha256.Sum256(b); bytes.Equal(s[:], h) {
					j.have.Add(size)
					continue
				}
			}
		}
		todo = append(todo, i)
		missing += size
	}
	if err := f.room(j, missing); err != nil && missing > 0 {
		if st.Size() == 0 {
			file.Close()
			root.Remove(filepath.FromSlash(tmp))
		}
		return err
	}
	if len(todo) > 0 {
		if todo, err = f.copyLocal(root, j, e, file, todo, buf); err != nil {
			return err
		}
	}
	buf = nil
	if len(todo) > 0 {
		if err = f.download(j, e, d.peers, file, todo); err != nil {
			return err
		}
	}
	if err = file.Truncate(e.Size); err != nil {
		return err
	}
	if err = f.step("před fsync"); err != nil {
		return err
	}
	return file.Sync()
}

// copyLocal použije stejný obsah, který už ve složce je, a z předchozí verze souboru bloky, které se nezměnily.
func (f *Folder) copyLocal(root *os.Root, j *job, e *Entry, file *os.File, todo []int, buf []byte) ([]int, error) {
	var from []string
	f.st.db.View(func(tx *bolt.Tx) error { from = append(f.same(tx, e.key(), e.Path), e.Path); return nil })
	for _, q := range from {
		src, err := root.Open(filepath.FromSlash(q))
		if err != nil {
			continue
		}
		var left []int
		for _, i := range todo {
			h, off, size := e.block(i)
			b := buf[:size]
			_, err := src.ReadAt(b, off)
			if s := sha256.Sum256(b); err != nil && err != io.EOF || !bytes.Equal(s[:], h) {
				left = append(left, i)
				continue
			}
			if _, err := file.WriteAt(b, off); err != nil {
				src.Close()
				return nil, err
			}
			j.have.Add(size)
		}
		src.Close()
		if todo = left; len(todo) == 0 {
			break
		}
	}
	return todo, nil
}

func (f *Folder) download(j *job, e *Entry, peers []string, file *os.File, todo []int) error {
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	var mu sync.Mutex
	var first error
	bad, ups := map[string]int{}, map[string]int{}
	up := func(p string) int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.ups[p]
	}
	for _, p := range peers {
		ups[p] = up(p)
	}
	fail := func(err error) {
		mu.Lock()
		if first == nil {
			first = err
		}
		mu.Unlock()
		cancel()
	}
	var wg sync.WaitGroup
	for _, i := range todo {
		h, off, size := e.block(i)
		if f.paused() { // rozdělané zůstane, naváže se
			fail(errRetry)
			break
		}
		if !f.win.take(ctx, size) {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer f.win.give(size)
			var lost time.Time
			for {
				peer := ""
				mu.Lock()
				for _, p := range peers {
					if n := up(p); n != ups[p] { // pokračuje po pozastavení
						ups[p], bad[p] = n, 0
					}
					if bad[p] < 3 && f.reach(p, f.weight(e)) {
						peer = p
						break
					}
				}
				mu.Unlock()
				if peer == "" {
					if lost.IsZero() {
						lost = time.Now()
					}
					if !f.offered(e) { // soubor se mezitím změnil, starou podobu už nikdo nemá
						fail(errRetry)
						return
					}
					if f.o.manual || time.Since(lost) > 20*time.Second { // krátký výpadek přečkat bez nového ověřování
						fail(errNoPeer)
						return
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(200 * time.Millisecond):
					}
					continue
				}
				b, err := f.o.Net.Block(ctx, peer, BlockReq{Path: e.Path, Key: []byte(e.key()), Idx: i})
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					if s := sha256.Sum256(b); int64(len(b)) == size && bytes.Equal(s[:], h) {
						if _, err := file.WriteAt(b, off); err != nil {
							fail(err)
							return
						}
						j.have.Add(size)
						f.rate.Add(len(b))
						f.recv.Add(int64(len(b)))
						return
					}
					err = errStale
				}
				if errors.Is(err, errStale) || f.o.manual {
					mu.Lock()
					bad[peer]++
					mu.Unlock()
				} else {
					select { // spojení spadlo, za chvíli bude jiné
					case <-ctx.Done():
						return
					case <-time.After(50 * time.Millisecond):
					}
				}
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return f.ctx.Err()
}

// offered: tenhle obsah má složka pořád stáhnout.
func (f *Folder) offered(e *Entry) bool {
	var d decision
	f.st.db.View(func(tx *bolt.Tx) error { d = f.decide(tx, e.Path); return nil })
	return d.do == doApply && d.e.key() == e.key()
}

var errStale = errors.New("obsah už zařízení nemá")

// ErrStale vrací Net.Block, když druhá strana soubor s tímto obsahem nemá.
func ErrStale() error { return errStale }

// Serve přečte blok pro druhé zařízení. Vydává jen to, co je v indexu a na disku beze změny.
func (f *Folder) Serve(peer string, q BlockReq) ([]byte, error) {
	if !f.ready.Load() || f.paused() || !slices.Contains(f.cfg().Peers, peer) || !validPath(q.Path) {
		return nil, errStale
	}
	root, err := f.open()
	if err != nil {
		return nil, errStale
	}
	defer root.Close()
	var rec *record
	f.st.db.View(func(tx *bolt.Tx) error { rec = get(tx, q.Path); return nil })
	if rec == nil || rec.Local || !rec.file() || rec.key() != string(q.Key) || q.Idx < 0 || q.Idx >= rec.blocks() {
		return nil, errStale
	}
	h, off, size := rec.block(q.Idx)
	file, err := root.Open(filepath.FromSlash(q.Path))
	if err != nil {
		f.queueScan(q.Path)
		return nil, errStale
	}
	defer file.Close()
	b := make([]byte, size)
	if _, err = file.ReadAt(b, off); err != nil && err != io.EOF {
		f.queueScan(q.Path)
		return nil, errStale
	}
	if s := sha256.Sum256(b); !bytes.Equal(s[:], h) { // soubor se změnil, porovnat ho
		f.queueScan(q.Path)
		return nil, errStale
	}
	f.sent.Add(len(b))
	return b, nil
}

// window omezuje, kolik bajtů je naráz vyžádaných.
type window struct {
	mu        sync.Mutex
	size, max int64
	ch        chan struct{} // zavře se při každém uvolnění
}

func newWindow(n int64) *window { return &window{max: n, ch: make(chan struct{})} }

func (w *window) take(ctx context.Context, n int64) bool {
	for {
		w.mu.Lock()
		if w.size == 0 || w.size+n <= w.max {
			w.size += n
			w.mu.Unlock()
			return ctx.Err() == nil || !w.undo(n)
		}
		ch := w.ch
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-ch:
		}
	}
}

func (w *window) undo(n int64) bool { w.give(n); return true }

func (w *window) give(n int64) {
	w.mu.Lock()
	w.size -= n
	close(w.ch)
	w.ch = make(chan struct{})
	w.mu.Unlock()
}
