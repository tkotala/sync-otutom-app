package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// AccessPort je port rozhraní pro jiná zařízení; místní rozhraní má vlastní port jen na 127.0.0.1.
const AccessPort = 28482

const (
	cookie      = "sync_otutom"
	cookieDays  = 400 // víc prohlížeče nedovolí; každé použití dobu prodlouží
	minPassword = 10
)

// access pustí do rozhraní jiná zařízení: jen ze soukromých sítí a Tailscale, jen s heslem.
// Prohlížeč po zadání hesla dostane vlastní klíč v cookie, na disku je z hesla i klíčů jen otisk.
type access struct {
	s    *Server
	file string
	port int

	mu    sync.Mutex
	conf  accessConf
	http  *http.Server
	err   string
	fails map[netip.Addr]*fail
	hash  sync.Mutex // otisk hesla bere 32 MB paměti, počítá se jen jeden
}

type accessConf struct {
	Salt     []byte           `json:"salt,omitempty"`
	Hash     []byte           `json:"hash,omitempty"` // prázdné = přístup je vypnutý
	LAN      bool             `json:"lan"`            // i z místní sítě, jinak jen přes Tailscale
	Sessions map[string]int64 `json:"sessions,omitempty"`
}

type fail struct {
	n     int
	until time.Time
}

type accessState struct {
	On       bool     `json:"on"`
	LAN      bool     `json:"lan"`
	URLs     []string `json:"urls,omitempty"`
	Sessions int      `json:"sessions"`
	Remote   bool     `json:"remote"` // tahle stránka je otevřená z jiného zařízení
	Err      string   `json:"err,omitempty"`
}

var (
	tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}
	errLate = errors.New("moc špatných pokusů, zkus to později")
)

func startAccess(s *Server, dir string, port int) *access {
	a := &access{s: s, file: filepath.Join(dir, "pristup.json"), port: port, fails: map[netip.Addr]*fail{}}
	if b, err := os.ReadFile(a.file); err == nil && json.Unmarshal(b, &a.conf) != nil {
		a.conf = accessConf{} // poškozený soubor přístup vypne, nikdy neotevře
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listen()
	return a
}

// listen srovná naslouchání s nastavením; volá se se zámkem.
func (a *access) listen() {
	a.err = ""
	if len(a.conf.Hash) == 0 {
		if a.http != nil {
			go a.http.Close()
			a.http = nil
		}
		return
	}
	if a.http != nil {
		return
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", a.port))
	if err != nil {
		a.err = err.Error()
		return
	}
	a.port = ln.Addr().(*net.TCPAddr).Port
	a.http = &http.Server{Handler: a, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 16 << 10}
	go a.http.Serve(ln)
}

func (a *access) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.http != nil {
		a.http.Close()
	}
}

func (a *access) save() error {
	b, err := json.Marshal(a.conf)
	if err != nil {
		return err
	}
	if err := os.WriteFile(a.file+".novy", b, 0o600); err != nil {
		return err
	}
	return os.Rename(a.file+".novy", a.file)
}

func inTailnet(ip netip.Addr) bool { return tailnet[0].Contains(ip) || tailnet[1].Contains(ip) }

// allowed: z veřejného internetu nikdy, z místní sítě jen se souhlasem.
func allowed(ip netip.Addr, lan bool) bool {
	return inTailnet(ip) || ip.IsLoopback() || lan && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func digest(b []byte) string { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }

func (a *access) derive(pass string, salt []byte) []byte {
	a.hash.Lock()
	defer a.hash.Unlock()
	return argon2.IDKey([]byte(pass), salt, 3, 32<<10, 2, 32)
}

func (a *access) set(pass string, lan bool) error {
	if n := utf8.RuneCountInString(pass); pass != "" && n < minPassword {
		return fmt.Errorf("heslo musí mít aspoň %d znaků", minPassword)
	} else if n > 200 {
		return errors.New("heslo je moc dlouhé")
	}
	var salt, hash []byte
	if pass != "" {
		salt = make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		hash = a.derive(pass, salt)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if hash != nil { // nové heslo odhlásí všechna zařízení
		a.conf.Salt, a.conf.Hash, a.conf.Sessions = salt, hash, nil
	} else if len(a.conf.Hash) == 0 {
		return fmt.Errorf("zadej heslo, aspoň %d znaků", minPassword)
	}
	a.conf.LAN = lan
	if err := a.save(); err != nil {
		return err
	}
	a.listen()
	if a.err != "" {
		return errors.New(a.err)
	}
	return nil
}

func (a *access) off() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.conf = accessConf{}
	err := a.save()
	a.listen()
	return err
}

func (a *access) logout() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.conf.Sessions = nil
	return a.save()
}

func (a *access) state(remote bool) *accessState {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := &accessState{On: len(a.conf.Hash) > 0, LAN: a.conf.LAN, Sessions: len(a.conf.Sessions), Remote: remote, Err: a.err}
	if !st.On {
		return st
	}
	addrs, _ := net.InterfaceAddrs()
	for _, x := range addrs {
		if p, err := netip.ParsePrefix(x.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() && !p.Addr().IsLinkLocalUnicast() && allowed(p.Addr(), st.LAN) {
			st.URLs = append(st.URLs, fmt.Sprintf("http://%s:%d/", p.Addr(), a.port))
		}
	}
	return st
}

// login ověří heslo; po pěti špatných pokusech z jedné adresy přidává čekání od 30 s do hodiny.
func (a *access) login(ip netip.Addr, pass string) (string, error) {
	a.mu.Lock()
	now := time.Now()
	f := a.fails[ip]
	if f == nil {
		if len(a.fails) >= 1000 {
			for k, x := range a.fails {
				if now.After(x.until.Add(time.Hour)) {
					delete(a.fails, k)
				}
			}
			if len(a.fails) >= 1000 {
				a.mu.Unlock()
				return "", errLate
			}
		}
		f = &fail{}
		a.fails[ip] = f
	}
	if now.Before(f.until) {
		a.mu.Unlock()
		return "", errLate
	}
	f.n++ // počítá se předem, ať souběžné pokusy brzdu neobejdou
	if f.n >= 5 {
		f.until = now.Add(time.Duration(math.Min(3600, 30*math.Pow(2, float64(f.n-5)))) * time.Second)
	}
	salt, want := a.conf.Salt, a.conf.Hash
	a.mu.Unlock()
	if len(want) == 0 || len(pass) > 1000 || subtle.ConstantTimeCompare(a.derive(pass, salt), want) != 1 {
		a.s.n.Logf("přístup z %s: špatné heslo", ip)
		return "", errors.New("heslo nesouhlasí")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	key := hex.EncodeToString(b)
	a.mu.Lock()
	defer a.mu.Unlock()
	if subtle.ConstantTimeCompare(a.conf.Hash, want) != 1 {
		return "", errors.New("heslo se mezitím změnilo")
	}
	delete(a.fails, ip)
	if a.conf.Sessions == nil {
		a.conf.Sessions = map[string]int64{}
	}
	a.conf.Sessions[digest([]byte(key))] = now.Unix()
	for len(a.conf.Sessions) > 50 {
		old := ""
		for k, t := range a.conf.Sessions {
			if old == "" || t < a.conf.Sessions[old] {
				old = k
			}
		}
		delete(a.conf.Sessions, old)
	}
	a.s.n.Logf("přístup z %s: přihlášeno", ip)
	return key, a.save()
}

// known řekne, zda je prohlížeč přihlášený, a jednou denně mu dobu prodlouží.
func (a *access) known(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(cookie)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	k, now := digest([]byte(c.Value)), time.Now()
	last, ok := a.conf.Sessions[k]
	if !ok || now.Sub(time.Unix(last, 0)) > cookieDays*24*time.Hour {
		return false
	}
	if now.Sub(time.Unix(last, 0)) > 24*time.Hour {
		a.conf.Sessions[k] = now.Unix()
		a.save()
		setCookie(w, c.Value)
	}
	return true
}

func setCookie(w http.ResponseWriter, v string) {
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: v, Path: "/", MaxAge: cookieDays * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (a *access) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	ip := ap.Addr().Unmap().WithZone("")
	a.mu.Lock()
	lan := a.conf.LAN
	a.mu.Unlock()
	headers(w)
	if o := r.Header.Get("Origin"); err != nil || !allowed(ip, lan) || o != "" && o != "http://"+r.Host {
		http.Error(w, "zakázáno", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	case r.URL.Path == "/api/login" && r.Method == http.MethodPost:
		var b struct {
			Password string `json:"password"`
		}
		var key string
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&b)
		if err == nil {
			key, err = a.login(ip, b.Password)
		}
		if err == nil {
			setCookie(w, key)
		}
		reply(w, nil, err)
	case !a.known(w, r):
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"zadej heslo","login":true}`))
	case r.URL.Path == "/api/quit" || r.URL.Path == "/api/access/off":
		reply(w, nil, errors.New("tohle jde jen přímo na zařízení, kde aplikace běží, odsud by ses už nepřipojil"))
	default:
		a.s.serve(w, r, true)
	}
}
