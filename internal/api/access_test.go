package api

import (
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkotala/sync-otutom-app/internal/node"
)

func TestAllowed(t *testing.T) {
	for _, c := range []struct {
		ip       string
		off, lan bool
	}{
		{"100.101.102.103", true, true}, {"fd7a:115c:a1e0::5", true, true}, {"127.0.0.1", true, true},
		{"192.168.1.5", false, true}, {"10.1.2.3", false, true}, {"172.20.0.4", false, true}, {"fe80::1", false, true}, {"fd00::1", false, true},
		{"8.8.8.8", false, false}, {"100.63.0.1", false, false}, {"172.32.0.1", false, false}, {"2a00::1", false, false},
	} {
		ip := netip.MustParseAddr(c.ip)
		if allowed(ip, false) != c.off || allowed(ip, true) != c.lan {
			t.Error(c.ip)
		}
	}
}

func TestPassword(t *testing.T) {
	d := t.TempDir()
	n, err := node.Start(node.Options{Dir: d, Name: "A", Received: filepath.Join(d, "in"), Port: -1, Platform: noNet{}, NoMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	s := &Server{n: n, token: "místní", host: "127.0.0.1:1"}
	s.acc = startAccess(s, d, 0)
	defer s.acc.close()
	if s.acc.http != nil {
		t.Fatal("bez hesla se nesmí naslouchat")
	}
	if s.acc.set("krátké", true) == nil || s.acc.set("", true) == nil {
		t.Fatal("krátké nebo žádné heslo prošlo")
	}
	const pass = "správné heslo 1"
	if err := s.acc.set(pass, true); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", s.acc.port)
	ask := func(method, path, in, key, origin string) (int, string, *http.Cookie) {
		q, _ := http.NewRequest(method, base+path, strings.NewReader(in))
		if key != "" {
			q.AddCookie(&http.Cookie{Name: cookie, Value: key})
		}
		if origin != "" {
			q.Header.Set("Origin", origin)
		}
		q.Header.Set("X-Token", s.token) // místní token zvenku neplatí
		a, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Body.Close()
		b, _ := io.ReadAll(a.Body)
		for _, c := range a.Cookies() {
			return a.StatusCode, string(b), c
		}
		return a.StatusCode, string(b), nil
	}
	want := func(what string, got, code int) {
		t.Helper()
		if got != code {
			t.Errorf("%s: %d, má být %d", what, got, code)
		}
	}
	c, _, _ := ask("GET", "/", "", "", "")
	want("stránka", c, 200)
	c, _, _ = ask("GET", "/api/state", "", "", "")
	want("bez hesla", c, 401)
	c, _, _ = ask("GET", "/api/state", "", "x", "")
	want("cizí klíč", c, 401)
	c, _, _ = ask("POST", "/api/login", `{"password":"`+pass+`"}`, "", "http://zly.example")
	want("cizí stránka", c, 403)
	c, _, k := ask("POST", "/api/login", `{"password":"`+pass+`"}`, "", base)
	want("přihlášení", c, 200)
	if k == nil || !k.HttpOnly || k.SameSite != http.SameSiteStrictMode || k.MaxAge < 365*24*3600 {
		t.Fatalf("cookie %+v", k)
	}
	c, b, _ := ask("GET", "/api/state", "", k.Value, "")
	want("po přihlášení", c, 200)
	if !strings.Contains(b, `"remote":true`) {
		t.Error(b)
	}
	for _, p := range []string{"/api/quit", "/api/access/off"} {
		c, _, _ = ask("POST", p, "{}", k.Value, base)
		want(p, c, 400)
	}
	raw, _ := os.ReadFile(filepath.Join(d, "pristup.json"))
	if strings.Contains(string(raw), pass) || strings.Contains(string(raw), k.Value) {
		t.Error("heslo nebo klíč leží na disku čitelně")
	}
	// Po restartu zůstane přihlášený, nové heslo ho odhlásí.
	if x := startAccess(s, d, 0); len(x.conf.Sessions) != 1 {
		t.Error("přihlášení nepřežilo restart")
	} else {
		x.close()
	}
	for i := 0; i < 5; i++ {
		c, b, _ = ask("POST", "/api/login", `{"password":"špatné heslo"}`, "", "")
		want("špatné heslo", c, 400)
	}
	c, b, _ = ask("POST", "/api/login", `{"password":"`+pass+`"}`, "", "")
	if c != 400 || !strings.Contains(b, "moc špatných") {
		t.Error("brzda pokusů nefunguje:", c, b)
	}
	if err := s.acc.set("jiné dlouhé heslo", true); err != nil {
		t.Fatal(err)
	}
	c, _, _ = ask("GET", "/api/state", "", k.Value, "")
	want("po změně hesla", c, 401)
	if err := s.acc.off(); err != nil || s.acc.http != nil {
		t.Error("vypnutí", err)
	}
}
