//go:build !windows

package folder

import (
	"strconv"

	"golang.org/x/sys/unix"
)

// diskOf pozná, které složky leží na stejném disku.
func diskOf(real string) string {
	var st unix.Stat_t
	if unix.Stat(real, &st) != nil {
		return ""
	}
	return strconv.FormatUint(uint64(st.Dev), 16)
}
