//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Výměna programu: nespustitelný nebo už jednou vrácený se nesmí dostat na místo dosavadního.
func TestSwap(t *testing.T) {
	d := t.TempDir()
	r, bin := running{filepath.Join(d, "rozhrani.url")}, filepath.Join(d, "sync-otutom")
	put := func(name, text string) string {
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	is := func(name, want string) {
		t.Helper()
		if b, _ := os.ReadFile(filepath.Join(d, name)); string(b) != want {
			t.Errorf("%s: %q", name, b)
		}
	}
	const old, good = "#!/bin/sh\necho stara\n", "#!/bin/sh\necho nova\n"
	put("sync-otutom", old)
	if swap(r, bin, put("spatny", "#!/bin/sh\nexit 3\n")) == nil || swap(r, bin, put("prazdny", "")) == nil {
		t.Error("nespustitelný program prošel")
	}
	is("sync-otutom", old)
	if err := swap(r, bin, put("dobry", good)); err != nil {
		t.Fatal(err)
	}
	is("sync-otutom", good)
	is("sync-otutom.predchozi", old)
	if x := readTrial(r); x.Ver != "nova" || x.Tries != 0 || x.Bad {
		t.Errorf("%+v", x)
	}
	writeTrial(r, trialFile{Ver: "nova", Bad: true})
	put("sync-otutom", old)
	if swap(r, bin, filepath.Join(d, "dobry")) == nil {
		t.Error("vrácená verze se nainstalovala znovu")
	}
	is("sync-otutom", old)
	if _, err := os.Stat(bin + ".nova"); err == nil {
		t.Error("zůstal pomocný soubor")
	}
}
