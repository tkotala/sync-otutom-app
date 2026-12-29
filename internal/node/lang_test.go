package node

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tkotala/sync-otutom-app/internal/texts"
)

// jazykovyWeb hraje web s podepsaným seznamem; soubory jde za běhu měnit.
func jazykovyWeb(t *testing.T) (put func(v string, packs map[string]string), files map[string][]byte, mu *sync.Mutex, asked map[string]int) {
	pub, key, _ := ed25519.GenerateKey(nil)
	oldKey, oldSites := releaseKey, updateSites
	t.Cleanup(func() { releaseKey, updateSites = oldKey, oldSites })
	releaseKey = pub
	files, asked, mu = map[string][]byte{}, map[string]int{}, &sync.Mutex{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/jazyky/"), ".json")
		asked[name]++
		if b, ok := files[name]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	updateSites = []struct{ name, url string }{{"web", s.URL + "/verze.json"}}
	put = func(v string, packs map[string]string) {
		l := &langList{V: v, Langs: map[string]langFile{}}
		mu.Lock()
		defer mu.Unlock()
		for k, p := range packs {
			h := sha256.Sum256([]byte(p))
			l.Langs[k] = langFile{Name: "Jazyk " + k, Size: int64(len(p)), SHA: hex.EncodeToString(h[:])}
			files[k] = []byte(p)
		}
		l.Sig = ed25519.Sign(key, l.signed())
		files["seznam"], _ = json.Marshal(l)
	}
	return
}

func TestJazyk(t *testing.T) {
	put, files, mu, asked := jazykovyWeb(t)
	core := texts.Core()[0]
	pack := func(to string) string {
		b, _ := json.Marshal(map[string]string{"Add folder": to, core.En: "K " + to})
		return string(b)
	}
	put(v1, map[string]string{"de": pack("Ordner"), "pl": pack("Folder")})
	n := startVer(t, "A", true)
	if n.Lang("cs-CZ") != nil || n.Lang("de").Code != "en" {
		t.Fatal("bez výběru má platit jazyk systému, neznámý anglicky")
	}
	if o := n.Languages(); o.Err != "" || len(o.Langs) != 4 || o.Langs[1].Code != "de" || o.Langs[1].Have {
		t.Fatalf("nabídka: %+v", o)
	}
	if err := n.SetLang("de"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if asked["pl"] != 0 || asked["de"] != 1 {
		t.Errorf("má se stáhnout jen vybraný: %v", asked)
	}
	mu.Unlock()
	if l := n.Lang("cs"); l == nil || l.Code != "de" || l.Texts["Add folder"] != "Ordner" {
		t.Fatalf("vybraný jazyk neplatí: %+v", l)
	}
	// Po novém spuštění platí i bez webu.
	if p := n.loadPack(n.langStored(), "de"); p == nil {
		t.Error("uložený balíček nejde načíst")
	}
	// Podvržený balíček, starší seznam a cizí podpis neprojdou, dosavadní zůstane.
	mu.Lock()
	files["pl"] = []byte(`{"Add folder":"podvrh"}`)
	mu.Unlock()
	if err := n.SetLang("pl"); err == nil || n.Lang("").Code != "de" {
		t.Errorf("podvržený balíček: %v", err)
	}
	put("2020-01-01 00.00 aaaaaaa", map[string]string{"pl": pack("Folder")})
	if err := n.SetLang("pl"); err == nil {
		t.Error("starší seznam prošel")
	}
	mu.Lock()
	files["seznam"] = []byte(strings.Replace(string(files["seznam"]), "2020-", "2029-", 1))
	mu.Unlock()
	if err := n.SetLang("pl"); err == nil {
		t.Error("seznam s vadným podpisem prošel")
	}
	// Nová podoba se vymění sama.
	put(v3, map[string]string{"de": pack("Ordner 2")})
	n.langRefresh()
	if l := n.Lang(""); l.Texts["Add folder"] != "Ordner 2" {
		t.Errorf("balíček se neobnovil: %v", l.Texts)
	}
	for _, bad := range []string{"../x", "DE", "seznam/../de", "xx"} {
		if n.SetLang(bad) == nil {
			t.Errorf("prošel kód %q", bad)
		}
	}
	// Poškozený soubor na disku se nepoužije.
	os.WriteFile(n.langPath("de"), []byte(`{}`), 0o600)
	if n.loadPack(n.langStored(), "de") != nil {
		t.Error("poškozený balíček prošel")
	}
	if err := n.SetLang(""); err != nil || n.Lang("cs") != nil {
		t.Errorf("návrat k jazyku systému: %v", err)
	}
}

func TestJazykBezInternetu(t *testing.T) {
	put, _, _, asked := jazykovyWeb(t)
	put(v1, map[string]string{"de": `{"Add folder":"Ordner"}`})
	n := startVer(t, "A", true)
	s := n.State().Switches
	s.Internet = false
	n.SetSwitches(s)
	if err := n.SetLang("de"); err == nil || len(asked) != 0 {
		t.Errorf("s vypnutým internetem se nemá stahovat: %v %v", err, asked)
	}
	if o := n.Languages(); len(o.Langs) != 2 || o.Err != "internet je vypnutý" {
		t.Errorf("nabídka bez internetu: %+v", o)
	}
}

// TestVydaneJazyky ověří skutečný podepsaný seznam z jazyky/balicky.py: JAZYKY=<kam>/jazyky go test -run VydaneJazyky.
func TestVydaneJazyky(t *testing.T) {
	d := os.Getenv("JAZYKY")
	if d == "" {
		t.Skip("bez JAZYKY")
	}
	b, err := os.ReadFile(filepath.Join(d, "seznam.json"))
	if err != nil {
		t.Fatal(err)
	}
	l := readLangs(b)
	if l == nil {
		t.Fatal("seznam nemá platný podpis")
	}
	for k := range l.Langs {
		b, err := os.ReadFile(filepath.Join(d, k+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := openPack(l, k, b); err != nil || !langCode.MatchString(k) || len(b) > langPackMax {
			t.Errorf("%s: %v", k, err)
		}
	}
}
