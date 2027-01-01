package folder

import (
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Stavy složky.
const (
	Done      = "hotovo"
	Comparing = "porovnavam"
	Moving    = "prenasim"
	Waiting   = "cekam"
	Paused    = "pozastaveno"
	Asking    = "rozhodnout"
	Full      = "malo-mista"
	Failed    = "chyba"
)

type Problem struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

type Current struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Have int64  `json:"have"`
}

type Status struct {
	Config
	State     string            `json:"state"`
	Err       string            `json:"err,omitempty"`
	Hold      string            `json:"hold,omitempty"`  // proč stojí, i když ji nikdo nepozastavil
	Guard     int               `json:"guard,omitempty"` // tolik souborů naráz zmizelo
	Files     int64             `json:"files"`
	Bytes     int64             `json:"bytes"`
	Hashed    int64             `json:"hashed,omitempty"`
	Left      int64             `json:"left"` // souborů a bajtů zbývá stáhnout
	LeftBytes int64             `json:"leftBytes"`
	AllBytes  int64             `json:"allBytes"`        // celá dávka
	Short     int64             `json:"short,omitempty"` // tolik místa v zařízení chybí
	Rate      int64             `json:"rate"`
	Sent      int64             `json:"sent"`
	Current   []Current         `json:"current"`
	Busy      int               `json:"busy,omitempty"` // souborů, do kterých se pořád píše a pošlou se později
	Logs      int               `json:"logs,omitempty"` // logů, které počkají na společné odeslání
	Problems  []Problem         `json:"problems"`
	Count     int               `json:"problemCount"`
	Stuck     []Stuck           `json:"stuck"`                // co tu kvůli názvu nejde převzít: čeká na rozhodnutí (bez act), nebo už rozhodnuté
	StuckN    int               `json:"stuckCount,omitempty"` // tolik souborů čeká na rozhodnutí; jsou i v problems a problemCount, starší rozhraní jinou zprávu neumí
	Remote    map[string]Remote `json:"remote"`               // kolik zbývá ostatním
	LastDone  time.Time         `json:"lastDone,omitzero"`
}

type Remote struct {
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
}

func (f *Folder) Status() Status {
	s := Status{Config: f.Config(), Rate: f.rate.PerSec(), Sent: f.sent.PerSec(), Current: []Current{}, Problems: []Problem{}, Stuck: []Stuck{}, Remote: map[string]Remote{}}
	if f.ready.Load() && !f.dead.Load() {
		f.st.db.View(func(tx *bolt.Tx) error {
			s.Files, s.Bytes = getNum(tx, "files"), getNum(tx, "bytes")
			for _, c := range choices(tx) {
				if c.Wait = c.Done; c.Act != Skip {
					c.Peers = slices.DeleteFunc(c.Peers, func(p string) bool { return !slices.Contains(s.Peers, p) })
					if c.Done && len(c.Peers) == 0 {
						continue
					}
				}
				s.Stuck = append(s.Stuck, c.Stuck)
			}
			return nil
		})
	}
	s.Hold = f.hold()
	f.mu.Lock()
	defer f.mu.Unlock()
	s.Err, s.Guard, s.LastDone, s.Count = f.err, f.guard, f.lastDone, len(f.probs)
	s.Left, s.LeftBytes = f.left()
	for _, h := range f.hot {
		if h.pending {
			s.Busy++
		}
	}
	s.Logs = len(f.lateLogs)
	s.AllBytes = f.need.bytes + f.need.doneBytes
	if s.Left > 0 {
		s.Short = f.shortLocked()
	}
	if f.scanning {
		s.Hashed = f.hashed
	}
	for _, j := range f.inflight {
		s.Current = append(s.Current, Current{j.path, j.size, j.have.Load()})
	}
	slices.SortFunc(s.Current, func(a, b Current) int { return strings.Compare(a.Path, b.Path) })
	for p, why := range f.probs {
		s.Problems = append(s.Problems, Problem{p, why})
	}
	ask := make([]Stuck, 0, len(f.stuck))
	for _, x := range f.stuck {
		ask = append(ask, *x)
		s.StuckN += x.count()
		s.Problems = append(s.Problems, Problem{x.Path, x.Why})
	}
	s.Count += s.StuckN
	slices.SortFunc(s.Stuck, func(a, b Stuck) int { return strings.Compare(a.Path, b.Path) })
	s.Stuck = append(ask[:min(200, len(ask))], s.Stuck[:min(200, len(s.Stuck))]...)
	slices.SortFunc(s.Problems, func(a, b Problem) int { return strings.Compare(a.Path, b.Path) })
	s.Problems = s.Problems[:min(50, len(s.Problems))]
	for p, m := range f.remote {
		s.Remote[p] = Remote{m.Files, m.Bytes}
	}
	switch {
	case s.Config.Paused || s.Hold != "":
		s.State = Paused
	case s.Err != "" || !f.ready.Load():
		s.State = Failed
	case s.Guard > 0:
		s.State = Asking
	case len(f.inflight) > 0:
		s.State = Moving
	case f.scanning && f.hashed > 0, !f.whole.Load():
		s.State = Comparing
	case s.Short > 0:
		s.State = Full
	case s.Left > int64(f.need.waiting):
		s.State = Moving
	case s.Left > 0:
		s.State = Waiting
	default:
		s.State = Done
	}
	return s
}
