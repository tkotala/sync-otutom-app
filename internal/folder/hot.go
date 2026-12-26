package folder

import (
	"io/fs"
	"time"
)

// Soubor, do kterého se pořád píše (log, databáze), by se jinak posílal celý po každém zápisu a každá verze by skončila
// v koši druhé strany. První změny jdou hned, další se spojí: pošlou se po minutě klidu, nejpozději za hotMax.

const hotCalm = time.Minute

var hotWait = []time.Duration{0, 0, 0, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

type hot struct {
	n       int       // kolik změn se poslalo krátce po sobě
	last    time.Time // kdy naposledy
	pending bool      // má změnu, která čeká
}

// published započítá poslanou změnu. Volat s f.mu.
func (f *Folder) published(p string) {
	h := f.hot[p]
	if h == nil {
		h = &hot{}
		f.hot[p] = h
	}
	if time.Since(h.last) > 30*time.Minute {
		h.n = 0
	}
	h.n, h.last, h.pending = h.n+1, time.Now(), false
}

// postpone řekne, zda změna ještě počká, a zařídí, aby se na ni nezapomnělo.
func (f *Folder) postpone(p string, st fs.FileInfo) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hot[p]
	if h == nil || f.o.eager || f.must[p] {
		return false
	}
	wait := min(time.Until(h.last.Add(f.o.hotWait[min(h.n, len(f.o.hotWait)-1)])), time.Until(st.ModTime().Add(f.o.hotCalm)))
	if wait <= 0 {
		return false
	}
	if !h.pending {
		h.pending = true
		time.AfterFunc(wait+10*time.Millisecond, func() {
			f.mu.Lock()
			h.pending = false
			f.mu.Unlock()
			f.noticed(p)
		})
	}
	return true
}

// settled: cesta je porovnaná s indexem, vynucené porovnání splněno. Volat s f.mu.
func (f *Folder) settled(p string) {
	delete(f.must, p)
	delete(f.lateLogs, p)
}

// coolDown zapomene, co se už dlouho nemění. Volat s f.mu.
func (f *Folder) coolDown() {
	for p, h := range f.hot {
		if !h.pending && time.Since(h.last) > 30*time.Minute {
			delete(f.hot, p)
		}
	}
}
