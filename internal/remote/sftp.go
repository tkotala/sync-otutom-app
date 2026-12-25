package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type sftpFS struct {
	c    *sftp.Client
	ssh  *ssh.Client
	root string
	stop chan struct{}
}

func openSFTP(ctx context.Context, c Config, dial Dial) (FS, error) {
	addr := hostPort(c.Addr, "22")
	var unknown *UnknownServer
	conf := &ssh.ClientConfig{
		User:    c.User,
		Timeout: 15 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if pin := ssh.FingerprintSHA256(k); pin != c.Pin {
				unknown = &UnknownServer{Pin: pin, Changed: c.Pin != ""}
				return unknown
			}
			return nil
		},
	}
	if c.Key != "" {
		k, err := ssh.ParsePrivateKey([]byte(c.Key))
		if _, locked := err.(*ssh.PassphraseMissingError); locked {
			k, err = ssh.ParsePrivateKeyWithPassphrase([]byte(c.Key), []byte(c.Pass))
		}
		if err != nil {
			return nil, errors.New("soukromý klíč nejde přečíst, možná nesedí jeho heslo")
		}
		conf.Auth = []ssh.AuthMethod{ssh.PublicKeys(k)}
	} else {
		conf.Auth = []ssh.AuthMethod{ssh.Password(c.Pass), ssh.KeyboardInteractive(func(_, _ string, q []string, echo []bool) ([]string, error) {
			out := make([]string, len(q))
			for i := range q {
				if !echo[i] {
					out[i] = c.Pass
				}
			}
			return out, nil
		})}
	}
	raw, err := dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	done := context.AfterFunc(ctx, func() { raw.Close() }) // přihlášení jinak zrušit nejde
	conn, chans, reqs, err := ssh.NewClientConn(idleConn{raw, 2 * time.Minute}, addr, conf)
	if err != nil {
		done()
		raw.Close()
		switch {
		case unknown != nil:
			return nil, unknown
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, ErrLogin
		}
		return nil, fmt.Errorf("SSH: %w", err)
	}
	cl := ssh.NewClient(conn, chans, reqs)
	s, err := sftp.NewClient(cl, sftp.UseConcurrentWrites(true))
	if !done() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cl.Close()
		return nil, fmt.Errorf("server nenabízí SFTP: %w", err)
	}
	f := &sftpFS{c: s, ssh: cl, root: c.Path, stop: make(chan struct{})}
	if f.root == "" {
		f.root = "."
	}
	go func() { // drží spojení a pozná mrtvé
		for {
			select {
			case <-f.stop:
				return
			case <-time.After(45 * time.Second):
				if _, _, err := cl.SendRequest("keepalive@openssh.com", true, nil); err != nil {
					cl.Close()
					return
				}
			}
		}
	}()
	return f, nil
}

func (f *sftpFS) at(p string) string { return path.Join(f.root, p) }

func sftpInfo(st fs.FileInfo) Info {
	return Info{Name: st.Name(), Dir: st.IsDir(), Odd: !st.IsDir() && !st.Mode().IsRegular(), Size: st.Size(), Mod: st.ModTime()}
}

func (f *sftpFS) List(ctx context.Context, dir string) ([]Info, error) {
	list, err := f.c.ReadDirContext(ctx, f.at(dir))
	if err != nil {
		return nil, err
	}
	out := make([]Info, len(list))
	for i, st := range list {
		out[i] = sftpInfo(st)
	}
	return out, nil
}

func (f *sftpFS) Stat(_ context.Context, p string) (Info, error) {
	st, err := f.c.Lstat(f.at(p))
	if p == "" && err == nil && st.Mode()&fs.ModeSymlink != 0 { // zvolený kořen smí být odkaz
		st, err = f.c.Stat(f.at(p))
	}
	if err != nil {
		return Info{}, err
	}
	return sftpInfo(st), nil
}

func (f *sftpFS) Open(_ context.Context, p string) (io.ReadCloser, error) { return f.c.Open(f.at(p)) }

func (f *sftpFS) Put(ctx context.Context, p string, r io.Reader, size int64, mod time.Time) error {
	w, err := f.c.Create(f.at(p))
	if err != nil {
		return err
	}
	n, err := w.ReadFromWithConcurrency(ctxReader{ctx, r}, 32)
	if err = errors.Join(err, w.Close()); err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	f.c.Chtimes(f.at(p), time.Now(), mod) // server to nemusí umět, čas se pak vezme z výpisu
	return nil
}

func (f *sftpFS) Rename(_ context.Context, from, to string) error {
	if _, err := f.c.Lstat(f.at(to)); err == nil {
		return fs.ErrExist
	}
	return f.c.Rename(f.at(from), f.at(to))
}

func (f *sftpFS) Remove(_ context.Context, p string) error { return f.c.Remove(f.at(p)) }

func (f *sftpFS) Mkdir(_ context.Context, p string) error {
	err := f.c.Mkdir(f.at(p))
	if err != nil {
		if st, e := f.c.Stat(f.at(p)); e == nil && st.IsDir() {
			return nil
		}
	}
	return err
}

func (f *sftpFS) Close() error {
	close(f.stop)
	err := f.ssh.Close() // napřed spojení: ukončení SFTP jinak čeká na odpověď serveru
	f.c.Close()
	return err
}

// ctxReader přeruší přenos, když už nemá pokračovat.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}
