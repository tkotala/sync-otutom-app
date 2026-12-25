package remote

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	ftpserver "github.com/fclairamb/ftpserverlib"
	"github.com/pkg/sftp"
	"github.com/spf13/afero"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/webdav"
)

func plain(ctx context.Context, a string) (net.Conn, error) {
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", a)
}

func listen(t *testing.T) net.Listener {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// ---- zkušební servery nad skutečným adresářem ----

func sftpServer(t *testing.T, dir string) Config {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewSignerFromKey(key)
	conf := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if c.User() == "já" && string(p) == "tajné heslo" {
			return nil, nil
		}
		return nil, errors.New("ne")
	}}
	conf.AddHostKey(k)
	l := listen(t)
	go func() {
		for {
			raw, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(raw, conf)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					c, reqs, _ := ch.Accept()
					go func() {
						for r := range reqs {
							r.Reply(r.Type == "subsystem", nil)
						}
					}()
					s, _ := sftp.NewServer(c)
					go s.Serve()
				}
			}()
		}
	}()
	return Config{Type: "sftp", Addr: l.Addr().String(), Path: dir}
}

func davServer(t *testing.T, dir string) Config {
	h := &webdav.Handler{Prefix: "/dav složka", FileSystem: webdav.Dir(dir), LockSystem: webdav.NewMemLS()}
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "já" || p != "tajné heslo" {
			http.Error(w, "ne", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return Config{Type: "webdav", Addr: s.URL, Path: "/dav složka"}
}

type ftpDriver struct {
	l    net.Listener
	dir  string
	cert *tls.Config
	old  bool // jen LIST, bez MLSD a nastavení času
}

func (d *ftpDriver) GetSettings() (*ftpserver.Settings, error) {
	s := &ftpserver.Settings{Listener: d.l, DisableMLSD: d.old, DisableMLST: d.old, DisableMFMT: d.old}
	if d.cert != nil {
		s.TLSRequired = ftpserver.MandatoryEncryption // odmítne i nešifrovaná data
	}
	return s, nil
}
func (d *ftpDriver) ClientConnected(ftpserver.ClientContext) (string, error) { return "zkouška", nil }
func (d *ftpDriver) ClientDisconnected(ftpserver.ClientContext)              {}
func (d *ftpDriver) AuthUser(_ ftpserver.ClientContext, u, p string) (ftpserver.ClientDriver, error) {
	if u != "já" || p != "tajné heslo" {
		return nil, errors.New("ne")
	}
	return afero.NewBasePathFs(afero.NewOsFs(), d.dir), nil
}
func (d *ftpDriver) GetTLSConfig() (*tls.Config, error) { return d.cert, nil }

func ftpServer(t *testing.T, d *ftpDriver) Config {
	d.l = listen(t)
	s := ftpserver.NewFtpServer(d)
	if err := s.Listen(); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(func() { s.Stop() })
	return Config{Type: "ftp", Addr: d.l.Addr().String(), Path: "/"}
}

func cert(t *testing.T) *tls.Config {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	x := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, x, x, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: k}}}
}

func servers(t *testing.T, dir string) map[string]Config {
	tlsFTP := ftpServer(t, &ftpDriver{dir: dir, cert: cert(t)})
	tlsFTP.Type = "ftps"
	out := map[string]Config{
		"sftp": sftpServer(t, dir), "webdav": davServer(t, dir), "ftps": tlsFTP,
		"ftp": ftpServer(t, &ftpDriver{dir: dir}), "ftp starý": ftpServer(t, &ftpDriver{dir: dir, old: true}),
	}
	if py := os.Getenv("SMB_PYTHON"); py != "" { // Python s knihovnou impacket
		l := listen(t)
		addr := l.Addr().String()
		l.Close()
		_, port, _ := net.SplitHostPort(addr)
		c := exec.Command(py, "../../testy/smb.py", port, dir)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
		for range 100 {
			if x, err := net.Dial("tcp", addr); err == nil {
				x.Close()
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		out["smb"] = Config{Type: "smb", Addr: addr, Path: "data"}
	}
	return out
}

// login projde přihlášení tak jako uživatel: špatné heslo, potvrzení klíče, správné heslo, podvržený klíč.
func login(t *testing.T, c Config) (FS, Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c.User, c.Pass = "já", "tajné heslo"
	f, err := Open(ctx, c, plain)
	var un *UnknownServer
	if c.Type != "ftp" && c.Type != "smb" {
		if !errors.As(err, &un) || un.Changed || un.Pin == "" {
			t.Fatalf("neznámý klíč prošel: %v", err)
		}
		c.Pin = un.Pin
		bad := c
		bad.Pin = "SHA256:jiný"
		if _, err := Open(ctx, bad, plain); !errors.As(err, &un) || !un.Changed {
			t.Fatalf("změněný klíč prošel: %v", err)
		}
		f, err = Open(ctx, c, plain)
	}
	if err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.Pass = "špatné"
	if _, err := Open(ctx, bad, plain); !errors.Is(err, ErrLogin) || strings.Contains(err.Error(), "špatné") {
		t.Fatalf("špatné heslo: %v", err)
	}
	return f, c
}

func TestServery(t *testing.T) {
	top := t.TempDir()
	for name, c := range servers(t, top) {
		t.Run(name, func(t *testing.T) {
			f, c := login(t, c)
			defer f.Close()
			ctx := context.Background()
			ok := func(what string, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			old, err := f.List(ctx, "")
			ok("prázdný kořen", err)
			for _, i := range old {
				ok("úklid", os.RemoveAll(filepath.Join(top, i.Name)))
			}
			if _, err := f.List(ctx, "není"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("výpis neexistující složky: %v", err)
			}
			if _, err := f.Stat(ctx, "není"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("neexistující soubor: %v", err)
			}
			dir := ".skrytá/Příliš žluťoučký + 100% #1 & spol"
			ok("složky", MkdirAll(ctx, f, dir))
			ok("složky podruhé", MkdirAll(ctx, f, dir))
			mod := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
			big := make([]byte, 3<<20+17)
			rand.Read(big)
			files := map[string][]byte{"velký.bin": big, "prázdný": {}, ".skrytý": []byte("s"), "-a": []byte("pomlčka"), "a b+c%20?.txt": []byte("znaky")}
			if name == "smb" || runtime.GOOS == "windows" { // Windows otazník v názvu neumí
				delete(files, "a b+c%20?.txt")
			}
			for n, b := range files {
				ok("nahrání "+n, f.Put(ctx, dir+"/"+n, bytes.NewReader(b), int64(len(b)), mod))
				got, err := os.ReadFile(filepath.Join(top, dir, n))
				if err != nil || !bytes.Equal(got, b) {
					t.Fatalf("%s na serveru nesouhlasí: %v", n, err)
				}
			}
			list, err := f.List(ctx, dir)
			ok("výpis", err)
			var names []string
			for _, i := range list {
				names = append(names, i.Name)
				if i.Dir || i.Size != int64(len(files[i.Name])) {
					t.Fatalf("výpis: %+v", i)
				}
				if (name == "sftp" || name == "ftp" || name == "ftps") && !i.Mod.Equal(mod) {
					t.Fatalf("čas %v", i.Mod)
				}
			}
			if len(names) != len(files) {
				t.Fatalf("výpis má %q", names)
			}
			for n, b := range files {
				r, err := f.Open(ctx, dir+"/"+n)
				ok("otevření "+n, err)
				got, err := io.ReadAll(r)
				ok("čtení "+n, errors.Join(err, r.Close()))
				if !bytes.Equal(got, b) {
					t.Fatalf("%s: stažený obsah nesouhlasí", n)
				}
			}
			if err := f.Put(ctx, dir+"/krátký", bytes.NewReader([]byte("abc")), 10, mod); err == nil {
				t.Fatal("neúplné nahrání prošlo")
			}
			os.Remove(filepath.Join(top, dir, "krátký"))
			ok("nahrazení", f.Put(ctx, dir+"/-a", strings.NewReader("nové"), int64(len("nové")), mod))
			if err := f.Rename(ctx, dir+"/-a", dir+"/.skrytý"); err == nil {
				t.Fatal("přejmenování přepsalo jiný soubor")
			}
			ok("přejmenování", f.Rename(ctx, dir+"/-a", ".skrytá/jinam #2.txt"))
			if b, _ := os.ReadFile(filepath.Join(top, ".skrytá", "jinam #2.txt")); string(b) != "nové" {
				t.Fatal("přejmenovaný soubor chybí")
			}
			ok("přejmenování složky", f.Rename(ctx, dir, "Složka"))
			if err := f.Remove(ctx, "Složka"); err == nil {
				t.Fatal("smazala se neprázdná složka")
			}
			i, err := f.Stat(ctx, "Složka")
			ok("složka", err)
			if !i.Dir {
				t.Fatal("složka není složka")
			}
			ok("smazání", f.Remove(ctx, "Složka/velký.bin"))
			list, err = f.List(ctx, "Složka")
			ok("výpis po smazání", err)
			if len(list) != len(files)-2 || slices.ContainsFunc(list, func(i Info) bool { return i.Name == "velký.bin" }) {
				t.Fatalf("po smazání %+v", list)
			}
			c.Path = strings.TrimSuffix(c.Path, "/") + "/nový/100% hlouběji"
			ok("založení adresáře", MakeRoot(ctx, c, plain))
			if st, err := os.Stat(filepath.Join(top, "nový", "100% hlouběji")); err != nil || !st.IsDir() {
				t.Fatalf("adresář nevznikl: %v", err)
			}
			g, err := Open(ctx, c, plain)
			ok("nový adresář", err)
			defer g.Close()
			list, err = g.List(ctx, "")
			ok("výpis nového adresáře", err)
			if len(list) != 0 {
				t.Fatalf("nový adresář není prázdný: %+v", list)
			}
		})
	}
}
