package node

import "syscall"

// Kódy Winsock.
var (
	eRefused = []syscall.Errno{10061}
	eUnreach = []syscall.Errno{10051, 10065, 10049}
	ePerm    = []syscall.Errno{10013}
	eReset   = []syscall.Errno{10054, 10053}
)
