package folder

import (
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// watcher sbírá změny ze systému a po krátkém klidu je předá k porovnání.
// Kde systém změny nehlásí, zůstává pravidelné procházení.
type watcher struct {
	f    *Folder
	stop func()
	wg   sync.WaitGroup

	mu    sync.Mutex
	bad   bool // systém některé změny nehlásí
	paths map[string]bool
	first time.Time
	timer *time.Timer
	dead  bool
}

const (
	calm    = time.Second
	calmMax = 10 * time.Second
)

func newWatcher(f *Folder) *watcher {
	w := &watcher{f: f, paths: map[string]bool{}, stop: func() {}}
	if err := w.start(f.cfg().Path); err != nil {
		w.fail()
		f.o.Log("složka %s: systém nehlásí změny, budu ji pravidelně procházet: %v", f.cfg().Name, err)
	}
	return w
}

func (w *watcher) fail() { w.mu.Lock(); w.bad = true; w.mu.Unlock() }
func (w *watcher) good() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.bad
}

// changed přijme cestu od kořene složky; "" = nevíme co, projít vše.
func (w *watcher) changed(p string) {
	p = filepath.ToSlash(p)
	if p == "." {
		p = ""
	}
	if p != "" && ignored(p, w.f.cfg().Ignore) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dead {
		return
	}
	if len(w.paths) == 0 {
		w.first = time.Now()
	}
	w.paths[p] = true
	wait := calm
	if time.Since(w.first) > calmMax {
		wait = 0
	}
	if w.timer == nil {
		w.timer = time.AfterFunc(wait, w.flush)
	} else {
		w.timer.Reset(wait)
	}
}

func (w *watcher) flush() {
	w.mu.Lock()
	list := make([]string, 0, len(w.paths))
	for p := range w.paths {
		list = append(list, p)
	}
	clear(w.paths)
	dead := w.dead
	w.mu.Unlock()
	if !dead && len(list) > 0 {
		w.f.noticed(list...)
	}
}

func (w *watcher) close() {
	w.mu.Lock()
	w.dead = true
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.stop()
	w.wg.Wait()
}

// rel převede cestu od systému na cestu ve složce.
func rel(root, full string) (string, bool) {
	p, err := filepath.Rel(root, full)
	if err != nil || p == ".." || strings.HasPrefix(p, ".."+string(filepath.Separator)) {
		return "", false
	}
	return path.Clean(filepath.ToSlash(p)), true
}
