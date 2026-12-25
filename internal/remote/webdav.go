package remote

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

type davFS struct {
	c    *http.Client
	base *url.URL
	user string
	pass string
}

func openDAV(ctx context.Context, c Config, dial Dial) (FS, error) {
	addr := c.Addr
	if !strings.Contains(addr, "://") {
		addr = "https://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("adresa WebDAV má být třeba https://server/slozka")
	}
	u.Path, u.RawPath = path.Join("/", u.Path, c.Path), ""
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, a string) (net.Conn, error) {
			conn, err := dial(ctx, a)
			if err != nil {
				return nil, err
			}
			return idleConn{conn, 2 * time.Minute}, nil
		},
		TLSClientConfig:     tlsConfig(c, u.Hostname()),
		TLSHandshakeTimeout: 15 * time.Second, IdleConnTimeout: time.Minute, MaxIdleConnsPerHost: 4, ExpectContinueTimeout: 3 * time.Second,
		DisableCompression: true, // velikosti musí sedět
	}
	f := &davFS{&http.Client{Transport: tr, CheckRedirect: func(q *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse // heslo jinam neposílat
	}}, u, c.User, c.Pass}
	i, err := f.Stat(ctx, "")
	if err != nil {
		tr.CloseIdleConnections()
		var un *UnknownServer
		if errors.As(err, &un) {
			return nil, un
		}
		return nil, err
	}
	if !i.Dir {
		return nil, errors.New("na téhle adrese není složka")
	}
	return f, nil
}

func (f *davFS) url(p string) string {
	u := *f.base
	u.Path, u.RawPath = strings.TrimSuffix(u.Path, "/")+"/"+p, ""
	return strings.ReplaceAll(u.String(), "+", "%2B")
}

func (f *davFS) do(ctx context.Context, method, p string, body io.Reader, size int64, head map[string]string) (*http.Response, error) {
	q, err := http.NewRequestWithContext(ctx, method, f.url(p), body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		q.ContentLength = size
		if size == 0 {
			q.Body = http.NoBody
		}
	}
	if f.user != "" || f.pass != "" {
		q.SetBasicAuth(f.user, f.pass)
	}
	for k, v := range head {
		q.Header.Set(k, v)
	}
	a, err := f.c.Do(q)
	if err != nil {
		return nil, err
	}
	if a.StatusCode >= 200 && a.StatusCode < 300 {
		return a, nil
	}
	io.CopyN(io.Discard, a.Body, 4096)
	a.Body.Close()
	switch a.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrLogin
	case http.StatusForbidden:
		return nil, fs.ErrPermission
	case http.StatusNotFound, http.StatusGone:
		return nil, fs.ErrNotExist
	case http.StatusPreconditionFailed:
		return nil, fs.ErrExist
	case http.StatusInsufficientStorage:
		return nil, errors.New("na serveru došlo místo")
	}
	return nil, fmt.Errorf("server odpověděl %s", a.Status)
}

type davProp struct {
	Href string `xml:"href"`
	Stat []struct {
		Status string `xml:"status"`
		Prop   struct {
			Size string    `xml:"getcontentlength"`
			Mod  string    `xml:"getlastmodified"`
			Tag  string    `xml:"getetag"`
			Dir  *struct{} `xml:"resourcetype>collection"`
		} `xml:"prop"`
	} `xml:"propstat"`
}

const davAsk = `<?xml version="1.0" encoding="utf-8"?><propfind xmlns="DAV:"><prop><getcontentlength/><getlastmodified/><getetag/><resourcetype/></prop></propfind>`

func (f *davFS) props(ctx context.Context, p, depth string, each func(string, Info) error) error {
	a, err := f.do(ctx, "PROPFIND", p, strings.NewReader(davAsk), int64(len(davAsk)), map[string]string{"Depth": depth, "Content-Type": "application/xml; charset=utf-8"})
	if err != nil {
		return err
	}
	defer a.Body.Close()
	if a.StatusCode != http.StatusMultiStatus {
		return errors.New("na téhle adrese není WebDAV")
	}
	d := xml.NewDecoder(a.Body)
	for whole := false; ; { // po položkách, výpis může být velký; musí ale dojít celý
		t, err := d.Token()
		if err == io.EOF {
			if !whole {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("výpis ze serveru je poškozený: %w", err)
		}
		if e, ok := t.(xml.EndElement); ok && e.Name.Local == "multistatus" {
			whole = true
		}
		e, ok := t.(xml.StartElement)
		if !ok || e.Name.Local != "response" {
			continue
		}
		var r davProp
		if err := d.DecodeElement(&r, &e); err != nil {
			return fmt.Errorf("výpis ze serveru je poškozený: %w", err)
		}
		h, err := url.Parse(strings.TrimSpace(r.Href))
		if err != nil {
			return errors.New("výpis ze serveru má vadnou adresu")
		}
		i := Info{Name: path.Base(h.Path)}
		for _, s := range r.Stat {
			if s.Status != "" && !strings.Contains(s.Status, " 200") {
				continue
			}
			i.Dir = i.Dir || s.Prop.Dir != nil
			if n, err := strconv.ParseInt(strings.TrimSpace(s.Prop.Size), 10, 64); err == nil {
				i.Size = n
			}
			if t, err := http.ParseTime(s.Prop.Mod); err == nil {
				i.Mod = t
			}
			if s.Prop.Tag != "" {
				i.Tag = s.Prop.Tag
			}
		}
		if err := each(strings.TrimSuffix(h.Path, "/"), i); err != nil {
			return err
		}
	}
}

func (f *davFS) path(p string) string {
	return strings.TrimSuffix(strings.TrimSuffix(f.base.Path, "/")+"/"+p, "/")
}

func (f *davFS) List(ctx context.Context, dir string) (out []Info, err error) {
	self, at := false, f.path(dir)
	err = f.props(ctx, slash(dir), "1", func(p string, i Info) error {
		if p == at {
			self = true
			if !i.Dir {
				return errors.New("není to složka")
			}
			return nil
		}
		if path.Dir(p) != strings.TrimSuffix(at, "/") && !(at == "" && path.Dir(p) == "/") {
			return errors.New("server vrátil výpis jiné složky")
		}
		out = append(out, i)
		return nil
	})
	if err == nil && !self {
		err = errors.New("server vrátil neúplný výpis")
	}
	return
}

func (f *davFS) Stat(ctx context.Context, p string) (out Info, err error) {
	found := false
	err = f.props(ctx, p, "0", func(_ string, i Info) error { out, found = i, true; return nil })
	if err != nil && strings.Contains(err.Error(), "301") && p != "" { // adresář chce lomítko na konci
		err = f.props(ctx, slash(p), "0", func(_ string, i Info) error { out, found = i, true; return nil })
	}
	if err == nil && !found {
		err = errors.New("server vrátil prázdnou odpověď")
	}
	return
}

func (f *davFS) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	a, err := f.do(ctx, http.MethodGet, p, nil, 0, nil)
	if err != nil {
		return nil, err
	}
	return a.Body, nil
}

func (f *davFS) Put(ctx context.Context, p string, r io.Reader, size int64, mod time.Time) error {
	a, err := f.do(ctx, http.MethodPut, p, r, size, map[string]string{"X-OC-Mtime": strconv.FormatInt(mod.Unix(), 10)}) // čas umí Nextcloud a ownCloud
	if err != nil {
		return err
	}
	return a.Body.Close()
}

func (f *davFS) Rename(ctx context.Context, from, to string) error {
	a, err := f.do(ctx, "MOVE", from, nil, 0, map[string]string{"Destination": f.url(to), "Overwrite": "F"})
	if err != nil {
		return err
	}
	return a.Body.Close()
}

func (f *davFS) Remove(ctx context.Context, p string) error {
	i, err := f.Stat(ctx, p)
	if err != nil {
		return err
	}
	if i.Dir { // DELETE by smazal i obsah
		if list, err := f.List(ctx, p); err != nil {
			return err
		} else if len(list) > 0 {
			return errors.New("složka není prázdná")
		}
		p = slash(p)
	}
	a, err := f.do(ctx, http.MethodDelete, p, nil, 0, nil)
	if err != nil {
		return err
	}
	return a.Body.Close()
}

func (f *davFS) Mkdir(ctx context.Context, p string) error {
	a, err := f.do(ctx, "MKCOL", slash(p), nil, 0, nil)
	if err != nil {
		if i, e := f.Stat(ctx, p); e == nil && i.Dir {
			return nil
		}
		return err
	}
	return a.Body.Close()
}

func (f *davFS) Close() error { f.c.CloseIdleConnections(); return nil }

func slash(p string) string {
	if p == "" {
		return ""
	}
	return p + "/"
}
