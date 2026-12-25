//go:build !windows

package folder

import "golang.org/x/sys/unix"

func diskSpace(dir string) (avail, total int64, err error) {
	var s unix.Statfs_t
	if err = unix.Statfs(dir, &s); err != nil {
		return 0, 0, err
	}
	return int64(uint64(s.Bavail) * uint64(s.Bsize)), int64(uint64(s.Blocks) * uint64(s.Bsize)), nil
}
