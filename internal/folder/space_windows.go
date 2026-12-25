package folder

import "golang.org/x/sys/windows"

func diskSpace(dir string) (avail, total int64, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var a, t, x uint64
	err = windows.GetDiskFreeSpaceEx(p, &a, &t, &x)
	return int64(a), int64(t), err
}
