package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strings"
	"time"

	smb2 "github.com/cloudsoda/go-smb2"
)

type smbFS struct {
	s    *smb2.Session
	fs   *smb2.Share
	raw  net.Conn
	root string
}

// smbErr doplní chybějící soubor tam, kde ho knihovna nechává jen jako kód.
func smbErr(err error) error {
	var r *smb2.ResponseError
	if errors.As(err, &r) && (r.Code == 0xC000000F || r.Code == 0xC0000056) { // NO_SUCH_FILE, DELETE_PENDING
		return fmt.Errorf("%w: %v", fs.ErrNotExist, err)
	}
	return err
}

// openSMB: první část cesty je název sdílení.
func openSMB(ctx context.Context, c Config, dial Dial) (FS, error) {
	share, root, _ := strings.Cut(strings.Trim(strings.ReplaceAll(c.Path, `\`, "/"), "/"), "/")
	if share == "" {
		return nil, errors.New("chybí název sdílené složky")
	}
	addr := hostPort(c.Addr, "445")
	raw, err := dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	user, domain := c.User, ""
	if d, u, ok := strings.Cut(user, `\`); ok {
		domain, user = d, u
	}
	d := smb2.Dialer{Negotiator: smb2.Negotiator{RequireMessageSigning: true}, Initiator: &smb2.NTLMInitiator{User: user, Password: c.Pass, Domain: domain}}
	s, err := d.DialConn(ctx, idleConn{raw, 10 * time.Minute}, addr)
	if err != nil {
		raw.Close()
		if t := strings.ToLower(err.Error()); strings.Contains(t, "logon") || strings.Contains(t, "user name") || strings.Contains(t, "password") {
			return nil, ErrLogin
		}
		return nil, fmt.Errorf("SMB: %w", err)
	}
	m, err := s.Mount(share)
	if err != nil {
		s.Logoff()
		raw.Close()
		return nil, fmt.Errorf("sdílená složka %s nejde otevřít: %w", share, err)
	}
	return &smbFS{s, m, raw, root}, nil
}

func (f *smbFS) at(p string) string {
	if p = path.Join(f.root, p); p == "" {
		return "."
	}
	return strings.ReplaceAll(p, "/", `\`)
}

func smbInfo(st fs.FileInfo) Info {
	return Info{Name: st.Name(), Dir: st.IsDir(), Odd: st.Mode()&(fs.ModeSymlink|fs.ModeIrregular|fs.ModeDevice) != 0, Size: st.Size(), Mod: st.ModTime()}
}

func (f *smbFS) List(ctx context.Context, dir string) ([]Info, error) {
	list, err := f.fs.WithContext(ctx).ReadDir(f.at(dir))
	if err != nil {
		return nil, smbErr(err)
	}
	out := make([]Info, len(list))
	for i, st := range list {
		out[i] = smbInfo(st)
	}
	return out, nil
}

func (f *smbFS) Stat(ctx context.Context, p string) (Info, error) {
	st, err := f.fs.WithContext(ctx).Lstat(f.at(p))
	if err != nil {
		return Info{}, smbErr(err)
	}
	return smbInfo(st), nil
}

func (f *smbFS) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	r, err := f.fs.WithContext(ctx).Open(f.at(p))
	if err != nil {
		return nil, smbErr(err)
	}
	return r, nil
}

func (f *smbFS) Put(ctx context.Context, p string, r io.Reader, size int64, mod time.Time) error {
	s := f.fs.WithContext(ctx)
	w, err := s.OpenFile(f.at(p), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, ctxReader{ctx, r})
	if err = errors.Join(err, w.Close()); err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	s.Chtimes(f.at(p), time.Now(), mod)
	return nil
}

func (f *smbFS) Rename(ctx context.Context, from, to string) error { // cíl server sám nepřepíše
	return smbErr(f.fs.WithContext(ctx).Rename(f.at(from), f.at(to)))
}

func (f *smbFS) Remove(ctx context.Context, p string) error {
	return smbErr(f.fs.WithContext(ctx).Remove(f.at(p)))
}

func (f *smbFS) Mkdir(ctx context.Context, p string) error {
	err := f.fs.WithContext(ctx).Mkdir(f.at(p), 0o755)
	if err != nil {
		if i, e := f.Stat(ctx, p); e == nil && i.Dir {
			return nil
		}
	}
	return err
}

func (f *smbFS) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second) // mrtvý server neodpoví
	defer cancel()
	return errors.Join(f.fs.WithContext(ctx).Umount(), f.s.WithContext(ctx).Logoff(), f.raw.Close())
}
