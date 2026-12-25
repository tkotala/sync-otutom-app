// Package folder synchronizuje jednu složku. Návrh a důvody: docs/ARCHITEKTURA.md, oddíl 11.
package folder

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	ctlDir     = ".sync-otutom"
	minBlock   = 1 << 20
	maxBlock   = 8 << 20
	fewBlocks  = 2048
	maxEntries = 1000 // záznamů v jedné dávce indexu
)

// Version říká, které změny kterých replik obsah zahrnuje.
type Version map[string]uint64

type relation int

const (
	equal relation = iota
	older
	newer
	concurrent
)

func (v Version) cmp(w Version) relation {
	less, more := false, false
	for k, a := range v {
		if b := w[k]; a > b {
			more = true
		} else if a < b {
			less = true
		}
	}
	for k, b := range w {
		if _, ok := v[k]; !ok && b > 0 {
			less = true
		}
	}
	switch {
	case less && more:
		return concurrent
	case less:
		return older
	case more:
		return newer
	}
	return equal
}

func (v Version) join(w Version) Version {
	out := make(Version, len(v)+len(w))
	for k, a := range v {
		out[k] = a
	}
	for k, b := range w {
		out[k] = max(out[k], b)
	}
	return out
}

func (v Version) with(replica string, n uint64) Version {
	out := v.join(nil)
	out[replica] = n
	return out
}

// Entry je stav jedné cesty, jak si ho zařízení posílají.
type Entry struct {
	Path   string  `json:"p"`
	Dir    bool    `json:"d,omitempty"`
	Del    bool    `json:"x,omitempty"`
	Size   int64   `json:"s,omitempty"`
	Mod    int64   `json:"m,omitempty"` // čas změny v ns, patří k obsahu
	By     string  `json:"b,omitempty"` // název zařízení, které změnu udělalo
	Blocks []byte  `json:"h,omitempty"` // otisky SHA-256 za sebou
	V      Version `json:"v"`
}

func (e *Entry) file() bool { return !e.Dir && !e.Del }

// key je otisk obsahu; stejný key = stejný obsah.
func (e *Entry) key() string {
	switch {
	case e.Del:
		return "x"
	case e.Dir:
		return "d"
	}
	h := sha256.New()
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(e.Size))
	h.Write(n[:])
	h.Write(e.Blocks)
	return string(h.Sum(nil))
}

func (e *Entry) blocks() int { return len(e.Blocks) / sha256.Size }

func (e *Entry) block(i int) (hash []byte, off, n int64) {
	bs := blockSize(e.Size)
	off = int64(i) * bs
	return e.Blocks[i*sha256.Size : (i+1)*sha256.Size], off, min(bs, e.Size-off)
}

func blockSize(size int64) int64 {
	bs := int64(minBlock)
	for bs < maxBlock && size > bs*fewBlocks {
		bs *= 2
	}
	return bs
}

func (e *Entry) rank() int {
	switch {
	case e.Del:
		return 0
	case e.Dir:
		return 2
	}
	return 1
}

// wins rozhoduje mezi souběžnými změnami s různým obsahem, na všech zařízeních stejně.
func wins(a, b *Entry) bool {
	if x, y := a.rank(), b.rank(); x != y {
		return x > y
	}
	if a.Mod != b.Mod {
		return a.Mod > b.Mod
	}
	return a.key() > b.key()
}

var errBadEntry = errors.New("vadný záznam indexu")

// check ověří cizí záznam dřív, než se uloží.
func (e *Entry) check() error {
	if !validPath(e.Path) || len(e.V) == 0 || len(e.V) > 1000 || e.Dir && e.Del {
		return errBadEntry
	}
	if !e.file() {
		if e.Size != 0 || len(e.Blocks) != 0 {
			return errBadEntry
		}
		return nil
	}
	if bs := blockSize(e.Size); e.Size < 0 || e.Size > 1<<44 || int64(len(e.Blocks)) != (e.Size+bs-1)/bs*sha256.Size {
		return errBadEntry
	}
	return nil
}

func validPath(p string) bool {
	if p == "" || p == "." || len(p) > 4096 || !utf8.ValidString(p) || strings.IndexByte(p, 0) >= 0 ||
		path.Clean(p) != p || p[0] == '/' || p == ".." || strings.HasPrefix(p, "../") {
		return false
	}
	first, _, _ := strings.Cut(p, "/")
	return !strings.EqualFold(first, ctlDir)
}

// fold sjednotí názvy, které systém bez rozlišení velikosti písmen považuje za stejné.
func fold(p string) string { return strings.ToLower(norm.NFC.String(p)) }

func under(p, dir string) bool {
	return dir == "" || p == dir || len(p) > len(dir) && p[len(dir)] == '/' && p[:len(dir)] == dir
}
