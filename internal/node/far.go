package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

// Ovládání jiného zařízení z téhle aplikace: přihlásí se k jeho rozhraní (internal/api/access.go) uloženým heslem
// a předává mu příkazy. Spojení není šifrované, proto jen po místní síti a Tailscale, stejně jako z prohlížeče.
// Verze z obchodu jen přes Tailscale, který šifruje sám: heslo by jinak šlo sítí čitelně.

var errFarStore = errors.New("verze z Obchodu Play ovládá jiná zařízení jen přes Tailscale, spojení v místní síti není šifrované")

const (
	farPort   = 28482 // api.AccessPort
	farCookie = "sync_otutom"
	maxFar    = 20
)

type FarConfig struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"` // host:port
	Pass []byte `json:"pass"` // zašifrované, svázané s adresou
	Key  []byte `json:"key,omitempty"`
}

type FarState struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"`
	Err  string `json:"err,omitempty"`
}

type FarInput struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Addr     string `json:"addr"`
	Password string `json:"password"`
}

// farLink je běžící spojení; login hlídá, aby se heslo nezkoušelo souběžně.
type farLink struct {
	login sync.Mutex
	http  *http.Client
	err   string    // proč se nejde přihlásit
	until time.Time // do té doby to znovu nezkoušet; druhá strana špatné pokusy počítá
}

// farAddr přijme IP, název, i celou adresu zkopírovanou z prohlížeče.
func farAddr(s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToLower(s), "https://") {
		return "", errors.New("adresa má začínat http://, nebo zadej jen IP adresu")
	}
	if len(s) > 7 && strings.EqualFold(s[:7], "http://") {
		s = s[7:]
	}
	s, _, _ = strings.Cut(s, "/")
	host, port := strings.Trim(s, "[]"), strconv.Itoa(farPort)
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || host == "" || len(host) > 253 || strings.ContainsAny(host, " @?#%\\") {
		return "", errors.New("adresu zadej jako 192.168.1.10")
	}
	return net.JoinHostPort(host, port), nil
}

func (n *Node) farClient() *http.Client {
	dial := n.dialServer(true)
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{IdleConnTimeout: 20 * time.Second, MaxIdleConnsPerHost: 2, ResponseHeaderTimeout: 60 * time.Second,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if n.store {
					var err error
					if addr, err = n.farOverTailscale(ctx, addr); err != nil {
						return nil, err
					}
				}
				return dial(ctx, addr)
			}},
	}
}

// farOverTailscale přeloží název a vrátí jen adresu, ke které se jde tunelem Tailscale. Rozsah 100.64.0.0/10
// sám nestačí, používají ho i mobilní operátoři. Loopback zařízení neopouští.
func (n *Node) farOverTailscale(ctx context.Context, addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	ips, err := resolve(ctx, host)
	if err != nil {
		return "", err
	}
	tunnel := slices.ContainsFunc(n.interfaces(), func(i netpath.Iface) bool {
		return i.Tunnel && slices.ContainsFunc(i.Addrs, func(p netip.Prefix) bool { return netpath.IsTailscale(p.Addr()) })
	})
	for _, ip := range ips {
		ip = ip.Unmap()
		k, _ := n.classify(ip)
		if ip.IsLoopback() || tunnel && k == netpath.Tailscale && netpath.IsTailscale(ip) {
			return net.JoinHostPort(ip.String(), port), nil
		}
	}
	return "", errFarStore
}

func (n *Node) farStates() []FarState { // volat s n.mu
	out := []FarState{}
	for _, c := range n.cfg.Far {
		s := FarState{ID: c.ID, Name: c.Name, Addr: c.Addr}
		if l := n.far[c.ID]; l != nil {
			s.Err = l.err
		}
		out = append(out, s)
	}
	return out
}

func (n *Node) Fars() []FarState { n.mu.Lock(); defer n.mu.Unlock(); return n.farStates() }

func (n *Node) farGet(id string) (FarConfig, *farLink, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	i := slices.IndexFunc(n.cfg.Far, func(c FarConfig) bool { return c.ID == id })
	if i < 0 {
		return FarConfig{}, nil, errors.New("takové zařízení tu uložené není")
	}
	l := n.far[id]
	if l == nil {
		l = &farLink{http: n.farClient()}
		if n.far == nil {
			n.far = map[string]*farLink{}
		}
		n.far[id] = l
	}
	return n.cfg.Far[i], l, nil
}

func farBind(addr string) string { return "ovladani\n" + addr }

// farLogin vymění heslo za klíč. refused = druhá strana odpověděla a nepustila nás.
func farLogin(ctx context.Context, c *http.Client, addr, pass string) (key string, refused bool, err error) {
	b, _ := json.Marshal(map[string]string{"password": pass})
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/api/login", bytes.NewReader(b))
	if err != nil {
		return "", false, err
	}
	r, err := c.Do(q)
	if err != nil {
		return "", false, farErr(err)
	}
	defer r.Body.Close()
	for _, k := range r.Cookies() {
		if r.StatusCode == http.StatusOK && k.Name == farCookie && k.Value != "" {
			return k.Value, false, nil
		}
	}
	var e struct{ Error string }
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&e) != nil || e.Error == "" {
		return "", true, errors.New("na té adrese neodpovídá Sync OtuTom")
	}
	return "", true, errors.New(e.Error)
}

func farErr(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	if errors.Is(err, errPlain) {
		return errors.New("ovládat jde jen zařízení v místní síti nebo přes Tailscale")
	}
	if errors.Is(err, errFarStore) {
		return errFarStore
	}
	return errors.New("zařízení neodpovídá: " + human(err))
}

// SetFar uloží zařízení, až když se k němu podaří přihlásit. Prázdné heslo = beze změny.
func (n *Node) SetFar(in FarInput) error {
	addr, err := farAddr(in.Addr)
	if err != nil {
		return err
	}
	pass := in.Password
	if in.ID != "" && pass == "" {
		old, _, err := n.farGet(in.ID)
		if err != nil {
			return err
		}
		if old.Addr != addr {
			return errors.New("k nové adrese zadej i heslo")
		}
		b, err := n.unseal(old.Pass, farBind(addr))
		if err != nil {
			return err
		}
		pass = string(b)
	}
	if pass == "" {
		return errors.New("zadej heslo toho zařízení")
	}
	name := strings.TrimSpace(in.Name)
	if len(name) > 100 {
		return errors.New("název je moc dlouhý")
	}
	ctx, cancel := context.WithTimeout(n.ctx, 30*time.Second)
	defer cancel()
	l := &farLink{http: n.farClient()}
	key, _, err := farLogin(ctx, l.http, addr, pass)
	if err != nil {
		return err
	}
	if name == "" {
		var st struct{ Name string }
		if code, b, err := farAsk(ctx, l.http, addr, key, http.MethodGet, "state", "", nil); err == nil && code == http.StatusOK {
			json.Unmarshal(b, &st)
		}
		if name = st.Name; name == "" || len(name) > 100 {
			name = addr
		}
	}
	c := FarConfig{ID: in.ID, Name: name, Addr: addr}
	if c.Pass, err = n.seal([]byte(pass), farBind(addr)); err != nil {
		return err
	}
	if c.Key, err = n.seal([]byte(key), farBind(addr)); err != nil {
		return err
	}
	n.mu.Lock()
	i := slices.IndexFunc(n.cfg.Far, func(x FarConfig) bool { return x.ID == in.ID && in.ID != "" })
	switch {
	case i < 0 && slices.ContainsFunc(n.cfg.Far, func(x FarConfig) bool { return x.Addr == addr }):
		err = errors.New("tohle zařízení už tu uložené je")
	case i < 0 && len(n.cfg.Far) >= maxFar:
		err = errors.New("uložených zařízení je moc")
	default:
		list := slices.Clone(n.cfg.Far) // save() čte bez kopie
		if i < 0 {
			b := make([]byte, 8)
			rand.Read(b)
			c.ID = hex.EncodeToString(b)
			list = append(list, c)
		} else {
			list[i] = c
		}
		if n.far == nil {
			n.far = map[string]*farLink{}
		}
		n.cfg.Far, n.far[c.ID] = list, l
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	n.log.Log("ovládání jiného zařízení: uloženo %s (%s)", name, addr)
	n.save()
	return nil
}

// FarPassword uloží nové heslo zařízení, které se odsud právě změnilo, a přihlásí se s ním.
func (n *Node) FarPassword(id, pass string) error {
	c, _, err := n.farGet(id)
	if err != nil {
		return err
	}
	return n.SetFar(FarInput{ID: id, Name: c.Name, Addr: c.Addr, Password: pass})
}

func (n *Node) RemoveFar(id string) error {
	if _, _, err := n.farGet(id); err != nil {
		return err
	}
	n.mu.Lock()
	n.cfg.Far = slices.DeleteFunc(slices.Clone(n.cfg.Far), func(c FarConfig) bool { return c.ID == id })
	delete(n.far, id)
	n.mu.Unlock()
	n.save()
	return nil
}

const farReply = 32 << 20

func farAsk(ctx context.Context, c *http.Client, addr, key, method, path, query string, body io.Reader) (int, []byte, error) {
	u := url.URL{Scheme: "http", Host: addr, Path: "/api/" + path, RawQuery: query}
	q, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return 0, nil, err
	}
	q.AddCookie(&http.Cookie{Name: farCookie, Value: key})
	r, err := c.Do(q)
	if err != nil {
		return 0, nil, farErr(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, farReply))
	if err != nil {
		return 0, nil, farErr(err)
	}
	return r.StatusCode, b, nil
}

// AskFar předá příkaz uloženému zařízení a vrátí jeho odpověď. stream = velké tělo, které nejde poslat podruhé.
func (n *Node) AskFar(ctx context.Context, id, method, path, query string, body io.Reader, stream bool) (int, []byte, error) {
	c, l, err := n.farGet(id)
	if err != nil {
		return 0, nil, err
	}
	var data []byte
	if !stream {
		if data, err = io.ReadAll(io.LimitReader(body, 64<<10)); err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(data)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	key, err := n.unseal(c.Key, farBind(c.Addr))
	code := http.StatusUnauthorized
	var out []byte
	if err == nil {
		if code, out, err = farAsk(ctx, l.http, c.Addr, string(key), method, path, query, body); err != nil {
			return 0, nil, err
		}
	}
	if code != http.StatusUnauthorized {
		return code, out, nil
	}
	if err := n.farAgain(ctx, c, l); err != nil {
		return 0, nil, err
	}
	if stream {
		return 0, nil, errors.New("přihlášení se obnovilo, zkus to znovu")
	}
	if c, l, err = n.farGet(id); err != nil {
		return 0, nil, err
	}
	if key, err = n.unseal(c.Key, farBind(c.Addr)); err != nil {
		return 0, nil, err
	}
	if code, out, err = farAsk(ctx, l.http, c.Addr, string(key), method, path, query, bytes.NewReader(data)); err == nil && code == http.StatusUnauthorized {
		err = errors.New("zařízení přihlášení nepřijalo")
	}
	return code, out, err
}

// farAgain se přihlásí znovu, když klíč přestal platit (odhlášení všech zařízení, nové heslo).
func (n *Node) farAgain(ctx context.Context, c FarConfig, l *farLink) error {
	l.login.Lock()
	defer l.login.Unlock()
	now, live, err := n.farGet(c.ID)
	if err != nil {
		return err
	}
	if live != l || !bytes.Equal(now.Key, c.Key) { // mezitím to vyřídil jiný dotaz nebo uživatel
		return nil
	}
	n.mu.Lock()
	why, until := l.err, l.until
	n.mu.Unlock()
	if time.Now().Before(until) {
		return errors.New(why)
	}
	pass, err := n.unseal(c.Pass, farBind(c.Addr))
	if err != nil {
		return err
	}
	key, refused, err := farLogin(ctx, l.http, c.Addr, string(pass))
	if err != nil {
		if refused { // stránka se ptá každou vteřinu, heslo se tak často zkoušet nesmí
			err = fmt.Errorf("přihlášení odmítnuto: %w. Zkontroluj uložené heslo", err)
			n.mu.Lock()
			l.err, l.until = err.Error(), time.Now().Add(15*time.Minute)
			n.mu.Unlock()
		}
		return err
	}
	sealed, err := n.seal([]byte(key), farBind(c.Addr))
	if err != nil {
		return err
	}
	n.mu.Lock()
	l.err, l.until = "", time.Time{}
	n.cfg.Far = slices.Clone(n.cfg.Far)
	for i := range n.cfg.Far {
		if n.cfg.Far[i].ID == c.ID && n.cfg.Far[i].Addr == c.Addr {
			n.cfg.Far[i].Key = sealed
		}
	}
	n.mu.Unlock()
	n.save()
	return nil
}
