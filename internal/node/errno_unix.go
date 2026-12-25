//go:build !windows

package node

import (
	"os"
	"syscall"
)

var (
	eRefused = []syscall.Errno{syscall.ECONNREFUSED}
	eUnreach = []syscall.Errno{syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.EADDRNOTAVAIL}
	ePerm    = []syscall.Errno{syscall.EPERM, syscall.EACCES}
	eReset   = []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE, syscall.ECONNABORTED}
)

func rename(from, to string) error { return os.Rename(from, to) }
