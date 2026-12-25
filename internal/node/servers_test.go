package node

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"golang.org/x/net/webdav"
	"net/http"
)

// TestServerCelek: složka v uzlu se srovná se serverem WebDAV, heslo neprosákne a přežije restart.
func TestServerCelek(t *testing.T) {
	const pass = "tajne-Heslo-123"
	disk := t.TempDir()
	h := &webdav.Handler{FileSystem: webdav.Dir(disk), LockSystem: webdav.NewMemLS()}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "tom" || p != pass {
			w.WriteHeader(401)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	here := filepath.Join(dir, "Složka")
	os.MkdirAll(filepath.Join(here, "pod", ".skrytá"), 0o755)
	os.WriteFile(filepath.Join(here, "pod", ".skrytá", "a.txt"), []byte("ahoj"), 0o644)
	n := start(t, dir, "A")
	if err := n.AddFolder(folder.Config{Path: here, Name: "S"}, false); err != nil {
		t.Fatal(err)
	}
	id := n.State().Folders[0].ID
	in := ServerInput{ServerConfig: ServerConfig{Folder: id, Type: "webdav", Addr: srv.URL, Path: "zaloha", User: "tom"}, Pass: "spatne"}
	q, err := n.SetServer(in)
	if err != nil || q == nil || q.Ask != "klic" || q.Pin == "" {
		t.Fatalf("neznámý certifikát: %v %v", q, err)
	}
	in.Pin = q.Pin
	if _, err = n.SetServer(in); err == nil {
		t.Fatal("špatné heslo prošlo")
	}
	in.Pass = pass
	if q, err = n.SetServer(in); err != nil || q != nil {
		t.Fatal(q, err)
	}
	there := filepath.Join(disk, "zaloha")
	waitFile(t, n, filepath.Join(there, "pod", ".skrytá", "a.txt"), "ahoj")
	os.WriteFile(filepath.Join(here, "b.txt"), []byte("nový"), 0o644) // sama od sebe, bez tlačítka
	waitFile(t, n, filepath.Join(there, "b.txt"), "nový")
	os.WriteFile(filepath.Join(there, "c.txt"), []byte("ze serveru"), 0o644)
	sid := n.State().Servers[0].ID
	if err := n.ServerAct(sid, "now", ""); err != nil {
		t.Fatal(err)
	}
	waitFile(t, n, filepath.Join(here, "c.txt"), "ze serveru")

	st, _ := json.Marshal(n.State())
	dg, _ := json.Marshal(n.Diag())
	cfg, _ := os.ReadFile(filepath.Join(n.dir, "nastaveni.json"))
	for what, b := range map[string][]byte{"stav": st, "diagnostika": dg, "nastavení": cfg} {
		if bytes.Contains(b, []byte(pass)) || bytes.Contains(b, []byte("tajne")) {
			t.Error("heslo je vidět: " + what)
		}
	}
	if strings.Contains(string(st), "secret") {
		t.Error("zašifrované heslo je ve stavu")
	}
	n.Close()

	n = start(t, dir, "A")
	os.WriteFile(filepath.Join(here, "d.txt"), []byte("po restartu"), 0o644)
	waitFile(t, n, filepath.Join(there, "d.txt"), "po restartu")

	// Změna adresy bez hesla: staré heslo se na nový server nesmí poslat.
	mv := ServerInput{ServerConfig: ServerConfig{ID: sid, Type: "webdav", Addr: strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), Path: "zaloha", User: "tom", Pin: in.Pin}}
	if _, err := n.SetServer(mv); err == nil {
		t.Error("heslo šlo na jinou adresu")
	}
	if err := n.RemoveServer(sid); err != nil || len(n.State().Servers) != 0 {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(there, "d.txt")); err != nil {
		t.Error("odpojení smazalo soubory na serveru")
	}
	n.Close()
}

// TestServerNesifrovane: přes internet jen s výslovným souhlasem.
func TestServerNesifrovane(t *testing.T) {
	dir := t.TempDir()
	here := filepath.Join(dir, "S")
	n := start(t, dir, "A")
	defer n.Close()
	if err := n.AddFolder(folder.Config{Path: here, Name: "S"}, false); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ typ, addr string }{{"ftp", "203.0.113.7"}, {"webdav", "http://203.0.113.7/dav"}} {
		q, err := n.SetServer(ServerInput{ServerConfig: ServerConfig{Folder: n.State().Folders[0].ID, Type: x.typ, Addr: x.addr, User: "a"}, Pass: "b"})
		if err != nil || q == nil || q.Ask != "nesifrovane" {
			t.Errorf("%s: %v %v", x.typ, q, err)
		}
	}
	for _, x := range []ServerConfig{{Type: "sftp"}, {Type: "smb", Addr: "nas"}, {Type: "sftp", Addr: "a", Path: "x/../y"}, {Type: "x", Addr: "a"}, {Type: "webdav", Addr: "https://u:p@a/"}} {
		x.Folder = n.State().Folders[0].ID
		if _, err := n.SetServer(ServerInput{ServerConfig: x}); err == nil {
			t.Errorf("prošlo %+v", x)
		}
	}
}

func waitFile(t *testing.T, n *Node, p, want string) {
	t.Helper()
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if b, err := os.ReadFile(p); err == nil && string(b) == want {
			return
		}
	}
	st, _ := json.MarshalIndent(n.State().Servers, "", " ")
	t.Fatalf("%s nedorazil\n%s\n%s", filepath.Base(p), st, strings.Join(n.log.lines(), "\n"))
}
