package folder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/rate"
	bolt "go.etcd.io/bbolt"
)

// Režimy složky.
const (
	Both = ""
	Send = "odesilat"
	Recv = "prijimat"
)

type Config struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Path   string   `json:"path"`
	Mode   string   `json:"mode,omitempty"`
	Peers  []string `json:"peers"`
	Ignore []string `json:"ignore,omitempty"`
	Paused bool     `json:"paused,omitempty"`
	BT     bool     `json:"bt,omitempty"`   // smí i přes Bluetooth, když není jiné spojení
	Keep   int      `json:"keep,omitempty"` // dní v archivu (koši), 0 = výchozí podle nastavení aplikace
}

// Msg je zpráva mezi stejnými složkami na dvou zařízeních.
type Msg struct {
	T       string  `json:"t"`                 // sub, idx, new, stat
	Replica string  `json:"replica,omitempty"` // čí index; u sub ten, který tazatel zná
	Since   uint64  `json:"since,omitempty"`
	Upto    uint64  `json:"upto,omitempty"`
	Max     uint64  `json:"max,omitempty"`
	Entries []Entry `json:"entries,omitempty"`
	Files   int64   `json:"files,omitempty"` // stat: kolik zbývá
	Bytes   int64   `json:"bytes,omitempty"`
	Fold    bool    `json:"fold,omitempty"` // sub: odesílatel nerozlišuje velikost písmen
	Up      bool    `json:"up,omitempty"`   // sub: odesílatel se právě připojil nebo pokračuje po pozastavení, co předtím nevydal, už vydá
}

// BlockReq žádá jeden blok souboru s daným obsahem.
type BlockReq struct {
	Path string
	Key  []byte
	Idx  int
}

// Net dodává spojení. Send se smí ztratit, protokol se zotaví.
type Net interface {
	Up(peer string) bool
	Send(peer string, m Msg)
	Block(ctx context.Context, peer string, r BlockReq) ([]byte, error)
}

// SizeLimit může Net umět navíc: soubor větší než limit přes současné spojení nejde a čeká na lepší.
type SizeLimit interface {
	Fits(peer string, size int64) bool
}

func (f *Folder) reach(peer string, size int64) bool {
	if !f.o.Net.Up(peer) {
		return false
	}
	l, ok := f.o.Net.(SizeLimit)
	return !ok || l.Fits(peer, size)
}

// DefaultKeep je počet dní v archivu, dokud si uživatel nevybere jiný.
const DefaultKeep = 30

type Options struct {
	DB   string // soubor indexu
	Name func() string
	Net  Net
	Log  func(format string, a ...any)
	// Fail zapíše chybu, kvůli které složka stojí; bez něj jde do Log.
	Fail func(format string, a ...any)
	// Reset dovolí založit nový index, i když složka patřila k jinému. Jen první přidání nebo výslovné připojení.
	Reset bool
	// Hold vrátí, proč se teď nemá nic přenášet (pauza, baterie, jiná síť); prázdné = smí se.
	Hold func() string
	// Keep vrátí výchozí počet dní v archivu pro složky bez vlastního; bez něj 30.
	Keep func() int
	// Changed ohlásí, že se ve složce něco změnilo, ať už odkudkoli. Nesmí čekat.
	Changed func()

	// Big pustí v celém zařízení jen jeden velký soubor naráz; bez něj platí v rámci složky.
	Big chan struct{}

	// Near vrátí otevřené složky zařízení; ty, které se překrývají, o sobě musí vědět a mít společné Locks.
	Near  func() []*Folder
	Locks *Locks

	bad      func(p string) string // místo badName, pro zkoušky
	workers  int
	big      int64         // od téhle velikosti je soubor velký
	partAge  time.Duration // jak staré nepotřebné stahování se smí smazat
	space    func(dir string) (avail, total int64, err error)
	racy     time.Duration
	hotWait  []time.Duration // odstupy mezi verzemi souboru, do kterého se pořád píše
	hotCalm  time.Duration
	logEvery time.Duration // jak často smějí odejít logy
	eager    bool          // zkoušky: každou změnu hned
	manual   bool          // zkoušky: žádná vlastní vlákna
	fail     func(step string) bool
}

type Folder struct {
	o     Options
	c     atomic.Pointer[Config]
	st    *store
	ready atomic.Bool // st, fold a watch jsou nastavené; dřív se na ně nesahá
	dead  atomic.Bool
	whole atomic.Bool // celá složka je porovnaná; dřív se neví, co tu už leží, a nic se nestahuje
	fold  bool        // systém nerozlišuje velikost písmen
	lock  pathLock
	real  string // skutečné místo na disku
	win   *window
	rate  rate.Meter // přijaté bloky
	sent  rate.Meter
	recv  atomic.Int64 // bajty ze sítě od posledního „hotovo“
	ctx   context.Context
	stop  context.CancelFunc
	wg    sync.WaitGroup // vlákna složky
	jobs  sync.WaitGroup // rozdělané soubory

	in       chan inMsg
	wakeScan chan struct{}
	wakePull chan struct{}
	idle     chan struct{} // doběhl poslední rozdělaný soubor
	watch    *watcher
	every    time.Duration // rozestup celých porovnání
	missed   int           // kolik změn našlo poslední porovnání; obojí jen vlákno porovnávání
	cleaned  time.Time     // kdy se naposledy uklidil koš
	swept    time.Time     // a rozdělaná stahování
	looked   time.Time     // kdy se naposledy prošly nabídky
	lookCost time.Duration // a jak dlouho to trvalo; obojí jen vlákno stahování
	queued   bool          // velký soubor čeká, až skončí jiný; jen vlákno stahování

	mu       sync.Mutex
	toScan   map[string]bool
	must     map[string]bool // porovnat bez odkladu, čeká na to stahování nebo druhé zařízení
	hot      map[string]*hot
	lateLogs map[string]bool // logy, které čekají na společné odeslání
	logOpen  time.Time       // kdy naposledy směly odejít
	logTimer *time.Timer
	scanning bool
	hashed   int64  // kolik souborů už tohle porovnání přečetlo
	err      string // proč složka stojí
	guard    int    // kolik souborů naráz zmizelo; čeká na rozhodnutí
	gone     *Gone  // které to jsou, k prohlédnutí před rozhodnutím
	allow    bool   // uživatel mazání potvrdil
	goneN    int    // smazáno za posledních 10 minut
	goneAt   time.Time
	probs    map[string]string // potíže podle cesty
	scanned  map[string]bool   // z nich ty, které našlo procházení
	inflight map[string]*job
	back     map[string]*backoff
	stuck    []*Stuck // co tu kvůli názvu nejde převzít a čeká na uživatele
	rescans  int      // kolikrát uživatel nechal porovnat znovu; starší pokus pak nic neodkládá
	need     need
	remote   map[string]Msg  // poslední stat od zařízení
	ups      map[string]int  // kolikrát zařízení začalo znovu vydávat
	folds    map[string]bool // která zařízení nerozlišují velikost písmen
	asked    map[string]time.Time
	told     string
	top      uint64 // naposledy ohlášené pořadí změny
	lastDone time.Time
}

type need struct {
	files, bytes         int64 // co ještě zbývá
	doneFiles, doneBytes int64 // hotovo v této dávce
	doneLogs             int64 // z toho logy
	waiting              int   // čeká, až bude zařízení po ruce
}

type job struct {
	path string
	size int64
	have atomic.Int64
	key  string
	at   string // část cesty, kterou uživatel nechal přejmenovat

	granted bool // místo na disku má slíbené; hlídá f.mu
}

type backoff struct {
	until time.Time
	n     int
	why   string
	short int64 // tolik místa chybí
	hard  bool  // systém odmítl název, bez změny to znovu nezkoušet
}

type inMsg struct {
	peer string
	m    Msg
}

// Open připraví složku. Bez Start se nic neděje.
func Open(c Config, o Options) (*Folder, error) {
	if o.workers == 0 {
		o.workers = 12
	}
	if o.Locks == nil {
		o.Locks = &Locks{}
	}
	if o.racy == 0 {
		o.racy = 2 * time.Second
	}
	if o.big == 0 {
		o.big = 64 << 20
	}
	if o.partAge == 0 && !o.manual {
		o.partAge = 10 * time.Minute
	}
	if o.hotWait == nil {
		o.hotWait, o.hotCalm = hotWait, hotCalm
	}
	if o.logEvery == 0 {
		o.logEvery = logEvery
	}
	o.eager = o.eager || o.manual
	if o.Fail == nil {
		o.Fail = o.Log
	}
	if o.space == nil {
		o.space = diskSpace
	}
	if o.Big == nil {
		o.Big = make(chan struct{}, 1)
	}
	f := &Folder{o: o, win: newWindow(12 << 20), in: make(chan inMsg, 64), wakeScan: make(chan struct{}, 1), wakePull: make(chan struct{}, 1), idle: make(chan struct{}, 1),
		toScan: map[string]bool{}, must: map[string]bool{}, hot: map[string]*hot{}, lateLogs: map[string]bool{}, inflight: map[string]*job{}, back: map[string]*backoff{}, probs: map[string]string{}, remote: map[string]Msg{}, ups: map[string]int{}, folds: map[string]bool{}, asked: map[string]time.Time{}}
	f.real = realPath(c.Path)
	f.lock = pathLock{o.Locks, fold(filepath.ToSlash(f.real)) + "/"}
	f.c.Store(&c)
	f.ctx, f.stop = context.WithCancel(context.Background())
	if err := f.load(o.Reset); err != nil && !errors.Is(err, errGone) {
		return nil, err
	} else if err != nil {
		f.err = err.Error()
	}
	return f, nil
}

// load otevře index, který patří ke značce v kořeni složky.
func (f *Folder) load(reset bool) error {
	c := f.cfg()
	if st, err := os.Stat(c.Path); err != nil || !st.IsDir() {
		return errGone
	}
	r, err := os.OpenRoot(c.Path)
	if err != nil {
		return fmt.Errorf("%w: %v", errGone, err)
	}
	defer r.Close()
	if err = os.MkdirAll(filepath.Dir(f.o.DB), 0o700); err != nil {
		return err
	}
	known, err := knownReplica(f.o.DB, c.ID)
	if err != nil {
		return err
	}
	m, ok := findMarker(r, c.ID, known)
	if !ok && !reset {
		return errGone
	}
	if m.Replica == "" {
		m.Replica = "žádná"
	}
	st, err := openStore(f.o.DB, c.ID, m.Replica)
	if err != nil {
		return err
	}
	me := marker{c.ID, st.meta.Replica}
	if own, err := readMarker(r, ownMarker(me.Replica)); err != nil || own != me {
		if err = writeMarker(r, me); err != nil {
			st.db.Close()
			return err
		}
	}
	if known != "" && known != me.Replica { // index začal znovu, stará značka už nikomu nepatří
		r.Remove(ownMarker(known))
	}
	f.st, f.fold = st, foldsCase(r)
	if err = f.unfinished(r); err != nil { // soubory zůstávají v archivu, zkusí se to příště
		f.o.Log("složka %s: nedokončené odkládání do archivu: %v", c.Name, err)
	}
	f.cleanup(r)
	f.cleaned = time.Now()
	f.ready.Store(true)
	return nil
}

// Compared: po spuštění už je celá složka porovnaná.
func (f *Folder) Compared() bool { return f.whole.Load() }

// Ready: index složky je otevřený.
func (f *Folder) Ready() bool { return f.ready.Load() && !f.dead.Load() }

func (f *Folder) cfg() *Config { return f.c.Load() }

func (f *Folder) Config() Config { return *f.cfg() }

// SetConfig změní nastavení za běhu; cestu a číslo složky ne.
func (f *Folder) SetConfig(c Config) {
	old := f.cfg()
	c.ID, c.Path = old.ID, old.Path
	f.c.Store(&c)
	if f.ready.Load() {
		for _, p := range old.Peers {
			if !slices.Contains(c.Peers, p) {
				f.st.db.Update(func(tx *bolt.Tx) error {
					return errors.Join(dropNeeds(tx, p), putTracker(tx, p, tracker{}))
				})
			}
		}
		if old.Mode == Recv && c.Mode != Recv {
			f.publishLocal()
		}
	}
	f.mu.Lock()
	clear(f.back)
	f.mu.Unlock()
	f.Rescan()
}

// publishLocal: změny z režimu jen přijímat se začnou hlásit.
func (f *Folder) publishLocal() {
	f.st.db.Update(func(tx *bolt.Tx) error {
		var list []*record
		if err := eachRecord(tx, "", func(r *record) error {
			if r.Local {
				list = append(list, r)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, r := range list {
			r.Local = false
			if err := f.st.put(tx, r, false); err != nil {
				return err
			}
		}
		return nil
	})
}

func (f *Folder) Start() {
	f.wg.Add(3)
	go f.msgLoop()
	go f.scanLoop()
	go f.pullLoop()
	f.Rescan()
}

func (f *Folder) Close() {
	f.dead.Store(true)
	f.stop()
	f.wg.Wait()
	f.jobs.Wait()
	if f.watch != nil {
		f.watch.close()
	}
	if f.ready.Load() {
		f.st.db.Close()
	}
}

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Rescan projde celou složku a znovu zkusí všechno, co stálo.
func (f *Folder) Rescan() {
	f.mu.Lock()
	f.rescans++
	clear(f.back)
	clear(f.hot)
	f.mu.Unlock()
	f.whole.Store(false)
	f.queueScan("")
	poke(f.wakePull)
	for _, p := range f.cfg().Peers {
		f.PeerUp(p)
	}
}

// queueScan porovná cesty hned, i kdyby se soubor pořád měnil.
func (f *Folder) queueScan(paths ...string) {
	f.mu.Lock()
	for _, p := range paths {
		if p != "" {
			f.must[p] = true
		}
	}
	f.mu.Unlock()
	f.noticed(paths...)
}

// noticed: na cestách se něco stalo; často měněné soubory smějí počkat.
func (f *Folder) noticed(paths ...string) {
	f.mu.Lock()
	for _, p := range paths {
		f.toScan[p] = true
	}
	f.mu.Unlock()
	poke(f.wakeScan)
}

// covered: cesta sama nebo některá nadřazená je v sadě.
func covered(set map[string]bool, p string) bool {
	for {
		if set[p] {
			return true
		}
		if p == "" {
			return false
		}
		if p = path.Dir(p); p == "." {
			p = ""
		}
	}
}

// takeScan vrátí nejmenší sadu cest, která pokryje všechny požadavky.
func (f *Folder) takeScan() (out []string) {
	f.mu.Lock()
	set := f.toScan
	f.toScan = map[string]bool{}
	f.mu.Unlock()
	if set[""] || len(set) > 5000 {
		return []string{""}
	}
	for p := range set {
		if up := path.Dir(p); up == "." || !covered(set, up) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (f *Folder) setErr(err error) {
	s := ""
	if err != nil {
		s = err.Error()
	}
	f.mu.Lock()
	change := s != f.err
	f.err = s
	f.mu.Unlock()
	if change && s != "" {
		f.o.Fail("složka %s: %s", f.cfg().Name, s)
	} else if change {
		f.o.Log("složka %s: zase v pořádku", f.cfg().Name)
		poke(f.wakePull)
	}
}

// Celá složka se prochází kvůli změnám, které systém neohlásil.
const (
	fullMin = 10 * time.Minute
	fullMax = time.Hour
)

func (f *Folder) scanLoop() {
	defer f.wg.Done()
	full := time.NewTimer(fullMin)
	defer full.Stop()
	retry := time.NewTicker(15 * time.Second)
	defer retry.Stop()
	for {
		routine := false
		select {
		case <-f.ctx.Done():
			return
		case <-f.wakeScan:
		case <-full.C:
			f.noticed("")
			routine = true
		case <-retry.C:
			f.mu.Lock()
			bad := f.err != ""
			f.mu.Unlock()
			if !bad { // odpojená karta se mohla vrátit
				continue
			}
			f.queueScan("")
		}
		if routine { // co když se dál nedostane, zkusí se to zase za chvíli
			full.Reset(fullMin)
		}
		if f.paused() {
			continue
		}
		if !f.ready.Load() {
			if err := f.load(false); err != nil {
				f.setErr(err)
				continue
			}
			poke(f.wakePull)
		}
		if f.watch == nil { // nedostupnou složku nemá smysl každých 15 s celou obcházet
			r, err := f.open()
			if err != nil {
				if !errors.Is(err, errDead) {
					f.setErr(err)
				}
				continue
			}
			r.Close()
			f.watch = newWatcher(f)
		}
		if list := f.takeScan(); len(list) > 0 {
			err := f.scan(list)
			if list[0] == "" { // hlídání nic nepropáslo: celá složka se smí procházet řidčeji
				every := fullMin
				if routine && err == nil && f.missed == 0 && f.watch.good() {
					every = min(2*max(f.every, fullMin), fullMax)
				}
				f.every = every
				full.Reset(every)
			}
			if err != nil { // vrácená složka může být jiný disk, hlídat ji znovu od začátku
				f.watch.close()
				f.watch = nil
			}
			f.setErr(err)
			if err == nil && time.Since(f.cleaned) > 24*time.Hour { // telefon běží i týdny bez restartu
				if r, err := f.open(); err == nil {
					f.cleanup(r)
					r.Close()
				}
				f.cleaned = time.Now()
			}
		}
	}
}

func (f *Folder) paused() bool { return f.cfg().Paused || f.hold() != "" }

func (f *Folder) hold() string {
	if f.o.Hold == nil {
		return ""
	}
	return f.o.Hold()
}

func (f *Folder) stopped() bool {
	if !f.ready.Load() || f.paused() || f.dead.Load() {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guard > 0 || f.err != ""
}

func (f *Folder) pullLoop() {
	defer f.wg.Done()
	for {
		wait := time.Minute
		if !f.stopped() {
			if again := f.pull(); again > 0 {
				wait = again
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-f.ctx.Done():
			t.Stop()
			return
		case <-f.wakePull:
			t.Stop()
		case <-f.idle:
			t.Stop()
		case <-t.C:
		}
	}
}

// ---- výměna indexu ----

func (f *Folder) msgLoop() {
	defer f.wg.Done()
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	for {
		select {
		case <-f.ctx.Done():
			return
		case x := <-f.in:
			f.handle(x.peer, x.m)
		case <-poll.C:
			if !f.ready.Load() || f.paused() {
				continue
			}
			f.tell()                          // ať druhá strana vidí, kolik zbývá
			for _, p := range f.cfg().Peers { // pojistka za ztracené zprávy
				f.mu.Lock()
				old := time.Since(f.asked[p]) > 30*time.Second
				f.mu.Unlock()
				if old && f.o.Net.Up(p) {
					f.ask(p)
				}
			}
		}
	}
}

// Handle přijme zprávu ze sítě; nikdy nečeká.
func (f *Folder) Handle(peer string, m Msg) {
	select {
	case f.in <- inMsg{peer, m}:
	default:
	}
}

// PeerUp: zařízení je po ruce, nebo složku právě přijalo.
func (f *Folder) PeerUp(peer string) {
	f.Handle(peer, Msg{T: "up"})
}

func (f *Folder) handle(peer string, m Msg) {
	if !f.ready.Load() || f.paused() || f.dead.Load() || !slices.Contains(f.cfg().Peers, peer) {
		return
	}
	switch m.T {
	case "up":
		if f.o.Net.Up(peer) {
			f.mu.Lock()
			f.again()
			f.told = ""
			f.mu.Unlock()
			f.askUp(peer, true)
			f.tell()
			poke(f.wakePull)
		}
	case "sub":
		f.mu.Lock()
		f.folds[peer] = m.Fold
		if m.Up {
			f.ups[peer]++
			f.again()
		}
		f.mu.Unlock()
		if m.Up {
			poke(f.wakePull)
		}
		f.sendIndex(peer, m)
	case "new":
		var t tracker
		f.st.db.View(func(tx *bolt.Tx) error { t = getTracker(tx, peer); return nil })
		if t.Replica != m.Replica || t.Seq < m.Max {
			f.ask(peer)
		}
	case "stat":
		f.mu.Lock()
		f.remote[peer] = Msg{Files: m.Files, Bytes: m.Bytes}
		f.mu.Unlock()
	case "idx":
		more, err := f.gotIndex(peer, m)
		if err != nil {
			f.o.Log("složka %s: index od zařízení nejde uložit: %v", f.cfg().Name, err)
			return
		}
		if more {
			f.ask(peer)
		}
		poke(f.wakePull)
	}
}

// again: co čekalo na zařízení, zkusit hned. Volá se s f.mu.
func (f *Folder) again() {
	for p, b := range f.back {
		if b.why == waitPeer {
			delete(f.back, p)
		}
	}
}

func (f *Folder) ask(peer string) { f.askUp(peer, false) }

func (f *Folder) askUp(peer string, up bool) {
	var t tracker
	f.st.db.View(func(tx *bolt.Tx) error { t = getTracker(tx, peer); return nil })
	f.mu.Lock()
	f.asked[peer] = time.Now()
	f.mu.Unlock()
	f.o.Net.Send(peer, Msg{T: "sub", Replica: t.Replica, Since: t.Seq, Fold: f.fold, Up: up})
}

func (f *Folder) sendIndex(peer string, m Msg) {
	out := Msg{T: "idx", Replica: f.st.meta.Replica, Since: m.Since}
	err := f.st.db.View(func(tx *bolt.Tx) error {
		out.Max = lastSeq(tx)
		if m.Replica != out.Replica || m.Since > out.Max {
			out.Since = 0
		}
		size := 0
		out.Upto = out.Max
		c := tx.Bucket(bSeq).Cursor()
		for k, p := c.Seek(be(out.Since + 1)); k != nil; k, p = c.Next() {
			r := get(tx, string(p))
			if r == nil || r.Local {
				continue
			}
			if len(out.Entries) >= maxEntries || size > 512<<10 {
				out.Upto = r.Seq - 1 // vynechané místní změny se příště přeskočí znovu, nevadí
				break
			}
			out.Entries = append(out.Entries, r.Entry)
			size += 200 + len(p) + len(r.Blocks)*4/3
		}
		return nil
	})
	if err == nil {
		f.o.Net.Send(peer, out)
	}
}

func (f *Folder) gotIndex(peer string, m Msg) (more bool, err error) {
	bad := 0
	err = f.st.db.Update(func(tx *bolt.Tx) error {
		more, bad = false, 0
		t := getTracker(tx, peer)
		if m.Since == 0 && (t.Seq != 0 || t.Replica != m.Replica) {
			// Zařízení začíná znovu, staré nabídky už neplatí.
			if err := dropNeeds(tx, peer); err != nil {
				return err
			}
		} else if t.Replica != m.Replica || t.Seq != m.Since {
			more = t.Seq < m.Max // opožděná nebo opakovaná dávka
			return nil
		}
		ch := choices(tx)
		for i := range m.Entries {
			e := &m.Entries[i]
			if e.check() != nil {
				bad++
				continue
			}
			if err := heard(tx, ch, peer, e); err != nil {
				return err
			}
			k := needKey(e.Path, peer)
			if r := get(tx, e.Path); r != nil {
				if c := e.V.cmp(r.V); c == older || c == equal {
					if err := tx.Bucket(bNeed).Delete(k); err != nil {
						return err
					}
					continue
				}
			}
			j, err := json.Marshal(e)
			if err != nil {
				return err
			}
			if err := tx.Bucket(bNeed).Put(k, j); err != nil {
				return err
			}
		}
		more = m.Upto < m.Max
		return putTracker(tx, peer, tracker{m.Replica, m.Upto})
	})
	if bad > 0 {
		f.o.Log("složka %s: %d vadných záznamů přeskočeno", f.cfg().Name, bad)
	}
	f.mu.Lock()
	for i := range m.Entries {
		delete(f.back, m.Entries[i].Path)
	}
	wait := f.guard > 0
	f.mu.Unlock()
	if wait && slices.ContainsFunc(m.Entries, func(e Entry) bool { return e.Del }) {
		f.noticed("") // o části zmizelých souborů už možná rozhodlo druhé zařízení
	}
	return more, err
}

// tell oznámí zařízením nový stav; opakovaně stejný ne.
func (f *Folder) tell() {
	if !f.ready.Load() {
		return
	}
	var top uint64
	f.st.db.View(func(tx *bolt.Tx) error { top = lastSeq(tx); return nil })
	f.mu.Lock()
	files, bytes := f.left()
	s := fmt.Sprint(top, files, bytes)
	same := s == f.told
	f.told = s
	news := top != f.top
	f.top = top
	f.mu.Unlock()
	if news && f.o.Changed != nil {
		f.o.Changed()
	}
	if same {
		return
	}
	for _, p := range f.cfg().Peers {
		if f.o.Net.Up(p) {
			f.o.Net.Send(p, Msg{T: "new", Replica: f.st.meta.Replica, Max: top})
			f.o.Net.Send(p, Msg{T: "stat", Files: files, Bytes: bytes})
		}
	}
}

// left volat se zámkem: kolik zbývá po odečtení rozdělaných souborů.
func (f *Folder) left() (files, bytes int64) {
	files, bytes = f.need.files, f.need.bytes
	for _, j := range f.inflight {
		bytes -= j.have.Load()
	}
	return files, max(0, bytes)
}

func (f *Folder) problem(p, why string) {
	f.mu.Lock()
	news := f.probs[p] != why
	if len(f.probs) < 500 || f.probs[p] != "" {
		f.probs[p] = why
	}
	f.mu.Unlock()
	if news {
		f.o.Log("složka %s: %s: %s", f.cfg().Name, p, why)
	}
}

func (f *Folder) solved(p string) {
	f.mu.Lock()
	delete(f.probs, p)
	f.mu.Unlock()
}
