package folder

import (
	"io/fs"
	"syscall"
)

func hidden(st fs.FileInfo) bool {
	a, ok := st.Sys().(*syscall.Win32FileAttributeData)
	return ok && a.FileAttributes&syscall.FILE_ATTRIBUTE_HIDDEN != 0
}

// hide vrátí příznak „skrytý“, který nová verze souboru nemá.
func hide(p string) {
	if u, err := syscall.UTF16PtrFromString(p); err == nil {
		if a, err := syscall.GetFileAttributes(u); err == nil {
			syscall.SetFileAttributes(u, a|syscall.FILE_ATTRIBUTE_HIDDEN)
		}
	}
}
