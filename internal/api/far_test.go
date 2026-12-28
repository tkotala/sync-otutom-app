package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/node"
)

// farHost je program na počítači, který si pamatuje, že měl skončit.
type farHost struct{ quit bool }

func (h *farHost) Autostart() bool         { return true }
func (h *farHost) SetAutostart(bool) error { return nil }
func (h *farHost) Boot() *bool             { return nil }
func (h *farHost) SetBoot(bool) error      { return nil }
func (h *farHost) Quit()                   { h.quit = true }
func (h *farHost) Install(string) error    { return errors.New("ne") }
func (h *farHost) SelfUpdate() bool        { return false }

func farNode(t *testing.T, name string) (*Server, string) {
	d := t.TempDir()
	n, err := node.Start(node.Options{Dir: d, Name: name, Received: filepath.Join(d, "in"), Port: -1, Platform: noNet{}, NoMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	s, err := Start(n, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, d
}

// Telefon ovládá server: uloží heslo, založí na něm složku, přežije odhlášení a po změně hesla ho nezkouší pořád dokola.
func TestFar(t *testing.T) {
	phone, dir := farNode(t, "Telefon")
	srv, _ := farNode(t, "Data")
	host := &farHost{}
	srv.Host = host
	srv.acc = startAccess(srv, srv.n.Dir(), 0)
	const pass = "správné heslo 1"
	if err := srv.acc.set(pass, false); err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", srv.acc.port)
	ask := func(method, path string, in any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(in)
		q, _ := http.NewRequest(method, "http://"+phone.host+"/api/"+path, strings.NewReader(string(b)))
		q.Header.Set("X-Token", phone.token)
		a, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Body.Close()
		raw, _ := io.ReadAll(a.Body)
		var out map[string]any
		json.Unmarshal(raw, &out)
		if a.StatusCode == http.StatusUnauthorized {
			t.Errorf("%s: 401 by na stránce otevřelo přihlášení k místní aplikaci", path)
		}
		return a.StatusCode, out
	}
	bad := func(what, path string, in any, text string) {
		t.Helper()
		if c, o := ask("POST", path, in); c != 400 || !strings.Contains(fmt.Sprint(o["error"]), text) {
			t.Errorf("%s: %d %v", what, c, o)
		}
	}
	bad("špatné heslo", "far/set", node.FarInput{Addr: addr, Password: "úplně jiné heslo"}, "nesouhlasí")
	bad("bez hesla", "far/set", node.FarInput{Addr: addr}, "zadej heslo")
	bad("veřejná adresa", "far/set", node.FarInput{Addr: "8.8.8.8", Password: pass}, "místní síti")
	if len(phone.n.Fars()) != 0 {
		t.Fatal("nepřihlášené zařízení se uložilo")
	}
	if c, o := ask("POST", "far/set", node.FarInput{Addr: "http://" + addr + "/", Password: pass}); c != 200 {
		t.Fatal(c, o)
	}
	bad("podruhé totéž", "far/set", node.FarInput{Addr: addr, Password: pass}, "už tu")
	f := phone.n.Fars()[0]
	if f.Name != "Data" || f.Addr != addr {
		t.Errorf("uloženo %+v", f)
	}
	pre := "far/" + f.ID + "/"
	c, o := ask("GET", pre+"state", nil)
	if c != 200 || o["name"] != "Data" || o["far"] != nil {
		t.Errorf("stav: %d %v %v", c, o["name"], o["far"])
	}
	if _, o := ask("GET", "state", nil); o["name"] != "Telefon" || len(o["far"].([]any)) != 1 {
		t.Error("místní stav", o["name"], o["far"])
	}
	fold := t.TempDir()
	if c, o := ask("POST", pre+"folder/add", map[string]any{"folder": map[string]any{"name": "Fotky", "path": fold}}); c != 200 {
		t.Fatal(c, o)
	}
	if x := srv.n.State().Folders; len(x) != 1 || x[0].Path != fold || len(phone.n.State().Folders) != 0 {
		t.Errorf("složka má být jen na serveru: %+v", x)
	}
	for _, p := range []string{"quit", "access/off", "login", "far/set", "../state", "a/b/c"} {
		if c, _ := ask("POST", pre+p, map[string]any{}); c == 200 {
			t.Error("na dálku prošlo", p)
		}
	}
	if host.quit {
		t.Error("server na dálku skončil")
	}
	// Z jiného zařízení se uložená hesla použít nesmí.
	q, _ := http.NewRequest("GET", "http://x/api/"+pre+"state", nil)
	w := &rec{h: http.Header{}}
	phone.serve(w, q, true)
	if w.code != 400 {
		t.Error("zvenčí prošlo ovládání dalšího zařízení", w.code)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "nastaveni.json"))
	if !strings.Contains(string(raw), addr) || strings.Contains(string(raw), pass) {
		t.Error("nastavení: chybí adresa, nebo je heslo čitelné")
	}
	// Odhlášení všech zařízení: přihlásí se samo znovu.
	if err := srv.acc.logout(); err != nil {
		t.Fatal(err)
	}
	if c, o := ask("GET", pre+"state", nil); c != 200 {
		t.Error("po odhlášení", c, o)
	}
	// Jiné heslo: řekne to a dál ho nezkouší, jinak by druhá strana zařízení zablokovala.
	if err := srv.acc.set("jiné dlouhé heslo", false); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		bad("změněné heslo", pre+"state", nil, "")
		ask("GET", pre+"state", nil)
	}
	srv.acc.mu.Lock()
	for ip, x := range srv.acc.fails {
		if x.n > 2 {
			t.Errorf("%s: %d pokusů o heslo", ip, x.n)
		}
	}
	srv.acc.mu.Unlock()
	if phone.n.Fars()[0].Err == "" {
		t.Error("ve stavu chybí, že heslo neplatí")
	}
	if c, o := ask("POST", "far/set", node.FarInput{ID: f.ID, Name: "Server", Addr: addr, Password: "jiné dlouhé heslo"}); c != 200 {
		t.Fatal(c, o)
	}
	if c, _ := ask("GET", pre+"state", nil); c != 200 || phone.n.Fars()[0].Name != "Server" || phone.n.Fars()[0].Err != "" {
		t.Error("po opravě hesla", c, phone.n.Fars())
	}
	// Heslo změněné odsud se tu hned uloží, příliš krátké nic nezmění.
	bad("krátké heslo", pre+"access", map[string]any{"password": "krátké"}, "aspoň")
	if c, o := ask("POST", pre+"access", map[string]any{"password": "třetí dlouhé heslo"}); c != 200 {
		t.Fatal("změna hesla na dálku", c, o)
	}
	if c, o := ask("GET", pre+"state", nil); c != 200 || phone.n.Fars()[0].Name != "Server" || phone.n.Fars()[0].Err != "" {
		t.Error("po změně hesla na dálku", c, o, phone.n.Fars())
	}
	srv.acc.logout() // a uložené je opravdu to nové
	if c, o := ask("GET", pre+"state", nil); c != 200 {
		t.Error("přihlášení novým heslem", c, o)
	}
	if c, _ := ask("POST", "far/remove", node.FarInput{ID: f.ID}); c != 200 || len(phone.n.Fars()) != 0 {
		t.Error("odebrání", c)
	}
	srv.acc.close()
	bad("neodpovídá", "far/set", node.FarInput{Addr: addr, Password: pass}, "neodpovídá")
}

type rec struct {
	h    http.Header
	code int
}

func (r *rec) Header() http.Header         { return r.h }
func (r *rec) Write(b []byte) (int, error) { return len(b), nil }
func (r *rec) WriteHeader(c int)           { r.code = c }

// Vypnutá automatická instalace nesmí nic spustit a smyčka musí skončit s rozhraním.
func TestSelfLoop(t *testing.T) {
	old := selfEvery
	selfEvery = 5 * time.Millisecond
	defer func() { selfEvery = old }()
	s, _ := farNode(t, "A")
	s.Host = &farHost{}
	end := make(chan struct{})
	x := &Server{n: s.n, Host: s.Host, done: make(chan struct{})}
	go func() { x.selfLoop(); close(end) }()
	time.Sleep(30 * time.Millisecond)
	close(x.done)
	select {
	case <-end:
	case <-time.After(5 * time.Second):
		t.Fatal("smyčka neskončila")
	}
	if !s.n.Self() {
		t.Error("výchozí má být zapnuto")
	}
	if s.n.SetSelf(false); s.n.Self() {
		t.Error("vypnutí se neuložilo")
	}
}

// Prohlížeč přihlášený do správy serveru pošle fotku kódu z tabletu, server ho přečte a sám se s tabletem spáruje.
func TestPhotoPair(t *testing.T) {
	tablet, _ := farNode(t, "Tablet")
	srv, _ := farNode(t, "Data")
	post := func(s *Server, path string, body []byte) (int, map[string]any) {
		t.Helper()
		q, _ := http.NewRequest("POST", "http://"+s.host+"/api/"+path, bytes.NewReader(body))
		q.Header.Set("X-Token", s.token)
		a, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Body.Close()
		var out map[string]any
		json.NewDecoder(a.Body).Decode(&out)
		return a.StatusCode, out
	}
	_, c := post(tablet, "code", nil)
	png, err := base64.StdEncoding.DecodeString(c["qr"].(string))
	if err != nil {
		t.Fatal(err)
	}
	code, o := post(srv, "qr", png)
	if code != 200 || o["text"] != c["text"] {
		t.Fatalf("čtení fotky: %d %v", code, o["error"])
	}
	if len(srv.n.State().Peers) != 0 {
		t.Error("samotné přečtení fotky nesmí párovat")
	}
	if code, o := post(srv, "qr", []byte("nic")); code == 200 || o["error"] == "" {
		t.Error("vadná fotka prošla")
	}
}
