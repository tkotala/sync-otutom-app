//go:build !windows

package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/fsnotify/fsnotify"
)

func (w *watcher) start(root string) error {
	n, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	if err = n.Add(root); err != nil {
		n.Close()
		return err
	}
	w.stop = func() { n.Close() }
	w.wg.Add(2)
	go func() {
		defer w.wg.Done()
		w.add(n, root, root)
	}()
	go func() {
		defer w.wg.Done()
		for {
			select {
			case e, ok := <-n.Events:
				if !ok {
					return
				}
				p, ok := rel(root, e.Name)
				if !ok || p != "." && ignored(p, w.f.cfg().Ignore) {
					continue
				}
				if e.Has(fsnotify.Create) {
					if st, err := os.Lstat(e.Name); err == nil && st.IsDir() {
						w.add(n, root, e.Name) // co v ní vzniklo dřív, najde porovnání
					}
				}
				w.changed(p)
			case err, ok := <-n.Errors:
				if !ok {
					return
				}
				w.f.o.Log("složka %s: hlášení změn: %v", w.f.cfg().Name, err)
				w.changed("")
			}
		}
	}()
	return nil
}

func (w *watcher) add(n *fsnotify.Watcher, root, from string) {
	failed := 0
	filepath.WalkDir(from, func(full string, d fs.DirEntry, err error) error {
		if w.f.dead.Load() {
			return filepath.SkipAll
		}
		if err != nil || !d.IsDir() {
			return nil
		}
		if p, ok := rel(root, full); !ok || p != "." && ignored(p, w.f.cfg().Ignore) {
			return filepath.SkipDir
		}
		if err := n.Add(full); errors.Is(err, fsnotify.ErrClosed) {
			failed = 0
			return filepath.SkipAll
		} else if err != nil {
			failed++
		}
		return nil
	})
	if failed > 0 {
		w.fail()
		w.f.o.Log("složka %s: %d podsložek systém nehlídá, změny v nich najde pravidelné procházení", w.f.cfg().Name, failed)
	}
}
