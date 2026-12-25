package node

import (
	"errors"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Kódy Winsock.
var (
	eRefused = []syscall.Errno{10061}
	eUnreach = []syscall.Errno{10051, 10065, 10049}
	ePerm    = []syscall.Errno{10013}
	eReset   = []syscall.Errno{10054, 10053}
)

// rename: čerstvě zapsaný soubor může chvíli držet antivir nebo indexování, proto se přejmenování zkouší až dvě vteřiny.
func rename(from, to string) error {
	var err error
	for wait := 10 * time.Millisecond; wait < 2*time.Second; wait *= 2 {
		if err = os.Rename(from, to); err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return err
		}
		time.Sleep(wait)
	}
	return err
}
