package folder

import (
	"errors"
	"slices"
	"strings"
)

// goneShow je nejvíc souborů, které se ukážou; počet a velikost platí vždy pro všechny.
const goneShow = 3000

// GoneFile je soubor, na jehož smazání se pojistka ptá.
type GoneFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mod  int64  `json:"mod"` // čas změny v ms
}

// Gone je přehled k rozhodnutí: co přesně naráz zmizelo.
type Gone struct {
	Count int        `json:"count"`
	Bytes int64      `json:"bytes"`
	Files []GoneFile `json:"files"`
}

func (g *Gone) add(path string, size, mod int64) {
	g.Count++
	g.Bytes += size
	g.Files = append(g.Files, GoneFile{path, size, mod / 1e6})
}

// done seřadí seznam podle cesty a uřízne ho na to, co se dá ukázat.
func (g *Gone) done() *Gone {
	slices.SortFunc(g.Files, func(a, b GoneFile) int { return strings.Compare(a.Path, b.Path) })
	g.Files = slices.Clone(g.Files[:min(len(g.Files), goneShow)])
	return g
}

var errNoGone = errors.New("není o čem rozhodovat")

// Gone vrátí soubory, které čekají na rozhodnutí.
func (f *Folder) Gone() (*Gone, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.guard == 0 || f.gone == nil {
		return nil, errNoGone
	}
	return f.gone, nil
}

// Gone vrátí soubory, které zmizely na jedné straně a čekají na rozhodnutí.
func (s *Server) Gone() (*Gone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == 0 || s.gone == nil {
		return nil, errNoGone
	}
	return s.gone, nil
}
