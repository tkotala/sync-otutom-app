package folder

import (
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Soubory ve složkách Log, Logy a Logs se mění pořád a nikdo na ně nečeká. Posílají se až po ostatních, společně jednou
// za logEvery a ne přes Bluetooth. Přepsaná podoba do koše nejde, smazaný log v něm zůstane logTrash.

const (
	logEvery  = 30 * time.Minute
	logWindow = time.Minute // jak dlouho po otevření ještě smí odejít, co se teprve porovnává
	logTrash  = 3
)

// isLog: soubor leží v některé složce s logy. Skryté složky ne, třeba .git/logs patří ke zbytku.
func isLog(p string) (yes bool) {
	for s := range strings.SplitSeq(path.Dir(p), "/") {
		if len(s) > 1 && s[0] == '.' {
			return false
		}
		switch strings.ToLower(s) {
		case "log", "logy", "logs":
			yes = true
		}
	}
	return
}

// isLog zná i název celé složky: synchronizovat jde i samotná složka Logy.
func (f *Folder) isLog(p string) bool { return isLog(filepath.Base(f.cfg().Path) + "/" + p) }

// weight je velikost pro výběr cesty. Log přes Bluetooth nejde nikdy, i kdyby byl malý.
func (f *Folder) weight(e *Entry) int64 {
	if f.isLog(e.Path) {
		return max(e.Size, 1<<60)
	}
	return e.Size
}

// holdLog řekne, zda log počká na společné odeslání. Po startu a na vyžádání druhé strany nečeká.
func (f *Folder) holdLog(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.o.eager || f.must[p] || !f.whole.Load() {
		return false
	}
	switch since := time.Since(f.logOpen); {
	case since >= f.o.logEvery:
		f.logOpen = time.Now()
		return false
	case since < min(logWindow, f.o.logEvery/2):
		if h := f.hot[p]; h == nil || h.last.Before(f.logOpen) {
			return false
		}
	}
	f.lateLogs[p] = true
	if f.logTimer == nil {
		f.logTimer = time.AfterFunc(time.Until(f.logOpen.Add(f.o.logEvery))+10*time.Millisecond, f.SendLogs)
	}
	return true
}

// SendLogs pošle odložené logy hned.
func (f *Folder) SendLogs() {
	if f.stopped() {
		return
	}
	f.mu.Lock()
	if f.logTimer != nil {
		f.logTimer.Stop()
		f.logTimer = nil
	}
	f.logOpen = time.Now()
	paths := make([]string, 0, len(f.lateLogs))
	for p := range f.lateLogs {
		paths = append(paths, p)
	}
	clear(f.lateLogs)
	f.mu.Unlock()
	if len(paths) > 0 {
		f.noticed(paths...)
	}
}

// logsLast dá logy na konec, jinak pořadí nechá.
func (f *Folder) logsLast(files []task) []task {
	var logs []task
	rest := files[:0:0]
	for _, t := range files {
		if f.isLog(t.path) {
			logs = append(logs, t)
		} else {
			rest = append(rest, t)
		}
	}
	return append(rest, logs...)
}

// oldLogs smaže logy z jednoho dne koše. Ostatní soubory tam zůstanou, dokud platí nastavená doba.
func (f *Folder) oldLogs(r rootFS, day string) (n int) {
	base := ctlDir + "/archiv/" + day
	fs.WalkDir(r.FS(), base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rest := strings.TrimPrefix(p, base+"/")
		for strings.HasPrefix(rest, "_/") {
			rest = rest[2:]
		}
		if f.isLog(rest) && r.Remove(filepath.FromSlash(p)) == nil {
			n++
		}
		return nil
	})
	return
}

type rootFS interface {
	FS() fs.FS
	Remove(string) error
}
