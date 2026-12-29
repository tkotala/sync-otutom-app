package api

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// Překládá se podle celých vět: texty musí být doslova v kódu, bez krajních mezer a se stejnými zástupnými místy.
func TestTextyStranky(t *testing.T) {
	call := regexp.MustCompile(`(^|[^\w$.])(?:T\(|N\([^,']+, )`)
	pair := regexp.MustCompile(`^'((?:[^'\\]|\\.)*)', '((?:[^'\\]|\\.)*)'[,)]`)
	hole := regexp.MustCompile(`\{\d\}`)
	s := string(page)
	_, body, _ := strings.Cut(s, "const seenH")
	n := 0
	for _, m := range call.FindAllStringIndex(body, -1) {
		x := pair.FindStringSubmatch(body[m[1]:])
		if x == nil {
			t.Errorf("text není doslova v kódu: %.90s", body[m[0]:])
			continue
		}
		n++
		holes := func(s string) map[string]bool {
			o := map[string]bool{}
			for _, h := range hole.FindAllString(s, -1) {
				o[h] = true
			}
			return o
		}
		a, b := holes(x[1]), holes(x[2])
		for h := range b {
			if !a[h] {
				t.Errorf("zástupná místa nesedí: %q %q", x[1], x[2])
			}
		}
		if len(a) != len(b) || x[1] == "" || x[2] == "" || strings.TrimSpace(x[1]) != x[1] || strings.TrimSpace(x[2]) != x[2] {
			t.Errorf("vadná dvojice: %q %q", x[1], x[2])
		}
	}
	if n < 400 {
		t.Fatalf("našlo se jen %d textů", n)
	}
	srv, _ := farNode(t, "A")
	for lang, want := range map[string]string{"en-US,en;q=0.9": `"en"`, "cs-CZ": `"cs"`, "": `"cs"`, "de": `"en"`, "sk-SK": `"cs"`} {
		r, w := httptest.NewRequest("GET", "/", nil), httptest.NewRecorder()
		r.Header.Set("Accept-Language", lang)
		srv.writePage(w, r)
		if !strings.Contains(w.Body.String(), `const LANG = {"code":`+want) {
			t.Errorf("jazyk %q: chybí %s", lang, want)
		}
	}
}
