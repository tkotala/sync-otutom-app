// Package api je místní rozhraní na 127.0.0.1 a stránka aplikace.
package api

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/node"
	"github.com/tkotala/sync-otutom-app/internal/pairing"
	"rsc.io/qr"
)

//go:embed web/index.html
var page []byte

// Host je program kolem jádra na počítači; na Androidu chybí.
type Host interface {
	Autostart() bool
	SetAutostart(on bool) error
	Boot() *bool // běží i bez přihlášení uživatele; nil = tady to nejde
	SetBoot(on bool) error
	Quit()
	Install(path string) error // spustí staženou novou verzi
	SelfUpdate() bool          // umí se vyměnit bez uživatele
}

type state struct {
	node.State
	Autostart *bool            `json:"autostart,omitempty"`
	Boot      *bool            `json:"boot,omitempty"`
	Access    *accessState     `json:"access,omitempty"`
	Self      *bool            `json:"self,omitempty"` // instalovat nové verze sám; chybí = tady to nejde
	Far       *[]node.FarState `json:"far,omitempty"`  // zařízení ovládaná odsud; jen pro toho, kdo sedí u aplikace
}

// Place je úložiště, od kterého jde vybírat složky.
type Place struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type Server struct {
	Host Host
	// Places dodá úložiště telefonu včetně karet; aplikace si je v Androidu sama vypsat nesmí.
	Places func() []Place
	// Restart pustí program znovu; obnova nastavení se provede až při startu.
	Restart func()

	n     *node.Node
	token string
	host  string
	http  *http.Server
	acc   *access // jen na počítači
	done  chan struct{}
}

// Start naslouchá jen na 127.0.0.1; port 0 = libovolný volný.
func Start(n *node.Node, port int, h Host) (*Server, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return start(n, port, hex.EncodeToString(b), h)
}

// Resume začne na stejné adrese jako předchozí běh, takže otevřená stránka pokračuje. Když to nejde, začne na nové.
func Resume(n *node.Node, old string, port int, h Host) (*Server, error) {
	if u, err := url.Parse(old); err == nil && u.Hostname() == "127.0.0.1" {
		p, _ := strconv.Atoi(u.Port())
		if b, err := hex.DecodeString(u.Fragment); err == nil && len(b) == 24 && p > 0 {
			if s, err := start(n, p, u.Fragment, h); err == nil {
				return s, nil
			}
		}
	}
	return Start(n, port, h)
}

func start(n *node.Node, port int, token string, h Host) (*Server, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	s := &Server{Host: h, n: n, token: token, host: ln.Addr().String(), done: make(chan struct{})}
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go s.http.Serve(ln)
	if h != nil {
		s.acc = startAccess(s, n.Dir(), AccessPort)
		if h.SelfUpdate() {
			go s.selfLoop()
		}
	}
	return s, nil
}

// URL obsahuje token za #, takže se neposílá v požadavku ani v Refereru.
func (s *Server) URL() string { return "http://" + s.host + "/#" + s.token }
func (s *Server) Close() {
	close(s.done)
	s.http.Close()
	if s.acc != nil {
		s.acc.close()
	}
}

func headers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; connect-src 'self'; frame-ancestors 'none'")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	headers(w)
	if o := r.Header.Get("Origin"); r.Host != s.host || o != "" && o != "http://"+s.host {
		http.Error(w, "zakázáno", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/" && r.Method == http.MethodGet {
		s.writePage(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Token")), []byte(s.token)) != 1 {
		http.Error(w, "chybí token", http.StatusUnauthorized)
		return
	}
	s.serve(w, r, false)
}

// serve vyřídí ověřený požadavek; remote = přišel z jiného zařízení.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, remote bool) {
	if strings.HasPrefix(r.URL.Path, "/api/far/") {
		if remote { // uložená hesla smí používat jen ten, kdo sedí u aplikace
			reply(w, nil, errors.New("další zařízení jde ovládat jen přímo z aplikace"))
			return
		}
		s.farCall(w, r)
		return
	}
	if remote && (strings.HasPrefix(r.URL.Path, "/api/backup/") || strings.HasPrefix(r.URL.Path, "/api/restore")) { // klíč zařízení a heslo by šly sítí
		reply(w, nil, errors.New("zálohovat a obnovit nastavení jde jen přímo v aplikaci na tomhle zařízení"))
		return
	}
	out, err := s.call(r)
	if st, ok := out.(state); ok {
		if s.acc != nil {
			st.Access = s.acc.state(remote)
		}
		if !remote {
			f := s.n.Fars()
			st.Far = &f
		}
		out = st
	}
	reply(w, out, err)
}

func reply(w http.ResponseWriter, out any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		out = map[string]string{"error": err.Error()}
	} else if out == nil {
		out = struct{}{}
	}
	json.NewEncoder(w).Encode(out)
}

type body struct {
	Peer      identity.ID       `json:"peer"`
	Code      string            `json:"code"`
	Addr      string            `json:"addr"`
	QR        string            `json:"qr"`
	Port      int               `json:"port"`
	Preferred bool              `json:"preferred"`
	Path      string            `json:"path"`
	MB        int               `json:"mb"`
	Switches  *netpath.Switches `json:"switches"`
	Name      string            `json:"name"`
	Received  string            `json:"received"`
	Log       *node.LogConfig   `json:"log"`
	ID        string            `json:"id"`
	Folder    *folder.Config    `json:"folder"`
	Force     bool              `json:"force"`
	Remove    bool              `json:"remove"`
	Limits    *node.Limits      `json:"limits"`
	Server    *node.ServerInput `json:"server"`
	Act       string            `json:"act"`
	Pin       string            `json:"pin"`
	On        bool              `json:"on"`
	Password  string            `json:"password"`
	LAN       bool              `json:"lan"`
	Keep      int               `json:"keep"`
	Paths     []string          `json:"paths"`
}

func (s *Server) call(r *http.Request) (any, error) {
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/api/state":
			st := state{State: s.n.State()}
			if s.Host != nil {
				on := s.Host.Autostart()
				st.Autostart, st.Boot = &on, s.Host.Boot()
				if s.Host.SelfUpdate() {
					self := s.n.Self()
					st.Self = &self
				}
			}
			return st, nil
		case "/api/diag":
			return s.n.Diag(), nil
		case "/api/langs":
			return s.n.Languages(), nil
		}
		return nil, errors.New("neznámý dotaz")
	}
	if r.Method != http.MethodPost {
		return nil, errors.New("neznámá metoda")
	}
	if r.URL.Path == "/api/upload" {
		return nil, s.upload(r)
	}
	if r.URL.Path == "/api/qr" { // fotka QR kódu; jen přečíst, páruje až /api/pair
		text, err := pairing.ReadPhoto(r.Body)
		return map[string]string{"text": text}, err
	}
	if r.URL.Path == "/api/restore" || r.URL.Path == "/api/restore/read" {
		return s.restore(r)
	}
	var b body
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&b); err != nil && err != io.EOF {
		return nil, errors.New("vadný požadavek")
	}
	switch r.URL.Path {
	case "/api/switches":
		if b.Switches == nil {
			return nil, errors.New("chybí přepínače")
		}
		s.n.SetSwitches(*b.Switches)
		return nil, nil
	case "/api/lang":
		return nil, s.n.SetLang(b.Code)
	case "/api/rescan":
		s.n.NetworkChanged()
		return nil, nil
	case "/api/code":
		code, text, until, err := s.n.ShowCode()
		if err != nil {
			return nil, err
		}
		c, err := qr.Encode(text, qr.M)
		if err != nil {
			return nil, err
		}
		c.Scale = 6
		return map[string]any{"code": code, "until": until, "qr": c.PNG(), "text": text}, nil
	case "/api/code/hide":
		s.n.HideCode()
		return nil, nil
	case "/api/pair":
		switch {
		case b.QR != "":
			return nil, s.n.PairQR(b.QR)
		case b.Peer != "":
			return nil, s.n.PairNearby(b.Peer, b.Code)
		default:
			return nil, s.n.PairAddr(b.Addr, b.Code)
		}
	case "/api/forget":
		s.n.Forget(b.Peer)
		return nil, nil
	case "/api/addr":
		return nil, s.n.AddAddr(b.Peer, b.Addr, b.Preferred)
	case "/api/addr/remove":
		s.n.RemoveAddr(b.Peer, b.Addr, b.Port)
		return nil, nil
	case "/api/send":
		return nil, s.n.SendFile(b.Peer, b.Path, "")
	case "/api/test":
		return nil, s.testFile(b.Peer, b.MB)
	case "/api/log":
		return nil, s.n.SendLog(b.Peer)
	case "/api/dirs":
		return s.listDirs(b.Path), nil
	case "/api/mkdir":
		return s.makeDir(b.Path, b.Name)
	case "/api/folder/add":
		if b.Folder == nil {
			return nil, errors.New("chybí složka")
		}
		err := s.n.AddFolder(*b.Folder, b.Force)
		if errors.Is(err, node.ErrOther) { // rozhraní se zeptá a pošle to znovu s force
			return map[string]string{"confirm": err.Error()}, nil
		}
		return nil, err
	case "/api/folder/set":
		if b.Folder == nil {
			return nil, errors.New("chybí složka")
		}
		return nil, s.n.SetFolder(*b.Folder)
	case "/api/folder/remove":
		return nil, s.n.RemoveFolder(b.ID)
	case "/api/folder/decide":
		return nil, s.n.DecideFolder(b.ID, b.Remove)
	case "/api/folder/stuck":
		return nil, s.n.SettleFolder(b.ID, b.Act, b.Paths)
	case "/api/folder/gone", "/api/server/gone":
		return s.n.GoneFiles(b.ID, r.URL.Path == "/api/server/gone")
	case "/api/folder/place":
		err := s.n.PlaceFolder(b.ID, b.Path, b.Force)
		if errors.Is(err, node.ErrOther) {
			return map[string]string{"confirm": err.Error()}, nil
		}
		return nil, err
	case "/api/backup/list":
		return map[string]any{"files": s.n.Backups()}, nil
	case "/api/backup/save":
		path, lost, err := s.n.SaveBackup(b.Password)
		return map[string]any{"path": path, "lost": lost}, err
	case "/api/backup/send":
		return nil, s.n.SendBackup(b.Peer, b.Path)
	case "/api/folder/rescan":
		s.n.RescanFolder(b.ID)
		return nil, nil
	case "/api/server/set":
		if b.Server == nil {
			return nil, errors.New("chybí server")
		}
		q, err := s.n.SetServer(*b.Server)
		if q != nil {
			return q, nil
		}
		return nil, err
	case "/api/server/remove":
		return nil, s.n.RemoveServer(b.ID)
	case "/api/server/act":
		return nil, s.n.ServerAct(b.ID, b.Act, b.Pin)
	case "/api/limits":
		if b.Limits == nil {
			return nil, errors.New("chybí omezení")
		}
		return nil, s.n.SetLimits(*b.Limits)
	case "/api/keep":
		return nil, s.n.SetKeep(b.Keep)
	case "/api/btmax":
		return nil, s.n.SetBTMax(b.Keep)
	case "/api/news": // POST: otevřením se seznam označí za přečtený
		return s.n.News(), nil
	case "/api/update/check":
		return nil, s.n.CheckUpdate()
	case "/api/update/auto":
		s.n.SetCheckWeb(b.On)
		return nil, nil
	case "/api/update/self":
		s.n.SetSelf(b.On)
		return nil, nil
	case "/api/update/install":
		if s.Host == nil {
			return nil, errors.New("tady to nejde")
		}
		path, err := s.n.Installer()
		if err != nil {
			return nil, err
		}
		return nil, s.Host.Install(path)
	case "/api/update/skip":
		return nil, s.n.SkipUpdate(b.ID)
	case "/api/access", "/api/access/off", "/api/access/logout":
		if s.acc == nil {
			return nil, errors.New("tady to nastavit nejde")
		}
		switch r.URL.Path {
		case "/api/access/off":
			return nil, s.acc.off()
		case "/api/access/logout":
			return nil, s.acc.logout()
		}
		return nil, s.acc.set(b.Password, b.LAN)
	case "/api/autostart":
		if s.Host == nil {
			return nil, errors.New("tady to nastavit nejde")
		}
		return nil, s.Host.SetAutostart(b.On)
	case "/api/boot":
		if s.Host == nil {
			return nil, errors.New("tady to nastavit nejde")
		}
		return nil, s.Host.SetBoot(b.On)
	case "/api/quit":
		if s.Host == nil {
			return nil, errors.New("tady to nejde")
		}
		s.Host.Quit()
		return nil, nil
	case "/api/prefs":
		return nil, s.n.SetPrefs(b.Name, b.Received)
	case "/api/log/set":
		if b.Log == nil {
			return nil, errors.New("chybí nastavení")
		}
		return nil, s.n.SetLog(*b.Log)
	case "/api/log/save":
		return nil, s.n.SaveLog()
	case "/api/log/clean":
		n, err := s.n.CleanLogs()
		return map[string]int{"count": n}, err
	}
	return nil, errors.New("neznámý příkaz")
}

// restore ukáže obsah zálohy (/read), nebo ji připraví a spustí program znovu.
func (s *Server) restore(r *http.Request) (any, error) {
	var b struct {
		Path     string `json:"path"` // uložená záloha, jinak soubor v data
		Data     []byte `json:"data"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&b); err != nil {
		return nil, errors.New("tohle není záloha nastavení")
	}
	if b.Path != "" {
		var err error
		if b.Data, err = s.n.LoadBackup(b.Path); err != nil {
			return nil, err
		}
	}
	if r.URL.Path == "/api/restore/read" {
		return s.n.ReadBackup(b.Data, b.Password)
	}
	if s.Restart == nil {
		return nil, errors.New("tady to nejde")
	}
	if err := s.n.StageRestore(b.Data, b.Password); err != nil {
		return nil, err
	}
	s.Restart()
	return nil, nil
}

func (s *Server) spool(to identity.ID, name string, src io.Reader) error {
	f, err := s.n.OutboxFile()
	if err != nil {
		return err
	}
	_, err = io.Copy(f, src)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	return s.n.SendTemp(to, f.Name(), name)
}

func (s *Server) upload(r *http.Request) error {
	q := r.URL.Query()
	if q.Get("name") == "" {
		return errors.New("chybí název")
	}
	return s.spool(identity.ID(q.Get("peer")), q.Get("name"), r.Body)
}

func (s *Server) testFile(to identity.ID, mb int) error {
	if mb < 1 || mb > 2000 {
		return errors.New("velikost 1 až 2000 MB")
	}
	name := "zkouška " + strconv.Itoa(mb) + " MB " + time.Now().Format("15.04.05") + ".bin"
	return s.spool(to, name, io.LimitReader(rand.Reader, int64(mb)<<20))
}
