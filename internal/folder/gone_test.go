package folder

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

// Souhrn k rozhodnutí pojmenuje složku, o kterou jde, a ne stovky podsložek v ní.
func TestSouhrnZmizelych(t *testing.T) {
	g := &Gone{}
	for i := range 1000 {
		g.add(fmt.Sprintf("Quick Share/Notes/Doplňky/Intranet/.git/objects/%02x/%d", i%256, i), 10, 5e6)
	}
	for i := range 400 {
		g.add(fmt.Sprintf("Quick Share/Notes/Doplňky/Intranet/app/%d.py", i), 10, 9e6)
	}
	for i := range 60 {
		g.add(fmt.Sprintf("Quick Share/Notes/Logy/%d.log.txt", i), 1, 7e6)
	}
	g.add("foto.JPG", 1, 7e6)
	g.done()
	want := []GoneDir{{"Quick Share/Notes/Doplňky/Intranet", 1400, 14000}, {"Quick Share/Notes/Logy", 60, 60}}
	if !slices.Equal(g.Top, want) || g.From != 5 || g.To != 9 || !maps.Equal(g.Kinds, map[string]int{"git": 1000, "program": 400, "log": 60, "foto": 1}) {
		t.Fatalf("souhrn: %+v %v %d %d", g.Top, g.Kinds, g.From, g.To)
	}
	g = &Gone{}
	g.add("a.txt", 1, 1e6)
	g.add("b.txt", 1, 1e6)
	if g.done(); !slices.Equal(g.Top, []GoneDir{{"", 2, 2}}) {
		t.Fatalf("soubory přímo ve složce: %+v", g.Top)
	}
	(&Gone{}).done()
}
