package folder

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	srv "github.com/tkotala/sync-otutom-app/internal/remote"
	bolt "go.etcd.io/bbolt"
)

// Server propojuje složku s adresářem na serveru, kde Sync OtuTom neběží. Porovnává tři stavy:
// místní index, výpis serveru a base = co bylo naposledy na obou stranách. Návrh: ARCHITEKTURA, oddíl 13.
type Server struct {
	f       *Folder
	o       ServerOptions
	db      *bolt.DB
	mu      sync.Mutex
	round   sync.Mutex
	state   string
	guard   int
	gone    *Gone  // které to jsou, k prohlédnutí před rozhodnutím
	where   string // odkud soubory zmizely
	allow   bool
	left    need
	flying  map[string]*job
	probs   map[string]string
	last    time.Time
	exact   bool // zkoušky: nikdy nevěřit shodné velikosti a času
	racy    time.Duration
	stuck   map[string]bool // názvy, u kterých server velikost písmen nezachová; mění jen srovnání
	cleaned string
}

type ServerOptions struct {
	DB      string
	Name    string // jak se server jmenuje v konfliktních kopiích a v logu
	Where   string // totožnost adresáře; při změně se začíná znovu
	Mode    string // Both, Send = jen nahrávat, Recv = jen stahovat
	Workers int
	Log     func(format string, a ...any)
}

var (
	bBase  = []byte("base")
	bAside = []byte("stranou")

	ErrNoMarker = errors.New("na serveru chybí značka složky, disk tam možná není připojený")
	ErrOther    = errors.New("v tomhle adresáři na serveru už je jiná složka")
	ErrMany     = errors.New("naráz zmizelo hodně souborů, čeká se na rozhodnutí")
	ErrStopped  = errors.New("pozastaveno")
)

// base je stav, který byl naposledy na obou stranách.
type base struct {
	Key  []byte `json:"k,omitempty"`
	Dir  bool   `json:"d,omitempty"`
	Size int64  `json:"s,omitempty"`
	Mod  int64  `json:"m,omitempty"` // jak je hlásí server
	Tag  string `json:"t,omitempty"`
}

func OpenServer(f *Folder, o ServerOptions) (*Server, error) {
	if err := os.MkdirAll(filepath.Dir(o.DB), 0o700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(o.DB, 0o600, &bolt.Options{Timeout: 5 * time.Second, NoFreelistSync: true, FreelistType: bolt.FreelistMapType})
	if err != nil {
		return nil, err
	}
	db.MaxBatchDelay = 5 * time.Millisecond
	s := &Server{f: f, o: o, db: db, flying: map[string]*job{}, probs: map[string]string{}, racy: 5 * time.Second}
	if s.o.Workers <= 0 {
		s.o.Workers = 1
	}
	who := []byte(f.cfg().ID + "\n" + o.Where)
	err = db.Update(func(tx *bolt.Tx) error {
		m, err := tx.CreateBucketIfNotExists(bMeta)
		if err != nil {
			return err
		}
		if !bytes.Equal(m.Get([]byte("who")), who) && tx.Bucket(bBase) != nil {
			if err := tx.DeleteBucket(bBase); err != nil {
				return err
			}
		}
		_, err = tx.CreateBucketIfNotExists(bBase)
		_, err2 := tx.CreateBucketIfNotExists(bAside)
		return errors.Join(err, err2, m.Put([]byte("who"), who))
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close počká na rozdělané kolo; to se ukončí přes svůj ctx.
func (s *Server) Close() error {
	s.round.Lock()
	defer s.round.Unlock()
	return s.db.Close()
}

// Forget zapomene, co bylo na obou stranách. Další kolo slučuje a nic nemaže.
func (s *Server) Forget() error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(bBase); err != nil {
			return err
		}
		_, err := tx.CreateBucket(bBase)
		return err
	})
}

func (s *Server) save(p string, b *base) error {
	return s.db.Batch(func(tx *bolt.Tx) error {
		if b == nil {
			return tx.Bucket(bBase).Delete([]byte(p))
		}
		j, _ := json.Marshal(b)
		return tx.Bucket(bBase).Put([]byte(p), j)
	})
}

func seen(key string, i srv.Info) *base {
	return &base{Key: []byte(key), Dir: i.Dir, Size: i.Size, Mod: i.Mod.UnixNano(), Tag: i.Tag}
}

// same: na serveru je pořád to, co tam bylo při posledním srovnání.
func (b *base) same(i *srv.Info) bool {
	if b.Dir || i.Dir {
		return b.Dir && i.Dir
	}
	if b.Size != i.Size || b.Tag != "" && i.Tag != "" && b.Tag != i.Tag {
		return false
	}
	if b.Mod == i.Mod.UnixNano() {
		return true
	}
	// Staré FTP servery u souborů nad půl roku hlásí jen den.
	day := i.Mod.UTC().Truncate(24 * time.Hour)
	return i.Rough && day.Equal(i.Mod) && time.Since(day) > 90*24*time.Hour && time.Unix(0, b.Mod).UTC().Truncate(24*time.Hour).Equal(day)
}

// Co se s cestou udělá.
type act int

const (
	actNone act = iota
	actForget
	actDown    // stáhnout ze serveru
	actUp      // nahrát na server
	actDelHere // místní do archivu
	actDelThere
	actMeet      // je na obou stranách jinak: porovnat obsah, případně konflikt
	actCaseHere  // liší se jen velikost písmen v názvu: přejmenovat tady podle serveru
	actCaseThere // a na serveru podle zařízení
)

type item struct {
	p    string
	to   string // actCase: nový název
	do   act
	rec  *record // místní stav, nil = nezná nebo smazaný
	info *srv.Info
	b    *base
}

// decideServer je celé rozhodování; tabulka je v ARCHITEKTURA, oddíl 13.
func decideServer(rec *record, info *srv.Info, b *base, mode string) act {
	live := rec != nil && !rec.Del
	here := live // změna proti base
	if b != nil {
		// Záznam, který index vůbec nezná, není smazání: index mohl vzniknout znovu.
		here = live && (rec.Dir != b.Dir || !rec.Dir && rec.key() != string(b.Key)) || rec != nil && rec.Del
		if rec == nil {
			b = nil
		}
	}
	there := info != nil
	if b != nil {
		there = info == nil || !b.same(info)
	}
	do := actNone
	switch {
	case !live && info == nil:
		if b != nil || rec == nil {
			do = actForget
		}
	case live && info != nil:
		switch {
		case rec.Dir && info.Dir:
			if b == nil || !b.Dir {
				do = actMeet
			}
		case here && there:
			do = actMeet
		case here && rec.Dir != info.Dir: // nejdřív uvolnit místo, další kolo doplní
			do = actDelThere
		case there && rec.Dir != info.Dir:
			do = actDelHere
		case here:
			do = actUp
		case there:
			do = actDown
		}
	case live:
		do = actDelHere
		if here {
			do = actUp
		}
	default:
		do = actDelThere
		if b == nil || there {
			do = actDown
		}
	}
	// Jednosměrně: řídící strana přepíše, druhá se jen nečte zpátky.
	switch mode {
	case Send:
		switch do {
		case actDelHere:
			do = actUp
			if info != nil {
				do = actDelThere
			}
		case actDown:
			do = actNone
			if live { // na serveru to někdo změnil
				do = actUp
			}
		}
	case Recv:
		switch do {
		case actUp:
			do = actNone
		case actDelThere:
			do = actNone
		}
	}
	return do
}

type serverRound struct {
	s       *Server
	f       *Folder
	ctx     context.Context
	fs      srv.FS
	root    *os.Root
	mode    string
	sees    bool // výpis ukázal i skrytý adresář se značkou
	there   map[string]*srv.Info
	unknown map[string]bool
	twins   map[string]string // fold -> název, jen když server velikost písmen nerozlišuje
	probs   map[string]string
	archive string
	mu      sync.Mutex
	made    map[string]bool // adresáře, které na serveru určitě jsou
	moves   map[string][]*item
	n       atomic.Int64 // provedené změny
}

const serverTmp = tmpDir

// Round udělá jedno celé srovnání. more = něco se změnilo, má smysl brzy zopakovat.
func (s *Server) Round(ctx context.Context, server srv.FS) (more bool, err error) {
	s.round.Lock()
	defer s.round.Unlock()
	f := s.f
	if f.stopped() {
		return false, ErrStopped
	}
	root, err := f.open()
	if err != nil {
		return false, err
	}
	defer root.Close()
	r := &serverRound{s: s, f: f, ctx: ctx, fs: server, root: root, mode: s.o.Mode, there: map[string]*srv.Info{}, unknown: map[string]bool{},
		probs: map[string]string{}, made: map[string]bool{"": true}, moves: map[string][]*item{}}
	now := time.Now()
	var id [3]byte
	rand.Read(id[:])
	r.archive = ctlDir + "/archiv/" + now.Format("2006-01-02") + "/" + now.Format("15.04.05") + "-" + hex.EncodeToString(id[:])
	if f.cfg().Mode == Recv { // změny ze serveru by se odtud nikam nedostaly
		r.mode = Send
	}
	defer func() {
		s.mu.Lock()
		s.state, s.left, s.flying = "", need{}, map[string]*job{}
		if err == nil {
			s.probs, s.last = r.probs, time.Now()
		}
		s.mu.Unlock()
	}()
	s.setState(Comparing)
	if err = r.marker(true); err != nil {
		return false, err
	}
	if err = r.unfinished(); err != nil {
		return false, fmt.Errorf("server: %w", err)
	}
	if err = r.list(""); err != nil {
		return false, fmt.Errorf("výpis serveru: %w", err)
	}
	if !r.sees { // skryté soubory by vypadaly jako smazané
		return false, errors.New("server neukazuje skryté soubory, synchronizace by nebyla úplná")
	}
	plan, err := r.plan()
	if err != nil {
		return false, err
	}
	if err = r.check(plan); err != nil {
		return false, err
	}
	s.setState(Moving)
	err = r.run(plan)
	if err == nil {
		s.mu.Lock()
		s.allow = false
		s.mu.Unlock()
		r.tidy()
	}
	if r.n.Load() > 0 {
		poke(f.wakePull)
		f.tell()
	}
	return r.n.Load() > 0, err
}

func (s *Server) setState(v string) {
	s.mu.Lock()
	s.state = v
	s.mu.Unlock()
}

// marker ověří, že je na serveru opravdu tahle složka.
func (r *serverRound) marker(create bool) error {
	known := false
	r.s.db.View(func(tx *bolt.Tx) error {
		k, _ := tx.Bucket(bBase).Cursor().First()
		known = k != nil
		return nil
	})
	rd, err := r.fs.Open(r.ctx, markerFile)
	if errors.Is(err, fs.ErrNotExist) {
		if known || !create {
			return ErrNoMarker
		}
		// Že značka není, potvrdit i výpisem: chybový text serveru může klamat.
		if _, err := r.fs.Stat(r.ctx, markerFile); err == nil {
			return errors.New("značku složky na serveru nejde přečíst")
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := srv.MkdirAll(r.ctx, r.fs, ctlDir); err != nil {
			return fmt.Errorf("na server nejde zapisovat: %w", err)
		}
		j, _ := json.Marshal(marker{Folder: r.f.cfg().ID})
		tmp := markerFile + ".tmp"
		err := r.fs.Put(r.ctx, tmp, bytes.NewReader(j), int64(len(j)), time.Now())
		if err == nil {
			err = r.fs.Rename(r.ctx, tmp, markerFile)
		}
		if err != nil {
			return fmt.Errorf("na server nejde zapisovat: %w", err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(rd, 4096))
	if err = errors.Join(err, rd.Close()); err != nil {
		return err
	}
	var m marker
	if json.Unmarshal(b, &m) != nil || m.Folder != r.f.cfg().ID {
		return ErrOther
	}
	return nil
}

// folds: server nerozlišuje velikost písmen, jiný zápis názvu najde týž soubor.
func (r *serverRound) folds() bool {
	rd, err := r.fs.Open(r.ctx, ctlDir+"/SLOZKA.json")
	if err != nil {
		return false
	}
	io.Copy(io.Discard, io.LimitReader(rd, 4096))
	rd.Close()
	return true
}

func (r *serverRound) problem(p, why string) {
	r.mu.Lock()
	if len(r.probs) < 500 {
		r.probs[p] = why
	}
	r.mu.Unlock()
	r.s.mu.Lock()
	news := r.s.probs[p] != why
	if len(r.s.probs) < 500 {
		r.s.probs[p] = why
	}
	r.s.mu.Unlock()
	if news {
		r.s.o.Log("server %s: %s: %s", r.s.o.Name, p, why)
	}
}

func (r *serverRound) alive() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.f.stopped() {
		return ErrStopped
	}
	return nil
}

func (r *serverRound) list(dir string) error {
	if err := r.alive(); err != nil {
		return err
	}
	list, err := r.fs.List(r.ctx, dir)
	if errors.Is(err, fs.ErrPermission) && dir != "" {
		r.unknown[dir] = true
		r.problem(dir, "server do podsložky nepustí")
		return nil
	}
	if err != nil { // i zmizelá podsložka: výpis by nebyl úplný
		return err
	}
	for _, i := range list {
		p := path.Join(dir, i.Name)
		r.sees = r.sees || p == ctlDir
		if !utf8.ValidString(i.Name) || strings.ContainsAny(i.Name, "/\\") || i.Name == "" || i.Name == "." || i.Name == ".." || path.Join(dir, i.Name) != strings.TrimPrefix(dir+"/"+i.Name, "/") {
			r.problem(strings.ToValidUTF8(p, "�"), "název souboru nejde přenést")
			continue
		}
		if !validPath(p) || ignored(p, r.f.cfg().Ignore) {
			continue
		}
		if i.Odd {
			r.unknown[p] = true
			r.problem(p, "odkaz na jiné místo, přenášejí se jen soubory a složky")
			continue
		}
		r.there[p] = &i
		if i.Dir {
			if err := r.list(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *serverRound) plan() ([]*item, error) {
	items := map[string]*item{}
	at := func(p string) *item {
		if items[p] == nil {
			items[p] = &item{p: p}
		}
		return items[p]
	}
	for p, i := range r.there {
		at(p).info = i
		if i.Dir {
			r.made[p] = true
		}
	}
	err := r.s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bBase).ForEach(func(k, v []byte) error {
			b := &base{}
			if err := json.Unmarshal(v, b); err != nil {
				return err
			}
			at(string(k)).b = b
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	err = r.f.st.db.View(func(tx *bolt.Tx) error {
		return eachRecord(tx, "", func(rec *record) error {
			if rec.Del && items[rec.Path] == nil {
				return nil
			}
			at(rec.Path).rec = rec
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	folds := r.folds()
	var out []*item
	var held map[string]bool
	if folds {
		r.twins = map[string]string{}
		for p := range r.there {
			r.twins[fold(p)] = p
		}
		if out, held, err = r.recase(items); err != nil {
			return nil, err
		}
	}
	for p, it := range items {
		if covered(r.unknown, p) || covered(held, p) || ignored(p, r.f.cfg().Ignore) {
			continue
		}
		if it.do = decideServer(it.rec, it.info, it.b, r.mode); it.do == actNone {
			continue
		}
		out = append(out, it)
		if it.do == actDelThere && it.info != nil && !it.info.Dir && it.b != nil && it.b.same(it.info) {
			r.moves[string(it.b.Key)] = append(r.moves[string(it.b.Key)], it)
		}
	}
	// Mazání první a zdola nahoru, zbytek shora dolů: složky dřív než to, co je v nich.
	slices.SortFunc(out, func(a, b *item) int {
		x, y := a.do == actDelHere || a.do == actDelThere, b.do == actDelHere || b.do == actDelThere
		switch {
		case x && !y:
			return 1
		case y && !x:
			return -1
		case x:
			return strings.Compare(b.p, a.p)
		}
		return strings.Compare(a.p, b.p)
	})
	return out, nil
}

// check je pojistka proti hromadnému mazání v obou směrech.
func (r *serverRound) check(plan []*item) error {
	s := r.s
	total, here, there := 0, 0, 0
	s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bBase).ForEach(func(_, v []byte) error {
			if !bytes.Contains(v, []byte(`"d":true`)) {
				total++
			}
			return nil
		})
	})
	kept := map[string]bool{} // stejný obsah vzniká jinde: přesun, ne mazání
	for _, it := range plan {
		if it.do == actUp && it.rec.file() {
			kept[it.rec.key()] = true
		}
		if it.do == actDown && !it.info.Dir {
			kept[fmt.Sprint(it.info.Size, it.info.Mod.UnixNano())] = true
		}
	}
	lost, away := &Gone{}, &Gone{} // zmizelé ze serveru a zmizelé odsud
	for _, it := range plan {
		if it.b == nil || it.b.Dir {
			continue
		}
		if it.do == actDelHere && !kept[fmt.Sprint(it.b.Size, it.b.Mod)] {
			here++
			lost.add(it.p, it.b.Size, it.b.Mod)
		}
		if it.do == actDelThere && !kept[string(it.b.Key)] {
			there++
			away.add(it.p, it.b.Size, it.b.Mod)
		}
	}
	many := func(n int) bool { return n >= guardMany || n >= guardFiles && n*4 >= total }
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.guard
	s.guard, s.gone = 0, nil
	if s.allow || !many(here) && !many(there) {
		return nil
	}
	s.guard, s.where, s.gone = here, "server", lost
	if there > here {
		s.guard, s.where, s.gone = there, "tady", away
	}
	s.gone.done()
	if was != s.guard {
		s.o.Log("server %s: naráz zmizelo %d souborů z %d (%s), čekám na rozhodnutí", s.o.Name, s.guard, total, s.where)
	}
	return ErrMany
}

// Decide: smazat i na druhé straně, nebo zmizelé soubory obnovit z té, kde ještě jsou.
func (s *Server) Decide(remove bool) error {
	s.mu.Lock()
	n := s.guard
	if n > 0 && remove {
		s.allow, s.guard, s.gone = true, 0, nil
	}
	s.mu.Unlock()
	if n == 0 {
		return errors.New("není o čem rozhodovat")
	}
	if remove {
		return nil
	}
	if err := s.Forget(); err != nil {
		return err
	}
	s.mu.Lock()
	s.guard, s.gone = 0, nil
	s.mu.Unlock()
	return nil
}

func (r *serverRound) run(plan []*item) error {
	s := r.s
	s.mu.Lock()
	for _, it := range plan {
		if n, ok := it.size(); ok {
			s.left.files++
			s.left.bytes += n
		}
	}
	s.mu.Unlock()
	work := make(chan *item)
	var wg sync.WaitGroup
	var once sync.Once
	var fatal error
	stop := make(chan struct{})
	for range s.o.Workers {
		wg.Go(func() {
			for it := range work {
				if err := r.one(it); err != nil {
					once.Do(func() { fatal = err; close(stop) })
				}
			}
		})
	}
	feed := func(list []*item) {
		for _, it := range list {
			select {
			case work <- it:
			case <-stop:
				return
			}
		}
	}
	// Složky a mazání po jednom a v pořadí, soubory souběžně.
	var files, gone []*item
	for _, it := range plan {
		_, file := it.size()
		switch {
		case it.do == actDelHere || it.do == actDelThere:
			gone = append(gone, it)
		case file:
			files = append(files, it)
		default:
			if err := r.one(it); err != nil {
				close(work)
				return err
			}
		}
	}
	feed(files)
	close(work)
	wg.Wait()
	if fatal != nil {
		return fatal
	}
	if len(gone) == 0 {
		return nil
	}
	if err := r.marker(false); err != nil { // disk serveru se mohl mezitím odpojit
		return err
	}
	for _, it := range gone {
		if err := r.one(it); err != nil {
			return err
		}
	}
	return nil
}

// size vrátí, kolik se bude přenášet; ok = jde o přenos souboru.
func (it *item) size() (int64, bool) {
	switch {
	case it.do == actUp && it.rec.file():
		return it.rec.Size, true
	case (it.do == actDown || it.do == actMeet) && !it.info.Dir:
		return it.info.Size, true
	}
	return 0, false
}

// one provede jednu položku. Vrací jen chyby, po kterých nemá smysl pokračovat.
func (r *serverRound) one(it *item) error {
	if err := r.alive(); err != nil {
		return err
	}
	n, file := it.size()
	j := &job{path: it.p, size: n}
	if file {
		r.s.mu.Lock()
		r.s.flying[it.p] = j
		r.s.mu.Unlock()
		defer func() {
			r.s.mu.Lock()
			delete(r.s.flying, it.p)
			r.s.left.files--
			r.s.left.bytes -= n
			r.s.mu.Unlock()
		}()
	}
	var err error
	switch it.do {
	case actForget:
		return r.s.save(it.p, nil)
	case actUp:
		err = r.up(it, j)
	case actDown, actMeet:
		err = r.down(it, j)
	case actDelHere:
		err = r.delHere(it)
	case actDelThere:
		err = r.delThere(it)
	case actCaseHere:
		err = r.caseHere(it)
	case actCaseThere:
		err = r.caseThere(it)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errDead) || errors.Is(err, errGone):
		return err
	case errors.Is(err, errChanged) || errors.Is(err, errRetry):
		r.n.Add(1) // zkusit brzy znovu
		return nil
	}
	if a := r.alive(); a != nil {
		return a
	}
	if _, e := r.fs.Stat(r.ctx, markerFile); e != nil { // chyba není v souboru, ale ve spojení
		return fmt.Errorf("spojení se serverem: %w", e)
	}
	r.problem(it.p, strings.ToValidUTF8(err.Error(), "�"))
	return nil
}

// local ověří, že na místním disku je to, co čekáme.
func (r *serverRound) local(p string) (*record, error) {
	var rec *record
	r.f.st.db.View(func(tx *bolt.Tx) error { rec = get(tx, p); return nil })
	ok, err := r.f.matches(r.root, p, rec)
	if err != nil {
		return nil, err
	}
	if !ok {
		r.f.queueScan(p)
		return nil, errChanged
	}
	return rec, nil
}

func sameRecord(a, b *record) bool {
	if a == nil || a.Del || b == nil || b.Del {
		return (a == nil || a.Del) == (b == nil || b.Del)
	}
	return a.key() == b.key()
}

// stillThere ověří, že se soubor na serveru od výpisu nezměnil.
func (r *serverRound) stillThere(it *item) error {
	now, err := r.fs.Stat(r.ctx, it.p)
	if errors.Is(err, fs.ErrNotExist) {
		if it.info == nil {
			return nil
		}
		return errChanged
	}
	if err != nil {
		return err
	}
	if it.info == nil || !seen("", *it.info).same(&now) {
		return errChanged
	}
	return nil
}

func (r *serverRound) mkdir(p string) error {
	if p == "." {
		p = ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mkdirLocked(p)
}

func (r *serverRound) mkdirLocked(p string) error {
	if p == "." || r.made[p] {
		return nil
	}
	if err := r.mkdirLocked(path.Dir(p)); err != nil {
		return err
	}
	if err := r.fs.Mkdir(r.ctx, p); err != nil {
		return err
	}
	r.made[p] = true
	return nil
}

// archiveThere odloží soubor na serveru do archivu. Server neumí „přesuň, jen když je pořád stejný“, proto se
// kontroluje i po přesunu: co tam někdo právě zapsal, se vrátí na místo a řeší se znovu.
func (r *serverRound) archiveThere(it *item) error {
	to := r.archive + "/" + it.p
	if err := r.mkdir(path.Dir(to)); err != nil {
		return err
	}
	a := archived{Path: it.p, Was: *seen("", *it.info)}
	a.Was.Tag = "" // po přesunu může být jiný
	if err := r.s.note(to, &a); err != nil {
		return err
	}
	if err := r.fs.Rename(r.ctx, it.p, to); err != nil {
		return err
	}
	return r.settle(to, a)
}

// archived je zápis, že se soubor odkládá. Zůstane, když spojení spadne dřív, než se ověří, co se odložilo.
type archived struct {
	Path string `json:"p"`
	Was  base   `json:"w"`
	Back bool   `json:"b,omitempty"` // jen přejmenování přes jiný název: vždy vrátit pod Path
}

func (s *Server) note(to string, a *archived) error {
	return s.db.Batch(func(tx *bolt.Tx) error {
		if a == nil {
			return tx.Bucket(bAside).Delete([]byte(to))
		}
		j, _ := json.Marshal(a)
		return tx.Bucket(bAside).Put([]byte(to), j)
	})
}

func (r *serverRound) settle(to string, a archived) error {
	now, err := r.fs.Stat(r.ctx, to)
	if errors.Is(err, fs.ErrNotExist) { // na přesun nedošlo
		return r.s.note(to, nil)
	}
	if err != nil {
		return err
	}
	if !a.Back && a.Was.same(&now) {
		return r.s.note(to, nil)
	}
	if r.mkdir(path.Dir(a.Path)) != nil { // složka už tam být nemůže, vrátí se aspoň do kořene
		a.Path = conflictName(&Entry{Path: path.Base(a.Path), Mod: now.Mod.UnixNano(), By: r.s.o.Name})
	}
	err = r.fs.Rename(r.ctx, to, a.Path)
	if errors.Is(err, fs.ErrExist) { // a mezitím tam vznikl další
		err = r.fs.Rename(r.ctx, to, conflictName(&Entry{Path: a.Path, Mod: now.Mod.UnixNano(), By: r.s.o.Name}))
	}
	if err != nil {
		return err
	}
	return errors.Join(r.s.note(to, nil), errChanged)
}

// unfinished dořeší odkládání přerušená výpadkem nebo pádem.
func (r *serverRound) unfinished() error {
	list := map[string]archived{}
	r.s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bAside).ForEach(func(k, v []byte) error {
			var a archived
			json.Unmarshal(v, &a)
			list[string(k)] = a
			return nil
		})
	})
	for to, a := range list {
		if err := r.settle(to, a); err != nil && !errors.Is(err, errChanged) {
			return err
		}
	}
	return nil
}

// twin: server bez velikosti písmen by soubor uložil přes jiný.
func (r *serverRound) twin(p string) error {
	if r.twins == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for q := p; q != "."; q = path.Dir(q) {
		if o := r.twins[fold(q)]; o != "" && o != q {
			return fmt.Errorf("na serveru se liší jen velikostí písmen od %s", o)
		}
	}
	r.twins[fold(p)] = p
	return nil
}

func (r *serverRound) up(it *item, j *job) error {
	if err := r.twin(it.p); err != nil {
		return err
	}
	if it.rec.Dir {
		if err := r.mkdir(it.p); err != nil {
			return err
		}
		r.n.Add(1)
		return r.s.save(it.p, &base{Dir: true})
	}
	if ok, err := r.moveThere(it); ok || err != nil {
		return err
	}
	rec, err := r.local(it.p)
	if err != nil {
		return err
	}
	if !sameRecord(rec, it.rec) {
		return errRetry
	}
	if err := r.mkdir(serverTmp); err != nil {
		return err
	}
	var id [8]byte
	rand.Read(id[:])
	tmp := serverTmp + "/" + hex.EncodeToString(id[:]) + ".part"
	file, err := r.root.Open(filepath.FromSlash(it.p))
	if err != nil {
		return errChanged
	}
	defer file.Close()
	h := newBlockHash(rec.Size)
	err = r.fs.Put(r.ctx, tmp, &meter{r: io.TeeReader(io.LimitReader(file, rec.Size), h), j: j, f: r.f, up: true, alive: r.alive}, rec.Size, time.Unix(0, rec.Mod))
	if err == nil && !bytes.Equal(h.sum(), rec.Blocks) {
		r.f.queueScan(it.p)
		err = errChanged
	}
	var now srv.Info
	if err == nil {
		if now, err = r.fs.Stat(r.ctx, tmp); err == nil && now.Size != rec.Size {
			err = errors.New("server uložil jen část souboru")
		}
	}
	if err != nil {
		if r.ctx.Err() == nil {
			r.fs.Remove(r.ctx, tmp)
		}
		return err
	}
	if err := r.f.step("nahráno na server"); err != nil {
		return err
	}
	if err := r.replace(it, tmp); err != nil {
		r.fs.Remove(r.ctx, tmp)
		return err
	}
	now.Tag = "" // po přesunu může být jiný
	r.n.Add(1)
	return r.s.save(it.p, seen(rec.key(), now))
}

// replace dá hotový soubor na místo; dosavadní jde na serveru do archivu.
func (r *serverRound) replace(it *item, from string) error {
	if it.info != nil {
		if err := r.stillThere(it); err != nil {
			return err
		}
		if err := r.archiveThere(it); err != nil {
			return err
		}
		if err := r.f.step("na serveru v archivu"); err != nil {
			return err
		}
	} else if err := r.mkdir(path.Dir(it.p)); err != nil {
		return err
	}
	if err := r.fs.Rename(r.ctx, from, it.p); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return errChanged
		}
		return err
	}
	if err := r.f.step("na serveru na místě"); err != nil {
		return err
	}
	if it.info != nil && r.f.isLog(it.p) { // přepsaná podoba logu do koše nepatří
		r.fs.Remove(r.ctx, r.archive+"/"+it.p)
	}
	return nil
}

// moveThere: soubor se tady jen přesunul, na serveru stačí totéž.
func (r *serverRound) moveThere(it *item) (bool, error) {
	if it.info != nil {
		return false, nil
	}
	key := it.rec.key()
	r.mu.Lock()
	list := r.moves[key]
	if len(list) == 0 {
		r.mu.Unlock()
		return false, nil
	}
	old := list[len(list)-1]
	r.moves[key] = list[:len(list)-1]
	r.mu.Unlock()
	if err := r.stillThere(old); err != nil {
		return false, nil
	}
	if err := r.replace(it, old.p); err != nil {
		return false, err
	}
	info := *old.info
	info.Tag = ""
	r.n.Add(1)
	r.mu.Lock()
	old.do = actForget // smazání už není co provádět
	r.mu.Unlock()
	return true, errors.Join(r.s.save(it.p, seen(key, info)), r.s.save(old.p, nil))
}

func (r *serverRound) down(it *item, j *job) error {
	if why := badName(it.p); why != "" {
		return errors.New(why)
	}
	if it.info.Dir {
		return r.dirHere(it)
	}
	live := it.rec != nil && !it.rec.Del
	// První spojení: stejná velikost i čas znamená stejný soubor, jinak by se všechno stahovalo znovu.
	if it.do == actMeet && it.b == nil && !r.s.exact && it.rec.file() && it.rec.Size == it.info.Size {
		if d := it.info.Mod.Sub(time.Unix(0, it.rec.Mod)); d.Abs() <= 2*time.Second && time.Since(it.info.Mod) > 10*time.Minute {
			return r.s.save(it.p, seen(it.rec.key(), *it.info))
		}
	}
	if err := r.root.MkdirAll(serverTmp, 0o755); err != nil {
		return err
	}
	var id [8]byte
	rand.Read(id[:])
	tmp := serverTmp + "/server-" + hex.EncodeToString(id[:]) + ".part"
	defer r.root.Remove(filepath.FromSlash(tmp))
	blocks, err := r.fetch(it, tmp, j)
	if err != nil {
		return err
	}
	if err := r.stillThere(it); err != nil { // během stahování ho někdo přepsal
		return err
	}
	if err := r.f.step("staženo ze serveru"); err != nil {
		return err
	}
	e := Entry{Path: it.p, Size: it.info.Size, Mod: it.info.Mod.UnixNano(), By: r.s.o.Name, Blocks: blocks}
	b := seen(e.key(), *it.info)
	// Čerstvý soubor může někdo přepsat tak rychle, že čas zůstane stejný; příště se ověří znovu.
	racy := r.s.racy
	if it.info.Rough {
		racy = 2 * time.Minute
	}
	if time.Since(it.info.Mod).Abs() < racy {
		b.Mod, b.Tag = -1, ""
	}
	if live && it.rec.key() == e.key() {
		return r.s.save(it.p, b)
	}
	if it.do == actMeet && (it.rec.Dir || r.mode == Send || r.mode != Recv && !wins(&e, &it.rec.Entry)) {
		return r.lose(it, &e, tmp)
	}
	if err := r.placeHere(it, &e, tmp, it.do == actMeet); err != nil {
		return err
	}
	return r.s.save(it.p, b)
}

func (r *serverRound) fetch(it *item, tmp string, j *job) ([]byte, error) {
	if err := r.f.room(j, it.info.Size); err != nil {
		return nil, err
	}
	rd, err := r.fs.Open(r.ctx, it.p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errChanged
	}
	if err != nil {
		return nil, err
	}
	file, err := r.root.OpenFile(filepath.FromSlash(tmp), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		rd.Close()
		return nil, err
	}
	h := newBlockHash(it.info.Size)
	n, err := io.Copy(io.MultiWriter(file, h), &meter{r: io.LimitReader(rd, it.info.Size+1), j: j, f: r.f, alive: r.alive})
	switch {
	case n > it.info.Size: // roste, server ho právě dostává; zbytek nečíst
		rd.Close()
		err = errChanged
	case err == nil:
		if err = rd.Close(); err == nil && n < it.info.Size {
			err = errChanged
		}
	default:
		rd.Close()
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return h.sum(), nil
}

// lose: místní verze vyhrála. Ta ze serveru zůstane vedle ní jako konfliktní kopie, na serveru jde do archivu.
func (r *serverRound) lose(it *item, e *Entry, tmp string) error {
	if r.mode == Recv {
		return errors.New("na serveru je soubor, tady složka stejného názvu")
	}
	if r.mode != Send { // záloha do složky nezapisuje, tam stačí archiv na serveru
		to, err := free(r.root, conflictName(e))
		if err != nil {
			return err
		}
		r.root.Chtimes(filepath.FromSlash(tmp), time.Now(), time.Unix(0, e.Mod))
		if err := r.f.move(r.root, tmp, to); err != nil {
			return err
		}
		r.f.queueScan(to)
		r.s.o.Log("server %s: %s se změnil na obou stranách, verze ze serveru zůstává jako %s", r.s.o.Name, it.p, path.Base(to))
	}
	if err := r.f.step("kopie ze serveru uložená"); err != nil {
		return err
	}
	if err := r.archiveThere(it); err != nil {
		return err
	}
	r.n.Add(1) // příští kolo nahraje místní verzi
	return r.s.save(it.p, nil)
}

// placeHere vymění místní soubor za stažený; keep = místní změna zůstane jako konfliktní kopie.
func (r *serverRound) placeHere(it *item, e *Entry, tmp string, keep bool) error {
	f := r.f
	defer f.lock.lock(fold(it.p))()
	old, err := r.local(it.p)
	if err != nil {
		return err
	}
	if !sameRecord(old, it.rec) {
		return errRetry
	}
	if other := f.clash(it.p, ""); other != "" {
		return fmt.Errorf("liší se jen velikostí písmen od %s", other)
	}
	d := &decision{rec: old, e: *e, keep: keep}
	if old != nil && !old.Del {
		if old.Dir {
			return errRetry
		}
		if err := f.leaveFile(r.root, d); err != nil {
			return err
		}
	}
	if err := f.step("starý pryč"); err != nil {
		return err
	}
	rec := &record{Entry: *e}
	if old != nil {
		rec.V = old.V
	}
	if rec.DMod, rec.DChg, err = f.place(r.root, d, tmp, it.p); err != nil {
		return err
	}
	if up := path.Dir(it.p); up != "." {
		f.queueScan(up)
	}
	r.n.Add(1)
	return f.commit(rec, true)
}

func (r *serverRound) dirHere(it *item) error {
	f := r.f
	if it.rec != nil && it.rec.Dir {
		return r.s.save(it.p, &base{Dir: true})
	}
	if r.mode == Send {
		return errors.New("na serveru je složka, tady soubor stejného názvu")
	}
	defer f.lock.lock(fold(it.p))()
	old, err := r.local(it.p)
	if err != nil {
		return err
	}
	if !sameRecord(old, it.rec) {
		return errRetry
	}
	if other := f.clash(it.p, ""); other != "" {
		return fmt.Errorf("liší se jen velikostí písmen od %s", other)
	}
	if old != nil && !old.Del { // soubor uhne složce
		if err := f.leaveFile(r.root, &decision{rec: old, keep: true}); err != nil {
			return err
		}
	}
	if err := r.root.MkdirAll(filepath.FromSlash(it.p), 0o755); err != nil {
		return err
	}
	rec := &record{Entry: Entry{Path: it.p, Dir: true, By: r.s.o.Name}}
	if old != nil {
		rec.V = old.V
	}
	r.n.Add(1)
	if err := f.commit(rec, true); err != nil {
		return err
	}
	return r.s.save(it.p, &base{Dir: true})
}

func (r *serverRound) delHere(it *item) error {
	f := r.f
	defer f.lock.lock(fold(it.p))()
	old, err := r.local(it.p)
	if err != nil {
		return err
	}
	if old == nil || old.Del {
		return errRetry
	}
	if !sameRecord(old, it.rec) {
		return errRetry
	}
	if it.info == nil { // ještě jednou se podívat, jestli tam opravdu není
		if err := r.stillThere(it); err != nil {
			return err
		}
	}
	if old.Dir {
		names, err := readNames(r.root, filepath.FromSlash(it.p))
		if err != nil {
			return err
		}
		for _, n := range names {
			if !junk[strings.ToLower(n)] { // něco v ní zůstalo, vrátí se i na server
				r.n.Add(1)
				return r.s.save(it.p, nil)
			}
		}
		for _, n := range names {
			if _, err := f.toArchive(r.root, path.Join(it.p, n), nil); err != nil {
				return err
			}
		}
		if err := r.root.Remove(filepath.FromSlash(it.p)); err != nil {
			return errChanged
		}
	} else if err := f.leaveFile(r.root, &decision{rec: old}); err != nil {
		return err
	}
	if err := syncDir(r.root, path.Dir(it.p)); err != nil && !missing(err) {
		return err
	}
	rec := &record{Entry: Entry{Path: it.p, Del: true, Mod: time.Now().UnixNano(), By: r.s.o.Name, V: old.V}}
	if err := f.commit(rec, true); err != nil {
		return err
	}
	r.n.Add(1)
	return r.s.save(it.p, nil)
}

func (r *serverRound) delThere(it *item) error {
	if it.info == nil {
		return r.s.save(it.p, nil)
	}
	var rec *record
	var err error
	if r.f.fold && !exactly(r.root, it.p) { // pod tímhle názvem tu není, i když ho systém najde jako jiný
		r.f.st.db.View(func(tx *bolt.Tx) error { rec = get(tx, it.p); return nil })
	} else if rec, err = r.local(it.p); err != nil {
		return err
	}
	if !sameRecord(rec, it.rec) {
		return errRetry
	}
	if it.info.Dir {
		list, err := r.fs.List(r.ctx, it.p)
		if err != nil {
			return err
		}
		if len(list) > 0 { // něco v ní zůstalo, vrátí se i sem
			r.n.Add(1)
			return r.s.save(it.p, nil)
		}
		if err := r.fs.Remove(r.ctx, it.p); err != nil {
			return err
		}
		r.mu.Lock()
		delete(r.made, it.p)
		r.mu.Unlock()
	} else {
		if err := r.stillThere(it); err != nil {
			return err
		}
		if err := r.archiveThere(it); err != nil {
			return err
		}
	}
	if err := r.f.step("na serveru smazáno"); err != nil {
		return err
	}
	r.n.Add(1)
	return r.s.save(it.p, nil)
}

// tidy jednou denně uklidí na serveru starý archiv a zapomenuté rozdělané soubory. Chyby nevadí.
func (r *serverRound) tidy() {
	today := time.Now().Format("2006-01-02")
	if r.s.cleaned == today {
		return
	}
	r.s.cleaned = today
	days := r.f.keep()
	list, _ := r.fs.List(r.ctx, ctlDir+"/archiv")
	for _, i := range list {
		if t, err := time.ParseInLocation("2006-01-02", i.Name, time.Local); err == nil && i.Dir && !i.Odd && time.Since(t) > time.Duration(days+1)*24*time.Hour {
			if r.wipe(ctlDir+"/archiv/"+i.Name) == nil {
				r.s.o.Log("server %s: smazán den %s z archivu, je starší než %d dní", r.s.o.Name, i.Name, days)
			}
		}
	}
	list, _ = r.fs.List(r.ctx, serverTmp)
	for _, i := range list {
		if strings.HasSuffix(i.Name, ".part") && !i.Dir && time.Since(i.Mod) > 14*24*time.Hour && r.s.old(i) {
			r.fs.Remove(r.ctx, serverTmp+"/"+i.Name)
		}
	}
}

// old: čas rozdělaného souboru je čas originálu, proto se maže až soubor, který tu byl i včera.
func (s *Server) old(i srv.Info) (was bool) {
	k := []byte("tmp:" + i.Name)
	s.db.Update(func(tx *bolt.Tx) error {
		m := tx.Bucket(bMeta)
		day := time.Now().Format("2006-01-02")
		if v := m.Get(k); v != nil && string(v) != day {
			was = true
			return m.Delete(k)
		}
		return m.Put(k, []byte(day))
	})
	return
}

// wipe maže jen uvnitř archivu a nikdy nejde přes odkaz.
func (r *serverRound) wipe(dir string) error {
	if !strings.HasPrefix(dir, ctlDir+"/archiv/") {
		return fs.ErrPermission
	}
	list, err := r.fs.List(r.ctx, dir)
	if err != nil {
		return err
	}
	for _, i := range list {
		if i.Name == "" || i.Name == "." || i.Name == ".." || strings.ContainsAny(i.Name, "/\\") {
			return fs.ErrInvalid
		}
		p := dir + "/" + i.Name
		if i.Dir && !i.Odd {
			err = r.wipe(p)
		} else {
			err = r.fs.Remove(r.ctx, p)
		}
		if err != nil {
			return err
		}
	}
	return r.fs.Remove(r.ctx, dir)
}

// blockHash počítá otisky bloků za běhu, stejně jako Folder.hash.
type blockHash struct {
	bs, n int64
	h     interface {
		io.Writer
		Sum([]byte) []byte
		Reset()
	}
	out []byte
}

func newBlockHash(size int64) *blockHash { return &blockHash{bs: blockSize(size), h: sha256.New()} }

func (b *blockHash) Write(p []byte) (int, error) {
	all := len(p)
	for len(p) > 0 {
		k := min(int64(len(p)), b.bs-b.n)
		b.h.Write(p[:k])
		p = p[k:]
		if b.n += k; b.n == b.bs {
			b.out = b.h.Sum(b.out)
			b.h.Reset()
			b.n = 0
		}
	}
	return all, nil
}

func (b *blockHash) sum() []byte {
	if b.n > 0 {
		b.out = b.h.Sum(b.out)
		b.h.Reset()
		b.n = 0
	}
	return b.out
}

// meter měří přenos a zastaví ho při pozastavení.
type meter struct {
	r     io.Reader
	j     *job
	f     *Folder
	up    bool
	alive func() error
	since int
}

func (m *meter) Read(b []byte) (int, error) {
	if m.since > 1<<20 {
		m.since = 0
		if err := m.alive(); err != nil {
			return 0, err
		}
	}
	n, err := m.r.Read(b)
	m.since += n
	m.j.have.Add(int64(n))
	if m.up {
		m.f.sent.Add(n)
	} else {
		m.f.rate.Add(n)
	}
	return n, err
}

// ServerStatus je stav jednoho serveru pro rozhraní.
type ServerStatus struct {
	State     string    `json:"state"`
	Guard     int       `json:"guard,omitempty"`
	Where     string    `json:"where,omitempty"` // „server“ = zmizely na serveru, „tady“ = v téhle složce
	Left      int64     `json:"left"`
	LeftBytes int64     `json:"leftBytes"`
	Current   []Current `json:"current"`
	Problems  []Problem `json:"problems"`
	Count     int       `json:"problemCount"`
	Last      time.Time `json:"last,omitzero"`
}

func (s *Server) Status() ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := ServerStatus{State: s.state, Guard: s.guard, Left: s.left.files, LeftBytes: s.left.bytes, Current: []Current{}, Problems: []Problem{}, Count: len(s.probs), Last: s.last}
	if s.guard > 0 {
		out.State, out.Where = Asking, s.where
	}
	for _, j := range s.flying {
		out.Current = append(out.Current, Current{j.path, j.size, j.have.Load()})
		out.LeftBytes -= j.have.Load()
	}
	out.LeftBytes = max(0, out.LeftBytes)
	slices.SortFunc(out.Current, func(a, b Current) int { return strings.Compare(a.Path, b.Path) })
	for p, why := range s.probs {
		out.Problems = append(out.Problems, Problem{p, why})
	}
	slices.SortFunc(out.Problems, func(a, b Problem) int { return strings.Compare(a.Path, b.Path) })
	out.Problems = out.Problems[:min(50, len(out.Problems))]
	return out
}
