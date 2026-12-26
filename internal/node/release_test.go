package node

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// vydavatel podepisuje zkušebním klíčem a hraje web s instalačkami.
func vydavatel(t *testing.T) (sign func(v string, data []byte) *release, serve func(r *release, data []byte), hits func() int) {
	pub, key, _ := ed25519.GenerateKey(nil)
	oldKey, oldSites := releaseKey, updateSites
	t.Cleanup(func() { releaseKey, updateSites = oldKey, oldSites })
	releaseKey = pub
	sign = func(v string, data []byte) *release {
		h := sha256.Sum256(data)
		r := &release{V: v, Files: map[string]relFile{}}
		for plat := range relExt {
			r.Files[plat] = relFile{Path: "/stahnout/x", Size: int64(len(data)), SHA: hex.EncodeToString(h[:])}
		}
		r.Sig = ed25519.Sign(key, r.signed())
		return r
	}
	n := make(chan int, 1)
	n <- 0
	serve = func(r *release, data []byte) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.URL.Path == "/verze.json" {
				json.NewEncoder(w).Encode(r)
				return
			}
			n <- <-n + 1
			http.ServeContent(w, q, "x", time.Time{}, bytes.NewReader(data))
		}))
		t.Cleanup(s.Close)
		updateSites = []struct{ name, url string }{{"web", s.URL + "/verze.json"}}
	}
	return sign, serve, func() int { x := <-n; n <- x; return x }
}

func startVer(t *testing.T, name string, noWeb bool) *Node {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "cfg"), 0o700)
	if noWeb {
		os.WriteFile(filepath.Join(d, "cfg", "nastaveni.json"), []byte(`{"noWeb":true}`), 0o600)
	}
	n, err := Start(Options{Dir: filepath.Join(d, "cfg"), Name: name, Received: filepath.Join(d, "in"), LogDir: filepath.Join(d, "log"),
		Port: -1, Platform: fakePlatform{}, NoMDNS: true, Version: v1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(name + ":\n" + strings.Join(n.log.lines(), "\n"))
		}
		n.Close()
	})
	return n
}

// Jedno zařízení stáhne novou verzi z webu, druhé si ji vezme od něj a zbývá ji jen nainstalovat.
func TestPredaniVerze(t *testing.T) {
	sign, serve, hits := vydavatel(t)
	_, data := file(t, 3*relChunk+77)
	r := sign(v3, data)
	serve(r, data)
	a, b := startVer(t, "A", true), startVer(t, "B", true)
	pair(t, a, b)
	if err := a.CheckUpdate(); err != nil {
		t.Fatal(err)
	}
	until(t, "instalačka na obou", 20*time.Second, func() bool { return a.State().Update.Ready && b.State().Update.Ready })
	if n := hits(); n != 1 {
		t.Errorf("z webu se stahovalo %d×", n)
	}
	path, err := b.Installer()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Error("instalačka se cestou změnila")
	}
	until(t, "stav u zařízení", 5*time.Second, func() bool { p := a.State().Peers[0]; return p.Ver == v1 && p.Upd == "pripravena" })
	// Poškozená na disku se nespustí a zmizí.
	os.WriteFile(path, bytes.Repeat([]byte("x"), len(data)), 0o600)
	if _, err := b.Installer(); err == nil {
		t.Error("poškozená instalačka prošla")
	}
	until(t, "stáhne se znovu", 20*time.Second, func() bool { _, err := b.Installer(); return err == nil })
}

func TestCiziPodpis(t *testing.T) {
	sign, _, _ := vydavatel(t)
	n := startVer(t, "A", true)
	bad := sign(v3, []byte("program"))
	bad.Files["lin"] = relFile{Path: "/stahnout/x", Size: 5, SHA: bad.Files["lin"].SHA}
	other := sign(v3, []byte("program"))
	other.V = "2027-01-01 00.00 0123abc"
	for _, r := range []*release{nil, {}, {V: v3}, bad, other, sign("2026-12-01 00.00 0123abc", []byte("starší"))} {
		n.adopt(r)
	}
	if n.upd.rel != nil {
		t.Fatal("přijalo se vydání bez platného podpisu nebo starší", n.upd.rel)
	}
	r := sign(v3, []byte("program"))
	n.adopt(r)
	l := &relLoad{r: r, plat: "lin"}
	if ok, err := n.relWrite(l, []byte("virus!!")); ok || err == nil {
		t.Fatal("soubor s jiným otiskem prošel")
	}
	if n.State().Update.Ready {
		t.Fatal("vadný soubor se tváří jako připravený")
	}
}

// Seznam, který vydal web/stavba.py, musí projít klíčem v aplikaci.
func TestVydanySeznam(t *testing.T) {
	p := os.Getenv("VYDANI")
	if p == "" {
		t.Skip("jen při vydání, VYDANI=verze.json")
	}
	b, err := os.ReadFile(p)
	var r *release
	if err != nil || json.Unmarshal(b, &r) != nil || !r.valid() {
		t.Fatal("podpis neplatí", err)
	}
}
