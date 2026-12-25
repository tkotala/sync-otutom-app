package api

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/node"
)

type noNet struct{}

func (noNet) Interfaces() ([]netpath.Iface, error) { return nil, nil }
func (noNet) Bind(uintptr, netpath.Iface) error    { return nil }

func TestAccess(t *testing.T) {
	d := t.TempDir()
	n, err := node.Start(node.Options{Dir: d, Name: "A", Received: filepath.Join(d, "in"), Port: -1, Platform: noNet{}, NoMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	s, err := Start(n, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, c := range []struct {
		path, token, host, origin string
		code                      int
	}{
		{"/", "", "", "", 200},
		{"/api/state", "", "", "", 401},
		{"/api/state", "x", "", "", 401},
		{"/api/state", s.token, "", "", 200},
		{"/api/state", s.token, "", "http://" + s.host, 200},
		{"/api/state", s.token, "", "http://zly.example", 403},
		{"/api/state", s.token, "zly.example", "", 403}, // DNS rebinding
		{"/api/nic", s.token, "", "", 400},
	} {
		r, _ := http.NewRequest("GET", "http://"+s.host+c.path, nil)
		r.Host = c.host
		if c.token != "" {
			r.Header.Set("X-Token", c.token)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.code {
			t.Errorf("%+v: %d", c, res.StatusCode)
		}
	}
	r, _ := http.NewRequest("POST", "http://"+s.host+"/api/code", strings.NewReader("{}"))
	r.Header.Set("X-Token", s.token)
	if res, err := http.DefaultClient.Do(r); err != nil || res.StatusCode != 200 {
		t.Error("kód", err, res)
	}
}
