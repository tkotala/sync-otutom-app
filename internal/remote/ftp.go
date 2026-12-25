package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/textproto"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"
)

// ftpFS má jediné řídicí spojení, příkazy proto jdou po jednom. Otevřený soubor ho drží až do Close.
type ftpFS struct {
	c    *ftp.ServerConn
	root string
	back string // výchozí adresář po přihlášení, relativní cesty platí od něj
	mlsd bool   // přesný výpis; jinak LIST s časem jen na minuty nebo dny
	mu   sync.Mutex
}

// Značka složky na serveru; podle ní se pozná, jestli výpis ukazuje skryté soubory.
const hidden = ".sync-otutom"

func openFTP(ctx context.Context, c Config, dial Dial) (FS, error) {
	f, err := dialFTP(ctx, c, dial, false)
	if err != nil {
		return nil, err
	}
	if f.mlsd {
		list, err := f.List(ctx, "")
		if err != nil || slices.ContainsFunc(list, func(i Info) bool { return i.Name == hidden }) {
			return f, nil // chybějící adresář se ohlásí až při použití
		}
		p, _ := f.at(hidden)
		if f.c.ChangeDir(p) != nil {
			return f, f.home()
		}
	}
	f.Close() // MLSD není nebo skryté soubory zamlčuje, zbývá starší příkaz
	return dialFTP(ctx, c, dial, true)
}

func dialFTP(ctx context.Context, c Config, dial Dial, old bool) (*ftpFS, error) {
	addr := hostPort(c.Addr, "21")
	host, port, _ := net.SplitHostPort(addr)
	first := true
	var conf *tls.Config
	if c.Type == "ftps" {
		conf = tlsConfig(c, host)
	}
	opt := []ftp.DialOption{ftp.DialWithForceListHidden(old), ftp.DialWithShutTimeout(30 * time.Second),
		// Knihovna s vlastním navazováním data sama nešifruje, TLS proto přidáváme tady.
		ftp.DialWithDialFunc(func(_, a string) (net.Conn, error) {
			control := first
			first = false
			dctx := ctx
			if !control {
				var cancel context.CancelFunc
				dctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
			}
			raw, err := dial(dctx, a)
			if err != nil {
				return nil, err
			}
			if conf == nil || control && port != "990" {
				return idleConn{raw, 2 * time.Minute}, nil
			}
			t := tls.Client(idleConn{raw, 2 * time.Minute}, conf)
			if control {
				if err := t.HandshakeContext(dctx); err != nil {
					raw.Close()
					return nil, err
				}
			}
			return t, nil
		})}
	if conf != nil && port != "990" {
		opt = append(opt, ftp.DialWithExplicitTLS(conf))
	}
	s, err := ftp.Dial(addr, opt...)
	if err == nil {
		err = s.Login(c.User, c.Pass)
	}
	if err != nil {
		if s != nil {
			s.Quit()
		}
		var un *UnknownServer
		var te *textproto.Error
		switch {
		case errors.As(err, &un):
			return nil, un
		case errors.As(err, &te) && te.Code == ftp.StatusNotLoggedIn:
			return nil, ErrLogin
		case errors.As(err, &te) && conf != nil && (te.Code == ftp.StatusBadCommand || te.Code == ftp.StatusNotImplemented):
			return nil, errors.New("server neumí šifrování (FTPS)")
		}
		return nil, fmt.Errorf("FTP: %w", err)
	}
	f := &ftpFS{c: s, root: c.Path, mlsd: !old && s.IsTimePreciseInList()}
	if f.back, err = s.CurrentDir(); err != nil {
		s.Quit()
		return nil, fmt.Errorf("FTP: %w", err)
	}
	return f, nil
}

func (f *ftpFS) home() error { return ftpErr(f.c.ChangeDir(f.back)) }

func (f *ftpFS) at(p string) (string, error) {
	p = path.Join(f.root, p)
	if strings.ContainsAny(p, "\r\n") {
		return "", errors.New("název s koncem řádku FTP neumí")
	}
	if p == "" {
		p = "."
	}
	if p[0] != '/' {
		p = "./" + p // název začínající pomlčkou by si server vzal za přepínač
	}
	return p, nil
}

func ftpErr(err error) error {
	var te *textproto.Error
	if errors.As(err, &te) && te.Code == ftp.StatusFileUnavailable {
		t := strings.ToLower(te.Msg)
		switch {
		case strings.Contains(t, "denied") || strings.Contains(t, "permission"):
			return fmt.Errorf("%w: %s", fs.ErrPermission, te.Msg)
		case strings.Contains(t, "no such") || strings.Contains(t, "not found") || strings.Contains(t, "not exist") || strings.Contains(t, "cannot find") || strings.Contains(t, "can't find"):
			return fmt.Errorf("%w: %s", fs.ErrNotExist, te.Msg)
		}
	}
	return err
}

// absent rozliší chybějící cestu od jiného odmítnutí. Kód 550 znamená obojí a text má každý server jiný,
// rozhodne proto výpis nadřazené složky.
func (f *ftpFS) absent(ctx context.Context, p string, err error) error {
	err = ftpErr(err)
	var te *textproto.Error
	if p == "" || !errors.As(err, &te) || te.Code != ftp.StatusFileUnavailable {
		return err
	}
	if _, e := f.find(ctx, p); errors.Is(e, fs.ErrNotExist) {
		return fs.ErrNotExist
	}
	return fmt.Errorf("%w: %s", fs.ErrPermission, te.Msg)
}

func (f *ftpFS) info(e *ftp.Entry) Info {
	return Info{Name: path.Base(e.Name), Dir: e.Type == ftp.EntryTypeFolder, Odd: e.Type == ftp.EntryTypeLink, Size: int64(e.Size), Mod: e.Time, Rough: !f.mlsd}
}

func (f *ftpFS) list(p string) ([]Info, error) {
	list, err := f.c.List(p)
	if err != nil {
		return nil, ftpErr(err)
	}
	var out []Info
	for _, e := range list {
		if e.Name == "." || e.Name == ".." {
			continue
		}
		out = append(out, f.info(e))
	}
	return out, nil
}

func (f *ftpFS) List(ctx context.Context, dir string) ([]Info, error) {
	p, err := f.at(dir)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	list, err := f.listDir(p)
	f.mu.Unlock()
	if err != nil {
		return nil, f.absent(ctx, dir, err)
	}
	return list, nil
}

func (f *ftpFS) listDir(p string) ([]Info, error) {
	// Některé servery na neexistující složku vrátí prázdný výpis, to by vypadalo jako smazání.
	if err := f.c.ChangeDir(p); err != nil {
		return nil, err
	}
	if err := f.home(); err != nil {
		return nil, err
	}
	return f.list(p)
}

func (f *ftpFS) Stat(ctx context.Context, p string) (Info, error) {
	if p == "" {
		q, err := f.at("")
		if err != nil {
			return Info{}, err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if err := f.c.ChangeDir(q); err != nil {
			return Info{}, ftpErr(err)
		}
		return Info{Dir: true}, f.home()
	}
	if f.mlsd { // bez výpisu celé složky; nejasná odpověď rozhodne výpis
		q, err := f.at(p)
		if err != nil {
			return Info{}, err
		}
		f.mu.Lock()
		e, err := f.c.GetEntry(q)
		f.mu.Unlock()
		if err == nil && !e.Time.IsZero() {
			i := f.info(e)
			i.Name = path.Base(p)
			return i, nil
		}
		if err = ftpErr(err); errors.Is(err, fs.ErrNotExist) {
			return Info{}, fs.ErrNotExist
		}
	}
	return f.find(ctx, p)
}

// find hledá položku ve výpisu nadřazené složky, to umí každý server.
func (f *ftpFS) find(ctx context.Context, p string) (Info, error) {
	up := path.Dir(p)
	if up == "." {
		up = ""
	}
	list, err := f.List(ctx, up)
	if err != nil {
		return Info{}, err
	}
	for _, i := range list {
		if i.Name == path.Base(p) {
			return i, nil
		}
	}
	return Info{}, fs.ErrNotExist
}

func (f *ftpFS) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	q, err := f.at(p)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	r, err := f.c.Retr(q)
	if err != nil {
		f.mu.Unlock()
		return nil, f.absent(ctx, p, err)
	}
	return &ftpFile{Response: r, f: f}, nil
}

type ftpFile struct {
	*ftp.Response
	f    *ftpFS
	once sync.Once
	err  error
}

func (r *ftpFile) Close() error {
	r.once.Do(func() { r.err = r.Response.Close(); r.f.mu.Unlock() })
	return r.err
}

func (f *ftpFS) Put(ctx context.Context, p string, r io.Reader, size int64, mod time.Time) error {
	q, err := f.at(p)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := &counter{r: ctxReader{ctx, r}}
	if err := f.c.Stor(q, n); err != nil {
		return ftpErr(err)
	}
	if n.n != size {
		return io.ErrUnexpectedEOF
	}
	if f.c.IsSetTimeSupported() {
		f.c.SetTime(q, mod.UTC())
	}
	return nil
}

func (f *ftpFS) Rename(_ context.Context, from, to string) error {
	a, err := f.at(from)
	b, err2 := f.at(to)
	if err := errors.Join(err, err2); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// FTP by cíl potichu přepsalo. Dotaz na velikost je levný, výpis složky až když ho server neumí.
	_, err = f.c.FileSize(b)
	var te *textproto.Error
	switch {
	case err == nil:
		return fs.ErrExist
	case !errors.As(err, &te):
		return err
	case te.Code != ftp.StatusFileUnavailable:
		up, name := path.Split(b)
		list, err := f.list(path.Clean(up))
		if err != nil {
			return err
		}
		if slices.ContainsFunc(list, func(i Info) bool { return i.Name == name }) {
			return fs.ErrExist
		}
	}
	return ftpErr(f.c.Rename(a, b))
}

func (f *ftpFS) Remove(ctx context.Context, p string) error {
	i, err := f.Stat(ctx, p)
	if err != nil {
		return err
	}
	q, _ := f.at(p)
	f.mu.Lock()
	defer f.mu.Unlock()
	if i.Dir {
		return ftpErr(f.c.RemoveDir(q))
	}
	return ftpErr(f.c.Delete(q))
}

func (f *ftpFS) Mkdir(ctx context.Context, p string) error {
	q, err := f.at(p)
	if err != nil {
		return err
	}
	f.mu.Lock()
	err = f.c.MakeDir(q)
	f.mu.Unlock()
	if err != nil {
		if i, e := f.Stat(ctx, p); e == nil && i.Dir {
			return nil
		}
	}
	return ftpErr(err)
}

func (f *ftpFS) Close() error { return f.c.Quit() }

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}
