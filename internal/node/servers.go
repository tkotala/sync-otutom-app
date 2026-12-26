package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/remote"
)

// ServerConfig je propojení složky se serverem, kde Sync OtuTom neběží.
type ServerConfig struct {
	ID     string `json:"id"`
	Folder string `json:"folder"`
	Type   string `json:"type"`
	Addr   string `json:"addr"`
	Path   string `json:"path"`
	User   string `json:"user"`
	Mode   string `json:"mode,omitempty"`
	Pin    string `json:"pin,omitempty"`    // potvrzený otisk klíče nebo certifikátu
	Open   bool   `json:"open,omitempty"`   // uživatel souhlasí s nešifrovaným spojením přes internet
	Paused bool   `json:"paused,omitempty"` // jen tenhle server
	Secret []byte `json:"secret,omitempty"` // zašifrované heslo
}

// ServerInput přichází z rozhraní. Prázdné heslo u změny = nechat dosavadní.
type ServerInput struct {
	ServerConfig
	Pass string `json:"pass"`
	Key  string `json:"key"` // SFTP: soukromý klíč
}

type secret struct {
	Pass string `json:"pass,omitempty"`
	Key  string `json:"key,omitempty"`
}

// ServerState nikdy neobsahuje heslo, ani zašifrované.
type ServerState struct {
	folder.ServerStatus
	ID      string `json:"id"`
	Folder  string `json:"folder"`
	Type    string `json:"type"`
	Addr    string `json:"addr"`
	Path    string `json:"path"`
	User    string `json:"user"`
	Mode    string `json:"mode"`
	Paused  bool   `json:"paused"`
	WithKey bool   `json:"withKey"`
	Err     string `json:"err,omitempty"`
	Ask     string `json:"ask,omitempty"` // znovu = chybí značka, klic = server má jiný klíč
	Pin     string `json:"pin,omitempty"` // nový klíč k potvrzení
}

// ServerQuestion: rozhraní se má zeptat a poslat to znovu s potvrzením.
type ServerQuestion struct {
	Ask string `json:"ask"` // klic, nesifrovane
	Pin string `json:"pin,omitempty"`
}

var errPlain = errors.New("spojení bez šifrování by šlo přes internet a heslo by se dalo odposlechnout")

type server struct {
	n    *Node
	stop context.CancelFunc
	ctx  context.Context
	done chan struct{}
	wake chan struct{}

	mu  sync.Mutex
	cfg ServerConfig
	s   *folder.Server
	of  *folder.Folder
	err string
	ask string
	pin string
	now bool // uživatel chce srovnat hned
}

func (c *ServerConfig) bind() string { return c.ID + "\n" + c.Type + "\n" + c.Addr + "\n" + c.User }

// plain: heslo i soubory jdou sítí čitelně.
func (c *ServerConfig) plain() bool {
	return c.Type == "ftp" || c.Type == "webdav" && strings.HasPrefix(strings.ToLower(c.Addr), "http://")
}

// title je krátký název do logu a konfliktních kopií.
func (c *ServerConfig) title() string {
	a := c.Addr
	if u, err := url.Parse(a); err == nil && u.Hostname() != "" {
		a = u.Hostname()
	} else if h, _, err := net.SplitHostPort(a); err == nil {
		a = h
	}
	return a
}

func (n *Node) serverDB(id string) string { return filepath.Join(n.dir, "servery", id+".db") }

// dialServer naváže TCP stejně jako k zařízením: podle přepínačů sítí a připnuté na správné rozhraní.
func (n *Node) dialServer(plain bool) remote.Dial {
	return func(ctx context.Context, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, errors.New("neplatná adresa serveru")
		}
		num, err := net.DefaultResolver.LookupPort(ctx, "tcp", port)
		if err != nil {
			return nil, errors.New("neplatný port")
		}
		rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		ips, err := net.DefaultResolver.LookupNetIP(rctx, "ip", strings.Trim(host, "[]"))
		cancel()
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("server %s nejde najít", host)
		}
		var last error
		for _, ip := range ips[:min(4, len(ips))] {
			ap := netip.AddrPortFrom(ip.Unmap(), uint16(num))
			if k, _ := n.classify(ap.Addr()); plain && k != netpath.LAN && k != netpath.Tailscale && !ap.Addr().IsLoopback() {
				last = errPlain
				continue
			}
			if why := n.serverForbidden(ap.Addr()); why != "" {
				last = errors.New(why)
				continue
			}
			raw, _, _, err := n.dialTCP(ctx, ap)
			if err != nil {
				last = err
				continue
			}
			return &watchedConn{Conn: raw, n: n, ip: ap.Addr(), at: time.Now()}, nil
		}
		return nil, last
	}
}

// serverForbidden: server smí být i na veřejné adrese, ale jen když je povolený internet.
func (n *Node) serverForbidden(a netip.Addr) string {
	if a.IsLoopback() {
		return ""
	}
	k, _ := n.classify(a)
	if k == netpath.LAN || k == netpath.Tailscale {
		return n.allowed(k, a)
	}
	x := n.net.Load()
	switch {
	case !n.sw.Load().Internet:
		return "server je na internetu a Internet je vypnutý"
	case x.by != "":
		return "internet zakázal hotspot " + x.by
	case x.checking:
		return "zjišťuji, zda hotspot dovoluje internet"
	}
	return ""
}

// watchedConn skončí, jakmile síť pro něj přestane být povolená, třeba po vypnutí Internetu.
type watchedConn struct {
	net.Conn
	n  *Node
	ip netip.Addr
	mu sync.Mutex
	at time.Time
}

func (c *watchedConn) check() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < time.Second {
		return nil
	}
	c.at = time.Now()
	if why := c.n.serverForbidden(c.ip); why != "" {
		c.Conn.Close()
		return errors.New(why)
	}
	return nil
}

func (c *watchedConn) Read(b []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *watchedConn) Write(b []byte) (int, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

func (n *Node) remoteConfig(c ServerConfig) (out remote.Config, dial remote.Dial, err error) {
	var s secret
	if len(c.Secret) > 0 {
		b, err := n.unseal(c.Secret, c.bind())
		if err != nil {
			return out, nil, err
		}
		if json.Unmarshal(b, &s) != nil {
			return out, nil, errSecret
		}
	}
	return remote.Config{Type: c.Type, Addr: c.Addr, Path: c.Path, User: c.User, Pass: s.Pass, Key: s.Key, Pin: c.Pin}, n.dialServer(c.plain() && !c.Open), nil
}

func (n *Node) openRemote(ctx context.Context, c ServerConfig) (remote.FS, error) {
	r, dial, err := n.remoteConfig(c)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	return remote.Open(ctx, r, dial)
}

// tryServer ověří přihlášení a adresář; chybějící založí.
func (n *Node) tryServer(c ServerConfig) error {
	try := func() error {
		f, err := n.openRemote(n.ctx, c)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err = f.List(n.ctx, ""); err != nil {
			err = fmt.Errorf("adresář na serveru nejde otevřít: %w", err)
		}
		return err
	}
	err := try()
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r, dial, err := n.remoteConfig(c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(n.ctx, time.Minute)
	defer cancel()
	if err := remote.MakeRoot(ctx, r, dial); err != nil {
		return fmt.Errorf("adresář na serveru není a nejde založit: %w", err)
	}
	return try()
}

func (n *Node) startServer(c ServerConfig) {
	x := &server{n: n, cfg: c, done: make(chan struct{}), wake: make(chan struct{}, 1), now: true}
	x.ctx, x.stop = context.WithCancel(n.ctx)
	n.mu.Lock()
	n.servers[c.ID] = x
	n.mu.Unlock()
	go x.loop()
}

func (x *server) title() string        { c := x.config(); return c.title() }
func (x *server) config() ServerConfig { x.mu.Lock(); defer x.mu.Unlock(); return x.cfg }

func (x *server) poke(now bool) {
	if now {
		x.mu.Lock()
		x.now = true
		x.mu.Unlock()
	}
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

// loop srovnává po místní změně, jinak každých pět minut; po chybě s delšími přestávkami.
func (x *server) loop() {
	defer close(x.done)
	defer x.closeServer()
	fails := 0
	for {
		x.mu.Lock()
		now := x.now
		x.now = false
		x.mu.Unlock()
		wait := 5 * time.Minute
		if !x.config().Paused {
			start := time.Now()
			more, err := x.round()
			if x.ctx.Err() != nil {
				return
			}
			quiet := max(4*time.Second, 2*time.Since(start))
			switch {
			case errors.Is(err, folder.ErrStopped):
				wait, fails = time.Minute, 0
			case err != nil:
				fails++
				wait = min(5*time.Minute, 15*time.Second<<min(fails, 5))
				quiet = min(wait, 30*time.Second) // místní změny pokusy neuspěchají
			case more:
				wait, fails = quiet, 0
			default:
				fails = 0
			}
			if now {
				fails = 0
			}
			if !x.sleep(quiet, true) {
				return
			}
			if wait -= quiet; wait <= 0 {
				continue
			}
		}
		if !x.sleep(wait, false) {
			return
		}
	}
}

// sleep čeká; firm = vzbudí ho jen uživatel, ne místní změna. Ta ale zůstane zapamatovaná.
func (x *server) sleep(d time.Duration, firm bool) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	again := false
	for {
		select {
		case <-x.ctx.Done():
			return false
		case <-t.C:
			if again {
				x.poke(false)
			}
			return true
		case <-x.wake:
			x.mu.Lock()
			now := x.now
			x.mu.Unlock()
			if now || !firm {
				return true
			}
			again = true
		}
	}
}

func (x *server) closeServer() {
	x.mu.Lock()
	s := x.s
	x.s, x.of = nil, nil
	x.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

func (x *server) round() (more bool, err error) {
	n, c := x.n, x.config()
	defer func() {
		if x.ctx.Err() != nil {
			return
		}
		text, ask, pin := "", "", ""
		var un *remote.UnknownServer
		switch {
		case err == nil || errors.Is(err, folder.ErrStopped) || errors.Is(err, folder.ErrMany):
		case errors.As(err, &un):
			text, ask, pin = un.Error(), "klic", un.Pin
		case errors.Is(err, folder.ErrNoMarker):
			text, ask = err.Error(), "znovu"
		default:
			text = err.Error()
		}
		x.mu.Lock()
		old := x.err
		x.err, x.ask, x.pin = text, ask, pin
		x.mu.Unlock()
		if text != old && text != "" {
			n.log.Fail("server %s: %s", c.title(), text)
		} else if text != old {
			n.log.Log("server %s: zase v pořádku", c.title())
		}
	}()
	f := n.folder(c.Folder)
	if f == nil || !f.Ready() || !f.Compared() { // dokud se neví, co tu leží, nic se nestahuje
		return false, folder.ErrStopped
	}
	x.mu.Lock()
	s, of := x.s, x.of
	x.mu.Unlock()
	if s == nil || of != f {
		x.closeServer()
		workers := 4
		if strings.HasPrefix(c.Type, "ftp") { // jedno řídicí spojení
			workers = 1
		}
		s, err = folder.OpenServer(f, folder.ServerOptions{DB: n.serverDB(c.ID), Name: c.title(), Where: c.Type + "\n" + c.Addr + "\n" + c.Path, Mode: c.Mode, Workers: workers, Log: n.log.Log})
		if err != nil {
			return false, err
		}
		x.mu.Lock()
		x.s, x.of = s, f
		x.mu.Unlock()
	}
	server, err := n.openRemote(x.ctx, c)
	if err != nil {
		return false, err
	}
	defer server.Close()
	return s.Round(x.ctx, server)
}

func (x *server) end() {
	x.stop()
	<-x.done
}

// pokeAll: změnila se síť nebo omezení, zkusit hned.
func (n *Node) pokeAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, x := range n.servers {
		x.poke(true)
	}
}

// pokeServers: ve složce se něco změnilo.
func (n *Node) pokeServers(folderID string) {
	n.mu.Lock()
	var list []*server
	for _, x := range n.servers {
		list = append(list, x)
	}
	n.mu.Unlock()
	for _, x := range list {
		if x.config().Folder == folderID {
			x.poke(false)
		}
	}
}

func (n *Node) server(id string) *server {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.servers[id]
}

// dropServers ukončí servery; id složky, nebo "" = všechny.
func (n *Node) dropServers(folderID string) (ids []string) {
	n.mu.Lock()
	var list []*server
	for id, x := range n.servers {
		if folderID == "" || x.config().Folder == folderID {
			list, ids = append(list, x), append(ids, id)
			delete(n.servers, id)
		}
	}
	n.mu.Unlock()
	for _, x := range list {
		x.end()
	}
	return
}

func (n *Node) checkServer(c *ServerConfig) error {
	c.Addr, c.User = strings.TrimSpace(c.Addr), strings.TrimSpace(c.User)
	c.Path = strings.TrimSpace(strings.ReplaceAll(c.Path, `\`, "/"))
	switch c.Type {
	case "sftp", "ftps", "ftp":
	case "webdav":
		if c.Addr != "" && !strings.Contains(c.Addr, "://") {
			c.Addr = "https://" + c.Addr
		}
	case "smb":
		if a, ok := strings.CutPrefix(strings.ReplaceAll(c.Addr, `\`, "/"), "//"); ok { // \\server\sdílená
			host, rest, _ := strings.Cut(a, "/")
			c.Addr, c.Path = host, strings.Trim(rest+"/"+strings.Trim(c.Path, "/"), "/")
		}
		if strings.Trim(c.Path, "/") == "" {
			return errors.New("doplň název sdílené složky")
		}
	default:
		return errors.New("neznámý druh serveru")
	}
	if c.Addr == "" || strings.ContainsAny(c.Addr+c.User+c.Path, "\r\n\x00") {
		return errors.New("doplň adresu serveru")
	}
	if u, err := url.Parse(c.Addr); err == nil && u.User != nil {
		return errors.New("jméno a heslo nepatří do adresy")
	}
	if slices.Contains(strings.Split(c.Path, "/"), "..") {
		return errors.New("cesta na serveru nesmí obsahovat ..")
	}
	if c.Mode != folder.Both && c.Mode != folder.Send && c.Mode != folder.Recv {
		return errors.New("neznámý režim")
	}
	return nil
}

// SetServer přidá server (prázdné ID), nebo změní dosavadní. Nejdřív se opravdu připojí.
func (n *Node) SetServer(in ServerInput) (*ServerQuestion, error) {
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	c := in.ServerConfig
	c.Secret = nil
	if err := n.checkServer(&c); err != nil {
		return nil, err
	}
	n.mu.Lock()
	var old *ServerConfig
	for i := range n.cfg.Servers {
		if n.cfg.Servers[i].ID == c.ID {
			x := n.cfg.Servers[i]
			old = &x
		}
	}
	if old != nil {
		c.Folder = old.Folder
	}
	known := slices.ContainsFunc(n.cfg.Folders, func(f folder.Config) bool { return f.ID == c.Folder })
	taken := slices.ContainsFunc(n.cfg.Servers, func(s ServerConfig) bool {
		return s.ID != c.ID && s.Type == c.Type && s.Addr == c.Addr && strings.Trim(s.Path, "/") == strings.Trim(c.Path, "/")
	})
	n.mu.Unlock()
	switch {
	case c.ID != "" && old == nil:
		return nil, errors.New("neznámý server")
	case !known:
		return nil, errors.New("neznámá složka")
	case taken:
		return nil, errors.New("tenhle adresář na serveru už je připojený")
	}
	if c.ID == "" {
		var b [8]byte
		rand.Read(b[:])
		c.ID = hex.EncodeToString(b[:])
	}
	same := old != nil && old.bind() == c.bind()
	if same && in.Pass == "" && in.Key == "" {
		c.Secret = old.Secret
	} else if in.Pass != "" || in.Key != "" {
		j, _ := json.Marshal(secret{in.Pass, in.Key})
		var err error
		if c.Secret, err = n.seal(j, c.bind()); err != nil {
			return nil, err
		}
	}
	if same && c.Pin == "" {
		c.Pin = old.Pin
	}
	if same {
		c.Open = c.Open || old.Open
	}
	if !c.Paused { // pozastavený server smí být i nedostupný
		err := n.tryServer(c)
		var un *remote.UnknownServer
		switch {
		case errors.Is(err, errPlain):
			return &ServerQuestion{Ask: "nesifrovane"}, nil
		case errors.As(err, &un):
			return &ServerQuestion{Ask: "klic", Pin: un.Pin}, nil
		case err != nil:
			return nil, err
		}
	}
	if x := n.server(c.ID); x != nil {
		x.end()
	}
	n.mu.Lock()
	list := slices.DeleteFunc(slices.Clone(n.cfg.Servers), func(s ServerConfig) bool { return s.ID == c.ID })
	n.cfg.Servers = append(list, c)
	n.mu.Unlock()
	n.save()
	n.log.Log("server %s (%s) připojen ke složce", c.title(), c.Type)
	n.startServer(c)
	return nil, nil
}

// RemoveServer server odpojí; soubory na něm i tady zůstanou.
func (n *Node) RemoveServer(id string) error {
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	x := n.server(id)
	if x == nil {
		return errors.New("neznámý server")
	}
	x.end()
	n.forgetServers([]string{id})
	n.log.Log("server %s odpojen, soubory na něm zůstaly", x.title())
	return nil
}

func (n *Node) forgetServers(ids []string) {
	n.mu.Lock()
	n.cfg.Servers = slices.DeleteFunc(slices.Clone(n.cfg.Servers), func(s ServerConfig) bool { return slices.Contains(ids, s.ID) })
	for _, id := range ids {
		delete(n.servers, id)
	}
	n.mu.Unlock()
	n.save()
	for _, id := range ids {
		os.Remove(n.serverDB(id)) // jen vlastní záznam o srovnání
	}
}

// ServerAct: srovnat hned, pozastavit, rozhodnout pojistku, spojit znovu od začátku, potvrdit nový klíč.
func (n *Node) ServerAct(id, act, pin string) error {
	x := n.server(id)
	if x == nil {
		return errors.New("neznámý server")
	}
	x.mu.Lock()
	s, ask, want := x.s, x.ask, x.pin
	x.mu.Unlock()
	switch act {
	case "now":
	case "pause", "resume":
		n.changeServer(x, func(c *ServerConfig) { c.Paused = act == "pause" })
	case "remove", "restore":
		if s == nil {
			return errors.New("není o čem rozhodovat")
		}
		if err := s.Decide(act == "remove"); err != nil {
			return err
		}
	case "rejoin":
		if s == nil || ask != "znovu" {
			return errors.New("není o čem rozhodovat")
		}
		if err := s.Forget(); err != nil {
			return err
		}
	case "pin":
		if ask != "klic" || pin == "" || pin != want {
			return errors.New("klíč serveru se mezitím změnil, zkontroluj ho znovu")
		}
		n.changeServer(x, func(c *ServerConfig) { c.Pin = pin })
	default:
		return errors.New("neznámý příkaz")
	}
	x.poke(true)
	return nil
}

func (n *Node) changeServer(x *server, f func(*ServerConfig)) {
	x.mu.Lock()
	f(&x.cfg)
	c := x.cfg
	x.mu.Unlock()
	n.mu.Lock()
	list := slices.Clone(n.cfg.Servers)
	for i := range list {
		if list[i].ID == c.ID {
			list[i] = c
		}
	}
	n.cfg.Servers = list
	n.mu.Unlock()
	n.save()
}

func (n *Node) serverStates() []ServerState {
	n.mu.Lock()
	var list []*server
	for _, c := range n.cfg.Servers {
		if x := n.servers[c.ID]; x != nil {
			list = append(list, x)
		}
	}
	n.mu.Unlock()
	out := []ServerState{}
	for _, x := range list {
		x.mu.Lock()
		c, s := x.cfg, x.s
		st := ServerState{ServerStatus: folder.ServerStatus{Current: []folder.Current{}, Problems: []folder.Problem{}},
			ID: c.ID, Folder: c.Folder, Type: c.Type, Addr: c.Addr, Path: c.Path, User: c.User, Mode: c.Mode, Paused: c.Paused, Err: x.err, Ask: x.ask, Pin: x.pin}
		x.mu.Unlock()
		if s != nil {
			st.ServerStatus = s.Status()
		}
		if len(c.Secret) > 0 && c.Type == "sftp" {
			if b, err := n.unseal(c.Secret, c.bind()); err == nil {
				var k secret
				json.Unmarshal(b, &k)
				st.WithKey = k.Key != ""
			}
		}
		switch {
		case c.Paused:
			st.State = folder.Paused
		case st.Guard > 0:
		case st.Err != "":
			st.State = folder.Failed
		case st.State == "" && !st.Last.IsZero():
			st.State = folder.Done
		case st.State == "":
			st.State = folder.Waiting
		}
		out = append(out, st)
	}
	return out
}
