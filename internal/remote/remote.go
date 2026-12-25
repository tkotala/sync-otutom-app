// Package remote zpřístupňuje adresář na serveru bez Sync OtuTom: SFTP, WebDAV, SMB, FTPS a FTP.
// Návrh a důvody: docs/ARCHITEKTURA.md, oddíl 13.
package remote

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net"
	"path"
	"strings"
	"time"
)

// Info je jedna položka výpisu. Mod je tak přesný, jak umí server.
type Info struct {
	Name  string
	Dir   bool
	Odd   bool // odkaz nebo zařízení, nesynchronizuje se
	Rough bool // čas je jen na minuty nebo dny (starý FTP server)
	Size  int64
	Mod   time.Time
	Tag   string // ETag, umí-li ho server
}

// FS je adresář na serveru. Cesty jsou s lomítky a vztahují se k němu, "" je kořen.
// Chybějící soubor hlásí chybou, pro kterou platí errors.Is(err, fs.ErrNotExist).
type FS interface {
	List(ctx context.Context, dir string) ([]Info, error)
	Stat(ctx context.Context, p string) (Info, error)
	Open(ctx context.Context, p string) (io.ReadCloser, error)
	Put(ctx context.Context, p string, r io.Reader, size int64, mod time.Time) error // nadřazený adresář existuje
	Rename(ctx context.Context, from, to string) error                               // cíl nesmí existovat
	Remove(ctx context.Context, p string) error                                      // soubor nebo prázdný adresář
	Mkdir(ctx context.Context, p string) error                                       // existující nevadí
	Close() error
}

// Dial naváže TCP; hlídá v něm přepínače sítí.
type Dial func(ctx context.Context, addr string) (net.Conn, error)

type Config struct {
	Type string // sftp, webdav, smb, ftps, ftp
	Addr string // název nebo adresa, případně s portem
	Path string // adresář na serveru
	User string
	Pass string
	Key  string // SFTP: soukromý klíč místo hesla
	Pin  string // potvrzený otisk klíče nebo certifikátu serveru
}

// UnknownServer: server se představil klíčem, který uživatel ještě nepotvrdil nebo který se změnil.
type UnknownServer struct {
	Pin     string
	Changed bool
}

func (e *UnknownServer) Error() string {
	if e.Changed {
		return "server má jiný klíč než při přidání, může to být podvržený server"
	}
	return "klíč serveru ještě není potvrzený"
}

var ErrLogin = errors.New("server odmítl jméno nebo heslo")

func Open(ctx context.Context, c Config, dial Dial) (FS, error) {
	switch c.Type {
	case "sftp":
		return openSFTP(ctx, c, dial)
	case "webdav":
		return openDAV(ctx, c, dial)
	case "smb":
		return openSMB(ctx, c, dial)
	case "ftps", "ftp":
		return openFTP(ctx, c, dial)
	}
	return nil, errors.New("neznámý druh serveru")
}

// tlsConfig ověří certifikát obvyklým způsobem; neplatný projde jen s potvrzeným otiskem.
func tlsConfig(c Config, host string) *tls.Config {
	return &tls.Config{
		ServerName:         host,
		MinVersion:         tls.VersionTLS12,
		ClientSessionCache: tls.NewLRUClientSessionCache(8), // některé FTPS servery obnovení relace vyžadují
		InsecureSkipVerify: true,                            // ověřuje se hned níž, i u obnovené relace
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 {
				return errors.New("server neposlal certifikát")
			}
			pool := x509.NewCertPool()
			for _, x := range s.PeerCertificates[1:] {
				pool.AddCert(x)
			}
			h := sha256.Sum256(s.PeerCertificates[0].Raw)
			pin := "SHA256:" + base64.RawStdEncoding.EncodeToString(h[:])
			if c.Pin != "" {
				if pin == c.Pin {
					return nil
				}
				return &UnknownServer{Pin: pin, Changed: true}
			}
			if _, err := s.PeerCertificates[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: pool}); err != nil {
				return &UnknownServer{Pin: pin}
			}
			return nil
		},
	}
}

func hostPort(addr, port string) string {
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), port)
}

// MkdirAll založí celou cestu.
func MkdirAll(ctx context.Context, f FS, p string) error {
	if p == "" || p == "." {
		return nil
	}
	if i, err := f.Stat(ctx, p); err == nil {
		if i.Dir {
			return nil
		}
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := MkdirAll(ctx, f, path.Dir(p)); err != nil {
		return err
	}
	return f.Mkdir(ctx, p)
}

// MakeRoot založí na serveru adresář c.Path, když ještě není. Volá se jen při přidání serveru:
// později by chybějící adresář mohl znamenat odpojený disk a složka by se do něj neměla nahrát znovu.
func MakeRoot(ctx context.Context, c Config, dial Dial) error {
	p := path.Clean("/" + strings.ReplaceAll(c.Path, `\`, "/"))
	if p == "/" {
		return fs.ErrNotExist
	}
	up := c
	if up.Path = path.Dir(p); !strings.HasPrefix(c.Path, "/") {
		up.Path = strings.TrimPrefix(up.Path, "/")
	}
	if c.Type == "smb" && strings.Count(p, "/") < 2 { // sdílení může založit jen správce serveru
		return errors.New("sdílená složka na serveru není")
	}
	f, err := Open(ctx, up, dial)
	if err == nil {
		if err = f.Mkdir(ctx, path.Base(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if _, e := f.List(ctx, ""); errors.Is(e, fs.ErrNotExist) { // chybí i adresář nad ním, některé servery to hlásí jinak
				err = e
			}
		}
		f.Close()
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := MakeRoot(ctx, up, dial); err != nil {
		return err
	}
	if f, err = Open(ctx, up, dial); err != nil {
		return err
	}
	defer f.Close()
	return f.Mkdir(ctx, path.Base(p))
}

// idleConn ukončí spojení, na kterém se dlouho nic nehýbe; server jinak dokáže přenos zadržet navždy.
type idleConn struct {
	net.Conn
	idle time.Duration
}

func (c idleConn) Read(b []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(c.idle))
	return c.Conn.Read(b)
}

func (c idleConn) Write(b []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(c.idle))
	return c.Conn.Write(b)
}
