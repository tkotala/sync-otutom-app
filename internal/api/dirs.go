package api

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type dirList struct {
	Path   string            `json:"path"` // prázdné = výběr úložiště
	Parent string            `json:"parent"`
	Up     bool              `json:"up"`
	Dirs   []string          `json:"dirs"`            // celé cesty
	Names  map[string]string `json:"names,omitempty"` // názvy úložišť
	Err    string            `json:"err,omitempty"`
}

// roots vrátí místa, od kterých má smysl vybírat.
func roots() (out []string) {
	switch runtime.GOOS {
	case "windows":
		if h, err := os.UserHomeDir(); err == nil {
			out = append(out, h)
		}
		for c := 'A'; c <= 'Z'; c++ {
			if p := string(c) + `:\`; exists(p) {
				out = append(out, p)
			}
		}
	case "android":
		out = append(out, "/storage/emulated/0")
	default:
		if h, err := os.UserHomeDir(); err == nil {
			out = append(out, h)
		}
		for _, p := range []string{"/mnt", "/media", "/srv", "/"} {
			if exists(p) {
				out = append(out, p)
			}
		}
	}
	return
}

func exists(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// places: úložiště od systému, jinak obvyklá místa.
func (s *Server) places() (paths []string, names map[string]string) {
	if s.Places != nil {
		names = map[string]string{}
		for _, p := range s.Places() {
			if p.Path = filepath.Clean(p.Path); filepath.IsAbs(p.Path) && !slices.Contains(paths, p.Path) {
				paths = append(paths, p.Path)
				names[p.Path] = p.Name
			}
		}
	}
	if len(paths) == 0 {
		return roots(), nil
	}
	return
}

// listDirs vypíše podsložky pro výběr v rozhraní; skryté dá na konec.
func (s *Server) listDirs(p string) dirList {
	top, names := s.places()
	if p == "" {
		return dirList{Dirs: top, Names: names}
	}
	p = filepath.Clean(p)
	d := dirList{Path: p, Up: true, Dirs: []string{}}
	if up := filepath.Dir(p); up != p && !slices.Contains(top, p) {
		d.Parent = up
	}
	list, err := os.ReadDir(p)
	if err != nil {
		d.Err = "složku nejde otevřít"
	}
	for _, e := range list {
		q := filepath.Join(p, e.Name())
		if !strings.HasPrefix(e.Name(), ".sync-otutom") && (e.IsDir() || e.Type()&os.ModeSymlink != 0 && exists(q)) {
			d.Dirs = append(d.Dirs, q)
		}
	}
	dot := func(p string) bool { return strings.HasPrefix(filepath.Base(p), ".") }
	slices.SortFunc(d.Dirs, func(a, b string) int {
		if dot(a) != dot(b) {
			if dot(a) {
				return 1
			}
			return -1
		}
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	return d
}

func (s *Server) makeDir(parent, name string) (dirList, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.Trim(name, ".") == "" || strings.ContainsAny(name, `<>:"/\|?*`) || !filepath.IsAbs(parent) {
		return dirList{}, errors.New("tenhle název složky nejde použít")
	}
	p := filepath.Join(parent, name)
	if err := os.Mkdir(p, 0o755); err != nil && !os.IsExist(err) {
		return dirList{}, errors.New("složku nejde vytvořit")
	}
	return s.listDirs(p), nil
}
