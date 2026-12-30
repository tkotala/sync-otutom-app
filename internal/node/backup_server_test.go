package node

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"golang.org/x/net/webdav"
)

// TestObnovaServer: složka se síťovým diskem se po obnově srovná bez nového zadání hesla. Dokud nemá místo, na disk se nesáhne,
// a prázdné nové místo na něm nic nesmaže.
func TestObnovaServer(t *testing.T) {
	t.Parallel()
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
	here, there := filepath.Join(t.TempDir(), "S"), filepath.Join(disk, "zaloha")
	put := func(dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(here, 0o755)
	put(here, "a.txt", "a")
	put(here, "b.txt", "b")
	n := start(t, t.TempDir(), "A")
	if err := n.AddFolder(folder.Config{Path: here, Name: "S"}, false); err != nil {
		t.Fatal(err)
	}
	in := ServerInput{ServerConfig: ServerConfig{Folder: n.State().Folders[0].ID, Type: "webdav", Addr: srv.URL, Path: "zaloha", User: "tom"}, Pass: pass}
	q, err := n.SetServer(in)
	if err != nil || q == nil {
		t.Fatal(q, err)
	}
	in.Pin = q.Pin
	if q, err = n.SetServer(in); err != nil || q != nil {
		t.Fatal(q, err)
	}
	waitFile(t, n, filepath.Join(there, "a.txt"), "a")
	waitFile(t, n, filepath.Join(there, "b.txt"), "b")
	data := backupOf(t, n)
	n.Close()

	// Stejné místo: změny z obou stran se sejdou, nic nezmizí.
	put(here, "tady.txt", "t")
	put(there, "disk.txt", "d")
	n = restore(t, t.TempDir(), data)
	waitFile(t, n, filepath.Join(here, "disk.txt"), "d")
	waitFile(t, n, filepath.Join(there, "tady.txt"), "t")
	all := map[string]string{"a.txt": "a", "b.txt": "b", "tady.txt": "t", "disk.txt": "d"}
	for name, want := range all {
		waitFile(t, n, filepath.Join(here, name), want)
		waitFile(t, n, filepath.Join(there, name), want)
	}
	n.Close()

	// Složka tu není: čeká na místo, disk zůstane celý.
	if err := os.Rename(here, here+"-jinde"); err != nil {
		t.Fatal(err)
	}
	n = restore(t, t.TempDir(), data)
	time.Sleep(4 * time.Second)
	s := n.State()
	if len(s.Unplaced) != 1 || len(s.Servers) != 1 || exists(here) {
		t.Fatalf("složka nečeká na místo: %v, serverů %d", s.Unplaced, len(s.Servers))
	}
	for name, want := range all {
		if !has(filepath.Join(there, name), want)() {
			t.Fatal("bez místa zmizelo z disku: " + name)
		}
	}
	nova := filepath.Join(t.TempDir(), "Nové místo")
	if err := n.PlaceFolder(s.Unplaced[0], nova, false); err != nil {
		t.Fatal(err)
	}
	for name, want := range all {
		waitFile(t, n, filepath.Join(nova, name), want)
		waitFile(t, n, filepath.Join(there, name), want)
	}
	put(nova, "nový.txt", "n")
	waitFile(t, n, filepath.Join(there, "nový.txt"), "n")
	n.Close()
}
