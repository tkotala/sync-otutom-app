package folder

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Náhodné zkoušky: několik zařízení, výpadky spojení, ztracené zprávy, pády
// uprostřed zápisu, ztracený index a uživatel, který mění soubory i během práce
// programu. Vše řídí jedno semínko, takže se každá chyba dá zopakovat.

var (
	seeds = flag.Int("semen", 12, "kolik náhodných běhů")
	from  = flag.Uint64("od", 1000, "první semínko")
	track = flag.String("sleduj", "", "u jednoho běhu vypisovat, kde je tenhle obsah")
	seed1 = flag.Uint64("semeno", 0, "zopakovat jeden běh")
)

type sim struct {
	t     *testing.T
	r     *rand.Rand
	devs  []*simDev
	n     int
	alive map[string]string // obsah, který uživatel nikde nepřepsal ani nesmazal -> kde vznikl
	log   []string
	where string // poslední místa sledovaného obsahu
	names bool   // poslední zařízení některé názvy nedovolí a uživatel o nich rozhoduje
	calm  bool   // závěrečné srovnání: žádné pády, výpadky ani změny
}

type simDev struct {
	s     *sim
	name  string
	root  string
	f     *Folder
	queue []inMsg
	off   bool
}

func (s *sim) say(format string, a ...any) {
	s.log = append(s.log, fmt.Sprintf(format, a...))
	if *track == "" || len(s.devs) == 0 {
		return
	}
	var at []string
	filepath.WalkDir(filepath.Dir(s.devs[0].root), func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if b, _ := os.ReadFile(p); strings.HasPrefix(string(b), *track) {
				at = append(at, strings.TrimPrefix(p, filepath.Dir(s.devs[0].root)+"/"))
			}
		}
		return nil
	})
	if x := strings.Join(at, " | "); x != s.where {
		s.where = x
		s.log = append(s.log, "        >>> "+x)
	}
}

func (s *sim) fatal(format string, a ...any) {
	s.t.Helper()
	tail := s.log[max(0, len(s.log)-80):]
	if *track != "" {
		tail = s.log
	}
	s.t.Fatalf("%s\n--- poslední kroky ---\n%s", fmt.Sprintf(format, a...), strings.Join(tail, "\n"))
}

func (s *sim) dev(name string) *simDev {
	for _, d := range s.devs {
		if d.name == name {
			return d
		}
	}
	return nil
}

func (d *simDev) Up(peer string) bool { return !d.off && !d.s.dev(peer).off }

func (d *simDev) Send(peer string, m Msg) {
	p := d.s.dev(peer)
	if !d.Up(peer) || !d.s.calm && d.s.r.IntN(10) == 0 {
		return
	}
	j, _ := json.Marshal(m)
	var c Msg
	json.Unmarshal(j, &c)
	p.queue = append(p.queue, inMsg{d.name, c})
}

func (d *simDev) Block(_ context.Context, peer string, q BlockReq) ([]byte, error) {
	if !d.Up(peer) || !d.s.calm && d.s.r.IntN(15) == 0 {
		return nil, fmt.Errorf("spojení spadlo")
	}
	return d.s.dev(peer).f.Serve(d.name, q)
}

func (d *simDev) open(first bool) {
	c := Config{ID: "zkouska", Name: "Zkouška", Path: d.root}
	for _, p := range d.s.devs {
		if p != d {
			c.Peers = append(c.Peers, p.name)
		}
	}
	var bad func(string) string
	if d.strict() {
		bad = winBad
	}
	f, err := Open(c, Options{bad: bad, DB: filepath.Join(filepath.Dir(d.root), d.name+".db"), Name: func() string { return d.name }, Net: d,
		Log: func(format string, a ...any) { d.s.say(d.name+"   "+format, a...) }, Reset: first,
		workers: 1, racy: 8 * time.Millisecond, manual: true, fail: d.hook})
	if err != nil {
		d.s.fatal("%s: otevření: %v", d.name, err)
	}
	if !f.ready.Load() {
		d.s.fatal("%s: složka se neotevřela", d.name)
	}
	if os.Getenv("BEZ_VELIKOSTI") != "" && !f.fold {
		d.s.fatal("úložiště velikost písmen rozlišuje, zkouška nic neověří")
	}
	f.st.db.NoSync = true
	d.f = f
}

// hook se volá mezi jednotlivými diskovými kroky programu.
func (d *simDev) hook(step string) bool {
	if d.s.calm {
		return false
	}
	switch d.s.r.IntN(60) {
	case 0:
		d.s.say("%s   PÁD: %s", d.name, step)
		return true
	case 1, 2, 3:
		d.s.say("%s   během kroku „%s“:", d.name, step)
		d.user()
	}
	return false
}

func (d *simDev) files(dirs bool) (out []string) {
	filepath.WalkDir(d.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == d.root {
			return nil
		}
		if e.Name() == ctlDir {
			return filepath.SkipDir
		}
		if e.IsDir() == dirs {
			q, _ := filepath.Rel(d.root, p)
			out = append(out, filepath.ToSlash(q))
		}
		return nil
	})
	return
}

func (d *simDev) path(p string) string { return filepath.Join(d.root, filepath.FromSlash(p)) }

// gone: uživatel obsah vědomě přepsal nebo smazal, nemusí už nikde být.
func (d *simDev) gone(p string) {
	if b, err := os.ReadFile(d.path(p)); err == nil {
		delete(d.s.alive, string(b))
	}
}

var simNames = []string{"a", "b", "c", "A", "d.txt", "e.txt"}

func (d *simDev) strict() bool { return d.s.names && d == d.s.devs[len(d.s.devs)-1] }

func (d *simDev) somewhere() string {
	l := simNames
	if d.s.names && !d.strict() {
		l = append([]string{"nul", "co?", "con.txt"}, l...)
	}
	p := l[d.s.r.IntN(len(l))]
	if dirs := d.files(true); len(dirs) > 0 && d.s.r.IntN(3) > 0 {
		p = dirs[d.s.r.IntN(len(dirs))] + "/" + p
	}
	if strings.Count(p, "/") > 3 {
		return "b"
	}
	return p
}

// user provede jednu náhodnou změnu, jakou by udělal člověk nebo jiný program.
func (d *simDev) user() {
	s, r := d.s, d.s.r
	files, dirs := d.files(false), d.files(true)
	write := func(p string) {
		s.n++
		c := fmt.Sprintf("obsah %d od %s ", s.n, d.name)
		if r.IntN(4) == 0 {
			c += strings.Repeat("x", 5000)
		}
		d.gone(p)
		if r.IntN(2) == 0 { // jako editory: vedle a přejmenovat
			tmp := d.path(p) + ".tmp"
			if os.WriteFile(tmp, []byte(c), 0o644) != nil || os.Rename(tmp, d.path(p)) != nil {
				os.Remove(tmp)
				return
			}
		} else if os.WriteFile(d.path(p), []byte(c), 0o644) != nil {
			return
		}
		if r.IntN(3) == 0 {
			old := time.Now().Add(-time.Duration(r.IntN(1e6)) * time.Second)
			os.Chtimes(d.path(p), old, old)
		} else { // jádro značí čas po milisekundách, dva hned po sobě zapsané soubory by od sebe server podle času a velikosti nerozeznal
			now := time.Now()
			os.Chtimes(d.path(p), now, now)
		}
		s.alive[c] = d.name + ":" + p
		s.say("%s zapsal %s = %d", d.name, p, s.n)
	}
	switch k := r.IntN(12); {
	case k < 4:
		p := d.somewhere()
		if st, err := os.Lstat(d.path(p)); err != nil || !st.IsDir() {
			write(p)
		}
	case k < 6 && len(files) > 0:
		write(files[r.IntN(len(files))])
	case k == 6 && len(files) > 0:
		p := files[r.IntN(len(files))]
		d.gone(p)
		os.Remove(d.path(p))
		s.say("%s smazal %s", d.name, p)
	case k == 7:
		p := d.somewhere()
		if os.Mkdir(d.path(p), 0o755) == nil {
			s.say("%s složka %s", d.name, p)
		}
	case k == 8 && len(dirs) > 0:
		p := dirs[r.IntN(len(dirs))]
		for _, q := range files {
			if under(q, p) {
				d.gone(q)
			}
		}
		os.RemoveAll(d.path(p))
		s.say("%s smazal složku %s", d.name, p)
	case k < 11 && len(files)+len(dirs) > 0: // přejmenovat
		all := append(files, dirs...)
		p, q := all[r.IntN(len(all))], d.somewhere()
		if x, err := os.Lstat(d.path(q)); err == nil {
			if y, err := os.Lstat(d.path(p)); p == q || err != nil || !os.SameFile(x, y) { // jen změna velikosti písmen projde
				return
			}
		}
		if under(q, p) {
			return
		}
		if os.Rename(d.path(p), d.path(q)) == nil {
			s.say("%s přejmenoval %s -> %s", d.name, p, q)
		}
	case len(files) > 0: // kopie
		p, q := files[r.IntN(len(files))], d.somewhere()
		if _, err := os.Lstat(d.path(q)); err == nil {
			return
		}
		if b, err := os.ReadFile(d.path(p)); err == nil && os.WriteFile(d.path(q), b, 0o644) == nil {
			s.say("%s kopie %s -> %s", d.name, p, q)
		}
	}
}

// contents vrátí všechny obsahy na disku zařízení, i v archivu.
func (d *simDev) contents(archive bool) map[string]bool {
	out := map[string]bool{}
	filepath.WalkDir(d.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if !archive && e.Name() == ctlDir {
				return filepath.SkipDir
			}
			return nil
		}
		if b, err := os.ReadFile(p); err == nil && strings.HasPrefix(string(b), "obsah ") {
			out[string(b)] = true
		}
		return nil
	})
	return out
}

func short(c string) string { return strings.TrimRight(c, "x") }

// engine spustí krok programu a ověří, že z disku nic nezmizelo.
func (d *simDev) engine(what string, run func()) {
	before, n := d.contents(false), len(d.s.log)
	run()
	after := d.contents(true)
	touched := slices.ContainsFunc(d.s.log[n:], func(l string) bool { return strings.Contains(l, "během kroku") })
	for c := range before {
		if _, still := d.s.alive[c]; !after[c] && (still || !touched) {
			d.s.fatal("%s: %s zničil obsah „%s“", d.name, what, short(c))
		}
	}
	if d.f.dead.Load() {
		d.f.Close()
		d.open(false)
	}
}

func (d *simDev) deliver() {
	if len(d.queue) == 0 {
		return
	}
	x := d.queue[0]
	d.queue = d.queue[1:]
	d.f.handle(x.peer, x.m)
}

func (d *simDev) scan() {
	f := d.f
	f.takeScan()
	f.goneN = 0
	if err := f.scan([]string{""}); err != nil && !f.dead.Load() {
		d.s.fatal("%s: porovnání: %v", d.name, err)
	}
	if f.guard > 0 {
		f.Decide(true)
	}
}

func (d *simDev) pull() {
	if !d.f.stopped() {
		d.f.pull()
	}
}

// choose: uživatel rozhodne o souborech, které zařízení kvůli názvu nepřevezme.
func (d *simDev) choose(act string) {
	var all []string
	for _, x := range d.f.Status().Stuck {
		if (act == Undo) == (x.Act == Skip) && (act == Undo || x.Act == "") && (d.s.calm || d.s.r.IntN(3) > 0) {
			all = append(all, x.Path)
		}
	}
	if len(all) == 0 {
		return
	}
	d.s.say("%s rozhodl %s: %q", d.name, act, all)
	if act == Remove {
		for _, o := range d.s.devs {
			for _, q := range o.files(false) {
				if slices.ContainsFunc(all, func(p string) bool { return q == p || under(q, p) }) {
					o.gone(q)
				}
			}
		}
	}
	d.engine("rozhodnutí", func() {
		if err := d.f.Settle(act, all); err != nil && !d.f.dead.Load() {
			d.s.fatal("%s: %s %q: %v", d.name, act, all, err)
		}
	})
}

func (s *sim) step() {
	d := s.devs[s.r.IntN(len(s.devs))]
	if s.names && s.r.IntN(8) == 0 { // ať je o čem rozhodovat: něco přijde, ale ne všechno a ne od všech
		last := s.devs[len(s.devs)-1]
		if d != last {
			d.engine("porovnání", d.scan)
		}
		for range s.r.IntN(12) {
			last.deliver()
		}
		if !last.f.whole.Load() {
			last.engine("porovnání", last.scan)
		}
		last.engine("převzetí", last.pull)
		last.choose([]string{Skip, Rename, Rename, Remove, Undo}[s.r.IntN(5)])
		return
	}
	switch k := s.r.IntN(100); {
	case k < 25:
		d.user()
	case k < 40:
		d.engine("porovnání", d.scan)
	case k < 60:
		d.engine("převzetí", d.pull)
	case k < 90:
		d.deliver()
	case k < 93:
		d.off = !d.off
		if !d.off {
			for _, p := range s.devs {
				if p != d && !p.off {
					d.f.handle(p.name, Msg{T: "up"})
					p.f.handle(d.name, Msg{T: "up"})
				}
			}
		}
		s.say("%s spojení %v", d.name, !d.off)
	case k < 96:
		d.queue = nil
		d.f.Close()
		d.open(false)
		s.say("%s restart", d.name)
	case k == 96:
		d.queue = nil
		d.f.Close()
		os.Remove(d.f.o.DB)
		d.open(false)
		s.say("%s ztracený index", d.name)
	default:
		time.Sleep(3 * time.Millisecond) // ať časy souborů nejsou vždy čerstvé
	}
}

func (d *simDev) tree() string {
	var b strings.Builder
	dirs, files := d.files(true), d.files(false)
	for _, p := range dirs {
		fmt.Fprintf(&b, "%s/\n", p)
	}
	for _, p := range files {
		c, _ := os.ReadFile(d.path(p))
		fmt.Fprintf(&b, "%s = %s\n", p, short(string(c)))
	}
	l := strings.Split(b.String(), "\n")
	slices.Sort(l)
	return strings.Join(l, "\n")
}

func (s *sim) settle() {
	s.calm = true
	s.say("=== klid ===")
	for _, d := range s.devs {
		d.off = false
	}
	same := 0
	for round := range 40 {
		time.Sleep(time.Millisecond)
		for _, d := range s.devs {
			for _, b := range d.f.back { // nečekat, ale počet pokusů nechat: po třetím se uvolní mazání, na které čeká nový soubor
				b.until = time.Time{}
			}
			d.engine("porovnání", d.scan)
			for _, p := range s.devs {
				if p != d {
					d.f.handle(p.name, Msg{T: "up"})
				}
			}
		}
		for busy := true; busy; {
			busy = false
			for _, d := range s.devs {
				for len(d.queue) > 0 {
					d.deliver()
					busy = true
				}
			}
		}
		for _, d := range s.devs {
			d.engine("převzetí", d.pull)
			if d.strict() { // na konci se vše přejmenuje, ať se dá porovnat
				d.choose(Undo)
				d.choose(Rename)
			}
		}
		want := s.devs[0].tree()
		ok := true
		for _, d := range s.devs {
			p, err := d.f.look()
			if err != nil {
				s.fatal("%v", err)
			}
			ok = ok && d.tree() == want && len(p.merge) == 0 && p.files64 == 0
		}
		if ok {
			if same++; same == 3 {
				s.say("srovnáno po %d kolech", round)
				return
			}
		} else {
			same = 0
		}
	}
	var b strings.Builder
	for _, d := range s.devs {
		fmt.Fprintf(&b, "== %s\n%s\npotíže %v\n", d.name, d.tree(), d.f.probs)
		for p, x := range d.f.back {
			fmt.Fprintf(&b, "čeká %s: %s\n", p, x.why)
		}
	}
	s.fatal("zařízení se nesrovnala:\n%s", b.String())
}

func runSim(t *testing.T, seed uint64, names bool) {
	s := &sim{t: t, names: names, r: rand.New(rand.NewPCG(seed, 1)), alive: map[string]string{}}
	base := t.TempDir()
	for i := range 2 + s.r.IntN(3) {
		d := &simDev{s: s, name: string(rune('P' + i))}
		d.root = filepath.Join(base, d.name)
		os.Mkdir(d.root, 0o755)
		s.devs = append(s.devs, d)
	}
	for _, d := range s.devs {
		for range s.r.IntN(4) { // složka už před přidáním nebyla prázdná
			d.user()
		}
		d.open(true)
	}
	defer func() {
		for _, d := range s.devs {
			d.f.Close()
		}
	}()
	if names {
		defer func() {
			n := map[string]int{}
			for _, l := range s.log {
				if i := strings.Index(l, " rozhodl "); i > 0 {
					n[strings.SplitN(l[i+9:], ":", 2)[0]]++
				}
			}
			t.Log("rozhodnutí", n)
		}()
	}
	for range 2 {
		s.calm = false
		for range 60 + s.r.IntN(240) {
			s.step()
		}
		s.settle()
		have := s.devs[0].contents(false)
		for c, where := range s.alive {
			if !have[c] {
				s.fatal("ztratil se obsah „%s“, vznikl v %s", short(c), where)
			}
		}
	}
}

func TestNahodne(t *testing.T) { randomRuns(t, false) }

// Jedno zařízení nedovolí některé názvy; uživatel je za běhu vynechává, přejmenovává a maže.
func TestNahodneNazvy(t *testing.T) { randomRuns(t, true) }

func randomRuns(t *testing.T, names bool) {
	if *seed1 != 0 {
		runSim(t, *seed1, names)
		return
	}
	n := *seeds
	if runtime.GOOS == "windows" {
		n = max(1, n/4) // souborové operace jsou tam řádově pomalejší
	}
	base := uint64(time.Now().UnixNano())
	if os.Getenv("CI") == "" {
		base = *from
	}
	for i := range n {
		seed := base + uint64(i)
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			runSim(t, seed, names)
		})
	}
}
