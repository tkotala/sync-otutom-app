package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// renameNew přejmenuje a nikdy nic nepřepíše; hlídá to samo jádro systému.
func renameNew(r *os.Root, from, to string, same bool) error {
	if same {
		return renameChecked(r, from, to, true)
	}
	a, err := r.Open(filepath.Dir(from))
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := r.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	defer b.Close()
	err = unix.Renameat2(int(a.Fd()), filepath.Base(from), int(b.Fd()), filepath.Base(to), unix.RENAME_NOREPLACE)
	switch {
	case errors.Is(err, unix.EEXIST):
		return errChanged
	case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EPERM):
		return renameChecked(r, from, to, false) // úložiště telefonu a starší systémy to neumějí
	}
	return err
}

// changeTime vrátí systémový čas změny (ctime); mění ho i přejmenování a nejde nastavit ručně.
func changeTime(st fs.FileInfo) int64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return s.Ctim.Nano()
	}
	return 0
}
