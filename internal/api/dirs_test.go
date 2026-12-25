package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlaces(t *testing.T) {
	d := t.TempDir()
	card := filepath.Join(d, "1A2B-3C4D")
	os.MkdirAll(filepath.Join(card, "Hudba"), 0o755)
	s := &Server{Places: func() []Place { return []Place{{d, "Vnitřní"}, {card, "SD karta"}, {card, "podruhé"}, {"", ""}} }}
	if l := s.listDirs(""); len(l.Dirs) != 2 || l.Names[card] != "SD karta" {
		t.Fatalf("%+v", l)
	}
	if l := s.listDirs(card); l.Parent != "" || len(l.Dirs) != 1 { // z karty se jde zpět na výběr úložiště
		t.Fatalf("%+v", l)
	}
	if l := (&Server{}).listDirs(""); len(l.Dirs) == 0 {
		t.Fatal("bez dodaných úložišť musí zůstat obvyklá místa")
	}
}
