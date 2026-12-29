package folder

import (
	"encoding/hex"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const tmpDir = ctlDir + "/tmp"

// partName je rozdělané stahování obsahu; stejné jméno má vždycky, aby se dalo navázat.
func partName(key string) string { return hex.EncodeToString([]byte(key)[:16]) + ".part" }

// spaceError: soubor se do zařízení nevejde.
type spaceError struct {
	missing int64
	rescans int // Folder.rescans v době zjištění
}

func (e *spaceError) Error() string { return "v zařízení je málo volného místa" }

// reserve zůstane na disku vždycky volná, zařízení s plným úložištěm přestává fungovat.
func reserve(total int64) int64 { return min(2<<30, total/20) }

// room vyhradí souboru místo. Počítá i s tím, co si už vzaly jiné rozdělané soubory.
func (f *Folder) room(j *job, size int64) error {
	f.mu.Lock()
	was := f.rescans
	f.mu.Unlock()
	avail, total, err := f.o.space(f.cfg().Path)
	if err != nil || total <= 0 { // systém to neřekne, plný disk pozná až zápis
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, x := range f.inflight {
		if x != j && x.granted {
			avail -= max(0, x.size-x.have.Load())
		}
	}
	if left := avail - size - reserve(total); left < 0 {
		return &spaceError{-left, was}
	}
	j.granted = true
	return nil
}

// sweep smaže rozdělaná stahování, která už nikdo nechce. Čerstvá nechá: nabídka po ztrátě indexu teprve přijde.
func (f *Folder) sweep(r *os.Root, files []task, age time.Duration) {
	want := make(map[string]bool, len(files))
	for _, t := range files {
		want[partName(t.key)] = true
	}
	f.mu.Lock()
	for _, j := range f.inflight {
		want[partName(j.key)] = true
	}
	f.mu.Unlock()
	n, size := 0, int64(0)
	for _, d := range entries(r, tmpDir) {
		if !isPart(d) || want[d.Name()] {
			continue
		}
		st, err := d.Info()
		if err != nil || time.Since(st.ModTime()) < age {
			continue
		}
		if r.Remove(filepath.Join(ctlDir, "tmp", d.Name())) == nil {
			n, size = n+1, size+st.Size()
		}
	}
	if n > 0 {
		f.o.Log("složka %s: smazáno %d nepotřebných rozdělaných stahování, %d B", f.cfg().Name, n, size)
	}
}

// isPart: jen soubory, které tak pojmenovala aplikace.
func isPart(d fs.DirEntry) bool {
	name, ok := strings.CutSuffix(d.Name(), ".part")
	_, err := hex.DecodeString(name)
	return ok && err == nil && len(name) == 32 && d.Type().IsRegular()
}

func entries(r *os.Root, dir string) []fs.DirEntry {
	d, err := r.Open(filepath.FromSlash(dir))
	if err != nil {
		return nil
	}
	defer d.Close()
	out, _ := d.ReadDir(-1)
	return out
}

// dropParts uklidí rozdělaná stahování složky, která se už nesynchronizuje. Koš a soubory uživatele nechá.
func dropParts(r *os.Root, dir string) (n int, size int64) {
	tmp := path.Join(dir, tmpDir)
	for _, d := range entries(r, tmp) {
		if !isPart(d) {
			continue
		}
		st, err := d.Info()
		if err == nil && r.Remove(filepath.FromSlash(path.Join(tmp, d.Name()))) == nil {
			n, size = n+1, size+st.Size()
		}
	}
	return
}

// Forget se volá po Close, když uživatel složku ze synchronizace odebral.
func (f *Folder) Forget() {
	if !f.ready.Load() {
		return
	}
	r, err := os.OpenRoot(f.cfg().Path)
	if err != nil {
		return
	}
	defer r.Close()
	if f.present(r) != nil { // na cestě je teď něco jiného
		return
	}
	if n, size := dropParts(r, ""); n > 0 {
		f.o.Log("složka %s: smazáno %d rozdělaných stahování, %d B", f.cfg().Name, n, size)
	}
}
