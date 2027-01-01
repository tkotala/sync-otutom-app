package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// Zálohu smí uložit i obnovit jen ten, kdo sedí u aplikace; cesta mimo složku záloh neprojde.
func TestZalohaRozhrani(t *testing.T) {
	s, dir := farNode(t, "A")
	runs := 0
	s.Restart = func() { runs++ }
	ask := func(path string, in any, remote bool) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(in)
		q, _ := http.NewRequest("POST", "http://x/api/"+path, strings.NewReader(string(b)))
		w := httptest.NewRecorder()
		s.serve(w, q, remote)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	const pass = "dlouhé heslo k záloze"
	c, o := ask("backup/save", map[string]any{"password": pass}, false)
	path, _ := o["path"].(string)
	if c == 400 || filepath.Dir(path) != filepath.Join(dir, "Backup") {
		t.Fatal(c, o)
	}
	for _, p := range []string{"backup/save", "backup/list", "backup/send", "restore", "restore/read"} {
		if c, o := ask(p, map[string]any{"password": pass, "path": path}, true); c != 400 || !strings.Contains(o["error"].(string), "jen přímo") {
			t.Errorf("na dálku %s: %d %v", p, c, o)
		}
	}
	for _, p := range []string{filepath.Join(dir, "klic.pem"), filepath.Join(dir, "Backup", "..", "klic.pem"), "/etc/passwd"} {
		if c, _ := ask("restore/read", map[string]any{"password": pass, "path": p}, false); c != 400 {
			t.Error("prošla cesta", p)
		}
	}
	if c, _ := ask("restore", map[string]any{"password": pass + "x", "path": path}, false); c != 400 || runs != 0 {
		t.Error("špatné heslo spustilo obnovu", c, runs)
	}
	if c, o := ask("restore", map[string]any{"password": pass, "path": path}, false); c == 400 || runs != 1 {
		t.Error("obnova", c, o, runs)
	}
}

// Po novém spuštění pokračuje stránka na stejné adrese; vadná nebo obsazená adresa start nezastaví.
func TestResume(t *testing.T) {
	s, _ := farNode(t, "A")
	old := s.URL()
	if b, err := Resume(s.n, old, 0, nil); err != nil || b.URL() == old {
		t.Fatal("obsazený port", err)
	} else {
		b.Close()
	}
	if r, err := http.Get("http://" + s.host); err == nil { // zavřít jde až server, který opravdu běží
		r.Body.Close()
	}
	s.http.Close()
	b, err := Resume(s.n, old, 0, nil)
	if err != nil || b.URL() != old {
		t.Fatal(err)
	}
	b.Close()
	u, _ := url.Parse(old)
	for _, bad := range []string{"", "nesmysl", "http://127.0.0.1:" + u.Port() + "/#kratky", "http://10.0.0.1:" + u.Port() + "/#" + s.token} {
		b, err := Resume(s.n, bad, 0, nil)
		if err != nil || b.token == s.token || b.token == "kratky" {
			t.Error(bad, err)
			continue
		}
		b.Close()
	}
}
