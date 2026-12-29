package node

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const v1, v2, v3 = "2026-12-25 02.45 56c4192", "2026-12-25 13.30 a271411", "2026-12-26 09.00 0123abc"

func TestReadVersion(t *testing.T) {
	for in, want := range map[string]string{
		`{"verze":"` + v2 + `"}`:                                    v2,
		`[{"tag_name":"v-2026-12-25-13.30-a271411","draft":false}]`: v2,
		`[]`: "", `{}`: "", `<html>`: "", `{"verze":"<b>"}`: "", `[{"tag_name":"v-1.0"}]`: "",
	} {
		if got, err := readVersion([]byte(in)); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
}

func TestUpdate(t *testing.T) {
	n := &Node{version: v2}
	n.cfg.Peers = []PeerConfig{{ID: "x", Name: "Tablet"}, {ID: "y", Name: "Mobil"}}
	n.peerVersion(&n.cfg.Peers[0], v1, "and")
	n.peerVersion(&n.cfg.Peers[1], "9999-99-99 <script>", "../x")
	if u := n.updateState(); u.New != "" {
		t.Fatal("starší nebo vadná verze se hlásí", u)
	}
	n.peerVersion(&n.cfg.Peers[1], v3, "win")
	if u := n.updateState(); u.New != v3 || u.From != "Mobil" || !u.Peer {
		t.Fatal(u)
	}
	n.cfg.SkipVersion = v3
	if u := n.updateState(); u.New != "" {
		t.Fatal("přeskočená verze se hlásí", u)
	}
	n.cfg.SkipVersion, n.version = "", "vývoj"
	if u := n.updateState(); u.New != "" {
		t.Fatal("vývojová kopie se hlásí", u)
	}
}

// První adresa neodpoví správně, použije se druhá. Bez povoleného internetu se nikam nevolá.
func TestCheckUpdate(t *testing.T) {
	hits := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/news/feed.xml") {
			http.NotFound(w, r)
			return
		}
		hits++
		if r.URL.Path == "/web" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`[{"tag_name":"v-2026-12-26-09.00-0123abc"}]`))
	}))
	defer s.Close()
	old := updateSites
	defer func() { updateSites = old }()
	updateSites = updateSites[:0:0]
	for _, x := range []string{"web", "git"} {
		updateSites = append(updateSites, struct{ name, url string }{x, s.URL + "/" + x})
	}
	n := start(t, t.TempDir(), "A")
	n.version = v2
	if err := n.CheckUpdate(); err != nil {
		t.Fatal(err)
	}
	if u := n.State().Update; u.New != v3 || u.From != "git" || hits != 2 {
		t.Fatal(u, hits)
	}
	sw := n.State().Switches
	sw.Internet = false
	n.SetSwitches(sw)
	if err := n.CheckUpdate(); err == nil || hits != 2 {
		t.Fatal("volalo se i s vypnutým internetem", err, hits)
	}
}
