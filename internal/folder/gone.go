package folder

import (
	"cmp"
	"errors"
	"path"
	"slices"
	"strings"
)

// goneShow je nejvíc souborů, které se ukážou; počet a velikost platí vždy pro všechny.
const goneShow = 10000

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
	// Souhrn všech, i těch, co se neukážou: ze kterých složek hlavně jsou, o jaké soubory jde a z jaké doby.
	Top   []GoneDir      `json:"top"`
	Kinds map[string]int `json:"kinds"`
	From  int64          `json:"from"`
	To    int64          `json:"to"`
}

// GoneDir je složka, ze které zmizelo hodně souborů, i s podsložkami.
type GoneDir struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

var goneKinds = map[string]string{}

func init() {
	for k, exts := range map[string]string{
		"foto":      "jpg jpeg png gif webp heic heif bmp dng",
		"video":     "mp4 mkv avi mov webm 3gp m4v",
		"zvuk":      "mp3 m4a ogg opus wav flac aac amr",
		"dokument":  "pdf doc docx odt xls xlsx ods ppt pptx odp rtf epub jwpub csv txt md",
		"instalace": "apk exe msi deb dmg appimage",
		"archiv":    "zip rar 7z tar gz tgz xz",
		"program":   "py pyc js mjs ts css html java kt go c h cpp cs dart php sh xml gradle class so dll",
	} {
		for _, e := range strings.Fields(exts) {
			goneKinds["."+e] = k
		}
	}
}

// goneKind odhadne z cesty, o jaký soubor jde.
func goneKind(p string) string {
	if strings.Contains("/"+p, "/.git/") {
		return "git"
	}
	if isLog(p) {
		return "log"
	}
	if k := goneKinds[strings.ToLower(path.Ext(p))]; k != "" {
		return k
	}
	return "jine"
}

// sum spočítá souhrn. Do podsložky sestoupí, jen když je v ní skoro všechno; jinak pojmenuje celou složku.
func (g *Gone) sum() {
	dirs, subs := map[string]*GoneDir{}, map[string][]string{}
	g.Kinds = map[string]int{}
	for i, f := range g.Files {
		g.Kinds[goneKind(f.Path)]++
		if i == 0 || f.Mod < g.From {
			g.From = f.Mod
		}
		g.To = max(g.To, f.Mod)
		for d := f.Path; d != ""; {
			if d = path.Dir(d); d == "." {
				d = ""
			}
			if dirs[d] == nil {
				dirs[d] = &GoneDir{Path: d}
				if up := path.Dir(d); d != "" {
					subs[strings.TrimPrefix(up, ".")] = append(subs[strings.TrimPrefix(up, ".")], d)
				}
			}
			dirs[d].Count++
			dirs[d].Bytes += f.Size
		}
	}
	var walk func(d string)
	walk = func(d string) {
		x := dirs[d]
		if !slices.ContainsFunc(subs[d], func(s string) bool { return dirs[s].Count*10 >= x.Count*9 }) {
			g.Top = append(g.Top, *x)
			return
		}
		for _, s := range subs[d] {
			walk(s)
		}
	}
	if len(g.Files) > 0 {
		walk("")
	}
	slices.SortStableFunc(g.Top, func(a, b GoneDir) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Path, b.Path)) })
	g.Top = g.Top[:min(len(g.Top), 4)]
	for len(g.Top) > 1 && g.Top[len(g.Top)-1].Count*100 < len(g.Files) { // drobnosti jen v součtu
		g.Top = g.Top[:len(g.Top)-1]
	}
}

func (g *Gone) add(path string, size, mod int64) {
	g.Count++
	g.Bytes += size
	g.Files = append(g.Files, GoneFile{path, size, mod / 1e6})
}

// done spočítá souhrn, seřadí seznam podle cesty a uřízne ho na to, co se dá ukázat.
func (g *Gone) done() *Gone {
	g.sum()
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
